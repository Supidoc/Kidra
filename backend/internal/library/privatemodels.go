package library

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path/filepath"
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// Private 3D models are attachments of kind 3d-model that are not redistributable. A
// footprint refers to one as ${KIDRA_PRIVATE_3DMODELS}/<contentHash>.<ext>; the preview
// reads it from the instance's storage and `kidra models sync` copies it to members.

// RegisterAttachmentHooks makes the server the only source of attachments.contentHash:
// it is the sha256 (hex) of the uploaded file, whatever the client sends.
func RegisterAttachmentHooks(app core.App) {
	app.OnRecordCreate("attachments").BindFunc(func(e *core.RecordEvent) error {
		if err := setContentHash(e.Record); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnRecordUpdate("attachments").BindFunc(func(e *core.RecordEvent) error {
		if err := setContentHash(e.Record); err != nil {
			return err
		}
		return e.Next()
	})
}

// setContentHash hashes a newly uploaded file; without one it keeps the stored hash (and
// clears it when the file is gone).
func setContentHash(record *core.Record) error {
	if files := record.GetUnsavedFiles("file"); len(files) > 0 {
		reader, err := files[0].Reader.Open()
		if err != nil {
			return err
		}
		defer reader.Close()
		digest := sha256.New()
		if _, err := io.Copy(digest, reader); err != nil {
			return err
		}
		record.Set("contentHash", hex.EncodeToString(digest.Sum(nil)))
		return nil
	}
	if record.GetString("file") == "" {
		record.Set("contentHash", "")
		return nil
	}
	record.Set("contentHash", record.Original().GetString("contentHash"))
	return nil
}

// findPrivateModel returns the 3d-model attachment with this content hash and file extension.
func findPrivateModel(app core.App, hash string, ext string) (*core.Record, error) {
	records, err := app.FindRecordsByFilter("attachments", `kind = "3d-model" && contentHash = {:hash} && file != ""`,
		"created", 0, 0, map[string]any{"hash": hash})
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if strings.EqualFold(strings.TrimPrefix(filepath.Ext(record.GetString("file")), "."), ext) {
			return record, nil
		}
	}
	return nil, nil
}
