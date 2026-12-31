#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
changed='internal/login/people internal/login/people/rights internal/cipher/sessionlist internal/cipher/sessionpath internal/cipher/closer internal/cipher/ends internal/cipher/natscallout cmd/cipherd'
pattern=$(printf 'github.com/sjawhar/envoy/%s\n' $changed)
importers() {
  local module="$1" flags="$2" inventory
  inventory=$(mktemp)
  go -C "$module" list $flags -test -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... >"$inventory" || return "$?"
  awk -v want="$pattern" 'BEGIN { n = split(want, w, "\n"); for (i = 1; i <= n; i++) is[w[i]] = 1 }
    { p = $1; sub(/\.test$/, "", p); sub(/_test$/, "", p); hit = p in is; for (i = 2; i <= NF; i++) if ($i in is) hit = 1; if (hit) print p }' "$inventory" | sort -u
  rm "$inventory"
}
for tag in none testhooks; do
  flags=''; [ "$tag" = none ] || flags="-tags=$tag"
  for module in packages/envoy packages/envoy/infra; do
    packages=$(importers "$module" "$flags") || exit "$?"
    printf 'F3_FINAL_IMPORTERS_%s_%s\n%s\n' "$module" "$tag" "$packages"
    [ -n "$packages" ] || continue
    go -C "$module" vet $flags $packages
    rc=$?
    printf 'F3_FINAL_VET_%s_%s_EXIT %d\n' "$module" "$tag" "$rc"
    [ "$rc" = 0 ] || exit "$rc"
  done
done
go -C packages/envoy test -tags testhooks -count=1 -json ./internal/login/people/... ./internal/cipher/sessionlist ./internal/cipher/sessionpath ./internal/cipher/closer ./internal/cipher/ends | tee "$TMPDIR/people-f3-packages.json"
rc=${PIPESTATUS[0]}
printf 'F3_FINAL_PACKAGES_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
for package in internal/login/people internal/login/people/rights internal/cipher/sessionlist internal/cipher/sessionpath internal/cipher/closer internal/cipher/ends; do
  bash packages/envoy/scripts/database-skips.sh --report "$TMPDIR/people-f3-packages.json" --package "github.com/sjawhar/envoy/$package" || exit "$?"
done
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestAPersonLabelIsRecognisedWithoutItsIdentity)$' ./internal/cipher/natscallout
rc=$?
printf 'F3_FINAL_LABELS_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
selected='^(TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase|TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames|TestLoginExpiryCannotFinishACutWithASilentServer|TestALookAsksAboutTheOpenRowsAndFinishesThoseThatHoldNoConnection|TestASessionHasOneListOfProjectsAtATime|TestALookResolvesALossOfDispatchsListBesideTheEndedRecords|TestALateAnswerIsNotJudgedByRightsFromBefore|TestALossWaitsWhileTheListCannotBeReadAndTheEndedRecordsAreCut|TestAPreApplyAnswerIsCutAcrossTheFirstLook|TestFrozenLossAdmitsTheSameRequestedList)$'
go -C packages/envoy test -tags testhooks -count=1 -json -run "$selected" ./cmd/cipherd | tee "$TMPDIR/people-f3-cipherd.json"
rc=${PIPESTATUS[0]}
printf 'F3_FINAL_CIPHERD_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash packages/envoy/scripts/database-skips.sh --report "$TMPDIR/people-f3-cipherd.json" --package github.com/sjawhar/envoy/cmd/cipherd -run="$selected" || exit "$?"
bash wipcheck/why.sh nats-closer-late-answer-cuts-nothing
rc=$?
printf 'F3_FINAL_LATE_CONTROL_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bun scripts/semantic-line-breaks.ts packages/envoy/ARCHITECTURE.md
rc=$?
printf 'F3_FINAL_DOCS_EXIT %d\n' "$rc"
exit "$rc"
