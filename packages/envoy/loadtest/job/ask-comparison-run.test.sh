#!/usr/bin/env bash
# shellcheck disable=SC2329
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
script=$here/ask-comparison-run.sh
scratch=$(mktemp -d)
export TEST_STAND_INS=$scratch/stand-ins
: >"$TEST_STAND_INS"
running_stand_ins() {
  local pid
  while read -r pid; do
    ! grep -qsaF -- "$scratch/" "/proc/$pid/environ" || printf '%s\n' "$pid"
  done <"$TEST_STAND_INS"
}
part_runs=()
cleanup() {
  local pid
  for pid in "${part_runs[@]}" $(running_stand_ins); do kill "$pid" 2>/dev/null || true; done
  rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

parts=(first second third halves fourth input)
if [ $# = 0 ]; then
  for part in "${parts[@]}"; do
    bash "${BASH_SOURCE[0]}" "$part" >"$scratch/$part.said" 2>&1 &
    part_runs+=("$!")
  done
  failed=0
  for i in "${!parts[@]}"; do
    wait "${part_runs[i]}" || failed=1
    cat -- "$scratch/${parts[i]}.said"
  done
  part_runs=()
  exit "$failed"
fi
[[ " ${parts[*]} " == *" $1 "* ]] || fail "choose one of: ${parts[*]}"

fixture_stack() {
  cat <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
root=$LOADTEST_ROOT data=$LOADTEST_ROOT/pg/data
said() { printf '%s\n' "$*" >>"$ASK_WORK/calls"; }
built() { jq -r .dispatch_commit "$root/bin/envoy-dispatch.json"; }
side_of() {
  case $1 in
    "$ASK_HEAD_COMMIT") printf 'head\n' ;;
    "$ASK_BASE_COMMIT") printf 'base\n' ;;
    *) printf 'control\n' ;;
  esac
}
value() {
  local name=$1
  shift
  while [ "$1" != "$name" ]; do shift; done
  printf '%s\n' "$2"
}
case $1 in
  setup)
    [[ $PATH == /example-go-of-the-module/bin:* ]] || { printf 'the builds would take the Go of the image\n'; exit 1; }
    mkdir -p -- "$root/bin" "$root/home" "$root/tmp" "$root/logs" "$root/pg/log" "$data"
    [ -f "$data/PG_VERSION" ] || printf '18\n' >"$data/PG_VERSION"
    jq -n --arg bin "$LOADTEST_PG_BINDIR" '{ports: {postgres: 15432, dispatch: 15437}, dispatch_token: "synthetic-token", pg_bindir: $bin, postgres_version: "postgres (PostgreSQL) 18.1"}' >"$root/stack.json"
    jq -n --arg commit "$LOADTEST_DISPATCH_COMMIT" '{dispatch_commit: $commit}' >"$root/bin/envoy-dispatch.json"
    git -C "$LOADTEST_SRC" show "$LOADTEST_DISPATCH_COMMIT:packages/envoy/server.txt" >"$root/server-$(side_of "$LOADTEST_DISPATCH_COMMIT").txt"
    printf '#!/usr/bin/env bash\nprintf "%%s\\n" "$*" >"$HOME/../pg/data/seeded"\nrm -f -- "$HOME/../pg/data/history"\n' >"$root/bin/dispatch-seed-harness"
    chmod +x -- "$root/bin/dispatch-seed-harness"
    printf 'built\n' >"$root/bin/loadgen"
    ;;
  start | stop) ;;
  start-dispatch)
    side=$(side_of "$(built)")
    printf '%s\n' "$side" >>"$data/history"
    printf 'the log of %s\n' "$side" >"$2"
    cp -- "$LOADTEST_DISPATCH_ENV" "$ASK_WORK/env-$side-$(($(wc -l <"$data/history")))"
    said "start $side within $LOADTEST_DISPATCH_HEALTHZ_SECONDS"
    ;;
  loadgen)
    [ -s "$root/bin/loadgen" ] || { printf 'no loadgen is built\n'; exit 127; }
    shift
    case $1 in
      box-busy)
        printf 'x' >>"$ASK_WORK/readings"
        if [ "$(wc -c <"$ASK_WORK/readings")" -ge "${TEST_BUSY_FROM:-1000}" ]; then printf '0.90\n'; else printf '0.01\n'; fi
        ;;
      stub-embed | stub-model)
        said "$*"
        [ "$1" != stub-model ] || cp -- "$(value -verdicts "$@")" "$ASK_WORK/verdicts-given"
        printf '%s\n' "$$" >>"$TEST_STAND_INS"
        printf 'serving\n'
        exec sleep 60
        ;;
      ask-comparison)
        read -ra seeded <"$data/seeded" || true
        case $2 in
          ready)
            answered=$(value --answered-questions "${seeded[@]}")
            [ -z "${TEST_SHORT_SEED:-}" ] || answered=$((answered - 1))
            [ "$(value --scale "${seeded[@]}")" = 1 ] && open=4900 || open=490
            printf '{"project":"DEMO","open_issues":%s,"answered_questions":%s,"answered_questions_in_project":%s}\n' \
              "$open" "$answered" "$(value --answered-in-largest "${seeded[@]}")" >"$(value -out "$@")"
            ;;
          block)
            side=$(value -side "$@") name=$(value -side "$@")-$(value -pair "$@")
            [ "$side" = "$(side_of "$(built)")" ] || { printf 'a block of %s on a server of another build\n' "$side"; exit 1; }
            [ "$(value -build "$@")" = "$(built)" ] || { printf 'a block that names another build\n'; exit 1; }
            grep -q "the log of $side" "$(value -log "$@")" || { printf 'a block without its own log\n'; exit 1; }
            [ "$(<"$(value -token-file "$@")")" = synthetic-token ] || { printf 'no token\n'; exit 1; }
            said "block $name$([[ " $* " != *' -try '* ]] || printf ' tried') creates $(value -creates "$@") of $(value -of "$@") rate $(value -rate "$@") on $(value --scale "${seeded[@]}") after $(head -n 1 "$data/history")"
            jq -n --arg side "$side" '{side: $side}' >"$(value -out "$@")"
            printf 'the table of %s\n' "$name"
            [ "$name at $(value -rate "$@")" != "${TEST_FAIL_BLOCK:-}" ] || { printf 'HTTP 500\n'; exit 1; }
            ;;
          report)
            said "${*:2}"
            for file in "$@"; do [[ ${file##*/} != *-[0-9]*.json ]] || jq -e .side "$file" >/dev/null || exit 1; done
            printf '{}\n' >"$(value -out "$@" -out /dev/null)"
            printf 'the report\n'
            [[ -z ${TEST_QUICK_CONTROL:-} || $* == *head=* ]] || exit 1
            [[ $* != *'-margin 4'* ]] || exit "${TEST_FIRST_VERDICT:-${TEST_VERDICT:-0}}"
            [[ $* != *-judge* ]] || exit "${TEST_VERDICT:-0}"
            ;;
        esac
        ;;
      *) exit 2 ;;
    esac
    ;;
  *) exit 2 ;;
esac
BASH
}

mkdir -p -- "$scratch/pg-bin" "$scratch/cgroup"
cat >"$scratch/pg-bin/psql" <<'BASH'
#!/usr/bin/env bash
data=${HOME:-}/../pg/data calls=${HOME:-}/../../calls
case $* in
  --version) printf 'psql (PostgreSQL) 18.1\n' ;;
  *truncate*refs_forms_owed*)
    : >"$data/forgotten"
    printf 'forget the indexed texts\n' >>"$calls"
    ;;
  *ask-comparison-pieces.sql)
    [ -e "$data/forgotten" ] && [ ! -e "$data/history" ] || exit 1
    printf 'add the pieces\n' >>"$calls"
    ;;
  *meaning_vectors_fill*paused*false*) printf 'let the graphs be built\n' >>"$calls" ;;
  *windows_owed_at*)
    [ -e "$data/forgotten" ] || exit 1
    [ -e "$data/settled" ] || printf 'embedding windows\n'
    : >"$data/settled"
    printf 'read what is owed\n' >>"$calls"
    ;;
  *pg_terminate_backend*) [ ! -s "$data/sampler" ] || kill "$(<"$data/sampler")" ;;
  *' -At')
    printf '%s\n' "$$" | tee -a "$HOME/../../../../stand-ins" >"$data/sampler"
    grep -o 'wait_event_type.*watch i=1'
    exec sleep 60
    ;;
esac
BASH
chmod +x -- "$scratch/pg-bin/psql"
printf '0-19\n' >"$scratch/cgroup/cpuset.cpus.effective"
printf '00000000-0000-4000-8000-000000000001\n' >"$scratch/boot-id"

while read -r variable; do unset "$variable"; done < <(compgen -e GIT_ || true)
export HOME=$scratch/home GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
origin=$scratch/origin
in_origin() { git -C "$origin" -c user.name=example -c user.email=dana@example.com "$@"; }
git init -q "$origin"
in_origin config uploadpack.allowAnySHA1InWant true
mkdir -p -- "$origin/packages/envoy/loadtest/job" "$origin/packages/envoy/cmd/dispatch-seed"
printf 'the create\nanswers at once\n' >"$origin/packages/envoy/server.txt"
printf 'seed\n' >"$origin/packages/envoy/cmd/dispatch-seed/main.txt"
printf 'select 1;\n' >"$origin/packages/envoy/loadtest/job/ask-comparison-pieces.sql"
in_origin add -A
in_origin commit -qm base
base=$(in_origin rev-parse HEAD)
printf 'the comparison\n' >>"$origin/packages/envoy/server.txt"
in_origin commit -qam head
head=$(in_origin rev-parse HEAD)
sed -i 's/answers at once/waits for the comparison/' "$origin/packages/envoy/server.txt"
in_origin diff >"$scratch/control.patch"
in_origin checkout -q "$base" -- .
in_origin checkout -q --detach "$base"
cp -- "$here/../common.sh" "$origin/packages/envoy/loadtest/"
fixture_stack >"$origin/packages/envoy/loadtest/stack.sh"
chmod +x -- "$origin/packages/envoy/loadtest/stack.sh"
in_origin add -A
in_origin commit -qm 'load without its patch'
unpatched=$(in_origin rev-parse HEAD)
sed 's/answers at once/answers late/' "$scratch/control.patch" >"$origin/packages/envoy/loadtest/job/ask-comparison-negative-control.patch"
in_origin add -A
in_origin commit -qm 'load with a patch of another head'
stale=$(in_origin rev-parse HEAD)
cp -- "$scratch/control.patch" "$origin/packages/envoy/loadtest/job/ask-comparison-negative-control.patch"
in_origin commit -qam load
load=$(in_origin rev-parse HEAD)

gcloud() {
  local bucket=$TEST_BUCKET from to
  shift
  case $1 in
    ls)
      from=${2#gs://} from=${from%/\*\*}
      if [ ! -d "$bucket/$from" ]; then
        printf 'ERROR: (gcloud.storage.ls) One or more URLs matched no objects.\n' >&2
        return 1
      fi
      (cd -- "$bucket" && find "$from" -type f -printf 'gs://%p\n')
      ;;
    cat) cat -- "$bucket/${2#gs://}" ;;
    cp)
      from=$3 to=$4
      [[ $from != gs://* ]] || from=$bucket/${from#gs://}
      if [[ $to == gs://* ]]; then to=$bucket/${to#gs://} && mkdir -p -- "$(dirname -- "$to")"; fi
      if [ "$from" = - ]; then cat >"$to"; else cp -- "$from" "$to"; fi
      ;;
    *) return 2 ;;
  esac
}
taskset() { :; }
go() { [ "${GOTOOLCHAIN:-} $*" = "auto -C $ASK_WORK/src/packages/envoy env GOROOT" ] && printf '/example-go-of-the-module\n'; }
export -f gcloud taskset go

name='' status=0 saved=''
new_case() {
  name=$1
  export TEST_BUCKET=$scratch/$name/bucket
  unset TEST_SHORT_SEED TEST_BUSY_FROM TEST_FAIL_BLOCK TEST_QUICK_CONTROL TEST_VERDICT TEST_FIRST_VERDICT LOADTEST_GENERATOR_CPUS LOADTEST_GOMAXPROCS
  mkdir -p -- "$TEST_BUCKET/example-build/inputs"
  printf '900\n1100\n' >"$TEST_BUCKET/example-build/inputs/embed-delays"
  printf '12000000 yes\n4000000 no\n3000000 no\n11000000 no\n5000000 yes\n2000000 no\n' >"$TEST_BUCKET/example-build/inputs/verdicts"
  printf '2000000 100000\n' >"$scratch/cgroup/cpu.max"
  export ASK_LOAD_COMMIT=$load ASK_HEAD_COMMIT=$head ASK_BASE_COMMIT=$base ASK_RUN=example-1 ASK_REPO=file://$origin ASK_BUCKET=gs://example-build/out
  export ASK_EMBED_DELAYS=gs://example-build/inputs/embed-delays ASK_VERDICTS=gs://example-build/inputs/verdicts
  export LOADTEST_PG_BINDIR=$scratch/pg-bin LOADTEST_CGROUP_ROOT=$scratch/cgroup LOADTEST_BOOT_ID_FILE=$scratch/boot-id LOADTEST_QUIET_WAIT=0
}

run_script() {
  local want=$1
  shift
  export ASK_WORK=$scratch/$name/work
  rm -rf -- "$ASK_WORK"
  mkdir -p -- "$ASK_WORK/root"
  printf '%s\n' '{"boot_id":"00000000-0000-4000-8000-000000000001","at":"2026-01-04T00:00:00Z","cpu":0,"unpinned_s":1,"pinned_s":2}' >"$ASK_WORK/root/affinity.json"
  : >"$ASK_WORK/calls"
  status=0
  bash "$script" "$@" >"$ASK_WORK/said" 2>&1 || status=$?
  saved=$TEST_BUCKET/example-build/out/$ASK_RUN
  [ -z "$(running_stand_ins)" ] || fail "$name: run $* left a stand-in running"
  [ "$status" = "$want" ] || { tail -n 40 -- "$ASK_WORK/said" >&2; fail "$name: run $* exited $status, want $want"; }
}

said() { grep -qF -- "$1" "$ASK_WORK/said" || { tail -n 20 -- "$ASK_WORK/said" >&2; fail "$name: it did not say '$1'"; }; }
blocks() { sed -n 's/^block \([a-z]*-[0-9]*\) .*/\1/p' "$ASK_WORK/calls" | paste -sd' ' -; }
blocks_are() { [ "$(blocks)" = "$1" ] || fail "$name: it measured '$(blocks)', want '$1'"; }
called() { grep -qE -- "$1" "$ASK_WORK/calls" || { cat -- "$ASK_WORK/calls" >&2; fail "$name: no call matches '$1'"; }; }
not_called() { ! grep -qE -- "$1" "$ASK_WORK/calls" || fail "$name: a call matches '$1'"; }
case_first() {
  new_case first
  TEST_BUSY_FROM=2 run_script 4 1
  said 'the box stayed busier'
  blocks_are 'head-1'
  called '^start base within 10800$'
  [ "$(grep -E '^(forget|add|let|start base within 10800|read what)' "$ASK_WORK/calls" | paste -sd, -)" = 'forget the indexed texts,add the pieces,let the graphs be built,start base within 10800,read what is owed,read what is owed' ] ||
    fail 'the first start did not follow the emptied queues and the added pieces, or the database was kept while it owed work'
  run_script 0 1
  blocks_are 'head-1 base-1 control-1'
  not_called '^start base within 10800$'
  [ "$(grep -c '^block .* creates 20 of 20 rate 18 on 0.1 after base$' "$ASK_WORK/calls")" = 3 ] || fail 'run 1 is not three blocks of 20 on the copy made after the merge base first started'
  local kept=$TEST_BUCKET/example-build/out/databases/today-$base args
  args=$(tar -xOf "$kept/before.tar" data/seeded)
  [[ $args == *'--scale 0.1 --answered-questions 11042 --answered-in-largest 5735 --embedder-identity azure:127.0.0.1:8443/example-embed' ]] || fail "the seed was given: $args"
  ! tar -tf "$kept/before.tar" data/history >/dev/null 2>&1 || fail 'the copy from before the first start was made after a start'
  [ "$(tar -xOf "$kept/after.tar" data/history)" = base ] || fail 'the second copy was not made after one start of the merge base'
  jq -e --arg load "$load" '.open_issues == 490 and .seeded_at_commit == $load and has("seed_seconds") and has("first_start_seconds") and .bytes > 0' "$kept/after.json" >/dev/null || fail 'the kept database does not say what it holds'
  grep -qx 'DISPATCH_ASK_COMPARE_MODEL_TOKENS_PER_MINUTE=325000' "$ASK_WORK"/env-head-* || fail 'the head has not the token limit of production'
  [ "$(cat -- "$ASK_WORK"/env-*-* | grep -cx 'DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000')" = 3 ] || fail 'a server lacks the quota that it does not start without'
  [ "$(cat -- "$ASK_WORK"/env-*-* | grep -cx 'DISPATCH_VERSION_PASS=off')" = 3 ] || fail 'a server packs document versions beside a measurement'
  ! grep -q ASK_COMPARE "$ASK_WORK"/env-base-* || fail 'the merge base was given a setting it does not know'
  [ "$(<"$ASK_WORK/root/server-control.txt")" = "$(printf 'the create\nwaits for the comparison\nthe comparison')" ] || fail 'the control is not the head with the patch'
  [ "$(<"$ASK_WORK/verdicts-given")" = "$(printf '5000000 yes\n4000000 no\n3000000 no\n2000000 no')" ] || fail "the verdicts of run 1: $(<"$ASK_WORK/verdicts-given")"
  called '^stub-embed .*-delay-documents'
  called '^report .*-side head=20 .*-side base=20 .*-side control=20 .*-need comparisons-made,refusal,slow-control-median'
  called '^report .*16 CPUs.*4 CPUs'
  not_called '^report .*-judge'
  for file in run.json first/report-20.md first/report-20.json first/head-1.json first/head-1.txt first/head-1.log.gz first/head-1.waits.gz; do
    [ -s "$saved/$file" ] || fail "run 1 saved no $file"
  done

  ASK_RUN=example-2 run_script 0 1
  blocks_are 'head-1 base-1 control-1'
  not_called '^start base within 10800$'
  ASK_HEAD_COMMIT=$load run_script 4 1
  said 'belongs to other commits'
  blocks_are ''
  run_script 0 1
  blocks_are ''
  called '^report '
  ASK_BASE_COMMIT=$head run_script 4 1
  said 'belongs to other commits'
}

case_second() {
  new_case second
  TEST_SHORT_SEED=1 run_script 4 2
  said 'does not hold the 110420 answered questions asked for'
  blocks_are ''
  run_script 0 2
  [ ! -e "$ASK_WORK/out/seed-tenfold.log" ] || fail 'a start after a failed check seeded again'
  blocks_are 'head-1 base-1'
  called '^block head-1 creates 200 of 200 rate 180 on 1 after base$'
  grep -qx 'DISPATCH_ASK_COMPARE_MODEL_TOKENS_PER_MINUTE=3250000' "$ASK_WORK"/env-head-* || fail 'the head has not ten times the token limit'
  cmp -s "$ASK_WORK/verdicts-given" "$TEST_BUCKET/example-build/inputs/verdicts" || fail 'run 2 changed the verdicts'
  called '^report .*-judge-overlap -need made-but-for-time'
  not_called '^report .*-judge '
  TEST_VERDICT=3 run_script 3 2
  blocks_are ''
  said 'outside its bounds'
}

case_third() {
  new_case third
  ASK_RUN=databases-today run_script 0 database today
  ASK_RUN=databases-tenfold run_script 0 database tenfold
  not_called '^block '

  TEST_QUICK_CONTROL=1 run_script 1 3
  said 'the negative control was not slow'
  blocks_are 'control-1'
  called '^block control-1 creates 200 of 200 rate 180 on 1 after base$'

  TEST_FAIL_BLOCK='head-2 at 180' run_script 1 3
  blocks_are 'head-1 base-1 base-2 head-2'
  called '^block head-1 creates 500 of 1000 rate 180 on 1 after base$'
  [ -f "$saved/tenfold/base-2.json" ] && [ ! -f "$saved/tenfold/head-2.json" ] || fail 'the failed block was saved as a result, or the one before it was not'
  compgen -G "$saved/tenfold/failed/head-2-*.txt" >/dev/null || fail 'the failed block left no record'

  run_script 0 3
  blocks_are 'base-2 head-2 head-1'
  called '^block head-1 creates 455 of 455 rate 18 on 0.1 after base$'
  called '^report .*-side head=1000 .*-side base=1000 .*-side control=200 .*-judge -margin 4 .*-need slow-control-p95,made-but-for-time'
  called '^report .*-side head=455 -judge '
  called '^report .*1 block of this run failed before'
  not_called '^report .*-side head=2000'
  not_called '^start base within 10800$'

  TEST_VERDICT=3 run_script 3 3
  blocks_are ''
  not_called '^report .*-side head=2000'
  said 'outside its bounds'
}

case_halves() {
  new_case halves
  ASK_LOAD_COMMIT=$unpatched run_script 0 3 today
  blocks_are 'head-1'
  not_called '^(block|report) .*(-side head=1000|rate 180)'
  ASK_RUN=example-2 ASK_LOAD_COMMIT=$unpatched run_script 4 3 tenfold
  said 'holds no loadtest/job/ask-comparison-negative-control.patch'
  run_script 4 3 tenfold
  said 'belongs to other commits, another step'

  export ASK_RUN=example-2
  TEST_FIRST_VERDICT=5 run_script 0 3 tenfold
  blocks_are 'control-1 head-1 base-1 base-2 head-2 head-3 base-3 base-4 head-4'
  called '^block head-4 creates 500 of 2000 rate 180 on 1 after base$'
  called '^report .*-side head=2000 .*-side base=2000 .*-side control=200 -judge -need slow-control-p95,made-but-for-time .*head-1.json .*head-4.json'
  not_called '^report .*head=455'
  for file in report-1000.md report-1000.json report-2000.md report-2000.json; do
    [ -s "$saved/tenfold/$file" ] || fail "the run saved no $file"
  done
  TEST_FIRST_VERDICT=5 TEST_VERDICT=3 run_script 3 3 tenfold
  blocks_are ''
}

case_fourth() {
  new_case fourth
  ASK_LOAD_COMMIT=$unpatched run_script 0 4
  blocks_are 'head-1 base-1 base-2 head-2'
  called '^block head-2 creates 500 of 1000 rate 180 on 1 after base$'
  called '^block base-2 tried creates 500 of 1000 rate 180 on 1 after base$'
  grep -qx 'DISPATCH_ASK_COMPARE_MODEL_TOKENS_PER_MINUTE=3250000' "$ASK_WORK"/env-base-3 || fail 'the merge base has no model to compare with'
  called '^report .*-side head=1000 .*-side base=1000 -judge-search -need slow-base-search'
  jq '.pieces_sha256 = "another"' "$TEST_BUCKET/example-build/out/databases/tenfold-$base/after.json" >"$scratch/after.json"
  cp -- "$scratch/after.json" "$TEST_BUCKET/example-build/out/databases/tenfold-$base/after.json"
  ASK_RUN=example-2 ASK_LOAD_COMMIT=$unpatched run_script 4 4
  said 'or another ask-comparison-pieces.sql'
}

case_input() {
  new_case input
  ASK_HEAD_COMMIT=main run_script 4 1
  said "ASK_HEAD_COMMIT='main' is not a 40-hex commit"
  run_script 4 5
  said 'usage: ask-comparison-run.sh 1 | 2 | 3 | 3 tenfold | 3 today | 4 | database today | database tenfold'
  run_script 4 2 today
  said 'usage: ask-comparison-run.sh'
  printf '1800000 100000\n' >"$scratch/cgroup/cpu.max"
  run_script 4 1
  said 'has 16 CPUs for the server and 2 for the driver, not 16 and 4'
  printf '2000000 100000\n' >"$scratch/cgroup/cpu.max"
  ASK_LOAD_COMMIT=$unpatched run_script 4 1
  said 'holds no loadtest/job/ask-comparison-negative-control.patch'
  not_called '.'
  ASK_LOAD_COMMIT=$stale run_script 4 3
  said 'does not apply to the head'
  not_called '.'
  printf '12000000 yes\n4000000 no\n' >"$TEST_BUCKET/example-build/inputs/verdicts"
  run_script 4 1
  said 'no verdict that names a question within 10 s'
  not_called '.'
  [ ! -e "$saved" ] || fail 'a run that measured nothing took its name'
}

"case_$1"
printf 'PASS: %s\n' "$1"
