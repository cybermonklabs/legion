# usage: pushthree.sh <suffix>   pushes the three carried commits to infra-8402/words-{asks,quotes,checks}-<suffix> and makes them the current ones
set -uo pipefail
readarray -t n < $TMPDIR/rw/rebased; G=/legion/repos/github.com/cybermonklabs/legion/.git; i=0
for k in asks quotes checks; do for t in 1 2 3 4; do FORCE=1 bash $TMPDIR/tinypush.sh ${n[$i]} infra-8402/words-$k-$1 && break; done; i=$((i+1)); done
echo ${n[0]} > $TMPDIR/rw/asks3.sha; echo ${n[1]} > $TMPDIR/rw/quotes3.sha; echo ${n[2]} > $TMPDIR/rw/checks.sha
git --git-dir=$G rev-parse ${n[0]}^ > $TMPDIR/rw/base.sha; echo infra-8402/words-checks-$1 > $TMPDIR/rw/checks.branch
rm -rf /tmp/rw11/tree.old; mv /tmp/rw11/tree /tmp/rw11/tree.old; mkdir -p /tmp/rw11/tree
git --git-dir=$G archive ${n[2]} packages/envoy/internal/dispatch $(git --git-dir=$G diff --name-only --diff-filter=A ${n[1]} ${n[2]} -- packages/envoy/.changes) | tar xf - -C /tmp/rw11/tree
git --git-dir=$G diff --name-only ${n[1]} ${n[2]} > $TMPDIR/rw/checks.files; wc -l < $TMPDIR/rw/checks.files
