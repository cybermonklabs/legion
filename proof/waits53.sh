set -u
echo "$PROBE" | base64 -d | gzip -d > /tmp/probe53.py; echo "$MODEL" | base64 -d | gzip -d > /tmp/model_test.go
S=packages/envoy/internal/dispatch/store
turn() { # name commit model?
	git checkout -qf . ; git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git checkout -qf "$2" || { echo "NO $1"; return; }
	echo "=== $1 $2 $(date +%T)"
	[ "$3" = fixed ] && cp /tmp/model_test.go $S/turn_order_test.go
	python3 -I /tmp/probe53.py model && (cd packages/envoy && go test -count=1 -v -tags testhooks -timeout 20m -run '^TestEachTurnGoesInAnyOrderOfWritesAndSteps$' ./internal/dispatch/store) 2>&1 | grep -E 'MODEL|^--- |_test.go:|^FAIL|\.go:' | cut -c1-300 | head -8
	python3 -I /tmp/probe53.py batches 2>&1 | tail -1; for n in 1 2 3; do
		(cd packages/envoy && go test -count=1 -v -tags testhooks -timeout 10m -run '^TestAPassEndsBesideAPersonWhoTypesOnAfterEachPause$' ./internal/dispatch/docs) > /tmp/$1-$n.out 2>&1
		echo "--- $1 pass $n: $(grep -cE '^BATCH' /tmp/$1-$n.out) batches; $(grep -E '^ *--- |edits' /tmp/$1-$n.out | tr '\n' ' ' | cut -c1-300)"; [ $n = 1 ] && grep -E '^BATCH|\.go:[0-9]+:[0-9]+' /tmp/$1-$n.out | head -45
	done
}
turn before "$BEFORE" as-is; turn after "$AFTER" fixed; turn main "$MAINC" as-is
echo "=== all ran $(date +%T)"
