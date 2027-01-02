# shellcheck shell=bash
# shellcheck source=lib/acp-clients/legion-models.sh
source "$KIT_LIB/legion-models.sh"
# shellcheck source=lib/acp-clients/legion-requests.sh
source "$KIT_LIB/legion-requests.sh"

legion_up() {
  local out=$1 dir
  mkdir -p "$out/legion" || return 1
  dir=$(mktemp -d "$out/legion/run.XXXXXX") || return 1
  LEGION_KIT_DIR=$dir
  mkdir -p "$dir/sock" || return 1
  [ -x "$(dirname "$ACP_KIT_HARNESS_LEGION")/legion-toolwrap" ] ||
    { echo "harness-acp-clients: no legion-toolwrap beside $ACP_KIT_HARNESS_LEGION" >&2 && return 1; }
  [ -x "${ACP_KIT_MOCKMODEL:-}" ] ||
    { echo "harness-acp-clients: legion and legion-split need ACP_KIT_MOCKMODEL, the mockmodel executable" >&2 && return 1; }
  legion_pg_start "$dir" && legion_model_start "$dir"
}

legion_pg_start() {
  local dir=$1 pgbin port
  pgbin=${ACP_KIT_PG_BIN:-$(find /usr/lib/postgresql -maxdepth 2 -name bin -type d 2>/dev/null | sort -V | tail -n 1)}
  [ -x "$pgbin/initdb" ] || { echo "harness-acp-clients: no initdb in ${pgbin:-/usr/lib/postgresql/*/bin}" >&2 && return 1; }
  echo "$pgbin" >"$dir/pgbin"
  "$pgbin/initdb" -D "$dir/pg" -A trust -U kit >"$dir/initdb.log" 2>&1 || { cat "$dir/initdb.log" >&2 && return 1; }
  port=$(((RANDOM % 20000) + 30000))
  "$pgbin/pg_ctl" -D "$dir/pg" -l "$dir/postgres.log" -w \
    -o "-p $port -k $dir/sock -c listen_addresses='' -c max_connections=200" start >/dev/null ||
    { cat "$dir/postgres.log" >&2 && return 1; }
  echo "$port" >"$dir/port"
}

legion_model_start() {
  local dir=$1 url=''
  jq --arg n "$KIT_NONCE" '.rules = [{name: "again", match: "Reply with the word again-", steps: [{text: ("kit again reply: again-" + $n)}]}]
    + [("a", "b", "c") as $s | {name: "ok-\($s)", match: "Reply with the word ok-\($n)\($s)", steps: [{text: "kit reply: ok-\($n)\($s)"}]}] + .rules' \
    "${ACP_KIT_MOCK_SCENARIO:-$KIT_LIB/mock-scenario.json}" >"$dir/scenario.json" || return 1
  "$ACP_KIT_MOCKMODEL" --scenario "$dir/scenario.json" --listen 127.0.0.1:0 \
    --record "$dir/model-requests.jsonl" >"$dir/model.out" 2>"$dir/model.err" &
  echo "$!" "$(starttime "$!")" >"$dir/model.pid"
  for _ in $(seq 1 100); do
    url=$(head -n 1 "$dir/model.out" 2>/dev/null)
    [ -z "$url" ] || break
    sleep 0.1
  done
  [ -n "$url" ] || { echo "harness-acp-clients: the mock model printed no URL" >&2 && cat "$dir/model.err" >&2 && return 1; }
  echo kit >"$dir/model-token"
  legion_models_table "$url" "$dir/model-token" "$KIT_DEFINITIONS"/*.md >"$dir/models.yaml" || return 1
  chmod 600 "$dir/model-token" "$dir/models.yaml"
}

legion_down() {
  local dir=${LEGION_KIT_DIR:-} pid
  [ -n "$dir" ] && [ -d "$dir" ] || return 0
  if [ -s "$dir/model.pid" ] && alive "$dir/model.pid"; then
    read -r pid _ <"$dir/model.pid"
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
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
  "$ACP_KIT_HARNESS_LEGION" migrate --postgres-dsn-file "$dsn" >&2
}

legion_client_definitions() { echo "${ACP_KIT_CLIENT_DEFINITIONS:-$KIT_DEFINITIONS}"; }

legion_clean_env() {
  local home=$1/agent-home
  printf '%s\n' env -i "PATH=$PATH" "HOME=$home/home" "TMPDIR=${TMPDIR:-/tmp}"
}

legion_agent_lines() {
  local mode=$1 pair=$2 work=$3 home=$2/agent-home command=run clean agent_flag=(--agent "$KIT_DEFAULT_AGENT")
  [ "${ACP_KIT_NO_DEFAULT_AGENT:-}" != 1 ] || agent_flag=()
  mkdir -p "$home"/{home,records,output} || return 1
  legion_pair_db "$pair" || return 1
  local tools=(--record-dir "$home/records" --output-dir "$home/output")
  if [ "$mode" = legion-split ]; then
    command=gateway
    tools=()
    legion_start_parts "$pair" "$work" || return 1
  fi
  mapfile -t clean < <(legion_clean_env "$pair")
  printf 'set --'
  printf ' %q' "${clean[@]}" "$ACP_KIT_HARNESS_LEGION" "$command" --stdio --stdio-actor "$KIT_ACTOR" \
    --postgres-dsn-file "$home/dsn" "${agent_flag[@]}" --executor-id kit \
    --models-file "$LEGION_KIT_DIR/models.yaml" --agents-dir "$(legion_client_definitions)" "${tools[@]}"
  printf '\n'
}

legion_start_parts() {
  local pair=$1 work=$2 home=$1/agent-home role pid deadline serial clean
  mapfile -t clean < <(legion_clean_env "$pair")
  serial=$(mktemp -d "$pair/split.XXXXXX") || return 1
  echo kit-executor >"$home/executor-token"
  chmod 600 "$home/executor-token"
  for role in executor driver; do
    local args=("$role" --postgres-dsn-file "$home/dsn")
    if [ "$role" = executor ]; then
      args+=(--executor-id kit --executor-listen 127.0.0.1:0 --executor-token-file "$home/executor-token"
        --record-dir "$home/records" --output-dir "$home/output")
    else
      args+=(--models-file "$LEGION_KIT_DIR/models.yaml" --agents-dir "$(legion_client_definitions)")
    fi
    (cd "$work" && exec "${clean[@]}" "$ACP_KIT_HARNESS_LEGION" "${args[@]}") >"$serial/$role.log" 2>&1 &
    pid=$!
    echo "$pid" "$(starttime "$pid")" >"$pair/pids/harness-$role.agent-part"
    [ "$role" = executor ] || continue
    deadline=$((SECONDS + 15))
    until grep -q 'legion-harness executor: serving' "$serial/executor.log"; do
      if [ "$SECONDS" -ge "$deadline" ] || ! alive "$pair/pids/harness-$role.agent-part"; then
        cat "$serial/executor.log" >&2
        return 1
      fi
      sleep 0.1
    done
  done
}

legion_stop_parts() {
  local pair=$1 role file pid deadline status
  : >"$pair/split-stop.txt"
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
    status=0
    wait "$pid" || status=$?
    echo "$role $pid $status" >>"$pair/split-stop.txt"
  done
}

legion_restart_parts() {
  local pair=$1 work=$2 role pid old new
  legion_stop_parts "$pair" || { echo "harness-acp-clients: the old driver or executor of $pair did not exit" >&2 && return 1; }
  legion_start_parts "$pair" "$work" || { echo "harness-acp-clients: the new driver or executor of $pair did not start" >&2 && return 1; }
  sleep 1
  for role in driver executor; do
    alive "$pair/pids/harness-$role.agent-part" || { echo "harness-acp-clients: the new $role of $pair exited" >&2 && return 1; }
  done
  old=$(jq -Rnc '[inputs | split(" ") | {role: .[0], pid: (.[1] | tonumber), status: (.[2] | tonumber)}]' <"$pair/split-stop.txt") || return 1
  new=$(for role in driver executor; do
    read -r pid _ <"$pair/pids/harness-$role.agent-part" && jq -nc --arg r "$role" --argjson p "$pid" '{role: $r, pid: $p}'
  done | jq -sc .) || return 1
  jq -n --argjson old "$old" --argjson new "$new" '{layout: "split", old: $old, new: $new, new_serving: true,
    restarted: (($old | length) == 2 and ($new | length) == 2 and (([$new[].pid] - [$old[].pid]) | length) == 2)}' >"$pair/restart.json"
  jq -e .restarted "$pair/restart.json" >/dev/null ||
    { echo "harness-acp-clients: no new driver and executor in place of the old: $(cat "$pair/restart.json")" >&2 && return 1; }
}
