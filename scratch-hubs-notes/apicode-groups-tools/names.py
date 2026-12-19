"""Lists each var-block name of a dump with its block and the files that use it, shortened."""
import re
import sys

uses = {}
for line in open(sys.argv[2]):
    name, count, files = line.rstrip("\n").split("\t")
    short = []
    for f in files.split():
        f = f.replace("internal/dispatch/api/", "api/").replace("internal/dispatch/", "d/")
        short.append(f)
    uses[name] = (count, short)

block = 0
for line in open(sys.argv[1]):
    m = re.match(r"BLOCK (\d+)", line)
    if m:
        block = int(m.group(1))
        continue
    m = re.match(r"  (\d+) ([A-Za-z0-9_,]+) = ", line)
    if m:
        for n in m.group(2).split(","):
            c, fs = uses.get(n, ("0", []))
            nontest = [f for f in fs if not f.endswith("_test.go")]
            tests = [f for f in fs if f.endswith("_test.go")]
            print(f"{block}\t{m.group(1)}\t{n}\t{c}\t{' '.join(nontest)}\t|T {len(tests)}")
