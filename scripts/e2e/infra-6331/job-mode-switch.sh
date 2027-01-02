#!/usr/bin/env bash
# Runs in a build Job at the checkout under test (the working directory is the repository root).
# job-mode-switch.sh <arm>   c-mode-switch (INFRA-6331 Verification v112) in one arm:
#   candidate  the checkout as it is
#   ctlA       the design-approved notice and the resume task without the owning-the-work message
#   ctlB       roles/architect.md without its "Owning the work" mode line
#   ctlC       roles/architect-child.md without its parent-approval switch sentence
# Writes /work/out/mode-switch-<arm>/: commit.txt, the scratch test and its sha256, the applied change
# (applied.diff), go-test.log, go-test.exit and reading.json. The Job's exit is go test's exit.
set -uo pipefail
arm=${1:?candidate, ctlA, ctlB or ctlC}
out=/work/out/mode-switch-$arm
mkdir -p "$out"
commit=$(git rev-parse HEAD)
printf '%s\n' "$commit" >"$out/commit.txt"
src=/work/tmp/drivers/daemon/infra6331_mode_switch_check_test.go
cp "$src" packages/daemon/internal/daemon/ || exit 90
cp "$src" "$out/"
sha256sum "$src" >"$out/scratch-test.sha256"

# change <file> <literal that must be present before and absent after> <sed script>
change() {
  local file=$1 literal=$2 script=$3 before after
  before=$(grep -cF -- "$literal" "$file")
  printf '%s\n' "$script" >"$out/change.sed"
  sed -i -f "$out/change.sed" "$file"
  after=$(grep -cF -- "$literal" "$file")
  printf '%s: %s held %q on %s line(s) before the change and on %s after\n' "$arm" "$file" "$literal" "$before" "$after" | tee -a "$out/change.txt"
  if [ "$before" -lt 1 ] || [ "$after" -ne 0 ]; then
    echo "harness: the $arm change to $file did not apply" >&2
    exit 90
  fi
}

workflow=packages/daemon/internal/workflow
roles=packages/daemon/internal/prompts/roles
case $arm in
  candidate) : ;;
  ctlA)
    change "$workflow/gate.go" 'notice.Reason + " " + ownsTheWork' \
      's/notice\.Reason = strings\.TrimSpace(notice\.Reason + " " + ownsTheWork)/notice.Reason = strings.TrimSpace(notice.Reason)/'
    change "$workflow/awaiting_reconcile.go" 'task += " " + ownsTheWork' \
      '/task += " " + ownsTheWork/d'
    ;;
  ctlB)
    change "$roles/architect.md" '- **Owning the work.**' \
      '/^- \*\*Owning the work\.\*\* /d'
    ;;
  ctlC)
    change "$roles/architect-child.md" "Switch from spec-writing to owning the work when the parent architect's review approves your spec." \
      "s/Switch from spec-writing to owning the work when the parent architect's review approves your spec\. //"
    ;;
  *) echo "unknown arm: $arm" >&2; exit 2 ;;
esac
git diff -- packages >"$out/applied.diff"
git status --short -- packages >"$out/git-status.txt"
echo "== applied change ($arm)"
cat "$out/applied.diff"
echo "== git status"
cat "$out/git-status.txt"

export INFRA6331_MODE_SWITCH_ARM=$arm INFRA6331_MODE_SWITCH_COMMIT=$commit INFRA6331_MODE_SWITCH_READING=$out/reading.json
(cd packages/daemon && go test -count=1 -v -timeout 20m -run '^TestInfra6331ModeSwitchAgainstScratchDispatch$' ./internal/daemon) >"$out/go-test.log" 2>&1
rc=$?
printf '%s\n' "$rc" >"$out/go-test.exit"
echo "== go test exit $rc; the log's lines of the test"
grep -E 'infra6331_mode_switch_check_test.go|READING|^(--- |=== |ok |FAIL|PASS)' "$out/go-test.log" | tail -n 120
exit "$rc"
