set -uo pipefail
export DISPATCH_TEST_LAZY_TEMPLATES=1
d=packages/envoy/internal/dispatch/processes
printf '%s' "$ZP" | base64 -d | gunzip > $d/zz_prune_test.go
run() { (cd packages/envoy && go test -count=1 -tags testhooks -timeout 15m -v -run "$2" ./internal/dispatch/processes) > /tmp/$1.log 2>&1; echo "RUN-SET $1 exit=$?"; grep -E '_test.go:|^(=== RUN|--- |\s+--- |PASS|FAIL|ok|panic|#)|\.go:[0-9]+:[0-9]+:' /tmp/$1.log | cut -c1-500 | tail -60; }
run head '^TestZTAReadmission'
python3 -I - "$d/processes.go" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
old="""	if err := lockInstanceRow(ctx, tx, id); err != nil {
		return nil, err
	}
	live, err := Live(ctx, tx)"""
assert s.count(old)==1
open(p,'w').write(s.replace(old,"	live, err := Live(ctx, tx)"))
PY
git diff --stat
run without-the-row-lock '^TestZTAReadmission'
run without-the-row-lock-own-tests '^Test[^Z]'
