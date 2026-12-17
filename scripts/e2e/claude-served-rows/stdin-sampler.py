#!/usr/bin/env python3
"""The witness of the bridge's writes to Claude Code: how many bytes wait unread in Claude Code's
stdin pipe, every millisecond, from a read end of that pipe opened through /proc/<pid>/fd/0 that
reads nothing (FIONREAD alone). It prints one JSON line each time the count changes, with the
time in epoch milliseconds, until Claude Code's process ends. A rise is a write of the bridge's;
where Claude Code reads a line within a millisecond of its write, no rise shows for it.

usage: stdin-sampler.py <claude pid>"""
import fcntl
import json
import os
import struct
import sys
import termios
import time

pid = int(sys.argv[1])
fd = os.open(f"/proc/{pid}/fd/0", os.O_RDONLY | os.O_NONBLOCK)
last = -1
while os.path.exists(f"/proc/{pid}"):
    queued = struct.unpack("i", fcntl.ioctl(fd, termios.FIONREAD, b"\0\0\0\0"))[0]
    if queued != last:
        print(json.dumps({"at": time.time_ns() // 1_000_000, "queued": queued}), flush=True)
        last = queued
    time.sleep(0.001)
