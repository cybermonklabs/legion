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
    *)
      setup_args+=("$1")
      shift
      ;;
  esac
done

base_port=${REFERENCES_TWO_BUILDS_BASE_PORT:-19095}
head_port=${REFERENCES_TWO_BUILDS_HEAD_PORT:-19096}
envoy_port=${REFERENCES_TWO_BUILDS_ENVOY_PORT:-19097}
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
  head_sha=$(git -C "$root" rev-parse --verify 'HEAD^{commit}') || fail "this checkout has no HEAD commit"
  [ -z "$(git -C "$root" status --porcelain --untracked-files=no)" ] ||
    fail "this checkout has uncommitted changes, so a build stamped $head_sha would not be that commit's"
  [ -z "$(git -C "$root" ls-files --others --exclude-standard -- packages/envoy)" ] ||
    fail "packages/envoy holds untracked files, which the head build would compile beside $head_sha"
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

edit_removing() {
  local document=$1 ops=$2 summary=$3 text token
  text=$(call_alice GET "/api/v2/artifacts/$document?include=text") || return 1
  token=$(jq -er .token <<<"$text") || return 1
  call_alice POST "/api/v2/artifacts/$document/edits" \
    "$(jq -n --argjson ops "$ops" --arg s "$summary" --arg t "$token" '{ops:$ops,summary:$s,precondition:{document:$t}}')"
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
    --arg handbook_id "$handbook_id" \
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
    --argjson readers "$(readers_json)" \
    '{
      stage: $stage,
      mode: $mode,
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
          {kind: "comment_block", ref: ("dispatch://PUB-2/comment/" + $thread_id + "#b-b1")},
          {kind: "message_block", ref: ("dispatch://PUB-2/message/" + $message_id + "#b-b1")},
          {kind: "ask_block", ref: ("dispatch://PUB-2/ask/" + $question_id + "#b-b2")},
          {kind: "comment", ref: ("dispatch://PUB-2/comment/" + $thread_id)},
          {kind: "comment", ref: ("dispatch://PUB-2/comment/" + $block_reply_id)},
          {kind: "comment", ref: ("dispatch://PUB-1/comment/" + $citing_id)},
          {kind: "comment", ref: ("dispatch://PUB-1/comment/" + $public_holder_id)},
          {kind: "message", ref: ("dispatch://PUB-2/message/" + $message_id)},
          {kind: "message", ref: ("dispatch://PUB-1/message/" + $cited_msg_id)},
          {kind: "ask", ref: ("dispatch://PUB-2/ask/" + $question_id)},
          {kind: "ask", ref: ("dispatch://PUB-1/ask/" + $asked_id)},
          {kind: "component", ref: "dispatch://PUB/component/web"}
        ]
        + (if $held_id != "" then [{kind: "document", ref: "dispatch://PUB-1/artifact/held-md"}] else [] end)
      )
    }'
}

sample_manifest() {
  local stage=$1 mode=$2
  jq -n \
    --arg stage "$stage" \
    --arg mode "$mode" \
    --arg base_url "$base_url" \
    --arg head_url "$head_url" \
    --arg timeout_ms "$((call_seconds * 1000))" \
    --argjson readers "$(readers_json)" \
    --args \
    '{
      stage: $stage,
      mode: $mode,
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
  local stage=$1 mode=${2:-compare} manifest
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
pass

begin build
two_builds_build dispatch-references-two-builds "$head_sha"
pass

if [ -z "$sample_file" ]; then
  begin reset-database
  two_builds_reset_database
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
  compare_all "initial sample" initial
  pass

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
  "$(jq -n --arg c "# Handbook"$'\n\n'"The handbook cites dispatch://$pub1_key."$'\n' '{name:"handbook.md",content:$c}')") ||
  fail "the base build refused handbook.md"
handbook_id=$(printf '%s' "$handbook_json" | jq -r '.artifact.id // .id')
handbook_slug=$(printf '%s' "$handbook_json" | jq -r '.artifact.slug // .slug')
handbook_ref="dispatch://PUB/artifact/$handbook_slug"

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

plan_content=":::plan_task{#t1 serves=\"dispatch://$pub2_key/spec#b-r1\"}"$'\n'"Serves the first requirement."$'\n'":::"$'\n\n'":::plan_task{#t2 serves=\"dispatch://$pub2_key/spec#b-r2\"}"$'\n'"Serves the second requirement."$'\n'":::"$'\n\n'"The plan cites dispatch://$pub1_key."$'\n'
plan_id=$(call_alice POST "/api/v1/issues/$pub2_key/artifacts" \
  "$(jq -n --arg c "$plan_content" '{name:"plan.md",content:$c}')" | jq -r '.artifact.id') ||
  fail "the base build refused plan.md"

pub2_spec_id=$(sql_value "select id::text from artifacts where ref_key = 'PUB-2/spec'")
edit_removing "$pub2_spec_id" '[{"op":"retype","block":"r2","type":"callout"}]' 'retype r2' >/dev/null ||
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

call_alice POST "/api/v1/issues/$pub2_key/lenses" \
  "$(jq -n --arg on "dispatch://$pub2_key" '{kind:"pre-mortem",on:$on,visibility:"author"}')" >/dev/null ||
  fail "the base build refused the lens alice reserves on $pub2_key"

priv1_key=$(call_alice POST /api/v2/issues \
  "$(jq -n --arg s "The private spec cites dispatch://$pub2_key."$'\n' '{project:"PRIV",title:"A private issue",spec:$s,force:true}')" | json_field key) ||
  fail "the base build refused PRIV-1"
[ "$priv1_key" = PRIV-1 ] || fail "expected PRIV-1, got $priv1_key"
call_alice POST "/api/v1/issues/$priv1_key/comments" \
  "$(jq -n --arg b "A private comment citing dispatch://$pub2_key and dispatch://$pub1_key/artifact/notes-md." '{body:$b}')" >/dev/null ||
  fail "the base build refused private comment"

edit_removing "$pub2_spec_id" '[{"op":"delete","block":"r4"}]' 'remove r4' >/dev/null ||
  fail "the base build refused deleting r4"
call_alice PATCH "/api/v1/comments/$thread_id" \
  "$(jq -n --arg b "The first paragraph cites dispatch://$pub1_key." '{body:$b}')" >/dev/null ||
  fail "the base build refused editing thread comment"

grant_private_access PRIV

priv1_spec_id=$(sql_value "select id::text from artifacts where ref_key = 'PRIV-1/spec'")
note "seeded PUB-1, PUB-2, PUB-3, PRIV-1, 6 documents, comments, messages, asks, typed pointers and a lens on PUB-2 alice reserves"
pass

head_build_stage

begin initial-comparison
compare_all "initial fixture" initial
pass

target_url=$base_url

begin t2-link-added
call_alice POST "/api/v2/artifacts/$plan_id/edits" \
  "$(jq -n --arg m "An added paragraph cites $handbook_ref."$'\n' '{ops:[{op:"insert",after:"end",markdown:$m}],summary:"link-added plan"}')" >/dev/null ||
  fail "link-added: plan edit failed"
call_alice POST "/api/v2/artifacts/$notes_id/edits" \
  '{"ops":[{"op":"insert","after":"end","markdown":"An added paragraph cites dispatch://PUB-2/artifact/plan-md.\n"}],"summary":"link-added notes"}' >/dev/null ||
  fail "link-added: notes edit failed"
compare_all "t2/link-added"
pass

begin t2-link-removed
plan_added_block=$(find_block_id "$plan_id" "An added paragraph cites")
notes_added_block=$(find_block_id "$notes_id" "An added paragraph cites")
edit_removing "$plan_id" "$(jq -nc --arg b "$plan_added_block" '[{op:"delete",block:$b}]')" 'link-removed plan' >/dev/null ||
  fail "link-removed: plan edit failed"
edit_removing "$notes_id" "$(jq -nc --arg b "$notes_added_block" '[{op:"delete",block:$b}]')" 'link-removed notes' >/dev/null ||
  fail "link-removed: notes edit failed"
compare_all "t2/link-removed"
pass

begin t2-block-removed
edit_removing "$pub2_spec_id" '[{"op":"delete","block":"r3"}]' 'block-removed' >/dev/null ||
  fail "block-removed: spec edit failed"
compare_all "t2/block-removed"
pass

begin t2-block-restored
call_alice POST "/api/v2/artifacts/$pub2_spec_id/edits" \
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
edit_removing "$pub2_spec_id" '[{"op":"retype","block":"r1","type":"callout"}]' 'listed' >/dev/null ||
  fail "listed: retype r1 failed"
compare_all "t2/listed"
pass

begin t2-deleted
call_alice DELETE "/api/v1/comments/$citing_id" >/dev/null ||
  fail "deleted: delete citing comment failed"
compare_all "t2/deleted"
pass

kill -0 "$base_pid" 2>/dev/null || fail "the base build exited during the run"
kill -0 "$head_pid" 2>/dev/null || fail "this build exited during the run"
run_end
