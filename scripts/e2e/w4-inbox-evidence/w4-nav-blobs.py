import base64
import json
import os
import subprocess

BASE = "19860c6d6e0be6680301fe60669fbff91bc2445a"
NAV = "dbeeb63f34b5c451665ddc2647db1894c13c7c98"
INBOX = "a06910689d592621cedff9a212d1baf89ce7a0b2"


def git(*args, **kwargs):
    return subprocess.check_output(["git", *args], **kwargs)


paths = git("diff-tree", "--no-commit-id", "--name-only", "-r", BASE, NAV, text=True).splitlines()
if len(paths) != 12:
    raise SystemExit(f"Expected 12 navigation paths, found {len(paths)}")

objects = {}
for rev in (BASE, NAV, INBOX):
    for row in git("ls-tree", "-r", rev, "--", *paths, text=True).splitlines():
        fields, path = row.split("\t", 1)
        _, kind, oid = fields.split()
        if kind != "blob":
            raise SystemExit(f"Expected blob for {path}, found {kind}")
        objects.setdefault(oid, []).append((rev, path))
if not objects:
    raise SystemExit("Navigation tree population is empty")

for oid, uses in objects.items():
    if subprocess.run(["git", "cat-file", "-e", oid]).returncode == 0:
        continue
    if all(rev == INBOX for rev, _ in uses):
        raise SystemExit(f"Missing private object {oid}: {uses}")
    data = json.loads(subprocess.check_output(["gh", "api", f"repos/cybermonklabs/legion/git/blobs/{oid}"]))
    if data["sha"] != oid or data["encoding"] != "base64":
        raise SystemExit(f"Unexpected public blob identity: {oid}")
    content = base64.b64decode(data["content"])
    if git("hash-object", "-w", "--stdin", input=content).decode().strip() != oid:
        raise SystemExit(f"Public blob content mismatch: {oid}")
    print(f"Recovered {oid} for {uses[0][1]}")
print(f"Read {len(objects)} distinct blobs across {len(paths)} navigation paths")
