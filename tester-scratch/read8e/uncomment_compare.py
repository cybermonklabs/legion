#!/usr/bin/env python3
"""c-architecture-notes, step 2's comparison: after tools/uncomment rewrote a worktree of the head,
each comment it removed must be one that the merged main commit holds unchanged in that file.

Usage: uncomment_compare.py WORKTREE MAIN HEAD
Reads `git diff -U0 HEAD` of WORKTREE (the tool's rewrite). Each removed line is judged by position
and by count, not by its text alone, since a copied comment has the text of main's:

  position  HEAD's file is aligned with MAIN's by `git diff -U0 MAIN HEAD -- file`: a line of HEAD that
            no hunk adds is main's line at a known line number, and a removed line that a hunk adds
            is a line the change wrote.
  count     where position says the change wrote the line, it is still main's where the change only
            moved it: the whole removed block stands in main's file as one run, and HEAD's file holds
            that run no more often than main's does. A copy raises the count.

A line that holds code before its comment is compared whole, so a changed line with main's trailing
comment is named too. Prints one line per removed block (SAME-LINE, MOVED, COPY, NOT-IN-MAIN,
NO-MAIN-FILE), then the totals. Exit 1 when any removed block is COPY, NOT-IN-MAIN or NO-MAIN-FILE, exit 2
when the worktree holds no rewrite at all.
"""
import re
import subprocess
import sys

worktree, main, head = sys.argv[1:4]
HUNK = re.compile(r"^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@")


def git(*args, ok=False):
    r = subprocess.run(["git", "-C", worktree, *args], capture_output=True)
    if r.returncode and not ok:
        sys.exit(f"git {' '.join(args)}: {r.stderr.decode()}")
    return r.stdout.decode(errors="surrogateescape") if r.returncode == 0 else None


def hunks(text):
    """[(old start, old count, new start, new count, removed lines)] of one file's -U0 diff."""
    out = []
    for line in text.split("\n"):
        m = HUNK.match(line)
        if m:
            a, n, b, k = m.groups()
            out.append((int(a), 1 if n is None else int(n), int(b), 1 if k is None else int(k), [], []))
        elif out and line.startswith("-"):
            out[-1][4].append(line[1:])
        elif out and line.startswith("+"):
            out[-1][5].append(line[1:])
    return out


def main_line_of(path):
    """HEAD line -> MAIN line for each line of HEAD's file that the change did not write."""
    old = git("show", f"{main}:{path}", ok=True)
    new = git("show", f"{head}:{path}")
    if old is None:
        return None, None, new.split("\n")
    old_lines, new_lines = old.split("\n"), new.split("\n")
    places, shift, at = {}, 0, 1
    for a, n, b, k, _, _ in hunks(git("diff", "-U0", "--no-color", "--no-renames", main, head, "--", path)):
        first = b if k else b + 1  # with no added line, git names the line before the hunk
        for line in range(at, first):
            places[line] = line - shift
        at, shift = first + k, shift + k - n
    for line in range(at, len(new_lines) + 1):
        places[line] = line - shift
    for line, was in places.items():
        if new_lines[line - 1] != old_lines[was - 1]:
            sys.exit(f"{path}: the alignment is wrong at {head[:12]}:{line} and {main[:12]}:{was}")
    return places, old_lines, new_lines


def count(lines, run):
    return sum(lines[i:i + len(run)] == run for i in range(len(lines) - len(run) + 1))


files = [f for f in git("diff", "--name-only", head).split("\n") if f]
if not files:
    print("RESULT: the tool rewrote no file")
    sys.exit(2)
totals = {}
bad = blocks = lines_removed = 0
for path in files:
    places, old_lines, new_lines = main_line_of(path)
    for start, n, _, _, removed, added in hunks(git("diff", "-U0", "--no-color", "--no-renames", head, "--", path)):
        blocks += 1
        lines_removed += n
        if n != len(removed) or removed != new_lines[start - 1:start - 1 + n]:
            sys.exit(f"{path}: the rewrite's hunk at {start} does not match {head[:12]}")
        real = [(start + i, text) for i, text in enumerate(removed) if text.strip()]
        shown = real[0][1].strip()[:140] if real else "(blank lines)"
        if places is None:
            verdict, detail = "NO-MAIN-FILE", "main has no such file"
        else:
            strange = [line for line, _ in real if line not in places]
            if not strange:
                verdict = "SAME-LINE"
                detail = f"main lines {places[real[0][0]]}-{places[real[-1][0]]}" if real else "blank"
            else:
                run = [text for _, text in real]
                while run and not run[0].strip():
                    run.pop(0)
                was, now = count(old_lines, run), count(new_lines, run)
                detail = f"lines the change wrote: {strange}; the block stands {was} time(s) in main, {now} at the head"
                verdict = "MOVED" if was and now <= was else ("COPY" if was else "NOT-IN-MAIN")
        totals[verdict] = totals.get(verdict, 0) + 1
        if verdict not in ("SAME-LINE", "MOVED"):
            bad += 1
        kept = f"; kept as {added[0].strip()[:80]!r}" if added else ""
        print(f"{verdict} {path}:{start}-{start + n - 1}: {shown!r} (+{max(len(real) - 1, 0)} more line(s)); {detail}{kept}")
print(f"TOTALS: {len(files)} files, {blocks} removed blocks, {lines_removed} lines, {dict(sorted(totals.items()))}")
print(f"RESULT: {blocks} removed block(s), {bad} not held unchanged by main {main[:12]}")
sys.exit(1 if bad else 0)
