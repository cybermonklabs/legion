#!/usr/bin/env bash
# Exercise embed-harness.sh with no Go toolchain, no database and no model service: a stand-in go
# records each call's arguments, its directory and the variables the harness's tests read, writes
# saved runs where TestEmbeddingHarness would, and exits as the case says. python3 is the real
# one, because the set reader, the saved-run writer and the frame reader the script runs are
# scripts/search-measure's own. The set and the saved runs are the fixtures of
# internal/dispatch/embedharness/testdata, captured from score_set.py (CAPTURED.md there).
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
envoy=$(cd -- "$here/.." && pwd)
measure=$(cd -- "$here/../../.." && pwd)/scripts/search-measure
fixtures=$envoy/internal/dispatch/embedharness/testdata
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/bin" "$work/env"
export HARNESS_TEST_WORK="$work" HARNESS_TEST_FIXTURES="$fixtures"

cat > "$work/bin/go" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
work=$HARNESS_TEST_WORK
{ printf 'go'; printf ' %s' "$@"; printf '\n'; } >> "$work/calls"
pwd >> "$work/directories"
call=$(grep -c '' "$work/calls")
for name in $(compgen -e | grep -E '^DISPATCH_(EMBED|AZURE)_|^DISPATCH_BENCH_DATABASE_URL$' | LC_ALL=C sort); do
  printf '%s=%q\n' "$name" "${!name}"
done > "$work/env/$call"
pattern=
while (($#)); do
  if [[ $1 == -run ]]; then pattern=$2; fi
  shift
done
printf '=== RUN   %s\n' "$pattern"
if [[ $pattern == '^TestEmbeddingHarness$' ]]; then
  for run in ${HARNESS_TEST_RUNS:-}; do
    cp -- "$HARNESS_TEST_FIXTURES/saved-run.jsonl.gz" "$DISPATCH_EMBED_HARNESS_OUT/$run.jsonl.gz"
  done
fi
if [[ $pattern == "^${HARNESS_TEST_FAILS:-none}\$" ]]; then
  printf -- '--- FAIL: %s\nFAIL\n' "$pattern"
  exit 1
fi
printf -- '--- PASS: %s\nok\n' "$pattern"
FAKE
chmod +x "$work/bin/go"

set_file=$fixtures/set.jsonl.gz
# The issue the fixture set is frozen on (quality_set_test.py's ISSUE).
set_issue=ACME-42
copy='postgres://tester@127.0.0.1:5999/copy?sslmode=disable'
served='http://127.0.0.1:4455'
commit=0123456789abcdef0123456789abcdef01234567
current='name=embed-v4,kind=azure,endpoint=https://example.invalid/models,deployment=embed-v-4-0,tokens_per_minute=3000000,current=true'
other='name=embed-v5,kind=azure,endpoint=https://example.invalid/models,deployment=embed-v-5-0,size=1024,tokens_per_minute=1000000,steps=new'
# The fixture saved run as a mode prints it: its line count and the sha256 of its lines.
run_lines=$(gzip -dc -- "$fixtures/saved-run.jsonl.gz" | wc -l)
run_digest=$(gzip -dc -- "$fixtures/saved-run.jsonl.gz" | sha256sum | cut -d' ' -f1)

# run_harness ARGUMENT...: one run of the script, in the directory `from`, with the copy's database
# URL `database` and the stand-in go first on PATH.
status=0
from=$work
database=$copy
run_harness() {
  : > "$work/calls"
  : > "$work/directories"
  rm -rf -- "$work/env"
  mkdir "$work/env"
  status=0
  (cd -- "$from" && DISPATCH_BENCH_DATABASE_URL=$database COPY_RUN_URL=$served PATH="$work/bin:$PATH" \
    bash "$here/embed-harness.sh" "$@") > "$work/stdout" 2> "$work/err" || status=$?
}
case_name=
fail() {
  printf 'FAIL: %s (exit %s)\n' "$case_name" "$status" >&2
  cat "$work/err" "$work/stdout" >&2
  exit 1
}
pass() { printf 'PASS: %s\n' "$case_name"; }
# ran TEST[:TIMEOUT]...: the run's go calls are these tests of the harness's package, each by its
# name alone and in packages/envoy, in this order, and no other call.
ran() {
  local calls='' directories='' entry
  for entry in "$@"; do
    calls+="go test -count=1 -timeout ${entry#*:} -run ^${entry%%:*}\$ -v ./internal/dispatch/embedharness/"$'\n'
    directories+=$envoy$'\n'
  done
  [[ $(cat "$work/calls") == "${calls%$'\n'}" && $(cat "$work/directories") == "${directories%$'\n'}" ]]
}
# exported CALL NAME VALUE: the go call numbered CALL ran with NAME set to VALUE.
exported() { grep -Fxq -- "$2=$(printf '%q' "$3")" "$work/env/$1"; }
# value CALL NAME prints what the go call numbered CALL ran with NAME set to, a path.
value() { sed -n "s/^$2=//p" "$work/env/$1"; }
# run_directory OUT prints the one directory a run made under OUT.
run_directory() {
  local found=("$1"/embed-harness.*)
  [[ ${#found[@]} == 1 && -d ${found[0]} ]] && printf '%s\n' "${found[0]}"
}
# no_run_directory OUT succeeds when no run made a directory under OUT.
no_run_directory() { [[ -z $(shopt -s nullglob; printf '%s' "$1"/embed-harness.*) ]]; }
# no_text FILE... succeeds when no FILE holds the text of a query of the set.
no_text() { ! grep -Fq -e 'parcel delivery' -e 'find a parcel' -e 'Where is my parcel' "$@"; }
# printed FILE NAME... succeeds when FILE holds each saved run NAME between its begin line and
# its end line, with the fixture's line count and digest, and no other saved run.
printed() {
  local file=$1 name
  shift
  [[ $(grep -c '^embed-harness: saved run .* begins$' "$file") == "$#" ]] || return 1
  for name in "$@"; do
    grep -Fxq "embed-harness: saved run $name begins" "$file" &&
      grep -Fxq "embed-harness: saved run $name ends: $run_lines lines, sha256 $run_digest" "$file" || return 1
  done
}
# unpacked DIR NAME... succeeds when DIR holds each saved run NAME, the fixture's lines byte for
# byte (score_set.py's writer wrote both), and nothing else.
unpacked() {
  local directory=$1 name entries want=''
  shift
  (($# == 0)) || want=$(printf '%s.jsonl.gz\n' "$@" | LC_ALL=C sort)
  entries=$(shopt -s dotglob nullglob; cd -- "$directory" && printf '%s\n' *)
  [[ $entries == "$want" ]] || return 1
  for name in "$@"; do
    [[ $(gzip -dc -- "$directory/$name.jsonl.gz" | sha256sum | cut -d' ' -f1) == "$run_digest" ]] || return 1
  done
}

# The leak checks below read for these texts, so they must be the set's.
for text in 'parcel delivery' 'find a parcel' 'Where is my parcel'; do
  grep -Fq "\"text\": \"$text\"" "$fixtures/set-dump.jsonl" ||
    { printf 'FAIL: the fixture set holds no query %s\n' "$text" >&2; exit 1; }
done

case_name='dump-set writes the set as score_set.py reads it, the captured fixture byte for byte, for its owner alone, and prints no query text'
run_harness dump-set --set "$set_file" --set-issue "$set_issue" --out "$work/dump.jsonl"
[[ $status == 0 && ! -s $work/calls && ! -s $work/stdout ]] && cmp -s "$work/dump.jsonl" "$fixtures/set-dump.jsonl" &&
  [[ $(stat -c %a "$work/dump.jsonl") == 600 ]] && grep -Fxq 'embed-harness: set version 1, 3 queries' "$work/err" &&
  no_text "$work/err" || fail
pass

case_name='dump-set over a file that anyone can read leaves the set for its owner alone'
printf 'the dump of an earlier run\n' > "$work/dump.jsonl"
chmod 644 "$work/dump.jsonl"
run_harness dump-set --set "$set_file" --set-issue "$set_issue" --out "$work/dump.jsonl"
[[ $status == 0 ]] && cmp -s "$work/dump.jsonl" "$fixtures/set-dump.jsonl" &&
  [[ $(stat -c %a "$work/dump.jsonl") == 600 ]] || fail
pass

case_name='compare runs TestEmbeddingHarness alone, in packages/envoy, with each option as the variable the test reads, and prints each saved run whole'
printf 'a stand-in for the federated token the Job projects\n' > "$work/federated"
HARNESS_TEST_RUNS='embed-v4.text-1 embed-v5.text-2-issue-2000' run_harness compare --set "$set_file" --set-issue "$set_issue" \
  --out "$work/out" --candidate "$current" --candidate "$other" --spec-runes 2000,30000 --sample 100000 --seed 7 --limit 10 \
  --keywords "$fixtures/keywords-only.jsonl.gz" --commit "$commit" --concurrency 2 --timeout 9h \
  --azure-tenant-id tenant-1 --azure-client-id client-1 --azure-token-file "$work/federated"
directory=$(run_directory "$work/out") || fail
[[ $status == 0 ]] && ran TestEmbeddingHarness:9h || fail
while IFS='=' read -r name want; do
  exported 1 "$name" "$want" || { printf 'the test ran without %s=%s\n' "$name" "$want" >> "$work/err"; fail; }
done <<VARIABLES
DISPATCH_BENCH_DATABASE_URL=$copy
DISPATCH_EMBED_HARNESS=1
DISPATCH_EMBED_HARNESS_SET=$directory/set-dump.jsonl
DISPATCH_EMBED_HARNESS_OUT=$directory
DISPATCH_EMBED_HARNESS_SPEC_RUNES=2000,30000
DISPATCH_EMBED_HARNESS_SAMPLE=100000
DISPATCH_EMBED_HARNESS_SEED=7
DISPATCH_EMBED_HARNESS_LIMIT=10
DISPATCH_EMBED_HARNESS_KEYWORDS=$fixtures/keywords-only.jsonl.gz
DISPATCH_EMBED_HARNESS_SERVER_URL=$served
DISPATCH_EMBED_HARNESS_COMMIT=$commit
DISPATCH_EMBED_HARNESS_CONCURRENCY=2
DISPATCH_AZURE_TENANT_ID=tenant-1
DISPATCH_AZURE_CLIENT_ID=client-1
DISPATCH_AZURE_FEDERATED_TOKEN_FILE=$work/federated
VARIABLES
exported 1 DISPATCH_EMBED_HARNESS_CANDIDATES "$current"$'\n'"$other" &&
  cmp -s "$directory/set-dump.jsonl" "$fixtures/set-dump.jsonl" && [[ $(stat -c %a "$directory/set-dump.jsonl") == 600 ]] &&
  printed "$work/stdout" embed-v4.text-1 embed-v5.text-2-issue-2000 &&
  [[ $(tail -n 1 "$work/stdout") == "embed-harness: 2 saved runs in $directory" ]] &&
  no_text "$work/stdout" "$work/err" || fail
cp -- "$work/stdout" "$work/printed"
pass

case_name='an option left out reaches the test as an empty variable, which the test reads as its default, and the served URL comes from --server-url'
HARNESS_TEST_RUNS='dev.text-1' run_harness compare --set "$set_file" --set-issue "$set_issue" --out "$work/defaults" \
  --candidate 'name=dev,kind=dev,current=true' --server-url http://127.0.0.1:9
[[ $status == 0 ]] && ran TestEmbeddingHarness:0 || fail
for name in SPEC_RUNES SAMPLE SEED LIMIT KEYWORDS COMMIT CONCURRENCY; do
  exported 1 "DISPATCH_EMBED_HARNESS_$name" '' || fail
done
exported 1 DISPATCH_EMBED_HARNESS_SERVER_URL http://127.0.0.1:9 && exported 1 DISPATCH_AZURE_FEDERATED_TOKEN_FILE '' &&
  exported 1 DISPATCH_EMBED_HARNESS_CANDIDATES 'name=dev,kind=dev,current=true' || fail
pass

case_name='unpack writes the saved runs a compare printed, from its output, as score_set.py writes one'
run_harness unpack --output "$work/printed" --out "$work/unpacked"
[[ $status == 0 && ! -s $work/calls ]] && unpacked "$work/unpacked" embed-v4.text-1 embed-v5.text-2-issue-2000 &&
  [[ $(cat "$work/stdout") == "$work/unpacked/embed-v4.text-1.jsonl.gz"$'\n'"$work/unpacked/embed-v5.text-2-issue-2000.jsonl.gz" ]] || fail
pass

case_name='unpack reads the same runs from the copy run'"'"'s log, out of the frame of this script'"'"'s output and of no other script'"'"'s'
python3 -B - "$measure" "$work/printed" "$work/raw.log" "$work/other.log" "$work/open.log" <<'PY'
import sys
from pathlib import Path

sys.path.insert(0, sys.argv[1])
import copy_frames

printed = Path(sys.argv[2]).read_text(encoding="utf-8")
other = {"kind": "script", "build": "main", "commit": "0" * 40, "exit_status": 0,
         "path": "packages/envoy/scripts/search-latency-compare.sh",
         "output": "embed-harness: saved run other begins\nnot a saved run\n"}
harness = {"kind": "script", "build": "head", "commit": "1" * 40, "exit_status": 0,
           "path": "packages/envoy/scripts/embed-harness.sh", "output": printed}
# The whole log of a run, the log of a run that ran another script alone, and a log with no END.
for path, records, ended in ((sys.argv[3], [other, harness], True), (sys.argv[4], [other], True),
                             (sys.argv[5], [harness], False)):
    with open(path, "w", encoding="utf-8", newline="\n") as stream:
        writer = copy_frames.FrameWriter(stream)
        writer.write({"kind": "stage", "name": "script", "build": "head"})
        for record in records:
            writer.write(record)
        if ended:
            writer.end()
PY
run_harness unpack --log "$work/raw.log" --out "$work/from-log"
[[ $status == 0 && ! -s $work/calls ]] && unpacked "$work/from-log" embed-v4.text-1 embed-v5.text-2-issue-2000 || fail
pass

case_name='unpack refuses an output that was cut inside a run or after a whole one, a run whose lines changed, an output or a log with no saved run and a log with no end, and writes no run of any'
head -n -2 "$work/printed" > "$work/cut"
# Cut after the first run's end line: every frame it holds is whole, and the count line
# print_runs ends with is what says how many there were.
head -n "$(grep -n -m 1 'embed-harness: saved run .* ends: ' "$work/printed" | cut -d: -f1)" "$work/printed" > "$work/cut-whole"
sed 's/"rank": 1,/"rank": 2,/' "$work/printed" > "$work/changed"
cmp -s "$work/printed" "$work/changed" && fail
printf 'ok\n' > "$work/empty"
while IFS='|' read -r source file message; do
  rm -rf -- "$work/refused"
  run_harness unpack "--$source" "$work/$file" --out "$work/refused"
  [[ $status == 1 && ! -s $work/calls && ! -s $work/stdout ]] && grep -Fq -- "$message" "$work/err" && unpacked "$work/refused" ||
    { printf 'the case: %s, want the refusal %s\n' "$file" "$message" >> "$work/err"; fail; }
done <<'REFUSALS'
output|cut|saved run embed-v5.text-2-issue-2000 has no end: the output was cut
output|changed|is not whole
output|cut-whole|the output holds 1 saved runs and no count of them
output|empty|the output holds no saved run
output|missing|cannot read the script's output
log|other.log|the log frames no output of embed-harness.sh
log|open.log|the copy run's log is refused
REFUSALS
pass

case_name='a compare whose test fails prints the saved runs it wrote before it failed, and fails'
HARNESS_TEST_RUNS='embed-v4.text-1' HARNESS_TEST_FAILS=TestEmbeddingHarness run_harness compare --set "$set_file" \
  --set-issue "$set_issue" --out "$work/failed" --candidate "$current"
[[ $status == 1 ]] && ran TestEmbeddingHarness:0 && printed "$work/stdout" embed-v4.text-1 &&
  grep -Fxq 'embed-harness: the harness failed (go test exited 1)' "$work/err" || fail
cp -- "$work/stdout" "$work/printed-failed"
run_harness unpack --output "$work/printed-failed" --out "$work/unpacked-failed"
[[ $status == 0 ]] && unpacked "$work/unpacked-failed" embed-v4.text-1 || fail
pass

case_name='a compare that wrote no saved run says so'
HARNESS_TEST_FAILS=TestEmbeddingHarness run_harness compare --set "$set_file" --set-issue "$set_issue" --out "$work/none" --candidate "$current"
directory=$(run_directory "$work/none") || fail
[[ $status == 1 ]] && printed "$work/stdout" && [[ $(tail -n 1 "$work/stdout") == "embed-harness: 0 saved runs in $directory" ]] || fail
pass

case_name='fusion-control runs its test with main'"'"'s two saved runs by their absolute paths, in a directory it removes'
from=$fixtures
run_harness fusion-control --set set.jsonl.gz --set-issue "$set_issue" --keywords keywords-only.jsonl.gz --full saved-run.jsonl.gz --candidate "$current"
from=$work
[[ $status == 0 ]] && ran TestHarnessFusionMatchesMainsFullSearch:0 && exported 1 DISPATCH_EMBED_HARNESS_FUSION_CONTROL 1 &&
  exported 1 DISPATCH_EMBED_HARNESS_KEYWORDS "$fixtures/keywords-only.jsonl.gz" &&
  exported 1 DISPATCH_EMBED_HARNESS_FULL "$fixtures/saved-run.jsonl.gz" && ! grep -q '^DISPATCH_EMBED_HARNESS=' "$work/env/1" || fail
directory=$(dirname -- "$(value 1 DISPATCH_EMBED_HARNESS_SET)")
[[ $directory == */embed-harness.* && $(value 1 DISPATCH_EMBED_HARNESS_OUT) == "$directory" && ! -e $directory && ! -e $(dirname -- "$directory") ]] &&
  no_text "$work/stdout" "$work/err" || fail
pass

case_name='sample-control with the harness'"'"'s saved run runs its test alone, with the run, the floor and the head'"'"'s set'
unmeasured="$current,steps=none"
run_harness sample-control --set "$set_file" --set-issue "$set_issue" --out "$work/control" --candidate "$unmeasured" --candidate "$other" \
  --spec-runes 30000 --floor 0.31 --set-id 7 --run "$fixtures/saved-run.jsonl.gz"
directory=$(run_directory "$work/control") || fail
[[ $status == 0 ]] && ran TestHarnessSampleControl:0 && exported 1 DISPATCH_EMBED_HARNESS_SAMPLE_CONTROL 1 &&
  exported 1 DISPATCH_EMBED_HARNESS_RUN "$fixtures/saved-run.jsonl.gz" && exported 1 DISPATCH_EMBED_HARNESS_FLOOR 0.31 &&
  exported 1 DISPATCH_EMBED_HARNESS_SET_ID 7 && exported 1 DISPATCH_EMBED_HARNESS_OUT "$directory" &&
  exported 1 DISPATCH_EMBED_HARNESS_CANDIDATES "$unmeasured"$'\n'"$other" && printed "$work/stdout" || fail
pass

case_name='sample-control with no saved run runs the harness first and then its test on the run the harness wrote, and fails when its test fails'
HARNESS_TEST_RUNS='embed-v5.text-2-issue-30000' HARNESS_TEST_FAILS=TestHarnessSampleControl run_harness sample-control --set "$set_file" \
  --set-issue "$set_issue" --out "$work/gate" --candidate "$unmeasured" --candidate "$other" --floor 0.31
directory=$(run_directory "$work/gate") || fail
[[ $status == 1 ]] && ran TestEmbeddingHarness:0 TestHarnessSampleControl:0 && exported 1 DISPATCH_EMBED_HARNESS 1 &&
  exported 2 DISPATCH_EMBED_HARNESS_SAMPLE_CONTROL 1 && exported 2 DISPATCH_EMBED_HARNESS_RUN '' &&
  exported 2 DISPATCH_EMBED_HARNESS_OUT "$directory" && [[ -s $directory/embed-v5.text-2-issue-30000.jsonl.gz ]] &&
  printed "$work/stdout" embed-v5.text-2-issue-30000 || fail
HARNESS_TEST_FAILS=TestEmbeddingHarness run_harness sample-control --set "$set_file" --set-issue "$set_issue" --out "$work/gate-failed" \
  --candidate "$other,current=true" --floor 0.31
[[ $status == 1 ]] && ran TestEmbeddingHarness:0 || fail
pass

case_name='fit-floor runs TestFloorFit on the table, by its absolute path, with no database'
printf '{"current": {"open_pairs": 1, "every_pairs": 2}, "floors": []}\n' > "$work/table.json"
database=''
run_harness fit-floor --table table.json
database=$copy
[[ $status == 0 ]] && ran TestFloorFit:0 && exported 1 DISPATCH_EMBED_FLOOR_TABLE "$work/table.json" || fail
pass

case_name='a set the reader refuses stops the run before any test'
gzip -dc -- "$set_file" | tail -n +2 | gzip -n > "$work/headless.jsonl.gz"
run_harness compare --set "$work/headless.jsonl.gz" --set-issue "$set_issue" --out "$work/refused-set" --candidate "$current"
[[ $status == 1 && ! -s $work/calls ]] && grep -Fq 'embed-harness: the set reader refused' "$work/err" && no_text "$work/stdout" "$work/err" || fail
pass

case_name='a usage error runs no test and leaves nothing under --out'
usage="$work/usage"
while IFS= read -r arguments; do
  # shellcheck disable=SC2086 # each line is a list of arguments, none with a space
  run_harness $arguments
  [[ $status == 2 && ! -s $work/calls && ! -s $work/stdout ]] && no_run_directory "$usage" ||
    { printf 'the case: embed-harness.sh %s\n' "$arguments" >> "$work/err"; fail; }
done <<ARGUMENTS

resume --out $usage
compare --out $usage --candidate $current
compare --set $set_file --candidate $current
compare --set $set_file --out $usage
compare --set $work/absent.jsonl.gz --out $usage --candidate $current
compare --set $set_file --out $usage --candidate $current --keywords $work/absent.jsonl.gz
compare --set $set_file --out $usage --candidate $current --azure-token-file $work/absent
compare --set $set_file --out $usage --candidate $current --sample
compare --set $set_file --out $usage --candidate $current --sample --seed
compare --set $set_file --out $usage --candidate $current --resume 1
fusion-control --set $set_file --keywords $fixtures/keywords-only.jsonl.gz --candidate $current
fusion-control --set $set_file --keywords $fixtures/keywords-only.jsonl.gz --full $work/absent.jsonl.gz --candidate $current
sample-control --set $set_file --out $usage --candidate $current
sample-control --set $set_file --out $usage --floor 0.31
sample-control --set $set_file --out $usage --candidate $current --candidate $other --floor 0.31
sample-control --set $set_file --out $usage --candidate $current --spec-runes 2000,30000 --floor 0.31
sample-control --set $set_file --out $usage --candidate $current --floor 0.31 --run $work/absent.jsonl.gz
fit-floor
fit-floor --table $work/absent.json
unpack --out $usage
unpack --log $work/raw.log --output $work/printed --out $usage
unpack --output $work/printed
dump-set --set $set_file
ARGUMENTS
run_harness compare --set "$set_file" --out "$usage" --candidate "$current"$'\n'"$other"
[[ $status == 2 && ! -s $work/calls ]] && grep -Fq 'a --candidate holds a line break' "$work/err" && no_run_directory "$usage" || fail
database=''
run_harness compare --set "$set_file" --out "$usage" --candidate "$current"
database=$copy
[[ $status == 2 && ! -s $work/calls ]] && grep -Fq 'DISPATCH_BENCH_DATABASE_URL must name the copy' "$work/err" && no_run_directory "$usage" || fail
pass
