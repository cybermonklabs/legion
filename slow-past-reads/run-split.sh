set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/tmp/bun-install.log 2>&1 || true
mkdir -p /work/out; A=packages/envoy/internal/dispatch/api
cat > /work/out/split.txt <<'GO'
@@ the text of zz_split_test.go.txt @@
GO
cat > /work/out/bind.txt <<'GO'
package asof

import (
	"sync/atomic"
	"time"
)

var zzTook, zzCount atomic.Int64

func ZZTake() (time.Duration, int64) { return time.Duration(zzTook.Swap(0)), zzCount.Swap(0) }

func Bind(sql string, cut Cut) (string, error) {
	begun := time.Now()
	bound, err := zzBind(sql, cut)
	zzTook.Add(int64(time.Since(begun)))
	zzCount.Add(1)
	return bound, err
}
GO
git cat-file -e "6ba362aacc71ab1e5077bdab5c8e91b0bccf79fa^{tree}" 2>/dev/null || for k in 1 2 3 4; do git fetch -q --no-tags --depth=1 https://github.com/cybermonklabs/legion.git 6ba362aacc71ab1e5077bdab5c8e91b0bccf79fa && break; sleep 10; done
for c in main:6ba362aacc71ab1e5077bdab5c8e91b0bccf79fa head:1d21dcb558ed3475ffd1dc250610c21fb2683e3c; do n=${c%%:*}; git checkout -q -f ${c#*:} || exit 1; cp /work/out/split.txt $A/zz_split_test.go; cp /work/out/bind.txt $A/../asof/zz_bind.go; sed -i 's/^func Bind(sql string, cut Cut)/func zzBind(sql string, cut Cut)/' $A/../asof/bind.go; grep -c '^func zzBind(' $A/../asof/bind.go; (cd packages/envoy && go test -c -o /work/out/$n.test ./internal/dispatch/api/) || exit 1; rm -f $A/zz_split_test.go $A/../asof/zz_bind.go; done
one() { n=$1; w=$2; git checkout -q -f $3; (cd $A && ZZ_SIDE=$n ZZ_SCALE=$4 ZZ_TURNS=$5 timeout $6 /work/out/$n.test -test.v -test.timeout 0 -test.run '^TestZZSplit$' > /work/out/$n-$w.log 2>&1); c=$?; echo "NAMED $n $w exit $c"; tr -d '\026' < /work/out/$n-$w.log | grep -aE '^ZZ|zz_split_test\.go:[0-9]+: |^panic|^--- ' | grep -av 'cloned from' | sed 's/^/NAMED /' | cut -c1-330; return $c; }
one main smoke 6ba362aacc71ab1e5077bdab5c8e91b0bccf79fa 0.02 1 900 || exit 1; one head smoke 1d21dcb558ed3475ffd1dc250610c21fb2683e3c 0.02 1 900 || exit 1
rc=0; one main full 6ba362aacc71ab1e5077bdab5c8e91b0bccf79fa 1 5 3600 || rc=1; one head full 1d21dcb558ed3475ffd1dc250610c21fb2683e3c 1 5 3600 || rc=1
rm -f /work/out/*.test; echo "NAMED done rc $rc"; exit $rc
