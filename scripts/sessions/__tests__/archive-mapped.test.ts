import { expect, test } from "bun:test";
import { ARCHIVE_READERS, mapped } from "../archive";

/**
 * archive.ts's `mapped`, which bounds how many manifest reads a run has open at once
 * (ARCHIVE_READERS), driven directly: each item's work is a promise the test settles, and each
 * start is traced. No server and no clock: the test moves the work on by settling it, and reads the
 * trace once the loop has taken its turn (`turn`).
 */

/** One item's work: started when its index is traced, ended when the test settles it. */
interface Held {
  readonly index: number;
  readonly settle: (value: number) => void;
}

/** A run of `mapped` over `count` items, `atOnce` at a time: its result, its trace of starts, the
 *  works it holds open now, and the most it held open at once. */
function heldRun(count: number, atOnce: number) {
  const started: number[] = [];
  const open: Held[] = [];
  let most = 0;
  const result = mapped(
    Array.from({ length: count }, (_, index) => index),
    atOnce,
    async (index) => {
      started.push(index);
      const { promise, resolve } = Promise.withResolvers<number>();
      open.push({ index, settle: resolve });
      most = Math.max(most, open.length);
      const value = await promise;
      open.splice(
        open.findIndex((held) => held.index === index),
        1
      );
      return value;
    }
  );
  return { result, started, open, most: () => most };
}

/** One turn of the event loop, so every worker whose work was settled has taken its next item. */
const turn = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));

test("mapped starts at most atOnce works, takes the next item as one ends, and answers in order", async () => {
  const count = 3 * ARCHIVE_READERS + 5;
  const run = heldRun(count, ARCHIVE_READERS);
  await turn();
  expect(run.open.length).toBeLessThanOrEqual(ARCHIVE_READERS);
  expect(run.started).toEqual(Array.from({ length: run.started.length }, (_, index) => index));
  // End the open works in an order unlike their start: the newest first. Each end lets at most
  // one more item start, the next in the items' order, and nothing ever holds more than the bound.
  while (run.open.length > 0) {
    const before = run.started.length;
    const newest = run.open[run.open.length - 1] as Held;
    newest.settle(newest.index * 10);
    await turn();
    expect(run.started.length - before).toBeLessThanOrEqual(1);
    expect(run.open.length).toBeLessThanOrEqual(ARCHIVE_READERS);
  }
  expect(run.most()).toBeLessThanOrEqual(ARCHIVE_READERS);
  expect(run.started).toEqual(Array.from({ length: count }, (_, index) => index));
  expect(await run.result).toEqual(Array.from({ length: count }, (_, index) => index * 10));
});

test("mapped over fewer items than atOnce runs each once, and over none runs nothing", async () => {
  const few = heldRun(5, ARCHIVE_READERS);
  await turn();
  for (const held of [...few.open]) held.settle(held.index);
  expect(await few.result).toEqual([0, 1, 2, 3, 4]);
  expect(few.started).toEqual([0, 1, 2, 3, 4]);
  const none = heldRun(0, ARCHIVE_READERS);
  expect(await none.result).toEqual([]);
  expect(none.started).toEqual([]);
});

test("mapped one at a time runs the items one after the other", async () => {
  const run = heldRun(4, 1);
  for (let index = 0; index < 4; index += 1) {
    await turn();
    expect(run.started).toEqual(Array.from({ length: index + 1 }, (_, at) => at));
    expect(run.open.length).toBe(1);
    (run.open[0] as Held).settle(index);
  }
  expect(await run.result).toEqual([0, 1, 2, 3]);
  expect(run.most()).toBe(1);
});
