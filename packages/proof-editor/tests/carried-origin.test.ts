/**
 * The structural carry reads every remote transaction of its page, and so the recovery updates
 * the pending sync applies under its own origin (`../src/pending-sync.ts`, `admit`): what a page
 * of this tab, whose update the server refused, wrote and the server never took. A connection's
 * first writable admission takes them before the host builds its editor (`../src/transport.ts`
 * calls `onSynced` once the restore has settled), so no carry reads them there; the text they
 * bring stays under the refused connection's client id, which the carry built afterwards does not
 * count as the page's own (the last rows). A page whose editor is built takes them only at a later
 * writable admission, after a read-only one, such as an issue closed and reopened. The first rows
 * are that page: its carry reads the recovery as a frame of another writer, built by a page that
 * had every edit of this page but those the rows name.
 */

import { afterEach, beforeAll, describe, expect, mock, spyOn, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { Window } from "happy-dom";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import type { ItemId } from "../src/item-ranges";
import { constructProofEditor, type ProofEditorConstruction } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless";
import { type Parked, parkedOf, parksMore } from "../src/parked-updates";
import type { PendingEdits, RowWriter } from "../src/pending-edits";
import { type PendingSync, startPendingSync } from "../src/pending-sync";
import { endOfTask } from "../src/progressive-build";
import * as carryPlanner from "../src/structural-carry";
import { structuralCarryOf } from "../src/structural-carry-plugin";
import { carryWork, resetCarryWork } from "../src/structural-carry-types";
import { elementById, positionIn, textblockId, textOf } from "./carry-documents";
import { withDomWindow } from "./dom-window";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { pressKey, typeText } from "./marks-editor";
import {
  artifactId,
  browserDoc,
  changeOf,
  closeStores,
  SERVER,
  storeFor,
  syncStatusFrame,
  syncStep2Frame,
} from "./pending-fixture";

withFakeIndexedDB();

let parse: (markdown: string) => Node;

beforeAll(async () => {
  const proof = await createHeadlessProof();
  parse = (markdown) => proof.parseMarkdown(markdown);
});

afterEach(() => {
  closeStores();
});

const WRITER: RowWriter = {
  document: { issue: "INFRA-2", name: "Notes", slug: "notes-md" },
  login: "ada",
};

const SEED = "- first\n- xyz\n- last\n";
/** The page whose update the server refuses; its recovery is what the other page takes. */
const REFUSED_CLIENT = 3;
const PAGE_CLIENT = 4;

interface Page {
  readonly doc: Y.Doc;
  readonly sync: PendingSync;
  readonly view: EditorView;
  readonly construction: ProofEditorConstruction;
}

/** Takes an admission whose socket has synced and authenticated, as the transport hands it over. */
async function admit(sync: PendingSync, readOnly: boolean): Promise<void> {
  sync.authenticated(readOnly);
  await sync.synced();
}

/**
 * A page of Yjs client `client` over `server`'s document, started as the transport starts one:
 * its pending sync first, admitted writable, then its editor, which the host builds once that
 * admission's restore has settled. Where `closable`, the store's IndexedDB connections close after
 * the admission, so every later write fails and a refusal reads no stored row, as when a browser
 * clears the site's data: the refusal then keeps its recovery in this tab's memory.
 */
async function openPage(
  window: Window,
  artifact: string,
  client: number,
  server: Y.Doc,
  closable: boolean,
  reporter?: { enabled(): boolean; report(...args: unknown[]): void }
): Promise<Page> {
  const doc = browserDoc(client, server);
  const factory = Object.getPrototypeOf(globalThis.indexedDB) as IDBFactory;
  const open = factory.open;
  const connections: IDBDatabase[] = [];
  const opening = closable
    ? spyOn(factory, "open").mockImplementation(function (
        this: IDBFactory,
        ...args: Parameters<IDBFactory["open"]>
      ) {
        const request = open.apply(this, args);
        request.addEventListener("success", () => connections.push(request.result));
        return request;
      })
    : undefined;
  let store: PendingEdits;
  try {
    store = await storeFor(artifact, client, undefined, WRITER);
  } finally {
    opening?.mockRestore();
  }
  const sync = startPendingSync({
    artifactId: artifact,
    doc,
    onChange: () => {},
    remoteOrigin: SERVER,
    send: () => {},
    store: Promise.resolve(store),
    writer: WRITER,
  });
  await admit(sync, false);
  for (const connection of connections) connection.close();
  const root = window.document.body.appendChild(window.document.createElement("div"));
  const construction = await constructProofEditor(root as unknown as HTMLElement, {
    access: "edit",
    deliberateDeleteReporter: reporter,
    heatMapMode: "hidden",
    onMarkClick: () => {},
    onMarkHover: () => {},
    user: { color: "#0369a1", name: `client ${client}` },
    ydoc: doc,
  });
  await construction.bind();
  return { construction, doc, sync, view: construction.view };
}

function caretAt(view: EditorView, pos: number): void {
  view.dom.focus();
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
}

/** Hands `to` what `from` holds that it lacks, as the server relays it. */
function deliver(from: Y.Doc, to: Y.Doc): void {
  Y.applyUpdate(to, Y.encodeStateAsUpdate(from, Y.encodeStateVector(to)), SERVER);
}

/** The item of the character at content `offset` of the textblock with `unitId`. */
function characterId(doc: Y.Doc, unitId: string, offset: number): ItemId {
  let at = 0;
  for (const child of elementById(doc, unitId).toArray()) {
    if (!(child instanceof Y.XmlText)) {
      at += 1;
      continue;
    }
    for (let item = child._start; item !== null; item = item.right) {
      if (item.deleted || !(item.content instanceof Y.ContentString)) continue;
      if (offset < at + item.length)
        return { client: item.id.client, clock: item.id.clock + offset - at };
      at += item.length;
    }
  }
  throw new Error(`the textblock holds no character at ${offset}`);
}

/** How many list items hold the textblock with `unitId`. */
function listDepth(doc: Y.Doc, unitId: string): number {
  let depth = 0;
  for (let type: unknown = elementById(doc, unitId); type instanceof Y.XmlElement; ) {
    if (type.nodeName === "list_item") depth += 1;
    type = type.parent;
  }
  return depth;
}

/**
 * The kinds of edit the refused page makes, in the item the page edited before it. In the last,
 * the refused page first gets a c Carol typed at the item's end that Bob has not got, so the copy
 * holds an update Bob lacks, as a relayed frame built on it would.
 */
type Kind = "typing" | "a delete" | "a Tab" | "a Tab over Carol's c";

interface Reading {
  readonly origins: unknown[];
  readonly plans: unknown[];
  readonly parks: boolean[];
  readonly work: {
    passed: number;
    alignments: number;
    carried: ItemId[][];
    explained: ItemId[];
    withheld: unknown[];
    refused: unknown[];
  };
  readonly reports: unknown[][];
  readonly logged: { before: ItemId[]; after: ItemId[] };
  readonly pendingMoves: number;
  readonly text: string;
  readonly depth: number;
  readonly unseen: ItemId | undefined;
  readonly shown: string;
  /** The Yjs clients Bob's document held before the writable admission that took the recovery. */
  readonly clientsBefore: number[];
  /**
   * For a Tab, whether the refused page's frame of it alone, relayed to Bob before the admission,
   * would leave his document parking what it did not: the relay-race guard's reading of that
   * frame, which the recovery replaces.
   */
  readonly tabFrameParks: boolean | undefined;
}

/** The server's document: `SEED`, written by client 100. */
function seededServer(): Y.Doc {
  const server = new Y.Doc();
  server.clientID = 100;
  prosemirrorToYXmlFragment(parse(SEED), server.getXmlFragment("prosemirror"));
  return server;
}

/**
 * `page` appends a paragraph, then writes its reconnect SyncStep2, which the server refuses from
 * that paragraph on. On a store that cannot be read, the refusal keeps in this tab's memory the
 * recovery of what else that SyncStep2 held.
 */
async function refuseAnUpdate(page: Page, server: Y.Doc): Promise<void> {
  const refusedAt = Y.getState(page.doc.store, page.doc.clientID);
  changeOf(page.doc, (doc) => {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.setAttribute("blockId", "the-refused-paragraph");
    paragraph.insert(0, [new Y.XmlText("refused")]);
    const fragment = doc.getXmlFragment("prosemirror");
    fragment.insert(fragment.length, [paragraph]);
  });
  page.sync.socketOpened();
  page.sync.frameWritten(
    syncStep2Frame(Y.encodeStateAsUpdate(page.doc, Y.encodeStateVector(server)))
  );
  await page.sync.frameReceived(syncStatusFrame(false));
  page.sync.refusalSeen(new Map([[page.doc.clientID, refusedAt]]));
  await page.sync.refused();
}

/**
 * Bob, writable, types q at the end of xyz, puts a hard break after the x and deletes the y: the
 * page's own letter, its own break, and a delete its log holds. The refused page gets all of it,
 * and where `unseen`, Bob then types w, which it never gets. Bob's admission turns read-only. The
 * refused page makes `kind` in the item, then an update the server refuses, on a store that cannot
 * be read, so its recovery stays in this tab's memory. Bob's admission turns writable again and
 * takes it, with his editor built: what his carry and its relay-race guard read of that frame.
 */
async function recoveredOnABuiltPage(kind: Kind, unseen: boolean): Promise<Reading> {
  const server = seededServer();
  const artifact = artifactId();
  const report = mock((..._args: unknown[]) => {});
  const quiet = spyOn(console, "error").mockImplementation(() => {});
  try {
    return await withDomWindow(async (window) => {
      const refused = await openPage(window, artifact, REFUSED_CLIENT, server, true);
      const bob = await openPage(window, artifact, PAGE_CLIENT, server, false, {
        enabled: () => true,
        report,
      });
      try {
        const unitId = textblockId(bob.view.state.doc, "xyz");
        caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
        typeText(bob.view, "q");
        const breakAt = positionIn(bob.view.state.doc, unitId, 1);
        const hardbreak = bob.view.state.schema.nodes.hardbreak.create();
        bob.view.dispatch(bob.view.state.tr.insert(breakAt, hardbreak));
        const y = positionIn(bob.view.state.doc, unitId, 2);
        bob.view.dispatch(bob.view.state.tr.delete(y, y + 1));
        expect(textOf(elementById(bob.doc, unitId))).toBe("x<hardbreak>zq");
        deliver(bob.doc, refused.doc);
        let w: ItemId | undefined;
        let tabFrameParks: boolean | undefined;
        if (unseen) {
          caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
          typeText(bob.view, "w");
          w = characterId(bob.doc, unitId, 4);
        }
        await admit(bob.sync, true);

        const { view } = refused;
        if (kind === "typing") {
          caretAt(view, positionIn(view.state.doc, unitId));
          typeText(view, "a");
        } else if (kind === "a delete") {
          const q = positionIn(view.state.doc, unitId, 3);
          view.dispatch(view.state.tr.delete(q, q + 1));
        } else {
          if (kind === "a Tab over Carol's c") {
            const carol = new Y.Doc();
            carol.clientID = 2;
            deliver(refused.doc, carol);
            const text = elementById(carol, unitId).toArray().at(-1);
            if (!(text instanceof Y.XmlText)) throw new Error("the item ends in a text");
            text.insert(text.length, "c");
            deliver(carol, refused.doc);
            carol.destroy();
          }
          const frames: Uint8Array[] = [];
          const keep = (update: Uint8Array, origin: unknown) => {
            if (origin !== SERVER) frames.push(update);
          };
          refused.doc.on("update", keep);
          caretAt(view, positionIn(view.state.doc, unitId));
          expect(pressKey(view, "Tab").defaultPrevented).toBe(true);
          refused.doc.off("update", keep);
          const scratch = new Y.Doc();
          Y.applyUpdate(scratch, Y.encodeStateAsUpdate(bob.doc));
          const parked = parkedOf(scratch);
          for (const frame of frames) Y.applyUpdate(scratch, frame);
          tabFrameParks = parksMore(parked, scratch);
          scratch.destroy();
        }
        await refuseAnUpdate(refused, server);

        const carry = structuralCarryOf(bob.view);
        if (carry === undefined) throw new Error("the editor installed no structural carry");
        const loggedIds = () => carry.log.characters(unitId).map(({ id }) => id);
        const before = loggedIds();
        const clientsBefore = [...Y.decodeStateVector(Y.encodeStateVector(bob.doc)).keys()].sort(
          (left, right) => left - right
        );
        const parkedBefore = new Map<Y.Transaction, Parked>();
        const origins: unknown[] = [];
        const parks: boolean[] = [];
        const onBefore = (transaction: Y.Transaction) => {
          if (!transaction.local) parkedBefore.set(transaction, parkedOf(bob.doc));
        };
        const onAfter = (transaction: Y.Transaction) => {
          const parked = parkedBefore.get(transaction);
          if (parked === undefined) return;
          origins.push(transaction.origin);
          parks.push(parksMore(parked, bob.doc));
        };
        resetCarryWork();
        const planned = spyOn(carryPlanner, "planCarry");
        bob.doc.on("beforeTransaction", onBefore);
        bob.doc.on("afterTransaction", onAfter);
        let plans: unknown[];
        try {
          await admit(bob.sync, false);
          plans = planned.mock.results.map(({ value }) => value);
        } finally {
          bob.doc.off("beforeTransaction", onBefore);
          bob.doc.off("afterTransaction", onAfter);
          planned.mockRestore();
        }
        for (let round = 0; round < 3; round += 1) await endOfTask();
        return {
          clientsBefore,
          depth: listDepth(bob.doc, unitId),
          logged: { after: loggedIds(), before },
          origins,
          parks,
          pendingMoves: carry.pendingMoves.size,
          plans,
          reports: report.mock.calls,
          shown: bob.doc.getXmlFragment("prosemirror").toString(),
          text: textOf(elementById(bob.doc, unitId)),
          tabFrameParks,
          unseen: w,
          work: {
            alignments: carryWork.alignments,
            carried: carryWork.carried ?? [],
            explained: carryWork.explained ?? [],
            passed: carryWork.passed,
            refused: carryWork.refused ?? [],
            withheld: carryWork.withheld ?? [],
          },
        };
      } finally {
        refused.sync.destroy();
        bob.sync.destroy();
        await refused.construction.destroy();
        await bob.construction.destroy();
      }
    });
  } finally {
    quiet.mockRestore();
    server.destroy();
  }
}

/** The origin's name: the pending sync's origins are symbols it keeps to itself. */
function originName(origin: unknown): unknown {
  return typeof origin === "symbol" ? origin.description : origin;
}

describe("a recovery update the pending sync applies under its own origin, on a page whose editor is built, plans no carry where the refused page had every edit of the page's", () => {
  const ROWS: readonly (readonly [Kind, string, number, number, number])[] = [
    // [kind, the item's text after, its depth, planCarry runs past its fast path, alignments]
    ["typing", "x<hardbreak>zqa", 1, 0, 0],
    ["a delete", "x<hardbreak>z", 1, 1, 0],
    ["a Tab", "x<hardbreak>zq", 2, 1, 1],
    ["a Tab over Carol's c", "x<hardbreak>zqc", 2, 1, 1],
  ];
  for (const [kind, text, depth, passed, alignments] of ROWS) {
    test(`in xyz Bob types q, puts a break after x and deletes y, and the refused page gets it all; it makes ${kind} in the item, then an update the server refuses; Bob's admission, read-only meanwhile, turns writable and takes the recovery: no plan, no placement, no report, no new log entry, nothing parked, ${text}`, async () => {
      const reading = await recoveredOnABuiltPage(kind, false);
      const [y] = reading.logged.before;

      expect(reading.origins.map(originName)).toEqual(["recovery kept in memory"]);
      expect(reading.plans).toEqual([undefined]);
      // A Tab's copy is aligned, so the logged y is weighed: no letter of the copy stands in its
      // window, and the count rule places nothing.
      expect(reading.work).toEqual({
        alignments,
        carried: [],
        explained: [],
        passed,
        refused: alignments > 0 ? [{ id: y, rule: "count" }] : [],
        withheld: [],
      });
      expect(reading.reports).toEqual([]);
      expect(reading.parks).toEqual([false]);
      // Bob holds no update of the refused page's, nor Carol's c, which its copy holds.
      expect(reading.clientsBefore).toEqual([PAGE_CLIENT, 100]);
      // The Tab's frame alone deletes Carol's c, a clock Bob lacks, and would park; the recovery
      // holds every struct its delete set names.
      expect(reading.tabFrameParks).toBe(
        alignments === 0 ? undefined : kind === "a Tab over Carol's c"
      );
      expect(reading.logged.before).toHaveLength(1);
      expect(reading.logged.after).toEqual(reading.logged.before);
      expect(reading.pendingMoves).toBe(0);
      expect(reading.text).toBe(text);
      expect(reading.depth).toBe(depth);
      expect(reading.shown).not.toContain("refused");
    });
  }

  // The control: the same Tab, with a w Bob typed after the refused page's last update from him.
  // The copy lacks it, so the carry plans, and the rows' assertions fail on it: the plan carries w
  // into the copy, as for any other writer's copy that lacks a letter of the page's.
  test("the control: as the Tab row, with a w Bob types at the end that the refused page never gets: the carry plans w into the copy, and the item reads x<hardbreak>zqw", async () => {
    const reading = await recoveredOnABuiltPage("a Tab", true);
    const { unseen } = reading;
    if (unseen === undefined) throw new Error("Bob typed no letter the refused page never got");

    expect(reading.origins.map(originName)).toEqual(["recovery kept in memory"]);
    expect(reading.plans).toHaveLength(1);
    expect(reading.plans[0]).toBeDefined();
    expect(reading.work).toEqual({
      alignments: 1,
      carried: [[unseen]],
      explained: [],
      passed: 1,
      refused: [{ id: reading.logged.before[0], rule: "count" }],
      withheld: [],
    });
    expect(reading.reports).toEqual([]);
    expect(reading.parks).toEqual([false]);
    expect(reading.logged.after).toEqual(reading.logged.before);
    expect(reading.text).toBe("x<hardbreak>zqw");
    expect(reading.depth).toBe(2);
  });
});

/** The page's new connection after the refusal, and the writer whose stale Tab reaches it. */
const NEW_CLIENT = 5;
const ALICE_CLIENT = 2;

interface StaleTabReading {
  /** The page's client id, and the ids its carry counts as the page's own. */
  readonly pageClient: number;
  readonly ownClients: number[];
  /** How many times a carry read a transaction while the new connection was admitted. */
  readonly carryReadsAtAdmission: number;
  /** The k at the item's end, by its item. */
  readonly k: ItemId;
  readonly before: string;
  readonly after: string;
  readonly depth: number;
  readonly carried: ItemId[][];
}

/**
 * Alice opens the document and holds xyz. The refused page types k at the item's end where
 * `recovered`, then an update the server refuses, on a store that cannot be read; the host tears
 * its connection down. The page's new connection, a new document of a new client id, is admitted
 * writable: it takes the recovery, which holds k under the refused page's client id, before its
 * editor and carry are built. Where not `recovered`, the page types k there itself, under its
 * current client id. Alice, who never got k, Tabs the item, and her frame reaches the page.
 */
async function staleTabAfterRefusal(recovered: boolean): Promise<StaleTabReading> {
  const server = seededServer();
  const artifact = artifactId();
  const quiet = spyOn(console, "error").mockImplementation(() => {});
  try {
    return await withDomWindow(async (window) => {
      // Her rows go to a store of their own, so the page's admission restores none of them.
      const alice = await openPage(window, artifactId(), ALICE_CLIENT, server, false);
      const pages = [alice];
      try {
        const unitId = textblockId(alice.view.state.doc, "xyz");
        const refused = await openPage(window, artifact, REFUSED_CLIENT, server, true);
        if (recovered) {
          caretAt(refused.view, positionIn(refused.view.state.doc, unitId));
          typeText(refused.view, "k");
        }
        await refuseAnUpdate(refused, server);
        refused.sync.destroy();
        await refused.construction.destroy();
        refused.doc.destroy();

        resetCarryWork();
        const read = spyOn(carryPlanner, "planCarry");
        let page: Page;
        let carryReadsAtAdmission: number;
        try {
          page = await openPage(window, artifact, NEW_CLIENT, server, false);
          carryReadsAtAdmission = read.mock.calls.length;
        } finally {
          read.mockRestore();
        }
        pages.push(page);
        if (!recovered) {
          caretAt(page.view, positionIn(page.view.state.doc, unitId));
          typeText(page.view, "k");
        }
        const k = characterId(page.doc, unitId, 3);
        const before = textOf(elementById(page.doc, unitId));

        caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
        deliver(alice.doc, page.doc);
        for (let round = 0; round < 3; round += 1) await endOfTask();
        const carry = structuralCarryOf(page.view);
        if (carry === undefined) throw new Error("the editor installed no structural carry");
        return {
          after: textOf(elementById(page.doc, unitId)),
          before,
          carried: carryWork.carried ?? [],
          carryReadsAtAdmission,
          depth: listDepth(page.doc, unitId),
          k,
          ownClients: [...carry.ownClients],
          pageClient: page.doc.clientID,
        };
      } finally {
        for (const page of pages) {
          page.sync.destroy();
          await page.construction.destroy();
          page.doc.destroy();
        }
      }
    });
  } finally {
    quiet.mockRestore();
    server.destroy();
  }
}

describe("text a page recovered after a refusal stays under the refused connection's client id, which the carry built after the recovery does not count as the page's own", () => {
  test("the page types k at the end of xyz, then an update the server refuses, which tears its connection down; its new connection, of a new client id, takes the recovery before its editor and carry are built; Alice, who never got k, Tabs the item: k is lost, as at main", async () => {
    const reading = await staleTabAfterRefusal(true);

    expect(reading.after).toBe("xyz");
    expect(reading.carried).toEqual([]);
    expect(reading.depth).toBe(2);
    expect(reading.before).toBe("xyzk");
    expect(reading.k.client).toBe(REFUSED_CLIENT);
    expect(reading.pageClient).toBe(NEW_CLIENT);
    expect(reading.ownClients).toEqual([NEW_CLIENT]);
    expect(reading.carryReadsAtAdmission).toBe(0);
  });

  test("the control: the page's new connection types k at the end of xyz under its current client id, and Alice, who never got k, Tabs the item: k is carried into her copy", async () => {
    const reading = await staleTabAfterRefusal(false);

    expect(reading.after).toBe("xyzk");
    expect(reading.carried).toEqual([[reading.k]]);
    expect(reading.depth).toBe(2);
    expect(reading.before).toBe("xyzk");
    expect(reading.k.client).toBe(NEW_CLIENT);
    expect(reading.pageClient).toBe(NEW_CLIENT);
    expect(reading.ownClients).toEqual([NEW_CLIENT]);
  });
});
