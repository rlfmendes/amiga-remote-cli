// Package agent talks to amircd, the small program that runs on the Amiga.
// docs/PROTOCOL.md describes the wire format; amiga/amircd.c implements it.
package agent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/link"
)

// Operation codes, shared with amiga/amircd.c.
const (
	OpHello       = 0x01
	OpPing        = 0x02
	OpSetBaud     = 0x03
	OpQuit        = 0x04
	OpReboot      = 0x05
	OpDebug       = 0x06
	OpReadMem     = 0x10
	OpWriteMem    = 0x11
	OpAlloc       = 0x12
	OpFree        = 0x13
	OpCall        = 0x14
	OpReadPacked  = 0x15
	OpWritePacked = 0x16
	OpOpen        = 0x20
	OpRead        = 0x21
	OpWrite       = 0x22
	OpClose       = 0x23
	OpStat        = 0x24
	OpDirOpen     = 0x25
	OpDirNext     = 0x26
	OpDelete      = 0x27
	OpRename      = 0x28
	OpMkdir       = 0x29
	OpProtect     = 0x2A
	OpVolumes     = 0x2B
	OpDiskInfo    = 0x2C
	OpExec        = 0x30
	OpPoll        = 0x31
	OpBreak       = 0x32
	OpFloppyOpen  = 0x38
	OpFloppyRead  = 0x39
	OpFloppyWrite = 0x3A
	OpFloppyClose = 0x3B
	OpInput       = 0x40
	OpDiskMount   = 0x50
	OpDiskUnmount = 0x51
	OpDiskNext    = 0x52
	OpView        = 0x60
	OpAttention   = 0xFF // sent by amircd unasked: the disk has a request
)

const (
	sync0, sync1 = 0xA5, 0x5A
	maxPayload   = 1024 + 36
)

var be = binary.BigEndian

// Status is a failure reported by the Amiga: an AmigaDOS error code, or one of
// amircd's own from 1001 on.
type Status uint32

var statusText = map[Status]string{
	103: "not enough memory", 114: "bad template", 121: "file is not executable",
	202: "object is in use", 203: "object already exists", 204: "directory not found",
	205: "object not found", 210: "invalid name", 212: "object is of the wrong type",
	213: "disk is not validated", 214: "disk is write protected", 215: "cannot rename across devices",
	216: "directory is not empty", 218: "volume is not mounted", 219: "seek error",
	221: "disk is full", 222: "object is protected from deletion", 223: "object is write protected",
	224: "object is read protected", 225: "not an AmigaDOS disk", 226: "no disk in drive",
	1001: "the request was malformed", 1002: "a command is already running",
	1003: "no file is open", 1004: "not enough memory", 1005: "not supported on this Amiga",
	1006: "the front screen cannot be shown: it is not a native screen, or no screen is open",
	1007: "this disk is a folder of this computer, so open it here",
	1008: "the floppy did not keep what was written to it",
	// 1100 plus the error of trackdisk.device.
	1120: "read error", 1121: "sector header not found", 1122: "sector damaged", 1123: "sector header damaged",
	1124: "sector header checksum is wrong", 1125: "sector checksum is wrong", 1126: "sectors are missing",
	1127: "sector header damaged", 1129: "the disk was changed", 1130: "the drive cannot find the track",
	1131: "not enough memory", 1132: "there is no such drive", 1133: "unknown kind of drive", 1134: "the drive is in use",
}

func (s Status) Error() string {
	if t := statusText[s]; t != "" {
		return fmt.Sprintf("%s (Amiga error %d)", t, uint32(s))
	}
	return fmt.Sprintf("Amiga error %d", uint32(s))
}

// CRC is CRC-16/CCITT-FALSE.
func CRC(p []byte) uint16 {
	c := uint16(0xFFFF)
	for _, b := range p {
		c ^= uint16(b) << 8
		for range 8 {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x1021
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// Frame encodes one message.
func Frame(op, seq byte, payload []byte) []byte {
	f := []byte{sync0, sync1, op, seq}
	f = be.AppendUint16(f, uint16(len(payload)))
	f = append(f, payload...)
	return be.AppendUint16(f, CRC(f[2:]))
}

var errDamaged = errors.New("damaged reply")

// ReadFrame returns the next intact frame. between bounds the gap inside one.
func ReadFrame(p link.Port, first, between time.Duration) (op, seq byte, payload []byte, err error) {
	end := time.Now().Add(first)
	prev := byte(0)
	for {
		left := time.Until(end)
		if prev == sync0 {
			// A message has begun, so giving up now would lose it.
			left = max(left, between)
		}
		if left <= 0 {
			return 0, 0, nil, link.ErrTimeout
		}
		b, err := p.Next(left)
		if err != nil {
			return 0, 0, nil, err
		}
		if prev == sync0 && b == sync1 {
			break
		}
		prev = b
	}
	head := make([]byte, 4)
	if err := readFull(p, head, between); err != nil {
		return 0, 0, nil, err
	}
	n := int(be.Uint16(head[2:]))
	if n > maxPayload {
		return 0, 0, nil, errDamaged
	}
	body := make([]byte, n+2)
	if err := readFull(p, body, between); err != nil {
		return 0, 0, nil, err
	}
	if CRC(append(head, body[:n]...)) != be.Uint16(body[n:]) {
		return 0, 0, nil, errDamaged
	}
	return head[0], head[1], body[:n], nil
}

func readFull(p link.Port, b []byte, gap time.Duration) error {
	for i := range b {
		c, err := p.Next(gap)
		if err != nil {
			return err
		}
		b[i] = c
	}
	return nil
}
