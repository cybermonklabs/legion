# bash onto.sh <head sha>: puts the tester's tests (zz.go.txt) on top of a head and pushes scratch/INFRA-10507-tester-8.
set -e
K=$(cd "$(dirname "$0")" && pwd); W=$(mktemp -d); G=/legion/repos/github.com/cybermonklabs/legion/.git; H=$1
P=packages/envoy/cmd/dispatch; T=$P/twobuild_reference_queue_test.go; F=bazel/casecap/fragments/$P/dispatch_twobuild_previous_test.tsv
git -C $G cat-file -e $H 2>/dev/null || git -C $G fetch -q origin $H
git -C $G show $H:$T > $W/t.go; git -C $G show $H:$P/BUILD.bazel > $W/b; git -C $G show $H:$F > $W/c
grep -q '^	"time"$' $W/t.go || sed -i '0,/^	"testing"$/s//	"testing"\n	"time"/' $W/t.go
{ cat $W/t.go; echo; cat $K/zz.go.txt; } > $W/new.go; gofmt -w $W/new.go
python3 -I - $W/b <<'PY'
import re,sys
p=sys.argv[1]; s=open(p).read(); i=s.index('name = "dispatch_twobuild_previous_test"'); j=s.index('\n)\n',i)
b,n=re.subn(r'deadline = \d+','deadline = 280',s[i:j]); assert n==1,n
open(p,'w').write(s[:i]+b+s[j:])
PY
grep -oE '^func TestZZ[A-Za-z]+' $K/zz.go.txt | sed -E 's/^func (.*)$/["\1"]\t270/' | LC_ALL=C sort >> $W/c
export GIT_INDEX_FILE=$W/index; git -C $G read-tree $H
put() { b=$(git -C $G hash-object -w --stdin < $2); git -C $G update-index --add --cacheinfo 100644,$b,$1; }
put $T $W/new.go; put $P/BUILD.bazel $W/b; put $F $W/c
t=$(git -C $G write-tree)
c=$(printf 'scratch: tests of ref-queues by tester-8, not for merge\n\nLegion-Role: tester\n' | git -C $G -c user.name=legion-tester -c user.email=legion-tester@users.noreply.github.com commit-tree $t -p $H)
[ -n "$DRY" ] || git -C $G push -q origin +$c:refs/heads/scratch/INFRA-10507-tester-8 1>&2
echo $c; rm -rf $W
