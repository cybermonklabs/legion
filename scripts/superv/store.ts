import { Database } from 'bun:sqlite';
import { mkdirSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { homedir } from 'node:os';

export type Store = Database;

export function openStore(path = join(homedir(), '.local/state/superv/superv.db')): Store {
  if (path !== ':memory:') mkdirSync(dirname(path), { recursive: true });
  const db = new Database(path, { create: true });
  db.exec(`
    PRAGMA journal_mode = WAL;
    CREATE TABLE IF NOT EXISTS issues (key TEXT PRIMARY KEY, project TEXT, repo TEXT, status TEXT, parent TEXT, root TEXT);
    CREATE TABLE IF NOT EXISTS steps (issue TEXT, id TEXT, task TEXT, step INTEGER, role TEXT, session TEXT, started_at TEXT, ended_at TEXT, result TEXT, returned_to INTEGER, start_commit TEXT, end_commit TEXT);
    CREATE TABLE IF NOT EXISTS status_spans (issue TEXT, status TEXT, "from" TEXT, "to" TEXT);
    CREATE TABLE IF NOT EXISTS turns (issue TEXT, session TEXT, role TEXT, started_at TEXT, ended_at TEXT, calls TEXT, made_change INTEGER, change_kinds TEXT);
    CREATE TABLE IF NOT EXISTS calls (session TEXT, call_id TEXT, started_at TEXT, duration_s REAL, tool TEXT, class TEXT, segments TEXT, exit_code INTEGER, error_sig TEXT);
    CREATE TABLE IF NOT EXISTS heads (issue TEXT, pr INTEGER, sha TEXT, pushed_at TEXT, checks_started_at TEXT, checks_settled_at TEXT, conclusion TEXT);
    CREATE TABLE IF NOT EXISTS prs (issue TEXT, repo TEXT, number INTEGER, opened_at TEXT, merged_at TEXT, closed_at TEXT, head_ref TEXT, author_kind TEXT, approved INTEGER, docs_only INTEGER);
    CREATE TABLE IF NOT EXISTS asks (issue TEXT, id TEXT, opened_at TEXT, answered_at TEXT, asked_of TEXT);
    CREATE TABLE IF NOT EXISTS slot_spans (issue TEXT, "from" TEXT, "to" TEXT, slot TEXT);
    CREATE TABLE IF NOT EXISTS accounts (day TEXT, issue TEXT, bucket TEXT, hours REAL, rework_hours REAL, rework_cause TEXT);
    CREATE TABLE IF NOT EXISTS outcome (day TEXT, project TEXT, cohort TEXT, n INTEGER, median_h REAL, p90_h REAL, adm_prod_median_h REAL, adm_prod_p90_h REAL);
    CREATE TABLE IF NOT EXISTS outcome_members (day TEXT, project TEXT, cohort TEXT, issue TEXT, included INTEGER, reason TEXT);
    CREATE TABLE IF NOT EXISTS issue_clocks (day TEXT, issue TEXT, started_at TEXT, merged_at TEXT, hours REAL, reason TEXT);
    CREATE TABLE IF NOT EXISTS account_receipts (day TEXT, issue TEXT, revision TEXT, run_id TEXT, recorded_at TEXT, checks_complete INTEGER, PRIMARY KEY(day,issue));
    CREATE TABLE IF NOT EXISTS agent_classes (day TEXT, issue TEXT, class TEXT, hours REAL);
    CREATE TABLE IF NOT EXISTS open_rework (day TEXT, issue TEXT, since TEXT, role TEXT);
    CREATE TABLE IF NOT EXISTS return_causes (day TEXT, issue TEXT, step TEXT, cause TEXT, source TEXT);
    CREATE TABLE IF NOT EXISTS slot_unknown (day TEXT, issue TEXT, "from" TEXT, "to" TEXT, idle_wake INTEGER);
    CREATE TABLE IF NOT EXISTS dependency_waits (day TEXT, issue TEXT, "from" TEXT, "to" TEXT, reason TEXT);
    CREATE TABLE IF NOT EXISTS slot_call_evidence (day TEXT, issue TEXT, call_id TEXT, "from" TEXT, "to" TEXT, class TEXT);
    CREATE TABLE IF NOT EXISTS source_failures (day TEXT, issue TEXT, stage TEXT, reason TEXT);
    CREATE TABLE IF NOT EXISTS pr_cache (issue TEXT, repo TEXT, number INTEGER, updated_at TEXT, state TEXT, facts TEXT, PRIMARY KEY (issue,repo,number));
    CREATE TABLE IF NOT EXISTS pr_read_state (issue TEXT PRIMARY KEY, complete INTEGER, read_at TEXT);
    CREATE TABLE IF NOT EXISTS graphql_checkpoint (scope TEXT NOT NULL, request TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY(scope,request));
    CREATE TABLE IF NOT EXISTS head_checkpoint (scope TEXT NOT NULL, sha TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY(scope,sha));
    CREATE TABLE IF NOT EXISTS suite_checkpoint (id TEXT PRIMARY KEY, data TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS findings (id TEXT PRIMARY KEY, issue TEXT, bucket TEXT, cause TEXT, call_ids TEXT, times TEXT, dependency_checked INTEGER, dependency_evidence TEXT, population TEXT, expected_effect TEXT, session TEXT);
    CREATE TABLE IF NOT EXISTS changes (id TEXT PRIMARY KEY, finding_id TEXT, owner_issue TEXT, owner_role TEXT, status TEXT, comment_id TEXT, opened_at TEXT, landed_at TEXT);
    CREATE TABLE IF NOT EXISTS runs (id TEXT PRIMARY KEY, kind TEXT, started_at TEXT, ended_at TEXT, ok INTEGER, note TEXT);
  `);
  const columns = db.query<{name:string}, []>('PRAGMA table_info(runs)').all();
  if (!columns.some(column => column.name === 'remaining')) db.exec('ALTER TABLE runs ADD COLUMN remaining INTEGER');
  if (!columns.some(column => column.name === 'rate_limit')) db.exec('ALTER TABLE runs ADD COLUMN rate_limit INTEGER');
  if (!columns.some(column => column.name === 'reset_at')) db.exec('ALTER TABLE runs ADD COLUMN reset_at TEXT');
  if (!columns.some(column => column.name === 'run_id')) db.exec('ALTER TABLE runs ADD COLUMN run_id TEXT');
  if (!columns.some(column => column.name === 'issue')) db.exec('ALTER TABLE runs ADD COLUMN issue TEXT');
  if (!columns.some(column => column.name === 'batch_size')) db.exec('ALTER TABLE runs ADD COLUMN batch_size INTEGER');
  const headColumns=db.query<{name:string},[]>('PRAGMA table_info(heads)').all();
  for (const column of ['repo','push_kind','checks_state','ci_intervals','ci_sources']) if (!headColumns.some(existing => existing.name === column)) db.exec(`ALTER TABLE heads ADD COLUMN ${column} TEXT`);
  const turnColumns=db.query<{name:string},[]>('PRAGMA table_info(turns)').all();
  if (!turnColumns.some(column => column.name === 'input_role')) db.exec('ALTER TABLE turns ADD COLUMN input_role TEXT');
  if (!turnColumns.some(column => column.name === 'gated_start')) db.exec('ALTER TABLE turns ADD COLUMN gated_start INTEGER');
  return db;
}
