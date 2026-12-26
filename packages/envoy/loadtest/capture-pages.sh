#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s --main <40-hex commit> --candidate <40-hex commit> --fixture <map-page-seed.json> --seed <n> --out <dir>\n' "$0" >&2
  exit 2
}

die() {
  printf 'capture-pages: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'capture-pages: %s\n' "$*" >&2
}

main_sha= candidate_sha= fixture= seed= out=
while (($# > 0)); do
  (($# >= 2)) || usage
  case $1 in
    --main) [[ -z $main_sha ]] || usage; main_sha=$2 ;;
    --candidate) [[ -z $candidate_sha ]] || usage; candidate_sha=$2 ;;
    --fixture) [[ -z $fixture ]] || usage; fixture=$2 ;;
    --seed) [[ -z $seed ]] || usage; seed=$2 ;;
    --out) [[ -z $out ]] || usage; out=$2 ;;
    *) usage ;;
  esac
  shift 2
done
[[ $main_sha =~ ^[0-9a-f]{40}$ && $candidate_sha =~ ^[0-9a-f]{40}$ ]] || usage
[[ $seed =~ ^[0-9]+$ && -n $fixture && -n $out ]] || usage
[[ -f $fixture ]] || die "--fixture $fixture is no file"

for command in git jq sha256sum bun go node find sort xargs; do
  command -v "$command" >/dev/null || die "the command $command is necessary; install it and run this script again"
done

repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly repo
git -C "$repo" rev-parse --git-dir >/dev/null 2>&1 || die "$repo is no git checkout; run this script from one"
readonly dispatch=$repo/packages/dispatch
readonly envoy=$repo/packages/envoy
[[ -f $repo/packages/contracts/dist/index.js ]] ||
  die "the contracts are not built in $repo; run bun install, then cd packages/dispatch && bun run build:contracts"
readonly floor=legion-envoy-v30.11.0
readonly pg_bin=${DISPATCH_E2E_PG_BIN:-/usr/lib/postgresql/18/bin}
readonly row=' captures the retained question page with production cookie membership$'

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
readonly out
readonly work=$out/work
[[ ! -e $work ]] || die "$work is left from an earlier run; remove it (git worktree remove --force for each worktree in it, then rm -rf) and run this script again"

commands=()
run() {
  local dir=$1 line
  shift
  printf -v line '%q ' "$@"
  commands+=("cd $(printf '%q' "$dir") && ${line% }")
  (cd -- "$dir" && "$@")
}

worktrees=()
cleanup() {
  local tree
  for tree in ${worktrees[@]+"${worktrees[@]}"}; do
    git -C "$repo" worktree remove --force "$tree" >/dev/null 2>&1 || rm -rf -- "$tree"
  done
  git -C "$repo" worktree prune >/dev/null 2>&1 || true
  rmdir -- "$work" 2>/dev/null || true
}
trap cleanup EXIT

bun_version=$(bun --version)
go_version=$(go version)
playwright_version=$(cd -- "$dispatch" && bunx playwright --version)
chromium_version=$(cd -- "$dispatch" && node -e '
const { chromium } = require("@playwright/test");
chromium.launch().then(async (browser) => {
  console.log(browser.version());
  await browser.close();
});')
harness_commit=$(git -C "$repo" rev-parse HEAD)

for sha in "$main_sha" "$candidate_sha"; do
  git -C "$repo" cat-file -e "$sha^{commit}" 2>/dev/null || run "$repo" git fetch --no-tags origin "$sha"
  git -C "$repo" cat-file -e "$sha^{commit}" 2>/dev/null || die "$sha is no commit of $repo, and origin gave none"
done
git -C "$repo" rev-parse --verify --quiet "$floor^{commit}" >/dev/null ||
  run "$repo" git fetch --no-tags origin "+refs/tags/$floor:refs/tags/$floor"

fixture_copy=$out/map-page-seed.json
if [[ $(cd -- "$(dirname -- "$fixture")" && pwd -P)/$(basename -- "$fixture") != "$fixture_copy" ]]; then
  cp -- "$fixture" "$fixture_copy"
fi
readonly fixture_copy

mkdir -- "$work"
arms=(main candidate)
declare -A commit_of=([main]=$main_sha [candidate]=$candidate_sha)
for arm in "${arms[@]}"; do
  sha=${commit_of[$arm]}
  tree=$work/$arm
  arm_out=$out/$arm
  note "$arm: building $sha"
  worktrees+=("$tree")
  run "$repo" git worktree add --detach "$tree" "$sha"
  run "$tree" packages/envoy/scripts/build-dispatch-build.sh --commit HEAD --out "$arm_out"
  [[ $(<"$arm_out/COMMIT") == "$sha" ]] || die "$arm_out/COMMIT names $(<"$arm_out/COMMIT"), not $sha"
  note "$arm: capturing the page on $sha"
  rm -f -- "$arm_out/trace.json"
  run "$dispatch" env -u DISPATCH_E2E_BINARY_B -u DISPATCH_E2E_WEB_DIST_B \
    DISPATCH_E2E_SIGNIN=oidc DISPATCH_E2E_PROCESSES=2 \
    DISPATCH_E2E_PAGE_CAPTURE=1 DISPATCH_E2E_QUESTION_MAP_SHAPE=ci \
    DISPATCH_E2E_PG_BIN="$pg_bin" \
    DISPATCH_E2E_SERVER_BIN="$arm_out/envoy-dispatch" \
    DISPATCH_E2E_SERVER_WEB_DIST="$arm_out/web" \
    DISPATCH_E2E_PAGE_GRAPH="$fixture_copy" \
    DISPATCH_E2E_CAPTURE_ARM="$arm" DISPATCH_E2E_CAPTURE_COMMIT="$sha" \
    DISPATCH_E2E_CAPTURE_OUT="$arm_out" \
    bunx playwright test --config e2e/playwright.config.ts --project=chromium \
    e2e/question-map-capture.e2e.ts \
    --grep "$row" \
    --workers=1 --retries=0 --trace=off --output="$arm_out/capture"
  [[ -f $arm_out/trace.json ]] || die "the capture of $arm passed and wrote no $arm_out/trace.json"
done

note "building loadgen and the scenario"
run "$envoy" go build -p=2 -o "$out/loadgen" ./loadtest
run "$out" "$out/loadgen" page-scenario-build --graph "$fixture_copy" \
  --main "$out/main/trace.json" --candidate "$out/candidate/trace.json" \
  --seed "$seed" --out "$out/scenario.json"

arm_record() {
  local arm_out=$out/$1 web
  web=$(cd -- "$arm_out/web" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum)
  jq -n --arg commit "${commit_of[$1]}" \
    --arg server "$(sha256sum "$arm_out/envoy-dispatch" | cut -d' ' -f1)" \
    --arg web "${web%% *}" \
    --arg file "$(<"$arm_out/COMMIT")" \
    '{commit: $commit, envoy_dispatch_sha256: $server, web_files_sha256: $web, commit_file: $file}'
}

jq -n \
  --arg harness "$harness_commit" \
  --argjson main "$(arm_record main)" \
  --argjson candidate "$(arm_record candidate)" \
  --arg bun "$bun_version" \
  --arg playwright "$playwright_version" \
  --arg chromium "$chromium_version" \
  --arg go "$go_version" \
  --args \
  '{harness_commit: $harness, arms: {main: $main, candidate: $candidate},
    tools: {bun: $bun, playwright: $playwright, chromium: $chromium, go: $go},
    commands: $ARGS.positional}' \
  "${commands[@]}" >"$out/manifest.json"

(cd -- "$out" && sha256sum main/trace.json candidate/trace.json scenario.json map-page-seed.json manifest.json >SHA256SUMS)
note "wrote $out/scenario.json, $out/manifest.json and $out/SHA256SUMS"
