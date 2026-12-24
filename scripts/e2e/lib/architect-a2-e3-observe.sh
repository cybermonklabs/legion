#!/usr/bin/env bash
# shellcheck disable=SC2016
set -euo pipefail
out=${LEGION_E2E_RUN:?}/e3-worker
role=${LEGION_ROLE:-}
request=${LEGION_SESSION_REQUEST_ID:-}
attempt=${LEGION_SESSION_ATTEMPT:-}

hold() {
  local until=$((SECONDS + ${2:-900}))
  until [ -f "$out/release-$1" ]; do
    (( SECONDS < until )) || { printf 'UNKNOWN: no release for %s\n' "$1" >&2; return 1; }
    sleep 0.5
  done
}

record() {
  local name=$1
  shift
  jq -n --arg request "$request" --arg attempt "$attempt" --arg role "$role" "$@" >"$out/$name-$attempt.new" || return
  mv "$out/$name-$attempt.new" "$out/$name-$attempt.json"
}

review_inputs() {
  while (($# > 1)); do
    if [[ $1 == --append-system-prompt ]]; then
      [[ $2 == "$LEGION_E2E_RUN/"* && -r $2 ]] || return 1
      record review-inputs --rawfile prompt "$2" '
        ($prompt | split("\n## Your work\n") | .[1] // error("no runtime work prompt") |
          split("\n## ")[0] | split("\n### Inputs\n") | .[1] // "" | split("\n")) as $inputs |
        {request:$request,attempt:$attempt,inputs:$inputs}
      '
      return
    fi
    shift
  done
  return 1
}

case ${1:-} in
  launch)
    shift
    if [[ $role == reviewer && -n $request && -n $attempt ]]; then
      review_inputs "$@" || printf 'UNKNOWN: could not record the reviewer launch inputs\n' >&2
    fi
    if [[ $role == merger && -n $request && ! -f $out/release-merger-launch ]]; then
      record "merger-launch" '{request:$request,attempt:$attempt,role:$role}'
      hold merger-launch 110
    fi
    exec "$@"
    ;;
  accept)
    source=$(<"$out/source")
    exec bun "$(<"$out/dispatch-helper")" "$source" "$@"
    ;;
  mismatch)
    [[ $role == architect && $2 =~ ^[a-f0-9-]{36}$ ]] || exit 2
    after=0
    while :; do
      page=$(timeout 120 dispatch api --path "/api/v1/issues/$LEGION_ISSUE/events?after=$after&limit=200")
      fact=$(jq -ce --arg id "$2" '[.[] | select(.type == "session.fact_recorded") | (.payload.payload // .payload) |
        select(.request_id == $id and .state == "failed" and .cause == "checkout_mismatch")] | first // empty' <<<"$page") || fact=
      if [ -n "$fact" ]; then
        record mismatch --argjson fact "$fact" '$fact | {request:.request_id,attempt:.session_attempt,state,cause}'
        printf '%s\n' "$fact"
        break
      fi
      next=$(jq -er --argjson after "$after" 'select(length == 200) | .[-1].seq | select(. > $after)' <<<"$page")
      after=$next
    done
    ;;
  attach)
    : "${request:?}" "${attempt:?}"
    slot=$2
    case "$slot:$role" in
      left-review:reviewer | left-test:tester) release=left ;;
      right-implement:implementer) release=right ;;
      right-review:reviewer) release=right-review ;;
      left-fix:implementer) release=fix ;;
      right-test:tester) release=right-test ;;
      right-fix:implementer) release=right-fix ;;
      left-own-test:tester) release=left-own-test ;;
      *) exit 2 ;;
    esac
    target=
    if [ -n "${LEGION_CHECKOUT_TARGET:-}" ]; then
      target=$(git rev-parse --verify "$LEGION_CHECKOUT_TARGET^{commit}")
    fi
    record "$slot" --arg slot "$slot" --arg directory "$(pwd -P)" --arg inode "$(stat -Lc '%d:%i' .)" \
      --arg target "$target" --arg target_ref "${LEGION_CHECKOUT_TARGET:-}" --arg round "${LEGION_REVIEW_ROUND_ID:-}" \
      --arg head "$(git rev-parse HEAD)" \
      --arg branch "$(git symbolic-ref -q HEAD || true)" --argjson pid "$$" \
      '{slot:$slot,role:$role,request:$request,attempt:$attempt,directory:$directory,inode:$inode,target:$target,target_ref:$target_ref,
        head:$head,branch:$branch,round:$round,pid:$pid}'
    hold "$release"
    ;;
  pushed)
    [[ $role == implementer && $2 =~ ^[0-9a-f]{40}$ ]] || exit 2
    record left-pushed --arg head "$2" '{request:$request,attempt:$attempt,head:$head}'
    hold left-after
    ;;
  prior)
    [[ $role == reviewer && $2 =~ ^[a-f0-9-]{36}$ && $3 =~ ^[a-f0-9]{40}$ ]] || exit 2
    : "${request:?}" "${attempt:?}" "${LEGION_REVIEW_HEAD:?}"
    timeout 120 legion review-read diff "$3" >"$out/prior-$attempt.diff" 2>"$out/prior-$attempt.stderr"
    decision=$(<"$out/prior-$attempt.stderr")
    record prior --arg report_id "$2" --arg previous "$3" --arg head "$LEGION_REVIEW_HEAD" --arg decision "$decision" \
      '{request:$request,attempt:$attempt,report_id:$report_id,previous:$previous,head:$head,decision:$decision}'
    printf '%s\n' "$decision" >&2
    cat "$out/prior-$attempt.diff"
    [[ $decision == "legion review-read diff: incremental diff from the previous head $3" ]]
    ;;
  review)
    [[ $role == reviewer && $2 =~ ^[1-9][0-9]*$ && $3 =~ ^[0-9a-f]{40}$ ]] || exit 2
    : "${request:?}" "${attempt:?}" "${LEGION_REVIEW_ROUND_ID:?}"
    repo=$(<"$out/repo")
    review=$(timeout 120 legion gh api --method POST "repos/$repo/pulls/$2/reviews" \
      -f commit_id="$3" -f event=COMMENT -f body="${4:?}")
    record review --arg round "$LEGION_REVIEW_ROUND_ID" --argjson number "$2" --argjson review "$review" \
      '{request:$request,attempt:$attempt,round:$round,number:$number,review_id:$review.id,head:$review.commit_id,login:$review.user.login}'
    printf '%s\n' "$review" | jq -er .html_url
    ;;
  merge)
    [[ $role == merger && $2 =~ ^[1-9][0-9]*$ && $3 =~ ^[a-f0-9]{40}$ && $4 =~ ^[1-9][0-9]*$ ]] || exit 2
    : "${request:?}" "${attempt:?}"
    repo=$(<"$out/repo")
    if [[ -f "$out/right-pr-number" && $(<"$out/right-pr-number") == "$2" ]]; then
      hold right-carry
    fi
    record merge --arg head "$3" --argjson number "$2" --argjson binding_revision "$4" \
      '{request:$request,attempt:$attempt,head:$head,number:$number,binding_revision:$binding_revision}'
    exec timeout 120 legion gh pr merge "$2" --repo "$repo" --match-head-commit "$3" --squash
    ;;
  retry)
    [[ $role == implementer && $2 =~ ^[1-9][0-9]*$ && $3 =~ ^[1-9][0-9]*$ && $4 =~ ^[a-f0-9]{40}$ ]] || exit 2
    : "${request:?}" "${attempt:?}"
    repo=$(<"$out/repo")
    head=$(git rev-parse "${LEGION_CHECKOUT_TARGET:?}^{commit}")
    [ "$head" = "$4" ] || exit 2
    started=$(date -u +%s.%N)
    status=0
    response=$(timeout 120 legion gh run rerun "$2" --repo "$repo" --job "$3" 2>&1) || status=$?
    record retry --arg head "$head" --argjson run "$2" --argjson job "$3" --argjson status "$status" \
      --argjson started "$started" --arg response "$response" \
      '{request:$request,attempt:$attempt,head:$head,run:$run,job:$job,started:$started,status:$status,response:$response}'
    printf '%s\n' "$response"
    exit "$status"
    ;;
  content)
    [[ $role == tester && $2 =~ ^(left|right)$ && $3 =~ ^[0-9a-f]{40}$ ]] || exit 2
    : "${request:?}" "${attempt:?}"
    side=$2 head=$3
    expected="$side $LEGION_ISSUE"
    git cat-file -e "$head^{commit}"
    actual=$(git show "$head:runs/$LEGION_ISSUE/$side.txt" 2>/dev/null || true)
    verdict=fail control=fail
    if git show "$head:runs/$LEGION_ISSUE/$side.txt" 2>/dev/null | cmp -s - <(printf '%s\n' "$expected (wrong)"); then
      control=pass
    fi
    if git show "$head:runs/$LEGION_ISSUE/$side.txt" 2>/dev/null | cmp -s - <(printf '%s\n' "$expected"); then
      verdict=pass
    fi
    record "content-$side" --arg side "$side" --arg head "$head" --arg actual "$actual" --arg verdict "$verdict" --arg control "$control" \
      '{role:$role,request:$request,attempt:$attempt,side:$side,head:$head,actual:$actual,verdict:$verdict,control:$control}'
    printf 'Content at %s: %s; deliberately wrong expectation: %s\n' "$head" "$verdict" "$control"
    [[ $verdict == pass && $control == fail ]]
    ;;
  *) exit 2 ;;
esac
