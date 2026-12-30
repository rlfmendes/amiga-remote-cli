// Package disk shows a folder of this computer to an Amiga as a disk. amircd
// turns what AmigaDOS wants into the requests that Handle answers;
// docs/PROTOCOL.md describes them.
package disk

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
)

// Requests, shared with amiga/disk.c.
const (
	opLock = iota + 1
	opUnlock
	opDup
	opParent
	opSame
	opExamine
	opNext
	opOpen
	opClose
	opRead
	opWrite
	opSetSize
	opDelete
	opRename
	opMkdir
	opProtect
	opSetDate
	opInfo
	opOpenLock
	opMode
)

// dosError is an AmigaDOS error code.
type dosError uint32

func (e dosError) Error() string { return fmt.Sprintf("AmigaDOS error %d", uint32(e)) }

const (
	errInUse      = dosError(202)
	errExists     = dosError(203)
	errNotFound   = dosError(205)
	errTooLarge   = dosError(207)
	errUnknown    = dosError(209)
	errBadName    = dosError(210)
	errBadLock    = dosError(211)
	errWrongType  = dosError(212)
	errProtected  = dosError(214)
	errNotEmpty   = dosError(216)
	errFull       = dosError(221)
	errNoDelete   = dosError(222)
	errNoWrite    = dosError(223)
	errNoRead     = dosError(224)
	errNoMore     = dosError(232)
	errBadRequest = dosError(1001)
)

const (
	modeOld       = 1005
	modeNew       = 1006
	exclusiveLock = 0xFFFFFFFF
	maxData       = 1024
	maxSize       = 0x7FFFFFFF
)

var be = binary.BigEndian

// handle is what an Amiga program holds: a lock or an open file.
type handle struct {
	path      string // slash-separated, "." is the folder itself
	exclusive bool
	file      *os.File // nil for a lock
	writable  bool
	list      []alias // the directory as it was when the program began to read it
}

// Folder is a folder on its way to an Amiga. It never leads outside itself, not
// even through links.
type Folder struct {
	Dir      string
	Volume   string
	ReadOnly bool

	mu      sync.Mutex
	root    *os.Root
	handles map[uint32]*handle
	last    uint32
}

// Open prepares a folder. volume is the name of the disk; empty means that of
// the folder.
func Open(dir, volume string, readOnly bool) (*Folder, error) {
	if volume == "" {
		volume = VolumeName(dir)
	}
	volume = strings.TrimSuffix(volume, ":")
	if volume == "" || amigaName(volume) != volume {
		return nil, fmt.Errorf("%q cannot be the name of an Amiga disk: use up to %d Latin letters, without : and /", volume, maxName)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Folder{Dir: dir, Volume: volume, ReadOnly: readOnly, root: root, handles: map[uint32]*handle{}}, nil
}

// Reset forgets what an earlier connection left open.
func (d *Folder) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, h := range d.handles {
		if h.file != nil {
			h.file.Close()
		}
		delete(d.handles, k)
	}
}

// Close ends the use of the folder.
func (d *Folder) Close() error {
	d.Reset()
	return d.root.Close()
}

// Handle answers one request: id 2, operation 2, a 4, b 4, c 4, then names, each
// with a length byte, or data. The answer is id 2, error 4, value 4, data.
func (d *Folder) Handle(req []byte) []byte {
	if len(req) < 16 {
		return make([]byte, 10)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	value, data, err := d.do(be.Uint16(req[2:]), be.Uint32(req[4:]), be.Uint32(req[8:]), be.Uint32(req[12:]), req[16:])
	if err != nil {
		value, data = 0, nil
	}
	out := be.AppendUint16(nil, be.Uint16(req))
	out = be.AppendUint32(out, code(err))
	out = be.AppendUint32(out, value)
	return append(out, data...)
}

// code finds the AmigaDOS error that fits best.
func code(err error) uint32 {
	var e dosError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &e):
	case errors.Is(err, fs.ErrNotExist):
		e = errNotFound
	case errors.Is(err, fs.ErrExist):
		e = errExists
	case isFull(err):
		e = errFull
	case errors.Is(err, fs.ErrPermission):
		e = errNoWrite
	default:
		e = errInUse
	}
	return uint32(e)
}

func cutName(b []byte) (string, []byte, error) {
	if len(b) == 0 || len(b) < 1+int(b[0]) {
		return "", nil, errBadRequest
	}
	return amiga.Latin1(b[1 : 1+int(b[0])]), b[1+int(b[0]):], nil
}

func (d *Folder) do(op uint16, a, b, c uint32, rest []byte) (value uint32, data []byte, err error) {
	var name string
	switch op {
	case opLock, opOpen, opDelete, opRename, opMkdir, opProtect, opSetDate:
		if name, rest, err = cutName(rest); err != nil {
			return 0, nil, err
		}
	}
	if d.ReadOnly {
		switch op {
		case opWrite, opSetSize, opDelete, opRename, opMkdir, opProtect, opSetDate:
			return 0, nil, errProtected
		}
	}
	switch op {
	case opLock:
		p, err := d.find(a, name)
		if err != nil {
			return 0, nil, err
		}
		return d.keep(&handle{path: p, exclusive: b == exclusiveLock})
	case opUnlock, opClose:
		h, err := d.handle(a)
		if err != nil {
			return 0, nil, err
		}
		delete(d.handles, a)
		if h.file != nil {
			err = h.file.Close()
		}
		return 0, nil, err
	case opDup, opParent:
		h, err := d.handle(a)
		if err != nil {
			return 0, nil, err
		}
		p := h.path
		if op == opParent {
			if p == "." {
				return 0, nil, nil
			}
			p = path.Dir(p)
		} else if h.exclusive {
			return 0, nil, errInUse
		}
		return d.keep(&handle{path: p})
	case opSame:
		x, err := d.handle(a)
		if err != nil {
			return 0, nil, err
		}
		y, err := d.handle(b)
		if err != nil {
			return 0, nil, err
		}
		if x.path == y.path {
			value = 1
		}
		return value, nil, nil
	case opExamine:
		data, err = d.examine(a)
		return 0, data, err
	case opNext:
		data, err = d.next(a, int(b))
		return 0, data, err
	case opOpen:
		return d.open(a, b, name)
	case opOpenLock:
		h, err := d.handle(a)
		if err != nil {
			return 0, nil, err
		}
		n, size, err := d.openPath(h.path, modeOld, h.exclusive)
		if err != nil {
			return 0, nil, err
		}
		delete(d.handles, a)
		return d.add(n), be.AppendUint32(nil, size), nil
	case opMode:
		h, err := d.handle(a)
		if err != nil {
			return 0, nil, err
		}
		if b != 0 {
			for k, o := range d.handles {
				if k != a && o.path == h.path {
					return 0, nil, errInUse
				}
			}
		}
		h.exclusive = b != 0
		return 0, nil, nil
	case opRead:
		h, err := d.file(a)
		if err != nil {
			return 0, nil, err
		}
		data = make([]byte, min(c, maxData))
		n, err := h.file.ReadAt(data, int64(b))
		if err != nil && err != io.EOF {
			return 0, nil, err
		}
		return 0, data[:n], nil
	case opWrite, opSetSize:
		h, err := d.file(a)
		if err != nil {
			return 0, nil, err
		}
		if !h.writable {
			return 0, nil, errNoWrite
		}
		if op == opSetSize {
			return b, nil, h.file.Truncate(int64(b))
		}
		if uint64(b)+uint64(len(rest)) > maxSize {
			return 0, nil, errTooLarge
		}
		_, err = h.file.WriteAt(rest, int64(b))
		return 0, nil, err
	case opDelete:
		return 0, nil, d.remove(a, name)
	case opRename:
		to, _, err := cutName(rest)
		if err != nil {
			return 0, nil, err
		}
		return 0, nil, d.rename(a, name, b, to)
	case opMkdir:
		p, err := d.fresh(a, name)
		if err != nil {
			return 0, nil, err
		}
		if err := d.root.Mkdir(p, 0o755); err != nil {
			return 0, nil, err
		}
		return d.keep(&handle{path: p})
	case opProtect:
		return 0, nil, d.protect(a, name, b)
	case opSetDate:
		p, err := d.find(a, name)
		if err != nil {
			return 0, nil, err
		}
		t := fromStamp(b, c/3000, c%3000)
		return 0, nil, d.root.Chtimes(p, t, t)
	case opInfo:
		return 0, d.info(), nil
	}
	return 0, nil, errUnknown
}

func (d *Folder) add(h *handle) uint32 {
	d.last++
	d.handles[d.last] = h
	return d.last
}

// keep stores a lock, unless another handle excludes it.
func (d *Folder) keep(h *handle) (uint32, []byte, error) {
	if err := d.free(h.path, h.exclusive); err != nil {
		return 0, nil, err
	}
	return d.add(h), nil, nil
}

// free tells whether a new handle, exclusive or not, may exist beside the others.
func (d *Folder) free(p string, exclusive bool) error {
	for _, o := range d.handles {
		if o.path == p && (exclusive || o.exclusive) {
			return errInUse
		}
	}
	return nil
}

// handle finds a handle. Key 0 is the folder itself.
func (d *Folder) handle(key uint32) (*handle, error) {
	if key == 0 {
		return &handle{path: "."}, nil
	}
	if h := d.handles[key]; h != nil {
		return h, nil
	}
	return nil, errBadLock
}

func (d *Folder) file(key uint32) (*handle, error) {
	h, err := d.handle(key)
	if err == nil && h.file == nil {
		err = errBadLock
	}
	return h, err
}

// list reads a directory.
func (d *Folder) list(dir string) ([]alias, error) {
	f, err := d.root.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var out []alias
	for _, n := range names {
		if hidden(n) {
			continue
		}
		// This follows links, and fails for those that lead outside.
		info, err := d.root.Stat(path.Join(dir, n))
		if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
			continue
		}
		out = append(out, alias{name: n, info: info})
	}
	return aliases(out), nil
}

// walk follows an AmigaDOS path, except for its last part, which it returns.
// That is empty when the path ends in a directory it has already reached.
func (d *Folder) walk(key uint32, name string) (dir, last string, err error) {
	h, err := d.handle(key)
	if err != nil {
		return "", "", err
	}
	dir = h.path
	if i := strings.IndexByte(name, ':'); i >= 0 {
		dir, name = ".", name[i+1:]
	}
	for name != "" {
		if name[0] == '/' {
			if dir == "." {
				return "", "", errNotFound
			}
			dir, name = path.Dir(dir), name[1:]
			continue
		}
		part, rest, more := strings.Cut(name, "/")
		if !more || rest == "" {
			return dir, part, nil
		}
		if dir, err = d.child(dir, part); err != nil {
			return "", "", err
		}
		name = rest
	}
	return dir, "", nil
}

// child finds the entry of a directory that has this name on the Amiga.
func (d *Folder) child(dir, name string) (string, error) {
	entries, err := d.list(dir)
	if err != nil {
		return "", err
	}
	want := fold(name)
	for _, e := range entries {
		if fold(e.as) == want {
			return path.Join(dir, e.name), nil
		}
	}
	// A program may use the full name of a file that it has just created.
	for _, e := range entries {
		if fold(e.name) == want {
			return path.Join(dir, e.name), nil
		}
	}
	return "", errNotFound
}

func (d *Folder) find(key uint32, name string) (string, error) {
	dir, last, err := d.walk(key, name)
	if err != nil || last == "" {
		return dir, err
	}
	return d.child(dir, last)
}

// fresh returns the path for something new.
func (d *Folder) fresh(key uint32, name string) (string, error) {
	dir, last, err := d.walk(key, name)
	if err != nil {
		return "", err
	}
	if last == "" {
		return "", errExists
	}
	if info, err := d.root.Stat(dir); err != nil {
		return "", err
	} else if !info.IsDir() {
		return "", errWrongType
	}
	if _, err := d.child(dir, last); err == nil {
		return "", errExists
	} else if err != errNotFound {
		return "", err
	}
	if !creatable(last) {
		return "", errBadName
	}
	return path.Join(dir, last), nil
}

func (d *Folder) open(key, mode uint32, name string) (uint32, []byte, error) {
	p, err := d.find(key, name)
	if err == errNotFound && mode != modeOld {
		if d.ReadOnly {
			return 0, nil, errProtected
		}
		p, err = d.fresh(key, name)
	}
	if err != nil {
		return 0, nil, err
	}
	h, size, err := d.openPath(p, mode, mode == modeNew)
	if err != nil {
		return 0, nil, err
	}
	return d.add(h), be.AppendUint32(nil, size), nil
}

func (d *Folder) openPath(p string, mode uint32, exclusive bool) (*handle, uint32, error) {
	info, err := d.root.Stat(p)
	if err == nil && info.IsDir() {
		return nil, 0, errWrongType
	}
	if d.ReadOnly && mode == modeNew {
		return nil, 0, errProtected
	}
	// OpenLock replaces its own lock, so only other modes look for conflicts.
	if mode != modeOld || !exclusive {
		if err := d.free(p, exclusive); err != nil {
			return nil, 0, err
		}
	}
	flags := os.O_RDWR
	switch mode {
	case modeOld:
	case modeNew:
		flags |= os.O_CREATE | os.O_TRUNC
	default:
		flags |= os.O_CREATE
	}
	writable := !d.ReadOnly && (err != nil || info.Mode().Perm()&0o200 != 0)
	if !writable {
		if mode == modeNew {
			return nil, 0, errNoWrite
		}
		flags = os.O_RDONLY
	}
	f, err := d.root.OpenFile(p, flags, 0o644)
	if errors.Is(err, fs.ErrPermission) && mode == modeOld && writable {
		writable = false
		f, err = d.root.OpenFile(p, os.O_RDONLY, 0)
		if errors.Is(err, fs.ErrPermission) {
			err = errNoRead
		}
	}
	if err != nil {
		return nil, 0, err
	}
	info, err = f.Stat()
	if err == nil && info.Size() > maxSize {
		err = errTooLarge
	}
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return &handle{path: p, exclusive: exclusive, file: f, writable: writable}, uint32(info.Size()), nil
}

func (d *Folder) remove(key uint32, name string) error {
	p, err := d.find(key, name)
	if err != nil {
		return err
	}
	if p == "." {
		return errWrongType
	}
	if err := d.free(p, true); err != nil {
		return err
	}
	info, err := d.root.Stat(p)
	if err != nil {
		return err
	}
	if !info.IsDir() && info.Mode().Perm()&0o200 == 0 {
		return errNoDelete
	}
	err = d.root.Remove(p)
	if err != nil && info.IsDir() {
		// The systems report this in different ways.
		if f, ferr := d.root.Open(p); ferr == nil {
			names, _ := f.Readdirnames(1)
			f.Close()
			if len(names) > 0 {
				return errNotEmpty
			}
		}
	}
	return err
}

func (d *Folder) rename(fromKey uint32, from string, toKey uint32, to string) error {
	old, err := d.find(fromKey, from)
	if err != nil {
		return err
	}
	if old == "." {
		return errWrongType
	}
	p, err := d.fresh(toKey, to)
	if err == errExists {
		// Only a change between capital and small letters is fine.
		dir, last, werr := d.walk(toKey, to)
		if there, ferr := d.child(dir, last); werr != nil || last == "" || ferr != nil || there != old || !creatable(last) {
			return errExists
		}
		p = path.Join(dir, last)
	} else if err != nil {
		return err
	}
	if p == old {
		return nil
	}
	if strings.HasPrefix(p, old+"/") {
		return errInUse
	}
	if err := d.root.Rename(old, p); err != nil {
		return err
	}
	for _, h := range d.handles {
		if h.path == old {
			h.path = p
		} else if rest, ok := strings.CutPrefix(h.path, old+"/"); ok {
			h.path = p + "/" + rest
		}
	}
	return nil
}

// Protection bits forbid when they are set.
const (
	noDelete = 1
	noWrite  = 4
)

// protect carries over what this computer can store: whether a file may change.
func (d *Folder) protect(key uint32, name string, bits uint32) error {
	p, err := d.find(key, name)
	if err != nil {
		return err
	}
	info, err := d.root.Stat(p)
	if err != nil || info.IsDir() {
		return err
	}
	perm := info.Mode().Perm()
	want := perm | 0o200
	if bits&noWrite != 0 {
		want = perm &^ 0o222
	}
	if want == perm {
		return nil
	}
	return d.root.Chmod(p, want)
}

func (d *Folder) examine(key uint32) ([]byte, error) {
	h, err := d.handle(key)
	if err != nil {
		return nil, err
	}
	if h.path == "." {
		info, err := d.root.Stat(".")
		if err != nil {
			return nil, err
		}
		return entry(d.Volume, info, 1), nil
	}
	var info os.FileInfo
	if h.file != nil {
		info, err = h.file.Stat()
	} else {
		info, err = d.root.Stat(h.path)
	}
	if err != nil {
		return nil, err
	}
	entries, err := d.list(path.Dir(h.path))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.name == path.Base(h.path) {
			return entry(e.as, info, 2), nil
		}
	}
	return nil, errNotFound
}

// next returns as many entries of a directory as fit, from one position on.
// Deleting files does not move the others, because the list was read once.
func (d *Folder) next(key uint32, at int) ([]byte, error) {
	h, err := d.handle(key)
	if err != nil {
		return nil, err
	}
	if at == 0 || h.list == nil {
		if h.list, err = d.list(h.path); err != nil {
			return nil, err
		}
	}
	var out []byte
	for ; at < len(h.list); at++ {
		e := entry(h.list[at].as, h.list[at].info, 2)
		if len(out)+len(e) > maxData {
			break
		}
		out = append(out, e...)
	}
	if out == nil {
		return nil, errNoMore
	}
	return out, nil
}

// entry has the form that amircd uses for the Amiga's own files. dirType is 1
// for the root and 2 for other directories.
func entry(name string, info os.FileInfo, dirType uint32) []byte {
	kind, size, prot := uint32(0xFFFFFFFD), uint32(min(info.Size(), maxSize)), uint32(0)
	if info.IsDir() {
		kind, size = dirType, 0
	} else if info.Mode().Perm()&0o200 == 0 {
		prot = noWrite | noDelete
	}
	days, mins, ticks := toStamp(info.ModTime())
	var b []byte
	for _, v := range []uint32{kind, size, prot, days, mins, ticks} {
		b = be.AppendUint32(b, v)
	}
	n := amiga.ToLatin1(name)
	return append(append(append(b, byte(len(n))), n...), 0)
}

// The Amiga counts local time from 1978, without a zone.
func toStamp(t time.Time) (days, mins, ticks uint32) {
	t = t.Local()
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	n := int(day.Sub(time.Date(1978, 1, 1, 0, 0, 0, 0, time.UTC)).Hours() / 24)
	if n < 0 {
		return 0, 0, 0
	}
	return uint32(n), uint32(t.Hour()*60 + t.Minute()), uint32(t.Second()*50 + t.Nanosecond()/20e6)
}

func fromStamp(days, mins, ticks uint32) time.Time {
	return time.Date(1978, 1, 1+int(days), 0, int(mins), int(ticks/50), int(ticks%50)*20e6, time.Local)
}

// info reports the size in blocks of 512 bytes. Amiga programs often calculate
// it in bytes, so more than 2 GB would confuse them.
func (d *Folder) info() []byte {
	const most = maxSize / 512
	total, free := uint64(most), uint64(most)
	if t, f, err := space(d.Dir); err == nil {
		total, free = min(t/512, most), min(f/512, most)
	}
	state := uint32(82) // can be written
	if d.ReadOnly {
		state = 80
	}
	var b []byte
	for _, v := range []uint32{uint32(total), uint32(total - min(free, total)), state} {
		b = be.AppendUint32(b, v)
	}
	return b
}
