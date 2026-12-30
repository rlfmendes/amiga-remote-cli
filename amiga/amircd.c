/*
 * amircd - the Amiga side of amirc.
 *
 * A single, startup-code-free executable that answers framed requests on
 * serial.device. It only relies on Kickstart 1.3 calls; anything newer is
 * guarded by a library version check. The wire format is in docs/PROTOCOL.md.
 *
 * Usage: amircd [baud] [device] [unit] [RTSCTS] [REPLACE] [NOICON]
 *        amircd STATUS | QUIT | DEMO
 *
 * Only one copy runs. Starting it again, also from its icon, opens a status
 * window in the running one; closing that window does not end it.
 *
 * DEMO shows a full screen with effects and music instead (demo.c). The boot
 * disk starts amircd that way.
 *
 * This one file is all that is needed: started from a Shell, amircd writes its
 * own icon next to itself when there is none. NOICON prevents that.
 *
 * serial.device lives on disk, not in ROM. When it is missing, or when the
 * device is given as PAULA, amircd drives the built-in port by itself.
 */
#include <exec/types.h>
#include <exec/execbase.h>
#include <exec/memory.h>
#include <exec/io.h>
#include <exec/ports.h>
#include <exec/errors.h>
#include <devices/audio.h>
#include <devices/serial.h>
#include <devices/timer.h>
#include <devices/trackdisk.h>
#include <devices/input.h>
#include <devices/inputevent.h>
#include <exec/interrupts.h>
#include <hardware/custom.h>
#include <hardware/cia.h>
#include <hardware/dmabits.h>
#include <hardware/intbits.h>
#include <resources/misc.h>
#include <dos/dos.h>
#include <dos/dosextens.h>
#include <dos/dostags.h>
#include <intuition/intuitionbase.h>
#include <graphics/view.h>
#include <graphics/clip.h>
#include <graphics/gfxbase.h>
#include <graphics/rastport.h>
#include <graphics/text.h>
#include <intuition/screens.h>
#include <workbench/workbench.h>
#include <workbench/startup.h>
#include <proto/exec.h>
#include <proto/dos.h>
#include <proto/misc.h>
#include <proto/intuition.h>
#include <proto/graphics.h>
#include <proto/icon.h>

#define PROTO_VERSION 1
#define VER_MAJOR 0
#define VER_MINOR 7

#define SYNC0 0xA5
#define SYNC1 0x5A
#define HEADER 6              /* sync, sync, op, seq, len.w */
#define MAX_DATA 1024         /* largest data block in one frame */
#define MAX_PAYLOAD (MAX_DATA + 32)
#define RX_CHUNK 256
#define IDLE_TICKS 10         /* seconds of silence before the base rate returns */
#define TRIAL_TICKS 3         /* same, when a new rate has not been proven yet */

/* Our own status codes sit above every AmigaDOS IoErr() value. */
#define E_BADREQ 1001
#define E_BUSY 1002
#define E_NOTOPEN 1003
#define E_NOMEM 1004
#define E_UNSUPPORTED 1005
#define E_NOSCREEN 1006
#define E_OWNDISK 1007
#define E_VERIFY 1008
#define E_TRACKDISK 1100      /* plus the error code of trackdisk.device */

enum {
    OP_HELLO = 0x01, OP_PING, OP_SETBAUD, OP_QUIT, OP_REBOOT, OP_DEBUG,
    OP_READMEM = 0x10, OP_WRITEMEM, OP_ALLOC, OP_FREE, OP_CALL, OP_READPACKED,
    OP_WRITEPACKED,
    OP_OPEN = 0x20, OP_READ, OP_WRITE, OP_CLOSE, OP_STAT, OP_DIROPEN,
    OP_DIRNEXT, OP_DELETE, OP_RENAME, OP_MKDIR, OP_PROTECT, OP_VOLUMES,
    OP_DISKINFO,
    OP_EXEC = 0x30, OP_POLL, OP_BREAK,
    OP_FLOPPYOPEN = 0x38, OP_FLOPPYREAD, OP_FLOPPYWRITE, OP_FLOPPYCLOSE,
    OP_INPUT = 0x40,
    OP_DISKMOUNT = 0x50, OP_DISKUNMOUNT, OP_DISKNEXT,
    OP_VIEW = 0x60,
    OP_ATTENTION = 0xFF       /* sent unasked: the disk has a request */
};

enum { AFTER_NONE, AFTER_BAUD, AFTER_QUIT, AFTER_REBOOT, AFTER_DEBUG };

#define OUTPUT_FILE "RAM:amircd.out"

static LONG run(UBYTE *args, LONG arglen);

/* Entry point: must stay the first function in the file. */
LONG _start(register LONG arglen __asm("d0"), register UBYTE *args __asm("a0"))
{
    return run(args, arglen);
}

/* Constants share the code segment, so they too must follow _start(). */
#include "icon.h"

struct ExecBase *SysBase;
struct DosLibrary *DOSBase;
struct IntuitionBase *IntuitionBase;
struct GfxBase *GfxBase;
struct Library *IconBase;

static const char version_tag[] __attribute__((used)) = "$VER: amircd 0.7 (29.12.2026)";

static struct Process *self;
static struct MsgPort *serPort, *timPort, *inpPort, *lagPort;
static struct IOExtSer *serRead, *serWrite;
static struct timerequest *timReq, *lagReq;    /* lagReq is for disk.c */
static struct IOStdReq *inpReq;
static BOOL serOpen, timOpen, inpOpen, readPending, timPending;

static ULONG baseBaud = 9600, curBaud, wantBaud;
static UBYTE devName[64] = "serial.device";
static ULONG devUnit;
static BOOL rtscts, wantPaula, defaultDevice = TRUE;
static WORD idleTicks, idleLimit;
static BOOL replace;           /* wait for a running copy to end */

static UBYTE ownPath[200];     /* this program's file, when ownKnown */
static BOOL ownKnown;

/* For the status window. */
static ULONG rxTotal, txSum, requests, damaged;
static ULONG startTime, lastRequest;    /* seconds, see now() */
static struct Window *win;
static ULONG fastBaud;                 /* what the last host switched to, or 0 */
static BOOL stale;                     /* the window needs to be redrawn */
static void refresh(void);

/* For the screen of the boot disk, see demo.c. */
enum { CELL_DONE = 1, CELL_EMPTY, CELL_BAD };
static struct DemoChip *demo;
static volatile UWORD demoBusy;
static UWORD floppyAt;                 /* the track of the last request */
static void demoTrack(ULONG first, BOOL good);
static void demoClearGrid(void);
static void demoStatus(void);
static void closeDemo(void);
static BOOL openDemo(void);

static UWORD crcTable[256];
static UBYTE rxByte;
static UBYTE rxChunk[RX_CHUNK];
static UBYTE rxFrame[HEADER + MAX_PAYLOAD + 2] __attribute__((aligned(4)));
static UWORD rxCount;
static UBYTE txFrame[HEADER + 4 + MAX_PAYLOAD + 2] __attribute__((aligned(4)));
static UWORD txTotal;          /* 0 until a reply exists to repeat */
static UBYTE after;

static BPTR fileHandle, dirLock;
static BOOL dirDone;
/* Longword aligned: DOS takes BPTRs to these. */
static struct FileInfoBlock fib __attribute__((aligned(4)));
static struct InfoData infoData __attribute__((aligned(4)));

/* ---- background command ---- */

static volatile UBYTE jobState;    /* 0 none, 1 running, 2 finished */
static volatile LONG jobResult;
static UBYTE jobCmd[MAX_PAYLOAD + 1], jobDir[MAX_PAYLOAD + 1];
static ULONG jobStack;
static volatile BPTR jobOut;       /* output handle, identifies the command's CLI */

static void jobEntry(void);

/* CreateProc() wants a seglist, so describe a one-instruction segment. */
static struct {
    ULONG size;
    BPTR next;
    UWORD jmp;
    void (*target)(void);
} __attribute__((packed, aligned(4))) jobSeg = { 16, 0, 0x4EF9, jobEntry };

static LONG newer(UWORD v) { return SysBase->LibNode.lib_Version >= v; }

static void jobEntry(void)
{
    struct Process *me = (struct Process *)FindTask(NULL);
    BPTR in, out, dir = 0, old = 0;
    LONG rc = -1;

    me->pr_WindowPtr = (APTR)-1;
    in = Open((STRPTR)"NIL:", MODE_OLDFILE);
    jobOut = out = Open((STRPTR)OUTPUT_FILE, MODE_NEWFILE);
    if (jobDir[0]) {
        dir = Lock((STRPTR)jobDir, ACCESS_READ);
        if (dir) old = CurrentDir(dir);
    }
    if (out && (dir || !jobDir[0])) {
        if (newer(36)) {
            struct TagItem tags[5];
            tags[0].ti_Tag = SYS_Input;     tags[0].ti_Data = in;
            tags[1].ti_Tag = SYS_Output;    tags[1].ti_Data = out;
            tags[2].ti_Tag = SYS_UserShell; tags[2].ti_Data = TRUE;
            tags[3].ti_Tag = NP_StackSize;  tags[3].ti_Data = jobStack;
            tags[4].ti_Tag = TAG_DONE;      tags[4].ti_Data = 0;
            rc = SystemTagList((STRPTR)jobCmd, tags);
        } else {
            /* 1.3 reports only whether the command could be started. */
            rc = Execute((STRPTR)jobCmd, 0, out) ? 0 : -1;
        }
    }
    if (dir) UnLock(CurrentDir(old));
    jobOut = 0;
    if (out) Close(out);
    if (in) Close(in);
    jobResult = rc;
    /* Ends with RemTask(), so the main program cannot unload us too early. */
    Forbid();
    jobState = 2;
}

/* ---- small helpers ---- */

static UWORD get16(const UBYTE *p) { return (UWORD)((p[0] << 8) | p[1]); }
static ULONG get32(const UBYTE *p)
{
    return ((ULONG)p[0] << 24) | ((ULONG)p[1] << 16) | ((ULONG)p[2] << 8) | p[3];
}
static UBYTE *put16(UBYTE *p, UWORD v) { *p++ = v >> 8; *p++ = v; return p; }
static UBYTE *put32(UBYTE *p, ULONG v) { p = put16(p, v >> 16); return put16(p, v); }

static UWORD slen(const UBYTE *s) { UWORD n = 0; while (s[n]) n++; return n; }

static UBYTE *putStr(UBYTE *p, const UBYTE *s, UWORD n)
{
    *p++ = n;
    while (n--) *p++ = *s++;
    return p;
}

static void crcInit(void)
{
    UWORD i, j, c;
    for (i = 0; i < 256; i++) {
        c = i << 8;
        for (j = 0; j < 8; j++) c = (c & 0x8000) ? (c << 1) ^ 0x1021 : c << 1;
        crcTable[i] = c;
    }
}

static UWORD crc16(const UBYTE *p, UWORD n)
{
    UWORD c = 0xFFFF;
    while (n--) c = (c << 8) ^ crcTable[(c >> 8) ^ *p++];
    return c;
}

static ULONG now(void)
{
    struct DateStamp d;
    DateStamp(&d);
    return (ULONG)d.ds_Days * 86400 + d.ds_Minute * 60 + d.ds_Tick / TICKS_PER_SECOND;
}

/* CreateMsgPort() and CreateIORequest() only exist from 2.0 on. */
static struct MsgPort *makePort(void)
{
    BYTE sig = AllocSignal(-1);
    struct MsgPort *mp;

    if (sig == -1) return NULL;
    mp = AllocMem(sizeof(*mp), MEMF_PUBLIC | MEMF_CLEAR);
    if (!mp) { FreeSignal(sig); return NULL; }
    mp->mp_Node.ln_Type = NT_MSGPORT;
    mp->mp_Flags = PA_SIGNAL;
    mp->mp_SigBit = sig;
    mp->mp_SigTask = (struct Task *)self;
    mp->mp_MsgList.lh_Head = (struct Node *)&mp->mp_MsgList.lh_Tail;
    mp->mp_MsgList.lh_TailPred = (struct Node *)&mp->mp_MsgList.lh_Head;
    return mp;
}

static void dropPort(struct MsgPort *mp)
{
    if (!mp) return;
    FreeSignal(mp->mp_SigBit);
    FreeMem(mp, sizeof(*mp));
}

static APTR makeReq(struct MsgPort *mp, ULONG size)
{
    struct IORequest *io;
    if (!mp) return NULL;
    io = AllocMem(size, MEMF_PUBLIC | MEMF_CLEAR);
    if (!io) return NULL;
    io->io_Message.mn_Node.ln_Type = NT_MESSAGE;
    io->io_Message.mn_ReplyPort = mp;
    io->io_Message.mn_Length = size;
    return io;
}

/* ---- serial ---- */

/*
 * Direct driver for the built-in port. misc.resource arbitrates ownership, so
 * this never fights with an open serial.device.
 */
#define custom (*(volatile struct Custom *)0xDFF000)
#define ciabPra (*(volatile UBYTE *)0xBFD000)
#define ciabDdra (*(volatile UBYTE *)0xBFD200)
#define RING 4096             /* a power of two */

static BOOL paula;            /* the direct driver is in use */
struct Library *MiscBase;
static BYTE paulaSig = -1;
static volatile UBYTE ring[RING];
static volatile UWORD ringIn, ringOut;
static const UBYTE *volatile txNext;
static volatile UWORD txLeft;
static struct Interrupt rbfInt, tbeInt, *oldRbf, *oldTbe;

/* Exec needs D2-D7 and A2-A4 preserved, which the C calling convention does. */
static void rbfHandler(void)
{
    UWORD d = custom.serdatr, next = (ringIn + 1) & (RING - 1);

    custom.intreq = INTF_RBF;
    if (next != ringOut) {
        ring[ringIn] = d;
        ringIn = next;
    }
    Signal((struct Task *)self, 1UL << paulaSig);
}

static void tbeHandler(void)
{
    custom.intreq = INTF_TBE;
    if (txLeft) {
        txLeft--;
        custom.serdat = 0x100 | *txNext++;
    } else {
        custom.intena = INTF_TBE;
        Signal((struct Task *)self, 1UL << paulaSig);
    }
}

static void paulaBaud(ULONG baud)
{
    /* The colour clock is five times the E clock, which exec knows from 2.0 on. */
    ULONG clock = newer(36) ? SysBase->ex_EClockFrequency * 5
                            : SysBase->VBlankFrequency == 50 ? 3546895 : 3579545;
    custom.serper = (clock + baud / 2) / baud - 1;
}

static BOOL paulaOpen(void)
{
    if (!MiscBase) MiscBase = OpenResource((STRPTR)"misc.resource");
    if (!MiscBase) return FALSE;
    if (AllocMiscResource(MR_SERIALPORT, (STRPTR)"amircd")) return FALSE;
    if (AllocMiscResource(MR_SERIALBITS, (STRPTR)"amircd")) {
        FreeMiscResource(MR_SERIALPORT);
        return FALSE;
    }
    if (paulaSig == -1) paulaSig = AllocSignal(-1);
    if (paulaSig == -1) {
        FreeMiscResource(MR_SERIALBITS);
        FreeMiscResource(MR_SERIALPORT);
        return FALSE;
    }
    ringIn = ringOut = 0;
    txLeft = 0;
    custom.intena = INTF_RBF | INTF_TBE;
    rbfInt.is_Node.ln_Type = tbeInt.is_Node.ln_Type = NT_INTERRUPT;
    rbfInt.is_Node.ln_Name = tbeInt.is_Node.ln_Name = (char *)"amircd";
    rbfInt.is_Code = (void (*)())rbfHandler;
    tbeInt.is_Code = (void (*)())tbeHandler;
    oldRbf = SetIntVector(INTB_RBF, &rbfInt);
    oldTbe = SetIntVector(INTB_TBE, &tbeInt);
    /* Assert DTR and RTS, which are active low. */
    Disable();
    ciabDdra |= CIAF_COMDTR | CIAF_COMRTS;
    ciabPra &= ~(CIAF_COMDTR | CIAF_COMRTS);
    Enable();
    paulaBaud(baseBaud);
    curBaud = baseBaud;
    custom.intreq = INTF_RBF | INTF_TBE;
    custom.intena = INTF_SETCLR | INTF_RBF;
    return paula = serOpen = TRUE;
}

static void paulaClose(void)
{
    custom.intena = INTF_RBF | INTF_TBE;
    custom.intreq = INTF_RBF | INTF_TBE;
    SetIntVector(INTB_RBF, oldRbf);
    SetIntVector(INTB_TBE, oldTbe);
    FreeMiscResource(MR_SERIALBITS);
    FreeMiscResource(MR_SERIALPORT);
    paula = serOpen = FALSE;
}

static void paulaSend(const UBYTE *p, UWORD n)
{
    txNext = p + 1;
    txLeft = n - 1;
    custom.intreq = INTF_TBE;
    custom.serdat = 0x100 | *p;
    custom.intena = INTF_SETCLR | INTF_TBE;
    /* Incoming data shares the signal, so watch the interrupt enable bit. */
    while (custom.intenar & INTF_TBE) Wait(1UL << paulaSig);
    /* We may have swallowed the signal of a received byte. */
    SetSignal(1UL << paulaSig, 1UL << paulaSig);
}

static void startRead(void)
{
    if (paula) return;
    serRead->IOSer.io_Command = CMD_READ;
    serRead->IOSer.io_Data = &rxByte;
    serRead->IOSer.io_Length = 1;
    SendIO((struct IORequest *)serRead);
    readPending = TRUE;
}

static void stopRead(void)
{
    if (!readPending) return;
    AbortIO((struct IORequest *)serRead);
    WaitIO((struct IORequest *)serRead);
    readPending = FALSE;
}

static BOOL setBaud(ULONG baud)
{
    BOOL ok;
    if (paula) {
        paulaBaud(baud);
        curBaud = baud;
        return TRUE;
    }
    serWrite->IOSer.io_Command = SDCMD_SETPARAMS;
    serWrite->io_Baud = baud;
    serWrite->io_RBufLen = 4096;
    serWrite->io_ReadLen = 8;
    serWrite->io_WriteLen = 8;
    serWrite->io_StopBits = 1;
    serWrite->io_SerFlags = SERF_XDISABLED | (rtscts ? SERF_7WIRE : 0);
    ok = DoIO((struct IORequest *)serWrite) == 0;
    if (ok) curBaud = baud;
    return ok;
}

static BOOL openSerial(void)
{
    serWrite->io_SerFlags = SERF_XDISABLED | (rtscts ? SERF_7WIRE : 0);
    if (wantPaula) return paulaOpen();
    if (OpenDevice((STRPTR)devName, devUnit, (struct IORequest *)serWrite, 0)) {
        /* Error -1 means the device itself is missing, not that it is busy. */
        if (!defaultDevice || serWrite->IOSer.io_Error != IOERR_OPENFAIL) return FALSE;
        return paulaOpen();
    }
    serOpen = TRUE;
    if (!setBaud(baseBaud)) return FALSE;
    /* A second request on the same open, so reads and writes can overlap. */
    {
        struct MsgPort *reply = serRead->IOSer.io_Message.mn_ReplyPort;
        CopyMem(serWrite, serRead, sizeof(*serRead));
        serRead->IOSer.io_Message.mn_ReplyPort = reply;
    }
    startRead();
    return TRUE;
}

static void closeSerial(void)
{
    if (!serOpen) return;
    if (paula) { paulaClose(); return; }
    stopRead();
    CloseDevice((struct IORequest *)serWrite);
    serOpen = FALSE;
}

static void sendBytes(UBYTE *p, UWORD n)
{
    txSum += n;
    if (paula) { paulaSend(p, n); return; }
    serWrite->IOSer.io_Command = CMD_WRITE;
    serWrite->IOSer.io_Data = p;
    serWrite->IOSer.io_Length = n;
    DoIO((struct IORequest *)serWrite);
}

static void sendFrame(void) { sendBytes(txFrame, txTotal); }

/* ---- timer: only runs while a faster rate or the window needs it ---- */

static void startTick(void)
{
    if (timPending) return;
    timReq->tr_node.io_Command = TR_ADDREQUEST;
    timReq->tr_time.tv_secs = 1;
    timReq->tr_time.tv_micro = 0;
    SendIO((struct IORequest *)timReq);
    timPending = TRUE;
}

static void switchBaud(ULONG baud)
{
    stopRead();
    if (!setBaud(baud)) setBaud(baseBaud);
    rxCount = 0;
    idleTicks = 0;
    idleLimit = TRIAL_TICKS;
    startRead();
    if (curBaud != baseBaud) startTick();
}

/* ---- reset for 1.3; RESET and JMP must share one longword ---- */

extern void resetCode(void);
__asm__(
    "	.text\n"
    "	.balign 4\n"
    "	.globl _resetCode\n"
    "_resetCode:\n"
    "	lea	0x1000000,%a0\n"
    "	sub.l	-0x14(%a0),%a0\n"
    "	move.l	4(%a0),%a0\n"
    "	subq.l	#2,%a0\n"
    "	reset\n"
    "	jmp	(%a0)\n");

static void reboot(void)
{
    if (newer(36)) ColdReboot();
    Disable();
    Supervisor((APTR)resetCode);
}

/* ---- request handlers: fill p, move *end, return a status ---- */

static UBYTE *putEntry(UBYTE *p)
{
    p = put32(p, fib.fib_DirEntryType);
    p = put32(p, fib.fib_Size);
    p = put32(p, fib.fib_Protection);
    p = put32(p, fib.fib_Date.ds_Days);
    p = put32(p, fib.fib_Date.ds_Minute);
    p = put32(p, fib.fib_Date.ds_Tick);
    p = putStr(p, (UBYTE *)fib.fib_FileName, slen((UBYTE *)fib.fib_FileName));
    return putStr(p, (UBYTE *)fib.fib_Comment, slen((UBYTE *)fib.fib_Comment));
}

static ULONG doHello(UBYTE **end)
{
    UBYTE *p = *end;
    *p++ = PROTO_VERSION;
    *p++ = VER_MAJOR;
    *p++ = VER_MINOR;
    *p++ = SysBase->VBlankFrequency;
    p = put16(p, MAX_DATA);
    p = put16(p, SysBase->LibNode.lib_Version);
    p = put16(p, SysBase->LibNode.lib_Revision);
    p = put16(p, SysBase->AttnFlags);
    p = put32(p, (ULONG)SysBase);
    p = put32(p, AvailMem(MEMF_CHIP));
    p = put32(p, AvailMem(MEMF_FAST));
    p = put32(p, baseBaud);
    if (ownKnown) {
        UWORD n = slen(ownPath);
        CopyMem(ownPath, p, n);
        p += n;
    }
    *end = p;
    return 0;
}

static ULONG copySized(UBYTE *dst, const UBYTE *src, UWORD n, UBYTE width, ULONG target)
{
    if (width == 1) {
        while (n--) *dst++ = *src++;
        return 0;
    }
    /* Exact access sizes matter for hardware registers. The frame side is
       always even: payloads start on an even offset of an aligned buffer. */
    if ((target & 1) || (n & (width - 1))) return E_BADREQ;
    if (width == 2) {
        for (n >>= 1; n; n--) { *(volatile UWORD *)dst = *(const volatile UWORD *)src; dst += 2; src += 2; }
        return 0;
    }
    if (width == 4) {
        for (n >>= 2; n; n--) { *(volatile ULONG *)dst = *(const volatile ULONG *)src; dst += 4; src += 4; }
        return 0;
    }
    return E_BADREQ;
}

/*
 * PackBits. Stops when either the input or the reply buffer is used up and
 * reports how much memory it covered, so sparse areas travel in few frames.
 */
static ULONG doReadPacked(const UBYTE *src, UWORD len, UBYTE **end)
{
    UBYTE *start = *end, *p = start + 2, *limit = start + MAX_DATA;
    const UBYTE *s = src, *stop = src + len;

    while (s < stop) {
        UWORD left = stop - s, n = 1;
        if (left > 128) left = 128;
        while (n < left && s[n] == s[0]) n++;
        if (n > 1) {
            if (p + 2 > limit) break;
            *p++ = 257 - n;
            *p++ = *s;
        } else {
            UWORD i;
            while (n < left && !(n + 2 < left && s[n] == s[n + 1] && s[n] == s[n + 2])) n++;
            if (p + n + 1 > limit) break;
            *p++ = n - 1;
            for (i = 0; i < n; i++) *p++ = s[i];
        }
        s += n;
    }
    put16(start, s - src);
    *end = p;
    return 0;
}

/* The reverse of doReadPacked(): the data must fill exactly len bytes. */
static ULONG doWritePacked(UBYTE *dst, UWORD len, const UBYTE *s, UWORD n)
{
    const UBYTE *stop = s + n;

    while (s < stop) {
        UWORD c = *s++, k;
        if (c < 128) {
            k = c + 1;
            if (k > len || k > stop - s) return E_BADREQ;
            len -= k;
            while (k--) *dst++ = *s++;
        } else {
            k = 257 - c;
            if (k > len || s == stop) return E_BADREQ;
            len -= k;
            c = *s++;
            while (k--) *dst++ = c;
        }
    }
    return len ? E_BADREQ : 0;
}

/* ---- floppy disks, sector by sector ---- */

/*
 * The host moves data through floppyBuf with READPACKED and WRITEPACKED. While
 * a floppy is open, the file system of its drive is inhibited (DF0:BUSY).
 */
#define SECTOR 512
#define FLOPPY_IDLE 30        /* seconds without a request until it is closed */

static struct MsgPort *floppyPort;
static struct IOStdReq *floppyReq;
static BOOL floppyOpen, floppyWritable, floppyInhibited;
static UWORD floppyUnit, floppyTrack;  /* floppyTrack: sectors in one track */
static ULONG floppySectors, floppyCount;
static UBYTE *floppyBuf;               /* two tracks; the second is for checking */

/* DoPkt() only exists from 2.0 on. */
static LONG tellHandler(struct MsgPort *handler, LONG type, LONG arg)
{
    static struct StandardPacket sp __attribute__((aligned(4)));
    struct MsgPort *reply = makePort();

    if (!reply) return 0;
    sp.sp_Msg.mn_Node.ln_Name = (char *)&sp.sp_Pkt;
    sp.sp_Msg.mn_Length = sizeof(sp);
    sp.sp_Pkt.dp_Link = &sp.sp_Msg;
    sp.sp_Pkt.dp_Port = reply;
    sp.sp_Pkt.dp_Type = type;
    sp.sp_Pkt.dp_Arg1 = arg;
    PutMsg(handler, &sp.sp_Msg);
    WaitPort(reply);
    GetMsg(reply);
    dropPort(reply);
    return sp.sp_Pkt.dp_Res1;
}

static struct MsgPort *floppyHandler(void)
{
    static UBYTE name[] = "DF0:";
    name[2] = '0' + floppyUnit;
    return (struct MsgPort *)DeviceProc((STRPTR)name);
}

static ULONG floppyDo(UWORD cmd, ULONG first, ULONG count, UBYTE *data)
{
    BYTE err;
    floppyReq->io_Command = cmd;
    floppyReq->io_Flags = 0;
    floppyReq->io_Offset = first * SECTOR;
    floppyReq->io_Length = count * SECTOR;
    floppyReq->io_Data = data;
    err = DoIO((struct IORequest *)floppyReq);
    if (!err) return 0;
    if (err == TDERR_WriteProt) return ERROR_DISK_WRITE_PROTECTED;
    return E_TRACKDISK + (UBYTE)err;
}

/* Is there a disk, and is it still the one that was opened? */
static ULONG floppySame(void)
{
    ULONG st = floppyDo(TD_CHANGESTATE, 0, 0, NULL);
    if (st) return st;
    if (floppyReq->io_Actual) return ERROR_NO_DISK;
    st = floppyDo(TD_CHANGENUM, 0, 0, NULL);
    if (st) return st;
    return floppyReq->io_Actual == floppyCount ? 0 : E_TRACKDISK + TDERR_DiskChanged;
}

static void closeFloppy(void)
{
    struct MsgPort *handler;

    if (floppyOpen) {
        floppyDo(CMD_UPDATE, 0, 0, NULL);
        floppyDo(CMD_CLEAR, 0, 0, NULL);
        floppyDo(TD_MOTOR, 0, 0, NULL);
        CloseDevice((struct IORequest *)floppyReq);
        floppyOpen = FALSE;
    }
    /* Makes the file system look at the disk afresh. */
    if (floppyInhibited && (handler = floppyHandler())) tellHandler(handler, ACTION_INHIBIT, DOSFALSE);
    floppyInhibited = FALSE;
    if (floppyBuf) FreeMem(floppyBuf, 2UL * floppyTrack * SECTOR);
    floppyBuf = NULL;
    if (floppyReq) FreeMem(floppyReq, sizeof(*floppyReq));
    floppyReq = NULL;
    dropPort(floppyPort);
    floppyPort = NULL;
}

static ULONG openFloppy(UBYTE unit, BOOL write)
{
    struct MsgPort *handler;
    ULONG st;

    floppyUnit = unit;
    floppyWritable = write;
    floppyPort = makePort();
    floppyReq = makeReq(floppyPort, sizeof(*floppyReq));
    if (!floppyReq) return E_NOMEM;
    if (OpenDevice((STRPTR)TD_NAME, unit, (struct IORequest *)floppyReq, 0))
        return E_TRACKDISK + TDERR_BadUnitNum;
    floppyOpen = TRUE;

    if ((handler = floppyHandler())) {
        tellHandler(handler, ACTION_FLUSH, 0);
        floppyInhibited = tellHandler(handler, ACTION_INHIBIT, DOSTRUE) != 0;
        if (!floppyInhibited && write) return ERROR_OBJECT_IN_USE;
    }

    if ((st = floppyDo(TD_CHANGENUM, 0, 0, NULL))) return st;
    floppyCount = floppyReq->io_Actual;
    if ((st = floppySame())) return st;
    if (write) {
        if ((st = floppyDo(TD_PROTSTATUS, 0, 0, NULL))) return st;
        if (floppyReq->io_Actual) return ERROR_DISK_WRITE_PROTECTED;
    }

    floppyTrack = 11;
    floppySectors = 0;
    if (floppyReq->io_Device->dd_Library.lib_Version >= 36) {
        /* High density disks have 22 sectors in a track. */
        struct DriveGeometry g;
        g.dg_SectorSize = 0;
        if (!floppyDo(TD_GETGEOMETRY, 0, 1, (UBYTE *)&g) && g.dg_SectorSize == SECTOR &&
            g.dg_TrackSectors >= 11 && g.dg_TrackSectors <= 22 &&
            g.dg_TotalSectors % g.dg_TrackSectors == 0) {
            floppyTrack = g.dg_TrackSectors;
            floppySectors = g.dg_TotalSectors;
        }
    }
    if (!floppySectors) {
        if ((st = floppyDo(TD_GETNUMTRACKS, 0, 0, NULL))) return st;
        floppySectors = floppyReq->io_Actual * floppyTrack;
    }
    floppyBuf = AllocMem(2UL * floppyTrack * SECTOR, MEMF_CHIP | MEMF_PUBLIC);
    demoClearGrid();
    return floppyBuf ? 0 : E_NOMEM;
}

static ULONG readFloppy(ULONG first, UWORD count)
{
    ULONG st = floppySame();
    if (!st) st = floppyDo(CMD_READ, first, count, floppyBuf);
    /* A damaged track is read again sector by sector, and stays damaged. */
    if (st || count == floppyTrack) demoTrack(first, !st);
    return st;
}

/* Writes one whole track, on a disk with any or no format, and reads it back. */
static ULONG writeTrack(ULONG first)
{
    ULONG *a = (ULONG *)floppyBuf, *b = (ULONG *)(floppyBuf + floppyTrack * SECTOR);
    ULONG st = floppySame();
    UWORD i;

    if (!st) st = floppyDo(TD_FORMAT, first, floppyTrack, floppyBuf);
    if (!st) st = floppyDo(CMD_UPDATE, 0, 0, NULL);
    if (!st) st = floppyDo(CMD_CLEAR, 0, 0, NULL);
    if (!st) st = floppyDo(CMD_READ, first, floppyTrack, (UBYTE *)b);
    if (!st) st = floppySame();
    if (st) return st;
    for (i = floppyTrack * (SECTOR / 4); i; i--) if (*a++ != *b++) return E_VERIFY;
    return 0;
}

static ULONG writeFloppy(ULONG first)
{
    ULONG st = writeTrack(first);
    demoTrack(first, !st);
    return st;
}

static ULONG doVolumes(UBYTE **end)
{
    UBYTE *p = *end, *limit = p + MAX_DATA - 40;
    struct DosList *dl;
    BOOL locked = newer(36);

    if (locked) LockDosList(LDF_DEVICES | LDF_VOLUMES | LDF_ASSIGNS | LDF_READ);
    Forbid();
    {
        struct DosInfo *di = BADDR(((struct RootNode *)DOSBase->dl_Root)->rn_Info);
        dl = BADDR(di->di_DevInfo);
    }
    for (; dl && p < limit; dl = BADDR(dl->dol_Next)) {
        UBYTE *name = BADDR(dl->dol_Name);
        UWORD n = name[0] > 31 ? 31 : name[0];
        *p++ = dl->dol_Type;
        *p++ = dl->dol_Task != NULL;
        p = putStr(p, name + 1, n);
    }
    Permit();
    if (locked) UnLockDosList(LDF_DEVICES | LDF_VOLUMES | LDF_ASSIGNS | LDF_READ);
    *end = p;
    return 0;
}

/* The host sends pointer positions as pixels of the front screen. */
static void placePointer(struct InputEvent *ev)
{
    static struct IEPointerPixel pix;
    struct Screen *scr = IntuitionBase ? IntuitionBase->FirstScreen : NULL;

    if (!scr) return;
    if (newer(36)) {
        pix.iepp_Screen = scr;
        pix.iepp_Position.X = ev->ie_X;
        pix.iepp_Position.Y = ev->ie_Y;
        ev->ie_Class = IECLASS_NEWPOINTERPOS;
        ev->ie_SubClass = IESUBCLASS_PIXEL;
        ev->ie_X = ev->ie_Y = 0;
        ev->ie_EventAddress = (APTR)&pix;
    } else {
        /* 1.3 counts in high resolution, interlaced units of the display. */
        ev->ie_X += scr->LeftEdge;
        ev->ie_Y += scr->TopEdge;
        if (!(scr->ViewPort.Modes & HIRES)) ev->ie_X *= 2;
        if (!(scr->ViewPort.Modes & LACE)) ev->ie_Y *= 2;
    }
}

static ULONG doInput(const UBYTE *a, UWORD n)
{
    static struct InputEvent ev;

    if (!inpOpen) return E_UNSUPPORTED;
    if (n % 10) return E_BADREQ;
    for (; n; n -= 10, a += 10) {
        ev.ie_NextEvent = NULL;
        ev.ie_Class = a[0];
        ev.ie_SubClass = a[1];
        ev.ie_Code = get16(a + 2);
        ev.ie_Qualifier = get16(a + 4);
        ev.ie_X = get16(a + 6);
        ev.ie_Y = get16(a + 8);
        /* Intuition tells a double click by these. */
        if (IntuitionBase) CurrentTime(&ev.ie_TimeStamp.tv_secs, &ev.ie_TimeStamp.tv_micro);
        if (ev.ie_Class == IECLASS_POINTERPOS) placePointer(&ev);
        inpReq->io_Command = IND_WRITEEVENT;
        inpReq->io_Flags = 0;
        inpReq->io_Length = sizeof(ev);
        inpReq->io_Data = &ev;
        if (DoIO((struct IORequest *)inpReq)) return E_UNSUPPORTED;
    }
    return 0;
}

static ULONG doExec(const UBYTE *a, UWORD n)
{
    /* stack.l, directory NUL, command NUL */
    UWORD i;
    if (n < 6) return E_BADREQ;
    if (jobState == 1) return E_BUSY;
    jobStack = get32(a);
    if (jobStack < 4096) jobStack = 4096;
    a += 4;
    for (i = 0; (jobDir[i] = *a++); i++) ;
    for (i = 0; (jobCmd[i] = *a++); i++) ;
    jobState = 1;
    if (!CreateProc((STRPTR)"amircd.job", 0, MKBADDR(&jobSeg.next), 8192)) {
        jobState = 0;
        return E_NOMEM;
    }
    return 0;
}

/*
 * Finds the CLI that writes to our output file. The array in the root node
 * holds the message port of each CLI process, in every AmigaDOS version.
 */
static struct Process *findCommand(void)
{
    ULONG *cli = BADDR(((struct RootNode *)DOSBase->dl_Root)->rn_TaskArray);
    ULONG i;

    for (i = 1; jobOut && i <= cli[0]; i++) {
        struct Process *pr;
        struct CommandLineInterface *c;

        if (!cli[i]) continue;
        pr = (struct Process *)(cli[i] - sizeof(struct Task));
        c = BADDR(pr->pr_CLI);
        if (pr->pr_COS == jobOut ||
            (c && (c->cli_StandardOutput == jobOut || c->cli_CurrentOutput == jobOut))) return pr;
    }
    return NULL;
}

#include "view.c"

static ULONG ioErr(void) { LONG e = IoErr(); return e ? e : E_BADREQ; }

static void closeFile(void) { if (fileHandle) Close(fileHandle); fileHandle = 0; }
static void closeDir(void) { if (dirLock) UnLock(dirLock); dirLock = 0; }

#define PORTNAME "amircd"
#include "disk.c"

static ULONG handle(UBYTE op, UBYTE *a, UWORD n, UBYTE **end)
{
    UBYTE *p = *end;
    BPTR lock;
    LONG got;

    /* The frame buffer has room for this; every string argument is last. */
    a[n] = 0;

    switch (op) {
    case OP_HELLO:
        /* An earlier host may have gone away in the middle of something. */
        closeFile();
        closeDir();
        closeView();
        diskOffline();
        closeFloppy();
        fastBaud = 0;
        return doHello(end);
    case OP_PING:
        if (n > MAX_DATA) return E_BADREQ;
        CopyMem(a, p, n);
        *end = p + n;
        return 0;
    case OP_SETBAUD:
        if (n != 4) return E_BADREQ;
        wantBaud = get32(a);
        if (wantBaud < 300 || wantBaud > 1000000) return E_BADREQ;
        after = AFTER_BAUD;
        return 0;
    case OP_QUIT:
        if (jobState == 1) return E_BUSY;
        if (!endDisk()) return ERROR_OBJECT_IN_USE;
        after = AFTER_QUIT;
        return 0;
    case OP_REBOOT:
        if (n != 4 || get32(a) != 0xFFFFFFFF) return E_BADREQ;
        after = AFTER_REBOOT;
        return 0;
    case OP_DEBUG:
        after = AFTER_DEBUG;
        return 0;

    case OP_READMEM: {
        UWORD len;
        ULONG st;
        if (n != 7 || (len = get16(a + 4)) > MAX_DATA) return E_BADREQ;
        st = copySized(p, (UBYTE *)get32(a), len, a[6], get32(a));
        if (!st) *end = p + len;
        return st;
    }
    case OP_WRITEMEM: {
        ULONG st;
        /* addr.l, width.b, pad.b, data */
        if (n < 6) return E_BADREQ;
        st = copySized((UBYTE *)get32(a), a + 6, n - 6, a[4], get32(a));
        if (newer(37)) CacheClearU();
        return st;
    }
    case OP_ALLOC: {
        APTR m;
        if (n != 8) return E_BADREQ;
        m = AllocMem(get32(a), get32(a + 4));
        if (!m) return E_NOMEM;
        *end = put32(p, (ULONG)m);
        return 0;
    }
    case OP_FREE:
        if (n != 8) return E_BADREQ;
        FreeMem((APTR)get32(a), get32(a + 4));
        return 0;
    case OP_CALL: {
        register ULONG d0 __asm("d0");
        register APTR a0 __asm("a0");
        if (n != 4) return E_BADREQ;
        a0 = (APTR)get32(a);
        __asm volatile("movem.l %%d2-%%d7/%%a2-%%a6,-(%%sp)\n\tjsr (%%a0)\n\t"
                       "movem.l (%%sp)+,%%d2-%%d7/%%a2-%%a6"
                       : "=r"(d0), "+r"(a0) : : "d1", "a1", "cc", "memory");
        *end = put32(p, d0);
        return 0;
    }

    case OP_READPACKED:
        if (n != 6) return E_BADREQ;
        return doReadPacked((UBYTE *)get32(a), get16(a + 4), end);

    case OP_WRITEPACKED:
        if (n < 6) return E_BADREQ;
        return doWritePacked((UBYTE *)get32(a), get16(a + 4), a + 6, n - 6);

    case OP_FLOPPYOPEN: {
        ULONG st;
        /* drive.b, mode.b (0 read, 1 write) */
        if (n != 2 || a[0] > 3) return E_BADREQ;
        closeFloppy();
        st = openFloppy(a[0], a[1]);
        if (st) { closeFloppy(); return st; }
        startTick();          /* to notice when the host goes away */
        p = put32(p, floppySectors);
        p = put16(p, floppyTrack);
        *end = put32(p, (ULONG)floppyBuf);
        return 0;
    }
    case OP_FLOPPYREAD: {
        ULONG first;
        UWORD count;
        /* first sector.l, count.w */
        if (n != 6) return E_BADREQ;
        if (!floppyOpen) return E_NOTOPEN;
        first = get32(a);
        count = get16(a + 4);
        if (!count || count > floppyTrack || first >= floppySectors || count > floppySectors - first) return E_BADREQ;
        return readFloppy(first, count);
    }
    case OP_FLOPPYWRITE: {
        ULONG first;
        /* first sector.l, of a track */
        if (n != 4) return E_BADREQ;
        if (!floppyOpen || !floppyWritable) return E_NOTOPEN;
        first = get32(a);
        if (first >= floppySectors || first % floppyTrack) return E_BADREQ;
        return writeFloppy(first);
    }
    case OP_FLOPPYCLOSE:
        closeFloppy();
        return 0;

    case OP_OPEN:
        /* mode.b (0 read, 1 create), path */
        if (n < 2) return E_BADREQ;
        closeFile();
        fileHandle = Open((STRPTR)a + 1, a[0] ? MODE_NEWFILE : MODE_OLDFILE);
        return fileHandle ? 0 : ioErr();
    case OP_READ:
        if (n != 6 || get16(a + 4) > MAX_DATA) return E_BADREQ;
        if (!fileHandle) return E_NOTOPEN;
        /* Seek only when the position is not the one we are already at. */
        if (Seek(fileHandle, 0, OFFSET_CURRENT) != (LONG)get32(a) &&
            Seek(fileHandle, get32(a), OFFSET_BEGINNING) < 0) return ioErr();
        got = Read(fileHandle, p, get16(a + 4));
        if (got < 0) return ioErr();
        *end = p + got;
        return 0;
    case OP_WRITE:
        if (n < 4) return E_BADREQ;
        if (!fileHandle) return E_NOTOPEN;
        if (Seek(fileHandle, 0, OFFSET_CURRENT) != (LONG)get32(a) &&
            Seek(fileHandle, get32(a), OFFSET_BEGINNING) < 0) return ioErr();
        got = Write(fileHandle, a + 4, n - 4);
        return got == n - 4 ? 0 : ioErr();
    case OP_CLOSE:
        closeFile();
        return 0;
    case OP_STAT:
        lock = Lock((STRPTR)a, ACCESS_READ);
        if (!lock) return ioErr();
        got = Examine(lock, &fib);
        {
            ULONG st = got ? 0 : ioErr();
            UnLock(lock);
            if (!st) *end = putEntry(p);
            return st;
        }
    case OP_DIROPEN:
        closeDir();
        dirLock = Lock((STRPTR)a, ACCESS_READ);
        if (!dirLock) return ioErr();
        if (!Examine(dirLock, &fib)) { ULONG st = ioErr(); closeDir(); return st; }
        if (fib.fib_DirEntryType <= 0) { closeDir(); return ERROR_OBJECT_WRONG_TYPE; }
        dirDone = !ExNext(dirLock, &fib);
        return 0;
    case OP_DIRNEXT:
        /* An empty reply ends the listing. fib holds one entry of lookahead. */
        if (!dirLock) return E_NOTOPEN;
        while (!dirDone && p < *end + MAX_DATA - 216) {
            p = putEntry(p);
            dirDone = !ExNext(dirLock, &fib);
        }
        if (p == *end) closeDir();
        *end = p;
        return 0;
    case OP_DELETE:
        return DeleteFile((STRPTR)a) ? 0 : ioErr();
    case OP_RENAME: {
        UWORD i = slen(a);
        if (i + 1 >= n) return E_BADREQ;
        return Rename((STRPTR)a, (STRPTR)a + i + 1) ? 0 : ioErr();
    }
    case OP_MKDIR:
        lock = CreateDir((STRPTR)a);
        if (!lock) return ioErr();
        UnLock(lock);
        return 0;
    case OP_PROTECT:
        if (n < 5) return E_BADREQ;
        return SetProtection((STRPTR)a + 4, get32(a)) ? 0 : ioErr();
    case OP_VOLUMES:
        return doVolumes(end);
    case OP_DISKINFO:
        lock = Lock((STRPTR)a, ACCESS_READ);
        if (!lock) return ioErr();
        got = Info(lock, &infoData);
        {
            ULONG st = got ? 0 : ioErr();
            UnLock(lock);
            if (st) return st;
        }
        p = put32(p, infoData.id_NumBlocks);
        p = put32(p, infoData.id_NumBlocksUsed);
        p = put32(p, infoData.id_BytesPerBlock);
        *end = put32(p, infoData.id_DiskState);
        return 0;

    case OP_EXEC:
        return doExec(a, n);
    case OP_POLL:
        *p++ = jobState;
        *end = put32(p, jobResult);
        return 0;
    case OP_BREAK: {
        struct Task *t;
        if (jobState != 1) return 0;
        Forbid();
        t = (struct Task *)findCommand();
        if (t) Signal(t, SIGBREAKF_CTRL_C);
        Permit();
        return t ? 0 : E_BUSY;
    }
    case OP_INPUT:
        return doInput(a, n);
    case OP_VIEW:
        return doView(a, n, end);

    case OP_DISKMOUNT:
        return doMount(a, n);
    case OP_DISKUNMOUNT:
        diskOffline();
        return 0;
    case OP_DISKNEXT:
        return doDiskNext(a, n, end);
    }
    return E_UNSUPPORTED;
}

/* ---- framing ---- */

/* Returns FALSE when the program should end. */
static BOOL frameReady(UWORD len)
{
    UBYTE op = rxFrame[2], seq = rxFrame[3];
    UBYTE *end = txFrame + HEADER + 4;
    ULONG status;
    UWORD plen;

    idleTicks = diskQuiet = 0;
    idleLimit = IDLE_TICKS;
    if (curBaud != baseBaud) fastBaud = curBaud;
    requests++;
    lastRequest = now();
    if (op >= OP_READMEM) demoBusy = 25;

    /* The host repeats a request when our reply was lost: never run it twice. */
    if (txTotal && op != OP_HELLO && txFrame[3] == seq && txFrame[2] == (op | 0x80)) {
        sendFrame();
        return TRUE;
    }

    /* The host sends nothing until it has our reply. */
    if (stale) refresh();

    after = AFTER_NONE;
    status = handle(op, rxFrame + HEADER, len, &end);
    if (status) end = txFrame + HEADER + 4;
    plen = end - (txFrame + HEADER);
    txFrame[0] = SYNC0;
    txFrame[1] = SYNC1;
    txFrame[2] = op | 0x80;
    txFrame[3] = seq;
    put16(txFrame + 4, plen);
    put32(txFrame + HEADER, status);
    put16(end, crc16(txFrame + 2, plen + 4));
    txTotal = HEADER + plen + 2;
    sendFrame();
    if (status) return TRUE;

    switch (after) {
    case AFTER_BAUD:
        Delay(2);             /* let the last byte leave the shift register */
        switchBaud(wantBaud);
        break;
    case AFTER_QUIT:
        Delay(2);
        return FALSE;
    case AFTER_REBOOT:
        Delay(10);
        reboot();
        break;
    case AFTER_DEBUG:
        Delay(2);
        closeSerial();
        {
            BOOL again = demo != NULL;
            closeDemo();
            Debug(0);
            if (again) openDemo();
        }
        txTotal = 0;
        rxCount = 0;
        return openSerial();
    }
    return TRUE;
}

static void dropBytes(UWORD n)
{
    UWORD i;
    rxCount -= n;
    for (i = 0; i < rxCount; i++) rxFrame[i] = rxFrame[i + n];
}

/* Consumes everything usable in rxFrame. */
static BOOL parse(void)
{
    while (rxCount) {
        UWORD len, total;
        if (rxFrame[0] != SYNC0) {
            UWORD i = 1;
            while (i < rxCount && rxFrame[i] != SYNC0) i++;
            dropBytes(i);
            continue;
        }
        if (rxCount < 2) return TRUE;
        if (rxFrame[1] != SYNC1) { dropBytes(1); continue; }
        if (rxCount < HEADER) return TRUE;
        len = get16(rxFrame + 4);
        if (len > MAX_PAYLOAD) { dropBytes(1); continue; }
        total = HEADER + len + 2;
        if (rxCount < total) return TRUE;
        if (crc16(rxFrame + 2, len + 4) != get16(rxFrame + HEADER + len)) { damaged++; dropBytes(1); continue; }
        /* The protocol has one request in flight, so nothing follows a frame. */
        rxCount = 0;
        if (!frameReady(len)) return FALSE;
    }
    return TRUE;
}

/* Bytes of one frame come back to back; after a pause a new one begins. */
static void dropStale(void)
{
    static ULONG last;
    struct DateStamp d;
    ULONG t;

    DateStamp(&d);
    t = d.ds_Minute * (60 * TICKS_PER_SECOND) + d.ds_Tick;
    if (rxCount && t - last > TICKS_PER_SECOND / 4) rxCount = 0;
    last = t;
}

static BOOL accept(const UBYTE *p, UWORD n)
{
    rxTotal += n;
    while (n--) {
        if (rxCount == sizeof(rxFrame)) dropBytes(1);
        rxFrame[rxCount++] = *p++;
    }
    return parse();
}

static BOOL serialInput(void)
{
    LONG err = WaitIO((struct IORequest *)serRead);
    readPending = FALSE;
    if (!err) {
        ULONG waiting;
        dropStale();
        rxChunk[0] = rxByte;
        serRead->IOSer.io_Command = SDCMD_QUERY;
        waiting = DoIO((struct IORequest *)serRead) ? 0 : serRead->IOSer.io_Actual;
        if (waiting > RX_CHUNK - 1) waiting = RX_CHUNK - 1;
        if (waiting) {
            serRead->IOSer.io_Command = CMD_READ;
            serRead->IOSer.io_Data = rxChunk + 1;
            serRead->IOSer.io_Length = waiting;
            if (DoIO((struct IORequest *)serRead)) waiting = 0;
            else waiting = serRead->IOSer.io_Actual;
        }
        if (!accept(rxChunk, waiting + 1)) return FALSE;
    } else {
        /* Overrun or line error: forget the partial frame, the host retries. */
        rxCount = 0;
        damaged++;
        serRead->IOSer.io_Command = CMD_CLEAR;
        DoIO((struct IORequest *)serRead);
    }
    if (serOpen && !readPending) startRead();
    return TRUE;
}

static BOOL paulaInput(void)
{
    if (ringOut != ringIn) dropStale();
    while (paula && ringOut != ringIn) {
        UBYTE b = ring[ringOut];
        ringOut = (ringOut + 1) & (RING - 1);
        if (!accept(&b, 1)) return FALSE;
    }
    return TRUE;
}

/* ---- the one running copy ---- */

enum { ASK_SHOW, ASK_QUIT, ASK_DEMO };

struct Ask {
    struct Message msg;
    UWORD what;
    BOOL done;
};

static struct MsgPort *askPort;    /* public once we are the running copy */
static struct Ask *quitAsk;        /* answered when we have ended */

/* Returns 0 when no copy is running, 1 when it obeyed, 2 when it refused. */
static UWORD ask(UWORD what)
{
    struct MsgPort *there, *reply = makePort();
    struct Ask *a = reply ? makeReq(reply, sizeof(*a)) : NULL;
    UWORD result = 0;

    if (a) {
        a->what = what;
        Forbid();
        there = FindPort((STRPTR)PORTNAME);
        if (there) PutMsg(there, &a->msg);
        Permit();
        if (there) {
            WaitPort(reply);
            GetMsg(reply);
            result = a->done ? 1 : 2;
        }
        FreeMem(a, sizeof(*a));
    }
    dropPort(reply);
    return result;
}

static BOOL goPublic(void)
{
    BOOL first;
    Forbid();
    first = !FindPort((STRPTR)PORTNAME);
    if (first) {
        askPort->mp_Node.ln_Name = (char *)PORTNAME;
        AddPort(askPort);
    }
    Permit();
    return first;
}

/* Returns why amircd cannot end now, or NULL. The disk is gone after this. */
static const char *cannotEnd(void)
{
    if (jobState == 1) return "Cannot quit while a command is running.";
    if (!endDisk()) return "Cannot quit: a program still uses the disk.";
    return NULL;
}

/* ---- status window; everything here exists in 1.3 ---- */

#define COLS 44
#define ROWS 8
#define GAP 4
#define BUTTON "Quit amircd"
#define BUTTON_LEN 11

static const char *refused;        /* why it did not quit */
static WORD buttonBox[10], buttonShade[6];
static struct Border shadeBorder = { 0, 0, 2, 0, JAM1, 3, buttonShade, NULL };
static struct Border boxBorder = { 0, 0, 1, 0, JAM1, 5, buttonBox, &shadeBorder };
static struct IntuiText buttonText = { 1, 0, JAM1, 8, 3, NULL, (UBYTE *)BUTTON, NULL };
static struct Gadget quitGadget;

static UBYTE line[COLS];
static UWORD lineLen;
static UBYTE shown[ROWS][COLS];    /* what the window holds */

static void add(const char *t) { while (*t && lineLen < COLS) line[lineLen++] = *t++; }

static void addNum(ULONG v)
{
    char d[11];
    UWORD i = 10;
    d[10] = 0;
    do { d[--i] = '0' + v % 10; v /= 10; } while (v);
    add(d + i);
}

static void addTime(ULONG sec)
{
    if (sec >= 3600) { addNum(sec / 3600); add(" h "); }
    if (sec >= 60) { addNum(sec / 60 % 60); add(" min"); }
    else { addNum(sec); add(" s"); }
}

static void show(UWORD row)
{
    struct RastPort *rp = win->RPort;
    UWORD i;

    while (lineLen < COLS) line[lineLen++] = ' ';
    lineLen = 0;
    for (i = 0; i < COLS && line[i] == shown[row][i]; i++) ;
    if (i == COLS) return;
    CopyMem(line, shown[row], COLS);
    SetAPen(rp, 1);
    SetBPen(rp, 0);
    SetDrMd(rp, JAM2);
    Move(rp, win->BorderLeft + 2 * GAP,
         win->BorderTop + GAP + row * (rp->TxHeight + 1) + rp->TxBaseline);
    Text(rp, (STRPTR)line, COLS);
}

static void refresh(void)
{
    ULONG t = now(), quiet = t - lastRequest;
    struct SignalSemaphore *drawing;

    stale = FALSE;
    demoStatus();
    if (!win) return;
    /* Intuition stops all drawing while a window is dragged or a menu is open.
       Waiting for that to end would be fatal when the host holds the button:
       its release has to come through us. */
    drawing = &win->RPort->Layer->Lock;
    if (!AttemptSemaphore(drawing)) { stale = TRUE; return; }
    if (refused && jobState != 1 && !volumes) refused = NULL;
    add("Status:       ");
    if (jobState == 1) add("running a command");
    else if (floppyOpen) { add(floppyWritable ? "writing the floppy in DF" : "reading the floppy in DF"); addNum(floppyUnit); add(":"); }
    else if (requests && quiet < 15) add("connected");
    else add("waiting for a computer");
    show(0);
    add("Last contact: ");
    if (!requests) add("none yet");
    else { addTime(quiet); add(" ago"); }
    show(1);
    add("Port:         ");
    if (paula) add("built-in, own driver");
    else { add((char *)devName); add(", unit "); addNum(devUnit); }
    show(2);
    add("Speed:        "); addNum(curBaud); add(" baud");
    if (!requests) add(" until connected");
    else if (curBaud == baseBaud && fastBaud) { add(" (last used "); addNum(fastBaud); add(")"); }
    show(3);
    add("Received:     "); addNum(rxTotal); add(" bytes, "); addNum(damaged); add(" errors");
    show(4);
    add("Sent:         "); addNum(txSum); add(" bytes");
    show(5);
    add("Running for:  "); addTime(t - startTime);
    show(6);
    add(refused ? refused : "amircd keeps running if you close this.");
    show(7);
    ReleaseSemaphore(drawing);
}

static void closeWindow(void)
{
    if (!win) return;
    CloseWindow(win);
    win = NULL;
}

static BOOL openWindow(void)
{
    static struct NewWindow nw;
    static struct Screen scr;
    struct TextFont *font;
    UWORD fw, fh, bw, bh, row;

    if (win) {
        WBenchToFront();
        WindowToFront(win);
        ActivateWindow(win);
        return TRUE;
    }
    if (!IntuitionBase || !GfxBase) return FALSE;
    OpenWorkBench();
    if (!GetScreenData(&scr, sizeof(scr), WBENCHSCREEN, NULL)) return FALSE;
    font = GfxBase->DefaultFont;
    fw = font->tf_XSize;
    fh = font->tf_YSize;
    bw = BUTTON_LEN * fw + 16;
    bh = fh + 6;
    nw.Width = scr.WBorLeft + scr.WBorRight + COLS * fw + 4 * GAP;
    nw.Height = scr.WBorTop + scr.Font->ta_YSize + 1 + scr.WBorBottom
              + ROWS * (fh + 1) + bh + 3 * GAP;
    if (nw.Width > scr.Width || nw.Height > scr.Height) return FALSE;
    nw.LeftEdge = (scr.Width - nw.Width) / 2;
    nw.TopEdge = (scr.Height - nw.Height) / 2;
    nw.DetailPen = nw.BlockPen = -1;
    nw.IDCMPFlags = CLOSEWINDOW | GADGETUP;
    nw.Flags = WINDOWCLOSE | WINDOWDRAG | WINDOWDEPTH | SMART_REFRESH | NOCAREREFRESH | ACTIVATE;
    nw.Title = (UBYTE *)"amircd 0.7";
    nw.Type = WBENCHSCREEN;
    win = OpenWindow(&nw);
    if (!win) return FALSE;
    WBenchToFront();
    SetFont(win->RPort, font);

    buttonBox[2] = buttonBox[4] = buttonShade[4] = bw - 1;
    buttonBox[5] = buttonBox[7] = bh - 1;
    /* Light upper and left edges over the dark outline. */
    buttonShade[1] = bh - 2;
    quitGadget.LeftEdge = win->BorderLeft + 2 * GAP;
    quitGadget.TopEdge = win->BorderTop + 2 * GAP + ROWS * (fh + 1);
    quitGadget.Width = bw;
    quitGadget.Height = bh;
    quitGadget.Flags = GADGHCOMP;
    quitGadget.Activation = RELVERIFY;
    quitGadget.GadgetType = BOOLGADGET;
    quitGadget.GadgetRender = &boxBorder;
    quitGadget.GadgetText = &buttonText;
    AddGList(win, &quitGadget, -1, 1, NULL);
    RefreshGList(&quitGadget, win, NULL, 1);
    refused = NULL;
    for (row = 0; row < ROWS; row++) shown[row][0] = 0;
    refresh();
    startTick();
    return TRUE;
}

#include "demo.c"

/* Returns FALSE when the program should end. */
static BOOL windowInput(void)
{
    struct IntuiMessage *m;
    BOOL quit = FALSE, close = FALSE;

    while (win && (m = (struct IntuiMessage *)GetMsg(win->UserPort))) {
        if (m->Class == GADGETUP) quit = TRUE;
        if (m->Class == CLOSEWINDOW) close = TRUE;
        ReplyMsg((struct Message *)m);
    }
    if (quit) {
        refused = cannotEnd();
        if (!refused) return FALSE;
        refresh();
    }
    if (close) closeWindow();
    return TRUE;
}

/* Returns FALSE when the program should end. */
static BOOL askInput(void)
{
    struct Ask *a;

    while ((a = (struct Ask *)GetMsg(askPort))) {
        if (a->what == ASK_QUIT && !cannotEnd()) {
            a->done = TRUE;
            quitAsk = a;
            return FALSE;
        }
        a->done = (a->what == ASK_SHOW && openWindow()) || (a->what == ASK_DEMO && openDemo());
        ReplyMsg(&a->msg);
    }
    return TRUE;
}

/* The next copy may start as soon as this returns. */
static void goPrivate(void)
{
    struct Message *m;
    if (!askPort || !askPort->mp_Node.ln_Name) return;
    Forbid();
    RemPort(askPort);
    while ((m = GetMsg(askPort))) ReplyMsg(m);
    Permit();
    if (quitAsk) ReplyMsg(&quitAsk->msg);
}

/* ---- setup ---- */

static void say(const char *s)
{
    BPTR out = self->pr_CLI ? Output() : 0;
    if (out) {
        Write(out, (APTR)s, slen((const UBYTE *)s));
        Write(out, (APTR)"\n", 1);
    }
}

/* Started from its icon, there is no output, so problems need a requester. */
static void complain(const char *s)
{
    static struct IntuiText body = { 1, 0, JAM1, 12, 8, NULL, NULL, NULL };
    static struct IntuiText ok = { 1, 0, JAM1, 6, 3, NULL, (UBYTE *)"OK", NULL };

    say(s);
    if (self->pr_CLI || !IntuitionBase) return;
    body.IText = (UBYTE *)s;
    AutoRequest(NULL, &body, NULL, &ok, 0, 0, IntuiTextLength(&body) + 60, 60);
}

static BOOL same(const UBYTE *a, const char *b)
{
    while (*a && (*a | 32) == *b) { a++; b++; }
    return !*a && !*b;
}

static UBYTE command;              /* what to do instead of running */
static BOOL haveBaud, noIcon, wantDemo;

static void parseArgs(UBYTE *a, LONG n)
{
    UBYTE *stop = a + n;

    while (a < stop) {
        UBYTE word[64];
        UWORD i = 0;
        ULONG num = 0;
        BOOL digits = TRUE;

        while (a < stop && *a <= ' ') a++;
        while (a < stop && *a > ' ') { if (i < 63) word[i++] = *a; a++; }
        if (!i) break;
        word[i] = 0;
        for (i = 0; word[i]; i++) {
            if (word[i] < '0' || word[i] > '9') digits = FALSE;
            else num = num * 10 + word[i] - '0';
        }
        if (digits && !haveBaud) { baseBaud = num; haveBaud = TRUE; }
        else if (digits) devUnit = num;
        else if (same(word, "quit")) command = 'q';
        else if (same(word, "status")) command = 's';
        else if (same(word, "replace")) replace = TRUE;
        else if (same(word, "demo")) wantDemo = TRUE;
        else if (same(word, "noicon")) noIcon = TRUE;
        else if (word[0] == '?') command = '?';
        else if ((word[0] | 32) == 'r' && (word[1] | 32) == 't' && (word[2] | 32) == 's') rtscts = TRUE;
        else if ((word[0] | 32) == 'p' && (word[1] | 32) == 'a' && (word[2] | 32) == 'u') wantPaula = TRUE;
        else { CopyMem(word, devName, sizeof(word)); defaultDevice = FALSE; }
    }
    if (baseBaud < 300) baseBaud = 9600;
}

/* The icon's tool types hold the same words. Returns whether to open the window. */
static BOOL readIcon(struct WBArg *arg)
{
    static const char *const keys[] = { "BAUD", "DEVICE", "UNIT" };
    struct DiskObject *icon;
    BOOL window = TRUE;
    BPTR old;
    UWORD i;

    IconBase = OpenLibrary((STRPTR)"icon.library", 33);
    if (!IconBase) return TRUE;
    old = CurrentDir(arg->wa_Lock);
    icon = GetDiskObject((STRPTR)arg->wa_Name);
    CurrentDir(old);
    if (icon) {
        STRPTR *types = (STRPTR *)icon->do_ToolTypes;
        UBYTE *v;
        for (i = 0; i < 3; i++) {
            v = FindToolType((APTR)types, (STRPTR)keys[i]);
            if (v) parseArgs(v, slen(v));
        }
        if (FindToolType((APTR)types, (STRPTR)"RTSCTS")) rtscts = TRUE;
        v = FindToolType((APTR)types, (STRPTR)"WINDOW");
        if (v && MatchToolValue(v, (STRPTR)"NO")) window = FALSE;
        FreeDiskObject(icon);
    }
    CloseLibrary(IconBase);
    return window;
}

/*
 * Finds this program's full name, for the icon and for a host that wants to
 * replace the file. AmigaDOS 1.3 cannot name a lock, so walk up to the root.
 */
static void findSelf(struct WBStartup *wb)
{
    static UBYTE name[80];
    struct CommandLineInterface *cli = BADDR(self->pr_CLI);
    BPTR dir = 0, at, up;
    UBYTE *p = ownPath + sizeof(ownPath);
    UWORD i, n, first = 0;

    if (wb) {
        if (!wb->sm_NumArgs) return;
        dir = wb->sm_ArgList[0].wa_Lock;
        for (i = 0; i < 70 && wb->sm_ArgList[0].wa_Name[i]; i++) name[2 + i] = wb->sm_ArgList[0].wa_Name[i];
    } else {
        const UBYTE *b = BADDR(cli->cli_CommandName);
        if (!b || !b[0] || b[0] > 70) return;
        for (i = 0; i < b[0]; i++) name[2 + i] = b[1 + i];
        if (newer(36)) dir = GetProgramDir();
        /* Only the part after the last ":" or "/" counts in that directory. */
        if (dir)
            for (n = 0; n < i; n++)
                if (name[2 + n] == ':' || name[2 + n] == '/') first = n + 1;
    }
    if (dir) {
        up = CurrentDir(dir);
        at = Lock((STRPTR)name + 2 + first, ACCESS_READ);
        CurrentDir(up);
    } else {
        at = Lock((STRPTR)name + 2, ACCESS_READ);
        if (!at) {
            name[0] = 'C';
            name[1] = ':';
            at = Lock((STRPTR)name, ACCESS_READ);
        }
    }
    *--p = 0;
    first = TRUE;
    while (at) {
        up = ParentDir(at);
        n = Examine(at, &fib) ? slen((UBYTE *)fib.fib_FileName) : 0;
        UnLock(at);
        at = up;
        if (!n || p - ownPath < n + 1) {
            if (at) UnLock(at);
            return;
        }
        if (!first) *--p = up ? '/' : ':';
        first = FALSE;
        p -= n;
        CopyMem(fib.fib_FileName, p, n);
    }
    if (first) return;
    for (i = 0; (ownPath[i] = p[i]); i++) ;
    ownKnown = TRUE;
}

/* Failing is fine: the disk may be write-protected. */
static void writeIcon(void)
{
    static UBYTE name[sizeof(ownPath) + 5];
    UWORD n = slen(ownPath);
    BPTR f;

    if (!ownKnown) return;
    CopyMem(ownPath, name, n);
    CopyMem((APTR)".info", name + n, 6);
    f = Lock((STRPTR)name, ACCESS_READ);
    if (f) UnLock(f);
    else if (IoErr() == ERROR_OBJECT_NOT_FOUND && (f = Open((STRPTR)name, MODE_NEWFILE))) {
        BOOL ok = Write(f, (APTR)iconFile, sizeof(iconFile)) == sizeof(iconFile);
        Close(f);
        if (!ok) DeleteFile((STRPTR)name);
    }
}

/* Handles a copy that is already running. Returns TRUE when all is done. */
static BOOL askRunning(LONG *rc)
{
    UWORD i, r;

    *rc = RETURN_OK;
    if (command == '?') {
        say("Usage: amircd [baud] [device] [unit] [RTSCTS] [REPLACE] [NOICON]\n"
            "       amircd STATUS    open the status window of the running amircd\n"
            "       amircd DEMO      the same on a screen with effects and music\n"
            "       amircd QUIT      end the running amircd");
        return TRUE;
    }
    if (command == 'q') {
        r = ask(ASK_QUIT);
        if (r != 1) *rc = RETURN_WARN;
        say(r == 0 ? "amircd is not running." : r == 1 ? "amircd has ended."
                   : "amircd cannot end while a command runs or a program uses its disk.");
        return TRUE;
    }
    if (replace && !command) {
        /* The host ends the other copy itself; give it time for that. */
        for (i = 0; i < 20 && !goPublic(); i++) Delay(25);
        if (askPort->mp_Node.ln_Name) return FALSE;
        r = ask(ASK_QUIT);
        if (r != 2 && goPublic()) return FALSE;
        *rc = RETURN_FAIL;
        complain("amircd: the running copy does not end.");
        return TRUE;
    }
    if (!command && goPublic()) return FALSE;
    r = ask(wantDemo ? ASK_DEMO : ASK_SHOW);
    if (r == 0) say("amircd is not running.");
    else if (r == 1) say("amircd is already running. Its status window is open.");
    else complain("amircd is already running, but its window does not open.");
    if (r != 1) *rc = RETURN_WARN;
    return TRUE;
}

static void mainLoop(void)
{
    BOOL running = TRUE;
    while (running) {
        ULONG got = Wait((1UL << serPort->mp_SigBit) | (1UL << timPort->mp_SigBit) |
                         (1UL << askPort->mp_SigBit) |
                         (diskQueue ? 1UL << diskQueue->mp_SigBit : 0) |
                         (demoWindow ? 1UL << demoWindow->UserPort->mp_SigBit : 0) |
                         (win ? 1UL << win->UserPort->mp_SigBit : 0) |
                         (paulaSig >= 0 ? 1UL << paulaSig : 0) | SIGBREAKF_CTRL_C);

        if ((got & SIGBREAKF_CTRL_C) && !cannotEnd()) break;
        if (readPending && CheckIO((struct IORequest *)serRead)) running = serialInput();
        if (running && paula) running = paulaInput();
        if (timPending && CheckIO((struct IORequest *)timReq)) {
            WaitIO((struct IORequest *)timReq);
            timPending = FALSE;
            if (running && serOpen && curBaud != baseBaud && ++idleTicks >= idleLimit)
                switchBaud(baseBaud);
            if (floppyOpen && now() - lastRequest >= FLOPPY_IDLE) closeFloppy();
            if (running) diskTick();
            if (running && (win || demo || floppyOpen || curBaud != baseBaud || diskNeedsTick())) startTick();
            /* Drawing delays the serial interrupt so much that a 68000 loses
               bytes. While requests come in, frameReady() finds a quiet moment. */
            stale = TRUE;
            if (now() - lastRequest >= 2) refresh();
        }
        if (running) diskSignal();
        if (running) running = askInput();
        if (running) running = windowInput();
        demoInput();
    }
}

static LONG run(UBYTE *args, LONG arglen)
{
    struct WBStartup *wb = NULL;
    LONG rc = RETURN_FAIL;
    BOOL window = FALSE;

    SysBase = *(struct ExecBase **)4;
    self = (struct Process *)FindTask(NULL);
    if (!self->pr_CLI) {
        WaitPort(&self->pr_MsgPort);
        wb = (struct WBStartup *)GetMsg(&self->pr_MsgPort);
    }
    DOSBase = (struct DosLibrary *)OpenLibrary((STRPTR)"dos.library", 33);
    if (DOSBase) {
        APTR oldWindow = self->pr_WindowPtr;

        if (!wb) parseArgs(args, arglen);
        else if (wb->sm_NumArgs) window = readIcon(wb->sm_ArgList);
        /* Nobody may be there to answer a "please insert volume" requester. */
        self->pr_WindowPtr = (APTR)-1;
        IntuitionBase = (struct IntuitionBase *)OpenLibrary((STRPTR)"intuition.library", 33);
        GfxBase = (struct GfxBase *)OpenLibrary((STRPTR)"graphics.library", 33);
        crcInit();
        askPort = makePort();
        serPort = makePort();
        timPort = makePort();
        lagPort = makePort();
        inpPort = makePort();
        serRead = makeReq(serPort, sizeof(*serRead));
        serWrite = makeReq(inpPort, sizeof(*serWrite));
        timReq = makeReq(timPort, sizeof(*timReq));
        lagReq = makeReq(lagPort, sizeof(*lagReq));
        inpReq = makeReq(inpPort, sizeof(*inpReq));
        if (askPort && serRead && serWrite && timReq && lagReq && inpReq && !askRunning(&rc)) {
            UWORD tries = replace ? 40 : 1;
            BOOL ok = FALSE;

            rc = RETURN_FAIL;
            startTime = now();
            findSelf(wb);
            timOpen = !OpenDevice((STRPTR)TIMERNAME, UNIT_VBLANK, (struct IORequest *)timReq, 0);
            if (timOpen) {
                lagReq->tr_node.io_Device = timReq->tr_node.io_Device;
                lagReq->tr_node.io_Unit = timReq->tr_node.io_Unit;
            }
            inpOpen = !OpenDevice((STRPTR)"input.device", 0, (struct IORequest *)inpReq, 0);
            while (timOpen && !(ok = openSerial()) && --tries) Delay(25);
            if (ok) {
                /* On the boot disk, any output would open the Shell's window first. */
                if (!wantDemo) say("amircd 0.7 is listening on the serial port. Press Ctrl-C to stop.");
                else window = !openDemo();
                if (window) openWindow();
                if (self->pr_CLI && !noIcon) writeIcon();
                mainLoop();
                while (!endDisk()) Delay(TICKS_PER_SECOND);
                rc = RETURN_OK;
            } else {
                complain("amircd: cannot open the serial port (is it in use?)");
            }
        }
        closeDemo();
        closeWindow();
        closeView();
        closeFile();
        closeDir();
        closeFloppy();
        closeSerial();
        goPrivate();
        if (timPending) { AbortIO((struct IORequest *)timReq); WaitIO((struct IORequest *)timReq); }
        if (timOpen) CloseDevice((struct IORequest *)timReq);
        if (inpOpen) CloseDevice((struct IORequest *)inpReq);
        if (inpReq) FreeMem(inpReq, sizeof(*inpReq));
        if (timReq) FreeMem(timReq, sizeof(*timReq));
        if (lagReq) FreeMem(lagReq, sizeof(*lagReq));
        if (serWrite) FreeMem(serWrite, sizeof(*serWrite));
        if (serRead) FreeMem(serRead, sizeof(*serRead));
        if (paulaSig >= 0) FreeSignal(paulaSig);
        dropPort(askPort);
        dropPort(inpPort);
        dropPort(lagPort);
        dropPort(timPort);
        dropPort(serPort);
        if (GfxBase) CloseLibrary((struct Library *)GfxBase);
        if (IntuitionBase) CloseLibrary((struct Library *)IntuitionBase);
        self->pr_WindowPtr = oldWindow;
        CloseLibrary((struct Library *)DOSBase);
    }
    if (wb) {
        Forbid();             /* Workbench unloads us as soon as it can run */
        ReplyMsg((struct Message *)wb);
    }
    return rc;
}
