#!/usr/bin/env bash
# Runs the tests behind the build tag twobuild beside a build of the release before, and prints one line for each.
#   TWO_BUILDS_PREVIOUS         the commit of that release
#   TWO_BUILDS_BEFORE_PREVIOUS  the commit of the release before that one, for the tests of that release's own role step
#   TWO_BUILDS_ONLY             the names of the tests to run, with commas between them; without it every one runs
# Each commit has to be one that origin serves. A test that skips has proved nothing, so it counts as not run.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
previous=${TWO_BUILDS_PREVIOUS:?names no commit of the release before}
before=${TWO_BUILDS_BEFORE_PREVIOUS:-7d14f49bce48b98c84b6fae522775842fa9fa62b}
batch=${TWO_BUILDS_BATCH:-12}
# A wait of these tests ends only with the time limit of its binary, so one that never comes true holds its whole batch.
batch_limit=${TWO_BUILDS_BATCH_LIMIT:-12m} alone_limit=${TWO_BUILDS_ALONE_LIMIT:-6m}
# The Job ends after four hours and would take the verdicts with it.
last_start=$((190 * 60))
envoy=$root/packages/envoy package=packages/envoy/cmd/dispatch
origin=$(git -C "$root" remote get-url origin) || exit 1
logs=$TMPDIR/two-builds results=$TMPDIR/two-builds/results.tsv
mkdir -p "$logs" && : >"$results" || exit 1
# The Job archives TMPDIR when the script ends, and the builds would fill that archive.
scratch=$(mktemp -d "$TMPDIR/builds.XXXXXX") || exit 1
trap 'rm -rf "$scratch"' EXIT
bad=0
note() { echo "$(date -u +%H:%M:%S) $*"; }

version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) ;; *) echo 'this is not PostgreSQL 18.7'; exit 1 ;; esac
echo "TESTED $(git -C "$root" rev-parse HEAD) PREVIOUS $previous BEFORE-PREVIOUS $before"

pin() { sed -n "s/^$1=//p" "$envoy/scripts/dispatch-build-pins.txt"; }
first_rollout=$(pin FIRST_ROLLOUT_COMMIT) include_parent=$(pin INCLUDE_PARENT_COMMIT) rank_first=$(pin RANK_FIRST_COMMIT)
retry_rollback=$(pin RETRY_ROLLBACK_COMMIT) rollback_floor=$(pin ROLLBACK_FLOOR_COMMIT)

mapfile -t files < <(cd "$root/$package" && grep -lE '^//go:build .*\btwobuild\b' ./*_test.go)
names_in() { (cd "$root/$package" && for file; do [ ! -f "$file" ] || sed -nE 's/^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\).*/\1/p' "$file"; done); }
mapfile -t all < <(names_in "${files[@]}")
if [ -n "${TWO_BUILDS_ONLY:-}" ]; then
  IFS=, read -ra only <<<"$TWO_BUILDS_ONLY"
  unknown=$(printf '%s\n' "${only[@]}" | grep -vxFf <(printf '%s\n' "${all[@]}"))
  [ -z "$unknown" ] || { echo "no twobuild test has the name" $unknown; exit 1; }
  all=("${only[@]}")
fi
chosen() { grep -xFf <(printf '%s\n' "${all[@]}"); }
mapfile -t of_reader < <(names_in twobuild_lost_project_test.go twobuild_historical_session_test.go | chosen)
mapfile -t of_step < <(names_in twobuild_request_role_test.go twobuild_request_role_answers_test.go twobuild_request_role_states_test.go | chosen)
mapfile -t of_previous < <(printf '%s\n' "${all[@]}" | grep -vxFf <(printf '%s\n' "${of_reader[@]}" "${of_step[@]}"))
needed=("$previous" "$first_rollout" "$include_parent" "$rank_first" "$retry_rollback" "$rollback_floor") reader=
if [ ${#of_reader[@]} -gt 0 ]; then
  reader=$(sed -nE 's/^const lostProjectReaderCommit = "([0-9a-f]{40})"$/\1/p' "$root/$package/twobuild_lost_project_test.go")
  needed+=("$reader")
fi
[ ${#of_step[@]} -eq 0 ] || needed+=("$before")
for commit in "${needed[@]}"; do
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "an earlier build has no whole commit: '$commit'"; exit 1; }
done
echo "TESTS ${#all[@]}: ${#of_previous[@]} beside $previous, ${#of_reader[@]} beside ${reader:-no build}, ${#of_step[@]} beside $before"

# checkout <commit>: a repository with that commit's files. The tested checkout has no files of other commits, and git
# would fetch them one at a time.
checkout() {
  local dir=$scratch/src/$1 try
  git init -q "$dir" && git -C "$dir" remote add origin "$origin" || return 1
  for try in 1 2 3; do
    git -C "$dir" fetch -q --depth 1 origin "$1" && return 0
    sleep $((try * 10))
  done
  return 1
}
earlier() {
  { checkout "$1" && git -C "$scratch/src/$1" archive -o "$scratch/$1.tar" "$1" &&
    bash "$envoy/scripts/build-dispatch-build.sh" --commit "$1" --archive "$scratch/$1.tar" --out "$scratch/earlier/$1"; } \
    >"$logs/build-$1.log" 2>&1 || { rm -rf "$scratch/earlier/$1"; note "NOT BUILT $1"; tail -25 "$logs/build-$1.log" | cut -c1-400; return 1; }
  rm -f "$scratch/$1.tar"
  note "BUILT $1 $(sha256sum "$scratch/earlier/$1/envoy-dispatch" | cut -d' ' -f1)"
}
# contracts <checkout>: the tests bundle this tree's command, which imports what the contracts package builds.
contracts() {
  (cd "$1/packages/contracts" && bun run gen:go && bun run build) >"$logs/contracts-${2}.log" 2>&1 ||
    { note "the contracts of $1 did not build"; tail -25 "$logs/contracts-${2}.log" | cut -c1-400; return 1; }
  git -C "$1" diff --quiet || { echo "GENERATED files differ in $1 and are put back:"; git -C "$1" diff --stat | cat; git -C "$1" checkout -q -- .; }
}
compile() { # <checkout> <binary>
  (cd "$1/packages/envoy" && for command in dispatch cipherd merge-window merge-bot-check; do
    go build -tags testhooks -o /dev/null "./cmd/$command" || exit 1
  done && go test -c -vet=off -tags twobuild -o "$2" ./cmd/dispatch) 2>&1 | tail -40 | cut -c1-600
  [ -x "$2" ]
}

note 'the earlier builds begin'
mkdir -p "$scratch/earlier"
for commit in $(printf '%s\n' "${needed[@]}" | awk '!seen[$0]++'); do
  while [ "$(jobs -rp | wc -l)" -ge 3 ]; do wait -n; done
  earlier "$commit" &
done
wait
contracts "$root" tested || exit 1
note 'the test binary of the tested tree begins'
compile "$root" "$scratch/tested.test" || { echo '== NOTHING RAN: the tests do not compile'; exit 1; }
missing_here=$(comm -23 <(printf '%s\n' "${all[@]}" | sort) <(cd "$root/$package" && "$scratch/tested.test" -test.list '^Test' | sort))
[ -z "$missing_here" ] || { echo "the binary lacks $missing_here"; exit 1; }
note 'compiled'

export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL LEGION_TEST_PG_DSN=$DATABASE_URL DISPATCH_TEST_LAZY_TEMPLATES=1
export DISPATCH_FIRST_ROLLOUT_BUILD=$scratch/earlier/$first_rollout DISPATCH_INCLUDE_PARENT_BUILD=$scratch/earlier/$include_parent \
  DISPATCH_RANK_FIRST_BUILD=$scratch/earlier/$rank_first DISPATCH_RETRY_ROLLBACK_BUILD=$scratch/earlier/$retry_rollback \
  DISPATCH_ROLLBACK_FLOOR_BUILD=$scratch/earlier/$rollback_floor

# run <stage> <checkout> <binary> <earlier commit> <tests at once> <limit> <test>...
run() {
  local stage=$1 tree=$2 binary=$3 commit=$4 parallel=$5 limit=$6 log pattern
  shift 6
  log=$logs/$stage-${commit:0:10}-$((++runs)).json
  pattern=$(IFS='|'; echo "$*")
  mkdir -p "$log.d"
  (cd "$tree/$package" && DISPATCH_PREVIOUS_BUILD=$scratch/earlier/$commit TEST_UNDECLARED_OUTPUTS_DIR=$log.d \
    go tool test2json -t "$binary" -test.v=test2json -test.timeout "$limit" -test.parallel "$parallel" -test.run "^($pattern)\$") >"$log" 2>"$log.err"
  python3 "$scratch/report.py" "$log" "$stage" "$commit" "$results" "$@"
}
runs=0
cat >"$scratch/report.py" <<'PY'
import json, sys
log, stage, commit, results, *names = sys.argv[1:]
result, output, loose = {}, {}, []
for line in open(log, errors='replace'):
    try:
        event = json.loads(line)
    except ValueError:
        loose.append(line)
        continue
    test, action = event.get('Test'), event.get('Action')
    if action == 'output':
        (output.setdefault(test, []) if test else loose).append(event['Output'])
    elif test and action in ('pass', 'fail', 'skip'):
        result[test] = (action, event.get('Elapsed', 0))
def told(test):
    text = ''.join(output.get(test, [])).splitlines()
    return [l[:900] for l in text if not l.lstrip().startswith(('=== ', '--- ')) and ' INFO ' not in l and 'level=INFO' not in l and 'cloned from' not in l]
def short(lines, head=60, tail=30):
    return lines if len(lines) <= head + tail else lines[:head] + [f'... {len(lines) - head - tail} lines, whole in the evidence ...'] + lines[-tail:]
with open(results, 'a') as f:
    if any('storetest: FAIL' in l for l in loose + open(log + '.err', errors='replace').readlines()):
        f.write(f'{stage}\t{commit}\t(the binary itself)\tfail\n')
    for name in names:
        action, seconds = result.get(name, ('missing', 0))
        f.write(f'{stage}\t{commit}\t{name}\t{action}\n')
        print(f'TEST\t{stage}\t{action}\t{commit[:10]}\t{name}\t{seconds}')
for test, (action, _) in result.items():
    if action == 'skip':
        print(f'== SKIPPED {stage} {test}: ' + ' '.join(told(test))[:700])
    if action == 'fail' and not any(o.startswith(test + '/') and result[o][0] == 'fail' for o in result):
        print(f'== FAILED {stage} {test}\n' + '\n'.join(short(told(test))))
ended = [t for t in output if t not in result and t.split('/')[0] in names]
for test in ended[:20]:
    print(f'== NO RESULT {stage} {test}\n' + '\n'.join(short(told(test), 10, 20)))
errors = [l.rstrip()[:500] for l in loose + open(log + '.err', errors='replace').readlines() if 'FAIL:' in l or 'panic' in l or 'storetest: ' in l]
print('\n'.join('PACKAGE ' + l for l in errors[:40]))
if not result:
    print(f'== NOTHING RAN in {stage}\n' + ''.join(loose)[-4000:] + open(log + '.err', errors='replace').read()[-4000:])
PY
in_batches() { # <earlier commit> <test>...
  local commit=$1
  shift
  while [ $# -gt 0 ]; do
    run first "$root" "$scratch/tested.test" "$commit" 8 "$batch_limit" "${@:1:batch}"
    note "$(($# > batch ? $# - batch : 0)) tests of this part are left"
    shift $(($# > batch ? batch : $#))
  done
}
in_batches "$previous" "${of_previous[@]}"
in_batches "$reader" "${of_reader[@]}"
in_batches "$before" "${of_step[@]}"

of() { awk -F'\t' -v stage="$1" -v commit="$2" -v wanted="$3" '$1 == stage && $2 == commit && index(wanted, $4) && $3 !~ /^\(/ {print $3}' "$results"; }
note 'the red ones again, one at a time: a test can fail because eight ran at once'
for commit in $(printf '%s\n' "$previous" "$reader" "$before" | awk '!seen[$0]++'); do
  mapfile -t red < <(of first "$commit" 'fail missing')
  for test in "${red[@]}"; do
    ((SECONDS < last_start)) || { echo "NOT REPEATED $test"; continue; }
    run alone "$root" "$scratch/tested.test" "$commit" 1 "$alone_limit" "$test"
  done
done

if ((SECONDS < last_start)) && grep -qE $'^alone\t.*\t(fail|missing)$' "$results"; then
  note 'the tests that are red alone, in the tree of the release before'
  tree=$scratch/src/$previous
  if git -C "$tree" -c advice.detachedHead=false checkout -q --detach "$previous" &&
    (cd "$tree" && bun install --frozen-lockfile) >"$logs/install-previous.log" 2>&1 &&
    contracts "$tree" previous && compile "$tree" "$scratch/previous.test"; then
    for commit in $(printf '%s\n' "$previous" "$reader" "$before" | awk '!seen[$0]++'); do
      mapfile -t red < <(comm -12 <(of alone "$commit" 'fail missing' | sort) <(cd "$tree/$package" && "$scratch/previous.test" -test.list '^Test' | sort))
      for test in "${red[@]}"; do
        ((SECONDS < last_start)) || { echo "NOT COMPARED $test"; continue; }
        run inherited "$tree" "$scratch/previous.test" "$commit" 1 "$alone_limit" "$test"
      done
    done
  else
    echo 'the tree of the release before does not build, so nothing says which red ones are inherited'
  fi
fi

echo '== VERDICTS'
python3 - "$results" "${all[@]}" <<'PY' || bad=1
import sys
seen = {}
for line in open(sys.argv[1]):
    stage, commit, name, action = line.rstrip('\n').split('\t')
    seen.setdefault(name, {})[stage] = action
count = {}
for name in sys.argv[2:]:
    stages = seen.get(name, {})
    first, alone, inherited = stages.get('first', 'missing'), stages.get('alone'), stages.get('inherited')
    if first in ('pass', 'skip'):
        verdict = {'pass': 'passes', 'skip': 'NOT RUN, it skipped'}[first]
    elif alone == 'pass':
        verdict = 'passes alone, failed beside others'
    elif alone == 'skip':
        verdict = 'NOT RUN, it skipped'
    elif alone is None:
        verdict = 'RED, and not repeated'
    else:
        verdict = {'fail': 'RED, and red in the tree of the release before', 'pass': 'RED, and green in the tree of the release before',
                   'skip': 'RED, and skips in the tree of the release before', 'missing': 'RED, and without a result in the tree of the release before'}.get(inherited, 'RED, and not compared: that tree lacks the test, does not build, or time ran out')
    count[verdict] = count.get(verdict, 0) + 1
    if verdict != 'passes':
        print(f'VERDICT\t{name}\t{verdict}')
if '(the binary itself)' in seen:
    count['RED, a check of the binary itself, see PACKAGE'] = 1
for verdict, n in sorted(count.items()):
    print(f'COUNT\t{n}\t{verdict}')
sys.exit(any(v.startswith(('RED', 'NOT RUN')) for v in count) or not count)
PY
[ -z "${LEGION_E2E_CASE_RECEIPTS:-}" ] || echo ran >>"$LEGION_E2E_CASE_RECEIPTS"
note "exit $bad"
exit "$bad"
