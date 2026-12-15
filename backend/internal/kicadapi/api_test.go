package kicadapi

import (
	"crypto/tls"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"kidra/internal/parts"

	"github.com/pocketbase/pocketbase/core"
)

func TestRequestBaseURL(t *testing.T) {
	request := httptest.NewRequest("GET", "http://kidra.local:8090/kicad-api/v1/parts/x.json", nil)
	if got := requestBaseURL(request); got != "http://kidra.local:8090" {
		t.Errorf("plain: %q", got)
	}
	request.TLS = &tls.ConnectionState{}
	if got := requestBaseURL(request); got != "https://kidra.local:8090" {
		t.Errorf("tls: %q", got)
	}
	request.TLS = nil
	request.Header.Set("X-Forwarded-Proto", "HTTPS, http")
	request.Header.Set("X-Forwarded-Host", "parts.example.com")
	if got := requestBaseURL(request); got != "https://parts.example.com" {
		t.Errorf("forwarded: %q", got)
	}
	request.Header.Set("X-Forwarded-Proto", "javascript")
	if got := requestBaseURL(request); got != "http://parts.example.com" {
		t.Errorf("bogus proto: %q", got)
	}
}

func TestAttachmentURL(t *testing.T) {
	collection := core.NewBaseCollection("attachments")
	collection.Id = "pbc_1874485341"
	record := core.NewRecord(collection)
	record.Id = "abc123"
	record.Set("file", "LM 358_ds.pdf")
	record.Set("url", "https://vendor.example/ds.pdf")
	want := "https://kidra.example/api/files/pbc_1874485341/abc123/LM%20358_ds.pdf"
	if got := attachmentURL("https://kidra.example/", record); got != want {
		t.Errorf("file url = %q, want %q", got, want)
	}
	record.Set("file", "")
	if got := attachmentURL("https://kidra.example", record); got != "https://vendor.example/ds.pdf" {
		t.Errorf("url fallback = %q", got)
	}
}

func TestFieldObjectKeepsOrder(t *testing.T) {
	data, err := json.Marshal(fieldObject(parts.Fields{
		{Name: "Value", Value: "10k", Visible: true},
		{Name: "Zeta", Value: "z"},
		{Name: "Alpha", Value: "a"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"Value":{"value":"10k","visible":"true"},"Zeta":{"value":"z","visible":"false"},"Alpha":{"value":"a","visible":"false"}}`
	if string(data) != want {
		t.Errorf("json = %s", data)
	}
}
