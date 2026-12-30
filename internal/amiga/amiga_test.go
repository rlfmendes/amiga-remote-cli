package amiga_test

import (
	"image/color"
	"testing"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/session"
)

func open(t *testing.T, port string) *session.Session {
	t.Helper()
	s, err := session.Open(session.Config{Port: port, Baud: 9600})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLists(t *testing.T) {
	s := open(t, "sim:agent")
	tasks, err := amiga.ReadList(s, "tasks")
	if err != nil || len(tasks) != 3 || tasks[0].Name != "Shell Process" || tasks[1].State != "ready, process" {
		t.Fatalf("%+v %v", tasks, err)
	}
	libs, err := amiga.ReadList(s, "libs")
	if err != nil || len(libs) != 3 || libs[1].Name != "dos.library" || libs[1].Version != 40 {
		t.Fatalf("%+v %v", libs, err)
	}
}

func TestDamagedListsEnd(t *testing.T) {
	s := open(t, "sim:agent")
	libs, err := amiga.ReadList(s, "libs")
	if err != nil {
		t.Fatal(err)
	}
	// Point the second library back at itself.
	a := libs[1].Addr
	if err := s.WriteMem(a, []byte{byte(a >> 24), byte(a >> 16), byte(a >> 8), byte(a)}); err != nil {
		t.Fatal(err)
	}
	if _, err := amiga.ReadList(s, "libs"); err == nil {
		t.Fatal("a looping list was not noticed")
	}
}

func TestScreenshot(t *testing.T) {
	s := open(t, "sim:agent")
	scr, err := amiga.FrontScreen(s)
	if err != nil {
		t.Fatal(err)
	}
	pic, err := scr.Capture(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	img := pic.Image()
	for _, c := range []struct {
		x, y int
		want color.RGBA
	}{{5, 5, color.RGBA{255, 255, 255, 255}}, {5, 50, color.RGBA{0, 0x55, 0xAA, 255}}, {160, 100, color.RGBA{255, 0x88, 0, 255}}} {
		if got := img.RGBAAt(c.x, c.y); got != c.want {
			t.Errorf("pixel %d,%d is %v, want %v", c.x, c.y, got, c.want)
		}
	}
}

func TestProtString(t *testing.T) {
	for bits, want := range map[uint32]string{0: "----rwed", 0x0F: "--------", 0x42: "-s--rw-d", 0x10: "---arwed"} {
		if got := (amiga.Entry{Prot: bits}).ProtString(); got != want {
			t.Errorf("%02X: %s, want %s", bits, got, want)
		}
	}
}
