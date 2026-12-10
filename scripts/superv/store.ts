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
    CREATE TABLE IF NOT EXISTS findings (id TEXT PRIMARY KEY, issue TEXT, bucket TEXT, cause TEXT, call_ids TEXT, times TEXT, dependency_checked INTEGER, dependency_evidence TEXT, population TEXT, expected_effect TEXT, session TEXT);
    CREATE TABLE IF NOT EXISTS changes (id TEXT PRIMARY KEY, finding_id TEXT, owner_issue TEXT, owner_role TEXT, status TEXT, comment_id TEXT, opened_at TEXT, landed_at TEXT);
    CREATE TABLE IF NOT EXISTS runs (id TEXT PRIMARY KEY, kind TEXT, started_at TEXT, ended_at TEXT, ok INTEGER, note TEXT);
  `);
  return db;
}
