# shellcheck shell=bash

run_state() {
  [ -n "$RUN_NAME" ] || return 0
  local change=$1 file=$RUN_DIR/run-state.json next
  shift
  [ -n "${JOB_UID:-}" ] || {
    note "$CMD: JOB_UID is not set, so the run could not tell its own words from another Job's; run-job sets it"
    return 1
  }
  [ -e "$file" ] || echo '{}' >"$file" || return 1
  next=$(jq -c "$@" "$change" "$file") || return 1
  kube_read annotate job "$RUN_NAME" "$RUN_STATE_KEY=$next" --overwrite >/dev/null || return 1
  printf '%s\n' "$next" >"$file"
}

run_question() {
  local change=$1 instance
  shift
  [ -n "$RUN_NAME" ] || return 0
  instance=$(state '.cloudsql.instance // ""') || return 1
  # shellcheck disable=SC2016
  run_state '.question = (.question // 0) + 1 | if $instance == "" then . else .instance = $instance end | '"$change" --arg instance "$instance" "$@"
}

begin_step() {
  [ -n "$RUN_NAME" ] || return 0
  # shellcheck disable=SC2016
  ! jq -e --arg step "$1" '.step == $step' "$RUN_DIR/run-state.json" >/dev/null 2>&1 || return 0
  # shellcheck disable=SC2016
  run_question '.step = $step' --arg step "$1"
}

run_word() {
  [ -n "$RUN_NAME" ] || return 1
  local head word names=()
  head=word-$RUN_NAME-$(jq -er .question "$RUN_DIR/run-state.json")- || return 1
  for word in "$@"; do names+=("$head$word"); done
  # shellcheck disable=SC2016
  kube_read get configmap "${names[@]}" --ignore-not-found -o json |
    jq -er --arg run "$RUN_NAME" --arg uid "$JOB_UID" --arg head "$head" '
      [(.items // [.])[] | select(.metadata.ownerReferences == [{apiVersion: "batch/v1", kind: "Job", name: $run, uid: $uid}]) | .metadata.name] as $sent
      | first($ARGS.positional[] | select(($head + .) as $name | any($sent[]; . == $name)))' --args "$@"
}

run_warmup() {
  [ -n "$RUN_NAME" ] && [ -n "$REPLAY_WARMUP_END_FILE" ] || return 0
  local file=$RUN_DIR/run-state.json said started ended
  ! jq -e .warmup_ended_at "$file" >/dev/null || return 0
  said=$(kube_read exec "$RUNNER_POD" -c runner -- grep -E ' loadgen run: (warm-up: |window .*: the warm-up ended )' "${REPLAY_WARMUP_END_FILE%/*}/run.log" 2>/dev/null) || return 0
  if ! jq -e .warmup_started_at "$file" >/dev/null; then
    started=$(sed -nE 's|^([0-9]{4})/([0-9]{2})/([0-9]{2}) ([0-9:.]+) loadgen run: warm-up: .*|\1-\2-\3T\4Z|p' <<<"$said")
    [ -n "$started" ] || return 0
    # shellcheck disable=SC2016
    run_question '.warmup_started_at = $t' --arg t "$started" || {
      note "$CMD: the warm-up's start did not reach the Job $RUN_NAME; the next look tries again"
      return 0
    }
  fi
  ended=$(sed -nE 's|^.* loadgen run: window ([^ ]+) .*: the warm-up ended .* ([^ ]+)$|\1 \2|p' <<<"$said")
  if [ -n "$ended" ]; then
    # shellcheck disable=SC2016
    run_state '.warmup_ended_at = $t | .warmup_ended_by = $by' --arg t "${ended% *}" --arg by "${ended#* }" ||
      note "$CMD: the warm-up's end did not reach the Job $RUN_NAME; the next look tries again"
  elif run_word warmup-end >/dev/null; then
    # shellcheck disable=SC2016
    runner_exec sh -c '[ -e "$1" ] || : >"$1"' sh "$REPLAY_WARMUP_END_FILE" ||
      note "$CMD: making $REPLAY_WARMUP_END_FILE in the runner failed; the next look tries again"
  fi
}
