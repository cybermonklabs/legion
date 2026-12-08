#!/usr/bin/env bash
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly project_root
readonly driver="${project_root}/packages/envoy/scripts/e2e-local.sh"
temporary_dir="$(mktemp -d)"
readonly temporary_dir
readonly output_file="${temporary_dir}/output"
readonly first_output_file="${temporary_dir}/first-output"

greeter_pid=""
first_pid=""

cleanup() {
  for pid in "$greeter_pid" "$first_pid"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  rm -f "$output_file" "$first_output_file" "${temporary_dir}/greeter.port" "${temporary_dir}/greeter.connections"
  rmdir "$temporary_dir"
}
trap cleanup EXIT

bash "$driver" --help >"$output_file"
[[ "$(<"$output_file")" == *"Usage: e2e-local.sh"* ]] || {
  cat "$output_file" >&2
  exit 1
}
printf 'PASS: --help describes the local driver and starts no server\n'

if bash "$driver" --not-an-option >"$output_file" 2>&1; then
  cat "$output_file" >&2
  exit 1
fi
[[ "$(<"$output_file")" == *"unknown option: --not-an-option"* ]] || {
  cat "$output_file" >&2
  exit 1
}
printf 'PASS: rejects unsupported arguments and starts no server\n'

# The ack delay is the run's own control over which case it asserts, so a value the run cannot
# honour is refused before anything is built or started, with exit 2 and the range named. The
# values here are the five shapes that refusal exists for: one below the range (`1`), one above it
# (`5000`), one bash would read as octal (`02000`, which is 1024 to bash where the stand-in would
# sleep 2000 ms), one of more digits than the range can hold (`18446744073709552616`, which wraps
# to 1000 in bash's 64-bit arithmetic while the stand-in reads it whole), and one that is no
# number at all (`abc`, which the arithmetic would read as the unset name it is, that is 0). A run
# that started on any of them would assert the wrong case and fail a build that is right.
for delay in 1 5000 02000 18446744073709552616 abc; do
  status=0
  E2E_SESSION_ACK_DELAY_MS="$delay" bash "$driver" >"$output_file" 2>&1 || status=$?
  [[ "$status" == 2 ]] || {
    printf 'the driver answered %s for E2E_SESSION_ACK_DELAY_MS=%s, want exit 2\n' "$status" "$delay" >&2
    cat "$output_file" >&2
    exit 1
  }
  [[ "$(<"$output_file")" == *"E2E_SESSION_ACK_DELAY_MS is ${delay}"* &&
    "$(<"$output_file")" == *"from 1000 to 2500"* ]] || {
    cat "$output_file" >&2
    exit 1
  }
done
printf 'PASS: refuses an ack delay outside its range, a leading-zero and an over-long one included, and starts no server\n'

# An explicit port is used as given; the driver never moves to another port. The port here is held
# by this test's own greeter on 127.0.0.1 for the whole test, so it is in use for every run below,
# and the greeter answers NATS's greeting, as a server left by an earlier run would, and counts
# every connection it takes.
readonly greeter_port_file="${temporary_dir}/greeter.port"
readonly greeter_connections_file="${temporary_dir}/greeter.connections"
: >"$greeter_connections_file"
GREETER_PORT_FILE="$greeter_port_file" GREETER_CONNECTIONS_FILE="$greeter_connections_file" bun -e '
  import { appendFileSync, writeFileSync } from "node:fs";
  const server = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        appendFileSync(process.env.GREETER_CONNECTIONS_FILE, "connection\n");
        socket.write("INFO {\"server_id\":\"not-the-drivers\"}\r\n");
      },
      data() {},
    },
  });
  writeFileSync(process.env.GREETER_PORT_FILE, String(server.port));
  setInterval(() => {}, 1 << 30);
' &
greeter_pid=$!
for _ in $(seq 1 100); do
  [[ -s "$greeter_port_file" ]] && break
  sleep 0.1
done
[[ -s "$greeter_port_file" ]] || {
  printf 'the stand-in NATS greeter never reported its port\n' >&2
  exit 1
}
greeter_port="$(<"$greeter_port_file")"
readonly greeter_port

# expect_occupied_refusal VARIABLE ERROR runs the driver with VARIABLE set to the greeter's port, and
# passes only when the run fails with ERR: ERROR and says "address already in use".
expect_occupied_refusal() {
  local variable="$1" error="$2"
  if env "${variable}=${greeter_port}" bash "$driver" >"$output_file" 2>&1; then
    cat "$output_file" >&2
    printf 'FAIL: the driver passed with %s=%s, a port this test holds\n' "$variable" "$greeter_port" >&2
    exit 1
  fi
  [[ "$(<"$output_file")" == *"ERR: ${error}"* && "$(<"$output_file")" == *"address already in use"* ]] || {
    cat "$output_file" >&2
    printf 'FAIL: with %s=%s held, the driver did not say "ERR: %s" and "address already in use"\n' \
      "$variable" "$greeter_port" "$error" >&2
    exit 1
  }
}

# On Linux natsd listens on a loopback address of its own, so the greeter's 127.0.0.1 port is no
# port of the driver's server: the driver's natsd takes E2E_NATS_PORT on its own address, the
# driver names that address, and nothing of the run dials the greeter. The run is stopped once it
# has named its NATS. Elsewhere natsd listens on 127.0.0.1, so it cannot bind the greeter's port,
# and the driver must stop there and say why, rather than run the whole acceptance against a server
# it did not start and report PASS for it.
if [[ "$(uname -s)" == Linux ]]; then
  : >"$first_output_file"
  E2E_NATS_PORT="$greeter_port" bash "$driver" >"$first_output_file" 2>&1 &
  first_pid=$!
  deadline=$((SECONDS + 120))
  until grep -q '^NATS: ' "$first_output_file"; do
    if ! kill -0 "$first_pid" 2>/dev/null || ((SECONDS >= deadline)); then
      cat "$first_output_file" >&2
      printf 'FAIL: with E2E_NATS_PORT=%s held on 127.0.0.1, the driver never named its NATS\n' "$greeter_port" >&2
      exit 1
    fi
    sleep 0.1
  done
  kill -TERM "$first_pid"
  wait "$first_pid" || true
  first_pid=""
  named="$(sed -n 's/^NATS: //p' "$first_output_file")"
  [[ "$named" =~ ^nats://127\.[0-9]+\.[0-9]+\.[0-9]+:${greeter_port}$ && "$named" != "nats://127.0.0.1:${greeter_port}" ]] || {
    cat "$first_output_file" >&2
    printf 'FAIL: with E2E_NATS_PORT=%s held on 127.0.0.1, the driver named %s, not its own address on that port\n' \
      "$greeter_port" "$named" >&2
    exit 1
  }
  [[ ! -s "$greeter_connections_file" ]] || {
    printf 'FAIL: the driver dialed the greeter on 127.0.0.1:%s %s time(s)\n' "$greeter_port" \
      "$(wc -l <"$greeter_connections_file")" >&2
    exit 1
  }
  printf 'PASS: with E2E_NATS_PORT held on 127.0.0.1, the driver ran its NATS on its own address (%s) and never dialed the holder\n' "$named"

  # A port that the native argument parser refuses ends the actual driver's child before it can
  # log readiness. The driver must report that early exit, not wait out its readiness budget.
  status=0
  E2E_NATS_PORT=not-a-port bash "$driver" >"$output_file" 2>&1 || status=$?
  if ((status == 0)); then
    cat "$output_file" >&2
    printf 'FAIL: the driver passed with E2E_NATS_PORT=not-a-port\n' >&2
    exit 1
  fi
  [[ "$(<"$output_file")" == *"ERR: the NATS server this script started ended before it was ready."* ]] || {
    cat "$output_file" >&2
    printf 'FAIL: the driver did not report its NATS child ending before readiness\n' >&2
    exit 1
  }
  [[ "$(<"$output_file")" == *'natsd: invalid value "not-a-port" for flag -p: parse error'* ]] || {
    cat "$output_file" >&2
    printf 'FAIL: the driver did not show the native invalid-port diagnostic\n' >&2
    exit 1
  }
  [[ "$(<"$output_file")" != *"PASS:"* ]] || {
    cat "$output_file" >&2
    printf 'FAIL: the driver reported PASS after its NATS child refused the port\n' >&2
    exit 1
  }
  printf 'PASS: an invalid NATS port reports the native child exit before readiness and never reports success\n'
else
  expect_occupied_refusal E2E_NATS_PORT 'the NATS server this script started ended before it was ready.'
  printf 'PASS: refuses to run against a NATS server it did not start (E2E_NATS_PORT in use)\n'
fi
expect_occupied_refusal E2E_PORT 'the listener this script started ended before it was listening.'
printf 'PASS: an E2E_PORT already in use fails with address already in use\n'

# A second run in the same checkout shares the first's out/e2e: its evidence, its logs and its
# JetStream store. Only the claim on out/e2e refuses it: the second run is refused on that lock
# before it starts any server, so it binds no port, and it must be refused before it removes
# anything; the first must then finish as if the second had never started.
readonly evidence_dir="${project_root}/packages/envoy/out/e2e"
# The poll below reads this file, so it exists before the run that fills it is started.
: >"$first_output_file"
bash "$driver" >"$first_output_file" 2>&1 &
first_pid=$!
# The driver prints its build line only once it holds out/e2e and has cleared it. Its output file is
# this test's own, so nothing a finished run left behind can be mistaken for it.
deadline=$((SECONDS + 60))
until grep -q '^building listener and NATS server$' "$first_output_file"; do
  if ! kill -0 "$first_pid" 2>/dev/null; then
    cat "$first_output_file" >&2
    printf 'FAIL: the first run ended before it held out/e2e\n' >&2
    exit 1
  fi
  if ((SECONDS >= deadline)); then
    cat "$first_output_file" >&2
    printf 'FAIL: the first run did not hold out/e2e within 60 seconds\n' >&2
    exit 1
  fi
  sleep 0.1
done
if bash "$driver" >"$output_file" 2>&1; then
  cat "$output_file" >&2
  printf 'FAIL: a second run in the same checkout passed while the first was still using out/e2e\n' >&2
  exit 1
fi
[[ "$(<"$output_file")" == *"another run of e2e-local.sh is using ${evidence_dir}; this run removed nothing."* ]] || {
  cat "$output_file" >&2
  printf 'FAIL: the second run did not say that another run holds %s\n' "$evidence_dir" >&2
  exit 1
}
first_rc=0
wait "$first_pid" || first_rc=$?
first_pid=""
if ((first_rc != 0)) || [[ "$(<"$first_output_file")" != *"PASS: "* ]]; then
  cat "$first_output_file" >&2
  printf 'FAIL: the first run exited %s after a second run in the same checkout was refused\n' "$first_rc" >&2
  exit 1
fi
[[ -s "${evidence_dir}/envelopes.jsonl" && -e "${evidence_dir}/listener.log" ]] || {
  printf 'FAIL: the first run passed, but its evidence in %s is gone\n' "$evidence_dir" >&2
  exit 1
}
printf 'PASS: refuses a second run in the same checkout, and the first finishes with its evidence\n'

# A run stopped part-way never reports success: a caller that sends TERM (a CI cancel, a timeout)
# sees 143, the run's own servers are gone, and out/e2e is free for the next run.
: >"$first_output_file"
bash "$driver" >"$first_output_file" 2>&1 &
first_pid=$!
deadline=$((SECONDS + 60))
until grep -q '^waiting for listener health$' "$first_output_file"; do
  if ! kill -0 "$first_pid" 2>/dev/null || ((SECONDS >= deadline)); then
    cat "$first_output_file" >&2
    printf 'FAIL: the run to be stopped never reached its listener-health wait\n' >&2
    exit 1
  fi
  sleep 0.1
done
kill -TERM "$first_pid"
stopped_rc=0
wait "$first_pid" || stopped_rc=$?
first_pid=""
if ((stopped_rc != 143)); then
  cat "$first_output_file" >&2
  printf 'FAIL: a run stopped with TERM exited %s, want 143\n' "$stopped_rc" >&2
  exit 1
fi
flock -n "${evidence_dir}/run.lock" true || {
  printf 'FAIL: a run stopped with TERM left %s locked\n' "$evidence_dir" >&2
  exit 1
}
printf 'PASS: a run stopped with TERM exits 143 and frees out/e2e\n'
