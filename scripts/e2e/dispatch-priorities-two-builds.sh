#!/usr/bin/env bash
# Compare four priorities reads on two real Dispatch builds serving the same PostgreSQL.
# The base build writes the fixture; then the head build starts, migrates the database and backfills membership.
# Both builds then read after each write, including writes the base build makes during overlap.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/dispatch-priorities-two-builds.sh --base-commit <rev> --fixture small
#
# Use a disposable loopback database with vector installed. small and corpus empty its public
# schema; existing leaves the schema in place and requires --copy-record <copy.json> from a
# fresh loadgen copy at multiple 1. All three write to the database. --head-tree <dir> builds
# the head from an archive for the negative control without changing the checkout.
# Each run has its own database. The ports are PRIORITIES_TWO_BUILDS_BASE_PORT (19091),
# PRIORITIES_TWO_BUILDS_HEAD_PORT (19092) and PRIORITIES_TWO_BUILDS_ENVOY_PORT (19093).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

# begin labels the next case and pass records that it held.
begin() { check=$1; echo "== $check"; }
pass() { echo "ok $check"; }
note() { echo "   $*"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/two-builds.sh
. "$root/scripts/e2e/lib/two-builds.sh"

base_port=${PRIORITIES_TWO_BUILDS_BASE_PORT:-19091}
head_port=${PRIORITIES_TWO_BUILDS_HEAD_PORT:-19092}
envoy_port=${PRIORITIES_TWO_BUILDS_ENVOY_PORT:-19093}
fixture=''
copy_record=''
head_tree=''
base_args=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --fixture|--copy-record|--head-tree|--base-commit)
      [ "$#" -ge 2 ] && [ -n "$2" ] || fail "$1 requires a value"
      case "$1" in
        --fixture) fixture=$2 ;;
        --copy-record) copy_record=$2 ;;
        --head-tree) head_tree=$2 ;;
        --base-commit) base_args+=("$1" "$2") ;;
      esac
      shift 2 ;;
    --base-commit=*) base_args+=("$1"); shift ;;
    *) fail "unknown argument '$1': use --base-commit <rev> --fixture small|corpus|existing [--copy-record <copy.json>] [--head-tree <dir>]" ;;
  esac
done
two_builds_setup 'dispatch priorities two builds e2e' "${base_args[@]}"

# db runs this proof's SQL on the database admitted by the shared harness.
db() { psql_env database_url -X -qAt -v ON_ERROR_STOP=1 "$@"; }

# check_fixture validates the run's inputs, and for existing checks the copy's census before
# the hold, either server's migrations or any API write can change the database.
check_fixture() {
  local census actual
  case "$fixture" in
    small|corpus) [ -z "$copy_record" ] || fail "--copy-record is only for --fixture existing" ;;
    existing)
      [ -f "$copy_record" ] || fail "--fixture existing requires --copy-record <copy.json>"
      # The copy record (copy.json) counts copied issues apart from the two probe projects.
      # shellcheck disable=SC2016
      census=$(bun -e '
        const r = await Bun.file(process.argv[1]).json();
        if (r.schema !== 1 || r.multiple !== 1) throw Error("expected a schema 1 copy at multiple 1");
        const projects = r.probe.projects;
        if (projects.length !== 2 || new Set(projects).size !== 2 ||
            !projects.every(key => typeof key === "string" && /^[A-Z][A-Z0-9]*$/.test(key))) {
          throw Error("expected two distinct probe projects");
        }
        const count = (rows, field) => {
          if (rows.length !== 1 || !Number.isSafeInteger(rows[0][field]) || rows[0][field] <= 0) {
            throw Error("missing or invalid issues count");
          }
          return rows[0][field];
        };
        console.log([
          ...projects, count(r.kinds.filter(row => row.kind === "issues"), "copy"),
          ...projects.map(key => count(r.probe.counts.filter(row => row.kind === "issues" && row.project === key), "count")),
        ].join(" "));
      ' "$copy_record") || fail "invalid copy record"
      local probe_a probe_b copied count_a count_b
      read -r probe_a probe_b copied count_a count_b <<<"$census"
      actual=$(db -F ' ' -v probe_a="$probe_a" -v probe_b="$probe_b" <<'SQL'
select count(*) filter (where project_key not in (:'probe_a', :'probe_b')),
       count(*) filter (where project_key = :'probe_a'),
       count(*) filter (where project_key = :'probe_b')
from public.issues;
SQL
      ) || fail "could not count the copy's issues"
      [ "$actual" = "$copied $count_a $count_b" ] ||
        fail "copy issue counts (copied, $probe_a, $probe_b): database has $actual; record has $copied $count_a $count_b"
      note "copy at multiple 1: $copied copied issues, plus $count_a in $probe_a and $count_b in $probe_b"
      ;;
    *) fail "--fixture must be small, corpus or existing" ;;
  esac
  [ -z "$head_tree" ] || [ -f "$head_tree/packages/envoy/go.mod" ] ||
    fail "--head-tree must name a tree containing packages/envoy/go.mod"
}

# patch_issue writes one field on an issue; the caller supplies its JSON value.
patch_issue() {
  call_person PATCH "/api/v1/issues/$1" "{\"$2\":$3}" >/dev/null || fail "could not change $2 on $1"
}

# create_issue writes an issue with optional field/value pairs and prints the assigned key.
create_issue() {
  local project=$1 title=$2 extra=''
  shift 2
  while [ "$#" -gt 0 ]; do
    extra+=",\"$1\":$2"
    shift 2
  done
  call_person POST /api/v1/issues "{\"project\":\"$project\",\"title\":\"$title\",\"force\":true$extra}" | json_field key
}

# seed_issue makes an issue on the base build. The separate status write records how it moved.
seed_issue() {
  local project=$1 title=$2 status=$3 parent=${4:-} priority=${5:-} key
  local -a extra=()
  [ -z "$parent" ] || extra+=(parent "\"$parent\"")
  [ -z "$priority" ] || extra+=(advances "[\"$priority\"]")
  key=$(create_issue "$project" "$title" "${extra[@]}") ||
    fail "could not seed $title"
  [ -z "$status" ] || patch_issue "$key" status "\"$status\""
  printf '%s\n' "$key"
}

# seed_project makes a project under the signed-in person, its default assignee.
seed_project() {
  call_person POST /api/v1/projects "{\"key\":\"$1\",\"name\":\"$1\"}" >/dev/null || fail "could not seed project $1"
}

# seed_small mirrors seedSmallPriorityWriteFixture, including the old close's age adjustment.
seed_small() {
  local id compiler child old independent parent depth
  seed_project CORE
  seed_project SIDE
  for id in compiler delivery editor runner storage retired; do
    call_person POST /api/v1/priorities "{\"id\":\"$id\",\"title\":\"$id\",\"description\":\"# Why\\n\\nWork for $id.\"}" >/dev/null ||
      fail "could not seed priority $id"
  done
  compiler=$(seed_issue CORE 'Compiler root' in_progress '' compiler)
  child=$(seed_issue CORE 'Compiler child' todo "$compiler" compiler)
  seed_issue CORE 'Compiler next step' in_progress "$child" >/dev/null
  seed_issue CORE 'Compiler finished recently' done "$compiler" >/dev/null
  seed_issue SIDE 'Delivery root' testing '' delivery >/dev/null
  seed_issue SIDE 'Editor root' retro '' editor >/dev/null
  seed_issue CORE 'Runner root' icebox '' runner >/dev/null
  seed_issue CORE 'Storage root' backlog '' storage >/dev/null
  seed_issue CORE 'Retired root' in_progress '' retired >/dev/null
  seed_issue CORE 'Compiler in review' needs_review "$compiler" >/dev/null
  old=$(seed_issue CORE 'Compiler finished long ago' done "$compiler")
  db -v issue="$old" <<'SQL' || fail "could not age the old close"
begin;
update issues set created_at = now() - interval '9 days', updated_at = now() - interval '9 days',
  closed_at = now() - interval '9 days', last_event_at = now() - interval '9 days'
where key = :'issue';
update events set created_at = now() - interval '9 days' where issue_key = :'issue';
commit;
SQL
  call_person POST "/api/v1/issues/$child/claim" '{}' >/dev/null || fail "could not seed the claim"
  call_person POST "/api/v1/issues/$child/asks" '{"question":"Which compiler?"}' >/dev/null || fail "could not seed the ask"
  call_person DELETE /api/v1/priorities/retired >/dev/null || fail "could not retire the fixture priority"
  seed_issue CORE 'Unplaced in-flight leaf' in_progress >/dev/null
  independent=$(seed_issue CORE 'Unplaced subtree root' triage)
  seed_issue CORE 'Unplaced subtree child' todo "$independent" >/dev/null
  parent=$(seed_issue CORE 'Depth boundary root' todo)
  for ((depth = 1; depth <= 32; depth++)); do
    parent=$(seed_issue CORE "Depth boundary issue $depth" '' "$parent")
  done
}

# seed_corpus gives the corpus SQL the same ordered projects as seedPrioritiesReadCorpus.
seed_corpus() {
  local project projects=''
  for project in PRD{A..W}; do
    seed_project "$project"
    [ "$(seed_issue "$project" "The first issue of $project" '')" = "$project-1" ] ||
      fail "could not seed the first issue of $project"
    projects+="${projects:+,}$project"
  done
  seed_project PRDX
  seed_project PRDY
  db -v projects="$projects" -f - \
    -f "$root/packages/envoy/internal/dispatch/api/testdata/priorities-read-corpus.sql" >/dev/null <<'SQL' ||
select set_config('priorities_read_corpus.projects', :'projects', false),
       set_config('priorities_read_corpus.multiple', '1', false);
SQL
    fail "could not write the corpus SQL"
  [ "$(db -c 'select count(*) from issues')" = 15771 ] || fail "the corpus does not hold 15771 issues"
}

# member_terms walks upwards from base issue rows and takes the latest stated relation of each
# pair. Both the count oracle and the target picker work before or after the head migration.
member_terms() {
  cat <<'SQL'
with recursive live as (
  select id from priority_nodes where kind = 'priority' and state = 'live'
), latest as (
  select from_id, to_id, asserted,
         row_number() over (partition by from_id, to_id order by seq desc) as revision
  from priority_tuples
  where from_kind = 'issue' and kind = 'advances' and to_kind = 'priority'
), ancestors(issue, ancestor, parent, depth) as (
  select key, key, parent_key, 0 from issues
  union all
  select a.issue, i.key, i.parent_key, a.depth + 1
  from ancestors a join issues i on i.key = a.parent where a.depth < 32
), members as (
  select a.issue, t.to_id as priority, bool_or(a.depth = 0) as own, bool_or(a.depth > 0) as carried
  from ancestors a join latest t on t.from_id = a.ancestor and t.revision = 1 and t.asserted
  join live on live.id = t.to_id
  group by a.issue, t.to_id
)
SQL
}

# expected_counts counts work and faults independently of both HTTP reads and of the projection.
expected_counts() {
  { member_terms; cat <<'SQL'
, scoped_issues as (
  select key, project_key, status, closed_at, claimed_by from issues
  where :'project' = '' or project_key = :'project'
), statuses(status) as (
  values ('triage'), ('icebox'), ('backlog'), ('todo'), ('in_progress'),
         ('testing'), ('needs_review'), ('retro'), ('done')
), open_asks as (
  select issue_key, count(*) as n from asks where state = 'open' group by issue_key
), work_by_status as (
  select m.priority, i.status, count(*) as n from members m join scoped_issues i on i.key = m.issue
  where i.closed_at is null group by m.priority, i.status
), work_totals as (
  select m.priority,
         count(*) filter (where i.closed_at is null and i.claimed_by is not null) as claimed,
         sum(a.n) filter (where i.closed_at is null) as open_asks,
         count(*) filter (where i.closed_at >= now() - interval '7 days') as closed
  from members m join scoped_issues i on i.key = m.issue left join open_asks a on a.issue_key = i.key
  group by m.priority
), work as (
  select l.id, jsonb_build_object(
    'by_status', (select jsonb_object_agg(s.status, coalesce(c.n, 0)) from statuses s
                 left join work_by_status c on c.priority = l.id and c.status = s.status),
    'claimed', coalesce(t.claimed, 0), 'open_asks', coalesce(t.open_asks, 0),
    'closed_last_7_days', coalesce(t.closed, 0)) as counts
  from live l left join work_totals t on t.priority = l.id
), unplaced as (
  select i.project_key, count(*) as n from scoped_issues i
  where i.closed_at is null and i.status in ('in_progress', 'testing', 'needs_review', 'retro')
    and not exists (select from members m where m.issue = i.key)
  group by i.project_key
), parked as (
  select m.issue, m.priority from members m join scoped_issues i on i.key = m.issue
  where m.own and not m.carried and i.closed_at is null and i.status in ('icebox', 'backlog')
)
select jsonb_build_object(
  'work', coalesce((select jsonb_object_agg(id, counts) from work), '{}'),
  'unplaced', jsonb_build_object('count', (select coalesce(sum(n), 0) from unplaced),
    'by_project', (select coalesce(jsonb_object_agg(project_key, n), '{}') from unplaced)),
  'parked', jsonb_build_object('count', (select count(distinct issue) from parked),
    'by_priority', (select coalesce(jsonb_object_agg(priority, n), '{}')
      from (select priority, count(*) as n from parked group by priority) by_priority)));
SQL
  } | db -v project="$1"
}

# pick_targets mirrors pickPriorityWriteTargets (priority_read_writes_test.go): public issues,
# the largest live priority, and a move that adds membership without a cycle or a chain over
# 32 links. Reversible cases keep one target.
pick_targets() {
  # shellcheck disable=SC2016
  { member_terms; cat <<'SQL'
, memberships as (
  select issue, array_agg(priority) as priorities from members group by issue
)
select jsonb_build_object(
  'projects', (select jsonb_agg(key order by key collate "C") from projects where visibility = 'public'),
  'priorities', (select jsonb_agg(id order by id collate "C") from live),
  'issues', (select jsonb_agg(row_to_json(i) order by i.key collate "C") from (
    select key, project_key as project, number, parent_key as parent, status,
           closed_at is not null as closed, claimed_by is not null as claimed,
           coalesce(m.priorities, '{}') as priorities
    from issues left join memberships m on m.issue = issues.key
  ) i));
SQL
  } | db | bun -e '
    const { projects, priorities, issues } = await Bun.stdin.json();
    const byKey = new Map(issues.map(i => [i.key, i]));
    const publicProjects = new Set(projects);
    const numbers = new Map(projects.map(project => [project, new Set()]));
    const size = new Map(priorities.map(id => [id, 0]));
    const openPublic = i => !i.closed && publicProjects.has(i.project);
    let chain = null, chainDepth = 0;
    for (const i of issues) { i.height = i.descendants = 0; }
    for (const i of issues) {
      numbers.get(i.project)?.add(i.number);
      for (const id of i.priorities) size.set(id, size.get(id) + 1);
      let above = i, depth = 0;
      while (above.parent !== null) {
        above = byKey.get(above.parent);
        if (!above || ++depth > 32) throw Error("broken or over-deep fixture ancestry");
        ++above.descendants;
        above.height = Math.max(above.height, depth);
      }
      i.depth = depth;
      if (openPublic(above) && above.priorities.length < priorities.length && depth > chainDepth) {
        chain = above;
        chainDepth = depth;
      }
    }
    const priority = priorities.reduce((best, id) => size.get(id) > (size.get(best) ?? 0) ? id : best, null);
    const member = issues.reduce((best, i) => openPublic(i) && i.priorities.length &&
      i.status === "in_progress" && !i.claimed && i.depth < 32 &&
      (!best || i.descendants < best.descendants) ? i : best, null);
    if (!member) throw Error("fixture has no open unclaimed member in progress");
    const unplaced = issues.find(i => openPublic(i) && i !== chain && !i.priorities.length && !i.descendants &&
      ["in_progress", "testing", "needs_review", "retro"].includes(i.status));
    const subtree = issues.reduce((best, i) => openPublic(i) && i !== chain && !i.priorities.length &&
      i.descendants > (best?.descendants ?? 0) ? i : best, null);
    let projectMove, otherProject;
    for (const i of issues) {
      if (!openPublic(i) || i === member || !i.priorities.length) continue;
      otherProject = projects.find(p => p !== i.project && p !== member.project && !numbers.get(p).has(i.number));
      if (otherProject) { projectMove = i; break; }
    }
    // parent-set adds a leaf before parent-moved runs; account for its link in the height.
    for (let p = member, links = 1; p; p = byKey.get(p.parent), ++links) {
      p.height = Math.max(p.height, links);
    }
    let moving, newParent;
    for (const i of issues) {
      if (!openPublic(i) || i === chain || i.descendants <= (moving?.descendants ?? 0) || !i.priorities.includes(priority)) continue;
      const below = issues.find(p => {
        if (p === i || p === unplaced || !publicProjects.has(p.project) || p.depth + 1 + i.height > 32 ||
            !p.priorities.some(id => !i.priorities.includes(id))) return false;
        for (let a = byKey.get(p.parent); a; a = byKey.get(a.parent)) if (a === i) return false;
        return true;
      });
      if (below) { moving = i; newParent = below; }
    }
    const targets = { unplaced: unplaced?.key, member: member.key, moving: moving?.key, newParent: newParent?.key,
      subtree: subtree?.key, project: member.project, projectMove: projectMove?.key, otherProject, priority };
    for (const [role, value] of Object.entries(targets)) if (!value) throw Error("fixture has no target for " + role);
    if (process.argv[1] === "small" && chainDepth !== 32) throw Error("expected a 32-link chain");
    console.log(Object.values(targets).join(" "));
    if (chain) {
      const extra = priorities.find(id => !chain.priorities.includes(id));
      console.log(chain.key + " " + JSON.stringify([...chain.priorities, extra].sort()));
    }
  ' "$fixture"
}

# compare_counts checks every counter in a response, with the fields specific to each form.
compare_counts() {
  # shellcheck disable=SC2016
  bun -e '
    import { isDeepStrictEqual } from "node:util";
    const [path, expected, version, form] = process.argv.slice(1);
    const [got, want] = await Promise.all([Bun.file(path).json(), Bun.file(expected).json()]);
    const equal = (field, actual, expected) => {
      if (!isDeepStrictEqual(actual, expected)) throw Error(`${field}: got ${JSON.stringify(actual)}, want ${JSON.stringify(expected)}`);
    };
    const count = Object.keys(want.work).length;
    equal("unplaced count", got.work_under_no_priority.count, want.unplaced.count);
    equal("parked count", got.priority_work_parked.count, want.parked.count);
    if (version === "v2") equal("v2 total", got.total, count);
    if (form === "full") {
      equal("unplaced by project", got.work_under_no_priority.by_project, want.unplaced.by_project);
      equal("parked by priority", got.priority_work_parked.by_priority, want.parked.by_priority);
      const rows = version === "v2" ? got.items : got.priorities;
      equal("priority rows", rows.length, version === "v2" ? Math.min(count, 200) : count);
      equal("distinct priorities", new Set(rows.map(row => row.id)).size, rows.length);
      for (const { id, work: { newest_event_at, ...counts } } of rows) equal(id, counts, want.work[id]);
    }
  ' "$1" "$work/counts.json" "$2" "$3"
}

# compare_read keeps the exact bytes, including trailing newlines, then checks the counts of the
# one answer both builds gave against the oracle run for the current scope.
compare_read() {
  local version=$1 form=$2 path=$3 side url
  for side in base head; do
    url=${side}_url
    target_url=${!url} call_person GET "$path" >"$work/$side.json" || fail "$side GET $path failed"
  done
  if ! cmp -s "$work/base.json" "$work/head.json"; then
    cmp "$work/base.json" "$work/head.json" >&2 || :
    compare_counts "$work/head.json" "$version" "$form" >&2 || :
    fail "GET $path bytes differ between base and head"
  fi
  compare_counts "$work/head.json" "$version" "$form" || fail "GET $path counts differ from the base tables"
}

# compare_reads holds the four unfiltered forms. Only the SQL project move also needs a scoped
# read: it moves a member between project totals without changing its deployment-wide total.
compare_reads() {
  local version form path moved_to=${1:-}
  expected_counts '' >"$work/counts.json" || fail "could not count the base tables"
  while read -r version form path; do
    compare_read "$version" "$form" "$path"
  done <<'PATHS'
v1 full /api/v1/priorities
v1 summary /api/v1/priorities?summary=true
v2 full /api/v2/priorities?limit=200&include=fault_issues
v2 summary /api/v2/priorities?limit=0
PATHS
  note "all four reads match byte for byte and their counts match the base tables"
  if [ -n "$moved_to" ]; then
    expected_counts "$moved_to" >"$work/counts.json" || fail "could not count the base tables for $moved_to"
    compare_read v1 full "/api/v1/priorities?project=$moved_to"
    note "both builds count the moved member in $moved_to"
  fi
  pass
}

begin prerequisites
two_builds_prerequisites "--base-commit must name the pull request's merge base" check_fixture
pass

begin build
two_builds_build dispatch-priorities-two-builds "$head_tree"
pass

if [ "$fixture" = existing ]; then
  begin hold-copy-times
  db -c "update issues set closed_at = now() - interval '7 days 12 hours'
         where closed_at between now() - interval '7 days 12 hours' and now() - interval '6 days 12 hours'" ||
    fail "could not hold closed times away from the seven-day edge"
else
  begin reset-database
  two_builds_reset_database
fi
pass

begin fake-envoy
two_builds_fake_envoy
pass
two_builds_identity

begin base-build
start_server base "$work/bin/dispatch-base" "$base_port"
await_start base "$base_pid" 120 "the base build to answer /healthz" curl -fsS --max-time 2 "$base_url/healthz"
pass

begin seed
target_url=$base_url
owner=priorities-owner@example.com
sign_in "$owner" || fail "the base build did not sign in the fixture writer"
case "$fixture" in
  small) seed_small ;;
  corpus) seed_corpus ;;
esac
pick_targets >"$work/targets" || fail "could not select writes for $fixture"
{
  read -r unplaced member moving new_parent subtree project project_move other_project priority
  if [ "$fixture" = small ]; then
    read -r chain_root chain_advances
  fi
} <"$work/targets"
# The ID is stored in SQL as text and may contain characters that need URL encoding.
priority_path=$(bun -e 'console.log(encodeURIComponent(process.argv[1]))' "$priority")
# shellcheck disable=SC2016
relation=$(bun -e 'console.log(JSON.stringify([process.argv[1]]))' "$priority")
pass

begin head-build
start_server head "$work/bin/dispatch-head" "$head_port"
await_start head "$head_pid" 120 "the head build to answer /healthz" curl -fsS --max-time 2 "$head_url/healthz"
kill -0 "$base_pid" 2>/dev/null || fail "the base build exited during the head migration"
pass

begin fixture
compare_reads

target_url=$head_url
begin parent-set
patch_issue "$unplaced" parent "\"$member\""
compare_reads
begin parent-moved
patch_issue "$moving" parent "\"$new_parent\""
compare_reads
begin parent-cleared
patch_issue "$unplaced" parent null
compare_reads
begin status
patch_issue "$member" status '"icebox"'
compare_reads
begin close
patch_issue "$member" status '"done"'
compare_reads
begin reopen
patch_issue "$member" status '"in_progress"'
compare_reads
begin advance
patch_issue "$subtree" advances "$relation"
compare_reads
begin retract
patch_issue "$subtree" advances '[]'
compare_reads
begin advance-on-create
new_origin=$(create_issue "$project" 'New own relation' advances "$relation") || fail "could not create the new origin"
compare_reads
begin create-under-member
create_issue "$project" 'New inherited relation' parent "\"$new_origin\"" >/dev/null || fail "could not create the new child"
compare_reads
begin move-to-another-project
moved=$(db -v issue="$project_move" -v project="$other_project" <<'SQL'
update issues set project_key = :'project' where key = :'issue' returning key;
SQL
) || fail "could not move $project_move to $other_project"
[ "$moved" = "$project_move" ] || fail "the SQL move did not change $project_move"
compare_reads "$other_project"
begin claim
call_person POST "/api/v1/issues/$member/claim" '{}' >/dev/null || fail "could not claim $member"
compare_reads
begin release
call_person DELETE "/api/v1/issues/$member/claim" >/dev/null || fail "could not release $member"
compare_reads
begin ask-open
ask_id=$(call_person POST "/api/v1/issues/$member/asks" '{"question":"Which revision should we ship?"}' | json_field id) ||
  fail "could not open an ask on $member"
compare_reads
begin ask-answer
call_person POST "/api/v1/asks/$ask_id/answer" '{"text":"Ship the latest revision.","expected_edited_at":null}' >/dev/null ||
  fail "could not answer the ask"
compare_reads
begin event
call_person POST "/api/v1/issues/$member/comments" '{"body":"The revision is ready."}' >/dev/null || fail "could not append the comment"
compare_reads
begin priority-gone
call_person DELETE "/api/v1/priorities/$priority_path" >/dev/null || fail "could not retire $priority"
compare_reads
begin priority-live
restored=$(db -v priority="$priority" -v owner="$owner" <<'SQL'
with restored as (
  update priority_nodes set state = 'live' where kind = 'priority' and id = :'priority' and state = 'gone' returning id
)
insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'priority', id, 'state', 'value', 'live', now(), jsonb_build_object('kind', 'user', 'id', :'owner'::text), 0, true
from restored returning from_id;
SQL
) || fail "could not restore $priority"
[ "$restored" = "$priority" ] || fail "the SQL restore did not make $priority live"
compare_reads
begin parked-origin
patch_issue "$new_origin" status '"backlog"'
compare_reads
if [ "$fixture" = small ]; then
  begin chain-at-cap
  patch_issue "$chain_root" advances "$chain_advances"
  compare_reads
fi

target_url=$base_url
begin base-advance
patch_issue "$subtree" advances "$relation"
compare_reads
begin base-reparent
patch_issue "$unplaced" parent "\"$member\""
compare_reads
begin base-status
patch_issue "$member" status '"testing"'
compare_reads
run_end
