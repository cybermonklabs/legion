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
#   - --receipt makes a full build, a run on a directory that already holds the build, and a
#     --web-only build write exactly their last line of standard error, including its newline,
#     to the requested file, independently of TEST_UNDECLARED_OUTPUTS_DIR;
#   - without --receipt, a full build with TEST_UNDECLARED_OUTPUTS_DIR unset or populated, and
#     a held build with it unset, empty, populated, or naming a file, write no receipt file and
#     print the same standard error, byte for byte;
#   - full and held builds fail without printing a receipt when the explicit receipt path's
#     parent is a file, not a directory.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly here
# mktemp on a line of its own, so that set -e ends the script if it fails: inside the `cd` below,
# its failure would leave `cd ""`, which stays in the current directory, for the trap to delete.
work="$(mktemp -d)"
# The physical path: the script names <dir> by its physical path (pwd -P) in its receipt.
work="$(cd "$work" && pwd -P)"
readonly work
trap 'rm -rf "$work"' EXIT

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
sha="$(fixture_git rev-parse HEAD)"
readonly sha

# --- The stand-ins. bun answers the calls the script makes, each in the directory it makes it
# in; only the web build writes anything: web/dist, with its index.html and assets/. go answers
# `go build ... -o <file> ...` with an executable <file>. ---
mkdir -p "$work/bin"
cat >"$work/bin/bun" <<'EOF'
#!/usr/bin/env bash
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
  local environment=("PATH=$work/bin:$PATH")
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

# receipts: every receipt file under the work directory, one path a line.
receipts() {
  find "$work" -name build-dispatch-build-receipt | sort
}

readonly out="$work/out"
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

# --- Without --receipt: unset, then empty ambient output directory; the same standard error. ---
before="$(receipts)"
run held-unset - --commit HEAD --out "$out"
[[ "$status" -eq 0 ]] || fail "the run with TEST_UNDECLARED_OUTPUTS_DIR unset exited $status" held-unset
cmp -s "$work/held.err" "$work/held-unset.err" || fail "with TEST_UNDECLARED_OUTPUTS_DIR unset, the standard error differs" held-unset
[[ "$(receipts)" == "$before" ]] || fail "with TEST_UNDECLARED_OUTPUTS_DIR unset, the run wrote a receipt file" held-unset
run held-empty '' --commit HEAD --out "$out"
[[ "$status" -eq 0 ]] || fail "the run with TEST_UNDECLARED_OUTPUTS_DIR empty exited $status" held-empty
cmp -s "$work/held.err" "$work/held-empty.err" || fail "with TEST_UNDECLARED_OUTPUTS_DIR empty, the standard error differs" held-empty
[[ "$(receipts)" == "$before" && ! -e /build-dispatch-build-receipt ]] ||
  fail "with TEST_UNDECLARED_OUTPUTS_DIR empty, the run wrote a receipt file" held-empty
printf 'PASS: without --receipt, a held build with TEST_UNDECLARED_OUTPUTS_DIR unset or empty writes no file and prints the same standard error\n'

# --- Ambient Bazel output settings alone must not opt browser callers into capture. ---
run held-ambient "$work/outputs-ambient" --commit HEAD --out "$out"
[[ "$status" -eq 0 ]] || fail "the run with an ambient output directory but no --receipt exited $status" held-ambient
cmp -s "$work/held.err" "$work/held-ambient.err" || fail "without --receipt, the ambient output directory changed standard error" held-ambient
[[ "$(receipts)" == "$before" && -z "$(ls -A -- "$work/outputs-ambient")" ]] ||
  fail "the run without --receipt wrote a file in the ambient output directory" held-ambient
run held-ambient-file "$work/a-file" --commit HEAD --out "$out"
[[ "$status" -eq 0 ]] || fail "the run without --receipt failed because the ambient output path names a file" held-ambient-file
cmp -s "$work/held.err" "$work/held-ambient-file.err" || fail "without --receipt, an invalid ambient output directory changed standard error" held-ambient-file
[[ "$(<"$work/a-file")" == 'not a directory' && "$(receipts)" == "$before" ]] ||
  fail "the run without --receipt changed the ambient output path or wrote a receipt" held-ambient-file
printf 'PASS: without --receipt, a held build ignores both valid and invalid ambient Bazel output directories\n'

# --- A receipt that cannot be written fails the run, which prints no receipt. ---
run held-unwritable - --commit HEAD --out "$out" --receipt "$work/a-file/build-dispatch-build-receipt"
[[ "$status" -ne 0 ]] || fail "a run whose receipt could not be written exited 0" held-unwritable
! grep -qxF -- "$(<"$work/want-held")" "$work/held-unwritable.err" || fail "a run whose receipt could not be written printed it" held-unwritable
grep -qF -- "could not write the receipt to $work/a-file/build-dispatch-build-receipt." "$work/held-unwritable.err" ||
  fail "a run whose receipt could not be written does not name the file" held-unwritable
[[ "$(<"$work/a-file")" == 'not a directory' ]] || fail "a run whose receipt could not be written changed the file" held-unwritable
printf 'PASS: a run on a directory that holds the build fails, printing no receipt, when it cannot write build-dispatch-build-receipt\n'

# --- The full build again, into the same <dir>: no flag with unset and populated env, then an
# explicit unwritable receipt. ---
rm -rf -- "$out"
before="$(receipts)"
run built-unset - --commit HEAD --out "$out"
[[ "$status" -eq 0 && "$(<"$out/COMMIT")" == "$sha" ]] || fail "the build with TEST_UNDECLARED_OUTPUTS_DIR unset exited $status, or wrote no COMMIT $sha" built-unset
cmp -s "$work/built.err" "$work/built-unset.err" || fail "with TEST_UNDECLARED_OUTPUTS_DIR unset, the build's standard error differs" built-unset
[[ "$(receipts)" == "$before" ]] || fail "with TEST_UNDECLARED_OUTPUTS_DIR unset, the build wrote a receipt file" built-unset
printf 'PASS: without --receipt, a full build with TEST_UNDECLARED_OUTPUTS_DIR unset writes no file and prints the same standard error\n'

rm -rf -- "$out"
run built-ambient "$work/outputs-ambient" --commit HEAD --out "$out"
[[ "$status" -eq 0 && "$(<"$out/COMMIT")" == "$sha" ]] ||
  fail "the build with an ambient output directory but no --receipt exited $status, or wrote no COMMIT $sha" built-ambient
cmp -s "$work/built.err" "$work/built-ambient.err" || fail "without --receipt, the ambient output directory changed the build's standard error" built-ambient
[[ "$(receipts)" == "$before" && -z "$(ls -A -- "$work/outputs-ambient")" ]] ||
  fail "the build without --receipt wrote a file in the ambient output directory" built-ambient
printf 'PASS: without --receipt, a full build ignores the ambient Bazel output directory and prints the same standard error\n'

rm -rf -- "$out"
run built-unwritable - --commit HEAD --out "$out" --receipt "$work/a-file/build-dispatch-build-receipt"
[[ "$status" -ne 0 ]] || fail "a build whose receipt could not be written exited 0" built-unwritable
! grep -qxF -- "$(<"$work/want-built")" "$work/built-unwritable.err" || fail "a build whose receipt could not be written printed it" built-unwritable
[[ "$(<"$out/COMMIT")" == "$sha" ]] || fail "the build did not finish before its receipt write failed" built-unwritable
grep -qF -- "could not write the receipt to $work/a-file/build-dispatch-build-receipt." "$work/built-unwritable.err" ||
  fail "a build whose receipt could not be written does not name the file" built-unwritable
printf 'PASS: a build fails, printing no receipt, when it cannot write build-dispatch-build-receipt\n'

# --- --web-only ends with the same receipt as a full build. ---
mkdir "$work/outputs-web"
run web - --commit HEAD --web-only --out "$work/web-out" --receipt "$work/outputs-web/build-dispatch-build-receipt"
[[ "$status" -eq 0 ]] || fail "the --web-only build exited $status" web
printf 'build-dispatch-build: built HEAD (%s) in %s\n' "$sha" "$work/web-out" >"$work/want-web"
cmp -s "$work/want-web" "$work/outputs-web/build-dispatch-build-receipt" ||
  fail "build-dispatch-build-receipt does not hold exactly the line 'built HEAD ($sha) in $work/web-out'" web
tail -n 1 "$work/web.err" | cmp -s - "$work/want-web" || fail "the --web-only build's last line of standard error is not its receipt" web
printf 'PASS: --receipt writes exactly a --web-only build receipt before printing the same line\n'
