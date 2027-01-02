# shellcheck shell=bash
# The agents legion and legion-split of harness-acp-clients.sh: Legion's own harness, on a private
# Postgres cluster and A10's mock model, which the kit sources when a run names either agent.
#
# ACP_KIT_HARNESS_LEGION names legion-harness (legion-toolwrap must be beside
# it), and ACP_KIT_MOCKMODEL the mock model binary
# (packages/daemon/internal/agentsession/e2e/mockmodel). The cluster's binaries come from
# ACP_KIT_PG_BIN, else the newest /usr/lib/postgresql/*/bin.

# legion_up OUT starts the cluster and the mock model once for the invocation, and writes the model
# table and the agent definition the harness reads, in a directory of its own under OUT/legion/,
# since invocations that share an output directory each start their own. It sets LEGION_KIT_DIR,
# where the other functions find them and legion_down finds what to stop.
legion_up() {
  local out=$1 dir pgbin port url
  mkdir -p "$out/legion" || return 1
  dir=$(mktemp -d "$out/legion/run.XXXXXX") || return 1
  LEGION_KIT_DIR=$dir
  mkdir -p "$dir"/{agents,sock} || return 1
  : "${ACP_KIT_HARNESS_LEGION:?legion and legion-split need the legion-harness executable}"
  : "${ACP_KIT_MOCKMODEL:?legion and legion-split need ACP_KIT_MOCKMODEL, the mockmodel binary}"
  [ -x "$(dirname "$ACP_KIT_HARNESS_LEGION")/legion-toolwrap" ] ||
    { echo "harness-acp-clients: no legion-toolwrap beside $ACP_KIT_HARNESS_LEGION" >&2 && return 1; }
  pgbin=${ACP_KIT_PG_BIN:-$(find /usr/lib/postgresql -maxdepth 2 -name bin -type d 2>/dev/null | sort -V | tail -n 1)}
  [ -x "$pgbin/initdb" ] || { echo "harness-acp-clients: no initdb in ${pgbin:-/usr/lib/postgresql/*/bin}" >&2 && return 1; }
  echo "$pgbin" >"$dir/pgbin"
  "$pgbin/initdb" -D "$dir/pg" -A trust -U kit >"$dir/initdb.log" 2>&1 || { cat "$dir/initdb.log" >&2 && return 1; }
  # The cluster listens on a socket in OUT alone, on a port no other cluster of this machine uses.
  port=$(( (RANDOM % 20000) + 30000 ))
  "$pgbin/pg_ctl" -D "$dir/pg" -l "$dir/postgres.log" -w \
    -o "-p $port -k $dir/sock -c listen_addresses='' -c max_connections=200" start >/dev/null ||
    { cat "$dir/postgres.log" >&2 && return 1; }
  echo "$port" >"$dir/port"
  head -n 1 "$dir/pg/postmaster.pid" >"$dir/postgres.pid"
  "$ACP_KIT_MOCKMODEL" --scenario "${ACP_KIT_MOCK_SCENARIO:-$KIT_LIB/mock-scenario.json}" --listen 127.0.0.1:0 --record "$dir/model-requests.jsonl" \
    >"$dir/model.out" 2>"$dir/model.err" &
  echo "$!" "$(starttime "$!")" >"$dir/model.pid"
  for _ in $(seq 1 100); do
    url=$(head -n 1 "$dir/model.out" 2>/dev/null)
    [ -n "$url" ] && break
    sleep 0.1
  done
  [ -n "$url" ] || { echo "harness-acp-clients: the mock model printed no URL" >&2 && cat "$dir/model.err" >&2 && return 1; }
  echo kit >"$dir/model-token"
  printf 'providers:\n  mock:\n    api: anthropic-messages\n    base_url: %s\n    token_file: %s\n    account: kit\n    api_version: "2023-06-01"\nroles:\n  default: [mock/mock-model]\n' \
    "$url" "$dir/model-token" >"$dir/models.yaml"
  printf -- '---\nname: worker\ndescription: The client kit'"'"'s agent.\nmodel: mock/mock-model\n---\nYou are the agent the client kit drives. Do what the mock model'"'"'s scenario says.\n' \
    >"$dir/agents/worker.md"
  chmod 600 "$dir/model-token" "$dir/models.yaml"
}

# legion_down OUT stops the mock model and the cluster by the pids legion_up recorded.
legion_down() {
  local dir=${LEGION_KIT_DIR:-} pid
  [ -n "$dir" ] && [ -d "$dir" ] || return 0
  if [ -s "$dir/model.pid" ]; then
    if alive "$dir/model.pid"; then
      read -r pid _ <"$dir/model.pid"
      kill -TERM "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  fi
  if [ -s "$dir/pgbin" ] && [ -d "$dir/pg" ]; then
    "$(cat "$dir/pgbin")/pg_ctl" -D "$dir/pg" -m fast -w stop >/dev/null 2>&1 || true
  fi
}

legion_pair_db() {
  local dir=$LEGION_KIT_DIR pair=$1 db port dsn
  port=$(cat "$dir/port")
  db=kit_$(basename "$pair" | tr -c 'a-z0-9\n' '_')
  "$(cat "$dir/pgbin")/createdb" -h "$dir/sock" -p "$port" -U kit "$db" >&2 || return 1
  dsn=$pair/agent-home/dsn
  printf 'postgres://kit@/%s?host=%s&port=%s&sslmode=disable\n' "$db" "$dir/sock" "$port" >"$dsn"
  chmod 600 "$dsn"
  "$ACP_KIT_HARNESS_LEGION" migrate --postgres-dsn-file "$dsn" >&2 || return 1
  echo "$dsn"
}

# Keep the database, executor id and record directories fixed across client and harness restarts.
legion_agent_lines() {
  local mode=$1 pair=$2 work=$3 home=$2/agent-home command=run
  mkdir -p "$home"/{home,records,output} || return 1
  legion_pair_db "$pair" >/dev/null || return 1
  local tools=(--record-dir "$home/records" --output-dir "$home/output")
  if [ "$mode" = legion-split ]; then
    command=gateway
    tools=()
    legion_start_parts "$pair" "$work" || return 1
  fi
  printf 'set --'
  printf ' %q' env -i "PATH=$PATH" "HOME=$home/home" "TMPDIR=${TMPDIR:-/tmp}" "$ACP_KIT_HARNESS_LEGION" \
    "$command" --stdio --stdio-actor "$KIT_ACTOR" --postgres-dsn-file "$home/dsn" --agent worker --executor-id kit \
    --models-file "$LEGION_KIT_DIR/models.yaml" --agents-dir "$LEGION_KIT_DIR/agents" "${tools[@]}"
  printf '\n'
}

legion_start_parts() {
  local pair=$1 work=$2 home=$1/agent-home role pid deadline serial
  local clean=(env -i "PATH=$PATH" "HOME=$home/home" "TMPDIR=${TMPDIR:-/tmp}")
  local base=("$ACP_KIT_HARNESS_LEGION")
  serial=$(mktemp -d "$pair/split.XXXXXX") || return 1
  echo kit-executor >"$home/executor-token"
  chmod 600 "$home/executor-token"
  for role in executor driver; do
    local args=("$role" --postgres-dsn-file "$home/dsn")
    if [ "$role" = executor ]; then
      args+=(--executor-id kit --executor-listen 127.0.0.1:0 --executor-token-file "$home/executor-token"
        --record-dir "$home/records" --output-dir "$home/output")
    else
      args+=(--models-file "$LEGION_KIT_DIR/models.yaml" --agents-dir "$LEGION_KIT_DIR/agents")
    fi
    (cd "$work" && exec "${clean[@]}" "${base[@]}" "${args[@]}") >"$serial/$role.log" 2>&1 &
    pid=$!
    echo "$pid" "$(starttime "$pid")" >"$pair/pids/harness-$role.agent-part"
    if [ "$role" = executor ]; then
      deadline=$((SECONDS + 15))
      until grep -q 'legion-harness executor: serving' "$serial/executor.log"; do
        if [ "$SECONDS" -ge "$deadline" ] || ! alive "$pair/pids/harness-$role.agent-part"; then
          cat "$serial/executor.log" >&2
          return 1
        fi
        sleep 0.1
      done
    fi
  done
}

legion_stop_parts() {
  local pair=$1 role file pid deadline
  for role in driver executor; do
    file=$pair/pids/harness-$role.agent-part
    read -r pid _ <"$file" || return 1
    if alive "$file"; then
      kill -TERM "$pid" || return 1
      deadline=$((SECONDS + 15))
      while alive "$file"; do
        [ "$SECONDS" -lt "$deadline" ] || return 1
        sleep 0.1
      done
    fi
    wait "$pid" || return 1
  done
}

# The clients reopen differently. Ask the gateway for its independent ACP list before using
# either client's reopen path, and keep the result with the client transcript.
legion_request() {
  local pair=$1 command
  shift
  command=$(printf '%q ' "$ACP_KIT_HARNESS_LEGION" gateway --stdio --stdio-actor "$KIT_ACTOR" \
    --postgres-dsn-file "$pair/agent-home/dsn" --agent worker --executor-id kit \
    --models-file "$LEGION_KIT_DIR/models.yaml" --agents-dir "$LEGION_KIT_DIR/agents")
  if [ -n "${LEGION_KIT_REQUEST_SECONDS:-}" ]; then
    timeout -k 1s "$LEGION_KIT_REQUEST_SECONDS" "$ACP_KIT_HARNESS_LEGION" client --agent "$command" "$@"
    return $?
  fi
  "$ACP_KIT_HARNESS_LEGION" client --agent "$command" "$@"
}

legion_catalog_probe() {
  local pair=$1 work=$2 request
  request=$(jq -nc --arg cwd "$work" '{cwd: $cwd, mcpServers: []}') || return 1
  legion_request "$pair" "session/new $request" \
    '_dev.theorem.legion/submit {"sessionId":"$1.sessionId","prompt":[{"type":"text","text":"Catalog-only terminal probe"}],"wake":false}' \
    >"$pair/catalog-probe.jsonl" 2>"$pair/catalog-probe.stderr" || return 1
  jq -ser 'first(.[] | .result.sessionId // empty)' "$pair/catalog-probe.jsonl"
}

legion_list() {
  local pair=$1 work=$2 request
  request=$(jq -nc --arg cwd "$work" '{cwd: $cwd}') || return 1
  legion_request "$pair" "session/list $request" >"$pair/session-list.jsonl" 2>"$pair/session-list.stderr"
}

# Check the state of the original session and its durable tool/turn outcomes. A finished tool
# does not imply that the following model step has ended the turn.
legion_wait_recovered() {
  local pair=$1 sid=$2 call=$3 planned=$4 result=$5 state head remaining request
  local deadline=$((SECONDS + 30))
  request=$(jq -nc --arg id "$sid" '{sessionId: $id}') || return 1
  while [ "$SECONDS" -lt "$deadline" ]; do
    remaining=$((deadline - SECONDS))
    [ "$remaining" -gt 0 ] || return 1
    LEGION_KIT_REQUEST_SECONDS=$remaining legion_request "$pair" "_dev.theorem.legion/state $request" \
      >"$pair/recovered-state-probe.jsonl" 2>"$pair/recovered-state.stderr" || return 1
    state=$(jq -sce --arg id "$sid" '[.[] | .result | select(.sessionId == $id and
        (.openTurn | type) == "number" and (.openCalls | type) == "array" and (.headSeq | type) == "number")]
      | if length == 1 then .[0] else error("missing or ambiguous recovered session state") end' \
      "$pair/recovered-state-probe.jsonl") || return 1
    cp -- "$pair/recovered-state-probe.jsonl" "$pair/recovered-state.jsonl" || return 1
    printf '%s\n' "$state" >>"$pair/recovery-states.jsonl" || return 1
    if jq -e --argjson result "$result" '.headSeq >= $result and .openTurn == 0 and .openCalls == []' <<<"$state" >/dev/null; then
      head=$(jq -er .headSeq <<<"$state") || return 1
      remaining=$((deadline - SECONDS))
      [ "$remaining" -gt 0 ] || return 1
      request=$(jq -nc --arg id "$sid" --argjson from "$planned" --argjson to "$head" '{sessionId:$id, from:$from, to:$to}') || return 1
      LEGION_KIT_REQUEST_SECONDS=$remaining legion_request "$pair" "_dev.theorem.legion/history $request" \
        >"$pair/recovered-history.jsonl" 2>"$pair/recovered-history.stderr" || return 1
      jq -sce --arg call "$call" --argjson planned "$planned" --argjson result "$result" '
        [.[] | .result.events[]?] as $events
        | [$events[] | select(.kind == "tool_planned" and .seq == $planned and .body.call_id == $call and .body.turn > 0)] as $plans
        | [$events[] | select(.kind == "tool_result" and .seq == $result and .body.call_id == $call)] as $results
        | [$events[] | select(.kind == "turn_ended" and .seq > $result and .body.turn == $plans[0].body.turn)] as $ends
        | if ($plans|length) == 1 and ($results|length) == 1 and ($ends|length) == 1
          then {turn:$plans[0].body.turn, tool_result_seq:$result, turn_end_seq:$ends[0].seq}
          else error("no correlated terminal outcome for the interrupted turn") end' "$pair/recovered-history.jsonl"
      return $?
    fi
    sleep 0.5
  done
  return 1
}
