#!/usr/bin/env python3
"""Says which part of a file's stamp changes where nobody writes: device, number, names, size, time of the content, time of the change."""
import collections
import hashlib
import os
import time

FILES = ["/lib64/ld-linux-x86-64.so.2", "/etc/nsswitch.conf", "/etc/localtime", "/etc/passwd", "/usr/bin/cat", "/usr/bin/ls", "/usr/bin/sleep", "/bin/sh"]
PARTS = ("st_dev", "st_ino", "st_nlink", "st_size", "st_mtime_ns", "st_ctime_ns", "st_mode", "st_uid")


def stamp(path):
    there = os.stat(path)
    return tuple(getattr(there, part) for part in PARTS)


def digest(path):
    with open(path, "rb") as file:
        return hashlib.sha256(file.read()).hexdigest()[:12]


print("mounts:")
for line in open("/proc/self/mountinfo"):
    words = line.split()
    at = words.index("-")
    if words[4] in ("/", "/etc", "/lib64", "/usr", "/usr/bin", "/tmp") or words[4].startswith(("/etc/", "/usr/")):
        print("  ", words[4], "from", words[3], words[at + 1], words[at + 2], words[at + 3][:300])
was = {path: stamp(path) for path in FILES}
contents = {path: digest(path) for path in FILES}
began, changes, looks = time.time(), collections.Counter(), 0
for path in FILES:
    print("  ", path, os.path.realpath(path), dict(zip(PARTS, was[path])), contents[path])
print(f"now {time.time_ns()}, watching for 40 s")
while time.time() - began < 40:
    looks += 1
    for path in FILES:
        now = stamp(path)
        if now != was[path]:
            what = {part: (old, new) for part, old, new in zip(PARTS, was[path], now) if old != new}
            changes[path] += 1
            if changes[path] <= 4:
                print(f"   after {time.time() - began:5.1f} s {path}: {what}")
            was[path] = now
    time.sleep(0.02)
print(f"{looks} looks at {len(FILES)} files; changes: {dict(changes)}")
print("contents that are other ones now:", [path for path in FILES if digest(path) != contents[path]])
