package history

import (
	"context"
	"io"

	"kidra/internal/gitrepo"
)

// Repo runs git commands in one working tree. History only reads; package snapshot
// also writes objects through a private index (Call.Env).
type Repo interface {
	// Git runs git with args in the working tree and returns its stdout; a non-zero
	// exit is an error (*gitrepo.GitError for the CLI).
	Git(ctx context.Context, c Call, args ...string) ([]byte, error)
}

// Call holds the optional input of one git call.
type Call struct {
	Stdin io.Reader
	Env   []string // extra KEY=VALUE entries
}

// CLI is the Repo of a working tree, run with the git command-line tool.
type CLI struct {
	G   *gitrepo.Git
	Dir string // any folder inside the working tree
}

// Git implements Repo. Optional locks are off, so reading never takes index.lock
// from the member's own git commands.
func (c CLI) Git(ctx context.Context, call Call, args ...string) ([]byte, error) {
	return c.G.Exec(ctx, gitrepo.Cmd{
		Dir:   c.Dir,
		Args:  args,
		Stdin: call.Stdin,
		Env:   append([]string{"GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS=1"}, call.Env...),
	})
}
