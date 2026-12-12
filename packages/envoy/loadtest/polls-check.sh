#!/usr/bin/env bash
# polls-check.sh: run-step.sh --before-window hook for the polls steps (README.md "The polls run").
#
#   polls-check.sh <step_out_dir>
#
# Reads $LOADTEST_ROOT/polls-seed.json and $LOADTEST_ROOT/stack.json after `stack.sh reset` has
# recreated database `dispatch` from `dispatch_seed` and started Dispatch. Verifies in Postgres:
#   - block asks count on the seeded block specs
#   - standing copied_from tuples count on the seeded copy documents
#   - reply-chain comments grouped by chain depth (60 depth 1, 30 depth 5, 10 depth 50)
#   - unanchored + anchored asks count and issue messages count
# and reads each listed full-window session (plus a sample of empty-window sessions) over HTTP
# through GET /api/v1/agents/{session_id}/answers?max_chars=8000, confirming total, item counts,
# response sizes and max_chars=8000 truncation. Under cookie sign-in (stack.json's signin, from
# stack.sh's LOADTEST_SIGNIN) it then runs `loadgen polls-maps-check -out <step_out_dir>`, which
# proves Dispatch takes no identity header, signs person-seed in (recorded in the step's
# signins.json) and reads every fixture's and page source's question map as that person. Exits
# non-zero if any count is short or a check refuses.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/common.sh"
resolve_paths

out_dir=${1:-}
POLLS_SEED=$ROOT/polls-seed.json
STACK=$ROOT/stack.json

[ -f "$POLLS_SEED" ] || die "missing polls seed at $POLLS_SEED (seed with stack.sh seed --polls)"
[ -f "$STACK" ] || die "missing stack.json at $STACK"

dispatch_port=$(jq -er '.ports.dispatch' "$STACK")
dispatch_token=$(jq -er '.dispatch_token' "$STACK")

uuid_array_sql() {
  local expr=$1
  jq -er "
    ($expr) |
    if (type != \"array\") or (length == 0) then error(\"empty uuid list\")
    elif all(test(\"^[0-9a-fA-F-]{36}\$\")) then
      \"ARRAY[\" + (map(\"\u0027\" + . + \"\u0027::uuid\") | join(\",\")) + \"]\"
    else error(\"non-uuid id in polls-seed.json\")
    end
  " "$POLLS_SEED"
}

# 1. Block asks count across seeded block specs.
want_block_asks=$(jq -er '[.block_docs[].blocks] | add' "$POLLS_SEED")
block_docs_sql=$(uuid_array_sql '.qmap_doc_blocks')
got_block_asks=$(sql_dispatch -At -c "
  select count(*)
  from asks
  where block_id is not null
    and block_artifact_id = any($block_docs_sql)
")
((got_block_asks >= want_block_asks)) ||
  die "block asks short: got $got_block_asks, want at least $want_block_asks"

# 2. Standing copied_from tuples across seeded copy documents.
want_copies=$(jq -er '.copied_docs | length' "$POLLS_SEED")
copy_docs_sql=$(uuid_array_sql '.qmap_doc_copies')
got_copies=$(sql_dispatch -At -c "
  select count(*)
  from document_blocks d
  cross join lateral (
    select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
    from graph_tuples t
    where t.from_kind = d.node_kind
      and t.from_id = d.node_address
      and t.kind = 'copied_from'
      and t.to_kind = 'ask'
    order by t.to_kind, t.to_id, t.seq desc
  ) c
  where d.artifact_id = any($copy_docs_sql)
    and d.node_address is not null
    and c.asserted
")
((got_copies >= want_copies)) ||
  die "copied_from tuples short: got $got_copies, want at least $want_copies"

# 3. Reply-chain comments by depth via recursive CTE from each chain's deepest comment to its root.
chain_leaves_sql=$(uuid_array_sql '.qmap_comment')
depth_rows=$(sql_dispatch -At -c "
  with recursive walk(start_id, id, reply_to, depth, path) as (
    select c.id, c.id, c.reply_to, 0, array[c.id]
    from comments c
    where c.id = any($chain_leaves_sql)
    union all
    select w.start_id, p.id, p.reply_to, w.depth + 1, w.path || p.id
    from walk w
    join comments p on p.id = w.reply_to
    where w.reply_to is not null and not (p.id = any(w.path))
  ),
  ends as (
    select distinct on (start_id) start_id, depth, reply_to
    from walk
    order by start_id, depth desc
  )
  select depth, count(*)
  from ends
  where reply_to is null
  group by depth
  order by depth
")
declare -A got_depth=()
while IFS='|' read -r d cnt; do
  [ -n "$d" ] || continue
  got_depth[$d]=$cnt
done <<<"$depth_rows"

while IFS=$'\t' read -r d want_cnt; do
  have_cnt=${got_depth[$d]:-0}
  ((have_cnt >= want_cnt)) ||
    die "reply chains of depth $d short: got $have_cnt, want at least $want_cnt"
done < <(jq -er '.reply_chains | group_by(.depth)[] | "\(.[0].depth)\t\(length)"' "$POLLS_SEED")

# 4. Unanchored + anchored asks count.
want_asks=$(jq -er '.qmap_ask | length' "$POLLS_SEED")
asks_sql=$(uuid_array_sql '.qmap_ask')
got_asks=$(sql_dispatch -At -c "select count(*) from asks where id = any($asks_sql)")
((got_asks >= want_asks)) ||
  die "asks count short: got $got_asks, want at least $want_asks"

# 5. Issue messages count.
want_messages=$(jq -er '.qmap_message | length' "$POLLS_SEED")
messages_sql=$(uuid_array_sql '.qmap_message')
got_messages=$(sql_dispatch -At -c "select count(*) from messages where id = any($messages_sql)")
((got_messages >= want_messages)) ||
  die "messages count short: got $got_messages, want at least $want_messages"

# 6. Read every listed full-window session and a sample of empty-window sessions via the answers
# route, keeping the bearer token in a 0600 temp file rather than curl's argv.
hdr=$(mktemp)
trap 'rm -f -- "$hdr"' EXIT
chmod 600 "$hdr"
printf 'Authorization: Bearer %s\n' "$dispatch_token" >"$hdr"

want_passing=$(jq -er '[.answers_windows[] | select(.passes_max_chars)] | length' "$POLLS_SEED")
checked_full=0
got_passing=0
max_body=0
min_full_body=0

while IFS=$'\t' read -r sid want_items want_bytes; do
  body=$(curl -fsS --max-time 10 -H @"$hdr" \
    "http://127.0.0.1:${dispatch_port}/api/v1/agents/${sid}/answers?max_chars=8000") ||
    die "GET answers for full session $sid failed"
  bytes=${#body}
  read -r total items_len returned_chars < <(
    jq -er '[.total, (.items | length), ([.items[].text | length] | add // 0)] | @tsv' <<<"$body"
  ) || die "invalid JSON from answers route for full session $sid"
  ((total >= want_items)) ||
    die "session $sid answers total short: got $total, want at least $want_items"
  ((items_len > 0)) ||
    die "session $sid answers returned 0 items (total $total)"
  if ((want_bytes > 0 && bytes < want_bytes / 2)); then
    die "session $sid answers body size $bytes B far below seeded $want_bytes B"
  fi
  if ((items_len < total || returned_chars > 8000)); then
    got_passing=$((got_passing + 1))
  fi
  if ((min_full_body == 0 || bytes < min_full_body)); then min_full_body=$bytes; fi
  if ((bytes > max_body)); then max_body=$bytes; fi
  checked_full=$((checked_full + 1))
done < <(jq -er '.answers_windows[] | "\(.session_id)\t\(.items)\t\(.body_bytes // 0)"' "$POLLS_SEED")

want_full=$(jq -er '.answers_session_full | length' "$POLLS_SEED")
((checked_full >= want_full)) ||
  die "checked $checked_full full sessions, want at least $want_full"
((got_passing >= want_passing)) ||
  die "windows passing max_chars=8000 short: got $got_passing, want at least $want_passing"

checked_empty=0
min_empty_body=0
while IFS= read -r sid; do
  body=$(curl -fsS --max-time 10 -H @"$hdr" \
    "http://127.0.0.1:${dispatch_port}/api/v1/agents/${sid}/answers?max_chars=8000") ||
    die "GET answers for empty session $sid failed"
  bytes=${#body}
  read -r total items_len < <(jq -er '[.total, (.items | length)] | @tsv' <<<"$body") ||
    die "invalid JSON from answers route for empty session $sid"
  ((total == 0 && items_len == 0)) ||
    die "empty session $sid returned total=$total items=$items_len, want 0"
  if ((min_empty_body == 0 || bytes < min_empty_body)); then min_empty_body=$bytes; fi
  checked_empty=$((checked_empty + 1))
done < <(jq -er '.answers_session_empty | to_entries[] | select(.key % 10 == 0) | .value' "$POLLS_SEED")

summary="polls-check: ok: block_asks=${got_block_asks}/${want_block_asks} copied_from=${got_copies}/${want_copies} chains(d1=${got_depth[1]:-0},d5=${got_depth[5]:-0},d50=${got_depth[50]:-0}) asks=${got_asks}/${want_asks} messages=${got_messages}/${want_messages} full_windows=${checked_full} (passing_max_chars=${got_passing}/${want_passing}, body=${min_full_body}..${max_body}B) empty_sample=${checked_empty} (body=${min_empty_body}B)"
note "$summary"

# 7. Under cookie sign-in, the question maps as a signed-in person reads them. stack.sh loadgen runs
# loadgen from the root, so the step's directory goes to it as an absolute path.
if [ "$(jq -r '.signin // "header"' "$STACK")" = cookie ]; then
  { [ -n "$out_dir" ] && [ -d "$out_dir" ]; } ||
    die "under cookie sign-in polls-check.sh takes the step's directory, where loadgen polls-maps-check records its sign-in in signins.json"
  maps=$("$here/stack.sh" loadgen polls-maps-check -polls-seed "$POLLS_SEED" -out "$(cd -- "$out_dir" && pwd)") ||
    die "loadgen polls-maps-check refused the step (above)"
  note "$maps"
  summary+=$'\n'"$maps"
fi
if [ -n "$out_dir" ] && [ -d "$out_dir" ]; then
  printf '%s\n' "$summary" >"$out_dir/polls-check.txt"
fi
