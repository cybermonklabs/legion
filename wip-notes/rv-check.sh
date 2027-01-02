# The program behind //packages/envoy:edited_migrations on the revert in the checkout rt, with the landed commit as the base.
set -u
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone; V=$TMPDIR/og/rv; L=$(cat $V/landed); T=$TMPDIR/og/rt
DIRS="packages/envoy/internal/dispatch/store/migrations packages/envoy/internal/cipher/store/migrations packages/envoy/internal/broker/store/migrations packages/envoy/internal/dispatch/telemetry/schema packages/envoy/internal/cipher/logindb/migrations"
B=$V/base; rm -rf $B; mkdir -p $B/files; for d in $DIRS; do git cat-file -e "$L:$d" 2>/dev/null && git archive $L -- $d | tar -x -C $B/files; done
echo base > $B/state; for d in $DIRS; do echo "$d/"; done > $B/paths; echo '*.up.sql' > $B/names; git ls-tree -r -z --name-only $L | grep -z '\.up\.sql$' > $B/named
(cd $T/packages/envoy && go build -trimpath -o $V/edited ./internal/pgmigrate/cmd/edited-migrations) || exit 1
run() { (cd $1 && $V/edited --base-state $B/state) > $V/$2.log 2>&1; echo "== $2: exit $?"; grep -E "edited-migrations: dispatch|REFUSED|NOT OK|: ok$" $V/$2.log | cut -c1-300; }
run $T check-emptied
K=$V/control; rm -rf $K; mkdir -p $K; git -C $T archive HEAD -- packages/envoy/internal packages/envoy/go.mod | tar -x -C $K
f=$(ls $K/packages/envoy/internal/dispatch/store/migrations/*_drop_decision_keeps.up.sql); sed -i '/^-- replaces:/d' $f; run $K control-one-file-without-its-replaces-line
rm -rf $K $V/edited
