#!/bin/sh
# Entry point of the kind proof's scratch service container. Each server binds in this container's
# private network namespace. Dispatch's issuer and JetStream are never published on the host.
set -eu
cd /rig
pids=
start() {
  name=$1
  shift
  "$@" >"$name.log" 2>&1 &
  pids="$pids $!"
}
stop() {
  for pid in $pids; do kill "$pid" 2>/dev/null || :; done
  wait
}
trap stop EXIT
trap 'exit 1' INT TERM
await_log() {
  log=$1 marker=$2 count=0
  until grep -q "$marker" "$log"; do
    count=$((count + 1))
    [ "$count" -lt 30 ] || { cat "$log" >&2; exit 1; }
    sleep 1
  done
}
start nats ./nats-server -js -a 0.0.0.0 -p 4222 -sd /tmp/nats
await_log nats.log 'Server is ready'
export NATS_URLS=nats://127.0.0.1:4222
FIXTUREBUCKETS_URL="$NATS_URLS" ./fixturebuckets >fixturebuckets.log 2>&1
start issuer ./dev-oidc-issuer \
  --token envoy-listener-e2e=system:serviceaccount:e2e:dispatch=/tmp/dispatch-listener-token \
  --token answer-kind-broker=system:serviceaccount:e2e:dispatch=/tmp/dispatch-broker-account \
  --token answer-kind-exchange=system:serviceaccount:e2e:daemon=/rig/kind-daemon-subject
await_log issuer.log 'issuer listening url='
issuer=$(sed -n 's/.*issuer listening url=\([^ ]*\).*/\1/p' issuer.log)
rig_ip=$(hostname -i)
broker_url=http://$rig_ip:13380
printf '%s\n' '{"secrets":[]}' >/tmp/broker-secrets.json
BROKER_LISTEN_ADDR=0.0.0.0:13380 BROKER_PUBLIC_URL="$broker_url" BROKER_DRAIN_SECONDS=0 \
  BROKER_SIGNIN=off BROKER_SECRETS_STORE=memory BROKER_SECRETS_PREFIX=answer-kind/ \
  BROKER_MEMORY_SECRETS_FILE=/tmp/broker-secrets.json \
  BROKER_K8S_OIDC_ISSUER="$issuer" BROKER_K8S_OIDC_AUDIENCE=answer-kind-broker \
  BROKER_EXCHANGE_K8S_AUDIENCE=answer-kind-exchange \
  BROKER_API_ACCOUNTS=dispatch=system:serviceaccount:e2e:dispatch \
  BROKER_EXCHANGE_ACCOUNTS=system:serviceaccount:e2e:daemon=A27=kind-proof@example.test=legion-daemon:A27 \
  start broker ./cipherd
await_log broker.log 'broker listening'
# RIG_ENVOY_TOKEN and RIG_DISPATCH_TOKEN are the tokens answer-runner-kind.sh mints for the run and
# hands this container by name.
ENVOY_API_TOKEN="$RIG_ENVOY_TOKEN" \
  ENVOY_MACHINE_ID=answer-kind PORT=8080 ENVOY_LISTEN_HOST=0.0.0.0 \
  ENVOY_OIDC_ISSUER="$issuer" ENVOY_OIDC_AUDIENCE=envoy-listener-e2e \
  ENVOY_DISPATCH_PRINCIPAL=system:serviceaccount:e2e:dispatch start listener ./listener
DISPATCH_AGENT_TOKEN="$RIG_DISPATCH_TOKEN" ENVOY_TOKEN="$RIG_ENVOY_TOKEN" \
  DISPATCH_PORT=8081 DISPATCH_LISTEN_HOST=0.0.0.0 DISPATCH_SERVER_URL=http://127.0.0.1:8081 \
  DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
  DISPATCH_PROOF_ORIGINS="http://$rig_ip:8081" DISPATCH_AGENT_SECRETS_URL="$broker_url" \
  DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=/tmp/dispatch-broker-account \
  ENVOY_ACCOUNT_TOKEN_FILE=/tmp/dispatch-listener-token ENVOY_URL=http://127.0.0.1:8080 start dispatch ./dispatch

# The wrapper changes only the memory-watch fixture answer. It execs the image's Oh My Pi,
# preserving the PID of the group leader that answer-runner started. Panes and probes are unchanged.
cat >driver/omp <<'EOF'
#!/bin/sh
if [ "$HOME" = /run/legion-answers/engine/home ] && [ "$1" = --mode ]; then
  set -- "$@" --extension /proof/watch-growth.ts
fi
exec /opt/omp/bin/omp "$@"
EOF
chmod 755 driver/omp
cat >driver/watch-growth.ts <<'EOF'
import { existsSync, readFileSync, renameSync, writeFileSync } from "node:fs";

export default function (pi) {
  pi.on("before_agent_start", (event) => {
    const crash = /\bA27-crash-([12])\b/.exec(event.prompt);
    const witness = /\bA27-cancel-1\b/.test(event.prompt) ? "cancel" :
      /\bA27-oom-1\b/.test(event.prompt) ? "oom" : crash ? `crash-${crash[1]}` : "";
    if (witness) {
      const file = `/run/legion-answers/${witness}-child`;
      if (crash && existsSync(file)) return; // Keep the first invocation's PID across daemon recovery.
      writeFileSync(`${file}.tmp`, `${process.pid}\n`);
      renameSync(`${file}.tmp`, file);
    }
    if (!/\bA27-watch-1\b/.test(event.prompt)) return;
    const root = "/run/legion-answers";
    const chunks = [];
    // /proc/<pid>/stat uses ") " to end the comm field. The third field after it is pgrp.
    const stat = readFileSync("/proc/self/stat", "utf8");
    const group = Number(stat.slice(stat.lastIndexOf(") ") + 2).split(" ")[2]);
    if (group !== process.pid) throw new Error("watch fixture Oh My Pi is not the group leader");
    const timer = setInterval(() => {
      // The shell opens this gate only after all four marked model requests are held.
      if (!existsSync(`${root}/watch-start`)) return;
      const chunk = new Uint8Array(32 * 1024 * 1024);
      // Charge physical pages to this process. Reserving virtual address space is not enough.
      for (let page = 0; page < chunk.length; page += 4096) chunk[page] = 1;
      chunks.push(chunk);
      if (chunks.length === 1) {
        writeFileSync(`${root}/watch-growth.tmp`, `${group}\n`);
        renameSync(`${root}/watch-growth.tmp`, `${root}/watch-growth`);
      }
      // 128 chunks add up to the whole 4 GiB limit, independent of the starting working set.
      if (chunks.length === 128) clearInterval(timer);
    }, 1000);
  });
}
EOF
start model ./driver/answer-kind.test proof-model
# A service dying ends the container. Keep its individual logs on the mounted scratch directory.
while :; do
  for pid in $pids; do kill -0 "$pid" 2>/dev/null || exit 1; done
  sleep 1
done
