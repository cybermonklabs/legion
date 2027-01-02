set -uo pipefail
A=$TMPDIR/app; Q=$TMPDIR/helpers; mkdir -p /work/ctl/shots "$A" "$Q" "$TMPDIR/home" || exit 4
env | cut -d= -f1 | grep -E 'DATABASE|NATS|POSTGRES|PG|PLAYWRIGHT|RT_' | sort | tr '\n' ' '; echo
echo "HELPERS64" | base64 -d | tar -xz -C "$Q"
git rev-parse HEAD
bun install --frozen-lockfile --ignore-scripts > /work/ctl/bun.log 2>&1 || /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/ctl/bun.log 2>&1 || tail -5 /work/ctl/bun.log
tar -xzf "$RT_INPUTS/app.tgz" -C "$A"; ls "$A"
db=${DISPATCH_TEST_DATABASE_URL:-${DATABASE_URL:-}}; [ -n "$db" ] || { echo "NO DATABASE ADDRESS"; exit 2; }
nats=${LEGION_TEST_NATS_URL:-nats://127.0.0.1:4222}; port=$(echo "$nats" | grep -oE '[0-9]+$'); echo "nats port $port"
sed -i "s/24239/$port/g" $Q/stream.py $Q/bucket54.py
python3 -I $Q/stream.py 2>&1 | cut -c1-120 | tail -2
runner=$(command -v node || command -v bun); echo "runner $runner"
"$runner" $Q/daemon.mjs serve "$TMPDIR/daemon.key" 24231 > /work/ctl/broker.log 2>&1 & broker=$!
echo the-page-account-token > "$TMPDIR/account"
serve() { env -i PATH="$PATH" HOME="$TMPDIR/home" XDG_CONFIG_HOME="$TMPDIR/home" XDG_DATA_HOME="$TMPDIR/home" TMPDIR="$TMPDIR/home" DATABASE_URL="$db" \
  DISPATCH_AGENT_TOKEN=page-rig-token DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=24230 \
  DISPATCH_AGENT_SECRETS_URL=http://127.0.0.1:24231 DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$TMPDIR/account" \
  DISPATCH_WEB_DIST=$A/envoy_image_web_dist DISPATCH_SERVER_URL=http://127.0.0.1:24230 DISPATCH_ADMINS=ada@example.com NATS_URLS="$nats" "$@" $A/dispatch > /work/ctl/dispatch-${1%%=*}.log 2>&1 &
  server=$!
  for i in $(seq 1 120); do curl -s -o /dev/null -m 2 http://127.0.0.1:24230/api/v1/whoami && return; kill -0 $server 2>/dev/null || { echo "DISPATCH ENDED"; tail -5 /work/ctl/dispatch-${1%%=*}.log | cut -c1-400; exit 3; }; sleep 1; done; }
mode=MODE; all=ACME,CORE,DELT,ECHO,ACMER,CORER,DELTR,ECHOR,HIDE; on=RIG=1; [ "$mode" != set ] || on=DISPATCH_PRIVATE_SWITCH=$all; echo "mode $mode"
stores=session-databases/system:serviceaccount:stores:session-databases=stores,archive/system:serviceaccount:stores:archive=stores
serve STORES=1 "$on" DISPATCH_OIDC_ISSUER=stores=http://127.0.0.1:24231 DISPATCH_OIDC_AUDIENCE=dispatch DISPATCH_PRIVACY_STORES="$stores" DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY=session-databases
sed -i 's/for k in ACME CORE BETA/for k in ACME CORE DELT ECHO ACMER CORER DELTR ECHOR/' $Q/seed.sh; bash $Q/seed.sh > /work/ctl/seed.log 2>&1; grep -c '\[20' /work/ctl/seed.log
h() { curl -s -m 30 -w ' [%{http_code}]' -H 'X-Dispatch-User: hana@example.com' -H 'Origin: http://127.0.0.1:24230' -H 'Content-Type: application/json' "$@" | cut -c1-200; }
echo "DAEMON|HIDE, another owner's private project: $(h http://127.0.0.1:24230/api/v1/whoami | tail -c 6) $(h -X POST http://127.0.0.1:24230/api/v1/projects --data '{"key":"HIDE","name":"HIDE"}' | tail -c 6) $(h -X PUT http://127.0.0.1:24230/api/v2/projects/HIDE/access --data '{"visibility":"private"}')"
long=the.legion.daemon.of-the-research-group@long-department.example.com
for pair in ACME:dora@example.com CORE:dora@example.com DELT:$long ECHO:$long; do for person in eve@example.com ${pair#*:}; do "$runner" $Q/daemon.mjs signin "$TMPDIR/daemon.key" http://127.0.0.1:24230 ${pair%%:*} $person 2>&1 | tee -a /work/ctl/daemon.log; done; done
export ANY_MODE=$mode DAEMON_TOOL="$Q/daemon.mjs" DAEMON_KEY="$TMPDIR/daemon.key" ASKS_REMOTE=1 ASKS_ROOT="$PWD/packages/dispatch/package.json"
one() { local part=$1 key=$2 size=$3 f="/work/ctl/$1-${ASKS_ENGINE:-chromium}-$3-$2.txt" try; for try in 1 2 3; do timeout 600 "$runner" $Q/any.mjs "$part" /work/ctl/shots "$key" "$size" > "$f" 2>&1; grep -qE 'has been closed|Target crashed|has disconnected' "$f" || break; done; { echo "BLOCK $part ${ASKS_ENGINE:-chromium} $size $key try $try"; cat "$f"; } > "$f.done"; }
lanes() { one $1 ACME 1440 & a=$!; one $1 CORE 390 & b=$!; (export ASKS_ENGINE=webkit ANY_PERSON=$long; one $1 DELT 1440) & c=$!; (export ASKS_ENGINE=webkit ANY_PERSON=$long; one $1 ECHO 390) & d=$!; wait $a $b $c $d; cat /work/ctl/$1-*.done; }
lanes both
python3 -I $Q/bucket54.py create 2>&1 | cut -c1-120 | tail -1; sleep 8
lanes silent
kill $server; wait $server 2>/dev/null
serve PLAIN=1 "$on"; lanes any
kill $server; wait $server 2>/dev/null
seed=$(python3 -I $Q/seed-nkey.py); echo "a seed of ${#seed} characters, $(echo "$seed" | cut -c1-2)"
if [ "$mode" = set ]; then serve DISPATCH_PRIVATE_SWITCH=; else serve NATS_NKEY_SEED="$seed"; fi; lanes static
kill $server $broker; wait $server 2>/dev/null; echo "asks exit 0"
