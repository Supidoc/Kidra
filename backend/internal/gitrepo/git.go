package gitrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Git runs the git command-line tool. Kidra uses the CLI rather than a Go library
// because plumbing commits, Git LFS and the member's own git configuration (credential
// helpers, signing) are only available there.
type Git struct {
	path string
}

// commandTimeout bounds every git call; a clone of a large library with LFS files is
// the slowest one.
const commandTimeout = 10 * time.Minute

// LookupGit resolves git from KIDRA_GIT, falling back to the PATH.
func LookupGit() (*Git, error) {
	name := "git"
	if configured := strings.TrimSpace(os.Getenv("KIDRA_GIT")); configured != "" {
		name = configured
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return nil, fmt.Errorf("git not found (set KIDRA_GIT or add git to PATH): %w", err)
	}
	return &Git{path: path}, nil
}

// HasLFS reports whether git-lfs is installed.
func (g *Git) HasLFS(ctx context.Context) bool {
	_, err := g.run(ctx, "", "lfs", "version")
	return err == nil
}

// GitError is a failed git call with its output.
type GitError struct {
	Args     []string
	ExitCode int
	Stderr   string
}

func (e *GitError) Error() string {
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.Args, " "), e.ExitCode, e.Stderr)
}

// run executes git in dir (the current directory when empty) and returns its trimmed
// stdout. git never prompts: a missing credential fails instead of hanging the sync.
func (g *Git) run(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := g.output(ctx, dir, args...)
	return strings.TrimSpace(string(out)), err
}

// output is run without trimming, for file content.
func (g *Git) output(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, g.path, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", // no username/password prompt
		"GIT_ASKPASS=",          // no GUI prompt either
		"SSH_ASKPASS=",
		"LC_ALL=C", // stable messages for logs
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("git %s: timed out after %s", strings.Join(args, " "), commandTimeout)
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, &GitError{Args: args, ExitCode: exitErr.ExitCode(), Stderr: strings.TrimSpace(stderr.String())}
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

// exitCode returns the exit code of a failed git call, or -1.
func exitCode(err error) int {
	var gitErr *GitError
	if errors.As(err, &gitErr) {
		return gitErr.ExitCode
	}
	return -1
}
