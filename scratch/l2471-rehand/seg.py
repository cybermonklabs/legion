#!/usr/bin/env python3
# Prints a slice of a pinned Claude Code binary, broken after each ';' '{' '}' so that minified
# code reads line by line, each line prefixed with its byte offset: seg.py <version> <start> <length>
import sys

BIN = '/legion/scratch/tmp/l2471-e6.crbf/tools/claude-'
version, start, length = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
with open(BIN + version, 'rb') as f:
    f.seek(start)
    data = f.read(length)
line_start, buf = start, bytearray()
for i, b in enumerate(data):
    buf.append(b)
    if b in b';{}' and len(buf) > 60:
        print(line_start, buf.decode('utf-8', 'replace'))
        line_start, buf = start + i + 1, bytearray()
if buf:
    print(line_start, buf.decode('utf-8', 'replace'))
