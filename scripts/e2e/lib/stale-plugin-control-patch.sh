# shellcheck shell=bash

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
