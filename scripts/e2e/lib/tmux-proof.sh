# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read
# The run a live proof on tmux makes around its own scenario: the checks of its prerequisites and
# its rig, the daemon's legion.yaml, the GitHub delivery stand-in and the airlock guard, the
# person's issues, the reads its checks judge, the `scenario` runner and the verdict, which
# multi-task-release.sh and workflow-production.sh share. Every agent of such a proof is an Oh My Pi
# pane. Sourced, never run, after lib/tmux-deployment.sh and the caller's own settings; it defines
# functions, initializes the rig's variables, sources the libraries the rig runs on and sets the
# run's traps, and checks and starts nothing until the caller calls proof_prerequisites and
# proof_rig.
#
# The caller sets, before it sources this file: root, release (the release tree under test) and
# release_variable (the input that names it, for refusals), work, evidence, project, ptoken,
# profile, state, omp_home, profile_agent, repo, deployment_tag, deployment_label, pg_container,
# nats_container, role_issue, and proof_name, the run's name in its last line
# (`<proof_name> e2e: PASS`). It defines write_instructions, which proof_rig calls, and writes
# $evidence/issues.txt once it files an issue, which tells cleanup that the run may have branches
# to remove.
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
  [ -n "$proof_human" ] && [ -s "$evidence/issues.txt" ] || return 0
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
  # Remove the run's key copies before anything slower can hang or be ended by a second signal.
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
  procs_naming_report_other_users=1 stop_marked_processes "$work" || {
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
    [ -z "${ok:-}" ] || echo "$proof_name e2e: FAIL (process-sweep)" >&2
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
# person's approval; the admission cap admits every root and child a proof files at once. One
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
issue_done() { dispatch_get "issues/$1" | jq -e '.status == "done"' >/dev/null || rest; }

# every-launch-endpoint-checked: every pane the daemon launched was endpoint-checked by the
# watcher before it registered (lib/tmux-deployment.sh's pane_watcher).
every_launch_endpoint_checked() {
  [ -n "$(jq -R -r 'fromjson? | select(.msg == "supervise: launched") | .incarnation' "$evidence/logs/daemon.log")" ] ||
    fail "the daemon's log names no launch, so the watcher's record proves nothing"
  timeout_hook=report_unchecked_launches
  until_true 60 "every launched pane to be endpoint-checked" no_unchecked_launches
  note "$(wc -l <"$evidence/pane-endpoints-checked.txt") launched panes endpoint-checked before registration"
}

# proof_prerequisites checks what the run needs before it starts anything: the caller's environment,
# the model route, the release tree, the tools, the GitHub route and the proof human.
proof_prerequisites() {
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
  [ -d "$release" ] || fail "$release_variable names $release, which is no directory"
  release=$(cd "$release" && pwd -P)
  release_commit=$(git -C "$release" rev-parse --verify HEAD 2>/dev/null) ||
    fail "$release_variable names $release, which is no git checkout: make one of the release with \`git worktree add --detach <dir> <tag or commit>\`"
  [ -z "$(git -C "$release" status --porcelain --untracked-files=no)" ] ||
    fail "the release tree $release has changes to its tracked files, so a build of it is not its commit $release_commit's"
  release_tags=$(git -C "$release" tag --points-at HEAD | tr '\n' ' ')
  for file in .omp-pin scripts/e2e/lib/install-plugin-profile.sh packages/daemon/cmd/legion packages/envoy/cmd/dispatch packages/envoy/cmd/listener; do
    [ -e "$release/$file" ] || fail "the release tree $release holds no $file, which the run builds or runs"
  done
  note "the release under test: $release at $release_commit${release_tags:+ (tags ${release_tags% })}; the harness: $root at $(git -C "$root" rev-parse HEAD)"
  refuse_leftovers "$deployment_tag"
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
}

# proof_rig builds the release's binaries and starts the rig: Postgres and NATS, the listener and
# Dispatch, the project, the Oh My Pi profile with the release's plugins, the caller's instructions
# and daemon, the endpoint watcher, the GitHub relay and, on the proxy route, the airlock guard.
proof_rig() {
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
  # with the testhooks tag, the tag of the Bazel server builds that tests start (_SERVER_TAG in
  # packages/envoy/cmd/dispatch/BUILD.bazel, which dispatch_test_plain and the stamped dispatch_test_*
  # targets build with); in a release where no file's build constraint names the tag, it changes no
  # file Go compiles.
  (cd "$release/packages/daemon" && env -u GOWORK go build -o "$work/legion" ./cmd/legion) >>"$evidence/logs/build.log" 2>&1 ||
    fail "the release's legion did not build; see $evidence/logs/build.log"
  (cd "$release/packages/envoy" && env -u GOWORK go build -o "$work/envoy-listener" ./cmd/listener &&
    env -u GOWORK go build -tags testhooks -o "$work/envoy-dispatch" ./cmd/dispatch &&
    env -u GOWORK go build -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets) >>"$evidence/logs/build.log" 2>&1 ||
    fail "the release's listener, Dispatch or fixturebuckets did not build; see $evidence/logs/build.log"
  built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$release" "$work/legion" "$work/envoy-listener" "$work/envoy-dispatch") ||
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
  # that carries the parent-status rule turns it on. A release that carries the rule reads its
  # projects at its start and refuses to start on a project it does not hold, so Dispatch starts
  # first without the setting, the person makes the project, and Dispatch starts again with it.
  start_dispatch
  dispatch_human POST projects "$(jq -cn --arg key "$project" --arg name "${proof_name^} proof $project" '{key:$key,name:$name}')" >/dev/null
  dispatch_human PUT "projects/$project/default-repository" "$(jq -cn --arg repo "$repo" '{repo:$repo}')" >/dev/null
  stop_pid "$dispatch_pid"
  start_dispatch "DISPATCH_PARENT_STATUS_RULE_PROJECTS=$project"
  pin=$(<"$release/.omp-pin")
  plugin_omp=()
  [ -z "${LEGION_OMP_PATH:-}" ] || plugin_omp=(--omp-path "$LEGION_OMP_PATH")
  resolve_omp
  # The release's own installer packs the release's own plugins, as the release's worker image does.
  envoy_manifest=$(bash "$release/scripts/e2e/lib/install-plugin-profile.sh" --package pi-envoy --profile "$profile" --home "$omp_home" --dest "$work/pi-envoy" "${plugin_omp[@]}")
  manifest=$(bash "$release/scripts/e2e/lib/install-plugin-profile.sh" --package pi-legion --profile "$profile" --home "$omp_home" --dest "$work/pi-legion" "${plugin_omp[@]}")
  omp_exe=$(omp_program "$pin") || fail "the Oh My Pi the daemon would run for $pin is not one the kernel runs: $omp_exe"
  write_instructions
  # shellcheck disable=SC2119 # a proof on this rig gives its daemon no setting of its own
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
}

# proof_verdict prints each scenario check's outcome to outcomes.txt and the run's last line, and
# exits 1 unless every check passed.
proof_verdict() {
  local name
  local -a not_passed=()
  check=verdict
  for name in "${!outcome[@]}"; do
    [ "${outcome[$name]}" = ok ] || not_passed+=("$name:${outcome[$name]}")
  done
  printf '%s\n' "${!outcome[@]}" | sort | while read -r name; do printf '%s %s\n' "$name" "${outcome[$name]}"; done >"$evidence/outcomes.txt"
  if [ "${#not_passed[@]}" != 0 ]; then
    echo "$proof_name e2e: FAIL ($(printf '%s\n' "${not_passed[@]}" | sort | tr '\n' ' ' | sed 's/ $//'))"
    exit 1
  fi
  ok=1
  echo "$proof_name e2e: PASS"
}
