# shellcheck shell=bash
# lib/host-tools.sh: bun, python3, tmux and their like by their own paths, for a child whose HOME
# the run replaces or clears. A version manager's shim of a program (mise's) finds the program's
# version through HOME and the directories above its working directory, so under a HOME of the
# run's own, or none, it exits 1 ("No version is set for shim") before the program runs. A caller
# reads each program here while HOME is still its caller's. The rule is hostTool's
# (@legion/test-fixtures/host-tools), so a stand-in or a wrapper a test puts first on PATH is still
# what runs, and only a shim is replaced.
#
# Sourced, never run. It reads nothing of its caller.

# host_tool NAME prints the path of the program NAME itself, and fails naming NAME where it finds
# none: the first NAME on PATH, or, where that is a link to mise, what that mise names for NAME,
# and where mise names nothing, the next NAME on PATH.
host_tool() {
  local name=$1 found='' candidate program
  while IFS= read -r candidate; do
    program=$(realpath -e -- "$candidate" 2>/dev/null) || continue
    if [ "${program##*/}" != mise ]; then
      found=$candidate
      break
    fi
    found=$("$program" which "$name" 2>/dev/null) && [[ $found == /* && -f $found && -x $found ]] && break
    found=''
  done < <(type -ap -- "$name")
  if [ -z "$found" ]; then
    printf 'host_tool: no %s on PATH is a program of its own or a mise shim that names one\n' "$name" >&2
    return 1
  fi
  printf '%s\n' "$found"
}

# host_tools DEST NAME... links DEST/NAME to what host_tool names for each NAME and prints DEST,
# for a caller to put first on the PATH of each child whose HOME it replaces: that child, and each
# program it starts by name, a plugin's hook or an MCP server among them, runs the program itself.
host_tools() {
  local dest=$1 name program
  shift
  mkdir -p -- "$dest" || return 1
  for name in "$@"; do
    program=$(host_tool "$name") || return 1
    ln -sfn -- "$program" "$dest/$name" || return 1
  done
  printf '%s\n' "$dest"
}
