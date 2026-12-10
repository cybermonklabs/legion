#!/usr/bin/env bash
# Copies one issue's recorded check results from Dispatch's database into a JSON file, for
# TestAResultsReadOfAnIssueWithManyResultsAnswersWithinTheDeadline (cmd/dispatch, build tag e2e),
# which reads the file DISPATCH_MANY_RESULTS_FIXTURE names, restores the rows into a database of its
# own and times `dispatch results` against a server built from the branch. The issue sets the size
# the test proves, so the file holds every row its results read reads:
#
#   verification     the newest version of the issue's Verification document (number, markdown)
#   artifact         that document's artifacts row, and blocks its document_blocks rows, with the
#                    graph_nodes rows they reference (graph_nodes)
#   checks           the document's check blocks, for the counts the test checks
#   check_results    every result recorded against the document, and retractions those retracted
#   issues           the issue, its descendants, every issue that recorded a result against it or
#                    owns a check it names, every issue that owns a head of those issues'
#                    repositories, and the parent chain of each; projects every project of those
#                    issues or of a repository mapping; links the links among those issues
#   heads            every pull_request_heads row of those repositories; renames every
#                    repo_projects row
#   branch_commits   the rows of those repositories for each result's commit, each head and each
#                    merge commit; commit_holds the rows for each result's commit and each head
#   github_latency   timed GitHub REST reads (no token or body kept in the file), which the test's
#                    GitHub fake answers each head at
#
# The file is production data: it is written with mode 400 under a umask of 077, and nothing from
# it is committed or staged in a shared build input. The database read is one read-only
# transaction, and the script refuses to write the file unless the server reports it read-only.
# stdout gets the counts the test checks.
#
# The caller gives the connection: DISPATCH_CAPTURE_DSN is a libpq connection string for a role
# that can read Dispatch's tables, and libpq's own variables (PGPASSFILE among them) supply its
# credential. The script names no host, role or project of any deployment.
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage: DISPATCH_CAPTURE_DSN=<libpq connection string> many-results-capture.sh <ISSUE> <output.json>
EOF
  exit 2
}

(($# == 2)) || usage
issue="$1"
output="$2"
[[ "$issue" =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]] || {
  echo "many-results-capture: $issue is not an issue key" >&2
  exit 2
}
[[ -n "${DISPATCH_CAPTURE_DSN:-}" ]] || {
  echo "many-results-capture: DISPATCH_CAPTURE_DSN is not set: give a libpq connection string for a role that reads Dispatch's tables" >&2
  exit 2
}
[[ ! -e "$output" ]] || {
  echo "many-results-capture: $output exists; give a path that does not" >&2
  exit 2
}
for tool in psql jq curl; do
  command -v "$tool" >/dev/null || {
    echo "many-results-capture: $tool is not installed" >&2
    exit 2
  }
done

umask 077
work="$(mktemp -d "${TMPDIR:-/tmp}/many-results-capture.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

# One statement in one read-only transaction, so every row comes from one snapshot.
psql -X -q -A -t -w -v ON_ERROR_STOP=1 -v issue="$issue" -o "$work/rows.json" "$DISPATCH_CAPTURE_DSN" <<'SQL'
begin transaction isolation level repeatable read read only;
with recursive
art as (
  select a.* from public.artifacts a
  where a.issue_key = :'issue' and a.role = 'verification'
  order by a.created_at desc limit 1
),
newest as (
  select v.number, v.markdown from public.artifact_versions v
  where v.artifact_id = (select id from art)
  order by v.number desc limit 1
),
descendants(key) as (
  select key from public.issues where key = :'issue'
  union
  select i.key from public.issues i join descendants d on i.parent_key = d.key
),
result_rows as materialized (
  select r.* from public.check_results r where r.check_artifact_id = (select id from art)
),
seeds(key) as (
  select key from descendants
  union select issue_key from result_rows
  union select check_issue_key from result_rows
),
lineage(key) as (
  select key from seeds
  union
  select i.parent_key from public.issues i join lineage l on i.key = l.key where i.parent_key is not null
),
repositories(repo) as (
  select lower(repo) from public.pull_request_heads where issue_key in (select key from seeds)
  union select lower(commit_repo) from result_rows where commit_repo is not null
  union select lower(repo) from public.issues where key in (select key from lineage) and repo is not null
  union select lower(p.default_repo) from public.projects p
    where p.key in (select project_key from public.issues where key in (select key from lineage))
      and p.default_repo is not null
),
heads as materialized (
  select h.* from public.pull_request_heads h where lower(h.repo) in (select repo from repositories)
),
closure(key) as (
  select key from lineage
  union select issue_key from heads where issue_key is not null
  union
  select i.parent_key from public.issues i join closure c on i.key = c.key where i.parent_key is not null
),
selected_issues as materialized (
  select i.* from public.issues i where i.key in (select key from closure)
),
blocks as materialized (
  select b.* from public.document_blocks b where b.artifact_id = (select id from art)
)
select jsonb_build_object(
  'fixture_version', 1,
  'issue', :'issue',
  'captured_at', clock_timestamp(),
  'read_only', current_setting('transaction_read_only'),
  'verification', (select jsonb_build_object('version', number, 'markdown', markdown) from newest),
  'artifact', (select to_jsonb(a) from art a),
  'blocks', (select coalesce(jsonb_agg(to_jsonb(b) order by b.block_id), '[]'::jsonb) from blocks b),
  'checks', (select coalesce(jsonb_agg(jsonb_build_object('block_id', b.block_id, 'version', b.changed_version,
      'sha256', b.text_sha256) order by b.block_id), '[]'::jsonb) from blocks b where b.type = 'check'),
  'graph_nodes', (select coalesce(jsonb_agg(to_jsonb(n) order by n.kind, n.id), '[]'::jsonb)
    from public.graph_nodes n where (n.kind, n.id) in (select node_kind, node_address from blocks)),
  'check_results', (select coalesce(jsonb_agg(to_jsonb(r) order by r.created_at, r.id), '[]'::jsonb) from result_rows r),
  'retractions', (select coalesce(jsonb_agg(to_jsonb(t) order by t.result_id), '[]'::jsonb)
    from public.check_result_retractions t where t.result_id in (select id from result_rows)),
  'issues', (select coalesce(jsonb_agg(to_jsonb(i) order by i.key), '[]'::jsonb) from selected_issues i),
  'projects', (select coalesce(jsonb_agg(to_jsonb(p) order by p.key), '[]'::jsonb) from public.projects p
    where p.key in (select project_key from selected_issues) or p.key in (select project from public.repo_projects)),
  'links', (select coalesce(jsonb_agg(to_jsonb(l)), '[]'::jsonb) from public.issue_links l
    where l.issue_key in (select key from selected_issues) and l.target_key in (select key from selected_issues)),
  'heads', (select coalesce(jsonb_agg(to_jsonb(h) order by h.repo, h.number), '[]'::jsonb) from heads h),
  'renames', (select coalesce(jsonb_agg(to_jsonb(r) order by r.repo, r.project), '[]'::jsonb) from public.repo_projects r),
  'branch_commits', (select coalesce(jsonb_agg(to_jsonb(b)), '[]'::jsonb) from public.branch_commits b
    where lower(b.repo) in (select repo from repositories)
      and (b.sha in (select commit_sha from result_rows) or b.sha in (select head_sha from heads)
        or b.sha in (select merge_commit_sha from heads))),
  'commit_holds', (select coalesce(jsonb_agg(to_jsonb(c)), '[]'::jsonb) from public.commit_holds c
    where lower(c.repo) in (select repo from repositories)
      and (c.commit_sha in (select commit_sha from result_rows) or c.commit_sha in (select head_sha from heads)))
);
commit;
SQL

[[ "$(jq -r '.read_only' "$work/rows.json")" == on ]] || {
  echo "many-results-capture: the read was not a read-only transaction; nothing written" >&2
  exit 1
}
[[ "$(jq -r '.artifact != null and .verification != null' "$work/rows.json")" == true ]] || {
  echo "many-results-capture: $issue has no Verification document; nothing written" >&2
  exit 1
}

# GitHub's read latency, which the test's fake answers each head at: three timed reads each of a
# repository and of a commit's pull requests, of MANY_RESULTS_LATENCY_REPO (this repository by
# default), bodies discarded but the one commit id the first read names. Where GITHUB_TOKEN is set
# the reads send it, through curl's standard input, never its arguments; else they read as an
# anonymous caller, whose budget of 60 an hour a shared address can spend.
repo="${MANY_RESULTS_LATENCY_REPO:-cybermonklabs/legion}"
github_get() {
  if [[ -n "${GITHUB_TOKEN:-}" ]]; then
    printf 'Authorization: Bearer %s\n' "$GITHUB_TOKEN" | curl -H @- -H 'Accept: application/vnd.github+json' "$@"
  else
    curl -H 'Accept: application/vnd.github+json' "$@"
  fi
}
sha="$(github_get -sSf "https://api.github.com/repos/$repo/commits?per_page=1" | jq -r '.[0].sha // empty')" || sha=""
[[ "$sha" =~ ^[0-9a-f]{40}$ ]] || {
  echo "many-results-capture: GitHub named no commit of $repo to time its reads at; nothing written" >&2
  exit 1
}

: >"$work/latency.jsonl"
for endpoint in repository commit_pulls; do
  case "$endpoint" in
    repository) url="https://api.github.com/repos/$repo" ;;
    commit_pulls) url="https://api.github.com/repos/$repo/commits/$sha/pulls" ;;
  esac
  for sample in 1 2 3; do
    github_get -sS -o /dev/null \
      -w '{"http_status":%{http_code},"starttransfer_seconds":"%{time_starttransfer}","total_seconds":"%{time_total}","bytes":%{size_download}}\n' \
      "$url" | jq -c --arg endpoint "$endpoint" --argjson sample "$sample" '{endpoint: $endpoint, sample: $sample} + .' >>"$work/latency.jsonl"
  done
done
if jq -e 'select(.http_status != 200)' "$work/latency.jsonl" >/dev/null; then
  echo "many-results-capture: GitHub refused a timed read; nothing written" >&2
  jq -c 'select(.http_status != 200)' "$work/latency.jsonl" >&2
  exit 1
fi

jq --slurpfile samples "$work/latency.jsonl" --arg source "Timed GitHub REST GETs of $repo, no response bodies kept." \
  '. + {github_latency: {source: $source, samples: $samples}}' \
  "$work/rows.json" >"$work/fixture.json"
mv -- "$work/fixture.json" "$output"
chmod 400 -- "$output"

jq -r --arg file "$output" '"checks: \(.checks | length)",
  "results: \(.check_results | length)",
  "distinct commits: \([.check_results[].commit_sha] | unique | length)",
  "retractions: \(.retractions | length)",
  "heads: \(.heads | length)",
  "issues: \(.issues | length)",
  "projects: \(.projects | length)",
  "blocks: \(.blocks | length)",
  "graph nodes: \(.graph_nodes | length)",
  "file: \($file)"' "$output"
