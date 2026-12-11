import { expect, test } from 'bun:test';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { acquireRunLock } from './lock';

test('a second run exits while the first holds the lock', () => {
  const path = join(tmpdir(), `ledger-lock-${crypto.randomUUID()}`);
  const lock = acquireRunLock(path);
  expect(() => acquireRunLock(path)).toThrow('another run is active');
  lock.close();
  const next = acquireRunLock(path);
  next.close();
});
