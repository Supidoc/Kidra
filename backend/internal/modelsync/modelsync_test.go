package modelsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func hashOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// fakeServer serves the records API and file downloads for the given id -> (file name, content).
// Like PocketBase with a protected file field, a download needs ?token= with a file token
// from POST /api/files/token (which needs the auth token); the auth header alone is refused.
func fakeServer(t *testing.T, files map[string][2]string, downloads *atomic.Int32) *httptest.Server {
	return fakeServerCounting(t, files, downloads, new(atomic.Int32))
}

// fakeServerCounting is fakeServer that also counts the issued file tokens in tokens.
func fakeServerCounting(t *testing.T, files map[string][2]string, downloads, tokens *atomic.Int32) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	var issued sync.Map
	mux.HandleFunc("POST /api/files/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		token := fmt.Sprintf("file-token-%d", tokens.Add(1))
		issued.Store(token, true)
		fmt.Fprintf(w, `{"token":%q}`, token)
	})
	mux.HandleFunc("/api/collections/attachments/records", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		items := []string{}
		for id, f := range files {
			items = append(items, fmt.Sprintf(`{"id":%q,"file":%q,"contentHash":%q}`, id, f[0], hashOf(f[1])))
		}
		fmt.Fprintf(w, `{"page":1,"totalPages":1,"items":[%s]}`, strings.Join(items, ","))
	})
	mux.HandleFunc("/api/files/attachments/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/files/attachments/"), "/")
		f, ok := files[parts[0]]
		// Single use, so a run must request a token per download.
		_, valid := issued.LoadAndDelete(r.URL.Query().Get("token"))
		if !ok || !valid {
			http.NotFound(w, r)
			return
		}
		downloads.Add(1)
		fmt.Fprint(w, f[1])
	})
	mux.HandleFunc("/api/collections/users/auth-with-password", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"token":"token"}`)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestSync(t *testing.T) {
	var downloads atomic.Int32
	files := map[string][2]string{"a1": {"Part_x1.step", "solid a"}, "b2": {"Other_y2.WRL", "solid b"}}
	server := fakeServer(t, files, &downloads)
	dir := filepath.Join(t.TempDir(), "models")
	client := &Client{URL: server.URL, Token: "token"}
	ctx := context.Background()

	result, err := client.Sync(ctx, dir)
	if err != nil || result.Downloaded != 2 || len(result.Failed) != 0 {
		t.Fatalf("first sync: %+v, %v", result, err)
	}
	for _, f := range files {
		got, err := os.ReadFile(filepath.Join(dir, hashOf(f[1])+"."+strings.ToLower(filepath.Ext(f[0])[1:])))
		if err != nil || string(got) != f[1] {
			t.Errorf("file %q: %q, %v", f[0], got, err)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", entry.Name())
		}
	}

	// A second run skips what is present; a foreign file survives.
	foreign := filepath.Join(dir, "mine.step")
	if err := os.WriteFile(foreign, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	downloads.Store(0)
	if result, err = client.Sync(ctx, dir); err != nil || result.Skipped != 2 || result.Downloaded != 0 || downloads.Load() != 0 {
		t.Fatalf("second sync: %+v, %v, %d downloads", result, err, downloads.Load())
	}

	// A corrupted file is replaced; a model gone from the server is removed, only if we wrote it.
	corrupt := filepath.Join(dir, hashOf("solid a")+".step")
	if err := os.WriteFile(corrupt, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	delete(files, "b2")
	if result, err = client.Sync(ctx, dir); err != nil || result.Downloaded != 1 || result.Removed != 1 {
		t.Fatalf("third sync: %+v, %v", result, err)
	}
	if got, _ := os.ReadFile(corrupt); string(got) != "solid a" {
		t.Errorf("corrupt file not replaced: %q", got)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("foreign file was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, hashOf("solid b")+".wrl")); !os.IsNotExist(err) {
		t.Errorf("stale file still present: %v", err)
	}
}

func TestSyncRejectsHashMismatch(t *testing.T) {
	var downloads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/collections/attachments/records", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"totalPages":1,"items":[{"id":"a","file":"x.step","contentHash":%q}]}`, hashOf("expected"))
	})
	mux.HandleFunc("POST /api/files/token", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"token":"ft"}`)
	})
	mux.HandleFunc("/api/files/attachments/", func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		fmt.Fprint(w, "tampered")
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	dir := t.TempDir()
	result, err := (&Client{URL: server.URL, Token: "t"}).Sync(context.Background(), dir)
	if err != nil || len(result.Failed) != 1 || result.Downloaded != 0 {
		t.Fatalf("%+v, %v", result, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 || entries[0].Name() != ManifestName {
		t.Errorf("only the manifest may exist, got %v", entries)
	}
}

func TestLoginAndUnauthorized(t *testing.T) {
	var downloads atomic.Int32
	server := fakeServer(t, map[string][2]string{"a": {"x.step", "s"}}, &downloads)
	dir := t.TempDir()

	if _, err := (&Client{URL: server.URL, Token: "bad"}).Sync(context.Background(), dir); err != ErrUnauthorized {
		t.Errorf("bad token: %v", err)
	}
	client := &Client{URL: server.URL, Token: "expired", Email: "a@b.c", Password: "pw"}
	if result, err := client.Sync(context.Background(), dir); err != nil || result.Downloaded != 1 {
		t.Errorf("re-login: %+v, %v", result, err)
	}
}

func TestFileTokenPerDownload(t *testing.T) {
	var downloads, tokens atomic.Int32
	server := fakeServerCounting(t, map[string][2]string{"a": {"x.step", "s"}, "b": {"y.wrl", "w"}}, &downloads, &tokens)
	client := &Client{URL: server.URL, Token: "token"}
	ctx := context.Background()

	token, err := client.FileToken(ctx)
	if err != nil || !strings.HasPrefix(token, "file-token-") {
		t.Fatalf("file token: %q, %v", token, err)
	}
	if _, err := (&Client{URL: server.URL, Token: "bad"}).FileToken(ctx); err != ErrUnauthorized {
		t.Errorf("file token with a bad auth token: %v", err)
	}

	// The download URL from List has no token; only the request carries one.
	models, err := client.List(ctx)
	if err != nil || len(models) != 2 {
		t.Fatalf("list: %+v, %v", models, err)
	}
	for _, model := range models {
		if strings.Contains(model.DownloadURL, "token=") {
			t.Errorf("download URL carries a token: %s", model.DownloadURL)
		}
		response, err := http.Get(model.DownloadURL)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("download without file token: %d", response.StatusCode)
		}
	}
	tokens.Store(0)
	result, err := client.Sync(ctx, t.TempDir())
	if err != nil || result.Downloaded != 2 || downloads.Load() != 2 || tokens.Load() != 2 {
		t.Fatalf("sync: %+v, %v, %d downloads, %d file tokens", result, err, downloads.Load(), tokens.Load())
	}
}

// A failed download must not print the file token: a connection error (*url.Error)
// carries the request URL.
func TestDownloadErrorHidesFileToken(t *testing.T) {
	const secret = "secret-file-token"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/collections/attachments/records", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"totalPages":1,"items":[{"id":"a","file":"x.step","contentHash":%q}]}`, hashOf("s"))
	})
	mux.HandleFunc("POST /api/files/token", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"token":%q}`, secret)
	})
	mux.HandleFunc("/api/files/attachments/", func(w http.ResponseWriter, r *http.Request) {
		connection, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		connection.Close() // drop the connection without an answer
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	result, err := (&Client{URL: server.URL, Token: "t"}).Sync(context.Background(), t.TempDir())
	if err != nil || len(result.Failed) != 1 {
		t.Fatalf("%+v, %v", result, err)
	}
	message := result.Failed[0].Error()
	if strings.Contains(message, secret) || strings.Contains(message, "token=") {
		t.Errorf("error leaks the file token: %s", message)
	}
	if !strings.Contains(message, "/api/files/attachments/a/x.step") {
		t.Errorf("error lost the download URL: %s", message)
	}
}

func TestWithToken(t *testing.T) {
	got, err := withToken("https://kidra.example/api/files/attachments/a/x%20y.step", "a.b+c")
	if err != nil || got != "https://kidra.example/api/files/attachments/a/x%20y.step?token=a.b%2Bc" {
		t.Errorf("withToken = %q, %v", got, err)
	}
}
