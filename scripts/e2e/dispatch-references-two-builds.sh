#!/usr/bin/env bash

set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/two-builds.sh
. "$root/scripts/e2e/lib/two-builds.sh"

sample_file=''
shapes=''
head_sha=''
setup_args=()
while [ $# -gt 0 ]; do
  case "$1" in
    --sample)
      [ $# -ge 2 ] || fail "--sample takes the file of the issue keys to compare"
      sample_file=$2
      shift 2
      [ -n "$sample_file" ] || fail "--sample takes the file of the issue keys to compare"
      ;;
    --sample=*)
      sample_file=${1#--sample=}
      shift
      [ -n "$sample_file" ] || fail "--sample takes the file of the issue keys to compare"
      ;;
    --shapes)
      [ $# -ge 2 ] || fail "--shapes takes the share of production's size to seed, such as 0.01 or 1"
      shapes=$2
      shift 2
      [[ "$shapes" =~ ^[0-9]*\.?[0-9]+$ ]] || fail "--shapes takes the share of production's size to seed, such as 0.01 or 1"
      ;;
    *)
      setup_args+=("$1")
      shift
      ;;
  esac
done

base_port=${REFERENCES_TWO_BUILDS_BASE_PORT:-}
head_port=${REFERENCES_TWO_BUILDS_HEAD_PORT:-}
envoy_port=${REFERENCES_TWO_BUILDS_ENVOY_PORT:-}
[ -z "$shapes" ] || [ -z "$sample_file" ] || fail "--shapes seeds the issues it compares, so it takes no --sample"
if [ -n "$sample_file$shapes" ]; then
  call_seconds=120
  base_start_seconds=1800
  head_start_seconds=1800
  private_project=''
  embedder=()
else
  call_seconds=30
  base_start_seconds=120
  head_start_seconds=120
  private_project=PRIV
  embedder=(DISPATCH_DEV_EMBEDDER=1)
fi
two_builds_setup 'dispatch references two builds e2e' "${setup_args[@]}"

references_prerequisites() {
  local tool
  for tool in jq; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  two_builds_head_commit
  [ -z "$sample_file" ] || sample_prerequisites
}

sql_exec() {
  psql_env database_url -X -q -v ON_ERROR_STOP=1 -c "set statement_timeout = 0" -c "$1" >/dev/null ||
    fail "SQL failed: $1"
}

sql_value() {
  psql_env database_url -X -q -v ON_ERROR_STOP=1 -tAc "$1" || fail "SQL query failed: $1"
}

read_sample() {
  local line
  [ -e "$sample_file" ] || fail "the --sample file $sample_file does not exist"
  if [ -d "$sample_file" ] || [ ! -r "$sample_file" ]; then
    fail "the --sample file $sample_file cannot be read"
  fi
  sample_keys=()
  while IFS=$' \t\r' read -r line || [ -n "$line" ]; do
    case "$line" in
      '' | '#'*) continue ;;
    esac
    [[ "$line" =~ ^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$ ]] ||
      fail "the --sample file $sample_file holds '$line', which is no issue key"
    sample_keys+=("$line")
  done <"$sample_file"
  [ "${#sample_keys[@]}" -gt 0 ] || fail "the --sample file $sample_file holds no issue key"
  sample_array="{$(
    IFS=,
    printf '%s' "${sample_keys[*]}"
  )}"
  note "sample: ${#sample_keys[@]} issue keys from $sample_file"
}

pages_prerequisites() {
  [ "$(sql_value "select rolsuper from pg_roles where rolname = current_user")" = t ] ||
    fail "the role of DATABASE_URL must be a superuser, which alone may load auto_explain, by which this run counts pages"
}

sample_prerequisites() {
  local missing
  [ "$(sql_value "select to_regclass('public.issues') is not null")" = t ] ||
    fail "DATABASE_URL names a database with no issues table: the sample mode reads a copy that already holds Dispatch's data"
  [ "$(sql_value "select exists (select 1 from issues)")" = t ] ||
    fail "DATABASE_URL names a database whose issues table is empty: the sample mode reads a copy that already holds Dispatch's data"
  missing=$(sql_value "select s.key from unnest('$sample_array'::text[]) with ordinality as s (key, n) where not exists (select 1 from issues i where i.key = s.key) order by s.n limit 1")
  [ -z "$missing" ] || fail "the --sample file $sample_file names $missing, which is no issue of the database"
}

sign_in_as() {
  local name=$1 email=$2
  sign_in "$email" || fail "could not sign $email in on $target_url"
  cp "$work/person-cookies" "$work/cookies-$name"
}

sign_in_readers() {
  sign_in_as alice alice@example.com
  sign_in_as bob bob@example.com
  sign_in_as carol carol@example.com
  sign_in_as erin erin@example.com
  sign_in_as frank frank@example.com
  note "readers: alice@example.com (author, $private_project owner); bob@example.com (full member, not on $private_project); carol@example.com (full member, listed on $private_project); erin@example.com (limited member, listed on $private_project); frank@example.com (limited member, unlisted); shared-bearer (agent token, no reader)"
}

call_alice() {
  local method=$1 path=$2 body=${3:-} out status
  local -a data=()
  [ -z "$body" ] || data=(-H 'Content-Type: application/json' -d "$body")
  out=$(mktemp "$work/call.XXXXXX")
  status=$(curl -sS -o "$out" -w '%{http_code}' --max-time "$call_seconds" -X "$method" \
    -b "$work/cookies-alice" -H "Origin: $target_url" "${data[@]}" "$target_url$path") || status=000
  case "$status" in
    2??)
      cat "$out"
      rm -f "$out"
      ;;
    *)
      echo "$method $path answered $status: $(cat "$out")" >&2
      rm -f "$out"
      return 1
      ;;
  esac
}

grant_private_access() {
  local project=$1
  sql_exec "
  update projects set owner = 'alice@example.com', visibility = 'private' where key = '$project';
  insert into project_access (project_key, principal_kind, principal, added_by)
  values
    ('$project', 'person', 'carol@example.com', '{\"kind\":\"user\",\"id\":\"alice@example.com\"}'::jsonb),
    ('$project', 'person', 'erin@example.com', '{\"kind\":\"user\",\"id\":\"alice@example.com\"}'::jsonb)
  on conflict do nothing;
  update people set member_kind = 'restricted'
  where email in ('erin@example.com', 'frank@example.com');
"
}

find_block_id() {
  local artifact_id=$1 substring=$2 text_json blocks_json
  text_json=$(call_alice GET "/api/v1/artifacts/$artifact_id/text") ||
    fail "could not read text of artifact $artifact_id"
  blocks_json=$(call_alice GET "/api/v1/artifacts/$artifact_id/blocks") ||
    fail "could not read blocks of artifact $artifact_id"
  # shellcheck disable=SC2016 # JavaScript for bun, not shell expansion
  TEXT_JSON="$text_json" BLOCKS_JSON="$blocks_json" SUBSTR="$substring" bun -e '
    const md = JSON.parse(process.env.TEXT_JSON).markdown;
    const blocks = JSON.parse(process.env.BLOCKS_JSON);
    const sub = process.env.SUBSTR;
    for (const b of blocks) {
      if (md.slice(b.from, b.to).includes(sub)) {
        console.log(b.id);
        process.exit(0);
      }
    }
    console.error(`no block holding ${JSON.stringify(sub)}`);
    process.exit(1);
  ' || fail "could not locate block holding '$substring' in artifact $artifact_id"
}

handbook_id=''
handbook_ask_id=''
handbook_comment_id=''
pub2_spec_id=''
plan_id=''
notes_id=''
aside_id=''
priv1_spec_id=''
held_id=''
thread_id=''
block_reply_id=''
citing_id=''
public_holder_id=''
message_id=''
cited_msg_id=''
question_id=''
asked_id=''
moved_id=''
footnoted_id=''
loose_id=''
status_id=''
deleted_id=''
cuts=()

readers_json() {
  jq -n --arg work "$work" --arg private "$private_project" '[
    {name: ("alice@example.com (author, " + $private + " owner)"), kind: "cookie", jar: ($work + "/cookies-alice")},
    {name: ("bob@example.com (full member, not on " + $private + ")"), kind: "cookie", jar: ($work + "/cookies-bob")},
    {name: ("carol@example.com (full member, listed on " + $private + ")"), kind: "cookie", jar: ($work + "/cookies-carol")},
    {name: ("erin@example.com (limited member, listed on " + $private + ")"), kind: "cookie", jar: ($work + "/cookies-erin")},
    {name: "frank@example.com (limited member, unlisted)", kind: "cookie", jar: ($work + "/cookies-frank")},
    {name: "shared-bearer (agent token, no reader)", kind: "bearer"}
  ]'
}

fixture_manifest() {
  local stage=$1 mode=$2 since_seq
  since_seq=$(sql_value "select coalesce((select min(source_seq) from graph_edges where source_seq is not null), 0)")

  jq -n \
    --arg stage "$stage" \
    --arg mode "$mode" \
    --arg base_url "$base_url" \
    --arg head_url "$head_url" \
    --arg since_seq "$since_seq" \
    --arg timeout_ms "$((call_seconds * 1000))" \
    --arg work "$work" \
    --arg handbook_id "$handbook_id" \
    --arg handbook_ask_id "$handbook_ask_id" \
    --arg handbook_comment_id "$handbook_comment_id" \
    --arg pub2_spec_id "$pub2_spec_id" \
    --arg plan_id "$plan_id" \
    --arg notes_id "$notes_id" \
    --arg aside_id "$aside_id" \
    --arg priv1_spec_id "$priv1_spec_id" \
    --arg held_id "$held_id" \
    --arg thread_id "$thread_id" \
    --arg block_reply_id "$block_reply_id" \
    --arg citing_id "$citing_id" \
    --arg public_holder_id "$public_holder_id" \
    --arg message_id "$message_id" \
    --arg cited_msg_id "$cited_msg_id" \
    --arg question_id "$question_id" \
    --arg asked_id "$asked_id" \
    --arg placed_id "$placed_id" \
    --arg reworded_id "$reworded_id" \
    --arg moved_id "$moved_id" \
    --arg footnoted_id "$footnoted_id" \
    --arg loose_id "$loose_id" \
    --arg status_id "$status_id" \
    --arg deleted_id "$deleted_id" \
    --argjson readers "$(readers_json)" \
    --args \
    '{
      stage: $stage,
      mode: $mode,
      baseUrl: $base_url,
      headUrl: $head_url,
      sinceSeq: $since_seq,
      timeoutMs: ($timeout_ms | tonumber),
      pagesLogs: {base: ($work + "/logs/base_relay.log"), head: ($work + "/logs/head_relay.log")},
      readers: $readers,
      issues: ["PUB-1", "PUB-2", "PUB-3", "PRIV-1"],
      cuts: $ARGS.positional,
      items: {
        comments: [
          {label: "an edited comment with replies to its parts", id: $thread_id},
          {label: "a reply to a part", id: $block_reply_id},
          {label: "a comment that cites parts", id: $citing_id},
          {label: "a deleted comment", id: $deleted_id},
          {label: "a status comment", id: $status_id},
          {label: "an edited comment of the conversation", id: $placed_id},
          {label: "a comment on a document of a project", id: $handbook_comment_id}
        ],
        asks: [
          {label: "a question with a link in an option", id: $question_id},
          {label: "an answered question", id: $asked_id},
          {label: "a question whose words changed", id: $reworded_id},
          {label: "a question in a document of a project", id: $handbook_ask_id}
        ],
        messages: [
          {label: "an edited message with a reply to its part", id: $message_id},
          {label: "a cited message", id: $cited_msg_id}
        ],
        pairs: [
          {label: "two documents", id: "from=dispatch%3A%2F%2FPUB-2%2Fartifact%2Fplan-md&to=dispatch%3A%2F%2FPUB-2%2Fspec"},
          {label: "a document and a deleted block", id: "from=dispatch%3A%2F%2FPUB-1%2Fartifact%2Fnotes-md&to=dispatch%3A%2F%2FPUB-2%2Fspec"}
        ],
        branches: [
          {label: "a spec", id: "PUB-2/spec"},
          {label: "a requirement with a check", id: "PUB-2/spec#r1"},
          {label: "a plan", id: "PUB-2/plan-md"},
          {label: "a comment with replies to its parts", id: $thread_id},
          {label: "a question with a link in an option", id: $question_id}
        ] | map(. + {issue: "PUB-2"}),
        projects: [{label: "PUB", id: "PUB"}],
        searches: [("requirement", "paragraph", "moved", "PUB-2") | {label: ., id: .}]
      },
      artifacts: (
        [
          {label: "PUB/handbook-md", id: $handbook_id},
          {label: "PUB-2/spec", id: $pub2_spec_id},
          {label: "PUB-2/plan-md", id: $plan_id},
          {label: "PUB-1/notes-md", id: $notes_id},
          {label: "PUB-1/aside-md", id: $aside_id},
          {label: "PUB-1/moved-md", id: $moved_id},
          {label: "PUB-1/footnoted-md", id: $footnoted_id},
          {label: "PUB-1/loose-md", id: $loose_id},
          {label: "PRIV-1/spec", id: $priv1_spec_id}
        ] + (if $held_id != "" then [{label: "PUB-1/held-md", id: $held_id}] else [] end)
      ),
      nodes: (
        [
          {kind: "issue", ref: "dispatch://PUB-1"},
          {kind: "issue", ref: "dispatch://PUB-2"},
          {kind: "issue", ref: "dispatch://PUB-3"},
          {kind: "issue", ref: "dispatch://PRIV-1"},
          {kind: "document", ref: "dispatch://PUB/artifact/handbook-md"},
          {kind: "document", ref: "dispatch://PUB-2/spec"},
          {kind: "document", ref: "dispatch://PUB-2/artifact/plan-md"},
          {kind: "document", ref: "dispatch://PUB-1/artifact/notes-md"},
          {kind: "document", ref: "dispatch://PUB-1/artifact/aside-md"},
          {kind: "document", ref: "dispatch://PUB-1/artifact/moved-md"},
          {kind: "document", ref: "dispatch://PUB-1/artifact/footnoted-md"},
          {kind: "document", ref: "dispatch://PUB-1/artifact/loose-md"},
          {kind: "document", ref: "dispatch://PRIV-1/spec"},
          {kind: "block", ref: "dispatch://PUB-2/spec#b-r1"},
          {kind: "block", ref: "dispatch://PUB-2/spec#b-r2"},
          {kind: "block", ref: "dispatch://PUB-2/spec#b-r3"},
          {kind: "block", ref: "dispatch://PUB-2/spec#b-r4"},
          {kind: "block", ref: "dispatch://PUB-2/artifact/plan-md#b-t1"},
          {kind: "block", ref: "dispatch://PUB-2/artifact/plan-md#b-t2"},
          {kind: "comment_block", ref: ("dispatch://PUB-2/comment/" + $thread_id + "#b-b1")},
          {kind: "comment_block", ref: ("dispatch://PUB-2/comment/" + $thread_id + "#b-b1@v1")},
          {kind: "comment_block", ref: ("dispatch://PUB-2/comment/" + $thread_id + "#b-b2")},
          {kind: "comment_block", ref: ("dispatch://PUB-2/comment/" + $thread_id + "#b-b2@v2")},
          {kind: "comment_block", ref: ("dispatch://PUB-2/comment/" + $deleted_id + "#b-b1")},
          {kind: "message_block", ref: ("dispatch://PUB-2/message/" + $message_id + "#b-b1")},
          {kind: "ask_block", ref: ("dispatch://PUB-2/ask/" + $question_id + "#b-b2")},
          {kind: "ask_block", ref: ("dispatch://PUB-2/ask/" + $reworded_id + "#b-b1")},
          {kind: "ask_block", ref: ("dispatch://PUB-2/ask/" + $reworded_id + "#b-b1@v1")},
          {kind: "ask_block", ref: ("dispatch://PUB-2/ask/" + $reworded_id + "#b-b3")},
          {kind: "ask_block", ref: ("dispatch://PUB-2/ask/" + $reworded_id + "#b-b3@v1")},
          {kind: "comment", ref: ("dispatch://PUB-2/comment/" + $thread_id)},
          {kind: "comment", ref: ("dispatch://PUB-2/comment/" + $block_reply_id)},
          {kind: "comment", ref: ("dispatch://PUB-1/comment/" + $citing_id)},
          {kind: "comment", ref: ("dispatch://PUB-1/comment/" + $public_holder_id)},
          {kind: "message", ref: ("dispatch://PUB-2/message/" + $message_id)},
          {kind: "message", ref: ("dispatch://PUB-1/message/" + $cited_msg_id)},
          {kind: "ask", ref: ("dispatch://PUB-2/ask/" + $question_id)},
          {kind: "ask", ref: ("dispatch://PUB-1/ask/" + $asked_id)},
          {kind: "ask", ref: ("dispatch://PUB-2/ask/" + $reworded_id)},
          {kind: "component", ref: "dispatch://PUB/component/web"}
        ]
        + (if $held_id != "" then [{kind: "document", ref: "dispatch://PUB-1/artifact/held-md"}] else [] end)
      )
    }' "${cuts[@]}"
}

sample_manifest() {
  local stage=$1 mode=$2
  jq -n \
    --arg stage "$stage" \
    --arg mode "$mode" \
    --arg base_url "$base_url" \
    --arg head_url "$head_url" \
    --arg timeout_ms "$((call_seconds * 1000))" \
    --arg work "$work" \
    --argjson readers "$(readers_json)" \
    --argjson items "$(sampled_items)" \
    --args \
    '{
      stage: $stage,
      mode: $mode,
      sample: true,
      items: ($items + {searches: [("dispatch", "comment", "check") | {label: ., id: .}]}),
      cuts: $items.cuts,
      baseUrl: $base_url,
      headUrl: $head_url,
      timeoutMs: ($timeout_ms | tonumber),
      pagesLogs: {base: ($work + "/logs/base_relay.log"), head: ($work + "/logs/head_relay.log")},
      readers: $readers,
      issues: $ARGS.positional,
      artifacts: $items.artifacts,
      nodes: (
        [$ARGS.positional[] | {kind: "issue", ref: ("dispatch://" + .)}]
        + [$items.artifacts[] | {kind: "document", ref, label}]
        + [$items.asks[] | {kind: "ask", ref, label}]
      )
    }' "${sample_keys[@]}"
}

seed_shapes() {
  local out
  target_url=$base_url
  sign_in_as alice alice@example.com
  out=$(SHAPES_URL="$target_url" SHAPES_COOKIES="$work/cookies-alice" SHAPES_SHARE="$shapes" \
    SHAPES_OUT="$work/shapes.txt" DATABASE_URL="$database_url" \
    bun "$root/scripts/e2e/dispatch-references-two-builds-shapes.ts" 2>&1) || fail "the busy issues could not be seeded: $out"
  note "$out"
  sample_file=$work/shapes.txt
  read_sample
}

sampled_items() {
  sql_value "
  with sampled as (select key, created_at from issues where key = any('$sample_array'::text[])),
  comment_picks as (
    (select distinct on (c.issue_key) c.issue_key || ' edited' as label, c.id from comments c join sampled s on s.key = c.issue_key
      where c.edited_at is not null and c.deleted_at is null order by c.issue_key, c.edited_at desc)
    union all
    (select distinct on (c.issue_key) c.issue_key || ' deleted', c.id from comments c join sampled s on s.key = c.issue_key
      where c.deleted_at is not null order by c.issue_key, c.deleted_at desc)
    union all
    (select distinct on (c.issue_key) c.issue_key || ' answered in a part', c.reply_to from comments c join sampled s on s.key = c.issue_key
      where c.replies_to_block is not null and c.reply_to is not null order by c.issue_key, c.created_at desc)
    union all
    (select distinct on (c.issue_key) c.issue_key || ' newest', c.id from comments c join sampled s on s.key = c.issue_key
      order by c.issue_key, c.created_at desc)
  ),
  ask_picks as (
    select distinct on (a.issue_key, a.answer is null) a.issue_key || case when a.answer is null then ' open question' else ' answered question' end as label, a.id,
      'dispatch://' || a.issue_key || '/ask/' || a.id as ref
    from asks a join sampled s on s.key = a.issue_key
    order by a.issue_key, a.answer is null,
      (select count(*) from graph_edges e where e.to_kind = 'ask' and e.to_id = a.id::text) desc, a.created_at desc
  ),
  message_picks as (
    select distinct on (m.issue_key) m.issue_key || ' newest' as label, m.id from comments m join sampled s on s.key = m.issue_key
    where m.moved
    order by m.issue_key, m.created_at desc
  ),
  artifact_picks as (
    select distinct on (d.issue_key, d.is_primary) d.issue_key || case when d.is_primary then ' spec' else ' most cited document' end as label, d.id, d.issue_key, d.ref_key,
      'dispatch://' || d.issue_key || case when d.is_primary then '/spec' else '/artifact/' || d.slug end as ref
    from artifacts d join sampled s on s.key = d.issue_key
    order by d.issue_key, d.is_primary,
      (select count(*) from graph_edges e where e.to_kind = 'artifact' and e.to_id = d.ref_key) desc, d.created_at desc
  )
  select json_build_object(
    'comments', (select coalesce(json_agg(json_build_object('label', label, 'id', id)), '[]') from comment_picks),
    'asks', (select coalesce(json_agg(json_build_object('label', label, 'id', id, 'ref', ref)), '[]') from ask_picks),
    'messages', (select coalesce(json_agg(json_build_object('label', label, 'id', id)), '[]') from message_picks),
    'artifacts', (select coalesce(json_agg(json_build_object('label', label, 'id', id, 'ref', ref)), '[]') from artifact_picks),
    'branches', (select coalesce(json_agg(json_build_object('label', label, 'id', ref_key, 'issue', issue_key)), '[]') from artifact_picks),
    'cuts', (select json_build_array(to_char((max(s.created_at) + ((select created_at from events order by id desc limit 1) - max(s.created_at)) / 2) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')) from sampled s))"
}

documents_settled() {
  [ "$(sql_value "select count(*) from doc_settlements_pending")" = 0 ]
}

settle_documents() {
  until_true 90 "every document to settle" documents_settled
}

take_cut() {
  settle_documents
  cuts+=("$(sql_value "select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")")
}

search_settled() {
  local owed
  owed=$(sql_value "select string_agg(format('(select count(*) from %I where windows_owed_at is not null)', table_name), ' + ') from information_schema.columns where table_schema = 'public' and column_name = 'windows_owed_at'")
  [ "$(sql_value "select ${owed:-0} + (select count(*) from search_items_queue)")" = 0 ] || return 1
  [ ${#embedder[@]} -eq 0 ] ||
    [ "$(sql_value "select (select count(*) from search_upkeep_marks where source = 'issue_text') + (select count(*) from embedding_queue where not dead) + (select count(*) from meaning_vectors_fill where not done)")" = 0 ]
}

search_answers_at() {
  call_alice GET "/api/v1/search?q=requirement&as_of=$1" >/dev/null 2>&1
}

search_finds_second_parts() {
  call_alice GET "/api/v1/search/results?q=requirement" |
    jq -e --arg comment "$second_part_comment_id" --arg ask "$second_part_ask_id" \
      '[.results[] | select(.id == $comment or .id == $ask) | .block_id] == ["b2", "b2"]' >/dev/null
}

relayed_url() {
  # shellcheck disable=SC2016 # JavaScript for bun, not shell expansion
  RELAY_PORT=$1 DATABASE_URL="$database_url" bun -e '
    const url = new URL(process.env.DATABASE_URL);
    url.host = `127.0.0.1:${process.env.RELAY_PORT}`;
    for (const name of ["host", "port"]) url.searchParams.delete(name);
    url.searchParams.set("options", [
      "session_preload_libraries=auto_explain", "auto_explain.log_min_duration=0", "auto_explain.log_analyze=on",
      "auto_explain.log_buffers=on", "auto_explain.log_timing=off", "auto_explain.log_format=json",
      "auto_explain.log_level=notice", "auto_explain.log_parameter_max_length=0", "plan_cache_mode=force_custom_plan",
      "max_parallel_workers_per_gather=0", "synchronize_seqscans=off",
    ].map((setting) => `-c ${setting}`).join(" "));
    url.search = url.search.replaceAll("+", "%20");
    console.log(url.href);'
}

serve_counted() {
  local build=$1 port=$2 limit=$3 pid=$4 address
  stop_pid "$pid"
  DATABASE_HOST="$database_host" DATABASE_URL="$database_url" start_process "${build}_relay" bun "$root/scripts/e2e/lib/statement-pages.ts"
  await_start "${build}_relay" "$!" 30 "the relay that counts the $build build's pages" \
    reported_port "$work/logs/${build}_relay.log" 'statement pages relay on 127\.0\.0\.1:' address
  database_url=$(relayed_url "$address") start_server "$build" "$work/bin/dispatch-$build" "$port" \
    DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_SETTLE_DELAY=1h DISPATCH_ROLES=api "${embedder[@]}"
  await_start "$build" "$!" "$limit" "the $build build to answer /healthz through the relay" \
    curl -fsS --max-time 2 "http://127.0.0.1:$port/healthz"
}

pages_stage() {
  begin pages
  sql_exec "vacuum (analyze)"
  serve_counted base "$base_port" "$base_start_seconds" "$base_pid"
  serve_counted head "$head_port" "$head_start_seconds" "$head_pid"
  compare_all "$1" pages
  pass
}

compare_all() {
  local stage=$1 mode=${2:-compare} manifest
  case "$mode" in
    initial | every-read) until_true "$head_start_seconds" "the search to take in every text" search_settled ;;
  esac
  manifest=$(mktemp "$work/manifest.XXXXXX.json")
  if [ -n "$sample_file" ]; then
    sample_manifest "$stage" "$mode" >"$manifest"
  else
    fixture_manifest "$stage" "$mode" >"$manifest"
  fi

  local out rc=0
  out=$(COMPARE_MANIFEST="$manifest" COMPARE_AGENT_TOKEN="$agent_token" \
    bun "$root/scripts/e2e/dispatch-references-two-builds.ts" 2>&1) || rc=$?
  rm -f "$manifest"
  if [ "$rc" -ne 0 ]; then
    fail "$out"
  fi
  note "$out"
}

short_lived_url() {
  local separator='?'
  [[ $database_url != *\?* ]] || separator='&'
  printf '%s%spool_max_conn_lifetime=1m' "$database_url" "$separator"
}

serve_base() {
  database_url=$(short_lived_url) start_server base "$work/bin/dispatch-base" "$base_port" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_SETTLE_DELAY="$1" \
    DISPATCH_TEST_EDIT_NOTICE_QUIET=1h "${embedder[@]}"
  await_start base "$base_pid" "$base_start_seconds" "the base build to answer /healthz" \
    curl -fsS --max-time 2 "$base_url/healthz"
}

head_build_stage() {
  begin head-build
  database_url=$(short_lived_url) start_server head "$work/bin/dispatch-head" "$head_port" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_SETTLE_DELAY=1h \
    DISPATCH_TEST_EDIT_NOTICE_QUIET=1h "${embedder[@]}"
  await_start head "$head_pid" "$head_start_seconds" "this build to answer /healthz" \
    curl -fsS --max-time 2 "$head_url/healthz"
  kill -0 "$base_pid" 2>/dev/null || fail "the base build exited when this build migrated the schema"
  note "this build serves $head_url on the schema it migrated forward, beside the base build"
  pass
}

sample_readers() {
  local chosen held
  target_url=$base_url
  chosen=$(sql_value "select i.project_key, count(*) from issues i where i.key = any('$sample_array'::text[]) group by i.project_key order by count(*) desc, i.project_key limit 1")
  IFS='|' read -r private_project held <<<"$chosen"
  sign_in_readers
  grant_private_access "$private_project"
  note "private project: $private_project, which holds $held of the ${#sample_keys[@]} sampled issues, made private and owned by alice@example.com, with carol@example.com and erin@example.com on its access list"
}

begin prerequisites
[ -z "$sample_file" ] || read_sample
two_builds_prerequisites \
  "--base-commit is required: it names the commit the base build is built from (a pull request's merge base with main)" \
  references_prerequisites
pages_prerequisites
pass

begin build
two_builds_build dispatch-references-two-builds "$head_sha"
pass

if [ -z "$sample_file" ]; then
  begin reset-database
  two_builds_reset_database
  pass
fi

if [ -n "$shapes" ]; then
  begin seed-corpus
  printf '%s' "$database_url" >"$work/database-url"
  seeded=0
  go -C "$work/base/packages/envoy" run ./cmd/dispatch-seed --database-url-file "$work/database-url" --scale "$shapes" \
    >"$work/logs/seed.log" 2>&1 || seeded=$?
  rm -f "$work/database-url"
  [ "$seeded" -eq 0 ] || fail "cmd/dispatch-seed failed: $(tail -n 5 "$work/logs/seed.log")"
  pass
fi

begin nats
two_builds_nats
pass

begin fake-envoy
two_builds_fake_envoy
pass

two_builds_identity

begin base-build
if [ -n "$sample_file$shapes" ]; then
  serve_base 1h
else
  serve_base 200ms
fi
note "the base build serves $base_url on the schema it migrated"
pass

if [ -n "$shapes" ]; then
  begin seed-shapes
  seed_shapes
  pass
fi

if [ -n "$sample_file" ]; then
  begin sample-readers
  sample_readers
  pass

  head_build_stage

  begin initial-comparison
  compare_all "initial sample" initial
  pass

  pages_stage "the sample"

  kill -0 "$base_pid" 2>/dev/null || fail "the base build exited during the run"
  kill -0 "$head_pid" 2>/dev/null || fail "this build exited during the run"
  run_end
  exit 0
fi

begin seed
target_url=$base_url

sign_in_readers

call_alice POST /api/v2/projects '{"key":"PUB","name":"Public","default_assignee":"alice@example.com"}' >/dev/null ||
  fail "the base build refused project PUB"
call_alice POST /api/v2/projects '{"key":"PRIV","name":"Private","default_assignee":"alice@example.com"}' >/dev/null ||
  fail "the base build refused project PRIV"

pub1_key=$(call_alice POST /api/v2/issues '{"project":"PUB","title":"The cited issue","force":true}' | json_field key) ||
  fail "the base build refused PUB-1"
handbook_json=$(call_alice POST /api/v1/projects/PUB/artifacts \
  "$(jq -n --arg c "# Handbook"$'\n\n'"The handbook cites dispatch://$pub1_key."$'\n\n'":::ask{#q1}"$'\n'"Does the handbook hold for dispatch://$pub1_key?"$'\n\n'"- Yes: It holds."$'\n'"- No: It does not."$'\n'":::"$'\n' '{name:"handbook.md",content:$c}')") ||
  fail "the base build refused handbook.md"
handbook_id=$(printf '%s' "$handbook_json" | jq -r '.artifact.id // .id')
handbook_slug=$(printf '%s' "$handbook_json" | jq -r '.artifact.slug // .slug')
handbook_ref="dispatch://PUB/artifact/$handbook_slug"
settle_documents
handbook_ask_id=$(call_alice GET "/api/v1/artifacts/$handbook_id/asks" | jq -er '.[0].id') ||
  fail "the base build lists no question of handbook.md"

r3_block=":::requirement{#r3}"$'\n'"A requirement that cites dispatch://$pub1_key."$'\n'":::"$'\n'
pub2_spec=":::requirement{#r1}"$'\n'"The first requirement."$'\n'":::"$'\n\n'":::requirement{#r2}"$'\n'"The second requirement."$'\n'":::"$'\n\n'"$r3_block"$'\n'":::requirement{#r4}"$'\n'"A requirement a later version removes, citing dispatch://$pub1_key."$'\n'":::"$'\n\n'"The spec cites $handbook_ref."$'\n'
pub2_key=$(call_alice POST /api/v2/issues \
  "$(jq -n --arg s "$pub2_spec" '{project:"PUB",title:"The issue whose references are read",spec:$s,force:true}')" | json_field key) ||
  fail "the base build refused PUB-2"
[ "$pub1_key" = PUB-1 ] && [ "$pub2_key" = PUB-2 ] ||
  fail "expected PUB-1 and PUB-2, got $pub1_key and $pub2_key"

pub3_key=$(call_alice POST /api/v2/issues \
  "$(jq -n --arg s "The child cites dispatch://$pub2_key/spec#b-r2."$'\n' --arg p "$pub2_key" \
    '{project:"PUB",title:"A child of the issue",spec:$s,parent:$p,force:true}')" | json_field key) ||
  fail "the base build refused PUB-3"
[ "$pub3_key" = PUB-3 ] || fail "expected PUB-3, got $pub3_key"

call_alice POST "/api/v1/artifacts/$handbook_id/edits" \
  "$(jq -n --arg m "It cites dispatch://$pub2_key too."$'\n' '{ops:[{op:"insert",after:"end",markdown:$m}]}')" >/dev/null ||
  fail "the base build refused handbook edit"

plan_content=":::plan_task{#t1 serves=\"dispatch://$pub2_key/spec#b-r1\"}"$'\n'"Serves the first requirement."$'\n'":::"$'\n\n'":::plan_task{#t2 serves=\"dispatch://$pub2_key/spec#b-r2\" needs=\"dispatch://$pub2_key/artifact/plan-md#b-t1\"}"$'\n'"Serves the second requirement."$'\n'":::"$'\n\n'"The plan cites dispatch://$pub1_key."$'\n'
plan_id=$(call_alice POST "/api/v1/issues/$pub2_key/artifacts" \
  "$(jq -n --arg c "$plan_content" '{name:"plan.md",content:$c}')" | jq -r '.artifact.id') ||
  fail "the base build refused plan.md"
call_alice POST "/api/v1/issues/$pub2_key/artifacts" \
  "$(jq -n --arg c ":::check{#k1 serves=\"dispatch://$pub2_key/spec#b-r1\" surface=\"cli\" run=\"go test ./...\"}"$'\n'"The check of the first requirement, as dispatch://$pub1_key says."$'\n'":::"$'\n' \
    '{name:"verification.md",content:$c}')" >/dev/null ||
  fail "the base build refused verification.md"

call_alice POST "/api/v1/issues/$pub2_key/artifacts/spec/edits" \
  '{"ops":[{"op":"retype","block":"r2","type":"callout"}],"summary":"retype r2"}' >/dev/null ||
  fail "the base build refused retyping r2"

notes_content="Notes on dispatch://$pub2_key/spec#b-r1 and dispatch://$pub2_key/spec#b-r4."$'\n\n'"The notes cite dispatch://$pub2_key and dispatch://$pub2_key/artifact/plan-md."$'\n'
notes_id=$(call_alice POST "/api/v1/issues/$pub1_key/artifacts" \
  "$(jq -n --arg c "$notes_content" '{name:"notes.md",content:$c}')" | jq -r '.artifact.id') ||
  fail "the base build refused notes.md"

aside_id=$(call_alice POST "/api/v1/issues/$pub1_key/artifacts" \
  "$(jq -n --arg c "An aside citing dispatch://$pub2_key."$'\n' '{name:"aside.md",content:$c}')" | jq -r '.artifact.id') ||
  fail "the base build refused aside.md"

thread_id=$(call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg b "The first paragraph cites dispatch://$pub1_key."$'\n\n'"The second paragraph cites $handbook_ref." '{body:$b}')" | json_field id) ||
  fail "the base build refused thread comment"
reply_id=$(call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg b "A reply citing dispatch://$pub2_key/spec#b-r1." --arg r "$thread_id" '{body:$b,reply_to:$r}')" | json_field id) ||
  fail "the base build refused thread reply"
call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg r "$reply_id" '{body:"A reply to the reply.",reply_to:$r}')" >/dev/null ||
  fail "the base build refused reply to reply"
block_reply_id=$(call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg r "$thread_id" '{body:"A reply to the first paragraph.",reply_to:$r,reply_to_block:"b1"}')" | json_field id) ||
  fail "the base build refused block reply"

second_part_comment_id=$(call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg b "Nothing here."$'\n\n'"The requirement." '{body:$b}')" | json_field id) ||
  fail "the base build refused a comment whose second part a search finds"

handbook_comment_id=$(call_alice POST "/api/v1/artifacts/$handbook_id/comments" \
  "$(jq -n --arg b "A comment on the handbook cites dispatch://$pub2_key." '{body:$b}')" | json_field id) ||
  fail "the base build refused a comment on handbook.md"

message_id=$(call_alice POST "/api/v1/issues/$pub2_key/messages" \
  "$(jq -n --arg b "A message citing dispatch://$pub1_key and dispatch://$pub2_key/spec#b-r3." '{body:$b,target:"session:00000000-0000-4000-8000-000000000e2e",delivery:"steer"}')" | json_field id) ||
  fail "the base build refused message"
call_alice POST "/api/v1/issues/$pub2_key/messages" \
  "$(jq -n --arg r "$message_id" '{body:"A reply to the message.",in_reply_to:$r}')" >/dev/null ||
  fail "the base build refused message reply"
call_alice POST "/api/v1/issues/$pub2_key/messages" \
  "$(jq -n --arg r "$message_id" '{body:"A reply to its block.",in_reply_to:$r,in_reply_to_block:"b1"}')" >/dev/null ||
  fail "the base build refused message block reply"

question_id=$(call_alice POST "/api/v1/issues/$pub2_key/asks" \
  "$(jq -n --arg q "Should the plan cite dispatch://$pub1_key?" --arg o "Yes, per $handbook_ref" \
    '{question:$q,options:[{label:$o},{label:"No"}]}')" | json_field id) ||
  fail "the base build refused ask on PUB-2"
call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg a "$question_id" '{body:"An answer in the ask'\''s thread.",ask_id:$a}')" >/dev/null ||
  fail "the base build refused ask reply"
call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg a "$question_id" '{body:"On the first option.",ask_id:$a,reply_to_block:"b2"}')" >/dev/null ||
  fail "the base build refused ask block reply"

second_part_ask_id=$(call_alice POST "/api/v1/issues/$pub2_key/asks" \
  '{"question":"Which one?","options":[{"label":"The requirement"},{"label":"Neither"}]}' | json_field id) ||
  fail "the base build refused a question whose first option a search finds"

citing_id=$(call_alice POST "/api/v1/issues/$pub1_key/comments" \
  "$(jq -n --arg b "It cites dispatch://$pub2_key/comment/$thread_id#b-b1, dispatch://$pub2_key/comment/$thread_id#b-b2, dispatch://$pub2_key/spec and dispatch://$pub2_key/spec#b-r4." '{body:$b}')" | json_field id) ||
  fail "the base build refused citing comment"
call_alice POST "/api/v1/issues/$pub1_key/comments" \
  "$(jq -n --arg b "On dispatch://$pub2_key/ask/$question_id#b-b2, dispatch://$pub2_key/ask/$question_id, dispatch://$pub2_key/message/$message_id and dispatch://$pub2_key/message/$message_id#b-b1." '{body:$b}')" >/dev/null ||
  fail "the base build refused item-citing comment"
public_holder_id=$(call_alice POST "/api/v1/issues/$pub1_key/comments" \
  '{"body":"A public comment that cites nothing."}' | json_field id) ||
  fail "the base build refused public_holder comment"
cited_msg_id=$(call_alice POST "/api/v1/issues/$pub1_key/messages" \
  "$(jq -n --arg b "A message on the cited issue, citing dispatch://$pub2_key and dispatch://$pub2_key/spec." '{body:$b,target:"session:00000000-0000-4000-8000-000000000e2e",delivery:"steer"}')" | json_field id) ||
  fail "the base build refused cited message"
asked_id=$(call_alice POST "/api/v1/issues/$pub1_key/asks" \
  "$(jq -n --arg q "Does dispatch://$pub2_key hold?" \
    '{question:$q,options:[{label:"Yes"},{label:"No"}],anchor:{artifact:"notes-md",quote:"The notes cite"}}')" | json_field id) ||
  fail "the base build refused anchored ask on PUB-1"
call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg b "Back to dispatch://$pub1_key/comment/$citing_id, dispatch://$pub1_key/message/$cited_msg_id, dispatch://$pub1_key/ask/$asked_id and dispatch://PUB/component/web." '{body:$b}')" >/dev/null ||
  fail "the base build refused back-citing comment"

placed_id=$(call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg u "dispatch://$pub2_key" --arg b "The conversation starts with dispatch://$pub1_key." '{body:$b,under:$u}')" | json_field id) ||
  fail "the base build refused the comment of the conversation"
reworded_id=$(call_alice POST "/api/v1/issues/$pub2_key/asks" \
  "$(jq -n --arg u "dispatch://$pub2_key" --arg q "Do the first words cite dispatch://$pub1_key?" \
    '{question:$q,options:[{label:"Yes"},{label:"No"}],under:$u}')" | json_field id) ||
  fail "the base build refused the question of the conversation"
call_alice POST "/api/v1/issues/$pub1_key/comments" \
  "$(jq -n --arg b "On dispatch://$pub2_key/ask/$reworded_id and dispatch://$pub2_key/comment/$placed_id." '{body:$b}')" >/dev/null ||
  fail "the base build refused the comment that cites the conversation"

call_alice POST "/api/v2/issues/$pub2_key/lenses" \
  "$(jq -n --arg on "dispatch://$pub2_key" '{kind:"pre-mortem",on:$on,visibility:"author"}')" >/dev/null ||
  fail "the base build refused the lens alice reserves on $pub2_key"

priv1_key=$(call_alice POST /api/v2/issues \
  "$(jq -n --arg s "The private spec cites dispatch://$pub2_key."$'\n' '{project:"PRIV",title:"A private issue",spec:$s,force:true}')" | json_field key) ||
  fail "the base build refused PRIV-1"
[ "$priv1_key" = PRIV-1 ] || fail "expected PRIV-1, got $priv1_key"
call_alice POST "/api/v1/issues/$priv1_key/comments" \
  "$(jq -n --arg b "A private comment citing dispatch://$pub2_key and dispatch://$pub1_key/artifact/notes-md." '{body:$b}')" >/dev/null ||
  fail "the base build refused private comment"

call_alice POST "/api/v2/issues/$pub2_key/lenses" \
  "$(jq -n --arg on "dispatch://$pub2_key/spec#b-r1" --arg f "A finding that cites dispatch://$pub1_key." \
    '{kind:"trade-off",on:$on,findings:[$f]}')" >/dev/null ||
  fail "the base build refused the lens with a finding"

proposed_node=$(call_alice POST "/api/v2/issues/$pub2_key/lenses" \
  "$(jq -n --arg on "dispatch://$pub2_key/spec" '{kind:"pre-mortem",on:$on}')" | jq -er '.address | @uri') ||
  fail "the base build refused the lens to propose"
call_alice PUT "/api/v2/issues/$pub2_key/nodes/$proposed_node/state" '{"state":"proposed"}' >/dev/null ||
  fail "the base build refused proposing a lens"

call_alice POST "/api/v1/issues/$pub2_key/artifacts" \
  "$(jq -n --arg c ":::decision{#d1 shaped=\"dispatch://$pub2_key/spec#b-r1\"}"$'\n'"The first requirement stands, as dispatch://$pub1_key says."$'\n'":::"$'\n' '{name:"choices.md",content:$c}')" >/dev/null ||
  fail "the base build refused choices.md"

footnoted_id=$(call_alice POST "/api/v1/issues/$pub1_key/artifacts" \
  "$(jq -n --arg c "A passage with a footnote cites dispatch://$pub2_key.[^1]"$'\n\n'"[^1]: The words of the footnote."$'\n' '{name:"footnoted.md",content:$c}')" | jq -r '.artifact.id') ||
  fail "the base build refused footnoted.md"
unindexable_block=$(printf 'x%.0s' {1..257})
loose_id=$(call_alice POST "/api/v1/issues/$pub1_key/artifacts" \
  "$(jq -n --arg b "$unindexable_block" --arg t "dispatch://$pub2_key, dispatch://$pub2_key/spec#b-r1 and dispatch://$pub2_key/ask/$question_id" \
    '{name:"loose.md",content:(":::callout{#" + $b + " kind=\"note\" title=\"" + $t + "\"}\nNo block holds the links of its title.[^1]\n:::\n\n[^1]: The words of the footnote.\n")}')" | jq -r '.artifact.id') ||
  fail "the base build refused loose.md"

moved_id=$(call_alice POST "/api/v1/issues/$pub1_key/artifacts" \
  "$(jq -n --arg c "The first block cites dispatch://$pub2_key."$'\n\n'"The second block cites nothing."$'\n' '{name:"moved.md",content:$c}')" | jq -r '.artifact.id') ||
  fail "the base build refused moved.md"
deleted_id=$(call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg b "A comment that goes later cites dispatch://$pub1_key." '{body:$b}')" | json_field id) ||
  fail "the base build refused the comment that goes later"
status_id=$(call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg b "- $priv1_key moved from \`triage\` to \`done\`"$'\n'"- $pub3_key moved from \`triage\` to \`done\`" '{body:$b}')" | json_field id) ||
  fail "the base build refused the status comment"
sql_exec "update comments set author = '{\"kind\":\"system\",\"id\":\"parent-status-rule\"}'::jsonb where id = '$status_id'"
take_cut

call_alice POST "/api/v1/artifacts/$moved_id/edits" \
  "$(jq -n --arg l "cites dispatch://$pub2_key." \
    '{ops:[{op:"replace",find:("The first block " + $l),with:"The first block cites nothing."},
           {op:"replace",find:"The second block cites nothing.",with:("The second block " + $l)}],summary:"move the link"}')" >/dev/null ||
  fail "the base build refused moving the link of moved.md to another block"
call_alice POST "/api/v1/asks/$asked_id/answer" \
  "$(jq -n --arg t "It holds, as dispatch://$pub1_key says." '{selected:["Yes"],text:$t,expected_edited_at:null}')" >/dev/null ||
  fail "the base build refused the answer to the question on PUB-1"
call_alice PATCH "/api/v1/comments/$placed_id" \
  "$(jq -n --arg b "The conversation starts with $handbook_ref." '{body:$b}')" >/dev/null ||
  fail "the base build refused editing the comment of the conversation"
call_alice PATCH "/api/v1/asks/$reworded_id" \
  "$(jq -n --arg q "Do the second words cite $handbook_ref?" '{question:$q,options:[{label:"Yes"}]}')" >/dev/null ||
  fail "the base build refused changing the words of a question"
call_alice PATCH "/api/v1/comments/$deleted_id" '{"body":"A comment that goes later cites nothing."}' >/dev/null ||
  fail "the base build refused editing the comment that goes later"
call_alice DELETE "/api/v1/comments/$deleted_id" >/dev/null ||
  fail "the base build refused deleting a comment"
call_alice PATCH "/api/v1/comments/$thread_id" \
  "$(jq -n --arg b "The first paragraph cites nothing."$'\n\n'"The second paragraph cites dispatch://$pub1_key." '{body:$b}')" >/dev/null ||
  fail "the base build refused moving the link of a comment to another paragraph"
call_alice PATCH "/api/v1/messages/$message_id" \
  "$(jq -n --arg b "A message citing dispatch://$pub2_key/spec#b-r3."$'\n\n'"Its second paragraph cites dispatch://$pub1_key." '{body:$b}')" >/dev/null ||
  fail "the base build refused moving the link of a message to another paragraph"

call_alice POST "/api/v1/issues/$pub2_key/artifacts/spec/edits" \
  '{"ops":[{"op":"delete","block":"r4"}],"summary":"remove r4"}' >/dev/null ||
  fail "the base build refused deleting r4"
call_alice PATCH "/api/v1/comments/$thread_id" \
  "$(jq -n --arg b "The first paragraph cites dispatch://$pub1_key." '{body:$b}')" >/dev/null ||
  fail "the base build refused editing thread comment"
take_cut
stop_pid "$base_pid"
serve_base 1h

grant_private_access PRIV

call_alice GET "/api/v1/references?to=dispatch://$pub2_key" |
  jq -e --arg id "$loose_id" 'any(.edges[]; .node.id == $id and (.excerpt.text | contains("[^1]")))' >/dev/null ||
  fail "a block holds the link of loose.md, or its passage has no footnote"

pub2_spec_id=$(sql_value "select id::text from artifacts where ref_key = 'PUB-2/spec'")
priv1_spec_id=$(sql_value "select id::text from artifacts where ref_key = 'PRIV-1/spec'")
note "seeded PUB-1, PUB-2, PUB-3, PRIV-1, 11 documents, comments, messages, asks, typed pointers and a lens on PUB-2 alice reserves"
note "each read at a past time asks at two: before the links moved, and after"
pass

head_build_stage

begin initial-comparison
until_true 60 "a search at the last past time" search_answers_at "${cuts[-1]}"
until_true "$head_start_seconds" "the search to find the second part of a comment and of a question" search_finds_second_parts
compare_all "initial fixture" initial
pass

target_url=$base_url

begin t2-link-added
call_alice POST /api/v1/issues/PUB-2/artifacts/plan-md/edits \
  "$(jq -n --arg m "An added paragraph cites $handbook_ref."$'\n' '{ops:[{op:"insert",after:"end",markdown:$m}],summary:"link-added plan"}')" >/dev/null ||
  fail "link-added: plan edit failed"
call_alice POST /api/v1/issues/PUB-1/artifacts/notes-md/edits \
  '{"ops":[{"op":"insert","after":"end","markdown":"An added paragraph cites dispatch://PUB-2/artifact/plan-md.\n"}],"summary":"link-added notes"}' >/dev/null ||
  fail "link-added: notes edit failed"
compare_all "t2/link-added"
pass

begin t2-link-removed
plan_added_block=$(find_block_id "$plan_id" "An added paragraph cites")
notes_added_block=$(find_block_id "$notes_id" "An added paragraph cites")
call_alice POST /api/v1/issues/PUB-2/artifacts/plan-md/edits \
  "$(jq -n --arg b "$plan_added_block" '{ops:[{op:"delete",block:$b}],summary:"link-removed plan"}')" >/dev/null ||
  fail "link-removed: plan edit failed"
call_alice POST /api/v1/issues/PUB-1/artifacts/notes-md/edits \
  "$(jq -n --arg b "$notes_added_block" '{ops:[{op:"delete",block:$b}],summary:"link-removed notes"}')" >/dev/null ||
  fail "link-removed: notes edit failed"
compare_all "t2/link-removed"
pass

begin t2-block-removed
call_alice POST /api/v1/issues/PUB-2/artifacts/spec/edits \
  '{"ops":[{"op":"delete","block":"r3"}],"summary":"block-removed"}' >/dev/null ||
  fail "block-removed: spec edit failed"
compare_all "t2/block-removed"
pass

begin t2-block-restored
call_alice POST /api/v1/issues/PUB-2/artifacts/spec/edits \
  "$(jq -n --arg m "$r3_block" '{ops:[{op:"insert",after:"end",markdown:$m}],summary:"block-restored"}')" >/dev/null ||
  fail "block-restored: spec edit failed"
compare_all "t2/block-restored"
pass

begin t2-item-block
call_alice PATCH "/api/v1/comments/$block_reply_id" \
  '{"body":"A reply to the first paragraph, citing dispatch://PUB-1."}' >/dev/null ||
  fail "item-block: add link failed"
compare_all "t2/item-block (link added)"
call_alice PATCH "/api/v1/comments/$block_reply_id" \
  '{"body":"A reply to the first paragraph."}' >/dev/null ||
  fail "item-block: remove link failed"
compare_all "t2/item-block (link removed)"
pass

begin t2-held
held_id=$(call_alice POST /api/v1/issues/PUB-1/artifacts \
  '{"name":"held.md","content":"The held document cites dispatch://PUB-2.\n"}' | jq -r '.artifact.id') ||
  fail "held: upload held.md failed"
compare_all "t2/held"
pass

begin t2-listed
call_alice POST /api/v1/issues/PUB-2/artifacts/spec/edits \
  '{"ops":[{"op":"retype","block":"r1","type":"callout"}],"summary":"listed"}' >/dev/null ||
  fail "listed: retype r1 failed"
compare_all "t2/listed"
pass

begin t2-deleted
call_alice DELETE "/api/v1/comments/$citing_id" >/dev/null ||
  fail "deleted: delete citing comment failed"
compare_all "t2/deleted" every-read
pass

pages_stage "after every write"

kill -0 "$base_pid" 2>/dev/null || fail "the base build exited during the run"
kill -0 "$head_pid" 2>/dev/null || fail "this build exited during the run"
run_end
