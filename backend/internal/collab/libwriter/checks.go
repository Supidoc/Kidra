package libwriter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"kidra/internal/kicad/cli"
	"kidra/internal/kicad/sexpr"
)

// ErrNoKiCadCLI: kicad-cli is needed to format new entries.
var ErrNoKiCadCLI = errors.New("kicad-cli is not available")

const kicadTimeout = 2 * time.Minute

func (s *Service) kicadCLI() (string, error) {
	if s.config.KiCadCLI != "" {
		return s.config.KiCadCLI, nil
	}
	path, _, err := cli.Lookup()
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrNoKiCadCLI, err)
	}
	return path, nil
}

// upgrade runs `kicad-cli <sym|fp> upgrade --force <target>`.
func (s *Service) upgrade(ctx context.Context, kind, target string) error {
	cliPath, err := s.kicadCLI()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, kicadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, cliPath, kind, "upgrade", "--force", target)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("kicad-cli %s upgrade: %w: %s", kind, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// fileVersion returns the (version N) of a KiCad file's root list.
func fileVersion(content []byte) (string, error) {
	root, err := sexpr.ParseOne(content)
	if err != nil {
		return "", err
	}
	for _, version := range sexpr.Children(root, "version") {
		return sexpr.Arg(version, 1), nil
	}
	return "", fmt.Errorf("no (version …)")
}

// versionRefusal returns why a file saved with version can't be written into, or "".
func versionRefusal(version, want string) string {
	if version == want {
		return ""
	}
	got, errGot := strconv.Atoi(version)
	wanted, errWant := strconv.Atoi(want)
	switch {
	case errGot != nil || errWant != nil:
		return fmt.Sprintf("unknown format version %q; Kidra writes %s", version, want)
	case got < wanted:
		return fmt.Sprintf("saved by an older KiCad (format %s, Kidra writes %s); open and save it in KiCad 10 first", version, want)
	default:
		return fmt.Sprintf("saved by a newer KiCad (format %s, Kidra writes %s)", version, want)
	}
}

// checkSymbolFile checks a .kicad_sym target: its version, then whether a KiCad re-save
// keeps it byte-identical (`sym upgrade --force` sorts the symbols, so a library not
// saved in KiCad's order would be reordered by an insert). The result is cached by
// the file's blob id. It returns the refusal reason, "" when the file may be written.
func (s *Service) checkSymbolFile(ctx context.Context, content []byte) (string, error) {
	id := blobID(content)
	s.mu.Lock()
	reason, ok := s.orderChecks[id]
	s.mu.Unlock()
	if ok {
		return reason, nil
	}
	reason, err := s.computeSymbolFileCheck(ctx, content)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.orderChecks[id] = reason
	s.mu.Unlock()
	return reason, nil
}

func (s *Service) computeSymbolFileCheck(ctx context.Context, content []byte) (string, error) {
	version, err := fileVersion(content)
	if err != nil {
		return "unreadable: " + err.Error(), nil
	}
	if reason := versionRefusal(version, SymbolLibVersion); reason != "" {
		return reason, nil
	}
	dir, err := os.MkdirTemp("", "kidra-order-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "check.kicad_sym")
	if err := os.WriteFile(file, content, 0o644); err != nil {
		return "", err
	}
	if err := s.upgrade(ctx, "sym", file); err != nil {
		return "", err
	}
	resaved, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(resaved, content) {
		return "not saved in KiCad's order: a KiCad re-save changes it, so an insert would rewrite more than the new symbol; use the import library", nil
	}
	return "", nil
}
