package validate

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"regexp"
	"strconv"
	"strings"

	"kidra/internal/collab/partfile"
)

// Codes of checks 3 and 5 (shared files).
const (
	CodeSharedFileTooLarge           = "shared-file-too-large"
	CodeSharedFileNearLimit          = "shared-file-near-limit"
	CodeSharedFileName               = "shared-file-name"
	CodeSharedFileHash               = "shared-file-hash"
	CodeSharedFileUnlisted           = "shared-file-unlisted"
	CodeSharedFileListedLocal        = "shared-file-listed-local"
	CodeSharedFileNotRedistributable = "shared-file-not-redistributable"
	CodeSharedFileMissing            = "shared-file-missing"
	CodeLFSPointer                   = "lfs-pointer"
	CodePrivateModel                 = "private-model"
)

// lfsPointer is a Git LFS pointer file: the sha256 and size of the real content.
type lfsPointer struct {
	oid  string
	size int64
}

// lfsPointerMax is the largest pointer file Git LFS reads.
const lfsPointerMax = 1024

const lfsVersion = "version https://git-lfs.github.com/spec/v1"

var lfsOID = regexp.MustCompile(`^oid sha256:([0-9a-f]{64})$`)

// readPointer reads a small file and parses it as a Git LFS pointer.
func (r *run) readPointer(name string, size int64) (lfsPointer, bool) {
	if size > lfsPointerMax {
		return lfsPointer{}, false
	}
	data, err := partfile.ReadRegularFS(r.root, name, lfsPointerMax)
	if err != nil {
		return lfsPointer{}, false
	}
	return parsePointer(data)
}

// parsePointer parses a Git LFS pointer file (version, oid sha256, size).
func parsePointer(data []byte) (lfsPointer, bool) {
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) < 3 || lines[0] != lfsVersion {
		return lfsPointer{}, false
	}
	pointer := lfsPointer{size: -1}
	for _, line := range lines[1:] {
		if match := lfsOID.FindStringSubmatch(line); match != nil {
			pointer.oid = match[1]
		} else if rest, ok := strings.CutPrefix(line, "size "); ok {
			if size, err := strconv.ParseInt(rest, 10, 64); err == nil && size >= 0 {
				pointer.size = size
			}
		}
	}
	return pointer, pointer.oid != "" && pointer.size >= 0
}

var sharedName = regexp.MustCompile(`^([0-9a-f]{64})\.([a-z0-9]+)$`)

// checkShared is check 5: every file under files/shared/ is named by its own content
// hash and listed by at least one files[] entry with visibility shared that isn't marked
// not redistributable. A Git LFS pointer is checked by the oid it holds and reported as
// missing content with a warning. A shared files[] entry needs its file. With
// Options.PrivateModel (the agent), a shared file whose hash is a private model fails.
func (r *run) checkShared() {
	type listing struct{ shared, local, notRedistributable bool }
	listed := map[string]*listing{} // "<hash>.<ext>" → how files[] lists it
	for _, folder := range r.order {
		state := r.folders[folder]
		if !state.decoded {
			continue
		}
		for _, file := range state.part.Files {
			if file.Hash == "" || file.Ext == "" {
				continue
			}
			key := file.Hash + "." + file.Ext
			l := listed[key]
			if l == nil {
				l = &listing{}
				listed[key] = l
			}
			switch {
			case file.Redistributable != nil && !*file.Redistributable:
				l.notRedistributable = true
			case file.Visibility == partfile.VisibilityShared:
				l.shared = true
			default:
				l.local = true
			}
			if file.Visibility == partfile.VisibilityShared {
				if e, ok := r.entries[sharedDir+"/"+key]; !ok || !e.inFS {
					r.errorf(partsDir+"/"+folder+"/"+partfile.FileName, CodeSharedFileMissing,
						"shared file %s is not in %s", key, sharedDir)
				}
			}
		}
	}

	for _, name := range r.sortedEntries() {
		base, ok := strings.CutPrefix(name, sharedDir+"/")
		e := r.entries[name]
		if !ok || strings.Contains(base, "/") || !e.inFS {
			continue
		}
		match := sharedName.FindStringSubmatch(base)
		switch {
		case !e.mode.IsRegular():
			r.errorf(name, CodeSharedFileName, "only files named <sha256>.<ext> belong in %s", sharedDir)
			continue
		case match == nil:
			r.errorf(name, CodeSharedFileName, "not named <sha256>.<ext> by its content hash")
			continue
		}
		hash := match[1]
		if pointer, ok := r.pointers[name]; ok {
			if pointer.oid == hash {
				r.warnf(name, CodeLFSPointer, "content missing: a Git LFS pointer (run git lfs pull to fetch it)")
			} else {
				r.errorf(name, CodeSharedFileHash, "a Git LFS pointer to sha256 %s, not to the hash in its name", pointer.oid)
			}
		} else if sum, err := r.hashFile(name); err != nil {
			r.errorf(name, CodeReadError, "%v", err)
		} else if sum != hash {
			r.errorf(name, CodeSharedFileHash, "content has sha256 %s, not the hash in its name", sum)
		}
		if r.opt.PrivateModel != nil && r.opt.PrivateModel(hash) {
			r.errorf(name, CodePrivateModel, "the content of a private model on this instance; private models are never shared")
		}
		l := listed[base]
		switch {
		case l == nil:
			r.errorf(name, CodeSharedFileUnlisted, "no part lists it in files[]; remove it")
		case l.shared:
		case l.notRedistributable:
			r.errorf(name, CodeSharedFileNotRedistributable, "listed only as not redistributable; such files are never shared")
		default:
			r.errorf(name, CodeSharedFileListedLocal, "listed only with visibility local; move it to files/local or share it")
		}
	}
}

func (r *run) hashFile(name string) (string, error) {
	file, err := r.root.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
