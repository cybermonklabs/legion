#!/usr/bin/env bash
# Drives ACP terminal clients against ACP agents, each pair in a tmux server of its own, with
# `legion-harness tap` between the client and the agent, and scores what each client did from the
# tap's log and the pane: docs/harness-acp-clients.md.
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage: harness-acp-clients.sh --client NAME[,NAME...] --agent AGENT[,AGENT...] [--out DIR] [--keep] [--expect FILE]
       harness-acp-clients.sh --rescore --out DIR [--expect FILE]
  --rescore: score every pair of DIR again from its evidence.json with this score.jq, and rebuild the matrix
  NAME:  toad, nori, acp-tui, martty, acpx (a file lib/acp-clients/NAME.sh)
  AGENT: legion, legion-split, sdk-example, omp, claude, broken
EOF
  exit 2
}

KIT_LIB=$(cd "$(dirname "${BASH_SOURCE[0]}")/lib/acp-clients" && pwd -P)
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
clients=() agents=() out='' keep='' expect='' rescore=''
while [ $# -gt 0 ]; do
  case $1 in
    --client | --agent | --out | --expect)
      [ $# -ge 2 ] || { echo "harness-acp-clients: $1 needs a value" >&2 && usage; } ;;&
    --client) IFS=, read -ra clients <<<"$2" && shift 2 ;;
    --agent) IFS=, read -ra agents <<<"$2" && shift 2 ;;
    --out) out=$2 && shift 2 ;;
    --expect) expect=$2 && shift 2 ;;
    --keep) keep=1 && shift ;;
    --rescore) rescore=1 && shift ;;
    -h | --help) usage ;;
    *) echo "harness-acp-clients: unknown argument $1" >&2 && usage ;;
  esac
done
if [ -n "$rescore" ]; then
  [ ${#clients[@]} -eq 0 ] && [ ${#agents[@]} -eq 0 ] && [ -n "$out" ] && [ -d "$out" ] || usage
else
  [ ${#clients[@]} -gt 0 ] && [ ${#agents[@]} -gt 0 ] || usage
fi
for c in "${clients[@]}"; do
  [ -f "$KIT_LIB/$c.sh" ] || { echo "harness-acp-clients: no client $c (no $KIT_LIB/$c.sh)" >&2 && exit 2; }
done
for a in "${agents[@]}"; do
  case $a in
    sdk-example | omp | claude | broken) ;;
    legion | legion-split)
      [ -f "$KIT_LIB/legion.sh" ] || { echo "harness-acp-clients: agent $a needs $KIT_LIB/legion.sh, which this tree does not have" >&2 && exit 2; } ;;
    *) echo "harness-acp-clients: no agent $a" >&2 && exit 2 ;;
  esac
done
[ -z "$expect" ] || [ -f "$expect" ] || { echo "harness-acp-clients: no expect file $expect" >&2 && exit 2; }
for tool in tmux jq go; do
  command -v "$tool" >/dev/null || { echo "harness-acp-clients: needs $tool on PATH" >&2 && exit 2; }
done

# The calling session's Oh My Pi session, Envoy and Dispatch identity reach no client and no
# agent: an Oh My Pi agent that inherited them would write into the caller's own session.
dropped=()
for name in $(compgen -e); do
  case $name in
    PI_SESSION_FILE | PI_SESSION_ID | PI_TOOL_CALL_ID | OMP_SESSION_* | ENVOY_* | DISPATCH_*) dropped+=("$name") ;;
  esac
done
[ ${#dropped[@]} -eq 0 ] || unset "${dropped[@]}"

cache=${XDG_CACHE_HOME:-$HOME/.cache}/legion-acp-clients
mkdir -p "$cache"
[ -n "$out" ] || out=$(mktemp -d)
mkdir -p "$out"
out=$(cd "$out" && pwd -P)
KIT_ACTOR=${ACP_KIT_ACTOR:-person:terminal-kit@example.com}
[ ${#dropped[@]} -eq 0 ] || echo "the run dropped these variables of the caller's environment: ${dropped[*]}" >>"$out/notes.txt"

# One harness executable per output directory. A rescore runs none.
legion=${ACP_KIT_HARNESS_LEGION:-$out/bin/legion-harness}
if [ -z "$rescore" ] && [ ! -x "$legion" ]; then
  [ -z "${ACP_KIT_HARNESS_LEGION:-}" ] || { echo "harness-acp-clients: $legion is not executable" >&2 && exit 2; }
  mkdir -p "$out/bin"
  go -C "$repo/packages/daemon" build -o "$legion" ./cmd/legion-harness
fi
export ACP_KIT_HARNESS_LEGION=$legion

kit_npm_install() {
  mkdir -p "$1" && npm install --prefix "$1" --no-audit --no-fund --ignore-scripts "$2" >&2
}

sdk_example_bin() {
  local dir=$cache/sdk-example-agent-0.20.0
  [ -x "$dir/bin/agent" ] || (cd "$cache" && GOBIN=$dir/bin go install github.com/coder/acp-go-sdk/example/agent@v0.20.0 >&2)
  echo "$dir/bin/agent"
}

claude_bin() {
  local dir=$cache/claude-agent-acp-0.118.1
  [ -x "$dir/node_modules/.bin/claude-agent-acp" ] || kit_npm_install "$dir" @agentclientprotocol/claude-agent-acp@0.118.1
  echo "$dir/node_modules/.bin/claude-agent-acp"
}

# The lines agent.sh runs before its tap: the agent's own environment, then `set --` its argv.
agent_lines() {
  local agent=$1 pair=$2
  case $agent in
    sdk-example) printf 'set -- %q\n' "$(sdk_example_bin)" ;;
    broken) printf 'set -- sh -c %q %q\n' 'printf "not json\n"; exec "$0"' "$(sdk_example_bin)" ;;
    legion | legion-split) legion_agent_lines "$agent" "$pair" "$work" ;;
    omp)
      # Oh My Pi gets an environment of its own: in a Legion pod the rest of the pod's environment
      # kept its initialize answer 20 to 30 s away, past Nori's 15 s and acp-tui's 30 s, where with
      # these variables alone it answered in 5 to 10 s. An overlay turns off the profile's memory
      # backend, so the agent under test neither recalls from nor writes to the operator's banks.
      mkdir -p "$pair/agent-home/omp-sessions"
      printf 'memory:\n  backend: "off"\n' >"$pair/agent-home/omp-config.yml"
      local omp_env=() name
      for name in HOME PATH TERM LANG TMPDIR OMP_PROFILE PI_CODING_AGENT_DIR OMP_SKIP_SETUP; do
        [ -z "${!name+set}" ] || omp_env+=("$name=${!name}")
      done
      printf 'set -- env -i'
      printf ' %q' "${omp_env[@]}"
      printf ' %q acp --no-extensions --no-skills --no-rules --no-context-files --config=%q --session-dir %q\n' \
        "${ACP_KIT_OMP:-omp}" "$pair/agent-home/omp-config.yml" "$pair/agent-home/omp-sessions" ;;
    claude)
      mkdir -p "$pair/agent-home/claude"
      printf 'export CLAUDE_CONFIG_DIR=%q\n' "$pair/agent-home/claude"
      [ -z "${ACP_KIT_ANTHROPIC_BASE_URL:-}" ] || printf 'export ANTHROPIC_BASE_URL=%q\n' "$ACP_KIT_ANTHROPIC_BASE_URL"
      [ -z "${ACP_KIT_ANTHROPIC_KEY_FILE:-}" ] || printf 'ANTHROPIC_API_KEY=$(cat %q) && export ANTHROPIC_API_KEY\n' "$ACP_KIT_ANTHROPIC_KEY_FILE"
      [ -z "${ACP_KIT_CLAUDE_MODEL:-}" ] || printf 'export ANTHROPIC_MODEL=%q\n' "$ACP_KIT_CLAUDE_MODEL"
      [ -z "${ACP_KIT_ANTHROPIC_HEADERS:-}" ] || printf 'export ANTHROPIC_CUSTOM_HEADERS=%q\n' "$ACP_KIT_ANTHROPIC_HEADERS"
      printf 'set -- %q\n' "$(claude_bin)" ;;
  esac
}

# The start time of a process, from /proc/<pid>/stat, so a pid the kernel reused never passes for
# the process the kit started.
starttime() { sed 's/.*) //' "/proc/$1/stat" 2>/dev/null | cut -d' ' -f20; }
alive() {
  local pid st
  read -r pid st <"$1" 2>/dev/null || return 1
  [ -n "$pid" ] && [ "$(starttime "$pid")" = "$st" ]
}

run_pair() {
  local client=$1 agent=$2 rc=0
  local pair=$out/$client-$agent
  [ ! -e "$pair" ] || { echo "harness-acp-clients: $pair already holds a run" >&2 && return 1; }
  mkdir -p "$pair"/{panes,steps,pids,client,work,agent-home}
  # A tmux server reads its options when it starts, and a pane keeps the history limit it was
  # made with.
  echo 'set-option -g history-limit 100000' >"$pair/tmux.conf"
  (
    set -euo pipefail
    # Whatever ends the pair, an error, Ctrl-C or the end of its steps, stops its tmux server (the
    # client, behind it the agent) and any tap or agent the pid files name that still runs.
    pair_cleanup() {
      local f
      tmux -S "$pair/tmux.sock" kill-server 2>/dev/null || true
      for f in "$pair"/pids/*.tap "$pair"/pids/*.agent "$pair"/pids/*.agent-part; do
        if [ -e "$f" ] && alive "$f"; then kill -TERM "$(cut -d' ' -f1 "$f")" 2>/dev/null || true; fi
      done
    }
    trap pair_cleanup EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM HUP
    # shellcheck source=/dev/null
    source "$KIT_LIB/$client.sh"
    work=$(cd "$pair/work" && pwd -P)
    # shellcheck disable=SC2034 # the adapter's functions read KIT_CLIENT_DIR and KIT_CLIENT_BIN
    KIT_CLIENT_DIR=$pair/client
    has() { declare -F "$1" >/dev/null; }
    ! has client_tmux_options || client_tmux_options >>"$pair/tmux.conf"

    prefix=$cache/$client-$(client_version)
    if [ ! -s "$prefix/.kit-bin" ]; then
      echo "harness-acp-clients: installing $client $(client_version) into $prefix" >&2
      bin=$(client_install "$prefix") && [ -n "$bin" ] && echo "$bin" >"$prefix/.kit-bin" ||
        { echo "harness-acp-clients: the install of $client failed" >&2 && exit 1; }
    fi
    # shellcheck disable=SC2034
    KIT_CLIENT_BIN=$(cat "$prefix/.kit-bin")
    jq -n --arg n "$client" --arg v "$(client_version)" --arg k "$(client_kind)" --arg l "$(client_licence)" \
      --arg r "$(client_released)" '{($n): {version: $v, kind: $k, licence: $l, released: $r}}' >"$pair/client.json"

    mapfile -t client_envs < <(client_env "$pair/client")
    # agent.sh gives the agent back what client_env changed, and the kit's PATH, since a client may
    # hand its agent another environment than its own.
    {
      echo '#!/bin/sh'
      printf 'export PATH=%q\n' "$PATH"
      for kv in "${client_envs[@]}"; do
        name=${kv%%=*}
        if [ -n "${!name+set}" ]; then printf 'export %s=%q\n' "$name" "${!name}"; else printf 'unset %s\n' "$name"; fi
      done
      agent_lines "$agent" "$pair" || exit 1
      cat <<EOF
pair=$(printf %q "$pair")
run=\$(sed -n 1p "\$pair/run") inject=\$(sed -n 2p "\$pair/run")
base=tap-\$run && [ "\$run" = run1 ] && base=tap
name=\$base n=1
until mkdir "\$pair/pids/\$name.claim" 2>/dev/null; do n=\$((n + 1)) && name=\$base-\$n; done
echo \$\$ "\$(sed 's/.*) //' /proc/\$\$/stat | cut -d' ' -f20)" >"\$pair/pids/\$name.tap"
printf '=== %s %s\n' "\$(date -u +%Y-%m-%dT%H:%M:%SZ)" "\$name" >>"\$pair/agent.stderr"
exec $(printf %q "$legion") tap --log "\$pair/\$name.jsonl" \${inject:+--inject "after-response:session/prompt=\$inject"} -- \\
  sh -c 'echo \$\$ "\$(sed "s/.*) //" /proc/\$\$/stat | cut -d" " -f20)" >"\$0" && exec "\$@"' "\$pair/pids/\$name.agent" "\$@" 2>>"\$pair/agent.stderr"
EOF
    } >"$pair/agent.sh"
    chmod +x "$pair/agent.sh"
    agent_cmd=$pair/agent.sh

    holds_turn=false turn_timeout=60
    case $agent in omp | claude | legion | legion-split) holds_turn=true turn_timeout=240 ;; esac
    nonce=$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
    n1=${nonce}a n2=${nonce}b n3=${nonce}c
    p2="Reply with the word ok-$n1."
    p3="Run sleep 20 with your shell tool, then reply done-$n1."
    p3b="Also reply extra-$n1."

    tmx() { tmux -S "$pair/tmux.sock" -f "$pair/tmux.conf" "$@"; }
    pane() { tmx capture-pane -p -J -S - -t kit 2>/dev/null || true; }
    client_exited() { pane | grep -q '^kit-client-exited '; }
    # Sends each word of $1 as one tmux key, 0.3 s apart; the word kit-wait waits 2 s instead, for
    # a picker that fills from the agent.
    send_keys() {
      local key
      for key in $1; do
        if [ "$key" = kit-wait ]; then sleep 2; else tmx send-keys -t kit "$key" && sleep 0.3; fi
      done
    }
    submit_keys=${ACP_KIT_SUBMIT_KEY:-$(client_keys_submit)}
    submit() { tmx send-keys -t kit -l "$1" && sleep 0.5 && send_keys "${2:-$submit_keys}"; }
    matches() { grep -Eq -- "$1"; }

    # Waits until the pane matches $1, and not $2 where given; 1 at the deadline or when the client
    # exits.
    wait_pane() {
      local want=$1 timeout=$2 avoid=${3:-} deadline text
      deadline=$((SECONDS + timeout))
      while :; do
        text=$(pane)
        if matches "$want" <<<"$text" && { [ -z "$avoid" ] || ! matches "$avoid" <<<"$text"; }; then return 0; fi
        { client_exited || [ $SECONDS -ge $deadline ]; } && return 1
        sleep 0.5
      done
    }
    busy=''
    has client_busy_pattern && busy=$(client_busy_pattern)
    # A wait that runs to its deadline is printed on stderr with the pair and the step, and noted in
    # the step's notes.timeouts, which score.jq carries into the observed of the items that rest on
    # the step.
    timed_out() {
      local what=$1
      # A wait that ended because the client exited did not run its full time.
      client_exited && what="$what: it ended early because the client exited"
      echo "harness-acp-clients: $client-$agent $step: $what" >&2
      notes=$(jq -c --arg w "$what" '.timeouts = ((.timeouts // []) + [$w])' <<<"$notes")
    }
    wait_idle() { wait_pane "$(client_idle_pattern)" "$1" "$busy" || { timed_out "idle pattern not seen (wait of $1 s)"; return 1; }; }

    # The tap records since the step began, each with its file and line: slice moves the step's
    # marks on, peek leaves them.
    declare -A mark=()
    records() {
      local f s n
      for f in "$pair"/tap*.jsonl; do
        [ -e "$f" ] || continue
        s=${mark[$f]:-0} n=$(wc -l <"$f")
        [ "$n" -gt "$s" ] || continue
        sed -n "$((s + 1)),${n}p" "$f" | jq -nRc --arg f "${f##*/}" --argjson s "$s" \
          'foreach inputs as $l (0; . + 1; ($l | try fromjson catch null) as $r | if $r then {file: $f, line: ($s + .)} + $r else empty end)'
        [ "$1" = peek ] || mark[$f]=$n
      done
    }

    step='' run='' notes='{}'
    step_begin() { step=$1 notes='{}'; }
    note() { notes=$(jq -c --arg k "$1" --argjson v "$2" '.[$k] = $v' <<<"$notes"); }
    step_end() {
      pane >"$pair/panes/$step.txt"
      records slice >"$pair/steps/$step.records.jsonl"
      jq -n --arg step "$step" --arg run "$run" --argjson notes "$notes" --rawfile pane "$pair/panes/$step.txt" \
        --slurpfile records "$pair/steps/$step.records.jsonl" \
        '{step: $step, run: $run, notes: $notes, records: $records, pane: $pane, pane_file: "panes/\($step).txt"}' \
        >"$pair/steps/$step.json"
      echo "$step" >>"$pair/steps/order"
    }

    launch() {
      printf '%s\n%s\n' "$1" "$2" >"$pair/run"
      run=$1
      tmx kill-session -t kit 2>/dev/null || true
      local envs=''
      [ ${#client_envs[@]} -eq 0 ] || envs="env $(printf '%q ' "${client_envs[@]}")"
      tmx new-session -d -s kit -x 140 -y 42 -c "$work" "$envs $3; echo kit-client-exited \$?; exec sleep 86400"
    }
    launch_ready() {
      launch "$@"
      if wait_pane "$(client_ready_pattern)" 120; then note ready true; else note ready false && timed_out "ready pattern not seen (wait of 120 s)"; fi
    }
    # Waits until the agent has answered a session/new, session/load or session/resume, so that no
    # prompt is typed into a client whose screen is up while its agent still starts.
    wait_session() {
      local deadline=$((SECONDS + $1))
      while :; do
        if records peek | jq -se 'map(select(.frame != null)) as $r
          | any($r[]; .dir == "c2a" and .frame.id != null and (.frame.method | IN("session/new", "session/load", "session/resume"))
              and (. as $q | any($r[]; .dir == "a2c" and .file == $q.file and (.frame | has("method") | not)
                and .frame.id == $q.frame.id and .frame.result != null)))' >/dev/null; then
          note session true && wait_idle 20 || true
          return 0
        fi
        if client_exited || [ $SECONDS -ge $deadline ]; then note session false && timed_out "no session answered (wait of $1 s)" && return 1; fi
        sleep 1
      done
    }

    # Presses the keys for each of the agent's requests that waits for a person (a permission or an
    # elicitation) and has no answer in the tap yet, once per request every 10 s; answers 0 when it
    # pressed any.
    declare -A pressed=()
    answer_requests() {
      local key method mode keys any=1
      while IFS=$'\t' read -r key method mode; do
        [ -n "$key" ] || continue
        [ $((SECONDS - ${pressed[$key]:-0})) -ge 10 ] || continue
        keys=''
        case $method in
          session/request_permission) keys=$(client_keys_permit) ;;
          elicitation/create) if has client_keys_elicit; then keys=$(client_keys_elicit "$mode"); else keys=Escape; fi ;;
        esac
        [ -n "$keys" ] || continue
        pressed[$key]=$SECONDS any=0
        send_keys "$keys"
      done < <(records peek | jq -rs '(map(select(.frame != null))) as $r | $r[]
        | select(.dir == "a2c" and .frame.method != null and .frame.id != null) | . as $q
        | select(any($r[]; .dir == "c2a" and .file == $q.file and (.frame | has("method") | not) and .frame.id == $q.frame.id) | not)
        | "\(.file):\(.frame.id | tostring)\t\(.frame.method)\t\(.frame.params.mode // "")"')
      return $any
    }

    # Answers the agent's requests on the way, and waits until every prompt of the step has its
    # answer: 0 when all have one, 1 at the deadline, 2 when the step sent no prompt within 60 s
    # (acpx starts two Node processes and the agent before its prompt goes out), 3 when the client
    # exited.
    wait_turns() {
      local deadline=$((SECONDS + $1)) started=$SECONDS state
      while :; do
        answer_requests || true
        state=$(records peek | jq -rs '(map(select(.frame != null))) as $r
          | (map(select(.dir == "exit") | .file)) as $ended
          | [$r[] | select(.dir == "c2a" and .frame.method == "session/prompt" and .frame.id != null)] as $p
          | [$p[] | . as $q | select(($ended | index($q.file)) == null)
              | select(any($r[]; .dir == "a2c" and .file == $q.file and (.frame | has("method") | not) and .frame.id == $q.frame.id) | not)] as $open
          | "\($p | length) \($open | length)"')
        set -- $state
        [ "$1" -gt 0 ] && [ "$2" -eq 0 ] && return 0
        [ "$1" -eq 0 ] && [ $((SECONDS - started)) -ge 60 ] && return 2
        client_exited && return 3
        [ $SECONDS -ge $deadline ] && return 1
        sleep 0.5
      done
    }
    # Waits, answering the agent's requests on the way, until the shell tool that S3 and S4 ask for
    # runs, so the key that follows reaches the running turn and not a permission dialog that opens
    # under it. Oh My Pi reports the tool's tool_call_update as in_progress; claude-agent-acp sends
    # the tool_call and updates with no status, so for it a tool_call with no request open for 1 s
    # counts. At least 3 s, at most $1 s; 1 when the tool never ran.
    wait_tool() {
      local start=$SECONDS quiet='' state
      while [ $((SECONDS - start)) -lt "$1" ]; do
        if answer_requests; then
          quiet='' && sleep 1.5 && continue
        fi
        state=$(records peek | jq -rs '(map(select(.frame != null))) as $r
          | ([$r[] | select(.dir == "a2c" and .frame.method == "session/update") | .frame.params.update]) as $u
          | ([$r[] | select(.dir == "a2c" and (.frame.method == "session/request_permission" or .frame.method == "elicitation/create")) | . as $q
              | select(any($r[]; .dir == "c2a" and .file == $q.file and (.frame | has("method") | not) and .frame.id == $q.frame.id) | not)] | length) as $open
          | if any($u[]; .sessionUpdate == "tool_call_update" and .status == "in_progress") then "running"
            elif $open == 0 and any($u[]; .sessionUpdate == "tool_call") then "called" else "wait" end')
        if [ $((SECONDS - start)) -ge 3 ]; then
          case $state in
            running) sleep 1 && return 0 ;;
            called)
              [ -n "$quiet" ] || quiet=$SECONDS
              [ $((SECONDS - quiet)) -lt 1 ] || return 0 ;;
            *) quiet='' ;;
          esac
        fi
        sleep 0.5
      done
      return 1
    }
    turn() {
      local rc=0
      wait_turns "$1" || rc=$?
      note turns "$(jq -n --argjson rc $rc '["answered", "deadline", "no prompt", "client exited"][$rc]')"
      case $rc in
        1) timed_out "a prompt had no answer within $1 s" ;;
        2) timed_out "no prompt was sent within 60 s" ;;
        3) timed_out "the turn did not end" ;;
      esac
      wait_idle 20 || true
    }
    # Whether the step's first session/prompt has its answer in the tap now: true, false, or null
    # when the step has sent none; noted right before S3's second submit and S4's cancel key, so the
    # scorer judges those keys against the turn as it stood when they were pressed.
    first_answered() {
      records peek | jq -rs '(map(select(.frame != null))) as $r
        | (first($r[] | select(.dir == "c2a" and .frame.method == "session/prompt" and .frame.id != null)) // null) as $p
        | if $p == null then "null"
          else any($r[]; .dir == "a2c" and .file == $p.file and (.frame | has("method") | not) and .frame.id == $p.frame.id) | tostring end'
    }
    # The pane a second after a key, so a row that says the key did nothing shows what the screen did.
    after_key_pane() {
      sleep 1
      pane >"$pair/panes/$step-after-key.txt"
      note after_key_pane "\"panes/$step-after-key.txt\""
    }

    # The agent processes a run started, by their pid files, and whether its logs hold their exit.
    run_names() {
      local f base=tap-$1
      [ "$1" = run1 ] && base=tap
      for f in "$pair/pids/$base".agent "$pair/pids/$base"-[0-9]*.agent; do [ -e "$f" ] && basename "$f" .agent; done
      true
    }
    # Quits the client and measures how soon its agents are gone. A client whose first quit key asks
    # for a second (client_quit_again_pattern) gets client_keys_quit_again once, and only when its
    # pane asks: a second key sent blind after a clean exit would reach the pane's sleep.
    quit_step() {
      step_begin "$1"
      local names t0 now gone='' exits='' exited='' name all again='' again_pattern=''
      has client_quit_again_pattern && again_pattern=$(client_quit_again_pattern)
      mapfile -t names < <(run_names "$run")
      if client_exited; then
        note quit "$(jq -n --argjson n ${#names[@]} '{client_already_exited: true, agents: $n}')"
      else
        t0=$EPOCHREALTIME
        send_keys "$(client_keys_quit)"
        while :; do
          now=$(awk -v a="$t0" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.2f", b - a }')
          if [ -n "$again_pattern" ] && [ -z "$again" ] && [ -z "$exited" ] && pane | matches "$again_pattern"; then
            again=$now
            send_keys "$(client_keys_quit_again)"
          fi
          if [ -z "$gone" ] && [ ${#names[@]} -gt 0 ]; then
            all=1
            for name in "${names[@]}"; do alive "$pair/pids/$name.agent" && all=''; done
            [ -z "$all" ] || gone=$now
          fi
          if [ -z "$exits" ] && [ ${#names[@]} -gt 0 ]; then
            all=1
            for name in "${names[@]}"; do grep -q '"dir":"exit"' "$pair/$name.jsonl" 2>/dev/null || all=''; done
            [ -z "$all" ] || exits=$now
          fi
          [ -n "$exited" ] || ! client_exited || exited=$now
          { [ -n "$gone" ] && [ -n "$exited" ]; } && break
          awk -v n="$now" 'BEGIN { exit !(n >= 10) }' && break
          sleep 0.2
        done
        [ -n "$exited" ] || timed_out "the quit keys did not end the client within 10 s"
        note quit "$(jq -n --argjson n ${#names[@]} --arg g "$gone" --arg x "$exits" --arg c "$exited" --arg a "$again" \
          '{agents: $n, agent_gone_s: ($g | tonumber? // null), exit_record_s: ($x | tonumber? // null), client_exited_s: ($c | tonumber? // null), second_key_s: ($a | tonumber? // null)}')"
      fi
      step_end
      tmx kill-session -t kit 2>/dev/null || true
    }

    session_id() {
      jq -rs '(map(select(.frame != null))) as $r
        | (first($r[] | select(.dir == "c2a" and .frame.method == "session/new")) // null) as $n
        | (if $n then first($r[] | select(.dir == "a2c" and .file == $n.file and .frame.id == $n.frame.id) | .frame.result.sessionId // empty) else empty end)
          // first($r[] | select(.dir == "c2a" and .frame.method == "session/prompt") | .frame.params.sessionId)
          // empty' "$pair/steps/s1.records.jsonl" "$pair/steps/s2.records.jsonl" | head -n 1
    }

    # Run 1: S1 to S4.
    step_begin s1
    launch_ready run1 '' "$(client_launch "$agent_cmd" "$work")"
    wait_session 120 || true
    step_end
    step_begin s2
    submit "$p2"
    turn "$turn_timeout"
    step_end
    if [ "$holds_turn" = true ]; then
      step_begin s3
      submit "$p3"
      if wait_tool 45; then note tool true; else note tool false && timed_out "the shell tool did not run within 45 s"; fi
      busy_keys=$submit_keys
      if [ -z "${ACP_KIT_SUBMIT_KEY:-}" ] && has client_keys_submit_busy; then busy_keys=$(client_keys_submit_busy); fi
      note first_answered "$(first_answered)"
      submit "$p3b" "$busy_keys"
      after_key_pane
      turn "$turn_timeout"
      step_end
      step_begin s4
      submit "$p3"
      if wait_tool 45; then note tool true; else note tool false && timed_out "the shell tool did not run within 45 s"; fi
      note first_answered "$(first_answered)"
      send_keys "$(client_keys_cancel)"
      after_key_pane
      turn "$turn_timeout"
      step_end
    fi

    # S6 runs before S5, so the session S2 made is the newest in every client's own list.
    quit_step s6-quit
    sid=$(session_id)
    probe_id=''
    case $agent in
      legion | legion-split)
        [ -n "$sid" ] || { echo "harness-acp-clients: no session to list or reopen" >&2; exit 1; }
        case $client in
          nori | acp-tui)
            probe_id=$(legion_catalog_probe "$pair" "$work") || { cat "$pair/catalog-probe.stderr" >&2; exit 1; }
            ;;
        esac
        legion_list "$pair" "$work" || { cat "$pair/session-list.stderr" >&2; exit 1; }
        if [ "$agent" = legion-split ]; then
          legion_stop_parts "$pair" || exit 1
          legion_start_parts "$pair" "$work" || exit 1
        fi
        ;;
    esac
    if [ -n "$probe_id" ] && has client_launch_catalog; then
      step_begin s6-catalog
      launch s6-catalog '' "$(client_launch_catalog "$agent_cmd" "$work")"
      deadline=$((SECONDS + 20))
      until records peek | jq -se --arg id "$probe_id" 'any(.[]; .dir == "a2c" and any(.frame.result.sessions[]?; .sessionId == $id))' >/dev/null; do
        { client_exited || [ "$SECONDS" -ge "$deadline" ]; } && break
        sleep 0.3
      done
      wait_pane 'Catalog-only terminal probe' 5 || true
      step_end
      # The catalog check does not select or open a session; the independent S6 run does.
      tmx kill-session -t kit 2>/dev/null || true
    fi
    reopen_saved() {
      local stage=$1 attach picker cmd ready
      attach=$(client_launch "$agent_cmd" "$work" "$sid") || return 1
      picker=$(client_keys_resume_picker)
      if [ -n "$attach" ]; then
        note path '"flag"'
        [ "$(client_kind)" = headless ] && note path '"store"'
        launch_ready "$stage" '' "$attach"
      elif [ -n "$picker" ]; then
        note path '"picker"'
        cmd=$(client_launch "$agent_cmd" "$work")
        has client_launch_picker && cmd=$(client_launch_picker "$agent_cmd" "$work")
        ready=$(client_ready_pattern)
        has client_picker_ready_pattern && ready=$(client_picker_ready_pattern)
        launch "$stage" '' "$cmd"
        wait_pane "$ready" 120 || timed_out "picker ready pattern not seen within 120 s"
        pane >"$pair/panes/$stage-picker.txt"
        if [ -n "$probe_id" ]; then
          if grep -Eq 'Conversation[[:space:]]+Updated[[:space:]]+Branch' "$pair/panes/$stage-picker.txt" &&
            ! grep -Eq -- "$probe_id|Catalog-only terminal probe" "$pair/panes/$stage-picker.txt"; then
            note local_picker_excludes_catalog_probe true
          else
            note local_picker_excludes_catalog_probe false
          fi
        fi
        note catalog_before_selection "$(records peek | jq -rs '[.[] | select(.dir == "c2a" and .frame.method == "session/list")] | length')"
        send_keys "$picker"
        if wait_pane "$(client_ready_pattern)" 120; then note ready true; else note ready false && timed_out "ready pattern not seen after the picker"; fi
      else
        note path '"none"'
        return 1
      fi
      [ "$(client_kind)" = headless ] || wait_session 90 || true
      wait_idle 20 || true
      return 0
    }
    step_begin s6
    reopened=false
    if [ -n "$sid" ] && reopen_saved s6; then reopened=true; fi
    step_end
    case $agent in
      legion | legion-split)
        if [ "$reopened" = true ]; then
          step_begin s6-continue
          submit "Continue this session and reply."
          turn "$turn_timeout"
          step_end
        fi
        ;;
    esac
    if [ "$reopened" = true ]; then quit_step s6-end; fi

    case "$agent:$client" in
      legion:nori | legion-split:nori | legion:acp-tui | legion-split:acp-tui)
        if [ -n "${ACP_KIT_HISTORYFIXTURE:-}" ]; then
          "$ACP_KIT_HISTORYFIXTURE" --dsn-file "$pair/agent-home/dsn" --owner "$KIT_ACTOR" \
            --existing-session "$sid" --mib 200 --copy >"$pair/history-session-id" 2>"$pair/historyfixture.log" ||
            { cat "$pair/historyfixture.log" >&2; exit 1; }
          step_begin s7
          t0=$EPOCHREALTIME
          if reopen_saved s7; then
            note elapsed_s "$(awk -v a="$t0" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.3f", b - a }')"
            step_end
            quit_step s7-end
          else
            step_end
          fi
        fi
        step_begin s8-start
        if reopen_saved s8-start; then
          step_end
          step_begin s8-crash
          submit "$p3 Recovery check."
          if wait_tool 45; then note tool true; else note tool false; fi
          call=$(records peek | jq -rs 'first(.[] | select(.dir == "a2c" and .frame.params.update.status == "in_progress") | .frame.params.update.toolCallId) // empty')
          planned=$(records peek | jq -rs --arg id "$call" 'first(.[] | select(.dir == "a2c"
            and .frame.params.update.sessionUpdate == "tool_call" and .frame.params.update.toolCallId == $id)
            | .frame.params._meta["dev.theorem.legion/seq"]) // empty')
          pane_pid=$(tmx display-message -p -t kit '#{pane_pid}') || exit 1
          group=$(ps -o pgid= -p "$pane_pid" | tr -d ' ') || exit 1
          if [ -n "$call" ] && [ -n "$planned" ] && [ "$group" = "$pane_pid" ] && kill -KILL -- "-$group"; then
            note killed true
            note call "$(jq -nc --arg id "$call" '$id')"
          fi
          step_end
          step_begin s8
          if reopen_saved s8; then
            deadline=$((SECONDS + 75))
            result_seq=''
            while [ "$SECONDS" -lt "$deadline" ]; do
              result_seq=$(records peek | jq -rs --arg call "$call" --arg sid "$sid" 'first(.[] | select(.dir == "a2c"
                 and .frame.params.sessionId == $sid and .frame.params.update.toolCallId == $call
                 and (.frame.params.update.status | IN("completed", "failed")))
                 | .frame.params._meta["dev.theorem.legion/seq"]) // empty')
              [ -z "$result_seq" ] || break
              client_exited && break
              sleep 0.5
            done
            wait_idle 8 || true
            step_end
            step_begin s8-continue
            if [ -n "$planned" ] && [ -n "$result_seq" ] &&
              terminal=$(legion_wait_recovered "$pair" "$sid" "$call" "$planned" "$result_seq"); then
              note prior_turn_settled true
              note terminal_outcome "$terminal"
              submit "Continue this session and reply."
              turn 20
            else
              note prior_turn_settled false
              timed_out "no readable and settled interrupted turn with a correlated outcome"
            fi
            step_end
            quit_step s8-end
          else
            step_end
          fi
        else
          step_end
        fi

        ;;
    esac

    # S5: two more runs of S1 and S2, each with frames injected after the first answer.
    step_begin s5a
    launch_ready s5a "$KIT_LIB/inject/legion-ext.jsonl" "$(client_launch "$agent_cmd" "$work")"
    wait_session 120 || true
    submit "Reply with the word ok-$n2."
    turn "$turn_timeout"
    sleep 3
    step_end
    step_begin s5a-next
    submit "Reply with the word again-$n2."
    turn "$turn_timeout"
    step_end
    quit_step s5a-quit
    step_begin s5b
    launch_ready s5b "$KIT_LIB/inject/acp-new.jsonl" "$(client_launch "$agent_cmd" "$work")"
    wait_session 120 || true
    submit "Reply with the word ok-$n3."
    turn "$turn_timeout"
    sleep 3
    step_end
    quit_step s5b-quit

    pair_cleanup

    steps=()
    while read -r s; do steps+=("$pair/steps/$s.json"); done <"$pair/steps/order"
    touch "$pair/agent.stderr" "$pair/session-list.jsonl"
    jq -n --arg client "$client" --arg version "$(client_version)" --arg kind "$(client_kind)" --arg agent "$agent" \
      --argjson holds "$holds_turn" --arg work "$work" --arg n1 "$n1" --arg n2 "$n2" --arg n3 "$n3" \
      --arg p2 "$p2" --arg probe "$probe_id" --rawfile stderr "$pair/agent.stderr" --slurpfile catalog "$pair/session-list.jsonl" --slurpfile steps <(cat "${steps[@]}") \
      '{client: $client, client_version: $version, client_kind: $kind, agent: $agent, holds_turn: $holds,
        workdir: $work, nonces: {run1: $n1, s5a: $n2, s5b: $n3}, prompts: {s2: $p2}, catalog: $catalog, catalog_probe: $probe,
        agent_stderr: ($stderr | .[-8192:]), steps: ($steps | map({(.step): .}) | add)}' >"$pair/evidence.json"
    jq -f "$KIT_LIB/score.jq" "$pair/evidence.json" >"$pair/rows.json"
  ) || rc=$?
  [ -n "$keep" ] || [ ! -d "$pair/client" ] || rm -rf -- "$pair/client"
  return $rc
}

# The legion agents share one cluster and mock model for the run (lib/acp-clients/legion.sh),
# stopped by their pids when the kit exits.
for a in "${agents[@]}"; do
  case $a in
    legion | legion-split)
      # shellcheck source=lib/acp-clients/legion.sh
      source "$KIT_LIB/legion.sh"
      legion_up "$out" || { legion_down "$out"; exit 1; }
      trap 'legion_down "$out"' EXIT
      break ;;
  esac
done

failed=()
for c in "${clients[@]}"; do
  for a in "${agents[@]}"; do
    echo "harness-acp-clients: $c with $a into $out/$c-$a" >&2
    # A pair stopped by Ctrl-C exits 130 from its INT trap; that stops the kit, not just the pair.
    run_pair "$c" "$a" || { rc=$?; [ "$rc" -ne 130 ] || exit 130; failed+=("$c-$a"); }
  done
done
if [ -n "$rescore" ]; then
  shopt -s nullglob
  for evidence in "$out"/*/evidence.json; do
    # A scorer that fails must stop the rescore: the old rows would otherwise stand as the new ones.
    jq -f "$KIT_LIB/score.jq" "$evidence" >"${evidence%/*}/rows.json.new" && mv "${evidence%/*}/rows.json.new" "${evidence%/*}/rows.json" ||
      { echo "harness-acp-clients: scoring $evidence failed" >&2 && exit 1; }
  done
  shopt -u nullglob
fi

# The matrix holds the rows of every pair of this output directory, earlier invocations' among them.
# Each file is written whole, then moved into place, so invocations that share an output directory
# never leave one half written.
publish() {
  local tmp
  tmp=$(mktemp "$out/.$1.XXXXXX") && cat >"$tmp" && mv "$tmp" "$out/$1"
}
shopt -s nullglob
rows=("$out"/*/rows.json)
metas=("$out"/*/client.json)
shopt -u nullglob
jq -s 'add // []' "${rows[@]}" </dev/null | publish matrix.json
jq -s 'add // {}' "${metas[@]}" </dev/null | publish clients.json

# The screen clients ranked by PASS among C1 to C11 over their omp and claude runs; ties go to C8
# PASS, then C5 = steer, then an Apache-2.0 or MIT licence, then the newer release.
jq --slurpfile meta "$out/clients.json" '
  ($meta[0]) as $m
  # The client E6 pins drives the Legion harness, so the harness agents rank when the matrix has
  # them (coordinator, 2026-12-20), and the omp and claude stand-ins otherwise, decided once for the
  # whole matrix: a client with no ranked rows shows no agents and 0. No apostrophes here.
  | (if any(.[]; .agent == "legion" or .agent == "legion-split") then ["legion", "legion-split"] else ["omp", "claude"] end) as $ranked
  | [group_by(.client)[] | .[0].client as $c | select($m[$c].kind == "tui")
     | map(select(.agent as $a | $ranked | index($a))) as $rs
     | {client: $c, client_version: $m[$c].version, licence: $m[$c].licence, released: $m[$c].released, ranked_on: $ranked,
        agents: ($rs | map(.agent) | unique),
        pass: ($rs | map(select(.result == "PASS" and (.item | ltrimstr("C") | tonumber) <= 11)) | length),
        # The PASS rule of C10 comes from the kit (score.jq), not the plan, so the count without
        # it stands beside the rank. No apostrophe here: this program is a single-quoted string.
        pass_without_c10: ($rs | map(select(.result == "PASS" and .item != "C10" and (.item | ltrimstr("C") | tonumber) <= 11)) | length),
        c8_pass: ($rs | map(select(.item == "C8" and .result == "PASS")) | length),
        c5_steer: ($rs | map(select(.item == "C5" and .observed.class? == "steer")) | length),
        open_licence: (if $m[$c].licence == "Apache-2.0" or $m[$c].licence == "MIT" then 1 else 0 end)}]
  | sort_by([.pass, .c8_pass, .c5_steer, .open_licence, .released]) | reverse
  | to_entries | map({rank: (.key + 1)} + .value)' "$out/matrix.json" | publish ranking.json

jq -r '
  def cell: {"PASS": "PASS", "FAIL": "**FAIL**", "UNKNOWN": "UNKNOWN", "NA": "NA"}[.] // .;
  "# ACP client matrix", "",
  "| Client | Version | Agent | " + ([range(1; 18) | "C\(.)"] | join(" | ")) + " |",
  "| --- | --- | --- | " + ([range(1; 18) | "---"] | join(" | ")) + " |",
  (group_by([.client, .agent])[] | sort_by(.item | ltrimstr("C") | tonumber)
    | "| \(.[0].client) | \(.[0].client_version) | \(.[0].agent) | " + (map(.result | cell) | join(" | ")) + " |"),
  "", "## Observed", "",
  (sort_by(.client, .agent, (.item | ltrimstr("C") | tonumber))[]
    | "- \(.client) \(.agent) \(.item) \(.result): `\(.observed | tojson)`" + (if (.evidence | length) > 0 then " (\(.evidence | join(", ")))" else "" end))
' "$out/matrix.json" | publish matrix.md

echo "harness-acp-clients: $(jq length "$out/matrix.json") rows in $out/matrix.json; ranking in $out/ranking.json" >&2
status=0
if [ ${#failed[@]} -gt 0 ]; then
  echo "harness-acp-clients: these pairs did not run to the end: ${failed[*]}" >&2
  status=1
fi
if [ -n "$expect" ]; then
  differences=$(jq -n --slurpfile want "$expect" --slurpfile got "$out/matrix.json" '
    if ($want[0] | length) == 0 then "expectation file is empty" else
      $want[0][] as $w
      | [$got[0][] | select(.client == $w.client and .agent == $w.agent and .item == $w.item)] as $matches
      | ($matches[0] // {}) as $g
      | ($w | del(.evidence, .observed) | to_entries | all(.value == $g[.key])) as $same
      | ($w.observed // {} | to_entries | all(.value == $g.observed[.key])) as $observed
      | select(($matches | length) != 1 or ($same | not) or ($observed | not))
      | "\($w.client) \($w.agent) \($w.item): expected \($w | tojson), observed \($matches | tojson)"
    end')
  if [ -n "$differences" ]; then
    echo "harness-acp-clients: the matrix differs from $expect:" >&2
    echo "$differences" >&2
    status=1
  fi
fi
exit $status
