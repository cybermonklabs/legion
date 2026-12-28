set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/tmp/bun-install.log 2>&1 || true
mkdir -p /work/out; A=packages/envoy/internal/dispatch/api
[ "$(git rev-parse HEAD)" = d60a27bcee571d0f5fb159b1aa359014a2927247 ] || exit 1
cat > $A/zz_readers_test.go <<'GO'
@@ the text of zz_readers_test.go.txt @@
GO
sed -i 's/store.HistoryFillOptions{}/store.HistoryFillOptions{Width: 20_000}/' $A/as_of_cost_test.go
(cd packages/envoy && go test -c -o /work/out/api.test ./internal/dispatch/api/) || exit 1
one() { (cd $A && ZZ_SCALE=$2 ZZ_TURNS=$3 ZZ_OUT=/work/out/$1 timeout $4 /work/out/api.test -test.v -test.timeout 0 -test.run '^TestZZReaders$' > /work/out/$1.log 2>&1); c=$?; echo "NAMED $1 exit $c"; tr -d '\026' < /work/out/$1.log | grep -aE '^ZZ(STATUS|STAGE|CORPUS|ATTEMPTS|PAYLOADS|READ|PLAN|TOP)|zz_readers_test\.go|^panic|as_of_cost_test.go|^--- ' | sed 's/^/NAMED /' | cut -c1-420; return $c; }
one smoke 0.02 1 900 || exit 1
one full 1 5 9000; c=$?
df -h /work | tail -1; gzip -9 /work/out/*.plans; rm -f /work/out/api.test; exit $c
