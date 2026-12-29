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
go -C packages/envoy test -tags testhooks -count=1 ./internal/login/people/... ./internal/cipher/sessionlist ./internal/cipher/sessionpath ./internal/cipher/closer ./internal/cipher/ends
rc=$?
printf 'F3_FINAL_PACKAGES_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase|TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames|TestLoginExpiryCannotFinishACutWithASilentServer|TestALookAsksAboutTheOpenRowsAndFinishesThoseThatHoldNoConnection|TestASessionHasOneListOfProjectsAtATime|TestALookResolvesALossOfDispatchsListBesideTheEndedRecords|TestALateAnswerIsNotJudgedByRightsFromBefore|TestALossWaitsWhileTheListCannotBeReadAndTheEndedRecordsAreCut)$' ./cmd/cipherd
rc=$?
printf 'F3_FINAL_CIPHERD_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
b() { bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m "$@"; }
before=$(git diff -- '*BUILD.bazel' | sha256sum)
b run --jobs=4 --local_resources=cpu=4 --local_resources=memory=4096 --spawn_strategy=local //:gazelle
rc=$?
printf 'F3_FINAL_GAZELLE_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
echo 'F3_FINAL_GAZELLE_DIFF'
git diff -- '*BUILD.bazel'
[ "$before" = "$(git diff -- '*BUILD.bazel' | sha256sum)" ] && echo 'F3_FINAL_GAZELLE_CHANGED_NOTHING'
echo 'F3_FINAL_TARGETS'
labels=$(printf '//packages/envoy/%s:all\n' $changed | paste -sd+ -)
b query --keep_going --output=label_kind "kind('.*(test|library|binary)', $labels) + tests(rdeps(//packages/envoy/..., kind('go_library', $labels), 2))" | sort -u
b shutdown
