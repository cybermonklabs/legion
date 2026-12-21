# shellcheck shell=bash
# The rule a control patch of scripts/e2e/stale-plugin-background.sh is held to: a unified diff of
# the repository that git apply reads, of files under packages/daemon/ alone, renaming and copying
# none. A control arm changes the daemon alone, and the fixed side's plugins are packed from the
# checkout, not from the patched tree, so a hunk anywhere else would never reach the run.
# stale-plugin-background.sh reads it of its --control-patch in its argument check, and
# scripts/e2e/stale-plugin-background-controls.sh and
# scripts/e2e/stale-plugin-background-limit-controls.sh of each arm's patch in their inputs check.
# Sourced, never run: it defines control_patch_paths, sets no variable, and needs nothing of its
# caller's.

# control_patch_paths PATCH prints the paths the patch PATCH changes, one a line, in the order
# `git apply --numstat` names them, and returns 0. Where PATCH breaks the rule it prints one line
# on stdout, why, worded to follow the patch's name, and returns 1, so each caller refuses in its
# own words:
#
#   paths=$(control_patch_paths "$patch") || refuse "the control patch $patch $paths"
#
# It refuses a PATCH that names no file, one git apply reads no patch in (prose, an empty file),
# one that changes no file, one that changes a path outside packages/daemon/, and one that renames
# or copies a file: --numstat names a rename's or a copy's new name alone, so a file moved into
# packages/daemon/ from elsewhere would read as the daemon's, and git apply's --summary, which names
# both, is read for them. git runs at /, outside any repository: run in a subdirectory of one, git
# apply leaves out of --numstat and --summary every path outside that directory and answers 0, so a
# caller there would read a patch of the daemon as one that changes no file, and miss a rename. A
# path git quotes, for a character it does not print bare, opens with a quote and so lies outside
# packages/daemon/.
control_patch_paths() {
  local patch numstat paths outside moved
  patch=$(realpath -e -- "$1" 2>/dev/null) && [ -f "$patch" ] || {
    echo "names no file"
    return 1
  }
  if ! numstat=$(git -C / apply --numstat -- "$patch" 2>&1); then
    echo "holds no patch git apply reads: ${numstat//$'\n'/ }"
    return 1
  fi
  paths=$(cut -f3- <<<"$numstat")
  if [ -z "$paths" ]; then
    echo "changes no file"
    return 1
  fi
  outside=$(grep -v '^packages/daemon/' <<<"$paths" || true)
  if [ -n "$outside" ]; then
    echo "changes $(paste -sd ' ' <<<"$outside"), outside packages/daemon/: the fixed side's plugins are packed from the checkout, so such a hunk would never reach the run"
    return 1
  fi
  moved=$(git -C / apply --summary -- "$patch" | sed -n -E 's/^ (rename|copy) (.*) \([0-9]+%\)$/\1 \2/p')
  if [ -n "$moved" ]; then
    echo "renames or copies a file ($(paste -sd ';' <<<"$moved")): git apply --numstat names its new name alone, so where it came from would go unread"
    return 1
  fi
  printf '%s\n' "$paths"
}
