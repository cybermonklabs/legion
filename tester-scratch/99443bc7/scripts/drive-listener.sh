#!/usr/bin/env bash
# drive-listener.sh: main's real listener makes ENVOY_NOTIFICATIONS, allow_batched is set on as INFRA-7052's row sets it, the head's listener takes over, restarts, and lives through a natsd restart; the stream's settings are read at each step.
set -uo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); R=$N/real; F=$N/clone; TOOL=$R/zzstreamtool; W=$N/real-listener; mkdir -p $W/bin-start; export GOFLAGS=-p=2 GOMEMLIMIT=3GiB GOWORK=off
[ "$(cat $R/bin/.head)" = "$(git -C $F rev-parse HEAD)" ] || { echo "the binaries are not the head's"; exit 1; }
log() { echo "== $(date -u +%T) $*"; }
[ "$(cat $W/.main 2>/dev/null)" = "$(git -C $N/mainwt rev-parse HEAD)" ] || { (cd $N/mainwt/packages/envoy && go build -o $W/listener-main ./cmd/listener) || exit 1; git -C $N/mainwt rev-parse HEAD > $W/.main; }
cp $R/bin/* $W/bin-start/; cp $W/listener-main $W/bin-start/listener
log "generations: main $(git -C $N/mainwt rev-parse --short=8 HEAD) $(grep -ho 'streamConfigGeneration = [0-9]*' $N/mainwt/packages/envoy/internal/bus/stream.go), head $(git -C $F rev-parse --short=8 HEAD) $(grep -ho 'streamConfigGeneration = [0-9]*' $F/packages/envoy/internal/bus/stream.go)"
OUT=$W/devstack.out; : >"$OUT"; setsid "$F/packages/envoy/scripts/dev-stack.sh" --binaries "$W/bin-start" >"$OUT" 2>&1 & STACK=$!
trap 'kill -TERM "${DEV_STACK_PID:-$STACK}" 2>/dev/null; wait $STACK 2>/dev/null' EXIT
for _ in $(seq 1 240); do grep -q 'dev-stack: ready\.' "$OUT" && break; kill -0 $STACK 2>/dev/null || break; sleep 1; done
grep -q 'dev-stack: ready\.' "$OUT" || { log "dev-stack did not get ready"; tail -20 "$OUT"; exit 1; }
eval "$(grep -E '^\s*export (DISPATCH_URL|NATS_URLS|DEV_STACK_DIR|DEV_STACK_PID|ENVOY_URL)=' "$OUT" | sed 's/^\s*//')"
BIN_DIR=$(grep -oE 'binaries: +[^ ]+' "$OUT" | awk '{print $2}')
restarted() { local b; b=$(grep -c "dev-stack: $2 restarted" "$OUT"); kill -$1 "$DEV_STACK_PID"; for _ in $(seq 1 120); do [ "$(grep -c "dev-stack: $2 restarted" "$OUT")" -gt "$b" ] && break; sleep 1; done; sleep 5; }
health() { curl -sS -m 5 -o /dev/null -w "listener readyz %{http_code}\n" "$ENVOY_URL/readyz"; }
log "1. the stream that main's listener made"; "$TOOL" show
log "2. allow_batched set on"; "$TOOL" set-batched true; "$TOOL" show
log "3. main's listener restarts"; restarted USR2 listener; "$TOOL" show
"$TOOL" set-batched true; log "4. allow_batched on again where main's writer dropped it, then the head's listener takes over"; "$TOOL" show
cp "$R/bin/listener" "$BIN_DIR/listener.new" && mv -f "$BIN_DIR/listener.new" "$BIN_DIR/listener"; restarted USR2 listener; "$TOOL" show; health
log "5. the head's listener restarts"; restarted USR2 listener; "$TOOL" show; health
log "6. natsd restarts under the head's listener"; restarted USR1 natsd; "$TOOL" show; health
log done
