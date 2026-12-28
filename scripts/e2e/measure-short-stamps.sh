#!/usr/bin/env bash
# Times the first version of a long document and edits of one, on one node and side by side: main, this tree with every project
# public, and two controls: this tree without the short way of its stamps, and that with a plan for each row that a stamp judges.
# The controls run only the edit of every block. An old document is one that main wrote, before this tree's migrations ran on it
# with the key fill paused, as at a release. A nodes-filled one is the same document after the key fill has run up to
# graph_tuples, its last table of stored rows.
#
# SHORT_STAMPS_SIDES can also name private: this tree with one private project beside the document's public one, where each request
# reads under the policies, and never a document of main, since no project turns private before the key fill is done.
# SHORT_STAMPS_CASES, SHORT_STAMPS_REPEATS (requests in one process) and SHORT_STAMPS_ROUNDS (processes of each side, in turns)
# change what it runs, and so do SHORT_STAMPS_COUNTED (cases whose functions it counts) and SHORT_STAMPS_TRACED (cases whose
# statements it times); none stands for no case. SHORT_STAMPS_MAIN is the commit of main. SHORT_STAMPS_FUNCTIONS names a file of
# this tree with functions for a tree whose migrations do not hold the short stamps yet.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
base=${SHORT_STAMPS_MAIN:-53ab665b07f374d5a33b1f8710e45983bddced9c}
pack=$root/.measure/short-stamps
edits="nodes-filled-edit-all-of-1000-blocks old-edit-all-of-1000-blocks old-edit-100-of-1000-blocks old-edit-one-of-1000-blocks edit-all-of-1000-blocks edit-one-of-1000-blocks"
cases=${SHORT_STAMPS_CASES:-$edits create-1000-blocks create-169-blocks create-23-blocks}
costed=${SHORT_STAMPS_COUNTED:-create-1000-blocks edit-all-of-1000-blocks old-edit-all-of-1000-blocks nodes-filled-edit-all-of-1000-blocks} traced=${SHORT_STAMPS_TRACED:-none}
[ "$costed" != none ] || costed=''
[ "$traced" != none ] || traced=''
sides=${SHORT_STAMPS_SIDES:-main public control planned}
repeats=${SHORT_STAMPS_REPEATS:-10} rounds=${SHORT_STAMPS_ROUNDS:-4}
of_main=dispatch_test_documents_of_main migrated=dispatch_test_documents_migrated filled=dispatch_test_documents_filled
receipts=${LEGION_E2E_CASE_RECEIPTS:-/dev/null}
functions=${SHORT_STAMPS_FUNCTIONS:+$root/$SHORT_STAMPS_FUNCTIONS}
[ -z "$functions" ] || [ -f "$functions" ] || { echo "no file $functions"; exit 1; }
work=$(mktemp -d "$TMPDIR/short-stamps.XXXXXX")
counting() { psql "$DATABASE_URL" -qAt -c "alter system $1" -c 'select pg_reload_conf()' >/dev/null; }
finish() {
  counting 'reset track_functions'
  counting 'reset plan_cache_mode'
  for left in $of_main $migrated $filled; do psql "$DATABASE_URL" -qAtc "drop database if exists $left with (force)" 2>/dev/null; done
  [ ! -e "$work/main/.git" ] || git -C "$root" worktree remove --force "$work/main"
}
trap finish EXIT

version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) echo version >>"$receipts" ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
echo "OURS $(git -C "$root" rev-parse HEAD) MAIN $base CPUS $(nproc) REPEATS $repeats ROUNDS $rounds FUNCTIONS ${SHORT_STAMPS_FUNCTIONS:-of the migrations}"
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL GOFLAGS=${GOFLAGS:--p=8} GOMEMLIMIT=${GOMEMLIMIT:-12GiB}

git -C "$root" fetch -q --depth 1 origin "$base" && git -C "$root" worktree add -q --detach "$work/main" "$base" || exit 1
for side in ours main; do
  tree=$root; [ "$side" = ours ] || tree=$work/main
  printf '{"Replace":{"%s":"%s"}}\n' "$tree/packages/envoy/internal/dispatch/api/write_costs_test.go" "$pack/write_costs_test.go" >"$work/$side.overlay"
  go -C "$tree/packages/envoy" test -c -vet=off -overlay "$work/$side.overlay" -o "$work/$side.test" ./internal/dispatch/api || { echo "$side did not compile"; exit 1; }
  echo "BUILT $side after ${SECONDS}s"
done
echo built >>"$receipts"

# take <side> <timed|counted|traced|custom> <case> <round>: one process, whose JSON lines go to <kind>.jsonl with the
# side and the round before them.
take() {
  case $1:$3 in control:edit-all-of-1000-blocks | planned:edit-all-of-1000-blocks) ;; control:* | planned:* | private:old-* | private:nodes-filled-*) return ;; esac
  local side=$1 kind=$2 name=$3 round=$4 binary=ours tree=$root standing=$migrated installed=$functions private='' without='' counted='' statements='' log="$work/$1-$2-$3-$4.log"
  case $name in nodes-filled-*) standing=$filled ;; esac
  case $side in main) binary=main tree=$work/main standing=$of_main installed='' ;; private) private=1 ;; control) without=short ;; planned) without=plan ;; esac
  case $kind in counted) counted=1 ;; traced | custom) statements=1 ;; esac
  (cd "$tree/packages/envoy/internal/dispatch/api" && DISPATCH_WRITE_COSTS=$name DISPATCH_WRITE_COSTS_VARIANTS=as-built \
    DISPATCH_WRITE_COSTS_REPEATS=$repeats DISPATCH_WRITE_COSTS_FUNCTIONS=$installed DISPATCH_WRITE_COSTS_PRIVATE=$private \
    DISPATCH_WRITE_COSTS_WITHOUT=$without DISPATCH_WRITE_COSTS_STANDING=$standing \
    DISPATCH_WRITE_COSTS_BY_FUNCTION=$counted DISPATCH_WRITE_COSTS_BY_STATEMENT=$statements GOMAXPROCS=6 "$work/$binary.test" -test.run='^TestOrdinaryWriteCosts$' -test.count=1 -test.v -test.timeout=20m) >"$log" 2>&1
  grep '^{"case":' "$log" | sed "s/^/$side\t$round\t/" >>"$work/$kind.jsonl"
  # A process can fail after its test has passed, by the index check that reports at its end. Its numbers hold.
  if grep -q '^--- PASS: TestOrdinaryWriteCosts ' "$log"; then
    echo "RAN $kind $side $name round $round after ${SECONDS}s, middle $(grep -o '"median_ms":[0-9.]*' "$log" | tail -n 1 | cut -d: -f2) ms"
  else
    echo "FAILED $kind $side $name round $round:"; grep -vE '^\{"case":|level=INFO|cloned from' "$log" | tail -n 30 | cut -c1-600; return 1
  fi
}

# leave <main|ours> <database> [<database of another build> [<table at whose beginning the key fill stops>]]: the documents in a
# database that stays.
leave() {
  local tree=$root log="$work/leave-$2.log"; [ "$1" = ours ] || tree=$work/main
  (cd "$tree/packages/envoy/internal/dispatch/api" && DISPATCH_WRITE_COSTS_LEAVE=$2 DISPATCH_WRITE_COSTS_STANDING=${3:-} DISPATCH_WRITE_COSTS_FILL_TO=${4:-} \
    DISPATCH_WRITE_COSTS_REPEATS=$repeats "$work/$1.test" -test.run='^TestWriteCostsDocuments$' -test.count=1 -test.v -test.timeout=20m) >"$log" 2>&1
  if grep -q '^--- PASS: TestWriteCostsDocuments ' "$log"; then grep '^KEY FILL ' "$log"; echo "LEFT $2 after ${SECONDS}s"
  else echo "FAILED to leave $2:"; grep -vE 'level=INFO|cloned from' "$log" | tail -n 30 | cut -c1-600; return 1; fi
}
case " $cases $costed $traced " in *" old-"* | *" nodes-filled-"*) leave main "$of_main" && leave ours "$migrated" "$of_main" || exit 1 ;; esac
case " $cases $costed $traced " in *" nodes-filled-"*) leave ours "$filled" "$migrated" graph_tuples || exit 1 ;; esac

for kind in timed counted traced custom; do : >"$work/$kind.jsonl"; done
status=0
counting 'reset track_functions'
for round in $(seq "$rounds"); do for name in $cases; do for side in $sides; do take "$side" timed "$name" "$round" || status=1; done; done; done
counting "set track_functions = 'all'"
for name in $costed; do for side in $sides; do take "$side" counted "$name" 0 || status=1; done; done
counting 'reset track_functions'
# The second pass plans each statement with its values, so what a statement takes longer in the first pass is its generic plan.
for name in $traced; do for side in $sides; do take "$side" traced "$name" 0 || status=1; done; done
counting "set plan_cache_mode = 'force_custom_plan'"
for name in $traced; do for side in $sides; do take "$side" custom "$name" 0 || status=1; done; done
counting 'reset plan_cache_mode'

python3 "$pack/judge.py" "$work" "$repeats" "$rounds" "$receipts" "$sides" $cases || status=1
echo "DONE after ${SECONDS}s, logs in $work"
exit "$status"
