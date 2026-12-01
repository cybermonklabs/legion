#!/usr/bin/env bash
# Exercise embed-timing.sh with no Go toolchain and no model service: a stand-in go records each
# call's arguments, its directory, the variables TestQueryEmbeddingTimes reads and a copy of the set
# dump it was handed, and exits as the case says. python3 is the real one, because the set reader
# the script runs (through embed-harness.sh dump-set) is scripts/search-measure's own. The set is
# the fixture of internal/dispatch/embedharness/testdata, captured from score_set.py (CAPTURED.md).
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
envoy=$(cd -- "$here/.." && pwd)
fixtures=$envoy/internal/dispatch/embedharness/testdata
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/bin"
export TIMING_TEST_WORK="$work"

cat > "$work/bin/go" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
work=$TIMING_TEST_WORK
{ printf 'go'; printf ' %s' "$@"; printf '\n'; } >> "$work/calls"
pwd >> "$work/directories"
for name in $(compgen -e | grep -E '^DISPATCH_(EMBED|AZURE)_' | LC_ALL=C sort); do
  printf '%s=%q\n' "$name" "${!name}"
done > "$work/env"
if [[ -n ${DISPATCH_EMBED_TIMING_SET:-} && -e $DISPATCH_EMBED_TIMING_SET ]]; then
  cp -p -- "$DISPATCH_EMBED_TIMING_SET" "$work/seen-dump"
  stat -c %a "$DISPATCH_EMBED_TIMING_SET" > "$work/seen-mode"
fi
printf '=== RUN   TestQueryEmbeddingTimes\n'
if [[ -n ${TIMING_TEST_FAILS:-} ]]; then
  printf -- '--- FAIL: TestQueryEmbeddingTimes\nFAIL\n'
  exit 1
fi
printf -- '--- PASS: TestQueryEmbeddingTimes\nok\n'
FAKE
chmod +x "$work/bin/go"

set_file=$fixtures/set.jsonl.gz
# The issue the fixture set is frozen on (quality_set_test.py's ISSUE).
set_issue=ACME-42
current='name=embed-v4,kind=azure,endpoint=https://example.invalid/models,deployment=embed-v-4-0,tokens_per_minute=3000000,current=true'
other='name=embed-v5-fast,kind=azure,endpoint=https://example.invalid/models,deployment=embed-v-5-pro,query_deployment=embed-v-5-fast,tokens_per_minute=1000000'

status=0
run_timing() {
  : > "$work/calls"
  : > "$work/directories"
  rm -f -- "$work/env" "$work/seen-dump" "$work/seen-mode"
  status=0
  (cd -- "$work" && PATH="$work/bin:$PATH" bash "$here/embed-timing.sh" "$@") > "$work/stdout" 2> "$work/err" || status=$?
}
case_name=
fail() {
  printf 'FAIL: %s (exit %s)\n' "$case_name" "$status" >&2
  cat "$work/err" "$work/stdout" >&2
  exit 1
}
pass() { printf 'PASS: %s\n' "$case_name"; }
# ran TIMEOUT: the run's one go call is TestQueryEmbeddingTimes by name alone, in packages/envoy.
ran() {
  [[ $(cat "$work/calls") == "go test -count=1 -timeout $1 -run ^TestQueryEmbeddingTimes\$ -v ./internal/dispatch/embedharness/" &&
    $(cat "$work/directories") == "$envoy" ]]
}
# exported NAME VALUE: the go call ran with NAME set to VALUE.
exported() { grep -Fxq -- "$1=$(printf '%q' "$2")" "$work/env"; }
# no_text FILE... succeeds when no FILE holds the text of a query of the set.
no_text() { ! grep -Fq -e 'parcel delivery' -e 'find a parcel' -e 'Where is my parcel' "$@"; }

for text in 'parcel delivery' 'find a parcel' 'Where is my parcel'; do
  grep -Fq "\"text\": \"$text\"" "$fixtures/set-dump.jsonl" ||
    { printf 'FAIL: the fixture set holds no query %s\n' "$text" >&2; exit 1; }
done

case_name='the timing runs TestQueryEmbeddingTimes alone, in packages/envoy, with the set dumped for its owner alone and each option as the variable the test reads'
printf 'a stand-in for the federated token the Job projects\n' > "$work/federated"
run_timing --set "$set_file" --set-issue "$set_issue" --candidate "$current" --candidate "$other" --span 1h30m --timeout 3h \
  --azure-tenant-id tenant-1 --azure-client-id client-1 --azure-token-file federated
[[ $status == 0 ]] && ran 3h && exported DISPATCH_EMBED_TIMING 1 && exported DISPATCH_EMBED_TIMING_SPAN 1h30m &&
  exported DISPATCH_EMBED_TIMING_CANDIDATES "$current"$'\n'"$other" && exported DISPATCH_AZURE_TENANT_ID tenant-1 &&
  exported DISPATCH_AZURE_CLIENT_ID client-1 && exported DISPATCH_AZURE_FEDERATED_TOKEN_FILE "$work/federated" || fail
dump=$(sed -n 's/^DISPATCH_EMBED_TIMING_SET=//p' "$work/env")
cmp -s "$work/seen-dump" "$fixtures/set-dump.jsonl" && [[ $(cat "$work/seen-mode") == 600 && ! -e $dump ]] &&
  no_text "$work/stdout" "$work/err" || fail
pass

case_name='an option left out is its default: an hour, no -timeout bound and no Azure sign-in'
run_timing --set "$set_file" --set-issue "$set_issue" --candidate 'name=dev,kind=dev,current=true'
[[ $status == 0 ]] && ran 0 && exported DISPATCH_EMBED_TIMING_SPAN 1h && exported DISPATCH_AZURE_TENANT_ID '' &&
  exported DISPATCH_AZURE_FEDERATED_TOKEN_FILE '' || fail
pass

case_name='a timing whose test fails fails, and still removes the set dump'
TIMING_TEST_FAILS=1 run_timing --set "$set_file" --set-issue "$set_issue" --candidate "$current"
dump=$(sed -n 's/^DISPATCH_EMBED_TIMING_SET=//p' "$work/env")
[[ $status == 1 && ! -e $dump ]] && grep -Fxq 'embed-timing: the timing failed (go test exited 1)' "$work/err" || fail
pass

case_name='a set the reader refuses stops the run before the test'
gzip -dc -- "$set_file" | tail -n +2 | gzip -n > "$work/headless.jsonl.gz"
run_timing --set "$work/headless.jsonl.gz" --set-issue "$set_issue" --candidate "$current"
[[ $status == 1 && ! -s $work/calls ]] && grep -Fq 'embed-harness: the set reader refused' "$work/err" && no_text "$work/stdout" "$work/err" || fail
pass

case_name='a usage error runs no test'
while IFS= read -r arguments; do
  # shellcheck disable=SC2086 # each line is a list of arguments, none with a space
  run_timing $arguments
  [[ $status == 2 && ! -s $work/calls && ! -s $work/stdout ]] ||
    { printf 'the case: embed-timing.sh %s\n' "$arguments" >> "$work/err"; fail; }
done <<ARGUMENTS

--candidate $current
--set $set_file
--set $work/absent.jsonl.gz --candidate $current
--set $set_file --candidate $current --span 59m
--set $set_file --candidate $current --span 3599s
--set $set_file --candidate $current --span soon
--set $set_file --candidate $current --span 1h --resume
--set $set_file --candidate $current --azure-token-file $work/absent
--set $set_file --candidate
ARGUMENTS
run_timing --set "$set_file" --candidate "$current"$'\n'"$other"
[[ $status == 2 && ! -s $work/calls ]] && grep -Fq 'a --candidate holds a line break' "$work/err" || fail
pass
