#!/usr/bin/env bash
# Puts the form on the tree in which a row about a pull request takes its keys from the item alone, renders every stage and
# leaves the whole change as a patch. Then:
#   cases     writes the same cases on the schemas before and after it and compares each stored key.
#   overlaps  writes a row and what it finds by a value at the same time, in every order, and compares the keys after both.
#   tests     runs the tests that it touches. One that fails runs once more without the form, and counts only if it passes there.
#   measure   times the writes of a pull request at production's size, and what the locks cost.
# Each comparison also runs on a form without the part that it has to notice, and fails where it finds nothing there.
#
# repair.patch alone is the tree before the form: there an item has every stored commit already. ITEM_PACK is the folder of
# the files, ITEM_OUT the folder that gets the patches and the logs, and ITEM_STEPS takes a part of render, cases, overlaps,
# tests and measure, in this order. A tree that holds the rendered form takes overlaps, tests and measure without render.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
pack=${ITEM_PACK:-$root/.measure/item-alone}
out=${ITEM_OUT:-${1:-$TMPDIR/item-alone-out}}; mkdir -p "$out"
steps=" ${ITEM_STEPS:-render cases overlaps tests measure} "
receipts=${LEGION_E2E_CASE_RECEIPTS:-/dev/null}
work=$(mktemp -d "$TMPDIR/item-alone.XXXXXX")
here=$(dirname "$(readlink -f "$0")"); envoy=$root/packages/envoy; store=$envoy/internal/dispatch/store
today=item_today form=item_form without=item_without
finish() { rm -f "$store/zz_render_test.go" "$root/.item-alone-tests.tsv"; [ ! -d "$work/bare" ] || git -C "$root" worktree remove --force "$work/bare"; for name in $without $today $form; do psql "$DATABASE_URL" -qc "drop database if exists $name with (force)" 2>/dev/null; done; rm -rf "$work"; }
trap finish EXIT
wants() { [[ $steps == *" $1 "* ]]; }
say() { echo "== $1, after ${SECONDS}s"; }

version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) echo version >>"$receipts" ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
echo "TREE $(git -C "$root" rev-parse HEAD) CPUS $(nproc)"
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL LEGION_TEST_PG_DSN=$DATABASE_URL GOFLAGS=${GOFLAGS:--p=8} GOMEMLIMIT=${GOMEMLIMIT:-12GiB}
at() { python3 -c 'import sys; from urllib.parse import urlsplit, urlunsplit; print(urlunsplit(urlsplit(sys.argv[1])._replace(path="/" + sys.argv[2])))' "$DATABASE_URL" "$1"; }

# schema <database>: the migrations of the tree as it stands, and the rows of the fixture.
schema() {
  go -C "$envoy" build -o "$work/migrate" ./cmd/dispatch-migrate || return 1
  psql "$DATABASE_URL" -qc "drop database if exists $1 with (force)" -c "create database $1" || return 1
  "$work/migrate" -database-url "$(at "$1")" >"$out/$1.migrate.log" 2>&1 || { tail -20 "$out/$1.migrate.log"; return 1; }
  psql "$(at "$1")" -qX -v ON_ERROR_STOP=1 -f "$pack/fixture.sql" -c 'select count(settle_pull_request_item_claim_marks(repo, number)) from (select distinct repo, number from pull_request_item_claim_marks) owed' >"$out/$1.fixture.log" 2>&1 || { tail -20 "$out/$1.fixture.log"; return 1; }
  echo "MIGRATED $1: $(psql "$(at "$1")" -Atc 'select count(*), max(version) from schema_migrations')"
}

# patched <patch>: applies the patch, and renders the item stage, which delivery writes and the later stages of the store read.
patched() {
  git -C "$root" add -A packages/envoy
  git -C "$root" apply --index "$pack/$1" || { echo "$1 does not apply"; return 1; }
  go -C "$envoy" test -c -vet=off -gcflags=-e -o "$work/delivery.test" ./internal/dispatch/delivery || return 1
  (cd "$envoy/internal/dispatch/delivery" && "$work/delivery.test" -test.v -test.run '^TestTheItemClaimMigrationIsItsRenderers$' -update-item-claims) >"$out/$1.items.log" 2>&1
  grep -q -- '--- PASS: TestTheItemClaimMigrationIsItsRenderers ' "$out/$1.items.log" || { tail -30 "$out/$1.items.log"; return 1; }
}

# render <name>: renders the store's stages. A stage reads the files of the stages before it, some from the binary's own copy.
# So a second pass, built from the files of the first, has to change nothing.
render() {
  local pass built
  for pass in 1 2; do
    cp "$pack/zz_render_test.go.txt" "$store/zz_render_test.go"
    go -C "$envoy" test -c -vet=off -gcflags=-e -o "$work/store.test" ./internal/dispatch/store; built=$?
    rm -f "$store/zz_render_test.go"
    [ "$built" = 0 ] || return 1
    (cd "$store" && "$work/store.test" -test.v -test.run '^TestZZRender$') >"$out/$1.render-$pass.log" 2>&1
    grep -q -- '--- PASS: TestZZRender ' "$out/$1.render-$pass.log" || { tail -30 "$out/$1.render-$pass.log"; return 1; }
    echo "RENDER $1, pass $pass: $(grep -cE 'CHANGED|STALE' "$out/$1.render-$pass.log") files"
  done
  sed -nE 's/.*: ((CHANGED|STALE) .*)/\1/p' "$out/$1.render-1.log"
  ! grep -qE 'CHANGED|STALE' "$out/$1.render-2.log" || { echo "the second pass still changes a file"; return 1; }
}

# leave <patch> <tree>: what the working tree holds beyond <tree>, a tree object that git write-tree gave.
leave() {
  git -C "$root" add -A packages/envoy && git -C "$root" diff --cached --binary "$2" -- packages/envoy >"$out/$1"
  echo "PATCH $1 $(wc -c <"$out/$1") bytes, $(git -C "$root" diff --cached --name-only "$2" -- packages/envoy | wc -l) files"
}

# compared <database a> <database b> <log>
compared() { python3 "$pack/cases.py" "$(at "$1")" "$(at "$2")" >"$out/$3" 2>&1; local ended=$?; grep -E '^(X|CASES)|ERROR|Error' "$out/$3" | cut -c1-600; return "$ended"; }

# listed <log> <tree>: runs the tests of <tree>/.item-alone-tests.tsv, and fails too where one is skipped or is not there.
listed() {
  (cd "$2" && LEGION_E2E_CASE_RECEIPTS=/dev/null LISTED_TESTS=.item-alone-tests.tsv bash "$here/run-listed-go-tests.sh") >"$out/$1" 2>&1
  local ended=$?
  [ "$ended" = 0 ] && ! grep -qP '^TEST\t(?!pass)' "$out/$1"
}

# tested: runs the tests of the form, and what fails of them on the tree without the form.
tested() {
  cp "$pack/tests.tsv" "$root/.item-alone-tests.tsv"
  listed tests.txt "$root" && { echo "TESTS: all $(grep -cP '^TEST\tpass\t' "$out/tests.txt") pass"; return 0; }
  grep -vP '^TEST\tpass\t' "$out/tests.txt"
  echo "TESTS: $(grep -cP '^TEST\tpass\t' "$out/tests.txt") pass, $(grep -cP '^TEST\t(?!pass)' "$out/tests.txt") do not"
  grep -qP '^TEST\t(?!pass)' "$out/tests.txt" || return 1
  say "the tests that fail, without the form"
  git -C "$root" worktree add -q --detach "$work/bare" HEAD || return 1
  grep -P '^TEST\t(?!pass)' "$out/tests.txt" | awk -F'\t' '{ names[$3] = names[$3] (names[$3] ? "|" : "") $4 } END { for (name in names) print name "\t" names[name] "\t25m" }' >"$work/bare/.item-alone-tests.tsv"
  listed tests-without.txt "$work/bare"
  # A test that is missing without the form is new with it, so its failure is the form's.
  local failed='s/^== FAILED [^ ]+ //p;s/^TEST\t(skip)\t[^\t]*\t([^\t]*).*/\2/p' absent='s/^TEST\tmissing\t[^\t]*\t([^\t]*).*/\1/p'
  sed -nE "$failed;$absent" "$out/tests.txt" | sort -u >"$work/with"
  { sed -nE "$failed" "$out/tests-without.txt"; sed -nE 's/^TEST\tfail\t[^\t]*\t([^\t]*).*/\1/p' "$out/tests-without.txt"; } | sort -u >"$work/without"
  sed 's/^/FAILS WITHOUT THE FORM TOO: /' < <(comm -12 "$work/with" "$work/without")
  sed 's/^/FAILS BY THE FORM: /' < <(comm -23 "$work/with" "$work/without") | tee "$work/ours"
  [ ! -s "$work/ours" ] && [ -s "$work/with" ]
}

# lacking <sql>: makes $without, the schema of the form after the sql took a part away.
lacking() { psql "$DATABASE_URL" -qc "drop database if exists $without with (force)" -c "create database $without template $form" && psql "$(at $without)" -qc "$1"; }

# control <what is missing> <log> <pattern> <command...>: passes where the command, on $without, finds what the pattern says.
control() {
  local missing=$1 log=$out/$2 pattern=$3; shift 3
  "$@" >"$log" 2>&1
  if grep -qE "$pattern" "$log"; then echo "CONTROL without $missing: $(tail -1 "$log")"; else echo "CONTROL FAILED: nothing is found without $missing"; tail -5 "$log"; return 1; fi
}

status=0
if wants render; then
  start=$(git -C "$root" add -A packages/envoy && git -C "$root" write-tree) || exit 1
  say "the tree before the form"; patched repair.patch || exit 1
  if wants cases; then schema $today || exit 1; fi
  say "the form"; patched form.patch && render form && leave form.rendered.patch "$start" || exit 1
  echo render >>"$receipts"
fi
if wants cases || wants overlaps || wants measure; then say "the schema of the form"; schema $form || exit 1; fi
if wants cases; then
  say "the cases, before beside after"; good=1
  compared $today $form cases.txt || { good=0; grep -A12 -E '^X|STALE b' "$out/cases.txt" | head -80 | cut -c1-500; }
  lacking 'alter table pull_request_item_heads disable trigger zz_row_security_propagate' || exit 1
  ONLY=1 control "what passes the keys of a new commit on" cases-deaf.txt '^X' python3 "$pack/cases.py" "$(at $form)" "$(at $without)" || good=0
  lacking 'drop trigger pull_request_items_item_heads on pull_request_items' || exit 1
  ONLY=6m control "the stored commits of a new item" cases-forgetful.txt '^X LOST b 6m' python3 "$pack/cases.py" "$(at $form)" "$(at $without)" || good=0
  if [ "$good" = 1 ]; then echo cases >>"$receipts"; else status=1; fi
fi
if wants overlaps; then
  say "writes that overlap"; good=1
  python3 "$pack/overlaps.py" "$(at $form)" >"$out/overlaps.txt" 2>&1 || good=0
  cut -c1-300 "$out/overlaps.txt"
  while read -r way table; do
    lacking "drop trigger ${table}_value_lock on $table" || exit 1
    control "the lock by $way" "overlaps-without-$way.txt" '^OVERLAPS [0-9]+ compared, [1-9]' python3 "$pack/overlaps.py" "$(at $without)" "$way" || good=0
  done <<<$'commit pull_request_item_heads\nnumber pull_request_items\nkey issues\naddress issue_external_links'
  if [ "$good" = 1 ]; then echo overlaps >>"$receipts"; else status=1; fi
fi
if wants tests; then say "the tests of the form"; if tested; then echo tests >>"$receipts"; else status=1; fi; fi
if wants measure; then
  say "what the locks cost"; good=1
  lacking 'select 1' >/dev/null || exit 1
  python3 "$pack/lockcost.py" "$(at $form)" "$(at $without)" 2>&1 | tee "$out/lockcost.txt"; [ "${PIPESTATUS[0]}" = 0 ] || good=0
  lacking 'select 1' >/dev/null || exit 1
  python3 "$pack/guardcost.py" "$(at $without)" 2>&1 | tee "$out/guardcost.txt"; [ "${PIPESTATUS[0]}" = 0 ] || good=0
  say "the writes at production's size"
  LEGION_E2E_CASE_RECEIPTS=/dev/null bash "$here/measure-pushes.sh" >"$out/measure.txt" 2>&1 || { good=0; tail -60 "$out/measure.txt" | cut -c1-900; }
  sed -n "/^== production's counts/,\$p" "$out/measure.txt" >"$out/measure-full.txt"
  grep -E '^(MACHINE|SEEDED|KEYED|KEYS|STAMPS|COMMITS|FILL|MEASURED)' "$out/measure-full.txt" | cut -c1-420
  held=$(grep -cE '^MEASURED .*: held$' "$out/measure-full.txt"); broken=$(grep -cE '^MEASURED .*: BROKEN$' "$out/measure-full.txt")
  echo "LIMITS $held held, $broken broken"
  [ "$held" -gt 0 ] && [ "$broken" = 0 ] || good=0
  if [ "$good" = 1 ]; then echo measure >>"$receipts"; else status=1; fi
fi
say "the end"
exit "$status"
