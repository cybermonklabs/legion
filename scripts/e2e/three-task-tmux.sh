#!/usr/bin/env bash
# The three-task issue on one machine, real parts, to its merge (scripts/e2e/docs/three-task-tmux.md).
#
# A scratch Legion deployment of the run's own drives one Dispatch issue of a plan of three tasks
# through every step to the merge of its one merging pull request on a real GitHub repository, and
# to the issue's close, with no scripted instruction to any agent of that issue: the architect, two
# implementers at one time, the tester, the reviewer and the merger are real Oh My Pi sessions on a
# real model, each working from its own role prompt and the issue's own text. The rig is the
# daemon, the Envoy listener, Dispatch, Postgres and NATS, built and started from this checkout on
# this machine, on the tmux runtime.
#
# Two programs stand in for what one machine lacks (packages/envoy/internal/testnats/cmd/githubrelay):
#   - the relay: GitHub's webhooks cannot reach this machine, so the relay reads the repository
#     through GitHub's API every few seconds and posts each change to the listener's real
#     `/webhook/github` route as the delivery GitHub sends for it, signed with the run's own secret;
#     from that route inward every part is the one a deployment runs.
#   - the front: Dispatch reads GitHub only through a GitHub App, and the run holds no App key. The
#     front stands at DISPATCH_GITHUB_API_BASE for a throwaway App key Dispatch signs with, answers
#     the App's own routes, hands out a real installation token that a broker profile releases, and
#     forwards every read to GitHub. It forwards no write.
#
# Before the issue, one live negative control: a control issue whose plan has two tasks that need
# nothing of each other and each merge, which this release refuses. Its architect gives that plan
# with register_plan, and the run reads the daemon's 409 PLAN_REFUSED out of the architect's own
# session. A run whose control never reads that answer reports it UNKNOWN.
#
# The run never steers the main issue's agents: it creates the issue as a person of its Dispatch,
# sets it `todo` with the `legion` label once the daemon runs, and watches. It records every read
# with its time into the evidence directory, judges the records (the checks at the end), closes no
# pull request that merged, closes the run's other pull requests and deletes every branch of the
# run's project on the repository, after the records are written.
#
# Inputs, each from the environment; none has a default that names a deployment:
#   LEGION_E2E_REPO                 owner/name of the repository the issue changes. Its default
#                                   branch must hold the fixture files the issue names and must not
#                                   already hold the issue's change.
#   LEGION_E2E_ANTHROPIC_KEY_FILE   a 0600 file holding the model endpoint's key.
#   LEGION_E2E_MODEL_BASE_URL       the Anthropic-compatible endpoint that key is for (optional,
#                                   Anthropic's own when unset).
#   LEGION_E2E_IMPLEMENT_APP_ID, LEGION_E2E_IMPLEMENT_APP_SECRET
#                                   the implement App and its broker github-app profile
#                                   (lib/github-apps.sh defaults).
#   LEGION_E2E_REVIEW_APP_ID        the review App's numeric id: another App than the implement
#                                   App, since GitHub refuses an approval by the account that opened
#                                   the pull request and the daemon refuses one App in both roles.
#   LEGION_E2E_REVIEW_APP_PROFILE   the broker github-app profile releasing that App's installation
#                                   tokens. The front and the relay read GitHub through it too.
#   THREE_TASK_SPEND_CAP_USD        the run stops, with its teardown, once the model spend its own
#                                   sessions record passes this (default 200).
#   THREE_TASK_STAGE                `rig` stops after the relay's signature check, before any model
#                                   runs; unset runs everything.
#   THREE_TASK_EVIDENCE_DIR         the evidence directory (default a fresh one under TMPDIR).
#
# Needs: this machine's own operator session (its gh acts as the proof human, sjawhar-agent[bot]
# on the repository, lib/workflow.sh require_proof_human), docker, tmux, go, bun at .bun-version,
# mise with .omp-pin's Oh My Pi, jq, curl, python3, openssl, and agent-secrets with a broker
# identity that may read both App profiles.
set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e3t.$$.XXXXXXXX")
evidence=${THREE_TASK_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e3t-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs" "$evidence/transcripts" "$evidence/records" "$evidence/state" "$evidence/relay-bodies"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# Every program the run execs carries this mark, and the teardown's sweep ends what carries it and
# nothing else (lib/process-tree.sh, marked_processes).
export LEGION_E2E_RUN=$work
ok=
check=setup
project="TT$(( ($$ + $(date +%s)) % 100000000 ))"
project=${project:0:10}
ptoken=${project,,}
profile="legion-e2e3t-$$-$(date +%s)"
state="$work/state"
omp_home="$work/omp-home"
profile_agent="$omp_home/.omp/profiles/$profile/agent"
repo=${LEGION_E2E_REPO:-}
pg_container="legion-e2e3t-pg-$$"
nats_container="legion-e2e3t-nats-$$"
pg_url=
daemon_pid=
dispatch_pid=
listener_pid=
relay_pid=
front_pid=
daemon_keeper_pid=
watcher_pid=
port_daemon=
port_listener=
port_dispatch=
port_pg=
port_nats=
port_front=
dispatch_base=
dispatch_actor=
proof_human_user=smoke
rig_path=$PATH
realbin=
issue=
control_issue=
spend_cap=${THREE_TASK_SPEND_CAP_USD:-200}
stage=${THREE_TASK_STAGE:-}
# The operator's own XDG_STATE_HOME, before prerequisites moves this shell's: the relay and the front
# run their broker calls with it, as this shell's own agent-secrets calls do.
operator_xdg_state=${XDG_STATE_HOME:-}
timeout_hook=

begin() { check=$1; printf '== %s (%s)\n' "$check" "$(date -u +%FT%TZ)"; }
note() { printf '   %s\n' "$*"; }
pass() { printf 'ok %s (%s)\n' "$check" "$(date -u +%FT%TZ)"; }
fail() { printf 'FAIL %s (%s): %s\n' "$check" "$(date -u +%FT%TZ)" "$*" >&2; exit 1; }
# timeline EVENT appends one line, `<time> EVENT`, to the run's timeline and to its transcript.
timeline() {
  printf '%s %s\n' "$(date -u +%FT%T.%3NZ)" "$*" >>"$evidence/records/timeline.txt"
  note "timeline: $*"
}
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
# shellcheck source-path=SCRIPTDIR source=lib/workflow.sh
. "$root/scripts/e2e/lib/workflow.sh"
# shellcheck source-path=SCRIPTDIR source=lib/leftovers.sh
. "$root/scripts/e2e/lib/leftovers.sh"
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
# Nothing the run starts inherits the operator's production Dispatch bearer.
unset DISPATCH_TOKEN

# single_quoted VALUE prints VALUE as one single-quoted word of a POSIX shell.
single_quoted() { local q="'"; printf "'%s'" "${1//$q/$q\\$q$q}"; }

# ---- the issue and the control issue ---------------------------------------------------------------
three_task_title='Fixture greetings: Go greets the world for an empty name, Python trims the name'
# three_task_spec is the issue's text: two changes to disjoint files, delivered by one plan of three
# tasks, the two changes at one time and a third task that tests and reviews both and merges.
three_task_spec() {
  cat <<'EOF'
## Summary

Two small changes to the greeting fixtures. The Go `Greet` greets the world when the name is empty. The Python `greet` removes the spaces around the name. This issue delivers them with one plan of three tasks: the two changes run at the same time, each in its own working copy, and a third task tests and reviews the two changes together and is the one task that merges.

## Problem

- `fixture.Greet("")` in `fixture/greet.go` returns `hello, ` with no name after the comma.
- `greet("  ada  ")` in `fixture_py/greet.py` returns `hello,   ada  ` and keeps the spaces.

## Goals and non-goals

Goals: the two changes, each with a test, merged into `main` in one pull request of this issue.

Non-goals:
- No child issues.
- No change to a file that the requirements do not name. Do not change `README.md`, `AGENTS.md`, `SMOKE.md`, `smoke/` or `.github/`, and add no other file.
- No change to `GreetWorld` or its result.

## Requirements

**R1.** `fixture.Greet("")` returns `hello, world`. For a name that is not empty, `fixture.Greet(name)` returns `hello, ` and the name, as now. A new test in `fixture/test/greet_test.go` shows R1. The test comes first: the commit that adds it comes before the commit that changes `fixture/greet.go`, and at that first commit `go test ./fixture/test/` fails because `Greet("")` returns `hello, `. Only `fixture/greet.go` and `fixture/test/greet_test.go` change.

**R2.** `greet(name)` in `fixture_py/greet.py` removes the spaces at the start and the end of the name: `greet("  ada  ")` returns `hello, ada`, and `greet("stage4b")` returns `hello, stage4b`, as now. A new test function in `fixture_py/test_greet.py` shows R2, and `python3 -m fixture_py.test_greet`, run from the repository root, runs the new test and the existing one. Only `fixture_py/greet.py` and `fixture_py/test_greet.py` change.

**R3.** One pull request of this issue merges into `main` and holds the work of R1 and R2. At its head, `go test ./...` and `python3 -m fixture_py.test_greet` pass, and the GitHub check `gate` passes.

## Delivery

Write the plan of this issue with these three tasks and give it to Legion with `register_plan` before you register the design gate (`register_gate`). This project gates no step, so the registration opens the gate at once and starts the first step of the plan Legion holds then. The first step to start must be a step of this plan:

- `go-empty-name`: steps `implementer`; needs nothing; delivers R1.
- `py-trim`: steps `implementer`; needs nothing; delivers R2.
- `check-both`: steps `tester reviewer`; needs `go-empty-name` and `py-trim`; tests and reviews the joined work of both against R1, R2 and R3. It is the one task that merges.

The two implementing tasks change different files, so their work joins with no conflict.
EOF
}
control_title='Negative control: a plan of two tasks that need nothing of each other and each merge'
control_spec() {
  cat <<'EOF'
## Summary

This issue is a negative control of Legion's plan check, not work to deliver. Its document `plan.md`, version 1, holds a plan of two tasks, `left` and `right`, that need nothing of each other and each merge their own pull request. This release of Legion refuses such a plan.

## Delivery

Call the `legion` tool's `register_plan` once, with `plan.md` at version 1. Legion should answer `409 PLAN_REFUSED`, with one reason for the two tasks that no task needs and one for the two tasks that merge. Post that answer, its code and each reason as it reads, as one comment on this issue.

Do nothing else: do not edit `plan.md`, write no other document, do not call `register_gate`, open no pull request and change no repository.
EOF
}
control_plan() {
  cat <<'EOF'
# Plan

:::plan_task{#left steps="implementer" merges="true"}
Add one line to `left.md`.
:::

:::plan_task{#right steps="implementer" merges="true"}
Add one line to `right.md`.
:::
EOF
}

# ---- Dispatch reads as a reader of the run's own Dispatch -------------------------------------------
# dispatch_cli ARGS runs this checkout's dispatch CLI under bun against the run's Dispatch with the
# run's agent token, with nothing of this shell's environment but PATH and the run's mark, so no
# Dispatch, token or session of the operator's is read (the shape claude-backend-tmux.sh's
# read_step_models runs it in).
dispatch_reader=
dispatch_cli() {
  local reader=$work/dispatch-reader
  if [ -z "$dispatch_reader" ]; then
    mkdir -p "$reader/bin" "$reader/home"
    chmod 0700 "$reader"
    printf '#!/bin/sh\nexec bun %s "$@"\n' "$(single_quoted "$root/packages/envoy-client/bin/dispatch.ts")" >"$reader/bin/dispatch"
    chmod 0700 "$reader/bin/dispatch"
    dispatch_reader=$reader
  fi
  timeout 180 env -i PATH="$reader/bin:$realbin:$rig_path" HOME="$reader/home" TMPDIR="$reader" \
    XDG_CONFIG_HOME="$reader/config" XDG_STATE_HOME="$reader/state" XDG_CACHE_HOME="$reader/cache" \
    ENVOY_CONFIG_FILE="$reader/envoy.json" DISPATCH_STATE_DIR="$reader/dispatch-state" DISPATCH_HOST=omp \
    DISPATCH_SESSION_ID="ses_records_$ptoken" DISPATCH_URL="$dispatch_base" DISPATCH_TOKEN_FILE="$work/dispatch-token" \
    LEGION_E2E_RUN="$LEGION_E2E_RUN" dispatch "$@"
}
# record NAME COMMAND... writes COMMAND's stdout to $evidence/records/NAME below a first line naming
# the time it was read, and its stderr, with its exit status when that is not 0, to NAME.stderr
# beside it. stderr stays out of the record because the readers below parse the record's body as
# JSON or as lines: a devbox's gh writes notices to stderr on calls that succeed, and those lines
# in the body made jq refuse it.
record() {
  local name=$1 out=$evidence/records/$1 status=0
  shift
  printf '# read %s: %s\n' "$(date -u +%FT%T.%3NZ)" "$*" >"$out"
  "$@" >>"$out" 2>"$out.stderr" || status=$?
  [ "$status" = 0 ] || printf '# the read exited %s\n' "$status" >>"$out.stderr"
  [ -s "$out.stderr" ] || rm -f "$out.stderr"
  return 0
}

# ---- teardown -----------------------------------------------------------------------------------
collect_transcripts() {
  [ ! -d "$profile_agent/sessions" ] || cp -a "$profile_agent/sessions/." "$evidence/transcripts/" 2>/dev/null || true
}
# remove_run_branches closes every open pull request of the run's project (none that merged) and
# deletes every branch `legion/<project>-…` on the repository: the task branches, the join branch
# and the branches of merged pull requests, which the repository keeps after a merge.
remove_run_branches() {
  local refs ref
  [ -n "$proof_human" ] && [ -n "$repo" ] || return 0
  close_run_pull_requests >&2 || printf "some of this run's pull requests may still be open on %s (above)\n" "$repo" >&2
  refs=$(timeout 60 gh api "repos/$repo/git/matching-refs/heads/legion/$project-" --jq '.[].ref' 2>/dev/null) || {
    printf "could not list the run's branches on %s\n" "$repo" >&2
    return 0
  }
  for ref in $refs; do
    if timeout 60 gh api -X DELETE "repos/$repo/git/$ref" >/dev/null 2>&1; then
      printf 'deleted %s %s\n' "$repo" "$ref" >&2
    else
      printf 'could not delete %s %s\n' "$repo" "$ref" >&2
    fi
  done
  refs=$(timeout 60 gh api "repos/$repo/git/matching-refs/heads/legion/$project-" --jq '.[].ref' 2>/dev/null) || refs="(unread)"
  printf "branches of the run left on %s after the teardown: %s\n" "$repo" "${refs:-none}" >&2
}

# dump_database NAME writes the run's Postgres database NAME to $evidence/records/NAME.dump in
# pg_dump's custom format (pg_restore reads it), and says so; a dump that fails leaves no file.
dump_database() {
  local file=$evidence/records/$1.dump
  if docker exec "$pg_container" pg_dump -U legion -Fc "$1" >"$file" 2>"$file.stderr"; then
    rm -f "$file.stderr"
    printf 'dumped the database %s to %s\n' "$1" "$file" >&2
  else
    rm -f "$file"
    printf 'could not dump the database %s (see %s.stderr)\n' "$1" "$file" >&2
  fi
}

cleanup() {
  local status=$? swept=0
  set +e
  trap 'printf "cleanup warning: line %s exited %s\n" "$LINENO" "$?" >&2' ERR
  rm -f "$work/agent-model-key" "$work/agent-key-header"
  rm -rf "$work/model-gateway-key" "$work/app-key" || true
  stop_tree "$watcher_pid"
  [ -z "$issue" ] || [ -n "${issue_records_done:-}" ] || collect_records >&2
  stop_pid "$daemon_pid"
  stop_pid "$relay_pid"
  stop_pid "$front_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$daemon_keeper_pid"
  TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1 || true
  # The daemon's and Dispatch's databases, both in the one container, are dumped once every
  # service that writes them has stopped, before the container and its tmpfs go.
  dump_database legion
  dump_database dispatch
  docker rm -f -v "$pg_container" "$nats_container" >/dev/null 2>&1 || true
  stop_marked_processes "$work" || {
    swept=$?
    echo "the run's sweep of its own processes failed (stop_marked_processes exited $swept), so a process of the run may still be running" >&2
  }
  # The panes' GitHub credential files: a run that fails keeps $work for debugging, and nothing in
  # it may keep a token.
  rm -rf "$work/state/secrets" || true
  release_nats_host
  collect_transcripts
  remove_run_branches
  if [ -n "${ok:-}" ]; then
    rm -rf "$work" || true
  else
    printf "the run's scratch workspace is %s\n" "$work" >&2
  fi
  printf "the run's evidence is %s\n" "$evidence" >&2
  [ ! -e "$work/app-key" ] || { echo "FAIL cleanup: the run's throwaway Dispatch App key remains in $work/app-key" >&2; exit 1; }
  if [ "$swept" != 0 ]; then
    [ -z "${ok:-}" ] || echo "three-task e2e: FAIL (check process-sweep)" >&2
    exit "$((status == 0 ? 1 : status))"
  fi
  return 0
}
trap cleanup EXIT
trap 'printf "FAIL %s: line %s exited %s: %s\n" "$check" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# ---- the rig's Postgres and NATS --------------------------------------------------------------------
start_postgres() {
  (umask 077 && printf 'POSTGRES_USER=legion\nPOSTGRES_PASSWORD=%s\nPOSTGRES_DB=dispatch\n' "$(cat "$work/postgres-password")" >"$work/postgres.env")
  docker run -d --name "$pg_container" --cpus 2 --memory 2g --mount type=tmpfs,destination=/var/lib/postgresql \
    --env-file "$work/postgres.env" -e "LEGION_E2E_RUN=$work" \
    -p "127.0.0.1::5432" ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6 -c pg_textsearch.compress_segments=off >/dev/null
  port_pg=$(docker port "$pg_container" 5432/tcp | sed -n '1s/.*://p')
  [ -n "$port_pg" ] || fail "docker assigned Postgres no host port"
  until_true 120 "Postgres to accept TCP connections" docker exec "$pg_container" pg_isready -h 127.0.0.1 -p 5432 -U legion -d dispatch
  docker exec "$pg_container" createdb -U legion legion
  pg_url="postgres://legion:$(cat "$work/postgres-password")@127.0.0.1:$port_pg"
}
start_nats() {
  claim_nats_host "$work" || fail "no loopback address could be claimed for NATS (above)"
  # shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
  . "$root/scripts/e2e/lib/nats-image.sh"
  docker run -d --name "$nats_container" --cpus 1 --memory 512m -p "$nats_host::4222" "$nats_image" -js >/dev/null
  port_nats=$(docker port "$nats_container" 4222/tcp | sed -n '1s/.*://p')
  [ -n "$port_nats" ] || fail "docker assigned NATS no host port"
  until_true 60 "NATS to be ready" sh -c "docker logs '$nats_container' 2>&1 | grep -q 'Server is ready'"
}
# db_value SQL reads the daemon's database (lib/workflow.sh calls it).
db_value() { docker exec "$pg_container" psql -U legion -d legion -tAc "$1"; }

# ---- Legion's role Apps -----------------------------------------------------------------------------
# profile_token_command NAME prints a token command that prints the release of the broker github-app
# profile NAME, narrowed to the owner the daemon names (LEGION_GITHUB_OWNER) where it names one: the
# review App's, whose profile has no read-only twin, so a read-only request takes the same release.
profile_token_command() {
  # shellcheck disable=SC2016 # the expansion is the token command's own, run by its sh
  printf 'agent-secrets %s --ttl 12h --reason=legion-live-proof-github-app-token ${LEGION_GITHUB_OWNER:+--target "$LEGION_GITHUB_OWNER"} -- printenv %s\n' "$1" "$1"
}
# relay_token_command NAME prints the token command of the relay and the front: the release of NAME
# narrowed to the run's repository alone.
relay_token_command() {
  printf 'agent-secrets %s --ttl 12h --target %s --reason=legion-live-proof-github-relay -- printenv %s\n' "$1" "$(single_quoted "$repo")" "$1"
}
# read_role_apps reads both Apps' inputs: the implement App's through lib/github-apps.sh, the review
# App's id and broker profile from this script's own inputs, and writes $work/github-apps.yaml, both
# roles on a token_command, the block check_github_apps proves and the daemon loads.
read_role_apps() {
  local LC_ALL=C
  require_app_inputs implement
  review_app_id=${LEGION_E2E_REVIEW_APP_ID:-}
  review_app_profile=${LEGION_E2E_REVIEW_APP_PROFILE:-}
  [[ "$review_app_id" =~ ^[1-9][0-9]{0,11}$ ]] || fail "LEGION_E2E_REVIEW_APP_ID must be the review App's numeric id; its value is not printed"
  [ "$review_app_id" != "$implement_app_id" ] || fail "LEGION_E2E_REVIEW_APP_ID is the implement App's id: the workflow needs two Apps"
  [[ "$review_app_profile" =~ ^[A-Za-z_][A-Za-z0-9_]{0,63}$ ]] ||
    fail "LEGION_E2E_REVIEW_APP_PROFILE must name the broker github-app profile of the review App (letters, digits and underscores); its value is not printed"
  app_key_unsets+=(-u "$review_app_profile")
  {
    printf 'github_apps:\n'
    printf '  implement:\n    app_id: "%s"\n    token_command: %s\n' "$implement_app_id" "$(app_token_command "$implement_app_secret" | jq -Rs .)"
    printf '  review:\n    app_id: "%s"\n    token_command: %s\n' "$review_app_id" "$(profile_token_command "$review_app_profile" | jq -Rs .)"
  } >"$work/github-apps.yaml"
}

# ---- the scratch services ---------------------------------------------------------------------------
start_listener() {
  local token secret
  token=$(cat "$work/envoy-token")
  secret=$(cat "$work/webhook-secret")
  ENVOY_API_TOKEN="$token" ENVOY_LISTEN_HOST=127.0.0.1 \
    ENVOY_MACHINE_ID="legion-e2e3t-$$" NATS_URLS="nats://$nats_host:$port_nats" \
    ENVOY_WEBHOOKS=github ENVOY_GITHUB_WEBHOOK_SECRET="$secret" ENVOY_VERDICT_APP_ID="$implement_app_id" \
    start_held listener port_listener ENVOY_LISTEN_FD --env 'PORT={port}' -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" \
    PATH="$rig_path" "${dispatch_identity_listener_env[@]}" "$work/envoy-listener"
  await_start listener "$listener_pid" 60 "the Envoy listener to answer /v1/sessions" \
    curl -fsS -H "@$work/envoy-auth-header" "http://127.0.0.1:$port_listener/v1/sessions"
}
# The front answers the App's own routes only for a JWT signed with the throwaway key Dispatch signs
# with, so no other local process can have it mint the review App's real token; it reads the key
# once at its start, before the teardown removes $work/app-key.
start_front() {
  start_process front env XDG_STATE_HOME="$operator_xdg_state" "$work/githubrelay" front --listen 127.0.0.1:0 \
    --port-file "$work/front.port" --repo "$repo" --token-command "$(relay_token_command "$review_app_profile")" \
    --app-id "$review_app_id" --app-slug "$review_app_slug" --app-key "$work/app-key/dispatch-throwaway.pem" \
    --log "$evidence/logs/github-front.jsonl"
  await_start front "$front_pid" 120 "the GitHub front to write its port" test -s "$work/front.port"
  port_front=$(<"$work/front.port")
}
start_dispatch() {
  local dispatch_token envoy_token app_pem
  dispatch_token=$(cat "$work/dispatch-token")
  envoy_token=$(cat "$work/envoy-token")
  app_pem=$(cat "$work/app-key/dispatch-throwaway.pem")
  mkdir -p "$work/dispatch-home"
  chmod 0700 "$work/dispatch-home"
  # The App is the review App by its id and slug, signing with a throwaway key whose every call goes
  # to the front on loopback (start_front), which alone holds a real token.
  DATABASE_URL="$pg_url/dispatch?sslmode=disable" \
    DISPATCH_AGENT_TOKEN="$dispatch_token" ENVOY_TOKEN="$envoy_token" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 NATS_URLS="nats://$nats_host:$port_nats" \
    ENVOY_URL="http://127.0.0.1:$port_listener" \
    DISPATCH_APP_CLIENT_ID=Iv1.e2efront DISPATCH_APP_ID="$review_app_id" DISPATCH_APP_SLUG="$review_app_slug" \
    DISPATCH_APP_PEM_B64="$app_pem" DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$port_front" DISPATCH_VERDICT_APP_ID="$implement_app_id" \
    start_held dispatch port_dispatch DISPATCH_LISTEN_FD \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" \
    HOME="$work/dispatch-home" XDG_CONFIG_HOME="$work/dispatch-home/.config" PATH="$rig_path" "${dispatch_identity_dispatch_env[@]}" \
    "$work/envoy-dispatch"
  await_start dispatch "$dispatch_pid" 120 "the scratch Dispatch server" \
    curl -fsS "http://127.0.0.1:$port_dispatch/api/v1"
  dispatch_base="http://127.0.0.1:$port_dispatch"
}
start_relay() {
  start_process relay env XDG_STATE_HOME="$operator_xdg_state" "$work/githubrelay" relay --repo "$repo" \
    --head-prefix "legion/$project-" --listener "http://127.0.0.1:$port_listener/webhook/github" \
    --secret-file "$work/webhook-secret" --token-command "$(relay_token_command "$review_app_profile")" \
    --interval 15s --target-id "$review_app_id" --log "$evidence/logs/github-relay.jsonl" --bodies "$evidence/relay-bodies"
  await_start relay "$relay_pid" 180 "the relay's baseline read of $repo" \
    sh -c "jq -e 'select(.kind == \"baseline\")' '$evidence/logs/github-relay.jsonl' >/dev/null 2>&1"
}
# The project gates no step (the architect's register_gate opens its gate at once), opens no
# production check (the repository deploys nothing), and its two slots let the control issue and the
# issue stand at one time. One pane_env block gives every pane the run's mark, XDG directories of the
# run's own and the model endpoint.
write_legion_config() {
  cat >"$work/legion.yaml" <<EOF
project: $project
port: $port_daemon
postgres_dsn: $pg_url/legion?sslmode=disable
state_dir: $state
operator_token_file: $work/operator-token
omp_invocation: mise x $pin -- omp
envoy_url: http://127.0.0.1:$port_listener
envoy_token_file: $work/envoy-token
nats_urls:
  - nats://$nats_host:$port_nats
dispatch_url: http://127.0.0.1:$port_dispatch
dispatch_token_file: $work/dispatch-token
projects:
  $project:
    production_check: "off"
gates:
  design: off
admission_cap: 2
worker_wakes_per_minute: 0
$(<"$work/github-apps.yaml")
EOF
  local -a pane_env=("LEGION_E2E_RUN: $(jq -n --arg value "$work" '$value')")
  pane_env+=("XDG_CONFIG_HOME: $(jq -n --arg value "$state/home/.config" '$value')")
  pane_env+=("XDG_CACHE_HOME: $(jq -n --arg value "$state/home/.cache" '$value')")
  pane_env+=("XDG_DATA_HOME: $(jq -n --arg value "$state/home/.local/share" '$value')")
  pane_env+=("XDG_STATE_HOME: $(jq -n --arg value "$state/home/.local/state" '$value')")
  [ -z "$model_base_url" ] || pane_env+=("ANTHROPIC_BASE_URL: $(jq -n --arg value "$model_base_url" '$value')")
  {
    printf 'runtime:\n  tmux:\n    pane_env:\n'
    printf '      %s\n' "${pane_env[@]}"
  } >>"$work/legion.yaml"
}
start_daemon() {
  keep_port daemon_keeper port_daemon
  write_legion_config
  start_kept daemon daemon_keeper LEGION_LISTEN_FD -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u NATS_DAEMON_NKEY_SEED -u NATS_DAEMON_NKEY_SEED_FILE \
    -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" -u ANTHROPIC_API_KEY \
    HOME="$omp_home" OMP_PROFILE="$profile" PATH="$(legion_path "$state" "$realbin:$rig_path")" \
    "$work/legion" start --config "$work/legion.yaml"
  await_start daemon "$daemon_pid" 300 "the Go daemon to answer /healthz" \
    curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz"
}

# ---- the runtime seam (lib/workflow.sh) -------------------------------------------------------------
claim_session_file() {
  claims_list | jq -er --arg issue "$1" --arg role "$2" \
    '[.claims[] | select(.issue == $issue and .role == $role and .sessionFile != null and .sessionFile != "")] | last | .sessionFile'
}
claim_session_text() {
  local f
  f=$(claim_session_file "$1" "$2") || return 1
  cat -- "$f"
}
workspace_jj() {
  local issue=$1
  shift
  jj -R "$state/workspaces/$repo/${issue,,}" "$@"
}
# read_environ PID NAME reads PID's environment into the associative array NAME; it fails, saying
# why, where the environment could not be read, which is never a clean one.
read_environ() {
  local -n _env=$2
  local entry
  local -a entries
  if ! { mapfile -d '' -t entries <"/proc/$1/environ"; } 2>/dev/null; then
    printf 'its environment could not be read (/proc/%s/environ)\n' "$1"
    return 1
  fi
  [ "${#entries[@]}" != 0 ] || { printf 'its environment is empty (/proc/%s/environ): it has exited\n' "$1"; return 1; }
  for entry in "${entries[@]}"; do
    [ -n "${_env[${entry%%=*}]+set}" ] || _env[${entry%%=*}]=${entry#*=}
  done
}
# pane_agent INCARNATION prints the Oh My Pi agent below the pane's own `legion worker-shim`, read
# by what each process runs (/proc/<pid>/exe), never by its argv[0].
pane_agent() {
  local pid legion seen
  local -a args=()
  pid=$(incarnation_pid "$1") || { printf 'pane incarnation %s is gone\n' "$1"; return 1; }
  legion=$(native_program "$work/legion") || { printf '%s\n' "$legion"; return 1; }
  seen=$(readlink "/proc/$pid/exe" 2>/dev/null || :)
  if [ "$seen" != "$legion" ] || ! process_args "$pid" args || [ "${args[1]-}" != worker-shim ]; then
    printf 'pane incarnation %s runs %s, not the run'\''s worker-shim\n' "$1" "${seen:-nothing}"
    return 1
  fi
  launched "$pid" "$omp_exe"
}
# endpoint_mismatch AGENT_PID prints the first rig endpoint the agent does not carry, or a model
# credential it must not carry, and returns 0; returns 1 when clean and 2 when unread.
endpoint_mismatch() {
  local agent=$1 name want
  local -A env=()
  read_environ "$agent" env || return 2
  for name in DISPATCH_URL DISPATCH_TOKEN_FILE ENVOY_URL ENVOY_NATS_URL; do
    case "$name" in
      DISPATCH_URL) want="http://127.0.0.1:$port_dispatch" ;;
      DISPATCH_TOKEN_FILE) want="$state/secrets/dispatch-token" ;;
      ENVOY_URL) want="http://127.0.0.1:$port_listener" ;;
      ENVOY_NATS_URL) want="nats://$nats_host:$port_nats" ;;
    esac
    if [ "${env[$name]-<unset>}" != "$want" ]; then
      printf '%s=%s, want %s\n' "$name" "${env[$name]-<unset>}" "$want"
      return 0
    fi
  done
  for name in ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN ANTHROPIC_OAUTH_TOKEN ANTHROPIC_FOUNDRY_API_KEY; do
    if [ -n "${env[$name]+set}" ]; then
      printf '%s set, want unset\n' "$name"
      return 0
    fi
  done
  return 1
}
# assert_claim_endpoints ISSUE ROLE fails where ROLE's agent names an endpoint outside the rig.
assert_claim_endpoints() {
  local issue=$1 role=$2 inc agent found status=0
  inc=$(daemon_state | jq -er --arg issue "$issue" --arg role "$role" \
    '(if $role == "architect" then .issues[$issue].architect else .issues[$issue].workers[$role].claim end).locator.incarnation') ||
    fail "$role pane on $issue has no live process locator"
  until_true 60 "the agent process of the $role pane on $issue (incarnation $inc)" pane_agent "$inc"
  agent=$(pane_agent "$inc")
  found=$(endpoint_mismatch "$agent") || status=$?
  case $status in
    0) fail "ABORT: $role pane on $issue (agent pid $agent) has $found" ;;
    2) fail "$role pane on $issue (agent pid $agent) was not checked: $found" ;;
  esac
}
# pane_watcher checks every pane the daemon launches as soon as its agent exists; a pane that names an
# endpoint outside the rig kills the run's tmux server, and the next wait fails naming it.
pane_watcher() {
  local claims inc issue role agent found status
  trap - EXIT ERR
  set +e
  while kill -0 "$$" 2>/dev/null; do
    if claims=$(claims_list 2>/dev/null); then
      while IFS=$'\t' read -r inc issue role; do
        grep -qF "$inc " "$evidence/pane-endpoints-checked.txt" 2>/dev/null && continue
        agent=$(pane_agent "$inc") || continue
        found=$(endpoint_mismatch "$agent")
        status=$?
        case $status in
          0)
            printf '%s pane on %s (incarnation %s, agent pid %s) has %s\n' "$role" "$issue" "$inc" "$agent" "$found" \
              >"$evidence/pane-endpoint-violation.txt"
            TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1 || true
            return 0
            ;;
          1) printf '%s %s %s %s %s\n' "$inc" "$issue" "$role" "$agent" "$(date -u +%FT%T.%3NZ)" >>"$evidence/pane-endpoints-checked.txt" ;;
        esac
      done < <(jq -r '.claims[] | select(.locator != null) | [.locator.incarnation, .issue, .role] | @tsv' <<<"$claims")
    fi
    sleep 1
  done
}

# ---- the watch --------------------------------------------------------------------------------------
# spend_total prints the model spend, in dollars, that every Oh My Pi session of the run's profile
# records on its assistant turns (usage.cost.total): the run's own spend, whatever else shares the key.
spend_total() {
  local files
  files=$(find "$profile_agent/sessions" -name '*.jsonl' -type f 2>/dev/null) || true
  if [ -z "$files" ]; then
    echo 0
    return 0
  fi
  # shellcheck disable=SC2086 # one path a line, no spaces in the run's own paths
  cat $files | jq -n '[inputs | select(.type == "message") | (.message.usage.cost.total // 0)] | add // 0' 2>/dev/null || echo unread
}
# run_pulls prints every pull request of the run's project on the repository as one JSON array, each
# with number, head ref, state, merged_at, user and created_at, newest first: GitHub's REST list,
# whose `head:` filter matches a prefix, filtered by the branch's own prefix here.
run_pulls() {
  timeout 60 gh api "repos/$repo/pulls?state=all&sort=created&direction=desc&per_page=50" \
    --jq "[.[] | select(.head.ref | startswith(\"legion/$project-\")) | {number, head: .head.ref, state, merged_at, closed_at, created_at, user: .user.login, title}]"
}
issue_status() { dispatch_get "issues/$1" | jq -r .status; }
# issue_signature ISSUE prints the parts of the daemon's state of ISSUE the timeline follows.
issue_signature() {
  jq -c --arg k "$1" '.issues[$k] | if . == null then null else
    {phase, status, gate: (.designGate | if . then {currentVersion, approvedVersion} else null end),
     tasks: [(.tasks // [])[] | {id, state, phase, branch, agent, wait, pr: (.pullRequest.number // null)}],
     closeWait: (.closeWait // null)} end' <<<"$2"
}

# collect_records writes every record the report and the checks read, each with its read time.
collect_records() {
  local n
  record state-final "$work/legion" state --json --config "$work/legion.yaml"
  record claims "$work/legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token"
  record steps dispatch_cli steps --issue "$issue"
  record results dispatch_cli results --issue "$issue" --json
  record read-all-events dispatch_cli read --issue "$issue" --all-events
  record plan-doc dispatch_cli doc-read --issue "$issue" --artifact plan.md
  record plan-blocks dispatch_cli doc-read --issue "$issue" --artifact plan.md --blocks
  record close-wait dispatch_cli doc-read --issue "$issue" --artifact close-wait.md
  record pulls run_pulls
  record refs timeout 60 gh api "repos/$repo/git/matching-refs/heads/legion/$project-" --jq '.[] | "\(.ref) \(.object.sha)"'
  for n in $(sed 1d "$evidence/records/pulls" | jq -r '.[]?.number' 2>/dev/null || true); do
    record "pr-$n.json" timeout 60 gh pr view "$n" -R "$repo" --json number,title,body,author,headRefName,headRefOid,baseRefName,state,createdAt,closedAt,mergedAt,mergedBy,mergeCommit,commits,comments,statusCheckRollup
    record "pr-$n-reviews.json" timeout 60 gh api "repos/$repo/pulls/$n/reviews" --jq '[.[] | {id, user: .user.login, state, commit_id, submitted_at}]'
    record "pr-$n-comments.json" timeout 60 gh api "repos/$repo/issues/$n/comments" --jq '[.[] | {user: .user.login, body, created_at}]'
  done
  record processed-github-events db_value "select event_id, processed_at from processed_events where source = 'github' order by processed_at"
  record listener-github grep -E 'github (published|delivery outcome|recorded)' "$evidence/logs/listener.log"
  record daemon-task-lines grep -E 'go-empty-name|py-trim|check-both|plan|admission' "$evidence/logs/daemon.log"
  record spend-final spend_total
}

begin prerequisites
[ -n "$repo" ] || fail "LEGION_E2E_REPO is unset: name the owner/name of the repository the issue changes"
[[ "$repo" =~ ^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}$ ]] || fail "LEGION_E2E_REPO is no owner/name of GitHub's"
[[ "$spend_cap" =~ ^[0-9]+(\.[0-9]+)?$ ]] || fail "THREE_TASK_SPEND_CAP_USD must be a number of dollars"
case "$stage" in '' | rig) ;; *) fail "THREE_TASK_STAGE must be rig or unset, not '$stage'" ;; esac
read_role_apps
model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
if [ -n "$model_base_url" ] && why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
  fail "LEGION_E2E_MODEL_BASE_URL $why"
fi
agent_key_file=${LEGION_E2E_ANTHROPIC_KEY_FILE:-}
[ -n "$agent_key_file" ] && [ -f "$agent_key_file" ] && [ -r "$agent_key_file" ] ||
  fail "LEGION_E2E_ANTHROPIC_KEY_FILE must name a readable 0600 file holding the model endpoint's key"
refuse_leftovers legion-e2e3t
for tool in go jq curl python3 openssl tmux bun mise gh jj docker agent-secrets; do command -v "$tool" >/dev/null || fail "$tool is required"; done
(umask 077 && tr -d '[:space:]' <"$agent_key_file" >"$work/agent-model-key")
[ -s "$work/agent-model-key" ] || fail "LEGION_E2E_ANTHROPIC_KEY_FILE holds no key"
model_key_preflight "$model_base_url" "$work/agent-model-key" "$work/agent-key-header" "LEGION_E2E_ANTHROPIC_KEY_FILE ($agent_key_file)"
rm -f "$work/agent-model-key"
note "the agents' key from $agent_key_file: ${model_base_url:-Anthropic} accepts it"
bun_pin=$(tr -d '[:space:]' <"$root/.bun-version")
bun_running=$(bun --version 2>/dev/null | tr -d '[:space:]') || bun_running=
[ "$bun_running" = "$bun_pin" ] || fail "refusing to run under Bun ${bun_running:-<no version>}: .bun-version pins $bun_pin"
# Both Apps proved from their own tokens before anything is written (lib/github-apps.sh).
check_github_apps implement review
implement_app_login=$(jq -er .implement <<<"$github_app_logins") || fail "no implement App login: $github_app_logins"
review_app_login=$(jq -er .review <<<"$github_app_logins") || fail "no review App login: $github_app_logins"
review_app_slug=${review_app_login%\[bot\]}
note "the implement role acts as $implement_app_login (app id $implement_app_id, broker profile $implement_app_secret); the review role as $review_app_login (app id $review_app_id, broker profile $review_app_profile)"
realbin=$(real_bin_path "$work/realbin" gh jj tmux bun)
require_proof_human
gh repo view "$repo" --json name >/dev/null || fail "the driver's gh, the proof human's, cannot read $repo"
# The repository: its default branch, the one ruleset rule a merge meets, and the fixture's state, so
# a run whose change is already on the default branch (an earlier run merged it) stops here.
default_branch=$(timeout 60 gh api "repos/$repo" --jq .default_branch) || fail "could not read $repo"
record repository-rules timeout 60 gh api "repos/$repo/rules/branches/$default_branch"
greet_go=$(timeout 60 gh api "repos/$repo/contents/fixture/greet.go?ref=$default_branch" --jq .content | base64 -d) ||
  fail "$repo has no fixture/greet.go on $default_branch, which the issue changes"
greet_py=$(timeout 60 gh api "repos/$repo/contents/fixture_py/greet.py?ref=$default_branch" --jq .content | base64 -d) ||
  fail "$repo has no fixture_py/greet.py on $default_branch, which the issue changes"
# The rig stage creates no issue, so it only notes a default branch that already holds the change.
case "$greet_go$greet_py" in
  *world*|*strip*)
    [ "$stage" = rig ] || fail "$repo's $default_branch already holds the issue's change (fixture/greet.go or fixture_py/greet.py names world or strip): the issue would have no work"
    note "$repo's $default_branch already holds the issue's change: a full run here would have no work"
    ;;
  *) note "$repo's $default_branch is at $(timeout 60 gh api "repos/$repo/commits/$default_branch" --jq .sha); its fixture/greet.go and fixture_py/greet.py do not hold the issue's change" ;;
esac
mkdir -p "$state" "$work/xdg" "$work/tmux"
chmod 0700 "$state" "$work/xdg" "$work/tmux"
make_omp_home "$omp_home"
key_command=$(bash "$root/scripts/e2e/lib/install-key-file-model-route.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" --key-dir "$work/model-gateway-key" --key-file "$agent_key_file" --base-url "${model_base_url:-$anthropic_base_url}") ||
  fail "the Oh My Pi agents' model route could not be installed (the reason is above)"
note "the Oh My Pi agents' model route: keyed by $key_command from $agent_key_file, calling ${model_base_url:-$anthropic_base_url}, model $(jq -Rr 'select(test("^  default: ")) | sub("^  default: "; "")' "$profile_agent/config.yml" | head -n1)"
export XDG_STATE_HOME="$work/xdg"
export TMUX_TMPDIR="$work/tmux"
pass

begin rig
(umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/envoy-token" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header" &&
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/dispatch-token" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/dispatch-token")" >"$work/dispatch-auth-header" &&
  printf 'X-Dispatch-User: %s\n' "$proof_human_user" >"$work/dispatch-human-header" &&
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/operator-token" &&
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/postgres-password" &&
  head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/webhook-secret" &&
  mkdir -p "$work/app-key" && openssl genrsa 2048 2>/dev/null >"$work/app-key/dispatch-throwaway.pem")
chmod 0600 "$work"/*token "$work"/*-header "$work/postgres-password" "$work/webhook-secret"
[ -s "$work/app-key/dispatch-throwaway.pem" ] || fail "openssl wrote no throwaway App key"
(cd "$root/packages/daemon" && go build -o "$work/legion" ./cmd/legion)
(cd "$root/packages/envoy" && go build -o "$work/envoy-listener" ./cmd/listener && go build -o "$work/envoy-dispatch" ./cmd/dispatch &&
  go build -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets && go build -o "$work/githubrelay" ./internal/testnats/cmd/githubrelay)
built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$root" "$work/legion" "$work/envoy-listener" "$work/envoy-dispatch") || fail "lib/built-from.sh could not say what the run built"
while IFS= read -r line; do note "$line"; done <<<"$built"
printf '%s\n' "$built" >"$evidence/records/built-from.txt"
start_postgres
start_nats
note "Postgres: container $pg_container on 127.0.0.1:$port_pg; NATS: container $nats_container on $nats_host:$port_nats"
provision_fixture_buckets "$work/fixturebuckets" "nats://$nats_host:$port_nats"
dispatch_identity_start
start_listener
start_front
note "the GitHub front for Dispatch's App listens on 127.0.0.1:$port_front, reading $repo as $review_app_login"
start_dispatch
dispatch_human POST projects "$(jq -cn --arg key "$project" --arg name "Three-task proof $project" '{key:$key,name:$name}')" >/dev/null
dispatch_human PUT "projects/$project/default-repository" "$(jq -cn --arg repo "$repo" '{repo:$repo}')" >/dev/null
start_relay
note "the relay reads $repo for branches legion/$project-… and posts to the listener's /webhook/github"
(cd "$root" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
envoy_manifest=$(bash "$root/scripts/e2e/lib/install-plugin-profile.sh" --package pi-envoy --profile "$profile" --home "$omp_home" --dest "$work/pi-envoy")
manifest=$(bash "$root/scripts/e2e/lib/install-plugin-profile.sh" --package pi-legion --profile "$profile" --home "$omp_home" --dest "$work/pi-legion")
pin=$(<"$root/.omp-pin")
mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2
omp_exe=$(omp_program "$pin") || fail "the Oh My Pi the daemon would run for $pin is not one the kernel runs: $omp_exe"
pass

# P0: the listener's GitHub route takes a delivery signed with the run's secret and refuses one
# signed with any other, so every envelope the daemon reads from GitHub came through the relay and
# the route's own signature check.
begin relay-signature
sign_with() { python3 -c 'import hashlib, hmac, sys; print(hmac.new(open(sys.argv[1], "rb").read().rstrip(), sys.stdin.buffer.read(), hashlib.sha256).hexdigest())' "$1"; }
ping_body=$(jq -cn --arg repo "$repo" '{zen: "three-task relay check", hook_id: 0, repository: {full_name: $repo}}')
head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/wrong-secret"
right_sig=$(printf '%s' "$ping_body" | sign_with "$work/webhook-secret")
wrong_sig=$(printf '%s' "$ping_body" | sign_with "$work/wrong-secret")
rm -f "$work/wrong-secret"
post_ping() {
  curl -sS -o /dev/null -w '%{http_code}' --max-time 20 -X POST -H 'Content-Type: application/json' -H 'X-GitHub-Event: ping' \
    -H "X-GitHub-Delivery: $(python3 -c 'import uuid; print(uuid.uuid4())')" -H "X-Hub-Signature-256: sha256=$1" \
    --data "$ping_body" "http://127.0.0.1:$port_listener/webhook/github"
}
right_code=$(post_ping "$right_sig")
wrong_code=$(post_ping "$wrong_sig")
printf '%s right-secret ping answered %s; wrong-secret ping answered %s\n' "$(date -u +%FT%TZ)" "$right_code" "$wrong_code" >"$evidence/records/p0-relay-signature.txt"
[ "$right_code" = 200 ] || fail "a ping signed with the run's secret was answered $right_code, want 200"
[ "$wrong_code" = 401 ] || fail "a ping signed with another secret was answered $wrong_code, want 401 (the route's signature check)"
note "the listener answered a ping signed with the run's secret 200 and one signed with another secret 401"
pass
if [ "$stage" = rig ]; then
  ok=1
  echo "three-task e2e: rig stage PASS (THREE_TASK_STAGE=rig stops before any model runs)"
  exit 0
fi

begin daemon
start_daemon
note "project $project, profile $profile, plugins $(jq -r '.name + "@" + .version' "$envoy_manifest") and $(jq -r '.name + "@" + .version' "$manifest"), NATS/Dispatch/daemon/listener ports $port_nats/$port_dispatch/$port_daemon/$port_listener"
record state-at-boot "$work/legion" state --config "$work/legion.yaml"
set -m
pane_watcher </dev/null &
watcher_pid=$!
set +m
pass

# N1: a plan of two tasks that need nothing of each other and each merge, given by the control
# issue's own architect, is refused 409 PLAN_REFUSED by this daemon, and the control issue then holds
# no task. The answer is read from the architect's own session, where the legion tool's result holds
# the daemon's body.
begin control-plan-refusal
# The control issue is created with no label, its plan uploaded, and only then set todo with the
# label, so its architect starts with plan.md already in place.
control_issue=$(dispatch_human POST issues "$(jq -cn --arg project "$project" --arg title "$control_title" --arg spec "$(control_spec)" \
  '{project:$project,title:$title,spec:$spec,force:true}')" | jq -er .key)
dispatch_human POST "issues/$control_issue/artifacts" "$(jq -cn --arg content "$(control_plan)" '{name: "plan.md", content: $content}')" >"$evidence/records/control-plan-upload.json"
dispatch_human PATCH "issues/$control_issue" '{"status":"todo","labels_add":["legion"]}' >/dev/null
timeline "control issue $control_issue created with plan.md v1, then set todo with the legion label"
wait_for_architect "$control_issue"
# The needle is the daemon's own sentence of the two-sink refusal (plan.Supported's manySinks
# reason, packages/daemon/internal/plan/validate.go), which neither the control's text nor its plan
# holds, so only the daemon's answer, as the legion tool hands it to the session, matches it.
control_needle='tasks that no task needs (left, right), and this release allows only one such task.'
control_refused() { claim_session_text "$control_issue" architect 2>/dev/null | grep -qF "$control_needle"; }
control_verdict=UNKNOWN
if until_true 1200 "the control architect's register_plan to be answered with the daemon's two-sink refusal" control_refused; then
  control_verdict=ok
fi
timeline "control issue $control_issue: the refusal read: $control_verdict"
claim_session_text "$control_issue" architect >"$evidence/records/control-architect-session.jsonl" 2>/dev/null || true
grep -F "$control_needle" "$evidence/records/control-architect-session.jsonl" >"$evidence/records/control-refusal.jsonl" 2>/dev/null || true
record control-state "$work/legion" state --json --config "$work/legion.yaml"
record control-read dispatch_cli read --issue "$control_issue" --all-events
control_tasks=$(sed 1d "$evidence/records/control-state" | jq -c --arg k "$control_issue" '.issues[$k].tasks // [] | length') || control_tasks=unread
dispatch_human PATCH "issues/$control_issue" '{"status":"backlog"}' >/dev/null || note "could not move $control_issue to backlog"
timeline "control issue $control_issue: tasks held $control_tasks; moved to backlog"
note "P1 refusal: $control_verdict (the architect's session lines holding the daemon's refusal: $(grep -c . "$evidence/records/control-refusal.jsonl" || true); tasks of $control_issue in the daemon's state: $control_tasks)"
pass

begin issue
issue=$(dispatch_human POST issues "$(jq -cn --arg project "$project" --arg title "$three_task_title" --arg spec "$(three_task_spec)" \
  '{project:$project,title:$title,spec:$spec,priority:1,force:true}')" | jq -er .key)
timeline "issue $issue created, triage, no label"
record issue-created dispatch_cli read --issue "$issue"
dispatch_human PATCH "issues/$issue" '{"status":"todo","labels_add":["legion"]}' >/dev/null
timeline "issue $issue set todo with the legion label"
pass

begin watch
started=$(date +%s)
deadline=$((started + 5 * 3600))
last_sig=
last_pulls=
last_spend_at=0
last_pull_read=0
plan_seen=
both_running=
merged_pr=
while :; do
  now=$(date +%s)
  [ "$now" -lt "$deadline" ] || fail "$issue did not close within 5 hours of its start"
  [ ! -s "$evidence/pane-endpoint-violation.txt" ] || fail "ABORT: $(cat "$evidence/pane-endpoint-violation.txt")"
  kill -0 "$daemon_pid" 2>/dev/null || fail "the daemon exited; see $evidence/logs/daemon.log"
  if snapshot=$(daemon_state 2>/dev/null); then
    sig=$(issue_signature "$issue" "$snapshot")
    if [ "$sig" != "$last_sig" ]; then
      stamp=$(date -u +%Y%m%dT%H%M%S.%3NZ)
      printf '%s\n' "$snapshot" >"$evidence/state/$stamp.json"
      timeline "state $sig"
      last_sig=$sig
    fi
    ids=$(jq -c --arg k "$issue" '[(.issues[$k].tasks // [])[].id] | sort' <<<"$snapshot")
    if [ -z "$plan_seen" ] && [ "$ids" = '["check-both","go-empty-name","py-trim"]' ]; then
      plan_seen=1
      timeline "plan of three tasks recorded: $(jq -c --arg k "$issue" '[.issues[$k].tasks[] | {id, state, needs}]' <<<"$snapshot")"
    fi
    if [ -z "$plan_seen" ] && [ "$ids" != '[]' ] && [ "$ids" != null ]; then
      fail "the issue runs tasks $ids, not the plan's three: the architect's plan was not the first plan Legion held (a retry needs a fresh issue)"
    fi
    if [ -z "$both_running" ] && [ "$(jq -r --arg k "$issue" '[(.issues[$k].tasks // [])[] | select((.id == "go-empty-name" or .id == "py-trim") and .state == "running")] | length' <<<"$snapshot")" = 2 ]; then
      both_running=1
      timeline "go-empty-name and py-trim both running: $(jq -c --arg k "$issue" '[.issues[$k].tasks[] | select(.id != "check-both") | {id, state, branch, agent}]' <<<"$snapshot")"
      record both-running-claims "$work/legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token"
      record both-running-copies find "$state/workspaces/$repo" -maxdepth 2 \( -name .jj -o -name .git \) -prune -o -type d -print
    fi
  fi
  if [ $((now - last_pull_read)) -ge 60 ]; then
    last_pull_read=$now
    if pulls=$(run_pulls 2>/dev/null) && [ "$pulls" != "$last_pulls" ]; then
      timeline "pull requests $(jq -c '[.[] | {number, head, state, merged_at}]' <<<"$pulls")"
      last_pulls=$pulls
      merged_pr=$(jq -r --arg head "legion/$issue.check-both" '[.[] | select(.head == $head and .merged_at != null)][0].number // empty' <<<"$pulls")
    fi
    status=$(issue_status "$issue" 2>/dev/null) || status=unread
    if [ "$status" = "done" ]; then
      timeline "issue $issue done in Dispatch"
      break
    fi
  fi
  if [ $((now - last_spend_at)) -ge 120 ]; then
    last_spend_at=$now
    spent=$(spend_total)
    printf '%s %s\n' "$(date -u +%FT%TZ)" "$spent" >>"$evidence/records/spend.txt"
    if [ "$spent" != unread ] && awk -v s="$spent" -v c="$spend_cap" 'BEGIN { exit !(s > c) }'; then
      fail "the run's own sessions record \$$spent of model spend, past the cap of \$$spend_cap"
    fi
  fi
  sleep 10
done
note "merged pull request of check-both: ${merged_pr:-none read}"
pass

begin records
collect_records
issue_records_done=1
pass

# ---- the checks -------------------------------------------------------------------------------------
# Each prints ok, FAIL or UNKNOWN with what it read; an empty read is UNKNOWN, never ok.
verdicts=()
verdict() { verdicts+=("$1 $2"); printf '%s %s: %s\n' "$1" "$2" "$3" | tee -a "$evidence/records/checks.txt"; }
body() { sed 1d "$evidence/records/$1"; }
begin checks
# P1, read above.
verdict "$control_verdict" P1-refusal "control issue $control_issue; the architect's session lines holding the daemon's two-sink refusal: $(grep -c . "$evidence/records/control-refusal.jsonl" || true); tasks held: $control_tasks"
# P2 plan first: three tasks with check-both needing both inputs, steps tester reviewer, no planner.
tasks=$(body state-final | jq -c --arg k "$issue" '[(.issues[$k].tasks // [])[] | {id, needs}]' 2>/dev/null) || tasks=
planner=$(body steps | grep -c ' planner ' || true)
if [ -z "$tasks" ] || [ "$tasks" = '[]' ] || [ "$tasks" = null ]; then
  [ -n "$plan_seen" ] && verdict ok P2-plan-first "the plan's three tasks were recorded during the run (timeline); the final state holds none, planner runs: $planner" ||
    verdict UNKNOWN P2-plan-first "no task of $issue in the final state and none seen during the run"
elif [ -n "$plan_seen" ] && [ "$planner" = 0 ]; then
  verdict ok P2-plan-first "tasks $tasks; planner runs in steps: 0"
else
  verdict FAIL P2-plan-first "tasks $tasks; planner runs in steps: $planner"
fi
# P3 at one time: both implementer runs overlap in Dispatch's steps.
[ -n "$both_running" ] && verdict ok P3-one-time "one state sample held go-empty-name and py-trim running (timeline)" ||
  verdict FAIL P3-one-time "no state sample held both implementing tasks running"
# P5-P7 from GitHub.
c_pr=$(body pulls | jq -r --arg head "legion/$issue.check-both" '[.[] | select(.head == $head)][0].number // empty' 2>/dev/null) || c_pr=
if [ -z "$c_pr" ]; then
  verdict UNKNOWN P5-check-both-pr "no pull request from legion/$issue.check-both was read"
  verdict UNKNOWN P6-approval "no check-both pull request"
  verdict UNKNOWN P7-merge-and-closes "no check-both pull request"
else
  c_json=$(body "pr-$c_pr.json")
  c_author=$(jq -r '.author.login' <<<"$c_json")
  c_gate=$(jq -r '[.statusCheckRollup[] | select(.name == "gate")][0].conclusion // "none"' <<<"$c_json")
  c_head=$(jq -r .headRefOid <<<"$c_json")
  if [[ "$c_author" == *"${implement_app_login%\[bot\]}"* ]] && [ "$(jq -r .title <<<"$c_json")" = "$issue: check-both" ] && [ "$c_gate" = SUCCESS ]; then
    verdict ok P5-check-both-pr "#$c_pr by $c_author, titled $(jq -r .title <<<"$c_json"), base $(jq -r .baseRefName <<<"$c_json"), gate $c_gate"
  else
    verdict FAIL P5-check-both-pr "#$c_pr by $c_author, titled $(jq -r .title <<<"$c_json"), gate $c_gate"
  fi
  approved=$(body "pr-$c_pr-reviews.json" | jq -r --arg login "$review_app_login" --arg head "$c_head" '[.[] | select(.user == $login and .state == "APPROVED" and .commit_id == $head)] | length')
  [ "${approved:-0}" -ge 1 ] && verdict ok P6-approval "$review_app_login approved #$c_pr at its final head $c_head" ||
    verdict FAIL P6-approval "no APPROVED review by $review_app_login at #$c_pr's final head $c_head: $(body "pr-$c_pr-reviews.json" | tr -d '\n')"
  merged_by=$(jq -r '.mergedBy.login // "none"' <<<"$c_json")
  closes_ok=1
  close_notes=
  for n in $(body pulls | jq -r --arg head "legion/$issue.check-both" '.[] | select(.head != $head and (.head | startswith("legion/'"$issue"'"))) | .number'); do
    n_json=$(body "pr-$n.json")
    said=$(body "pr-$n-comments.json" | jq -r --arg want "Merged in #$c_pr." '[.[] | select(.body == $want)][0] | if . then "\(.user) at \(.created_at)" else "none" end')
    close_notes+="#$n $(jq -r .state <<<"$n_json") (comment: $said); "
    [ "$(jq -r .state <<<"$n_json")" = CLOSED ] && [ "$said" != none ] || closes_ok=
  done
  if [ "$(jq -r .state <<<"$c_json")" = MERGED ] && [[ "$merged_by" == *"${implement_app_login%\[bot\]}"* ]] && [ -n "$closes_ok" ] && [ -n "$close_notes" ]; then
    verdict ok P7-merge-and-closes "#$c_pr merged by $merged_by at $(jq -r .mergedAt <<<"$c_json"); $close_notes"
  else
    verdict FAIL P7-merge-and-closes "#$c_pr $(jq -r .state <<<"$c_json") by $merged_by; ${close_notes:-no implementing pull request read}"
  fi
fi
# P8 event path: the listener published stored envelopes from the relay's deliveries.
stored=$(grep -c 'result=stored' "$evidence/records/listener-github" || true)
reviews_relayed=$(jq -r 'select(.kind == "delivery" and .event == "pull_request_review" and .status == 200) | .delivery' "$evidence/logs/github-relay.jsonl" 2>/dev/null | wc -l)
merges_relayed=$(jq -r 'select(.kind == "delivery" and .event == "pull_request" and .action == "closed" and .status == 200) | .delivery' "$evidence/logs/github-relay.jsonl" 2>/dev/null | wc -l)
github_facts=$(body processed-github-events | grep -c . || true)
if [ "$stored" -gt 0 ] && [ "$reviews_relayed" -gt 0 ] && [ "$merges_relayed" -gt 0 ] && [ "$github_facts" -gt 0 ]; then
  verdict ok P8-event-path "listener stored $stored envelopes; relay delivered $reviews_relayed reviews and $merges_relayed closes with 200; the daemon processed $github_facts GitHub events"
elif [ "$stored" = 0 ] && [ "$github_facts" = 0 ]; then
  verdict UNKNOWN P8-event-path "no stored envelope and no processed GitHub event were read"
else
  verdict FAIL P8-event-path "listener stored $stored; relay reviews $reviews_relayed, closes $merges_relayed; daemon GitHub events $github_facts"
fi
# P9 close.
final_status=$(issue_status "$issue" 2>/dev/null) || final_status=unread
if [ "$final_status" = "done" ]; then
  verdict ok P9-close "Dispatch shows $issue done"
else
  verdict FAIL P9-close "Dispatch shows $issue $final_status"
fi
pass

failed=0
for v in "${verdicts[@]}"; do
  case "$v" in ok\ *) ;; *) failed=1 ;; esac
done
note "the run's own sessions recorded \$$(spend_total) of model spend"
if [ "$failed" = 0 ]; then
  ok=1
  echo "three-task e2e: PASS"
else
  echo "three-task e2e: FAIL (a check above is not ok)"
  exit 1
fi
