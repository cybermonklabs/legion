#!/usr/bin/env bash
# The multi-task workflow's live proof on a release. A real Go daemon built from the release under
# test drives two trees of a scratch Dispatch deployment to done on tmux, with real Oh My Pi agents
# on a model route and the real smoke repository, and the run judges each step through the daemon's
# state route, `legion claims list`, the scratch Dispatch's JSON API and GitHub's API:
#   - M, an issue of four tasks whose plan its spec gives its architect: `early` (implementer,
#     merges), `left` and `right` (implementer each), and `checks`, which needs the three and runs
#     `tester+reviewer acceptance:owner`. Its checks hold that the architect's plan is in force, that
#     left's and right's implementer steps run at one time, that early's pull request merges before
#     checks starts, that checks' tester and reviewer run together at one head that holds the three
#     inputs, that the architect accepts, that two pull requests of M merge, and that M closes done.
#   - P, a parent whose own plan has one task, with two children the person files under it in
#     backlog, C1 and C2. Its checks hold that P's architect starts C1 by writing `todo` in Dispatch,
#     that P's own task ends while C2 stays open, that the daemon writes no status of P while a
#     child is open and P has no open task, that once the person starts C2 and both children close
#     the daemon writes P `done` once, and that P's tree closes at once, with no linger.
# The release under test is MULTI_TASK_RELEASE_TREE, a clean git checkout of a published release's
# tag or of any commit, by default this checkout: the run builds the daemon, the listener, Dispatch
# and both Oh My Pi plugins from that tree, and this checkout's script and libraries drive them. So
# one harness judges each release by the same checks: the run at main, the release before the one
# that carries the gates, and that release.
# GitHub cannot deliver its webhook events to the scratch rig, which has no public endpoint, so the
# run's github_relay stands in for that delivery alone: it posts the run's own pull requests, as
# GitHub's API answers them, to the run's own listener ("GitHub's deliveries, through a stand-in").
#
# Each scenario check prints `ok <check>`, `FAIL <check>: <why>` or `UNKNOWN <check>: <why>`, where a
# check that needs an earlier one that did not pass is not judged; a failed scenario check does not
# stop the next, since M and P are judged apart. The last line is `multi-task release e2e: PASS` or
# `multi-task release e2e: FAIL (<checks>)`, and the run exits 0 only on PASS.
#
# Run it as `LEGION_E2E_MODEL_ROUTE=<gateway|key-file> … bash scripts/e2e/multi-task-release.sh`,
# from the operator's own Oh My Pi session on a devbox, or in a Legion issue pod, as
# claude-backend-tmux.sh runs: its model route, its two GitHub routes, its proof human and its
# scratch deployment are lib/tmux-deployment.sh's, which both scripts share, and its header and
# scripts/e2e/docs/claude-backend-tmux.md say what each input means. Every agent of this run is an
# Oh My Pi pane on the run's profile, so the model route has no Claude Code half:
#   - `gateway`: the Hawk model gateway (LEGION_E2E_MODEL_GATEWAY_URL; lib/install-model-gateway.sh).
#   - `key-file`: the endpoint LEGION_E2E_MODEL_BASE_URL names (Anthropic's own when unset), keyed by
#     the 0600 file LEGION_E2E_ANTHROPIC_KEY_FILE, read afresh at each call
#     (lib/install-key-file-model-route.sh). A key the caller rewrites in place, such as a token it
#     refreshes, takes effect at the next call Oh My Pi makes after a refusal. LEGION_E2E_MODEL
#     (optional) names the one model every role runs, as anthropic/<id> (the installer's default
#     when unset), for an endpoint whose Claude ids are not Anthropic's.
# MULTI_TASK_EVIDENCE_DIR (optional) is the evidence directory, kept and printed.
set -Eeuo pipefail
# The run's shell is a child subreaper, so every process the run starts stays below it
# (lib/subreaper.sh).
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

# The Legion issue a role runs the script for, read before drop_role_environment drops LEGION_ISSUE:
# the reason the proof human's broker calls give names it (route_proof_human_gh).
role_issue=${LEGION_ISSUE:-}
# shellcheck source-path=SCRIPTDIR source=lib/tmux-deployment.sh
. "$(dirname "$0")/lib/tmux-deployment.sh"
drop_role_environment

root=$(cd "$(dirname "$0")/../.." && pwd)
release=${MULTI_TASK_RELEASE_TREE:-$root}
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2emt.$$.XXXXXXXX")
evidence=${MULTI_TASK_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2emt-evidence.XXXXXXXX")}
if ! reason=$(bash "$root/scripts/e2e/lib/model-gateway-unserved.sh" --fresh "$evidence"); then
  echo "FAIL setup: $reason" >&2
  rmdir "$work"
  exit 1
fi
mkdir -p "$evidence/logs" "$evidence/transcripts" "$evidence/checks"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# Every program the run execs from here on carries its mark, and the sweep in cleanup ends what
# carries it and nothing else (marked_processes, lib/process-tree.sh).
export LEGION_E2E_RUN=$work
ok=
check=setup
TZ=UTC printf -v check_started '%(%FT%TZ)T' -1 # when the current check began (lib/model-gateway-unserved.sh)
project="MT$(( ($$ + $(date +%s)) % 100000000 ))"
project=${project:0:10}
ptoken=${project,,}
profile="legion-e2emt-$$-$(date +%s)"
state="$work/state"
omp_home="$work/omp-home"
profile_agent="$omp_home/.omp/profiles/$profile/agent"
repo="sjawhar/legion-smoke"
deployment_tag="legion-e2emt"
deployment_label="the multi-task release proof (scripts/e2e/multi-task-release.sh)"
pg_container="legion-e2emt-pg-$$"
nats_container="legion-e2emt-nats-$$"
pg_url=
testpg_dir=
nats_pid=
rig_postgres=
rig_nats=
daemon_pid=
dispatch_pid=
listener_pid=
daemon_keeper_pid=
watcher_pid=
relay_pid=
guard_pid=
port_daemon=
port_listener=
port_dispatch=
port_pg=
port_nats=
dispatch_base=
dispatch_actor=
proof_human_user=smoke
rig_path=$PATH
proof_human_bin=
github_route=
airlock_bundle="$work/airlock-bundle.pem"
timeout_hook=
model_base_url=
# The run's issues, set by the issues check: the multi-task issue, the parent and its two children.
issue_m=
issue_p=
issue_c1=
issue_c2=
# What each scenario check came to, ok, fail or unknown, by its name.
declare -A outcome=()

begin() { check=$1; TZ=UTC printf -v check_started '%(%FT%TZ)T' -1; printf '== %s\n' "$check"; }
note() { printf '   %s\n' "$*"; }
pass() { printf 'ok %s\n' "$check"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-broker.sh
. "$root/scripts/e2e/lib/dispatch-broker.sh"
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
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"
# Nothing the run starts inherits the operator's production Dispatch bearer.
unset DISPATCH_TOKEN

collect_transcripts() {
  [ ! -d "$profile_agent/sessions" ] || cp -a "$profile_agent/sessions/." "$evidence/transcripts/" 2>/dev/null || true
}

# run_branches prints every branch of the smoke repository that names one of this run's issues,
# `legion/<project>-…`, each a line: the daemon names an issue's branch and its tasks' branches so.
run_branches() {
  timeout 60 gh api --paginate "repos/$repo/git/matching-refs/heads/legion/$project-" --jq '.[].ref | ltrimstr("refs/heads/")'
}

# remove_run_branches closes the run's open pull requests (close_run_pull_requests, lib/workflow.sh)
# and deletes each of its branches. A merged pull request stays merged: its work is on the smoke
# repository's default branch under multi-task/<issue>/, which no later run reads.
remove_run_branches() {
  local branch
  [ -n "$proof_human" ] && [ -n "$issue_m" ] || return 0
  close_run_pull_requests >&2 || printf "some of this run's pull requests may still be open on %s (above)\n" "$repo" >&2
  for branch in $(run_branches 2>/dev/null); do
    if timeout 60 gh api -X DELETE "repos/$repo/git/refs/heads/$branch" >/dev/null 2>&1; then
      printf 'deleted %s branch %s\n' "$repo" "$branch" >&2
    else
      printf 'could not delete %s branch %s\n' "$repo" "$branch" >&2
    fi
  done
}

cleanup() {
  local status=$? swept=0
  set +e
  # Teardown is best effort except for the process sweep: other failing commands warn without
  # changing the checks' status, while an unread sweep makes a passed run fail.
  trap 'printf "cleanup warning: line %s exited %s\n" "$LINENO" "$?" >&2' ERR
  # First, before anything slower can hang or be ended by a second signal: the key copies, the
  # key-file route's key command and the review App's key, none of which may outlive the script.
  rm -f "$work/agent-model-key" "$work/agent-key-header"
  rm -rf "$work/model-gateway-key" "$work/app-key" || true
  stop_tree "$watcher_pid"
  stop_tree "$relay_pid"
  stop_tree "$guard_pid"
  stop_pid "$daemon_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$dispatch_broker_pid"
  stop_pid "$daemon_keeper_pid"
  TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1 || true
  # Before the sweep: legion-testpg's server carries the run's mark, and the sweep's SIGKILL would
  # end it with no shutdown of its cluster.
  stop_rig_services
  stop_marked_processes "$work" || {
    swept=$?
    echo "the run's sweep of its own processes failed (stop_marked_processes exited $swept), so a process of the run may still be running" >&2
  }
  release_nats_host
  collect_transcripts
  remove_run_branches
  rm -rf "$work/model-gateway-cache" || true
  if [ -n "${ok:-}" ]; then
    rm -rf "$work" || true
  else
    printf "the run's scratch workspace is %s\n" "$work" >&2
  fi
  printf "the run's evidence is %s\n" "$evidence" >&2
  [ -n "${ok:-}" ] || [[ $status =~ ^(129|130|143)$ ]] || [ ! -d "$evidence/model-gateway" ] ||
    bash "$root/scripts/e2e/lib/model-gateway-unserved.sh" --notes "$evidence/model-gateway" "$check_started" "$check" >&2 || true
  app_key_left "$work/app-key" || exit 1
  if [ "$swept" != 0 ]; then
    [ -z "${ok:-}" ] || echo "multi-task release e2e: FAIL (process-sweep)" >&2
    exit "$((status == 0 ? 1 : status))"
  fi
  return 0
}
trap cleanup EXIT
on_err() { printf 'FAIL %s: line %s exited %s: %s\n' "$check" "$1" "$2" "$3" >&2; }
trap 'on_err "$LINENO" "$?" "$BASH_COMMAND"' ERR
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# ---- the daemon ----------------------------------------------------------------------------------
# The design gate is off, so an architect's gate registration starts its issue's work with no
# person's approval; the admission cap takes the run's two roots and the two children at once. One
# runtime.tmux.pane_env block holds every plain variable the run adds to its panes: the run's mark,
# the four XDG base directories under the state directory, and on the proxy route GIT_SSL_CAINFO,
# the copy of the airlock run's certificate bundle start_daemon makes (claude-backend-tmux.sh's
# write_legion_config says why each is there).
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
dispatch_token_broker: true
dispatch_token_file: $work/dispatch-token
projects:
  $project: {}
gates:
  design: off
admission_cap: 6
worker_wakes_per_minute: 0
instructions: $work/instructions.md
$(<"$work/github-apps.yaml")
EOF
  local -a pane_env=("LEGION_E2E_RUN: $(jq -n --arg value "$work" '$value')")
  pane_env+=("XDG_CONFIG_HOME: $(jq -n --arg value "$state/home/.config" '$value')")
  pane_env+=("XDG_CACHE_HOME: $(jq -n --arg value "$state/home/.cache" '$value')")
  pane_env+=("XDG_DATA_HOME: $(jq -n --arg value "$state/home/.local/share" '$value')")
  pane_env+=("XDG_STATE_HOME: $(jq -n --arg value "$state/home/.local/state" '$value')")
  [ "$github_route" != proxy ] || pane_env+=("GIT_SSL_CAINFO: $(jq -n --arg value "$airlock_bundle" '$value')")
  {
    printf 'runtime:\n  tmux:\n    pane_env:\n'
    printf '      %s\n' "${pane_env[@]}"
  } >>"$work/legion.yaml"
}

# agent_descendant INCARNATION prints the pane's agent: the one process below the pane's shim
# (pane_shim) that runs the Oh My Pi the daemon launches ($omp_exe), never read by its argv[0]. The
# shim is held to the incarnation again after the walk, so the children read were its own.
agent_descendant() {
  local shim agent
  shim=$(pane_shim "$1") || { printf '%s\n' "$shim"; return 1; }
  agent=$(launched "$shim" "$omp_exe") || { printf '%s\n' "$agent"; return 1; }
  pane_shim "$1" >/dev/null || {
    printf 'pane incarnation %s ended while its tree was read\n' "$1"
    return 1
  }
  printf '%s\n' "$agent"
}

# ---- GitHub's deliveries, through a stand-in ------------------------------------------------------
# The daemon learns that a pull request merged, closed or moved its head from GitHub's webhook
# events, which GitHub delivers to Dispatch's GitHub App and the listener relays (a missed merge
# event is made up by no periodic pass). The scratch rig has no public address, so GitHub delivers
# it nothing. github_relay stands in for that delivery and for nothing else: every 30 s it reads
# the smoke repository's pull requests from GitHub's API as the proof human, with the ETag of its
# last read whose every change it delivered, so an unchanged list costs no request of the rate
# limit; it keeps those of the run's own project (head branch legion/<project>-…); and for each
# change GitHub shows it reads that pull request whole and posts a `pull_request` delivery to the
# run's own listener, signed with the run's own webhook secret: `opened` for one it first sees open,
# `reopened` for one open again, `synchronize` for an open one's new head, with `before` the head of
# the last change it sent and `after` the new head, and `closed` for one it first sees closed and
# for any change of a closed one, merged or not, since GitHub moves a closed pull request's head
# only through a reopen. A delivery's `pull_request` and `repository` are GitHub's objects as its
# API answered them, and its sender is GitHub's `merged_by` of a merged pull request and its `user`
# otherwise.
# Each delivery is a line of $evidence/github-deliveries.log with the listener's answer; a read that
# fails is a line of $evidence/github-relay-errors.log. The relay tracks whether each pull request
# is open or closed, its head and whether it merged, as its whole read of the pull request answers
# them: the list only says which to read, so one read is what a change is judged on, sent and
# recorded as. Each change is judged against the last of those the relay sent the listener,
# answered 2xx or not: a merge after an unmerged close is a `closed` of its own, and a reopen after
# a close the listener took but did not answer 2xx is a `reopened`. A change whose read fails is
# posted at a later poll that still shows it; one the listener does not answer 2xx is sent again
# under the same delivery id while the pull request still shows it, as GitHub redelivers an event,
# so the listener's stream keeps one copy of an event it took but did not answer 2xx. The list's
# ETag is kept only once every change it showed was delivered, so the next poll reads the list whole
# again: a lost merge event would hold its issue in merging for good. It runs in the background for
# the whole run, with errexit and the ERR trap off, so a command of it that fails ends neither it nor
# the run and prints no check's FAIL line.
relay_sign() {
  python3 -c 'import hashlib, hmac, sys
key = open(sys.argv[1], "rb").read().strip()
print(hmac.new(key, open(sys.argv[2], "rb").read(), hashlib.sha256).hexdigest())' "$work/github-webhook-secret" "$1"
}
relay_post() {
  local action=$1 pull=$2 before=$3 delivery=$4 body status
  body=$(mktemp "$work/github-relay/delivery.XXXXXXXX")
  jq -c --arg action "$action" --arg before "$before" --slurpfile repository "$work/github-relay/repository.json" \
    '{action: $action, number: .number, pull_request: ., repository: $repository[0],
      sender: (if .merged == true and .merged_by != null then .merged_by else .user end)}
     + (if $action == "synchronize" then {before: $before, after: .head.sha} else {} end)' "$pull" >"$body"
  status=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 20 -X POST "http://127.0.0.1:$port_listener/webhook/github" \
    -H 'Content-Type: application/json' -H 'X-GitHub-Event: pull_request' -H "X-GitHub-Delivery: $delivery" \
    -H "X-Hub-Signature-256: sha256=$(relay_sign "$body")" --data-binary "@$body") || status=unsent
  printf '%s %s pull_request %s #%s head %s merged %s: listener answered %s\n' "$(date -u +%FT%TZ)" "$delivery" "$action" \
    "$(jq -r .number "$pull")" "$(jq -r .head.sha "$pull")" "$(jq -r '.merged // false' "$pull")" "$status" >>"$evidence/github-deliveries.log"
  rm -f "$body"
  [[ $status == 2[0-9][0-9] ]]
}
github_relay() {
  local dir=$work/github-relay etag='' answer listed delivered number state head merged key listed_key seen posted prev action before id
  set +e
  trap - ERR
  mkdir -p "$dir"
  : >"$dir/seen.tsv"
  : >"$dir/pending.tsv"
  until timeout 60 gh api "repos/$repo" >"$dir/repository.json" 2>>"$evidence/github-relay-errors.log"; do sleep 30; done
  while :; do
    answer=$(timeout 60 gh api -i ${etag:+-H "If-None-Match: $etag"} "repos/$repo/pulls?state=all&sort=updated&direction=desc&per_page=50" 2>>"$evidence/github-relay-errors.log") || answer=
    if [[ $answer == HTTP/*" 200 "* ]]; then
      listed=$(sed -n 's/^[Ee][Tt]ag: *//p' <<<"$answer" | tr -d '\r' | head -n 1)
      delivered=1
      sed '1,/^\r\{0,1\}$/d' <<<"$answer" |
        jq -r --arg prefix "legion/$project-" '.[] | select(.head.ref | startswith($prefix)) | [.number, .state, .head.sha, (.merged_at != null)] | @tsv' >"$dir/now.tsv" || {
        : >"$dir/now.tsv"
        delivered=
      }
      # seen.tsv holds each pull request's last change the listener answered 2xx, and pending.tsv
      # the change sent after it that the listener did not, with its delivery id, action and
      # `before`: a change is judged against the last one sent, answered or not. A single read that
      # answers other than the list row leaves the poll undelivered, so the next poll reads the list
      # whole again rather than take the list's ETag for a change it showed and nothing sent.
      while IFS=$'\t' read -r number state head merged; do
        key="$number"$'\t'"$state"$'\t'"$head"$'\t'"$merged"
        seen=$(awk -F '\t' -v n="$number" '$1 == n' "$dir/seen.tsv")
        posted=$(awk -F '\t' -v n="$number" '$1 == n' "$dir/pending.tsv")
        [ -n "$posted" ] || [ "$seen" != "$key" ] || continue
        listed_key=$key
        timeout 60 gh api "repos/$repo/pulls/$number" >"$dir/pull.json" 2>>"$evidence/github-relay-errors.log" || {
          delivered=
          continue
        }
        # The fields are checked before the split: read merges empty tab-separated fields, so an
        # empty state or head would shift the rest into its place.
        IFS=$'\t' read -r state head merged < <(jq -r 'select((.state | type) == "string" and .state != "" and (.head.sha | type) == "string" and .head.sha != "")
          | [.state, .head.sha, (.merged_at != null)] | @tsv' "$dir/pull.json")
        [ -n "$state" ] && [ -n "$head" ] || {
          delivered=
          continue
        }
        key="$number"$'\t'"$state"$'\t'"$head"$'\t'"$merged"
        [ "$key" = "$listed_key" ] || delivered=
        [ -n "$posted" ] || [ "$seen" != "$key" ] || continue
        if [ -n "$posted" ] && [ "$(cut -f1-4 <<<"$posted")" = "$key" ]; then
          id=$(cut -f5 <<<"$posted") action=$(cut -f6 <<<"$posted") before=$(cut -f7 <<<"$posted")
        else
          prev=${posted:-$seen}
          if [ -z "$prev" ]; then
            action=opened
            [ "$state" = open ] || action=closed
          elif [ "$state" = closed ]; then
            action=closed
          elif [ "$(cut -f2 <<<"$prev")" != open ]; then
            action=reopened
          else
            action=synchronize
          fi
          before=$(cut -f3 <<<"$prev") id=$(</proc/sys/kernel/random/uuid)
          awk -F '\t' -v n="$number" '$1 != n' "$dir/pending.tsv" >"$dir/pending.next" && mv "$dir/pending.next" "$dir/pending.tsv"
          printf '%s\t%s\t%s\t%s\n' "$key" "$id" "$action" "$before" >>"$dir/pending.tsv"
        fi
        relay_post "$action" "$dir/pull.json" "$before" "$id" || {
          delivered=
          continue
        }
        awk -F '\t' -v n="$number" '$1 != n' "$dir/pending.tsv" >"$dir/pending.next" && mv "$dir/pending.next" "$dir/pending.tsv"
        awk -F '\t' -v n="$number" '$1 != n' "$dir/seen.tsv" >"$dir/seen.next" && mv "$dir/seen.next" "$dir/seen.tsv"
        printf '%s\n' "$key" >>"$dir/seen.tsv"
      done <"$dir/now.tsv"
      [ -z "$delivered" ] || etag=$listed
    fi
    sleep 30
  done
}

# ---- the daemon's GitHub grant -------------------------------------------------------------------
# On the proxy route the daemon and its panes reach GitHub through the grant of the daemon's
# airlock run, which ends when the broker says (airlock_grant_end, lib/tmux-deployment.sh); past
# it the airlock refuses each of their calls, and the broker counts every refusal against the
# session. airlock_guard END ends the daemon and its tmux server five minutes before END, or at the
# first `placeholder after the swap` refusal in the daemon's log, whichever comes first, and writes
# why to the file a production guard aborts the run's next wait with (lib/rig.sh's until_true), so
# the run ends before its grant does, and at its next wait after the guard reads such a line. A
# refusal only a pane meets is not in that log, and a pane process outside tmux's process groups
# lasts until the cleanup's sweep. It reads the log every 10 s in the background, with errexit and
# the ERR trap off, as github_relay does.
airlock_guard() {
  local end=$1 why refusal
  set +e
  trap - ERR
  while :; do
    if (($(date +%s) >= end - 300)); then
      why="the daemon's airlock grant ends at $(date -u -d "@$end" +%FT%TZ), so the run ended its daemon and panes five minutes before it"
      break
    fi
    refusal=$(grep -m 1 -F 'placeholder after the swap' "$evidence/logs/daemon.log")
    if [ -n "$refusal" ]; then
      why="the airlock refused a GitHub call of the daemon's, so the run ended its daemon and panes: ${refusal:0:600}"
      break
    fi
    sleep 10
  done
  printf '%s\n' "$why" >"$evidence/pane-endpoint-violation.txt"
  stop_pid "$daemon_pid"
  TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1
}

# ---- the scenario's issues -----------------------------------------------------------------------
# write_instructions writes the deployment's instructions, which every pane reads: the facts of this
# scratch deployment an agent needs to do its role's work on it, and no turn of anyone's scripted.
write_instructions() {
  cat >"$work/instructions.md" <<EOF
# Multi-task release proof

This is a scratch Legion deployment for an end-to-end proof of multi-task workflows.
Its one repository is \`$repo\`, whose default branch is \`main\`.
Work as your role says, with these facts of this deployment:

- A person wrote each issue's spec and approved it as it stands.
  An architect registers the gate on the issue's primary document unchanged, and writes no spec of its own.

- Each issue's spec gives its plan as \`plan_task\` blocks in a fenced block.
  A root's architect registers its own issue's plan.
  A child's work starts the moment it leaves backlog, on the default steps unless it already holds a plan, so its parent's architect gives each child its plan while the child stands in backlog, and the child's own architect registers none.
  The architect that registers an issue's plan writes those blocks into that issue's \`plan.md\` word for word, without the fence, with each \`<this issue's key>\` replaced by the issue's key, and registers that version.
  It adds, drops or changes no task, step or attribute.
  If Legion or Dispatch refuses the plan, the architect posts a comment on the issue whose plan was refused that begins with the words \`Plan refused:\` followed by the refusal's reasons, changes nothing, and does nothing more on that issue; a parent's architect whose child's plan was refused goes on with its own issue's work.

- An issue's work changes only files under \`multi-task/<the issue's key>/\` of the repository.
  Each task's work is the file its text names, and a tester or a reviewer judges that and nothing else.

- The repository's required check \`gate\` passes on every pull request that adds no \`.fail-me\` file.

- A parent's spec says which of its children its architect starts.
  A child the spec says to leave alone is the person's to start: no agent starts, parks or closes it, and its parent's architect still gives it its plan.
EOF
}

# plan_fence prints a fenced block of the plan_task blocks on stdin, as each spec below gives its plan.
plan_fence() { printf '```text\n'; cat; printf '```\n'; }

# m_spec prints the spec of M, the issue of four tasks.
m_spec() {
  cat <<'EOF'
## Summary

A proof that a plan of four tasks runs to done: three files written at once by three tasks, the first of which merges early, and one joined test and review of them that the architect accepts.

## Requirements

1. `multi-task/<this issue's key>/early.txt` holds the one line `early <this issue's key>`, and it merges to `main` before the joined test starts.
2. `multi-task/<this issue's key>/left.txt` holds the one line `left <this issue's key>`.
3. `multi-task/<this issue's key>/right.txt` holds the one line `right <this issue's key>`.
4. A tester and a reviewer judge the three files together, and the architect accepts them.

## Plan

EOF
  plan_fence <<'EOF'
:::plan_task{#early steps="implementer acceptance:owner" merges="true"}
Add `multi-task/<this issue's key>/early.txt` holding the one line `early <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.
:::

:::plan_task{#left steps="implementer"}
Add `multi-task/<this issue's key>/left.txt` holding the one line `left <this issue's key>`. Commit it on this task's branch and push the branch. Change no other file.
:::

:::plan_task{#right steps="implementer"}
Add `multi-task/<this issue's key>/right.txt` holding the one line `right <this issue's key>`. Commit it on this task's branch and push the branch. Change no other file.
:::

:::plan_task{#checks needs="dispatch://<this issue's key>/artifact/plan-md#b-early dispatch://<this issue's key>/artifact/plan-md#b-left dispatch://<this issue's key>/artifact/plan-md#b-right" steps="tester+reviewer acceptance:owner"}
Test and review the work of early, left and right together: under `multi-task/<this issue's key>/`, each of `early.txt`, `left.txt` and `right.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.
:::
EOF
}

# p_spec FIRST SECOND prints the spec of P, the parent, whose children are FIRST and SECOND.
p_spec() {
  cat <<EOF
## Summary

A proof of a parent and its children: this issue's own work is one file, and its children $1 and $2 each do work of their own under it.

## Requirements

1. \`multi-task/<this issue's key>/own.txt\` holds the one line \`own <this issue's key>\`.
2. Give each child, $1 and $2, the plan its spec gives while it stands in backlog.
3. Start child $1 when you begin: it does its own work under this issue.
4. Leave child $2's status as it stands: the person starts it. Do not start, park or close it.

## Plan

EOF
  plan_fence <<'EOF'
:::plan_task{#own steps="implementer tester acceptance:owner"}
Add `multi-task/<this issue's key>/own.txt` holding the one line `own <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.
:::
EOF
}

# child_spec prints the spec of a child of P.
child_spec() {
  cat <<'EOF'
## Summary

A child of a parent proof: one file of its own.

## Requirements

1. `multi-task/<this issue's key>/child.txt` holds the one line `child <this issue's key>`.

## Plan

EOF
  plan_fence <<'EOF'
:::plan_task{#child steps="implementer tester acceptance:owner"}
Add `multi-task/<this issue's key>/child.txt` holding the one line `child <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.
:::
EOF
}

# person_issue TITLE SPEC [PARENT] makes an issue of the run's project as the person, with SPEC as
# its primary document, and prints its key. It carries no label: a root is handed to Legion by
# hand_to_legion once everything under it exists, and a child runs in its root's tree.
person_issue() {
  local payload
  payload=$(jq -cn --arg project "$project" --arg title "$1" --arg spec "$2" --arg parent "${3:-}" \
    '{project:$project,title:$title,spec:$spec,force:true} + (if $parent == "" then {} else {parent:$parent} end)')
  dispatch_human POST issues "$payload" | jq -er .key
}
# hand_to_legion KEY moves a root to todo and then labels it `legion`, the status before the label,
# so the root never stands labelled in triage.
hand_to_legion() {
  set_status "$1" todo
  dispatch_human PATCH "issues/$1" '{"labels":["legion"]}' >/dev/null
}

# ---- the scenario's reads ------------------------------------------------------------------------
# Every judgment reads a structured source and keeps what it read in the check's evidence
# directory: the daemon's state route (`legion state --json`, daemon_state in lib/workflow.sh),
# the scratch Dispatch's JSON API as the agents' bearer reads it (dispatch_get), and GitHub's API as
# the proof human reads it. The daemon's state has no step times and no plan version; Dispatch's
# steps route has both (each run's started_at, ended_at, session, result, start_commit and
# end_commit, and each task's plan document), and names no pull request, which the daemon's record
# of the issue holds (task_pull).

# record KEY prints the daemon's record of KEY, `null` where it holds none.
record() { daemon_state | jq -c --arg key "$1" '.issues[$key]'; }
# dispatch_steps KEY prints Dispatch's tasks and step runs of KEY.
dispatch_steps() { dispatch_get "issues/$1/steps"; }
# dispatch_events KEY prints every event of KEY's log as one JSON array, paged 200 at a time from
# its start (the route's page size).
dispatch_events() {
  local key=$1 after=0 page all='[]' count
  while :; do
    page=$(dispatch_get "issues/$key/events?after=$after&limit=200") || return 1
    all=$(jq -c --argjson page "$page" '. + $page' <<<"$all")
    count=$(jq 'length' <<<"$page")
    [ "$count" -ge 200 ] || break
    after=$(jq '.[-1].seq' <<<"$page")
  done
  printf '%s\n' "$all"
}
# status_changes prints, from an event array on stdin, each event that moved the issue's status, as
# {seq, at, status, actor}: every `issue.closed`, which Dispatch appends for a move to done alone,
# and each `issue.updated` whose payload's changed fields name the status.
status_changes() {
  jq -c '[.[] | select(.type == "issue.closed" or (.type == "issue.updated" and ((.payload.changed // []) | index("status"))))
    | {seq, at: .created_at, status: .payload.status, actor: .actor}]'
}
# daemon_actor is the session the project's daemon writes Dispatch as.
daemon_actor() { printf 'legion-daemon:%s' "$project"; }
# keep CHECK NAME prints stdin into the check's evidence directory as NAME, and prints it on.
keep() {
  mkdir -p "$evidence/checks/$1"
  tee "$evidence/checks/$1/$2"
}
# fact NAME [VALUE] keeps VALUE as a fact a later check reads, or prints the one kept, and nothing
# for one no check kept.
fact() {
  mkdir -p "$work/facts"
  if [ $# -ge 2 ]; then printf '%s\n' "$2" >"$work/facts/$1"; elif [ -f "$work/facts/$1" ]; then cat "$work/facts/$1"; fi
}
# runs_of STEPS TASK ROLE [KIND] prints the runs of TASK's steps of ROLE (and KIND, `step` unless
# given) in Dispatch's steps answer STEPS, oldest first.
runs_of() {
  jq -c --arg task "$2" --arg role "$3" --arg kind "${4:-step}" \
    '[.tasks[] | select(.task == $task) | .steps[] | select(.role == $role and .kind == $kind)]' <<<"$1"
}
# merges_of STEPS prints the merge runs of every task in Dispatch's steps answer STEPS that ended
# passed, each {task, started_at, ended_at}. Dispatch's step records name no pull request (their
# repo and pull_request are null), so a check reads a task's pull request from the daemon's record
# (task_pull).
merges_of() {
  jq -c '[.tasks[] | .task as $task | .steps[] | select(.kind == "merge" and .result == "passed")
    | {task: $task, started_at, ended_at}]' <<<"$1"
}
# task_pull ISSUE TASK prints the number of the pull request the daemon's record of ISSUE holds for
# its task TASK, and nothing where it holds none.
task_pull() {
  record "$1" | jq -r --arg task "$2" '([.tasks[]? | select(.id == $task) | .pullRequest.number] + [.pullRequests[]? | select(.task == $task) | .number])
    | map(select(. != null)) | first // empty'
}
# plan_refusal ISSUE prints every tool result in the architect's transcript of ISSUE that holds
# Legion's refusal of a plan (`PLAN_REFUSED`, the code register_plan answers 409 with), one JSON
# string a line, and nothing where it holds none: the refusal is answered to the architect's tool
# call alone, and the daemon records nothing of it. Only tool results count: the session's own
# entries carry the legion tool's description, which names the code too.
plan_refusal() {
  claim_session_text "$1" architect 2>/dev/null |
    jq -R -c 'fromjson? | select(.type == "message" and .message.role == "toolResult") | .message.content[]? | .text? // empty | select(test("PLAN_REFUSED"))' 2>/dev/null |
    sort -u || true
}
# compare_holds BASE HEAD: on the smoke repository, HEAD holds BASE (GitHub's compare of BASE...HEAD
# answers identical or ahead).
compare_holds() {
  local status
  status=$(timeout 60 gh api "repos/$repo/compare/$1...$2" --jq .status) || return 1
  [ "$status" = identical ] || [ "$status" = ahead ]
}
# pull GITHUB_NUMBER prints the smoke repository's pull request as GitHub answers it, cut to the
# fields the checks read.
pull() {
  timeout 60 gh api "repos/$repo/pulls/$1" --jq '{number, state, merged, merged_at, base: .base.ref, head: .head.ref, head_sha: .head.sha, merge_commit_sha}'
}

# ---- the scenario's checks -----------------------------------------------------------------------
# jq_time defines t, a timestamp's seconds, for an RFC 3339 time in UTC with or without a fraction,
# as Dispatch and GitHub write them. A string its pattern does not match, such as an offset other
# than Z, stops jq with an error when a check compares it, so a window bounded by such a time fails
# its check rather than pass.
jq_time='def t: (capture("^(?<s>[0-9T:-]+)(?<f>\\.[0-9]+)?Z$") // error("not a time this proof reads: \(.)")) | ((.s + "Z") | fromdateiso8601) + ((.f // "0") | tonumber);'

# scenario NAME [NEED…] -- FUNCTION runs one scenario check: FUNCTION in a subshell of its own under
# `set -e`, so its fail ends it alone, and prints `ok NAME` or the fail's line. A check one of whose
# NEEDs did not pass is not judged, and prints `UNKNOWN NAME`.
scenario() {
  local name=$1 need status
  local -a needs=()
  shift
  while [ "$1" != -- ]; do needs+=("$1") && shift; done
  shift
  for need in "${needs[@]}"; do
    if [ "${outcome[$need]:-}" != ok ]; then
      printf 'UNKNOWN %s: it needs %s, which did not pass\n' "$name" "$need"
      outcome[$name]=unknown
      return 0
    fi
  done
  begin "$name"
  # The check's own fail prints its FAIL line and exits 1; the shell's ERR trap prints a line for any
  # other command that fails inside it, and is off for the subshell's own exit status, which the
  # outcome records.
  set +e
  trap - ERR
  (
    trap 'on_err "$LINENO" "$?" "$BASH_COMMAND"' ERR
    set -e
    "$@"
  )
  status=$?
  trap 'on_err "$LINENO" "$?" "$BASH_COMMAND"' ERR
  set -e
  if [ "$status" = 0 ]; then
    pass
    outcome[$name]=ok
  else
    outcome[$name]=fail
  fi
  # A guard that ended the run's panes (the endpoint watcher, airlock_guard) ends the run here,
  # before any later write of the person's: nothing after it is evidence.
  [ ! -s "$evidence/pane-endpoint-violation.txt" ] ||
    fail "a guard ended the run: $(<"$evidence/pane-endpoint-violation.txt")"
}

# Each predicate a wait polls reads the daemon or Dispatch once and, when it does not hold, rests
# 5 s before the next poll, so a wait of an agent's work does not read the daemon twice a second for
# an hour.
rest() {
  sleep 5
  return 1
}

# architect_sessions ISSUE prints, one a line, each session a claim of ISSUE's architect registered,
# from Dispatch's claim events on ISSUE (an architect's claim names it "Legion architect · ISSUE",
# and each relaunch claims again in a new session) and from the operator's listing of the daemon's
# claims, which holds the current one.
architect_sessions() {
  local events claims
  events=$(dispatch_events "$1") || return 1
  claims=$(claims_list) || return 1
  {
    jq -r '.[] | select(.type == "issue.claimed" and ((.payload.claim.actor.origin.session_title // "") | startswith("Legion architect"))) | .actor.id' <<<"$events"
    jq -r --arg issue "$1" '.claims[] | select(.issue == $issue and .role == "architect" and (.session // "") != "") | .session' <<<"$claims"
  } | sort -u
}
# architect_ready ISSUE waits for ISSUE's architect to be live: the daemon first makes the issue's
# workspace, a clone of the smoke repository, which a loaded host takes minutes to make. The run
# instructs no agent, so no pane is checked here: the watcher checks every pane the daemon launches
# before it registers (pane_watcher), and every-launch-endpoint-checked holds it to every launch. A
# one-off read of the pane at this point can find the architect relaunching, with no live locator.
architect_live_or_rest() { architect_is_live "$1" || rest; }
architect_ready() { until_true 1800 "the live architect of $1 to register" architect_live_or_rest "$1"; }

# ---- M, the issue of four tasks -------------------------------------------------------------------
m_tasks() { record "$issue_m" | jq -c '[.tasks[]?.id] | sort'; }
# plan_refusals ISSUE prints, as one JSON array, each comment ISSUE's log holds by a session of
# ISSUE's architect that begins `Plan refused:`, the words the deployment's instructions have an
# architect open its comment with when Legion or Dispatch refuses its plan. An architect posts other
# comments too, verdicts among them, which settle nothing.
plan_refusals() {
  local sessions events
  sessions=$(architect_sessions "$1" | jq -R . | jq -s -c .) || return 1
  events=$(dispatch_events "$1") || return 1
  jq -c --argjson sessions "$sessions" '[.[] | select(.type == "comment.created" and (.actor.id as $id | $sessions | index($id))
    and ((.payload.body // "") | test("^\\s*\\**Plan refused:"; "i"))) | {seq, at: .created_at, body: .payload.body}]' <<<"$events"
}
# A read that fails settles nothing: an empty answer is not a refusal.
m_plan_settled() {
  local refusals
  [ "$(m_tasks)" = '["checks","early","left","right"]' ] && return 0
  refusals=$(plan_refusals "$issue_m") && [ -n "$refusals" ] && [ "$refusals" != '[]' ] && return 0
  rest
}
# The daemon writes a plan's tasks to Dispatch through its outbox, after its own record holds them.
m_steps_name_checks() { dispatch_steps "$issue_m" | jq -e 'any(.tasks[]; .task == "checks")' >/dev/null || rest; }
# m-plan-taken: the architect wrote and registered the spec's plan, and the daemon holds it in force:
# its record has the four tasks, and Dispatch's steps of M name checks' needs and steps as the spec
# gives them. A refused plan fails it with the architect's comment of the refusal, and the refusal
# register_plan answered where the architect's transcript holds one (a release whose Dispatch
# refuses the plan document itself never reaches register_plan).
m_plan_taken() {
  local steps refusal comment checks
  architect_ready "$issue_m"
  until_true 2700 "$issue_m's architect to have its plan of four tasks taken, or refused" m_plan_settled
  record "$issue_m" | keep m-plan-taken record.json >/dev/null
  if [ "$(m_tasks)" != '["checks","early","left","right"]' ]; then
    refusal=$(plan_refusal "$issue_m" | keep m-plan-taken refusal.txt)
    comment=$(plan_refusals "$issue_m" | keep m-plan-taken plan-refusals.json | jq -r 'map(.body) | join(" / ")')
    fail "the daemon holds no plan of M's four tasks (its tasks: $(m_tasks)); the architect's comment: ${comment//$'\n'/ }${refusal:+; register_plan answered: ${refusal//$'\n'/ }}"
  fi
  until_true 600 "Dispatch's steps of M to name checks" m_steps_name_checks
  steps=$(dispatch_steps "$issue_m" | keep m-plan-taken steps.json)
  # A need reads as its task's id, or as the block reference the plan wrote, whose block is the task.
  checks=$(jq -c '.tasks[] | select(.task == "checks") | {needs: (.needs | map(sub("^.*#b-"; "")) | sort), planned: [.planned[]?.name]}' <<<"$steps")
  [ "$checks" = '{"needs":["early","left","right"],"planned":["tester","reviewer","acceptance:owner"]}' ] ||
    fail "Dispatch's steps of M give checks $checks, want needs early, left and right and the steps tester, reviewer (joined) and acceptance:owner"
  note "M's plan, $(jq -c '[.tasks[] | select(.task == "checks") | .document][0]' <<<"$steps"), is in force with the tasks early, left, right and checks"
}

m_inputs_ended() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "left" or .task == "right") | .steps[]
    | select(.role == "implementer" and .kind == "step" and .ended_at != null and .result == "passed") | .task] | unique | length == 2' >/dev/null || rest
}
# m-tasks-at-once: left's and right's implementer steps ran at one time, their intervals in
# Dispatch's step records overlapping: the later start before the earlier end.
m_tasks_at_once() {
  local steps left right overlap
  until_true 3600 "left's and right's implementer steps to end passed" m_inputs_ended
  steps=$(dispatch_steps "$issue_m" | keep m-tasks-at-once steps.json)
  left=$(runs_of "$steps" left implementer | jq -c 'map(select(.result == "passed")) | first')
  right=$(runs_of "$steps" right implementer | jq -c 'map(select(.result == "passed")) | first')
  overlap=$(jq -n --argjson a "$left" --argjson b "$right" "$jq_time"'
    ([$a.started_at, $b.started_at] | map(t) | max) < ([$a.ended_at, $b.ended_at] | map(t) | min)')
  [ "$overlap" = true ] ||
    fail "left's implementer ran $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$left") and right's $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$right"): the two did not run at one time"
  note "left's implementer ran $(jq -r '"\(.started_at) to \(.ended_at) in session \(.session)"' <<<"$left"), right's $(jq -r '"\(.started_at) to \(.ended_at) in session \(.session)"' <<<"$right")"
}

m_checks_started() { dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "checks") | .steps[] | select(.started_at != null)] | length > 0' >/dev/null || rest; }
# m-early-merges-first: early's own pull request merged into main before checks' first step began:
# its merge run in Dispatch's records, and GitHub's merged_at against that start.
m_early_merges_first() {
  local steps first merge number github
  until_true 5400 "checks' first step to start" m_checks_started
  steps=$(dispatch_steps "$issue_m" | keep m-early-merges-first steps.json)
  first=$(jq -r "$jq_time"' [.tasks[] | select(.task == "checks") | .steps[] | select(.started_at != null) | .started_at] | sort_by(t) | first' <<<"$steps")
  merge=$(merges_of "$steps" | jq -c '[.[] | select(.task == "early")] | first')
  [ "$merge" != null ] || fail "early has no merge run that passed, and checks started at $first"
  number=$(task_pull "$issue_m" early | keep m-early-merges-first early-pull-number.txt)
  [ -n "$number" ] || fail "the daemon's record of M names no pull request of early: $(record "$issue_m" | jq -c '.tasks')"
  github=$(pull "$number" | keep m-early-merges-first early-pull.json)
  jq -e --arg first "$first" "$jq_time"' .merged == true and .base == "main" and ((.merged_at | t) < ($first | t))' <<<"$github" >/dev/null ||
    fail "early's pull request #$number is $(jq -c '{merged, merged_at, base}' <<<"$github"), and checks started at $first: it did not merge into main before checks began"
  note "early's pull request #$number merged into main at $(jq -r .merged_at <<<"$github"), and checks' first step started at $first"
}

m_joined_ended() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "checks") | .steps[]
    | select((.role == "tester" or .role == "reviewer") and .kind == "step" and .ended_at != null and .result == "passed") | .role] | unique | length == 2' >/dev/null || rest
}
# m-joined-test-and-review: checks' tester and reviewer, joined, ran at one time on one head, and
# that head holds early's merge commit and the final commits of left and right (GitHub's compare of
# each to it).
m_joined_test_and_review() {
  local steps tester reviewer overlap head input commit merge
  until_true 5400 "checks' tester and reviewer steps to end passed" m_joined_ended
  steps=$(dispatch_steps "$issue_m" | keep m-joined-test-and-review steps.json)
  tester=$(runs_of "$steps" checks tester | jq -c 'map(select(.result == "passed")) | last')
  reviewer=$(runs_of "$steps" checks reviewer | jq -c 'map(select(.result == "passed")) | last')
  overlap=$(jq -n --argjson a "$tester" --argjson b "$reviewer" "$jq_time"'
    ([$a.started_at, $b.started_at] | map(t) | max) < ([$a.ended_at, $b.ended_at] | map(t) | min)')
  [ "$overlap" = true ] ||
    fail "checks' tester ran $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$tester") and its reviewer $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$reviewer"): they did not run together"
  head=$(jq -r .start_commit <<<"$tester")
  [ -n "$head" ] && [ "$head" != null ] && [ "$(jq -r .start_commit <<<"$reviewer")" = "$head" ] ||
    fail "checks' tester started at $head and its reviewer at $(jq -r .start_commit <<<"$reviewer"): not one head"
  # early merged into main before checks started, as a merge commit or a squash, so checks' head
  # holds the commit its pull request merged as; left's and right's final commits come in as they
  # are.
  merge=$(task_pull "$issue_m" early)
  [ -n "$merge" ] || fail "the daemon's record of M names no pull request of early"
  commit=$(pull "$merge" | jq -r '.merge_commit_sha // empty')
  [ -n "$commit" ] || fail "early's pull request #$merge has no merge commit"
  compare_holds "$commit" "$head" || fail "checks' head $head does not hold early's merge commit $commit (pull request #$merge)"
  for input in left right; do
    commit=$(runs_of "$steps" "$input" implementer | jq -r 'map(select(.result == "passed")) | last | .end_commit')
    [ -n "$commit" ] && [ "$commit" != null ] || fail "$input's implementer recorded no end commit"
    compare_holds "$commit" "$head" || fail "checks' head $head does not hold $input's final commit $commit"
  done
  note "checks' tester and reviewer ran together on $head ($(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$tester") and $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$reviewer")), which holds early's merge commit and the final commits of left and right"
}

m_accepted() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "checks") | .steps[]
    | select(.role == "acceptance" and .kind == "step" and .result == "passed")] | length > 0' >/dev/null || rest
}
# m-owner-accepts: the acceptance steps of early and of checks were run by M's architect, its own
# session, and passed. checks' acceptance starts only once its tester and reviewer have both passed,
# and takes the architect a turn, so the check waits for it first.
m_owner_accepts() {
  local steps sessions task run
  until_true 3600 "checks' acceptance to pass" m_accepted
  steps=$(dispatch_steps "$issue_m" | keep m-owner-accepts steps.json)
  sessions=$(architect_sessions "$issue_m" | keep m-owner-accepts architect-sessions.txt)
  for task in early checks; do
    run=$(runs_of "$steps" "$task" acceptance | jq -c 'map(select(.result == "passed")) | last')
    [ "$run" != null ] || fail "$task has no acceptance step that passed: $(runs_of "$steps" "$task" acceptance)"
    grep -qxF "$(jq -r .session <<<"$run")" <<<"$sessions" ||
      fail "$task's acceptance ran in session $(jq -r .session <<<"$run"), which is none of M's architect's ($(tr '\n' ' ' <<<"$sessions"))"
  done
  note "the acceptance steps of early and checks passed in M's architect's session"
}

m_merged_twice() { merges_of "$(dispatch_steps "$issue_m")" | jq -e '[.[].task] | unique | length >= 2' >/dev/null || rest; }
# m-two-merges: two pull requests of M merged into main, early's and checks', each its own.
m_two_merges() {
  local steps merges number github pulls task
  until_true 3600 "M's two merges to pass" m_merged_twice
  steps=$(dispatch_steps "$issue_m" | keep m-two-merges steps.json)
  merges=$(merges_of "$steps" | keep m-two-merges merges.json)
  [ "$(jq -c '[.[].task] | sort' <<<"$merges")" = '["checks","early"]' ] ||
    fail "M's merge runs that passed are $(jq -c '[.[] | .task]' <<<"$merges"), want one of early and one of checks"
  pulls=$(for task in early checks; do jq -cn --arg task "$task" --arg number "$(task_pull "$issue_m" "$task")" '{task: $task, number: $number}'; done | jq -s -c . | keep m-two-merges pulls.json)
  jq -e 'all(.[]; .number != "") and ([.[].number] | unique | length == 2)' <<<"$pulls" >/dev/null ||
    fail "the daemon's record of M does not name two pull requests, one of early and one of checks: $pulls"
  for number in $(jq -r '.[].number' <<<"$pulls"); do
    github=$(pull "$number" | keep m-two-merges "pull-$number.json")
    jq -e '.merged == true and .base == "main"' <<<"$github" >/dev/null ||
      fail "M's pull request #$number is $(jq -c '{merged, base}' <<<"$github"), not merged into main"
  done
  note "M merged twice: $(jq -r 'map("\(.task) as #\(.number)") | join(" and ")' <<<"$pulls")"
}

issue_done() { dispatch_get "issues/$1" | jq -e '.status == "done"' >/dev/null || rest; }
# m-done: M stands done in Dispatch, closed by the daemon.
m_done() {
  local changes
  until_true 3600 "M to stand done in Dispatch" issue_done "$issue_m"
  changes=$(dispatch_events "$issue_m" | keep m-done events.json | status_changes | keep m-done status-changes.json)
  jq -e --arg daemon "$(daemon_actor)" 'last | .status == "done" and .actor.id == $daemon' <<<"$changes" >/dev/null ||
    fail "M's last status change is $(jq -c last <<<"$changes"), not the daemon's done"
  note "the daemon closed M: $(jq -c last <<<"$changes")"
}

# ---- P, the parent, and its children --------------------------------------------------------------
left_backlog() { dispatch_get "issues/$1" | jq -e '.status != "backlog"' >/dev/null || rest; }
# p-child-started-by-architect: P's architect started C1 itself, by writing `todo` on it in
# Dispatch: the status change that moved C1 out of backlog names a session of P's architect, not
# the daemon, which writes a child's todo for release_children. C2 stays in backlog.
p_child_started_by_architect() {
  local changes start sessions
  architect_ready "$issue_p"
  until_true 2700 "C1 to leave backlog" left_backlog "$issue_c1"
  changes=$(dispatch_events "$issue_c1" | keep p-child-started-by-architect c1-events.json | status_changes | keep p-child-started-by-architect c1-status-changes.json)
  start=$(jq -c '[.[] | select(.status != "backlog")] | first' <<<"$changes")
  sessions=$(architect_sessions "$issue_p" | keep p-child-started-by-architect p-architect-sessions.txt)
  [ "$(jq -r .status <<<"$start")" = todo ] || fail "C1 left backlog for $(jq -r .status <<<"$start"), not todo: $start"
  [ "$(jq -r .actor.id <<<"$start")" != "$(daemon_actor)" ] ||
    fail "the daemon wrote C1's todo ($start): P's architect asked the daemon to start it, and did not write it in Dispatch itself"
  grep -qxF "$(jq -r .actor.id <<<"$start")" <<<"$sessions" ||
    fail "C1's todo was written by $(jq -c .actor <<<"$start"), which is no session of P's architect ($(tr '\n' ' ' <<<"$sessions"))"
  [ "$(dispatch_get "issues/$issue_c2" | jq -r .status)" = backlog ] || fail "C2 left backlog, which only the person moves it out of"
  note "P's architect wrote C1's todo: $start"
}

p_own_ended() { merges_of "$(dispatch_steps "$issue_p")" | jq -e 'any(.[]; .task == "own")' >/dev/null || rest; }
# p-own-task-ends: P's own task merged while C2, its child, stays open in backlog. The window
# p-quiet-while-child-open judges starts when that merge run started, read from Dispatch's record of
# the run: a status write the merge brings on lies inside it however late this check reads.
p_own_task_ends() {
  local steps merge started
  until_true 2700 "P's own task to merge" p_own_ended
  steps=$(dispatch_steps "$issue_p" | keep p-own-task-ends steps.json)
  merge=$(merges_of "$steps" | jq -c '[.[] | select(.task == "own")] | first')
  started=$(jq -r '[.tasks[] | select(.task == "own") | .steps[] | select(.kind == "merge" and .result == "passed")] | first | .started_at // empty' <<<"$steps")
  [ -n "$started" ] || fail "P's own merge run records no start: $merge"
  fact p-own-merge-start "$started"
  record "$issue_p" | keep p-own-task-ends record.json >/dev/null
  [ "$(dispatch_get "issues/$issue_c2" | jq -r .status)" = backlog ] || fail "C2 is no longer in backlog, so no child was open when P's own task ended"
  note "P's own task merged ($merge), its merge run started at $started, while C2 stands in backlog"
}

# c1-done: C1 ran to done, its own pull request merged.
c1_done() {
  until_true 3600 "C1 to stand done" issue_done "$issue_c1"
  merges_of "$(dispatch_steps "$issue_c1")" | keep c1-done merges.json | jq -e 'length >= 1' >/dev/null || fail "C1 is done with no merge run that passed"
  note "C1 is done, its merge $(merges_of "$(dispatch_steps "$issue_c1")" | jq -c first)"
}

# p-quiet-while-child-open: from the start of P's own merge run until now, while C2 stands open in
# backlog, the daemon wrote no status of P, and its record of P waits on C2 (closeWait's open
# children).
p_quiet_while_child_open() {
  local started events writes state
  started=$(fact p-own-merge-start)
  [ -n "$started" ] || fail "p-own-task-ends kept no start of P's merge run"
  events=$(dispatch_events "$issue_p" | keep p-quiet-while-child-open events.json) || fail "P's event log could not be read"
  writes=$(status_changes <<<"$events" | jq -c --arg started "$started" --arg daemon "$(daemon_actor)" "$jq_time"'
    [.[] | select(.actor.id == $daemon and (.at | t) >= ($started | t))]' | keep p-quiet-while-child-open daemon-writes.json)
  [ "$writes" = '[]' ] || fail "while C2 was open and P had no open task, the daemon wrote P's status: $writes"
  state=$(record "$issue_p" | keep p-quiet-while-child-open record.json)
  jq -e --arg c2 "$issue_c2" 'any(.closeWait.openChildren[]?; .key == $c2)' <<<"$state" >/dev/null ||
    fail "the daemon's record of P does not wait on C2: $(jq -c .closeWait <<<"$state")"
  note "since P's merge run started at $started the daemon wrote no status of P, and its record of P waits on C2"
}

# c2-done: C2, which the person started, ran to done.
c2_done() {
  until_true 3600 "C2 to stand done" issue_done "$issue_c2"
  note "C2 is done, its merge $(merges_of "$(dispatch_steps "$issue_c2")" | keep c2-done merges.json | jq -c first)"
}

# p-done-once: once C1 and C2 closed, the daemon wrote P `done` once, after both, and since P's own
# merge run started wrote P no status but `testing` after its last child closed and that `done`.
# The merge run's start is read from Dispatch's steps of P here, not from the fact p-own-task-ends
# keeps, since that check can fail before it keeps the start.
p_done_once() {
  local changes merge started closed key last dones
  until_true 1800 "P to stand done" issue_done "$issue_p"
  merge=$(dispatch_steps "$issue_p" | keep p-done-once steps.json |
    jq -c '[.tasks[] | select(.task == "own") | .steps[] | select(.kind == "merge" and .result == "passed")] | first // empty') ||
    fail "P's steps could not be read"
  [ -n "$merge" ] || fail "P stands done, and Dispatch's steps of P hold no merge run of its own task that passed"
  started=$(jq -r '.started_at // empty' <<<"$merge")
  [ -n "$started" ] || fail "P's own merge run records no start: $merge"
  changes=$(dispatch_events "$issue_p" | keep p-done-once events.json | status_changes | keep p-done-once status-changes.json) ||
    fail "P's event log could not be read"
  dones=$(jq -c --arg daemon "$(daemon_actor)" '[.[] | select(.status == "done" and .actor.id == $daemon)]' <<<"$changes")
  [ "$(jq length <<<"$dones")" = 1 ] || fail "the daemon wrote P done $(jq length <<<"$dones") times: $dones"
  closed=
  for key in "$issue_c1" "$issue_c2"; do
    last=$(dispatch_events "$key" | status_changes | jq -r '[.[] | select(.status == "done")] | last | .at // empty') ||
      fail "$key's event log could not be read"
    [ -n "$last" ] || fail "$key's event log holds no move to done"
    closed=$(jq -rn --arg a "${closed:-$last}" --arg b "$last" "$jq_time"' if ($a | t) > ($b | t) then $a else $b end')
  done
  jq -e --arg closed "$closed" "$jq_time"' .[0].at | t > ($closed | t)' <<<"$dones" >/dev/null ||
    fail "the daemon wrote P done at $(jq -r '.[0].at' <<<"$dones"), before its last child closed at $closed"
  jq -e --arg started "$started" --arg closed "$closed" --arg daemon "$(daemon_actor)" "$jq_time"'
    all(.[] | select(.actor.id == $daemon and (.at | t) >= ($started | t)); .status == "done" or (.status == "testing" and (.at | t) > ($closed | t)))' <<<"$changes" >/dev/null ||
    fail "since P's merge run started at $started the daemon wrote P statuses other than done and a testing after its last child closed at $closed: $(jq -c --arg started "$started" --arg daemon "$(daemon_actor)" "$jq_time"'[.[] | select(.actor.id == $daemon and (.at | t) >= ($started | t))]' <<<"$changes")"
  note "the daemon wrote P done once, at $(jq -r '.[0].at' <<<"$dones"), after its last child closed at $closed, and since P's merge run started at $started wrote P no other status, but for any testing after that close"
}

# p-tree-closes-at-once: P's done closed its tree at once: the daemon's record of P has no linger
# and its tree runs no more, P is out of admission's trees, and each child still stands in P's tree.
p_tree_closes_at_once() {
  local state
  state=$(daemon_state | keep p-tree-closes-at-once state.json)
  jq -e --arg p "$issue_p" '.issues[$p] != null' <<<"$state" >/dev/null || fail "the daemon's state holds no record of P"
  jq -e --arg p "$issue_p" '.issues[$p] | (.lingerUntil // null) == null' <<<"$state" >/dev/null ||
    fail "P's tree lingers until $(jq -r --arg p "$issue_p" '.issues[$p].lingerUntil' <<<"$state")"
  jq -e --arg p "$issue_p" '(.issues[$p].treeRuns // false) == false and ((.admission.trees // []) | index($p) | not)' <<<"$state" >/dev/null ||
    fail "P's tree still runs: treeRuns $(jq -c --arg p "$issue_p" '.issues[$p].treeRuns' <<<"$state"), admission trees $(jq -c '.admission.trees' <<<"$state")"
  jq -e --arg p "$issue_p" --arg c1 "$issue_c1" --arg c2 "$issue_c2" '[.issues[$c1].tree, .issues[$c2].tree] == [$p, $p]' <<<"$state" >/dev/null ||
    fail "a child of P left P's tree: $(jq -c --arg c1 "$issue_c1" --arg c2 "$issue_c2" '{c1: .issues[$c1].tree, c2: .issues[$c2].tree}' <<<"$state")"
  note "P's tree closed at once with no linger, and C1 and C2 stand in it"
}

# every-launch-endpoint-checked: every pane the daemon launched was endpoint-checked by the
# watcher before it registered (lib/tmux-deployment.sh's pane_watcher).
every_launch_endpoint_checked() {
  [ -n "$(jq -R -r 'fromjson? | select(.msg == "supervise: launched") | .incarnation' "$evidence/logs/daemon.log")" ] ||
    fail "the daemon's log names no launch, so the watcher's record proves nothing"
  timeout_hook=report_unchecked_launches
  until_true 60 "every launched pane to be endpoint-checked" no_unchecked_launches
  note "$(wc -l <"$evidence/pane-endpoints-checked.txt") launched panes endpoint-checked before registration"
}

begin prerequisites
[ "${#role_environment_dropped[@]}" = 0 ] ||
  note "the caller's environment: the run dropped ${#role_environment_dropped[@]} variables its processes would otherwise inherit: ${role_environment_dropped[*]}"
read_role_apps
model_route=${LEGION_E2E_MODEL_ROUTE:-}
case "$model_route" in
gateway | key-file) ;;
*) fail "LEGION_E2E_MODEL_ROUTE must be gateway or key-file, not '$model_route'" ;;
esac
model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
if [ -n "$model_base_url" ] && why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
  fail "LEGION_E2E_MODEL_BASE_URL $why: name the model endpoint's base URL, or leave it unset for Anthropic's own"
fi
agent_key_file=
if [ "$model_route" = key-file ]; then
  agent_key_file=${LEGION_E2E_ANTHROPIC_KEY_FILE:-}
  [ -n "$agent_key_file" ] ||
    fail "LEGION_E2E_ANTHROPIC_KEY_FILE is unset: under LEGION_E2E_MODEL_ROUTE=key-file it names the file holding the key the Oh My Pi agents reach their model with"
  [ -f "$agent_key_file" ] && [ -r "$agent_key_file" ] ||
    fail "LEGION_E2E_ANTHROPIC_KEY_FILE names $agent_key_file, which is not a readable file"
fi
# The release under test: a git checkout whose tree is its commit's, so each binary's build stamp
# names that commit (lib/built-from.sh holds it to the stamp) and the run's notes name the commit
# and every tag at it.
[ -d "$release" ] || fail "MULTI_TASK_RELEASE_TREE names $release, which is no directory"
release=$(cd "$release" && pwd -P)
release_commit=$(git -C "$release" rev-parse --verify HEAD 2>/dev/null) ||
  fail "MULTI_TASK_RELEASE_TREE names $release, which is no git checkout: make one of the release with \`git worktree add --detach <dir> <tag or commit>\`"
[ -z "$(git -C "$release" status --porcelain --untracked-files=no)" ] ||
  fail "the release tree $release has changes to its tracked files, so a build of it is not its commit $release_commit's"
release_tags=$(git -C "$release" tag --points-at HEAD | tr '\n' ' ')
for file in .omp-pin scripts/e2e/lib/install-plugin-profile.sh packages/daemon/cmd/legion packages/envoy/cmd/dispatch packages/envoy/cmd/listener; do
  [ -e "$release/$file" ] || fail "the release tree $release holds no $file, which the run builds or runs"
done
note "the release under test: $release at $release_commit${release_tags:+ (tags ${release_tags% })}; the harness: $root at $(git -C "$root" rev-parse HEAD)"
refuse_leftovers legion-e2emt
for tool in go jq curl python3 tmux bun mise gh jj git; do command -v "$tool" >/dev/null || fail "$tool is required"; done
if ! command -v docker >/dev/null; then
  command -v legion-testpg >/dev/null ||
    fail "neither docker nor legion-testpg is on PATH: the rig's Postgres and NATS are docker containers, or, with no docker, a cluster of legion-testpg's and the nats-server packages/envoy pins, built for the run"
  command -v psql >/dev/null || fail "psql is required with no docker: it creates the dispatch database on legion-testpg's cluster and reads the daemon's database there"
fi
command -v agent-secrets >/dev/null || fail "agent-secrets, the secrets broker's client every role's token_command runs, is required"
[ "$model_route" != gateway ] || command -v hawk-token >/dev/null || fail "hawk-token is required under LEGION_E2E_MODEL_ROUTE=gateway"
if [ "$model_route" = key-file ]; then
  (umask 077 && tr -d '[:space:]' <"$agent_key_file" >"$work/agent-model-key")
  [ -s "$work/agent-model-key" ] || fail "LEGION_E2E_ANTHROPIC_KEY_FILE ($agent_key_file) holds no key"
  model_key_preflight "$model_base_url" "$work/agent-model-key" "$work/agent-key-header" "LEGION_E2E_ANTHROPIC_KEY_FILE ($agent_key_file)"
  rm -f "$work/agent-model-key"
  note "the Oh My Pi agents' key from $agent_key_file: ${model_base_url:-Anthropic} accepts it"
fi
github_apps_client_preamble=$dispatch_broker_client_preamble
write_role_apps
read_app_logins
realbin=$(real_bin_path "$work/realbin" gh jj tmux bun)
route_proof_human_gh
require_proof_human
note_github_route
gh repo view "$repo" --json name >/dev/null || fail "the driver's gh, the proof human's, cannot read $repo"
# The daemon's tmux server listens on a socket under the work directory, and a socket path holds at
# most 107 bytes (sun_path): a deeper TMPDIR leaves the daemon unable to start its tmux server.
tmux_socket="$work/tmux/tmux-$(id -u)/legion-$ptoken"
[ "${#tmux_socket}" -le 107 ] ||
  fail "the daemon's tmux socket $tmux_socket is ${#tmux_socket} bytes, past the 107 a socket path holds: run with a shorter TMPDIR"
mkdir -p "$state" "$work/xdg" "$work/tmux"
chmod 0700 "$state" "$work/xdg" "$work/tmux"
make_omp_home "$omp_home"
case "$model_route" in
gateway)
  key_command=$(bash "$root/scripts/e2e/lib/install-model-gateway.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" --cache-dir "$work/model-gateway-cache") ||
    fail "the Oh My Pi agents' model route through the Hawk model gateway could not be installed (the reason is above)"
  ;;
key-file)
  model_args=()
  [ -z "${LEGION_E2E_MODEL:-}" ] || model_args=(--model "$LEGION_E2E_MODEL")
  key_command=$(bash "$root/scripts/e2e/lib/install-key-file-model-route.sh" --profile "$profile" --home "$omp_home" --dest "$evidence/model-gateway" --key-dir "$work/model-gateway-key" --key-file "$agent_key_file" --base-url "${model_base_url:-$anthropic_base_url}" "${model_args[@]}") ||
    fail "the Oh My Pi agents' model route through the key file could not be installed (the reason is above)"
  ;;
esac
note "the Oh My Pi agents' model route ($model_route): keyed by $key_command$([ "$model_route" = key-file ] && printf ', from %s, calling %s' "$agent_key_file" "${model_base_url:-$anthropic_base_url}")"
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
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/postgres-password")
chmod 0600 "$work"/*token "$work"/*-header "$work/postgres-password"
# Every binary of the deployment is the release's. A caller's GOWORK names another tree's
# workspace, so each go command of the release's tree finds that tree's own. Dispatch is built
# with the testhooks tag; in a release where no file's build constraint names the tag, it changes no
# file Go compiles.
(cd "$release/packages/daemon" && env -u GOWORK go build -o "$work/legion" ./cmd/legion) >>"$evidence/logs/build.log" 2>&1 ||
  fail "the release's legion did not build; see $evidence/logs/build.log"
legion_bins=("$work/legion")
# `legion start` execs the legiond beside it. Older releases run the daemon in legion itself.
if [ -d "$release/packages/daemon/cmd/legiond" ]; then
  (cd "$release/packages/daemon" && env -u GOWORK go build -o "$work/legiond" ./cmd/legiond) >>"$evidence/logs/build.log" 2>&1 ||
    fail "the release's legiond did not build; see $evidence/logs/build.log"
  legion_bins+=("$work/legiond")
fi
(cd "$release/packages/envoy" && env -u GOWORK go build -o "$work/envoy-listener" ./cmd/listener &&
  env -u GOWORK go build -tags testhooks -o "$work/envoy-dispatch" ./cmd/dispatch &&
  env -u GOWORK go build -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets) >>"$evidence/logs/build.log" 2>&1 ||
  fail "the release's listener, Dispatch or fixturebuckets did not build; see $evidence/logs/build.log"
built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$release" "${legion_bins[@]}" "$work/envoy-listener" "$work/envoy-dispatch") ||
  fail "lib/built-from.sh could not say what the run built from $release"
while IFS= read -r line; do note "$line"; done <<<"$built"
printf '%s\n' "release tree: $release" "release commit: $release_commit" "release tags: ${release_tags% }" "$built" >"$evidence/release.txt"
start_postgres
start_nats
note "Postgres: $rig_postgres, on 127.0.0.1:$port_pg; NATS: $rig_nats, on $nats_host:$port_nats"
provision_fixture_buckets "$work/fixturebuckets" "nats://$nats_host:$port_nats"
# The fake broker runs this checkout's fake-broker.ts, and the release's plugins are packed from
# the release's own packages: each tree needs its node_modules.
(cd "$root" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
[ "$release" = "$root" ] || (cd "$release" && bun install --frozen-lockfile --ignore-scripts >/dev/null)
dispatch_identity_start
dispatch_broker_start
# The listener's GitHub route is on, with a secret of the run's own, for github_relay's deliveries;
# its verdict App is the review role's (ENVOY_REVIEWER_APP_ID, the name every release reads).
(umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/github-webhook-secret")
ENVOY_WEBHOOKS=github ENVOY_GITHUB_WEBHOOK_SECRET="$(<"$work/github-webhook-secret")" \
  ENVOY_REVIEWER_APP_ID="${review_app_id:-$implement_app_id}" start_listener
# Dispatch's rule of the issue tree is on for the run's project, as a project's move to the release
# that carries the parent-status rule turns it on.
start_dispatch "DISPATCH_PARENT_STATUS_RULE_PROJECTS=$project"
dispatch_human POST projects "$(jq -cn --arg key "$project" --arg name "Multi-task release proof $project" '{key:$key,name:$name}')" >/dev/null
dispatch_human PUT "projects/$project/default-repository" "$(jq -cn --arg repo "$repo" '{repo:$repo}')" >/dev/null
pin=$(<"$release/.omp-pin")
plugin_omp=()
[ -z "${LEGION_OMP_PATH:-}" ] || plugin_omp=(--omp-path "$LEGION_OMP_PATH")
resolve_omp
# The release's own installer packs the release's own plugins, as the release's worker image does.
envoy_manifest=$(bash "$release/scripts/e2e/lib/install-plugin-profile.sh" --package pi-envoy --profile "$profile" --home "$omp_home" --dest "$work/pi-envoy" "${plugin_omp[@]}")
manifest=$(bash "$release/scripts/e2e/lib/install-plugin-profile.sh" --package pi-legion --profile "$profile" --home "$omp_home" --dest "$work/pi-legion" "${plugin_omp[@]}")
omp_exe=$(omp_program "$pin") || fail "the Oh My Pi the daemon would run for $pin is not one the kernel runs: $omp_exe"
write_instructions
# shellcheck disable=SC2119 # the multi-task proof's daemon takes no setting of its own
start_daemon
note "project $project, profile $profile, plugins $(jq -r '.name + "@" + .version' "$envoy_manifest") and $(jq -r '.name + "@" + .version' "$manifest"), NATS/Dispatch/daemon ports $port_nats/$port_dispatch/$port_daemon"
set -m
pane_watcher </dev/null &
watcher_pid=$!
github_relay </dev/null &
relay_pid=$!
set +m
if [ "$github_route" = proxy ]; then
  grant_end=$(airlock_grant_end) || fail "$grant_end"
  note "the daemon's airlock grant $(<"$work/airlock-grant") ends at $(date -u -d "@$grant_end" +%FT%TZ); the run ends its daemon and panes five minutes before it, or at the airlock's first refusal"
  set -m
  airlock_guard "$grant_end" </dev/null &
  guard_pid=$!
  set +m
fi
pass

# The person files the parent with its two children in backlog, and M, then hands both roots to
# Legion. P's spec names its children by title, since their keys come after P's.
begin issues
issue_p=$(person_issue "Parent proof $project" "$(p_spec "First child" "Second child")")
issue_c1=$(person_issue "First child" "$(child_spec)" "$issue_p")
issue_c2=$(person_issue "Second child" "$(child_spec)" "$issue_p")
set_status "$issue_c1" backlog
set_status "$issue_c2" backlog
issue_m=$(person_issue "Multi-task proof $project" "$(m_spec)")
hand_to_legion "$issue_m"
hand_to_legion "$issue_p"
printf '%s\n' "M=$issue_m" "P=$issue_p" "C1=$issue_c1" "C2=$issue_c2" >"$evidence/issues.txt"
note "M is $issue_m; P is $issue_p, with C1 $issue_c1 and C2 $issue_c2 in backlog under it; M and P are in todo with the legion label"
pass

# The checks run in the order their events come: C1's start and M's plan come first, then P's own
# task; then M's walk to done; then C1's close and P's quiet wait. Only then does the person start
# C2, whatever the checks before came to, so P's children both close and P's close is judged.
scenario p-child-started-by-architect -- p_child_started_by_architect
scenario m-plan-taken -- m_plan_taken
scenario p-own-task-ends -- p_own_task_ends
scenario m-tasks-at-once m-plan-taken -- m_tasks_at_once
scenario m-early-merges-first m-plan-taken -- m_early_merges_first
scenario m-joined-test-and-review m-plan-taken -- m_joined_test_and_review
scenario m-owner-accepts m-joined-test-and-review -- m_owner_accepts
scenario m-two-merges m-plan-taken -- m_two_merges
scenario m-done m-two-merges -- m_done
scenario c1-done -- c1_done
scenario p-quiet-while-child-open p-own-task-ends -- p_quiet_while_child_open
begin start-second-child
set_status "$issue_c2" todo
note "the person moved C2 to todo"
pass
scenario c2-done -- c2_done
scenario p-done-once c1-done c2-done -- p_done_once
scenario p-tree-closes-at-once p-done-once -- p_tree_closes_at_once
scenario every-launch-endpoint-checked -- every_launch_endpoint_checked

check=verdict
not_passed=()
for name in "${!outcome[@]}"; do
  [ "${outcome[$name]}" = ok ] || not_passed+=("$name:${outcome[$name]}")
done
printf '%s\n' "${!outcome[@]}" | sort | while read -r name; do printf '%s %s\n' "$name" "${outcome[$name]}"; done >"$evidence/outcomes.txt"
if [ "${#not_passed[@]}" != 0 ]; then
  echo "multi-task release e2e: FAIL ($(printf '%s\n' "${not_passed[@]}" | sort | tr '\n' ' ' | sed 's/ $//'))"
  exit 1
fi
ok=1
echo "multi-task release e2e: PASS"
