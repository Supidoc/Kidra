package writepath

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	phasePrepared    = "prepared"
	phaseRenamed     = "renamed"
	phaseCommitting  = "committing"
	phaseCommitted   = "committed"
	phaseIndexSynced = "indexSynced"
)

// journal is <git dir>/kidra/journal, the state of the one write in progress.
type journal struct {
	V         int         `json:"v"`
	ID        string      `json:"id"`
	Phase     string      `json:"phase"`
	Mode      string      `json:"mode"`
	Branch    string      `json:"branch"`
	Head      string      `json:"head"`
	NewCommit string      `json:"newCommit"`
	Commit    *CommitSpec `json:"commit,omitempty"`
	Targets   []jtarget   `json:"targets"`
	Pair      *PairRecord `json:"pair,omitempty"`
	Action    string      `json:"action"`
}

type jtarget struct {
	Path string `json:"path"`
	Old  string `json:"old"`
	New  string `json:"new"`
	Tmp  string `json:"tmp"`
	// Exec and OldExec keep the executable bit of the new and the old content, so a
	// commit, a roll forward and a roll back give the file the right mode.
	Exec    bool `json:"exec,omitempty"`
	OldExec bool `json:"oldExec,omitempty"`
}

func (r *repo) journalPath() string { return filepath.Join(r.kidraDir, "journal") }

// saveJournal writes the journal to a temp file, syncs it, renames it over the
// journal and syncs the folder.
func (r *repo) saveJournal(j *journal) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.journalPath() + ".tmp"
	if err := writeFileSync(tmp, data, false); err != nil {
		return err
	}
	if err := renameRetry(tmp, r.journalPath()); err != nil {
		return err
	}
	return syncDir(r.kidraDir)
}

// loadJournal returns the journal, nil when there is none.
func (r *repo) loadJournal() (*journal, error) {
	data, err := os.ReadFile(r.journalPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var j journal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("journal %s unreadable: %w", r.journalPath(), err)
	}
	if j.V != 1 {
		return nil, fmt.Errorf("journal %s has unknown version %d", r.journalPath(), j.V)
	}
	return &j, nil
}

// dropJournal deletes the journal and the write's temp folder.
func (r *repo) dropJournal(id string) {
	_ = os.Remove(r.journalPath())
	_ = syncDir(r.kidraDir)
	_ = os.RemoveAll(r.tmpDir(id))
}

// IDs are ULIDs: 48-bit milliseconds and 80 random bits in Crockford base32, so
// journals and outbox files sort by time. Within one millisecond the random part is
// incremented, so ids made by this process also sort.
var (
	idMu     sync.Mutex
	idLastMs uint64
	idLast   [10]byte
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func newID() string {
	idMu.Lock()
	defer idMu.Unlock()
	ms := uint64(time.Now().UnixMilli())
	if ms <= idLastMs {
		ms = idLastMs
		for i := len(idLast) - 1; i >= 0; i-- {
			idLast[i]++
			if idLast[i] != 0 {
				break
			}
		}
	} else {
		if _, err := rand.Read(idLast[:]); err != nil {
			panic(err)
		}
		idLastMs = ms
	}
	var b [16]byte
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (40 - 8*i))
	}
	copy(b[6:], idLast[:])
	// 128 bits as 26 base32 digits, the first carrying the top 3 bits.
	out := make([]byte, 26)
	var acc uint32
	bits := 0
	pos := 25
	for i := 15; i >= 0; i-- {
		acc |= uint32(b[i]) << bits
		bits += 8
		for bits >= 5 && pos >= 0 {
			out[pos] = crockford[acc&31]
			acc >>= 5
			bits -= 5
			pos--
		}
	}
	if pos >= 0 {
		out[pos] = crockford[acc&31]
	}
	return string(out)
}
