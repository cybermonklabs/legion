#!/usr/bin/env python3
"""Compare the semantic-line-break check on changed prose against its base."""
import json
import re
import subprocess
import sys
import tempfile
from pathlib import Path

repo = Path(sys.argv[1]).resolve()
base, head = sys.argv[2:4]
roots = ("packages/daemon/internal/prompts/", "skills/legion-architect/", "skills/legion-controller/", "skills/legion-worker/", "skills/legion-retro/")

def git(*args):
    return subprocess.check_output(["git", "-C", str(repo), *args])

paths = [p for p in git("diff", "--name-only", base, head, "--", *roots).decode().splitlines() if p.endswith(".md")]
if not paths:
    raise SystemExit("UNKNOWN: the merge has no changed markdown files in the protected directories")
diff = git("diff", "--no-ext-diff", "--unified=0", base, head, "--", *paths).decode()
changed = {p: set() for p in paths}
path = None
for line in diff.splitlines():
    if line.startswith("+++ b/"):
        path = line[6:]
    elif path in changed and line.startswith("@@ "):
        match = re.search(r"\+(\d+)(?:,(\d+))?", line)
        if match is None:
            raise SystemExit(f"UNKNOWN: malformed diff hunk {line}")
        start = int(match[1])
        count = int(match[2]) if match[2] is not None else 1
        changed[path].update(range(start, start + count))
if not any(changed.values()):
    raise SystemExit("UNKNOWN: no added lines were enumerated")
checker = str(repo / "scripts/semantic-line-breaks.ts")

def check(files, prefix):
    result = subprocess.run(["bun", checker, *map(str, files)], cwd=repo, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if result.returncode not in (0, 1) or result.stderr:
        raise SystemExit(f"UNKNOWN: checker returned {result.returncode}: {result.stderr}")
    found = []
    for line in result.stdout.splitlines():
        match = re.match(r"^(.+?):(\d+): (R\d+): (.*)$", line)
        if match is None:
            raise SystemExit(f"UNKNOWN: cannot read checker output {line!r}")
        name = str(Path(match[1]).relative_to(prefix))
        found.append((name, int(match[2]), match[3], match[4]))
    return found

with tempfile.TemporaryDirectory(prefix="s1-linebreak-", dir="/mnt/nvme/sami/worktrees/legion/INFRA-8378-size") as tmp:
    root = Path(tmp)
    for name in paths:
        target = root / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(git("show", f"{base}:{name}"))
    before = check([root / p for p in paths], root)
    after = check([repo / p for p in paths], repo)

if not before or not after:
    raise SystemExit("UNKNOWN: the checker enumerated no baseline or head findings; the control cannot run")
unchanged = [d for d in after if d[1] not in changed[d[0]]]
if not unchanged:
    raise SystemExit("UNKNOWN: no unchanged findings for the matching control")
control = unchanged[0]
quiet = next((d for d in unchanged if d[:2] != control[:2]), None)
if quiet is None:
    raise SystemExit("UNKNOWN: no second unchanged line for the matching control")
planted = {p: set(v) for p, v in changed.items()}
planted[control[0]].add(control[1])
assert control[1] in planted[control[0]] and quiet[1] not in planted[quiet[0]]
print(f"CONTROL: a real unchanged finding selected when planted: {control[0]}:{control[1]}; another stayed quiet")
old = {(p, rule, text) for p, _, rule, text in before}
Path(sys.argv[4]).write_text(json.dumps({"base": base, "head": head, "files": paths, "changed": {p: sorted(v) for p, v in changed.items()}, "before": before, "after": after}, indent=2))
suspect = [d for d in after if d[1] in changed[d[0]] and (d[0], d[2], d[3]) not in old]
print(f"READ: {len(paths)} files, {len(before)} baseline findings, {len(after)} head findings, {len(suspect)} new findings on changed lines")
for name, line, rule, text in suspect:
    print(f"{name}:{line}: {rule}: {text}")
sys.exit(1 if suspect else 0)
