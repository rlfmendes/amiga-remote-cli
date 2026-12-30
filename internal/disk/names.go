package disk

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// maxName is the longest file name that every AmigaDOS version can handle.
const maxName = 30

// amigaName turns a name into one that an Amiga can show, which may be shorter
// or poorer than the original.
func amigaName(name string) string {
	// macOS often stores accents as separate characters.
	r := []rune(norm.NFC.String(name))
	for i, c := range r {
		if c > 0xFF || unicode.IsControl(c) || c == ':' || c == '/' {
			r[i] = '_'
		}
	}
	return shorten(string(r), "")
}

// shorten fits stem, mark and extension of a name into maxName characters.
func shorten(name, mark string) string {
	r := []rune(name)
	if len(r)+len(mark) <= maxName && mark == "" {
		return name
	}
	ext := []rune(filepath.Ext(name))
	if len(ext) > 8 || len(ext) == len(r) {
		ext = nil
	}
	stem := r[:len(r)-len(ext)]
	stem = stem[:min(len(stem), maxName-len(ext)-len(mark))]
	return string(stem) + mark + string(ext)
}

// fold makes names equal that are the same to AmigaDOS.
func fold(name string) string { return strings.ToLower(name) }

// hidden tells which files belong to the computer's own desktop.
func hidden(name string) bool {
	switch strings.ToLower(name) {
	case ".ds_store", "thumbs.db", "desktop.ini":
		return true
	}
	return strings.HasPrefix(name, "._")
}

// alias is a directory entry and its name on the Amiga.
type alias struct {
	name string // on this computer
	as   string // on the Amiga
	info os.FileInfo
}

// aliases names the entries of a directory. The result only depends on the
// entries. Names that need no change keep it, the others get what is left.
func aliases(entries []alias) []alias {
	taken := map[string]bool{}
	for i := range entries {
		e := &entries[i]
		if a := amigaName(e.name); a == norm.NFC.String(e.name) && !taken[fold(a)] {
			e.as = a
			taken[fold(a)] = true
		}
	}
	for i := range entries {
		e := &entries[i]
		if e.as != "" {
			continue
		}
		plain := amigaName(e.name)
		e.as = plain
		for n := 2; taken[fold(e.as)]; n++ {
			e.as = shorten(plain, fmt.Sprintf("~%d", n))
		}
		taken[fold(e.as)] = true
	}
	return entries
}

// creatable tells whether a new file may have this name on this computer.
func creatable(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/:\x00") {
		return false
	}
	if runtime.GOOS != "windows" {
		return true
	}
	last := name[len(name)-1]
	return !strings.ContainsAny(name, `\<>"|?*`) && last != '.' && last != ' ' && filepath.IsLocal(name) &&
		strings.IndexFunc(name, unicode.IsControl) < 0
}

// VolumeName suggests a name for the disk that shows the folder.
func VolumeName(dir string) string {
	name := filepath.Base(dir)
	if name == "." || name == string(filepath.Separator) || strings.HasSuffix(name, ":") {
		return "Computer"
	}
	return amigaName(name)
}
