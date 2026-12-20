# shellcheck shell=bash
# The agents legion and legion-split of harness-acp-clients.sh: Legion's own harness, on a private
# Postgres cluster and A10's mock model, which the kit sources when a run names either agent.
#
# ACP_KIT_HARNESS_LEGION names the legion that serves the harness (legion-toolwrap must be beside
# it), and ACP_KIT_MOCKMODEL the mock model binary
# (packages/daemon/internal/agentsession/e2e/mockmodel). The cluster's binaries come from
# ACP_KIT_PG_BIN, else the newest /usr/lib/postgresql/*/bin.

# legion_up OUT starts the cluster and the mock model once for the invocation, and writes the model
# table and the agent definition the harness reads, in a directory of its own under OUT/legion/,
# since invocations that share an output directory each start their own. It sets LEGION_KIT_DIR,
# where the other functions find them and legion_down finds what to stop.
legion_up() {
  local out=$1 dir pgbin port url
  dir=$out/legion/run-$(date -u +%Y%m%dT%H%M%SZ)-$$
  LEGION_KIT_DIR=$dir
  mkdir -p "$dir"/{agents,sock}
  : "${ACP_KIT_HARNESS_LEGION:?legion and legion-split need ACP_KIT_HARNESS_LEGION, a legion with harness run --stdio}"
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
    { tail -n 20 "$dir/postgres.log" >&2 && return 1; }
  echo "$port" >"$dir/port"
  head -n 1 "$dir/pg/postmaster.pid" >"$dir/postgres.pid"
  "$ACP_KIT_MOCKMODEL" --scenario "$KIT_LIB/mock-scenario.json" --listen 127.0.0.1:0 --record "$dir/model-requests.jsonl" \
    >"$dir/model.out" 2>"$dir/model.err" &
  echo $! >"$dir/model.pid"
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
    pid=$(cat "$dir/model.pid")
    kill -TERM "$pid" 2>/dev/null || true
  fi
  if [ -s "$dir/pgbin" ] && [ -d "$dir/pg" ]; then
    "$(cat "$dir/pgbin")/pg_ctl" -D "$dir/pg" -m fast -w stop >/dev/null 2>&1 || true
  fi
}

# legion_pair_db OUT PAIR creates the pair's own database and brings its log up to date, and prints
# the DSN file.
legion_pair_db() {
  local dir=$LEGION_KIT_DIR pair=$2 db port dsn
  port=$(cat "$dir/port")
  db=kit_$(basename "$pair" | tr -c 'a-z0-9\n' '_')
  "$(cat "$dir/pgbin")/createdb" -h "$dir/sock" -p "$port" -U kit "$db" >&2 || return 1
  dsn=$pair/agent-home/dsn
  printf 'postgres://kit@/%s?host=%s&port=%s&sslmode=disable\n' "$db" "$dir/sock" "$port" >"$dsn"
  chmod 600 "$dsn"
  "$ACP_KIT_HARNESS_LEGION" harness migrate --postgres-dsn-file "$dsn" >&2 || return 1
  echo "$dsn"
}

# legion_agent_lines MODE OUT PAIR prints the lines agent.sh runs before its tap for the harness in
# MODE. legion runs every part in one `legion harness run --stdio`. legion-split starts the driver
# and the executor here, as processes of the pair that pair_cleanup stops by their pid files, and
# the client's agent is `legion harness gateway --stdio`.
legion_agent_lines() {
  local mode=$1 out=$2 pair=$3 dir dsn legion work
  dir=$LEGION_KIT_DIR legion=$ACP_KIT_HARNESS_LEGION
  work=$(cd "$pair/work" && pwd -P)
  mkdir -p "$pair/agent-home/executor" "$pair/agent-home/home"
  dsn=$(legion_pair_db "$out" "$pair") || return 1
  local model=(--models-file "$dir/models.yaml" --agents-dir "$dir/agents")
  local tools=(--executor-dir "$pair/agent-home/executor" --workdir "$work")
  local env=(env -i "PATH=$PATH" "HOME=$pair/agent-home/home" "TMPDIR=${TMPDIR:-/tmp}")
  case $mode in
    legion)
      printf 'set --'
      printf ' %q' "${env[@]}" "$legion" harness run --stdio --postgres-dsn-file "$dsn" --agent worker --executor-id kit \
        "${model[@]}" "${tools[@]}"
      printf '\n' ;;
    legion-split)
      local role
      for role in executor driver; do
        local args=()
        if [ "$role" = executor ]; then
          echo kit-executor >"$pair/agent-home/executor-token"
          chmod 600 "$pair/agent-home/executor-token"
          # The executor records the address it listens on for the driver, so it gets a real port.
          args=(harness executor --postgres-dsn-file "$dsn" --executor-id kit --executor-listen "127.0.0.1:$(( (RANDOM % 20000) + 40000 ))"
            --executor-token-file "$pair/agent-home/executor-token" "${tools[@]}")
        else
          args=(harness driver --postgres-dsn-file "$dsn" "${model[@]}")
        fi
        (cd "$work" && exec setsid "${env[@]}" "$legion" "${args[@]}" >"$pair/harness-$role.log" 2>&1) &
        echo $! "$(starttime $!)" >"$pair/pids/harness-$role.agent-part"
      done
      printf 'set --'
      printf ' %q' "${env[@]}" "$legion" harness gateway --stdio --postgres-dsn-file "$dsn" --agent worker --executor-id kit
      printf '\n' ;;
  esac
}
