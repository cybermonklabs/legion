"""Condition 6's table, from one recorded run's own files.

Usage: recorder5-join.py <name> <directory of kept test.xml and reuse/raw files> [shards to read]

The third argument names the shards to read, one directory name a line: only those whose two arms
both passed, since a shard that failed has run a different set of tests from the other arm.

Each test's declarations come from the raw marks its own run wrote, and the kinds of operation a
declaration makes that Go's test logger does not report come from the same files: the rewriter
writes them into the package line (tools/reusego/rewrite/unseen.go). Nothing here classifies
anything itself. Each test's seconds come from the test.xml of the same run.

A mark that belongs to no open record counts for every test of its process, as condition 3 of the
architect's logger ruling says, so the table gives both readings: with those marks and without.
"""

import base64
import collections
import pathlib
import sys
import gzip
import json
import xml.etree.ElementTree as ET

# A program start, a dial of something outside this process and a read below the os package are
# what no record can explain. An os function outside the logged set reads a value of the process,
# which the key can hold instead; it is counted apart.
NEVER = ("program", "dial", "syscall", "cgo")


def ids_of(encoded):
    data = base64.b64decode(encoded)
    held, at, last = [], 0, 0
    while at < len(data):
        value = shift = 0
        while True:
            byte = data[at]
            at += 1
            value |= (byte & 0x7F) << shift
            if byte < 0x80:
                break
            shift += 7
        last += value
        held.append(last)
    return held


def open_raw(path):
    return gzip.open(path, "rt") if path.suffix == ".gz" else path.open()


def shard(directory):
    """(kinds by declaration id, tests, the ids of the marks that belong to no record)."""
    kinds, tests, loose = {}, [], set()
    for raw in sorted(list(directory.rglob("*.jsonl")) + list(directory.rglob("*.jsonl.gz"))):
        with open_raw(raw) as lines:
            for line in lines:
                o = json.loads(line)
                if o["kind"] == "pkg":
                    unseen = o.get("unseen") or [""] * len(o["decls"])
                    for at in range(len(o["decls"])):
                        kinds[o["base"] + at] = [k for k in unseen[at].split(",") if k]
                elif o["kind"] == "test":
                    tests.append((o["parts"], ids_of(o["ids"])))
                else:
                    loose.update(ids_of(o["ids"]))
    return kinds, tests, loose


def seconds(directory):
    held = {}
    for xml in sorted(directory.rglob("test.xml")):
        for suite in ET.parse(xml).getroot():
            name = suite.get("name", "").rsplit(".", 1)[-1]
            held[name] = held.get(name, 0.0) + float(suite.get("time", 0))
    return held


def main(name, root, kept=None):
    root = pathlib.Path(root)
    shards = sorted(p for p in root.iterdir() if p.is_dir())
    if kept:
        names = {line.strip() for line in open(kept) if line.strip()}
        left = [p for p in shards if p.name in names]
        print("JOIN %s: %d of %d shards pass both ways and are read" % (name, len(left), len(shards)))
        if not left:
            print("JOIN UNKNOWN: no shard of %s passes both ways, so nothing was joined" % name)
            return 1
        shards = left
    if not shards:
        print("JOIN UNKNOWN: %s holds no shard, so nothing was joined" % root)
        return 1
    tests = secs = 0
    never = [0, 0.0]
    own = [0, 0.0]
    by = collections.Counter()
    by_secs = collections.Counter()
    start_kinds = collections.Counter()
    read = 0
    for directory in shards:
        kinds, lines, loose = shard(directory)
        if not kinds:
            continue
        read += 1
        times = seconds(directory)
        start = {k for i in loose for k in kinds.get(i, ())}
        for k in start:
            start_kinds[k] += 1
        top = collections.defaultdict(set)
        for parts, ids in lines:
            top[parts[0]].update(ids)
        for test, ids in top.items():
            tests += 1
            t = times.get(test, 0.0)
            secs += t
            mine = {k for i in ids for k in kinds.get(i, ())}
            for k in mine | start:
                by[k] += 1
                by_secs[k] += t
            if {k for k in mine | start if k in NEVER}:
                never[0] += 1
                never[1] += t
            if {k for k in mine if k in NEVER}:
                own[0] += 1
                own[1] += t
    if read == 0:
        print("JOIN UNKNOWN: no shard of %s holds a raw file, so no test named what it ran" % name)
        return 1
    print("JOIN %s: %d shards read, %d top-level tests, %.1f s" % (name, read, tests, secs))
    print("JOIN %s: the marks of no record carry %s" % (name, dict(start_kinds) or "nothing"))
    print("JOIN %s: could never be skipped, with those marks: %d (%.1f%%), %.1f s (%.1f%%)"
          % (name, never[0], 100.0 * never[0] / max(tests, 1), never[1], 100.0 * never[1] / max(secs, 1e-9)))
    print("JOIN %s: could never be skipped, the test's own reach: %d (%.1f%%), %.1f s (%.1f%%)"
          % (name, own[0], 100.0 * own[0] / max(tests, 1), own[1], 100.0 * own[1] / max(secs, 1e-9)))
    for kind in sorted(by):
        print("JOIN %s:   %-10s %5d tests, %8.1f s" % (name, kind, by[kind], by_secs[kind]))
    return 0


sys.exit(main(*sys.argv[1:4]))
