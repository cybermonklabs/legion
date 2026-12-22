#!/usr/bin/env python3
"""Tester throwaway: answers_check.py FINDINGS PROPOSALS ANSWERS. Each "### <id>:" heading of the two
documents needs exactly one table row of ANSWERS whose first cell is that id and whose answer, reason
and evidence cells are not empty. Exit 1 naming each id without one."""
import re, sys
ids = []
for p in sys.argv[1:3]:
    ids += re.findall(r'^### ([A-Z]-[a-z0-9-]+-\d+):', open(p).read(), re.M)
rows = {}
for line in open(sys.argv[3]).read().splitlines():
    cells = [c.strip() for c in line.strip().strip('|').split('|')] if line.lstrip().startswith('|') else []
    if len(cells) >= 4 and re.fullmatch(r'[A-Z]-[a-z0-9-]+-\d+', cells[0]) and all(cells[1:4]):
        rows.setdefault(cells[0], 0); rows[cells[0]] += 1
ok = 0
for i in ids:
    n = rows.get(i, 0)
    print(f"{i}: {n} answer row(s)" + ("" if n == 1 else "  <-- FAIL"))
    ok += n == 1
extra = sorted(set(rows) - set(ids))
print(f"{len(ids)} ids in the documents; {ok} with exactly one answer with a reason and evidence; extra rows: {extra}")
sys.exit(0 if ids and ok == len(ids) and not extra else 1)
