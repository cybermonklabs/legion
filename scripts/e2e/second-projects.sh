#!/usr/bin/env bash
# Puts the rule for second projects on the tree, renders the store's stages, and leaves the whole change as a patch. Then
# it times 1,000 links and three counts on the schema before and after, and runs the tests that the rule touches.
#
# SECOND_PACK is the folder of its files, SECOND_OUT the folder that gets the patch and the logs. SECOND_STEPS takes a part:
# render, cost, tests.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
pack=${SECOND_PACK:-$root/.measure/second-projects}
out=${SECOND_OUT:-${1:-$TMPDIR/second-projects-out}}; mkdir -p "$out"
steps=${SECOND_STEPS:-render cost tests}
receipts=${LEGION_E2E_CASE_RECEIPTS:-/dev/null}
work=$(mktemp -d "$TMPDIR/second-projects.XXXXXX")
envoy=$root/packages/envoy; store=$envoy/internal/dispatch/store; refs=$envoy/internal/dispatch/refs
before=second_before after=second_after
finish() { rm -f "$store/zz_render_test.go"; for name in $before $after; do psql "$DATABASE_URL" -qc "drop database if exists $name with (force)" 2>/dev/null; done; rm -rf "$work"; }
trap finish EXIT

version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) echo version >>"$receipts" ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
echo "TREE $(git -C "$root" rev-parse HEAD) CPUS $(nproc)"
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL LEGION_TEST_PG_DSN=$DATABASE_URL GOFLAGS=${GOFLAGS:--p=8} GOMEMLIMIT=${GOMEMLIMIT:-12GiB}
at() { python3 -c 'import sys; from urllib.parse import urlsplit, urlunsplit; print(urlunsplit(urlsplit(sys.argv[1])._replace(path="/" + sys.argv[2])))' "$DATABASE_URL" "$1"; }

# schema <database>: the migrations of the tree as it stands, and the texts of its counts.
schema() {
  go -C "$envoy" build -o "$work/migrate" ./cmd/dispatch-migrate || return 1
  psql "$DATABASE_URL" -qc "drop database if exists $1 with (force)" -c "create database $1" || return 1
  "$work/migrate" -database-url "$(at "$1")" >"$out/$1.migrate.log" 2>&1 || { tail -20 "$out/$1.migrate.log"; return 1; }
  echo "MIGRATED $1: $(psql "$(at "$1")" -Atc 'select count(*), max(version) from schema_migrations')"
  printf '{"Replace":{"%s":"%s"}}' "$refs/zz_count_texts_test.go" "$pack/zz_count_texts_test.go.txt" >"$work/texts.json"
  go -C "$envoy" test -c -vet=off -overlay "$work/texts.json" -o "$work/refs.test" ./internal/dispatch/refs || return 1
  mkdir -p "$out/$1"
  (cd "$refs" && COUNT_TEXTS=$out/$1 "$work/refs.test" -test.run '^TestZZCountTexts$') >"$out/$1.texts.log" 2>&1 || { tail -20 "$out/$1.texts.log"; return 1; }
}

render() {
  bash "$pack/apply.sh" "$envoy" || return 1
  # The item stage is rendered in delivery, from the same registry, and later stages of the store read its file.
  go -C "$envoy" test -c -vet=off -o "$work/delivery.test" ./internal/dispatch/delivery || return 1
  (cd "$envoy/internal/dispatch/delivery" && "$work/delivery.test" -test.run '^TestTheItemClaimMigrationIsItsRenderers$' -update-item-claims) >"$out/items.log" 2>&1 || { tail -30 "$out/items.log"; return 1; }
  # A stage reads the files of the stages before it, some from the binary's own copy. So a second pass, built from the
  # files of the first, has to change nothing.
  local pass built
  for pass in 1 2; do
    cp "$pack/zz_render_test.go.txt" "$store/zz_render_test.go"
    go -C "$envoy" test -c -vet=off -o "$work/store.test" ./internal/dispatch/store; built=$?
    rm -f "$store/zz_render_test.go"
    [ "$built" = 0 ] || return 1
    (cd "$store" && "$work/store.test" -test.v -test.run '^TestZZRender$') >"$out/render-$pass.log" 2>&1 || { tail -30 "$out/render-$pass.log"; return 1; }
    echo "RENDER $pass: $(grep -cE 'CHANGED|STALE' "$out/render-$pass.log") files"
  done
  sed -nE 's/.*: ((CHANGED|STALE) .*)/\1/p' "$out/render-1.log"
  ! grep -qE 'CHANGED|STALE' "$out/render-2.log" || { echo "the second pass still changes a file"; return 1; }
  git -C "$root" add -A packages/envoy && git -C "$root" diff --cached --binary -- packages/envoy >"$out/second-projects.patch"
  echo "PATCH $(wc -c <"$out/second-projects.patch") bytes, $(git -C "$root" diff --cached --name-only -- packages/envoy | wc -l) files"
  echo render >>"$receipts"
}

status=0
case " $steps " in *" cost "*) schema $before || exit 1 ;; esac
case " $steps " in *" render "*) render || exit 1 ;; esac
case " $steps " in *" cost "*)
  schema $after || exit 1
  python3 "$pack/links_cost.py" "$DATABASE_URL" $before $after | tee "$out/links.txt" || status=1
  python3 "$pack/counts_cost.py" "$DATABASE_URL" "$before=$out/$before" "$after=$out/$after" | tee "$out/counts.txt" || status=1
  [ "$status" != 0 ] || echo cost >>"$receipts" ;;
esac
case " $steps " in *" tests "*)
  cp "$pack/tests.tsv" "$root/.second-projects-tests.tsv"
  LISTED_TESTS=.second-projects-tests.tsv bash "$(dirname "$pack")/run-listed-go-tests.sh" || status=1
  rm -f "$root/.second-projects-tests.tsv" ;;
esac
exit "$status"
