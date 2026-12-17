package snapshot

import (
	"context"
	"sync"
)

// OwnRecord is what the instance says about an own part cheaply, without building its
// data form.
type OwnRecord struct {
	Exists bool
	Active bool
	// RecordVersion is the part's server-owned version (A5): bumped on every change of
	// the part or of a record it reaches (ratings, distributors, master data).
	RecordVersion int
}

// OwnSource is the instance side of the own version cache.
type OwnSource interface {
	Records(ctx context.Context, ids []string) (map[string]OwnRecord, error)
	// LibraryCommit is the commit of the library the symbols and footprints are read
	// from; a library change can change every own version.
	LibraryCommit(ctx context.Context) (string, error)
	// Version builds the own version (ownform.Version).
	Version(ctx context.Context, id string) (string, error)
}

// OwnCache implements OwnVersions over an OwnSource, computing an own version only when
// the part id, its record version or the library commit changed (module 2, "Own
// version"). It relies on A5 bumping the record version on every change of a field
// ownform reads, on the part or on any record the part reaches; a change A5 misses
// leaves a stale own version here. It is safe for concurrent use.
type OwnCache struct {
	Source OwnSource

	mu sync.Mutex
	m  map[string]ownEntry // by own part id
}

type ownEntry struct {
	recordVersion int
	library       string
	version       string
}

// Own implements OwnVersions.
func (c *OwnCache) Own(ctx context.Context, ids []string) (map[string]Own, error) {
	records, err := c.Source.Records(ctx, ids)
	if err != nil {
		return nil, err
	}
	library, err := c.Source.LibraryCommit(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Own, len(records))
	for _, id := range ids {
		rec, ok := records[id]
		if !ok || !rec.Exists {
			continue
		}
		c.mu.Lock()
		e, hit := c.m[id]
		c.mu.Unlock()
		hit = hit && e.recordVersion == rec.RecordVersion && e.library == library
		v := e.version
		if !hit {
			if v, err = c.Source.Version(ctx, id); err != nil {
				return nil, err
			}
			c.mu.Lock()
			if c.m == nil {
				c.m = map[string]ownEntry{}
			}
			c.m[id] = ownEntry{rec.RecordVersion, library, v}
			c.mu.Unlock()
		}
		out[id] = Own{Exists: true, Active: rec.Active, Version: v}
	}
	return out, nil
}
