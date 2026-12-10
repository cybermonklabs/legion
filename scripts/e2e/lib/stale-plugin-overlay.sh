# shellcheck shell=bash
# The read of a stale-plugin overlay's header, which scripts/e2e/stale-plugin-background.sh makes
# of its --overlay and scripts/e2e/stale-plugin-background-controls.sh of each arm's overlay before
# its run. An overlay's first line is `// stale-plugin overlay of <path>`, <path> the repository
# path of the Go file it replaces or adds. Sourced, never run: it defines overlay_target, sets no
# variable, and needs nothing of its caller's.

# overlay_target FILE prints the <path> of FILE's first line, and prints nothing where that line is
# not the header, where <path> names no .go file, or where it holds `..`, which could climb out of
# the tree the overlay is laid over. Each caller refuses an overlay it prints nothing for.
overlay_target() {
  local target
  target=$(sed -n '1s|^// stale-plugin overlay of \([A-Za-z0-9_./-]*\.go\)$|\1|p' "$1")
  [[ "$target" != *..* ]] || return 0
  printf '%s\n' "$target"
}
