# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read


dispatch_url() { printf '%s' "$dispatch_base"; }
dispatch_get() {
  curl -sS --fail-with-body --max-time 20 -H "@$work/dispatch-auth-header" "$(dispatch_url)/api/${2:-v1}/$1"
}
dispatch_get_v2() {
  curl -sS --fail-with-body --max-time 20 -H "@$work/dispatch-auth-header" "$(dispatch_url)/api/v2/$1"
}
issue_close_read() { dispatch_get_v2 "issues/$1/close"; }
issue_checks_read() {
  local page
  page=$(dispatch_get_v2 "issues/$1/checks?limit=200") || return 1
  jq -e '(.items | type) == "array" and .total == (.items | length)' <<<"$page" >/dev/null || {
    printf 'issue_checks_read: the checks page of %s does not hold all of its total: %s\n' "$1" "$(jq -c '{total, held: (.items | length?)}' <<<"$page")" >&2
    return 1
  }
  printf '%s\n' "$page"
}
session_actor_body() { jq -c --arg id "$1" '. + {actor: {kind: "session", id: $id}}' <<<"$2"; }
proof_human_body() {
  if [ -n "$dispatch_actor" ]; then
    session_actor_body "$dispatch_actor" "$1"
  else
    printf '%s' "$1"
  fi
}
dispatch_human() {
  local method=$1 path=$2 body=${3:-}
  [[ $path == /* ]] || path=/api/v1/$path
  if [ -n "$body" ]; then
    body=$(proof_human_body "$body")
    curl -sS --fail-with-body --max-time 20 -X "$method" -H "@$work/dispatch-human-header" -H 'content-type: application/json' \
      --data "$body" "$(dispatch_url)$path"
  else
    curl -sS --fail-with-body --max-time 20 -X "$method" -H "@$work/dispatch-human-header" "$(dispatch_url)$path"
  fi
}
new_issue() {
  local title=$1 parent=${2:-} spec=${3:-} payload
  [ -n "$spec" ] || spec=$(smoke_spec)
  payload=$(jq -cn --arg project "$project" --arg title "$title" --arg parent "$parent" --arg spec "$spec" \
    'if $parent == "" then {project:$project,title:$title,labels:["legion"],spec:$spec,force:true} else {project:$project,title:$title,parent:$parent,force:true} end')
  dispatch_human POST issues "$payload" | jq -er .key
}
smoke_spec() {
  printf '%s\n' "## Summary" "" \
    "A Legion smoke proof. Make one tiny, concrete one-file change in \`$repo\`: add one new Markdown file under \`smoke/\` holding a single line that names this issue." "" \
    "## Scope" "" \
    "A review of the pull request may ask for one more line appended to that same file; that is in scope. Nothing else changes."
}
set_status() { dispatch_human PATCH "issues/$1" "$(jq -cn --arg status "$2" '{status:$status}')" >/dev/null; }


daemon_state() { "$work/legion" state --json --config "$work/legion.yaml"; }
claims_list() { "$work/legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token"; }
issue_phase() { daemon_state | jq -e --arg issue "$1" --arg phase "$2" '.issues[$issue].phase == $phase'; }
issue_worker_at_rest() {
  daemon_state | jq -e --arg issue "$1" --arg role "$2" '
    (if $role == "architect" then .issues[$issue].architect else .issues[$issue].workers[$role].claim end) as $claim
    | $claim.state == "running" and $claim.inTurn == false'
}
issue_worker_session() {
  daemon_state | jq -er --arg issue "$1" --arg role "$2" '.issues[$issue].workers[$role].claim.session'
}
architect_session() { daemon_state | jq -er --arg issue "$1" '.issues[$issue].architect.session'; }
issue_worker_live() {
  local issue=$1 role=$2 not_pane=${3:-}
  daemon_state | jq -e --arg issue "$issue" --arg role "$role" --arg not_pane "$not_pane" '
    (if $role == "architect" then .issues[$issue].architect else .issues[$issue].workers[$role].claim end) as $claim
    | ($claim.session // "") != "" and $claim.state == "running"
      and ($not_pane == "" or ($claim.locator.tmux.pane // "") != $not_pane)'
}
claim_token() { printf 'legion-%s-%s-%s' "${project,,}" "${1,,}" "$2"; }
db_value() {
  psql -X -w -tAq "$(pg_dsn legion)" -c "$1"
}


phase_seconds=600
wait_for_phase() { until_true "${3:-$phase_seconds}" "$1 to reach $2" issue_phase "$1" "$2"; }
wait_for_worker() {
  until_true 300 "$2 worker on $1 to register" issue_worker_live "$1" "$2"
  assert_claim_endpoints "$1" "$2"
}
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
architect_is_live() { issue_worker_live "$1" architect; }
wait_for_architect() {
  until_true 300 "live architect on $1 to register" architect_is_live "$1"
  assert_claim_endpoints "$1" architect
}
architect_registers_gate() {
  local issue=$1 label=$2 artifact
  artifact=$(dispatch_get "issues/$issue" | jq -er .primary_artifact_id)
  wait_for_architect "$issue"
  until_true 300 "$label architect to be given its catch-up notice" notice_delivered "$issue" architect "$(notice_needle catch-up "$issue")"
  until_true 900 "$label architect to register primary artifact $artifact on its own" gate_registered "$issue" "$artifact"
}

notice_needle() { printf 'summary: %s on %s' "$1" "$2"; }
notice_deliveries() {
  { claim_session_text "$1" "$2" || true; } | grep -F '"customType":"envoy-message"' | grep -cF -- "$3" || true
}
notice_delivered() { [ "$(notice_deliveries "$@")" -ge 1 ]; }


workflow_lib=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source=lib/github-apps.sh
. "$workflow_lib/github-apps.sh"
implement_app_login=
review_app_login=
read_app_logins() {
  check_github_apps implement review
  implement_app_login=$(jq -er .implement <<<"$github_app_logins") || fail "lib/app-logins.ts printed no implement App login: $github_app_logins"
  review_app_login=$(jq -er .review <<<"$github_app_logins") || fail "lib/app-logins.ts printed no review App login: $github_app_logins"
  note "the implement App acts on GitHub as $implement_app_login and the review App as $review_app_login (GET /apps/<slug>)"
}
role_app() {
  local login
  case "$1" in implementer | merger) login=$implement_app_login ;; *) login=$review_app_login ;; esac
  [ -n "$login" ] || {
    echo "role_app: no App login for $1: read_app_logins has not run" >&2
    return 1
  }
  printf '%s' "$login"
}

gh_seconds=120
gh_bounded() { timeout "$gh_seconds" gh "$@" 2>"$work/gh-bounded.err"; }
gh_said() {
  local said
  if [ "$1" = 124 ]; then
    printf 'gh gave no answer within %ss' "$gh_seconds"
  else
    said=$(tr '\n' ' ' <"$work/gh-bounded.err")
    printf 'gh exited %s: %s' "$1" "${said%"${said##*[! ]}"}"
  fi
}

proof_human_login='sjawhar-agent[bot]'
proof_human=
require_proof_human() {
  local login found said status=0
  login=$(GH_REPO="$repo" timeout "$gh_seconds" gh api graphql -f query='{viewer{login}}' --jq .data.viewer.login 2>"$work/proof-human.err") ||
    { status=$?; login=; }
  found=${login:-no account}
  [ "$status" != 124 ] || found="no account (gh gave no answer within $gh_seconds s)"
  said=$(<"$work/proof-human.err")
  said=${said//$'\n'/ }
  [ "$login" = "$proof_human_login" ] ||
    fail "the driver's gh acts as $found for $repo, not the proof human $proof_human_login: run the script from the operator's own Oh My Pi session, not a Legion pane, or in a Legion issue pod with LEGION_E2E_PROOF_HUMAN_SECRET naming the proof human's broker proxy profile, with no personal GH_TOKEN in its environment${said:+; gh said: $said}"
  proof_human=$login
  note "the proof human: the driver's gh acts as $login for $repo"
}

smoke_branch_state() {
  local refs
  refs=$(timeout "$gh_seconds" gh api "repos/$repo/git/matching-refs/heads/$1" --jq ".[] | select(.ref == \"refs/heads/$1\") | .ref") || return 1
  if [ -n "$refs" ]; then echo present; else echo absent; fi
}
smoke_rate_limit_wait=900
smoke_commit_files() {
  local commit=$1 out err status reset wait attempt
  err=$(mktemp)
  for attempt in 1 2; do
    status=0
    out=$(timeout "$gh_seconds" gh api "repos/$repo/commits/$commit" --jq '.files[].filename' 2>"$err") || status=$?
    if [ "$status" = 0 ]; then
      rm -f "$err"
      printf '%s\n' "$out"
      return 0
    fi
    if grep -qi 'rate limit' "$err" && [ "$attempt" = 1 ]; then
      reset=$(timeout "$gh_seconds" gh api rate_limit --jq '.resources.core.reset' 2>/dev/null) || reset=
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



run_pull_requests() {
  gh_bounded pr list -R "$repo" --state open --limit 1000 --json number,headRefName,isCrossRepository \
    --jq "[.[] | select(.isCrossRepository == false and (.headRefName | startswith(\"legion/$project-\"))) | .number] | .[]"
}
close_run_pull_requests() {
  local prs pr said state refused=0
  prs=$(run_pull_requests) || {
    printf 'could not list the open pull requests on %s: %s\n' "$repo" "$(gh_said $?)"
    return 1
  }
  for pr in $prs; do
    if gh_bounded pr close "$pr" -R "$repo" --delete-branch >/dev/null; then
      printf 'closed %s#%s and deleted its branch\n' "$repo" "$pr"
      continue
    else
      said=$(gh_said $?)
    fi
    if state=$(gh_bounded pr view "$pr" -R "$repo" --json state --jq .state); then
      if [ "$state" = CLOSED ]; then
        printf 'closed %s#%s; its branch was not deleted: %s\n' "$repo" "$pr" "$said"
        continue
      fi
      printf 'could not close %s#%s: %s; GitHub shows it %s\n' "$repo" "$pr" "$said" "${state:-with no state}"
    else
      printf 'could not close %s#%s: %s; its state could not be read: %s\n' "$repo" "$pr" "$said" "$(gh_said $?)"
    fi
    refused=1
  done
  return "$refused"
}



phase_relation() {
  db_value "select case when to_regclass('retained_phases') is null then 'phases' else 'retained_phases' end"
}
role_handoff() {
  local issue=$1 role=$2 phases='' p relation
  relation=$(phase_relation) || return 1
  shift 2
  for p in "$@"; do phases="$phases${phases:+, }'$p'"; done
  db_value "select p.handoff_commit from $relation p join issues i on i.key = p.issue
    where p.issue = '$issue' and p.role = '$role' and p.handoff_commit <> ''${phases:+ and i.phase in ($phases)}
    order by p.entry desc, p.step_task collate \"C\" desc, p.step_place desc limit 1"
}
review_round() {
  local planned relation
  planned=$(db_value "select exists (select 1 from issue_plans p join issues i on i.key = p.issue and i.generation = p.generation
    where p.issue = '$1')")
  if [ "$planned" = t ]; then
    db_value "select coalesce((select (t.backward_moves->>'reviewing-implementing')::int from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
      where t.issue = '$1' and t.state = 'running'), 0)"
  else
    relation=$(phase_relation) || return 1
    db_value "select coalesce((select (backward_moves->>'reviewing-implementing')::int from $relation where issue = '$1' and role = 'implementer' and step_task = '' and step_place = 0), 0)"
  fi
}
handoff_word() {
  case "$1" in
    planner) printf plan ;;
    implementer) printf implement ;;
    tester) printf test ;;
    reviewer) printf review ;;
    *) return 1 ;;
  esac
}
role_handoff_record() {
  daemon_state | jq -r --arg issue "$1" --arg role "$2" '.issues[$issue].workers[$role].handoffRecord // empty | "\(.id) \(.version)"'
}
assert_handoff_record() {
  local issue=$1 role=$2 phase=$3 round=$4 word handoff id version session record commit identity want daemon
  [ "$(review_round "$issue")" = "$round" ] || fail "$issue is at review round $(review_round "$issue"), not $round, at its $role $phase handoff"
  word=$(handoff_word "$role") || fail "the $role's $phase ends with no handoff record"
  handoff=$(role_handoff_record "$issue" "$role")
  [ -n "$handoff" ] || fail "$issue has no $role $phase round $round handoff record in the daemon's state"
  read -r id version <<<"$handoff"
  session=$(issue_worker_session "$issue" "$role") && [ -n "$session" ] ||
    fail "the daemon's state names no session for $issue's $role"
  record=$(dispatch_get "handoffs/$id" v2) || fail "Dispatch could not read $issue's $role $phase round $round handoff record $id: $record"
  daemon="legion-daemon:$project"
  jq -e --arg issue "$issue" --arg word "$word" --argjson version "$version" --arg session "$session" --arg daemon "$daemon" \
    '.issue_key == $issue and .phase == $word and .version == $version and .author.kind == "session" and .author.id == $daemon and .step_session == $session' <<<"$record" >/dev/null ||
    fail "Dispatch holds $issue's $role $phase round $round handoff record $id as $(jq -c '{issue_key, phase, version, author, step_session}' <<<"$record"), want $issue's $word handoff version $version written by session $daemon, the daemon, with step_session $session, the $role's claim session"
  if [ "$role" = implementer ]; then
    commit=$(role_handoff "$issue" implementer)
    [ -n "$commit" ] || fail "$issue's implementer $phase round $round completion reported no commit"
    identity=$(workspace_jj "$issue" log -r "$commit" --no-graph -T 'author.name() ++ "|" ++ committer.name()' 2>"$work/handoff-committer.err") ||
      fail "read $issue's implementer $phase round $round commit $commit: $(cat "$work/handoff-committer.err")"
    want="$(role_app implementer)|$(role_app implementer)"
    [ "$identity" = "$want" ] || fail "$issue's implementer $phase round $round commit $commit is authored|committed by $identity, want $want"
  fi
  note "$role $phase round $round handoff: Dispatch record $id, $word version $version, written by $daemon for the $role's session $session${commit:+; pushed tip $commit authored and committed by $identity}"
}
assert_round_handoff() {
  if [ "$(review_round "$1")" != "$2" ] || [ -z "$(role_handoff "$1" implementer testing reviewing)" ]; then
    fail "$1 reached testing without the implementer's implementing round $2 handoff"
  fi
}
