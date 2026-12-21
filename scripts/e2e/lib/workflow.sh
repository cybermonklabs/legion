# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read
# claude-backend-tmux.sh sources lib/rig.sh and then this file. Its lib/claude-transcript.sh
# uses the helpers here to read the daemon's phases and handoff records.
# answer-loop.sh also sources it for Dispatch calls and the App logins.
#
# Sourced, never run. The caller sets
#   work           the run's scratch directory, holding legion, legion.yaml, operator-token for
#                  claims_list, and dispatch-auth-header
#                  for Dispatch reads and agent writes (dispatch_agent), and dispatch-human-header
#                  for proof-human writes. The caller writes both headers. Headers go by file, so
#                  no bearer is in a process's argv.
#   project        the Dispatch project the run's issue lives in
#   repo           the smoke repository, owner/name
#   dispatch_base  the Dispatch server's base URL (a scratch server's http://127.0.0.1:<port>, or
#                  production's)
#   dispatch_actor the session every proof-human write names as its actor, or empty when the
#                  human header alone says who wrote (a scratch Dispatch's X-Dispatch-User)
#   pg_container   the container holding the daemon's Postgres database
# and defines note and fail (which exits), plus the runtime seam:
#   assert_claim_endpoints ISSUE ROLE   fails the check when the claim's process could reach a
#                                       service outside the rig; runs before every instruction
#   claim_session_text ISSUE ROLE       prints the claim's session file; fails when there is none
#   workspace_jj ISSUE ARGS...          runs jj ARGS in the issue's workspace

# ---- Dispatch -------------------------------------------------------------------------------------

dispatch_url() { printf '%s' "$dispatch_base"; }
dispatch_get() {
  curl -sS --fail-with-body --max-time 20 -H "@$work/dispatch-auth-header" "$(dispatch_url)/api/v1/$1"
}
# dispatch_events ISSUE prints the issue's whole event log, paging past Dispatch's 200-event limit,
# or prints nothing and fails when a page cannot be read. The pages travel through a variable and a
# pipe: one page of an issue carrying documents can pass the 128 KiB a single argv string may hold.
dispatch_events() {
  local issue=$1 after=0 page pages
  pages=$(while :; do
    page=$(dispatch_get "issues/$issue/events?after=$after&limit=200") || exit 1
    printf '%s\n' "$page"
    [ "$(jq length <<<"$page")" -eq 200 ] || break
    after=$(jq '.[-1].seq' <<<"$page")
  done) || return 1
  jq -s -c 'add' <<<"$pages"
}
# session_actor_body SESSION BODY prints the JSON object BODY with SESSION as its actor: the shape a
# bearer caller must name, or Dispatch refuses the write (ACTOR_KIND).
session_actor_body() { jq -c --arg id "$1" '. + {actor: {kind: "session", id: $id}}' <<<"$2"; }
# proof_human_body BODY prints the JSON object BODY as a proof-human write sends it: with the proof
# human's session as its actor when dispatch_actor names one, and unchanged when dispatch_actor is
# empty.
proof_human_body() {
  if [ -n "$dispatch_actor" ]; then
    session_actor_body "$dispatch_actor" "$1"
  else
    printf '%s' "$1"
  fi
}
dispatch_human() {
  local method=$1 path=$2 body=${3:-}
  if [ -n "$body" ]; then
    body=$(proof_human_body "$body")
    curl -sS --fail-with-body --max-time 20 -X "$method" -H "@$work/dispatch-human-header" -H 'content-type: application/json' \
      --data "$body" "$(dispatch_url)/api/v1/$path"
  else
    curl -sS --fail-with-body --max-time 20 -X "$method" -H "@$work/dispatch-human-header" "$(dispatch_url)/api/v1/$path"
  fi
}
# dispatch_agent METHOD PATH BODY writes over the agents' bearer as the session the caller
# sets in dispatch_agent_session. It names that session as the actor in BODY. It does not
# read dispatch_actor, which names the proof human's session.
dispatch_agent() {
  local method=$1 path=$2 body
  body=$(session_actor_body "$dispatch_agent_session" "$3")
  curl -sS --fail-with-body --max-time 20 -X "$method" -H "@$work/dispatch-auth-header" -H 'content-type: application/json' \
    --data "$body" "$(dispatch_url)/api/v1/$path"
}
# new_issue TITLE [PARENT] [SPEC] creates an issue in the run's project and prints its key. A root
# carries the `legion` label, which hands it to the Go daemon (it admits no unlabeled root), and SPEC
# as its primary document, smoke_spec when SPEC is unset or empty: the proof gives its architect no
# instruction, so what the tree is for comes from the issue itself. A child carries neither, since
# it runs under its root's tree.
new_issue() {
  local title=$1 parent=${2:-} spec=${3:-} payload
  [ -n "$spec" ] || spec=$(smoke_spec)
  payload=$(jq -cn --arg project "$project" --arg title "$title" --arg parent "$parent" --arg spec "$spec" \
    'if $parent == "" then {project:$project,title:$title,labels:["legion"],spec:$spec,force:true} else {project:$project,title:$title,parent:$parent,force:true} end')
  dispatch_human POST issues "$payload" | jq -er .key
}
# smoke_spec is every root's starting document: one tiny one-file change, and the one extra line a
# scripted review round may ask for, which is in scope.
smoke_spec() {
  printf '%s\n' "## Summary" "" \
    "A Legion smoke proof. Make one tiny, concrete one-file change in \`$repo\`: add one new Markdown file under \`smoke/\` holding a single line that names this issue." "" \
    "## Scope" "" \
    "A review of the pull request may ask for one more line appended to that same file; that is in scope. Nothing else changes."
}
set_status() { dispatch_human PATCH "issues/$1" "$(jq -cn --arg status "$2" '{status:$status}')" >/dev/null; }

# ---- the daemon's state ---------------------------------------------------------------------------

daemon_state() { "$work/legion" state --json --config "$work/legion.yaml"; }
# claims_list prints `legion claims list --json` as the operator shell reads it: every claim of the
# daemon, authenticated by the operator bearer (the daemon's `operator_tokens`; not the agents').
claims_list() { "$work/legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token"; }
issue_phase() { daemon_state | jq -e --arg issue "$1" --arg phase "$2" '.issues[$issue].phase == $phase'; }
issue_worker_state() {
  daemon_state | jq -e --arg issue "$1" --arg role "$2" --arg state "$3" \
    'if $role == "architect" then .issues[$issue].architect.state == $state else .issues[$issue].workers[$role].claim.state == $state end'
}
issue_worker_session() {
  daemon_state | jq -er --arg issue "$1" --arg role "$2" '.issues[$issue].workers[$role].claim.session'
}
architect_session() { daemon_state | jq -er --arg issue "$1" '.issues[$issue].architect.session'; }
issue_worker_live() {
  local issue=$1 role=$2 not_pane=${3:-}
  daemon_state | jq -e --arg issue "$issue" --arg role "$role" --arg not_pane "$not_pane" '
    (if $role == "architect" then .issues[$issue].architect else .issues[$issue].workers[$role].claim end) as $claim
    | ($claim.session // "") != "" and ($claim.state | IN("ready", "working", "idle"))
      and ($not_pane == "" or ($claim.locator.tmux.pane // "") != $not_pane)'
}
claim_token() { printf 'legion-%s-%s-%s' "${project,,}" "${1,,}" "$2"; }
db_value() { docker exec "$pg_container" psql -U legion -d legion -tAc "$1"; }

# ---- driving the workflow -------------------------------------------------------------------------

# A role's ordinary state is enough for the protocol; each real agent receives a deliberately
# narrow smoke instruction so the proof observes the workflow rather than an arbitrary feature.
# phase_seconds is the proof's budget for an agent's turn, the bound of a wait on work the daemon
# gives no deadline of its own.
phase_seconds=600
# wait_for_phase ISSUE PHASE [SECONDS] waits for ISSUE to reach PHASE, phase_seconds unless SECONDS
# says: a phase whose worker runs its whole loop (a correction round, the retro) takes longer.
wait_for_phase() { until_true "${3:-$phase_seconds}" "$1 to reach $2" issue_phase "$1" "$2"; }
wait_for_worker() {
  until_true 300 "$2 worker on $1 to register" issue_worker_live "$1" "$2"
  assert_claim_endpoints "$1" "$2"
}
# A targeted human Dispatch message is the proof operator's only instruction surface for an agent.
# Each message is delivered through the same listener and plugin the product uses.
send_agent() {
  local issue=$1 role=$2 message=$3 session body
  if [ "$role" = architect ]; then session=$(architect_session "$issue"); else session=$(issue_worker_session "$issue" "$role"); fi
  assert_claim_endpoints "$issue" "$role"
  body=$(jq -cn --arg body "$message" --arg target "session:$session" '{body:$body,target:$target,delivery:"steer"}')
  dispatch_human POST "issues/$issue/messages" "$body" >/dev/null
  note "sent $role instruction to session $session"
}
gate_registered() {
  daemon_state | jq -e --arg issue "$1" --arg artifact "$2" \
    '.issues[$issue].designGate.artifactId == $artifact and .issues[$issue].designGate.currentVersion > 0'
}
# architect_is_live ISSUE checks the root architect's live claim, including while the root waits on
# a person. It no longer treats awaiting_person as a substitute for a live claim.
architect_is_live() { issue_worker_live "$1" architect; }
wait_for_architect() {
  until_true 300 "live architect on $1 to register" architect_is_live "$1"
  assert_claim_endpoints "$1" architect
}
# architect_registers_gate ISSUE LABEL waits for a root's architect to register its gate on its
# own. The proof prompts it with nothing: from the task its start carries and the daemon's
# catch-up notice it writes the
# spec (requesting approval when the design gate is armed) and registers the gate. The registration
# must name the one primary artifact Dispatch created, so a real agent cannot register an unrelated
# document.
architect_registers_gate() {
  local issue=$1 label=$2 artifact
  artifact=$(dispatch_get "issues/$issue" | jq -er .primary_artifact_id)
  wait_for_architect "$issue"
  until_true 300 "$label architect to be given its catch-up notice" notice_delivered "$issue" architect "$(notice_needle catch-up "$issue")"
  until_true 900 "$label architect to register primary artifact $artifact on its own" gate_registered "$issue" "$artifact"
}

# A delivered notice is rendered into the receiving agent's session as the listener's envelope,
# `summary: <kind> on <issue>`, which no role prompt or proof instruction contains: the bare kind
# does appear in the architect's prompt, so it can never be the needle.
notice_needle() { printf 'summary: %s on %s' "$1" "$2"; }
# notice_deliveries ISSUE ROLE NEEDLE counts the Envoy deliveries in the claim's session holding
# NEEDLE: one session line per delivered message, and never a line the agent wrote itself. The
# outbox cannot count them: the runner deletes each row it finishes.
notice_deliveries() {
  { claim_session_text "$1" "$2" || true; } | grep -F '"customType":"envoy-message"' | grep -cF -- "$3" || true
}
notice_delivered() { [ "$(notice_deliveries "$@")" -ge 1 ]; }

# ---- Legion's role Apps ---------------------------------------------------------------------------

workflow_lib=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source=lib/github-apps.sh
. "$workflow_lib/github-apps.sh"
# read_app_logins proves the run's two role Apps against GitHub (check_github_apps,
# lib/github-apps.sh) and sets implement_app_login and review_app_login to the bot login GitHub
# gives each, `<slug>[bot]` as REST names it, read by lib/app-logins.ts from GraphQL's viewer under
# an installation token the App's token command releases, and checked against GET /apps/<slug>, as
# the daemon reads its own at boot. A proof names no App: an App renamed on GitHub changes what
# this reads and no script, and a name another App takes over later is never mistaken for Legion's.
# A stage proof calls it once in its prerequisites, after require_app_inputs and write_github_apps
# and before its first write anywhere, and the check fails, naming what lib/app-logins.ts could not
# read or prove, rather than leave a login empty.
implement_app_login=
review_app_login=
read_app_logins() {
  check_github_apps implement review
  implement_app_login=$(jq -er .implement <<<"$github_app_logins") || fail "lib/app-logins.ts printed no implement App login: $github_app_logins"
  review_app_login=$(jq -er .review <<<"$github_app_logins") || fail "lib/app-logins.ts printed no review App login: $github_app_logins"
  note "the implement App acts on GitHub as $implement_app_login and the review App as $review_app_login (GET /apps/<slug>)"
}
# role_app ROLE prints the bot login of the App ROLE acts as, as REST names it: the implement App's
# for the implementer and the merger, the review App's for every other role. It fails,
# saying so, before read_app_logins has run.
role_app() {
  local login
  case "$1" in implementer | merger) login=$implement_app_login ;; *) login=$review_app_login ;; esac
  [ -n "$login" ] || {
    echo "role_app: no App login for $1: read_app_logins has not run" >&2
    return 1
  }
  printf '%s' "$login"
}

# ---- the proof human on the smoke repository ------------------------------------------------------

# The proof human is the sjawhar-agent App, reached one of two ways. On a devbox it is the ordinary
# gh, which the dotfiles gh shim routes to that App only from the operator's own Oh My Pi session. In
# a Legion issue pod it is the driver's gh run through the broker proxy profile that
# LEGION_E2E_PROOF_HUMAN_SECRET names (claude-backend-tmux.sh). A plain shell's gh is the user's own
# login, a Legion pane's is one of Legion's Apps, and a personal GH_TOKEN in the environment makes
# any session's gh that token's owner. require_proof_human asks gh which account it acts as for the
# smoke repository and fails the check unless it is the App's bot, in one line naming the account,
# that one requirement, and whatever gh wrote to stderr (the shim names an inherited GH_TOKEN there).
# The probe is GraphQL's viewer, which answers an App installation token with the App's bot login,
# where REST's GET /user refuses one (403, "Resource not accessible by integration"); GH_REPO names
# the owner the shim routes by, as each write's own repository does. The probe gets 60 s so a
# network that never answers fails the check instead of hanging it. The proof calls this before
# its first gh call and skips its GitHub teardown unless it passed.
proof_human_login='sjawhar-agent[bot]'
proof_human=
require_proof_human() {
  local login found said status=0
  login=$(GH_REPO="$repo" timeout 60 gh api graphql -f query='{viewer{login}}' --jq .data.viewer.login 2>"$work/proof-human.err") ||
    { status=$?; login=; }
  found=${login:-no account}
  [ "$status" != 124 ] || found="no account (gh gave no answer within 60 s)"
  said=$(<"$work/proof-human.err")
  said=${said//$'\n'/ }
  [ "$login" = "$proof_human_login" ] ||
    fail "the driver's gh acts as $found for $repo, not the proof human $proof_human_login: run the script from the operator's own Oh My Pi session, not a Legion pane, or in a Legion issue pod with LEGION_E2E_PROOF_HUMAN_SECRET naming the proof human's broker proxy profile, with no personal GH_TOKEN in its environment${said:+; gh said: $said}"
  proof_human=$login
  note "the proof human: the driver's gh acts as $login for $repo"
}

# smoke_branch_state BRANCH prints `present` when the smoke repository has the branch BRANCH and
# `absent` when it has none, and fails when GitHub gives no answer within 60 s. matching-refs
# answers an absent branch with an empty list, where a read of the ref itself answers 404 as it
# answers other failures; it matches by prefix, so only BRANCH's own ref counts.
smoke_branch_state() {
  local refs
  refs=$(timeout 60 gh api "repos/$repo/git/matching-refs/heads/$1" --jq ".[] | select(.ref == \"refs/heads/$1\") | .ref") || return 1
  if [ -n "$refs" ]; then echo present; else echo absent; fi
}
# smoke_commit_files COMMIT prints the paths COMMIT changes on the smoke repository, one a line, as
# the proof human's gh reads them. It tells the three answers apart, since only one of them says the
# commit is not there: GitHub's 404 or 422 for a commit the repository does not hold fails naming
# it; a rate limit the proof human's installation has spent is waited out, up to the 15 minutes
# smoke_rate_limit_wait allows, reading the reset from `gh api rate_limit` (which no limit counts),
# and the read made again once; any other failure fails naming gh's own answer. A bare `gh api`
# whose failure was read as the commit's absence reported a spent rate limit as a missing commit
# (INFRA-220, 2026-10-26).
smoke_rate_limit_wait=900
smoke_commit_files() {
  local commit=$1 out err status reset wait attempt
  err=$(mktemp)
  for attempt in 1 2; do
    status=0
    out=$(timeout 60 gh api "repos/$repo/commits/$commit" --jq '.files[].filename' 2>"$err") || status=$?
    if [ "$status" = 0 ]; then
      rm -f "$err"
      printf '%s\n' "$out"
      return 0
    fi
    if grep -qi 'rate limit' "$err" && [ "$attempt" = 1 ]; then
      reset=$(timeout 60 gh api rate_limit --jq '.resources.core.reset' 2>/dev/null) || reset=
      case "$reset" in '' | *[!0-9]*) break ;; esac
      wait=$((reset - $(date +%s) + 5))
      if [ "$wait" -gt "$smoke_rate_limit_wait" ]; then break; fi
      note "the proof human's GitHub installation has spent its rate limit; waiting ${wait}s for its reset at $(TZ=UTC date -d "@$reset" +%FT%TZ) to read $commit again" >&2
      [ "$wait" -le 0 ] || sleep "$wait"
      continue
    fi
    break
  done
  if grep -qE 'HTTP (404|422)' "$err"; then
    rm -f "$err"
    fail "the commit $commit the implementer reported is not on $repo"
  fi
  local said
  said=$(tr '\n' ' ' <"$err" | cut -c1-400)
  rm -f "$err"
  fail "GitHub did not answer the proof human's read of $repo commit $commit (gh exited $status): $said"
}

# ---- the run's own pull requests ------------------------------------------------------------------

# Every gh call here names its command before -R: the devbox shim's leak check can refuse a call
# whose options come before its command.

# run_pull_requests prints the number of every open pull request on the smoke repository whose
# branch is one of this run's issue branches, the daemon's `legion/<project>-*`, so a lane running
# beside this one is untouched. A fork's pull
# request on a branch of such a name is not the run's (isCrossRepository), and is left out. The
# limit is far above the repository's open count: gh's default of 30 is a window of the newest, and
# this run's own can sit outside it.
run_pull_requests() {
  gh pr list -R "$repo" --state open --limit 1000 --json number,headRefName,isCrossRepository \
    --jq "[.[] | select(.isCrossRepository == false and (.headRefName | startswith(\"legion/$project-\"))) | .number] | .[]"
}
# close_run_pull_requests closes each of them with its branch, printing one line per pull request
# with gh's reason on anything short of a full close, and returns 1 when a pull request stays open
# or the list itself fails. `gh pr close --delete-branch` also exits non-zero when the close
# succeeded and only the branch delete failed; that one is read back and reported as closed. Only
# the listing's stdout is parsed: gh can write to stderr on a listing that succeeds (the devbox shim
# names an inherited GH_TOKEN on every call), and a word of that line would become a
# `gh pr close <word>`, which gh reads as a branch name. The listing's stderr, its reason on a
# failure included, goes to the caller's stderr.
close_run_pull_requests() {
  local prs pr out refused=0
  prs=$(run_pull_requests) || {
    printf "could not list the open pull requests on %s (gh's reason is on stderr)\n" "$repo"
    return 1
  }
  for pr in $prs; do
    if out=$(gh pr close "$pr" -R "$repo" --delete-branch 2>&1); then
      printf 'closed %s#%s and deleted its branch\n' "$repo" "$pr"
    elif [ "$(gh pr view "$pr" -R "$repo" --json state --jq .state 2>/dev/null)" = CLOSED ]; then
      printf 'closed %s#%s; its branch was not deleted: %s\n' "$repo" "$pr" "$out"
    else
      printf 'could not close %s#%s: %s\n' "$repo" "$pr" "$out"
      refused=1
    fi
  done
  return "$refused"
}

# ---- the handoffs the daemon accepted -------------------------------------------------------------

# The record keeps a phases row for each step a role runs of an issue's plan, and one for the
# implementer's retro, and one row for each role of an issue with no plan rows: what the role's
# `handoff_complete` reported at the completion the daemon accepted — for a file-backed phase
# (planning, implementing, testing, reviewing) the Dispatch handoff record the daemon wrote from
# the report that completion carried, under the session the role's claim registered, its id and
# version, and the head that report names, which the `legion` tool holds to be the commit the
# workspace stands on, pushed to `legion/<issue>@origin`,
# for the implementer's implementing round and which a planner's, a tester's or a reviewer's report
# naming none leaves out; for retro and the merger the commit the workspace stands on — emptied
# when that row's step runs again (for an issue with no plan rows, when the role's next phase
# starts on its one row), and, on the implementer's one row of an issue with no plan rows, the
# review rounds that requested changes (an issue with plan rows counts them on its task). The
# issue moves out of every phase but merging on that phase's completion, and out of merging on the
# daemon's read of the merged pull request, so a checker reads the row right after the transition
# it follows, before the row is emptied again.

# role_handoff ISSUE ROLE [PHASE...] prints the commit ROLE's `handoff_complete` reported at the
# completion the daemon accepted (the head a file-backed role's record names, the commit retro and
# the merger stand on; nothing for a completion that reported none), when the issue stands in one
# of the PHASEs (any phase when none is named). A role has a row for each step it runs, so it
# prints the commit of the latest of them that holds one: the highest entry, then the later step,
# as the daemon picks a role's row now (record.PhaseRowOf).
role_handoff() {
  local issue=$1 role=$2 phases='' p
  shift 2
  for p in "$@"; do phases="$phases${phases:+, }'$p'"; done
  db_value "select p.handoff_commit from phases p join issues i on i.key = p.issue
    where p.issue = '$issue' and p.role = '$role' and p.handoff_commit <> ''${phases:+ and i.phase in ($phases)}
    order by p.entry desc, p.step_task collate \"C\" desc, p.step_place desc limit 1"
}
# review_round ISSUE prints how many times a review sent the issue's work back to implementing: 0
# before the first. The daemon counts no review rounds; this reads the count of the move back
# `reviewing-implementing` where it keeps every count of returns (record.ReturnCounts,
# record.Postgres.PutReturnCounts): on the task the plan runs, for an issue with plan rows at its
# generation, and on the implementer's one phases row, the row of no step, for one with none. A move
# made while the daemon's request to merge the base forward was open is counted under no pair.
review_round() {
  local planned
  planned=$(db_value "select exists (select 1 from issue_plans p join issues i on i.key = p.issue and i.generation = p.generation
    where p.issue = '$1')")
  if [ "$planned" = t ]; then
    db_value "select coalesce((select (t.backward_moves->>'reviewing-implementing')::int from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
      where t.issue = '$1' and t.state = 'running'), 0)"
  else
    db_value "select coalesce((select (backward_moves->>'reviewing-implementing')::int from phases where issue = '$1' and role = 'implementer' and step_task = '' and step_place = 0), 0)"
  fi
}
# handoff_word ROLE prints the word of the Dispatch handoff record ROLE's file-backed phase ends
# with (the daemon's phase.HandoffFile): plan, implement, test or review.
handoff_word() {
  case "$1" in
    planner) printf plan ;;
    implementer) printf implement ;;
    tester) printf test ;;
    reviewer) printf review ;;
    *) return 1 ;;
  esac
}
# role_handoff_record ISSUE ROLE prints `<id> <version>` of the Dispatch handoff record ROLE's
# completion of its current file-backed phase named, as the daemon's state shows it
# (.workers[ROLE].handoffRecord), and nothing before that completion.
role_handoff_record() {
  daemon_state | jq -r --arg issue "$1" --arg role "$2" '.issues[$issue].workers[$role].handoffRecord // empty | "\(.id) \(.version)"'
}
# assert_handoff_record ISSUE ROLE PHASE ROUND: ROLE's completion of that phase round named a
# Dispatch handoff record, and Dispatch holds that record (GET /api/v1/handoffs/<id>) as ISSUE's
# handoff of the phase's word at the version the completion reported, written by the daemon of the
# run's project as itself (author session legion-daemon:$project, on its broker token) with the
# session ROLE's claim registered as its step_session — the daemon wrote no role's record for
# another role's session, and none was committed. The implementer's completion also reports its
# pushed tip, which is authored and committed by its own App, read from the issue's workspace (the
# implementer pushed it from there).
assert_handoff_record() {
  local issue=$1 role=$2 phase=$3 round=$4 word handoff id version session record commit identity want daemon
  [ "$(review_round "$issue")" = "$round" ] || fail "$issue is at review round $(review_round "$issue"), not $round, at its $role $phase handoff"
  word=$(handoff_word "$role") || fail "the $role's $phase ends with no handoff record"
  handoff=$(role_handoff_record "$issue" "$role")
  [ -n "$handoff" ] || fail "$issue has no $role $phase round $round handoff record in the daemon's state"
  read -r id version <<<"$handoff"
  session=$(issue_worker_session "$issue" "$role") && [ -n "$session" ] ||
    fail "the daemon's state names no session for $issue's $role"
  record=$(dispatch_get "handoffs/$id") || fail "Dispatch could not read $issue's $role $phase round $round handoff record $id: $record"
  daemon="legion-daemon:$project"
  jq -e --arg issue "$issue" --arg word "$word" --argjson version "$version" --arg session "$session" --arg daemon "$daemon" \
    '.issue_key == $issue and .phase == $word and .version == $version and .author.kind == "session" and .author.id == $daemon and .step_session == $session' <<<"$record" >/dev/null ||
    fail "Dispatch holds $issue's $role $phase round $round handoff record $id as $(jq -c '{issue_key, phase, version, author, step_session}' <<<"$record"), want $issue's $word handoff version $version written by session $daemon, the daemon, with step_session $session, the $role's claim session"
  if [ "$role" = implementer ]; then
    commit=$(role_handoff "$issue" implementer)
    [ -n "$commit" ] || fail "$issue's implementer $phase round $round completion reported no commit"
    # Only stdout is the identity: jj reports on stderr when it imports the workspace's git refs,
    # which an agent's own git push leaves it to do.
    identity=$(workspace_jj "$issue" log -r "$commit" --no-graph -T 'author.name() ++ "|" ++ committer.name()' 2>"$work/handoff-committer.err") ||
      fail "read $issue's implementer $phase round $round commit $commit: $(cat "$work/handoff-committer.err")"
    want="$(role_app implementer)|$(role_app implementer)"
    [ "$identity" = "$want" ] || fail "$issue's implementer $phase round $round commit $commit is authored|committed by $identity, want $want"
  fi
  note "$role $phase round $round handoff: Dispatch record $id, $word version $version, written by $daemon for the $role's session $session${commit:+; pushed tip $commit authored and committed by $identity}"
}
# assert_round_handoff ISSUE ROUND: the issue reached testing on the implementer's own completion
# of that implementing round (its pushed tip reported beside its record), never on a push alone.
assert_round_handoff() {
  if [ "$(review_round "$1")" != "$2" ] || [ -z "$(role_handoff "$1" implementer testing reviewing)" ]; then
    fail "$1 reached testing without the implementer's implementing round $2 handoff"
  fi
}
