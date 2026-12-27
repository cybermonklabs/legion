#!/usr/bin/env bash
set -uo pipefail
mode=${MEASURE_MODE-complete}
case "$mode" in
  complete|counts-only) ;;
  *) printf 'malformed measurement mode: %s (expected complete or counts-only)\n' "$mode" >&2; exit 64 ;;
esac
export LC_ALL=C GOFLAGS=-p=2 GOMAXPROCS=2
: "${HEAD_SHA:?the launcher names the search head}"
: "${BASE_SHA:?the launcher names the pull request merge base}"
[[ $HEAD_SHA == c868f4e02a7504849347211669b8cc5434f95c91 && $BASE_SHA == fa18db0911a5b7fe10cacd4da171d102683ea60b ]] || { printf 'head/base differ from the reviewed source binding\n' >&2; exit 2; }
root=${RT_ROOT:?the runner names the measurement checkout}
head=${RT_SECOND_ROOT:?the runner names the head checkout (--second-ref)}
harness=$root/scripts/search-measure/infra7302
out=/work/out/infra7302-two-build
[[ $mode != counts-only ]] || out+=-counts-only
measure_tree=eb7fdeac8157439aba0825586d178b18c4ef5c58
repack_source=https://raw.githubusercontent.com/reorg/pg_repack/ver_1.5.2/lib/pg_repack.sql.in
repack_sha256=f081047857f197d083eb205efd26e900ea70f061c4772a7eaf5a627cee03dd29
directories=(cb-hidden-rows cb-counts-storage)
[[ $mode != complete ]] || directories+=(cb-index-swap cb-keyword-upkeep)
for directory in "${directories[@]}"; do
  mkdir -p "$out/$directory" || exit 2
done
mkdir -p /work/tmp || exit 2
printf '%s\n' "$mode" >"$out/measurement-mode"
first=0
step() {
  local name=$1
  shift
  printf '%s\tstart\t%s\n' "$name" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  "$@" >"$out/$name.log" 2>&1
  local rc=$?
  printf '%s\texit %d\t%s\n' "$name" "$rc" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  printf '%s\n' "$rc" >"$out/$name.exit"
  printf '%s: exit %d\n' "$name" "$rc"
  tail -n 40 "$out/$name.log"
  if ((rc != 0 && first == 0)); then first=$rc; fi
  return "$rc"
}
lines() {
  grep -ho "$1 {.*" "${@:3}" 2>/dev/null | sed "s/^$1 //" >"$2"
}

identity() {
  printf 'measurement mode %s\n' "$mode"
  git -C "$root" fetch -q --no-tags --depth=1 origin "$measure_tree" &&
    printf 'measurement commit %s, parent %s\n' "$(git -C "$root" rev-parse HEAD)" "$(git -C "$root" rev-parse HEAD^ 2>/dev/null || echo unread)" &&
    printf 'files the measurement commit adds to %s:\n' "$measure_tree" &&
    git -C "$root" diff --name-only "$measure_tree" HEAD &&
    { git -C "$root" diff --name-only "$measure_tree" HEAD | grep -v '^scripts/search-measure/' && return 1 || :; } &&
    printf 'head %s\n' "$(git -C "$head" rev-parse HEAD)" &&
    [[ $(git -C "$head" rev-parse HEAD) == "$HEAD_SHA" ]] &&
    [[ $(git -C "$head" rev-parse HEAD^{tree}) == 957bce817b417962e3c5df6bae7a6f6d2e226d19 ]] &&
    git -C "$head" diff --exit-code "$HEAD_SHA" -- &&
    printf 'base %s\n' "$BASE_SHA" &&
    go version &&
    test -n "${DISPATCH_TEST_DATABASE_URL:-}" &&
    psql "$DISPATCH_TEST_DATABASE_URL" -Atc "select version(); show shared_preload_libraries; show max_connections; select name || ' ' || default_version from pg_available_extensions where name in ('vector', 'pg_textsearch', 'btree_gin') order by 1"
}

base_check() {
  git -C "$head" fetch -q --no-tags --filter=tree:0 --unshallow origin "+refs/heads/main:refs/remotes/origin/main" &&
    printf 'main %s\n' "$(git -C "$head" rev-parse refs/remotes/origin/main)" &&
    found=$(git -C "$head" merge-base "$HEAD_SHA" refs/remotes/origin/main) &&
    printf 'merge base of the head and main: %s\n' "$found" &&
    [[ $found == "$BASE_SHA" ]] &&
    [[ $(git -C "$head" rev-parse "$BASE_SHA^{tree}") == 0b3ed02045f9f6056b117b244aaa3ddbbd820d91 ]]
}

place() {
  local modes relative destination digest count=0
  local -a selected=()
  while IFS=$'\t' read -r modes relative destination digest; do
    [[ ,$modes, == *",$mode,"* ]] || continue
    printf '%s  %s\n' "$digest" "$harness/$relative" | sha256sum -c - || return 2
    [[ ! -e "$head/$destination" && ! -L "$head/$destination" ]] ||
      { printf 'measurement placement would replace candidate source: %s\n' "$destination" >&2; return 2; }
    cp "$harness/$relative" "$head/$destination" || return 2
    selected+=("$destination")
    ((count+=1))
  done <"$harness/two-build/placements.tsv"
  [[ $mode == complete && $count == 6 || $mode == counts-only && $count == 3 ]] ||
    { printf 'placement count differs from measurement mode %s\n' "$mode" >&2; return 2; }
  (cd "$head" && sha256sum "${selected[@]}") &&
    git -C "$head" status --short
}

repack_reading() {
  curl -fsSL --retry 3 -o /work/tmp/pg_repack.sql.in "$repack_source" &&
    printf '%s  /work/tmp/pg_repack.sql.in\n' "$repack_sha256" | sha256sum -c - &&
    printf 'source %s\n' "$repack_source" &&
    sed -n '/^CREATE FUNCTION repack.conflicted_triggers/,/^LANGUAGE/p' /work/tmp/pg_repack.sql.in &&
    printf 'the version the store README records:\n' &&
    grep -n 'pg_repack` (version' "$head/packages/envoy/internal/dispatch/store/README.md"
}

cd "$root" || exit 2
step identity identity || exit "$first"
step base-check base_check
step controls-copy git -C "$head" worktree add --detach /work/tmp/controls "$HEAD_SHA" &&
  step controls python3 -B "$harness/controls/controls.py" /work/tmp/controls "$harness/controls" "$out/cb-counts-storage/controls"
step place place || exit "$first"
step counts-operator bash -c 'cd "$1/packages/envoy" && go test -p=2 -count=1 -parallel=1 -timeout=10m -v -run "^TestMeasureSearchWordCountsOperatorLines\$" ./internal/dispatch/api/' bash "$head"
counts_operator_raw=$?
lines COUNTS_OPERATOR_MEASUREMENT "$out/cb-counts-storage/counts-operator.jsonl" "$out/counts-operator.log"
step counts-operator-verdict python3 "$harness/two-build/operator-verdict.py" --raw-exit "$counts_operator_raw" \
  --verdict "$out/cb-counts-storage/counts-operator-verdict.json" "$out/cb-counts-storage/counts-operator.jsonl"

src=/work/tmp/base-src
step base-fetch git -C "$head" fetch -q --no-tags --depth=1 origin "$BASE_SHA" &&
  step base-archive bash -c 'git -C "$1" archive --format=tar "$2" >/work/tmp/base.tar && mkdir -p "$3" && tar -xf /work/tmp/base.tar -C "$3"' bash "$head" "$BASE_SHA" "$src" &&
  step base-install bash -c 'cd "$1" && /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts && find . -name node_modules -type d -prune -print | tar -cf /work/tmp/base-node-modules.tar -T -' bash "$src" &&
  step base-build "$head/packages/envoy/scripts/build-dispatch-build.sh" --commit "$BASE_SHA" --archive /work/tmp/base.tar \
    --node-modules /work/tmp/base-node-modules.tar --out /work/tmp/dispatch-base --receipt "$out/base-build.receipt"
base_built=$?

twobuild() (
  cd "$head/packages/envoy" &&
    DISPATCH_PREVIOUS_BUILD=/work/tmp/dispatch-base MEASURE_BASE_COMMIT=$BASE_SHA \
      go test -tags twobuild -count=1 -v -timeout=30m -run "^$1\$" ./cmd/dispatch
)
if ((base_built == 0)); then
  if [[ $mode == complete ]]; then
    step index-swap twobuild TestMeasureTheWordIndexAcrossARollback
  fi
  step release-before twobuild TestMeasureTheReleaseBeforeOnTheHeadSchema
  release_before_raw=$?
  lines RELEASE_BEFORE_MEASUREMENT "$out/cb-hidden-rows/release-before.jsonl" "$out/release-before.log"
  step release-before-verdict python3 "$harness/two-build/release-before-verdict.py" \
    --mode positive --head "$HEAD_SHA" --base "$BASE_SHA" --raw-exit "$release_before_raw" \
    --verdict "$out/cb-hidden-rows/release-before-verdict.json" "$out/cb-hidden-rows/release-before.jsonl"
  step release-before-k bash "$harness/two-build/release-before-k.sh" "$head" "$HEAD_SHA" "$BASE_SHA" /work/tmp/dispatch-base "$out"
  if [[ -f "$out/cb-hidden-rows/release-before-k-mutation.commit" ]]; then
    printf 'local k mutation commit: '
    cat "$out/cb-hidden-rows/release-before-k-mutation.commit" "$out/cb-hidden-rows/release-before-k-mutation.diff"
  fi
  if [[ $mode == complete ]]; then
    step keyword-triggers twobuild TestMeasureTheKeywordTriggersAgainstTheBase
  fi
fi
if [[ $mode == complete ]]; then
  step keyword-readers bash -c 'cd "$1/packages/envoy" && MEASURE_OUT="$2" go test -count=1 -v -timeout=40m -run "^TestMeasureTheKeywordReadersOfThePresent\$" ./internal/dispatch/api/' \
    bash "$head" "$out/cb-keyword-upkeep"
  step code-facts bash -c 'cd "$1/cb-keyword-upkeep/code-facts" && GOWORK=off GOFLAGS= go run ./main.go -root "$2" >"$3"' \
    bash "$harness" "$head" "$out/cb-keyword-upkeep/code-facts.jsonl"
  step pg-repack-source repack_reading
  lines INDEX_SWAP_MEASUREMENT "$out/cb-index-swap/index-swap.jsonl" "$out/index-swap.log"
  lines KEYWORD_TRIGGERS_MEASUREMENT "$out/cb-keyword-upkeep/keyword-triggers.jsonl" "$out/keyword-triggers.log"
fi
lines RELEASE_BEFORE_MEASUREMENT "$out/cb-hidden-rows/release-before.jsonl" "$out/release-before.log"
logs=(counts-operator release-before release-before-k-raw)
outputs=(cb-counts-storage/controls/verdicts.json cb-counts-storage/counts-operator.jsonl cb-hidden-rows/release-before.jsonl cb-hidden-rows/release-before-k.jsonl)
if [[ $mode == complete ]]; then
  logs+=(index-swap keyword-triggers keyword-readers)
  outputs+=(cb-index-swap/index-swap.jsonl cb-keyword-upkeep/keyword-triggers.jsonl cb-keyword-upkeep/keyword-readers.jsonl cb-keyword-upkeep/code-facts.jsonl)
fi
for log in "${logs[@]}"; do
  if [[ ! -f "$out/$log.log" ]]; then
    printf '%s: did not run\n' "$log"
    ((first == 0)) && first=1
  elif grep -q -- '--- SKIP' "$out/$log.log"; then
    printf '%s: a skip measures nothing\n' "$log"
    ((first == 0)) && first=1
  fi
done
for output in "${outputs[@]}"; do
  if [[ ! -s "$out/$output" ]]; then
    printf '%s: no measurement output\n' "$output"
    ((first == 0)) && first=1
  else
    printf 'lines: %s %s\n' "$output" "$(wc -l <"$out/$output")"
  fi
done
exit "$first"
