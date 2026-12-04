// Package xfer sends and receives batches of files and folders over the
// remotewm connection. It is used in both directions (Mac→Windows and
// Windows→Mac); the transport is a function that writes one framed message.
package xfer

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"remotewm/internal/proto"
)

const chunkSize = 256 << 10

// Item is one file or folder to send: Name is its path inside FS, and its
// base name becomes the top-level name on the receiving side.
type Item struct {
	FS   fs.FS
	Name string
}

// ItemsFromPaths turns absolute OS paths into Items.
func ItemsFromPaths(paths []string) []Item {
	var items []Item
	for _, p := range paths {
		dir, base := filepath.Dir(p), filepath.Base(p)
		if base == "" || base == "." || base == string(filepath.Separator) || base == dir {
			continue // e.g. a whole drive
		}
		items = append(items, Item{FS: os.DirFS(dir), Name: base})
	}
	return items
}

// ItemsFromFS returns one Item per top-level entry of fsys (e.g. the files
// dropped onto a window).
func ItemsFromFS(fsys fs.FS) ([]Item, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(entries))
	for _, e := range entries {
		items = append(items, Item{FS: fsys, Name: e.Name()})
	}
	return items, nil
}

// WriteFunc sends one framed message.
type WriteFunc func(typ byte, payload []byte) error

type fileEntry struct {
	fsys fs.FS
	path string // path inside fsys; also the relative path sent
	size int64
}

// Send transmits items (folders recursively) as one batch. progress, if not
// nil, is called after every chunk. It returns the number of files sent.
func Send(items []Item, write WriteFunc, progress func(done, total int64)) (int, error) {
	var files []fileEntry
	var total int64
	for _, it := range items {
		err := fs.WalkDir(it.FS, it.Name, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // skip unreadable entries
			}
			if !d.Type().IsRegular() {
				return nil // folders are implied by file paths; skip links etc.
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			files = append(files, fileEntry{it.FS, p, info.Size()})
			total += info.Size()
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	if len(files) == 0 {
		return 0, errors.New("no files to send")
	}

	hdr := make([]byte, 12)
	binary.BigEndian.PutUint32(hdr[0:], uint32(len(files)))
	binary.BigEndian.PutUint64(hdr[4:], uint64(total))
	if err := write(proto.MsgBatchStart, hdr); err != nil {
		return 0, err
	}
	var done int64
	buf := make([]byte, chunkSize)
	for _, f := range files {
		start := make([]byte, 8, 8+len(f.path))
		binary.BigEndian.PutUint64(start, uint64(f.size))
		start = append(start, f.path...)
		if err := write(proto.MsgFileStart, start); err != nil {
			return 0, err
		}
		r, err := f.fsys.Open(f.path)
		if err == nil {
			for {
				n, rerr := r.Read(buf)
				if n > 0 {
					// Copy: the writer may keep the slice until it is flushed.
					if err := write(proto.MsgFileData, append([]byte(nil), buf[:n]...)); err != nil {
						r.Close()
						return 0, err
					}
					done += int64(n)
					if progress != nil {
						progress(done, total)
					}
				}
				if rerr != nil {
					break // EOF or read error: send what we have
				}
			}
			r.Close()
		}
		if err := write(proto.MsgFileEnd, nil); err != nil {
			return 0, err
		}
	}
	return len(files), write(proto.MsgBatchEnd, nil)
}

// Receiver stores incoming batches under Dir.
type Receiver struct {
	Dir string
	// OnDone is called after each batch with the number of files saved, the
	// path of the first top-level item, and the first error, if any.
	OnDone func(files int, first string, err error)

	mu      sync.Mutex
	active  bool
	files   int
	saved   int
	total   int64
	got     int64
	top     map[string]string // top-level name sent → name used on disk
	first   string
	cur     *os.File
	curTmp  string
	curDest string
	err     error
}

// Progress reports bytes received in the current batch.
func (r *Receiver) Progress() (got, total int64, files int, active bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.got, r.total, r.files, r.active
}

// Handle processes a file-transfer message. It returns false for other
// message types. Write errors (disk full…) fail the batch, not the connection.
func (r *Receiver) Handle(typ byte, p []byte) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch typ {
	case proto.MsgBatchStart:
		r.abortLocked()
		r.active, r.saved, r.got, r.err, r.first = true, 0, 0, nil, ""
		r.top = map[string]string{}
		if len(p) == 12 {
			r.files = int(binary.BigEndian.Uint32(p[0:]))
			r.total = int64(binary.BigEndian.Uint64(p[4:]))
		}
	case proto.MsgFileStart:
		r.closeCurLocked(false)
		if !r.active || r.err != nil || len(p) < 8 {
			return true
		}
		dest, err := r.destLocked(string(p[8:]))
		if err == nil {
			err = os.MkdirAll(filepath.Dir(dest), 0o755)
		}
		var f *os.File
		if err == nil {
			f, err = os.Create(dest + ".part")
		}
		if err != nil {
			r.err = err
			return true
		}
		r.cur, r.curTmp, r.curDest = f, dest+".part", dest
	case proto.MsgFileData:
		r.got += int64(len(p))
		if r.cur != nil && r.err == nil {
			if _, err := r.cur.Write(p); err != nil {
				r.err = err
				r.closeCurLocked(false)
			}
		}
	case proto.MsgFileEnd:
		r.closeCurLocked(true)
	case proto.MsgBatchEnd:
		r.closeCurLocked(false)
		if r.active && r.OnDone != nil {
			go r.OnDone(r.saved, r.first, r.err)
		}
		r.active = false
	default:
		return false
	}
	return true
}

// Abort drops a batch interrupted by a disconnect, deleting the partial file.
func (r *Receiver) Abort() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.abortLocked()
}

func (r *Receiver) abortLocked() {
	r.closeCurLocked(false)
	r.active = false
}

// closeCurLocked finishes the current file: kept (renamed into place) if ok,
// otherwise its partial data is deleted.
func (r *Receiver) closeCurLocked(ok bool) {
	if r.cur == nil {
		return
	}
	err := r.cur.Close()
	if ok && err == nil && r.err == nil {
		if err = os.Rename(r.curTmp, r.curDest); err == nil {
			r.saved++
		}
	}
	if err != nil && r.err == nil {
		r.err = err
	}
	if !ok || err != nil {
		os.Remove(r.curTmp)
	}
	r.cur = nil
}

// destLocked maps a received relative path to a safe path under Dir. The
// top-level name gets " (1)", " (2)"… if something by that name exists.
func (r *Receiver) destLocked(rel string) (string, error) {
	parts := SafeParts(rel)
	if len(parts) == 0 {
		return "", fmt.Errorf("bad path %q", rel)
	}
	top, ok := r.top[parts[0]]
	if !ok {
		top = uniqueName(r.Dir, parts[0])
		r.top[parts[0]] = top
		if r.first == "" {
			r.first = filepath.Join(r.Dir, top)
		}
	}
	parts[0] = top
	return filepath.Join(append([]string{r.Dir}, parts...)...), nil
}

// SafeParts splits a received path into components that cannot escape the
// destination folder and are valid file names on this OS.
func SafeParts(rel string) []string {
	rel = strings.ReplaceAll(rel, `\`, "/")
	var out []string
	for _, c := range strings.Split(path.Clean("/"+rel), "/") {
		if c == "" || c == "." || c == ".." {
			continue
		}
		c = strings.Map(func(r rune) rune {
			if r < 32 || strings.ContainsRune(`<>:"|?*`, r) {
				return '_'
			}
			return r
		}, c)
		if runtime.GOOS == "windows" {
			c = strings.TrimRight(c, ". ") // Windows drops trailing dots/spaces
		}
		if c == "" {
			c = "_"
		}
		out = append(out, c)
	}
	return out
}

func uniqueName(dir, name string) string {
	if !exists(filepath.Join(dir, name)) && !exists(filepath.Join(dir, name+".part")) {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if stem == "" { // dotfile like ".env"
		stem, ext = name, ""
	}
	for i := 1; ; i++ {
		n := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if !exists(filepath.Join(dir, n)) && !exists(filepath.Join(dir, n+".part")) {
			return n
		}
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}
