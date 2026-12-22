/**
 * The room of real editors the structural carry's suites type in: each page's document and
 * editor, the room's relay of their frames, a reconnect's state answer cut as ygo cuts it, and the
 * typing and the reporter a row gives a page.
 */

import { type Mock, mock } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { getCurrentActor, setCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { AnswerSeries } from "../src/answer-series";
import {
  constructProofEditor,
  type DeliberateDeleteReporter,
  type ProofEditorConstruction,
  type ProofEditorHandle,
} from "../src/lib";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { endOfTask } from "../src/progressive-build";
import { structuralCarryOf } from "../src/structural-carry-plugin";
import { applyInRoom, positionIn } from "./carry-documents";
import { withDomWindow } from "./dom-window";
import { typeText } from "./marks-editor";
import { cutAsYgo } from "./ygo-answer";

/** The origin of every frame the room hands a page, which the page's listener does not send on. */
export const RELAY = "relay";

/** Client ids under which concurrent inserts at one place stand Carol's, Alice's, then Bob's. */
export const CAROL_ALICE_BOB = { alice: 3, bob: 4, carol: 2 } as const;

/** How the room relays a page's frame: as the sender wrote it, or as the room re-encodes it. */
export type Relay = "sender" | "room";

export interface Page {
  readonly name: string;
  doc: Y.Doc;
  view: EditorView;
  construction: ProofEditorConstruction;
  /** The handle, once the build has adopted the document. */
  handle: ProofEditorHandle | undefined;
  bound: Promise<ProofEditorHandle>;
  online: boolean;
  /** The state answer the page's reconnect gets, marked as its connection marks it. */
  series: AnswerSeries;
  /** The socket the page's connection opened last, as its series names it. */
  socket: object;
}

interface PageOptions {
  readonly reporter?: DeliberateDeleteReporter;
  readonly betweenBatches?: (batchesDone: number) => Promise<void>;
}

/**
 * What the room broadcasts to a reconnecting page after its SyncStep1 and before the answer's first
 * part, as ygo can, since it joins the page's socket to the room's broadcasts as it opens: nothing;
 * the updates of the room's last batch that the page missed while offline, which the room applied
 * as the SyncStep1 came, so the answer repeats them; or those updates, then an awareness frame,
 * which the page reads no part of.
 */
export type BeforeTheAnswer =
  | "nothing"
  | "the last batch's updates"
  | "the last batch's updates, then an awareness frame";

/** A reporter for each page, by its writer. */
type Reporters = Partial<Readonly<Record<"alice" | "bob" | "carol", DeliberateDeleteReporter>>>;

export interface RoomOptions {
  readonly relay: Relay;
  readonly undo?: "shared" | "local";
  readonly carol?: boolean;
  readonly bob?: PageOptions;
  /** A reporter for each page whose own options give none. */
  readonly reporters?: Reporters;
  /**
   * The Yjs client id of each page, and 1 for the server: concurrent inserts at one place stand in
   * the order their client ids give, so a generated row reads the same on every run.
   */
  readonly clients?: Readonly<Record<"alice" | "bob" | "carol", number>>;
  /** The actor whose authorship mark the seed's text carries, as a person typed it. */
  readonly author?: string;
  /** What the room broadcasts to a reconnecting page before the answer's first part; nothing unless set. */
  readonly beforeTheAnswer?: BeforeTheAnswer;
  /**
   * Whether the server writes the answer-start marker right before its answer's first part, as
   * Dispatch's will once it pins the marker release; false plays a server without it, whose
   * answer runs in no series.
   */
  readonly marker?: boolean;
  /**
   * Whether a reconnect's socket first drops after the answer's first part: that reconnect gets
   * what the room broadcasts before its answer, and the next one gets nothing before its marker,
   * since the room applied that batch before it encoded the dropped answer and never broadcasts it
   * again; only commits made after the next SyncStep1 could come then, and a generated seed makes
   * none.
   */
  readonly dropsFirst?: boolean;
}

/** How the server's state answer reaches a page that reconnects. */
export type Answer =
  | "as ygo cuts it"
  | "in one frame"
  | "as ygo cuts it, the socket dropping after one"
  | "as ygo cuts it, the socket stalling after one"
  | "as ygo cuts it, its SyncStep2 held back";

export interface Room {
  readonly alice: Page;
  readonly bob: Page;
  readonly carol: Page | undefined;
  readonly pages: readonly Page[];
  readonly server: Y.Doc;
  /** Relays every held frame of each page online and of the server, in the order written. */
  sync(): void;
  /** Relays `page`'s held frames alone, merged into one where `merged` says so. */
  send(page: Page, merged?: boolean): void;
  /** `page`'s socket closes, which ends any answer series it was getting. */
  disconnect(page: Page): void;
  /**
   * `page`'s socket opens: it writes its SyncStep1 and gets the server's state answer, cut as
   * `answer` says (as ygo cuts it unless said), and the server gets what `page` wrote while away.
   * `opening` runs once the socket opened and before the page writes its SyncStep1, as a frame
   * the room broadcasts while the page waits for its token; `before` runs once the page wrote its
   * SyncStep1 and before the answer's first message, as a frame the room queued ahead of the
   * answer; `between` runs before each of the answer's messages but the first, as the page's own
   * work between two of them. The marker goes through the page's guard (`AnswerSeries.marked`).
   * Where the socket drops after the answer's first message, `page` stays offline and the server
   * gets nothing; where it stalls there, the same, but its close comes only where the row hands
   * it (`AnswerSeries.socketClosed`), as where the provider opens the next socket first. Answers
   * the messages it held back.
   */
  reconnect(
    page: Page,
    answer?: Answer,
    between?: () => void,
    before?: () => void,
    opening?: () => void
  ): readonly Uint8Array[];
  /**
   * Hands `page` `update` as the server hands it a live Update, whatever series it gets, or, where
   * `last`, as the SyncStep2 that ends an answer.
   */
  receive(page: Page, update: Uint8Array, last?: boolean): void;
  /** Waits out each page's microtasks and tasks and relays what they wrote, until none writes. */
  settle(): Promise<void>;
  /** `page` reloads: a new document and editor, a new client, synced from the server. */
  reload(page: Page): Promise<void>;
  /**
   * The frame the room is handing a page right now, where it is handing one: of a state answer
   * cut into messages, every message of it so far, as the answer in one frame holds them.
   */
  applying(): Uint8Array | undefined;
}

let headless: Promise<HeadlessProofEditor> | undefined;

/** The room's seed: `initial` read as markdown where it is a string, with `author`'s mark on its text. */
async function seedOf(initial: string | Node, author: string | undefined): Promise<Node> {
  headless ??= createHeadlessProof();
  const doc = typeof initial === "string" ? (await headless).parseMarkdown(initial) : initial;
  if (author === undefined) return doc;
  const authored = doc.type.schema.marks.proofAuthored.create({ by: author });
  return EditorState.create({ doc }).tr.addMark(0, doc.content.size, authored).doc;
}

/** Opens a room whose seed is `initial`: markdown, or a document markdown cannot write. */
export async function withRoom(
  initial: string | Node,
  options: RoomOptions,
  run: (room: Room) => Promise<void> | void
): Promise<void> {
  const server = new Y.Doc();
  if (options.clients !== undefined) server.clientID = 1;
  prosemirrorToYXmlFragment(
    await seedOf(initial, options.author),
    server.getXmlFragment("prosemirror")
  );
  const seed = Y.encodeStateAsUpdate(server);
  const pending: { from: Y.Doc; update: Uint8Array }[] = [];
  const docs: Y.Doc[] = [server];
  const listen = (doc: Y.Doc): void => {
    doc.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== RELAY) pending.push({ from: doc, update });
    });
  };
  listen(server);
  const pages: Page[] = [];
  const online = (doc: Y.Doc): boolean =>
    doc === server || pages.some((page) => page.doc === doc && page.online);
  let applying: Uint8Array | undefined;
  /**
   * Hands `page` an Update frame, or the SyncStep2 that ends an answer where `last`, as the
   * transport does: the join window of the page's socket can take it and apply it once the window
   * ends (`AnswerSeries.takes`), and the series gets the update with it (`AnswerSeries.arriving`).
   */
  const hand = (page: Page, frame: Uint8Array, last = false, shown = frame): void => {
    const apply = (): void => {
      page.series.arriving(last, frame);
      applying = shown;
      try {
        Y.applyUpdate(page.doc, frame, RELAY);
      } finally {
        applying = undefined;
      }
    };
    if (!page.series.takes(page.socket, last, apply)) apply();
  };
  /** Each sync or send of the room is a batch; by page, the frames it missed while offline. */
  let batch = 0;
  const missed = new Map<Y.Doc, { readonly batch: number; readonly frame: Uint8Array }[]>();
  const miss = (from: Y.Doc, frames: readonly Uint8Array[]): void => {
    for (const page of pages) {
      if (page.online || page.doc === from) continue;
      const earlier = missed.get(page.doc) ?? [];
      for (const frame of frames) earlier.push({ batch, frame });
      missed.set(page.doc, earlier);
    }
  };
  const relay = (from: Y.Doc, update: Uint8Array): void => {
    if (options.relay === "sender" || from === server) {
      if (from !== server) Y.applyUpdate(server, update, RELAY);
      for (const page of pages) {
        if (page.online && page.doc !== from) hand(page, update);
      }
      miss(from, [update]);
      return;
    }
    // The room's own encoding of what it applied, as a room re-encodes a frame.
    const written: Uint8Array[] = [];
    applyInRoom(server, update, RELAY, (bytes) => {
      written.push(bytes);
    });
    for (const page of pages) {
      if (!page.online || page.doc === from) continue;
      for (const bytes of written) hand(page, bytes);
    }
    miss(from, written);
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
      const open = async (
        name: string,
        own: PageOptions = {},
        synced?: Uint8Array,
        client?: number
      ) => {
        // As the transport does: the series before the editor's carry reads the document, and
        // what a message of it deleted kept until a later one is read.
        let series: AnswerSeries | undefined;
        const doc = new Y.Doc({ gcFilter: () => series?.mayCollect() ?? true });
        if (client !== undefined) doc.clientID = client;
        docs.push(doc);
        Y.applyUpdate(doc, synced ?? seed, RELAY);
        listen(doc);
        series = new AnswerSeries(doc, RELAY);
        const root = window.document.body.appendChild(window.document.createElement("div"));
        const construction = await constructProofEditor(root as unknown as HTMLElement, {
          access: "edit",
          answerSeries: series,
          betweenBatches: own.betweenBatches,
          deliberateDeleteReporter: own.reporter ?? options.reporters?.[name as keyof Reporters],
          heatMapMode: "hidden",
          onMarkClick: () => {},
          onMarkHover: () => {},
          undo: options.undo,
          user: { color: "#0369a1", name },
          ydoc: doc,
        });
        const page: Page = {
          bound: construction.bind(),
          construction,
          doc,
          handle: undefined,
          name,
          online: true,
          series,
          socket: {},
          view: construction.view,
        };
        void page.bound.then((handle) => {
          page.handle = handle;
        });
        if (own.betweenBatches === undefined) await page.bound;
        return page;
      };
      try {
        const alice = await open("alice", {}, undefined, options.clients?.alice);
        pages.push(alice);
        const carol = options.carol
          ? await open("carol", {}, undefined, options.clients?.carol)
          : undefined;
        if (carol !== undefined) pages.push(carol);
        const bob = await open("bob", options.bob, undefined, options.clients?.bob);
        pages.push(bob);
        const sync = (): void => {
          batch += 1;
          for (let index = 0; index < pending.length; ) {
            const { from, update } = pending[index];
            if (!online(from)) {
              index += 1;
              continue;
            }
            pending.splice(index, 1);
            relay(from, update);
          }
        };
        /** `page` goes offline: the room relays it nothing and keeps what it missed. */
        const goOffline = (page: Page): void => {
          page.online = false;
          missed.set(page.doc, []);
        };
        const room: Room = {
          alice,
          applying: () => applying,
          bob,
          carol,
          disconnect(page) {
            goOffline(page);
            page.series.socketClosed(page.socket);
          },
          pages,
          reconnect(page, answer = "as ygo cuts it", between, before, opening) {
            if (options.dropsFirst === true && answer === "as ygo cuts it") {
              room.reconnect(page, "as ygo cuts it, the socket dropping after one");
              structuralCarryOf(page.view)?.flush();
            }
            page.online = true;
            take(page.doc);
            const state = Y.encodeStateAsUpdate(server, Y.encodeStateVector(page.doc));
            const messages =
              answer === "in one frame" ? [state] : cutAsYgo(server, state, page.doc);
            const handed =
              answer === "as ygo cuts it, its SyncStep2 held back"
                ? messages.length - 1
                : undefined;
            page.socket = {};
            page.series.socketOpened(page.socket);
            opening?.();
            page.series.syncStep1Written(page.socket);
            const offline = missed.get(page.doc) ?? [];
            missed.delete(page.doc);
            const last = offline.at(-1)?.batch;
            const broadcasts = (options.beforeTheAnswer ?? "nothing") !== "nothing";
            if (broadcasts) {
              for (const each of offline) if (each.batch === last) hand(page, each.frame);
            }
            before?.();
            if (options.marker !== false) page.series.marked(page.socket);
            for (const [index, message] of messages.slice(0, handed).entries()) {
              if (index > 0) {
                // Each message comes in a task of its own, after the carry of the one before it
                // has been written.
                structuralCarryOf(page.view)?.flush();
                if (answer === "as ygo cuts it, the socket dropping after one") {
                  room.disconnect(page);
                  return [];
                }
                if (answer === "as ygo cuts it, the socket stalling after one") {
                  goOffline(page);
                  return [];
                }
                between?.();
              }
              hand(
                page,
                message,
                index === messages.length - 1,
                Y.mergeUpdates(messages.slice(0, index + 1))
              );
            }
            relay(page.doc, Y.encodeStateAsUpdate(page.doc, Y.encodeStateVector(server)));
            return messages.slice(handed ?? messages.length);
          },
          receive(page, update, last = false) {
            hand(page, update, last);
          },
          async reload(page) {
            take(page.doc);
            await page.construction.destroy();
            page.series.destroy();
            const fresh = await open(page.name, {}, Y.encodeStateAsUpdate(server));
            Object.assign(page, { ...fresh, name: page.name });
          },
          send(page, merged = false) {
            batch += 1;
            const frames = take(page.doc);
            if (frames.length === 0) return;
            if (merged) relay(page.doc, Y.mergeUpdates(frames));
            else for (const frame of frames) relay(page.doc, frame);
          },
          server,
          async settle() {
            for (let round = 0; round < 40; round += 1) {
              await endOfTask();
              if (!pending.some(({ from }) => online(from))) return;
              sync();
            }
            throw new Error("the room did not settle");
          },
          sync,
        };
        await run(room);
      } finally {
        for (const page of pages) {
          await page.construction.destroy();
          page.series.destroy();
        }
      }
    });
  } finally {
    for (const doc of docs) doc.destroy();
  }
}

/**
 * Hands what `from` wrote that Alice lacks to Alice and the server alone, by hand at the Yjs level,
 * and leaves its frame held for Bob, whom the room's next relay hands it: the order a send path
 * that does not keep commit order can give, such as one process's fan-out that stalls between
 * Alice and Bob, or a browser's relay against a batch the room applied but has not sent.
 */
export function relayPastBob(room: Room, from: Page): void {
  const update = Y.encodeStateAsUpdate(from.doc, Y.encodeStateVector(room.alice.doc));
  Y.applyUpdate(room.server, update, RELAY);
  Y.applyUpdate(room.alice.doc, update, RELAY);
}

export function caretAt(view: EditorView, pos: number): void {
  view.dom.focus();
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
}

/**
 * Types `text` at content `offset` of the unit with `unitId` in `view` as `actor` types it, with
 * `mark`, where given, stored first, so the editor marks the letters as that person's.
 */
export function typesAs(
  view: EditorView,
  unitId: string,
  offset: number,
  text: string,
  actor: string,
  mark?: "strong" | "emphasis"
): void {
  const before = getCurrentActor();
  setCurrentActor(actor);
  try {
    caretAt(view, positionIn(view.state.doc, unitId, offset));
    if (mark !== undefined) {
      view.dispatch(view.state.tr.addStoredMark(view.state.schema.marks[mark].create()));
    }
    typeText(view, text);
  } finally {
    setCurrentActor(before);
  }
}

/** A reporter, and the mocks of its two calls, which record each call. */
export interface SpyReporter {
  readonly enabled: Mock<() => boolean>;
  readonly report: Mock<DeliberateDeleteReporter["report"]>;
  readonly reporter: DeliberateDeleteReporter;
}

/** A reporter whose monitoring is on, or off where `tracking` is false, recording each call. */
export function spyReporter(tracking = true): SpyReporter {
  const enabled = mock(() => tracking);
  const report = mock<DeliberateDeleteReporter["report"]>((..._report) => {});
  return { enabled, report, reporter: { enabled, report } };
}
