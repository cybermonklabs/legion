#!/usr/bin/env bash

hooked="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/internal/testnats/testdata/hooked"
nats_server='github.com/nats-io/nats-server/v2'

prepare_resolve() {
  local out=$1 workspace workspace_dir use path_replaces listed linked
  local -a uses=()
  command -v patch >/dev/null || die "patch(1) is not installed, and the hooks are a patch"
  command -v jq >/dev/null || die "jq is not installed, and the script reads go's JSON with it"
  [ -f go.mod ] || die "$module holds no go.mod"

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

  workfile=""
  if [ -n "$in_workspace" ]; then
    workfile="$out/go.work"
    # A build action's source tree is read-only, and go work edit exits 0 when it cannot write its file.
    install -m 644 "$workspace" "$workfile"
    [ ! -f "$workspace.sum" ] || install -m 644 "$workspace.sum" "$workfile.sum"
    for use in "${uses[@]}"; do
      go work edit -dropuse="$use" -use="$(cd "$workspace_dir" && cd "$use" && pwd)" "$workfile"
    done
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
  listed="$(env "${go_env[@]}" go list ${go_flags[@]+"${go_flags[@]}"} -m \
    -f '{{.Version}}{{with .Replace}} {{.Path}}{{with .Version}}@{{.}}{{end}}{{end}}' "$nats_server")" ||
    die "go list could not read the nats-server version $build links"
  linked="${listed%% *}"
  [ "$listed" = "$linked" ] ||
    die "$module's build replaces $nats_server with ${listed#* }: the hooks patch an upstream release, and the hooked copy would replace the replacement, so a replaced nats-server is refused"
  [ -n "$server" ] || server="${linked#v}"
  source_module="$nats_server@v$server"
  patch_dir="$hooked/v$server"
  [ -f "$patch_dir/server.patch" ] && [ -f "$patch_dir/zz_measure_write.go" ] ||
    die "no hooks for nats-server $server: $patch_dir holds no server.patch and zz_measure_write.go"
}

prepare_tree() {
  local out=$1 source_dir
  mkdir "$out/lookup"
  printf 'module lookup\n' >"$out/lookup/go.mod"
  source_dir="$(cd "$out/lookup" && GOWORK=off go list -m -json "$source_module" 2>/dev/null | jq -r '.Dir // empty')" ||
    source_dir=""
  if [ -z "$source_dir" ] || [ ! -d "$source_dir" ]; then
    (cd "$out/lookup" && GOWORK=off go mod download -json "$source_module") >"$out/download.json" ||
      die "go mod download could not fetch $source_module"
    source_dir="$(jq -r '.Dir // empty' "$out/download.json")" || die "jq could not read go mod download's answer"
  fi
  [ -n "$source_dir" ] && [ -d "$source_dir" ] || die "neither go list -m nor go mod download found a source for $source_module"
  copy="$out/nats-server"
  cp -R "$source_dir" "$copy"
  chmod -R u+w "$copy"
  grep -qF "VERSION = \"$server\"" "$copy/server/const.go" ||
    die "$source_dir is not nats-server $server: its server/const.go declares another VERSION"
  patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$copy" <"$patch_dir/server.patch" ||
    die "$patch_dir/server.patch does not apply to nats-server v$server's own files"
  cp "$hooked/zz_measure.go" "$copy/server/zz_measure.go"
  cp "$patch_dir/zz_measure_write.go" "$copy/server/zz_measure_write.go"

  # Go writes a replace's path into each binary as the file gives it, so the workspace names the copy
  # beside it by a relative path: one tree then builds to one binary wherever $out is. Go reads a
  # go.mod's relative path from the module's own directory, not from $out, so that build keeps the
  # copy's absolute path, and its binary differs each time.
  if [ -n "$in_workspace" ]; then
    go work edit -replace="$nats_server=./nats-server" "$workfile"
  else
    go mod edit -replace="$nats_server=$copy" "$out/go.mod"
  fi
  printf '%s\n' "${go_env[@]}" >"$out/go.env"
  if [ "${#go_flags[@]}" -gt 0 ]; then printf '%s\n' "${go_flags[@]}"; fi >"$out/go.flags"
}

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
output=""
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
[ -z "$(find "$out" -mindepth 1 -print -quit)" ] || die "-out $out is not empty: give a new or empty directory"

cd "$module" || die "could not enter $module"
prepare_resolve "$out"
prepare_tree "$out"
echo "forced-order-prepare.sh: nats-server v$server, hooked by $patch_dir, for $module, built in $build; go.env and go.flags are in $out" >&2
