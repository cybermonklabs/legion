#!/usr/bin/env python3
"""await-first.py SECONDS SEEN TAG...: block on inotify until every TAG has ended, or one that is not in the file SEEN
ended with a nonzero exit, or SECONDS pass. Prints each new end, and writes the ends it printed to SEEN."""
import ctypes, ctypes.util, os, select, sys, time
d = '/legion/scratch/tmp/tester9444/logs/'
end, seenf, want = time.time() + float(sys.argv[1]), sys.argv[2], set(sys.argv[3:])
seen = set(open(seenf).read().split()) if os.path.exists(seenf) else set()
libc = ctypes.CDLL(ctypes.util.find_library('c')); fd = libc.inotify_init1(os.O_CLOEXEC); libc.inotify_add_watch(fd, d.encode(), 0x2 | 0x8 | 0x100)
def ends():
    return {l.split()[2]: l.split()[:2] for l in open(d + 'exits') if len(l.split()) > 2 and l.split()[2] in want}
while time.time() < end:
    e = ends()
    if set(e) == want or any(v[0] != '0' for t, v in e.items() if t not in seen):
        break
    if select.select([fd], [], [], 60)[0]:
        os.read(fd, 65536)
e = ends()
for t in sorted(set(e) - seen): print(t, *e[t])
print('ended %d of %d' % (len(e), len(want)), time.strftime('%H:%M:%S', time.gmtime()))
open(seenf, 'w').write('\n'.join(sorted(set(e) | seen)))
