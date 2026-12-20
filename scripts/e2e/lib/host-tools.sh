# shellcheck shell=bash
# lib/host-tools.sh: bun, python3, tmux and their like by their own paths, for a child whose HOME
# the run replaces or clears. A version manager's shim of a program (mise's) finds the program's
# version through HOME and the directories above its working directory, so under a HOME of the
# run's own, or none, it exits 1 ("No version is set for shim") before the program runs. A caller
# reads each program here while HOME is still its caller's.
#
# Sourced, never run. It reads nothing of its caller.

# host_tool NAME [DIR] prints the path of the program NAME itself, and fails naming NAME where it
# finds none. It reads, in order, each file the shell would run for NAME (`type -ap`): each NAME on
# PATH, or the one file a NAME that holds a / names. It passes over a file in DIR or below it. A
# link to mise is a shim, which gives way to what that mise names for the file's base name (`mise
# which` refuses a path), or, where that is nothing, to the next file. Any other file is the
# answer, so a stand-in or a wrapper a test puts first on PATH is still what runs. A file is
# answered by the physical path of its directory, as the kernel walks a `link/..` in a PATH entry,
# and its own last component, not what a link there names: a shim stays a link to mise, and bunx,
# a link to bun, still runs as bunx. hostTool (@legion/test-fixtures/host-tools) holds the same
# rule, except that it folds a `..` in a PATH entry by its text.
host_tool() {
  local name=$1 outside='' found='' candidate dir program
  [ $# -lt 2 ] || outside=$(realpath -m -- "$2") || return 1
  while IFS= read -r candidate; do
    dir=$(realpath -e -- "${candidate%/*}/" 2>/dev/null) || continue
    [[ -n $outside && ($dir == "$outside" || $dir == "$outside"/*) ]] && continue
    candidate=${dir%/}/${candidate##*/}
    program=$(realpath -e -- "$candidate" 2>/dev/null) || continue
    if [ "${program##*/}" != mise ]; then
      found=$candidate
      break
    fi
    found=$("$program" which "${candidate##*/}" 2>/dev/null) && [[ $found == /* && -f $found && -x $found ]] && break
    found=''
  done < <(type -ap -- "$name")
  if [ -z "$found" ]; then
    printf 'host_tool: no %s the shell finds%s is a program of its own or a mise shim that names one\n' \
      "$name" "${outside:+ outside $outside}" >&2
    return 1
  fi
  printf '%s\n' "$found"
}

# host_tools DEST NAME... links DEST/NAME to what host_tool names for each NAME outside DEST and
# prints DEST, for a caller to put first on the PATH of each child whose HOME it replaces: that
# child, and each program it starts by name, a plugin's hook or an MCP server among them, runs the
# program itself. Passing over DEST keeps a second call, made while DEST leads PATH, from linking a
# name to its own link. Where DEST/NAME is a directory, `ln -T` fails naming it rather than link
# inside it.
host_tools() {
  local dest=$1 name program
  shift
  mkdir -p -- "$dest" || return 1
  for name in "$@"; do
    program=$(host_tool "$name" "$dest") || return 1
    ln -sfT -- "$program" "$dest/$name" || return 1
  done
  printf '%s\n' "$dest"
}
