#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REAL_LOADGEN=$(realpath -- "${CAMPAIGN_START_TEST_LOADGEN:?set CAMPAIGN_START_TEST_LOADGEN to the loadgen whose job-files prints the results}")
export REAL_LOADGEN
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() {
  printf 'FAIL: %s\n' "$*" >&2
  [ ! -s "$work/out" ] || sed 's/^/  | /' "$work/out" >&2
  exit 1
}

mkdir -p -- "$work/bin" "$work/packed" "$work/tree/stage"
export PATH=$work/bin:$PATH FAKE_DIR=$work/fake
cat >"$work/bin/kubectl" <<'EOF'
#!/usr/bin/env bash
printf 'kubectl %s\n' "$*" >>"$FAKE_DIR/calls"
[ "${FAKE_CLAIM:-}" != refused ] || { echo 'Error from server (Forbidden)' >&2; exit 1; }
[ "${FAKE_CLAIM:-}" != made ] || echo persistentvolumeclaim/c9502-records
EOF
cat >"$work/bin/loadgen" <<'EOF'
#!/usr/bin/env bash
if [ "$1" != campaign ]; then
  case " $* " in *" ${FAKE_UNPRINTED:-no file} "*) exit 9 ;; esac
  exec "$REAL_LOADGEN" "$@"
fi
printf 'loadgen %s\n' "$*" >>"$FAKE_DIR/calls"
cat "$FAKE_DIR/inputs/table.json" >"$FAKE_DIR/table-seen" 2>/dev/null
state=$3
end() {
  mkdir -p -- "$state/reports/9" "$state/reports/10"
  printf 'the ninth report\n' >"$state/reports/9/SHAPES.md"
  printf 'the tenth report\n' >"$state/reports/10/SHAPES.md"
  printf '{"report": 10}\n' >"$state/reports/10/shapes.json"
  printf 'the result, at code %s\n' "$1" >"$state/shapes-result.md"
  printf '{"id": "c9502"}\n' >"$state/state.json"
  exit "$1"
}
[ "$FAKE_END" != nothing ] || exit 1
[ "$FAKE_END" = term ] || end "$FAKE_END"
trap 'end 3' TERM
: >"$FAKE_DIR/running"
while :; do sleep 0.05; done
EOF
chmod +x "$work/bin/kubectl" "$work/bin/loadgen"

printf '{"shapes": []}\n' >"$work/packed/table.json"
tar -cf "$work/inputs.tar" -C "$work/packed" table.json
printf 'a finished check\n' >"$work/tree/stage/check"
(cd "$work/tree" && sha256sum stage/check >SHA256SUMS)
sum() { sha256sum -- "$1" | cut -d' ' -f1; }
other_sum=$(printf other | sha256sum | cut -d' ' -f1)
state=$FAKE_DIR/state
required=(--state "$state" --namespace example-ns --campaign c9502 --title-check-accept meanings.title --inputs "$FAKE_DIR/inputs")
sums=(--pack "$work/inputs.tar=$(sum "$work/inputs.tar")" --tree "$work/tree=$(sum "$work/tree/SHA256SUMS")")
words=(-- -table "$FAKE_DIR/inputs/table.json" -dry-run -- -first-passed 'dispatch://example/comment/1')

fresh() {
  rm -rf -- "$FAKE_DIR"
  mkdir -p -- "$FAKE_DIR/state"
  : >"$FAKE_DIR/calls"
}
run() {
  code=0
  FAKE_CLAIM=$1 FAKE_END=$2 bash "$here/campaign-start.sh" "${@:3}" >"$work/out" 2>&1 || code=$?
}
printed() {
  local file=$state/$1
  grep -qE "^loadtest-file c9502 $1 begin $(stat -c %s "$file") $(sum "$file") [0-9]+\$" "$work/out" && grep -qxF "loadtest-file c9502 $1 end" "$work/out"
}
results() {
  local name
  for name in shapes-result.md state.json reports/10/SHAPES.md reports/10/shapes.json; do
    printed "$name" || fail "$1 did not print $name"
  done
  ! grep -q '^loadtest-file c9502 reports/9/' "$work/out" || fail "$1 printed a report before the last one"
}

look="kubectl -n example-ns get persistentvolumeclaim c9502-records --ignore-not-found -o name"
start="loadgen campaign -state $state -namespace example-ns -campaign c9502 -title-check-accept meanings.title -table $FAKE_DIR/inputs/table.json -dry-run"
take_up="loadgen campaign -state $state -resume -namespace example-ns -campaign c9502 -title-check-accept meanings.title -first-passed dispatch://example/comment/1"

refused() {
  local what=$1 word=$2
  shift 2
  fresh
  run absent 0 "$@"
  [ "$code" = 2 ] || fail "$what ended with $code, want 2"
  grep -qF -- "$word" "$work/out" || fail "$what does not name $word"
  [ ! -s "$FAKE_DIR/calls" ] || fail "$what called $(cat "$FAKE_DIR/calls")"
  [ ! -e "$FAKE_DIR/inputs" ] || fail "$what unpacked inputs"
}
refused "an archive with another sum" "$work/inputs.tar" "${required[@]}" --pack "$work/inputs.tar=$other_sum" "${words[@]}"
refused "an absent archive" "$work/absent.tar" "${required[@]}" "${sums[@]}" --pack "$work/absent.tar=$other_sum" "${words[@]}"
refused "an archive without a sum" "--pack" "${required[@]}" --pack "$work/inputs.tar" "${words[@]}"
refused "a folder with another list of sums" "$work/tree" "${required[@]}" --pack "$work/inputs.tar=$(sum "$work/inputs.tar")" --tree "$work/tree=$other_sum" "${words[@]}"
printf 'another check\n' >"$work/tree/stage/check"
refused "a folder with a changed file" "$work/tree" "${required[@]}" "${sums[@]}" "${words[@]}"
printf 'a finished check\n' >"$work/tree/stage/check"
for option in --state --namespace --campaign --title-check-accept --inputs; do
  given=()
  for ((i = 0; i < ${#required[@]}; i += 2)); do
    [ "${required[i]}" = "$option" ] || given+=("${required[@]:i:2}")
  done
  refused "a start without $option" "$option" "${given[@]}" "${sums[@]}" "${words[@]}"
done
refused "a start without the program's arguments" "--" "${required[@]}" "${sums[@]}"

ends() {
  local what=$1 claim=$2 end=$3 want=$4
  fresh
  run "$claim" "$end" "${required[@]}" "${sums[@]}" "${words[@]}"
  [ "$code" = "$end" ] || fail "$what ended with $code, not with the program's $end"
  [ "$(cat "$FAKE_DIR/calls")" = "$look"$'\n'"$want" ] || fail "$what called $(cat "$FAKE_DIR/calls")"
  cmp -s "$FAKE_DIR/table-seen" "$work/packed/table.json" || fail "$what ran the program before its inputs were there"
  results "$what"
}
ends "a first start" absent 0 "$start"
ends "a second start" made 0 "$take_up"
ends "a start that waits for a word" absent 5 "$start"
ends "a take-up that waits for a word" made 5 "$take_up"
ends "a start that fails" absent 1 "$start"
ends "a take-up that stops" made 3 "$take_up"

fresh
run refused 0 "${required[@]}" "${sums[@]}" "${words[@]}"
[ "$code" = 1 ] && [ "$(cat "$FAKE_DIR/calls")" = "$look" ] || fail "a claim that could not be read ended with $code after $(cat "$FAKE_DIR/calls")"

fresh
run absent nothing "${required[@]}" "${sums[@]}" "${words[@]}"
[ "$code" = 1 ] && grep -qF "no result file" "$work/out" || fail "a program that wrote nothing ended with $code, or nothing says that it left no result file"

fresh
FAKE_UNPRINTED=shapes-result.md run absent 5 "${required[@]}" "${sums[@]}" "${words[@]}"
[ "$code" = 5 ] && grep -qF "$state/shapes-result.md was not printed" "$work/out" && printed state.json ||
  fail "a file that could not be printed changed the code to $code, went unsaid or kept the next file back"

fresh
FAKE_CLAIM=absent FAKE_END=term bash "$here/campaign-start.sh" "${required[@]}" "${sums[@]}" "${words[@]}" >"$work/out" 2>&1 &
for ((i = 0; i < 200; i++)); do
  [ ! -e "$FAKE_DIR/running" ] || break
  sleep 0.05
done
kill -TERM "$!"
code=0
wait "$!" || code=$?
[ "$code" = 3 ] || fail "a terminated start ended with $code, not with the program's 3"
results "a terminated start"

echo "ok: campaign-start.sh checks each sum before its first call, starts a campaign or takes it up, and at each end prints the results and keeps the program's exit code"
