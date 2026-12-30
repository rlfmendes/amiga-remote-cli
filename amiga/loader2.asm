; Second stage of the loader: writes a file and runs a command.
;
; The first stage calls it with its own address in A0 and its size in D0. It
; hands both to a new process, because only that may use AmigaDOS freely. Then
; it reports to the host over the serial port:
;   $C6 no process could be started
;   $C7 the file is being written
;   $C8 error.l  finished; error is an AmigaDOS code, 0 when all went well

        machine 68000

Forbid          equ -132
FreeMem         equ -210
FindTask        equ -294
CloseLibrary    equ -414
OpenLibrary     equ -552
Open            equ -30
Close           equ -36
Write           equ -48
DeleteFile      equ -72
IoErr           equ -132
CreateProc      equ -138
Execute         equ -222
serdatr         equ $18
serdat          equ $30
pr_WindowPtr    equ 184

base:   bra.w   start
        cnop    0,4
size:   dc.l    0                       ; a segment list with one segment
seg:    dc.l    0
        bra.w   process

start:  movem.l d2-d4/a2-a3/a6,-(sp)
        lea     size(pc),a2
        move.l  d0,(a2)
        bsr     opendos
        move.l  d0,a3
        moveq   #0,d0
        move.l  a3,d1
        beq.s   .out
        lea     procname(pc),a0
        move.l  a0,d1
        moveq   #0,d2
        lea     seg(pc),a0
        move.l  a0,d3
        lsr.l   #2,d3
        move.l  #4096,d4
        move.l  a3,a6
        jsr     CreateProc(a6)
        move.l  d0,d2
        move.l  a3,a1
        move.l  4.w,a6
        jsr     CloseLibrary(a6)
        move.l  d2,d0
.out:   tst.l   d0
        bne.s   .ok
        move.b  #$c6,d0
        bsr     put
        moveq   #0,d0
.ok:    movem.l (sp)+,d2-d4/a2-a3/a6
        rts

process:
        move.l  4.w,a6
        suba.l  a1,a1
        jsr     FindTask(a6)
        move.l  d0,a0
        moveq   #-1,d0
        move.l  d0,pr_WindowPtr(a0)     ; no requesters: nobody may be there
        move.b  #$c7,d0
        bsr     put
        bsr     opendos
        move.l  d0,a5
        move.l  a5,a6
        moveq   #122,d7                 ; d7 result
        move.l  a5,d0
        beq     .report

        lea     path(pc),a0
        move.l  a0,d1
        move.l  #1006,d2                ; MODE_NEWFILE
        jsr     Open(a6)
        move.l  d0,d6
        beq.s   .err
        move.l  d6,d1
        lea     contents(pc),a0
        move.l  a0,d2
        move.l  length(pc),d3
        jsr     Write(a6)
        moveq   #0,d7
        cmp.l   length(pc),d0
        beq.s   .close
        jsr     IoErr(a6)
        move.l  d0,d7
        bne.s   .close
        moveq   #103,d7
.close: move.l  d6,d1
        jsr     Close(a6)
        tst.l   d7
        beq.s   .report
        lea     path(pc),a0
        move.l  a0,d1
        jsr     DeleteFile(a6)
        bra.s   .report
.err:   jsr     IoErr(a6)
        move.l  d0,d7
        bne.s   .report
        moveq   #103,d7

.report:
        move.b  #$c8,d0
        bsr     put
        moveq   #3,d5
.next:  rol.l   #8,d7
        move.b  d7,d0
        bsr     put
        dbra    d5,.next
        move.l  a5,d0
        beq.s   .end
        tst.l   d7
        bne.s   .close2
        lea     command(pc),a0
        tst.b   (a0)
        beq.s   .close2

        lea     nil(pc),a0
        move.l  a0,d1
        move.l  #1006,d2
        jsr     Open(a6)
        move.l  d0,d6
        beq.s   .close2
        lea     command(pc),a0
        move.l  a0,d1
        moveq   #0,d2
        move.l  d6,d3
        jsr     Execute(a6)
        move.l  d6,d1
        jsr     Close(a6)
.close2:
        move.l  4.w,a6
        move.l  a5,a1
        jsr     CloseLibrary(a6)

.end:   move.l  4.w,a6
        jsr     Forbid(a6)              ; the memory stays ours until we end
        lea     base(pc),a1
        move.l  size(pc),d0
        jmp     FreeMem(a6)             ; and never come back here

opendos:
        move.l  a6,-(sp)
        move.l  4.w,a6
        lea     dosname(pc),a1
        moveq   #33,d0
        jsr     OpenLibrary(a6)
        move.l  (sp)+,a6
        rts

put:    move.w  $dff000+serdatr,d1
        btst    #13,d1
        beq.s   put
        and.w   #$ff,d0
        or.w    #$100,d0
        move.w  d0,$dff000+serdat
        rts

dosname:  dc.b  'dos.library',0
procname: dc.b  'amirc loader',0
nil:      dc.b  'NIL:',0
        cnop    0,4
; amirc appends the arguments here, see payload() in internal/wack/loader.go.
length:                                 ; long, size of the file
path    equ     length+4                ; 256 bytes
command equ     path+256                ; 384 bytes
contents equ    command+384
