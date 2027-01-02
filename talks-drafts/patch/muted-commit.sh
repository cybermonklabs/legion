# muted-commit.sh <base>: a control commit whose build answers muted: true on each thread of a project, never to merge
set -eu
cd /legion/scratch/tmp/join
F=packages/envoy/internal/dispatch/api/inbox/replies.go
T=$(mktemp -d -p /legion/scratch/tmp/talks); export GIT_INDEX_FILE=$T/index
git read-tree "$1"
git show "$1:$F" | python3 -I -c '
import sys
s=sys.stdin.read()
a="\trow.Version, row.Muted = &version, &muted\n"
assert s.count(a)==1
sys.stdout.write(s.replace(a,"\tmuted = true\n"+a))' > $T/f
git update-index --cacheinfo 100644,$(git hash-object -w $T/f),$F
git commit-tree "$(git write-tree)" -p "$1" -m "control, never to merge: this build answers muted: true on each thread of a project

INFRA-10516"
rm -r $T
