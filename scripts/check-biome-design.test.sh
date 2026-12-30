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
  "files": { "includes": ["packages/dispatch/web/src/**/*.ts", "packages/dispatch/web/src/**/*.tsx"] },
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

multiline='const designBypass = (value: string): string => value;

export const legacy = designBypass(`one
two
three`);
export const kept = 2;
'

echo "case: a change to a later line of a finding that spans several lines fails"
root=$(fixture multiline)
base_file "$root" packages/dispatch/web/src/multi.ts "$multiline"
printf '%s' "${multiline/two/TWO}" > "$root/packages/dispatch/web/src/multi.ts"
run_design "$root"
check_run "fails" "$(is "$status" 1)"
check_run "names the finding whose span holds the changed line" \
  "$(contains "$out" '^check-biome-design: design lint fails on packages/dispatch/web/src/multi.ts:3, a line this change adds or changes$')"
check_run "does not say it passes" "$(is "$(contains "$out" 'design lint passes')" false)"

echo "case: a base file that is a symbolic link, as Bazel's runfiles hold it, compares by content"
root=$(fixture linked)
mkdir -p "$root.store" "$root.srcdir/design_lint_base/files/packages/dispatch/web/src"
printf '%s' "$legacy" > "$root.store/legacy.ts"
ln -s "$root.store/legacy.ts" "$root.srcdir/design_lint_base/files/packages/dispatch/web/src/legacy.ts"
printf '%s' "${legacy/kept = 2/kept = 3}" > "$root/packages/dispatch/web/src/legacy.ts"
run_design "$root"
check_run "exits 0" "$(is "$status" 0)"
check_run "counts the legacy finding on a line the change does not touch" \
  "$(contains "$out" '^check-biome-design: design lint: 0 finding(s) on lines this change adds or changes, 1 on lines it does not touch$')"

echo "case: a NUL byte in an unrelated string does not hide an added finding"
root=$(fixture nul)
mkdir -p "$root.srcdir/design_lint_base/files/packages/dispatch/web/src"
printf 'const designBypass = (value: number): number => value;\n\nexport const raw = "a\000b";\nexport const kept = 2;\n' \
  > "$root.srcdir/design_lint_base/files/packages/dispatch/web/src/nul.ts"
printf 'const designBypass = (value: number): number => value;\n\nexport const raw = "a\000b";\nexport const kept = 2;\nexport const added = designBypass(2);\n' \
  > "$root/packages/dispatch/web/src/nul.ts"
run_design "$root"
check_run "fails" "$(is "$status" 1)"
check_run "names the added finding" \
  "$(contains "$out" '^check-biome-design: design lint fails on packages/dispatch/web/src/nul.ts:5, a line this change adds or changes$')"

echo "case: a new file with CR line endings counts every finding as added"
root=$(fixture cr-new)
printf 'const designBypass = (value: number): number => value;\rexport const legacy = designBypass(1);\r' \
  > "$root/packages/dispatch/web/src/fresh.tsx"
run_design "$root"
check_run "fails" "$(is "$status" 1)"
check_run "names the finding in the new file" \
  "$(contains "$out" '^check-biome-design: design lint fails on packages/dispatch/web/src/fresh.tsx:2, a line this change adds or changes$')"

echo "case: a changed file with CR line endings does not hide an added finding"
root=$(fixture cr-changed)
mkdir -p "$root.srcdir/design_lint_base/files/packages/dispatch/web/src"
printf 'const designBypass = (value: number): number => value;\rexport const kept = 2;\r' \
  > "$root.srcdir/design_lint_base/files/packages/dispatch/web/src/changed.ts"
printf 'const designBypass = (value: number): number => value;\rexport const kept = 2;\rexport const added = designBypass(2);\r' \
  > "$root/packages/dispatch/web/src/changed.ts"
run_design "$root"
check_run "fails" "$(is "$status" 1)"
check_run "names the added finding" \
  "$(contains "$out" '^check-biome-design: design lint fails on packages/dispatch/web/src/changed.ts:3, a line this change adds or changes$')"

echo "case: a parse error on a line the change does not touch keeps Biome's status"
root=$(fixture parse)
base_file "$root" packages/dispatch/web/src/broken.ts 'export const legacy = ;
export const keep = 2;
'
printf 'export const legacy = ;\nexport const keep = 3;\n' > "$root/packages/dispatch/web/src/broken.ts"
run_design "$root"
check_run "fails" "$(is "$status" 1)"
check_run "does not say it passes" "$(is "$(contains "$out" 'design lint passes')" false)"
check_run "says which diagnostic keeps the status" \
  "$(contains "$out" '^check-biome-design: Biome reported 1 diagnostic(s) other than design plugin findings; the check keeps its status$')"

echo "case: a file whose name holds a newline matches its findings"
root=$(fixture newline-name)
odd=$'packages/dispatch/web/src/odd\nname.ts'
base_file "$root" "$odd" "$legacy"
printf '%s' "${legacy/kept = 2/kept = 3}" > "$root/$odd"
run_design "$root"
check_run "exits 0" "$(is "$status" 0)"
check_run "counts the legacy finding on a line the change does not touch" \
  "$(contains "$out" '^check-biome-design: design lint: 0 finding(s) on lines this change adds or changes, 1 on lines it does not touch$')"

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

echo "case: the repository's own rules read a class list wherever it stands, and no other text"
root=$(fixture own-rules)
cp "$script_dir/../biome.design.jsonc" "$root/biome.design.jsonc"
cp -RL "$script_dir/biome-design" "$root/scripts/biome-design"
printf 'node_modules/\n' > "$root/.gitignore"
planted=packages/dispatch/web/src/planted.tsx
cat > "$root/$planted" <<'TSX'
const cva = (base: string, variants: object) => [base, variants];
export const inClassName = <p className="px-5" />; // break
export const inPartsClassName = <Field labelClassName="px-5" />; // break
export const spacing = "flex px-5"; // break
export const corner = "rounded border"; // break
export const layer = "sticky z-20"; // break
export const type = "text-[13px] font-semibold"; // break
export const colour = "bg-white"; // break
export const inTemplate = (on: boolean) => `flex ${on ? "border" : ""} gap-1.5`; // break
export function returned(on: boolean): string {
  if (on) return "mt-2.5"; // break
  return "hover:rounded-xl focus-visible:ring-2"; // break
}
export const variants = cva(
  "inline-flex leading-none", // break
  { size: { small: "p-1.5", large: "p-2" } } // break
);
export const onTheScale = "flex rounded-md px-4 text-sm leading-prose z-(--layer-popup) bg-surface";
export const prose = "The px-5 class makes a rounded corner";
export const lowProse = "a rounded corner with px-5";
export const word = "uppercase";
export const path = "M0 4 m-5 3 z";
export const inTitle = <p title="rounded border" />;
TSX
printf 'export const field = <input className="px-5" />;\n' \
  | tee "$root/packages/dispatch/web/src/field-fixture.tsx" "$root/packages/dispatch/web/src/field-fixtures.tsx" \
    > "$root/packages/dispatch/web/src/field.test.tsx"
run_design "$root"
want=$(grep -n '// break$' "$root/$planted" | cut -d: -f1)
got=$(sed -n "s|^check-biome-design: design lint fails on $planted:\([0-9]*\), a line this change adds or changes\$|\1|p" <<<"$out")
check_run "fails" "$(is "$status" 1)"
check_run "names each planted break and no other line" "$(is "$got" "$want")"
check_run "reads no test and no fixture" "$(contains "$out" '^check-biome-design: design lint base=[^ ]*, files=1$')"
for rule in spacing corner layer type colour; do
  check_run "says how to repair a break of design/$rule" "$(contains "$out" "design/$rule: Use ")"
done

summary "check-biome-design.sh"
