#!/usr/bin/env bash
# usage: push.sh <suffix>   head + the every-position proof, as scripts/zz-tester
set -euo pipefail
D=/legion/scratch/tmp/fd-tester7; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=$D/rf/index
base=33b362e84df4e478638c95e94222bcbfc7fac130; rm -f "$GIT_INDEX_FILE"; git read-tree "$base"
add() { git update-index --add --cacheinfo "$3,$(git hash-object -w "$1"),scripts/zz-tester/$2"; }
add $D/rf/everyposition.sh everyposition.sh 100755; add $D/rf/zz_tester_everyposition_test.go everyposition.go.txt 100644
add $D/rf/zz_tester_new.go.txt new.go.txt 100644; add $D/rf/zz_tester_old.go.txt old.go.txt 100644
c=$(git commit-tree "$(git write-tree)" -p "$base" -m "test(dispatch): scratch proof of INFRA-10507's tester, not for merge")
git push -f origin "$c:refs/heads/scratch/infra-10507-floor-drops-tester-$1" >&2; echo "$c" > $D/w/$1; echo "$c"
