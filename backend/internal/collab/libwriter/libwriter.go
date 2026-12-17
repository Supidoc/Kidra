// Package libwriter brings pulled project parts into the member's own library repository
// (detailed design, module 5): it links an identical symbol or footprint, or adds a new
// one, and writes the result through the write path (standalone) or a pull request
// (server).
//
// Plan reads the library and writes nothing: it is the data of the pull dialog. Apply
// computes the plan again with the dialog's decisions on the current library, formats
// the new entries with kicad-cli, checks the result structurally and writes it. After a
// pull request is merged, Match finds the imported entries by canonical hash, so a
// librarian may rename them in the pull request.
//
// The own part records are not touched here: package importpart does that with the
// links Apply (standalone) or Match (server) return.
package libwriter

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"

	"kidra/internal/collab/partfile"
	"kidra/internal/collab/writepath"
	"kidra/internal/githost"
	"kidra/internal/gitrepo"
	"kidra/internal/library/modelsource"
)

// Format versions kicad-cli 10.0.8 writes (`sym upgrade --force`, `fp upgrade --force`).
// TestKiCadFormatVersions checks them against the installed kicad-cli.
const (
	SymbolLibVersion = "20251024"
	FootprintVersion = "20260206"
)

// ImportLibrary is the name of the import libraries: symbols/kidra-imports.kicad_symdir
// and footprints/kidra-imports.pretty. They are created by the first import into them.
const ImportLibrary = "kidra-imports"

// Folders of the library repository.
const (
	SymbolsDir    = "symbols"
	FootprintsDir = "footprints"
)

// BranchPrefix is the prefix of the pull request branches: kidra/pull/<action id>.
const BranchPrefix = "kidra/pull/"

// FileRef is one files[] entry of the project part with its content.
type FileRef struct {
	partfile.File
	// Path is the content in the checkout's .kidra/files/<visibility>/; "" when the
	// member doesn't have the file (a local file of another member).
	Path string
}

// Existing describes the entries an earlier pull of the same mapping imported. It
// decides whether the entries may be replaced in place.
type Existing struct {
	// Symbol and Footprint are the own part's current links ("lib:name"; "" none).
	Symbol, Footprint string
	// SymbolHash and FootprintHash are projectPartMaps.importedSymbolHash and
	// importedFootprintHash: the canonical hashes Kidra wrote with the last pull.
	SymbolHash, FootprintHash string
	// SymbolShared and FootprintShared tell that another own part uses the entry.
	SymbolShared, FootprintShared bool
}

// Item is one project part to bring into the library.
type Item struct {
	Mapping     string // projectPartMaps id, the key of the plan's maps
	ProjectPart partfile.Part
	Symbol      []byte // symbol.kicad_sym of the part folder
	Footprint   []byte // footprint.kicad_mod of the part folder; nil without one
	Files       []FileRef
	// DefaultSymbolLibrary and DefaultFootprintLibrary are the category's default
	// libraries; "" when it has none.
	DefaultSymbolLibrary, DefaultFootprintLibrary string
	// Existing is set for a pull of a mapping that was imported before.
	Existing *Existing
}

// Link names linked or written entries as "lib:name"; "" for none.
type Link struct {
	Symbol, Footprint string
}

// Decision is what the dialog decided for one item.
type Decision struct {
	// SymbolTarget and FootprintTarget are library names; "" links the identical entry.
	SymbolTarget, FootprintTarget string
	SymbolName, FootprintName     string
	// ReplaceSymbol and ReplaceFootprint replace the earlier import in place (all three
	// conditions of the design hold); the name is then the existing entry's name.
	ReplaceSymbol, ReplaceFootprint bool
}

// Model actions in a ModelPlan.
const (
	ModelStock   = "stock"   // stock model, path kept
	ModelCopy    = "copy"    // copied into the target library's model folder
	ModelReuse   = "reuse"   // the same content is already there
	ModelPrivate = "private" // private model on the instance (A7)
)

// ModelPlan is where one 3D model of a new footprint goes.
type ModelPlan struct {
	Source string // files[].source
	Action string // ModelStock, ModelCopy, ModelReuse, ModelPrivate
	// Path is the model path written into the footprint.
	Path string
	// RepoPath is the file in the library repository (copy, reuse).
	RepoPath string
	// Missing is set for a private model whose file the member doesn't have.
	Missing bool
}

// Plan is the pull dialog's data. Plan writes nothing.
type Plan struct {
	// Base is the library commit the plan was made on.
	Base string
	// Project and Action are set by the caller: the project name for the commit
	// message, and the pull's action id (branch kidra/pull/<action>, commit trailer).
	Project, Action string
	Items           []Item
	// Identical: mapping -> entries already in the library, linked, nothing written.
	Identical map[string]Link
	// Decisions: mapping -> what to write.
	Decisions map[string]Decision
	// Refused: library path (e.g. symbols/Device.kicad_sym) -> why it can't be a target.
	// A refused category default falls back to the import library.
	Refused map[string]string
	// Problems: mapping -> what blocks Apply (name taken, chosen target refused).
	Problems map[string][]string
	// Models: mapping -> where the new footprint's 3D models go.
	Models map[string][]ModelPlan
	// SymbolLibraries and FootprintLibraries are the libraries the dialog offers.
	SymbolLibraries, FootprintLibraries []string
	// ConfirmUnsaved lists target libraries other than the import library while KiCad
	// runs (standalone): the member confirms that no unsaved edits to them are open.
	ConfirmUnsaved []string
	// Confirmed is set by the caller once the member confirmed ConfirmUnsaved.
	Confirmed bool
}

// OK reports whether the plan has no problems.
func (p Plan) OK() bool {
	for _, problems := range p.Problems {
		if len(problems) > 0 {
			return false
		}
	}
	return true
}

// Imported is what Apply wrote or linked for one item; the canonical hashes go to
// projectPartMaps.importedSymbolHash and importedFootprintHash.
type Imported struct {
	Link
	SymbolHash, FootprintHash string
	// FootprintModels are the identities of the footprint's 3D models in order
	// (stock source, or sha256:<content hash>), for Match.
	FootprintModels []string
	// Written tells that the symbol or footprint was written (not linked).
	SymbolWritten, FootprintWritten bool
}

// PrivateModel is a model that became a private model (A7). The caller uploads it when
// Path is set; otherwise it appears once someone uploads a file with that hash.
type PrivateModel struct {
	Hash, Ext string
	Path      string
}

// Result is what Apply did.
type Result struct {
	// Commit is the new commit: on the library branch (standalone, direct push) or on
	// the pull request branch. "" when nothing was written.
	Commit string
	// Branch is the pull request branch (server).
	Branch string
	// PR is the opened pull request (server, not direct push).
	PR *githost.PR
	// Pushed is set when the commit was pushed straight to the library branch.
	Pushed        bool
	Entries       map[string]Imported
	PrivateModels []PrivateModel
}

// Writer is the library writer.
type Writer interface {
	Plan(ctx context.Context, items []Item) (Plan, error) // no writes
	Apply(ctx context.Context, plan Plan) (Result, error) // standalone: commit; server: branch + PR
}

// Config configures a Service.
type Config struct {
	// Root is the library repository: the member's checkout (standalone) or the
	// instance's mirror (server).
	Root string
	// Server selects server mode: worktree branch, push, pull request.
	Server bool
	// Branch is the library branch (short name). Standalone: the branch that must be
	// checked out ("" = whatever is). Server: the pull requests' base and the target
	// of direct pushes; required.
	Branch string
	// Resolver normalises model paths; its ModelDir is KIDRA_3DMODEL_DIR.
	Resolver modelsource.Resolver
	// KiCadCLI is the kicad-cli executable; "" looks it up (KIDRA_KICAD_CLI, PATH).
	KiCadCLI string
	Git      *gitrepo.Git
	// Write is the write path; nil uses a zero writepath.Writer.
	Write *writepath.Writer
	// KiCadRunning reports a running KiCad (standalone); nil means not running.
	KiCadRunning func(ctx context.Context) bool

	// Server only.
	Remote     string // remote of the mirror to push to; default "origin"
	Host       githost.Host
	DirectPush bool // push straight to Branch instead of opening a pull request
}

// Service implements Writer.
type Service struct {
	config Config

	mu          sync.Mutex
	orderChecks map[string]string // blob id of a .kicad_sym -> refusal reason ("" fine)

	// afterFormat, for tests, changes a formatted file before the structural check.
	afterFormat func(repoPath string, data []byte) []byte
}

var _ Writer = (*Service)(nil)

// New returns a library writer.
func New(config Config) (*Service, error) {
	if config.Root == "" {
		return nil, fmt.Errorf("libwriter: no library repository")
	}
	if config.Server && config.Branch == "" {
		return nil, fmt.Errorf("libwriter: server mode needs the library branch")
	}
	if config.Git == nil {
		g, err := gitrepo.LookupGit()
		if err != nil {
			return nil, err
		}
		config.Git = g
	}
	if config.Remote == "" {
		config.Remote = "origin"
	}
	if config.Write == nil {
		config.Write = &writepath.Writer{Git: config.Git}
	}
	return &Service{config: config, orderChecks: map[string]string{}}, nil
}

var errNoGit = errors.New("libwriter: git is not available")

// CleanName turns a suggested name into a library entry name: characters KiCad or file
// systems refuse (/ \ : * ? " < > | and control characters) become "_"; surrounding
// whitespace and trailing dots are removed (Windows drops them from file names); a
// Windows reserved device name (CON, PRN, AUX, NUL, COM1-9, LPT1-9, in any case and also
// with an extension) gets "_" after it: "nul.x" becomes "nul_.x".
func CleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(name))
	name = strings.TrimRight(name, ". ")
	stem, rest, _ := strings.Cut(name, ".")
	if reservedName(stem) {
		name = stem + "_"
		if rest != "" {
			name += "." + rest
		}
	}
	return name
}

// reservedName reports a Windows reserved device name.
func reservedName(stem string) bool {
	upper := strings.ToUpper(strings.TrimRight(stem, " "))
	switch upper {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) {
		return upper[3] >= '1' && upper[3] <= '9'
	}
	return false
}

// SuggestedSymbolName is the MPN, cleaned, or the project part's symbolName when the MPN
// is empty.
func SuggestedSymbolName(part partfile.Part) string {
	if name := CleanName(part.Kidra.MPN); name != "" {
		return name
	}
	return part.SymbolName
}

// SuggestedFootprintName is kidra.footprintName, cleaned, or the symbolName without one.
func SuggestedFootprintName(part partfile.Part) string {
	if name := CleanName(part.Kidra.FootprintName); name != "" {
		return name
	}
	return part.SymbolName
}

// splitLink splits "lib:name".
func splitLink(link string) (library, name string) {
	library, name, _ = strings.Cut(link, ":")
	return library, name
}

func joinLink(library, name string) string { return library + ":" + name }
