#!/usr/bin/env bash
# TESTER (INFRA-3663 independent check; scratch branch, never for delivery). Runs ctx-memory
# v0.4.32-15's own GitHub lane reader on each case in tester-infra3663/cases: the delivery GitHub
# sent and the envelopes the Envoy listener stored for it. One line TESTER-RESULT per case.
set -uo pipefail
root=$(pwd)
dir=$root/tester-infra3663
work=${RUNNER_TEMP:-/tmp}/ctxcheck
mkdir -p "$work"
echo "TESTER-INFO root=$root work=$work df: $(df -h "$work" | tail -n 1)"
# With the argument "dump": first store this commit's own listener envelopes (the Go test
# TestTesterEnvelopesOfTheFourKinds against an embedded NATS JetStream) and add each TESTER-CASE
# line as cases/<prefix>-NN.json, with <prefix> the second argument.
if [ "${1:-}" = dump ]; then
  prefix=${2:-dump}
  echo "TESTER-INFO go: $(command -v go) $(go version 2>&1)"
  (cd "$root/packages/envoy" && go test ./internal/webhook/ -tags testhooks -count 1 -v -run '^TestTesterEnvelopesOfTheFourKinds$') >"$work/dump.log" 2>&1
  echo "TESTER-INFO dump exit $?: $(grep -c '^TESTER-CASE ' "$work/dump.log") cases; $(grep -E '^(--- |ok |FAIL|TESTER-CASES)' "$work/dump.log" | tr '\n' ' ')"
  grep -E '^TESTER-ROW |zz_tester_infra3663_test.go:[0-9]+:' "$work/dump.log"
  while read -r _ n json; do
    printf '%s' "$json" >"$dir/cases/$prefix-$n.json"
  done < <(grep '^TESTER-CASE ' "$work/dump.log")
fi
export CARGO_HOME=$work/cargo RUSTUP_HOME=$work/rustup CARGO_TARGET_DIR=$work/target
if [ ! -x "$CARGO_HOME/bin/cargo" ]; then
  curl -sSf --retry 3 https://sh.rustup.rs -o "$work/rustup-init.sh" || exit 70
  sh "$work/rustup-init.sh" -y --profile minimal --default-toolchain none --no-modify-path || exit 70
fi
export PATH=$CARGO_HOME/bin:$PATH
rm -rf "$work/ctx"
git clone -q --depth 1 --branch v0.4.32-15 https://github.com/sjawhar/ctx-memory.git "$work/ctx" || exit 70
cd "$work/ctx" || exit 70
head=$(git rev-parse HEAD)
echo "TESTER-INFO ctx-memory v0.4.32-15 at $head"
[ "$head" = ccc0cde20301f6092046d295b9772f6558e40c79 ] || { echo "TESTER-INFO unexpected ctx commit"; exit 70; }
cp "$dir/tester_envelopes.rs" src/source/github/tests/tester_envelopes.rs
sed -i 's/^mod stopped;$/mod stopped;\nmod tester_envelopes;/' src/source/github/tests.rs
grep -c '^mod tester_envelopes;$' src/source/github/tests.rs
start=$(date -u +%s)
if ! cargo test --lib --no-run -j "$(nproc)" >"$work/build.log" 2>&1; then
  tail -n 120 "$work/build.log"
  echo "TESTER-INFO build failed"
  exit 1
fi
echo "TESTER-INFO build took $(($(date -u +%s) - start)) s"
# Control: the harness alone with no case passes and runs one test.
cargo test --lib -q source::github::tests::tester_envelopes::tester_envelopes -- --exact 2>&1 | tail -n 3
failed=0 total=0
for case in "$dir"/cases/*.json; do
  total=$((total + 1))
  name=$(basename "$case" .json)
  TESTER_CASE=$case cargo test --lib -q source::github::tests::tester_envelopes::tester_envelopes -- --exact --nocapture >"$work/$name.out" 2>&1
  code=$?
  grep -h '^TESTER-CTX ' "$work/$name.out" | head -n 1
  if [ $code -eq 0 ] && grep -q '1 passed' "$work/$name.out"; then
    echo "TESTER-RESULT $name pass"
  else
    failed=$((failed + 1))
    echo "TESTER-RESULT $name fail (exit $code)"
    grep -v '^TESTER-CTX ' "$work/$name.out" | tail -n 40
  fi
done
echo "TESTER-SUMMARY cases=$total failed=$failed"
[ "$total" -gt 0 ] || { echo "TESTER-SUMMARY no case read: UNKNOWN"; exit 1; }
exit 0
