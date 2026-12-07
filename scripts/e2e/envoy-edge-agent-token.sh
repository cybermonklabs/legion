#!/usr/bin/env bash
# scripts/e2e/envoy-edge-agent-token.sh — the live proof of dispatch://INFRA-8301's check
# c-edge-client (R5, with rows of R1 to R3): an outside person's agent, set up from the docs page
# alone, sends and receives Envoy messages through the edge listener with only a Dispatch agent
# token and the edge's address, and the edge serves that token only the projects Dispatch says it
# sees now.
#
# The stack is packages/envoy/scripts/dev-stack.sh --callout --edge: the brokers running the NATS
# auth service, the shared listener, Dispatch, nats-server behind the auth service, and the edge
# listener forwarding to the shared listener, each the process production runs, built from this
# checkout (lib/callout-stack.sh's header says what --edge sets). Every project of the run is
# public: the auth service's grants of Dispatch and the listeners hold neither the bucket
# envoy_private_projects nor a private.<P>. subject, so Dispatch can neither write a limited
# member there nor publish a private project's events. A
# limited member sees only the projects whose access list names them, and the edge holds each
# session to the projects Dispatch's whoami answers its token, so limited members show what a
# token sees and what it does not. In Dispatch the script makes, as the stack's administrator:
# the public projects P (PEDGE), P2 (SEDGE), R (REDGE) and Q (QEDGE), an issue in P and one in P2,
# and three limited members: L, whom P's access list names; N, whom P's and P2's lists name; and
# M, whom R's list names. Q's list names nobody. As L, N and M through their own browser sessions
# it mints these agent tokens: L's T, T2 and T-revoke and N's T-remove, each listing the projects
# whose lists name its person, and M's T-R listing R. Dispatch's whoami must answer each token its
# id and those projects before any row runs. A person is made limited, and named on an access
# list or taken off one, by an SQL write of people and project_access with the notice the
# server's own write sends (dispatch_access_changed): the administrator's PUT /api/v2/members and
# the owner's PUT and DELETE /api/v1/projects/<key>/access/people/<email> each write a limited
# member's projects to envoy_private_projects in the same write, which the hub refuses Dispatch
# here (503 PRIVATE_BUCKET_UNAVAILABLE, nothing written).
#
# An in-house session S of P answers what it receives: this checkout's Oh My Pi extension under the
# stand-in host its suite drives (packages/pi-envoy/scripts/role-takeover/omp-client.ts), on the
# shared listener with its bearer, connected to the hub with its own broker token (NATS_AUTH=broker,
# traded for the stack's pod as nats-callout-sessions.sh trades), and holding P's role
# PEDGE.edge-answerer. The clients at the edge are each plugin's own code under its stand-in host:
# the Oh My Pi extension (omp-client.ts) and Claude Code's channel server under a stand-in `claude`
# that plays the Legion inbox (role-takeover/claude-client.ts --inbox). Each starts under `env -i`
# with no Envoy, Dispatch, broker, NATS or tailnet variable, only the stand-in host's own (PATH,
# HOME, TMPDIR, the heartbeat period its timer is kept by, its working directory and its log), and
# reads the docs block and nothing else: the fenced JSON block of
# docs/site/src/content/docs/dispatch/for-agents.md that the line
# `<!-- e2e: envoy-edge-agent-token -->` marks, with its two values, `envoy.url` and `envoy.token`,
# replaced by the edge's address and the row's token, written where the host reads it
# (~/.config/legion/envoy.json for Oh My Pi, $CLAUDE_CONFIG_DIR/envoy.json for Claude Code).
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/envoy-edge-agent-token.sh [--real-hosts] [--binaries <dir>]
#
# Each check prints `PASS <name>` or `FAIL <name>: <reason>`, every check runs whatever the one
# before it did, and the last line says how many passed; the run exits 0 only when all did.
#
#   receives (omp), receives (claude)  the client publishes to P's role
#                                      (notifications.role.PEDGE.edge-answerer) with its plugin's
#                                      envoy_publish, S receives it, S answers with envoy_send to
#                                      the client's session, and the host shows the answer
#   github-refused                     a registration through the edge with T following a GitHub
#                                      topic, one repository's and every repository's, is refused
#                                      403 github_not_served
#   refused-no-token                   each session route at the edge, and the relay socket, with no
#                                      Authorization, is refused 401 {"error":"unauthorized"},
#                                      naming no session and no project; nothing reaches the
#                                      shared listener's registry and nothing reaches S
#   refused-broker-token               a broker access token of the stack's pod, with a fresh DPoP
#                                      proof for each request, which the shared listener admits
#                                      (the control), is refused 401 at the edge on its routes and
#                                      its relay socket
#   not-bound                          T2's registration through the edge naming the session T
#                                      registered is refused 403 session_not_bound, and so is its
#                                      relay socket; a client of the docs block with T2 under that
#                                      session's id shows none of the message S sends the session,
#                                      which T's client shows (the control)
#   revoke-stops-delivery              a client with T-revoke follows P's issue while its comments
#                                      flow (one every 2 s); T-revoke is revoked in Dispatch at T;
#                                      the last comment of P the host shows came before T+60 s,
#                                      measured from the revoke to the first time the host showed
#                                      it, read about every second, and comments went on being
#                                      stored past T+60 s
#   access-lost-stops-delivery         the same for a client with N's T-remove, following P's and
#                                      P2's issues, when N is taken off P's access list at T, after
#                                      which Dispatch's whoami answers T-remove P2 alone; P2's
#                                      comments still reach the host in the ten seconds before T+60 s
#   refused-other-project              M's token T-R, which sees only R, is refused P's issue topic
#                                      (403 topic_not_in_project) and a publish to P's role (403),
#                                      and its session list names no session of P; the docs block's
#                                      client with T-R, which tried both through its own tools, has
#                                      shown nothing by the end of the run but its plugin's own
#                                      notice that the listener refused P's topic, P's comments
#                                      having flowed meanwhile, and S never received its message
#   hub-admits-edge-sessions           the hub's connection list (/connz?auth=true&state=all) names,
#                                      for every edge session that held a relay socket, a
#                                      connection the auth service admitted as
#                                      edge-session/<the edge's machine id>/<session>; every
#                                      admitted connection named edge-session/ is the edge's for a
#                                      session of this run; and no connection opened since the
#                                      edge's clients started is a static user's (its name holds no
#                                      "/"), nor one naming the edge's machine as any other user. A
#                                      connection the auth service refused (closed "Authentication
#                                      Failure", listed under the user its CONNECT named) is
#                                      admitted as nobody, and is counted apart
#
# Negative control, ENVOY_EDGE_CONTROL=no-token: every client at the edge starts from the docs block
# with `envoy.token` taken out, so its inbound is off and it registers nothing: both receives FAIL,
# and so do not-bound's control, the two timing rows (no frame flows before the change) and
# hub-admits-edge-sessions (no edge session holds a connection). The run then exits 1.
#
# Two kinds of host for the two receives rows:
#   default       what e2e.yaml runs on a hosted runner: the stand-in hosts above, with no model.
#   --real-hosts  the hosts themselves, as nats-callout-sessions.sh --real-hosts runs them: the
#                 pinned Oh My Pi binary in RPC mode (`omp --mode rpc`) with this checkout's
#                 pi-envoy packed as the release packs it (lib/pack-plugin.sh), and the pinned
#                 Claude Code under `legion claude-bridge` (built from this checkout) with this
#                 checkout's claude-envoy; each is told to call envoy_publish by a prompt, as a
#                 person tells their agent (the docs page's step 4), and shows S's answer as a card
#                 or a user turn. Each delivery may start a model turn, so this mode needs the model
#                 routes and the pins nats-callout-sessions.sh --real-hosts takes for these two
#                 hosts: LEGION_E2E_MODEL_BASE_URL, LEGION_E2E_MODEL_KEY_FILE (preflighted,
#                 lib/model-endpoint.sh), LEGION_E2E_MODEL_ID, LEGION_E2E_CLAUDE_MODEL,
#                 LEGION_E2E_OMP_PATH (default the build .omp-pin names, where mise has it; else
#                 the omp on PATH; else the worker image's /opt/omp/bin/omp, held to .omp-pin) and
#                 LEGION_E2E_CLAUDE_CODE_PIN (default the worker image's /opt/legion/claude-code,
#                 installed under $TMPDIR with `npm ci` and held to the pin); a missing input
#                 refuses the run, naming it. The model key reaches each host's environment alone,
#                 never an argv. Every other row's clients are the stand-in hosts in both modes:
#                 each drives its plugin's tools at a moment of the row's choosing and reads what
#                 its host shows with the time it showed it.
#
# It needs a Postgres server it may create two databases on and drops them on exit
# (LEGION_TEST_PG_DSN, else DATABASE_URL, as dev-stack.sh reads them), go (unless --binaries,
# passed on to dev-stack.sh, names the stack's binaries), bun with this checkout's node_modules
# (`bun install`), psql, curl, jq and python3; by default no model, no container and no
# credential, so a GitHub-hosted runner runs it. It inherits no AGENT_SECRETS_*, DISPATCH_*,
# ENVOY_*, NATS_*, OMP*, PI_*, ANTHROPIC_*, CLAUDE_* or OPENAI_* variable of its caller's: a Legion
# pod exports its deployment's, and none may reach this stack.
#
# ENVOY_EDGE_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed) keeps the
# stack's logs (dev-stack.log with its banner's ENVOY_TOKEN and DISPATCH_TOKEN lines taken out),
# each client's output, the docs block as read and each client's envoy.json with its token named by
# the token's id alone, and every answer the checks read; no file of it holds a token or a bearer.
# Exit status: 0 every check passed; 1 a check failed; 2 refused (an input or tool is
# missing, the docs block cannot be read, a pin does not match, or the stack, Dispatch's people and
# projects, S or a client did not start).
set -Eeuo pipefail

pg_dsn=${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}
evidence=${ENVOY_EDGE_EVIDENCE_DIR:-}
control=${ENVOY_EDGE_CONTROL:-}
# --real-hosts is this script's own; every other argument is dev-stack.sh's.
hosts=plugins
stack_args=()
for argument in "$@"; do
  if [ "$argument" = --real-hosts ]; then hosts=real; else stack_args+=("$argument"); fi
done
for variable in $(compgen -e); do
  case $variable in
    AGENT_SECRETS_* | DISPATCH_* | ENVOY_* | NATS_* | OMP* | PI_* | ANTHROPIC_* | CLAUDE_* | OPENAI_* | DATABASE_URL | LEGION_TEST_PG_DSN) unset "$variable" ;;
  esac
done
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
drivers=$root/packages/pi-envoy/scripts/role-takeover
channel_server=$root/packages/claude-envoy/bin/envoy-channel.ts
docs_page=$root/docs/site/src/content/docs/dispatch/for-agents.md
docs_marker='<!-- e2e: envoy-edge-agent-token -->'

refuse() {
  echo "envoy-edge-agent-token: $*" >&2
  exit 2
}
note() { echo "   $*"; }
# lib/model-endpoint.sh's own failures go out through this one.
fail() { refuse "$*"; }

# ---- the inputs, the tools and the docs block, checked before anything starts -----------------
case $control in
  "" | no-token) ;;
  *) refuse "ENVOY_EDGE_CONTROL is \"$control\"; the one control is no-token" ;;
esac
[ -n "$pg_dsn" ] || refuse "name a Postgres server it may create databases on: LEGION_TEST_PG_DSN or DATABASE_URL"
for tool in bun psql curl jq python3; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
[ -f "$root/node_modules/nats/package.json" ] || refuse "$root/node_modules has no nats package: run bun install"

# docs_block: the JSON block the docs page marks for this proof: the fenced ```json block whose
# opening fence is the line after the marker, up to its closing fence. Nothing else of the page is
# read, so the clients are set up from the text a person copies.
docs_block() {
  awk -v marker="$docs_marker" '
    state == 0 && $0 == marker { state = 1; next }
    state == 1 { if ($0 == "```json") { state = 2; next } exit 3 }
    state == 2 { if ($0 == "```") { closed = 1; exit 0 } print }
    END { if (!closed) exit 3 }' "$docs_page"
}
[ -r "$docs_page" ] || refuse "$docs_page, the docs page whose block the clients are set up from, cannot be read"
block=$(docs_block) || refuse "$docs_page holds no fenced json block on the line after \"$docs_marker\""
jq -e '(.envoy.url | type == "string") and (.envoy.token | type == "string")' <<<"$block" >/dev/null 2>&1 ||
  refuse "the docs block after \"$docs_marker\" is no JSON object with envoy.url and envoy.token strings: $block"

if [ "$hosts" = real ]; then
  for tool in go npm setsid mkfifo; do
    command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
  done
  model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
  model_key_file=${LEGION_E2E_MODEL_KEY_FILE:-}
  model_id=${LEGION_E2E_MODEL_ID:-}
  claude_model=${LEGION_E2E_CLAUDE_MODEL:-}
  omp_pin=$(<"$root/.omp-pin")
  omp_build=${omp_pin##*@}
  pinned_omp=$(mise where "$omp_pin" 2>/dev/null || true)
  if [ -n "${LEGION_E2E_OMP_PATH:-}" ]; then
    omp_bin=$LEGION_E2E_OMP_PATH
  elif [ -n "$pinned_omp" ] && [ -x "$pinned_omp/bin/omp" ]; then
    omp_bin=$pinned_omp/bin/omp
  else
    omp_bin=$(command -v omp || echo /opt/omp/bin/omp)
  fi
  claude_pin=${LEGION_E2E_CLAUDE_CODE_PIN:-/opt/legion/claude-code}
  # shellcheck source=scripts/e2e/lib/model-endpoint.sh
  . "$root/scripts/e2e/lib/model-endpoint.sh"
  # shellcheck source=scripts/e2e/lib/omp-pin.sh
  . "$root/scripts/e2e/lib/omp-pin.sh"
  [ -n "$model_base_url" ] || refuse "LEGION_E2E_MODEL_BASE_URL is required with --real-hosts: the endpoint both hosts call"
  if why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
    refuse "LEGION_E2E_MODEL_BASE_URL $why"
  fi
  [ -r "$model_key_file" ] || refuse "LEGION_E2E_MODEL_KEY_FILE names '$model_key_file', which cannot be read"
  [[ $model_id =~ ^anthropic/[^[:space:]]+$ ]] || refuse "LEGION_E2E_MODEL_ID is '$model_id'; it must be anthropic/<id>"
  [ -n "$claude_model" ] || refuse "LEGION_E2E_CLAUDE_MODEL is required with --real-hosts: the model id Claude Code runs"
  [[ -n "$omp_bin" && -x "$omp_bin" ]] || refuse "LEGION_E2E_OMP_PATH names '$omp_bin', which is no executable omp"
  # .omp-pin names <backend>:<owner>/oh-my-pi@<release>-<build>; omp --version prints
  # omp/<release> alone, and a mise install's directory names its build.
  omp_release=${omp_build%%-*}
  omp_reported=$("$omp_bin" --version 2>/dev/null | head -n 1) || true
  [ "$omp_reported" = "omp/$omp_release" ] ||
    refuse "$omp_bin prints --version '$omp_reported'; .omp-pin names $omp_pin (omp/$omp_release)"
  omp_real=$(realpath -e -- "$omp_bin")
  omp_refusal=$(omp_install_refusal "$omp_pin" "$omp_real")
  [ -z "$omp_refusal" ] || refuse "$omp_refusal"
  { [ -r "$claude_pin/package.json" ] && [ -r "$claude_pin/package-lock.json" ]; } ||
    refuse "LEGION_E2E_CLAUDE_CODE_PIN names $claude_pin, which holds no package.json and package-lock.json pinning @anthropic-ai/claude-code"
  claude_version=$(jq -er '.dependencies["@anthropic-ai/claude-code"]' "$claude_pin/package.json") ||
    refuse "$claude_pin/package.json pins no @anthropic-ai/claude-code"
  natives=$HOME/.omp/natives
fi

[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/envoy-edge-agent-token-evidence.XXXXXX")
mkdir -p "$evidence/answers" "$evidence/envoy-json"
scratch=$(mktemp -d "${TMPDIR:-/tmp}/envoy-edge-agent-token.XXXXXX")
work=$scratch
mkdir -p "$work/logs" "$work/tokens" "$work/cookies"
chmod 700 "$work/tokens" "$work/cookies"
printf '%s\n' "$block" >"$evidence/docs-block.json"
echo "envoy-edge-agent-token: evidence in $evidence (hosts: $hosts${control:+, control: $control})"

# ---- teardown -----------------------------------------------------------------------------------
stack_pid=""
scenario_pids=()
scenario_fds=()
transcripts=()
cleanup_running=false
teardown() {
  local pid fd out
  [ "$cleanup_running" = false ] || return 0
  cleanup_running=true
  trap - EXIT
  trap '' INT TERM
  set +e
  # A client's input ending is its host going away: it deregisters its session and exits; one
  # still running 5 s later is killed with its process group.
  for fd in "${scenario_fds[@]}"; do
    exec {fd}>&-
  done
  for pid in "${scenario_pids[@]}"; do
    for _ in $(seq 1 50); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.1
    done
    kill -- "-$pid" 2>/dev/null || kill "$pid" 2>/dev/null
    wait "$pid" 2>/dev/null
  done
  if [ -n "$stack_pid" ] && kill -0 "$stack_pid" 2>/dev/null; then
    kill -TERM "$stack_pid"
    wait "$stack_pid" 2>/dev/null
  fi
  cp -R "$work/logs" "$evidence/client-logs" 2>/dev/null
  for out in "$work"/*.out; do
    [ -f "$out" ] && cp "$out" "$evidence/client-logs/"
  done
  if [ -n "${claude_home:-}" ] && declare -F claude_transcript >/dev/null; then
    out=$(claude_transcript) && transcripts+=("$out")
  fi
  if [ -d "$work/real" ]; then
    mkdir -p "$evidence/sessions"
    for out in "$work"/real/*/rpc.log "$work"/real/*/stderr.log; do
      [ -f "$out" ] && cp "$out" "$evidence/sessions/$(basename "$(dirname "$out")")-$(basename "$out")"
    done
    for out in "${transcripts[@]}"; do
      [ -f "$out" ] && cp "$out" "$evidence/sessions/"
    done
  fi
  [ -z "${DEV_STACK_DIR:-}" ] || cp -R "$DEV_STACK_DIR/logs" "$evidence/stack-logs" 2>/dev/null
  [ ! -f "${stack_log:-}" ] || grep -Ev '^  export (DISPATCH|ENVOY)_TOKEN=' "$stack_log" >"$evidence/dev-stack.log"
  # The scratch directory holds every token the run minted; it goes, and the evidence keeps none.
  case $scratch in
    "${TMPDIR:-/tmp}"/envoy-edge-agent-token.*) rm -rf -- "$scratch" ;;
  esac
  case ${claude_tmp:-} in
    /tmp/eat-claude.*) rm -rf -- "$claude_tmp" ;;
  esac
  case ${stack_tmp:-} in
    /tmp/eat-stack.*) rm -rf -- "$stack_tmp" ;;
  esac
  echo "envoy-edge-agent-token: evidence kept in $evidence"
}
cleanup() {
  teardown
  exit "$1"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

# wait_for SECONDS COMMAND...: runs COMMAND every 0.2 s until it succeeds; 1 once SECONDS passed.
wait_for() {
  local deadline=$((SECONDS + $1))
  shift
  until "$@"; do
    ((SECONDS < deadline)) || return 1
    sleep 0.2
  done
}
# now_ms: the wall clock in Unix milliseconds.
now_ms() {
  local micro=${EPOCHREALTIME//[!0-9]/}
  printf '%s' "$((micro / 1000))"
}

# ---- the real hosts' pieces, built from this checkout before anything starts ------------------
if [ "$hosts" = real ]; then
  mkdir -p "$work/bin" "$work/real" "$work/npm-cache"
  (umask 077 && tr -d '[:space:]' <"$model_key_file" >"$work/model-key")
  [ -s "$work/model-key" ] || refuse "LEGION_E2E_MODEL_KEY_FILE ($model_key_file) holds no key"
  model_key_preflight "$model_base_url" "$work/model-key" "$work/model-header" \
    "LEGION_E2E_MODEL_KEY_FILE ($model_key_file)"
  (cd "$root/packages/daemon" && go build -o "$work/bin/legion" ./cmd/legion) >"$work/logs/build-legion.log" 2>&1 ||
    refuse "legion did not build; see $work/logs/build-legion.log"
  tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack" 2>"$work/logs/pack-pi-envoy.log") ||
    refuse "pi-envoy did not pack; see $work/logs/pack-pi-envoy.log"
  mkdir -p "$work/pi-envoy"
  tar xzf "$tarball" -C "$work/pi-envoy" --strip-components=1
  pi_plugin=$work/pi-envoy/dist/envoy.js
  [ -r "$pi_plugin" ] || refuse "the packed pi-envoy holds no dist/envoy.js"
  claude_plugin=$work/claude-envoy
  (cd "$root" && bun packages/claude-envoy/scripts/build.ts --out "$claude_plugin") >"$work/logs/build-claude-envoy.log" 2>&1 ||
    refuse "claude-envoy did not build; see $work/logs/build-claude-envoy.log"
  [ -r "$claude_plugin/dist/envoy-channel.js" ] || refuse "$claude_plugin has no dist/envoy-channel.js"
  mkdir -p "$work/claude-code"
  cp "$claude_pin/package.json" "$claude_pin/package-lock.json" "$work/claude-code/" ||
    refuse "could not copy the Claude Code pin out of $claude_pin"
  (cd "$work/claude-code" && npm ci --ignore-scripts --omit=dev --no-audit --no-fund --cache "$work/npm-cache") \
    >"$work/logs/npm-claude-code.log" 2>&1 ||
    refuse "installing the Claude Code $claude_version that $claude_pin pins failed; see $work/logs/npm-claude-code.log"
  claude_bin=$work/claude-code/node_modules/@anthropic-ai/claude-code-linux-x64/claude
  [ -x "$claude_bin" ] || refuse "the install left no executable at $claude_bin"
  claude_reported=$("$claude_bin" --version) || refuse "the installed Claude Code does not run"
  [ "${claude_reported%% *}" = "$claude_version" ] ||
    refuse "the installed Claude Code prints --version '$claude_reported'; $claude_pin pins $claude_version"
  note "Claude Code $claude_reported from $claude_pin; $omp_reported ($omp_real) as .omp-pin names; pi-envoy packed, claude-envoy built, legion built"
fi

# ---- the stack ----------------------------------------------------------------------------------
# The stack's log is the scratch directory's: its banner exports the shared listener's and
# Dispatch's bearers (ENVOY_TOKEN, DISPATCH_TOKEN), which this run reads from it, and teardown
# copies it to the evidence without those two lines.
stack_log=$work/dev-stack.log
echo "envoy-edge-agent-token: starting dev-stack.sh --callout --edge (log $evidence/dev-stack.log once the run ends)"
# The stack's TMPDIR is short and of its own: dev-stack.sh binds unix sockets in its work directory,
# and a socket path past 107 bytes is refused, which a caller's deep TMPDIR can pass. The server
# reaches it as LEGION_TEST_PG_DSN for that one command, never in its arguments.
stack_tmp=$(mktemp -d /tmp/eat-stack.XXXXXX)
LEGION_TEST_PG_DSN=$pg_dsn TMPDIR=$stack_tmp bash "$root/packages/envoy/scripts/dev-stack.sh" --callout --edge "${stack_args[@]}" \
  >"$stack_log" 2>&1 &
stack_pid=$!
stack_ready() {
  grep -q '^dev-stack: ready\.' "$stack_log" 2>/dev/null && return 0
  kill -0 "$stack_pid" 2>/dev/null || {
    tail -n 30 "$stack_log" >&2
    refuse "dev-stack.sh stopped before it was ready"
  }
  return 1
}
wait_for 1200 stack_ready || refuse "dev-stack.sh was not ready within 20 minutes; see $evidence/dev-stack.log"
while IFS= read -r line; do
  name=${line#  export }
  value=${name#*=}
  name=${name%%=*}
  value=${value#\"}
  value=${value%\"}
  [ "$name" = PATH ] && value="${value%%:*}:$PATH"
  printf -v "$name" '%s' "$value"
done < <(sed -n 's/^\(  export [A-Z_0-9]*=.*\)$/\1/p' "$stack_log")
for required in AGENT_SECRETS_URL ENVOY_URL ENVOY_TOKEN NATS_URLS DISPATCH_URL DEV_STACK_DIR \
  DEV_STACK_EXCHANGE_TOKEN_FILE DEV_STACK_POD_TOKEN_FILE DEV_STACK_REGISTRAR_TOKEN_FILE \
  DEV_STACK_NATS_MONITOR_URL DEV_STACK_EDGE_URL DEV_STACK_EDGE_MACHINE_ID DEV_STACK_EXCHANGE_PROJECT \
  DEV_STACK_DISPATCH_ADMIN; do
  [ -n "${!required:-}" ] || refuse "dev-stack.sh exported no $required"
done
edge=$DEV_STACK_EDGE_URL
# Dispatch's own database, for the access writes' stand-in: the server the run's databases are
# on, named as the banner names it, with the database this stack created.
# shellcheck source=packages/envoy/scripts/lib/pg-url.sh
. "$root/packages/envoy/scripts/lib/pg-url.sh"
dispatch_db=$(grep -o 'dev_stack_dispatch_[a-z0-9]*' "$stack_log" | head -n1 || true)
[ -n "$dispatch_db" ] || refuse "the stack's banner names no Dispatch database"
[[ "$pg_dsn" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]] || refuse "the Postgres URL is not postgres://<user>@<host>:<port>/<database>"
dispatch_database_url="${BASH_REMATCH[1]}/${dispatch_db}${BASH_REMATCH[3]:-}"
dispatch_psql() { pg_url_run "$dispatch_database_url" psql -v ON_ERROR_STOP=1 -q -At "$@"; }

# ---- Dispatch's people, projects, issues and agent tokens ---------------------------------------
run=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
P=PEDGE
P2=SEDGE
R=REDGE
Q=QEDGE
role="$P.edge-answerer"
role_topic="notifications.role.$role"
admin=$DEV_STACK_DISPATCH_ADMIN
limited="lim-$run@outside.example"
leaver="leave-$run@outside.example"
other="other-$run@outside.example"

# sign_in WHO LOGIN: LOGIN's browser session at Dispatch's dev sign-in route, kept as WHO's.
sign_in() {
  local status
  status=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 20 -c "$work/cookies/$1" \
    "$DISPATCH_URL/auth/_dev/signin?login=$2") || status=unreachable
  { [ "$status" = 302 ] && grep -q dsession "$work/cookies/$1" 2>/dev/null; } ||
    refuse "Dispatch's dev sign-in answered $2 $status with no session cookie"
}
# as_person WHO METHOD PATH OUT [BODY]: the status Dispatch answers WHO's browser session, with
# the origin every cookie write needs, its body in OUT.
as_person() {
  local -a data=()
  local code
  [ -z "${5:-}" ] || data=(-H 'Content-Type: application/json' --data-binary "$5")
  code=$(curl -sS --max-time 20 -o "$4" -w '%{http_code}' -X "$2" -b "$work/cookies/$1" \
    -H "Origin: $DISPATCH_URL" "${data[@]}" "$DISPATCH_URL$3") || code=unreachable
  printf '%s' "$code"
}
# setup WHAT WHO METHOD PATH [BODY]: as_person, refusing the run unless Dispatch answers 2xx; the
# answer goes to the evidence as answers/setup-WHAT.json.
setup() {
  local out=$evidence/answers/setup-$1.json code
  code=$(as_person "$2" "$3" "$4" "$out" "${5:-}")
  case $code in
    2??) ;;
    *) refuse "setting Dispatch up ($1: $3 $4 as $2) answered $code: $(head -c 300 "$out")" ;;
  esac
}
sign_in admin "$admin"
sign_in limited "$limited"
sign_in leaver "$leaver"
sign_in other "$other"
# The project the stack's pod trades under: with --edge the brokers ask Dispatch about it at each
# trade, so S's trade needs it held and seen by the pod's person, the administrator.
for project in "$DEV_STACK_EXCHANGE_PROJECT" "$P" "$P2" "$R" "$Q"; do
  code=$(as_person admin POST /api/v1/projects "$evidence/answers/setup-project-$project.json" \
    "$(jq -cn --arg k "$project" '{key: $k, name: ("edge e2e " + $k)}')")
  # The pod's project may be one Dispatch holds already; every other is this run's own.
  [ "$code" = 201 ] || { [ "$code" = 409 ] && [ "$project" = "$DEV_STACK_EXCHANGE_PROJECT" ]; } ||
    refuse "creating project $project as $admin answered $code: $(head -c 300 "$evidence/answers/setup-project-$project.json")"
done
# access_notice: the notice each access write of the server sends in its own transaction
# (store.AccessChangedChannel), so every Dispatch process reads what it keeps of a viewer afresh.
access_notice="select pg_notify('dispatch_access_changed', '');"
# The stand-in for the administrator's PUT /api/v2/members and the owner's PUT
# /api/v1/projects/<key>/access/people/<email> (the header says why): L, N and M limited, P's list
# naming L and N, P2's naming N, R's naming M, every project public and owned by the administrator.
dispatch_psql \
  -c "update people set member_kind = 'restricted' where email in ('$limited', '$leaver', '$other') returning email;" \
  -c "insert into project_access (project_key, principal_kind, principal, added_by) values ('$P', 'person', '$limited', jsonb_build_object('kind', 'user', 'id', '$admin')), ('$P', 'person', '$leaver', jsonb_build_object('kind', 'user', 'id', '$admin')), ('$P2', 'person', '$leaver', jsonb_build_object('kind', 'user', 'id', '$admin')), ('$R', 'person', '$other', jsonb_build_object('kind', 'user', 'id', '$admin'));" \
  -c "$access_notice" \
  >"$work/logs/limited-members.log" 2>&1 ||
  refuse "could not make $limited, $leaver and $other limited members on the lists of $P, $P2 and $R: $(tr '\n' ' ' <"$work/logs/limited-members.log")"
[ "$(grep -c '@outside\.example$' "$work/logs/limited-members.log")" = 3 ] ||
  refuse "the stand-in made $(grep -c '@outside\.example$' "$work/logs/limited-members.log") of the three people limited: Dispatch's sign-in wrote no row of the others"
dispatch_psql -c "select key, visibility, owner, coalesce((select string_agg(principal, ' ' order by principal) from project_access a where a.project_key = p.key), '') from projects p where key in ('$P', '$P2', '$R', '$Q') order by key;" \
  -c "select email, member_kind from people where email in ('$limited', '$leaver', '$other') order by email;" \
  >"$evidence/answers/setup-projects.txt" 2>&1 || true
# issue_key PROJECT: the key Dispatch gave the issue the run made in PROJECT.
setup issue-p admin POST /api/v1/issues "$(jq -cn --arg p "$P" '{project: $p, title: "edge e2e flow"}')"
p_issue=$(jq -r '.key // .issue.key // empty' "$evidence/answers/setup-issue-p.json")
setup issue-p2 admin POST /api/v1/issues "$(jq -cn --arg p "$P2" '{project: $p, title: "edge e2e flow"}')"
p2_issue=$(jq -r '.key // .issue.key // empty' "$evidence/answers/setup-issue-p2.json")
{ [ -n "$p_issue" ] && [ -n "$p2_issue" ]; } || refuse "Dispatch named no key for the issues made in $P and $P2"
issue_topic() { printf 'notifications.dispatch.issue.%s.%s.>' "$1" "$2"; }

# mint NAME WHO PROJECT...: WHO's agent token NAME listing the projects; the token goes to a file of
# its own, 0600, read by each use and never printed, and its id to token_id[NAME]. Dispatch's whoami
# must answer the token that id and exactly those projects, sorted: the projects whose lists name
# WHO, a limited member, which the run lists on each token too.
declare -A token_id token_file
mint() {
  local name=$1 who=$2 out code expected answer
  shift 2
  out=$work/tokens/$name.json
  code=$(as_person "$who" POST /api/v1/me/agent-tokens "$out" \
    "$(jq -cn --arg n "edge e2e $name" '{name: $n, projects: $ARGS.positional}' --args "$@")")
  [ "$code" = 201 ] || refuse "minting $who's agent token $name answered $code: $(jq -c 'del(.token)' "$out" 2>/dev/null | head -c 300)"
  token_file[$name]=$work/tokens/$name
  # The token, and the header each request presents it in, each in a 0600 file of the scratch
  # directory, which curl reads (-H @file) and no argv carries.
  (umask 077 && jq -j '.token' "$out" >"${token_file[$name]}" &&
    printf 'Authorization: Bearer %s\n' "$(<"${token_file[$name]}")" >"${token_file[$name]}.header")
  token_id[$name]=$(jq -r '.id' "$out")
  rm -f -- "$out"
  expected=$(jq -cn '$ARGS.positional | sort' --args "$@")
  answer=$evidence/answers/whoami-$name.json
  code=$(curl -sS --max-time 20 -o "$answer" -w '%{http_code}' \
    -H "@${token_file[$name]}.header" "$DISPATCH_URL/api/v1/whoami") || code=unreachable
  { [ "$code" = 200 ] && jq -e --arg id "${token_id[$name]}" --argjson want "$expected" \
    '.token_id == $id and ((.projects // []) | sort) == $want' "$answer" >/dev/null; } ||
    refuse "Dispatch's whoami answered token $name (${token_id[$name]}) $code $(head -c 300 "$answer"), not its id and the projects $expected: the rows need exactly those"
}
mint main limited "$P"
mint second limited "$P"
mint revoke limited "$P"
mint remove leaver "$P" "$P2"
mint other other "$R"
note "Dispatch: every project public; limited members $limited on $P's list, $leaver on $P's and $P2's, $other on $R's, $Q's naming nobody; issues $p_issue and $p2_issue; tokens main, second, revoke ($P), remove ($P, $P2) and other ($R)"

# edge_envoy_json NAME FILE LABEL: the docs block with its two values filled from this run, the
# edge's address and token NAME's token (taken out under the no-token control), written to FILE
# 0600; the evidence keeps a copy as envoy-json/LABEL.json naming the token by its id alone.
edge_envoy_json() {
  local filled
  if [ "$control" = no-token ]; then
    filled=$(jq --arg url "$edge" '.envoy.url = $url | del(.envoy.token)' <<<"$block")
  else
    filled=$(jq --arg url "$edge" --rawfile token "${token_file[$1]}" '.envoy.url = $url | .envoy.token = $token' <<<"$block")
  fi
  (umask 077 && printf '%s\n' "$filled" >"$2")
  jq --arg id "<token ${token_id[$1]}>" 'if .envoy.token then .envoy.token = $id else . end' "$2" \
    >"$evidence/envoy-json/$3.json"
}

# ---- S, the in-house session of P on the shared listener ------------------------------------------
# A session trades only under a name its pod is registered for: the registrar stands in for the
# daemon that writes that row as it starts a pod (nats-callout-sessions.sh's register_session).
register_session() {
  local session=$1 code sent
  sent=$(mktemp -d "$work/register.XXXXXX")
  (umask 077 && printf 'Authorization: Bearer %s\n' "$(<"$DEV_STACK_REGISTRAR_TOKEN_FILE")" >"$sent/header")
  (umask 077 && jq -cn --rawfile p "$DEV_STACK_POD_TOKEN_FILE" --arg s "$session" \
    '{pod_token: ($p | sub("\n+$"; "")), session: $s}' >"$sent/body")
  code=$(curl -sS --max-time 20 -o "$evidence/answers/register-$session.json" -w '%{http_code}' \
    -X POST "$AGENT_SECRETS_URL/v1/oauth/exchange/pod-sessions" \
    -H "@$sent/header" -H 'Content-Type: application/json' --data-binary "@$sent/body") || code=unreachable
  rm -rf -- "$sent"
  [ "$code" = 200 ] || [ "$code" = 201 ] || [ "$code" = 204 ] ||
    refuse "registering the pod for $session answered $code: $(head -c 300 "$evidence/answers/register-$session.json")"
}
broker_env=(
  AGENT_SECRETS_URL="$AGENT_SECRETS_URL"
  AGENT_SECRETS_MACHINE_IDENTITY=kubernetes
  AGENT_SECRETS_MACHINE_TOKEN_FILE="$DEV_STACK_EXCHANGE_TOKEN_FILE"
)
heartbeat_ms=5000
# How long a client's first registration may take to reach the shared listener. Under the no-token
# control none ever does, and the run goes on after a short look.
register_wait=60
[ "$control" != no-token ] || register_wait=5
client_reply_timeout=60
# clients.sh's client_fifo, client_ready and send: one stdin fifo per client, its ready line, and
# one command answered on its stdout.
# shellcheck source=packages/pi-envoy/scripts/role-takeover/clients.sh
source "$drivers/clients.sh"
# close_held_fifos: closes, in a client's own subshell, the end this shell holds of every client's
# fifo, so each client sees its input end when this shell closes its own at teardown.
close_held_fifos() {
  local fd
  for fd in "${scenario_fds[@]}"; do
    exec {fd}>&-
  done
}
# ask LABEL JSON: one command to a client, as clients.sh's send, with the answer in `reply`; a
# command the client answers ok:false (a tool that threw) is an answer the rows read, not a refusal
# of the run. Non-zero when the client answers nothing within client_reply_timeout. Its id is
# random rather than counted: shown and shown_count ask in a subshell, whose count the next ask
# would never see, and a repeated id would read an earlier answer.
ask() {
  local label=$1 id
  id="ask-${SRANDOM}-${SRANDOM}"
  printf '%s\n' "$(jq -c --arg id "$id" '. + {id: $id}' <<<"$2")" >&"${client_fd[$label]}"
  asked_answered() { grep -q "\"id\":\"${id}\"" "${client_out[$label]}"; }
  reply=""
  wait_for "$client_reply_timeout" asked_answered || return 1
  reply=$(grep -F "\"id\":\"${id}\"" "${client_out[$label]}" | tail -n 1)
}
# deliveries LABEL: every message the stand-in host LABEL shows, one JSON string a line.
deliveries() {
  ask "$1" '{"op":"deliveries"}' || return 1
  jq -c '((.deliveries // []) + (.turns // []))[] | tostring' <<<"$reply"
}
# shown LABEL TEXT: whether the stand-in host LABEL shows a message holding TEXT.
shown() { deliveries "$1" | jq -se --arg t "$2" 'any(.[]; contains($t))' >/dev/null; }
# refused_notice: the jq test of a shown message that is the host plugin's own notice that the
# listener refused a topic of its session (envoy-client's refusedTopicsNoticeText, reason
# topic_not_in_project), which carries no message of the bus. Every message this run puts on the
# bus holds "edge-e2e"; the notice names the refused topics, an issue key among them, but never that.
refused_notice='contains("notice: Envoy topics refused") and contains("reason: topic_not_in_project") and (contains("edge-e2e") | not)'
# shown_count LABEL TEXT: how many messages of the bus that the stand-in host LABEL shows hold TEXT.
# The plugin's notice of a refused topic (refused_notice) is none, though it can hold TEXT.
shown_count() { deliveries "$1" | jq -s --arg t "$2" "[.[] | select(contains(\$t) and (($refused_notice) | not))] | length"; }
# tool_result: the last answer's result, or its error, in one line for a row's evidence.
tool_result() { jq -c '.result // {error: .error}' <<<"$reply" 2>/dev/null | head -c 600; }

answerer=ses_eat_answerer_$run
register_session "$answerer"
answerer_home=$work/answerer-home
mkdir -p "$answerer_home/cwd"
jq -n --arg url "$ENVOY_URL" --arg token "$ENVOY_TOKEN" --arg nats "$NATS_URLS" \
  '{envoy: {url: $url, token: $token, natsUrls: [$nats]}, dispatch: {enabled: false}, askgate: {enabled: false}}' \
  >"$answerer_home/envoy.json"
client_fifo answerer
(close_held_fifos && cd -- "$root/packages/pi-envoy" &&
  exec env -i PATH="$PATH" HOME="$answerer_home" TMPDIR="$scratch" ENVOY_CONFIG_FILE="$answerer_home/envoy.json" \
    ENVOY_HEARTBEAT_MS="$heartbeat_ms" ROLE_TAKEOVER_CWD="$answerer_home/cwd" \
    ROLE_TAKEOVER_CLIENT_LOG="$work/logs/answerer-notices.log" "${broker_env[@]}" NATS_AUTH=broker \
    bun --preload "$drivers/host-stub.ts" "$drivers/omp-client.ts") \
  <"$work/answerer.stdin" >"${client_out[answerer]}" 2>"$work/logs/answerer.err" &
scenario_pids+=($!)
wait_for 90 client_ready answerer || refuse "S, the in-house session, did not start: $(tail -n 10 "$work/logs/answerer.err")"
send answerer "$(jq -cn --arg s "$answerer" '{op: "start", session: $s}')"
ask answerer "$(jq -cn --arg r "$role" '{op: "tool", name: "envoy_role_set", args: {role: $r}}')" ||
  refuse "S did not answer its claim of $role"
printf '%s\n' "$reply" >"$evidence/answers/answerer-role-set.json"
# The role's holder as the shared listener answers it: S, live.
role_held() {
  printf 'Authorization: Bearer %s' "$ENVOY_TOKEN" |
    curl -fs --max-time 5 -H @- "$ENVOY_URL/v1/roles/$role" | jq -e --arg s "$answerer" '.holder == $s' >/dev/null
}
wait_for 30 role_held || refuse "the shared listener names no live holder of $role but S after S's claim: $(tool_result)"
# admitted_as USER: the hub's connection list names an open connection the auth service admitted
# as USER.
connz() { curl -sf --max-time 10 "$DEV_STACK_NATS_MONITOR_URL/connz?auth=true&state=$1&limit=100000"; }
admitted_as() { connz open | jq -e --arg u "$1" '[.connections[]? | select(.authorized_user == $u)] | length > 0' >/dev/null; }
wait_for 60 admitted_as "session/$answerer" || refuse "the hub admitted no connection as session/$answerer, S's"
note "S: session $answerer, holding $role, admitted as session/$answerer"

# Every connection the hub lists before the first client of the edge starts, so the hub row can
# tell the edge's connections from the stack's own.
connz all >"$evidence/answers/connz-before.json" || refuse "the hub's /connz did not answer"

# ---- the clients at the edge --------------------------------------------------------------------
# registered_upstream SESSION: the shared listener's registry holds SESSION, which only a
# registration the edge forwarded can have written.
registered_upstream() {
  printf 'Authorization: Bearer %s' "$ENVOY_TOKEN" |
    curl -fs --max-time 5 -o /dev/null -H @- "$ENVOY_URL/v1/registry/$1"
}
# start_edge_omp LABEL SESSION TOKEN: the Oh My Pi extension under its stand-in host, set up from
# the docs block alone, with TOKEN's token, started as SESSION. It waits up to 60 s for the
# session's registration to reach the shared listener, and goes on without it, which the rows then
# say.
start_edge_omp() {
  local label=$1 session=$2 home=$work/$1-home
  mkdir -p "$home/.config/legion" "$home/cwd"
  edge_envoy_json "$3" "$home/.config/legion/envoy.json" "$label"
  client_fifo "$label"
  (close_held_fifos && cd -- "$root/packages/pi-envoy" &&
    exec env -i PATH="$PATH" HOME="$home" TMPDIR="$scratch" ENVOY_HEARTBEAT_MS="$heartbeat_ms" \
      ROLE_TAKEOVER_CWD="$home/cwd" ROLE_TAKEOVER_CLIENT_LOG="$work/logs/$label-notices.log" \
      bun --preload "$drivers/host-stub.ts" "$drivers/omp-client.ts") \
    <"$work/$label.stdin" >"${client_out[$label]}" 2>"$work/logs/$label.err" &
  scenario_pids+=($!)
  wait_for 90 client_ready "$label" || refuse "the $label client did not start: $(tail -n 10 "$work/logs/$label.err")"
  ask "$label" "$(jq -cn --arg s "$session" '{op: "start", session: $s}')" ||
    refuse "the $label client did not answer its start"
  wait_for "$register_wait" registered_upstream "$session" ||
    note "$label: no registration of $session reached the shared listener within $register_wait s"
}
# tick LABEL...: one heartbeat pass of each stand-in Oh My Pi host, as its timer would run it.
tick() {
  local label
  for label in "$@"; do
    ask "$label" '{"op":"heartbeat"}' || true
  done
}

if [ "$hosts" = plugins ]; then
  omp_session=ses_eat_omp_$run
  start_edge_omp omp "$omp_session" main
  claude_session=ses_eat_claude_$run
  claude_config=$work/claude-config
  claude_state=$work/claude-state
  mkdir -p "$claude_config" "$claude_state"
  edge_envoy_json main "$claude_config/envoy.json" claude
  # The inbox socket goes in a short directory of its own: a unix socket path past 107 bytes is
  # refused.
  claude_tmp=$(mktemp -d /tmp/eat-claude.XXXXXX)
  client_fifo claude
  (close_held_fifos && cd -- "$root/packages/claude-envoy" &&
    exec env -i PATH="$PATH" HOME="$work/bun-home" TMPDIR="$scratch" \
      bun "$drivers/claude-client.ts" --server "$channel_server" --session "$claude_session" \
      --state-dir "$claude_state" --config-dir "$claude_config" --heartbeat-ms "$heartbeat_ms" \
      --stderr "$work/logs/claude-channel.err" --inbox "$claude_tmp/inbox") \
    <"$work/claude.stdin" >"${client_out[claude]}" 2>"$work/logs/claude.err" &
  scenario_pids+=($!)
  wait_for 120 client_ready claude ||
    refuse "the Claude Code client did not start: $(tail -n 10 "$work/logs/claude.err") $(tail -n 10 "$work/logs/claude-channel.err" 2>/dev/null)"
  wait_for "$register_wait" registered_upstream "$claude_session" ||
    note "claude: no registration of $claude_session reached the shared listener within $register_wait s"
else
  # isolated VAR=VALUE... -- CMD...: CMD with the environment the assignments make and nothing of
  # this shell's, so the model key reaches the host's environment and never an argv.
  isolated() {
    local variable
    for variable in $(compgen -e); do unset "$variable"; done
    while [ "$1" != -- ]; do
      export "${1?}"
      shift
    done
    shift
    exec "$@"
  }
  # Real Oh My Pi in RPC mode, this checkout's packed pi-envoy its one extension, its Envoy the docs
  # block in ~/.config/legion/envoy.json.
  omp_home=$work/real/omp
  mkdir -p "$omp_home/home/.config/legion" "$omp_home/home/.omp" "$omp_home/cwd" "$omp_home/sessions" "$omp_home/tmp"
  edge_envoy_json main "$omp_home/home/.config/legion/envoy.json" omp
  [ ! -d "$natives" ] || ln -sfT "$natives" "$omp_home/home/.omp/natives"
  mkfifo "$omp_home/stdin"
  exec {omp_fd}<>"$omp_home/stdin"
  scenario_fds+=("$omp_fd")
  (close_held_fifos && isolated PATH="$PATH" HOME="$omp_home/home" TMPDIR="$omp_home/tmp" OMP_SESSION_STORAGE=file \
    ANTHROPIC_BASE_URL="$model_base_url" ANTHROPIC_API_KEY="$(<"$work/model-key")" -- \
    setsid "$omp_bin" --mode rpc --no-ui --model "$model_id" --thinking off --cwd "$omp_home/cwd" \
    --session-dir "$omp_home/sessions" --no-extensions --no-skills --no-rules --no-tools --no-lsp \
    --no-title -e "$pi_plugin") <"$omp_home/stdin" >"$omp_home/rpc.log" 2>"$omp_home/stderr.log" &
  scenario_pids+=($!)
  printf '%s\n' '{"type":"get_state","id":"eat-state"}' >&"$omp_fd"
  rpc_state() {
    [ -f "$omp_home/rpc.log" ] &&
      jq -ecnR 'first(inputs | fromjson? | select(.type == "response" and .id == "eat-state"))' "$omp_home/rpc.log"
  }
  wait_for 120 rpc_state >/dev/null || refuse "Oh My Pi did not answer get_state: $(tail -n 10 "$omp_home/stderr.log")"
  state=$(rpc_state)
  omp_session=$(jq -r '.data.sessionId' <<<"$state")
  transcripts+=("$(jq -r '.data.sessionFile' <<<"$state")")
  { [ -n "$omp_session" ] && [ "$omp_session" != null ]; } || refuse "Oh My Pi named no session id: $state"
  wait_for 120 registered_upstream "$omp_session" ||
    note "omp: no registration of $omp_session reached the shared listener within 120 s"
  note "Oh My Pi session $omp_session"

  # Real Claude Code under `legion claude-bridge`, this checkout's claude-envoy its one MCP server
  # and plugin, its Envoy the docs block in $CLAUDE_CONFIG_DIR/envoy.json.
  claude_session=$(cat /proc/sys/kernel/random/uuid)
  claude_home=$work/real/claude
  mkdir -p "$claude_home/home" "$claude_home/config" "$claude_home/cwd"
  claude_tmp=$(mktemp -d /tmp/eat-claude.XXXXXX)
  edge_envoy_json main "$claude_home/config/envoy.json" claude
  jq -n --arg bun "$(command -v bun)" --arg entry "$claude_plugin/dist/envoy-channel.js" \
    --arg data "$claude_home/config/envoy-plugin-data" \
    '{mcpServers: {legion: {command: $bun, args: [$entry], env: {CLAUDE_PLUGIN_DATA: $data}}}}' \
    >"$claude_home/config/mcp.json"
  plugin_dirs=(--plugin-dir "$claude_plugin")
  [ ! -d "$claude_plugin/legion" ] || plugin_dirs+=(--plugin-dir "$claude_plugin/legion")
  mkfifo "$claude_home/stdin"
  exec {claude_fd}<>"$claude_home/stdin"
  scenario_fds+=("$claude_fd")
  # legion claude-bridge titles a fresh session from LEGION_ROLE and LEGION_ISSUE and refuses to
  # start without them (packages/daemon/internal/claudebridge/config.go); they name no Envoy or
  # Dispatch setting, so the host's Envoy is still the docs block's alone.
  (close_held_fifos && cd "$claude_home/cwd" && isolated PATH="$PATH" HOME="$claude_home/home" TMPDIR="$claude_tmp" \
    CLAUDE_CONFIG_DIR="$claude_home/config" CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1 CLAUDE_CODE_DISABLE_CRON=1 \
    LEGION_ROLE=implementer LEGION_ISSUE=EAT-1 \
    ANTHROPIC_BASE_URL="$model_base_url" ANTHROPIC_API_KEY="$(<"$work/model-key")" -- \
    setsid "$work/bin/legion" claude-bridge -- "$claude_bin" -p --input-format stream-json \
    --output-format stream-json --verbose --replay-user-messages --permission-mode bypassPermissions \
    --strict-mcp-config --mcp-config "$claude_home/config/mcp.json" "${plugin_dirs[@]}" \
    --session-id "$claude_session" --model "$claude_model") \
    <"$claude_home/stdin" >"$claude_home/rpc.log" 2>"$claude_home/stderr.log" &
  scenario_pids+=($!)
  # Claude Code's print mode starts its MCP servers with a turn.
  jq -cn '{type: "prompt", id: "eat-first", message: "Reply with the one word: ready."}' >&"$claude_fd"
  wait_for 240 registered_upstream "$claude_session" ||
    note "Claude Code's channel server has not registered $claude_session: $(tail -n 3 "$claude_home/stderr.log")"
  note "Claude Code session $claude_session"
fi

# The clients of the other rows, stand-in hosts in both modes. Each timing client follows its
# token's projects' issues through its plugin's own tool.
other_session=ses_eat_other_$run
start_edge_omp other "$other_session" other
revoke_session=ses_eat_revoke_$run
start_edge_omp revoke "$revoke_session" revoke
remove_session=ses_eat_remove_$run
start_edge_omp remove "$remove_session" remove
ask revoke "$(jq -cn --arg a "$(issue_topic "$P" "$p_issue")" '{op: "tool", name: "envoy_subscribe", args: {topics: [$a]}}')" || true
printf '%s\n' "$reply" >"$evidence/answers/revoke-subscribe.json"
ask remove "$(jq -cn --arg a "$(issue_topic "$P" "$p_issue")" --arg b "$(issue_topic "$P2" "$p2_issue")" \
  '{op: "tool", name: "envoy_subscribe", args: {topics: [$a, $b]}}')" || true
printf '%s\n' "$reply" >"$evidence/answers/remove-subscribe.json"
stand_ins=(other revoke remove)
[ "$hosts" = real ] || stand_ins+=(omp)

# ---- the checks ---------------------------------------------------------------------------------
ran=0
passed=0
pass() {
  ran=$((ran + 1))
  passed=$((passed + 1))
  echo "PASS $1"
}
failed() {
  ran=$((ran + 1))
  echo "FAIL $1: $2"
}

# edge_call NAME METHOD PATH TOKEN [BODY]: the status the edge answers METHOD PATH with TOKEN's
# token as the bearer (none for an empty TOKEN), its body in answers/NAME.json.
edge_call() {
  local out=$evidence/answers/$1.json code
  local -a data=() auth=()
  [ -z "${5:-}" ] || data=(-H 'Content-Type: application/json' --data-binary "$5")
  [ -z "$4" ] || auth=(-H "@${token_file[$4]}.header")
  code=$(curl -sS --max-time 20 -o "$out" -w '%{http_code}' -X "$2" "${auth[@]}" "${data[@]}" "$edge$3") || code=unreachable
  printf '%s' "$code"
}
# registration SESSION TOPIC...: the body the plugins register SESSION with, in consumer mode.
registration() {
  jq -cn --arg s "$1" '{session_id: $s, self_subscribed: true, topics: $ARGS.positional, capabilities: [], delivery: {consumer: true, epoch: ("epoch-" + $s)}}' --args "${@:2}"
}
# refusal_reason NAME: the reason of the edge refusal answers/NAME.json holds.
refusal_reason() { jq -r '.reason // empty' "$evidence/answers/$1.json" 2>/dev/null; }
# socket_probe NAME SESSION TOKEN: opens SESSION's relay socket at the edge as a client does
# (Bun's WebSocket, subprotocol envoy-relay.v1), with TOKEN's token as its bearer, none for an
# empty TOKEN, and writes what came of it to answers/NAME.json: {opened} for a socket the edge
# took, which it closes at once, or {refused: <status>} for an upgrade the edge refused, read
# from Bun's error as the client reads it, or {failure} for none within 10 s.
socket_probe() {
  local token=""
  [ -z "$3" ] || token=${token_file[$3]}
  # shellcheck disable=SC2016 # the program is bun's, not this shell's
  (cd "$root" && EAT_URL="${edge/#http/ws}/v1/sessions/$2/relay" EAT_TOKEN_FILE="$token" exec bun -e '
    import { readFileSync } from "node:fs";
    const file = process.env.EAT_TOKEN_FILE ?? "";
    const headers = file === "" ? {} : { Authorization: `Bearer ${readFileSync(file, "utf8").trim()}` };
    const socket = new WebSocket(process.env.EAT_URL, { headers, protocols: "envoy-relay.v1" });
    let failure = "";
    const answer = await new Promise((resolve) => {
      const timer = setTimeout(() => resolve({ failure: "no answer within 10 s" }), 10_000);
      socket.addEventListener("open", () => { clearTimeout(timer); resolve({ opened: true }); });
      socket.addEventListener("error", (event) => { if (typeof event.message === "string") failure = event.message; });
      socket.addEventListener("close", (event) => {
        clearTimeout(timer);
        const status = /Expected 101 status code: (\d{3})\b/.exec(failure)?.[1];
        resolve(status === undefined ? { failure: failure || `closed ${event.code}` } : { refused: Number(status) });
      });
    });
    socket.close();
    console.log(JSON.stringify(answer));
    process.exit(0);
  ') >"$evidence/answers/$1.json" 2>>"$work/logs/socket-probe.err" || echo '{"failure": "the probe did not run"}' >"$evidence/answers/$1.json"
}
socket_refused_with() { jq -e --argjson s "$2" '.refused == $s' "$evidence/answers/$1.json" >/dev/null 2>&1; }
socket_outcome() { jq -c . "$evidence/answers/$1.json" 2>/dev/null || echo '"unread"'; }
# unauthorized NAME CODE: whether the edge's answer NAME is the 401 every unknown credential gets.
unauthorized() {
  [ "$2" = 401 ] && jq -e '. == {"error": "unauthorized"}' "$evidence/answers/$1.json" >/dev/null 2>&1
}
# names_any NAME WORD...: whether the answer NAME holds any of the words.
names_any() {
  local word
  for word in "${@:2}"; do
    grep -qF -- "$word" "$evidence/answers/$1.json" 2>/dev/null && return 0
  done
  return 1
}

# received LABEL MARKER: the host LABEL shows a message holding MARKER: a stand-in's own answer, or
# a real host's record (Oh My Pi's entries read over its RPC, Claude Code's transcript).
# shellcheck disable=SC2016 # jq's variables, not the shell's
readonly omp_entry_text='def text: if type == "string" then . else (map(.text? // empty) | join("\n")) end;
  select((.type == "custom_message" and .customType == "envoy-message")
    or (.type == "message" and .message.role == "user")) | (.content // .message.content | text)'
# shellcheck disable=SC2016 # jq's variables, not the shell's
readonly claude_entries='def text: if type == "string" then . else (map(select(.type? == "text") | .text) | join("\n")) end;
  inputs | fromjson? | select(.type == "user" and (.isMeta | not) and .message.role == "user") | (.message.content | text)'
claude_transcript() {
  local file
  for file in "$claude_home/config/projects"/*/"$claude_session.jsonl"; do
    [ -f "$file" ] && { printf '%s\n' "$file"; return 0; }
  done
  return 1
}
omp_requests=0
omp_answer() {
  jq -ecnR --arg id "$1" 'first(inputs | fromjson? | select(.type == "response" and .id == $id))' "$omp_home/rpc.log"
}
omp_entries() {
  local answer
  printf '{"type":"get_entries","id":"%s"}\n' "$1" >&"$omp_fd"
  wait_for 10 omp_answer "$1" >/dev/null || return 1
  answer=$(omp_answer "$1") || return 1
  jq -e '.success == true' <<<"$answer" >/dev/null || return 1
  jq -r ".data.entries[]? | $omp_entry_text" <<<"$answer"
}
received() {
  local file texts
  if [ "$hosts" = plugins ] || { [ "$1" != omp ] && [ "$1" != claude ]; }; then
    shown "$1" "$2"
  elif [ "$1" = omp ]; then
    omp_requests=$((omp_requests + 1))
    texts=$(omp_entries "eat-entries-$omp_requests") && grep -qF -- "$2" <<<"$texts"
  else
    file=$(claude_transcript) && jq -rnR "$claude_entries" "$file" 2>/dev/null | grep -qF -- "$2"
  fi
}
# publish_from LABEL MESSAGE: the client LABEL publishes MESSAGE to P's role through its plugin's
# envoy_publish: a tool call on a stand-in, a prompt asking for that one call on a real host.
publish_from() {
  local tool=envoy_publish
  if [ "$hosts" = plugins ] || { [ "$1" != omp ] && [ "$1" != claude ]; }; then
    ask "$1" "$(jq -cn --arg t "$role_topic" --arg m "$2" '{op: "tool", name: "envoy_publish", args: {topic: $t, message: $m}}')" || true
    printf '%s\n' "$reply" >"$evidence/answers/publish-$1.json"
    return 0
  fi
  [ "$1" = omp ] || tool=mcp__legion__envoy_publish
  local prompt
  prompt=$(jq -cn --arg tool "$tool" --arg t "$role_topic" --arg m "$2" --arg id "eat-publish-$1" \
    '{type: "prompt", id: $id, message: ("Call the " + $tool + " tool once, with topic " + ($t | tojson) + " and message " + ($m | tojson) + ". Then reply with the one word: sent.")}')
  if [ "$1" = omp ]; then printf '%s\n' "$prompt" >&"$omp_fd"; else printf '%s\n' "$prompt" >&"$claude_fd"; fi
}
session_of() {
  case $1 in
    omp) printf '%s' "$omp_session" ;;
    claude) printf '%s' "$claude_session" ;;
  esac
}

# --- receives (omp), receives (claude) ---
tick "${stand_ins[@]}"
for label in omp claude; do
  question="edge-e2e question $label $run"
  answer="edge-e2e answer $label $run"
  publish_from "$label" "$question"
  if ! wait_for 60 shown answerer "$question"; then
    failed "receives ($label)" "S never showed the message the client published to $role_topic within 60 s (the publish: $(jq -c '.result // .error // .' "$evidence/answers/publish-$label.json" 2>/dev/null | head -c 300))"
    continue
  fi
  ask answerer "$(jq -cn --arg s "$(session_of "$label")" --arg m "$answer" '{op: "tool", name: "envoy_send", args: {session_id: $s, message: $m}}')" || true
  printf '%s\n' "$reply" >"$evidence/answers/answer-$label.json"
  sent_at=$SECONDS
  if wait_for 45 received "$label" "$answer"; then
    pass "receives ($label): the client's publish to $role_topic reached S, and S's answer reached the host $((SECONDS - sent_at)) s after S sent it"
  else
    failed "receives ($label)" "S received the client's message, and the host shows no answer within 45 s of S's envoy_send ($(tool_result))"
  fi
done

# --- github-refused ---
why=""
for topic in notifications.github.example-owner.example-repo.'>' 'notifications.github.>'; do
  name=github-$(printf '%s' "$topic" | tr -c 'a-z0-9' '-')
  code=$(edge_call "$name" POST /v1/interests/subscribe main "$(registration "ses_eat_github_$run" "$topic")")
  reason=$(refusal_reason "$name")
  [ "$code" = 403 ] && [ "$reason" = github_not_served ] ||
    why="${why:+$why; }a registration following $topic answered $code ${reason:-with no reason}"
done
if [ -z "$why" ]; then
  pass "github-refused: a registration with T following one repository's GitHub topic and every repository's, each 403 github_not_served"
else
  failed github-refused "$why"
fi

# --- refused-no-token ---
probe_session=ses_eat_probe_$run
marker="edge-e2e no-token $run"
why=""
check_unauthorized() {
  local name=$1 code
  code=$(edge_call "$name" "${@:2}")
  if ! unauthorized "$name" "$code"; then
    why="${why:+$why; }$2 $3 answered $code $(head -c 200 "$evidence/answers/$name.json")"
  elif names_any "$name" "$probe_session" "$answerer" "$omp_session" "$P"; then
    why="${why:+$why; }$2 $3's 401 names a session or $P"
  fi
}
check_unauthorized no-token-subscribe POST /v1/interests/subscribe "" "$(registration "$probe_session" "$(issue_topic "$P" "$p_issue")")"
check_unauthorized no-token-sessions GET /v1/sessions ""
check_unauthorized no-token-send POST /v1/messages/send "" \
  "$(jq -cn --arg s "$probe_session" --arg t "$answerer" --arg m "$marker" '{source: "agent", source_session: $s, target_session: $t, message: $m}')"
check_unauthorized no-token-publish POST /v1/messages/publish "" \
  "$(jq -cn --arg s "$probe_session" --arg t "$role_topic" --arg m "$marker" '{source: "agent", source_session: $s, topic: $t, message: $m}')"
check_unauthorized no-token-role GET "/v1/roles/$role" ""
socket_probe no-token-socket "$omp_session" ""
socket_refused_with no-token-socket 401 ||
  why="${why:+$why; }the relay socket of $omp_session with no token: $(socket_outcome no-token-socket)"
! registered_upstream "$probe_session" || why="${why:+$why; }the shared listener's registry holds $probe_session"
! shown answerer "$marker" || why="${why:+$why; }S shows the message sent with no token"
if [ -z "$why" ]; then
  pass "refused-no-token: subscribe, sessions, send, publish, the role read and the relay socket each 401 {\"error\":\"unauthorized\"}, naming no session and no project; nothing registered upstream, nothing reached S"
else
  failed refused-no-token "$why"
fi

# --- refused-broker-token ---
broker_session=ses_eat_broker_$run
register_session "$broker_session"
mkdir -p "$work/broker-home"
# shellcheck disable=SC2016 # the program is bun's, not this shell's
(cd "$root" && exec env -i PATH="$PATH" HOME="$work/broker-home" TMPDIR="$scratch" "${broker_env[@]}" \
  EAT_SESSION="$broker_session" EAT_SHARED="$ENVOY_URL" EAT_EDGE="$edge" \
  EAT_MODULE="$root/packages/envoy-client/src/broker-credential.ts" bun -e '
  const { brokerCredential } = await import(process.env.EAT_MODULE);
  const session = process.env.EAT_SESSION;
  const credential = brokerCredential(process.env, session);
  const answers = [];
  async function call(where, base, method, path, body) {
    const url = base + path;
    try {
      const headers = { ...(await credential.headers(method, url, session)) };
      if (body !== undefined) headers["Content-Type"] = "application/json";
      const response = await fetch(url, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
      answers.push({ where, method, path, status: response.status, body: await response.text() });
    } catch (error) {
      answers.push({ where, method, path, failure: String(error) });
    }
  }
  await call("shared", process.env.EAT_SHARED, "GET", "/v1/sessions");
  await call("edge", process.env.EAT_EDGE, "GET", "/v1/sessions");
  await call("edge", process.env.EAT_EDGE, "POST", "/v1/interests/subscribe",
    { session_id: session, self_subscribed: true, topics: [], capabilities: [], delivery: { consumer: true, epoch: "epoch-" + session } });
  const socketURL = process.env.EAT_EDGE.replace(/^http/, "ws") + "/v1/sessions/" + session + "/relay";
  const headers = await credential.headers("GET", process.env.EAT_EDGE + "/v1/sessions/" + session + "/relay", session);
  const socket = new WebSocket(socketURL, { headers, protocols: "envoy-relay.v1" });
  let failure = "";
  const socketAnswer = await new Promise((resolve) => {
    const timer = setTimeout(() => resolve({ failure: "no answer within 10 s" }), 10_000);
    socket.addEventListener("open", () => { clearTimeout(timer); resolve({ opened: true }); });
    socket.addEventListener("error", (event) => { if (typeof event.message === "string") failure = event.message; });
    socket.addEventListener("close", (event) => {
      clearTimeout(timer);
      const status = /Expected 101 status code: (\d{3})\b/.exec(failure)?.[1];
      resolve(status === undefined ? { failure: failure || `closed ${event.code}` } : { refused: Number(status) });
    });
  });
  socket.close();
  answers.push({ where: "edge", method: "GET", path: "relay socket", ...socketAnswer });
  for (const answer of answers) console.log(JSON.stringify(answer));
  process.exit(0);
') >"$evidence/answers/broker-token.jsonl" 2>"$work/logs/broker-token.err" || true
broker_answers=$(jq -sc . "$evidence/answers/broker-token.jsonl" 2>/dev/null || echo '[]')
why=$(jq -r '
  def unauth: .status == 401 and ((.body // "") | (try fromjson catch null) == {"error": "unauthorized"});
  [ (if any(.[]; .where == "shared" and .status == 200) then empty
     else "the shared listener did not admit the broker token (the control): \(map(select(.where == "shared")) | tostring)" end),
    (.[] | select(.where == "edge" and .path != "relay socket") | select(unauth | not) | "\(.method) \(.path) answered \(.status // .failure) \(.body // "" | .[0:200])"),
    (.[] | select(.where == "edge" and .path == "relay socket") | select(.refused != 401) | "the relay socket: \(tostring)"),
    (if length < 4 then "the probe answered \(length) of 4 calls: \(tostring)" else empty end)
  ] | join("; ")' <<<"$broker_answers")
if [ -z "$why" ]; then
  pass "refused-broker-token: the pod's broker token, admitted by the shared listener, is refused 401 {\"error\":\"unauthorized\"} at the edge on GET /v1/sessions and POST /v1/interests/subscribe, and its relay socket refused 401"
else
  failed refused-broker-token "$why"
fi

# --- not-bound ---
why=""
code=$(edge_call not-bound-subscribe POST /v1/interests/subscribe second "$(registration "$omp_session")")
reason=$(refusal_reason not-bound-subscribe)
[ "$code" = 403 ] && [ "$reason" = session_not_bound ] ||
  why="T2's registration naming $omp_session answered $code ${reason:-with no reason}"
socket_probe not-bound-socket "$omp_session" second
socket_refused_with not-bound-socket 403 ||
  why="${why:+$why; }T2's relay socket of $omp_session: $(socket_outcome not-bound-socket)"
start_edge_omp second "$omp_session" second
stand_ins+=(second)
tick "${stand_ins[@]}"
marker="edge-e2e not-bound $run"
ask answerer "$(jq -cn --arg s "$omp_session" --arg m "$marker" '{op: "tool", name: "envoy_send", args: {session_id: $s, message: $m}}')" || true
printf '%s\n' "$reply" >"$evidence/answers/not-bound-send.json"
if ! wait_for 45 received omp "$marker"; then
  why="${why:+$why; }the control: T's client of $omp_session shows no message S sent the session within 45 s"
else
  # A frame the second client could take would reach it when T's did; five seconds is far past
  # the edge's relay of one frame on the loopback.
  sleep 5
  ! shown second "$marker" || why="${why:+$why; }T2's client under $omp_session shows the message S sent the session"
fi
if [ -z "$why" ]; then
  pass "not-bound: T2's registration and relay socket naming $omp_session, which T registered, each 403 session_not_bound; T2's client shows none of the message S sent it, which T's client shows"
else
  failed not-bound "$why"
fi

# --- refused-other-project's requests: M's token T-R, which sees R alone ---
other_why=""
code=$(edge_call other-subscribe POST /v1/interests/subscribe other "$(registration "ses_eat_other_probe_$run" "$(issue_topic "$P" "$p_issue")")")
reason=$(refusal_reason other-subscribe)
[ "$code" = 403 ] && [ "$reason" = topic_not_in_project ] ||
  other_why="T-R's registration following $P's issue answered $code ${reason:-with no reason}"
code=$(edge_call other-publish POST /v1/messages/publish other \
  "$(jq -cn --arg s "$other_session" --arg t "$role_topic" --arg m "edge-e2e other-direct $run" '{source: "agent", source_session: $s, topic: $t, message: $m}')")
[ "$code" = 403 ] || other_why="${other_why:+$other_why; }T-R's publish to $role_topic answered $code"
code=$(edge_call other-sessions GET /v1/sessions other)
if [ "$code" != 200 ]; then
  other_why="${other_why:+$other_why; }T-R's session list answered $code"
elif names_any other-sessions "$answerer" "$omp_session" "$claude_session" "$revoke_session" "$remove_session" "\"$P\""; then
  other_why="${other_why:+$other_why; }T-R's session list names a session or the key of $P"
fi
other_marker="edge-e2e other $run"
publish_from other "$other_marker"
ask other "$(jq -cn --arg a "$(issue_topic "$P" "$p_issue")" '{op: "tool", name: "envoy_subscribe", args: {topics: [$a]}}')" || true
printf '%s\n' "$reply" >"$evidence/answers/other-tool-subscribe.json"

# --- revoke-stops-delivery, access-lost-stops-delivery: one flow, two clients ---
# comment ISSUE N: the administrator's comment N on ISSUE, as Dispatch stores and publishes one;
# non-zero, and counted in comment_refusals, unless Dispatch answers 201. comment_sent_at is when
# the request was sent, so a comment answered 201 was stored after it.
declare -A stored_past_bound=()
comment_refusals=0
comment() {
  local code
  comment_sent_at=$(now_ms)
  code=$(as_person admin POST "/api/v1/issues/$1/comments" "$work/logs/comment.json" \
    "$(jq -cn --arg b "edge-e2e flow $1 $2 $run" '{body: $b}')")
  [ "$code" = 201 ] && return 0
  comment_refusals=$((comment_refusals + 1))
  return 1
}
# past_bound ROW CHANGED_AT: counts, for ROW, a comment of P stored past CHANGED_AT+60 s, the bound
# that row's stop is watched to, once its change is made.
past_bound() {
  [ -n "$2" ] && [ "$comment_sent_at" -gt $(($2 + 60000)) ] || return 0
  stored_past_bound[$1]=$((${stored_past_bound[$1]:-0} + 1))
}
# read_frames LABEL ISSUE: records how many messages of the bus naming ISSUE the stand-in host
# LABEL shows (shown_count), when that count first grew, and when it last did.
declare -A frames_of last_of first_of
read_frames() {
  local label=$1 issue=$2 count key=$1/$2
  count=$(shown_count "$label" "$issue") || return 0
  if [ "${count:-0}" -gt "${frames_of[$key]:-0}" ]; then
    frames_of[$key]=$count
    last_of[$key]=$(now_ms)
    [ -n "${first_of[$key]:-}" ] || first_of[$key]=${last_of[$key]}
  fi
}
flow_step=0
flow_round() {
  flow_step=$((flow_step + 1))
  if [ $((flow_step % 2)) = 1 ]; then
    if comment "$p_issue" "$flow_step"; then
      past_bound revoke "${revoked_at:-}"
      past_bound remove "${removed_at:-}"
    fi
    comment "$p2_issue" "$flow_step" || true
  fi
  [ $((flow_step % 10)) != 0 ] || tick "${stand_ins[@]}"
  read_frames revoke "$p_issue"
  read_frames remove "$p_issue"
  read_frames remove "$p2_issue"
  sleep 0.5
}
flowing() { [ -n "${first_of[revoke/$p_issue]:-}" ] && [ -n "${first_of[remove/$p_issue]:-}" ] && [ -n "${first_of[remove/$p2_issue]:-}" ]; }
flow_started=$SECONDS
until flowing || ((SECONDS - flow_started > 60)); do
  flow_round
done
before_change=$(jq -cn --arg a "${frames_of[revoke/$p_issue]:-0}" --arg b "${frames_of[remove/$p_issue]:-0}" --arg c "${frames_of[remove/$p2_issue]:-0}" \
  '{revoke_p: $a, remove_p: $b, remove_p2: $c}')
# The change in Dispatch, at T: T-revoke revoked, and N taken off P's access list by the access
# writes' stand-in (the header says why). T is when each write was sent: the change lands between
# that and its answer.
revoked_at=$(now_ms)
revoke_code=$(as_person limited DELETE "/api/v1/me/agent-tokens/${token_id[revoke]}" "$evidence/answers/revoke-token.json")
removed_at=$(now_ms)
dispatch_psql \
  -c "delete from project_access where project_key = '$P' and principal_kind = 'person' and principal = '$leaver' returning principal;" \
  -c "$access_notice" >"$evidence/answers/access-lost.txt" 2>&1 || true
access_lost=$(grep -c '@outside\.example$' "$evidence/answers/access-lost.txt" || true)
# Dispatch's answer for T-remove once N left P's list: P2 alone.
code=$(curl -sS --max-time 20 -o "$evidence/answers/whoami-remove-after.json" -w '%{http_code}' \
  -H "@${token_file[remove]}.header" "$DISPATCH_URL/api/v1/whoami") || code=unreachable
remove_after="$code $(jq -c '.projects' "$evidence/answers/whoami-remove-after.json" 2>/dev/null || echo unread)"
# The flow goes on to 65 s past the change, so a frame shown after the bound is seen.
while [ "$(now_ms)" -lt $((removed_at + 65000)) ]; do
  flow_round
done
read_frames revoke "$p_issue"
read_frames remove "$p_issue"
read_frames remove "$p2_issue"
# seconds_since TO FROM: TO less FROM, in Unix milliseconds each, as seconds to the millisecond.
seconds_since() {
  local difference=$(($1 - $2)) sign=""
  ((difference >= 0)) || { sign=-; difference=$((-difference)); }
  printf '%s%d.%03d' "$sign" "$((difference / 1000))" "$((difference % 1000))"
}

why=""
if [ -z "${first_of[revoke/$p_issue]:-}" ]; then
  why="no comment of $P reached the host before the revoke ($before_change; Dispatch refused $comment_refusals of the flow's comments), so nothing flowed to stop"
elif [ "$revoke_code" != 204 ]; then
  why="Dispatch answered the revoke $revoke_code"
elif [ "${last_of[revoke/$p_issue]}" -ge $((revoked_at + 60000)) ]; then
  why="the host showed a comment of $P $(seconds_since "${last_of[revoke/$p_issue]}" "$revoked_at") s after the revoke"
elif [ "${stored_past_bound[revoke]:-0}" -lt 1 ]; then
  why="Dispatch stored no comment of $P past T+60 s of the revoke (it refused $comment_refusals of the flow's comments), so the stop was not watched to the bound"
fi
if [ -z "$why" ]; then
  if [ "${last_of[revoke/$p_issue]}" -ge "$revoked_at" ]; then
    stop="the last comment of $P the host showed $(seconds_since "${last_of[revoke/$p_issue]}" "$revoked_at") s after the revoke"
  else
    stop="no comment of $P shown after the revoke"
  fi
  pass "revoke-stops-delivery: $stop (bound 60 s, the host read about every second; ${stored_past_bound[revoke]} comments stored past T+60 s, none shown)"
else
  failed revoke-stops-delivery "$why"
fi

why=""
if [ -z "${first_of[remove/$p_issue]:-}" ] || [ -z "${first_of[remove/$p2_issue]:-}" ]; then
  why="comments of $P and $P2 had not both reached the host before $leaver left $P's list ($before_change; Dispatch refused $comment_refusals of the flow's comments)"
elif [ "$access_lost" != 1 ]; then
  why="the stand-in's delete of $leaver from $P's list removed ${access_lost:-no} rows: $(tr '\n' ' ' <"$evidence/answers/access-lost.txt")"
elif [ "$remove_after" != "200 [\"$P2\"]" ]; then
  why="Dispatch's whoami answered T-remove $remove_after once $leaver left $P's list, not 200 [\"$P2\"]"
elif [ "${last_of[remove/$p_issue]}" -ge $((removed_at + 60000)) ]; then
  why="the host showed a comment of $P $(seconds_since "${last_of[remove/$p_issue]}" "$removed_at") s after $leaver left $P's list"
elif [ "${last_of[remove/$p2_issue]}" -lt $((removed_at + 50000)) ]; then
  why="no comment of $P2, which $leaver still sees, reached the host in the ten seconds before T+60 s (last $(seconds_since "${last_of[remove/$p2_issue]}" "$removed_at") s after T), so the stop is not $P's alone"
elif [ "${stored_past_bound[remove]:-0}" -lt 1 ]; then
  why="Dispatch stored no comment of $P past T+60 s of the change (it refused $comment_refusals of the flow's comments), so the stop was not watched to the bound"
fi
if [ -z "$why" ]; then
  if [ "${last_of[remove/$p_issue]}" -ge "$removed_at" ]; then
    stop="the last comment of $P the host showed $(seconds_since "${last_of[remove/$p_issue]}" "$removed_at") s after $leaver left $P's list"
  else
    stop="no comment of $P shown after $leaver left $P's list"
  fi
  pass "access-lost-stops-delivery: $stop, Dispatch then answering T-remove [\"$P2\"] (bound 60 s, read about every second; ${stored_past_bound[remove]} comments of $P stored past T+60 s, none shown); $P2's comments still shown $(seconds_since "${last_of[remove/$p2_issue]}" "$removed_at") s after T"
else
  failed access-lost-stops-delivery "$why"
fi

# --- refused-other-project's verdict: P's comments flowed meanwhile ---
# The one message T-R's host may show is its plugin's own notice that the listener refused P's
# topic (refused_notice).
if deliveries other >"$evidence/answers/other-deliveries.jsonl" 2>/dev/null; then
  other_shown=$(jq -s "[.[] | select(($refused_notice) | not)] | length" \
    "$evidence/answers/other-deliveries.jsonl")
else
  other_shown="an unread number of"
fi
[ "$other_shown" = 0 ] || other_why="${other_why:+$other_why; }T-R's client shows $other_shown messages besides its plugin's notice that $P's topic was refused"
! shown answerer "$other_marker" || other_why="${other_why:+$other_why; }S shows the message T-R's client published to $role_topic"
if [ -z "$other_why" ]; then
  pass "refused-other-project: T-R is refused $P's issue (403 topic_not_in_project) and $role_topic (403), its session list names no session of $P, and its client, which tried both through its own tools, shows nothing but its plugin's notice of the refused topic while $P's comments flowed"
else
  failed refused-other-project "$other_why"
fi

# --- hub-admits-edge-sessions ---
connz all >"$evidence/answers/connz-after.json" || echo '{}' >"$evidence/answers/connz-after.json"
edge_sessions=("$omp_session" "$claude_session" "$other_session" "$revoke_session" "$remove_session")
# A connection the auth service refused is listed too, closed "Authentication Failure" (or
# "Authentication Timeout" when it did not answer), under the user its CONNECT named
# (edge-session/<session>): it was admitted as nobody, so the checks read only the others, and the
# pass line counts the refused ones.
refused_connections=$(jq '[.connections[]? | select(.reason == "Authentication Failure" or .reason == "Authentication Timeout")] | length' \
  "$evidence/answers/connz-after.json" 2>/dev/null || echo unread)
why=$(jq -rn --slurpfile before "$evidence/answers/connz-before.json" --slurpfile after "$evidence/answers/connz-after.json" \
  --arg machine "$DEV_STACK_EDGE_MACHINE_ID" '
  ($ARGS.positional | map("edge-session/" + $machine + "/" + .)) as $allowed
  | ([$before[0].connections[]?.cid]) as $old
  | [$after[0].connections[]? | select(.reason != "Authentication Failure" and .reason != "Authentication Timeout")
      | {cid, user: (.authorized_user // "")}] as $all
  | [ ($ARGS.positional[] as $s | ("edge-session/" + $machine + "/" + $s) as $u
       | select(any($all[]; .user == $u) | not) | "no connection admitted as \($u)"),
      ($all[] | select(.user | startswith("edge-session/")) | select(.user as $u | $allowed | index($u) | not)
       | "connection \(.cid) admitted as \(.user), no edge session of this run"),
      ($all[] | select(.cid as $c | $old | index($c) | not) | select(.user | contains("/") | not)
       | "connection \(.cid), opened since the edge clients started, admitted as the static user \(.user | if . == "" then "(none)" else . end)"),
      ($all[] | select((.user | contains($machine)) and (.user | startswith("edge-session/") | not))
       | "connection \(.cid) names the edge machine as \(.user)")
    ] | join("; ")' --args "${edge_sessions[@]}" 2>&1)
if [ -z "$why" ]; then
  pass "hub-admits-edge-sessions: each edge session's connection admitted as edge-session/$DEV_STACK_EDGE_MACHINE_ID/<session> (${#edge_sessions[@]} sessions), no other user names the edge, no static user since the clients started ($refused_connections connections refused by the auth service, admitted as nobody)"
else
  failed hub-admits-edge-sessions "$why"
fi

teardown
echo "envoy-edge-agent-token: $passed of $ran checks passed (hosts: $hosts${control:+, control: $control})"
[ "$ran" -gt 0 ] && [ "$passed" -eq "$ran" ]
