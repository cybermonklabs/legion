import { describe, expect, test } from "bun:test";
import * as Y from "yjs";
import { AnswerSeries, answerSeriesOf } from "../src/answer-series";

const PROVIDER = { name: "the provider" };
const WRITER = 3;
const PAGE = 4;

/** A page's document with its series, and another writer whose typing the page receives. */
function connection() {
  const page = new Y.Doc();
  page.clientID = PAGE;
  const writer = new Y.Doc();
  writer.clientID = WRITER;
  const series = new AnswerSeries(page, PROVIDER);
  /** What `writer` types, as the update that brings it to the page. */
  const typed = (text: string): Uint8Array => {
    const from = Y.encodeStateVector(page);
    writer.getText("t").insert(writer.getText("t").length, text);
    return Y.encodeStateAsUpdate(writer, from);
  };
  /** What `writer` deletes of the text, the first `length` characters, as an update. */
  const deleted = (length: number): Uint8Array => {
    const from = Y.encodeStateVector(page);
    writer.getText("t").delete(0, length);
    return Y.encodeStateAsUpdate(writer, from);
  };
  /** Hands the page `update` as the provider applies a sync message, the SyncStep2 if `last`. */
  const message = (update: Uint8Array, last = false): void => {
    series.arriving(last);
    Y.applyUpdate(page, update, PROVIDER);
  };
  /** Hands the page `update` as the provider applies an Update with no series running. */
  const live = (update: Uint8Array): void => message(update);
  const clock = (): number => Y.getState(page.store, WRITER);
  return { clock, deleted, live, message, page, series, typed };
}

describe("a reconnect's answer series", () => {
  test("records what each of its messages deleted, and nothing the page's own transactions deleted", () => {
    const { deleted, live, message, page, series, typed } = connection();
    live(typed("abc"));
    series.opened();
    message(deleted(1));
    expect(series.deleted().map(({ clients }) => [...clients.keys()])).toEqual([[WRITER]]);
    page.getText("t").delete(0, 1);
    expect(series.deleted()).toHaveLength(1);
    message(typed("d"), true);
    expect(series.deleted()).toEqual([]);
  });

  test("records what each of its messages added, and nothing of the page's own transactions or of one no message brings", () => {
    const { clock, message, page, series, typed } = connection();
    expect(answerSeriesOf(page)).toBe(series);
    series.opened();
    message(typed("ab"));
    expect(series.addedFrom(WRITER, clock())).toBe(0);
    page.getText("t").insert(0, "own");
    expect(series.addedFrom(PAGE, Y.getState(page.store, PAGE))).toBe(Y.getState(page.store, PAGE));
    Y.applyUpdate(page, typed("c"), PROVIDER);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    const gap = clock();
    message(typed("de"));
    expect(series.addedFrom(WRITER, clock())).toBe(gap);
  });

  test("carries the transaction of each of its messages, continues from the second on, and ends once its SyncStep2 has been applied", () => {
    const { clock, message, page, series, typed } = connection();
    const carried: [boolean, boolean][] = [];
    page.on("beforeTransaction", (transaction: Y.Transaction) => {
      carried.push([series.carries(transaction), series.continues(transaction)]);
    });
    series.opened();
    message(typed("ab"));
    message(typed("c"));
    message(typed("d"), true);
    expect(carried).toEqual([
      [true, false],
      [true, true],
      [true, true],
    ]);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    message(typed("e"));
    expect(carried.at(-1)).toEqual([false, false]);
  });

  test("ends at a frame of another kind once one of its messages has come, and not before", () => {
    const { clock, message, series, typed } = connection();
    series.opened();
    series.otherFrame();
    message(typed("ab"));
    expect(series.addedFrom(WRITER, clock())).toBe(0);
    series.otherFrame();
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    const after = clock();
    message(typed("c"));
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    expect(clock()).toBeGreaterThan(after);
  });

  test("ends at the page's next SyncStep1, which begins the next series", () => {
    const { clock, message, series, typed } = connection();
    series.opened();
    message(typed("ab"));
    series.opened();
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    const from = clock();
    message(typed("c"));
    expect(series.addedFrom(WRITER, clock())).toBe(from);
  });

  test("ends with its socket, and records nothing while none runs", () => {
    const { clock, live, message, page, series, typed } = connection();
    live(typed("ab"));
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    series.opened();
    message(typed("c"));
    series.closed();
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    series.destroy();
    expect(answerSeriesOf(page)).toBeUndefined();
  });

  test("keeps what it recorded when its socket closes before its last part, for the next connection's series alone, which continues it, and drops it at that series' end", () => {
    const { clock, deleted, live, message, page, series, typed } = connection();
    const ends: boolean[] = [];
    series.onEnd((kept) => ends.push(kept));
    live(typed("x"));
    series.opened();
    message(typed("ab"));
    message(deleted(1));
    series.socketClosed();
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    series.closed();
    series.opened();
    expect(series.addedFrom(WRITER, clock())).toBe(1);
    expect(series.deleted()).toHaveLength(1);
    series.socketClosed();
    series.opened();
    const continued: boolean[] = [];
    page.on("beforeTransaction", (transaction: Y.Transaction) => {
      continued.push(series.continues(transaction));
    });
    message(typed("c"), true);
    expect(continued).toEqual([true]);
    expect(ends).toEqual([true, true, false]);
    series.opened();
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    expect(series.deleted()).toEqual([]);
  });

  test("keeps nothing when its socket closes before any of its messages has been applied", () => {
    const { clock, message, series, typed } = connection();
    series.opened();
    series.socketClosed();
    series.opened();
    message(typed("ab"));
    expect(series.addedFrom(WRITER, clock())).toBe(0);
    series.closed();
    series.opened();
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
  });
});
