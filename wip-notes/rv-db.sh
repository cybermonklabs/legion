# The revert's own binary on three databases: the deletion never ran, ran whole, ran its first file only.
set -u
V=$TMPDIR/og/rv; cd $V; R=/legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
build() { (cd $1/packages/envoy && go build -trimpath -o $V/$2 ./cmd/dispatch); echo "build $2: exit $?"; }
build tree1 dispatch-revert; rm -rf treeL; mkdir treeL; git -C $R archive $(cat landed) -- packages/envoy | tar -x -C treeL; build treeL dispatch-landed
ADMIN=$LEGION_TEST_PG_DSN; url() { python3 -I -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$ADMIN" "$1"; }
q() { psql "$(url $1)" -v ON_ERROR_STOP=1 -X -At -c "$2"; }
mig() { DATABASE_URL="$(url $2)" ./$1 migrate > $V/$2.$1.log 2>&1; echo "$2: $1 migrate exit $?"; }
see() { echo "$1: view=$(q $1 "select to_regclass('public.answer_agreements') is not null") table=$(q $1 "select to_regclass('public.decision_keeps') is not null") agreements=$(q $1 "select to_regclass('public.agreements') is not null") deletion files recorded=$(q $1 "select count(*) from schema_migrations where version between 20270102062300 and 20270102062302")"; DATABASE_URL="$(url $1)" ./dispatch-revert versions > $V/$1.versions.log 2>&1; echo "$1: versions exit $?"; grep -E "2027010206230" $V/$1.versions.log | cut -c1-200; }
for d in og_rv_never og_rv_whole og_rv_first; do psql "$ADMIN" -X -q -c "drop database if exists $d" -c "create database $d"; done
mig dispatch-revert og_rv_never; see og_rv_never
mig dispatch-landed og_rv_whole; mig dispatch-revert og_rv_whole; see og_rv_whole
mig dispatch-revert og_rv_first
f=20270102062300_agreements_old_places_cut.up.sql
psql "$(url og_rv_first)" -X -q -v ON_ERROR_STOP=1 --single-transaction -f treeL/packages/envoy/internal/dispatch/store/migrations/$f; echo "first file by hand: exit $?"
psql "$(url og_rv_whole)" -X -q -c "copy (select * from schema_migrations where version = 20270102062300) to stdout" | psql "$(url og_rv_first)" -X -q -c "copy schema_migrations from stdin"
mig dispatch-revert og_rv_first; see og_rv_first
echo "-- the deletion again with its old files, after the revert"; mig dispatch-landed og_rv_first; see og_rv_first
