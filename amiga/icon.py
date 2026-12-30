#!/usr/bin/env python3
"""Draws the Workbench icon of amircd and writes it as a C array.

Pens on 2.0: 0 grey, 1 black, 2 white, 3 blue. On 1.3: blue, white, black,
orange. Pixels of a Workbench screen are about twice as high as wide.
"""
import struct
import sys

W, H = 54, 22


def draw(selected):
    px = [[0] * W for _ in range(H)]

    def box(x0, y0, x1, y1, pen):
        for y in range(y0, y1 + 1):
            for x in range(x0, x1 + 1):
                px[y][x] = pen

    # A serial plug seen from the front: plate, two screws, shell, pins.
    box(0, 3, W - 1, 18, 1)
    box(1, 3, W - 2, 17, 2)
    box(3, 4, W - 2, 17, 3 if not selected else 0)
    for x in (4, W - 8):
        box(x, 9, x + 3, 12, 1)
        box(x + 1, 10, x + 2, 11, 2)
    for y in range(6, 16):
        inset = 10 + (y - 6) // 3
        box(inset, y, W - 1 - inset, y, 1)
        if 6 < y < 15:
            box(inset + 2, y, W - 3 - inset, y, 2 if not selected else 3)
    pin = 1 if not selected else 2
    for i in range(5):
        box(14 + i * 6, 8, 15 + i * 6, 9, pin)
    for i in range(4):
        box(17 + i * 6, 12, 18 + i * 6, 13, pin)
    return px


def image(px):
    head = struct.pack(">hhhhhLBBL", 0, 0, W, H, 2, 1, 3, 0, 0)
    data = b""
    for plane in range(2):
        for row in px:
            bits = "".join(str(p >> plane & 1) for p in row).ljust((W + 15) // 16 * 16, "0")
            data += int(bits, 2).to_bytes(len(bits) // 8, "big")
    return head + data


def icon(tool_types):
    gadget = struct.pack(">LhhhhHHHLLLlLHL", 0, 0, 0, W, H + 1, 6, 3, 1, 1, 1, 0, 0, 0, 0, 1)
    out = struct.pack(">HH", 0xE310, 1) + gadget
    # Tool, default tool, tool types, no position, drawer, tool window, stack.
    out += struct.pack(">BBLLLLLLl", 3, 0, 0, 1, 0x80000000, 0x80000000, 0, 0, 8192)
    out += image(draw(False)) + image(draw(True))
    out += struct.pack(">L", 4 * (len(tool_types) + 1))
    for t in tool_types:
        b = t.encode("latin-1") + b"\0"
        out += struct.pack(">L", len(b)) + b
    return out


if __name__ == "__main__":
    data = icon(["BAUD=9600", "(DEVICE=serial.device)", "(UNIT=0)", "(RTSCTS)", "(WINDOW=NO)"])
    print("/* Made by icon.py. */")
    print("static const UBYTE iconFile[%d] = {" % len(data))
    for i in range(0, len(data), 16):
        print("    " + ", ".join("0x%02X" % b for b in data[i:i + 16]) + ",")
    print("};")
    if len(sys.argv) > 1:
        with open(sys.argv[1], "wb") as f:
            f.write(data)
