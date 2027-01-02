"""why.py <log>: for each failed target, its failing tests with the lines that say why."""
import re
import sys

target = None
buf = []
NOISE = ("storetest: ", "INFO dispatch", "KEY FILL", "test-setup.sh", "relation locks", "ran 2026", "ran 2027")


def show():
    print("=====", target.split(":")[-1])
    for i, x in enumerate(buf):
        if re.search(r"--- FAIL|deadline|timed? ?out|gave up|took \[?.*cap|canceling|panic|refused|SQLSTATE|deadlock|\.go:\d+: .*(want|got|differ|holds|no statement)", x):
            print("  ", x.strip()[:330])


with open(sys.argv[1], "rb") as f:
    for raw in f:
        s = raw[:1200].decode("utf-8", "replace").rstrip()
        m = re.match(r"FAIL: (//\S+)", s)
        if m:
            target, buf = m[1], []
            continue
        if target:
            if s.startswith("=====") and "Test output" not in s:
                show()
                target = None
            elif not any(n in s for n in NOISE) and not re.search(r"--- PASS|=== (RUN|NAME|PAUSE|CONT)", s):
                buf.append(s)
