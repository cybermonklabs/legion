# shellcheck shell=bash

capture_dir=""
capture_fd=""
capture_pid=""
capture_launched=0

capture_start() {
  local dir=$1 context=$2 ns=$3 job=$4 poll_s=$5 term_wait=$6 auth=$7
  local manager_workload=$8
  shift 8
  local -a extra=()
  local name
  for name in "$@"; do
    case "$name" in
      image:*) extra+=(--expected-image "${name#image:}") ;;
      *) extra+=(--auxiliary "$name") ;;
    esac
  done
  command -v python3 > /dev/null 2>&1 || {
    echo "job-worker-capture: python3 is required for routed worker evidence" >&2
    return 2
  }
  [ -r "$here/lib/job-worker-capture.py" ] || return 2
  mkdir "$dir" || return 2
  mkfifo "$dir/control" || return 2
  if ! exec {capture_fd}<> "$dir/control"; then
    capture_fd=""
    echo "job-worker-capture: could not open control FIFO" >&2
    return 2
  fi
  capture_dir=$dir
  capture_launched=1
  (
    exec {capture_fd}<&-
    exec python3 -B "$here/lib/job-worker-capture.py" \
      --worker-context "$context" --namespace "$ns" --job "$job" \
      --manager-workload "$manager_workload" \
      --directory "$dir" --parent-pid "$$" --poll "$poll_s" \
      --terminated-wait "$term_wait" --authoritative "$auth" \
      "${extra[@]}"
  ) < "$dir/control" &
  capture_pid=$!
}

capture_running() {
  [ "$capture_launched" = 1 ] || return 0
  [ -n "$capture_pid" ] && [ ! -f "$capture_dir/exited" ] || return 1
  local child
  for child in $(jobs -pr); do
    [ "$child" != "$capture_pid" ] || return 0
  done
  return 1
}

capture_finish() {
  local conditions=$1 counts=$2 rc=0
  if ! printf 'finish %s %s\n' "$counts" "$conditions" >&"$capture_fd"; then
    echo "job-worker-capture: finish delivery failed" >&2
    capture_stop || return 2
    return 2
  fi
  wait "$capture_pid" || rc=$?
  capture_pid=""
  if [ -n "$capture_fd" ]; then
    exec {capture_fd}<&-
    capture_fd=""
  fi
  [ -f "$capture_dir/settled" ] && [ ! -e "$capture_dir/unsettled" ] || return 2
  return "$rc"
}

capture_stop() {
  [ "$capture_launched" = 1 ] || return 0
  if [ -n "$capture_fd" ]; then
    printf 'stop\n' 1>&"$capture_fd" 2> /dev/null || true
    exec {capture_fd}<&-
    capture_fd=""
  fi
  wait 2> /dev/null || true
  capture_pid=""
  [ -f "$capture_dir/settled" ] && [ ! -e "$capture_dir/unsettled" ] || return 2
  return 0
}
