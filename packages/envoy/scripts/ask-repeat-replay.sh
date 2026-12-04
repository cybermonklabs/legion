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
# It reads only what the replay reads (dispatch://INFRA-7188/comment/6bcc6656-e710-42a4-a6e9-de79a01eb3e8).
# What it writes, for every issue of the project and every document of the project's own:
#   - each issue's dated titles and parents, each parent with the project it is in;
#   - each ask, a question or an approval request, from GET /api/v1/asks/{id}: its owner, author,
#     block, opening time and wording as opened (null where its ask.opened is gone), its edits with
#     the wording each replaced, its answers with the replaced ones, its row and its resolution;
#     and every event of it that asof.AskStateTypes names, from the owner's event log, each with the
#     whole wording, state, answer and resolution it left (restored where a settlement restored a
#     retracted block ask);
#   - each document's dated names (artifact.renamed) and every version. A decisions.md, found as
#     the Decisions view finds one at some time of its rename history (an issue's document at the
#     role's slug decisions-md, or one of kind doc named decisions.md), is read whole, since the
#     replay reads its sections at every trial: a file or an image as a version holding no words,
#     the lower of two versions sharing one time as never current, a version the text route will
#     not read as withheld whole with the code it was refused with, and every other version as
#     stored, or cut where a block of it is withheld (lib/dispatch-blocks.sh, which
#     ask-repeat-scan-cost.sh cuts with too). Every other document reaches the replay through the
#     term statistics alone, which it reads as the last statistics pass before a trial counted
#     them: of such a document only each version current at a pass of the window is read, as
#     stored with its digest checked and no block read, and every other version is written with no
#     text (unread). The passes are one at each multiple of searchterms.StatsInterval since the
#     Unix epoch (askreplay.LastPass), from the last at or before --from to the last before --to;
#   - the block each ask was opened from, in a document other than a decisions.md, read through
#     its node and counted where the item rule hides it;
#   - each comment and issue message with its state events (each event's body where the event
#     holds it whole), the bodies its history keeps where an event edited or deleted it, and its
#     present body where an event does not hold its text whole, from which the reader dates its
#     texts, a text no record holds among them (a deleted post's before its delete, and a body its
#     event cut that no history row and no present row keeps);
#   - each item the token may not read that a listing or an event names, counted with its time
#     where the listing gives one, and nothing else of it.
# Before any of an item's text is read, its node is read through GET /api/v1/references?to=, which
# applies the item rule: the listings and the event logs read by owner or id alone. An issue, an
# ask or a post made at or after --to is not read, since the replay reads no item after its last
# trial; stdout counts them.
#
# The file holds the project's text: it is written with mode 600, and nothing of it is committed.
# Only GET requests are made. The default sends one at a time. With --parts 4, four issue workers
# share a limit of four requests in flight from the start, through one load guard process
# (lib/dispatch_replay_guard.py serve) that admits, makes and times every GET, so a request starts
# no process. The first 500 requests of a run establish a latency baseline. The guard logs its
# baseline, drops, returns and final request median to stderr. HTTP 429, HTTP 5xx or a median above
# twice the baseline drops the limit to one for ten minutes. Three drops in a rolling hour keep it
# at one. Capture stderr to keep the guard log.
# stdout gets counts, the requests made and their median time, bytes and the sha256 only. The run
# fails, naming the record and the field, on any field it cannot read: it drops nothing.
#
# A run keeps its progress beside the output, in <output>.work/ (mode 700; never the token): the
# arguments it was given (args), the issue listing (issues.tsv), every request of every run
# (requests.tsv) and, for each issue exported, what it added to each count (issue-<index>.counts,
# kept until the run succeeds) and, until it is joined, its records (issue-<index>.jsonl, renamed
# into place last, so it alone marks the issue exported). Once every issue is exported, the run
# joins their records in the listing's order into the records file it moves to the output
# (records.jsonl), after the corpus record and before the project's own documents, and records how
# far the join has gone (joined: the index of the issue joined last and the records file's size
# then). Each issue's file is removed once that record names it, so the disk holds the export
# once, and twice only the issue being appended. A run that fails or is interrupted keeps the
# directory and names it on stderr, and the same command run again resumes it: it reads the
# listing kept there, skips each issue already exported or joined and says on stdout how many, cuts
# the records file back to the size the join recorded last, which drops a partial append and the
# project's own documents, and goes on from there. A run with other arguments is refused; a run
# without --to ends at the time it starts, so it never resumes another. The end record and stdout
# count the requests of every run; the guard's baseline and its windows, those of the run in
# progress. A run that succeeds writes the output and removes the directory.
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage: DISPATCH_URL=<url> DISPATCH_TOKEN_FILE=<file> ask-repeat-replay.sh <project> <output.jsonl>
         [--from <RFC3339>] [--to <RFC3339>] [--parts 1|4]

  --from  the window's start, inclusive: the asks the replay tries (default 1970-01-01T00:00:00Z)
  --to    the window's end, exclusive (default the time the export starts)
  --parts  number of issue workers (default 1); 4 uses the load guard and logs to stderr

A run that stops keeps its progress in <output.jsonl>.work/, and the same command resumes it.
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
for tool in python3 sha256sum truncate; do
  command -v "$tool" >/dev/null || { printf '%s is required\n' "$tool" >&2; exit 1; }
done
scripts_dir="$(cd "$(dirname "$0")" && pwd)"
readonly scripts_dir
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-export.sh
. "${scripts_dir}/lib/dispatch-export.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-blocks.sh
. "${scripts_dir}/lib/dispatch-blocks.sh"

# dispatch_export_open checks DISPATCH_URL, DISPATCH_TOKEN_FILE, curl and jq, sets umask 077 (so
# every file below, the output and those of <output>.work/ among them, is mode 600), base and
# workdir, takes the EXIT trap that removes workdir (cleanup_parts takes it over), and writes the
# token header curl and the load guard read.
dispatch_export_open ask-repeat-replay
readonly base
fail() {
  printf 'ask-repeat-replay: %s\n' "$*" >&2
  exit 1
}

window_from="$(pad "$from")"
window_to="$(pad "$to")"
readonly window_from window_to

# The replay's clock, in microseconds since the epoch: a statistics pass at each multiple of
# searchterms.StatsInterval (ten minutes), the first pass of the window the last at or before its
# start and the last the last before its end (askreplay.LastPass).
# shellcheck disable=SC2016 # the $ names are jq's
readonly micros='def us: (.[0:19] + "Z" | fromdateiso8601) * 1000000 + (.[20:26] | tonumber);
                 def pass: (. / $period | floor) * $period;'
readonly pass_period=600000000
pass_range="$(jq -ern --arg from "$window_from" --arg to "$window_to" --argjson period "$pass_period" \
  "$micros"'"\($from | us | pass) \(($to | us) - 1 | pass)"')" ||
  fail "cannot read the statistics passes of the window $window_from to $window_to"
read -r pass_first pass_last <<<"$pass_range"
readonly pass_first pass_last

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

# list_issues writes the project's issue listing to $work/issues.tsv, once for the run, reading it
# one page at a time: each issue as "<key>\t<created_at>\t<made at or after the window's end>".
list_issues() {
  # shellcheck disable=SC2016 # The $ names belong to jq.
  list_issue_rows "$project" "$work/issues.tsv.tmp" \
    "$times"'.issues[] | (.created_at | t) as $made | "\(.key)\t\($made)\t\($made >= $to)"' \
    --arg to "$window_to"
  [[ -s "$work/issues.tsv.tmp" ]] || fail "project $project has no issues"
  mv "$work/issues.tsv.tmp" "$work/issues.tsv"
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

# index_owner_events OWNER indexes its event log once. Each kind's list is in first-event order
# and carries the item's creation time (an older item can have lost its opening event). Each
# per-id file keeps the original log order, which ask_event records use; posts and renames still
# sort by sequence.
index_owner_events() {
  local owner="$1" dir="$workdir/items"
  rm -rf -- "$dir"
  mkdir "$dir"
  : >"$dir/ask"
  : >"$dir/comment"
  : >"$dir/message"

  # shellcheck disable=SC2016 # the $ names are jq's and awk's
  jq -rs --argjson asks "$ask_types" --argjson comments "$comment_types" \
    --argjson messages "$message_types" --arg to "$window_to" --arg owner "$owner" "$times"'
    def kind:
      .type as $type
      | if $asks | index($type) then "ask"
        elif $comments | index($type) then "comment"
        elif $messages | index($type) then "message"
        elif $type == "artifact.renamed" then "rename"
        else empty end;
    map(kind as $kind | ((if $kind == "rename" then .payload.artifact.id else .payload.id end) | strings) as $id
        | {kind: $kind, id: $id, event: .})
    | group_by([.kind, .id])
    | map(.[0] as $item | map(.event) as $events
          | {kind: $item.kind, id: $item.id, events: $events}
            + (if $item.kind == "rename" then {} else
                 ($events | sort_by(.seq)) as $ordered
                 | {first: $ordered[0], created: ($ordered | map(.payload.created_at | strings) | first | t)}
               end))
    | sort_by(.first.seq)[]
    | .kind as $kind | .events as $events | (.id | @uri) as $key
    | (if $kind == "rename" then empty else
         (.first.created_at | t) as $first
         | (($owner + "/" + $kind + "/" + .id) | @uri) as $node
         | "\($kind)\t\(.id)\t\(.created // $first)\t\(.created != null and .created >= $to)\t\($key)\t\($node)"
           + (if $kind == "ask" then "\t\($events | length)" else
                def deleted: .type == ($kind + ".deleted");
                def edited: .type == ($kind + ".edited");
                "\t\(any($events[]; .payload.body_truncated == true or .payload.body == null or deleted))"
                + "\t\(any($events[]; edited or deleted))"
              end)
       end),
      ($events[] | "\($kind)-\($key)\t\(@json)")' "$workdir/events.jsonl" |
    index_dir="$dir" awk '{
      tab = index($0, "\t")
      file = ENVIRON["index_dir"] "/" substr($0, 1, tab - 1)
      print substr($0, tab + 1) >> file
      if (close(file) != 0) exit 1
    }'
}

# ---- asks ------------------------------------------------------------------------------------------
# export_asks BASE writes each ask in the owner's index, read through its node BASE/ask/<id>
# first; one the token may not read is counted, with every event of it left out.
# Each block an ask was opened from is noted in $workdir/ask-blocks.tsv for export_ask_blocks.
export_asks() {
  local base_ref="$1" ask first_at after key node event_count
  while IFS=$'\t' read -r ask first_at after key node event_count; do
    if [[ "$after" == true ]]; then
      asks_after=$((asks_after + 1))
      continue
    fi
    if ! node_visible "$base_ref/ask/$ask" "$node"; then
      hidden ask "$base_ref/ask/$ask" "$first_at"
      continue
    fi
    get "/asks/$key" >"$workdir/ask.json"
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
      -n --slurpfile ask "$workdir/ask.json" --arg project "$project" "$workdir/items/ask-$key"
    jq -r 'select(.record == "ask" and .block_id != null and .block_artifact_id != null)
      | "\(.block_artifact_id)\t\(.block_id)\t\(.id)\t\(.block_artifact_id | @uri)"' "$workdir/record.jsonl" >>"$workdir/ask-blocks.tsv"
    ask_count=$((ask_count + 1))
    ask_event_count=$((ask_event_count + event_count))
  done <"$workdir/items/ask"
}

# ---- posts -----------------------------------------------------------------------------------------
# export_posts KIND BASE writes each comment or message (KIND) in the owner's index, read through
# its node BASE/<kind>/<id> first: its state events, each with its body
# where the event holds it whole (an event's body is cut at what an event carries,
# body_truncated, and a deleted post's events hold none); the bodies its history keeps (GET
# /api/v1/{comments,messages}/{id}/history, every page, oldest first: one row for each of its
# edits and deletes from the time post_body_history began), read only where an event edited or
# deleted it, and null where none did; and its present body (GET /api/v1/{comments,messages}/{id}),
# read only where an event does not hold its text whole (including a delete), and null otherwise.
# The full state events also carry the post's owner and creation time.
# The reader dates its texts from them using the same rule as a past-time server read.
export_posts() {
  local kind="$1" base_ref="$2" post first_at after key node read_body read_history before page entries
  while IFS=$'\t' read -r post first_at after key node read_body read_history; do
    if [[ "$after" == true ]]; then
      posts_after=$((posts_after + 1))
      continue
    fi
    if ! node_visible "$base_ref/$kind/$post" "$node"; then
      hidden "$kind" "$base_ref/$kind/$post" "$first_at"
      continue
    fi
    if [[ "$read_body" == true ]]; then
      get "/${kind}s/$key" >"$workdir/post.json"
    else
      printf 'null\n' >"$workdir/post.json"
      posts_body_skipped=$((posts_body_skipped + 1))
    fi
    : >"$workdir/history.jsonl"
    if [[ "$read_history" == true ]]; then
      before=""
      while :; do
        page="$(get "/${kind}s/$key/history${before:+?before=$(uri "$before")}")"
        jq -c '.entries[]' <<<"$page" >>"$workdir/history.jsonl"
        entries="$(jq -r '.entries | "\(length) \(.[-1].edited_at)"' <<<"$page")"
        read -r entries before <<<"$entries"
        ((entries > 0)) || break
      done
    else
      posts_history_skipped=$((posts_history_skipped + 1))
    fi
    # shellcheck disable=SC2016 # the $ names are jq's
    write_record "$kind $post" '
      ([inputs] | sort_by(.seq)) as $events
      | (if ($events | length) == 0 then error("field events (no state event of it)") else . end)
      | (if $post[0] == null then $events[0].payload + {body: null} else $post[0][$kind] end) as $p
      | {record: "post", kind: $kind, id: need($p.id; "id"), project: $project,
         issue_key: $p.issue_key, artifact_id: $p.artifact_id, ask_id: $p.ask_id,
         created_at: (need($p.created_at; "created_at") | t),
         deleted_at: (if $p.deleted_at == null then null else ($p.deleted_at | t) end),
         body: $p.body,
         events: [$events[] | ((.payload.body_truncated // false) == true) as $cut
                  | {at: (need(.created_at; "events created_at") | t), type: need(.type; "events type"),
                     body: (if $cut then null else .payload.body end), cut: $cut}],
         history: (if $read_history | not then null
                   else [$history | reverse | .[] | {at: (need(.edited_at; "history edited_at") | t),
                                                     body: need(.body; "history body")}] end)}' \
      -n --slurpfile post "$workdir/post.json" --slurpfile history "$workdir/history.jsonl" \
      --argjson read_history "$read_history" --arg kind "$kind" --arg project "$project" "$workdir/items/$kind-$key"
    post_count=$((post_count + 1))
  done <"$workdir/items/$kind"
}

# ---- documents -------------------------------------------------------------------------------------
# document_fields reads the listing entry's fields used outside jq in one call.
document_fields() {
  jq -r '"\(.id)\t\(.slug)\t\(.created_at)\t\(.id | @uri)"' "$workdir/document.json"
}

# export_document BASE ID SLUG CREATED KEY writes the document in document.json and its versions,
# read through its node BASE/artifact/<slug> first. It sets document_hidden if the token may not
# read the node and saves the document's read state by id for export_ask_blocks.
export_document() {
  local base_ref="$1" id="$2" slug="$3" made="$4" key="$5" decisions form out checked ref number at renames
  document_hidden=0
  [[ "$id" != null && "$slug" != null && "$made" != null ]] ||
    fail "record document: cannot read field id, slug or created_at of $(jq -c '{id, slug, name}' "$workdir/document.json")"
  ref="$base_ref/artifact/$slug"
  if ! node_visible "$ref"; then
    hidden artifact "$ref" "$made"
    document_hidden=1
    jq -nc --arg id "$id" '{id: $id, hidden: true}' >"$workdir/items/document-$key"
    return
  fi
  renames="$workdir/items/rename-$key"
  [[ -f "$renames" ]] || renames=/dev/null
  # shellcheck disable=SC2016 # the $ names are jq's
  write_record "document $id" '
    $doc[0] as $d
    | ([inputs] | sort_by(.seq)) as $renames
    | {record: "document", id: $d.id, project: $project, issue_key: $d.issue_key, slug: $d.slug,
       kind: need($d.kind; "kind"), role: ($d.role // null), created_at: ($d.created_at | t),
       names: ([{at: ($d.created_at | t), name: (($renames | first | .payload.previous_name) // need($d.name; "name"))}]
               + [$renames[] | {at: (need(.created_at; "artifact.renamed created_at") | t),
                                name: need(.payload.artifact.name; "artifact.renamed artifact.name")}])}' \
    -n --slurpfile doc "$workdir/document.json" --arg project "$project" "$renames"
  document_count=$((document_count + 1))
  # A decisions.md as the Decisions view finds one at some time (api/decisions.go
  # issueDecisionsDocument, askreplay's DecisionsDocumentAt), by the names the record just written
  # holds.
  decisions="$(jq '.issue_key != null and (.slug == "decisions-md" or (.kind == "doc" and any(.names[]; .name == "decisions.md")))' \
    "$workdir/record.jsonl")"

  # Each version at the later of its time and the document's (the text route reads a version at
  # that time: a document's row can be written a few microseconds after its first version). Of the
  # versions sharing one time, as a ledger write can store them, the highest number is the version
  # at that time and every lower one is never current. A decisions.md's every other version that
  # holds markdown is read whole; another document's is read as stored where it is current at a
  # statistics pass of the window, from its time to the next version's, and else not read.
  # shellcheck disable=SC2016 # the $ names are jq's
  jq -c --argjson decisions "$decisions" --argjson first "$pass_first" --argjson last "$pass_last" \
    --argjson period "$pass_period" "$times$need$micros"'(need(.created_at; "created_at") | t) as $made
    | [.versions[]? | {number: need(.number; "versions.number"), mime,
                       at: ([$made, (need(.created_at; "versions.created_at") | t)] | max)}]
    | group_by(.at) | map(sort_by(.number)) as $groups
    | [$groups | to_entries[] | .key as $index | .value as $group
       | ($groups[$index + 1][0].at | if . == null then null else us end) as $next
       | $group[-1] as $winner
       | ([((($winner.at | us) + $period - 1) | pass), $first] | max) as $pass
       | ($group[:-1][] | . + {form: (if $decisions then "tied" else "unread" end)}),
         ($winner | . + {form: (if $decisions then (if .mime != null then "file" else "markdown" end)
                                elif $pass > $last or ($next != null and $pass >= $next) then "unread"
                                elif .mime != null then "file"
                                else "stored" end)})]
    | sort_by(-.number)[]' "$workdir/document.json" >"$workdir/versions.jsonl" 2>"$workdir/jq.err" ||
    fail "record version of document $id: cannot read $(sed -n 's/^jq: error[^:]*: //p' "$workdir/jq.err" | head -n 1)"
  jq -c --arg id "$id" --arg ref "$ref" --argjson decisions "$decisions" -s \
    '{id: $id, hidden: false, ref: $ref, decisions: $decisions, versions: [.[] | select(.mime == null) | .number]}' \
    "$workdir/versions.jsonl" >"$workdir/items/document-$key"
  blocks_document
  while IFS=$'\t' read -r number at form; do
    out="$workdir/version.md"
    : >"$out"
    cut_how="" cut_hidden=0 cut_unverified=0 cut_none=0 refused_code="" checked=""
    case $form in
      markdown)
        # Every other version that holds markdown, newest first: where a block's id is read.
        jq -r --argjson n "$number" 'select(.mime == null and .number != $n) | "\(.number)\t\(.at)"' \
          "$workdir/versions.jsonl" >"$workdir/others.tsv"
        if ! read_version_text; then
          form=refused
          versions_refused=$((versions_refused + 1))
        else
          cut_version "$out"
          checked=checked
          versions_read=$((versions_read + 1))
          withheld_unverified=$((withheld_unverified + cut_unverified))
          withheld_unestablished=$((withheld_unestablished + cut_none))
          [[ "$cut_how" == stored ]] || versions_cut=$((versions_cut + 1))
        fi
        ;;
      stored)
        stored_version "$out"
        form=markdown checked=unchecked
        versions_read=$((versions_read + 1))
        ;;
      unread) versions_unread=$((versions_unread + 1)) ;;
    esac
    jq -nc --arg document "$id" --argjson number "$number" --arg at "$at" --arg form "$form" \
      --rawfile markdown "$out" --arg checked "$checked" --arg how "$cut_how" --argjson hidden "$cut_hidden" \
      --argjson unverified "$cut_unverified" --argjson none "$cut_none" --arg refused "$refused_code" \
      '{record: "version", document: $document, number: $number, at: $at, form: $form,
        markdown: (if $form == "markdown" then $markdown else null end),
        blocks: (if $checked == "" then null else $checked end),
        cut: ($how == "cut"),
        withheld: {hidden: $hidden, unverified: $unverified, unestablished: $none},
        refused: (if $refused == "" then null else $refused end)}' >>"$records_file"
    version_count=$((version_count + 1))
  done < <(jq -r '"\(.number)\t\(.at)\t\(.form)"' "$workdir/versions.jsonl")
  # Each block the item rule hides counts once among the hidden items, whichever versions hold it.
  while IFS=$'\t' read -r block _; do
    hidden block "$ref#b-$(block_id_ref "$block")" ""
  done < <(awk -F'\t' '$2 == "hidden"' "$workdir/states.cache")
}

# export_ask_blocks reads, through its node, each block an ask of the owner just exported was
# opened from ($workdir/ask-blocks.tsv) in a visible document other than a decisions.md, and
# counts it where the item rule hides it. Try the live node first, then pins to past versions:
# a pin's 404 `no block` means hidden if the version's own text names it (holds), and absent
# otherwise. This checks no other block in an ordinary document.
export_ask_blocks() {
  local artifact block ask key entry encoded number probed id ref
  while IFS=$'\t' read -r artifact block ask key; do
    entry="$workdir/items/document-$key"
    [[ -f "$entry" ]] ||
      fail "record ask $ask: cannot read field block_artifact_id: $artifact is no document of the ask's owner"
    ref="$(jq -r 'select((.hidden or .decisions) | not) | .ref' "$entry")"
    [[ -n "$ref" ]] || continue
    id="$artifact"
    encoded="$(block_id_ref "$block")"
    probed="$(probe "$ref#b-$encoded")" || exit 1
    [[ "$probed" != visible ]] || continue
    while read -r number; do
      probed="$(probe "$ref#b-$encoded@v$number")" || exit 1
      if [[ "$probed" == visible ]]; then
        break
      elif [[ "$probed" == absent ]] && holds "$number" "$block"; then
        hidden block "$ref#b-$encoded" ""
        break
      fi
    done < <(jq -r '.versions[]' "$entry")
  done < <(awk -F'\t' '!seen[$1 FS $2]++' "$workdir/ask-blocks.tsv")
}

# ---- the export ------------------------------------------------------------------------------------
readonly -a counters=(issue_count ask_count ask_event_count post_count document_count version_count
                     hidden_count versions_cut versions_refused withheld_unverified withheld_unestablished
                     versions_read versions_unread posts_body_skipped posts_history_skipped asks_after posts_after)
for counter in "${counters[@]}"; do printf -v "$counter" '%d' 0; done

worker_pids=()
work_kept=0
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
  local status=$?
  stop_workers
  dispatch_guard_finish || true
  if ((status != 0 && work_kept)); then
    printf 'ask-repeat-replay: stopped; %s keeps the issues exported so far, and the same command resumes the run\n' \
      "$work" >&2
  fi
  rm -rf "$workdir"
}

trap cleanup_parts EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The run's progress (the header says what each file holds). A run without --to reads the time it
# started as its end, so its arguments match no earlier run's.
readonly work="$output.work" run_args="$project --from $from --to $to --parts $parts"
records_file="$work/records.jsonl"
resumed=0
if [[ -e "$work" ]]; then
  kept_args=""
  [[ ! -f "$work/args" ]] || kept_args="$(<"$work/args")"
  [[ "$kept_args" == "$run_args" ]] ||
    fail "$work holds the run of \"$kept_args\", not of \"$run_args\": run that command to resume it, or remove the directory to start again (a run without --to ends at the time it starts, so it never resumes an earlier run)"
  resumed=1
else
  mkdir -m 700 "$work"
  printf '%s\n' "$run_args" >"$work/args"
fi
work_kept=1
dispatch_requests_log "$work/requests.tsv"
# How far a join has gone (join_issues): the index of the issue joined last, -1 before the first,
# and the records file's size then.
joined=-1 joined_size=0
[[ ! -f "$work/joined" ]] || read -r joined joined_size <"$work/joined"
if ((parts == 4)); then
  dispatch_guard_open
fi

export_issue() {
  local key="$1" made="$2" parent separator document fields id slug document_made document_key
  local base_ref="dispatch://$key"
  if ! node_visible "$base_ref"; then
    hidden issue "$base_ref" "$made"
    return
  fi
  : >"$workdir/ask-blocks.tsv"
  get "/issues/$(uri "$key")" >"$workdir/issue.json"
  list_events "$key" "$workdir/events.jsonl"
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
  index_owner_events "$base_ref"
  export_asks "$base_ref"
  export_posts comment "$base_ref"
  export_posts message "$base_ref"
  jq -c '.artifacts[]?' "$workdir/issue.json" >"$workdir/issue-documents.jsonl"
  while IFS= read -r document; do
    printf '%s\n' "$document" >"$workdir/document.json"
    fields="$(document_fields)"
    IFS=$'\t' read -r id slug document_made document_key <<<"$fields"
    export_document "$base_ref" "$id" "$slug" "$document_made" "$document_key"
  done <"$workdir/issue-documents.jsonl"
  export_ask_blocks
}

# export_part PART exports each issue of the listing whose index is PART modulo parts and that no
# run has exported or joined yet, into its own records and counts in $work.
export_part() {
  local part="$1" run_dir="$workdir"
  local workdir="$run_dir/part-$part"
  local key made counter index=0 records_file done_file
  mkdir "$workdir"
  : >"$workdir/parents.tsv"
  while IFS=$'\t' read -r key made; do
    done_file="$work/issue-$index.jsonl"
    if ((index % parts == part && index > joined)) && [[ ! -f "$done_file" ]]; then
      records_file="$done_file.tmp"
      : >"$records_file"
      for counter in "${counters[@]}"; do printf -v "$counter" '%d' 0; done
      export_issue "$key" "$made"
      for counter in "${counters[@]}"; do printf '%d\n' "${!counter}"; done >"$work/issue-$index.counts.tmp"
      mv "$work/issue-$index.counts.tmp" "$work/issue-$index.counts"
      mv "$records_file" "$done_file"
    fi
    index=$((index + 1))
  done <"$run_dir/issues.tsv"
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
  done
  # Each issue's counts, whichever run exported it.
  for ((index = 0; index < issue_total; index++)); do
    mapfile -t counts <"$work/issue-$index.counts"
    for i in "${!counters[@]}"; do
      counter="${counters[i]}"
      printf -v "$counter" '%d' "$((${!counter} + counts[i]))"
    done
  done
}

# record_joined INDEX records that the records file ends with the issue INDEX, and its size now,
# written whole under another name and renamed, so a run stopped at any point leaves one whole.
record_joined() {
  printf '%d %d\n' "$1" "$(wc -c <"$records_file")" >"$work/joined.tmp"
  mv "$work/joined.tmp" "$work/joined"
}

# join_issues appends each issue's records to the records file in the listing's order, not the
# order the parts finished in, whichever run exported it, and removes the issue's file once its
# place is recorded. The corpus record opens the file when the join starts. A join a run stopped
# goes on from the issue after the one joined last, with the file cut back to the size it had then.
join_issues() {
  local index held=0
  if [[ -f "$work/joined" ]]; then
    [[ ! -f "$records_file" ]] || held="$(wc -c <"$records_file")"
    ((held >= joined_size)) ||
      fail "$records_file holds $held bytes, fewer than the $joined_size $work/joined records: remove $work to start again"
    truncate -s "$joined_size" "$records_file"
    # A run stopped between the record and the removal leaves the issue's file.
    ((joined < 0)) || rm -f "$work/issue-$joined.jsonl"
  else
    jq -nc --arg project "$project" --arg from "$window_from" --arg to "$window_to" \
      '{record: "corpus", format: "packages/envoy/internal/dispatch/askreplay/records.go",
        project: $project, from: $from, to: $to}' >"$records_file"
    record_joined -1
  fi
  for ((index = joined + 1; index < issue_total; index++)); do
    cat "$work/issue-$index.jsonl" >>"$records_file"
    record_joined "$index"
    rm "$work/issue-$index.jsonl"
  done
}

[[ -f "$work/issues.tsv" ]] || list_issues
# The issues made before the window's end, numbered by their place in the listing; issues_after
# counts the others.
awk -F'\t' '$3 == "false" { print $1 "\t" $2 }' "$work/issues.tsv" >"$workdir/issues.tsv"
issues_after="$(awk -F'\t' '$3 != "false"' "$work/issues.tsv" | wc -l)"
issue_total="$(wc -l <"$workdir/issues.tsv")"
if ((resumed)); then
  # The issues joined, and those exported and not joined yet.
  exported=$((joined + 1))
  for ((index = joined + 1; index < issue_total; index++)); do
    [[ ! -f "$work/issue-$index.jsonl" ]] || exported=$((exported + 1))
  done
  printf 'resumed: %d of %d issues already exported in %s\n' "$exported" "$issue_total" "$work"
fi
export_parts
join_issues

# The project's own documents, each with its own event log, asks and comments. A run that resumes
# a join that had reached them exports them again: the join cut the records file back to its last
# issue.
get "/projects/$(uri "$project")/artifacts" | jq -c '.[] | select(.issue_key == null)' >"$workdir/project-documents.jsonl"
while IFS= read -r document; do
  : >"$workdir/ask-blocks.tsv"
  printf '%s\n' "$document" >"$workdir/document.json"
  fields="$(document_fields)"
  IFS=$'\t' read -r document_id document_slug document_made document_key <<<"$fields"
  document_ref="dispatch://$project/artifact/$document_slug"
  list_owner_events "/artifacts/$document_key" "$workdir/events.jsonl"
  index_owner_events "$document_ref"
  export_document "dispatch://$project" "$document_id" "$document_slug" "$document_made" "$document_key"
  ((document_hidden == 0)) || continue
  export_asks "$document_ref"
  export_posts comment "$document_ref"
  export_ask_blocks
done <"$workdir/project-documents.jsonl"

dispatch_guard_finish
read -r requests request_median < <(dispatch_requests_measure)

# shellcheck disable=SC2016 # the $ names are jq's
jq -nc --argjson issues "$issue_count" --argjson asks "$ask_count" --argjson ask_events "$ask_event_count" \
  --argjson documents "$document_count" --argjson versions "$version_count" --argjson posts "$post_count" \
  --argjson hidden "$hidden_count" --argjson unverified "$withheld_unverified" \
  --argjson unestablished "$withheld_unestablished" --argjson refused "$versions_refused" \
  --argjson read "$versions_read" --argjson unread "$versions_unread" \
  --argjson body_skipped "$posts_body_skipped" --argjson history_skipped "$posts_history_skipped" \
  --argjson requests "$requests" --argjson median "$request_median" \
  '{record: "end", issues: $issues, asks: $asks, ask_events: $ask_events, documents: $documents,
    versions: $versions, posts: $posts, hidden: $hidden, blocks_unverified: $unverified,
    blocks_unestablished: $unestablished, versions_refused: $refused,
    versions_read: $read, versions_unread: $unread,
    posts_body_skipped: $body_skipped, posts_history_skipped: $history_skipped,
    requests: $requests, request_median_seconds: $median}' >>"$records_file"
mv "$records_file" "$output"
chmod 600 "$output"
work_kept=0
rm -rf "$work"

printf 'project: %s\n' "$project"
printf 'window: %s to %s\n' "$window_from" "$window_to"
printf 'issues exported: %d (hidden: %d)\n' "$issue_count" "$(jq -s '[.[] | select(.record == "hidden" and .kind == "issue")] | length' "$output")"
printf 'asks exported: %d, their state events: %d\n' "$ask_count" "$ask_event_count"
printf 'posts exported: %d (present body not read: %d; history not read: %d)\n' \
  "$post_count" "$posts_body_skipped" "$posts_history_skipped"
printf 'filed after the window, not read: issues %d, asks %d, posts %d\n' "$issues_after" "$asks_after" "$posts_after"
printf 'documents exported: %d, versions: %d (read: %d; not read, current at no statistics pass: %d; cut: %d; withheld whole for a refused block read: %d)\n' \
  "$document_count" "$version_count" "$versions_read" "$versions_unread" "$versions_cut" "$versions_refused"
printf 'blocks withheld: unverified %d, no established id %d\n' "$withheld_unverified" "$withheld_unestablished"
printf 'hidden items detected: %d (%s)\n' "$hidden_count" \
  "$(jq -rs '[.[] | select(.record == "hidden") | .kind] | group_by(.) | map("\(.[0]) \(length)") | join(", ")' "$output")"
printf 'requests: %d, median %s s\n' "$requests" "$request_median"
printf 'bytes: %d\n' "$(wc -c <"$output")"
printf 'sha256: %s\n' "$(sha256sum "$output" | cut -d' ' -f1)"
