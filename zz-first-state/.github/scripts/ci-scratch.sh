# shellcheck shell=bash

# ci_scratch_own attaches the step's scratch directory and nested Git worktree to its exit.
ci_scratch_own() {
  ci_scratch=$1 ci_scratch_tree=$2
  trap ci_scratch_finish EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
}

# ci_scratch_run leaves the parent waiting on a background job so Bash can handle cancellation.
ci_scratch_run() {
  "$@" &
  wait "$!"
}

# ci_scratch_close retires before the selection marker; a partial Git refusal is never retried.
ci_scratch_close() {
  trap - EXIT
  ci_scratch_remove || exit 1
}

ci_scratch_finish() {
  local status=$?
  trap - EXIT
  trap '' INT TERM
  exec < /dev/null >&2
  mapfile -t ci_scratch_jobs < <(jobs -p)
  ci_scratch_settle "${ci_scratch_jobs[@]}"
  ci_scratch_remove || (( status != 0 )) || status=1
  exit "$status"
}

ci_scratch_live() {
  local i pid task stat children queue=("$@")
  local -A seen=()
  for (( i = 0; i < ${#queue[@]}; i++ )); do
    pid=${queue[i]}
    [[ -z "${seen[$pid]-}" ]] || continue
    seen[$pid]=1
    if [[ -e "/proc/$$/task/$$/children" ]]; then
      for task in "/proc/$pid/task/"*; do
        [[ -d "$task" ]] || continue
        seen[${task##*/}]=1
        children=()
        { read -r -a children < "$task/children"; } 2> /dev/null || true
        queue+=("${children[@]}")
      done
    else
      mapfile -t children < <(pgrep -P "$pid")
      queue+=("${children[@]}")
    fi
    stat=
    { IFS= read -r -d '' stat < "/proc/$pid/stat"; } 2> /dev/null || true
    stat=${stat##*) }
    [[ -z "$stat" || "$stat" == [ZX]* ]] || printf '%s\n' "$pid"
  done
}

ci_scratch_settle() {
  local deadline live
  mapfile -t live < <(ci_scratch_live "$@")
  (( ${#live[@]} > 0 )) || return 0
  kill -TERM "${live[@]}" 2> /dev/null || true
  deadline=$((SECONDS + 5))
  while (( ${#live[@]} > 0 && SECONDS < deadline )); do
    sleep 0.1
    mapfile -t live < <(ci_scratch_live "${live[@]}")
  done
  deadline=$((SECONDS + 2))
  while (( ${#live[@]} > 0 )); do
    kill -KILL "${live[@]}" 2> /dev/null || true
    sleep 0.1
    mapfile -t live < <(ci_scratch_live "${live[@]}")
    (( SECONDS < deadline )) || return 0
  done
}

ci_scratch_remove() {
  local holder
  [[ -e "$ci_scratch" || -L "$ci_scratch" ]] || return 0
  if [[ "$(realpath -e -- "$ci_scratch")" != "$ci_scratch" ]]; then
    printf '::error::%s is not the directory this step made.\n' "$ci_scratch"
    return 1
  fi
  holder=$(find /proc/[0-9]*/cwd /proc/[0-9]*/fd -maxdepth 1 -type l \
    \( -lname "$ci_scratch" -o -lname "$ci_scratch/*" \) -print -quit 2> /dev/null) || true
  if [[ -n "$holder" ]]; then
    printf '::error::A live process still uses %s: %s\n' "$ci_scratch" "$holder"
    return 1
  fi
  if ! { ([[ ! -d "$ci_scratch_tree" ]] || git worktree remove --force "$ci_scratch_tree") &&
    chmod -R u+w -- "$ci_scratch" && rm -rf -- "$ci_scratch"; }; then
    printf '::error::Could not remove %s.\n' "$ci_scratch"
    return 1
  fi
}
