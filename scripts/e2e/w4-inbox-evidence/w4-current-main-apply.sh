#!/usr/bin/env bash
set -euo pipefail
base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
patch="${W4_SOURCE_PATCH:?}"
scratch=$(mktemp -d "$PWD/.git/w4-current-main.XXXXXXXX")
printf '%s\n' "$scratch"
GIT_INDEX_FILE="$scratch/index" git read-tree "$base"
rc=0
GIT_INDEX_FILE="$scratch/index" git apply --cached --3way --whitespace=nowarn "$patch" > "$scratch/apply.log" 2>&1 || rc=$?
GIT_INDEX_FILE="$scratch/index" git ls-files -u > "$scratch/index-conflicts.tsv"
python3 - "$scratch" "$rc" <<'PY'
import collections, pathlib, sys
root = pathlib.Path(sys.argv[1]); status = int(sys.argv[2])
lines = (root / 'apply.log').read_text().splitlines()
conflicts = {line.split('\t', 1)[1] for line in (root / 'index-conflicts.tsv').read_text().splitlines()}
print(f'git apply exit={status}; decoded {len(lines)} diagnostic lines; unmerged paths={len(conflicts)}')
print('Unmerged by kind:', dict(collections.Counter('recording' if '/__recordings__/' in path else 'source or test' for path in conflicts)))
for line in lines:
    if line.startswith(('error:', 'Falling back')):
        print(line)
for path in sorted(conflicts):
    if '/__recordings__/' not in path:
        print(path)
if not lines and status:
    raise SystemExit('UNKNOWN: failed application produced no diagnostic')
PY
exit "$rc"
