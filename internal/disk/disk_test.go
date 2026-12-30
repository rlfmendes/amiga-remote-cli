package disk

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
)

type tester struct {
	*testing.T
	d   *Folder
	dir string
}

func folder(t *testing.T, readOnly bool, files ...string) *tester {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(f, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(p, []byte("in "+f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d, err := Open(dir, "Test", readOnly)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return &tester{t, d, dir}
}

func names(ns ...string) []byte {
	var b []byte
	for _, n := range ns {
		l := amiga.ToLatin1(n)
		b = append(append(b, byte(len(l))), l...)
	}
	return b
}

// ask sends a request the way amircd does and checks the error code.
func (t *tester) ask(want dosError, op uint16, a, b, c uint32, rest []byte) (uint32, []byte) {
	t.Helper()
	req := be.AppendUint16([]byte{0x12, 0x34}, op)
	for _, v := range []uint32{a, b, c} {
		req = be.AppendUint32(req, v)
	}
	r := t.d.Handle(append(req, rest...))
	if r[0] != 0x12 || r[1] != 0x34 {
		t.Fatalf("operation %d: the answer has another number", op)
	}
	if got := dosError(be.Uint32(r[2:])); got != want {
		t.Fatalf("operation %d: error %d, want %d", op, got, want)
	}
	return be.Uint32(r[6:]), r[10:]
}

func (t *tester) list(key uint32) []string {
	t.Helper()
	var out []string
	for {
		req := be.AppendUint16([]byte{0, 0}, opNext)
		for _, v := range []uint32{key, uint32(len(out)), 0} {
			req = be.AppendUint32(req, v)
		}
		r := t.d.Handle(req)
		if code := dosError(be.Uint32(r[2:])); code == errNoMore {
			return out
		} else if code != 0 {
			t.Fatal(code)
		}
		if len(r) > 10+maxData {
			t.Fatal("too much for one message")
		}
		for r = r[10:]; len(r) > 0; {
			n := int(r[24])
			out = append(out, amiga.Latin1(r[25:25+n]))
			r = r[26+n:]
		}
	}
}

const shared = 0xFFFFFFFE

func TestPaths(t *testing.T) {
	f := folder(t, false, "top", "Dir/Sub/deep", "Dir/file")
	for name, want := range map[string]dosError{
		"top": 0, "PC:top": 0, "TOP": 0, "": 0, "PC:": 0, "dir": 0, "Dir/": 0, "dir/SUB/Deep": 0,
		"dir/sub//file": 0, "dir//top": 0, "/": errNotFound, "dir///top": errNotFound,
		"..": errNotFound, "../x": errNotFound, "dir/../top": errNotFound, "nothing": errNotFound, "top/x": errInUse,
	} {
		if name == "top/x" {
			continue // the error differs between systems
		}
		f.ask(want, opLock, 0, shared, 0, names(name))
	}
	dir, _ := f.ask(0, opLock, 0, shared, 0, names("Dir/Sub"))
	f.ask(0, opLock, dir, shared, 0, names("deep"))
	f.ask(0, opLock, dir, shared, 0, names("/file"))
	f.ask(0, opLock, dir, shared, 0, names(":top"))
	up, _ := f.ask(0, opParent, dir, 0, 0, nil)
	up, _ = f.ask(0, opParent, up, 0, 0, nil)
	if same, _ := f.ask(0, opSame, up, 0, 0, nil); same != 1 {
		t.Error("the parent of Dir is not the root")
	}
	if none, _ := f.ask(0, opParent, up, 0, 0, nil); none != 0 {
		t.Error("the root has a parent")
	}
}

func TestStaysInside(t *testing.T) {
	f := folder(t, false, "a", "sub/b")
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "secret"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(f.dir, "away")); err != nil {
		t.Skip("no links here:", err)
	}
	if err := os.Symlink("sub", filepath.Join(f.dir, "near")); err != nil {
		t.Fatal(err)
	}
	f.ask(errNotFound, opLock, 0, shared, 0, names("away"))
	f.ask(errNotFound, opOpen, 0, modeOld, 0, names("away/secret"))
	f.ask(errNotFound, opOpen, 0, modeNew, 0, names("away/new"))
	f.ask(0, opOpen, 0, modeOld, 0, names("near/b"))
	if got := strings.Join(f.list(0), " "); got != "a near sub" {
		t.Error(got)
	}
}

func TestNames(t *testing.T) {
	long := "A very long file name that goes on and on.html"
	f := folder(t, false, "Größe", "漢字", "日本", long, strings.Replace(long, "on.", "off.", 1), ".DS_Store")
	got := f.list(0)
	if len(got) != 5 {
		t.Fatalf("%q", got)
	}
	seen := map[string]bool{}
	for _, n := range got {
		if len(amiga.ToLatin1(n)) > maxName || seen[fold(n)] {
			t.Errorf("%q", got)
		}
		seen[fold(n)] = true
		key, _ := f.ask(0, opLock, 0, shared, 0, names(n))
		_, e := f.ask(0, opExamine, key, 0, 0, nil)
		if back := amiga.Latin1(e[25 : 25+int(e[24])]); back != n {
			t.Errorf("%q became %q", n, back)
		}
	}
	if !seen["größe"] || !seen["__"] || !seen["__~2"] || !seen["a very long file name tha.html"] {
		t.Errorf("%q", got)
	}
	f.ask(0, opLock, 0, shared, 0, names(long))
	for _, bad := range []string{".", ".."} {
		f.ask(errBadName, opMkdir, 0, 0, 0, names(bad))
	}
	if runtime.GOOS == "windows" {
		for _, bad := range []string{`a\b`, "a?", "dot.", "NUL", "COM6"} {
			f.ask(errBadName, opMkdir, 0, 0, 0, names(bad))
		}
	}
}

func TestDecomposedName(t *testing.T) {
	if got := amigaName("Gro\u0308\u00dfe"); got != "Größe" {
		t.Errorf("%q", got)
	}
}

func TestManyEntries(t *testing.T) {
	var files []string
	for i := range 200 {
		files = append(files, "file "+strings.Repeat("x", i%15)+string(rune('A'+i/26))+string(rune('a'+i%26)))
	}
	f := folder(t, false, files...)
	if got := f.list(0); len(got) != 200 {
		t.Error(len(got))
	}
}

func TestFiles(t *testing.T) {
	f := folder(t, false, "old", "dir/x")
	k, size := f.ask(0, opOpen, 0, modeOld, 0, names("old"))
	if be.Uint32(size) != 6 {
		t.Error("size", size)
	}
	if _, b := f.ask(0, opRead, k, 3, 1024, nil); string(b) != "old" {
		t.Errorf("%q", b)
	}
	if _, b := f.ask(0, opRead, k, 6, 1024, nil); len(b) != 0 {
		t.Errorf("%q", b)
	}
	f.ask(errInUse, opOpen, 0, modeNew, 0, names("old"))
	f.ask(errInUse, opDelete, 0, 0, 0, names("old"))
	f.ask(0, opClose, k, 0, 0, nil)
	f.ask(errBadLock, opRead, k, 0, 10, nil)

	k, _ = f.ask(0, opOpen, 0, modeNew, 0, names("dir/new"))
	f.ask(errInUse, opLock, 0, shared, 0, names("dir/new"))
	f.ask(0, opWrite, k, 0, 0, []byte("Hello Amiga"))
	f.ask(0, opWrite, k, 6, 0, []byte("World"))
	f.ask(0, opSetSize, k, 8, 0, nil)
	f.ask(0, opClose, k, 0, 0, nil)
	if b, _ := os.ReadFile(filepath.Join(f.dir, "dir", "new")); !bytes.Equal(b, []byte("Hello Wo")) {
		t.Errorf("%q", b)
	}
	f.ask(errWrongType, opOpen, 0, modeOld, 0, names("dir"))
	f.ask(errNotFound, opOpen, 0, modeOld, 0, names("none"))
	f.ask(errNotFound, opOpen, 0, modeNew, 0, names("none/x"))
	f.ask(errNotEmpty, opDelete, 0, 0, 0, names("dir"))
	f.ask(0, opDelete, 0, 0, 0, names("dir/new"))
	f.ask(0, opDelete, 0, 0, 0, names("dir/x"))
	f.ask(0, opDelete, 0, 0, 0, names("dir"))
	f.ask(errWrongType, opDelete, 0, 0, 0, names(""))
}

func TestRename(t *testing.T) {
	f := folder(t, false, "a", "b", "d/in")
	f.ask(errExists, opRename, 0, 0, 0, names("a", "B"))
	f.ask(0, opRename, 0, 0, 0, names("a", "A"))
	in, _ := f.ask(0, opLock, 0, shared, 0, names("d/in"))
	f.ask(0, opRename, 0, 0, 0, names("d", "e"))
	f.ask(0, opExamine, in, 0, 0, nil)
	f.ask(errInUse, opRename, 0, 0, 0, names("e", "e/f"))
	f.ask(0, opRename, 0, 0, 0, names("b", "e/b"))
	if got := strings.Join(f.list(0), " "); got != "A e" {
		t.Error(got)
	}
}

func TestLocks(t *testing.T) {
	f := folder(t, false, "a")
	k, _ := f.ask(0, opLock, 0, shared, 0, names("a"))
	f.ask(errInUse, opLock, 0, exclusiveLock, 0, names("a"))
	f.ask(0, opMode, k, 1, 0, nil)
	f.ask(errInUse, opLock, 0, shared, 0, names("a"))
	file, _ := f.ask(0, opOpenLock, k, 0, 0, nil)
	f.ask(errBadLock, opExamine, k, 0, 0, nil)
	f.ask(0, opClose, file, 0, 0, nil)
	f.ask(0, opLock, 0, exclusiveLock, 0, names("a"))
	f.d.Reset()
	f.ask(0, opLock, 0, exclusiveLock, 0, names("a"))
	made, _ := f.ask(0, opMkdir, 0, 0, 0, names("made"))
	f.ask(errExists, opMkdir, 0, 0, 0, names("Made"))
	f.ask(0, opUnlock, made, 0, 0, nil)
}

func TestProtectionAndDate(t *testing.T) {
	f := folder(t, false, "a")
	f.ask(0, opProtect, 0, noWrite, 0, names("a"))
	k, _ := f.ask(0, opLock, 0, shared, 0, names("a"))
	if _, e := f.ask(0, opExamine, k, 0, 0, nil); be.Uint32(e[8:]) != noWrite|noDelete {
		t.Error("not protected")
	}
	f.ask(0, opUnlock, k, 0, 0, nil)
	f.ask(errNoWrite, opOpen, 0, modeNew, 0, names("a"))
	f.ask(errNoDelete, opDelete, 0, 0, 0, names("a"))
	f.ask(0, opProtect, 0, 0, 0, names("a"))

	when := time.Date(1992, 5, 17, 20, 30, 12, 0, time.Local)
	days, mins, ticks := toStamp(when)
	f.ask(0, opSetDate, 0, days, mins*3000+ticks, names("a"))
	info, err := os.Stat(filepath.Join(f.dir, "a"))
	if err != nil || !info.ModTime().Equal(when) {
		t.Error(info.ModTime(), err)
	}
	f.ask(0, opDelete, 0, 0, 0, names("a"))
}

func TestReadOnly(t *testing.T) {
	f := folder(t, true, "a")
	k, _ := f.ask(0, opOpen, 0, modeOld, 0, names("a"))
	f.ask(errProtected, opWrite, k, 0, 0, []byte("x"))
	f.ask(errProtected, opOpen, 0, modeNew, 0, names("a"))
	f.ask(errProtected, opOpen, 0, modeNew, 0, names("b"))
	f.ask(errProtected, opDelete, 0, 0, 0, names("a"))
	f.ask(errProtected, opMkdir, 0, 0, 0, names("b"))
	if _, i := f.ask(0, opInfo, 0, 0, 0, nil); be.Uint32(i[8:]) != 80 {
		t.Error("the disk does not look write-protected")
	}
	if b, _ := os.ReadFile(filepath.Join(f.dir, "a")); string(b) != "in a" {
		t.Errorf("%q", b)
	}
}

func TestDamagedRequests(t *testing.T) {
	f := folder(t, false, "a")
	f.ask(errBadRequest, opLock, 0, shared, 0, nil)
	f.ask(errBadRequest, opLock, 0, shared, 0, []byte{9, 'a'})
	f.ask(errUnknown, 99, 0, 0, 0, nil)
	f.d.Handle([]byte{1, 2, 3})
}

func TestVolumeName(t *testing.T) {
	for dir, want := range map[string]string{"/": "Computer", "/home/me/Amiga Stuff": "Amiga Stuff"} {
		if got := VolumeName(filepath.FromSlash(dir)); got != want {
			t.Errorf("%s: %q", dir, got)
		}
	}
	if _, err := Open(t.TempDir(), "a/b", false); err == nil {
		t.Error("a name with a slash was accepted")
	}
}
