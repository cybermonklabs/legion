import { describe, expect, test } from "bun:test";
import * as Y from "yjs";
import { AnswerSeries, answerSeriesOf } from "../src/answer-series";
import type { ItemId } from "../src/item-ranges";
import { applyYield } from "../src/promotion-yield";

const PROVIDER = { name: "the provider" };
const WRITER = 3;
const PAGE = 4;
/** The sockets a page's connection opens, as its series names them. */
const SOCKET = { name: "a socket" };
const NEXT_SOCKET = { name: "the next socket" };

/**
 * A page's document with its series, which decides what Yjs may collect as the transport has it
 * decide, with `syncMayCollect` the pending sync's answer where given, and another writer whose
 * typing the page receives.
 */
function connection(syncMayCollect?: () => boolean) {
  let mayCollect = () => true;
  const page = new Y.Doc({ gcFilter: () => mayCollect() });
  page.clientID = PAGE;
  const writer = new Y.Doc();
  writer.clientID = WRITER;
  const series = new AnswerSeries(page, PROVIDER, syncMayCollect);
  mayCollect = () => (syncMayCollect?.() ?? true) && series.mayCollect();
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
  /** Whether the page still holds the content of `client`'s item at `at`, which it deleted. */
  const holds = (at: number, client = WRITER): boolean => {
    const structs = page.store.clients.get(client) ?? [];
    const item = structs[Y.findIndexSS(structs, at)];
    return item instanceof Y.Item && item.deleted && !(item.content instanceof Y.ContentDeleted);
  };
  /**
   * Whether `copies`, asked where a transaction comes now, answers that an earlier message added
   * the writer's item at `at`.
   */
  const copied = (
    copies: (transaction: Y.Transaction) => ((id: ItemId) => boolean) | undefined,
    at: number
  ): boolean => {
    let answer = false;
    page.once("afterTransaction", (transaction: Y.Transaction) => {
      answer = copies(transaction)?.({ client: WRITER, clock: at }) === true;
    });
    page.transact(() => {});
    return answer;
  };
  return { clock, copied, deleted, holds, live, message, page, series, typed };
}

describe("a reconnect's answer series", () => {
  test("records what each of its messages deleted, and nothing the page's own transactions deleted", () => {
    const { deleted, live, message, page, series, typed } = connection();
    live(typed("abc"));
    series.opened(SOCKET);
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
    series.opened(SOCKET);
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
    series.opened(SOCKET);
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

  test("runs no series before the server marks where its answer starts: an Update before the marker is no message of the series, and the series begins at the marker", () => {
    const { clock, message, series, typed } = connection();
    message(typed("ab"));
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    series.opened(SOCKET);
    const from = clock();
    message(typed("c"));
    expect(series.addedFrom(WRITER, clock())).toBe(from);
  });

  test("ends at the page's next SyncStep1, which begins the next series", () => {
    const { clock, message, series, typed } = connection();
    series.opened(SOCKET);
    message(typed("ab"));
    series.opened(SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    const from = clock();
    message(typed("c"));
    expect(series.addedFrom(WRITER, clock())).toBe(from);
  });

  test("ends with its socket, and records nothing while none runs", () => {
    const { clock, live, message, page, series, typed } = connection();
    live(typed("ab"));
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    series.opened(SOCKET);
    message(typed("c"));
    series.closed();
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    series.destroy();
    expect(answerSeriesOf(page)).toBeUndefined();
  });

  test("ends at no socket's close but its own: an older socket that closes late, after the next one wrote its SyncStep1, leaves the next one's series running", () => {
    const { clock, message, series, typed } = connection();
    series.opened(SOCKET);
    series.closed();
    series.opened(NEXT_SOCKET);
    message(typed("ab"));
    series.socketClosed(SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(0);
    series.socketClosed(NEXT_SOCKET);
    series.opened(NEXT_SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(0);
  });

  test("keeps what it recorded when its socket closes before its last part, for the next connection's series alone, which continues it, and drops it at that series' end", () => {
    const { clock, deleted, live, message, page, series, typed } = connection();
    const ends: boolean[] = [];
    series.onEnd((kept) => ends.push(kept));
    live(typed("x"));
    series.opened(SOCKET);
    message(typed("ab"));
    message(deleted(1));
    series.socketClosed(SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    series.closed();
    series.opened(NEXT_SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(1);
    expect(series.deleted()).toHaveLength(1);
    series.socketClosed(NEXT_SOCKET);
    series.opened(SOCKET);
    const continued: boolean[] = [];
    page.on("beforeTransaction", (transaction: Y.Transaction) => {
      continued.push(series.continues(transaction));
    });
    message(typed("c"), true);
    expect(continued).toEqual([true]);
    expect(ends).toEqual([true, true, false]);
    series.opened(SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    expect(series.deleted()).toEqual([]);
  });

  test("keeps nothing when its socket closes before any of its messages has been applied", () => {
    const { clock, message, series, typed } = connection();
    series.opened(SOCKET);
    series.socketClosed(SOCKET);
    series.opened(NEXT_SOCKET);
    message(typed("ab"));
    expect(series.addedFrom(WRITER, clock())).toBe(0);
    series.closed();
    series.opened(NEXT_SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
  });

  /** A series that kept what it recorded at its socket's close: an answer's first message, then the close. */
  const dropped = () => {
    const parts = connection();
    parts.live(parts.typed("x"));
    parts.series.opened(SOCKET);
    parts.message(parts.typed("ab"));
    parts.series.socketClosed(SOCKET);
    return parts;
  };

  test("begins the next series with a copy of what it kept, which that series' own messages extend", () => {
    const { clock, message, series, typed } = dropped();
    series.opened(NEXT_SOCKET);
    message(typed("c"));
    expect(series.addedFrom(WRITER, clock())).toBe(1);
  });

  test("takes in none of the live Updates that come while what it kept waits for the next answer's marker, nor the page's own transactions: they read on their own, and the next series begins with what the dropped one recorded alone", () => {
    const { clock, live, page, series, typed } = dropped();
    const kept = clock();
    live(typed("c"));
    page.getText("own").insert(0, "o");
    const own = Y.getState(page.store, PAGE);
    series.opened(NEXT_SOCKET);
    expect(series.addedFrom(WRITER, kept)).toBe(1);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    expect(series.addedFrom(PAGE, own)).toBe(own);
  });

  test("ends the wait at the SyncStep2 of an answer that came with no marker, from a server that writes none, which drops what it kept: a later marked series begins with nothing", () => {
    const { clock, live, message, series, typed } = dropped();
    const ends: boolean[] = [];
    series.onEnd((kept) => ends.push(kept));
    live(typed("c"));
    message(typed("d"), true);
    expect(ends).toEqual([false]);
    series.opened(NEXT_SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
  });

  test("keeps the wait across a second drop before any marker, whose socket's close ends nothing: the next marked series begins with what it kept", () => {
    const { clock, series } = dropped();
    const kept = clock();
    series.socketClosed(NEXT_SOCKET);
    series.opened(SOCKET);
    expect(series.addedFrom(WRITER, kept)).toBe(1);
  });

  test("drops what it kept when the page closes, which destroys its connection: a series opened after begins with nothing", () => {
    const { clock, page, series } = dropped();
    series.destroy();
    expect(answerSeriesOf(page)).toBeUndefined();
    series.opened(NEXT_SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
  });

  test("keeps what it kept across a socket's open, with no close of the page (a control): the next series begins with it", () => {
    const { clock, series } = dropped();
    series.socketOpened(NEXT_SOCKET);
    series.opened(NEXT_SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(1);
  });

  test("lets what its messages deleted go once it ends, which a message other than its last keeps until then", () => {
    const { deleted, holds, live, message, series, typed } = connection();
    live(typed("abc"));
    series.opened(SOCKET);
    message(deleted(1));
    expect(holds(0)).toBe(true);
    message(typed("d"), true);
    expect(holds(0)).toBe(false);
  });

  test("keeps what its messages deleted past its socket's close, for the next series, which lets it go at its end", () => {
    const { deleted, holds, live, message, series, typed } = connection();
    live(typed("abc"));
    series.opened(SOCKET);
    message(deleted(1));
    series.socketClosed(SOCKET);
    expect(holds(0)).toBe(true);
    series.opened(NEXT_SOCKET);
    message(typed("d"), true);
    expect(holds(0)).toBe(false);
  });

  test("ends a series as its socket's close does where the next socket opens before that close: what it recorded waits for the next marked series, which begins with it, and the late close, after the next SyncStep1, ends nothing", () => {
    const { clock, live, message, series, typed } = connection();
    const ends: boolean[] = [];
    series.onEnd((kept) => ends.push(kept));
    live(typed("x"));
    series.opened(SOCKET);
    message(typed("ab"));
    series.socketOpened(NEXT_SOCKET);
    series.syncStep1Written(NEXT_SOCKET);
    series.socketClosed(SOCKET);
    expect(ends).toEqual([true]);
    series.opened(NEXT_SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(1);
    series.socketClosed(SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(1);
  });

  test("ends a series with nothing kept where the next socket's open ends it as its last part would (a control): the next marked series begins with nothing", () => {
    const { clock, live, message, series, typed } = connection();
    live(typed("x"));
    series.opened(SOCKET);
    message(typed("ab"));
    series.closed();
    series.syncStep1Written(NEXT_SOCKET);
    series.socketClosed(SOCKET);
    series.opened(NEXT_SOCKET);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
  });

  test("reads the next socket's open as the close of the socket an answer with no marker came on, where that close comes later: the next SyncStep1's record goes on from what that answer's messages added, and the late close ends nothing", () => {
    const { copied, message, series, typed } = connection();
    series.syncStep1Written(SOCKET);
    message(typed("ab"));
    series.socketOpened(NEXT_SOCKET);
    series.syncStep1Written(NEXT_SOCKET);
    series.socketClosed(SOCKET);
    expect(copied((transaction) => series.unmarkedCopies(transaction), 0)).toBe(true);
  });

  test("reads, with the next socket's open read as nothing, the late close of the socket an answer with no marker came on as no drop of it (a control): the next SyncStep1's record begins with nothing", () => {
    const { copied, message, series, typed } = connection();
    series.syncStep1Written(SOCKET);
    message(typed("ab"));
    series.syncStep1Written(NEXT_SOCKET);
    series.socketClosed(SOCKET);
    expect(copied((transaction) => series.unmarkedCopies(transaction), 0)).toBe(false);
  });

  test("lets Yjs collect what another transaction in the batch of a message other than its last deletes, such as a promotion yield written from that message's afterTransaction, while it keeps that message's own deletes until it ends (a control)", () => {
    const { deleted, holds, live, message, page, series, typed } = connection();
    live(typed("abc"));
    page.getText("own").insert(0, "yz");
    series.opened(SOCKET);
    page.on("afterTransaction", (transaction: Y.Transaction) => {
      if (series.holdsRecord(transaction)) {
        applyYield(page, [{ id: { client: PAGE, clock: 0 }, length: 1 }]);
      }
    });
    message(deleted(1));
    expect([holds(0, PAGE), holds(0)]).toEqual([false, true]);
    message(typed("d"), true);
    expect(holds(0)).toBe(false);
  });

  /** `deleteSet` as each client's runs of deleted clocks, `[clock, length]`. */
  const runsOf = (deleteSet: Y.Transaction["deleteSet"]) =>
    [...deleteSet.clients].map(([client, runs]) => [
      client,
      runs.map(({ clock, len }) => [clock, len]),
    ]);

  /**
   * A page that made the writer's a of ay bold on its own, as format items `PAGE:0` before it and
   * `PAGE:1` after it, then a series whose first message deletes that a: Yjs's format cleanup after
   * that message deletes `PAGE:0`, which sets nothing any more, as a local transaction of no origin.
   * `syncMayCollect` is the pending sync's answer, where given.
   */
  const formatted = (syncMayCollect?: () => boolean) => {
    const parts = connection(syncMayCollect);
    parts.live(parts.typed("ay"));
    parts.page.getText("t").format(0, 1, { bold: true });
    parts.series.opened(SOCKET);
    return parts;
  };

  test("records the format cleanup Yjs runs after a message other than its last as part of that message, and keeps what it deleted until the series ends", () => {
    const { deleted, holds, message, series, typed } = formatted();
    message(deleted(1));
    expect(series.deleted().map(runsOf)).toEqual([[[WRITER, [[0, 1]]]], [[PAGE, [[0, 1]]]]]);
    expect(holds(0, PAGE)).toBe(true);
    message(typed("b"), true);
    expect(holds(0, PAGE)).toBe(false);
  });

  test("leaves what the format cleanup it recorded deleted to a pending sync that keeps that cleanup as an edit of the page's until the server answers it; the series' end collects it where the sync lets it go (a control)", () => {
    const held: boolean[] = [];
    for (const keeps of [true, false]) {
      // As the pending sync keeps a local transaction of no origin, from its afterTransaction to
      // its afterTransactionCleanup, through listeners registered after the series' own.
      let keeping = false;
      const { deleted, holds, message, page, typed } = formatted(() => !keeping);
      page.on("afterTransaction", (transaction: Y.Transaction) => {
        keeping = keeps && transaction.local && transaction.origin === null;
      });
      page.on("afterTransactionCleanup", () => {
        keeping = false;
      });
      message(deleted(1));
      message(typed("b"), true);
      held.push(holds(0, PAGE));
    }
    expect(held).toEqual([true, false]);
  });

  test("records no other transaction that begins between that message's afterTransaction and its afterTransactionCleanup (a control): one a listener of that afterTransaction writes, with its own origin or with none, stays apart from the series, and Yjs collects what it deletes", () => {
    const writes: readonly ((page: Y.Doc) => void)[] = [
      (page) => applyYield(page, [{ id: { client: PAGE, clock: 2 }, length: 1 }]),
      (page) => page.transact(() => page.getText("own").delete(0, 1)),
    ];
    for (const write of writes) {
      const { deleted, holds, message, page, series } = formatted();
      page.getText("own").insert(0, "yz");
      page.on("afterTransaction", (transaction: Y.Transaction) => {
        if (series.holdsRecord(transaction)) write(page);
      });
      message(deleted(1));
      expect(series.deleted().map(runsOf)).toEqual([[[WRITER, [[0, 1]]]], [[PAGE, [[0, 1]]]]]);
      expect([holds(0, PAGE), holds(2, PAGE)]).toEqual([true, false]);
    }
  });

  test("answers that the kept set added its items, as copies that came earlier, while it waits and through the series that begins with it, and no longer once that series ends; a live Update before the drop is no part of it", () => {
    const { copied, message, series, typed } = dropped();
    const kept = (transaction: Y.Transaction) => series.droppedCopies(transaction);
    expect([copied(kept, 0), copied(kept, 1)]).toEqual([false, true]);
    series.opened(NEXT_SOCKET);
    expect(copied(kept, 1)).toBe(true);
    message(typed("c"), true);
    expect(copied(kept, 1)).toBe(false);
  });

  test("answers that an answer with no marker whose socket closed before its SyncStep2 added its items, through the end of the series the next marker begins", () => {
    const { copied, message, series, typed } = connection();
    series.syncStep1Written(SOCKET);
    message(typed("ab"));
    series.socketClosed(SOCKET);
    series.syncStep1Written(NEXT_SOCKET);
    series.opened(NEXT_SOCKET);
    expect(copied((transaction) => series.droppedCopies(transaction), 0)).toBe(true);
    expect(copied((transaction) => series.earlierCopies(transaction), 0)).toBe(true);
    message(typed("c"), true);
    expect(copied((transaction) => series.earlierCopies(transaction), 0)).toBe(false);
  });

  test("answers no copies of an answer with no marker that ended, nor of a series that began with nothing (a control)", () => {
    const { copied, message, series, typed } = connection();
    series.syncStep1Written(SOCKET);
    message(typed("ab"), true);
    series.socketClosed(SOCKET);
    series.syncStep1Written(NEXT_SOCKET);
    series.opened(NEXT_SOCKET);
    message(typed("c"));
    expect(copied((transaction) => series.earlierCopies(transaction), 0)).toBe(false);
  });

  test("answers both records where an answer with no marker comes while the kept set waits: the kept set's items and that answer's, until its SyncStep2 ends the wait", () => {
    const { clock, copied, message, series, typed } = dropped();
    series.syncStep1Written(NEXT_SOCKET);
    const answered = clock();
    message(typed("c"));
    const earlier = (transaction: Y.Transaction) => series.earlierCopies(transaction);
    expect([copied(earlier, 1), copied(earlier, answered)]).toEqual([true, true]);
    message(typed("d"), true);
    expect([copied(earlier, 1), copied(earlier, answered)]).toEqual([false, true]);
  });

  /**
   * An answer with no marker whose first message brings the writer's ab and whose socket closes
   * before its SyncStep2; then the page's next SyncStep1, and the marker of that answer.
   */
  const unmarkedThenMarked = () => {
    const parts = connection();
    parts.series.syncStep1Written(SOCKET);
    parts.message(parts.typed("ab"));
    parts.series.socketClosed(SOCKET);
    parts.series.syncStep1Written(NEXT_SOCKET);
    parts.series.opened(NEXT_SOCKET);
    return parts;
  };

  test("keeps what an answer with no marker whose socket closed before its SyncStep2 added across a drop of the series the next marker begins before any part, as a kept set: the series after answers for its items through its end", () => {
    const { copied, message, series, typed } = unmarkedThenMarked();
    const kept = (transaction: Y.Transaction) => series.droppedCopies(transaction);
    series.socketClosed(NEXT_SOCKET);
    expect(copied(kept, 0)).toBe(true);
    series.syncStep1Written(SOCKET);
    series.opened(SOCKET);
    expect(copied(kept, 0)).toBe(true);
    message(typed("c"), true);
    expect(copied(kept, 0)).toBe(false);
  });

  test("keeps it across a drop of that series after a part, with what the series recorded: the series after answers for both through its end", () => {
    const { clock, copied, message, series, typed } = unmarkedThenMarked();
    const part = clock();
    message(typed("c"));
    series.socketClosed(NEXT_SOCKET);
    series.syncStep1Written(SOCKET);
    series.opened(SOCKET);
    const kept = (transaction: Y.Transaction) => series.droppedCopies(transaction);
    expect([copied(kept, 0), copied(kept, part)]).toEqual([true, true]);
    message(typed("d"), true);
    expect([copied(kept, 0), copied(kept, part)]).toEqual([false, false]);
  });

  test("ends what it keeps so with the kept set, at the SyncStep2 of an answer that comes with no marker (a control): that answer's items answer on, and the dropped answer's no longer", () => {
    const { clock, copied, message, series, typed } = unmarkedThenMarked();
    series.socketClosed(NEXT_SOCKET);
    series.syncStep1Written(SOCKET);
    const answered = clock();
    message(typed("c"));
    const earlier = (transaction: Y.Transaction) => series.earlierCopies(transaction);
    expect([copied(earlier, 0), copied(earlier, answered)]).toEqual([true, true]);
    message(typed("d"), true);
    expect([copied(earlier, 0), copied(earlier, answered)]).toEqual([false, true]);
  });

  test("drops at the marker what the next socket's messages added before it, which read as live frames, from the record that goes on from an answer with no marker whose socket closed before its SyncStep2: the series answers for that answer's items alone, as the marker drops them where no answer was dropped (a control)", () => {
    const read: boolean[][] = [];
    for (const drops of [true, false]) {
      const { clock, copied, message, series, typed } = connection();
      series.syncStep1Written(SOCKET);
      message(typed("ab"), !drops);
      if (drops) series.socketClosed(SOCKET);
      series.syncStep1Written(NEXT_SOCKET);
      const live = clock();
      message(typed("c"));
      const earlier = (transaction: Y.Transaction) => series.earlierCopies(transaction);
      expect(copied(earlier, live)).toBe(true);
      series.opened(NEXT_SOCKET);
      read.push([copied(earlier, 0), copied(earlier, live)]);
    }
    expect(read).toEqual([
      [true, false],
      [false, false],
    ]);
  });
});
