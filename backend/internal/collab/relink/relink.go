// Package relink points placed symbols in a project's schematics at the project library
// (kidra-prj) instead of the member's own Kidra library: on adopt, and when duplicates are
// merged. It edits only the bytes of the tokens it changes, works only while KiCad is
// closed, checks with kicad-cli that the circuit stays the same, and writes through the
// write path in member mode, leaving the changes uncommitted.
package relink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"kidra/internal/kicad/schematic"
)

const (
	// ProjectNickname is the symbol library nickname of the project library.
	ProjectNickname = "kidra-prj"
	// ProjectFootprintNickname is the footprint library nickname of the project library.
	ProjectFootprintNickname = "kidra-prj-fp"
)

// Change relinks the placed symbols of one lib_id.
type Change struct {
	From string // "<nickname>:<own part id>" or "kidra-prj:<old symbolName>" (merge duplicates)
	To   string // "kidra-prj:<symbolName>"
	// Footprint is the new Footprint value; empty means "kidra-prj-fp:<symbolName>".
	Footprint string
	PartID    string // project part id, for the plan and the report
}

// Plan is what the member approves before a relink.
type Plan struct {
	// Files maps each schematic of the project (repo-relative, forward slashes) to the
	// hash of its content at planning time (HashContent).
	Files   map[string]string
	Changes []Change
	// Placed maps a From lib_id to the number of placed symbols affected; a symbol on a
	// sheet file used twice counts twice.
	Placed map[string]int

	// Repo is the absolute path of the repository's working tree.
	Repo string
	// Project is the project's .kicad_pro, repo-relative.
	Project string
	// Root is the root schematic, repo-relative.
	Root string
}

// Relinker plans and applies relinks.
type Relinker interface {
	Plan(ctx context.Context, project string, changes []Change) (Plan, error)
	Apply(ctx context.Context, plan Plan) error
}

// Target is one file to write: repo-relative path and new content.
type Target struct {
	Path string
	New  []byte
}

// Writer is the write path in member mode (module 6): it writes the targets into the
// working tree of repo without committing, after checking that each target's current
// content still has the hash in expected (HashContent, keyed by Target.Path).
type Writer interface {
	WriteMember(ctx context.Context, repo string, targets []Target, expected map[string]string) error
}

var (
	// ErrChanged refuses a relink when a schematic changed after the plan was made.
	ErrChanged = errors.New("the schematics changed since the relink was planned; plan it again")
	// ErrCircuitChanged refuses a relink whose netlist differs in more than libsource
	// and footprint.
	ErrCircuitChanged = errors.New("the relinked schematic would describe a different circuit")
)

// HashContent is the hash a plan records for a file: hex sha256 of the raw bytes.
func HashContent(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Files is the Relinker that edits the schematic files. KiCad must be closed.
type Files struct {
	Writer  Writer
	Netlist NetlistRunner
	// Processes lists running processes; nil uses schematic.SystemProcesses.
	Processes schematic.ProcessLister
	// Git finds the repository folders; nil runs the git CLI.
	Git Git
	// Now stamps backups; nil uses time.Now.
	Now func() time.Time
	// KeepBackups is how many relink backups stay; 0 means 10.
	KeepBackups int
}

var _ Relinker = (*Files)(nil)

func (f *Files) git() Git {
	if f.Git != nil {
		return f.Git
	}
	return GitCLI{}
}

// Plan reads the project's schematics and records their hashes and what the changes
// would affect. project is the project folder, its .kicad_pro or its root .kicad_sch.
func (f *Files) Plan(ctx context.Context, project string, changes []Change) (Plan, error) {
	if err := checkChanges(changes); err != nil {
		return Plan{}, err
	}
	proFile, rootSch, err := resolveProject(project)
	if err != nil {
		return Plan{}, err
	}
	repo, err := f.git().TopLevel(ctx, filepath.Dir(rootSch))
	if err != nil {
		return Plan{}, err
	}
	hierarchy, err := schematic.LoadHierarchy(rootSch)
	if err != nil {
		return Plan{}, err
	}
	if err := checkRelativeSheets(hierarchy); err != nil {
		return Plan{}, err
	}
	plan := Plan{
		Files:   map[string]string{},
		Changes: append([]Change(nil), changes...),
		Placed:  map[string]int{},
		Repo:    repo,
	}
	if plan.Project, err = repoRelative(repo, proFile); err != nil {
		return Plan{}, err
	}
	if plan.Root, err = repoRelative(repo, hierarchy.Root); err != nil {
		return Plan{}, err
	}
	for _, change := range changes {
		plan.Placed[change.From] = 0
	}
	for _, file := range hierarchy.Files {
		rel, err := repoRelative(repo, file.Path)
		if err != nil {
			return Plan{}, err
		}
		plan.Files[rel] = HashContent(file.Src)
		_, counts, err := Rewrite(file, changes)
		if err != nil {
			return Plan{}, err
		}
		for from, n := range counts {
			plan.Placed[from] += n * hierarchy.Uses[file.Path]
		}
	}
	return plan, nil
}

// Apply runs the checks and writes the relinked schematics: KiCad closed, every file as
// planned, the same circuit in kicad-cli's netlist; then the old files go to the backup
// and the new ones through the write path. Any failed check writes nothing.
func (f *Files) Apply(ctx context.Context, plan Plan) error {
	if f.Writer == nil || f.Netlist == nil {
		return errors.New("relink: writer and netlist runner are required")
	}
	if err := checkChanges(plan.Changes); err != nil {
		return err
	}
	rootSch := filepath.Join(plan.Repo, filepath.FromSlash(plan.Root))
	proFile := filepath.Join(plan.Repo, filepath.FromSlash(plan.Project))

	// 1. KiCad closed.
	var paths []string
	for rel := range plan.Files {
		paths = append(paths, filepath.Join(plan.Repo, filepath.FromSlash(rel)))
	}
	sort.Strings(paths)
	state, err := schematic.CheckKiCad(ctx, proFile, paths, f.Processes)
	if err != nil {
		return err
	}
	if err := state.Err(); err != nil {
		return err
	}

	// 2. Nothing changed underneath.
	hierarchy, err := schematic.LoadHierarchy(rootSch)
	if err != nil {
		return err
	}
	if err := checkRelativeSheets(hierarchy); err != nil {
		return err
	}
	if len(hierarchy.Files) != len(plan.Files) {
		return fmt.Errorf("%w (the sheet hierarchy changed)", ErrChanged)
	}
	var files []rewritten
	for _, file := range hierarchy.Files {
		rel, err := repoRelative(plan.Repo, file.Path)
		if err != nil {
			return err
		}
		want, ok := plan.Files[rel]
		if !ok {
			return fmt.Errorf("%w (%s is new in the hierarchy)", ErrChanged, rel)
		}
		if HashContent(file.Src) != want {
			return fmt.Errorf("%w (%s)", ErrChanged, rel)
		}
		out, _, err := Rewrite(file, plan.Changes)
		if err != nil {
			return err
		}
		files = append(files, rewritten{rel: rel, old: file.Src, new: out})
	}

	var targets []Target
	expected := map[string]string{}
	old := map[string][]byte{}
	for _, file := range files {
		if string(file.old) != string(file.new) {
			targets = append(targets, Target{Path: file.rel, New: file.new})
			expected[file.rel] = plan.Files[file.rel]
			old[file.rel] = file.old
		}
	}
	if len(targets) == 0 {
		return nil
	}

	// 3. Same circuit, checked in a temp copy.
	tmp, err := os.MkdirTemp("", "kidra-relink-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	proData, err := os.ReadFile(proFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	netlists := map[string][]byte{}
	for _, side := range []string{"old", "new"} {
		base := filepath.Join(tmp, side)
		if proData != nil {
			if err := writeFile(filepath.Join(base, filepath.FromSlash(plan.Project)), proData); err != nil {
				return err
			}
		}
		for _, file := range files {
			content := file.old
			if side == "new" {
				content = file.new
			}
			if err := writeFile(filepath.Join(base, filepath.FromSlash(file.rel)), content); err != nil {
				return err
			}
		}
		tmpRoot := filepath.Join(base, filepath.FromSlash(plan.Root))
		if err := checkInside(tmpRoot, base); err != nil {
			return err
		}
		netlist, err := f.Netlist.Netlist(ctx, tmpRoot)
		if err != nil {
			return fmt.Errorf("netlist check (%s schematic): %w", side, err)
		}
		netlists[side] = netlist
	}
	if err := CompareNetlists(netlists["old"], netlists["new"]); err != nil {
		return err
	}

	// 4. Backup, then write.
	backup, err := f.backup(ctx, plan.Repo, old)
	if err != nil {
		return err
	}
	if err := rehash(plan); err != nil {
		os.RemoveAll(backup)
		return err
	}
	if err := f.Writer.WriteMember(ctx, plan.Repo, targets, expected); err != nil {
		os.RemoveAll(backup)
		return err
	}
	f.pruneBackups(filepath.Dir(backup))
	return nil
}

// ErrAbsoluteSheet refuses a project whose sheets reference a schematic by absolute path.
var ErrAbsoluteSheet = errors.New("a sheet references its schematic file by an absolute path; reference it relative to the project (Edit Sheet Properties in KiCad) and try again")

// checkRelativeSheets refuses absolute Sheetfile paths (POSIX, Windows drive or UNC): the
// netlist check's temp copy would still load the original file through them.
func checkRelativeSheets(h *schematic.Hierarchy) error {
	for _, file := range h.Files {
		for _, sheet := range file.Sheets {
			if schematic.IsAbsSheetPath(sheet.File) {
				return fmt.Errorf("%w (sheet %q in %s uses %s)", ErrAbsoluteSheet, sheet.Name, filepath.Base(file.Path), sheet.File)
			}
		}
	}
	return nil
}

// checkInside makes sure every schematic of the temp copy's hierarchy lies in base, so
// the netlist check never reads a file of the real project.
func checkInside(root, base string) error {
	h, err := schematic.LoadHierarchy(root)
	if err != nil {
		return fmt.Errorf("netlist check: %w", err)
	}
	for _, file := range h.Files {
		rel, err := filepath.Rel(base, file.Path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("netlist check: %s lies outside the temp copy", file.Path)
		}
	}
	return nil
}

// rehash checks every planned file again, edited or not, right before writing.
func rehash(plan Plan) error {
	for rel, want := range plan.Files {
		data, err := os.ReadFile(filepath.Join(plan.Repo, filepath.FromSlash(rel)))
		if err != nil || HashContent(data) != want {
			return fmt.Errorf("%w (%s)", ErrChanged, rel)
		}
	}
	return nil
}

// rewritten is one schematic file before and after the relink.
type rewritten struct {
	rel      string
	old, new []byte
}

// backup stores the old content of the targets under <git path kidra>/backup/<time>/.
func (f *Files) backup(ctx context.Context, repo string, old map[string][]byte) (string, error) {
	kidraDir, err := f.git().GitPath(ctx, repo, "kidra")
	if err != nil {
		return "", err
	}
	now := time.Now
	if f.Now != nil {
		now = f.Now
	}
	root := filepath.Join(kidraDir, "backup")
	dir := filepath.Join(root, now().UTC().Format("20060102T150405.000000000Z"))
	if _, err := os.Stat(dir); err == nil {
		return "", fmt.Errorf("backup folder %s exists already", dir)
	}
	for rel, content := range old {
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(rel)), content); err != nil {
			os.RemoveAll(dir)
			return "", err
		}
	}
	return dir, nil
}

// pruneBackups keeps only the newest KeepBackups (default 10) backup folders.
func (f *Files) pruneBackups(root string) {
	keep := f.KeepBackups
	if keep <= 0 {
		keep = 10
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names) // time stamps sort in time order
	for i := 0; i+keep < len(names); i++ {
		os.RemoveAll(filepath.Join(root, names[i]))
	}
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// resolveProject finds the .kicad_pro and the root schematic for a project folder, a
// .kicad_pro or a root .kicad_sch.
func resolveProject(project string) (proFile, rootSch string, err error) {
	abs, err := filepath.Abs(project)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", "", err
	}
	switch {
	case info.IsDir():
		matches, err := filepath.Glob(filepath.Join(abs, "*.kicad_pro"))
		if err != nil {
			return "", "", err
		}
		if len(matches) != 1 {
			return "", "", fmt.Errorf("relink: %s holds %d .kicad_pro files, want one", project, len(matches))
		}
		proFile = matches[0]
	case strings.HasSuffix(abs, ".kicad_pro"), strings.HasSuffix(abs, ".kicad_sch"):
		proFile = strings.TrimSuffix(strings.TrimSuffix(abs, ".kicad_pro"), ".kicad_sch") + ".kicad_pro"
	default:
		return "", "", fmt.Errorf("relink: %s is not a KiCad project", project)
	}
	rootSch = strings.TrimSuffix(proFile, ".kicad_pro") + ".kicad_sch"
	if _, err := os.Stat(rootSch); err != nil {
		return "", "", fmt.Errorf("relink: root schematic: %w", err)
	}
	return proFile, rootSch, nil
}

// repoRelative returns path relative to repo with forward slashes; a path outside the
// repository is an error.
func repoRelative(repo, path string) (string, error) {
	realRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return "", err
	}
	realPath := path
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		realPath = filepath.Join(resolved, filepath.Base(path))
	}
	rel, err := filepath.Rel(realRepo, realPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("relink: %s lies outside the repository %s", path, repo)
	}
	return filepath.ToSlash(rel), nil
}
