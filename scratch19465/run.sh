#!/usr/bin/env bash
# Scratch for #19465 round 4 (INFRA-10310), not for merge. Usage: bash scratch19465/run.sh faults|rel-old|rel-new
#  faults:  one test binary of migration-rollback-check at this commit (the head plus Tester19465's fault switch),
#           run with no fault and under each of F01 F03 F06..F14 F18 (TESTER19465_FAULT).
#  rel-old: the release script with the replay, checker of 926183de (no way-back reading), at a synthetic previous
#           release whose migration's way back creates an unqualified PL/pgSQL function again, and a candidate
#           that adds the column of that name.
#  rel-new: the same at 5c5de2da (reads the ways back).
set -u
mode=${1:?mode}
root=$(pwd -P)
O=${TMPDIR:-/work/tmp}/s19465
mkdir -p "$O"
M=packages/daemon/internal/store/migrations
echo "ZZ MODE $mode HEAD $(git log -1 --format='%H %P')"
go version

summary() {
  local id=$1 rc=$2 log=$3
  echo "ZZ RESULT $id exit $rc pass $(grep -cE '^\s*--- PASS' "$log") fail $(grep -cE '^\s*--- FAIL' "$log")"
  grep -E '^\s*--- FAIL' "$log" | sed -E 's/^\s*--- FAIL: //; s/ \([0-9.]+s\)$//' | sed "s/^/ZZ FAIL $id /"
  grep -m3 -E '^panic:|^fatal error:' "$log" | sed "s/^/ZZ PANIC $id /"
}

if [ "$mode" = faults ]; then
  cd "$root/packages/daemon" || exit 3
  go test -c -o "$O/t.test" ./cmd/migration-rollback-check > "$O/build.log" 2>&1 || { echo "ZZ build failed"; sed 's/^/ZZ build /' "$O/build.log" | head -80; exit 3; }
  cd cmd/migration-rollback-check || exit 3
  env -u TESTER19465_FAULT "$O/t.test" -test.v -test.count=1 > "$O/none.log" 2>&1; summary none $? "$O/none.log"
  for id in F01 F03 F06 F07 F08 F09 F10 F11 F12 F13 F14 F18; do
    TESTER19465_FAULT=$id "$O/t.test" -test.v -test.count=1 > "$O/$id.log" 2>&1; summary "$id" $? "$O/$id.log"
  done
  echo "ZZ END $(date -u +%FT%TZ)"
  exit 0
fi

case $mode in
  rel-old) H=926183defde2ad47388e9c70d35eada255fb7f19 V=99.5.0 ;;
  rel-new) H=5c5de2dafa9d976249e17701af9a769b1032d1b7 V=99.6.0 ;;
  *) echo "ZZ unknown mode"; exit 3 ;;
esac
cd "$root" || exit 3
git config user.name scratch19465
git config user.email scratch19465@example.invalid
git cat-file -e "$H^{commit}" 2>/dev/null || git fetch -q --no-tags origin "$H"
W="$O/wt-$mode"
git worktree add -q --detach "$W" "$H" || exit 3
cat > "$W/$M/20270101000000_probe_g2_old.up.sql" <<'SQL'
-- Probe for #19465 G2, not for merge: the old function writes its parameter without a table name.
--
-- drop function if exists probe_g2_mark(text);
-- delete from schema_version where version = 20270101000000;
create function probe_g2_mark(probe_g2_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = probe_g2_key; end $$;
SQL
cat > "$W/$M/20270101000001_probe_g2_new.up.sql" <<'SQL'
-- Probe for #19465 G2, not for merge: the new function qualifies its parameter, and the way back puts the old one back.
--
-- create or replace function probe_g2_mark(probe_g2_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = probe_g2_key; end $$;
-- delete from schema_version where version = 20270101000001;
create or replace function probe_g2_mark(probe_g2_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = probe_g2_mark.probe_g2_key; end $$;
SQL
git -C "$W" add "$M" && git -C "$W" commit -q -m "scratch19465 previous release $V"
P=$(git -C "$W" rev-parse HEAD)
git tag -f "legion-v$V" "$P" > /dev/null
printf '%s\n' 'alter table issues add column probe_g2_key text;' > "$W/$M/20270101000100_probe_g2_column.up.sql"
git -C "$W" add "$M" && git -C "$W" commit -q -m "scratch19465 candidate"
C=$(git -C "$W" rev-parse HEAD)
echo "ZZ previous legion-v$V $P candidate $C"
s=$(date +%s)
(cd "$W" && timeout 3000 bash .github/scripts/release-check-daemon-rollback.sh "$V" "$C") > "$O/$mode.rel" 2>&1; rc=$?
echo "ZZ REL $mode exit $rc in $(( $(date +%s) - s ))s"
grep -E 'Daemon rollback check|tests passed|passed on both|a name that function|WAY BACK|cannot classify|record finding|No new daemon|--- FAIL|^FAIL|ambiguous|rollback replay|probe_g2' "$O/$mode.rel" | cut -c1-500 | sort | uniq -c | sort -rn | head -60 | sed "s/^/ZZ $mode | /"
tail -15 "$O/$mode.rel" | cut -c1-500 | sed "s/^/ZZ $mode tail | /"
echo "ZZ END $(date -u +%FT%TZ)"
