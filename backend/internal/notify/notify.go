// Package notify is the message center: it records what a member should know while nobody
// has Kidra open. A notice stands for one problem or event and is identified by its key
// (and user), so a check that runs every few minutes updates one notice instead of adding
// new ones, and the notice resolves itself when the problem goes away. Producers must not
// fail because of a notice: they log the returned errors and carry on.
package notify

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
)

const (
	CollectionName = "notifications"
	maxBodyLength  = 10000 // the body field's limit
)

// Severity and source values of the notifications collection.
const (
	SeverityInfo    = "info"
	SeverityWarning = "warning"
	SeverityError   = "error"

	SourceLibrary = "library"
	SourceParts   = "parts"
	SourceSystem  = "system"
	SourceProject = "project"
	SourceAgent   = "agent"
)

// Notice is one problem or event. An empty User addresses everyone.
type Notice struct {
	Key, Severity, Source, Title, Body, Link, User string
}

// mu serializes the read-modify-write of notices (count, readBy).
var mu sync.Mutex

func severityRank(severity string) int {
	switch severity {
	case SeverityError:
		return 2
	case SeverityWarning:
		return 1
	}
	return 0
}

func truncate(body string) string {
	if len(body) <= maxBodyLength {
		return body
	}
	return strings.ToValidUTF8(body[:maxBodyLength-3], "") + "..."
}

// Raise creates the notice or updates the one with the same key and user: the count rises,
// lastSeen is renewed and title, body and link are replaced. A resolved notice is reopened
// and a rising severity makes it unread again, both by clearing readBy.
func Raise(app core.App, n Notice) error {
	if n.Key == "" {
		return errors.New("notice without key")
	}
	mu.Lock()
	defer mu.Unlock()

	now := types.NowDateTime()
	record, err := app.FindFirstRecordByFilter(CollectionName, "key = {:key} && user = {:user}", dbx.Params{"key": n.Key, "user": n.User})
	if errors.Is(err, sql.ErrNoRows) {
		collection, err := app.FindCollectionByNameOrId(CollectionName)
		if err != nil {
			return err
		}
		record = core.NewRecord(collection)
		record.Set("key", n.Key)
		record.Set("user", n.User)
		record.Set("count", 1)
		record.Set("firstSeen", now)
	} else if err != nil {
		return fmt.Errorf("find notice %q: %w", n.Key, err)
	} else {
		record.Set("count", record.GetInt("count")+1)
		if !record.GetDateTime("resolved").IsZero() {
			record.Set("resolved", nil)
			record.Set("readBy", nil)
		}
		if severityRank(n.Severity) > severityRank(record.GetString("severity")) {
			record.Set("readBy", nil)
		}
	}
	record.Set("severity", n.Severity)
	record.Set("source", n.Source)
	record.Set("title", n.Title)
	record.Set("body", truncate(n.Body))
	record.Set("link", n.Link)
	record.Set("lastSeen", now)
	return app.Save(record)
}

// Resolve resolves the active notices with this key (of all users).
func Resolve(app core.App, key string) error {
	return resolveWhere(app, "key = {:key}", dbx.Params{"key": key}, nil)
}

// ResolveMissing resolves every active notice whose key starts with prefix and is not in
// raised. A check calls it at the end of each run with the keys it raised.
func ResolveMissing(app core.App, prefix string, raised []string) error {
	keep := map[string]bool{}
	for _, key := range raised {
		keep[key] = true
	}
	return resolveWhere(app, "key ~ {:prefix}", dbx.Params{"prefix": escapeLike(prefix) + "%"}, func(record *core.Record) bool {
		key := record.GetString("key")
		return strings.HasPrefix(key, prefix) && !keep[key]
	})
}

// escapeLike makes a prefix literal for PocketBase's `~` operator, which treats % and _ as
// wildcards.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func resolveWhere(app core.App, filter string, params dbx.Params, accept func(*core.Record) bool) error {
	mu.Lock()
	defer mu.Unlock()

	records, err := app.FindRecordsByFilter(CollectionName, "resolved = '' && ("+filter+")", "", 0, 0, params)
	if err != nil {
		return fmt.Errorf("find active notices: %w", err)
	}
	now := types.NowDateTime()
	var errs []error
	for _, record := range records {
		if accept != nil && !accept(record) {
			continue
		}
		record.Set("resolved", now)
		if err := app.Save(record); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// cleanupAfter is how long resolved and info notices are kept.
const cleanupAfter = 30 * 24 * time.Hour

// Cleanup deletes notices that were resolved, and info notices last seen, more than 30 days ago.
func Cleanup(app core.App, now time.Time) error {
	cutoff := now.Add(-cleanupAfter).UTC().Format(types.DefaultDateLayout)
	records, err := app.FindRecordsByFilter(CollectionName,
		"(resolved != '' && resolved < {:cutoff}) || (severity = 'info' && lastSeen < {:cutoff})",
		"", 0, 0, dbx.Params{"cutoff": cutoff})
	if err != nil {
		return fmt.Errorf("find old notices: %w", err)
	}
	var errs []error
	for _, record := range records {
		if err := app.Delete(record); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
