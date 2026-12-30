/*
 * The screen of the boot disk: "amircd DEMO" shows its state on a full screen
 * with copper colours, balls drawn by the blitter, a scroller and music.
 * Included by amircd.c. All of it was made for amircd, and is made up while the
 * program starts: there are no pictures or samples in the file.
 *
 * It opens an ordinary Intuition screen, and shows a copper list of its own
 * only while that screen is in front. So AmigaOS goes on as always, keys arrive
 * as usual, and the host sees the logo and the status in its live screen.
 *
 * Nothing here may cost serial bytes. Receiving is a level 5 interrupt; what
 * runs in the vertical blank (level 3) is short, and the rest is a task with a
 * lower priority than amircd that draws less while data travels. Text and the
 * track grid are plain memory writes, which need no lock and no blitter.
 */

#define DEMO_ROW 40            /* bytes; the screen is 320 x 200, so it fits NTSC */
#define DEMO_LINES 200
#define LOGO_LINES 44
#define BALLS_Y 46
#define BALLS_LINES 84
#define BALLS_ROW (3 * DEMO_ROW)   /* three planes, line by line */
#define PANEL_Y 132
#define GRID_Y 161
#define SCROLL_Y 184
#define SCROLL_CHARS 22
#define SCROLL_ROW (4 * SCROLL_CHARS) /* every character is there twice */
#define BALLS 20
#define STARS 24
#define SHAPES 5
#define SHAPE_FRAMES 360

struct DemoChip {              /* all that the custom chips read */
    UWORD cop[1536];
    UBYTE plane[2][DEMO_ROW * DEMO_LINES];
    UBYTE balls[2][BALLS_ROW * BALLS_LINES];
    UBYTE scroll[SCROLL_ROW * 16];
    ULONG noSprite[2];
    UWORD ball[96], ballMask[96];
    BYTE pulse[8][16];
    BYTE saw[32];
    UWORD silence[2];
    BYTE kick[1536], snare[2048], hat[512];
};

static struct DemoChip *demo;      /* NULL while the screen is closed */
static struct Screen *demoScreen;
static struct Window *demoWindow;
static struct BitMap demoBitMap;
static struct Interrupt demoInt;
static struct Task demoTask;
static ULONG demoStack[1024];
static volatile BOOL demoQuit, demoEnded, demoShown;
static volatile BOOL demoEffects = TRUE, demoMusic = TRUE;
static volatile UWORD demoFrame, demoBusy;  /* demoBusy: frames to go easy */
static UWORD *copLogo, *copBalls, *copBallPtr, *copScroll, *copFlash[2];
static BOOL demoPal;               /* the picture has 312 lines, not 262 */
static UBYTE demoFont[96][8];
static WORD sine[256];             /* -256 to 256 */
#define COS(a) sine[(UBYTE)((a) + 64)]
#define SIN(a) sine[(UBYTE)(a)]

/* ---- music ---- */

static struct MsgPort *audPort;
static struct IOAudio *audReq;
static BOOL audOpen, audPlaying;
static UBYTE songBar, songPart, songStep, songTick, kickLevel;
static UBYTE drum, drumPhase, arpVol, leadNote, leadVol;
static UWORD songTime;

/* Periods of a 16 byte wave from A at 55 Hz on; an octave up halves them. */
static const UWORD periods[12] = { 4030, 3804, 3591, 3389, 3199, 3019, 2850, 2690, 2539, 2397, 2262, 2135 };
static const UBYTE roots[8] = { 0, 0, 8, 10, 0, 3, 8, 7 };       /* Am Am F G Am C F E */
static const UBYTE thirds[8] = { 3, 3, 4, 4, 3, 4, 4, 4 };
static const UBYTE bassLine[17] = "a.ab.a.ba.ab.acb";            /* a root, b octave, c fifth */
static const UBYTE drumLine[17] = "k.h.s.h.k.hks.hh";
static const UBYTE melody[8][17] = {
    "a...c...E...d.c.", "b...a...e.......", "f...a...c...d.c.", "b...d...g.a.b...",
    "c...E...A...G.E.", "G...E...c...d.E.", "F...E...d...c.a.", "h...b...E...-..."
};

static UWORD period(UBYTE note) { return periods[note % 12] >> (note / 12); }

static UBYTE noteOf(UBYTE c)
{
    static const char names[] = "efghabcdEFGHABCD";
    static const UBYTE notes[] = { 31, 32, 34, 35, 36, 38, 39, 41, 43, 44, 46, 47, 48, 50, 51, 53 };
    UWORD i;
    for (i = 0; names[i]; i++) if (names[i] == c) return notes[i];
    return 0;
}

static void musicOff(void)
{
    UWORD i;
    custom.dmacon = DMAF_AUDIO;
    for (i = 0; i < 4; i++) custom.aud[i].ac_vol = 0;
    audPlaying = FALSE;
}

static void musicOn(void)
{
    custom.aud[0].ac_ptr = (UWORD *)demo->saw;
    custom.aud[0].ac_len = sizeof(demo->saw) / 2;
    custom.aud[0].ac_per = 2015;
    custom.aud[2].ac_ptr = (UWORD *)demo->pulse[2];
    custom.aud[2].ac_len = 8;
    custom.aud[2].ac_per = 1000;
    custom.aud[3].ac_ptr = (UWORD *)demo->pulse[5];
    custom.aud[3].ac_len = 8;
    custom.aud[3].ac_per = 500;
    custom.adkcon = 0xFF;          /* no channel modulates another */
    custom.dmacon = DMAF_SETCLR | DMAF_AUD0 | DMAF_AUD2 | DMAF_AUD3;
    drumPhase = 0;
    audPlaying = TRUE;
}

static void songNextStep(void)
{
    UBYTE root = roots[songBar], c;

    c = bassLine[songStep];
    if (c != '.') {
        UBYTE n = root + (c == 'b' ? 12 : c == 'c' ? 7 : 0);
        custom.aud[0].ac_per = period(n) / 2;   /* its wave is twice as long */
        custom.aud[0].ac_vol = 44;
    }
    if (songPart || songBar >= 4) {
        drum = drumLine[songStep];
        if (drum != '.') { custom.dmacon = DMAF_AUD1; drumPhase = 1; }
        if (drum == 'k') kickLevel = 15;
    }
    if (!(songStep & 1)) arpVol = songStep & 2 ? 14 : 26;
    if (songPart == 1) {
        c = melody[songBar][songStep];
        if (c == '-') leadNote = 0;
        else if (c != '.') { leadNote = noteOf(c); leadVol = 40; }
    } else if (songPart == 2) {
        static const UBYTE run[8] = { 0, 1, 2, 3, 2, 3, 1, 2 };
        UBYTE k = run[(songStep + songBar) & 7];
        leadNote = root + 36 + (k == 1 ? thirds[songBar] : k == 2 ? 7 : k == 3 ? 12 : 0);
        if (leadNote > 52) leadNote -= 12;
        leadVol = 34;
    } else {
        leadNote = 0;
    }
    if (++songStep == 16) {
        songStep = 0;
        if (++songBar == 8) { songBar = 0; if (++songPart == 3) songPart = 0; }
    }
}

/* Once a frame, in the vertical blank. */
static void playMusic(void)
{
    static const UBYTE arp[4] = { 0, 1, 2, 3 };
    volatile struct AudChannel *ch;
    UBYTE bar = songBar, k;

    if (demoMusic != audPlaying) { if (demoMusic) musicOn(); else musicOff(); }
    if (!audPlaying) return;
    songTime++;

    /* A drum needs its channel stopped for a while before it starts again. */
    ch = &custom.aud[1];
    if (drumPhase == 1) {
        if (drum == 'k') { ch->ac_ptr = (UWORD *)demo->kick; ch->ac_len = sizeof(demo->kick) / 2; ch->ac_per = 428; ch->ac_vol = 60; }
        else if (drum == 's') { ch->ac_ptr = (UWORD *)demo->snare; ch->ac_len = sizeof(demo->snare) / 2; ch->ac_per = 260; ch->ac_vol = 44; }
        else { ch->ac_ptr = (UWORD *)demo->hat; ch->ac_len = sizeof(demo->hat) / 2; ch->ac_per = 170; ch->ac_vol = 22; }
        custom.dmacon = DMAF_SETCLR | DMAF_AUD1;
        drumPhase = 2;
    } else if (drumPhase == 2) {
        ch->ac_ptr = demo->silence;
        ch->ac_len = 1;
        drumPhase = 0;
    }

    if (!songTick) {
        songNextStep();
        songTick = demoPal ? 6 : 7;
    }
    songTick--;

    k = arp[songTime & 3];
    ch = &custom.aud[2];
    ch->ac_per = period(roots[bar] + 24 + (k == 1 ? thirds[bar] : k == 2 ? 7 : k == 3 ? 12 : 0));
    ch->ac_vol = arpVol;
    if (arpVol > 4) arpVol--;

    ch = &custom.aud[3];
    if (leadNote) {
        ch->ac_per = period(leadNote) + (SIN(songTime * 11) >> 7);
        k = songTime >> 3 & 15;
        ch->ac_ptr = (UWORD *)demo->pulse[k < 8 ? k : 15 - k];
        if (leadVol > 14 && (songTime & 1)) leadVol--;
    } else if (leadVol) {
        leadVol--;
    }
    ch->ac_vol = leadVol;
}

static void makeSounds(void)
{
    ULONG noise = 0x2A6D365B, phase = 0;
    UWORD i, k;

    for (k = 0; k < 8; k++)
        for (i = 0; i < 16; i++) demo->pulse[k][i] = i <= k ? 90 : -90;
    for (i = 0; i < 32; i++) demo->saw[i] = 100 - i * 200 / 31;
    for (i = 0; i < sizeof(demo->kick); i++) {
        phase += 1500 - (i < 700 ? i * 3 / 2 : 1050);
        demo->kick[i] = (SIN(phase >> 8) >> 1) * (WORD)(sizeof(demo->kick) - i) / (WORD)(sizeof(demo->kick) + 16);
    }
    for (i = 0; i < sizeof(demo->snare); i++) {
        WORD v;
        noise = noise << 1 ^ ((LONG)noise < 0 ? 0x04C11DB7 : 0);
        v = (WORD)(BYTE)(noise >> 8) * 3 / 4 + (SIN(i * 4) >> 3);
        demo->snare[i] = v * (LONG)(sizeof(demo->snare) - i) / (LONG)sizeof(demo->snare);
        if (i < sizeof(demo->hat)) demo->hat[i] = (WORD)(BYTE)(noise >> 12) * (WORD)(sizeof(demo->hat) - i) / (WORD)sizeof(demo->hat);
    }
    songBar = songPart = songStep = songTick = arpVol = leadNote = leadVol = kickLevel = 0;
}

/* Without the sound channels, the screen just stays silent. */
static void openAudio(void)
{
    static UBYTE all[] = { 15 };

    audPort = makePort();
    audReq = makeReq(audPort, sizeof(*audReq));
    if (!audReq) return;
    audReq->ioa_Request.io_Message.mn_Node.ln_Pri = 127;
    audReq->ioa_Data = all;
    audReq->ioa_Length = sizeof(all);
    audOpen = !OpenDevice((STRPTR)AUDIONAME, 0, (struct IORequest *)audReq, 0);
}

static void closeAudio(void)
{
    if (audOpen) { musicOff(); CloseDevice((struct IORequest *)audReq); }
    audOpen = FALSE;
    if (audReq) FreeMem(audReq, sizeof(*audReq));
    audReq = NULL;
    dropPort(audPort);
    audPort = NULL;
}

/* ---- scroller ---- */

static const char scrollText[] =
    "AMIRCD IS RUNNING ... YOU CAN TAKE THIS DISK OUT NOW, EVERYTHING IS IN MEMORY ...   "
    "ON YOUR COMPUTER TRY  AMIRC GUI  OR  AMIRC TUI  ...   "
    "AMIRC ADF READ  COPIES THE FLOPPY IN DF0: TO A FILE,  AMIRC ADF WRITE  PUTS ONE BACK ...   "
    "AMIRC ROM  SAVES YOUR KICKSTART ...   "
    "NO SAMPLES, NO PICTURES: ALL YOU SEE AND HEAR WAS CALCULATED WHILE BOOTING ...   "
    "GREETINGS TO EVERYBODY WHO STILL OWNS A SERIAL CABLE ...          ";

static UWORD scrollPos, scrollSlot, scrollNext;

static void scroll(void)
{
    ULONG at;

    scrollPos += 2;
    if (scrollPos == 16) {
        const UBYTE *g;
        UBYTE *to;
        UWORD y;

        scrollPos = 0;
        /* The place that just left on the left is the next one on the right. */
        g = demoFont[scrollText[scrollNext] - 32];
        if (!scrollText[++scrollNext]) scrollNext = 0;
        to = demo->scroll + 2 * scrollSlot;
        for (y = 0; y < 8; y++) {
            UWORD wide = 0, b;
            UBYTE v = *g++;
            for (b = 0; b < 8; b++) { wide <<= 2; if (v & 0x80) wide |= 3; v <<= 1; }
            for (b = 0; b < 2; b++) {
                *(UWORD *)to = *(UWORD *)(to + 2 * SCROLL_CHARS) = wide;
                to += SCROLL_ROW;
            }
        }
        if (++scrollSlot == SCROLL_CHARS) scrollSlot = 0;
    }
    at = (ULONG)(demo->scroll + 2 * scrollSlot);
    copScroll[0] = at >> 16;
    copScroll[2] = at;
    copScroll[4] = (15 - scrollPos) * 0x11;
}

/* ---- vertical blank ---- */

void demoVBlank(void) __attribute__((used));
void demoVBlank(void)
{
    if (IntuitionBase->FirstScreen == demoScreen) {
        custom.cop1lc = (ULONG)demo->cop;
        demoShown = TRUE;
    } else if (demoShown) {
        custom.cop1lc = (ULONG)GfxBase->copinit;
        demoShown = FALSE;
    }
    if (demoShown) scroll();
    if (audOpen) playMusic();
    if (demoBusy) demoBusy--;
    demoFrame++;
    Signal(&demoTask, SIGBREAKF_CTRL_F);
}

/* The other servers in the chain want these values. */
extern void demoVBlankEntry(void);
__asm__(
    "	.text\n"
    "	.balign 2\n"
    "	.globl _demoVBlankEntry\n"
    "_demoVBlankEntry:\n"
    "	jsr	_demoVBlank\n"
    "	lea	0xDFF000,%a0\n"
    "	moveq	#0,%d0\n"
    "	rts\n");

/* ---- the task with the effects ---- */

static WORD ballPos[BALLS][3];     /* times 16, on their way to the next shape */
static UBYTE ballOrder[BALLS];
static struct { WORD x, y, speed; } stars[STARS];

static void shapePoint(UWORD shape, UWORD i, WORD *p)
{
    static const BYTE cube[BALLS][3] = {
        { -1, -1, -1 }, { 0, -1, -1 }, { 1, -1, -1 }, { -1, 0, -1 }, { 1, 0, -1 }, { -1, 1, -1 }, { 0, 1, -1 }, { 1, 1, -1 },
        { -1, -1, 0 }, { 1, -1, 0 }, { -1, 1, 0 }, { 1, 1, 0 },
        { -1, -1, 1 }, { 0, -1, 1 }, { 1, -1, 1 }, { -1, 0, 1 }, { 1, 0, 1 }, { -1, 1, 1 }, { 0, 1, 1 }, { 1, 1, 1 }
    };
    WORD a;

    switch (shape) {
    case 0:
        p[0] = cube[i][0] * 24; p[1] = cube[i][1] * 20; p[2] = cube[i][2] * 24;
        break;
    case 1:                        /* two strands */
        a = (i >> 1) * 26 + (i & 1) * 128;
        p[0] = (i >> 1) * 20 - 90; p[1] = SIN(a) / 11; p[2] = COS(a) / 11;
        break;
    case 2:                        /* a crown */
        a = i * 256 / BALLS;
        p[0] = COS(a) / 5; p[1] = i & 1 ? 14 : -14; p[2] = SIN(a) / 5;
        break;
    case 3:                        /* a flag */
        p[0] = (i % 5) * 26 - 52; p[1] = (i / 5) * 15 - 22; p[2] = SIN((i % 5) * 45) / 14;
        break;
    default:                       /* a spiral */
        a = i * 32;
        p[0] = (LONG)COS(a) * (10 + 3 * i) / 256; p[1] = i * 3 - 28; p[2] = (LONG)SIN(a) * (10 + 3 * i) / 256;
    }
}

/* Early Agnus chips need a moment before the bit is right. */
static void waitBlit(void) { (void)custom.dmaconr; while (custom.dmaconr & DMAF_BLTDONE) ; }

static void drawBalls(UBYTE *to, UWORD t)
{
    static WORD at[BALLS][3];
    WORD ys = SIN(t * 2), yc = COS(t * 2), tilt = SIN(t) / 6, xs = SIN(tilt), xc = COS(tilt);
    WORD midX = 152 + SIN(t + t / 2) * 3 / 16;
    UWORD i, k, shape = t / SHAPE_FRAMES % SHAPES;

    for (i = 0; i < BALLS; i++) {
        WORD goal[3], x, y, z, w, far;
        shapePoint(shape, i, goal);
        for (k = 0; k < 3; k++) ballPos[i][k] += (goal[k] * 16 - ballPos[i][k]) >> 4;
        x = ballPos[i][0] >> 4;
        y = ballPos[i][1] >> 4;
        z = ballPos[i][2] >> 4;
        w = ((LONG)x * yc - (LONG)z * ys) >> 8;
        z = ((LONG)x * ys + (LONG)z * yc) >> 8;
        x = w;
        w = ((LONG)y * xc - (LONG)z * xs) >> 8;
        z = ((LONG)y * xs + (LONG)z * xc) >> 8;
        far = 400 + z;
        x = midX + (LONG)x * 400 / far;
        y = (BALLS_LINES - 16) / 2 + (LONG)w * 400 / far;
        at[i][0] = x < 0 ? 0 : x > 303 ? 303 : x;
        at[i][1] = y < 0 ? 0 : y > BALLS_LINES - 16 ? BALLS_LINES - 16 : y;
        at[i][2] = z;
    }
    /* Far ones first; the order hardly changes from one picture to the next. */
    for (i = 1; i < BALLS; i++) {
        UBYTE b = ballOrder[i];
        for (k = i; k && at[ballOrder[k - 1]][2] < at[b][2]; k--) ballOrder[k] = ballOrder[k - 1];
        ballOrder[k] = b;
    }

    OwnBlitter();
    waitBlit();
    custom.bltcon0 = 0x0100;       /* clear */
    custom.bltcon1 = 0;
    custom.bltdmod = 0;
    custom.bltdpt = to;
    custom.bltsize = (3 * BALLS_LINES) << 6 | DEMO_ROW / 2;
    waitBlit();
    for (i = 0; i < STARS; i++) {
        UBYTE *p, bit;
        stars[i].x -= stars[i].speed;
        if (stars[i].x < 0) stars[i].x += 320;
        p = to + stars[i].y * BALLS_ROW + (stars[i].x >> 3);
        bit = 0x80 >> (stars[i].x & 7);
        p[0] |= bit;
        if (stars[i].speed > 1) p[DEMO_ROW] |= bit;
        if (stars[i].speed > 2) p[2 * DEMO_ROW] |= bit;
    }
    custom.bltafwm = custom.bltalwm = 0xFFFF;
    custom.bltamod = custom.bltbmod = 0;
    custom.bltcmod = custom.bltdmod = DEMO_ROW - 4;
    for (i = 0; i < BALLS; i++) {
        const WORD *p = at[ballOrder[i]];
        UBYTE *d = to + p[1] * BALLS_ROW + (p[0] >> 4) * 2;
        UWORD shift = (p[0] & 15) << 12;

        waitBlit();
        custom.bltcon0 = shift | 0x0FCA;   /* the ball where its mask is set */
        custom.bltcon1 = shift;
        custom.bltapt = demo->ballMask;
        custom.bltbpt = demo->ball;
        custom.bltcpt = d;
        custom.bltdpt = d;
        custom.bltsize = 48 << 6 | 2;
    }
    waitBlit();
    DisownBlitter();
}

/* A colour of the rainbow, from 0 to 95. */
static UWORD rainbow(UWORD i)
{
    UWORD up = i & 15, down = 15 - up;
    switch (i >> 4) {
    case 0: return 0xF00 | up << 4;
    case 1: return 0x0F0 | down << 8;
    case 2: return 0x0F0 | up;
    case 3: return 0x00F | down << 4;
    case 4: return 0x00F | up << 8;
    }
    return 0xF00 | down;
}

static void colours(UWORD t)
{
    static UWORD back[PANEL_Y - 2], hue[96];
    static const UBYTE ramp[14] = { 2, 4, 6, 8, 10, 12, 14, 14, 12, 10, 8, 6, 4, 2 };
    UWORD i, k, h = t * 2 % 96, *c;

    if (!hue[0]) for (i = 0; i < 96; i++) hue[i] = rainbow(i);
    for (i = 0; i < PANEL_Y - 2; i++) back[i] = i / 22;
    for (k = 0; k < 3; k++) {
        UWORD y = 58 + ((SIN(t * (k + 2) / 2 + k * 85) * 29) >> 7);
        for (i = 0; i < 14; i++) {
            UWORD v = ramp[i];
            back[y + i] = k == 0 ? v / 2 << 8 | v : k == 1 ? v / 2 << 4 | v : v / 3 << 8 | v / 3 << 4 | v;
        }
    }
    for (i = 0, c = copLogo; i < LOGO_LINES; i++, c += 8) {
        c[3] = back[i];
        c[5] = hue[h];
        if (++h == 96) h = 0;
        c[7] = (UWORD)(8 + ((SIN(t * 3 + i * 5) * 7) >> 8)) * 0x11;
    }
    for (i = BALLS_Y, c = copBalls; i < BALLS_Y + BALLS_LINES; i++, c += 4) c[3] = back[i];
    k = kickLevel;
    if (k) kickLevel = k - 1;
    *copFlash[0] = *copFlash[1] = 0x048 + k * 0x100 + (k >> 1) * 0x11;
}

static void showBalls(const UBYTE *b)
{
    UWORD k;
    for (k = 0; k < 3; k++, b += DEMO_ROW) {
        copBallPtr[4 * k] = (ULONG)b >> 16;
        copBallPtr[4 * k + 2] = (ULONG)b;
    }
}

static void demoMain(void)
{
    UWORD drawn = 1, t = 0;
    BOOL ready = FALSE;

    for (;;) {
        Wait(SIGBREAKF_CTRL_F);
        if (demoQuit) break;
        if (ready) { showBalls(demo->balls[drawn]); drawn ^= 1; ready = FALSE; }
        if (!demoShown || !demoEffects) continue;
        /* A quarter of the pictures leaves the processor to the transfer. */
        if (demoBusy && (demoFrame & 3)) continue;
        t++;
        colours(t);
        drawBalls(demo->balls[drawn], t);
        ready = TRUE;
    }
    /* Its memory must stay until it is really gone; see closeDemo(). */
    Forbid();
    demoEnded = TRUE;
}

/* ---- the picture ---- */

static UWORD *cop;

static void copMove(UWORD reg, UWORD value) { *cop++ = reg; *cop++ = value; }

static void copWait(UWORD y)
{
    static BOOL late;
    if (y < 256) late = FALSE;
    else if (!late) { *cop++ = 0xFFDF; *cop++ = 0xFFFE; late = TRUE; }
    *cop++ = (y & 255) << 8 | 1;
    *cop++ = 0xFFFE;
}

static void copPlanes(const UBYTE *first, UWORD step, UWORD count)
{
    UWORD i;
    for (i = 0; i < count; i++, first += step) {
        copMove(0xE0 + 4 * i, (ULONG)first >> 16);
        copMove(0xE2 + 4 * i, (ULONG)first);
    }
}

/* AmigaOS can be wrong about the video standard, so watch the beam. */
static void measureBeam(void)
{
    UWORD last = 0, most = 0, frames = 0;

    while (frames < 3) {
        UWORD high = custom.vposr & 1, y = custom.vhposr >> 8;
        if ((custom.vposr & 1) != high) continue;
        y |= high << 8;
        if (y < last) frames++;
        if (y > most) most = y;
        last = y;
    }
    demoPal = most > 280;
}

static void makeCopper(void)
{
    static const UWORD ballColours[7] = { 0x300, 0x611, 0x922, 0xC43, 0xE74, 0xFA8, 0xFFE };
    UWORD top = demoPal ? 72 : 44, i;

    cop = demo->cop;
    copMove(0x1FC, 0);             /* FMODE and BPLCON3 only exist on newer chips */
    copMove(0x106, 0x0C00);
    copMove(0x100, 0x0200);        /* BPLCON0: no planes */
    copMove(0x104, 0);
    copMove(0x08E, top << 8 | 0x81);
    copMove(0x090, (UWORD)((top + DEMO_LINES) << 8) | 0xC1);
    copMove(0x092, 0x30);          /* a word early, to shift every line */
    copMove(0x094, 0xD0);
    copMove(0x108, -2);
    copMove(0x10A, -2);
    for (i = 0; i < 8; i++) {
        copMove(0x120 + 4 * i, (ULONG)demo->noSprite >> 16);
        copMove(0x122 + 4 * i, (ULONG)demo->noSprite);
    }
    copPlanes(demo->plane[0] - 2, sizeof(demo->plane[0]), 2);
    copMove(0x180, 0);
    copMove(0x184, 0x002);         /* the shadow of the logo */
    copWait(top);
    copMove(0x100, 0x2200);
    copLogo = cop;
    for (i = 0; i < LOGO_LINES; i++) {
        copWait(top + i);
        copMove(0x180, 0);
        copMove(0x182, 0xFFF);
        copMove(0x102, 0);
    }

    copWait(top + LOGO_LINES);
    copMove(0x100, 0x0200);
    copMove(0x102, 0);
    copMove(0x092, 0x38);
    copMove(0x108, BALLS_ROW - DEMO_ROW);
    copMove(0x10A, BALLS_ROW - DEMO_ROW);
    copBallPtr = cop + 1;
    copPlanes(demo->balls[0], DEMO_ROW, 3);
    copWait(top + LOGO_LINES + 1);
    for (i = 0; i < 7; i++) copMove(0x182 + 2 * i, ballColours[i]);
    copWait(top + BALLS_Y);
    copMove(0x100, 0x3200);
    copBalls = cop;
    for (i = 0; i < BALLS_LINES; i++) { copWait(top + BALLS_Y + i); copMove(0x180, 0); }

    copWait(top + BALLS_Y + BALLS_LINES);
    copMove(0x100, 0x0200);
    copFlash[0] = cop + 1;
    copMove(0x180, 0);
    copMove(0x108, 0);
    copMove(0x10A, 0);
    copPlanes(demo->plane[0] + PANEL_Y * DEMO_ROW, sizeof(demo->plane[0]), 2);
    copMove(0x182, 0xCEF);
    copWait(top + PANEL_Y - 1);
    copMove(0x180, 0x013);
    copWait(top + PANEL_Y);
    copMove(0x100, 0x2200);
    copWait(top + GRID_Y - 1);
    copMove(0x182, 0x3D5);         /* copied */
    copMove(0x184, 0x146);         /* not yet */
    copMove(0x186, 0xF32);         /* damaged */
    copWait(top + GRID_Y + 12);
    copMove(0x182, 0x8AC);

    copWait(top + SCROLL_Y - 1);
    copMove(0x100, 0x0200);
    copFlash[1] = cop + 1;
    copMove(0x180, 0);
    copMove(0x092, 0x30);
    copMove(0x108, SCROLL_ROW - 42);
    copScroll = cop + 1;
    copPlanes(demo->scroll, 0, 1);
    copMove(0x102, 0);
    copWait(top + SCROLL_Y);
    copMove(0x180, 0x001);
    copMove(0x100, 0x1200);
    for (i = 0; i < 16; i++) {
        UWORD v = i < 8 ? 8 + i : 23 - i;
        copWait(top + SCROLL_Y + i);
        copMove(0x182, v << 8 | (v - 3) << 4 | (i < 8 ? 15 - i : i - 6) >> 1);
    }
    copWait(top + DEMO_LINES);
    copMove(0x100, 0x0200);
    copMove(0x180, 0);
    *cop++ = 0xFFFF;
    *cop++ = 0xFFFE;
}

static void drawLogo(void)
{
    static const char *const art[7] = {
        " ####  #   ## #### ####   #### ####  ",
        "##  ## ## ###  ##  ## ## ##    ## ## ",
        "##  ## ######  ##  ## ## ##    ## ## ",
        "###### ## # #  ##  ####  ##    ## ## ",
        "##  ## ##   #  ##  ## ## ##    ## ## ",
        "##  ## ##   #  ##  ## ## ##    ## ## ",
        "##  ## ##   # #### ## ##  #### ####  "
    };
    static const UBYTE cut[6] = { 0x1F, 0x7F, 0xFF, 0xFF, 0x7F, 0x1F };
    UBYTE *face = demo->plane[0], *dark = demo->plane[1];
    WORD x, y;
    UWORD i;

    for (y = 0; y < 7; y++)
        for (x = 0; x < 37; x++) {
            UBYTE *p = face + y * 6 * DEMO_ROW + x + 1;
            BOOL up = y && art[y - 1][x] == '#', down = y < 6 && art[y + 1][x] == '#';
            BOOL left = x && art[y][x - 1] == '#', right = x < 36 && art[y][x + 1] == '#';

            if (art[y][x] != '#') continue;
            for (i = 0; i < 6; i++, p += DEMO_ROW) {
                UBYTE v = 0xFF, c = cut[i], r = 0, b;
                BOOL open = i < 3 ? !up : !down;
                for (b = 0; b < 8; b++) if (c & 1 << b) r |= 0x80 >> b;
                if (open && !left) v &= c;
                if (open && !right) v &= r;
                *p = v;
            }
        }
    /* The shadow lies two pixels to the right and below. */
    for (i = 2 * DEMO_ROW; i < LOGO_LINES * DEMO_ROW; i++) {
        const UBYTE *f = face + i - 2 * DEMO_ROW;
        dark[i] = (f[0] >> 2 | (i % DEMO_ROW ? f[-1] << 6 : 0)) & ~face[i];
    }
}

static void makeBall(void)
{
    WORD x, y, s;
    UWORD p;

    for (y = 0; y < 16; y++)
        for (x = 0; x < 16; x++) {
            WORD dx = 2 * x - 15, dy = 2 * y - 15, lx = dx + 5, ly = dy + 6;
            if (dx * dx + dy * dy > 236) continue;
            s = 7 - (lx * lx + ly * ly + ((x ^ y) & 1 ? 40 : 0)) / 68;
            if (s < 1) s = 1;
            for (p = 0; p < 3; p++) {
                UWORD i = (3 * y + p) * 2;     /* the second word stays empty */
                demo->ballMask[i] |= 0x8000 >> x;
                if (s & 1 << p) demo->ball[i] |= 0x8000 >> x;
            }
        }
}

static void makeSine(void)
{
    WORD i;
    for (i = 0; i < 128; i++) {
        LONG p = (LONG)i * (128 - i) / 16;     /* a parabola, bent into shape */
        sine[i] = (p * 199 + p * p / 256 * 57) / 256;
        sine[i + 128] = -sine[i];
    }
}

static BOOL readFont(void)
{
    static struct TextAttr topaz = { (STRPTR)"topaz.font", 8, FS_NORMAL, FPF_ROMFONT };
    struct TextFont *f = OpenFont(&topaz);
    UWORD c, x, y;

    if (!f) return FALSE;
    for (c = 32; c < 128; c++) {
        ULONG loc;
        if (c < f->tf_LoChar || c > f->tf_HiChar) continue;
        loc = ((ULONG *)f->tf_CharLoc)[c - f->tf_LoChar];
        for (y = 0; y < 8 && y < f->tf_YSize; y++) {
            const UBYTE *row = (UBYTE *)f->tf_CharData + y * f->tf_Modulo;
            UBYTE v = 0;
            for (x = 0; x < 8 && x < (UWORD)loc; x++) {
                UWORD at = (loc >> 16) + x;
                if (row[at >> 3] & 0x80 >> (at & 7)) v |= 0x80 >> x;
            }
            demoFont[c - 32][y] = v;
        }
    }
    CloseFont(f);
    return TRUE;
}

/* ---- status ---- */

static UBYTE demoLines[4 * DEMO_ROW];   /* what the screen shows */

/* Shows what add() collected. */
static void demoText(UWORD n, UWORD y)
{
    UBYTE *to = demo->plane[0] + y * DEMO_ROW;
    UWORD x, k;

    for (x = 0; x < DEMO_ROW; x++) {
        UBYTE c = x < lineLen ? line[x] : ' ';
        const UBYTE *g;
        UBYTE *p = to + x;
        if (demoLines[n * DEMO_ROW + x] == c) continue;
        demoLines[n * DEMO_ROW + x] = c;
        g = demoFont[(c >= 32 && c < 128 ? c : '?') - 32];
        for (k = 0; k < 8; k++, p += DEMO_ROW) *p = *g++;
    }
    lineLen = 0;
}

static void demoDrive(void)
{
    if (!demo) return;
    add(" DISK  ");
    if (floppyOpen) {
        add(floppyWritable ? "WRITING DF" : "READING DF"); addNum(floppyUnit);
        add(": CYLINDER "); addNum(floppyAt >> 1);
        add(floppyAt & 1 ? " SIDE 1" : " SIDE 0");
    } else if (jobState == 1) {
        add("RUNNING A COMMAND");
    } else {
        add("READY, CHANGE DISKS AS YOU LIKE");
    }
    demoText(2, 151);
}

static void demoStatus(void)
{
    if (!demo) return;
    add(" LINK  ");
    add(requests && now() - lastRequest < 15 ? "CONNECTED, " : "WAITING FOR A COMPUTER, ");
    addNum(curBaud); add(" BAUD");
    demoText(0, 133);
    add(" DATA  "); addNum(rxTotal >> 10); add(" KB IN, "); addNum(txSum >> 10); add(" KB OUT");
    if (damaged) { add(", "); addNum(damaged); add(" BAD"); }
    demoText(1, 142);
    demoDrive();
    add(demoMusic ? " M MUSIC OFF" : " M MUSIC ON ");
    add(demoEffects ? "  E EFFECTS OFF" : "  E EFFECTS ON ");
    add("  ESC WINDOW");
    demoText(3, 174);
}

/* The grid has a column for every cylinder and a row for every side. */
static void demoCell(UWORD track, UBYTE state)
{
    UBYTE *p, mask;
    UWORD k;

    if (!demo || track >= 160) return;
    p = demo->plane[0] + (GRID_Y + (track & 1 ? 6 : 0)) * DEMO_ROW + (track >> 2);
    mask = track & 2 ? 0x0E : 0xE0;
    for (k = 0; k < 5; k++, p += DEMO_ROW) {
        UBYTE *q = p + sizeof(demo->plane[0]);
        if (state & 1) *p |= mask; else *p &= ~mask;
        if (state & 2) *q |= mask; else *q &= ~mask;
    }
}

static void demoTrack(ULONG first, BOOL good)
{
    if (!demo) return;
    floppyAt = first / floppyTrack;
    demoCell(floppyAt, good ? CELL_DONE : CELL_BAD);
    demoDrive();
}

static void demoClearGrid(void)
{
    UWORD i;
    for (i = 0; i < 160; i++) demoCell(i, CELL_EMPTY);
}

/* ---- open and close ---- */

static void closeDemo(void)
{
    if (!demo) return;
    if (demoInt.is_Code) {
        RemIntServer(INTB_VERTB, &demoInt);
        demoInt.is_Code = NULL;
        if (demoShown) custom.cop1lc = (ULONG)GfxBase->copinit;
        demoShown = FALSE;
        demoQuit = TRUE;
        Signal(&demoTask, SIGBREAKF_CTRL_F);
        while (!demoEnded) Delay(1);
    }
    closeAudio();
    if (demoWindow) CloseWindow(demoWindow);
    demoWindow = NULL;
    if (demoScreen) CloseScreen(demoScreen);
    demoScreen = NULL;
    FreeMem(demo, sizeof(*demo));
    demo = NULL;
}

static BOOL openDemo(void)
{
    static struct NewScreen ns;
    static struct NewWindow nw;
    static const UWORD plain[4] = { 0x013, 0xCEF, 0x146, 0xF32 };
    UWORD i, seed = 12345;

    if (demo) { ScreenToFront(demoScreen); ActivateWindow(demoWindow); return TRUE; }
    if (!IntuitionBase || !GfxBase || !readFont()) return FALSE;
    demo = AllocMem(sizeof(*demo), MEMF_CHIP | MEMF_PUBLIC | MEMF_CLEAR);
    if (!demo) return FALSE;

    InitBitMap(&demoBitMap, 2, 8 * DEMO_ROW, DEMO_LINES);
    demoBitMap.Planes[0] = demo->plane[0];
    demoBitMap.Planes[1] = demo->plane[1];
    ns.Width = 8 * DEMO_ROW;
    ns.Height = DEMO_LINES;
    ns.Depth = 2;
    ns.BlockPen = 1;
    ns.Type = CUSTOMSCREEN | CUSTOMBITMAP | SCREENQUIET;
    ns.DefaultTitle = (UBYTE *)"amircd";
    ns.CustomBitMap = &demoBitMap;
    demoScreen = OpenScreen(&ns);
    if (!demoScreen) { closeDemo(); return FALSE; }
    LoadRGB4(&demoScreen->ViewPort, (UWORD *)plain, 4);
    ShowTitle(demoScreen, FALSE);
    nw.Width = 8 * DEMO_ROW;
    nw.Height = DEMO_LINES;
    nw.DetailPen = nw.BlockPen = -1;
    nw.IDCMPFlags = VANILLAKEY;
    nw.Flags = BACKDROP | BORDERLESS | ACTIVATE | RMBTRAP | SMART_REFRESH | NOCAREREFRESH;
    nw.Screen = demoScreen;
    nw.Type = CUSTOMSCREEN;
    demoWindow = OpenWindow(&nw);
    if (!demoWindow) { closeDemo(); return FALSE; }

    makeSine();
    makeBall();
    makeSounds();
    measureBeam();
    makeCopper();
    /* Opening the window may have drawn something. */
    for (i = 0; i < sizeof(demo->plane[0]); i++) demo->plane[0][i] = demo->plane[1][i] = 0;
    drawLogo();
    for (i = 0; i < sizeof(demoLines); i++) demoLines[i] = ' ';
    lineLen = 0;
    add("     THE EFFECTS AND THE SCROLLER");
    demoText(0, 76);
    add("     ONLY SHOW ON THE AMIGA ITSELF");
    demoText(1, 88);
    for (i = 0; i < sizeof(demoLines); i++) demoLines[i] = ' ';
    demoClearGrid();
    demoStatus();
    for (i = 0; i < BALLS; i++) {
        ballOrder[i] = i;
        ballPos[i][0] = ballPos[i][1] = ballPos[i][2] = 0;
    }
    for (i = 0; i < STARS; i++) {
        seed = seed * 25173 + 13849;
        stars[i].x = (seed >> 4) % 320;
        stars[i].y = i * BALLS_LINES / STARS;
        stars[i].speed = 1 + i % 3;
    }
    scrollPos = scrollSlot = scrollNext = 0;
    demoFrame = demoBusy = 0;
    openAudio();

    demoQuit = demoEnded = demoShown = FALSE;
    demoTask.tc_Node.ln_Type = NT_TASK;
    demoTask.tc_Node.ln_Pri = -1;
    demoTask.tc_Node.ln_Name = (char *)"amircd effects";
    demoTask.tc_SPLower = demoStack;
    demoTask.tc_SPUpper = demoStack + sizeof(demoStack) / 4;
    demoTask.tc_SPReg = demoTask.tc_SPUpper;
    demoTask.tc_MemEntry.lh_Head = (struct Node *)&demoTask.tc_MemEntry.lh_Tail;
    demoTask.tc_MemEntry.lh_Tail = NULL;
    demoTask.tc_MemEntry.lh_TailPred = (struct Node *)&demoTask.tc_MemEntry.lh_Head;
    demoTask.tc_SigRecvd = 0;
    AddTask(&demoTask, (APTR)demoMain, NULL);
    demoInt.is_Node.ln_Type = NT_INTERRUPT;
    demoInt.is_Node.ln_Name = (char *)"amircd";
    demoInt.is_Code = (void (*)())demoVBlankEntry;
    AddIntServer(INTB_VERTB, &demoInt);
    startTick();
    return TRUE;
}

static void demoInput(void)
{
    struct IntuiMessage *m;
    BOOL leave = FALSE, changed = FALSE;

    while (demoWindow && (m = (struct IntuiMessage *)GetMsg(demoWindow->UserPort))) {
        if (m->Class == VANILLAKEY) {
            if ((m->Code | 32) == 'm') demoMusic = !demoMusic;
            if ((m->Code | 32) == 'e') demoEffects = !demoEffects;
            if (m->Code == 27) leave = TRUE;
            changed = TRUE;
        }
        ReplyMsg((struct Message *)m);
    }
    if (leave) { closeDemo(); openWindow(); }
    if (changed) demoStatus();
}
