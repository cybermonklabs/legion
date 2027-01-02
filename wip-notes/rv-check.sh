# The required check of the migrations, as the bazel target runs it, with the landed commit as the base.
set -u
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone; V=$TMPDIR/og/rv; L=$(cat $V/landed)
DIRS="packages/envoy/internal/dispatch/store/migrations packages/envoy/internal/cipher/store/migrations packages/envoy/internal/broker/store/migrations packages/envoy/internal/dispatch/telemetry/schema packages/envoy/internal/cipher/logindb/migrations"
out() { rm -rf "$2"; mkdir -p "$2"; for d in $DIRS; do git cat-file -e "$1:$d" 2>/dev/null && git archive "$1" -- $d | tar -x -C "$2"; done; }
src() { rm -rf "$2"; mkdir -p "$2"; git archive "$1" -- packages/envoy | tar -x -C "$2"; }
B=$V/base; rm -rf $B; mkdir -p $B; out $L $B/files; echo base > $B/state; for d in $DIRS; do echo "$d/"; done > $B/paths; echo '*.up.sql' > $B/names
git ls-tree -r -z --name-only $L | grep -z '\.up\.sql$' > $B/named
check() { src $(cat $V/$1) $V/tree$2; (cd $V/tree$2/packages/envoy && go build -trimpath -o $V/edited$2 ./internal/pgmigrate/cmd/edited-migrations) && (cd $V/tree$2 && $V/edited$2 --base-state $B/state); echo "== $1: exit $?"; }
check revert--no-entries 0 > $V/check0.log 2>&1; grep -E "version 20270102|NOT OK|: ok|exit" $V/check0.log | cut -c1-260
grep -o -E '20270102[0-9]{6}_[a-z_]+\.up\.sql sha256:[0-9a-f]{64}' $V/check0.log | sort -u > $V/identities; cat $V/identities
bash $TMPDIR/og/revert.sh $L $L none
check revert 1 > $V/check1.log 2>&1; grep -i -E "dispatch|withdrawn|NOT OK|: ok|exit" $V/check1.log | cut -c1-260
(cd $V/tree1/packages/envoy && go test -trimpath -count=1 ./internal/pgmigrate/cmd/edited-migrations 2>&1 | tail -5)
git diff --stat $(cat $V/main) $(cat $V/revert) | cat
