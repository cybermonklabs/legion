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
start issuer ./dev-oidc-issuer --token envoy-listener-e2e=system:serviceaccount:e2e:dispatch=/tmp/dispatch-listener-token
await_log issuer.log 'issuer listening url='
issuer=$(sed -n 's/.*issuer listening url=\([^ ]*\).*/\1/p' issuer.log)
# RIG_ENVOY_TOKEN and RIG_DISPATCH_TOKEN are the tokens answer-runner-kind.sh mints for the run and
# hands this container by name.
start listener env ENVOY_MACHINE_ID=answer-kind PORT=8080 ENVOY_LISTEN_HOST=0.0.0.0 \
  ENVOY_API_TOKEN="$RIG_ENVOY_TOKEN" ENVOY_OIDC_ISSUER="$issuer" ENVOY_OIDC_AUDIENCE=envoy-listener-e2e \
  ENVOY_DISPATCH_PRINCIPAL=system:serviceaccount:e2e:dispatch ./listener
start dispatch env DISPATCH_PORT=8081 DISPATCH_LISTEN_HOST=0.0.0.0 DISPATCH_SERVER_URL=http://127.0.0.1:8081 \
  DISPATCH_AGENT_TOKEN="$RIG_DISPATCH_TOKEN" DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
  ENVOY_ACCOUNT_TOKEN_FILE=/tmp/dispatch-listener-token ENVOY_TOKEN="$RIG_ENVOY_TOKEN" ENVOY_URL=http://127.0.0.1:8080 ./dispatch
start model ./driver/answer-kind.test proof-model
# A service dying ends the container. Keep its individual logs on the mounted scratch directory.
while :; do
  for pid in $pids; do kill -0 "$pid" 2>/dev/null || exit 1; done
  sleep 1
done
