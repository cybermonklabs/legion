"""Adds up what `prop` printed: sum.py <glob of logs>."""

import collections
import glob
import re
import sys

clean, stopped, empty = 0, [], []
counts, needless, always, reasons = (collections.Counter() for _ in range(4))
PAIR = re.compile(r'"((?:[^"\\]|\\.)+)": (\d+)')
LINE = re.compile(r"^seed \d+: (\d+) steps clean; (\{.*\}); needless (\{.*?\}); (\{.*\}); reasons (\{.*\})$", re.M)
for name in sorted(glob.glob(sys.argv[1])):
    text = open(name, errors="replace").read()
    if not text.strip():
        empty.append(name)
        continue
    found = LINE.search(text)
    if not found:
        stopped.append((name, text.splitlines()))
        continue
    clean += 1
    counts["steps"] += int(found[1])
    for into, part in zip((counts, needless, always, reasons), found.groups()[1:]):
        for key, count in PAIR.findall(part):
            into[re.sub(r"\d{4,}-\d+", "N", key)[:150]] += int(count)
print(f"{clean} seeds clean, {len(stopped)} stopped, {len(empty)} empty")
for title, all_of in (("counts", counts), ("needless", needless), ("always", always), ("reasons", reasons)):
    print(title)
    for key, count in all_of.most_common(24):
        print(f"  {count:7} {key}")
for name, lines in stopped:
    at = next((k for k, line in enumerate(lines) if line.startswith("seed")), 0)
    rest = [line for line in lines[at:] if line.strip() and not line.startswith("    ")]
    said = [line for line in rest if not line.startswith(("  edit:", "  workspace run", "  fresh stderr"))]
    print(name)
    for line in said[:6]:
        print("   ", line[:260])
