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
  jq -n --arg request "$request" --arg attempt "$attempt" --arg role "$role" "$@" >"$out/$name-$attempt.new"
  mv "$out/$name-$attempt.new" "$out/$name-$attempt.json"
}

case ${1:-} in
  launch)
    shift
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
    [[ $role == reviewer && $2 =~ ^[a-f0-9-]{36}$ ]] || exit 2
    report=$(timeout 120 dispatch work read --issue "$LEGION_ISSUE" | jq -ce --arg id "$2" '[.reports[] | select(.report_id == $id)] | select(length == 1) | .[0]')
    record prior --argjson report "$report" '{request:$request,attempt:$attempt,report:$report}'
    printf '%s\n' "$report"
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
    [[ $role == merger && $2 =~ ^[1-9][0-9]*$ && $3 =~ ^[0-9a-f]{40}$ ]] || exit 2
    : "${request:?}" "${attempt:?}"
    repo=$(<"$out/repo")
    if [[ -f "$out/right-pr-number" && $(<"$out/right-pr-number") == "$2" ]]; then
      hold right-carry
    fi
    binding=$(timeout 120 dispatch work read --issue "$LEGION_ISSUE" | jq -ce --arg repo "${repo,,}" --argjson number "$2" '
      .delivery_set | select(.obsolete == false and any(.pull_requests[]; (.repo | ascii_downcase) == $repo and .number == $number))
    ')
    record merge --arg head "$3" --argjson number "$2" --argjson binding "$binding" \
      '{request:$request,attempt:$attempt,head:$head,number:$number,binding:$binding}'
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
