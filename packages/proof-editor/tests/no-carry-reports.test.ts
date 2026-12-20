/**
 * The reports of each reading the page makes with no carry, as at `main`: a reconnect's join
 * window that the answer bound ends (`answer-bound`) or that the SyncStep2 of an answer with no
 * marker ends (`no-marker-reconnect`), and a transaction whose placements the relay-race guard
 * withholds (`relay-race-withheld`). Each reports its case alone through the host's reporter, once
 * each time it runs, and asks `enabled()` first.
 */

import { beforeAll, describe, expect, jest, type Mock, mock, spyOn, test } from "bun:test";
import type { Node, Schema } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { getCurrentActor, setCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { ANSWER_BOUND_MS, AnswerSeries } from "../src/answer-series";
import {
  constructProofEditor,
  type DeliberateDeleteReporter,
  type ProofEditorConstruction,
} from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless";
import { parkedOf } from "../src/parked-updates";
import { endOfTask } from "../src/progressive-build";
import { carryWork, resetCarryWork } from "../src/structural-carry-types";
import { elementById, positionIn, textblockId, textOf } from "./carry-documents";
import { withDomWindow } from "./dom-window";
import { pressKey, typeText } from "./marks-editor";

let schema: Schema;
let parse: (markdown: string) => Node;

beforeAll(async () => {
  const proof = await createHeadlessProof();
  schema = proof.schema;
  parse = (markdown) => proof.parseMarkdown(markdown);
});

const RELAY = "relay";
/** The actor whose authorship mark the seed's text carries. */
const SEED_AUTHOR = "human:seed";
/** Client ids under which concurrent inserts at one place stand Carol's, Alice's, then Bob's. */
const CLIENTS = { alice: 3, bob: 4, carol: 2 } as const;
/** The SyncStep2 of an answer that brought everything in its earlier parts. */
const NOTHING = Y.encodeStateAsUpdate(new Y.Doc());
/** A list whose second item the relay-race row edits; the reconnect rows type into the first. */
const LIST = "- first\n- xbayz\n- last\n";

/** A reporter, and the mocks of its two calls, which record each call. */
interface SpyReporter {
  readonly enabled: Mock<() => boolean>;
  readonly report: Mock<DeliberateDeleteReporter["report"]>;
  readonly reporter: DeliberateDeleteReporter;
}

/** A reporter whose monitoring is on or off, recording each call. */
function spyReporter(tracking: boolean): SpyReporter {
  const enabled = mock(() => tracking);
  const report = mock<DeliberateDeleteReporter["report"]>((..._report) => {});
  return { enabled, report, reporter: { enabled, report } };
}

interface Page {
  readonly doc: Y.Doc;
  readonly view: EditorView;
  readonly series: AnswerSeries;
  /** The socket the page's connection runs on, as its series names it. */
  socket: object;
  online: boolean;
}

/** How a reconnect's answer comes: after the server's marker or with none, and after the bound. */
interface Answer {
  readonly marker: boolean;
  readonly afterTheBound: boolean;
}

interface Room {
  readonly alice: Page;
  readonly bob: Page;
  readonly carol: Page;
  /** Relays each frame `page` wrote to the server and each other page online. */
  send(page: Page): void;
  /**
   * Hands what `from` wrote that Alice lacks to Alice and the server alone, by hand at the Yjs
   * level, and leaves its frame held for Bob, whom the room's next relay hands it: the order a send
   * path that does not keep commit order can give.
   */
  relayPastBob(from: Page): void;
  /** `page` goes offline: its socket closes, and the room keeps what it misses. */
  disconnect(page: Page): void;
  /**
   * `page` reconnects as its transport does: its socket opens, it writes its SyncStep1, the room's
   * broadcasts of what it missed reach the new socket before the answer, `held` runs, and the
   * server's answer then comes in a part and an empty SyncStep2, as `answer` says.
   */
  reconnect(page: Page, answer: Answer, held: () => void): void;
  /** Relays every frame still held until none is, a task at a time. */
  settle(): Promise<void>;
}

/**
 * Opens Alice's, Carol's and Bob's editors on `markdown`, whose text the seed writer typed, each
 * with its document's answer series made before its editor, as the transport makes it. Bob's page
 * hands its reports to `reporter`.
 */
async function withRoom(
  markdown: string,
  reporter: DeliberateDeleteReporter,
  run: (room: Room) => Promise<void> | void
): Promise<void> {
  const server = new Y.Doc();
  server.clientID = 1;
  const parsed = parse(markdown);
  const authored = schema.marks.proofAuthored.create({ by: SEED_AUTHOR });
  const seeded = EditorState.create({ doc: parsed }).tr.addMark(0, parsed.content.size, authored);
  prosemirrorToYXmlFragment(seeded.doc, server.getXmlFragment("prosemirror"));
  const seed = Y.encodeStateAsUpdate(server);
  const docs: Y.Doc[] = [server];
  const pending: { readonly from: Y.Doc; readonly update: Uint8Array }[] = [];
  const pages: Page[] = [];
  const constructions: ProofEditorConstruction[] = [];
  const missed = new Map<Page, Uint8Array[]>();
  const hand = (page: Page, frame: Uint8Array, last = false): void => {
    const apply = (): void => {
      page.series.arriving(last);
      Y.applyUpdate(page.doc, frame, RELAY);
    };
    if (!page.series.takes(page.socket, last, apply)) apply();
  };
  const relay = (from: Y.Doc, update: Uint8Array): void => {
    Y.applyUpdate(server, update, RELAY);
    for (const page of pages) {
      if (page.doc === from) continue;
      if (page.online) hand(page, update);
      else missed.get(page)?.push(update);
    }
  };
  const take = (doc: Y.Doc): Uint8Array[] => {
    const frames: Uint8Array[] = [];
    for (let index = 0; index < pending.length; ) {
      if (pending[index].from === doc) frames.push(pending.splice(index, 1)[0].update);
      else index += 1;
    }
    return frames;
  };
  try {
    await withDomWindow(async (window) => {
      const open = async (name: string, client: number, own?: DeliberateDeleteReporter) => {
        let series: AnswerSeries | undefined;
        const doc = new Y.Doc({ gcFilter: () => series?.mayCollect() ?? true });
        doc.clientID = client;
        docs.push(doc);
        Y.applyUpdate(doc, seed, RELAY);
        doc.on("update", (update: Uint8Array, origin: unknown) => {
          if (origin !== RELAY) pending.push({ from: doc, update });
        });
        series = new AnswerSeries(doc, RELAY);
        const root = window.document.body.appendChild(window.document.createElement("div"));
        const construction = await constructProofEditor(root as unknown as HTMLElement, {
          access: "edit",
          deliberateDeleteReporter: own,
          heatMapMode: "hidden",
          onMarkClick: () => {},
          onMarkHover: () => {},
          user: { color: "#0369a1", name },
          ydoc: doc,
        });
        constructions.push(construction);
        await construction.bind();
        const page: Page = { doc, online: true, series, socket: {}, view: construction.view };
        pages.push(page);
        return page;
      };
      try {
        const alice = await open("alice", CLIENTS.alice);
        const carol = await open("carol", CLIENTS.carol);
        const bob = await open("bob", CLIENTS.bob, reporter);
        const room: Room = {
          alice,
          bob,
          carol,
          disconnect(page) {
            page.online = false;
            page.series.socketClosed(page.socket);
            missed.set(page, []);
          },
          reconnect(page, { afterTheBound, marker }, held) {
            if (afterTheBound) jest.useFakeTimers();
            try {
              page.socket = {};
              page.series.socketOpened(page.socket);
              page.series.syncStep1Written(page.socket);
              for (const frame of missed.get(page) ?? []) hand(page, frame);
              missed.delete(page);
              held();
              if (marker) page.series.marked(page.socket);
              if (afterTheBound) jest.advanceTimersByTime(ANSWER_BOUND_MS);
            } finally {
              jest.useRealTimers();
            }
            page.online = true;
            hand(page, Y.encodeStateAsUpdate(server, Y.encodeStateVector(page.doc)));
            hand(page, NOTHING, true);
          },
          relayPastBob(from) {
            const update = Y.encodeStateAsUpdate(from.doc, Y.encodeStateVector(alice.doc));
            Y.applyUpdate(server, update, RELAY);
            Y.applyUpdate(alice.doc, update, RELAY);
          },
          send(page) {
            for (const frame of take(page.doc)) relay(page.doc, frame);
          },
          async settle() {
            for (let round = 0; round < 40; round += 1) {
              await endOfTask();
              const online = pages.filter((page) => page.online);
              if (!pending.some(({ from }) => online.some((page) => page.doc === from))) return;
              for (const page of online) room.send(page);
            }
            throw new Error("the room did not settle");
          },
        };
        await run(room);
      } finally {
        for (const construction of constructions) await construction.destroy();
        for (const page of pages) page.series.destroy();
      }
    });
  } finally {
    for (const doc of docs) doc.destroy();
  }
}

function caretAt(view: EditorView, pos: number): void {
  view.dom.focus();
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
}

/** Types `text` at content `offset` of the textblock with `unitId` in `view`, as `actor`. */
function typesAs(view: EditorView, unitId: string, offset: number, text: string, actor: string) {
  const before = getCurrentActor();
  setCurrentActor(actor);
  try {
    caretAt(view, positionIn(view.state.doc, unitId, offset));
    typeText(view, text);
  } finally {
    setCurrentActor(before);
  }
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

/** How the frames a page applied read: each alone, none alone, or some alone. */
function readingOf(alone: readonly boolean[]): string {
  if (alone.length === 0) return "nothing applied";
  if (alone.every(Boolean)) return "each alone";
  return alone.some(Boolean) ? "some alone" : "none alone";
}

/**
 * Plays two reconnects of Bob's on a page that reports to `spy`. Before each, Bob goes offline and
 * Alice types a letter at the end of "first", Q and then R, which Bob misses; he reconnects, the
 * room's broadcast of her letter reaches his new socket before the answer, and the answer comes as
 * `answer` says. Answers, for each, what Bob read of "first" while his window held and a task after
 * the reconnect, how the frames he applied meanwhile read, and every report his page made so far;
 * and how often his page asked whether its monitoring is on.
 */
async function twoReconnects(answer: Answer, spy: SpyReporter) {
  const reconnects: unknown[] = [];
  await withRoom(LIST, spy.reporter, async (room) => {
    const { alice, bob } = room;
    const alone = watchBob(room);
    const first = textblockId(bob.view.state.doc, "first");
    const read = () => textOf(elementById(bob.doc, first));
    for (const letter of ["Q", "R"]) {
      room.disconnect(bob);
      caretAt(alice.view, positionIn(alice.view.state.doc, first));
      typeText(alice.view, letter);
      room.send(alice);
      let held = "";
      room.reconnect(bob, answer, () => {
        held = read();
      });
      await endOfTask();
      reconnects.push({
        after: read(),
        held,
        reading: readingOf(alone.splice(0)),
        reports: [...spy.report.mock.calls],
      });
    }
  });
  return { asked: spy.enabled.mock.calls.length, reconnects };
}

describe("a reconnect's join window that the answer bound ends", () => {
  test(`where neither a marker nor a SyncStep2 comes within ${ANSWER_BOUND_MS} ms of Bob's SyncStep1, his window holds Alice's letter until the bound and then applies it and the answer alone, and his page reports answer-bound once each time: twice for two such reconnects; with tracking off, the reporter is asked each time and nothing is reported; with the marker before the bound (a contrast), the answer reads as its series and nothing is reported`, async () => {
    const fallback = { afterTheBound: true, marker: false };
    const once = [["answer-bound"]];
    const twice = [["answer-bound"], ["answer-bound"]];
    expect(await twoReconnects(fallback, spyReporter(true))).toEqual({
      asked: 2,
      reconnects: [
        { after: "firstQ", held: "first", reading: "each alone", reports: once },
        { after: "firstQR", held: "firstQ", reading: "each alone", reports: twice },
      ],
    });
    expect(await twoReconnects(fallback, spyReporter(false))).toEqual({
      asked: 2,
      reconnects: [
        { after: "firstQ", held: "first", reading: "each alone", reports: [] },
        { after: "firstQR", held: "firstQ", reading: "each alone", reports: [] },
      ],
    });
    expect(await twoReconnects({ afterTheBound: true, marker: true }, spyReporter(true))).toEqual({
      asked: 0,
      reconnects: [
        { after: "firstQ", held: "first", reading: "none alone", reports: [] },
        { after: "firstQR", held: "firstQ", reading: "none alone", reports: [] },
      ],
    });
  });

  test("a reporter whose report throws stops nothing: at each bound Bob's window still applies Alice's held letter and the answer alone, and his page warns one line for each report it dropped", async () => {
    const spy = spyReporter(true);
    spy.report.mockImplementation(() => {
      throw new Error("the monitoring is down");
    });
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    try {
      const played = await twoReconnects({ afterTheBound: true, marker: false }, spy);
      expect(played.reconnects).toMatchObject([
        { after: "firstQ", held: "first", reading: "each alone" },
        { after: "firstQR", held: "firstQ", reading: "each alone" },
      ]);
      expect(warn.mock.calls.map(([line]) => line)).toEqual(
        Array(2).fill(
          "structural carry: dropped the report of a fallback, whose write failed: the monitoring is down"
        )
      );
    } finally {
      warn.mockRestore();
    }
  });
});

describe("a reconnect's join window that the SyncStep2 of an answer with no marker ends", () => {
  test("where the server writes no marker, Bob's window holds Alice's letter and the answer's part until the SyncStep2 and then applies them and the SyncStep2 alone, and his page reports no-marker-reconnect once each time: twice for two such reconnects; with tracking off, the reporter is asked each time and nothing is reported; with the marker (a contrast), the answer reads as its series and nothing is reported", async () => {
    const fallback = { afterTheBound: false, marker: false };
    const once = [["no-marker-reconnect"]];
    const twice = [["no-marker-reconnect"], ["no-marker-reconnect"]];
    expect(await twoReconnects(fallback, spyReporter(true))).toEqual({
      asked: 2,
      reconnects: [
        { after: "firstQ", held: "first", reading: "each alone", reports: once },
        { after: "firstQR", held: "firstQ", reading: "each alone", reports: twice },
      ],
    });
    expect(await twoReconnects(fallback, spyReporter(false))).toEqual({
      asked: 2,
      reconnects: [
        { after: "firstQ", held: "first", reading: "each alone", reports: [] },
        { after: "firstQR", held: "firstQ", reading: "each alone", reports: [] },
      ],
    });
    expect(await twoReconnects({ afterTheBound: false, marker: true }, spyReporter(true))).toEqual({
      asked: 0,
      reconnects: [
        { after: "firstQ", held: "first", reading: "none alone", reports: [] },
        { after: "firstQR", held: "firstQ", reading: "none alone", reports: [] },
      ],
    });
  });
});

describe("a transaction whose placements the relay-race guard withholds", () => {
  test("in xbayz Carol types b after b, which Alice gets and Bob does not; Bob deletes b, which Alice gets; Alice Tabs, which reaches Bob before Carol's b: the guard withholds the placement of his logged b, and his page reports relay-race-withheld once; with tracking off, the reporter is asked once and nothing is reported; with Carol's b reaching Bob first (a contrast), nothing parks, nothing is withheld and nothing is reported", async () => {
    const play = async (tracking: boolean, race: boolean) => {
      const spy = spyReporter(tracking);
      const read: unknown[] = [];
      await withRoom(LIST, spy.reporter, async (room) => {
        const { alice, bob, carol } = room;
        const unitId = textblockId(bob.view.state.doc, "xbayz");
        typesAs(carol.view, unitId, 2, "b", "human:carol");
        if (race) room.relayPastBob(carol);
        else room.send(carol);
        bob.view.dispatch(
          bob.view.state.tr.delete(
            positionIn(bob.view.state.doc, unitId, 1),
            positionIn(bob.view.state.doc, unitId, 2)
          )
        );
        room.send(bob);
        caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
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
    await withRoom(LIST, spy.reporter, async (room) => {
      const { alice, bob, carol } = room;
      const unitId = textblockId(bob.view.state.doc, "xbayz");
      typesAs(carol.view, unitId, 2, "b", "human:carol");
      room.relayPastBob(carol);
      typesAs(bob.view, unitId, 5, "Q", "human:bob");
      caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
      expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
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
});
