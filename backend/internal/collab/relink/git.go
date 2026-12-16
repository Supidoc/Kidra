package relink

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Git finds the folders of the repository a project lives in.
type Git interface {
	// TopLevel returns the working tree root of the repository that holds dir.
	TopLevel(ctx context.Context, dir string) (string, error)
	// GitPath returns the absolute path of `git rev-parse --git-path <name>` for the
	// repository at dir (worktree aware).
	GitPath(ctx context.Context, dir, name string) (string, error)
}

// GitCLI runs git from KIDRA_GIT or the PATH, without prompts, like internal/gitrepo.
type GitCLI struct{}

func (GitCLI) run(ctx context.Context, dir string, args ...string) (string, error) {
	name := "git"
	if configured := strings.TrimSpace(os.Getenv("KIDRA_GIT")); configured != "" {
		name = configured
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("git not found (set KIDRA_GIT or add git to PATH): %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// TopLevel runs `git rev-parse --show-toplevel`.
func (g GitCLI) TopLevel(ctx context.Context, dir string) (string, error) {
	out, err := g.run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("relink: the project must be in a git repository: %w", err)
	}
	return filepath.FromSlash(out), nil
}

// GitPath runs `git rev-parse --git-path <name>`; a relative answer is relative to dir.
func (g GitCLI) GitPath(ctx context.Context, dir, name string) (string, error) {
	out, err := g.run(ctx, dir, "rev-parse", "--git-path", name)
	if err != nil {
		return "", err
	}
	path := filepath.FromSlash(out)
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return path, nil
}
