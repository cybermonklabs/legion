#!/usr/bin/env python3
"""autoretry.py PREFIX...: on each new line of logs/exits, run again, through bin/job with the same ref, label
and memory, each --bazel Job of a PREFIX whose runner the manager refused (exit 70 with 'refused the Job' or 'nothing was
submitted' in its client log, so its command never ran), as TAG-retry, TAG-retry2, TAG-retry3. Memory comes from the
lists/*.txt line of the base tag. Runs until killed."""
import ctypes
import ctypes.util
import os
import select
import subprocess
import sys
from pathlib import Path

d = Path('/legion/scratch/tmp/tester9444')
prefixes = tuple(p + '-' for p in sys.argv[1:])
libc = ctypes.CDLL(ctypes.util.find_library('c'), use_errno=True)
fd = libc.inotify_init1(os.O_CLOEXEC)
libc.inotify_add_watch(fd, str(d / 'logs').encode(), 0x2 | 0x8 | 0x100)
started = set()
env = dict(os.environ, RT_SLOTS=os.environ.get('RT_SLOTS', '16'))
while True:
    extra = {}
    for f in d.glob('lists/*.txt'):
        for l in f.read_text().splitlines():
            p = l.split()
            if len(p) >= 4:
                extra[p[0]] = p[3:]
    rows = [l.split() for l in (d / 'logs/exits').read_text().splitlines()]
    tags = {p[2] for p in rows if len(p) > 2}
    for p in rows:
        if len(p) < 5 or p[0] != '70' or not p[2].startswith(prefixes) or p[4].startswith('sh:'):
            continue
        tag, ref, label = p[2], p[3], p[4]
        base = tag.split('-retry')[0]
        n = 1 if tag == base else int(tag[len(base) + 6:] or 1) + 1
        if n > 3:
            continue
        nxt = base + '-retry' + ('' if n == 1 else str(n))
        if nxt in tags or tag in started or (d / 'logs' / (nxt + '.log.client')).exists():
            continue
        client = d / 'logs' / (tag + '.log.client')
        text = client.read_text(errors='replace') if client.exists() else ''
        if 'refused the Job' not in text and 'nothing was submitted' not in text:
            continue
        started.add(tag)
        subprocess.Popen([str(d / 'bin/job'), nxt, ref, label] + extra.get(base, []), env=env,
                         stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        print('retry', tag, '->', nxt, flush=True)
    if select.select([fd], [], [], 600)[0]:
        os.read(fd, 65536)
