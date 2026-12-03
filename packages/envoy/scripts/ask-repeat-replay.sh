#!/usr/bin/env bash
# Exports one Dispatch project's asks, and every item they are read against, into a JSONL file for
# the replay that sets the ask repeat check's bar (internal/dispatch/api ask_repeats.go,
# askRepeatRefuseScore; dispatch://INFRA-7188, plan Step 5). The record kinds and their fields are
# specified in one place, the doc comment of packages/envoy/internal/dispatch/askreplay/records.go,
# whose reader (askreplay.ReadCorpus) fails on a record kind or a field it does not know. They are
# this export's own, never near-copy-replay.sh's.
#
#   DISPATCH_URL=<server> DISPATCH_TOKEN_FILE=<token file> \
#     bash packages/envoy/scripts/ask-repeat-replay.sh INFRA "$TMPDIR/ask-repeat/infra-asks.jsonl" \
#       --from 2026-11-01T00:00:00Z --to 2026-12-01T00:00:00Z
#
# What it writes, for every issue of the project and every document of the project's own:
#   - each issue's dated titles and parents, each parent with the project it is in;
#   - each ask, a question or an approval request, from GET /api/v1/asks/{id}: its owner, author,
#     block, opening time and wording as opened (null where its ask.opened is gone), its edits with
#     the wording each replaced, its answers with the replaced ones, its row and its resolution;
#     and every event of it that asof.AskStateTypes names, from the owner's event log, each with the
#     whole wording, state, answer and resolution it left (restored where a settlement restored a
#     retracted block ask);
#   - each document's dated names (artifact.renamed) and every version: a file or an image as a
#     version holding no words, the lower of two versions sharing one time as never current, a
#     version the text route will not read as withheld whole with the code it was refused with,
#     and every other version as stored, or cut where a block of it is withheld
#     (lib/dispatch-blocks.sh, which ask-repeat-scan-cost.sh cuts with too);
#   - each comment and issue message with its state events (each event's body where the event
#     holds it whole), the bodies its history keeps and its present body, from which the reader
#     dates its texts, a text no record holds among them (a deleted post's before its delete, and
#     a body its event cut that no history row and no present row keeps);
#   - each item the token may not read that a listing or an event names, counted with its time
#     where the listing gives one, and nothing else of it.
# Before any of an item's text is read, its node is read through GET /api/v1/references?to=, which
# applies the item rule: the listings and the event logs read by owner or id alone.
#
# The file holds the project's text: it is written with mode 600, and nothing of it is committed.
# Only GET requests are made. The default sends one at a time. With --parts 4, four issue workers
# share a request limit: one until the first 500 requests establish a latency baseline, then at
# most four. The guard logs its baseline, drops, returns and final request median to stderr.
# HTTP 429, HTTP 5xx or a median above twice the baseline drops the limit to one for ten minutes.
# Three drops in a rolling hour keep it at one. Capture stderr to keep the guard log.
# stdout gets counts, bytes and the sha256 only. The run fails, naming the record and the field,
# on any field it cannot read: it drops nothing.
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage: DISPATCH_URL=<url> DISPATCH_TOKEN_FILE=<file> ask-repeat-replay.sh <project> <output.jsonl>
         [--from <RFC3339>] [--to <RFC3339>] [--parts 1|4]

  --from  the window's start, inclusive: the asks the replay tries (default 1970-01-01T00:00:00Z)
  --to    the window's end, exclusive (default the time the export starts)
  --parts  number of issue workers (default 1); 4 uses the load guard and logs to stderr
EOF
  exit 2
}

from=1970-01-01T00:00:00Z
to="$(date -u +%Y-%m-%dT%H:%M:%S.%6NZ)"
project=""
output=""
parts=1
while (($# > 0)); do
  case "$1" in
    --from)
      from="${2:?--from needs a time}"
      shift 2
      ;;
    --to)
      to="${2:?--to needs a time}"
      shift 2
      ;;
    --parts)
      parts="${2:?--parts needs 1 or 4}"
      shift 2
      ;;
    -*) usage ;;
    *)
      if [[ -z "$project" ]]; then
        project="$1"
      elif [[ -z "$output" ]]; then
        output="$1"
      else
        usage
      fi
      shift
      ;;
  esac
done
[[ -n "$project" && -n "$output" ]] || usage
[[ "$parts" == 1 || "$parts" == 4 ]] || usage
readonly project output from to parts
for tool in python3 sha256sum; do
  command -v "$tool" >/dev/null || { printf '%s is required\n' "$tool" >&2; exit 1; }
done
scripts_dir="$(cd "$(dirname "$0")" && pwd)"
readonly scripts_dir
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-export.sh
. "${scripts_dir}/lib/dispatch-export.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-blocks.sh
. "${scripts_dir}/lib/dispatch-blocks.sh"

# dispatch_export_open checks DISPATCH_URL, DISPATCH_TOKEN_FILE, curl and jq, sets umask 077 (so
# every file below, the output among them, is mode 600), base and workdir, takes the EXIT trap that
# removes workdir, and writes the token header curl reads.
dispatch_export_open ask-repeat-replay
readonly base
fail() {
  printf 'ask-repeat-replay: %s\n' "$*" >&2
  exit 1
}

pad() { jq -rn --arg value "$1" "$times"'$value | t'; }
window_from="$(pad "$from")"
window_to="$(pad "$to")"
readonly window_from window_to

# The event types each of whose payloads is the whole ask (asof.AskStateTypes), and those of a
# post's state (asof.CommentStateTypes, asof.MessageStateTypes) and of its edit and delete.
readonly ask_types='["ask.opened","ask.answered","ask.edited","ask.resolved","ask.handed_back","ask.asked_of","ask.anchor_refreshed"]'
readonly comment_types='["comment.created","comment.answered","comment.edited","comment.deleted","comment.resolved","comment.reopened","comment.anchor_refreshed","suggestion.accepted","suggestion.rejected"]'
readonly message_types='["message.created","message.answered","message.edited","message.deleted"]'

# need, the jq every record is written through: a field the record cannot do without that the
# answer does not hold ends the run, naming the record and the field (write_record).
# shellcheck disable=SC2016 # the $ names are jq's
readonly need='def need($v; $field): if $v == null then error("field " + $field) else $v end;'

# write_record LABEL PROGRAM ARGS...: runs jq PROGRAM (with the times and need preludes) and appends
# what it prints to the output, or ends the run naming LABEL and the field jq named.
write_record() {
  local label="$1" program="$2"
  shift 2
  if ! jq -c "$times$need$program" "$@" >"$workdir/record.jsonl" 2>"$workdir/jq.err"; then
    fail "record $label: cannot read $(sed -n 's/^jq: error[^:]*: //p' "$workdir/jq.err" | head -n 1)"
  fi
  cat "$workdir/record.jsonl" >>"$records_file"
}

# hidden KIND REF AT: an item a listing or an event names whose node the token may not read.
hidden() {
  jq -nc --arg kind "$1" --arg ref "$2" --arg at "$3" "$times"'{record: "hidden", kind: $kind, ref: $ref,
    created_at: (if $at == "" then null else ($at | t) end)}' >>"$records_file"
  hidden_count=$((hidden_count + 1))
}

# list_owner_events PATH FILE writes every event of the owner PATH names (/issues/<key> or
# /artifacts/<id>) to FILE, one JSON object per line, oldest first.
list_owner_events() {
  local after=0 page
  : >"$2"
  while :; do
    page="$(get "$1/events?after=${after}&limit=200")"
    jq -c '.[]' <<<"$page" >>"$2"
    (("$(jq length <<<"$page")" == 200)) || break
    after="$(jq '.[-1].seq' <<<"$page")"
  done
}

# list_issues writes each issue of the project as "<key>\t<created_at>", one page at a time.
list_issues() {
  local offset=0 page count total
  : >"$workdir/issues.tsv"
  while :; do
    page="$(get "/issues?project=$(uri "$project")&limit=250&offset=${offset}")"
    jq -r '.issues[] | "\(.key)\t\(.created_at)"' <<<"$page" >>"$workdir/issues.tsv"
    count="$(jq '.issues | length' <<<"$page")"
    total="$(jq '.total' <<<"$page")"
    offset=$((offset + count))
    ((count > 0 && offset < total)) || break
  done
  [[ -s "$workdir/issues.tsv" ]] || fail "project $project has no issues"
}

# parent_project KEY prints the project the issue KEY is in, read once.
parent_project() {
  local known
  known="$(awk -F'\t' -v key="$1" '$1 == key { print $2; exit }' "$workdir/parents.tsv")"
  if [[ -z "$known" ]]; then
    known="$(get "/issues/$(uri "$1")" | jq -r '.project // empty')"
    [[ -n "$known" ]] || fail "record issue: cannot read field parent_project of parent $1"
    printf '%s\t%s\n' "$1" "$known" >>"$workdir/parents.tsv"
  fi
  printf '%s' "$known"
}

# ---- asks ------------------------------------------------------------------------------------------
# export_asks BASE writes every ask the events of $workdir/events.jsonl name, each read through its
# node BASE/ask/<id> first; one the token may not read is counted, with every event of it left out.
export_asks() {
  local base_ref="$1" ask first_at
  jq -r --argjson types "$ask_types" 'select(.type as $t | $types | index($t)) | .payload.id // empty' \
    "$workdir/events.jsonl" | awk '!seen[$0]++' >"$workdir/asks"
  while read -r ask; do
    first_at="$(jq -r --arg id "$ask" 'select(.payload.id == $id) | .created_at' "$workdir/events.jsonl" | head -n 1)"
    if ! node_visible "$base_ref/ask/$ask"; then
      hidden ask "$base_ref/ask/$ask" "$first_at"
      continue
    fi
    get "/asks/$(uri "$ask")" >"$workdir/ask.json"
    jq -c --arg id "$ask" --argjson types "$ask_types" \
      'select(.payload.id == $id and (.type as $t | $types | index($t)))' "$workdir/events.jsonl" >"$workdir/ask-events.jsonl"
    # shellcheck disable=SC2016 # the $ names are jq's
    write_record "ask $ask" '
      $ask[0] as $a | [inputs] as $events
      | {record: "ask", id: need($a.ask.id; "ask.id"), project: $project,
         issue_key: $a.ask.issue_key, artifact_id: $a.ask.artifact_id,
         block_id: $a.ask.block_id, block_artifact_id: ($a.ask.block_artifact.id // null),
         author: {kind: need($a.ask.author.kind; "ask.author.kind"), id: ($a.ask.author.id // "")},
         kind: need($a.ask.kind; "ask.kind"), created_at: (need($a.ask.created_at; "ask.created_at") | t),
         opened: ([$events[] | select(.type == "ask.opened" and ((.payload.restored // false) | not))] | first
                  | if . == null then null
                    else {at: (need(.created_at; "ask.opened created_at") | t), question: .payload.question,
                          options: .payload.options, multiple: .payload.multiple, urgency: .payload.urgency} end),
         row: {question: need($a.ask.question; "ask.question"), options: ($a.ask.options // []),
               multiple: ($a.ask.multiple // false), urgency: ($a.ask.urgency // "med"),
               state: need($a.ask.state; "ask.state")},
         edits: [($a.edits // [])[] | {at: (need(.at; "edits.at") | t), previous: need(.previous; "edits.previous")}],
         answers: [($a.answers // [])[] | {at: (need(.at; "answers.at") | t), user: .user,
                                            selected: (.selected // []), text: .text}],
         resolution: ($a.ask.resolution // null)},
        ($events[] | {record: "ask_event", ask: $a.ask.id, seq: need(.seq; "seq"), type: .type,
           at: (need(.created_at; "created_at") | t), restored: (.payload.restored // false),
           question: .payload.question, options: .payload.options, multiple: .payload.multiple,
           urgency: .payload.urgency, state: .payload.state, answer: .payload.answer,
           resolution: .payload.resolution, previous: .payload.previous})' \
      -n --slurpfile ask "$workdir/ask.json" --arg project "$project" "$workdir/ask-events.jsonl"
    ask_count=$((ask_count + 1))
    ask_event_count=$((ask_event_count + $(wc -l <"$workdir/ask-events.jsonl")))
  done <"$workdir/asks"
}

# ---- posts -----------------------------------------------------------------------------------------
# export_posts KIND BASE writes every comment or message (KIND) the events of $workdir/events.jsonl
# name, each read through its node BASE/<kind>/<id> first: its state events, each with its body
# where the event holds it whole (an event's body is cut at what an event carries,
# body_truncated, and a deleted post's events hold none), the bodies its history keeps (GET
# /api/v1/{comments,messages}/{id}/history, every page, oldest first: one row for each of its
# edits and deletes from the time post_body_history began) and its present body. The reader
# dates its texts from them (askreplay's post texts, after asof.CommentBodiesNotGivenStatement).
export_posts() {
  local kind="$1" base_ref="$2" types post first_at before page
  if [[ "$kind" == comment ]]; then types="$comment_types"; else types="$message_types"; fi
  jq -r --argjson types "$types" 'select(.type as $t | $types | index($t)) | .payload.id // empty' \
    "$workdir/events.jsonl" | awk '!seen[$0]++' >"$workdir/posts"
  while read -r post; do
    first_at="$(jq -r --arg id "$post" 'select(.payload.id == $id) | .created_at' "$workdir/events.jsonl" | head -n 1)"
    if ! node_visible "$base_ref/$kind/$post"; then
      hidden "$kind" "$base_ref/$kind/$post" "$first_at"
      continue
    fi
    get "/${kind}s/$(uri "$post")" >"$workdir/post.json"
    : >"$workdir/history.jsonl"
    before=""
    while :; do
      page="$(get "/${kind}s/$(uri "$post")/history${before:+?before=$(uri "$before")}")"
      jq -c '.entries[]' <<<"$page" >>"$workdir/history.jsonl"
      (("$(jq '.entries | length' <<<"$page")" > 0)) || break
      before="$(jq -r '.entries[-1].edited_at' <<<"$page")"
    done
    jq -c --arg id "$post" --argjson types "$types" \
      'select(.payload.id == $id and (.type as $t | $types | index($t)))' "$workdir/events.jsonl" >"$workdir/post-events.jsonl"
    # shellcheck disable=SC2016 # the $ names are jq's
    write_record "$kind $post" '
      $post[0][$kind] as $p
      | ([inputs] | sort_by(.seq)) as $events
      | (if ($events | length) == 0 then error("field events (no state event of it)") else . end)
      | {record: "post", kind: $kind, id: need($p.id; "id"), project: $project,
         issue_key: $p.issue_key, artifact_id: $p.artifact_id, ask_id: $p.ask_id,
         created_at: (need($p.created_at; "created_at") | t),
         deleted_at: (if $p.deleted_at == null then null else ($p.deleted_at | t) end),
         body: $p.body,
         events: [$events[] | ((.payload.body_truncated // false) == true) as $cut
                  | {at: (need(.created_at; "events created_at") | t), type: need(.type; "events type"),
                     body: (if $cut then null else .payload.body end), cut: $cut}],
         history: [$history | reverse | .[] | {at: (need(.edited_at; "history edited_at") | t),
                                                body: need(.body; "history body")}]}' \
      -n --slurpfile post "$workdir/post.json" --slurpfile history "$workdir/history.jsonl" \
      --arg kind "$kind" --arg project "$project" "$workdir/post-events.jsonl"
    post_count=$((post_count + 1))
  done <"$workdir/posts"
}

# ---- documents -------------------------------------------------------------------------------------
# export_document BASE: writes the document $workdir/document.json holds (an entry of an artifact
# listing) and its versions, read through its node BASE/artifact/<slug> first, and sets
# document_hidden to 1 where the token may not read it. The rename events are those of
# $workdir/events.jsonl.
export_document() {
  local base_ref="$1" slug made form out
  document_hidden=0
  id="$(jq -r '.id' "$workdir/document.json")"
  slug="$(jq -r '.slug' "$workdir/document.json")"
  made="$(jq -r '.created_at' "$workdir/document.json")"
  [[ "$id" != null && "$slug" != null && "$made" != null ]] ||
    fail "record document: cannot read field id, slug or created_at of $(jq -c '{id, slug, name}' "$workdir/document.json")"
  ref="$base_ref/artifact/$slug"
  if ! node_visible "$ref"; then
    hidden artifact "$ref" "$made"
    document_hidden=1
    return
  fi
  # shellcheck disable=SC2016 # the $ names are jq's
  write_record "document $id" '
    $doc[0] as $d
    | ([inputs | select(.type == "artifact.renamed" and .payload.artifact.id == $d.id)] | sort_by(.seq)) as $renames
    | {record: "document", id: $d.id, project: $project, issue_key: $d.issue_key, slug: $d.slug,
       kind: need($d.kind; "kind"), role: ($d.role // null), created_at: ($d.created_at | t),
       names: ([{at: ($d.created_at | t), name: (($renames | first | .payload.previous_name) // need($d.name; "name"))}]
               + [$renames[] | {at: (need(.created_at; "artifact.renamed created_at") | t),
                                name: need(.payload.artifact.name; "artifact.renamed artifact.name")}])}' \
    -n --slurpfile doc "$workdir/document.json" --arg project "$project" "$workdir/events.jsonl"
  document_count=$((document_count + 1))

  # Each version at the later of its time and the document's (the text route reads a version at
  # that time: a document's row can be written a few microseconds after its first version). Of the
  # versions sharing one time, as a ledger write can store them, the highest number is the version
  # at that time and every lower one is never current.
  # shellcheck disable=SC2016 # the $ names are jq's
  jq -c "$times$need"'(need(.created_at; "created_at") | t) as $made
    | [.versions[]? | {number: need(.number; "versions.number"), mime,
                       at: ([$made, (need(.created_at; "versions.created_at") | t)] | max)}]
    | group_by(.at) | map(sort_by(.number) | (.[:-1] | map(. + {tied: true})) + [.[-1] + {tied: false}])
    | flatten | sort_by(-.number) | .[]' "$workdir/document.json" >"$workdir/versions.jsonl" 2>"$workdir/jq.err" ||
    fail "record version of document $id: cannot read $(sed -n 's/^jq: error[^:]*: //p' "$workdir/jq.err" | head -n 1)"
  blocks_document
  while IFS=$'\t' read -r number at form; do
    # Every other version that holds markdown, newest first: where a block's id is read.
    jq -r --argjson n "$number" 'select(.mime == null and .number != $n) | "\(.number)\t\(.at)"' \
      "$workdir/versions.jsonl" >"$workdir/others.tsv"
    out="$workdir/version.md"
    : >"$out"
    cut_how="" cut_hidden=0 cut_unverified=0 cut_none=0 refused_code=""
    if [[ "$form" == markdown ]]; then
      if ! read_version_text; then
        form=refused
        versions_refused=$((versions_refused + 1))
      else
        cut_version "$out"
        withheld_unverified=$((withheld_unverified + cut_unverified))
        withheld_unestablished=$((withheld_unestablished + cut_none))
        [[ "$cut_how" == stored ]] || versions_cut=$((versions_cut + 1))
      fi
    fi
    jq -nc --arg document "$id" --argjson number "$number" --arg at "$at" --arg form "$form" \
      --rawfile markdown "$out" --arg how "$cut_how" --argjson hidden "$cut_hidden" \
      --argjson unverified "$cut_unverified" --argjson none "$cut_none" --arg refused "$refused_code" \
      '{record: "version", document: $document, number: $number, at: $at, form: $form,
        markdown: (if $form == "markdown" then $markdown else null end),
        cut: ($how == "cut"),
        withheld: {hidden: $hidden, unverified: $unverified, unestablished: $none},
        refused: (if $refused == "" then null else $refused end)}' >>"$records_file"
    version_count=$((version_count + 1))
  done < <(jq -r '"\(.number)\t\(.at)\t\(if .tied then "tied" elif .mime != null then "file" else "markdown" end)"' "$workdir/versions.jsonl")
  # Each block the item rule hides counts once among the hidden items, whichever versions hold it.
  while IFS=$'\t' read -r block _; do
    hidden block "$ref#b-$(block_id_ref "$block")" ""
  done < <(awk -F'\t' '$2 == "hidden"' "$workdir/states.cache")
}

# ---- the export ------------------------------------------------------------------------------------
readonly -a counters=(issue_count ask_count ask_event_count post_count document_count version_count
                     hidden_count versions_cut versions_refused withheld_unverified withheld_unestablished)
for counter in "${counters[@]}"; do printf -v "$counter" '%d' 0; done
records_file="$workdir/output.jsonl"
: >"$workdir/parents.tsv"
jq -nc --arg project "$project" --arg from "$window_from" --arg to "$window_to" \
  '{record: "corpus", format: "packages/envoy/internal/dispatch/askreplay/records.go",
    project: $project, from: $from, to: $to}' >"$records_file"

worker_pids=()
guard_finished=0
stop_workers() {
  local pid
  for pid in "${worker_pids[@]}"; do
    # Each worker and its children run in their own process group.
    [[ -z "$pid" ]] || kill -TERM -- "-$pid" 2>/dev/null || true
  done
  for pid in "${worker_pids[@]}"; do
    [[ -z "$pid" ]] || wait "$pid" 2>/dev/null || true
  done
}

cleanup_parts() {
  stop_workers
  if ((guard_finished == 0)); then
    dispatch_guard_finish || true
  fi
  rm -rf "$workdir"
}

if ((parts == 4)); then
  dispatch_guard_open
  trap cleanup_parts EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
fi

export_issue() {
  local key="$1" made="$2" parent separator document
  if ! node_visible "dispatch://$key"; then
    hidden issue "dispatch://$key" "$made"
    return
  fi
  get "/issues/$(uri "$key")" >"$workdir/issue.json"
  list_owner_events "/issues/$(uri "$key")" "$workdir/events.jsonl"
  # The project of each parent the issue had, read once.
  printf '{' >"$workdir/parent-projects.json"
  separator=""
  while read -r parent; do
    [[ -n "$parent" ]] || continue
    printf '%s%s:%s' "$separator" "$(jq -n --arg v "$parent" '$v')" "$(jq -n --arg v "$(parent_project "$parent")" '$v')" \
      >>"$workdir/parent-projects.json"
    separator=","
  done < <(jq -r 'select(.type == "issue.created" or .type == "issue.updated") | .payload.parent // empty' "$workdir/events.jsonl" | sort -u)
  printf '}' >>"$workdir/parent-projects.json"
  # The history of a field: its value at each event that wrote it, oldest first, a value equal to
  # the one before it dropped; an issue.updated written before `changed` existed carries none and
  # is read as a write of every field, which only repeats the value in force.
  # shellcheck disable=SC2016 # the $ names are jq's
  write_record "issue $key" '
    def changes($field): [.[] | select(.type == "issue.created"
                                       or (.type == "issue.updated" and (.payload.changed == null or (.payload.changed | index($field)))))
                          | {at: (need(.created_at; "created_at") | t), value: .payload[$field]}]
      | reduce .[] as $e ([]; if length > 0 and (last | .value) == $e.value then . else . + [$e] end);
    $issue[0] as $i | [inputs] | sort_by(.seq)
    | (if any(.[]; .type == "issue.created") then . else error("field titles (no issue.created event)") end)
    | {record: "issue", key: need($i.key; "key"), project: need($i.project; "project"),
       created_at: (need($i.created_at; "created_at") | t),
       titles: (changes("title") | map({at, title: need(.value; "title")})),
       parents: (changes("parent") | map({at, parent: .value,
                                         parent_project: (if .value == null then null else $projects[0][.value] end)}))}' \
    -n --slurpfile issue "$workdir/issue.json" --slurpfile projects "$workdir/parent-projects.json" "$workdir/events.jsonl"
  issue_count=$((issue_count + 1))
  export_asks "dispatch://$key"
  export_posts comment "dispatch://$key"
  export_posts message "dispatch://$key"
  jq -c '.artifacts[]?' "$workdir/issue.json" >"$workdir/documents.jsonl"
  while IFS= read -r document; do
    printf '%s\n' "$document" >"$workdir/document.json"
    export_document "dispatch://$key"
  done <"$workdir/documents.jsonl"
}

export_part() {
  local part="$1" run_dir="$workdir"
  local workdir="$run_dir/part-$part"
  local key made counter index=0 records_file
  mkdir "$workdir"
  : >"$workdir/parents.tsv"
  while IFS=$'\t' read -r key made; do
    if ((index % parts == part)); then
      records_file="$run_dir/issue-$index.jsonl"
      : >"$records_file"
      export_issue "$key" "$made"
    fi
    index=$((index + 1))
  done <"$run_dir/issues.tsv"
  for counter in "${counters[@]}"; do printf '%d\n' "${!counter}"; done >"$workdir/counts"
}

export_parts() {
  local part status i counter index
  local -a counts
  # Group each worker with its children so an interrupted or failed run can stop them together.
  set -m
  for ((part = 0; part < parts; part++)); do
    (set +m; export_part "$part") &
    worker_pids+=("$!")
  done
  set +m
  for ((part = 0; part < parts; part++)); do
    status=0
    wait "${worker_pids[part]}" || status=$?
    ((status == 0)) || fail "issue part $((part + 1)) exited $status"
    worker_pids[part]=""
    mapfile -t counts <"$workdir/part-$part/counts"
    for i in "${!counters[@]}"; do
      counter="${counters[i]}"
      printf -v "$counter" '%d' "$((${!counter} + counts[i]))"
    done
  done
  # The file number is the listing position, not the worker's completion order.
  index=0
  while IFS= read -r _; do
    printf '%s\0' "$workdir/issue-$index.jsonl"
    index=$((index + 1))
  done <"$workdir/issues.tsv" | xargs -0 cat >>"$records_file"
}

list_issues
if ((parts == 1)); then
  while IFS=$'\t' read -r key made; do
    export_issue "$key" "$made"
  done <"$workdir/issues.tsv"
else
  export_parts
fi

# The project's own documents, each with its own event log, asks and comments.
get "/projects/$(uri "$project")/artifacts" | jq -c '.[] | select(.issue_key == null)' >"$workdir/project-documents.jsonl"
while IFS= read -r document; do
  printf '%s\n' "$document" >"$workdir/document.json"
  document_id="$(jq -r '.id' "$workdir/document.json")"
  list_owner_events "/artifacts/$(uri "$document_id")" "$workdir/events.jsonl"
  export_document "dispatch://$project"
  ((document_hidden == 0)) || continue
  document_ref="dispatch://$project/artifact/$(jq -r '.slug' "$workdir/document.json")"
  export_asks "$document_ref"
  export_posts comment "$document_ref"
done <"$workdir/project-documents.jsonl"

if ((parts == 4)); then
  guard_finished=1
  dispatch_guard_finish
fi

# shellcheck disable=SC2016 # the $ names are jq's
jq -nc --argjson issues "$issue_count" --argjson asks "$ask_count" --argjson ask_events "$ask_event_count" \
  --argjson documents "$document_count" --argjson versions "$version_count" --argjson posts "$post_count" \
  --argjson hidden "$hidden_count" --argjson unverified "$withheld_unverified" \
  --argjson unestablished "$withheld_unestablished" --argjson refused "$versions_refused" \
  '{record: "end", issues: $issues, asks: $asks, ask_events: $ask_events, documents: $documents,
    versions: $versions, posts: $posts, hidden: $hidden, blocks_unverified: $unverified,
    blocks_unestablished: $unestablished, versions_refused: $refused}' >>"$records_file"
mv "$records_file" "$output"
chmod 600 "$output"

printf 'project: %s\n' "$project"
printf 'window: %s to %s\n' "$window_from" "$window_to"
printf 'issues exported: %d (hidden: %d)\n' "$issue_count" "$(jq -s '[.[] | select(.record == "hidden" and .kind == "issue")] | length' "$output")"
printf 'asks exported: %d, their state events: %d\n' "$ask_count" "$ask_event_count"
printf 'posts exported: %d\n' "$post_count"
printf 'documents exported: %d, versions: %d (cut: %d; withheld whole for a refused block read: %d)\n' \
  "$document_count" "$version_count" "$versions_cut" "$versions_refused"
printf 'blocks withheld: unverified %d, no established id %d\n' "$withheld_unverified" "$withheld_unestablished"
printf 'hidden items detected: %d (%s)\n' "$hidden_count" \
  "$(jq -rs '[.[] | select(.record == "hidden") | .kind] | group_by(.) | map("\(.[0]) \(length)") | join(", ")' "$output")"
printf 'bytes: %d\n' "$(wc -c <"$output")"
printf 'sha256: %s\n' "$(sha256sum "$output" | cut -d' ' -f1)"
