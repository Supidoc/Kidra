package githost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// recorded is one recorded API exchange: the expected request and the answer.
type recorded struct {
	method, path string // path as sent, escapes included
	header       map[string]string
	body         map[string]any // expected JSON body; nil for none
	status       int
	answer       string
}

func serve(t *testing.T, exchanges []recorded) *httptest.Server {
	t.Helper()
	next := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if next >= len(exchanges) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.EscapedPath())
			w.WriteHeader(500)
			return
		}
		want := exchanges[next]
		next++
		if r.Method != want.method || r.URL.EscapedPath() != want.path {
			t.Errorf("request = %s %s, want %s %s", r.Method, r.URL.EscapedPath(), want.method, want.path)
		}
		for key, value := range want.header {
			if got := r.Header.Get(key); got != value {
				t.Errorf("header %s = %q, want %q", key, got, value)
			}
		}
		if want.body != nil {
			data, _ := io.ReadAll(r.Body)
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Errorf("body: %v", err)
			}
			for key, value := range want.body {
				if got[key] != value {
					t.Errorf("body %s = %v, want %v", key, got[key], value)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(want.status)
		_, _ = io.WriteString(w, want.answer)
	}))
	t.Cleanup(func() {
		server.Close()
		if next != len(exchanges) {
			t.Errorf("%d of %d recorded requests made", next, len(exchanges))
		}
	})
	return server
}

// UT-80: GitHub, GitLab and Gitea against recorded API answers: PR opened, states read.
func TestUT80GitHub(t *testing.T) {
	server := serve(t, []recorded{
		{method: "POST", path: "/repos/acme/lib/pulls",
			header: map[string]string{"Authorization": "Bearer tok", "Accept": "application/vnd.github+json"},
			body:   map[string]any{"head": "kidra/pull/a1", "base": "main", "title": "Import LM317", "body": "from p"},
			status: 201, answer: `{"number":42,"html_url":"https://github.com/acme/lib/pull/42","state":"open","merged":false}`},
		{method: "GET", path: "/repos/acme/lib/pulls/42", status: 200,
			answer: `{"number":42,"state":"open","merged":false,"merged_at":null,"merge_commit_sha":"e3b0c442"}`},
		{method: "GET", path: "/repos/acme/lib/pulls/42", status: 200,
			answer: `{"number":42,"state":"closed","merged":true,"merged_at":"2026-12-17T10:00:00Z","merge_commit_sha":"6dcd4ce23d88e2ee9568ba546c007c63d9131c1b"}`},
		{method: "GET", path: "/repos/acme/lib/pulls/42", status: 200,
			answer: `{"number":42,"state":"closed","merged":false,"merged_at":null,"merge_commit_sha":"e3b0c442"}`},
	})
	host, err := New(Config{Kind: KindGitHub, APIURL: server.URL, Repo: "acme/lib", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	checkFlow(t, host, PR{Number: 42, URL: "https://github.com/acme/lib/pull/42", Branch: "kidra/pull/a1", Base: "main"},
		"6dcd4ce23d88e2ee9568ba546c007c63d9131c1b")
}

func TestUT80GitLab(t *testing.T) {
	server := serve(t, []recorded{
		{method: "POST", path: "/api/v4/projects/group%2Fsub%2Flib/merge_requests",
			header: map[string]string{"PRIVATE-TOKEN": "tok"},
			body:   map[string]any{"source_branch": "kidra/pull/a1", "target_branch": "main", "title": "Import LM317", "description": "from p"},
			status: 201, answer: `{"id":901,"iid":7,"web_url":"https://gitlab.example.com/group/sub/lib/-/merge_requests/7","state":"opened"}`},
		{method: "GET", path: "/api/v4/projects/group%2Fsub%2Flib/merge_requests/7", status: 200,
			answer: `{"iid":7,"state":"opened","merge_commit_sha":null}`},
		{method: "GET", path: "/api/v4/projects/group%2Fsub%2Flib/merge_requests/7", status: 200,
			answer: `{"iid":7,"state":"merged","merge_commit_sha":null,"squash_commit_sha":"0a1b2c3d"}`},
		{method: "GET", path: "/api/v4/projects/group%2Fsub%2Flib/merge_requests/7", status: 200,
			answer: `{"iid":7,"state":"closed","merge_commit_sha":null}`},
	})
	host, err := New(Config{Kind: KindGitLab, APIURL: server.URL, Repo: "group/sub/lib", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	checkFlow(t, host, PR{Number: 7, URL: "https://gitlab.example.com/group/sub/lib/-/merge_requests/7", Branch: "kidra/pull/a1", Base: "main"},
		"0a1b2c3d")
}

func TestUT80Gitea(t *testing.T) {
	server := serve(t, []recorded{
		{method: "POST", path: "/api/v1/repos/acme/lib/pulls",
			header: map[string]string{"Authorization": "token tok"},
			body:   map[string]any{"head": "kidra/pull/a1", "base": "main", "title": "Import LM317", "body": "from p"},
			status: 201, answer: `{"id":3,"number":3,"html_url":"https://gitea.example.com/acme/lib/pulls/3","state":"open","merged":false}`},
		{method: "GET", path: "/api/v1/repos/acme/lib/pulls/3", status: 200,
			answer: `{"number":3,"state":"open","merged":false,"merge_commit_sha":null}`},
		{method: "GET", path: "/api/v1/repos/acme/lib/pulls/3", status: 200,
			answer: `{"number":3,"state":"closed","merged":true,"merge_commit_sha":"abcdef12"}`},
		{method: "GET", path: "/api/v1/repos/acme/lib/pulls/3", status: 200,
			answer: `{"number":3,"state":"closed","merged":false,"merge_commit_sha":null}`},
	})
	host, err := New(Config{Kind: KindGitea, APIURL: server.URL + "/api/v1", Repo: "acme/lib", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	checkFlow(t, host, PR{Number: 3, URL: "https://gitea.example.com/acme/lib/pulls/3", Branch: "kidra/pull/a1", Base: "main"},
		"abcdef12")
}

// checkFlow opens a pull request, then reads open, merged and closed.
func checkFlow(t *testing.T, host Host, wantPR PR, mergeCommit string) {
	t.Helper()
	ctx := context.Background()
	pr, err := host.OpenPullRequest(ctx, "kidra/pull/a1", "main", "Import LM317", "from p")
	if err != nil {
		t.Fatal(err)
	}
	if pr != wantPR {
		t.Fatalf("PR = %+v, want %+v", pr, wantPR)
	}
	for _, want := range []PRState{{State: StateOpen}, {State: StateMerged, MergeCommit: mergeCommit}, {State: StateClosed}} {
		got, err := host.State(ctx, pr)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("state = %+v, want %+v", got, want)
		}
	}
}

func TestHTTPErrorAndConfig(t *testing.T) {
	server := serve(t, []recorded{
		{method: "POST", path: "/repos/acme/lib/pulls", status: 422,
			answer: `{"message":"Validation Failed","errors":[{"message":"A pull request already exists for acme:kidra/pull/a1."}]}`},
	})
	host, err := New(Config{Kind: KindGitHub, APIURL: server.URL, Repo: "acme/lib", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = host.OpenPullRequest(context.Background(), "kidra/pull/a1", "main", "t", "b")
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 422 {
		t.Fatalf("err = %v, want HTTP 422", err)
	}
	for _, config := range []Config{
		{Kind: KindGitHub, APIURL: server.URL, Repo: "lib"},
		{Kind: KindGitHub, Repo: "acme/lib"},
		{Kind: "bitbucket", APIURL: server.URL, Repo: "acme/lib"},
	} {
		if _, err := New(config); err == nil {
			t.Errorf("New(%+v) succeeded", config)
		}
	}
}

// A redirect to another host is refused for every host kind, so the token never leaves
// the API's host; a redirect within the host is followed.
func TestRedirects(t *testing.T) {
	for _, kind := range []Kind{KindGitHub, KindGitLab, KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			leaked := ""
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				leaked = r.Header.Get("PRIVATE-TOKEN") + r.Header.Get("Authorization")
				_, _ = io.WriteString(w, `{"state":"open"}`)
			}))
			defer other.Close()
			otherURL := strings.Replace(other.URL, "127.0.0.1", "localhost", 1) // another host name
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/1") {
					http.Redirect(w, r, otherURL+r.URL.Path, http.StatusMovedPermanently)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/2") {
					http.Redirect(w, r, strings.TrimSuffix(r.URL.Path, "/2")+"/3", http.StatusMovedPermanently)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"state":"open"}`)
			}))
			defer api.Close()
			host, err := New(Config{Kind: kind, APIURL: api.URL, Repo: "grp/lib", Token: "SECRET"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := host.State(context.Background(), PR{Number: 1}); !errors.Is(err, ErrCrossHostRedirect) {
				t.Fatalf("cross-host redirect: err = %v", err)
			}
			if leaked != "" {
				t.Fatalf("token sent to another host: %q", leaked)
			}
			if state, err := host.State(context.Background(), PR{Number: 2}); err != nil || state.State != StateOpen {
				t.Fatalf("same-host redirect: %+v, %v", state, err)
			}
		})
	}
}
