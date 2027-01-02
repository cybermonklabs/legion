#!/usr/bin/env bash
set -Eeuo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

self=${0##*/}

fail() {
  echo "$self: $1" >&2
  exit 1
}

usage() {
  echo "usage: multi-repo-acceptance.sh <observation> [args...]" >&2
  echo "  record-head <T>" >&2
  echo "  children <parent KEY>" >&2
  echo "  branch-base <T child KEY>" >&2
  echo "  pin <C> <T merge sha>" >&2
  echo "  done <KEY>..." >&2
  echo "  negative pr-in-x before <T child KEY>" >&2
  echo "  negative pr-in-x after <run id> <T child KEY>" >&2
  echo "  negative no-repo <KEY>" >&2
  echo "  negative repo-edit before <child KEY>" >&2
  echo "  negative repo-edit after <run id> <child KEY>" >&2
  exit 2
}

validate_argv() {
  [ "$#" -ge 1 ] || usage
  case "$1" in
    record-head | children | branch-base) [ "$#" = 2 ] || usage ;;
    pin) [ "$#" = 3 ] || usage ;;
    done) [ "$#" -ge 2 ] || usage ;;
    negative)
      [ "$#" -ge 2 ] || usage
      case "$2" in
        pr-in-x | repo-edit)
          case "${3:-}" in
            before) [ "$#" = 4 ] || usage ;;
            after) [ "$#" = 5 ] || usage ;;
            *) usage ;;
          esac
          ;;
        no-repo) [ "$#" = 3 ] || usage ;;
        *) usage ;;
      esac
      ;;
    *) usage ;;
  esac
  local keys=() arg
  case "$1" in
    children | branch-base) keys=("$2") ;;
    done) keys=("${@:2}") ;;
    negative) keys=("${!#}") ;;
  esac
  for arg in "${keys[@]+"${keys[@]}"}"; do
    [[ $arg =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]] || {
      echo "usage: $(printf '%q' "$arg") is not an issue key (PROJECT-123)" >&2
      exit 2
    }
  done
}
validate_argv "$@"

require_env() {
  local name=$1 what=$2
  [ -n "${!name:-}" ] || fail "$name is unset: $what (an operator input, never a literal here)"
}

require_env LEGION_E2E_REPO_T "the toolchain repository, owner/name"
require_env LEGION_E2E_REPO_C "the consumer repository, owner/name"
require_env LEGION_E2E_PIN_FILE "the path inside the consumer repository that names the toolchain's pinned commit"
require_env LEGION_E2E_REPO_X "the negative control's repository, owner/name"
require_env LEGION_E2E_DAEMON_URL "the daemon's API root"
require_env LEGION_E2E_DAEMON_TOKEN_FILE "a bearer the daemon's state route admits: its operator_token_file or its state_token_file"
require_env DISPATCH_URL "Dispatch's own API root"
require_env DISPATCH_TOKEN_FILE "the Dispatch bearer token file"
require_env MULTIREPO_EVIDENCE_DIR "where this run's observation evidence is kept"

repo_shape_re='^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$'
for name in LEGION_E2E_REPO_T LEGION_E2E_REPO_C LEGION_E2E_REPO_X; do
  [[ ${!name} =~ $repo_shape_re ]] || fail "$name is $(printf '%q' "${!name}"), not an owner/name repository"
done

lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }

repo_t=$(lower "$LEGION_E2E_REPO_T") repo_c=$(lower "$LEGION_E2E_REPO_C")
repo_x=$(lower "$LEGION_E2E_REPO_X")

[ "$repo_t" != "$repo_c" ] || fail "LEGION_E2E_REPO_T and LEGION_E2E_REPO_C both name $LEGION_E2E_REPO_T (case-insensitively): the observations need distinct repositories"
[ "$repo_t" != "$repo_x" ] || fail "LEGION_E2E_REPO_T and LEGION_E2E_REPO_X both name $LEGION_E2E_REPO_T (case-insensitively): the observations need distinct repositories"
[ "$repo_c" != "$repo_x" ] || fail "LEGION_E2E_REPO_C and LEGION_E2E_REPO_X both name $LEGION_E2E_REPO_C (case-insensitively): the observations need distinct repositories"

for tool in curl jq gh; do
  command -v "$tool" >/dev/null || fail "$tool is required and is not on PATH"
done

mkdir -p "$MULTIREPO_EVIDENCE_DIR"

healthz_file=$(mktemp "$MULTIREPO_EVIDENCE_DIR/healthz.XXXXXX")
healthz_status=$(curl -sS -o "$healthz_file" -w '%{http_code}' --max-time 15 "$LEGION_E2E_DAEMON_URL/healthz" 2>/dev/null) || healthz_status=000
healthz_body=$(cat "$healthz_file" 2>/dev/null || true)
rm -f "$healthz_file"
if [ "$healthz_status" = 200 ] && printf '%s' "$healthz_body" | jq -e '.status == "ok"' >/dev/null 2>&1; then
  :
else
  fail "LEGION_E2E_DAEMON_URL $LEGION_E2E_DAEMON_URL is not a Legion daemon: GET /healthz answered $healthz_status $healthz_body"
fi

dispatch_token=$(cat "$DISPATCH_TOKEN_FILE") || fail "could not read DISPATCH_TOKEN_FILE"
[ -n "$dispatch_token" ] || fail "DISPATCH_TOKEN_FILE is empty"
daemon_token=$(cat "$LEGION_E2E_DAEMON_TOKEN_FILE") || fail "could not read LEGION_E2E_DAEMON_TOKEN_FILE"
[ -n "$daemon_token" ] || fail "LEGION_E2E_DAEMON_TOKEN_FILE is empty"

arm_signal_traps() {
  trap 'cleanup; exit 130' INT
  trap 'cleanup; exit 143' TERM
}

curl_configs=''
cleanup() {
  rm -rf -- ${curl_configs:+"$curl_configs"}
}
trap cleanup EXIT
arm_signal_traps

curl_configs=$(mktemp -d -p /dev/shm multi-repo-acceptance.XXXXXXXX) ||
  fail "could not make a private directory in /dev/shm for the bearer tokens"
dispatch_curl_config=$curl_configs/dispatch
daemon_curl_config=$curl_configs/daemon
(
  umask 077
  printf 'header = "Authorization: Bearer %s"\n' "$dispatch_token" >"$dispatch_curl_config"
  printf 'header = "Authorization: Bearer %s"\n' "$daemon_token" >"$daemon_curl_config"
)

raw_fetch() {
  local file=$1 label=$2
  shift 2
  local tmp
  tmp=$(mktemp "$file.XXXXXX") || fail "could not create a temporary file for $file"
  local quoted_tmp
  quoted_tmp=$(printf '%q' "$tmp")
  # shellcheck disable=SC2064 # intentional: $quoted_tmp must bake in now, not re-resolve at the
  trap "rm -f $quoted_tmp; cleanup; exit 130" INT
  # shellcheck disable=SC2064
  trap "rm -f $quoted_tmp; cleanup; exit 143" TERM
  local status=0
  "$@" >"$tmp" || status=$?
  if [ "$status" -eq 0 ] && ! mv -f "$tmp" "$file"; then
    status=2
  fi
  arm_signal_traps
  case $status in
    0) ;;
    2)
      rm -f "$tmp"
      fail "$label: could not write $file"
      ;;
    *)
      rm -f "$tmp"
      fail "$label: failed"
      ;;
  esac
}

state_raw() {
  local observation=$1
  local file="$MULTIREPO_EVIDENCE_DIR/$observation-state.raw"
  raw_fetch "$file" "GET $LEGION_E2E_DAEMON_URL/legion/v1/state" curl -sS --fail --max-time 30 -K "$daemon_curl_config" "$LEGION_E2E_DAEMON_URL/legion/v1/state"
  printf '%s' "$file"
}

dispatch_issue_raw() {
  local observation=$1 key=$2
  local file="$MULTIREPO_EVIDENCE_DIR/$observation-dispatch-issue-$key.raw"
  raw_fetch "$file" "GET $DISPATCH_URL/api/v1/issues/$key" curl -sS --fail --max-time 30 -K "$dispatch_curl_config" "$DISPATCH_URL/api/v1/issues/$key"
  printf '%s' "$file"
}

dispatch_events_raw() {
  local observation=$1 key=$2
  local file="$MULTIREPO_EVIDENCE_DIR/$observation-dispatch-events-$key.raw"
  raw_fetch "$file" "GET $DISPATCH_URL/api/v1/issues/$key/events" curl -sS --fail --max-time 30 -K "$dispatch_curl_config" \
    "$DISPATCH_URL/api/v1/issues/$key/events?order=desc&limit=200"
  printf '%s' "$file"
}

issue_project() { printf '%s' "${1%%-*}"; }

summary() {
  local name=$1 text=$2
  printf '%s' "$text" >"$MULTIREPO_EVIDENCE_DIR/$name.txt"
  printf '%s' "$text"
}

check() {
  local name=$1 ok=$2
  if [ "$ok" = 1 ]; then
    printf 'CHECK %s: PASS\n' "$name"
  else
    printf 'CHECK %s: FAIL\n' "$name" >&2
    exit 1
  fi
}

sha_re='^[0-9a-f]{40}$'

urlpath() {
  jq -rn --arg v "$1" '$v | @uri | gsub("%2F"; "/")'
}

default_branch() {
  local repo=$1 branch
  branch=$(gh api "repos/$repo" --jq .default_branch) || fail "gh api repos/$repo failed"
  [ -n "$branch" ] || fail "repos/$repo reports an empty default_branch"
  printf '%s' "$branch"
}

record_head() {
  local repo=$1 default sha ok=1
  [ "$(lower "$repo")" = "$repo_t" ] || fail "record-head's repository argument $repo is not LEGION_E2E_REPO_T ($LEGION_E2E_REPO_T)"
  default=$(default_branch "$repo")
  sha=$(gh api "repos/$repo/branches/$(urlpath "$default")" --jq .commit.sha) || fail "gh api repos/$repo/branches/$default failed"
  [[ $sha =~ $sha_re ]] || { ok=0; sha=""; }
  summary record-head "repo: $repo
default branch: $default
head: $sha
" >/dev/null
  echo "$sha"
  check record-head "$ok"
}

children() {
  local parent=$1 parent_file keys key child_file d_repo state_file s_repo saw_t=0 saw_c=0 mismatch=0 out=""
  parent_file=$(dispatch_issue_raw children "$parent")
  keys=$(jq -r '.children[].key' "$parent_file")
  [ -n "$keys" ] || fail "children: $parent has no children on Dispatch"
  state_file=$(state_raw children)
  while IFS= read -r key; do
    [ -n "$key" ] || continue
    child_file=$(dispatch_issue_raw children "$key")
    d_repo=$(jq -r '.resolved_repo // "none"' "$child_file")
    s_repo=$(jq -r --arg k "$key" '.issues[$k].repo // "none"' "$state_file")
    out+="$key: dispatch=$d_repo state=$s_repo
"
    [ "$(lower "$d_repo")" = "$(lower "$s_repo")" ] || mismatch=1
    [ "$(lower "$d_repo")" != "$repo_t" ] || saw_t=1
    [ "$(lower "$d_repo")" != "$repo_c" ] || saw_c=1
  done <<<"$keys"
  summary children "$out" >/dev/null
  printf '%s' "$out"
  check children "$([ "$mismatch" = 0 ] && [ "$saw_t" = 1 ] && [ "$saw_c" = 1 ] && echo 1 || echo 0)"
}

branch_base() {
  local child=$1 default stored_head first_commit parent_sha ok=0
  [ -s "$MULTIREPO_EVIDENCE_DIR/record-head.txt" ] || fail "branch-base: run record-head first"
  stored_head=$(grep '^head: ' "$MULTIREPO_EVIDENCE_DIR/record-head.txt" | cut -d' ' -f2)
  [[ $stored_head =~ $sha_re ]] || fail "branch-base: the stored record-head is not a full commit id ($stored_head); record-head must have failed"
  default=$(default_branch "$LEGION_E2E_REPO_T")
  first_commit=$(gh api "repos/$LEGION_E2E_REPO_T/compare/$(urlpath "$default")...legion/$child" --jq '.commits[0].sha') ||
    fail "gh api repos/$LEGION_E2E_REPO_T/compare/$default...legion/$child failed"
  [[ $first_commit =~ $sha_re ]] || fail "branch-base: legion/$child's first commit on top of $default is not a full commit id ($first_commit)"
  parent_sha=$(gh api "repos/$LEGION_E2E_REPO_T/commits/$first_commit" --jq '.parents[0].sha') ||
    fail "gh api repos/$LEGION_E2E_REPO_T/commits/$first_commit failed"
  [[ $parent_sha =~ $sha_re ]] && [ "$parent_sha" = "$stored_head" ] && ok=1
  summary branch-base "child: $child
first commit: $first_commit
first parent: $parent_sha
record-head: $stored_head
" >/dev/null
  check branch-base "$ok"
}

pin() {
  local repo=$1 sha=$2 default content_file="$MULTIREPO_EVIDENCE_DIR/pin.txt" ok=0 pinned
  [ "$(lower "$repo")" = "$repo_c" ] || fail "pin's repository argument $repo is not LEGION_E2E_REPO_C ($LEGION_E2E_REPO_C)"
  [[ $sha =~ $sha_re ]] || fail "pin's merge-sha argument $(printf '%q' "$sha") is not a full 40-character commit id"
  default=$(default_branch "$repo")
  raw_fetch "$content_file.b64" "GET repos/$repo/contents/$LEGION_E2E_PIN_FILE" gh api "repos/$repo/contents/$LEGION_E2E_PIN_FILE?ref=$(urlpath "$default")" --jq .content
  base64 -d <"$content_file.b64" >"$content_file" || fail "pin: $LEGION_E2E_PIN_FILE's content is not valid base64"
  rm -f "$content_file.b64"
  [ -s "$content_file" ] || fail "pin: $LEGION_E2E_PIN_FILE on $repo@$default is empty"
  cat "$content_file"
  pinned=$(grep -oiE '[0-9a-f]{40,}' "$content_file" | tr 'A-F' 'a-f' | sort -u || true)
  [ "$pinned" = "$sha" ] && ok=1
  check pin "$ok"
}

done_check() {
  local key file out="" ok=1 status
  [ "$#" -gt 0 ] || fail "done: name at least one issue key"
  for key in "$@"; do
    file=$(dispatch_issue_raw "done" "$key")
    status=$(jq -r '.status' "$file")
    if [ "$status" = "done" ]; then
      out+="$key: done
"
    else
      out+="$key: $status
"
      ok=0
    fi
  done
  summary "done" "$out" >/dev/null
  printf '%s' "$out"
  check "done" "$ok"
}

run_id_re='^[A-Za-z0-9][A-Za-z0-9._-]*$'
validate_run_id() {
  local run_id=$1
  [[ $run_id =~ $run_id_re ]] || fail "run id $(printf '%q' "$run_id") is not a bare id (letters, digits, dot, dash, underscore, no leading dot)"
  case "$run_id" in
    *..*) fail "run id $(printf '%q' "$run_id") contains '..'" ;;
  esac
}

baseline_dir() {
  printf '%s/runs/%s' "$MULTIREPO_EVIDENCE_DIR" "$1"
}

baseline_capture() {
  local operation=$1 issue=$2 extra=$3
  local run_id project generation dir started_at payload
  run_id="${operation}-${issue}-$(date -u +%Y%m%dT%H%M%SZ)-$$-$RANDOM"
  project=$(issue_project "$issue")
  generation=$(jq -r '.generation // -1' <<<"$extra")
  dir=$(baseline_dir "$run_id")
  mkdir -p "$MULTIREPO_EVIDENCE_DIR/runs"
  mkdir "$dir" 2>/dev/null || fail "a baseline directory for run $run_id already exists; this should be impossible for a freshly minted run id"
  started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  payload=$(jq -n --arg run "$run_id" --arg op "$operation" --arg issue "$issue" --arg project "$project" \
    --arg daemon "$LEGION_E2E_DAEMON_URL" --arg started "$started_at" --argjson generation "$generation" --argjson extra "$extra" \
    '{run_id: $run, operation: $op, issue: $issue, project: $project, daemon_url: $daemon, started_at: $started, generation: $generation} + $extra')
  (
    set -o noclobber
    printf '%s' "$payload" >"$dir/baseline.json"
  ) 2>/dev/null || fail "the baseline file for run $run_id already exists; this should be impossible for a freshly minted run id"
  printf '%s' "$payload" >"$MULTIREPO_EVIDENCE_DIR/negative-$operation-$issue-$run_id.txt"
  echo "RUN_ID: $run_id"
  echo "BASELINE $operation-$issue: captured"
}

baseline_verify() {
  local observation=$1 operation=$2 issue=$3 run_id=$4
  validate_run_id "$run_id"
  local dir
  dir=$(baseline_dir "$run_id")
  [ -f "$dir/baseline.json" ] || fail "no baseline for run $run_id: run 'negative $operation before $issue' first"
  local baseline
  baseline=$(cat "$dir/baseline.json")
  local b_op b_issue b_daemon b_started b_project b_generation
  b_op=$(jq -r '.operation' <<<"$baseline")
  b_issue=$(jq -r '.issue' <<<"$baseline")
  b_daemon=$(jq -r '.daemon_url' <<<"$baseline")
  b_started=$(jq -r '.started_at' <<<"$baseline")
  b_project=$(jq -r '.project' <<<"$baseline")
  b_generation=$(jq -r '.generation' <<<"$baseline")
  [ "$b_op" = "$operation" ] || fail "run $run_id's baseline is for operation $b_op, not $operation: a foreign baseline"
  [ "$b_issue" = "$issue" ] || fail "run $run_id's baseline is for issue $b_issue, not $issue: a foreign baseline"
  [ "$b_project" = "$(issue_project "$issue")" ] || fail "run $run_id's baseline is for project $b_project, not $(issue_project "$issue"): a foreign baseline"
  [ "$b_daemon" = "$LEGION_E2E_DAEMON_URL" ] || fail "run $run_id's baseline is against $b_daemon, not $LEGION_E2E_DAEMON_URL: a foreign baseline"
  local started_epoch now_epoch
  started_epoch=$(date -u -d "$b_started" +%s 2>/dev/null) || fail "run $run_id's baseline has an unreadable started_at ($b_started)"
  now_epoch=$(date -u +%s)
  [ $((now_epoch - started_epoch)) -le 86400 ] || fail "run $run_id's baseline is more than 24h old (captured $b_started): too stale to trust; capture a fresh one with 'negative $operation before $issue'"
  local state_file now_generation
  state_file=$(state_raw "$observation")
  now_generation=$(jq -r --arg k "$issue" '.issues[$k].generation // -1' "$state_file")
  [ "$now_generation" = "$b_generation" ] || fail "run $run_id's baseline was taken at generation $b_generation; $issue is now generation $now_generation (a hand-over or re-admission since): capture a fresh baseline"
  printf '%s' "$baseline"
}

negative_issue_repo_of() {
  local observation=$1 control=$2 issue=$3 repo state_file
  state_file=$(state_raw "$observation")
  repo=$(jq -r --arg k "$issue" '.issues[$k].repo // "none"' "$state_file")
  { [ "$(lower "$repo")" = "$repo_t" ] || [ "$(lower "$repo")" = "$repo_c" ]; } ||
    fail "negative $control: $issue's recorded repository is $repo, neither T ($LEGION_E2E_REPO_T) nor C ($LEGION_E2E_REPO_C): not the recorded child this control needs"
  printf '%s' "$repo"
}

negative_pr_in_x() {
  local phase=$1
  if [ "$phase" = before ]; then
    local child=$2
    local repo
    repo=$(negative_issue_repo_of negative-pr-in-x-before pr-in-x "$child")
    local state_file
    state_file=$(state_raw negative-pr-in-x-before)
    local record generation
    record=$(jq --arg k "$child" '.issues[$k] // null' "$state_file")
    generation=$(jq -r --arg k "$child" '.issues[$k].generation // -1' "$state_file")
    local highest_pr
    highest_pr=$(gh api "repos/$LEGION_E2E_REPO_X/pulls?state=all&per_page=100" --jq '[.[].number] | max // 0') ||
      fail "gh api repos/$LEGION_E2E_REPO_X/pulls failed"
    local extra
    extra=$(jq -n --argjson record "$record" --argjson generation "$generation" --argjson highest "$highest_pr" \
      '{record: $record, generation: $generation, highest_pr: $highest}')
    baseline_capture pr-in-x "$child" "$extra"
    return
  fi
  local run_id=$2 child=$3
  local baseline b_highest b_record_repo
  baseline=$(baseline_verify negative-pr-in-x-after pr-in-x "$child" "$run_id")
  b_highest=$(jq -r '.highest_pr' <<<"$baseline")
  b_record_repo=$(jq -r '.record.repo // "none"' <<<"$baseline")

  local prs_file found_number
  prs_file="$MULTIREPO_EVIDENCE_DIR/negative-pr-in-x-after-$child-$run_id-pulls.raw"
  raw_fetch "$prs_file" "GET repos/$LEGION_E2E_REPO_X/pulls" gh api "repos/$LEGION_E2E_REPO_X/pulls?state=all&per_page=100"
  found_number=$(jq --arg ref "legion/$child" --argjson since "$b_highest" \
    '[.[] | select(.head.ref == $ref and .state == "closed" and .number > $since)] | length' "$prs_file")

  local state_file now_repo now_pr_repo ok=1
  state_file=$(state_raw negative-pr-in-x-after)
  now_repo=$(jq -r --arg k "$child" '.issues[$k].repo // "none"' "$state_file")
  now_pr_repo=$(jq -r --arg k "$child" '.issues[$k].pullRequest.repo // "none"' "$state_file")
  { [ -n "${found_number:-}" ] && [ "$found_number" -gt 0 ]; } 2>/dev/null || ok=0
  [ "$(lower "$now_repo")" = "$(lower "$b_record_repo")" ] || ok=0
  [ "$(lower "$now_pr_repo")" != "$repo_x" ] || ok=0

  summary "negative-pr-in-x-$child" "baseline: repo=$b_record_repo highest_pr(X)=$b_highest
now: daemon repo=$now_repo, pullRequest.repo=$now_pr_repo
closed pull requests on legion/$child in X numbered above $b_highest: $found_number
---
$(cat "$prs_file")
" >/dev/null
  check "negative-pr-in-x-$child" "$ok"
}

negative_no_repo() {
  local key=$1 ok=1 has
  local state_file
  state_file=$(state_raw negative-no-repo)
  has=$(jq -r 'if (.issues | type) != "object" then "invalid" else (.issues | has($k)) end' --arg k "$key" "$state_file")
  [ "$has" = "false" ] || ok=0

  local detail_file
  detail_file=$(dispatch_issue_raw negative-no-repo "$key")
  local resolved_repo
  resolved_repo=$(jq -r '.resolved_repo // "null"' "$detail_file")
  [ "$resolved_repo" = "null" ] || ok=0

  local events_file project daemon_actor
  events_file=$(dispatch_events_raw negative-no-repo "$key")
  project=$(issue_project "$key")
  daemon_actor="legion-daemon:$project"
  local none_note="Legion did not admit this issue: its repository resolves to none. Set its repository (the issue header's Repository picker, or dispatch issue-update --repo owner/name), or the default repository of project $project, in Dispatch, and move it to todo again."
  local latest_is_none
  latest_is_none=$(jq --arg actor "$daemon_actor" --arg none "$none_note" -f "$script_dir/lib/multi-repo-none-note.jq" "$events_file")
  [ "$latest_is_none" = "true" ] || ok=0

  summary "negative-no-repo-$key" "issues has($key): $has
resolved_repo: $resolved_repo
actor id the note must carry (named by its poster, not token-proved): $daemon_actor
latest daemon repository note is the none-note: $latest_is_none
" >/dev/null
  check "negative-no-repo-$key" "$ok"
}

negative_repo_edit() {
  local phase=$1
  if [ "$phase" = before ]; then
    local child=$2
    local repo
    repo=$(negative_issue_repo_of negative-repo-edit-before repo-edit "$child")
    local detail_file resolved_repo
    detail_file=$(dispatch_issue_raw negative-repo-edit-before "$child")
    resolved_repo=$(jq -r '.resolved_repo // "none"' "$detail_file")
    [ "$(lower "$resolved_repo")" != "$repo_x" ] || fail "negative repo-edit: $child already resolves to X ($resolved_repo) before any baseline; capture before only when the issue still resolves to T or C"
    local state_file generation
    state_file=$(state_raw negative-repo-edit-before)
    generation=$(jq -r --arg k "$child" '.issues[$k].generation // -1' "$state_file")
    local events_file last_seq
    events_file=$(dispatch_events_raw negative-repo-edit-before "$child")
    last_seq=$(jq '[.[].seq] | max // 0' "$events_file")
    local extra
    extra=$(jq -n --arg repo "$repo" --argjson generation "$generation" --argjson last_seq "$last_seq" \
      '{daemon_repo: $repo, generation: $generation, last_seq: $last_seq}')
    baseline_capture repo-edit "$child" "$extra"
    return
  fi
  local run_id=$2 child=$3
  local baseline b_repo b_last_seq
  baseline=$(baseline_verify negative-repo-edit-after repo-edit "$child" "$run_id")
  b_repo=$(jq -r '.daemon_repo' <<<"$baseline")
  b_last_seq=$(jq -r '.last_seq' <<<"$baseline")

  local state_file now_repo ok=1
  state_file=$(state_raw negative-repo-edit-after)
  now_repo=$(jq -r --arg k "$child" '.issues[$k].repo // "none"' "$state_file")
  [ "$(lower "$now_repo")" = "$(lower "$b_repo")" ] || ok=0

  local detail_file dispatch_repo_now
  detail_file=$(dispatch_issue_raw negative-repo-edit-after "$child")
  dispatch_repo_now=$(jq -r '.repo // "none"' "$detail_file")
  [ "$(lower "$dispatch_repo_now")" = "$repo_x" ] || ok=0

  local events_file edit_after
  events_file=$(dispatch_events_raw negative-repo-edit-after "$child")
  edit_after=$(jq --argjson since "$b_last_seq" --arg x "$repo_x" \
    '[.[] | select(.type=="issue.updated" and .seq > $since and ((.payload.repo // "") | ascii_downcase) == $x)] | length' "$events_file")
  { [ -n "${edit_after:-}" ] && [ "$edit_after" -gt 0 ]; } 2>/dev/null || ok=0

  local project daemon_actor opening lead has_note
  project=$(issue_project "$child")
  daemon_actor="legion-daemon:$project"
  opening="Legion did not move this issue off $b_repo: "
  lead=" Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on "
  has_note=$(jq --arg actor "$daemon_actor" --arg opening "$opening" --arg lead "$lead" --arg x "$repo_x" \
    -f "$script_dir/lib/multi-repo-kept-note.jq" "$events_file")
  [ "$has_note" = "true" ] || ok=0

  summary "negative-repo-edit-$child" "baseline: repo=$b_repo last_seq=$b_last_seq
now: daemon repo=$now_repo, Dispatch repo=$dispatch_repo_now
issue.updated events with seq above baseline naming X: $edit_after
daemon's kept-repository message present: $has_note
" >/dev/null
  check "negative-repo-edit-$child" "$ok"
}


case "$1" in
  record-head) record_head "$2" ;;
  children) children "$2" ;;
  branch-base) branch_base "$2" ;;
  pin) pin "$2" "$3" ;;
  done)
    shift
    done_check "$@"
    ;;
  negative)
    case "$2" in
      pr-in-x) negative_pr_in_x "$3" "${4:-}" "${5:-}" ;;
      no-repo) negative_no_repo "$3" ;;
      repo-edit) negative_repo_edit "$3" "${4:-}" "${5:-}" ;;
    esac
    ;;
esac
