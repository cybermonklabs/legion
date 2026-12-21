#!/usr/bin/env bash
# packages/envoy/scripts/build-dispatch-build.test.sh
#
# Proves what build-dispatch-build.sh prints and writes as its receipt, the lines that end a run
# whose <dir> holds the build, with no real install or compile. The real script is copied into a
# fixture repository at packages/envoy/scripts/, so it takes that repository as its own. The
# repository holds each part the script reads from the commit's archive, and its one commit carries
# the tag legion-envoy-v30.11.0, the script's floor release. Stand-in `bun` and `go` first on PATH
# write what the calls the script makes write: the web app, whose index.html names its entry chunk,
# and an executable server. Each expected receipt is the status line, then sha256sum's line for
# each part the receipt lists, digested in <dir>. It checks:
#   - --resolve prints the commit's sha and no receipt line and writes no receipt, and rejects
#     --receipt;
#   - --receipt makes a full build, and a run on a directory that already holds the build, write
#     exactly their last lines of standard error, each with its newline, to the requested file,
#     independently of TEST_UNDECLARED_OUTPUTS_DIR: the status line, then the digests of
#     envoy-dispatch, dispatch.js, web/index.html and its entry chunk, in that order;
#   - without --receipt, a run on a directory that already holds the build, with
#     TEST_UNDECLARED_OUTPUTS_DIR naming a directory, writes nothing into it and prints the same
#     standard error, byte for byte;
#   - a run on a directory that already holds the build fails without printing a receipt line
#     when the explicit receipt path's parent is a file, not a directory;
#   - a --web-only build, and a --web-only run on a directory that holds a full build, list only
#     the digests of web/index.html and its entry chunk;
#   - a full build from --repo builds a commit of that repository alone, outside this checkout's
#     history and without its floor tag, and lists every part; without --repo the same commit is
#     refused as no commit of this checkout;
#   - --node-modules extracts the caller's install and runs no bun install; --archive builds the
#     commit from a tar with no git on PATH;
#   - a run on a directory whose web/index.html names no entry chunk, or two, fails naming that
#     page: it prints no receipt line and writes no receipt file;
#   - a --receipt with no value, --receipt '', --repo with --resolve, and --archive with --repo,
#     exit 2 with the usage before any work: they print no receipt and create no file.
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
  mkdir -p web/dist/assets/sub
  printf '%s\n' '<!doctype html>' \
    '<script type="module" crossorigin src="/assets/index-fixture.js"></script>' \
    '<link rel="modulepreload" crossorigin href="/assets/vendor-fixture.js">' >web/dist/index.html
  printf 'the entry chunk\n' >web/dist/assets/index-fixture.js
  printf 'a chunk the entry imports\n' >web/dist/assets/vendor-fixture.js
  : >web/dist/assets/empty-fixture.js
  printf 'a hidden chunk\n' >web/dist/assets/.hidden-fixture.js
  printf 'a nested chunk\n' >web/dist/assets/sub/x.js
  printf 'not JavaScript\n' >web/dist/assets/style.css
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

# want <file> <dir> <line> <part>...: writes to <file> the receipt of a run on <dir>: the status
# line <line>, then sha256sum's line for each <part>, digested in <dir> and named from it.
want() {
  local file=$1 dir=$2 line=$3
  shift 3
  {
    printf 'build-dispatch-build: %s\n' "$line"
    (cd "$dir" && sha256sum -- "$@")
  } >"$file"
}
# The parts a receipt lists, in its order: a full request's, then a --web-only request's.
readonly -a full_parts=(envoy-dispatch dispatch.js web/index.html web/assets/index-fixture.js)
readonly -a web_parts=(web/index.html web/assets/index-fixture.js)

# receipt_written <name> <want> <file>: <file> holds exactly the receipt in <want>, which is also
# the last lines of the standard error of the run <name>.
receipt_written() {
  cmp -s "$2" "$3" || fail "$3 does not hold exactly this receipt:"$'\n'"$(<"$2")" "$1"
  tail -n "$(($(wc -l <"$2")))" "$work/$1.err" | cmp -s - "$2" ||
    fail "the last lines of standard error are not this receipt:"$'\n'"$(<"$2")" "$1"
}

# printed_receipt <name>: whether the standard error of the run <name> holds a line of a receipt:
# a status line, or a sha256sum line.
printed_receipt() {
  grep -qE '^build-dispatch-build: (built .* in |.* already holds the build of )|^[0-9a-f]{64}  ' "$work/$1.err"
}

snapshot_written() {
  local name=$1 dir=$2 snapshot=$3.scripts member
  [[ -d "$snapshot" ]] || fail "the run wrote no JavaScript snapshot" "$name"
  [[ "$(ls -A -- "$snapshot")" == $'.hidden-fixture.js\nempty-fixture.js\nindex-fixture.js\nvendor-fixture.js' ]] ||
    fail "the snapshot does not hold exactly the immediate JavaScript files" "$name"
  for member in .hidden-fixture.js empty-fixture.js index-fixture.js vendor-fixture.js; do
    [[ -f "$snapshot/$member" && ! -L "$snapshot/$member" ]] ||
      fail "the snapshot changed the type of $member" "$name"
    cmp -s -- "$dir/web/assets/$member" "$snapshot/$member" ||
      fail "the snapshot changed the bytes of $member" "$name"
  done
}

receipt_refused() {
  [[ "$status" -ne 0 ]] || fail "the run exited 0" "$1"
  [[ ! -e "$2" ]] || fail "the run wrote a receipt file" "$1"
  ! printed_receipt "$1" || fail "the run printed a line of a receipt" "$1"
}

check_receipts() {
local work=$1 sha
sha="$(fixture_git rev-parse HEAD)"
readonly work sha
mkdir -p "$work"

local -r out="$work/out"
printf 'not a directory\n' >"$work/a-file"

# --- --resolve builds nothing, so it has no receipt to print or write. ---
mkdir "$work/outputs-resolve"
run resolve "$work/outputs-resolve" --commit HEAD --resolve
[[ "$status" -eq 0 && "$(<"$work/resolve.out")" == "$sha" ]] || fail "--resolve exited $status, or printed no $sha" resolve
! printed_receipt resolve || fail "--resolve printed a receipt line" resolve
[[ -z "$(ls -A -- "$work/outputs-resolve")" ]] || fail "--resolve wrote into TEST_UNDECLARED_OUTPUTS_DIR" resolve
printf 'PASS: --resolve prints the sha and no receipt line, and writes no receipt\n'

# --- --resolve rejects receipt capture before doing any work. ---
run resolve-receipt "$work/outputs-resolve" --commit HEAD --resolve \
  --receipt "$work/outputs-resolve/build-dispatch-build-receipt"
[[ "$status" -eq 2 && ! -s "$work/resolve-receipt.out" ]] ||
  fail "--resolve with --receipt did not exit 2 without printing a sha" resolve-receipt
! printed_receipt resolve-receipt || fail "--resolve with --receipt printed a receipt line" resolve-receipt
[[ -z "$(ls -A -- "$work/outputs-resolve")" ]] || fail "--resolve with --receipt wrote a file" resolve-receipt
printf 'PASS: --resolve rejects --receipt and writes no receipt\n'

# --- A full build: its last lines of standard error are its receipt. ---
mkdir "$work/outputs-built"
run built - --commit HEAD --out "$out" --receipt "$work/outputs-built/build-dispatch-build-receipt"
[[ "$status" -eq 0 && "$(<"$out/COMMIT")" == "$sha" ]] || fail "the build exited $status, or wrote no COMMIT $sha" built
want "$work/want-built" "$out" "built HEAD ($sha) in $out" "${full_parts[@]}"
receipt_written built "$work/want-built" "$work/outputs-built/build-dispatch-build-receipt"
[[ "$(ls -A -- "$work/outputs-built")" == $'build-dispatch-build-receipt\nbuild-dispatch-build-receipt.scripts' ]] ||
  fail "the build wrote outputs other than its receipt and snapshot" built
snapshot_written built "$out" "$work/outputs-built/build-dispatch-build-receipt"
printf 'PASS: a fresh full build snapshots exactly the immediate JavaScript files with unchanged bytes, including the non-entry and empty chunks\n'
printf 'PASS: --receipt writes exactly a full build receipt, its status line and the four digests, before printing the same lines\n'

# --- The same <dir> again: it already holds the build, and those lines, its only ones, are its
# receipt. ---
mkdir "$work/outputs-held" "$work/outputs-ambient"
run held "$work/outputs-ambient" --commit HEAD --out "$out" --receipt "$work/outputs-held/build-dispatch-build-receipt"
[[ "$status" -eq 0 ]] || fail "the run on a directory that holds the build exited $status" held
want "$work/want-held" "$out" "$out already holds the build of $sha. It stays as it is." "${full_parts[@]}"
receipt_written held "$work/want-held" "$work/outputs-held/build-dispatch-build-receipt"
cmp -s "$work/want-held" "$work/held.err" || fail "the run on a directory that holds the build printed more or less than its receipt" held
[[ -z "$(ls -A -- "$work/outputs-ambient")" ]] || fail "the run wrote into the ambient output directory instead of the explicit receipt file" held
snapshot_written held "$out" "$work/outputs-held/build-dispatch-build-receipt"
printf 'PASS: a held full build snapshots exactly the immediate JavaScript files with unchanged bytes\n'
printf 'PASS: --receipt writes exactly a held build receipt, its status line and the four digests, to the explicit file, not the ambient output directory\n'

# --- Ambient Bazel output settings alone must not opt browser callers into capture. ---
run held-ambient "$work/outputs-ambient" --commit HEAD --out "$out"
[[ "$status" -eq 0 ]] || fail "the run with an ambient output directory but no --receipt exited $status" held-ambient
cmp -s "$work/held.err" "$work/held-ambient.err" || fail "without --receipt, the ambient output directory changed standard error" held-ambient
[[ -z "$(ls -A -- "$work/outputs-ambient")" ]] ||
  fail "the run without --receipt wrote a file in the ambient output directory" held-ambient
[[ -z "$(find "$out" "$work/cwd/held-ambient" -name '*.scripts' -print)" ]] ||
  fail "the run without --receipt wrote a snapshot" held-ambient
printf 'PASS: without --receipt, a held build writes nothing into the ambient Bazel output directory and prints the same standard error\n'

run built-ambient "$work/outputs-ambient" --commit HEAD --out "$work/out-no-receipt"
[[ "$status" -eq 0 ]] || fail "the build without --receipt exited $status" built-ambient
[[ -z "$(find "$work/out-no-receipt" "$work/cwd/built-ambient" "$work/outputs-ambient" -name '*.scripts' -print)" ]] ||
  fail "the build without --receipt wrote a snapshot" built-ambient
printf 'PASS: without --receipt, a fresh build writes no snapshot\n'

# --- A receipt that cannot be written fails the run, which prints no line of it. ---
run held-unwritable - --commit HEAD --out "$out" --receipt "$work/a-file/build-dispatch-build-receipt"
[[ "$status" -ne 0 ]] || fail "a run whose receipt could not be written exited 0" held-unwritable
! printed_receipt held-unwritable || fail "a run whose receipt could not be written printed a line of it" held-unwritable
grep -qF -- "could not write the receipt to $work/a-file/build-dispatch-build-receipt." "$work/held-unwritable.err" ||
  fail "a run whose receipt could not be written does not name the file" held-unwritable
[[ "$(<"$work/a-file")" == 'not a directory' ]] || fail "a run whose receipt could not be written changed the file" held-unwritable
printf 'PASS: a run on a directory that holds the build fails, printing no receipt, when it cannot write build-dispatch-build-receipt\n'

mkdir "$work/outputs-existing" "$work/outputs-existing/build-dispatch-build-receipt.scripts"
run snapshot-existing - --commit HEAD --out "$out" \
  --receipt "$work/outputs-existing/build-dispatch-build-receipt"
receipt_refused snapshot-existing "$work/outputs-existing/build-dispatch-build-receipt"
printf 'PASS: a pre-existing snapshot directory fails without writing or printing a receipt\n'

cp -Rp -- "$out" "$work/out-symlink"
ln -s index-fixture.js "$work/out-symlink/web/assets/link.js"
mkdir "$work/outputs-symlink"
run snapshot-symlink - --commit HEAD --out "$work/out-symlink" \
  --receipt "$work/outputs-symlink/build-dispatch-build-receipt"
receipt_refused snapshot-symlink "$work/outputs-symlink/build-dispatch-build-receipt"
printf 'PASS: an immediate JavaScript symlink fails without writing or printing a receipt\n'

cp -Rp -- "$out" "$work/out-directory"
mkdir "$work/out-directory/web/assets/directory.js" "$work/outputs-directory"
run snapshot-directory - --commit HEAD --out "$work/out-directory" \
  --receipt "$work/outputs-directory/build-dispatch-build-receipt"
receipt_refused snapshot-directory "$work/outputs-directory/build-dispatch-build-receipt"
printf 'PASS: an immediate JavaScript directory fails without writing or printing a receipt\n'

cp -Rp -- "$out" "$work/out-copy-failure"
chmod a-r "$work/out-copy-failure/web/assets/vendor-fixture.js"
mkdir "$work/outputs-copy-failure"
run snapshot-copy-failure - --commit HEAD --out "$work/out-copy-failure" \
  --receipt "$work/outputs-copy-failure/build-dispatch-build-receipt"
chmod u+r "$work/out-copy-failure/web/assets/vendor-fixture.js"
receipt_refused snapshot-copy-failure "$work/outputs-copy-failure/build-dispatch-build-receipt"
printf 'PASS: a failed JavaScript copy fails without writing or printing a receipt\n'

mkdir "$work/outputs-unwritable"
chmod a-w "$work/outputs-unwritable"
run snapshot-unwritable - --commit HEAD --out "$out" \
  --receipt "$work/outputs-unwritable/build-dispatch-build-receipt"
chmod u+w "$work/outputs-unwritable"
receipt_refused snapshot-unwritable "$work/outputs-unwritable/build-dispatch-build-receipt"
[[ ! -e "$work/outputs-unwritable/build-dispatch-build-receipt.scripts" ]] ||
  fail "the run wrote a snapshot in an unwritable parent" snapshot-unwritable
printf 'PASS: an unwritable snapshot parent fails without writing or printing a receipt\n'

# --- --web-only lists the web app's two parts alone: in a build of its own, and on a directory
# that holds a full build. ---
mkdir "$work/outputs-web-built"
run web-built - --commit HEAD --web-only --out "$work/web-out" \
  --receipt "$work/outputs-web-built/build-dispatch-build-receipt"
[[ "$status" -eq 0 && "$(<"$work/web-out/COMMIT")" == "$sha" ]] ||
  fail "the --web-only build exited $status, or wrote no COMMIT $sha" web-built
want "$work/want-web-built" "$work/web-out" "built HEAD ($sha) in $work/web-out" "${web_parts[@]}"
receipt_written web-built "$work/want-web-built" "$work/outputs-web-built/build-dispatch-build-receipt"
snapshot_written web-built "$work/web-out" "$work/outputs-web-built/build-dispatch-build-receipt"
printf 'PASS: a fresh web-only build snapshots exactly the immediate JavaScript files with unchanged bytes\n'
printf 'PASS: a --web-only build receipt lists only the digests of web/index.html and its entry chunk\n'

mkdir "$work/outputs-web-held"
run web-held - --commit HEAD --web-only --out "$out" --receipt "$work/outputs-web-held/build-dispatch-build-receipt"
[[ "$status" -eq 0 ]] || fail "the --web-only run on a directory that holds a full build exited $status" web-held
want "$work/want-web-held" "$out" "$out already holds the build of $sha. It stays as it is." "${web_parts[@]}"
receipt_written web-held "$work/want-web-held" "$work/outputs-web-held/build-dispatch-build-receipt"
cmp -s "$work/want-web-held" "$work/web-held.err" ||
  fail "the --web-only run on a directory that holds a full build printed more or less than its receipt" web-held
snapshot_written web-held "$out" "$work/outputs-web-held/build-dispatch-build-receipt"
printf 'PASS: a web-only request on a held full build snapshots exactly the immediate JavaScript files with unchanged bytes\n'
printf 'PASS: a --web-only run on a directory that holds a full build lists only the digests of web/index.html and its entry chunk\n'

# --- A full build from --archive reads the commit's tree from a tar (git archive's output), with
# no repository and no git on PATH: a pinned commit fetched alone (dispatch_release_source). It
# needs neither the floor release nor this checkout's history. Without --archive, the same commit
# is refused as no commit of this checkout. ---
local -r other="$work/other.git"
git clone -q --bare "$fx" "$other"
git -C "$other" tag -d legion-envoy-v30.11.0 >/dev/null
git clone -q "$other" "$work/other-work"
git -C "$work/other-work" -c user.name=fixture -c user.email=fixture@example.invalid \
  commit -q --allow-empty -m "a commit this checkout lacks"
git -C "$work/other-work" push -q origin HEAD:refs/heads/pinned
local other_sha
other_sha="$(git -C "$work/other-work" rev-parse HEAD)"
readonly other_sha
git -C "$other" archive --format=tar "$other_sha" > "$work/source.tar"
mkdir "$work/outputs-archived"
run archive-built - --commit "$other_sha" --archive "$work/source.tar" --out "$work/archive-out" \
  --receipt "$work/outputs-archived/build-dispatch-build-receipt"
[[ "$status" -eq 0 && "$(<"$work/archive-out/COMMIT")" == "$other_sha" ]] ||
  fail "the full build from --archive exited $status, or wrote no COMMIT $other_sha" archive-built
want "$work/want-archive-built" "$work/archive-out" "built $other_sha ($other_sha) in $work/archive-out" "${full_parts[@]}"
receipt_written archive-built "$work/want-archive-built" "$work/outputs-archived/build-dispatch-build-receipt"
printf 'PASS: a full build from --archive builds a commit outside this checkout without its floor tag, and lists every part\n'
run repo-unnamed - --commit "$other_sha" --out "$work/repo-unnamed-out"
[[ "$status" -eq 1 ]] && grep -q "^build-dispatch-build: $other_sha is not a commit of " "$work/repo-unnamed.err" ||
  fail "the same commit without --archive exited $status without naming it as no commit of this checkout" repo-unnamed
printf 'PASS: without --archive, a commit outside this checkout is refused\n'

# --- --node-modules extracts the caller's install into the archive and runs no bun install: a
# stand-in bun that refuses install and finds the install's marker from the contracts' codegen. ---
mkdir -p "$work/bin-installed" "$work/install/node_modules"
printf 'the install\n' >"$work/install/node_modules/marker"
tar -cf "$work/install.tar" -C "$work/install" node_modules
cat >"$work/bin-installed/bun" <<EOF
#!/usr/bin/env bash
case "\$*" in
install*) echo "stand-in bun: --node-modules gave the install, so no bun install runs" >&2; exit 3 ;;
'run gen:go') [[ -f ../../node_modules/marker ]] || { echo "stand-in bun: no node_modules/marker in the archive" >&2; exit 3; } ;;
esac
exec "$bin/bun" "\$@"
EOF
chmod +x "$work/bin-installed/bun"
# installed <name> <argument>...: run's call with the refusing stand-in bun first on PATH.
installed() {
  local name=$1
  shift
  mkdir -p "$work/cwd/$name"
  status=0
  (cd "$work/cwd/$name" && env "PATH=$work/bin-installed:$bin:$PATH" "RECEIPT_TEST_BUN=$bun" bash "$fx/packages/envoy/scripts/build-dispatch-build.sh" "$@") \
    >"$work/$name.out" 2>"$work/$name.err" || status=$?
}
installed installed --commit "$other_sha" --archive "$work/source.tar" --node-modules "$work/install.tar" --out "$work/installed-out"
[[ "$status" -eq 0 && "$(<"$work/installed-out/COMMIT")" == "$other_sha" ]] ||
  fail "the build with --node-modules exited $status, or wrote no COMMIT $other_sha" installed
installed not-installed --commit "$other_sha" --archive "$work/source.tar" --out "$work/not-installed-out"
[[ "$status" -eq 1 ]] && grep -q "^build-dispatch-build: bun install --frozen-lockfile --ignore-scripts failed" "$work/not-installed.err" ||
  fail "without --node-modules the refusing stand-in's install exited $status without failing the run" not-installed
printf 'PASS: --node-modules extracts the given install and runs no bun install; without it the build installs\n'

# --- --archive needs no git at all: the same build with a PATH that holds none. ---
mkdir -p "$work/nogit-bin"
ln -sf "$bin/bun" "$work/nogit-bin/bun"
ln -sf "$bin/go" "$work/nogit-bin/go"
for c in tar sha256sum bash sed grep find cp mkdir rm readlink printf cat ls env dirname basename chmod; do
  p=$(command -v "$c") && ln -sf "$p" "$work/nogit-bin/$c"
done
nogit() {
  local name=$1
  shift
  mkdir -p "$work/cwd/$name"
  status=0
  (cd "$work/cwd/$name" && env -i "PATH=$work/nogit-bin" "RECEIPT_TEST_BUN=$bun" bash "$fx/packages/envoy/scripts/build-dispatch-build.sh" "$@") \
    >"$work/$name.out" 2>"$work/$name.err" || status=$?
}
nogit archived --commit "$other_sha" --archive "$work/source.tar" --node-modules "$work/install.tar" --out "$work/archived-out"
[[ "$status" -eq 0 && "$(<"$work/archived-out/COMMIT")" == "$other_sha" ]] ||
  fail "the build from --archive with no git exited $status, or wrote no COMMIT $other_sha" archived
! [ -e "$work/nogit-bin/git" ] || fail "the no-git PATH holds git" archived
printf 'PASS: --archive builds the commit from a tar with no git on PATH\n'

# --- A web/index.html that does not name exactly one entry chunk fails the run. ---
# page_refused <name> <page>: a run on $work/<name>, a copy of the full build whose web/index.html
# holds <page>, fails naming that file, prints no line of a receipt and writes no receipt file.
page_refused() {
  local name=$1 dir=$work/$1
  cp -Rp -- "$out" "$dir"
  printf '%s\n' "$2" >"$dir/web/index.html"
  mkdir "$work/outputs-$name"
  run "$name" - --commit HEAD --out "$dir" --receipt "$work/outputs-$name/build-dispatch-build-receipt"
  [[ "$status" -ne 0 ]] || fail "the run exited 0" "$name"
  grep -qF -- "$dir/web/index.html" "$work/$name.err" || fail "the run does not name $dir/web/index.html" "$name"
  ! printed_receipt "$name" || fail "the run printed a line of a receipt" "$name"
  [[ -z "$(ls -A -- "$work/outputs-$name")" ]] || fail "the run wrote a receipt file" "$name"
}
# The page as it is before Vite builds it: its module script carries no crossorigin.
page_refused entry-none $'<!doctype html>\n<script type="module" src="/assets/index-fixture.js"></script>'
printf 'PASS: a web/index.html that names no entry chunk fails the run, which prints and writes no receipt\n'
page_refused entry-two $'<!doctype html>\n<script type="module" crossorigin src="/assets/index-fixture.js"></script>\n<script type="module" crossorigin src="/assets/vendor-fixture.js"></script>'
printf 'PASS: a web/index.html that names two entry chunks fails the run, which prints and writes no receipt\n'
page_refused entry-nested $'<!doctype html>\n<script type="module" crossorigin src="/assets/sub/x.js"></script>'
printf 'PASS: an entry outside the immediate assets directory fails without writing or printing a receipt\n'

# --- A --receipt with no value is a usage error, and so is --receipt '', which a caller's unset
# variable gives: the run exits 2 before it makes <dir>. ---
# usage_refused <name> <what>: the run <name> exited 2 with the usage and printed no line of its
# own, so no receipt, and it created neither <dir> nor a file in its working directory.
usage_refused() {
  [[ "$status" -eq 2 && "$(head -n 1 -- "$work/$1.err")" == 'usage: '* ]] || fail "$2 exited $status without the usage" "$1"
  ! grep -qE '^build-dispatch-build: |^[0-9a-f]{64}  ' "$work/$1.err" || fail "$2 printed a note or a receipt line" "$1"
  [[ ! -e "$work/usage-out" && -z "$(ls -A -- "$work/cwd/$1")" ]] || fail "$2 created <dir> or a file in its working directory" "$1"
}
run receipt-missing - --commit HEAD --out "$work/usage-out" --receipt
usage_refused receipt-missing "a --receipt with no value"
printf 'PASS: a --receipt with no value exits 2 with the usage, printing no receipt and creating no file\n'
run receipt-empty - --commit HEAD --out "$work/usage-out" --receipt ''
usage_refused receipt-empty "--receipt ''"
printf "PASS: --receipt '' exits 2 with the usage, printing no receipt and creating no file\n"
run repo-resolve - --commit "$other_sha" --repo "$other" --resolve
usage_refused repo-resolve "--repo with --resolve"
printf 'PASS: --repo with --resolve exits 2 with the usage: a commit outside this checkout has no history to resolve against\n'
run repo-full - --commit "$other_sha" --repo "$other" --out "$work/repo-full-out"
usage_refused repo-full "--repo without --web-only"
printf 'PASS: --repo without --web-only exits 2 with the usage: a full build of a commit outside this checkout goes through --archive\n'
run archive-and-repo - --commit "$other_sha" --archive "$work/source.tar" --repo "$other" --out "$work/aar-out"
usage_refused archive-and-repo "--archive with --repo"
printf 'PASS: --archive with --repo exits 2 with the usage\n'
}

check_receipts "$work/legacy"
printf '{"scripts":{"contracts":"bun scripts/contracts.ts"}}\n' >"$fx/package.json"
fixture_git add package.json
fixture_git commit -q -m 'registered contract generation'
check_receipts "$work/registered"
