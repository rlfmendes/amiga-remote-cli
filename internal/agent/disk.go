package agent

import (
	"errors"
	"fmt"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/link"
)

// Disk answers what an Amiga asks of a disk that this computer provides.
type Disk interface {
	// Handle answers one request, in the form that docs/PROTOCOL.md describes.
	Handle(req []byte) []byte
	// Reset forgets all open files, because the Amiga has done so.
	Reset()
	Close() error
}

// diskPoll is how often to ask for requests when none are announced. The
// announcement can get lost, and amircd takes the disk away when it hears
// nothing for 12 seconds.
const diskPoll = 2 * time.Second

const (
	statusTaken      = Status(203)
	statusNotMounted = Status(218)
	statusBusy       = Status(1002)
	statusOld        = Status(1005)
)

// ErrTaken reports that the Amiga already has something with the disk's name.
var ErrTaken = errors.New("the Amiga already has a disk, device or assign with this name")

type diskState struct {
	Disk
	name    string
	answer  []byte // to the last request, on its way to the Amiga
	waiting bool   // the Amiga has announced a request
	asked   time.Time
}

// Mount shows d as a disk on the Amiga. From then on the client serves it
// between other requests, and in ServeDisk, which must run whenever the
// connection is idle. The client closes d when the disk goes away.
func (c *Client) Mount(d Disk, name string) error {
	if err := c.Unmount(); err != nil {
		return err
	}
	if err := c.mount(name); err != nil {
		return err
	}
	c.disk = &diskState{Disk: d, name: name, waiting: true}
	return nil
}

func (c *Client) mount(name string) error {
	b, err := str(name)
	if err != nil {
		return err
	}
	switch _, err = c.do(OpDiskMount, b, 4, c.Timeout); err {
	case statusBusy:
		return errors.New("a program on the Amiga keeps its list of disks to itself just now; try again in a moment")
	case statusTaken:
		return ErrTaken
	case statusOld:
		return fmt.Errorf("amircd %s on the Amiga cannot show disks yet; update it: amirc agent update", c.Hello.Version)
	}
	return err
}

// Mounted returns the name of the disk that this client serves, or "".
func (c *Client) Mounted() string {
	if c.disk == nil {
		return ""
	}
	return c.disk.name
}

// Unmount takes the disk away from the Amiga.
func (c *Client) Unmount() error {
	d := c.disk
	if d == nil {
		return nil
	}
	c.disk = nil
	_, err := c.do(OpDiskUnmount, nil, 4, c.Timeout)
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// ServeDisk answers the Amiga's requests for the disk for about this long.
func (c *Client) ServeDisk(limit time.Duration) error {
	for end := time.Now().Add(limit); c.disk != nil; {
		d := c.disk
		if d.waiting || d.answer != nil || time.Since(d.asked) > diskPoll {
			if err := c.serveOne(); err != nil {
				return err
			}
			if !time.Now().Before(end) {
				return nil
			}
			continue
		}
		left := time.Until(end)
		if left <= 0 {
			return nil
		}
		switch op, _, _, err := ReadFrame(c.p, left, 500*time.Millisecond); err {
		case nil:
			d.waiting = d.waiting || op == OpAttention
		case link.ErrTimeout:
			return nil
		case errDamaged:
			_ = c.p.Flush()
			d.waiting = true
		default:
			return err
		}
	}
	return nil
}

// serveOne delivers the last answer, fetches the next request and handles it.
func (c *Client) serveOne() error {
	d := c.disk
	d.waiting = false
	req, err := c.do(OpDiskNext, d.answer, maxPayload, c.Timeout)
	if err == statusNotMounted {
		// It heard nothing from us for a while, perhaps because this computer
		// was asleep. What was open there has been given up.
		d.answer = nil
		d.Reset()
		if err = c.mount(d.name); err == nil {
			d.waiting = true
		}
		return err
	}
	if err != nil {
		return err
	}
	d.answer, d.asked = nil, time.Now()
	if len(req) > 0 {
		d.answer = d.Handle(req)
	}
	return nil
}

// Do sends one request and returns the data of its reply. Lost or damaged
// messages are repeated; amircd recognises repeats and never acts twice. In
// long series of requests, the disk gets its turn here.
func (c *Client) Do(op byte, payload []byte) ([]byte, error) {
	return c.doTurn(op, payload, maxPayload, c.Timeout)
}

// doTurn is do, and then a turn for the disk.
func (c *Client) doTurn(op byte, payload []byte, size int, wait time.Duration) ([]byte, error) {
	b, err := c.do(op, payload, size, wait)
	for i := 0; i < 2 && c.disk != nil && (c.disk.waiting || c.disk.answer != nil); i++ {
		// If the connection is lost, the next request will tell.
		if c.serveOne() != nil {
			break
		}
	}
	return b, err
}

// pause waits, and serves the disk in the meantime.
func (c *Client) pause(d time.Duration) {
	end := time.Now().Add(d)
	if c.disk != nil && c.ServeDisk(d) != nil {
		return
	}
	time.Sleep(time.Until(end))
}
