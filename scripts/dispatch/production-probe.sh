#!/usr/bin/env bash
if ! command -v bun >/dev/null 2>&1; then
  printf '%s\n' '{"check":"c-production","status":"could-not-run","reasons":[{"status":"could-not-run","code":"runtime"}]}'
  exit 2
fi
export BUN_RUNTIME_TRANSPILER_CACHE_PATH=0
exec bun - "$0" "$@" <<'PROBE'
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const LIMIT = 10000;
const MAX_SEQ = 9223372036854775807n;
const SHA = /^[0-9a-f]{40}$/;
const ISSUE = /^[A-Z][A-Z0-9]*-[1-9][0-9]*$/;
const REPOSITORY = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const SEQ = /^(0|[1-9][0-9]{0,18})$/;
const STAMP = /^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}(?::?\d{2})?)$/;
const PULL = /^https:\/\/github\.com\/([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)\/pull\/([1-9][0-9]*)(?:[/?#].*)?$/;
const MIGRATIONS = 'packages/envoy/internal/dispatch/store/migrations';
const PROTOCOL_MIGRATIONS = [20261210183000, 20261210183001];
const READ_RELATIONS = ['graph_tuples', 'graph_tuple_transactions', 'graph_transactions', 'server_processes',
  'graph_legacy_arrivals', 'graph_head_state', 'graph_horizon', 'schema_migrations', 'graph_edges'];
const EXIT = { pass: 0, fail: 1, 'could-not-run': 2, pending: 3 };

const report = { check: 'c-production', reasons: [], completed_newer_tuple_look: false };

class Stop extends Error {
  constructor(code, facts = {}) { super(code); this.code = code; this.facts = facts; }
}
function reason(status, code, facts = {}) {
  report.reasons.push({ status, code, ...facts });
}
function invalid(ok) {
  if (!ok) throw new Stop('invalid-input');
}
function required(name) {
  const value = process.env[name];
  if (!value) throw new Stop('missing-configuration', { input: name });
  return value;
}
function sha(value) {
  invalid(typeof value === 'string' && SHA.test(value));
  return value;
}
function sequence(value) {
  invalid(typeof value === 'string' && SEQ.test(value) && BigInt(value) <= MAX_SEQ);
  return BigInt(value);
}
function instant(value) {
  const match = typeof value === 'string' ? STAMP.exec(value) : null;
  invalid(match !== null);
  let [, date, clock, fraction = '', zone] = match;
  if (zone === 'Z') zone = '+00:00';
  else if (zone.length === 3) zone += ':00';
  else if (!zone.includes(':')) zone = `${zone.slice(0, 3)}:${zone.slice(3)}`;
  // Date.parse reads three fraction digits; PostgreSQL prints up to six and drops trailing zeros.
  const time = Date.parse(`${date}T${clock}.${fraction.padEnd(3, '0').slice(0, 3)}${zone}`);
  invalid(!Number.isNaN(time));
  return time;
}

async function run(argv, { input, cwd, env = process.env, timeout = 60_000, failure }) {
  let child;
  try {
    child = Bun.spawn(argv, { cwd, env, stdin: input === undefined ? 'ignore' : Buffer.from(input),
      stdout: 'pipe', stderr: 'pipe' });
  } catch {
    throw new Stop(failure);
  }
  const timer = setTimeout(() => child.kill(), timeout);
  const [out, , code] = await Promise.all([
    new Response(child.stdout).text(), new Response(child.stderr).text(), child.exited,
  ]);
  clearTimeout(timer);
  return { code, out };
}
async function output(argv, options) {
  const { code, out } = await run(argv, options);
  if (code !== 0) throw new Stop(options.failure);
  return out;
}

const gitEnvironment = {
  ...Object.fromEntries(Object.entries(process.env).filter(([name]) => !name.startsWith('GIT_'))),
  GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null', GIT_TERMINAL_PROMPT: '0',
  GIT_NO_REPLACE_OBJECTS: '1', GIT_NO_LAZY_FETCH: '1', GIT_OPTIONAL_LOCKS: '0',
};
function git(directory, args, failure = 'git-operation', timeout = 60_000) {
  return run(['git', '-C', directory, '-c', 'gc.auto=0', '-c', 'maintenance.auto=false', ...args],
    { cwd: directory, env: gitEnvironment, failure, timeout });
}
async function bareRepository(work, name, remote, commits, filter) {
  const directory = join(work, name);
  await output(['git', 'init', '--quiet', '--bare', directory], { cwd: work, env: gitEnvironment, failure: 'git-init' });
  const wanted = [...new Set(commits)];
  const fetched = await git(directory, ['fetch', '--quiet', '--no-tags', '--no-write-fetch-head',
    '--no-recurse-submodules', ...filter, '--', remote, ...wanted], 'git-fetch', 120_000);
  if (fetched.code !== 0) throw new Stop('git-fetch');
  for (const commit of wanted) {
    const kind = await git(directory, ['cat-file', '-t', commit]);
    if (kind.code !== 0 || kind.out.trim() !== 'commit') throw new Stop('git-history');
  }
  return directory;
}
async function fetchMore(directory, remote, commits) {
  const wanted = [...new Set(commits)];
  if (wanted.length === 0) return;
  const fetched = await git(directory, ['fetch', '--quiet', '--no-tags', '--no-write-fetch-head',
    '--no-recurse-submodules', '--filter=tree:0', '--', remote, ...wanted], 'git-fetch', 120_000);
  if (fetched.code !== 0) throw new Stop('git-fetch');
}
async function ancestor(directory, older, newer) {
  const { code } = await git(directory, ['merge-base', '--is-ancestor', older, newer]);
  if (code !== 0 && code !== 1) throw new Stop('git-operation');
  return code === 0;
}
async function relation(directory, merge, serving) {
  if (await ancestor(directory, merge, serving)) return 'contains';
  if (await ancestor(directory, serving, merge)) return 'older-serving';
  return 'divergent-history';
}
async function migrationVersions(work, remote, commits) {
  const directory = await bareRepository(work, 'trees', remote, commits, ['--depth=1', '--filter=blob:none']);
  const versions = new Set(PROTOCOL_MIGRATIONS);
  for (const commit of new Set(commits)) {
    const listed = await output(['git', '-C', directory, 'ls-tree', '-r', '--name-only', commit, MIGRATIONS],
      { cwd: directory, env: gitEnvironment, failure: 'git-operation' });
    for (const path of listed.split('\n')) {
      if (!path.endsWith('.up.sql')) continue;
      const version = path.slice(path.lastIndexOf('/') + 1).split('_')[0];
      if (!/^[0-9]+$/.test(version)) throw new Stop('migration-inventory');
      versions.add(Number(version));
    }
  }
  return [...versions].sort((a, b) => a - b);
}

function databaseQuery(boundary) {
  const floor = boundary === undefined ? MAX_SEQ.toString() : boundary.s0.toString();
  const start = boundary === undefined ? 'infinity' : new Date(boundary.start).toISOString();
  const relations = READ_RELATIONS.map((name) => `'${name}'`).join(',');
  // One statement, so every grant, row and definition below is read in one snapshot of the
  // read-only transaction the approved reader opens around it.
  return `WITH newer AS MATERIALIZED (
 SELECT t.seq FROM public.graph_tuples AS t WHERE t.seq > ${floor}::bigint
 ORDER BY t.seq LIMIT ${LIMIT + 1}
), linked AS MATERIALIZED (
 SELECT n.seq, x.links, x.missing_metadata, x.inactive FROM newer AS n
 CROSS JOIN LATERAL (
  SELECT count(*) AS links,
   count(*) FILTER (WHERE m.id IS NULL) AS missing_metadata,
   count(*) FILTER (WHERE m.protocol < 1) AS inactive
  FROM (SELECT a.transaction_id FROM public.graph_tuple_transactions AS a
        WHERE a.seq = n.seq LIMIT 2) AS a
  LEFT JOIN public.graph_transactions AS m ON m.id = a.transaction_id
 ) AS x
), processes AS MATERIALIZED (
 SELECT p.instance::text AS instance, p.commit, p.started_at, p.heartbeat_at,
  p.graph_transaction_protocol AS protocol, p.schema_version, p.schema_creatable,
  p.heartbeat_at > pg_catalog.statement_timestamp() - interval '15 seconds' AS live
 FROM public.server_processes AS p ORDER BY p.instance LIMIT ${LIMIT + 1}
), arrivals AS MATERIALIZED (
 SELECT a.kind, a.id, a.arrival_id, a.seen_at FROM public.graph_legacy_arrivals AS a
 WHERE a.seen_at >= '${start}'::timestamptz ORDER BY a.kind, a.id LIMIT ${LIMIT + 1}
), migrations AS MATERIALIZED (
 SELECT m.version FROM public.schema_migrations AS m ORDER BY m.version LIMIT ${LIMIT + 1}
), grants AS MATERIALIZED (
 SELECT c.relname AS relation,
  pg_catalog.has_table_privilege(current_user, c.oid, 'SELECT') AS can_select,
  pg_catalog.has_table_privilege(current_user, c.oid, 'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') AS can_write
 FROM pg_catalog.pg_class AS c JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
 WHERE n.nspname = 'public' AND c.relname IN (${relations})
)
SELECT pg_catalog.json_build_object(
 'database', pg_catalog.current_database(), 'identity', current_user,
 'transaction_read_only', pg_catalog.current_setting('transaction_read_only'),
 'transaction_isolation', pg_catalog.current_setting('transaction_isolation'),
 'observed_at', pg_catalog.statement_timestamp(), 'observed_through', pg_catalog.clock_timestamp(),
 'snapshot', pg_catalog.pg_current_snapshot()::text,
 'S0', COALESCE((SELECT t.seq FROM public.graph_tuples AS t ORDER BY t.seq DESC LIMIT 1), 0)::text,
 'newer', (SELECT count(*) FROM newer),
 'missing', (SELECT count(*) FROM linked WHERE links = 0),
 'duplicate', (SELECT count(*) FROM linked WHERE links > 1),
 'missing_metadata', (SELECT count(*) FROM linked WHERE missing_metadata > 0),
 'inactive', (SELECT count(*) FROM linked WHERE inactive > 0),
 'grants', COALESCE((SELECT pg_catalog.json_agg(g) FROM grants AS g), '[]'::json),
 'superuser', (SELECT r.rolsuper FROM pg_catalog.pg_roles AS r WHERE r.rolname = current_user),
 'processes', COALESCE((SELECT pg_catalog.json_agg(p) FROM processes AS p), '[]'::json),
 'arrivals', COALESCE((SELECT pg_catalog.json_agg(a) FROM arrivals AS a), '[]'::json),
 'schema_versions', COALESCE((SELECT pg_catalog.json_agg(m.version ORDER BY m.version) FROM migrations AS m), '[]'::json),
 'head_states', COALESCE((SELECT pg_catalog.json_agg(h) FROM
  (SELECT h.phase, h.coverage_complete FROM public.graph_head_state AS h WHERE h.singleton LIMIT 2) AS h), '[]'::json),
 'horizons', COALESCE((SELECT pg_catalog.json_agg(h.safe) FROM
  (SELECT h.safe FROM public.graph_horizon AS h WHERE h.id = 1 LIMIT 2) AS h), '[]'::json),
 'view_definition', pg_catalog.pg_get_viewdef('public.graph_edges'::regclass, true)
);
`;
}

async function readDatabase(boundary) {
  const expected = required('PRODUCTION_PROBE_DB_USER');
  const reader = required('PRODUCTION_PROBE_DB_READER');
  const answer = await output([reader], { input: databaseQuery(boundary), timeout: 45_000, failure: 'database-read' });
  let database;
  try {
    database = JSON.parse(answer);
  } catch {
    throw new Stop('database-read');
  }
  if (database.identity !== expected || database.superuser !== false || database.transaction_read_only !== 'on') {
    throw new Stop('read-identity');
  }
  const grants = database.grants;
  if (grants.length !== READ_RELATIONS.length || grants.some((grant) => grant.can_select !== true || grant.can_write !== false)) {
    throw new Stop('read-grants');
  }
  delete database.identity;
  return database;
}

function viewArms(definition) {
  invalid(typeof definition === 'string');
  return definition.trimEnd().replace(/;$/, '').split('\nUNION ALL\n').map((arm, index) => {
    const lines = arm.split('\n');
    const own = lines.findIndex((line) => line.startsWith('   FROM '));
    if (own === -1) throw new Stop('view-arm-format');
    let rest = lines[own].slice('   FROM '.length);
    if (rest.startsWith('(')) {
      const inner = lines.slice(own + 1).find((line) =>
        line.length - line.trimStart().length > 3 && line.trimStart().startsWith('FROM '));
      rest = inner === undefined ? '' : inner.trimStart().slice('FROM '.length);
    }
    const match = /^(?:public\.)?([a-z_][a-z0-9_]*)\b/.exec(rest);
    if (match === null) throw new Stop('view-arm-format');
    const relation = match[1];
    const moved = relation === 'block_refs' || relation === 'document_blocks' ||
      (relation === 'comments' && (arm.includes("'anchored_to'::text") || arm.includes("'owned_by'::text")));
    return { number: index + 1, relation, moved, sha256: new Bun.CryptoHasher('sha256').update(arm).digest('hex') };
  });
}

function validHistory(history, issue) {
  invalid(history !== null && typeof history === 'object' && history.issue === issue &&
    typeof history.source === 'string' && Array.isArray(history.records));
  invalid(instant(history.from) <= instant(history.through));
  for (const record of history.records) {
    sha(record.commit);
    invalid(['pod', 'command-job'].includes(record.kind) && Number.isInteger(record.protocol) && record.protocol >= 0 &&
      typeof record.generation === 'string' && Array.isArray(record.instances) &&
      record.instances.every((instance) => typeof instance === 'string'));
    const started = instant(record.from);
    invalid(record.through === null || instant(record.through) >= started);
  }
  return history;
}

async function loadJson(path) {
  try {
    return JSON.parse(await readFile(path, 'utf8'));
  } catch {
    throw new Stop('invalid-input');
  }
}

async function discover(issue) {
  // The published file runs from a download outside any checkout, so it reaches Dispatch through
  // the modules of the checkout it is run in.
  const root = process.cwd();
  let runtime;
  let DispatchClient;
  try {
    runtime = await import(pathToFileURL(join(root, 'scripts/dispatch/production-check-runtime.ts')).href);
    ({ DispatchClient } = await import(pathToFileURL(join(root, 'packages/envoy-client/src/dispatch-http.ts')).href));
  } catch {
    throw new Stop('runtime');
  }
  const config = await runtime.resolveDispatch();
  if (config === null) throw new Stop('dispatch-configuration');
  try {
    const client = new DispatchClient(config.url, config.credential);
    const detail = await client.getIssue(issue);
    const results = await client.issueResults(issue);
    const health = await runtime.readJson(`${config.url}/healthz`, {}, (status) => status === 200 || status === 503);
    return { detail, results, health };
  } catch {
    throw new Stop('dispatch-read');
  }
}

async function requiredMerges(issue, detail, results) {
  if (detail?.key !== issue) throw new Stop('dispatch-read');
  const repository = detail.resolved_repo;
  if (typeof repository !== 'string' || !REPOSITORY.test(repository)) throw new Stop('no-repository');
  report.repository = repository;
  const numbers = new Set();
  for (const link of detail.external_links ?? []) {
    const match = typeof link?.url === 'string' ? PULL.exec(link.url.trim()) : null;
    if (match !== null && match[1].toLowerCase() === repository.toLowerCase()) numbers.add(Number(match[2]));
  }
  if (numbers.size === 0) throw new Stop('no-linked-pull-request');
  const merges = [];
  report.pull_requests = [];
  for (const number of [...numbers].sort((a, b) => a - b)) {
    let pull;
    try {
      pull = JSON.parse(await output(['gh', 'api', `repos/${repository}/pulls/${number}`], { failure: 'pull-request-read' }));
    } catch (error) {
      throw error instanceof Stop ? error : new Stop('pull-request-read');
    }
    if (pull?.number !== number || pull.base?.repo?.full_name?.toLowerCase() !== repository.toLowerCase()) {
      throw new Stop('pull-request-read');
    }
    if (pull.merged === true) {
      merges.push(sha(pull.merge_commit_sha));
      report.pull_requests.push({ number, state: 'merged', merge_commit_sha: pull.merge_commit_sha });
    } else if (pull.state === 'open') {
      report.pull_requests.push({ number, state: 'open' });
      reason('pending', 'not-merged', { pull_request: number });
    } else {
      report.pull_requests.push({ number, state: 'closed-unmerged' });
    }
  }
  const production = (results?.checks ?? []).filter((check) => check?.block_id === 'c-production');
  if (production.length !== 1) throw new Stop('no-production-check');
  report.compared_merges = [];
  for (const basis of production[0].compared_with ?? []) {
    if (!basis?.merge_commit || (basis.repo ?? repository).toLowerCase() !== repository.toLowerCase()) continue;
    report.compared_merges.push(sha(basis.merge_commit));
    merges.push(basis.merge_commit);
  }
  return [...new Set(merges)].sort();
}

async function readBoundary(issue) {
  const path = process.env.PRODUCTION_PROBE_BOUNDARY;
  if (!path) return undefined;
  const boundary = await loadJson(path);
  invalid(boundary !== null && typeof boundary === 'object' && boundary.issue === issue &&
    typeof boundary.database === 'string' && typeof boundary.recorded_in === 'string' &&
    boundary.recorded_in.startsWith('dispatch://') && Array.isArray(boundary.initial_old_processes) &&
    typeof boundary.initial_process_census_complete === 'boolean');
  return { ...boundary, s0: sequence(boundary.S0), start: instant(boundary.observed_at) };
}

async function readHistory(issue, window) {
  const reader = process.env.PRODUCTION_PROBE_HISTORY_READER;
  if (reader) {
    const answer = await output([reader], { input: JSON.stringify({ issue, ...window }), failure: 'cluster-history-read' });
    try {
      return validHistory(JSON.parse(answer), issue);
    } catch (error) {
      throw error instanceof Stop ? error : new Stop('cluster-history-read');
    }
  }
  const path = process.env.PRODUCTION_PROBE_HISTORY;
  return path ? validHistory(await loadJson(path), issue) : undefined;
}

async function main(work) {
  const args = Bun.argv.slice(3);
  invalid(args.length === 2 && args[0] === '--issue' && ISSUE.test(args[1]));
  const issue = args[1];
  report.issue = issue;
  const remote = required('PRODUCTION_PROBE_REMOTE');
  const boundary = await readBoundary(issue);
  if (!process.env.PRODUCTION_PROBE_HISTORY_READER && process.env.PRODUCTION_PROBE_HISTORY) {
    await readHistory(issue, {});
  }

  const { detail, results, health } = await discover(issue);
  const merges = await requiredMerges(issue, detail, results);
  report.required_merges = merges;
  if (report.reasons.some((item) => item.code === 'not-merged')) return;
  if (merges.length === 0) throw new Stop('no-required-merge');

  invalid(health !== null && typeof health === 'object' && typeof health.ok === 'boolean');
  for (const key of ['commit', 'fleet_commit']) if (health[key] !== null && health[key] !== undefined) sha(health[key]);
  invalid(health.schema_version === null || health.schema_version === undefined ||
    (Number.isInteger(health.schema_version) && health.schema_version >= 0));
  report.health = { ok: health.ok, commit: health.commit ?? null, fleet_commit: health.fleet_commit ?? null,
    schema_version: health.schema_version ?? null };
  if (!health.ok) reason('pending', 'not-ready');
  if (!health.fleet_commit) {
    reason('pending', 'no-serving-fleet');
    return;
  }
  const fleet = health.fleet_commit;

  const repository = await bareRepository(work, 'history', remote,
    [...merges, fleet, ...(health.commit ? [health.commit] : [])], ['--filter=tree:0']);
  report.ancestry = [];
  for (const merge of merges) {
    const found = await relation(repository, merge, fleet);
    report.ancestry.push({ required: merge, fleet, relation: found });
    if (found === 'divergent-history') reason('fail', found, { required: merge, fleet });
    if (found === 'older-serving') reason('pending', found, { required: merge, fleet });
  }
  if (report.ancestry.some((item) => item.relation !== 'contains')) return;

  const database = await readDatabase(boundary);
  report.database = database;
  const observed = instant(database.observed_at);
  const observedThrough = instant(database.observed_through);
  report.view_arms = viewArms(database.view_definition);
  if (report.view_arms.some((arm) => arm.moved)) reason('pending', 'retained-moved-arm');
  const complete = database.newer <= LIMIT &&
    ['processes', 'arrivals', 'schema_versions'].every((key) => database[key].length <= LIMIT);
  if (!complete) reason('pending', 'observation-limit', { limit: LIMIT });

  const live = database.processes.filter((row) => row.live === true);
  const generations = new Map();
  for (const row of database.processes) {
    const key = JSON.stringify([row.commit, row.protocol, row.schema_version, row.schema_creatable]);
    const entry = generations.get(key) ?? { commit: row.commit, protocol: row.protocol,
      schema_version: row.schema_version, schema_creatable: row.schema_creatable, observed: 0, live: 0 };
    entry.observed += 1;
    if (row.live === true) entry.live += 1;
    generations.set(key, entry);
  }
  report.process_counts = { observed: database.processes.length, live: live.length };
  report.process_generations = [...generations.values()];
  if (live.length === 0) reason('pending', 'no-live-process');
  if (live.some((row) => row.commit !== fleet) || health.commit !== fleet) reason('pending', 'fleet-changing');
  const old = live.filter((row) => row.protocol < 1);
  if (old.length > 0) reason('pending', 'old-live-writer', { count: old.length });
  const head = database.head_states;
  if (head.length !== 1 || head[0].phase !== 'complete' || head[0].coverage_complete !== true ||
      database.horizons.length !== 1 || database.horizons.some((safe) => safe < 0)) {
    reason('pending', 'bootstrap-unproven');
  }
  const expected = await migrationVersions(work, remote, [fleet, ...merges]);
  report.required_schema_versions = expected;
  const missing = expected.filter((version) => !database.schema_versions.includes(version));
  if (missing.length > 0) reason('pending', 'schema-incomplete', { missing });
  if (health.schema_version !== Math.max(0, ...database.schema_versions)) reason('pending', 'schema-changing');

  if (boundary === undefined) {
    report.boundary = { issue, database: database.database, S0: database.S0, observed_at: database.observed_at,
      initial_old_processes: old.map((row) => row.instance), initial_process_census_complete: complete };
    reason('pending', 'first-observation');
    return;
  }
  if (boundary.database !== database.database || boundary.start >= observed || boundary.s0 > sequence(database.S0)) {
    throw new Stop('invalid-boundary');
  }
  report.boundary = { issue: boundary.issue, database: boundary.database, S0: boundary.S0,
    observed_at: boundary.observed_at, recorded_in: boundary.recorded_in,
    initial_old_processes: boundary.initial_old_processes,
    initial_process_census_complete: boundary.initial_process_census_complete };
  report.completed_newer_tuple_look = true;

  const windowProcesses = database.processes.filter((row) => instant(row.heartbeat_at) >= boundary.start - 15_000);
  const windowOld = windowProcesses.filter((row) => row.protocol < 1);
  if (windowOld.length > 0) reason('pending', 'old-window-writer', { count: windowOld.length });
  if (boundary.initial_old_processes.length > 0) {
    reason('pending', 'old-boundary-writer', { count: boundary.initial_old_processes.length });
  }
  if (!boundary.initial_process_census_complete) reason('pending', 'boundary-census-incomplete');
  if (database.arrivals.length > 0) reason('pending', 'legacy-arrival', { count: database.arrivals.length });

  const history = await readHistory(issue, { from: boundary.observed_at, through: database.observed_through });
  let historyProof = false;
  if (history === undefined) {
    report.cluster_history = { provided: false };
  } else {
    const records = history.records.filter((record) => instant(record.from) <= observedThrough &&
      (record.through === null || instant(record.through) >= boundary.start));
    await fetchMore(repository, remote, records.map((record) => record.commit));
    const capable = [];
    for (const record of records) {
      let holds = record.protocol >= 1;
      for (const merge of merges) holds = holds && await ancestor(repository, merge, record.commit);
      capable.push(holds);
    }
    const byInstance = new Map(records.flatMap((record) => record.instances.map((instance) => [instance, record])));
    const matched = windowProcesses.every((row) => byInstance.get(row.instance)?.commit === row.commit &&
      byInstance.get(row.instance)?.protocol === row.protocol);
    const covers = history.complete === true && history.pods_complete === true && history.command_jobs_complete === true &&
      history.processes_complete === true && instant(history.from) <= boundary.start && instant(history.through) >= observedThrough;
    historyProof = covers && records.length > 0 && capable.every(Boolean) && matched;
    report.cluster_history = { provided: true, source: history.source, from: history.from, through: history.through,
      covers_window: covers, records: records.length, capable_records: capable.filter(Boolean).length,
      processes_matched: matched, no_old_writer_proof: historyProof,
      generations: records.map((record) => ({ kind: record.kind, commit: record.commit, protocol: record.protocol,
        generation: record.generation, instances: record.instances })) };
  }
  const proof = complete && historyProof && boundary.initial_process_census_complete &&
    boundary.initial_old_processes.length === 0 && windowOld.length === 0 && database.arrivals.length === 0;
  report.no_old_writer_proven = proof;

  if (database.duplicate > 0) reason('fail', 'duplicate-association', { count: database.duplicate });
  if (database.missing_metadata > 0) reason('fail', 'missing-metadata', { count: database.missing_metadata });
  if (database.inactive > 0) reason('pending', 'inactive-protocol', { count: database.inactive });
  if (database.newer === 0) reason('pending', 'no-newer-tuples');
  if (database.missing > 0) {
    reason(proof ? 'fail' : 'pending', proof ? 'missing-association' : 'association-unproven', { count: database.missing });
  }
}

let work;
try {
  work = await mkdtemp(join(required('TMPDIR'), 'production-probe-'));
  await main(work);
} catch (error) {
  if (error instanceof Stop) reason('could-not-run', error.code, error.facts);
  else reason('could-not-run', 'unexpected-answer');
} finally {
  if (work !== undefined) await rm(work, { recursive: true, force: true });
}
const statuses = new Set(report.reasons.map((item) => item.status));
report.status = ['could-not-run', 'fail', 'pending'].find((status) => statuses.has(status)) ?? 'pass';
if (report.status === 'pending') {
  report.next_action = 'Schedule another look and record its time outside this read-only probe.';
  report.next_look = process.env.PRODUCTION_PROBE_NEXT_LOOK ?? null;
}
console.log(JSON.stringify(report));
process.exit(EXIT[report.status]);
PROBE
