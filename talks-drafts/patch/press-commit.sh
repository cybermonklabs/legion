# press-commit.sh <base>: a commit with the press of 1,000 conversations, never to merge
set -e
cd /legion/scratch/tmp/join
B=$1; W=$(mktemp -d -p /legion/scratch/tmp/talks); export GIT_INDEX_FILE=$W/index
D=packages/envoy/internal/dispatch/api/tests/inbox
git read-tree "$B"
git update-index --add --cacheinfo 100644,$(git hash-object -w /legion/scratch/tmp/talks/patch/zz_press_test.go.txt),$D/zz_press_test.go
git commit-tree "$(git write-tree)" -p "$B" -m "scratch, never to merge: one press of a person with 1,000 conversations

INFRA-10516"
rm -r $W
