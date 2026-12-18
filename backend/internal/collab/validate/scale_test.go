package validate_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"kidra/internal/collab/export"
	"kidra/internal/collab/validate"
	"kidra/internal/gitrepo"
)

// REQ-SCL-1: validate of a 1000-part project; the target is under 5 s.
func TestScale1000Parts(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 1000-part project")
	}
	start := time.Now()
	exports := make([]export.Export, 1000)
	for i := range exports {
		exports[i] = exportPart(t, partSpec{id: fmt.Sprintf("%08x-0000-4000-8000-000000000000", i+1), mpn: fmt.Sprintf("MPN-%d", i)})
	}
	dir := t.TempDir()
	writeProject(t, dir, "{}\n", exports...)
	t.Logf("fixture built in %s", time.Since(start).Round(time.Millisecond))

	start = time.Now()
	report := validate.Run(os.DirFS(dir), validate.Options{})
	elapsed := time.Since(start)
	t.Logf("validate of 1000 parts: %s", elapsed.Round(time.Millisecond))
	requireClean(t, report)
	if elapsed > 5*time.Second {
		t.Errorf("validate took %s, more than 5 s (REQ-SCL-1)", elapsed)
	}

	g, err := gitrepo.LookupGit()
	if err != nil {
		return
	}
	writeFile(t, filepath.Join(dir, ".gitignore"), ".kidra/files/local/\n")
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	start = time.Now()
	source, err := validate.Staged(context.Background(), g, dir)
	if err != nil {
		t.Fatal(err)
	}
	report = validate.Run(source.FS, source.Options())
	t.Logf("validate --staged of 1000 parts (with reading the index): %s", time.Since(start).Round(time.Millisecond))
	requireClean(t, report)
}
