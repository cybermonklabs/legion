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
export_dir="$(mktemp -d "$(dirname -- "$output")/.related-recall.XXXXXX")"
readonly export_dir
export_started="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
export_ended=""
export_stage=starting
export_complete=false
export_exit=null
export_requests=0
export_request_kind=none
export_http_status=""
export_curl_exit=0
export_response_bytes=0
export_issue_index=0
export_version=0
export_issues_listed=0
export_issues_read=0
export_done_read=0
export_issues_exported=0
export_pair_records=0
export_spec_reads=0
export_event_pages=0
export_pairs_found=0
export_pairs_kept=0
export_corpus_published=false
export_publish_started=false
export_corpus_bytes=0
export_corpus_sha256=""
export_census='{}'
exporter_sha256="$(sha256sum "$0" | cut -d' ' -f1)"
helper_sha256="$(sha256sum "${scripts_dir}/lib/dispatch-export.sh" | cut -d' ' -f1)"
readonly export_started exporter_sha256 helper_sha256

dispatch_export_progress() {
  jq -n --arg run_id "${export_dir##*/}" --arg project "$project" \
    --arg exporter_sha256 "$exporter_sha256" --arg helper_sha256 "$helper_sha256" \
    --arg started_at "$export_started" --arg updated_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --arg ended_at "$export_ended" \
    --arg stage "$export_stage" --argjson complete "$export_complete" --argjson exit_code "$export_exit" \
    --argjson requests "$export_requests" --arg request_kind "$export_request_kind" \
    --arg http_status "$export_http_status" --argjson curl_exit "$export_curl_exit" --argjson response_bytes "$export_response_bytes" \
    --argjson issue_index "$export_issue_index" --argjson version "$export_version" \
    --argjson issues_listed "$export_issues_listed" --argjson issues_read "$export_issues_read" --argjson done_read "$export_done_read" \
    --argjson issues_exported "$export_issues_exported" --argjson pair_records "$export_pair_records" \
    --argjson spec_reads "$export_spec_reads" --argjson event_pages "$export_event_pages" \
    --argjson pairs_found "$export_pairs_found" --argjson pairs_kept "$export_pairs_kept" \
    --argjson published "$export_corpus_published" --argjson bytes "$export_corpus_bytes" --arg sha256 "$export_corpus_sha256" \
    --argjson census "$export_census" '
    {schema: 1, run_id: $run_id, project: $project,
     exporter_sha256: $exporter_sha256, helper_sha256: $helper_sha256,
     started_at: $started_at, updated_at: $updated_at,
     ended_at: (if $ended_at == "" then null else $ended_at end),
     stage: $stage, complete: $complete, exit_code: $exit_code,
     counters: {requests: $requests, issues_listed: $issues_listed, issues_read: $issues_read,
       done_issues_read: $done_read, issues_exported: $issues_exported, pair_records: $pair_records,
       spec_reads: $spec_reads, event_pages: $event_pages, pairs_found: $pairs_found, pairs_kept: $pairs_kept},
     current: {issue_index: $issue_index, version: $version, request_kind: $request_kind,
       http_status: $http_status, curl_exit: $curl_exit, response_bytes: $response_bytes},
     corpus: {published: $published, bytes: $bytes, sha256: $sha256}, census: $census}' >"$export_dir/progress.next.json" &&
    mv -T -- "$export_dir/progress.next.json" "$export_dir/progress.json"
}

dispatch_export_cleanup() {
  local _cleanup_exit="$1"
  trap - EXIT HUP INT TERM
  set +e
  unset dispatch_export_auth_line
  if [[ "$_cleanup_exit" != 0 && "$export_publish_started" == true ]]; then
    rm -f -- "${output}.receipt.json"
  fi
  if [[ "$export_complete" != true || "$_cleanup_exit" != 0 ]]; then
    export_complete=false
    export_exit="$_cleanup_exit"
    export_ended="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    dispatch_export_progress && cp -- "$export_dir/progress.json" "$export_dir/failure.json"
    printf 'export incomplete; private staging and metadata retained at %s\n' "$export_dir" >&2
  fi
  rm -rf -- "$workdir"
  return "$_cleanup_exit"
}
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

dispatch_export_progress
mkdir "$workdir/issues"
export_stage=issue_keys
dispatch_export_progress
list_issue_keys "$project" "$workdir/keys"
export_issues_listed="$(wc -l <"$workdir/keys")"

# shellcheck disable=SC2016 # $id is jq's variable, not a shell expansion
readonly issue_summary="$times"'{key, title, created_at: (.created_at | t), updated_at: (.updated_at | t), closed_at: (.closed_at | t), status, project,
  spec_artifact: .primary_artifact_id,
  versions: ((.primary_artifact_id as $id | .artifacts[]? | select(.id == $id) | [.versions[] | {number, created_at: (.created_at | t)}]) // [])}'
export_stage=issue_metadata
while read -r key; do
  export_issue_index=$((export_issue_index + 1))
  get_file "/issues/$(uri "$key")"
  jq --stream -nc "$metadata_projection"'
    project((length == 1 and (.[0] == "key" or .[0] == "title" or .[0] == "created_at" or .[0] == "updated_at"
        or .[0] == "closed_at" or .[0] == "status" or .[0] == "project" or .[0] == "primary_artifact_id" or .[0] == "artifacts"))
      or (.[0] == "artifacts" and (length == 2 or (length == 3 and (.[2] == "id" or .[2] == "versions"))
        or (length == 4 and .[2] == "versions")
        or (length == 5 and .[2] == "versions" and (.[4] == "number" or .[4] == "created_at")))))
    | . // {}' "$workdir/body" | jq "$issue_summary" >"$workdir/issues/$key.json"
  export_issues_read=$((export_issues_read + 1))
  dispatch_export_progress
done <"$workdir/keys"

export_stage=projects
get_file /projects
jq --stream -nc "$metadata_projection"'project(length == 0 or length == 1 or (length == 2 and .[1] == "key"))
  | [.[] | .key]' "$workdir/body" >"$workdir/projects.json"

# shellcheck disable=SC2016 # the $ names below are jq variables
readonly close_message="$times"'
def choose($closed):
  if .message.body != null and $closed != null and (.message.created_at | t) <= $closed
    and (.reason == null or (.message.created_at | t) >= (.reason.created_at | t))
  then .reason = .message else . end;
$row[0].closed_at as $closed
| reduce inputs as $s ({index: null, message: {}, reason: null};
    if ($s[0] | length) > 0 and ($s[0][0] | type) == "number" then
      (if .index != $s[0][0] then choose($closed) | .index = $s[0][0] | .message = {} else . end)
      | if ($s | length) == 2 and ($s[0] | length) == 3 and $s[0][1] == "message"
          and ($s[0][2] == "body" or $s[0][2] == "created_at" or $s[0][2] == "deleted_at")
        then .message[$s[0][2]] = $s[1] else . end
    else . end)
| choose($closed) | .reason'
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
| . as $reason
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
export_issue_index=0
export_stage=close_reasons
while read -r key; do
  export_issue_index=$((export_issue_index + 1))
  row="$workdir/issues/$key.json"
  [[ "$(jq -r .status "$row")" == "done" ]] || continue
  get_file "/issues/$(uri "$key")/messages"
  jq --stream -nc --slurpfile row "$row" "$close_message" "$workdir/body" >"$workdir/reason.json"
  jq -c --arg key "$key" --slurpfile projects "$workdir/projects.json" --slurpfile row "$row" \
    "$times"'$projects[0] as $projects | '"$close_reason" "$workdir/reason.json" >>"$workdir/closes.jsonl"
  export_done_read=$((export_done_read + 1))
  dispatch_export_progress
done <"$workdir/keys"

export_stage=pair_selection
dispatch_export_progress
jq -sc 'map(select(.kind == "pair")) | group_by([.closed, .survivor] | sort) | map(sort_by(.closed_at) | .[0] + {closes: length})
  | sort_by(.closed_at) | .[]' "$workdir/closes.jsonl" >"$workdir/found.jsonl"
export_pairs_found="$(wc -l <"$workdir/found.jsonl")"
export_stage=pair_direction
dispatch_export_progress

: >"$workdir/pairs.jsonl"
while read -r pair; do
  closed="$(jq -r .closed <<<"$pair")"
  survivor="$(jq -r .survivor <<<"$pair")"
  reason=""
  if [[ ! -f "$workdir/issues/$survivor.json" ]]; then
    status=0
    get_file "/issues/$(uri "$survivor")" || status=$?
    case "$status" in
      0) reason=other_project ;;
      4) reason=survivor_not_found ;;
      *) exit 1 ;;
    esac
    if [[ "$status" == 0 ]]; then
      jq --stream -nc "$metadata_projection"'project(. == ["project"]) | .project' "$workdir/body" >"$workdir/survivor-project.json"
      if [[ "$(jq -r . "$workdir/survivor-project.json")" == "$project" ]]; then
        reason=survivor_not_listed
      fi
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
  list_title_events "$1" "$workdir/events"
  jq -nc "$times"'reduce inputs as $e ([];
    {created_at: ($e.created_at | t), title: $e.payload.title} as $title
    | if (last | .title) == $title.title then . else . + [$title] end)' "$workdir/events"
}

jq -sc '[.[] | select(.reason == "")]' "$workdir/pairs.jsonl" >"$workdir/kept.json"
export_pairs_kept="$(jq length "$workdir/kept.json")"
: >"$export_dir/corpus.jsonl"
export_issue_index=0
while read -r key; do
  export_issue_index=$((export_issue_index + 1))
  export_version=0
  export_stage=issue_versions
  dispatch_export_progress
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
    export_version="$latest"
    markdown "$key" "$latest" "$workdir/spec"
  fi
  : >"$workdir/versions"
  for number in $(jq -r '.[]' <<<"$needed"); do
    export_version="$number"
    if ((number == latest)); then
      cp "$workdir/spec" "$workdir/version"
    else
      markdown "$key" "$number" "$workdir/version"
    fi
    jq -c --rawfile markdown "$workdir/version" --argjson number "$number" \
      '{number: $number, created_at: (.versions[] | select(.number == $number) | .created_at), markdown: $markdown}' "$row" >>"$workdir/versions"
  done
  printf '[]\n' >"$workdir/titles.json"
  if jq -e --arg key "$key" 'any(.[]; .query == $key or .target == $key)' "$workdir/kept.json" >/dev/null; then
    export_stage=title_history
    dispatch_export_progress
    titles "$key" >"$workdir/titles.json"
  fi
  export_stage=issue_output
  dispatch_export_progress
  jq -c --rawfile spec "$workdir/spec" --slurpfile versions "$workdir/versions" --slurpfile titles "$workdir/titles.json" '
    $titles[0] as $titles
    | {record: "issue", key, title, created_at, updated_at, status, closed_at, spec: $spec}
    + (if ($versions | length) > 0 then {spec_versions: $versions} else {} end)
    + (if ($titles | length) > 1 then {title_versions: $titles} else {} end)' "$row" >>"$export_dir/corpus.jsonl"
  export_issues_exported=$((export_issues_exported + 1))
  dispatch_export_progress
done <"$workdir/keys"
export_stage=pair_output
dispatch_export_progress
jq -c '.[] | {record: "pair", closed, survivor, wording, direction, query, target, query_created_at}' "$workdir/kept.json" >>"$export_dir/corpus.jsonl"
export_pair_records="$export_pairs_kept"

export_stage=counts
dispatch_export_progress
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
    "issues loaded: \($issues)"' "$workdir/pairs.jsonl" >"$export_dir/counts.txt"
export_census="$(jq -nc --slurpfile kept "$workdir/kept.json" --slurpfile closes "$workdir/closes.jsonl" '
  {done_issues: ($closes | length), pairs_kept: ($kept[0] | length),
   forward: ($kept[0] | map(select(.direction == "forward")) | length),
   reversed: ($kept[0] | map(select(.direction == "reversed")) | length)}')"
export_stage=corpus_digest
dispatch_export_progress
export_corpus_bytes="$(wc -c <"$export_dir/corpus.jsonl")"
export_corpus_sha256="$(sha256sum "$export_dir/corpus.jsonl" | cut -d' ' -f1)"
export_stage=publish_corpus
export_publish_started=true
dispatch_export_progress
rm -f -- "${output}.receipt.json"
mv -T -- "$export_dir/corpus.jsonl" "$output"
export_corpus_published=true
export_stage=stdout_counts
dispatch_export_progress
cat "$export_dir/counts.txt"
export_stage=complete
export_complete=true
export_exit=0
export_ended="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
dispatch_export_progress
cp -- "$export_dir/progress.json" "$export_dir/receipt.json"
mv -T -- "$export_dir/receipt.json" "${output}.receipt.json"
