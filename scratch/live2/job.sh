#!/bin/bash
# job.sh <program:cases> ...: Envoy's program with the real launcher, listener and agents, in a Job.
here=$(cd "$(dirname "$0")" && pwd)
export PATH=$here:$PATH
repo=$PWD
W=$(mktemp -d); out=$W/live; mkdir -p "$out" $W/bin $W/adapters/claude-acp $W/adapters/codex-acp
# Until HubLead's commit has it: the launcher's first answer says that steering works.
grep -q 'SteeringKey' packages/daemon/internal/acphub/client.go || { echo "LAID OVER: steering.supported"; sed -i 's/^\t\tAgentInfo:       h.program.AgentInfo,$/&\n\t\tMeta: metaOf(legionacp.SteeringKey, legionacp.SteeringSupported{Supported: true}),/' packages/daemon/internal/acphub/client.go; }
grep -q 'SteeringKey' packages/daemon/internal/acphub/client.go || exit 3
(cd packages/daemon && go build -o $W/bin/legion ./cmd/legion) || exit 3
cp "$here/live_login.go" packages/envoy/cmd/envoy-agent/
cp "$here/serve_live_test.go" packages/envoy/internal/beside/
cp "$here/dispatch_live_test.go" packages/envoy/internal/dispatch/acpview/
node -e '
const fs = require("fs"), p = "packages/envoy/cmd/envoy-agent/main.go";
let s = fs.readFileSync(p, "utf8");
const at = s.indexOf("// login is the login of the agent");
if (at < 0) throw new Error("main.go has no login to replace");
s = s.slice(0, at);
for (const i of ["net/http", "github.com/sjawhar/envoy/cipheraddr", "github.com/sjawhar/envoy/internal/bus", "github.com/sjawhar/envoy/internal/cipherclient", "github.com/sjawhar/envoy/natscred"]) s = s.replace("\t\"" + i + "\"\n", "");
fs.writeFileSync(p, s);' || exit 3
(cd packages/envoy && CGO_ENABLED=0 go build -o $W/bin/envoy-agent ./cmd/envoy-agent && go test -c -o $W/bin/serve.test ./internal/beside && go test -c -tags testhooks -o $W/bin/dispatch.test ./internal/dispatch/acpview) || exit 3
echo BUILT
cp packages/daemon/docker/claude-code-acp/package*.json $W/adapters/claude-acp/
cp "$here/codex-package.json" $W/adapters/codex-acp/package.json
cp "$here/codex-package-lock.json" $W/adapters/codex-acp/package-lock.json
for a in claude-acp codex-acp; do (cd $W/adapters/$a && /work/bin/rt-npm-cache npm ci --no-audit --no-fund 2>&1 | tail -n 3); done
export LEGION=$W/legion-bin/legion ENVOY_AGENT=$W/bin/envoy-agent ADAPTERS=$W/adapters OMP=$LEGION_TEST_OMP SCRATCH=$out
mkdir $W/legion-bin && mv $W/bin/legion $LEGION
export CODEX_MODEL=${CODEX_MODEL:-openai/gpt-6-luna} # a model that Codex knows, as our agents have; for one that it does not know it has no apply_patch
export LIVE_ART=/work/tmp/live2-art; mkdir -p $LIVE_ART
export MODEL_URL=http://model-gateway.model-gateway.svc.cluster.local:4000 MODEL_TOKEN_CMD=/work/bin/model-token
code=0
for each in "$@"; do
  p=${each%%:*}; c=${each#*:}
  echo "=================== $p"
  export LIVE_DIR=$W/envoy-$p; mkdir $LIVE_DIR
  (cd packages/envoy/internal/beside && LIVE_DIR=$LIVE_DIR exec $W/bin/serve.test -test.run '^TestServeForTheLiveRun$' -test.v -test.timeout 0 > $LIVE_DIR/log 2>&1) & serve=$!
  (cd packages/envoy/internal/dispatch/acpview && LIVE_DIR=$LIVE_DIR exec $W/bin/dispatch.test -test.run '^TestDispatchForTheLiveRun$' -test.v -test.timeout 0 > $LIVE_DIR/dispatch.log 2>&1) & page=$!
  if [ "$c" = long ]; then
    pids=
    for i in $(seq 1 ${AGENTS:-3}); do (INDEX=$i timeout ${EACH:-3000} node "$here/mail.mjs" "$p" long > $LIVE_DIR/agent-$i.log 2>&1; e=$?; echo $e > $LIVE_DIR/ended-$i; exit $e) & pids="$pids $!"; done
    node "$here/measure.mjs" ${AGENTS:-3} 2>&1 | cut -c1-1500; r=${PIPESTATUS[0]}
    for i in $pids; do wait $i || r=1; done
    for i in $(seq 1 ${AGENTS:-3}); do echo "== agent $i"; cut -c1-700 $LIVE_DIR/agent-$i.log; done
  else
    timeout ${EACH:-1500} node "$here/mail.mjs" "$p" "$c" 2>&1 | cut -c1-700; r=${PIPESTATUS[0]}
  fi
  [ "$r" = 0 ] || code=1
  d=$(ls -td $out/r* | sed -n 1p)
  echo "== $p ended with $r; launcher.log"; tail -n 60 "$d/launcher.log" | cut -c1-400
  echo "== the serving test"; grep -aE 'panic|FAIL|fatal|_test.go' $LIVE_DIR/log | head -n 20 | cut -c1-300
  echo "== Dispatch's side"; grep -aE 'panic|FAIL|fatal|_test.go|cause=' $LIVE_DIR/dispatch.log | head -n 20 | cut -c1-300
  kill $serve $page
done
cd "$repo"; exit $code
