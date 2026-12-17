package export

import (
	"io/fs"
	"path"
	"testing/fstest"

	"kidra/internal/collab/generate"
	"kidra/internal/collab/partfile"
	"kidra/internal/collab/writepath"
)

// Outputs returns the generated output files of the exported part (its symbol and
// footprint and their alias copies), keyed by path relative to .kidra/kicad/.
func (e Export) Outputs() (map[string][]byte, error) {
	partJSON, err := e.PartFile()
	if err != nil {
		return nil, err
	}
	dir := generate.PartsDir + "/" + e.Part.ID + "/"
	fsys := fstest.MapFS{
		dir + partfile.FileName:       {Data: partJSON},
		dir + partfile.SymbolFileName: {Data: e.Symbol},
	}
	if len(e.Footprint) > 0 {
		fsys[dir+partfile.FootprintFileName] = &fstest.MapFile{Data: e.Footprint}
	}
	return generate.Part(fsys, e.Part.ID)
}

// Push is what a push (manual or auto-follow) writes: Commit holds the targets of the
// journaled write, which Kidra commits in agent mode: the part folder, the part's output
// files (including alias outputs) and its shared files. Local are the part's local files,
// placed outside the journal like fetched files (module 6) and never committed. A push
// never regenerates other parts, so their uncommitted edits stay out of Kidra's commit.
type Push struct {
	Commit []writepath.Target
	Local  []FileSource
}

// PushTargets returns the writes of a push. projectDir is the project folder relative to
// the repository root ("" when the project is the repository root), with slashes. checkout
// is the working tree (repository root), or nil for an empty one: when the part has no
// footprint any more, the part folder's footprint.kicad_mod and every footprint output of
// the part (alias outputs included) that the checkout still has get delete targets.
func (e Export) PushTargets(projectDir string, checkout fs.FS) (Push, error) {
	kidra := path.Join(projectDir, ".kidra")
	partJSON, err := e.PartFile()
	if err != nil {
		return Push{}, err
	}
	outputs, err := e.Outputs()
	if err != nil {
		return Push{}, err
	}
	folder := path.Join(kidra, generate.PartsDir, e.Part.ID)
	push := Push{Commit: []writepath.Target{
		{Path: path.Join(folder, partfile.FileName), New: partJSON},
		{Path: path.Join(folder, partfile.SymbolFileName), New: e.Symbol},
	}}
	if len(e.Footprint) > 0 {
		push.Commit = append(push.Commit, writepath.Target{Path: path.Join(folder, partfile.FootprintFileName), New: e.Footprint})
	} else {
		gone := []string{path.Join(folder, partfile.FootprintFileName)}
		for _, name := range generate.OutputNames(e.Part) {
			gone = append(gone, path.Join(kidra, generate.KiCadDir, generate.FootprintPath(name)))
		}
		for _, name := range gone {
			if checkout == nil {
				break
			}
			if _, err := fs.Lstat(checkout, name); err == nil {
				push.Commit = append(push.Commit, writepath.Target{Path: name, New: nil})
			}
		}
	}
	for _, name := range generate.SortedPaths(outputs) {
		push.Commit = append(push.Commit, writepath.Target{Path: path.Join(kidra, generate.KiCadDir, name), New: outputs[name]})
	}
	for _, file := range e.Files {
		if file.Visibility == partfile.VisibilityShared {
			push.Commit = append(push.Commit, writepath.Target{Path: path.Join(projectDir, file.Path()), New: file.Content})
		} else {
			push.Local = append(push.Local, file)
		}
	}
	return push, nil
}
