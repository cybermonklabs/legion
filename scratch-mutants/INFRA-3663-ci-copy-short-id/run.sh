#!/usr/bin/env bash
# Scratch mutant runner for the CI copy id (INFRA-3663). Lives on a scratch branch only.
# 1. red: the four tests at the test commit, whose production code still writes the old id.
# 2. control: the same tests at this head (the fix).
# 3. each mutant of ciCopyID at this head, restoring the fix after each.
set -u
if [ -z "${MUT_RUN_COPY:-}" ]; then copy=$(mktemp); cp "$0" "$copy"; MUT_RUN_COPY=1 exec bash "$copy" "$@"; fi
red_commit=6c540938596834b60213e3acefaa56a945e841ff
src=scratch-mutants/INFRA-3663-ci-copy-short-id
here=$(mktemp -d)
cp -r "$src/." "$here/"
target=packages/envoy/internal/webhook/ci_copy.go
tests='^(TestTheCICopyIDIs22CharactersOfAnHMACOverItsKeyAndSubject|TestCICopyAndReceiptUseSeparateAgeRetainedStreams|TestEachCIDeliveryIsStoredOnceOnItsGitHubLaneCISubject|TestCICopyReferenceAlsoUsesTheFormerRepositorySubject)$'
head=$(git rev-parse HEAD)
echo "=== HEAD $head"
if ! command -v go >/dev/null && [ -x /toolchain/go/bin/go ]; then export PATH="/toolchain/go/bin:$PATH"; fi
command -v go || { echo "=== no go on PATH"; exit 3; }
go version
run() {
  name=$1
  echo "=== MUTANT $name at $(git rev-parse --short=12 HEAD)"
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
git checkout -q "$red_commit" || { echo "=== cannot check out $red_commit"; exit 4; }
run red-at-test-commit
git checkout -q "$head" || { echo "=== cannot return to $head"; exit 4; }
run control
for m in m1-no-subject m2-plain-sha256 m3-64-hex m4-colon-subject; do
  cp "$here/$m.go.txt" "$target"
  run "$m"
  git checkout -- "$target"
done
if git diff --quiet -- "$target"; then echo "=== restored $target"; else echo "=== NOT restored $target"; exit 1; fi
