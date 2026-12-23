#!/usr/bin/env python3
"""Tester throwaway: archjudge.py NOTES_DIR IMPORTS_FILE. IMPORTS_FILE lines are "<importing file> "<import path>"".
Each import of a package of the module is judged against the notes' front matter: the importer's
component (the note whose paths entry is the longest prefix of its directory) must be the imported
package's component or one of its own ancestors (parent:), or name that component or one of its
ancestors in depends_on; the root note envoy is reported, not judged.
Exit 1 naming each import that fails."""
import os, re, sys

MOD = "github.com/sjawhar/envoy"
ROOT = "packages/envoy"
notes = {}
for name in os.listdir(sys.argv[1]):
    if not name.endswith(".md"):
        continue
    text = open(os.path.join(sys.argv[1], name)).read()
    m = re.match(r"---\n(.*?)\n---", text, re.S)
    if not m:
        continue
    front = m.group(1)
    def field(key):
        f = re.search(r"^" + key + r":\s*\[(.*?)\]", front, re.M)
        return [x.strip() for x in f.group(1).split(",") if x.strip()] if f else []
    par = re.search(r"^parent:\s*(\S+)", front, re.M)
    notes[name[:-3]] = {"paths": field("paths"), "deps": field("depends_on"), "parent": par.group(1) if par else None}

def owner(path):
    best, who = -1, None
    for comp, n in notes.items():
        for p in n["paths"]:
            if (path + "/").startswith(p.rstrip("/") + "/") and len(p) > best:
                best, who = len(p), comp
    return who

problems = judged = 0
for line in open(sys.argv[2]):
    line = line.strip()
    if not line:
        continue
    src, imp = line.split(" ", 1)
    imp = imp.split()[-1].strip('"')
    if not imp.startswith(MOD + "/"):
        continue
    frm = owner(os.path.dirname(src))
    to = owner(ROOT + "/" + imp[len(MOD) + 1:])
    if frm in (None, "envoy"):
        print(f"root or unowned, not judged: {src} imports {imp} ({frm})")
        continue
    judged += 1
    def chain(c):
        seen = []
        while c and c not in seen:
            seen.append(c)
            c = notes.get(c, {}).get("parent")
        return seen
    if to is None:
        print(f"unowned import, not judged: {src} imports {imp}")
        continue
    if to in chain(frm) or any(c in notes[frm]["deps"] for c in chain(to)):
        print(f"ok: {src} imports {imp}: {frm} -> {to}")
    else:
        problems += 1
        print(f"PROBLEM {frm}: {src} imports {imp}, component {to} NOT NAMED in depends_on")
print(f"imports judged: {judged}; problems: {problems}")
sys.exit(1 if problems else 0)
