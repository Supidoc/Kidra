package history

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// kvCache is an append-only cache file of immutable facts (a commit's change
// fingerprint for a folder, the project version at a commit), one "key\tvalue\t." line
// each. A torn last line is skipped; a value that can't be stored is only recomputed.
type kvCache struct {
	file   string
	loaded bool
	m      map[string]string
}

func (c *kvCache) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	c.m = map[string]string{}
	f, err := os.Open(c.file)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<20)
	for sc.Scan() {
		// key, value and an end mark, so a torn line is never read as a value
		f := strings.Split(sc.Text(), "\t")
		if len(f) == 3 && f[0] != "" && f[2] == "." {
			c.m[f[0]] = f[1]
		}
	}
}

func (c *kvCache) get(key string) (string, bool) {
	c.load()
	v, ok := c.m[key]
	return v, ok
}

// put stores entries in memory and appends them to the file in one write.
func (c *kvCache) put(entries map[string]string) {
	c.load()
	if len(entries) == 0 {
		return
	}
	var b strings.Builder
	for k, v := range entries {
		c.m[k] = v
		b.WriteString(k)
		b.WriteByte('\t')
		b.WriteString(v)
		b.WriteString("\t.\n")
	}
	if err := os.MkdirAll(filepath.Dir(c.file), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(c.file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	_, _ = f.WriteString(b.String())
	_ = f.Close()
}
