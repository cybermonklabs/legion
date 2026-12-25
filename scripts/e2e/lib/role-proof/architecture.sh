# shellcheck shell=bash disable=SC2154 # role_proof_root and role_proof_refuse are the caller's

role_proof_work=''
role_proof_out=''

role_proof_cleanup() {
  if [ -n "$role_proof_work" ]; then
    rm -rf "$role_proof_work"
  fi
}

role_proof_setup_failed() {
  printf 'envoy-role-proof: roles-v-architecture could not run: %s\n' "$*" >&2
  exit 2
}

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

# role_proof_in_dir DIR COMMAND... runs COMMAND with DIR as its working directory.
role_proof_in_dir() {
  local dir=$1
  shift
  (cd "$dir" && exec "$@")
}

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

  role_proof_logged git-diff git -C "$role_proof_root" diff -z --no-ext-diff --name-status -M -l0 "$base" "$head" ||
    role_proof_refuse "git diff of $base..$head failed (logs/git-diff.err): the clone cannot read both trees"
  [ -s "$role_proof_out/logs/git-diff.out" ] || role_proof_refuse "the range $base..$head changes no path"

  role_proof_logged git-archive-head git -C "$role_proof_root" archive --format=tar -o "$role_proof_work/head.tar" "$head" ||
    role_proof_refuse "--head $head: git archive failed (logs/git-archive-head.err), so the clone cannot read its tree"
  role_proof_logged tar-head tar -x -f "$role_proof_work/head.tar" -C "$role_proof_work/head" ||
    role_proof_setup_failed "the head's archive did not unpack (logs/tar-head.err)"
  rm -f "$role_proof_work/head.tar"

  role_proof_logged git-archive-base git -C "$role_proof_root" archive --format=tar -o "$role_proof_work/base.tar" "$base" ||
    role_proof_refuse "--base $base: git archive failed (logs/git-archive-base.err), so the clone cannot read its tree"
  role_proof_logged tar-base tar -x -f "$role_proof_work/base.tar" -C "$role_proof_work/base" ||
    role_proof_setup_failed "the base's archive did not unpack (logs/tar-base.err)"
  rm -f "$role_proof_work/base.tar"
  role_proof_logged base-tree git -C "$role_proof_root" rev-parse --verify "$base^{tree}" ||
    role_proof_refuse "--base $base: git rev-parse of its tree failed (logs/base-tree.err)"

  role_proof_logged architecture-check-build env -u GOWORK go -C "$role_proof_work/head/packages/envoy" build -buildvcs=false -o "$role_proof_work/bin/architecture-check" ./cmd/architecture-check ||
    role_proof_setup_failed "the head's architecture-check did not build (logs/architecture-check-build.err)"
  local checker_exit=0
  role_proof_logged architecture-check role_proof_in_dir "$role_proof_work/head/packages/envoy" "$role_proof_work/bin/architecture-check" ../../.dispatch/architecture ||
    checker_exit=$?

  local side model=""
  if [ -d "$role_proof_work/head/.dispatch/architecture" ] || [ -d "$role_proof_work/base/.dispatch/architecture" ]; then
    model="$role_proof_work/head/packages/envoy/role-proof-notes-model"
    mkdir -p "$model" 2>/dev/null && cp "$role_proof_root/scripts/e2e/lib/role-proof/notes-model.go.txt" "$model/main.go" 2>/dev/null ||
      role_proof_setup_failed "notes-model.go.txt could not be copied into the head's packages/envoy"
    role_proof_logged notes-model-build env -u GOWORK go -C "$role_proof_work/head/packages/envoy" build -buildvcs=false -o "$role_proof_work/bin/notes-model" ./role-proof-notes-model ||
      role_proof_setup_failed "the notes reader did not build against the head's packages/envoy (logs/notes-model-build.err)"
    rm -rf "$model"
  fi
  for side in head base; do
    if [ -n "$model" ]; then
      role_proof_logged "notes-model-$side" "$role_proof_work/bin/notes-model" "$role_proof_work/$side/.dispatch/architecture" "$role_proof_out/logs/notes-$side.json" ||
        role_proof_setup_failed "the notes reader did not read the $side's notes (logs/notes-model-$side.err)"
    else
      printf '{"missing":true,"problems":[],"components":[]}\n' >"$role_proof_out/logs/notes-$side.json" ||
        role_proof_setup_failed "logs/notes-$side.json could not be written"
    fi
  done

  local -a sources=()
  local file
  for file in "$role_proof_root"/scripts/e2e/lib/role-proof/*.go; do
    [ -e "$file" ] || continue
    cp "$file" "$role_proof_work/src/" 2>/dev/null || role_proof_setup_failed "$file could not be copied to $role_proof_work/src"
    sources+=("./${file##*/}")
  done
  [ "${#sources[@]}" -gt 0 ] || role_proof_setup_failed "no Go file of the inventory is in $role_proof_root/scripts/e2e/lib/role-proof"
  cp "$role_proof_root/scripts/e2e/lib/role-proof/go.mod.txt" "$role_proof_work/src/go.mod" 2>/dev/null ||
    role_proof_setup_failed "the inventory's go.mod could not be copied to $role_proof_work/src"
  cp "$role_proof_root/scripts/e2e/lib/role-proof/go.sum.txt" "$role_proof_work/src/go.sum" 2>/dev/null ||
    role_proof_setup_failed "the inventory's go.sum could not be copied to $role_proof_work/src"
  role_proof_logged head-go-version env -u GOWORK go -C "$role_proof_work/head" env GOVERSION ||
    role_proof_setup_failed "go env GOVERSION in the head tree failed (logs/head-go-version.err)"
  local head_go
  head_go=$(cat "$role_proof_out/logs/head-go-version.out")
  case $head_go in
    go1.*) ;;
    *) role_proof_setup_failed "go env GOVERSION in the head tree gave '$head_go', no Go release (logs/head-go-version.out)" ;;
  esac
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
  role_proof_logged inventory-download env GOWORK=off GOFLAGS= GOTOOLCHAIN="$head_go" go -C "$role_proof_work/src" mod download golang.org/x/tools ||
    role_proof_setup_failed "the inventory's module golang.org/x/tools did not download (logs/inventory-download.err)"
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
    -head-notes "$role_proof_out/logs/notes-head.json" -base-notes "$role_proof_out/logs/notes-base.json" \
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
