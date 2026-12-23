# shellcheck shell=bash disable=SC2154 # role_proof_root and role_proof_refuse are the caller's
# The roles-v-architecture check of scripts/e2e/envoy-role-proof.sh: RoleChangeArchitectureCoverage
# over one committed range, and the existing architecture-check at its head.
# envoy-role-proof.sh sources this file after it sets role_proof_root, the checkout this script
# is in, and defines role_proof_refuse, which prints one refusal line and exits 2.
#
# role_proof_architecture --base <commit> --head <commit> --out <directory> [--base-cache <directory>]
#
# resolves both commits in this checkout's history and reads only what they hold: the diff of the
# range (git diff -z --name-status -M -l0, NUL-delimited, both ends of each rename kept), and the
# head's and the base's whole trees, each taken with `git archive` into a `mktemp -d` directory
# under ${TMPDIR:-/tmp} that the run removes on exit.
# The working tree is never read and nothing is checked out. It runs the head's own
# architecture-check, builds the inventory program from this directory's Go files (the standard
# library alone, as a module of its own) with the Go toolchain go picks in the head tree, or the
# newer one a module of the head asks for, and runs it with that toolchain, which writes
# <out>/architecture.json and prints each finding. Every
# command leaves <out>/logs/<step>.out, .err and .exit, and <out>/run-times.txt holds how long
# each took. With --base-cache, the base's evidence of each test a run reads is kept in that
# directory, one file for each base tree, inventory program and forced-order-prepare.sh that the
# base's odatrace build runs, and a later run on a base with the same tree reads only the tests no
# earlier run read there.
#
# Exit 0: every row passed. Exit 1: a row failed, and each finding is printed. Exit 2: refused or
# could not run, with one line that names the input or the step and its log.

role_proof_work=''
role_proof_out=''

# role_proof_cleanup removes the run's scratch directory.
role_proof_cleanup() {
  if [ -n "$role_proof_work" ]; then
    rm -rf "$role_proof_work"
  fi
}

# role_proof_setup_failed prints why a step the run needs failed, and exits 2.
role_proof_setup_failed() {
  printf 'envoy-role-proof: roles-v-architecture could not run: %s\n' "$*" >&2
  exit 2
}

# role_proof_logged runs one command with its standard output, standard error and exit status in
# <out>/logs/<name>.out, .err and .exit, adds its time to <out>/run-times.txt, and returns its
# status.
role_proof_logged() {
  local name=$1 started rc=0
  shift
  started=$(date +%s)
  if [ "$name" = inventory ]; then
    local stream stream_fd stream_rc=0
    exec {stream_fd}> >(tee "$role_proof_out/logs/$name.err" >&2)
    stream=$!
    "$@" >"$role_proof_out/logs/$name.out" 2>&"$stream_fd" || rc=$?
    exec {stream_fd}>&-
    wait "$stream" || stream_rc=$?
    [ "$rc" -ne 0 ] || rc=$stream_rc
  else
    "$@" >"$role_proof_out/logs/$name.out" 2>"$role_proof_out/logs/$name.err" || rc=$?
  fi
  printf '%s\n' "$rc" >"$role_proof_out/logs/$name.exit"
  printf '%s\t%ss\texit %s\n' "$name" "$(($(date +%s) - started))" "$rc" >>"$role_proof_out/run-times.txt"
  return "$rc"
}

# role_proof_open_out DIRECTORY makes DIRECTORY, which must be new or empty, the command's
# role_proof_out, with logs/ and run-times.txt.
role_proof_open_out() {
  if [ -e "$1" ] && [ -n "$(ls -A "$1" 2>/dev/null || echo unreadable)" ]; then
    role_proof_refuse "--out '$1' is no empty directory: name a new or empty one, so no file of an earlier run is read as this run's"
  fi
  mkdir -p "$1/logs" 2>/dev/null || role_proof_refuse "--out '$1' cannot be made"
  role_proof_out=$(cd "$1" && pwd)
  : 2>/dev/null >"$role_proof_out/run-times.txt" || role_proof_refuse "--out '$1' cannot be written"
}

role_proof_architecture() {
  local base_ref='' head_ref='' out_arg='' cache_arg=''
  while [ $# -gt 0 ]; do
    case "$1" in
      --base | --head | --out | --base-cache)
        [ $# -ge 2 ] || role_proof_refuse "$1 takes a value"
        case "$1" in
          --base) base_ref=$2 ;;
          --head) head_ref=$2 ;;
          --out) out_arg=$2 ;;
          --base-cache) cache_arg=$2 ;;
        esac
        shift 2
        ;;
      --base=*)
        base_ref=${1#--base=}
        shift
        ;;
      --head=*)
        head_ref=${1#--head=}
        shift
        ;;
      --out=*)
        out_arg=${1#--out=}
        shift
        ;;
      --base-cache=*)
        cache_arg=${1#--base-cache=}
        shift
        ;;
      *) role_proof_refuse "roles-v-architecture takes --base, --head, --out and --base-cache, not '$1'" ;;
    esac
  done
  [ -n "$base_ref" ] || role_proof_refuse "roles-v-architecture needs --base: the commit the range starts from, the one the head's change was made on (for a branch of main, its merge base with main)"
  [ -n "$head_ref" ] || role_proof_refuse "roles-v-architecture needs --head: the commit the range ends at, the pull request's head"
  [ -n "$out_arg" ] || role_proof_refuse "roles-v-architecture needs --out: the directory architecture.json and logs/ go to"
  local tool
  for tool in git go tar tee date find grep awk sort tail; do
    command -v "$tool" >/dev/null || role_proof_refuse "$tool is not on PATH, and roles-v-architecture needs it"
  done

  local base head
  base=$(git -C "$role_proof_root" rev-parse --verify --quiet "$base_ref^{commit}") ||
    role_proof_refuse "--base '$base_ref' names no commit the clone at $role_proof_root can read (a shallow clone holds none but its head)"
  head=$(git -C "$role_proof_root" rev-parse --verify --quiet "$head_ref^{commit}") ||
    role_proof_refuse "--head '$head_ref' names no commit the clone at $role_proof_root can read (a shallow clone holds none but its head)"
  [ "$base" != "$head" ] || role_proof_refuse "--base and --head both name $head: the range changes nothing"

  role_proof_open_out "$out_arg"
  local -a cache=()
  if [ -n "$cache_arg" ]; then
    mkdir -p "$cache_arg" 2>/dev/null || role_proof_refuse "--base-cache '$cache_arg' cannot be made"
    cache=(-base-cache "$(cd "$cache_arg" && pwd)")
  fi

  role_proof_work=$(mktemp -d "${TMPDIR:-/tmp}/envoy-role-proof.XXXXXXXX" 2>/dev/null) ||
    role_proof_setup_failed "mktemp could not make a scratch directory under ${TMPDIR:-/tmp}"
  trap role_proof_cleanup EXIT
  mkdir -p "$role_proof_work/head" "$role_proof_work/base" "$role_proof_work/src" "$role_proof_work/bin" 2>/dev/null ||
    role_proof_setup_failed "the scratch directories under $role_proof_work could not be made"
  printf 'roles-v-architecture: base %s, head %s, out %s\n' "$base" "$head" "$role_proof_out"

  # The committed range alone: rename detection with no limit, so a large range keeps its renames.
  role_proof_logged git-diff git -C "$role_proof_root" diff -z --no-ext-diff --name-status -M -l0 "$base" "$head" ||
    role_proof_refuse "git diff of $base..$head failed (logs/git-diff.err): the clone cannot read both trees"
  [ -s "$role_proof_out/logs/git-diff.out" ] || role_proof_refuse "the range $base..$head changes no path"

  role_proof_logged git-archive-head git -C "$role_proof_root" archive --format=tar -o "$role_proof_work/head.tar" "$head" ||
    role_proof_refuse "--head $head: git archive failed (logs/git-archive-head.err), so the clone cannot read its tree"
  role_proof_logged tar-head tar -x -f "$role_proof_work/head.tar" -C "$role_proof_work/head" ||
    role_proof_setup_failed "the head's archive did not unpack (logs/tar-head.err)"
  rm -f "$role_proof_work/head.tar"

  # The base's notes map each deleted path and each rename's old end, its versions of the changed
  # Go and TypeScript files tell which edges and functions the change added or altered, and its
  # tests are what the boundary and clock rows compare the head's evidence with.
  role_proof_logged git-archive-base git -C "$role_proof_root" archive --format=tar -o "$role_proof_work/base.tar" "$base" ||
    role_proof_refuse "--base $base: git archive failed (logs/git-archive-base.err), so the clone cannot read its tree"
  role_proof_logged tar-base tar -x -f "$role_proof_work/base.tar" -C "$role_proof_work/base" ||
    role_proof_setup_failed "the base's archive did not unpack (logs/tar-base.err)"
  rm -f "$role_proof_work/base.tar"
  # The base's root tree id: the inventory records it as the tree each module's base was read
  # from, and keys --base-cache by it.
  role_proof_logged base-tree git -C "$role_proof_root" rev-parse --verify "$base^{tree}" ||
    role_proof_refuse "--base $base: git rev-parse of its tree failed (logs/base-tree.err)"

  # The schema row is the existing checker's answer at the head, run from the head's own module
  # through the head's own go.work; its exit status is the row's evidence, so a failure is kept.
  local checker_exit=0
  role_proof_logged architecture-check env -u GOWORK go -C "$role_proof_work/head/packages/envoy" run ./cmd/architecture-check ../../.dispatch/architecture ||
    checker_exit=$?

  local -a sources=()
  local file
  for file in "$role_proof_root"/scripts/e2e/lib/role-proof/*.go; do
    [ -e "$file" ] || continue
    cp "$file" "$role_proof_work/src/" 2>/dev/null || role_proof_setup_failed "$file could not be copied to $role_proof_work/src"
    sources+=("./${file##*/}")
  done
  [ "${#sources[@]}" -gt 0 ] || role_proof_setup_failed "no Go file of the inventory is in $role_proof_root/scripts/e2e/lib/role-proof"
  printf 'module roleproofinventory\n\ngo 1.23\n' 2>/dev/null >"$role_proof_work/src/go.mod" ||
    role_proof_setup_failed "the inventory's go.mod could not be written in $role_proof_work/src"
  # The inventory type-checks the head's packages against the export data the head's go list
  # writes, which only the toolchain that wrote it reads, so one toolchain builds the program and
  # runs every go list: the one go picks in the head tree, or a newer one that a module asks for.
  role_proof_logged head-go-version env -u GOWORK go -C "$role_proof_work/head" env GOVERSION ||
    role_proof_setup_failed "go env GOVERSION in the head tree failed (logs/head-go-version.err)"
  local head_go
  head_go=$(cat "$role_proof_out/logs/head-go-version.out")
  case $head_go in
    go1.*) ;;
    *) role_proof_setup_failed "go env GOVERSION in the head tree gave '$head_go', no Go release (logs/head-go-version.out)" ;;
  esac
  # go list refuses a module whose go line asks for a newer Go than the toolchain it runs on, so
  # the run takes the newest Go that any module of the head tree asks for: each go.mod outside
  # testdata, as the inventory finds modules. A go line of two numbers names its first release.
  local newest_go mod
  newest_go=$(find "$role_proof_work/head" \( -name .git -o -name .jj -o -name node_modules \) -prune -o -name go.mod -type f -print |
    grep -v '/testdata/' | while IFS= read -r mod; do awk '$1 == "go" && NF >= 2 { print $2 }' "$mod"; done | sort -V | tail -n 1) ||
    role_proof_setup_failed "the go lines of the head tree's modules could not be read"
  case $newest_go in
    '' | 1.*.* | *rc* | *beta*) ;;
    *) newest_go=$newest_go.0 ;;
  esac
  if [ -n "$newest_go" ] && [ "$(printf '%s\n' "${head_go#go}" "$newest_go" | sort -V | tail -n 1)" != "${head_go#go}" ]; then
    head_go=go$newest_go
  fi
  printf 'roles-v-architecture: the head'\''s Go toolchain is %s\n' "$head_go"
  # Named files build whatever their go:build ignore line says, which keeps Gazelle off them. With
  # -trimpath the same sources and toolchain give the same program in any scratch directory, which
  # names the program's files under --base-cache.
  role_proof_logged inventory-build env GOWORK=off GOFLAGS= GOTOOLCHAIN="$head_go" go -C "$role_proof_work/src" build -trimpath -o "$role_proof_work/bin/role-proof-inventory" "${sources[@]}" ||
    role_proof_setup_failed "the inventory program did not build (logs/inventory-build.err)"

  local rc=0
  role_proof_logged inventory env GOTOOLCHAIN="$head_go" "$role_proof_work/bin/role-proof-inventory" \
    -base "$base" -head "$head" \
    -head-tree "$role_proof_work/head" -base-tree "$role_proof_work/base" \
    -base-tree-id "$(cat "$role_proof_out/logs/base-tree.out")" \
    -diff "$role_proof_out/logs/git-diff.out" \
    -checker-exit "$checker_exit" \
    -checker-stdout "$role_proof_out/logs/architecture-check.out" \
    -checker-stderr "$role_proof_out/logs/architecture-check.err" \
    -out "$role_proof_out" "${cache[@]}" || rc=$?
  cat "$role_proof_out/logs/inventory.out"
  case $rc in
    0) printf 'roles-v-architecture: PASS (%s/architecture.json)\n' "$role_proof_out" ;;
    1) printf 'roles-v-architecture: FAIL (%s/architecture.json)\n' "$role_proof_out" ;;
    *)
      sed 's/^/  /' "$role_proof_out/logs/inventory.err" >&2
      role_proof_setup_failed "the inventory program exited $rc (logs/inventory.err)"
      ;;
  esac
  return "$rc"
}
