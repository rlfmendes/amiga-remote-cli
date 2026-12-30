/*
 * The live screen: tells the host what changed on the front screen since it
 * last asked. Included by amircd.c; docs/PROTOCOL.md describes the reply.
 *
 * amircd keeps a copy of what the host has. Both see the picture as one run of
 * bytes: row by row, and within a row plane by plane.
 */

/* Each token byte holds a kind and a count of 1 to 64, or 0x3F for "a word follows". */
#define T_LITERAL 0x00        /* that many bytes follow; never uses the word */
#define T_SKIP    0x40        /* unchanged */
#define T_ABOVE   0x80        /* the same as one row higher */
#define T_FILL    0xC0        /* one byte follows, to repeat; never uses the word */
#define T_LONG    0x3F

#define VIEW_NEW     1        /* flags in the reply */
#define VIEW_PALETTE 2

#define VIEW_ROWBYTES 256     /* widest screen: 2048 pixels */
#define VIEW_WORST(n) ((n) + ((n) >> 5) + 8)  /* longest encoding of n bytes */
#define VIEW_WORK 65536UL     /* bytes to compare in one request */

static struct {
    UBYTE *copy;              /* NULL while nobody watches */
    ULONG size, at;           /* of the copy; where to go on */
    UWORD width, height, modes, row, depth;
    UWORD colours;
    BOOL paletteSent;
    UWORD palette[512];       /* upper, then lower four bits of each gun */
} view;

static void closeView(void)
{
    if (view.copy) FreeMem(view.copy, view.size);
    view.copy = NULL;
}

/*
 * Nearly all of the time goes here when nothing changes, so it is written in
 * assembly. Rows are whole words long and start at even addresses.
 */
static inline __attribute__((always_inline)) BOOL sameBytes(const UBYTE *a, const UBYTE *b, UWORD n)
{
    register const UBYTE *x __asm("a0") = a, *y __asm("a1") = b;
    register WORD blocks __asm("d0") = n >> 4, words __asm("d1") = (n & 15) >> 1;

    __asm volatile(
        "	bra.s	2f\n"
        "1:	cmpm.l	(%0)+,(%1)+\n	bne.s	9f\n"
        "	cmpm.l	(%0)+,(%1)+\n	bne.s	9f\n"
        "	cmpm.l	(%0)+,(%1)+\n	bne.s	9f\n"
        "	cmpm.l	(%0)+,(%1)+\n	bne.s	9f\n"
        "2:	dbra	%2,1b\n"
        "	bra.s	4f\n"
        "3:	cmpm.w	(%0)+,(%1)+\n	bne.s	9f\n"
        "4:	dbra	%3,3b\n"
        "	moveq	#1,%2\n"
        "	bra.s	5f\n"
        "9:	moveq	#0,%2\n"
        "5:\n"
        : "+a"(x), "+a"(y), "+d"(blocks), "+d"(words) : : "cc", "memory");
    return blocks;
}

/* A run of T_SKIP or T_ABOVE may go on into the next plane or row. */
static UBYTE runKind;
static ULONG runLen;

static UBYTE *endRun(UBYTE *p)
{
    while (runLen) {
        ULONG n = runLen;
        if (n < T_LONG + 1) {
            *p++ = runKind | (n - 1);
        } else {
            if (n > 0xFFFF) n = 0xFFFF;
            *p++ = runKind | T_LONG;
            p = put16(p, n);
        }
        runLen -= n;
    }
    return p;
}

static UBYTE *addRun(UBYTE *p, UBYTE kind, UWORD n)
{
    if (runKind != kind) { p = endRun(p); runKind = kind; }
    runLen += n;
    return p;
}

/* Encodes one row of one plane. above is NULL in the first row. */
static UBYTE *encodeRow(UBYTE *p, const UBYTE *now, const UBYTE *old, const UBYTE *above, UWORD n)
{
    UBYTE *literal = NULL;
    UWORD i = 0;

    while (i < n) {
        const UBYTE *c = now + i, *q;
        UWORD left = n - i, skip = 0, up = 0, fill = 1, best;
        UBYTE v = *c, kind;

        if (v == old[i]) for (q = old + i; skip < left && c[skip] == q[skip]; skip++) ;
        if (above && v == above[i]) for (q = above + i; up < left && c[up] == q[up]; up++) ;
        best = skip >= up ? skip : up;
        kind = skip >= up ? T_SKIP : T_ABOVE;
        /* Going on with the pending run costs nothing. */
        if (runLen && runKind == T_SKIP && skip) { best = skip; kind = T_SKIP; }
        else if (runLen && runKind == T_ABOVE && up) { best = up; kind = T_ABOVE; }
        else if (best < 2) best = 0;
        if (best) {
            p = addRun(p, kind, best);
            literal = NULL;
            i += best;
            continue;
        }
        p = endRun(p);
        while (fill < left && fill < 64 && c[fill] == v) fill++;
        if (fill >= 3) {
            *p++ = T_FILL | (fill - 1);
            *p++ = v;
            literal = NULL;
            i += fill;
            continue;
        }
        if (!literal || *literal == T_LITERAL + 63) {
            literal = p;
            *p++ = T_LITERAL;
        } else {
            ++*literal;
        }
        *p++ = v;
        i++;
    }
    return p;
}

/*
 * Request: flags 1 (1: start again, 2: stop), 0, largest reply 2.
 * The host sees a repeated reply when one is lost, so the copy never runs ahead.
 */
static ULONG doView(const UBYTE *a, UWORD n, UBYTE **end)
{
    static UBYTE rowNow[VIEW_ROWBYTES] __attribute__((aligned(4)));
    static UBYTE title[64];
    UBYTE *p = *end, *start = p, *limit, *toField, flags = 0;
    struct Screen *scr;
    struct BitMap bm;
    struct ColorMap *cm;
    UWORD width, height, modes, row, line, worst, i, colours = 0, titleLen = 0;
    WORD px, py;
    ULONG work = 0, size, stride;

    if (n != 4) return E_BADREQ;
    if (a[0] & 2) { closeView(); return 0; }
    if (!IntuitionBase) return E_UNSUPPORTED;
    if (a[0] & 1) closeView();

    /* The screen may close at any time, so take all we need of it at once. */
    Forbid();
    scr = IntuitionBase->FirstScreen;
    if (!scr) { Permit(); return E_NOSCREEN; }
    bm = *scr->RastPort.BitMap;
    width = scr->Width;
    height = scr->Height;
    modes = scr->ViewPort.Modes;
    px = scr->MouseX;
    py = scr->MouseY;
    cm = scr->ViewPort.ColorMap;
    if (scr->Title) for (; titleLen < 64 && scr->Title[titleLen]; titleLen++) title[titleLen] = scr->Title[titleLen];
    if (cm && bm.Depth <= 8) {
        const UWORD *high = cm->ColorTable;
        const UWORD *low = cm->Type >= 2 ? *(UWORD **)((UBYTE *)cm + 12) : NULL;

        colours = 1 << bm.Depth;
        if (colours > (UWORD)cm->Count) colours = cm->Count;
        for (i = 0; i < colours; i++) {
            UWORD h = high[i] & 0xFFF, l = low ? low[i] & 0xFFF : h;
            if (view.palette[i] != h || view.palette[256 + i] != l) view.paletteSent = FALSE;
            view.palette[i] = h;
            view.palette[256 + i] = l;
        }
    }
    Permit();
    if (height > bm.Rows) height = bm.Rows;
    row = ((width + 15) >> 4) << 1;
    /* The planes of graphics card screens, if any, are not in chip memory. */
    if (!bm.Depth || bm.Depth > 8 || !height || !row || row > VIEW_ROWBYTES ||
        !(TypeOfMem(bm.Planes[0]) & MEMF_CHIP)) return E_NOSCREEN;

    line = row * bm.Depth;
    size = (ULONG)line * height;
    if (!view.copy || width != view.width || height != view.height || modes != view.modes ||
        bm.Depth != view.depth) {
        closeView();
        view.copy = AllocMem(size, MEMF_CLEAR);
        if (!view.copy) return E_NOMEM;
        view.size = size;
        view.at = 0;
        view.width = width;
        view.height = height;
        view.modes = modes;
        view.row = row;
        view.depth = bm.Depth;
        view.paletteSent = FALSE;
        flags |= VIEW_NEW;
    }
    if (colours != view.colours) view.paletteSent = FALSE;
    view.colours = colours;

    p += 2;
    p = put16(p, px);
    p = put16(p, py);
    p = put32(p, view.at);
    toField = p;
    p += 4;
    if (flags & VIEW_NEW) {
        p = put16(p, width);
        p = put16(p, height);
        p = put16(p, modes);
        *p++ = bm.Depth;
        p = putStr(p, title, titleLen);
    }
    worst = VIEW_WORST(row);
    n = get16(a + 2);
    if (n < 128 + worst) n = 128 + worst;
    if (!view.paletteSent) {
        view.paletteSent = TRUE;
        flags |= VIEW_PALETTE;
        p = put16(p, colours);
        for (i = 0; i < colours; i++) {
            UWORD h = view.palette[i], l = view.palette[256 + i];
            *p++ = (h >> 4 & 0xF0) | (l >> 8 & 15);
            *p++ = (h & 0xF0) | (l >> 4 & 15);
            *p++ = (h << 4 & 0xF0) | (l & 15);
        }
        n = MAX_DATA;
    }
    if (n > MAX_DATA) n = MAX_DATA;
    limit = start + n;

    runLen = 0;
    {
        UWORD y = view.at / line, plane = (UWORD)(view.at % line) / row;
        UBYTE *old = view.copy + view.at;
        ULONG skipped = 0;    /* kept apart from addRun(), for speed */

        stride = (ULONG)y * bm.BytesPerRow;
        while (y < height && work < VIEW_WORK && p + worst <= limit) {
            const UBYTE *src = (const UBYTE *)bm.Planes[plane] + stride;
            const UBYTE *above = y ? old - line : NULL;

            work += row;
            if (sameBytes(src, old, row)) {
                skipped += row;
            } else {
                if (skipped) { p = addRun(p, T_SKIP, 0); runLen += skipped; skipped = 0; }
                /* Others may draw meanwhile: encode and remember the same bytes. */
                CopyMem((APTR)src, rowNow, row);
                if (above && sameBytes(rowNow, above, row)) {
                    p = addRun(p, T_ABOVE, row);
                } else {
                    p = encodeRow(p, rowNow, old, above, row);
                    work += 6 * (ULONG)row;
                }
                CopyMem(rowNow, old, row);
                work += row;
            }
            old += row;
            if (++plane == bm.Depth) { plane = 0; y++; stride += bm.BytesPerRow; }
        }
        view.at = old - view.copy;
    }
    /* What is skipped at the end follows from the position. */
    if (runKind == T_SKIP) runLen = 0;
    p = endRun(p);
    put32(toField, view.at);
    if (view.at >= size) view.at = 0;
    start[0] = flags;
    start[1] = 0;
    *end = p;
    return 0;
}
