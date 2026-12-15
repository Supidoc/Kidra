package library

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/filesystem"
)

func newAttachment(t *testing.T, app core.App, content string, clientHash string) *core.Record {
	t.Helper()
	collection, err := app.FindCollectionByNameOrId("attachments")
	if err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(collection)
	record.Set("name", "model")
	record.Set("kind", "3d-model")
	record.Set("contentHash", clientHash)
	file, err := filesystem.NewFileFromBytes([]byte(content), "Part.STEP")
	if err != nil {
		t.Fatal(err)
	}
	record.Set("file", file)
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestAttachmentContentHashIsServerComputed(t *testing.T) {
	app := migratedApp(t)
	RegisterAttachmentHooks(app)

	sum := sha256.Sum256([]byte("solid"))
	want := hex.EncodeToString(sum[:])
	record := newAttachment(t, app, "solid", "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff")
	if got := record.GetString("contentHash"); got != want {
		t.Fatalf("contentHash = %q, want %q", got, want)
	}

	// An update without a new file keeps the hash even if the client sends another.
	record, err := app.FindRecordById("attachments", record.Id)
	if err != nil {
		t.Fatal(err)
	}
	record.Set("contentHash", "")
	record.Set("name", "renamed")
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	if got := record.GetString("contentHash"); got != want {
		t.Fatalf("contentHash after update = %q, want %q", got, want)
	}

	found, err := findPrivateModel(app, want, "step")
	if err != nil || found == nil || found.Id != record.Id {
		t.Fatalf("findPrivateModel = %v, %v", found, err)
	}
	if found, _ := findPrivateModel(app, want, "wrl"); found != nil {
		t.Error("a different extension must not match")
	}
	if found, _ := findPrivateModel(app, "00", "step"); found != nil {
		t.Error("an unknown hash must not match")
	}
}
