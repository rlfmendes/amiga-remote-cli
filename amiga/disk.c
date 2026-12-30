/*
 * The disk PC: - a folder of the host, shown to AmigaDOS as a volume.
 * Part of amircd.c, which includes this file.
 *
 * AmigaDOS sends packets to diskPort. Each becomes one or more small requests
 * that the host fetches with OP_DISKNEXT, together with the answer to the one
 * before. The host knows files and directories by keys that it hands out; all
 * structures that AmigaDOS sees are made here. See docs/PROTOCOL.md.
 *
 * diskPort causes a software interrupt instead of a signal: amircd itself may
 * be the one that asks, while the host has it open a file on this disk. It then
 * waits for the answer and could never give it, so the interrupt refuses.
 */

#define DISK_DEVICE "PC"
#define DISK_QUIET 12         /* seconds without the host until the disk is gone */
#define LOCK_TRIES 50         /* for the list of devices, 1/50 s each */

enum {
    DR_LOCK = 1, DR_UNLOCK, DR_DUP, DR_PARENT, DR_SAME, DR_EXAMINE, DR_NEXT,
    DR_OPEN, DR_CLOSE, DR_READ, DR_WRITE, DR_SETSIZE, DR_DELETE, DR_RENAME,
    DR_MKDIR, DR_PROTECT, DR_SETDATE, DR_INFO, DR_OPENLOCK, DR_MODE
};

/* These have no name in every version of the include files. */
#define PKT_EXAMINE_FH 1034
#define PKT_COPY_DIR_FH 1030
#define PKT_PARENT_FH 1031
#define PKT_FH_FROM_LOCK 1026
#define PKT_CHANGE_MODE 1028
#define PKT_SET_FILE_SIZE 1022
#define PKT_IS_FILESYSTEM 1027
#define PKT_SAME_LOCK 40

struct Volume {
    struct DosList node;       /* first, and longword aligned by AllocMem() */
    struct Volume *next;
    UWORD users;               /* locks and open files */
    BOOL listed;               /* in the list that AmigaDOS keeps */
    UBYTE name[36];
};

struct DiskLock {
    struct FileLock fl;        /* fl_Key is the host's key */
    struct Volume *vol;
};

struct DiskFile {
    LONG key, pos, size;
    struct Volume *vol;
};

static struct MsgPort *diskQueue;  /* packets for the main program */
static struct MsgPort diskPort;    /* what AmigaDOS knows */
static struct Interrupt diskInt;
static struct DosList diskDev __attribute__((aligned(4)));
static UBYTE diskDevName[] __attribute__((aligned(4))) = "\2" DISK_DEVICE;
static BOOL devListed;

static struct Volume *volumes;     /* all that still exist */
static struct Volume *online;      /* the one the host serves, or NULL */
static BOOL hostIdle;              /* the host believes there is nothing to do */
static UWORD diskQuiet;

/* The request that the host has, or is about to fetch. */
static struct {
    BOOL active;
    UBYTE op;
    UWORD id;
    struct DosPacket *pkt;         /* NULL when AmigaDOS already has its answer */
    LONG a, b, c;
    const UBYTE *name, *name2;     /* BCPL strings */
    UBYTE *buf;                    /* for DR_READ and DR_WRITE */
    LONG want, got;
    struct DiskFile *file;
} rq;

/* Directory entries and file contents that came along with the last answer. */
static UBYTE entries[MAX_DATA], ahead[MAX_DATA];
static UWORD entriesLen, entriesAt;
static LONG entriesKey, entriesCursor;
static UWORD aheadLen;
static LONG aheadKey, aheadPos;

/* ---- packets ---- */

static void replyPacket(struct DosPacket *pkt, LONG res1, LONG res2)
{
    struct MsgPort *to = pkt->dp_Port;
    pkt->dp_Res1 = res1;
    pkt->dp_Res2 = res2;
    pkt->dp_Port = &diskPort;
    PutMsg(to, pkt->dp_Link);
}

static LONG failure(LONG type)
{
    return type == ACTION_READ || type == ACTION_WRITE || type == ACTION_SEEK ||
           type == PKT_SET_FILE_SIZE ? -1 : DOSFALSE;
}

static void refuse(struct DosPacket *pkt, LONG error) { replyPacket(pkt, failure(pkt->dp_Type), error); }

/* A software interrupt; see the top of this file. */
static void diskArrival(void)
{
    struct Message *m;
    while ((m = GetMsg(&diskPort))) {
        struct DosPacket *pkt = (struct DosPacket *)m->mn_Node.ln_Name;
        if (pkt->dp_Port == &self->pr_MsgPort) refuse(pkt, E_OWNDISK);
        else PutMsg(diskQueue, m);
    }
}

/* ---- the list of devices and volumes ---- */

/* Never waits for the list: its owner may be waiting for an answer from us. */
static BOOL lockList(void)
{
    if (newer(36)) {
        /* Some versions return 1 instead of 0 when it is in use. */
        if ((ULONG)AttemptLockDosList(LDF_DEVICES | LDF_VOLUMES | LDF_ASSIGNS | LDF_WRITE) <= 1) return FALSE;
    }
    Forbid();
    return TRUE;
}

static void unlockList(void)
{
    Permit();
    if (newer(36)) UnLockDosList(LDF_DEVICES | LDF_VOLUMES | LDF_ASSIGNS | LDF_WRITE);
}

static BPTR *listHead(void)
{
    struct DosInfo *di = BADDR(((struct RootNode *)DOSBase->dl_Root)->rn_Info);
    return (BPTR *)&di->di_DevInfo;
}

static void addNode(struct DosList *node)
{
    BPTR *head = listHead();
    node->dol_Next = *head;
    *head = MKBADDR(node);
}

static void removeNode(struct DosList *node)
{
    BPTR *at = listHead();
    while (*at && BADDR(*at) != (APTR)node) at = (BPTR *)&((struct DosList *)BADDR(*at))->dol_Next;
    if (*at) *at = node->dol_Next;
}

static UBYTE upper(UBYTE c)
{
    return (c >= 'a' && c <= 'z') || (c >= 0xE0 && c != 0xF7 && c != 0xFF) ? c - 32 : c;
}

/* The list must be locked. name is a BCPL string. */
static BOOL nameTaken(const UBYTE *name)
{
    struct DosList *dl;
    for (dl = BADDR(*listHead()); dl; dl = BADDR(dl->dol_Next)) {
        const UBYTE *other = BADDR(dl->dol_Name);
        UWORD i = 0;
        while (i <= name[0] && upper(other[i]) == upper(name[i])) i++;
        if (i > name[0]) return TRUE;
    }
    return FALSE;
}

/* Workbench looks for new and missing disks when it sees these events. */
static void tellWorkbench(UBYTE class)
{
    static struct InputEvent ev;
    if (!inpOpen) return;
    ev.ie_Class = class;
    ev.ie_TimeStamp.tv_secs = 0;
    inpReq->io_Command = IND_WRITEEVENT;
    inpReq->io_Data = &ev;
    inpReq->io_Length = sizeof(ev);
    DoIO((struct IORequest *)inpReq);
}

/* Frees what nobody needs any more. */
static void tidyVolumes(void)
{
    struct Volume **at = &volumes, *v;
    while ((v = *at)) {
        if (v != online && v->listed && lockList()) {
            removeNode(&v->node);
            v->listed = FALSE;
            unlockList();
        }
        if (v != online && !v->listed && !v->users) {
            *at = v->next;
            FreeMem(v, sizeof(*v));
        } else {
            at = &v->next;
        }
    }
}

/* ---- answers ---- */

static BPTR newLock(LONG key, LONG access)
{
    struct DiskLock *l = AllocMem(sizeof(*l), MEMF_PUBLIC | MEMF_CLEAR);
    if (!l) return 0;
    l->fl.fl_Key = key;
    l->fl.fl_Access = access;
    l->fl.fl_Task = &diskPort;
    l->fl.fl_Volume = MKBADDR(&online->node);
    l->vol = online;
    online->users++;
    return MKBADDR(l);
}

static void freeLock(struct DiskLock *l)
{
    l->vol->users--;
    FreeMem(l, sizeof(*l));
}

/* Turns an entry, as in putEntry(), into what Examine() returns. */
static UWORD fillInfo(struct FileInfoBlock *f, const UBYTE *p, LONG cursor)
{
    UWORD n = p[24], i;
    f->fib_DiskKey = cursor;
    f->fib_DirEntryType = f->fib_EntryType = get32(p);
    f->fib_Size = get32(p + 4);
    f->fib_NumBlocks = ((ULONG)f->fib_Size + 511) >> 9;
    f->fib_Protection = get32(p + 8);
    f->fib_Date.ds_Days = get32(p + 12);
    f->fib_Date.ds_Minute = get32(p + 16);
    f->fib_Date.ds_Tick = get32(p + 20);
    /* AmigaDOS wants a BCPL string here and converts it itself. */
    for (i = 0; i <= n && i < 107; i++) ((UBYTE *)f->fib_FileName)[i] = p[24 + i];
    f->fib_FileName[i] = 0;
    f->fib_Comment[0] = f->fib_Comment[1] = 0;
    return 24 + 1 + n + 1 + p[24 + 1 + n];
}

static void giveEntry(struct DosPacket *pkt)
{
    entriesAt += fillInfo(BADDR(pkt->dp_Arg2), entries + entriesAt, ++entriesCursor);
    replyPacket(pkt, DOSTRUE, 0);
}

static void fillDisk(struct DosPacket *pkt, const UBYTE *p)
{
    struct InfoData *id = BADDR(pkt->dp_Type == ACTION_INFO ? pkt->dp_Arg2 : pkt->dp_Arg1);
    id->id_NumSoftErrors = id->id_UnitNumber = 0;
    id->id_BytesPerBlock = 512;
    id->id_NumBlocks = p ? get32(p) : 0;
    id->id_NumBlocksUsed = p ? get32(p + 4) : 0;
    id->id_DiskState = p ? get32(p + 8) : ID_VALIDATED;
    id->id_DiskType = p ? ID_DOS_DISK : ID_NO_DISK_PRESENT;
    id->id_VolumeNode = p ? MKBADDR(&online->node) : 0;
    id->id_InUse = p && online->users ? DOSTRUE : DOSFALSE;
    replyPacket(pkt, DOSTRUE, 0);
}

/* A file that has just been opened. */
static void openFile(struct DosPacket *pkt, LONG key, LONG size)
{
    struct FileHandle *fh = BADDR(pkt->dp_Arg1);
    struct DiskFile *f = rq.file;
    f->key = key;
    f->pos = 0;
    f->size = size;
    f->vol = online;
    online->users++;
    fh->fh_Arg1 = (LONG)f;
    replyPacket(pkt, DOSTRUE, 0);
}

static void request(UBYTE op, struct DosPacket *pkt, LONG a, LONG b, LONG c)
{
    rq.active = TRUE;
    rq.op = op;
    rq.id++;
    rq.pkt = pkt;
    rq.a = a;
    rq.b = b;
    rq.c = c;
}

static void failRequest(LONG error)
{
    if (!rq.active) return;
    rq.active = FALSE;
    if (rq.pkt) refuse(rq.pkt, error);
    if (rq.op == DR_OPEN || rq.op == DR_OPENLOCK) FreeMem(rq.file, sizeof(*rq.file));
}

/* Asks for the next part of a file, or tells that all is done. */
static void moveOn(void)
{
    struct DiskFile *f = rq.file;
    LONG left = rq.want - rq.got;

    if (rq.op == DR_READ && left && aheadLen && aheadKey == f->key &&
        f->pos >= aheadPos && f->pos < aheadPos + aheadLen) {
        LONG n = aheadPos + aheadLen - f->pos;
        if (n > left) n = left;
        CopyMem(ahead + (f->pos - aheadPos), rq.buf + rq.got, n);
        f->pos += n;
        rq.got += n;
        left -= n;
    }
    if (!left || (rq.op == DR_READ && f->pos >= f->size)) {
        rq.active = FALSE;
        replyPacket(rq.pkt, rq.got, 0);
        return;
    }
    /* Many programs read a few bytes at a time, so always ask for a full block. */
    request(rq.op, rq.pkt, f->key, f->pos,
            rq.op == DR_READ ? MAX_DATA : left > MAX_DATA ? MAX_DATA : left);
}

static void answerRead(const UBYTE *p, UWORD n)
{
    struct DiskFile *f = rq.file;
    LONG k = rq.want - rq.got;

    if (k > n) k = n;
    CopyMem((APTR)p, rq.buf + rq.got, k);
    if (n > k) {
        CopyMem((APTR)p, ahead, n);
        aheadLen = n;
        aheadKey = f->key;
        aheadPos = f->pos;
    }
    f->pos += k;
    rq.got += k;
    if (n < MAX_DATA) f->size = f->pos + n - k;    /* that was the end */
    moveOn();
}

/* error.l, value.l, data */
static void diskAnswer(const UBYTE *p, UWORD n)
{
    struct DosPacket *pkt = rq.pkt;
    LONG error = get32(p), value = get32(p + 4);

    p += 8;
    n -= 8;
    if (error) { failRequest(error); return; }
    rq.active = FALSE;
    switch (rq.op) {
    case DR_LOCK: case DR_DUP: case DR_PARENT: case DR_MKDIR: {
        BPTR l = 0;
        if (value) {
            LONG access = rq.op == DR_LOCK && rq.b == EXCLUSIVE_LOCK ? EXCLUSIVE_LOCK : SHARED_LOCK;
            l = newLock(value, access);
            if (!l) {
                refuse(pkt, ERROR_NO_FREE_STORE);
                request(DR_UNLOCK, NULL, value, 0, 0);
                return;
            }
        }
        replyPacket(pkt, l, 0);
        return;
    }
    case DR_OPENLOCK:
        freeLock(BADDR(pkt->dp_Arg2));
        /* fall through */
    case DR_OPEN:
        openFile(pkt, value, n >= 4 ? get32(p) : 0);
        return;
    case DR_EXAMINE:
        if (n < 26) refuse(pkt, ERROR_OBJECT_NOT_FOUND);
        else { fillInfo(BADDR(pkt->dp_Arg2), p, 0); replyPacket(pkt, DOSTRUE, 0); }
        return;
    case DR_NEXT:
        if (n < 26 || n > MAX_DATA) { refuse(pkt, ERROR_NO_MORE_ENTRIES); return; }
        CopyMem((APTR)p, entries, n);
        entriesLen = n;
        entriesAt = 0;
        entriesKey = rq.a;
        entriesCursor = rq.b;
        giveEntry(pkt);
        return;
    case DR_READ:
        rq.active = TRUE;
        answerRead(p, n);
        return;
    case DR_WRITE:
        rq.active = TRUE;
        rq.got += rq.c;
        rq.file->pos += rq.c;
        if (rq.file->pos > rq.file->size) rq.file->size = rq.file->pos;
        moveOn();
        return;
    case DR_SETSIZE:
        rq.file->size = value;
        if (rq.file->pos > value) rq.file->pos = value;
        replyPacket(pkt, value, 0);
        return;
    case DR_INFO:
        if (n < 12) refuse(pkt, ERROR_OBJECT_NOT_FOUND);
        else fillDisk(pkt, p);
        return;
    case DR_SAME:
        replyPacket(pkt, value ? DOSTRUE : DOSFALSE, 0);
        return;
    case DR_MODE:
        if (pkt->dp_Arg1 == CHANGE_LOCK) ((struct FileLock *)BADDR(pkt->dp_Arg2))->fl_Access = pkt->dp_Arg3;
        /* fall through */
    default:
        if (pkt) replyPacket(pkt, DOSTRUE, 0);
    }
}

/* ---- requests ---- */

/* Finds the host's key of a lock; no lock means the root, whose key is 0. */
static BOOL lockKey(struct DosPacket *pkt, LONG arg, LONG *key)
{
    struct DiskLock *l = BADDR(arg);

    *key = 0;
    if (!l) return TRUE;
    if (l->fl.fl_Task != &diskPort) { refuse(pkt, ERROR_INVALID_LOCK); return FALSE; }
    if (l->vol != online) { refuse(pkt, ERROR_DEVICE_NOT_MOUNTED); return FALSE; }
    *key = l->fl.fl_Key;
    return TRUE;
}

static void seek(struct DosPacket *pkt, struct DiskFile *f)
{
    LONG old = f->pos, to = pkt->dp_Arg2;

    if (pkt->dp_Arg3 == OFFSET_CURRENT) to += f->pos;
    else if (pkt->dp_Arg3 == OFFSET_END) to += f->size;
    if (to < 0 || to > f->size) { refuse(pkt, ERROR_SEEK_ERROR); return; }
    f->pos = to;
    replyPacket(pkt, old, 0);
}

/* Handles one packet as far as possible without the host. */
static void takePacket(struct DosPacket *pkt)
{
    LONG type = pkt->dp_Type, a, b;
    struct DiskFile *f = (struct DiskFile *)pkt->dp_Arg1;

    switch (type) {
    /* These also work, or must not fail, while the disk is gone. */
    case ACTION_NIL:
    case ACTION_FLUSH:
    case PKT_IS_FILESYSTEM:
        replyPacket(pkt, DOSTRUE, 0);
        return;
    case ACTION_FREE_LOCK: {
        struct DiskLock *l = BADDR(pkt->dp_Arg1);
        BOOL tell = l && l->vol == online;
        if (l) {
            a = l->fl.fl_Key;
            freeLock(l);
        }
        replyPacket(pkt, DOSTRUE, 0);
        if (tell) request(DR_UNLOCK, NULL, a, 0, 0);
        return;
    }
    case ACTION_END: {
        BOOL tell = f->vol == online;
        a = f->key;
        f->vol->users--;
        FreeMem(f, sizeof(*f));
        replyPacket(pkt, DOSTRUE, 0);
        if (tell) request(DR_CLOSE, NULL, a, 0, 0);
        return;
    }
    case ACTION_DISK_INFO:
        if (!online) { fillDisk(pkt, NULL); return; }
        request(DR_INFO, pkt, 0, 0, 0);
        return;
    }
    if (!online) { refuse(pkt, ERROR_DEVICE_NOT_MOUNTED); return; }

    switch (type) {
    case ACTION_READ: case ACTION_WRITE: case ACTION_SEEK: case PKT_SET_FILE_SIZE:
    case PKT_EXAMINE_FH: case PKT_COPY_DIR_FH: case PKT_PARENT_FH:
        if (f->vol != online) { refuse(pkt, ERROR_DEVICE_NOT_MOUNTED); return; }
        rq.file = f;
    }
    switch (type) {
    case ACTION_CURRENT_VOLUME:
        replyPacket(pkt, MKBADDR(&online->node), 0);
        return;
    case ACTION_INFO:
        request(DR_INFO, pkt, 0, 0, 0);
        return;

    case ACTION_LOCATE_OBJECT:
        if (!lockKey(pkt, pkt->dp_Arg1, &a)) return;
        rq.name = BADDR(pkt->dp_Arg2);
        request(DR_LOCK, pkt, a, pkt->dp_Arg3 == EXCLUSIVE_LOCK ? EXCLUSIVE_LOCK : SHARED_LOCK, 0);
        return;
    case ACTION_COPY_DIR:
    case ACTION_PARENT:
        if (lockKey(pkt, pkt->dp_Arg1, &a)) request(type == ACTION_PARENT ? DR_PARENT : DR_DUP, pkt, a, 0, 0);
        return;
    case PKT_SAME_LOCK:
        if (lockKey(pkt, pkt->dp_Arg1, &a) && lockKey(pkt, pkt->dp_Arg2, &b)) request(DR_SAME, pkt, a, b, 0);
        return;
    case ACTION_EXAMINE_OBJECT:
        if (lockKey(pkt, pkt->dp_Arg1, &a)) request(DR_EXAMINE, pkt, a, 0, 0);
        return;
    case ACTION_EXAMINE_NEXT:
        if (!lockKey(pkt, pkt->dp_Arg1, &a)) return;
        b = ((struct FileInfoBlock *)BADDR(pkt->dp_Arg2))->fib_DiskKey;
        if (b && a == entriesKey && b == entriesCursor && entriesAt < entriesLen) giveEntry(pkt);
        else request(DR_NEXT, pkt, a, b, 0);
        return;

    case ACTION_FINDINPUT: case ACTION_FINDOUTPUT: case ACTION_FINDUPDATE:
    case PKT_FH_FROM_LOCK:
        if (!lockKey(pkt, pkt->dp_Arg2, &a)) return;
        rq.file = AllocMem(sizeof(*rq.file), MEMF_PUBLIC | MEMF_CLEAR);
        if (!rq.file) { refuse(pkt, ERROR_NO_FREE_STORE); return; }
        rq.name = BADDR(pkt->dp_Arg3);
        request(type == PKT_FH_FROM_LOCK ? DR_OPENLOCK : DR_OPEN, pkt, a, type, 0);
        return;
    case ACTION_READ:
    case ACTION_WRITE:
        rq.op = type == ACTION_READ ? DR_READ : DR_WRITE;
        if (type == ACTION_WRITE) aheadLen = 0;
        rq.pkt = pkt;
        rq.buf = (UBYTE *)pkt->dp_Arg2;
        rq.want = pkt->dp_Arg3 > 0 ? pkt->dp_Arg3 : 0;
        rq.got = 0;
        moveOn();
        return;
    case ACTION_SEEK:
        seek(pkt, f);
        return;
    case PKT_SET_FILE_SIZE:
        aheadLen = 0;
        a = pkt->dp_Arg2;
        if (pkt->dp_Arg3 == OFFSET_CURRENT) a += f->pos;
        else if (pkt->dp_Arg3 == OFFSET_END) a += f->size;
        if (a < 0) refuse(pkt, ERROR_SEEK_ERROR);
        else request(DR_SETSIZE, pkt, f->key, a, 0);
        return;
    case PKT_EXAMINE_FH:
        request(DR_EXAMINE, pkt, f->key, 0, 0);
        return;
    case PKT_COPY_DIR_FH:
        request(DR_DUP, pkt, f->key, 0, 0);
        return;
    case PKT_PARENT_FH:
        request(DR_PARENT, pkt, f->key, 0, 0);
        return;
    case PKT_CHANGE_MODE:
        if (pkt->dp_Arg1 == CHANGE_LOCK) {
            if (!lockKey(pkt, pkt->dp_Arg2, &a)) return;
        } else {
            f = (struct DiskFile *)((struct FileHandle *)BADDR(pkt->dp_Arg2))->fh_Arg1;
            if (f->vol != online) { refuse(pkt, ERROR_DEVICE_NOT_MOUNTED); return; }
            a = f->key;
        }
        request(DR_MODE, pkt, a, pkt->dp_Arg3 == EXCLUSIVE_LOCK || pkt->dp_Arg3 == MODE_NEWFILE, 0);
        return;

    case ACTION_DELETE_OBJECT:
    case ACTION_CREATE_DIR:
        if (!lockKey(pkt, pkt->dp_Arg1, &a)) return;
        rq.name = BADDR(pkt->dp_Arg2);
        request(type == ACTION_CREATE_DIR ? DR_MKDIR : DR_DELETE, pkt, a, 0, 0);
        return;
    case ACTION_RENAME_OBJECT:
        if (!lockKey(pkt, pkt->dp_Arg1, &a) || !lockKey(pkt, pkt->dp_Arg3, &b)) return;
        rq.name = BADDR(pkt->dp_Arg2);
        rq.name2 = BADDR(pkt->dp_Arg4);
        request(DR_RENAME, pkt, a, b, 0);
        return;
    case ACTION_SET_PROTECT:
        if (!lockKey(pkt, pkt->dp_Arg2, &a)) return;
        rq.name = BADDR(pkt->dp_Arg3);
        request(DR_PROTECT, pkt, a, pkt->dp_Arg4, 0);
        return;
    case ACTION_SET_DATE: {
        struct DateStamp *d = (struct DateStamp *)pkt->dp_Arg4;
        if (!lockKey(pkt, pkt->dp_Arg2, &a)) return;
        rq.name = BADDR(pkt->dp_Arg3);
        request(DR_SETDATE, pkt, a, d->ds_Days, d->ds_Minute * (60 * TICKS_PER_SECOND) + d->ds_Tick);
        return;
    }
    case ACTION_SET_COMMENT:
        /* The host has no place for it. An error would stop many copies. */
        replyPacket(pkt, DOSTRUE, 0);
        return;
    }
    refuse(pkt, ERROR_ACTION_NOT_KNOWN);
}

/* Works through the packets until one needs the host. */
static void pumpDisk(void)
{
    struct Message *m;
    while (!rq.active && diskQueue && (m = GetMsg(diskQueue)))
        takePacket((struct DosPacket *)m->mn_Node.ln_Name);
}

/* ---- the host's side ---- */

static void diskOffline(void)
{
    if (!online) return;
    failRequest(ERROR_DEVICE_NOT_MOUNTED);
    online = NULL;
    entriesLen = aheadLen = 0;
    pumpDisk();
    tidyVolumes();
    tellWorkbench(IECLASS_DISKREMOVED);
}

static BOOL startDisk(void)
{
    if (diskQueue) return TRUE;
    diskQueue = makePort();
    if (!diskQueue) return FALSE;
    diskInt.is_Node.ln_Type = NT_INTERRUPT;
    diskInt.is_Node.ln_Name = (char *)PORTNAME;
    diskInt.is_Code = (void (*)())diskArrival;
    diskPort.mp_Node.ln_Type = NT_MSGPORT;
    diskPort.mp_Flags = PA_SOFTINT;
    diskPort.mp_SigTask = (struct Task *)&diskInt;
    diskPort.mp_MsgList.lh_Head = (struct Node *)&diskPort.mp_MsgList.lh_Tail;
    diskPort.mp_MsgList.lh_Tail = NULL;
    diskPort.mp_MsgList.lh_TailPred = (struct Node *)&diskPort.mp_MsgList.lh_Head;
    diskDev.dol_Type = DLT_DEVICE;
    diskDev.dol_Task = &diskPort;
    diskDev.dol_Name = MKBADDR(diskDevName);
    return TRUE;
}

/* The name of the volume. */
static ULONG doMount(const UBYTE *name, UWORD n)
{
    struct Volume *v;
    UWORD i;
    ULONG st = 0;

    if (!n || n > 30) return E_BADREQ;
    diskOffline();
    if (!startDisk()) return E_NOMEM;
    v = AllocMem(sizeof(*v), MEMF_PUBLIC | MEMF_CLEAR);
    if (!v) return E_NOMEM;
    v->name[0] = n;
    CopyMem((APTR)name, v->name + 1, n);
    v->node.dol_Type = DLT_VOLUME;
    v->node.dol_Task = &diskPort;
    v->node.dol_Name = MKBADDR(v->name);
    v->node.dol_misc.dol_volume.dol_DiskType = ID_DOS_DISK;
    DateStamp(&v->node.dol_misc.dol_volume.dol_VolumeDate);

    for (i = 0; !lockList(); i++) {
        if (i == LOCK_TRIES) { FreeMem(v, sizeof(*v)); return E_BUSY; }
        Delay(1);
        pumpDisk();
    }
    if (nameTaken(v->name)) st = ERROR_OBJECT_EXISTS;
    else {
        /* Without the device, the volume still works. */
        if (!devListed && !nameTaken(diskDevName)) {
            addNode(&diskDev);
            devListed = TRUE;
        }
        addNode(&v->node);
        v->listed = TRUE;
        v->next = volumes;
        volumes = online = v;
    }
    unlockList();
    if (st) { FreeMem(v, sizeof(*v)); return st; }
    hostIdle = TRUE;
    diskQuiet = 0;
    startTick();
    tellWorkbench(IECLASS_DISKINSERTED);
    return 0;
}

static UBYTE *putName(UBYTE *p, const UBYTE *name)
{
    return putStr(p, name + 1, name[0]);
}

/*
 * id.w, error.l, value.l, data: the answer to the last request, if there was
 * one. Replies with the next request: id.w, op.w, a.l, b.l, c.l, names or data.
 */
static ULONG doDiskNext(const UBYTE *a, UWORD n, UBYTE **end)
{
    UBYTE *p = *end;

    if (!online) return ERROR_DEVICE_NOT_MOUNTED;
    if (n && n < 10) return E_BADREQ;
    if (n && rq.active && get16(a) == rq.id) diskAnswer(a + 2, n - 2);
    pumpDisk();
    if (n && !rq.active) {
        /* A program often asks for more at once. That saves a round trip. */
        lagReq->tr_node.io_Command = TR_ADDREQUEST;
        lagReq->tr_time.tv_secs = 0;
        lagReq->tr_time.tv_micro = 30000;
        SendIO((struct IORequest *)lagReq);
        while (!rq.active && !CheckIO((struct IORequest *)lagReq)) {
            Wait(1UL << diskQueue->mp_SigBit | 1UL << lagPort->mp_SigBit);
            pumpDisk();
        }
        AbortIO((struct IORequest *)lagReq);
        WaitIO((struct IORequest *)lagReq);
    }
    hostIdle = !rq.active;
    if (!rq.active) return 0;
    p = put16(p, rq.id);
    p = put16(p, rq.op);
    p = put32(p, rq.a);
    p = put32(p, rq.b);
    p = put32(p, rq.c);
    switch (rq.op) {
    case DR_WRITE:
        CopyMem(rq.buf + rq.got, p, rq.c);
        p += rq.c;
        break;
    case DR_RENAME:
        p = putName(p, rq.name);
        p = putName(p, rq.name2);
        break;
    case DR_LOCK: case DR_OPEN: case DR_DELETE: case DR_MKDIR: case DR_PROTECT: case DR_SETDATE:
        p = putName(p, rq.name);
    }
    *end = p;
    return 0;
}

/* Called when packets have arrived. */
static void diskSignal(void)
{
    static UBYTE frame[HEADER + 2];

    pumpDisk();
    if (!rq.active || !hostIdle || !online) return;
    hostIdle = FALSE;
    frame[0] = SYNC0;
    frame[1] = SYNC1;
    frame[2] = OP_ATTENTION;
    put16(frame + HEADER, crc16(frame + 2, 4));
    sendBytes(frame, sizeof(frame));
}

/* Called about once a second. */
static void diskTick(void)
{
    if (online && ++diskQuiet >= DISK_QUIET) diskOffline();
    if (volumes) tidyVolumes();
}

static BOOL diskNeedsTick(void) { return online || volumes; }

/*
 * Takes the disk away for good. Returns FALSE when a program or Workbench still
 * has something of it open: they would call into memory that is no longer ours.
 */
static BOOL endDisk(void)
{
    UWORD i;

    if (!diskQueue) return TRUE;
    diskOffline();
    for (i = 0; i < 100; i++) {
        pumpDisk();
        tidyVolumes();
        if (!volumes && devListed && lockList()) {
            removeNode(&diskDev);
            devListed = FALSE;
            unlockList();
            i = 90;                /* some more time for packets on their way */
        }
        if (!volumes && !devListed && i > 90) break;
        Delay(1);
    }
    if (volumes || devListed) return FALSE;
    pumpDisk();
    dropPort(diskQueue);
    diskQueue = NULL;
    return TRUE;
}
