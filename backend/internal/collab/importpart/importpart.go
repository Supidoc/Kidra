// Package importpart creates or updates an own part record from a project part
// (detailed design, module 5, Apply step 5): master data matched by name,
// case-insensitively; missing manufacturers, distributors, units, tags, categories and
// designators listed for the member's confirmation and created once confirmed; the
// part's fields from kidra.*; its symbol and footprint linked to the entries the library
// writer wrote or found.
//
// The own version that results equals the project version when nothing had to be
// changed on the way: master data spelled as on this instance (a case-insensitive match
// keeps this instance's spelling) and 3D models where the project has them. Otherwise it
// differs, legitimately; the pull pair records both versions (module 2).
//
// Saves carry the pending pull's action id in their context (package pullctx), so the
// pull-pending lock lets them through after the merge.
package importpart

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/filesystem"

	"kidra/internal/collab/partfile"
	"kidra/internal/collab/pullctx"
)

// Master data kinds.
const (
	KindCategory     = "category"
	KindDesignator   = "designator"
	KindManufacturer = "manufacturer"
	KindDistributor  = "distributor"
	KindUnit         = "unit"
	KindTag          = "tag"
)

// Missing is one master data record the instance doesn't have.
type Missing struct {
	Kind, Name string
}

// MissingError: master data is missing and creating it wasn't confirmed.
type MissingError struct {
	Missing []Missing
}

func (e *MissingError) Error() string {
	var names []string
	for _, m := range e.Missing {
		names = append(names, m.Kind+" "+m.Name)
	}
	return "importpart: missing master data (confirm to create): " + strings.Join(names, ", ")
}

// ErrNotSynced: the library entry has no record yet; sync the library first.
var ErrNotSynced = errors.New("importpart: library entry not synced yet")

// File is a files[] entry with its content.
type File struct {
	partfile.File
	Path string // content on this machine; "" when missing
}

// Input is one project part to bring into the own part records.
type Input struct {
	Part partfile.Part
	// Symbol and Footprint are "lib:name" of the linked or written library entries.
	Symbol, Footprint string
	// Files are the attachments (datasheet, image, other) with their content; 3D models
	// are in the footprint and are skipped here.
	Files []File
	// PendingAction is the pending pull's action id, carried in every save's context.
	PendingAction string
}

// Options control a Create or Update.
type Options struct {
	// CreateMissing creates missing master data (the member confirmed the list).
	CreateMissing bool
	// ExpectedVersion is the own version recorded when the pull started (Update). When
	// set, CurrentVersion is compared with it; a difference updates only the links.
	ExpectedVersion string
	CurrentVersion  func(app core.App, part *core.Record) (string, error)
}

// Result is what Create or Update did.
type Result struct {
	Part *core.Record
	// Diverged: the own part changed since the pull started, so only its library links
	// changed and it shows diverged.
	Diverged bool
	// MissingFiles are attachments without content on this machine; they were left out.
	MissingFiles []string
}

// Check lists the master data the part needs and the instance doesn't have. It writes
// nothing and is shown in the pull dialog.
func Check(app core.App, part partfile.Part) ([]Missing, error) {
	r := resolver{app: app}
	if _, err := r.resolve(part, false); err != nil {
		return nil, err
	}
	return r.missing, nil
}

// Create makes a new own part from the project part.
func Create(ctx context.Context, app core.App, in Input, options Options) (Result, error) {
	var result Result
	err := app.RunInTransaction(func(tx core.App) error {
		collection, err := tx.FindCollectionByNameOrId("parts")
		if err != nil {
			return err
		}
		record := core.NewRecord(collection)
		result, err = apply(ctx, tx, record, in, options, true)
		return err
	})
	return result, err
}

// Update brings an existing own part to the project part (a pull). If the own part
// changed since the pull started (Options.ExpectedVersion), only its symbol and
// footprint links change.
func Update(ctx context.Context, app core.App, part *core.Record, in Input, options Options) (Result, error) {
	var result Result
	err := app.RunInTransaction(func(tx core.App) error {
		record, err := tx.FindRecordById("parts", part.Id)
		if err != nil {
			return err
		}
		full := true
		if options.ExpectedVersion != "" && options.CurrentVersion != nil {
			current, err := options.CurrentVersion(tx, record)
			if err != nil {
				return err
			}
			full = current == options.ExpectedVersion
		}
		result, err = apply(ctx, tx, record, in, options, full)
		result.Diverged = !full
		return err
	})
	return result, err
}

func apply(ctx context.Context, app core.App, record *core.Record, in Input, options Options, full bool) (Result, error) {
	ctx = pullctx.WithPendingAction(ctx, in.PendingAction)
	result := Result{Part: record}
	symbol, err := entryRecord(app, "symbols", in.Symbol)
	if err != nil {
		return result, err
	}
	record.Set("symbol", symbol)
	footprint := ""
	if in.Footprint != "" {
		if footprint, err = entryRecord(app, "footprints", in.Footprint); err != nil {
			return result, err
		}
	}
	record.Set("footprint", footprint)
	if !full {
		return result, app.SaveWithContext(ctx, record)
	}

	r := resolver{app: app, create: options.CreateMissing, ctx: ctx}
	master, err := r.resolve(in.Part, options.CreateMissing)
	if err != nil {
		return result, err
	}
	if len(r.missing) > 0 {
		return result, &MissingError{Missing: r.missing}
	}
	k := in.Part.Kidra
	record.Set("category", master.category)
	record.Set("designator", master.designator)
	record.Set("manufacturer", master.manufacturer)
	record.Set("tags", master.tags)
	record.Set("description", k.Description)
	record.Set("manufacturerNumber", k.MPN)
	record.Set("status", k.Status)
	record.Set("excludeFromBom", k.ExcludeFromBom)
	record.Set("excludeFromBoard", k.ExcludeFromBoard)
	if record.IsNew() {
		record.Set("version", 1) // the parts hook owns the version and sets it again
	}
	if k.Value.Numeric {
		record.Set("isNumeric", true)
		record.Set("unit", master.unit)
		record.Set("valueSi", k.Value.SI/master.unitFactor)
		record.Set("valueRaw", valueText(in.Part))
	} else {
		record.Set("isNumeric", false)
		record.Set("unit", "")
		record.Set("valueSi", 0)
		record.Set("valueRaw", k.Value.Raw)
	}

	var stale []*core.Record
	ratings, old, err := replaceRatings(ctx, app, record, k.Ratings)
	if err != nil {
		return result, err
	}
	record.Set("ratings", ratings)
	stale = append(stale, old...)
	distributorParts, old, err := replaceDistributorParts(ctx, app, record, k.Distributors, master.distributors)
	if err != nil {
		return result, err
	}
	record.Set("distributorParts", distributorParts)
	stale = append(stale, old...)

	datasheet, attachments, missingFiles, err := attachmentsFor(ctx, app, in)
	if err != nil {
		return result, err
	}
	record.Set("datasheet", datasheet)
	record.Set("attachments", attachments)
	result.MissingFiles = missingFiles

	if err := app.SaveWithContext(ctx, record); err != nil {
		return result, err
	}
	for _, s := range stale {
		if err := app.DeleteWithContext(ctx, s); err != nil {
			return result, err
		}
	}
	return result, nil
}

// valueText is the rendered value of a numeric part: the stored Value field, else the
// SI value with its unit.
func valueText(part partfile.Part) string {
	for _, field := range part.KiCad.Fields {
		if field.Name == "Value" && field.Value != "" {
			return field.Value
		}
	}
	return strings.TrimSpace(strconv.FormatFloat(part.Kidra.Value.SI, 'g', -1, 64) + " " + part.Kidra.Value.Unit)
}

// entryRecord finds the record of a library entry "lib:name".
func entryRecord(app core.App, collection, link string) (string, error) {
	library, name, ok := strings.Cut(link, ":")
	if !ok || library == "" || name == "" {
		return "", fmt.Errorf("importpart: invalid library entry %q", link)
	}
	record, err := app.FindFirstRecordByFilter(collection, "name = {:name} && library.name = {:library}",
		dbx.Params{"name": name, "library": library})
	if err != nil {
		return "", fmt.Errorf("%w: %s %s", ErrNotSynced, strings.TrimSuffix(collection, "s"), link)
	}
	return record.Id, nil
}

// master holds the resolved master data ids.
type master struct {
	category, designator, manufacturer, unit string
	unitFactor                               float64
	tags                                     []string
	distributors                             map[string]string // name -> id
}

// resolver matches master data by name, case-insensitively, collecting what's missing
// or creating it.
type resolver struct {
	app     core.App
	ctx     context.Context
	create  bool
	missing []Missing
	cache   map[string][]*core.Record
}

func (r *resolver) all(collection string) ([]*core.Record, error) {
	if r.cache == nil {
		r.cache = map[string][]*core.Record{}
	}
	if records, ok := r.cache[collection]; ok {
		return records, nil
	}
	records, err := r.app.FindAllRecords(collection)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(records, func(a, b *core.Record) int { return strings.Compare(a.Id, b.Id) })
	r.cache[collection] = records
	return records, nil
}

// find returns the id of the record whose field equals name ignoring case; when there
// is none, it creates one (create) or notes it missing and returns "".
func (r *resolver) find(kind, collection, field, name string, fields map[string]any) (string, error) {
	records, err := r.all(collection)
	if err != nil {
		return "", err
	}
	for _, record := range records {
		if record.GetString(field) == name {
			return record.Id, nil
		}
	}
	for _, record := range records {
		if strings.EqualFold(record.GetString(field), name) {
			return record.Id, nil
		}
	}
	if !r.create {
		if !slices.Contains(r.missing, Missing{Kind: kind, Name: name}) {
			r.missing = append(r.missing, Missing{Kind: kind, Name: name})
		}
		return "", nil
	}
	c, err := r.app.FindCollectionByNameOrId(collection)
	if err != nil {
		return "", err
	}
	record := core.NewRecord(c)
	record.Set(field, name)
	for key, value := range fields {
		record.Set(key, value)
	}
	if err := r.app.SaveWithContext(r.context(), record); err != nil {
		return "", fmt.Errorf("create %s %q: %w", kind, name, err)
	}
	r.cache[collection] = append(r.cache[collection], record)
	return record.Id, nil
}

func (r *resolver) context() context.Context {
	if r.ctx == nil {
		return context.Background()
	}
	return r.ctx
}

func (r *resolver) resolve(part partfile.Part, create bool) (master, error) {
	r.create = create
	k := part.Kidra
	m := master{unitFactor: 1, distributors: map[string]string{}, tags: []string{}}
	var err error
	if k.Category == "" {
		return m, errors.New("importpart: the part has no category")
	}
	if m.category, err = r.find(KindCategory, "categories", "name", k.Category, nil); err != nil {
		return m, err
	}
	if k.Designator == "" {
		return m, errors.New("importpart: the part has no designator")
	}
	if m.designator, err = r.find(KindDesignator, "designators", "designatorString", k.Designator, map[string]any{"name": k.Designator}); err != nil {
		return m, err
	}
	if k.Manufacturer != "" {
		if m.manufacturer, err = r.find(KindManufacturer, "manufacturers", "name", k.Manufacturer, nil); err != nil {
			return m, err
		}
	}
	for _, tag := range k.Tags {
		id, err := r.find(KindTag, "tags", "name", tag, nil)
		if err != nil {
			return m, err
		}
		if id != "" && !slices.Contains(m.tags, id) {
			m.tags = append(m.tags, id)
		}
	}
	for _, distributor := range k.Distributors {
		if _, done := m.distributors[distributor.Name]; done {
			continue
		}
		id, err := r.find(KindDistributor, "distributors", "name", distributor.Name, nil)
		if err != nil {
			return m, err
		}
		m.distributors[distributor.Name] = id
	}
	if k.Value.Numeric && k.Value.Unit != "" {
		if m.unit, m.unitFactor, err = r.unit(k.Value.Unit); err != nil {
			return m, err
		}
	}
	return m, nil
}

// unit finds a unit by name (the base unit's name, as the data form holds it), else the
// base unit of a unit set of that name; a missing one is created as a unit set with
// one base unit.
func (r *resolver) unit(name string) (string, float64, error) {
	units, err := r.all("units")
	if err != nil {
		return "", 0, err
	}
	var best *core.Record
	for _, unit := range units {
		if strings.EqualFold(unit.GetString("name"), name) && unit.GetFloat("factor") != 0 {
			if best == nil || (unit.GetFloat("factor") == 1 && best.GetFloat("factor") != 1) ||
				(unit.GetString("name") == name && best.GetString("name") != name) {
				best = unit
			}
		}
	}
	if best == nil {
		sets, err := r.all("unitSets")
		if err != nil {
			return "", 0, err
		}
		for _, set := range sets {
			if !strings.EqualFold(set.GetString("name"), name) {
				continue
			}
			for _, unit := range units {
				if unit.GetString("unitSet") == set.Id && unit.GetFloat("factor") == 1 {
					best = unit
					break
				}
			}
		}
	}
	if best != nil {
		return best.Id, best.GetFloat("factor"), nil
	}
	if !r.create {
		r.missing = append(r.missing, Missing{Kind: KindUnit, Name: name})
		return "", 1, nil
	}
	set, err := r.find(KindUnit, "unitSets", "name", name, nil)
	if err != nil {
		return "", 0, err
	}
	id, err := r.find(KindUnit, "units", "name", name, map[string]any{"unitSet": set, "factor": 1, "symbolFancy": name, "symbolLetter": name})
	return id, 1, err
}

// replaceRatings returns the rating ids for the part, keeping the current records when
// they already hold the ratings; old records to delete after the save are returned.
func replaceRatings(ctx context.Context, app core.App, part *core.Record, ratings []partfile.Rating) ([]string, []*core.Record, error) {
	current, err := app.FindRecordsByIds("ratings", part.GetStringSlice("ratings"))
	if err != nil {
		return nil, nil, err
	}
	have := make([]string, 0, len(current))
	for _, r := range current {
		have = append(have, r.GetString("key")+"\x00"+r.GetString("value"))
	}
	want := make([]string, 0, len(ratings))
	for _, r := range ratings {
		want = append(want, r.Key+"\x00"+r.Value)
	}
	slices.Sort(have)
	slices.Sort(want)
	if slices.Equal(have, want) {
		return part.GetStringSlice("ratings"), nil, nil
	}
	collection, err := app.FindCollectionByNameOrId("ratings")
	if err != nil {
		return nil, nil, err
	}
	ids := []string{}
	for _, rating := range ratings {
		record := core.NewRecord(collection)
		record.Set("key", rating.Key)
		record.Set("value", rating.Value)
		if err := app.SaveWithContext(ctx, record); err != nil {
			return nil, nil, err
		}
		ids = append(ids, record.Id)
	}
	return ids, current, nil
}

// replaceDistributorParts is replaceRatings for distributor part numbers.
func replaceDistributorParts(ctx context.Context, app core.App, part *core.Record, distributors []partfile.Distributor, ids map[string]string) ([]string, []*core.Record, error) {
	current, err := app.FindRecordsByIds("distributorParts", part.GetStringSlice("distributorParts"))
	if err != nil {
		return nil, nil, err
	}
	have := make([]string, 0, len(current))
	for _, r := range current {
		have = append(have, r.GetString("distributor")+"\x00"+r.GetString("distributorNumber"))
	}
	want := make([]string, 0, len(distributors))
	for _, d := range distributors {
		want = append(want, ids[d.Name]+"\x00"+d.Number)
	}
	slices.Sort(have)
	slices.Sort(want)
	if slices.Equal(have, want) {
		return part.GetStringSlice("distributorParts"), nil, nil
	}
	collection, err := app.FindCollectionByNameOrId("distributorParts")
	if err != nil {
		return nil, nil, err
	}
	result := []string{}
	for _, d := range distributors {
		record := core.NewRecord(collection)
		record.Set("distributor", ids[d.Name])
		record.Set("distributorNumber", d.Number)
		if err := app.SaveWithContext(ctx, record); err != nil {
			return nil, nil, err
		}
		result = append(result, record.Id)
	}
	return result, current, nil
}

// attachmentKind maps a files[] role to an attachment kind.
func attachmentKind(role string) string {
	switch role {
	case partfile.RoleDatasheet:
		return "datasheet"
	case partfile.RoleImage:
		return "image"
	default:
		return "other"
	}
}

// attachmentsFor finds or creates the attachments of the part's files. An attachment is
// reused only when everything the data form holds of it matches: a stored file by
// content hash, ext, kind, URL and redistributable flag; a URL-only one by URL and kind.
// Otherwise a new one is created. A file whose content this machine doesn't have is
// reported and left out.
func attachmentsFor(ctx context.Context, app core.App, in Input) (datasheet string, attachments []string, missing []string, err error) {
	attachments = []string{}
	for _, file := range in.Files {
		if file.Role == partfile.Role3DModel {
			continue
		}
		var id string
		switch {
		case file.Hash != "":
			id, err = storedAttachment(ctx, app, in.Part, file)
			if err != nil {
				return "", nil, nil, err
			}
			if id == "" {
				missing = append(missing, file.Hash+"."+file.Ext)
				continue
			}
		case file.SourceURL != "":
			id, err = urlAttachment(ctx, app, in.Part, file)
			if err != nil {
				return "", nil, nil, err
			}
		default:
			continue
		}
		if file.Role == partfile.RoleDatasheet && datasheet == "" {
			datasheet = id
		} else if !slices.Contains(attachments, id) {
			attachments = append(attachments, id)
		}
	}
	return datasheet, attachments, missing, nil
}

func storedAttachment(ctx context.Context, app core.App, part partfile.Part, file File) (string, error) {
	kind := attachmentKind(file.Role)
	redistributable := file.Redistributable != nil && *file.Redistributable
	existing, err := app.FindRecordsByFilter("attachments",
		"contentHash = {:hash} && file != '' && kind = {:kind} && url = {:url} && redistributable = {:redistributable}",
		"created", 0, 0, dbx.Params{"hash": file.Hash, "kind": kind, "url": file.SourceURL, "redistributable": redistributable})
	if err != nil {
		return "", err
	}
	for _, record := range existing {
		if strings.EqualFold(strings.TrimPrefix(filepath.Ext(record.GetString("file")), "."), file.Ext) {
			return record.Id, nil
		}
	}
	if file.Path == "" {
		return "", nil
	}
	if sum, err := fileHash(file.Path); err != nil || sum != file.Hash {
		return "", fmt.Errorf("importpart: %s: content doesn't match its hash", file.Path)
	}
	upload, err := filesystem.NewFileFromPath(file.Path)
	if err != nil {
		return "", err
	}
	upload.OriginalName = attachmentName(part, file) + "." + file.Ext
	collection, err := app.FindCollectionByNameOrId("attachments")
	if err != nil {
		return "", err
	}
	record := core.NewRecord(collection)
	record.Set("name", attachmentName(part, file))
	record.Set("kind", kind)
	record.Set("file", upload)
	record.Set("url", file.SourceURL)
	record.Set("contentHash", file.Hash)
	record.Set("redistributable", redistributable)
	if err := app.SaveWithContext(ctx, record); err != nil {
		return "", err
	}
	return record.Id, nil
}

func urlAttachment(ctx context.Context, app core.App, part partfile.Part, file File) (string, error) {
	existing, err := app.FindRecordsByFilter("attachments", "url = {:url} && file = '' && kind = {:kind}", "created", 1, 0,
		dbx.Params{"url": file.SourceURL, "kind": attachmentKind(file.Role)})
	if err != nil {
		return "", err
	}
	if len(existing) > 0 {
		return existing[0].Id, nil
	}
	collection, err := app.FindCollectionByNameOrId("attachments")
	if err != nil {
		return "", err
	}
	record := core.NewRecord(collection)
	record.Set("name", attachmentName(part, file))
	record.Set("kind", attachmentKind(file.Role))
	record.Set("url", file.SourceURL)
	if err := app.SaveWithContext(ctx, record); err != nil {
		return "", err
	}
	return record.Id, nil
}

func attachmentName(part partfile.Part, file File) string {
	name := part.Kidra.MPN
	if name == "" {
		name = part.SymbolName
	}
	return name + " " + attachmentKind(file.Role)
}

// PrivateModel is a 3D model the library writer made private (A7).
type PrivateModel struct {
	Hash, Ext string
	Path      string // "" when this machine doesn't have the file
}

// StorePrivateModels uploads private models this machine has and the instance doesn't
// (no 3d-model attachment with that content hash yet). The attachments are not linked
// to a part: the footprint's ${KIDRA_PRIVATE_3DMODELS}/<hash>.<ext> path finds them.
func StorePrivateModels(ctx context.Context, app core.App, models []PrivateModel, actionID string) error {
	ctx = pullctx.WithPendingAction(ctx, actionID)
	collection, err := app.FindCollectionByNameOrId("attachments")
	if err != nil {
		return err
	}
	for _, model := range models {
		if model.Path == "" {
			continue
		}
		existing, err := app.FindRecordsByFilter("attachments", `kind = "3d-model" && contentHash = {:hash} && file != ''`, "", 1, 0,
			dbx.Params{"hash": model.Hash})
		if err != nil {
			return err
		}
		if len(existing) > 0 {
			continue
		}
		if sum, err := fileHash(model.Path); err != nil || sum != model.Hash {
			return fmt.Errorf("importpart: %s: content doesn't match its hash", model.Path)
		}
		upload, err := filesystem.NewFileFromPath(model.Path)
		if err != nil {
			return err
		}
		upload.OriginalName = model.Hash + "." + model.Ext
		record := core.NewRecord(collection)
		record.Set("name", "3D model "+model.Hash[:12])
		record.Set("kind", "3d-model")
		record.Set("file", upload)
		record.Set("contentHash", model.Hash)
		record.Set("redistributable", false)
		if err := app.SaveWithContext(ctx, record); err != nil {
			return err
		}
	}
	return nil
}

func fileHash(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
