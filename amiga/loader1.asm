; First stage of the loader that amirc uses from ROM-Wack.
;
; ROM-Wack takes only a few words a second, so this part is kept tiny. amirc
; stores it on the unused end of the interrupted program's stack, points the
; return address of Debug() at it and resumes. It then runs as that program,
; receives the second stage at full speed, calls it, and returns to where
; Debug() was called from.
;
; It polls the serial port at the 9600 baud that ROM-Wack has set:
;   to host    $C1 ready
;   from host  length.l
;   to host    $C2 send the data, or $C3 not enough memory
;   from host  data, checksum.l
;   to host    $C2 damaged, send the data again, or $C4 good
; $C5 instead of $C1 means that the program must not be interrupted now.
; Some seconds of silence end it, and AmigaOS continues.

        machine 68000

Disable         equ -120
Enable          equ -126
AllocMem        equ -198
FreeMem         equ -210
CacheClearU     equ -636
IDNestCnt       equ $126        ; TDNestCnt is the byte after it
serdatr         equ $18
serdat          equ $30
intreq          equ $9c

start:  subq.l  #4,sp                   ; room for the return address
        movem.l d0-d7/a0-a6,-(sp)
        move.l  orig(pc),60(sp)
        move.l  sp,a2
        move.l  4.w,a6
        lea     $dff000,a5
        suba.l  a4,a4                   ; a4 memory block
        move.b  #$c5,d0
        cmp.w   #-1,IDNestCnt(a6)
        beq.s   .free
        bsr.w   put
        bra.s   leave
.free:  jsr     Disable(a6)
        move.w  #$0800,intreq(a5)       ; forget what the receiver holds
        move.b  #$c1,d0
        bsr.s   put
        bsr.w   getlong
        move.l  d2,d7                   ; d7 length
        move.l  d2,d0
        moveq   #1,d1                   ; MEMF_PUBLIC
        jsr     AllocMem(a6)
        move.l  d0,a4
        tst.l   d0
        bne.s   again
        move.b  #$c3,d0
        bsr.s   put
        bra.s   silent

again:  move.b  #$c2,d0
        bsr.s   put
        move.l  a4,a3
        move.l  d7,d6
        moveq   #0,d5                   ; d5 checksum: rotate left, add byte
.byte:  bsr.s   get
        move.b  d0,(a3)+
        rol.l   #1,d5
        add.l   d0,d5
        subq.l  #1,d6
        bne.s   .byte
        bsr.s   getlong
        cmp.l   d2,d5
        bne.s   again
        move.b  #$c4,d0
        bsr.s   put

        jsr     Enable(a6)
        cmp.w   #37,20(a6)
        blo.s   .old
        jsr     CacheClearU(a6)
.old:   move.l  a4,a0
        move.l  d7,d0
        jsr     (a4)
        tst.l   d0                      ; 0: it did not take its memory over
        beq.s   drop
leave:  movem.l (sp)+,d0-d7/a0-a6
        rts

silent: move.l  a2,sp                   ; forget the subroutines
        jsr     Enable(a6)
        move.l  a4,d0
        beq.s   leave
drop:   move.l  a4,a1
        move.l  d7,d0
        jsr     FreeMem(a6)
        bra.s   leave

put:    move.w  serdatr(a5),d1
        btst    #13,d1                  ; transmit buffer empty
        beq.s   put
        and.w   #$ff,d0
        or.w    #$100,d0                ; stop bit
        move.w  d0,serdat(a5)
        rts

getlong:
        moveq   #3,d3
.next:  bsr.s   get
        lsl.l   #8,d2
        move.b  d0,d2
        dbra    d3,.next
        rts

get:    move.l  #2000000,d4             ; 14 seconds on a 68000
.wait:  move.w  serdatr(a5),d0
        btst    #14,d0                  ; receive buffer full
        bne.s   .got
        subq.l  #1,d4
        bne.s   .wait
        bra.s   silent
.got:   move.w  #$0800,intreq(a5)
        and.l   #$ff,d0
        rts

        cnop    0,2
orig:   dc.l    0                       ; amirc fills this in
