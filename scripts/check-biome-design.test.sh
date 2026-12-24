#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-biome-design.sh"
scripts_node_modules="$script_dir/node_modules"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../bazel/sh/test-lib.sh"

[ -x "$scripts_node_modules/@biomejs/biome/bin/biome" ] ||
  { echo "  FAIL: $scripts_node_modules/@biomejs/biome/bin/biome is missing; run bun install first" >&2; exit 1; }

legacy_base='const designBypass = (value: number): number => value;\n\nexport const legacy = designBypass(1);\nexport const kept = 2;\n'

fixture() {
  local dir="$work/$1"
  local root="$dir/root" base="$dir/runfiles/base"
  mkdir -p "$root/scripts" "$root/design" "$root/packages/dispatch/web/src" \
    "$base/files/packages/dispatch/web/src"
  cp "$check_script" "$root/scripts/check-biome-design.sh"
  ln -s "$scripts_node_modules" "$root/scripts/node_modules"
  cat >"$root/biome.design.jsonc" <<'JSON'
{
  "vcs": { "enabled": false },
  "files": { "includes": ["packages/dispatch/web/src/**/*.ts"] },
  "linter": { "rules": { "preset": "none" } },
  "plugins": ["./design/planted.grit"]
}
JSON
  cat >"$root/design/planted.grit" <<'GRIT'
engine biome(1.0)
language js(typescript, jsx)

`designBypass($value)` where {
  register_diagnostic(span=$value, message="design/planted: a design finding this fixture plants.")
}
GRIT
  printf '%b' "$legacy_base" >"$root/packages/dispatch/web/src/legacy.ts"
  printf '%b' "$legacy_base" >"$base/files/packages/dispatch/web/src/legacy.ts"
  printf 'base\n' >"$base/state"
  printf 'packages/dispatch/web/src/\npackages/proof-editor/src/\n' >"$base/paths"
  echo "$dir"
}

run_design() {
  set +e
  out=$(cd "$1/root" && env -u CI_COMPARISON_KIND TEST_SRCDIR="$1/runfiles" DESIGN_LINT_BASE_STATE=base/state \
    scripts/check-biome-design.sh 2>&1)
  status=$?
  set -e
}

echo "case: a change to one line of a file with a legacy finding elsewhere passes (the control)"
fx=$(fixture legacy)
sed -i 's/^export const kept = 2;$/export const kept = 3;/' "$fx/root/packages/dispatch/web/src/legacy.ts"
run_design "$fx"
check "exits 0" "$(is "$status" 0)"
check "Biome still prints the legacy finding" "$(contains "$out" 'packages/dispatch/web/src/legacy.ts:3:[0-9]* plugin')"
check "counts it on a line the change does not touch" \
  "$(contains "$out" '^check-biome-design: design lint: 0 finding(s) on lines this change adds or changes, 1 on lines it does not touch$')"
check "says why it passes" "$(contains "$out" '^check-biome-design: design lint passes: each finding is on a line this change does not touch')"

echo "case: a change that adds a design finding fails"
fx=$(fixture added)
printf 'export const added = designBypass(2);\n' >>"$fx/root/packages/dispatch/web/src/legacy.ts"
run_design "$fx"
check "fails" "$(is "$status" 1)"
check "Biome prints the added finding" "$(contains "$out" 'packages/dispatch/web/src/legacy.ts:5:[0-9]* plugin')"
check "counts it on a line the change adds" \
  "$(contains "$out" '^check-biome-design: design lint: 1 finding(s) on lines this change adds or changes, 1 on lines it does not touch$')"
check "names the added line" \
  "$(contains "$out" '^check-biome-design: design lint fails on packages/dispatch/web/src/legacy.ts:5, a line this change adds or changes$')"
check "does not name the legacy line" "$(is "$(contains "$out" 'design lint fails on packages/dispatch/web/src/legacy.ts:3,')" false)"
check "does not say it passes" "$(is "$(contains "$out" 'design lint passes')" false)"

echo "case: a file the base does not hold counts each of its lines as added"
fx=$(fixture added-file)
printf 'const designBypass = (value: number): number => value;\nexport const fresh = designBypass(3);\n' \
  >"$fx/root/packages/dispatch/web/src/fresh.ts"
run_design "$fx"
check "fails" "$(is "$status" 1)"
check "lints only the new file" "$(contains "$out" 'files=1$')"
check "names its finding" \
  "$(contains "$out" '^check-biome-design: design lint fails on packages/dispatch/web/src/fresh.ts:2, a line this change adds or changes$')"

echo "case: a failing design run with a finding this script cannot match keeps Biome's status (a stand-in Biome)"
fx=$(fixture unmatched)
rm "$fx/root/scripts/node_modules"
mkdir -p "$fx/root/scripts/node_modules/@biomejs/biome/bin"
printf '#!/usr/bin/env bash\nprintf "Checked 1 file in 1ms. No fixes applied.\\nFound 1 error.\\n"\nexit 4\n' \
  >"$fx/root/scripts/node_modules/@biomejs/biome/bin/biome"
chmod +x "$fx/root/scripts/node_modules/@biomejs/biome/bin/biome"
sed -i 's/^export const kept = 2;$/export const kept = 3;/' "$fx/root/packages/dispatch/web/src/legacy.ts"
run_design "$fx"
check "exits with the stand-in's status" "$(is "$status" 4)"
check "does not say it passes" "$(is "$(contains "$out" 'design lint passes')" false)"

summary "check-biome-design.sh"
