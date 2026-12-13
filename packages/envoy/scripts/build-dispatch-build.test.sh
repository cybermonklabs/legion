#!/usr/bin/env bash
# packages/envoy/scripts/build-dispatch-build.test.sh
#
# Proves where build-dispatch-build.sh writes its receipt, the line that ends a run whose <dir>
# holds the build, with no real install or compile. The real script is copied into a fixture
# repository at packages/envoy/scripts/, so it takes that repository as its own. The repository
# holds each part the script reads from the commit's archive, and its one commit carries the tag
# legion-envoy-v30.11.0, the script's floor release. Stand-in `bun` and `go` first on PATH write
# what the calls the script makes write: the web app, and an executable server. It checks:
#   - --resolve prints the commit's sha and writes no receipt, and rejects --receipt;
#   - --receipt makes a full build, and a run on a directory that already holds the build, write
#     exactly their last line of standard error, including its newline, to the requested file,
#     independently of TEST_UNDECLARED_OUTPUTS_DIR;
#   - without --receipt, a run on a directory that already holds the build, with
#     TEST_UNDECLARED_OUTPUTS_DIR naming a directory, writes nothing into it and prints the same
#     standard error, byte for byte;
#   - a run on a directory that already holds the build fails without printing a receipt when the
#     explicit receipt path's parent is a file, not a directory;
#   - a --receipt with no value, and --receipt '', exit 2 with the usage before any work: they
#     print no receipt and create no file.
# The receipt rules apply to both generations, so each case uses a legacy manifest and a
# registered-generation manifest. Real Bun evaluates the probe so its source need not be copied.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly here
# The manifest probe runs real Bun; only installs and builds are stand-ins.
bun="$(command -v bun)"
readonly bun
# mktemp on a line of its own, so that set -e ends the script if it fails: inside the `cd` below,
# its failure would leave `cd ""`, which stays in the current directory, for the trap to delete.
work="$(mktemp -d)"
# The physical path: the script names <dir> by its physical path (pwd -P) in its receipt.
work="$(cd "$work" && pwd -P)"
readonly scratch=$work
trap 'rm -rf "$scratch"' EXIT

# Bazel gives this harness an undeclared outputs directory of its own: the runs below use only
# their own fixture paths, or no ambient output directory.
unset TEST_UNDECLARED_OUTPUTS_DIR
# The fixture's git and the script's read no repository and no configuration of the machine's: an
# inherited GIT_DIR names the repository git acts on wherever it runs.
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

# --- The fixture repository: the script, and the parts its build reads from the archive. ---
readonly fx="$work/repo"
readonly dispatch_dir="$fx/packages/envoy/internal/dispatch"
mkdir -p "$fx/packages/envoy/scripts" "$fx/packages/contracts" "$fx/packages/dispatch" \
  "$fx/packages/envoy-client/scripts" "$dispatch_dir/pmdoc/testdata/corpus" \
  "$dispatch_dir/pmdoc/schema" "$dispatch_dir/text/testdata"
cp "$here/build-dispatch-build.sh" "$fx/packages/envoy/scripts/build-dispatch-build.sh"
printf '{"scripts":{}}\n' >"$fx/package.json"
printf '{}\n' >"$fx/packages/contracts/package.json"
printf '{}\n' >"$fx/packages/dispatch/package.json"
printf '# A corpus document\n' >"$dispatch_dir/pmdoc/testdata/corpus/one.md"
printf '{}\n' >"$dispatch_dir/pmdoc/schema/blocks.json"
printf 'a reference form\n' >"$dispatch_dir/text/testdata/one.txt"
# The commit's own build of the dispatch command, which the script runs with <dir>.
cat >"$fx/packages/envoy-client/scripts/build-dispatch-cli.sh" <<'EOF'
printf '// dispatch\n' >"$1/dispatch.js"
EOF
fixture_git() {
  git -C "$fx" -c user.name=fixture -c user.email=fixture@example.invalid "$@"
}
fixture_git init -q -b main
fixture_git add -A
fixture_git commit -q -m fixture
fixture_git tag legion-envoy-v30.11.0

# --- The stand-ins. bun answers the calls the script makes, each in the directory it makes it
# in; only the web build writes anything: web/dist, with its index.html and assets/. go answers
# `go build ... -o <file> ...` with an executable <file>. ---
bin="$work/bin"
readonly bin
mkdir -p "$work/bin"
cat >"$work/bin/bun" <<'EOF'
#!/usr/bin/env bash
if [[ "$1" == -e ]]; then
  exec "$RECEIPT_TEST_BUN" "$@"
fi
case "$*" in
'install --frozen-lockfile --ignore-scripts' | 'run gen:go' | 'run build') ;;
'run build:web')
  mkdir -p web/dist/assets
  printf '<!doctype html>\n' >web/dist/index.html
  printf '\n' >web/dist/assets/index.js
  ;;
*)
  echo "stand-in bun: build-dispatch-build.sh makes no call bun $*" >&2
  exit 2
  ;;
esac
EOF
cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
[[ "$1" == build ]] || { echo "stand-in go: build-dispatch-build.sh makes no call go $*" >&2; exit 2; }
while (($# > 1)); do
  if [[ "$1" == -o ]]; then
    printf '#!/bin/sh\n' >"$2"
    chmod +x "$2"
    exit 0
  fi
  shift
done
echo "stand-in go: the go build names no -o <file>" >&2
exit 2
EOF
chmod +x "$work/bin/bun" "$work/bin/go"

# run <name> <outputs> <argument>...: the copy of the script with <argument>..., from a directory
# of its own, with TEST_UNDECLARED_OUTPUTS_DIR set to <outputs>, or unset where <outputs> is -. It
# sets status to the run's exit status and writes its output to $work/<name>.out and .err.
run() {
  local name=$1 outputs=$2
  shift 2
  local environment=("PATH=$bin:$PATH" "RECEIPT_TEST_BUN=$bun")
  [[ "$outputs" == - ]] || environment+=("TEST_UNDECLARED_OUTPUTS_DIR=$outputs")
  mkdir -p "$work/cwd/$name"
  status=0
  (cd "$work/cwd/$name" && env "${environment[@]}" bash "$fx/packages/envoy/scripts/build-dispatch-build.sh" "$@") \
    >"$work/$name.out" 2>"$work/$name.err" || status=$?
}

# fail <message> <name>: the failure, with the standard error of the run <name>.
fail() {
  printf 'FAIL: %s\n--- standard error of %s:\n' "$1" "$2" >&2
  cat -- "$work/$2.err" >&2
  exit 1
}

check_receipts() {
local work=$1 sha
sha="$(fixture_git rev-parse HEAD)"
readonly work sha
mkdir -p "$work"

local -r out="$work/out"
printf 'build-dispatch-build: built HEAD (%s) in %s\n' "$sha" "$out" >"$work/want-built"
printf 'build-dispatch-build: %s already holds the build of %s. It stays as it is.\n' "$out" "$sha" >"$work/want-held"
printf 'not a directory\n' >"$work/a-file"

# --- --resolve builds nothing, so it has no receipt to write. ---
mkdir "$work/outputs-resolve"
run resolve "$work/outputs-resolve" --commit HEAD --resolve
[[ "$status" -eq 0 && "$(<"$work/resolve.out")" == "$sha" ]] || fail "--resolve exited $status, or printed no $sha" resolve
[[ -z "$(ls -A -- "$work/outputs-resolve")" ]] || fail "--resolve wrote into TEST_UNDECLARED_OUTPUTS_DIR" resolve
printf 'PASS: --resolve prints the sha and writes no receipt\n'

# --- --resolve rejects receipt capture before doing any work. ---
run resolve-receipt "$work/outputs-resolve" --commit HEAD --resolve \
  --receipt "$work/outputs-resolve/build-dispatch-build-receipt"
[[ "$status" -eq 2 && ! -s "$work/resolve-receipt.out" ]] ||
  fail "--resolve with --receipt did not exit 2 without printing a sha" resolve-receipt
[[ -z "$(ls -A -- "$work/outputs-resolve")" ]] || fail "--resolve with --receipt wrote a file" resolve-receipt
printf 'PASS: --resolve rejects --receipt and writes no receipt\n'

# --- A full build: its last line of standard error is its receipt. ---
mkdir "$work/outputs-built"
run built - --commit HEAD --out "$out" --receipt "$work/outputs-built/build-dispatch-build-receipt"
[[ "$status" -eq 0 && "$(<"$out/COMMIT")" == "$sha" ]] || fail "the build exited $status, or wrote no COMMIT $sha" built
cmp -s "$work/want-built" "$work/outputs-built/build-dispatch-build-receipt" ||
  fail "build-dispatch-build-receipt does not hold exactly the line 'built HEAD ($sha) in $out'" built
tail -n 1 "$work/built.err" | cmp -s - "$work/want-built" || fail "the build's last line of standard error is not its receipt" built
[[ "$(ls -A -- "$work/outputs-built")" == build-dispatch-build-receipt ]] ||
  fail "the build wrote more than its receipt into the requested file's directory" built
printf 'PASS: --receipt writes exactly a full build receipt before printing the same line\n'

# --- The same <dir> again: it already holds the build, and that line, its only one, is its
# receipt. ---
mkdir "$work/outputs-held" "$work/outputs-ambient"
run held "$work/outputs-ambient" --commit HEAD --out "$out" --receipt "$work/outputs-held/build-dispatch-build-receipt"
[[ "$status" -eq 0 ]] || fail "the run on a directory that holds the build exited $status" held
cmp -s "$work/want-held" "$work/outputs-held/build-dispatch-build-receipt" ||
  fail "build-dispatch-build-receipt does not hold exactly the line '$out already holds the build of $sha. ...'" held
cmp -s "$work/want-held" "$work/held.err" || fail "the run on a directory that holds the build printed more or less than its receipt" held
[[ -z "$(ls -A -- "$work/outputs-ambient")" ]] || fail "the run wrote into the ambient output directory instead of the explicit receipt file" held
printf 'PASS: --receipt writes exactly a held build receipt to the explicit file, not the ambient output directory\n'

# --- Ambient Bazel output settings alone must not opt browser callers into capture. ---
run held-ambient "$work/outputs-ambient" --commit HEAD --out "$out"
[[ "$status" -eq 0 ]] || fail "the run with an ambient output directory but no --receipt exited $status" held-ambient
cmp -s "$work/held.err" "$work/held-ambient.err" || fail "without --receipt, the ambient output directory changed standard error" held-ambient
[[ -z "$(ls -A -- "$work/outputs-ambient")" ]] ||
  fail "the run without --receipt wrote a file in the ambient output directory" held-ambient
printf 'PASS: without --receipt, a held build writes nothing into the ambient Bazel output directory and prints the same standard error\n'

# --- A receipt that cannot be written fails the run, which prints no receipt. ---
run held-unwritable - --commit HEAD --out "$out" --receipt "$work/a-file/build-dispatch-build-receipt"
[[ "$status" -ne 0 ]] || fail "a run whose receipt could not be written exited 0" held-unwritable
! grep -qxF -- "$(<"$work/want-held")" "$work/held-unwritable.err" || fail "a run whose receipt could not be written printed it" held-unwritable
grep -qF -- "could not write the receipt to $work/a-file/build-dispatch-build-receipt." "$work/held-unwritable.err" ||
  fail "a run whose receipt could not be written does not name the file" held-unwritable
[[ "$(<"$work/a-file")" == 'not a directory' ]] || fail "a run whose receipt could not be written changed the file" held-unwritable
printf 'PASS: a run on a directory that holds the build fails, printing no receipt, when it cannot write build-dispatch-build-receipt\n'

# --- A --receipt with no value is a usage error, and so is --receipt '', which a caller's unset
# variable gives: the run exits 2 before it makes <dir>. ---
# usage_refused <name> <what>: the run <name> exited 2 with the usage and printed no line of its
# own, so no receipt, and it created neither <dir> nor a file in its working directory.
usage_refused() {
  [[ "$status" -eq 2 && "$(head -n 1 -- "$work/$1.err")" == 'usage: '* ]] || fail "$2 exited $status without the usage" "$1"
  ! grep -q '^build-dispatch-build: ' "$work/$1.err" || fail "$2 printed a note or a receipt" "$1"
  [[ ! -e "$work/usage-out" && -z "$(ls -A -- "$work/cwd/$1")" ]] || fail "$2 created <dir> or a file in its working directory" "$1"
}
run receipt-missing - --commit HEAD --out "$work/usage-out" --receipt
usage_refused receipt-missing "a --receipt with no value"
printf 'PASS: a --receipt with no value exits 2 with the usage, printing no receipt and creating no file\n'
run receipt-empty - --commit HEAD --out "$work/usage-out" --receipt ''
usage_refused receipt-empty "--receipt ''"
printf "PASS: --receipt '' exits 2 with the usage, printing no receipt and creating no file\n"
}

check_receipts "$work/legacy"
printf '{"scripts":{"contracts":"bun scripts/contracts.ts"}}\n' >"$fx/package.json"
fixture_git add package.json
fixture_git commit -q -m 'registered contract generation'
check_receipts "$work/registered"
