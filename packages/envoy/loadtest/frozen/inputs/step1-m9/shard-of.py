#!/usr/bin/env python3
"""shard-of.py <api dir> <shards> [name...]: the deal of the api package's race test binary over its
shards, as rules_go's generated main makes it (testsInShard: the i-th test of the binary's list runs
in shard i % shards). rules_go's gentestmain reads the go_test's srcs in their order (Bazel's glob,
sorted) and appends each file's Test functions in declaration order, whatever the file's package;
the files whose //go:build line the race binary excludes are left out. Prints each named test's
shard (1-based, the target api_test for shard 1, api_test_shard_<n> otherwise), or every shard's
list into shard-<n>.txt beside this script when no name is given.
"""
import re
import sys
from pathlib import Path

api, shards = Path(sys.argv[1]), int(sys.argv[2])
names = sys.argv[3:]
tags = {"race", "linux", "amd64", "cgo", "unix"}


def included(text):
    match = re.search(r"^//go:build (.+)$", text, re.M)
    if not match:
        return True
    expression = match[1]
    python = re.sub(r"[A-Za-z_][A-Za-z0-9_.]*", lambda m: str(m[0] in tags), expression)
    python = python.replace("&&", " and ").replace("||", " or ").replace("!", " not ")
    return eval(python)


order = []
for path in sorted(api.glob("*_test.go"), key=lambda p: p.name.encode()):
    text = path.read_text()
    if not included(text):
        continue
    tests = re.findall(r"^func (Test\w*)\(\w+ \*testing\.T\) \{", text, re.M)
    order.extend(t for t in tests if t != "TestMain")
print(f"SHARD-OF tests={len(order)} shards={shards}")
if names:
    for name in names:
        places = [i for i, t in enumerate(order) if t == name]
        for i in places:
            shard = i % shards + 1
            target = "api_test" if shard == 1 else f"api_test_shard_{shard}"
            print(f"SHARD-OF {name} index={i} shard={shard} target={target}")
        if not places:
            print(f"SHARD-OF {name} not in the list")
else:
    here = Path(__file__).parent
    for shard in range(shards):
        (here / f"shard-{shard + 1}.txt").write_text("".join(t + "\n" for i, t in enumerate(order) if i % shards == shard))
