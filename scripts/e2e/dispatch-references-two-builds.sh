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

base_port=${REFERENCES_TWO_BUILDS_BASE_PORT:-}
head_port=${REFERENCES_TWO_BUILDS_HEAD_PORT:-}
envoy_port=${REFERENCES_TWO_BUILDS_ENVOY_PORT:-}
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

references_prerequisites() {
  local tool
  for tool in jq; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  [ -z "$sample_file" ] || sample_prerequisites
}

sql_exec() {
  psql_env database_url -X -q -v ON_ERROR_STOP=1 -c "$1" >/dev/null ||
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
  sign_in_as other-author other-author@example.com
  note "readers: alice@example.com (author, $private_project owner); bob@example.com (full member, not on $private_project); carol@example.com (full member, listed on $private_project); erin@example.com (limited member, listed on $private_project); frank@example.com (limited member, unlisted); shared-bearer (agent token, no reader)"
}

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

call_alice() { call_jar "$work/cookies-alice" "$@"; }

reserve_node() {
  local kind=$1 id=$2 supertag=$3 login=$4 project=${5:-}
  psql_env database_url -X -q -v ON_ERROR_STOP=1 \
    -v kind="$kind" -v id="$id" -v supertag="$supertag" -v login="$login" -v project="$project" <<'SQL' >/dev/null ||
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
values (:'kind', :'id', :'supertag', 'author', 'live', now(), jsonb_build_object('kind', 'user', 'id', (:'login')::text), 0, nullif(:'project', ''))
on conflict (kind, id) do update set visibility = excluded.visibility, made_by = excluded.made_by,
  project_key = coalesce(graph_nodes.project_key, excluded.project_key);
SQL
    fail "could not reserve $kind $id for $login"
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

  for target in "$@"; do
    base_count=$(count_incoming_edges "$base_url" "$work/cookies-other-author" "dispatch://$target")
    head_count=$(count_incoming_edges "$head_url" "$work/cookies-other-author" "dispatch://$target")
    want=$((${before[$target]} + 4))
    [ "$base_count" = "$want" ] && [ "$head_count" = "$want" ] ||
      fail "non-vacuity control failed: other-author@example.com sees base=$base_count head=$head_count edges into $target, want $want"
    note "control: other-author@example.com sees $base_count (+4) incoming edges on $target on both builds"
  done
}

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

compare_all() {
  local stage=$1 mode=${2:-compare} snapshot=${3:-} manifest
  manifest=$(mktemp "$work/manifest.XXXXXX.json")
  if [ -n "$sample_file" ]; then
    sample_manifest "$stage" "$mode" "$snapshot" >"$manifest"
  else
    fixture_manifest "$stage" "$mode" "$snapshot" >"$manifest"
  fi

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

    function writeAll(fd, text) {
      const bytes = Buffer.from(text);
      for (let at = 0; at < bytes.length; ) at += writeSync(fd, bytes, at);
    }

    function digestOf(body) {
      return { length: Buffer.byteLength(body), sha256: createHash("sha256").update(body).digest("hex") };
    }

    function firstLines(raw) {
      return prettyLines(raw).slice(0, 10).map((line, i) => `  ${i + 1}: ${line}`).join("\n");
    }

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

    const before = cfg.mode === "check-unchanged" ? new Map() : null;
    if (before !== null) {
      for (const line of snapshotLines(cfg.snapshot)) {
        const { key, ...answer } = JSON.parse(line);
        before.set(key, answer);
      }
    }
    const snapshotFd = initial ? openSync(cfg.snapshot, "w") : null;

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

    let aliceEdges = 0;
    function tallySample(reader, req, res) {
      if (reader.name.startsWith("alice@example.com") && req.route === "GET /api/v1/references" && res.status === 200) {
        aliceEdges += (JSON.parse(res.body).edges ?? []).length;
      }
    }

    let idleItems = 0;
    let idleAnswered = 0;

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

head_build_stage() {
  begin head-build
  start_server head "$work/bin/dispatch-head" "$head_port" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_SETTLE_DELAY=1h
  await_start head "$head_pid" "$head_start_seconds" "this build to answer /healthz" \
    curl -fsS --max-time 2 "$head_url/healthz"
  kill -0 "$base_pid" 2>/dev/null || fail "the base build exited when this build migrated the schema"
  note "this build serves $head_url on the schema it migrated forward, beside the base build"
  pass
}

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
  "--base-commit is required: it names the commit the base build is built from (a pull request's merge base with main)" \
  references_prerequisites
pass

begin build
two_builds_build dispatch-references-two-builds
pass

if [ -z "$sample_file" ]; then
  begin reset-database
  two_builds_reset_database
  pass
fi

begin fake-envoy
two_builds_fake_envoy
pass

begin identity
two_builds_identity
pass

begin base-build
start_server base "$work/bin/dispatch-base" "$base_port" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_SETTLE_DELAY=1h
await_start base "$base_pid" "$base_start_seconds" "the base build to answer /healthz" \
  curl -fsS --max-time 2 "$base_url/healthz"
note "the base build serves $base_url on the schema it migrated"
pass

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
  plant_reserved_links "$holder_key" "$holder_doc_id" "$holder_comment_id" "${plant_targets[@]}"
  compare_all "with planted reserved links" check-unchanged "$before_planted"
  pass

  kill -0 "$base_pid" 2>/dev/null || fail "the base build exited during the run"
  kill -0 "$head_pid" 2>/dev/null || fail "this build exited during the run"
  run_end
  exit 0
fi

begin seed
target_url=$base_url

sign_in_readers

call_alice POST /api/v1/projects '{"key":"PUB","name":"Public","default_assignee":"alice@example.com"}' >/dev/null ||
  fail "the base build refused project PUB"
call_alice POST /api/v1/projects '{"key":"PRIV","name":"Private","default_assignee":"alice@example.com"}' >/dev/null ||
  fail "the base build refused project PRIV"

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

message_id=$(call_alice POST "/api/v1/issues/$pub2_key/messages" \
  "$(jq -n --arg b "A message citing dispatch://$pub1_key and dispatch://$pub2_key/spec#b-r3." '{body:$b}')" | json_field id) ||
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

reserved_comment_id=$(call_alice POST "/api/v1/issues/$pub1_key/comments" \
  "$(jq -n --arg b "Only its author sees this, citing dispatch://$pub2_key." '{body:$b}')" | json_field id) ||
  fail "the base build refused reserved comment"
reserve_node comment "$reserved_comment_id" comment alice@example.com
aside_block_id=$(find_block_id "$aside_id" "An aside")
reserve_node block "$pub1_key/aside-md#$aside_block_id" paragraph alice@example.com

priv1_key=$(call_alice POST /api/v1/issues \
  "$(jq -n --arg s "The private spec cites dispatch://$pub2_key."$'\n' '{project:"PRIV",title:"A private issue",spec:$s,force:true}')" | json_field key) ||
  fail "the base build refused PRIV-1"
[ "$priv1_key" = PRIV-1 ] || fail "expected PRIV-1, got $priv1_key"
call_alice POST "/api/v1/issues/$priv1_key/comments" \
  "$(jq -n --arg b "A private comment citing dispatch://$pub2_key and dispatch://$pub1_key/artifact/notes-md." '{body:$b}')" >/dev/null ||
  fail "the base build refused private comment"

call_alice POST "/api/v1/issues/$pub2_key/artifacts/spec/edits" \
  '{"ops":[{"op":"delete","block":"r4"}],"summary":"remove r4"}' >/dev/null ||
  fail "the base build refused deleting r4"
call_alice PATCH "/api/v1/comments/$thread_id" \
  "$(jq -n --arg b "The first paragraph cites dispatch://$pub1_key." '{body:$b}')" >/dev/null ||
  fail "the base build refused editing thread comment"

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
plant_reserved_links "$pub1_key" "$notes_id" "$public_holder_id" "$pub2_key"

compare_all "with planted reserved links" check-unchanged "$before_planted"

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
