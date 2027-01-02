#!/usr/bin/env bash
# join.sh <rest sha> : joins it with go-copy-rest's head at origin as a scratch commit, prints the sha
set -euo pipefail
C=/legion/workspaces/cybermonklabs/legion/infra-10563.editor-reader W=$TMPDIR/er/work/join S=$1; mkdir -p $W
R=refs/remotes/origin/legion/INFRA-10563.go-copy-rest; git -C $C fetch -q --no-write-fetch-head origin refs/heads/legion/INFRA-10563.go-copy-rest:$R; G=$(git -C $C rev-parse $R); echo "go-copy-rest $G" >&2
git -C $C merge-tree --write-tree --name-only $S $G > $W/mt || true; T=$(head -1 $W/mt); sed -n '2,/^$/p' $W/mt >&2
F=packages/envoy/internal/dispatch/pmdoc/BUILD.bazel; git -C $C show $T:$F > $W/B
python3 - $W/B <<'PY'
import re,sys
p=sys.argv[1]; s=open(p).read()
def both(m): return ''.join(sorted((m[1]+m[2]).splitlines(True)))
s=re.sub(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',both,s,flags=re.S); open(p,'w').write(s)
PY
export GIT_INDEX_FILE=$W/index; git -C $C read-tree $T; git -C $C update-index --cacheinfo 100644,$(git -C $C hash-object -w $W/B),$F; JT=$(git -C $C write-tree)
git -C $C commit-tree $JT -p $S -p $G -F $W/msg
