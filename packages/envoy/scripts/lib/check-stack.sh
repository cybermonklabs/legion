# shellcheck shell=bash

await_within() {
	local i what="$1" seconds="$2" log="$3" pid="$4" who="${CHECK_NAME:-${0##*/}}"
	shift 4
	for ((i = 0; i < seconds * 2; i++)); do
		if "$@"; then return 0; fi
		if ! kill -0 "$pid" 2>/dev/null; then
			echo "$who: $what exited before it was ready; see $log" >&2
			tail -n 20 "$log" >&2 || true
			exit 1
		fi
		sleep 0.5
	done
	echo "$who: $what was not ready within $seconds seconds; see $log" >&2
	exit 1
}

# shellcheck disable=SC2034 # each array it sets is the caller's to read
stack_start() {
	echo "${CHECK_NAME:-${0##*/}}: starting the stack (dev-airlock.sh $*)..." >&2
	: >"$STACK_LOG"
	bash "$SCRIPT_DIR/dev-airlock.sh" "$@" >"$STACK_LOG" 2>&1 &
	STACK_PID=$!
	await_within "the stack" 900 "$STACK_LOG" "$STACK_PID" grep -qsE "^${DEV_AIRLOCK_BANNER[1]//./\\.}\$" "$STACK_LOG"
	rig_banner_export "$STACK_LOG" "${DEV_BROKER_BANNER[@]}"
	rig_banner_export "$STACK_LOG" "${DEV_AIRLOCK_BANNER[@]}"
	mapfile -t BROKER_API_ADDRS < <(sed -n 's/^  broker [0-9]*: *api \([^,]*\),.*/\1/p' "$STACK_LOG")
	mapfile -t BROKER_PROXY_ADDRS < <(sed -n 's/^  broker [0-9]*:.*proxy \([^,]*\),.*/\1/p' "$STACK_LOG")
	mapfile -t BROKER_PIDS < <(sed -n 's/^  broker [0-9]*:.*pid \([0-9]*\),.*/\1/p' "$STACK_LOG")
	mapfile -t BROKER_LOGS < <(sed -n 's/^  broker [0-9]*:.*, pid [0-9]*, log \(.*\)$/\1/p' "$STACK_LOG")
	BROKER_BIN="$DEV_BROKER_DIR/bin/broker"
}

stack_stop() {
	[ -n "$STACK_PID" ] || return 0
	if kill -0 "$STACK_PID" 2>/dev/null; then
		kill "$STACK_PID" 2>/dev/null || true
		wait "$STACK_PID" 2>/dev/null || true
	fi
	await_inner_stop_lines "$STACK_LOG"
}

broker_env() {
	broker_env_of "${BROKER_PIDS[0]}" "$@"
}

# shellcheck disable=SC2034 # EXTRA_API_ADDR and EXTRA_PROXY_ADDR are the caller's to read
start_extra_broker() {
	local name="$1"
	shift
	EXTRA_LOG="$WORK_DIR/broker-$name.log"
	: >"$EXTRA_LOG"
	broker_env BROKER_LISTEN_ADDR="127.0.0.1:0" BROKER_AIRLOCK_LISTEN_ADDR="127.0.0.1:0" BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0" "$@"
	(with_broker_env "${EXTRA_BROKER_BIN:-$BROKER_BIN}") >"$EXTRA_LOG" 2>&1 &
	EXTRA_PID=$!
	EXTRA_BROKER_PIDS+=("$EXTRA_PID")
	await_within "the $name broker" 120 "$EXTRA_LOG" "$EXTRA_PID" log_record "$EXTRA_LOG" message 'airlock proxy listening'
	EXTRA_API_ADDR="$(logged_addr 'broker listening' "$EXTRA_LOG")"
	EXTRA_PROXY_ADDR="$(logged_addr 'airlock proxy listening' "$EXTRA_LOG")"
}

log_records() {
	local records
	records="$(jq -Rnc --arg message "$1" '[inputs | fromjson? | objects | select(.message == $message)]' "$2" 2>/dev/null)" || true
	printf '%s\n' "${records:-[]}"
}
