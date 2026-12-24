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

command -v git > /dev/null || { echo "  FAIL: git is required" >&2; exit 1; }
[ -x "$scripts_node_modules/@biomejs/biome/bin/biome" ] || { echo "  FAIL: $scripts_node_modules/@biomejs/biome/bin/biome is missing; run bun install first" >&2; exit 1; }

legacy='const designBypass = (value: number): number => value;

export const legacy = designBypass(1);
export const kept = 2;
'

fixture() {
  local root="$work/$1"
  mkdir -p "$root/scripts" "$root/packages/dispatch/web/src" "$root.srcdir/design_lint_base/files"
  cp "$check_script" "$root/scripts/check-biome-design.sh"
  ln -s "$scripts_node_modules" "$root/scripts/node_modules"
  cat > "$root/biome.design.jsonc" <<'JSON'
{
  "files": { "includes": ["packages/dispatch/web/src/**/*.ts"] },
  "linter": { "rules": { "preset": "none" } },
  "plugins": ["./planted.grit"]
}
JSON
  cat > "$root/planted.grit" <<'GRIT'
engine biome(1.0)
language js(typescript, jsx)

`designBypass($value)` where {
  register_diagnostic(span=$value, message="design/planted: a design finding this fixture plants.")
}
GRIT
  printf 'base\n' > "$root.srcdir/design_lint_base/state"
  printf 'packages/dispatch/web/src/\npackages/proof-editor/src/\n' > "$root.srcdir/design_lint_base/paths"
  echo "$root"
}

base_file() {
  mkdir -p "$(dirname "$1.srcdir/design_lint_base/files/$2")"
  printf '%s' "$3" > "$1.srcdir/design_lint_base/files/$2"
}

run_design() {
  set +e
  out=$(cd "$1" && TEST_SRCDIR="$1.srcdir" DESIGN_LINT_BASE_STATE=design_lint_base/state \
    bash scripts/check-biome-design.sh 2>&1)
  status=$?
  set -e
}

check_run() {
  check "$@"
  if [ "$2" != true ]; then
    printf '    | %s\n' "${out//$'\n'/$'\n    | '}"
  fi
}

echo "case: a change to one line of a file with a legacy finding elsewhere passes (the control)"
root=$(fixture legacy)
base_file "$root" packages/dispatch/web/src/legacy.ts "$legacy"
printf '%s' "${legacy/kept = 2/kept = 3}" > "$root/packages/dispatch/web/src/legacy.ts"
run_design "$root"
check_run "exits 0" "$(is "$status" 0)"
check_run "Biome still prints the legacy finding" "$(contains "$out" 'packages/dispatch/web/src/legacy.ts:3:[0-9]* plugin')"
check_run "counts it on a line the change does not touch" \
  "$(contains "$out" '^check-biome-design: design lint: 0 finding(s) on lines this change adds or changes, 1 on lines it does not touch$')"
check_run "says why it passes" "$(contains "$out" '^check-biome-design: design lint passes: each finding is on a line this change does not touch')"

echo "case: a change that adds a design finding fails"
root=$(fixture added)
base_file "$root" packages/dispatch/web/src/legacy.ts "$legacy"
printf '%sexport const added = designBypass(2);\n' "$legacy" > "$root/packages/dispatch/web/src/legacy.ts"
run_design "$root"
check_run "fails" "$(is "$status" 1)"
check_run "Biome prints the added finding" "$(contains "$out" 'packages/dispatch/web/src/legacy.ts:5:[0-9]* plugin')"
check_run "counts it on a line the change adds" \
  "$(contains "$out" '^check-biome-design: design lint: 1 finding(s) on lines this change adds or changes, 1 on lines it does not touch$')"
check_run "names the added line" \
  "$(contains "$out" '^check-biome-design: design lint fails on packages/dispatch/web/src/legacy.ts:5, a line this change adds or changes$')"
check_run "does not name the legacy line" "$(is "$(contains "$out" 'design lint fails on packages/dispatch/web/src/legacy.ts:3,')" false)"
check_run "does not say it passes" "$(is "$(contains "$out" 'design lint passes')" false)"

echo "case: a file the change base does not hold counts every line as added"
root=$(fixture new-file)
printf '%s' "$legacy" > "$root/packages/dispatch/web/src/fresh.ts"
run_design "$root"
check_run "fails" "$(is "$status" 1)"
check_run "names the finding in the new file" \
  "$(contains "$out" '^check-biome-design: design lint fails on packages/dispatch/web/src/fresh.ts:3, a line this change adds or changes$')"
check_run "does not say it passes" "$(is "$(contains "$out" 'design lint passes')" false)"

echo "case: a failing design run with a finding this script cannot match keeps Biome's status (a stand-in design Biome)"
root=$(fixture unmatched)
rm "$root/scripts/node_modules"
mkdir -p "$root/scripts/node_modules/@biomejs/biome/bin"
printf '#!/usr/bin/env bash\nprintf "Checked 1 file in 1ms. No fixes applied.\\nFound 1 error.\\n"\nexit 4\n' \
  > "$root/scripts/node_modules/@biomejs/biome/bin/biome"
chmod +x "$root/scripts/node_modules/@biomejs/biome/bin/biome"
base_file "$root" packages/dispatch/web/src/legacy.ts "$legacy"
printf '%s' "${legacy/kept = 2/kept = 3}" > "$root/packages/dispatch/web/src/legacy.ts"
run_design "$root"
check_run "exits with the stand-in's status" "$(is "$status" 4)"
check_run "does not say it passes" "$(is "$(contains "$out" 'design lint passes')" false)"

summary "check-biome-design.sh"
