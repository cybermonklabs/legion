#!/usr/bin/env bash
# packages/envoy/scripts/forced-order-prepare.sh [-C <module dir>] [-server 2.15.4|2.10.29] -out <directory>
#
# Prepares the build forced-order.sh runs its tests in, and nothing else: it copies nats-server's
# module at that version out of the module cache, applies
# packages/envoy/internal/testnats/testdata/hooked/v<server>/server.patch to the copy, adds the
# shared testdata/hooked/zz_measure.go and that version's zz_measure_write.go to its server
# package, and writes a copy of the module's workspace file (go.work), with absolute `use` paths,
# or, for a module with no workspace, of its go.mod and go.sum, with a replace directive that
# points nats-server at the hooked copy. Its defaults and refusals are forced-order.sh's, and that
# script's header says why each is so. It needs go, jq and patch(1).
#
#   -C <module dir>  the Go module whose build it prepares, as `go -C` takes it (relative to the
#                    caller's directory); packages/envoy by default.
#   -server <v>      the nats-server to hook; by default the version the module's build links. A
#                    version testdata/hooked has no directory for is refused, and so is an empty
#                    one, so a step written `-server "$V"` with V unset does not hook the default.
#   -out <dir>       a new or empty directory, made when it is absent. Everything prepared lives
#                    under it, and it stays after the script exits.
#
# It writes two files in <out>. go.env holds one NAME=value per line: the environment a go command
# needs to build in the prepared tree. go.flags holds one go flag per line, or none, and never
# -tags or -race. A go command builds in the tree from the module's directory, with each line of
# go.env added to its environment and the lines of go.flags before its own flags, such as `go list
# <go.flags> -tags odatrace`. The script exits 0 once the tree is ready. A refusal prints one line
# and exits 2; any other non-zero exit is a command of its own that failed.
# forced-order.sh sources this file and runs its two steps, prepare_resolve and prepare_tree, with
# its own die, and refuses a -drop between them, so its runs build in the tree this script makes.

hooked="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/internal/testnats/testdata/hooked"
nats_server='github.com/nats-io/nats-server/v2'

# prepare_resolve <out>: run in module's directory, with server the version asked for, or empty for
# the one the build links. Copies the workspace file, or go.mod and go.sum, into <out> (a
# workspace file beside the workspace when forced-order.sh's output is set), and sets server,
# patch_dir, build, in_workspace, workfile, go_env and go_flags. None of its refusals needs
# nats-server's source, so a caller can refuse its own arguments after it, before prepare_tree
# fetches anything.
prepare_resolve() {
  local out=$1 workspace workspace_dir use path_replaces listed linked
  local -a uses=()
  command -v patch >/dev/null || die "patch(1) is not installed, and the hooks are a patch"
  command -v jq >/dev/null || die "jq is not installed, and the script reads go's JSON with it"
  [ -f go.mod ] || die "$module holds no go.mod"

  # The workspace and its `use` paths, decoded from go's own JSON and made absolute. A module under
  # a workspace that does not use it, or a workspace that replaces a module with a directory (whose
  # relative path would mean something else in the copy), is refused: either would build with other
  # module versions than CI's build of the module. A replace with a module version (the root
  # go.work's gorilla/websocket hold) names the same module wherever the copy is, so it is copied.
  workspace="$(go env GOWORK)"
  in_workspace=""
  if [ -n "$workspace" ] && [ "$workspace" != off ]; then
    workspace_dir="$(dirname "$workspace")"
    go work edit -json "$workspace" >"$out/workspace.json" || die "go work edit -json could not read $workspace"
    jq -j '.Use[].DiskPath + "\u0000"' "$out/workspace.json" >"$out/uses" ||
      die "jq could not read the use paths of $workspace"
    while IFS= read -r -d '' use; do
      uses+=("$use")
      [ "$(cd "$workspace_dir" && cd "$use" && pwd)" != "$module" ] || in_workspace=1
    done <"$out/uses"
    [ -n "$in_workspace" ] || die "$workspace names no use path that is $module"
    path_replaces="$(jq '[(.Replace // [])[] | select(.New.Version == null)] | length' "$out/workspace.json")" ||
      die "jq could not read the replaces of $workspace"
    [ "$path_replaces" = 0 ] ||
      die "$workspace replaces $path_replaces module(s) with a directory, which the copy of it cannot carry"
  fi

  # The copy every go command of the build reads and may write in place of the repository's own
  # files: a copy of the workspace file, or of the module's go.mod and go.sum. Even reading the
  # linked version can record checksums (a go.mod moved to a version whose checksums go.work.sum
  # lacks), so that read goes to the copy too.
  workfile=""
  if [ -n "$in_workspace" ]; then
    if [ -n "${output:-}" ]; then
      # A build action (forced-order.sh -compile) owns this source tree. The copy stays beside the
      # workspace, with its use paths as written, so Go does not rebase them through the build
      # sandbox's temporary directories; forced-order.sh removes it when it exits.
      workfile="$(mktemp "$workspace_dir/.forced-order.XXXXXX.work")"
      cp "$workspace" "$workfile"
      [ ! -f "$workspace.sum" ] || cp "$workspace.sum" "$workfile.sum"
    else
      workfile="$out/go.work"
      cp "$workspace" "$workfile"
      [ ! -f "$workspace.sum" ] || cp "$workspace.sum" "$workfile.sum"
      for use in "${uses[@]}"; do
        go work edit -dropuse="$use" -use="$(cd "$workspace_dir" && cd "$use" && pwd)" "$workfile"
      done
    fi
    go_env=("GOWORK=$workfile")
    go_flags=()
    build="a copy of $workspace"
  else
    cp go.mod "$out/go.mod"
    [ ! -f go.sum ] || cp go.sum "$out/go.sum"
    go_env=(GOWORK=off)
    go_flags=(-modfile="$out/go.mod" -mod=mod)
    build="a copy of $module/go.mod, with no workspace"
  fi
  # The version the build requires, and the module that replaces it, if any: for a replaced module
  # go list's .Version is the requirement, not what the build links, and the hooked copy's replace
  # below would take the replacement's place, so a module that replaces nats-server is refused.
  listed="$(env "${go_env[@]}" go list ${go_flags[@]+"${go_flags[@]}"} -m \
    -f '{{.Version}}{{with .Replace}} {{.Path}}{{with .Version}}@{{.}}{{end}}{{end}}' "$nats_server")" ||
    die "go list could not read the nats-server version $build links"
  linked="${listed%% *}"
  [ "$listed" = "$linked" ] ||
    die "$module's build replaces $nats_server with ${listed#* }: the hooks patch an upstream release, and the hooked copy would replace the replacement, so a replaced nats-server is refused"
  [ -n "$server" ] || server="${linked#v}"
  patch_dir="$hooked/v$server"
  [ -f "$patch_dir/server.patch" ] && [ -f "$patch_dir/zz_measure_write.go" ] ||
    die "no hooks for nats-server $server: $patch_dir holds no server.patch and zz_measure_write.go"
}

# prepare_tree <out>: after prepare_resolve, in the same directory. Copies nats-server's tree into
# <out>/nats-server, patches it, points the copied workspace file or go.mod at it, sets copy, and
# writes <out>/go.env and <out>/go.flags last.
prepare_tree() {
  local out=$1 source_dir
  # nats-server's tree, read where the module cache extracted it: `go list -m -json` names that
  # directory and fetches nothing. `go mod download` fetches the module's zip whenever the cache
  # holds none (cmd/go/internal/modcmd/download.go calls DownloadZip), and the CI caches are saved
  # without their zips (.github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips), so it
  # would fetch the zip on every run. It is the fallback, for a version no cache holds (-server
  # 2.10.29, which no build links). Both run with no workspace in <out>/lookup,
  # a module of its own that requires nothing: go mod download writes the go.mod of the module it
  # runs in, so wherever <out> is, no other module's go.mod or go.sum is written.
  mkdir "$out/lookup"
  printf 'module lookup\n' >"$out/lookup/go.mod"
  source_dir="$(cd "$out/lookup" && GOWORK=off go list -m -json "$nats_server@v$server" 2>/dev/null | jq -r '.Dir // empty')" ||
    source_dir=""
  if [ -z "$source_dir" ] || [ ! -d "$source_dir" ]; then
    (cd "$out/lookup" && GOWORK=off go mod download -json "$nats_server@v$server") >"$out/download.json" ||
      die "go mod download could not fetch $nats_server@v$server"
    source_dir="$(jq -r '.Dir // empty' "$out/download.json")" || die "jq could not read go mod download's answer"
  fi
  [ -n "$source_dir" ] && [ -d "$source_dir" ] || die "neither go list -m nor go mod download found a source for $nats_server@v$server"
  copy="$out/nats-server"
  cp -R "$source_dir" "$copy"
  chmod -R u+w "$copy"
  grep -qF "VERSION = \"$server\"" "$copy/server/const.go" ||
    die "$source_dir is not nats-server $server: its server/const.go declares another VERSION"
  patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$copy" <"$patch_dir/server.patch" ||
    die "$patch_dir/server.patch does not apply to nats-server v$server's own files"
  # The hooks' declarations, shared by every version, and the version's own state writer.
  cp "$hooked/zz_measure.go" "$copy/server/zz_measure.go"
  cp "$patch_dir/zz_measure_write.go" "$copy/server/zz_measure_write.go"

  if [ -n "$in_workspace" ]; then
    go work edit -replace="$nats_server=$copy" "$workfile"
  else
    go mod edit -replace="$nats_server=$copy" "$out/go.mod"
  fi
  printf '%s\n' "${go_env[@]}" >"$out/go.env"
  # printf with no argument would still print one empty line, which a reader takes for a flag.
  if [ "${#go_flags[@]}" -gt 0 ]; then printf '%s\n' "${go_flags[@]}"; fi >"$out/go.flags"
}

# Sourced, this file ends here: it defines the steps above and runs neither.
[ "${BASH_SOURCE[0]}" = "$0" ] || return 0
set -euo pipefail

die() {
  echo "forced-order-prepare.sh: $*" >&2
  exit 2
}

usage() {
  echo "usage: forced-order-prepare.sh [-C <module dir>] [-server 2.15.4|2.10.29] -out <directory>" >&2
  exit 2
}

module="$(cd "$(dirname "$0")/.." && pwd)"
server=""
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    -C)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-C '' names no module directory"
      module="$(cd "$2" && pwd)" || die "no module directory $2"
      shift 2
      ;;
    -server)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-server '' names no version: give 2.15.4 or 2.10.29, or leave -server out for the version the build links"
      server="$2"
      shift 2
      ;;
    -out)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-out '' names no directory"
      out="$2"
      shift 2
      ;;
    -h | --help) usage ;;
    *)
      echo "forced-order-prepare.sh: unknown argument $1" >&2
      usage
      ;;
  esac
done
[ -n "$out" ] || usage
mkdir -p -- "$out" 2>/dev/null || die "-out $out is no directory, and none can be made there"
out="$(cd "$out" && pwd)"
# Files of an earlier preparation would mix with this one's: cp -R into an existing nats-server
# copies the tree into a directory inside it.
[ -z "$(find "$out" -mindepth 1 -print -quit)" ] || die "-out $out is not empty: give a new or empty directory"

cd "$module" || die "could not enter $module"
prepare_resolve "$out"
prepare_tree "$out"
echo "forced-order-prepare.sh: nats-server v$server, hooked by $patch_dir, for $module, built in $build; go.env and go.flags are in $out" >&2
