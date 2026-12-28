#!/usr/bin/env python3
"""c-architecture-notes front-matter comparison for INFRA-7307.

Usage: notes_compare.py REPO MAIN HEAD [HEAD_NOTES_DIR]

MAIN is the main commit merged into the head (M_F: git merge-base HEAD origin/main, rechecked at F). HEAD is the head under test.
Notes at the head are read from HEAD_NOTES_DIR when given (a scratch copy, for a control),
else from `git show HEAD:.dispatch/architecture/<note>.md`.

It:
  1. maps each file the PR changes (git diff --name-only MAIN HEAD) to the note whose `paths`
     entry is its longest covering prefix: the affected notes;
  2. for every note: fails on body text (any non-blank line after the closing ---), and fails on
     any byte difference from MAIN in an affected or unaffected note unless the front-matter change
     is justified (see 3);
  3. for each affected note: checks paths exist at HEAD, parent and depends_on name notes, and
     computes the cross-note Go imports of the note's packages at MAIN and HEAD; a front-matter
     change of depends_on/paths/parent is justified only when HEAD's packages/imports need it, and an
     unchanged front matter must still hold every cross-note import HEAD adds.
Exits 1 on any failure.
"""
import os
import re
import subprocess
import sys

import yaml

repo, MAIN, HEAD = sys.argv[1:4]
head_dir = sys.argv[4] if len(sys.argv) > 4 else None
NOTES = ".dispatch/architecture"
MODULES = {  # Go module path -> repo dir
    "github.com/sjawhar/envoy/infra": "packages/envoy/infra",
    "github.com/sjawhar/envoy": "packages/envoy",
    "github.com/sjawhar/legion/daemon": "packages/daemon",
    "github.com/sjawhar/legion/tools": "tools",
}


def git(*args, binary=False):
    out = subprocess.run(["git", "-C", repo, *args], check=True, capture_output=True).stdout
    return out if binary else out.decode()


def note_names(rev):
    return sorted(os.path.basename(p)[:-3] for p in git("ls-tree", "--name-only", f"{rev}:{NOTES}").split()
                  if p.endswith(".md"))


def read_note(rev, name, from_dir=None):
    if from_dir:
        return open(os.path.join(from_dir, name + ".md")).read()
    return git("show", f"{rev}:{NOTES}/{name}.md")


def split(text):
    lines = text.split("\n")
    if not lines or lines[0] != "---":
        return None, text
    close = lines.index("---", 1)
    return yaml.safe_load("\n".join(lines[1:close])) or {}, "\n".join(lines[close + 1:])


def owner(path, claims):
    best, blen = None, -1
    for note, ps in claims.items():
        for p in ps:
            if (path == p or path.startswith(p.rstrip("/") + "/")) and len(p) > blen:
                best, blen = note, len(p)
    return best


def go_imports(src):
    imps = []
    for m in re.finditer(r"^import\s*\((.*?)^\)", src, re.M | re.S):
        for line in m.group(1).split("\n"):
            line = re.sub(r"//.*", "", line).strip()
            q = re.search(r'"([^"]+)"', line)
            if q:
                imps.append(q.group(1))
    for m in re.finditer(r'^import\s+(?:[\w.]+\s+)?"([^"]+)"', src, re.M):
        imps.append(m.group(1))
    return imps


def import_dir(imp):
    for mod in sorted(MODULES, key=len, reverse=True):
        if imp == mod or imp.startswith(mod + "/"):
            return MODULES[mod] + imp[len(mod):]
    return None


def note_deps(rev, paths, claims, self_name, include_tests):
    """owner notes of the Go imports of the files the note owns at rev -> example import."""
    files = []
    for p in paths:
        try:
            files += [f for f in git("ls-tree", "-r", "--name-only", rev, "--", p).split("\n") if f.endswith(".go")]
        except subprocess.CalledProcessError:
            pass
    files = [f for f in files if owner(f, claims) == self_name and "/testdata/" not in f
             and (include_tests or not f.endswith("_test.go"))]
    deps = {}
    if not files:
        return deps, 0
    proc = subprocess.run(["git", "-C", repo, "cat-file", "--batch"], check=True, capture_output=True,
                          input="".join(f"{rev}:{f}\n" for f in files).encode())
    data, i, n = proc.stdout, 0, 0
    while i < len(data):
        nl = data.index(b"\n", i)
        hdr = data[i:nl].decode().split()
        size = int(hdr[2])
        src = data[nl + 1:nl + 1 + size].decode(errors="replace")
        i = nl + 1 + size + 1
        n += 1
        for imp in go_imports(src):
            d = import_dir(imp)
            if d is None:
                continue
            o = owner(d, claims)
            if o and o != self_name:
                deps.setdefault(o, imp)
    return deps, n


names_head = note_names(HEAD) if not head_dir else sorted(f[:-3] for f in os.listdir(head_dir) if f.endswith(".md"))
names_main = note_names(MAIN)
head_notes = {n: read_note(HEAD, n, head_dir) for n in names_head}
main_notes = {n: read_note(MAIN, n) for n in names_main}
fm_head = {n: split(t)[0] for n, t in head_notes.items()}
fm_main = {n: split(t)[0] for n, t in main_notes.items()}
claims_head = {n: (fm.get("paths") or []) for n, fm in fm_head.items()}
claims_main = {n: (fm.get("paths") or []) for n, fm in fm_main.items()}

failures = []
changed = [f for f in git("diff", "--name-only", MAIN, HEAD).split("\n") if f]
affected = {}
for f in changed:
    o = owner(f, claims_head)
    affected.setdefault(o or "(no note)", []).append(f)
print(f"== {len(changed)} files changed {MAIN[:12]}..{HEAD[:12]}; owning notes ==")
for o in sorted(affected, key=str):
    fs = affected[o]
    dirs = sorted({os.path.dirname(f) for f in fs})
    print(f"  {o}: {len(fs)} files in {', '.join(dirs)}")

print("== every note: body text and difference from the merged main ==")
if set(names_head) != set(names_main):
    failures.append(f"note set differs: added {sorted(set(names_head) - set(names_main))}, "
                    f"removed {sorted(set(names_main) - set(names_head))}")
body_total = 0
for n in names_head:
    fm, body = split(head_notes[n])
    if fm is None:
        failures.append(f"{n}: no front matter")
        continue
    body_lines = [l for l in body.split("\n") if l.strip()]
    body_total += len(body_lines)
    for l in body_lines:
        failures.append(f"{n}: body text under the front matter: {l!r}")
    if n in main_notes and head_notes[n] != main_notes[n]:
        mfm, mbody = split(main_notes[n])
        diffs = {k for k in set(fm) | set(mfm) if fm.get(k) != mfm.get(k)}
        if body.strip() != mbody.strip():
            failures.append(f"{n}: differs from merged main {MAIN[:12]} in its body: head {body.strip()!r} vs main {mbody.strip()!r}")
        if diffs:
            print(f"  {n}: front matter differs from merged main in {sorted(diffs)}")
            for k in sorted(diffs):
                print(f"      {k}: main={mfm.get(k)!r} head={fm.get(k)!r}")
print(f"  {len(names_head)} notes at head, {body_total} body lines in all")

print("== affected notes: front matter at head vs merged main, checked against head's packages and imports ==")
tree_head = set(git("ls-tree", "-r", "-d", "--name-only", HEAD).split("\n")) | set(git("ls-tree", "-r", "--name-only", HEAD).split("\n"))
tree_main = set(git("ls-tree", "-r", "-d", "--name-only", MAIN).split("\n")) | set(git("ls-tree", "-r", "--name-only", MAIN).split("\n"))


def closure(fms, start):
    seen, todo = set(), list(fms.get(start, {}).get("depends_on") or [])
    while todo:
        d = todo.pop()
        if d in seen:
            continue
        seen.add(d)
        todo += fms.get(d, {}).get("depends_on") or []
    return seen


def unexplained(deps, fms, n):
    """Dispatch-module owners the note's packages import that its depends_on closure does not hold."""
    cl, parent = closure(fms, n), fms[n].get("parent")
    return {o: v for o, v in deps.items() if o.startswith("dispatch-") and o not in cl and o != parent}


for n in sorted(o for o in affected if o != "(no note)"):
    fm, mfm = fm_head[n], fm_main.get(n, {})
    same = fm == mfm
    print(f"  -- {n}: front matter {'IDENTICAL to' if same else 'CHANGED from'} merged main")
    for k in ("title", "parent", "depends_on", "paths"):
        if fm.get(k) != mfm.get(k):
            print(f"      {k}: main={mfm.get(k)!r}\n      {' ' * len(k)}  head={fm.get(k)!r}")
    for p in fm.get("paths") or []:
        if p not in tree_head:
            if same and p not in tree_main:
                print(f"      note: paths entry {p} exists at neither head nor merged main (main's front matter, unchanged here)")
            else:
                failures.append(f"{n}: paths entry {p} does not exist at head")
    if fm.get("parent") and fm["parent"] not in fm_head:
        failures.append(f"{n}: parent {fm['parent']} is no note")
    for d in fm.get("depends_on") or []:
        if d not in fm_head:
            failures.append(f"{n}: depends_on {d} is no note")
    dep = set(fm.get("depends_on") or [])
    h, nh = note_deps(HEAD, fm.get("paths") or [], claims_head, n, include_tests=False)
    m, nm = note_deps(MAIN, mfm.get("paths") or [], claims_main, n, include_tests=False)
    ht, _ = note_deps(HEAD, fm.get("paths") or [], claims_head, n, include_tests=True)
    mt, _ = note_deps(MAIN, mfm.get("paths") or [], claims_main, n, include_tests=True)
    print(f"      Go files read (non-test): head {nh}, main {nm}; cross-note import owners head {len(h)}, main {len(m)}")
    print(f"      cross-note import owners new at head: non-test {sorted(set(h) - set(m)) or 'none'}; with tests {sorted(set(ht) - set(mt)) or 'none'}")
    uh, um = unexplained(h, fm_head, n), (unexplained(m, fm_main, n) if n in fm_main else {})
    if um:
        print(f"      dispatch-module imports outside the depends_on closure already at merged main (dispatch-modules' baseline decides them): {sorted(um)}")
    new_unexplained = sorted(set(uh) - set(um))
    for o in new_unexplained:
        failures.append(f"{n}: head imports {uh[o]} ({o}), outside its depends_on closure and new since merged main: front matter needs an update")
    if not same:
        # A changed front matter must be justified by head's layout/imports.
        for d in sorted(dep - set(mfm.get("depends_on") or [])):
            if d not in h and d not in ht:
                failures.append(f"{n}: depends_on adds {d}, which no head import of the note's packages needs")
        for p in sorted(set(fm.get("paths") or []) - set(mfm.get("paths") or [])):
            if not any(f == p or f.startswith(p + "/") for f in changed):
                failures.append(f"{n}: paths adds {p}, which this change's layout does not touch")
        if fm.get("parent") != mfm.get("parent"):
            failures.append(f"{n}: parent changed {mfm.get('parent')!r} -> {fm.get('parent')!r} with no layout reason checked")

if failures:
    print("RESULT: FAIL")
    for f in failures:
        print("  FAIL", f)
    sys.exit(1)
print("RESULT: PASS (front matter only, no difference from merged main that head's packages/imports do not justify)")
