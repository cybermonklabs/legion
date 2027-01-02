#!/bin/bash
# A stand-in for the cluster: kubectl, bun (staging-run.ts), agent-staging.ts and the person's commands.
# FAKE is its state directory. FAULT names what it does wrong on purpose.
set -u
say() { echo "$(date +%s.%N) $*" >>"$FAKE/log"; }
is() { [ -e "$FAKE/is-$1" ]; }
now_is() { touch "$FAKE/is-$1"; }
at() { date +%s.%N >>"$FAKE/at-$1"; }
alive() { [ -e "$FAKE/$1.pids" ] && kill -0 "$(sed -n 1p "$FAKE/$1.pids")" 2>/dev/null; }
# An agent of the plan runs in a free place of the pod, and keeps it. FAULT moves: the job comes back in another one.
place_of() {
  case $1:$(sed -n 1p "$FAKE/$1.gen" 2>/dev/null) in
    turn:*) echo place-1 ;;
    job:2) if [ "$FAULT" = moves ]; then echo place-3; else echo place-2; fi ;;
    *) echo place-2 ;;
  esac
}
work() {
  local gone=false
  if [ "$FAULT" = garbled ] && is todo; then echo "no answer"; return; fi
  if [ "$FAULT" = long ]; then work_said | jq -c '.text = "x" * 200000'; else work_said; fi
}
work_said() {
  local gone=false
  ! is cancelled || gone=true
  jq -Rn --argjson gone "$gone" --argjson revived "$(if [ "$FAULT" = revived ] && is todo; then echo true; else echo false; fi)" \
    --argjson overlap "$(if [ "$FAULT" = overlap ] && is todo; then echo true; else echo false; fi)" --arg ends "$(sed -n p "$FAKE/ends" 2>/dev/null)" '
    [inputs | split(" ")] as $a | [$ends | split("\n")[] | select(. != "") | split(" ")] as $ends | {
    attempts: [$a | to_entries[] | .key as $k | .value as [$who, $start] | {id: "a\($k)", task_key: "k-\($who)", started_at: $start, definition: {agent: $who},
      launches: [range(if $k == 0 and $revived then 2 else 1 end) | {session: "c-\($who)",
        ended_at: (if $overlap and $k < 2 then $a[-1][1] else first(($ends[] | select(.[0] == $who and .[1] > $start) | .[1]), null) end)}]}],
    tasks: [{key: "k-turn", cancelled: false}, {key: "k-job", cancelled: $gone}]}' "$FAKE/attempts"
}
start_agent() {
  local name=$1 gen
  gen=$(($(sed -n 1p "$FAKE/$name.gen" 2>/dev/null || echo 0) + 1))
  echo "$gen" >"$FAKE/$name.gen"
  local home
  home=$(place_of "$name")
  if [ "$FAULT" = fresh ] && [ "$gen" -gt 1 ]; then gen=1 home=place-9-$name; fi
  local env=(LEGION_ISSUE=$ISSUE LEGION_ROLE=implementer "LEGION_GENERATION=$gen" "XDG_STATE_HOME=/legion/scratch/state/$home")
  [ "${2:-}" = beside ] || rm -f "$FAKE/$name.pids"
  env "${env[@]}" setsid sleep 3000 </dev/null >/dev/null 2>&1 &
  echo $! >>"$FAKE/$name.pids"
  env "${env[@]}" setsid /bin/sh -c 'while :; do date +%s.%N >>"$1"; sleep 1; done' "agent-stop-$name" "$FAKE/agent-stop-$name.log" </dev/null >/dev/null 2>&1 &
  echo $! >>"$FAKE/$name.pids"
  cat "$FAKE/$name.pids" >>"$FAKE/all"
  echo "$name $(date -u +%FT%T.%6NZ)" >>"$FAKE/attempts"
  say "start $name $gen"
}
end_agent() {
  local pid
  [ ! -e "$FAKE/$1.pids" ] || for pid in $(sed -n 1,9p "$FAKE/$1.pids"); do kill -KILL -- "-$pid" 2>/dev/null; done
  echo "$1 $(date -u +%FT%T.%6NZ)" >>"$FAKE/ends"
  say "end $1"
}
later() { local wait=$1; shift; setsid /bin/bash "$0" later-run "$wait" "$@" </dev/null >>"$FAKE/log" 2>&1 & }
order=$FAKE/bin/order
# The daemon acts on the stop when it runs, has it and reaches the pod.
act() {
  is heard && ! is down && ! is cut && ! is acted || return 0
  now_is acted
  [ "$FAULT" != early ] || start_agent job beside
  [ "$FAULT" != flash ] || later 1 "$order" flash
  [ "$FAULT" != gone ] || { now_is terminating; later 1 touch "$FAKE/is-gone"; }
  if [ "$FAULT" != deaf ] && [ "$FAULT" != dying ]; then
    later "${LATE:-0.5}" "$order" end turn
    later "${LATE:-0.5}" "$order" end job
  fi
  [ "$FAULT" != restarts ] || later 4 "$order" start job
  ! is todo || later 3 "$order" again
}
hear() {
  ! { is deafened && [ "$1" = dispatch ]; } || return 0
  [ "$FAULT" != never ] || return 0
  at "$1"
  now_is heard
  act
}
name=$(basename "$0") verb=${1:-}
case $name:$verb in
  *:later-run)
    sleep "$2"
    "${@:3}"
    ;;
  kubectl:*)
    while [ "$1" != exec ] && [ "$1" != get ]; do shift; done
    if [ "$1" = get ]; then
      case "$*" in
        *deletionTimestamp*) if is terminating; then printf 'u1 2027-01-02T00:00:00Z'; else printf 'u1 '; fi ;;
        *) if is gone; then printf 'u1 2027-01-02T00:00:00Z'; else printf 'u1 '; fi ;;
      esac
      exit
    fi
    ! is gone || exit 1
    case "$*" in *AGENT_STOP_LISTS*) if is terminating && ! is failed-once; then now_is failed-once; exit 1; fi ;; esac
    while [ "$1" != -- ]; do shift; done
    shift
    exec "$@"
    ;;
  bun:*)
    shift
    what=$1 dir=''
    while [ $# -gt 0 ]; do [ "$1" != --run-dir ] || dir=$2; shift; done
    case $what in
      create) mkdir -p "$dir" && echo "{\"issue\":\"$ISSUE\"}" >"$dir/manifest.json" ;;
      start)
        start_agent turn
        [ "$FAULT" != uneven ] || { end_agent turn; start_agent turn; }
        start_agent job
        ;;
      cleanup) end_agent turn; end_agent job ;;
    esac
    ;;
  stop:*)
    say stop
    [ "$FAULT" != dying ] || now_is terminating
    if is hold; then now_is held
    elif is lose && [ "$FAULT" = around ]; then later 0.3 "$order" hear dispatch
    elif is lose; then
      now_is lost
      [ "$FAULT" != dies ] || { later 0.2 "$order" end turn; later 0.2 "$order" end job; later 7 "$order" hear dispatch; }
      case $FAULT in finds | slow-door) later 3 "$order" hear dispatch ;; esac
      [ "$FAULT" != ignores ] || later 0.3 "$order" saw dispatch
    elif is down || is refused; then true
    else later 0.3 "$order" hear nats; fi
    ;;
  back:*)
    say back
    now_is todo
    if is held && ! is acted; then later 0.3 "$order" hear dispatch
    elif is acted; then later 1 "$order" again; fi
    ;;
  order:hear) hear "$2" ;;
  order:saw) at "$2" ;;
  order:end) end_agent "$2" ;;
  order:start) start_agent "$2" ;;
  order:flash) echo "job $(date -u +%FT%T.%6NZ)" >>"$FAKE/attempts" ;;
  order:again)
    rm -f "$FAKE/is-gone" "$FAKE/is-terminating"
    start_agent turn
    start_agent job
    [ "$FAULT" != twice ] || { end_agent job; start_agent job; }
    ;;
  dispatch:*) case $* in */workflow) work ;; *) echo '{"last_seq":4}' ;; esac ;;
  staging:read)
    case $3 in
      pod) echo '{"name":"fake"}' ;;
      agents)
        found=''
        if [ "$FAULT" = flaky ]; then
          echo >>"$FAKE/asked"
          [ $(($(wc -l <"$FAKE/asked") % 2)) = 0 ] || { echo "nobody can read whose process 1 (sleep) is" >&2; exit 1; }
        fi
        for each in turn job; do
          ! alive "$each" || found="$found${found:+,}{\"role\":\"implementer\",\"agent\":\"$(if [ "$FAULT" = named ]; then echo "$each"; else place_of "$each"; fi)\",\"program\":\"omp\",\"pids\":[$(sed -n 1p "$FAKE/$each.pids")],\"generation\":$(sed -n 1p "$FAKE/$each.gen"),\"conversation\":null,\"processes\":3}"
        done
        echo "[$found]"
        ;;
      work)
        work
        ;;
    esac
    ;;
  staging:on)
    shift 2
    say "on $*"
    case $1:$2 in
      dispatch:status:503)
        now_is deafened
        exit 0
        ;;
      daemon:refuse) now_is cut ;;
      nats:refuse) now_is refused ;;
      nats:lose) now_is lose ;;
      nats:hold) now_is hold ;;
      *) exit 0 ;;
    esac
    echo "$1 $2" >"$FAKE/fault"
    ;;
  staging:off)
    say "off ${3:-}"
    case ${3:-}:$(sed -n 1p "$FAKE/fault" 2>/dev/null) in
      refuse:daemon*)
        rm "$FAKE/is-cut"
        [ "$FAULT" = unreached ] || { at daemon; act; }
        ;;
      refuse:nats*)
        rm "$FAKE/is-refused"
        later 0.3 "$order" hear nats
        ;;
      lose:*) rm "$FAKE/is-lose" ;;
      hold:*)
        rm "$FAKE/is-hold"
        at nats
        [ "$FAULT" != kills ] || later 1 "$order" end job
        ;;
    esac
    ;;
  staging:met)
    [ "$FAULT" != slow-door ] || sleep 3
    times() { jq -Rn '[inputs | tonumber]' <(sed -n p "$FAKE/at-$1" 2>/dev/null); }
    read -r door action < <(sed -n 1p "$FAKE/fault" 2>/dev/null)
    count=1
    case ${action:-none} in hold) is held || count=0 ;; lose) is lost || count=0 ;; esac
    [ "$FAULT" != meets-nothing ] || count=0
    most=$count
    [ "$FAULT" != around ] || count=1
    jq -nc --argjson d "$(times dispatch)" --argjson n "$(times nats)" --argjson p "$(times daemon)" \
      --arg door "${door:-none}" --arg action "${action:-none}" --argjson count "$count" --argjson most "$most" '
      [({door: "dispatch", at: $d}, {door: "nats", at: $n}, {door: "daemon", at: $p}) | .action = "count" | .requests = (.at | length)] +
      [{door: $door, action: $action, at: [], requests: $count, most: $most}]'
    ;;
  staging:do)
    case $3:$4 in
      daemon:stop)
        say "daemon stop"
        now_is down
        [ "$FAULT" != ended ] || { end_agent turn; end_agent job; }
        ;;
      daemon:start)
        say "daemon start"
        rm -f "$FAKE/is-down"
        at daemon
        hear dispatch
        sleep 14
        ;;
      say:Plan*)
        later 2 touch "$FAKE/is-cancelled"
        [ "$FAULT" != flash ] || later 5 "$order" flash
        [ "$FAULT" = deaf ] || later 3 "$order" end job
        [ "$FAULT" != both ] || later 3 "$order" end turn
        case $FAULT in restarts | moves) later 6 "$order" start job ;; esac
        ;;
      say:*) later 0.3 "$order" hear dispatch ;;
    esac
    ;;
esac
