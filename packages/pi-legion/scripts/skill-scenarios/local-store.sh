#!/usr/bin/env bash
# The rig's store (RT_STORE) on a local directory, for a pod that reaches no bucket: the same
# contract as the runner's store, its objects under the directory RT_STORE_DIR names.
#
#   local-store.sh put <file> <name>   keeps <file> as the object <name>, replacing one of that
#                                      name, and prints `stored <name> sha256 <hex>`
#   local-store.sh list <prefix>       prints the name of each object that starts with <prefix>,
#                                      in byte order, one a line
#   local-store.sh get <name> <file>   writes the object <name> to <file> and prints
#                                      `got <name> sha256 <hex>`
#
# A name is one or more parts joined by `/`, each of letters, digits, `.`, `_` and `-`, and none
# `.` or `..`. It exits 2 for a refused argument, 1 for a put, list or get that failed.
set -euo pipefail

me=local-store

refuse() {
  echo "$me: $*" >&2
  exit 2
}

fail() {
  echo "$me: $*" >&2
  exit 1
}

valid_name() {
  local part parts
  [[ $1 =~ ^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$ ]] || return 1
  IFS=/ read -ra parts <<<"$1"
  for part in "${parts[@]}"; do
    [ "$part" != . ] && [ "$part" != .. ] || return 1
  done
}

sha() {
  local hex
  hex=$(sha256sum <"$1") || return 1
  printf '%s\n' "${hex%% *}"
}

usage="usage: local-store.sh put <file> <name> | list <prefix> | get <name> <file>"
[ $# -ge 1 ] || refuse "$usage"
root=${RT_STORE_DIR:-}
case $root in
/*) ;;
'') refuse "RT_STORE_DIR is unset: name the absolute directory the store keeps its objects in" ;;
*) refuse "RT_STORE_DIR $root is not an absolute path" ;;
esac
[ -d "$root" ] || fail "RT_STORE_DIR $root is no directory"

case $1 in
put)
  [ $# = 3 ] || refuse "$usage"
  file=$2 name=$3
  valid_name "$name" || refuse "put: '$name' is no name of the store"
  [ -f "$file" ] || fail "put $name: $file is no regular file"
  mkdir -p -- "$(dirname -- "$root/$name")" || fail "put $name: cannot make its directory"
  # The object appears whole or not at all, since a copy-out can read the store at any time; the
  # part is a new file, so it takes the mode a plain copy would.
  part=$root/.put~$$
  rm -f -- "$part"
  if ! cp -- "$file" "$part" || ! hex=$(sha "$part") || ! mv -fT -- "$part" "$root/$name"; then
    rm -f -- "$part"
    fail "put $name: the copy of $file failed"
  fi
  printf 'stored %s sha256 %s\n' "$name" "$hex"
  ;;
list)
  [ $# = 2 ] || refuse "$usage"
  prefix=$2
  [[ $prefix =~ ^[A-Za-z0-9._/-]*$ ]] || refuse "list: '$prefix' is no prefix of a name of the store"
  names=$(cd "$root" && find . -type f -printf '%P\n') || fail "list $prefix: cannot read $root"
  while IFS= read -r name; do
    [ -n "$name" ] && [[ $name == "$prefix"* ]] && valid_name "$name" || continue
    printf '%s\n' "$name"
  done < <(LC_ALL=C sort <<<"$names")
  ;;
get)
  [ $# = 3 ] || refuse "$usage"
  name=$2 file=$3
  valid_name "$name" || refuse "get: '$name' is no name of the store"
  [ -f "$root/$name" ] || fail "get $name: the store holds no such object"
  cp -- "$root/$name" "$file" || fail "get $name: the copy to $file failed"
  hex=$(sha "$file") || fail "get $name: cannot read $file"
  printf 'got %s sha256 %s\n' "$name" "$hex"
  ;;
*) refuse "$usage" ;;
esac
