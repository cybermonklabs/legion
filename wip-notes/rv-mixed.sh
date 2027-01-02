# The revert where production has run the first file: that file as it landed, the two others empty. Uses the checkout rt at rv/revert.
set -u
V=$TMPDIR/og/rv; T=$TMPDIR/og/rt; R=/legion/workspaces/cybermonklabs/legion/infra-10514.old-gone; cd $V
rm -f $T/packages/envoy/cmd/dispatch/zz_revert_test.go; git -C $T checkout -q -f --detach $(cat revert) || exit 1; git -C $T log -1 --format='revert %h: %s'
bash $TMPDIR/og/rv-check.sh
build() { (cd $1/packages/envoy && go build -trimpath -o $V/$2 ./cmd/dispatch); echo "build $2: exit $?"; }
build $T dispatch-revert
for p in main:dispatch-base landed:dispatch-landed; do rm -rf tree; mkdir tree; git -C $R archive $(cat ${p%%:*}) -- packages/envoy packages/contracts | tar -x -C tree; build tree ${p#*:}; done; rm -rf tree
url() { python3 -I -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$LEGION_TEST_PG_DSN" "$1"; }
q() { psql "$(url $1)" -v ON_ERROR_STOP=1 -X -At -c "$2"; }
mig() { DATABASE_URL="$(url $2)" timeout 300 ./$1 migrate > $V/$2.$1.log 2>&1; echo "$2: $1 migrate exit $?"; }
ver() { DATABASE_URL="$(url $2)" ./$1 versions > $V/$2.versions.log 2>&1; echo "$2: $1 versions exit $?, $(tail -1 $V/$2.versions.log | cut -c1-60)"; }
see() { echo "$1: view=$(q $1 "select to_regclass('public.answer_agreements') is not null") table=$(q $1 "select to_regclass('public.decision_keeps') is not null") recorded: $(q $1 "select coalesce(string_agg(version::text, ' ' order by version), 'none') from schema_migrations where version between 20270102062300 and 20270102062302")"; }
for d in og_rv_first og_rv_new; do psql "$LEGION_TEST_PG_DSN" -X -q -c "drop database if exists $d" -c "create database $d" 2>/dev/null; done
echo "== (c), made by a real failure of the second file"
mig dispatch-base og_rv_first; see og_rv_first
(psql "$(url og_rv_first)" -X -q -c "set application_name = 'og_holder'" -c "begin; lock table public.artifacts in access share mode; select pg_sleep(1200)" >/dev/null 2>&1 &)
for i in 1 2 3 4 5 6 7 8 9 10; do [ "$(q og_rv_first "select count(*) from pg_locks l join pg_stat_activity a using (pid) where a.application_name = 'og_holder' and l.relation = 'public.artifacts'::regclass and l.granted")" = 1 ] && break; sleep 0.5; done
mig dispatch-landed og_rv_first; grep -a -i -E "lock timeout|20270102062301" og_rv_first.dispatch-landed.log | tail -2 | cut -c1-260
q og_rv_first "select 'holder ended: '||pg_terminate_backend(pid) from pg_stat_activity where application_name = 'og_holder'"; see og_rv_first
ver dispatch-revert og_rv_first; mig dispatch-revert og_rv_first; ver dispatch-revert og_rv_first; see og_rv_first
echo "== a new, empty database"
mig dispatch-revert og_rv_new; ver dispatch-revert og_rv_new; see og_rv_new
echo "== the schemas of both"
for d in og_rv_first og_rv_new; do pg_dump --schema-only --no-owner --no-privileges "$(url $d)" 2>$V/$d.dump.err | grep -v -E '^\\(un)?restrict' > $V/$d.sql; echo "$d: $(wc -l < $V/$d.sql) lines $(head -c 200 $V/$d.dump.err)"; done; diff $V/og_rv_first.sql $V/og_rv_new.sql > $V/schema.diff && echo "the same schema" || { echo "DIFFERENT: $(wc -l < $V/schema.diff) lines"; head -30 $V/schema.diff | cut -c1-200; }
git -C $R show $(cat landed):packages/envoy/cmd/dispatch/twobuild_agreements_test.go > $T/packages/envoy/cmd/dispatch/twobuild_agreements_test.go
cp $TMPDIR/og/zz_revert_test.go.txt $T/packages/envoy/cmd/dispatch/zz_revert_test.go
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" OG_DSN_FIRST="$(url og_rv_first)" OG_DSN_NEW="$(url og_rv_new)"; unset OG_DSN_NEVER OG_DSN_WHOLE
(cd $T/packages/envoy && go test -tags "testhooks twobuild" ./cmd/dispatch -count=1 -v -timeout 15m -run '^TestTheRevertServesWhereTheDeletionRan$' > $V/serve.log 2>&1); echo "server: exit $?"
grep -a -E "^ *--- |^ok|^FAIL|^ +(zz_revert_test|twobuild_agreements_test|readyz_test)\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: " $V/serve.log | cut -c1-300 | head -40
