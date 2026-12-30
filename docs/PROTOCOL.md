# The amircd protocol, version 1

The serial line runs at 8N1. The host sends a request, and `amircd` answers it
before the host sends the next. All numbers are big-endian. Text is ISO 8859-1.

## Frames

| Bytes | Meaning |
|---|---|
| `A5 5A` | start |
| 1 | operation; a reply has bit 7 set |
| 1 | sequence number, repeated in the reply |
| 2 | payload length, at most 1056 in requests and 1060 in replies |
| n | payload |
| 2 | CRC-16/CCITT-FALSE over everything after `A5 5A` |

The payload of a reply starts with a 4-byte status: 0 for success, an AmigaDOS
error code, or 1001 malformed request, 1002 busy, 1003 no file open, 1004 no
memory, 1005 not supported, 1006 no screen that can be shown, 1007 the file is
on the disk that the host itself provides, 1008 a floppy did not keep what was
written, or 1100 plus an error code of `trackdisk.device`. Data only follows a
status of 0.

A frame with a wrong CRC is ignored. The host repeats a request with the same
sequence number when no intact reply arrives. `amircd` recognises the repeat,
does not act again and sends the same reply once more. HELLO is always carried
out. A pause of a quarter of a second ends an incomplete frame.

## Operations

Sizes are in bytes, `z` is text ending in a zero byte, and `text` runs to the
end of the payload.

| Code | Name | Request | Reply |
|---|---|---|---|
| 01 | HELLO | | protocol 1, version 1+1, vertical Hz 1, largest data block 2, exec version 2, revision 2, AttnFlags 2, ExecBase 4, free chip 4, free fast 4, base rate 4, `amircd`'s own file name if known |
| 02 | PING | data | the same data |
| 03 | SETBAUD | rate 4 | sent at the old rate |
| 04 | QUIT | | |
| 05 | REBOOT | `FFFFFFFF` | |
| 06 | DEBUG | | then `amircd` frees the port and calls `Debug()` |
| 10 | READMEM | address 4, length 2, access width 1 | data |
| 11 | WRITEMEM | address 4, access width 1, 0, data | |
| 12 | ALLOC | size 4, flags 4 | address 4 |
| 13 | FREE | address 4, size 4 | |
| 14 | CALL | address 4 | D0 4 |
| 15 | READPACKED | address 4, length 2 | bytes covered 2, PackBits data |
| 16 | WRITEPACKED | address 4, length 2, PackBits data of that length | |
| 20 | OPEN | 0 read or 1 create, text | |
| 21 | READ | offset 4, length 2 | data, empty at the end |
| 22 | WRITE | offset 4, data | |
| 23 | CLOSE | | |
| 24 | STAT | text | entry |
| 25 | DIROPEN | text | |
| 26 | DIRNEXT | | entries, empty at the end |
| 27 | DELETE | text | |
| 28 | RENAME | old z, new text | |
| 29 | MKDIR | text | |
| 2A | PROTECT | bits 4, text | |
| 2B | VOLUMES | | per item: DosList type 1, active 1, name length 1, name |
| 2C | DISKINFO | text | blocks 4, used 4, block size 4, state 4 |
| 30 | EXEC | stack 4, directory z, command z | |
| 31 | POLL | | 0 none, 1 running, 2 finished; return code 4 |
| 32 | BREAK | | sends Ctrl-C |
| 38 | FLOPPYOPEN | drive 1, 0 read or 1 write | sectors 4, sectors per track 2, buffer address 4 |
| 39 | FLOPPYREAD | first sector 4, count 2 | |
| 3A | FLOPPYWRITE | first sector of a track 4 | |
| 3B | FLOPPYCLOSE | | |
| 40 | INPUT | per event: class 1, subclass 1, code 2, qualifier 2, x 2, y 2 | |
| 50 | DISKMOUNT | volume name, up to 30 characters | |
| 51 | DISKUNMOUNT | | |
| 52 | DISKNEXT | answer to the last disk request, if there was one | the next disk request, or nothing |
| 60 | VIEW | flags 1 (1 start again, 2 stop), 0, largest reply wanted 2 | what changed on the front screen, see below |

An entry is type 4 (above 0 for directories), size 4, protection 4, date 12
(struct DateStamp), then name and comment, each with a length byte.

The output of EXEC is in `RAM:amircd.out` once POLL reports 2. Kickstart 1.3
does not report return codes: 0 means the command could be started.

INPUT events are those of `input.device`. For class 4 (pointer position) x and
y are pixels of the front screen.

## Following the screen

`amircd` keeps a copy of what it has sent of the front screen, and VIEW returns
the differences from there. The picture is one run of bytes: row by row, and
within a row plane by plane. Each plane's row is rounded up to whole words. A
reply covers the part `from` to `to`; the next one goes on at `to`, or at the
top after the end. The host may ask again at once, or wait when a round through
the whole picture brought nothing new.

| Bytes | Reply |
|---|---|
| 1 | flags: 1 layout follows, 2 colours follow |
| 1 | 0 |
| 4 | x and y of the pointer, in pixels of the screen |
| 4, 4 | from, to |
| 8 + n | layout: width 2, height 2, view modes 2, depth 1, length n of the title 1, title. The picture is now all zero |
| 2 + 3n | colours: number n 2, then red, green and blue of each |
| rest | tokens |

A token byte holds its kind in the upper two bits and a count minus 1 in the
lower six.

| Kind | Meaning |
|---|---|
| 0 | that many bytes follow |
| 1 | that many bytes are unchanged |
| 2 | that many bytes are the same as one row higher in the same plane |
| 3 | one byte follows, which repeats that many times |

In kinds 1 and 2, lower bits of 63 mean that a word with the count follows.
Bytes between the last token and `to` are unchanged.

HELLO and the flag 2 free the copy; the next VIEW then starts with a layout.
So does another front screen, or one that changed its size, depth or modes.

## The disk

After DISKMOUNT, AmigaDOS has the device `PC:` and a volume with the given name.
What programs want of it becomes disk requests, one at a time. The host fetches
them with DISKNEXT and sends the answer along with the next DISKNEXT.

When a request comes up after a DISKNEXT that returned nothing, `amircd` sends
the frame `A5 5A FF 00 00 00` and its CRC, without being asked. It can get lost,
so the host also sends DISKNEXT every two seconds. Other operations may come
between a request and its answer.

A disk request is number 2, operation 2, a 4, b 4, c 4, and then names, each with
a length byte, or data. An answer is the same number 2, AmigaDOS error 4 (0 for
success), value 4, data. Files and directories have keys, which the host hands
out; key 0 is the root. A name is an AmigaDOS path relative to key a, and may
begin with a volume.

| Code | Operation | a, b, c, rest | Answer |
|---|---|---|---|
| 1 | lock | directory, -2 shared or -1 exclusive, 0, name | key |
| 2 | unlock | key | |
| 3 | duplicate lock | key | key |
| 4 | parent | key | key, 0 for the parent of the root |
| 5 | same object? | key, key | 1 or 0 |
| 6 | examine | key | data: entry |
| 7 | next entries | directory, position | data: entries from there on, error 232 at the end |
| 8 | open | directory, 1004 update, 1005 old or 1006 new, 0, name | key; data: size 4 |
| 9 | close | key | |
| 10 | read | key, offset, length | data, short at the end |
| 11 | write | key, offset, length, data | |
| 12 | set size | key, size | size |
| 13 | delete | directory, 0, 0, name | |
| 14 | rename | directory, directory, 0, old name, new name | |
| 15 | create directory | directory, 0, 0, name | key |
| 16 | protect | directory, bits, 0, name | |
| 17 | set date | directory, days, ticks of the day, name | |
| 18 | disk info | | data: blocks 4, used 4, state 4 |
| 19 | open lock | key of a lock, which ends | key; data: size 4 |
| 20 | change mode | key, 1 exclusive or 0 shared | |

`amircd` takes the disk away after 12 seconds without an intact frame, and at
HELLO. DISKNEXT then fails with 218, and the host may mount again; all keys are
void. QUIT fails with 202 while a program still has something of the disk open.

## Floppies

Version 0.6 added these operations and WRITEPACKED. The buffer holds one track:
FLOPPYREAD fills it for READPACKED, and FLOPPYWRITE writes what WRITEPACKED put
there as a whole track, whatever the disk held before, then reads it back and
compares it (status 1008 when it differs). Both fail with 1129 once the disk has
been changed.

An open floppy is inhibited: AmigaDOS shows it as busy and does not touch it.
FLOPPYCLOSE, HELLO, the end of `amircd`, or 30 seconds without a request close
it and stop the motor.

## Changing the rate

After SETBAUD both sides switch. If `amircd` receives no intact frame for three
seconds after a switch, or for ten seconds later on, it returns to the rate it
was started with. The host therefore sends PING when idle.
