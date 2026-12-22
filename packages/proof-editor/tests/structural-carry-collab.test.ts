/**
 * The structural carry written from the page (src/structural-carry-plugin.ts), on real editors in
 * a room that relays each page's frames as the sender wrote them or as the room re-encodes them,
 * and that a page can leave and rejoin through the server's state answer, cut into messages as
 * ygo cuts it.
 *
 * Bob types into a table row or a list item while Alice, unseen, replaces it: a header-row delete,
 * a Tab or a Shift-Tab, a list's new type. At `main` Bob's text is deleted with the element; here
 * Bob's page writes it into the element that holds the same block id, as Bob's own edit, and both
 * editors, both documents and the server read the same.
 */

import {
  afterAll,
  afterEach,
  beforeAll,
  describe,
  expect,
  jest,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import { closeHistory } from "@milkdown/kit/prose/history";
import type { Node, Schema } from "@milkdown/kit/prose/model";
import { EditorState, NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { getCurrentActor, setCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import {
  initProseMirrorDoc,
  updateYFragment,
  ySyncPluginKey,
  yXmlFragmentToProseMirrorRootNode,
} from "y-prosemirror";
import * as Y from "yjs";
import { ANSWER_BOUND_MS, AnswerSeries } from "../src/answer-series";
import { holdEditsToBlock } from "../src/block-edit-hold";
import type { ItemRange } from "../src/item-ranges";
import * as itemRanges from "../src/item-ranges";
import type { DeliberateDeleteReporter } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless";
import * as parkedReading from "../src/parked-updates";
import { endOfTask } from "../src/progressive-build";
import {
  PROMOTION_META,
  PROMOTION_YIELD_META,
  type PromotionRange,
  type PromotionRun,
  PromotionYield,
  readPromotionRuns,
} from "../src/promotion-yield";
import * as carryPlanner from "../src/structural-carry";
import * as absentReading from "../src/structural-carry-absent";
import * as alignment from "../src/structural-carry-alignment";
import { DeliberateDeleteLog } from "../src/structural-carry-log";
import {
  STRUCTURAL_CARRY_META,
  STRUCTURAL_CARRY_TR_META,
  structuralCarryOf,
} from "../src/structural-carry-plugin";
import * as carryRead from "../src/structural-carry-read";
import {
  type CarryPlan,
  carryWork,
  type Refusal,
  resetCarryWork,
} from "../src/structural-carry-types";
import { ReplacedUnits } from "../src/structural-carry-units";
import {
  runTableAction,
  run as runTableTransaction,
  tableItemTransaction,
} from "../src/table-commands";
import {
  alignmentsOf,
  contentOf,
  DOCS_ITEM,
  elementById,
  findElement,
  itemOf,
  marksKey,
  nodeById,
  type Piece,
  positionIn,
  textblockId,
  textOf,
  UNIT_TESTS_ITEM,
} from "./carry-documents";
import {
  type Answer,
  type BeforeTheAnswer,
  CAROL_ALICE_BOB,
  caretAt,
  type Page,
  RELAY,
  type Relay,
  type Room,
  type RoomOptions,
  relayPastBob,
  spyReporter,
  typesAs,
  withRoom,
} from "./carry-test-room";
import { press, pressKey, typeText } from "./marks-editor";
import { placeInCell, tableContext } from "./table-actions";
import { cutAsYgo, encodeUpdate, type Struct } from "./ygo-answer";

let schema: Schema;
let parse: (markdown: string) => Node;

beforeAll(async () => {
  const proof = await createHeadlessProof();
  schema = proof.schema;
  parse = (markdown) => proof.parseMarkdown(markdown);
});

afterEach(() => {
  setSystemTime();
});

/**
 * The mark the editor gives what a person types: its actor is the process's current one, set by
 * the last editor built, which is Bob's in every room here, so Alice's typing carries it too.
 */
const AUTHORED = { proofAuthored: { by: "human:bob", id: null } };

/** The strong mark the seed's `**…**` reads as. */
const STRONG = { strong: { marker: "*" } };

const TABLE = "Peer\n\n| H1 | H2 |\n| --- | --- |\n| **A1** | A2 |\n| B1 | B2 |";
/** Three body rows, so a second header-row delete promotes the row with the strong cell. */
const THREE_ROW_TABLE =
  "Peer\n\n| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| **B1** | B2 |\n| C1 | C2 |";
const TAB_LIST = "- KFIRST\n- **KTAR**GET\n- KLAST\n";
const SHIFT_TAB_LIST = "- KFIRST\n  - **KTAR**GET\n- KLAST\n";
const NESTED_LIST = "- KFIRST\n  - KMID\n  - **KTAR**GET\n- KLAST\n";
const TASK_LIST = "- [ ] KFIRST\n- [ ] **KTAR**GET\n- [ ] KLAST\n";
const CHECKED_TASK_LIST = "- [ ] KFIRST\n- [x] **KTAR**GET\n- [ ] KLAST\n";
/** A list whose second item holds a character the page deletes, then a Tab copies. */
const AZB_LIST = "- first\n- azb\n- last\n";
/** `AZB_LIST`, then a table right after it, where `placeInCell` finds one. */
const LIST_AND_TABLE = `${AZB_LIST}\n| H1 | H2 |\n| --- | --- |\n| **A1** | A2 |\n| B1 | B2 |`;

// ---------------------------------------------------------------------------------------------
// How the replacement and the typing reach a page in the room.

/** How the replacement reaches the typist: as a frame through each relay, or in a reconnect. */
type Delivery = "the sender relay" | "the room relay" | "a reconnect";
const DELIVERIES: readonly Delivery[] = ["the sender relay", "the room relay", "a reconnect"];

/** How Alice's or Carol's writes reach Bob: as their frames, as one merged frame, or on a reconnect. */
type Via = "separate frames" | "one merged frame" | "a reconnect";
const VIAS: readonly Via[] = ["separate frames", "one merged frame", "a reconnect"];

/** The delivery that `via` through `relay` makes. */
function deliveryOf(relay: Relay, via: Via): Delivery {
  if (via === "a reconnect") return "a reconnect";
  return relay === "sender" ? "the sender relay" : "the room relay";
}

/** The relay and the way that make `delivery`: a reconnect goes through the room relay. */
function relayAndVia(delivery: Delivery): readonly [Relay, Via] {
  if (delivery === "a reconnect") return ["room", "a reconnect"];
  return [delivery === "the sender relay" ? "sender" : "room", "separate frames"];
}

/** Which of the two edits each writer made unseen by the other happens first. */
type Order = "the typing first" | "the edit first";
const ORDERS: readonly Order[] = ["the typing first", "the edit first"];

/** A generated seed's choice: by the seed's remainder by three, so each choice takes every third seed. */
function beforeTheAnswerOf(run: number): BeforeTheAnswer {
  const choices: readonly BeforeTheAnswer[] = [
    "nothing",
    "the last batch's updates",
    "the last batch's updates, then an awareness frame",
  ];
  return choices[run % 3];
}

/**
 * Whether a generated seed's reconnect first drops after the answer's first part: for the seeds
 * whose remainder by six is three or more, so each choice before the answer meets both. The
 * dropped reconnect gets the seed's choice before its answer, and the next gets nothing before its
 * marker: a room broadcasts a batch once, as it applies it, and it applied the seed's batches
 * before it encoded the dropped answer.
 */
function dropsFirstOf(run: number): boolean {
  return run % 6 >= 3;
}

/**
 * The markdown of a list whose second item is the textblock `unitText`, its "\n" a hard break,
 * after an item "first", with an item "last" after it where `last` is set.
 */
function listSeed(unitText: string, { last = false }: { readonly last?: boolean } = {}): string {
  return `- first\n- ${unitText.replace("\n", "\\\n  ")}\n${last ? "- last\n" : ""}`;
}

// ---------------------------------------------------------------------------------------------
// Reading a document.

/**
 * What a textblock holds and, where a list item holds it, the item's `checked` and the blocks in
 * it: what the carry must bring back.
 */
function readUnit(doc: Y.Doc, unitId: string) {
  const unit = elementById(doc, unitId);
  const parent = unit.parent;
  const item = parent instanceof Y.XmlElement && parent.nodeName === "list_item" ? parent : null;
  return {
    content: contentOf(unit),
    item:
      item === null
        ? null
        : {
            blocks: item.toArray().flatMap((child) =>
              child instanceof Y.XmlElement
                ? [
                    {
                      blockId: child.getAttribute("blockId"),
                      content: child.nodeName === "paragraph" ? contentOf(child) : child.nodeName,
                    },
                  ]
                : []
            ),
            checked: item.getAttribute("checked") ?? null,
          },
  };
}

function markdownOf(page: Page): string {
  if (page.handle === undefined) throw new Error(`${page.name}'s editor has not adopted yet`);
  return page.handle.getMarkdown();
}

/** Every editor, every document and the server read the same, and so does their Markdown. */
function expectConverged(room: Room): void {
  const [first, ...rest] = room.pages;
  const fragment = (doc: Y.Doc) => doc.getXmlFragment("prosemirror").toJSON();
  for (const page of room.pages) {
    const fromYjs = yXmlFragmentToProseMirrorRootNode(
      page.doc.getXmlFragment("prosemirror"),
      page.view.state.schema
    );
    expect(page.view.state.doc.toJSON()).toEqual(fromYjs.toJSON());
  }
  for (const page of rest) {
    expect(page.view.state.doc.toJSON()).toEqual(first.view.state.doc.toJSON());
    expect(fragment(page.doc)).toBe(fragment(first.doc));
    expect(markdownOf(page)).toBe(markdownOf(first));
  }
  expect(fragment(room.server)).toBe(fragment(first.doc));
}

/** Runs `run` with `console.warn` silenced, and answers the lines the structural carry warned. */
async function carryWarnings(run: () => Promise<void> | void): Promise<string[]> {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  try {
    await run();
    return warn.mock.calls
      .map(([line]) => String(line))
      .filter((line) => line.startsWith("structural carry:"));
  } finally {
    warn.mockRestore();
  }
}

// ---------------------------------------------------------------------------------------------
// What the writers do.

/** Bob types `KEPT` one letter into the unit, inside its strong run where it opens with one. */
function typesKept(view: EditorView, unitId: string): void {
  caretAt(view, positionIn(view.state.doc, unitId, 1));
  typeText(view, "KEPT");
}

/** Bob checks the task that holds the unit, then types into it. */
function checksAndTypes(view: EditorView, unitId: string): void {
  const { pos } = itemOf(view.state.doc, unitId);
  view.dispatch(view.state.tr.setNodeAttribute(pos, "checked", true));
  typesKept(view, unitId);
}

/** Bob adds a paragraph of his own inside the item that holds the unit, after the unit. */
function addsABlock(view: EditorView, unitId: string): void {
  const { node, pos } = itemOf(view.state.doc, unitId);
  const after = pos + 1 + (node.firstChild?.nodeSize ?? 0);
  const { schema: own } = view.state;
  view.dispatch(view.state.tr.insert(after, own.nodes.paragraph.create(null, own.text("NEW"))));
}

/** A run with two overlapping asks (hashed Yjs mark keys), an astral character and an inline leaf. */
function typesRichRun(view: EditorView, unitId: string): void {
  caretAt(view, positionIn(view.state.doc, unitId, 1));
  const ask = view.state.schema.marks.dispatchAsk;
  view.dispatch(
    view.state.tr
      .addStoredMark(ask.create({ id: "first-ask", by: "bob" }))
      .addStoredMark(ask.create({ id: "second-ask", by: "bob" }))
  );
  typeText(view, "x😀");
  view.dispatch(view.state.tr.replaceSelectionWith(view.state.schema.nodes.hardbreak.create()));
  typeText(view, "y");
}

/** Alice presses `key` with the caret at the end of the unit. */
const alicePresses =
  (key: "Tab" | "Shift-Tab") =>
  (room: Room, unitId: string): void => {
    const { alice } = room;
    caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
    expect(pressKey(alice.view, key).defaultPrevented).toBe(true);
  };

/** Alice's header-row delete from the table menu. */
function alicePromotes(room: Room): void {
  placeInCell(room.alice.view, 0, 0);
  expect(runTableAction(room.alice.view, tableContext(room.alice.view), "delete-row")).toBe(true);
}

/**
 * Alice deletes the first table's header row with a transaction that promotes no row, and table
 * repair (`tableRepairPlugin`) makes the first body row the header in the transaction it appends.
 */
function aliceLeavesTheHeaderToRepair(room: Room): void {
  const { view } = room.alice;
  let at = -1;
  view.state.doc.descendants((node, pos) => {
    if (at < 0 && node.type.name === "table") at = pos;
    return at < 0;
  });
  const table = view.state.doc.nodeAt(at);
  const header = table?.firstChild;
  if (table == null || header == null) throw new Error("the document holds no table");
  const rows = table.content.cut(header.nodeSize);
  const tr = view.state.tr.replaceWith(
    at,
    at + table.nodeSize,
    table.type.create(table.attrs, rows, table.marks)
  );
  expect(tr.doc.nodeAt(at)?.firstChild?.type.name).toBe("table_row");
  view.dispatch(tr);
  const repaired = view.state.doc.nodeAt(at)?.firstChild;
  expect(repaired?.type.name).toBe("table_header_row");
  expect(repaired?.textContent).toBe(rows.firstChild?.textContent);
}

/**
 * An API write that retypes the first list into an ordered list whose items keep their block ids
 * and their paragraphs', the shape the server writes for a list-type replace, read from the
 * server as it stands.
 */
function apiRetypes(room: Room): void {
  const fragment = room.server.getXmlFragment("prosemirror");
  const { doc: stale, meta } = initProseMirrorDoc(fragment, schema);
  const list = stale.child(0);
  const ordered = schema.nodes.ordered_list.create(
    { ...list.attrs, blockId: "a-new-list" },
    list.content
  );
  const retyped = stale.copy(stale.content.replaceChild(0, ordered));
  room.server.transact(() => updateYFragment(room.server, fragment, retyped, meta), ySyncPluginKey);
}

/**
 * Alice's editor numbers its first list: its first item reads as ordered, and Milkdown's
 * `syncListOrderPlugin` makes the list an ordered list in the transaction it appends.
 */
function aliceNumbersTheList(room: Room): void {
  const { view } = room.alice;
  const { tr } = view.state;
  let pos = 1;
  view.state.doc.child(0).forEach((item, _offset, index) => {
    tr.setNodeMarkup(pos, undefined, {
      ...item.attrs,
      label: `${index + 1}.`,
      listType: index === 0 ? "ordered" : item.attrs.listType,
    });
    pos += item.nodeSize;
  });
  view.dispatch(tr);
  expect(view.state.doc.child(0).type.name).toBe("ordered_list");
}

interface CarryCase {
  readonly markdown: string;
  /** The seeded text of the textblock Bob writes into. */
  readonly unit: string;
  readonly type: (view: EditorView, unitId: string) => void;
  readonly replace: (room: Room, unitId: string) => void;
  readonly expectedList?: { type: string; items: readonly string[] };
  /**
   * What the unit reads on every page and the server, its text and its pieces, and the cell and
   * row that hold it.
   */
  readonly carried?: {
    readonly text: string;
    readonly content: readonly Piece[];
    readonly cell: string;
    readonly row: string;
  };
  /** How many frames bring the replacement to Bob through each delivery. */
  readonly frames?: Readonly<Record<Delivery, number>>;
}

/**
 * Bob writes into the unit as `c` says while the other writer replaces it unseen, in `order`, the
 * replacement reaching Bob as `delivery` says: once the room settles, every editor, document and
 * the server read the same, and the unit's block id holds what Bob's unit held, its marks and its
 * item's `checked` and blocks included.
 */
async function expectCarried(c: CarryCase, delivery: Delivery, order: Order): Promise<void> {
  await withRoom(
    c.markdown,
    { relay: delivery === "the sender relay" ? "sender" : "room" },
    async (room) => {
      const { bob } = room;
      const unitId = textblockId(bob.view.state.doc, c.unit);
      if (delivery === "a reconnect") room.disconnect(bob);
      if (order === "the edit first") c.replace(room, unitId);
      c.type(bob.view, unitId);
      const before = readUnit(bob.doc, unitId);
      if (order === "the typing first") c.replace(room, unitId);
      // A state answer cut into messages counts as the one frame the carry reads it as.
      let frames = 0;
      const count = (_update: Uint8Array, origin: unknown, _doc: Y.Doc, tr: Y.Transaction) => {
        if (origin === RELAY && !bob.series.continues(tr)) frames += 1;
      };
      bob.doc.on("update", count);
      room.sync();
      if (delivery === "a reconnect") room.reconnect(bob);
      bob.doc.off("update", count);
      if (c.frames !== undefined) expect(frames).toBe(c.frames[delivery]);
      await room.settle();
      expectConverged(room);
      for (const doc of [room.alice.doc, bob.doc, room.server]) {
        if (c.carried !== undefined) {
          const unit = elementById(doc, unitId);
          expect(textOf(unit)).toBe(c.carried.text);
          expect(contentOf(unit)).toEqual([...c.carried.content]);
          const cell = unit.parent as Y.XmlElement;
          expect([cell.nodeName, (cell.parent as Y.XmlElement).nodeName]).toEqual([
            c.carried.cell,
            c.carried.row,
          ]);
        }
        expect(readUnit(doc, unitId)).toEqual(before);
        if (c.expectedList !== undefined) {
          const list = yXmlFragmentToProseMirrorRootNode(
            doc.getXmlFragment("prosemirror"),
            schema
          ).child(0);
          expect({
            type: list.type.name,
            items: list.children.map((item) => item.textContent),
          }).toEqual({ ...c.expectedList, items: [...c.expectedList.items] });
        }
      }
    }
  );
}

function eachDelivery(c: CarryCase, orders: readonly Order[] = ORDERS): void {
  for (const delivery of DELIVERIES) {
    for (const order of orders) {
      test(`${order}, through ${delivery}`, async () => {
        await expectCarried(c, delivery, order);
      });
    }
  }
}

// ---------------------------------------------------------------------------------------------

describe("carries text typed into a body row a promotion took", () => {
  eachDelivery({ markdown: TABLE, replace: alicePromotes, type: typesKept, unit: "A1" });
  describe("with overlapping marks, an astral character and a hard break", () => {
    eachDelivery({ markdown: TABLE, replace: alicePromotes, type: typesRichRun, unit: "A1" }, [
      "the typing first",
    ]);
  });
  // Through a reconnect both promotions reach the page in one frame, and the first promotion's
  // header character, which the second deleted, arrives collected: a wildcard before the live
  // character the page's own one is equal to. Through a relay they arrive as two.
  describe("promoted by the second of two header-row deletes", () => {
    eachDelivery(
      {
        carried: {
          cell: "table_header",
          content: [
            { marks: STRONG, text: "B" },
            { marks: { ...STRONG, ...AUTHORED }, text: "KEPT" },
            { marks: STRONG, text: "1" },
          ],
          row: "table_header_row",
          text: "BKEPT1",
        },
        frames: { "a reconnect": 1, "the room relay": 2, "the sender relay": 2 },
        markdown: THREE_ROW_TABLE,
        replace: (room) => {
          alicePromotes(room);
          alicePromotes(room);
        },
        type: typesKept,
        unit: "B1",
      },
      ["the typing first"]
    );
  });
  /**
   * While Bob is offline, Alice adds a table after Peer, and Bob reconnects: to a server process
   * that writes no marker, whose answer as ygo cuts it brings the table and ends; or, for `"a kept
   * set"`, to one that writes it, his socket dropping after the answer's first message, which
   * brings the table. Then Bob types Q at the end of A1, the first body cell, and Carol, who has
   * not had his Q, deletes the header row, which gives its paragraph A1's block id: her frame
   * reaches him live, or, after the drop, as the room's broadcast after his next SyncStep1 and
   * before that answer's marker. Answers what every page and the server read of A1's text.
   */
  const promotesAnAnsweredTable = async (window: "no marker" | "a kept set") => {
    let read: string[] = [];
    const options = {
      carol: true,
      clients: CAROL_ALICE_BOB,
      marker: window === "a kept set",
      relay: "room" as const,
    };
    await withRoom("Peer\n", options, async (room) => {
      const { alice, bob, carol } = room;
      if (carol === undefined) throw new Error("the room has no Carol");
      room.disconnect(bob);
      const { state } = alice.view;
      const table = parse("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |").child(0);
      alice.view.dispatch(
        state.tr.insert(state.doc.content.size, state.schema.nodeFromJSON(table.toJSON()))
      );
      room.sync();
      await room.settle();
      const unitId = textblockId(alice.view.state.doc, "A1");
      const carolPromotes = (): Uint8Array => {
        const written: Uint8Array[] = [];
        const write = (update: Uint8Array) => written.push(update);
        carol.doc.on("update", write);
        placeInCell(carol.view, 0, 0);
        expect(runTableAction(carol.view, tableContext(carol.view), "delete-row")).toBe(true);
        carol.doc.off("update", write);
        return Y.mergeUpdates(written);
      };
      if (window === "no marker") {
        room.reconnect(bob);
        await room.settle();
        typesAs(bob.view, unitId, 2, "Q", "human:bob");
        carolPromotes();
        room.send(carol);
      } else {
        room.reconnect(bob, "as ygo cuts it, the socket dropping after one");
        await room.settle();
        typesAs(bob.view, unitId, 2, "Q", "human:bob");
        const promotion = carolPromotes();
        room.sync();
        await room.settle();
        room.reconnect(bob, "as ygo cuts it", undefined, () => room.receive(bob, promotion));
      }
      await room.settle();
      expectConverged(room);
      read = textsOf(room, unitId);
    });
    return read;
  };
  const WINDOWS = [
    [
      "no marker",
      "a server process that writes no marker, whose answer as ygo cuts it brings the table and ends; live after it",
      withoutTheUnmarkedRule,
    ],
    [
      "a kept set",
      "a server process that writes the marker, and his socket drops after the answer's first message, which brings the table; while he is offline",
      withoutTheDroppedRule,
    ],
  ] as const;
  for (const [window, steps, withoutTheRule] of WINDOWS) {
    test(`while Bob is offline, Alice adds a table; Bob reconnects to ${steps}, he types Q at the end of A1, the first body cell, and Carol, before his Q reaches her, deletes the header row, which gives the header's paragraph, an element that answer brought, A1's block id: her promotion's copy is her own, so his Q is carried, as with no element withheld for a copy that answer brought (a contrast); with the promoted element counted as such a copy (a control), his Q is lost`, async () => {
      const read = await promotesAnAnsweredTable(window);
      expect(read).toEqual(["A1Q", "A1Q", "A1Q", "A1Q"]);
      let lifted: string[] = [];
      await withoutTheRule(async () => {
        lifted = await promotesAnAnsweredTable(window);
      });
      expect(lifted).toEqual(read);
      const counted = spyOn(carryRead, "gaveBlockId").mockReturnValue(false);
      try {
        expect(await promotesAnAnsweredTable(window)).toEqual(["A1", "A1", "A1", "A1"]);
      } finally {
        counted.mockRestore();
      }
    });
  }
});

describe("carries text typed into a body row table repair promoted", () => {
  eachDelivery({
    markdown: TABLE,
    replace: aliceLeavesTheHeaderToRepair,
    type: typesKept,
    unit: "A1",
  });
});

describe("carries text typed into an item Tab or Shift-Tab moved", () => {
  const cases: readonly (readonly [string, CarryCase])[] = [
    [
      "an unchecked task",
      { markdown: TASK_LIST, replace: alicePresses("Tab"), type: typesKept, unit: "KTARGET" },
    ],
    [
      "a checked task",
      {
        markdown: CHECKED_TASK_LIST,
        replace: alicePresses("Tab"),
        type: typesKept,
        unit: "KTARGET",
      },
    ],
    [
      "a task the typist checks",
      { markdown: TASK_LIST, replace: alicePresses("Tab"), type: checksAndTypes, unit: "KTARGET" },
    ],
    [
      "a plain item, Tab",
      { markdown: TAB_LIST, replace: alicePresses("Tab"), type: typesKept, unit: "KTARGET" },
    ],
    [
      "a plain item, Shift-Tab",
      {
        markdown: SHIFT_TAB_LIST,
        replace: alicePresses("Shift-Tab"),
        type: typesKept,
        unit: "KTARGET",
      },
    ],
    [
      "a nested item, Tab",
      { markdown: NESTED_LIST, replace: alicePresses("Tab"), type: typesKept, unit: "KTARGET" },
    ],
    [
      "a nested item, Shift-Tab",
      {
        markdown: NESTED_LIST,
        replace: alicePresses("Shift-Tab"),
        type: typesKept,
        unit: "KTARGET",
      },
    ],
    [
      "a block the typist added inside the item",
      { markdown: TAB_LIST, replace: alicePresses("Tab"), type: addsABlock, unit: "KTARGET" },
    ],
  ];
  for (const [name, c] of cases) {
    describe(name, () => {
      eachDelivery(c, name === "a plain item, Tab" ? ORDERS : ["the typing first"]);
    });
  }
});

describe("carries text typed into an item of a retyped list", () => {
  eachDelivery({
    markdown: TAB_LIST,
    replace: (room) => apiRetypes(room),
    type: typesKept,
    unit: "KTARGET",
    expectedList: { type: "ordered_list", items: ["KFIRST", "KKEPTTARGET", "KLAST"] },
  });
});

describe("carries text typed into a list Milkdown's syncListOrderPlugin retypes", () => {
  eachDelivery({
    markdown: TAB_LIST,
    replace: (room) => aliceNumbersTheList(room),
    type: typesKept,
    unit: "KTARGET",
    expectedList: { type: "ordered_list", items: ["KFIRST", "KKEPTTARGET", "KLAST"] },
  });
});

describe("an item's delete and Undo before a peer retypes its list", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`the ordered list keeps its exact items on both pages and the server, through the ${relay} relay`, async () => {
      await withRoom(
        "Intro\n\n- KFIRST\n- KTARGET\n- KLAST\n",
        { relay, undo: "shared" },
        async (room) => {
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "KTARGET");
          const item = itemOf(bob.view.state.doc, unitId);
          bob.view.dispatch(
            bob.view.state.tr.setSelection(NodeSelection.create(bob.view.state.doc, item.pos))
          );
          expect(press(bob.view, "Delete", { keyCode: 46 })).toBe(true);
          await room.settle();
          expect(bob.view.state.doc.child(1).children.map((node) => node.textContent)).toEqual([
            "KFIRST",
            "KLAST",
          ]);
          expect(pressKey(bob.view, "Mod-z").defaultPrevented).toBe(true);
          await room.settle();
          for (const page of [alice, bob]) {
            expect(page.view.state.doc.child(1).children.map((node) => node.textContent)).toEqual([
              "KFIRST",
              "KTARGET",
              "KLAST",
            ]);
          }
          const listPos = alice.view.state.doc.child(0).nodeSize;
          const list = alice.view.state.doc.child(1);
          alice.view.dispatch(
            alice.view.state.tr.setNodeMarkup(
              listPos,
              alice.view.state.schema.nodes.ordered_list,
              list.attrs
            )
          );
          expect(alice.view.state.doc.child(1).type.name).toBe("ordered_list");
          await room.settle();
          expectConverged(room);
          const expected = [
            { type: "paragraph", text: "Intro" },
            { type: "ordered_list", items: ["KFIRST", "KTARGET", "KLAST"] },
          ];
          for (const doc of [
            alice.view.state.doc,
            bob.view.state.doc,
            yXmlFragmentToProseMirrorRootNode(room.server.getXmlFragment("prosemirror"), schema),
          ]) {
            const shape: unknown[] = [];
            doc.forEach((node) => {
              if (node.type.name === "paragraph") {
                shape.push({ type: node.type.name, text: node.textContent });
              } else {
                const items: string[] = [];
                node.forEach((child) => {
                  items.push(child.textContent);
                });
                shape.push({ type: node.type.name, items });
              }
            });
            expect(shape).toEqual(expected);
          }
        }
      );
    });
  }
});

/** Bob types KEPT after the first K and END at the end of the unit: a carry of two runs. */
function typesKeptAndEnd(view: EditorView, unitId: string): void {
  typesKept(view, unitId);
  caretAt(view, positionIn(view.state.doc, unitId, "KKEPTTARGET".length));
  typeText(view, "END");
}

/**
 * What Bob types before Alice's Tab, what the unit then reads, and what it reads once he types ON
 * after the carry: right after the run his caret was in.
 */
const CARRIES = [
  ["one run", typesKept, "KKEPTTARGET", "KKEPTONTARGET"],
  ["two runs", typesKeptAndEnd, "KKEPTTARGETEND", "KKEPTTARGETENDON"],
] as const;

/** Bob's text carried into the item Alice's Tab moved; answers the unit's id. */
async function carryATab(
  room: Room,
  delivery?: Delivery,
  types: (view: EditorView, unitId: string) => void = typesKept,
  carried = "KKEPTTARGET"
): Promise<string> {
  const unitId = textblockId(room.bob.view.state.doc, "KTARGET");
  if (delivery === "a reconnect") room.disconnect(room.bob);
  types(room.bob.view, unitId);
  alicePresses("Tab")(room, unitId);
  room.sync();
  if (delivery === "a reconnect") room.reconnect(room.bob);
  await room.settle();
  expect(textOf(elementById(room.alice.doc, unitId))).toBe(carried);
  return unitId;
}

describe("one Undo removes the carried text, on the shared and on the local surface", () => {
  for (const [runs, types, carried] of CARRIES) {
    for (const undo of ["shared", "local"] as const) {
      for (const delivery of DELIVERIES) {
        const relay = delivery === "the sender relay" ? "sender" : "room";
        test(`${runs}, ${undo} undo, through ${delivery}`, async () => {
          await withRoom(TAB_LIST, { relay, undo }, async (room) => {
            const unitId = await carryATab(room, delivery, types, carried);
            expectConverged(room);
            expect(pressKey(room.bob.view, "Mod-z").defaultPrevented).toBe(true);
            await room.settle();
            expectConverged(room);
            for (const doc of [room.alice.doc, room.bob.doc, room.server]) {
              expect(textOf(elementById(doc, unitId))).toBe("KTARGET");
            }
          });
        });
      }
    }
  }
});

describe("the caret follows the carried text", () => {
  for (const [runs, types, carried, read] of CARRIES) {
    for (const delivery of DELIVERIES) {
      test(`${runs}, through ${delivery}`, async () => {
        await withRoom(
          TAB_LIST,
          { relay: delivery === "the sender relay" ? "sender" : "room" },
          async (room) => {
            const unitId = await carryATab(room, delivery, types, carried);
            typeText(room.bob.view, "ON");
            await room.settle();
            expectConverged(room);
            for (const doc of [room.alice.doc, room.bob.doc, room.server]) {
              expect(textOf(elementById(doc, unitId))).toBe(read);
            }
          }
        );
      });
    }
  }
});

describe("a run another page carries into a text stays where the page's carry of two runs goes into that text too", () => {
  for (const relay of ["sender", "room"] as const) {
    // Bob's page carries its two breaks and Carol's page her Z at once, each before the other's
    // carry reaches it.
    test(`in abcd Bob puts a hard break at the end and one at the start, and Carol types Z after b, unseen by Alice, who Tabs; through the ${relay} relay: <hardbreak>abZcd<hardbreak>`, async () => {
      await withRoom("- first\n- abcd\n- last\n", { carol: true, relay }, async (room) => {
        const { bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no third page");
        const unitId = textblockId(bob.view.state.doc, "abcd");
        alicePresses("Tab")(room, unitId);
        bobEdits(["break", 4], ["break", 0])(bob.view, unitId);
        caretAt(bob.view, positionIn(bob.view.state.doc, unitId, 1));
        caretAt(carol.view, positionIn(carol.view.state.doc, unitId, 2));
        typeText(carol.view, "Z");
        room.send(bob);
        room.send(carol);
        room.send(room.alice, true);
        await room.settle();
        expectHeld(room, unitId, { text: "<hardbreak>abZcd<hardbreak>" });
      });
    });
  }
});

describe("the carry's write finds each part's block on the state the parts before it left", () => {
  // The table's body row lacks a cell, so the carry's first part, the first local edit of the
  // table, appends the repair that fills it, which moves the text after the table.
  test("a run into a header cell of a table missing a cell, and a run into the text after it: H1X, afterY text", async () => {
    await withRoom(
      "| H1 | H2 |\n| --- | --- |\n| a |\n\nafter text\n",
      { relay: "room" },
      async (room) => {
        const { bob } = room;
        const carry = structuralCarryOf(bob.view);
        if (carry === undefined) throw new Error("the editor installed no structural carry");
        const { doc, schema } = bob.view.state;
        const run = (text: string, offset: number) => ({
          runs: [{ anchor: undefined, nodes: [schema.text(text)], offset }],
          targetBlockId: textblockId(doc, text === "X" ? "H1" : "after text"),
        });
        const write = (carry as unknown as { write(work: unknown): void }).write.bind(carry);
        write({ attributes: [], blocks: [], caret: undefined, units: [run("X", 2), run("Y", 5)] });
        await room.settle();
        expectConverged(room);
        for (const page of room.pages) {
          const texts: string[] = [];
          page.view.state.doc.descendants((node) => {
            if (node.isTextblock) texts.push(node.textContent);
            return !node.isTextblock;
          });
          expect(texts).toEqual(["H1X", "H2", "a", "", "afterY text"]);
        }
      }
    );
  });
});

/** Enough paragraphs after a document's first blocks for its build to take several batches. */
const PARAGRAPHS = Array.from({ length: 40 }, (_, index) => `Paragraph ${index}.`).join("\n\n");
/** A list the first batch builds, and the paragraphs after it. */
const LONG = `${TAB_LIST}\n${PARAGRAPHS}\n`;
const LONG_AZB = `${AZB_LIST}\n${PARAGRAPHS}\n`;

/** A build held after its first batch until `release` is called. */
function heldBuild() {
  const { promise, resolve } = Promise.withResolvers<void>();
  return {
    betweenBatches: async (batchesDone: number) => {
      if (batchesDone === 1) await promise;
    },
    release: () => resolve(),
  };
}

describe("carries during the progressive build", () => {
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    test(`the inserts go in through the build's writer, through ${delivery}`, async () => {
      const held = heldBuild();
      await withRoom(
        LONG,
        { bob: { betweenBatches: held.betweenBatches }, relay },
        async (room) => {
          const { bob } = room;
          await endOfTask();
          expect(bob.handle).toBeUndefined();
          const unitId = textblockId(bob.view.state.doc, "KTARGET");
          if (delivery === "a reconnect") room.disconnect(bob);
          typesKept(bob.view, unitId);
          const before = readUnit(bob.doc, unitId);
          alicePresses("Tab")(room, unitId);
          room.sync();
          if (delivery === "a reconnect") room.reconnect(bob);
          await room.settle();
          // Carried while the build still holds: the editor, Bob's document and the room have it.
          expect(bob.handle).toBeUndefined();
          expect(readUnit(bob.doc, unitId)).toEqual(before);
          expect(readUnit(room.alice.doc, unitId)).toEqual(before);
          expect(nodeById(bob.view.state.doc, unitId).node.textContent).toBe("KKEPTTARGET");
          held.release();
          await bob.bound;
          await room.settle();
          expectConverged(room);
          expect(readUnit(room.server, unitId)).toEqual(before);
        }
      );
    });

    test(`a compensating delete waits for the adoption, through ${delivery}`, async () => {
      const held = heldBuild();
      await withRoom(
        LONG_AZB,
        { bob: { betweenBatches: held.betweenBatches }, relay },
        async (room) => {
          const { alice, bob } = room;
          await endOfTask();
          const unitId = textblockId(bob.view.state.doc, "azb");
          if (delivery === "a reconnect") room.disconnect(bob);
          deletesTheZ(bob.view, unitId);
          caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
          expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
          room.sync();
          if (delivery === "a reconnect") room.reconnect(bob);
          await room.settle();
          // The build skips a write with y-prosemirror's origin: the delete waits.
          expect(textOf(elementById(bob.doc, unitId))).toBe("azb");
          held.release();
          await bob.bound;
          await room.settle();
          expectConverged(room);
          for (const doc of [alice.doc, bob.doc, room.server]) {
            expect(textOf(elementById(doc, unitId))).toBe("ab");
          }
        }
      );
    });
  }

  test("a compensating delete whose write fails at the adoption is dropped with one warning, and the editor still adopts the document", async () => {
    const held = heldBuild();
    await withRoom(
      LONG_AZB,
      { bob: { betweenBatches: held.betweenBatches }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        await endOfTask();
        const unitId = textblockId(bob.view.state.doc, "azb");
        deletesTheZ(bob.view, unitId);
        caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
        room.sync();
        await room.settle();
        const fail = spyOn(itemRanges, "deleteItemRanges").mockImplementationOnce(() => {
          throw new Error("delete refused");
        });
        try {
          const warnings = await carryWarnings(async () => {
            held.release();
            await bob.bound;
          });
          expect(warnings).toEqual([expect.stringContaining("whose write failed: delete refused")]);
        } finally {
          fail.mockRestore();
        }
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unitId))).toBe("azb");
        }
      }
    );
  });

  test("a promotion yield whose write fails at the adoption is dropped with one warning, and the waiting compensating delete still goes in", async () => {
    const held = heldBuild();
    await withRoom(
      LONG_AZB,
      { bob: { betweenBatches: held.betweenBatches }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        await endOfTask();
        const unitId = textblockId(bob.view.state.doc, "azb");
        deletesTheZ(bob.view, unitId);
        caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
        room.sync();
        await room.settle();
        const fail = spyOn(PromotionYield.prototype, "adopted").mockImplementationOnce(() => {
          throw new Error("yield refused");
        });
        try {
          const warnings = await carryWarnings(async () => {
            held.release();
            await bob.bound;
          });
          expect(fail).toHaveBeenCalledTimes(1);
          expect(warnings).toEqual([expect.stringContaining("whose write failed: yield refused")]);
        } finally {
          fail.mockRestore();
        }
        expect(bob.handle).toBeDefined();
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unitId))).toBe("ab");
        }
      }
    );
  });
});

describe("the row hold lets the carry through", () => {
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    test(`through ${delivery}`, async () => {
      await withRoom(TASK_LIST, { relay }, async (room) => {
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "KTARGET");
        if (delivery === "a reconnect") room.disconnect(bob);
        const item = itemOf(bob.view.state.doc, unitId);
        const itemId = item.node.attrs.blockId as string;
        // Bob checks the task, and then the row holds his edits to that item while he types.
        bob.view.dispatch(bob.view.state.tr.setNodeAttribute(item.pos, "checked", true));
        caretAt(bob.view, positionIn(bob.view.state.doc, unitId, 1));
        holdEditsToBlock(bob.view, () => itemId);
        typeText(bob.view, "KEPT");
        const before = readUnit(bob.doc, unitId);
        alicePresses("Tab")(room, unitId);
        room.sync();
        if (delivery === "a reconnect") room.reconnect(bob);
        await room.settle();
        expectConverged(room);
        expect(readUnit(bob.doc, unitId)).toEqual(before);
        expect(before.item?.checked).toBe(true);
      });
    });
  }
});

/** Bob deletes the character at `index` of the textblock holding `unitId`. */
function deletesAt(view: EditorView, unitId: string, index: number): void {
  const at = positionIn(view.state.doc, unitId, index);
  view.dispatch(view.state.tr.delete(at, at + 1));
}

/** Writes `text` over content offsets `from` to `to` of the textblock with `unitId`. */
function writesOver(view: EditorView, unitId: string, text: string, from: number, to: number) {
  const { doc } = view.state;
  view.dispatch(
    view.state.tr.insertText(text, positionIn(doc, unitId, from), positionIn(doc, unitId, to))
  );
}

/** Bob deletes the `z` of the textblock reading `azb`, inserting nothing. */
function deletesTheZ(view: EditorView, unitId: string): void {
  deletesAt(view, unitId, 1);
}

/** Bob deletes the list item that holds the unit, whole. */
function deletesTheItem(view: EditorView, unitId: string): void {
  const { node, pos } = itemOf(view.state.doc, unitId);
  view.dispatch(view.state.tr.delete(pos, pos + node.nodeSize));
}

/** One write of Alice's that replaces the item holding `unitId`. */
type Replace = (room: Room, unitId: string) => void;

/**
 * Bob deletes with `remove`, inserting nothing, while Alice replaces the item unseen with each of
 * `replace` in turn (a Tab by default), with no task between them, in `order`, delivered through
 * `relay` as `via` says; the room then settles.
 */
async function deleteBesideATab(
  room: Room,
  remove: (view: EditorView, unitId: string) => void,
  unitText: string,
  relay: Relay,
  via: Via,
  order: Order,
  replace: readonly Replace[] = [alicePresses("Tab")]
): Promise<string> {
  const { alice, bob } = room;
  const unitId = textblockId(bob.view.state.doc, unitText);
  const delivery = deliveryOf(relay, via);
  const merged = via === "one merged frame";
  if (delivery === "a reconnect") room.disconnect(bob);
  const replaceAll = () => {
    for (const each of replace) each(room, unitId);
  };
  if (order === "the edit first") replaceAll();
  remove(bob.view, unitId);
  if (order === "the typing first") replaceAll();
  if (delivery === "a reconnect") {
    room.sync();
    room.reconnect(bob);
  } else if (order === "the typing first") {
    // Bob's delete reaches the room first, then Alice's writes reach Bob.
    room.send(bob);
    room.send(alice, merged);
  } else {
    room.send(alice, merged);
    room.send(bob);
  }
  await room.settle();
  return unitId;
}

/** The update `doc`'s page writes as `edit` runs, which is what the room broadcasts of it. */
function writtenBy(doc: Y.Doc, edit: () => void): Uint8Array {
  const written: Uint8Array[] = [];
  const write = (update: Uint8Array) => written.push(update);
  doc.on("update", write);
  try {
    edit();
  } finally {
    doc.off("update", write);
  }
  return Y.mergeUpdates(written);
}

/**
 * Runs `run` with the relay-race guard lifted, a control: no frame reads as leaving the page
 * parking what it did not park before (`parksMore`), so the carry places as it would without the
 * guard.
 */
async function withoutTheGuard(run: () => Promise<void>): Promise<void> {
  const lift = spyOn(parkedReading, "parksMore").mockReturnValue(false);
  try {
    await run();
  } finally {
    lift.mockRestore();
  }
}

/**
 * In c, a break and y: Bob puts a break at the start and Alice deletes the seed's c and break,
 * which every page and the room get; Carol then types c before his break, which none has yet.
 */
async function carolTypesBeforeBobsBreak(room: Room, carol: Page, unitId: string): Promise<void> {
  bobWrites(["break", 0])(room.bob.view, unitId);
  room.send(room.bob);
  await room.settle();
  bobWrites(["delete", 1, 2])(room.alice.view, unitId);
  room.send(room.alice);
  await room.settle();
  typesAs(carol.view, unitId, 0, "c", "human:carol");
}

/** Alice Tabs, and her frame goes out, merged where `merged` says; the carry's work counts from it. */
function aliceTabs(room: Room, unitId: string, merged = false): void {
  alicePresses("Tab")(room, unitId);
  resetCarryWork();
  room.send(room.alice, merged);
}

/** Bob's page parks nothing after the frame it last applied, so the relay-race guard withheld nothing. */
function expectBobParksNothing(room: Room): void {
  expect(parkedReading.parkedOf(room.bob.doc)).toEqual({ deletes: null, structs: null });
  expect(carryWork.withheld).toEqual([]);
}

/**
 * What a deliberate delete leaves once the room converged, on every page and the server: the
 * unit reads `text`, or one of them where a family of v34 allows more than one, or, where the page
 * deleted the item, no element holds its block id and no page's Markdown holds `gone`.
 */
type Held = { readonly text: string | readonly string[] } | { readonly gone: string };

function expectHeld(room: Room, unitId: string, held: Held): void {
  expectConverged(room);
  if ("text" in held) {
    for (const doc of [...room.pages.map(({ doc }) => doc), room.server]) {
      const read = textOf(elementById(doc, unitId));
      if (typeof held.text === "string") expect(read).toBe(held.text);
      else expect(held.text).toContain(read);
    }
    return;
  }
  for (const page of room.pages) {
    expect(markdownOf(page)).not.toContain(held.gone);
    expect(findElement(page.doc, unitId)).toBeUndefined();
  }
  expect(findElement(room.server, unitId)).toBeUndefined();
}

/** What every page and the server read of the unit. */
function textsOf(room: Room, unitId: string): string[] {
  return [...room.pages.map((page) => page.doc), room.server].map((doc) =>
    textOf(elementById(doc, unitId))
  );
}

/** Turns every page's structural carry off, as at main. */
function carryOff(room: Room): void {
  for (const page of room.pages) structuralCarryOf(page.view)?.destroy();
}

/**
 * How a play departs from the head's: `marker`, where false, is a server process that writes no
 * answer-start marker; `carry`, where false, turns every page's carry off (`carryOff`), as at main.
 */
interface MarkerAndCarry {
  readonly carry?: boolean;
  readonly marker?: boolean;
}

/** The marker-off mode: a server process that writes no marker, with nothing before the answer. */
const NO_MARKER = { before: "nothing", marker: false } as const;

/**
 * Plays a row with every page's structural carry and again with none, as at main, and expects the
 * carry's reading, the same on every page and the server, no worse than main's against `trace`,
 * the looks the trace gives as `describeLook` writes them: each look read at least as often as
 * both the trace and main read it and at most as often as one of them, and the looks the trace
 * keeps in the trace's order or in main's; and, with marks and authorship stripped, no letter
 * read less often than both the trace and main, and the letters the carry's reading and main's
 * both keep in main's order.
 */
async function expectNoWorseThanMain(
  markdown: string,
  options: RoomOptions,
  unitText: string,
  play: (room: Room, unitId: string) => Promise<void>,
  trace: readonly string[]
): Promise<void> {
  const reading = async (main: boolean): Promise<string[]> => {
    let looks: string[] = [];
    await withRoom(markdown, options, async (room) => {
      if (main) carryOff(room);
      const unitId = textblockId(room.bob.view.state.doc, unitText);
      await play(room, unitId);
      await room.settle();
      expectConverged(room);
      const surfaces = [...room.pages.map(({ doc }) => doc), room.server].map((doc) =>
        liveTokens(doc, unitId).map(({ look }) => describeLook(look))
      );
      for (const each of surfaces) expect(each).toEqual(surfaces[0]);
      looks = surfaces[0];
    });
    return looks;
  };
  const head = await reading(false);
  const main = await reading(true);
  const counts = (looks: readonly string[]) => {
    const tally = new Map<string, number>();
    for (const look of looks) tally.set(look, (tally.get(look) ?? 0) + 1);
    return tally;
  };
  const [ours, atMain, wanted] = [counts(head), counts(main), counts(trace)];
  const problems: string[] = [];
  for (const look of new Set([...ours.keys(), ...atMain.keys(), ...wanted.keys()])) {
    const [reads, base, bar] = [ours.get(look) ?? 0, atMain.get(look) ?? 0, wanted.get(look) ?? 0];
    if (reads < Math.min(base, bar) || reads > Math.max(base, bar)) {
      problems.push(`${look} reads ${reads}, the trace ${bar}, main ${base}`);
    }
  }
  // The looks of `looks` that the trace holds, as many of each as it holds, in order.
  const traced = (looks: readonly string[]) => {
    const left = new Map(wanted);
    return looks.filter((look) => {
      const count = left.get(look) ?? 0;
      left.set(look, count - 1);
      return count > 0;
    });
  };
  const ordered = traced(head);
  let at = 0;
  for (const look of trace) if (at < ordered.length && ordered[at] === look) at++;
  if (at < ordered.length && ordered.join(" ") !== traced(main).join(" ")) {
    problems.push(`the trace's looks stand in neither its order nor main's`);
  }
  // The text, marks and authorship stripped: a letter lost in looks that each keep within their
  // own bound is still lost.
  const letterOf = (look: string) => (look.startsWith("<") ? look : look[0]);
  const [ourText, mainText] = [head.map(letterOf), main.map(letterOf)];
  const [ourLetters, mainLetters, tracedLetters] = [ourText, mainText, trace.map(letterOf)].map(
    counts
  );
  let shared = 0;
  for (const letter of new Set([...ourLetters.keys(), ...mainLetters.keys()])) {
    const reads = ourLetters.get(letter) ?? 0;
    const [base, bar] = [mainLetters.get(letter) ?? 0, tracedLetters.get(letter) ?? 0];
    shared += Math.min(reads, base);
    if (reads < base && reads < bar) {
      problems.push(`${letter} reads ${reads} by text, the trace ${bar}, main ${base}`);
    }
  }
  let row = new Array<number>(mainText.length + 1).fill(0);
  for (const letter of ourText) {
    const next = [0];
    for (const [j, each] of mainText.entries()) {
      next.push(each === letter ? row[j] + 1 : Math.max(row[j + 1], next[j]));
    }
    row = next;
  }
  if (row[mainText.length] < shared) {
    problems.push("the letters main keeps stand in another order by text");
  }
  expect(problems, `head ${head.join(", ")}; main ${main.join(", ")}`).toEqual([]);
}

/** Bob's two deletes in the `azb` item, and what each leaves. */
const AZB_REMOVALS: readonly (readonly [
  string,
  (view: EditorView, unitId: string) => void,
  Held,
])[] = [
  ["z", deletesTheZ, { text: "ab" }],
  ["item", deletesTheItem, { gone: "azb" }],
];

describe("the page's own deletes", () => {
  for (const delivery of DELIVERIES) {
    const [relay, via] = relayAndVia(delivery);
    for (const order of ORDERS) {
      const which = order === "the typing first" ? "the delete" : "the Tab";
      for (const [what, remove, held] of AZB_REMOVALS) {
        test(`Bob's deleted ${what} stays deleted, ${which} first, through ${delivery}`, async () => {
          await withRoom(AZB_LIST, { relay }, async (room) => {
            const unitId = await deleteBesideATab(room, remove, "azb", relay, via, order);
            expectHeld(room, unitId, held);
          });
        });
      }
    }
  }
});

describe("the carry's own deletes do not enter the log, and an entry they explain follows the copy", () => {
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    test(`a character the carry deletes in the copy, through ${delivery}`, async () => {
      setSystemTime(new Date("2026-12-10T10:00:00Z"));
      await withRoom(AZB_LIST, { relay }, async (room) => {
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "azb");
        if (delivery === "a reconnect") room.disconnect(bob);
        const log = structuralCarryOf(bob.view)?.log;
        if (log === undefined) throw new Error("the editor installed no structural carry");
        deletesTheZ(bob.view, unitId);
        const [logged] = log.characters(unitId);
        expect(log.characters(unitId)).toHaveLength(1);
        setSystemTime(new Date("2026-12-10T10:00:10Z"));
        alicePresses("Tab")(room, unitId);
        room.sync();
        if (delivery === "a reconnect") room.reconnect(bob);
        await room.settle();
        expect(textOf(elementById(bob.doc, unitId))).toBe("ab");
        const item = elementById(bob.doc, unitId)._item;
        const [a] = liveCharacterIds(bob.doc, unitId, "a");
        const [b] = liveCharacterIds(bob.doc, unitId, "b");
        if (a === undefined || b === undefined || item === null) throw new Error("no copy to read");
        const { client, clock } = item.id;
        // The copy writes azb as one run, so its z, which the carry deleted, follows its a.
        const z = { client: a.client, clock: a.clock + 1 };
        expect(Y.getItem(bob.doc.store, Y.createID(z.client, z.clock)).deleted).toBe(true);
        expect(log.characters(unitId)).toEqual([
          { ...logged, after: b, before: a, id: z, unit: { client, clock } },
        ]);
        expect(log.size).toBe(1);
      });
    });

    test(`a copy of an item the carry deletes, through ${delivery}`, async () => {
      setSystemTime(new Date("2026-12-10T10:00:00Z"));
      await withRoom(AZB_LIST, { relay }, async (room) => {
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "azb");
        if (delivery === "a reconnect") room.disconnect(bob);
        const itemId = itemOf(bob.view.state.doc, unitId).node.attrs.blockId as string;
        const log = structuralCarryOf(bob.view)?.log;
        if (log === undefined) throw new Error("the editor installed no structural carry");
        deletesTheItem(bob.view, unitId);
        const logged = log.element(itemId);
        expect(logged?.at).toBe(Date.parse("2026-12-10T10:00:00Z"));
        setSystemTime(new Date("2026-12-10T10:00:10Z"));
        alicePresses("Tab")(room, unitId);
        room.sync();
        if (delivery === "a reconnect") room.reconnect(bob);
        await room.settle();
        expect(findElement(bob.doc, unitId)).toBeUndefined();
        expect(log.element(itemId)).toEqual(logged);
        expect(log.size).toBe(1);
      });
    });
  }
});

/**
 * Alice's editor makes its first list a bullet list again: the list, and each item's `listType`
 * and label, as a bullet list's.
 */
function aliceUnnumbersTheList(room: Room): void {
  const { view } = room.alice;
  const list = view.state.doc.child(0);
  const { tr } = view.state;
  tr.setNodeMarkup(0, view.state.schema.nodes.bullet_list, list.attrs);
  let pos = 1;
  list.forEach((item) => {
    tr.setNodeMarkup(pos, undefined, { ...item.attrs, label: "•", listType: "bullet" });
    pos += item.nodeSize;
  });
  view.dispatch(tr);
  expect(view.state.doc.child(0).type.name).toBe("bullet_list");
}

/** Two writes of Alice's that each replace the item, the second from the view the first left. */
const SECOND_REPLACEMENTS: readonly (readonly [string, Replace, Replace])[] = [
  ["Alice Tabs, then Shift-Tabs", alicePresses("Tab"), alicePresses("Shift-Tab")],
  [
    "Alice's list-order plugin numbers the list, then Alice makes it a bullet list again",
    (room) => aliceNumbersTheList(room),
    (room) => aliceUnnumbersTheList(room),
  ],
];

describe("a deliberate delete holds through a second stale replacement of the copy the carry deleted in", () => {
  for (const [name, first, second] of SECOND_REPLACEMENTS) {
    for (const relay of ["sender", "room"] as const) {
      test(`${name} from a view that missed both Bob's delete and the carry's, through the ${relay} relay`, async () => {
        await withRoom(AZB_LIST, { relay }, async (room) => {
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "azb");
          deletesTheZ(bob.view, unitId);
          first(room, unitId);
          room.send(alice);
          await endOfTask();
          expect(textOf(elementById(bob.doc, unitId))).toBe("ab");
          second(room, unitId);
          room.send(alice);
          await endOfTask();
          expect(textOf(elementById(bob.doc, unitId))).toBe("ab");
          await room.settle();
          expectHeld(room, unitId, { text: "ab" });
        });
      });
    }
  }
});

describe("a deliberate delete holds through two stale replacements whose frames arrive together", () => {
  for (const [name, first, second] of SECOND_REPLACEMENTS) {
    for (const delivery of DELIVERIES) {
      const [relay, via] = relayAndVia(delivery);
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "the delete" : "the replacements";
        for (const [what, remove, held] of AZB_REMOVALS) {
          test(`${name}: Bob's deleted ${what} stays deleted, ${which} first, through ${delivery}`, async () => {
            await withRoom(AZB_LIST, { relay }, async (room) => {
              const unitId = await deleteBesideATab(room, remove, "azb", relay, via, order, [
                first,
                second,
              ]);
              expectHeld(room, unitId, held);
            });
          });
        }
      }
    }
  }
});

/**
 * Runs `steps` in a room where Bob builds `markdown` progressively and his build is held after
 * its first batch; then Bob's frames go, his build adopts the document, and `held` must stand.
 */
async function whileBobsBuildIsHeld(
  markdown: string,
  relay: Relay,
  steps: (room: Room) => Promise<string>,
  held: Held
): Promise<void> {
  const build = heldBuild();
  await withRoom(
    markdown,
    { bob: { betweenBatches: build.betweenBatches }, relay },
    async (room) => {
      await endOfTask();
      expect(room.bob.handle).toBeUndefined();
      const unitId = await steps(room);
      room.send(room.bob);
      await room.settle();
      build.release();
      await room.bob.bound;
      await room.settle();
      expectHeld(room, unitId, held);
    }
  );
}

describe("a deliberate delete holds through two stale replacements while the page's build is held", () => {
  for (const [name, first, second] of SECOND_REPLACEMENTS) {
    for (const relay of ["sender", "room"] as const) {
      for (const [what, remove, held] of AZB_REMOVALS) {
        test(`${name}, each in a task of its own: Bob's deleted ${what} stays deleted, through the ${relay} relay`, async () => {
          await whileBobsBuildIsHeld(
            LONG_AZB,
            relay,
            async (room) => {
              const unitId = textblockId(room.bob.view.state.doc, "azb");
              remove(room.bob.view, unitId);
              first(room, unitId);
              room.send(room.alice);
              await endOfTask();
              second(room, unitId);
              room.send(room.alice);
              await endOfTask();
              return unitId;
            },
            held
          );
        });
      }
      test(`${name}, each in a task of its own: Bob types q beside the z the carry has not deleted yet, through the ${relay} relay`, async () => {
        await whileBobsBuildIsHeld(
          LONG_AZB,
          relay,
          async (room) => {
            const { alice, bob } = room;
            const unitId = textblockId(bob.view.state.doc, "azb");
            deletesTheZ(bob.view, unitId);
            first(room, unitId);
            room.send(alice);
            await endOfTask();
            expect(textOf(elementById(bob.doc, unitId))).toBe("azb");
            caretAt(bob.view, positionIn(bob.view.state.doc, unitId, 1));
            typeText(bob.view, "q");
            expect(textOf(elementById(bob.doc, unitId))).toBe("aqzb");
            second(room, unitId);
            room.send(alice);
            await endOfTask();
            return unitId;
          },
          { text: "aqb" }
        );
      });
    }
  }
});

/** Bob deletes the a, then the y, then the z of the textblock reading `xyazw`, leaving `xw`. */
function deletesAYZ(view: EditorView, unitId: string): void {
  deletesAt(view, unitId, 2);
  deletesAt(view, unitId, 1);
  deletesAt(view, unitId, 1);
}

/**
 * Alice's outliner move of the item holding the unit one place up, as a cut and then a paste
 * before the item that stood above it, each a transaction of its own.
 */
function aliceMovesUpInTwo(): readonly Replace[] {
  let cut: { node: Node; destination: number } | undefined;
  return [
    (room, unitId) => {
      const { view } = room.alice;
      const { node, pos } = itemOf(view.state.doc, unitId);
      const above = view.state.doc.resolve(pos).nodeBefore;
      if (above === null) throw new Error("no item stands above the unit's");
      cut = { destination: pos - above.nodeSize, node };
      view.dispatch(view.state.tr.delete(pos, pos + node.nodeSize));
    },
    (room) => {
      if (cut === undefined) throw new Error("Alice cut nothing");
      const { view } = room.alice;
      view.dispatch(view.state.tr.insert(cut.destination, cut.node));
    },
  ];
}

describe("a deleted character whose logged neighbours both left the unit stays deleted", () => {
  for (const delivery of DELIVERIES) {
    const [relay, via] = relayAndVia(delivery);
    for (const order of ORDERS) {
      const which = order === "the typing first" ? "the deletes" : "Alice's writes";
      test(`in xyazw Bob deletes a, then y, then z, beside a stale Tab, ${which} first, through ${delivery}: xw`, async () => {
        await withRoom("- first\n- xyazw\n- last\n", { relay }, async (room) => {
          const unitId = await deleteBesideATab(room, deletesAYZ, "xyazw", relay, via, order);
          expectHeld(room, unitId, { text: "xw" });
        });
      });
      test(`in xyazw Bob deletes a, then y, then z, beside a stale move of the item up as a cut and a paste, ${which} first, through ${delivery}: xw`, async () => {
        await withRoom("- A\n- B\n- xyazw\n", { relay }, async (room) => {
          const unitId = await deleteBesideATab(
            room,
            deletesAYZ,
            "xyazw",
            relay,
            via,
            order,
            aliceMovesUpInTwo()
          );
          expectHeld(room, unitId, { text: "xw" });
          for (const page of room.pages) {
            const items = page.view.state.doc.child(0).children.map((item) => item.textContent);
            expect(items).toEqual(["A", "xw", "B"]);
          }
        });
      });
    }
  }
  const LONG_YZAZW = `- first\n- yzazw\n- last\n\n${PARAGRAPHS}\n`;
  for (const relay of ["sender", "room"] as const) {
    test(`in yzazw Bob deletes both z's, Alice's Tab arrives while his build is held, Bob deletes a beside the z's the carry has not deleted yet, then Alice's Shift-Tab arrives, through the ${relay} relay: yw`, async () => {
      await whileBobsBuildIsHeld(
        LONG_YZAZW,
        relay,
        async (room) => {
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "yzazw");
          deletesAt(bob.view, unitId, 1);
          deletesAt(bob.view, unitId, 2);
          alicePresses("Tab")(room, unitId);
          room.send(alice);
          await endOfTask();
          expect(textOf(elementById(bob.doc, unitId))).toBe("yzazw");
          deletesAt(bob.view, unitId, 2);
          expect(textOf(elementById(bob.doc, unitId))).toBe("yzzw");
          alicePresses("Shift-Tab")(room, unitId);
          room.send(alice);
          await endOfTask();
          return unitId;
        },
        { text: "yw" }
      );
    });
  }
});

/** Bob deletes the characters or inline nodes at `offsets` of the unit, in turn. */
function deletesInTurn(...offsets: readonly number[]) {
  return (view: EditorView, unitId: string): void => {
    for (const offset of offsets) deletesAt(view, unitId, offset);
  };
}

describe("a hard break Bob deletes comes back beside a stale replacement, as at main, while the character he deletes beside it stays deleted and Alice's typing stays", () => {
  /** Alice, unseen, Tabs the item and types c at its end. */
  const tabAndTypeC: Replace = (room, unitId) => {
    alicePresses("Tab")(room, unitId);
    caretAt(room.alice.view, positionIn(room.alice.view.state.doc, unitId));
    typeText(room.alice.view, "c");
  };
  /**
   * Bob's deletes in `ab<hard break>cd`, by offset in turn, what Bob then reads, and what every
   * surface reads at the end.
   */
  const SEQUENCES: readonly (readonly [string, readonly number[], string, string])[] = [
    ["c", [3], "ab<hardbreak>d", "ab<hardbreak>dc"],
    ["c, then the break, which merges the texts", [3, 2], "abd", "ab<hardbreak>dc"],
    ["the break, which merges the texts, then c", [2, 2], "abd", "ab<hardbreak>dc"],
    ["d, then the break, which merges the texts", [4, 2], "abc", "ab<hardbreak>cc"],
    ["b, then the break, which merges the texts", [1, 1], "acd", "a<hardbreak>cdc"],
  ];
  for (const [deletes, offsets, read, text] of SEQUENCES) {
    for (const relay of ["sender", "room"] as const) {
      for (const via of VIAS) {
        for (const order of ORDERS) {
          const which = order === "the typing first" ? "Bob's deletes" : "Alice's writes";
          test(`in ab<hard break>cd Bob deletes ${deletes}; Alice, stale, Tabs and types c at the end; ${which} first, through the ${relay} relay, ${via}: ${text}`, async () => {
            await withRoom("- first\n- ab\\\n  cd\n- last\n", { relay }, async (room) => {
              const remove = (view: EditorView, unitId: string): void => {
                deletesInTurn(...offsets)(view, unitId);
                expect(textOf(elementById(room.bob.doc, unitId))).toBe(read);
              };
              const unitId = await deleteBesideATab(room, remove, "ab\ncd", relay, via, order, [
                tabAndTypeC,
              ]);
              expectHeld(room, unitId, { text });
            });
          });
        }
      }
    }
  }
});

describe("the characters Bob deletes until a text beside an inline node is empty stay deleted beside a stale Tab", () => {
  const SEEDS: readonly (readonly [string, string, string, string])[] = [
    ["a hard break", "- first\n- ab\\\n  xyz\n- last\n", "ab\nxyz", "ab<hardbreak>"],
    ["an image", "- first\n- ab![i](https://example.com/i.png)xyz\n- last\n", "abxyz", "ab<image>"],
  ];
  for (const [node, markdown, unitText, text] of SEEDS) {
    for (const delivery of DELIVERIES) {
      const [relay, via] = relayAndVia(delivery);
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "the deletes" : "the Tab";
        test(`after ${node}, Bob deletes y, x and z of xyz, ${which} first, through ${delivery}: ${text}`, async () => {
          await withRoom(markdown, { relay }, async (room) => {
            const unitId = await deleteBesideATab(
              room,
              deletesInTurn(4, 3, 3),
              unitText,
              relay,
              via,
              order
            );
            expectHeld(room, unitId, { text });
          });
        });
      }
    }
  }
});

describe("Bob's deleted character stays deleted where he then puts a hard break inside its word, and Alice's typing stays", () => {
  /** Bob deletes the x of `abcxd`, then puts a hard break after b, which writes c and d again. */
  const deletesXAndBreaks = (view: EditorView, unitId: string): void => {
    deletesAt(view, unitId, 3);
    caretAt(view, positionIn(view.state.doc, unitId, 2));
    view.dispatch(view.state.tr.replaceSelectionWith(view.state.schema.nodes.hardbreak.create()));
  };
  const aliceTypesX: Replace = (room, unitId) => {
    caretAt(room.alice.view, positionIn(room.alice.view.state.doc, unitId, 2));
    typeText(room.alice.view, "x");
  };
  const ALICES: readonly (readonly [string, readonly Replace[]])[] = [
    ["types x after b, then Tabs", [aliceTypesX, alicePresses("Tab")]],
    ["Tabs, then types x after b", [alicePresses("Tab"), aliceTypesX]],
  ];
  for (const [alices, writes] of ALICES) {
    for (const relay of ["sender", "room"] as const) {
      for (const via of VIAS) {
        for (const order of ORDERS) {
          const which = order === "the typing first" ? "Bob's edits" : "Alice's writes";
          // Bob's break is lost: the alignment matches his rewritten c and d to Alice's copies,
          // which she never saw (d-boundary's fourth case).
          test(`in abcxd Alice, stale, ${alices}; ${which} first, through the ${relay} relay, ${via}: abxcd`, async () => {
            await withRoom("- first\n- abcxd\n- last\n", { relay }, async (room) => {
              const unitId = await deleteBesideATab(
                room,
                deletesXAndBreaks,
                "abcxd",
                relay,
                via,
                order,
                writes
              );
              expectHeld(room, unitId, { text: "abxcd" });
            });
          });
        }
      }
    }
  }
});

describe("a neighbour of Bob's deleted character that a later edit deletes or types over hands over its place", () => {
  /** Alice deletes the character at `index` of the unit in her stale view. */
  const aliceDeletesAt =
    (index: number): Replace =>
    (room, unitId) =>
      deletesAt(room.alice.view, unitId, index);
  for (const relay of ["sender", "room"] as const) {
    for (const via of VIAS) {
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "Bob's delete" : "Alice's writes";
        test(`in xyazw Bob deletes a; Alice, stale, deletes y and z, then Tabs; ${which} first, through the ${relay} relay, ${via}: xw`, async () => {
          await withRoom("- first\n- xyazw\n- last\n", { relay }, async (room) => {
            const unitId = await deleteBesideATab(
              room,
              deletesInTurn(2),
              "xyazw",
              relay,
              via,
              order,
              [aliceDeletesAt(1), aliceDeletesAt(2), alicePresses("Tab")]
            );
            expectHeld(room, unitId, { text: "xw" });
          });
        });
      }
    }
    for (const delivery of DELIVERIES) {
      const [through, via] = relayAndVia(delivery);
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "Bob's edits" : "Alice's Tab";
        test(`in xyazw Bob deletes a, then types q over y, beside a stale Tab, ${which} first, through ${delivery}: xqzw`, async () => {
          await withRoom("- first\n- xyazw\n- last\n", { relay: through }, async (room) => {
            const typesQOverY = (view: EditorView, unitId: string): void => {
              deletesAt(view, unitId, 2);
              writesOver(view, unitId, "q", 1, 2);
            };
            const unitId = await deleteBesideATab(room, typesQOverY, "xyazw", through, via, order);
            expectHeld(room, unitId, { text: "xqzw" });
          });
        });
      }
    }
  }
  for (const delivery of DELIVERIES) {
    const [relay, via] = relayAndVia(delivery);
    test(`in xyazw Bob deletes a, then y, then undoes the y, beside a stale Tab, through ${delivery}: the a comes back, as at main`, async () => {
      await withRoom("- first\n- xyazw\n- last\n", { relay, undo: "local" }, async (room) => {
        const undoesTheY = (view: EditorView, unitId: string): void => {
          deletesAt(view, unitId, 2);
          view.dispatch(closeHistory(view.state.tr));
          deletesAt(view, unitId, 1);
          expect(pressKey(view, "Mod-z").defaultPrevented).toBe(true);
          expect(textOf(elementById(room.bob.doc, unitId))).toBe("xyzw");
        };
        const unitId = await deleteBesideATab(
          room,
          undoesTheY,
          "xyazw",
          relay,
          via,
          "the typing first"
        );
        expectHeld(room, unitId, { text: "xyazw" });
      });
    });
  }
  // The second edit deletes the break and y, a's neighbours, and merges the texts, writing z and
  // w again after x: y hands a over to the z written again, beside which it stays deleted. Handed
  // past z and w to the unit's end, a's place would be uncertain and a would come back.
  for (const relay of ["sender", "room"] as const) {
    for (const via of VIAS) {
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "Bob's deletes" : "Alice's Tab";
        test(`in x<hard break>ayzw Bob deletes a, then the break and y in one edit; Alice, stale, Tabs; ${which} first, through the ${relay} relay, ${via}: x<hardbreak>zw`, async () => {
          await withRoom("- first\n- x\\\n  ayzw\n- last\n", { relay }, async (room) => {
            const remove = (view: EditorView, unitId: string): void => {
              deletesAt(view, unitId, 2);
              const from = positionIn(view.state.doc, unitId, 1);
              view.dispatch(view.state.tr.delete(from, from + 2));
              expect(textOf(elementById(room.bob.doc, unitId))).toBe("xzw");
            };
            const unitId = await deleteBesideATab(room, remove, "x\nayzw", relay, via, order);
            expectHeld(room, unitId, { text: "x<hardbreak>zw" });
          });
        });
      }
    }
  }
  // The second edit deletes the break and the d after it and writes the rest of the text again
  // after c, Bob's own d among it in his look: that d pairs with Bob's d written again, the seed's
  // d is logged, and e hands its place over to his d written again. Paired by content alone, the
  // seed's d took his d written again, his kept d was logged in its place, and e came back.
  for (const relay of ["sender", "room"] as const) {
    for (const via of VIAS) {
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "Bob's deletes" : "Alice's Tab";
        test(`in c<hard break>de Bob types d at the end, which every page has, then deletes e, then the break and the d after it in one edit; Alice, stale, Tabs; ${which} first, through the ${relay} relay, ${via}: c<hardbreak>d, his d`, async () => {
          await withRoom("- first\n- c\\\n  de\n- last\n", { relay }, async (room) => {
            const { bob } = room;
            typesAs(bob.view, textblockId(bob.view.state.doc, "c\nde"), 4, "d", "human:bob");
            room.sync();
            await room.settle();
            const remove = (view: EditorView, unitId: string): void => {
              deletesAt(view, unitId, 3);
              const from = positionIn(view.state.doc, unitId, 1);
              view.dispatch(view.state.tr.delete(from, from + 2));
              expect(textOf(elementById(room.bob.doc, unitId))).toBe("cd");
            };
            const unitId = await deleteBesideATab(room, remove, "c\nded", relay, via, order);
            expectHeld(room, unitId, { text: "c<hardbreak>d" });
            for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
              const ds = liveTokens(doc, unitId).filter(({ letter }) => letter === "d");
              expect(ds.map(({ look }) => describeLook(look))).toEqual(["d (by human:bob)"]);
            }
          });
        });
      }
    }
  }
});

/** Alice types `text` at `offset` of the unit in her stale view. */
const aliceTypes =
  (offset: number, text: string): Replace =>
  (room, unitId) => {
    const { view } = room.alice;
    caretAt(view, positionIn(view.state.doc, unitId, offset));
    typeText(view, text);
  };

/**
 * Alice, unseen, writes each of `alice` (a Tab by default) into the item reading `unitText`; Bob
 * deletes the character at `offset` and the room takes his delete; Carol, who saw it, edits with
 * `edit`; her writes, then Alice's as one frame, reach Bob as `via` says; the room then settles.
 */
async function carolEditsBesideATab(
  room: Room,
  unitText: string,
  offset: number,
  edit: (view: EditorView, unitId: string) => void,
  via: Via,
  alice: readonly Replace[] = [alicePresses("Tab")]
): Promise<string> {
  const { bob, carol } = room;
  if (carol === undefined) throw new Error("the room has no third page");
  const unitId = textblockId(bob.view.state.doc, unitText);
  for (const write of alice) write(room, unitId);
  deletesAt(bob.view, unitId, offset);
  room.send(bob);
  if (via === "a reconnect") room.disconnect(bob);
  edit(carol.view, unitId);
  if (via === "a reconnect") {
    room.sync();
    room.reconnect(bob);
  } else {
    room.send(carol, via === "one merged frame");
    room.send(room.alice, true);
  }
  await room.settle();
  return unitId;
}

describe("a neighbour of Bob's deleted character that another writer deletes, types over or writes again hands over its place", () => {
  /**
   * Each row: what Carol does, the seed, the unit's text, the offset of Bob's delete, Carol's
   * edit, what every surface reads for each way Carol's writes reach Bob (none for a way the row
   * leaves out), and Alice's writes.
   */
  const ROWS: readonly (readonly [
    string,
    string,
    string,
    number,
    (view: EditorView, unitId: string) => void,
    (via: Via) => string | undefined,
    (readonly Replace[])?,
  ])[] = [
    [
      "Carol deletes y and z",
      "- first\n- xyazw\n- last\n",
      "xyazw",
      2,
      deletesInTurn(1, 1),
      () => "xw",
    ],
    [
      "Carol types Q over y",
      "- first\n- xyazw\n- last\n",
      "xyazw",
      2,
      (view, unitId) => writesOver(view, unitId, "Q", 1, 2),
      () => "xQzw",
    ],
    // The break's delete merges the texts and writes y, z and w again, which the pairing pairs.
    [
      "Carol deletes the break before y",
      "- first\n- x\\\n  yazw\n- last\n",
      "x\nyazw",
      3,
      deletesInTurn(1),
      () => "x<hardbreak>yzw",
    ],
    // In one frame of Carol's, the merge writes p again between x and q, and q goes: a's place
    // beside the copy of p is unknown, so its entry retires and a comes back, as at main, and the
    // a Alice typed after x stays. Placed after x, it would delete her a. A reconnect is left out:
    // Alice's writes then arrive in the same transaction, which the page plans from the
    // neighbours a had before it, and Carol's page carries the z her merge wrote again by an
    // alignment its client ids decide (the generated test's case c).
    [
      "Carol deletes the break before p, then q",
      "- first\n- x\\\n  pqaz\n- last\n",
      "x\npqaz",
      4,
      deletesInTurn(1, 2),
      (via) =>
        via === "a reconnect"
          ? undefined
          : via === "one merged frame"
            ? "xa<hardbreak>paz"
            : "xa<hardbreak>pz",
      [aliceTypes(1, "a"), alicePresses("Tab")],
    ],
  ];
  for (const [edit, markdown, unitText, offset, carols, read, alice] of ROWS) {
    for (const relay of ["sender", "room"] as const) {
      for (const via of VIAS) {
        const text = read(via);
        if (text === undefined) continue;
        test(`in ${unitText.replace("\n", "<hard break>")} Bob deletes the character at ${offset}; ${edit}; then Alice's stale writes arrive, through the ${relay} relay, ${via}: ${text}`, async () => {
          await withRoom(markdown, { carol: true, relay }, async (room) => {
            const unitId = await carolEditsBesideATab(room, unitText, offset, carols, via, alice);
            expectHeld(room, unitId, { text });
          });
        });
      }
    }
  }
});

/** Bob's edits, at offsets in turn: a number deletes, `break` inserts a hard break there. */
function bobEdits(...edits: readonly (number | readonly ["break", number])[]) {
  return (view: EditorView, unitId: string): void => {
    for (const edit of edits) {
      if (typeof edit === "number") {
        deletesAt(view, unitId, edit);
        continue;
      }
      const at = positionIn(view.state.doc, unitId, edit[1]);
      view.dispatch(view.state.tr.insert(at, view.state.schema.nodes.hardbreak.create()));
    }
  };
}

describe("a letter Bob deleted stays deleted where another writer types at its place in a frame of its own", () => {
  const ROWS: readonly (readonly [
    string,
    string,
    (view: EditorView, unitId: string) => void,
    Replace,
    string | readonly string[],
  ])[] = [
    // Alice's Z names Bob's deleted j as the item to its right, so it stands before it.
    [
      "Bob deletes j; Alice types Z between h and j",
      "bcdfghj",
      bobEdits(6),
      aliceTypes(6, "Z"),
      "bcdfghZ",
    ],
    // Her Z names the deleted b and c as the items to its left and right.
    [
      "Bob deletes b, f, then c; Alice types Z between b and c",
      "bcdf",
      bobEdits(0, 2, 0),
      aliceTypes(1, "Z"),
      "Zd",
    ],
    // Bob's break writes d and f again after it, while Alice's Z, between the old d and f,
    // stands before the break in Bob's document. v34's family of a letter written again: Bob
    // deleted d after his break wrote it again, and Alice's Z stands beside it, so it may come back.
    [
      "Bob puts a hard break after c and deletes d; Alice types Z between d and f",
      "bcdf",
      bobEdits(["break", 2], 3),
      aliceTypes(3, "Z"),
      ["bcZf", "bcdZf"],
    ],
  ];
  for (const [edits, unitText, remove, typing, text] of ROWS) {
    for (const relay of ["sender", "room"] as const) {
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "Bob's edits" : "Alice's writes";
        test(`in ${unitText} ${edits}, then Tabs; ${which} first, through the ${relay} relay, separate frames: ${typeof text === "string" ? text : text.join(" or ")}`, async () => {
          await withRoom(listSeed(unitText, { last: true }), { relay }, async (room) => {
            const unitId = await deleteBesideATab(
              room,
              remove,
              unitText,
              relay,
              "separate frames",
              order,
              [typing, alicePresses("Tab")]
            );
            expectHeld(room, unitId, { text });
          });
        });
      }
    }
  }
  // Carol, who has not seen Bob's delete, types Z before his deleted j, and Alice, who has her Z
  // but not Bob's delete, Tabs. Carol's Z, matched in Alice's copy, names j as the item to its
  // right, so j's place is after it.
  for (const relay of ["sender", "room"] as const) {
    test(`in bcdfghj Bob deletes j; Carol, who has not seen it, types Z between h and j; Alice, who has her Z, Tabs, through the ${relay} relay: bcdfghZ`, async () => {
      await withRoom("- first\n- bcdfghj\n- last\n", { carol: true, relay }, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no third page");
        const unitId = textblockId(bob.view.state.doc, "bcdfghj");
        deletesAt(bob.view, unitId, 6);
        caretAt(carol.view, positionIn(carol.view.state.doc, unitId, 6));
        typeText(carol.view, "Z");
        room.send(carol);
        alicePresses("Tab")(room, unitId);
        room.send(alice);
        room.send(bob);
        await room.settle();
        expectHeld(room, unitId, { text: "bcdfghZ" });
      });
    });
  }
});

describe("a hard break Bob inserted is carried where Alice's copy holds collected format items, and where her own came in collected his deletes come back, as at main", () => {
  // Alice's emphasized letter makes her copy write format items that the same transaction
  // collects; each reaches Bob's page as a tombstone, which matches any character but held no
  // inline node, so his break stays unmatched and is carried. Where her typing after the Tab
  // reaches him in the frame of her copy and her own format items come in collected, through the
  // room relay in one merged frame or on a reconnect, nothing readable tells the looks her copy
  // wrote, so his deletes of a, e and d come back, as at main, beside his carried break.
  for (const relay of ["sender", "room"] as const) {
    for (const via of VIAS) {
      const collected = via === "a reconnect" || (relay === "room" && via === "one merged frame");
      const text = collected ? "<hardbreak>aaceda" : "<hardbreak>aca";
      for (const order of ORDERS) {
        test(`in aed Bob puts a hard break at the start and deletes a, e and d; Alice types an emphasized c after a and a at the start, Tabs and types a at the end, ${order}, through the ${relay} relay, ${via}: ${text}`, async () => {
          await withRoom(
            "- first\n- aed\n- last\n",
            { author: SEED_AUTHOR, relay },
            async (room) => {
              const unitId = await deleteBesideATab(
                room,
                bobEdits(["break", 0], 1, 1, 1),
                "aed",
                relay,
                via,
                order,
                [
                  (inner, unit) =>
                    typesAs(inner.alice.view, unit, 1, "c", "human:alice", "emphasis"),
                  (inner, unit) => typesAs(inner.alice.view, unit, 0, "a", "human:alice"),
                  alicePresses("Tab"),
                  (inner, unit) => typesAs(inner.alice.view, unit, 5, "a", "human:alice"),
                ]
              );
              expectHeld(room, unitId, { text });
            }
          );
        });
      }
    }
  }
  // Ordinary typing reaches it too: Alice types a letter before her Tab and one after it, so her
  // own format items for the first come in collected with the copy, the look rule refuses Bob's
  // delete of z, and z comes back, as at main. Her frames one at a time bring those items
  // readable, and his delete stays.
  for (const order of ORDERS) {
    for (const via of ["one merged frame", "separate frames"] as const) {
      const merged = via === "one merged frame";
      const text = merged ? "xdyawzv" : "xdyawv";
      test(`in xdyaz Bob deletes z; Alice types w after a, Tabs and types v at the end, ${order}, through the room relay, ${via}${merged ? "" : " (a control)"}: ${text}${merged ? ", his z back, as at main" : ""}`, async () => {
        await withRoom(
          "- first\n- xdyaz\n- last\n",
          { author: SEED_AUTHOR, clients: CAROL_ALICE_BOB, relay: "room" },
          async (room) => {
            const unitId = await deleteBesideATab(room, bobEdits(4), "xdyaz", "room", via, order, [
              (inner, unit) => typesAs(inner.alice.view, unit, 4, "w", "human:alice"),
              alicePresses("Tab"),
              (inner, unit) => typesAs(inner.alice.view, unit, 6, "v", "human:alice"),
            ]);
            expectHeld(room, unitId, { text });
          }
        );
      });
    }
  }
});

describe("a letter Bob deleted beside tokens no alignment pairs stays deleted", () => {
  const SEED = "by human:seed";
  const BREAK = '<hardbreak[["isInline",false]]>';
  const ROWS: readonly (readonly [
    string,
    string,
    (view: EditorView, unitId: string) => void,
    readonly Replace[],
    string,
    readonly string[],
  ])[] = [
    // The break Bob wrote where a stood is a child of the unit after the text that holds a, and
    // its origins name that text: it stands after a for certain. The break, which wrote b again
    // after it, goes, as in bcdf above.
    [
      "Bob deletes a and puts a hard break where it stood; Alice Tabs",
      "cab",
      bobEdits(1, ["break", 1]),
      [alicePresses("Tab")],
      "cb",
      [`c (${SEED})`, `b (${SEED})`],
    ],
    // Bob deleted every letter, so his break alone stands between their neighbours, the unit's
    // start and end; nothing in Alice's copy pairs with it, so every place between them names the
    // same letters of her copy.
    [
      "Bob deletes a and b and puts a hard break; Alice Tabs",
      "ab",
      bobEdits(0, 0, ["break", 0]),
      [alicePresses("Tab")],
      "<hardbreak>",
      [BREAK],
    ],
    // Alice's strong b is set by place on her copy of the first b, and the item she typed stands
    // after the run: Bob's plain b pairs with a plain b of her copy, so the b he deleted after the
    // break has one counterpart.
    [
      "Bob puts a hard break after the b's and deletes b and a after it; Alice types a strong b after a and moves the item up",
      "abbbba",
      bobEdits(["break", 4], 5, 5),
      [
        (room, unitId) => typesAs(room.alice.view, unitId, 1, "b", "human:alice", "strong"),
        ...aliceMovesUpInTwo(),
      ],
      "abbbb<hardbreak>",
      [
        `a (${SEED})`,
        "b (by human:alice, strong)",
        `b (${SEED})`,
        `b (${SEED})`,
        `b (${SEED})`,
        BREAK,
      ],
    ],
    // Alice's c and b stand between the neighbours of the d and c Bob deleted, and her copy pairs
    // with them, so only the deleted items' places can place those: the break Bob wrote stands in
    // a later child of the unit, whose origins name the text that holds them. The break goes.
    [
      "Bob deletes d and c and puts a hard break where they stood; Alice types a strong c after b and a b at the end, and moves the item up",
      "bdcb",
      bobEdits(1, 1, ["break", 1]),
      [
        (room, unitId) => typesAs(room.alice.view, unitId, 1, "c", "human:alice", "strong"),
        (room, unitId) => typesAs(room.alice.view, unitId, 5, "b", "human:alice"),
        ...aliceMovesUpInTwo(),
      ],
      "bcbb",
      [`b (${SEED})`, "c (by human:alice, strong)", `b (${SEED})`, "b (by human:alice)"],
    ],
    // Deleting the hard break merges the two texts, and y-prosemirror writes d again after c in
    // the same transaction: the c Bob deleted beside it keeps the d written again as its
    // neighbour, which places it before d.
    [
      "Bob deletes the last c, puts a hard break at the start, then deletes the break and the first c in one edit; Alice types c at the start and Tabs",
      "cdc",
      (view, unitId) => {
        bobEdits(2, ["break", 0])(view, unitId);
        const from = positionIn(view.state.doc, unitId, 0);
        view.dispatch(view.state.tr.delete(from, from + 2));
      },
      [
        (room, unitId) => typesAs(room.alice.view, unitId, 0, "c", "human:alice"),
        alicePresses("Tab"),
      ],
      "cd",
      ["c (by human:alice)", `d (${SEED})`],
    ],
  ];
  for (const [edits, unitText, remove, replaces, text, looks] of ROWS) {
    for (const relay of ["sender", "room"] as const) {
      for (const via of VIAS) {
        for (const order of ORDERS) {
          test(`in ${unitText} ${edits}; ${order}, through the ${relay} relay, ${via}: ${text}`, async () => {
            const options = { author: SEED_AUTHOR, relay };
            await withRoom(listSeed(unitText, { last: true }), options, async (room) => {
              const unitId = await deleteBesideATab(
                room,
                remove,
                unitText,
                relay,
                via,
                order,
                replaces
              );
              expectHeld(room, unitId, { text });
              for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
                expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
                  ...looks,
                ]);
              }
            });
          });
        }
      }
    }
  }
});

describe("a letter Bob deleted at a text's start stays deleted where letters typed there name its format item", () => {
  // The seed's text names its author, so its text starts with a format item, and both Bob's c and
  // Alice's x, typed at the start, are written before that item: each names it as its right
  // origin, and the a Bob deleted stands after it. Alice's x reaches Bob before her Tab, and her
  // copy holds it, so only the origins place a.
  for (const relay of ["sender", "room"] as const) {
    for (const order of ORDERS) {
      test(`in adc Bob deletes a and types c at the start; Alice types x at the start and Tabs; ${order}, through the ${relay} relay, separate frames: x, Bob's c, d, c`, async () => {
        const options = {
          author: SEED_AUTHOR,
          clients: CAROL_ALICE_BOB,
          relay,
        };
        await withRoom("- first\n- adc\n- last\n", options, async (room) => {
          const unitId = await deleteBesideATab(
            room,
            (view, id) => {
              deletesAt(view, id, 0);
              typesAs(view, id, 0, "c", "human:bob");
            },
            "adc",
            relay,
            "separate frames",
            order,
            [
              (writers, id) => typesAs(writers.alice.view, id, 0, "x", "human:alice"),
              alicePresses("Tab"),
            ]
          );
          expectHeld(room, unitId, { text: "xcdc" });
          for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
            expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
              "x (by human:alice)",
              "c (by human:bob)",
              `d (by ${SEED_AUTHOR})`,
              `c (by ${SEED_AUTHOR})`,
            ]);
          }
        });
      });
    }
  }
});

describe("a letter Bob deleted is placed by the one way Alice's copy embeds in his element, its looks read as the copy wrote them", () => {
  const alice =
    (offset: number, text: string, mark?: "strong" | "emphasis"): Replace =>
    (room, unitId) =>
      typesAs(room.alice.view, unitId, offset, text, "human:alice", mark);
  /** Bob types an a after the a at 1 of the unit, bolds the first a, and deletes the second. */
  const typesBoldsAndDeletes = (view: EditorView, unitId: string): void => {
    typesAs(view, unitId, 2, "a", "human:bob");
    const from = positionIn(view.state.doc, unitId, 1);
    view.dispatch(view.state.tr.addMark(from, from + 1, view.state.schema.marks.strong.create()));
    deletesAt(view, unitId, 2);
  };
  /**
   * Each row: the steps, the unit's text, who wrote the seed (no one by default), Bob's edits,
   * Alice's writes, the ways her writes reach Bob, what every surface reads, and its looks, which
   * show which of two equal letters stayed; and, where the looks cannot show it, the writer of
   * each token by its item: the seed, Alice or Bob.
   */
  const ROWS: readonly (readonly [
    string,
    string,
    string | undefined,
    (view: EditorView, unitId: string) => void,
    readonly Replace[],
    readonly Via[],
    string,
    string,
    string?,
  ])[] = [
    // 611's shape: her emphasized b, typed after her Tab, is written after her copy of b, and
    // y-prosemirror's diff sets her look on that copy by place with format items written later.
    // Compared in its look as the copy wrote it, the copy is the window's one candidate and is
    // deleted: her b's item stays, in the look the diff left it, so her look goes with the copy.
    [
      "Bob deletes b; Alice, stale, Tabs, then types an emphasized b before her copy of it",
      "cbc",
      undefined,
      deletesInTurn(1),
      [alicePresses("Tab"), alice(1, "b", "emphasis")],
      ["one merged frame"],
      "cbc",
      "c b c",
    ],
    // A letter typed after the copy at the element's end names no right origin, so nothing tells
    // it from the copy: it stays a candidate, the copy does not embed, the window's two
    // candidates refuse, and Bob's z comes back beside hers, as at main.
    [
      "Bob deletes z; Alice, stale, Tabs, then types z at the end",
      "xyz",
      undefined,
      deletesInTurn(2),
      [alicePresses("Tab"), alice(3, "z")],
      ["one merged frame"],
      "xyzz",
      "x y z z (by human:alice)",
    ],
    // Where her copy lacks the letter Bob deleted, since she deleted it before her Tab, her z
    // typed at the end is the copy's one z: it embeds against his deleted z and is deleted.
    [
      "Bob deletes z; Alice, stale, deletes z too, Tabs, then types z at the end",
      "xyz",
      undefined,
      deletesInTurn(2),
      [(room, unitId) => deletesAt(room.alice.view, unitId, 2), alicePresses("Tab"), alice(2, "z")],
      ["one merged frame"],
      "xy",
      "x y",
    ],
    // Bob's a is written after the seed's, and his delete takes his own: Alice's copy of the
    // seed's a pairs with either a of his element, so the carry deletes nothing.
    [
      "Bob types a after x and deletes the a after it; Alice, stale, Tabs",
      "xay",
      "human:bob",
      (view, unitId) => {
        typesAs(view, unitId, 1, "a", "human:bob");
        deletesAt(view, unitId, 2);
      },
      [alicePresses("Tab")],
      VIAS,
      "xay",
      "x (by human:bob) a (by human:bob) y (by human:bob)",
      "alice alice alice",
    ],
    // Bob's bold, which Alice may not have, leaves the bolded a's marks uncertain: her plain copy
    // pairs with it or with his plain a, so nothing places his delete. Exact looks would pair her
    // copy with his a alone and delete it.
    [
      "Bob types a after a, bolds the first a and deletes the plain one; Alice, stale, Tabs",
      "xay",
      "human:bob",
      typesBoldsAndDeletes,
      [alicePresses("Tab")],
      VIAS,
      "xay",
      "x (by human:bob) a (by human:bob) y (by human:bob)",
    ],
  ];
  for (const [edits, unitText, author, remove, writes, vias, text, looks, writers] of ROWS) {
    for (const relay of ["sender", "room"] as const) {
      for (const via of vias) {
        for (const order of ORDERS) {
          test(`in ${unitText} ${edits}; ${order}, through the ${relay} relay, ${via}: ${text}`, async () => {
            const options = { relay, ...(author === undefined ? {} : { author }) };
            await withRoom(listSeed(unitText, { last: true }), options, async (room) => {
              const unitId = await deleteBesideATab(
                room,
                remove,
                unitText,
                relay,
                via,
                order,
                writes
              );
              expectHeld(room, unitId, { text });
              const names = new Map([
                [room.server.clientID, "seed"],
                [room.alice.doc.clientID, "alice"],
                [room.bob.doc.clientID, "bob"],
              ]);
              for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
                const tokens = liveTokens(doc, unitId);
                expect(tokens.map(({ look }) => describeLook(look)).join(" ")).toBe(looks);
                if (writers === undefined) continue;
                expect(tokens.map(({ id }) => names.get(Number(id.split(":")[0]))).join(" ")).toBe(
                  writers
                );
              }
            });
          });
        }
      }
    }
  }

  /**
   * 850's shape, on the generator's seed and clients: in acb Alice types b at the end, and every
   * page has it; Bob deletes c, then b and her b in one edit (first a, with `deletesA`); Alice,
   * stale, types c at the end and b after a, Tabs, then makes each of `after`; her writes reach Bob
   * as `via` says, through the sender relay. Bob's delete of her b removes her format items around
   * it, between which her c reads her look in her copy and the seed's on his page.
   */
  const eightFifty = async (via: Via, after: readonly Replace[], deletesA = false) => {
    let read = "";
    const clients = { alice: 2, bob: 3, carol: 4 };
    await withRoom(
      "- first\n- acb\n",
      { author: SEED_AUTHOR, clients, relay: "sender" },
      async (room) => {
        typesAs(
          room.alice.view,
          textblockId(room.alice.view.state.doc, "acb"),
          3,
          "b",
          "human:alice"
        );
        room.sync();
        await room.settle();
        const remove = (view: EditorView, unitId: string): void => {
          if (deletesA) deletesAt(view, unitId, 0);
          deletesAt(view, unitId, deletesA ? 0 : 1);
          const from = positionIn(view.state.doc, unitId, deletesA ? 0 : 1);
          view.dispatch(view.state.tr.delete(from, from + 2));
        };
        const writes = [alice(4, "c"), alice(1, "b"), alicePresses("Tab"), ...after];
        const unitId = await deleteBesideATab(
          room,
          remove,
          "acbb",
          "sender",
          via,
          "the edit first",
          writes
        );
        expectConverged(room);
        read = liveTokens(room.server, unitId)
          .map(({ look }) => describeLook(look))
          .join(" ");
      }
    );
    return read;
  };
  const READS = "a (by human:seed) b (by human:alice) c (by human:alice)";
  test("850's shape, separate frames: the seed's c and b and her b Bob deleted stay deleted", async () => {
    expect(await eightFifty("separate frames", [])).toBe(READS);
  });
  test("850's shape, one merged frame: her letters typed before her Tab are members of his element", async () => {
    expect(await eightFifty("one merged frame", [])).toBe(READS);
  });
  test("850's shape, one merged frame, her d typed after her Tab before her copy of c: no member, and it stays", async () => {
    expect(await eightFifty("one merged frame", [alice(2, "d")])).toBe(
      "a (by human:seed) b (by human:alice) d (by human:alice) c (by human:alice)"
    );
  });
  test("850's shape with a deleted too: the seed's format item collected with a is read on its own", async () => {
    expect(await eightFifty("separate frames", [], true)).toBe(
      "b (by human:alice) c (by human:alice)"
    );
  });
  // Bob deletes her b first, which removes her format items around it; the seed's c and b only
  // 40 s later. When her writes arrive 70 s after the first delete, the log no longer names those
  // format items or her b: each is a character wildcard, the copy embeds in more than one way,
  // and every letter comes back, as at main.
  test("850's shape, the format items Bob's first delete removed no longer named: his element is read with wildcards", async () => {
    const clients = { alice: 2, bob: 3, carol: 4 };
    await withRoom(
      "- first\n- acb\n",
      { author: SEED_AUTHOR, clients, relay: "sender" },
      async (room) => {
        typesAs(
          room.alice.view,
          textblockId(room.alice.view.state.doc, "acb"),
          3,
          "b",
          "human:alice"
        );
        room.sync();
        await room.settle();
        const remove = (view: EditorView, unitId: string): void => {
          setSystemTime(new Date("2026-12-10T10:00:00Z"));
          deletesAt(view, unitId, 3);
          setSystemTime(new Date("2026-12-10T10:00:40Z"));
          deletesAt(view, unitId, 1);
          deletesAt(view, unitId, 1);
          setSystemTime(new Date("2026-12-10T10:01:10Z"));
        };
        const writes = [alice(4, "c"), alice(1, "b"), alicePresses("Tab")];
        const unitId = await deleteBesideATab(
          room,
          remove,
          "acbb",
          "sender",
          "separate frames",
          "the edit first",
          writes
        );
        expectConverged(room);
        expect(
          liveTokens(room.server, unitId)
            .map(({ look }) => describeLook(look))
            .join(" ")
        ).toBe(
          "a (by human:seed) b (by human:alice) c (by human:seed) b (by human:seed) b (by human:alice) c (by human:alice)"
        );
      }
    );
  });
  // 306's shape: her copy's own format items for her c came in collected, deleted by her typing
  // after it, which wrote the format item that sets her look on the copy again. Nothing readable
  // tells the look her copy wrote there, and the page cannot tell her rewrite from another
  // writer's delete of her format items, so the window explains nothing, and the letters Bob
  // deleted come back, as at main: a stated case.
  test("306's shape: where her own format items came in collected, her copy's look is not known, and the letters Bob deleted come back", async () => {
    const clients = { alice: 4, bob: 3, carol: 2 };
    const options = { author: SEED_AUTHOR, clients, relay: "room" as const };
    await withRoom("- first\n- aa\\\n  b\n", options, async (room) => {
      typesAs(
        room.alice.view,
        textblockId(room.alice.view.state.doc, "aa\nb"),
        1,
        "c",
        "human:alice"
      );
      room.sync();
      await room.settle();
      const remove = (view: EditorView, unitId: string): void => {
        for (const _ of [0, 1]) {
          const from = positionIn(view.state.doc, unitId, 0);
          view.dispatch(view.state.tr.delete(from, from + 2));
        }
      };
      const writes = [...aliceMovesUpInTwo(), alice(3, "c")];
      const unitId = await deleteBesideATab(
        room,
        remove,
        "aca\nb",
        "room",
        "one merged frame",
        "the edit first",
        writes
      );
      expectHeld(room, unitId, { text: "acac<hardbreak>b" });
    });
  });
  /** Plays a two-writer generated trace whose seed `author` wrote, and answers the server's looks. */
  const replay = async (
    unitText: string,
    author: string,
    clients: Readonly<Record<"alice" | "bob" | "carol", number>>,
    relay: Relay,
    order: Order,
    remove: (view: EditorView, unitId: string) => void,
    writes: readonly Replace[]
  ): Promise<string> => {
    let read = "";
    await withRoom(listSeed(unitText), { author, clients, relay }, async (room) => {
      const unitId = await deleteBesideATab(
        room,
        remove,
        unitText,
        relay,
        "one merged frame",
        order,
        writes
      );
      expectConverged(room);
      read = liveTokens(room.server, unitId)
        .map(({ look }) => describeLook(look))
        .join(" ");
    });
    return read;
  };
  // 976's shape: her typing after the Tab wrote every format item of her copy again, so her
  // copy's own came in collected and nothing readable tells its looks: the e and a Bob deleted come
  // back, as at main, the stated case of 306's shape.
  test("976's shape: every format item of her copy written again after it, her copy's looks are not known, and the e and a Bob deleted come back", async () => {
    const read = await replay(
      "eabe",
      "human:alice",
      { alice: 4, bob: 2, carol: 3 },
      "room",
      "the edit first",
      bobEdits(3, ["break", 3], 1),
      [alice(3, "e", "emphasis"), alice(2, "a", "strong"), alicePresses("Tab"), alice(2, "e")]
    );
    expect(read).toBe(
      'e (by human:alice) a (by human:alice) e (by human:alice) a (by human:alice, strong) b (by human:alice) <hardbreak[["isInline",false]]> e (emphasis, by human:alice) e (by human:alice)'
    );
  });
  // 640's shape: her e and b typed after the Tab write format items that set the seed's look again
  // on the copy's later letters. Each letter's look is read from the copy's own format items, so
  // her e typed before the Tab, in her look, is no candidate for the seed's e Bob deleted, and the
  // window's one candidate, the copy of his e, is deleted.
  test("640's shape: a key her later typing sets on her copy again is read from the copy's own format items", async () => {
    const read = await replay(
      "de\ncced",
      SEED_AUTHOR,
      { alice: 4, bob: 3, carol: 2 },
      "sender",
      "the typing first",
      bobEdits(5, 0, 1),
      [alice(6, "e"), ...aliceMovesUpInTwo(), alice(3, "e"), alice(3, "b", "emphasis")]
    );
    expect(read).toBe(
      'e (by human:seed) <hardbreak[["isInline",false]]> b (emphasis, by human:alice) e (by human:alice) c (by human:seed) c (by human:seed) e (by human:alice) d (by human:seed)'
    );
  });
  // Bob deletes a, and Alice, who has his delete, types her own a at its place and Tabs while Bob
  // is offline. The server collects her letter with the element her Tab replaced, so Bob's page
  // reads that element without it while her copy holds it: no embedding can show where her copy's
  // a came from, and her a, in her look, is no copy of his.
  for (const relay of ["sender", "room"] as const) {
    test(`in xay Bob deletes a; Alice, who has his delete, types a at its place and Tabs while Bob is offline, through the ${relay} relay: her a stays`, async () => {
      await withRoom("- first\n- xay\n- last\n", { author: SEED_AUTHOR, relay }, async (room) => {
        const unitId = textblockId(room.bob.view.state.doc, "xay");
        deletesAt(room.bob.view, unitId, 1);
        room.sync();
        await room.settle();
        room.disconnect(room.bob);
        alice(1, "a")(room, unitId);
        alicePresses("Tab")(room, unitId);
        room.sync();
        room.reconnect(room.bob);
        await room.settle();
        expectHeld(room, unitId, { text: "xay" });
      });
    });
  }
  // Bob deletes b and types his own a at its place, unseen; Alice types a strong a after x and
  // Tabs, in one frame. Her copy holds her a, which the alignment pairs with Bob's, so his a is
  // not carried; the embedding pairs her a with her own and his with none. One of the two is wrong
  // about Bob's letter, so the embedding decides nothing. Through the room relay the two agree, so
  // only the sender relay shows the rule.
  test("in xby Bob types a over b; Alice, stale, types a strong a after x and Tabs, through the sender relay, one merged frame: as the window decides", async () => {
    await withRoom(
      "- first\n- xby\n- last\n",
      { author: SEED_AUTHOR, relay: "sender" },
      async (room) => {
        const unitId = await deleteBesideATab(
          room,
          (view, id) => writesOver(view, id, "a", 1, 2),
          "xby",
          "sender",
          "one merged frame",
          "the typing first",
          [alice(1, "a", "strong"), alicePresses("Tab")]
        );
        expectConverged(room);
        expect(
          liveTokens(room.server, unitId)
            .map(({ look }) => describeLook(look))
            .join(" ")
        ).toBe("x (by human:seed) a (by human:alice, strong) b (by human:seed) y (by human:seed)");
      }
    );
  });
  // Alice deletes the seed's first a and b, and Bob's page collects them unnamed; Bob then deletes
  // the last a. Alice, stale, Tabs and types z at the end, in one frame: her z names no right
  // origin, so it is in her copy, and no member of Bob's element can be its counterpart. Were the
  // wildcards counterparts and every copy token paired, z would take the second wildcard and her a
  // the first, one way alone, and Bob's a, paired with nothing, would come back.
  for (const relay of ["sender", "room"] as const) {
    for (const order of ORDERS) {
      test(`in aba Alice deletes a and b; Bob deletes the last a; Alice, stale, Tabs and types z at the end, ${order}, through the ${relay} relay, one merged frame: Bob's a stays deleted`, async () => {
        await withRoom("- first\n- aba\n- last\n", { relay }, async (room) => {
          const seedId = textblockId(room.alice.view.state.doc, "aba");
          deletesInTurn(0, 0)(room.alice.view, seedId);
          room.sync();
          await room.settle();
          const unitId = await deleteBesideATab(
            room,
            deletesInTurn(0),
            "a",
            relay,
            "one merged frame",
            order,
            [alicePresses("Tab"), alice(1, "z")]
          );
          expectHeld(room, unitId, { text: "z" });
        });
      });
    }
  }
  /** Bolds, or with `remove` unbolds, the characters `from` to `to` of the unit, as no one. */
  const strong = (view: EditorView, unitId: string, from: number, to: number, remove = false) => {
    const { doc, schema } = view.state;
    const [start, end] = [positionIn(doc, unitId, from), positionIn(doc, unitId, to)];
    view.dispatch(
      remove
        ? view.state.tr.removeMark(start, end, schema.marks.strong)
        : view.state.tr.addMark(start, end, schema.marks.strong.create())
    );
  };
  /** The looks the server reads in the unit, joined. */
  const serverLooks = (room: Room, unitId: string): string =>
    liveTokens(room.server, unitId)
      .map(({ look }) => describeLook(look))
      .join(" ");
  // Bob deletes the seed's bold a; Carol types a plain a there, and Alice, who has both, Tabs,
  // then types q after x and deletes it, and Carol bolds her copied a, while Bob is offline. Her
  // q comes in collected, so nothing readable tells the look her copy wrote after it: her copy of
  // Carol's a reads Carol's bold, the logged look, and only its live look says so.
  for (const relay of ["sender", "room"] as const) {
    test(`in x**a**y Bob deletes the bold a; Carol types a plain a after x; Alice Tabs, types q after x and deletes it, and Carol bolds her copied a, while Bob is offline, through the ${relay} relay: Carol's a stays`, async () => {
      await withRoom("- first\n- x**a**y\n- last\n", { carol: true, relay }, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xay");
        deletesAt(bob.view, unitId, 1);
        room.sync();
        await room.settle();
        room.disconnect(bob);
        writesOver(carol.view, unitId, "a", 1, 1);
        room.sync();
        await room.settle();
        alicePresses("Tab")(room, unitId);
        writesOver(alice.view, unitId, "q", 1, 1);
        deletesAt(alice.view, unitId, 1);
        room.sync();
        await room.settle();
        strong(carol.view, unitId, 1, 2);
        room.sync();
        await room.settle();
        room.reconnect(bob);
        await room.settle();
        expectConverged(room);
        expect(serverLooks(room, unitId)).toBe("x a (strong) y");
      });
    });
  }
  // In aa Alice bolds the first a, Bob deletes the second, and every page has both; Alice Tabs
  // while Bob is offline, and Carol unbolds Alice's copied a, which deletes Alice's format items
  // around it. Bob gets them collected, so her copy's look is not known, and only the live look,
  // Carol's, reads the logged one; and the Tab deletes her bold's format items in his element in
  // the same frame, so his a's bold is not certain either. Each alone keeps her a.
  for (const relay of ["sender", "room"] as const) {
    test(`in aa Alice bolds the first a; Bob deletes the second; Alice Tabs while Bob is offline, and Carol unbolds her copied a, through the ${relay} relay: Alice's a stays`, async () => {
      await withRoom("- first\n- aa\n- last\n", { carol: true, relay }, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "aa");
        strong(alice.view, unitId, 0, 1);
        room.sync();
        await room.settle();
        deletesAt(bob.view, unitId, 1);
        room.sync();
        await room.settle();
        room.disconnect(bob);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        strong(carol.view, unitId, 0, 1, true);
        room.sync();
        await room.settle();
        room.reconnect(bob);
        await room.settle();
        expectConverged(room);
        expect(serverLooks(room, unitId)).toBe("a");
      });
    });
  }
  // In aa Alice bolds the first a, Bob deletes the second, and every page has both; while Bob is
  // offline Alice unbolds her a and Tabs, and Bob gets both in one frame. Her unbold and the Tab's
  // delete of his element both delete her bold's format items in that frame: her bold there is
  // not certain, and her plain copy of her a may pair with it.
  for (const relay of ["sender", "room"] as const) {
    test(`in aa Alice bolds the first a; Bob deletes the second; Alice unbolds her a and Tabs while Bob is offline, through the ${relay} relay, one frame: her a stays`, async () => {
      await withRoom("- first\n- aa\n- last\n", { relay }, async (room) => {
        const { alice, bob } = room;
        const unitId = textblockId(bob.view.state.doc, "aa");
        strong(alice.view, unitId, 0, 1);
        room.sync();
        await room.settle();
        deletesAt(bob.view, unitId, 1);
        room.sync();
        await room.settle();
        room.disconnect(bob);
        strong(alice.view, unitId, 0, 1, true);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        room.reconnect(bob);
        await room.settle();
        expectConverged(room);
        expect(serverLooks(room, unitId)).toBe("a");
      });
    });
  }
  // In xay Bob deletes a, and every page has it; while Bob is offline Alice Tabs, Carol types z
  // after x, and Alice types a before Carol's z. Her a names Carol's z as its right origin, so she
  // wrote it after her copy, which held no letter of Carol's: it copies nothing of Bob's.
  for (const relay of ["sender", "room"] as const) {
    test(`in xay Bob deletes a; Alice Tabs while Bob is offline, Carol types z after x, and Alice types a before her z, through the ${relay} relay: Alice's a stays`, async () => {
      await withRoom("- first\n- xay\n- last\n", { carol: true, relay }, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xay");
        deletesAt(bob.view, unitId, 1);
        room.sync();
        await room.settle();
        room.disconnect(bob);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        writesOver(carol.view, unitId, "z", 1, 1);
        room.sync();
        await room.settle();
        writesOver(alice.view, unitId, "a", 1, 1);
        room.sync();
        await room.settle();
        room.reconnect(bob);
        await room.settle();
        expectConverged(room);
        expect(serverLooks(room, unitId)).toBe("x a z y");
      });
    });
  }
});

/**
 * Runs `run` with the carry reading each message of a reconnect's state answer alone, a control:
 * as it read them before it read what the series' earlier messages added (`answerReading`), or
 * what an answer whose socket closed before its last part brought (`AnswerSeries.droppedCopies`).
 */
async function withoutTheSeries(run: () => Promise<unknown>): Promise<void> {
  const reads = carryRead.answerReading;
  const lift = spyOn(carryRead, "answerReading").mockImplementation((...args) => ({
    ...reads(...args),
    whole: false,
  }));
  const dropped = spyOn(AnswerSeries.prototype, "droppedCopies").mockReturnValue(undefined);
  try {
    await run();
  } finally {
    dropped.mockRestore();
    lift.mockRestore();
  }
}

/**
 * The clients the carry on `page` counts as the page's own, which the oracle reads a reconnect's
 * state answer with through the carry's own reader (`answerReading`). Throws where the page has no
 * carry; a play as at main takes them before it destroys the carry.
 */
function carryClients(page: Page): ReadonlySet<number> {
  const carry = structuralCarryOf(page.view);
  if (carry === undefined) throw new Error(`${page.name}'s page has no carry`);
  return carry.ownClients;
}

/**
 * Runs `run` with what a series recorded dropped at its socket's close, a control: the next
 * connection's series begins with nothing, as before a series kept its set.
 */
async function withoutTheKeptSet(run: () => Promise<unknown>): Promise<void> {
  const drop = spyOn(AnswerSeries.prototype, "socketClosed").mockImplementation(function (
    this: AnswerSeries
  ) {
    this.closed();
  });
  try {
    await run();
  } finally {
    drop.mockRestore();
  }
}

/**
 * Runs `run` with the carry of a message read alone planned for an element whose copy an earlier
 * message of an answer that came with no marker brought, a control: as before the page withheld
 * it (`AnswerSeries.unmarkedCopies`).
 */
async function withoutTheUnmarkedRule(run: () => Promise<unknown>): Promise<void> {
  const rule = spyOn(AnswerSeries.prototype, "unmarkedCopies").mockReturnValue(undefined);
  try {
    await run();
  } finally {
    rule.mockRestore();
  }
}

/**
 * Runs `run` with the carry of a message read alone planned for an element whose copy an answer
 * whose socket closed before its last part brought, a control: as before the page withheld it
 * (`AnswerSeries.droppedCopies`).
 */
async function withoutTheDroppedRule(run: () => Promise<unknown>): Promise<void> {
  const rule = spyOn(AnswerSeries.prototype, "droppedCopies").mockReturnValue(undefined);
  try {
    await run();
  } finally {
    rule.mockRestore();
  }
}

/**
 * Runs `run` with the open of a page's socket ending another socket's series and keeping nothing,
 * a control: as before the page read that open as the other socket's close
 * (`AnswerSeries.socketOpened`).
 */
async function withoutTheCloseAtOpen(run: () => Promise<unknown>): Promise<void> {
  const open = spyOn(AnswerSeries.prototype, "socketOpened").mockImplementation(function (
    this: AnswerSeries
  ) {
    this.closed();
  });
  try {
    await run();
  } finally {
    open.mockRestore();
  }
}

/**
 * Runs `run` with each reconnect reaching a server process that writes no marker, as one of the
 * release before can during a rollout.
 */
async function withoutTheMarker(run: () => Promise<void>): Promise<void> {
  const marker = spyOn(AnswerSeries.prototype, "opened").mockImplementation(() => {});
  try {
    await run();
  } finally {
    marker.mockRestore();
  }
}

/**
 * Runs `run` on Bun's fake clock, from the time the row stands at, and moves that clock on
 * `ANSWER_BOUND_MS` after it, so a join window's bound fires with no real wait; the row's time
 * stands where it stood after it, so a log entry's age does not move.
 */
function pastTheBound<T>(run: () => T): T {
  const now = Date.now();
  jest.useFakeTimers({ now });
  try {
    const result = run();
    jest.advanceTimersByTime(ANSWER_BOUND_MS);
    return result;
  } finally {
    jest.useRealTimers();
    setSystemTime(new Date(now));
  }
}

/**
 * Runs `run` with every Update the page gets applied as it comes, a control: as before the page
 * held a socket's Updates in its join window (`AnswerSeries.takes`).
 */
async function withoutTheHold<T>(run: () => Promise<T>): Promise<T> {
  const hold = spyOn(AnswerSeries.prototype, "takes").mockReturnValue(false);
  try {
    return await run();
  } finally {
    hold.mockRestore();
  }
}

/**
 * Runs `run` with a socket's close releasing the frames its join window held, the frames a
 * marked series holds for its end among them, each read alone with no carry for an element it
 * deletes, a control: as before a close dropped them (`AnswerSeries.socketClosed`).
 */
async function withTheCloseReleasing<T>(run: () => Promise<T>): Promise<T> {
  const takes = AnswerSeries.prototype.takes;
  const socketClosed = AnswerSeries.prototype.socketClosed;
  const held = new Map<unknown, { apply: () => void; applied: boolean }[]>();
  const taking = spyOn(AnswerSeries.prototype, "takes").mockImplementation(function (
    this: AnswerSeries,
    socket: unknown,
    last: boolean,
    apply: () => void
  ) {
    const frame = { apply, applied: false };
    const taken = takes.call(this, socket, last, () => {
      frame.applied = true;
      apply();
    });
    if (taken && !frame.applied) held.set(socket, [...(held.get(socket) ?? []), frame]);
    return taken;
  });
  const closing = spyOn(AnswerSeries.prototype, "socketClosed").mockImplementation(function (
    this: AnswerSeries,
    socket: unknown
  ) {
    socketClosed.call(this, socket);
    const frames = (held.get(socket) ?? []).filter(({ applied }) => !applied);
    held.delete(socket);
    if (frames.length === 0) return;
    const alone = spyOn(AnswerSeries.prototype, "suppresses").mockReturnValue(true);
    try {
      for (const frame of frames) {
        frame.applied = true;
        frame.apply();
      }
    } finally {
      alone.mockRestore();
    }
  });
  try {
    return await run();
  } finally {
    taking.mockRestore();
    closing.mockRestore();
  }
}

/**
 * Runs `run` with what a socket's frames added after the bound ending at that socket's marker, a
 * control: as before the series that marker begins kept none of it as an earlier copy
 * (`AnswerSeries.addedBeforeTheMarker`).
 */
async function withTheLateRecordEndedAtTheMarker<T>(run: () => Promise<T>): Promise<T> {
  const late = spyOn(
    AnswerSeries.prototype as unknown as { addedBeforeTheMarker: () => unknown[] },
    "addedBeforeTheMarker"
  ).mockReturnValue([]);
  try {
    return await run();
  } finally {
    late.mockRestore();
  }
}

/**
 * Runs `run` with every marker beginning a series, a control: as before the page counted a marker
 * only while its SyncStep1 on that socket was unanswered (`AnswerSeries.marked`).
 */
async function withoutTheMarkerGuard<T>(run: () => Promise<T>): Promise<T> {
  const guard = spyOn(AnswerSeries.prototype, "marked").mockImplementation(function (
    this: AnswerSeries,
    socket: unknown
  ) {
    this.opened(socket);
  });
  try {
    return await run();
  } finally {
    guard.mockRestore();
  }
}

/**
 * Runs `run` with no frame read as one a join window with no marker held, a control: as before
 * the carry planned nothing apart for such a frame (`AnswerSeries.suppresses`).
 */
async function withoutTheWindowsReading<T>(run: () => Promise<T>): Promise<T> {
  const reading = spyOn(AnswerSeries.prototype, "suppresses").mockReturnValue(false);
  try {
    return await run();
  } finally {
    reading.mockRestore();
  }
}

/**
 * Runs `run` with each reconnect's series begun as the page writes its SyncStep1, and the marker
 * read as nothing, a control: what the room broadcasts between that SyncStep1 and the answer then
 * reads as parts of the answer, as on a page that cannot tell where the answer starts.
 */
async function withTheSeriesFromTheSyncStep1<T>(run: () => Promise<T>): Promise<T> {
  const opened = AnswerSeries.prototype.opened;
  const written = AnswerSeries.prototype.syncStep1Written;
  const early = spyOn(AnswerSeries.prototype, "syncStep1Written").mockImplementation(function (
    this: AnswerSeries,
    socket: unknown
  ) {
    written.call(this, socket);
    opened.call(this, socket);
  });
  const marker = spyOn(AnswerSeries.prototype, "opened").mockImplementation(() => {});
  try {
    return await run();
  } finally {
    marker.mockRestore();
    early.mockRestore();
  }
}

/**
 * The carry plans of every page while `run` runs, in order: each that carries, deletes or keeps
 * a record, as JSON without the live element it names.
 */
async function plansOf(run: () => Promise<unknown>): Promise<string[]> {
  const planner = spyOn(carryPlanner, "planCarry");
  try {
    await run();
    return planner.mock.results.flatMap(({ value }) => {
      const plan = value as CarryPlan | undefined;
      if (plan === undefined) return [];
      const { attributes, blocks, deletes, pending, taken, units } = plan;
      if ([attributes, blocks, deletes, pending, taken, units].every(({ length }) => length === 0))
        return [];
      return [JSON.stringify(plan, (key, part) => (key === "target" ? undefined : part))];
    });
  } finally {
    planner.mockRestore();
  }
}

describe("a reconnect's state answer, which ygo cuts into messages, brings Alice's copy in one message and the delete of the item it replaces in a later one: Bob's page reads that later message with what the series' messages added, so it plans as from the answer in one frame", () => {
  const SEED = "by human:seed";
  // ygo sends a client's deletes in the message that brings its structs, and the deletes of a
  // client with no new structs in the SyncStep2 that ends the series (crdt/split.go): Alice's copy
  // integrates in the first message, and the seed's item, the seed writer's, is deleted in the
  // last. Read alone, that message added no copy: it names no replacer, so Bob's page places no
  // logged delete and reads every letter of his as one Alice never had, worse than main.
  const ROWS: readonly {
    readonly steps: string;
    readonly unitText: string;
    readonly edits: (room: Room, unitId: string) => Promise<void>;
    readonly kept: readonly [string, readonly string[], string];
    readonly alone: readonly [string, readonly string[], string];
    readonly atMain: readonly [string, readonly string[], string];
  }[] = [
    {
      steps: "in xdy Bob deletes d while offline, and Alice Tabs",
      unitText: "xdy",
      edits: async (room, unitId) => {
        room.disconnect(room.bob);
        deletesAt(room.bob.view, unitId, 1);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
      },
      kept: ["xy", [`x (${SEED})`, `y (${SEED})`], "his d stays deleted"],
      alone: ["xdy", [`x (${SEED})`, `d (${SEED})`, `y (${SEED})`], "his d comes back"],
      atMain: [
        "xdy",
        [`x (${SEED})`, `d (${SEED})`, `y (${SEED})`],
        "his d comes back, as at main",
      ],
    },
    {
      steps:
        "in xy Bob types km after x, which every page gets; while he is offline, Alice deletes his k and Tabs",
      unitText: "xy",
      edits: async (room, unitId) => {
        typesAs(room.bob.view, unitId, 1, "km", "human:bob");
        room.sync();
        await room.settle();
        room.disconnect(room.bob);
        deletesAt(room.alice.view, unitId, 1);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
      },
      kept: [
        "xmy",
        [`x (${SEED})`, "m (by human:bob)", `y (${SEED})`],
        "his k, which Alice saw and deleted, stays deleted",
      ],
      alone: [
        "xkmy",
        [`x (${SEED})`, "k (by human:bob)", "m (by human:bob)", `y (${SEED})`],
        "his k comes back",
      ],
      atMain: [
        "xmy",
        [`x (${SEED})`, "m (by human:bob)", `y (${SEED})`],
        "his k, which Alice saw and deleted, stays deleted, as at main",
      ],
    },
  ];
  const OPTIONS = {
    author: SEED_AUTHOR,
    clients: CAROL_ALICE_BOB,
    relay: "room" as const,
  };
  for (const { steps, unitText, edits, kept, alone, atMain } of ROWS) {
    /**
     * Plays the row on `initial`, Bob reconnecting as `reconnects` does, and expects `held` where
     * given, with the `MarkerAndCarry` controls. Answers what every page and the server read of
     * the unit. The clock starts at one moment in every play, so two plays log Bob's delete at one
     * time.
     */
    const readsOf = async (
      initial: Node,
      reconnects: (room: Room) => Promise<void>,
      held: readonly [string, readonly string[], string] | undefined,
      { carry = true, marker = true }: MarkerAndCarry = {}
    ) => {
      let read: string[][] = [];
      await withRoom(initial, { ...OPTIONS, marker }, async (room) => {
        setSystemTime(new Date("2026-12-01T00:00:00Z"));
        if (!carry) carryOff(room);
        const unitId = textblockId(room.bob.view.state.doc, unitText);
        await edits(room, unitId);
        await reconnects(room);
        read = [...room.pages.map((page) => page.doc), room.server].map((doc) =>
          liveTokens(doc, unitId).map(({ look }) => describeLook(look))
        );
        if (held === undefined) return;
        const [text, looks] = held;
        expectHeld(room, unitId, { text });
        for (const each of read) expect(each).toEqual([...looks]);
      });
      return read;
    };
    const reconnecting = (answer: Answer) => async (room: Room) => {
      room.reconnect(room.bob, answer);
      await room.settle();
    };
    const seed = () => parse(listSeed(unitText, { last: true }));
    /** What every page and the server read of the unit in a play of `reconnects` as at main. */
    const atMainOf = (reconnects: (room: Room) => Promise<void>, marker = true) =>
      readsOf(seed(), reconnects, undefined, { carry: false, marker });
    /** Whether a carry planned for the replaced item reads otherwise than main. */
    const carryShows = alone[0] !== atMain[0];
    /**
     * Whether the play with the marker reads otherwise than main, so that a marker-off row's play
     * with it is a control that can fail: in the k shape both read xmy, look for look, and both
     * plan nothing for the item.
     */
    const markerShows = kept[0] !== atMain[0];
    test(`${steps}; Bob reconnects, the answer as ygo cuts it: ${kept[2]}, planned as from the answer in one frame`, async () => {
      const initial = seed();
      const cut = await plansOf(() => readsOf(initial, reconnecting("as ygo cuts it"), kept));
      expect(cut).toEqual(
        await plansOf(() => readsOf(initial, reconnecting("in one frame"), kept))
      );
      const alonePlans = await plansOf(() =>
        withoutTheSeries(() => readsOf(initial, reconnecting("as ygo cuts it"), alone))
      );
      expect(cut).not.toEqual(alonePlans);
    });
    test(`${steps}; Bob reconnects, the answer in one frame (a control): ${kept[2]}`, async () => {
      await readsOf(seed(), reconnecting("in one frame"), kept);
    });
    test(`${steps}; Bob reconnects, the answer as ygo cuts it, each message read alone (a control): ${alone[2]}`, async () => {
      await withoutTheSeries(() => readsOf(seed(), reconnecting("as ygo cuts it"), alone));
    });
    test(`${steps}; Bob reconnects, the answer as ygo cuts it, and he types q in last between its messages: his q stays, ${kept[2]}, planned as from the answer in one frame`, async () => {
      const initial = seed();
      const between = async (room: Room) => {
        const lastId = textblockId(room.bob.view.state.doc, "last");
        room.reconnect(room.bob, "as ygo cuts it", () =>
          typesAs(room.bob.view, lastId, 4, "q", "human:bob")
        );
        await room.settle();
        expectHeld(room, lastId, { text: "lastq" });
      };
      const cut = await plansOf(() => readsOf(initial, between, kept));
      expect(cut).toEqual(
        await plansOf(() => readsOf(initial, reconnecting("in one frame"), kept))
      );
    });
    /**
     * Bob reconnects, and his socket drops after the answer's first message; he reconnects. An
     * answer ends short of its SyncStep2 only as its socket goes: the provider writes a SyncStep1
     * only as a socket opens, so no second SyncStep1 comes on an open socket.
     */
    const dropping = async (room: Room) => {
      room.reconnect(room.bob, "as ygo cuts it, the socket dropping after one");
      await room.settle();
      room.reconnect(room.bob);
      await room.settle();
    };
    test(`${steps}; Bob reconnects, and his socket drops after the answer's first message, which brings Alice's copy; he reconnects, and the next connection's answer brings the delete alone, read with what the series kept at its socket's close: ${kept[2]}, planned as from the answer in one frame`, async () => {
      const initial = seed();
      const read = await plansOf(() => readsOf(initial, dropping, kept));
      expect(read).toEqual(
        await plansOf(() => readsOf(initial, reconnecting("in one frame"), kept))
      );
    });
    test(`${steps}; Bob reconnects, and his socket drops after the answer's first message, which brings Alice's copy; he reconnects, and the next connection's answer brings the delete alone, with what the series recorded dropped at its socket's close (a control): ${alone[2]}, planned as with each message read alone`, async () => {
      const initial = seed();
      const read = await plansOf(() => withoutTheKeptSet(() => readsOf(initial, dropping, alone)));
      expect(read).toEqual(
        await plansOf(() => withoutTheSeries(() => readsOf(initial, dropping, alone)))
      );
    });
    /**
     * Bob reconnects, and his socket stalls after the answer's first message; his next socket
     * opens before the stalled one's close, which comes after his next SyncStep1.
     */
    const stalling = async (room: Room) => {
      room.reconnect(room.bob, "as ygo cuts it, the socket stalling after one");
      await room.settle();
      const stalled = room.bob.socket;
      room.reconnect(room.bob, "as ygo cuts it", undefined, () =>
        room.bob.series.socketClosed(stalled)
      );
      await room.settle();
    };
    const STALLS =
      "Bob reconnects, and his socket stalls after the answer's first message, which brings Alice's copy; his next socket opens before the stalled one's close, which comes after his next SyncStep1, and the next connection's answer brings the delete alone";
    test(`${steps}; ${STALLS}, read with what the series kept as the next socket opened: ${kept[2]}, planned as from the answer in one frame`, async () => {
      const initial = seed();
      const read = await plansOf(() => readsOf(initial, stalling, kept));
      expect(read).toEqual(
        await plansOf(() => readsOf(initial, reconnecting("in one frame"), kept))
      );
    });
    test(`${steps}; ${STALLS}, with that open ending the series and keeping nothing (a control): ${alone[2]}, planned as where his socket drops and the series keeps nothing at its close`, async () => {
      const initial = seed();
      const read = await plansOf(() =>
        withoutTheCloseAtOpen(() => readsOf(initial, stalling, alone))
      );
      expect(read).toEqual(
        await plansOf(() => withoutTheKeptSet(() => readsOf(initial, dropping, alone)))
      );
    });
    if (carryShows) {
      /** Alice types z at the end of last; answers the update her page wrote. */
      const aliceTypesZ = (room: Room): Uint8Array => {
        const written: Uint8Array[] = [];
        const write = (update: Uint8Array) => written.push(update);
        room.alice.doc.on("update", write);
        typesAs(
          room.alice.view,
          textblockId(room.alice.view.state.doc, "last"),
          4,
          "z",
          "human:alice"
        );
        room.alice.doc.off("update", write);
        return Y.mergeUpdates(written);
      };
      /**
       * Bob reconnects to a server process that writes no marker, and the answer's SyncStep2 does
       * not come within `ANSWER_BOUND_MS` of his SyncStep1, so his window applies what it held,
       * Alice's copy, with no carry for an element it deletes. Answers that SyncStep2, which has
       * not reached him.
       */
      const stallsUnmarked = async (room: Room) => {
        let held: readonly Uint8Array[] = [];
        await withoutTheMarker(async () => {
          held = pastTheBound(() =>
            room.reconnect(room.bob, "as ygo cuts it, its SyncStep2 held back")
          );
        });
        return held;
      };
      const DROPPED = [
        [
          "Bob reconnects, and his socket drops after the answer's first message, which brings Alice's copy; Alice types z in last, which the room gets; he reconnects, and the room's broadcast of her z comes after his SyncStep1 and before the answer's marker: his window holds it and applies it after the answer, so the answer's series reads with the kept set as one frame, and plans no carry for the item, whose copy that set holds",
          async (room: Room) => {
            room.reconnect(room.bob, "as ygo cuts it, the socket dropping after one");
            await room.settle();
            const z = aliceTypesZ(room);
            room.sync();
            await room.settle();
            room.reconnect(room.bob, "as ygo cuts it", undefined, () => room.receive(room.bob, z));
            await room.settle();
          },
          true,
          false,
        ],
        [
          `Bob reconnects to a server process that writes no marker, and the answer's SyncStep2 does not come within ${ANSWER_BOUND_MS} ms, so his window applies Alice's copy with no carry for the item; his socket closes before that SyncStep2; he reconnects to one that writes the marker, and that answer's delete, which its series reads alone, plans no carry for the item, since the dropped answer brought its copy`,
          async (room: Room) => {
            await stallsUnmarked(room);
            room.disconnect(room.bob);
            await room.settle();
            room.reconnect(room.bob);
            await room.settle();
          },
          false,
          false,
        ],
        [
          `Bob reconnects, and his socket drops after the answer's first message, which brings Alice's copy; he reconnects to a server process that writes no marker, whose SyncStep2 does not come within ${ANSWER_BOUND_MS} ms, which ends his window's hold, and the delete that SyncStep2 held comes after it, which his page reads alone with no carry for the item, and beneath that plans no carry for it, since the kept set brought its copy`,
          async (room: Room) => {
            room.reconnect(room.bob, "as ygo cuts it, the socket dropping after one");
            await room.settle();
            const held = await stallsUnmarked(room);
            for (const update of held) room.receive(room.bob, update);
            await room.settle();
          },
          false,
          true,
        ],
      ] as const;
      for (const [delivery, reconnects, holdLifted, beneath] of DROPPED) {
        const lifted = holdLifted
          ? "with the window's hold lifted and a carry planned for it (a control), her z's clocks part the kept copy's from the answer's, and"
          : "with the window's reading lifted and a carry planned for it (a control),";
        const readingAlone = beneath
          ? `beneath that, with the window's reading lifted alone, ${atMain[2]}; `
          : "";
        test(`${steps}; ${delivery}: ${atMain[2]}; ${readingAlone}${lifted} ${alone[2]}`, async () => {
          const read = await readsOf(seed(), reconnects, atMain);
          expect(read).toEqual(await atMainOf(reconnects));
          if (beneath) await withoutTheWindowsReading(() => readsOf(seed(), reconnects, atMain));
          const control = () => withoutTheDroppedRule(() => readsOf(seed(), reconnects, alone));
          await (holdLifted ? withoutTheHold(control) : withoutTheWindowsReading(control));
        });
      }
      /**
       * Bob reconnects, and neither the marker nor the answer comes within `ANSWER_BOUND_MS` of
       * his SyncStep1; after the bound the room's broadcast of `update` reaches him, which his page
       * applies at once, read alone, and then the marked answer.
       */
      const pastTheBoundThenMarked = (room: Room, update: Uint8Array) => {
        const now = Date.now();
        jest.useFakeTimers({ now });
        try {
          room.reconnect(room.bob, "as ygo cuts it", undefined, () => {
            jest.advanceTimersByTime(ANSWER_BOUND_MS);
            room.receive(room.bob, update);
          });
        } finally {
          jest.useRealTimers();
          setSystemTime(new Date(now));
        }
      };
      /**
       * Bob reconnects, and his socket drops after the answer's first message; Alice types z in
       * last, which the room gets; he reconnects, and neither the marker nor the answer comes
       * within `ANSWER_BOUND_MS` of his SyncStep1; after the bound the room's broadcast of her z
       * reaches him, and then the marked answer.
       */
      const zAfterTheBound = async (room: Room) => {
        room.reconnect(room.bob, "as ygo cuts it, the socket dropping after one");
        await room.settle();
        const z = aliceTypesZ(room);
        room.sync();
        await room.settle();
        pastTheBoundThenMarked(room, z);
        await room.settle();
      };
      test(`${steps}; Bob reconnects, and his socket drops after the answer's first message, which brings Alice's copy; Alice types z in last, which the room gets; he reconnects, and neither the marker nor the answer comes within ${ANSWER_BOUND_MS} ms of his SyncStep1; after the bound the room's broadcast of her z reaches him, which his page applies at once, and then the marked answer, whose series begins with the kept set: her z's clocks part the kept copy's from the answer's, and the answer's delete plans no carry for the item, since the kept set brought its copy: ${atMain[2]}; with a carry planned for it (a control), ${alone[2]}; with what the series recorded dropped at its socket's close (a control), ${alone[2]}`, async () => {
        const read = await readsOf(seed(), zAfterTheBound, atMain);
        expect(read).toEqual(await atMainOf(zAfterTheBound));
        await withoutTheDroppedRule(() => readsOf(seed(), zAfterTheBound, alone));
        await withoutTheKeptSet(() => readsOf(seed(), zAfterTheBound, alone));
      });
      /**
       * Bob reconnects, and his socket drops after the answer's first message, which brings
       * Alice's copy; Alice Shift-Tabs that copy, which the room gets; he reconnects, and neither
       * the marker nor the answer comes within `ANSWER_BOUND_MS` of his SyncStep1; after the bound
       * the room's broadcast of her Shift-Tab reaches him, and then the marked answer, which brings
       * the delete of his item.
       */
      const shiftTabAfterTheBound = async (room: Room) => {
        room.reconnect(room.bob, "as ygo cuts it, the socket dropping after one");
        await room.settle();
        const shiftTab = writtenBy(room.alice.doc, () =>
          alicePresses("Shift-Tab")(room, textblockId(room.alice.view.state.doc, atMain[0]))
        );
        room.sync();
        await room.settle();
        pastTheBoundThenMarked(room, shiftTab);
        await room.settle();
      };
      test(`${steps}; Bob reconnects, and his socket drops after the answer's first message, which brings Alice's copy; Alice Shift-Tabs that copy, which the room gets; he reconnects, and neither the marker nor the answer comes within ${ANSWER_BOUND_MS} ms of his SyncStep1; after the bound the room's broadcast of her Shift-Tab reaches him, which his page applies at once, read alone, and then the marked answer, whose series begins with the kept set and keeps what the frames after the bound added: the answer's delete of his item plans no carry for it, since her Shift-Tab brought its copy: ${atMain[2]}; with that record ended at the marker (a control), ${alone[2]}`, async () => {
        const read = await readsOf(seed(), shiftTabAfterTheBound, atMain);
        expect(read).toEqual(await atMainOf(shiftTabAfterTheBound));
        await withTheLateRecordEndedAtTheMarker(() =>
          readsOf(seed(), shiftTabAfterTheBound, alone)
        );
      });
      /**
       * The row's steps in a room with Carol; then, while Bob is still offline, Carol Shift-Tabs
       * Alice's copy, which the room applies before it encodes his answer; Bob reconnects, and
       * neither the marker nor the answer comes within `ANSWER_BOUND_MS` of his SyncStep1; after
       * the bound the room's broadcast of her Shift-Tab reaches him, and then the marked answer,
       * which brings Alice's copy and the delete of his item. Her copy rests on items Bob holds,
       * so it integrates past the bound; only her delete of Alice's copy waits in Yjs until the
       * answer brings that copy. Every page's carry is off where `carry` is false
       * (`MarkerAndCarry`), as at main. Answers what every page and the server read of the unit.
       */
      const carolShiftTabsAfterTheBound = async ({
        carry = true,
      }: Pick<MarkerAndCarry, "carry"> = {}) => {
        let read: string[][] = [];
        await withRoom(seed(), { ...OPTIONS, carol: true }, async (room) => {
          setSystemTime(new Date("2026-12-01T00:00:00Z"));
          if (!carry) carryOff(room);
          const { carol } = room;
          if (carol === undefined) throw new Error("the room has no Carol");
          const unitId = textblockId(room.bob.view.state.doc, unitText);
          await edits(room, unitId);
          const shiftTab = writtenBy(carol.doc, () => {
            caretAt(carol.view, positionIn(carol.view.state.doc, unitId));
            expect(pressKey(carol.view, "Shift-Tab").defaultPrevented).toBe(true);
          });
          room.sync();
          await room.settle();
          pastTheBoundThenMarked(room, shiftTab);
          await room.settle();
          read = [...room.pages.map((page) => page.doc), room.server].map((doc) =>
            liveTokens(doc, unitId).map(({ look }) => describeLook(look))
          );
        });
        return read;
      };
      test(`${steps}, and Carol Shift-Tabs Alice's copy, which the room applies before it encodes his answer; Bob reconnects, and neither the marker nor the answer comes within ${ANSWER_BOUND_MS} ms of his SyncStep1; after the bound the room's broadcast of her Shift-Tab reaches him, which his page applies at once, read alone, and then the marked answer, which brings Alice's copy and the delete of his item: its series keeps what the frames after the bound added, so that delete plans no carry for the item, since Carol's Shift-Tab brought its copy: ${atMain[2]}; with that record ended at the marker (a control), ${alone[2]}`, async () => {
        const looksOf = (looks: readonly string[]) => Array.from({ length: 4 }, () => [...looks]);
        const read = await carolShiftTabsAfterTheBound();
        expect(read).toEqual(looksOf(atMain[1]));
        expect(await carolShiftTabsAfterTheBound({ carry: false })).toEqual(read);
        expect(await withTheLateRecordEndedAtTheMarker(carolShiftTabsAfterTheBound)).toEqual(
          looksOf(alone[1])
        );
      });
      /**
       * Runs `run` with the earlier-copy test only where the carry reads a message alone, a
       * control: as before it ran in a reading of the series as one frame too, whose plan reads a
       * view of the series in place of the transaction (`answerReading`).
       */
      const onlyWhereNotWhole = async <T>(run: () => Promise<T>): Promise<T> => {
        const plan = carryPlanner.planCarry;
        const gated = spyOn(carryPlanner, "planCarry").mockImplementation(
          (transaction, own, log, pending, unwritten, parks, earlierCopy, suppressed) =>
            plan(
              transaction,
              own,
              log,
              pending,
              unwritten,
              parks,
              Object.getPrototypeOf(transaction) === Y.Transaction.prototype
                ? earlierCopy
                : undefined,
              suppressed
            )
        );
        try {
          return await run();
        } finally {
          gated.mockRestore();
        }
      };
      /**
       * The row's steps, then, while Bob is still offline, Carol Tabs X, the second item of
       * another list. Bob reconnects, and his socket drops after the answer's first message, which
       * brings both copies; Alice types z in last, which the room gets; he reconnects, and the
       * room's broadcast of her z comes after his SyncStep1 and before the answer's marker; the
       * answer's SyncStep2 deletes both items. Every page's carry is off where `carry` is false
       * (`MarkerAndCarry`), as at main. Answers what every page and the server read of the unit.
       */
      const withASecondReplacement = async ({
        carry = true,
      }: Pick<MarkerAndCarry, "carry"> = {}) => {
        let read: string[][] = [];
        const markdown = `${listSeed(unitText, { last: true })}\nbetween\n\n- other\n- X\n`;
        await withRoom(markdown, { ...OPTIONS, carol: true }, async (room) => {
          setSystemTime(new Date("2026-12-01T00:00:00Z"));
          if (!carry) carryOff(room);
          const { bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no Carol");
          const unitId = textblockId(bob.view.state.doc, unitText);
          await edits(room, unitId);
          caretAt(
            carol.view,
            positionIn(carol.view.state.doc, textblockId(carol.view.state.doc, "X"))
          );
          expect(pressKey(carol.view, "Tab").defaultPrevented).toBe(true);
          room.sync();
          await room.settle();
          room.reconnect(bob, "as ygo cuts it, the socket dropping after one");
          await room.settle();
          const z = aliceTypesZ(room);
          room.sync();
          await room.settle();
          room.reconnect(bob, "as ygo cuts it", undefined, () => room.receive(bob, z));
          await room.settle();
          read = [...room.pages.map((page) => page.doc), room.server].map((doc) =>
            liveTokens(doc, unitId).map(({ look }) => describeLook(look))
          );
        });
        return read;
      };
      test(`${steps}, and Carol Tabs X, an item of another list; Bob reconnects, and his socket drops after the answer's first message, which brings both copies; Alice types z in last, which the room gets; he reconnects, and the room's broadcast of her z comes after his SyncStep1 and before the answer's marker: his window holds it and applies it after the answer, so the answer's series reads both copies with the kept set as one frame: ${atMain[2]}; beneath that, with the window's hold lifted, her z's clocks part her kept copy from the answer's, while Carol's stays in it, and the earlier-copy test, which runs in a whole reading too, still plans no carry for the item: ${atMain[2]}; with that test only where a reading is not whole as well (a control), ${alone[2]}`, async () => {
        const looksOf = (looks: readonly string[]) => Array.from({ length: 4 }, () => [...looks]);
        const read = await withASecondReplacement();
        expect(read).toEqual(looksOf(atMain[1]));
        expect(await withASecondReplacement({ carry: false })).toEqual(read);
        expect(await withoutTheHold(withASecondReplacement)).toEqual(read);
        expect(await withoutTheHold(() => onlyWhereNotWhole(withASecondReplacement))).toEqual(
          looksOf(alone[1])
        );
      });
      /**
       * Bob reconnects to a server process that writes no marker, and the answer's SyncStep2 does
       * not come within `ANSWER_BOUND_MS`, so his window applies Alice's copy; his socket closes
       * before that SyncStep2; he reconnects to one that writes the marker, and his socket drops
       * right after its marker, before any part, the series keeping nothing at that drop where
       * `unchained`; he reconnects again.
       */
      const dropsTwice = (unchained: boolean) => async (room: Room) => {
        await stallsUnmarked(room);
        room.disconnect(room.bob);
        await room.settle();
        const { bob } = room;
        bob.socket = {};
        bob.series.socketOpened(bob.socket);
        bob.series.syncStep1Written(bob.socket);
        bob.series.opened(bob.socket);
        if (unchained) await withoutTheKeptSet(async () => room.disconnect(bob));
        else room.disconnect(bob);
        room.reconnect(bob);
        await room.settle();
      };
      test(`${steps}; Bob reconnects to a server process that writes no marker, and the answer's SyncStep2 does not come within ${ANSWER_BOUND_MS} ms, so his window applies Alice's copy with no carry for the item; his socket closes before that SyncStep2; he reconnects to one that writes the marker, and his socket drops after its marker, before any part; he reconnects again, and that answer's delete, which its series reads alone, plans no carry for the item, since the first answer brought its copy, whose record waited with what the second drop kept: ${atMain[2]}; with nothing kept at the second drop (a control), ${alone[2]}`, async () => {
        const read = await readsOf(seed(), dropsTwice(false), atMain);
        expect(read).toEqual(await atMainOf(dropsTwice(false)));
        await readsOf(seed(), dropsTwice(true), alone);
      });
    }
    /**
     * Bob reconnects and the answer's SyncStep2 never comes; the page's clock runs past
     * `ANSWER_BOUND_MS`, which ends the hold of a window that no marker began; then the delete
     * that SyncStep2 held comes, which a page with no marker reads alone, as each frame its socket
     * brings after the bound until a marker or a SyncStep2.
     */
    const heldBack = async (room: Room) => {
      const held = pastTheBound(() =>
        room.reconnect(room.bob, "as ygo cuts it, its SyncStep2 held back")
      );
      await endOfTask();
      for (const update of held) room.receive(room.bob, update);
      await room.settle();
    };
    test(`${steps}; Bob reconnects, the answer as ygo cuts it, and its SyncStep2 never comes; nothing else comes, so the series stays open, and the delete comes as a live Update: it reads with what the series added, ${kept[2]}, planned as from the answer in one frame`, async () => {
      const initial = seed();
      const open = await plansOf(() => readsOf(initial, heldBack, kept));
      expect(open).toEqual(
        await plansOf(() => readsOf(initial, reconnecting("in one frame"), kept))
      );
    });
    const UNMARKED = [
      [
        "the answer as ygo cuts it: his window holds its messages, which it cannot tell from live Updates, until the SyncStep2, and applies them then, each read alone with no carry for the item they replace",
        reconnecting("as ygo cuts it"),
        false,
      ],
      [
        "and his socket drops after the answer's first message, which brings Alice's copy; he reconnects, and the next connection's answer brings the copy and the delete: the drop drops what his first window held, and his next window holds that answer to its SyncStep2 and applies it with no carry for the item",
        dropping,
        false,
      ],
      [
        `the answer as ygo cuts it, and its SyncStep2 never comes: his window ends its hold ${ANSWER_BOUND_MS} ms after his SyncStep1 and applies the copy with no carry for the item, and the delete comes after it, which his page reads alone with no carry for the item too, as each frame of that socket until a marker or SyncStep2, and beneath that plans no carry for it, since an earlier message of that answer brought its copy`,
        heldBack,
        true,
      ],
    ] as const;
    for (const [delivery, reconnects, ruleDecides] of UNMARKED) {
      const beneath = carryShows && ruleDecides;
      test(`${steps}; Bob reconnects to a server process that writes no marker, ${delivery}: ${atMain[2]}${markerShows ? `; with the marker (a control), ${kept[2]}` : ""}${beneath ? `; beneath that, with the window's reading lifted alone, ${atMain[2]}` : ""}${carryShows ? `; with the window's reading lifted and a carry planned for it (a control), ${alone[2]}` : ""}`, async () => {
        const read = await readsOf(seed(), reconnects, atMain, { marker: false });
        expect(read).toEqual(await atMainOf(reconnects, false));
        if (markerShows) await readsOf(seed(), reconnects, kept);
        if (beneath) {
          await withoutTheWindowsReading(() =>
            readsOf(seed(), reconnects, atMain, { marker: false })
          );
        }
        if (carryShows) {
          await withoutTheWindowsReading(() =>
            withoutTheUnmarkedRule(() => readsOf(seed(), reconnects, alone, { marker: false }))
          );
        }
      });
    }
  }

  /**
   * In xdy Bob reconnects, to a server process that writes the answer-start marker unless `marker`
   * is false, and the answer ends at its SyncStep2. Live after it, he types Q at the end, which
   * Alice does not get, and Alice Tabs: her Tab reaches him in two frames, the copy first and then
   * the delete of the item it replaces, as a path that splits one update into two frames brings it.
   * Answers what every page and the server read of the unit.
   */
  const liveCopyFirst = async (marker: boolean) => {
    let looks: string[][] = [];
    await withRoom(parse(listSeed("xdy", { last: true })), { ...OPTIONS, marker }, async (room) => {
      setSystemTime(new Date("2026-12-01T00:00:00Z"));
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "xdy");
      room.disconnect(bob);
      room.reconnect(bob);
      await room.settle();
      typesAs(bob.view, unitId, 3, "Q", "human:bob");
      const written: Uint8Array[] = [];
      const write = (update: Uint8Array) => written.push(update);
      alice.doc.on("update", write);
      alicePresses("Tab")(room, unitId);
      alice.doc.off("update", write);
      const { structs, ds } = Y.decodeUpdate(Y.mergeUpdates(written));
      const groups = new Map<number, Struct[]>();
      for (const struct of structs) {
        groups.set(struct.id.client, [...(groups.get(struct.id.client) ?? []), struct]);
      }
      const deletes = new Map(
        [...ds.clients].map(([client, ranges]) => [
          client,
          ranges.map(({ clock, len }) => ({ clock, len })),
        ])
      );
      room.receive(bob, encodeUpdate(groups, new Map()));
      room.receive(bob, encodeUpdate(new Map(), deletes));
      await room.settle();
      room.sync();
      await room.settle();
      looks = [...room.pages.map((page) => page.doc), room.server].map((doc) =>
        liveTokens(doc, unitId).map(({ look }) => describeLook(look))
      );
    });
    return looks;
  };
  const XDYQ = Array.from({ length: 3 }, () => [
    `x (${SEED})`,
    `d (${SEED})`,
    `y (${SEED})`,
    "Q (by human:bob)",
  ]);
  const LIVE =
    "in xdy Bob reconnects, and the answer ends at its SyncStep2; live after it, he types Q at the end, which Alice does not get, and Alice Tabs, which reaches him in two frames, the copy first and then the delete of the item";
  test(`${LIVE}, from a server process that writes no marker: the copy came in no message of an answer, so the delete's plan carries his Q into it, as with a carry planned for every element (a control): every page and the server read xdyQ`, async () => {
    const read = await liveCopyFirst(false);
    expect(read).toEqual(XDYQ);
    let lifted: string[][] = [];
    await withoutTheUnmarkedRule(async () => {
      lifted = await liveCopyFirst(false);
    });
    expect(lifted).toEqual(read);
  });
  test(`${LIVE}, from a server process that writes the marker (a control): every page and the server read xdyQ`, async () => {
    expect(await liveCopyFirst(true)).toEqual(XDYQ);
  });

  /**
   * In xdy Bob deletes d while offline, and Alice Tabs; Bob reconnects to a server process that
   * writes no marker, and the answer, as ygo cuts it, brings her copy and ends at its SyncStep2.
   * Live after it, he types Q at the end, which Alice does not get, and Alice Shift-Tabs that copy,
   * in one frame. Answers what every page and the server read of the unit, and whether the series
   * answered for that answer's copies as Bob's page read her Shift-Tab.
   */
  const afterTheAnswer = async () => {
    let looks: string[][] = [];
    let answered = false;
    await withRoom(
      parse(listSeed("xdy", { last: true })),
      { ...OPTIONS, marker: false },
      async (room) => {
        setSystemTime(new Date("2026-12-01T00:00:00Z"));
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "xdy");
        room.disconnect(bob);
        deletesAt(bob.view, unitId, 1);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        room.reconnect(bob, "as ygo cuts it");
        await room.settle();
        expectHeld(room, unitId, { text: "xdy" });
        typesAs(bob.view, unitId, 3, "Q", "human:bob");
        alicePresses("Shift-Tab")(room, unitId);
        const ask = (transaction: Y.Transaction) => {
          if (!transaction.local && bob.series.unmarkedCopies(transaction) !== undefined) {
            answered = true;
          }
        };
        bob.doc.on("afterTransaction", ask);
        room.sync();
        await room.settle();
        bob.doc.off("afterTransaction", ask);
        room.sync();
        await room.settle();
        looks = [...room.pages.map((page) => page.doc), room.server].map((doc) =>
          liveTokens(doc, unitId).map(({ look }) => describeLook(look))
        );
      }
    );
    return { answered, looks };
  };
  test("in xdy Bob deletes d while offline, and Alice Tabs; Bob reconnects to a server process that writes no marker, and the answer as ygo cuts it brings her copy and ends at its SyncStep2; live after it, he types Q at the end, which Alice does not get, and Alice Shift-Tabs that copy, in one frame: the series still answers for that answer's copies, but the copy her Shift-Tab writes came in no message of it, so the plan carries his Q into it, as with a carry planned for every element (a control): every page and the server read xdyQ", async () => {
    const { answered, looks } = await afterTheAnswer();
    expect(answered).toBe(true);
    expect(looks).toEqual(XDYQ);
    let lifted: string[][] = [];
    await withoutTheUnmarkedRule(async () => {
      lifted = (await afterTheAnswer()).looks;
    });
    expect(lifted).toEqual(looks);
  });

  // Alice's delete of her own z rides in the message that brings her copy, and the seed's items'
  // deletes in the SyncStep2: Bob's log holds back its record of that first message, which hands
  // the place of his logged d over from z to x, until a series that holds it ends.
  /**
   * Where Bob's log places his d right after the series' first message, after his socket closes
   * before its SyncStep2, and after the next connection's answer.
   */
  const neighbourOfD = async (holding: boolean) => {
    let read: unknown[] = [];
    await withRoom(parse(listSeed("xdy", { last: true })), OPTIONS, async (room) => {
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "xdy");
      typesAs(alice.view, unitId, 1, "z", "human:alice");
      room.sync();
      await room.settle();
      const [x, z] = liveTokens(bob.doc, unitId).map(({ id }) => id);
      room.disconnect(bob);
      deletesAt(bob.view, unitId, 2);
      deletesAt(alice.view, unitId, 1);
      alicePresses("Tab")(room, unitId);
      room.sync();
      await room.settle();
      const [copied] = liveTokens(alice.doc, unitId).map(({ id }) => id);
      const carry = structuralCarryOf(bob.view);
      if (carry === undefined) throw new Error("Bob's page has no carry");
      const NAMES = new Map([
        [x, "x"],
        [z, "z"],
        [copied, "x of Alice's copy"],
      ]);
      const before = () =>
        carry.log.characters(unitId).map((logged) => {
          const id =
            logged.before === null ? null : `${logged.before.client}:${logged.before.clock}`;
          return [logged.content, (id === null ? undefined : NAMES.get(id)) ?? id];
        });
      const holds = holding
        ? undefined
        : spyOn(AnswerSeries.prototype, "holdsRecord").mockReturnValue(false);
      try {
        room.reconnect(bob, "as ygo cuts it, its SyncStep2 held back");
        await endOfTask();
        const atFirst = before();
        room.disconnect(bob);
        const atClose = before();
        room.reconnect(bob);
        await room.settle();
        read = [atFirst, atClose, before()];
      } finally {
        holds?.mockRestore();
      }
    });
    return read;
  };
  test("in xdy Alice types z after x, which every page gets; while Bob is offline, he deletes d, and Alice deletes her z and Tabs; Bob reconnects, the answer as ygo cuts it, and his socket closes before its SyncStep2: his log holds its record of the first message, which deleted z, across the close, for the next series begins with what the dropped one recorded, so his d stands after z until the next connection's answer brings the delete, and after the x of Alice's copy, where the carry puts it, from then", async () => {
    expect(await neighbourOfD(true)).toEqual([
      [["d", "z"]],
      [["d", "z"]],
      [["d", "x of Alice's copy"]],
    ]);
  });
  test("in xdy Alice types z after x, which every page gets; while Bob is offline, he deletes d, and Alice deletes her z and Tabs; Bob reconnects, the answer as ygo cuts it, and his socket closes before its SyncStep2; his log records each message as it comes (a control): his d stands after x from the first message, across the close, and after the x of Alice's copy once the next connection's answer brings the delete", async () => {
    expect(await neighbourOfD(false)).toEqual([
      [["d", "x"]],
      [["d", "x"]],
      [["d", "x of Alice's copy"]],
    ]);
  });

  // Carol's item is her own, and her client is the highest, so ygo's cut takes her structs first
  // and her deletes of the item with the first of them, her q; her paste after it does not fit
  // that message, so the delete goes out before every message of Alice's copy. The item's block
  // ids are fixed and the clock starts at one moment, so two plays plan alike.
  const PASTE = "p".repeat(70_000);
  const CUT_OPTIONS = {
    author: SEED_AUTHOR,
    carol: true,
    clients: { alice: 2, bob: 3, carol: 4 },
    relay: "room" as const,
  };
  /**
   * The plans of every page, as `plansOf` reads them, once Bob reconnects with `answer`; what every
   * page and the server then read of the unit; and of the answer as ygo cuts it, how many
   * messages it has and which deletes Carol's item and which brings Alice's copy.
   */
  const pastedBeforeTheTab = async (answer: Answer) => {
    const read = { order: [] as number[], looks: [] as string[][], plans: [] as string[] };
    read.plans = await plansOf(() =>
      withRoom("- first\n- last\n", CUT_OPTIONS, async (room) => {
        setSystemTime(new Date("2026-12-01T00:00:00Z"));
        const { bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const { state } = carol.view;
        const [item] = parse("- xdy\n").child(0).toJSON().content;
        item.attrs.blockId = "carols-item";
        item.content[0].attrs.blockId = "carols-text";
        const at = 1 + state.doc.child(0).child(0).nodeSize;
        carol.view.dispatch(state.tr.insert(at, state.schema.nodeFromJSON(item)));
        room.sync();
        await room.settle();
        const unitId = textblockId(bob.view.state.doc, "xdy");
        expect(unitId).toBe("carols-text");
        const original = elementById(bob.doc, unitId)._item;
        if (original === null) throw new Error("Bob's unit has no item");
        expect(original.id.client).toBe(CUT_OPTIONS.clients.carol);
        room.disconnect(bob);
        deletesAt(bob.view, unitId, 1);
        typesAs(bob.view, unitId, 2, "Q", "human:bob");
        typesAs(carol.view, textblockId(carol.view.state.doc, "first"), 5, "q", "human:carol");
        typesAs(carol.view, textblockId(carol.view.state.doc, "last"), 4, PASTE, "human:carol");
        room.sync();
        await room.settle();
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        const messages = cutAsYgo(
          room.server,
          Y.encodeStateAsUpdate(room.server, Y.encodeStateVector(bob.doc)),
          bob.doc
        ).map((message) => Y.decodeUpdate(message));
        read.order = [
          messages.length,
          messages.findIndex(({ ds }) => Y.isDeleted(ds, original.id)),
          messages.findIndex(({ structs }) =>
            structs.some(
              (struct) =>
                struct instanceof Y.Item &&
                struct.parentSub === "blockId" &&
                struct.content.getContent()[0] === unitId
            )
          ),
        ];
        room.reconnect(bob, answer);
        await room.settle();
        read.looks = [...room.pages.map((page) => page.doc), room.server].map((doc) =>
          liveTokens(doc, unitId).map(({ look }) => describeLook(look))
        );
      })
    );
    return read;
  };
  /** Each plan, with how many pending records it keeps, how many it takes and how many units it carries. */
  const counted = (plans: readonly string[]) =>
    plans.map((plan) => {
      const { pending, taken, units } = JSON.parse(plan) as CarryPlan;
      return [pending.length, taken.length, units.length];
    });
  /** `plan` as it reads without the records it takes. */
  const untaken = (plan: string | undefined) =>
    plan === undefined ? undefined : JSON.stringify({ ...JSON.parse(plan), taken: [] });
  const READ = Array.from({ length: 4 }, () => ["x", "y", "Q (by human:bob)"]);
  const STEPS =
    "in first and last, Carol writes the item xdy after first, which every page gets; while Bob is offline, he deletes d and types Q at its end, Carol types q in first and pastes 70,000 letters into last, and Alice Tabs; Bob reconnects, the answer, over 64 KiB, as ygo cuts it into four messages, the first deleting Carol's item and the third bringing Alice's copy";
  test(`${STEPS}: Bob's page keeps the first's cut as a pending record, and reads the third with the series, which the replacement takes the record in, so it plans as from the answer in one frame: his d stays deleted and his Q stands once`, async () => {
    const cut = await pastedBeforeTheTab("as ygo cuts it");
    const one = await pastedBeforeTheTab("in one frame");
    expect(cut.order).toEqual([4, 0, 2]);
    expect(counted(cut.plans)).toEqual([
      [1, 0, 0],
      [0, 1, 1],
    ]);
    expect(one.plans).toHaveLength(1);
    expect(untaken(cut.plans[1])).toBe(untaken(one.plans[0]));
    expect([cut.looks, one.looks]).toEqual([READ, READ]);
  });
  test(`${STEPS}, each message read alone (a control): the third reads as the paste of the first's cut, and the record alone plans it as from the answer in one frame: his d stays deleted and his Q stands once`, async () => {
    let alone = { order: [] as number[], looks: [] as string[][], plans: [] as string[] };
    await withoutTheSeries(async () => {
      alone = await pastedBeforeTheTab("as ygo cuts it");
    });
    const one = await pastedBeforeTheTab("in one frame");
    expect(counted(alone.plans)).toEqual([
      [1, 0, 0],
      [0, 1, 1],
    ]);
    expect(untaken(alone.plans[1])).toBe(untaken(one.plans[0]));
    expect(alone.looks).toEqual(READ);
  });
  test(`${STEPS}, with the third reading the series and still pasting the record (a control): both carry his Q, which stands twice`, async () => {
    const pastes = ReplacedUnits.prototype.pasteInputs;
    const both = spyOn(ReplacedUnits.prototype, "pasteInputs").mockImplementation(function (
      this: ReplacedUnits
    ) {
      return pastes.call(this, new Set());
    });
    let cut = { order: [] as number[], looks: [] as string[][], plans: [] as string[] };
    try {
      cut = await pastedBeforeTheTab("as ygo cuts it");
    } finally {
      both.mockRestore();
    }
    expect(counted(cut.plans)).toEqual([
      [1, 0, 0],
      [0, 1, 2],
    ]);
    expect(cut.looks).toEqual(
      Array.from({ length: 4 }, () => ["x", "y", "Q (by human:bob)", "Q (by human:bob)"])
    );
  });
});

describe("what a dropped answer's series carries to the next connection: the next series begins with it, reads a delete with it as from the answer in one frame, takes in none of the live frames before the answer's marker, carries it again only past another drop, and drops it at its own end, or at the SyncStep2 of an answer that came with no marker", () => {
  const OPTIONS = {
    author: SEED_AUTHOR,
    carol: true,
    clients: CAROL_ALICE_BOB,
    relay: "room" as const,
  };
  const STEPS =
    "in xdy Bob deletes d while offline, and Alice Tabs; Bob reconnects, and his socket drops after the answer's first message, which brings Alice's copy";
  /** The seed, parsed once, so every play holds the same block ids. */
  let seeded: Node | undefined;
  const seed = () => {
    seeded ??= parse(listSeed("xdy", { last: true }));
    return seeded;
  };
  /**
   * Plays `STEPS`, then `rest`, and expects `text` on every page and the server; `oneFrame`
   * leaves the dropped answer out, so `rest` reconnects Bob once. The clock starts at one moment in
   * every play, so two plays log Bob's delete at one time.
   */
  const play =
    (
      rest: (room: Room, carol: Page, unitId: string) => Promise<void>,
      text: string,
      oneFrame = false
    ) =>
    () =>
      withRoom(seed(), OPTIONS, async (room) => {
        setSystemTime(new Date("2026-12-01T00:00:00Z"));
        const { bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xdy");
        room.disconnect(bob);
        deletesAt(bob.view, unitId, 1);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        if (!oneFrame) {
          room.reconnect(bob, "as ygo cuts it, the socket dropping after one");
          await room.settle();
        }
        await rest(room, carol, unitId);
        expectHeld(room, unitId, { text });
      });
  const inOneFrame = async (room: Room) => {
    room.reconnect(room.bob, "in one frame");
    await room.settle();
  };

  /** An Update with nothing in it, as a part or the SyncStep2 of an answer that brings nothing. */
  const NOTHING = Y.encodeStateAsUpdate(new Y.Doc());
  /**
   * Bob reconnects and the next answer never brings the delete: its SyncStep2 is held back, and
   * where `ends`, its last part comes without the delete, which ends the series. The delete then
   * comes as a live Update.
   */
  const withoutTheDelete = (ends: boolean) => async (room: Room) => {
    const held = room.reconnect(room.bob, "as ygo cuts it, its SyncStep2 held back");
    await endOfTask();
    if (ends) room.receive(room.bob, NOTHING, true);
    for (const update of held) room.receive(room.bob, update);
    await room.settle();
  };
  test(`${STEPS}; he reconnects, and the next connection's answer never brings the delete: its last part comes without the delete, which ends its series; what the dropped series carried went with that end, and the delete comes as a live Update in no series, read as today: his d comes back, planned as with each message read alone`, async () => {
    const read = await plansOf(play(withoutTheDelete(true), "xdy"));
    expect(read).toEqual(
      await plansOf(() => withoutTheSeries(play(withoutTheDelete(true), "xdy")))
    );
  });
  test(`${STEPS}; he reconnects, and the next connection's answer never brings the delete; nothing ends its series, and the delete comes as a live Update (a control): it reads with what the dropped series carried, his d stays deleted, planned as from the answer in one frame`, async () => {
    const open = await plansOf(play(withoutTheDelete(false), "xy"));
    expect(open).toEqual(await plansOf(play(inOneFrame, "xy", true)));
  });

  /** Carol types q at the end of the unit, which the room and Alice get; answers the update her page wrote. */
  const carolTypesQ = async (room: Room, carol: Page, unitId: string) => {
    const written: Uint8Array[] = [];
    const write = (update: Uint8Array) => written.push(update);
    carol.doc.on("update", write);
    typesAs(carol.view, unitId, 3, "q", "human:carol");
    carol.doc.off("update", write);
    room.sync();
    await room.settle();
    return Y.mergeUpdates(written);
  };
  /**
   * Of Alice's client and Carol's, the clock from which `page`'s series reads their clocks up to
   * the page's as added by its answer, and the page's clock: equal where it reads none so.
   */
  const reads = (page: Page) =>
    [CAROL_ALICE_BOB.alice, CAROL_ALICE_BOB.carol].map((client) => {
      const held = Y.getState(page.doc.store, client);
      return [page.series.addedFrom(client, held), held];
    });
  /** Runs `run`, adding to `landed` what `page`'s series reads right where a marker begins it. */
  const readsAtTheMarker = async (page: Page, landed: number[][][], run: () => Promise<void>) => {
    const open = AnswerSeries.prototype.opened;
    const marked = spyOn(AnswerSeries.prototype, "opened").mockImplementation(function (
      this: AnswerSeries,
      socket: unknown
    ) {
      open.call(this, socket);
      if (this === page.series) landed.push(reads(page));
    });
    try {
      await run();
    } finally {
      marked.mockRestore();
    }
  };
  const broadcastBeforeTheAnswer = (landed: number[][][]) =>
    play(async (room, carol, unitId) => {
      const { bob } = room;
      const broadcast = await carolTypesQ(room, carol, unitId);
      await readsAtTheMarker(bob, landed, async () => {
        room.reconnect(bob, "as ygo cuts it", undefined, () => {
          landed.push(reads(bob));
          room.receive(bob, broadcast);
        });
        await room.settle();
      });
    }, "xyq");
  test(`${STEPS}; while he is offline, Carol types q at the end of Alice's copy, which the room gets; he reconnects, and the room's broadcast of her q comes after his SyncStep1 and before the answer's marker: his window holds it, so his page holds none of it at the marker, the answer's series begins with the dropped series' kept set alone, and her q applies after the answer, where it integrates nothing: his d stays deleted and her q stands, planned as from the answer in one frame; with the window's hold lifted (a control), her q applies as it comes, before the marker`, async () => {
    const landed: number[][][] = [];
    const read = await plansOf(broadcastBeforeTheAnswer(landed));
    const [[[noneFrom, alice], [noneCarolFrom, carol]], [[aliceFrom], [carolFrom, carolThen]]] =
      landed;
    expect([noneFrom, noneCarolFrom]).toEqual([alice, carol]);
    expect(aliceFrom).toBeLessThan(alice);
    expect(carolThen).toBe(carol);
    expect(carolFrom).toBe(carolThen);
    expect(read).toEqual(
      await plansOf(
        play(
          async (room, carol, unitId) => {
            await carolTypesQ(room, carol, unitId);
            await inOneFrame(room);
          },
          "xyq",
          true
        )
      )
    );
    const unheld: number[][][] = [];
    await withoutTheHold(broadcastBeforeTheAnswer(unheld));
    const [[, [, carolBefore]], [, [, carolAtTheMarker]]] = unheld;
    expect(carolAtTheMarker).toBeGreaterThan(carolBefore);
  });
  test(`${STEPS}; while he is offline, Carol types q at the end of Alice's copy, which the room gets; he reconnects, and the answer's first message brings her q, with no broadcast before it (a control): the same plans as with the broadcast before the answer's marker`, async () => {
    const answered = await plansOf(
      play(async (room, carol, unitId) => {
        await carolTypesQ(room, carol, unitId);
        room.reconnect(room.bob);
        await room.settle();
      }, "xyq")
    );
    expect(answered).toEqual(await plansOf(broadcastBeforeTheAnswer([])));
  });

  /**
   * Bob reconnects to a process that writes no marker; then he goes offline and reconnects to one
   * that writes it. Adds to `landed` what that series reads where the marker begins it. Where
   * `told` is false, a control, the page's series is told of none of the first answer's messages,
   * so its SyncStep2 ends neither the kept set's wait nor that answer's record.
   */
  const unmarkedThenMarked = (landed: number[][][], told = true) =>
    play(async (room) => {
      const silent = told
        ? undefined
        : spyOn(AnswerSeries.prototype, "arriving").mockImplementation(() => {});
      try {
        await withoutTheMarker(async () => {
          room.reconnect(room.bob);
          await room.settle();
        });
      } finally {
        silent?.mockRestore();
      }
      room.disconnect(room.bob);
      await readsAtTheMarker(room.bob, landed, async () => {
        room.reconnect(room.bob);
        await room.settle();
      });
    }, "xdy");
  const UNMARKED = `${STEPS}; he reconnects to a server process that writes no marker, whose answer comes in no series, read alone, as at main, so his d comes back; he goes offline, and reconnects to a process that writes the marker`;
  test(`${UNMARKED}: the first answer's SyncStep2 ended the kept set's wait and dropped it, so the marked series begins with nothing`, async () => {
    const landed: number[][][] = [];
    await unmarkedThenMarked(landed)();
    const [[[aliceFrom, alice]]] = landed;
    expect(aliceFrom).toBe(alice);
  });
  test(`${UNMARKED}, with the series told of none of that answer's messages, so its SyncStep2 ends neither the kept set's wait nor that answer's record (a control): the marked series begins with the copy the dropped answer brought, which an older answer has since read`, async () => {
    const landed: number[][][] = [];
    await unmarkedThenMarked(landed, false)();
    const [[[aliceFrom, alice]]] = landed;
    expect(aliceFrom).toBeLessThan(alice);
  });

  /**
   * Carol types q in first, which the room gets; Bob reconnects, and his socket drops after that
   * answer's first message, which brings her q.
   */
  const dropsAgain = async (room: Room, carol: Page) => {
    typesAs(carol.view, textblockId(carol.view.state.doc, "first"), 5, "q", "human:carol");
    room.sync();
    await room.settle();
    room.reconnect(room.bob, "as ygo cuts it, the socket dropping after one");
    await room.settle();
  };
  const third = (landed: number[][][]) =>
    play(async (room, carol) => {
      await dropsAgain(room, carol);
      await readsAtTheMarker(room.bob, landed, async () => {
        room.reconnect(room.bob);
        await room.settle();
      });
    }, "xy");
  test(`${STEPS}; while he is offline, Carol types q in first; he reconnects, and his socket drops again after that answer's first message, which brings her q; he reconnects a third time, and that answer brings the delete alone: the third series begins with what both dropped series recorded, Alice's copy and Carol's q, and his d stays deleted, planned as from the answer in one frame`, async () => {
    const landed: number[][][] = [];
    const read = await plansOf(third(landed));
    const [[[aliceFrom, alice], [carolFrom, carol]]] = landed;
    expect(aliceFrom).toBeLessThan(alice);
    expect(carolFrom).toBeLessThan(carol);
    expect(read).toEqual(
      await plansOf(
        play(
          async (room, carol) => {
            typesAs(carol.view, textblockId(carol.view.state.doc, "first"), 5, "q", "human:carol");
            room.sync();
            await room.settle();
            await inOneFrame(room);
          },
          "xy",
          true
        )
      )
    );
  });
  test(`${STEPS}; while he is offline, Carol types q in first; he reconnects, and his socket drops again after that answer's first message, which brings her q; he reconnects a third time, and that answer brings the delete alone, with what each series recorded dropped at its socket's close (a control): his d comes back, planned as with each message read alone`, async () => {
    const read = await plansOf(() =>
      withoutTheKeptSet(
        play(async (room, carol) => {
          await dropsAgain(room, carol);
          room.reconnect(room.bob);
          await room.settle();
        }, "xdy")
      )
    );
    expect(read).toEqual(
      await plansOf(() =>
        withoutTheSeries(
          play(async (room, carol) => {
            await dropsAgain(room, carol);
            room.reconnect(room.bob);
            await room.settle();
          }, "xdy")
        )
      )
    );
  });

  /** What Carol does to Alice's copy while Bob is offline, and the unit's text after it, his d deleted. */
  const EDITS = [
    ["deletes y", (carol: Page, unitId: string) => deletesAt(carol.view, unitId, 2), "x", "xd"],
    [
      "types Y over y",
      (carol: Page, unitId: string) => writesOver(carol.view, unitId, "Y", 2, 3),
      "xY",
      "xdY",
    ],
  ] as const;
  for (const [edit, write, text, alone] of EDITS) {
    const editsTheCopy = async (room: Room, carol: Page, unitId: string) => {
      write(carol, unitId);
      room.sync();
      await room.settle();
    };
    test(`${STEPS}; while he is offline, Carol ${edit} in Alice's copy, which the room gets; he reconnects, and the answer brings her edit with the delete of the item Alice replaced: what the dropped series carried, part of it now deleted, reads with the answer as from the answer in one frame: ${text}, planned as from the answer in one frame`, async () => {
      const reconnects = async (room: Room, carol: Page, unitId: string) => {
        await editsTheCopy(room, carol, unitId);
        room.reconnect(room.bob);
        await room.settle();
      };
      const read = await plansOf(play(reconnects, text));
      expect(read).toEqual(
        await plansOf(
          play(
            async (room, carol, unitId) => {
              await editsTheCopy(room, carol, unitId);
              await inOneFrame(room);
            },
            text,
            true
          )
        )
      );
    });
    test(`${STEPS}; while he is offline, Carol ${edit} in Alice's copy, which the room gets; he reconnects, and the answer brings her edit with the delete of the item Alice replaced, with what the dropped series recorded dropped at its socket's close (a control): ${alone}, his d back, planned as with each message read alone`, async () => {
      const reconnects = async (room: Room, carol: Page, unitId: string) => {
        await editsTheCopy(room, carol, unitId);
        room.reconnect(room.bob);
        await room.settle();
      };
      const read = await plansOf(() => withoutTheKeptSet(play(reconnects, alone)));
      expect(read).toEqual(await plansOf(() => withoutTheSeries(play(reconnects, alone))));
    });
  }
});

describe("where the answer begins: ygo joins a reconnecting page's socket to the room's broadcasts as it opens, so another writer's live Update can come after the page's SyncStep1 and before the answer; the server writes its answer-start marker right before the answer's first part, so the page holds such an Update and applies it after the answer's series, alone, and a server that writes no marker leaves every message of the answer held to its SyncStep2 and read alone with no carry for an element it deletes, as at main; after a drop mid-answer the page drops such an Update, and the next answer brings it", () => {
  const OPTIONS = {
    author: SEED_AUTHOR,
    carol: true,
    clients: CAROL_ALICE_BOB,
    relay: "room" as const,
  };
  /** The seeds, each parsed once, so every play of one holds the same block ids. */
  const seeds = new Map<string, Node>();
  const seed = (unitText: string) => {
    const parsed = seeds.get(unitText) ?? parse(listSeed(unitText, { last: true }));
    seeds.set(unitText, parsed);
    return parsed;
  };
  /** Of every page and the server, the unit's looks. */
  const looksOf = (room: Room, unitId: string) =>
    [...room.pages.map((page) => page.doc), room.server].map((doc) =>
      liveTokens(doc, unitId).map(({ look }) => describeLook(look))
    );

  /**
   * In xdy Bob deletes d while offline, and Alice Tabs; then `reconnects`, and every page and the
   * server read `text`; the server writes the answer-start marker unless `marker` is false.
   */
  const play =
    (reconnects: (room: Room, carol: Page) => Promise<void>, text: string, marker = true) =>
    () =>
      withRoom(seed("xdy"), { ...OPTIONS, marker }, async (room) => {
        setSystemTime(new Date("2026-12-01T00:00:00Z"));
        const { bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xdy");
        room.disconnect(bob);
        deletesAt(bob.view, unitId, 1);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        await reconnects(room, carol);
        expectHeld(room, unitId, { text });
      });
  /** Carol types q at the end of last, which the room gets; answers the update her page wrote. */
  const carolTypesQ = async (room: Room, carol: Page) => {
    const q = writtenBy(carol.doc, () =>
      typesAs(carol.view, textblockId(carol.view.state.doc, "last"), 4, "q", "human:carol")
    );
    room.sync();
    await room.settle();
    return q;
  };
  /** Bob reconnects, and the room's broadcast of Carol's q comes before the answer's marker. */
  const broadcastFirst = async (room: Room, carol: Page) => {
    const broadcast = await carolTypesQ(room, carol);
    room.reconnect(room.bob, "as ygo cuts it", undefined, () => {
      room.receive(room.bob, broadcast);
    });
    await room.settle();
  };
  const inOneFrame = async (room: Room, carol: Page) => {
    await carolTypesQ(room, carol);
    room.reconnect(room.bob, "in one frame");
    await room.settle();
  };
  const BROADCAST =
    "in xdy Bob deletes d while offline, and Alice Tabs; Carol types q in last, which the room gets; Bob reconnects, and the room's broadcast of her q comes after his SyncStep1 and before the answer";
  test(`${BROADCAST}'s marker, which begins the series: his window holds the q and applies it after the answer, read alone, and the answer's parts read as its series; his d stays deleted, planned as from the answer in one frame`, async () => {
    const read = await plansOf(play(broadcastFirst, "xy"));
    expect(read).toEqual(await plansOf(play(inOneFrame, "xy")));
  });
  test(`${BROADCAST}, from a server that writes no marker (a control): his window holds every message to the SyncStep2 and reads each alone, with no carry for the item, as at main: his d comes back, planned as with each message read alone`, async () => {
    const read = await plansOf(play(broadcastFirst, "xdy", false));
    expect(read).toEqual(await plansOf(() => withoutTheSeries(play(broadcastFirst, "xdy"))));
  });

  // An Update that comes after the page's SyncStep1 and before the answer's marker waits in the
  // window and applies after the answer's series. Bob types y at the end of ab and deletes it;
  // Alice sees his delete before her Tab, or, in the eighth case, does not, so her copy holds his
  // y. Then she types y at the end of her copy.
  type Residual = "V1" | "V2" | "C1" | "C2";
  const residual = async (variant: Residual, sees: boolean) => {
    let looks: string[][] = [];
    const plans = await plansOf(() =>
      withRoom(seed("ab"), OPTIONS, async (room) => {
        setSystemTime(new Date("2026-12-01T00:00:00Z"));
        const { alice, bob } = room;
        const unitId = textblockId(bob.view.state.doc, "ab");
        typesAs(bob.view, unitId, 2, "y", "human:bob");
        room.sync();
        await room.settle();
        if (!sees) room.disconnect(bob);
        deletesAt(bob.view, unitId, 2);
        room.sync();
        await room.settle();
        if (sees) room.disconnect(bob);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        if (variant === "V1" || variant === "V2") {
          room.reconnect(bob, "as ygo cuts it, the socket dropping after one");
          await room.settle();
        }
        const y = writtenBy(alice.doc, () =>
          typesAs(alice.view, unitId, sees ? 2 : 3, "y", "human:alice")
        );
        if (variant === "V1" || variant === "C1") room.send(alice);
        if (variant === "C1" || variant === "C2") {
          room.reconnect(bob, "in one frame");
          if (variant === "C2") room.send(alice);
        } else {
          room.reconnect(bob, "as ygo cuts it", undefined, () => {
            if (variant === "V1") room.receive(bob, y);
            else room.send(alice);
          });
        }
        await room.settle();
        looks = looksOf(room, unitId);
      })
    );
    return { looks, plans };
  };
  const look = (...letters: string[]) => Array.from({ length: 4 }, () => letters);
  const HERS = look("a (by human:seed)", "b (by human:seed)", "y (by human:alice)");
  const BOTH = look(
    "a (by human:seed)",
    "b (by human:seed)",
    "y (by human:bob)",
    "y (by human:alice)"
  );
  /** Alice's copy of Bob's y, which her copy holds in the eighth case. */
  const HIS_COPY = {
    id: { client: CAROL_ALICE_BOB.alice, clock: 9 },
    kind: "fresh-character",
    length: 1,
  };
  /** What every surface reads, and the deletes of each plan Bob's page makes. */
  interface Read {
    readonly looks: readonly (readonly string[])[];
    readonly deletes: readonly unknown[];
  }
  const readOf = (variant: Residual, sees: boolean): Promise<Read> =>
    residual(variant, sees).then(({ looks, plans }) => ({
      looks,
      deletes: plans.map((plan) => JSON.parse(plan).deletes),
    }));
  const DROP =
    "Bob reconnects, and his socket drops after the answer's first part, which brings her copy; Alice types y at the end of her copy";
  const VARIANTS = [
    [
      "V1",
      `${DROP}, and the room applies it; Bob reconnects, and its broadcast reaches him after his SyncStep1 and before the answer's marker: his window holds it and applies it after the answer, which repeats it`,
      "C1",
    ],
    [
      "V2",
      `${DROP}; Bob reconnects, the room encodes his answer and then applies her y, and its broadcast reaches him after his SyncStep1 and before the answer's marker: his window holds it and applies it after the answer, which lacks it`,
      "C2",
    ],
    [
      "C1",
      "Alice types y at the end of her copy, which the room gets; Bob reconnects, and the answer brings her copy and her y in one frame (a control)",
      undefined,
    ],
    [
      "C2",
      "Alice types y at the end of her copy; Bob reconnects, the answer brings her copy in one frame, and her y comes after it as a live Update (a control)",
      undefined,
    ],
  ] as const;
  /**
   * Each shape: whether Alice saw Bob's delete, its steps, what every surface and Bob's page read
   * after a drop (V1, V2), and in one frame (C1, C2), with each reading in words, and, where the
   * window's hold decides it, what they read after a drop with that hold lifted, a control.
   */
  const SHAPES: readonly (readonly [
    boolean,
    string,
    Read,
    string,
    Read,
    string,
    (readonly [Read, string])?,
  ])[] = [
    [
      true,
      "in ab Bob types y at the end and deletes it, which every page gets; while he is offline, Alice Tabs",
      { looks: HERS, deletes: [] },
      "her y stands on every page and the server, and his page deletes nothing, as at main",
      { looks: HERS, deletes: [] },
      "her y stands on every page and the server, and his page deletes nothing, as at main",
    ],
    [
      false,
      "in ab Bob types y at the end, which every page gets; while he is offline, he deletes it, and Alice Tabs, so her copy holds his y",
      { looks: HERS, deletes: [[HIS_COPY]] },
      "her y no longer parts the kept copy's clocks from the page's, so the answer's series reads with the kept set as one frame: his page deletes her copy of his y, and her y stands on every page and the server",
      { looks: HERS, deletes: [[HIS_COPY]] },
      "his page deletes her copy of his y, and her y stands on every page and the server",
      [
        { looks: BOTH, deletes: [] },
        "with the window's hold lifted (a control), her y applies as it comes and parts the kept copy's clocks from the page's: his page deletes nothing, and his y comes back beside her y on every page and the server",
      ],
    ],
  ];
  for (const [sees, shape, dropped, droppedReading, oneFrame, oneFrameReading, unheld] of SHAPES) {
    for (const [variant, steps, control] of VARIANTS) {
      const reading = control === undefined ? oneFrameReading : droppedReading;
      const holdLifted = control === undefined ? undefined : unheld;
      test(`${shape}; ${steps}: ${reading}${control === undefined ? "" : `; its control reads ${oneFrameReading}`}${holdLifted === undefined ? "" : `; ${holdLifted[1]}`}`, async () => {
        const read = await readOf(variant, sees);
        expect(read).toEqual(control === undefined ? oneFrame : dropped);
        if (control !== undefined) expect(await readOf(control, sees)).toEqual(oneFrame);
        if (holdLifted !== undefined) {
          expect(await withoutTheHold(() => readOf(variant, sees))).toEqual(holdLifted[0]);
        }
      });
    }
  }

  /**
   * In xdy Bob deletes d while offline, and Alice Tabs. Carol types q after d: into Alice's copy,
   * or, offline since before the Tab, into the element Alice replaced, and then reconnects. Where
   * `dropped`, Bob's socket first drops after the answer's first part; he reconnects, the room
   * encodes his answer and then gets her q, whose broadcast reaches him after his SyncStep1 and
   * before the answer's marker. Else he reconnects, the answer in one frame, and her q comes after
   * it, with the `MarkerAndCarry` controls. Answers what every page and the server read.
   */
  const carolTypesQAfterD = async (
    intoCopy: boolean,
    dropped: boolean,
    { carry = true, marker = true }: MarkerAndCarry = {}
  ) => {
    let looks: string[][] = [];
    await withRoom(seed("xdy"), { ...OPTIONS, marker }, async (room) => {
      setSystemTime(new Date("2026-12-01T00:00:00Z"));
      if (!carry) carryOff(room);
      const { bob, carol } = room;
      if (carol === undefined) throw new Error("the room has no Carol");
      const unitId = textblockId(bob.view.state.doc, "xdy");
      room.disconnect(bob);
      deletesAt(bob.view, unitId, 1);
      if (!intoCopy) room.disconnect(carol);
      alicePresses("Tab")(room, unitId);
      room.sync();
      await room.settle();
      const carolTypesQ = () => {
        typesAs(carol.view, unitId, 2, "q", "human:carol");
        if (intoCopy) room.send(carol);
        else room.reconnect(carol, "in one frame");
      };
      if (dropped) {
        room.reconnect(bob, "as ygo cuts it, the socket dropping after one");
        await room.settle();
        room.reconnect(bob, "as ygo cuts it", undefined, carolTypesQ);
      } else {
        room.reconnect(bob, "in one frame");
        carolTypesQ();
      }
      await room.settle();
      room.sync();
      await room.settle();
      looks = looksOf(room, unitId);
    });
    return looks;
  };
  const XQY = look("x (by human:seed)", "q (by human:carol)", "y (by human:seed)");
  const XDQY = look(
    "x (by human:seed)",
    "d (by human:seed)",
    "q (by human:carol)",
    "y (by human:seed)"
  );
  const XDY = look("x (by human:seed)", "d (by human:seed)", "y (by human:seed)");
  const INTO = [
    [
      true,
      "in xdy Bob deletes d while offline, and Alice Tabs",
      "Carol types q after d in Alice's copy, the replacement",
    ],
    [
      false,
      "in xdy Bob deletes d while offline, and Alice Tabs while Carol is offline",
      "Carol types q after d in the element Alice replaced, which her page still holds, and reconnects",
    ],
  ] as const;
  for (const [intoCopy, shape, carolTypes] of INTO) {
    test(`${shape}; Bob reconnects to a server process that writes no marker, and his socket drops after the answer's first part, which brings Alice's copy; Bob reconnects, the room encodes his answer, ${carolTypes}, so the room gets her q, and its broadcast reaches him after his SyncStep1 and before the answer: his window holds it with that answer's parts and applies them at the SyncStep2, each read alone with no carry for the item they replace${intoCopy ? "" : ", and so does Carol's page with the answer to her own reconnect"}: every page and the server read ${intoCopy ? "xdqy, as at main: his d comes back" : "xdy, as at main: his d comes back, and her q is lost"}`, async () => {
      const read = await carolTypesQAfterD(intoCopy, true, { marker: false });
      expect(read).toEqual(intoCopy ? XDQY : XDY);
      expect(read).toEqual(
        await carolTypesQAfterD(intoCopy, true, { carry: false, marker: false })
      );
    });
    test(`${shape}; Bob reconnects, and his socket drops after the answer's first part, which brings Alice's copy; Bob reconnects, the room encodes his answer, ${carolTypes}, so the room gets her q, and its broadcast reaches him after his SyncStep1 and before the answer's marker: his window holds it and applies it after the answer, with its base: every page and the server read xqy, as its control reads`, async () => {
      const read = await carolTypesQAfterD(intoCopy, true);
      expect(read).toEqual(XQY);
      expect(read).toEqual(await carolTypesQAfterD(intoCopy, false));
    });
    test(`${shape}; Bob reconnects, and the answer comes in one frame; ${carolTypes}, so her q comes after the answer as a live Update (a control): every page and the server read xqy`, async () => {
      expect(await carolTypesQAfterD(intoCopy, false)).toEqual(XQY);
    });
  }
});

describe("the join window: ygo joins a reconnecting page's socket to the room's broadcasts as it opens, so another writer's replacement can reach the page before the answer that brings what it was built on; the page holds every Update of that socket from its open, and after a marked answer applies each alone, so the window reads as the answer in one frame and a frame the room applied after its encode reads with its base; with no marker it applies them at the answer's SyncStep2 with no carry for an element they delete, as at main; a close or the next open drops them, and the next answer brings them", () => {
  const OPTIONS = { author: SEED_AUTHOR, clients: CAROL_ALICE_BOB, relay: "room" as const };
  /**
   * Runs `deliver` with what it hands Bob's page applied as it comes and read alone with no carry
   * for an element it deletes, as the series reads a frame that a window with no marker held
   * (`AnswerSeries.suppresses`), a control.
   */
  const alone = (deliver: () => void): void => {
    const read = spyOn(AnswerSeries.prototype, "suppresses").mockReturnValue(true);
    const hold = spyOn(AnswerSeries.prototype, "takes").mockReturnValue(false);
    try {
      deliver();
    } finally {
      hold.mockRestore();
      read.mockRestore();
    }
  };

  /**
   * In xmy Bob types k at the end, which every page gets; while he is offline he types Q after it,
   * and Alice deletes his k and Tabs. The room gets her delete and her Tab, or, where
   * `deleteAlone`, her delete alone, her page holding the Tab; then `reconnects` brings Bob back,
   * handed the room and the update of her Tab, with the `MarkerAndCarry` controls. Answers what
   * every page and the server read of the unit.
   */
  const kTabbed = async (
    deleteAlone: boolean,
    reconnects: (room: Room, tab: Uint8Array) => void,
    { carry = true, marker = true }: MarkerAndCarry = {}
  ): Promise<string[]> => {
    let read: string[] = [];
    await withRoom(parse(listSeed("xmy", { last: true })), { ...OPTIONS, marker }, async (room) => {
      setSystemTime(new Date("2026-12-01T00:00:00Z"));
      if (!carry) carryOff(room);
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "xmy");
      typesAs(bob.view, unitId, 3, "k", "human:bob");
      room.sync();
      await room.settle();
      room.disconnect(bob);
      typesAs(bob.view, unitId, 4, "Q", "human:bob");
      deletesAt(alice.view, unitId, 3);
      if (deleteAlone) room.send(alice);
      const tab = writtenBy(alice.doc, () => alicePresses("Tab")(room, unitId));
      if (!deleteAlone) room.send(alice);
      reconnects(room, tab);
      await room.settle();
      read = textsOf(room, unitId);
    });
    return read;
  };

  type KDelivery =
    | "before his SyncStep1"
    | "after his SyncStep1"
    | "after his SyncStep1, applied past the encode"
    | "in one frame, nothing before it";
  type KMode = "holding" | "today" | "read alone" | "main";
  /**
   * In xmy Bob types k at the end, which every page gets; while he is offline he types Q after it,
   * and Alice deletes his k and Tabs. Bob reconnects to a server process that writes the marker
   * unless `marker` is false, and her Tab reaches him as `delivery` says: the room applied her
   * delete and her Tab before it encoded his answer, and broadcasts her Tab before or after his
   * SyncStep1; or it applied her Tab after the encode, which brings her delete alone, and
   * broadcasts it after his SyncStep1; or the answer comes in one frame with nothing before it.
   * In `mode` the page holds as it does, reads every frame as it comes ("today"), reads her Tab
   * alone with no carry for the element it replaces ("read alone"), or carries nothing ("main").
   * Answers what every page and the server read of the unit.
   */
  const kRow = (delivery: KDelivery, mode: KMode, marker = true): Promise<string[]> => {
    const pastTheEncode = delivery === "after his SyncStep1, applied past the encode";
    const play = () =>
      kTabbed(
        pastTheEncode,
        (room, tab) => {
          const { alice, bob } = room;
          const handed = () => (pastTheEncode ? room.send(alice) : room.receive(bob, tab));
          const broadcast = () => (mode === "read alone" ? alone(handed) : handed());
          if (delivery === "in one frame, nothing before it") room.reconnect(bob, "in one frame");
          else if (delivery === "before his SyncStep1") {
            room.reconnect(bob, "as ygo cuts it", undefined, undefined, broadcast);
          } else room.reconnect(bob, "as ygo cuts it", undefined, broadcast);
        },
        { carry: mode !== "main", marker }
      );
    return mode === "today" ? withoutTheHold(play) : play();
  };
  const everywhere = (text: string) => [text, text, text];
  const K =
    "in xmy Bob types k at the end, which every page gets; while he is offline he types Q after it, and Alice deletes his k and Tabs";
  test(`${K}; Bob reconnects, and the room, which applied her Tab after it encoded his answer, which brings her delete of k, broadcasts the Tab after his SyncStep1: his page holds it and applies it after the marked answer, read alone with what it was built on, so his k stays deleted and his Q is carried: xmyQ; read as it came, before the answer (a control), k and Q both stand past the copy's evidence and are carried: xmykQ, where main reads xmy; read alone with no carry for the item it replaces (a control), Q is lost too: xmy`, async () => {
    const delivery = "after his SyncStep1, applied past the encode";
    expect(await kRow(delivery, "holding")).toEqual(everywhere("xmyQ"));
    expect(await kRow(delivery, "today")).toEqual(everywhere("xmykQ"));
    expect(await kRow(delivery, "read alone")).toEqual(everywhere("xmy"));
    expect(await kRow(delivery, "main")).toEqual(everywhere("xmy"));
  });
  for (const delivery of ["before his SyncStep1", "after his SyncStep1"] as const) {
    test(`${K}; Bob reconnects, and the room, which applied her delete and her Tab before it encoded his answer, broadcasts the Tab ${delivery}: his page holds it, the marked answer reads her delete and her Tab as one frame, and the held Tab integrates nothing after it: xmykQ, as the answer in one frame with nothing before it, the stated comeback where her delete reaches the page in one frame with her copy, and as today's carry; read alone with no carry for the item it replaces (a control): xmy`, async () => {
      const read = await kRow(delivery, "holding");
      expect(read).toEqual(everywhere("xmykQ"));
      expect(read).toEqual(await kRow("in one frame, nothing before it", "holding"));
      expect(await kRow(delivery, "today")).toEqual(read);
      expect(await kRow(delivery, "read alone")).toEqual(everywhere("xmy"));
    });
    test(`${K}; Bob reconnects to a server process that writes no marker, and the room, which applied her delete and her Tab before it encoded his answer, broadcasts the Tab ${delivery}: his page holds it with the answer's parts, which it cannot tell from a live Update, and applies them at the SyncStep2 with no carry for the item they replace: xmy, as at main; read as it came (a control), k and Q are carried: xmykQ`, async () => {
      const read = await kRow(delivery, "holding", false);
      expect(read).toEqual(everywhere("xmy"));
      expect(read).toEqual(await kRow(delivery, "main", false));
      expect(await kRow(delivery, "today", false)).toEqual(everywhere("xmykQ"));
    });
  }
  /**
   * The k shape on a server process that writes no marker, which relays a copy of a peer's marker
   * to Bob: the room applied her delete and her Tab before it encoded his answer, and the copy
   * reaches him `when` says, with the room's broadcast of her Tab after his SyncStep1 and after
   * the copy.
   */
  const relayedK = (when: "before the answer" | "after the SyncStep2") =>
    kTabbed(
      false,
      (room, tab) => {
        const { bob } = room;
        room.reconnect(bob, "as ygo cuts it", undefined, () => {
          if (when === "before the answer") bob.series.marked(bob.socket);
          room.receive(bob, tab);
        });
        if (when === "after the SyncStep2") bob.series.marked(bob.socket);
      },
      { marker: false }
    );
  test(`${K}; Bob reconnects to a server process that writes no marker, and the room, which applied her delete and her Tab before it encoded his answer, relays a copy of a peer's marker after his SyncStep1 and before the answer, and then broadcasts her Tab: his SyncStep1 is unanswered, so the copy begins a series, which reads her Tab and the answer's parts, which bring it again, as one answer: his k, which Alice saw and deleted, comes back, and his k and Q each stand twice, xmykQkQ, worse than main's xmy, the residual of a previous-release process; with the copy after the SyncStep2 (a control of its timing; the guard's own rows relay one after the answer with every marker counted), his page holds the Tab with the answer's parts and applies them at the SyncStep2 with no carry for the item: xmy, as at main`, async () => {
    expect(await relayedK("before the answer")).toEqual(everywhere("xmykQkQ"));
    const control = await relayedK("after the SyncStep2");
    expect(control).toEqual(everywhere("xmy"));
    expect(control).toEqual(await kRow("after his SyncStep1", "main", false));
  });

  type End =
    | "his socket's close before the marker"
    | "his socket's close after the answer's first part"
    | "the open of his next socket before the stalled one's close";
  /**
   * In xy Bob types Q at the end while offline, and Alice Tabs, which the room gets. Bob
   * reconnects, and the room's broadcast of her Tab reaches him after his SyncStep1 and before the
   * answer's marker, held in his window; the window ends at `end`, and Bob reconnects again. Where
   * `readAlone`, her Tab applies at that end, read alone with no carry for the item it replaces, as
   * the series reads a frame a window with no marker held (a control). Answers what every page and
   * the server read of the unit.
   */
  const dropRow = async (end: End, readAlone = false): Promise<string[]> => {
    let read: string[] = [];
    await withRoom(parse(listSeed("xy", { last: true })), OPTIONS, async (room) => {
      setSystemTime(new Date("2026-12-01T00:00:00Z"));
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "xy");
      room.disconnect(bob);
      typesAs(bob.view, unitId, 2, "Q", "human:bob");
      const tab = writtenBy(alice.doc, () => alicePresses("Tab")(room, unitId));
      room.sync();
      await room.settle();
      const atTheEnd = () => {
        if (readAlone) alone(() => room.receive(bob, tab));
      };
      const held = () => {
        if (!readAlone) room.receive(bob, tab);
      };
      if (end === "his socket's close before the marker") {
        bob.socket = {};
        bob.series.socketOpened(bob.socket);
        bob.series.syncStep1Written(bob.socket);
        held();
        room.disconnect(bob);
        atTheEnd();
        room.reconnect(bob);
      } else if (end === "his socket's close after the answer's first part") {
        room.reconnect(bob, "as ygo cuts it, the socket dropping after one", undefined, held);
        atTheEnd();
        room.reconnect(bob);
      } else {
        room.reconnect(bob, "as ygo cuts it, the socket stalling after one", undefined, held);
        const stalled = bob.socket;
        room.reconnect(
          bob,
          "as ygo cuts it",
          undefined,
          () => bob.series.socketClosed(stalled),
          atTheEnd
        );
      }
      await room.settle();
      read = textsOf(room, unitId);
    });
    return read;
  };
  for (const end of [
    "his socket's close before the marker",
    "his socket's close after the answer's first part",
    "the open of his next socket before the stalled one's close",
  ] as const) {
    test(`in xy Bob types Q at the end while offline, and Alice Tabs, which the room gets; Bob reconnects, and the room's broadcast of her Tab reaches him after his SyncStep1 and before the marker, held in his window; ${end} drops it, unapplied, and the next answer brings it as one frame with the rest: his Q is carried, xyQ, nothing lost and nothing applied twice; with her Tab applied at that end with no carry for the item it replaces (a control), his Q is lost: xy`, async () => {
      expect(await dropRow(end)).toEqual(everywhere("xyQ"));
      expect(await dropRow(end, true)).toEqual(everywhere("xy"));
    });
  }

  /**
   * In xy Bob reconnects to a server process that writes the marker unless `marker` is false, and
   * the answer ends; live after it, he types Q at the end, which Alice does not get, and Alice
   * Tabs. Where `extended`, her Tab reads alone with no carry for the item it replaces, as a frame
   * a window with no marker held reads, as if the window ran past the answer's end (a control).
   * Answers what every page and the server read of the unit.
   */
  const afterTheWindow = async (marker: boolean, extended = false): Promise<string[]> => {
    let read: string[] = [];
    await withRoom(parse(listSeed("xy", { last: true })), { ...OPTIONS, marker }, async (room) => {
      setSystemTime(new Date("2026-12-01T00:00:00Z"));
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "xy");
      room.disconnect(bob);
      room.reconnect(bob);
      await room.settle();
      typesAs(bob.view, unitId, 2, "Q", "human:bob");
      alicePresses("Tab")(room, unitId);
      if (extended) alone(() => room.send(alice));
      else room.send(alice);
      await room.settle();
      read = textsOf(room, unitId);
    });
    return read;
  };
  for (const [marker, ends] of [
    [true, "after the marked series ends"],
    [false, "after the SyncStep2 of an answer that came with no marker"],
  ] as const) {
    test(`in xy Bob reconnects, and his window ends ${ends}; live after it, he types Q at the end, which Alice does not get, and Alice Tabs: his page holds nothing, and her Tab carries his Q: xyQ; with the window's reading run past its end (a control), his Q is lost: xy`, async () => {
      expect(await afterTheWindow(marker)).toEqual(everywhere("xyQ"));
      expect(await afterTheWindow(marker, true)).toEqual(everywhere("xy"));
    });
  }

  /**
   * In xy Bob types Q at the end while offline, and Alice Tabs, which the room gets. Bob
   * reconnects to a server process that writes no marker, and the answer's SyncStep2 never comes;
   * the page's clock runs past `ANSWER_BOUND_MS` from his SyncStep1, where `bounded`. Then Alice
   * types z at the end of last, which reaches him live, and the held-back SyncStep2 comes. Answers
   * what Bob's page reads of the unit and of last, then what every surface reads of both.
   */
  const stalled = async (bounded: boolean) => {
    let bobs: string[] = [];
    let surfaces: string[][] = [];
    const unbounded = bounded
      ? undefined
      : spyOn(AnswerSeries.prototype, "overdue").mockImplementation(() => {});
    try {
      await withRoom(
        parse(listSeed("xy", { last: true })),
        { ...OPTIONS, marker: false },
        async (room) => {
          setSystemTime(new Date("2026-12-01T00:00:00Z"));
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "xy");
          const lastId = textblockId(bob.view.state.doc, "last");
          room.disconnect(bob);
          typesAs(bob.view, unitId, 2, "Q", "human:bob");
          alicePresses("Tab")(room, unitId);
          room.sync();
          await room.settle();
          const heldBack = pastTheBound(() =>
            room.reconnect(bob, "as ygo cuts it, its SyncStep2 held back")
          );
          typesAs(alice.view, lastId, 4, "z", "human:alice");
          room.send(alice);
          bobs = [textOf(elementById(bob.doc, unitId)), textOf(elementById(bob.doc, lastId))];
          for (const message of heldBack) room.receive(bob, message, true);
          await room.settle();
          surfaces = [textsOf(room, unitId), textsOf(room, lastId)];
        }
      );
    } finally {
      unbounded?.mockRestore();
    }
    return { bobs, surfaces };
  };
  test(`in xy Bob types Q at the end while offline, and Alice Tabs; Bob reconnects to a server process that writes no marker, and the answer's SyncStep2 does not come within ${ANSWER_BOUND_MS} ms of his SyncStep1: his window ends there, as at an unmarked SyncStep2, its frames applied with no carry for the item they replace, so his Q is lost, xy, as at main; Alice's z, typed after, shows on his page at once; with the hold unbounded (a control), her z waits with the answer's parts`, async () => {
    expect(await stalled(true)).toEqual({
      bobs: ["xy", "lastz"],
      surfaces: [everywhere("xy"), everywhere("lastz")],
    });
    expect((await stalled(false)).bobs).toEqual(["xyQ", "last"]);
  });

  type LateMode = "holding" | "today" | "main";
  /**
   * In xmy Bob types k at the end, which every page gets; while he is offline he types Q after it,
   * and Alice deletes his k and Tabs, which the room applies before it encodes his answer. Bob
   * reconnects to a server process that writes the marker unless `marker` is false, and neither
   * the marker nor the answer comes within `ANSWER_BOUND_MS` of his SyncStep1; after the bound
   * the room's broadcast of her Tab reaches him, and then the answer. In `mode` the page reads as
   * it does, reads the Tab with a carry as it comes ("today"), or carries nothing ("main").
   * Answers what every page and the server read of the unit.
   */
  const lateTab = (mode: LateMode, marker: boolean): Promise<string[]> =>
    kTabbed(
      false,
      (room, tab) => {
        const { bob } = room;
        const broadcast = () => {
          if (mode !== "today") {
            room.receive(bob, tab);
            return;
          }
          const reading = spyOn(AnswerSeries.prototype, "suppresses").mockReturnValue(false);
          try {
            room.receive(bob, tab);
          } finally {
            reading.mockRestore();
          }
        };
        const now = Date.now();
        jest.useFakeTimers({ now });
        try {
          room.reconnect(bob, "as ygo cuts it", undefined, () => {
            jest.advanceTimersByTime(ANSWER_BOUND_MS);
            broadcast();
          });
        } finally {
          jest.useRealTimers();
          setSystemTime(new Date(now));
        }
      },
      { carry: mode !== "main", marker }
    );
  for (const marker of [true, false]) {
    const late = marker
      ? "Bob reconnects, and neither the marker nor the answer comes"
      : "Bob reconnects to a server process that writes no marker, and the answer does not come";
    const applies = marker
      ? "his page applies the Tab at once, read alone with no carry for the item it replaces, and then reads the marked answer"
      : "his page applies the Tab and each part of the answer at once, each read alone with no carry for the item they replace, through the SyncStep2";
    test(`${K}, which the room applies before it encodes his answer; ${late} within ${ANSWER_BOUND_MS} ms of his SyncStep1; after the bound the room's broadcast of her Tab reaches him, and then the answer: ${applies}, so every page and the server read xmy, as at main; with the Tab read with a carry as it came after the bound (a control), k and Q both stand past the copy's evidence and are carried: xmykQ`, async () => {
      const read = await lateTab("holding", marker);
      expect(read).toEqual(everywhere("xmy"));
      expect(read).toEqual(await lateTab("main", marker));
      expect(await lateTab("today", marker)).toEqual(everywhere("xmykQ"));
    });
  }
});

describe("the answer-start marker counts only while the page's SyncStep1 on its socket is unanswered: a server of the release before relays any peer's stateless message, so a copy of the marker can reach a page after its answer", () => {
  /**
   * In xy Bob types q after x, which every page gets; he reconnects to a server process that
   * writes no marker, and the answer ends at its SyncStep2; where `relayed`, a copy of a peer's
   * marker then reaches him. Live after it, he types Z at the end, which Alice does not get; Alice
   * deletes his q and types w at the end of last, in one frame, and then Tabs, in another. Answers
   * what every page and the server read of the unit.
   */
  const relayedPlay = async (relayed: boolean): Promise<string[]> => {
    let read: string[] = [];
    await withRoom(
      parse(listSeed("xy", { last: true })),
      { author: SEED_AUTHOR, clients: CAROL_ALICE_BOB, marker: false, relay: "room" },
      async (room) => {
        setSystemTime(new Date("2026-12-01T00:00:00Z"));
        const { alice, bob } = room;
        const unitId = textblockId(bob.view.state.doc, "xy");
        typesAs(bob.view, unitId, 1, "q", "human:bob");
        room.sync();
        await room.settle();
        room.disconnect(bob);
        room.reconnect(bob);
        await room.settle();
        if (relayed) bob.series.marked(bob.socket);
        typesAs(bob.view, unitId, 3, "Z", "human:bob");
        deletesAt(alice.view, unitId, 1);
        typesAs(alice.view, textblockId(alice.view.state.doc, "last"), 4, "w", "human:alice");
        room.send(alice, true);
        alicePresses("Tab")(room, unitId);
        room.send(alice);
        await room.settle();
        read = textsOf(room, unitId);
      }
    );
    return read;
  };
  test("in xy Bob types q after x, which every page gets; he reconnects to a server process that writes no marker, and a copy of a peer's marker reaches him after the answer's SyncStep2; live after it, he types Z at the end, which Alice does not get, Alice deletes his q and types w in last, in one frame, and then Tabs: the marker begins no series, so her Tab reads as a live frame, as with no marker: his q stays deleted and his Z is carried, xyZ; with every marker counted (a control), her two frames read as parts of one answer, whose view reads q as visible before it and absent from her copy, and q comes back: xqyZ", async () => {
    const read = await relayedPlay(true);
    expect(read).toEqual(["xyZ", "xyZ", "xyZ"]);
    expect(read).toEqual(await relayedPlay(false));
    expect(await withoutTheMarkerGuard(() => relayedPlay(true))).toEqual(["xqyZ", "xqyZ", "xqyZ"]);
  });
});

describe("a header-row promotion inside an answer from a server process that writes no marker reads as at main: the page holds that answer to its SyncStep2 and reads each message alone with no carry for an element it deletes; beneath that, ygo's cut brings the promotion's block-id write on the header row in an earlier message than the delete of the body row, which then names no replacer (the unmarked rule)", () => {
  /**
   * Bob types KEPT into A1 while offline, and Alice deletes the header row, which promotes A1's
   * row; Bob reconnects to a server process that writes the marker where `marker`, the answer as
   * ygo cuts it. With `lifted`, the carry reads no frame as one a window held (`suppresses`), and,
   * where it is "both", plans as before the unmarked rule. Answers what every page and the server
   * read of A1's textblock.
   */
  const promoted = async (
    marker: boolean,
    lifted: "nothing" | "the suppression" | "both" = "nothing",
    carry = true
  ): Promise<string[]> => {
    let read: string[] = [];
    const play = () =>
      withRoom(TABLE, { marker, relay: "room" }, async (room) => {
        if (!carry) carryOff(room);
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "A1");
        room.disconnect(bob);
        typesKept(bob.view, unitId);
        alicePromotes(room);
        room.sync();
        await room.settle();
        room.reconnect(bob);
        await room.settle();
        read = textsOf(room, unitId);
      });
    const suppression =
      lifted === "nothing"
        ? undefined
        : spyOn(AnswerSeries.prototype, "suppresses").mockReturnValue(false);
    try {
      await (lifted === "both" ? withoutTheUnmarkedRule(play) : play());
    } finally {
      suppression?.mockRestore();
    }
    return read;
  };
  test("Bob types KEPT into A1 while offline, and Alice deletes the header row, which promotes A1's row; Bob reconnects to a server process that writes no marker, the answer as ygo cuts it: A1 reads A1, as at main; with the window's reading lifted (a control) it still reads A1, since the message that deletes the body row reads the header row's block id as an earlier message's copy; with that rule lifted too (a control), KEPT is carried: AKEPT1, as the marked answer reads (a control)", async () => {
    const read = await promoted(false);
    expect(read).toEqual(["A1", "A1", "A1"]);
    expect(read).toEqual(await promoted(false, "nothing", false));
    expect(await promoted(false, "the suppression")).toEqual(read);
    expect(await promoted(false, "both")).toEqual(["AKEPT1", "AKEPT1", "AKEPT1"]);
    expect(await promoted(true)).toEqual(["AKEPT1", "AKEPT1", "AKEPT1"]);
  });
});

describe("regressions: an answer cut by size whose first message holds a whole replacement, once or twice, reads as the answer in one frame: a later message's view of the series names the replaced element again, and finds Bob's carried text already in the copy, since the page's own clients keep their clocks in that view", () => {
  const PASTE = "p".repeat(70_000);
  const OPTIONS = {
    author: SEED_AUTHOR,
    carol: true,
    clients: { alice: 4, bob: 3, carol: 2 },
    relay: "room" as const,
  };
  /**
   * Alice writes the item xdy, which every page gets; while Bob is offline, he deletes d and types
   * Q at its end, Carol pastes 70,000 letters into last, and Alice `replaces` it; Bob reconnects,
   * the answer reaching him as `answer`, from a server process that writes the answer-start marker
   * unless `marker` is false. Answers what every page and the server read of the unit, the number
   * of messages ygo cuts the answer into, and which of them deletes Alice's item.
   */
  const largeAnswer = async (
    replaces: readonly ((room: Room, unitId: string) => void)[],
    answer: Answer = "as ygo cuts it",
    marker = true
  ) => {
    const read = { looks: [] as string[][], messages: 0, deletes: [] as number[] };
    await withRoom("- first\n- last\n", { ...OPTIONS, marker }, async (room) => {
      setSystemTime(new Date("2026-12-01T00:00:00Z"));
      const { alice, bob, carol } = room;
      if (carol === undefined) throw new Error("the room has no Carol");
      const { state } = alice.view;
      const [item] = parse("- xdy\n").child(0).toJSON().content;
      item.attrs.blockId = "alices-item";
      item.content[0].attrs.blockId = "alices-text";
      alice.view.dispatch(
        state.tr.insert(1 + state.doc.child(0).child(0).nodeSize, state.schema.nodeFromJSON(item))
      );
      room.sync();
      await room.settle();
      const unitId = textblockId(bob.view.state.doc, "xdy");
      const original = elementById(bob.doc, unitId)._item;
      if (original === null) throw new Error("Bob's unit has no item");
      room.disconnect(bob);
      deletesAt(bob.view, unitId, 1);
      typesAs(bob.view, unitId, 2, "Q", "human:bob");
      typesAs(carol.view, textblockId(carol.view.state.doc, "last"), 4, PASTE, "human:carol");
      room.sync();
      await room.settle();
      for (const replace of replaces) {
        replace(room, unitId);
        room.sync();
        await room.settle();
      }
      const messages = cutAsYgo(
        room.server,
        Y.encodeStateAsUpdate(room.server, Y.encodeStateVector(bob.doc)),
        bob.doc
      );
      read.messages = messages.length;
      read.deletes = messages.flatMap((message, index) =>
        Y.isDeleted(Y.decodeUpdate(message).ds, original.id) ? [index] : []
      );
      room.reconnect(bob, answer);
      await room.settle();
      read.looks = [...room.pages.map((page) => page.doc), room.server].map((doc) =>
        liveTokens(doc, unitId).map(({ look }) => describeLook(look))
      );
    });
    return read;
  };
  const XYQ = Array.from({ length: 4 }, () => ["x", "y", "Q (by human:bob)"]);
  for (const [steps, replaces] of [
    ["Alice Tabs", [alicePresses("Tab")]],
    [
      "Alice Tabs and then Shift-Tabs, replacing the block twice",
      [alicePresses("Tab"), alicePresses("Shift-Tab")],
    ],
  ] as const) {
    test(`Alice writes the item xdy, which every page gets; while Bob is offline, he deletes d and types Q at its end, Carol pastes 70,000 letters into last, and ${steps}; Bob reconnects, and the answer, over 64 KiB, comes in four messages as ygo cuts it, the first holding the whole replacement: every page and the server read xyQ, as from the answer in one frame`, async () => {
      const cut = await largeAnswer(replaces);
      expect(cut).toEqual({ deletes: [0], looks: XYQ, messages: 4 });
      expect(cut.looks).toEqual((await largeAnswer(replaces, "in one frame")).looks);
    });
    test(`Alice writes the item xdy, which every page gets; while Bob is offline, he deletes d and types Q at its end, Carol pastes 70,000 letters into last, and ${steps}; Bob reconnects to a server process that writes no marker, and the answer, over 64 KiB, comes in four messages as ygo cuts it, the first holding the whole replacement: his window holds the four to the SyncStep2 and reads each alone with no carry for the item, so every page and the server read xdy, as at main; with that reading lifted (a control), the first message, read alone, copies and deletes the item, so they read xyQ, as with the marker`, async () => {
      expect(await largeAnswer(replaces, "as ygo cuts it", false)).toEqual({
        deletes: [0],
        looks: Array.from({ length: 4 }, () => ["x", "d", "y"]),
        messages: 4,
      });
      const lifted = spyOn(AnswerSeries.prototype, "suppresses").mockReturnValue(false);
      try {
        expect((await largeAnswer(replaces, "as ygo cuts it", false)).looks).toEqual(XYQ);
      } finally {
        lifted.mockRestore();
      }
    });
  }
});

describe("an answer from a server process that writes no marker, cut by size, whose first message brings the elements of a Tab's copy and a later one the copy's block id with the delete of the item it replaces: the copy's element came in an earlier message, so the later one, read alone, plans no carry for the item, as at main", () => {
  const PASTE = "p".repeat(70_000);
  const OPTIONS = {
    carol: true,
    clients: { alice: 4, bob: 3, carol: 2 },
    marker: false,
    relay: "room" as const,
  };
  /**
   * Carol writes the item xmy, then 70,000 letters, which every page gets; Bob types k after its
   * x, which every page gets; while he is offline, Alice deletes his k and Tabs the item, and
   * Carol types Q in last. Bob reconnects, and the answer comes as ygo cuts it: Alice's client,
   * the highest, goes first, and Yjs writes an element's attributes after its children, so her
   * copy's elements come in the first message, its text fills the second, and the third brings
   * the rest of that text, the copy's block id, then Carol's Q with her deletes of the item she
   * wrote; the SyncStep2 brings Alice's delete of Bob's k. Every page's carry is off where `carry`
   * is false (`MarkerAndCarry`), as at main. Answers how many messages the answer comes in, which
   * of them brings the copy's paragraph, which its block id and which the delete of the paragraph
   * it replaces, and what every page and the server read of the unit, the 70,000 letters left out.
   */
  const partedCopy = async ({ carry = true }: Pick<MarkerAndCarry, "carry"> = {}) => {
    const read = { blockId: -1, copy: -1, deletes: -1, messages: 0, texts: [] as string[] };
    await withRoom("- first\n- last\n", OPTIONS, async (room) => {
      setSystemTime(new Date("2026-12-01T00:00:00Z"));
      if (!carry) carryOff(room);
      const { alice, bob, carol } = room;
      if (carol === undefined) throw new Error("the room has no Carol");
      const { state } = carol.view;
      const [item] = parse(`- xmy${PASTE}\n`).child(0).toJSON().content;
      item.attrs.blockId = "carols-item";
      item.content[0].attrs.blockId = "carols-text";
      carol.view.dispatch(
        state.tr.insert(1 + state.doc.child(0).child(0).nodeSize, state.schema.nodeFromJSON(item))
      );
      room.sync();
      await room.settle();
      const unitId = "carols-text";
      typesAs(bob.view, unitId, 1, "k", "human:bob");
      room.sync();
      await room.settle();
      room.disconnect(bob);
      deletesAt(alice.view, unitId, 1);
      alicePresses("Tab")(room, unitId);
      typesAs(carol.view, textblockId(carol.view.state.doc, "last"), 4, "Q", "human:carol");
      room.sync();
      await room.settle();
      const original = elementById(bob.doc, unitId)._item;
      const copy = elementById(room.server, unitId);
      const entry = copy._map.get("blockId");
      if (original === null || copy._item === null || entry === undefined) {
        throw new Error("the unit and its copy are items, and the copy holds its block id");
      }
      const messages = cutAsYgo(
        room.server,
        Y.encodeStateAsUpdate(room.server, Y.encodeStateVector(bob.doc)),
        bob.doc
      );
      const brings = ({ client, clock }: Y.ID) =>
        messages.findIndex((message) =>
          Y.decodeUpdate(message).structs.some(
            ({ id, length }) =>
              id.client === client && id.clock <= clock && clock < id.clock + length
          )
        );
      read.messages = messages.length;
      read.copy = brings(copy._item.id);
      read.blockId = brings(entry.id);
      read.deletes = messages.findIndex((message) =>
        Y.isDeleted(Y.decodeUpdate(message).ds, original.id)
      );
      room.reconnect(bob);
      await room.settle();
      read.texts = [...room.pages.map((page) => page.doc), room.server].map((doc) =>
        textOf(elementById(doc, unitId)).replace(PASTE, "")
      );
    });
    return read;
  };
  test("Carol writes the item xmy, then 70,000 letters, which every page gets; Bob types k after its x, which every page gets; while he is offline, Alice deletes his k and Tabs the item, and Carol types Q in last; Bob reconnects, and the answer comes in four messages as ygo cuts it, the first bringing Alice's copy's elements and the third its block id with the delete of the item: his window holds the four to the SyncStep2 and reads each alone with no carry for the item, and beneath that the third names no replacer, since the copy's element came in an earlier message: every page and the server read xmy, as at main; with the window's reading lifted and a copy whose block id the reading wrote read as the reading's own where the element held no block id before (a control), Bob's page carries his k, which Alice saw and deleted, and every surface reads xkmy", async () => {
    const cut = { blockId: 2, copy: 0, deletes: 2, messages: 4 };
    const reads = (text: string) => ({ ...cut, texts: Array.from({ length: 4 }, () => text) });
    expect(await partedCopy()).toEqual(reads("xmy"));
    expect(await partedCopy({ carry: false })).toEqual(reads("xmy"));
    const lifted = spyOn(AnswerSeries.prototype, "suppresses").mockReturnValue(false);
    try {
      expect(await partedCopy()).toEqual(reads("xmy"));
    } finally {
      lifted.mockRestore();
    }
    const orNone = spyOn(carryRead, "gaveBlockId").mockImplementation(
      (transaction, element, blockId) => {
        const written = element._map.get("blockId");
        return (
          written !== undefined &&
          !written.deleted &&
          carryRead.addedBy(transaction, written) &&
          carryRead.blockIdBefore(transaction, element) !== blockId
        );
      }
    );
    const unsuppressed = spyOn(AnswerSeries.prototype, "suppresses").mockReturnValue(false);
    try {
      expect(await partedCopy()).toEqual(reads("xkmy"));
    } finally {
      unsuppressed.mockRestore();
      orNone.mockRestore();
    }
  });
});

describe("a letter Bob deleted, where Alice typed an equal letter before it unseen, is placed by her copy's order, not its looks", () => {
  const SEED = "by human:seed";
  /**
   * Each row: the steps, the unit's text, Bob's edits, Alice's writes, and what every surface
   * reads. y-prosemirror's diff writes Alice's strong letter after the equal one and sets her look
   * on it by place, so her copy of the letter Bob deleted wears her look and her letter's copy the
   * seed's. Her writes reach Bob in one merged frame through the sender relay, so his page holds
   * her letter in his element: through the room relay or on a reconnect it reads no members of
   * it, and in separate frames her letter stands beside the place of his before her Tab.
   */
  const ROWS: readonly (readonly [
    string,
    string,
    (view: EditorView, unitId: string) => void,
    readonly Replace[],
    string,
    readonly string[],
  ])[] = [
    // 480's shape: both b's stand between x and y, and nothing else does, so her copy's first b
    // copies the one Bob deleted, and her letter reads the seed's look, as with no Tab. The break
    // Bob puts before a and deletes writes a again, so the seed's a is gone from his page and the
    // copy embeds in his element in more than one way.
    [
      "Bob deletes b, then puts a hard break before a and deletes it; Alice, stale, types a strong b before b and Tabs",
      "xbya",
      bobEdits(1, ["break", 2], 2),
      [
        (room, unitId) => typesAs(room.alice.view, unitId, 1, "b", "human:alice", "strong"),
        alicePresses("Tab"),
      ],
      "xbya",
      [`x (${SEED})`, `b (${SEED})`, `y (${SEED})`, `a (${SEED})`],
    ],
    // 569's shape: Bob's break wrote a again after it, so the a he deleted is no item her copy
    // holds, and the a it wrote again is gone from his page: the order tells nothing, the page
    // deletes nothing, and his a comes back, as at main.
    [
      "Bob puts a hard break before a and deletes a; Alice, stale, types a strong a before it and Tabs",
      "dac",
      bobEdits(["break", 1], 2),
      [
        (room, unitId) => typesAs(room.alice.view, unitId, 1, "a", "human:alice", "strong"),
        alicePresses("Tab"),
      ],
      "daac",
      [`d (${SEED})`, "a (by human:alice, strong)", `a (${SEED})`, `c (${SEED})`],
    ],
  ];
  for (const [edits, unitText, remove, writes, text, looks] of ROWS) {
    for (const order of ORDERS) {
      test(`in ${unitText} ${edits}; ${order}, through the sender relay, one merged frame: ${text}`, async () => {
        const options = { author: SEED_AUTHOR, relay: "sender" as const };
        await withRoom(listSeed(unitText, { last: true }), options, async (room) => {
          const unitId = await deleteBesideATab(
            room,
            remove,
            unitText,
            "sender",
            "one merged frame",
            order,
            writes
          );
          expectHeld(room, unitId, { text });
          for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
            expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
              ...looks,
            ]);
          }
        });
      });
    }
  }

  /**
   * How Carol's b, typed after the seed's b, reaches the room in the rows below: relayed to every
   * page once Alice has typed, as every delivery the harness makes is, so Bob holds it before her
   * Tab; or to Alice and the server alone, so Bob gets it only after her Tab, the order a single
   * process's fan-out can give when Carol's relay stalls between Alice and Bob.
   */
  const DELIVERIES_OF_CAROLS = ["in causal order", "to Bob after Alice's Tab"] as const;
  const carolsB =
    (carol: Page, delivery: (typeof DELIVERIES_OF_CAROLS)[number]): Replace =>
    (writers) => {
      if (delivery === "in causal order") {
        writers.send(carol);
        return;
      }
      relayPastBob(writers, carol);
    };

  // Alice types b after b, then gets Carol's b before her Tab. Bob's own b, typed after b and
  // deleted unseen, stands in his element. In causal order Bob holds Carol's b too: it stands
  // between the neighbours of his b with nothing ordering it against them, or, typed before his,
  // leaves his element one b more than her copy, and nothing pairs. Delivered after her Tab, his
  // element lacks Carol's b where her copy holds it: the counts balance, and in order his b would
  // pair with her own. Alice is shown to hold nothing of Bob's past the z his break wrote again,
  // so the order decides nothing, and her b stays.
  for (const delivery of DELIVERIES_OF_CAROLS) {
    for (const order of ORDERS) {
      test(`in xbayz Carol types b after b; Bob puts a hard break before z and deletes it, then types b after b and deletes it; Alice, stale, types b after b, gets Carol's b and Tabs; Carol's b goes ${delivery}; ${order}, through the sender relay, one merged frame: xbbbayz`, async () => {
        const options = {
          author: SEED_AUTHOR,
          carol: true,
          clients: CAROL_ALICE_BOB,
          relay: "sender" as const,
        };
        await withRoom("- first\n- xbayz\n- last\n", options, async (room) => {
          const { carol } = room;
          if (carol === undefined) throw new Error("the room has no Carol");
          typesAs(carol.view, textblockId(carol.view.state.doc, "xbayz"), 2, "b", "human:carol");
          const unitId = await deleteBesideATab(
            room,
            (view, id) => {
              bobEdits(["break", 4], 4)(view, id);
              typesAs(view, id, 2, "b", "human:bob");
              deletesAt(view, id, 2);
            },
            "xbayz",
            "sender",
            "one merged frame",
            order,
            [
              (writers, id) => typesAs(writers.alice.view, id, 2, "b", "human:alice"),
              carolsB(carol, delivery),
              alicePresses("Tab"),
            ]
          );
          expectHeld(room, unitId, { text: "xbbbayz" });
          for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
            expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
              `x (${SEED})`,
              `b (${SEED})`,
              "b (by human:carol)",
              "b (by human:alice)",
              `a (${SEED})`,
              `y (${SEED})`,
              `z (${SEED})`,
            ]);
          }
        });
      });
    }
  }
});

describe("the single-process fan-out gap: a copy that reaches Bob before an update it depends on leaves his page parking a delete of Carol's b, so the relay-race guard places none of his logged letters in it, and every b stays, as at main; with the guard lifted, the copy's order or its one exact embedding deletes Alice's own b", () => {
  const SEED = "by human:seed";
  // One process relays each update to its peers one after another once it applied it, so Carol's
  // b can reach Alice, and Alice's Tab reach Bob, before Carol's b does. The delivery is built
  // here by hand, at the Yjs level, so a fix of that fan-out cannot change what these rows read.
  // Alice deleted the b Bob deleted too, and her copy holds Carol's b, which Bob's element lacks.
  // Her frame deletes the replaced element, Carol's b with it, which Bob's page does not hold, so
  // his store parks that delete and the guard places none of his logged letters in that frame:
  // her own b and Carol's both stay. With the guard lifted, where Bob's break left characters Yjs
  // collected in his element, the copy embeds in more than one way, the counts balance, and in
  // order his deleted b pairs with her own b's copy; without the break the copy embeds in one
  // way, her two b's taking his deleted b and her own b in order, and his b pairs with her own b's
  // copy again: the page deletes Alice's own b.
  const EDITS = [
    ["puts a hard break before z and deletes it, then deletes b", bobEdits(["break", 4], 4, 1)],
    ["deletes b", bobEdits(1)],
  ] as const;
  for (const [edits, remove] of EDITS) {
    for (const order of ORDERS) {
      for (const guarded of [true, false]) {
        test(`in xbayz Carol types b after b; Bob ${edits}; Alice, stale, types b after b, deletes the first b, gets Carol's b and Tabs; Carol's b reaches Bob after Alice's Tab; ${order}, through the sender relay, one merged frame: ${guarded ? "xbbayz, Alice's own b and Carol's stay, as at main" : "with the guard lifted (a control), xbayz, Alice's own b deleted"}`, async () => {
          const options = {
            author: SEED_AUTHOR,
            carol: true,
            clients: CAROL_ALICE_BOB,
            relay: "sender" as const,
          };
          const play = () =>
            withRoom("- first\n- xbayz\n- last\n", options, async (room) => {
              const { carol } = room;
              if (carol === undefined) throw new Error("the room has no Carol");
              typesAs(
                carol.view,
                textblockId(carol.view.state.doc, "xbayz"),
                2,
                "b",
                "human:carol"
              );
              const unitId = await deleteBesideATab(
                room,
                remove,
                "xbayz",
                "sender",
                "one merged frame",
                order,
                [
                  (writers, id) => typesAs(writers.alice.view, id, 2, "b", "human:alice"),
                  (writers, id) => deletesAt(writers.alice.view, id, 1),
                  (writers) => relayPastBob(writers, carol),
                  alicePresses("Tab"),
                ]
              );
              expectHeld(room, unitId, { text: guarded ? "xbbayz" : "xbayz" });
              for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
                expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
                  `x (${SEED})`,
                  ...(guarded ? ["b (by human:alice)"] : []),
                  "b (by human:carol)",
                  `a (${SEED})`,
                  `y (${SEED})`,
                  `z (${SEED})`,
                ]);
              }
            });
          await (guarded ? play() : withoutTheGuard(play));
        });
      }
    }
  }
});

describe("a copy that reaches Bob before another writer's update it holds leaves his page parking a delete of that writer's letter, so the relay-race guard places none of his logged letters in it, as at main; with the guard lifted, the copy's one exact embedding places his delete on that letter", () => {
  const SEED = "by human:seed";
  // A send path that does not keep commit order, such as one process's fan-out or a browser's
  // relay against a batch the room applied but has not sent, can bring Bob a copy that holds
  // Carol's b before Carol's b itself. The delivery is built here by hand, at the Yjs level, so no
  // server's ordering can change what these rows read. Alice's page stands for the copy's writer:
  // it holds Carol's b and, where Bob's delete reached it first, his delete, and writes the copy
  // in one transaction (a Tab). Ahead of Carol's b, the copy's frame deletes the replaced element,
  // Carol's b with it, which Bob's page does not hold, so his store parks that delete, and the
  // guard places none of his logged letters in that frame. Holding his delete, the copy lacks his
  // b and holds Carol's: with the guard lifted, it embeds in his element in one way, Carol's b
  // taking his deleted b, and the page deletes Carol's b. A copy made before his delete holds his
  // b, whose look takes his delete: the page places it right, unless the guard withholds it, and
  // his b then comes back, as at main: the guard's cost. Delivered in causal order, nothing parks:
  // Carol's b stands in his element, the copy embeds in two ways where it lacks his b, and
  // nothing places his delete; where it holds his b, the page deletes it.
  const CASES = [
    ["Bob's delete reaches the writer before its copy", true],
    ["the writer copies before Bob's delete reaches it", false],
  ] as const;
  const DELIVERIES = ["after the copy", "before the copy"] as const;
  for (const [when, held] of CASES) {
    for (const delivery of DELIVERIES) {
      const race = delivery === "after the copy";
      for (const guarded of race ? [true, false] : [true]) {
        // The letters every page reads after x: the seed's b, where Bob's delete is not placed in a
        // copy that holds it, and Carol's b, unless the page deletes it.
        const kept =
          held && race && !guarded ? [] : !held && race && guarded ? ["b", "carol"] : ["carol"];
        const read = `x${"b".repeat(kept.length)}ayz`;
        const outcome = !race
          ? read
          : held
            ? guarded
              ? `${read}, Carol's b kept, as at main`
              : `with the guard lifted (a control), ${read}, Carol's b deleted`
            : guarded
              ? `${read}, the guard's cost: Bob's delete lost, as at main`
              : `with the guard lifted (a control), ${read}, Bob's delete placed`;
        test(`in xbayz Carol types b after b, which the writer gets and Bob does not; Bob deletes b; ${when}; the writer Tabs; Carol's b reaches Bob ${delivery}, through the sender relay: ${outcome}`, async () => {
          const options = {
            author: SEED_AUTHOR,
            carol: true,
            clients: CAROL_ALICE_BOB,
            relay: "sender" as const,
          };
          const play = () =>
            withRoom("- first\n- xbayz\n- last\n", options, async (room) => {
              const { alice, bob, carol } = room;
              if (carol === undefined) throw new Error("the room has no Carol");
              const unitId = textblockId(bob.view.state.doc, "xbayz");
              typesAs(carol.view, unitId, 2, "b", "human:carol");
              relayPastBob(room, carol);
              deletesAt(bob.view, unitId, 1);
              if (held) room.send(bob);
              alicePresses("Tab")(room, unitId);
              if (!race) room.send(carol);
              room.send(alice);
              room.send(bob);
              await room.settle();
              expectHeld(room, unitId, { text: read });
              for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
                expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
                  `x (${SEED})`,
                  ...kept.map((author) => (author === "b" ? `b (${SEED})` : "b (by human:carol)")),
                  `a (${SEED})`,
                  `y (${SEED})`,
                  `z (${SEED})`,
                ]);
              }
            });
          await (guarded ? play() : withoutTheGuard(play));
        });
      }
    }
  }
});

describe("a move in two transactions that reaches Bob before another writer's update it was built on: its cut's frame leaves his page parking a delete of that writer's letter, so the relay-race guard reads none of his hard breaks absent from its paste, and his break, which the paste's writer had, reads once, as at main; with the guard lifted, his page writes it a second time", () => {
  // As the outliner writes a move of an item (a drag, Alt-Up or Alt-Down): a cut, then a paste,
  // each a transaction and a frame of its own; the API writes a move in one transaction. Bob puts a
  // hard break at the start of c, a break and y, and Alice then deletes the
  // seed's c and break; every page has both. Carol types c before Bob's break, which reaches Alice
  // and the server, and Bob only after Alice's move. The cut's frame deletes the item, Carol's c
  // with it, which Bob's page does not hold, so that frame parks the delete; the paste's frame
  // parks nothing more, so only the cut's pending record can tell the paste that its copy was
  // built on an update the page lacks. With the guard lifted, the paste holds Carol's c, which
  // Bob's unit lacks, so every way of the paste into the members the cut recorded takes the seed's
  // deleted c for Carol's, and her copy of his break for the seed's deleted break after it: no way
  // holds his break, and his page writes it again at the start.
  for (const guarded of [true, false]) {
    test(`in c, a break and y, Bob puts a break at the start and Alice deletes the seed's c and break, which every page has; Carol types c before his break, which Alice gets; Alice moves the item up as a cut and a paste, which reach Bob before Carol's c, through the sender relay, separate frames: ${guarded ? "his break reads once, Alice's copy of it, as at main" : "with the guard lifted (a control), his break reads twice, once written by his page"}`, async () => {
      const options = {
        author: SEED_AUTHOR,
        carol: true,
        clients: CAROL_ALICE_BOB,
        relay: "sender" as const,
      };
      const play = () =>
        withRoom(listSeed("c\ny", { last: true }), options, async (room) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no Carol");
          const unitId = textblockId(bob.view.state.doc, "c\ny");
          await carolTypesBeforeBobsBreak(room, carol, unitId);
          relayPastBob(room, carol);
          expect(textOf(elementById(alice.doc, unitId))).toBe("c<hardbreak>y");
          for (const write of aliceMovesUpInTwo()) write(room, unitId);
          room.send(alice);
          await room.settle();
          expectHeld(room, unitId, {
            text: guarded ? "c<hardbreak>y" : "<hardbreak>c<hardbreak>y",
          });
          for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
            expect(breakWriters(doc, unitId)).toEqual(guarded ? [3] : [4, 3]);
          }
          for (const page of room.pages) {
            const items = page.view.state.doc.child(0).children.map((item) => item.textContent);
            expect(items.slice(1)).toEqual(["first", "last"]);
          }
        });
      await (guarded ? play() : withoutTheGuard(play));
    });
  }
});

describe("the previous release's room that is behind or loading, which the relay-race guard cannot see: it parks the delete of an update it lacks and sends the copy without it, so Bob's page parks nothing more and places as it did before the guard", () => {
  const SEED = "by human:seed";
  // Carol's letter reaches Alice and not the room, which is behind. Alice's Tab reaches the room,
  // whose apply parks her delete of Carol's letter: a room's transaction holds only the deletes it
  // applied, so the room relays her copy without that delete. Bob's page parks nothing more in the
  // copy's frame, the guard does not act, and the page places as it did before the guard: it
  // deletes Carol's b, or writes his break a second time. Delivered in order, every page and the
  // room hold Carol's letter before the copy.
  const OPTIONS = {
    author: SEED_AUTHOR,
    carol: true,
    clients: CAROL_ALICE_BOB,
    relay: "room" as const,
  };
  /** Hands Carol's writes to Alice alone, as a peer of another process gives them to her. */
  const toAliceAlone = (room: Room, carol: Page) =>
    Y.applyUpdate(
      room.alice.doc,
      Y.encodeStateAsUpdate(carol.doc, Y.encodeStateVector(room.alice.doc)),
      RELAY
    );
  for (const behind of [true, false]) {
    test(`in xbayz Carol types b after b; Bob deletes b, which Alice gets; ${behind ? "Carol's b reaches Alice alone, and the room, behind, gets Alice's Tab before it" : "Carol's b reaches every page and the room before Alice's Tab (a control)"}, through the room relay: ${behind ? "the previous release's room behind or loading, which the guard cannot see: xayz, Carol's b deleted" : "xbayz"}`, async () => {
      await withRoom("- first\n- xbayz\n- last\n", OPTIONS, async (room) => {
        const { bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xbayz");
        typesAs(carol.view, unitId, 2, "b", "human:carol");
        if (behind) toAliceAlone(room, carol);
        else room.send(carol);
        deletesAt(bob.view, unitId, 1);
        room.send(bob);
        aliceTabs(room, unitId, true);
        expectBobParksNothing(room);
        expect(parkedReading.parkedOf(room.server).deletes !== null).toBe(behind);
        room.send(carol);
        room.send(bob);
        await room.settle();
        expectHeld(room, unitId, { text: behind ? "xayz" : "xbayz" });
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
            `x (${SEED})`,
            ...(behind ? [] : ["b (by human:carol)"]),
            `a (${SEED})`,
            `y (${SEED})`,
            `z (${SEED})`,
          ]);
        }
      });
    });
  }
  for (const behind of [true, false]) {
    test(`in c, a break and y, Bob puts a break at the start and Alice deletes the seed's c and break, which every page has; Carol types c before his break; ${behind ? "Carol's c reaches Alice alone, and the room, behind, gets Alice's Tab before it" : "Carol's c reaches every page and the room before Alice's Tab (a control)"}, through the room relay: ${behind ? "the previous release's room behind or loading, which the guard cannot see: his break reads twice, once written by his page" : "his break reads once, Alice's copy of it"}`, async () => {
      await withRoom(listSeed("c\ny", { last: true }), OPTIONS, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "c\ny");
        await carolTypesBeforeBobsBreak(room, carol, unitId);
        if (behind) toAliceAlone(room, carol);
        else room.send(carol);
        expect(textOf(elementById(alice.doc, unitId))).toBe("c<hardbreak>y");
        aliceTabs(room, unitId, true);
        expectBobParksNothing(room);
        expect(parkedReading.parkedOf(room.server).deletes !== null).toBe(behind);
        await room.settle();
        expectHeld(room, unitId, {
          text: behind ? "<hardbreak>c<hardbreak>y" : "c<hardbreak>y",
        });
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          expect(breakWriters(doc, unitId)).toEqual(behind ? [4, 3] : [3]);
        }
      });
    });
  }
});

describe("the relay-race guard withholds for the whole frame: where the frame parks more for an update outside the replaced element, Bob's hard break that the copy cannot hold is lost, as at main; with the guard lifted, it is carried", () => {
  // Carol types q in last, which reaches Alice and Bob only after her frame. Alice, who saw none
  // of Bob's edits, deletes q and Tabs, in one frame: on Bob's page that frame parks her delete of
  // q, in another item than the one she replaced, and the guard reads none of his breaks absent,
  // so his break, which her copy cannot hold, pairs with her copy of the seed's break, as at main.
  for (const guarded of [true, false]) {
    test(`in d, a break and dd, Bob deletes the break and the d after it, then the first d, and puts a break after the d left; Carol types q in last, which Alice gets; Alice, who saw none of Bob's edits, deletes q and Tabs, in one frame, which reaches Bob before Carol's q, through the sender relay: ${guarded ? "his break, which her copy cannot hold, is lost, as at main" : "with the guard lifted (a control), his break stands at the end, written by his page"}`, async () => {
      const options = {
        author: SEED_AUTHOR,
        carol: true,
        clients: CAROL_ALICE_BOB,
        relay: "sender" as const,
      };
      const play = () =>
        withRoom(listSeed("d\ndd", { last: true }), options, async (room) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no Carol");
          const unitId = textblockId(bob.view.state.doc, "d\ndd");
          const lastId = textblockId(bob.view.state.doc, "last");
          typesAs(carol.view, lastId, 0, "q", "human:carol");
          relayPastBob(room, carol);
          bobWrites(["delete", 1, 2], ["delete", 0, 1], ["break", 1])(bob.view, unitId);
          deletesAt(alice.view, lastId, 0);
          aliceTabs(room, unitId, true);
          expect(parkedReading.parkedOf(bob.doc).deletes).not.toBeNull();
          expect(carryWork.withheld?.map(({ client, kind }) => [client, kind])).toEqual(
            guarded ? [[4, "node"]] : []
          );
          room.send(bob);
          await room.settle();
          expectHeld(room, unitId, {
            text: guarded ? "d<hardbreak>dd" : "d<hardbreak>dd<hardbreak>",
          });
          for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
            expect(breakWriters(doc, unitId)).toEqual(guarded ? [3] : [3, 4]);
            expect(textOf(elementById(doc, lastId))).toBe("last");
          }
        });
      await (guarded ? play() : withoutTheGuard(play));
    });
  }
});

describe("a copy that reaches Bob before another writer's update it holds leaves his page parking a delete of that writer's letter, so the relay-race guard places none of his logged letters in it, as at main; with the guard lifted, the window's count places his delete on that letter", () => {
  const SEED = "by human:seed";
  // Every placement of a logged letter rests on causal delivery, the window's count rule too: it
  // checks no evidence, and it decides alone wherever no members are built. A replacement
  // delivered before an update it was built on can bring Bob Alice's copy before Carol's update
  // it holds. The delivery is built here by hand, at the Yjs level. Bob and Alice each delete
  // Carol's a, and Carol, who has Alice's delete, types a again there, which Alice gets; Alice's
  // z, typed and deleted, reaches Bob collected, so he builds no members. Ahead of Carol's update,
  // the copy's frame deletes Carol's new a with the replaced element, which Bob's page does not
  // hold, so his store parks that delete and the guard places nothing: Carol's a stays, as at main.
  // With the guard lifted, his window between x and y holds only Alice's copy of Carol's new a,
  // one candidate for his one logged a, and it is deleted. In commit order, nothing parks, Carol's
  // a stands in his element, the alignment takes Alice's copy of it, and it stays.
  for (const order of ["Alice's copy first", "Carol's a first"] as const) {
    const race = order === "Alice's copy first";
    for (const guarded of race ? [true, false] : [true]) {
      const lost = race && !guarded;
      const outcome = !race
        ? "xay"
        : guarded
          ? "xay, Carol's a kept, as at main"
          : "with the guard lifted (a control), xy, Carol's a deleted";
      test(`in xy Carol types a, and every page has it; Bob deletes it; Alice deletes it too and types and deletes z; Carol, who has Alice's delete, types a again there, which Alice gets; Alice Tabs; ${order} reaches Bob, through the room relay: ${outcome}`, async () => {
        const options = {
          author: SEED_AUTHOR,
          carol: true,
          clients: CAROL_ALICE_BOB,
          relay: "room" as const,
        };
        const play = () =>
          withRoom("- first\n- xy\n- last\n", options, async (room) => {
            const { alice, bob, carol } = room;
            if (carol === undefined) throw new Error("the room has no Carol");
            const unitId = textblockId(bob.view.state.doc, "xy");
            typesAs(carol.view, unitId, 1, "a", "human:carol");
            room.sync();
            await room.settle();
            deletesAt(bob.view, unitId, 1);
            deletesAt(alice.view, unitId, 1);
            typesAs(alice.view, unitId, 2, "z", "human:alice");
            deletesAt(alice.view, unitId, 2);
            Y.applyUpdate(
              carol.doc,
              Y.encodeStateAsUpdate(alice.doc, Y.encodeStateVector(carol.doc)),
              RELAY
            );
            typesAs(carol.view, unitId, 1, "a", "human:carol");
            const carols = Y.encodeStateAsUpdate(carol.doc, Y.encodeStateVector(alice.doc));
            Y.applyUpdate(room.server, carols, RELAY);
            Y.applyUpdate(alice.doc, carols, RELAY);
            alicePresses("Tab")(room, unitId);
            if (!race) Y.applyUpdate(bob.doc, carols, RELAY);
            room.send(alice, true);
            if (race) Y.applyUpdate(bob.doc, carols, RELAY);
            room.send(carol);
            room.send(bob);
            await room.settle();
            expectHeld(room, unitId, { text: lost ? "xy" : "xay" });
            for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
              expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
                `x (${SEED})`,
                ...(lost ? [] : ["a (by human:carol)"]),
                `y (${SEED})`,
              ]);
            }
          });
        await (guarded ? play() : withoutTheGuard(play));
      });
    }
  }
});

describe("the relay race: a copy that reaches Bob before another writer's update it was built on leaves his page parking a delete of that writer's letter, so the relay-race guard reads none of his hard breaks absent from it, and his break, which the copy's writer had, reads once, as at main; with the guard lifted, his page writes it a second time", () => {
  // Bob puts a hard break at the start of c, a break and y, and Alice then deletes the seed's c and
  // break; every page has both. Carol types c before Bob's break, which reaches Alice and the
  // server, and Bob only after Alice's copy. Alice Tabs. Her frame deletes the replaced element,
  // Carol's c with it, which Bob's page does not hold, so his store parks that delete and the guard
  // reads none of his breaks absent: her copy's break pairs with his, as at main. With the guard
  // lifted, her copy holds Carol's c, which Bob's element lacks, so every way of the copy into his
  // element takes the seed's deleted c for Carol's, and her copy of his break for the seed's deleted
  // break after it: no way holds his break, so his page reads it as one her copy cannot hold and
  // writes it again at the one place the ways leave, the start. Delivered in order, nothing parks,
  // Carol's c stands in his element, a way pairs her copy of his break with his, and it reads once.
  for (const delivery of ["after the copy", "before the copy"] as const) {
    const race = delivery === "after the copy";
    for (const guarded of race ? [true, false] : [true]) {
      const doubled = race && !guarded;
      const outcome = !race
        ? "his break reads once, Alice's copy of it"
        : guarded
          ? "his break reads once, Alice's copy of it, as at main"
          : "with the guard lifted (a control), his break reads twice, once written by his page";
      test(`in c, a break and y, Bob puts a break at the start and Alice deletes the seed's c and break, which every page has; Carol types c before his break, which Alice gets; Alice Tabs; Carol's c reaches Bob ${delivery}, through the sender relay: ${outcome}`, async () => {
        const options = {
          author: SEED_AUTHOR,
          carol: true,
          clients: CAROL_ALICE_BOB,
          relay: "sender" as const,
        };
        const play = () =>
          withRoom(listSeed("c\ny", { last: true }), options, async (room) => {
            const { alice, bob, carol } = room;
            if (carol === undefined) throw new Error("the room has no Carol");
            const unitId = textblockId(bob.view.state.doc, "c\ny");
            await carolTypesBeforeBobsBreak(room, carol, unitId);
            if (race) relayPastBob(room, carol);
            else room.send(carol);
            expect(textOf(elementById(alice.doc, unitId))).toBe("c<hardbreak>y");
            aliceTabs(room, unitId, true);
            await room.settle();
            expectHeld(room, unitId, {
              text: doubled ? "<hardbreak>c<hardbreak>y" : "c<hardbreak>y",
            });
            for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
              expect(breakWriters(doc, unitId)).toEqual(doubled ? [4, 3] : [3]);
            }
          });
        await (guarded ? play() : withoutTheGuard(play));
      });
    }
  }
});

describe("the relay race, which the relay-race guard cannot see: a letter of Bob's that another writer deleted in a way the copy's writer saw comes back where that delete reaches Bob after the copy", () => {
  // Bob types q in xy, and every page has it. Carol deletes it, which reaches Alice and the
  // server, and Bob only after Alice's copy. Alice, who saw the delete, Tabs: her copy lacks q,
  // and nothing shows that she had it, so Bob's page reads it as a letter she never had and writes
  // it into her copy. Carol's delete then removes the original, not the carried one. The missing
  // update only deletes, and the copy's frame names nothing Bob's page lacks, so it parks nothing
  // and the guard does not act. Delivered in order, q is deleted on Bob's page before the copy,
  // and it stays deleted.
  const SEED = "by human:seed";
  for (const delivery of ["after the copy", "before the copy"] as const) {
    const race = delivery === "after the copy";
    test(`in xy Bob types q after x, which every page has; Carol deletes it, which Alice gets; Alice Tabs; Carol's delete reaches Bob ${delivery}, through the sender relay: ${race ? "the relay race's result, which the guard cannot see, xqy, his q written by his page" : "xy"}`, async () => {
      const options = {
        author: SEED_AUTHOR,
        carol: true,
        clients: CAROL_ALICE_BOB,
        relay: "sender" as const,
      };
      await withRoom(listSeed("xy", { last: true }), options, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xy");
        typesAs(bob.view, unitId, 1, "q", "human:bob");
        room.send(bob);
        await room.settle();
        const [, typed] = liveTokens(bob.doc, unitId);
        deletesAt(carol.view, unitId, 1);
        if (race) relayPastBob(room, carol);
        else room.send(carol);
        expect(textOf(elementById(alice.doc, unitId))).toBe("xy");
        aliceTabs(room, unitId, true);
        expectBobParksNothing(room);
        await room.settle();
        expectHeld(room, unitId, { text: race ? "xqy" : "xy" });
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          const tokens = liveTokens(doc, unitId);
          expect(tokens.map(({ look }) => describeLook(look))).toEqual([
            `x (${SEED})`,
            ...(race ? ["q (by human:bob)"] : []),
            `y (${SEED})`,
          ]);
          if (race) expect(tokens[1].id).not.toBe(typed.id);
        }
      });
    });
  }
});

describe("the relay-race guard reads only what each frame adds to what the page parks: a gap one frame leaves, whether a reconnect's state answer fills it or it stays open, keeps no later replacement from placing", () => {
  const SEED = "by human:seed";
  // Carol's b reaches Alice and the server, and Bob only after Alice's Tab, whose frame deletes it
  // with the replaced element: Bob's page parks that delete, and the guard places none of his
  // logged letters there, so Carol's b stays. Where Bob then reconnects, the server's state answer
  // brings Carol's b and the parked delete applies. Either way Bob deletes z, and Alice, who has
  // not seen that, Shift-Tabs: her frame parks nothing it did not park before, so his page places
  // his delete of z in her copy.
  for (const gap of ["a reconnect fills the gap", "the gap stays open"] as const) {
    const fills = gap === "a reconnect fills the gap";
    test(`in xbayz Carol types b after b, which Alice gets and Bob does not; Bob deletes b, which Alice gets; Alice Tabs, which reaches Bob before Carol's b; ${gap}${fills ? "" : " (a control)"}; Bob deletes z; Alice, stale, Shift-Tabs, through the sender relay: Carol's b stays and z stays deleted, xbay`, async () => {
      const options = {
        author: SEED_AUTHOR,
        carol: true,
        clients: CAROL_ALICE_BOB,
        relay: "sender" as const,
      };
      await withRoom("- first\n- xbayz\n- last\n", options, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xbayz");
        typesAs(carol.view, unitId, 2, "b", "human:carol");
        relayPastBob(room, carol);
        const [, seedB] = liveTokens(bob.doc, unitId);
        deletesAt(bob.view, unitId, 1);
        room.send(bob);
        aliceTabs(room, unitId);
        expect(carryWork.withheld?.map((each) => [itemKey(each), each.kind])).toEqual([
          [seedB.id, "letter"],
        ]);
        expect(parkedReading.parkedOf(bob.doc).deletes).not.toBeNull();
        if (fills) {
          room.disconnect(bob);
          room.sync();
          room.reconnect(bob);
          expect(parkedReading.parkedOf(bob.doc)).toEqual({ deletes: null, structs: null });
        }
        await endOfTask();
        expect(textOf(elementById(bob.doc, unitId))).toBe("xbayz");
        const z = liveTokens(bob.doc, unitId)[4];
        deletesAt(bob.view, unitId, 4);
        alicePresses("Shift-Tab")(room, unitId);
        resetCarryWork();
        room.send(alice);
        expect(carryWork.withheld).toEqual([]);
        expect(carryWork.explained?.map(itemKey)).toEqual([z.id]);
        expect(parkedReading.parkedOf(bob.doc).deletes === null).toBe(fills);
        room.send(bob);
        await room.settle();
        expectHeld(room, unitId, { text: "xbay" });
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
            `x (${SEED})`,
            "b (by human:carol)",
            `a (${SEED})`,
            `y (${SEED})`,
          ]);
        }
        expect(parkedReading.parkedOf(bob.doc)).toEqual({ deletes: null, structs: null });
      });
    });
  }
});

describe("the relay-race guard withholds only the placements of the frame that parks: the page's logged letters and its absent inline nodes; the rest of the carry runs", () => {
  const SEED = "by human:seed";
  // Bob deletes b, which Alice gets, and types Q at the end, which she does not; Carol's b reaches
  // Alice and the server, and Bob only after Alice's Tab. Her frame parks Carol's b's delete on his
  // page: the guard withholds the placement of his logged b, and the same plan carries his Q into
  // her copy. With the guard lifted, the plan places his b on Carol's and carries Q the same way.
  for (const guarded of [true, false]) {
    test(`in xbayz Carol types b after b, which Alice gets and Bob does not; Bob deletes b, which Alice gets, and types Q at the end; Alice Tabs, which reaches Bob before Carol's b, through the sender relay: ${guarded ? "his b's placement withheld and his Q carried in one plan, xbayzQ" : "with the guard lifted (a control), his b placed on Carol's and his Q carried, xayzQ"}`, async () => {
      const options = {
        author: SEED_AUTHOR,
        carol: true,
        clients: CAROL_ALICE_BOB,
        relay: "sender" as const,
      };
      const play = () =>
        withRoom("- first\n- xbayz\n- last\n", options, async (room) => {
          const { bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no Carol");
          const unitId = textblockId(bob.view.state.doc, "xbayz");
          typesAs(carol.view, unitId, 2, "b", "human:carol");
          relayPastBob(room, carol);
          const [, seedB] = liveTokens(bob.doc, unitId);
          deletesAt(bob.view, unitId, 1);
          room.send(bob);
          typesAs(bob.view, unitId, 4, "Q", "human:bob");
          const q = liveTokens(bob.doc, unitId)[4];
          aliceTabs(room, unitId);
          const placed = [[seedB.id, "letter"]];
          expect(carryWork.withheld?.map((each) => [itemKey(each), each.kind])).toEqual(
            guarded ? placed : []
          );
          expect(carryWork.explained?.map(itemKey)).toEqual(guarded ? [] : [seedB.id]);
          expect(carryWork.carried?.map((run) => run.map(itemKey))).toEqual([[q.id]]);
          room.send(bob);
          await room.settle();
          expectHeld(room, unitId, { text: guarded ? "xbayzQ" : "xayzQ" });
          for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
            expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
              `x (${SEED})`,
              ...(guarded ? ["b (by human:carol)"] : []),
              `a (${SEED})`,
              `y (${SEED})`,
              `z (${SEED})`,
              "Q (by human:bob)",
            ]);
          }
        });
      await (guarded ? play() : withoutTheGuard(play));
    });
  }
});

describe("the relay race with a frame that adds nothing pending, which the relay-race guard cannot see: a copy that reaches Bob before an update it was built on, where his page parks nothing after its frame, writes his break a second time, places his deletes on the copies of other writers' letters, and writes his letter in the wrong place", () => {
  // A frame names an update the page lacks only where the room still held it live when it applied
  // the copy: a third writer's delete of Carol's whole update that reached the room first leaves
  // the room's frame naming none of it. A missed delete names nothing the page lacks at all. In
  // both, Bob's page reads the copy against an element that is not the one the copy was made from:
  // the copy holds a token no member stands for, or lacks a token Bob still holds live, which the
  // alignment pairs with the copy of an equal one. Delivered in order, every update the copy was
  // built on reaches Bob before the copy.
  const SEED = "by human:seed";
  const OPTIONS = {
    author: SEED_AUTHOR,
    carol: true,
    clients: CAROL_ALICE_BOB,
    relay: "room" as const,
  };
  const DELIVERIES_HERE = ["after the copy", "before the copy"] as const;
  /**
   * Dave, a fourth writer, holding what the room holds, deletes the character `id` names in the
   * textblock with `unitId` as a page's binding deletes it: the text that holds it whole where it
   * is that text's only character, else through Yjs's text delete. The room applies his frame;
   * answers it for the caller to hand on.
   */
  const daveDeletes = (server: Y.Doc, unitId: string, id: string): Uint8Array => {
    const dave = new Y.Doc();
    dave.clientID = 5;
    Y.applyUpdate(dave, Y.encodeStateAsUpdate(server), RELAY);
    const frames: Uint8Array[] = [];
    dave.on("update", (update: Uint8Array) => {
      frames.push(update);
    });
    const [client, clock] = id.split(":").map(Number);
    const element = elementById(dave, unitId);
    const found = element.toArray().some((child, childIndex) => {
      if (!(child instanceof Y.XmlText)) return false;
      let index = -1;
      let live = 0;
      for (let item = child._start; item !== null; item = item.right) {
        if (item.deleted || !item.countable) continue;
        const { id: start, length } = item;
        if (start.client === client && clock >= start.clock && clock < start.clock + length) {
          index = live + clock - start.clock;
        }
        live += length;
      }
      if (index < 0) return false;
      if (live === 1) element.delete(childIndex, 1);
      else child.delete(index, 1);
      return true;
    });
    dave.destroy();
    const [frame] = frames;
    if (!found || frames.length !== 1) throw new Error("Dave deleted nothing");
    Y.applyUpdate(server, frame, RELAY);
    return frame;
  };
  /** Whether the room holds deleted every struct of what Carol wrote that Bob lacked. */
  const roomDeletedAll = (room: Room, carols: Uint8Array): boolean => {
    const deleted = Y.createDeleteSetFromStructStore(room.server.store);
    return Y.decodeUpdate(carols).structs.every((struct) => Y.isDeleted(deleted, struct.id));
  };
  /** Hands each page what the room holds that it lacks, as a reconnect's SyncStep2 does. */
  const catchUp = (room: Room): void => {
    for (const page of room.pages) {
      const update = Y.encodeStateAsUpdate(room.server, Y.encodeStateVector(page.doc));
      Y.applyUpdate(page.doc, update, RELAY);
    }
  };
  const ids = (doc: Y.Doc, unitId: string) => liveTokens(doc, unitId).map(({ id }) => id);

  for (const delivery of DELIVERIES_HERE) {
    const race = delivery === "after the copy";
    test(`in c, a break and y, Bob puts a break at the start and Alice deletes the seed's c and break, which every page has; Carol types c before his break, which Alice gets; Dave deletes Carol's c, which reaches the room before Alice's Tab and Alice after it; Alice Tabs; ${race ? "Carol's c and Dave's delete reach Bob after the copy" : "Carol's c and Dave's delete reach Bob before the copy (a control)"}, through the room relay: ${race ? "the relay race with a frame that adds nothing pending, worse than main: his break reads twice, once written by his page" : "his break reads once, Alice's copy of it"}`, async () => {
      await withRoom(listSeed("c\ny", { last: true }), OPTIONS, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "c\ny");
        await carolTypesBeforeBobsBreak(room, carol, unitId);
        const carols = Y.encodeStateAsUpdate(carol.doc, Y.encodeStateVector(bob.doc));
        if (race) relayPastBob(room, carol);
        else room.send(carol);
        expect(textOf(elementById(alice.doc, unitId))).toBe("c<hardbreak>y");
        const [typed] = liveTokens(room.server, unitId);
        expect(describeLook(typed.look)).toBe("c (by human:carol)");
        const dave = daveDeletes(room.server, unitId, typed.id);
        expect(roomDeletedAll(room, carols)).toBe(true);
        if (!race) for (const page of [bob, carol]) Y.applyUpdate(page.doc, dave, RELAY);
        aliceTabs(room, unitId, true);
        expectBobParksNothing(room);
        await room.settle();
        catchUp(room);
        await room.settle();
        expectHeld(room, unitId, { text: race ? "<hardbreak>c<hardbreak>y" : "c<hardbreak>y" });
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          expect(breakWriters(doc, unitId)).toEqual(race ? [4, 3] : [3]);
        }
      });
    });
  }

  // The binding writes a letter typed in a run of equal letters after the run, and deletes the
  // last of such a run (y-prosemirror's `simpleDiff`), so Bob deletes Carol's middle b while q
  // stands after it, then q, and her later b lands after the run.
  for (const delivery of DELIVERIES_HERE) {
    const race = delivery === "after the copy";
    test(`in xy Carol types bbqb after x, and Bob deletes her second b, then q, which every page has; Carol types b after her b's, which Alice gets; Dave deletes that b, which reaches the room before Alice's Tab and Alice after it; Alice Tabs; ${race ? "Carol's b and Dave's delete reach Bob after the copy" : "Carol's b and Dave's delete reach Bob before the copy (a control)"}, through the room relay: ${race ? "the relay race with a frame that adds nothing pending, a wrong delete of her letter that reads as the trace does: xbby, the copy of her earlier b deleted and the copy of the b Dave deleted in its place" : "xbbby, the b Dave deleted back, as at main"}`, async () => {
      await withRoom(listSeed("xy", { last: true }), OPTIONS, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xy");
        typesAs(carol.view, unitId, 1, "bbqb", "human:carol");
        room.send(carol);
        await room.settle();
        const [x, first, logged, q, last, y] = liveTokens(bob.doc, unitId);
        deletesAt(bob.view, unitId, 2);
        deletesAt(bob.view, unitId, 2);
        expect(ids(bob.doc, unitId)).toEqual([x, first, last, y].map(({ id }) => id));
        expect([logged.letter, q.letter]).toEqual(["b", "q"]);
        room.send(bob);
        await room.settle();
        typesAs(carol.view, unitId, 3, "b", "human:carol");
        const carols = Y.encodeStateAsUpdate(carol.doc, Y.encodeStateVector(bob.doc));
        if (race) relayPastBob(room, carol);
        else room.send(carol);
        expect(textOf(elementById(alice.doc, unitId))).toBe("xbbby");
        const typed = liveTokens(room.server, unitId)[3];
        expect(itemKey(Y.decodeUpdate(carols).structs[0].id)).toBe(typed.id);
        const dave = daveDeletes(room.server, unitId, typed.id);
        expect(roomDeletedAll(room, carols)).toBe(true);
        if (!race) for (const page of [bob, carol]) Y.applyUpdate(page.doc, dave, RELAY);
        aliceTabs(room, unitId, true);
        expectBobParksNothing(room);
        const copy = ids(bob.doc, unitId);
        expect(copy).toHaveLength(5);
        expect(carryWork.explained?.map(itemKey)).toEqual(race ? [logged.id] : []);
        await room.settle();
        catchUp(room);
        await room.settle();
        expectHeld(room, unitId, { text: race ? "xbby" : "xbbby" });
        const [copiedX, copiedFirst, , copiedDaves, copiedY] = copy;
        expect(ids(bob.doc, unitId)).toEqual(
          race ? [copiedX, copiedFirst, copiedDaves, copiedY] : copy
        );
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
            `x (${SEED})`,
            ...Array.from({ length: race ? 2 : 3 }, () => "b (by human:carol)"),
            `y (${SEED})`,
          ]);
        }
      });
    });
  }

  // The seed's break ends its text, so Carol's delete of it merges no texts, and his break reaches
  // her only after it, so the break she deletes is the seed's: next to his, the binding would
  // delete either.
  for (const delivery of DELIVERIES_HERE) {
    const race = delivery === "after the copy";
    test(`in c and a break, Bob puts a break after the seed's break, which Alice and the room get; Carol, before his break reaches her, deletes the seed's break, which Alice gets; Alice Tabs; ${race ? "Carol's delete reaches Bob after the copy" : "Carol's delete reaches Bob before the copy (a control)"}, through the room relay: ${race ? "the relay race with a frame that adds nothing pending, worse than main: his break reads twice, once written by his page" : "his break reads once, Alice's copy of it"}`, async () => {
      const seeded = parse(listSeed("c\ny", { last: true }));
      let y = -1;
      seeded.descendants((node, pos) => {
        if (node.isText && node.text === "y") y = pos;
      });
      const seed = EditorState.create({ doc: seeded }).tr.delete(y, y + 1).doc;
      await withRoom(seed, OPTIONS, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "c\n");
        bobWrites(["break", 2])(bob.view, unitId);
        const bobs = Y.encodeStateAsUpdate(bob.doc, Y.encodeStateVector(alice.doc));
        Y.applyUpdate(room.server, bobs, RELAY);
        Y.applyUpdate(alice.doc, bobs, RELAY);
        expect(textOf(elementById(alice.doc, unitId))).toBe("c<hardbreak><hardbreak>");
        deletesAt(carol.view, unitId, 1);
        if (race) relayPastBob(room, carol);
        else room.send(carol);
        Y.applyUpdate(carol.doc, bobs, RELAY);
        for (const doc of [alice.doc, carol.doc]) {
          expect(textOf(elementById(doc, unitId))).toBe("c<hardbreak>");
          expect(breakWriters(doc, unitId)).toEqual([4]);
        }
        aliceTabs(room, unitId, true);
        expectBobParksNothing(room);
        await room.settle();
        catchUp(room);
        await room.settle();
        expectHeld(room, unitId, { text: race ? "c<hardbreak><hardbreak>" : "c<hardbreak>" });
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          expect(breakWriters(doc, unitId)).toEqual(race ? [3, 4] : [3]);
        }
      });
    });
  }

  // Alice's delete of a keeps Carol's delete on the first b: the binding deletes the last of a run
  // of equal letters.
  for (const delivery of DELIVERIES_HERE) {
    const race = delivery === "after the copy";
    test(`in xbaby Carol deletes the first b, and Alice, who gets it, deletes a; Bob types q before the last b, which Alice does not get before her Tab; Alice Tabs; ${race ? "Carol's delete reaches Bob after the copy, Alice's before it" : "Carol's delete and Alice's reach Bob before the copy (a control)"}, through the room relay: ${race ? "the relay race with a frame that adds nothing pending: xbqy, his q written after the b left" : "xqby"}`, async () => {
      await withRoom(listSeed("xbaby", { last: true }), OPTIONS, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xbaby");
        const [, first, , last] = liveTokens(bob.doc, unitId);
        deletesAt(carol.view, unitId, 1);
        expect(ids(carol.doc, unitId)).not.toContain(first.id);
        if (race) relayPastBob(room, carol);
        else room.send(carol);
        deletesAt(alice.view, unitId, 1);
        room.send(alice);
        typesAs(bob.view, unitId, ids(bob.doc, unitId).indexOf(last.id), "q", "human:bob");
        expect(textOf(elementById(bob.doc, unitId))).toBe(race ? "xbqby" : "xqby");
        expect(textOf(elementById(alice.doc, unitId))).toBe("xby");
        aliceTabs(room, unitId, true);
        expectBobParksNothing(room);
        room.send(bob);
        await room.settle();
        catchUp(room);
        await room.settle();
        expectHeld(room, unitId, { text: race ? "xbqy" : "xqby" });
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual([
            `x (${SEED})`,
            ...(race ? [`b (${SEED})`, "q (by human:bob)"] : ["q (by human:bob)", `b (${SEED})`]),
            `y (${SEED})`,
          ]);
        }
      });
    });
  }

  // Alice's z, typed and deleted in the frame of her copy, reaches Bob collected, so he builds no
  // members and the window's count rule decides alone.
  for (const delivery of DELIVERIES_HERE) {
    const race = delivery === "after the copy";
    test(`in x, a, b, a, b, strong a, y Bob deletes the first a, which every page has; Carol deletes the first b, which Alice gets; Bob deletes the second b and the strong a, which Alice does not get before her Tab; Alice types and deletes z, then Tabs, one merged frame; ${race ? "Carol's delete reaches Bob after the copy" : "Carol's delete reaches Bob before the copy (a control)"}, through the room relay: ${race ? "the relay race with a frame that adds nothing pending, worse than main: xbay, the copy of the seed's plain a deleted and his later deletes lost" : "xay"}`, async () => {
      await withRoom("- first\n- xabab**a**y\n- last\n", OPTIONS, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xababay");
        const [x, firstA, firstB, a, secondB, strongA, y] = liveTokens(bob.doc, unitId);
        deletesAt(bob.view, unitId, 1);
        room.send(bob);
        await room.settle();
        deletesAt(carol.view, unitId, 1);
        expect(ids(carol.doc, unitId)).toEqual([x, a, secondB, strongA, y].map(({ id }) => id));
        if (race) relayPastBob(room, carol);
        else room.send(carol);
        deletesAt(bob.view, unitId, ids(bob.doc, unitId).indexOf(secondB.id));
        deletesAt(bob.view, unitId, ids(bob.doc, unitId).indexOf(strongA.id));
        expect(ids(bob.doc, unitId)).toEqual(
          (race ? [x, firstB, a, y] : [x, a, y]).map(({ id }) => id)
        );
        typesAs(alice.view, unitId, 1, "z", "human:alice");
        deletesAt(alice.view, unitId, 1);
        expect(textOf(elementById(alice.doc, unitId))).toBe("xabay");
        aliceTabs(room, unitId, true);
        expectBobParksNothing(room);
        expect(carryWork.explained?.map(itemKey)).toEqual(
          race ? [firstA.id] : [secondB.id, strongA.id]
        );
        room.send(bob);
        await room.settle();
        catchUp(room);
        await room.settle();
        expectHeld(room, unitId, { text: race ? "xbay" : "xay" });
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          expect(liveTokens(doc, unitId).map(({ look }) => describeLook(look))).toEqual(
            race
              ? [`x (${SEED})`, `b (${SEED})`, `a (${SEED}, strong)`, `y (${SEED})`]
              : [`x (${SEED})`, `a (${SEED})`, `y (${SEED})`]
          );
        }
      });
    });
  }
});

describe("a hard break Bob deletes and another he inserts are told apart by nothing", () => {
  /** Each row: the steps, the seed, the unit's text, Bob's edits, Alice's writes, and what every
   * surface reads with the seed text unauthored and with it authored. */
  const ROWS: readonly (readonly [
    string,
    string,
    string,
    (view: EditorView, unitId: string) => void,
    readonly Replace[],
    string,
    string,
  ])[] = [
    // Bob's new break, at the start, stands before every item of his element, so no way of
    // Alice's copy into it pairs her break with his: his break is carried at the start, his delete
    // of b holds, and her copy of the break he deleted comes back, as the inline-node limit states.
    [
      "in b<hard break>cdf Bob deletes the break, then b, then puts a break at the start; Alice, stale, Tabs",
      "- first\n- b\\\n  cdf\n",
      "b\ncdf",
      bobEdits(1, 0, ["break", 0]),
      [alicePresses("Tab")],
      "<hardbreak><hardbreak>cdf",
      "<hardbreak><hardbreak>cdf",
    ],
    // Bob's break after b writes c and d again with his ids, and Alice's copy holds the c after b
    // and before her copy of the deleted break: the alignment cannot match Bob's c to it, so his
    // c is carried and c reads twice. Where the seed text names its author, Bob's c carries that
    // authorship, and the c of Alice's copy that nothing matched is one of its look: the carry
    // leaves his c out, and c reads once.
    [
      "in bc<hard break>d Bob deletes the break, puts one after b, then deletes d, then b; Alice, stale, types Z at the start and Tabs",
      "- first\n- bc\\\n  d\n",
      "bc\nd",
      bobEdits(2, ["break", 1], 3, 0),
      [aliceTypes(0, "Z"), alicePresses("Tab")],
      "Zc<hardbreak>c",
      "Zc<hardbreak>",
    ],
  ];
  for (const [steps, markdown, unitText, remove, writes, unauthored, authoredText] of ROWS) {
    for (const authored of [false, true]) {
      const text = authored ? authoredText : unauthored;
      const seed = authored ? ", the seed text authored" : "";
      const options = authored ? { author: "human:seed" } : {};
      for (const relay of ["sender", "room"] as const) {
        for (const via of VIAS) {
          for (const order of ORDERS) {
            const which = order === "the typing first" ? "Bob's edits" : "Alice's writes";
            test(`${steps}${seed}; ${which} first, through the ${relay} relay, ${via}: ${text}`, async () => {
              await withRoom(markdown, { ...options, relay }, async (room) => {
                const unitId = await deleteBesideATab(
                  room,
                  remove,
                  unitText,
                  relay,
                  via,
                  order,
                  writes
                );
                expectHeld(room, unitId, { text });
              });
            });
          }
        }
      }
    }
  }
});

/**
 * Picks from a seed (mulberry32): `pick(n)` answers a whole number below `n`, the same for one
 * seed on every run, so a failure reproduces from its seed.
 */
function seeded(seed: number): (n: number) => number {
  let state = seed >>> 0;
  return (n) => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return Math.floor((((t ^ (t >>> 14)) >>> 0) / 4_294_967_296) * n);
  };
}

/** The pages' client ids in each order a seed may give them, so either writer wins a tie. */
const CLIENT_ORDERS = [
  [2, 3, 4],
  [2, 4, 3],
  [3, 2, 4],
  [3, 4, 2],
  [4, 2, 3],
  [4, 3, 2],
].map(([alice, bob, carol]) => ({ alice, bob, carol }));

/** A character or inline node of a textblock, by the id of its Yjs item. */
interface Token {
  readonly id: string;
  /** The character, or undefined for an inline node. */
  readonly letter: string | undefined;
  /** What a reader sees of it: the character and its marks, or the node and its attributes. */
  readonly look: string;
}

function itemKey({ client, clock }: { readonly client: number; readonly clock: number }): string {
  return `${client}:${clock}`;
}

/**
 * The look of each character of `text`, deleted ones included, by id: its marks are the formats
 * before it that `counts` keeps, as Yjs reads a text's formats.
 */
function looksIn(text: Y.XmlText, counts: (format: Y.Item) => boolean): Map<string, string> {
  const looks = new Map<string, string>();
  const marks: Record<string, unknown> = {};
  for (let item = text._start; item !== null; item = item.right) {
    const { content } = item;
    if (content instanceof Y.ContentFormat) {
      if (!counts(item)) continue;
      if (content.value === null) delete marks[content.key];
      else marks[content.key] = content.value;
    } else if (content instanceof Y.ContentString) {
      const look = marksKey(marks);
      for (let at = 0; at < content.str.length; at++) {
        looks.set(
          itemKey({ client: item.id.client, clock: item.id.clock + at }),
          content.str[at] + look
        );
      }
    }
  }
  return looks;
}

/** The visible tokens of the textblock with `unitId` in `doc`, in order. */
function liveTokens(doc: Y.Doc, unitId: string): Token[] {
  const tokens: Token[] = [];
  for (const child of elementById(doc, unitId).toArray()) {
    if (!(child instanceof Y.XmlText)) {
      if (child._item === null || !(child instanceof Y.XmlElement)) continue;
      const look = `<${child.nodeName}${marksKey(child.getAttributes())}>`;
      tokens.push({ id: itemKey(child._item.id), letter: undefined, look });
      continue;
    }
    const looks = looksIn(child, (format) => !format.deleted);
    for (let item = child._start; item !== null; item = item.right) {
      if (item.deleted || !(item.content instanceof Y.ContentString)) continue;
      const { client, clock } = item.id;
      const { str } = item.content;
      for (let at = 0; at < str.length; at++) {
        const id = itemKey({ client, clock: clock + at });
        tokens.push({ id, letter: str[at], look: looks.get(id) ?? str[at] });
      }
    }
  }
  return tokens;
}

/** An item of a textblock in Yjs order: its first id, and how many ids it holds. */
interface Placed {
  readonly client: number;
  readonly clock: number;
  readonly length: number;
}

/**
 * Every item of the textblock with `unitId` in `doc` in Yjs order, deleted ones too: each
 * character of its texts, a deleted text Yjs keeps included, and each other child: an inline
 * node, or a deleted text whose characters Yjs collected.
 */
function itemsInOrder(doc: Y.Doc, unitId: string): Placed[] {
  const items: Placed[] = [];
  for (let child = elementById(doc, unitId)._start; child !== null; child = child.right) {
    const { content } = child;
    if (!(content instanceof Y.ContentType && content.type instanceof Y.XmlText)) {
      items.push({ client: child.id.client, clock: child.id.clock, length: child.length });
      continue;
    }
    for (let item = content.type._start; item !== null; item = item.right) {
      if (item.content instanceof Y.ContentFormat) continue;
      items.push({ client: item.id.client, clock: item.id.clock, length: item.length });
    }
  }
  return items;
}

/** Where in `items` the item holding `id` stands. */
function placeOf(items: readonly Placed[], id: string): number | undefined {
  const [client, clock] = id.split(":").map(Number);
  const at = items.findIndex(
    (item) => item.client === client && item.clock <= clock && clock < item.clock + item.length
  );
  return at < 0 ? undefined : at;
}

/**
 * The source of each token of the seed's unit with `unitId` in `doc`: `o0`, `o1`… for its
 * characters in order, and `break` for its hard break. A generated row names Alice's typing `a0`…
 * and Carol's `c0`…, and gives a rewrite, a restore or a copy the source of the item it writes
 * again.
 */
function seedSources(doc: Y.Doc, unitId: string): Map<string, string> {
  const sources = new Map<string, string>();
  let index = 0;
  for (const { id, letter } of liveTokens(doc, unitId)) {
    sources.set(id, letter === undefined ? "break" : `o${index++}`);
  }
  return sources;
}

/** The checked state of the element holding the textblock with `unitId` in `doc`, as JSON. */
function checkedOf(doc: Y.Doc, unitId: string): string {
  const parent = elementById(doc, unitId)._item?.parent;
  return JSON.stringify(
    parent instanceof Y.XmlElement ? (parent.getAttribute("checked") ?? null) : null
  );
}

/** The attributes of the textblock with `unitId` in `doc` and of the element holding it. */
function attributesOf(doc: Y.Doc, unitId: string): string {
  const unit = elementById(doc, unitId);
  const parent = unit._item?.parent;
  const item = parent instanceof Y.XmlElement ? parent.getAttributes() : null;
  return marksKey({ item, unit: unit.getAttributes() });
}

/** A letter or inline element of a text, by id, and a letter's look where a write record reads it. */
interface TextLetter {
  readonly id: string;
  readonly letter: string | undefined;
  readonly look?: string;
}

/**
 * For each transaction of a carry's write on `doc` that added items for the page's client, those
 * items in clock order, each character, by id with its character, and each inline element; the
 * letters of the text it wrote into, before the write and after it, in order, each in its look
 * then; and the letters and inline elements of the element holding that text, or the inline
 * element it added, before and after, in order.
 */
function recordCarryWrites(doc: Y.Doc): {
  readonly added: readonly TextLetter[];
  readonly before: readonly TextLetter[];
  readonly after: readonly TextLetter[];
  readonly beforeUnit: readonly TextLetter[];
  readonly afterUnit: readonly TextLetter[];
}[] {
  const writes: {
    added: TextLetter[];
    before: TextLetter[];
    after: TextLetter[];
    beforeUnit: TextLetter[];
    afterUnit: TextLetter[];
  }[] = [];
  doc.on("afterTransaction", (transaction: Y.Transaction) => {
    if (!transaction.local || transaction.meta.get(STRUCTURAL_CARRY_META) === undefined) return;
    const start = transaction.beforeState.get(doc.clientID) ?? 0;
    const end = transaction.afterState.get(doc.clientID) ?? 0;
    const added: TextLetter[] = [];
    let text: Y.XmlText | undefined;
    let unit: Y.XmlElement | undefined;
    for (const struct of doc.store.clients.get(doc.clientID) ?? []) {
      if (!(struct instanceof Y.Item) || struct.deleted) continue;
      const { client, clock } = struct.id;
      if (clock + struct.length <= start || clock >= end) continue;
      const { content } = struct;
      if (content instanceof Y.ContentString) {
        if (struct.parent instanceof Y.XmlText) text ??= struct.parent;
        for (let at = Math.max(0, start - clock); at < content.str.length; at++) {
          added.push({ id: itemKey({ client, clock: clock + at }), letter: content.str[at] });
        }
      } else if (content instanceof Y.ContentType && content.type instanceof Y.XmlElement) {
        if (struct.parent instanceof Y.XmlElement) unit ??= struct.parent;
        added.push({ id: itemKey(struct.id), letter: undefined });
      }
    }
    if (added.length === 0) return;
    // Whether a letter or element counts before the write, and after it.
    const counts = (item: Y.Item, clock: number) => [
      !(item.id.client === doc.clientID && clock >= start) &&
        (!item.deleted || Y.isDeleted(transaction.deleteSet, Y.createID(item.id.client, clock))),
      !item.deleted,
    ];
    const lettersOf = (of: Y.XmlText | undefined, before: TextLetter[], after: TextLetter[]) => {
      if (of === undefined) return;
      const looksThen = looksIn(
        of,
        (format) =>
          !(format.id.client === doc.clientID && format.id.clock >= start) &&
          (!format.deleted || Y.isDeleted(transaction.deleteSet, format.id))
      );
      const looksNow = looksIn(of, (format) => !format.deleted);
      for (let item = of._start; item !== null; item = item.right) {
        if (!(item.content instanceof Y.ContentString)) continue;
        for (let at = 0; at < item.content.str.length; at++) {
          const clock = item.id.clock + at;
          const id = itemKey({ client: item.id.client, clock });
          const letter = item.content.str[at];
          const [then, now] = counts(item, clock);
          if (then) before.push({ id, letter, look: looksThen.get(id) });
          if (now) after.push({ id, letter, look: looksNow.get(id) });
        }
      }
    };
    const before: TextLetter[] = [];
    const after: TextLetter[] = [];
    lettersOf(text, before, after);
    const beforeUnit: TextLetter[] = [];
    const afterUnit: TextLetter[] = [];
    const holder = text?._item?.parent;
    if (holder instanceof Y.XmlElement) unit ??= holder;
    for (let child = unit?._start ?? null; child !== null; child = child.right) {
      if (!(child.content instanceof Y.ContentType)) continue;
      if (child.content.type instanceof Y.XmlText) {
        lettersOf(child.content.type, beforeUnit, afterUnit);
      } else if (child.content.type instanceof Y.XmlElement) {
        const inline = { id: itemKey(child.id), letter: undefined };
        const [then, now] = counts(child, child.id.clock);
        if (then) beforeUnit.push(inline);
        if (now) afterUnit.push(inline);
      }
    }
    writes.push({ added, after, afterUnit, before, beforeUnit });
  });
  return writes;
}

/**
 * Whether `transaction` brought a struct that is not a `Y.Item`, one its sender had already
 * collected: the test `collectedArrived` makes.
 */
function broughtCollected(transaction: Y.Transaction): boolean {
  let found = false;
  carryRead.forEachNewStruct(transaction, (struct) => {
    found = !(struct instanceof Y.Item);
    return found;
  });
  return found;
}

/** A letter of a copy whose content Yjs collected: it stands for any letter, never a hard break. */
const COLLECTED_LETTER = "a collected letter";

/**
 * The letters and hard breaks of the textblock with `unitId` in `doc` right after `transaction`,
 * as the carry reads the copy it aligns against: the live ones and those the transaction wrote
 * and deleted, a hard break as "\n" and a letter whose content Yjs collected as
 * `COLLECTED_LETTER`.
 */
function copyAfter(doc: Y.Doc, unitId: string, transaction: Y.Transaction): string[] {
  const tokens: string[] = [];
  for (let child = elementById(doc, unitId)._start; child !== null; child = child.right) {
    const read = !child.deleted || carryRead.addedBy(transaction, child);
    if (!read || !(child.content instanceof Y.ContentType)) continue;
    const { type } = child.content;
    if (type instanceof Y.XmlElement) tokens.push("\n");
    if (!(type instanceof Y.XmlText)) continue;
    for (let item = type._start; item !== null; item = item.right) {
      if (item.deleted && !carryRead.addedBy(transaction, item)) continue;
      const { content } = item;
      if (content instanceof Y.ContentString) tokens.push(...content.str);
      if (content instanceof Y.ContentDeleted) {
        tokens.push(...Array.from({ length: content.len }, () => COLLECTED_LETTER));
      }
    }
  }
  return tokens;
}

/**
 * How many tokens `left` and `right` hold in the same order, at most, where a collected letter of
 * `right` holds any letter of `left`.
 */
function commonLength(left: readonly string[], right: readonly string[]): number {
  let row = new Array<number>(right.length + 1).fill(0);
  for (const each of left) {
    const next = [0];
    for (const [j, other] of right.entries()) {
      const holds = other === each || (other === COLLECTED_LETTER && each !== "\n");
      next.push(holds ? row[j] + 1 : Math.max(row[j + 1], next[j]));
    }
    row = next;
  }
  return row[right.length];
}

/**
 * Whether an optimal alignment of `unit` against `copy`, by content ("\n" for a hard break, and
 * `COLLECTED_LETTER` in the copy), can pair the break at `at` of `unit` with a break of `copy`:
 * forced onto one, the most tokens the two hold in the same order stays the same.
 */
function pairsWithBreak(unit: readonly string[], copy: readonly string[], at: number): boolean {
  if (at < 0) return false;
  const most = commonLength(unit, copy);
  return copy.some(
    (each, j) =>
      each === "\n" &&
      commonLength(unit.slice(0, at), copy.slice(0, j)) +
        1 +
        commonLength(unit.slice(at + 1), copy.slice(j + 1)) ===
        most
  );
}

/** Where a carry's write wrote a letter again for one it deleted, read by place. */
interface RewriteGap {
  /** The letter written again. */
  readonly next: string;
  /** The letters or nodes the write kept on either side of the gap, null at an element's end. */
  readonly left: string | null;
  readonly right: string | null;
  /** The other letters written again in the gap, before this one and after it. */
  readonly before: readonly string[];
  readonly after: readonly string[];
}

/**
 * Counts the characters that a carry's write on `doc` deleted and wrote again with the same look
 * in the same transaction, read before Yjs collects them: a carry can delete a whole text, and
 * the characters that write deletes in it count too. Each pairs, by id, with the character
 * written again for it, the first of its look in Yjs order for the first deleted (`pairs`). By
 * place (`gaps`), in each gap between the letters and nodes the write kept in an element, the
 * letters it deleted pair one to one, in order, with the letters it wrote there of equal look.
 */
function recordCarryRewrites(doc: Y.Doc): {
  rewrites: number;
  /** The look each letter the write deleted had before it. */
  readonly looks: Map<string, string>;
  readonly pairs: Map<string, string>;
  readonly gaps: Map<string, RewriteGap>;
} {
  const record = {
    gaps: new Map<string, RewriteGap>(),
    looks: new Map<string, string>(),
    pairs: new Map<string, string>(),
    rewrites: 0,
  };
  doc.on("afterTransaction", (transaction: Y.Transaction) => {
    const ranges: readonly ItemRange[] | undefined = transaction.meta.get(STRUCTURAL_CARRY_META);
    if (!transaction.local || ranges === undefined) return;
    const start = transaction.beforeState.get(doc.clientID) ?? 0;
    const end = transaction.afterState.get(doc.clientID) ?? 0;
    const wroteNow = (item: Y.Item) => item.id.client === doc.clientID && item.id.clock >= start;
    // The looks each text had before the write, and has after it.
    const lookOf = (item: Y.Item, id: string, before: boolean): string | undefined => {
      if (!(item.parent instanceof Y.XmlText)) return undefined;
      const counts = before
        ? (format: Y.Item) =>
            !wroteNow(format) && (!format.deleted || Y.isDeleted(transaction.deleteSet, format.id))
        : (format: Y.Item) => !format.deleted;
      return looksIn(item.parent, counts).get(id);
    };
    const gone: { readonly id: string; readonly look: string }[] = [];
    const collect = (item: Y.Item, from: number, to: number): void => {
      if (item.content instanceof Y.ContentString) {
        for (let clock = from; clock < to; clock++) {
          const id = Y.createID(item.id.client, clock);
          if (!Y.isDeleted(transaction.deleteSet, id)) continue;
          gone.push({ id: itemKey(id), look: lookOf(item, itemKey(id), true) ?? "" });
        }
      } else if (item.content instanceof Y.ContentType) {
        for (let child = item.content.type._start; child !== null; child = child.right) {
          collect(child, child.id.clock, child.id.clock + child.length);
        }
      }
    };
    for (const { id, length } of ranges) {
      for (let clock = id.clock; clock < id.clock + length; clock++) {
        collect(Y.getItem(doc.store, Y.createID(id.client, clock)), clock, clock + 1);
      }
    }
    const written = new Map<string, string[]>();
    for (const struct of doc.store.clients.get(doc.clientID) ?? []) {
      if (!(struct instanceof Y.Item) || struct.id.clock < start || struct.id.clock >= end)
        continue;
      if (struct.deleted || !(struct.content instanceof Y.ContentString)) continue;
      for (let at = 0; at < struct.length; at++) {
        const id = itemKey({ ...struct.id, clock: struct.id.clock + at });
        const look = lookOf(struct, id, false);
        if (look !== undefined) written.set(look, [...(written.get(look) ?? []), id]);
      }
    }
    for (const { id, look } of gone) {
      record.looks.set(id, look);
      const left = written.get(look) ?? [];
      const next = left.shift();
      if (next === undefined) continue;
      record.pairs.set(id, next);
      record.rewrites += 1;
    }
    const elements = new Set<Y.XmlElement>();
    for (const { id } of gone) {
      const [client, clock] = id.split(":").map(Number);
      const item = Y.getItem(doc.store, Y.createID(client, clock));
      const text = item instanceof Y.Item ? item.parent : undefined;
      const element = text instanceof Y.XmlText ? text._item?.parent : undefined;
      if (element instanceof Y.XmlElement) elements.add(element);
    }
    for (const element of elements) {
      type Gap = {
        left: string | null;
        gone: { id: string; look: string }[];
        written: { id: string; look: string }[];
      };
      const gaps: (Gap & { right: string | null })[] = [];
      let gap: Gap = { gone: [], left: null, written: [] };
      const visit = (item: Y.Item, clock: number, look: () => string | undefined) => {
        const id = itemKey({ client: item.id.client, clock });
        const now = item.id.client === doc.clientID && clock >= start;
        if (!item.deleted && !now) {
          gaps.push({ ...gap, right: id });
          gap = { gone: [], left: id, written: [] };
        } else if (!item.deleted) {
          gap.written.push({ id, look: look() ?? "" });
        } else if (!now && Y.isDeleted(transaction.deleteSet, Y.createID(item.id.client, clock))) {
          gap.gone.push({ id, look: look() ?? "" });
        }
      };
      for (let child = element._start; child !== null; child = child.right) {
        if (!(child.content instanceof Y.ContentType)) continue;
        const { type } = child.content;
        if (type instanceof Y.XmlElement) {
          visit(child, child.id.clock, () => undefined);
          continue;
        }
        for (let item = type._start; item !== null; item = item.right) {
          if (!(item.content instanceof Y.ContentString)) continue;
          for (let clock = item.id.clock; clock < item.id.clock + item.length; clock++) {
            const id = itemKey({ client: item.id.client, clock });
            visit(item, clock, () => lookOf(item, id, item.deleted));
          }
        }
      }
      gaps.push({ ...gap, right: null });
      for (const { gone: deleted, left, right, written: wrote } of gaps) {
        const paired: [string, string][] = [];
        let from = 0;
        for (const { id, look } of deleted) {
          const k = wrote.findIndex((each, j) => j >= from && each.look === look);
          if (k < 0) continue;
          paired.push([id, wrote[k].id]);
          from = k + 1;
        }
        for (const [p, [old, next]] of paired.entries()) {
          record.gaps.set(old, {
            after: paired.slice(p + 1).map(([, each]) => each),
            before: paired.slice(0, p).map(([, each]) => each),
            left,
            next,
            right,
          });
        }
      }
    }
  });
  return record;
}

/**
 * Whether the letter whose item is `id` stands in `read`: as that item, or as the letter a carry's
 * write wrote again for it by place (`gaps`, one map for each page), where that letter is live,
 * no item `carried` holds (another letter's carried copy), between the letters or nodes the write
 * kept around the gap, and in its order among the gap's letters written again.
 */
function standsRewritten(
  id: string,
  read: readonly Token[],
  gaps: readonly ReadonlyMap<string, RewriteGap>[],
  carried: ReadonlySet<string>
): boolean {
  const at = new Map(read.map((token, k) => [token.id, k]));
  for (let each = id; ; ) {
    if (at.has(each)) return true;
    const gap = gaps.map((found) => found.get(each)).find((found) => found !== undefined);
    if (gap === undefined || carried.has(gap.next)) return false;
    const k = at.get(gap.next);
    if (k !== undefined) {
      const ahead = (other: string) => (at.get(other) ?? -1) < k;
      const behind = (other: string) => !at.has(other) || (at.get(other) ?? 0) > k;
      if (gap.left !== null && at.has(gap.left) && !ahead(gap.left)) return false;
      if (gap.right !== null && !behind(gap.right)) return false;
      if (!gap.before.every((other) => !at.has(other) || ahead(other))) return false;
      if (!gap.after.every(behind)) return false;
    }
    each = gap.next;
  }
}

/** One of Bob's generated edits at a content offset of the unit, or an Undo of the one before. */
type BobEdit =
  | { readonly kind: "delete"; readonly at: number; readonly length: number }
  | { readonly kind: "break"; readonly at: number }
  | { readonly kind: "undo" };

function describeEdit(edit: BobEdit): string {
  if (edit.kind === "undo") return "undoes";
  if (edit.kind === "break") return `puts a break at ${edit.at}`;
  return `deletes ${edit.length} at ${edit.at}`;
}

/** A character Bob deleted: its item, and the index of the edit that deleted it. */
interface BobsDelete {
  readonly id: string;
  readonly edit: number;
  /** Its look in Bob's document right before the edit that deleted it. */
  readonly look: string;
}

/**
 * Whether an edit that replaced `span` tokens at `at` by `inserted` letters, in a text of no
 * inline node, was written by y-prosemirror's text diff away from the caret: the diff takes the
 * common prefix and suffix of the text before and after, so among equal letters it can insert or
 * delete other items than those at the caret, then sets marks by place. Then a kept place holds
 * another item after the edit than before it, or a place of the inserted letters holds an item
 * that was there before. An edit of an inline node splits or merges texts, which writes their
 * tails again, and is no such edit.
 */
function diffMoved(
  before: readonly Token[],
  after: readonly Token[],
  at: number,
  span: number,
  inserted: number
): boolean {
  if (before.slice(at, at + span).some(({ letter }) => letter === undefined)) return false;
  const kept = (from: number, to: number, shift: number) =>
    before.slice(from, to).some(({ id }, k) => after[from + k + shift]?.id !== id);
  const was = new Set(before.map(({ id }) => id));
  return (
    kept(0, at, 0) ||
    kept(at + span, before.length, inserted - span) ||
    after.slice(at, at + inserted).some(({ id }) => was.has(id))
  );
}

/** What Bob's edits wrote, by source, read from his document. */
interface BobsEdits {
  /** Each character he deleted and did not restore. */
  readonly deleted: ReadonlyMap<string, BobsDelete>;
  /** The characters that a hard break he inserted wrote again. */
  readonly rewritten: ReadonlySet<string>;
  /** The characters that an edit inserting or deleting a hard break wrote again. */
  readonly breakWritten: ReadonlySet<string>;
  /** Every item, letter or inline node, that an edit inserting or deleting a hard break wrote again, by id. */
  readonly breakRewrites: ReadonlySet<string>;
  /**
   * The inline nodes each of his edits removed, by edit, read by item from his document: a node an
   * edit wrote again is not among them.
   */
  readonly nodesTook: ReadonlyMap<number, readonly string[]>;
  /** Each inline node an edit wrote again, to the node it replaced, by id. */
  readonly nodeRewriteOf: ReadonlyMap<string, string>;
  /** Deleted characters whose visible neighbour before he then deleted, and undid that delete. */
  readonly restoredBefore: ReadonlySet<string>;
  /**
   * Deleted characters between the seed's hard break, deleted, and a break he inserted that
   * stays, in Yjs order; where Yjs collected a character with its text, by its place in the word.
   */
  readonly betweenBreaks: ReadonlySet<string>;
  /**
   * The sources of the letters each of his deletes took, by edit, in their order: the items his
   * document deleted, which y-prosemirror's diff can take from other places among equal letters
   * than the ones his offset named, and undone deletes too.
   */
  readonly took: ReadonlyMap<number, readonly string[]>;
  /** Every item his edits deleted, a letter they wrote again included, by id. */
  readonly goneIds: ReadonlySet<string>;
  /** Each letter his edits deleted, one they wrote again included: its edit and its look. */
  readonly goneLetters: ReadonlyMap<string, { readonly edit: number; readonly look: string }>;
  /**
   * Each item his edits wrote again, to the item it replaced, by id; an Undo's restore of such an
   * item writes that rewrite again, so it maps to the item it restores.
   */
  readonly rewriteOf: ReadonlyMap<string, string>;
  /** The look each item his edits wrote again was written with, by id. */
  readonly rewriteLooks: ReadonlyMap<string, string>;
  /** The item of the hard break each of his break edits inserted, by edit. */
  readonly inserted: ReadonlyMap<number, string>;
}

/**
 * Makes `edits` in Bob's `view`, in the unit with `unitId`, whose hard break, if any, stands
 * before the seed's `split`-th character, and reads each from his `doc`: an item y-prosemirror
 * writes again where a break splits or merges a text, or an Undo restores, takes the source of
 * the item it writes again in `sources`. `afterEach` runs after each edit, with how many are made.
 */
function writeBobsEdits(
  view: EditorView,
  doc: Y.Doc,
  unitId: string,
  edits: readonly BobEdit[],
  split: number,
  sources: Map<string, string>,
  afterEach?: (made: number) => void
): BobsEdits {
  const deleted = new Map<string, BobsDelete>();
  const rewritten = new Set<string>();
  const breakWritten = new Set<string>();
  const breakRewrites = new Set<string>();
  const nodesTook = new Map<number, string[]>();
  const nodeRewriteOf = new Map<string, string>();
  const restoredBefore = new Set<string>();
  const breaks: { readonly id: string; readonly lo: number; readonly hi: number }[] = [];
  const took = new Map<number, string[]>();
  const goneIds = new Set<string>();
  const goneLetters = new Map<string, { readonly edit: number; readonly look: string }>();
  const rewriteOf = new Map<string, string>();
  const rewriteLooks = new Map<string, string>();
  const inserted = new Map<number, string>();
  const original = [...sources].find(([, source]) => source === "break")?.[0];
  const length = [...sources.values()].filter((source) => source.startsWith("o")).length;
  const indexOf = ({ id, letter }: Token) =>
    letter === undefined ? undefined : Number(sources.get(id)?.slice(1));
  let undoable:
    | {
        readonly sources: readonly string[];
        /** The item of each letter the delete took, in the order of `sources`. */
        readonly ids: readonly string[];
        readonly neighbours: ReadonlyMap<string, string>;
      }
    | undefined;
  const undoes = edits.some(({ kind }) => kind === "undo");
  for (const [index, edit] of edits.entries()) {
    const before = liveTokens(doc, unitId);
    // The visible token before each deleted character, which this edit may delete.
    const leftOf = new Map<string, string>();
    const { schema, tr } = view.state;
    if (edit.kind === "delete") {
      const visible = new Set(before.map(({ id }) => id));
      const items = itemsInOrder(doc, unitId);
      for (const [source, { id }] of deleted) {
        const at = placeOf(items, id);
        for (let k = (at ?? 0) - 1; at !== undefined && k >= 0; k--) {
          const { client, clock, length: span } = items[k];
          const last = itemKey({ client, clock: clock + span - 1 });
          if (!visible.has(last)) continue;
          leftOf.set(source, last);
          break;
        }
      }
      const from = positionIn(view.state.doc, unitId, edit.at);
      view.dispatch(tr.delete(from, from + edit.length));
    } else if (edit.kind === "break") {
      view.dispatch(
        tr.insert(positionIn(view.state.doc, unitId, edit.at), schema.nodes.hardbreak.create())
      );
    } else {
      expect(pressKey(view, "Mod-z").defaultPrevented).toBe(true);
    }
    if (undoes) view.dispatch(closeHistory(view.state.tr));
    afterEach?.(index + 1);
    const after = liveTokens(doc, unitId);
    const was = new Set(before.map(({ id }) => id));
    const now = new Set(after.map(({ id }) => id));
    for (const { id, letter, look } of before) {
      if (now.has(id)) continue;
      goneIds.add(id);
      if (letter !== undefined) goneLetters.set(id, { edit: index, look });
    }
    const gone = before.filter(({ id, letter }) => letter !== undefined && !now.has(id));
    const added = after.filter(({ id, letter }) => letter !== undefined && !was.has(id));
    if (edit.kind === "break") {
      const breaks = after.filter(({ id, letter }) => letter === undefined && !was.has(id));
      expect(breaks).toHaveLength(1);
      inserted.set(index, breaks[0].id);
    }
    const nodesGone = before.filter(({ id, letter }) => letter === undefined && !now.has(id));
    const nodesAdded = after.filter(
      ({ id, letter }) => letter === undefined && !was.has(id) && id !== inserted.get(index)
    );
    // y-prosemirror writes the tail of a text again after the part its diff keeps, so a node it
    // wrote again pairs with a gone one from the end, as letters do below.
    const nodePairs = Math.min(nodesAdded.length, nodesGone.length);
    for (let k = 1; k <= nodePairs; k++) {
      nodeRewriteOf.set(nodesAdded[nodesAdded.length - k].id, nodesGone[nodesGone.length - k].id);
    }
    nodesTook.set(
      index,
      nodesGone.slice(0, nodesGone.length - nodePairs).map(({ id }) => id)
    );
    if (edit.kind === "undo") {
      if (undoable === undefined) throw new Error("Bob undoes no delete of characters");
      expect([gone, added.length]).toEqual([[], undoable.sources.length]);
      for (const [k, { id, look }] of added.entries()) {
        const source = undoable.sources[k];
        sources.set(id, source);
        deleted.delete(source);
        for (const [held, neighbour] of undoable.neighbours) {
          if (neighbour === source) restoredBefore.add(held);
        }
        if (rewriteOf.has(undoable.ids[k])) {
          rewriteOf.set(id, undoable.ids[k]);
          rewriteLooks.set(id, look);
        }
      }
      undoable = undefined;
      continue;
    }
    // Where a hard break splits or merges a text, y-prosemirror writes the tail of a text again,
    // after the part its diff keeps: each written letter pairs with the last gone one equal to
    // it, from the end. A gone letter it did not write again is deleted, whichever of equal
    // letters the offset named.
    const rewrites = new Map<Token, Token>();
    let paired = gone.length - 1;
    for (const token of [...added].reverse()) {
      while (paired >= 0 && gone[paired].letter !== token.letter) paired--;
      if (paired < 0) throw new Error(`Bob's edit wrote ${token.letter} again with no gone letter`);
      rewrites.set(gone[paired], token);
      paired--;
    }
    const touchesBreak =
      edit.kind === "break" ||
      before.slice(edit.at, edit.at + edit.length).some(({ letter }) => letter === undefined);
    if (touchesBreak) {
      for (const { id } of after) {
        if (!was.has(id) && id !== inserted.get(index)) breakRewrites.add(id);
      }
    }
    for (const [old, token] of rewrites) {
      rewriteOf.set(token.id, old.id);
      rewriteLooks.set(token.id, token.look);
      const source = sources.get(old.id) ?? old.id;
      sources.set(token.id, source);
      if (edit.kind === "break") rewritten.add(source);
      if (touchesBreak) breakWritten.add(source);
    }
    const lost = new Set(gone.filter((token) => !rewrites.has(token)));
    if (edit.kind === "break" && lost.size > 0) throw new Error("Bob's break deleted a letter");
    took.set(
      index,
      [...lost].map(({ id }) => sources.get(id) ?? id)
    );
    for (const token of lost)
      deleted.set(sources.get(token.id) ?? token.id, {
        edit: index,
        id: token.id,
        look: token.look,
      });
    const lettersOnly =
      edit.kind === "delete" &&
      before.slice(edit.at, edit.at + edit.length).every(({ letter }) => letter !== undefined);
    const taken = new Set([...lost].map(({ id }) => id));
    const neighbours = new Map(
      [...leftOf].flatMap(([source, id]) =>
        taken.has(id) ? [[source, sources.get(id) ?? id] as const] : []
      )
    );
    undoable = lettersOnly
      ? {
          ids: [...lost].map(({ id }) => id),
          neighbours,
          sources: [...lost].map(({ id }) => sources.get(id) ?? id),
        }
      : undefined;
    if (edit.kind !== "break") continue;
    // The break's place in the word: between the letters around it, and on its side of the
    // seed's break while that stays.
    const node = after.find(({ id, letter }) => letter === undefined && !was.has(id));
    if (node === undefined) throw new Error("Bob's break wrote no inline node");
    let lo = 0;
    let hi = length;
    for (let k = edit.at - 1; k >= 0; k--) {
      const index = indexOf(before[k]);
      if (index === undefined) continue;
      lo = index + 1;
      break;
    }
    for (let k = edit.at; k < before.length; k++) {
      const index = indexOf(before[k]);
      if (index === undefined) continue;
      hi = index;
      break;
    }
    const seedBreak = before.findIndex(({ id }) => id === original);
    if (seedBreak >= 0 && seedBreak < edit.at) lo = Math.max(lo, split);
    if (seedBreak >= edit.at) hi = Math.min(hi, split);
    breaks.push({ hi, id: node.id, lo });
  }
  const visible = new Set(liveTokens(doc, unitId).map(({ id }) => id));
  const staying = breaks.filter(({ id }) => visible.has(id));
  const betweenBreaks = new Set<string>();
  if (original !== undefined && !visible.has(original) && staying.length > 0) {
    const items = itemsInOrder(doc, unitId);
    const from = placeOf(items, original) ?? -1;
    for (const [source, { id }] of deleted) {
      const at = placeOf(items, id);
      const index = Number(source.slice(1));
      const between = staying.some(({ id: inserted, lo, hi }) => {
        if (at === undefined) return index >= split ? index < hi : index >= lo;
        const to = placeOf(items, inserted) ?? -1;
        return Math.min(from, to) < at && at < Math.max(from, to);
      });
      if (between) betweenBreaks.add(source);
    }
  }
  return {
    betweenBreaks,
    breakRewrites,
    nodeRewriteOf,
    nodesTook,
    breakWritten,
    deleted,
    goneIds,
    goneLetters,
    restoredBefore,
    inserted,
    rewriteLooks,
    rewriteOf,
    rewritten,
    took,
  };
}

/**
 * Bob's view of the unit with `unitId` in his `doc` after his edits, by token: each letter, the
 * seed's hard break (`sources` names it `break`), and each break of his, a "fourth break" where
 * the fourth case may lose it, at or below the clock of a letter of his own client in his view,
 * which equals one of Alice's copy as every letter he wrote again does; with the item of each.
 */
function bobsBreakView(
  doc: Y.Doc,
  unitId: string,
  sources: ReadonlyMap<string, string>
): { readonly ids: string[]; readonly view: string[] } {
  const tokens = liveTokens(doc, unitId);
  const client = String(doc.clientID);
  const clockOf = (id: string) => Number(id.split(":")[1]);
  const bound = Math.max(
    -1,
    ...tokens
      .filter(({ id, letter }) => letter !== undefined && id.split(":")[0] === client)
      .map(({ id }) => clockOf(id))
  );
  return {
    ids: tokens.map(({ id }) => id),
    view: tokens.map(
      ({ id, letter }) =>
        letter ??
        (sources.get(id) === "break"
          ? "seed break"
          : clockOf(id) <= bound
            ? "fourth break"
            : "break")
    ),
  };
}

/** The frame that replaced an element on a page, as the page read it. */
interface Replaced<T> {
  /** Whether the frame brought a struct its sender had collected (`collectedArrived`). */
  readonly collected: boolean;
  /** The element's live tokens on the page right before the frame. */
  readonly live: readonly Token[];
  /** `read` of the element right before the frame, and right after it, before Yjs collects. */
  readonly before: T;
  readonly after: T;
  /** Whether the frame itself deletes the item `id`, as its sender wrote it. */
  readonly deletes: (id: string) => boolean;
}

/**
 * Watches `page` for the frame that replaces the element with `unitId`: the first transaction of
 * another writer's that deletes that element. Answers it once it has come.
 */
function watchReplacement<T>(
  room: Room,
  page: Page,
  unitId: string,
  read: (element: Y.XmlElement) => T
): () => Replaced<T> | undefined {
  const element = elementById(page.doc, unitId);
  const item = element._item;
  const clients = carryClients(page);
  let held: { readonly live: readonly Token[]; readonly before: T } | undefined;
  let replaced: Replaced<T> | undefined;
  // A state answer cut into messages reads as the page's carry reads it, through the same
  // reader: from before its first message (`AnswerSeries.continues`), and with what every message
  // of it brought where the carry reads them as one frame (`answerReading`).
  page.doc.on("beforeTransaction", (transaction: Y.Transaction) => {
    if (transaction.local || replaced !== undefined || page.series.continues(transaction)) return;
    held = { before: read(element), live: liveTokens(page.doc, unitId) };
  });
  page.doc.on("afterTransaction", (transaction: Y.Transaction) => {
    if (transaction.local || replaced !== undefined || item === null || held === undefined) return;
    if (!Y.isDeleted(transaction.deleteSet, item.id)) return;
    const reading = carryRead.answerReading(transaction, page.series, clients);
    const frame = room.applying();
    const deletes = frame === undefined ? undefined : Y.decodeUpdate(frame).ds;
    replaced = {
      ...held,
      after: read(element),
      collected: broughtCollected(reading.whole ? reading.view : transaction),
      deletes: (id) => {
        const [client, clock] = id.split(":").map(Number);
        return deletes !== undefined && Y.isDeleted(deletes, Y.createID(client, clock));
      },
    };
  });
  return () => replaced;
}

/** What the writers other than Bob did to an element before each had its replacement. */
interface OtherWrites {
  /**
   * Each item a write of Alice's or Carol's deleted that replaced no element, by its writer,
   * written before her page had the write that replaced the element: Alice's own, or the frame
   * that brought it to Carol.
   */
  readonly deleters: ReadonlyMap<string, "Alice" | "Carol">;
  /** Each item a frame Alice applied deleted before her replacing write. */
  readonly aliceSaw: ReadonlySet<string>;
  /** Each item the room deleted by a frame that replaced no element. */
  readonly roomDeleted: ReadonlySet<string>;
  /** Alice's view right before her write that replaced the element, and her state vector then. */
  readonly copy: () =>
    | { readonly view: readonly Token[]; readonly state: ReadonlyMap<number, number> }
    | undefined;
}

/** Watches the writers other than Bob, and the room, for what `OtherWrites` holds. */
function watchOtherWrites(room: Room, unitId: string): OtherWrites {
  const element = elementById(room.alice.doc, unitId)._item;
  const deleters = new Map<string, "Alice" | "Carol">();
  const aliceSaw = new Set<string>();
  const roomDeleted = new Set<string>();
  const replacedOn = new Set<"Alice" | "Carol">();
  let at: ReturnType<OtherWrites["copy"]>;
  let copy: ReturnType<OtherWrites["copy"]>;
  const deletedBy = (transaction: Y.Transaction, record: (id: string) => void) =>
    Y.iterateDeletedStructs(transaction, transaction.deleteSet, (struct) => {
      for (let k = struct.id.clock; k < struct.id.clock + struct.length; k++) {
        record(itemKey({ client: struct.id.client, clock: k }));
      }
    });
  const replaces = (transaction: Y.Transaction) =>
    element !== null && Y.isDeleted(transaction.deleteSet, element.id);
  room.alice.doc.on("beforeTransaction", (transaction: Y.Transaction) => {
    if (!transaction.local || copy !== undefined) return;
    at = {
      state: Y.decodeStateVector(Y.encodeStateVector(room.alice.doc)),
      view: liveTokens(room.alice.doc, unitId),
    };
  });
  for (const [page, name] of [
    [room.alice, "Alice"],
    [room.carol, "Carol"],
  ] as const) {
    page?.doc.on("afterTransaction", (transaction: Y.Transaction) => {
      if (replacedOn.has(name)) return;
      if (replaces(transaction)) {
        replacedOn.add(name);
        if (name === "Alice" && transaction.local) copy = at;
      } else if (transaction.local) {
        deletedBy(transaction, (id) => deleters.set(id, name));
      } else if (name === "Alice") {
        deletedBy(transaction, (id) => aliceSaw.add(id));
      }
    });
  }
  room.server.on("afterTransaction", (transaction: Y.Transaction) => {
    if (!replaces(transaction)) deletedBy(transaction, (id) => roomDeleted.add(id));
  });
  return { aliceSaw, copy: () => copy, deleters, roomDeleted };
}

/**
 * The seeds a generator runs, from `<envPrefix>_SEEDS` (a count, `defaultCount` where unset) and
 * `<envPrefix>_SEEDS_FROM` (the first seed, 1 where unset). A window from seed 1 is :bun_test's:
 * it runs `pinned` past its count as well. A window that starts later is a merge group's sweep,
 * which leaves `pinned` out, since :bun_test runs them.
 */
function seedRuns(envPrefix: string, defaultCount: number, pinned: Iterable<number>): number[] {
  const count = Number(process.env[`${envPrefix}_SEEDS`] ?? String(defaultCount));
  if (!Number.isInteger(count) || count < 1) throw new Error(`${envPrefix}_SEEDS is no count`);
  const first = Number(process.env[`${envPrefix}_SEEDS_FROM`] ?? "1");
  if (!Number.isInteger(first) || first < 1 || first > count) {
    throw new Error(`${envPrefix}_SEEDS_FROM is no seed of the run`);
  }
  const pins = new Set(pinned);
  const window = Array.from({ length: count - first + 1 }, (_, index) => first + index);
  return first === 1
    ? [...window, ...[...pins].filter((run) => run > count)]
    : window.filter((run) => !pins.has(run));
}

describe("generated: Bob deletes letters and inserts or deletes hard breaks beside a stale Tab", () => {
  const LETTERS = "bcdfghjkmnp";
  // The oracle, on every page and the server, read from Bob's document by item: Alice's Z reads
  // once; a letter Bob kept reads once; and a letter he deleted reads nowhere, but for v33's
  // stated cases (case (a), a retired entry, never applies: no trace moves the clock or comes near
  // the log's bounds):
  // (b) where Bob deleted the seed's hard break and inserted one that stays, a deleted letter
  //     that stands between the two in Yjs order reads at most once; where Yjs collected it with
  //     its text, its place in the word decides, and a break whose place in the word holds it lets
  //     it back;
  // (c) a kept letter that a hard break Bob inserted wrote again reads at most twice;
  // (d) v34's family of a letter written again: a letter Bob deleted after an edit of his that
  //     inserted or deleted a hard break wrote it again reads at most once where, in Alice's
  //     view, her Z stands beside it, or right after the run of letters such edits wrote again
  //     around it; and v40's widening, as at main: a letter he deleted reads at most once where
  //     her Z, on his page when her edit came, stands in her view between the letters around it
  //     that he kept, the neighbours his log hands over to the letters he wrote again;
  // (e) v40's eleventh case: where Bob deleted the seed's hard break and inserted one that stays,
  //     and either a way of Alice's copy into his element, as his page held it when her edit
  //     came, puts her copy of the seed's break on his, or the transaction of her edit brought a
  //     struct its sender had collected, so his page reads no members, the alignment may pair his
  //     break with her copy's, which then stands, no more of his breaks than her copy holds: then
  //     a deleted letter whose item stands on one side of his break in Yjs order, and whose copy
  //     on the other side of hers, reads at most once, and the break right after his in his view,
  //     carried at its anchor, stands right after her copy's rather than at its own place;
  // (f) the inline-node rule's refusal, as at main: where her edit brought no struct its sender
  //     had collected and her copy holds a hard break, the only copy against which his page asks
  //     where its break stands, a break Bob inserted that no way of her copy holds, and that every
  //     way leaves one place, past her copy of the next letter of his view, is lost;
  // and v34's second case, widened: in a trace a row writes out, a break of Bob's that Alice
  // deleted, or that Carol deleted in a way Alice saw or while Alice never had it, may come back
  // once where that delete reaches his page in one frame with her copy; and the late delete: "a
  // character or inline node of the typist that the replacing writer never had comes back where
  // another writer deletes it while the replacement is made and that delete reaches the page
  // after the copy, since the late delete removes the original, not the carried one." For a
  // token Alice never had, the oracle excuses only a break, under either: it has no excuse for the
  // character form, so a trace of it would block.
  // The letters that read once, Z included and but for those (b) lets back, keep Alice's order.
  // Each hard break stands between the letters of the word around a break of Bob's view, each of
  // which stands but for one he inserted that (e) pairs, that (f) refuses, that the fourth case
  // lets go, or that another writer deleted, or around the seed's break where he deleted it,
  // which may come back, as at main.
  // CI runs 150 seeds and the pinned ones; the merge group's break sweep runs seeds 151 to 1,150
  // with the same bytes (`seedRuns`), leaving out the pinned 1038 and 1040, which CI plays.
  /**
   * Seeds :bun_test runs past its count (`seedRuns`), whose read misses the trace where Bob's page
   * reads none of its own inline nodes absent from the copy: of the first 1,150 the only ones, and
   * 6864 and 7490 beyond them.
   */
  const PINNED: readonly number[] = [1038, 1040, 6864, 7490];
  /**
   * The marker-off mode: each reconnect reads its answer from a server process that writes no
   * marker, with nothing before the answer and no drop, and no other delivery. Seeds :bun_test
   * runs past its count in it (`seedRuns`): 1040, which reads worse than main where the carry plans
   * for an element whose copy such an answer brought, and which `PINNED` holds as well. The mode
   * runs only in :bun_test, in no sweep: its rows' names end otherwise than the sweep's filter takes.
   */
  const UNMARKED_PINNED: readonly number[] = [1040];
  const ANY_LETTER = "any letter";
  const ANY_RUN = "any run";
  /**
   * `element`'s children in Yjs order, deleted items included, each by its id: a letter by its
   * content, or by `letterOf` where Yjs collected its content, else `ANY_LETTER`; a hard break as
   * `\n`; and a child Yjs collected whole, which may have held any run of a copy, as `ANY_RUN`.
   */
  const membersOf = (
    element: Y.XmlElement,
    letterOf: (id: string) => string | undefined
  ): { readonly id: string; readonly key: string }[] => {
    const members: { id: string; key: string }[] = [];
    for (let child = element._start; child !== null; child = child.right) {
      const { content } = child;
      if (!(content instanceof Y.ContentType && content.type instanceof Y.XmlText)) {
        const key = content instanceof Y.ContentType ? "\n" : ANY_RUN;
        members.push({ id: `${child.id.client}:${child.id.clock}`, key });
        continue;
      }
      for (let item = content.type._start; item !== null; item = item.right) {
        if (item.content instanceof Y.ContentFormat) continue;
        const text = item.content instanceof Y.ContentString ? item.content.str : undefined;
        for (let k = 0; k < item.length; k++) {
          const id = `${item.id.client}:${item.id.clock + k}`;
          members.push({ id, key: text?.[k] ?? letterOf(id) ?? ANY_LETTER });
        }
      }
    }
    return members;
  };
  /** A stated case, or a bound of one, that a control takes away from the oracle. */
  type BreakCase =
    | "the eleventh case"
    | "the next break"
    | "the shared slot"
    | "the one copy break"
    | "paired by a way"
    | "the paired clock"
    | "a pairable clock"
    | "the members before the frame"
    | "the second case's old words"
    | "the frame alone"
    | "a token she had"
    | "only deletes she saw"
    | "the room unread"
    | "no late delete"
    | "the character form"
    | "the refused place"
    | "the copy's break"
    | "the neighbours";
  /** A write a row adds to a trace; `told` names it in the scenario. */
  interface Step {
    readonly told: string;
    readonly write: Replace;
  }
  /**
   * What a seed draws: the word, where its hard break stands (0 for none), the relay, the
   * delivery, the order, where Alice types her Z (undefined where she types none), Bob's edits and
   * the pages' clients. A row writes one out for a shape no seed draws.
   */
  interface BreakTrace {
    readonly word: string;
    readonly split: number;
    readonly relay: Relay;
    readonly via: Via;
    readonly order: Order;
    readonly zAt: number | undefined;
    readonly edits: readonly BobEdit[];
    readonly clients: (typeof CLIENT_ORDERS)[number];
    /**
     * How many of `edits` reach the pages online before Alice writes, the typing first, Carol's
     * among them; where `stale`, Alice is offline from the start until right after her Tab, so
     * she never has them; and the writes before her Tab and after it. No seed draws one.
     */
    readonly shown?: {
      readonly edits: number;
      readonly stale?: boolean;
      readonly before: readonly Step[];
      readonly after?: readonly Step[];
    };
  }
  /** The trace seed `run` draws; with `noZ`, Alice types no Z. */
  const breakTraceOf = (run: number, noZ: boolean): BreakTrace => {
    const pick = seeded(run);
    const word = LETTERS.slice(0, 3 + pick(6));
    const split = pick(2) === 0 ? 0 : 1 + pick(word.length - 1);
    const relay: Relay = pick(2) === 0 ? "sender" : "room";
    const via = VIAS[pick(VIAS.length)];
    const order = ORDERS[pick(ORDERS.length)];
    const typed = pick(2) === 0 && !noZ;
    const zAt = pick(word.length + (split > 0 ? 2 : 1));
    let size = word.length + (split > 0 ? 1 : 0);
    const edits: BobEdit[] = [];
    for (let count = 1 + pick(5); count > 0; count--) {
      if (size > 0 && pick(3) < 2) {
        edits.push({ at: pick(size), kind: "delete", length: 1 });
        size -= 1;
      } else {
        edits.push({ at: pick(size + 1), kind: "break" });
        size += 1;
      }
    }
    const clients = CLIENT_ORDERS[pick(CLIENT_ORDERS.length)];
    return { clients, edits, order, relay, split, via, word, zAt: typed ? zAt : undefined };
  };
  /**
   * What a control adds to a play: with `noZ`, a seed's Alice types no Z; `before` is what the room
   * sends before a reconnect's answer, with no drop, where the row gives it, else as the seed
   * chooses, and nothing for a written trace; `marker` and `carry` as `MarkerAndCarry` says, the
   * carry turned off before Bob's edits.
   */
  interface BreakControls extends MarkerAndCarry {
    readonly noZ?: boolean;
    readonly before?: BeforeTheAnswer;
  }
  /**
   * Plays seed `run`, or a trace a row writes out, and judges it on every page and the server: the
   * oracle's failures, the oracle itself for any read (`judge`, which takes a text as `textOf`
   * writes it), the scenario, each surface's text and looks, the server's text, whether the frame
   * that replaced Bob's element brought a struct its sender had collected, each break Bob inserted
   * that the refused place (f) lets go, with the copy's place every way leaves it and the copy
   * index of the next letter of his view, and the items of his that the second case lets come
   * back. `without` takes a stated case away, a control; the third argument, `BreakControls`, adds
   * the test-only others.
   */
  const judgeBreaks = async (
    run: number | BreakTrace,
    without?: BreakCase,
    { before, carry = true, marker = true, noZ = false }: BreakControls = {}
  ) => {
    const { clients, edits, order, relay, shown, split, via, word, zAt } =
      typeof run === "number" ? breakTraceOf(run, noZ) : run;
    if (shown !== undefined && order !== "the typing first") {
      throw new Error("Alice sees Bob's first edits only where his typing comes first");
    }
    const unitText = split === 0 ? word : `${word.slice(0, split)}\n${word.slice(split)}`;
    const typed = zAt !== undefined;
    const markdown = listSeed(unitText);
    const judged = {
      collected: false,
      excused: [] as string[],
      failures: [] as string[],
      judge: (_text: string): string[] => {
        throw new Error("the room judged no read");
      },
      late: [] as string[],
      looks: [] as string[][],
      refused: [] as { readonly id: string; readonly place: number; readonly next: number }[],
      scenario: "",
      server: "",
      texts: [] as string[],
    };
    const beforeTheAnswer =
      before ?? (typeof run === "number" ? beforeTheAnswerOf(run) : "nothing");
    const dropsFirst = before === undefined && typeof run === "number" && dropsFirstOf(run);
    const options = {
      beforeTheAnswer,
      carol: shown !== undefined,
      clients,
      dropsFirst,
      relay,
      ...(marker ? {} : { marker }),
    };
    await withRoom(markdown, options, async (room) => {
      let written = undefined as BobsEdits | undefined;
      // Bob's view after his edits (`bobsBreakView`), the item of each token, and the source of
      // each item.
      let bobView: string[] = [];
      let bobIds: string[] = [];
      let bobSources = new Map<string, string>();
      const unit = textblockId(room.bob.view.state.doc, unitText);
      const letterOf = (id: string) => {
        const source = bobSources.get(id);
        return source?.startsWith("o") ? word[Number(source.slice(1))] : undefined;
      };
      const others = watchOtherWrites(room, unit);
      // Bob's element as his page held it, by member, when the frame that replaced it came and as
      // that frame left it, with what the room had deleted then by a frame that replaced none.
      const replaced = watchReplacement(room, room.bob, unit, (element) => ({
        members: membersOf(element, letterOf),
        roomDeleted: new Set(others.roomDeleted),
      }));
      if (!carry) carryOff(room);
      const stale: readonly Step[] =
        shown?.stale === true
          ? [{ told: "Alice comes back online", write: (each) => each.reconnect(each.alice) }]
          : [];
      if (shown?.stale === true) room.disconnect(room.alice);
      const unitId = await deleteBesideATab(
        room,
        (view, unit) => {
          const sources = seedSources(room.bob.doc, unit);
          bobSources = sources;
          written = writeBobsEdits(view, room.bob.doc, unit, edits, split, sources, (made) => {
            if (made === shown?.edits) room.send(room.bob);
          });
          ({ ids: bobIds, view: bobView } = bobsBreakView(room.bob.doc, unit, sources));
        },
        unitText,
        relay,
        via,
        order,
        [
          ...(shown?.before ?? []).map(({ write }) => write),
          ...(typed ? [aliceTypes(zAt, "Z")] : []),
          alicePresses("Tab"),
          ...[...stale, ...(shown?.after ?? [])].map(({ write }) => write),
        ]
      );
      const replacement = replaced();
      const aliceCopy = others.copy();
      if (written === undefined) throw new Error("Bob made no edit");
      if (replacement === undefined) throw new Error("no transaction replaced Bob's element");
      if (aliceCopy === undefined) throw new Error("Alice replaced no element");
      const { betweenBreaks, breakWritten, deleted, inserted, rewritten } = written;
      const { collected, live } = replacement;
      const members = replacement.before.members;
      judged.collected = collected;
      expectConverged(room);
      const back = new Set([...betweenBreaks].map((source) => word[Number(source.slice(1))]));
      // Alice's view as she replaced the element: the word's letters by source, the seed's break,
      // her Z, and each break of Bob's she saw, by its item.
      const bobsBreaks = new Set(inserted.values());
      const alices = aliceCopy.view.map(({ id, letter }) => {
        const source = bobSources.get(id);
        if (source !== undefined) return source;
        if (letter === "Z") return "Z";
        if (letter === undefined && bobsBreaks.has(id)) return `b:${id}`;
        throw new Error(`Alice's view holds ${letter ?? "a node"} from no source`);
      });
      const isBreak = (source: string) => source === "break" || source.startsWith("b:");
      const letterOfSource = (source: string) =>
        source === "Z" ? "Z" : word[Number(source.slice(1))];
      const alicesOrder = alices.flatMap((source) =>
        isBreak(source) ? [] : [letterOfSource(source)]
      );
      const seedBreakGone = split > 0 && !bobView.includes("seed break");
      const copy = alices.map((source) => (isBreak(source) ? "\n" : letterOfSource(source)));
      const holds = (key: string, token: string) =>
        token === "\n" ? key === "\n" : key === token || key === ANY_LETTER;
      /**
       * The ways of her copy into `held`, Bob's element as his page held it: a copy letter into a
       * member of its content or of unknown content, a copy break into a hard break, a child Yjs
       * collected whole holding any run, a member holding none, and a copy token no member can
       * hold standing anywhere. With them, whether a way puts a copy break on the member `id`,
       * and the copy's one place for it where none does and every way leaves it one.
       */
      const waysInto = (held: readonly { readonly id: string; readonly key: string }[]) => {
        const keys = held.map(({ key }) => key);
        const anyRun = keys.includes(ANY_RUN);
        const free = copy.map((token) => !anyRun && !keys.some((key) => holds(key, token)));
        /** Whether the copy's tokens from `from` to `to` have a way into the members from `start` to `end`. */
        const way = (from: number, to: number, start: number, end: number): boolean => {
          let reach = Array.from({ length: to - from + 1 }, (_, k) => k === 0);
          const loose = () => {
            for (let k = 0; k < to - from; k++) if (reach[k] && free[from + k]) reach[k + 1] = true;
          };
          loose();
          for (let j = start; j < end; j++) {
            const next = [...reach];
            for (let k = 0; k < to - from; k++) {
              if (reach[k] && holds(keys[j], copy[from + k])) next[k + 1] = true;
            }
            if (keys[j] === ANY_RUN)
              for (let k = 0; k < to - from; k++) if (next[k]) next[k + 1] = true;
            reach = next;
            loose();
          }
          return reach[to - from];
        };
        const heldAt = (x: number) =>
          copy.some(
            (token, i) =>
              token === "\n" && way(0, i, 0, x) && way(i + 1, copy.length, x + 1, keys.length)
          );
        const indexOf = (id: string) => held.findIndex((member) => member.id === id);
        return {
          held: (id: string) => indexOf(id) >= 0 && heldAt(indexOf(id)),
          onePlace: (id: string): number | undefined => {
            const x = indexOf(id);
            if (x < 0 || heldAt(x)) return undefined;
            const places = Array.from({ length: copy.length + 1 }, (_, k) => k).filter(
              (k) => way(0, k, 0, x) && way(k, copy.length, x + 1, keys.length)
            );
            return places.length === 1 ? places[0] : undefined;
          },
        };
      };
      // Her copy's ways into his element as his page held it when her edit came, and as the frame
      // that replaced it left it, before Yjs collects what it deleted: what that frame put into
      // the element counts, as it does for his page.
      const asItCame = waysInto(members);
      const atFrame =
        without === "the members before the frame" ? asItCame : waysInto(replacement.after.members);
      // Each break Bob inserted that stays, by its place in his view and among the members.
      const ownBreaks = [...inserted.values()].flatMap((id) => {
        const at = bobIds.indexOf(id);
        const x = members.findIndex((member) => member.id === id);
        return at < 0 || x < 0 ? [] : [{ at, id, x }];
      });
      // The breaks of his the page leaves out of its alignment, as her copy cannot hold them: where
      // her copy holds a break and her frame brought no collected struct, each no way holds, which
      // every way leaves one place.
      const absent = new Set(
        collected || !copy.includes("\n")
          ? []
          : ownBreaks.flatMap(({ at, id }) => (atFrame.onePlace(id) === undefined ? [] : [at]))
      );
      // The unit the page aligns against her copy, by content: his element's live letters and
      // nodes just before the replacement, less those it leaves out.
      const aligned = live.filter(({ id }) => !absent.has(bobIds.indexOf(id)));
      const unitContent = aligned.map(({ letter }) => letter ?? "\n");
      const most = commonLength(unitContent, copy);
      const alignedAt = (id: string) => aligned.findIndex((token) => token.id === id);
      // (e): the breaks of his that an optimal alignment of that unit against her copy can pair
      // with her copy's break, the deleted letters each lets back, and the break after each.
      const paired =
        seedBreakGone && without !== "the eleventh case"
          ? ownBreaks.filter(({ id }) =>
              without === "paired by a way"
                ? collected || asItCame.held(id)
                : pairsWithBreak(unitContent, copy, alignedAt(id))
            )
          : [];
      // The paired breaks every optimal alignment pairs, which take no place of their own.
      const alwaysPaired = new Set(
        without === "paired by a way"
          ? []
          : paired.flatMap(({ at, id }) => {
              const k = alignedAt(id);
              const rest = [...unitContent.slice(0, k), ...unitContent.slice(k + 1)];
              return commonLength(rest, copy) < most ? [at] : [];
            })
      );
      const eleventhBack = new Set(
        paired.flatMap(({ x }) =>
          [...deleted].flatMap(([source, { id }]) => {
            const at = members.findIndex((member) => member.id === id);
            return at >= 0 && at < x !== Number(source.slice(1)) < split ? [source] : [];
          })
        )
      );
      const afterPaired =
        without === "the next break"
          ? []
          : paired.filter(({ at }) => bobView[at + 1]?.endsWith("break") === true);
      // (f): where her copy holds a hard break, as only then does his page ask where its break
      // stands, each break of his no way holds, which every way leaves one place, past her copy of
      // the next letter of his view.
      const refused =
        collected ||
        without === "the refused place" ||
        (!copy.includes("\n") && without !== "the copy's break")
          ? []
          : ownBreaks.flatMap(({ at, id }) => {
              const place = atFrame.onePlace(id);
              const source = bobIds
                .slice(at + 1)
                .map((each) => bobSources.get(each))
                .find((each) => each?.startsWith("o"));
              const next = source === undefined ? -1 : alices.indexOf(source);
              return place !== undefined && next >= 0 && place > next
                ? [{ at, id, next, place }]
                : [];
            });
      judged.refused = refused.map(({ id, next, place }) => ({ id, next, place }));
      // v34's second case, widened: a token of Bob's comes back once where its delete reaches his
      // page in one frame with her copy and was made by Alice, or by another writer in a way she
      // saw or of a token she never had. Read by item: a write that replaced no element deleted it
      // before that writer's page had the replacement; his page held it right before the frame
      // that replaced his element, and that frame itself deletes it; and she wrote the delete, or
      // applied it before her copy, or her state vector then did not cover it, where another
      // writer's delete had reached the room before that frame. A token she never had counts only
      // as a break: the oracle has no excuse for the character form, so a trace of it would block.
      // The oracle counts letters by seed source, so for a letter her copy holds an equal one for,
      // the case would also pass the copy's letter surviving that delete, a lost delete of R7; and
      // a letter it holds none for, read once, fails the order her copy gives. Its words before
      // held only characters she deleted.
      const bobClient = room.bob.doc.clientID;
      const heldBefore = new Set(live.map(({ id }) => id));
      const had = aliceCopy.state.get(bobClient) ?? 0;
      const excused = new Map<string, "she saw it" | "she never had it">(
        [...others.deleters].flatMap(([id, by]): [string, "she saw it" | "she never had it"][] => {
          const [client, clock] = id.split(":").map(Number);
          if (client !== bobClient || !bobIds.includes(id) || !replacement.deletes(id)) return [];
          if (without !== "the frame alone" && !heldBefore.has(id)) return [];
          if (without === "the second case's old words") {
            return by === "Alice" && !bobsBreaks.has(id) ? [[id, "she saw it"]] : [];
          }
          if (by === "Alice" || others.aliceSaw.has(id)) return [[id, "she saw it"]];
          if (without === "only deletes she saw") return [];
          const unknown = without === "a token she had" || clock >= had;
          const reached = without === "the room unread" || replacement.after.roomDeleted.has(id);
          const counted = without === "the character form" || bobsBreaks.has(id);
          return unknown && reached && counted ? [[id, "she never had it"]] : [];
        })
      );
      judged.excused = [...excused.keys()];
      // The late delete: "a character or inline node of the typist that the replacing writer never
      // had comes back where another writer deletes it while the replacement is made and that
      // delete reaches the page after the copy, since the late delete removes the original, not
      // the carried one." Read by item: a break of Bob's, as for a token she never had in the
      // second case, that his page held right before the frame that replaced his element and that
      // Alice's state vector then did not cover; Carol deleted it before her own page had the
      // replacement; and the room had not deleted it before that frame, so Carol's delete reaches
      // him after it, where the second case, which needs that, does not name it. The oracle has
      // no excuse for the character form, so a trace of it would block.
      const late = new Set(
        without === "no late delete"
          ? []
          : [...others.deleters].flatMap(([id, by]) => {
              const [client, clock] = id.split(":").map(Number);
              const unknown = without === "a token she had" || clock >= had;
              const counted = without === "the character form" || bobsBreaks.has(id);
              return by === "Carol" &&
                client === bobClient &&
                counted &&
                heldBefore.has(id) &&
                unknown &&
                !replacement.after.roomDeleted.has(id)
                ? [id]
                : [];
            })
      );
      judged.late = [...late];
      const lettersAround = (view: readonly string[], at: number) => ({
        after: view.slice(at + 1).filter((each) => !each.endsWith("break")),
        before: view.slice(0, at).filter((each) => !each.endsWith("break")),
      });
      const seedPlace = { after: [...word.slice(split)], before: [...word.slice(0, split)] };
      // The place of each break read, one break at most: between the letters around a break of
      // Bob's view, but for one every optimal alignment pairs, or, for the break right after a
      // paired one that took no place, as it paired with her copy's break, right after her copy's
      // break, where its anchor puts it; and her copy's break. A break of his that (e) may pair is
      // needed unless it pairs, and no more of them pair than her copy holds breaks, which then
      // stand. Where her frame brought a collected struct, the match of a break every optimal
      // alignment pairs reads as her having held his client up to its clock, so a break of his
      // that the page aligns below that clock may go, as the fourth case lets. A break of his that
      // another writer deleted and her copy lacks stands nowhere. The second case and the late
      // delete let a break of his back once, needed nowhere and with no clock: at its place in his
      // view, or, where she saw its delete, at the copy's.
      const bounded = without !== "the one copy break";
      const anyClock = without === "a pairable clock";
      const copyPlace = (k: number) => ({
        after: copy.slice(k).filter((token) => token !== "\n"),
        before: copy.slice(0, k).filter((token) => token !== "\n"),
      });
      const places: {
        /** Where its break stands in Bob's view; undefined for a place of her copy's break. */
        readonly at: number | undefined;
        readonly choices: readonly (typeof seedPlace)[];
        readonly needed: boolean;
        /**
         * Where, in Bob's view, the paired break stands whose place it takes where it stands right
         * after her copy's.
         */
        readonly anchor: number | undefined;
        /** Whether it may take no place only as a break her copy's pairs with. */
        readonly pairs: boolean;
        /** Whether it is the place of her copy's break. */
        readonly copy: boolean;
        /**
         * Where her frame brought a collected struct, the clock of the break of his that the page
         * aligns, which the clock of a break every optimal alignment pairs may let go.
         */
        readonly clock: number | undefined;
      }[] = [
        ...bobView.flatMap((each, at) => {
          if (!each.endsWith("break")) return [];
          const id = bobIds[at];
          const how = excused.get(id) ?? (late.has(id) ? "a late delete" : undefined);
          const k = how === "she saw it" ? atFrame.onePlace(id) : undefined;
          const comesBack =
            how === undefined
              ? []
              : [
                  {
                    anchor: undefined,
                    at,
                    choices: [
                      lettersAround(bobView, at),
                      ...(k === undefined ? [] : [copyPlace(k)]),
                    ],
                    clock: undefined,
                    copy: false,
                    needed: false,
                    pairs: false,
                  },
                ];
          if (others.deleters.has(id) && bobsBreaks.has(id) && !alices.includes(`b:${id}`)) {
            return comesBack;
          }
          const after =
            without === "the shared slot"
              ? undefined
              : afterPaired.find((breakOf) => breakOf.at + 1 === at);
          const pairs = paired.some((breakOf) => breakOf.at === at);
          const lost = refused.some((breakOf) => breakOf.at === at);
          return [
            {
              anchor: after?.at,
              at,
              choices: [
                ...(alwaysPaired.has(at) ? [] : [lettersAround(bobView, at)]),
                ...(after === undefined ? [] : [seedPlace]),
              ],
              clock:
                each === "break" && !absent.has(at) && (collected || anyClock)
                  ? Number(id.split(":")[1])
                  : undefined,
              copy: false,
              needed:
                each === "seed break" ||
                (each === "break" && !lost && (bounded ? !pairs : !seedBreakGone)),
              pairs: bounded && each === "break" && pairs,
            },
            ...comesBack,
          ];
        }),
        ...(seedBreakGone
          ? [
              {
                anchor: undefined,
                at: undefined,
                choices: [seedPlace],
                clock: undefined,
                copy: true,
                needed: false,
                pairs: false,
              },
            ]
          : []),
        ...(without === "the shared slot"
          ? afterPaired.map(() => ({
              anchor: undefined,
              at: undefined,
              choices: [seedPlace],
              clock: undefined,
              copy: false,
              needed: false,
              pairs: false,
            }))
          : []),
      ];
      const copyBreaks = copy.filter((token) => token === "\n").length;
      // The one copy slot above stands for her copy's one break: Alice types none in this
      // generator, and a written trace whose copy holds more is refused rather than judged.
      if (copyBreaks > 1) throw new Error(`her copy holds ${copyBreaks} hard breaks, one at most`);
      const writtenAgain = (source: string): boolean => {
        const at = alices.indexOf(source);
        if (!breakWritten.has(source) || at < 0) return false;
        if (alices[at - 1] === "Z" || alices[at + 1] === "Z") return true;
        let end = at;
        while (breakWritten.has(alices[end + 1] ?? "")) end++;
        return alices[end + 1] === "Z";
      };
      // (d)'s widening: her Z on his page when her edit came, between the letters around the
      // deleted one that he kept, in her view.
      const zMatched = without !== "the neighbours" && members.some(({ key }) => key === "Z");
      const zBetween = (source: string): boolean => {
        if (!zMatched) return false;
        const index = Number(source.slice(1));
        let lo = index - 1;
        while (lo >= 0 && deleted.has(`o${lo}`)) lo--;
        let hi = index + 1;
        while (hi < word.length && deleted.has(`o${hi}`)) hi++;
        const z = alices.indexOf("Z");
        return (
          (lo < 0 || alices.indexOf(`o${lo}`) < z) &&
          (hi >= word.length || z < alices.indexOf(`o${hi}`))
        );
      };
      // A letter whose item in Bob's view a write of Carol's deleted: R7 holds her delete in the
      // replacement, so its count lets it read once only where the second case names a delete Alice
      // saw, and her copy lacks it, so that read still fails her copy's order. Her page, of this
      // release, keeps that delete by deleting her copy's equal letter through its log where the
      // place is certain; a trace where it is not would block here.
      const carolTook = new Map(
        [...others.deleters].flatMap(([id, by]) => {
          const source = bobSources.get(id);
          return by === "Carol" && bobIds.includes(id) && source?.startsWith("o") === true
            ? [[source, id] as const]
            : [];
        })
      );
      const judge = (text: string): string[] => {
        const failures: string[] = [];
        // The read token by token: a letter, or undefined for a hard break.
        const read = text
          .split("<hardbreak>")
          .flatMap((part, k) => [...(k > 0 ? [undefined] : []), ...part]);
        const letters = read.filter((each) => each !== undefined);
        const count = (letter: string) => letters.filter((each) => each === letter).length;
        for (const [index, letter] of [...word].entries()) {
          const source = `o${index}`;
          const taken = carolTook.get(source);
          const [least, most] =
            taken !== undefined
              ? [0, excused.has(taken) || late.has(taken) ? 1 : 0]
              : !deleted.has(source)
                ? [1, rewritten.has(source) ? 2 : 1]
                : [
                    0,
                    betweenBreaks.has(source) ||
                    writtenAgain(source) ||
                    zBetween(source) ||
                    eleventhBack.has(source)
                      ? 1
                      : 0,
                  ];
          const reads = count(letter);
          if (reads < least || reads > most) {
            failures.push(`${text}: ${letter} reads ${reads}, not ${least} to ${most}`);
          }
        }
        if (typed && count("Z") !== 1) failures.push(`${text}: Z reads ${count("Z")}`);
        const once = letters.filter((letter) => !back.has(letter) && count(letter) === 1);
        const ordered = alicesOrder.filter((letter) => once.includes(letter));
        if (once.join("") !== ordered.join("")) {
          failures.push(`${text}: the letters that read once, ${once.join("")}, are out of order`);
        }
        // Each break read takes a place no other one took, between the letters around it that
        // read once; every needed place is taken but those a pairing's clock lets go; a break right
        // after her copy's stands for one whose paired break took no place; and the paired breaks
        // that took none, but those a pairing's clock lets go, are no more than her copy's breaks,
        // which then stand.
        const at = (letter: string) => read.indexOf(letter);
        const breaks = read.flatMap((letter, index) => (letter === undefined ? [index] : []));
        const fitsPlace = (index: number, { after, before }: typeof seedPlace) =>
          before.every((letter) => !once.includes(letter) || at(letter) < index) &&
          after.every((letter) => !once.includes(letter) || at(letter) > index);
        const complete = (used: number, moved: number) => {
          const took = (j: number) => (used & (1 << j)) !== 0;
          const pairing =
            without === "the paired clock"
              ? -1
              : Math.max(
                  -1,
                  ...places.flatMap((place, j) =>
                    place.pairs &&
                    !took(j) &&
                    place.clock !== undefined &&
                    (anyClock || (place.at !== undefined && alwaysPaired.has(place.at)))
                      ? [place.clock]
                      : []
                  )
                );
          const letGo = (place: (typeof places)[number]) =>
            place.clock !== undefined && place.clock < pairing;
          const unpaired = places.filter(
            (place, j) => place.pairs && !took(j) && !letGo(place)
          ).length;
          return (
            places.every((place, j) => !place.needed || took(j) || letGo(place)) &&
            places.every(
              (place, j) =>
                (moved & (1 << j)) === 0 ||
                (place.anchor !== undefined &&
                  !took(places.findIndex((other) => other.at === place.anchor)))
            ) &&
            unpaired <= copyBreaks &&
            (unpaired === 0 || places.some((place, j) => place.copy && took(j)))
          );
        };
        // A later choice of a place with an anchor moves its break after her copy's; the copy's
        // place of a break the second case lets back moves nothing.
        const placed = (k: number, used: number, moved: number): boolean =>
          k === breaks.length
            ? complete(used, moved)
            : places.some(
                (place, j) =>
                  (used & (1 << j)) === 0 &&
                  place.choices.some(
                    (choice, c) =>
                      fitsPlace(breaks[k], choice) &&
                      placed(
                        k + 1,
                        used | (1 << j),
                        c > 0 && place.anchor !== undefined ? moved | (1 << j) : moved
                      )
                  )
              );
        if (!placed(0, 0, 0))
          failures.push(`${text}: the hard breaks stand otherwise than the trace allows`);
        return failures;
      };
      const told = (steps: readonly Step[]) => steps.map((step) => step.told);
      const typing = [
        ...(shown === undefined
          ? []
          : [`${shown.edits} of Bob's edits reach the pages online first`, ...told(shown.before)]),
        typed ? `Alice types Z at ${zAt} and Tabs` : "Alice Tabs",
        ...told([...stale, ...(shown?.after ?? [])]),
      ].join("; ");
      const surfaces = [...room.pages.map((page) => page.doc), room.server];
      judged.texts = surfaces.map((doc) => textOf(elementById(doc, unitId)));
      judged.looks = surfaces.map((doc) => liveTokens(doc, unitId).map(({ look }) => look));
      judged.failures = judged.texts.flatMap(judge);
      judged.judge = judge;
      judged.scenario = `${JSON.stringify(unitText)}, the ${relay} relay, ${via}, ${order}, clients ${JSON.stringify(clients)}; Bob ${edits.map(describeEdit).join(", ")}; ${typing}`;
      judged.server = textOf(elementById(room.server, unitId));
    });
    return judged;
  };
  for (const run of seedRuns("STRUCTURAL_CARRY_BREAK", 150, PINNED)) {
    test(`seed ${run}`, async () => {
      const { failures, scenario } = await judgeBreaks(run);
      expect(failures, scenario).toEqual([]);
    });
  }
  // A seed in which no page reconnects reads no answer, so no marker changes it.
  const unmarkedSeeds = seedRuns("STRUCTURAL_CARRY_BREAK", 150, [
    ...PINNED,
    ...UNMARKED_PINNED,
  ]).filter((run) => breakTraceOf(run, false).via === "a reconnect");
  for (const run of unmarkedSeeds) {
    test(`seed ${run}, a reconnect whose answer ygo cuts into messages, with nothing before it, from a server process that writes no marker: his window holds that answer to its SyncStep2 and reads each message alone with no carry for an element it deletes, and every surface reads as at main`, async () => {
      const main = await judgeBreaks(run, undefined, { ...NO_MARKER, carry: false });
      const { looks, scenario } = await judgeBreaks(run, undefined, NO_MARKER);
      expect(looks, scenario).toEqual(main.looks);
    });
  }
  test("seed 1040, a reconnect whose answer ygo cuts into messages, with nothing before it and no drop, from a server process that writes no marker, with the window's reading of that answer lifted and the carry of a message read alone planned for an element whose copy an earlier message of that answer brought (a control): every surface reads bd<hardbreak>cd, where main reads b<hardbreak>cd, and the oracle fails it: d reads 2, not 1 to 1", async () => {
    expect(breakTraceOf(1040, false).via).toBe("a reconnect");
    const main = await judgeBreaks(1040, undefined, { ...NO_MARKER, carry: false });
    expect(main.texts).toEqual(Array(3).fill("b<hardbreak>cd"));
    expect(main.failures, main.scenario).toEqual([]);
    await withoutTheWindowsReading(() =>
      withoutTheUnmarkedRule(async () => {
        const lifted = await judgeBreaks(1040, undefined, NO_MARKER);
        expect(lifted.texts).toEqual(Array(3).fill("bd<hardbreak>cd"));
        expect(lifted.failures).toEqual(Array(3).fill("bd<hardbreak>cd: d reads 2, not 1 to 1"));
      })
    );
  });

  test("the eleventh case by a way of the copy: in seed 325, bc and df, Bob deletes f, the break and the d the merge wrote again, then puts a break at the end; a way of Alice's copy into his element puts her copy of the seed's break on his, and d comes back; without the case the oracle fails it", async () => {
    const { failures, scenario, server } = await judgeBreaks(325);
    expect(failures, scenario).toEqual([]);
    expect(server.includes("d")).toBe(true);
    expect((await judgeBreaks(325, "the eleventh case")).failures).not.toEqual([]);
  });

  test("the eleventh case carries the break right after the paired one at its anchor, her copy of the seed's break: in seeds 271 and 896 his second break stands right after her copy's; without that the oracle fails them", async () => {
    for (const run of [271, 896]) {
      const { failures, scenario } = await judgeBreaks(run);
      expect(failures, scenario).toEqual([]);
      expect((await judgeBreaks(run, "the next break")).failures).not.toEqual([]);
    }
  });

  /** A written trace of `edits` in `word`, its break before `split`: stale Alice Tabs. */
  const staleTab = (word: string, split: number, edits: readonly BobEdit[]): BreakTrace => ({
    clients: CLIENT_ORDERS[0],
    edits,
    order: "the typing first",
    relay: "sender",
    split,
    via: "separate frames",
    word,
    zAt: undefined,
  });
  const fails = (read: string) => [
    `${read}: the hard breaks stand otherwise than the trace allows`,
  ];
  /**
   * In b, a break and cd, Bob deletes the break and c and puts two breaks at the end, either of
   * which an optimal alignment can pair with her copy's break, as b with his first break holds as
   * much as b and d.
   */
  const PAIRABLE_PAIR = staleTab("bcd", 1, [
    { at: 1, kind: "delete", length: 1 },
    { at: 1, kind: "delete", length: 1 },
    { at: 2, kind: "break" },
    { at: 3, kind: "break" },
  ]);

  test("the break right after the paired one shares one place with it, and stands right after Alice's copy's break only where the paired one took no place: in b, a break and cd, Bob deletes the break and c and puts two breaks at the end, either of which may pair with her copy's; a read of four breaks, or of three with his first at its own place and his second after her copy's, blocks, and with a place of its own right after her copy's break, as before, the oracle passes both", async () => {
    const { failures, judge, scenario } = await judgeBreaks(PAIRABLE_PAIR);
    expect(failures, scenario).toEqual([]);
    const control = await judgeBreaks(PAIRABLE_PAIR, "the shared slot");
    for (const read of [
      "b<hardbreak><hardbreak>d<hardbreak><hardbreak>",
      "b<hardbreak><hardbreak>d<hardbreak>",
    ]) {
      expect(judge(read)).toEqual(fails(read));
      expect(control.judge(read)).toEqual([]);
    }
  });

  test("no more of Bob's breaks pair than Alice's copy holds breaks, and her copy's stands for the one that pairs: in b, a break and cd, with c deleted and his two breaks at the end, either of which may pair, b and d with no break blocks, and with every break of his optional once the seed's is gone, as before, the oracle passes it", async () => {
    const { judge } = await judgeBreaks(PAIRABLE_PAIR);
    expect(judge("bd")).toEqual(fails("bd"));
    expect((await judgeBreaks(PAIRABLE_PAIR, "the one copy break")).judge("bd")).toEqual([]);
  });

  test("a break of Bob's that no optimal alignment pairs stays needed though the seed's is gone: in b, a break and cd, Bob deletes the break and puts one at the start, which her copy cannot hold, so his page carries it; b, a break and cd blocks, and with every break of his optional once the seed's is gone, as before, the oracle passes it", async () => {
    const trace = staleTab("bcd", 1, [
      { at: 1, kind: "delete", length: 1 },
      { at: 0, kind: "break" },
    ]);
    const { failures, judge, scenario } = await judgeBreaks(trace);
    expect(failures, scenario).toEqual([]);
    const read = "b<hardbreak>cd";
    expect(judge(read)).toEqual(fails(read));
    expect((await judgeBreaks(trace, "the one copy break")).judge(read)).toEqual([]);
  });

  test("case (e) pairs a break of Bob's only where an optimal alignment can: in b, a break and cd, Bob deletes the break and puts one at the end, and b, c and d outweigh b and his break, so his page carries his break, the server reads b, a break, cd and a break, and b, a break and cd blocks; in bc, a break and d, Bob deletes d and the break and puts one at the end, which every optimal alignment pairs, so it takes no place of its own, the server reads bc, a break and d, and bc with two breaks blocks; with a break paired wherever a way of her copy holds it, as before, the oracle passes both", async () => {
    for (const [trace, written, read] of [
      [
        staleTab("bcd", 1, [
          { at: 1, kind: "delete", length: 1 },
          { at: 3, kind: "break" },
        ]),
        "b<hardbreak>cd<hardbreak>",
        "b<hardbreak>cd",
      ],
      [
        staleTab("bcd", 2, [
          { at: 3, kind: "delete", length: 1 },
          { at: 2, kind: "delete", length: 1 },
          { at: 2, kind: "break" },
        ]),
        "bc<hardbreak>d",
        "bc<hardbreak><hardbreak>",
      ],
    ] as const) {
      const { failures, judge, scenario, server } = await judgeBreaks(trace);
      expect(failures, scenario).toEqual([]);
      expect(server, scenario).toBe(written);
      expect(judge(read), scenario).toEqual(fails(read));
      expect((await judgeBreaks(trace, "paired by a way")).judge(read), scenario).toEqual([]);
    }
  });

  test("where her frame brought a collected struct, the match of a break of Bob's that every optimal alignment pairs reads as Alice having held his client up to its clock, so a break of his that his page aligns below it may go: in bc, a break and d, Bob deletes d and the break and puts a break at the start and one at the end, which every optimal alignment pairs; where her frame brought no collected struct, her copy cannot hold his first, his page leaves it out of the alignment and carries it, the server reads a break, bc, a break and d, and a read without his first blocks; where her frame, with her Z at the end, brought one, his page aligns his first and carries neither, the server reads bc, a break, d and Z, and a read without d passes too, which with that clock read nowhere, as before, blocks", async () => {
    const edits: readonly BobEdit[] = [
      { at: 3, kind: "delete", length: 1 },
      { at: 2, kind: "delete", length: 1 },
      { at: 0, kind: "break" },
      { at: 3, kind: "break" },
    ];
    const separate = await judgeBreaks(staleTab("bcd", 2, edits));
    expect(separate.collected).toBe(false);
    expect(separate.failures, separate.scenario).toEqual([]);
    expect(separate.server).toBe("<hardbreak>bc<hardbreak>d");
    expect(separate.judge("<hardbreak>bc<hardbreak>"), separate.scenario).toEqual([]);
    expect(separate.judge("bc<hardbreak>"), separate.scenario).toEqual(fails("bc<hardbreak>"));
    const merged: BreakTrace = {
      ...staleTab("bcd", 2, edits),
      relay: "room",
      via: "one merged frame",
      zAt: 4,
    };
    const collected = await judgeBreaks(merged);
    expect(collected.collected).toBe(true);
    expect(collected.failures, collected.scenario).toEqual([]);
    expect(collected.server).toBe("bc<hardbreak>dZ");
    expect(collected.judge("bc<hardbreak>Z"), collected.scenario).toEqual([]);
    expect((await judgeBreaks(merged, "the paired clock")).judge("bc<hardbreak>Z")).toEqual(
      fails("bc<hardbreak>Z")
    );
  });

  test("a break of Bob's that some optimal alignment pairs, but not every one, lets none of his go below its clock, with a collected struct in her frame or without: in bc, a break and d, Bob deletes the break, which writes d again, and puts two breaks at the end, either of which may pair with her copy's; his page pairs neither and carries both, so the server reads bc, a break, d and two breaks, and a read that lost both blocks; with the clock of any break that may pair, in every frame, as before, the oracle passes it", async () => {
    const separate = staleTab("bcd", 2, [
      { at: 2, kind: "delete", length: 1 },
      { at: 3, kind: "break" },
      { at: 4, kind: "break" },
    ]);
    const merged: BreakTrace = { ...separate, relay: "room", via: "one merged frame", zAt: 4 };
    for (const [trace, collected, z] of [
      [separate, false, ""],
      [merged, true, "Z"],
    ] as const) {
      const judged = await judgeBreaks(trace);
      expect(judged.collected).toBe(collected);
      expect(judged.failures, judged.scenario).toEqual([]);
      expect(judged.server).toBe(`bc<hardbreak>d<hardbreak><hardbreak>${z}`);
      const lost = `bc<hardbreak>d${z}`;
      expect(judged.judge(lost), judged.scenario).toEqual(fails(lost));
      expect((await judgeBreaks(trace, "a pairable clock")).judge(lost), judged.scenario).toEqual(
        []
      );
    }
  });

  /** `who` deletes the token at `at` of the unit in her view. */
  const deletes = (who: "alice" | "carol", at: number): Step => ({
    told: `${who === "alice" ? "Alice" : "Carol"} deletes at ${at}`,
    write: (each, unitId) => {
      const page = each[who];
      if (page === undefined) throw new Error("the room has no Carol");
      deletesAt(page.view, unitId, at);
    },
  });
  /** `who` sends what she wrote to the pages online. */
  const sends = (who: "alice" | "carol"): Step => ({
    told: `${who === "alice" ? "Alice" : "Carol"} sends`,
    write: (each) => {
      const page = each[who];
      if (page === undefined) throw new Error("the room has no Carol");
      each.send(page);
    },
  });
  const bobLeaves: Step = { told: "Bob goes offline", write: (each) => each.disconnect(each.bob) };
  const bobReturns: Step = {
    told: "Bob comes back online",
    write: (each) => each.reconnect(each.bob),
  };
  /**
   * In bc, a break and d, Bob puts a break at the start, which every page has, then deletes d and
   * the seed's break and puts a break at the end; `by` deletes his first through `via`, where
   * Carol's reaches Alice before her Tab.
   */
  const deletedFirst = (by: "alice" | "carol", via: Via): BreakTrace => ({
    ...staleTab("bcd", 2, [
      { at: 0, kind: "break" },
      { at: 4, kind: "delete", length: 1 },
      { at: 3, kind: "delete", length: 1 },
      { at: 3, kind: "break" },
    ]),
    shown: { before: by === "alice" ? [deletes(by, 0)] : [deletes(by, 0), sends(by)], edits: 1 },
    via,
  });

  test("the second case, widened: a break of Bob's that Alice saw and deleted comes back once where her delete reaches his page in one frame with her copy: in bc, a break and d, Bob puts a break at the start, which every page has, then deletes d and the seed's break and puts a break at the end; Alice deletes his first and Tabs, in one merged frame; his page held it right before that frame and carries it, so the server reads a break, bc, a break and d, and the case names it; with the case's words before, which held only characters, that read blocks; where her delete reached him in a frame before her copy's, it stays deleted, and a read that brings it back blocks", async () => {
    const together = await judgeBreaks(deletedFirst("alice", "one merged frame"));
    expect(together.failures, together.scenario).toEqual([]);
    expect(together.server).toBe("<hardbreak>bc<hardbreak>d");
    expect(together.excused).toEqual(["3:0"]);
    const oldWords = await judgeBreaks(
      deletedFirst("alice", "one merged frame"),
      "the second case's old words"
    );
    expect(oldWords.judge(together.server)).toEqual(fails(together.server));
    const earlier = await judgeBreaks(deletedFirst("alice", "separate frames"));
    expect(earlier.failures, earlier.scenario).toEqual([]);
    expect(earlier.server).toBe("bc<hardbreak>d");
    expect(earlier.excused).toEqual([]);
    expect(earlier.judge("<hardbreak>bc<hardbreak>d")).toEqual(fails("<hardbreak>bc<hardbreak>d"));
  });

  test("the second case, widened: a break of Bob's that Carol deleted, in a way Alice saw before her Tab, comes back once where Carol's delete reaches his page in one frame with Alice's copy: in bc, a break and d, Bob puts a break at the start, which every page has, then, offline, deletes d and the seed's break and puts a break at the end; Carol deletes his first, Alice sees it and Tabs, and Bob's reconnect brings both in one frame; the server reads a break, bc, a break and d, and the case names it; with the case's words before, which held only the replacing writer's deletes of characters, that read blocks; where Carol's delete reached him in a frame before Alice's copy, it stays deleted, and a read that brings it back blocks", async () => {
    const together = await judgeBreaks(deletedFirst("carol", "a reconnect"));
    expect(together.failures, together.scenario).toEqual([]);
    expect(together.server).toBe("<hardbreak>bc<hardbreak>d");
    expect(together.excused).toEqual(["3:0"]);
    const oldWords = await judgeBreaks(
      deletedFirst("carol", "a reconnect"),
      "the second case's old words"
    );
    expect(oldWords.judge(together.server)).toEqual(fails(together.server));
    const earlier = await judgeBreaks(deletedFirst("carol", "separate frames"));
    expect(earlier.failures, earlier.scenario).toEqual([]);
    expect(earlier.server).toBe("bc<hardbreak>d");
    expect(earlier.excused).toEqual([]);
    expect(earlier.judge("<hardbreak>bc<hardbreak>d")).toEqual(fails("<hardbreak>bc<hardbreak>d"));
  });

  test("the second case reads the token as Bob's page held it right before the frame: in bc, a break and d, Bob puts a break at the start, which every page has, then deletes d and the seed's break and puts a break at the end; Carol deletes his first, which reaches Alice and Bob, then Bob goes offline, Alice Tabs, and his reconnect brings her copy in a frame whose deletes, the room's whole set, name his first again; his page held it no longer, so it stays deleted, the server reads bc, a break and d, and a read that brings it back blocks; read from that frame alone, the case names it and that read passes", async () => {
    const trace: BreakTrace = {
      ...deletedFirst("carol", "separate frames"),
      shown: {
        after: [sends("alice"), bobReturns],
        before: [deletes("carol", 0), sends("carol"), bobLeaves],
        edits: 1,
      },
    };
    const { excused, failures, judge, scenario, server } = await judgeBreaks(trace);
    expect(failures, scenario).toEqual([]);
    expect(server).toBe("bc<hardbreak>d");
    expect(excused).toEqual([]);
    const back = "<hardbreak>bc<hardbreak>d";
    expect(judge(back)).toEqual(fails(back));
    const frameAlone = await judgeBreaks(trace, "the frame alone");
    expect(frameAlone.excused).toEqual(["3:0"]);
    expect(frameAlone.judge(back)).toEqual([]);
  });

  test("the second case, widened to a token Alice never had: in a, a break and b, Bob puts a break after b, which reaches Carol while Alice is offline; Carol deletes it and Alice, from the seed's view, Tabs; Bob's reconnect brings Carol's delete and her copy in one frame, his page carries his break, every page reads a, a break, b and a break, and the case names it; with only the deletes she saw, as before, that read blocks; where Carol's delete reached him in a frame before Alice's copy, it stays deleted, and a read that brings it back blocks", async () => {
    const neverHad = (via: Via): BreakTrace => ({
      ...staleTab("ab", 1, [{ at: 3, kind: "break" }]),
      shown: { before: [deletes("carol", 3), sends("carol")], edits: 1, stale: true },
      via,
    });
    const together = await judgeBreaks(neverHad("a reconnect"));
    expect(together.failures, together.scenario).toEqual([]);
    expect(together.server).toBe("a<hardbreak>b<hardbreak>");
    expect(together.excused).toEqual(["3:0"]);
    expect(together.late).toEqual([]);
    const seenOnly = await judgeBreaks(neverHad("a reconnect"), "only deletes she saw");
    expect(seenOnly.judge(together.server)).toEqual(fails(together.server));
    const earlier = await judgeBreaks(neverHad("separate frames"));
    expect(earlier.failures, earlier.scenario).toEqual([]);
    expect(earlier.server).toBe("a<hardbreak>b");
    expect(earlier.excused).toEqual([]);
    expect(earlier.judge("a<hardbreak>b<hardbreak>")).toEqual(fails("a<hardbreak>b<hardbreak>"));
  });

  test("the late delete: a break of Bob's that Alice never had comes back where Carol deletes it while the replacement is made and her delete reaches his page after the copy, since the late delete removes the original, not the carried one: in a, a break and b, Bob puts a break after b, which reaches Carol while Alice is offline; Carol deletes it, and Alice, from the seed's view, Tabs; through the room relay her copy reaches Bob first and Carol's delete after it, his page carries his break, every page reads a, a break, b and a break, and the late delete names it, not the second case; with no late delete, as a control, that read blocks; with the room's deletes unread, as another, the second case names it from the frame's deletes of the replaced element's children; where Alice had his break, nothing names it, her copy's stands once and a read with it twice blocks, which, read as a token she never had, passes", async () => {
    const late: BreakTrace = {
      ...staleTab("ab", 1, [{ at: 3, kind: "break" }]),
      relay: "room",
      shown: { before: [deletes("carol", 3)], edits: 1, stale: true },
    };
    const judged = await judgeBreaks(late);
    expect(judged.failures, judged.scenario).toEqual([]);
    expect(judged.server).toBe("a<hardbreak>b<hardbreak>");
    expect(judged.excused).toEqual([]);
    expect(judged.late).toEqual(["3:0"]);
    expect((await judgeBreaks(late, "no late delete")).judge(judged.server)).toEqual(
      fails(judged.server)
    );
    expect((await judgeBreaks(late, "the room unread")).excused).toEqual(["3:0"]);
    const had: BreakTrace = {
      ...staleTab("bcd", 0, [
        { at: 0, kind: "break" },
        { at: 4, kind: "break" },
      ]),
      relay: "room",
      shown: { before: [deletes("carol", 0)], edits: 1 },
    };
    const kept = await judgeBreaks(had);
    expect(kept.failures, kept.scenario).toEqual([]);
    expect(kept.server).toBe("<hardbreak>bcd<hardbreak>");
    expect([...kept.excused, ...kept.late]).toEqual([]);
    const twice = "<hardbreak><hardbreak>bcd<hardbreak>";
    expect(kept.judge(twice)).toEqual(fails(twice));
    const asNeverHad = await judgeBreaks(had, "a token she had");
    expect(asNeverHad.late).toEqual(["3:0"]);
    expect(asNeverHad.judge(twice)).toEqual([]);
  });

  test("a letter of Bob's that Alice never had gets no excuse, as the oracle counts letters by seed source: in bcd, Bob puts a break after b, which writes c and d again and reaches Carol while Alice is offline; Carol deletes his c, and Alice, from the seed's view, Tabs; where Carol's delete reaches Bob after her copy, through the room relay, or with it, on his reconnect, his page pairs his c with her copy's, which Carol's page then deletes, every page reads b and d, and nothing names his c, so a read that brings c back, as a carry whose Carol page dropped her delete would, blocks; with the character form excused, as a control, the late delete or the second case names his c and that read passes", async () => {
    const late: BreakTrace = {
      ...staleTab("bcd", 0, [{ at: 1, kind: "break" }]),
      relay: "room",
      shown: { before: [deletes("carol", 2)], edits: 1, stale: true },
    };
    const reconnect: BreakTrace = {
      ...staleTab("bcd", 0, [{ at: 1, kind: "break" }]),
      via: "a reconnect",
      shown: { before: [deletes("carol", 2), sends("carol")], edits: 1, stale: true },
    };
    for (const [trace, branch] of [
      [late, "late"],
      [reconnect, "excused"],
    ] as const) {
      const judged = await judgeBreaks(trace);
      expect(judged.failures, judged.scenario).toEqual([]);
      expect(judged.server).toBe("bd");
      expect([...judged.excused, ...judged.late]).toEqual([]);
      expect(judged.judge("bcd")).toEqual(["bcd: c reads 1, not 0 to 0"]);
      const control = await judgeBreaks(trace, "the character form");
      expect(control[branch], control.scenario).toEqual(["3:3"]);
      expect(control.judge("bcd")).toEqual([]);
    }
  });

  test("the second case names no delete of a token Alice had and did not see deleted: in bcd Bob puts a break at the start, which every page has, then, offline, one at the end; Carol deletes his first, which Alice does not see before her Tab, and Bob's reconnect brings both in one frame; her copy holds his first, so it stands once as the carry decides, the server reads a break, bcd and a break, and nothing is excused: a read with his first twice, or without it, blocks; read as a token she never had, as a control, the case names it and the read with it twice passes", async () => {
    const trace: BreakTrace = {
      ...staleTab("bcd", 0, [
        { at: 0, kind: "break" },
        { at: 4, kind: "break" },
      ]),
      shown: { before: [deletes("carol", 0)], edits: 1 },
      via: "a reconnect",
    };
    const { excused, failures, judge, scenario, server } = await judgeBreaks(trace);
    expect(failures, scenario).toEqual([]);
    expect(server).toBe("<hardbreak>bcd<hardbreak>");
    expect(excused).toEqual([]);
    const twice = "<hardbreak><hardbreak>bcd<hardbreak>";
    for (const read of [twice, "bcd<hardbreak>"]) {
      expect(judge(read)).toEqual(fails(read));
    }
    const had = await judgeBreaks(trace, "a token she had");
    expect(had.excused).toEqual(["3:0"]);
    expect(had.judge(twice)).toEqual([]);
  });

  test("the oracle refuses a copy of Alice's that holds two hard breaks, as its one copy slot stands for one: in bc, a break and d, Bob puts a break at the start, which every page has and Alice keeps, then deletes d and the seed's break and puts one at the end", async () => {
    const trace: BreakTrace = {
      ...staleTab("bcd", 2, [
        { at: 0, kind: "break" },
        { at: 4, kind: "delete", length: 1 },
        { at: 3, kind: "delete", length: 1 },
        { at: 3, kind: "break" },
      ]),
      shown: { before: [], edits: 1 },
    };
    await expect(judgeBreaks(trace)).rejects.toThrow("her copy holds 2 hard breaks, one at most");
  });

  test("the pinned seeds fail where Bob's page reads none of its own inline nodes absent from the copy: with that reading taken away, the oracle fails each of them", async () => {
    for (const run of PINNED) {
      let asked = 0;
      const none = spyOn(absentReading, "absentNodes").mockImplementation(() => {
        asked += 1;
        return new Map();
      });
      try {
        expect((await judgeBreaks(run)).failures, `seed ${run}`).not.toEqual([]);
      } finally {
        none.mockRestore();
      }
      expect(asked, `seed ${run}`).toBeGreaterThan(0);
    }
  });

  test("the refused place reads Bob's element as the frame that replaced it left it, before Yjs collects what it deleted, as his page does: in b, a break and cd, Bob puts a break between c and d, which writes d again, then another before it; Alice types Z at the end and Tabs, in one merged frame, which puts her Z into his element after the d she saw and before both his breaks; every way of her copy then leaves each one place, after her Z, past her copy of d, the next letter of his view, so his page loses both, the server reads b, a break, cd and Z, and the oracle passes it; read from his element as it stood before that frame, where her Z may stand anywhere, as before, both stay needed and that read blocks", async () => {
    const trace: BreakTrace = {
      ...staleTab("bcd", 1, [
        { at: 3, kind: "break" },
        { at: 3, kind: "break" },
      ]),
      via: "one merged frame",
      zAt: 4,
    };
    const { collected, failures, refused, scenario, server } = await judgeBreaks(trace);
    expect(collected).toBe(false);
    expect(failures, scenario).toEqual([]);
    expect(server).toBe("b<hardbreak>cdZ");
    expect(refused).toEqual([
      { id: "3:0", next: 3, place: 5 },
      { id: "3:4", next: 3, place: 5 },
    ]);
    const before = await judgeBreaks(trace, "the members before the frame");
    expect(before.refused).toEqual([]);
    expect(before.judge(server)).toEqual(fails(server));
  });

  test("the refused place: in seed 302 every way of Alice's copy leaves Bob's breaks 4:0 and 4:8 one place, after her Z, past her copy of f, the next letter of his view, which his view puts after them; so 4:8, above the fourth case's bound, is lost, as at main, and without the case the oracle needs it", async () => {
    const { failures, refused, scenario } = await judgeBreaks(302);
    expect(failures, scenario).toEqual([]);
    expect(refused).toEqual([
      { id: "4:0", next: 4, place: 10 },
      { id: "4:8", next: 4, place: 10 },
    ]);
    expect((await judgeBreaks(302, "the refused place")).failures).not.toEqual([]);
  });

  test("the refused place needs a break in Alice's copy: in bcd Bob deletes d, puts a break after b, which writes c again, and another right after it; Alice, stale, Tabs; her copy holds no break, so his page never asks where his second break stands and carries it, and a read that lost it blocks; with the refused place read whatever the copy holds, as before, the oracle passes it", async () => {
    const trace: BreakTrace = {
      clients: CLIENT_ORDERS[0],
      edits: [
        { at: 2, kind: "delete", length: 1 },
        { at: 1, kind: "break" },
        { at: 2, kind: "break" },
      ],
      order: "the typing first",
      relay: "sender",
      split: 0,
      via: "separate frames",
      word: "bcd",
      zAt: undefined,
    };
    const { failures, judge, refused, scenario, server } = await judgeBreaks(trace);
    expect(failures, scenario).toEqual([]);
    expect(refused).toEqual([]);
    expect(server).toBe("b<hardbreak>c");
    expect(judge("bc")).toEqual(["bc: the hard breaks stand otherwise than the trace allows"]);
    expect((await judgeBreaks(trace, "the copy's break")).judge("bc")).toEqual([]);
  });

  test("(d)'s widening: in seeds 434 and 750 Alice's Z, on Bob's page when her Tab came, stands between the letters around a letter he deleted that he kept, which comes back, as at main; without her Z the delete holds, and without the widening the oracle fails them", async () => {
    for (const [run, letter] of [
      [434, "c"],
      [750, "f"],
    ] as const) {
      const { failures, scenario, server } = await judgeBreaks(run);
      expect(failures, scenario).toEqual([]);
      expect(server.includes(letter)).toBe(true);
      expect((await judgeBreaks(run, "the neighbours")).failures).not.toEqual([]);
      expect((await judgeBreaks(run, undefined, { noZ: true })).server.includes(letter)).toBe(
        false
      );
    }
  });
});

describe("generated: Alice sees Bob's hard breaks, keeps or deletes them, then replaces the item", () => {
  const LETTERS = "bcdfghjkmnp";
  // Every page and the server read Bob's view after his later edits, which Alice never saw, less
  // the breaks her editor deleted, by item: the word, each break she kept and his Y, where he
  // typed one, exactly in that order, his Y in his authorship; a break he put and undid stands
  // nowhere. Read from the trace, the oracle also accepts:
  // - v34's second case, widened: a break of his she deleted, whose delete reaches his page in
  //   one frame with her copy, may stand again, once, at its place in his view, since his page
  //   carries it as it would a character. Read by item: his page held it right before the frame
  //   that replaced the item, and that frame itself deletes it;
  // - the editor's own loss of a merge: a letter of his that the run without the structural edit
  //   lacks, whose text her break delete deleted, while no carry deleted it or its text, may be
  //   absent, since that frame replaces no element;
  // - concurrent texts at one place: his letters typed before a break she deleted, or between two
  //   she deleted, and the letters her merge wrote again after them reached the same place
  //   unseen by each other, so either may stand first, each whole and in its own order;
  // - v34's fourth case, through a rewrite: a later letter of his equal to no letter of her copy,
  //   at or below the clock of a letter of his own client in his view equal to one of her copy,
  //   may be lost, since the alignment may pair her copy with that letter, which his Undo of a
  //   break wrote again; as the carry's matches do, the bound counts his rewrites.
  const textFrom = (tokens: readonly Token[]) =>
    tokens.map(({ letter }) => letter ?? "<hardbreak>").join("");
  /** What the oracle reads from a seed's trace. */
  interface SawTrace {
    /** Bob's view after his later edits, by item. */
    readonly view: readonly Token[];
    /** The letters of his view that he typed after Alice's last look at the item. */
    readonly later: ReadonlySet<string>;
    /** The breaks of his view that Alice's editor deleted, by item. */
    readonly gone: ReadonlySet<string>;
    /** The breaks she meant to delete, by the position she deleted at. */
    readonly aimed: ReadonlySet<string>;
    /**
     * The breaks she deleted that his page held right before the frame that replaced the item,
     * and that this frame itself deletes, by item.
     */
    readonly back: ReadonlySet<string>;
    /** His later letters that her merge of two texts took, and no carry. */
    readonly merged: ReadonlySet<string>;
    /** The letters of her copy as she replaced the item. */
    readonly copy: ReadonlySet<string>;
    /** The highest clock of a letter of his own client in his view equal to one of her copy. */
    readonly bound: number;
  }
  interface SawRules {
    readonly secondCase: boolean;
    readonly lostWithMerge: boolean;
    readonly concurrent: boolean;
    readonly byItem: boolean;
    readonly fourthCase: boolean;
  }
  const ALL_RULES: SawRules = {
    byItem: true,
    concurrent: true,
    fourthCase: true,
    lostWithMerge: true,
    secondCase: true,
  };
  /** The texts the oracle accepts for `trace` under `rules`. */
  function sawTexts(trace: SawTrace, rules: SawRules): string[] {
    const gone = rules.byItem ? trace.gone : trace.aimed;
    const later = (token: Token) => trace.later.has(token.id);
    // Each place of a break she deleted where his later letters stand before it, or between two:
    // those letters, and the letters she saw that her merge wrote again right after them.
    const sites: { readonly mine: readonly Token[]; readonly hers: readonly Token[] }[] = [];
    for (let at = 0; at < trace.view.length; ) {
      const inside = (token: Token | undefined) =>
        token !== undefined && (gone.has(token.id) || later(token));
      if (!inside(trace.view[at])) {
        at++;
        continue;
      }
      let end = at;
      while (inside(trace.view[end])) end++;
      const block = trace.view.slice(at, end);
      let stop = end;
      while (
        trace.view[stop] !== undefined &&
        trace.view[stop].letter !== undefined &&
        !later(trace.view[stop])
      )
        stop++;
      if (gone.has(block[block.length - 1].id) && block.some(later) && stop > end) {
        sites.push({ hers: trace.view.slice(end, stop), mine: block.filter(later) });
      }
      at = end;
    }
    let variants: (readonly Token[])[] = [trace.view];
    for (const id of gone) {
      const comes = rules.secondCase && trace.back.has(id);
      variants = variants.flatMap((tokens) => {
        const without = tokens.filter((each) => each.id !== id);
        return comes ? [tokens, without] : [without];
      });
    }
    if (rules.lostWithMerge) {
      for (const id of trace.merged) {
        variants = variants.flatMap((tokens) => [tokens, tokens.filter((each) => each.id !== id)]);
      }
    }
    if (rules.fourthCase) {
      const clockOf = (id: string) => Number(id.split(":")[1]);
      for (const { id, letter } of trace.view) {
        if (!trace.later.has(id) || letter === undefined || trace.copy.has(letter)) continue;
        if (clockOf(id) > trace.bound) continue;
        variants = variants.flatMap((tokens) => [tokens, tokens.filter((each) => each.id !== id)]);
      }
    }
    if (rules.concurrent) {
      for (const { hers, mine } of sites) {
        variants = variants.flatMap((tokens) => {
          const ids = tokens.map(({ id }) => id);
          const order = [...mine, ...hers].map(({ id }) => id);
          const start = ids.indexOf(order[0]);
          if (start < 0 || ids.slice(start, start + order.length).join() !== order.join()) {
            return [tokens];
          }
          const end = start + order.length;
          return [tokens, [...tokens.slice(0, start), ...hers, ...mine, ...tokens.slice(end)]];
        });
      }
    }
    return [...new Set(variants.map(textFrom))];
  }
  /** What a seed's play gives: each surface's read, the trace the oracle reads, the scenario. */
  interface SawPlayed {
    readonly reads: readonly (readonly Token[])[];
    readonly trace: Omit<SawTrace, "merged">;
    /** Every item her break deletes deleted, by id: her merge's. */
    readonly mergeDeleted: ReadonlySet<string>;
    /** Every item a frame of hers deleted that also replaced an element, by id. */
    readonly replacedAlong: ReadonlySet<string>;
    /** Every item a carry's write deleted, by id. */
    readonly carryDeleted: ReadonlySet<string>;
    /** The text item each of his later letters stood in, by the letter's id. */
    readonly textOf: ReadonlyMap<string, string>;
    /** The letters every page's carry left out because its update holds a spare of them. */
    readonly spared: NonNullable<typeof carryWork.spared>;
    /** The first item of each letter an edit wrote again, by the item it wrote. */
    readonly firstOf: ReadonlyMap<string, string>;
    /** The first item of each letter of her copy as she replaced the item. */
    readonly copyItems: ReadonlySet<string>;
    readonly scenario: string;
  }
  /** What seed `run` draws before its room opens. */
  function drawSaw(run: number) {
    const pick = seeded(run);
    const word = LETTERS.slice(0, 3 + pick(5));
    const relay: Relay = pick(2) === 0 ? "sender" : "room";
    const via = VIAS[pick(VIAS.length)];
    const order = ORDERS[pick(ORDERS.length)];
    const clients = CLIENT_ORDERS[pick(CLIENT_ORDERS.length)];
    const breakAts = Array.from({ length: 1 + pick(2) }, () => 1 + pick(word.length - 1));
    const deletes = breakAts.map(() => pick(2) === 0);
    const replaces = (["Tab", "Tab, then Shift-Tab", "a move"] as const)[pick(3)];
    const later = (
      ["types Y", "puts a break and undoes it", "types Y and puts a break and undoes it"] as const
    )[pick(3)];
    const yAt = pick(word.length + 1);
    const undoneAt = pick(word.length + 1);
    return { breakAts, clients, deletes, later, order, relay, replaces, undoneAt, via, word, yAt };
  }
  /**
   * What a control adds to a play: `answer` is how a reconnect's state answer reaches Bob, as ygo
   * cuts it unless it says otherwise; `before` is what the room sends before it, as the seed
   * chooses unless the row says otherwise, with no drop where the row gives it; `marker` and
   * `carry` as `MarkerAndCarry` says, the carry turned off before Alice's writes; `via`, where
   * given, is how Alice's writes reach Bob in place of the seed's way.
   */
  interface SawControls extends MarkerAndCarry {
    readonly answer?: Answer;
    readonly before?: BeforeTheAnswer;
    readonly via?: Via;
  }
  /** Plays seed `run`, with Alice's structural edit or without it, with the test-only `controls`. */
  async function sawPlay(
    run: number,
    structural: boolean,
    { answer, before, carry = true, marker = true, via: given }: SawControls = {}
  ): Promise<SawPlayed> {
    let played: SawPlayed | undefined;
    const drawn = drawSaw(run);
    const { breakAts, clients, deletes, later, order, relay, replaces, undoneAt, word, yAt } =
      drawn;
    const via = given ?? drawn.via;
    const markdown = listSeed(word);
    resetCarryWork();
    const options: RoomOptions = {
      beforeTheAnswer: before ?? beforeTheAnswerOf(run),
      dropsFirst: before === undefined && dropsFirstOf(run),
      clients,
      relay,
      undo: "local" as const,
      ...(marker ? {} : { marker }),
    };
    await withRoom(markdown, options, async (room) => {
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, word);
      // A break that splits or merges a text, or an Undo of one, writes the tail of the text
      // again: each written letter pairs with the last gone one equal to it, from the end.
      const firstOf = new Map<string, string>();
      const writesAgain = (doc: Y.Doc, edit: () => void) => {
        const before = liveTokens(doc, unitId);
        edit();
        const after = liveTokens(doc, unitId);
        const was = new Set(before.map(({ id }) => id));
        const now = new Set(after.map(({ id }) => id));
        const gone = before.filter(({ id, letter }) => letter !== undefined && !now.has(id));
        let paired = gone.length - 1;
        for (const token of [...after].reverse()) {
          if (token.letter === undefined || was.has(token.id)) continue;
          let k = paired;
          while (k >= 0 && gone[k].letter !== token.letter) k--;
          if (k < 0) continue;
          firstOf.set(token.id, firstOf.get(gone[k].id) ?? gone[k].id);
          paired = k - 1;
        }
      };
      // Bob's breaks, which every page has.
      for (const at of [...breakAts].sort((a, b) => b - a)) {
        const { schema, tr } = bob.view.state;
        writesAgain(bob.doc, () =>
          bob.view.dispatch(
            tr.insert(positionIn(bob.view.state.doc, unitId, at), schema.nodes.hardbreak.create())
          )
        );
        bob.view.dispatch(closeHistory(bob.view.state.tr));
      }
      room.sync();
      await room.settle();
      const replaced = watchReplacement(room, bob, unitId, () => undefined);
      if (!carry) carryOff(room);
      const shared = new Set(liveTokens(alice.doc, unitId).map(({ id }) => id));
      const breakIds = liveTokens(alice.doc, unitId)
        .filter(({ letter }) => letter === undefined)
        .map(({ id }) => id);
      const deleted = new Set(breakIds.filter((_, k) => deletes[k] ?? false));
      const carryDeleted = new Set<string>();
      for (const page of room.pages) {
        page.doc.on("afterTransaction", (transaction: Y.Transaction) => {
          const ranges: readonly ItemRange[] | undefined =
            transaction.meta.get(STRUCTURAL_CARRY_META);
          if (!transaction.local || ranges === undefined) return;
          for (const { id, length } of ranges) {
            for (let at = id.clock; at < id.clock + length; at++)
              carryDeleted.add(itemKey({ client: id.client, clock: at }));
          }
        });
      }
      const mergeDeleted = new Set<string>();
      let gone = new Set<string>();
      const aliceDeletes: Replace = (each) => {
        const record = (transaction: Y.Transaction) => {
          Y.iterateDeletedStructs(transaction, transaction.deleteSet, (struct) => {
            const { client, clock } = struct.id;
            for (let at = clock; at < clock + struct.length; at++) {
              mergeDeleted.add(itemKey({ client, clock: at }));
            }
          });
        };
        each.alice.doc.on("afterTransaction", record);
        for (const id of [...deleted].reverse()) {
          const at = liveTokens(each.alice.doc, unitId).findIndex((token) => token.id === id);
          if (at >= 0) writesAgain(each.alice.doc, () => deletesAt(each.alice.view, unitId, at));
        }
        each.alice.doc.off("afterTransaction", record);
        const live = new Set(liveTokens(each.alice.doc, unitId).map(({ id }) => id));
        gone = new Set(breakIds.filter((id) => !live.has(id)));
      };
      const replacing: readonly Replace[] =
        replaces === "Tab"
          ? [alicePresses("Tab")]
          : replaces === "a move"
            ? aliceMovesUpInTwo()
            : [alicePresses("Tab"), alicePresses("Shift-Tab")];
      const delivery = deliveryOf(relay, via);
      if (delivery === "a reconnect") room.disconnect(bob);
      const bobsLater = () => {
        if (later !== "puts a break and undoes it")
          typesAs(
            bob.view,
            unitId,
            Math.min(yAt, liveTokens(bob.doc, unitId).length),
            "Y",
            "human:bob"
          );
        if (later !== "types Y") {
          bob.view.dispatch(closeHistory(bob.view.state.tr));
          const { schema, tr } = bob.view.state;
          const at = Math.min(undoneAt, liveTokens(bob.doc, unitId).length);
          writesAgain(bob.doc, () =>
            bob.view.dispatch(
              tr.insert(positionIn(bob.view.state.doc, unitId, at), schema.nodes.hardbreak.create())
            )
          );
          writesAgain(bob.doc, () =>
            expect(pressKey(bob.view, "Mod-z").defaultPrevented).toBe(true)
          );
        }
      };
      let copy = new Set<string>();
      let copyItems = new Set<string>();
      // The items each of Alice's writes deleted, and whether it replaced the element: deleted
      // the item of the unit's own element.
      const aliceWrote: { readonly deleted: ReadonlySet<string>; readonly replaced: boolean }[] =
        [];
      let element = "";
      const recordWrite = (transaction: Y.Transaction) => {
        if (!transaction.local) return;
        const deleted = new Set<string>();
        Y.iterateDeletedStructs(transaction, transaction.deleteSet, (struct) => {
          for (let at = struct.id.clock; at < struct.id.clock + struct.length; at++) {
            deleted.add(itemKey({ client: struct.id.client, clock: at }));
          }
        });
        aliceWrote.push({ deleted, replaced: deleted.has(element) });
      };
      const alicesWrites = () => {
        const item = elementById(alice.doc, unitId)._item;
        if (item === null) throw new Error("the unit's element has no item");
        element = itemKey(item.id);
        alice.doc.on("afterTransaction", recordWrite);
        aliceDeletes(room, unitId);
        const copied = liveTokens(alice.doc, unitId);
        copy = new Set(copied.flatMap(({ letter }) => (letter === undefined ? [] : [letter])));
        copyItems = new Set(copied.map(({ id }) => firstOf.get(id) ?? id));
        if (structural) for (const each of replacing) each(room, unitId);
        alice.doc.off("afterTransaction", recordWrite);
      };
      if (order === "the edit first") alicesWrites();
      bobsLater();
      const view = liveTokens(bob.doc, unitId);
      const textOf = new Map<string, string>();
      for (const child of elementById(bob.doc, unitId).toArray()) {
        if (!(child instanceof Y.XmlText) || child._item === null) continue;
        for (let item = child._start; item !== null; item = item.right) {
          for (let at = 0; at < item.length; at++) {
            textOf.set(
              itemKey({ client: item.id.client, clock: item.id.clock + at }),
              itemKey(child._item.id)
            );
          }
        }
      }
      if (order === "the typing first") alicesWrites();
      if (delivery === "a reconnect") {
        room.sync();
        room.reconnect(bob, answer);
      } else if (order === "the typing first") {
        room.send(bob);
        room.send(alice, via === "one merged frame");
      } else {
        room.send(alice, via === "one merged frame");
        room.send(bob);
      }
      await room.settle();
      expectConverged(room);
      const kept = breakIds.length - deleted.size;
      const bobClient = String(bob.doc.clientID);
      const bound = Math.max(
        -1,
        ...view
          .filter(
            ({ id, letter }) =>
              letter !== undefined && id.split(":")[0] === bobClient && copy.has(letter)
          )
          .map(({ id }) => Number(id.split(":")[1]))
      );
      // Her writes reach the room as one frame where they travel together, else each as its own.
      // A reconnect brings them together in its answer where its server writes the marker: Bob's
      // page holds what the room broadcasts before the answer, which the answer brings too, and
      // applies it after the answer, where it integrates nothing, or drops it at a close, and the
      // next answer brings it; so his page runs the transactions it runs with nothing before the
      // answer. Without the marker each message reads alone.
      const together =
        via === "one merged frame" || (delivery === "a reconnect" && options.marker !== false);
      const frames = together ? [aliceWrote] : aliceWrote.map((write) => [write]);
      const replacedAlong = new Set(
        frames.flatMap((frame) =>
          frame.some(({ replaced }) => replaced) ? frame.flatMap(({ deleted }) => [...deleted]) : []
        )
      );
      played = {
        carryDeleted,
        copyItems,
        firstOf,
        mergeDeleted,
        reads: [...room.pages.map((page) => page.doc), room.server].map((doc) =>
          liveTokens(doc, unitId)
        ),
        scenario: `${JSON.stringify(word)}, the ${relay} relay, ${via}, ${order}, clients ${JSON.stringify(clients)}; Bob puts breaks at ${breakAts.join(", ")}, which every page has; Alice deletes ${deleted.size} of them, keeps ${kept}, and replaces the item by ${replaces}; Bob, unseen, ${later}`,
        replacedAlong,
        spared: [...(carryWork.spared ?? [])],
        textOf,
        trace: {
          aimed: deleted,
          back: new Set(
            [...gone].filter((id) => {
              const frame = replaced();
              return frame?.live.some((token) => token.id === id) === true && frame.deletes(id);
            })
          ),
          bound,
          copy,
          gone,
          later: new Set(
            view.flatMap(({ id, letter }) => (letter !== undefined && !shared.has(id) ? [id] : []))
          ),
          view,
        },
      };
    });
    if (played === undefined) throw new Error(`seed ${run} played nothing`);
    return played;
  }
  /**
   * His later letters lost to her merge in `head`: the run without the structural edit lacks
   * each, by item, and her break delete deleted its text in a frame that replaced no element,
   * while no carry deleted it or its text.
   */
  const mergedOf = (head: SawPlayed, bareIds: ReadonlySet<string>): Set<string> =>
    new Set(
      [...head.trace.later].filter((id) => {
        const text = head.textOf.get(id);
        return (
          !bareIds.has(id) &&
          text !== undefined &&
          head.mergeDeleted.has(text) &&
          !head.replacedAlong.has(text) &&
          !head.carryDeleted.has(id) &&
          !head.carryDeleted.has(text)
        );
      })
    );
  /**
   * Each letter a carry left out through the `unlike` pool, a replacer's letter the alignment
   * matched to another writer's in other marks, that her copy does not hold by item: such a drop
   * stands for the dropped letter only where her copy holds it, followed back through the
   * edits that wrote it again.
   */
  const unlikeFaults = (played: SawPlayed): string[] =>
    played.spared.flatMap((entry) => {
      if (entry.pool !== "unlike") return [];
      const id = itemKey(entry);
      return played.copyItems.has(played.firstOf.get(id) ?? id)
        ? []
        : [`${id} left out through unlike, which her copy does not hold`];
    });
  /**
   * Plays seed `run`, with the test-only `controls`, and judges it: what its pages and the server
   * miss, and the scenario.
   */
  async function sawRun(run: number, rules: SawRules = ALL_RULES, controls: SawControls = {}) {
    const head = await sawPlay(run, true, controls);
    const bare = await sawPlay(run, false, controls);
    const lost = mergedOf(head, new Set(bare.reads[bare.reads.length - 1].map(({ id }) => id)));
    // The run without the structural edit excuses a letter lost to her merge only where main
    // loses it too: it excuses a miss against the trace, never a result worse than main.
    const atMain =
      lost.size === 0
        ? new Set<string>()
        : new Set(
            (await sawPlay(run, true, { ...controls, carry: false })).reads
              .at(-1)
              ?.map(({ id }) => id)
          );
    const merged = new Set([...lost].filter((id) => !atMain.has(id)));
    if (process.env.STRUCTURAL_CARRY_PRINT_SHARED === "1") {
      for (const id of lost) {
        console.log(
          `SHARED saw seed ${run}, ${JSON.stringify(controls)}: ${id} lost to her merge, ${atMain.has(id) ? "which main keeps: no named limit" : "as main loses it"}`
        );
      }
    }
    const trace = { ...head.trace, merged };
    const allowed = sawTexts(trace, rules);
    const failures: string[] = [];
    for (const read of head.reads) {
      if (!allowed.includes(textFrom(read))) {
        failures.push(`${textFrom(read)}, not ${allowed.join(" or ")}`);
      }
      for (const { letter, look } of read) {
        if (letter === "Y" && !look.includes('"by":"human:bob"')) {
          failures.push(`${textFrom(read)}: Y reads without Bob's authorship`);
        }
      }
    }
    failures.push(...unlikeFaults(head));
    return { failures, head, scenario: head.scenario, trace };
  }
  const looks = (played: SawPlayed) => played.reads.map((read) => read.map(({ look }) => look));
  for (let run = 1; run <= 120; run++) {
    test(`seed ${run}`, async () => {
      const { failures, scenario } = await sawRun(run);
      expect(failures, scenario).toEqual([]);
    });
    if (drawSaw(run).via !== "a reconnect") continue;
    test(`seed ${run}, a reconnect whose answer ygo cuts into messages, with nothing before it, from a server process that writes no marker: his window holds that answer to its SyncStep2 and reads each message alone with no carry for an element it deletes, and every surface reads as at main`, async () => {
      const main = await sawPlay(run, true, { ...NO_MARKER, carry: false });
      expect(looks(await sawPlay(run, true, NO_MARKER))).toEqual(looks(main));
    });
  }
  test("seed 28, a reconnect whose answer ygo cuts into messages, with nothing before it and no drop, from a server process that writes no marker, with the window's reading of that answer lifted and the carry of a message read alone planned for an element whose copy an earlier message of that answer brought (a control): every surface reads bc<hardbreak>dfg, where main reads bcdfg", async () => {
    expect(drawSaw(28).via).toBe("a reconnect");
    let lifted: SawPlayed | undefined;
    await withoutTheWindowsReading(() =>
      withoutTheUnmarkedRule(async () => {
        lifted = await sawPlay(28, true, NO_MARKER);
      })
    );
    const main = await sawPlay(28, true, { ...NO_MARKER, carry: false });
    expect(lifted?.reads.map(textFrom)).toEqual(Array(3).fill("bc<hardbreak>dfg"));
    expect(main.reads.map(textFrom)).toEqual(Array(3).fill("bcdfg"));
  });
  test("seed 92, with Alice's writes reaching Bob one frame each, live, outside any window (separate frames), reads bcdf, a break, Yg, and fails where the carry puts Bob's carried Y at the start of the text: reading her frames as the room relayed them excuses no misplaced letter (a control)", async () => {
    const online = { via: "separate frames" } as const;
    const { failures, head } = await sawRun(92, ALL_RULES, online);
    expect(failures).toEqual([]);
    expect(head.reads.map(textFrom)).toEqual(Array(3).fill("bcdf<hardbreak>Yg"));
    const plan = carryPlanner.planCarry;
    const misplaced = spyOn(carryPlanner, "planCarry").mockImplementation((...args) => {
      const planned = plan(...args);
      if (planned === undefined) return undefined;
      const units = planned.units.map((unit) => ({
        ...unit,
        runs: unit.runs.map((run) => ({ ...run, offset: 0 })),
      }));
      return { ...planned, units };
    });
    try {
      const planted = await sawRun(92, ALL_RULES, online);
      expect(planted.head.reads.map(textFrom)).toEqual(Array(3).fill("Ybcdf<hardbreak>g"));
      expect(planted.failures).not.toEqual([]);
    } finally {
      misplaced.mockRestore();
    }
  });
  test("seed 94, with Alice's frames reaching Bob one frame each, live, outside any window (separate frames), reads bcdf on every surface, each frame read on its own; on its own delivery, a reconnect whose socket first drops after the answer's first part with the last batch's updates before it, his window holds those frames and the drop drops them, and the next answer reads them as one frame: bc, a break, df, as the answer in one frame, with no failure; with the series begun at Bob's SyncStep1 (a control), they read as parts of the answer, and three hard breaks stand where Alice deleted both of Bob's and he undid his own: bc, three breaks, df; with the close releasing what his window held, each frame read alone (a control), as before a close dropped it, the break is lost: bcdf, unlike the answer in one frame", async () => {
    const online = await sawRun(94, ALL_RULES, { via: "separate frames" });
    expect(online.failures).toEqual([]);
    expect(online.head.reads.map(textFrom)).toEqual(Array(3).fill("bcdf"));
    expect([beforeTheAnswerOf(94), dropsFirstOf(94)]).toEqual(["the last batch's updates", true]);
    const { failures, head, scenario } = await sawRun(94);
    expect(scenario).toContain("a reconnect");
    expect(failures).toEqual([]);
    expect(head.reads.map(textFrom)).toEqual(Array(3).fill("bc<hardbreak>df"));
    expect(looks(head)).toEqual(
      looks(await sawPlay(94, true, { answer: "in one frame", before: "nothing" }))
    );
    const control = await withTheSeriesFromTheSyncStep1(() => sawRun(94));
    expect(control.head.reads.map(textFrom)).toEqual(
      Array(3).fill("bc<hardbreak><hardbreak><hardbreak>df")
    );
    expect(control.failures).not.toEqual([]);
    const released = await withTheCloseReleasing(() => sawRun(94));
    expect(released.head.reads.map(textFrom)).toEqual(Array(3).fill("bcdf"));
    expect(released.failures).toEqual([]);
  });
  const OWN_DELIVERIES = [
    [
      77,
      "the last batch's updates, then an awareness frame",
      true,
      "his window holds those frames and the drop drops them, and the next answer reads them as one frame: bcdf, a break, g",
      "bcdf<hardbreak>g",
      "the break stands twice: bcdf, two breaks, g",
      "bcdf<hardbreak><hardbreak>g",
    ],
    [
      80,
      "the last batch's updates, then an awareness frame",
      false,
      "his window holds those frames and applies them after the answer: bcdfY, a break, gh",
      "bcdfY<hardbreak>gh",
      "his Y and the break each stand three times: bcdf, Y and a break three times, gh",
      "bcdfY<hardbreak>Y<hardbreak>Y<hardbreak>gh",
    ],
  ] as const;
  for (const [run, before, drops, reads, read, doubles, doubled] of OWN_DELIVERIES) {
    test(`seed ${run}, on its own delivery, a reconnect ${drops ? "whose socket first drops after the answer's first part, " : ""}with ${before} before it: ${reads}, as the answer in one frame, with no failure; with the series begun at Bob's SyncStep1 (a control), they read as parts of the answer, and ${doubles}`, async () => {
      expect([beforeTheAnswerOf(run), dropsFirstOf(run)]).toEqual([before, drops]);
      const { failures, head, scenario } = await sawRun(run);
      expect(scenario).toContain("a reconnect");
      expect(failures).toEqual([]);
      expect(head.reads.map(textFrom)).toEqual(Array(3).fill(read));
      expect(looks(head)).toEqual(
        looks(await sawPlay(run, true, { answer: "in one frame", before: "nothing" }))
      );
      const control = await withTheSeriesFromTheSyncStep1(() => sawRun(run));
      expect(control.head.reads.map(textFrom)).toEqual(Array(3).fill(doubled));
      expect(control.failures).not.toEqual([]);
    });
  }
  test("seed 75 needs the second case widened to inline nodes: without it, the break Alice deleted and Bob's page carried again is a miss", async () => {
    expect((await sawRun(75)).failures).toEqual([]);
    expect((await sawRun(75, { ...ALL_RULES, secondCase: false })).failures).not.toEqual([]);
  });
  test("seed 29 reads without Bob's Y only as the editor's own loss of a merge: not where a carry deleted it, nor where the frame that lost it also replaced the element, as in seed 83's one merged frame, and never with a second letter gone", async () => {
    const { failures, head, trace } = await sawRun(29);
    expect(failures).toEqual([]);
    expect(trace.merged.size).toBe(1);
    const [y] = trace.merged;
    expect((await sawRun(29, { ...ALL_RULES, lostWithMerge: false })).failures).not.toEqual([]);
    // The carry deleting his Y, or its text, takes it out of the editor's own loss.
    const carried = { ...head, carryDeleted: new Set([...head.carryDeleted, y]) };
    expect(mergedOf(carried, new Set()).has(y)).toBe(false);
    // So does a frame that replaced the element along with the merge that deleted its text.
    const text = head.textOf.get(y) ?? "";
    expect(head.replacedAlong.has(text)).toBe(false);
    const replacing = { ...head, replacedAlong: new Set([...head.replacedAlong, text]) };
    expect(mergedOf(replacing, new Set()).has(y)).toBe(false);
    const seed83 = await sawRun(83);
    expect(
      [...seed83.head.trace.later].some((id) =>
        seed83.head.replacedAlong.has(seed83.head.textOf.get(id) ?? "")
      )
    ).toBe(true);
    expect(seed83.trace.merged.size).toBe(0);
    // A second letter gone beside his Y is not accepted.
    const read = head.reads[head.reads.length - 1];
    const second = read.filter((_, k) => k !== read.length - 1);
    expect(sawTexts(trace, ALL_RULES)).not.toContain(textFrom(second));
  });
  test("seeds 8 and 96 read his Y and the text her merge wrote again in either order, each whole; seed 111 reads her deleted break by item", async () => {
    for (const run of [8, 96]) {
      expect((await sawRun(run)).failures).toEqual([]);
      expect((await sawRun(run, { ...ALL_RULES, concurrent: false })).failures).not.toEqual([]);
    }
    // Her text split by his Y is not accepted.
    const { trace } = await sawRun(111);
    expect(sawTexts(trace, ALL_RULES)).not.toContain("bcd<hardbreak>fgYhj");
    expect((await sawRun(111)).failures).toEqual([]);
    expect((await sawRun(111, { ...ALL_RULES, byItem: false })).failures).not.toEqual([]);
  });
  test("seed 1 reads without Bob's Y only under the fourth case's rewrite route: his Undo of a break wrote a letter of her copy again above Y's clock; with the bound below Y's clock, that text is not accepted", async () => {
    const { failures, head, trace } = await sawRun(1);
    expect(failures).toEqual([]);
    expect((await sawRun(1, { ...ALL_RULES, fourthCase: false })).failures).not.toEqual([]);
    const y = trace.view.find(({ letter }) => letter === "Y");
    if (y === undefined) throw new Error("seed 1 has no Y");
    const read = textFrom(head.reads[head.reads.length - 1]);
    expect(read).not.toContain("Y");
    const below = { ...trace, bound: Number(y.id.split(":")[1]) - 1 };
    expect(sawTexts(below, ALL_RULES)).not.toContain(read);
  });
  test("a letter left out through the unlike pool stands only where her copy holds it by item, followed back through his rewrites: in seed 1, such a drop of his Y is a fault, and one of a letter his Undo wrote again, whose first item her copy holds, is not", async () => {
    // The control makes the drops itself, each tagged as one through `unlike`.
    const { head } = await sawRun(1);
    const dropOf = (id: string): SawPlayed => {
      const [client, clock] = id.split(":").map(Number);
      const entry = { client, clock, pool: "unlike" as const };
      return { ...head, spared: [entry] };
    };
    const y = head.trace.view.find(({ letter }) => letter === "Y");
    const written = head.trace.view.find(
      ({ id, letter }) =>
        letter !== "Y" && head.trace.later.has(id) && head.copyItems.has(head.firstOf.get(id) ?? "")
    );
    if (y === undefined || written === undefined) throw new Error("seed 1 has no Y or rewrite");
    expect(unlikeFaults(dropOf(y.id))).toEqual([
      `${y.id} left out through unlike, which her copy does not hold`,
    ]);
    expect(unlikeFaults(dropOf(written.id))).toEqual([]);
  });
});

describe("a letter Bob deleted and an equal one Carol's edit wrote again are told apart by item", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`in bx, a break, b, Bob deletes the first b, Carol deletes the break, which writes the second b again, and Alice Tabs, none seeing another, through the ${relay} relay: the second b stands`, async () => {
      await withRoom("- first\n- bx\\\n  b\n- last\n", { carol: true, relay }, async (room) => {
        const { bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no third page");
        const unitId = textblockId(bob.view.state.doc, "bx\nb");
        deletesAt(bob.view, unitId, 0);
        const before = liveTokens(carol.doc, unitId);
        deletesAt(carol.view, unitId, 2);
        const written = liveTokens(carol.doc, unitId).filter(
          ({ id }) => !before.some((token) => token.id === id)
        );
        // Carol's delete of the break merged the two texts, so the editor wrote the second b
        // again with a new item.
        expect(written.map(({ letter }) => letter)).toEqual(["b"]);
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        expectConverged(room);
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          const letters = textOf(elementById(doc, unitId)).replaceAll("<hardbreak>", "");
          expect(letters).toBe("xb");
        }
      });
    });
  }
});

// Bob's c typed again matches Alice's copy of the seed's c, which could be her copy of his own c:
// had she seen it, she would have seen x and deleted it, so x is not carried (the sixth case).
describe("a letter Bob typed unseen before he deleted a letter and typed it again at its place is not carried, since the replacer's copy of the retyped letter may be hers of his: as at main", () => {
  for (const relay of ["sender", "room"] as const) {
    for (const order of ORDERS) {
      const which = order === "the typing first" ? "Bob's edits" : "Alice's Tab";
      test(`in abc Bob, unseen, types x at the start, then deletes c and types c again at its place; Alice, stale, Tabs; ${which} first, through the ${relay} relay: abc, x not carried and c once, as at main`, async () => {
        await withRoom("- first\n- abc\n- last\n", { relay }, async (room) => {
          const edits = (view: EditorView, unitId: string): void => {
            typesAs(view, unitId, 0, "x", "human:bob");
            deletesAt(view, unitId, 3);
            typesAs(view, unitId, 3, "c", "human:bob");
            expect(textOf(elementById(room.bob.doc, unitId))).toBe("xabc");
          };
          const unitId = await deleteBesideATab(
            room,
            edits,
            "abc",
            relay,
            "separate frames",
            order
          );
          expectHeld(room, unitId, { text: "abc" });
        });
      });
    }
  }
});

/** A letter Alice typed after her structural edit, and the sources visible beside it then. */
interface AlicesLetter {
  readonly source: string;
  readonly letter: string;
  readonly before: string | null;
  readonly after: string | null;
  /** Whether it ended a text in her view then: a hard break, an inline node or nothing came next. */
  readonly atEnd: boolean;
}

/** The actor whose authorship mark the generated rows' seed text carries. */
const SEED_AUTHOR = "human:seed";

/** A look as a person reads it: the letter and its marks, its author named; a node as it is. */
function describeLook(look: string): string {
  if (look.startsWith("<")) return look;
  const marks = JSON.parse(look.slice(1)) as [string, { readonly by?: string }][];
  const names = marks.map(([key, value]) => (key === "proofAuthored" ? `by ${value.by}` : key));
  return names.length === 0 ? look[0] : `${look[0]} (${names.join(", ")})`;
}

/** The writer the authorship mark of `look` names, if it holds one. */
function authorshipOf(look: string): string | undefined {
  if (look.startsWith("<")) return undefined;
  const marks = JSON.parse(look.slice(1)) as [string, { readonly by?: string }][];
  return marks.find(([key]) => key === "proofAuthored")?.[1].by;
}

describe("generated: other writers type beside Bob's deletes, then a structural edit", () => {
  const ALPHABET = "abcde";
  // CI runs 60 seeds; a sweep runs more with the same bytes. The merge group's sweep starts past
  // the seeds :bun_test runs (`seedRuns`).
  /**
   * Each stated case, and each spare the carry may leave out, with a seed whose document needs it:
   * a control takes it away, and the carry's run then misses the trace further. :bun_test runs each
   * seed past its count (`seedRuns`).
   */
  const STATED: readonly (readonly [number, Without, BeforeTheAnswer?])[] = [
    [8, "b"],
    [483, "c"],
    [28, "seventh"],
    [66, "equal neighbour"],
    [649, "equal neighbour"],
    [864, "written again"],
    [118, "repeated letters"],
    [332, "fourth"],
    [62, "fifth"],
    [11, "sixth"],
    [1088, "retyped"],
    [332, "rewritten over"],
    [332, "seventh"],
    [14, "twelfth"],
    [135, "deleted run"],
    [96, "break in a run"],
    [586, "her copy's spare"],
    [1022, "an authored letter's spare", "nothing"],
    [1423, "an authored letter's spare"],
    [1166, "eighth"],
    [51, "restore limit"],
    [34, "two typists' stand-ins"],
    [1423, "later-frame order"],
    [1085, "run place"],
    [1227, "kept twin"],
    [829, "written beside"],
    [1192, "retyped beside"],
    [306, "formats rewritten"],
    [1008, "formats rewritten"],
    [86, "a rewritten-over letter's spare"],
    [496, "Carol's fourth case's spare"],
    [788, "break by item"],
    [100, "collected items"],
  ];
  /**
   * Seeds :bun_test runs past its count (`seedRuns`), with no case of their own: each holds its
   * letters as the trace gives only where the carry deletes by item and reads looks as each writer
   * wrote them, 254 the looks Bob's page wrote its own letters with before its format cleanup,
   * 1014 and 1431 the letter Bob typed again, which her copy's equal letter elsewhere (her paste of
   * his earlier one, or that earlier one) does not stand for, and 174 Alice's own letter, which her
   * move reaches Bob with in a reconnect: the answer in one frame needs the eighth case there, and
   * 1166, whose own delivery the page holds into one answer, is the seed that needs it.
   */
  const PINNED: readonly number[] = [520, 927, 254, 1014, 1431, 174];
  /** Who has Carol's edit before Alice's writes reach Bob; undefined where Carol makes none. */
  const CAROL = [undefined, "Alice", "Bob", "neither"] as const;
  const CAROL_EDITS = ["types over", "pastes over", "retypes"] as const;
  // The oracle compares what every page and the server show of the unit, letter by letter with
  // its marks (authorship included), inline nodes with their attributes, and the unit's and its
  // item's attributes, with the document the trace gives: Alice's text at her structural edit, by
  // place, with each character Bob or Carol deleted gone, every other kept, Carol's letters Alice
  // never saw anywhere between the copies of the characters around them in Carol's view, and a
  // letter Bob's Undo restored that Alice's copy lacks anywhere between those around it in his.
  // Two equal letters may stand for each other. A stated case lets a character be there or not:
  // a deleted character's copy stays under (b), as in the test above; the sixth, Carol typed it
  // again where she deleted it, unseen by Alice; the seventh, the copy kept an equal letter beside
  // its copy or beside its place, a visible neighbour when it was deleted; or the twelfth, Bob
  // deleted the visible character before it and undid that delete. Case (a) never applies: no
  // trace moves the clock or comes near the log's bounds. Carol's letter is lost under the fourth,
  // at or below the clock of a letter of hers equal to one in Alice's copy or typed into it in the
  // same merged frame; the fifth, equal to a letter Alice wrote or Bob wrote again; or the sixth,
  // typed again where she deleted it. A letter Bob's Undo restored is lost under the fifth, equal
  // to a letter in Alice's copy or one Carol typed. Alice's letter typed after her edit goes under
  // the eighth, where it came in one merged frame with that edit, equals a letter Bob deleted,
  // and its visible neighbours when she typed it were her copy of that letter and her copy of its
  // neighbour on the other side when Bob deleted it, or her copies of both those neighbours; then
  // exactly one of it and her copy of that letter stands, or at least one where that copy has a
  // stated case of its own, but where a letter of its look, her own, stands beside the place, both
  // stand. Every case is read from the trace.
  // A page may carry again a kept letter an editor rewrite wrote again, a break Bob inserted or
  // deleted or texts Carol merged across a break (c, v34's thirteenth case), once, in its look,
  // between those around it in that writer's view; Bob's page must carry each hard break he
  // inserted between those around it in his view, unless the fourth case lets it go (at or below
  // the clock of a letter of his equal to one in Alice's copy); and a page may carry again,
  // between those around it in its writer's view, a letter that writer wrote which Alice copied,
  // where her copy holds its look twice or more (repeated letters, v33's third case). Each letter's count, by look, must lie
  // within what that allows on every page and the server, the order must fit, and they converge.
  type Cases = Record<
    | "b"
    | "c"
    | "equal neighbour"
    | "written again"
    | "repeated letters"
    | "fourth"
    | "fifth"
    | "sixth"
    | "retyped"
    | "rewritten over"
    | "seventh"
    | "eighth"
    | "twelfth"
    | "deleted run"
    | "break in a run"
    | "restore limit"
    | "kept twin"
    | "written beside"
    | "retyped beside"
    | "formats rewritten"
    | "collected items",
    number
  >;
  const results: {
    readonly seed: number;
    readonly size: number;
    readonly cases: Cases;
    readonly rewrites: number;
    /** The stated case of each deleted character whose copy stayed, or "none". */
    readonly comebacks: readonly string[];
    readonly failures: readonly string[];
    /** "pass", or the class of a failing seed and whether only Bob and Alice write. */
    readonly verdict: string;
    readonly worse: readonly string[];
    /** The looks that differ from main's in the looks' family. */
    readonly family: number;
    /** The case of each letter a stated case let go or stand as a copy. */
    readonly stated: readonly string[];
  }[] = [];
  afterAll(() => {
    if (results.length === 0) return;
    const kindOf = (failure: string) => failure.slice(0, failure.indexOf(": "));
    const smallest = (seeds: readonly (typeof results)[number][]) =>
      [...seeds].sort((left, right) => left.size - right.size || left.seed - right.seed)[0].seed;
    const grouped = (keys: (result: (typeof results)[number]) => Iterable<string>) => {
      const groups = new Map<string, (typeof results)[number][]>();
      for (const result of results) {
        for (const key of new Set(keys(result)))
          groups.set(key, [...(groups.get(key) ?? []), result]);
      }
      return [...groups].map(
        ([key, seeds]) =>
          `${key} (${seeds.length}, smallest ${smallest(seeds)}): ${seeds.map(({ seed }) => seed).join(" ")}`
      );
    };
    const totals = Object.keys(results[0].cases).map((name) => {
      const sum = results.reduce((all, { cases }) => all + cases[name as keyof Cases], 0);
      return `${name} ${sum}`;
    });
    const rewrites = results.reduce((all, result) => all + result.rewrites, 0);
    const counts = results.flatMap(({ cases, rewrites: rewritten, seed }) => {
      const named = Object.entries(cases).filter(([, count]) => count > 0);
      if (rewritten > 0) named.push(["rewrites", rewritten]);
      return named.length === 0 ? [] : [`${seed}:${named.map((each) => each.join("=")).join("+")}`];
    });
    const failed = results.filter(({ failures }) => failures.length > 0).length;
    const failures = grouped(({ failures: each }) => each.map(kindOf));
    const comebacks = grouped(({ comebacks: each }) => each);
    const verdicts = grouped(({ verdict }) => (verdict === "pass" ? [] : [verdict]));
    const family = results.flatMap(({ family: looks, seed }) =>
      looks > 0 ? [`${seed}:${looks}`] : []
    );
    const stated = [...countsOf(results.flatMap(({ stated: each }) => each))].map(
      ([name, count]) => `${name || "unnamed"} ${count}`
    );
    const worse = grouped(({ worse: each }) => each.map(kindOf));
    console.log(
      `other writers' generated seeds: ${results.length} run, ${failed} failed; verdicts: ${verdicts.join("; ") || "none"}; looks in the looks' family: ${family.join(" ") || "none"}; letters stated, by case: ${stated.join(", ") || "none"}; findings: ${worse.join("; ") || "none"}; cases: ${totals.join(", ")}; rewrites ${rewrites}; failures: ${failures.join("; ") || "none"}; comebacks by case: ${comebacks.join("; ") || "none"}; counts: ${counts.join(" ")}`
    );
  });

  /**
   * Bob's edits: one to three deletes of one or two tokens or inserts of a hard break, and where
   * `undoes`, v33's twelfth case's two deletes or not, then an Undo of a last delete of letters.
   */
  function bobsEdits(pick: (n: number) => number, word: string, split: number, undoes: boolean) {
    const letters = [...word].map(() => true);
    if (split > 0) letters.splice(split, 0, false);
    const edits: BobEdit[] = [];
    let undoable = false;
    for (let count = 1 + pick(3); count > 0; count--) {
      if (letters.length > 0 && pick(3) < 2) {
        const at = pick(letters.length);
        const length = Math.min(pick(3) === 0 ? 2 : 1, letters.length - at);
        undoable = letters.splice(at, length).every(Boolean);
        edits.push({ at, kind: "delete", length });
      } else {
        const at = pick(letters.length + 1);
        letters.splice(at, 0, false);
        undoable = false;
        edits.push({ at, kind: "break" });
      }
    }
    if (!undoes) return edits;
    const pairs = letters.flatMap((letter, at) => (letter && letters[at - 1] ? [at] : []));
    if (pairs.length > 0 && pick(2) === 0) {
      const at = pairs[pick(pairs.length)];
      edits.push({ at, kind: "delete", length: 1 }, { at: at - 1, kind: "delete", length: 1 });
      undoable = true;
    }
    if (undoable) edits.push({ kind: "undo" });
    return edits;
  }

  /**
   * How a seed's trace is played: as this change writes it; as at main, with no page's structural
   * carry or promotion yield; or with Alice's structural edit left out, so nothing is replaced.
   */
  type Mode = "the carry" | "main" | "no structural edit";
  /**
   * What a control takes away from the document the trace gives, to show that a stated seed needs
   * it: a stated case, or a spare the carry may leave out, of a letter Alice's copy holds, an
   * authored letter of Bob's whose look her copy holds spare, a rewrite of Bob's over a delete of
   * Carol's, or a letter of Carol's the fourth case lets go; the thirteenth case's copy more where
   * two typists' pages each carried a stand-in; or, in the order, the look a later letter of
   * Alice's takes from a copy the carry deleted, or
   * the place of a carried letter inside a run of equal letters beside it; the authored-letter
   * allowance for the letters the carry left out, as for a drop through the `unlike` pool; for
   * the collected-items limit, the copy it aligns against as Bob's twin held it after the frame,
   * read as Alice's edit wrote it instead, and the breaks his page kept, read from his own edits
   * instead; in the record of Bob's view, the inline nodes each of his deletes took, read by
   * place instead of by item; or a new item a carry's write added off its run's place, named by
   * the item it stands for by place. Or what it takes from `judgeSeed`: the carry itself, so the
   * run judged is main's; the order and looks of the copy's items main keeps compared against
   * main, so that they compare against the run with no structural edit; the items the carry did
   * not place that main keeps, the letters Alice typed after her edit and those an editor wrote
   * again after a carried break among them, judged against main in the order and, for those
   * letters, the looks, so that only the copy's items untouched by a recorded edit are; the check
   * of every other item's place among the copy's letters; the recorded deletes, format changes and
   * moves of the typist or a third writer, or that writer's own typing, which keep a copy item's
   * order and looks against that run, or with them a letter an editor rewrite around Bob's break
   * wrote again or his Undo restored; the comeback's judging of a deleted letter's own order and
   * look against main; the record's stated places in the order, for Bob's carried breaks or for a
   * carried letter beside a run of equal letters, the place of a carried item beside letters a
   * rewrite wrote again or an Undo restored, or there of a letter the thirteenth case lets read
   * once more, the place of the fourth case's rest after its copy, the place of a carried run at a
   * gap's start, or the either-order exception, or in it the items the run's writer never saw; the
   * judging of a restored character read twice by item, or of the no-edit run's letter of the
   * typist's own break edit as his authored spare; a look the record gives a letter; a look in a
   * run of equal letters, or in a stretch equal to the stretch beside it, or there in main's read;
   * or one of the stated letter cases: a third writer's or the Undo's typed letter lost, an item
   * lost in the no-marker reading, the replacing writer's letter typed before an equal letter Bob
   * deleted lost under the collected-items limit, the second case's comeback, the late delete or
   * the thirteenth case; or, beside a third writer or the Undo, the bound of that family to items
   * the record shows that writer's or the Undo's edits touched, an order whose items main holds
   * stand in main's relative order, or the place of a carried character among the edits of that
   * writer or the Undo, or its need of such an edit beside it; or the comparison by content of the
   * letters in a run of equal letters, so that they compare by item, a run that only main's read
   * holds, or its count with the letters a stated case loses there.
   */
  type Without =
    | keyof Cases
    | "her copy's spare"
    | "an authored letter's spare"
    | "a rewritten-over letter's spare"
    | "Carol's fourth case's spare"
    | "two typists' stand-ins"
    | "later-frame order"
    | "run place"
    | "unlike pool"
    | "break by item"
    | "end by item"
    | "collected uncapped"
    | "collected cap only"
    | "collected pairing only"
    | "copy at her edit"
    | "breaks kept by his edits"
    | "names by swap"
    | "break by place only"
    | "nodes by place"
    | "the diff's new items by place"
    | "the carry"
    | "copy items against main"
    | "unplaced items against main"
    | "mixed pairs"
    | "edited copy items"
    | "typed copy items"
    | "rewritten letters as edits"
    | "rewritten stretches"
    | "stretches in the head's read"
    | "the fourth case's rest after its copy"
    | "a typist's break letter"
    | "the typed letter before a deleted one"
    | "a restored character read twice"
    | "looks in main"
    | "the thirteenth case's places"
    | "stated losses in a run"
    | "the comeback's order and look"
    | "the no-marker reading"
    | "looks by the record"
    | "stretch runs"
    | "a run at a gap's start"
    | "either order"
    | "either order by the record"
    | "the tie bound"
    | "the thirteenth case's copies"
    | "stated break places"
    | "stated letter places"
    | "looks in a run"
    | "the third-writer family"
    | "the third-writer bound"
    | "the third-writer order"
    | "the third writer's carried place"
    | "carried places beside any letter"
    | "runs in main"
    | "the second case's comeback"
    | "the late delete"
    | "equal letters by item"
    | "named findings";
  /**
   * A state an eighth-case pair can read as: as its case states (exactly one stands, or at least
   * one), both standing, or neither.
   */
  type PairState = "as stated" | "both" | "neither";
  const PAIR_STATES: readonly PairState[] = ["as stated", "both", "neither"];
  /** What a played trace read, and what the oracle made of it. */
  interface Played {
    readonly failures: readonly string[];
    /**
     * How far each surface misses the trace, by surface and look: the count short of the least or
     * over the most, 1 for an order or the attributes that differ, and the eighth-case pairs that
     * read otherwise than their case states, where the letters fit with each pair either way.
     */
    readonly misses: ReadonlyMap<string, number>;
    /** On each surface with a pair miss, the states each eighth-case pair may read as. */
    readonly pairStates: ReadonlyMap<string, readonly (readonly PairState[])[]>;
    readonly reads: ReadonlyMap<string, readonly Token[]>;
    readonly attributes: ReadonlyMap<string, string>;
    /** The surfaces whose letters fit the document the trace gives. */
    readonly fitting: ReadonlySet<string>;
    readonly aliceAttributes: string;
    /** Each surface's checked state of the item, and the one Alice's copy holds. */
    readonly checked: ReadonlyMap<string, string>;
    readonly aliceChecked: string;
    /** Each look's count the trace needs at least. */
    readonly least: ReadonlyMap<string, number>;
    /** Whether only Bob and Alice write, and Bob undoes nothing. */
    readonly twoWriters: boolean;
    /**
     * Each letter the carry left out as one Alice's copy holds a spare of, by its authorship,
     * that Alice's copy does not hold by item, the fourth case does not name, and no spare in her
     * copy covers as an authored letter of Bob's.
     */
    readonly spareFaults: readonly string[];
    /** Each letter back under the family of an equal neighbour whose delete the plan refused not. */
    readonly refusalFaults: readonly string[];
    /** Each such letter that the fit and its identity read differently as back or not. */
    readonly backDisagree: readonly string[];
    /**
     * The items `read` lacks of the letters Alice typed after her edit at the place of a letter
     * of her look Bob deleted that have a right origin on Bob's page: no eighth-case form lets
     * one go.
     */
    readonly laterLost: (read: readonly Token[]) => readonly string[];
    /**
     * In the run with nothing replaced, each seed letter its document and the checker read
     * differently as gone or kept.
     */
    readonly goneDisagree: readonly string[];
    /** Whether `read` is the document the trace gives, as `failures` judges each surface. */
    readonly fitsRead: (read: readonly Token[]) => boolean;
    /** What a read misses of the document the trace gives, keyed as `misses` keys a surface's. */
    readonly judge: (read: readonly Token[]) => {
      readonly misses: ReadonlyMap<string, number>;
      readonly pairStates: readonly (readonly PairState[])[] | undefined;
    };
    /**
     * Each letter or break the document the trace gives holds, by the name the record gives its
     * item: needed, or one a stated case lets stand or go, with that case.
     */
    readonly record: readonly {
      readonly name: string;
      readonly letter: string;
      /** The look the record gives it, the look its writer typed. */
      readonly look: string;
      readonly needed: boolean;
      readonly case?: string;
      /** Whether a carry writes it, at a place the record gives, rather than Alice's copy. */
      readonly carried: boolean;
      /** The eighth case's pair the letter is in, by index, and whether at least one stands. */
      readonly pair?: { readonly index: number; readonly atLeastOne: boolean };
    }[];
    /** The letters Bob or Carol deleted, by name. */
    readonly deletedNames: ReadonlySet<string>;
    /**
     * Each item a delete, a format change or a move of the typist or a third writer touched, by
     * name, with the kinds of those edits: Bob's and Carol's deletes, and Bob's deletes that his
     * Undo wrote again; the look Carol's edit wrote on an item it kept; a letter an edit of a
     * break, or Carol's merge, wrote again.
     */
    readonly edited: ReadonlyMap<string, readonly string[]>;
    /** The letters Alice typed that no typist's page showed when its writer typed. */
    readonly unseen: ReadonlySet<string>;
    /** The letters Alice typed after her structural edit. */
    readonly later: ReadonlySet<string>;
    /**
     * The typists whose page made its edits unseen, offline, and reconnected, where that
     * reconnect's answer, from a server that writes no marker, brought Alice's structural edit:
     * Bob in a reconnect, and Carol where neither had her edit first.
     */
    readonly unmarked: ReadonlySet<string>;
    /** The names each typist's page did not show when that typist typed: Bob's, and Carol's. */
    readonly unseenBy: ReadonlyMap<string, ReadonlySet<string>>;
    /**
     * The nearest names on each side of the item `name` in its writer's view, when that writer
     * typed it, that Alice's copy holds.
     */
    readonly around: (name: string) => {
      readonly left: string | undefined;
      readonly right: string | undefined;
    };
    /** The letters y-prosemirror's diff wrote away from their writer's caret, by place. */
    readonly movedByDiff: ReadonlySet<string>;
    /**
     * The writers the record gives `name`, each with the letter (none for a break) and the
     * authorship mark it gives that name there: its typist, and each page whose own edit wrote
     * it again.
     */
    readonly writersOf: (name: string) => readonly {
      readonly page: string;
      readonly letter: string | undefined;
      readonly mark: string | undefined;
    }[];
    /** Whether a transaction that replaced the item on Bob's page brought collected structs. */
    readonly collectedArrived: boolean;
    /** Whether Alice's writes reached Bob's page live, one frame each. */
    readonly separateFrames: boolean;
    /**
     * The items Carol deleted, reused or wrote again in her merge, and those Bob's Undo
     * restored, the third writer's and the Undo's recorded edits other than Carol's typing:
     * each with the letters typed by the edit behind each of its touches. A touch vouches for
     * none of its own edit's letters; the Undo's restore types none.
     */
    readonly thirdEdited: ReadonlyMap<string, readonly ReadonlySet<string>[]>;
    /**
     * Each letter Carol's edit typed, with the letters that edit typed: her typing vouches for
     * none of them.
     */
    readonly sameEdit: ReadonlyMap<string, ReadonlySet<string>>;
    /** The letters and breaks Bob deleted. */
    readonly typistDeleted: ReadonlySet<string>;
    /**
     * The letters and breaks Bob typed that Alice's view never held and that Carol deleted, where
     * her delete reached his page in a frame after the one that replaced his element.
     */
    readonly lateDeleted: ReadonlySet<string>;
    /**
     * The item a page's carry deleted and wrote again as `id`, and its look then, where only the
     * carry's rewrite record names `id`.
     */
    readonly rewriteOf: (
      id: string
    ) => { readonly from: string; readonly look: string } | undefined;
    /**
     * Each item of a read that a page's carry wrote for a letter of its own, where no other item
     * of the read stands for that letter, to the item it carries.
     */
    readonly carries: (read: readonly Token[]) => ReadonlyMap<string, string>;
    /**
     * Where a page's carry write named `id`, by the items its transaction added or by place
     * among them: the typist of that page, the item's letter and look right after the write, and
     * whether the item stands by place for one the text held there before the write.
     */
    readonly writtenFor: (id: string) =>
      | {
          readonly page: string;
          readonly letter: string | undefined;
          readonly look: string | undefined;
          readonly displaced: boolean;
        }
      | undefined;
    /**
     * The items of `read` that a page's carry wrote for its own writer's insert: a hard break Bob
     * inserted, the letter he typed again, or a letter Carol typed.
     */
    readonly ownInserts: (read: readonly Token[]) => ReadonlySet<string>;
    /**
     * The letter the item `id` stands for: the one a carry wrote it for, or her copy's or its
     * writer's own.
     */
    readonly nameOf: (id: string) => string | undefined;
    readonly cases: Cases;
    /** Each break Bob inserted that both the retyped case and the collected-items limit name. */
    readonly bothNamed: readonly string[];
    /** Each page's reports in a printing sweep, as `page kind`; none elsewhere. */
    readonly reports: readonly string[];
    /** The name the checker gives the item of each hard break Bob put in, in his order. */
    readonly breakNames: readonly string[];
    readonly comebacks: readonly string[];
    readonly rewrites: number;
    readonly size: number;
    readonly report: readonly string[];
  }

  /** A token of Alice's text in the document a trace gives: needed, allowed, or absent. */
  type Slot = {
    readonly look: string;
    readonly needed: boolean;
    readonly named?: keyof Cases;
    /**
     * The eighth case's pair this token is in, of which exactly one stands, or at least one
     * where the letter Bob deleted has a stated case of its own.
     */
    readonly pair?: {
      readonly index: number;
      readonly first: boolean;
      readonly atLeastOne: boolean;
    };
    /** The deleted run, or kept twins of one, this token is in, which stand whole or not at all. */
    readonly group?: { readonly index: number; readonly first: boolean };
    /** Other looks the order may read this token in; its count is read in `look` alone. */
    readonly also?: readonly string[];
  };
  /** A letter or break a carry may write in the document a trace gives, at a place it may stand. */
  type Carried = {
    readonly look: string;
    readonly needed: boolean;
    readonly lo: number;
    readonly hi: number;
    /** The case a carried letter takes where used, or a lost one where not. */
    readonly named?: keyof Cases;
    /** Where a break stands without the family of a break beside a run of equal letters. */
    readonly narrow?: { readonly lo: number; readonly hi: number };
    /** The source of the letter or break. */
    readonly name: string;
    /**
     * Its place in the run of letters a third writer typed at one place, unseen by Alice: the
     * run stands whole and in its own order, and never at a slot of `splits`, which stands
     * between two letters Alice typed at the same place unseen by that writer. The two were
     * typed concurrently at one place, so either may stand first.
     */
    readonly run?: { readonly at: number; readonly splits: ReadonlySet<number> };
    /**
     * Where it stands beside a run of letters equal to each other, the place that run spans,
     * which the carry's own item for it, of `items`, may take inside the run or at either end.
     */
    readonly inRun?: {
      readonly lo: number;
      readonly hi: number;
      readonly items: ReadonlySet<string>;
    };
  };

  /**
   * v34's family of a run's place: where a letter the page carries stands at `lo`..`hi` beside a
   * run of two or more adjacent letters equal to each other, which y-prosemirror's diff writes by
   * place, that place widened to the run's far end, never past it; undefined where no such run
   * stands on either side. `cells` holds each slot's letter, null for a token that is no letter
   * and undefined for a slot that stands nowhere.
   */
  function runPlace(
    cells: readonly (string | null | undefined)[],
    lo: number,
    hi: number
  ): { readonly lo: number; readonly hi: number } | undefined {
    const end = (start: number, step: 1 | -1): number | undefined => {
      let letter: string | undefined;
      let last = start;
      let count = 0;
      for (let k = start; k >= 0 && k < cells.length; k += step) {
        const cell = cells[k];
        if (cell === undefined) continue;
        if (cell === null || (letter !== undefined && cell !== letter)) break;
        letter = cell;
        last = k;
        count++;
      }
      return count < 2 ? undefined : last;
    };
    const from = end(lo - 1, -1) ?? lo;
    const to = (end(hi, 1) ?? hi - 1) + 1;
    return from === lo && to === hi ? undefined : { hi: to, lo: from };
  }

  /**
   * The fit and the judgement of the document a trace gives: `slots`, each token of Alice's text,
   * and `floating`, each letter a carry may write, with `pairs` eighth-case pairs among the slots.
   * Where `jointAsOrder`, pairs that each hold alone but not all at once read as an order miss,
   * as before they had a miss of their own; only a control reads them so.
   */
  function documentOf(
    slots: readonly (Slot | undefined)[],
    floating: readonly Carried[],
    pairs: number,
    jointAsOrder = false
  ) {
    // The fit holds the carried letters it used, and the eighth-case pairs and deleted runs that
    // stood, as bits of one number each.
    if (floating.length > 31 || pairs > 16) {
      throw new Error("more carried letters or pairs than the fit's state can hold");
    }
    // Whether `read` is that document: each slot in order, those not needed left out where
    // absent, one of each eighth-case pair, and each carried letter at a place it may stand,
    // every needed one there, a third writer's run whole and in its own order. It answers which
    // slots stood and which carried letters were there.
    const fits = (
      read: readonly Token[],
      narrow = false,
      // How the fit takes each eighth-case pair: as a state of it, or either way.
      ruleOf: (pair: number) => PairState | "either" = () => "as stated"
    ) => {
      /**
       * The token read, the slot, the carried letters used, the pairs whose first stood, and
       * where the fit is in a run of carried letters: not begun, open, or closed.
       */
      type State = readonly [number, number, number, number, number];
      const known = new Map<string, boolean>();
      const done = ([i, j, used]: State) =>
        i === read.length &&
        j === slots.length &&
        floating.every((each, k) => !each.needed || (used & (1 << k)) !== 0);
      const moves = ([i, j, used, paired, phase]: State) => {
        // Reading a token that is not of the run closes a run begun.
        const after = phase === 1 ? 2 : phase;
        const next: (readonly [State, boolean])[] = [];
        const slot = slots[j];
        const bit = slot?.pair === undefined ? 0 : 1 << slot.pair.index;
        const second = slot?.pair?.first === false;
        const firstStood = (paired & bit) !== 0;
        const rule = slot?.pair === undefined ? "as stated" : ruleOf(slot.pair.index);
        // A group's first letter decides for the rest: they stand with it or not at all.
        const runBit = slot?.group === undefined ? 0 : 1 << (16 + slot.group.index);
        const later = slot?.group?.first === false;
        const runStood = (paired & runBit) !== 0;
        if (
          j < slots.length &&
          slot?.needed !== true &&
          rule !== "both" &&
          !(rule === "as stated" && second && !firstStood) &&
          !(later && runStood)
        ) {
          next.push([[i, j + 1, used, paired, phase], false]);
        }
        if (
          slot !== undefined &&
          (slot.look === read[i]?.look || slot.also?.includes(read[i]?.look ?? "") === true) &&
          rule !== "neither" &&
          !(rule === "as stated" && second && firstStood && slot.pair?.atLeastOne !== true) &&
          !(later && !runStood)
        ) {
          const withPair = slot.pair?.first ? paired | bit : paired;
          next.push([
            [i + 1, j + 1, used, slot.group?.first ? withPair | runBit : withPair, after],
            true,
          ]);
        }
        for (const [k, each] of floating.entries()) {
          const { hi, lo } = narrow ? (each.narrow ?? each) : each;
          const inRun =
            each.inRun !== undefined &&
            j >= each.inRun.lo &&
            j <= each.inRun.hi &&
            each.inRun.items.has(read[i]?.id ?? "");
          if ((used & (1 << k)) !== 0 || ((j < lo || j > hi) && !inRun)) continue;
          if (each.look !== read[i]?.look) continue;
          if (each.run === undefined) {
            next.push([[i + 1, j, used | (1 << k), paired, after], false]);
            continue;
          }
          const { at, splits } = each.run;
          const behind = floating.some(
            (other, n) => (used & (1 << n)) !== 0 && (other.run?.at ?? -1) > at
          );
          if (phase === 2 || splits.has(j) || behind) continue;
          next.push([[i + 1, j, used | (1 << k), paired, 1], false]);
        }
        return next;
      };
      const go = (state: State): boolean => {
        const key = state.join(" ");
        const memo = known.get(key);
        if (memo !== undefined) return memo;
        const ok = done(state) || moves(state).some(([each]) => go(each));
        known.set(key, ok);
        return ok;
      };
      let state: State = [0, 0, 0, 0, 0];
      if (!go(state)) return undefined;
      const stood = new Set<number>();
      while (!done(state)) {
        const step = moves(state).find(([each]) => go(each));
        if (step === undefined) break;
        if (step[1]) stood.add(state[1]);
        state = step[0];
      }
      return { stood, used: state[2] };
    };
    // Each look's count, within what the document allows, then the document itself.
    const least = new Map<string, number>();
    const most = new Map<string, number>();
    for (const each of [...slots, ...floating]) {
      if (each === undefined) continue;
      most.set(each.look, (most.get(each.look) ?? 0) + 1);
      if (each.needed) least.set(each.look, (least.get(each.look) ?? 0) + 1);
    }
    // What `read` misses of that document: each look's count short of the least or over the
    // most; where the letters fit with each eighth-case pair taken either way but not as the
    // pairs' case states, the pairs, with the states each may read as, which stay as stated for
    // each where they hold one at a time but not all at once; and else the order.
    const judge = (read: readonly Token[]) => {
      const misses = new Map<string, number>();
      const counts = lookCounts(read);
      for (const look of new Set([...most.keys(), ...counts.keys()])) {
        const reads = counts.get(look) ?? 0;
        if (reads > (most.get(look) ?? 0)) {
          misses.set(`more ${look}`, reads - (most.get(look) ?? 0));
        } else if (reads < (least.get(look) ?? 0)) {
          misses.set(`less ${look}`, (least.get(look) ?? 0) - reads);
        }
      }
      const fit = fits(read) !== undefined;
      const states =
        fit || pairs === 0 || fits(read, false, () => "either") === undefined
          ? undefined
          : Array.from({ length: pairs }, (_, pair) =>
              PAIR_STATES.filter(
                (state) =>
                  fits(read, false, (each) => (each === pair ? state : "either")) !== undefined
              )
            );
      const off = states?.filter((each) => !each.includes("as stated")).length ?? 0;
      const pairStates = jointAsOrder && off === 0 ? undefined : states;
      if (pairStates !== undefined) misses.set("pair", Math.max(1, off));
      else if (!fit) misses.set("order", 1);
      return { counts, fit, misses, pairStates };
    };
    return { fits, judge, least, most };
  }

  /**
   * A trace a row writes out for a shape no seed draws: the unit's text, "\n" for its hard break,
   * which may end it, written by `author`; the relay, the delivery, the order and the pages'
   * clients; Bob's edits; where Carol types, her letters at an offset of her view, typed once Bob's
   * edits reached her, which reach him before Alice's writes; and Alice's edits before her Tab, each
   * a letter typed or deleted at an offset of her view, and her letters typed after it. Every
   * letter goes in unmarked, and nobody moves the item or undoes.
   */
  interface Trace {
    readonly unitText: string;
    readonly author: string;
    readonly relay: Relay;
    readonly via: Via;
    readonly order: Order;
    readonly clients: (typeof CLIENT_ORDERS)[number];
    readonly bob: readonly BobEdit[];
    readonly carol?: { readonly at: number; readonly text: string };
    readonly alice: {
      readonly before: readonly (
        | { readonly at: number; readonly types: string }
        | { readonly deletes: number }
      )[];
      readonly after: readonly { readonly at: number; readonly letter: string }[];
    };
  }
  /** What a play reads of its trace before its room opens, with the draws it goes on to make. */
  interface Drawn {
    readonly author: string;
    readonly bobLetter: { readonly at: number; readonly letter: string } | undefined;
    readonly carolSawBob: boolean;
    readonly carolSees: (typeof CAROL)[number];
    readonly clients: (typeof CLIENT_ORDERS)[number];
    readonly edits: readonly BobEdit[];
    readonly more: (n: number) => number;
    readonly moves: boolean;
    readonly order: Order;
    readonly pick: (n: number) => number;
    readonly pretyped: readonly { readonly at: number; readonly letter: string }[];
    readonly relay: Relay;
    /** How many letters of `ALPHABET` the seed's letters are drawn from. */
    readonly size: number;
    readonly undoes: boolean;
    readonly unitText: string;
    readonly via: Via;
  }
  /**
   * What a control adds to a play: with `dropT0`, the carry's record also holds a drop of the
   * letter Bob typed again through the `unlike` pool; with `dropBreaks`, the record holds no carry
   * write of a hard break Bob put in, as for a carry that dropped it; `answer` is how a reconnect's
   * state answer reaches the page, as ygo cuts it unless it says otherwise; `before` is what the
   * room sends before it, and `drops` whether the reconnect's socket first drops after the
   * answer's first part, both as the seed chooses unless the row says otherwise, and no drop where
   * it gives `before` alone; `marker`, where false, is a server process that writes no answer-start
   * marker; `via`, where given, is how Alice's writes reach Bob in place of the seed's way.
   */
  interface Controls {
    readonly dropT0?: boolean;
    readonly dropBreaks?: boolean;
    readonly answer?: Answer;
    readonly before?: BeforeTheAnswer;
    readonly drops?: boolean;
    readonly marker?: boolean;
    readonly via?: Via;
  }

  /** What seed `run` draws before its room opens. */
  function drawTrace(run: number): Drawn {
    const pick = seeded(run);
    const size = 2 + pick(4);
    const length = 3 + pick(4);
    const word = Array.from({ length }, () => ALPHABET[pick(size)]).join("");
    const split = pick(3) === 0 ? 1 + pick(length - 1) : 0;
    const unitText = split === 0 ? word : `${word.slice(0, split)}\n${word.slice(split)}`;
    const relay: Relay = pick(2) === 0 ? "sender" : "room";
    const via = VIAS[pick(VIAS.length)];
    const order = ORDERS[pick(ORDERS.length)];
    const moves = pick(2) === 0;
    const clients = CLIENT_ORDERS[pick(CLIENT_ORDERS.length)];
    const carolSees = CAROL[pick(CAROL.length)];
    const carolSawBob =
      carolSees === "Bob" && order === "the typing first" && via !== "a reconnect" && pick(2) === 0;
    const undoes = pick(3) === 0;
    // Drawn apart from `pick`, so each seed's other choices stay as they were: the replacing
    // writer's own letters, which carry her authorship as her later typing does, as the seed's
    // text, and letters she types that reach Bob before his edits, which can take them.
    const extra = seeded(run + 1_000_003);
    const author = extra(3) === 0 ? "human:alice" : SEED_AUTHOR;
    const pretyped = Array.from({ length: extra(3) === 0 ? 1 + extra(2) : 0 }, () => ({
      at: extra(length + 1),
      letter: ALPHABET[extra(size)],
    }));
    // The text Bob edits: the seed's, with her earlier letters where she typed them.
    const tokens = [...unitText];
    for (const { at, letter } of pretyped) tokens.splice(at, 0, letter);
    // Past the first 1,000 seeds, drawn apart from `pick` and `extra`: a letter Bob types that
    // every page has, which he may type again after his edits, unseen by Alice, and of which Alice
    // may paste a copy, its authorship kept, before her structural edit.
    const more = seeded(run + 2_000_003);
    const bobLetter =
      run > 1_000 && more(3) < 2
        ? { at: more(tokens.length + 1), letter: ALPHABET[more(size)] }
        : undefined;
    if (bobLetter !== undefined) tokens.splice(bobLetter.at, 0, bobLetter.letter);
    const edited = tokens.filter((token) => token !== "\n").join("");
    const edits = bobsEdits(pick, edited, Math.max(0, tokens.indexOf("\n")), undoes);
    return {
      author,
      bobLetter,
      carolSawBob,
      carolSees,
      clients,
      edits,
      more,
      moves,
      order,
      pick,
      pretyped,
      relay,
      size,
      undoes,
      unitText,
      via,
    };
  }

  /** `trace` as `drawTrace` gives a seed's: it draws nothing. */
  function writtenTrace(trace: Trace): Drawn {
    const draws = (): number => {
      throw new Error("a written trace draws nothing");
    };
    return {
      author: trace.author,
      bobLetter: undefined,
      carolSawBob: trace.carol !== undefined,
      carolSees: trace.carol === undefined ? undefined : "Bob",
      clients: trace.clients,
      edits: trace.bob,
      more: draws,
      moves: false,
      order: trace.order,
      pick: draws,
      pretyped: [],
      relay: trace.relay,
      size: 0,
      undoes: false,
      unitText: trace.unitText,
      via: trace.via,
    };
  }

  /**
   * Plays seed `run`, or a written trace, in `mode`, without `without` where a control takes a
   * reading away, with the test-only `controls`.
   */
  async function play(
    run: number | Trace,
    mode: Mode,
    without?: Without,
    {
      dropBreaks = false,
      dropT0 = false,
      answer,
      before,
      drops,
      marker = true,
      via: given,
    }: Controls = {}
  ): Promise<Played> {
    const trace = typeof run === "number" ? undefined : run;
    const {
      author,
      bobLetter,
      carolSawBob,
      carolSees,
      clients,
      edits,
      more,
      moves,
      order,
      pick,
      pretyped,
      relay,
      size,
      undoes,
      unitText,
      via: drawnVia,
    } = typeof run === "number" ? drawTrace(run) : writtenTrace(run);
    const via = given ?? drawnVia;
    const length = unitText.replace("\n", "").length;
    const split = Math.max(0, unitText.indexOf("\n"));
    const merged = via === "one merged frame";
    const seed = (() => {
      if (!unitText.endsWith("\n")) return listSeed(unitText);
      // Markdown reads a hard break at the end of a block as text, so the break goes into the
      // parsed seed.
      const text = unitText.slice(0, -1);
      const doc = parse(listSeed(text));
      let end = -1;
      doc.descendants((node, pos) => {
        if (node.isTextblock && node.textContent === text) end = pos + node.nodeSize - 1;
      });
      return EditorState.create({ doc }).tr.insert(end, schema.nodes.hardbreak.create()).doc;
    })();
    // A printing sweep records each page's reports, to tell which results came with which.
    const spies =
      process.env.STRUCTURAL_CARRY_PRINT_SHARED === "1"
        ? { alice: spyReporter(), bob: spyReporter(), carol: spyReporter() }
        : undefined;
    const options = {
      author,
      beforeTheAnswer:
        before ?? (typeof run === "number" ? beforeTheAnswerOf(run) : ("nothing" as const)),
      carol: carolSees !== undefined,
      dropsFirst: drops ?? (before === undefined && typeof run === "number" && dropsFirstOf(run)),
      clients,
      relay,
      ...(undoes ? { undo: "local" as const } : {}),
      ...(marker ? {} : { marker }),
      ...(spies === undefined
        ? {}
        : {
            reporters: {
              alice: spies.alice.reporter,
              bob: spies.bob.reporter,
              carol: spies.carol.reporter,
            },
          }),
    };
    // A reconnect brings Alice's writes collected, in its answer, where its server writes the
    // marker: the page holds what the room broadcasts before the answer, which the answer brings
    // too, and applies it after the answer, where it integrates nothing. Without the marker each
    // message reads alone.
    const answered = via === "a reconnect" && options.marker !== false;
    const steps = [
      `${JSON.stringify(unitText)}, the ${relay} relay, ${via}, ${order}, clients ${JSON.stringify(clients)}${author === SEED_AUTHOR ? "" : `, written by ${author}`}`,
    ];
    let played: Played | undefined;
    resetCarryWork();
    await withRoom(seed, options, async (room) => {
      const { alice, bob, carol } = room;
      const bobsClients = carryClients(bob);
      if (mode === "main") carryOff(room);
      const unitId = textblockId(bob.view.state.doc, unitText);
      // Where, in the seed every page has, a letter typed before the race stands that
      // y-prosemirror's diff wrote away from its caret, by place.
      const movedAt: number[] = [];
      const typesEarlier = (page: Page, at: number, letter: string, actor: string): void => {
        const was = liveTokens(page.doc, unitId);
        typesAs(page.view, unitId, at, letter, actor);
        for (const [k, each] of movedAt.entries()) if (each >= at) movedAt[k] = each + 1;
        if (diffMoved(was, liveTokens(page.doc, unitId), at, 0, 1)) movedAt.push(at);
      };
      for (const { at, letter } of pretyped) {
        typesEarlier(alice, at, letter, "human:alice");
        steps.push(`Alice types ${letter} at ${at}, and every page has it`);
      }
      if (pretyped.length > 0) {
        room.sync();
        await room.settle();
      }
      if (bobLetter !== undefined) {
        typesEarlier(bob, bobLetter.at, bobLetter.letter, "human:bob");
        // His later edits, his Undo among them, are steps of their own.
        bob.view.dispatch(closeHistory(bob.view.state.tr));
        steps.push(`Bob types ${bobLetter.letter} at ${bobLetter.at}, and every page has it`);
        room.sync();
        await room.settle();
      }
      const records = room.pages.map((page) => recordCarryRewrites(page.doc));
      const writes = room.pages.map((page) => recordCarryWrites(page.doc));
      // The items Carol's page's own carry deleted, by id.
      const carolCarryDeleted = new Set<string>();
      carol?.doc.on("afterTransaction", (transaction: Y.Transaction) => {
        const ranges: readonly ItemRange[] | undefined =
          transaction.meta.get(STRUCTURAL_CARRY_META);
        if (!transaction.local || ranges === undefined) return;
        for (const { id, length } of ranges) {
          for (let at = id.clock; at < id.clock + length; at++) {
            carolCarryDeleted.add(itemKey({ client: id.client, clock: at }));
          }
        }
      });
      // Whether a remote transaction that replaced the item on Bob's page, by deleting the element
      // that held the unit or writing the one that holds it now (a move's cut or its paste),
      // brought a struct its sender had collected, one that is not a Y.Item; just before the
      // first such transaction, his element's children, each with whether his page reads it only
      // as collected content, and its live letters and inline nodes, the unit the carry aligns;
      // and right after the first that wrote his twin, the copy the carry aligns it against.
      let collectedArrived = false;
      let replacedChildren: readonly { readonly id: string; readonly collected: boolean }[] = [];
      let replacedTokens: readonly Token[] = [];
      let twinCopy: readonly string[] | undefined;
      // The twin whose copy was read again where the carry read a series as one frame: after that,
      // the harness has written Bob's queued carry into it, which the copy must not count.
      let copiedTwin: string | undefined;
      // Each item a remote transaction deleted on Bob's page after the one that replaced the item.
      const deletedAfterCopy = new Set<string>();
      {
        let holding = elementById(bob.doc, unitId)._item?.id;
        let before: typeof replacedChildren = [];
        let beforeTokens: readonly Token[] = [];
        let replaced = false;
        bob.doc.on("beforeTransaction", (transaction: Y.Transaction) => {
          if (transaction.local || replaced || bob.series.continues(transaction)) return;
          const children: { id: string; collected: boolean }[] = [];
          for (
            let child = findElement(bob.doc, unitId)?._start ?? null;
            child;
            child = child.right
          ) {
            const collected = child.deleted && child.content instanceof Y.ContentDeleted;
            children.push({ collected, id: itemKey(child.id) });
          }
          before = children;
          beforeTokens =
            findElement(bob.doc, unitId) === undefined ? [] : liveTokens(bob.doc, unitId);
        });
        bob.doc.on("afterTransaction", (transaction: Y.Transaction) => {
          if (transaction.local) return;
          if (replaced) {
            for (const [client, deletes] of transaction.deleteSet.clients) {
              for (const { clock, len } of deletes) {
                for (let at = clock; at < clock + len; at++) {
                  deletedAfterCopy.add(itemKey({ client, clock: at }));
                }
              }
            }
          }
          // A later message of a reconnect's state answer that the carry reads with the series
          // reads with it here too, through the carry's own reader (`answerReading`).
          const reading = carryRead.answerReading(transaction, bob.series, bobsClients);
          const read = reading.whole ? reading.view : transaction;
          const wrote = ({ client, clock }: Y.ID) =>
            clock >= (read.beforeState.get(client) ?? 0) &&
            clock < (transaction.afterState.get(client) ?? 0);
          const now = findElement(bob.doc, unitId)?._item?.id;
          const replacing =
            (holding !== undefined && Y.isDeleted(read.deleteSet, holding)) ||
            (now !== undefined && wrote(now));
          if (now !== undefined) holding = now;
          if (!replacing) return;
          if (!replaced) {
            replacedChildren = before;
            replacedTokens = beforeTokens;
          }
          replaced = true;
          if (broughtCollected(read)) collectedArrived = true;
          const again = reading.whole && now !== undefined && copiedTwin !== itemKey(now);
          if (now !== undefined && wrote(now) && (twinCopy === undefined || again)) {
            twinCopy = copyAfter(bob.doc, unitId, read);
            if (reading.whole) copiedTwin = itemKey(now);
          }
        });
      }
      // Alice's copy's own format items with the letters each marks there, the name of each item
      // of her copy, and which of those format items reached Bob's page already collected, so his
      // page never read their key: her later typing in the same frame rewrote them.
      const copyFormats = new Map<string, readonly string[]>();
      const copyNames = new Map<string, string>();
      const collectedFormats = new Set<string>();
      const arrivedFormats = new Set<string>();
      bob.doc.on("afterTransaction", (transaction: Y.Transaction) => {
        if (transaction.local) return;
        for (const id of copyFormats.keys()) {
          if (arrivedFormats.has(id)) continue;
          const [client, clock] = id.split(":").map(Number);
          if (Y.getState(bob.doc.store, client) <= clock) continue;
          arrivedFormats.add(id);
          const struct = Y.getItem(bob.doc.store, Y.createID(client, clock)) as Y.Item | Y.GC;
          if (struct instanceof Y.GC || struct.content instanceof Y.ContentDeleted) {
            collectedFormats.add(id);
          }
        }
      });
      const sources = seedSources(bob.doc, unitId);
      const seed = liveTokens(bob.doc, unitId);
      // Each writer's view by position: the source of each token as that writer sees it.
      // y-prosemirror writes marks by place, so its diff can give a letter's marks to another
      // item of the same letter; what a writer sees follows the place, not the item.
      const seedView = seed.map(({ id }) => sources.get(id) ?? id);
      const looks = new Map(seed.map(({ id, look }) => [sources.get(id) ?? id, look]));
      const letters = new Map(
        seed.flatMap(({ id, letter }) =>
          letter === undefined ? [] : [[sources.get(id) ?? id, letter] as const]
        )
      );
      const letterOf = (source: string) => letters.get(source) ?? "";
      if (via === "a reconnect") room.disconnect(bob);
      const bobs = writeBobsEdits(bob.view, bob.doc, unitId, edits, split, sources);
      steps.push(`Bob ${edits.map(describeEdit).join(", ")}`);
      // The letters Alice or Carol typed by an edit that y-prosemirror's diff wrote away from its
      // caret, read from the typing page's own update (`diffMoved`).
      const movedLetters = new Set(movedAt.map((at) => seedView[at]));
      // The look each item of Bob's unit held right before the transaction that replaced it, as
      // the carry on his page reads it, by the source of the item: an item his hard break wrote
      // again stands for the one it replaced, as the log hands over to it. A reconnect's state
      // answer cut into messages is one such transaction, read from before its first message:
      // neither a later message nor a write of his page's while the copy is the unit's live
      // element takes the looks again.
      let bobsUnitLooks = new Map<string, string>();
      const bobsUnit = elementById(bob.doc, unitId);
      bob.doc.on("beforeTransaction", (transaction: Y.Transaction) => {
        if (bobsUnit._item?.deleted !== false || bob.series.continues(transaction)) return;
        if (elementById(bob.doc, unitId) !== bobsUnit) return;
        bobsUnitLooks = new Map(
          liveTokens(bob.doc, unitId).map(({ id, look }) => [sources.get(id) ?? id, look])
        );
      });
      // The look each item held right after the last update of Alice's that y-prosemirror's
      // diff wrote away from its caret, by id: the diff sets marks by place, so it can write
      // another look on an item than the one its place shows.
      const writtenLooks = new Map<string, string>();
      const writesLooks = (tokens: readonly Token[]): void => {
        for (const { id, look } of tokens) writtenLooks.set(id, look);
      };
      // The look of each item Bob's edits deleted, by id, as his document held it then.
      const deletedLooks = new Map([...bobs.deleted.values()].map(({ id, look }) => [id, look]));
      // Bob's text right after his edits, his inserted hard breaks among it.
      let bobsText = liveTokens(bob.doc, unitId);
      // Bob's view, edit by edit, and each letter he took, with the tokens beside it then.
      const bobView = [...seedView];
      const bobGone = new Map<
        string,
        { readonly edit: number; readonly before: string | null; readonly after: string | null }
      >();
      // Each hard break he deleted, with the tokens beside it then.
      const breakGone = new Map<
        string,
        { readonly before: string | null; readonly after: string | null }
      >();
      // His element's tokens by name, in his order, the ones he deleted kept.
      const members = [...seedView];
      let taken: { readonly at: number; readonly sources: readonly string[] } | undefined;
      const bobRestored = new Set<string>();
      // The name of each inline node of Bob's document, by item: the seed's break, a break he put
      // in, or a node an edit of his wrote again in the stead of a named one.
      const nodeNames = new Map<string, string>(
        [...sources].flatMap(([id, source]) => (source === "break" ? [[id, source] as const] : []))
      );
      for (const [index, edit] of edits.entries()) {
        if (edit.kind === "delete") {
          // What his page shows right after the edit: the letters his document deleted, which
          // y-prosemirror's diff can take from other places among equal letters than the ones his
          // offset named, and the inline nodes his document deleted, by item, as the diff can take
          // one of two equal nodes other than the one his offset named.
          for (const [fresh, old] of bobs.nodeRewriteOf) {
            const name = nodeNames.get(old);
            if (name !== undefined && !nodeNames.has(fresh)) nodeNames.set(fresh, name);
          }
          const named = bobView.slice(edit.at, edit.at + edit.length);
          const byItem = (bobs.nodesTook.get(index) ?? []).map((id) => nodeNames.get(id));
          const nodes =
            without === "nodes by place" || byItem.some((name) => name === undefined)
              ? named.filter((source) => !letters.has(source))
              : byItem.flatMap((name) => (name === undefined ? [] : [name]));
          const gone = new Set([...(bobs.took.get(index) ?? []), ...nodes]);
          const at = bobView.findIndex((source) => gone.has(source));
          const removed = bobView.filter((source) => gone.has(source));
          for (let k = bobView.length - 1; k >= 0; k--)
            if (gone.has(bobView[k])) bobView.splice(k, 1);
          for (const source of removed) {
            const [before, after] = [bobView[at - 1] ?? null, bobView[at] ?? null];
            if (letters.has(source)) bobGone.set(source, { after, before, edit: index });
            else breakGone.set(source, { after, before });
          }
          taken = { at, sources: removed };
        } else if (edit.kind === "break") {
          members.splice(
            edit.at === 0 ? 0 : members.indexOf(bobView[edit.at - 1]) + 1,
            0,
            `break ${index}`
          );
          bobView.splice(edit.at, 0, `break ${index}`);
          const id = bobs.inserted.get(index);
          if (id !== undefined) nodeNames.set(id, `break ${index}`);
        } else if (taken !== undefined) {
          bobView.splice(taken.at, 0, ...taken.sources);
          for (const source of taken.sources) {
            bobGone.delete(source);
            breakGone.delete(source);
            if (letters.has(source)) bobRestored.add(source);
          }
        }
      }
      expect(bobView.length).toBe(liveTokens(bob.doc, unitId).length);
      // Bob types his letter again, where no letter beside it equals it, so y-prosemirror's diff
      // puts it at his caret.
      const againAt = (() => {
        if (bobLetter === undefined || undoes || more(2) === 0) return undefined;
        const places = Array.from({ length: bobView.length + 1 }, (_, k) => k).filter(
          (k) =>
            letterOf(bobView[k - 1] ?? "") !== bobLetter.letter &&
            letterOf(bobView[k] ?? "") !== bobLetter.letter
        );
        return places.length === 0 ? undefined : places[more(places.length)];
      })();
      if (bobLetter !== undefined && againAt !== undefined) {
        const was = new Set(bobsText.map(({ id }) => id));
        typesAs(bob.view, unitId, againAt, bobLetter.letter, "human:bob");
        bobsText = liveTokens(bob.doc, unitId);
        const typed = bobsText[againAt];
        expect(was.has(typed.id)).toBe(false);
        sources.set(typed.id, "t0");
        members.splice(againAt === 0 ? 0 : members.indexOf(bobView[againAt - 1]) + 1, 0, "t0");
        bobView.splice(againAt, 0, "t0");
        letters.set("t0", bobLetter.letter);
        looks.set("t0", typed.look);
        steps.push(`Bob types ${bobLetter.letter} at ${againAt}`);
      }
      const keptByBob = new Set(bobView);
      // The item Bob's document deleted for each letter he took.
      const bobItems = new Map<string, { readonly id: string; readonly source: string }>();
      for (const [source] of bobGone) {
        const item = bobs.deleted.get(source);
        if (item !== undefined) bobItems.set(source, { id: item.id, source });
      }
      // The letters his keystrokes named, by place, where the draws of Alice's typing look: the
      // document is the same whichever of equal letters his diff took.
      const placeGone = new Map<
        string,
        { readonly before: string | null; readonly after: string | null }
      >();
      {
        const view = [...seedView];
        let named: { readonly at: number; readonly sources: readonly string[] } | undefined;
        for (const [index, edit] of edits.entries()) {
          if (edit.kind === "delete") {
            const removed = view.splice(edit.at, edit.length);
            for (const source of removed) {
              if (letters.has(source))
                placeGone.set(source, {
                  after: view[edit.at] ?? null,
                  before: view[edit.at - 1] ?? null,
                });
            }
            named = { at: edit.at, sources: removed };
          } else if (edit.kind === "break") {
            view.splice(edit.at, 0, `break ${index}`);
          } else if (named !== undefined) {
            view.splice(named.at, 0, ...named.sources);
            for (const source of named.sources) placeGone.delete(source);
          }
        }
      }
      const deleted = [...placeGone.keys()];
      const deletedLetters = [...new Set(deleted.map(letterOf))];
      const someLetter = () =>
        deletedLetters.length > 0 && pick(4) < 3
          ? deletedLetters[pick(deletedLetters.length)]
          : ALPHABET[pick(size)];
      const carolLetter = () => (pick(3) === 0 ? "QR"[pick(2)] : someLetter());
      const markOf = () => ([undefined, undefined, "strong", "emphasis"] as const)[pick(4)];

      const carolGone = new Set<string>();
      // Every item Carol's edit deleted, by id.
      const carolGoneIds = new Set<string>();
      // Each item Carol's edit wrote again, to the item it replaced, and the look it wrote.
      const carolRewriteOf = new Map<string, { readonly id: string; readonly look: string }>();
      // Carol's item of each letter she typed, by source.
      const carolItems = new Map<string, string>();
      // The letter Carol deleted and then typed again at its place, and the one she typed.
      let carolRetyped: readonly [string, string] | undefined;
      // The sources of Carol's view beside what she typed, nearest first.
      const carolAround = { after: [] as string[], before: [] as string[] };
      let carolView: string[] = [];
      let carolTyped = 0;
      // The letters y-prosemirror wrote again with new ids in Carol's edit, where it merged two
      // texts across a break she typed or pasted over, read from her page's own update.
      const carolRewritten = new Set<string>();
      // Carol's item of each letter her edit wrote again, by item.
      const carolRewriteIds = new Map<string, string>();
      // The letters whose items y-prosemirror's diff kept inside the range Carol's edit selected
      // and gave a look her edit wrote on her letters, read from her page's own update; for each
      // letter she typed, the letters that edit typed; and for each item her edit deleted, reused
      // or wrote again, the letters typed by each edit that did.
      const carolReused = new Set<string>();
      const carolSameEdit = new Map<string, ReadonlySet<string>>();
      const carolTouches = new Map<string, ReadonlySet<string>[]>();
      const touchedBy = (name: string, edit: ReadonlySet<string>) =>
        carolTouches.set(name, [...(carolTouches.get(name) ?? []), edit]);
      /**
       * Carol's edit as a seed draws it, in her text of `tokens`: at a neighbour of a letter Bob
       * deleted, beside it in her view or beside where it stood, she types the letter there
       * again, pastes over it or types over it.
       */
      const drawnCarolEdit = (tokens: readonly Token[]) => {
        let k: number;
        if (deleted.length === 0) k = pick(tokens.length);
        else {
          const source = deleted[pick(deleted.length)];
          const index = Number(source.slice(1));
          const at = carolView.indexOf(source);
          const next = carolView.findIndex(
            (each) => each.startsWith("o") && Number(each.slice(1)) > index
          );
          const place = at >= 0 ? at : next < 0 ? tokens.length : next;
          k = pick(2) === 0 ? place - 1 : at >= 0 ? at + 1 : place;
          k = Math.max(0, Math.min(tokens.length - 1, k));
        }
        const target = tokens[k];
        const picked = CAROL_EDITS[pick(CAROL_EDITS.length)];
        const kind = picked === "retypes" && target.letter === undefined ? "types over" : picked;
        const mark = markOf();
        if (kind === "retypes") return { k, kind, mark, span: 1, text: target.letter ?? "" };
        if (kind === "pastes over") {
          const span = Math.min(1 + pick(3), tokens.length - k);
          const among = tokens
            .slice(k, k + span)
            .flatMap(({ letter }) => (letter === undefined ? [] : [letter]));
          const kept = among.length > 0 ? among[pick(among.length)] : ALPHABET[pick(size)];
          return { k, kind, mark, span, text: `${carolLetter()}${kept}${carolLetter()}` };
        }
        const span = Math.min(1 + pick(2), tokens.length - k);
        return {
          k,
          kind,
          mark,
          span,
          text: Array.from({ length: 1 + pick(2) }, carolLetter).join(""),
        };
      };
      const carolEdits = (page: Page): void => {
        const { view } = page;
        carolView = [...(carolSawBob ? bobView : seedView)];
        const tokens = liveTokens(page.doc, unitId);
        expect(tokens.length).toBe(carolView.length);
        if (tokens.length === 0) return;
        // A trace's letters, which she types at her caret, or her edit as the seed draws it.
        const { k, kind, mark, span, text } =
          trace?.carol === undefined
            ? drawnCarolEdit(tokens)
            : {
                k: trace.carol.at,
                kind: "types" as const,
                mark: undefined,
                span: 0,
                text: trace.carol.text,
              };
        const { state } = view;
        if (kind === "retypes") {
          deletesAt(view, unitId, k);
          typesAs(view, unitId, k, text, "human:carol", mark);
        } else if (kind === "pastes over") {
          const marks = [
            state.schema.marks.proofAuthored.create({ by: "human:carol" }),
            ...(mark === undefined ? [] : [state.schema.marks[mark].create()]),
          ];
          const from = positionIn(state.doc, unitId, k);
          const to = positionIn(state.doc, unitId, k + span);
          view.dispatch(
            state.tr
              .replaceWith(from, to, state.schema.text(text, marks))
              .setMeta("uiEvent", "paste")
          );
        } else {
          const from = positionIn(state.doc, unitId, k);
          const to = positionIn(state.doc, unitId, k + span);
          view.dispatch(state.tr.setSelection(TextSelection.create(state.doc, from, to)));
          const before = getCurrentActor();
          setCurrentActor("human:carol");
          try {
            if (mark !== undefined) {
              view.dispatch(view.state.tr.addStoredMark(view.state.schema.marks[mark].create()));
            }
            typeText(view, text);
          } finally {
            setCurrentActor(before);
          }
        }
        const typedSources = [...text].map(() => `c${carolTyped++}`);
        const edit = new Set(typedSources);
        const viewBefore = [...carolView];
        const after = liveTokens(page.doc, unitId);
        if (diffMoved(tokens, after, k, span, text.length)) {
          for (const source of typedSources) movedLetters.add(source);
        }
        // Her view right after the edit, by item, read from her own update: each item that was
        // there keeps its name; the longest run of the first new letters whose letters are among
        // those she typed holds her letters, each named by an equal one, since y-prosemirror's diff
        // can leave a letter of hers on an item that was there and write a new item for an equal
        // letter past her offset; and each new letter after that run is one the edit wrote again,
        // where a break it took merged two texts, which pairs with the last gone letter equal to
        // it, from the end, as Bob's rewrites do, and takes its name. A new letter neither names is
        // an error.
        const nameOf = new Map(tokens.map(({ id }, at) => [id, viewBefore[at]]));
        const was = new Set(tokens.map(({ id }) => id));
        const now = new Set(after.map(({ id }) => id));
        const gone = tokens.filter(({ id, letter }) => letter !== undefined && !now.has(id));
        const fresh = after.filter(({ id, letter }) => letter !== undefined && !was.has(id));
        const typedIn = (count: number): string[] | undefined => {
          const left = [...text];
          const names: string[] = [];
          for (const token of fresh.slice(0, count)) {
            const j = left.indexOf(token.letter ?? "");
            if (j < 0) return undefined;
            left[j] = "";
            names.push(typedSources[j]);
          }
          return names;
        };
        const writtenIn = (count: number): Token[] | undefined => {
          const pairs: Token[] = [];
          let paired = gone.length - 1;
          for (const token of fresh.slice(count).reverse()) {
            while (paired >= 0 && gone[paired].letter !== token.letter) paired--;
            if (paired < 0) return undefined;
            pairs.unshift(gone[paired--]);
          }
          return pairs;
        };
        let split = fresh.length;
        while (split >= 0 && (typedIn(split) === undefined || writtenIn(split) === undefined))
          split--;
        const typedNames = typedIn(split);
        const writtenPairs = writtenIn(split);
        if (typedNames === undefined || writtenPairs === undefined) {
          throw new Error(`Carol's edit wrote letters neither her text nor a gone letter holds`);
        }
        const named = new Map(typedNames.map((name, at) => [fresh[at].id, name]));
        for (const [at, old] of writtenPairs.entries()) {
          const token = fresh[split + at];
          const source = nameOf.get(old.id) ?? old.id;
          named.set(token.id, source);
          carolRewritten.add(source);
          touchedBy(source, edit);
          carolRewriteIds.set(token.id, source);
          carolRewriteOf.set(token.id, { id: old.id, look: token.look });
        }
        carolView = after.map(({ id }) => nameOf.get(id) ?? named.get(id) ?? id);
        const removed = viewBefore.filter((name) => !carolView.includes(name));
        for (const { id } of tokens)
          if (!after.some((token) => token.id === id)) carolGoneIds.add(id);
        for (const [j, source] of typedSources.entries()) {
          letters.set(source, text[j]);
          const at = carolView.indexOf(source);
          if (at < 0) continue;
          looks.set(source, after[at].look);
          carolItems.set(source, after[at].id);
        }
        for (const source of typedSources) carolSameEdit.set(source, edit);
        for (const source of removed) {
          if (!letters.has(source)) continue;
          carolGone.add(source);
          touchedBy(source, edit);
        }
        const herLooks = new Set(
          typedSources.flatMap((source) => {
            const at = carolView.indexOf(source);
            return at < 0 ? [] : [after[at].look];
          })
        );
        for (const { id } of tokens.slice(k, k + span)) {
          const kept = after.find((token) => token.id === id);
          if (kept !== undefined && herLooks.has(kept.look)) {
            const name = nameOf.get(id) ?? id;
            carolReused.add(name);
            touchedBy(name, edit);
          }
        }
        if (kind === "retypes") carolRetyped = [removed[0], typedSources[0]];
        carolAround.before = carolView.slice(0, k).reverse();
        carolAround.after = carolView.slice(k + typedSources.length);
        const sawBob = carolSawBob ? ", who has Bob's edits" : "";
        const marked = mark === undefined ? "" : ` (${mark})`;
        steps.push(`Carol, seen by ${carolSees}${sawBob}, ${kind} at ${k}: ${text}${marked}`);
      };

      // Alice's view, from her first edit to her last.
      const aliceModel: string[] = [];
      // The item at each place of Alice's view right before her structural edit, and her copy's
      // item for each right after it.
      let aliceItems: Token[] = [];
      let aliceCopies: Token[] = [];
      const typedAfter: AlicesLetter[] = [];
      // The letters Alice typed before her structural edit.
      const typedBefore = new Set<string>();
      let aliceTyped = 0;
      // The name of each letter Alice typed or pasted, by the item her edit wrote for it.
      const aliceOf = new Map<string, string>();
      // The letters a trace's Alice deleted before her structural edit, and their items.
      const aliceGone = new Set<string>();
      const aliceGoneIds = new Set<string>();
      const aliceTypesAt = (
        offset: number,
        letter: string,
        afterward: boolean,
        mark: "strong" | "emphasis" | undefined
      ): void => {
        const was = liveTokens(alice.doc, unitId);
        typesAs(alice.view, unitId, offset, letter, "human:alice", mark);
        const source = `a${aliceTyped++}`;
        aliceModel.splice(offset, 0, source);
        const tokens = liveTokens(alice.doc, unitId);
        if (diffMoved(was, tokens, offset, 0, 1)) {
          movedLetters.add(source);
          writesLooks(tokens);
        }
        expect(tokens.length).toBe(aliceModel.length);
        const wasIds = new Set(was.map(({ id }) => id));
        const written = tokens.find(({ id }) => !wasIds.has(id));
        if (written !== undefined) aliceOf.set(written.id, source);
        letters.set(source, letter);
        looks.set(source, tokens[offset].look);
        const marked = mark === undefined ? "" : ` (${mark})`;
        steps.push(`Alice types ${letter}${marked} at ${offset}${afterward ? ", after it" : ""}`);
        if (!afterward) {
          typedBefore.add(source);
          return;
        }
        const [before, after] = [aliceModel[offset - 1] ?? null, aliceModel[offset + 1] ?? null];
        const atEnd = after === null || !letters.has(after);
        typedAfter.push({ after, atEnd, before, letter, source });
      };
      const aliceDeletesAt = (offset: number): void => {
        const was = liveTokens(alice.doc, unitId);
        deletesAt(alice.view, unitId, offset);
        const now = new Set(liveTokens(alice.doc, unitId).map(({ id }) => id));
        for (const { id } of was) if (!now.has(id)) aliceGoneIds.add(id);
        const [source] = aliceModel.splice(offset, 1);
        expect(now.size).toBe(aliceModel.length);
        aliceGone.add(source);
        steps.push(`Alice deletes ${letterOf(source)} at ${offset}`);
      };
      // Alice copies the letter Bob typed that every page has and pastes it, its marks and so its
      // authorship kept, as the editor's paste keeps them.
      const alicePastesBobs = (): void => {
        const bobs = aliceModel.findIndex((source) => looks.get(source)?.includes("human:bob"));
        if (bobs < 0) return;
        const { doc, schema } = alice.view.state;
        const marks = doc.nodeAt(positionIn(doc, unitId, bobs))?.marks ?? [];
        const offset = more(aliceModel.length + 1);
        const was = liveTokens(alice.doc, unitId);
        alice.view.dispatch(
          alice.view.state.tr
            .insert(positionIn(doc, unitId, offset), schema.text(letterOf(aliceModel[bobs]), marks))
            .setMeta("uiEvent", "paste")
        );
        const source = `a${aliceTyped++}`;
        aliceModel.splice(offset, 0, source);
        const tokens = liveTokens(alice.doc, unitId);
        if (diffMoved(was, tokens, offset, 0, 1)) {
          movedLetters.add(source);
          writesLooks(tokens);
        }
        expect(tokens.length).toBe(aliceModel.length);
        const wasIds = new Set(was.map(({ id }) => id));
        const written = tokens.find(({ id }) => !wasIds.has(id));
        if (written !== undefined) aliceOf.set(written.id, source);
        letters.set(source, letterOf(aliceModel[bobs < offset ? bobs : bobs + 1]));
        looks.set(source, tokens[offset].look);
        steps.push(`Alice pastes Bob's ${letters.get(source)} at ${offset}`);
      };
      // Alice types beside a letter Bob deleted, mostly that letter: at its place, or beside
      // another letter equal to one of its neighbours then; or anything anywhere.
      const typesNear = (afterward: boolean): void => {
        if (deleted.length === 0 || pick(3) === 0) {
          aliceTypesAt(pick(aliceModel.length + 1), someLetter(), afterward, markOf());
          return;
        }
        const source = deleted[pick(deleted.length)];
        const { after, before } = placeGone.get(source) ?? { after: null, before: null };
        const at = aliceModel.indexOf(source);
        const near = [before, after].flatMap((each) =>
          each === null || !letters.has(each) ? [] : [each]
        );
        const equal = aliceModel.flatMap((each, k) =>
          letters.has(each) &&
          !near.includes(each) &&
          near.some((neighbour) => letterOf(neighbour) === letterOf(each))
            ? [k]
            : []
        );
        const offset =
          pick(2) === 0 || equal.length === 0
            ? at < 0
              ? pick(aliceModel.length + 1)
              : at + pick(2)
            : equal[pick(equal.length)] + pick(2);
        aliceTypesAt(offset, pick(4) < 3 ? letterOf(source) : someLetter(), afterward, markOf());
      };
      // Alice's edits before her structural edit and after it: a trace's as written, or drawn
      // beside the letters Bob deleted.
      const aliceWrites =
        trace === undefined
          ? {
              after: () => {
                for (let count = pick(3); count > 0; count--) typesNear(true);
              },
              before: () => {
                for (let count = pick(3); count > 0; count--) typesNear(false);
                if (bobLetter !== undefined && more(2) === 0) alicePastesBobs();
              },
            }
          : {
              after: () => {
                for (const { at, letter } of trace.alice.after) {
                  aliceTypesAt(at, letter, true, undefined);
                }
              },
              before: () => {
                for (const edit of trace.alice.before) {
                  if ("deletes" in edit) aliceDeletesAt(edit.deletes);
                  else aliceTypesAt(edit.at, edit.types, false, undefined);
                }
              },
            };
      const aliceEdits = (): void => {
        aliceModel.push(...(carolSees === "Alice" ? carolView : seedView));
        expect(aliceModel.length).toBe(liveTokens(alice.doc, unitId).length);
        aliceWrites.before();
        const stale = liveTokens(alice.doc, unitId).map(({ look }) => look);
        aliceItems = liveTokens(alice.doc, unitId);
        // Her copy's own format items, each with the letters of her copy whose mark for its key it
        // opens, or, for an item that ends a mark, closes.
        const recordFormats = (transaction: Y.Transaction) => {
          if (!transaction.local) return;
          const start = transaction.beforeState.get(alice.doc.clientID) ?? 0;
          for (const struct of alice.doc.store.clients.get(alice.doc.clientID) ?? []) {
            if (!(struct instanceof Y.Item) || struct.id.clock < start || struct.deleted) continue;
            if (!(struct.content instanceof Y.ContentFormat)) continue;
            const { key, value } = struct.content;
            const marked: string[] = [];
            const step = (item: Y.Item) => (value === null ? item.left : item.right);
            for (let next = step(struct); next !== null; next = step(next)) {
              if (next.deleted) continue;
              if (next.content instanceof Y.ContentFormat && next.content.key === key) break;
              if (!(next.content instanceof Y.ContentString)) continue;
              for (let at = 0; at < next.length; at++) {
                marked.push(itemKey({ client: next.id.client, clock: next.id.clock + at }));
              }
            }
            copyFormats.set(itemKey(struct.id), marked);
          }
        };
        if (mode !== "no structural edit") {
          alice.doc.on("afterTransaction", recordFormats);
          for (const write of moves ? aliceMovesUpInTwo() : [alicePresses("Tab")]) {
            write(room, unitId);
          }
          alice.doc.off("afterTransaction", recordFormats);
        }
        aliceCopies = liveTokens(alice.doc, unitId);
        expect(aliceCopies.map(({ look }) => look)).toEqual(stale);
        for (const [k, { id }] of aliceCopies.entries()) copyNames.set(id, aliceModel[k]);
        const left = mode === "no structural edit" ? ", left out" : "";
        steps.push(
          `${moves ? "Alice moves the item up as a cut and a paste" : "Alice Tabs"}${left}`
        );
        if (via === "a reconnect") return;
        aliceWrites.after();
      };

      if (carolSees === "Alice" && carol !== undefined) {
        carolEdits(carol);
        room.send(carol);
      }
      aliceEdits();
      const aliceView = liveTokens(alice.doc, unitId);
      const aliceAttributes = attributesOf(alice.doc, unitId);
      const aliceChecked = checkedOf(alice.doc, unitId);
      if (carolSees === "Bob" && carol !== undefined) {
        if (carolSawBob) room.send(bob);
        carolEdits(carol);
        room.send(carol);
      }
      if (carolSees === "neither" && carol !== undefined) {
        room.disconnect(carol);
        carolEdits(carol);
      }
      if (via === "a reconnect") {
        room.sync();
        room.reconnect(bob, answer);
      } else if (order === "the typing first") {
        room.send(bob);
        room.send(alice, merged);
      } else {
        room.send(alice, merged);
        room.send(bob);
      }
      await room.settle();
      if (carolSees === "neither" && carol !== undefined) {
        room.reconnect(carol, answer);
        await room.settle();
      }

      const cases: Cases = {
        b: 0,
        c: 0,
        "equal neighbour": 0,
        "written again": 0,
        "repeated letters": 0,
        fourth: 0,
        fifth: 0,
        sixth: 0,
        retyped: 0,
        "rewritten over": 0,
        seventh: 0,
        eighth: 0,
        twelfth: 0,
        "deleted run": 0,
        "break in a run": 0,
        "restore limit": 0,
        "kept twin": 0,
        "written beside": 0,
        "retyped beside": 0,
        "formats rewritten": 0,
        "collected items": 0,
      };
      const tally = (entries: Iterable<string>) => {
        const counts = new Map<string, number>();
        for (const each of entries) counts.set(each, (counts.get(each) ?? 0) + 1);
        return counts;
      };
      // Each name's items: the seed's, Bob's rewrites and restores, and Carol's rewrites and
      // letters. A name is gone only where every item of it is in some writer's delete set: a
      // writer's delete does not reach an item another writer wrote again for it.
      const itemsOf = new Map<string, Set<string>>();
      for (const [id, name] of [
        ...sources,
        ...carolRewriteIds,
        ...[...carolItems].map(([name, id]) => [id, name] as const),
      ]) {
        const ids = itemsOf.get(name) ?? new Set<string>();
        ids.add(id);
        itemsOf.set(name, ids);
      }
      const deletedIds = new Set([...bobs.goneIds, ...carolGoneIds, ...aliceGoneIds]);
      const allGone = (source: string) => {
        const ids = itemsOf.get(source);
        return ids === undefined || [...ids].every((id) => deletedIds.has(id));
      };
      const gone = (source: string) =>
        (bobGone.has(source) || carolGone.has(source) || aliceGone.has(source)) && allGone(source);
      // A letter Bob deleted whose every live item is one Carol's edit wrote again, from her own
      // update, for an item his delete took and his Undo did not restore: the merge keeps her
      // rewrite, which meant nothing about his delete, so the letter may stand or be gone, in its
      // place and in the look she wrote it with; one such letter for each item he took.
      const rootOf = (id: string): string => {
        let each = id;
        for (;;) {
          const next = carolRewriteOf.get(each)?.id ?? bobs.rewriteOf.get(each);
          if (next === undefined) return each;
          each = next;
        }
      };
      const tookRoots = new Set([...bobs.deleted.values()].map(({ id }) => rootOf(id)));
      const carolTookRoots = new Set([...carolGoneIds].map(rootOf));
      const usedRoots = new Set<string>();
      const rewrittenOver = (source: string): string | undefined => {
        if (allGone(source)) return undefined;
        const live = [...(itemsOf.get(source) ?? [])].filter((id) => !deletedIds.has(id));
        if (live.length !== 1) return undefined;
        const [id] = live;
        const root = rootOf(id);
        if (usedRoots.has(root)) return undefined;
        // Bob deleted it, and Carol's edit wrote it again; or Carol, who never saw his edits,
        // deleted it, and his edit wrote it again.
        const carols = carolRewriteOf.get(id);
        const bobsRewrite = bobs.rewriteOf.has(id);
        const look =
          bobGone.has(source) && carols !== undefined && tookRoots.has(root)
            ? carols.look
            : carolGone.has(source) && bobsRewrite && !carolSawBob && carolTookRoots.has(root)
              ? (bobs.rewriteLooks.get(id) ?? looks.get(source))
              : undefined;
        if (look !== undefined) usedRoots.add(root);
        return look;
      };
      const typedAfterOf = (source: string) => typedAfter.find((each) => each.source === source);
      // v33's seventh case: Alice's copy kept a letter equal to it beside its copy, or beside
      // its place, a visible neighbour (`around`) when its writer deleted it; that letter stays,
      // so the place tells the two apart nowhere.
      const besideEqual = (index: number, around: readonly (string | null)[]): boolean => {
        const { look } = aliceView[index];
        for (const step of [-1, 1]) {
          for (let k = index + step; aliceView[k]?.look === look; k += step) {
            const source = aliceModel[k];
            if (!gone(source) && typedAfterOf(source) === undefined) return true;
          }
        }
        return around.some(
          (each) =>
            each !== null && aliceModel.includes(each) && !gone(each) && looks.get(each) === look
        );
      };
      // v34's family of an equal neighbour, for Bob and Alice alone: a letter Bob deleted may come
      // back where a letter of its look stands beside its place, or between its place and the
      // nearest letter he kept on either side, among the letters he kept, Alice's letters that
      // reached him before her structural edit, and the letters of her own authorship in her
      // copy that no writer deleted, in Alice's order.
      const equalNeighbour = (source: string): boolean => {
        if (carolSees !== undefined || edits.some(({ kind }) => kind === "undo")) return false;
        const reached = (each: string) =>
          keptByBob.has(each) ||
          (via === "separate frames" && each.startsWith("a") && typedAfterOf(each) === undefined) ||
          (typedAfterOf(each) === undefined &&
            !gone(each) &&
            (looks.get(each) ?? "").includes('"by":"human:alice"'));
        const at = aliceModel.indexOf(source);
        const look = looks.get(source);
        // The run of letters equal to it in content around its place in Alice's copy: where it
        // holds a letter y-prosemirror's diff wrote away from its caret, items can stand at other
        // places and hold other looks than the places show, and the carry compares items, in each
        // of its two refusals. Its around rule: the look of the item Bob's document deleted for
        // it, as his document held it then, against the look of the nearest item on each side
        // that his unit held right before the transaction. Its window's count: the look Alice's
        // last such update wrote on that item, else the seed's at its place, against the looks
        // of its neighbours' places inside the run.
        const equal = (k: number) => letterOf(aliceModel[k] ?? "") === letterOf(source);
        let first = at;
        let last = at;
        while (equal(first - 1)) first--;
        while (equal(last + 1)) last++;
        const item = bobItems.get(source);
        const deletedLook =
          item !== undefined &&
          aliceModel.slice(first, last + 1).some((each) => movedLetters.has(each))
            ? deletedLooks.get(item.id)
            : undefined;
        const sourceAt = (k: number) => sources.get(aliceItems[k].id) ?? aliceItems[k].id;
        const stood =
          item === undefined ? -1 : aliceItems.findIndex((_, k) => sourceAt(k) === item.source);
        for (const step of [-1, 1]) {
          for (let k = stood + step; deletedLook !== undefined && stood >= 0; k += step) {
            if (aliceItems[k]?.letter !== letterOf(source)) break;
            const held = bobsUnitLooks.get(sourceAt(k));
            if (held === undefined) continue;
            if (held === deletedLook) return true;
            break;
          }
        }
        const written =
          deletedLook !== undefined && item !== undefined
            ? (writtenLooks.get(item.id) ?? looks.get(item.source))
            : undefined;
        for (const step of [-1, 1]) {
          for (let k = at + step; at >= 0 && k >= 0 && k < aliceModel.length; k += step) {
            const each = aliceModel[k];
            if (!reached(each)) continue;
            if (looks.get(each) === look) return true;
            if (written !== undefined && k >= first && k <= last && looks.get(each) === written)
              return true;
            if (keptByBob.has(each) && letters.has(each)) break;
          }
        }
        return false;
      };
      // v34's family of a letter written again, for Bob and Alice alone: a letter Bob deleted
      // after an edit of his that inserted or deleted a hard break wrote it again may come back
      // where, in Alice's view, she typed a letter beside it, or right after the run of letters
      // that edits of a break wrote again around it.
      const writtenAgain = (source: string): boolean => {
        if (carolSees !== undefined || edits.some(({ kind }) => kind === "undo")) return false;
        if (!bobs.breakWritten.has(source)) return false;
        const at = aliceModel.indexOf(source);
        const alices = (k: number) => aliceModel[k]?.startsWith("a") === true;
        if (at < 0) return false;
        if (alices(at - 1) || alices(at + 1)) return true;
        let end = at;
        while (bobs.breakWritten.has(aliceModel[end + 1] ?? "")) end++;
        return alices(end + 1);
      };
      // v34's case of her copy's formats rewritten: Alice's copy's own format items for a key reached
      // Bob's page already collected, her later typing in the same frame having written them again,
      // so his page cannot tell her rewrite from another writer's delete; a letter Bob deleted that
      // those items marked in her copy comes back, as at main.
      const rewrittenFormats = new Set(
        [...collectedFormats].flatMap((id) =>
          (copyFormats.get(id) ?? []).flatMap((copy) => {
            const name = copyNames.get(copy);
            return name === undefined ? [] : [name];
          })
        )
      );
      const alone = carolSees === undefined && !edits.some(({ kind }) => kind === "undo");
      // v34's family of a kept letter's earlier twin, for Bob and Alice alone: a letter Bob deleted
      // may come back, as at main, where a letter he kept beside it, not one an edit of his break
      // wrote again, has an earlier letter equal to it, in content and look, in Alice's copy, one
      // she wrote or her copy of a letter he deleted, and she wrote into the element before her
      // edit in a delivery that brings those letters collected (one merged frame through the room,
      // or a reconnect's answer): no copy is read by identity, the carry pairs the kept letter with the
      // earlier one, and the deleted letter's window holds no candidate or too many. A kept letter
      // his break edit wrote again is the log's pairing of rewrites, which this does not state.
      const keptTwin = (source: string): boolean => {
        const gone = bobGone.get(source);
        const collected = (relay === "room" && via === "one merged frame") || answered;
        const hers = (each: string) => each.startsWith("a") && typedAfterOf(each) === undefined;
        if (!alone || gone === undefined || !collected || !aliceModel.some(hers)) return false;
        return [gone.before, gone.after].some((kept) => {
          if (kept === null || !keptByBob.has(kept) || !letters.has(kept)) return false;
          if (bobs.breakWritten.has(kept)) return false;
          const at = aliceModel.indexOf(kept);
          return aliceModel
            .slice(0, Math.max(0, at))
            .some(
              (each) =>
                (hers(each) || bobGone.has(each)) &&
                letterOf(each) === letterOf(kept) &&
                looks.get(each) === looks.get(kept)
            );
        });
      };
      // v34's family of a break, widened, for Bob and Alice alone: a letter Bob deleted beside text
      // that an edit of his break wrote again may come back, as at main, where Alice, before her
      // edit, typed a letter after that text: after its last letter, or after the letter it
      // follows in his view, where the rewrite took it. On his page her letter stands across the
      // rewritten text, and the carry pairs across it. A letter she typed inside the text is not
      // stated here.
      const writtenBeside = (source: string): boolean => {
        const gone = bobGone.get(source);
        if (!alone || gone === undefined || bobs.breakWritten.has(source)) return false;
        return [gone.before, gone.after].some((neighbour) => {
          if (neighbour === null || !bobs.breakWritten.has(neighbour)) return false;
          const at = bobView.indexOf(neighbour);
          if (at < 0) return false;
          let first = at;
          while (bobs.breakWritten.has(bobView[first - 1] ?? "")) first--;
          let last = at;
          while (bobs.breakWritten.has(bobView[last + 1] ?? "")) last++;
          const after = new Set([bobView[last], bobView[first - 1]]);
          return [...typedBefore].some((typed) => {
            let k = aliceModel.indexOf(typed) - 1;
            while (k >= 0 && aliceModel[k].startsWith("a")) k--;
            return k >= 0 && after.has(aliceModel[k]);
          });
        });
      };
      // v34's retyped case, widened, for Bob and Alice alone: where Bob typed again, at its place, a
      // letter he deleted, equal to it in look, a letter he deleted beside it, between the same
      // letters he kept, may come back, as at main: his new letter takes the place of the deleted
      // one's copy, and the letters beside it lose theirs.
      const retypedBeside = (source: string): boolean => {
        const typedAt = bobView.indexOf("t0");
        if (!alone || !bobGone.has(source) || typedAt < 0) return false;
        const keptAround = (name: string) => {
          const at = seedView.indexOf(name);
          let before = at - 1;
          while (before >= 0 && !keptByBob.has(seedView[before])) before--;
          let after = at + 1;
          while (after < seedView.length && !keptByBob.has(seedView[after])) after++;
          return [seedView[before] ?? null, seedView[after] ?? null] as const;
        };
        const [before, after] = keptAround(source);
        const from = before === null ? -1 : bobView.indexOf(before);
        const to = after === null ? bobView.length : bobView.indexOf(after);
        return (
          typedAt > from &&
          typedAt < to &&
          [...bobGone.keys()].some((deleted) => {
            if (deleted === source || letterOf(deleted) !== letterOf("t0")) return false;
            if (looks.get(deleted) !== looks.get("t0")) return false;
            const around = keptAround(deleted);
            return around[0] === before && around[1] === after;
          })
        );
      };
      // The stated case that lets Alice's copy of a letter Bob or Carol deleted stay.
      const caseOf = (source: string, index: number): keyof Cases | undefined => {
        const item = bobItems.get(source);
        const bobsCase = !bobGone.has(source)
          ? undefined
          : item !== undefined && bobs.betweenBreaks.has(item.source)
            ? "b"
            : item !== undefined && bobs.restoredBefore.has(item.source)
              ? "twelfth"
              : besideEqual(index, [
                    bobGone.get(source)?.before ?? null,
                    bobGone.get(source)?.after ?? null,
                  ])
                ? "seventh"
                : equalNeighbour(source)
                  ? "equal neighbour"
                  : writtenAgain(source)
                    ? "written again"
                    : undefined;
        // v33's sixth case: Carol typed the letter again where she deleted it, unseen by Alice,
        // so the copy stands for the letter she typed.
        const carolsCase = !carolGone.has(source)
          ? undefined
          : carolSees !== "Alice" && carolRetyped?.[0] === source
            ? "sixth"
            : besideEqual(index, [carolAround.before[0] ?? null, carolAround.after[0] ?? null])
              ? "seventh"
              : undefined;
        if (bobGone.has(source) && bobsCase === undefined) return undefined;
        if (carolGone.has(source) && carolsCase === undefined) return undefined;
        return bobsCase ?? carolsCase;
      };
      // The comeback cases stated last: each names a letter Bob deleted only where no case before
      // it does, a deleted run included, and a control that takes an earlier case away judges the
      // seed without them, so a letter two cases name still shows which one the seed needs. A
      // control of a spare, a family, or the collected-items limit, which names only Bob's own
      // breaks, takes away its own reading alone.
      const later = new Set<Without>([
        "kept twin",
        "written beside",
        "retyped beside",
        "formats rewritten",
      ]);
      const laterCaseOf = (source: string): keyof Cases | undefined => {
        if (!bobGone.has(source) || carolGone.has(source)) return undefined;
        if (
          without !== undefined &&
          without in cases &&
          without !== "collected items" &&
          !later.has(without)
        )
          return undefined;
        return keptTwin(source)
          ? "kept twin"
          : writtenBeside(source)
            ? "written beside"
            : retypedBeside(source)
              ? "retyped beside"
              : rewrittenFormats.has(source)
                ? "formats rewritten"
                : undefined;
      };
      // The letter Bob deleted whose copy the page may keep under the eighth case, deleting
      // `typed` instead.
      const eighthOf = (typed: AlicesLetter): string | undefined => {
        if (!merged) return undefined;
        const found = [...bobGone].find(([source, { after, before }]) => {
          const item = bobItems.get(source);
          if (letterOf(source) !== typed.letter || item === undefined) return false;
          return (
            (typed.before === source && typed.after === after) ||
            (typed.after === source && typed.before === before) ||
            (typed.before === before && typed.after === after)
          );
        });
        return found?.[0];
      };

      const eighths = new Set<number>();
      const pairOf = new Map<number, Slot["pair"]>();
      // v34's exception to the eighth case: where a letter of the new character's look, the
      // replacer's own, stands beside the place, her copy of the letter Bob deleted among them,
      // the page deletes nothing; both stand, and the deleted one comes back, as at main.
      const bothStand = new Set<string>();
      const herItem = new Map([...aliceOf].map(([id, source]) => [source, id]));
      // Whether the item Alice's edit wrote for `source` has no right origin, read on Bob's page.
      const endless = (source: string): boolean => {
        const id = herItem.get(source);
        if (id === undefined) return false;
        const [client, clock] = id.split(":").map(Number);
        const item = Y.getItem(bob.doc.store, Y.createID(client, clock));
        return item instanceof Y.Item && item.rightOrigin === null;
      };
      // The items of her later letters that only the end exception would let go.
      const laterItems = new Set<string>();
      for (const [index, source] of aliceModel.entries()) {
        const typed = typedAfterOf(source);
        const partner = typed === undefined ? undefined : eighthOf(typed);
        if (partner === undefined) continue;
        // v34's end exception: a letter typed at the end of a text has no right origin, so Yjs can
        // merge it into her copy's item, and nothing tells the two apart. Where her copy holds the
        // letter Bob deleted, it comes back beside hers, as at main; where it lacks it, hers may go,
        // but only where her letter's own item has no right origin: y-prosemirror inserts a letter
        // at the end of an authored run before the copy's closing format item, which then is its
        // right origin, and the page never takes it for a copy.
        if (typed?.atEnd === true) {
          if (aliceModel.includes(partner)) bothStand.add(partner);
          else if (endless(source) || without === "end by item") eighths.add(index);
          else {
            const id = herItem.get(source);
            if (id !== undefined) laterItems.add(id);
          }
          continue;
        }
        const look = looks.get(source);
        const beside = [aliceModel[index - 1], aliceModel[index + 1], partner];
        if (beside.some((each) => each !== undefined && looks.get(each) === look)) {
          bothStand.add(partner);
          continue;
        }
        // Elsewhere than the end exception the page never takes her later letter for a copy of
        // the deleted one, so her letter's own item stays.
        if (!endless(source)) {
          const id = herItem.get(source);
          if (id !== undefined) laterItems.add(id);
          continue;
        }
        const other = aliceModel.indexOf(partner);
        // Her copy no longer holds the letter Bob deleted, so the typed one alone may go.
        if (other < 0) {
          eighths.add(index);
          continue;
        }
        // A letter Bob deleted that another typed letter pairs with already leaves this one needed.
        if (pairOf.has(other)) continue;
        eighths.add(index);
        const pair = pairOf.size / 2;
        const atLeastOne = caseOf(partner, other) !== undefined;
        pairOf.set(Math.min(index, other), { atLeastOne, first: true, index: pair });
        pairOf.set(Math.max(index, other), { atLeastOne, first: false, index: pair });
      }
      // v34's eighth case also takes a letter Alice typed before her structural edit at the place
      // of a letter of her look that Bob deleted, where her copy no longer holds that letter and
      // her letter reaches Bob with or after her structural edit, in one merged frame or on a
      // reconnect's answer: his page deletes it within the log entry's 60 s, which a trace never passes.
      // Her copy no longer holds the letter where an edit of Carol's over it, which Alice saw,
      // deleted its item, or where y-prosemirror's diff kept its item inside the range that edit
      // selected and wrote her look on it; no other look at its place counts. Where the item is
      // kept, the page finds the logged look on Alice's letter alone, deletes it and keeps that
      // item's copy, so exactly one of the two stands.
      const firstIn = (around: readonly string[]) => {
        for (const each of around) if (aliceModel.includes(each)) return aliceModel.indexOf(each);
        return undefined;
      };
      if (merged || answered) {
        for (const [index, source] of aliceModel.entries()) {
          if (!typedBefore.has(source)) continue;
          const taken = [...bobGone.keys()].find((deleted) => {
            const held = aliceModel.indexOf(deleted);
            if (held >= 0 && !(carolSees === "Alice" && carolReused.has(deleted))) return false;
            if (letterOf(deleted) !== letterOf(source)) return false;
            if (looks.get(deleted) !== looks.get(source)) return false;
            // Its place as his log holds it, between the nearest tokens of the seed he kept, read
            // in Alice's copy by the nearest tokens it holds.
            const stood = seedView.indexOf(deleted);
            expect(stood).toBeGreaterThanOrEqual(0);
            const after = seedView.slice(stood + 1).find((each) => keptByBob.has(each));
            const before = seedView
              .slice(0, stood)
              .reverse()
              .find((each) => keptByBob.has(each));
            const at =
              after !== undefined
                ? bobView.indexOf(after)
                : before !== undefined
                  ? bobView.indexOf(before) + 1
                  : 0;
            const lo = (firstIn(bobView.slice(0, at).reverse()) ?? -1) + 1;
            const hi = firstIn(bobView.slice(at)) ?? aliceModel.length;
            return lo <= index && index < hi;
          });
          if (taken === undefined) continue;
          eighths.add(index);
          const held = aliceModel.indexOf(taken);
          if (held < 0 || pairOf.has(index) || pairOf.has(held)) continue;
          const pair = pairOf.size / 2;
          const atLeastOne = caseOf(taken, held) !== undefined;
          pairOf.set(Math.min(index, held), { atLeastOne, first: true, index: pair });
          pairOf.set(Math.max(index, held), { atLeastOne, first: false, index: pair });
        }
      }
      // v34's family of a deleted run, for Bob and Alice alone: a run of letters Bob deleted next
      // to one another in the text he edited may come back whole, as at main, where a letter he
      // kept stands right beside the run there and equals a letter of the run in look. A letter
      // of the run that another case names keeps that case instead.
      const groupOf = new Map<number, NonNullable<Slot["group"]>>();
      if (carolSees === undefined && !edits.some(({ kind }) => kind === "undo")) {
        const takenAt = (k: number) => letters.has(seedView[k] ?? "") && bobGone.has(seedView[k]);
        let groups = 0;
        for (let at = 0; at < seedView.length; at++) {
          if (!takenAt(at)) continue;
          let end = at;
          while (takenAt(end + 1)) end++;
          const run = seedView.slice(at, end + 1);
          const runLooks = new Set(run.map((each) => looks.get(each)));
          const keptBeside = (k: number) =>
            keptByBob.has(seedView[k] ?? "") &&
            letters.has(seedView[k]) &&
            runLooks.has(looks.get(seedView[k]));
          if (keptBeside(at - 1) || keptBeside(end + 1)) {
            const members = run
              .map((source) => aliceModel.indexOf(source))
              .filter(
                (index) =>
                  index >= 0 &&
                  !pairOf.has(index) &&
                  !bothStand.has(aliceModel[index]) &&
                  caseOf(aliceModel[index], index) === undefined
              )
              .sort((a, b) => a - b);
            for (const [k, index] of members.entries()) {
              groupOf.set(index, { first: k === 0, index: groups });
            }
            if (members.length > 0) groups++;
            if (groups > 15) throw new Error("more deleted runs than the fit's state can hold");
          }
          at = end;
        }
      }
      // The stated case of a retyped letter: where Bob typed his letter again at the place of a
      // letter he deleted, between the tokens around it when he deleted it, and Alice's copy holds
      // the deleted one and not his, exactly one letter stands there, in the deleted one's look,
      // and the one he typed is not carried.
      const retyped =
        without === "retyped"
          ? undefined
          : (() => {
              const at = bobView.indexOf("t0");
              if (at < 0 || aliceModel.includes("t0")) return undefined;
              const [before, after] = [bobView[at - 1] ?? null, bobView[at + 1] ?? null];
              return [...bobGone].find(
                ([source, place]) =>
                  letterOf(source) === letterOf("t0") &&
                  aliceModel.includes(source) &&
                  place.before === before &&
                  place.after === after
              )?.[0];
            })();
      // The retyped case reaches a hard break: where Bob deleted the seed's break and then put one
      // at its place, between the tokens around it when he deleted it, and Alice's copy holds the
      // seed's, exactly one break stands there, the copy's, and his is not carried. Only where the
      // place is uncertain: where no in-order embedding of her copy into his element, by content,
      // puts her copy's break on his, she never had his, and it is carried.
      const contentOf = (name: string) => letters.get(name) ?? "\n";
      const within = (part: readonly string[], whole: readonly string[]) => {
        let j = 0;
        for (const name of part) {
          while (j < whole.length && contentOf(whole[j]) !== contentOf(name)) j++;
          if (j++ === whole.length) return false;
        }
        return true;
      };
      const copyIn = aliceModel.filter((name) => members.includes(name));
      const retypedBreaks = new Map<string, string>();
      for (const [at, source] of bobView.entries()) {
        if (without === "retyped" || !source.startsWith("break ")) continue;
        const [before, after] = [bobView[at - 1] ?? null, bobView[at + 1] ?? null];
        const seed = [...breakGone].find(
          ([gone, place]) =>
            aliceModel.includes(gone) && place.before === before && place.after === after
        )?.[0];
        if (seed === undefined) continue;
        const [k, m] = [copyIn.indexOf(seed), members.indexOf(source)];
        if (
          within(copyIn.slice(0, k), members.slice(0, m)) &&
          within(copyIn.slice(k + 1), members.slice(m + 1))
        ) {
          retypedBreaks.set(source, seed);
        }
      }
      const retypedSeeds = new Set(retypedBreaks.values());
      // v34's family of a kept letter's earlier twin brings the letters of one run Bob deleted next
      // to one another back whole, as at main: a group each, after the deleted runs'.
      const twinGroups = new Map<string, number>();
      let nextGroup = Math.max(-1, ...[...groupOf.values()].map(({ index }) => index)) + 1;
      const twinGroupOf = (source: string): NonNullable<Slot["group"]> => {
        let at = seedView.indexOf(source);
        while (at > 0 && letters.has(seedView[at - 1]) && bobGone.has(seedView[at - 1])) at--;
        const run = at < 0 ? source : String(at);
        const known = twinGroups.get(run);
        if (known !== undefined) return { first: false, index: known };
        if (nextGroup > 15) throw new Error("more deleted runs than the fit's state can hold");
        twinGroups.set(run, nextGroup);
        return { first: true, index: nextGroup++ };
      };
      const slots = aliceView.map(({ letter, look }, index): Slot | undefined => {
        const source = aliceModel[index];
        // The retyped letter and an eighth-case pair decide before a rewrite over a delete, which
        // would let the letter Bob typed again, or both letters of a pair, go.
        if (letter !== undefined && source === retyped) {
          return { look, named: "retyped", needed: true };
        }
        if (letter === undefined && retypedSeeds.has(source)) {
          return { look, named: "retyped", needed: true };
        }
        const pair = pairOf.get(index);
        if (pair !== undefined) {
          const named = eighths.has(index)
            ? "eighth"
            : pair.atLeastOne
              ? caseOf(source, index)
              : undefined;
          return { look, named, needed: false, pair };
        }
        const over = letter === undefined ? undefined : rewrittenOver(source);
        if (over !== undefined) return { look: over, named: "rewritten over", needed: false };
        // v34's limit of a restore: a letter Bob's Undo restored that Carol deleted without seeing
        // his delete or his Undo. His restore matches Alice's copy of the original letter, and
        // Carol's page's carry deletes that copy, by its item, as her deleted letter; neither page
        // holds the other's item when it plans, so the restored letter may be lost.
        if (
          letter !== undefined &&
          bobRestored.has(source) &&
          carolGone.has(source) &&
          !carolSawBob &&
          aliceCopies.some(({ id }) => copyNames.get(id) === source && carolCarryDeleted.has(id))
        )
          return { look, named: "restore limit", needed: false };
        if (letter === undefined || !gone(source)) {
          const eighth = eighths.has(index);
          return { look, named: eighth ? "eighth" : undefined, needed: !eighth };
        }
        if (bothStand.has(source)) return { look, named: "eighth", needed: false };
        const group = groupOf.get(index);
        if (group !== undefined) return { group, look, named: "deleted run", needed: false };
        const named = caseOf(source, index) ?? laterCaseOf(source);
        if (named === "kept twin")
          return { group: twinGroupOf(source), look, named, needed: false };
        return named === undefined ? undefined : { look, named, needed: false };
      });
      // What carries may write besides: each letter of Carol's Alice never saw, between the
      // tokens around it in Carol's view, unless a case lets it go; each letter Bob's Undo
      // restored that Alice's copy lacks, between the tokens around it in his view; v34's
      // thirteenth case (c), one more copy of a kept letter that an editor rewrite wrote again
      // (a break Bob inserted or deleted, or texts Carol merged by typing or pasting over a
      // break), in its own look, between the tokens around it in that writer's view; and each
      // hard break Bob inserted, between the tokens around it in his view.
      const anchor = (around: readonly string[], fallback: number) => {
        for (const source of around) {
          const index = aliceModel.indexOf(source);
          if (index >= 0) return index;
        }
        return fallback;
      };
      const between = (view: readonly string[], at: number) => ({
        hi: anchor(view.slice(at + 1), aliceModel.length),
        lo: anchor(view.slice(0, at).reverse(), -1) + 1,
      });
      const lo = anchor(carolAround.before, -1) + 1;
      const hi = anchor(carolAround.after, aliceModel.length);
      const unseen = carolSees === undefined || carolSees === "Alice" ? [] : [...carolItems];
      // The letters Carol typed at one place and the letters Alice typed or pasted there that
      // Carol did not see were typed concurrently, so either run may stand first, each whole:
      // Carol's never stands between two such letters of Alice's. A seed letter missing from her
      // view is one she saw Bob delete, not one typed beside hers.
      const carolSaw = carolSawBob ? bobView : seedView;
      const unseenByCarol = (index: number) =>
        aliceModel[index] !== undefined &&
        !seedView.includes(aliceModel[index]) &&
        !carolSaw.includes(aliceModel[index]);
      const carolSplits = new Set(
        Array.from({ length: Math.max(0, hi - lo - 1) }, (_, k) => lo + 1 + k).filter(
          (j) => unseenByCarol(j - 1) && unseenByCarol(j)
        )
      );
      const clockOf = (id: string) => Number(id.split(":")[1]);
      const copyLetters = new Set(
        aliceModel
          .filter((source) => letters.has(source))
          .filter((source) => merged || typedAfterOf(source) === undefined)
          .map(letterOf)
      );
      const bound = Math.max(
        -1,
        ...unseen
          .filter(([source]) => copyLetters.has(letterOf(source)))
          .map(([, id]) => clockOf(id))
      );
      const writtenLetters = new Set(
        [...aliceModel, ...bobs.rewritten, ...bobRestored]
          .filter((source) => letters.has(source))
          .map(letterOf)
      );
      const lostBy = (source: string, id: string): keyof Cases | undefined =>
        carolRetyped?.[1] === source
          ? "sixth"
          : clockOf(id) <= bound
            ? "fourth"
            : writtenLetters.has(letterOf(source))
              ? "fifth"
              : undefined;
      // The highest clock of a letter of Bob's own client equal to one in Alice's copy: the
      // alignment may pair her copy with it, so his items at or below it go under the fourth case.
      const bobClient = String(bob.doc.clientID);
      const bobBound = Math.max(
        -1,
        ...bobsText
          .filter(
            ({ id, letter }) =>
              letter !== undefined && id.split(":")[0] === bobClient && copyLetters.has(letter)
          )
          .map(({ id }) => clockOf(id))
      );
      // v33's third case: a letter a writer wrote that Alice copied, where her copy repeats it.
      const copyLooks = tally(
        aliceView.flatMap(({ look }, index) =>
          typedAfterOf(aliceModel[index]) === undefined ? [look] : []
        )
      );
      const repeated = (source: string) =>
        aliceModel.includes(source) && (copyLooks.get(looks.get(source) ?? "") ?? 0) >= 2;
      const typists = [
        ...[...bobRestored].map((source) => [source, bobView] as const),
        ...[...carolItems.keys()].map((source) => [source, aliceModel] as const),
      ];
      const twoWriters = carolSees === undefined && !edits.some(({ kind }) => kind === "undo");
      // v34's family of a break beside a run of equal letters, for Bob and Alice alone: Bob's break
      // may stand among the maximal run of letters equal in content next to its place in his view,
      // at the run's ends or between two of them, never past them.
      const breakPlaces = (at: number) => {
        const narrow = between(bobView, at);
        if (!twoWriters || without === "break in a run") return narrow;
        // One end of the place, moved over the letters equal to the break's neighbour on that
        // side, up to the end of that neighbour's run in his view.
        const widen = (end: number, step: -1 | 1): number => {
          const neighbour = bobView[at + step];
          if (neighbour === undefined || !letters.has(neighbour)) return end;
          const equal = (source: string | undefined) =>
            source !== undefined && letters.has(source) && letterOf(source) === letterOf(neighbour);
          let last = at + step;
          while (equal(bobView[last + step])) last += step;
          const bound = aliceModel.indexOf(bobView[last]);
          if (bound < 0) return end;
          let moved = end;
          for (
            let slot = step < 0 ? end - 1 : end;
            step < 0 ? slot >= bound : slot <= bound;
            slot += step
          ) {
            if (letterOf(aliceModel[slot] ?? "") !== letterOf(neighbour)) break;
            moved += step;
          }
          return moved;
        };
        return { hi: widen(narrow.hi, 1), lo: widen(narrow.lo, -1), narrow };
      };
      // A letter one writer deleted and another's rewrite wrote again stands once at most, in the
      // rewrite's look, at its copy's place or between the tokens around it in the rewriting
      // writer's view: a carried letter in place of its slot.
      const overCopies: {
        readonly hi: number;
        readonly lo: number;
        readonly look: string;
        readonly name: string;
      }[] = [];
      for (const [index, slot] of slots.entries()) {
        if (slot?.named !== "rewritten over") continue;
        const source = aliceModel[index];
        const [live] = [...(itemsOf.get(source) ?? [])].filter((id) => !deletedIds.has(id));
        const view = carolRewriteOf.has(live) ? carolView : bobView;
        const place = view.includes(source)
          ? between(view, view.indexOf(source))
          : { hi: index + 1, lo: index };
        overCopies.push({
          hi: Math.max(index + 1, place.hi),
          lo: Math.min(index, place.lo),
          look: slot.look,
          name: source,
        });
        slots[index] = undefined;
      }
      // Without its case, a kept letter is needed and a deleted one is gone.
      for (const [index, slot] of slots.entries()) {
        if (without === undefined || slot === undefined) continue;
        if (without === "eighth" && slot.pair !== undefined && slot.named !== "eighth") {
          slots[index] =
            slot.named === undefined
              ? undefined
              : { look: slot.look, named: slot.named, needed: false };
        } else if (slot.named === without) {
          slots[index] = gone(aliceModel[index]) ? undefined : { look: slot.look, needed: true };
        }
      }
      // v40's later-frame look swap, in the order as in the looks: y-prosemirror's diff writes a
      // letter Alice typed after her edit among equal letters by place, and the carry's planned
      // delete, written after her frame, takes the item that now wears her look. For Bob and Alice
      // alone, her letter may then read the look of a copy that delete removed, of a letter Bob
      // deleted in the same run of equal letters; each look's count stays as it is.
      if (twoWriters && without !== "later-frame order") {
        for (const [index, slot] of slots.entries()) {
          const letter = letterOf(aliceModel[index]);
          if (slot === undefined || letter === "" || typedAfterOf(aliceModel[index]) === undefined)
            continue;
          let lo = index;
          while (lo > 0 && letterOf(aliceModel[lo - 1]) === letter) lo--;
          let hi = index;
          while (hi + 1 < aliceModel.length && letterOf(aliceModel[hi + 1]) === letter) hi++;
          const run = aliceModel.slice(lo, hi + 1);
          const also = run.flatMap((source, k) =>
            slots[lo + k] === undefined && gone(source) ? [looks.get(source) ?? ""] : []
          );
          if (also.length > 0) slots[index] = { ...slot, also };
        }
      }
      const carolOf = new Map([...carolItems].map(([source, id]) => [id, source]));
      // The item of each token of Bob's text, and of a break he put in, its own item where his
      // text still holds it: y-prosemirror's diff can write his new break on either side of an
      // equal one, so its place may hold the seed's. The token at the place his break's item
      // holds takes the item his break's place held, so each token has one item, and each item one
      // token.
      const owned = bobsText.map(({ id }) => id);
      for (const [at, source] of bobView.entries()) {
        if (!source.startsWith("break ") || without === "break by item") continue;
        const k = owned.indexOf(bobs.inserted.get(Number(source.slice("break ".length))) ?? "");
        if (k >= 0 && k !== at) [owned[at], owned[k]] = [owned[k], owned[at]];
      }
      const ownItem = (at: number): string => owned[at];
      // The name of the letter or break whose item is `id`, by that item, never by its letter or
      // place.
      const bobNames = new Map(owned.map((id, at) => [id, bobView[at]]));
      if (without === "names by swap") {
        // The control: renamed place by place, a name can pass to two items.
        const placeOwn = (at: number): string => {
          const own = bobView[at].startsWith("break ")
            ? bobs.inserted.get(Number(bobView[at].slice("break ".length)))
            : undefined;
          return own !== undefined && bobsText.some(({ id }) => id === own) ? own : bobsText[at].id;
        };
        for (const [at, { id }] of bobsText.entries()) bobNames.set(id, bobView[at]);
        for (const at of bobView.keys()) {
          const own = placeOwn(at);
          if (own === bobsText[at].id) continue;
          bobNames.set(bobsText[at].id, bobNames.get(own) ?? bobView[at]);
          bobNames.set(own, bobView[at]);
        }
      }
      const itemName = (id: string): string | undefined =>
        sources.get(id) ??
        bobNames.get(id) ??
        carolOf.get(id) ??
        carolRewriteIds.get(id) ??
        aliceOf.get(id);
      const carriedFrom = new Map<string, string>();
      const placedFrom = new Map<string, string>();
      const displacedFrom = new Map<string, string>();
      // The write, counted in the order they were read, that placed or displaced each item.
      const placedAt = new Map<string, number>();
      let writeCount = 0;
      // The items a carry's write wrote again for letters it deleted, by its rewrite record.
      const rewritten = new Set(
        records.flatMap((record) => [
          ...record.pairs.values(),
          ...[...record.gaps.values()].map(({ next }) => next),
        ])
      );
      // Each item a write named, with the typist of the writing page, the item's letter and look
      // right after the write, and whether it stands by place for an item the write displaced.
      const writtenBy = new Map<
        string,
        {
          readonly page: string;
          readonly letter: string | undefined;
          readonly look: string | undefined;
          readonly displaced: boolean;
        }
      >();
      const authorshipIn = (look: string | undefined) =>
        look === undefined ? undefined : authorshipOf(look);
      // Each page's own items, by the record, in its typist's view, each with its name, its
      // letter (none for a break) and the mark the record gives it: the letters and breaks that
      // typist typed, and the items that typist's own edits wrote again.
      const ownOf = (page: Page) => {
        const own = (id: string, look: string | undefined) => {
          const name = itemName(id);
          if (name === undefined) return [];
          const letter = letters.get(name);
          return [
            { id, letter, mark: letter === undefined ? undefined : authorshipIn(look), name },
          ];
        };
        if (page === bob) {
          const looksNow = new Map(bobsText.map(({ id, look }) => [id, look]));
          return owned.flatMap((id) =>
            Number(id.split(":")[0]) === bob.doc.clientID ? own(id, looksNow.get(id)) : []
          );
        }
        if (page !== carol) return [];
        const rewrites = [...carolRewriteIds];
        return carolView.flatMap((name) => [
          ...(carolItems.has(name) ? own(carolItems.get(name) ?? "", looks.get(name)) : []),
          ...rewrites.flatMap(([id, each]) =>
            each === name ? own(id, carolRewriteOf.get(id)?.look) : []
          ),
        ]);
      };
      const owns = room.pages.map((page) => ({
        client: page.doc.clientID,
        items: ownOf(page),
        typist: `${page.name[0].toUpperCase()}${page.name.slice(1)}`,
      }));
      const lettersIn = (written: readonly TextLetter[]) =>
        written.map(({ letter }) => letter ?? "\n");
      // Each place `p` where the text `now` is the text `then` with `length` letters put in, and
      // the items put in there, where no other place puts in the same letters.
      const placesIn = (
        then: readonly TextLetter[],
        now: readonly TextLetter[],
        length: number
      ) => {
        const was = lettersIn(then).join("");
        const is = lettersIn(now);
        if (length === 0 || is.length !== then.length + length) return [];
        const fits = Array.from({ length: then.length + 1 }, (_, p) => p).filter(
          (p) =>
            is.slice(0, p).join("") === was.slice(0, p) &&
            is.slice(p + length).join("") === was.slice(p)
        );
        const put = (p: number) => is.slice(p, p + length).join("");
        return fits
          .filter((p) => fits.filter((q) => put(q) === put(p)).length === 1)
          .map((p) => ({ p, wanted: now.slice(p, p + length) }));
      };
      // Each item a page's carry wrote for an item of its own, to the item it carries, read from
      // the page's transactions that the carry marked and the items they added, never from the
      // carry's plans. A write's run is the page's first own items, after those the last write
      // took, that hold, in its typist's view, the letters the write added in their order, in
      // the marks it wrote them in, or else in any marks: one after another there, or else with
      // other items of its own between them, which the carry spared or left. Where the write's
      // new items hold the run's letters in another order, y-prosemirror's diff wrote the run
      // partly onto existing equal letters; then the run stands by place, at the one place where
      // the text after the write is the text before it with the run's letters put in, and that
      // place's items carry it (`placedFrom`). So it does where letter and look give that one
      // place to items other than the ones the write added: the diff set the marks by place. A
      // new item the write added off the run's place stands for the item the text held at its
      // place before the write (`displacedFrom`). A run that holds an inline node stands so in
      // the element holding its text, read letter by letter and node by node: the write of a
      // node writes the text it splits again as well.
      for (const [k, { client, items: own, typist }] of owns.entries()) {
        let next = 0;
        const ownRun = (
          wanted: readonly TextLetter[],
          gaps: boolean,
          marked: boolean
        ): string[] | undefined => {
          const fits = (at: number, each: TextLetter) =>
            own[at].letter === each.letter && (!marked || own[at].mark === authorshipIn(each.look));
          for (let from = next; from + wanted.length <= own.length; from++) {
            const run: string[] = [];
            for (let at = from; at < own.length && run.length < wanted.length; at++) {
              if (fits(at, wanted[run.length])) run.push(own[at].id);
              else if (!gaps || run.length === 0) break;
            }
            if (run.length === wanted.length) return run;
          }
          return undefined;
        };
        const ownAt = (id: string) => own.findIndex((each) => each.id === id);
        const named = new Set<string>();
        const take = (run: readonly string[]) => {
          for (const id of run) named.add(id);
          next = Math.max(...run.map(ownAt)) + 1;
        };
        // Where the writer's own items not yet named hold others equal to the one the record
        // names for an item the write added, in letter and mark, the carry's run list says which
        // of them that item stands for: a label among equals, which the record checks as any name.
        // A position `kept` holds an item the write did not add, which keeps the record's name.
        const listed = new Set(
          (carryWork.carried ?? [])
            .flat()
            .filter((id) => id.client === client)
            .map(itemKey)
        );
        const labelled = (run: readonly string[], kept: (j: number) => boolean = () => false) => {
          const out = [...run];
          for (const [j, id] of run.entries()) {
            const item = own.find((each) => each.id === id);
            if (item === undefined || listed.has(id) || kept(j)) continue;
            const free = own.filter((each) => !named.has(each.id) && !out.includes(each.id));
            const choice = free.find(
              (each) =>
                each.letter === item.letter && each.mark === item.mark && listed.has(each.id)
            );
            if (choice === undefined) continue;
            out[j] =
              without === "the tie bound"
                ? (free.find((each) => each.letter !== item.letter)?.id ?? choice.id)
                : choice.id;
          }
          return out;
        };
        for (const { added, after, afterUnit, before, beforeUnit } of writes[k]) {
          const written = new Map([...after, ...afterUnit].map((each) => [each.id, each]));
          const note = (id: string, displaced = false) =>
            writtenBy.set(id, {
              displaced,
              letter: written.get(id)?.letter,
              look: written.get(id)?.look,
              page: typist,
            });
          // The items `now` holds off the run's place at `p` that the text did not hold at that
          // place before the write, each with the item it stands for by place.
          const shiftedOf = (
            then: readonly TextLetter[],
            now: readonly TextLetter[],
            p: number,
            length: number
          ) =>
            now.flatMap(({ id }, q) => {
              if (q >= p && q < p + length) return [];
              const was = then[q < p ? q : q - length];
              return was === undefined || was.id === id || rewritten.has(id)
                ? []
                : [{ id, was: was.id }];
            });
          // Each new item the write added off the run's place stands for the item it displaced,
          // where the write moved no item it did not add.
          const byPlace = (shifted: ReturnType<typeof shiftedOf>) =>
            without !== "the diff's new items by place" &&
            shifted.every(({ id }) => added.some((each) => each.id === id));
          const placeRun = (
            run: readonly string[],
            now: readonly TextLetter[],
            p: number,
            shifted: ReturnType<typeof shiftedOf>
          ) => {
            take(run);
            writeCount++;
            for (const [j, id] of run.entries()) {
              placedFrom.set(now[p + j].id, id);
              placedAt.set(now[p + j].id, writeCount);
              note(now[p + j].id);
            }
            for (const { id, was } of shifted) {
              displacedFrom.set(id, was);
              placedAt.set(id, writeCount);
              note(id, true);
            }
          };
          // The one place, by letter and look, where the text after the write is the text before
          // it with the run, in the looks its writer typed, put in.
          const lookPlace = (run: readonly string[]) => {
            const wanted = run.map((id) => {
              const name = itemName(id);
              return name === undefined ? undefined : looks.get(name);
            });
            if (wanted.includes(undefined) || after.length !== before.length + run.length) {
              return undefined;
            }
            const places = Array.from({ length: before.length + 1 }, (_, p) => p).filter((p) =>
              [
                ...before.slice(0, p).map(({ look }) => look),
                ...wanted,
                ...before.slice(p).map(({ look }) => look),
              ].every((look, q) => look !== undefined && look === after[q].look)
            );
            return places.length === 1 ? places[0] : undefined;
          };
          // The runs this write can be, as the items it added in their order, or put in at one
          // place of the element's text or of its letters and nodes, earliest in the view first.
          const runsOf = (gaps: boolean, marked: boolean) =>
            [
              {
                at: undefined,
                unit: false,
                wanted: added.map(({ id, letter }) => ({
                  id,
                  letter,
                  look: written.get(id)?.look,
                })),
              },
              ...placesIn(before, after, added.length)
                .filter(({ wanted }) => wanted.every(({ letter }) => letter !== undefined))
                .map(({ p, wanted }) => ({ at: p, unit: false, wanted })),
              ...placesIn(beforeUnit, afterUnit, afterUnit.length - beforeUnit.length)
                .filter(({ wanted }) => wanted.some(({ letter }) => letter === undefined))
                .map(({ p, wanted }) => ({ at: p, unit: true, wanted })),
            ]
              .flatMap(({ at, unit, wanted }) => {
                const run = ownRun(wanted, gaps, marked);
                return run === undefined ? [] : [{ at, run, unit }];
              })
              .sort((x, y) => ownAt(x.run[0]) - ownAt(y.run[0]));
          const found =
            runsOf(false, true)[0] ??
            runsOf(true, true)[0] ??
            runsOf(false, false)[0] ??
            runsOf(true, false)[0];
          const run = found === undefined ? [] : labelled(found.run);
          // The run as it stands at `p` in `now`, labelled only on the items the write added.
          const placedRun = (now: readonly TextLetter[], p: number) =>
            found === undefined
              ? []
              : labelled(found.run, (j) => !added.some((each) => each.id === now[p + j]?.id));
          if (found !== undefined && found.at === undefined) {
            const p = without === "the diff's new items by place" ? undefined : lookPlace(run);
            const shifted = p === undefined ? [] : shiftedOf(before, after, p, run.length);
            if (
              p !== undefined &&
              run.some((_, j) => after[p + j].id !== added[j].id) &&
              byPlace(shifted)
            ) {
              placeRun(placedRun(after, p), after, p, shifted);
              continue;
            }
            take(run);
            for (const [j, { id }] of added.entries()) {
              carriedFrom.set(id, run[j]);
              note(id);
            }
            continue;
          }
          if (found?.at !== undefined) {
            if (found.unit) {
              placeRun(run, afterUnit, found.at, []);
            } else {
              const shifted = shiftedOf(before, after, found.at, run.length);
              placeRun(
                placedRun(after, found.at),
                after,
                found.at,
                byPlace(shifted) ? shifted : []
              );
            }
            continue;
          }
          // A run of one break whose write also wrote the text around it again, where that text
          // has more than one place for it, stands as the one inline break the write added.
          const lone = own.slice(next).find(({ letter }) => letter === undefined)?.id;
          const breaks = added.filter(
            ({ id, letter }) => letter === undefined && afterUnit.some((each) => each.id === id)
          );
          if (without === "break by place only" || lone === undefined || breaks.length !== 1) {
            continue;
          }
          const [label] = labelled([lone]);
          take([label]);
          placedFrom.set(breaks[0].id, label);
          note(breaks[0].id);
        }
      }
      // The items some page's carry wrote a stand-in for.
      const carriedItems = new Set([...carriedFrom.values(), ...placedFrom.values()]);
      if (dropBreaks) for (const id of bobs.inserted.values()) carriedItems.delete(id);
      // The pages whose carry wrote a stand-in for each letter, by the letter's name, from the
      // record of the items each carry wrote.
      const standIns = new Map<string, Set<string>>();
      for (const [id, source] of carriedFrom) {
        const name = itemName(source);
        if (name === undefined) continue;
        standIns.set(name, (standIns.get(name) ?? new Set()).add(id.split(":")[0]));
      }
      // v40's collected-items limit for the hard break Bob inserted at `at`: his page got no carry
      // write of it and her copy holds a break, and the transaction that replaced the item brought
      // collected content, or his own element held, beside his break, a child his page reads only
      // as collected content.
      const collectedBreak = (at: number): boolean => {
        const own = ownItem(at);
        const k = replacedChildren.findIndex(({ id }) => id === own);
        return (
          without !== "collected items" &&
          !carriedItems.has(own) &&
          aliceModel.some((name) => !letters.has(name)) &&
          (collectedArrived ||
            (k >= 0 &&
              (replacedChildren[k - 1]?.collected === true ||
                replacedChildren[k + 1]?.collected === true)))
        );
      };
      // Whether an optimal alignment of his element's live letters and nodes just before the
      // replacement against her copy, as his twin held it right after the frame that wrote it,
      // can pair his break at `at` with a copy break.
      const unitContent = replacedTokens.map(({ letter }) => letter ?? "\n");
      const copyContent =
        without === "copy at her edit"
          ? aliceCopies.map(({ letter }) => letter ?? "\n")
          : (twinCopy ?? []);
      const pairable = (at: number): boolean =>
        pairsWithBreak(
          unitContent,
          copyContent,
          replacedTokens.findIndex(({ id }) => id === ownItem(at))
        );
      // The breaks the limit lets go: each one such an alignment can pair with a copy break, and
      // no more than the copy's breaks that no break his element held just before the replacement
      // takes, as his page held it, where another writer's delete he had frees one. The alignment
      // carries any other.
      const keptBreaks = new Set(
        without === "breaks kept by his edits"
          ? bobView
          : replacedTokens.flatMap(({ id, letter }) =>
              letter === undefined ? [itemName(id) ?? id] : []
            )
      );
      const freeBreaks = copyIn.filter(
        (name) => contentOf(name) === "\n" && !keptBreaks.has(name)
      ).length;
      const collectedBreaks = bobView.filter(
        (source, at) =>
          source.startsWith("break ") &&
          !retypedBreaks.has(source) &&
          clockOf(ownItem(at)) > bobBound &&
          collectedBreak(at) &&
          (without === "collected uncapped" || without === "collected cap only" || pairable(at))
      );
      const excusedBreaks = new Set(
        without === "collected uncapped" || without === "collected pairing only"
          ? collectedBreaks
          : collectedBreaks.slice(0, freeBreaks)
      );
      // Each break both the retyped case and the collected-items limit name, each read on its
      // own: it may go under either, and the report names both.
      const bothNamed = [...retypedBreaks.keys()].filter((name) =>
        collectedBreak(bobView.indexOf(name))
      );
      const drawn: Carried[] = [
        ...unseen.map(([source, id], at) => {
          const lost = lostBy(source, id);
          return {
            hi,
            lo,
            look: looks.get(source) ?? "",
            name: source,
            named: lost,
            needed: lost === undefined,
            run: { at, splits: carolSplits },
          };
        }),
        // One copy for each such letter whichever writers' rewrites wrote it again, and none for a
        // letter a writer deleted, whose own slot holds what may stand of it. Where two typists'
        // pages each carried their own stand-in for a letter Alice's copy holds, the two carries
        // could not see each other, so the letter may stand once more.
        ...[...new Set([...bobs.breakWritten, ...carolRewritten])]
          .filter((source) => !bobGone.has(source) && !carolGone.has(source))
          .flatMap((source) => {
            const places = [
              ...(bobs.breakWritten.has(source) && bobView.includes(source)
                ? [between(bobView, bobView.indexOf(source))]
                : []),
              ...(carolRewritten.has(source) && carolView.includes(source)
                ? [between(carolView, carolView.indexOf(source))]
                : []),
            ];
            if (places.length === 0) return [];
            const copy = {
              hi: Math.max(...places.map(({ hi }) => hi)),
              lo: Math.min(...places.map(({ lo }) => lo)),
              look: looks.get(source) ?? "",
              name: source,
              named: "c" as const,
              needed: false,
            };
            const twice =
              without !== "two typists' stand-ins" &&
              aliceModel.includes(source) &&
              (standIns.get(source)?.size ?? 0) >= 2;
            return twice ? [copy, copy] : [copy];
          }),
        ...[...bobRestored]
          .filter((source) => !aliceModel.includes(source))
          .map((source) => {
            // v33's fifth case: Bob's letter matched to an equal one Alice's copy kept or
            // another writer wrote.
            const lost = [...aliceModel, ...carolItems.keys()].some(
              (each) => letters.has(each) && letterOf(each) === letterOf(source)
            );
            return {
              ...between(bobView, bobView.indexOf(source)),
              look: looks.get(source) ?? "",
              name: source,
              named: lost ? ("fifth" as const) : undefined,
              needed: !lost,
            };
          }),
        ...typists
          .filter(([source]) => repeated(source))
          .map(([source, view]) => ({
            ...between(view, view.indexOf(source)),
            look: looks.get(source) ?? "",
            name: source,
            named: "repeated letters" as const,
            needed: false,
          })),
        // The letter Bob typed again, between the tokens around it in his view, lost only under
        // the fourth case, unless it is the retyped letter whose place the deleted one holds.
        ...bobView.flatMap((source, at) => {
          if (source !== "t0" || retyped !== undefined) return [];
          const lost = clockOf(bobsText[at].id) <= bobBound;
          return [
            {
              ...between(bobView, at),
              look: looks.get(source) ?? "",
              name: source,
              named: lost ? ("fourth" as const) : undefined,
              needed: !lost,
            },
          ];
        }),
        // Each hard break Bob inserted, between the tokens around it in his view, lost only
        // under the fourth case: at or below the clock of a letter of his equal to one in
        // Alice's copy, which the alignment may pair with it; or under the collected-items limit.
        ...bobView.flatMap((source, at) => {
          if (!source.startsWith("break ") || retypedBreaks.has(source)) return [];
          const lost = clockOf(ownItem(at)) <= bobBound;
          const collected = !lost && excusedBreaks.has(source);
          return [
            {
              ...breakPlaces(at),
              look: bobsText[at].look,
              name: source,
              named: lost
                ? ("fourth" as const)
                : collected
                  ? ("collected items" as const)
                  : undefined,
              needed: !lost && !collected,
            },
          ];
        }),
        ...overCopies.map((copy) => ({ ...copy, named: "rewritten over" as const, needed: false })),
      ];
      // The cases that let a copy be carried, where the others let a carried letter be lost.
      const copyCases = new Set<keyof Cases>(["c", "repeated letters", "rewritten over"]);
      // Without its case, a letter the case let be lost is needed, and a copy it let stand is not.
      const dropped = drawn.flatMap((each) => {
        if (without === undefined || each.named !== without) return [each];
        return copyCases.has(each.named) ? [] : [{ ...each, named: undefined, needed: true }];
      });
      // v34's family of a run's place, for Bob and Alice alone (`runPlace`). Only the item the
      // page's carry wrote for the letter, by the record, moves so; its look and every count stay
      // as they are.
      const cells = aliceModel.map((source, index) =>
        slots[index] === undefined ? undefined : letterOf(source) || null
      );
      const floating =
        twoWriters && without !== "run place"
          ? dropped.map((each): Carried => {
              const items = new Set(
                [...carriedFrom].flatMap(([id, source]) =>
                  itemName(source) === each.name ? [id] : []
                )
              );
              if (items.size === 0 || each.look.startsWith("<")) return each;
              const place = runPlace(cells, each.lo, each.hi);
              return place === undefined ? each : { ...each, inRun: { ...place, items } };
            })
          : dropped;
      // Every letter the carry left out because Alice's copy holds a spare of it in its look,
      // authorship included, is one her copy holds by item; one of Carol's the fourth case lets
      // go, at or below the clock of a letter of hers equal to one in Alice's copy; one that a
      // rewrite of Bob's wrote over the delete of Carol, who had not seen his edits, which the
      // case of a rewrite over a delete lets go; or an authored letter of Bob's whose look her
      // copy holds more often than the letters standing in his text that it holds by item, her
      // paste of an earlier letter of his included, one such letter for each one left out. The
      // fourth case names no letter of Bob's here: the carry leaves out a letter of its page's
      // own at or below its own boundary before it looks for a spare, and his clocks are its
      // own. y-prosemirror's diff sets looks by place, so which item of her copy holds the spare
      // look shows nowhere.
      const copySources = new Set(
        aliceItems.flatMap(({ id }) => {
          const source = sources.get(id) ?? carolOf.get(id) ?? carolRewriteIds.get(id);
          return source === undefined ? [] : [source];
        })
      );
      const spares = tally(
        aliceCopies.flatMap(({ letter, look }) => (letter === undefined ? [] : [look]))
      );
      for (const { id, look } of bobsText) {
        const source = sources.get(id);
        const left = spares.get(look) ?? 0;
        if (left > 0 && source !== undefined && copySources.has(source)) spares.set(look, left - 1);
      }
      const unnamed = new Map<string, string>();
      for (const [index, source] of aliceModel.entries()) {
        if (!gone(source) || slots[index] !== undefined) continue;
        unnamed.set(aliceView[index].look, bobGone.has(source) ? "Bob" : "Carol");
      }
      const { fits, judge, least, most } = documentOf(slots, floating, pairOf.size / 2);
      // v34's sixth case, the retyped letter, is the mechanism of a drop through `unlike` of the
      // letter Bob typed again: where he typed it at the place of the letter he deleted, it is
      // not carried, and the deleted one stands there in its look in her copy, which the needed
      // slot of the retyped case holds where the server's read fits.
      const retypedStands =
        retyped !== undefined &&
        fits(liveTokens(room.server, unitId))?.stood.has(aliceModel.indexOf(retyped)) === true;
      const typedAgain = [...sources].find(([, source]) => source === "t0")?.[0];
      const spared = [...(carryWork.spared ?? [])];
      if (dropT0 && typedAgain !== undefined) {
        const [client, clock] = typedAgain.split(":").map(Number);
        spared.push({ client, clock, pool: "unlike" });
      }
      // The carry's record names the pool each drop came from. A drop through `unlike`, a
      // replacer's letter the alignment matched to another writer's in other marks, stands for
      // the dropped letter where her copy holds that letter by item, or where a decided case
      // lets the letter go: the retyped letter, Carol's fourth case, or a rewrite of Bob's over
      // Carol's delete; the authored-letter allowance does not cover it.
      const spareFaults = spared.flatMap(({ client, clock, pool }) => {
        const id = `${client}:${clock}`;
        const byBob = client === bob.doc.clientID;
        const source = byBob ? sources.get(id) : (carolOf.get(id) ?? carolRewriteIds.get(id));
        if (without !== "her copy's spare" && source !== undefined && copySources.has(source))
          return [];
        if (without !== "Carol's fourth case's spare" && !byBob && clock <= bound) return [];
        if (
          without !== "a rewritten-over letter's spare" &&
          byBob &&
          source !== undefined &&
          carolGone.has(source) &&
          bobs.rewriteOf.has(id) &&
          !carolSawBob &&
          carolTookRoots.has(rootOf(id))
        )
          return [];
        const throughUnlike = pool === "unlike" || without === "unlike pool";
        if (throughUnlike && source === "t0" && retypedStands) return [];
        if (throughUnlike) {
          return [`${byBob ? "Bob" : "Carol"}'s ${source ?? id} at clock ${clock}, through unlike`];
        }
        const token = bobsText.find((each) => each.id === id);
        const left = token === undefined ? 0 : (spares.get(token.look) ?? 0);
        if (
          without !== "an authored letter's spare" &&
          byBob &&
          token?.look.includes('"proofAuthored",{"by":"') &&
          left > 0
        ) {
          spares.set(token.look, left - 1);
          return [];
        }
        return [`${byBob ? "Bob" : "Carol"}'s ${source ?? id} at clock ${clock}`];
      });
      // The letter of Alice's text each item of her copy or her later letters stands for.
      const herCopyOf = new Map<string, string>();
      for (const [k, { id }] of aliceCopies.entries()) {
        const name = itemName(aliceItems[k].id);
        if (name !== undefined && aliceModel.includes(name)) herCopyOf.set(id, name);
      }
      for (const [id, name] of aliceOf) {
        if (aliceModel.includes(name) && !herCopyOf.has(id)) herCopyOf.set(id, name);
      }
      // Each item of `read` a carry wrote, or that stands by place for a letter its write put in,
      // to the letter it carries, where it is the only item of the read that stands for that
      // letter: neither the letter's own item nor her copy of it stands too. Its place is left to
      // the order, which each run's whole read is judged on.
      const carries = (read: readonly Token[]): ReadonlyMap<string, string> => {
        const found = new Map<string, string>();
        for (const token of read) {
          const source = carriedFrom.get(token.id) ?? placedFrom.get(token.id);
          const name = source === undefined ? undefined : itemName(source);
          if (source === undefined || name === undefined) continue;
          if (read.some((each) => each.id === source || herCopyOf.get(each.id) === name)) continue;
          found.set(token.id, source);
        }
        return found;
      };
      const surfaces = [
        ...room.pages.map((page) => [page.name, page.doc] as const),
        ["server", room.server] as const,
      ];
      const reads = new Map<string, readonly Token[]>();
      const attributesOn = new Map<string, string>();
      const checkedOn = new Map<string, string>();
      for (const [surface, doc] of surfaces) {
        reads.set(surface, liveTokens(doc, unitId));
        attributesOn.set(surface, attributesOf(doc, unitId));
        checkedOn.set(surface, checkedOf(doc, unitId));
      }
      // What each surface misses of the document `judgeRead` judges by.
      const judgedBy = (judgeRead: typeof judge) => {
        const mismatches = new Map<string, string[]>();
        const misses = new Map<string, number>();
        const differs = (message: string, surface: string, miss: string, size: number) => {
          mismatches.set(message, [...(mismatches.get(message) ?? []), surface]);
          misses.set(`${surface} ${miss}`, size);
        };
        const fitting = new Set<string>();
        const pairStates = new Map<string, readonly (readonly PairState[])[]>();
        for (const [surface, read] of reads) {
          const judged = judgeRead(read);
          if (judged.fit) fitting.add(surface);
          if (judged.pairStates !== undefined) pairStates.set(surface, judged.pairStates);
          for (const [miss, size] of judged.misses) {
            const [kind, ...rest] = miss.split(" ");
            const look = rest.join(" ");
            const reads = judged.counts.get(look) ?? 0;
            const author = /"by":"human:([^"]+)"/.exec(look)?.[1] ?? "nobody";
            const what = look.startsWith("<") ? "an inline node" : `a letter by ${author}`;
            const deleter = unnamed.get(look);
            const states = judged.pairStates ?? [];
            differs(
              kind === "more"
                ? deleter === undefined
                  ? `${what} reads more often than the trace allows: ${describeLook(look)} ${reads}, at most ${most.get(look) ?? 0}`
                  : `a letter ${deleter} deleted is back, and no stated case names it: ${describeLook(look)}`
                : kind === "less"
                  ? `${what} reads less often than the trace needs: ${describeLook(look)} ${reads}, at least ${least.get(look)}`
                  : kind === "pair"
                    ? `an eighth-case pair stands otherwise than its case states: ${states.map((each, pair) => `pair ${pair} ${each.join(" or ")}`).join(", ")}`
                    : `the letters stand in another order than the trace gives: ${read.map((token) => describeLook(token.look)).join(" ")}`,
              surface,
              miss,
              size
            );
          }
          const attributes = attributesOn.get(surface);
          if (attributes !== aliceAttributes) {
            differs(
              `the unit's or its item's attributes differ: ${attributes}`,
              surface,
              "attributes",
              1
            );
          }
        }
        const failures = [...mismatches].map(([key, on]) => `${key}, on ${on.join(", ")}`);
        return { failures, fitting, misses, pairStates };
      };
      const { failures, fitting, misses, pairStates } = judgedBy(judge);
      const nameIn = (id: string) => herCopyOf.get(id) ?? itemName(id);

      // What each stated case let through, read from the server's document as it fits.
      const comebacks: string[] = [];
      // The run with nothing replaced shows by its document which seed letters are gone, read by
      // item: a letter stands where an item of it is live on the server. Where the server
      // collected whole an item of the letter that no writer's delete took, the item stood in a
      // text another page's rewrite deleted: the letter went with that text, by no writer's
      // delete, so the two readings do not disagree on it.
      const goneDisagree = (() => {
        if (mode !== "no structural edit") return [];
        const live = new Set(liveTokens(room.server, unitId).map(({ id }) => id));
        const withItsText = (id: string) => {
          const [client, clock] = id.split(":").map(Number);
          return !(Y.getItem(room.server.store, Y.createID(client, clock)) instanceof Y.Item);
        };
        return seedView.filter((each) => {
          if (!each.startsWith("o")) return false;
          const ids = [...(itemsOf.get(each) ?? [])];
          if (ids.some((id) => live.has(id))) return gone(each);
          return !gone(each) && !ids.some((id) => !deletedIds.has(id) && withItsText(id));
        });
      })();
      const fitted = fits(liveTokens(room.server, unitId));
      for (const [index, slot] of slots.entries()) {
        if (fitted === undefined || slot?.named === undefined) continue;
        // The eighth case and the restore limit let a letter go; the others let a copy stay.
        const lets = slot.named === "eighth" || slot.named === "restore limit";
        if (lets ? fitted.stood.has(index) : !fitted.stood.has(index)) continue;
        cases[slot.named] += 1;
        if (!lets) comebacks.push(slot.named);
      }
      if (fitted !== undefined && fits(liveTokens(room.server, unitId), true) === undefined) {
        cases["break in a run"] += 1;
      }
      // Each letter that comes back under the family of an equal neighbour is one whose delete
      // the carry's plan refused: a character around its place equal to it, or its window's
      // count. It is back where the fit reads it, or by identity, which needs no fit: the plan
      // explained no copy of it, and Alice's copy of its item, or an item a carry's write wrote
      // again for that copy, is live on the server. Among equal letters the plan deletes any copy
      // equal to it in its window, so a copy of its own standing is no sign where the plan
      // explained it. A letter back pairs one to one with a refused letter equal to it that Bob's
      // same edit deleted: where an edit took equal letters and wrote one again, which of them the
      // editor wrote again shows nowhere, and the log and this oracle may name either, each with
      // the look y-prosemirror's diff wrote by place.
      const refused = new Set((carryWork.refused ?? []).map(({ id }) => itemKey(id)));
      const explained = new Set((carryWork.explained ?? []).map(itemKey));
      const serverIds = new Set(liveTokens(room.server, unitId).map(({ id }) => id));
      const rewrittenAs = (id: string): boolean => {
        for (let each: string | undefined = id; each !== undefined; ) {
          if (serverIds.has(each)) return true;
          const from: string = each;
          each = records.map(({ pairs }) => pairs.get(from)).find((next) => next !== undefined);
        }
        return false;
      };
      const backDisagree: string[] = [];
      const refusedLetters = new Map<string, number>();
      for (const id of refused) {
        const gone = bobs.goneLetters.get(id);
        if (gone === undefined) continue;
        const key = `${gone.edit} ${bareLook(gone.look)}`;
        refusedLetters.set(key, (refusedLetters.get(key) ?? 0) + 1);
      }
      const refusalFaults = [...slots.entries()].flatMap(([index, slot]) => {
        if (slot?.named !== "equal neighbour") return [];
        const source = aliceModel[index];
        const item = bobItems.get(source);
        const at =
          item === undefined
            ? -1
            : aliceItems.findIndex(({ id }) => (sources.get(id) ?? id) === item.source);
        const copy = aliceCopies[at];
        const byIdentity =
          item !== undefined &&
          !explained.has(item.id) &&
          copy !== undefined &&
          rewrittenAs(copy.id);
        const byFit = fitted?.stood.has(index);
        if (byFit !== undefined && byFit !== byIdentity)
          backDisagree.push(
            `${source} ${byFit ? "back by the fit only" : "back by identity only"}`
          );
        if (!byFit && !byIdentity) return [];
        const took = item === undefined ? undefined : bobs.goneLetters.get(item.id);
        const key = took === undefined ? undefined : `${took.edit} ${bareLook(took.look)}`;
        const left = key === undefined ? 0 : (refusedLetters.get(key) ?? 0);
        if (key !== undefined && left > 0) {
          refusedLetters.set(key, left - 1);
          return [];
        }
        return [`${source} comes back, and the plan refused no delete of it`];
      });
      for (const [k, each] of floating.entries()) {
        if (fitted === undefined || each.named === undefined) continue;
        const there = (fitted.used & (1 << k)) !== 0;
        const carried = copyCases.has(each.named);
        if (there === carried) cases[each.named] += 1;
      }
      for (const failure of failures)
        if (failure.includes("is back, and no stated")) comebacks.push("none");
      const rewrites = records.reduce((all, record) => all + record.rewrites, 0);

      const read = Object.fromEntries(
        surfaces.map(([surface, doc]) => [surface, textOf(elementById(doc, unitId))])
      );
      const bobTyped = bobView.flatMap((name, at) => (name === "t0" ? [bobsText[at].id] : []));
      // Each letter a page's carry deleted and wrote again in the same look, from the letter
      // written to the one it replaced: by place in its gap, else by look in Yjs order.
      const rewrittenFrom = new Map<string, string>();
      for (const record of records) {
        for (const [old, fresh] of record.pairs) rewrittenFrom.set(fresh, old);
        for (const [old, { next }] of record.gaps) rewrittenFrom.set(next, old);
      }
      // An item a write displaced takes the name the item at its place had before that write.
      const nameOf = (
        id: string,
        seen = new Set<string>(),
        until = Number.POSITIVE_INFINITY
      ): string | undefined => {
        const at = placedAt.get(id) ?? 0;
        const source = carriedFrom.get(id) ?? (at < until ? placedFrom.get(id) : undefined);
        if (source !== undefined) return itemName(source);
        const was = at < until ? displacedFrom.get(id) : undefined;
        if (was !== undefined && !seen.has(was)) return nameOf(was, seen.add(id), at);
        const own = nameIn(id);
        const old = rewrittenFrom.get(id);
        if (own !== undefined || old === undefined || seen.has(old)) return own;
        return nameOf(old, seen.add(id));
      };
      played = {
        aliceAttributes,
        attributes: attributesOn,
        aliceChecked,
        checked: checkedOn,
        cases,
        comebacks,
        failures,
        fitting,
        misses,
        pairStates,
        least,
        reads,
        report: [
          ...steps,
          `read ${JSON.stringify(read)}`,
          `the server's looks: ${liveTokens(room.server, unitId)
            .map(({ look }) => describeLook(look))
            .join(" ")}`,
          `Alice's text at her edit: ${aliceView.map(({ look }) => describeLook(look)).join(" ")}`,
          `cases ${JSON.stringify(cases)}, rewrites ${rewrites}, comebacks ${comebacks.join(" ") || "none"}`,
          ...bothNamed.map((name) => `${name}: retyped, and collected items`),
        ],
        bothNamed,
        reports: Object.entries(spies ?? {}).flatMap(([page, spy]) =>
          spy.report.mock.calls.map(([kind]) => `${page} ${kind}`)
        ),
        breakNames: [...bobs.inserted.values()].map((id) => itemName(id) ?? "?"),
        rewrites,
        size: length + steps.length,
        twoWriters,
        spareFaults,
        refusalFaults,
        backDisagree,
        laterLost: (read) => {
          // A carry's write of a break writes the text it splits again, each letter keeping its
          // look, so her letter may stand as the item written again for it, by place.
          const gaps = records.map((record) => record.gaps);
          const carried = new Set([...carriedFrom.keys(), ...placedFrom.keys()]);
          return [...laterItems].filter((id) => !standsRewritten(id, read, gaps, carried));
        },
        goneDisagree,
        fitsRead: (read) => fits(read) !== undefined,
        record: [
          ...slots.flatMap((slot, index) =>
            slot === undefined
              ? []
              : [
                  {
                    carried: false,
                    case: slot.named ?? (slot.pair === undefined ? undefined : "eighth"),
                    letter: bareLook(slot.look),
                    look: slot.look,
                    name: aliceModel[index],
                    needed: slot.needed,
                    ...(slot.pair === undefined
                      ? {}
                      : { pair: { atLeastOne: slot.pair.atLeastOne, index: slot.pair.index } }),
                  },
                ]
          ),
          ...floating.map(({ look, name, named, needed }) => ({
            carried: true,
            case: named,
            letter: bareLook(look),
            look,
            name,
            needed,
          })),
        ],
        deletedNames: new Set([...bobGone.keys(), ...carolGone]),
        edited: (() => {
          const kinds = new Map<string, string[]>();
          const add = (names: Iterable<string>, kind: string) => {
            for (const name of names) {
              if (!kinds.get(name)?.includes(kind))
                kinds.set(name, [...(kinds.get(name) ?? []), kind]);
            }
          };
          add([...bobGone.keys(), ...breakGone.keys(), ...carolGone], "delete");
          add(bobRestored, "undone delete");
          add(carolReused, "format change");
          add(bobs.breakWritten, "move by a break");
          add(carolRewritten, "move by a merge");
          return kinds;
        })(),
        unseen: new Set(
          aliceModel.filter(
            (source) =>
              !seedView.includes(source) && !members.includes(source) && !carolSaw.includes(source)
          )
        ),
        later: new Set(typedAfter.map(({ source }) => source)),
        unmarked: new Set(
          marker
            ? []
            : [
                ...(via === "a reconnect" ? ["Bob"] : []),
                ...(carolSees === "neither" ? ["Carol"] : []),
              ]
        ),
        unseenBy: (() => {
          const named = [
            ...new Set([
              ...aliceModel,
              ...typedAfter.map(({ source }) => source),
              ...bobView,
              ...carolOf.values(),
            ]),
          ];
          return new Map([
            [
              "Bob",
              new Set(
                named.filter(
                  (name) =>
                    writerOf(name) !== "Bob" && !seedView.includes(name) && !members.includes(name)
                )
              ),
            ],
            [
              "Carol",
              new Set(
                carolSees === undefined
                  ? []
                  : named.filter(
                      (name) =>
                        writerOf(name) !== "Carol" &&
                        !seedView.includes(name) &&
                        !carolSaw.includes(name)
                    )
              ),
            ],
          ]);
        })(),
        movedByDiff: movedLetters,
        around: (name) => {
          const nearest = (view: readonly string[]) =>
            view.find((each) => aliceModel.includes(each));
          if (writerOf(name) === "Carol") {
            return { left: nearest(carolAround.before), right: nearest(carolAround.after) };
          }
          const at = bobView.indexOf(name);
          return writerOf(name) === "Bob" && at >= 0
            ? {
                left: nearest(bobView.slice(0, at).reverse()),
                right: nearest(bobView.slice(at + 1)),
              }
            : { left: undefined, right: undefined };
        },
        writersOf: (name) => {
          const letter = letters.get(name);
          const look = looks.get(name);
          const typed =
            name === "break" || name.startsWith("break ")
              ? [{ letter: undefined, mark: undefined, page: writerOf(name) }]
              : letter === undefined || look === undefined
                ? []
                : [{ letter, mark: authorshipOf(look), page: writerOf(name) }];
          // The pages whose own edit wrote `name` again, by the record's edits: Bob's Undo or
          // break edit, and Carol's edit; each in the mark of its own item of that name.
          const again = [
            ...(bobRestored.has(name) || bobs.breakWritten.has(name) ? ["Bob"] : []),
            ...([...carolRewriteIds.values()].includes(name) ? ["Carol"] : []),
          ];
          return [
            ...typed,
            ...again.flatMap((page) =>
              (owns.find((each) => each.typist === page)?.items ?? []).flatMap((each) =>
                each.name === name ? [{ letter, mark: each.mark, page }] : []
              )
            ),
          ];
        },
        collectedArrived,
        separateFrames: via === "separate frames",
        thirdEdited: new Map(
          [...new Set([...carolGone, ...carolReused, ...carolRewritten, ...bobRestored])].map(
            (name) => [
              name,
              [
                ...(carolTouches.get(name) ?? []),
                ...(bobRestored.has(name) ? [new Set<string>()] : []),
              ],
            ]
          )
        ),
        sameEdit: carolSameEdit,
        typistDeleted: new Set(bobGone.keys()),
        lateDeleted: new Set(
          [...carolGone].filter(
            (name) =>
              !aliceModel.includes(name) &&
              [...(itemsOf.get(name) ?? [])].some(
                (id) => carolGoneIds.has(id) && deletedAfterCopy.has(id)
              )
          )
        ),
        rewriteOf: (id) => {
          const was = displacedFrom.get(id);
          const of = was ?? id;
          if (
            carriedFrom.has(of) ||
            (was === undefined && placedFrom.has(of)) ||
            nameIn(of) !== undefined
          )
            return undefined;
          const from = rewrittenFrom.get(of);
          if (from === undefined) return undefined;
          const look = records.map((record) => record.looks.get(from)).find((each) => each);
          return { from, look: look ?? "" };
        },
        judge,
        carries,
        writtenFor: (id) => writtenBy.get(id),
        ownInserts: (read) => {
          const typed = new Set([...bobs.inserted.values(), ...bobTyped, ...carolItems.values()]);
          return new Set(
            [...carries(read)].flatMap(([id, source]) => (typed.has(source) ? [id] : []))
          );
        },
        nameOf,
      };
      expectConverged(room);
    });
    if (played === undefined) throw new Error(`${JSON.stringify(run)} played nothing`);
    return played;
  }

  /** Each look's count among `tokens`. */
  const lookCounts = (tokens: readonly Token[]) => {
    const counts = new Map<string, number>();
    for (const { look } of tokens) counts.set(look, (counts.get(look) ?? 0) + 1);
    return counts;
  };

  /** The letter of a look, or an inline node's look as it is: a look with its marks stripped. */
  const bareLook = (look: string) => (look.startsWith("<") ? look : look[0]);

  /** Each item's count among `items`. */
  const countsOf = (items: Iterable<string>) => {
    const counts = new Map<string, number>();
    for (const item of items) counts.set(item, (counts.get(item) ?? 0) + 1);
    return counts;
  };

  /** The writer the record names as having typed the letter or break `name`. */
  const writerOf = (name: string) =>
    name === "break" || name.startsWith("o")
      ? "the seed"
      : name.startsWith("a")
        ? "Alice"
        : name.startsWith("c")
          ? "Carol"
          : "Bob";

  /** Whether an editor rewrite around Bob's break wrote the item `name` again, or his Undo did. */
  const writtenAgain = (head: Played, name: string) =>
    (head.edited.get(name) ?? []).some(
      (kind) => kind === "move by a break" || kind === "undone delete"
    );

  /**
   * The kinds of the recorded edits of the typist or a third writer that touched the item
   * `name`: that writer's own typing of it, and each delete, format change or move. A letter an
   * editor rewrite around Bob's break wrote again, or his Undo restored, is no edit of his: he
   * changed neither its content nor its place on purpose, and a delete such a write undid is
   * none either.
   */
  const editsOf = (head: Played, name: string, without?: Without) => {
    const kinds = [
      ...(without !== "typed copy items" && (writerOf(name) === "Bob" || writerOf(name) === "Carol")
        ? ["typing"]
        : []),
      ...(without === "edited copy items" ? [] : (head.edited.get(name) ?? [])),
    ];
    if (without === "rewritten letters as edits" || !writtenAgain(head, name)) return kinds;
    return kinds.filter(
      (kind) => kind !== "move by a break" && kind !== "undone delete" && kind !== "delete"
    );
  };

  /**
   * The recorded edits that keep the order and look of the item `name` on `surface` judged
   * against the run with no structural edit, since main loses them, and whether the second
   * case's comeback took a delete away: a letter the record deletes and holds no entry of, which
   * the head reads where main reads it too, comes back as at main, so its own order and look are
   * judged against main, its writer's typing and delete no edit that keeps them from it.
   */
  const guardOf = ({ head, main, without }: Judging, surface: string, name: string) => {
    const kinds = editsOf(head, name, without);
    const reads = (played: Played) =>
      (played.reads.get(surface) ?? []).some(({ id }) => played.nameOf(id) === name);
    const back =
      without !== "the comeback's order and look" &&
      kinds.includes("delete") &&
      head.deletedNames.has(name) &&
      !head.record.some((entry) => entry.name === name) &&
      reads(head) &&
      reads(main);
    return {
      back,
      kinds: back ? kinds.filter((kind) => kind !== "delete" && kind !== "typing") : kinds,
    };
  };

  /**
   * Whether the token at `k` of `tokens` stands in a stretch of `shortest` to `longest` letters
   * equal to the stretch beside it: y-prosemirror's diff writes by place among equal stretches
   * side by side as it does among equal letters.
   */
  const inEqualStretch = (
    tokens: readonly Token[],
    k: number,
    shortest: number,
    longest: number
  ) => {
    const equal = (from: number, to: number, length: number) =>
      from >= 0 &&
      to >= 0 &&
      Math.max(from, to) + length <= tokens.length &&
      Array.from({ length }, (_, i) => tokens[from + i].letter).every(
        (letter, i) => letter !== undefined && letter === tokens[to + i].letter
      );
    for (let length = shortest; length <= Math.min(longest, tokens.length / 2); length++) {
      for (let start = Math.max(0, k - length + 1); start <= k; start++) {
        if (equal(start, start + length, length) || equal(start, start - length, length))
          return true;
      }
    }
    return false;
  };

  /**
   * Each token of `read` that `played` names, with its place and its key: its name and which of
   * that name's tokens it is, so the same key pairs the same item across runs.
   */
  const keyed = (played: Played, read: readonly Token[]) => {
    const seen = new Map<string, number>();
    return read.flatMap((token, at) => {
      const name = played.nameOf(token.id);
      if (name === undefined) return [];
      const k = seen.get(name) ?? 0;
      seen.set(name, k + 1);
      return [{ at, key: `${name} ${k}`, name, token }];
    });
  };

  /** A result `judgeSeed` finds on a surface, as it reads, and whether main reads it too. */
  interface Finding {
    readonly surface: string;
    readonly kind: "lost" | "extra" | "order" | "look" | "pair" | "checked" | "rewrite" | "write";
    /** The items it is on, by the record's names, each with whether main keeps it. */
    readonly items?: readonly string[];
    /** For an order finding, each pair of items whose order differs, named as `items` are. */
    readonly pairs?: readonly (readonly [string, string])[];
    readonly reads: string;
    readonly atMain: boolean;
  }

  /** The runs `judgeSeed` compares, and the rule a control takes away, if any. */
  interface Judging {
    readonly head: Played;
    readonly bare: Played;
    readonly main: Played;
    readonly without?: Without;
  }

  /**
   * Whether a touch of the item `name` vouches for `letter`: the third writer's typing of it, her
   * recorded delete, reuse or merge rewrite of it, or the Undo's restore, by an edit that did not
   * type `letter`.
   */
  const touchVouches = (head: Played, name: string, letter: string) =>
    (writerOf(name) === "Carol" && head.sameEdit.get(name)?.has(letter) !== true) ||
    (head.thirdEdited.get(name) ?? []).some((edit) => !edit.has(letter));

  /**
   * Whether `name` is an item a token of `read` that the page does not carry stands for, and a
   * touch of it vouches for `letter`: so it vouches as a neighbour of `letter` for the
   * third-writer family.
   */
  const vouchesBeside = (
    head: Played,
    read: readonly Token[],
    carried: ReadonlyMap<string, string>,
    name: string,
    letter: string
  ) =>
    touchVouches(head, name, letter) &&
    read.some(({ id }) => head.nameOf(id) === name && !carried.has(id));

  /**
   * The letters and breaks `head` reads on `surface` against the record and the run with no
   * structural edit, by the record's name of each item: lost where both keep a letter the head
   * lacks, extra where the head reads a name more often than the record allows. An item the
   * record names no letter of stands in for a lost or unread letter only in the look the run
   * with no structural edit or the record gives that letter, and is then judged as that letter.
   * A loss the record lets go and a copy it lets stand are stated, by case, and so are the
   * stated letter cases, each bounded by the record: beside a third writer or the typist's Undo,
   * a letter or break Bob or Carol typed lost as at main where that writer's or the Undo's edits
   * touched it or its nearest neighbour the head reads; a letter the record deletes read once
   * where main reads it too (the second case's comeback); Bob's letter that Alice never had read
   * once where Carol's delete reached his page after the copy (the late delete); and the
   * thirteenth case's character read once more. Within a run of equal letters that holds the
   * item, adjacent in the head's read, that run's or main's, letters compare by content, in the
   * equal letters' family. An item named only by the carry's rewrite record that reads another
   * letter or another writer's blocks.
   */
  function lettersOn({ bare, head, main, without }: Judging, surface: string) {
    const typed = (name: string) => writerOf(name) === "Bob" || writerOf(name) === "Carol";
    const findings: Finding[] = [];
    const stated: string[] = [];
    // Each item the record names no letter of, with the name it stands in for, if any.
    const byContent: string[] = [];
    const standIns = new Map<string, string>();
    const read = head.reads.get(surface) ?? [];
    const bareRead = bare.reads.get(surface) ?? [];
    const carried = head.carries(read);
    const counted = (played: Played) => {
      const tokens = played.reads.get(surface) ?? [];
      return {
        names: countsOf(tokens.flatMap(({ id }) => played.nameOf(id) ?? [])),
        letters: countsOf(tokens.map(({ look }) => bareLook(look))),
      };
    };
    const ours = counted(head);
    const before = counted(bare).names;
    const atMain = counted(main);
    const bareCounts = counted(bare).letters;
    const bareLetters = (letter: string) => bareCounts.get(letter) ?? 0;
    const has = (name: string) => ours.names.get(name) ?? 0;
    const mainHas = (name: string) => atMain.names.get(name) ?? 0;
    // Within a run of equal letters, adjacent in the head's read, that run's or main's, letters
    // compare by content: which item of the run stands, its writer and its look may differ. The
    // run that holds `name` is joined across the reads where an item stands in two of them, and
    // counted in the head's and that run's; the letters of that run's read that the head lacks
    // under a stated case are taken out of its count.
    const namedReads = [head, bare, ...(without === "runs in main" ? [] : [main])].map((played) =>
      (played.reads.get(surface) ?? []).map(({ id, letter }) => ({
        letter,
        name: played.nameOf(id),
      }))
    );
    const equalRun = (name: string) => {
      const names = new Set([name]);
      const taken = namedReads.map(() => new Set<number>());
      let adjacent = false;
      for (let size = 0; size < names.size; ) {
        size = names.size;
        for (const [r, tokens] of namedReads.entries()) {
          const next = (at: number, step: 1 | -1, letter: string) =>
            tokens[at + step]?.letter === letter ? at + step : undefined;
          for (const [k, { letter, name: each }] of tokens.entries()) {
            if (letter === undefined || each === undefined || !names.has(each) || taken[r].has(k))
              continue;
            let from = k;
            let to = k;
            for (let j = next(from, -1, letter); j !== undefined; j = next(from, -1, letter))
              from = j;
            for (let j = next(to, 1, letter); j !== undefined; j = next(to, 1, letter)) to = j;
            if (to > from) adjacent = true;
            for (let at = from; at <= to; at++) {
              if (tokens[at].letter !== letter) continue;
              taken[r].add(at);
              const other = tokens[at].name;
              if (other !== undefined) names.add(other);
            }
          }
        }
      }
      const lost = [...taken[1]].filter((at) => {
        const each = namedReads[1][at].name;
        return each !== undefined && has(each) === 0 && statedLoss(each);
      }).length;
      return { adjacent, bare: taken[1].size, head: taken[0].size, lost };
    };
    const inEqualRun = (
      name: string,
      holds: (head: number, bare: number, lost: number) => boolean
    ) => {
      if (without === "equal letters by item") return false;
      const run = equalRun(name);
      return run.adjacent && holds(run.head, run.bare, run.lost);
    };
    // Beside a third writer or the Undo, whether that writer's or the Undo's recorded edits
    // touched the lost item `name`, or the nearest item on either side of it in the run with no
    // structural edit's read that the head reads too; a lost neighbour is none.
    const thirdTouched = (name: string) => {
      if (without === "the third-writer bound" || head.thirdEdited.has(name)) return true;
      const bareNames = bareRead.map(({ id }) => bare.nameOf(id));
      const at = bareNames.indexOf(name);
      const nearest = (step: 1 | -1) => {
        for (let j = at + step; at >= 0 && j >= 0 && j < bareNames.length; j += step) {
          const each = bareNames[j];
          if (each !== undefined && has(each) > 0) return each;
        }
        return undefined;
      };
      return [nearest(-1), nearest(1)].some(
        (each) => each !== undefined && vouchesBeside(head, read, carried, each, name)
      );
    };
    // A letter the head lacks under a stated case: one the record lets go, or one Bob or Carol
    // typed beside a third writer or the Undo that main loses too.
    const statedLoss = (name: string) =>
      without !== "stated losses in a run" &&
      (((entries.get(name) ?? []).length > 0 &&
        (entries.get(name) ?? []).every(({ needed }) => !needed)) ||
        (typed(name) && !head.twoWriters && mainHas(name) <= has(name) && thirdTouched(name)));
    const entries = new Map<string, Played["record"][number][]>();
    for (const entry of head.record) {
      entries.set(entry.name, [...(entries.get(entry.name) ?? []), entry]);
    }
    const letterOf = new Map(head.record.map(({ letter, name }) => [name, letter]));
    for (const played of [head, bare]) {
      for (const { id, look } of played.reads.get(surface) ?? []) {
        const name = played.nameOf(id);
        if (name !== undefined && !letterOf.has(name)) letterOf.set(name, bareLook(look));
      }
    }
    const groups = new Map<string, string[]>();
    for (const [name, letter] of letterOf) {
      const key = `${writerOf(name)}'s ${letter}`;
      groups.set(key, [...(groups.get(key) ?? []), name]);
    }
    // The looks a name may stand in: the run with no structural edit's and the record's.
    const looksOf = (name: string) =>
      new Set([
        ...bareRead.flatMap(({ id, look }) => (bare.nameOf(id) === name ? [look] : [])),
        ...(entries.get(name) ?? []).map(({ look }) => look),
      ]);
    const unnamed = read.filter(({ id }) => head.nameOf(id) === undefined);
    const standIn = (name: string, why: string) => {
      const looks = looksOf(name);
      const token = unnamed.find(({ id, look }) => !standIns.has(id) && looks.has(look));
      if (token === undefined) return false;
      standIns.set(token.id, name);
      byContent.push(`${token.id} stands in for ${name}, ${why}`);
      stated.push("a letter by content");
      return true;
    };
    // The thirteenth case: where the alignment ranks another writer's equal match first, a
    // character of a typist's page is carried again; it reads once more at most, for each name
    // Bob or Carol typed or an edit of a break or Carol's merge wrote again, and never for a name
    // the record deletes.
    const thirteenthTaken = new Set<string>();
    const again = (name: string) =>
      typed(name) || (head.edited.get(name) ?? []).some((kind) => kind.startsWith("move by"));
    const thirteenth = (name: string) => {
      if (
        without === "the thirteenth case's copies" ||
        thirteenthTaken.has(name) ||
        head.deletedNames.has(name) ||
        !again(name) ||
        (letterOf.get(name) ?? "<").startsWith("<")
      )
        return false;
      thirteenthTaken.add(name);
      stated.push("the thirteenth case (worse than main)");
      return true;
    };
    // The places of each name the record allows that no item the head reads fills.
    const unread = new Map<string, number>();
    for (const [key, names] of groups) {
      const letter = letterOf.get(names[0]) ?? "";
      for (const name of names) {
        const own = entries.get(name) ?? [];
        const bareHas = before.get(name) ?? 0;
        const needed = Math.min(bareHas, own.filter((each) => each.needed).length);
        const uncovered = Math.max(0, needed - has(name));
        const letGo = Math.max(0, Math.min(bareHas, own.length) - has(name)) - uncovered;
        const optional = own.find((each) => !each.needed)?.case ?? "";
        for (let k = 0; k < letGo; k++) stated.push(optional);
        for (const copy of own.slice(1, Math.min(has(name), own.length))) {
          if (!copy.needed) stated.push(copy.case ?? "");
        }
        let filled = 0;
        for (let k = 0; k < uncovered; k++) {
          if (standIn(name, `lost, ${key}`)) {
            filled++;
            continue;
          }
          const mainLoses = mainHas(name) <= has(name);
          if (
            typed(name) &&
            mainLoses &&
            !head.twoWriters &&
            without !== "the third-writer family" &&
            thirdTouched(name)
          ) {
            stated.push("a third writer or the Undo");
            continue;
          }
          // A page whose typist made her edits unseen and reconnected, where that reconnect's
          // answer, from a server that writes no marker, brought Alice's structural edit, reads
          // each message of the answer alone, with no carry: an item that typist typed is lost
          // under that stated limit, as at main.
          if (
            without !== "the no-marker reading" &&
            head.unmarked.has(writerOf(name)) &&
            mainLoses &&
            typed(name)
          ) {
            stated.push("the no-marker reading");
            continue;
          }
          if (inEqualRun(name, (inHead, inBare, lost) => inHead >= inBare - lost)) {
            stated.push(
              mainLoses
                ? "the equal letters' family"
                : "the equal letters' family (worse than main)"
            );
            continue;
          }
          // Under the collected-items limit: a letter the replacing writer types right before an
          // equal letter the typist deleted is lost where the page plans with no members, as on a
          // frame of collected items. y-prosemirror writes the typed letter as a new item after
          // the equal one and sets the looks by place, so the copy holds it in the deleted
          // letter's look, and the page deletes the copy in that look; main and the run with no
          // structural edit keep it, and that run keeps the deleted letter too.
          if (
            without !== "the typed letter before a deleted one" &&
            head.collectedArrived &&
            writerOf(name) === "Alice" &&
            mainHas(name) > 0
          ) {
            const mainRead = main.reads.get(surface) ?? [];
            const at = mainRead.findIndex(({ id }) => main.nameOf(id) === name);
            const prior = at > 0 ? main.nameOf(mainRead[at - 1].id) : undefined;
            if (
              prior !== undefined &&
              head.typistDeleted.has(prior) &&
              mainRead[at - 1].letter === mainRead[at].letter &&
              bareRead.some(({ id }) => bare.nameOf(id) === prior)
            ) {
              stated.push("a typed letter before an equal deleted one (worse than main)");
              continue;
            }
          }
          findings.push({
            atMain: mainLoses,
            items: [`${name}:${mainHas(name) > 0 ? "kept" : "lacked"}`],
            kind: "lost",
            reads: `${name}, ${key}, which the run with no structural edit reads ${bareHas}, the head ${has(name)}, main ${mainHas(name)}`,
            surface,
          });
        }
        unread.set(name, Math.max(0, own.length - has(name) - filled));
      }
      // Each name read more often than the record allows: once more for a letter the record
      // deletes where main reads it too, or for the late delete, where main lacks it; in a run of
      // equal letters no longer than that run is in the run with no structural edit; or once
      // more under the thirteenth case.
      let over = 0;
      let excused = 0;
      for (const name of names) {
        let extra = Math.max(0, has(name) - (entries.get(name)?.length ?? 0));
        if (extra === 0) continue;
        const more = extra;
        if (
          without !== "the second case's comeback" &&
          head.deletedNames.has(name) &&
          !entries.has(name) &&
          mainHas(name) > 0
        ) {
          extra--;
          stated.push("the second case's comeback");
        }
        if (
          extra > 0 &&
          without !== "the late delete" &&
          writerOf(name) === "Bob" &&
          head.lateDeleted.has(name) &&
          mainHas(name) === 0 &&
          read.some(({ id }) => carried.has(id) && head.nameOf(id) === name)
        ) {
          extra--;
          stated.push("the late delete (worse than main)");
        }
        if (
          extra > 0 &&
          (ours.letters.get(letter) ?? 0) <= bareLetters(letter) &&
          inEqualRun(name, (inHead, inBare) => inHead <= inBare)
        ) {
          const label =
            mainHas(name) >= has(name)
              ? "the equal letters' family"
              : "the equal letters' family (worse than main)";
          for (; extra > 0; extra--) stated.push(label);
        }
        if (extra > 0 && thirteenth(name)) extra--;
        over += extra;
        excused += more - extra;
      }
      if (over > 0) {
        const reads = names.reduce((total, name) => total + has(name), 0);
        const allowed = names.reduce((total, name) => total + (entries.get(name)?.length ?? 0), 0);
        const mainReads = names.reduce((total, name) => total + mainHas(name), 0);
        findings.push({
          atMain: mainReads >= reads,
          kind: "extra",
          reads: `${key} ${reads}, the record allows ${allowed}, the stated cases ${excused} more, main reads ${mainReads}`,
          surface,
        });
      }
    }
    // An item the record names no letter of that stands in for no lost letter fills a place the
    // record allows that no item fills, in that letter's look there; else it reads once more,
    // under the thirteenth case, a name read in its look; else it is extra.
    const left = new Map<string, number>();
    for (const token of unnamed) {
      if (standIns.has(token.id)) continue;
      const room = [...unread].find(([name, count]) => count > 0 && looksOf(name).has(token.look));
      if (room !== undefined) {
        unread.set(room[0], room[1] - 1);
        standIns.set(token.id, room[0]);
        byContent.push(`${token.id} stands in for ${room[0]}, unread`);
        stated.push("a letter by content");
        continue;
      }
      const twice = [...letterOf.keys()].find(
        (name) => has(name) > 0 && looksOf(name).has(token.look) && thirteenth(name)
      );
      if (twice !== undefined) {
        byContent.push(`${token.id} reads ${twice} once more`);
        continue;
      }
      left.set(bareLook(token.look), (left.get(bareLook(token.look)) ?? 0) + 1);
    }
    for (const [letter, over] of left) {
      const reads = ours.letters.get(letter) ?? 0;
      findings.push({
        atMain: (atMain.letters.get(letter) ?? 0) >= reads,
        kind: "extra",
        reads: `${letter} ${over} more, items the record names no letter of, ${reads} in all, main reads ${atMain.letters.get(letter) ?? 0}`,
        surface,
      });
    }
    // An item named only by the carry's rewrite record must read the letter of the item it
    // replaced, which is the letter the record gives that name, in that item's writer's mark.
    for (const token of read) {
      const rewrite = head.rewriteOf(token.id);
      if (rewrite === undefined) continue;
      const letter = bareLook(token.look);
      const name = head.nameOf(token.id);
      if (
        (rewrite.look === ""
          ? token.letter === undefined
          : bareLook(rewrite.look) === letter &&
            authorshipOf(rewrite.look) === authorshipOf(token.look)) &&
        name !== undefined &&
        letterOf.get(name) === letter
      )
        continue;
      findings.push({
        atMain: false,
        kind: "rewrite",
        reads: `${token.id} reads ${describeLook(token.look)}, which the carry's rewrite record names ${name ?? "nothing"}, from ${rewrite.from} in ${rewrite.look === "" ? "no look" : describeLook(rewrite.look)}`,
        surface,
      });
    }
    return { byContent, findings, standIns, stated };
  }

  /**
   * Where `head`'s text on `surface`, marks stripped, stands in another order, items compared by
   * the record's names. Main is the reference only for a pair of items main holds and the carry
   * did not place: the copy's items, Alice's later letters and the letters an editor wrote again
   * stand in main's order among themselves. Every pair that holds an item the carry placed or one
   * main lacks keeps the run with no structural edit as its reference: each item judged against
   * main moves only among those between the same two other items of that run. Inside a run of
   * equal letters the text is the same. The stated place cases let only these stand elsewhere,
   * each no more often than the record holds such entries, each with its label: a hard break Bob
   * typed that the page carries, one letter off its place (the eleventh case and the family of a
   * third writer or the typist's Undo), inside a run of equal letters with two writers, or after
   * Alice's earlier letter where her writes reached his page live, one frame each (the earlier
   * frame); and a letter the page carried inside a run of equal letters with two writers, never
   * past it. Those places are tried, as `places`, only where the order does not hold without
   * them.
   */
  function orderOn(
    judging: Judging,
    surface: string,
    places?: ReadonlyMap<string, string>
  ): { findings: Finding[]; leftOut: string[]; stated: string[] } {
    const { bare, head, main, without } = judging;
    const read = head.reads.get(surface) ?? [];
    const carried = head.carries(read);
    const mainNames = new Set(keyed(main, main.reads.get(surface) ?? []).map(({ name }) => name));
    const headKeyed = keyed(head, read);
    const bareKeyed = keyed(bare, bare.reads.get(surface) ?? []);
    const headKeys = new Set(headKeyed.map(({ key }) => key));
    const bareKeys = new Set(bareKeyed.map(({ key }) => key));
    const carriedNames = new Set(
      headKeyed.filter(({ token }) => carried.has(token.id)).map(({ name }) => name)
    );
    // The letters both runs read, in `list`'s order.
    const steady = (list: typeof headKeyed, key: string) =>
      list.filter(
        (each) =>
          each.key !== key &&
          each.token.letter !== undefined &&
          headKeys.has(each.key) &&
          bareKeys.has(each.key)
      );
    // The extents of the runs of equal letters in `letters` that touch the gap before index `p`.
    const extents = (letters: readonly (string | undefined)[], p: number) => {
      const found: [number, number][] = [];
      for (const at of [p - 1, p]) {
        if (letters[at] === undefined) continue;
        let lo = at;
        let hi = at;
        while (letters[lo - 1] === letters[at]) lo--;
        while (letters[hi + 1] === letters[at]) hi++;
        if (hi > lo) found.push([lo, hi]);
      }
      return found;
    };
    let breaks = head.record.filter(
      ({ carried: placed, letter, name }) =>
        placed && letter.startsWith("<") && writerOf(name) === "Bob"
    ).length;
    let letters = head.record.filter(
      ({ carried: placed, letter }) => placed && !letter.startsWith("<")
    ).length;
    // Each key both runs read, by its place in each run's order of them.
    const placeIn = (list: typeof headKeyed, others: ReadonlySet<string>) =>
      new Map(list.filter(({ key }) => others.has(key)).map(({ key }, k) => [key, k]));
    const headOrder = placeIn(headKeyed, bareKeys);
    const bareOrder = placeIn(bareKeyed, headKeys);
    const offPlace = (key: string) =>
      [...headOrder].some(
        ([other, at]) =>
          other !== key &&
          at < (headOrder.get(key) ?? 0) !== (bareOrder.get(other) ?? 0) < (bareOrder.get(key) ?? 0)
      );
    // The stated place of each token that may stand there, by name, with its label: tried only
    // where the order does not hold without them.
    const candidates = new Map<string, string>();
    for (const { at: k, key, name, token } of headKeyed) {
      const isBreak = token.letter === undefined;
      if (
        !carried.has(token.id) ||
        !bareKeys.has(key) ||
        !offPlace(key) ||
        (isBreak
          ? without === "stated break places" || writerOf(name) !== "Bob" || breaks === 0
          : without === "stated letter places" || letters === 0)
      )
        continue;
      const ours = steady(headKeyed, key);
      const theirs = steady(bareKeyed, key);
      const bareAt = bareKeyed.find((each) => each.key === key)?.at ?? 0;
      const inHead = ours.filter((each) => each.at < k).length;
      const inBare = theirs.filter((each) => each.at < bareAt).length;
      // The run the head reads it in or beside; the run with no structural edit reads it beside
      // a letter of that run too, so it stands at either end of the run or inside it.
      const besideTheirs = [theirs[inBare - 1]?.key, theirs[inBare]?.key];
      const runs = extents(
        ours.map((each) => each.token.letter),
        inHead
      ).filter(([lo, hi]) =>
        ours.slice(lo, hi + 1).some((each) => besideTheirs.includes(each.key))
      );
      const inRun = runs.length > 0;
      // A character the page carries beside a run of equal characters that y-prosemirror's diff
      // wrote by place, for two writers: one carried character, beside a run that holds a letter
      // the diff wrote away from its writer's caret.
      const lone = [read[k - 1], read[k + 1]].every(
        (each) => each === undefined || !carried.has(each.id)
      );
      const byDiff = runs.some(([lo, hi]) =>
        ours.slice(lo, hi + 1).some((each) => head.movedByDiff.has(each.name))
      );
      const prior = k > 0 ? head.nameOf(read[k - 1].id) : undefined;
      const where = !isBreak
        ? inRun && head.twoWriters && lone && byDiff
          ? "a carried letter inside a run of equal letters"
          : undefined
        : head.separateFrames &&
            prior !== undefined &&
            writerOf(prior) === "Alice" &&
            !head.later.has(prior)
          ? "a carried hard break after Alice's earlier letter"
          : Math.abs(inHead - inBare) <= 1
            ? "a carried hard break one letter off its place"
            : inRun && head.twoWriters
              ? "a carried hard break inside a run of equal letters"
              : undefined;
      if (where === undefined) continue;
      candidates.set(name, mainNames.has(name) ? where : `${where} (worse than main)`);
      if (isBreak) breaks--;
      else letters--;
    }
    const placed: ReadonlySet<string> = new Set(places?.keys());
    const guards = new Map<string, ReturnType<typeof guardOf>>();
    const guard = (name: string) => {
      const known = guards.get(name) ?? guardOf(judging, surface, name);
      guards.set(name, known);
      return known;
    };
    // Main is the reference only for an order pair in which main holds both items and the carry
    // placed neither: of the copy, of the letters Alice typed after her edit and of the letters an
    // editor wrote again after a carried break. A pair that holds an item the carry placed, an
    // item main lacks, or a letter of Bob's or Carol's the record holds only as carried keeps the
    // run with no structural edit as its reference. The carry placed an item its write record
    // names for a run, wherever another item of that name stands too: that item leaves the
    // comparison with main, where an item of its name the carry did not place stands for it, but
    // for a character the typist's Undo restored, read twice, which its own stated case judges.
    const placedItem = (token: Token) =>
      carried.has(token.id) || head.writtenFor(token.id)?.displaced === false;
    const placedNames = new Set(
      headKeyed
        .filter(({ name }) =>
          headKeyed.every((each) => each.name !== name || placedItem(each.token))
        )
        .map(({ name }) => name)
    );
    const placedTwins = new Set(
      without === "unplaced items against main"
        ? []
        : headKeyed
            .filter(
              ({ name, token }) =>
                placedItem(token) &&
                !placedNames.has(name) &&
                !(head.edited.get(name) ?? []).includes("undone delete")
            )
            .map(({ token }) => token.id)
    );
    const copy = (name: string) =>
      without !== "copy items against main" &&
      mainNames.has(name) &&
      (without === "unplaced items against main"
        ? !head.later.has(name) && guard(name).kinds.length === 0
        : !placedNames.has(name) &&
          !(
            (writerOf(name) === "Bob" || writerOf(name) === "Carol") &&
            head.record.some((entry) => entry.name === name && entry.carried) &&
            !head.record.some((entry) => entry.name === name && !entry.carried)
          ));
    // The items `played` keeps of those `other` keeps too, in `played`'s order, the head's tokens
    // `dropped` left out, and the no-edit run's `typistWritten`.
    const shared = (played: Played, other: Played, dropped: ReadonlySet<string> = new Set()) => {
      const readOf = (each: Played) =>
        (each.reads.get(surface) ?? []).filter(
          ({ id }) =>
            (each !== head || !dropped.has(id)) && (each !== bare || !typistWritten.has(id))
        );
      const keys = new Set(keyed(other, readOf(other)).map(({ key }) => key));
      return keyed(played, readOf(played)).filter(
        ({ key, name }) => keys.has(key) && !placed.has(name)
      );
    };
    type Shared = ReturnType<typeof shared>;
    const text = (list: Shared) => list.map(({ token }) => bareLook(token.look)).join(" ");
    // The items of `ours` outside a heaviest run of them in `theirs`'s order, each with whether
    // main keeps it: a copy letter weighs more than all others, so an item out of its place
    // among the copy's letters is the one named.
    const moved = (ours: Shared, theirs: Shared) => {
      const weight = ({ name }: Shared[number]) => (copy(name) ? ours.length + 1 : 1);
      const table = Array.from({ length: ours.length + 1 }, () =>
        new Array<number>(theirs.length + 1).fill(0)
      );
      for (let i = ours.length - 1; i >= 0; i--) {
        for (let j = theirs.length - 1; j >= 0; j--) {
          table[i][j] = Math.max(
            table[i + 1][j],
            table[i][j + 1],
            ours[i].key === theirs[j].key ? table[i + 1][j + 1] + weight(ours[i]) : 0
          );
        }
      }
      const kept = new Set<string>();
      for (let i = 0, j = 0; i < ours.length && j < theirs.length; ) {
        if (
          ours[i].key === theirs[j].key &&
          table[i][j] === table[i + 1][j + 1] + weight(ours[i])
        ) {
          kept.add(ours[i].key);
          i++;
          j++;
        } else if (table[i + 1][j] >= table[i][j + 1]) i++;
        else j++;
      }
      return ours
        .filter(({ key }) => !kept.has(key))
        .map(({ name }) => `${name}:${mainNames.has(name) ? "kept" : "lacked"}`);
    };
    const itemOf = (name: string) => `${name}:${mainNames.has(name) ? "kept" : "lacked"}`;
    // Each pair of items of `ours` that `theirs` holds in the other order, by key, but for two
    // equal letters, whose order is the same text.
    const pairsOf = (ours: Shared, theirs: Shared) => {
      const place = new Map(theirs.map(({ key }, k) => [key, k]));
      const pairs: [Shared[number], Shared[number]][] = [];
      for (const [i, one] of ours.entries()) {
        for (const other of ours.slice(i + 1)) {
          const [a, b] = [place.get(one.key), place.get(other.key)];
          if (a === undefined || b === undefined || a < b) continue;
          if (bareLook(one.token.look) === bareLook(other.token.look)) continue;
          pairs.push([one, other]);
        }
      }
      return pairs;
    };
    const mainPlace = new Map(
      keyed(main, main.reads.get(surface) ?? []).map(({ key }, k) => [key, k])
    );
    // An order finding of `ours` against `theirs`: as at main only where main keeps every item
    // of each pair whose order differs and reads each pair in the head's order. A pair of two
    // items `judgedAtMain` is main's comparison's, not this one's.
    const orderFinding = (
      ours: Shared,
      theirs: Shared,
      against: string,
      judgedAtMain: (each: Shared[number]) => boolean = () => false
    ): Finding => {
      const pairs = pairsOf(ours, theirs).filter(
        ([one, other]) => !(judgedAtMain(one) && judgedAtMain(other))
      );
      return {
        atMain:
          against === "" &&
          pairs.length > 0 &&
          pairs.every(
            ([one, other]) =>
              (mainPlace.get(one.key) ?? Number.POSITIVE_INFINITY) <
              (mainPlace.get(other.key) ?? Number.NEGATIVE_INFINITY)
          ),
        items: moved(ours, theirs),
        kind: "order",
        pairs: pairs.map(([one, other]) => [itemOf(one.name), itemOf(other.name)] as const),
        reads: `${reads}${against}`,
        surface,
      };
    };
    const shown = (played: Played) =>
      (played.reads.get(surface) ?? []).map(({ look }) => bareLook(look)).join("");
    const reads = `${shown(head)}, the run with no structural edit ${shown(bare)}, main ${shown(main)}`;
    const findings: Finding[] = [];
    const stated: string[] = [];
    // The head's tokens a stated case leaves out of the order, each with its name.
    const leftOut: string[] = [];
    // A character the typist's Undo restored, read twice: she deleted it and undid the delete,
    // and the replacing writer, who saw neither, typed an equal character right before it, which
    // y-prosemirror's diff writes as a new item after the restored one's original, giving each the
    // other's look; the page carries its restored character at its place, so it reads once where
    // main shows it and once where the run with no structural edit does. The copy's item, which
    // main reads, is judged against main, and the carried item against that run.
    const mainIds = new Set((main.reads.get(surface) ?? []).map(({ id }) => id));
    const named = keyed(head, read);
    const twice =
      without === "a restored character read twice"
        ? []
        : named.filter(
            ({ name }) =>
              (head.edited.get(name) ?? []).includes("undone delete") &&
              named.filter((each) => each.name === name).length > 1 &&
              named.some((each) => each.name === name && mainIds.has(each.token.id))
          );
    const carriedTwice = new Set(
      twice.filter(({ token }) => !mainIds.has(token.id)).map(({ token }) => token.id)
    );
    const copyTwice = new Set(
      twice.filter(({ token }) => mainIds.has(token.id)).map(({ token }) => token.id)
    );
    if (twice.length > 0) stated.push("a restored character read twice (worse than main)");
    // The spare rule's letter of the typist's own break edit: a letter his edit of a hard break
    // wrote again under his identity carries his authorship, so an equal letter of the copy in
    // that look stands for it; the page does not carry it, and it stands once, at the copy's
    // place, as at main, where the run with no structural edit shows it first in his run. That
    // run's item in his authorship is left out of the order.
    const bareNamed = keyed(bare, bare.reads.get(surface) ?? []);
    const typistWritten = new Set(
      without === "a typist's break letter"
        ? []
        : bareNamed
            .filter(
              ({ name, token }) =>
                (head.edited.get(name) ?? []).includes("move by a break") &&
                describeLook(token.look).includes("by human:bob") &&
                bareNamed.filter((each) => each.name === name).length > 1 &&
                named.filter((each) => each.name === name).length === 1 &&
                named.some((each) => each.name === name && mainIds.has(each.token.id))
            )
            .map(({ token }) => token.id)
    );
    if (typistWritten.size > 0) stated.push("an authored letter's spare");
    const ourCopy = shared(head, main, new Set([...carriedTwice, ...placedTwins])).filter(
      ({ name }) => copy(name)
    );
    const mainCopy = shared(main, head, new Set([...carriedTwice, ...placedTwins])).filter(
      ({ name }) => copy(name)
    );
    if (text(ourCopy) !== text(mainCopy)) {
      findings.push(orderFinding(ourCopy, mainCopy, ", the copy's letters judged against main"));
    }
    if (without === "mixed pairs") return { findings, leftOut, stated };
    // The items the head and the run with no structural edit both keep, the head's tokens
    // `dropped` left out, through the stated place cases that make the two orders one.
    const placesOf = (dropped: ReadonlySet<string>) => {
      const ours = shared(head, bare, dropped);
      const slots = shared(bare, head, dropped);
      // That run's items in its order, where each item judged against main moves only among those
      // between the same two other items of that run, taken there in the head's order.
      const unplaced = new Set(
        ours.filter(({ token }) => !placedItem(token)).map(({ key }) => key)
      );
      const placedAmongCopy = (isCopy: (name: string) => boolean) => {
        const judged = ({ key, name }: Shared[number]) => isCopy(name) && unplaced.has(key);
        const out: Shared = [];
        for (let k = 0; k < slots.length; ) {
          let end = k;
          while (end < slots.length && judged(slots[end])) end++;
          if (end === k) {
            out.push(slots[k]);
            k++;
            continue;
          }
          const keys = new Set(slots.slice(k, end).map(({ key }) => key));
          out.push(...ours.filter(({ key }) => keys.has(key)));
          k = end;
        }
        return out;
      };
      const base = placedAmongCopy(copy);
      const same = (list: Shared) => text(ours) === text(list);
      // A run the carry wrote, of items main lacks, swapped with letters of Alice's beside it,
      // each whole and in its own order: at the start of a gap of letters she typed before her
      // structural edit that no typist saw, the whole gap, or either way round letters she typed
      // after it.
      const swapped = (list: Shared) => {
        let out = [...list];
        const used: string[] = [];
        for (let q = 0; q < ours.length; ) {
          let r = 0;
          while (
            q + r < ours.length &&
            !mainNames.has(ours[q + r].name) &&
            carried.has(ours[q + r].token.id)
          )
            r++;
          if (r === 0) {
            q++;
            continue;
          }
          const run = ours.slice(q, q + r).map(({ key }) => key);
          const p = out.findIndex(({ key }) => key === run[0]);
          const whole = p >= 0 && run.every((key, k) => out[p + k]?.key === key);
          const gap = (name: string) => head.unseen.has(name) && !head.later.has(name);
          // Letters Alice typed after her edit, and items the run's writer never saw: two
          // writers' texts typed at one place, where neither saw the other's.
          const writer = writerOf(ours[q].name);
          const either = (name: string) =>
            head.later.has(name) ||
            (without !== "either order by the record" &&
              head.unseenBy.get(writer)?.has(name) === true);
          // The run's nearest names on each side in its writer's view that the copy holds: the
          // head reads it strictly between them.
          const { left, right } = head.around(ours[q].name);
          const placeOf = (name: string | undefined) =>
            name === undefined ? undefined : headKeyed.find((each) => each.name === name)?.at;
          const [jL, jR] = [placeOf(left), placeOf(right)];
          const between = ours.slice(q, q + r).every(({ token }) => {
            const at = read.findIndex((each) => each.id === token.id);
            return (jL === undefined || at > jL) && (jR === undefined || at < jR);
          });
          for (const [label, off, beside, back] of [
            ["a run at a gap's start", "a run at a gap's start", gap, false],
            ["either order", "either order", either, false],
            ["either order", "either order", either, true],
          ] as const) {
            if (!whole || without === off || (label === "either order" && !between)) continue;
            // The block is every letter beside the run on that side in that run's read; the head
            // holds exactly that block, in its order, on the other side of the run.
            const near = (k: number) => (back ? out[p + r + k] : out[p - 1 - k]);
            let x = 0;
            while (near(x) !== undefined && beside(near(x).name)) x++;
            if (x === 0) continue;
            const block = back ? out.slice(p + r, p + r + x) : out.slice(p - x, p);
            const other = back ? ours.slice(q - x, q) : ours.slice(q + r, q + r + x);
            if (other.length !== x || other.some(({ key }, k) => key !== block[k].key)) continue;
            const items = out.slice(p, p + r);
            out = back
              ? [...out.slice(0, p), ...block, ...items, ...out.slice(p + r + x)]
              : [...out.slice(0, p - x), ...items, ...block, ...out.slice(p + r)];
            used.push(label);
            break;
          }
          q += r;
        }
        return { out, used };
      };
      // A carried item, of items main lacks, beside letters an editor rewrite around Bob's break
      // wrote again or his Undo restored, as the record names them, may stand on either side of
      // them within that stretch, the carried items in their own order: where the head holds
      // them there, right beside the stretch in its whole read, with nothing else between, they
      // leave both orders.
      const besideRewritten = (ourList: Shared, theirList: Shared) => {
        if (without === "rewritten stretches") return undefined;
        const again = (name: string) => writtenAgain(head, name);
        const lacked = (name: string) => !mainNames.has(name) && carriedNames.has(name);
        const leave = new Set<string>();
        for (let k = 0; k < slots.length; ) {
          if (!again(slots[k].name)) {
            k++;
            continue;
          }
          let end = k;
          while (end + 1 < slots.length && again(slots[end + 1].name)) end++;
          let from = k;
          while (from > 0 && lacked(slots[from - 1].name)) from--;
          let to = end;
          while (to + 1 < slots.length && lacked(slots[to + 1].name)) to++;
          const stretch = slots.slice(k, end + 1).map(({ key }) => key);
          const beside = [...slots.slice(from, k), ...slots.slice(end + 1, to + 1)].map(
            ({ key }) => key
          );
          k = end + 1;
          // Places in the head's whole read, so that an item the two lists do not share, such as a
          // break or a later letter, stands between a carried item and the stretch.
          const inRead = without !== "stretches in the head's read";
          const places = inRead
            ? read.map(({ id }) => ourList.find(({ token }) => token.id === id)?.key)
            : ourList.map(({ key }) => key);
          const at = (key: string) => places.indexOf(key);
          const held = stretch.map(at).filter((each) => each >= 0);
          if (beside.length === 0 || held.length === 0) continue;
          let lo = Math.min(...held);
          let hi = Math.max(...held);
          while (lo > 0 && beside.includes(places[lo - 1] ?? "")) lo--;
          while (hi + 1 < places.length && beside.includes(places[hi + 1] ?? "")) hi++;
          const heldBeside = beside.filter((key) => at(key) >= 0);
          if (
            beside.every((key) => at(key) >= lo && at(key) <= hi) &&
            heldBeside.every((key, i) => i === 0 || at(heldBeside[i - 1]) < at(key))
          ) {
            for (const key of beside) leave.add(key);
          }
        }
        if (leave.size === 0) return undefined;
        const kept = (list: Shared) => list.filter(({ key }) => !leave.has(key));
        return [kept(ourList), kept(theirList)] as const;
      };
      // The fourth case's rest after its copy: where the fourth case matches a character a writer
      // typed to the replacing writer's copy of a character that was deleted, the page carries
      // that writer's later characters, those after the last it matched, right after that copy,
      // wherever it stands, and a character of the replacing writer beside the copy may then
      // stand after them, or they after it. The copy is that of a deleted letter, or, where the
      // fourth case matched a collected item, the item main holds right after the writer's run
      // in the run with no structural edit.
      const restAfterCopy = (ourList: Shared, theirList: Shared) => {
        if (without === "the fourth case's rest after its copy") return undefined;
        const order = keyed(bare, bare.reads.get(surface) ?? []).map(({ name }) => name);
        const held = new Set(named.map(({ name }) => name));
        for (const writer of ["Bob", "Carol"] as const) {
          const paired = head.record.filter(
            (entry) =>
              entry.case === "fourth" &&
              writerOf(entry.name) === writer &&
              order.includes(entry.name) &&
              !held.has(entry.name)
          );
          if (paired.length === 0) continue;
          const last = paired.reduce((one, other) =>
            order.indexOf(other.name) > order.indexOf(one.name) ? other : one
          );
          const rest = (name: string) =>
            writerOf(name) === writer &&
            !mainNames.has(name) &&
            order.indexOf(name) > order.indexOf(last.name);
          let after = order.indexOf(last.name) + 1;
          while (after < order.length && writerOf(order[after]) === writer) after++;
          while (after < order.length && !mainNames.has(order[after])) after++;
          const anchors = new Set([
            ...head.deletedNames,
            ...(after < order.length ? [order[after]] : []),
          ]);
          const q = ourList.findIndex(({ name }) => rest(name));
          if (q < 0) continue;
          let r = 0;
          while (q + r < ourList.length && rest(ourList[q + r].name)) r++;
          const first = read.findIndex(({ id }) => id === ourList[q].token.id);
          const copied = read[first - 1];
          const copiedName = copied === undefined ? undefined : head.nameOf(copied.id);
          const keys = ourList.slice(q, q + r).map(({ key }) => key);
          const at = keys.map((key) => theirList.findIndex((each) => each.key === key));
          if (
            copiedName === undefined ||
            !mainNames.has(copiedName) ||
            !anchors.has(copiedName) ||
            bareLook(copied.look) !== last.letter ||
            ourList.slice(q, q + r).some(({ token }, k) => read[first + k]?.id !== token.id) ||
            ourList.slice(q + r).some(({ name }) => rest(name)) ||
            at.some((each, k) => each < 0 || (k > 0 && each < at[k - 1]))
          )
            continue;
          const kept = (list: Shared) => list.filter(({ key }) => !keys.includes(key));
          return [kept(ourList), kept(theirList)] as const;
        }
        return undefined;
      };
      let [ourList, theirList]: readonly [Shared, Shared] = [ours, base];
      const used: string[] = [];
      if (!same(base)) {
        const swaps = swapped(base);
        if (swaps.used.length > 0) {
          theirList = swaps.out;
          used.push(...swaps.used);
        }
        for (const [label, step] of [
          ["a carried item beside rewritten letters", besideRewritten],
          ["the fourth case's rest after its copy (worse than main)", restAfterCopy],
        ] as const) {
          if (text(ourList) === text(theirList)) break;
          const next = step(ourList, theirList);
          if (next === undefined) continue;
          [ourList, theirList] = next;
          used.push(label);
        }
      }
      const judgedAtMain = ({ key, name }: Shared[number]) => copy(name) && unplaced.has(key);
      return {
        base,
        holds: text(ourList) === text(theirList),
        judgedAtMain,
        ours,
        placedAmongCopy,
        same,
        used,
      };
    };
    // The widened thirteenth case's letters, at the place the either-side case gives them: of a
    // name Bob or Carol typed or a move wrote again that the head reads more often than the run
    // with no structural edit, the copies over that run's count may be any of those that stand
    // beside a letter an editor rewrite around Bob's break wrote again or his Undo restored.
    // Each choice of them is a set of the head's tokens to leave out, those main reads tried last.
    const thirteenthDrops = () => {
      if (without === "the thirteenth case's places") return [];
      const named = keyed(head, read);
      const atMain = new Set((main.reads.get(surface) ?? []).map(({ id }) => id));
      const bareCounts = countsOf(
        keyed(bare, bare.reads.get(surface) ?? []).map(({ name }) => name)
      );
      const again = (token: Token | undefined) => {
        const name = token === undefined ? undefined : head.nameOf(token.id);
        return name !== undefined && writtenAgain(head, name);
      };
      const choose = (ids: readonly string[], size: number): string[][] =>
        size === 0
          ? [[]]
          : ids.flatMap((id, at) =>
              choose(ids.slice(at + 1), size - 1).map((rest) => [id, ...rest])
            );
      let drops: string[][] = [[]];
      for (const [name, count] of countsOf(named.map(({ name }) => name))) {
        const over = count - (bareCounts.get(name) ?? 0);
        const counted =
          writerOf(name) === "Bob" ||
          writerOf(name) === "Carol" ||
          (head.edited.get(name) ?? []).some((kind) => kind.startsWith("move by"));
        if (over <= 0 || !counted) continue;
        const beside = named
          .filter(
            (each) => each.name === name && (again(read[each.at - 1]) || again(read[each.at + 1]))
          )
          .map(({ token }) => token.id)
          .sort((one, other) => Number(atMain.has(one)) - Number(atMain.has(other)));
        const choices = choose(beside, Math.min(over, beside.length));
        // Past this many choices the order blocks.
        drops = drops.flatMap((drop) => choices.map((ids) => [...drop, ...ids])).slice(0, 1_000);
      }
      return drops.filter((drop) => drop.length > 0);
    };
    // The comparison with the run with no structural edit, through the stated place cases: as the
    // head reads, and, where the carry placed a twin of a copy letter, again with those twins left
    // out, as main's comparison leaves them, since a twin read first takes its name's key and
    // would hide the copy letter's pairs.
    const passes =
      placedTwins.size === 0 ? [copyTwice] : [copyTwice, new Set([...copyTwice, ...placedTwins])];
    for (const kept of passes) {
      const plain = placesOf(kept);
      const { base, judgedAtMain, ours, placedAmongCopy, same } = plain;
      if (same(base)) {
        const back = (name: string) => copy(name) && guard(name).back;
        if (
          ours.some(({ name }) => back(name)) &&
          !same(placedAmongCopy((name) => copy(name) && !back(name)))
        )
          stated.push("the comeback's order and look");
        continue;
      }
      let used = plain.holds ? plain.used : undefined;
      for (const dropped of used === undefined ? thirteenthDrops() : []) {
        const next = placesOf(new Set([...kept, ...dropped]));
        if (!next.holds) continue;
        used = [...next.used, "the thirteenth case beside rewritten letters"];
        leftOut.push(...dropped.map((id) => `${head.nameOf(id)} ${id}`));
        break;
      }
      if (used !== undefined) {
        stated.push(...used);
        continue;
      }
      findings.push(orderFinding(ours, base, "", judgedAtMain));
      break;
    }
    if (places === undefined && findings.length > 0 && candidates.size > 0) {
      return orderOn(judging, surface, candidates);
    }
    stated.push(...(places?.values() ?? []));
    // Beside a third writer or the typist's Undo, that family leaves the rest as at main: an
    // order finding stands where, of each pair of items whose order differs, each item main
    // holds stands in main's relative order to every other item the head and main both hold,
    // each item main lacks stands at the family's carried place, and that writer's or the
    // Undo's recorded edits touched one of the two items or a neighbour of it in the head.
    if (findings.length > 0 && !head.twoWriters && without !== "the third-writer order") {
      const headPlace = new Map(keyed(head, read).map(({ key }, k) => [key, k]));
      const both = keyed(main, main.reads.get(surface) ?? [])
        .filter(({ key }) => headPlace.has(key))
        .map(({ key }) => key);
      const before = (place: ReadonlyMap<string, number>, one: string, other: string) =>
        (place.get(one) ?? 0) < (place.get(other) ?? 0);
      const inMainOrder = (name: string) => {
        const own = both.filter((key) => key.slice(0, key.lastIndexOf(" ")) === name);
        return (
          own.length > 0 &&
          own.every((one) =>
            both.every((other) => before(headPlace, one, other) === before(mainPlace, one, other))
          )
        );
      };
      // A neighbour vouches for `item` where the page does not carry it and a touch of it
      // vouches for `item`, but never for `other`, the item's own pair.
      const vouches = (token: Token | undefined, item: string, other?: string) => {
        if (token === undefined || carried.has(token.id)) return false;
        const name = head.nameOf(token.id);
        return name !== undefined && name !== other && touchVouches(head, name, item);
      };
      // Whether the third writer's or the Undo's recorded edits touched the item `name`, or a
      // neighbour of it in the head's read other than `other`; the third writer's typing counts
      // for a neighbour.
      const touched = (name: string, other?: string) =>
        without === "the third-writer bound" ||
        head.thirdEdited.has(name) ||
        named.some(
          ({ at, name: each }) =>
            each === name &&
            (vouches(read[at - 1], name, other) || vouches(read[at + 1], name, other))
        );
      // The third-writer family's carried place: in such a seed, a character the page carries
      // can stand away from the place the run with no structural edit gives it, among the
      // characters the third writer or the Undo edited; main loses it, so this is worse than
      // main. It stands only where such a recorded edit touches a neighbour of it in the head
      // that the page does not carry itself.
      const carriedPlace = (name: string) => {
        if (without === "the third writer's carried place") return false;
        const own = named.filter((each) => each.name === name && carried.has(each.token.id));
        return (
          own.length > 0 &&
          own.every(
            ({ at }) =>
              without === "carried places beside any letter" ||
              vouches(read[at - 1], name) ||
              vouches(read[at + 1], name)
          )
        );
      };
      const carriedPlaced = new Set<string>();
      const holds = (item: string) => {
        const name = item.slice(0, item.lastIndexOf(":"));
        if (item.endsWith(":kept")) return inMainOrder(name);
        if (!carriedPlace(name)) return false;
        carriedPlaced.add(name);
        return true;
      };
      const nameOfItem = (item: string) => item.slice(0, item.lastIndexOf(":"));
      const covered = ({ pairs }: Finding) =>
        pairs !== undefined &&
        pairs.length > 0 &&
        pairs.every(
          ([one, other]) =>
            holds(one) &&
            holds(other) &&
            (touched(nameOfItem(one), nameOfItem(other)) ||
              touched(nameOfItem(other), nameOfItem(one)))
        );
      const left = findings.filter((each) => !covered(each));
      if (left.length < findings.length) {
        stated.push("a third writer or the Undo");
        if (carriedPlaced.size > 0) {
          stated.push(
            "a carried character among the third writer's or the Undo's edits (worse than main)"
          );
        }
        return { findings: left, leftOut, stated };
      }
    }
    return { findings, leftOut, stated };
  }

  /**
   * The looks `head` reads on `surface`, paired by their order and the record's names. A look
   * the record gives the letter, the look its writer typed, passes, but for a letter a recorded
   * format change or move of a third writer touched. Else a letter of the copy that main keeps,
   * where no recorded edit of the typist or a third writer keeps it otherwise, is judged against
   * main's look for the item, and every other letter the run with no structural edit keeps
   * against that run's. One that differs passes, in the looks' family, where either letter stands
   * in a run of equal letters, or in a stretch equal to the stretch beside it, in the head's
   * read, that run's or main's, an item main lacks taken into main's read right before the item
   * main holds that follows it in the head's; and blocks elsewhere, as at main where main reads
   * an item judged against that run in the head's look. A break has no look.
   *
   * The carry's write record says only which items a page's carry transaction added, or kept for
   * its run by place. Each item it names must hold, as the write wrote it, the letter, or a break
   * for a break, that one writer the record gives that name gave it, and the writing page must be
   * that writer's, but for an item standing by place for one the write displaced. A name's
   * writers are its typist and each page whose own edit wrote it again. The written mark must be
   * that writer's too, unless its whole written look equals the reference look for that place,
   * or the looks' family lets a look differ there. Its look is then judged as any other.
   */
  function looksOn(judging: Judging, surface: string) {
    const { bare, head, main, without } = judging;
    const read = head.reads.get(surface) ?? [];
    const bareRead = bare.reads.get(surface) ?? [];
    const base = main.reads.get(surface) ?? [];
    const bareAt = new Map(keyed(bare, bareRead).map(({ at, key }) => [key, at]));
    const mainAt = new Map(keyed(main, base).map(({ at, key }) => [key, at]));
    const recordLooks = new Map<string, Set<string>>();
    for (const { look, name } of head.record) {
      recordLooks.set(name, new Set(recordLooks.get(name)).add(look));
    }
    const inRun = (tokens: readonly Token[], k: number) =>
      inEqualStretch(tokens, k, 1, without === "stretch runs" ? 1 : tokens.length);
    const named = keyed(head, read);
    const inMain = (k: number, key: string) => {
      if (without === "looks in main") return false;
      const at = mainAt.get(key);
      if (at !== undefined) return inRun(base, at);
      const next = named.find((each) => each.at === k + 1 && mainAt.has(each.key));
      const m = next === undefined ? undefined : mainAt.get(next.key);
      return m !== undefined && inRun([...base.slice(0, m), read[k], ...base.slice(m)], m);
    };
    const referenceLook = (tokens: readonly Token[], at: number | undefined) =>
      at === undefined ? undefined : tokens[at].look;
    const findings: Finding[] = [];
    const stated: string[] = [];
    let family = 0;
    const wrong = (
      token: Token,
      write: NonNullable<ReturnType<Played["writtenFor"]>>,
      name: string | undefined
    ) =>
      findings.push({
        atMain: false,
        kind: "write",
        reads: `${token.id}, which ${write.page}'s page wrote as ${write.look === undefined ? (write.letter ?? "a break") : describeLook(write.look)}, which the carry's write record names ${name ?? "nothing"}`,
        surface,
      });
    for (const token of read) {
      const write = head.writtenFor(token.id);
      if (write !== undefined && head.nameOf(token.id) === undefined)
        wrong(token, write, undefined);
    }
    for (const { at: k, key, name, token } of named) {
      const write = head.writtenFor(token.id);
      const writers =
        write === undefined
          ? []
          : head
              .writersOf(name)
              .filter(
                (writer) =>
                  writer.letter === write.letter && (write.displaced || writer.page === write.page)
              );
      if (write !== undefined && writers.length === 0) wrong(token, write, name);
      if (token.letter === undefined) continue;
      const guard = guardOf(judging, surface, name);
      const restyled = guard.kinds.some(
        (kind) => kind === "format change" || kind.startsWith("move by")
      );
      const at = mainAt.get(key);
      const copy =
        without !== "copy items against main" &&
        at !== undefined &&
        !head.later.has(name) &&
        guard.kinds.length === 0;
      const [against, j] = copy ? [base, at] : [bareRead, bareAt.get(key)];
      const inFamily =
        without !== "looks in a run" &&
        (inRun(read, k) || (j !== undefined && inRun(against, j)) || inMain(k, key));
      const mark = write?.look === undefined ? undefined : authorshipOf(write.look);
      if (
        write !== undefined &&
        writers.length > 0 &&
        !inFamily &&
        write.look !== referenceLook(against, j) &&
        !writers.some((writer) => writer.mark === mark)
      )
        wrong(token, write, name);
      if (without !== "looks by the record" && !restyled && recordLooks.get(name)?.has(token.look))
        continue;
      if (j === undefined) continue;
      const i = bareAt.get(key);
      if (token.look === referenceLook(against, j)) {
        if (copy && guard.back && i !== undefined && bareRead[i].look !== token.look)
          stated.push("the comeback's order and look");
        continue;
      }
      if (inFamily) {
        family++;
        continue;
      }
      findings.push({
        atMain: !copy && at !== undefined && base[at].look === token.look,
        items: [`${name}:${at === undefined ? "lacked" : "kept"}`],
        kind: "look",
        reads: `${describeLook(token.look)} (${name}), the run with no structural edit ${i === undefined ? "none" : describeLook(bareRead[i].look)}, main ${at === undefined ? "none" : describeLook(base[at].look)}${copy ? ", judged against main" : ""}`,
        surface,
      });
    }
    return { family, findings, stated };
  }

  /**
   * The eighth-case pairs and the checked state `head` reads on `surface` against the record and
   * the run with no structural edit: a pair neither of whose letters stands where that run
   * reads one or both, or both of whose letters stand where its case lets one alone and that run
   * reads one or none; and a checked state other than the record's where that run keeps it;
   * each as at main where main reads it so too.
   */
  function pairsAndCheckedOn({ bare, head, main }: Judging, surface: string): Finding[] {
    const findings: Finding[] = [];
    const pairs = new Map<number, { names: string[]; atLeastOne: boolean }>();
    for (const { name, pair } of head.record) {
      if (pair === undefined) continue;
      const known = pairs.get(pair.index) ?? { atLeastOne: pair.atLeastOne, names: [] };
      known.names.push(name);
      pairs.set(pair.index, known);
    }
    const standing = (played: Played, names: readonly string[]) => {
      const read = new Set((played.reads.get(surface) ?? []).map(({ id }) => played.nameOf(id)));
      return names.filter((name) => read.has(name)).length;
    };
    const off = (state: "neither" | "both", played: Played) =>
      [...pairs.values()].some(({ atLeastOne, names }) => {
        const ours = standing(head, names);
        const theirs = standing(played, names);
        return state === "neither"
          ? ours === 0 && theirs > 0
          : !atLeastOne && ours === names.length && theirs < names.length;
      });
    for (const state of ["neither", "both"] as const) {
      if (!off(state, bare)) continue;
      findings.push({
        atMain: !off(state, main),
        kind: "pair",
        reads: `${state} letter${state === "both" ? "s" : ""} of an eighth-case pair stand${state === "both" ? "" : "s"}`,
        surface,
      });
    }
    const checked = head.checked.get(surface);
    if (checked !== head.aliceChecked && bare.checked.get(surface) === head.aliceChecked) {
      findings.push({
        atMain: main.checked.get(surface) === checked,
        kind: "checked",
        reads: `${checked}, the record ${head.aliceChecked}`,
        surface,
      });
    }
    return findings;
  }

  /**
   * Each surface's findings, the looks in their family, the stated letters, by case, and the
   * head's tokens a stated case leaves out of the order. An item the record names no letter of
   * that stands in for a letter is judged in the order and the looks as that letter.
   */
  function judged(judging: Judging) {
    const findings: Finding[] = [];
    const stated: string[] = [];
    const byContent: string[] = [];
    const leftOut: string[] = [];
    let family = 0;
    for (const surface of judging.head.reads.keys()) {
      const letters = lettersOn(judging, surface);
      const { head } = judging;
      const named = {
        ...judging,
        head: { ...head, nameOf: (id: string) => letters.standIns.get(id) ?? head.nameOf(id) },
      };
      const order = orderOn(named, surface);
      const looks = looksOn(named, surface);
      findings.push(
        ...letters.findings,
        ...order.findings,
        ...looks.findings,
        ...pairsAndCheckedOn(judging, surface)
      );
      stated.push(...letters.stated, ...order.stated, ...looks.stated);
      byContent.push(...letters.byContent.map((line) => `${line}, on ${surface}`));
      leftOut.push(...order.leftOut.map((each) => `${each}, on ${surface}`));
      family += looks.family;
    }
    return { byContent, family, findings, leftOut, stated };
  }

  /**
   * The named findings: order pairs the judge lets through by seed, delivery and the pair's
   * items, each a decided limit with no mechanism of its own. Any other finding of these seeds,
   * or these items on another seed or delivery, still blocks.
   */
  const NAMED_FINDINGS: readonly { seed: number; delivery: string; items: string }[] = [
    { seed: 700, delivery: "its own delivery", items: "c2:lacked" },
    { seed: 700, delivery: '{"before":"nothing","marker":false}', items: "c2:lacked" },
  ];
  /** Whether `finding`, on seed `run` and `delivery`, is a named finding: its exact pair. */
  const isNamedFinding = (run: number | Trace, delivery: string, { items, kind }: Finding) =>
    kind === "order" &&
    NAMED_FINDINGS.some(
      (each) => each.seed === run && each.delivery === delivery && each.items === items?.join(" ")
    );

  /**
   * Plays seed `run`, or a written trace, as the carry writes it, with no structural edit and as
   * main, every run read without `without` where a control takes a reading away, and judges the
   * carry's run from its reads alone: its letters against the record and the run with no
   * structural edit, its order against that run, its copy's items against main, and its looks,
   * pairs and checked state as `judged` says. Each finding blocks, as at main where main reads it
   * too, else worse than main, except a named finding. Under the control "the carry", the run
   * judged is main's.
   */
  async function judgeSeed(run: number | Trace, without?: Without, controls?: Controls) {
    const carryOff = without === "the carry";
    const head = await play(run, carryOff ? "main" : "the carry", without, controls);
    const bare = await play(run, "no structural edit", without, controls);
    const main = carryOff ? head : await play(run, "main", without, controls);
    const found = judged({ bare, head, main, without });
    const { byContent, family, leftOut, stated } = found;
    const deliveryKey = controls === undefined ? "its own delivery" : JSON.stringify(controls);
    const named =
      without === "named findings"
        ? []
        : found.findings.filter((each) => isNamedFinding(run, deliveryKey, each));
    const findings = found.findings.filter((each) => !named.includes(each));
    if (named.length > 0) stated.push("named findings");
    const line = ({ atMain, kind, reads, surface }: Finding) =>
      `${atMain ? "(2) as at main" : "(1) worse than main"}, ${kind}: ${reads}, on ${surface}`;
    const worse = findings.map(line);
    const writers = head.twoWriters ? "two writers" : "Carol or Bob's Undo";
    const families = [...new Set(stated), ...(family > 0 ? ["the looks' family"] : [])].sort();
    const verdict =
      findings.length > 0
        ? findings.some(({ atMain }) => !atMain)
          ? `(b) worse than main, ${writers}`
          : `(c) as at main, ${writers}`
        : families.length > 0
          ? `(f) stated: ${families.join(", ")}, ${writers}`
          : head.failures.length > 0
            ? `(a) as with no structural edit, ${writers}`
            : "pass";
    // A sweep prints each seed's verdict, each finding with the reads it compares, each letter
    // counted by content, and each token a stated case leaves out of the order.
    if (process.env.STRUCTURAL_CARRY_PRINT_SHARED === "1") {
      const name = `seed ${typeof run === "number" ? run : "of a written trace"}`;
      const delivery = [
        controls === undefined ? "its own delivery" : JSON.stringify(controls),
        ...(without === undefined ? [] : [`without ${without}`]),
      ].join(", ");
      console.log(
        `SEED ${name}, ${delivery}, verdict ${verdict}, findings ${findings.length}, looks in the family ${family}, stated ${stated.join(" ") || "none"}`
      );
      for (const each of worse) console.log(`FINDING ${name}, ${delivery}: ${each}`);
      for (const each of findings) {
        if (each.items !== undefined) {
          console.log(`ITEMS ${name}, ${delivery}: ${line(each)} :: ${each.items.join(" ")}`);
        }
      }
      console.log(`REPORTS ${name}, ${delivery}: ${head.reports.join(", ") || "none"}`);
      const edits = [...head.edited].map(([item, kinds]) => `${item}:${kinds.join("+")}`);
      console.log(`EDITED ${name}, ${delivery}: ${edits.join(" ") || "none"}`);
      for (const each of byContent) console.log(`BYCONTENT ${name}, ${delivery}: ${each}`);
      for (const each of leftOut) console.log(`LEFTOUT ${name}, ${delivery}: ${each}`);
      // Surfaces converge, so the reads of the surfaces with a finding print once per distinct
      // set, with the surfaces that read it.
      const readsOn = new Map<string, string[]>();
      for (const surface of new Set(findings.map(({ surface }) => surface))) {
        const lines = (
          [
            ["head", head],
            ["no structural edit", bare],
            ["main", main],
          ] as const
        ).map(
          ([label, played]) =>
            `${label}: ${(played.reads.get(surface) ?? []).map(({ id, look }) => `${id} ${played.nameOf(id) ?? "?"} ${describeLook(look)}`).join(" | ")}`
        );
        const key = lines.join("\n");
        readsOn.set(key, [...(readsOn.get(key) ?? []), surface]);
      }
      for (const [lines, surfaces] of readsOn) {
        for (const line of lines.split("\n")) {
          console.log(`READS ${name}, ${delivery}, on ${surfaces.join(" ")}, ${line}`);
        }
      }
    }
    return {
      bare,
      byContent,
      family,
      findings,
      head,
      leftOut,
      main,
      named,
      stated,
      verdict,
      worse,
    };
  }

  /**
   * A run built by hand for a row that judges written reads: `fields` over a run with no edits,
   * no record, nothing carried and a third writer.
   */
  const stubbed = (fields: Partial<Played>): Played =>
    ({
      around: () => ({ left: undefined, right: undefined }),
      carries: () => new Map(),
      checked: new Map(),
      deletedNames: new Set(),
      edited: new Map(),
      lateDeleted: new Set(),
      later: new Set(),
      movedByDiff: new Set(),
      record: [],
      rewriteOf: () => undefined,
      sameEdit: new Map(),
      separateFrames: false,
      thirdEdited: new Map(),
      twoWriters: false,
      typistDeleted: new Set(),
      unmarked: new Set(),
      unseen: new Set(),
      unseenBy: new Map(),
      writersOf: () => [],
      writtenFor: () => undefined,
      ...fields,
    }) as Played;

  test("seed 1093, its own delivery: Bob types b again where he deleted the seed's b, and Carol's retyped a, which Yjs orders before his b, keeps the alignment from pairing his b with Alice's copy of the deleted one; that copy, in the deleted b's look, stands for his b, which is not carried, so every surface reads as main; with a restored letter's spare taken in its own written look alone, the rule before (a control), his b is carried and reads twice", async () => {
    const read = async (mode: Mode) =>
      [...(await play(1093, mode)).reads].map(
        ([surface, tokens]) =>
          [surface, tokens.map(({ id, look }) => `${id}=${describeLook(look)}`)] as const
      );
    const atMain = await read("main");
    expect(await read("the carry")).toEqual(atMain);
    const restoredLook = DeliberateDeleteLog.prototype.restoredLook;
    const ownLookAlone = spyOn(DeliberateDeleteLog.prototype, "restoredLook").mockImplementation(
      function (this: DeliberateDeleteLog, id) {
        return restoredLook.call(this, id) === undefined ? undefined : this.writtenLook(id);
      }
    );
    try {
      const before = await read("the carry");
      expect(before).not.toEqual(atMain);
      for (const [, tokens] of before) {
        expect(tokens.filter((token) => token.endsWith("=b (by human:bob)"))).toHaveLength(2);
      }
    } finally {
      ownLookAlone.mockRestore();
    }
  });

  const windowSeeds = seedRuns("STRUCTURAL_CARRY", 60, [...STATED.map(([run]) => run), ...PINNED]);
  for (const run of windowSeeds) {
    test(`seed ${run}`, async () => {
      const { bare, family, head, stated, verdict, worse } = await judgeSeed(run);
      results.push({
        cases: head.cases,
        comebacks: head.comebacks,
        failures: head.failures,
        family,
        rewrites: head.rewrites,
        seed: run,
        size: head.size,
        stated,
        verdict,
        worse,
      });
      const report = [
        ...head.report,
        `verdict: ${verdict}`,
        ...worse.map((each) => `blocks: ${each}`),
        ...(head.backDisagree.length > 0
          ? [`the fit and identity read back differently: ${head.backDisagree.join(", ")}`]
          : []),
        ...(bare.goneDisagree.length > 0
          ? [
              `the run with nothing replaced and the checker read gone differently: ${bare.goneDisagree.join(", ")}`,
            ]
          : []),
      ];
      expect(head.spareFaults, report.join("\n")).toEqual([]);
      expect(head.refusalFaults, report.join("\n")).toEqual([]);
      expect(
        [...head.reads].flatMap(([surface, read]) =>
          head.laterLost(read).map((id) => `${id} lost on ${surface}`)
        ),
        report.join("\n")
      ).toEqual([]);
      expect(worse.length > 0 ? [...head.failures, ...worse] : [], report.join("\n")).toEqual([]);
    });
  }

  /**
   * The marker-off mode: each reconnect reads its answer from a server process that writes no
   * marker, with nothing before the answer and no drop, and no other delivery. Seeds :bun_test
   * runs past its count in it (`seedRuns`): 278, whose marker-off row reads the replacing
   * writer's mark loss under that limit. The saw generator's marker-off seeds run
   * only in :bun_test, in no sweep.
   */
  const UNMARKED_PINNED: readonly number[] = [278];
  // A seed in which no page reconnects reads no answer, so no marker changes it.
  const unmarkedSeeds = seedRuns("STRUCTURAL_CARRY", 60, [
    ...STATED.map(([run]) => run),
    ...PINNED,
    ...UNMARKED_PINNED,
  ]).filter((run) => {
    const { carolSees, via } = drawTrace(run);
    return via === "a reconnect" || carolSees === "neither";
  });
  for (const run of unmarkedSeeds) {
    test(`seed ${run}, a reconnect whose answer ygo cuts into messages, with nothing before it, from a server process that writes no marker: his window holds that answer to its SyncStep2 and reads each message alone with no carry for an element it deletes, no letter Alice typed after her edit is lost, and the judge finds nothing that blocks`, async () => {
      const { head, verdict, worse } = await judgeSeed(run, undefined, NO_MARKER);
      const report = [...head.report, `verdict: ${verdict}`].join("\n");
      // main never deletes a letter Alice typed after her edit, so each one lost is worse.
      expect(
        [...head.reads].flatMap(([surface, read]) =>
          head.laterLost(read).map((id) => `${id} lost on ${surface}`)
        ),
        report
      ).toEqual([]);
      expect(worse, report).toEqual([]);
    });
  }
  test("seeds 496, which :bun_test's marker-off rows run, and 1494, which the no-marker sweep's run, each a reconnect whose answer ygo cuts into messages, with nothing before it, from a server process that writes no marker, read nothing worse than main; with the window's reading of that answer lifted and the carry of a message read alone planned for an element whose copy an earlier message of that answer brought (a control), each reads otherwise, under the stated cases", async () => {
    for (const [run, control] of [
      [496, "(f)"],
      [1494, "(f)"],
    ] as const) {
      expect(drawTrace(run).via).toBe("a reconnect");
      const held = await judgeSeed(run, undefined, NO_MARKER);
      expect(held.worse.filter((each) => each.startsWith("(1)"))).toEqual([]);
      let looks: unknown[] = [];
      let verdict = "";
      await withoutTheWindowsReading(() =>
        withoutTheUnmarkedRule(async () => {
          const judged = await judgeSeed(run, undefined, NO_MARKER);
          ({ verdict } = judged);
          looks = looksOf(judged.head);
        })
      );
      expect([looks, verdict.slice(0, 3)]).not.toEqual([
        looksOf(held.head),
        held.verdict.slice(0, 3),
      ]);
      expect(verdict.slice(0, 3)).toBe(control);
    }
  });

  for (const [run, without, before] of STATED) {
    test(`seed ${run}${before === undefined ? "" : `, with ${before} before the answer,`} needs ${without}: without it, the carry's run misses the trace further`, async () => {
      const head = await play(run, "the carry", undefined, { before });
      const control = await play(run, "the carry", without, { before });
      const further = [...control.misses].filter(
        ([miss, size]) => size > (head.misses.get(miss) ?? 0)
      );
      const spared = control.spareFaults.filter((each) => !head.spareFaults.includes(each));
      expect([...further, ...spared], head.report.join("\n")).not.toEqual([]);
      if (without in head.cases) expect(head.cases[without as keyof Cases]).toBeGreaterThan(0);
    });
  }

  test("a letter the carry left out through the unlike pool stands where her copy holds it by item or a decided case lets it go, never by the authored-letter allowance: seed 85's drop, held by item, and seed 225's, which Carol's fourth case lets go, are no faults, and without that case seed 225's is; read as through unlike, seed 1423's authored letter is a fault and seed 16's held letter is not", async () => {
    const held = await play(85, "the carry");
    expect((carryWork.spared ?? []).map(({ pool }) => pool)).toEqual(["unlike"]);
    expect(held.spareFaults).toEqual([]);
    const carols = await play(225, "the carry");
    expect((carryWork.spared ?? []).map(({ pool }) => pool)).toEqual(["unlike"]);
    expect(carols.spareFaults).toEqual([]);
    expect((await play(225, "the carry", "Carol's fourth case's spare")).spareFaults).toEqual([
      "Carol's c0 at clock 1, through unlike",
    ]);
    // The control reads every drop of the seed as one through `unlike`, whatever pool took it.
    expect((await play(1423, "the carry")).spareFaults).toEqual([]);
    expect((await play(1423, "the carry", "unlike pool")).spareFaults).toEqual([
      "Bob's t0 at clock 7, through unlike",
    ]);
    expect((await play(16, "the carry")).spareFaults).toEqual([]);
    expect((await play(16, "the carry", "unlike pool")).spareFaults).toEqual([]);
  });

  const CUT_ANSWER_SEEDS = [989, 1388] as const;
  for (const run of CUT_ANSWER_SEEDS) {
    test(`seed ${run}, a reconnect whose answer ygo cuts into messages, with nothing before it, reads as the answer in one frame, and no letter Bob deleted comes back: his deletion log records the series' messages once, as the series so far; recorded as each message comes (a control), a letter he deleted comes back, under the second case's comeback`, async () => {
      const looks = (played: Played) =>
        [...played.reads].map(([surface, read]) => [surface, read.map(({ look }) => look)]);
      const back = (failures: readonly string[]) =>
        failures.some((failure) => failure.startsWith("a letter Bob deleted is back"));
      const cut = { before: "nothing" } as const;
      const one = await play(run, "the carry", undefined, { ...cut, answer: "in one frame" });
      expect(looks(await play(run, "the carry", undefined, cut))).toEqual(looks(one));
      const head = await judgeSeed(run, undefined, cut);
      expect([back(head.head.failures), head.worse]).toEqual([false, []]);
      const holds = spyOn(AnswerSeries.prototype, "holdsRecord").mockReturnValue(false);
      try {
        expect(looks(await play(run, "the carry", undefined, cut))).not.toEqual(looks(one));
        const control = await judgeSeed(run, undefined, cut);
        expect([back(control.head.failures), control.verdict.slice(0, 3)]).toEqual([true, "(f)"]);
      } finally {
        holds.mockRestore();
      }
    });
    test(`seed ${run}, a reconnect whose answer ygo cuts into messages, with nothing before it, from a server process that writes no marker: no series runs, each message reads alone, and every surface reads as at main`, async () => {
      const looks = (played: Played) =>
        [...played.reads].map(([surface, read]) => [surface, read.map(({ look }) => look)]);
      const main = await play(run, "main", undefined, NO_MARKER);
      expect(looks(await play(run, "the carry", undefined, NO_MARKER))).toEqual(looks(main));
    });
  }

  /** Each surface's looks of the unit in `played`, one string per surface. */
  const looksOf = (played: Played) =>
    [...played.reads].map(([surface, read]) => [
      surface,
      read.map(({ look }) => describeLook(look)).join("|"),
    ]);
  /** Each surface's items of the unit in `played`, one string of ids per surface. */
  const itemsOf = (played: Played) =>
    [...played.reads].map(([surface, read]) => [surface, read.map(({ id }) => id).join(" ")]);
  const onEvery = (played: Played, looks: string) =>
    [...played.reads.keys()].map((surface) => [surface, looks]);
  const BREAK = '<hardbreak[["isInline",false]]>';
  const LIVE =
    "with Alice's writes reaching Bob one frame each, live, outside any window (separate frames)";
  const ONLINE = { via: "separate frames" } as const;

  test(`seed 1439, ${LIVE}, reads a break, ddda a d b, a break, a d: Bob's break follows Alice's b, as his page held them, since a carried break follows the letter before it in the element the page held before the paste, and her b, typed in a frame before her move, stood there; Alice's a typed after her move, an item the carry did not place, stands in main's order among the copy's letters, as main reads it, and the break, which the run with no structural edit reads after that a and before the seed's d o5, keeps that run as its reference and stands under a carried hard break after Alice's earlier letter, worse than main, and nothing blocks; judged against that run, as before (a control), the order blocks as at main; with nothing before the answer, in one frame, the break stands before d b d, one letter off its place (a control)`, async () => {
    const head = await judgeSeed(1439, undefined, ONLINE);
    const seed = (letter: string) => `${letter} (by human:seed)`;
    const alice = (letter: string) => `${letter} (by human:alice)`;
    const before = [BREAK, alice("d"), seed("d"), seed("d"), alice("a"), seed("a")];
    expect(looksOf(head.head)).toEqual(
      onEvery(head.head, [...before, seed("d"), alice("b"), BREAK, alice("a"), seed("d")].join("|"))
    );
    expect(head.verdict).toBe(
      "(f) stated: a carried hard break after Alice's earlier letter (worse than main), fourth, two writers"
    );
    const unplaced = await judgeSeed(1439, "unplaced items against main", ONLINE);
    expect(unplaced.verdict).toBe("(c) as at main, two writers");
    expect(unplaced.findings.map(({ items, kind }) => `${kind} ${items}`)).toContain(
      "order o5:kept"
    );
    const control = await judgeSeed(1439, undefined, { before: "nothing" });
    expect(looksOf(control.head)).toEqual(
      onEvery(control.head, [...before, BREAK, seed("d"), alice("b"), seed("d")].join("|"))
    );
    expect(control.verdict).toBe(
      "(f) stated: a carried hard break one letter off its place (worse than main), fourth, two writers"
    );
  });
  test(`seed 1366, ${LIVE}, reads as at main, the letter Bob typed again lost (v34's spare: the replacing writer's text holds only an equal letter in other marks that the alignment matched to another writer's letter), and the spare check names that drop through unlike, which her copy does not hold by item; with nothing before the answer, in one frame, every surface reads as the seed's own delivery, which his window holds into one frame, and the spare check names no drop (a control)`, async () => {
    const head = await judgeSeed(1366, undefined, ONLINE);
    const main = await play(1366, "main", undefined, ONLINE);
    expect(looksOf(head.head)).toEqual(looksOf(main));
    expect(head.head.spareFaults).toEqual(["Bob's t0 at clock 19, through unlike"]);
    const control = await judgeSeed(1366, undefined, { before: "nothing" });
    expect(looksOf(control.head)).toEqual(looksOf((await judgeSeed(1366)).head));
    expect(control.head.spareFaults).toEqual([]);
    expect(control.verdict).toBe("(f) stated: fourth, two writers");
  });
  test(`seed 1433, ${LIVE}, reads as at main, a letter Bob deleted back (v34's character written again: a letter of the replacing writer that the alignment matched stands between the two neighbours the page places it from, letters his break's edits wrote again, so its place is not certain), which the generated check files under the equal neighbour, whose check names a comeback with no refusal; with nothing before the answer, in one frame, that letter stays deleted, and the check names no comeback (a control), and the read stands under the equal letters' family, worse than main`, async () => {
    const head = await judgeSeed(1433, undefined, ONLINE);
    const main = await play(1433, "main", undefined, ONLINE);
    expect(looksOf(head.head)).toEqual(looksOf(main));
    expect(head.head.refusalFaults).toEqual([
      "o3 comes back, and the plan refused no delete of it",
    ]);
    const control = await judgeSeed(1433, undefined, { before: "nothing" });
    const bob = (letter: string) => `${letter} (by human:bob)`;
    const alice = (letter: string) => `${letter} (by human:alice)`;
    const strong = ["d (by human:alice, strong)", "d (emphasis, by human:alice, strong)"];
    expect(looksOf(head.head)).toEqual(
      onEvery(
        head.head,
        [
          bob("d"),
          alice("a"),
          alice("b"),
          "d (by human:alice, strong)",
          ...strong,
          alice("d"),
          bob("d"),
        ].join("|")
      )
    );
    expect(looksOf(control.head)).toEqual(
      onEvery(control.head, [bob("d"), alice("a"), alice("b"), ...strong, bob("d")].join("|"))
    );
    expect(control.head.refusalFaults).toEqual([]);
    expect(control.verdict).toBe(
      "(f) stated: the equal letters' family (worse than main), two writers"
    );
  });
  test("seed 1466 records Bob's deletes by item: his delete of his second break by offset took, in his document, the seed's break beside it, so his view keeps break 0 and break 1, 2:4 and 2:11, and no seed break; his page carries both, his own inserts, each kept by item, and the seed reads as at main but for a carried break one letter off its place; with the record read by place (a control), his view names 2:11 the seed's break, the record allows no seed break, and the seed blocks as worse than main on every surface, on that break", async () => {
    const judged = await judgeSeed(1466);
    expect(judged.head.breakNames).toEqual(["break 0", "break 1"]);
    for (const surface of judged.head.reads.keys()) {
      const read = judged.head.reads.get(surface) ?? [];
      expect([...judged.head.carries(read)]).toEqual([
        ["2:13", "2:4"],
        ["2:15", "2:11"],
      ]);
      expect([...judged.head.ownInserts(read)]).toEqual(["2:13", "2:15"]);
    }
    expect(judged.verdict).toBe(
      "(f) stated: a carried hard break one letter off its place (worse than main), Carol or Bob's Undo"
    );
    const control = await judgeSeed(1466, "nodes by place");
    const surfaces = [...judged.head.reads.keys()];
    expect([control.head.breakNames, control.verdict]).toEqual([
      ["break 0", "break"],
      "(b) worse than main, Carol or Bob's Undo",
    ]);
    expect(
      control.findings.flatMap(({ atMain, kind, surface }) =>
        atMain ? [] : [`${kind} ${surface}`]
      )
    ).toEqual(surfaces.flatMap((surface) => [`extra ${surface}`, `write ${surface}`]));
    expect(control.worse.filter((each) => each.startsWith("(1) worse than main, extra"))).toEqual(
      surfaces.map(
        (surface) =>
          `(1) worse than main, extra: the seed's ${BREAK} 1, the record allows 0, the stated cases 0 more, main reads 0, on ${surface}`
      )
    );
  });
  test("seed 4, a reconnect whose socket first drops after the answer's first part, with Alice's batch before that answer, which his window holds and the drop drops, so the next answer brings it, reads a b a b b, a break, c c, a break on every surface, as the answer in one frame after the same batch, which the generated check judges as at main; with the series begun at each page's SyncStep1 (a control), the batch reads as parts of the answer, and the break at the end stands three times, which it judges worse than main; with the close releasing the batch his window held, each frame read alone (a control), as before a close dropped it, Carol's a b and the break at the end are lost and the seed's a stands: a b a b, a break, c c, unlike the answer in one frame, and the lost break, which no carry wrote, blocks as at main", async () => {
    expect([beforeTheAnswerOf(4), dropsFirstOf(4)]).toEqual(["the last batch's updates", true]);
    const head = await judgeSeed(4);
    const seed = (letter: string) => `${letter} (by human:seed)`;
    const alice = (letter: string) => `${letter} (by human:alice)`;
    const carol = (letter: string) => `${letter} (by human:carol)`;
    const text = [
      alice("a"),
      seed("b"),
      carol("a"),
      carol("b"),
      seed("b"),
      BREAK,
      alice("c"),
      seed("c"),
    ];
    expect(looksOf(head.head)).toEqual(onEvery(head.head, [...text, BREAK].join("|")));
    expect(looksOf(head.head)).toEqual(
      looksOf(await play(4, "the carry", undefined, { answer: "in one frame" }))
    );
    expect(head.verdict).toBe("(f) stated: the second case's comeback, Carol or Bob's Undo");
    const control = await withTheSeriesFromTheSyncStep1(() => judgeSeed(4));
    expect(looksOf(control.head)).toEqual(
      onEvery(control.head, [...text, BREAK, BREAK, BREAK].join("|"))
    );
    expect(control.verdict).toBe("(b) worse than main, Carol or Bob's Undo");
    const released = await withTheCloseReleasing(() => judgeSeed(4));
    expect(looksOf(released.head)).toEqual(
      onEvery(
        released.head,
        [alice("a"), seed("b"), seed("a"), seed("b"), BREAK, alice("c"), seed("c")].join("|")
      )
    );
    expect(released.verdict).toBe("(c) as at main, Carol or Bob's Undo");
    expect(released.findings.map(({ items, kind }) => `${kind} ${items}`)).toContain(
      "lost break 1:lacked"
    );
    for (const read of released.head.reads.values()) {
      expect(read.some(({ id }) => released.head.nameOf(id) === "break 1")).toBe(false);
    }
  });

  test("seed 72, with its own delivery, nothing before the answer, no drop and the marker, reads a a a a a, a break, a on every surface, in the seed's look, Alice's three times, the seed's, then the seed's after the break, item for item as the answer in one frame, the copy 2:20 of the letter Bob deleted back; with Yjs's format cleanup after the answer's first part unrecorded as part of that part (a control), every surface reads a a a a, a break, a, the copy 2:20 deleted, unlike the answer in one frame", async () => {
    expect([beforeTheAnswerOf(72), dropsFirstOf(72)]).toEqual(["nothing", false]);
    const seed = "a (by human:seed)";
    const alice = "a (by human:alice)";
    const one = await play(72, "the carry", undefined, { answer: "in one frame" });
    const head = await judgeSeed(72);
    expect(looksOf(head.head)).toEqual(
      onEvery(head.head, [seed, alice, alice, alice, seed, BREAK, seed].join("|"))
    );
    expect(looksOf(head.head)).toEqual(looksOf(one));
    expect(itemsOf(head.head)).toEqual(onEvery(head.head, "2:12 2:15 2:16 2:17 2:20 2:22 2:26"));
    expect(itemsOf(head.head)).toEqual(itemsOf(one));
    expect(head.verdict).toBe("pass");
    const unrecorded = spyOn(AnswerSeries.prototype, "recordsFormatCleanup").mockReturnValue(false);
    try {
      const control = await judgeSeed(72);
      expect(looksOf(control.head)).toEqual(
        onEvery(control.head, [seed, alice, alice, alice, BREAK, seed].join("|"))
      );
      expect(looksOf(control.head)).not.toEqual(looksOf(one));
      expect(itemsOf(control.head)).toEqual(onEvery(control.head, "2:12 2:15 2:16 2:17 2:22 2:26"));
    } finally {
      unrecorded.mockRestore();
    }
  });

  test("a drop through unlike of the letter Bob typed again stands only under the retyped case: in seed 1088, where he typed it at the place of the letter he deleted and that letter stands there in its look in her copy, such a drop is no fault; read with his letter elsewhere, it is", async () => {
    // The control adds the drop itself: no seed's carry drops the letter typed again there.
    expect((await play(1088, "the carry", undefined, { dropT0: true })).spareFaults).toEqual([]);
    expect((await play(1088, "the carry", "retyped", { dropT0: true })).spareFaults).toEqual([
      expect.stringMatching(/^Bob's t0 at clock \d+, through unlike$/),
    ]);
  });

  test("in seed 24 Alice's a typed after her edit beside her copy of the a Bob deleted has a right origin, so no eighth-case form lets it go: a carry that took it for the copy and deleted it loses her item, and the seed fails", async () => {
    const head = await play(24, "the carry");
    const read = head.reads.get("server") ?? [];
    // 3:41, the last item Alice wrote, is her a typed after her edit. The case of the a Bob
    // deleted keeps her copy of it, and y-prosemirror's diff gave her a its look by place, so
    // only her item tells the two apart.
    const later = read.find(({ id }) => id === "3:41");
    if (later === undefined) throw new Error("seed 24 reads no later a of Alice's");
    expect(later.letter).toBe("a");
    expect(Math.max(...read.map(({ id }) => Number(id.split(":")[1])))).toBe(41);
    expect(head.laterLost(read)).toEqual([]);
    expect(head.laterLost(read.filter((token) => token !== later))).toEqual(["3:41"]);
  });

  test("at a text's end the eighth case lets Alice's later letter go by its item alone: in xya, the seed text authored, Bob deletes the last a; Alice, stale, deletes it too, then Tabs and types a at the end, in one merged frame; y-prosemirror writes her a before her copy's closing format item, its right origin, so the carry keeps it and the trace passes; a read without it blocks, where the end read by place, as before, passes it", async () => {
    const trace: Trace = {
      alice: { after: [{ at: 2, letter: "a" }], before: [{ deletes: 2 }] },
      author: SEED_AUTHOR,
      bob: [{ at: 2, kind: "delete", length: 1 }],
      clients: CLIENT_ORDERS[0],
      order: "the typing first",
      relay: "sender",
      unitText: "xya",
      via: "one merged frame",
    };
    const { head, verdict } = await judgeSeed(trace);
    expect(verdict, head.report.join("\n")).toBe("pass");
    const read = head.reads.get("server") ?? [];
    expect(read.map(({ letter }) => letter).join("")).toBe("xya");
    const hers = read[2];
    expect(hers.id.split(":")[0]).toBe(String(CLIENT_ORDERS[0].alice));
    expect(head.laterLost(read)).toEqual([]);
    const lost = read.slice(0, 2);
    expect(head.fitsRead(lost)).toBe(false);
    expect(head.laterLost(lost)).toEqual([hers.id]);
    const byPlace = await play(trace, "the carry", "end by item");
    expect(byPlace.fitsRead(lost)).toBe(true);
    expect(byPlace.laterLost(lost)).toEqual([]);
  });

  test("seed 1227's kept twins, the two d's Bob deleted next to one another, come back whole, as at main: with one of them lost the read does not fit", async () => {
    const head = await play(1227, "the carry");
    const read = head.reads.get("server") ?? [];
    // 3:14 and 3:15 are Alice's copies of the two d's.
    const twins = read.filter(({ id }) => id === "3:14" || id === "3:15");
    expect(twins.map(({ letter }) => letter)).toEqual(["d", "d"]);
    expect(head.fitsRead(read)).toBe(true);
    for (const twin of twins) {
      expect(head.fitsRead(read.filter((token) => token !== twin))).toBe(false);
    }
  });

  /** The names of the letters `judged`'s head loses on the server where it reads `read` there. */
  const lostOn = (judged: Awaited<ReturnType<typeof judgeSeed>>, read: readonly Token[]) =>
    lettersOn({ ...judged, head: { ...judged.head, reads: new Map([["server", read]]) } }, "server")
      .findings.filter(({ kind }) => kind === "lost")
      .map(({ reads }) => reads.slice(0, reads.indexOf(",")));

  test("seed 100 loses the break Bob typed under the collected-items limit, which its replacing transaction's collected struct names, a stated case; without that limit the record needs the break, which the run with no structural edit keeps, so the loss blocks; seeds 182 and 575 have their break carried by item, and 182 read without its carried break loses it", async () => {
    const named = await judgeSeed(100);
    expect(named.worse).toEqual([]);
    expect(named.stated).toContain("collected items");
    expect(named.head.cases["collected items"]).toBeGreaterThan(0);
    const control = await judgeSeed(100, "collected items");
    const name = control.bare.nameOf("3:1");
    expect(name).toStartWith("break ");
    expect(
      control.findings.flatMap(({ kind, reads, surface }) =>
        kind === "lost" ? [`${surface} ${reads.slice(0, reads.indexOf(","))}`] : []
      )
    ).toEqual([...control.head.reads.keys()].map((surface) => `${surface} ${name}`));
    for (const [run, own] of [
      [182, "4:0"],
      [575, "2:0"],
    ] as const) {
      const carried = await judgeSeed(run);
      expect(carried.worse).toEqual([]);
      const server = carried.head.reads.get("server") ?? [];
      expect([...carried.head.carries(server).values()]).toContain(own);
    }
    const judged = await judgeSeed(182);
    const server = judged.head.reads.get("server") ?? [];
    const carried = [...judged.head.carries(server)].find(([, own]) => own === "4:0")?.[0];
    expect(lostOn(judged, server)).toEqual([]);
    expect(
      lostOn(
        judged,
        server.filter(({ id }) => id !== carried)
      )
    ).toEqual(["break 2"]);
  });

  /**
   * How the server's read of `run` as the carry writes it fits the trace, judged without
   * `without`, where the carry's record holds no write of a hard break of Bob's, as for a carry
   * that dropped it: as it reads, and with the break of his that his page's carry wrote taken out.
   */
  async function carriedBreakFits(run: number | Trace, without?: Without) {
    const head = await play(run, "the carry", without, { before: "nothing", dropBreaks: true });
    const read = head.reads.get("server") ?? [];
    const carried = [...head.carries(read).keys()].find(
      (id) => read.find((token) => token.id === id)?.letter === undefined
    );
    if (carried === undefined) {
      throw new Error(`${JSON.stringify(run)} reads no carried break of Bob's`);
    }
    return {
      dropped: head.fitsRead(read.filter(({ id }) => id !== carried)),
      read: head.fitsRead(read),
    };
  }

  test("the collected-items limit lets a break of Bob's go only where a copy break is free for it: in seed 214, with nothing before the answer, Bob kept the seed's break, so his own, which the carry wrote, has none, and a carry that dropped it misses the trace; the excuse without that bound would pass it", async () => {
    expect((await carriedBreakFits(214)).dropped).toBe(false);
    expect((await carriedBreakFits(214, "collected uncapped")).dropped).toBe(true);
  });

  test("the collected-items limit lets no more of Bob's breaks go than copy breaks are free, though an alignment could pair them: in a, a break and b, Bob puts a break after a, beside the seed's, which he keeps, unseen; Alice types c at the start and Tabs, in one merged frame through the room, which brings his page a collected struct; his break could pair with her copy's in place of the seed's, but his page carries it, and a read without it misses the trace under the cap alone, where the limit with the pairing alone passes it", async () => {
    const trace: Trace = {
      alice: { after: [], before: [{ at: 0, types: "c" }] },
      author: SEED_AUTHOR,
      bob: [{ at: 1, kind: "break" }],
      clients: CLIENT_ORDERS[0],
      order: "the typing first",
      relay: "room",
      unitText: "a\nb",
      via: "one merged frame",
    };
    expect(await carriedBreakFits(trace)).toEqual({ dropped: false, read: true });
    expect((await carriedBreakFits(trace, "collected pairing only")).dropped).toBe(true);
  });

  test("the collected-items limit lets no break of Bob's go that no alignment can pair, nor where he kept every copy break: in a, a break and b, Bob keeps the break and puts another after b, unseen; Alice types c at the start and Tabs, in one merged frame through the room, which brings his page a collected struct; his page carries his break, and a read without it misses the trace under the pairing alone and under the cap alone, where the limit with neither, as before, passes it", async () => {
    const trace: Trace = {
      alice: { after: [], before: [{ at: 0, types: "c" }] },
      author: SEED_AUTHOR,
      bob: [{ at: 3, kind: "break" }],
      clients: CLIENT_ORDERS[0],
      order: "the typing first",
      relay: "room",
      unitText: "a\nb",
      via: "one merged frame",
    };
    expect(await carriedBreakFits(trace)).toEqual({ dropped: false, read: true });
    expect((await carriedBreakFits(trace, "collected pairing only")).dropped).toBe(false);
    expect((await carriedBreakFits(trace, "collected cap only")).dropped).toBe(false);
    expect((await carriedBreakFits(trace, "collected uncapped")).dropped).toBe(true);
  });

  test("the collected-items limit lets a break of Bob's go only where an optimal alignment of his text against the copy can pair it with a copy break: in a, b and a break, Bob deletes the break and puts one at the start, unseen; Alice types c at the end and Tabs, in one merged frame through the room, which brings his page a collected struct; forcing his break onto her copy's leaves one pair of two, so his page carries it, though the copy's break is free, and a read without it blocks, where the limit capped alone, as before, passes it", async () => {
    const trace: Trace = {
      alice: { after: [], before: [{ at: 3, types: "c" }] },
      author: SEED_AUTHOR,
      bob: [
        { at: 2, kind: "delete", length: 1 },
        { at: 0, kind: "break" },
      ],
      clients: CLIENT_ORDERS[0],
      order: "the typing first",
      relay: "room",
      unitText: "ab\n",
      via: "one merged frame",
    };
    expect(await carriedBreakFits(trace)).toEqual({ dropped: false, read: true });
    expect((await carriedBreakFits(trace, "collected cap only")).dropped).toBe(true);
  });

  test("the collected-items limit aligns his text against the copy as his twin holds it after the frame, as his page's carry does: in a, a break and b, Bob, unseen, deletes the break and puts one at the end; Carol, who has his edits, types x between a and b, which reaches him; Alice, who saw neither, Tabs and types x after her break, in one merged frame; against a, the break, x and b, his a, x and b pair three times, and twice with his break on hers, so his page carries it and a read without it misses the trace, where the limit against her copy as her Tab wrote it, as before, passes it", async () => {
    const trace: Trace = {
      alice: { after: [{ at: 2, letter: "x" }], before: [] },
      author: SEED_AUTHOR,
      bob: [
        { at: 1, kind: "delete", length: 1 },
        { at: 2, kind: "break" },
      ],
      carol: { at: 1, text: "x" },
      clients: CLIENT_ORDERS[0],
      order: "the typing first",
      relay: "sender",
      unitText: "a\nb",
      via: "one merged frame",
    };
    expect(await carriedBreakFits(trace)).toEqual({ dropped: false, read: true });
    expect((await carriedBreakFits(trace, "copy at her edit")).dropped).toBe(true);
  });

  test("the collected-items limit reads the breaks Bob kept from his page: in seed 736 Carol, seen by Bob, typed over the seed's break, so his page kept no break, the copy's break is free for his, which the alignment pairs with it, and the limit names it; read from his own edits, which kept the seed's break, it names none, and his break is lost, as at main, beside no edit of the third writer or the Undo, so it blocks", async () => {
    const { head, verdict } = await judgeSeed(736);
    expect(verdict, head.report.join("\n")).toBe(
      "(f) stated: collected items, Carol or Bob's Undo"
    );
    expect(head.cases["collected items"]).toBeGreaterThan(0);
    const byEdits = await judgeSeed(736, "breaks kept by his edits");
    expect(byEdits.head.cases["collected items"]).toBe(0);
    expect(byEdits.verdict).toBe("(c) as at main, Carol or Bob's Undo");
  });

  test("the retyped case reaches a break: in seed 475 Bob deleted the seed's break and put his own at its place, where an embedding of Alice's copy can put her break on his, so one break stands and the read fits; his carried as well, two breaks, does not", async () => {
    const head = await play(475, "the carry");
    const read = head.reads.get("server") ?? [];
    const at = read.findIndex(({ letter }) => letter === undefined);
    if (at < 0) throw new Error("seed 475 reads no break");
    expect(head.fitsRead(read)).toBe(true);
    const twice = [...read.slice(0, at + 1), { ...read[at], id: "9:9" }, ...read.slice(at + 1)];
    expect(head.fitsRead(twice)).toBe(false);
  });

  test("each break Bob put in keeps its own name, where y-prosemirror's diff swapped two of his equal breaks (seeds 49 and 1316); renamed place by place, as before, both items read under one name", async () => {
    for (const run of [49, 1316]) {
      const { breakNames } = await play(run, "the carry");
      expect(new Set(breakNames).size).toBe(breakNames.length);
      const byPlace = await play(run, "the carry", "names by swap");
      expect(new Set(byPlace.breakNames).size).toBeLessThan(byPlace.breakNames.length);
    }
  });

  test("in seed 1312 the break Bob put in last, 3:8, which y-prosemirror's diff wrote at the place of the seed's break, keeps its name and its carried write; renamed place by place, as before, its item reads as the seed's break and the write of it carries nothing of Bob's", async () => {
    const carriedOwn = (head: Played) =>
      [...head.carries(head.reads.get("server") ?? []).values()].includes("3:8");
    const head = await play(1312, "the carry");
    expect(head.breakNames).toEqual(["break 0", "break 1", "break 2"]);
    expect(carriedOwn(head)).toBe(true);
    const byPlace = await play(1312, "the carry", "names by swap");
    expect(byPlace.breakNames).toContain("break");
    expect(carriedOwn(byPlace)).toBe(false);
  });

  test("in seed 126 the carry's write of Bob's break 4:11 also wrote the text around it again, where ba and bccd take the break in two places; the one break the write added, 4:13, stands for his: placed only where its text holds one place for it, nothing does", async () => {
    const carried = (head: Played) => head.carries(head.reads.get("server") ?? []).get("4:13");
    expect(carried(await play(126, "the carry"))).toBe("4:11");
    expect(carried(await play(126, "the carry", "break by place only"))).toBeUndefined();
  });

  test("seeds 475 and 636 meet both the retyped case and the collected-items limit, each read on its own: either lets Bob's break go, so each seed passes with only one of them, and the report names both", async () => {
    for (const [run, name] of [
      [475, "break 2"],
      [636, "break 2"],
    ] as const) {
      const { head, verdict } = await judgeSeed(run);
      expect(verdict).toBe("pass");
      expect(head.bothNamed).toEqual([name]);
      expect(head.report).toContain(`${name}: retyped, and collected items`);
      expect((await judgeSeed(run, "retyped")).worse).toEqual([]);
      expect((await judgeSeed(run, "collected items")).worse).toEqual([]);
    }
  });

  test("seed 788 names the break Bob put in by his own item, which y-prosemirror's diff wrote beside the seed's equal break: his item's clock is at or below the bound, so the fourth case lets it go; named by its place, which holds the seed's break, it is needed", async () => {
    const head = await play(788, "the carry");
    const byPlace = await play(788, "the carry", "break by item");
    const look = (head.reads.get("server") ?? []).find(({ letter }) => letter === undefined)?.look;
    if (look === undefined) throw new Error("seed 788 reads no break");
    expect(byPlace.least.get(look)).toBe((head.least.get(look) ?? 0) + 1);
  });

  test("a carry's write that deletes two of Alice's equal letters and writes one again pairs it by place with the one in its gap, so her later letter stays lost; paired first in Yjs order, the later one would read as standing", () => {
    const alice = new Y.Doc();
    alice.clientID = 3;
    const element = new Y.XmlElement("paragraph");
    alice.getXmlFragment("prosemirror").insert(0, [element]);
    const text = new Y.XmlText();
    element.insert(0, [text]);
    // After the element (3:0) and its text (3:1): 3:2 x, 3:3 her earlier a, 3:4 y, 3:5 her later a.
    text.insert(0, "xaya");
    const page = new Y.Doc();
    page.clientID = 2;
    Y.applyUpdate(page, Y.encodeStateAsUpdate(alice));
    const record = recordCarryRewrites(page);
    const written = page.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
    const theirs = written.get(0) as Y.XmlText;
    // The write deletes both a's, the later one named first, and writes one a in the earlier's gap.
    page.transact((transaction) => {
      transaction.meta.set(STRUCTURAL_CARRY_META, [
        { id: Y.createID(3, 5), length: 1 },
        { id: Y.createID(3, 3), length: 1 },
      ]);
      theirs.delete(3, 1);
      theirs.delete(1, 1);
      theirs.insert(1, "a");
    });
    const next = "2:0";
    const read = [
      { id: "3:2", letter: "x", look: "x" },
      { id: next, letter: "a", look: "a" },
      { id: "3:4", letter: "y", look: "y" },
    ];
    expect(record.gaps.get("3:3")?.next).toBe(next);
    expect(record.gaps.has("3:5")).toBe(false);
    expect(standsRewritten("3:5", read, [record.gaps], new Set())).toBe(false);
    expect(standsRewritten("3:3", read, [record.gaps], new Set())).toBe(true);
    // The control: first in Yjs order, the later a pairs with the a written again, which stands.
    expect(record.pairs.get("3:5")).toBe(next);
    // Another letter's carried copy, or a letter written again that is gone, stands for neither.
    expect(standsRewritten("3:3", read, [record.gaps], new Set([next]))).toBe(false);
    expect(
      standsRewritten(
        "3:3",
        read.filter(({ id }) => id !== next),
        [record.gaps],
        new Set()
      )
    ).toBe(false);
  });

  test("seed 904's later letter of Alice's, 4:39, stands as 2:33, which Bob's page's carry wrote again for it when it wrote his break into her text: her letter is not lost; with 2:33 gone it is", async () => {
    const head = await play(904, "the carry");
    const read = head.reads.get("server") ?? [];
    expect(read.some(({ id }) => id === "4:39")).toBe(false);
    expect(read.some(({ id }) => id === "2:33")).toBe(true);
    expect(head.laterLost(read)).toEqual([]);
    expect(head.laterLost(read.filter(({ id }) => id !== "2:33"))).toEqual(["4:39"]);
  });

  test("seed 70, with nothing before the answer, reads the letters that the carry's write of Bob's break wrote again by the items they replaced, as the carry's rewrite record names them, each reading the letter of that item in its writer's mark; with one such item named from an item of another letter, or from an item of that letter another writer typed (a control), it blocks", async () => {
    const judged = await judgeSeed(70, undefined, { before: "nothing" });
    const read = judged.head.reads.get("server") ?? [];
    const rewritten = read.filter(
      ({ id, letter }) => letter !== undefined && judged.head.rewriteOf(id) !== undefined
    );
    const [first] = rewritten;
    const other = rewritten.find(({ letter }) => letter !== first?.letter);
    if (first === undefined || other === undefined)
      throw new Error("seed 70 reads no two letters the carry wrote again");
    expect(judged.findings.filter(({ kind }) => kind === "rewrite")).toEqual([]);
    const swap = (id: string) => (id === first.id ? other.id : id);
    const wrong: Played = {
      ...judged.head,
      nameOf: (id) => judged.head.nameOf(swap(id)),
      rewriteOf: (id) => judged.head.rewriteOf(swap(id)),
    };
    expect(
      lettersOn({ ...judged, head: wrong }, "server").findings.flatMap(({ kind, reads }) =>
        kind === "rewrite" ? [reads.slice(0, reads.indexOf(" "))] : []
      )
    ).toEqual([first.id]);
    const original = judged.head.rewriteOf(first.id);
    const by = original === undefined ? undefined : authorshipOf(original.look);
    if (original === undefined || by === undefined)
      throw new Error("seed 70's first letter written again carries no writer's mark");
    const otherWriter: Played = {
      ...judged.head,
      rewriteOf: (id) =>
        id === first.id
          ? {
              ...original,
              look: original.look.replace(
                `"by":"${by}"`,
                `"by":"${by === "human:carol" ? "human:alice" : "human:carol"}"`
              ),
            }
          : judged.head.rewriteOf(id),
    };
    expect(
      lettersOn({ ...judged, head: otherWriter }, "server").findings.flatMap(({ kind, reads }) =>
        kind === "rewrite" ? [reads.slice(0, reads.indexOf(" "))] : []
      )
    ).toEqual([first.id]);
  });

  test("seeds 70 and 265, with nothing before the answer, read the break Bob typed as the break his page's carry wrote at its place, which the record names by place in its element: no letter is lost, and with every break gone, so none stands in for his, it is", async () => {
    for (const [run, carried, own, name, verdict] of [
      [70, "4:3", "4:1", "break 2", "pass"],
      [265, "3:7", "3:0", "break 1", "(f) stated: a run at a gap's start, two writers"],
    ] as const) {
      const judged = await judgeSeed(run, undefined, { before: "nothing" });
      expect(judged.verdict).toBe(verdict);
      const read = judged.head.reads.get("server") ?? [];
      expect(judged.head.carries(read).get(carried)).toBe(own);
      expect(judged.bare.nameOf(own)).toBe(name);
      expect(lostOn(judged, read)).toEqual([]);
      expect(
        lostOn(
          judged,
          read.filter(({ letter }) => letter !== undefined)
        )
      ).toEqual([name]);
    }
  });

  test("two eighth-case pairs that each hold alone but not together are a pair miss, with the states each may read as; read as an order miss (a control), they are an order miss", () => {
    // A document no generated seed gives: Alice typed an a after her edit beside each of two
    // seed a's Bob deleted, so the pairs share their looks and compete for one read.
    const seed = 'a[["proofAuthored",{"by":"human:seed","id":null}]]';
    const hers = 'a[["proofAuthored",{"by":"human:alice","id":null}]]';
    const slots = [0, 1].flatMap((index): Slot[] => [
      {
        look: seed,
        named: "eighth",
        needed: false,
        pair: { atLeastOne: false, first: true, index },
      },
      {
        look: hers,
        named: "eighth",
        needed: false,
        pair: { atLeastOne: false, first: false, index },
      },
    ]);
    const tokens = (looks: readonly string[]): Token[] =>
      looks.map((look, at) => ({ id: `9:${at}`, letter: "a", look }));
    const judged = (read: readonly Token[], jointAsOrder: boolean) => {
      const { misses, pairStates } = documentOf(slots, [], 2, jointAsOrder).judge(read);
      return {
        attributes: new Map<string, string>(),
        misses: new Map([...misses].map(([miss, size]) => [`server ${miss}`, size])),
        pairStates: new Map(pairStates === undefined ? [] : [["server", pairStates] as const]),
        reads: new Map([["server", read]]),
      };
    };
    const row = judged(tokens([seed]), false);
    expect([...row.misses.keys()]).toEqual(["server pair"]);
    expect(row.pairStates.get("server")).toEqual([
      ["as stated", "neither"],
      ["as stated", "neither"],
    ]);
    const control = judged(tokens([seed]), true);
    expect([...control.misses.keys()]).toEqual(["server order"]);
  });

  test("seed 8, two writers, finds nothing that blocks; judged on main's run, which has no carry (a control), it loses letters the record and the run with no structural edit keep on every surface, as at main, so a carry that does nothing blocks on letters", async () => {
    expect((await judgeSeed(8)).worse).toEqual([]);
    const control = await judgeSeed(8, "the carry");
    expect(control.verdict.slice(0, 3)).toBe("(c)");
    expect([
      ...new Set(
        control.findings.flatMap(({ kind, surface }) => (kind === "lost" ? [surface] : []))
      ),
    ]).toEqual([...control.head.reads.keys()]);
  });

  test("a hard break Bob's page carries stands, with its label, one letter off the place the run with no structural edit gives it, inside a run of equal letters there with two writers, or after Alice's earlier letter where her writes reached his page live, no more often than the record holds his breaks; four letters off, past the run, inside the run with a third writer, a break the page does not carry, or with no break of his in the record, the order blocks; with those places taken from the order check (a control), the break one letter off blocks too", () => {
    const token = (id: string, letter?: string): Token => ({
      id,
      letter,
      look: letter === undefined ? '<hardbreak[["isInline",false]]>' : `${letter}[]`,
    });
    const letters = (text: string) => [...text].map((letter, k) => token(`1:${k}`, letter));
    const nameOf = (id: string) =>
      id.startsWith("1:")
        ? `o${id.slice(2)}`
        : new Map([
            ["4:0", "break 0"],
            ["4:9", "break 0"],
            ["3:0", "a0"],
          ]).get(id);
    const played = (
      read: readonly Token[],
      { breaks = 1, carried = true, separateFrames = false, twoWriters = false } = {}
    ): Played =>
      stubbed({
        carries: () => new Map(carried ? [["4:9", "4:0"]] : []),
        nameOf,
        reads: new Map([["server", read]]),
        record: Array.from({ length: breaks }, () => ({
          carried: true,
          letter: '<hardbreak[["isInline",false]]>',
          look: '<hardbreak[["isInline",false]]>',
          name: "break 0",
          needed: true,
        })),
        separateFrames,
        twoWriters,
      });
    const [a, b, c, d, e] = letters("abcde");
    const [breakAt, moved] = [token("4:0"), token("4:9")];
    const judging = (bareRead: readonly Token[], head: Played, without?: Without) => {
      const bare = played(bareRead);
      const result = orderOn({ bare, head, main: bare, without }, "server");
      return [result.findings.map(({ kind }) => kind), result.stated];
    };
    const bare = [a, breakAt, b, c, d, e];
    expect(judging(bare, played([a, b, moved, c, d, e]))).toEqual([
      [],
      ["a carried hard break one letter off its place"],
    ]);
    expect(judging(bare, played([a, b, moved, c, d, e]), "stated break places")).toEqual([
      ["order"],
      [],
    ]);
    expect(judging(bare, played([a, b, c, d, e, moved]))[0]).toEqual(["order"]);
    expect(judging(bare, played([a, b, moved, c, d, e], { carried: false }))[0]).toEqual(["order"]);
    expect(judging(bare, played([a, b, moved, c, d, e], { breaks: 0 }))[0]).toEqual(["order"]);
    const [b1, b2, b3] = [token("1:1", "b"), token("1:2", "b"), token("1:3", "b")];
    const run = [a, breakAt, b1, b2, b3, token("1:4", "c")];
    const inRun = [a, b1, b2, moved, b3, token("1:4", "c")];
    expect(judging(run, played(inRun, { twoWriters: true }))).toEqual([
      [],
      ["a carried hard break inside a run of equal letters"],
    ]);
    expect(judging(run, played(inRun))[0]).toEqual(["order"]);
    expect(
      judging(run, played([a, b1, b2, b3, token("1:4", "c"), moved], { twoWriters: true }))[0]
    ).toEqual(["order"]);
    const typed = token("3:0", "x");
    const early = [a, breakAt, b, c, typed, d];
    expect(judging(early, played([a, b, c, typed, moved, d], { separateFrames: true }))).toEqual([
      [],
      ["a carried hard break after Alice's earlier letter"],
    ]);
    expect(judging(early, played([a, b, c, typed, moved, d]))[0]).toEqual(["order"]);
  });

  test("the copy's letters main keeps stand in main's order among themselves, and a carried letter main lacks keeps its place among them as the run with no structural edit gives it: for two writers, where Alice's copy holds two letters on one side of it in another order than that run, the head that holds them so passes, and judged against that run (a control) it blocks; two of them swapped across the carried letter block, though main reads them so; the copy's letters out of main's order block worse than main; a carried letter written one letter off blocks, though the copy's letters read as main reads them, and without that check (a control) nothing blocks", () => {
    const token = (id: string, letter: string): Token => ({ id, letter, look: `${letter}[]` });
    const names = new Map([
      ["1:0", "o0"],
      ["1:1", "o1"],
      ["1:2", "o2"],
      ["2:0", "c0"],
    ]);
    const played = (read: readonly Token[]): Played =>
      stubbed({
        nameOf: (id: string) => names.get(id),
        reads: new Map([["server", read]]),
        twoWriters: true,
      });
    const [o0, o1, o2, c0] = [
      token("1:0", "a"),
      token("1:1", "b"),
      token("1:2", "c"),
      token("2:0", "x"),
    ];
    const bare = played([o0, c0, o1, o2]);
    const main = played([o0, o1, o2]);
    const order = (head: Played, without?: Without) =>
      orderOn({ bare, head, main, without }, "server").findings.map(({ items, kind }) => [
        kind,
        items,
      ]);
    expect(order(played([o0, c0, o1, o2]))).toEqual([]);
    const off = played([o0, o1, c0, o2]);
    expect(order(off)).toEqual([["order", ["c0:lacked"]]]);
    expect(order(off, "mixed pairs")).toEqual([]);
    expect(order(played([o0, c0, o2, o1]))).toEqual([["order", ["o2:kept"]]]);
    const copied = { bare, head: played([o0, c0, o2, o1]), main: played([o0, o2, o1]) };
    expect(orderOn(copied, "server").findings).toEqual([]);
    expect(
      orderOn({ ...copied, without: "copy items against main" }, "server").findings.map(
        ({ kind }) => kind
      )
    ).toEqual(["order"]);
    const across = { bare, head: played([o1, c0, o0, o2]), main: played([o1, o0, o2]) };
    expect(orderOn(across, "server").findings.map(({ items, kind }) => [kind, items])).toEqual([
      ["order", ["o1:kept", "c0:lacked"]],
    ]);
  });

  test("a copy item that a recorded edit of a third writer touched keeps its look against the run with no structural edit: a head that loses Carol's format change of it blocks, though main and the record read it in the copy's look; without that edit's record (a control), it reads as main and nothing blocks", () => {
    const names = new Map([
      ["1:0", "o0"],
      ["1:1", "o1"],
    ]);
    const played = (looks: readonly string[], edited = new Map<string, string[]>()): Played =>
      stubbed({
        edited,
        nameOf: (id: string) => names.get(id),
        reads: new Map([
          ["server", looks.map((look, k) => ({ id: `1:${k}`, letter: look[0], look }))],
        ]),
        record: ["a[]", "b[]"].map((look, k) => ({
          carried: false,
          letter: look[0],
          look,
          name: `o${k}`,
          needed: true,
        })),
      });
    const strong = `b${JSON.stringify([["strong", {}]])}`;
    const bare = played(["a[]", strong]);
    const main = played(["a[]", "b[]"]);
    const head = played(["a[]", "b[]"], new Map([["o1", ["format change"]]]));
    const looks = (without?: Without) =>
      looksOn({ bare, head, main, without }, "server").findings.map(
        ({ atMain, items }) => `${items} ${atMain}`
      );
    expect(looks()).toEqual(["o1:kept true"]);
    expect(looks("edited copy items")).toEqual([]);
  });

  test("a copy letter no recorded edit of the typist or a third writer touched, read in main's look, other than the run with no structural edit's and other than any look the record gives it, passes, judged against main; judged against that run (a control), it blocks as at main", () => {
    const names = new Map([
      ["1:0", "o0"],
      ["1:1", "o1"],
    ]);
    const emphasis = `b${JSON.stringify([["emphasis", {}]])}`;
    const played = (looks: readonly string[]): Played =>
      stubbed({
        nameOf: (id: string) => names.get(id),
        reads: new Map([
          ["server", looks.map((look, k) => ({ id: `1:${k}`, letter: look[0], look }))],
        ]),
        record: [{ carried: false, letter: "b", look: emphasis, name: "o1", needed: true }],
      });
    const bare = played(["a[]", `b${JSON.stringify([["strong", {}]])}`]);
    const main = played(["a[]", "b[]"]);
    const looks = (without?: Without) =>
      looksOn({ bare, head: main, main, without }, "server").findings.map(
        ({ atMain, items }) => `${items} ${atMain}`
      );
    expect(looks()).toEqual([]);
    expect(looks("copy items against main")).toEqual(["o1:kept true"]);
  });

  test("a letter of the typist or a third writer that Alice copied is an item of her copy the carry did not place: in main's order but not the run with no structural edit's, it reads as main and nothing blocks; one her copy lacks keeps its place against that run and blocks as at main; judged with the writer's typing as a recorded edit, as before (a control), the copied one blocks too", () => {
    const token = (id: string, letter: string): Token => ({ id, letter, look: `${letter}[]` });
    const names = new Map([
      ["1:0", "o0"],
      ["1:1", "o1"],
      ["2:0", "c0"],
    ]);
    const played = (read: readonly Token[], copied: boolean): Played =>
      stubbed({
        nameOf: (id: string) => names.get(id),
        reads: new Map([["server", read]]),
        record: [{ carried: !copied, letter: "x", look: "x[]", name: "c0", needed: true }],
        twoWriters: true,
      });
    const [o0, o1, c0] = [token("1:0", "a"), token("1:1", "b"), token("2:0", "x")];
    const order = (copied: boolean, without?: Without) => {
      const main = played([o0, o1, c0], copied);
      return orderOn(
        { bare: played([o0, c0, o1], copied), head: main, main, without },
        "server"
      ).findings.map(({ atMain, items }) => `${items} ${atMain}`);
    };
    expect(order(true)).toEqual([]);
    expect(order(false)).toEqual(["c0:kept true"]);
    expect(order(true, "unplaced items against main")).toEqual(["c0:kept true"]);
  });

  test("seeds 614 and 527 read Carol's carried run at the start of a gap of letters Alice typed before her structural edit that no typist saw, whole and in its own order, where the run with no structural edit reads it after them; that stated place case lets it stand there, and the order blocks nowhere; without the case (a control), the either-order exception reads it, as letters Carol never saw typed at the place of her run", async () => {
    for (const run of [614, 527]) {
      const judged = await judgeSeed(run);
      expect(judged.worse).toEqual([]);
      expect(judged.stated).toContain("a run at a gap's start");
      const control = await judgeSeed(run, "a run at a gap's start");
      expect(control.worse).toEqual([]);
      expect(control.stated).toContain("either order");
    }
  });

  test("seeds 1334 and 1312 read a carried run and a letter Alice typed after her structural edit at its place in the other order than the run with no structural edit, each whole and in its own order, under the either-order exception, and the order blocks nowhere; 1312 blocks nothing, and 1334 reads the seed's c three times where the record allows two, the third its deleted o5, which main lacks and the thirteenth case does not take, so it blocks worse than main on every surface; without the exception (a control), they read otherwise", async () => {
    const [late, early] = [await judgeSeed(1334), await judgeSeed(1312)];
    for (const judged of [late, early]) {
      expect(judged.stated).toContain("either order");
      expect(surfacesOf(judged, "order")).toEqual([]);
    }
    expect(early.worse).toEqual([]);
    expect(late.verdict.slice(0, 3)).toBe("(b)");
    expect(
      late.findings.map(({ atMain, kind, surface }) => `${kind} ${atMain} ${surface}`)
    ).toEqual([...late.head.reads.keys()].map((surface) => `extra false ${surface}`));
    expect(late.head.deletedNames.has("o5")).toBe(true);
  });

  test("seed 1006 reads o2, which Bob's break edit wrote again, where Alice's copy and main hold it, and Alice's b a2, typed after her structural edit, on the other side of o2 than the run with no structural edit, as main reads it: neither is an item the carry placed, so the pair stands in main's order, and nothing blocks; judged against that run, as before (a control), the pair stands only under the third-writer order", async () => {
    const judged = await judgeSeed(1006);
    expect(judged.findings).toEqual([]);
    expect(judged.head.edited.get("o2")).toContain("move by a break");
    expect(judged.head.later.has("a2")).toBe(true);
    expect(judged.stated).not.toContain("a third writer or the Undo");
    const control = await judgeSeed(1006, "unplaced items against main");
    expect(control.findings).toEqual([]);
    expect(control.stated).toContain("a third writer or the Undo");
  });

  test("seed 1119 reads Alice's later letters a3 and a4 and the copy's items, none of which the carry placed, in main's order, and nothing blocks; judged against the run with no structural edit, as before (a control), the order blocks as at main", async () => {
    const judged = await judgeSeed(1119);
    expect(judged.findings).toEqual([]);
    const control = await judgeSeed(1119, "unplaced items against main");
    expect(control.findings.map(({ items, kind }) => `${kind} ${items?.join(" ")}`)).toContain(
      "order o2:kept o3:kept o4:kept a4:kept"
    );
    expect(control.verdict.slice(0, 3)).toBe("(c)");
  });

  test("seeds 1051 and 1128 read a letter of the copy that an editor rewrite around Bob's break wrote again or his Undo restored in main's look: such a write is no edit of his, so the letter is judged against main, and nothing blocks; counting the write as his edit (a control), its look blocks as at main on every surface", async () => {
    for (const run of [1051, 1128]) {
      const judged = await judgeSeed(run);
      expect(judged.findings).toEqual([]);
      const control = await judgeSeed(run, "rewritten letters as edits");
      expect(surfacesOf(control, "look")).toEqual([...control.head.reads.keys()]);
      expect(control.verdict.slice(0, 3)).toBe("(c)");
    }
  });

  test("seeds 977 and 784 read a carried item beside letters Bob's Undo restored or his break edit wrote again, on the other side of them than the run with no structural edit, within that stretch, under that stated place case, and nothing blocks; without the case (a control), they read under other stated cases", async () => {
    for (const run of [977, 784]) {
      const judged = await judgeSeed(run);
      expect(judged.worse).toEqual([]);
      expect(judged.stated).toContain("a carried item beside rewritten letters");
      const control = await judgeSeed(run, "rewritten stretches");
      expect(control.worse).toEqual([]);
      expect(control.stated).not.toContain("a carried item beside rewritten letters");
    }
  });

  test("seed 1249 reads Carol's carried R c1 at the end, after the seed's o2 o3 o4, where the run with no structural edit reads it before them, right after Bob's d a0, which main holds and the carry did not place, between o3 and o4 as main reads it: a pair that holds c1 keeps that run as its reference, so the order blocks worse than main on every surface, naming a0 and c1, with no letter lost or extra; with the items judged against main taken in the head's order across the whole run (a control), it reads under a carried item beside rewritten letters", async () => {
    const judged = await judgeSeed(1249);
    const surfaces = [...judged.head.reads.keys()];
    expect(judged.verdict).toBe("(b) worse than main, Carol or Bob's Undo");
    expect(
      judged.findings.map(({ atMain, items, kind, surface }) => [surface, kind, atMain, items])
    ).toEqual(surfaces.map((surface) => [surface, "order", false, ["a0:kept", "c1:lacked"]]));
  });

  test("seed 742 reads Carol's carried R after the seed's break and Alice's a, past the stretch o1 to o3 that an editor rewrite wrote again, so the carried item beside rewritten letters does not take it and its order blocks worse than main on every surface; with the stretch read in the two lists the order compares (a control), where the break and Alice's a are not shared, the case takes it and nothing blocks", async () => {
    const judged = await judgeSeed(742);
    const surfaces = [...judged.head.reads.keys()];
    for (const read of judged.head.reads.values()) {
      expect(
        read.map(({ id, letter }) => `${judged.head.nameOf(id)} ${letter ?? "break"}`)
      ).toEqual(["o0 b", "o1 b", "o2 d", "o3 e", "break break", "a0 a", "c2 R"]);
    }
    expect(judged.stated).not.toContain("a carried item beside rewritten letters");
    expect(surfacesOf(judged, "order")).toEqual(surfaces);
    expect(judged.verdict.slice(0, 3)).toBe("(b)");
    const control = await judgeSeed(742, "stretches in the head's read");
    expect(control.worse).toEqual([]);
    expect(control.stated).toContain("a carried item beside rewritten letters");
  });

  test("seed 755 reads Bob's carried c o3 right after the seed's c o1, before o2, under a run at a gap's start, and nothing blocks; without that case (a control), its order blocks worse than main on every surface", async () => {
    const judged = await judgeSeed(755);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("a run at a gap's start");
    const control = await judgeSeed(755, "a run at a gap's start");
    expect(surfacesOf(control, "order")).toEqual([...control.head.reads.keys()]);
    expect(control.verdict.slice(0, 3)).toBe("(b)");
    expect(control.worse.every((each) => each.startsWith("(1) worse than main, order"))).toBe(true);
  });

  test("seed 631 reads a break Bob's page carries among Carol's letters, where the run with no structural edit reads it after them, under the third-writer order, and nothing blocks; seed 348's break stands beside Carol's c0 only as the other item of its pair with c0, so no neighbour vouches for that pair and its order blocks worse than main on every surface; without that order (a control), each order blocks worse than main on every surface", async () => {
    const [blocked, stands] = [await judgeSeed(348), await judgeSeed(631)];
    expect(stands.worse).toEqual([]);
    expect(stands.stated).toContain("a third writer or the Undo");
    expect(surfacesOf(blocked, "order")).toEqual([...blocked.head.reads.keys()]);
    expect(blocked.verdict.slice(0, 3)).toBe("(b)");
    for (const run of [348, 631]) {
      const control = await judgeSeed(run, "the third-writer order");
      expect(surfacesOf(control, "order")).toEqual([...control.head.reads.keys()]);
      expect(control.verdict.slice(0, 3)).toBe("(b)");
      expect(control.worse.every((each) => each.startsWith("(1) worse than main, order"))).toBe(
        true
      );
    }
  });

  test("seed 373 reads the seed's d o0 in Alice's look, as main does, where the run with no structural edit reads it in Carol's, beside a run of equal letters in main's read, so its look passes in the looks' family; without main's runs (a control), its look blocks as at main on every surface", async () => {
    const judged = await judgeSeed(373);
    expect(judged.worse).toEqual([]);
    const control = await judgeSeed(373, "looks in main");
    expect(surfacesOf(control, "look")).toEqual([...control.head.reads.keys()]);
    expect(control.verdict.slice(0, 3)).toBe("(c)");
    expect(control.worse.every((each) => each.startsWith("(2) as at main, look"))).toBe(true);
  });

  test("seed 809 reads Carol's later letters right after the copy letter that matches the last of her letters the fourth case lets go, whole and in its own order, under the fourth case's rest after its copy, worse than main, and nothing blocks; without that case (a control), the order blocks worse than main on every surface", async () => {
    const judged = await judgeSeed(809);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("the fourth case's rest after its copy (worse than main)");
    const control = await judgeSeed(809, "the fourth case's rest after its copy");
    expect(surfacesOf(control, "order")).toEqual([...control.head.reads.keys()]);
    expect(control.verdict.slice(0, 3)).toBe("(b)");
  });

  test("seed 587 loses an a of Alice's in a run of equal letters that holds, by content, as many letters as that run in the run with no structural edit once the letters a stated case loses there are taken out: the run loses Carol's a under the third-writer family, and nothing blocks; counting that stated loss in the run (a control), Alice's a blocks worse than main", async () => {
    const judged = await judgeSeed(587);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("the equal letters' family (worse than main)");
    const control = await judgeSeed(587, "stated losses in a run");
    expect(surfacesOf(control, "lost")).toEqual([...control.head.reads.keys()]);
    expect(control.verdict.slice(0, 3)).toBe("(b)");
  });

  test("seed 34 reads a d of o3 and one of o5 more than the run with no structural edit, copies main lacks of letters Bob's break edit and Carol's merge wrote again, which the carry placed beside those letters: they leave the comparison with main, where the copy's o3 and o5 stand for them, keep the run with no structural edit as their reference, and stand under the thirteenth case's places beside rewritten letters, and nothing blocks; without those places (a control), the order blocks worse than main on every surface", async () => {
    const judged = await judgeSeed(34);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("the thirteenth case beside rewritten letters");
    const control = await judgeSeed(34, "the thirteenth case's places");
    expect(surfacesOf(control, "order")).toEqual([...control.head.reads.keys()]);
    expect(control.verdict.slice(0, 3)).toBe("(b)");
  });

  test("seed 118 reads Carol's carried R Q before Alice's b's and a's, which Carol never saw, typed at the place where the run with no structural edit reads R Q after them: two writers' texts typed at one place, each whole and in its own order, with no name on either side of R Q in Carol's view that the copy holds, stand under the either-order exception, and nothing blocks; without the items the run's writer never saw in that exception (a control), the order blocks worse than main on every surface", async () => {
    const judged = await judgeSeed(118);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("either order");
    expect(judged.head.around("c0")).toEqual({ left: undefined, right: undefined });
    const control = await judgeSeed(118, "either order by the record");
    expect(control.verdict.slice(0, 3)).toBe("(b)");
    expect(surfacesOf(control, "order")).toEqual([...control.head.reads.keys()]);
    expect(control.findings.map(({ items }) => items?.join(" "))).toContain("c0:lacked c1:lacked");
  });

  test("seed 1238 loses Alice's c a1, which main reads beside o0, the c Bob deleted, while the head keeps o0 at its place: the two c's stand side by side only in main's read, which the equal letters' family counts, so the head reads as many c's in that run as the run with no structural edit, worse than main, and nothing blocks; without runs in main's read (a control), its lost c blocks worse than main", async () => {
    const judged = await judgeSeed(1238);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("the equal letters' family (worse than main)");
    const control = await judgeSeed(1238, "runs in main");
    expect(surfacesOf(control, "lost")).not.toEqual([]);
    expect(control.verdict.slice(0, 3)).toBe("(b)");
  });

  test("seed 1023 reads its later letter a0 and the copy's items, none of which the carry placed, in main's order, and nothing blocks; judged against the run with no structural edit, as before (a control), its order blocks as at main on every surface, Carol's c0, c1 and c2, typed in one edit, vouching for none of each other", async () => {
    const judged = await judgeSeed(1023);
    expect(judged.findings).toEqual([]);
    expect(judged.stated).not.toContain("a third writer or the Undo");
    const control = await judgeSeed(1023, "unplaced items against main");
    expect(
      control.findings.map(({ atMain, kind, surface }) => `${kind} ${atMain} ${surface}`)
    ).toEqual([...control.head.reads.keys()].map((surface) => `order true ${surface}`));
    expect(control.verdict.slice(0, 3)).toBe("(c)");
  });

  test("seed 235 reads Carol's carried a away from the place the run with no structural edit gives it, beside a letter her own edit deleted, which vouches for none of that edit's letters, so its order blocks worse than main on every surface; without the third writer's carried place (a control), it blocks too; seed 700's carried b stands between Alice's letters, which neither Carol nor the Undo edited, so, its named finding aside, its order blocks worse than main", async () => {
    const judged = await judgeSeed(235);
    expect(judged.verdict.slice(0, 3)).toBe("(b)");
    expect(
      judged.findings.map(({ items, kind, surface }) => `${kind} ${items} ${surface}`)
    ).toEqual([...judged.head.reads.keys()].map((surface) => `order c2:lacked ${surface}`));
    const unplaced = await judgeSeed(235, "the third writer's carried place");
    expect(surfacesOf(unplaced, "order")).not.toEqual([]);
    const beside = await judgeSeed(700, "named findings");
    expect(surfacesOf(beside, "order")).not.toEqual([]);
    expect(beside.verdict.slice(0, 3)).toBe("(b)");
  });

  // Each named finding's read on alice, item by item, so that any move of it shows.
  const NAMED_READS: readonly (readonly [
    number,
    Controls | undefined,
    string,
    string,
    string,
    string,
  ])[] = [
    ...([undefined, { before: "nothing", marker: false }] as const).map(
      (controls) =>
        [
          700,
          controls,
          "c2:lacked",
          "o0 a (by human:alice) | o1 a (by human:seed) | o2 a (by human:seed) | o3 a (by human:alice) | o4 a (by human:seed) | a1 b (by human:seed) | c2 b (by human:alice, strong) | a0 a (by human:seed)",
          "o0 a (by human:alice) | o1 a (by human:seed) | o2 a (by human:seed) | c2 b (by human:seed) | a1 b (by human:alice, strong) | a0 a (by human:seed) | break 1 BR | o3 a (by human:seed)",
          "o0 a (by human:alice) | o1 a (by human:seed) | o2 a (by human:seed) | o3 a (by human:alice) | o4 a (by human:seed) | a1 b (by human:alice, strong) | a0 a (by human:seed)",
        ] as const
    ),
  ];
  const aliceRead = (played: Played) =>
    (played.reads.get("alice") ?? [])
      .map(
        ({ id, letter, look }) =>
          `${played.nameOf(id) ?? "?"} ${letter === undefined ? "BR" : describeLook(look)}`
      )
      .join(" | ");
  for (const [run, controls, items, head, bare, main] of NAMED_READS) {
    test(`seed ${run}${controls === undefined ? "" : `, ${JSON.stringify(controls)},`} reads the order pair ${items}, a named finding, as listed, and nothing blocks; with the list of named findings emptied (a control), that pair blocks worse than main, and the pair with one item, the seed or the delivery other (a control) is no named finding`, async () => {
      const judged = await judgeSeed(run, undefined, controls);
      expect(judged.findings).toEqual([]);
      expect(judged.named.map((each) => each.items?.join(" "))).toEqual(
        judged.named.map(() => items)
      );
      expect(judged.named.map(({ surface }) => surface)).toContain("alice");
      expect([aliceRead(judged.head), aliceRead(judged.bare), aliceRead(judged.main)]).toEqual([
        head,
        bare,
        main,
      ]);
      const control = await judgeSeed(run, "named findings", controls);
      expect(surfacesOf(control, "order")).not.toEqual([]);
      expect(control.verdict.slice(0, 3)).toBe("(b)");
      const delivery = controls === undefined ? "its own delivery" : JSON.stringify(controls);
      const [finding] = judged.named;
      const [first, ...rest] = finding.items ?? [];
      expect(isNamedFinding(run, delivery, finding)).toBe(true);
      for (const [seed, at, other] of [
        [run, delivery, { ...finding, items: [`x9${first.slice(first.indexOf(":"))}`, ...rest] }],
        [run, delivery, { ...finding, items: [...(finding.items ?? []), "x9:kept"] }],
        [run, JSON.stringify({ before: "nothing" }), finding],
        [run + 1, delivery, finding],
      ] as const) {
        expect(isNamedFinding(seed, at, other)).toBe(false);
      }
    });
  }

  test("seed 1307 reads o2 once, at the copy's place, as at main, where the run with no structural edit reads it first in Bob's run under his authorship, written again by his own edit of a hard break: under an authored letter's spare that item of the run is left out of the order; the copy's o4, at main's place after the carry's twin of o4 and Bob's carried t0, keeps its pair with t0 against that run, which reads o4 first, so the order blocks worse than main on every surface, naming o4; treating no such letter as his own (a control), the order blocks naming o2", async () => {
    const judged = await judgeSeed(1307);
    expect(judged.stated).toContain("an authored letter's spare");
    expect(judged.verdict.slice(0, 3)).toBe("(b)");
    expect(
      judged.findings.map(({ items, kind, surface }) => `${kind} ${items} ${surface}`)
    ).toEqual([...judged.head.reads.keys()].map((surface) => `order o4:kept ${surface}`));
    for (const surface of judged.head.reads.keys()) {
      const read = judged.head.reads.get(surface) ?? [];
      const ids = read.filter(({ id }) => judged.head.nameOf(id) === "o2").map(({ id }) => id);
      const mainIds = (judged.main.reads.get(surface) ?? []).map(({ id }) => id);
      expect(ids).toHaveLength(1);
      expect(mainIds).toContain(ids[0]);
    }
    const control = await judgeSeed(1307, "a typist's break letter");
    expect(
      control.findings.map(({ items, kind, surface }) => `${kind} ${items} ${surface}`)
    ).toEqual([...control.head.reads.keys()].map((surface) => `order o2:kept ${surface}`));
    expect(control.verdict.slice(0, 3)).toBe("(b)");
  });

  test("seed 295: Carol's page wrote her carried e c2 after the copy's e o1, which Bob deleted, and y-prosemirror's diff put her look on o1's item and the seed's look on the new e, by place; named by place, the new e stands for o1 and comes back as at main, c2 goes under the fourth case, and nothing blocks; named by the items the write added (a control), the new e is c2 in the seed's look, which passes in the looks' family", async () => {
    const judged = await judgeSeed(295);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("the second case's comeback");
    for (const read of judged.head.reads.values()) {
      const displaced = read.filter(({ id }) => judged.head.writtenFor(id)?.displaced === true);
      expect(displaced.map(({ id }) => judged.head.nameOf(id))).toEqual(["o1"]);
    }
    const control = await judgeSeed(295, "the diff's new items by place");
    expect(control.worse).toEqual([]);
    expect(control.family).toBeGreaterThan(0);
  });

  test("seed 183: on every surface the head reads break 0, o0, o1, a0, a1, o3, c0, o4, where c0 is Carol's carried emphasised b on an item the carry's write did not add, under the name the record gives that place", async () => {
    const judged = await judgeSeed(183);
    for (const read of judged.head.reads.values()) {
      expect(read.map(({ id }) => judged.head.nameOf(id))).toEqual([
        "break 0",
        "o0",
        "o1",
        "a0",
        "a1",
        "o3",
        "c0",
        "o4",
      ]);
    }
  });

  test("seed 1288: Carol's page wrote her carried a Q after o0, where y-prosemirror's diff kept the copy's a of o2 for her a and wrote Q and a new a after it; named by place, the new a stands for o2, which Bob deleted and main reads too, and comes back under the second case's comeback, and nothing blocks; named by the items the write added (a control), the new a is an a the record names no letter of, which blocks worse than main on every surface; Carol's Q stands in her authorship, the look the record gives it, where the run with no structural edit reads none, and without the record's look (a control), the Q blocks worse than main on every surface", async () => {
    const judged = await judgeSeed(1288);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("the second case's comeback");
    for (const read of judged.head.reads.values()) {
      const displaced = read.filter(({ id }) => judged.head.writtenFor(id)?.displaced === true);
      expect(displaced.map(({ id }) => judged.head.nameOf(id))).toEqual(["o2"]);
    }
    const control = await judgeSeed(1288, "the diff's new items by place");
    expect(control.findings.map(({ atMain, kind }) => `${kind} ${atMain}`)).toEqual(
      [...control.head.reads.keys()].map(() => "extra false")
    );
    const unrecorded = await judgeSeed(1288, "looks by the record");
    const looks = unrecorded.findings.filter(({ kind }) => kind === "look");
    expect(looks.map(({ atMain, items }) => `${atMain} ${items}`)).toEqual(
      looks.map(() => "false c2:lacked")
    );
    expect(surfacesOf(unrecorded, "look")).toEqual([...unrecorded.head.reads.keys()]);
  });

  test("seeds 931 and 574 read Carol's later letter right after Alice's copy of the deleted c the fourth case matched Carol's c to, and Alice's a beside that copy on the other side of it than the run with no structural edit, under the fourth case's rest after its copy, worse than main, which loses them, and nothing blocks; with the carry placing the run before the next matched letter that is not the page's own (a control), 931 no longer reads under the fourth case's rest after its copy, and the row fails", async () => {
    for (const run of [931, 574]) {
      const judged = await judgeSeed(run);
      expect(judged.worse).toEqual([]);
      expect(judged.stated).toContain("the fourth case's rest after its copy (worse than main)");
    }
  });

  test("seed 931: Carol's page carried one of her two Q's, c0 and c2, alike in letter and mark, and the carry's run list labels it c2, so the seed reads under the fourth case's rest after its copy; with the run list's choice moved outside that tie, to her c (a control), the write check blocks on every surface", async () => {
    const judged = await judgeSeed(931);
    const written = (played: Played) =>
      (played.reads.get("server") ?? []).flatMap(({ id }) =>
        played.writtenFor(id) === undefined ? [] : [played.nameOf(id)]
      );
    expect(written(judged.head)).toEqual(["c2"]);
    expect(judged.verdict.slice(0, 3)).toBe("(f)");
    const control = await judgeSeed(931, "the tie bound");
    expect(written(control.head)).toEqual(["c1"]);
    expect(surfacesOf(control, "write")).toEqual([...control.head.reads.keys()]);
    expect(control.verdict.slice(0, 3)).toBe("(b)");
  });

  test("seed 260 reads o0, which Bob's Undo restored, twice: the carried item where the run with no structural edit reads it, and the copy's item where main does, each judged against its own run by item, under a restored character read twice, worse than main; with the two read alike (a control), the copy's letters block against main", async () => {
    const judged = await judgeSeed(260);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("a restored character read twice (worse than main)");
    const control = await judgeSeed(260, "a restored character read twice");
    expect(surfacesOf(control, "order")).not.toEqual([]);
    expect(control.verdict.slice(0, 3)).toBe("(b)");
  });

  test("a letter the record deletes and holds no entry of, which the head reads where main reads it too, comes back as at main, and its own look is judged against main: in another look than main's, it blocks worse than main, and without that comeback's judging (a control), the run with no structural edit lacks it, so nothing judges its look; back in another place than main's, it blocks worse than main as an item of the copy the carry did not place, with or without that comeback's judging", () => {
    const token = (id: string, letter: string, look = `${letter}[]`): Token => ({
      id,
      letter,
      look,
    });
    const names = new Map([
      ["1:0", "o0"],
      ["1:1", "o1"],
      ["1:2", "o2"],
    ]);
    const played = (read: readonly Token[]): Played =>
      stubbed({
        deletedNames: new Set(["o1"]),
        edited: new Map([["o1", ["delete"]]]),
        nameOf: (id: string) => names.get(id),
        reads: new Map([["server", read]]),
      });
    const [o0, o1, o2] = [token("1:0", "a"), token("1:1", "b"), token("1:2", "c")];
    const bare = played([o0, o2]);
    const main = played([o0, o1, o2]);
    const found = (head: Played, without?: Without) => {
      const judging = { bare, head, main, without };
      return [...orderOn(judging, "server").findings, ...looksOn(judging, "server").findings].map(
        ({ atMain, items, kind }) => `${kind} ${atMain} ${items}`
      );
    };
    expect(found(main)).toEqual([]);
    const elsewhere = played([o0, o2, o1]);
    expect(found(elsewhere)).toEqual(["order false o2:kept"]);
    expect(found(elsewhere, "the comeback's order and look")).toEqual(["order false o2:kept"]);
    const marked = played([o0, token("1:1", "b", `b${JSON.stringify([["strong", {}]])}`), o2]);
    expect(found(marked)).toEqual(["look false o1:kept"]);
    expect(found(marked, "the comeback's order and look")).toEqual([]);
  });

  test("seeds 1257 and 1346, marker off, a reconnect whose server writes no marker bringing Alice's structural edit in its answer, lose a break Bob typed under the no-marker reading, and nothing blocks; without that limit (a control), the lost break blocks as at main on every surface", async () => {
    for (const run of [1257, 1346]) {
      const judged = await judgeSeed(run, undefined, NO_MARKER);
      expect([...judged.head.unmarked]).toContain("Bob");
      expect(judged.worse).toEqual([]);
      expect(judged.stated).toContain("the no-marker reading");
      const control = await judgeSeed(run, "the no-marker reading", NO_MARKER);
      expect(surfacesOf(control, "lost")).toEqual([...control.head.reads.keys()]);
    }
  });

  test("seeds 37 and 41, marker off, where Carol types her letters offline, unseen by Alice, and her reconnect's answer, from a server that writes no marker, brings Alice's structural edit, lose those letters as main loses them, under the no-marker reading, and nothing blocks; without that limit (a control), the lost letters block as at main on every surface", async () => {
    for (const run of [37, 41]) {
      const judged = await judgeSeed(run, undefined, NO_MARKER);
      expect([...judged.head.unmarked]).toContain("Carol");
      expect(judged.worse).toEqual([]);
      expect(judged.stated).toContain("the no-marker reading");
      const control = await judgeSeed(run, "the no-marker reading", NO_MARKER);
      expect(surfacesOf(control, "lost")).toEqual([...control.head.reads.keys()]);
      expect(control.verdict.slice(0, 3)).toBe("(c)");
    }
  });

  test("a character the page carries beside a run of equal characters that y-prosemirror's diff wrote by place, for two writers, stands at the run's place, though it stands at another place in that run than the run with no structural edit; where the diff wrote no letter of that run by place, with a third writer, as one of two carried characters side by side, or beside a stretch of letters equal to the stretch beside it, which is no run, it blocks; without the stated letter places (a control), it blocks", () => {
    const token = (id: string, letter: string): Token => ({ id, letter, look: `${letter}[]` });
    const names = new Map([
      ["1:0", "o0"],
      ["1:1", "o1"],
      ["1:2", "o2"],
      ["1:3", "o3"],
      ["2:0", "c0"],
      ["2:1", "c1"],
    ]);
    const [o0, o1, o2, o3, c0, c1] = [
      token("1:0", "e"),
      token("1:1", "e"),
      token("1:2", "e"),
      token("1:3", "e"),
      token("2:0", "x"),
      token("2:1", "y"),
    ];
    const stretch = [token("1:0", "e"), token("1:1", "b"), token("1:2", "e"), token("1:3", "b")];
    const played = (read: readonly Token[], fields: Partial<Played> = {}): Played =>
      stubbed({
        carries: (each) =>
          new Map(each.flatMap(({ id }) => (id.startsWith("2:") ? [[id, id] as const] : []))),
        movedByDiff: new Set(["o2"]),
        nameOf: (id: string) => names.get(id),
        reads: new Map([["server", read]]),
        record: ["c0", "c1"].map((name) => ({
          carried: true,
          letter: name === "c0" ? "x" : "y",
          look: name === "c0" ? "x[]" : "y[]",
          name,
          needed: true,
        })),
        twoWriters: true,
        ...fields,
      });
    const order = (
      bare: Played,
      head: Played,
      without?: Without,
      main = played([o0, o1, o2, o3])
    ) => orderOn({ bare, head, main, without }, "server").findings.map(({ kind }) => kind);
    const bare = played([o0, o1, c0, o2, o3]);
    const head = played([o0, o1, o2, o3, c0]);
    expect(order(bare, head)).toEqual([]);
    expect(order(bare, played([o0, o1, o2, o3, c0], { movedByDiff: new Set() }))).toEqual([
      "order",
    ]);
    expect(order(bare, played([o0, o1, o2, o3, c0], { twoWriters: false }))).toEqual(["order"]);
    expect(order(played([o0, o1, c0, c1, o2, o3]), played([o0, o1, o2, o3, c0, c1]))).toEqual([
      "order",
    ]);
    const [s0, s1, s2, s3] = stretch;
    expect(
      order(played([s0, s1, c0, s2, s3]), played([s0, s1, s2, s3, c0]), undefined, played(stretch))
    ).toEqual(["order"]);
    expect(order(bare, head, "stated letter places")).toEqual(["order"]);
  });

  test("an eighth-case pair neither of whose letters stands where the run with no structural edit reads one, or both of whose letters stand where that run reads one, blocks, as at main where main reads it so too, though another letter reads in another look; a checked state other than the record's where that run keeps it blocks too; read as that run reads them, nothing blocks", () => {
    const names = new Map([
      ["1:0", "o0"],
      ["1:1", "o1"],
      ["3:0", "a0"],
      ["1:2", "o2"],
    ]);
    const token = (id: string, look: string): Token => ({ id, letter: look[0], look });
    const [x, seedA, aliceA, y] = [
      token("1:0", "x[]"),
      token("1:1", "a[]"),
      token("3:0", "a[]"),
      token("1:2", "y[]"),
    ];
    const strongY = token("1:2", `y${JSON.stringify([["strong", {}]])}`);
    const played = (read: readonly Token[], checked: string): Played =>
      stubbed({
        aliceChecked: "true",
        checked: new Map([["server", checked]]),
        nameOf: (id: string) => names.get(id),
        reads: new Map([["server", read]]),
        record: [
          { carried: false, letter: "x", look: "x[]", name: "o0", needed: true },
          ...["o1", "a0"].map((name) => ({
            carried: false,
            case: "eighth",
            letter: "a",
            look: "a[]",
            name,
            needed: false,
            pair: { atLeastOne: false, index: 0 },
          })),
          { carried: false, letter: "y", look: "y[]", name: "o2", needed: true },
        ],
      });
    const bare = played([x, seedA, y], "true");
    const found = (head: Played, main = bare) =>
      pairsAndCheckedOn({ bare, head, main }, "server").map(
        ({ atMain, kind, reads }) => `${kind} ${atMain}: ${reads}`
      );
    const dropped = played([x, strongY], "null");
    expect(found(dropped)).toEqual([
      "pair false: neither letter of an eighth-case pair stands",
      "checked false: null, the record true",
    ]);
    expect(found(dropped, dropped)).toEqual([
      "pair true: neither letter of an eighth-case pair stands",
      "checked true: null, the record true",
    ]);
    expect(found(played([x, seedA, aliceA, strongY], "true"))).toEqual([
      "pair false: both letters of an eighth-case pair stand",
    ]);
    expect(found(played([x, aliceA, strongY], "true"))).toEqual([]);
  });

  test("seed 1 finds nothing that blocks; read as a carry that gives the item a checked state other than the record's (a control), that state blocks on every surface", async () => {
    const seed = await judgeSeed(1);
    expect(seed.worse).toEqual([]);
    const surfaces = [...seed.head.reads.keys()];
    const other = seed.head.aliceChecked === "true" ? "false" : "true";
    const checked = new Map(surfaces.map((surface) => [surface, other]));
    expect(surfacesOf(judged({ ...seed, head: { ...seed.head, checked } }), "checked")).toEqual(
      surfaces
    );
  });

  test("seed 26 finds nothing that blocks, where its page carries Carol's emphasised c outside any run of equal letters; read as a carry that writes the letters it carries with their marks stripped (a control), each such letter, which main lacks, blocks on its look on every surface", async () => {
    const seed = await judgeSeed(26);
    expect(seed.worse).toEqual([]);
    const surfaces = [...seed.head.reads.keys()];
    const stripped = new Map(
      [...seed.head.reads].map(([surface, read]) => {
        const carried = seed.head.carries(read);
        return [
          surface,
          read.map((token) =>
            token.letter === undefined || !carried.has(token.id)
              ? token
              : { ...token, look: `${token.letter}[]` }
          ),
        ] as const;
      })
    );
    const found = judged({ ...seed, head: { ...seed.head, reads: stripped } }).findings;
    expect(
      found.filter(({ kind }) => kind === "look").map(({ items }) => items?.join(" "))
    ).toEqual(surfaces.map(() => "c0:lacked"));
  });

  test("a look other than the run with no structural edit's passes, in the looks' family, on a letter that stands in a run of equal letters, and blocks on a letter that does not; without that exception (a control), it blocks in the run too", () => {
    const token = (id: string, letter: string, by: string): Token => ({
      id,
      letter,
      look: `${letter}${JSON.stringify([["proofAuthored", { by: `human:${by}`, id: null }]])}`,
    });
    const names = new Map([
      ["1:0", "o0"],
      ["1:1", "o1"],
      ["1:2", "o2"],
    ]);
    const played = (read: readonly Token[]): Played =>
      stubbed({ nameOf: (id: string) => names.get(id), reads: new Map([["server", read]]) });
    const bare = played([
      token("1:0", "a", "seed"),
      token("1:1", "a", "seed"),
      token("1:2", "b", "seed"),
    ]);
    const head = played([
      token("1:0", "a", "alice"),
      token("1:1", "a", "seed"),
      token("1:2", "b", "alice"),
    ]);
    const looks = (without?: Without) => {
      const { family, findings } = looksOn({ bare, head, main: bare, without }, "server");
      return [family, findings.map(({ reads }) => reads.slice(0, reads.indexOf(", the run")))];
    };
    expect(looks()).toEqual([1, ["b (by human:alice) (o2)"]]);
    expect(looks("looks in a run")).toEqual([
      0,
      ["a (by human:alice) (o0)", "b (by human:alice) (o2)"],
    ]);
  });

  test("a look other than the run with no structural edit's passes, in the looks' family, on a letter of a stretch equal to the stretch beside it, as in a run of equal letters; without stretches as runs (a control), it blocks", () => {
    const token = (id: string, letter: string, by: string): Token => ({
      id,
      letter,
      look: `${letter}${JSON.stringify([["proofAuthored", { by: `human:${by}`, id: null }]])}`,
    });
    const names = new Map([
      ["1:0", "o0"],
      ["1:1", "o1"],
      ["2:0", "c0"],
      ["2:1", "c1"],
    ]);
    const played = (read: readonly Token[]): Played =>
      stubbed({ nameOf: (id: string) => names.get(id), reads: new Map([["server", read]]) });
    const bare = played([
      token("1:0", "e", "seed"),
      token("1:1", "b", "seed"),
      token("2:0", "e", "carol"),
      token("2:1", "b", "carol"),
    ]);
    const head = played([
      token("1:0", "e", "carol"),
      token("1:1", "b", "carol"),
      token("2:0", "e", "seed"),
      token("2:1", "b", "seed"),
    ]);
    const looks = (without?: Without) => {
      const { family, findings } = looksOn({ bare, head, main: bare, without }, "server");
      return [family, findings.map(({ items }) => items?.join(" "))];
    };
    expect(looks()).toEqual([4, []]);
    expect(looks("stretch runs")).toEqual([0, ["o0:kept", "o1:kept", "c0:kept", "c1:kept"]]);
  });

  /** The surfaces on which `judged` finds `kind`, each once. */
  const surfacesOf = (judged: { readonly findings: readonly Finding[] }, kind: Finding["kind"]) => [
    ...new Set(judged.findings.flatMap((each) => (each.kind === kind ? [each.surface] : []))),
  ];

  /** The items `judged` finds lost on each surface it reads, sorted. */
  const lostBySurface = (judged: {
    readonly findings: readonly Finding[];
    readonly head: Played;
  }) =>
    [...judged.head.reads.keys()].map((surface) => [
      surface,
      judged.findings
        .flatMap((each) =>
          each.kind === "lost" && each.surface === surface ? (each.items ?? []) : []
        )
        .sort(),
    ]);

  test("seed 2 reads a letter a typist deleted come back, within the record's count of such letters, under the second case's comeback, and nothing blocks; without that case (a control), that letter blocks on every surface", async () => {
    const judged = await judgeSeed(2);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("the second case's comeback");
    const control = await judgeSeed(2, "the second case's comeback");
    expect(surfacesOf(control, "extra")).toEqual([...control.head.reads.keys()]);
  });

  test("seed 1166 reads, in the run of equal letters that holds the lost item, as many of that letter as the run with no structural edit, though another item of the run stands than there, which the equal letters' family states, worse than main; both letters of its eighth-case pair stand where that run reads one, as at main, and block; compared by item (a control), the item lost blocks worse than main too", async () => {
    const judged = await judgeSeed(1166);
    expect(judged.findings.map(({ atMain, kind }) => `${kind} ${atMain}`)).toEqual(
      [...judged.head.reads.keys()].map(() => "pair true")
    );
    expect([...new Set(judged.stated)]).toEqual(["the equal letters' family (worse than main)"]);
    const control = await judgeSeed(1166, "equal letters by item");
    expect(surfacesOf(control, "lost")).not.toEqual([]);
    expect(control.verdict.slice(0, 3)).toBe("(b)");
  });

  test("seed 1001 reads under the equal letters' family, worse than main, and the second case's comeback, and nothing blocks", async () => {
    const judged = await judgeSeed(1001);
    expect(judged.worse).toEqual([]);
    expect([...new Set(judged.stated)].sort()).toEqual([
      "the equal letters' family (worse than main)",
      "the second case's comeback",
    ]);
  });

  test("seed 1240 reads under the second case's comeback, since the carry refuses a window whose bound matches a refused logged letter of Bob's, and nothing blocks; with that refusal taken away (a control), Alice's c is lost worse than main", async () => {
    const judged = await judgeSeed(1240);
    expect(judged.findings).toEqual([]);
    expect(judged.stated).toContain("the second case's comeback");
    const windowRead = spyOn(alignment, "uncertainBound").mockImplementation(() => false);
    try {
      const control = await judgeSeed(1240);
      expect(surfacesOf(control, "lost")).not.toEqual([]);
      expect(control.verdict.slice(0, 3)).toBe("(b)");
    } finally {
      windowRead.mockRestore();
    }
  });

  test("seed 28 loses Alice's b, a0, which she typed right before o4, the equal b Bob deleted, where his page planned with no members on a frame of collected items: under the typed letter before an equal deleted one, worse than main, nothing blocks; read as an ordinary loss (a control), it blocks worse than main", async () => {
    const judged = await judgeSeed(28);
    expect(judged.worse).toEqual([]);
    expect(judged.stated).toContain("a typed letter before an equal deleted one (worse than main)");
    expect(judged.head.collectedArrived).toBe(true);
    expect([aliceRead(judged.head), aliceRead(judged.bare), aliceRead(judged.main)]).toEqual([
      "o0 c (by human:alice) | o1 c (by human:alice) | o2 a (by human:alice) | o3 a (by human:alice) | a1 a (by human:alice) | c0 c (by human:carol) | o4 b (emphasis, by human:alice)",
      "o0 c (by human:alice) | a1 a (by human:alice) | c0 c (by human:carol) | o4 b (emphasis, by human:alice) | a0 b (by human:alice)",
      "o0 c (by human:alice) | o1 c (by human:alice) | o2 a (by human:alice) | o3 a (by human:alice) | a1 a (by human:alice) | c0 c (by human:carol) | o4 b (emphasis, by human:alice) | a0 b (by human:alice)",
    ]);
    const control = await judgeSeed(28, "the typed letter before a deleted one");
    expect(surfacesOf(control, "lost")).not.toEqual([]);
    expect(control.verdict.slice(0, 3)).toBe("(b)");
  });

  test("seed 37, with a third writer, carries Carol's R and Q, which Alice never had, to the place the run with no structural edit gives them: the head reads a0 d, o0 a, c0 R, c1 Q, o6 a, o7 d on every surface, and nothing is found or stated; with the carry taken away (a control), they are lost on every surface", async () => {
    const judged = await judgeSeed(37);
    for (const read of judged.head.reads.values()) {
      expect(read.map(({ id, letter }) => `${judged.head.nameOf(id)} ${letter}`)).toEqual([
        "a0 d",
        "o0 a",
        "c0 R",
        "c1 Q",
        "o6 a",
        "o7 d",
      ]);
    }
    expect(judged.verdict).toBe("pass");
    expect(judged.findings).toEqual([]);
    expect(judged.stated).toEqual([]);
    const control = await judgeSeed(37, "the carry");
    expect(surfacesOf(control, "lost")).toEqual([...control.head.reads.keys()]);
  });

  test("beside a third writer or the typist's Undo, a carry that does nothing blocks on letters: judged on main's run, which has no carry (a control of the carry), seed 37, where Carol types a run of two letters, loses her c0 and c1 on every surface, and seed 70, with Bob's Undo, loses break 2 on every surface, letters the record and the run with no structural edit keep, as at main; with the third-writer family's bound taken away (a control), seed 37's losses read under that family", async () => {
    const losses = async (run: number) => lostBySurface(await judgeSeed(run, "the carry"));
    expect(await losses(37)).toEqual(
      ["alice", "carol", "bob", "server"].map((surface) => [surface, ["c0:lacked", "c1:lacked"]])
    );
    expect(await losses(70)).toEqual(
      ["alice", "bob", "server"].map((surface) => [surface, ["break 2:lacked"]])
    );
  });

  test("seed 756, judged with no carry: Carol's paste reused o0's item, and every surface loses exactly her pasted c2 and break 0, as at main", async () => {
    const control = await judgeSeed(756, "the carry");
    expect(control.verdict.slice(0, 3)).toBe("(c)");
    expect(lostBySurface(control)).toEqual(
      [...control.head.reads.keys()].map((surface) => [surface, ["break 0:lacked", "c2:lacked"]])
    );
  });

  test("seed 78 loses Carol's Q c0, as main loses it, beside letters only her own edit touched, which vouch for none of that edit's letters, so it blocks as at main on every surface; without the family (a control), it blocks too", async () => {
    const judged = await judgeSeed(78);
    expect(judged.verdict.slice(0, 3)).toBe("(c)");
    expect(lostBySurface(judged)).toEqual(
      [...judged.head.reads.keys()].map((surface) => [surface, ["c0:lacked"]])
    );
    const control = await judgeSeed(78, "the third-writer family");
    expect(surfacesOf(control, "lost")).not.toEqual([]);
  });

  /**
   * Reads written by hand for a row: each word `name=letter` is a token whose id is the name,
   * with `@writer` for that writer's authorship mark, `*` for a strong mark and `_` for a hard
   * break; a name read again ends in `'`, and an item the record names no letter of is `?k`.
   */
  const written = (words: string): Token[] =>
    words.split(" ").map((word) => {
      const [id, form] = word.split("=");
      if (form === "_") return { id, letter: undefined, look: BREAK };
      const [letter, by] = form.replace("*", "").split("@");
      const marks = [
        ...(by === undefined ? [] : [["proofAuthored", { by: `human:${by}`, id: null }]]),
        ...(form.endsWith("*") ? [["strong", {}]] : []),
      ];
      return { id, letter, look: `${letter}${JSON.stringify(marks)}` };
    });
  const writtenRun = (words: string, fields: Partial<Played> = {}): Played =>
    stubbed({
      nameOf: (id: string) => (id.startsWith("?") ? undefined : id.replace(/'+$/, "")),
      reads: new Map([["server", written(words)]]),
      ...fields,
    });
  /** The record of the letters `words` writes, each needed, in its look. */
  const recordOf = (words: string): Played["record"] =>
    written(words).map(({ id, look }) => ({
      carried: false,
      letter: bareLook(look),
      look,
      name: id,
      needed: true,
    }));
  /** A page's carry that wrote the items `ids`. */
  const carrying =
    (...ids: string[]) =>
    (read: readonly Token[]) =>
      new Map(read.flatMap(({ id }) => (ids.includes(id) ? [[id, id] as const] : [])));

  test("an item the record names no letter of stands in for a lost letter only in the look the run with no structural edit gives that letter, and is then judged at that letter's place: Carol's strong x, lost, read as the seed's plain x at the end, blocks; read in her look at her x's place, it stands in for it and nothing blocks; with any item of that character standing in, as before (a control), the plain x at the end passes", () => {
    const words = "o0=a c0=x@carol* o1=b";
    const bare = writtenRun(words, { record: recordOf(words) });
    const found = (heads: string) =>
      judged({ bare, head: writtenRun(heads, { record: bare.record }), main: bare }).findings.map(
        ({ kind }) => kind
      );
    expect(found("o0=a o1=b ?1=x@seed")).toEqual(["lost", "extra"]);
    expect(found("o0=a ?1=x@carol* o1=b")).toEqual([]);
  });

  test("a name read more often than the record allows is extra by name, not netted against a lost letter of its writer: where Carol's x c0 reads twice and her x c1 is lost, the lost c1 blocks, and the second c0 reads once more under the thirteenth case; netted as one writer's letters, as before (a control), nothing blocks", () => {
    const words = "o0=a c0=x o1=b c1=x o2=c";
    const bare = writtenRun(words, { record: recordOf(words) });
    const main = writtenRun("o0=a o1=b c1=x o2=c");
    const head = writtenRun("o0=a c0=x c0'=x o1=b o2=c", { record: bare.record });
    const found = judged({ bare, head, main });
    expect(found.findings.map(({ items, kind }) => `${kind} ${items}`)).toEqual(["lost c1:kept"]);
    expect(found.stated).toContain("the thirteenth case (worse than main)");
  });

  test("the thirteenth case lets a character Bob or Carol typed read once more, per name: Carol's x read twice stands under it, read three times blocks one extra, and Bob's hard break read twice blocks; without the case (a control), the x read twice blocks; counted by the group's names, breaks included, as before (a control), neither the x read three times nor the break blocks", () => {
    const extras = (words: string, heads: string, without?: Without) => {
      const bare = writtenRun(words, { record: recordOf(words) });
      const head = writtenRun(heads, { record: bare.record });
      const { findings, stated } = judged({ bare, head, main: bare, without });
      return [findings.map(({ kind }) => kind), [...new Set(stated)]];
    };
    const words = "o0=a c0=x c1=x o1=b";
    expect(extras(words, "o0=a c0=x c0'=x c1=x o1=b")).toEqual([
      [],
      ["the thirteenth case (worse than main)"],
    ]);
    expect(extras(words, "o0=a c0=x c0'=x c0''=x c1=x o1=b")).toEqual([
      ["extra"],
      ["the thirteenth case (worse than main)"],
    ]);
    expect(extras("o0=a b0=_ o1=b", "o0=a b0=_ o1=b b0'=_")).toEqual([["extra"], []]);
    expect(extras(words, "o0=a c0=x c0'=x c1=x o1=b", "the thirteenth case's copies")).toEqual([
      ["extra"],
      [],
    ]);
  });

  test("the thirteenth case takes no letter the record deletes: Bob's deleted q read once where main lacks it blocks extra, a late-deleted q read twice blocks one extra beside the late delete, and a q that comes back read twice blocks one extra beside the comeback; with the case open to a deleted name, as before (a control), each passes", () => {
    const words = "o0=a o1=b";
    const bare = writtenRun(words, { record: recordOf(words) });
    const found = (heads: string, mains: string, fields: Partial<Played> = {}) => {
      const head = writtenRun(heads, {
        deletedNames: new Set(["b0"]),
        record: bare.record,
        ...fields,
      });
      const { findings, stated } = judged({ bare, head, main: writtenRun(mains) });
      return [findings.map(({ kind }) => kind), [...new Set(stated)]];
    };
    expect(found("o0=a b0=q o1=b", words)).toEqual([["extra"], []]);
    expect(
      found("o0=a b0=q b0'=q o1=b", words, {
        carries: carrying("b0", "b0'"),
        lateDeleted: new Set(["b0"]),
      })
    ).toEqual([["extra"], ["the late delete (worse than main)"]]);
    expect(found("o0=a b0=q b0'=q o1=b", "o0=a b0=q o1=b")).toEqual([
      ["extra"],
      ["the second case's comeback"],
    ]);
  });

  test("a letter the record deletes comes back once where the head and main both read it, under the second case's comeback: Bob deleted o3, which main reads; a head that reads o1 twice and not o3 blocks on the extra o1, and one that reads o3 stands under the comeback; counted across the deleted letters of its writer and letter, as before (a control), the o1 read twice passes", () => {
    const words = "o0=a o1=x o2=b";
    const bare = writtenRun(words, { record: recordOf(words) });
    const main = writtenRun("o0=a o1=x o2=b o3=x");
    const found = (heads: string) => {
      const head = writtenRun(heads, { deletedNames: new Set(["o3"]), record: bare.record });
      const { findings, stated } = judged({ bare, head, main });
      return [findings.map(({ kind }) => kind), [...new Set(stated)]];
    };
    expect(found("o0=a o1=x o2=b o1'=x")).toEqual([["extra"], []]);
    expect(found("o0=a o1=x o2=b o3=x")).toEqual([[], ["the second case's comeback"]]);
  });

  test("a letter Bob typed that the record deletes and holds no entry of, which comes back where main reads it too, is judged against main for order and look: his b read where main reads it passes; read at the end, where main reads it after o0, it blocks; read strong where main reads it plain, it blocks; sent to the run with no structural edit, which lacks it, as before (a control), neither blocks", () => {
    const bare = writtenRun("o0=a o1=c o2=d");
    const main = writtenRun("o0=a b0=b o1=c o2=d");
    const found = (heads: string) => {
      const head = writtenRun(heads, {
        deletedNames: new Set(["b0"]),
        edited: new Map([["b0", ["delete"]]]),
        twoWriters: true,
      });
      const judging = { bare, head, main };
      return [...orderOn(judging, "server").findings, ...looksOn(judging, "server").findings].map(
        ({ atMain, kind }) => `${kind} ${atMain}`
      );
    };
    expect(found("o0=a b0=b o1=c o2=d")).toEqual([]);
    expect(found("o0=a o1=c o2=d b0=b")).toEqual(["order false"]);
    expect(found("o0=a b0=b* o1=c o2=d")).toEqual(["look false"]);
  });

  test("Bob's hard break that Alice never had, which Carol deleted and whose delete reached his page after the copy, reads once where main lacks it, under the late delete, worse than main; without that case (a control), it blocks", () => {
    const words = "o0=a o1=b";
    const bare = writtenRun(words, { record: recordOf(words) });
    const head = writtenRun("o0=a b0=_ o1=b", {
      carries: carrying("b0"),
      deletedNames: new Set(["b0"]),
      lateDeleted: new Set(["b0"]),
      record: bare.record,
    });
    const found = (without?: Without) => {
      const { findings, stated } = judged({ bare, head, main: bare, without });
      return [findings.map(({ kind }) => kind), [...new Set(stated)]];
    };
    expect(found()).toEqual([[], ["the late delete (worse than main)"]]);
    expect(found("the late delete")).toEqual([["extra"], []]);
  });

  test("the items main holds that the carry did not place stand in main's order, Alice's later letters among them: with her later y after o0, as main reads it, and Carol's carried x after o1, at its place among the copy's letters as the run with no structural edit gives it, nothing blocks; y and o1 swapped against main block worse than main, and x moved before o1 blocks; judged against that run, as before (a control), the first blocks as at main", () => {
    const main = writtenRun("o0=a a0=y o1=b o2=c");
    const head = (words: string) =>
      writtenRun(words, { carries: carrying("c0"), later: new Set(["a0"]), twoWriters: true });
    const found = (bare: Played, played: Played, without?: Without) =>
      orderOn({ bare, head: played, main, without }, "server").findings.map(
        ({ atMain, kind }) => `${kind} ${atMain}`
      );
    const bare = writtenRun("o0=a o1=b a0=y c0=x o2=c");
    const placed = head("o0=a a0=y o1=b c0=x o2=c");
    expect(found(bare, placed)).toEqual([]);
    expect(found(bare, head("o0=a o1=b a0=y c0=x o2=c"))).toEqual(["order false"]);
    expect(found(bare, head("o0=a a0=y c0=x o1=b o2=c"))).toEqual(["order false"]);
    expect(found(bare, placed, "unplaced items against main")).toEqual(["order true"]);
  });

  test("a pair that holds an item the carry placed keeps the run with no structural edit as its reference, though main is the reference for the items main holds and the carry did not place: o1 and o0 swapped across Carol's carried x, into main's order, block, and so does the carry's o1, written again for its run, moved before o0 where the copy's o1 stands after it; with the items judged against main taken in the head's order across the whole run, or chosen by name (a control each), each passes", () => {
    const found = (bare: string, main: string, head: string, carried: string) =>
      orderOn(
        {
          bare: writtenRun(bare),
          head: writtenRun(head, { carries: carrying(carried), twoWriters: true }),
          main: writtenRun(main),
        },
        "server"
      ).findings.map(({ atMain, kind }) => `${kind} ${atMain}`);
    expect(found("o0=a o1=b c0=x", "o1=b o0=a", "o1=b o0=a c0=x", "c0")).toEqual([]);
    expect(found("o0=a c0=x o1=b", "o1=b o0=a", "o1=b c0=x o0=a", "c0")).toEqual(["order false"]);
    expect(found("o0=a o1=b", "o0=a o1=b", "o0=a o1'=b o1=b", "o1'")).toEqual([]);
    expect(found("o0=a o1=b", "o0=a o1=b", "o1'=b o0=a o1=b", "o1'")).toEqual(["order false"]);
  });

  test("where the carry's write of a copy letter reads before the copy's own item, that copy letter keeps its pairs with carried items against the run with no structural edit: Bob's b in Alice's copy after Carol's carried x, where that run reads it before x, blocks, though the carry's twin of b reads before x; judged with the twin in the comparison alone, as before (a control), nothing blocks", () => {
    const bare = writtenRun("o0=a b0=b c0=x o2=c");
    const main = writtenRun("o0=a b0=b o2=c");
    const twin = { displaced: false, letter: "b", look: "b[]", page: "Bob" };
    const head = writtenRun("o0=a b0'=b c0=x b0=b o2=c", {
      carries: carrying("c0"),
      record: [{ carried: false, letter: "b", look: "b[]", name: "b0", needed: true }],
      twoWriters: true,
      writtenFor: (id) => (id === "b0'" ? twin : undefined),
    });
    expect(
      orderOn({ bare, head, main }, "server").findings.map(({ kind, pairs }) => [kind, pairs])
    ).toEqual([["order", [["c0:lacked", "b0:kept"]]]]);
  });

  test("an order finding against the run with no structural edit lists only pairs that hold an item judged against that run: where the head reads o1 a0 o0, that run o0 a0 o1 and main o0 o1, main's comparison lists o1 o0, and that run's lists o1 a0 and a0 o0", () => {
    const order = orderOn(
      {
        bare: writtenRun("o0=a a0=x o1=b"),
        head: writtenRun("o1=b a0=x o0=a"),
        main: writtenRun("o0=a o1=b"),
      },
      "server"
    );
    expect(order.findings.map(({ pairs }) => pairs)).toEqual([
      [["o1:kept", "o0:kept"]],
      [
        ["o1:kept", "a0:lacked"],
        ["a0:lacked", "o0:kept"],
      ],
    ]);
  });

  test("in the third-writer family no item vouches for its own pair: Carol's c0, which the record holds only as carried, reads after o1 as main reads it, where the run with no structural edit reads it before o1; with c0 the only neighbour of o1 the family takes, the pair o1 c0 blocks", () => {
    const record = [{ carried: true, letter: "x", look: "x[]", name: "c0", needed: true }];
    const order = orderOn(
      {
        bare: writtenRun("o0=a c0=x o1=b o2=c"),
        head: writtenRun("o0=a o1=b c0=x o2=c", { record }),
        main: writtenRun("o0=a o1=b c0=x o2=c"),
      },
      "server"
    );
    expect(order.findings.map(({ kind, pairs }) => [kind, pairs])).toEqual([
      ["order", [["o1:kept", "c0:kept"]]],
    ]);
    expect(order.stated).toEqual([]);
  });

  test("a letter Carol typed vouches for no letter of the same edit: with no carry, where her c0 and c1 were one edit, a head that keeps c0 and loses c1, as main does, loses c1 as at main; a head that reads her c0 c1 after o1, as main does, where the run with no structural edit reads them before o1, blocks as at main on the pair c1 o1, whose only other neighbour is c0", () => {
    const edit = new Set(["c0", "c1"]);
    const sameEdit = new Map([
      ["c0", edit],
      ["c1", edit],
    ]);
    const words = "o0=a c0=x c1=y o1=b";
    const bare = writtenRun(words, { record: recordOf(words) });
    const keeps = writtenRun("o0=a c0=x o1=b", { record: bare.record, sameEdit });
    expect(
      judged({ bare, head: keeps, main: keeps }).findings.map(
        ({ atMain, items, kind }) => `${kind} ${items} ${atMain}`
      )
    ).toEqual(["lost c1:lacked true"]);
    const record = [...edit].map((name) => ({
      carried: true,
      letter: name === "c0" ? "x" : "y",
      look: `${name === "c0" ? "x" : "y"}[]`,
      name,
      needed: true,
    }));
    const moved = writtenRun(words, { record, sameEdit });
    expect(
      orderOn(
        { bare: writtenRun("o0=a o1=b c0=x c1=y"), head: moved, main: moved },
        "server"
      ).findings.map(({ atMain, kind, pairs }) => [kind, atMain, pairs])
    ).toEqual([
      [
        "order",
        true,
        [
          ["c0:kept", "o1:kept"],
          ["c1:kept", "o1:kept"],
        ],
      ],
    ]);
  });

  test("a touch by Carol's own edit vouches for none of that edit's letters: judged with no carry, seed 143 loses her c1 beside o3, which her edit wrote again in its merge, and seed 432 loses her c2 beside o3, which her paste deleted, each as at main on every surface; seed 614's c0 and c1, beside o2, which her edit deleted and Bob's Undo restored, stand under the third-writer family", async () => {
    for (const [run, letter] of [
      [143, "c1:lacked"],
      [432, "c2:lacked"],
    ] as const) {
      const control = await judgeSeed(run, "the carry");
      expect(control.verdict.slice(0, 3)).toBe("(c)");
      expect(lostBySurface(control)).toEqual(
        [...control.head.reads.keys()].map((surface) => [surface, [letter]])
      );
    }
    const restored = await judgeSeed(614, "the carry");
    expect(restored.findings).toEqual([]);
    expect(restored.stated).toContain("a third writer or the Undo");
  });

  test("a carried run and the items its writer never saw, typed at one place, stand in either order, each whole and in its own order, the run strictly between its nearest names on each side in its writer's view that the copy holds: Carol's p q after Alice's y z, which Carol never saw, between x and w, pass; past w, or split by y z, they block; with y z seen by Carol, or without the items the run's writer never saw in that exception (a control each), they block", () => {
    const bare = writtenRun("o0=x c0=p c1=q a0=y a1=z o1=w");
    const main = writtenRun("o0=x a0=y a1=z o1=w");
    const head = (words: string, unseen = ["a0", "a1"]) =>
      writtenRun(words, {
        around: (name) =>
          name.startsWith("c")
            ? { left: "o0", right: "o1" }
            : { left: undefined, right: undefined },
        carries: carrying("c0", "c1"),
        twoWriters: true,
        unseenBy: new Map([["Carol", new Set(unseen)]]),
      });
    const order = (played: Played, without?: Without) => {
      const { findings, stated } = orderOn({ bare, head: played, main, without }, "server");
      return [findings.map(({ kind }) => kind), [...new Set(stated)]];
    };
    const either = head("o0=x a0=y a1=z c0=p c1=q o1=w");
    expect(order(either)).toEqual([[], ["either order"]]);
    expect(order(head("o0=x a0=y a1=z o1=w c0=p c1=q"))).toEqual([["order"], []]);
    expect(order(head("o0=x a0=y c0=p a1=z c1=q o1=w"))).toEqual([["order"], []]);
    expect(order(head("o0=x a0=y a1=z c0=p c1=q o1=w", []))).toEqual([["order"], []]);
    expect(order(either, "either order by the record")).toEqual([["order"], []]);
  });

  test("an item the carry's write record names holds, as the write wrote it, the letter that one writer the record gives that name gave it, by that writer's page but where it stands by place for an item the write displaced, and that writer's mark but where the looks' family lets a look differ: seed 1288's three are so, and nothing blocks; an entry naming another item, one in another letter, one in another writer's mark where no looks rule lets it differ, one by another page in that writer's mark, one by another page in that page's mark, or a displaced one in another writer's mark with the family's run taken away (a control each), blocks on every surface; Carol's a c0, written and read in Bob's mark beside the seed's a, and the displaced a in Carol's mark pass the write check, and with the family's run taken away (a control) c0 blocks there and in its look", async () => {
    const judged = await judgeSeed(1288);
    const surfaces = [...judged.head.reads.keys()];
    const found = (head: Played, without?: Without) =>
      surfaces.flatMap(
        (surface) =>
          looksOn({ bare: judged.bare, head, main: judged.main, without }, surface).findings
      );
    const writes = (head: Played, without?: Without) =>
      found(head, without).filter(({ kind }) => kind === "write");
    expect(writes(judged.head)).toEqual([]);
    const named = (judged.head.reads.get("server") ?? []).flatMap(({ id }) => {
      const write = judged.head.writtenFor(id);
      return write === undefined ? [] : [{ id, name: judged.head.nameOf(id), write }];
    });
    expect(
      named.map(({ name, write }) => `${name} ${write.page} ${write.letter} ${write.displaced}`)
    ).toEqual(["c0 Carol a false", "c2 Carol Q false", "o2 Carol a true"]);
    const [typed, carried, displaced] = named;
    const corrupt = (
      id: string,
      change: Partial<NonNullable<ReturnType<Played["writtenFor"]>>>
    ): Played => ({
      ...judged.head,
      writtenFor: (each) => {
        const write = judged.head.writtenFor(each);
        return each === id && write !== undefined ? { ...write, ...change } : write;
      },
    });
    const bobs = (look: string | undefined) => look?.replace("human:carol", "human:bob");
    const another: Played = {
      ...judged.head,
      nameOf: (id) => (id === carried.id ? "c0" : judged.head.nameOf(id)),
    };
    expect(writes(another)).toHaveLength(surfaces.length);
    expect(writes(corrupt(carried.id, { letter: "R" }))).toHaveLength(surfaces.length);
    expect(writes(corrupt(carried.id, { look: bobs(carried.write.look) }))).toHaveLength(
      surfaces.length
    );
    expect(writes(corrupt(carried.id, { page: "Bob" }))).toHaveLength(surfaces.length);
    expect(
      writes(corrupt(carried.id, { look: bobs(carried.write.look), page: "Bob" }))
    ).toHaveLength(surfaces.length);
    const misplaced = corrupt(displaced.id, {
      look: displaced.write.look?.replace("human:seed", "human:carol"),
    });
    expect(writes(misplaced)).toEqual([]);
    expect(writes(misplaced, "looks in a run")).toHaveLength(surfaces.length);
    const restyled: Played = {
      ...corrupt(typed.id, { look: bobs(typed.write.look) }),
      reads: new Map(
        [...judged.head.reads].map(([surface, read]) => [
          surface,
          read.map((token) =>
            token.id === typed.id ? { ...token, look: bobs(token.look) ?? token.look } : token
          ),
        ])
      ),
    };
    // The findings `head` adds to the plain head's, each once.
    const beyond = (head: Played, without?: Without) => {
      const plain = found(judged.head, without).map(({ kind, items }) => `${kind} ${items ?? ""}`);
      return found(head, without).flatMap(({ kind, items }) => {
        const k = plain.indexOf(`${kind} ${items ?? ""}`);
        if (k < 0) return [`${kind} ${items ?? ""}`];
        plain.splice(k, 1);
        return [];
      });
    };
    expect(beyond(restyled)).toEqual([]);
    expect(beyond(restyled, "looks in a run")).toEqual(
      surfaces.flatMap(() => ["write ", "look c0:lacked"])
    );
  });

  test("a copy item that a recorded edit of a third writer touched, which the carry did not place, stands in main's order: Carol's format change of o1, read where main reads it but not where the run with no structural edit does, passes; judged against that run, as before (a control), it blocks as at main", () => {
    const bare = writtenRun("o0=a o2=c o1=b");
    const main = writtenRun("o0=a o1=b o2=c");
    const head = writtenRun("o0=a o1=b o2=c", {
      edited: new Map([["o1", ["format change"]]]),
      twoWriters: true,
    });
    const order = (without?: Without) =>
      orderOn({ bare, head, main, without }, "server").findings.map(
        ({ atMain, items }) => `${items} ${atMain}`
      );
    expect(order()).toEqual([]);
    expect(order("unplaced items against main")).toEqual(["o1:kept true"]);
  });

  test("an item main lacks is taken into main's read for its look only right before the item main holds that follows it in the head's read: Carol's carried a, written in the seed's look where the run with no structural edit reads it strong in her mark, before her x and then the seed's a, blocks; taken in before the next item main holds wherever it stands, as before (a control), its look passes in the looks' family", () => {
    const bare = writtenRun("c0=a@carol* c1=x@carol o0=a@seed");
    const head = writtenRun("c0=a@seed c1=x@carol o0=a@seed", { twoWriters: true });
    const main = writtenRun("o0=a@seed");
    expect(
      looksOn({ bare, head, main }, "server").findings.map(({ items }) => items?.join(" "))
    ).toEqual(["c0:lacked"]);
  });

  test("under the no-marker reading an item a typist typed is lost only as at main, and only where her page took the unmarked answer: Bob's hard break and Carol's letter, where main keeps them, block; where main loses them too, they read under that limit; where the answer brought no such page, they block; with no as-at-main condition, as before (a control), the first pass too", () => {
    const words = "o0=a b0=_ c0=x@carol o1=b";
    const bare = writtenRun(words, { record: recordOf(words) });
    const head = (unmarked: string[]) =>
      writtenRun("o0=a o1=b", {
        record: bare.record,
        twoWriters: true,
        unmarked: new Set(unmarked),
      });
    const found = (played: Played, main: Played) => {
      const { findings, stated } = lettersOn({ bare, head: played, main }, "server");
      return [findings.map(({ atMain, items }) => `${items} ${atMain}`), [...new Set(stated)]];
    };
    expect(found(head(["Bob", "Carol"]), bare)).toEqual([["b0:kept false", "c0:kept false"], []]);
    const lost = head(["Bob", "Carol"]);
    expect(found(lost, lost)).toEqual([[], ["the no-marker reading"]]);
    const neither = head([]);
    expect(found(neither, neither)).toEqual([["b0:lacked true", "c0:lacked true"], []]);
  });

  test("beside a third writer or the Undo, an order pair that holds an item main lacks stands only at that family's carried place, whichever of the pair's items the comparison names: the page's carried y after Bob's z, which the record holds only as carried, where the run with no structural edit reads y first, beside the Undo's restore of the a before z but beside no such edit itself, blocks; judged by the item the comparison names alone, as before (a control), it passes", () => {
    const bare = writtenRun("o0=a b2=y b1=z o1=b c1=c");
    const main = writtenRun("o0=a b1=z o1=b c1=c");
    const head = writtenRun("o0=a b1=z b2=y o1=b c1=c", {
      carries: carrying("b2"),
      record: [{ carried: true, letter: "z", look: "z[]", name: "b1", needed: true }],
      thirdEdited: new Map([["o0", [new Set<string>()]]]),
    });
    expect(orderOn({ bare, head, main }, "server").findings.map(({ kind }) => kind)).toEqual([
      "order",
    ]);
  });

  test("beside a third writer or the Undo, a carried letter away from its place stands at that family's carried place only beside a letter that writer's or the Undo's recorded edits touched, which the page does not carry: right before Carol's x it stands; right after her x, which then is the other item of its pair and vouches for neither, it blocks, and between letters nobody edited it blocks; with the need of such a neighbour taken away (a control), it stands there too", () => {
    const bare = writtenRun("o0=a b2=y o1=b o2=c o3=d c0=x");
    const main = writtenRun("o0=a o1=b o2=c o3=d c0=x");
    const order = (words: string, without?: Without) =>
      orderOn(
        {
          bare,
          head: writtenRun(words, {
            carries: carrying("b2"),
            thirdEdited: new Map([["o1", [new Set<string>()]]]),
          }),
          main,
          without,
        },
        "server"
      ).findings.map(({ kind }) => kind);
    expect(order("o0=a o1=b o2=c o3=d b2=y c0=x")).toEqual([]);
    expect(order("o0=a o1=b o2=c o3=d c0=x b2=y")).toEqual(["order"]);
    expect(order("o0=a o1=b o2=c b2=y o3=d c0=x")).toEqual(["order"]);
    expect(order("o0=a o1=b o2=c b2=y o3=d c0=x", "carried places beside any letter")).toEqual([]);
  });

  test("a carried run at the start of a gap of letters Alice typed before her structural edit that no typist saw stands there only before the whole gap, which keeps its order: read inside the gap it blocks, and read before the whole gap it passes; walked against the run in the other direction, as before (a control), the first passes and the second blocks", () => {
    const bare = writtenRun("o0=a a1=p a2=q c2=x o1=b");
    const main = writtenRun("o0=a a1=p a2=q o1=b");
    const order = (words: string) =>
      orderOn(
        {
          bare,
          head: writtenRun(words, {
            carries: carrying("c2"),
            twoWriters: true,
            unseen: new Set(["a1", "a2"]),
          }),
          main,
        },
        "server"
      );
    expect(order("o0=a a1=p c2=x a2=q o1=b").findings.map(({ kind }) => kind)).toEqual(["order"]);
    const whole = order("o0=a c2=x a1=p a2=q o1=b");
    expect([whole.findings, whole.stated]).toEqual([[], ["a run at a gap's start"]]);
  });

  test("the fourth case's rest after its copy is the typist's letters after the last one it matched, right after the copy of a deleted letter: Bob's later y z right after Alice's copy of the deleted e, with her m after them, stand under that case; right after another e of the copy, or with a letter he typed before the matched one, they block; with any equal letter main holds as the copy, as before (a control), both pass", () => {
    const record: Played["record"] = [
      ...recordOf("o0=e o1=x a0=m o3=w"),
      { carried: false, case: "fourth", letter: "e", look: "e[]", name: "b5", needed: false },
    ];
    const bare = writtenRun("o0=e o1=x a0=m b4=q b5=e b6=y b7=z o3=w");
    const main = writtenRun("o0=e o1=x o2=e a0=m o3=w");
    const order = (words: string) =>
      orderOn(
        {
          bare,
          head: writtenRun(words, { deletedNames: new Set(["o2"]), record, twoWriters: true }),
          main,
        },
        "server"
      );
    expect(order("o0=e o1=x o2=e b6=y b7=z a0=m o3=w").stated).toEqual([
      "the fourth case's rest after its copy (worse than main)",
    ]);
    expect(order("o0=e b6=y b7=z o1=x o2=e a0=m o3=w").findings.map(({ kind }) => kind)).toEqual([
      "order",
    ]);
    expect(
      order("o0=e o1=x o2=e b4=q b6=y b7=z a0=m o3=w").findings.map(({ kind }) => kind)
    ).toEqual(["order"]);
  });

  test("a carried item beside letters a rewrite around Bob's break wrote again may stand on either side of them, the carried items in their own order: y and z carried before the rewritten c, in their own order, stand under that stated place case, and y and z after it in the other order than the run with no structural edit block; without the case (a control), y and z before c block too; left out whatever their order, as before (a control), y and z after c in the other order pass", () => {
    const bare = writtenRun("o0=a o2=c b2=y b3=z o1=b");
    const main = writtenRun("o0=a o2=c o1=b");
    const order = (heads: string, without?: Without) => {
      const head = writtenRun(heads, {
        carries: carrying("b2", "b3"),
        edited: new Map([["o2", ["move by a break"]]]),
        twoWriters: true,
      });
      const { findings, stated } = orderOn({ bare, head, main, without }, "server");
      return [findings.map(({ kind }) => kind), [...new Set(stated)]];
    };
    expect(order("o0=a b2=y b3=z o2=c o1=b")).toEqual([
      [],
      ["a carried item beside rewritten letters"],
    ]);
    expect(order("o0=a o2=c b3=z b2=y o1=b")).toEqual([["order"], []]);
    expect(order("o0=a b2=y b3=z o2=c o1=b", "rewritten stretches")).toEqual([["order"], []]);
  });

  test("a third writer's run and the letters Alice typed at its place unseen by that writer stand in either order, each whole and in its own order; a run split, or reversed, does not fit", () => {
    // x and w are the seed's; Alice typed y z between them, and Carol, who saw only the seed,
    // typed p q there.
    const writers: Record<string, string> = {
      p: "carol",
      q: "carol",
      w: "seed",
      x: "seed",
      y: "alice",
      z: "alice",
    };
    const look = (letter: string) =>
      `${letter}[["proofAuthored",{"by":"human:${writers[letter]}","id":null}]]`;
    const slots: Slot[] = [..."xyzw"].map((letter) => ({ look: look(letter), needed: true }));
    const carol = (withRun: boolean): Carried[] =>
      [..."pq"].map((letter, at) => ({
        hi: 3,
        lo: 1,
        look: look(letter),
        name: `c${at}`,
        needed: true,
        ...(withRun ? { run: { at, splits: new Set([2]) } } : {}),
      }));
    const fits = (text: string, withRun = true) =>
      documentOf(slots, carol(withRun), 0).fits(
        [...text].map((letter, at) => ({ id: `9:${at}`, letter, look: look(letter) }))
      ) !== undefined;
    expect(fits("xpqyzw")).toBe(true);
    expect(fits("xyzpqw")).toBe(true);
    expect(fits("xpyzqw")).toBe(false);
    expect(fits("xqpyzw")).toBe(false);
    expect(fits("xypqzw")).toBe(false);
    // Carol's letters without the run: each stands anywhere in its place, in any order.
    expect(fits("xpyzqw", false)).toBe(true);
    expect(fits("xqpyzw", false)).toBe(true);
  });

  test("a letter the page carries beside a run of two or more letters equal to each other stands inside that run or at either end, only as the carry's own item; never past the run's end, never across a single letter, and never across letters that differ", () => {
    const look = (letter: string) => `${letter}[["proofAuthored",{"by":"human:seed","id":null}]]`;
    const bobs = 'a[["proofAuthored",{"by":"human:bob","id":null}]]';
    // Alice's text `text`, and Bob's a, which the carry wrote as 9:9, at `at` of it. Each read
    // holds a letter of her text, or A for Bob's a as `carriedAs`.
    const fitsWith = (text: string, at: number) => {
      const place = runPlace([...text], at, at);
      const carried: Carried = {
        hi: at,
        lo: at,
        look: bobs,
        name: "t0",
        needed: true,
        ...(place === undefined ? {} : { inRun: { ...place, items: new Set(["9:9"]) } }),
      };
      const document = documentOf(
        [...text].map((letter) => ({ look: look(letter), needed: true })),
        [carried],
        0
      );
      return (read: string, carriedAs = "9:9") =>
        document.fits(
          [...read].map((letter, k) =>
            letter === "A"
              ? { id: carriedAs, letter: "a", look: bobs }
              : { id: `8:${k}`, letter, look: look(letter) }
          )
        ) !== undefined;
    };
    // 1085's shape: x b b y are Alice's text, and Bob's a stands after her b's, which
    // y-prosemirror's diff wrote by place.
    expect(runPlace([..."xbby"], 3, 3)).toEqual({ hi: 3, lo: 1 });
    const run = fitsWith("xbby", 3);
    expect(run("xbbAy")).toBe(true);
    expect(run("xbAby")).toBe(true);
    expect(run("xAbby")).toBe(true);
    expect(run("Axbby")).toBe(false);
    expect(run("xbbyA")).toBe(false);
    // Another item of the same letter keeps the carried letter's own place.
    expect(run("xbAby", "7:0")).toBe(false);
    expect(run("xbbAy", "7:0")).toBe(true);
    // One letter beside it is no run: Bob's a does not hop over it.
    expect(runPlace([..."xby"], 2, 2)).toBeUndefined();
    const hop = fitsWith("xby", 2);
    expect(hop("xbAy")).toBe(true);
    expect(hop("xAby")).toBe(false);
    expect(hop("xbyA")).toBe(false);
    // Nor are two letters that differ.
    expect(runPlace([..."xbcy"], 3, 3)).toBeUndefined();
    const differ = fitsWith("xbcy", 3);
    expect(differ("xbcAy")).toBe(true);
    expect(differ("xbAcy")).toBe(false);
    expect(differ("xAbcy")).toBe(false);
  });
});

describe("the carry deletes no letter another writer typed where it equals one Bob deleted", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`in xw Alice types abc after x; Bob deletes her b, and she sees it; in one merged frame she Tabs and types b after c, through the ${relay} relay: xacbw`, async () => {
      await withRoom("- first\n- xw\n- last\n", { relay }, async (room) => {
        const { alice, bob } = room;
        const unitId = textblockId(bob.view.state.doc, "xw");
        aliceTypes(1, "abc")(room, unitId);
        room.sync();
        await room.settle();
        deletesAt(bob.view, unitId, 2);
        room.sync();
        await room.settle();
        alicePresses("Tab")(room, unitId);
        aliceTypes(3, "b")(room, unitId);
        room.send(alice, true);
        await room.settle();
        expectHeld(room, unitId, { text: "xacbw" });
      });
    });

    test(`in xyazw Bob deletes a, then y, then undoes the delete of y; Alice, stale, types a after x and Tabs, in one merged frame, through the ${relay} relay: her a stays`, async () => {
      await withRoom("- first\n- xyazw\n- last\n", { relay, undo: "local" }, async (room) => {
        const { alice, bob } = room;
        const unitId = textblockId(bob.view.state.doc, "xyazw");
        deletesAt(bob.view, unitId, 2);
        bob.view.dispatch(closeHistory(bob.view.state.tr));
        deletesAt(bob.view, unitId, 1);
        expect(pressKey(bob.view, "Mod-z").defaultPrevented).toBe(true);
        aliceTypes(1, "a")(room, unitId);
        alicePresses("Tab")(room, unitId);
        room.send(alice, true);
        room.send(bob);
        await room.settle();
        expectConverged(room);
        // v33's twelfth case lets Bob's a back, after y; Alice's a, after x, stays either way.
        expect(textOf(elementById(room.server, unitId))).toBeOneOf(["xayzw", "xayazw"]);
      });
    });

    // A third writer's paste may read as at main, never worse.
    test(`in xyazw Bob deletes a; Carol, who saw it, pastes QzR over yzw; Alice, stale, Tabs and types a at the end, in one merged frame, through the ${relay} relay: no worse than main against xQzRa`, async () => {
      await expectNoWorseThanMain(
        "- first\n- xyazw\n- last\n",
        { carol: true, relay },
        "xyazw",
        async (room, unitId) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no third page");
          alicePresses("Tab")(room, unitId);
          aliceTypes(5, "a")(room, unitId);
          deletesAt(bob.view, unitId, 2);
          room.send(bob);
          await endOfTask();
          const { state } = carol.view;
          const from = positionIn(state.doc, unitId, 1);
          const to = positionIn(state.doc, unitId, 4);
          carol.view.dispatch(state.tr.replaceWith(from, to, state.schema.text("QzR")));
          room.send(carol);
          await endOfTask();
          room.send(alice, true);
        },
        ["x", "Q", "z", "R", "a (by human:bob)"]
      );
    });
  }
});

describe("a letter Alice types at a text's end before a hard break, beside where Bob deleted an equal letter", () => {
  for (const relay of ["sender", "room"] as const) {
    for (const [herself, read] of [
      [false, ["a", "b", "b (by human:alice)", "<hardbreak>", "c", "d"]],
      [true, ["a", "<hardbreak>", "c", "d"]],
    ] as const) {
      const what = herself
        ? "Alice deletes b too, Tabs and types b at the end of a: her b is deleted"
        : "Alice Tabs and types b at the end of ab: Bob's b comes back beside hers, as at main";
      test(`in ab, a break, cd, Bob deletes b; ${what}, in one merged frame, through the ${relay} relay`, async () => {
        await withRoom("- first\n- ab\\\n  cd\n- last\n", { relay }, async (room) => {
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "ab\ncd");
          deletesAt(bob.view, unitId, 1);
          if (herself) deletesAt(alice.view, unitId, 1);
          alicePresses("Tab")(room, unitId);
          typesAs(alice.view, unitId, herself ? 1 : 2, "b", "human:alice");
          room.send(bob);
          room.send(alice, true);
          await room.settle();
          expectConverged(room);
          const looks = liveTokens(room.server, unitId).map(({ look }) => describeLook(look));
          expect(
            looks.map((look) => (look.startsWith("<hardbreak") ? "<hardbreak>" : look))
          ).toEqual([...read]);
        });
      });
    }
  }
});

// ---------------------------------------------------------------------------------------------
// The classes the listener reads.

/** A local transaction of a page's document that changed it, with the classes its meta names. */
interface Written {
  readonly carry: ItemRange[] | undefined;
  readonly promotion: readonly PromotionRange[] | undefined;
  readonly yielded: unknown;
  readonly inserted: number;
  readonly deleted: ItemRange[];
}

/** Records each local transaction of `doc` that changes it, as the listener reads its meta. */
function recordWrites(doc: Y.Doc): Written[] {
  const writes: Written[] = [];
  doc.on("afterTransaction", (transaction: Y.Transaction) => {
    if (!transaction.local) return;
    const client = doc.clientID;
    const inserted =
      (transaction.afterState.get(client) ?? 0) - (transaction.beforeState.get(client) ?? 0);
    const deleted: ItemRange[] = [];
    for (const [owner, ranges] of transaction.deleteSet.clients) {
      for (const { clock, len } of ranges)
        deleted.push({ id: { client: owner, clock }, length: len });
    }
    if (inserted === 0 && deleted.length === 0) return;
    writes.push({
      carry: transaction.meta.get(STRUCTURAL_CARRY_META),
      deleted,
      inserted,
      promotion: transaction.meta.get(PROMOTION_META),
      yielded: transaction.meta.get(PROMOTION_YIELD_META),
    });
  });
  return writes;
}

function classOf(write: Written): string {
  const classes = [
    write.carry === undefined ? "" : "carry",
    write.promotion === undefined ? "" : "promotion",
    write.yielded === undefined ? "" : "promotion yield",
  ].filter((name) => name !== "");
  return classes.length === 0 ? "ordinary" : classes.join(" + ");
}

/** The ids of the text `client` wrote into `doc`'s first header cell, live now. */
function headerTextIds(doc: Y.Doc, client: number): string[] {
  const table = doc
    .getXmlFragment("prosemirror")
    .toArray()
    .find((child) => child instanceof Y.XmlElement && child.nodeName === "table") as Y.XmlElement;
  const header = table.get(0) as Y.XmlElement;
  const ids: string[] = [];
  const visit = (type: Y.XmlElement | Y.XmlText): void => {
    if (type instanceof Y.XmlText) {
      for (let item = type._start; item !== null; item = item.right) {
        if (item.deleted || !(item.content instanceof Y.ContentString)) continue;
        if (item.id.client !== client) continue;
        for (let offset = 0; offset < item.length; offset += 1) {
          ids.push(`${client}:${item.id.clock + offset}`);
        }
      }
      return;
    }
    for (const child of type.toArray()) {
      if (child instanceof Y.XmlElement || child instanceof Y.XmlText) visit(child);
    }
  };
  visit(header);
  return ids;
}

function runIds(runs: readonly PromotionRun[]): string[] {
  return runs.flatMap(({ characters, start }) =>
    Array.from({ length: characters.length }, (_, k) => `${start.client}:${start.clock + k}`)
  );
}

describe("the listener classifies each local transaction", () => {
  test("several remote frames queue one carry write, whose dispatch of each run is marked", async () => {
    await withRoom(
      "- first\n- alpha\n\nGap\n\n- second\n- bravo",
      { relay: "room" },
      async (room) => {
        const { bob } = room;
        const units = ["alpha", "bravo"].map((text) => textblockId(bob.view.state.doc, text));
        const writes = recordWrites(bob.doc);
        for (const id of units) typesKept(bob.view, id);
        const before = units.map((id) => readUnit(bob.doc, id));
        for (const id of units) alicePresses("Tab")(room, id);
        writes.length = 0;
        room.send(room.alice);
        expect(writes).toEqual([]);
        await Promise.resolve();
        expect(writes.map(classOf)).toEqual(["carry", "carry"]);
        await room.settle();
        expectConverged(room);
        for (const doc of [room.alice.doc, bob.doc, room.server]) {
          expect(units.map((id) => readUnit(doc, id))).toEqual(before);
        }
      }
    );
  });

  for (const building of [false, true]) {
    for (const delivery of DELIVERIES) {
      const relay = delivery === "the sender relay" ? "sender" : "room";
      const writer = `${building ? "the progressive writer" : "the binding"}, through ${delivery}`;

      /** A room whose Bob writes through `writer`: the build held after its first batch. */
      async function inRoom(
        markdown: string,
        run: (room: Room, release: () => Promise<void>) => Promise<void>
      ): Promise<void> {
        const { promise, resolve } = Promise.withResolvers<void>();
        await withRoom(
          markdown,
          {
            bob: building
              ? {
                  betweenBatches: async (batchesDone) => {
                    if (batchesDone === 1) await promise;
                  },
                }
              : {},
            relay,
          },
          async (room) => {
            if (building) await endOfTask();
            expect(room.bob.handle === undefined).toBe(building);
            if (delivery === "a reconnect") room.disconnect(room.bob);
            try {
              await run(room, async () => {
                resolve();
                await room.bob.bound;
              });
            } finally {
              resolve();
              await room.bob.bound;
            }
          }
        );
      }

      const padded = (markdown: string) => (building ? `${markdown}\n\n${PARAGRAPHS}\n` : markdown);

      test(`a carry, then an ordinary edit, through ${writer}: the carry's writes read their class, deferred to the microtask`, async () => {
        await inRoom(padded(AZB_LIST), async (room, release) => {
          const { alice, bob } = room;
          const writes = recordWrites(bob.doc);
          const unitId = textblockId(bob.view.state.doc, "azb");
          const otherId = textblockId(bob.view.state.doc, "first");
          // A text carry and a compensating delete in one plan.
          deletesTheZ(bob.view, unitId);
          caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
          typeText(bob.view, "K");
          expect(writes.map(classOf)).toEqual(["ordinary", "ordinary"]);
          writes.length = 0;
          caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
          expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
          room.send(alice);
          if (delivery === "a reconnect") room.reconnect(bob);
          // The plan waits for the microtask: nothing is written inside the remote transaction.
          expect(writes).toEqual([]);
          await Promise.resolve();
          // The inserts went in at once; the delete waits for the adoption during the build.
          expect(writes.map(classOf)).toEqual(building ? ["carry"] : ["carry", "carry"]);
          if (building) {
            await release();
            expect(writes.map(classOf)).toEqual(["carry", "carry"]);
          }
          const deletes = writes.find((write) => write.inserted === 0);
          const inserts = writes.find((write) => write.inserted > 0);
          expect(deletes?.carry).toEqual(deletes?.deleted);
          expect(deletes?.carry).toHaveLength(1);
          expect(inserts?.carry).toEqual([]);
          writes.length = 0;
          // An ordinary edit right after a carry reads no class.
          caretAt(bob.view, positionIn(bob.view.state.doc, otherId));
          typeText(bob.view, "X");
          expect(writes.map(classOf)).toEqual(["ordinary"]);
          await room.settle();
          expectConverged(room);
          expect(textOf(elementById(alice.doc, unitId))).toBe("abK");
        });
      });

      test(`the marker's slot is cleared without a write or after a throw, through ${writer}`, async () => {
        await inRoom(padded(AZB_LIST), async (room) => {
          const { bob } = room;
          const carry = structuralCarryOf(bob.view);
          if (carry === undefined) throw new Error("the editor installed no structural carry");
          const writes = recordWrites(bob.doc);
          const unitId = textblockId(bob.view.state.doc, "azb");
          carry.marker.mark("carry", () => {});
          caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
          typeText(bob.view, "X");
          const failure = new Error("dispatch refused");
          expect(() =>
            carry.marker.mark("promotion", () => {
              throw failure;
            })
          ).toThrow(failure);
          typeText(bob.view, "Y");
          expect(writes.map(classOf)).toEqual(["ordinary", "ordinary"]);
        });
      });

      test(`a carry excludes only its item ids in an outer transaction, through ${writer}`, async () => {
        await inRoom(padded(AZB_LIST), async ({ bob }) => {
          const carry = structuralCarryOf(bob.view);
          if (carry === undefined) throw new Error("the editor installed no structural carry");
          const unitId = textblockId(bob.view.state.doc, "azb");
          const otherId = textblockId(bob.view.state.doc, "last");
          const writes = recordWrites(bob.doc);
          bob.doc.transact((transaction) => {
            carry.marker.mark("carry", () => {
              const at = positionIn(bob.view.state.doc, unitId, 1);
              bob.view.dispatch(
                bob.view.state.tr.delete(at, at + 1).setMeta(STRUCTURAL_CARRY_TR_META, true)
              );
            });
            expect(transaction.meta.has(STRUCTURAL_CARRY_META)).toBe(true);
            const at = positionIn(bob.view.state.doc, otherId, 1);
            bob.view.dispatch(bob.view.state.tr.delete(at, at + 1));
          });
          expect(writes.map(classOf)).toEqual(["carry"]);
          expect(writes[0].carry).toHaveLength(1);
          expect(writes[0].deleted).toHaveLength(2);
          expect(carry.log.characters(unitId)).toEqual([]);
          expect(carry.log.characters(otherId).map(({ content }) => content)).toEqual(["a"]);
        });
      });

      test(`a promotion and a promotion yield, through ${writer}`, async () => {
        await inRoom(padded(TABLE), async (room, release) => {
          const { alice, bob } = room;
          const writes = recordWrites(bob.doc);
          const client = bob.doc.clientID;
          const from = Y.getState(bob.doc.store, client);
          placeInCell(bob.view, 0, 0);
          expect(
            runTableTransaction(
              bob.view,
              tableItemTransaction(tableContext(bob.view), bob.view.state, "delete-row")
            )
          ).toBe(true);
          const promotions = writes.filter((write) => write.promotion !== undefined);
          expect(promotions.map(classOf)).toEqual(["promotion"]);
          expect(promotions[0].promotion).toEqual([
            {
              client,
              from,
              to: Y.getState(bob.doc.store, client),
            },
          ]);
          expect(structuralCarryOf(bob.view)?.promotions.size).toBe(1);
          writes.length = 0;
          // Alice promotes unseen: the higher client's run is yielded on Bob's page.
          alicePromotes(room);
          room.send(alice);
          if (delivery === "a reconnect") room.reconnect(bob);
          room.send(bob);
          if (building) {
            expect(writes.map(classOf)).toEqual([]);
            await release();
          }
          expect(writes.map(classOf)).toEqual(["promotion yield"]);
          await room.settle();
          expectConverged(room);
        });
      });

      test(`a carry and a promotion inside an open Yjs transaction, through ${writer}`, async () => {
        await inRoom(padded(LIST_AND_TABLE), async (room) => {
          const { alice, bob } = room;
          const writes = recordWrites(bob.doc);
          const carry = structuralCarryOf(bob.view);
          if (carry === undefined) throw new Error("the editor installed no structural carry");
          const unitId = textblockId(bob.view.state.doc, "azb");
          const lastId = textblockId(bob.view.state.doc, "last");
          caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
          typeText(bob.view, "K");
          caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
          expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
          room.send(alice);
          if (delivery === "a reconnect") room.reconnect(bob);
          writes.length = 0;
          // The carry and a deliberate delete of another character, in one outer transaction.
          bob.doc.transact(() => {
            carry.flush();
            const at = positionIn(bob.view.state.doc, lastId, 1);
            bob.view.dispatch(bob.view.state.tr.delete(at, at + 1));
          });
          expect(writes.map(classOf)).toEqual(["carry"]);
          expect(writes[0].carry).toEqual([]);
          // The log takes the ordinary delete the carry's transaction holds.
          expect(carry.log.characters(lastId).map(({ content }) => content)).toEqual(["a"]);
          writes.length = 0;
          // A promotion and another header insert, in one outer transaction.
          const client = bob.doc.clientID;
          const from = Y.getState(bob.doc.store, client);
          let to = 0;
          bob.doc.transact(() => {
            placeInCell(bob.view, 0, 0);
            expect(runTableAction(bob.view, tableContext(bob.view), "delete-row")).toBe(true);
            to = Y.getState(bob.doc.store, client);
            placeInCell(bob.view, 0, 1);
            typeText(bob.view, "Z");
          });
          expect(writes.map(classOf)).toEqual(["promotion"]);
          const [range] = writes[0].promotion ?? [];
          expect(range).toEqual({ client, from, to });
          const typed = headerTextIds(bob.doc, client).filter(
            (id) => Number(id.split(":")[1]) >= to
          );
          expect(typed).toHaveLength(1);
          const runs = runIds(readPromotionRuns(bob.doc, range));
          expect(runs.length).toBeGreaterThan(0);
          for (const id of typed) expect(runs).not.toContain(id);
          expect(carry.promotions.size).toBe(1);
        });
      });
    }
  }

  for (const undo of ["shared", "local"] as const) {
    for (const delivery of DELIVERIES) {
      const relay = delivery === "the sender relay" ? "sender" : "room";
      test(`a native Undo and Redo, ${undo}: no class, and the restore retires the log entry, through ${delivery}`, async () => {
        await withRoom(AZB_LIST, { relay, undo }, async (room) => {
          const { bob } = room;
          const writes = recordWrites(bob.doc);
          const log = structuralCarryOf(bob.view)?.log;
          if (log === undefined) throw new Error("the editor installed no structural carry");
          const unitId = textblockId(bob.view.state.doc, "azb");
          if (delivery === "a reconnect") room.disconnect(bob);
          deletesTheZ(bob.view, unitId);
          expect(log.characters(unitId)).toHaveLength(1);
          expect(pressKey(bob.view, "Mod-z").defaultPrevented).toBe(true);
          expect(textOf(elementById(bob.doc, unitId))).toBe("azb");
          expect(log.characters(unitId)).toHaveLength(0);
          expect(pressKey(bob.view, "Mod-Shift-z").defaultPrevented).toBe(true);
          expect(textOf(elementById(bob.doc, unitId))).toBe("ab");
          expect(log.characters(unitId)).toHaveLength(1);
          expect(writes.map(classOf)).toEqual(["ordinary", "ordinary", "ordinary"]);
          room.sync();
          if (delivery === "a reconnect") room.reconnect(bob);
          await room.settle();
          expectConverged(room);
        });
      });
    }
  }
});

describe("the carry deletes by item id", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`the copy's z of a logged delete, and another writer's typed z in the same merged frame, through the ${relay} relay and reconnect`, async () => {
      await withRoom(AZB_LIST, { carol: true, relay }, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no third page");
        const writes = recordWrites(bob.doc);
        const unitId = textblockId(bob.view.state.doc, "azb");
        room.disconnect(bob);
        deletesTheZ(bob.view, unitId);
        alicePresses("Tab")(room, unitId);
        room.sync();
        // Carol, who saw the Tab and not Bob's delete, types a z right after the copy's z.
        caretAt(carol.view, positionIn(carol.view.state.doc, unitId, 2));
        typeText(carol.view, "z");
        room.sync();
        const copy = elementById(alice.doc, unitId);
        const zs = (copy.get(0) as Y.XmlText).toDelta() as { insert: string }[];
        expect(zs.map(({ insert }) => insert).join("")).toBe("azzb");
        const copyZ = charId(alice.doc, unitId, alice.doc.clientID, "z");
        const typedZ = charId(alice.doc, unitId, carol.doc.clientID, "z");
        writes.length = 0;
        // Bob's reconnect brings the Tab and Carol's z in one SyncStep2.
        room.reconnect(bob);
        await room.settle();
        const carried = writes.filter((write) => write.carry !== undefined && write.inserted === 0);
        expect(carried).toHaveLength(1);
        expect(carried[0].carry).toEqual([{ id: copyZ, length: 1 }]);
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unitId))).toBe("azb");
          expect(charId(doc, unitId, carol.doc.clientID, "z")).toEqual(typedZ);
        }
      });
    });
  }
});

/** The id of the live character `text` that `client` wrote in the textblock with `blockId`. */
function charId(doc: Y.Doc, blockId: string, client: number, text: string) {
  const element = elementById(doc, blockId);
  for (const child of element.toArray()) {
    if (!(child instanceof Y.XmlText)) continue;
    for (let item = child._start; item !== null; item = item.right) {
      if (item.deleted || item.id.client !== client) continue;
      if (!(item.content instanceof Y.ContentString)) continue;
      const at = item.content.str.indexOf(text);
      if (at >= 0) return { client, clock: item.id.clock + at };
    }
  }
  throw new Error(`no live ${text} of ${client} in ${blockId}`);
}

/** The id of each live `character` in the textblock with `blockId`, in document order. */
function liveCharacterIds(doc: Y.Doc, blockId: string, character: string) {
  const ids: { client: number; clock: number }[] = [];
  for (const child of elementById(doc, blockId).toArray()) {
    if (!(child instanceof Y.XmlText)) continue;
    for (let item = child._start; item !== null; item = item.right) {
      if (item.deleted || !(item.content instanceof Y.ContentString)) continue;
      let clock = item.id.clock;
      for (const each of item.content.str) {
        if (each === character) ids.push({ client: item.id.client, clock });
        clock += each.length;
      }
    }
  }
  return ids;
}

describe("the promoter's Undo of its header delete leaves the carried text in the header row", () => {
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    test(`through ${delivery}`, async () => {
      await withRoom(TABLE, { relay, undo: "shared" }, async (room) => {
        const { alice, bob } = room;
        const unitId = textblockId(bob.view.state.doc, "A1");
        if (delivery === "a reconnect") room.disconnect(bob);
        typesKept(bob.view, unitId);
        alicePromotes(room);
        room.sync();
        if (delivery === "a reconnect") room.reconnect(bob);
        await room.settle();
        expect(textOf(elementById(alice.doc, unitId))).toBe("AKEPT1");
        expect(pressKey(alice.view, "Mod-z").defaultPrevented).toBe(true);
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          const table = doc
            .getXmlFragment("prosemirror")
            .toArray()
            .find(
              (child): child is Y.XmlElement =>
                child instanceof Y.XmlElement && child.nodeName === "table"
            );
          if (table === undefined) throw new Error("the document holds no table");
          const rows = table.toArray().map((row) => {
            if (!(row instanceof Y.XmlElement)) throw new Error("the table holds a text");
            return [
              row.nodeName,
              row.toArray().map((cell) => contentOf((cell as Y.XmlElement).get(0) as Y.XmlElement)),
            ];
          });
          // The Undo takes back Alice's own items, the promoted row's text with the strong format
          // items around it, and restores the header she deleted: Bob's KEPT stays in it, his
          // authorship mark on it and no strong.
          expect(rows).toEqual([
            [
              "table_header_row",
              [
                [
                  { marks: {}, text: "H" },
                  { marks: AUTHORED, text: "KEPT" },
                  { marks: {}, text: "1" },
                ],
                [{ marks: {}, text: "H2" }],
              ],
            ],
            ["table_row", [[{ marks: STRONG, text: "A1" }], [{ marks: {}, text: "A2" }]]],
            ["table_row", [[{ marks: {}, text: "B1" }], [{ marks: {}, text: "B2" }]]],
          ]);
        }
      });
    });
  }
});

describe("typing restored after a reload into a replaced element is not carried", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`the restored rows of the earlier client land in the deleted item, through the ${relay} relay and reload`, async () => {
      await withRoom(TAB_LIST, { relay }, async (room) => {
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "KTARGET");
        room.disconnect(bob);
        const typed: Uint8Array[] = [];
        const keep = (update: Uint8Array) => {
          typed.push(update);
        };
        bob.doc.on("update", keep);
        typesKept(bob.view, unitId);
        bob.doc.off("update", keep);
        const earlier = bob.doc.clientID;
        alicePresses("Tab")(room, unitId);
        room.sync();
        // The page reloads with a new client and syncs; then it restores the earlier page's rows.
        await room.reload(bob);
        expect(bob.doc.clientID).not.toBe(earlier);
        Y.applyUpdate(bob.doc, Y.mergeUpdates(typed), "restore");
        expect(structuralCarryOf(bob.view)?.ownClients.has(earlier)).toBe(false);
        await room.settle();
        expectConverged(room);
        for (const doc of [room.alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unitId))).toBe("KTARGET");
        }
      });
    });
  }
});

describe("a page that rebuilt keeps no log and owns none of its earlier writes, as at main", () => {
  // A refused update makes the page throw away its document, its editor and its carry, and read
  // the room again with a new client; the reload is that rebuild. A replacement Alice made before
  // Bob's typing and his deliberate delete then finds no log and no text of the new client.
  for (const relay of ["sender", "room"] as const) {
    for (const rebuilt of [false, true]) {
      const text = rebuilt ? "abcq" : "abcxyz";
      test(`in abcq Bob types xyz after c and deletes q${rebuilt ? ", his page rebuilds with a new client," : ""} then Alice's stale Tab arrives, through the ${relay} relay: ${text}`, async () => {
        await withRoom("- first\n- abcq\n- last\n", { relay }, async (room) => {
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "abcq");
          room.disconnect(alice);
          alicePresses("Tab")(room, unitId);
          typesAs(bob.view, unitId, 3, "xyz", "human:bob");
          deletesAt(bob.view, unitId, 6);
          room.sync();
          await room.settle();
          if (rebuilt) await room.reload(bob);
          room.reconnect(alice);
          await room.settle();
          expectHeld(room, unitId, { text });
        });
      });
    }
  }
});

describe("the report of a compensating delete", () => {
  for (const delivery of DELIVERIES) {
    const [relay, via] = relayAndVia(delivery);
    async function withReporter(
      reporter: DeliberateDeleteReporter | undefined,
      markdown: string,
      run: (room: Room) => Promise<void>
    ): Promise<void> {
      await withRoom(markdown, { bob: { reporter }, relay }, run);
    }

    test(`tracking on: a fresh character and a paste each report their case alone, through ${delivery}`, async () => {
      const spy = spyReporter(true);
      await withReporter(spy.reporter, AZB_LIST, async (room) => {
        await deleteBesideATab(room, deletesTheZ, "azb", relay, via, "the typing first");
        expect(spy.report.mock.calls).toEqual([["fresh-character"]]);
      });
      const paste = spyReporter(true);
      await withReporter(paste.reporter, AZB_LIST, async (room) => {
        await deleteBesideATab(room, deletesTheItem, "azb", relay, via, "the typing first");
        expect(paste.report.mock.calls).toEqual([["paste"]]);
      });
    });

    test(`tracking off: the reporter is asked, and nothing is reported, through ${delivery}`, async () => {
      const spy = spyReporter(false);
      await withReporter(spy.reporter, AZB_LIST, async (room) => {
        const unitId = await deleteBesideATab(
          room,
          deletesTheZ,
          "azb",
          relay,
          via,
          "the typing first"
        );
        expect(textOf(elementById(room.bob.doc, unitId))).toBe("ab");
        expect(spy.enabled).toHaveBeenCalledTimes(1);
        expect(spy.report).not.toHaveBeenCalled();
      });
    });

    test(`no reporter: the delete is made and nothing is reported, through ${delivery}`, async () => {
      await withReporter(undefined, AZB_LIST, async (room) => {
        const unitId = await deleteBesideATab(
          room,
          deletesTheItem,
          "azb",
          relay,
          via,
          "the typing first"
        );
        expectConverged(room);
        expect(findElement(room.bob.doc, unitId)).toBeUndefined();
      });
    });

    test(`a carry that deletes nothing through the log, and a deliberate local delete, report nothing, through ${delivery}`, async () => {
      const spy = spyReporter(true);
      await withReporter(spy.reporter, TAB_LIST, async (room) => {
        await carryATab(room, delivery);
        const unitId = textblockId(room.bob.view.state.doc, "KLAST");
        const at = positionIn(room.bob.view.state.doc, unitId, 1);
        room.bob.view.dispatch(room.bob.view.state.tr.delete(at, at + 1));
        await room.settle();
        expectConverged(room);
        expect(spy.enabled).not.toHaveBeenCalled();
        expect(spy.report).not.toHaveBeenCalled();
      });
    });
  }
});

describe("an element above the alignment's size bound keeps the page's typed text: the band aligns it, or the fallback once the band's cells run out", () => {
  /**
   * Runs `deliver` with `console.warn` silenced, expects it to raise no error, and answers the
   * lines it wrote.
   */
  function warned(deliver: () => void): string[] {
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    try {
      expect(deliver).not.toThrow();
      return warn.mock.calls.map(([line]) => String(line));
    } finally {
      warn.mockRestore();
    }
  }

  /**
   * The lines the page warns for elements that take the fallback, each `[element, target]`
   * characters long, and no other: a transaction whose reading failed warns a line of its own.
   */
  function fallbackLines(...fallbacks: (readonly [number, number])[]) {
    return fallbacks.map(([element, target]) =>
      expect.stringContaining(
        `structural carry: matched no character of an element of ${element} characters with its target's ${target}:`
      )
    );
  }

  /** Types `text` into the textblock with `unitId` at content `offset`, its end by default. */
  function types(view: EditorView, unitId: string, text: string, offset?: number): void {
    caretAt(view, positionIn(view.state.doc, unitId, offset));
    typeText(view, text);
  }

  /** Deletes the character at content `offset` of the textblock with `unitId`. */
  function deletes(view: EditorView, unitId: string, offset: number): void {
    const at = positionIn(view.state.doc, unitId, offset);
    view.dispatch(view.state.tr.delete(at, at + 1));
  }

  /**
   * Deletes the last and the first character of the textblock with `unitId`, then types `typed`
   * at its end, in one transaction.
   */
  function dropsTheEnds(view: EditorView, unitId: string, typed: string): void {
    const tr = view.state.tr;
    const end = positionIn(view.state.doc, unitId);
    const start = positionIn(view.state.doc, unitId, 0);
    tr.delete(end - 1, end).delete(start, start + 1);
    tr.insertText(typed, tr.mapping.map(end));
    view.dispatch(tr);
  }

  /**
   * Runs `deliver` as `warned` does, and answers the lines Bob's page warned and the lengths each
   * alignment was called with (`alignmentsOf`).
   */
  function observe(deliver: () => void) {
    resetCarryWork();
    let warnings: string[] = [];
    const { band, whole } = alignmentsOf(() => {
      warnings = warned(deliver);
    });
    return { band, warnings, whole };
  }

  /**
   * Bob, offline, writes as `bob` says while Alice, unseen, writes as `alice` says, then Tabs the
   * unit, or replaces it as `replace` says; Bob reconnects. Answers what `observe` read of the
   * reconnect.
   */
  function bobReconnects(
    room: Room,
    unitId: string,
    bob: (view: EditorView) => void,
    alice: (view: EditorView) => void,
    replace: (room: Room) => void = (tabbed) => alicePresses("Tab")(tabbed, unitId)
  ) {
    room.disconnect(room.bob);
    bob(room.bob.view);
    alice(room.alice.view);
    replace(room);
    room.send(room.alice);
    return observe(() => room.reconnect(room.bob));
  }

  /** Expects `content` of the textblock with `unitId` on both pages and on the server. */
  function expectEverywhere(room: Room, unitId: string, content: Piece[]): void {
    for (const doc of [room.alice.doc, room.bob.doc, room.server]) {
      expect(contentOf(elementById(doc, unitId))).toEqual(content);
    }
  }

  for (const [m, n, reported] of [
    [1_000, 1_000, false],
    [100, 9_900, true],
    [1_000, 2_001, true],
  ] as const) {
    test(`${m} by ${n} characters, Bob's K at the start and Alice's q's at the end: ${reported ? "the band's cells run out, so the element takes the fallback, reported once with the two lengths, and the K is kept, at the element's start" : "the band aligns it, with no fallback, no report and no warning, and the K is kept"}`, async () => {
      expect((m + 1) * (n + 1)).toBeGreaterThan(alignment.ALIGNMENT_BOUND);
      const base = "a".repeat(m - 1);
      const added = "q".repeat(n - base.length);
      const spy = spyReporter();
      await withRoom(
        listSeed(base),
        { bob: { reporter: spy.reporter }, relay: "room" },
        async (room) => {
          const unit = textblockId(room.bob.view.state.doc, base);
          const observed = bobReconnects(
            room,
            unit,
            (view) => types(view, unit, "K", 0),
            (view) => types(view, unit, added)
          );
          expect(observed).toEqual({
            band: [[m, n]],
            warnings: reported ? fallbackLines([m, n]) : [],
            whole: [],
          });
          expect(carryWork.alignments).toBe(reported ? 0 : 1);
          expect(spy.enabled).toHaveBeenCalledTimes(reported ? 1 : 0);
          expect(spy.report.mock.calls).toEqual(reported ? [["alignment-fallback", [m, n]]] : []);
          await room.settle();
          expectConverged(room);
          expectEverywhere(room, unit, [
            { marks: AUTHORED, text: "K" },
            { marks: {}, text: base },
            { marks: AUTHORED, text: added },
          ]);
        }
      );
    });
  }

  test("a heavily different copy, 1,000 b's against 1,000 a's and Bob's K: the band runs out of cells, reports once, and keeps the K on every page and the server", async () => {
    const base = "a".repeat(1_000);
    const replacement = "b".repeat(1_000);
    const spy = spyReporter();
    await withRoom(
      listSeed(base),
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, base);
        const observed = bobReconnects(
          room,
          unit,
          (view) => types(view, unit, "K", 0),
          (view) => writesOver(view, unit, replacement, 0, base.length)
        );
        expect(observed).toEqual({
          band: [[1_001, 1_000]],
          warnings: fallbackLines([1_001, 1_000]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_001, 1_000]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [room.alice.doc, room.bob.doc, room.server]) {
          expect(textOf(elementById(doc, unit))).toBe(`K${replacement}`);
        }
      }
    );
  });

  test('with no evidence, Bob\'s own text in a fallback element reads once on every page and the server, since its letters carry his authorship and Alice\'s copy holds them: Alice saw "Note: " and " (see above)", added 1,000 b\'s and Tabbed it', async () => {
    const base = "a".repeat(1_000);
    const half = "a".repeat(500);
    const added = "b".repeat(1_000);
    const spy = spyReporter();
    await withRoom(
      listSeed(base),
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const unit = textblockId(bob.view.state.doc, base);
        types(bob.view, unit, "Note: ", 0);
        types(bob.view, unit, " (see above)", 506);
        room.send(bob);
        types(alice.view, unit, added);
        alicePresses("Tab")(room, unit);
        expect(warned(() => room.send(alice, true))).toEqual(fallbackLines([1_018, 2_018]));
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_018, 2_018]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unit))).toBe(`Note: ${half} (see above)${half}${added}`);
        }
      }
    );
  });

  for (const [name, letter, edit, text] of [
    [
      `Bob deletes the e of his "yes", which Alice saw, and types an e among the a's, unseen: the e he deleted counts for her copy of it, so the e he typed is carried, beside her copy's e, which comes back`,
      "e",
      (view: EditorView, unit: string) => {
        deletes(view, unit, 1);
        types(view, unit, "e", 500);
      },
      "eyes",
    ],
    [
      `Bob types a y after his "yes", which Alice saw, and deletes it, unseen: the y he deleted counts for her copy of his y, so his y she saw is carried again and reads twice, the stated cost of a count that leans to carrying`,
      "y",
      (view: EditorView, unit: string) => {
        types(view, unit, "y", 3);
        deletes(view, unit, 3);
      },
      "yyes",
    ],
  ] as const) {
    for (const relay of ["sender", "room"] as const) {
      test(`with no evidence, ${name}, through the ${relay} relay`, async () => {
        const base = "a".repeat(1_000);
        const added = "b".repeat(1_000);
        const spy = spyReporter();
        await withRoom(listSeed(base), { bob: { reporter: spy.reporter }, relay }, async (room) => {
          const { alice, bob } = room;
          const unit = textblockId(bob.view.state.doc, base);
          types(bob.view, unit, "yes", 0);
          room.send(bob);
          edit(bob.view, unit);
          // His one live letter of that content, which his page carries.
          const carried = liveCharacterIds(bob.doc, unit, letter);
          types(alice.view, unit, added);
          alicePresses("Tab")(room, unit);
          resetCarryWork();
          expect(warned(() => room.send(alice, true))).toEqual(fallbackLines([1_003, 2_003]));
          expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_003, 2_003]]]);
          expect(carryWork.carried).toEqual([carried]);
          await room.settle();
          expectConverged(room);
          const names = new Map([
            [alice.doc.clientID, "alice"],
            [bob.doc.clientID, "bob"],
          ]);
          for (const doc of [alice.doc, bob.doc, room.server]) {
            expect(textOf(elementById(doc, unit))).toBe(`${text}${base}${added}`);
            expect(
              liveCharacterIds(doc, unit, letter)
                .map(({ client }) => names.get(client))
                .sort()
            ).toEqual(["alice", "bob"]);
          }
        });
      });
    }
  }

  test("Bob types w and v after an item's first character; Alice saw both, deleted w and the item's first and last characters, typed 1,000 b's at its end and Tabbed it, in one merged frame: the element takes the fallback, reported once, so w comes back and v, which carries Bob's authorship, reads once on every page and the server", async () => {
    const text = `P${"a".repeat(999)}Q`;
    const spy = spyReporter();
    await withRoom(
      `- A\n- ${text}\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const v = textblockId(bob.view.state.doc, text);
        types(bob.view, v, "w", 1);
        types(bob.view, v, "v", 2);
        room.send(bob);
        deletes(alice.view, v, 1);
        deletes(alice.view, v, 0);
        deletes(alice.view, v, 1_000);
        types(alice.view, v, "b".repeat(1_000));
        alicePresses("Tab")(room, v);
        expect(observe(() => room.send(alice, true))).toEqual({
          band: [[1_003, 2_000]],
          warnings: fallbackLines([1_003, 2_000]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_003, 2_000]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, v))).toBe(`wv${"a".repeat(999)}${"b".repeat(1_000)}`);
        }
      }
    );
  });

  test("Bob types w and v at the end of 1,000 a's; Alice saw both, wrote 1,000 b's over the a's and w and Tabbed it, in one merged frame: the element takes the fallback, reported once, the b's name v as their right origin, so w stays deleted and v reads once on every page and the server", async () => {
    const text = "a".repeat(1_000);
    const spy = spyReporter();
    await withRoom(
      `- A\n- ${text}\n`,
      { bob: { reporter: spy.reporter }, relay: "sender" },
      async (room) => {
        const { alice, bob } = room;
        const v = textblockId(bob.view.state.doc, text);
        // Bob's characters carry no mark, so no format item of his stands between Alice's b's and
        // his v, and the room relays her frames as she wrote them: its own encoding would send her
        // b's, which the Tab deletes with their element, collected, naming nothing.
        for (const typed of ["w", "v"]) {
          bob.view.dispatch(bob.view.state.tr.insertText(typed, positionIn(bob.view.state.doc, v)));
        }
        room.send(bob);
        writesOver(alice.view, v, "b".repeat(1_000), 0, 1_001);
        const named: { client: number; clock: number }[] = [];
        for (
          let item = (elementById(alice.doc, v).get(0) as Y.XmlText)._start;
          item;
          item = item.right
        ) {
          if (item.id.client === alice.doc.clientID && item.rightOrigin !== null) {
            named.push({ client: item.rightOrigin.client, clock: item.rightOrigin.clock });
          }
        }
        expect(named).toEqual(liveCharacterIds(alice.doc, v, "v"));
        alicePresses("Tab")(room, v);
        expect(observe(() => room.send(alice, true))).toEqual({
          band: [[1_002, 1_001]],
          warnings: fallbackLines([1_002, 1_001]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_002, 1_001]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, v))).toBe(`${"b".repeat(1_000)}v`);
        }
      }
    );
  });

  for (const [name, text, typedAt, rewrite, fallback, small, rewritten] of [
    [
      "V rewritten before y: V takes the fallback, reported once, the b's name y as their right origin, which shows Alice held x, so x stays deleted",
      "a".repeat(1_000),
      undefined,
      (view: EditorView, v: string) => writesOver(view, v, "b".repeat(1_000), 0, 1_000),
      [1_001, 1_001],
      "small",
      `${"b".repeat(1_000)}y`,
    ],
    [
      "y after V's first character, Alice drops V's first and last characters and types 1,000 b's at its end: U aligns by its whole table and V alone takes the fallback, reported once, nothing shows Alice held x or y, so x comes back in U and y reads twice in V",
      `P${"a".repeat(999)}Q`,
      1,
      (view: EditorView, v: string) => dropsTheEnds(view, v, "b".repeat(1_000)),
      [1_002, 2_000],
      "smallx",
      `yy${"a".repeat(999)}${"b".repeat(1_000)}`,
    ],
  ] as const) {
    test(`the mixed transaction on every page and the server, Bob's x in a small item U and y in an item V, which Alice saw, deleted x and Tabbed V, then U, in one merged frame, ${name}`, async () => {
      const spy = spyReporter();
      // As in the row of the b's that name v: Bob's characters carry no mark, and the room
      // relays Alice's frames as she wrote them.
      await withRoom(
        `- A\n- ${text}\n- C\n- small\n`,
        { bob: { reporter: spy.reporter }, relay: "sender" },
        async (room) => {
          const { alice, bob } = room;
          const v = textblockId(bob.view.state.doc, text);
          const u = textblockId(bob.view.state.doc, "small");
          for (const [unit, offset, typed] of [
            [u, undefined, "x"],
            [v, typedAt, "y"],
          ] as const) {
            const at = positionIn(bob.view.state.doc, unit, offset);
            bob.view.dispatch(bob.view.state.tr.insertText(typed, at));
          }
          room.send(bob);
          deletes(alice.view, u, 5);
          rewrite(alice.view, v);
          alicePresses("Tab")(room, v);
          alicePresses("Tab")(room, u);
          expect(observe(() => room.send(alice, true))).toEqual({
            band: [[...fallback]],
            warnings: fallbackLines(fallback),
            whole: [[6, 5]],
          });
          expect(spy.report.mock.calls).toEqual([["alignment-fallback", [...fallback]]]);
          await room.settle();
          expectConverged(room);
          for (const doc of [alice.doc, bob.doc, room.server]) {
            expect([textOf(elementById(doc, u)), textOf(elementById(doc, v))]).toEqual([
              small,
              rewritten,
            ]);
          }
        }
      );
    });
  }

  /**
   * Bob types `earlier` after V's first character, then k at the end of U, and every page has
   * both; he does `also` to V and types `unseen` at `at`, after `earlier` by default, while Alice,
   * who sees neither, does `paste` to V, drops its first and last characters, writes 1,000 b's at
   * its end and Tabs U, then V, in `order`. Her writes reach Bob in one transaction, in one merged
   * frame or on his reconnect, so U's match of his k, typed after `earlier`, shows in V's
   * transaction that she held `earlier`. Answers V's id, the ids of the characters Bob typed
   * unseen, and what `observe` read of that transaction.
   */
  async function besideAMatchedItem(
    room: Room,
    text: string,
    via: Via,
    order: Order,
    earlier: string,
    unseen: string,
    paste: (view: EditorView, v: string) => void,
    also?: (view: EditorView, v: string) => void,
    at = 1 + earlier.length
  ) {
    const { alice, bob } = room;
    const v = textblockId(bob.view.state.doc, text);
    const u = textblockId(bob.view.state.doc, "small");
    types(bob.view, v, earlier, 1);
    types(bob.view, u, "k");
    room.sync();
    await room.settle();
    const reconnects = via === "a reconnect";
    if (reconnects) room.disconnect(bob);
    const edits = () => {
      paste(alice.view, v);
      dropsTheEnds(alice.view, v, "b".repeat(1_000));
      alicePresses("Tab")(room, u);
      alicePresses("Tab")(room, v);
    };
    if (order === "the edit first") edits();
    const from = Y.getState(bob.doc.store, bob.doc.clientID);
    also?.(bob.view, v);
    types(bob.view, v, unseen, at);
    const typed = [...new Set(unseen)]
      .flatMap((character) => liveCharacterIds(bob.doc, v, character))
      .filter(({ client, clock }) => client === bob.doc.clientID && clock >= from);
    if (order === "the typing first") edits();
    if (reconnects) {
      room.sync();
      return { observed: observe(() => room.reconnect(bob)), typed, v };
    }
    if (order === "the typing first") room.send(bob);
    return { observed: observe(() => room.send(alice, true)), typed, v };
  }

  for (const [relay, via] of [
    ["sender", "one merged frame"],
    ["room", "one merged frame"],
    ["room", "a reconnect"],
  ] as const) {
    for (const order of ORDERS) {
      test(`Bob types "yes" after an item V's first character, then k in a small item U, which Alice saw; he types "yes" again after it, unseen, while Alice drops V's first and last characters, writes 1,000 b's at its end and Tabs U, then V, ${via} through the ${relay} relay, ${order}: V takes the fallback, reported once, U's match shows she held his first "yes", which accounts for her copy of it, so the second, in the same look, authorship included, is carried whole`, async () => {
        const text = `P${"a".repeat(999)}Q`;
        const spy = spyReporter();
        await withRoom(
          `- A\n- ${text}\n- C\n- small\n`,
          { bob: { reporter: spy.reporter }, relay },
          async (room) => {
            const { observed, v } = await besideAMatchedItem(
              room,
              text,
              via,
              order,
              "yes",
              "yes",
              () => {}
            );
            expect(observed).toEqual({
              band: [[1_007, 2_002]],
              warnings: fallbackLines([1_007, 2_002]),
              whole: [[6, 6]],
            });
            expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_007, 2_002]]]);
            const spared = [...(carryWork.spared ?? [])];
            await room.settle();
            expectConverged(room);
            expectEverywhere(room, v, [
              { marks: AUTHORED, text: "yesyes" },
              { marks: {}, text: `${"a".repeat(999)}${"b".repeat(1_000)}` },
            ]);
            expect(spared).toEqual([]);
          }
        );
      });

      test(`Bob types "yes" after an item V's first character, then k in a small item U, which Alice saw; he bolds that "yes" and types "yes" in the middle of V's a's, unseen, while Alice drops V's first and last characters, writes 1,000 b's at its end and Tabs U, then V, ${via} through the ${relay} relay, ${order}: V takes the fallback, reported once, and his bold "yes", which U's match shows she held, accounts for her plain copy of it though its look differs, so the plain "yes" he typed is carried whole`, async () => {
        const text = `P${"a".repeat(999)}Q`;
        const spy = spyReporter();
        await withRoom(
          `- A\n- ${text}\n- C\n- small\n`,
          { bob: { reporter: spy.reporter }, relay },
          async (room) => {
            const { observed, v } = await besideAMatchedItem(
              room,
              text,
              via,
              order,
              "yes",
              "yes",
              () => {},
              (view, unit) => {
                const { doc, schema } = view.state;
                const [from, to] = [positionIn(doc, unit, 1), positionIn(doc, unit, 4)];
                view.dispatch(view.state.tr.addMark(from, to, schema.marks.strong.create()));
              },
              504
            );
            expect(observed).toEqual({
              band: [[1_007, 2_002]],
              warnings: fallbackLines([1_007, 2_002]),
              whole: [[6, 6]],
            });
            expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_007, 2_002]]]);
            const spared = [...(carryWork.spared ?? [])];
            await room.settle();
            expectConverged(room);
            expectEverywhere(room, v, [
              { marks: AUTHORED, text: "yesyes" },
              { marks: {}, text: `${"a".repeat(999)}${"b".repeat(1_000)}` },
            ]);
            expect(spared).toEqual([]);
          }
        );
      });

      test(`Bob types y after an item V's first character, then k in a small item U, which Alice saw; she pastes his y after it, and he types y after it too, unseen, while she drops V's first and last characters, writes 1,000 b's at its end and Tabs U, then V, ${via} through the ${relay} relay, ${order}: V takes the fallback, reported once, U's match shows she held his first y, and her copy holds one y in his look beyond it, which stands for his later y, so that y is left out and V reads two y's, not three`, async () => {
        const text = `P${"a".repeat(999)}Q`;
        const spy = spyReporter();
        await withRoom(
          `- A\n- ${text}\n- C\n- small\n`,
          { bob: { reporter: spy.reporter }, relay },
          async (room) => {
            const { observed, typed, v } = await besideAMatchedItem(
              room,
              text,
              via,
              order,
              "y",
              "y",
              (view, unit) => {
                const { state } = view;
                const his = state.schema.marks.proofAuthored.create({ by: "human:bob" });
                view.dispatch(
                  state.tr
                    .insert(positionIn(state.doc, unit, 2), state.schema.text("y", [his]))
                    .setMeta("uiEvent", "paste")
                );
              }
            );
            expect(observed).toEqual({
              band: [[1_003, 2_001]],
              warnings: fallbackLines([1_003, 2_001]),
              whole: [[6, 6]],
            });
            expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_003, 2_001]]]);
            const spared = [...(carryWork.spared ?? [])];
            await room.settle();
            expectConverged(room);
            expectEverywhere(room, v, [
              { marks: AUTHORED, text: "yy" },
              { marks: {}, text: `${"a".repeat(999)}${"b".repeat(1_000)}` },
            ]);
            expect(spared).toEqual(typed.map((id) => ({ ...id, pool: "spare" })));
          }
        );
      });

      test(`Bob's other tab, a second client of his, types "yes" after an item V's first character, which Alice saw, and goes offline until the end; Bob types "yes" after it, unseen, while Alice drops V's first and last characters, writes 1,000 b's at its end and Tabs V, ${via} through the ${relay} relay, ${order}: V takes the fallback, reported once, and though nothing shows she held the tab's "yes", it accounts for her copy of it, so Bob's, in the same look, authorship included, is carried whole`, async () => {
        const text = `P${"a".repeat(999)}Q`;
        const spy = spyReporter();
        await withRoom(
          `- A\n- ${text}\n`,
          { bob: { reporter: spy.reporter }, carol: true, relay },
          async (room) => {
            const { alice, bob, carol } = room;
            if (carol === undefined) throw new Error("the room has no third page");
            const v = textblockId(bob.view.state.doc, text);
            // The third page stands for Bob's other tab: another client that writes his authorship.
            typesAs(carol.view, v, 1, "yes", "human:bob");
            room.sync();
            await room.settle();
            room.disconnect(carol);
            const reconnects = via === "a reconnect";
            if (reconnects) room.disconnect(bob);
            const edits = () => {
              dropsTheEnds(alice.view, v, "b".repeat(1_000));
              alicePresses("Tab")(room, v);
            };
            if (order === "the edit first") edits();
            types(bob.view, v, "yes", 4);
            if (order === "the typing first") edits();
            if (reconnects) room.sync();
            else if (order === "the typing first") room.send(bob);
            const observed = observe(() =>
              reconnects ? room.reconnect(bob) : room.send(alice, true)
            );
            expect(observed).toEqual({
              band: [[1_007, 2_002]],
              warnings: fallbackLines([1_007, 2_002]),
              whole: [],
            });
            expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_007, 2_002]]]);
            const spared = [...(carryWork.spared ?? [])];
            await room.settle();
            room.reconnect(carol);
            await room.settle();
            expectConverged(room);
            expectEverywhere(room, v, [
              { marks: AUTHORED, text: "yesyes" },
              { marks: {}, text: `${"a".repeat(999)}${"b".repeat(1_000)}` },
            ]);
            expect(spared).toEqual([]);
          }
        );
      });
    }
  }

  for (const kept of [true, false]) {
    for (const relay of ["sender", "room"] as const) {
      test(`Bob types "yes" after an item V's first character, and every page has it; while Alice is offline, Carol deletes it, and Bob's page, which ${kept ? "keeps deleted content" : "collects it"}, has the delete; Alice, who did not see it, drops V's first and last characters, writes 1,000 b's at its end and Tabs V; Bob types "yes" there again, unseen, and Alice's reconnect reaches him through the ${relay} relay: V takes the fallback, reported once, the "yes" Carol deleted, which his log does not hold, accounts for Alice's copy of it${kept ? "" : ", each collected letter for one of every look"}, and his new "yes" is carried whole`, async () => {
        const text = `P${"a".repeat(999)}Q`;
        const spy = spyReporter();
        await withRoom(
          `- A\n- ${text}\n`,
          { bob: { reporter: spy.reporter }, carol: true, relay },
          async (room) => {
            const { alice, bob, carol } = room;
            if (carol === undefined) throw new Error("the room has no third page");
            // Kept, Yjs keeps the content of what it deletes in Bob's document, as a page whose
            // pending sync holds collection back does, so the letters Carol deletes stay readable.
            if (kept) bob.doc.gc = false;
            const v = textblockId(bob.view.state.doc, text);
            types(bob.view, v, "yes", 1);
            room.sync();
            await room.settle();
            room.disconnect(alice);
            const from = positionIn(carol.view.state.doc, v, 1);
            carol.view.dispatch(carol.view.state.tr.delete(from, from + 3));
            room.sync();
            await room.settle();
            dropsTheEnds(alice.view, v, "b".repeat(1_000));
            alicePresses("Tab")(room, v);
            types(bob.view, v, "yes", 1);
            const observed = observe(() => room.reconnect(alice));
            expect(observed.band).toContainEqual([1_004, 2_002]);
            expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_004, 2_002]]]);
            const spared = [...(carryWork.spared ?? [])];
            await room.settle();
            expectConverged(room);
            expectEverywhere(room, v, [
              { marks: AUTHORED, text: "yesyes" },
              { marks: {}, text: `${"a".repeat(999)}${"b".repeat(1_000)}` },
            ]);
            expect(spared).toEqual([]);
          }
        );
      });
    }
  }

  for (const relay of ["sender", "room"] as const) {
    test(`Bob types yy before the q after an item V's hard break, and every page has it; while Alice is offline, Carol deletes the whole text after the break, which Bob's page collects whole; Alice, who did not see it, writes 1,000 b's over V's a's and Tabs V; Bob types y after the break again, unseen, and Alice's reconnect reaches him through the ${relay} relay: V takes the fallback, reported once, the collected text may have held any number of letters, so her copy holds no spare, and his y is carried`, async () => {
      const base = "a".repeat(1_000);
      const spy = spyReporter();
      await withRoom(
        `- A\n- ${base}\\\n  q\n`,
        { bob: { reporter: spy.reporter }, carol: true, relay },
        async (room) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no third page");
          const v = textblockId(bob.view.state.doc, `${base}\nq`);
          types(bob.view, v, "yy", 1_001);
          room.sync();
          await room.settle();
          room.disconnect(alice);
          const { state } = carol.view;
          carol.view.dispatch(
            state.tr.delete(positionIn(state.doc, v, 1_001), positionIn(state.doc, v, 1_004))
          );
          room.sync();
          await room.settle();
          const after = elementById(bob.doc, v).toArray().length;
          expect(after).toBe(2);
          expect(elementById(bob.doc, v)._start?.right?.right?.content).toBeInstanceOf(
            Y.ContentDeleted
          );
          writesOver(alice.view, v, "b".repeat(1_000), 0, 1_000);
          alicePresses("Tab")(room, v);
          types(bob.view, v, "y", 1_001);
          const observed = observe(() => room.reconnect(alice));
          expect(observed.band).toContainEqual([1_002, 1_004]);
          expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_002, 1_004]]]);
          const spared = [...(carryWork.spared ?? [])];
          await room.settle();
          expectConverged(room);
          expectEverywhere(room, v, [
            { marks: AUTHORED, text: "y" },
            { marks: {}, text: "b".repeat(1_000) },
            { node: "hardbreak" },
            { marks: AUTHORED, text: "yy" },
            { marks: {}, text: "q" },
          ]);
          expect(spared).toEqual([]);
        }
      );
    });
  }

  test("Bob checks a task item nested in an item, adds an item after it and types v after the item's first character; Alice saw all three, dropped the item's first and last characters, typed 1,000 b's at its end, Tabbed it, then unchecked her copy of the task item and deleted her copy of the added item, in one merged frame: the element takes the fallback, reported once, and Bob's page writes back the task item's checked state and the added item with its block id, and v, which carries Bob's authorship, reads once; Alice's page, whose delete of her copy of the added item is within its 60 s, then deletes it again (decision D8)", async () => {
    const text = `P${"a".repeat(999)}Q`;
    const spy = spyReporter();
    await withRoom(
      `- A\n- ${text}\n  - [ ] T\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const v = textblockId(bob.view.state.doc, text);
        const t = textblockId(bob.view.state.doc, "T");
        const task: unknown = itemOf(bob.view.state.doc, t).node.attrs.blockId;
        if (typeof task !== "string") throw new Error("the task item holds no block id");
        const checks = (view: EditorView, checked: boolean) =>
          view.dispatch(
            view.state.tr.setNodeAttribute(itemOf(view.state.doc, t).pos, "checked", checked)
          );
        checks(bob.view, true);
        const { node, pos } = itemOf(bob.view.state.doc, t);
        const { schema: own } = bob.view.state;
        bob.view.dispatch(
          bob.view.state.tr.insert(
            pos + node.nodeSize,
            own.nodes.list_item.create(
              { blockId: "the-page-s-item" },
              own.nodes.paragraph.create({ blockId: "the-page-s-item-text" }, own.text("N"))
            )
          )
        );
        types(bob.view, v, "v", 1);
        room.send(bob);
        dropsTheEnds(alice.view, v, "b".repeat(1_000));
        alicePresses("Tab")(room, v);
        checks(alice.view, false);
        const added = itemOf(alice.view.state.doc, "the-page-s-item-text");
        alice.view.dispatch(alice.view.state.tr.delete(added.pos, added.pos + added.node.nodeSize));
        const read = (doc: Y.Doc) => {
          const item = elementById(doc, task);
          const items = (item.parent as Y.XmlElement).toArray().map((each) => {
            const listed = each as Y.XmlElement;
            return [listed.getAttribute("blockId"), textOf(listed.get(0) as Y.XmlElement)];
          });
          return {
            checked: item.getAttribute("checked") as unknown,
            items,
            paragraph: textOf(elementById(doc, v)),
          };
        };
        expect(observe(() => room.send(alice, true))).toEqual({
          band: [[1_002, 2_000]],
          warnings: fallbackLines([1_002, 2_000]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_002, 2_000]]]);
        const alices = recordWrites(alice.doc);
        const paragraph = `v${"a".repeat(999)}${"b".repeat(1_000)}`;
        // The carry's write, in the microtask after the transaction.
        await Promise.resolve();
        expect(read(bob.doc)).toEqual({
          checked: true,
          items: [
            [task, "T"],
            ["the-page-s-item", "N"],
          ],
          paragraph,
        });
        await room.settle();
        expectConverged(room);
        expect(alices.map((write) => [classOf(write), write.inserted])).toEqual([["carry", 0]]);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(read(doc)).toEqual({ checked: true, items: [[task, "T"]], paragraph });
        }
      }
    );
  });

  test("Bob deletes the z of an item; Alice, who did not see it, types a z of her own after the 250th a, drops the item's first and last characters, types 1,000 b's at its end and Tabs it: the element takes the fallback, reported once, its logged delete explains nothing, and on every page and the server the copy's z comes back and Alice's stays, each by its id", async () => {
    const text = `P${"a".repeat(500)}z${"a".repeat(499)}Q`;
    const spy = spyReporter();
    await withRoom(
      `- A\n- ${text}\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const v = textblockId(room.bob.view.state.doc, text);
        let zs: { client: number; clock: number }[] = [];
        const observed = bobReconnects(
          room,
          v,
          (view) => deletes(view, v, 501),
          (view) => {
            types(view, v, "z", 251);
            deletes(view, v, 0);
            deletes(view, v, 1_001);
            types(view, v, "b".repeat(1_000));
          },
          (tabbed) => {
            alicePresses("Tab")(tabbed, v);
            zs = liveCharacterIds(tabbed.alice.doc, v, "z");
          }
        );
        expect(zs.map(({ client }) => client)).toEqual([
          room.alice.doc.clientID,
          room.alice.doc.clientID,
        ]);
        expect(observed).toEqual({
          band: [[1_001, 2_001]],
          warnings: fallbackLines([1_001, 2_001]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_001, 2_001]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [room.alice.doc, room.bob.doc, room.server]) {
          expect(textOf(elementById(doc, v))).toBe(
            `${"a".repeat(250)}z${"a".repeat(250)}z${"a".repeat(499)}${"b".repeat(1_000)}`
          );
          expect(liveCharacterIds(doc, v, "z")).toEqual(zs);
        }
      }
    );
  });

  /**
   * Bob types K at `typed` into an item that reads `ab` again and again to `length` characters,
   * while Alice, unseen, types q at `changed` and Tabs it: the best alignment leaves the K and the
   * q alone unmatched, so the first band, 9 diagonals wide, holds it where its cells are within
   * the bound.
   */
  async function abItem(length: number, typed: number, changed: number, aligned: boolean) {
    const spy = spyReporter();
    const text = "ab".repeat(length / 2);
    const element = length + 1;
    expect((element + 1) * (element + 1)).toBeGreaterThan(alignment.ALIGNMENT_BOUND);
    await withRoom(
      listSeed(text),
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, text);
        const observed = bobReconnects(
          room,
          unit,
          (view) => types(view, unit, "K", typed),
          (view) => types(view, unit, "q", changed)
        );
        const warnings = aligned ? [] : fallbackLines([element, element]);
        expect(observed).toEqual({ band: [[element, element]], warnings, whole: [] });
        expect(carryWork.alignments).toBe(aligned ? 1 : 0);
        expect(spy.report.mock.calls).toEqual(
          aligned ? [] : [["alignment-fallback", [element, element]]]
        );
        await room.settle();
        expectConverged(room);
        expectEverywhere(
          room,
          unit,
          aligned
            ? [
                { marks: {}, text: text.slice(0, typed) },
                { marks: AUTHORED, text: "K" },
                { marks: {}, text: text.slice(typed, changed) },
                { marks: AUTHORED, text: "q" },
                { marks: {}, text: text.slice(changed) },
              ]
            : [
                { marks: AUTHORED, text: "K" },
                { marks: {}, text: text.slice(0, changed) },
                { marks: AUTHORED, text: "q" },
                { marks: {}, text: text.slice(changed) },
              ]
        );
      }
    );
  }

  test("a 2,001-character item of alternating a and b whose copy differs in two places: the first band, 8 wide, takes 17,989 cells and aligns it, with no fallback and no report, and the K is carried where Bob typed it", async () => {
    await abItem(2_000, 700, 1_300, true);
  });

  test("a 400,001-character item whose copy differs in one character near the middle: the first band would take 3,599,989 cells, so the element takes the fallback, reported once, and the K is kept, at the element's start", async () => {
    await abItem(400_000, 200_000, 200_010, false);
  });

  test('the reader\'s item: Bob types "Note: " at the start of a 1,200-character item that ends "…the unit tests." and " Add more tests." at its end, and Alice, who saw neither, Tabs it: the band aligns it, nothing is reported or warned, and both runs are kept whole on every page and the server', async () => {
    const spy = spyReporter();
    await withRoom(
      listSeed(UNIT_TESTS_ITEM),
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, UNIT_TESTS_ITEM);
        const observed = bobReconnects(
          room,
          unit,
          (view) => {
            types(view, unit, "Note: ", 0);
            types(view, unit, " Add more tests.");
          },
          () => {}
        );
        await room.settle();
        expectConverged(room);
        expectEverywhere(room, unit, [
          { marks: AUTHORED, text: "Note: " },
          { marks: {}, text: UNIT_TESTS_ITEM },
          { marks: AUTHORED, text: " Add more tests." },
        ]);
        expect(observed).toEqual({ band: [[1_222, 1_200]], warnings: [], whole: [] });
        expect(spy.enabled).not.toHaveBeenCalled();
        expect(spy.report).not.toHaveBeenCalled();
      }
    );
  });

  test("the reader's item, with \" too\" typed first into a small item that Alice's numbering of the list replaces in the same transaction: the band aligns the first and the table the second, and all three runs are kept whole", async () => {
    const spy = spyReporter();
    await withRoom(
      `- first\n- ${UNIT_TESTS_ITEM}\n- small\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, UNIT_TESTS_ITEM);
        const small = textblockId(room.bob.view.state.doc, "small");
        const observed = bobReconnects(
          room,
          unit,
          (view) => {
            types(view, small, " too");
            types(view, unit, "Note: ", 0);
            types(view, unit, " Add more tests.");
          },
          () => {},
          aliceNumbersTheList
        );
        await room.settle();
        expectConverged(room);
        expectEverywhere(room, unit, [
          { marks: AUTHORED, text: "Note: " },
          { marks: {}, text: UNIT_TESTS_ITEM },
          { marks: AUTHORED, text: " Add more tests." },
        ]);
        expectEverywhere(room, small, [
          { marks: {}, text: "small" },
          { marks: AUTHORED, text: " too" },
        ]);
        expect(observed).toEqual({ band: [[1_222, 1_200]], warnings: [], whole: [[9, 5]] });
        expect(carryWork.alignments).toBe(2);
        expect(spy.report).not.toHaveBeenCalled();
      }
    );
  });

  test('Bob types "the guide and " before "the docs" at the end of a 1,193-character item, and Alice, who saw nothing, Tabs it: the band aligns it, and no "the " is lost', async () => {
    const spy = spyReporter();
    const at = DOCS_ITEM.indexOf("the docs");
    await withRoom(
      listSeed(DOCS_ITEM),
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, DOCS_ITEM);
        const observed = bobReconnects(
          room,
          unit,
          (view) => types(view, unit, "the guide and ", at),
          () => {}
        );
        await room.settle();
        expectConverged(room);
        // Bob's binding writes his typing as y-prosemirror's diff of the text: the "the " he typed
        // first reads as the item's own, so his items are "guide and the " after it, and the
        // authorship mark, which the binding writes by place, was on "guide and " of them. The
        // band matches every character of Alice's copy, and his 14 are carried whole.
        expectEverywhere(room, unit, [
          { marks: {}, text: `${DOCS_ITEM.slice(0, at)}the ` },
          { marks: AUTHORED, text: "guide and " },
          { marks: {}, text: "the docs." },
        ]);
        expect(observed).toEqual({ band: [[1_207, 1_193]], warnings: [], whole: [] });
        expect(spy.report).not.toHaveBeenCalled();
      }
    );
  });

  for (const [added, reported] of [
    ["q", false],
    ["q".repeat(1_001), true],
  ] as const) {
    test(`a 1,000-character item and a small one in one transaction, Alice's numbering, with ${reported ? "1,001 q's" : "a q"} of hers at the end of the first: ${reported ? "the first takes the fallback, reported once, the small one aligns" : "the band aligns the first and the table the small one, with no report"}, and both keep the typed text`, async () => {
      const base = "a".repeat(999);
      const spy = spyReporter();
      await withRoom(
        `- first\n- ${base}\n- small\n`,
        { bob: { reporter: spy.reporter }, relay: "room" },
        async (room) => {
          const big = textblockId(room.bob.view.state.doc, base);
          const small = textblockId(room.bob.view.state.doc, "small");
          const observed = bobReconnects(
            room,
            big,
            (view) => {
              types(view, big, "K", 0);
              types(view, small, "K");
            },
            (view) => types(view, big, added),
            aliceNumbersTheList
          );
          const target = 999 + added.length;
          expect(observed).toEqual({
            band: [[1_000, target]],
            warnings: reported ? fallbackLines([1_000, target]) : [],
            whole: [[6, 5]],
          });
          expect(carryWork.alignments).toBe(reported ? 1 : 2);
          expect(spy.report.mock.calls).toEqual(
            reported ? [["alignment-fallback", [1_000, target]]] : []
          );
          await room.settle();
          expectConverged(room);
          expectEverywhere(room, big, [
            { marks: AUTHORED, text: "K" },
            { marks: {}, text: base },
            { marks: AUTHORED, text: added },
          ]);
          expectEverywhere(room, small, [
            { marks: {}, text: "small" },
            { marks: AUTHORED, text: "K" },
          ]);
        }
      );
    });
  }

  for (const [where, text, failing] of [
    ["within the bound", "target", "alignTokens"],
    ["above the bound", "a".repeat(999), "alignTokensBanded"],
  ] as const) {
    test(`an allocation failure ${where} takes the fallback, reports the element's lengths and keeps the K, at the element's start`, async () => {
      const spy = spyReporter();
      await withRoom(
        listSeed(text),
        { bob: { reporter: spy.reporter }, relay: "room" },
        async (room) => {
          const { alice, bob } = room;
          const unit = textblockId(bob.view.state.doc, text);
          types(bob.view, unit, "K");
          types(alice.view, unit, "q");
          alicePresses("Tab")(room, unit);
          const fail = spyOn(alignment, failing).mockImplementation(() => {
            throw new RangeError("allocation refused");
          });
          const length = text.length + 1;
          try {
            // One frame: Alice's Tab, with her q, reaches Bob's K.
            expect(warned(() => room.send(alice, true))).toEqual(fallbackLines([length, length]));
          } finally {
            fail.mockRestore();
          }
          expect(spy.report.mock.calls).toEqual([["alignment-fallback", [length, length]]]);
          await room.settle();
          expectConverged(room);
          expectEverywhere(room, unit, [
            { marks: AUTHORED, text: "K" },
            { marks: {}, text },
            { marks: AUTHORED, text: "q" },
          ]);
        }
      );
    });
  }

  test("an alignment error other than an allocation failure takes no fallback: the page carries nothing for that transaction, reports nothing and warns one line", async () => {
    const spy = spyReporter();
    await withRoom(
      "- first\n- target\n",
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const unit = textblockId(bob.view.state.doc, "target");
        types(bob.view, unit, "K");
        types(alice.view, unit, "q");
        alicePresses("Tab")(room, unit);
        const fail = spyOn(alignment, "alignTokens").mockImplementation(() => {
          throw new TypeError("alignment defect");
        });
        try {
          expect(warned(() => room.send(alice, true))).toEqual([
            expect.stringContaining("whose reading failed: alignment defect"),
          ]);
        } finally {
          fail.mockRestore();
        }
        expect(spy.report).not.toHaveBeenCalled();
        await room.settle();
        expectConverged(room);
        expectEverywhere(room, unit, [
          { marks: {}, text: "target" },
          { marks: AUTHORED, text: "q" },
        ]);
      }
    );
  });

  for (const delivery of ["a catch-up batch", "a reconnect's SyncStep2"] as const) {
    for (const [added, reported] of [
      ["q", false],
      ["q".repeat(1_001), true],
    ] as const) {
      test(`two pages promote one table at once while the other's frame, with ${reported ? "1,001 q's" : "a q"} of Alice's at its end, replaces a second table's long first body cell, ${reported ? "which takes the fallback: the fallback is reported" : "which the band aligns: nothing is reported"}, the yield keeps one copy, and the page's deliberate delete made before it stays in the log and deletes the copy of its character, through ${delivery}`, async () => {
        const long = "a".repeat(999);
        const spy = spyReporter();
        await withRoom(
          `${TABLE}\n\n| G1 | G2 |\n| --- | --- |\n| ${long} | C2 |\n| D1 | D2 |`,
          { bob: { reporter: spy.reporter }, relay: "room" },
          async (room) => {
            const { alice, bob } = room;
            const carry = structuralCarryOf(bob.view);
            if (carry === undefined) throw new Error("the editor installed no structural carry");
            const [a1, a2, g1, cell, c2] = ["A1", "A2", "G1", long, "C2"].map((text) =>
              textblockId(bob.view.state.doc, text)
            );
            /** The ids of the header text `page`'s header-row delete `promote` wrote. */
            const promotionIds = (page: Page, promote: () => void): string[] => {
              const client = page.doc.clientID;
              const from = Y.getState(page.doc.store, client);
              promote();
              const to = Y.getState(page.doc.store, client);
              return runIds(readPromotionRuns(page.doc, { client, from, to }));
            };
            if (delivery === "a reconnect's SyncStep2") room.disconnect(bob);
            // Both pages delete the first table's header row unseen by each other.
            const bobs = promotionIds(bob, () => {
              placeInCell(bob.view, 0, 0);
              expect(runTableAction(bob.view, tableContext(bob.view), "delete-row")).toBe(true);
            });
            const alices = promotionIds(alice, () => alicePromotes(room));
            // Bob types into the second table's first body cell and deletes the C of C2, which
            // Alice does not see; she ends the long cell with her q's and promotes that row.
            types(bob.view, cell, "K", 0);
            const at = positionIn(bob.view.state.doc, c2, 0);
            bob.view.dispatch(bob.view.state.tr.delete(at, at + 1));
            const logged = () => carry.log.characters(c2).map(({ content }) => content);
            expect([logged(), carry.log.size]).toEqual([["C"], 1]);
            types(alice.view, cell, added);
            caretAt(alice.view, positionIn(alice.view.state.doc, g1));
            expect(runTableAction(alice.view, tableContext(alice.view), "delete-row")).toBe(true);
            const copied = charId(alice.doc, c2, alice.doc.clientID, "C");
            const writes = recordWrites(bob.doc);
            // Alice's frames reach Bob in one transaction: the room's apply of all of them merged,
            // or the server's state encoded against Bob's state vector when he comes back.
            const deliver =
              delivery === "a catch-up batch"
                ? () => room.send(alice, true)
                : () => {
                    room.send(alice);
                    room.reconnect(bob);
                  };
            expect(warned(deliver)).toEqual(
              reported ? fallbackLines([1_000, 999 + added.length]) : []
            );
            const fallback: Parameters<DeliberateDeleteReporter["report"]>[] = [
              ["alignment-fallback", [1_000, 999 + added.length]],
            ];
            expect(spy.report.mock.calls).toEqual(reported ? fallback : []);
            // Bob's own yield, in the transaction that brought Alice's frames, deleted the higher
            // client's copy of the promoted row's text.
            expect([textOf(elementById(bob.doc, a1)), textOf(elementById(bob.doc, a2))]).toEqual([
              "A1",
              "A2",
            ]);
            const yields = writes.filter((write) => write.yielded !== undefined);
            expect(yields.map(classOf)).toEqual(["promotion yield"]);
            expect(
              yields[0].deleted
                .flatMap(({ id, length }) =>
                  Array.from({ length }, (_, k) => `${id.client}:${id.clock + k}`)
                )
                .sort()
            ).toEqual((bob.doc.clientID > alice.doc.clientID ? bobs : alices).sort());
            await room.settle();
            expectConverged(room);
            // The log still holds the delete Bob made before the transaction, and its compensating
            // delete took the copy's C by its id.
            expect([logged(), carry.log.size]).toEqual([["C"], 1]);
            const compensating = writes.filter(
              (write) => write.carry !== undefined && write.inserted === 0
            );
            expect(compensating.map(({ carry: ids }) => ids)).toEqual([
              [{ id: copied, length: 1 }],
            ]);
            const reports: Parameters<DeliberateDeleteReporter["report"]>[] = [
              ...(reported ? fallback : []),
              ["fresh-character"],
            ];
            expect(spy.report.mock.calls).toEqual(reports);
            for (const doc of [alice.doc, bob.doc, room.server]) {
              expect(textOf(elementById(doc, a1))).toBe("A1");
              expect(textOf(elementById(doc, a2))).toBe("A2");
              expect(textOf(elementById(doc, c2))).toBe("2");
            }
            expectEverywhere(room, cell, [
              { marks: AUTHORED, text: "K" },
              { marks: {}, text: long },
              { marks: AUTHORED, text: added },
            ]);
          }
        );
      });
    }
  }
});

describe("case 1: a third writer's duplicate character, with the third writer's page carrying too", () => {
  /** Client ids for Bob and Carol: the lower client's y stands first in the element. */
  const LOW = 10;
  const HIGH = 20;

  for (const [size, text] of [
    ["at its own size", "B"],
    [
      "inside an element whose whole table is above the bound, which the band aligns",
      `B${"a".repeat(998)}`,
    ],
  ] as const) {
    for (const lower of ["Bob", "Carol"] as const) {
      test(`${size}, ${lower} the lower client: Bob's y and Carol's y both stay on every page and on the server`, async () => {
        await withRoom(`- A\n- ${text}\n`, { carol: true, relay: "room" }, async (room) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no third page");
          bob.doc.clientID = lower === "Bob" ? LOW : HIGH;
          carol.doc.clientID = lower === "Bob" ? HIGH : LOW;
          const unit = textblockId(bob.view.state.doc, text);
          // Bob and Carol each type y at the end of B, unseen by the other.
          for (const page of [bob, carol]) {
            caretAt(page.view, positionIn(page.view.state.doc, unit));
            typeText(page.view, "y");
          }
          // Alice takes Bob's y alone and Tabs B; Bob and Carol take each other's y, then the Tab.
          room.disconnect(carol);
          room.send(bob);
          alicePresses("Tab")(room, unit);
          room.reconnect(carol);
          room.send(alice);
          await room.settle();
          expectConverged(room);
          const names = new Map([
            [alice.doc.clientID, "alice"],
            [bob.doc.clientID, "bob"],
            [carol.doc.clientID, "carol"],
          ]);
          for (const doc of [alice.doc, bob.doc, carol.doc, room.server]) {
            // Alice's copy of Bob's y, which she saw, then the y Bob and the y Carol carried back,
            // the lower client's first: the typist's y twice and the third writer's once.
            expect(liveCharacterIds(doc, unit, "y").map(({ client }) => names.get(client))).toEqual(
              ["alice", ...(lower === "Bob" ? ["bob", "carol"] : ["carol", "bob"])]
            );
            expect(contentOf(elementById(doc, unit))).toEqual([
              { marks: {}, text },
              { marks: AUTHORED, text: "yyy" },
            ]);
          }
        });
      });
    }
  }
});

describe("a letter the page put back, beside another writer's equal letter in other marks, is carried once", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`in ab Bob deletes b and undoes the delete; Carol, unseen, types b after it; Alice, who saw neither, Tabs, through the ${relay} relay: her copy of b and Carol's b stay, and Bob's b is not carried again`, async () => {
      await withRoom(
        "- A\n- ab\n",
        { carol: true, clients: { alice: 2, bob: 3, carol: 4 }, relay, undo: "local" },
        async (room) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no third page");
          const unit = textblockId(bob.view.state.doc, "ab");
          deletesAt(bob.view, unit, 1);
          bob.view.dispatch(closeHistory(bob.view.state.tr));
          expect(pressKey(bob.view, "Mod-z").defaultPrevented).toBe(true);
          const restored = liveCharacterIds(bob.doc, unit, "b").filter(
            ({ client }) => client === bob.doc.clientID
          );
          typesAs(carol.view, unit, 2, "b", "human:carol");
          alicePresses("Tab")(room, unit);
          room.send(carol);
          room.send(bob);
          resetCarryWork();
          room.send(alice);
          const spared = [...(carryWork.spared ?? [])];
          await room.settle();
          expectConverged(room);
          const names = new Map([
            [alice.doc.clientID, "alice"],
            [bob.doc.clientID, "bob"],
            [carol.doc.clientID, "carol"],
          ]);
          for (const doc of [alice.doc, bob.doc, carol.doc, room.server]) {
            // Carol's b takes the copy of b on Bob's page, ranked above equal marks; Bob's b still
            // matches it in content and marks.
            expect(liveCharacterIds(doc, unit, "b").map(({ client }) => names.get(client))).toEqual(
              ["alice", "carol"]
            );
          }
          // Bob's page records the put-back b's drop, since it went through the second pool.
          expect(spared).toEqual(restored.map((id) => ({ ...id, pool: "unlike" })));
        }
      );
    });
  }
});

describe("a letter the replacer copied is carried once where another writer's equal letter in other marks takes its copy", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`in B Bob and Carol, unseen by each other, each type y at the end as themselves; Alice, who saw only Bob's y, Tabs, through the ${relay} relay: her copy of Bob's y and Carol's y stay, and Bob's y is not carried again`, async () => {
      await withRoom(
        "- A\n- B\n",
        { carol: true, clients: { alice: 2, bob: 3, carol: 4 }, relay },
        async (room) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no third page");
          const unit = textblockId(bob.view.state.doc, "B");
          typesAs(bob.view, unit, 1, "y", "human:bob");
          const bobs = liveCharacterIds(bob.doc, unit, "y");
          typesAs(carol.view, unit, 1, "y", "human:carol");
          room.disconnect(carol);
          room.send(bob);
          alicePresses("Tab")(room, unit);
          room.reconnect(carol);
          resetCarryWork();
          room.send(alice);
          const spared = [...(carryWork.spared ?? [])];
          await room.settle();
          expectConverged(room);
          const names = new Map([
            [alice.doc.clientID, "alice"],
            [bob.doc.clientID, "bob"],
            [carol.doc.clientID, "carol"],
          ]);
          for (const doc of [alice.doc, bob.doc, carol.doc, room.server]) {
            // Carol's y takes Alice's copy of Bob's y on Bob's page, ranked above equal marks; Bob's
            // y still matches it in content and marks, authorship included.
            expect(liveCharacterIds(doc, unit, "y").map(({ client }) => names.get(client))).toEqual(
              ["alice", "carol"]
            );
          }
          expect(spared).toEqual(bobs.map((id) => ({ ...id, pool: "unlike" })));
        }
      );
    });
  }
});

describe("a letter the page typed is carried where the replacer's only equal letter is one y-prosemirror's diff wrote again after the copy", () => {
  // 1358's shape. Alice's strong b takes the item of her copy of Bob's earlier b, by place, and
  // y-prosemirror's diff writes his b again as a new item, later than her copy: her one b in his
  // look. The room re-encodes the format items her typing deleted as collected, and the alignment
  // pairs them with his earlier b and with Carol's letters, which leaves the rewrite unmatched;
  // without Carol's letters, his new b pairs with one of those items instead. Through the sender
  // relay those items keep their content, and his earlier b pairs with the rewrite.
  test("in bb, a break and b, Alice types c at the start, then Bob types b before the break, and every page has both; Bob deletes the break and the b after it, then the two b's after c, and types b at the start; Alice, who saw none of it, Tabs and types b in strong after the two b's; Carol, who saw neither, pastes ebQ in emphasis over the break and the b after it; Alice's writes reach Bob after Carol's, in one merged frame, through the room relay: Bob's b typed at the start stays, beside Alice's copy of his earlier b", async () => {
    await withRoom(
      "- first\n- bb\\\n  b\n",
      {
        author: SEED_AUTHOR,
        carol: true,
        clients: { alice: 2, bob: 4, carol: 3 },
        relay: "room",
      },
      async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no third page");
        const unit = textblockId(bob.view.state.doc, "bb\nb");
        typesAs(alice.view, unit, 0, "c", "human:alice");
        room.sync();
        await room.settle();
        typesAs(bob.view, unit, 3, "b", "human:bob");
        room.sync();
        await room.settle();
        for (const at of [4, 1]) {
          const from = positionIn(bob.view.state.doc, unit, at);
          bob.view.dispatch(bob.view.state.tr.delete(from, from + 2));
        }
        typesAs(bob.view, unit, 0, "b", "human:bob");
        alicePresses("Tab")(room, unit);
        typesAs(alice.view, unit, 3, "b", "human:alice", "strong");
        const { state } = carol.view;
        const marks = [
          state.schema.marks.proofAuthored.create({ by: "human:carol" }),
          state.schema.marks.emphasis.create(),
        ];
        carol.view.dispatch(
          state.tr
            .replaceWith(
              positionIn(state.doc, unit, 4),
              positionIn(state.doc, unit, 6),
              state.schema.text("ebQ", marks)
            )
            .setMeta("uiEvent", "paste")
        );
        room.send(carol);
        room.send(alice, true);
        room.send(bob);
        await room.settle();
        expectConverged(room);
        const names = new Map([
          [alice.doc.clientID, "alice"],
          [bob.doc.clientID, "bob"],
          [carol.doc.clientID, "carol"],
        ]);
        for (const doc of [alice.doc, bob.doc, carol.doc, room.server]) {
          // Written after the copy, her rewrite is no copy of the b he typed unseen.
          expect(
            liveTokens(doc, unit)
              .filter(({ look }) => describeLook(look) === "b (by human:bob)")
              .map(({ id }) => names.get(Number(id.split(":")[0])))
          ).toEqual(["bob", "alice"]);
        }
      }
    );
  });
});

describe("where the replacer's update arrives with collected items, the page's letter the alignment pairs with one is not carried, since the page cannot tell a collected copy of its letter from a collected format item", () => {
  // Alice's typing after her Tab deletes format items of her copy. The room re-encodes them, and
  // the server's state hands them over, collected: the page reads them as letters whose content
  // is gone, and the alignment, which counts matches first, can pair its letter with one. Such a
  // match is the only sign that a copy held the letter where the writer deleted her copy of it
  // in the same frame (`a copy deleted in the same frame` in structural-carry.test.ts), so the
  // letter stays out. The sender relay passes her own bytes, in which those items keep their
  // content.
  for (const relay of ["room", "sender"] as const) {
    const kept = relay === "sender";
    test(`in bb Alice types c at the start, then Bob types b at the end, and every page has both; Bob deletes the two b's after c and types b at the start; Alice, who saw neither, Tabs and types b in strong after the two b's, in one merged frame, through the ${relay} relay: Bob's b typed at the start is ${kept ? "kept" : "lost"}, and Alice's copy of his earlier b stays`, async () => {
      await withRoom(
        "- first\n- bb\n",
        { author: SEED_AUTHOR, clients: { alice: 2, bob: 4, carol: 3 }, relay },
        async (room) => {
          const { alice, bob } = room;
          const unit = textblockId(bob.view.state.doc, "bb");
          typesAs(alice.view, unit, 0, "c", "human:alice");
          room.sync();
          await room.settle();
          typesAs(bob.view, unit, 3, "b", "human:bob");
          room.sync();
          await room.settle();
          const from = positionIn(bob.view.state.doc, unit, 1);
          bob.view.dispatch(bob.view.state.tr.delete(from, from + 2));
          typesAs(bob.view, unit, 0, "b", "human:bob");
          alicePresses("Tab")(room, unit);
          typesAs(alice.view, unit, 3, "b", "human:alice", "strong");
          room.send(alice, true);
          room.send(bob);
          await room.settle();
          expectConverged(room);
          const names = new Map([
            [alice.doc.clientID, "alice"],
            [bob.doc.clientID, "bob"],
          ]);
          for (const doc of [alice.doc, bob.doc, room.server]) {
            expect(
              liveTokens(doc, unit)
                .filter(({ look }) => describeLook(look) === "b (by human:bob)")
                .map(({ id }) => names.get(Number(id.split(":")[0])))
            ).toEqual(kept ? ["bob", "alice"] : ["alice"]);
          }
        }
      );
    });
  }
});

describe("where the replacer's update arrives with collected items, a collected item stands for the page's letter only where the delete set of the frame that brought it names that letter, so a letter the page typed unseen by the replacer and by the room is carried", () => {
  for (const [delivery, relay] of [
    ["on her reconnect", "sender"],
    ["on her reconnect", "room"],
    ["in one merged frame", "room"],
    ["in one merged frame", "sender"],
  ] as const) {
    test(`in dcc Alice types b at the end, and every page has it; Alice Tabs and types d in strong after the first c; Carol, who saw neither, selects the second c and types bQ over it, and gets Alice's writes ${delivery}, through the ${relay} relay: Carol's b and Q are kept`, async () => {
      await withRoom(
        "- first\n- dcc\n",
        { author: SEED_AUTHOR, carol: true, clients: { alice: 2, bob: 3, carol: 4 }, relay },
        async (room) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no third page");
          const unit = textblockId(bob.view.state.doc, "dcc");
          typesAs(alice.view, unit, 3, "b", "human:alice");
          room.sync();
          await room.settle();
          alicePresses("Tab")(room, unit);
          typesAs(alice.view, unit, 2, "d", "human:alice", "strong");
          const reconnects = delivery === "on her reconnect";
          if (reconnects) room.disconnect(carol);
          const { state } = carol.view;
          const from = positionIn(state.doc, unit, 2);
          carol.view.dispatch(
            state.tr.setSelection(TextSelection.create(state.doc, from, from + 1))
          );
          const before = getCurrentActor();
          setCurrentActor("human:carol");
          try {
            typeText(carol.view, "bQ");
          } finally {
            setCurrentActor(before);
          }
          room.send(alice, !reconnects);
          if (reconnects) {
            await room.settle();
            room.reconnect(carol);
          } else {
            room.send(carol);
          }
          await room.settle();
          expectConverged(room);
          for (const doc of [alice.doc, bob.doc, carol.doc, room.server]) {
            expect(
              liveTokens(doc, unit)
                .filter(({ look }) => look.includes('"human:carol"'))
                .map(({ letter }) => letter)
            ).toEqual(["b", "Q"]);
          }
        }
      );
    });
  }
});

describe("a letter Bob deleted beside a letter equal to it in content and marks, or in content where the alignment paired it with a letter in other marks, does not place him", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`in cd Alice types c at the start; Bob deletes the second c; Carol, unseen by Bob, retypes the first as hers in strong, and Alice Tabs, through the ${relay} relay: the seed's c stays, as at main`, async () => {
      await withRoom(
        "- first\n- cd\n",
        { author: SEED_AUTHOR, carol: true, clients: CAROL_ALICE_BOB, relay },
        async (room) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no third page");
          const unit = textblockId(alice.view.state.doc, "cd");
          typesAs(alice.view, unit, 0, "c", "human:alice");
          room.sync();
          await room.settle();
          // y-prosemirror's diff writes Alice's c after the seed's, so the looks stand by place:
          // Bob's delete of the second c takes her item, and Carol's retype of the first takes
          // it too, leaving Alice's copy two c's that Bob's page cannot tell apart from his one.
          deletesAt(bob.view, unit, 1);
          room.disconnect(bob);
          deletesAt(carol.view, unit, 0);
          typesAs(carol.view, unit, 0, "c", "human:carol", "strong");
          room.send(carol);
          await room.settle();
          alicePresses("Tab")(room, unit);
          room.send(alice);
          room.reconnect(bob);
          await room.settle();
          expectConverged(room);
          for (const doc of [alice.doc, bob.doc, carol.doc, room.server]) {
            expect(
              liveTokens(doc, unit)
                .map(({ look }) => describeLook(look))
                .join(" ")
            ).toBe("c (by human:carol, strong) c (by human:seed) d (by human:seed)");
          }
        }
      );
    });
  }
});

describe("a letter Bob kept is paired with Alice's copy by the look its writer wrote, not the one y-prosemirror's diff moved onto it", () => {
  // Bob deletes e, then Alice's c by place: his diff deletes the seed's c item and leaves its look
  // on Alice's. Read as its writer wrote it, with the format items his delete removed, her c pairs
  // with her copy of it, and the copy of the seed's c he deleted is deleted.
  for (const relay of ["sender", "room"] as const) {
    test(`in ec Alice types c at the start, and every page has it; Bob, offline, deletes e, then Alice's c by place; Alice types x at the end and Tabs, through the ${relay} relay: her c and x stay`, async () => {
      await withRoom("- first\n- ec\n- last\n", { author: SEED_AUTHOR, relay }, async (room) => {
        const { alice, bob } = room;
        const unitId = textblockId(bob.view.state.doc, "ec");
        typesAs(alice.view, unitId, 0, "c", "human:alice");
        room.sync();
        await room.settle();
        room.disconnect(bob);
        deletesAt(bob.view, unitId, 1);
        deletesAt(bob.view, unitId, 0);
        typesAs(alice.view, unitId, 3, "x", "human:alice");
        alicePresses("Tab")(room, unitId);
        room.sync();
        await room.settle();
        room.reconnect(bob);
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(
            liveTokens(doc, unitId)
              .map(({ look }) => describeLook(look))
              .join(" ")
          ).toBe("c (by human:alice) x (by human:alice)");
        }
      });
    });
  }
  // 1262's shape, on the generator's seed and clients. Alice's later typing in the frame of her
  // move swaps the looks of two copies side by side: her copy of the b Bob deleted wears his kept
  // b's look, and her copy of his kept b the deleted one's. The copy of his kept b, in the deleted
  // b's look, is deleted, so his b's look stays where the run with no structural edit shows it.
  test("1262's shape: where Alice's later typing swapped the looks of her copies of Bob's kept b and the b he deleted, the copy wearing the deleted b's look is deleted, and his b's look stays", async () => {
    const options = {
      author: "human:alice",
      clients: CAROL_ALICE_BOB,
      relay: "sender" as const,
    };
    await withRoom("- first\n- baaaa\\\n  b\n", options, async (room) => {
      const { alice, bob } = room;
      const seedId = textblockId(alice.view.state.doc, "baaaa\nb");
      typesAs(alice.view, seedId, 4, "b", "human:alice");
      room.sync();
      await room.settle();
      typesAs(alice.view, seedId, 0, "b", "human:alice");
      room.sync();
      await room.settle();
      typesAs(bob.view, seedId, 5, "b", "human:bob");
      room.sync();
      await room.settle();
      const typed =
        (offset: number, mark?: "emphasis"): Replace =>
        (writers, id) =>
          typesAs(writers.alice.view, id, offset, "b", "human:alice", mark);
      const unitId = await deleteBesideATab(
        room,
        bobEdits(6, ["break", 5], ["break", 4]),
        "bbaaabba\nb",
        "sender",
        "one merged frame",
        "the typing first",
        [typed(2), ...aliceMovesUpInTwo(), typed(6), typed(2, "emphasis")]
      );
      expectConverged(room);
      expect(
        liveTokens(room.server, unitId)
          .map(({ look }) => describeLook(look))
          .join(" ")
      ).toBe(
        `${"b (by human:alice) ".repeat(2)}b (emphasis, by human:alice) b (by human:alice) ${"a (by human:alice) ".repeat(3)}b (by human:bob) b (by human:alice) a (by human:alice) <hardbreak[["isInline",false]]> b (by human:alice)`
      );
    });
  });
  /** Records each update `doc` writes itself while `write` runs. */
  const framesOf = (doc: Y.Doc, write: () => void): Uint8Array[] => {
    const frames: Uint8Array[] = [];
    const record = (update: Uint8Array, origin: unknown) => {
      if (origin !== RELAY) frames.push(update);
    };
    doc.on("update", record);
    try {
      write();
    } finally {
      doc.off("update", record);
    }
    return frames;
  };
  /** Bolds, or with `remove` unbolds, the characters `from` to `to` of the unit, as no one. */
  const bold = (view: EditorView, unitId: string, from: number, to: number, remove = false) => {
    const { doc, schema } = view.state;
    const [start, end] = [positionIn(doc, unitId, from), positionIn(doc, unitId, to)];
    view.dispatch(
      remove
        ? view.state.tr.removeMark(start, end, schema.marks.strong)
        : view.state.tr.addMark(start, end, schema.marks.strong.create())
    );
  };
  // Carol deletes z, and every page has it: Bob's page collects it unnamed, so his element holds a
  // wildcard and the copy embeds in more than one way. Bob, offline, deletes the bold b; Alice
  // Tabs, and Carol, who has her copy, bolds the copy of the plain b and unbolds the copy of the
  // bold one. Bob gets Alice's and Carol's writes in one frame. The two copies wear each other's
  // look, but Carol's format items make them: the swap is not the replacer's, so her copy of the
  // deleted b goes by its identity, and Carol's bold stays.
  test("in xb**b**yz Carol deletes z; Bob, offline, deletes the bold b; Alice Tabs; Carol bolds her copy of the plain b and unbolds her copy of the bold one; Bob gets both in one frame: the copy of the bold b goes, and Carol's bold b stays", async () => {
    await withRoom(
      "- first\n- xb**b**yz\n- last\n",
      { carol: true, relay: "sender" },
      async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no Carol");
        const unitId = textblockId(bob.view.state.doc, "xbbyz");
        deletesAt(carol.view, unitId, 4);
        room.sync();
        await room.settle();
        room.disconnect(bob);
        deletesAt(bob.view, unitId, 2);
        const hers = framesOf(alice.doc, () => alicePresses("Tab")(room, unitId));
        room.sync();
        await room.settle();
        const carols = framesOf(carol.doc, () => {
          bold(carol.view, unitId, 1, 2);
          bold(carol.view, unitId, 2, 3, true);
        });
        room.sync();
        await room.settle();
        Y.applyUpdate(bob.doc, Y.mergeUpdates([...hers, ...carols]), RELAY);
        room.reconnect(bob);
        await room.settle();
        expectConverged(room);
        expect(
          liveTokens(room.server, unitId)
            .map(({ look }) => describeLook(look))
            .join(" ")
        ).toBe("x b (strong) y");
      }
    );
  });
  // The swap's pair on tokens written here: Bob kept a b in one look and deleted the b after it in
  // another; at the window's bound beside her copy of the deleted b stands the letter the alignment
  // paired with his kept b, and the two wear each other's look live. Where that letter is a copy,
  // the swap holds and it is deleted in the deleted b's stead. Where it is a letter Alice typed
  // after her copy, it has no look the copy wrote, so it is no copy and never deleted for it; in
  // other marks than his kept b, the around rule then places nothing. No room gives that second
  // shape, since y-prosemirror's diff writes her later letter at the end of a run of equal letters,
  // so it is written here as tokens.
  for (const later of [false, true]) {
    test(`Bob's kept b paired with ${later ? "a letter Alice typed after her copy" : "her copy of it"}, beside her copy of his deleted b with the looks crossed: ${later ? "nothing is deleted" : "the paired copy is deleted"}`, () => {
      const [plain, bolded, seed] = ['{"a":1}', '{"b":1}', '{"s":1}'];
      const own = (key: string, clock: number, marks: string) => ({
        client: 1,
        clock,
        key,
        length: 1,
        marks,
        own: false,
      });
      const copy = (
        key: string,
        clock: number,
        offset: number,
        marks: string,
        copied?: string
      ) => ({
        client: 3,
        clock,
        fresh: true,
        key,
        length: 1,
        live: true,
        marks,
        offset,
        ...(copied === undefined ? { later: true } : { copyMarks: copied }),
      });
      const unit = [own("x", 0, seed), own("b", 1, plain), own("y", 3, seed)];
      const target = [
        copy("x", 10, 0, seed, seed),
        copy("b", 20, 1, bolded, later ? undefined : plain),
        copy("b", 12, 2, plain, bolded),
        copy("y", 13, 3, seed, seed),
      ];
      const matches = Int32Array.from([0, 1, 3]);
      const logged = [
        {
          after: { client: 1, clock: 3 },
          before: { client: 1, clock: 1 },
          content: "b",
          id: { client: 1, clock: 2 },
          marks: bolded,
        },
      ];
      const refused: Refusal[] = [];
      const explained = alignment.explainLogged(
        unit,
        target,
        matches,
        3,
        logged,
        { children: [], hidden: [], origins: [] },
        undefined,
        () => -1,
        refused
      );
      expect(explained.map(({ at }) => at)).toEqual(later ? [] : [1]);
      expect([...matches]).toEqual(later ? [0, 1, 3] : [0, 2, 3]);
      expect(refused.map(({ rule }) => rule)).toEqual(later ? ["around"] : []);
    });
  }
});

// v34's restore limit: neither carry holds the other page's item when it plans, and a carry's
// delete carries no mark across the wire, so Bob's page cannot tell Carol's carried delete of
// Alice's copy from Alice's own delete, and his restored letter goes with it.
describe("a letter Bob's Undo restored is lost where Carol, who saw neither his delete nor his Undo, deleted it", () => {
  for (const relay of ["sender", "room"] as const) {
    for (const carolDeletes of [true, false]) {
      const reads = carolDeletes ? "a" : "ab";
      test(`in ab Bob deletes b and undoes it${carolDeletes ? ", Carol deletes b" : ""}, and Alice, who saw none of it, Tabs, through the ${relay} relay: ${reads}`, async () => {
        await withRoom(
          "- first\n- ab\n- last\n",
          { carol: true, relay, undo: "local" },
          async (room) => {
            const { alice, bob, carol } = room;
            if (carol === undefined) throw new Error("the room has no third page");
            const unitId = textblockId(alice.view.state.doc, "ab");
            deletesAt(bob.view, unitId, 1);
            bob.view.dispatch(closeHistory(bob.view.state.tr));
            expect(pressKey(bob.view, "Mod-z").defaultPrevented).toBe(true);
            if (carolDeletes) deletesAt(carol.view, unitId, 1);
            alicePresses("Tab")(room, unitId);
            room.send(alice);
            await room.settle();
            room.send(bob);
            room.send(carol);
            await room.settle();
            expectHeld(room, unitId, { text: reads });
          }
        );
      });
    }
  }
});

describe("an error in one carry's write or content drops that carry alone", () => {
  test("a compensating delete whose write fails still lets the carry's text in, with one warning", async () => {
    await withRoom(AZB_LIST, { relay: "room" }, async (room) => {
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "azb");
      // A text carry and a compensating delete in one plan.
      deletesTheZ(bob.view, unitId);
      caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
      typeText(bob.view, "K");
      caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
      expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      const fail = spyOn(itemRanges, "deleteItemRanges").mockImplementationOnce(() => {
        throw new Error("delete refused");
      });
      try {
        const warnings = await carryWarnings(async () => {
          room.send(alice);
          await Promise.resolve();
        });
        expect(warnings).toEqual([expect.stringContaining("whose write failed: delete refused")]);
      } finally {
        fail.mockRestore();
      }
      await room.settle();
      expectConverged(room);
      for (const doc of [alice.doc, bob.doc, room.server]) {
        expect(textOf(elementById(doc, unitId))).toBe("azbK");
      }
    });
  });

  test("content the schema refuses drops its own transaction's carry, and the carry of another transaction in the same microtask is written", async () => {
    await withRoom(
      "- first\n- alpha\n\nGap\n\n- second\n- bravo",
      { relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const units = ["alpha", "bravo"].map((text) => textblockId(bob.view.state.doc, text));
        for (const [unit, typed] of [
          [units[0], "X"],
          [units[1], "Y"],
        ] as const) {
          caretAt(bob.view, positionIn(bob.view.state.doc, unit));
          typeText(bob.view, typed);
        }
        // Two Tabs, two frames: two transactions whose carries one microtask writes.
        for (const unit of units) alicePresses("Tab")(room, unit);
        const { schema: own } = bob.view.state;
        const refuse = spyOn(own, "text").mockImplementation((text, marks) => {
          if (text === "X") throw new RangeError("the schema refuses X");
          return Object.getPrototypeOf(own).text.call(own, text, marks);
        });
        try {
          const warnings = await carryWarnings(async () => {
            room.send(alice);
            await Promise.resolve();
          });
          expect(warnings).toEqual([
            expect.stringContaining("whose reading failed: the schema refuses X"),
          ]);
        } finally {
          refuse.mockRestore();
        }
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(units.map((unit) => textOf(elementById(doc, unit)))).toEqual(["alpha", "bravoY"]);
        }
      }
    );
  });
});

test("a thrown planner error leaves the update applied, the document intact and later listeners running", async () => {
  await withRoom(TAB_LIST, { relay: "room" }, async (room) => {
    const { bob } = room;
    const unit = textblockId(bob.view.state.doc, "KTARGET");
    typesKept(bob.view, unit);
    alicePresses("Tab")(room, unit);
    let applied = false;
    const later = (transaction: Y.Transaction) => {
      if (!transaction.local) applied = true;
    };
    bob.doc.on("afterTransaction", later);
    const fail = spyOn(carryPlanner, "planCarry").mockImplementation(() => {
      throw new Error("planner refused");
    });
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    try {
      expect(() => room.send(room.alice)).not.toThrow();
      expect(applied).toBe(true);
      expect(warn.mock.calls).toEqual([[expect.stringContaining("origin relay")]]);
      expect(String(warn.mock.calls[0][0])).toContain("planner refused");
    } finally {
      warn.mockRestore();
      fail.mockRestore();
      bob.doc.off("afterTransaction", later);
    }
    await room.settle();
    expectConverged(room);
    expect(textOf(elementById(bob.doc, unit))).toBe("KTARGET");
  });
});

/** The hard breaks of the textblock with `unitId` in `doc`, each by the client that wrote it. */
function breakWriters(doc: Y.Doc, unitId: string): number[] {
  return elementById(doc, unitId)
    .toArray()
    .flatMap((child) =>
      child instanceof Y.XmlElement && child.nodeName === "hardbreak" && child._item !== null
        ? [child._item.id.client]
        : []
    );
}

/**
 * Bob's edits of the textblock with `unitId` as the generated rows write them: a delete of
 * `length` tokens at a content offset in one transaction, or a hard break put at one.
 */
function bobWrites(
  ...edits: readonly (readonly ["delete", number, number] | readonly ["break", number])[]
) {
  return (view: EditorView, unitId: string): void => {
    for (const edit of edits) {
      const at = positionIn(view.state.doc, unitId, edit[1]);
      if (edit[0] === "delete") view.dispatch(view.state.tr.delete(at, at + edit[2]));
      else view.dispatch(view.state.tr.insert(at, view.state.schema.nodes.hardbreak.create()));
    }
  };
}

describe("a hard break Bob typed that the copy's ways into his element, in order, cannot hold is carried, though the copy holds a break of its own", () => {
  // An inline node carries no author, so the alignment pairs Bob's break with the copy's break,
  // here Alice's copy of the seed's break he deleted, and that pair would read as evidence that
  // she had his. Each copy token copies an item of his element, in order: where no such way pairs
  // his break with a copy token, she never had it, and it goes at the one place the ways leave.
  for (const delivery of DELIVERIES) {
    const [relay, via] = relayAndVia(delivery);
    for (const order of ORDERS) {
      test(`in d, a break and dd, Bob deletes the break and the d after it, then the first d, and puts a break after the d left; Alice, who saw none of it, Tabs, ${order}, through ${delivery}: his break stands at the end, written by his page`, async () => {
        await withRoom(
          "- first\n- d\\\n  dd\n",
          { author: SEED_AUTHOR, clients: CAROL_ALICE_BOB, relay },
          async (room) => {
            const unitId = await deleteBesideATab(
              room,
              bobWrites(["delete", 1, 2], ["delete", 0, 1], ["break", 1]),
              "d\ndd",
              relay,
              via,
              order
            );
            expectHeld(room, unitId, { text: "d<hardbreak>dd<hardbreak>" });
            for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
              expect(breakWriters(doc, unitId)).toEqual([3, 4]);
            }
          }
        );
      });
    }
  }
  for (const relay of ["sender", "room"] as const) {
    for (const via of VIAS) {
      test(`in ba, a break and a, Bob deletes every letter and the break and puts a break at the start; Alice, who saw none of it, moves the item up as a cut and a paste, through the ${relay} relay, ${via}: his letters stay deleted, her copy of the seed's break comes back, as at main, and his break stands before it, written by his page`, async () => {
        await withRoom(
          "- first\n- ba\\\n  a\n",
          { author: SEED_AUTHOR, clients: { alice: 3, bob: 2, carol: 4 }, relay },
          async (room) => {
            const unitId = await deleteBesideATab(
              room,
              bobWrites(["delete", 0, 2], ["delete", 0, 2], ["break", 0]),
              "ba\na",
              relay,
              via,
              "the typing first",
              aliceMovesUpInTwo()
            );
            expectHeld(room, unitId, { text: "<hardbreak><hardbreak>" });
            for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
              expect(breakWriters(doc, unitId)).toEqual([2, 3]);
            }
          }
        );
      });
    }
  }
});

describe("where the frame that replaces the item brings a struct its sender had collected, Bob's page cannot tell its own hard break from the copy's: his unseen break is lost, as at main, and one she had reads once", () => {
  // A collected struct may hold what the copy holds, anywhere, so the page reads no members and
  // cannot show that the copy lacks his break; the copy's break pairs with his. Where Alice never
  // had it, it is lost, as at main. Where she had it and pasted seed letters around it, which the
  // room's encoding brings collected, the page reads the same, and carrying it would double it.
  const OPTIONS = { author: SEED_AUTHOR, clients: { alice: 2, bob: 3, carol: 4 } } as const;
  for (const [relay, via] of [
    ["sender", "one merged frame"],
    ["room", "one merged frame"],
    ["room", "a reconnect"],
  ] as const) {
    test(`in bb, a break and bb, Bob deletes the break and the b's after it and puts a break at the start; Alice, who saw none of it, types an emphasized b at 4 and moves the item up as a cut and a paste, through the ${relay} relay, ${via}: one break stands, her copy of the seed's`, async () => {
      await withRoom("- first\n- bb\\\n  bb\n", { ...OPTIONS, relay }, async (room) => {
        const unitId = textblockId(room.bob.view.state.doc, "bb\nbb");
        const replaced = watchReplacement(room, room.bob, unitId, () => undefined);
        await deleteBesideATab(
          room,
          bobWrites(["delete", 2, 2], ["delete", 2, 1], ["break", 0]),
          "bb\nbb",
          relay,
          via,
          "the edit first",
          [
            (inner, unit) => typesAs(inner.alice.view, unit, 4, "b", "human:alice", "emphasis"),
            ...aliceMovesUpInTwo(),
          ]
        );
        expect(replaced()?.collected).toBe(true);
        expectHeld(room, unitId, { text: "bb<hardbreak>bbb" });
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          expect(breakWriters(doc, unitId)).toEqual([2]);
        }
      });
    });
  }
  for (const lifted of [false, true]) {
    for (const via of ["one merged frame", "a reconnect"] as const) {
      test(`in bb, a break and bb, Bob deletes the break and the b's after it and puts a break at the start, and Alice has it; she pastes two seed b's before his break and one at the end and moves the item up as a cut and a paste, through the room relay, ${via}: ${lifted ? "with the limit lifted (a control), his page carries its break and it reads twice" : "his break reads once, her copy of it"}`, async () => {
        // The control lifts the limit: no transaction reads as bringing collected content.
        const lift = lifted
          ? spyOn(carryRead, "collectedArrived").mockReturnValue(false)
          : undefined;
        try {
          await withRoom("- first\n- bb\\\n  bb\n", { ...OPTIONS, relay: "room" }, async (room) => {
            const { alice, bob } = room;
            const unitId = textblockId(bob.view.state.doc, "bb\nbb");
            bobWrites(["delete", 2, 2], ["delete", 2, 1], ["break", 0])(bob.view, unitId);
            room.send(bob);
            await room.settle();
            expect(textOf(elementById(alice.doc, unitId))).toBe("<hardbreak>bb");
            const replaced = watchReplacement(room, bob, unitId, () => undefined);
            if (via === "a reconnect") room.disconnect(bob);
            const pastes = (offset: number, text: string) => {
              const { doc, schema } = alice.view.state;
              const marks = doc.nodeAt(positionIn(doc, unitId, 1))?.marks ?? [];
              alice.view.dispatch(
                alice.view.state.tr
                  .insert(positionIn(doc, unitId, offset), schema.text(text, marks))
                  .setMeta("uiEvent", "paste")
              );
            };
            pastes(0, "bb");
            pastes(5, "b");
            expect(textOf(elementById(alice.doc, unitId))).toBe("bb<hardbreak>bbb");
            for (const write of aliceMovesUpInTwo()) write(room, unitId);
            if (via === "a reconnect") {
              room.sync();
              room.reconnect(bob);
            } else {
              room.send(alice, true);
            }
            await room.settle();
            expect(replaced()?.collected).toBe(true);
            for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
              expect(breakWriters(doc, unitId)).toHaveLength(lifted ? 2 : 1);
              if (!lifted) expect(breakWriters(doc, unitId)).toEqual([2]);
            }
            if (!lifted) expectHeld(room, unitId, { text: "bb<hardbreak>bbb" });
          });
        } finally {
          lift?.mockRestore();
        }
      });
    }
  }
});

describe("where Bob's own element holds, beside his hard break, a child it can read only as collected content, his page cannot tell his break from the copy's: his unseen break is lost, as at main, and one she had reads once", () => {
  // Bob kept the seed's break and put his own right after it; Carol, seen by Bob, typed over the
  // seed's break, so his page holds that break, and the texts around it, as children Yjs collected
  // whole. The copy's ways into his element may pair the copy's one break with his or with such a
  // child, so nothing shows that the copy lacks his. Where Alice saw neither his break nor Carol's
  // edit, the copy's break is hers of the seed's, and his is lost, as at main; where she saw both,
  // it is hers of his, and his reads once. No collected struct arrives.
  for (const relay of ["sender", "room"] as const) {
    for (const sawBob of [false, true]) {
      const what = sawBob
        ? "Alice, who has his break and Carol's edit, Tabs: his break reads once, her copy of it"
        : "Alice, who saw neither, Tabs: his break is lost, as at main, and her copy of the seed's break stands";
      test(`in b, a break and aaab, Bob deletes b and two a's and puts a break after the seed's; Carol, seen by Bob, types a strong a over the seed's break; ${what}, through the ${relay} relay`, async () => {
        await withRoom(
          "- first\n- b\\\n  aaab\n",
          { author: SEED_AUTHOR, carol: true, clients: { alice: 2, bob: 3, carol: 4 }, relay },
          async (room) => {
            const { alice, bob, carol } = room;
            if (carol === undefined) throw new Error("the room has no Carol");
            const unitId = textblockId(bob.view.state.doc, "b\naaab");
            bobWrites(["delete", 0, 1], ["delete", 1, 2], ["break", 1])(bob.view, unitId);
            const { doc } = carol.view.state;
            carol.view.dispatch(
              carol.view.state.tr.setSelection(
                TextSelection.create(doc, positionIn(doc, unitId, 1), positionIn(doc, unitId, 2))
              )
            );
            const before = getCurrentActor();
            setCurrentActor("human:carol");
            try {
              carol.view.dispatch(
                carol.view.state.tr.addStoredMark(carol.view.state.schema.marks.strong.create())
              );
              typeText(carol.view, "a");
            } finally {
              setCurrentActor(before);
            }
            if (sawBob) {
              room.send(bob);
              room.send(carol);
              await room.settle();
              expect(breakWriters(alice.doc, unitId)).toEqual([3]);
              alicePresses("Tab")(room, unitId);
            } else {
              alicePresses("Tab")(room, unitId);
              room.send(carol);
            }
            // His break stands between two children his page can read only as collected content.
            const item = elementById(bob.doc, unitId)
              .toArray()
              .find(
                (child) => child instanceof Y.XmlElement && child._item?.id.client === 3
              )?._item;
            expect(item?.left?.content).toBeInstanceOf(Y.ContentDeleted);
            expect(item?.right?.content).toBeInstanceOf(Y.ContentDeleted);
            const replaced = watchReplacement(room, bob, unitId, () => undefined);
            room.send(alice);
            room.send(bob);
            await room.settle();
            expect(replaced()?.collected).toBe(false);
            expectConverged(room);
            for (const page of [...room.pages.map((each) => each.doc), room.server]) {
              expect(breakWriters(page, unitId)).toEqual([2]);
            }
          }
        );
      });
    }
  }
});

/** A row of a case's table: its steps, the unit's text, Bob's edits, and the text it reads. */
type CaseRow = readonly [string, string, (view: EditorView, unitId: string) => void, string];

/**
 * What the server reads where `row`'s edits in the seed `markdown` meet Alice's stale Tab, through
 * the sender relay in separate frames, the typing first, while `seam`, a spy that takes a reading
 * of the carry away, is in place; the spy is restored after.
 */
async function readsWith(
  seam: { mockRestore(): void },
  markdown: string,
  [, unitText, edits]: CaseRow
): Promise<string> {
  try {
    let read = "";
    await withRoom(markdown, { relay: "sender" }, async (room) => {
      const unitId = await deleteBesideATab(
        room,
        edits,
        unitText,
        "sender",
        "separate frames",
        "the typing first"
      );
      expectConverged(room);
      read = textOf(elementById(room.server, unitId));
    });
    return read;
  } finally {
    seam.mockRestore();
  }
}

describe("the fourth case loses a hard break Bob puts inside a text Alice copied, as at main, and every letter he typed before it", () => {
  // His break inside a text makes y-prosemirror write the rest of that text again after it, as
  // new items of his at higher clocks. Alice, who saw none of it, Tabs; the alignment pairs those
  // letters with her copy of the seed's, and the match reads as her having held his client up to
  // them, so his break and each letter he typed before it stay lost, as at main, which loses all
  // his typing. A letter he typed after the break has a higher clock and is carried, and so is a
  // second break put beside the first, which writes nothing again.
  const bobTypes = (offset: number, text: string) => (view: EditorView, unitId: string) =>
    typesAs(view, unitId, offset, text, "human:bob");
  const ROWS: readonly CaseRow[] = [
    ["in abcd Bob puts a break after c", "abcd", bobEdits(["break", 3]), "abcd"],
    [
      "in ab, a hard break and cd, Bob puts a break after c",
      "ab\ncd",
      bobEdits(["break", 4]),
      "ab<hardbreak>cd",
    ],
    [
      "in abcd Bob types XY at the start, then puts a break after c",
      "abcd",
      (view, unitId) => {
        bobTypes(0, "XY")(view, unitId);
        bobEdits(["break", 5])(view, unitId);
      },
      "abcd",
    ],
    [
      "in abcd Bob puts a break after c, then types XY at the start",
      "abcd",
      (view, unitId) => {
        bobEdits(["break", 3])(view, unitId);
        bobTypes(0, "XY")(view, unitId);
      },
      "XYabcd",
    ],
    [
      "in abcd Bob puts two breaks after c",
      "abcd",
      bobEdits(["break", 3], ["break", 3]),
      "abc<hardbreak>d",
    ],
  ];
  for (const [steps, unitText, edits, text] of ROWS) {
    const markdown = listSeed(unitText, { last: true });
    for (const relay of ["sender", "room"] as const) {
      for (const via of VIAS) {
        for (const order of ORDERS) {
          test(`${steps}; Alice, who saw none of it, Tabs, ${order}, through the ${relay} relay, ${via}: ${text}`, async () => {
            await withRoom(markdown, { relay }, async (room) => {
              const unitId = await deleteBesideATab(room, edits, unitText, relay, via, order);
              expectHeld(room, unitId, { text });
            });
          });
        }
      }
    }
  }

  test("the control: where no match of the alignment reads as evidence of what Alice held, nothing shows that she held his client, and the table's first row reads another text than its own", async () => {
    const [steps, unitText, , text] = ROWS[0];
    const align = alignment.alignTokens;
    // The planner reads the matches as evidence through their forEach alone, so a forEach that
    // visits nothing takes the fourth case's evidence away and leaves the alignment as it is.
    let unread = 0;
    const seam = spyOn(alignment, "alignTokens").mockImplementation((...args) => {
      const matches = align(...args);
      matches.forEach = () => {
        unread += 1;
      };
      return matches;
    });
    const read = await readsWith(seam, listSeed(unitText, { last: true }), ROWS[0]);
    expect(read, steps).not.toBe(text);
    expect(unread).toBeGreaterThan(0);
  });
});

describe("the eleventh case: a hard break Bob inserted pairs with Alice's copy of the one he deleted, and a letter he deleted comes back, as at main", () => {
  // Bob deletes the seed's break, so y-prosemirror writes b again at the end of a, before the
  // seed's break and its text in Yjs order, and the break he puts at the end of that text stands
  // before them too. A way of Alice's stale copy into his element puts her copy of the seed's
  // break on his, so nothing shows that she lacks his break: it stays in the alignment and pairs
  // with hers. His delete of the b written again, read before his break, then finds no copy of b
  // in its window, and her b stays, as at main, where his break and his delete are both lost.
  const ROWS: readonly CaseRow[] = [
    [
      "in a<hard break>b Bob deletes the break, puts a break at the end, then deletes b",
      "a\nb",
      bobEdits(1, ["break", 2], 1),
      "a<hardbreak>b",
    ],
  ];
  for (const [steps, unitText, edits, text] of ROWS) {
    for (const authored of [false, true]) {
      const seed = authored ? ", the seed text authored" : "";
      for (const relay of ["sender", "room"] as const) {
        for (const via of VIAS) {
          for (const order of ORDERS) {
            test(`${steps}; Alice, stale, Tabs${seed}, ${order}, through the ${relay} relay, ${via}: ${text}`, async () => {
              const options = authored ? { author: SEED_AUTHOR } : {};
              await withRoom(listSeed(unitText), { ...options, relay }, async (room) => {
                const unitId = await deleteBesideATab(room, edits, unitText, relay, via, order);
                expectHeld(room, unitId, { text });
              });
            });
          }
        }
      }
    }
  }

  test("the control: where the alignment pairs no node of Bob's page with one of Alice's copy, the table's first row reads another text than its own", async () => {
    const [steps, unitText, , text] = ROWS[0];
    const align = alignment.alignTokens;
    // Each of the page's own inline nodes is left unpaired, which takes the eleventh case's
    // pairing of his break with her copy's away.
    let unpaired = 0;
    const seam = spyOn(alignment, "alignTokens").mockImplementation((unit, target, replacer) => {
      const matches = align(unit, target, replacer);
      for (const [at, token] of unit.entries()) {
        if (!token.own || !alignment.isInlineKey(token.key) || matches[at] < 0) continue;
        matches[at] = -1;
        unpaired += 1;
      }
      return matches;
    });
    const read = await readsWith(seam, listSeed(unitText), ROWS[0]);
    expect(read, steps).not.toBe(text);
    expect(unpaired).toBeGreaterThan(0);
  });
});
