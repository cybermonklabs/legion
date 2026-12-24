# shellcheck shell=bash disable=SC2154,SC2034

train_app_id=5341240

train_require_inputs() {
  [[ ${SINGLE_NODE_REPOSITORY:-} =~ ^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9_.-]+$ ]] ||
    fail 'SINGLE_NODE_REPOSITORY must name an isolated, merge-bot-protected test repository (owner/name)'
  [[ ${SINGLE_NODE_REPOSITORY,,} != sjawhar/legion-smoke ]] ||
    fail 'SINGLE_NODE_REPOSITORY must not be the shared single-node smoke repository'
  [[ ${SINGLE_NODE_IMPLEMENT_APP_ID:-} =~ ^[1-9][0-9]*$ && $SINGLE_NODE_IMPLEMENT_APP_ID != "$train_app_id" ]] ||
    fail 'SINGLE_NODE_IMPLEMENT_APP_ID must be set and distinct from the merge-bot App'
  [[ ${SINGLE_NODE_TRAIN_APP_CLIENT_ID:-} =~ ^[a-zA-Z0-9.]+$ ]] ||
    fail 'SINGLE_NODE_TRAIN_APP_CLIENT_ID must name the merge-bot GitHub App client ID'
  [[ -f ${SINGLE_NODE_TRAIN_APP_KEY_FILE:-} && -r $SINGLE_NODE_TRAIN_APP_KEY_FILE && -s $SINGLE_NODE_TRAIN_APP_KEY_FILE ]] ||
    fail 'SINGLE_NODE_TRAIN_APP_KEY_FILE must name a readable, nonempty PEM file for the merge-bot App'
  [[ ${SINGLE_NODE_TRAIN_INSTALLATION_ID:-} =~ ^[1-9][0-9]*$ ]] ||
    fail 'SINGLE_NODE_TRAIN_INSTALLATION_ID must name the merge-bot App installation on the test repository'
  [[ -n ${SINGLE_NODE_TRAIN_BROKER_URL:-} ]] || fail 'SINGLE_NODE_TRAIN_BROKER_URL is required'
  [[ -n ${SINGLE_NODE_TRAIN_BROKER_PROXY_URL:-} ]] || fail 'SINGLE_NODE_TRAIN_BROKER_PROXY_URL is required'
  [[ -f ${SINGLE_NODE_TRAIN_BROKER_CA_FILE:-} && -r $SINGLE_NODE_TRAIN_BROKER_CA_FILE && -s $SINGLE_NODE_TRAIN_BROKER_CA_FILE ]] ||
    fail 'SINGLE_NODE_TRAIN_BROKER_CA_FILE must name a readable, nonempty airlock CA certificate file'
  local profile
  local -a supplied=()
  read -r -a supplied <<<"${SINGLE_NODE_TRAIN_PROFILES:-}"
  for profile in GITHUB_MERGE_BOT_STAGE GITHUB_MERGE_BOT_STAGE_WORKFLOWS GITHUB_MERGE_BOT_LAND \
    GITHUB_MERGE_BOT_LAND_WORKFLOWS GITHUB_DISPATCH_CHECKS; do
    [[ " ${supplied[*]} " == *" $profile "* ]] || fail "SINGLE_NODE_TRAIN_PROFILES must include $profile, a profile Dispatch requests in land mode"
  done
}

train_github_read() {
  timeout 120 gh api "$1"
}

train_app_read() {
  local -
  set +x
  local now jwt signature
  now=$(date +%s) || return
  jwt=$(jq -cn '{alg:"RS256",typ:"JWT"}' | train_base64url) || return
  local claims
  claims=$(jq -cn --arg iss "$SINGLE_NODE_TRAIN_APP_CLIENT_ID" --argjson now "$now" \
    '{iss:$iss,iat:($now-60),exp:($now+480)}' | train_base64url) || return
  jwt+=.$claims
  signature=$(printf '%s' "$jwt" | openssl dgst -sha256 -sign "$SINGLE_NODE_TRAIN_APP_KEY_FILE" | train_base64url) || return
  printf 'Authorization: Bearer %s.%s\n' "$jwt" "$signature" |
    curl -fsS --max-time 20 -H @- -H 'Accept: application/vnd.github+json' "https://api.github.com/$1"
}

train_base64url() {
  base64 -w0 | tr '+/' '-_' | tr -d '='
}

train_preflight() {
  local repository=$SINGLE_NODE_REPOSITORY metadata rules escaped app installation open_pulls
  metadata=$(train_github_read "repos/$repository") || fail "cannot read test repository $repository"
  jq -e --arg repo "${repository,,}" '(.full_name | ascii_downcase) == $repo and .allow_squash_merge == true' \
    <<<"$metadata" >/dev/null || fail "$repository must allow squash merges"
  train_base=$(jq -er '.default_branch | strings | select(length > 0)' <<<"$metadata") ||
    fail "cannot read the default branch of $repository"
  escaped=$(jq -nr --arg branch "$train_base" '$branch | @uri')
  rules=$(train_github_read "repos/$repository/rules/branches/$escaped") ||
    fail "cannot read the effective rules for $repository:$train_base"
  jq -e 'type == "array" and any(.[]; .type == "merge_queue")' <<<"$rules" >/dev/null &&
    fail "$repository:$train_base uses GitHub's native merge queue, not the merge bot"
  jq -e --argjson app "$train_app_id" '[.[] | select(.type == "required_status_checks") |
    .parameters.required_status_checks[] | select(.context == "merge-bot") | .integration_id] | unique == [$app]' \
    <<<"$rules" >/dev/null || fail "$repository:$train_base has no rule that requires merge-bot from App $train_app_id alone"
  app=$(train_app_read app) || fail 'cannot read the merge-bot App with the supplied client ID and key'
  train_app_login=$(jq -er --argjson app "$train_app_id" 'select(.id == $app) | .slug | strings | select(length > 0) | . + "[bot]"' <<<"$app") ||
    fail "the supplied App key does not identify merge-bot App $train_app_id"
  installation=$(train_app_read "repos/$repository/installation") ||
    fail "cannot read the merge-bot App installation on $repository"
  jq -e --arg id "$SINGLE_NODE_TRAIN_INSTALLATION_ID" --argjson app "$train_app_id" '
    (.id | tostring) == $id and .app_id == $app and .suspended_at == null' <<<"$installation" >/dev/null ||
    fail "merge-bot App installation $SINGLE_NODE_TRAIN_INSTALLATION_ID is not active on $repository"
  open_pulls=$(train_github_read "repos/$repository/pulls?state=open&per_page=1") ||
    fail "cannot tell whether $repository has open pull requests"
  jq -e 'type == "array" and length == 0' <<<"$open_pulls" >/dev/null ||
    fail "$repository already has an open pull request or its list could not be read"
}

start_train_worker() {
  local port log="$evidence/logs/merge_window.log"
  (cd "$source_root/packages/envoy" && go build -o "$work/merge-window" ./cmd/merge-window) ||
    fail "could not build the selected checkout's merge-window worker"
  MERGE_WINDOW_LISTEN=127.0.0.1:0 MERGE_WINDOW_GIT_DIR="$work/merge-window-git" \
    MERGE_WINDOW_ORIGIN=https://github.com MERGE_WINDOW_PARALLEL=1 start_process merge_window "$work/merge-window"
  await_start merge_window "$merge_window_pid" 60 'the merge-window worker to listen' \
    report_port "$log" '127\.0\.0\.1:'
  port=$(report_port "$log" '127\.0\.0\.1:') || fail "the merge-window worker reported no port in $log"
  train_worker_url=http://127.0.0.1:$port
}

train_start_dispatch() {
  local -
  set +x
  local mode=$1 pem
  [[ $mode == land || $mode == off ]] || fail 'the train boot mode must be land or off'
  start_train_worker
  pem=$(<"$SINGLE_NODE_TRAIN_APP_KEY_FILE") || fail 'cannot read SINGLE_NODE_TRAIN_APP_KEY_FILE'
  DISPATCH_APP_CLIENT_ID="$SINGLE_NODE_TRAIN_APP_CLIENT_ID" DISPATCH_APP_ID="$train_app_id" \
    DISPATCH_APP_SLUG="${train_app_login%\[bot\]}" DISPATCH_APP_PEM_B64="$pem" \
    DISPATCH_GITHUB_API_BASE=https://api.github.com DISPATCH_MERGE_GROUP_CANCELS= \
    DISPATCH_MERGE_WINDOW_REPOS="$SINGLE_NODE_REPOSITORY" DISPATCH_MERGE_WINDOW_WORKER_URL="$train_worker_url" \
    DISPATCH_MERGE_BOT_MODES="$SINGLE_NODE_REPOSITORY=$mode" DISPATCH_MERGE_BOT_GROUP_SIZES="$SINGLE_NODE_REPOSITORY=1" \
    DISPATCH_BROKER_URL="$SINGLE_NODE_TRAIN_BROKER_URL" DISPATCH_BROKER_PROXY_URL="$SINGLE_NODE_TRAIN_BROKER_PROXY_URL" \
    DISPATCH_BROKER_CA_FILE="$SINGLE_NODE_TRAIN_BROKER_CA_FILE" \
    start_scratch_dispatch "$kit/envoy-dispatch"
}

train_remove_stage_refs() {
  local refs ref sha found after log=$evidence/logs/train-cleanup.log
  refs=$(docker exec -i "$rig_postgres_id" psql -X -U legion -d dispatch -tA -F $'\t' -v ON_ERROR_STOP=1 -v repo="$repo" 2>>"$log" <<'SQL'
select p.ref, s.sha from merge_bot_staging_pushes p join merge_bot_stagings s on s.repo=p.repo and s.id=p.staging
where p.repo = :'repo' order by p.ref;
SQL
  ) || return
  [[ -n $refs ]] || return 0
  while IFS=$'\t' read -r ref sha; do
    [[ $ref =~ ^automation/merge-bot/[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$ &&
      $sha =~ ^[0-9a-f]{40}$ ]] || { echo 'the train journal returned a ref without a run-owned staging name and head' >>"$log"; return 1; }
    found=$(train_github_read "repos/$repo/git/matching-refs/heads/$ref" | jq -er --arg full "refs/heads/$ref" '
      arrays | map(select(.ref == $full)) | if length == 0 then "absent" else .[0].object.sha end' 2>>"$log") || return
    [[ $found == absent ]] && continue
    [[ $found == "$sha" ]] || { echo "$ref no longer points to the recorded staging head; not deleting it" >>"$log"; return 1; }
    timeout 120 gh api -X DELETE "repos/$repo/git/refs/heads/$ref" >>"$log" 2>&1 || return
    after=$(train_github_read "repos/$repo/git/matching-refs/heads/$ref") || return
    jq -e --arg full "refs/heads/$ref" 'type == "array" and all(.[]; .ref != $full)' <<<"$after" >>"$log" ||
      { echo "$ref is still present or could not be read" >>"$log"; return 1; }
  done <<<"$refs"
}
