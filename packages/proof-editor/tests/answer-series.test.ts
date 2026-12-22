import { describe, expect, jest, spyOn, test } from "bun:test";
import * as Y from "yjs";
import { earlierCopiesFallbacks, readAloneFallback } from "../src/answer-fallback-reports";
import {
  ANSWER_BOUND_MS,
  type AnswerFallback,
  AnswerSeries,
  type EarlierCopies,
} from "../src/answer-series";
import { applyYield } from "../src/promotion-yield";

const PROVIDER = { name: "the provider" };
const WRITER = 3;
const PAGE = 4;
/** The sockets a page's connection opens, as its series names them. */
const SOCKET = { name: "a socket" };
const NEXT_SOCKET = { name: "the next socket" };

/**
 * A page's document with its series, which decides what Yjs may collect, asking `keptBySync`, a
 * pending sync's answer, where given, and another writer whose typing the page receives.
 */
function connection(keptBySync?: (transaction: Y.Transaction) => boolean) {
  let mayCollect = () => true;
  const page = new Y.Doc({ gcFilter: () => mayCollect() });
  page.clientID = PAGE;
  const writer = new Y.Doc();
  writer.clientID = WRITER;
  const series = new AnswerSeries(page, PROVIDER, keptBySync);
  mayCollect = () => series.mayCollect();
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
    series.arriving(last, update);
    Y.applyUpdate(page, update, PROVIDER);
  };
  /** Hands the page `update` as the provider applies an Update with no series running. */
  const live = (update: Uint8Array): void => message(update);
  /**
   * Hands the page `update` as the connection hands it a sync message `socket` brought, the
   * SyncStep2 if `last`: the join window of that socket takes it, or it applies now. Answers
   * whether the window took it.
   */
  const arrive = (socket: unknown, update: Uint8Array, last = false): boolean => {
    const apply = (): void => message(update, last);
    if (series.takes(socket, last, apply)) return true;
    apply();
    return false;
  };
  const clock = (): number => Y.getState(page.store, WRITER);
  /** Whether the page still holds the content of `client`'s item at `at`, which it deleted. */
  const holds = (at: number, client = WRITER): boolean => {
    const structs = page.store.clients.get(client) ?? [];
    const item = structs[Y.findIndexSS(structs, at)];
    return item instanceof Y.Item && item.deleted && !(item.content instanceof Y.ContentDeleted);
  };
  /**
   * Whether `copies`, asked where a transaction comes now, answers a record of an earlier
   * message that added the writer's item at `at`.
   */
  const copied = (
    copies: (transaction: Y.Transaction) => readonly EarlierCopies[] | undefined,
    at: number
  ): boolean => {
    let answer = false;
    page.once("afterTransaction", (transaction: Y.Transaction) => {
      answer =
        copies(transaction)?.some(({ copied }) => copied({ client: WRITER, clock: at })) === true;
    });
    page.transact(() => {});
    return answer;
  };
  return { arrive, clock, copied, deleted, holds, live, message, page, series, typed, writer };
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

  test("answers the delete set of the frame a transaction applies only while that frame applies, and of the series' messages only while the series runs or what it kept waits: a transaction that applies no frame the connection handed over gets none, the next series names no message of an ended one, and an answer with no marker drops what a dropped series kept", () => {
    const { message, page, series, writer } = connection();
    // Each frame is the update of one transaction of the writer, whose delete set names only what
    // that transaction deleted; a state update names every delete of its writer.
    const text = writer.getText("t");
    const frames: Uint8Array[] = [];
    writer.on("update", (update: Uint8Array) => frames.push(update));
    const edited = (edit: () => void): Uint8Array => {
      const at = frames.length;
      edit();
      return frames[at];
    };
    const typed = (letter: string) => edited(() => text.insert(text.length, letter));
    message(typed("abc"));
    const named: (readonly boolean[] | undefined)[] = [];
    page.on("afterTransaction", (transaction: Y.Transaction) => {
      if (transaction.origin !== PROVIDER) return;
      const names = series.frameDeleted(transaction, true);
      named.push(names && [0, 1].map((clock) => names({ client: WRITER, clock })));
    });
    series.opened(SOCKET);
    message(edited(() => text.delete(0, 1)));
    message(typed("d"));
    Y.applyUpdate(page, typed("e"), PROVIDER);
    message(typed("f"), true);
    series.opened(SOCKET);
    message(edited(() => text.delete(0, 1)));
    series.socketClosed(SOCKET);
    message(typed("g"));
    message(typed("h"), true);
    series.opened(NEXT_SOCKET);
    message(typed("i"));
    expect(named).toEqual([
      [true, false],
      [true, false],
      undefined,
      [true, false],
      [false, true],
      [false, false],
      [false, false],
      [false, false],
    ]);
  });

  test("records what each of its messages added, and nothing of the page's own transactions or of one no message brings", () => {
    const { clock, message, page, series, typed } = connection();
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
    const { clock, live, message, series, typed } = connection();
    live(typed("ab"));
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    series.opened(SOCKET);
    message(typed("c"));
    series.closed();
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    series.destroy();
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

  /**
   * A series an answer's first message began, the writer's ab after a live x, with whether each
   * series that ended since kept what it recorded.
   */
  const firstPart = () => {
    const parts = connection();
    const ends: boolean[] = [];
    parts.series.onEnd((kept) => ends.push(kept));
    parts.live(parts.typed("x"));
    parts.series.opened(SOCKET);
    parts.message(parts.typed("ab"));
    return { ...parts, ends };
  };

  test("keeps what it recorded when its socket closes before its last part, for the next connection's series alone, which continues it, and drops it at that series' end", () => {
    const { clock, deleted, ends, message, page, series, typed } = firstPart();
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
    const parts = firstPart();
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
    const { clock, series } = dropped();
    series.destroy();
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
    const { clock, ends, series } = firstPart();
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
   * `keptBySync` is the pending sync's answer, where given.
   */
  const formatted = (keptBySync?: (transaction: Y.Transaction) => boolean) => {
    const parts = connection(keptBySync);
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

  test("leaves what the format cleanup it recorded deleted to a pending sync that keeps that cleanup as an edit of the page's until the server answers it; the series' end collects it where the sync lets it go (a contrast), and where the series asks no sync (a control)", () => {
    // The pending sync keeps a local transaction of no origin, as it keeps the page's edits.
    const keepsTheCleanup = (transaction: Y.Transaction) =>
      transaction.local && transaction.origin === null;
    const held = [keepsTheCleanup, () => false, undefined].map((keptBySync) => {
      const { deleted, holds, message, typed } = formatted(keptBySync);
      message(deleted(1));
      message(typed("b"), true);
      return holds(0, PAGE);
    });
    expect(held).toEqual([true, false, false]);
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

  test("keeps at the marker what that socket's messages added before it, which only frames applied after the bound do, beside the record that goes on from an answer with no marker whose socket closed before its SyncStep2: the series answers for both through its end and past a drop of it; with that record ended at the marker (a control), it answers for the dropped answer's items alone", () => {
    const play = (late: boolean) => {
      const { clock, copied, message, series, typed } = connection();
      series.syncStep1Written(SOCKET);
      message(typed("ab"));
      series.socketClosed(SOCKET);
      series.syncStep1Written(NEXT_SOCKET);
      const live = clock();
      message(typed("c"));
      const earlier = (transaction: Y.Transaction) => series.earlierCopies(transaction);
      const ended = late
        ? undefined
        : spyOn(
            series as unknown as { addedBeforeTheMarker: () => unknown[] },
            "addedBeforeTheMarker"
          ).mockReturnValue([]);
      series.opened(NEXT_SOCKET);
      ended?.mockRestore();
      const read = [[copied(earlier, 0), copied(earlier, live)]];
      series.socketClosed(NEXT_SOCKET);
      series.syncStep1Written(SOCKET);
      series.opened(SOCKET);
      read.push([copied(earlier, 0), copied(earlier, live)]);
      message(typed("d"), true);
      read.push([copied(earlier, 0), copied(earlier, live)]);
      return read;
    };
    expect(play(true)).toEqual([
      [true, true],
      [true, true],
      [false, false],
    ]);
    expect(play(false)).toEqual([
      [true, false],
      [true, false],
      [false, false],
    ]);
  });
});

/** An update that brings nothing, as the SyncStep2 of an answer with nothing left. */
const NOTHING = Y.encodeStateAsUpdate(new Y.Doc());

/** What `writer` types at the end of its text, as an update of that typing alone. */
function typing(writer: Y.Doc, text: string): Uint8Array {
  const from = Y.encodeStateVector(writer);
  writer.getText("t").insert(writer.getText("t").length, text);
  return Y.encodeStateAsUpdate(writer, from);
}

/** Answers what `run` answers, run on Bun's fake timers, with the real ones back after it. */
function onFakeTimers<T>(run: () => T): T {
  jest.useFakeTimers();
  try {
    return run();
  } finally {
    jest.useRealTimers();
  }
}

/** What a row's steps take of a connection: its series, and the messages it hands the page. */
interface Steps {
  readonly series: AnswerSeries;
  readonly message: (update: Uint8Array, last?: boolean) => void;
  readonly typed: (text: string) => Uint8Array;
}

describe("the answer-start marker's guard", () => {
  /**
   * Runs `steps` on a fresh connection, then hands the page a message, and answers whether a
   * series carried it and continued from an earlier message; with every marker counted where
   * `guarded` is false, a control.
   */
  const after = (steps: (parts: Steps) => void, guarded = true): [boolean, boolean] => {
    const parts = connection();
    const { message, page, series, typed } = parts;
    if (!guarded) spyOn(series, "marked").mockImplementation((socket) => series.opened(socket));
    steps(parts);
    let read: [boolean, boolean] = [false, false];
    page.once("afterTransaction", (transaction: Y.Transaction) => {
      read = [series.carries(transaction), series.continues(transaction)];
    });
    message(typed("z"));
    return read;
  };
  const CASES: readonly (readonly [string, (parts: Steps) => void])[] = [
    ["before the page's SyncStep1", ({ series }) => series.marked(SOCKET)],
    [
      "while the page's SyncStep1 on its socket is unanswered",
      ({ series }) => {
        series.syncStep1Written(SOCKET);
        series.marked(SOCKET);
      },
    ],
    [
      "after the answer's SyncStep2",
      ({ message, series }) => {
        series.syncStep1Written(SOCKET);
        message(NOTHING, true);
        series.marked(SOCKET);
      },
    ],
    [
      "inside the series a marker began, after its first part",
      ({ message, series, typed }) => {
        series.syncStep1Written(SOCKET);
        series.marked(SOCKET);
        message(typed("a"));
        series.marked(SOCKET);
      },
    ],
    [
      "on another socket than the SyncStep1's",
      ({ series }) => {
        series.syncStep1Written(SOCKET);
        series.marked(NEXT_SOCKET);
      },
    ],
    [
      "after the SyncStep1's socket closed",
      ({ series }) => {
        series.syncStep1Written(SOCKET);
        series.socketClosed(SOCKET);
        series.marked(SOCKET);
      },
    ],
    [
      "after the page's next socket opened",
      ({ series }) => {
        series.syncStep1Written(SOCKET);
        series.socketOpened(NEXT_SOCKET);
        series.marked(SOCKET);
      },
    ],
  ];
  test("counts a marker only while the page's SyncStep1 on its socket is unanswered, so a copy of a peer's marker that a server of the release before relays begins no series; with every marker counted (a control), each begins one, and a second marker inside a series ends it and begins the next", () => {
    const read = (guarded: boolean) =>
      CASES.map(([when, steps]) => [when, ...after(steps, guarded)]);
    expect(read(true)).toEqual([
      ["before the page's SyncStep1", false, false],
      ["while the page's SyncStep1 on its socket is unanswered", true, false],
      ["after the answer's SyncStep2", false, false],
      ["inside the series a marker began, after its first part", true, true],
      ["on another socket than the SyncStep1's", false, false],
      ["after the SyncStep1's socket closed", false, false],
      ["after the page's next socket opened", false, false],
    ]);
    expect(read(false)).toEqual([
      ["before the page's SyncStep1", true, false],
      ["while the page's SyncStep1 on its socket is unanswered", true, false],
      ["after the answer's SyncStep2", true, false],
      ["inside the series a marker began, after its first part", true, false],
      ["on another socket than the SyncStep1's", true, false],
      ["after the SyncStep1's socket closed", true, false],
      ["after the page's next socket opened", true, false],
    ]);
  });
});

describe("a socket's join window", () => {
  /** Records, for each transaction that applies a message, the page's text and whether the series suppresses it. */
  const watch = (page: Y.Doc, series: AnswerSeries): [string, boolean][] => {
    const seen: [string, boolean][] = [];
    page.on("afterTransaction", (transaction: Y.Transaction) => {
      if (transaction.origin === PROVIDER) {
        seen.push([page.getText("t").toString(), series.suppresses(transaction)]);
      }
    });
    return seen;
  };

  /**
   * A connection whose socket opened, with what `watch` records of it; with the window lifted
   * where `window` is false, a control, so each frame applies as it comes.
   */
  const opened = (window = true) => {
    const parts = connection();
    if (!window) spyOn(parts.series, "takes").mockReturnValue(false);
    const seen = watch(parts.page, parts.series);
    parts.series.socketOpened(SOCKET);
    return { ...parts, seen };
  };

  test("holds each Update its socket brings from the socket's open, before and after the page's SyncStep1, until the marked series ends, and then, a microtask later, applies them in the order they came, none suppressed: one the answer brought integrates nothing, and one it lacked applies after it; with the window lifted (a control), each applies as it comes, before the answer", async () => {
    const play = async (window: boolean) => {
      const { arrive, page, seen, series, writer } = opened(window);
      const taken = [arrive(SOCKET, typing(writer, "a"))];
      series.syncStep1Written(SOCKET);
      const answer = Y.encodeStateAsUpdate(writer);
      taken.push(arrive(SOCKET, typing(writer, "b")));
      const before = page.getText("t").toString();
      series.marked(SOCKET);
      taken.push(arrive(SOCKET, answer), arrive(SOCKET, NOTHING, true));
      const atTheEnd = page.getText("t").toString();
      await Promise.resolve();
      return { atTheEnd, before, seen, taken };
    };
    expect(await play(true)).toEqual({
      atTheEnd: "a",
      before: "",
      seen: [
        ["a", false],
        ["a", false],
        ["a", false],
        ["ab", false],
      ],
      taken: [true, true, false, false],
    });
    expect((await play(false)).before).toBe("ab");
  });

  test("ends at a SyncStep2 that no marker came before: applies the frames it held, that answer's parts among them, then the SyncStep2, in the order they came, each suppressed; a live Update after it is neither held nor suppressed; with the window lifted (a control), none is suppressed", () => {
    const play = (window: boolean) => {
      const { arrive, seen, series, writer } = opened(window);
      const taken = [arrive(SOCKET, typing(writer, "a"))];
      series.syncStep1Written(SOCKET);
      taken.push(arrive(SOCKET, typing(writer, "b")), arrive(SOCKET, typing(writer, "c"), true));
      taken.push(arrive(SOCKET, typing(writer, "d")));
      series.destroy();
      return { seen, taken };
    };
    expect(play(true)).toEqual({
      seen: [
        ["a", true],
        ["ab", true],
        ["abc", true],
        ["abcd", false],
      ],
      taken: [true, true, true, false],
    });
    expect(play(false).seen.map(([, suppressed]) => suppressed)).toEqual([
      false,
      false,
      false,
      false,
    ]);
  });

  test("drops what it held, none of it applied, at its socket's close before any marker, at that close after a part of the series its marker began, and at the open of the page's next socket before that close; the answer to the next SyncStep1 brings it; with the window lifted (a control), it applies as it comes", async () => {
    type End = (series: AnswerSeries, part: () => void) => void;
    const ENDS: readonly (readonly [string, End])[] = [
      ["its socket's close before any marker", (series) => series.socketClosed(SOCKET)],
      [
        "its socket's close after a part of the series",
        (series, part) => {
          series.marked(SOCKET);
          part();
          series.socketClosed(SOCKET);
        },
      ],
      [
        "the next socket's open before that close",
        (series) => {
          series.socketOpened(NEXT_SOCKET);
          series.socketClosed(SOCKET);
        },
      ],
    ];
    /** Another writer's typing, which the room broadcast before it answered, held in the window. */
    const play = async (end: End, window: boolean) => {
      const { arrive, page, series, writer } = connection();
      if (!window) spyOn(series, "takes").mockReturnValue(false);
      const other = new Y.Doc();
      other.clientID = WRITER + 2;
      const answered = typing(writer, "x");
      series.socketOpened(SOCKET);
      series.syncStep1Written(SOCKET);
      other.getText("u").insert(0, "a");
      arrive(SOCKET, Y.encodeStateAsUpdate(other));
      end(series, () => arrive(SOCKET, answered));
      await Promise.resolve();
      const dropped = page.getText("u").toString();
      series.socketOpened(NEXT_SOCKET);
      series.syncStep1Written(NEXT_SOCKET);
      series.marked(NEXT_SOCKET);
      const room = Y.mergeUpdates([Y.encodeStateAsUpdate(writer), Y.encodeStateAsUpdate(other)]);
      arrive(NEXT_SOCKET, Y.diffUpdate(room, Y.encodeStateVector(page)), true);
      await Promise.resolve();
      return [dropped, page.getText("u").toString()];
    };
    const read = async (window: boolean) => {
      const reads: string[][] = [];
      for (const [name, end] of ENDS) reads.push([name, ...(await play(end, window))]);
      return reads;
    };
    expect(await read(true)).toEqual([
      ["its socket's close before any marker", "", "a"],
      ["its socket's close after a part of the series", "", "a"],
      ["the next socket's open before that close", "", "a"],
    ]);
    expect((await read(false)).map(([, dropped]) => dropped)).toEqual(["a", "a", "a"]);
  });

  test("drops what it holds at the page's close, before its window ends and after a marked series ended but before the microtask that applies them; without the close (a control), the marked series' end applies them", async () => {
    const read = async (ended: boolean, closes: boolean) => {
      const { arrive, page, series, writer } = connection();
      series.socketOpened(SOCKET);
      series.syncStep1Written(SOCKET);
      arrive(SOCKET, typing(writer, "a"));
      if (ended) {
        series.marked(SOCKET);
        arrive(SOCKET, NOTHING, true);
      }
      if (closes) series.destroy();
      await Promise.resolve();
      return page.getText("t").toString();
    };
    expect([await read(false, true), await read(true, true)]).toEqual(["", ""]);
    expect(await read(true, false)).toBe("a");
  });

  test("ends before the frames it held apply, so each applies once and the next socket's window holds that socket's frames, where its socket closes while they apply and the next socket opens, as a frame's apply can close it; a close before the SyncStep2 (a contrast) drops them all", () => {
    const play = (closesFirst: boolean) => {
      const { message, page, series, writer } = connection();
      const applied: string[] = [];
      const reconnects = () => {
        series.socketClosed(SOCKET);
        series.socketOpened(NEXT_SOCKET);
      };
      const frame = (text: string, last = false) => {
        const update = typing(writer, text);
        return () => {
          applied.push(text);
          message(update, last);
          reconnects();
        };
      };
      series.socketOpened(SOCKET);
      series.syncStep1Written(SOCKET);
      series.takes(SOCKET, false, frame("a"));
      series.takes(SOCKET, false, frame("b"));
      if (closesFirst) reconnects();
      series.takes(SOCKET, true, frame("c", true));
      const next = series.takes(NEXT_SOCKET, false, () => applied.push("the next socket's"));
      series.destroy();
      return { applied, next, text: page.getText("t").toString() };
    };
    expect(play(false)).toEqual({ applied: ["a", "b", "c"], next: true, text: "abc" });
    expect(play(true)).toEqual({ applied: [], next: true, text: "" });
  });

  test(`ends its hold ${ANSWER_BOUND_MS} ms after the page's SyncStep1 where neither a marker nor a SyncStep2 came: it applies what it held in the order it came, suppressed, and applies later frames immediately, still suppressed until the answer begins or ends; with a marker before the bound (a control), nothing applies at that time`, () => {
    const play = (marked: boolean) =>
      onFakeTimers(() => {
        const { arrive, page, seen, series, writer } = opened();
        series.syncStep1Written(SOCKET);
        const taken = [arrive(SOCKET, typing(writer, "a"))];
        if (marked) series.marked(SOCKET);
        jest.advanceTimersByTime(ANSWER_BOUND_MS - 1);
        const before = page.getText("t").toString();
        jest.advanceTimersByTime(1);
        taken.push(arrive(SOCKET, typing(writer, "b")));
        series.destroy();
        return { before, seen, taken };
      });
    expect(play(false)).toEqual({
      before: "",
      seen: [
        ["a", true],
        ["ab", true],
      ],
      taken: [true, true],
    });
    expect(play(true).seen).toEqual([["", false]]);
  });

  /** The fallbacks a window answered, each with the page's text then; its asks; the text at the end. */
  type Reports = readonly [
    reports: readonly (readonly [AnswerFallback, string])[],
    tested: number,
    text: string,
  ];

  /**
   * Plays `steps` after the socket's open and the page's SyncStep1 on a page that holds the
   * writer's abc: frames that type or delete, the bound, the marker, the SyncStep2, alone or as a
   * frame that types or deletes, and the socket's close. It watches the page as the carry does: for
   * each frame the series reads alone, it asks for the case of its window's record, with whether
   * the frame left an element with no carry, here whether it deleted anything
   * (`readAloneFallback`), and counts how often that was asked.
   */
  const reportsOf = (steps: string): Reports =>
    onFakeTimers(() => {
      const { arrive, deleted, live, page, series, typed } = connection();
      live(typed("abc"));
      const reports: [AnswerFallback, string][] = [];
      let tested = 0;
      page.on("afterTransaction", (transaction: Y.Transaction) => {
        const alone = series.readAloneCopies(transaction);
        const fallback =
          alone &&
          readAloneFallback(alone, () => {
            tested += 1;
            return transaction.deleteSet.clients.size > 0;
          });
        if (fallback !== undefined) reports.push([fallback, page.getText("t").toString()]);
      });
      series.socketOpened(SOCKET);
      series.syncStep1Written(SOCKET);
      const letters = [..."def"];
      for (const step of steps.split(", ")) {
        const last = step.startsWith("the SyncStep2");
        if (step.endsWith("types")) arrive(SOCKET, typed(letters.shift() ?? ""), last);
        else if (step.endsWith("deletes")) arrive(SOCKET, deleted(1), last);
        else if (step === "the SyncStep2") arrive(SOCKET, NOTHING, true);
        else if (step === "the bound") jest.advanceTimersByTime(ANSWER_BOUND_MS);
        else if (step === "the marker") series.marked(SOCKET);
        else if (step === "the socket's close") series.socketClosed(SOCKET);
        else throw new Error(`no step reads ${step}`);
      }
      series.destroy();
      return [reports, tested, page.getText("t").toString()];
    });

  test("answers a window's fallback once, after the first frame it read alone that deletes, by the case in force then: answer-bound where the bound ended its hold, an answer with no marker that passes the bound included, and no-marker-reconnect where that answer's SyncStep2 ended it first; it asks about each frame it reads alone until then and about none after, and answers nothing for a window none of whose frames deletes, whatever ends it", () => {
    const CASES: readonly (readonly [string, ...Reports])[] = [
      ["deletes, the bound, deletes", [["answer-bound", "bc"]], 1, "c"],
      ["types, the bound, types, deletes, deletes", [["answer-bound", "bcde"]], 3, "cde"],
      ["the bound, types, the marker, the SyncStep2", [], 1, "abcd"],
      ["the bound, types, the SyncStep2", [], 2, "abcd"],
      ["the bound, types, the socket's close", [], 1, "abcd"],
      ["types, the SyncStep2 that types", [], 2, "abcde"],
      ["types, deletes, the SyncStep2 that deletes", [["no-marker-reconnect", "bcd"]], 2, "cd"],
      ["the bound, deletes, the SyncStep2 that deletes", [["answer-bound", "bc"]], 1, "c"],
    ];
    const read: typeof CASES = CASES.map(([steps]) => [steps, ...reportsOf(steps)]);
    expect(read).toEqual(CASES);
  });

  test("applies each Update its socket brings after the bound at once, read alone, a second one before any end as the first, until the marker, the SyncStep2, which it reads alone too, the socket's close, the next socket's open or the page's close; then it takes none of that socket's frames", () => {
    type End = (series: AnswerSeries, syncStep2: () => boolean) => void;
    const ENDS: readonly (readonly [string, End])[] = [
      ["the marker", (series) => series.marked(SOCKET)],
      ["the SyncStep2", (_series, syncStep2) => expect(syncStep2()).toBe(true)],
      ["the socket's close", (series) => series.socketClosed(SOCKET)],
      ["the next socket's open", (series) => series.socketOpened(NEXT_SOCKET)],
      ["the page's close", (series) => series.destroy()],
    ];
    const read = (end: End) =>
      onFakeTimers(() => {
        const { arrive, seen, series, writer } = opened();
        series.syncStep1Written(SOCKET);
        jest.advanceTimersByTime(ANSWER_BOUND_MS);
        const taken = [arrive(SOCKET, typing(writer, "a")), arrive(SOCKET, typing(writer, "b"))];
        end(series, () => arrive(SOCKET, NOTHING, true));
        let applied = false;
        const afterTheEnd = series.takes(SOCKET, false, () => {
          applied = true;
        });
        series.destroy();
        return { afterTheEnd, applied, seen, taken };
      });
    expect(ENDS.map(([name, end]) => [name, read(end)])).toEqual(
      ENDS.map(([name]) => [
        name,
        {
          afterTheEnd: false,
          applied: false,
          seen:
            name === "the SyncStep2"
              ? [
                  ["a", true],
                  ["ab", true],
                  ["ab", true],
                ]
              : [
                  ["a", true],
                  ["ab", true],
                ],
          taken: [true, true],
        },
      ])
    );
  });
});

describe("the records of earlier copies", () => {
  /** What the steps of these rows take of a connection. */
  interface RecordSteps extends Steps {
    readonly arrive: (socket: unknown, update: Uint8Array, last?: boolean) => boolean;
    readonly deleted: (length: number) => Uint8Array;
  }

  /** The page's socket opens, it writes its SyncStep1, the bound passes, and the writer's a comes. */
  const aAfterTheBound = ({ arrive, series, typed }: RecordSteps): void => {
    series.socketOpened(SOCKET);
    series.syncStep1Written(SOCKET);
    jest.advanceTimersByTime(ANSWER_BOUND_MS);
    arrive(SOCKET, typed("a"));
  };

  /** The page's next socket opens and writes its SyncStep1, and its marker comes. */
  const nextMarked = ({ series }: RecordSteps): void => {
    series.socketOpened(NEXT_SOCKET);
    series.syncStep1Written(NEXT_SOCKET);
    series.marked(NEXT_SOCKET);
  };

  /**
   * Plays `steps` on a fresh connection on fake timers, watching each frame read alone as the carry
   * does, whether it deleted anything (`readAloneFallback`); then asks twice, from a transaction of
   * the page's own, for the case of each record the series answers that left with no carry an
   * element whose copy the writer's a is (`earlierCopiesFallbacks`). Answers both answers.
   */
  const leftAfter = (steps: (parts: RecordSteps) => void) =>
    onFakeTimers(() => {
      const parts = connection();
      const { page, series } = parts;
      page.on("afterTransaction", (transaction: Y.Transaction) => {
        const alone = series.readAloneCopies(transaction);
        if (alone === undefined) return;
        readAloneFallback(alone, () => transaction.deleteSet.clients.size > 0);
      });
      steps(parts);
      const ask = () => {
        let answer: readonly AnswerFallback[] = [];
        page.once("afterTransaction", (transaction: Y.Transaction) => {
          answer = earlierCopiesFallbacks(series.earlierCopies(transaction), (copied) =>
            copied({ client: WRITER, clock: 0 })
          );
        });
        page.transact(() => {});
        return answer;
      };
      const read = [ask(), ask()];
      series.destroy();
      return read;
    });

  test("answers, once for each record, the case in force when its copy was applied: answer-bound for a frame applied after the bound, whether its answer with no marker then dropped or its own socket's marker came later, and carried through a kept set; no-marker-reconnect for a message of an answer with no marker that no window held, which then dropped; nothing for a marked series' own part, nor for a window that reported its case for a frame read alone", () => {
    const CASES: readonly (readonly [string, (parts: RecordSteps) => void])[] = [
      [
        "a frame applied after the bound, its socket's close, the next socket's marker",
        (parts) => {
          aAfterTheBound(parts);
          parts.series.socketClosed(SOCKET);
          nextMarked(parts);
        },
      ],
      [
        "a frame applied after the bound, then its socket's marker",
        (parts) => {
          aAfterTheBound(parts);
          parts.series.marked(SOCKET);
        },
      ],
      [
        "the first, then a part of that series, its socket's close, and a third answer's marker",
        (parts) => {
          const { message, series, typed } = parts;
          aAfterTheBound(parts);
          series.socketClosed(SOCKET);
          nextMarked(parts);
          message(typed("b"));
          series.socketClosed(NEXT_SOCKET);
          series.syncStep1Written(SOCKET);
          series.marked(SOCKET);
        },
      ],
      [
        "a message no window held, its socket's close, the next socket's marker",
        (parts) => {
          const { message, series, typed } = parts;
          series.syncStep1Written(SOCKET);
          message(typed("a"));
          series.socketClosed(SOCKET);
          nextMarked(parts);
        },
      ],
      [
        "a marked series' part, then its socket's close",
        ({ message, series, typed }) => {
          series.syncStep1Written(SOCKET);
          series.marked(SOCKET);
          message(typed("a"));
          series.socketClosed(SOCKET);
        },
      ],
      [
        "a frame applied after the bound, one that deletes, then its socket's marker",
        (parts) => {
          aAfterTheBound(parts);
          parts.arrive(SOCKET, parts.deleted(1));
          parts.series.marked(SOCKET);
        },
      ],
    ];
    expect(CASES.map(([name, steps]) => [name, ...leftAfter(steps)])).toEqual([
      [CASES[0][0], ["answer-bound"], []],
      [CASES[1][0], ["answer-bound"], []],
      [CASES[2][0], ["answer-bound"], []],
      [CASES[3][0], ["no-marker-reconnect"], []],
      [CASES[4][0], [], []],
      [CASES[5][0], [], []],
    ]);
  });

  test("hands a frame the series reads alone its window's record, the very record of the copy an earlier frame of that window brought, so the window reports once: a frame applied after the bound brings a copy, and the next one asks", () => {
    const read = onFakeTimers(() => {
      const parts = connection();
      const { arrive, page, series, typed } = parts;
      const asked: boolean[] = [];
      aAfterTheBound(parts);
      page.once("afterTransaction", (transaction: Y.Transaction) => {
        const [earlier] = series.earlierCopies(transaction);
        asked.push(
          earlier.copied({ client: WRITER, clock: 0 }),
          series.readAloneCopies(transaction) === earlier.record
        );
      });
      arrive(SOCKET, typed("b"));
      series.destroy();
      return asked;
    });
    expect(read).toEqual([true, true]);
  });
});
