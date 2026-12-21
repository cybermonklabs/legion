/**
 * The reports of each reading the page makes with no carry, as at `main`: a reconnect's join
 * window that the answer bound ends (`answer-bound`) or that the SyncStep2 of an answer with no
 * marker ends (`no-marker-reconnect`), where a frame it reads alone deletes an element the carry
 * would have planned for, and a transaction whose placements the relay-race guard withholds
 * (`relay-race-withheld`). Each reports its case alone through the host's reporter: a window once,
 * and a transaction the guard withholds placements of once. The page asks `enabled()` first, and
 * with tracking off it tests nothing a frame read alone deleted. A host's reporter that throws
 * drops its own reports alone: never the page's carry, its compensating deletes or its other
 * reports.
 */

import { describe, expect, jest, spyOn, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { ANSWER_BOUND_MS } from "../src/answer-series";
import type { DeliberateDeleteReporter } from "../src/lib";
import { parkedOf } from "../src/parked-updates";
import { endOfTask } from "../src/progressive-build";
import { structuralCarryOf } from "../src/structural-carry-plugin";
import { carryWork, resetCarryWork } from "../src/structural-carry-types";
import * as carryUnits from "../src/structural-carry-units";
import {
  elementById,
  findElement,
  itemOf,
  nodeById,
  positionIn,
  textblockId,
  textOf,
} from "./carry-documents";
import {
  type BeforeTheAnswer,
  CAROL_ALICE_BOB,
  caretAt,
  type Page,
  RELAY,
  type Room,
  relayPastBob,
  type SpyReporter,
  spyReporter,
  typesAs,
  withRoom,
} from "./carry-test-room";
import { pressKey, typeText } from "./marks-editor";

/** The actor whose authorship mark the seed's text carries. */
const SEED_AUTHOR = "human:seed";
/** A list whose second item the relay-race rows edit; the reconnect rows type into the first. */
const LIST = "- first\n- xbayz\n- last\n";
/** A list whose second item reads c, a hard break and y. */
const BREAK_LIST = "- first\n- c\\\n  y\n- last\n";
/** Two lists, each of two items, with a paragraph between them. */
const TWO_LISTS = "- first\n- xbayz\n\nbetween\n\n- second\n- ybayz\n";
/** A plain paragraph, outside any list item or table row, before a list. */
const PARAGRAPH = "plain\n\n- first\n";
/** What a reporter whose report throws says. */
const DOWN = "the monitoring is down";

/** A reporter whose monitoring is on and whose report throws. */
function throwingReporter(): SpyReporter {
  const spy = spyReporter(true);
  spy.report.mockImplementation(() => {
    throw new Error(DOWN);
  });
  return spy;
}

/** How a reconnect's answer comes: after the server's marker or with none, and after the bound. */
interface Answer {
  readonly marker: boolean;
  readonly afterTheBound: boolean;
}

/** The room with Carol's page in it. */
type Trio = Room & { readonly carol: Page };

/**
 * Opens Alice's, Carol's and Bob's editors on `markdown`, whose text the seed writer typed, in a
 * room that relays each frame as its sender wrote it and broadcasts to a reconnecting page what
 * `beforeTheAnswer` says before the answer, by default what it missed of the room's last batch,
 * with no marker unless a row writes one. Bob's page hands its reports to `reporter`, where one is
 * given.
 */
async function inRoom(
  markdown: string,
  reporter: DeliberateDeleteReporter | undefined,
  run: (room: Trio) => Promise<void> | void,
  beforeTheAnswer: BeforeTheAnswer = "the last batch's updates"
): Promise<void> {
  const options = {
    author: SEED_AUTHOR,
    beforeTheAnswer,
    bob: { reporter },
    carol: true,
    clients: CAROL_ALICE_BOB,
    marker: false,
    relay: "sender",
  } as const;
  await withRoom(markdown, options, async (room) => {
    const { carol } = room;
    if (carol === undefined) throw new Error("the room has no Carol");
    await run({ ...room, carol });
  });
}

/**
 * Bob reconnects as his transport does: his socket opens, he writes his SyncStep1, the room's
 * broadcast of what he missed reaches the new socket before the answer, `held` runs, the server's
 * marker comes where `answer` says, the bound passes where it says, and the server's answer then
 * comes as ygo cuts it.
 */
function reconnectBob(room: Room, { afterTheBound, marker }: Answer, held: () => void): void {
  const { bob } = room;
  try {
    room.reconnect(
      bob,
      "as ygo cuts it",
      undefined,
      () => {
        held();
        if (marker) bob.series.marked(bob.socket);
        if (afterTheBound) jest.advanceTimersByTime(ANSWER_BOUND_MS);
      },
      () => {
        if (afterTheBound) jest.useFakeTimers();
      }
    );
  } finally {
    jest.useRealTimers();
  }
}

/** Deletes `length` tokens at content `offset` of the textblock with `unitId` in `view`. */
function deletesAt(view: EditorView, unitId: string, offset: number, length = 1): void {
  const at = positionIn(view.state.doc, unitId, offset);
  view.dispatch(view.state.tr.delete(at, at + length));
}

/**
 * In c, a break and y: Bob puts a break at the start and Alice deletes the seed's c and break,
 * which every page gets; Carol then types c before his break, which Alice gets and Bob does not.
 */
async function carolTypesBeforeBobsBreak(room: Trio, unitId: string): Promise<void> {
  const { alice, bob, carol } = room;
  const at = positionIn(bob.view.state.doc, unitId, 0);
  bob.view.dispatch(bob.view.state.tr.insert(at, bob.view.state.schema.nodes.hardbreak.create()));
  room.send(bob);
  await room.settle();
  deletesAt(alice.view, unitId, 1, 2);
  room.send(alice);
  await room.settle();
  typesAs(carol.view, unitId, 0, "c", "human:carol");
  relayPastBob(room, carol);
}

/** Presses `key` in `view` with the caret at the end of the textblock with `unitId`. */
function tabsAtTheEnd(view: EditorView, unitId: string, key: "Tab" | "Shift-Tab" = "Tab"): void {
  caretAt(view, positionIn(view.state.doc, unitId));
  expect(pressKey(view, key).defaultPrevented).toBe(true);
}

/** How many list items hold the textblock with `blockId` in `doc`: 1 at the top of a list. */
function levelOf(doc: Y.Doc, blockId: string): number {
  let level = 0;
  for (let parent = elementById(doc, blockId).parent; parent instanceof Y.XmlElement; ) {
    if (parent.nodeName === "list_item") level += 1;
    parent = parent.parent;
  }
  return level;
}

/**
 * The outliner's move of the item that holds `unitId` in `view` one place up, as it writes a drag:
 * a cut, and then a paste before the item above it, each a transaction of its own.
 */
function movesUpInTwo(view: EditorView, unitId: string): readonly [() => void, () => void] {
  const { node, pos } = itemOf(view.state.doc, unitId);
  const above = view.state.doc.resolve(pos).nodeBefore;
  if (above === null) throw new Error("no item stands above the unit's");
  return [
    () => view.dispatch(view.state.tr.delete(pos, pos + node.nodeSize)),
    () => view.dispatch(view.state.tr.insert(pos - above.nodeSize, node)),
  ];
}

/** Whether each frame Bob's page applies from the room reads alone (`AnswerSeries.suppresses`). */
function watchBob(room: Room): boolean[] {
  const { bob } = room;
  const alone: boolean[] = [];
  bob.doc.on("afterTransaction", (transaction: Y.Transaction) => {
    if (transaction.origin === RELAY) alone.push(bob.series.suppresses(transaction));
  });
  return alone;
}

/** How the frames a page applied read: how many, and each alone, none alone, or some alone. */
function readingOf(alone: readonly boolean[]): string {
  if (alone.length === 0) return "nothing applied";
  if (alone.every(Boolean)) return `each of ${alone.length} alone`;
  return alone.some(Boolean) ? `some of ${alone.length} alone` : `none of ${alone.length} alone`;
}

/**
 * Runs `run` with the page's test of whether a frame read alone deleted an element the carry
 * would have planned for (`deletesAPlannedElement`) watched, and answers what each call of it
 * answered, with its transaction.
 */
async function testedIn(run: () => Promise<void>): Promise<[Y.Transaction, unknown][]> {
  const predicate = spyOn(carryUnits, "deletesAPlannedElement");
  try {
    await run();
    return predicate.mock.calls.map(([transaction], index) => [
      transaction,
      predicate.mock.results[index]?.value,
    ]);
  } finally {
    predicate.mockRestore();
  }
}

/**
 * What Alice writes while Bob is offline: a letter at the end of "first", which deletes no
 * element, or a move of the item that holds Bob's letter, Tab and then Shift-Tab, each of which
 * replaces that item's element.
 */
type Missed = "a letter" | "a move";

/**
 * Plays two reconnects of Bob's on a page that reports to `spy`. Before each, Bob types a letter
 * at the end of "last", B and then C, which every page gets; he goes offline, and Alice writes
 * what `missed` says, which he misses: Q and then R at the end of "first", or Tab and then
 * Shift-Tab on the item that holds his letter. He reconnects, the room's broadcast of her frame
 * reaches his new socket before the answer, and the answer comes as `answer` says. Answers, for
 * each, what Bob read while his window held and a task after the reconnect (the text of "first",
 * or the level of his item), how the frames he applied meanwhile read, how often his page asked
 * whether its monitoring is on, what each test of a frame read alone answered, and every report
 * his page made so far, each with what he read as it was made.
 */
async function twoReconnects(answer: Answer, spy: SpyReporter, missed: Missed) {
  const reconnects: unknown[] = [];
  const reports: unknown[] = [];
  let read: () => unknown = () => undefined;
  const reporter: DeliberateDeleteReporter = {
    enabled: () => spy.reporter.enabled(),
    report: (...report) => {
      reports.push([report[0], read()]);
      spy.reporter.report(...report);
    },
  };
  const predicate = spyOn(carryUnits, "deletesAPlannedElement");
  try {
    await inRoom(LIST, reporter, async (room) => {
      const { alice, bob } = room;
      const first = textblockId(bob.view.state.doc, "first");
      const last = textblockId(bob.view.state.doc, "last");
      read =
        missed === "a letter"
          ? () => textOf(elementById(bob.doc, first))
          : () => levelOf(bob.doc, last);
      const alone = watchBob(room);
      for (const step of [0, 1]) {
        typesAs(bob.view, last, textOf(elementById(bob.doc, last)).length, "BC"[step], "human:bob");
        room.send(bob);
        await room.settle();
        alone.splice(0);
        const asked = spy.enabled.mock.calls.length;
        const tested = predicate.mock.results.length;
        room.disconnect(bob);
        if (missed === "a letter") {
          caretAt(alice.view, positionIn(alice.view.state.doc, first));
          typeText(alice.view, "QR"[step]);
        } else {
          tabsAtTheEnd(alice.view, last, step === 0 ? "Tab" : "Shift-Tab");
        }
        room.send(alice);
        let held: unknown;
        reconnectBob(room, answer, () => {
          held = read();
        });
        await endOfTask();
        reconnects.push({
          after: read(),
          asked: spy.enabled.mock.calls.length - asked,
          held,
          reading: readingOf(alone.splice(0)),
          reports: [...reports],
          tested: predicate.mock.results.slice(tested).map(({ value }) => value),
        });
      }
    });
  } finally {
    predicate.mockRestore();
  }
  return reconnects;
}

describe("a reconnect's join window that the answer bound ends", () => {
  test(`where neither a marker nor a SyncStep2 comes within ${ANSWER_BOUND_MS} ms of Bob's SyncStep1, his window holds Alice's move of the item that holds his letter until the bound and then applies it and the answer alone; his page asks the reporter at each frame it reads alone, tests her move's frame alone, which deletes an element the carry would plan for, and reports answer-bound once each time, after her move applied: twice for two such reconnects; with the marker before the bound (a contrast), the answer reads as its series, and his page asks nothing, tests nothing and reports nothing`, async () => {
    const fallback = { afterTheBound: true, marker: false };
    expect(await twoReconnects(fallback, spyReporter(true), "a move")).toEqual([
      {
        after: 2,
        asked: 3,
        held: 1,
        reading: "each of 3 alone",
        reports: [["answer-bound", 2]],
        tested: [true],
      },
      {
        after: 1,
        asked: 3,
        held: 2,
        reading: "each of 3 alone",
        reports: [
          ["answer-bound", 2],
          ["answer-bound", 1],
        ],
        tested: [true],
      },
    ]);
    const marked = { afterTheBound: true, marker: true };
    expect(await twoReconnects(marked, spyReporter(true), "a move")).toEqual([
      { after: 2, asked: 0, held: 1, reading: "none of 3 alone", reports: [], tested: [] },
      { after: 1, asked: 0, held: 2, reading: "none of 3 alone", reports: [], tested: [] },
    ]);
  });

  test(`where neither a marker nor a SyncStep2 comes within ${ANSWER_BOUND_MS} ms of Bob's SyncStep1 and Alice's frame only types a letter into an item, deleting no element, his window applies it and the answer alone at the bound; his page asks the reporter and tests each frame it reads alone, each test answers no, and it reports nothing`, async () => {
    const fallback = { afterTheBound: true, marker: false };
    const none = {
      asked: 3,
      reading: "each of 3 alone",
      reports: [],
      tested: [false, false, false],
    };
    expect(await twoReconnects(fallback, spyReporter(true), "a letter")).toEqual([
      { after: "firstQ", held: "first", ...none },
      { after: "firstQR", held: "firstQ", ...none },
    ]);
  });

  test(`where neither a marker nor a SyncStep2 comes within ${ANSWER_BOUND_MS} ms of Bob's SyncStep1 and Alice's frame deletes a plain paragraph that holds his letter, outside any list item or table row, which the carry would plan nothing for, his window applies it and the answer alone at the bound; his page tests her frame, which deletes the paragraph, and the frame after it, each test answers no, and it reports nothing`, async () => {
    const spy = spyReporter(true);
    const read: unknown[] = [];
    let deletesIt = (_transaction: Y.Transaction): unknown => undefined;
    const tested = await testedIn(() =>
      inRoom(PARAGRAPH, spy.reporter, async (room) => {
        const { alice, bob } = room;
        const unitId = textblockId(bob.view.state.doc, "plain");
        typesAs(bob.view, unitId, 5, "B", "human:bob");
        room.send(bob);
        await room.settle();
        const paragraph = elementById(bob.doc, unitId)._item;
        deletesIt = ({ deleteSet }) => paragraph !== null && Y.isDeleted(deleteSet, paragraph.id);
        const alone = watchBob(room);
        room.disconnect(bob);
        const { node, pos } = nodeById(alice.view.state.doc, unitId);
        alice.view.dispatch(alice.view.state.tr.delete(pos, pos + node.nodeSize));
        room.send(alice);
        reconnectBob(room, { afterTheBound: true, marker: false }, () => {});
        await endOfTask();
        read.push(readingOf(alone), findElement(bob.doc, unitId) === undefined);
      })
    );
    expect({
      asked: spy.enabled.mock.calls.length,
      read,
      reports: spy.report.mock.calls,
      tested: tested.map(([transaction, answer]) => [deletesIt(transaction), answer]),
    }).toEqual({
      asked: 2,
      read: ["each of 2 alone", true],
      reports: [],
      tested: [
        [true, false],
        [false, false],
      ],
    });
  });

  test(`where neither a marker nor a SyncStep2 comes within ${ANSWER_BOUND_MS} ms of Bob's SyncStep1 and Bob holds only format items in the item Alice moves: in xbayz he bolds ba, which every page gets, goes offline, and Alice Tabs the item; his window applies her Tab and the answer alone at the bound; his page tests each frame, each test answers no, since the carry, reading her Tab unsuppressed, plans nothing for an item where he holds only format items, and it reports nothing`, async () => {
    const spy = spyReporter(true);
    const read: unknown[] = [];
    const tested = await testedIn(() =>
      inRoom(LIST, spy.reporter, async (room) => {
        const { alice, bob } = room;
        const { doc, schema, tr } = bob.view.state;
        const unitId = textblockId(doc, "xbayz");
        const [from, to] = [positionIn(doc, unitId, 1), positionIn(doc, unitId, 3)];
        bob.view.dispatch(tr.addMark(from, to, schema.marks.strong.create()));
        room.send(bob);
        await room.settle();
        const alone = watchBob(room);
        room.disconnect(bob);
        tabsAtTheEnd(alice.view, unitId);
        room.send(alice);
        reconnectBob(room, { afterTheBound: true, marker: false }, () => {});
        await endOfTask();
        read.push(readingOf(alone), levelOf(bob.doc, unitId));
      })
    );
    expect({
      read,
      reports: spy.report.mock.calls,
      tested: tested.map(([, answer]) => answer),
    }).toEqual({ read: ["each of 3 alone", 2], reports: [], tested: [false, false, false] });
  });

  test("a reporter whose report throws stops nothing: at each bound Bob's window still applies Alice's held move and the answer alone, and his page warns one line for each report it dropped", async () => {
    const spy = throwingReporter();
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    try {
      const played = await twoReconnects({ afterTheBound: true, marker: false }, spy, "a move");
      expect(played).toMatchObject([
        { after: 2, held: 1, reading: "each of 3 alone" },
        { after: 1, held: 2, reading: "each of 3 alone" },
      ]);
      expect(warn.mock.calls.map(([line]) => String(line).includes(DOWN))).toEqual([true, true]);
    } finally {
      warn.mockRestore();
    }
  });
});

describe("a reconnect's join window that the SyncStep2 of an answer with no marker ends", () => {
  test("where the server writes no marker, Bob's window holds Alice's move of the item that holds his letter and the answer's part until the SyncStep2 and then applies them and the SyncStep2 alone; his page asks the reporter at each frame it reads alone, tests her move's frame alone, which deletes an element the carry would plan for, and reports no-marker-reconnect once each time, after her move applied: twice for two such reconnects; with the marker (a contrast), the answer reads as its series, and his page asks nothing, tests nothing and reports nothing", async () => {
    const fallback = { afterTheBound: false, marker: false };
    expect(await twoReconnects(fallback, spyReporter(true), "a move")).toEqual([
      {
        after: 2,
        asked: 3,
        held: 1,
        reading: "each of 3 alone",
        reports: [["no-marker-reconnect", 2]],
        tested: [true],
      },
      {
        after: 1,
        asked: 3,
        held: 2,
        reading: "each of 3 alone",
        reports: [
          ["no-marker-reconnect", 2],
          ["no-marker-reconnect", 1],
        ],
        tested: [true],
      },
    ]);
    const marked = { afterTheBound: false, marker: true };
    expect(await twoReconnects(marked, spyReporter(true), "a move")).toEqual([
      { after: 2, asked: 0, held: 1, reading: "none of 3 alone", reports: [], tested: [] },
      { after: 1, asked: 0, held: 2, reading: "none of 3 alone", reports: [], tested: [] },
    ]);
  });

  test("where the server writes no marker and Alice's frame only types a letter into an item, deleting no element, Bob's window applies it, the answer's part and the SyncStep2 alone at the SyncStep2; his page asks the reporter and tests each frame it reads alone, each test answers no, and it reports nothing", async () => {
    const fallback = { afterTheBound: false, marker: false };
    const none = {
      asked: 3,
      reading: "each of 3 alone",
      reports: [],
      tested: [false, false, false],
    };
    expect(await twoReconnects(fallback, spyReporter(true), "a letter")).toEqual([
      { after: "firstQ", held: "first", ...none },
      { after: "firstQR", held: "firstQ", ...none },
    ]);
  });
});

describe("a reconnect's join window with tracking off", () => {
  test("at the bound, and at the SyncStep2 of an answer with no marker, Bob's window applies Alice's held move of the item that holds his letter and the answer alone; his page asks the reporter at each frame it reads alone, tests none of them, her move's frame included, and reports nothing", async () => {
    const read: unknown[] = [];
    for (const afterTheBound of [true, false]) {
      const answer = { afterTheBound, marker: false };
      read.push(await twoReconnects(answer, spyReporter(false), "a move"));
    }
    const off = { asked: 3, reading: "each of 3 alone", reports: [], tested: [] };
    const both = [
      { after: 2, held: 1, ...off },
      { after: 1, held: 2, ...off },
    ];
    expect(read).toEqual([both, both]);
  });
});

/**
 * Bob types Q at the end of xbayz, which every page gets; he goes offline and `offline` runs on
 * his page; Alice Tabs the item, which he misses, and `reconnects` brings it to him, with nothing
 * before an answer. Answers how the frames he applied read, what each test of a frame read alone
 * answered, what each test of a reading for an element the earlier-copy rule left answered, and
 * each report his page made, with whether his textblock was deleted as it was made.
 */
async function copiedEarlier(
  offline: (bob: Page, unitId: string) => void,
  reconnects: (room: Room) => Promise<void>
) {
  const spy = spyReporter(true);
  const reports: unknown[] = [];
  let deleted: () => unknown = () => undefined;
  const reporter: DeliberateDeleteReporter = {
    enabled: () => spy.reporter.enabled(),
    report: (...report) => reports.push([report[0], deleted()]),
  };
  const read: unknown[] = [];
  const left = spyOn(carryUnits, "leavesACopiedElement");
  try {
    const tested = await testedIn(() =>
      inRoom(
        LIST,
        reporter,
        async (room) => {
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "xbayz");
          typesAs(bob.view, unitId, 5, "Q", "human:bob");
          room.send(bob);
          await room.settle();
          const unit = elementById(bob.doc, unitId)._item;
          deleted = () => unit?.deleted;
          const alone = watchBob(room);
          room.disconnect(bob);
          offline(bob, unitId);
          tabsAtTheEnd(alice.view, unitId);
          room.send(alice);
          await reconnects(room);
          await endOfTask();
          read.push(readingOf(alone));
        },
        "nothing"
      )
    );
    return {
      left: left.mock.results.map(({ value }) => value),
      read,
      reports,
      tested: tested.map(([, answer]) => answer),
    };
  } finally {
    left.mockRestore();
  }
}

/**
 * Bob reconnects to a server process that writes no marker: the bound passes before the answer,
 * whose first message applies read alone, and his socket drops after it.
 */
function dropsPastTheBound(room: Room): void {
  const { bob } = room;
  try {
    room.reconnect(
      bob,
      "as ygo cuts it, the socket dropping after one",
      undefined,
      () => jest.advanceTimersByTime(ANSWER_BOUND_MS),
      () => jest.useFakeTimers()
    );
  } finally {
    jest.useRealTimers();
  }
}

/** Bob reconnects, and the server's marker comes before its answer. */
function reconnectsMarked(room: Room): void {
  const { bob } = room;
  room.reconnect(bob, "as ygo cuts it", undefined, () => bob.series.marked(bob.socket));
}

describe("a frame read alone that deletes an element whose copy an earlier message brought", () => {
  test("where the server writes no marker and cuts Bob's answer so that its first message brings Alice's copy of the item that holds his letter and its SyncStep2 the delete of his item: in xbayz Bob types Q, which every page gets, goes offline, puts a break at the end and deletes the x; Alice Tabs the item; his window holds both messages and applies each alone at the SyncStep2; his page tests both, the copy's message deletes nothing, the SyncStep2 deletes an element the carry would plan for whatever brought its copy, and it reports no-marker-reconnect once, after that delete applied", async () => {
    const read = await copiedEarlier(
      (bob, unitId) => {
        const { state } = bob.view;
        const end = positionIn(state.doc, unitId);
        bob.view.dispatch(state.tr.insert(end, state.schema.nodes.hardbreak.create()));
        deletesAt(bob.view, unitId, 0);
      },
      async (room) => {
        room.reconnect(room.bob);
      }
    );
    expect(read).toEqual({
      left: [],
      read: ["each of 2 alone"],
      reports: [["no-marker-reconnect", true]],
      tested: [false, true],
    });
  });

  test("where Bob's socket drops after the first message of a marked answer, which brings Alice's copy of the item that holds his letter, and his next answer, from a server process that writes no marker, brings the delete of his item in its SyncStep2 alone: in xbayz Bob types Q, which every page gets, and goes offline; Alice Tabs the item; what the dropped series kept answers for the copy, his window applies the SyncStep2 alone, his page tests it, which deletes an element the carry would plan for whatever brought its copy, and it reports no-marker-reconnect once, after that delete applied", async () => {
    const read = await copiedEarlier(
      () => {},
      async (room) => {
        const { bob } = room;
        const marked = () => bob.series.marked(bob.socket);
        room.reconnect(bob, "as ygo cuts it, the socket dropping after one", undefined, marked);
        await endOfTask();
        room.reconnect(bob);
      }
    );
    expect(read).toEqual({
      left: [],
      read: ["some of 2 alone"],
      reports: [["no-marker-reconnect", true]],
      tested: [true],
    });
  });
});

describe("a reading the earlier-copy rule leaves as at main", () => {
  test("where Bob's first answer, from a server process that writes no marker, comes after the bound and its first message brings Alice's copy of the item that holds his letter, read alone, before his socket drops, and his next answer comes after the marker and brings the delete of his item: in xbayz Bob types Q, which every page gets, and goes offline; Alice Tabs the item; the series' reading leaves his item as at main, since its copy came earlier, and his page reports answer-bound once, the case in force as that copy applied, after the delete applied", async () => {
    const read = await copiedEarlier(
      () => {},
      async (room) => {
        dropsPastTheBound(room);
        await endOfTask();
        reconnectsMarked(room);
      }
    );
    expect(read).toEqual({
      left: [true],
      read: ["some of 2 alone"],
      reports: [["answer-bound", true]],
      tested: [false],
    });
  });

  test("where Bob's answer comes after the bound and its first message brings Alice's copy of the item that holds his letter, read alone, before the server's marker comes on that socket, and its SyncStep2, after the marker, brings the delete of his item: in xbayz Bob types Q, which every page gets, and goes offline; Alice Tabs the item; the series' reading leaves his item as at main, since its copy came before the marker, and his page reports answer-bound once, after the delete applied", async () => {
    const read = await copiedEarlier(
      () => {},
      async (room) => {
        const { bob } = room;
        try {
          room.reconnect(
            bob,
            "as ygo cuts it",
            () => bob.series.marked(bob.socket),
            () => jest.advanceTimersByTime(ANSWER_BOUND_MS),
            () => jest.useFakeTimers()
          );
        } finally {
          jest.useRealTimers();
        }
      }
    );
    expect(read).toEqual({
      left: [true],
      read: ["some of 2 alone"],
      reports: [["answer-bound", true]],
      tested: [false],
    });
  });

  test("where one message deletes an item whose copy came earlier and an item whose copy came in its own series: in xbayz and in ybayz, in two lists, Bob types Q, which every page gets, and goes offline; Alice Tabs xbayz; Bob's first answer, from a server process that writes no marker, comes after the bound, its first message brings that copy, read alone, and his socket drops; offline, he types R at the end of ybayz, and Alice Tabs ybayz; his next answer comes after the marker, its first message brings the copy of ybayz, and its SyncStep2 deletes both his items: the series carries his R into her copy of ybayz, leaves xbayz as at main, and his page reports answer-bound once, for the copy that came earlier; with tracking off (a contrast), every page and the server read the same and nothing is reported", async () => {
    const play = async (tracking: boolean) => {
      const spy = spyReporter(tracking);
      const reports: unknown[] = [];
      let deleted: () => unknown = () => undefined;
      const reporter: DeliberateDeleteReporter = {
        enabled: () => spy.reporter.enabled(),
        report: (...report) => reports.push([report[0], deleted()]),
      };
      const texts: string[][] = [];
      const left = spyOn(carryUnits, "leavesACopiedElement");
      try {
        await inRoom(
          TWO_LISTS,
          reporter,
          async (room) => {
            const { alice, bob, carol, server } = room;
            const x = textblockId(bob.view.state.doc, "xbayz");
            const y = textblockId(bob.view.state.doc, "ybayz");
            typesAs(bob.view, x, 5, "Q", "human:bob");
            typesAs(bob.view, y, 5, "Q", "human:bob");
            room.send(bob);
            await room.settle();
            const unit = elementById(bob.doc, x)._item;
            deleted = () => unit?.deleted;
            room.disconnect(bob);
            tabsAtTheEnd(alice.view, x);
            room.send(alice);
            dropsPastTheBound(room);
            await endOfTask();
            typesAs(bob.view, y, 6, "R", "human:bob");
            tabsAtTheEnd(alice.view, y);
            room.send(alice);
            reconnectsMarked(room);
            await room.settle();
            for (const doc of [alice.doc, bob.doc, carol.doc, server]) {
              texts.push([x, y].map((id) => textOf(elementById(doc, id))));
            }
          },
          "nothing"
        );
        return { left: left.mock.results.map(({ value }) => value), reports, texts };
      } finally {
        left.mockRestore();
      }
    };
    const texts = Array(4).fill(["xbayzQ", "ybayzQR"]);
    expect([await play(true), await play(false)]).toEqual([
      { left: [false, true], reports: [["answer-bound", true]], texts },
      { left: [], reports: [], texts },
    ]);
  });
});

describe("a transaction whose placements the relay-race guard withholds", () => {
  test("in xbayz Carol types b after b, which Alice gets and Bob does not; Bob deletes b, which Alice gets; Alice Tabs, which reaches Bob before Carol's b: the guard withholds the placement of his logged b, and his page reports relay-race-withheld once; with tracking off, the reporter is asked once and nothing is reported; with Carol's b reaching Bob first (a contrast), nothing parks, nothing is withheld and nothing is reported", async () => {
    const play = async (tracking: boolean, race: boolean) => {
      const spy = spyReporter(tracking);
      const read: unknown[] = [];
      await inRoom(LIST, spy.reporter, async (room) => {
        const { alice, bob, carol } = room;
        const unitId = textblockId(bob.view.state.doc, "xbayz");
        typesAs(carol.view, unitId, 2, "b", "human:carol");
        if (race) relayPastBob(room, carol);
        else room.send(carol);
        deletesAt(bob.view, unitId, 1);
        room.send(bob);
        tabsAtTheEnd(alice.view, unitId);
        resetCarryWork();
        room.send(alice);
        read.push(carryWork.withheld?.map(({ kind }) => kind));
        read.push([...spy.report.mock.calls]);
        await room.settle();
        read.push([alice, bob, carol].map(({ doc }) => textOf(elementById(doc, unitId))));
      });
      return { enabled: spy.enabled.mock.calls.length, read, reports: spy.report.mock.calls };
    };
    const converged = ["xbayz", "xbayz", "xbayz"];
    expect(await play(true, true)).toEqual({
      enabled: 1,
      read: [["letter"], [["relay-race-withheld"]], converged],
      reports: [["relay-race-withheld"]],
    });
    expect(await play(false, true)).toEqual({
      enabled: 1,
      read: [["letter"], [], converged],
      reports: [],
    });
    expect(await play(true, false)).toEqual({
      enabled: 0,
      read: [[], [], converged],
      reports: [],
    });
  });

  test("in xbayz Carol types b after b, which Alice gets and Bob does not; Bob types Q at the end, which Alice does not get; Alice Tabs, which reaches Bob before Carol's b: his page parks her frame's delete of Carol's b, but he logged no letter and no inline node, so the guard has nothing to withhold; the carry brings his Q into her copy, and his page reports nothing", async () => {
    const spy = spyReporter(true);
    const read: unknown[] = [];
    await inRoom(LIST, spy.reporter, async (room) => {
      const { alice, bob, carol } = room;
      const unitId = textblockId(bob.view.state.doc, "xbayz");
      typesAs(carol.view, unitId, 2, "b", "human:carol");
      relayPastBob(room, carol);
      typesAs(bob.view, unitId, 5, "Q", "human:bob");
      tabsAtTheEnd(alice.view, unitId);
      resetCarryWork();
      room.send(alice);
      read.push({
        carried: carryWork.carried?.map((run) => run.length),
        parks: parkedOf(bob.doc).deletes !== null,
        withheld: carryWork.withheld,
      });
      await room.settle();
      read.push([alice, bob, carol].map(({ doc }) => textOf(elementById(doc, unitId))));
    });
    expect({
      enabled: spy.enabled.mock.calls.length,
      read,
      reports: spy.report.mock.calls,
    }).toEqual({
      enabled: 0,
      read: [{ carried: [1], parks: true, withheld: [] }, ["xbbayzQ", "xbbayzQ", "xbbayzQ"]],
      reports: [],
    });
  });

  test("in c, a break and y, Bob puts a break at the start and Alice deletes the seed's c and break, which every page has; Carol types c before his break, which Alice gets and Bob does not; Alice Tabs, which reaches Bob before Carol's c: the guard reads his break, which her copy cannot hold, not absent from it, and his page reports relay-race-withheld once", async () => {
    const spy = spyReporter(true);
    const read: unknown[] = [];
    await inRoom(BREAK_LIST, spy.reporter, async (room) => {
      const { alice, bob, carol } = room;
      const unitId = textblockId(bob.view.state.doc, "c\ny");
      await carolTypesBeforeBobsBreak(room, unitId);
      tabsAtTheEnd(alice.view, unitId);
      resetCarryWork();
      room.send(alice);
      read.push(carryWork.withheld?.map(({ client, kind }) => [client, kind]));
      read.push([...spy.report.mock.calls]);
      await room.settle();
      read.push([alice, bob, carol].map(({ doc }) => textOf(elementById(doc, unitId))));
    });
    expect({
      enabled: spy.enabled.mock.calls.length,
      read,
      reports: spy.report.mock.calls,
    }).toEqual({
      enabled: 1,
      read: [
        [[CAROL_ALICE_BOB.bob, "node"]],
        [["relay-race-withheld"]],
        ["c<hardbreak>y", "c<hardbreak>y", "c<hardbreak>y"],
      ],
      reports: [["relay-race-withheld"]],
    });
  });

  test("in xbayz Carol types b after b and y after y, which Alice gets and Bob does not; Bob deletes b and then y, which Alice gets; Alice Tabs, which reaches Bob before Carol's letters: the guard withholds the placements of both his logged letters in that one transaction, and his page reports relay-race-withheld once", async () => {
    const spy = spyReporter(true);
    const read: unknown[] = [];
    await inRoom(LIST, spy.reporter, async (room) => {
      const { alice, bob, carol } = room;
      const unitId = textblockId(bob.view.state.doc, "xbayz");
      typesAs(carol.view, unitId, 2, "b", "human:carol");
      typesAs(carol.view, unitId, 5, "y", "human:carol");
      relayPastBob(room, carol);
      deletesAt(bob.view, unitId, 1);
      deletesAt(bob.view, unitId, 2);
      room.send(bob);
      tabsAtTheEnd(alice.view, unitId);
      resetCarryWork();
      room.send(alice);
      read.push(carryWork.withheld?.map(({ kind }) => kind));
      read.push([...spy.report.mock.calls]);
      await room.settle();
      read.push([alice, bob, carol].map(({ doc }) => textOf(elementById(doc, unitId))));
    });
    expect({
      enabled: spy.enabled.mock.calls.length,
      read,
      reports: spy.report.mock.calls,
    }).toEqual({
      enabled: 1,
      read: [["letter", "letter"], [["relay-race-withheld"]], ["xbayz", "xbayz", "xbayz"]],
      reports: [["relay-race-withheld"]],
    });
  });

  test("a reporter whose report throws stops nothing of the transaction: in c, a break and y, Bob puts a break at the start and Alice deletes the seed's c and break, which every page has; Carol types c before his break, which Alice gets and Bob does not; Bob types Q at the end, which Alice does not get; Alice moves the item up as a cut and a paste, which reach Bob before Carol's c: the cut keeps a pending record of his item; the paste reads his break, which her paste cannot hold, not absent from it, its carry still brings his Q into her paste and takes the record, and his page warns one line, with the reporter's error, for the report it dropped", async () => {
    const spy = throwingReporter();
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    const read: unknown[] = [];
    try {
      await inRoom(BREAK_LIST, spy.reporter, async (room) => {
        const { alice, bob, carol } = room;
        const carry = structuralCarryOf(bob.view);
        if (carry === undefined) throw new Error("the editor installed no structural carry");
        const unitId = textblockId(bob.view.state.doc, "c\ny");
        await carolTypesBeforeBobsBreak(room, unitId);
        typesAs(bob.view, unitId, 2, "Q", "human:bob");
        const [cut, paste] = movesUpInTwo(alice.view, unitId);
        const withheld = () => carryWork.withheld?.map(({ client, kind }) => [client, kind]);
        resetCarryWork();
        cut();
        room.send(alice);
        read.push({ pending: carry.pendingMoves.size, withheld: withheld() });
        paste();
        room.send(alice);
        read.push({ pending: carry.pendingMoves.size, withheld: withheld() });
        await room.settle();
        read.push(
          [alice, bob, carol].map(({ doc, view }) => [
            textOf(elementById(doc, unitId)),
            view.state.doc.child(0).children.map((item) => item.textContent),
          ])
        );
      });
      read.push(warn.mock.calls.map(([line]) => String(line).includes(DOWN)));
    } finally {
      warn.mockRestore();
    }
    const moved = ["c<hardbreak>yQ", ["c\nyQ", "first", "last"]];
    expect({ read, reports: spy.report.mock.calls }).toEqual({
      read: [
        { pending: 1, withheld: [] },
        { pending: 0, withheld: [[CAROL_ALICE_BOB.bob, "node"]] },
        [moved, moved, moved],
        [true],
      ],
      reports: [["relay-race-withheld"]],
    });
  });
});

describe("a host's reporter that throws while the page makes compensating deletes", () => {
  /**
   * In xbayz Bob deletes the last `letters` letters, the last first, each in a transaction of its
   * own, which Alice does not get; she Tabs, and her copy holds them. Answers what each page then
   * reads of the unit, and whether each line the page warned carries the reporter's error.
   */
  const deletesBesideATab = async (letters: number, reporter?: DeliberateDeleteReporter) => {
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    const read: unknown[] = [];
    try {
      await inRoom(LIST, reporter, async (room) => {
        const { alice, bob, carol } = room;
        const unitId = textblockId(bob.view.state.doc, "xbayz");
        for (let at = 4; at > 4 - letters; at -= 1) deletesAt(bob.view, unitId, at);
        tabsAtTheEnd(alice.view, unitId);
        room.send(alice);
        await room.settle();
        read.push([alice, bob, carol].map(({ doc }) => textOf(elementById(doc, unitId))));
      });
      return { read, warned: warn.mock.calls.map(([line]) => String(line).includes(DOWN)) };
    } finally {
      warn.mockRestore();
    }
  };

  test("a reporter whose enabled() throws stops none of them: in xbayz Bob deletes z, which Alice does not get; Alice Tabs: his page deletes her copy of z as it does with no reporter (a contrast), xbay on every page, and warns one line, with the reporter's error", async () => {
    const spy = spyReporter(true);
    spy.enabled.mockImplementation(() => {
      throw new Error(DOWN);
    });
    const read = [["xbay", "xbay", "xbay"]];
    expect(await deletesBesideATab(1)).toEqual({ read, warned: [] });
    expect(await deletesBesideATab(1, spy.reporter)).toEqual({ read, warned: [true] });
    expect(spy.report).not.toHaveBeenCalled();
  });

  test("a reporter whose report throws at the first of a batch's compensating deletes still hears the rest, asked once for the batch: in xbayz Bob deletes z, then y, which Alice does not get; Alice Tabs: his page deletes her copies of both, xba on every page, reports fresh-character for each and warns one line, with the reporter's error, for the report it dropped", async () => {
    const spy = spyReporter(true);
    spy.report.mockImplementationOnce(() => {
      throw new Error(DOWN);
    });
    expect(await deletesBesideATab(2, spy.reporter)).toEqual({
      read: [["xba", "xba", "xba"]],
      warned: [true],
    });
    expect({ enabled: spy.enabled.mock.calls.length, reports: spy.report.mock.calls }).toEqual({
      enabled: 1,
      reports: [["fresh-character"], ["fresh-character"]],
    });
  });
});
