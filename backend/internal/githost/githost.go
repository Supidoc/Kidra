// Package githost opens pull requests and reads their state on GitHub, GitLab and Gitea
// through their HTTP APIs (detailed design, module 5). It uses only the standard library;
// the instance's token is sent with every request and never logged.
package githost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// PR is one opened pull request (a merge request on GitLab).
type PR struct {
	Number int    // GitHub and Gitea: number; GitLab: iid
	URL    string // web page of the pull request
	Branch string // head branch
	Base   string // branch it merges into
}

// State is the state of a pull request.
type State string

const (
	StateOpen   State = "open"
	StateMerged State = "merged"
	StateClosed State = "closed" // closed without merging
)

// PRState is what State reads.
type PRState struct {
	State State
	// MergeCommit is the commit the merge produced (merged only; may be empty when the
	// host doesn't report it yet).
	MergeCommit string
}

// Host is a git hosting service.
type Host interface {
	OpenPullRequest(ctx context.Context, branch, base, title, body string) (PR, error)
	State(ctx context.Context, pr PR) (PRState, error) // open, merged (merge commit), closed
}

// Kind names a hosting service.
type Kind string

const (
	KindGitHub Kind = "github"
	KindGitLab Kind = "gitlab"
	KindGitea  Kind = "gitea"
)

// Config describes one repository on a host.
type Config struct {
	Kind Kind
	// APIURL is the API root: https://api.github.com, https://gitlab.example.com (the
	// /api/v4 suffix is added), https://gitea.example.com (/api/v1 is added).
	APIURL string
	// Repo is "owner/name" (GitLab: the full project path, groups included).
	Repo  string
	Token string
	// Client is the HTTP client; nil uses one with a 30 s timeout.
	Client *http.Client
}

// New returns the Host for the config.
func New(config Config) (Host, error) {
	if strings.Count(config.Repo, "/") < 1 || strings.HasPrefix(config.Repo, "/") || strings.HasSuffix(config.Repo, "/") {
		return nil, fmt.Errorf("githost: repository %q is not owner/name", config.Repo)
	}
	base := strings.TrimRight(config.APIURL, "/")
	if base == "" {
		return nil, errors.New("githost: no API URL")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	if config.Client != nil {
		copied := *config.Client
		client = &copied
	}
	client.CheckRedirect = sameHostRedirects
	api := apiClient{client: client, token: config.Token}
	switch config.Kind {
	case KindGitHub:
		api.base = base
		api.auth = func(r *http.Request, token string) {
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("Accept", "application/vnd.github+json")
			r.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		}
		return &gitHub{api: api, repo: config.Repo}, nil
	case KindGitea:
		api.base = strings.TrimSuffix(base, "/api/v1") + "/api/v1"
		api.auth = func(r *http.Request, token string) { r.Header.Set("Authorization", "token "+token) }
		return &gitea{api: api, repo: config.Repo}, nil
	case KindGitLab:
		api.base = strings.TrimSuffix(base, "/api/v4") + "/api/v4"
		api.auth = func(r *http.Request, token string) { r.Header.Set("PRIVATE-TOKEN", token) }
		return &gitLab{api: api, project: url.PathEscape(config.Repo)}, nil
	}
	return nil, fmt.Errorf("githost: unknown host kind %q", config.Kind)
}

// ErrCrossHostRedirect: the API redirected to another host. The token is never sent
// there, so the redirect is refused.
var ErrCrossHostRedirect = errors.New("githost: redirect to another host refused")

// sameHostRedirects follows redirects only within the API's host (scheme and port
// included), at most 10, so no credential header reaches another host.
func sameHostRedirects(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("githost: stopped after 10 redirects")
	}
	first := via[0].URL
	if req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
		return fmt.Errorf("%w: %s", ErrCrossHostRedirect, req.URL.Host)
	}
	return nil
}

// HTTPError is a failed API call.
type HTTPError struct {
	Method, Path string
	Status       int
	Body         string // first 512 bytes of the answer
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("githost: %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

type apiClient struct {
	client *http.Client
	base   string
	token  string
	auth   func(*http.Request, string)
}

// call sends a JSON request (body nil: none) and decodes a 2xx JSON answer into out.
func (a apiClient) call(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.token != "" {
		a.auth(req, a.token)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("githost: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		text := string(data)
		if len(text) > 512 {
			text = text[:512]
		}
		return &HTTPError{Method: method, Path: path, Status: resp.StatusCode, Body: strings.TrimSpace(text)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("githost: %s %s: decode answer: %w", method, path, err)
	}
	return nil
}

// GitHub: POST /repos/{owner}/{repo}/pulls, GET /repos/{owner}/{repo}/pulls/{number}.
type gitHub struct {
	api  apiClient
	repo string
}

type gitHubPull struct {
	Number         int    `json:"number"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"` // open, closed
	Merged         bool   `json:"merged"`
	MergedAt       string `json:"merged_at"`
	MergeCommitSHA string `json:"merge_commit_sha"`
}

func (g *gitHub) OpenPullRequest(ctx context.Context, branch, base, title, body string) (PR, error) {
	var pull gitHubPull
	err := g.api.call(ctx, http.MethodPost, "/repos/"+g.repo+"/pulls",
		map[string]any{"title": title, "head": branch, "base": base, "body": body}, &pull)
	if err != nil {
		return PR{}, err
	}
	return PR{Number: pull.Number, URL: pull.HTMLURL, Branch: branch, Base: base}, nil
}

func (g *gitHub) State(ctx context.Context, pr PR) (PRState, error) {
	var pull gitHubPull
	if err := g.api.call(ctx, http.MethodGet, "/repos/"+g.repo+"/pulls/"+strconv.Itoa(pr.Number), nil, &pull); err != nil {
		return PRState{}, err
	}
	return pullState(pull.State, pull.Merged || pull.MergedAt != "", pull.MergeCommitSHA), nil
}

// Gitea: the same shapes as GitHub under /api/v1.
type gitea struct {
	api  apiClient
	repo string
}

func (g *gitea) OpenPullRequest(ctx context.Context, branch, base, title, body string) (PR, error) {
	var pull gitHubPull
	err := g.api.call(ctx, http.MethodPost, "/repos/"+g.repo+"/pulls",
		map[string]any{"title": title, "head": branch, "base": base, "body": body}, &pull)
	if err != nil {
		return PR{}, err
	}
	return PR{Number: pull.Number, URL: pull.HTMLURL, Branch: branch, Base: base}, nil
}

func (g *gitea) State(ctx context.Context, pr PR) (PRState, error) {
	var pull gitHubPull
	if err := g.api.call(ctx, http.MethodGet, "/repos/"+g.repo+"/pulls/"+strconv.Itoa(pr.Number), nil, &pull); err != nil {
		return PRState{}, err
	}
	return pullState(pull.State, pull.Merged, pull.MergeCommitSHA), nil
}

func pullState(state string, merged bool, commit string) PRState {
	switch {
	case merged:
		return PRState{State: StateMerged, MergeCommit: commit}
	case state == "closed":
		return PRState{State: StateClosed}
	default:
		return PRState{State: StateOpen}
	}
}

// GitLab: merge requests under /api/v4/projects/{url-encoded path}.
type gitLab struct {
	api     apiClient
	project string
}

type gitLabMergeRequest struct {
	IID             int    `json:"iid"`
	WebURL          string `json:"web_url"`
	State           string `json:"state"` // opened, closed, locked, merged
	MergeCommitSHA  string `json:"merge_commit_sha"`
	SquashCommitSHA string `json:"squash_commit_sha"`
}

func (g *gitLab) OpenPullRequest(ctx context.Context, branch, base, title, body string) (PR, error) {
	var mr gitLabMergeRequest
	err := g.api.call(ctx, http.MethodPost, "/projects/"+g.project+"/merge_requests",
		map[string]any{"title": title, "source_branch": branch, "target_branch": base, "description": body}, &mr)
	if err != nil {
		return PR{}, err
	}
	return PR{Number: mr.IID, URL: mr.WebURL, Branch: branch, Base: base}, nil
}

func (g *gitLab) State(ctx context.Context, pr PR) (PRState, error) {
	var mr gitLabMergeRequest
	if err := g.api.call(ctx, http.MethodGet, "/projects/"+g.project+"/merge_requests/"+strconv.Itoa(pr.Number), nil, &mr); err != nil {
		return PRState{}, err
	}
	switch mr.State {
	case "merged":
		commit := mr.MergeCommitSHA
		if commit == "" {
			commit = mr.SquashCommitSHA
		}
		return PRState{State: StateMerged, MergeCommit: commit}, nil
	case "closed":
		return PRState{State: StateClosed}, nil
	default: // opened, locked
		return PRState{State: StateOpen}, nil
	}
}
