#!/usr/bin/env bash
# Exercise embed-capture.sh with no Go toolchain and no model service: a stand-in go records each
# call's arguments, its directory and the variables TestCaptureServiceAnswers reads, writes the
# fixtures the case names where the test would, and exits as the case says. python3 is the real
# one, because the frame reader unpack runs is scripts/search-measure's own.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
envoy=$(cd -- "$here/.." && pwd)
measure=$(cd -- "$here/../../.." && pwd)/scripts/search-measure
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/bin"
export CAPTURE_TEST_WORK="$work"

# fixture CANDIDATE SHAPE: a fixture's one line, as TestCaptureServiceAnswers writes one.
fixture() {
  printf '{"candidate":"%s","form":"cohere-azure","shape":"%s","size":1536,"input":"query","placeholders":["{deployment}","{endpoint}"],"exchanges":[{"request":{"method":"POST","url":"{endpoint}/embeddings?api-version=2024-05-01-preview","body":{"model":"{deployment}"}},"answer":{"status":200,"took_ms":5,"body":{"data":[{"index":0,"embedding":[1,0]}]}}}]}\n' "$1" "$2"
}
export -f fixture

cat > "$work/bin/go" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
work=$CAPTURE_TEST_WORK
{ printf 'go'; printf ' %s' "$@"; printf '\n'; } >> "$work/calls"
pwd >> "$work/directories"
for name in $(compgen -e | grep -E '^DISPATCH_(EMBED|AZURE)_' | LC_ALL=C sort); do
  printf '%s=%q\n' "$name" "${!name}"
done > "$work/env"
for name in ${CAPTURE_TEST_FIXTURES:-}; do
  mkdir -p -- "$DISPATCH_EMBED_CAPTURE_OUT/${name%/*}"
  fixture "${name%/*}" "${name#*/}" > "$DISPATCH_EMBED_CAPTURE_OUT/$name.json"
done
printf '=== RUN   TestCaptureServiceAnswers\n'
if [[ -n ${CAPTURE_TEST_FAILS:-} ]]; then
  printf -- '--- FAIL: TestCaptureServiceAnswers\nFAIL\n'
  exit 1
fi
printf -- '--- PASS: TestCaptureServiceAnswers\nok\n'
FAKE
chmod +x "$work/bin/go"

pro='name=cohere-v5-pro,form=cohere-azure,endpoint=https://example.invalid/models,deployment=eval-pro'
gemini='name=gemini-001,form=gemini-001,location=us-west1'
line=$(fixture cohere-v5-pro query)
line_digest=$(printf '%s\n' "$line" | sha256sum | cut -d' ' -f1)

status=0
run_capture() {
  : > "$work/calls"
  : > "$work/directories"
  rm -f -- "$work/env"
  status=0
  (cd -- "$work" && PATH="$work/bin:$PATH" bash "$here/embed-capture.sh" "$@") > "$work/stdout" 2> "$work/err" || status=$?
}
case_name=
fail() {
  printf 'FAIL: %s (exit %s)\n' "$case_name" "$status" >&2
  cat "$work/err" "$work/stdout" >&2
  exit 1
}
pass() { printf 'PASS: %s\n' "$case_name"; }
ran() {
  [[ $(cat "$work/calls") == "go test -count=1 -timeout $1 -run ^TestCaptureServiceAnswers\$ -v ./internal/dispatch/embedharness/" &&
    $(cat "$work/directories") == "$envoy" ]]
}
exported() { grep -Fxq -- "$1=$(printf '%q' "$2")" "$work/env"; }
# printed FILE NAME...: FILE holds each fixture NAME between its begin line and its end line, and
# no other fixture.
printed() {
  local file=$1 name
  shift
  [[ $(grep -c '^embed-capture: fixture .* begins$' "$file") == "$#" ]] || return 1
  for name in "$@"; do
    grep -Fxq "embed-capture: fixture $name.json begins" "$file" &&
      grep -Fxq "embed-capture: fixture $name.json ends: 1 lines, sha256 $(fixture "${name%/*}" "${name#*/}" | sha256sum | cut -d' ' -f1)" "$file" || return 1
  done
}
# unpacked DIR NAME...: DIR holds each fixture NAME, its bytes as the fixture producer writes
# them, and nothing else. The bytes are compared with cmp, since a command substitution would
# strip the trailing newline of both sides and a writer that dropped it would pass.
unpacked() {
  local directory=$1 name want=''
  shift
  (($# == 0)) || want=$(printf '%s.json\n' "$@" | LC_ALL=C sort)
  [[ $(cd -- "$directory" && find . -type f | sed 's|^\./||' | LC_ALL=C sort) == "$want" ]] || return 1
  for name in "$@"; do
    fixture "${name%/*}" "${name#*/}" | cmp -s - "$directory/$name.json" || return 1
  done
}

case_name='capture runs TestCaptureServiceAnswers alone, in packages/envoy, with each option as the variable the test reads, and prints each fixture whole'
printf 'a stand-in for the federated token the Job projects\n' > "$work/federated"
CAPTURE_TEST_FIXTURES='cohere-v5-pro/query cohere-v5-pro/throttled gemini-001/query' run_capture capture --out "$work/out" \
  --candidate "$pro" --candidate "$gemini" --burst-calls 200 --burst-concurrency 8 --timeout 2h \
  --azure-tenant-id tenant-1 --azure-client-id client-1 --azure-token-file federated
directory=$(sed -n 's/^DISPATCH_EMBED_CAPTURE_OUT=//p' "$work/env")
[[ $status == 0 && $directory == "$work"/out/embed-capture.* && -d $directory ]] && ran 2h &&
  exported DISPATCH_EMBED_CAPTURE 1 && exported DISPATCH_EMBED_CAPTURE_CANDIDATES "$pro"$'\n'"$gemini" &&
  exported DISPATCH_EMBED_CAPTURE_BURST_CALLS 200 && exported DISPATCH_EMBED_CAPTURE_BURST_CONCURRENCY 8 &&
  exported DISPATCH_AZURE_TENANT_ID tenant-1 && exported DISPATCH_AZURE_CLIENT_ID client-1 &&
  exported DISPATCH_AZURE_FEDERATED_TOKEN_FILE "$work/federated" &&
  printed "$work/stdout" cohere-v5-pro/query cohere-v5-pro/throttled gemini-001/query &&
  [[ $(tail -n 1 "$work/stdout") == "embed-capture: 3 fixtures in $directory" ]] || fail
cp -- "$work/stdout" "$work/printed"
pass

case_name='an option left out reaches the test as an empty variable, which the test reads as its default'
run_capture capture --out "$work/defaults" --candidate "$gemini"
[[ $status == 0 ]] && ran 0 && exported DISPATCH_EMBED_CAPTURE_BURST_CALLS '' && exported DISPATCH_EMBED_CAPTURE_BURST_CONCURRENCY '' &&
  exported DISPATCH_AZURE_FEDERATED_TOKEN_FILE '' && printed "$work/stdout" || fail
pass

case_name='a capture whose test fails prints the fixtures it wrote before it failed, and fails'
CAPTURE_TEST_FIXTURES='cohere-v5-pro/query' CAPTURE_TEST_FAILS=1 run_capture capture --out "$work/failed" --candidate "$pro"
[[ $status == 1 ]] && printed "$work/stdout" cohere-v5-pro/query &&
  grep -Fxq 'embed-capture: the capture failed (go test exited 1)' "$work/err" || fail
pass

case_name='unpack writes the fixtures a capture printed, from its output, each to its candidate'"'"'s directory'
mkdir "$work/testdata"
run_capture unpack --output "$work/printed" --fixtures "$work/testdata"
[[ $status == 0 && ! -s $work/calls ]] && unpacked "$work/testdata" cohere-v5-pro/query cohere-v5-pro/throttled gemini-001/query &&
  [[ $(stat -c %a "$work/testdata/gemini-001/query.json") == 644 ]] || fail
pass

case_name='unpack reads the same fixtures from the copy run'"'"'s log, out of the frame of this script'"'"'s output and of no other script'"'"'s'
python3 -B - "$measure" "$work/printed" "$work/raw.log" "$work/other.log" "$work/open.log" <<'PY'
import sys
from pathlib import Path

sys.path.insert(0, sys.argv[1])
import copy_frames

printed = Path(sys.argv[2]).read_text(encoding="utf-8")
other = {"kind": "script", "build": "main", "commit": "0" * 40, "exit_status": 0,
         "path": "packages/envoy/scripts/embed-harness.sh",
         "output": "embed-capture: fixture other/query.json begins\nnot a fixture\n"}
capture = {"kind": "script", "build": "head", "commit": "1" * 40, "exit_status": 0,
           "path": "packages/envoy/scripts/embed-capture.sh", "output": printed}
for path, records, ended in ((sys.argv[3], [other, capture], True), (sys.argv[4], [other], True),
                             (sys.argv[5], [capture], False)):
    with open(path, "w", encoding="utf-8", newline="\n") as stream:
        writer = copy_frames.FrameWriter(stream)
        writer.write({"kind": "stage", "name": "script", "build": "head"})
        for record in records:
            writer.write(record)
        if ended:
            writer.end()
PY
mkdir "$work/from-log"
run_capture unpack --log "$work/raw.log" --fixtures "$work/from-log"
[[ $status == 0 && ! -s $work/calls ]] && unpacked "$work/from-log" cohere-v5-pro/query cohere-v5-pro/throttled gemini-001/query || fail
pass

case_name='unpack refuses an output that was cut inside a fixture or after a whole one, a fixture whose lines changed or that names another candidate, an output or a log with no fixture and a log with no end, and writes no fixture of any'
head -n -2 "$work/printed" > "$work/cut"
# Cut after the first fixture's end line: every frame it holds is whole, and the count line
# print_fixtures ends with is what says how many there were.
head -n "$(grep -n -m 1 'embed-capture: fixture .* ends: ' "$work/printed" | cut -d: -f1)" "$work/printed" > "$work/cut-whole"
sed 's/"took_ms":5/"took_ms":6/' "$work/printed" > "$work/changed"
cmp -s "$work/printed" "$work/changed" && fail
other_line=$(fixture gemini-001 query)
{
  printf 'embed-capture: fixture cohere-v5-pro/query.json begins\n%s\n' "$other_line"
  printf 'embed-capture: fixture cohere-v5-pro/query.json ends: 1 lines, sha256 %s\n' "$(printf '%s\n' "$other_line" | sha256sum | cut -d' ' -f1)"
} > "$work/misnamed"
printf 'embed-capture: fixture cohere-v5-pro/query.json begins\n%s\nembed-capture: fixture cohere-v5-pro/query.json ends: 1 lines, sha256 %s\n' \
  "$line" "$line_digest" > "$work/once"
cat "$work/once" "$work/once" > "$work/twice"
printf 'ok\n' > "$work/empty"
while IFS='|' read -r source file message; do
  rm -rf -- "$work/refused"
  mkdir "$work/refused"
  run_capture unpack "--$source" "$work/$file" --fixtures "$work/refused"
  [[ $status == 1 && ! -s $work/calls && ! -s $work/stdout ]] && grep -Fq -- "$message" "$work/err" && unpacked "$work/refused" ||
    { printf 'the case: %s, want the refusal %s\n' "$file" "$message" >> "$work/err"; fail; }
done <<'REFUSALS'
output|cut|fixture gemini-001/query has no end: the output was cut
output|changed|is not whole
output|misnamed|names another candidate or shape
output|twice|is printed twice
output|cut-whole|the output holds 1 fixtures and no count of them
output|empty|the output holds no fixture
output|missing|cannot read the script's output
log|other.log|the log frames no output of embed-capture.sh
log|open.log|the copy run's log is refused
REFUSALS
pass

case_name='a usage error runs no test and leaves nothing under --out'
usage="$work/usage"
while IFS= read -r arguments; do
  # shellcheck disable=SC2086 # each line is a list of arguments, none with a space
  run_capture $arguments
  [[ $status == 2 && ! -s $work/calls && ! -s $work/stdout && ! -e $usage ]] ||
    { printf 'the case: embed-capture.sh %s\n' "$arguments" >> "$work/err"; fail; }
done <<ARGUMENTS

resume --out $usage
capture --candidate $pro
capture --out $usage
capture --out $usage --candidate $pro --burst-calls 0
capture --out $usage --candidate $pro --burst-concurrency many
capture --out $usage --candidate $pro --azure-token-file $work/absent
capture --out $usage --candidate $pro --resume 1
capture --out $usage --candidate
unpack --fixtures $work/testdata
unpack --output $work/printed
unpack --output $work/printed --fixtures $work/absent
unpack --log $work/raw.log --output $work/printed --fixtures $work/testdata
ARGUMENTS
run_capture capture --out "$usage" --candidate "$pro"$'\n'"$gemini"
[[ $status == 2 && ! -s $work/calls && ! -e $usage ]] && grep -Fq 'a --candidate holds a line break' "$work/err" || fail
pass
