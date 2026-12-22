# shellcheck shell=bash
# lib/host-tools.sh: bun, python3, tmux and their like by their own paths, for a child whose HOME
# the run replaces or clears. A version manager's shim of a program (mise's) finds the program's
# version through HOME and the directories above its working directory, so under a HOME of the
# run's own, or none, it exits 1 ("No version is set for shim") before the program runs. A caller
# reads each program here while HOME is still its caller's.
#
# Sourced, never run. It reads nothing of its caller. It runs neither realpath nor a GNU-only flag
# (readlink -f, ln -T): the scripts of packages/envoy/scripts source it, and they run on BSD and
# macOS too.

# host_tool NAME [DIR] prints the path of the program NAME itself, and fails naming NAME where it
# finds none. It reads, in order, each file the shell would run for NAME (`type -ap`): each NAME on
# PATH, or the one file a NAME that holds a / names. It follows each file's links to the file they
# end at (host_tool_end), and passes over one that ends at no file, or whose chain of links has a
# step in DIR or below it. A file that ends at mise is a shim, which gives way to what that mise
# names for the file's base name (`mise which` refuses a path), where that ends at a program other
# than mise and passes the same DIR check, or else to the next file. Any other file is the answer,
# so a stand-in or a wrapper a test puts first on PATH is still what runs. A file is answered by
# the physical path of its directory, as the kernel walks a `link/..` in a PATH entry, and its own
# last component, not what a link there names: a shim stays a link to mise, and bunx, a link to
# bun, still runs as bunx. A DIR that does not exist holds no file, so it passes over none.
#
# hostTool (packages/test-fixtures/src/host-tools.ts) is its TypeScript counterpart, which differs:
# it folds a `..` in a PATH entry by its text; it skips an empty PATH entry, which `type -ap` reads
# as the working directory; it holds a file to its `outside` by the text of the file's own
# directory alone, not by the links the file leads through; and it takes any mise answer that
# exists, even one that is itself a shim.
host_tool() {
  local name=$1 outside='' found='' candidate dir program
  [ $# -lt 2 ] || outside=$(CDPATH='' cd -P -- "$2" 2>/dev/null && pwd -P) || outside=''
  while IFS= read -r candidate; do
    dir=$(CDPATH='' cd -P -- "${candidate%/*}/" 2>/dev/null && pwd -P) || continue
    candidate=${dir%/}/${candidate##*/}
    program=$(host_tool_end "$candidate" "$outside") || continue
    if [ "${program##*/}" != mise ]; then
      found=$candidate
      break
    fi
    found=$("$program" which "${candidate##*/}" 2>/dev/null) &&
      [[ $found == /* && -f $found && -x $found ]] &&
      program=$(host_tool_end "$found" "$outside") &&
      [ "${program##*/}" != mise ] && break
    found=''
  done < <(type -ap -- "$name")
  if [ -z "$found" ]; then
    printf 'host_tool: no %s the shell finds%s is a program of its own or a mise shim that names one\n' \
      "$name" "${outside:+ outside $outside}" >&2
    return 1
  fi
  printf '%s\n' "$found"
}

# host_tool_end PATH DIR prints the file PATH's links end at, each read by a plain readlink and a
# relative one taken against its link's directory, and fails where they end at no file, run past 40
# links (a loop), or have a step whose physical directory is DIR or below it. Every step counts, not
# the ends alone: once host_tools relinks DIR/NAME, a chain through it leads back to itself.
host_tool_end() {
  local path=$1 outside=$2 dir target hops
  for ((hops = 0; hops <= 40; hops++)); do
    if [ -n "$outside" ]; then
      dir=$(CDPATH='' cd -P -- "${path%/*}/" 2>/dev/null && pwd -P) || return 1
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

# host_tools DEST NAME... links DEST/NAME to what `host_tool NAME DEST` names for each NAME and
# prints DEST, for a caller to put first on the PATH of each child whose HOME it replaces: that
# child, and each program it starts by name, a plugin's hook or an MCP server among them, runs the
# program itself. Passing over DEST keeps a second call, made while DEST leads PATH, from linking a
# name to its own link. It fails naming a NAME that holds a /, and naming DEST/NAME where that is a
# directory, rather than link inside it.
host_tools() {
  local dest=$1 name program
  shift
  mkdir -p -- "$dest" || return 1
  for name in "$@"; do
    if [[ $name == */* ]]; then
      printf 'host_tools: %s is a path, not a name\n' "$name" >&2
      return 1
    fi
    program=$(host_tool "$name" "$dest") || return 1
    if [[ -d $dest/$name && ! -L $dest/$name ]]; then
      printf 'host_tools: %s is a directory\n' "$dest/$name" >&2
      return 1
    fi
    ln -sfn -- "$program" "$dest/$name" || return 1
  done
  printf '%s\n' "$dest"
}
