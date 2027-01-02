#!/usr/bin/env bash
# cmp.sh <new head>: the own patch of the new head against that of the prepared commit
set -euo pipefail
cd "$LEGION_WORKSPACE"; H=$1; S=packages/envoy/internal/dispatch; PREP=81e8e1970b9b891087b66de385140b0658051bdc
git cat-file -e "$H^{commit}" 2>/dev/null || git fetch -q origin "$H"
git log -1 --format='%h parents %p | %s' "$H"; M=$(git merge-base "$H" origin/main); echo "holds main $M"
L=$(git merge-tree --write-tree --no-messages e737ab132f e096745652 | head -1); W=$(mktemp -d "$TMPDIR/rev10502/pd.XXXX")
git diff "$L" $PREP > "$W/o"; git diff "$M" "$H" > "$W/n"
python3 -I - "$W/o" "$W/n" <<'P'
import sys,difflib
def rd(p):
  d={};k=None
  for l in open(p,errors='replace'):
    if l.startswith('diff --git'): k=l.split(' b/')[-1].strip(); d[k]=[]
    elif k and l[0] in '+-' and not l.startswith(('---','+++')): d[k].append(l.rstrip("\n"))
  return d
a,b=rd(sys.argv[1]),rd(sys.argv[2]); print("files",len(a),len(b)); same=True
for k in sorted(set(a)|set(b)):
  if a.get(k)!=b.get(k):
    same=False; print("##",k)
    for l in difflib.unified_diff(a.get(k,[]),b.get(k,[]),lineterm="",n=0):
      if not l.startswith(("---","+++","@@")): print("  ",l[:400])
print("own patch identical" if same else "own patch differs as listed")
P
rm -r "$W"
echo "== conflict with main $(git rev-parse --short origin/main):"; git merge-tree --write-tree --name-only "$H" origin/main | grep CONFLICT || echo none
echo "== main e737ab132f..$(git rev-parse --short "$M") kinds, commands, tables"; git diff --name-status e737ab132f "$M" -- packages/contracts/src/dispatch-tools packages/envoy-client/src/dispatch-command-help.ts $S/store/migrations $S/graphstore $S/store/table_statements.txt packages/contracts/src/blocks | cat
git diff --no-renames --diff-filter=AM e737ab132f "$M" -- 'packages/envoy/**/*.go' | awk '/^\+\+\+ /{f=substr($0,7)} /^\+/{print f": "$0}' | grep -E "(insert into|update|copy) +(public\.)?((graph|workflow|priority)_(nodes|tuples)|refs|[a-z]*_?block_refs)\b|(FromKind|ToKind|Supertag): *\"|[^a-z]plant\(|set kind" | cut -d/ -f5- | cut -c1-230 | sort -u | head -20 || true
