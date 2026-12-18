// Package modelsync is the private 3D model sync client behind `kidra models sync`. It
// downloads the instance's private models (attachments of kind 3d-model that are not
// redistributable) into a local folder as <sha256>.<ext>, the names that
// ${KIDRA_PRIVATE_3DMODELS}/<hash>.<ext> in a footprint's model path refers to. The member
// points the KiCad path variable KIDRA_PRIVATE_3DMODELS at that folder.
//
// Sync is one-way and by hash: a file already present with the right content is skipped,
// each download is verified against its hash and written atomically (temp file + rename),
// and only files listed in the folder's manifest (.kidra-models.json) are ever removed.
package modelsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ManifestName is the file in the target folder that lists the files the client wrote.
const ManifestName = ".kidra-models.json"

var (
	hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	extPattern  = regexp.MustCompile(`^(step|stp|wrl)$`)
	// ErrUnauthorized: the token or login was refused.
	ErrUnauthorized = errors.New("not authorised: check the token or login")
)

// Client talks to a Kidra instance over HTTP(S).
type Client struct {
	// URL is the instance's base URL, e.g. https://kidra.example.com.
	URL string
	// Token is a PocketBase auth token. Without one, Email and Password log in.
	Token, Email, Password string
	HTTP                   *http.Client
}

// Model is one private model on the server.
type Model struct {
	Hash, Ext string
	// DownloadURL is the absolute URL of the stored file.
	DownloadURL string
}

// FileName is the name the model has in the local folder.
func (m Model) FileName() string { return m.Hash + "." + m.Ext }

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (c *Client) endpoint(path string, query url.Values) string {
	base := strings.TrimRight(c.URL, "/") + path
	if len(query) > 0 {
		base += "?" + query.Encode()
	}
	return base
}

func (c *Client) do(ctx context.Context, method, target string, body io.Reader, contentType string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if c.Token != "" {
		request.Header.Set("Authorization", c.Token)
	}
	response, err := c.http().Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		response.Body.Close()
		return nil, ErrUnauthorized
	}
	return response, nil
}

// Login exchanges Email and Password for a token (when there is no Token yet or it
// expired). It is a no-op error without credentials.
func (c *Client) Login(ctx context.Context) error {
	if c.Email == "" || c.Password == "" {
		return ErrUnauthorized
	}
	payload, _ := json.Marshal(map[string]string{"identity": c.Email, "password": c.Password})
	saved := c.Token
	c.Token = ""
	response, err := c.do(ctx, http.MethodPost, c.endpoint("/api/collections/users/auth-with-password", nil),
		strings.NewReader(string(payload)), "application/json")
	if err != nil {
		c.Token = saved
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		c.Token = saved
		return fmt.Errorf("login failed: %s", response.Status)
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || result.Token == "" {
		c.Token = saved
		return errors.New("login failed: no token in the answer")
	}
	c.Token = result.Token
	return nil
}

// List returns the private models through the PocketBase records API (so the collection's
// rules apply): attachments of kind 3d-model with a hash that are not redistributable.
func (c *Client) List(ctx context.Context) ([]Model, error) {
	var models []Model
	for page := 1; ; page++ {
		query := url.Values{
			"filter":  {`kind = "3d-model" && redistributable = false && contentHash != "" && file != ""`},
			"fields":  {"id,file,contentHash"},
			"perPage": {"200"},
			"page":    {fmt.Sprint(page)},
		}
		response, err := c.do(ctx, http.MethodGet, c.endpoint("/api/collections/attachments/records", query), nil, "")
		if err != nil {
			return nil, err
		}
		var result struct {
			TotalPages int `json:"totalPages"`
			Items      []struct {
				ID          string `json:"id"`
				File        string `json:"file"`
				ContentHash string `json:"contentHash"`
			} `json:"items"`
		}
		err = func() error {
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				return fmt.Errorf("listing the models failed: %s", response.Status)
			}
			return json.NewDecoder(response.Body).Decode(&result)
		}()
		if err != nil {
			return nil, err
		}
		for _, item := range result.Items {
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(item.File), "."))
			if !hashPattern.MatchString(item.ContentHash) || !extPattern.MatchString(ext) {
				continue
			}
			models = append(models, Model{
				Hash:        item.ContentHash,
				Ext:         ext,
				DownloadURL: c.endpoint("/api/files/attachments/"+url.PathEscape(item.ID)+"/"+url.PathEscape(item.File), nil),
			})
		}
		if page >= result.TotalPages {
			return models, nil
		}
	}
}

// Manifest records the files the client wrote into the folder.
type Manifest struct {
	Files map[string]int64 `json:"files"` // file name -> size
}

func readManifest(dir string) Manifest {
	manifest := Manifest{Files: map[string]int64{}}
	if data, err := os.ReadFile(filepath.Join(dir, ManifestName)); err == nil {
		_ = json.Unmarshal(data, &manifest)
	}
	if manifest.Files == nil {
		manifest.Files = map[string]int64{}
	}
	return manifest
}

func writeManifest(dir string, manifest Manifest) error {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, ManifestName), append(data, '\n'))
}

func writeAtomic(target string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(target), ".tmp-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		os.Remove(name)
		return err
	}
	if err := temp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, target)
}

// Result summarises one sync run.
type Result struct {
	Downloaded, Skipped, Removed int
	// Failed holds the models that could not be fetched (the run continues past them).
	Failed []error
}

// Sync makes dir hold every listed model. Files not in the manifest are never touched,
// except that a file named like a model but with the wrong content is replaced.
func (c *Client) Sync(ctx context.Context, dir string) (Result, error) {
	var result Result
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return result, err
	}
	models, err := c.List(ctx)
	if errors.Is(err, ErrUnauthorized) && c.Email != "" {
		if err = c.Login(ctx); err == nil {
			models, err = c.List(ctx)
		}
	}
	if err != nil {
		return result, err
	}

	manifest := readManifest(dir)
	wanted := map[string]bool{}
	for _, model := range models {
		name := model.FileName()
		if wanted[name] {
			continue
		}
		wanted[name] = true
		target := filepath.Join(dir, name)
		if present(target, model.Hash, manifest.Files[name]) {
			info, _ := os.Stat(target)
			if _, listed := manifest.Files[name]; !listed {
				manifest.Files[name] = info.Size()
			}
			result.Skipped++
			continue
		}
		size, err := c.download(ctx, model, target)
		if err != nil {
			result.Failed = append(result.Failed, fmt.Errorf("%s: %w", name, err))
			continue
		}
		manifest.Files[name] = size
		result.Downloaded++
	}
	for name := range manifest.Files {
		if wanted[name] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err == nil || os.IsNotExist(err) {
			delete(manifest.Files, name)
			result.Removed++
		}
	}
	return result, writeManifest(dir, manifest)
}

// present reports whether target holds the content of hash. A file of the manifest's size
// is trusted; otherwise it is hashed.
func present(target, hash string, manifestSize int64) bool {
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if manifestSize > 0 && info.Size() == manifestSize {
		return true
	}
	file, err := os.Open(target)
	if err != nil {
		return false
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return false
	}
	return hex.EncodeToString(digest.Sum(nil)) == hash
}

// FileToken requests a short-lived file token (PocketBase POST /api/files/token, valid
// for about 3 minutes) with the client's auth token. Attachment files are protected, so
// each download carries a fresh one as ?token=.
func (c *Client) FileToken(ctx context.Context) (string, error) {
	response, err := c.do(ctx, http.MethodPost, c.endpoint("/api/files/token", nil), nil, "")
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("requesting a file token failed: %s", response.Status)
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || result.Token == "" {
		return "", errors.New("requesting a file token failed: no token in the answer")
	}
	return result.Token, nil
}

// withToken adds ?token= (a file token) to a download URL.
func withToken(target, token string) (string, error) {
	parsed, err := url.Parse(target)
	if err != nil {
		return "", err
	}
	query := parsed.Query()
	query.Set("token", token)
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// withoutToken replaces the URL of a *url.Error (which carries ?token=) by the download
// URL without the file token, so the token never ends up in error output.
func withoutToken(err error, downloadURL string) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		urlErr.URL = downloadURL
	}
	return err
}

// download fetches a model into target through a temp file in the same folder, verifying its hash.
func (c *Client) download(ctx context.Context, model Model, target string) (int64, error) {
	token, err := c.FileToken(ctx)
	if err != nil {
		return 0, err
	}
	source, err := withToken(model.DownloadURL, token)
	if err != nil {
		return 0, err
	}
	response, err := c.do(ctx, http.MethodGet, source, nil, "")
	if err != nil {
		return 0, withoutToken(err, model.DownloadURL)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("download failed: %s", response.Status)
	}
	temp, err := os.CreateTemp(filepath.Dir(target), ".tmp-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(temp.Name())
	digest := sha256.New()
	size, err := io.Copy(io.MultiWriter(temp, digest), response.Body)
	err = withoutToken(err, model.DownloadURL)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 0, err
	}
	if got := hex.EncodeToString(digest.Sum(nil)); got != model.Hash {
		return 0, fmt.Errorf("content hash mismatch (got %s)", got)
	}
	if err := os.Chmod(temp.Name(), 0o644); err != nil {
		return 0, err
	}
	return size, os.Rename(temp.Name(), target)
}
