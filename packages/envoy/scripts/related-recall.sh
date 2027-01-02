#!/usr/bin/env bash
set -euo pipefail

if (($# != 2)); then
  printf 'usage: DISPATCH_URL=<url> DISPATCH_TOKEN_FILE=<file> %s <project> <output.jsonl>\n' "$0" >&2
  exit 2
fi
readonly project="$1"
readonly output="$2"
scripts_dir="$(cd "$(dirname "$0")" && pwd)"
readonly scripts_dir
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-export.sh
. "${scripts_dir}/lib/dispatch-export.sh"

dispatch_export_open related-recall
readonly base workdir
mkdir "$workdir/issues"

list_issue_keys "$project" "$workdir/keys"

readonly issue_summary='{key, title, created_at: (.created_at | t), updated_at: (.updated_at | t), closed_at: (.closed_at | t), status, project}'
while read -r key; do
  read_issue "$key" "$issue_summary"
done <"$workdir/keys"

list_rows /projects key "$workdir/projects"
projects="$(jq -sc 'map(.key)' "$workdir/projects")"

# shellcheck disable=SC2016 # $row, $key and the rest are jq's variables, not shell expansions
readonly close_reason='
def refs($projects):
  [ (match("dispatch:/{2}([A-Za-z][A-Za-z0-9_]*-[0-9]+)([A-Za-z0-9_/#-]?)"; "g"),
     match("https?://[^\\s/]+/issues/([A-Za-z][A-Za-z0-9_]*-[0-9]+)([A-Za-z0-9_/#-]?)"; "g")
      | select((.captures[1].string // "") == "") | {offset, key: (.captures[0].string | ascii_upcase)}),
    (match("[A-Za-z0-9_/:#.-]+"; "g") | (.string | sub("[.:]+$"; "")) as $token
      | select($token | test("^[A-Z][A-Z0-9_]*-[0-9]+$"))
      | select(($token | sub("-[0-9]+$"; "")) as $prefix | any($projects[]; . == $prefix))
      | {offset, key: $token}) ];
$row[0].closed_at as $closed
| ([$events[] | select(.type == "issue.closed")] | last) as $close
| (if $close.payload.reason == null then null
   else [$events[] | select(.type == "comment.created" or .type == "message.created")
     | select(.actor.kind != "system" and .seq > $close.seq) | .payload.id] | first end) as $recorded
| (first(.[] | select(.id == $recorded)) //
   ([.[] | select(.reply_to == null and .ask_id == null and .anchor == null)
     | select(.body != null and $closed != null and (.created_at | t) <= $closed)]
    | sort_by(.created_at | t) | last)) as $reason
| ($reason.body // "") as $body
| ($body | refs($projects)) as $refs
| ([$refs[].key | select(. != $key)] | unique) as $others
| [$body | match("duplicate\\s+of|duplicate:|folded\\s+into|covered\\s+by|superseded\\s+by"; "gi")
    | (.offset + .length) as $end
    | ($end + ($body[$end:] | match("^[\\s`*\\[(<\"]*") | .length)) as $at
    | {wording: (.string | ascii_downcase | gsub("\\s+"; " ")),
       issue: (first($refs[] | select(.offset == $at) | .key) // null),
       pull_request: ($body[$at:] | test("^((PR|pull request)\\s*#?[0-9]+|#[0-9]+|[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+|https?://github\\.com/[^\\s/]+/[^\\s/]+/pull/[0-9]+)"; "i"))}]
  as $wordings
| (first($wordings[] | select(.issue != null or .pull_request)) // null) as $hit
| {closed: $key, closed_at: $closed, created_at: $row[0].created_at}
  + if $reason.deleted_at != null then {kind: "deleted"}
    elif ($wordings | length) == 0 then {kind: "none"}
    elif $hit == null then {kind: "no_reference", wording: $wordings[0].wording}
    elif $hit.issue == null then {kind: "pull_request", wording: $hit.wording}
    elif $hit.issue == $key then {kind: "self", wording: $hit.wording}
    elif ($others | length) > 1 then {kind: "several_issues", wording: $hit.wording}
    else {kind: "pair", wording: $hit.wording, survivor: $hit.issue} end'

: >"$workdir/closes.jsonl"
while read -r key; do
  row="$workdir/issues/$key.json"
  [[ "$(jq -r .status "$row")" == "done" ]] || continue
  list_rows "/issues/$(uri "$key")/comments" id "$workdir/comments"
  list_events "$key" "$workdir/events"
  jq -sc --arg key "$key" --argjson projects "$projects" --slurpfile row "$row" --slurpfile events "$workdir/events" \
    "$times$close_reason" "$workdir/comments" >>"$workdir/closes.jsonl"
done <"$workdir/keys"

jq -sc 'map(select(.kind == "pair")) | group_by([.closed, .survivor] | sort) | map(sort_by(.closed_at) | .[0] + {closes: length})
  | sort_by(.closed_at) | .[]' "$workdir/closes.jsonl" >"$workdir/found.jsonl"

: >"$workdir/pairs.jsonl"
while read -r pair; do
  closed="$(jq -r .closed <<<"$pair")"
  survivor="$(jq -r .survivor <<<"$pair")"
  reason=""
  if [[ ! -f "$workdir/issues/$survivor.json" ]]; then
    status=0
    survivor_row="$(get "/issues/$(uri "$survivor")")" || status=$?
    case "$status" in
      0) reason=other_project ;;
      4) reason=survivor_not_found ;;
      *) exit 1 ;;
    esac
    if [[ "$status" == 0 && "$(jq -r .project <<<"$survivor_row")" == "$project" ]]; then
      reason=survivor_not_listed
    fi
  fi
  if [[ -n "$reason" ]]; then
    jq -c --arg reason "$reason" '. + {reason: $reason}' <<<"$pair" >>"$workdir/pairs.jsonl"
    continue
  fi
  jq -nc --argjson pair "$pair" --slurpfile closed "$workdir/issues/$closed.json" --slurpfile survivor "$workdir/issues/$survivor.json" '
    if $survivor[0].created_at > $closed[0].created_at
    then {direction: "reversed", query: $survivor[0], target: $closed[0]}
    else {direction: "forward", query: $closed[0], target: $survivor[0]} end
    | $pair + {reason: "", direction, query: .query.key, target: .target.key, query_created_at: .query.created_at}' >>"$workdir/pairs.jsonl"
done <"$workdir/found.jsonl"

titles() {
  list_events "$1" "$workdir/events" || return
  jq -sc "$times"'[.[] | select(.type == "issue.created" or .type == "issue.updated") | {created_at: (.created_at | t), title: .payload.title}]
    | reduce .[] as $e ([]; if (last | .title) == $e.title then . else . + [$e] end)' "$workdir/events"
}

jq -sc '[.[] | select(.reason == "")]' "$workdir/pairs.jsonl" >"$workdir/kept.json"
: >"$workdir/output.jsonl"
while read -r key; do
  row="$workdir/issues/$key.json"
  needed="$(jq -c --arg key "$key" --slurpfile row "$row" '
    ($row[0].versions) as $versions
    | [.[] | select(.query == $key) | 1]
      + [.[] | select(.target == $key) | .query_created_at as $at
          | [$versions[] | select(.created_at <= $at)] | last | .number // empty]
    | unique | map(select(. as $n | $versions | any(.number == $n)))' "$workdir/kept.json")"
  latest="$(jq '[.versions[].number] | max // 0' "$row")"
  : >"$workdir/spec"
  if ((latest > 0)); then
    markdown "$key" "$latest" "$workdir/spec"
  fi
  : >"$workdir/versions"
  for number in $(jq -r '.[]' <<<"$needed"); do
    if ((number == latest)); then
      cp "$workdir/spec" "$workdir/version"
    else
      markdown "$key" "$number" "$workdir/version"
    fi
    jq -c --rawfile markdown "$workdir/version" --argjson number "$number" \
      '{number: $number, created_at: (.versions[] | select(.number == $number) | .created_at), markdown: $markdown}' "$row" >>"$workdir/versions"
  done
  title_versions='[]'
  if jq -e --arg key "$key" 'any(.[]; .query == $key or .target == $key)' "$workdir/kept.json" >/dev/null; then
    title_versions="$(titles "$key")"
  fi
  jq -c --rawfile spec "$workdir/spec" --slurpfile versions "$workdir/versions" --argjson titles "$title_versions" '
    {record: "issue", key, title, created_at, updated_at, status, closed_at, spec: $spec}
    + (if ($versions | length) > 0 then {spec_versions: $versions} else {} end)
    + (if ($titles | length) > 1 then {title_versions: $titles} else {} end)' "$row" >>"$workdir/output.jsonl"
done <"$workdir/keys"
jq -c '.[] | {record: "pair", closed, survivor, wording, direction, query, target, query_created_at}' "$workdir/kept.json" >>"$workdir/output.jsonl"
mv "$workdir/output.jsonl" "$output"

jq -rs --argjson issues "$(wc -l <"$workdir/keys")" --slurpfile closes "$workdir/closes.jsonl" '
  def directions: "\(length) (forward \(map(select(.direction == "forward")) | length), reversed \(map(select(.direction == "reversed")) | length))";
  ($closes | map(select(.kind == "pair") | .closed) | unique) as $closed
  | map(select(.reason == "")) as $kept
  | "done issues read: \($closes | length)",
    "close reasons with a wording: \($closes | map(select(.kind != "none" and .kind != "deleted")) | length)",
    "close reasons deleted since, whose words are gone: \($closes | map(select(.kind == "deleted")) | length)",
    ($closes | map(select(.kind != "none" and .kind != "deleted" and .kind != "pair")) | group_by(.kind)[] | "not a pair, \(.[0].kind): \(length)"),
    "close reasons naming one other issue: \($closes | map(select(.kind == "pair")) | length)",
    "pairs found (two issues, counted once): \(length)",
    (group_by(.wording)[] | "pairs found, \(.[0].wording): \(length)"),
    "pairs kept: \($kept | directions)",
    ($kept | group_by(.wording)[] | "pairs kept, \(.[0].wording): \(directions)"),
    (group_by(.reason)[] | select(.[0].reason != "") | "left out, \(.[0].reason): \(length)"),
    "chains (kept pairs whose named issue was itself closed into another): \($kept | map(select(.survivor as $s | $closed | index($s))) | length)",
    "issues loaded: \($issues)"' "$workdir/pairs.jsonl"
