#!/usr/bin/env python3
"""Take the events of gotestref.sh's Job out of its log and into the workdir compare.py reads.

A --script Job gives back its log and nothing else, so gotestref.sh writes each program's events
there, gzipped and base64-encoded, between two marker lines:

  SF_GOTEST_BEGIN <commit> <slug>.<variant> <status>
  <base64>
  SF_GOTEST_END <commit> <slug>.<variant>

The status is `0` or `1` where the run is a complete reference (every test ended in a pass or a
failure), and a word otherwise: `skipped`, `no-result`, `setup-failed`. compare.py reads anything
but 0 or 1 as no executed reference, and names the program.

A log that holds no marker wrote nothing, which is not an empty result: this exits 70 and says so.

Usage: gotestcollect.py <job log> <workdir>
"""
import base64
import binascii
import gzip
import os
import re
import sys

BEGIN = re.compile(r"^SF_GOTEST_BEGIN (\S+) (\S+) (\S+)\s*$")
END = re.compile(r"^SF_GOTEST_END (\S+) (\S+)\s*$")

if len(sys.argv) != 3:
    sys.exit(__doc__)
log, work = sys.argv[1], sys.argv[2]

taken, broken = [], []
current, payload = None, []
for line in open(log, errors="replace"):
    line = line.rstrip("\n")
    begin = BEGIN.match(line)
    if begin:
        current, payload = begin.groups(), []
        continue
    if current is None:
        continue
    end = END.match(line)
    if end:
        commit, name, status = current
        if (commit, name) != end.groups():
            broken.append("%s %s ends as %s" % (commit, name, " ".join(end.groups())))
            current = None
            continue
        try:
            events = gzip.decompress(base64.b64decode("".join(payload)))
        except (binascii.Error, OSError, ValueError) as err:
            broken.append("%s %s: %s" % (commit, name, err))
            current = None
            continue
        directory = os.path.join(work, "inventory", commit)
        os.makedirs(directory, exist_ok=True)
        with open(os.path.join(directory, name + ".run.jsonl"), "wb") as f:
            f.write(events)
        for suffix, text in ((".run.status", status), (".runfrom", commit)):
            with open(os.path.join(directory, name + suffix), "w") as f:
                f.write(text + "\n")
        if status not in ("0", "1"):
            with open(os.path.join(directory, name + ".run.err"), "w") as f:
                f.write("the go test reference of this program is no complete reference: %s\n" % status)
        taken.append("%s %s %s (%d byte(s))" % (commit[:12], name, status, len(events)))
        current = None
        continue
    payload.append(line)

for line in taken:
    print("took " + line)
for line in broken:
    print("BROKEN " + line, file=sys.stderr)
if not taken:
    sys.exit("UNKNOWN: %s holds no SF_GOTEST marker, so this collected nothing and is no result" % log)
print("%d program result(s) taken into %s, %d broken" % (len(taken), work, len(broken)))
sys.exit(1 if broken else 0)
