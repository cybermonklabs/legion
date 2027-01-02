set -uo pipefail; w=$(mktemp -d); rc=0; out=/work/out/gen; mkdir -p $out
/work/bin/rt-npm-cache bun install --frozen-lockfile > $w/install.log 2>&1 || { tail -20 $w/install.log; exit 1; }
p=packages/envoy/internal/dispatch/pmdoc; cp -r $p/testdata $w/before; touch $w/mark; sleep 1
(cd $p/gen && bun run gen) > $w/gen.log 2>&1 || { tail -30 $w/gen.log; exit 1; }
find $p -newer $w/mark -type f -not -path '*/node_modules/*' | while read -r f; do b=$w/before/${f#$p/testdata/}; cmp -s "$f" "$b" && continue; echo "## changed: $f"; cp "$f" $out/; done
(cd $p/gen && bun run check) || rc=1
export GOWORK=off; (cd packages/envoy && go test -tags testhooks ./internal/dispatch/pmdoc/... > $w/go.log 2>&1) || { rc=1; grep -E '^ *--- FAIL|^FAIL|panic:|_test.go:[0-9]+:' $w/go.log | cut -c1-400 | head -60; }
tail -5 $w/go.log; exit $rc
