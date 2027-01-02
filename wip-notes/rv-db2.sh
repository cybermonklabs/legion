# The revert with the emptied files: migrate and versions on three databases, then its server on (b) and (c).
set -u
V=$TMPDIR/og/rv; T=$TMPDIR/og/rt; R=/legion/workspaces/cybermonklabs/legion/infra-10514.old-gone; cd $V
[ "$(git -C $T rev-parse HEAD)" = "$(cat revert)" ] || { echo "the checkout is not the revert"; exit 1; }
build() { (cd $1/packages/envoy && go build -trimpath -o $V/$2 ./cmd/dispatch); echo "build $2: exit $?"; }
build $T dispatch-revert; rm -rf treeL; mkdir treeL; git -C $R archive $(cat landed) -- packages/envoy | tar -x -C treeL; build treeL dispatch-landed
url() { python3 -I -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$LEGION_TEST_PG_DSN" "$1"; }
q() { psql "$(url $1)" -v ON_ERROR_STOP=1 -X -At -c "$2"; }
mig() { DATABASE_URL="$(url $2)" ./$1 migrate > $V/$2.$1.log 2>&1; echo "$2: $1 migrate exit $?"; }
ver() { DATABASE_URL="$(url $2)" ./$1 versions > $V/$2.versions.log 2>&1; echo "$2: $1 versions exit $?, $(tail -1 $V/$2.versions.log)"; }
see() { echo "$1: view=$(q $1 "select to_regclass('public.answer_agreements') is not null") table=$(q $1 "select to_regclass('public.decision_keeps') is not null") of our three recorded=$(q $1 "select count(*) from schema_migrations where name ~ 'agreements_old_places_cut|drop_decision_keeps|graph_tuples_old_agreements'")"; }
for d in og_rv_never og_rv_whole og_rv_first; do psql "$LEGION_TEST_PG_DSN" -X -q -c "drop database if exists $d" -c "create database $d" 2>/dev/null; done
echo "(a)"; mig dispatch-revert og_rv_never; ver dispatch-revert og_rv_never; see og_rv_never
echo "(b)"; mig dispatch-landed og_rv_whole; see og_rv_whole; ver dispatch-revert og_rv_whole; mig dispatch-revert og_rv_whole; ver dispatch-revert og_rv_whole; see og_rv_whole
echo "(c)"; mig dispatch-revert og_rv_first; echo "rows of the emptied files taken out: $(q og_rv_first "with gone as (delete from schema_migrations where name ~ 'agreements_old_places_cut|drop_decision_keeps|graph_tuples_old_agreements' returning 1) select count(*) from gone")"
f=$(ls treeL/packages/envoy/internal/dispatch/store/migrations | grep agreements_old_places_cut.up.sql)
psql "$(url og_rv_first)" -X -q -v ON_ERROR_STOP=1 --single-transaction -f treeL/packages/envoy/internal/dispatch/store/migrations/$f; echo "the first file alone: exit $?"
psql "$(url og_rv_whole)" -X -q -c "copy (select * from schema_migrations where name = '$f') to stdout" | psql "$(url og_rv_first)" -X -q -c "copy schema_migrations from stdin"
see og_rv_first; ver dispatch-landed og_rv_first; mig dispatch-revert og_rv_first; ver dispatch-revert og_rv_first; see og_rv_first
git -C $R show $(cat landed):packages/envoy/cmd/dispatch/twobuild_agreements_test.go > $T/packages/envoy/cmd/dispatch/twobuild_agreements_test.go
cp $TMPDIR/og/zz_revert_test.go.txt $T/packages/envoy/cmd/dispatch/zz_revert_test.go
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" OG_DSN_WHOLE="$(url og_rv_whole)" OG_DSN_FIRST="$(url og_rv_first)"
(cd $T/packages/envoy && go test -tags "testhooks twobuild" ./cmd/dispatch -count=1 -v -timeout 15m -run '^TestTheRevertServesWhereTheDeletionRan$' > $V/serve.log 2>&1); echo "server: exit $?"
grep -a -E "^ *--- |^ok|^FAIL|zz_revert_test.go|twobuild_agreements_test.go|\.go:[0-9]+:[0-9]+: " $V/serve.log | cut -c1-260 | head -40
