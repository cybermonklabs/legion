#!/usr/bin/env python3
"""Compare precise checker break positions across the S1 merge."""
import difflib
import json
import re
import subprocess
import sys
import tempfile
from pathlib import Path

repo = Path(sys.argv[1]).resolve()
data = json.loads(Path(sys.argv[2]).read_text())
base, head, paths = data["base"], data["head"], data["files"]

def git(*args):
    return subprocess.check_output(["git", "-C", str(repo), *args])

checker = str(repo / "scripts/semantic-line-breaks.ts")
def check(files, prefix):
    r = subprocess.run(["bun", checker, *map(str, files)], cwd=repo, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if r.returncode not in (0, 1) or r.stderr:
        raise SystemExit(f"UNKNOWN: instrumented checker exited {r.returncode}: {r.stderr}")
    rows = []
    for line in r.stdout.splitlines():
        m = re.match(r"^(.+?):(\d+):(\d+): (R\d+): (.*)$", line)
        if not m:
            raise SystemExit(f"UNKNOWN: malformed diagnostic: {line}")
        rows.append((str(Path(m[1]).relative_to(prefix)), int(m[2]), int(m[3]), m[4], m[5]))
    return rows

with tempfile.TemporaryDirectory(prefix="s1-line-columns-", dir="/mnt/nvme/sami/worktrees/legion/INFRA-8378-size") as tmp:
    root = Path(tmp)
    before_root, control_root = root / "before", root / "control"
    old_lines, new_lines = {}, {}
    for name in paths:
        target = before_root / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(git("show", f"{base}:{name}"))
        old_lines[name] = target.read_text().splitlines()
        new_lines[name] = (repo / name).read_text().splitlines()
        if any(ord(c) > 0xffff for line in old_lines[name] + new_lines[name] for c in line):
            raise SystemExit(f"UNKNOWN: {name} contains non-BMP characters, so JS columns need conversion")
    before = check([before_root / p for p in paths], before_root)
    after = check([repo / p for p in paths], repo)
    control_root.mkdir()
    (control_root / "bad.md").write_text("First sentence. Second sentence.\n")
    (control_root / "good.md").write_text("First sentence.\nSecond sentence.\n")
    controls = check([control_root / "bad.md", control_root / "good.md"], control_root)
    if len(controls) != 1 or controls[0][0] != "bad.md" or controls[0][3] != "R1":
        raise SystemExit(f"UNKNOWN: sentence-break control did not distinguish bad from good: {controls}")

without_column = lambda rows: [[p, line, rule, msg] for p, line, _, rule, msg in rows]
if without_column(before) != data["before"] or without_column(after) != data["after"]:
    raise SystemExit("UNKNOWN: column instrumentation changed the checker's diagnostics")
print("CONTROL: the checker flags the same-line sentences and leaves the split-line control quiet; unmodified diagnostics match exactly")
old_messages = {(p, rule, msg) for p, _, _, rule, msg in before}
old_locations = {(p, line, col, rule) for p, line, col, rule, _ in before}
changed = {p: set(v) for p, v in data["changed"].items()}
suspect = [d for d in after if d[1] in changed[d[0]] and (d[0], d[3], d[4]) not in old_messages]
if len(suspect) != 34:
    raise SystemExit(f"UNKNOWN: expected the 34 previously reported snippets, found {len(suspect)}")

def prior_line(name, new_index):
    old, new = old_lines[name], new_lines[name]
    for tag, i1, i2, j1, j2 in difflib.SequenceMatcher(None, old, new, autojunk=False).get_opcodes():
        if j1 <= new_index < j2:
            if tag == "equal":
                return i1 + (new_index - j1)
            if tag == "replace" and i1 < i2:
                return max(range(i1, i2), key=lambda i: difflib.SequenceMatcher(None, old[i], new[new_index]).ratio())
            return None
    return None

cache = {}
for name, line, col, rule, msg in suspect:
    prev = prior_line(name, line - 1)
    if prev is None:
        print(f"ADDED {name}:{line}:{col} {msg}")
        continue
    key = (name, prev, line - 1)
    if key not in cache:
        cache[key] = difflib.SequenceMatcher(None, old_lines[name][prev], new_lines[name][line - 1], autojunk=False).get_matching_blocks()
    target = col - 1
    matches = [(a + target - b, size) for a, b, size in cache[key] if b <= target < b + size]
    if not matches:
        print(f"ADDED {name}:{line}:{col} {msg}")
    elif any((name, prev + 1, pos + 1, rule) in old_locations and size >= 5 for pos, size in matches):
        print(f"PREEXISTING {name}:{line}:{col} (base line {prev + 1}) {msg}")
    else:
        print(f"AMBIGUOUS {name}:{line}:{col} (base line {prev + 1}) {msg}")
