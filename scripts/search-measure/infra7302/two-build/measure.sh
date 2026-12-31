#!/usr/bin/env bash
# The measurement checkout is a commit whose parent is the candidate and which adds these files alone; the
# candidate is a second checkout at RT_SECOND_ROOT, which builds and measurements use.
set -uo pipefail
export LC_ALL=C GOFLAGS=-p=2 GOMAXPROCS=2
: "${HEAD_SHA:?the launcher names the search head}"
: "${BASE_SHA:?the launcher names the pull request merge base}"
root=${RT_ROOT:?the runner names the measurement checkout}
head=${RT_SECOND_ROOT:?the runner names the head checkout (--second-ref)}
harness=$root/scripts/search-measure/infra7302
out=/work/out/infra7302-two-build
repack_source=https://raw.githubusercontent.com/reorg/pg_repack/ver_1.5.2/lib/pg_repack.sql.in
repack_sha256=f081047857f197d083eb205efd26e900ea70f061c4772a7eaf5a627cee03dd29
mkdir -p "$out"/{cb-hidden-rows,cb-keyword-upkeep} /work/tmp || exit 2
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
  local parent
  parent=$(git -C "$root" cat-file commit HEAD | sed -n 's/^parent //p') &&
    printf 'measurement commit %s, parent %s\n' "$(git -C "$root" rev-parse HEAD)" "$parent" &&
    [[ $parent == "$HEAD_SHA" ]] &&
    { git -C "$root" cat-file -e "$parent^{commit}" 2>/dev/null || git -C "$root" fetch -q --no-tags --depth=1 origin "$parent"; } &&
    { git -C "$root" diff --name-only "$parent" HEAD | grep -v '^scripts/search-measure/' && return 1 || :; } &&
    printf 'head %s\n' "$(git -C "$head" rev-parse HEAD)" &&
    [[ $(git -C "$head" rev-parse HEAD) == "$HEAD_SHA" ]] &&
    printf 'base %s\n' "$BASE_SHA" &&
    go version &&
    test -n "${DISPATCH_TEST_DATABASE_URL:-}" &&
    psql "$DISPATCH_TEST_DATABASE_URL" -Atc "select version(); show shared_preload_libraries; show max_connections; select name || ' ' || default_version from pg_available_extensions where name in ('vector', 'pg_textsearch', 'btree_gin') order by 1"
}

base_check() {
  local depth=(--unshallow)
  [[ $(git -C "$head" rev-parse --is-shallow-repository) == true ]] || depth=()
  git -C "$head" fetch -q --no-tags --filter=tree:0 "${depth[@]}" origin "+${MAIN_REF:-refs/heads/main}:refs/remotes/origin/main" &&
    printf 'main %s\n' "$(git -C "$head" rev-parse refs/remotes/origin/main)" &&
    found=$(git -C "$head" merge-base "$HEAD_SHA" refs/remotes/origin/main) &&
    printf 'merge base of the head and main: %s\n' "$found" &&
    [[ $found == "$BASE_SHA" ]]
}

place() {
  local dispatch=$head/packages/envoy/cmd/dispatch api=$head/packages/envoy/internal/dispatch/api
  cp "$harness/two-build/infra7302_twobuild_measure_test.go" \
    "$harness/cb-hidden-rows/infra7302_release_before_measure_test.go" \
    "$harness/cb-keyword-upkeep/infra7302_keyword_triggers_measure_test.go" "$dispatch/" &&
    cp "$harness/cb-keyword-upkeep/infra7302_keyword_readers_measure_test.go" "$api/" &&
    (cd "$head" && sha256sum packages/envoy/cmd/dispatch/infra7302_*_test.go packages/envoy/internal/dispatch/api/infra7302_*_test.go) &&
    git -C "$head" status --short
}

repack_reading() {
  curl -fsSL --retry 3 -o /work/tmp/pg_repack.sql.in "$repack_source" &&
    printf '%s  /work/tmp/pg_repack.sql.in\n' "$repack_sha256" | sha256sum -c - &&
    printf 'source %s\n' "$repack_source" &&
    sed -n '/^CREATE FUNCTION repack.conflicted_triggers/,/^LANGUAGE/p' /work/tmp/pg_repack.sql.in &&
    printf 'what the store README says of that version:\n' &&
    grep -nE 'pg_repack.*1\.5\.2|1\.5\.2.*pg_repack' "$head/packages/envoy/internal/dispatch/store/README.md"
}

cd "$root" || exit 2
step identity identity || exit "$first"
step base-check base_check
step place place || exit "$first"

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
  step keyword-triggers twobuild TestMeasureTheKeywordTriggersAgainstTheBase
fi
step keyword-readers bash -c 'cd "$1/packages/envoy" && MEASURE_OUT="$2" go test -tags testhooks -count=1 -v -timeout=40m -run "^TestMeasureTheKeywordReadersOfThePresent\$" ./internal/dispatch/api/' \
  bash "$head" "$out/cb-keyword-upkeep"
step code-facts bash -c 'cd "$1/cb-keyword-upkeep/code-facts" && GOWORK=off GOFLAGS= go run ./main.go -root "$2" >"$3"' \
  bash "$harness" "$head" "$out/cb-keyword-upkeep/code-facts.jsonl"
# The control of the readers' part: at the base, the declarations the check names read the keyword triggers' columns.
[[ ! -d $src ]] || step code-facts-base bash -c 'cd "$1/cb-keyword-upkeep/code-facts" && GOWORK=off GOFLAGS= go run ./main.go -root "$2" >"$3"' \
  bash "$harness" "$src" "$out/cb-keyword-upkeep/code-facts-base.jsonl"
step pg-repack-source repack_reading

lines RELEASE_BEFORE_MEASUREMENT "$out/cb-hidden-rows/release-before.jsonl" "$out/release-before.log"
lines KEYWORD_TRIGGERS_MEASUREMENT "$out/cb-keyword-upkeep/keyword-triggers.jsonl" "$out/keyword-triggers.log"
for log in release-before release-before-k-raw keyword-triggers keyword-readers; do
  if [[ ! -f "$out/$log.log" ]]; then
    printf '%s: did not run\n' "$log"
    ((first == 0)) && first=1
  elif grep -q -- '--- SKIP' "$out/$log.log"; then
    printf '%s: a skip measures nothing\n' "$log"
    ((first == 0)) && first=1
  fi
done
printf 'lines: release before %s, keyword triggers %s, keyword readers %s, code facts %s\n' \
  "$(wc -l <"$out/cb-hidden-rows/release-before.jsonl")" \
  "$(wc -l <"$out/cb-keyword-upkeep/keyword-triggers.jsonl")" "$(wc -l <"$out/cb-keyword-upkeep/keyword-readers.jsonl" 2>/dev/null || echo 0)" \
  "$(wc -l <"$out/cb-keyword-upkeep/code-facts.jsonl" 2>/dev/null || echo 0)"
exit "$first"
