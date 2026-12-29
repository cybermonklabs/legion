#!/usr/bin/env bash
# Scratch mutant runner for the CI copy id (INFRA-3663). Lives on a scratch branch only.
# It runs the named webhook tests on the fix (the control), then on each mutant of ciCopyID,
# and restores the fix after each.
set -u
here=scratch-mutants/INFRA-3663-ci-copy-short-id
target=packages/envoy/internal/webhook/ci_copy.go
tests='^(TestTheCICopyIDIs22CharactersOfAnHMACOverItsKeyAndSubject|TestCICopyAndReceiptUseSeparateAgeRetainedStreams|TestEachCIDeliveryIsStoredOnceOnItsGitHubLaneCISubject|TestCICopyReferenceAlsoUsesTheFormerRepositorySubject)$'
echo "=== HEAD $(git rev-parse HEAD)"
if ! command -v go >/dev/null && [ -x /toolchain/go/bin/go ]; then export PATH="/toolchain/go/bin:$PATH"; fi
command -v go || { echo "=== no go on PATH"; exit 3; }
go version
env | grep -i -E '^[A-Z_]*NATS[A-Z_]*=' | sed 's/=.*/=<set>/'
run() {
  name=$1
  echo "=== MUTANT $name"
  git diff -- "$target"
  log="$(mktemp)"
  (cd packages/envoy && go test -count=1 -v -run "$tests" ./internal/webhook/) >"$log" 2>&1
  status=$?
  grep -E -e '^\s*--- (PASS|FAIL)' -e '^(ok|FAIL)\s' -e 'panic' -e '\.go:[0-9]+:[0-9]+: ' "$log"
  if [ "$status" -ne 0 ]; then
    echo "--- failure lines of $name"
    grep -E -e '_test\.go:[0-9]+: ' "$log" | grep -v -E 'COPY_|RECEIPT_|bytes=|payload=|stored envelope' | cut -c1-400
  fi
  echo "=== RESULT $name exit=$status"
  rm -f "$log"
}
run control
for m in m1-no-subject m2-plain-sha256 m3-64-hex m4-colon-subject; do
  cp "$here/$m.go.txt" "$target"
  run "$m"
  git checkout -- "$target"
done
if git diff --quiet -- "$target"; then echo "=== restored $target"; else echo "=== NOT restored $target"; exit 1; fi
