import { expect, test } from 'bun:test';
import fixture from './fixtures/idle-wakes.json';
import { validateWindow } from './validate';

test('reports wakes, calls, changes and read-only commit-like commands', () => {
  const result = validateWindow(fixture.messages,fixture.calls,[],[],'2026-12-10T12:00:00Z','2026-12-10T18:00:00Z');
  expect(result.wakes).toBe(5);
  expect(result.calls).toBe(22);
  expect(result.changed).toBe(0);
  expect(result.commitLike).toBe(6);
  expect(result.commitLikeChanged).toBe(0);
});
