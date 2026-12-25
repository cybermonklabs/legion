#!/usr/bin/env python3
"""await-tags.py SECONDS TAG...: block on inotify until each TAG has a line in logs/exits, or SECONDS pass; print each one's exit."""
import ctypes, ctypes.util, os, select, sys, time
d = '/legion/scratch/tmp/tester9444/logs/'
end, want = time.time() + float(sys.argv[1]), set(sys.argv[2:])
libc = ctypes.CDLL(ctypes.util.find_library('c')); fd = libc.inotify_init1(os.O_CLOEXEC); libc.inotify_add_watch(fd, d.encode(), 0x2 | 0x8 | 0x100)
def done():
    return {l.split()[2]: l.split()[:2] for l in open(d + 'exits') if len(l.split()) > 2 and l.split()[2] in want}
while time.time() < end and set(done()) != want:
    if select.select([fd], [], [], 60)[0]:
        os.read(fd, 65536)
got = done()
for t in sorted(want): print(t, ' '.join(got.get(t, ['-', 'not ended'])))
print(time.strftime('%H:%M:%S', time.gmtime()))
