package web

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestValidateDownloadURL(t *testing.T) {
	valid := []string{
		"https://example.com/datasheet.pdf",
		"http://example.com:8080/a/b.step?x=1",
	}
	for _, raw := range valid {
		if _, err := validateDownloadURL(raw); err != nil {
			t.Errorf("%q: unexpected error %v", raw, err)
		}
	}
	invalid := []string{
		"",
		"example.com/file.pdf",
		"/relative/path",
		"file:///etc/passwd",
		"ftp://example.com/file",
		"gopher://example.com/",
		"http://",
		"https://user:secret@example.com/file.pdf",
		"javascript:alert(1)",
	}
	for _, raw := range invalid {
		if _, err := validateDownloadURL(raw); err == nil {
			t.Errorf("%q: expected an error", raw)
		}
	}
}

func TestIsPublicIP(t *testing.T) {
	cases := map[string]bool{
		"8.8.8.8":          true,
		"93.184.216.34":    true,
		"2606:4700::1111":  true,
		"127.0.0.1":        false,
		"127.1.2.3":        false,
		"::1":              false,
		"10.0.0.1":         false,
		"172.16.5.4":       false,
		"192.168.1.10":     false,
		"169.254.169.254":  false, // cloud metadata
		"100.64.0.1":       false, // carrier-grade NAT
		"0.0.0.0":          false,
		"0.1.2.3":          false,
		"fd00::1":          false,
		"fe80::1":          false,
		"::ffff:127.0.0.1": false,
		"224.0.0.1":        false,
	}
	for raw, want := range cases {
		if got := isPublicIP(net.ParseIP(raw)); got != want {
			t.Errorf("isPublicIP(%s) = %v, want %v", raw, got, want)
		}
	}
	if isPublicIP(nil) {
		t.Error("nil IP must not be public")
	}
}

func TestDownloadClientRefusesPrivateTargets(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	_, err := newDownloadClient(false).Get(server.URL)
	if !errors.Is(err, errPrivateTarget) {
		t.Fatalf("loopback download: got %v, want errPrivateTarget", err)
	}

	response, err := newDownloadClient(true).Get(server.URL)
	if err != nil {
		t.Fatalf("allowPrivate download failed: %v", err)
	}
	response.Body.Close()
}

func TestDownloadClientRefusesNonHTTPRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
	}))
	defer server.Close()
	if _, err := newDownloadClient(true).Get(server.URL); err == nil {
		t.Fatal("redirect to file:// must fail")
	}
}
