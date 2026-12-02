#!/usr/bin/env bash
# The live proof that Dispatch's references reads answer, byte for byte, what the merge base's
# build answers, for every reader and every route form, while both builds serve one PostgreSQL.
# Two real `envoy-dispatch` binaries run against one PostgreSQL — the one built from the commit
# `--base-commit` names (for this issue, the branch's merge base with `main`), and the one built
# from this checkout — the way a rolling release serves both at once.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/dispatch-references-two-builds.sh --base-commit <rev>
#
# DATABASE_URL is required and must name a loopback host: the run empties its `public` schema and
# keeps the extensions it holds, so the base build migrates it from empty and this build migrates
# it forward, as a deployment's upgrade does. The database must already hold the `vector`
# extension, which Dispatch's migrations require. --base-commit is required and names the commit the
# base build is built from; its tree is taken with `git archive` into the run's own work directory,
# so the checkout is never touched. The ports are REFERENCES_TWO_BUILDS_BASE_PORT (19091),
# REFERENCES_TWO_BUILDS_HEAD_PORT (19092) and REFERENCES_TWO_BUILDS_ENVOY_PORT (19093), each
# refused when something already answers on it, so this proof holds no port in common with
# dispatch-two-builds.sh (19071-19073) or dispatch-search-two-builds.sh (19081-19083). Running
# them at once still takes a database each: each resets its own DATABASE_URL's `public` schema.
# The work directory, under TMPDIR, holds the base tree, both binaries and every process's log:
# removed when the run passes, kept and printed when it fails.
#
# This script shares scripts/e2e/lib/two-builds.sh with dispatch-two-builds.sh and
# dispatch-search-two-builds.sh, and takes --base-commit alone (lib/two-builds.sh's argument
# parser refuses any other flag, so --sample is left out).
#
# The fixture is written through the base build's API before this build starts: two projects, PUB
# (public) and PRIV (private, with its owner, access list and limited members written by SQL where
# no route writes them, matching api/references_base_answers_test.go), issues with documents
# (multiple blocks, mentions of other issues' documents and blocks, a typed pointer whose target
# is listed and one whose target is retyped so it is not, and blocks removed by a later version),
# comments, messages and asks that link in both directions, and a comment and a document block
# reserved for their author (`graph_nodes.visibility = 'author'` by SQL).
#
# Readers authenticated through the shared harness identity (`two_builds_identity`):
#   - alice@example.com       signed-in person; author of the writes and reserved nodes, PRIV owner
#   - bob@example.com         signed-in full member, not on PRIV's access list
#   - carol@example.com       signed-in full member, listed on PRIV's access list
#   - erin@example.com        signed-in limited member, listed on PRIV's access list
#   - frank@example.com       signed-in limited member, listed on no project
#   - shared-bearer           agent bearer token (`DISPATCH_AGENT_TOKEN`), proves no reader/author
#
# For every reader, both builds' HTTP status and raw response bytes are compared byte for byte
# (no field is dropped and no JSON key-order normalisation is needed unless noted) for:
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

# This proof's own ports. two_builds_setup reads this script's --base-commit and DATABASE_URL
# before it drops every DISPATCH_*, ENVOY_*, NATS_*, PGHOSTADDR, PGSERVICE and PGSERVICEFILE the
# shell inherited, and arms the teardown, whose last line carries the label given here.
base_port=${REFERENCES_TWO_BUILDS_BASE_PORT:-19091}
head_port=${REFERENCES_TWO_BUILDS_HEAD_PORT:-19092}
envoy_port=${REFERENCES_TWO_BUILDS_ENVOY_PORT:-19093}
call_seconds=30
two_builds_setup 'dispatch references two builds e2e' "$@"

# This proof's own prerequisite check, run after two_builds_prerequisites' shared checks.
references_prerequisites() {
  local tool
  for tool in jq; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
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

# sign_in_as NAME EMAIL signs EMAIL in on $target_url and keeps their cookie jar at
# $work/cookies-NAME, so multiple signed-in readers can read against either build at once.
sign_in_as() {
  local name=$1 email=$2
  sign_in "$email" || fail "could not sign $email in on $target_url"
  cp "$work/person-cookies" "$work/cookies-$name"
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

# reserve_node KIND ID SUPERTAG LOGIN marks a node author-only in graph_nodes, matching
# baseAnswerFixture.reserve in packages/envoy/internal/dispatch/api/references_base_answers_test.go.
reserve_node() {
  local kind=$1 id=$2 supertag=$3 login=$4
  psql "$database_url" -X -q -v ON_ERROR_STOP=1 \
    -v kind="$kind" -v id="$id" -v supertag="$supertag" -v login="$login" <<'SQL' >/dev/null ||
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
values (:'kind', :'id', :'supertag', 'author', 'live', now(), jsonb_build_object('kind', 'user', 'id', (:'login')::text), 0)
on conflict (kind, id) do update set visibility = excluded.visibility, made_by = excluded.made_by;
SQL
    fail "could not reserve $kind $id for $login"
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

# compare_all STAGE [MODE] [SNAPSHOT_FILE] compares every reader and every route form between
# $base_url and $head_url, byte for byte on status and body.
# MODE is one of:
#   compare          compare base vs head
#   initial          compare base vs head, assert non-vacuity, and save snapshot to SNAPSHOT_FILE
#   check-unchanged  compare base vs head AND assert both equal SNAPSHOT_FILE
compare_all() {
  local stage=$1 mode=${2:-compare} snapshot=${3:-} since_seq manifest
  since_seq=$(sql_value "select coalesce((select min(source_seq) from graph_edges where source_seq is not null), 0)")

  manifest=$(mktemp "$work/manifest.XXXXXX.json")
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
    --arg work "$work" \
    '{
      stage: $stage,
      mode: $mode,
      snapshot: $snapshot,
      baseUrl: $base_url,
      headUrl: $head_url,
      sinceSeq: $since_seq,
      timeoutMs: ($timeout_ms | tonumber),
      readers: [
        {name: "alice@example.com (author, PRIV owner)", kind: "cookie", jar: ($work + "/cookies-alice")},
        {name: "bob@example.com (full member, not on PRIV)", kind: "cookie", jar: ($work + "/cookies-bob")},
        {name: "carol@example.com (full member, listed on PRIV)", kind: "cookie", jar: ($work + "/cookies-carol")},
        {name: "erin@example.com (limited member, listed on PRIV)", kind: "cookie", jar: ($work + "/cookies-erin")},
        {name: "frank@example.com (limited member, unlisted)", kind: "cookie", jar: ($work + "/cookies-frank")},
        {name: "shared-bearer (agent token, no reader)", kind: "bearer"}
      ],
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
    }' > "$manifest"

  # Run all comparisons in one Bun process over loopback HTTP. The agent bearer passes through
  # environment (never argv).
  local out rc=0
  out=$(COMPARE_MANIFEST="$manifest" COMPARE_AGENT_TOKEN="$agent_token" bun -e '
    import { readFileSync, writeFileSync } from "node:fs";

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

    const requests = [];
    for (const key of cfg.issues) {
      requests.push({
        route: "GET /api/v1/issues/{key}/references",
        form: `${key} versions absent`,
        path: `/api/v1/issues/${key}/references`,
      });
      requests.push({
        route: "GET /api/v1/issues/{key}/references",
        form: `${key} versions=latest`,
        path: `/api/v1/issues/${key}/references?versions=latest`,
      });
      for (const rel of ["links", "linked_from", "members"]) {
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
        requests.push({
          route: "GET /api/v2/references",
          form: `${dir}=${node.ref} (${node.kind})`,
          path: `/api/v2/references?${dir}=${encRef}`,
        });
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

    const before = cfg.mode === "check-unchanged"
      ? JSON.parse(readFileSync(cfg.snapshot, "utf8"))
      : null;
    const saved = cfg.mode === "initial" ? {} : null;

    // Build work list in deterministic order so the first mismatch reported is deterministic.
    const work = [];
    for (const reader of readers) {
      for (const req of requests) {
        work.push({ reader, req });
      }
    }

    const concurrency = 8;
    const results = new Array(work.length);
    let cursor = 0;

    async function worker() {
      while (true) {
        const idx = cursor++;
        if (idx >= work.length) return;
        const { reader, req } = work[idx];
        const [baseRes, headRes] = await Promise.all([
          fetchOne(cfg.baseUrl + req.path, reader.headers),
          fetchOne(cfg.headUrl + req.path, reader.headers),
        ]);
        results[idx] = { baseRes, headRes };
      }
    }

    await Promise.all(Array.from({ length: concurrency }, () => worker()));

    const nonVacuous = {
      pub2Links: 0,
      pub2LinkedFrom: 0,
      pub2Members: 0,
      alicePub2In: -1,
      bobPub2In: -1,
      notesOutgoing: 0,
      notesReferencedBy: 0,
    };

    for (let i = 0; i < work.length; i++) {
      const { reader, req } = work[i];
      const { baseRes, headRes } = results[i];
      const key = `${reader.name}\t${req.route}\t${req.form}`;

      if (baseRes.status >= 500 || headRes.status >= 500) {
        console.error(
          `stage=${cfg.stage} reader="${reader.name}" route="${req.route}" form="${req.form}": ` +
          `5xx answer (base=${baseRes.status} head=${headRes.status})\n` +
          `base: ${baseRes.body.slice(0, 300)}\nhead: ${headRes.body.slice(0, 300)}`
        );
        process.exit(1);
      }
      if (baseRes.status !== headRes.status) {
        console.error(
          `stage=${cfg.stage} reader="${reader.name}" route="${req.route}" form="${req.form}": ` +
          `status differs (base=${baseRes.status} head=${headRes.status})\n` +
          firstDiff("base", baseRes.body, "head", headRes.body)
        );
        process.exit(1);
      }
      if (baseRes.body !== headRes.body) {
        console.error(
          `stage=${cfg.stage} reader="${reader.name}" route="${req.route}" form="${req.form}": ` +
          `base and head answers differ (status=${baseRes.status})\n` +
          firstDiff("base", baseRes.body, "head", headRes.body)
        );
        process.exit(1);
      }

      if (before !== null) {
        const prev = before[key];
        if (!prev) {
          console.error(`stage=${cfg.stage}: missing baseline snapshot for ${key}`);
          process.exit(1);
        }
        if (baseRes.status !== prev.base.status || baseRes.body !== prev.base.body) {
          console.error(
            `stage=${cfg.stage} reader="${reader.name}" route="${req.route}" form="${req.form}": ` +
            `base answer changed after planting reserved links (before=${prev.base.status} after=${baseRes.status})\n` +
            firstDiff("before", prev.base.body, "after", baseRes.body)
          );
          process.exit(1);
        }
        if (headRes.status !== prev.head.status || headRes.body !== prev.head.body) {
          console.error(
            `stage=${cfg.stage} reader="${reader.name}" route="${req.route}" form="${req.form}": ` +
            `head answer changed after planting reserved links (before=${prev.head.status} after=${headRes.status})\n` +
            firstDiff("before", prev.head.body, "after", headRes.body)
          );
          process.exit(1);
        }
      }

      if (saved !== null) {
        saved[key] = { base: baseRes, head: headRes };
        if (reader.name.startsWith("alice@example.com")) {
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
        if (reader.name.startsWith("bob@example.com")) {
          if (req.route === "GET /api/v1/references" && req.form === "to=dispatch://PUB-2 (issue)") {
            nonVacuous.bobPub2In = (JSON.parse(headRes.body).edges ?? []).length;
          }
        }
      }
    }

    if (saved !== null) {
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
      writeFileSync(cfg.snapshot, JSON.stringify(saved));
    }

    console.log(
      `${cfg.stage}: ${work.length} comparisons matched byte for byte ` +
      `(${readers.length} readers x ${requests.length} forms, since/after=${cfg.sinceSeq})`
    );
  ' 2>&1) || rc=$?
  rm -f "$manifest"
  if [ "$rc" -ne 0 ]; then
    fail "$out"
  fi
  note "$out"
}

begin prerequisites
two_builds_prerequisites \
  "--base-commit is required: it names the commit the base build is built from (the branch's merge base with main)" \
  references_prerequisites
pass

begin build
two_builds_build dispatch-references-two-builds
pass

begin reset-database
two_builds_reset_database
pass

begin fake-envoy
two_builds_fake_envoy
pass

two_builds_identity

begin base-build
# Hold document settlement at 1h (matching api/references_base_answers_test.go's settle: time.Hour)
# so no background settlement writes a new version or re-indexes blocks mid-comparison.
start_server base "$work/bin/dispatch-base" "$base_port" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_SETTLE_DELAY=1h
await_start base "$base_pid" 120 "the base build to answer /healthz" \
  curl -fsS --max-time 2 "$base_url/healthz"
note "the base build serves $base_url on the schema it migrated"
pass

begin seed
# Everything in the initial fixture is written through the base build's API (plus the SQL rows
# for private project access and author-reserved nodes that no route writes).
target_url=$base_url

sign_in_as alice alice@example.com
sign_in_as bob bob@example.com
sign_in_as carol carol@example.com
sign_in_as erin erin@example.com
sign_in_as frank frank@example.com
sign_in_as other-author other-author@example.com
note "readers: alice@example.com (author, PRIV owner); bob@example.com (full member, not on PRIV); carol@example.com (full member, listed on PRIV); erin@example.com (limited member, listed on PRIV); frank@example.com (limited member, unlisted); shared-bearer (agent token, no reader)"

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

# Private project ownership, visibility, access list and limited members by SQL, matching
# baseAnswerFixture.grantAccess in packages/envoy/internal/dispatch/api/references_base_answers_test.go.
sql_exec "
  update projects set owner = 'alice@example.com', visibility = 'private' where key = 'PRIV';
  insert into project_access (project_key, principal_kind, principal, added_by)
  values
    ('PRIV', 'person', 'carol@example.com', '{\"kind\":\"user\",\"id\":\"alice@example.com\"}'::jsonb),
    ('PRIV', 'person', 'erin@example.com', '{\"kind\":\"user\",\"id\":\"alice@example.com\"}'::jsonb)
  on conflict do nothing;
  update people set member_kind = 'restricted'
  where email in ('erin@example.com', 'frank@example.com');
"

pub2_spec_id=$(sql_value "select id::text from artifacts where ref_key = 'PUB-2/spec'")
priv1_spec_id=$(sql_value "select id::text from artifacts where ref_key = 'PRIV-1/spec'")
note "seeded PUB-1, PUB-2, PUB-3, PRIV-1, 6 documents, comments, messages, asks, typed pointers and 2 author-reserved nodes"
pass

begin head-build
start_server head "$work/bin/dispatch-head" "$head_port" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_SETTLE_DELAY=1h
await_start head "$head_pid" 120 "this build to answer /healthz" \
  curl -fsS --max-time 2 "$head_url/healthz"
kill -0 "$base_pid" 2>/dev/null || fail "the base build exited when this build migrated the schema"
note "this build serves $head_url on the schema it migrated forward, beside the base build"
pass

begin initial-comparison
before_planted="$work/before-planted.json"
compare_all "initial fixture" initial "$before_planted"
pass

begin planted-reserved
# Plant four links to PUB-2 from nodes reserved for other-author@example.com (comment, document,
# document block of PUB-1/notes-md, comment block of public_holder), stamped at max(events.id) so
# since/after reads see them too. None of the six compared readers may read them.
author_before_base=$(count_incoming_edges "$base_url" "$work/cookies-other-author" "dispatch://PUB-2")
author_before_head=$(count_incoming_edges "$head_url" "$work/cookies-other-author" "dispatch://PUB-2")
[ "$author_before_base" = "$author_before_head" ] ||
  fail "other-author@example.com edge count into PUB-2 disagreed before planting: base=$author_before_base head=$author_before_head"

through_seq=$(sql_value "select coalesce(max(id), 0) from events")
planted_comment_id=$(sql_value "insert into comments (issue_key, author, body) values ('PUB-1', '{\"kind\":\"user\",\"id\":\"other-author@example.com\"}'::jsonb, 'A planted reserved comment.') returning id::text")
reserve_node comment "$planted_comment_id" comment other-author@example.com
sql_exec "insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values ('comment', '$planted_comment_id', 'issue', 'PUB-2', $through_seq)"

planted_doc_id=$(sql_value "insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ('PUB-1', 'PUB', 'planted-hidden', 'planted-hidden', 'doc', '{\"kind\":\"user\",\"id\":\"other-author@example.com\"}'::jsonb) returning id::text")
planted_doc_ref=$(sql_value "select ref_key from artifacts where id = '$planted_doc_id'::uuid")
reserve_node artifact "$planted_doc_ref" artifact other-author@example.com
sql_exec "insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values ('artifact', '$planted_doc_id', 'issue', 'PUB-2', $through_seq)"

planted_block_node="PUB-1/notes-md#planted-hidden"
sql_exec "insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values ('$notes_id'::uuid, 'planted-hidden', '$planted_block_node', 'paragraph', '', 'A planted reserved block.', 1, now())"
reserve_node block "$planted_block_node" paragraph other-author@example.com
sql_exec "insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, source_seq) values ('$notes_id'::uuid, 'planted-hidden', '$planted_block_node', 'issue', 'PUB-2', 'mentions', 1, $through_seq)"

planted_cblock_node="comment/$public_holder_id#planted-hidden"
sql_exec "insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at) values ('$public_holder_id'::uuid, 'planted-hidden', '$planted_cblock_node', 1000, 'paragraph', 'sha', 'A planted reserved comment block.', now(), 1, now())"
reserve_node comment_block "$planted_cblock_node" paragraph other-author@example.com
sql_exec "insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, source_seq) values ('$public_holder_id'::uuid, 'planted-hidden', '$planted_cblock_node', 'issue', 'PUB-2', 'mentions', $through_seq)"

# Control: other-author@example.com must see all four planted links on both builds.
author_after_base=$(count_incoming_edges "$base_url" "$work/cookies-other-author" "dispatch://PUB-2")
author_after_head=$(count_incoming_edges "$head_url" "$work/cookies-other-author" "dispatch://PUB-2")
expected_author=$((author_before_base + 4))
[ "$author_after_base" = "$expected_author" ] && [ "$author_after_head" = "$expected_author" ] ||
  fail "non-vacuity control failed: other-author@example.com sees base=$author_after_base head=$author_after_head edges into PUB-2, want $expected_author"
note "control: other-author@example.com sees $author_after_base (+4) incoming edges on PUB-2 on both builds"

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
