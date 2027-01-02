# Runs inside the Job, at main only: the links test as it is, then with an analyze of the two tables from another connection after the rows are
# written and before the timed statement, as autovacuum can do it. The last run counts how often autovacuum's settings let that happen.
set -u
M=ea013dd97fa45b46fcac7b610d68de8ce00c802c; top=$(git rev-parse --show-toplevel); P=./internal/dispatch/refs; R='^TestThousandsOfLinksAreWrittenInSeconds$'
cd "$top" && git fetch -q --depth 1 https://github.com/cybermonklabs/legion $M && git checkout -qf $M && echo "=== at $(git rev-parse HEAD)"
F=packages/envoy/internal/dispatch/refs/block_stale_links_test.go
run() { (cd packages/envoy && go test -race -tags testhooks -count=3 -v -timeout 10m -run "$R" $P) > /tmp/out 2>&1; echo "=== $1 exit $?"; grep -E '^ *--- |statement timeout|\.go:[0-9]+:[0-9]+' /tmp/out | cut -c1-220; }
run "main as it is"
python3 -I - "$F" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read(); a="\t\t\tif _, err := tx.Exec(ctx, `select set_config('plan_cache_mode', $1, true)"
assert s.count(a)==1
open(p,'w').write(s.replace(a,"\t\t\tif _, err := database.Pool.Exec(ctx, `analyze graph_nodes, block_refs`); err != nil {\n\t\t\t\tt.Fatal(err)\n\t\t\t}\n"+a))
PY
git diff --stat; run "main with an analyze after the rows are written"
