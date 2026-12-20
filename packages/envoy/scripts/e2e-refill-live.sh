# shellcheck shell=bash
# shellcheck disable=SC2154 # binary paths, ports and restore_control come from e2e-refill.sh
# Sourced by e2e-refill.sh after its process, poll, await and judge helpers.
# These cases use the same binaries, rig, output lock and verdict/exit protocol.

declare -A live_children=() live_names=()
cluster_urls=""
cluster_monitor_urls=()
cluster_pids=()
live_setup_end=0
live_store_dirs=()
live_signal_ns=0
live_begin=0
live_command_serial=0
live_member=""

live_event() {
  printf '%s\t%s\t%s\t%s\t%s\n' "$(date +%s%N)" "$1" "$2" "$3" "${4:--}" >>"${run_dir}/process.tsv"
}

live_command() {
  local pid name rc=0
  printf '%q ' "$@" >>"${run_dir}/commands.log"
  printf '\n' >>"${run_dir}/commands.log"
  live_command_serial=$((live_command_serial + 1))
  name="command-${live_command_serial}"
  "$@" >>"${run_dir}/commands.log" 2>&1 &
  pid=$!
  live_children[$pid]=$name
  live_names[$name]=$pid
  live_event start "$name" "$pid"
  wait "$pid" || rc=$?
  live_event exit "$name" "$pid" "$rc"
  unset 'live_children[$pid]' 'live_names[$name]'
  return "$rc"
}

live_spawn() {
  local name=$1 log=$2 started
  shift 2
  printf '%q ' "$@" >>"${run_dir}/commands.log"
  printf '\n' >>"${run_dir}/commands.log"
  started=$(date +%s%N)
  setsid "$@" >"$log" 2>&1 &
  live_pid=$!
  live_children[$live_pid]=$name
  live_names[$name]=$live_pid
  printf '%s\tstart\t%s\t%s\t-\n' "$started" "$name" "$live_pid" >>"${run_dir}/process.tsv"
  cat "/proc/${live_pid}/stat" >"${run_dir}/${name}.proc-start" || return
}

# Every signal addresses one still-unwaited child of this shell. A stopped child must run
# before TERM, and the exact PID is waited even if it already exited.
live_stop() {
  local name=$1 pid=${live_names[$1]:-} waited=0 rc=0
  [[ -n "$pid" ]] || return 0
  live_event stop "$name" "$pid"
  if kill -0 "$pid" 2>/dev/null; then
    kill -CONT "$pid" 2>/dev/null || true
    kill -TERM "$pid" 2>/dev/null || true
    while kill -0 "$pid" 2>/dev/null && ((waited < 160)); do
      sleep 0.25
      waited=$((waited + 1))
    done
    kill -KILL "$pid" 2>/dev/null || true
  fi
  wait "$pid" 2>/dev/null || rc=$?
  live_event exit "$name" "$pid" "$rc"
  unset 'live_children[$pid]' 'live_names[$name]'
}

live_stop_all() {
  local name
  for name in listener old-a old-b new-a new-b; do live_stop "$name"; done
  for name in "${!live_names[@]}"; do live_stop "$name"; done
  cluster_pids=()
}

live_cleanup() {
  local store
  live_stop_all
  for store in "${live_store_dirs[@]}"; do rm -rf "$store"; done
}

live_signal() {
  local signal=$1 action=$2 name=${4:-$3} pid=${live_names[$3]:-} deadline=$((SECONDS + 5))
  [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null || return 1
  # Stamp the request before sending it: a resumed watcher can complete before kill returns.
  live_signal_ns=$(date +%s%N)
  printf '%s\t%s\t%s\t%s\t%s\n' "$live_signal_ns" "$action" "$name" "$pid" "$signal" >>"${run_dir}/process.tsv"
  kill -"$signal" "$pid" || return
  if [[ "$signal" == STOP ]]; then
    while ! grep -Eq '^State:[[:space:]]+T' "/proc/${pid}/status"; do
      kill -0 "$pid" 2>/dev/null && ((SECONDS < deadline)) || return 1
      sleep 0.05
    done
  fi
  cat "/proc/${pid}/stat" >"${run_dir}/${name}-${action}.proc-stat"
}

# A listener's ENVOY_MACHINE_ID names its durable on the notification stream, which one process
# binds at a time: a second process of the same machine waits out the first and then exits. Two
# listeners that serve at once are therefore two machines, e2e-refill (the machine the seeded
# records name) and e2e-refill-b; a fresh process takes the machine of the one it replaces.
live_listener() {
  local name=$1 port=$2 instance=$3 urls=$4 replicas=$5 reap=${6:-5m} machine=${7:-e2e-refill}
  live_spawn "$name" "${run_dir}/${name}.log" env PORT="$port" ENVOY_MACHINE_ID="$machine" \
    ENVOY_INSTANCE_ID="$instance" NATS_URLS="$urls" ENVOY_NATS_REPLICAS="$replicas" \
    ENVOY_ROLE_CLAIM_REAP_INTERVAL="$reap" "$listener_binary" || return
  live_command "$rig" await -log "${run_dir}/${name}.log" -match 'envoy-listener ready' -timeout 180s || return
  live_event ready "$name" "${live_names[$name]}"
}

live_warm() {
  local log=$1 after=$2 registry
  for registry in 'interest registry' 'role claims' 'session registry' 'known session store'; do
    live_command "$rig" await -log "$log" -after-ns "$after" -match "${registry} cache warm-up" -timeout 75s || return
  done
}

live_cluster() {
  local base=${E2E_REFILL_CLUSTER_PORT:-$((nats_port + 100))} i routes="" deadline healthy monitor
  cluster_urls=""
  cluster_monitor_urls=()
  cluster_pids=()
  for i in 0 1 2; do
    routes+="${routes:+,}nats-route://${nats_host}:$((base + 10 + i))"
    cluster_urls+="${cluster_urls:+,}nats://${nats_host}:$((base + i))"
  done
  for i in 0 1 2; do
    printf 'ping_interval: "2s"\nping_max: 2\n' >"${run_dir}/member-$((i + 1)).conf"
    live_spawn "member-$((i + 1))" "${run_dir}/member-$((i + 1)).log" "$natsd_binary" \
      -a "$nats_host" -p "$((base + i))" -store_dir "${run_dir}/stores/member-$((i + 1))" \
      -n "refill-$((i + 1))" -cluster_name refill-live \
      -cluster "nats://${nats_host}:$((base + 10 + i))" -routes "$routes" \
      -m "$((base + 20 + i))" -c "${run_dir}/member-$((i + 1)).conf" || return
    cluster_pids+=("$live_pid")
    cluster_monitor_urls+=("http://${nats_host}:$((base + 20 + i))")
  done
  deadline=$((SECONDS + 120))
  while ((SECONDS < deadline)); do
    healthy=1
    for i in 0 1 2; do
      kill -0 "${cluster_pids[$i]}" 2>/dev/null || return 1
      monitor=${cluster_monitor_urls[$i]}
      if ! curl -fsS --max-time 2 "${monitor}/healthz" \
        >"${run_dir}/member-$((i + 1))-health.json" ||
        ! curl -fsS --max-time 2 "${monitor}/jsz" \
          >"${run_dir}/member-$((i + 1))-jsz.json" ||
        ! jq -e '.meta_cluster.cluster_size == 3 and (.meta_cluster.leader | length > 0)' \
          "${run_dir}/member-$((i + 1))-jsz.json" >/dev/null; then
        healthy=0
      fi
    done
    ((healthy == 0)) || return 0
    sleep 0.25
  done
  return 1
}

# Match a listener's main NATS connection name: "envoy-listener <instance>" (unstamped or dirty
# build) or "envoy-listener <instance> legion@<build>" with no whitespace in <build> (clean or
# stamped build, internal/bus/nats.go connectionName).
readonly live_client_match_jq='def client_matches($base): (. // "") | . == $base or (startswith($base + " legion@") and ((ltrimstr($base + " legion@")) | length > 0 and (test("\\s") | not)));'

# Observe the actual server-side loss of every main-listener connection. The minimum stop
# exceeds ping_interval * (ping_max + 1); no banner or fixed sleep alone proves disconnection.
live_disconnected() {
  local instance=$1 phase=$2 child=$3 start=$SECONDS deadline=$((SECONDS + 25)) i monitor gone
  while ((SECONDS < deadline)); do
    gone=1
    for i in "${!cluster_monitor_urls[@]}"; do
      [[ -n "${live_children[${cluster_pids[$i]}]:-}" ]] || continue
      monitor=${cluster_monitor_urls[$i]}
      curl -fsS --max-time 2 "${monitor}/connz?limit=100000" \
        >"${run_dir}/connections-${phase}-${i}.json" || return
      if ! jq -e --arg name "envoy-listener ${instance}" \
        "${live_client_match_jq}"' (.connections | type == "array") and ([.connections[] | select(.name | client_matches($name))] | length == 0)' \
        "${run_dir}/connections-${phase}-${i}.json" >/dev/null; then gone=0; fi
    done
    if ((gone == 1 && SECONDS - start >= 7)); then
      live_event disconnected "$phase" "${live_names[$child]}" "$instance"
      return 0
    fi
    sleep 0.25
  done
  return 1
}

# Read which member's server holds a listener's main client, the connection named
# envoy-listener <instance> (with or without a legion@<build> suffix), from each live member's own
# /connz, and record that member as a connected event. The listener logs the server of a reconnect
# (envoy nats reconnected, server="n of 3") but no line for its first connection, so the servers'
# lists are what name the member it is on. Exactly one live member may hold the connection; every
# answer is kept.
live_connected() {
  local instance=$1 phase=$2 child=$3 i monitor held members=()
  for i in "${!cluster_monitor_urls[@]}"; do
    [[ -n "${live_children[${cluster_pids[$i]}]:-}" ]] || continue
    monitor=${cluster_monitor_urls[$i]}
    curl -fsS --max-time 2 "${monitor}/connz?limit=100000" \
      >"${run_dir}/connections-${phase}-${i}.json" || return
    held=$(jq --arg name "envoy-listener ${instance}" \
      "${live_client_match_jq}"' [.connections[]? | select(.name | client_matches($name))] | length' \
      "${run_dir}/connections-${phase}-${i}.json") || return
    ((held == 0)) || members+=("$((i + 1))")
  done
  ((${#members[@]} == 1)) || return 1
  live_member=${members[0]}
  live_event connected "$phase" "${live_names[$child]}" "$live_member"
}

run_live_case() {
  local name=$1 implementation=$2 rc=0 ended
  stop_listener
  stop_nats
  live_stop_all
  run_dir="${out_dir}/${name}"
  live_store_dirs+=("${run_dir}/stores")
  mkdir -p "$run_dir"
  live_begin=$(date +%s%N)
  live_setup_end=0
  if "$implementation"; then :; else rc=$?; verdict "$name" "INVALID setup or observation failed (${rc}); see commands.log and process/server/listener evidence"; fi
  ended=$(date +%s%N)
  ((live_setup_end > 0)) || live_setup_end=$ended
  printf 'setup\t%s\tscenario\t%s\ttotal\t%s\n' \
    "$((live_setup_end - live_begin))" "$((ended - live_setup_end))" "$((ended - live_begin))" \
    >>"${run_dir}/timings-ns.tsv"
  live_stop_all
  # Only the fixture-owned store is removed; logs, configs, archives and observations stay.
  rm -rf "${run_dir}/stores"
}

# A release batch stops at the first release whose direct get found no marker (refillrig claims,
# whose evidence carries marker_error only when it is set). That evidence is already the scenario's
# FAIL, so it is judged before a later phase, such as the same-key claim, can turn the missing
# release into a setup failure.
live_marker_missing() {
  grep -q '"marker_error":' "$1"
}

live_resume() {
  local seeded member failover_ns
  live_cluster || return
  live_command "$fixturebuckets" -url "${cluster_urls%%,*}" -replicas 3 || return
  seeded=$(date +%s%N)
  live_command "$rig" seed -nats "$cluster_urls" -buckets sessions,interests,known \
    -sets base=20000 -create -replicas 3 || return
  live_command "$rig" state -nats "$cluster_urls" -buckets sessions,interests,known \
    -out "${run_dir}/seed-state.json" || return
  live_listener listener "$listener_port" refill-resume "$cluster_urls" 3 || return
  live_warm "${run_dir}/listener.log" 0 || return
  live_command "$rig" claims -nats "$cluster_urls" -url "$listener_url" -set base -count 1000 \
    -out "${run_dir}/claims.json" || return
  live_command "$rig" surface -url "$listener_url" -phase resume-before -wait 30s \
    -out "${run_dir}/before-surface.jsonl" || return
  jq -n --argjson seeded "$seeded" '{seeded:$seeded}' >"${run_dir}/trial.json" || return
  sleep 2
  live_setup_end=$(date +%s%N)
  live_command "$rig" state -nats "$cluster_urls" -out "${run_dir}/before-failover.json" || return
  live_connected refill-resume failover listener || return
  member=$live_member
  live_event failover resume "${live_names[listener]}" "$member"
  failover_ns=$(date +%s%N)
  live_stop "member-${member}" || return
  live_command "$rig" await -log "${run_dir}/listener.log" -after-ns "$((failover_ns - 1000000000))" \
    -match 'envoy nats reconnected' -client refill-resume -timeout 60s || return
  live_warm "${run_dir}/listener.log" "$failover_ns" || return
  live_connected refill-resume reconnected listener || return
  live_command "$rig" state -nats "$cluster_urls" -out "${run_dir}/after-failover.json" || return
  sleep 2
  live_signal STOP pause listener outage || return
  live_disconnected refill-resume outage listener || return
  live_command "$rig" change -nats "$cluster_urls" -phase outage -out "${run_dir}/outage.json" || return
  live_signal CONT continue listener outage || return
  live_warm "${run_dir}/listener.log" "$live_signal_ns" || return
  live_command "$rig" surface -url "$listener_url" -phase resume-after -wait 30s \
    -out "${run_dir}/outage-surface.jsonl" || return
  sleep 2
  live_signal STOP pause listener gap || return
  live_disconnected refill-resume gap listener || return
  live_command "$rig" change -nats "$cluster_urls" -phase gap -out "${run_dir}/gap.json" || return
  live_signal CONT continue listener gap || return
  live_warm "${run_dir}/listener.log" "$live_signal_ns" || return
  live_command "$rig" surface -url "$listener_url" -phase gap -wait 30s \
    -out "${run_dir}/gap-surface.jsonl" || return
  verdict resume "$(judge resume -dir "$run_dir")"
}

live_role_markers() {
  local cutoff monitors
  live_cluster || return
  live_command "$fixturebuckets" -url "${cluster_urls%%,*}" -replicas 3 || return
  # Every claims command waits until each member's own copy of the role bucket has applied what
  # it is about to read past, and releases only claims each copy holds.
  monitors=$(IFS=,; printf '%s' "${cluster_monitor_urls[*]}")
  live_command "$rig" seed -nats "$cluster_urls" -buckets sessions -sets early=5000,late=5000,live=3,again=1 \
    -create -replicas 3 || return
  live_listener listener "$listener_port" refill-markers "$cluster_urls" 3 30s || return
  live_warm "${run_dir}/listener.log" 0 || return
  live_setup_end=$(date +%s%N)
  live_command "$rig" claims -nats "$cluster_urls" -monitors "$monitors" -url "$listener_url" -set early \
    -count 5000 -release -out "${run_dir}/early.json" || return
  if live_marker_missing "${run_dir}/early.json"; then
    verdict role-markers "$(judge role-markers -dir "$run_dir")"
    return
  fi
  live_command "$rig" claims -nats "$cluster_urls" -monitors "$monitors" -url "$listener_url" -set live \
    -count 3 -out "${run_dir}/live.json" || return
  live_command "$rig" claims -nats "$cluster_urls" -monitors "$monitors" -url "$listener_url" -set late \
    -count 5000 -release -out "${run_dir}/late.json" || return
  if live_marker_missing "${run_dir}/late.json"; then
    verdict role-markers "$(judge role-markers -dir "$run_dir")"
    return
  fi
  live_command "$rig" claims -nats "$cluster_urls" -monitors "$monitors" -url "$listener_url" -set again \
    -count 1 -role refill-early-0 -out "${run_dir}/again.json" || return
  cutoff=$(jq -s '[.[][] | .marker.stored] | max + 100000000000' \
    "${run_dir}/early.json" "${run_dir}/late.json") || return
  live_command "$rig" await-role-pass -log "${run_dir}/listener.log" -after-ns "$cutoff" -wait 8m || return
  live_command "$rig" read-roles -nats "$cluster_urls" -out "${run_dir}/roles-final.json" || return
  verdict role-markers "$(judge role-markers -dir "$run_dir")"
}

live_wait_server() {
  local name=$1 address=$2 log=$3 deadline=$((SECONDS + 60)) banner
  while ((SECONDS < deadline)); do
    kill -0 "${live_names[$name]}" 2>/dev/null || return 1
    if grep -q 'Server is ready' "$log"; then
      banner=$(curl -s --max-time 1 "telnet://${address}" </dev/null 2>/dev/null || true)
      [[ "$banner" != 'INFO '* ]] || return 0
    fi
    sleep 0.25
  done
  return 1
}

# live_restore_restart's legacy producer is the pinned NATS 2.14.10 release that the nats_servers
# tool declares (TESTNATS_SERVER_2_14_10, set under Bazel). Without it, a run with --binaries,
# which needs no go, has no producer, and its setup fails; any other run installs one with the
# host go under the output's bin/legacy/.
live_restore_restart() {
  local tools="${out_dir}/bin/legacy" producer legacy_port=${E2E_REFILL_LEGACY_PORT:-$((nats_port + 200))}
  local monitor=$((nats_port + 250)) second_port=$((listener_port + 1)) capture_start capture_end seeded kind count old_last
  capture_start=$(date +%s%N)
  if [[ -n "${TESTNATS_SERVER_2_14_10:-}" ]]; then
    producer=$TESTNATS_SERVER_2_14_10
  elif [[ -n "$binaries" ]]; then
    say "ERR: --binaries runs no go, and TESTNATS_SERVER_2_14_10 names no legacy producer"
    return 1
  else
    mkdir -p "${tools}/bin" || return
    live_command env GOWORK=off GOTOOLCHAIN=local GOFLAGS=-modcacherw GOBIN="${tools}/bin" \
      GOPATH="${tools}/go" GOMODCACHE="${tools}/modules" GOCACHE="${tools}/cache" \
      go install github.com/nats-io/nats-server/v2@v2.14.10 || return
    producer="${tools}/bin/nats-server"
  fi
  "$producer" -v >"${run_dir}/producer-version.txt" 2>&1 || return
  grep -q 'v2\.14\.10' "${run_dir}/producer-version.txt" || return
  sha256sum "$producer" "$listener_binary" "$natsd_binary" >"${run_dir}/binaries.sha256" || return
  live_spawn legacy "${run_dir}/legacy.log" "$producer" -js -a "$nats_host" \
    -p "$legacy_port" -sd "${run_dir}/stores/legacy" || return
  live_wait_server legacy "${nats_host}:${legacy_port}" "${run_dir}/legacy.log" || return
  live_command "$fixturebuckets" -url "nats://${nats_host}:${legacy_port}" -replicas 1 || return
  seeded=$(date +%s%N)
  live_command "$rig" seed -nats "nats://${nats_host}:${legacy_port}" -buckets sessions,interests \
    -sets restored=2 -create || return
  for kind in sessions interests; do
    live_command "$rig" stream-snapshot -nats "nats://${nats_host}:${legacy_port}" -stream "KV_envoy_${kind}" \
      -out "${run_dir}/snapshots/${kind}" || return
  done
  capture_end=$(date +%s%N)
  printf 'capture\t%s\n' "$((capture_end - capture_start))" >>"${run_dir}/timings-ns.tsv"
  live_stop legacy || return
  printf 'ping_interval: "2s"\nping_max: 2\n' >"${run_dir}/standalone.conf"
  nats_url="nats://${nats_host}:${nats_port}"
  live_spawn head-nats "${run_dir}/nats.log" "$natsd_binary" -a "$nats_host" -p "$nats_port" \
    -m "$monitor" -store_dir "${run_dir}/stores/head" -c "${run_dir}/standalone.conf" || return
  live_wait_server head-nats "${nats_url#nats://}" "${run_dir}/nats.log" || return
  live_command "$fixturebuckets" -url "$nats_url" -replicas 1 || return
  live_command "$rig" account-keeper -nats "$nats_url" || return
  for kind in sessions interests; do
    live_command "$rig" delete-stream -nats "$nats_url" -stream "KV_envoy_${kind}" || return
    live_command "$rig" restore -nats "$nats_url" -stream "KV_envoy_${kind}" \
      -from "${run_dir}/snapshots/${kind}" -out "${run_dir}/first-${kind}.json" || return
  done
  live_listener old-a "$listener_port" refill-old-a "$nats_url" 1 || return
  live_listener old-b "$second_port" refill-old-b "$nats_url" 1 5m e2e-refill-b || return
  live_warm "${run_dir}/old-a.log" 0 || return
  live_warm "${run_dir}/old-b.log" 0 || return
  live_command "$rig" seed -nats "$nats_url" -buckets sessions,interests -sets restored=2:2,surplus=2:2 || return
  live_command "$rig" surface -url "$listener_url" -phase restore-before -wait 30s \
    -out "${run_dir}/old-a-before.jsonl" || return
  live_command "$rig" surface -url "http://127.0.0.1:${second_port}" -phase restore-before -wait 30s \
    -out "${run_dir}/old-b-before.jsonl" || return
  sleep 2
  live_setup_end=$(date +%s%N)
  live_command "$rig" state -nats "$nats_url" -buckets sessions,interests -out "${run_dir}/old-state.json" || return
  if [[ "$restore_control" == keep-old-process ]]; then
    live_signal STOP pause old-a || return
  else
    live_stop old-a || return
  fi
  live_stop old-b || return
  for kind in sessions interests; do
    live_event restore-start second 0 "$kind"
    live_command "$rig" delete-stream -nats "$nats_url" -stream "KV_envoy_${kind}" || return
    live_command "$rig" restore -nats "$nats_url" -stream "KV_envoy_${kind}" \
      -from "${run_dir}/snapshots/${kind}" -out "${run_dir}/second-${kind}.json" || return
  done
  live_event restore-confirm second 0
  old_last=$(jq '[.sessions.info.state.last_seq,.interests.info.state.last_seq] | max' "${run_dir}/old-state.json") || return
  count=$((old_last + 1))
  live_command "$rig" seed -nats "$nats_url" -buckets sessions,interests -sets "catchup=${count}" || return
  live_command "$rig" state -nats "$nats_url" -buckets sessions,interests -out "${run_dir}/caught-state.json" || return
  jq -n --argjson seeded "$seeded" --arg control "$restore_control" --argjson count "$count" \
    '{seeded:$seeded,control:$control,count:$count}' >"${run_dir}/trial.json" || return
  if [[ "$restore_control" == keep-old-process ]]; then
    cluster_monitor_urls=("http://${nats_host}:${monitor}")
    cluster_pids=("${live_names[head-nats]}")
    live_disconnected refill-old-a old-a old-a || return
    live_signal CONT continue old-a || return
    live_warm "${run_dir}/old-a.log" "$live_signal_ns" || return
  else
    live_listener new-a "$listener_port" refill-new-a "$nats_url" 1 || return
    live_warm "${run_dir}/new-a.log" 0 || return
  fi
  live_listener new-b "$second_port" refill-new-b "$nats_url" 1 5m e2e-refill-b || return
  live_warm "${run_dir}/new-b.log" 0 || return
  local name=new-a
  [[ "$restore_control" != keep-old-process ]] || name=old-a
  live_command "$rig" surface -url "$listener_url" -phase restore-after -count "$count" -wait 0s \
    -out "${run_dir}/${name}-after.jsonl" || return
  live_command "$rig" surface -url "http://127.0.0.1:${second_port}" -phase restore-after -count "$count" -wait 30s \
    -out "${run_dir}/new-b-after.jsonl" || return
  verdict restore-restart "$(judge restore-restart -dir "$run_dir")"
}
