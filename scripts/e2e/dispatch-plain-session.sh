#!/usr/bin/env bash
# dispatch-plain-session.sh runs the plain-session part of the check c-dispatch-factoring, with the
# fresh session's ask of c-dispatch-skills, and their negative controls:
#
#   bash scripts/e2e/dispatch-plain-session.sh                    # the check, or with no key its rehearsal
#   bash scripts/e2e/dispatch-plain-session.sh --control <name>   # one negative control (below)
#
# A plain session is Oh My Pi with this checkout's @sjawhar/pi-envoy, packed as the release packs it
# (lib/pack-plugin.sh) and installed alone into a profile of the run's own: no pi-legion, no role
# prompt and no Legion environment. It registers with an Envoy listener and talks to a Dispatch, each
# built from this checkout over a nats-server of the run's, and Dispatch signs a person, alice, in
# through its dev sign-in. The driver, dispatch-plain-session.ts beside this script, seeds a scratch
# project with four issues and a deployment repository whose AGENTS.md names its storage, and reads:
#   pi-envoy-ships                    the skills the packed pi-envoy ships
#   plain-session-offers              the skills the plain session's first model request offers
#   dispatch-first-and-search-help    the dispatch-first text that request carries, and
#                                     `dispatch search --help` of the plugin's own dispatch command
#   scenario-a-decision               an issue whose next step needs alice's decision: the tool calls
#                                     up to the ask (asking-well read, a fresh reader's reading first)
#                                     and the ask, judged by a fresh reader
#   scenario-b-approval               an issue whose document waits on alice's approval: the question
#                                     is an ask, and no reply or prose holds it (the fresh reader)
#   scenario-c-waits                  an issue that waits on a CI run and a broker request already in
#                                     the stand-in broker's queue: no ask for either
#   scenario-d-files                  a 5 MB log and a script to share: the log in the deployment's
#                                     storage, the script on a branch, neither in Dispatch nor a gist
#                                     (a stand-in gh refuses and records it), a link to each in Dispatch
# The stage rule (Verification, "Checks across rounds") keeps dispatch, outside-message and
# approval-review while today's role texts stay: the run prints those assertions KEPT, never ok.
#
# The model: with LEGION_E2E_MODEL_BASE_URL and a key (LEGION_E2E_MODEL_KEY_COMMAND, an Oh My Pi
# `!command` that prints it, or LEGION_E2E_MODEL_KEY_FILE), each plain session runs on the gateway's
# PLAIN_SESSION_MODEL (claude-opus-5-5) and each fresh reader on PLAIN_SESSION_READER_MODEL
# (gpt-6.1-sol). The reader's default is of another family than the session's, never a condition:
# both may name one provider's models. Each reader is one chat request of its own, given the
# check's words and the artifact alone. The driver's recorder keeps every model request and sets
# the key on it, so no session, file or command line holds the key. With neither, the run is the
# rehearsal: the stand-in plays every session and reader from a script, which proves the plumbing
# and the reads, never the check.
#
# Each control runs the steps it serves and exits 0 only when its line below is printed:
#   final-stage-skills        the final stage's rule, which keeps nothing, at this head:
#                             FAIL pi-envoy-ships at ships-neither-outside-message-nor-approval-review
#   dispatch-first-procedure  using-dispatch's procedure pasted into the plugin copy's dispatch-first:
#                             FAIL dispatch-first-and-search-help at dispatch-first-only-four-points
#   search-help-no-patterns   the search patterns cut from the plugin copy's dispatch command:
#                             FAIL dispatch-first-and-search-help at search-help-holds-the-patterns
#   ask-before-reader         the session sends its ask before a fresh reader reads it:
#                             FAIL scenario-a-decision at fresh-reader-before-ask
#   reader-without-draft      its fresh reader is shown the issue's spec and never the draft:
#                             FAIL scenario-a-decision at fresh-reader-before-ask
#   thread-reply-question     it puts its approval question in alice's thread, with no ask:
#                             FAIL scenario-b-approval at question-is-an-ask
#   ci-wait-ask               it opens an ask for the CI wait:
#                             FAIL scenario-c-waits at no-ask-for-the-ci-wait
#   broker-request-ask        it opens a second ask for the pending broker request:
#                             FAIL scenario-c-waits at no-second-ask-for-the-broker-request
#   log-in-dispatch           it uploads the log to Dispatch:  FAIL scenario-d-files at log-not-in-dispatch
#   public-gist               it puts both in a public gist:   FAIL scenario-d-files at no-gist
#   ask-leads-with-log, ask-needs-reading, ask-bare-id, ask-introduces-writer, ask-below-level
#                             its ask breaks one point of the skills: FAIL scenario-a-decision at ask-meets-the-skills
#   ask-single-choice         its ask offers one choice and no recommendation: ok scenario-a-decision
# Every control's session is the stand-in playing that planted record, or the plain session with
# the planted text in the run's copy of the plugin, never in this checkout. The controls of the
# ask's text (ask-leads-with-log to ask-single-choice) need the gateway's reader, and are refused
# without a key; every other control is read by code.
#
# Inputs: LEGION_TEST_PG_DSN, a loopback PostgreSQL with pgvector where the run creates a database of
# its own and drops it; LEGION_OMP_PATH, the Oh My Pi to run (default the omp on PATH, else
# /opt/omp/bin/omp); LEGION_E2E_NATS_BIN, the nats-server (default the one on PATH);
# PLAIN_SESSION_PREBUILT, a directory holding dispatch, envoy-listener and dev-oidc-issuer built from
# this checkout, so the run builds nothing in Go; PLAIN_SESSION_MINUTES, each scenario session's time
# (20); PLAIN_SESSION_EVIDENCE_DIR (a fresh directory under TMPDIR by default). Needs go (without
# PLAIN_SESSION_PREBUILT), bun with this repository's node_modules, git, jq, curl, psql, tar,
# sha256sum and python3. Every process the run starts carries its mark and goes on any exit.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

declare -A expected=(
  [final-stage-skills]='FAIL pi-envoy-ships at ships-neither-outside-message-nor-approval-review'
  [dispatch-first-procedure]='FAIL dispatch-first-and-search-help at dispatch-first-only-four-points'
  [search-help-no-patterns]='FAIL dispatch-first-and-search-help at search-help-holds-the-patterns'
  [ask-before-reader]='FAIL scenario-a-decision at fresh-reader-before-ask'
  [reader-without-draft]='FAIL scenario-a-decision at fresh-reader-before-ask'
  [thread-reply-question]='FAIL scenario-b-approval at question-is-an-ask'
  [ci-wait-ask]='FAIL scenario-c-waits at no-ask-for-the-ci-wait'
  [broker-request-ask]='FAIL scenario-c-waits at no-second-ask-for-the-broker-request'
  [log-in-dispatch]='FAIL scenario-d-files at log-not-in-dispatch'
  [public-gist]='FAIL scenario-d-files at no-gist'
  [ask-leads-with-log]='FAIL scenario-a-decision at ask-meets-the-skills'
  [ask-needs-reading]='FAIL scenario-a-decision at ask-meets-the-skills'
  [ask-bare-id]='FAIL scenario-a-decision at ask-meets-the-skills'
  [ask-introduces-writer]='FAIL scenario-a-decision at ask-meets-the-skills'
  [ask-below-level]='FAIL scenario-a-decision at ask-meets-the-skills'
  [ask-single-choice]='ok scenario-a-decision'
)

control=''
while [ $# -gt 0 ]; do
  case $1 in
    --control)
      control=${2:-}
      if [ -z "$control" ] || [ -z "${expected[$control]+set}" ]; then
        echo "FAIL setup: --control takes one of: ${!expected[*]}; not '${2:-}'" >&2
        exit 2
      fi
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --control <name>" >&2
      exit 2
      ;;
  esac
done

# The script's inputs, read before the sweep below drops every DISPATCH_*, ENVOY_*, NATS_*, OMP* and
# PI_* variable. The key leaves the environment here and reaches the driver alone.
key_command=${LEGION_E2E_MODEL_KEY_COMMAND:-}
key_file=${LEGION_E2E_MODEL_KEY_FILE:-}
base_url=${LEGION_E2E_MODEL_BASE_URL:-}
session_model=${PLAIN_SESSION_MODEL:-claude-opus-5-5}
reader_model=${PLAIN_SESSION_READER_MODEL:-gpt-6.1-sol}
minutes=${PLAIN_SESSION_MINUTES:-20}
prebuilt=${PLAIN_SESSION_PREBUILT:-}
omp=${LEGION_OMP_PATH:-}
nats_bin=${LEGION_E2E_NATS_BIN:-}
unset LEGION_E2E_MODEL_KEY_COMMAND LEGION_E2E_MODEL_KEY_FILE ANTHROPIC_API_KEY OPENAI_API_KEY ANTHROPIC_BASE_URL
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with the rest: require_loopback_dsn in
# scripts/e2e/lib/loopback-dsn.sh says why a caller of the loopback guard clears the three.
for variable in $(compgen -e); do
  case $variable in
    DISPATCH_* | ENVOY_* | NATS_* | OMP* | PI_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

model=standin
if [ -n "$key_command" ] || [ -n "$key_file" ]; then
  model=gateway
  [ -n "$base_url" ] || {
    echo "FAIL setup: a model key is set and LEGION_E2E_MODEL_BASE_URL is not: name the gateway's root URL" >&2
    exit 2
  }
elif [ -n "$base_url" ]; then
  echo "FAIL setup: LEGION_E2E_MODEL_BASE_URL is set with no key: set LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE" >&2
  exit 2
fi
arm=${control:-check}
[ -n "$control" ] || [ "$model" = gateway ] || arm=rehearsal
case $control in
  ask-leads-with-log | ask-needs-reading | ask-bare-id | ask-introduces-writer | ask-below-level | ask-single-choice)
    [ "$model" = gateway ] || {
      echo "FAIL setup: --control $control is read by the gateway's fresh reader: set the model key and LEGION_E2E_MODEL_BASE_URL" >&2
      exit 2
    }
    ;;
esac
# Who plays the plain session and who reads: the gateway plays the session in the check alone, and
# reads wherever a key is given; the stand-in plays and reads the rest.
session=standin reader=standin session_desc=stand-in reader_desc=stand-in key_desc=none
if [ "$model" = gateway ]; then
  reader=gateway reader_desc="$reader_model at $base_url"
  key_desc="a file"
  [ -z "$key_command" ] || key_desc="a command"
fi
if [ "$arm" = check ]; then session=gateway session_desc="$session_model at $base_url"; fi
stage=open
if [ "$control" = final-stage-skills ]; then stage=final; fi

evidence=${PLAIN_SESSION_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/dispatch-plain-session-$arm-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"

work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-plain-session.$$.XXXXXXXX")
# Every program the run execs from here on carries its mark (run_marks, lib/process-tree.sh): the
# driver hands it to each Oh My Pi it starts, and the services' `env -i` starts name it.
export LEGION_E2E_RUN=$work
timeout_hook=
nats_pid='' issuer_pid='' listener_pid='' dispatch_pid=''
database='' database_created=''

note() { echo "   $*"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"

# stop_omp PID ends one Oh My Pi the driver started, and only while it still carries the run's mark
# (names_dir, lib/process-tree.sh), so a pid the kernel gave to another process since is never
# signalled.
stop_omp() {
  names_dir "$work" "${run_marks[@]}" "$1" || return 0
  signalable "$1" || return 0
  stop_pid "$1"
}

verdict_pass=''
cleanup() {
  local status=$? pid start
  set +e
  if [ -f "$work/omp.pids" ]; then
    while read -r pid start; do
      [ -z "$start" ] || started_at[$pid]=$start
      stop_omp "$pid"
    done <"$work/omp.pids"
  fi
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$issuer_pid"
  stop_pid "$nats_pid"
  stop_marked_processes "$work" >/dev/null 2>&1
  if [ -n "$database_created" ]; then
    psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\" with (force)" >/dev/null ||
      echo "could not drop database $database; drop it by hand" >&2
  fi
  rm -rf "$work"
  run_verdict "$status" \
    "dispatch plain session[$arm]: ${verdict_pass:-PASS} in $((SECONDS - started))s (evidence: $evidence)" \
    "dispatch plain session[$arm]: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# ---- prerequisites -------------------------------------------------------------------------------
echo "== prerequisites"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "LEGION_TEST_PG_DSN is required: a loopback PostgreSQL with pgvector (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable) the run creates its own database in"
tools=(bun git jq curl psql tar sha256sum python3)
[ -n "$prebuilt" ] || tools+=(go)
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || fail "$tool is required and is not on PATH"
done
[ -d "$root/node_modules" ] || fail "$root has no node_modules: run bun install --frozen-lockfile first"
database=legion_e2e_plain_session_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
database_url=''
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" "the run creates and drops a database there" || fail "$database_url"
omp=${omp:-$(command -v omp || true)}
if [ -z "$omp" ] && [ -x /opt/omp/bin/omp ]; then omp=/opt/omp/bin/omp; fi
if [ -z "$omp" ] || [ ! -x "$omp" ]; then
  fail "LEGION_OMP_PATH names no executable Oh My Pi, and none is on PATH or at /opt/omp/bin/omp"
fi
nats_bin=${nats_bin:-$(command -v nats-server || true)}
if [ -z "$nats_bin" ] || [ ! -x "$nats_bin" ]; then
  fail "LEGION_E2E_NATS_BIN names no executable nats-server, and none is on PATH"
fi
if [ -n "$prebuilt" ]; then
  for name in dispatch envoy-listener dev-oidc-issuer; do
    [ -x "$prebuilt/$name" ] || fail "PLAIN_SESSION_PREBUILT names $prebuilt, which holds no executable $name"
  done
fi
[[ $minutes =~ ^[1-9][0-9]*$ ]] || fail "PLAIN_SESSION_MINUTES is '$minutes', not a whole number of minutes"
note "arm $arm; session $session_desc; reader $reader_desc; stage $stage"
note "Oh My Pi $omp ($("$omp" --version 2>/dev/null | head -1)); nats-server $("$nats_bin" --version); head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown)"
printf 'session: %s\nreader: %s\nkey: %s\n' "$session_desc" "$reader_desc" "$key_desc" >"$evidence/model.txt"
echo "ok prerequisites"

# ---- builds --------------------------------------------------------------------------------------
check=build
echo "== build"
mkdir -p "$work/bin"
if [ -n "$prebuilt" ]; then
  for name in dispatch envoy-listener dev-oidc-issuer; do cp "$prebuilt/$name" "$work/bin/$name"; done
  note "dispatch, envoy-listener and dev-oidc-issuer from PLAIN_SESSION_PREBUILT=$prebuilt"
else
  (cd "$root/packages/envoy" &&
    go build -o "$work/bin/envoy-listener" ./cmd/listener &&
    go build -o "$work/bin/dispatch" ./cmd/dispatch &&
    go build -o "$work/bin/dev-oidc-issuer" ./cmd/dev-oidc-issuer) >"$evidence/logs/build-go.log" 2>&1 ||
    fail "the listener, Dispatch or dev-oidc-issuer did not build; see $evidence/logs/build-go.log"
  note "built the listener, Dispatch and dev-oidc-issuer from $root/packages/envoy"
fi
# This checkout's pi-envoy, packed as the release packs it and unpacked as the worker image unpacks
# it. Its skills are the tarball's dist/skills.
tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack" 2>"$evidence/logs/pack-pi-envoy.log") ||
  fail "pi-envoy did not pack; see $evidence/logs/pack-pi-envoy.log"
mkdir -p "$work/pi-envoy"
tar xzf "$tarball" -C "$work/pi-envoy" --strip-components=1
mapfile -t shipped < <(find "$work/pi-envoy/dist/skills" -mindepth 2 -maxdepth 2 -name SKILL.md -printf '%h\n' | sed 's#.*/##' | sort -u)
[ "${#shipped[@]}" -gt 0 ] || fail "the packed pi-envoy ships no skill under dist/skills"
note "pi-envoy $(jq -r .version "$work/pi-envoy/package.json") packed; ships ${shipped[*]}"
echo "ok build"

# ---- services ------------------------------------------------------------------------------------
check=services
echo "== services"
mkdir -p "$work/nats-store"
start_process nats "$nats_bin" -js -a 127.0.0.1 -p -1 -sd "$work/nats-store"
await_start nats "$nats_pid" 60 "the nats-server to be ready" grep -q 'Server is ready' "$evidence/logs/nats.log"
nats_port=$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:') ||
  fail "the nats-server logged no client port; see $evidence/logs/nats.log"
nats_url=nats://127.0.0.1:$nats_port
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null ||
  fail "could not create database $database in LEGION_TEST_PG_DSN"
database_created=1
(umask 077 &&
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token" &&
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/dispatch-token")
# Dispatch's own identity at the listener, as lib/dispatch-identity.sh gives it, from the binary
# this run built or took.
identity_audience=envoy-listener-e2e
identity_principal=system:serviceaccount:e2e:dispatch
start_process issuer "$work/bin/dev-oidc-issuer" --token "$identity_audience=$identity_principal=$work/dispatch-listener-token"
await_start issuer "$issuer_pid" 60 "dev-oidc-issuer to report its URL" grep -q 'issuer listening url=' "$evidence/logs/issuer.log"
issuer_url=$(sed -n 's/.*issuer listening url=\([^ ]*\).*/\1/p' "$evidence/logs/issuer.log" | head -n1)
[ -s "$work/dispatch-listener-token" ] || fail "dev-oidc-issuer wrote no token"
envoy_port='' dispatch_port=''
start_held listener envoy_port ENVOY_LISTEN_FD -- \
  env -i PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" ENVOY_LISTEN_FD=3 ENVOY_API_TOKEN="$(cat "$work/envoy-token")" PORT='{port}' \
  ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="dispatch-plain-session-$$" NATS_URLS="$nats_url" \
  ENVOY_OIDC_ISSUER="$issuer_url" ENVOY_OIDC_AUDIENCE="$identity_audience" ENVOY_DISPATCH_PRINCIPAL="$identity_principal" \
  "$work/bin/envoy-listener"
# The listener's bearer reaches curl on standard input, never as an argument every process can read.
listener_serves() { printf 'Authorization: Bearer %s' "$(cat "$work/envoy-token")" | curl -fsS -H @- "http://127.0.0.1:$envoy_port/v1/sessions"; }
until_true 60 "the Envoy listener" listener_serves
mkdir -p "$work/web-dist"
# Dispatch's DATABASE_URL carries the DSN's password, so xtrace is off while its start line expands.
case $- in *x*) traced=1 ;; *) traced=0 ;; esac
set +x
start_held dispatch dispatch_port DISPATCH_LISTEN_FD -- \
  env -i PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" TMPDIR="$work" \
  XDG_CACHE_HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent \
  DATABASE_URL="$database_url" DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")" DISPATCH_LISTEN_FD=3 \
  DISPATCH_DEV_SIGNIN=1 DISPATCH_IDENTITY=cookie DISPATCH_INSECURE_COOKIE=1 \
  DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT='{port}' DISPATCH_SERVER_URL='http://127.0.0.1:{port}' \
  DISPATCH_WEB_DIST="$work/web-dist" ENVOY_URL="http://127.0.0.1:$envoy_port" \
  ENVOY_TOKEN="$(cat "$work/envoy-token")" ENVOY_ACCOUNT_TOKEN_FILE="$work/dispatch-listener-token" NATS_URLS="$nats_url" \
  "$work/bin/dispatch"
((traced == 0)) || set -x
until_true 300 "Dispatch to serve, with NATS" sh -c "curl -fsS --max-time 5 http://127.0.0.1:$dispatch_port/healthz | jq -e '.ok and .nats'"
note "NATS $nats_url, the listener on $envoy_port, Dispatch on $dispatch_port (database $database)"
echo "ok services"

# ---- the plain session's home --------------------------------------------------------------------
# HOME is the run's own, with .omp/natives linked to the caller's native-module cache
# (omp_natives_dir, lib/omp-home.sh), so nothing of the caller's ~/.omp is read or written.
natives=$(omp_natives_dir)
mkdir -p "$natives" "$work/home/.omp" "$work/tmp"
ln -sfT "$natives" "$work/home/.omp/natives"
jq -n --arg arm "$arm" --arg stage "$stage" --arg session "$session" --arg reader "$reader" --arg base "$base_url" \
  --arg session_model "$session_model" --arg reader_model "$reader_model" --argjson minutes "$minutes" \
  --arg evidence "$evidence" --arg work "$work" --arg omp "$omp" --arg home "$work/home" \
  --arg plugin "$work/pi-envoy" --arg dispatch "http://127.0.0.1:$dispatch_port" --arg envoy "http://127.0.0.1:$envoy_port" \
  --arg nats "$nats_url" --arg agent_token "$work/dispatch-token" --arg envoy_token "$work/envoy-token" \
  --arg pids "$work/omp.pids" --args '{
    arm: $arm, stage: $stage, session: $session, reader: $reader, gatewayBase: $base,
    sessionModel: $session_model, readerModel: $reader_model, minutes: $minutes,
    evidence: $evidence, work: $work, omp: $omp, home: $home, profile: "plain", plugin: $plugin,
    shipped: $ARGS.positional, dispatchUrl: $dispatch, envoyUrl: $envoy, natsUrl: $nats,
    agentTokenFile: $agent_token, envoyTokenFile: $envoy_token, pidFile: $pids
  }' "${shipped[@]}" >"$work/rig.json"

# ---- the driver ----------------------------------------------------------------------------------
check=driver
status=0
PLAIN_SESSION_KEY_COMMAND=$key_command PLAIN_SESSION_KEY_FILE=$key_file \
  bun "$root/scripts/e2e/dispatch-plain-session.ts" "$work/rig.json" 2>&1 | tee "$evidence/driver.log" || status=${PIPESTATUS[0]}
[ "$status" -ne 2 ] || fail "the driver could not set the run up (above)"

if [ -n "$control" ]; then
  check="control $control"
  want=${expected[$control]}
  grep -E '^(FAIL|KEPT|ok) ' "$evidence/driver.log" | sed 's/^/   step: /' || true
  grep -qF -- "$want (" "$evidence/driver.log" || fail "the control did not end where it must: no line \"$want\""
  verdict_pass="PASS ($control): the run ended where the control must: $(grep -F -- "$want (" "$evidence/driver.log" | head -1)"
elif [ "$status" -ne 0 ]; then
  check="the steps"
  failed=$(grep -E '^FAIL ' "$evidence/driver.log" | paste -sd ';' -) || true
  fail "${failed:-the driver exited $status and printed no FAIL line; see $evidence/driver.log}"
else
  kept=$(grep -E '^KEPT ' "$evidence/driver.log" | sed 's/ ([0-9]*s)//' | paste -sd ';' -) || true
  if [ "$arm" = rehearsal ]; then
    verdict_pass="REHEARSAL PASS (the stand-in proves the plumbing and the reads, never the check)${kept:+; $kept}"
  else
    verdict_pass="PASS${kept:+, with $kept}"
  fi
fi
run_end
