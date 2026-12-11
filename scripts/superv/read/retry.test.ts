import { expect, test } from 'bun:test';
import { openStore } from '../store';
import { readWithRetry } from './retry';

test('a transient failure followed by success returns the source and records one retry', async () => {
  const db=openStore(':memory:');
  let attempts=0;
  const result=await readWithRetry(db,'transcript',async () => {
    attempts++;
    if (attempts === 1) throw new Error('IncompleteRead');
    return 'read';
  },async () => {});
  expect(result).toBe('read');
  expect(attempts).toBe(2);
  expect(db.query<{n:number},[]>('SELECT count(*) AS n FROM runs WHERE kind=\'source_retry\'').get()?.n).toBe(1);
  db.close();
});

test('does not retry a permanent error or exceed three attempts', async () => {
  const db=openStore(':memory:');
  let attempts=0;
  await expect(readWithRetry(db,'x',async () => {attempts++;throw new Error('HTTP 503');},async () => {})).rejects.toThrow('503');
  expect(attempts).toBe(3);
  attempts=0;
  await expect(readWithRetry(db,'x',async () => {attempts++;throw new Error('invalid input');},async () => {})).rejects.toThrow('invalid input');
  expect(attempts).toBe(1);
  db.close();
});
