# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read


dispatch_url() { printf '%s' "$dispatch_base"; }
dispatch_get() {
  curl -sS --fail-with-body --max-time 20 -H "@$work/dispatch-auth-header" "$(dispatch_url)/api/${2:-v1}/$1"
}
dispatch_get_v2() {
  curl -sS --fail-with-body --max-time 20 -H "@$work/dispatch-auth-header" "$(dispatch_url)/api/v2/$1"
}
issue_close_read() { dispatch_get_v2 "issues/$1/close"; }
dispatch_steps() {
  local page
  page=$(dispatch_get_v2 "issues/$1/step-tasks?limit=200") || return 1
  jq -c --arg issue "$1" '(.items // []) as $tasks
    | if .total > ($tasks | length) then error("\($issue) has \(.total) step tasks, more than one page holds")
      else {issue: $issue, tasks: $tasks} end' <<<"$page"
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
  dispatch_human POST /api/v2/issues "$payload" | jq -er .key
}
smoke_spec() {
  printf '%s\n' "## Summary" "" \
    "A Legion smoke proof. Make one tiny, concrete one-file change in \`$repo\`: add one new Markdown file under \`smoke/\` holding a single line that names this issue." "" \
    "## Scope" "" \
    "A review of the pull request may ask for one more line appended to that same file; that is in scope. Nothing else changes."
}
set_status() { dispatch_human PATCH "/api/v2/issues/$1" "$(jq -cn --arg status "$2" '{status:$status}')" >/dev/null; }

daemon_state() { "$work/legion" state --json --config "$work/legion.yaml"; }
claims_list() { "$work/legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token"; }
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

architect_is_live() { issue_worker_live "$1" architect; }

case ${BASH_SOURCE[0]} in */*) workflow_lib=${BASH_SOURCE[0]%/*} ;; *) workflow_lib=. ;; esac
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
