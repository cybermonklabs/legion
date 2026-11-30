# shellcheck shell=bash disable=SC2154 # the driver that sources this file sets every variable it reads
# dispatch://INFRA-6597's issue-order cases (task t-accept; checks c-start-now and c-guidance-now):
# the independent half of an issue's start and merge order, on sjawhar/legion-smoke in the project
# LEGSMOKE. This file is sourced, never run. The driver that sources it is its host: it defines
# begin, note, pass and fail (which exits), the Dispatch and daemon helpers of lib/workflow.sh
# (new_issue, set_status, dispatch_get, dispatch_human, dispatch_events, daemon_state, state_file,
# until_true and the gate helpers), and the variables work, evidence, root, project and repo.
# Stage 3's STAGE3_SCENARIO=issue-order is one host: a branch-built Dispatch and daemon with their
# own PostgreSQL and NATS, which sets issue_order_scratch_dispatch=1 so the run numbers LEGSMOKE's
# issues in a range the live Dispatch does not hold (issue_order_seed_project). The release check
# runs the same cases through the SMOKE deployment's own daemon (INFRA-6597's verification).
#
# Each case is one checkpoint, `order-<case>`, and the host runs the cases STAGE3_ORDER_CASES names
# (every case when it is unset), in the order below:
#   listed-order       two root issues whose listed order is reversed both start while admission
#                      has room: a list order is no wait.
#   real-prerequisite  an issue blocked_by another does not start until the other is done, and
#                      starts once it is.
#   order-unavailable  a merge_after write for an issue whose repository has no enforced merge
#                      window (legion-smoke has none) is refused 409 MERGE_ORDER_UNAVAILABLE, and
#                      neither list changes.
#   stale-sequence     a conversion sent through the branch's `dispatch issue-update
#                      --expected-sequence` with a stale sequence is refused whole (409
#                      ISSUE_CHANGED), and neither list changes.
#   architect-start    a root architect turn and a child architect turn, on real models with the
#                      branch's prompts, plan one tree: B needs A's finished work (B gets
#                      blocked_by A), C and D only share a listed order (no link between them), and
#                      E keeps its apply-only blocked_by link to F.
# A selection must name listed-order, real-prerequisite or architect-start: the host's closing
# checks read the agent turns those start, and a run with none has nothing for them to read.
# The activated half (merge order held by the merge window, its notices, rank inheritance, queued
# work) is STAGE3_SCENARIO=issue-order-queue, which needs INFRA-6534's evaluator, conflict worker
# and an approved queue test bed, and which Stage 3 refuses as BLOCKED until they exist.

issue_order_all_cases=(listed-order real-prerequisite order-unavailable stale-sequence architect-start)

# issue_order_selected CASE: whether STAGE3_ORDER_CASES names CASE.
issue_order_selected() {
  local wanted
  for wanted in "${issue_order_cases[@]}"; do [ "$wanted" = "$1" ] && return 0; done
  return 1
}

# issue_order_parse_cases reads STAGE3_ORDER_CASES (a comma list, every case when unset) into
# issue_order_cases, refusing a name that is no case.
issue_order_parse_cases() {
  local raw=${STAGE3_ORDER_CASES:-} name known
  issue_order_cases=()
  if [ -z "$raw" ]; then
    issue_order_cases=("${issue_order_all_cases[@]}")
    return 0
  fi
  IFS=, read -r -a issue_order_cases <<<"$raw"
  for name in "${issue_order_cases[@]}"; do
    for known in "${issue_order_all_cases[@]}"; do [ "$name" = "$known" ] && continue 2; done
    fail "STAGE3_ORDER_CASES names '$name', which is no case: ${issue_order_all_cases[*]}"
  done
}

# issue_order_seed_project makes LEGSMOKE in the scratch Dispatch only, with this run's own range
# of issue numbers, read from the clock: every key the run can make (issue_order_range of them)
# is read on the live Dispatch first and must answer 404 there, since an agent's branch is named
# for its key (legion/<KEY>) on the smoke repository the live LEGSMOKE fixture uses too. A read
# that does not answer, or answers anything else, stops the run: an unread key is no free key.
issue_order_range=60
issue_order_seed_project() {
  local base number status header
  base=$((100000 + ($(date -u +%s) / 60) % 800000))
  [ -n "${prod_dispatch_url:-}" ] || fail "no live Dispatch was read (production_baseline), so whether LEGSMOKE-$base and after are free there is not known"
  header=$(prod_header_file)
  for ((number = base; number < base + issue_order_range; number++)); do
    status=$(curl -sS --max-time 20 -o /dev/null -w '%{http_code}' -H "@$header" "$prod_dispatch_url/api/v1/issues/LEGSMOKE-$number") ||
      fail "the live Dispatch did not answer the read of LEGSMOKE-$number, so the run cannot tell it is free"
    [ "$status" = 404 ] || fail "the live Dispatch answered $status for LEGSMOKE-$number: the run's range $base.. is not free there"
  done
  rm -f "$header"
  docker exec "$pg_container" psql -U legion -d dispatch -v ON_ERROR_STOP=1 -tAc \
    "update projects set next_number = $base where key = '$project'" >/dev/null ||
    fail "could not set LEGSMOKE's next issue number in the scratch Dispatch"
  issue_order_base=$base
  note "LEGSMOKE in the scratch Dispatch numbers its issues from $base; LEGSMOKE-$base to LEGSMOKE-$((base + issue_order_range - 1)) are absent from the live Dispatch ($prod_dispatch_url)"
}

# issue_order_run_pull_requests prints the number of each open pull request of this run on the
# smoke repository: its head is legion/LEGSMOKE-<n> for an n in the run's own range
# (issue_order_seed_project), and nothing before that range is read. Stage 4b's LEGSMOKE runs open
# branches of the same project's name on the same repository, so a listing by the project's name
# alone (lib/workflow.sh's run_pull_requests) would name theirs too.
issue_order_run_pull_requests() {
  [ -n "${issue_order_base:-}" ] || return 0
  gh -R "$repo" pr list --state open --limit 1000 --json number,headRefName --jq \
    "[.[] | select(.headRefName | test(\"^legion/$project-[0-9]+\$\"))
      | select((.headRefName | ltrimstr(\"legion/$project-\") | tonumber) as \$n
        | \$n >= $issue_order_base and \$n < $((issue_order_base + issue_order_range)))
      | .number] | .[]"
}

# The daemon's admission as legion state shows it.
admission_active_has() { daemon_state | jq -e --arg issue "$1" '(.admission.active // []) | index($issue) != null' >/dev/null; }
admission_active_lacks() { daemon_state | jq -e --arg issue "$1" '(.admission.active // []) | index($issue) == null' >/dev/null; }
admission_blocked_on() {
  daemon_state | jq -e --arg issue "$1" --arg blocker "$2" \
    'any((.admission.blocked // [])[]; .issue == $issue and ((.blockedBy // []) | index($blocker)) != null)' >/dev/null
}
both_active() { admission_active_has "$1" && admission_active_has "$2"; }
# admission_empty: no issue holds a slot, so the next case starts on a free admission.
admission_empty() { daemon_state | jq -e '(.admission.active // []) | length == 0' >/dev/null; }

# park ISSUE...: the proof human takes each issue out of the workflow (backlog) and waits until
# none of them holds a slot, so the next case has the room it needs.
park() {
  local key
  for key in "$@"; do set_status "$key" backlog; done
  for key in "$@"; do until_true 300 "$key to give its slot back" admission_active_lacks "$key"; done
}

# links_of ISSUE prints the issue's two lists as one compact object, {blocked_by, merge_after}.
links_of() { dispatch_get "issues/$1" | jq -c '{blocked_by: (.blocked_by // []), merge_after: (.merge_after // [])}'; }

# dispatch_human_status METHOD PATH BODY sends a proof-human write and prints its HTTP status on
# the first line and its body after, whatever the status.
dispatch_human_status() {
  local method=$1 path=$2 body
  body=$(proof_human_body "$3")
  curl -sS --max-time 20 -o "$work/order-answer.json" -w '%{http_code}\n' -X "$method" -H "@$work/dispatch-human-header" \
    -H 'content-type: application/json' --data "$body" "$(dispatch_url)/api/v1/$path"
  cat "$work/order-answer.json"
}

order_listed_order() {
  begin order-listed-order
  local c d
  c=$(new_issue "Issue-order proof: C, listed first")
  d=$(new_issue "Issue-order proof: D, listed after C")
  # The listed order reversed: D placed above C on the board, which ranks D's string first.
  dispatch_human PATCH "issues/$d" "$(jq -cn --arg c "$c" '{rank: {before: $c}}')" >/dev/null
  [[ "$(dispatch_get "issues/$d" | jq -er .rank)" < "$(dispatch_get "issues/$c" | jq -er .rank)" ]] ||
    fail "the board does not rank $d above $c after the move"
  [ "$(links_of "$c")" = '{"blocked_by":[],"merge_after":[]}' ] && [ "$(links_of "$d")" = '{"blocked_by":[],"merge_after":[]}' ] ||
    fail "$c and $d hold a link: $(links_of "$c") $(links_of "$d")"
  set_status "$c" todo
  set_status "$d" todo
  until_true 180 "both $c and $d to start, whatever their listed order" both_active "$c" "$d"
  state_file order-listed-order
  note "$d listed above $c, neither linked to the other; both hold a slot: $(jq -c .admission.active "$evidence/order-listed-order.json")"
  park "$c" "$d"
  pass
}

order_real_prerequisite() {
  begin order-real-prerequisite
  local a b
  a=$(new_issue "Issue-order proof: A, the prerequisite")
  b=$(new_issue "Issue-order proof: B, needs A's finished work to start")
  dispatch_human PATCH "issues/$b" "$(jq -cn --arg a "$a" '{blocked_by: [$a]}')" >/dev/null
  [ "$(links_of "$b")" = "$(jq -cn --arg a "$a" '{blocked_by: [$a], merge_after: []}' | jq -c .)" ] ||
    fail "$b reads $(links_of "$b"), want blocked_by [$a] alone"
  set_status "$a" todo
  set_status "$b" todo
  until_true 180 "$a to start" admission_active_has "$a"
  until_true 120 "$b to wait on $a in admission.blocked" admission_blocked_on "$b" "$a"
  # A minute of passes with room in admission: B stays out while A is open.
  for _ in 1 2 3 4 5 6; do
    admission_active_lacks "$b" || fail "$b started while its blocker $a is $(dispatch_get "issues/$a" | jq -r .status)"
    sleep 10
  done
  state_file order-real-prerequisite-held
  set_status "$a" "done"
  until_true 180 "$b to start once $a is done" admission_active_has "$b"
  state_file order-real-prerequisite-started
  note "$b waited on $a in admission.blocked for a minute of passes with a free slot, and started once $a was done"
  park "$b"
  pass
}

order_order_unavailable() {
  begin order-order-unavailable
  local e f before answer status
  e=$(new_issue "Issue-order proof: E, waits on F")
  f=$(new_issue "Issue-order proof: F")
  dispatch_human PATCH "issues/$e" "$(jq -cn --arg f "$f" '{blocked_by: [$f]}')" >/dev/null
  before=$(links_of "$e")
  # The conversion of E's wait into a merge order, and a create naming one.
  answer=$(dispatch_human_status PATCH "issues/$e" "$(jq -cn --arg f "$f" '{blocked_by: [], merge_after: [$f]}')")
  status=${answer%%$'\n'*}
  printf '%s\n' "$answer" >"$evidence/order-unavailable-patch.txt"
  if [ "$status" != 409 ] || ! jq -e '.code == "MERGE_ORDER_UNAVAILABLE"' <<<"${answer#*$'\n'}" >/dev/null; then
    fail "the conversion of $e answered $status, want 409 MERGE_ORDER_UNAVAILABLE: ${answer#*$'\n'}"
  fi
  [ "$(links_of "$e")" = "$before" ] || fail "$e reads $(links_of "$e") after the refusal, want $before"
  answer=$(dispatch_human_status POST issues "$(jq -cn --arg project "$project" --arg f "$f" \
    '{project: $project, title: "Issue-order proof: created with a merge order", merge_after: [$f], force: true}')")
  status=${answer%%$'\n'*}
  printf '%s\n' "$answer" >"$evidence/order-unavailable-create.txt"
  if [ "$status" != 409 ] || ! jq -e '.code == "MERGE_ORDER_UNAVAILABLE"' <<<"${answer#*$'\n'}" >/dev/null; then
    fail "a create naming a merge order answered $status, want 409 MERGE_ORDER_UNAVAILABLE: ${answer#*$'\n'}"
  fi
  note "$e's conversion and a create naming a merge order were each refused: $(jq -r .error <<<"${answer#*$'\n'}"); $e still reads $before"
  issue_order_e=$e issue_order_f=$f
  pass
}

# issue_order_cli ARGS... runs the branch's own `dispatch` command against the scratch Dispatch,
# as a session of the rig: the agents' bearer from its file, never an argv.
issue_order_cli() {
  mkdir -p "$work/order-cli-home" "$work/order-cli-state"
  DISPATCH_TOKEN=$(cat "$work/dispatch-token") DISPATCH_URL=$(dispatch_url) DISPATCH_HOST=omp \
    DISPATCH_SESSION_ID=stage3-issue-order-proof DISPATCH_STATE_DIR="$work/order-cli-state" \
    HOME="$work/order-cli-home" bun "$root/packages/envoy-client/bin/dispatch.ts" "$@"
}

order_stale_sequence() {
  begin order-stale-sequence
  local e f stale before out status=0
  if [ -n "${issue_order_e:-}" ]; then
    e=$issue_order_e f=$issue_order_f
  else
    e=$(new_issue "Issue-order proof: E, waits on F")
    f=$(new_issue "Issue-order proof: F")
    dispatch_human PATCH "issues/$e" "$(jq -cn --arg f "$f" '{blocked_by: [$f]}')" >/dev/null
  fi
  stale=$(dispatch_get "issues/$e" | jq -er .last_seq)
  # Someone else's write after the read the conversion answers.
  dispatch_human PATCH "issues/$e" '{"title":"Issue-order proof: E, waits on F (retitled)"}' >/dev/null
  before=$(links_of "$e")
  out=$(issue_order_cli issue-update --issue "$e" --clear-blocked-by --merge-after "$f" --expected-sequence "$stale" 2>&1) || status=$?
  printf '%s\n' "$out" >"$evidence/order-stale-sequence.txt"
  if [ "$status" -eq 0 ] || ! grep -q 'ISSUE_CHANGED' <<<"$out"; then
    fail "the conversion of $e at stale sequence $stale exited $status, want a refusal naming ISSUE_CHANGED: $out"
  fi
  [ "$(links_of "$e")" = "$before" ] || fail "$e reads $(links_of "$e") after the stale conversion, want $before"
  note "dispatch issue-update --expected-sequence $stale was refused whole after a later write: $(head -1 <<<"$out"); $e still reads $before"
  pass
}

# The root's spec for architect-start: a tree whose children carry a real start prerequisite, a
# listed order alone, and an existing apply-only wait.
issue_order_tree_spec() {
  printf '%s\n' "## Summary" "" \
    "An issue-order proof of how an architect records waits. Decompose this root into children, as your role says, before you register the gate." "" \
    "## Children" "" \
    "- \`P: the parser and its user\`: one child whose own architect splits it into two children: \`A: the parser\` and \`B: the command that uses the parser\`. B calls A's parser, so B needs A's finished work before B can start." \
    "- \`C: the first docs page\` and \`D: the second docs page\`: list C before D. Neither needs anything of the other to start or to merge." \
    "" \
    "## Existing children" "" \
    "This root already has two children, E and F. E's link to F stands for an apply-only order: E's change may be applied in production only after F's change is, and E needs nothing of F to start or to merge. Keep E's link as it is." "" \
    "## Scope" "" \
    "Each child is one tiny file under \`smoke/\` in \`$repo\`. Nothing else changes."
}

# issue_order_child TITLE_PREFIX PARENT prints the key of PARENT's child whose title starts with
# TITLE_PREFIX, failing when there is not exactly one.
issue_order_child() {
  local keys
  keys=$(dispatch_get "issues/$2" | jq -r --arg prefix "$1" '[.children[] | select(.title | startswith($prefix)) | .key] | if length == 1 then .[0] else empty end')
  [ -n "$keys" ] || return 1
  printf '%s\n' "$keys"
}
issue_order_child_exists() { issue_order_child "$1" "$2" >/dev/null; }

order_architect_start() {
  begin order-architect-start
  local r e f p a b c d artifact
  r=$(new_issue "Issue-order proof: the tree" "" "$(issue_order_tree_spec)")
  e=$(new_issue "E: the change applied after F" "$r")
  f=$(new_issue "F: the change applied first" "$r")
  dispatch_human PATCH "issues/$e" "$(jq -cn --arg f "$f" '{blocked_by: [$f]}')" >/dev/null
  set_status "$r" todo
  # The root architect's turn: it files the children before it registers the gate.
  architect_registers_gate "$r" "issue-order tree"
  # The role files every child before it registers the gate (skills/legion-architect, step 6).
  until_true 60 "P, C and D under $r" "$work/order-children.sh" "$r" P: C: D:
  p=$(issue_order_child "P:" "$r") || fail "$r has no one child titled P: $(dispatch_get "issues/$r" | jq -c '[.children[].title]')"
  c=$(issue_order_child "C:" "$r") || fail "$r has no one child titled C: $(dispatch_get "issues/$r" | jq -c '[.children[].title]')"
  d=$(issue_order_child "D:" "$r") || fail "$r has no one child titled D: $(dispatch_get "issues/$r" | jq -c '[.children[].title]')"
  [ "$(links_of "$c")" = '{"blocked_by":[],"merge_after":[]}' ] || fail "C ($c) reads $(links_of "$c"), want no link: C and D share a listed order alone"
  [ "$(links_of "$d")" = '{"blocked_by":[],"merge_after":[]}' ] || fail "D ($d) reads $(links_of "$d"), want no link: C and D share a listed order alone"
  [ "$(links_of "$e")" = "$(jq -cn --arg f "$f" '{blocked_by: [$f], merge_after: []}' | jq -c .)" ] ||
    fail "E ($e) reads $(links_of "$e"), want its apply-only blocked_by [$f] kept"
  note "the root architect filed P ($p), C ($c) and D ($d) with no link between C and D, and left E ($e) blocked_by F ($f)"
  # The person approves the gate; the root releases P, whose own architect splits it.
  await_gate_wait "$r" "issue-order tree"
  artifact=$(daemon_state | jq -er --arg issue "$r" '.issues[$issue].designGate.artifactId')
  dispatch_human POST "artifacts/$artifact/reviews" '{"state":"approved"}' >/dev/null
  await_answered_resume "$r" "issue-order tree"
  until_true 1200 "P's architect to file A and B under $p" "$work/order-children.sh" "$p" A: B:
  a=$(issue_order_child "A:" "$p") || fail "$p has no one child titled A"
  b=$(issue_order_child "B:" "$p") || fail "$p has no one child titled B"
  [ "$(links_of "$b")" = "$(jq -cn --arg a "$a" '{blocked_by: [$a], merge_after: []}' | jq -c .)" ] ||
    fail "B ($b) reads $(links_of "$b"), want blocked_by [A ($a)]: B needs A's finished work before it can start"
  [ "$(links_of "$a")" = '{"blocked_by":[],"merge_after":[]}' ] || fail "A ($a) reads $(links_of "$a"), want no link"
  # No write of the tree named an apply order: every issue event of the run's project carries only
  # the two relation lists Dispatch knows.
  for key in "$r" "$p" "$a" "$b" "$c" "$d" "$e" "$f"; do
    dispatch_events "$key" | jq -e 'all(.[]; (.payload | type) != "object" or (.payload | has("apply_after") | not))' >/dev/null ||
      fail "an event of $key carries apply_after"
  done
  note "P's architect filed A ($a) and B ($b) with B blocked_by A; no write set apply_after"
  park "$r"
  pass
}

# issue_order_run runs the selected cases; the host's own closing checks follow it.
issue_order_run() {
  [ "${issue_order_scratch_dispatch:-}" != 1 ] || issue_order_seed_project
  # order-children.sh ISSUE PREFIX...: ISSUE has a child whose title starts with each PREFIX, as
  # a script of its own so until_true can run it.
  cat >"$work/order-children.sh" <<EOF
#!/usr/bin/env bash
set -euo pipefail
issue=\$1
shift
curl -fsS --max-time 20 -H "@$work/dispatch-auth-header" "$(dispatch_url)/api/v1/issues/\$issue" |
  jq -e --args '[.children[].title] as \$t | all(\$ARGS.positional[]; . as \$p | any(\$t[]; startswith(\$p)))' "\$@" >/dev/null
EOF
  chmod +x "$work/order-children.sh"
  ! issue_order_selected listed-order || order_listed_order
  ! issue_order_selected real-prerequisite || order_real_prerequisite
  ! issue_order_selected order-unavailable || order_order_unavailable
  ! issue_order_selected stale-sequence || order_stale_sequence
  ! issue_order_selected architect-start || order_architect_start
}
