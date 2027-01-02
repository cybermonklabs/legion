#!/usr/bin/env bash
# Runs in a build Job at the checkout under test (the working directory is the repository root).
# job-prompts.sh head           c-one-file and c-stalled-work (with both stalled-work controls) at HEAD
# job-prompts.sh head-one-file  c-one-file alone at HEAD
# job-prompts.sh 398b70c6       the c-one-file negative control at main 398b70c6
set -uo pipefail
which=${1:?head or 398b70c6}
out=/work/out/prompts-$which
mkdir -p "$out"
git rev-parse HEAD >"$out/commit.txt"
case $which in
  head) tests=(TestInfra6331OneFile TestInfra6331StalledWorkControls TestInfra6331StalledWork); src=/work/tmp/drivers/prompts ;;
  head-one-file) tests=(TestInfra6331OneFile); src=/work/tmp/drivers/prompts ;;
  398b70c6) tests=(TestInfra6331OneFileAt398b70c6); src=/work/tmp/drivers/prompts-398b70c6 ;;
  *) echo "unknown: $which" >&2; exit 2 ;;
esac
cp "$src"/*_test.go packages/daemon/internal/prompts/
ls packages/daemon/internal/prompts/roles -R >"$out/roles-listing.txt"
sha256sum "$src"/*_test.go >"$out/scratch-tests.sha256"
cp "$src"/*_test.go "$out/"
rc=0
for name in "${tests[@]}"; do
  (cd packages/daemon && go test -count=1 -v -run "^${name}\$" ./internal/prompts) >"$out/$name.log" 2>&1
  status=$?
  printf '%s exit=%s\n' "$name" "$status" | tee -a "$out/exits.txt"
  tail -n 25 "$out/$name.log"
done
exit "$rc"
