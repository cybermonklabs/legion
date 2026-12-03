#!/usr/bin/env bash
# The live proof that Dispatch's references reads answer, byte for byte, what the merge base's
# build answers, for every reader and every route form, while both builds serve one PostgreSQL.
# Two real `envoy-dispatch` binaries run against one PostgreSQL — the one built from the commit
# `--base-commit` names (for this issue, the branch's merge base with `main`), and the one built
# from this checkout — the way a rolling release serves both at once. It runs in one of two
# modes: the fixture mode, on a database it empties and seeds, and the sample mode, on a copy of a
# deployment's database and the issues a file names.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/dispatch-references-two-builds.sh --base-commit <rev> [--sample FILE]
#
# DATABASE_URL is required and must name a loopback host, and the database must already hold the
# `vector` extension, which Dispatch's migrations require. --base-commit is required and names the
# commit the base build is built from; its tree is taken with `git archive` into the run's own work
# directory, so the checkout is never touched. --sample FILE (or --sample=FILE) switches to the
# sample mode. The ports are REFERENCES_TWO_BUILDS_BASE_PORT (19091),
# REFERENCES_TWO_BUILDS_HEAD_PORT (19092) and REFERENCES_TWO_BUILDS_ENVOY_PORT (19093), each
# refused when something already answers on it, so this proof holds no port in common with
# dispatch-two-builds.sh (19071-19073) or dispatch-search-two-builds.sh (19081-19083). Running
# them at once still takes a database each: each writes its own DATABASE_URL.
# The work directory, under TMPDIR, holds the base tree, both binaries and every process's log:
# removed when the run passes, kept and printed when it fails.
#
# This script shares scripts/e2e/lib/two-builds.sh with dispatch-two-builds.sh and
# dispatch-search-two-builds.sh. It reads --sample itself and hands every other argument to
# lib/two-builds.sh's argument parser, which takes --base-commit alone.
#
# Readers authenticated through the shared harness identity (`two_builds_identity`), in both modes,
# where PRIV is the private project (in the sample mode, the one the run makes private):
#   - alice@example.com       signed-in person; author of the writes and reserved nodes, PRIV owner
#   - bob@example.com         signed-in full member, not on PRIV's access list
#   - carol@example.com       signed-in full member, listed on PRIV's access list
#   - erin@example.com        signed-in limited member, listed on PRIV's access list
#   - frank@example.com       signed-in limited member, listed on no project
#   - shared-bearer           agent bearer token (`DISPATCH_AGENT_TOKEN`), proves no reader/author
# For every reader and every form read, both builds' HTTP status and raw response bytes are
# compared byte for byte (no field is dropped and no JSON key-order normalisation is needed unless
# noted), and a failure names the stage, the reader, the route and the form (which names the issue
# or node read) and prints the first differing lines. An issue's references read that reaches its
# 2s bound answers 503 REFERENCES_TIMEOUT, which asks the caller to come back later and is no
# answer: in the concurrent pass, a read that answers it is not asked again under the same load;
# each item where either build answered REFERENCES_TIMEOUT is kept aside and asked again after the
# concurrent pass, one item at a time and one build at a time, up to four more times a second
# longer apart each time, before the answers are compared. A build that still answers
# REFERENCES_TIMEOUT at idle fails the comparison naming that it timed out at idle, and the stage's
# note counts both the concurrent pass's asks and the items asked again at idle with how many
# answered.
# Each item is compared as soon as both builds have answered it, and its answers are then let go:
# a run holds the answers of the items in flight and of those kept aside for the idle asks, and the
# failure of the first item in work order that failed, which is the one reported whatever order
# the answers came in. The initial stage saves, for each item, the status, the length and the sha256
# of its answer, one JSON line an item; the planted-reserved stage holds each answer to them, so
# an answer that changed fails naming both statuses and digests and printing the first lines of
# the answer after, since no earlier body is kept.
#
# The fixture mode (no --sample). The run empties the database's `public` schema and keeps the
# extensions it holds, so the base build migrates it from empty and this build migrates it forward,
# as a deployment's upgrade does. The fixture is written through the base build's API before this
# build starts: two projects, PUB (public) and PRIV (private, with its owner, access list and
# limited members written by SQL where no route writes them, matching
# api/references_base_answers_test.go), issues with documents (multiple blocks, mentions of other
# issues' documents and blocks, a typed pointer whose target is listed and one whose target is
# retyped so it is not, and blocks removed by a later version), comments, messages and asks that
# link in both directions, and a comment and a document block reserved for their author
# (`graph_nodes.visibility = 'author'` by SQL). The forms compared:
#   - GET /api/v1/issues/{key}/references (versions absent, and versions=latest)
#   - GET /api/v2/issues/{key}/references (relation=links, linked_from, members)
#   - GET /api/v1/references and GET /api/v2/references with to= and from= for every node kind of
#     the fixture (issue, document, block, comment, message, ask, component), bare, with
#     kind=mentions, and with since= (v1) / after= (v2)
#   - GET /api/v1/artifacts/{id}/references for every document
#
# Stages, in order:
#   1. initial           compare both builds across the seeded fixture and assert non-vacuity.
#   2. planted-reserved  plant four links into PUB-2 from nodes reserved for another author
#                        (comment, document, document block, comment block), verify the author
#                        sees all four on both builds, and assert every reader's answers equal its
#                        answers without the links on both builds and both builds agree.
#   3. T2 mutations      while this build serves, the base build writes each row of T2's table
#                        (link-added, link-removed, block-removed, block-restored, item-block,
#                        held, listed, reserved, document-moved, deleted) and both builds are
#                        compared after each write.
#
# Negative control: replacing `refs/visibility.go`'s `visibleWhere` body with
# `(true or ` + param + `::jsonb is null)` makes this build show a node reserved for another author
# to readers who may not see it, so the run fails naming that reader, the route, the form and the
# first differing lines.
#
# The sample mode (--sample FILE), which check c-same-answers of INFRA-7284 runs on a restored
# production-size copy. FILE holds issue keys, one a line (blank lines and lines starting with #
# left out); the caller chooses them (for c-same-answers, the 20 issues with the most links first,
# then 200 at random). DATABASE_URL names a copy that already holds Dispatch's data, migrated by a
# build at or before the base commit: the run neither empties its schema nor writes the fixture,
# and refuses a missing, unreadable or empty FILE, a database whose `issues` table is missing or
# empty, and the first key of FILE that names no issue of it, before anything starts. Each build
# gets 30 minutes to start on the copy, since each migrates it forward at its start (the base
# build to the base commit's migrations, this build to its own), and each call 120 seconds. On
# the base build, before this build starts, the run signs the six readers in,
# makes the project of the copy that holds the most sampled issues private with the fixture's SQL
# for PRIV (and names it in a note), writes as alice@example.com an issue on it holding a comment
# and a document that cite nothing, which the planted links below are written in, and lists the
# planted links' author, other-author@example.com, on each private project that holds that issue
# or an issue the links point at, so that the author reads them as PUB-1 and PUB-2 are read in the
# fixture; other-author@example.com is none of the compared readers. Every other project stays as
# the copy holds it. For each sampled issue the forms compared are:
#   - GET /api/v1/issues/{key}/references (versions absent)
#   - GET /api/v2/issues/{key}/references (relation=links, linked_from)
#   - GET /api/v1/references and GET /api/v2/references with to= and from= the issue
#     (dispatch://<key>, as the fixture's issue nodes are read)
#
# Stages, in order:
#   1. initial           compare both builds for every sampled issue and assert non-vacuity:
#                        alice@example.com reads edges of GET /api/v1/references.
#   2. planted-reserved  plant links from the four reserved nodes of the fixture's stage 2 into the
#                        first issue of FILE and into its 21st (its last when it holds fewer),
#                        verify their author sees four more edges into each on both builds, and
#                        assert every reader's answers for every sampled issue equal its answers
#                        without the links on both builds and both builds agree.
#
# Negative control: replacing `refs/visibility.go`'s `visibleWhere` body with
# `(true or ` + param + `::jsonb is null)`, as in the fixture mode, makes this build count the
# planted block's link for its document, so the run fails at planted-reserved naming the reader,
# the route, the form and the issue. Replacing only `refs/graph.go`'s `readEdgeRows` predicate over
# an inbound edge's citer (its `VisibleEnd` call) with that expression leaves the run passing,
# since each node loader holds a reserved node back itself; and replacing it with a bare `true`
# leaves the read's credential argument unused, which pgx refuses ("expected 1 arguments, got 2"),
# so every inbound read of an issue answers 500 and the run fails at initial-comparison.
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
# What lib/rig.sh, which lib/two-builds.sh sources, reads of its caller: start_process and
# await_start log under $evidence/logs.
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/two-builds.sh
. "$root/scripts/e2e/lib/two-builds.sh"

# --sample FILE is this proof's own flag: it is taken out of the arguments here, since
# lib/two-builds.sh's parser refuses every flag but --base-commit.
sample_file=''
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
    *)
      setup_args+=("$1")
      shift
      ;;
  esac
done

# This proof's own ports. two_builds_setup reads this script's --base-commit and DATABASE_URL
# before it drops every DISPATCH_*, ENVOY_*, NATS_*, PGHOSTADDR, PGSERVICE and PGSERVICEFILE the
# shell inherited, and arms the teardown, whose last line carries the label given here.
base_port=${REFERENCES_TWO_BUILDS_BASE_PORT:-19091}
head_port=${REFERENCES_TWO_BUILDS_HEAD_PORT:-19092}
envoy_port=${REFERENCES_TWO_BUILDS_ENVOY_PORT:-19093}
# How long one call waits and how long each build may take to start. A large copy's reads are
# slow, and each build's migration of a production-size copy at its start can take minutes.
# private_project is the private project's key, which the readers' names carry; the sample mode
# chooses it.
if [ -n "$sample_file" ]; then
  call_seconds=120
  base_start_seconds=1800
  head_start_seconds=1800
  private_project=''
else
  call_seconds=30
  base_start_seconds=120
  head_start_seconds=120
  private_project=PRIV
fi
two_builds_setup 'dispatch references two builds e2e' "${setup_args[@]}"

# This proof's own prerequisite check, run after two_builds_prerequisites' shared checks.
references_prerequisites() {
  local tool
  for tool in jq; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  [ -z "$sample_file" ] || sample_prerequisites
}

# sql_exec STATEMENT runs one SQL statement against $database_url, failing on error.
sql_exec() {
  psql "$database_url" -X -q -v ON_ERROR_STOP=1 -c "$1" >/dev/null ||
    fail "SQL failed: $1"
}

# sql_value QUERY prints one trimmed scalar result from $database_url.
sql_value() {
  psql "$database_url" -X -q -v ON_ERROR_STOP=1 -tAc "$1" || fail "SQL query failed: $1"
}

# read_sample reads the file --sample names into sample_keys, one issue key a line, leaving out
# blank lines and lines starting with #, and refuses a file that is missing, cannot be read or
# holds no key, and a line that is no issue key. sample_array is the keys as a SQL array literal,
# which the key's pattern keeps free of quotes and commas.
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

# sample_prerequisites refuses a database that holds no issue, and the first key of the --sample
# file that names no issue of the database.
sample_prerequisites() {
  local missing
  [ "$(sql_value "select to_regclass('public.issues') is not null")" = t ] ||
    fail "DATABASE_URL names a database with no issues table: the sample mode reads a copy that already holds Dispatch's data"
  [ "$(sql_value "select exists (select 1 from issues)")" = t ] ||
    fail "DATABASE_URL names a database whose issues table is empty: the sample mode reads a copy that already holds Dispatch's data"
  missing=$(sql_value "select s.key from unnest('$sample_array'::text[]) with ordinality as s (key, n) where not exists (select 1 from issues i where i.key = s.key) order by s.n limit 1")
  [ -z "$missing" ] || fail "the --sample file $sample_file names $missing, which is no issue of the database"
}

# sign_in_as NAME EMAIL signs EMAIL in on $target_url and keeps their cookie jar at
# $work/cookies-NAME, so multiple signed-in readers can read against either build at once.
sign_in_as() {
  local name=$1 email=$2
  sign_in "$email" || fail "could not sign $email in on $target_url"
  cp "$work/person-cookies" "$work/cookies-$name"
}

# sign_in_readers signs the five compared people and other-author@example.com, the author of the
# planted links, in on $target_url, and names the readers in a note.
sign_in_readers() {
  sign_in_as alice alice@example.com
  sign_in_as bob bob@example.com
  sign_in_as carol carol@example.com
  sign_in_as erin erin@example.com
  sign_in_as frank frank@example.com
  sign_in_as other-author other-author@example.com
  note "readers: alice@example.com (author, $private_project owner); bob@example.com (full member, not on $private_project); carol@example.com (full member, listed on $private_project); erin@example.com (limited member, listed on $private_project); frank@example.com (limited member, unlisted); shared-bearer (agent token, no reader)"
}

# call_jar JAR METHOD PATH [BODY] sends one request using cookie jar JAR against $target_url.
call_jar() {
  local jar=$1 method=$2 path=$3 body=${4:-} out status
  local -a data=()
  [ -z "$body" ] || data=(-H 'Content-Type: application/json' -d "$body")
  out=$(mktemp "$work/call.XXXXXX")
  status=$(curl -sS -o "$out" -w '%{http_code}' --max-time "$call_seconds" -X "$method" \
    -b "$jar" -H "Origin: $target_url" "${data[@]}" "$target_url$path") || status=000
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

# call_alice METHOD PATH [BODY] writes or reads as alice@example.com on $target_url.
call_alice() { call_jar "$work/cookies-alice" "$@"; }

# reserve_node KIND ID SUPERTAG LOGIN [PROJECT] marks a node author-only in graph_nodes, matching
# baseAnswerFixture.reserve in packages/envoy/internal/dispatch/api/references_base_answers_test.go.
# PROJECT, given for a node this run writes the row of, is the project its row names: the graph
# census's backfill writes the node of a document whose row names none (graphcensus,
# backfillObjectNodes) at the visibility of its project, which would undo the reservation.
reserve_node() {
  local kind=$1 id=$2 supertag=$3 login=$4 project=${5:-}
  psql "$database_url" -X -q -v ON_ERROR_STOP=1 \
    -v kind="$kind" -v id="$id" -v supertag="$supertag" -v login="$login" -v project="$project" <<'SQL' >/dev/null ||
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
values (:'kind', :'id', :'supertag', 'author', 'live', now(), jsonb_build_object('kind', 'user', 'id', (:'login')::text), 0, nullif(:'project', ''))
on conflict (kind, id) do update set visibility = excluded.visibility, made_by = excluded.made_by,
  project_key = coalesce(graph_nodes.project_key, excluded.project_key);
SQL
    fail "could not reserve $kind $id for $login"
}

# grant_private_access PROJECT makes PROJECT private and owned by alice@example.com, lists
# carol@example.com and erin@example.com on its access list and makes erin@example.com and
# frank@example.com limited members, by SQL where no route writes them, matching
# baseAnswerFixture.grantAccess in packages/envoy/internal/dispatch/api/references_base_answers_test.go.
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

# find_block_id ARTIFACT_ID SUBSTRING finds the block id of ARTIFACT_ID whose current markdown slice
# contains SUBSTRING, reading through $target_url as alice.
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

# count_incoming_edges URL COOKIE_JAR TARGET prints the edge count GET /api/v1/references?to=TARGET
# returns to the reader whose cookies are in COOKIE_JAR on server URL.
count_incoming_edges() {
  local url=$1 jar=$2 target=$3 encoded out status
  encoded=$(jq -rn --arg v "$target" '$v | @uri')
  out=$(mktemp "$work/count.XXXXXX")
  status=$(curl -sS -o "$out" -w '%{http_code}' --max-time "$call_seconds" \
    -b "$jar" "$url/api/v1/references?to=$encoded") || status=000
  [ "$status" = 200 ] || {
    local body
    body=$(cat "$out")
    rm -f "$out"
    fail "GET $url/api/v1/references?to=$target answered $status: $body"
  }
  jq -r '.edges | length' "$out"
  rm -f "$out"
}

# plant_reserved_links HOLDER_ISSUE DOCUMENT_ID COMMENT_ID TARGET... plants, by SQL, a link into
# each issue TARGET from each of four nodes reserved for other-author@example.com: a comment and a
# document written on HOLDER_ISSUE, a block of the document DOCUMENT_ID and a block of the comment
# COMMENT_ID, all stamped at max(events.id) so since/after reads see them too. Its control reads
# the edges other-author@example.com sees into each TARGET on both builds before and after, and
# fails unless both builds agree before and both show four more after. It leaves the planted rows'
# names in planted_comment_id, planted_doc_id, planted_doc_ref, planted_block_node and
# planted_cblock_node.
plant_reserved_links() {
  local holder=$1 document_id=$2 comment_id=$3 target through_seq project document_ref base_count head_count want
  local -A before=()
  shift 3
  for target in "$@"; do
    base_count=$(count_incoming_edges "$base_url" "$work/cookies-other-author" "dispatch://$target")
    head_count=$(count_incoming_edges "$head_url" "$work/cookies-other-author" "dispatch://$target")
    [ "$base_count" = "$head_count" ] ||
      fail "other-author@example.com edge count into $target disagreed before planting: base=$base_count head=$head_count"
    before[$target]=$base_count
  done

  through_seq=$(sql_value "select coalesce(max(id), 0) from events")
  project=$(sql_value "select project_key from issues where key = '$holder'")
  # The insert of a comment queues it for the reference and block indexes (refs_forms_owed,
  # refs_grammar_owed and comment_block_state, by trigger), whose pass rewrites a comment's links
  # from its body, which cites nothing here, and so deletes the planted ones while the stage reads
  # them. The insert and the settling of those rows are one transaction, so no pass takes it.
  planted_comment_id=$(sql_value "select gen_random_uuid()::text")
  sql_exec "
  insert into comments (id, issue_key, author, body) values ('$planted_comment_id'::uuid, '$holder', '{\"kind\":\"user\",\"id\":\"other-author@example.com\"}'::jsonb, 'A planted reserved comment.');
  delete from refs_forms_owed where kind = 'comment' and id = '$planted_comment_id'::uuid;
  delete from refs_grammar_owed where kind = 'comment' and id = '$planted_comment_id'::uuid;
  update comment_block_state set owed_at = null where comment_id = '$planted_comment_id'::uuid;
"
  reserve_node comment "$planted_comment_id" comment other-author@example.com "$project"

  planted_doc_id=$(sql_value "insert into artifacts (issue_key, project_key, slug, name, kind, created_by) select key, project_key, 'planted-hidden', 'planted-hidden', 'doc', '{\"kind\":\"user\",\"id\":\"other-author@example.com\"}'::jsonb from issues where key = '$holder' returning id::text")
  planted_doc_ref=$(sql_value "select ref_key from artifacts where id = '$planted_doc_id'::uuid")
  reserve_node artifact "$planted_doc_ref" artifact other-author@example.com "$project"
  # The graph census writes the node of an issue's document that no live statement of its own
  # marks (graphcensus' unmarkedDocument) at the visibility of its project, which would undo the
  # reservation; the planted document gets that statement, a live state under no event, as a
  # document that no create event recorded carries.
  sql_exec "insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values ('artifact', '$planted_doc_ref', 'state', 'value', 'live', now(), '{\"kind\":\"user\",\"id\":\"other-author@example.com\"}'::jsonb, 0)"

  document_ref=$(sql_value "select ref_key from artifacts where id = '$document_id'::uuid")
  planted_block_node="$document_ref#planted-hidden"
  sql_exec "insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values ('$document_id'::uuid, 'planted-hidden', '$planted_block_node', 'paragraph', '', 'A planted reserved block.', 1, now())"
  reserve_node block "$planted_block_node" paragraph other-author@example.com "$project"

  planted_cblock_node="comment/$comment_id#planted-hidden"
  sql_exec "insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at) values ('$comment_id'::uuid, 'planted-hidden', '$planted_cblock_node', 1000, 'paragraph', 'sha', 'A planted reserved comment block.', now(), 1, now())"
  reserve_node comment_block "$planted_cblock_node" paragraph other-author@example.com "$project"

  for target in "$@"; do
    sql_exec "insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values ('comment', '$planted_comment_id', 'issue', '$target', $through_seq), ('artifact', '$planted_doc_id', 'issue', '$target', $through_seq)"
    sql_exec "insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, source_seq) values ('$document_id'::uuid, 'planted-hidden', '$planted_block_node', 'issue', '$target', 'mentions', 1, $through_seq)"
    sql_exec "insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, source_seq) values ('$comment_id'::uuid, 'planted-hidden', '$planted_cblock_node', 'issue', '$target', 'mentions', $through_seq)"
  done

  # Control: other-author@example.com must see all four planted links into each target on both builds.
  for target in "$@"; do
    base_count=$(count_incoming_edges "$base_url" "$work/cookies-other-author" "dispatch://$target")
    head_count=$(count_incoming_edges "$head_url" "$work/cookies-other-author" "dispatch://$target")
    want=$((${before[$target]} + 4))
    [ "$base_count" = "$want" ] && [ "$head_count" = "$want" ] ||
      fail "non-vacuity control failed: other-author@example.com sees base=$base_count head=$head_count edges into $target, want $want"
    note "control: other-author@example.com sees $base_count (+4) incoming edges on $target on both builds"
  done
}

# Fixture identifiers populated by seed and updated by T2's held mutation.
handbook_id=''
pub2_spec_id=''
plan_id=''
notes_id=''
aside_id=''
aside_block_id=''
priv1_spec_id=''
held_id=''
thread_id=''
block_reply_id=''
citing_id=''
public_holder_id=''
reserved_comment_id=''
message_id=''
cited_msg_id=''
question_id=''
asked_id=''
t2_reserved_comment_id=''

# readers_json prints the six compared readers as compare_all's manifest names them.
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

# fixture_manifest STAGE MODE SNAPSHOT_FILE prints compare_all's manifest for the fixture: its
# issues, its documents and every node of it.
fixture_manifest() {
  local stage=$1 mode=$2 snapshot=$3 since_seq
  since_seq=$(sql_value "select coalesce((select min(source_seq) from graph_edges where source_seq is not null), 0)")

  jq -n \
    --arg stage "$stage" \
    --arg mode "$mode" \
    --arg snapshot "$snapshot" \
    --arg base_url "$base_url" \
    --arg head_url "$head_url" \
    --arg since_seq "$since_seq" \
    --arg timeout_ms "$((call_seconds * 1000))" \
    --arg handbook_id "$handbook_id" \
    --arg pub2_spec_id "$pub2_spec_id" \
    --arg plan_id "$plan_id" \
    --arg notes_id "$notes_id" \
    --arg aside_id "$aside_id" \
    --arg aside_block_id "$aside_block_id" \
    --arg priv1_spec_id "$priv1_spec_id" \
    --arg held_id "$held_id" \
    --arg thread_id "$thread_id" \
    --arg block_reply_id "$block_reply_id" \
    --arg citing_id "$citing_id" \
    --arg public_holder_id "$public_holder_id" \
    --arg reserved_comment_id "$reserved_comment_id" \
    --arg t2_reserved_comment_id "$t2_reserved_comment_id" \
    --arg message_id "$message_id" \
    --arg cited_msg_id "$cited_msg_id" \
    --arg question_id "$question_id" \
    --arg asked_id "$asked_id" \
    --argjson readers "$(readers_json)" \
    '{
      stage: $stage,
      mode: $mode,
      snapshot: $snapshot,
      baseUrl: $base_url,
      headUrl: $head_url,
      sinceSeq: $since_seq,
      timeoutMs: ($timeout_ms | tonumber),
      readers: $readers,
      issues: ["PUB-1", "PUB-2", "PUB-3", "PRIV-1"],
      artifacts: (
        [
          {label: "PUB/handbook-md", id: $handbook_id},
          {label: "PUB-2/spec", id: $pub2_spec_id},
          {label: "PUB-2/plan-md", id: $plan_id},
          {label: "PUB-1/notes-md", id: $notes_id},
          {label: "PUB-1/aside-md", id: $aside_id},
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
          {kind: "document", ref: "dispatch://PRIV-1/spec"},
          {kind: "block", ref: "dispatch://PUB-2/spec#b-r1"},
          {kind: "block", ref: "dispatch://PUB-2/spec#b-r2"},
          {kind: "block", ref: "dispatch://PUB-2/spec#b-r3"},
          {kind: "block", ref: "dispatch://PUB-2/spec#b-r4"},
          {kind: "block", ref: "dispatch://PUB-2/artifact/plan-md#b-t1"},
          {kind: "block", ref: "dispatch://PUB-2/artifact/plan-md#b-t2"},
          {kind: "block", ref: ("dispatch://PUB-1/artifact/aside-md#b-" + $aside_block_id)},
          {kind: "comment_block", ref: ("dispatch://PUB-2/comment/" + $thread_id + "#b-b1")},
          {kind: "message_block", ref: ("dispatch://PUB-2/message/" + $message_id + "#b-b1")},
          {kind: "ask_block", ref: ("dispatch://PUB-2/ask/" + $question_id + "#b-b2")},
          {kind: "comment", ref: ("dispatch://PUB-2/comment/" + $thread_id)},
          {kind: "comment", ref: ("dispatch://PUB-2/comment/" + $block_reply_id)},
          {kind: "comment", ref: ("dispatch://PUB-1/comment/" + $citing_id)},
          {kind: "comment", ref: ("dispatch://PUB-1/comment/" + $public_holder_id)},
          {kind: "comment", ref: ("dispatch://PUB-1/comment/" + $reserved_comment_id)},
          {kind: "message", ref: ("dispatch://PUB-2/message/" + $message_id)},
          {kind: "message", ref: ("dispatch://PUB-1/message/" + $cited_msg_id)},
          {kind: "ask", ref: ("dispatch://PUB-2/ask/" + $question_id)},
          {kind: "ask", ref: ("dispatch://PUB-1/ask/" + $asked_id)},
          {kind: "component", ref: "dispatch://PUB/component/web"}
        ]
        + (if $held_id != "" then [{kind: "document", ref: "dispatch://PUB-1/artifact/held-md"}] else [] end)
        + (if $t2_reserved_comment_id != "" then [{kind: "comment", ref: ("dispatch://PUB-1/comment/" + $t2_reserved_comment_id)}] else [] end)
      )
    }'
}

# sample_manifest STAGE MODE SNAPSHOT_FILE prints compare_all's manifest for the sample mode: each
# sampled issue, read as itself and as the node to= and from= name, spelled as the fixture's issue
# nodes are (dispatch://<key>).
sample_manifest() {
  local stage=$1 mode=$2 snapshot=$3
  jq -n \
    --arg stage "$stage" \
    --arg mode "$mode" \
    --arg snapshot "$snapshot" \
    --arg base_url "$base_url" \
    --arg head_url "$head_url" \
    --arg timeout_ms "$((call_seconds * 1000))" \
    --argjson readers "$(readers_json)" \
    --args \
    '{
      stage: $stage,
      mode: $mode,
      snapshot: $snapshot,
      sample: true,
      baseUrl: $base_url,
      headUrl: $head_url,
      timeoutMs: ($timeout_ms | tonumber),
      readers: $readers,
      issues: $ARGS.positional,
      artifacts: [],
      nodes: [$ARGS.positional[] | {kind: "issue", ref: ("dispatch://" + .)}]
    }' "${sample_keys[@]}"
}

# compare_all STAGE [MODE] [SNAPSHOT_FILE] compares every reader and every route form between
# $base_url and $head_url, byte for byte on status and body: the fixture's forms, or in the sample
# mode each sampled issue's.
# MODE is one of:
#   compare          compare base vs head
#   initial          compare base vs head, assert non-vacuity, and save SNAPSHOT_FILE: one JSON
#                    line per item, {key, status, length, sha256}, of the answer both builds gave
#   check-unchanged  compare base vs head AND assert both answer the status, length and sha256
#                    SNAPSHOT_FILE holds for each item, read back one line at a time
compare_all() {
  local stage=$1 mode=${2:-compare} snapshot=${3:-} manifest
  manifest=$(mktemp "$work/manifest.XXXXXX.json")
  if [ -n "$sample_file" ]; then
    sample_manifest "$stage" "$mode" "$snapshot" >"$manifest"
  else
    fixture_manifest "$stage" "$mode" "$snapshot" >"$manifest"
  fi

  # Run all comparisons in one Bun process over loopback HTTP. The agent bearer passes through
  # environment (never argv).
  local out rc=0
  out=$(COMPARE_MANIFEST="$manifest" COMPARE_AGENT_TOKEN="$agent_token" bun -e '
    import { createHash } from "node:crypto";
    import { closeSync, openSync, readFileSync, readSync, writeSync } from "node:fs";

    const cfg = JSON.parse(readFileSync(process.env.COMPARE_MANIFEST, "utf8"));
    const agentToken = process.env.COMPARE_AGENT_TOKEN;

    function cookieHeader(jarPath) {
      const pairs = [];
      for (const line of readFileSync(jarPath, "utf8").split(/\r?\n/)) {
        if (!line || (line.startsWith("#") && !line.startsWith("#HttpOnly_"))) continue;
        const fields = line.split("\t");
        if (fields.length >= 7) pairs.push(`${fields[5]}=${fields[6]}`);
      }
      if (pairs.length === 0) throw new Error(`no cookies in ${jarPath}`);
      return pairs.join("; ");
    }

    const readers = cfg.readers.map((r) => ({
      name: r.name,
      headers: r.kind === "cookie"
        ? { Cookie: cookieHeader(r.jar) }
        : { Authorization: `Bearer ${agentToken}` },
    }));

    // The sample mode reads, of each sampled issue, the forms check c-same-answers names: the
    // issue read with versions absent and with relation=links and linked_from, and to= and from=
    // the issue, bare.
    const sample = cfg.sample === true;
    const requests = [];
    for (const key of cfg.issues) {
      requests.push({
        route: "GET /api/v1/issues/{key}/references",
        form: `${key} versions absent`,
        path: `/api/v1/issues/${key}/references`,
      });
      if (!sample) {
        requests.push({
          route: "GET /api/v1/issues/{key}/references",
          form: `${key} versions=latest`,
          path: `/api/v1/issues/${key}/references?versions=latest`,
        });
      }
      for (const rel of sample ? ["links", "linked_from"] : ["links", "linked_from", "members"]) {
        requests.push({
          route: "GET /api/v2/issues/{key}/references",
          form: `${key} relation=${rel}`,
          path: `/api/v2/issues/${key}/references?relation=${rel}`,
        });
      }
    }

    const encSince = encodeURIComponent(cfg.sinceSeq);
    for (const node of cfg.nodes) {
      const encRef = encodeURIComponent(node.ref);
      for (const dir of ["to", "from"]) {
        requests.push({
          route: "GET /api/v1/references",
          form: `${dir}=${node.ref} (${node.kind})`,
          path: `/api/v1/references?${dir}=${encRef}`,
        });
        if (!sample) {
          requests.push({
            route: "GET /api/v1/references",
            form: `${dir}=${node.ref} (${node.kind}) kind=mentions`,
            path: `/api/v1/references?${dir}=${encRef}&kind=mentions`,
          });
          requests.push({
            route: "GET /api/v1/references",
            form: `${dir}=${node.ref} (${node.kind}) since=${cfg.sinceSeq}`,
            path: `/api/v1/references?${dir}=${encRef}&since=${encSince}`,
          });
        }
        requests.push({
          route: "GET /api/v2/references",
          form: `${dir}=${node.ref} (${node.kind})`,
          path: `/api/v2/references?${dir}=${encRef}`,
        });
        if (!sample) {
          requests.push({
            route: "GET /api/v2/references",
            form: `${dir}=${node.ref} (${node.kind}) kind=mentions`,
            path: `/api/v2/references?${dir}=${encRef}&kind=mentions`,
          });
          requests.push({
            route: "GET /api/v2/references",
            form: `${dir}=${node.ref} (${node.kind}) after=${cfg.sinceSeq}`,
            path: `/api/v2/references?${dir}=${encRef}&after=${encSince}`,
          });
        }
      }
    }

    for (const art of cfg.artifacts) {
      requests.push({
        route: "GET /api/v1/artifacts/{id}/references",
        form: `${art.label} (${art.id})`,
        path: `/api/v1/artifacts/${art.id}/references`,
      });
    }

    function prettyLines(raw) {
      try {
        return JSON.stringify(JSON.parse(raw), null, 2).split("\n");
      } catch {
        return raw.split("\n");
      }
    }

    function firstDiff(labelA, rawA, labelB, rawB) {
      const a = prettyLines(rawA);
      const b = prettyLines(rawB);
      const max = Math.max(a.length, b.length);
      let first = -1;
      for (let i = 0; i < max; i++) {
        if (a[i] !== b[i]) {
          first = i;
          break;
        }
      }
      if (first === -1) {
        return `raw bytes differed (key order or whitespace): ${labelA}=${rawA.slice(0, 200)} vs ${labelB}=${rawB.slice(0, 200)}`;
      }
      const start = Math.max(0, first - 2);
      const end = Math.min(max, first + 10);
      const lines = [`first difference at line ${first + 1}:`];
      for (let i = start; i < end; i++) {
        if (a[i] === b[i]) {
          lines.push(`  ${i + 1}: ${a[i] ?? ""}`);
        } else {
          if (i < a.length) lines.push(`- ${labelA} ${i + 1}: ${a[i]}`);
          if (i < b.length) lines.push(`+ ${labelB} ${i + 1}: ${b[i]}`);
        }
      }
      return lines.join("\n");
    }

    async function fetchOne(url, headers) {
      const res = await fetch(url, { headers, signal: AbortSignal.timeout(cfg.timeoutMs) });
      const body = await res.text();
      return { status: res.status, body };
    }

    // A read of an issue references that reaches its time bound (referencesClosureBound in
    // api/references.go, 2s) answers 503 REFERENCES_TIMEOUT, which tells the caller to ask again
    // later: the load of the moment decides it, not the rule a build reads by, so it is no answer
    // to compare. In the concurrent pass (16 reads in flight), asking again under the same load
    // times out again, so each build is asked once; any item where base or head answered
    // REFERENCES_TIMEOUT is kept aside and asked again once the concurrent pass finishes, one item
    // at a time and one build at a time, up to four more times a second longer apart each time,
    // before the answers are compared. A build that still answers REFERENCES_TIMEOUT at idle fails
    // the comparison and its failure says it timed out at idle.
    function timedOut(res) {
      if (res.status !== 503) return false;
      try {
        return JSON.parse(res.body).code === "REFERENCES_TIMEOUT";
      } catch {
        return false;
      }
    }

    async function retryAtIdle(url, headers, res) {
      for (let attempt = 1; attempt <= 4 && timedOut(res); attempt++) {
        await Bun.sleep(attempt * 1000);
        res = await fetchOne(url, headers);
      }
      return res;
    }

    // writeAll writes all of text to fd, however many writes the kernel takes for it.
    function writeAll(fd, text) {
      const bytes = Buffer.from(text);
      for (let at = 0; at < bytes.length; ) at += writeSync(fd, bytes, at);
    }

    // digestOf is what the snapshot keeps of an answer body: its length in bytes and its sha256.
    function digestOf(body) {
      return { length: Buffer.byteLength(body), sha256: createHash("sha256").update(body).digest("hex") };
    }

    // firstLines prints the first ten lines of an answer as firstDiff prints lines.
    function firstLines(raw) {
      return prettyLines(raw).slice(0, 10).map((line, i) => `  ${i + 1}: ${line}`).join("\n");
    }

    // snapshotLines yields the lines of the file at path one at a time, reading it a MiB at a
    // time, so no string of the whole file is ever built.
    function* snapshotLines(path) {
      const fd = openSync(path, "r");
      try {
        const chunk = Buffer.alloc(1 << 20);
        let pending = [];
        for (let n; (n = readSync(fd, chunk, 0, chunk.length, null)) > 0; ) {
          const data = chunk.subarray(0, n);
          let start = 0;
          for (let nl; (nl = data.indexOf(10, start)) !== -1; start = nl + 1) {
            pending.push(data.subarray(start, nl));
            const line = Buffer.concat(pending).toString("utf8");
            pending = [];
            yield line;
          }
          if (start < n) pending.push(Buffer.from(data.subarray(start)));
        }
        if (pending.length > 0) yield Buffer.concat(pending).toString("utf8");
      } finally {
        closeSync(fd);
      }
    }

    const initial = cfg.mode === "initial";

    // check-unchanged holds each item to the status, length and sha256 of the answer the initial
    // stage saved, read back one line at a time.
    const before = cfg.mode === "check-unchanged" ? new Map() : null;
    if (before !== null) {
      for (const line of snapshotLines(cfg.snapshot)) {
        const { key, ...answer } = JSON.parse(line);
        before.set(key, answer);
      }
    }
    const snapshotFd = initial ? openSync(cfg.snapshot, "w") : null;

    // Build work list in deterministic order so the first mismatch reported is deterministic.
    const work = [];
    for (const reader of readers) {
      for (const req of requests) {
        work.push({ reader, req, key: `${reader.name}\t${req.route}\t${req.form}` });
      }
    }

    const nonVacuous = {
      pub2Links: 0,
      pub2LinkedFrom: 0,
      pub2Members: 0,
      alicePub2In: -1,
      bobPub2In: -1,
      notesOutgoing: 0,
      notesReferencedBy: 0,
    };

    // Non-vacuity in the sample mode: alice reads edges of GET /api/v1/references at all.
    let aliceEdges = 0;
    function tallySample(reader, req, res) {
      if (reader.name.startsWith("alice@example.com") && req.route === "GET /api/v1/references" && res.status === 200) {
        aliceEdges += (JSON.parse(res.body).edges ?? []).length;
      }
    }

    let idleItems = 0;
    let idleAnswered = 0;

    // judge compares one item as soon as both builds have answered it, and keeps nothing of its
    // answers: an item that passes writes its snapshot line (initial) or is held to its saved one
    // (check-unchanged), and of the items that fail only the first in work order is kept, as its
    // message (failAt, failure), whatever order the answers come in. An item at or after failAt
    // cannot change the report and is not judged.
    let failAt = work.length;
    let failure = "";
    function failed(i, message) {
      failAt = i;
      failure = message;
    }

    function judge(i, baseRes, headRes) {
      if (i >= failAt) return;
      const { reader, req, key } = work[i];
      const where = `stage=${cfg.stage} reader="${reader.name}" route="${req.route}" form="${req.form}": `;

      if (baseRes.status >= 500 || headRes.status >= 500) {
        const baseTimedOut = timedOut(baseRes);
        const headTimedOut = timedOut(headRes);
        const who = baseTimedOut && headTimedOut
          ? "base and head"
          : baseTimedOut ? "base" : headTimedOut ? "head" : "";
        const reason = who
          ? `REFERENCES_TIMEOUT at idle (${who} still timed out after 4 idle asks; base=${baseRes.status} head=${headRes.status}; ${idleItems} item(s) asked again at idle, ${idleAnswered} answered)`
          : `5xx answer (base=${baseRes.status} head=${headRes.status})`;
        return failed(i, where + `${reason}\n` + `base: ${baseRes.body.slice(0, 300)}\nhead: ${headRes.body.slice(0, 300)}`);
      }
      if (baseRes.status !== headRes.status) {
        return failed(i,
          where + `status differs (base=${baseRes.status} head=${headRes.status})\n` +
          firstDiff("base", baseRes.body, "head", headRes.body));
      }
      if (baseRes.body !== headRes.body) {
        return failed(i,
          where + `base and head answers differ (status=${baseRes.status})\n` +
          firstDiff("base", baseRes.body, "head", headRes.body));
      }
      if (before === null && !initial) return;

      const answer = { status: baseRes.status, ...digestOf(baseRes.body) };
      if (before !== null) {
        const prev = before.get(key);
        if (!prev) return failed(i, `stage=${cfg.stage}: missing baseline snapshot for ${key}`);
        if (prev.status !== answer.status || prev.length !== answer.length || prev.sha256 !== answer.sha256) {
          return failed(i,
            where + `base answer changed after planting reserved links (before=${prev.status} after=${answer.status})\n` +
            `before: length=${prev.length} sha256=${prev.sha256}\n` +
            `after: length=${answer.length} sha256=${answer.sha256}\n` +
            `the snapshot keeps the digest of each answer, not its body, so these are the first lines of the answer after:\n` +
            firstLines(baseRes.body));
        }
      }

      if (initial) {
        writeAll(snapshotFd, JSON.stringify({ key, ...answer }) + "\n");
        if (sample) tallySample(reader, req, headRes);
        if (!sample && reader.name.startsWith("alice@example.com")) {
          if (req.route === "GET /api/v1/issues/{key}/references" && req.form === "PUB-2 versions absent") {
            const parsed = JSON.parse(headRes.body);
            nonVacuous.pub2Links = (parsed.links ?? []).length;
            nonVacuous.pub2LinkedFrom = (parsed.linked_from ?? []).length;
            nonVacuous.pub2Members = (parsed.members ?? []).length;
          }
          if (req.route === "GET /api/v1/references" && req.form === "to=dispatch://PUB-2 (issue)") {
            nonVacuous.alicePub2In = (JSON.parse(headRes.body).edges ?? []).length;
          }
          if (req.route === "GET /api/v1/artifacts/{id}/references" && req.form.startsWith("PUB-1/notes-md")) {
            const parsed = JSON.parse(headRes.body);
            nonVacuous.notesOutgoing = (parsed.outgoing ?? []).length;
            nonVacuous.notesReferencedBy = (parsed.referenced_by ?? []).length;
          }
        }
        if (!sample && reader.name.startsWith("bob@example.com")) {
          if (req.route === "GET /api/v1/references" && req.form === "to=dispatch://PUB-2 (issue)") {
            nonVacuous.bobPub2In = (JSON.parse(headRes.body).edges ?? []).length;
          }
        }
      }
    }

    const concurrency = 8;
    let cursor = 0;
    let concurrentAsks = 0;
    let concurrentTimeouts = 0;
    const heldForIdle = [];

    async function worker() {
      while (true) {
        const idx = cursor++;
        if (idx >= work.length) return;
        const { reader, req } = work[idx];
        const [baseRes, headRes] = await Promise.all([
          fetchOne(cfg.baseUrl + req.path, reader.headers),
          fetchOne(cfg.headUrl + req.path, reader.headers),
        ]);
        concurrentAsks += 2;
        if (timedOut(baseRes)) concurrentTimeouts++;
        if (timedOut(headRes)) concurrentTimeouts++;
        if (timedOut(baseRes) || timedOut(headRes)) {
          heldForIdle.push({ i: idx, baseRes, headRes });
        } else {
          judge(idx, baseRes, headRes);
        }
      }
    }

    await Promise.all(Array.from({ length: concurrency }, () => worker()));

    // Ask every item whose base or head answered REFERENCES_TIMEOUT again at idle, one item at a
    // time and one build at a time, in deterministic work order, then judge those items.
    heldForIdle.sort((a, b) => a.i - b.i);
    idleItems = heldForIdle.length;
    for (const held of heldForIdle) {
      const { reader, req } = work[held.i];
      if (timedOut(held.baseRes)) {
        held.baseRes = await retryAtIdle(cfg.baseUrl + req.path, reader.headers, held.baseRes);
      }
      if (timedOut(held.headRes)) {
        held.headRes = await retryAtIdle(cfg.headUrl + req.path, reader.headers, held.headRes);
      }
      if (!timedOut(held.baseRes) && !timedOut(held.headRes)) idleAnswered++;
    }
    for (const held of heldForIdle) judge(held.i, held.baseRes, held.headRes);

    if (failAt < work.length) {
      console.error(failure);
      process.exit(1);
    }

    if (initial && !sample) {
      if (nonVacuous.pub2Links === 0 || nonVacuous.pub2LinkedFrom === 0 || nonVacuous.pub2Members === 0) {
        console.error(`stage=${cfg.stage}: vacuous PUB-2 closure: ${JSON.stringify(nonVacuous)}`);
        process.exit(1);
      }
      if (nonVacuous.notesOutgoing === 0 || nonVacuous.notesReferencedBy === 0) {
        console.error(`stage=${cfg.stage}: vacuous notes-md artifact references: ${JSON.stringify(nonVacuous)}`);
        process.exit(1);
      }
      if (!(nonVacuous.alicePub2In > nonVacuous.bobPub2In)) {
        console.error(
          `stage=${cfg.stage}: reserved nodes not visible to author alice (${nonVacuous.alicePub2In}) ` +
          `above other reader bob (${nonVacuous.bobPub2In})`
        );
        process.exit(1);
      }
    }
    let sampleNote = "";
    if (initial && sample) {
      if (aliceEdges === 0) {
        console.error(`stage=${cfg.stage}: vacuous sample: alice@example.com reads no edge of any sampled issue`);
        process.exit(1);
      }
      sampleNote = `; alice@example.com reads ${aliceEdges} edges of GET /api/v1/references`;
    }
    if (initial) closeSync(snapshotFd);

    const retryNote = idleItems > 0
      ? `; ${concurrentAsks} concurrent asks (${concurrentTimeouts} REFERENCES_TIMEOUT), ${idleItems} item(s) asked again at idle (${idleAnswered} answered)`
      : `; ${concurrentAsks} concurrent asks (0 REFERENCES_TIMEOUT), 0 items asked again at idle`;
    console.log(
      `${cfg.stage}: ${work.length} comparisons matched byte for byte ` +
      (sample
        ? `(${readers.length} readers x ${requests.length} forms over ${cfg.issues.length} sampled issues${sampleNote})`
        : `(${readers.length} readers x ${requests.length} forms, since/after=${cfg.sinceSeq})`) +
      retryNote
    );
  ' 2>&1) || rc=$?
  rm -f "$manifest"
  if [ "$rc" -ne 0 ]; then
    fail "$out"
  fi
  note "$out"
}

# head_build_stage starts this build beside the base build, migrating the schema forward, and
# checks that the base build still serves.
head_build_stage() {
  begin head-build
  start_server head "$work/bin/dispatch-head" "$head_port" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_SETTLE_DELAY=1h
  await_start head "$head_pid" "$head_start_seconds" "this build to answer /healthz" \
    curl -fsS --max-time 2 "$head_url/healthz"
  kill -0 "$base_pid" 2>/dev/null || fail "the base build exited when this build migrated the schema"
  note "this build serves $head_url on the schema it migrated forward, beside the base build"
  pass
}

# sample_readers makes the fixture's readers on the copy, through the base build: it chooses the
# project that holds the most sampled issues (private_project), signs the readers in and makes
# that project private as the fixture makes PRIV.
# It then writes, as alice@example.com, an issue on that project (holder_key) holding a comment
# (holder_comment_id) and a document (holder_doc_id) that cite nothing, which the planted links are
# written in as the fixture's are in PUB-1, its public_holder comment and notes.md; names the
# issues they will point at (plant_targets: the first sampled issue, and the 21st, or the last of
# fewer); and lists their author, other-author@example.com, on each private project that holds the
# holder or a target, so that the control of the planted-reserved stage reads them as PUB-1 and
# PUB-2 are read in the fixture. That author is none of the compared readers.
sample_readers() {
  local chosen held second keys listed
  target_url=$base_url
  chosen=$(sql_value "select i.project_key, count(*) from issues i where i.key = any('$sample_array'::text[]) group by i.project_key order by count(*) desc, i.project_key limit 1")
  IFS='|' read -r private_project held <<<"$chosen"
  sign_in_readers
  grant_private_access "$private_project"
  note "private project: $private_project, which holds $held of the ${#sample_keys[@]} sampled issues, made private and owned by alice@example.com, with carol@example.com and erin@example.com on its access list"

  holder_key=$(call_alice POST /api/v1/issues \
    "$(jq -n --arg p "$private_project" '{project:$p,title:"The holder of the planted links",force:true}')" | json_field key) ||
    fail "the base build refused the planted links' holder issue on $private_project"
  holder_comment_id=$(call_alice POST "/api/v1/issues/$holder_key/comments" \
    '{"body":"A public comment that cites nothing."}' | json_field id) ||
    fail "the base build refused the holder comment on $holder_key"
  holder_doc_id=$(call_alice POST "/api/v1/issues/$holder_key/artifacts" \
    '{"name":"holder.md","content":"A document that cites nothing.\n"}' | jq -r '.artifact.id') ||
    fail "the base build refused holder.md on $holder_key"

  plant_targets=("${sample_keys[0]}")
  if [ "${#sample_keys[@]}" -ge 21 ]; then
    second=${sample_keys[20]}
  else
    second=${sample_keys[-1]}
  fi
  [ "$second" = "${sample_keys[0]}" ] || plant_targets+=("$second")
  keys=$(
    IFS=,
    printf '%s' "$holder_key,${plant_targets[*]}"
  )
  listed=$(sql_value "
    with listed as (
      insert into project_access (project_key, principal_kind, principal, added_by)
      select distinct i.project_key, 'person', 'other-author@example.com', '{\"kind\":\"user\",\"id\":\"alice@example.com\"}'::jsonb
      from issues i join projects p on p.key = i.project_key
      where i.key = any('{$keys}'::text[]) and p.visibility = 'private'
      on conflict do nothing
      returning project_key
    )
    select coalesce(string_agg(project_key, ', ' order by project_key), 'none') from listed")
  note "planted links' holder: $holder_key; they will point at ${plant_targets[*]}; other-author@example.com listed on: $listed"
}

begin prerequisites
[ -z "$sample_file" ] || read_sample
two_builds_prerequisites \
  "--base-commit is required: it names the commit the base build is built from (the branch's merge base with main)" \
  references_prerequisites
pass

begin build
two_builds_build dispatch-references-two-builds
pass

# The sample mode keeps the copy's schema and its data.
if [ -z "$sample_file" ]; then
  begin reset-database
  two_builds_reset_database
  pass
fi

begin fake-envoy
two_builds_fake_envoy
pass

two_builds_identity

begin base-build
# Hold document settlement at 1h (matching api/references_base_answers_test.go's settle: time.Hour)
# so no background settlement writes a new version or re-indexes blocks mid-comparison.
start_server base "$work/bin/dispatch-base" "$base_port" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_SETTLE_DELAY=1h
await_start base "$base_pid" "$base_start_seconds" "the base build to answer /healthz" \
  curl -fsS --max-time 2 "$base_url/healthz"
note "the base build serves $base_url on the schema it migrated"
pass

# The sample mode's stages stand in place of the fixture's below, and end its run.
if [ -n "$sample_file" ]; then
  begin sample-readers
  sample_readers
  pass

  head_build_stage

  begin initial-comparison
  before_planted="$work/before-planted.jsonl"
  compare_all "initial sample" initial "$before_planted"
  pass

  begin planted-reserved
  # None of the six compared readers may read the nodes the planted links come from.
  plant_reserved_links "$holder_key" "$holder_doc_id" "$holder_comment_id" "${plant_targets[@]}"
  compare_all "with planted reserved links" check-unchanged "$before_planted"
  pass

  kill -0 "$base_pid" 2>/dev/null || fail "the base build exited during the run"
  kill -0 "$head_pid" 2>/dev/null || fail "this build exited during the run"
  run_end
  exit 0
fi

begin seed
# Everything in the initial fixture is written through the base build's API (plus the SQL rows
# for private project access and author-reserved nodes that no route writes).
target_url=$base_url

sign_in_readers

call_alice POST /api/v1/projects '{"key":"PUB","name":"Public","default_assignee":"alice@example.com"}' >/dev/null ||
  fail "the base build refused project PUB"
call_alice POST /api/v1/projects '{"key":"PRIV","name":"Private","default_assignee":"alice@example.com"}' >/dev/null ||
  fail "the base build refused project PRIV"

# Issues, documents, blocks, comments, messages, asks, typed pointers and removed blocks,
# mirroring newBaseAnswerFixture in packages/envoy/internal/dispatch/api/references_base_answers_test.go.
pub1_key=$(call_alice POST /api/v1/issues '{"project":"PUB","title":"The cited issue","force":true}' | json_field key) ||
  fail "the base build refused PUB-1"
handbook_json=$(call_alice POST /api/v1/projects/PUB/artifacts \
  "$(jq -n --arg c "# Handbook"$'\n\n'"The handbook cites dispatch://$pub1_key."$'\n' '{name:"handbook.md",content:$c}')") ||
  fail "the base build refused handbook.md"
handbook_id=$(printf '%s' "$handbook_json" | jq -r '.artifact.id // .id')
handbook_slug=$(printf '%s' "$handbook_json" | jq -r '.artifact.slug // .slug')
handbook_ref="dispatch://PUB/artifact/$handbook_slug"

r3_block=":::requirement{#r3}"$'\n'"A requirement that cites dispatch://$pub1_key."$'\n'":::"$'\n'
pub2_spec=":::requirement{#r1}"$'\n'"The first requirement."$'\n'":::"$'\n\n'":::requirement{#r2}"$'\n'"The second requirement."$'\n'":::"$'\n\n'"$r3_block"$'\n'":::requirement{#r4}"$'\n'"A requirement a later version removes, citing dispatch://$pub1_key."$'\n'":::"$'\n\n'"The spec cites $handbook_ref."$'\n'
pub2_key=$(call_alice POST /api/v1/issues \
  "$(jq -n --arg s "$pub2_spec" '{project:"PUB",title:"The issue whose references are read",spec:$s,force:true}')" | json_field key) ||
  fail "the base build refused PUB-2"
[ "$pub1_key" = PUB-1 ] && [ "$pub2_key" = PUB-2 ] ||
  fail "expected PUB-1 and PUB-2, got $pub1_key and $pub2_key"

pub3_key=$(call_alice POST /api/v1/issues \
  "$(jq -n --arg s "The child cites dispatch://$pub2_key/spec#b-r2."$'\n' --arg p "$pub2_key" \
    '{project:"PUB",title:"A child of the issue",spec:$s,parent:$p,force:true}')" | json_field key) ||
  fail "the base build refused PUB-3"
[ "$pub3_key" = PUB-3 ] || fail "expected PUB-3, got $pub3_key"

call_alice POST "/api/v1/artifacts/$handbook_id/edits" \
  "$(jq -n --arg m "It cites dispatch://$pub2_key too."$'\n' '{ops:[{op:"insert",after:"end",markdown:$m}]}')" >/dev/null ||
  fail "the base build refused handbook edit"

plan_content=":::plan_task{#t1 serves=\"dispatch://$pub2_key/spec#b-r1\"}"$'\n'"Serves the first requirement."$'\n'":::"$'\n\n'":::plan_task{#t2 serves=\"dispatch://$pub2_key/spec#b-r2\"}"$'\n'"Serves the second requirement."$'\n'":::"$'\n\n'"The plan cites dispatch://$pub1_key."$'\n'
plan_id=$(call_alice POST "/api/v1/issues/$pub2_key/artifacts" \
  "$(jq -n --arg c "$plan_content" '{name:"plan.md",content:$c}')" | jq -r '.artifact.id') ||
  fail "the base build refused plan.md"

# Retype r2 to a callout so plan_task #t1's pointer stays listed while #t2's is not.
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

# Comments and reply chains on PUB-2.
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

# Messages and replies on PUB-2.
message_id=$(call_alice POST "/api/v1/issues/$pub2_key/messages" \
  "$(jq -n --arg b "A message citing dispatch://$pub1_key and dispatch://$pub2_key/spec#b-r3." '{body:$b}')" | json_field id) ||
  fail "the base build refused message"
call_alice POST "/api/v1/issues/$pub2_key/messages" \
  "$(jq -n --arg r "$message_id" '{body:"A reply to the message.",in_reply_to:$r}')" >/dev/null ||
  fail "the base build refused message reply"
call_alice POST "/api/v1/issues/$pub2_key/messages" \
  "$(jq -n --arg r "$message_id" '{body:"A reply to its block.",in_reply_to:$r,in_reply_to_block:"b1"}')" >/dev/null ||
  fail "the base build refused message block reply"

# Asks and ask replies on PUB-2.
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

# Items on PUB-1 linking into PUB-2 and its items/blocks.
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
  "$(jq -n --arg b "A message on the cited issue, citing dispatch://$pub2_key and dispatch://$pub2_key/spec." '{body:$b}')" | json_field id) ||
  fail "the base build refused cited message"
asked_id=$(call_alice POST "/api/v1/issues/$pub1_key/asks" \
  "$(jq -n --arg q "Does dispatch://$pub2_key hold?" \
    '{question:$q,options:[{label:"Yes"},{label:"No"}],anchor:{artifact:"notes-md",quote:"The notes cite"}}')" | json_field id) ||
  fail "the base build refused anchored ask on PUB-1"
call_alice POST "/api/v1/issues/$pub2_key/comments" \
  "$(jq -n --arg b "Back to dispatch://$pub1_key/comment/$citing_id, dispatch://$pub1_key/message/$cited_msg_id, dispatch://$pub1_key/ask/$asked_id and dispatch://PUB/component/web." '{body:$b}')" >/dev/null ||
  fail "the base build refused back-citing comment"

# Nodes reserved for their author (alice@example.com) by SQL, matching the Go fixture.
reserved_comment_id=$(call_alice POST "/api/v1/issues/$pub1_key/comments" \
  "$(jq -n --arg b "Only its author sees this, citing dispatch://$pub2_key." '{body:$b}')" | json_field id) ||
  fail "the base build refused reserved comment"
reserve_node comment "$reserved_comment_id" comment alice@example.com
aside_block_id=$(find_block_id "$aside_id" "An aside")
reserve_node block "$pub1_key/aside-md#$aside_block_id" paragraph alice@example.com

# Private project issue and comment.
priv1_key=$(call_alice POST /api/v1/issues \
  "$(jq -n --arg s "The private spec cites dispatch://$pub2_key."$'\n' '{project:"PRIV",title:"A private issue",spec:$s,force:true}')" | json_field key) ||
  fail "the base build refused PRIV-1"
[ "$priv1_key" = PRIV-1 ] || fail "expected PRIV-1, got $priv1_key"
call_alice POST "/api/v1/issues/$priv1_key/comments" \
  "$(jq -n --arg b "A private comment citing dispatch://$pub2_key and dispatch://$pub1_key/artifact/notes-md." '{body:$b}')" >/dev/null ||
  fail "the base build refused private comment"

# Blocks removed by a later version / revision.
call_alice POST "/api/v1/issues/$pub2_key/artifacts/spec/edits" \
  '{"ops":[{"op":"delete","block":"r4"}],"summary":"remove r4"}' >/dev/null ||
  fail "the base build refused deleting r4"
call_alice PATCH "/api/v1/comments/$thread_id" \
  "$(jq -n --arg b "The first paragraph cites dispatch://$pub1_key." '{body:$b}')" >/dev/null ||
  fail "the base build refused editing thread comment"

# Private project ownership, visibility, access list and limited members by SQL.
grant_private_access PRIV

pub2_spec_id=$(sql_value "select id::text from artifacts where ref_key = 'PUB-2/spec'")
priv1_spec_id=$(sql_value "select id::text from artifacts where ref_key = 'PRIV-1/spec'")
note "seeded PUB-1, PUB-2, PUB-3, PRIV-1, 6 documents, comments, messages, asks, typed pointers and 2 author-reserved nodes"
pass

head_build_stage

begin initial-comparison
before_planted="$work/before-planted.jsonl"
compare_all "initial fixture" initial "$before_planted"
pass

begin planted-reserved
# Plant four links to PUB-2 from nodes reserved for other-author@example.com (comment, document,
# document block of PUB-1/notes-md, comment block of public_holder), stamped at max(events.id) so
# since/after reads see them too. None of the six compared readers may read them.
plant_reserved_links "$pub1_key" "$notes_id" "$public_holder_id" "$pub2_key"

compare_all "with planted reserved links" check-unchanged "$before_planted"

# Remove the planted rows so the T2 mutations start from the clean seeded fixture.
sql_exec "
  delete from comment_block_refs where from_node = '$planted_cblock_node';
  delete from comment_blocks where node_id = '$planted_cblock_node';
  delete from block_refs where from_node = '$planted_block_node';
  delete from document_blocks where node_id = '$planted_block_node';
  delete from refs where (from_kind = 'comment' and from_id = '$planted_comment_id') or (from_kind = 'artifact' and from_id = '$planted_doc_id');
  delete from artifacts where id = '$planted_doc_id'::uuid;
  delete from comments where id = '$planted_comment_id'::uuid;
  delete from graph_nodes where (kind = 'comment' and id = '$planted_comment_id')
    or (kind = 'artifact' and id = '$planted_doc_ref')
    or (kind = 'block' and id = '$planted_block_node')
    or (kind = 'comment_block' and id = '$planted_cblock_node');
  delete from graph_tuples where from_kind = 'artifact' and from_id = '$planted_doc_ref' and kind = 'state' and source_event = 0;
"
pass

# T2 mutations: written through the base build's API (or SQL where no route exists) while this
# build serves beside it; both builds are compared after every write.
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

begin t2-reserved
t2_reserved_comment_id=$(call_alice POST /api/v1/issues/PUB-1/comments \
  '{"body":"Reserved for its author, citing dispatch://PUB-2/spec."}' | json_field id) ||
  fail "reserved: create comment failed"
reserve_node comment "$t2_reserved_comment_id" comment alice@example.com
compare_all "t2/reserved"
pass

begin t2-document-moved
# No route moves a document between owners; artifacts' trigger updates ref_key.
sql_exec "update artifacts set issue_key = 'PUB-2' where id = '$handbook_id'::uuid"
compare_all "t2/document-moved (attached to PUB-2)"
sql_exec "update artifacts set issue_key = null where id = '$handbook_id'::uuid"
compare_all "t2/document-moved (detached)"
pass

begin t2-deleted
call_alice DELETE "/api/v1/comments/$citing_id" >/dev/null ||
  fail "deleted: delete citing comment failed"
compare_all "t2/deleted"
pass

kill -0 "$base_pid" 2>/dev/null || fail "the base build exited during the run"
kill -0 "$head_pid" 2>/dev/null || fail "this build exited during the run"
run_end
