# schema-same.sh <older commit> <tree directory of the new build>: a new database and one that came from the older build must end with the same schema.
set -u
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone; S=$TMPDIR/og/ss; rm -rf $S; mkdir -p $S/old; O=$(git rev-parse --verify "$1^{commit}"); git archive $O -- packages/envoy | tar -x -C $S/old
for b in "old $S/old" "new $2"; do set -- $b; (cd $2/packages/envoy && go build -trimpath -o $S/$1.bin ./cmd/dispatch); echo "build $1: exit $?"; done
url() { python3 -I -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$LEGION_TEST_PG_DSN" "$1"; }
mig() { DATABASE_URL="$(url $2)" $S/$1.bin migrate > $S/$2.$1.log 2>&1; echo "$2: $1 migrate exit $?"; }
dump() { pg_dump --schema-only "$(url $1)" | grep -v -E '^\\(un)?restrict ' > $S/$2.sql; echo "$2: $(wc -l < $S/$2.sql) lines"; psql "$(url $1)" -X -At -c "select version from schema_migrations where name ~ 'agreements_old_places_cut|drop_decision_keeps|graph_tuples_old_agreements' order by applied_at, version" | tr '\n' ' '; echo; }
for d in og_ss_empty og_ss_older; do psql "$LEGION_TEST_PG_DSN" -X -q -c "drop database if exists $d" -c "create database $d" 2>/dev/null; done
mig new og_ss_empty; dump og_ss_empty empty
mig old og_ss_older; dump og_ss_older older-before; mig new og_ss_older; dump og_ss_older older
diff $S/empty.sql $S/older.sql > $S/diff.txt; echo "schema of the two: diff exit $?, $(wc -l < $S/diff.txt) lines"; head -20 $S/diff.txt
echo "control, the older database before our files: $(diff $S/empty.sql $S/older-before.sql | grep -c '^[<>]') lines differ"
for d in og_ss_empty og_ss_older; do psql "$LEGION_TEST_PG_DSN" -X -q -c "drop database $d"; done; rm -f $S/*.bin; rm -rf $S/old
