#!/usr/bin/env bash
# Judges the fallback census of INFRA-9065's c-exclusive-by-type check:
#   fallback-census-judge.sh --mode pre-r6|kept-facts --migrations NAMES --results FILE < CENSUS
# CENSUS holds one line for each fact that intake.ApplyFact committed in a test binary of
# ./internal/daemon, ./internal/workflow, ./internal/admit or ./internal/api of packages/daemon:
# the package, then the line store.TransactScoped writes (store/census.go): the fact's type,
# `shared` or `exclusive` for the scope its first attempt asked for, the reasons of the fallbacks it
# took (treelock.Fallback), comma-separated, or `-`, and the reason it began exclusive where the
# spec gives its type one, else `-` (a line without that field reads as `-`); tab-separated. FILE
# holds one line for each go test run of a package (fallback-census.sh splits a large package over
# several Jobs): the package, a tab, and `ok` when that run ended ok, else what ended it.
#
# A fact began shared when its first attempt asked for a scope other than the exclusive one. It
# fell back when it ran again under another scope: treelock.Next tries the same scope once more
# after a first `placement` or `deadlock`, and moves to the exclusive scope after any other reason
# or after a second refusal. `aborted` names both 25P02, which moves at once, and 40001, which tries
# its scope once more, so one `aborted` counts as a fallback. R2's own fallbacks are left out: a
# PullRequestOpened that moved as `unrecorded`; a BasePush, PullRequestSynchronized,
# PullRequestClosed, PullRequestMerged or PullRequestDequeued that moved as `condition` (its
# in-transaction read found an open recorded pull request based on its branch, or found its pull
# request recorded); and, in the pre-r6 mode alone, a PullRequestClosed, PullRequestMerged or
# PullRequestDequeued that moved as `unrecorded` (Verification v41).
#
# The mode is the caller's, never the judge's guess (INFRA-6726's architect,
# dispatch://INFRA-9065/comment/f1c9c3b7-b65f-4bc2-84be-054a8d1b163c point 4): `pre-r6` for a head
# that does not run the kept facts of R6, `kept-facts` for one that does (Verification v41's run
# line). NAMES lists the migration files of the census's head, one a line; a head runs the kept
# facts when it holds the migration `*_kept_pull_request_facts.up.sql`. Where that detection
# disagrees with the mode given, the verdict is FAIL, naming both, rather than judging under the
# wrong exemptions. The first line printed is the mode and the detection.
#
# The types the spec makes exclusive may begin exclusive: the admission pass and the facts that run
# one (CatchUpApplied and ProjectUpdated among them), the moves and adoption of issues between
# trees, and the two boot repairs (OwnersAcceptanceRepair, CutoverMergerRepair). A PullRequestReview
# may begin exclusive only with the reason `slot_owed` on its line: an approval that owes its issue's
# slot, an admission grant (Verification v41). A DispatchIssue may begin exclusive only with the
# reason `tree_move` (its todo moves a child out of its ended tree) or `admission` (its labelled
# issue is not recorded, an admission grant) (dispatch://INFRA-9065/comment/aef47872-aae4-482b-ad11-46ea2cb82158).
# A line that gives a reason to a fact that began shared does not parse.
#
# Three rules. Each of the four packages has a result, every result of it is `ok`, and the census
# holds lines of it; else UNKNOWN, naming the package. No type outside the spec's exclusive list
# began exclusive. For each type, the facts that fell back are at most 5% of the facts that began
# shared, or at most one where fewer than 20 began shared. A census line that does not parse is a
# fault of the instrument: UNKNOWN, naming its number. A FAIL outranks UNKNOWN, and its verdict
# names what could not be read too.
#
# It prints a row for each type (the facts that began shared and exclusive, the fallbacks counted,
# their share, the fallbacks by reason, and the type's stream), then, as context and not as a rule,
# each stream's share weighted by its daily count in C3's measurement
# (dispatch://INFRA-9065/comment/8f2901e4-a4fa-4fc1-95e4-b48a54f6f475, whose table is
# history://DesignC3Scope §2, 2026-12-12T04:00Z to 2026-12-13T04:00Z), and last one verdict line.
# It exits 0 for PASS, 1 otherwise, and 2 for a usage error. Needs bash and jq.
set -euo pipefail
results= mode= migrations=
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || { echo 'FAIL: option requires a value' >&2; exit 2; }
  case "$1" in
    --results) results=$2 ;;
    --mode) mode=$2 ;;
    --migrations) migrations=$2 ;;
    *) echo "FAIL: unknown option $1" >&2; exit 2 ;;
  esac
  shift 2
done
[ -n "$results" ] || { echo 'FAIL: --results is required' >&2; exit 2; }
[ -f "$results" ] || { echo "FAIL: no results file at $results" >&2; exit 2; }
case "$mode" in pre-r6|kept-facts) ;; *) echo 'FAIL: --mode must be pre-r6 or kept-facts' >&2; exit 2 ;; esac
[ -n "$migrations" ] || { echo 'FAIL: --migrations is required' >&2; exit 2; }
[ -s "$migrations" ] || { echo "FAIL: no migration names at $migrations" >&2; exit 2; }
detected=pre-r6
if awk '/_kept_pull_request_facts\.up\.sql$/ { found = 1 } END { exit !found }' "$migrations"; then detected=kept-facts; fi
echo "MODE $mode (the head's migrations show $detected)"
output=$(jq -R -n -r --rawfile results "$results" --arg mode "$mode" --arg detected "$detected" '
  def packages: ["./internal/daemon", "./internal/workflow", "./internal/admit", "./internal/api"];
  # The admission pass and the facts that run one.
  def admission: ["OwedPass", "ControllerTick", "DispatchConsumerPosition", "SignalDeadline", "P0BoundChanged",
    "RankDecisionRead", "RankExpired", "EntrySweep", "LingerDeadline", "ProjectResumed", "DaemonBooted",
    "CatchUpApplied", "ProjectUpdated", "MergeRead"];
  # The types the spec makes exclusive: the admission pass and the facts that run one, the moves and
  # adoption of issues between trees, and the two boot repairs.
  def exclusive_by_spec: admission + ["ChildAdoption", "Handover", "ReparentRead", "OwnersAcceptanceRepair",
    "CutoverMergerRepair"];
  # The reasons a type of no list may begin exclusive for: an approval that owes its issue'"'"'s slot,
  # and a Dispatch update that moves its issue out of its tree or whose labelled issue is not recorded.
  def starts: {PullRequestReview: ["slot_owed"], DispatchIssue: ["tree_move", "admission"]};
  # R2'"'"'s own fallbacks: the reasons each such type moves for. A close, merge or dequeue of an
  # unrecorded pull request moves as unrecorded only at a head that does not run the kept facts.
  def unrecorded_close: if $mode == "pre-r6" then ["unrecorded"] else [] end;
  def exempt: {PullRequestOpened: ["unrecorded"], BasePush: ["condition"], PullRequestSynchronized: ["condition"],
    PullRequestClosed: (["condition"] + unrecorded_close), PullRequestMerged: (["condition"] + unrecorded_close),
    PullRequestDequeued: (["condition"] + unrecorded_close)};
  # The reasons after which treelock.Next tries the same scope once more.
  def same_scope: ["placement", "deadlock"];
  # The daily count of each stream in C3'"'"'s measurement: wake reports, admission passes, Dispatch
  # (its floor), and GitHub (base pushes 3,408 plus up to 6,486 other branches, pull-request
  # lifecycle about 9,160, merge-state reads, settlements and issue-branch pushes about 40,000).
  def per_day: {wake: 96855, admission: 14383, Dispatch: 28900, GitHub: 59054};
  def stream:
    if . == "ListenerWake" then "wake"
    elif IN(admission[]) then "admission"
    elif startswith("Dispatch") then "Dispatch"
    elif startswith("PullRequest") or . == "Push" or . == "BasePush" then "GitHub"
    else "-" end;
  def valid:
    (length == 4 or length == 5) and (.[0] | IN(packages[])) and (.[1] | test("^[A-Za-z][A-Za-z0-9_]*$")) and
    (.[2] | IN("shared", "exclusive")) and .[3] != "" and (.[3] == "-" or (.[3] | split(",") | all(length > 0))) and
    (length == 4 or .[4] == "-" or (.[2] == "exclusive" and (.[4] | IN(starts[][]))));
  # The index of the reason that moved a fact off its first scope.
  def move_index: if (.reasons[0] | IN(same_scope[])) then 1 else 0 end;
  def moved: .began == "shared" and (.reasons | length) > move_index;
  def exempted: moved and (.reasons[move_index] as $r | exempt[.type] // [] | any(. == $r));
  # A fact that began exclusive as its type may: by the spec'"'"'s list, or for one of its type'"'"'s reasons.
  def allowed_exclusive: (.type | IN(exclusive_by_spec[])) or (.start as $s | .start != "-" and ((starts[.type] // []) | index([$s]) != null));
  def fell_back: moved and (exempted | not);
  def share($fell; $shared):
    if $shared == 0 then "-" else ($fell * 1000 / $shared | round) as $t | "\($t / 10 | floor).\($t % 10)%" end;

  [inputs] | to_entries | map({n: (.key + 1), f: (.value | split("\t"))}) as $rows |
  [$rows[] | select(.f | valid | not) | .n] as $bad |
  [$rows[] | select(.f | valid) | .f |
    {package: .[0], type: .[1], began: .[2], reasons: (if .[3] == "-" then [] else .[3] | split(",") end),
     start: (if length == 5 then .[4] else "-" end)}] as $facts |
  ($results | split("\n") | map(select(length > 0)) | to_entries | map({n: (.key + 1), f: (.value | split("\t"))})) as $res |
  [$res[] | select((.f | length) != 2 or (.f[0] | IN(packages[]) | not) or .f[1] == "") | .n] as $badres |
  ([if ($bad | length) > 0 then "census line \($bad[0]) is malformed" +
      (if ($bad | length) > 1 then " (and \($bad | length - 1) more)" else "" end) else empty end] +
   [if ($badres | length) > 0 then "results line \($badres[0]) is malformed" else empty end] +
   [packages[] as $p |
     ([$res[] | select((.f | length) == 2 and .f[0] == $p) | .f[1]]) as $st |
     (if ($st | length) == 0 then "\($p) has no result"
      else ($st | map(select(. != "ok")) | .[0] // empty | "\($p) did not end ok: \(.)") end),
     (if any($facts[]; .package == $p) then empty else "\($p) has no census lines" end)]) as $unknown |
  ($facts | group_by(.type) | map(
    {type: .[0].type,
     shared: map(select(.began == "shared")) | length,
     exclusive: map(select(.began == "exclusive")) | length,
     unexplained: map(select(.began == "exclusive" and (allowed_exclusive | not))) | length,
     fell: map(select(fell_back)) | length,
     reasons: ([.[] | . as $f | ($f | move_index) as $m | $f.reasons | to_entries[] |
       {reason: .value, tag: (if $f.began == "shared" and .key == 0 and (.value | IN(same_scope[])) then " (same scope)"
                              elif .key == $m and ($f | exempted) then " (R2)" else "" end)}] +
       [.[] | select(.start != "-") | {reason: .start, tag: " (began exclusive)"}] |
       group_by([.reason, .tag]) | map("\(.[0].reason)=\(length)\(.[0].tag)"))}
  )) as $types |
  ["TYPE\tSHARED\tEXCLUSIVE\tFELL_BACK\tSHARE\tREASONS\tSTREAM"][],
  ($types[] | [.type, .shared, .exclusive, .fell, share(.fell; .shared),
    (if (.reasons | length) == 0 then "-" else .reasons | join(", ") end), (.type | stream)] | map(tostring) | join("\t")),
  "",
  "Context, not a rule: each stream'"'"'s share of fallbacks, weighted by its daily count in C3'"'"'s measurement",
  "STREAM\tPER_DAY\tSHARED\tFELL_BACK\tSHARE\tFALLBACKS_PER_DAY",
  (per_day | to_entries[] | .key as $s | .value as $day |
    [$types[] | select(.type | stream == $s)] as $in |
    ([$in[].shared] | add // 0) as $shared | ([$in[].fell] | add // 0) as $fell |
    [$s, $day, $shared, $fell, share($fell; $shared),
     (if $shared == 0 then "-" else $fell * $day / $shared | round end)] | map(tostring) | join("\t")),
  "",
  ([if $mode != $detected then
      "the census was given the \($mode) mode, and the head'"'"'s migrations show \($detected) (a kept-facts head holds *_kept_pull_request_facts.up.sql)"
    else empty end] +
   [$types[] |
     (if .unexplained > 0 then
        "\(.type) began exclusive \(.unexplained) time\(if .unexplained == 1 then "" else "s" end) and is not exclusive by the spec"
      else empty end),
     (if .shared >= 20 then
        (if .fell * 20 > .shared then
           "\(.type) fell back on \(.fell) of \(.shared) facts that began shared (\(share(.fell; .shared))), above 5%"
         else empty end)
      elif .fell > 1 then
        "\(.type) fell back on \(.fell) of \(.shared) facts that began shared, more than the one allowed where fewer than 20 began shared"
      else empty end)] as $fail |
   if ($fail | length) > 0 then
     "FAIL: " + ($fail | join("; ")) + (if ($unknown | length) > 0 then "; and UNKNOWN: " + ($unknown | join("; ")) else "" end)
   elif ($unknown | length) > 0 then "UNKNOWN: " + ($unknown | join("; "))
   else "PASS: \($facts | length) facts of \($types | length) types from \(packages | length) packages" end)
') || { echo 'UNKNOWN: the judge could not read its input'; exit 1; }
printf '%s\n' "$output"
case "$(printf '%s\n' "$output" | tail -n 1)" in PASS:*) exit 0 ;; *) exit 1 ;; esac
