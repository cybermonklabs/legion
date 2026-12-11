import { Database } from 'bun:sqlite';
import { mkdirSync } from 'node:fs';
import { homedir } from 'node:os';
import { dirname, join } from 'node:path';

export function acquireRunLock(path = join(homedir(),'.local/state/superv/run-lock.db')): Database {
  mkdirSync(dirname(path), {recursive:true});
  const db = new Database(path,{create:true});
  try { db.exec('PRAGMA busy_timeout=0; BEGIN EXCLUSIVE'); }
  catch (error) {
    db.close();
    if (error instanceof Error && error.message.includes('locked')) throw new Error('another run is active');
    throw error;
  }
  return db;
}
