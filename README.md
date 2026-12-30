# amirc

Control a Commodore Amiga over its serial port from Windows, Linux or macOS,
with a command line, a full screen text interface and a graphical interface.

![The Screen page of the graphical interface, showing a Shell and a clock on an emulated Amiga](docs/screen.png)

It reaches the Amiga in two ways, and finds out by itself which one works:

| | ROM debugger (`sad`, `wack`) | `amircd` (`agent`) |
|---|---|---|
| Needed on the Amiga | nothing | one 40 KB program |
| Kickstart | 1.3 and later | 1.3 and later |
| System overview, memory, screenshots | yes | yes |
| Live screen, to work on the Amiga from here | no | yes |
| Files, floppy images, AmigaDOS commands, keyboard, mouse | no | yes |
| A folder of your computer as a disk on the Amiga | no | yes |
| Works after a crash | yes | no |
| AmigaOS while connected | stopped | running |

Kickstart 3.0 and later contain the debugger SAD, older ones ROM-Wack. ROM-Wack
was made for people to type at, so it is slow: about 130 bytes a second, or some
four minutes for a screenshot. It also cannot call subroutines or write single
bytes.

## Status

Both ways work on a real A600 with Kickstart 2.05. Through ROM-Wack: system
overview, registers, memory, a screenshot, and installing `amircd`. Through
`amircd`, at 38400 baud: files in both directions, commands, a screenshot and
the system lists, updating itself, the status window, the live screen with
keyboard and mouse, and a folder of a Windows computer as a disk, in a Shell and
on the Workbench. A full Workbench picture takes 2.7 seconds, and an opened menu
shows after a quarter of a second. Entering the debugger from `amircd` has only
been tested on emulated Amigas (68000 and 68020) with the AROS ROM, and floppy
images only on a 68020 one.

SAD support follows Commodore's documentation and has only been tested against
a simulator. **Nothing has been tested on a real Kickstart 1.3 yet.**

## Install

With [Go](https://go.dev/dl/) installed:

    git clone https://github.com/rlfmendes/amiga-remote-cli
    cd amiga-remote-cli
    go build ./cmd/amirc

This gives one program without further files; on Windows it is `amirc.exe`.

Connect the computer and the Amiga with a null modem cable. An Amiga 1000 has a
different serial connector and needs its own cable.

## Try it without an Amiga

    amirc -p sim:agent gui
    amirc -p sim:agent tui
    amirc -p sim:sad regs
    amirc -p sim:wack info

## Use

    amirc ports                      # which serial ports are there?
    amirc -p COM3 info               # Windows
    amirc -p /dev/ttyUSB0 info       # Linux
    amirc -p /dev/cu.usbserial-1 info  # macOS

Set `AMIRC_PORT` to leave out `-p`. `amirc -h` lists all commands.

    amirc gui                        # graphical interface, opens in the browser
    amirc tui                        # full screen text interface
    amirc get SYS:S/Startup-Sequence
    amirc put game.lha DH0:Downloads
    amirc adf read workbench.adf     # copy the floppy in DF0: to an image file
    amirc adf write game.adf DF1:    # write an image to a floppy, erasing it
    amirc rom kick.rom               # copy the Kickstart ROM to a file
    amirc run "List SYS: ALL"
    amirc mount ~/amiga              # a folder of this computer as an Amiga disk
    amirc screenshot amiga.png
    amirc key amiga+m
    amirc console                    # many commands over one connection

On Linux your user must be in the group that owns the port, usually `dialout`.

### Remote desktop

The Screen page of `amirc gui` shows the Amiga's front screen live, and your
mouse and keyboard control it. Only what changes travels over the cable, so it
suits Workbench and other programs that stand still most of the time, not games
or animations. It shows native screens in all modes, but no graphics cards.

* Keys work by their place on the keyboard, with the keymap set on the Amiga.
  Command and Windows are the Amiga keys, and so is the right Ctrl key. F12 is
  Help. Browsers and systems keep some combinations for themselves; use the
  *Left Amiga* and *Right Amiga* buttons for those, or full screen in Chrome or
  Edge.
* The real mouse and keyboard of the Amiga keep working.

### With amircd

`amirc agent save` writes the program `amircd` and the disk image `amircd.adf`.

* On Kickstart 1.x and 2.x, amirc can send it over the serial cable. Stop the
  Amiga in ROM-Wack (see below) and run `amirc agent install`. That writes
  `SYS:Utilities/amircd`, or the file you name, such as `RAM:amircd`, starts it,
  and lets AmigaOS continue. It takes about a minute. It does not work after
  a crash.
* Or copy `amircd` to the Amiga in any way you have, and start it from a Shell.
* Or boot from the disk image, without Workbench; see below.

That one file is all the Amiga needs. Started from a Shell, `amircd` writes its
icon, `amircd.info`, next to itself when there is none (not with `NOICON`).

* Double-click the icon to start it. Double-click it again, or run
  `amircd STATUS`, to see its status window. Closing the window does not stop
  `amircd`.
* To stop it, click *Quit amircd* in the window, run `amircd QUIT` on the Amiga,
  or `amirc agent quit` on this computer.
* The icon's tool types `BAUD`, `DEVICE`, `UNIT` and `RTSCTS` hold the options.
  `WINDOW=NO` starts it without the window, for the WBStartup drawer.
* When `amircd` on the Amiga is older than the one inside `amirc`, `amirc` says
  so as it connects. The full-screen and graphical interfaces offer to update
  it; on the command line, run `amirc agent update`. Nothing is updated without
  asking. The new file goes where the old one was, and if the transfer fails,
  the old one stays and keeps running.

The Machine pages of `tui` and `gui` can do all of this too: install, update,
save and quit. `install` always asks where to, and nothing is written to the
Amiga's disks unless you do that. An `amircd` on the RAM disk is gone after a
reboot; from `SYS:Utilities` you can start it again.

Usage on the Amiga: `amircd [baud] [device] [unit] [RTSCTS] [REPLACE] [NOICON]
[DEMO]`. `DEMO` is the screen of the boot disk, see below.

It begins at 9600 baud, and amirc then moves to the fastest rate up to 38400
that proves reliable. Try `-fast 115200` with an accelerated Amiga. `amircd`
uses `serial.device`; when that is missing, or with `amircd PAULA`, it drives
the built-in port by itself.

### Boot straight into amircd

`amircd.adf` boots any Amiga into `amircd` alone, without Workbench or a hard
disk. That suits copying floppies, files and the ROM.

    amirc agent save                 # writes amircd.adf
    amirc adf write amircd.adf       # to a floppy, with amircd already running

Or give the image to a Gotek. Then start the Amiga with that disk in DF0:.

* `amircd` stays in memory, so once `amirc info` answers you can take the disk
  out and use the drive for others. One drive is enough.
* The disk has no `serial.device`, because that belongs to Commodore, so
  `amircd` drives the port by itself. This works on a real A600.
* A full screen with effects and music shows the connection, and a grid that
  fills up while a floppy is copied. On the Amiga, `M` turns the music off, `E`
  the effects, and Esc goes to the normal status window. The effects slow down
  while data travels.
* The live screen and screenshots of `amirc` show the logo and the status, but
  not the effects, which only exist in the custom chips.
* After `amirc agent update`, the plain `amircd` runs until the next boot.
* It holds no AmigaDOS commands, so `amirc run` only finds those built into the
  ROM, and on 1.3 none. `ls`, `get`, `put`, `adf` and `rom` do not need them.

### The Kickstart ROM

`amirc rom FILE` copies the ROM, 256 or 512 KB, and checks it with the checksum
that it contains. The Machine page of `tui` and `gui` can do it too. It takes
some minutes with `amircd`, and works through the ROM debugger as well, though
ROM-Wack needs over an hour for 512 KB. When an accelerator or a tool runs the
Amiga from a Kickstart in RAM, the copy is of that one.

### A folder as a disk on the Amiga

    amirc mount ~/amiga              # the disk is called amiga:
    amirc mount ~/amiga Transfer     # or give it a name
    amirc mount ~/amiga readonly     # the Amiga cannot change anything

The folder appears on the Workbench and works in a Shell, also as `PC:`. Programs
can start from it, and what they save lands in the folder. Leave `amirc mount`
running; Ctrl-C takes the disk away. As only one program can use the serial port,
use `mount` in `amirc console`, the Files page of `gui`, or `s` on the Files page
of `tui` to do other things at the same time.

* Without `readonly`, programs on the Amiga can change and delete the files in the
  folder. They cannot reach anything outside it, also not through links.
* Names longer than 30 characters are shortened, and letters that the Amiga does
  not have become `_`. The files keep their names.
* Of the protection bits only write protection is kept. Comments are lost.
* The Amiga sees at most 2 GB, and no larger files.
* Workbench only shows files without an icon with *Show > All Files*.
* `amircd` cannot end while a program still has something on the disk open.

### Floppy images

With `amircd` running, amirc copies whole floppies to and from ADF files, also on
the Floppy page of `tui` and `gui`. It takes any drive from DF0: to DF3:, and
double (880 KB) and high density (1760 KB) disks.

* A full disk takes some minutes at 38400 baud. Empty parts go faster, because
  the data is compressed on the way.
* Writing erases the floppy, which need not be formatted. amirc first says which
  disk is in the drive and asks; `yes` at the end of the command answers that in
  advance. Every track is read back and compared, and tried up to three times.
* Sectors that cannot be read become zeros in the image. amirc lists them and
  returns an error, but keeps the image.
* Disks in a format of their own, such as many copy-protected games, do not fit
  in an ADF.
* If a copy to the floppy is stopped halfway, the floppy is only partly written.

### With the ROM debugger

The Amiga must be stopped in the debugger first. Any of these does it:

* A program calls exec's `Debug()`. With `amircd` running, use `amirc debug`.
  Without it, start Workbench with `LoadWB -debug` and choose *Debug* in the
  extra menu.
* The Amiga has crashed and is blinking its power LED: `amirc -crash info`.

AmigaOS stands still in the meantime. ROM-Wack waits forever, but SAD gives up and continues after
about 20 seconds without contact, so work in `amirc console`, `tui` or `gui`,
which keep it waiting. `amirc resume` continues AmigaOS.

## Safety

Everyone who can reach the serial port can control an Amiga running `amircd`.
The graphical interface only accepts connections from this computer, and only
with the secret in the address that `amirc gui` prints.

Reading or writing addresses without memory behind them can crash an Amiga.

## Develop

The dev container has everything to build and test both amirc and the program
for the Amiga, so your computer only needs Docker or something like it. It runs
on Intel and ARM, which includes Macs with Apple silicon. Open the repository in
VS Code with the Dev Containers extension, choose *Reopen in Container*, and run
the checks of CI in its terminal:

    go run ./tools/ci all

Or without VS Code. The volume `amirc-home` keeps downloads and compiled
packages, so later runs are faster:

    docker build -t amirc-dev .devcontainer
    docker run --rm -v "${PWD}:/work" -w /work -v amirc-home:/home/ubuntu amirc-dev go run ./tools/ci all

On a Linux computer, add `--user root` if your user id is not 1000.

This tests amirc against simulated Amigas, builds it for every system into
`dist`, rebuilds `amircd` to see that the checked-in files match their source,
and uses `amircd` on an emulated A1200 (FS-UAE with the free AROS ROM, without a
window). The emulator has no Commodore ROM, and so none of its debuggers. A
container usually cannot reach the serial port: run the amirc from `dist`
outside it.

To use amirc by hand on that emulated Amiga, start it in the container and leave
it running:

    go run ./tools/emulator

It builds `./amirc` and prints how to connect from a second terminal. With VS
Code, `./amirc gui` opens in the browser of your computer, and shows the Amiga's
screen. The boot disk holds no AmigaDOS commands and no Workbench.

Name steps to run just those, such as `go run ./tools/ci test emulator`; `-h`
lists them. Without `all`, it runs those that only need Go, on Windows, Linux or
macOS.

After changing `amircd`, run `amiga/build.sh` and commit the results, which are
checked in so that building amirc only needs Go. Outside the dev container it
needs Docker, Python and [amitools](https://pypi.org/project/amitools/).

[docs/PROTOCOL.md](docs/PROTOCOL.md) describes the protocol of `amircd`.

## License

amirc and `amircd` are under the [MIT license](LICENSE).
[THIRD_PARTY_LICENSES.txt](THIRD_PARTY_LICENSES.txt) holds the licenses of the
libraries inside amirc, and says where the startup code of the disk image comes
from, which is under the GPL. Pass both files on with the program.
