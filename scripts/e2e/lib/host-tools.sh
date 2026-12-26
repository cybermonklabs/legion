# shellcheck shell=bash

# CDPATH can redirect relative paths and make cd write to stdout.
host_tool_dir() {
  CDPATH='' cd -P -- "$1" 2>/dev/null && pwd -P
}

host_tool() {
  local name=$1 outside='' found='' candidate dir program
  [ $# -lt 2 ] || outside=$(host_tool_dir "$2") || outside=''
  while IFS= read -r candidate; do
    dir=${candidate%/*}
    [[ $candidate == */* ]] || dir=.
    dir=$(host_tool_dir "$dir/") || continue
    candidate=${dir%/}/${candidate##*/}
    program=$(host_tool_end "$candidate" "$outside") || continue
    if [ "${program##*/}" = mise ]; then
      candidate=$("$program" which "${candidate##*/}" 2>/dev/null) &&
        [[ $candidate == /* && -f $candidate && -x $candidate ]] &&
        program=$(host_tool_end "$candidate" "$outside") &&
        [ "${program##*/}" != mise ] || continue
    fi
    found=$candidate
    break
  done < <(
    if [[ ${PATH+x} && -z ${PATH-} ]]; then
      PATH=.
    fi
    type -ap -- "$name"
  )
  if [ -z "$found" ]; then
    printf 'host_tool: no %s the shell finds%s is a program of its own or a mise shim that names one\n' \
      "$name" "${outside:+ outside $outside}" >&2
    return 1
  fi
  printf '%s\n' "$found"
}

host_tool_end() {
  local path=$1 outside=$2 dir target hops
  for ((hops = 0; hops <= 40; hops++)); do
    if [ -n "$outside" ]; then
      dir=$(host_tool_dir "${path%/*}/") || return 1
      [[ $dir == "$outside" || $dir == "$outside"/* ]] && return 1
    fi
    if [ ! -L "$path" ]; then
      [ -e "$path" ] || return 1
      printf '%s\n' "$path"
      return 0
    fi
    target=$(readlink "$path") || return 1
    [[ $target == /* ]] || target=${path%/*}/$target
    path=$target
  done
  return 1
}

host_tools() {
  local dest=$1 name program
  shift
  for name in "$@"; do
    if [[ $name == */* ]]; then
      printf 'host_tools: %s is a path, not a name\n' "$name" >&2
      return 1
    fi
  done
  mkdir -p -- "$dest" || return 1
  for name in "$@"; do
    program=$(host_tool "$name" "$dest") || return 1
    if [[ -d $dest/$name && ! -L $dest/$name ]]; then
      printf 'host_tools: %s is a directory\n' "$dest/$name" >&2
      return 1
    fi
    ln -sfn -- "$program" "$dest/$name" || return 1
  done
  printf '%s\n' "$dest"
}
