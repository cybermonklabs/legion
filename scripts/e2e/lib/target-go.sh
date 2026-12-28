# shellcheck shell=bash

target_go_source_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)

target_go_compile() {
  local directory=$1 output=$2 main_source=$3
  if [ ! -x "$directory/$output" ]; then
    mkdir -p "$directory" || return 1
    cp "$target_go_source_dir/target-go.go.txt" "$directory/rewrite.go" || return 1
    cp "$main_source" "$directory/main.go" || return 1
    (cd "$directory" && GOWORK=off GOFLAGS= CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$output" main.go rewrite.go) || return 1
  fi
  printf '%s\n' "$directory/$output"
}

target_go_build() {
  target_go_compile "$1" target-go "$target_go_source_dir/target-go-main.go.txt"
}

target_go_pairs() {
  local -n target_go_out=$1
  local src_root=$2 dst_root=$3 rel
  shift 3
  for rel in "$@"; do
    target_go_out+=("$src_root/$rel" "$dst_root/$rel")
  done
}

target_go_prefix() {
  local tree=$1 directory=$2 module_file
  module_file=$(GOWORK=off go -C "$tree/$directory" env GOMOD) || return 1
  GOWORK=off go -C "$tree/$directory" mod edit -json "$module_file" |
    python3 -c '
import json
import pathlib
import sys

tree, directory, module_file = map(pathlib.Path, sys.argv[1:])
tree = tree.resolve()
module_root = module_file.resolve().parent
if not module_root.is_relative_to(tree):
    sys.exit("target Go module is outside the selected tree")
relative = (tree / directory).resolve().relative_to(module_root).as_posix()
metadata = json.load(sys.stdin)
prefix = (metadata.get("Module") or {}).get("Path")
if not isinstance(prefix, str) or not prefix:
    sys.exit("target Go module metadata has no module Path")
if any(ord(character) < 32 or 127 <= ord(character) <= 159 for character in prefix):
    sys.exit("target Go module Path contains control bytes: " + ascii(prefix))
print(prefix if relative == "." else prefix + "/" + relative)
' "$tree" "$directory" "$module_file"
}

target_go_rewrite() {
  local tool
  tool=$(target_go_build "${target_go_dir:?set target_go_dir to the caller scratch directory}") || return 1
  "$tool" rewrite "$@"
}

target_go_materialize() {
  local tree=$1 daemon_prefix envoy_prefix='' tool
  shift
  daemon_prefix=$(target_go_prefix "$tree" packages/daemon) || return 1
  if [ -d "$tree/packages/envoy" ]; then
    envoy_prefix=$(target_go_prefix "$tree" packages/envoy) || return 1
  fi
  tool=$(target_go_build "${target_go_dir:?set target_go_dir to the caller scratch directory}") || return 1
  "$tool" materialize "$daemon_prefix" "$envoy_prefix" "$@"
}
