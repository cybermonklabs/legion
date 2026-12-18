// What the host of an editor built in batches has of the build beside the blocks it places
// (`src/progressive-build.ts`): its own node views, which every batch builds with; the thread,
// which each batch hands back to its page; the hold it may put between two batches in that
// hand-back's place; and the focus of a reader in the editor as the build changes its plugins.
// The rows about the blocks themselves are `progressive-build.test.ts`'s.
import { describe, expect, spyOn, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import type { Window as HappyWindow } from "happy-dom";
import { prosemirrorToYXmlFragment, yCursorPluginKey, ySyncPluginKey } from "y-prosemirror";
import { Awareness, applyAwarenessUpdate, encodeAwarenessUpdate } from "y-protocols/awareness";
import * as Y from "yjs";

import {
  type CreateProofEditorOptions,
  createProofEditor,
  type ProofEditorHandle,
} from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { withDomWindow } from "./dom-window";
import { createHeldClock } from "./held-clock";
import {
  type Batch,
  BLOCKS,
  blocksBuilt,
  everyBlockText,
  paragraphs,
} from "./progressive-build-fixture";

// A host's node views have to be on the view before the build, not after it: `view.setProps`
// with a new `nodeViews` map re-runs ProseMirror's view update over the whole document, which
// destroys every node view the batches made and creates the host's in its place. For Dispatch's
// typed blocks over the 406,319-character document that was one task of 1,218 ms on a phone at
// 4x CPU throttling, longer than any batch of the build it followed.
describe("the host's own node views", () => {
  test("are installed before the first batch, and built a batch at a time with it", async () => {
    const { parseMarkdown } = await createHeadlessProof({});
    const ydoc = new Y.Doc();
    prosemirrorToYXmlFragment(
      parseMarkdown(paragraphs(BLOCKS)),
      ydoc.getXmlFragment("prosemirror")
    );
    await withDomWindow(async (window) => {
      const root = window.document.body.appendChild(
        window.document.createElement("div")
      ) as unknown as HTMLElement;
      /** How many blocks the fragment had put in the editor when the host was called. */
      let whenCalled = -1;
      let created = 0;
      // How many of the host's node views existed at each look, one look per task, which is
      // what says they were created across the batches rather than in one task after them. A
      // real `setTimeout(0)` chain, as `watchTheBuild` in `progressive-build.test.ts` is and for
      // the same reason: what it watches for is the build's own yield between batches, which a
      // fake clock would drive rather than observe.
      const seen: number[] = [];
      let watching = true;
      const look = () => {
        if (!watching) return;
        seen.push(created);
        setTimeout(look, 0);
      };
      setTimeout(look, 0);
      const handle = await createProofEditor(root, {
        beforeBuild: (view) => {
          whenCalled = blocksBuilt(root);
          view.setProps({
            nodeViews: {
              ...view.props.nodeViews,
              paragraph: () => {
                created += 1;
                const dom = window.document.createElement("p") as unknown as HTMLElement;
                return { contentDOM: dom, dom };
              },
            },
          });
        },
        heatMapMode: "hidden",
        onMarkClick: () => {},
        onMarkHover: () => {},
        user: { color: "#0369a1", name: "alice" },
        ydoc,
      });
      watching = false;
      const { view } = handle;
      try {
        // Called over the empty document Milkdown created, before a block of the fragment was
        // in it: a node view installed here is the one each batch builds with.
        expect(whenCalled).toBe(0);
        expect(view.state.doc.childCount).toBe(BLOCKS);
        expect(created).toBeGreaterThanOrEqual(BLOCKS);
        expect(
          seen.filter((count) => count > 0 && count < BLOCKS).length,
          "every one of the host's node views was created in one task: a host that installs " +
            "them after the build pays for the whole document a second time"
        ).toBeGreaterThan(0);
      } finally {
        await handle.destroy();
      }
    });
  });
});

/** Runs `act` with `value` standing in for `target`'s own `key`, and puts back whatever was
 *  there. `undefined` runs it with no `key` on `target` at all. */
async function withStandIn<T>(
  target: object,
  key: string,
  value: unknown,
  act: () => Promise<T>
): Promise<T> {
  const had = Object.getOwnPropertyDescriptor(target, key);
  if (value === undefined) {
    Reflect.deleteProperty(target, key);
  } else {
    Object.defineProperty(target, key, { configurable: true, value, writable: true });
  }
  try {
    return await act();
  } finally {
    Reflect.deleteProperty(target, key);
    if (had !== undefined) Object.defineProperty(target, key, had);
  }
}

/** A real 0 ms timer, not a fake clock: what these rows read is the order the browsing
 *  context's own queue serves two tasks in, which a fake clock would drive rather than
 *  observe. Neither waits for anything. */
function thePageSetsATimer(order: string[]): void {
  setTimeout(() => order.push("the page's own timer"), 0);
}

/** Waits out twenty of the page's tasks, one `endOfTask` each, or fewer where `until` holds
 *  before them. */
async function twentyTasks(until: () => boolean = () => false): Promise<void> {
  for (let task = 0; task < 20 && !until(); task += 1) await endOfTask();
}

// How the thread goes back between batches is the whole of whether anything else on the page
// runs while a build lasts. The build hands it back with a 0 ms timer (`endOfTask`). The
// browser serves a `scheduler.yield()` continuation ahead of every posted task: with it, for as
// long as a build lasted - about 35 s over one screenful of the 406,319-character document and
// minutes over a whole drawn one - no socket message, no fetch callback and no timer ran. With
// `scheduler.postTask()` at its default priority the socket message was served in 7 ms and a
// timer waited 19,945 ms, because Chromium runs a web-scheduling task of that priority ahead of
// a timer.
describe("the thread a batch hands back", () => {
  test("is handed back behind a task the page is already waiting on", async () => {
    const order: string[] = [];

    await withStandIn(globalThis, "scheduler", undefined, async () => {
      thePageSetsATimer(order);
      await endOfTask();
      order.push("the build's next batch");
    });

    expect(order).toEqual(["the page's own timer", "the build's next batch"]);
  });

  test("is a timer even where the browsing context has a scheduler of its own", async () => {
    const order: string[] = [];
    const taken: string[] = [];
    const scheduler = {
      postTask: (work: () => void) => {
        taken.push("postTask");
        work();
        return Promise.resolve();
      },
      yield: () => {
        taken.push("yield");
        return Promise.resolve();
      },
    };

    await withStandIn(globalThis, "scheduler", scheduler, async () => {
      thePageSetsATimer(order);
      await endOfTask();
      order.push("the build's next batch");
    });

    expect(taken).toEqual([]);
    expect(order).toEqual(["the page's own timer", "the build's next batch"]);
  });
});

/** `paragraphs(BLOCKS)` as one Yjs update, so that two builds can each take a Y.Doc of their
 *  own holding the very same blocks: a parse gives every block an id of its own at random. */
async function theDocumentAsAnUpdate(): Promise<Uint8Array> {
  const { parseMarkdown } = await createHeadlessProof({});
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(paragraphs(BLOCKS)), ydoc.getXmlFragment("prosemirror"));
  return Y.encodeStateAsUpdate(ydoc);
}

/** The ids of the blocks the editor's root holds, in document order. */
function idsBuilt(root: HTMLElement): string[] {
  return Array.from(
    root.querySelectorAll("[data-block-id]"),
    (block) => block.getAttribute("data-block-id") ?? ""
  );
}

/** A build `startTheBuild` has started and not waited for. */
interface Started {
  /** The ids each call of `onBatch` was handed, one entry per call. */
  readonly asked: (readonly string[])[];
  /** Each batch once its blocks were in the editor. */
  readonly batches: Batch[];
  /** The handle the build ends in. */
  readonly building: Promise<ProofEditorHandle>;
  readonly root: HTMLElement;
  /** Both halves of every `onBatch` call, and after the second half the page's own 0 ms timer,
   *  set in that batch's task (`thePageSetsATimer`): where that timer falls among the batches
   *  is where the build handed the thread back. */
  readonly seen: string[];
}

/** Starts the editor's build in `window` over a Y.Doc holding `update`, with `hold` among its
 *  options, and answers without waiting for the build to end. `awarenessOf`, where given, makes
 *  the awareness the editor draws its peer cursors from, over that Y.Doc. */
function startTheBuild(
  window: HappyWindow,
  update: Uint8Array,
  hold: Pick<CreateProofEditorOptions, "beforeBuild" | "betweenBatches">,
  awarenessOf?: (ydoc: Y.Doc) => Awareness
): Started {
  const ydoc = new Y.Doc();
  Y.applyUpdate(ydoc, update);
  const root = window.document.body.appendChild(
    window.document.createElement("div")
  ) as unknown as HTMLElement;
  const asked: (readonly string[])[] = [];
  const batches: Batch[] = [];
  const seen: string[] = [];
  const building = createProofEditor(root, {
    ...hold,
    awareness: awarenessOf?.(ydoc),
    heatMapMode: "hidden",
    onBatch: (ids) => {
      const before = blocksBuilt(root);
      asked.push(ids);
      seen.push(`building ${ids.join(" ")} over ${before} blocks`);
      return () => {
        const after = blocksBuilt(root);
        batches.push({ after, before, ids });
        seen.push(`built: ${after} blocks`);
        thePageSetsATimer(seen);
      };
    },
    onMarkClick: () => {},
    onMarkHover: () => {},
    user: { color: "#0369a1", name: "alice" },
    ydoc,
  });
  return { asked, batches, building, root, seen };
}

// A host may hold the build between two batches (`betweenBatches`), to put a write between two
// batches it names rather than wherever the machine's speed leaves it. A host that passes no
// hold leaves the build handing the thread back between batches with `endOfTask`.
describe("a hold between two batches", () => {
  test("is the build's own hand-back where the host passes none", async () => {
    const update = await theDocumentAsAnUpdate();
    /** What one build of the document showed, with `hold` among its options. `performance.now()`
     *  stands still through it, so every batch costs nothing by the build's own measure, each is
     *  sized off the batch before it alone, and two builds of one document take the same
     *  batches, which a clock that moves with the machine's load does not promise. */
    const seenWith = (hold: Pick<CreateProofEditorOptions, "betweenBatches">) =>
      withDomWindow((window) =>
        withStandIn(
          performance,
          "now",
          () => 0,
          async () => {
            const { batches, building, seen } = startTheBuild(window, update, hold);
            const handle = await building;
            await handle.destroy();
            return { batches: batches.length, seen };
          }
        )
      );

    const withNone = await seenWith({});
    const withEndOfTask = await seenWith({ betweenBatches: endOfTask });

    expect(withNone.batches).toBeGreaterThan(1);
    expect(withNone.seen).toEqual(withEndOfTask.seen);
  });

  test("holds the build at the batch it holds at, and the build ends once it lets go", async () => {
    const update = await theDocumentAsAnUpdate();
    await withDomWindow(async (window) => {
      /** Never the last batch: the first takes eight of the document's blocks and the second
       *  at most four times as many, which leaves blocks for a third. */
      const heldAt = 2;
      const told: number[] = [];
      const holding = Promise.withResolvers<"held">();
      const letGo = Promise.withResolvers<void>();
      const { asked, batches, building, root } = startTheBuild(window, update, {
        betweenBatches: (batchesDone) => {
          told.push(batchesDone);
          if (batchesDone !== heldAt) return endOfTask();
          holding.resolve("held");
          return letGo.promise;
        },
      });

      const first = await Promise.race([holding.promise, building.then(() => "ended" as const)]);
      expect(first, "the build ended without ever stopping at the hold").toBe("held");
      // Held: the editor holds the blocks of the batches done, and not one block more.
      const done = batches.flatMap((batch) => batch.ids);
      expect(told).toEqual(Array.from({ length: heldAt }, (_, index) => index + 1));
      expect(asked.length).toBe(heldAt);
      expect(batches.length).toBe(heldAt);
      expect(done.length).toBeLessThan(BLOCKS);
      expect(idsBuilt(root)).toEqual(done);
      // Twenty tasks, in any one of which a build nothing held would have placed its next batch.
      await twentyTasks();
      expect(asked.length, "the build placed a batch while it was held").toBe(heldAt);
      expect(idsBuilt(root)).toEqual(done);

      letGo.resolve();
      const handle = await building;
      try {
        expect(blocksBuilt(root)).toBe(BLOCKS);
        expect(idsBuilt(root)).toEqual(asked.flat());
        expect(batches.length).toBeGreaterThan(heldAt);
        // Told after every batch but the last, the count of batches placed each time.
        expect(told).toEqual(Array.from({ length: batches.length - 1 }, (_, index) => index + 1));
      } finally {
        await handle.destroy();
      }
    });
  });
  test("tears the editor down when betweenBatches rejects", async () => {
    const update = await theDocumentAsAnUpdate();
    await withDomWindow(async (window) => {
      let view: EditorView | undefined;
      const failure = new Error("hold rejected after the first batch");
      const { building, root } = startTheBuild(window, update, {
        beforeBuild: (built) => {
          view = built;
        },
        betweenBatches: () => Promise.reject(failure),
      });

      await expect(building).rejects.toBe(failure);
      expect(view).toBeDefined();
      expect(view?.isDestroyed).toBe(true);
      expect(root.style.display).toBe("");
      expect(root.dataset.writePath).toBeUndefined();
      // Let the editor's async teardown settle while happy-dom's window is still open.
      await endOfTask();
    });
  });
});

// A change of the editor's plugin set - the binding's adoption, then its peer cursors - makes
// every plugin's view again. Milkdown's own container plugin takes the editable out of its box
// as its view goes and wraps it in a new box as the next one comes: the editable leaves the
// page, the browser blurs it, and a key the reader presses as the peer cursors go in is lost.
// `src/view-container.ts` keeps the editable in one box of its own in that plugin's place.
describe("a reader in the editor as its plugins change", () => {
  test("keeps the focus, in the one box the editable stands in until the editor goes", async () => {
    const update = await theDocumentAsAnUpdate();
    await withDomWindow(async (window) => {
      let awareness: Awareness | undefined;
      const built = Promise.withResolvers<EditorView>();
      const firstBatch = Promise.withResolvers<"landed">();
      const { building, root } = startTheBuild(
        window,
        update,
        {
          beforeBuild: (view) => built.resolve(view),
          betweenBatches: (batchesDone) => {
            if (batchesDone === 1) firstBatch.resolve("landed");
            return endOfTask();
          },
        },
        (ydoc) => {
          awareness = new Awareness(ydoc);
          return awareness;
        }
      );
      const view = await built.promise;
      const first = await Promise.race([firstBatch.promise, building.then(() => "ended" as const)]);
      expect(first, "the build ended without a second batch").toBe("landed");

      // The reader clicks into the first batch's blocks, in that batch's task: the binding's
      // adoption and the peer cursors are still to come.
      view.focus();
      expect(root.ownerDocument.activeElement === view.dom, "the reader's focus went in").toBe(
        true
      );
      const box = view.dom.parentElement;
      expect(box?.classList.contains("milkdown"), "the editable stands in no box").toBe(true);
      /** Where the focus went at each `focusout` of the editable from here. */
      const focusouts: (EventTarget | null)[] = [];
      view.dom.addEventListener("focusout", (event) => focusouts.push(event.relatedTarget));

      const handle = await building;
      try {
        expect(
          view.state.plugins.some((plugin) => plugin.spec.key === yCursorPluginKey),
          "the peer cursors never went in"
        ).toBe(true);
        expect(focusouts, "the editable lost the focus as the editor changed its plugins").toEqual(
          []
        );
        expect(
          root.ownerDocument.activeElement === view.dom,
          "the focus is no longer in the editable"
        ).toBe(true);
        expect(
          view.dom.parentElement === box,
          "the editable was taken out of its box and put in another"
        ).toBe(true);
        expect(root.querySelectorAll(".milkdown").length).toBe(1);
      } finally {
        await handle.destroy();
        awareness?.destroy();
      }
      expect(
        root.querySelectorAll(".milkdown").length,
        "the editable's box outlived the editor"
      ).toBe(0);
    });
  });

  // A key the browser moves the caret with - End, Home, an arrow - moves the page's selection in
  // its own task, and the browser reports that move with a `selectionchange` a task later, which
  // is when ProseMirror reads it (`prosemirror-view`'s `DOMObserver`). A batch that lands in
  // between is a transaction of the editor's, whose redraw writes the editor's own selection to
  // the page (`selectionToDOM`, from `EditorView.updateState`): the selection from before the
  // key, so the key's move is lost. Measured in Chromium on Dispatch's document page, during a
  // 4,000-block build at 8x CPU throttling: of 36 moves made as End makes them, a batch landed
  // before the browser's report for 16, and 14 of those 16 moves were lost; none of the 20 moves
  // with no batch in between was. On the issue page, End pressed in a row's editor as its long
  // spec built was lost in 2 runs of 11, and the words typed next were stored at the start of the
  // statement.
  test("keeps a caret move the browser has not yet reported when the next batch lands", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let builtAtKey = 0;
      let end = -1;
      // The act comes after ProseMirror's focus timer (`theReaderClicksIn` waits it out), so
      // that only the batch stands between the reader's move and the browser's report of it.
      // The focus timer is "keeps a caret move made right after a focus when a batch is due at
      // once"'s subject.
      const reader = await theReaderActsIn(
        window,
        update,
        "as the next batch lands",
        ({ root, text }) => {
          builtAtKey = blocksBuilt(root);
          reports.holdBack();
          end = theReaderPressesEnd(text);
        }
      );
      // The next batch lands, in the microtask after the hold lets go, with the move still
      // unreported.
      await endOfTask();
      expect(blocksBuilt(reader.root), "no batch landed after the reader's key").toBeGreaterThan(
        builtAtKey
      );
      // The browser's report arrives.
      reports.letThrough();

      const handle = await reader.building;
      try {
        expect(
          reader.view.dom.ownerDocument.getSelection()?.focusOffset,
          "a batch put the caret back where it stood before the reader's key"
        ).toBe(end);
        expect(
          reader.view.state.selection.head,
          "the editor holds the caret before the reader's key"
        ).toBe(1 + end);
      } finally {
        await handle.destroy();
      }
    });
  });
});

/** Where the reader clicks in the first block, `Paragraph 0 of the ledger.`: after its first
 *  word, which is where a row's character or composition goes in. */
const CLICKED_AT = "Paragraph".length;

/** The text an input method puts together in a row's composition. */
const COMPOSED = "日本";

/** The id of the block another person appends in the adoption's own task. */
const APPENDED = "appended-before-the-adoption";

/** What another person writes at the start of the first block, the reader's, in a row's act. */
const THEIRS = "Aardvark. ";

/** The moment, right before one write of the build's own, at which a row has the reader act. */
type Moment =
  /** Right as the hold after the first batch lets go: the next batch, which the hold's promise
   *  resumes in a microtask queued before anything the act queues, lands before ProseMirror's
   *  `MutationObserver` delivers a change the act made to the DOM. */
  | "as the next batch lands"
  /** In a task of the page's own between the last batch and the build's own task for the
   *  adoption: a 0 ms timer set behind the build's hand-back after each batch, of which the one
   *  set before the last batch runs after it. */
  | "in a task before the adoption"
  /** In the adoption's own task, right before it. In the task above, another person appends a
   *  block, which the adoption's task draws as a batch of its own before it adopts (the last
   *  loop of `buildTheDocumentInBatches`), and the act runs as that batch has landed, from what
   *  `onBatch` answered for it. */
  | "in the adoption's own task"
  /** In the peer cursors' own task, right before their install: as `bind` sets the reader's
   *  user on the awareness the cursors read, which another person's caret is in. */
  | "in the cursors' own task";

/** A build a row's reader acts in, and what the row reads it by. */
interface Reader {
  /** Settles once the reader has acted. */
  readonly acted: Promise<void>;
  /** The awareness the peer cursors read, for a build that has them. */
  readonly awareness: Awareness | undefined;
  /** The Yjs document's blocks as the build began, each the Yjs type it is. */
  readonly blocks: readonly (Y.XmlElement | Y.XmlText | Y.XmlHook)[];
  readonly building: Promise<ProofEditorHandle>;
  readonly fragment: Y.XmlFragment;
  readonly root: HTMLElement;
  /** The first block's text on the page, where the reader clicked. */
  readonly text: Text;
  readonly view: EditorView;
  /** What `text` held when the reader clicked. */
  readonly words: string;
  /** The Y.Doc the build is over, which another person's change goes into. */
  readonly ydoc: Y.Doc;
}

/** What a row's act is handed: the editor, the Y.Doc it is built over, and the text the reader
 *  clicked into. */
type Clicked = Pick<Reader, "root" | "text" | "view" | "ydoc">;

/** A build `startTheHeldBuild` has started and holds after its first batch. */
interface HeldBuild {
  /** The handle the build ends in. */
  readonly building: Promise<ProofEditorHandle>;
  /** Lets the hold go. */
  readonly letGo: () => void;
  readonly root: HTMLElement;
  readonly view: EditorView;
}

/** What `startTheHeldBuild` starts a build with beside its Y.Doc. */
interface HeldBuildOptions {
  /** The awareness the editor draws its peer cursors from, for a build that has them. */
  readonly awareness?: Awareness;
  /** Run with the editor's root after each batch from the second to the one before the last,
   *  right after the build has set its hand-back's timer (`endOfTask`): a 0 ms timer set here
   *  runs after the task the next batch lands in. */
  readonly behindEachHandBack?: (root: HTMLElement) => void;
  readonly onBatch: CreateProofEditorOptions["onBatch"];
  /** What the hold resumes the build on, made of `released`, the promise that `letGo` settles:
   *  that promise itself, or a task after it. */
  readonly resumesOn: (released: Promise<void>) => Promise<void>;
}

/**
 * Starts the editor's build in `window` over `ydoc`, holds it after its first batch until
 * `letGo`, and answers once it holds, without waiting for the build to end. After the hold, the
 * build hands the thread back between batches with `endOfTask`.
 */
async function startTheHeldBuild(
  window: HappyWindow,
  ydoc: Y.Doc,
  { awareness, behindEachHandBack, onBatch, resumesOn }: HeldBuildOptions
): Promise<HeldBuild> {
  const root = window.document.body.appendChild(
    window.document.createElement("div")
  ) as unknown as HTMLElement;
  const built = Promise.withResolvers<EditorView>();
  const held = Promise.withResolvers<"held">();
  const letGo = Promise.withResolvers<void>();
  const building = createProofEditor(root, {
    awareness,
    beforeBuild: (view) => built.resolve(view),
    betweenBatches: (batchesDone) => {
      if (batchesDone === 1) {
        held.resolve("held");
        return resumesOn(letGo.promise);
      }
      const handBack = endOfTask();
      behindEachHandBack?.(root);
      return handBack;
    },
    heatMapMode: "hidden",
    onBatch,
    onMarkClick: () => {},
    onMarkHover: () => {},
    user: { color: "#0369a1", name: "alice" },
    ydoc,
  });
  const view = await built.promise;
  const first = await Promise.race([held.promise, building.then(() => "ended" as const)]);
  expect(first, "the build ended without stopping after its first batch").toBe("held");
  return { building, letGo: () => letGo.resolve(), root, view };
}

/**
 * Starts the editor's build in `window` over a Y.Doc holding `update`, holds it after its first
 * batch (`startTheHeldBuild`) while the reader clicks into the first block
 * (`theReaderClicksIn`), and has `act` run once, at `moment`. Answers as the hold lets go,
 * without waiting for the build to end.
 */
async function theReaderActsIn(
  window: HappyWindow,
  update: Uint8Array,
  moment: Moment,
  act: (clicked: Clicked) => void
): Promise<Reader> {
  const ydoc = new Y.Doc();
  Y.applyUpdate(ydoc, update);
  const fragment = ydoc.getXmlFragment("prosemirror");
  const blocks = fragment.toArray();
  const acted = Promise.withResolvers<void>();
  let clicked: Clicked | undefined;
  const actNow = (): void => {
    if (clicked === undefined) return;
    const reader = clicked;
    clicked = undefined;
    act(reader);
    acted.resolve();
  };
  const awareness = moment === "in the cursors' own task" ? new Awareness(ydoc) : undefined;
  if (awareness !== undefined) {
    anotherPersonsCaretIn(awareness, fragment);
    awareness.on("change", ({ updated }: { updated: number[] }) => {
      if (updated.includes(awareness.clientID) && awareness.getLocalState()?.user !== undefined) {
        actNow();
      }
    });
  }
  const { building, letGo, root, view } = await startTheHeldBuild(window, ydoc, {
    awareness,
    behindEachHandBack: (root) => {
      setTimeout(() => {
        if (blocksBuilt(root) < BLOCKS) return;
        if (moment === "in a task before the adoption") actNow();
        if (moment === "in the adoption's own task") anotherPersonAppendsAParagraph(ydoc);
      }, 0);
    },
    onBatch: (ids) => (ids.includes(APPENDED) ? actNow : undefined),
    resumesOn: (released) => released,
  });
  const text = await theReaderClicksIn(view);
  const words = text.textContent ?? "";
  clicked = { root, text, view, ydoc };
  letGo();
  if (moment === "as the next batch lands") actNow();
  return {
    acted: acted.promise,
    awareness,
    blocks,
    building,
    fragment,
    root,
    text,
    view,
    words,
    ydoc,
  };
}

/**
 * The reader clicks into the editor's first block, `CLICKED_AT` characters into its text, and
 * the page waits out ProseMirror's own focus timer, which writes the editor's selection over the
 * page's 20 ms after a focus wherever the two differ (`prosemirror-view`'s `handlers.focus`):
 * what a row's act meets after this is the build's write, and nothing else. A real 50 ms, since
 * what it waits out is that real 20 ms timer of ProseMirror's, which no event announces. Answers
 * the block's text on the page.
 */
async function theReaderClicksIn(view: EditorView): Promise<Text> {
  view.focus();
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1 + CLICKED_AT)));
  const focusTimer = Promise.withResolvers<void>();
  setTimeout(focusTimer.resolve, 50);
  await focusTimer.promise;
  return firstBlocksText(view);
}

/** The first block's text on the page. */
function firstBlocksText(view: EditorView): Text {
  const block = view.dom.querySelector("[data-block-id]");
  if (!block) throw new Error("the editor holds no first block");
  const walker = view.dom.ownerDocument.createTreeWalker(block, window.NodeFilter.SHOW_TEXT);
  for (let text = walker.nextNode(); text; text = walker.nextNode()) {
    if (text.parentElement?.isContentEditable === true) return text as Text;
  }
  throw new Error("the first block holds no text a caret can enter");
}

/** The browser's reports of a selection change, which a row holds back until the write it
 *  reads has been made, as a browser's own come a task after the move. The capturing
 *  `selectionchange` listener goes on before the reader's click, whose write of the editor's
 *  selection puts the editor's own listener after it. */
function theBrowsersReports(window: HappyWindow): { holdBack(): void; letThrough(): void } {
  const doc = window.document as unknown as Document;
  let reporting = true;
  doc.addEventListener(
    "selectionchange",
    (event) => {
      if (!reporting) event.stopImmediatePropagation();
    },
    true
  );
  return {
    holdBack: () => {
      reporting = false;
    },
    letThrough: () => {
      reporting = true;
      doc.dispatchEvent(new window.Event("selectionchange") as unknown as Event);
    },
  };
}

/** End: the browser moves the caret to the end of `text`, as the key does, and answers where. */
function theReaderPressesEnd(text: Text): number {
  const end = (text.textContent ?? "").length;
  text.ownerDocument.getSelection()?.collapse(text, end);
  return end;
}

/** The browser puts `characters` into `text` at `offset`, with the caret after them, as a key or
 *  an input method does. ProseMirror reads the change when its `MutationObserver` delivers it, a
 *  microtask after this (`prosemirror-view`'s `DOMObserver`; happy-dom's `MutationObserver`
 *  delivers in a microtask, as a browser's does): a write that runs before that microtask finds
 *  the character in the DOM and not yet read, and reads it itself or not at all. */
function theBrowserPutsIn(text: Text, offset: number, characters: string): void {
  text.insertData(offset, characters);
  text.ownerDocument.getSelection()?.collapse(text, offset + characters.length);
}

/**
 * The reader types `s` and then `t` where they clicked, each where the browser puts a key in:
 * `s` at the caret, which the write that follows finds in the DOM and not yet read, and `t` at
 * the page's caret right after that write, before ProseMirror's own late read of `s`.
 *
 * A write that redraws the editor over a change ProseMirror has not read takes the change off
 * its `MutationObserver` and reads it 20 ms later (`DOMObserver.stop`), and meanwhile writes the
 * editor's caret, in front of `s`, over the page's (`selectionToDOM`). A character read late
 * still ends with the editor's caret after it (`src/caret-after-typing.ts`), so the loss shows in
 * the next key, which the browser puts in where the page's caret is: ahead of `s`. `t` goes in
 * a microtask queued here, which runs after the write - made in the run of script this act is
 * in, or in a microtask queued before this one - and before any timer, as a browser may serve the
 * next key before ProseMirror's timer.
 */
function theReaderTypesTwoKeys(text: Text): void {
  theBrowserPutsIn(text, CLICKED_AT, "s");
  queueMicrotask(() => {
    const page = text.ownerDocument.getSelection();
    const at = page?.focusNode;
    // A caret on an element rather than in text leaves `t` out, which the row then finds.
    if (at?.nodeType === 3) theBrowserPutsIn(at as Text, page?.focusOffset ?? 0, "t");
  });
}

/** The reader begins to compose where they clicked: `compositionstart` on the editable, as a
 *  browser dispatches it, and the input method's text in the DOM. */
function theReaderComposes(window: HappyWindow, view: EditorView, text: Text): void {
  view.dom.dispatchEvent(
    new window.CompositionEvent("compositionstart", { bubbles: true }) as unknown as Event
  );
  theBrowserPutsIn(text, CLICKED_AT, COMPOSED);
}

/** The reader's composition ends: `compositionend` on the editable, as a browser dispatches it. */
function theCompositionEnds(window: HappyWindow, view: EditorView): void {
  view.dom.dispatchEvent(
    new window.CompositionEvent("compositionend", { bubbles: true }) as unknown as Event
  );
}

/** Another person's caret, as their client's awareness tells this one: four characters into the
 *  document's third block, away from the reader's, where the peer cursors draw it. Drawing it is
 *  what makes the install redraw a block of the editor, and so write its selection to the page. */
function anotherPersonsCaretIn(awareness: Awareness, fragment: Y.XmlFragment): void {
  const words = (fragment.get(2) as Y.XmlElement).get(0) as Y.XmlText;
  const at = Y.relativePositionToJSON(Y.createRelativePositionFromTypeIndex(words, 4));
  const theirs = new Awareness(new Y.Doc());
  theirs.setLocalState({
    cursor: { anchor: at, head: at },
    user: { color: "#b45309", name: "bob" },
  });
  applyAwarenessUpdate(awareness, encodeAwarenessUpdate(theirs, [theirs.clientID]), "their socket");
  theirs.destroy();
}

/** Another person appends a paragraph to the document, as their client sends it. */
function anotherPersonAppendsAParagraph(ydoc: Y.Doc): void {
  const theirs = new Y.Doc();
  Y.applyUpdate(theirs, Y.encodeStateAsUpdate(ydoc));
  const block = new Y.XmlElement("paragraph");
  block.setAttribute("blockId", APPENDED);
  const words = new Y.XmlText();
  words.insert(0, "Pangolin.");
  block.insert(0, [words]);
  const fragment = theirs.getXmlFragment("prosemirror");
  fragment.insert(fragment.length, [block]);
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(theirs, Y.encodeStateVector(ydoc)));
}

/** Another person writes `THEIRS` at the start of the document's first block, as their client
 *  sends it. */
function anotherPersonWritesAtTheStartOfTheFirstBlock(ydoc: Y.Doc): void {
  const theirs = new Y.Doc();
  Y.applyUpdate(theirs, Y.encodeStateAsUpdate(ydoc));
  const block = theirs.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
  (block.get(0) as Y.XmlText).insert(0, THEIRS);
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(theirs, Y.encodeStateVector(ydoc)));
}

/** Whether `view` holds the plugin of `key`: the binding's sync plugin once it has adopted the
 *  document, the peer cursors' once they are in. */
function holds(view: EditorView, key: typeof ySyncPluginKey): boolean {
  return view.state.plugins.some((plugin) => plugin.spec.key === key);
}

/**
 * Finds `typed` where the reader put it, as it would be with no write between: in the first
 * block of the editor's document and of the Yjs fragment at the reader's click, with the caret
 * after it on the page and in the editor, and the Yjs fragment holding the blocks the editor
 * holds, each block it began with still the Yjs type it was. A block deleted from the document
 * and written into it again by the binding's first write after the adoption reads back as the
 * same text, so only its type says it went.
 */
function expectTypedWhereTheReaderTyped(reader: Reader, typed: string): void {
  const { blocks, fragment, view, words } = reader;
  const { doc } = view.state;
  const inTheEditor = Array.from(
    { length: doc.childCount },
    (_, index) => doc.child(index).textContent
  );
  expect(inTheEditor[0], "the editor's first block does not hold what the reader typed").toBe(
    `${words.slice(0, CLICKED_AT)}${typed}${words.slice(CLICKED_AT)}`
  );
  expect(everyBlockText(fragment), "the Yjs document's blocks are not the editor's").toEqual(
    inTheEditor
  );
  const kept = fragment.toArray().slice(0, blocks.length);
  expect(
    blocks.filter((block, index) => kept[index] !== block).length,
    "blocks of the Yjs document were deleted and written into it again"
  ).toBe(0);
  const after = 1 + CLICKED_AT + typed.length;
  const page = view.dom.ownerDocument.getSelection();
  const { focusNode, focusOffset } = page ?? { focusNode: null, focusOffset: 0 };
  expect(
    focusNode === null ? -1 : view.posAtDOM(focusNode, focusOffset),
    "the caret on the page is not after what the reader typed"
  ).toBe(after);
  expect(view.state.selection.head, "the editor's caret is not after what the reader typed").toBe(
    after
  );
}

/** Runs `row` in a window of its own (`withDomWindow`), with that window's `getComputedStyle` as
 *  the global one, as a browser's is: ProseMirror calls it bare the first time it reads a DOM
 *  change of a view (`checkCSS`, from `DOMObserver.flush`), and `withDomWindow` installs only
 *  `document` and `window`. */
function withAPage(row: (window: HappyWindow) => Promise<void>): Promise<void> {
  return withDomWindow((window) =>
    withStandIn(globalThis, "getComputedStyle", window.getComputedStyle.bind(window), () =>
      row(window)
    )
  );
}

// Every write the build makes to the editor's view - each batch, another person's change, the
// binding's adoption, the peer cursors' install - is made over what the reader did on the page
// that ProseMirror has not read yet (`readThePage` in `src/page-read.ts`). Each but
// another person's change also waits while the reader composes (`afterTheComposition`); theirs
// goes into the editor in the task it arrives in, composition or not. The row above is a batch
// over a caret move. These are the other eight of the three writes that wait and the three acts
// the browser may not have reported at one - a caret move, a character put in, and a
// composition in progress - and another person's change over a caret move, the one act of the
// three ProseMirror has not read by the time their change arrives, in a task of its own. Each
// finds the act ending as it would with no write between.
describe("an act of the reader the browser has not reported, at each write of the build", () => {
  test("keeps a character the browser has put in and not reported when the next batch lands", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let builtAtTheKey = 0;
      let readAtTheKey = true;
      const reader = await theReaderActsIn(
        window,
        update,
        "as the next batch lands",
        ({ root, text, view }) => {
          builtAtTheKey = blocksBuilt(root);
          reports.holdBack();
          theReaderTypesTwoKeys(text);
          readAtTheKey = view.state.doc.firstChild?.textContent === text.textContent;
        }
      );
      // The next batch has landed, in the microtask after the hold let go.
      await endOfTask();
      expect(readAtTheKey, "ProseMirror read the character before the batch").toBe(false);
      expect(blocksBuilt(reader.root), "no batch landed after the reader's key").toBeGreaterThan(
        builtAtTheKey
      );
      reports.letThrough();

      const handle = await reader.building;
      try {
        expectTypedWhereTheReaderTyped(reader, "st");
      } finally {
        await handle.destroy();
      }
    });
  });

  test("places no batch while the reader composes, and places the next once it ends", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      let builtAtTheKey = 0;
      const reader = await theReaderActsIn(
        window,
        update,
        "as the next batch lands",
        ({ root, text, view }) => {
          builtAtTheKey = blocksBuilt(root);
          theReaderComposes(window, view, text);
        }
      );
      // Twenty tasks, in any one of which a build that did not wait would have placed a batch.
      await twentyTasks();
      expect(reader.view.composing, "the composition ended with no compositionend").toBe(true);
      expect(blocksBuilt(reader.root), "a batch was placed while the reader composed").toBe(
        builtAtTheKey
      );

      theCompositionEnds(window, reader.view);
      const handle = await reader.building;
      try {
        expect(blocksBuilt(reader.root)).toBe(BLOCKS);
        expectTypedWhereTheReaderTyped(reader, COMPOSED);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("keeps a caret move the browser has not yet reported when another person's change lands", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let adoptedAtTheirChange = true;
      let end = -1;
      let pageAfterTheirs: number | undefined;
      let editorAfterTheirs = -1;
      const reader = await theReaderActsIn(
        window,
        update,
        "in a task before the adoption",
        ({ text, view, ydoc }) => {
          adoptedAtTheirChange = holds(view, ySyncPluginKey);
          reports.holdBack();
          end = theReaderPressesEnd(text);
          anotherPersonWritesAtTheStartOfTheFirstBlock(ydoc);
          pageAfterTheirs = view.dom.ownerDocument.getSelection()?.focusOffset;
          editorAfterTheirs = view.state.selection.head;
        }
      );
      await reader.acted;
      // Their words went in ahead of the reader's caret, which moves along with them (`redraw`
      // in `src/progressive-build.ts`): End stands after them.
      const atEnd = end + THEIRS.length;
      expect(adoptedAtTheirChange, "the binding adopted before their change").toBe(false);
      expect(
        pageAfterTheirs,
        "their change put the caret back where it stood before the reader's key"
      ).toBe(atEnd);
      expect(editorAfterTheirs, "the editor holds the caret before the reader's key").toBe(
        1 + atEnd
      );

      const handle = await reader.building;
      try {
        // The browser's report arrives, after their change and the adoption.
        reports.letThrough();
        expect(
          reader.view.dom.ownerDocument.getSelection()?.focusOffset,
          "once the browser's report arrived after the adoption, the caret on the page is not where End put it"
        ).toBe(atEnd);
        expect(
          reader.view.state.selection.head,
          "once the browser's report arrived after the adoption, the editor's caret is not where End put it"
        ).toBe(1 + atEnd);
        expect(
          reader.view.state.doc.firstChild?.textContent,
          "their words are not in the editor's first block"
        ).toBe(`${THEIRS}${reader.words}`);
        expect(
          everyBlockText(reader.fragment)[0],
          "their words are not in the Yjs document's first block"
        ).toBe(`${THEIRS}${reader.words}`);
      } finally {
        await handle.destroy();
      }
    });
  });

  // These rows cover adoption without a new node view or decoration.
  // They do not cover an adoption that redraws the page because a new plugin adds a decoration.
  test("keeps a caret move the browser has not yet reported when the binding adopts", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let adoptedAtTheKey = true;
      let end = -1;
      const reader = await theReaderActsIn(
        window,
        update,
        "in a task before the adoption",
        ({ text, view }) => {
          adoptedAtTheKey = holds(view, ySyncPluginKey);
          reports.holdBack();
          end = theReaderPressesEnd(text);
        }
      );
      await reader.acted;

      const handle = await reader.building;
      try {
        expect(adoptedAtTheKey, "the binding adopted before the reader's key").toBe(false);
        expect(holds(reader.view, ySyncPluginKey), "the binding never adopted").toBe(true);
        // The browser's report arrives, after the adoption.
        reports.letThrough();
        expect(
          reader.view.dom.ownerDocument.getSelection()?.focusOffset,
          "the adoption put the caret back where it stood before the reader's key"
        ).toBe(end);
        expect(
          reader.view.state.selection.head,
          "the editor holds the caret before the reader's key"
        ).toBe(1 + end);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("keeps a character the browser has put in and not reported when the binding adopts", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let adoptedAtTheKey = true;
      let readAtTheKey = true;
      const reader = await theReaderActsIn(
        window,
        update,
        "in the adoption's own task",
        ({ text, view }) => {
          adoptedAtTheKey = holds(view, ySyncPluginKey);
          reports.holdBack();
          theReaderTypesTwoKeys(text);
          readAtTheKey = view.state.doc.firstChild?.textContent === text.textContent;
        }
      );
      await reader.acted;

      const handle = await reader.building;
      try {
        expect(adoptedAtTheKey, "the binding adopted before the reader's key").toBe(false);
        expect(readAtTheKey, "ProseMirror read the character before the adoption").toBe(false);
        expect(holds(reader.view, ySyncPluginKey), "the binding never adopted").toBe(true);
        reports.letThrough();
        await endOfTask();
        expectTypedWhereTheReaderTyped(reader, "st");
      } finally {
        await handle.destroy();
      }
    });
  });

  test("makes no adoption while the reader composes, and adopts once the composition ends", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reader = await theReaderActsIn(
        window,
        update,
        "in a task before the adoption",
        ({ text, view }) => theReaderComposes(window, view, text)
      );
      await reader.acted;
      // Twenty tasks, in the first of which a build that did not wait would have adopted.
      await twentyTasks();
      expect(reader.view.composing, "the composition ended with no compositionend").toBe(true);
      expect(blocksBuilt(reader.root)).toBe(BLOCKS);
      expect(
        holds(reader.view, ySyncPluginKey),
        "the binding adopted while the reader composed"
      ).toBe(false);

      theCompositionEnds(window, reader.view);
      const handle = await reader.building;
      try {
        expect(holds(reader.view, ySyncPluginKey), "the binding never adopted").toBe(true);
        expectTypedWhereTheReaderTyped(reader, COMPOSED);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("keeps a caret move the browser has not yet reported when the peer cursors go in", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let cursorsAtTheKey = true;
      let end = -1;
      const reader = await theReaderActsIn(
        window,
        update,
        "in the cursors' own task",
        ({ text, view }) => {
          cursorsAtTheKey = holds(view, yCursorPluginKey);
          reports.holdBack();
          end = theReaderPressesEnd(text);
        }
      );

      const handle = await reader.building;
      try {
        expect(cursorsAtTheKey, "the peer cursors went in before the reader's key").toBe(false);
        expect(holds(reader.view, yCursorPluginKey), "the peer cursors never went in").toBe(true);
        expect(
          reader.root.querySelectorAll(".ProseMirror-yjs-cursor").length,
          "the other person's caret is not drawn"
        ).toBe(1);
        // The browser's report arrives, after the install.
        reports.letThrough();
        expect(
          reader.view.dom.ownerDocument.getSelection()?.focusOffset,
          "the install put the caret back where it stood before the reader's key"
        ).toBe(end);
        expect(
          reader.view.state.selection.head,
          "the editor holds the caret before the reader's key"
        ).toBe(1 + end);
      } finally {
        await handle.destroy();
        reader.awareness?.destroy();
      }
    });
  });

  test("keeps a character the browser has put in and not reported when the peer cursors go in", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let cursorsAtTheKey = true;
      let readAtTheKey = true;
      const reader = await theReaderActsIn(
        window,
        update,
        "in the cursors' own task",
        ({ text, view }) => {
          cursorsAtTheKey = holds(view, yCursorPluginKey);
          reports.holdBack();
          theReaderTypesTwoKeys(text);
          readAtTheKey = view.state.doc.firstChild?.textContent === text.textContent;
        }
      );

      const handle = await reader.building;
      try {
        expect(cursorsAtTheKey, "the peer cursors went in before the reader's key").toBe(false);
        expect(readAtTheKey, "ProseMirror read the character before the install").toBe(false);
        expect(holds(reader.view, yCursorPluginKey), "the peer cursors never went in").toBe(true);
        expect(
          reader.root.querySelectorAll(".ProseMirror-yjs-cursor").length,
          "the other person's caret is not drawn"
        ).toBe(1);
        reports.letThrough();
        await endOfTask();
        expectTypedWhereTheReaderTyped(reader, "st");
      } finally {
        await handle.destroy();
        reader.awareness?.destroy();
      }
    });
  });

  test("installs no peer cursors while the reader composes, and installs them once it ends", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reader = await theReaderActsIn(
        window,
        update,
        "in the cursors' own task",
        ({ text, view }) => theReaderComposes(window, view, text)
      );

      const handle = await reader.building;
      try {
        await reader.acted;
        // Twenty tasks, by the first of which an install that did not wait would have gone in.
        await twentyTasks();
        expect(reader.view.composing, "the composition ended with no compositionend").toBe(true);
        expect(
          holds(reader.view, yCursorPluginKey),
          "the peer cursors went in while the reader composed"
        ).toBe(false);

        theCompositionEnds(window, reader.view);
        await twentyTasks(() => holds(reader.view, yCursorPluginKey));
        expect(
          holds(reader.view, yCursorPluginKey),
          "the peer cursors did not go in once the composition ended"
        ).toBe(true);
        expectTypedWhereTheReaderTyped(reader, COMPOSED);
      } finally {
        await handle.destroy();
        reader.awareness?.destroy();
      }
    });
  });
});

// On focus, ProseMirror sets a 20 ms timer (`handlers.focus` in `prosemirror-view`). When a
// batch runs right after the focus and lasts past 20 ms, End arrives during or right after it
// and its `selectionchange` report is queued behind the overdue timer. Published 1.42.3's timer
// writes the editor's old selection over End. The repository patches 1.42.3 with 1.42.9's
// handler (`patches/prosemirror-view@1.42.3.patch`), which records the selection at the focus
// and leaves a selection that has moved alone.
describe("a focus of the editable while the build runs", () => {
  test("keeps a caret move made right after a focus when a batch is due at once", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      const clock = createHeldClock();
      const ydoc = new Y.Doc();
      Y.applyUpdate(ydoc, update);
      const { building, letGo, view } = await startTheHeldBuild(window, ydoc, {
        // Each batch holds the thread 30 ms on the held clock, past the focus timer's 20 ms. The
        // first spends its 30 ms before any timer is on that clock, which moves none of them:
        // a timer falls due relative to the clock's time when it is set.
        onBatch: () => () => clock.spend(30),
        resumesOn: (released) => released.then(endOfTask),
      });
      const text = firstBlocksText(view);

      let end = -1;
      let handle: ProofEditorHandle | undefined;
      try {
        await withStandIn(globalThis, "setTimeout", clock.setTimeout, () =>
          withStandIn(globalThis, "clearTimeout", clock.clearTimeout, async () => {
            // Release the hold so the next batch's `endOfTask()` timer is due at once.
            letGo();
            await turn();
            // The reader focuses the editable at that same time, with the caret at the start of
            // block 1.
            text.ownerDocument.getSelection()?.collapse(text, 0);
            view.focus();
            view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
            // End arrives 10 ms after the focus, within its 20 ms; the browser reports the move
            // in a task of its own.
            clock.setTimeout(() => {
              reports.holdBack();
              end = theReaderPressesEnd(text);
              clock.setTimeout(() => reports.letThrough(), 0);
            }, 10);

            let finished = false;
            void building.then(
              (resolved) => {
                handle = resolved;
                finished = true;
              },
              () => {
                finished = true;
              }
            );
            while (!finished && (await clock.runNext())) {
              // Step every timer until the build resolves.
            }
          })
        );
        handle ??= await building;
        expect(end).toBeGreaterThan(0);
        expect(
          view.dom.ownerDocument.getSelection()?.focusOffset,
          "ProseMirror's focus timer put the caret back where it stood before End"
        ).toBe(end);
        expect(view.state.selection.head, "the editor holds the caret from before End").toBe(
          1 + end
        );
      } finally {
        await handle?.destroy();
      }
    });
  });
});

// Once the binding has adopted the document, another person's change reaches the editor through
// it, and `src/caret-through-their-changes.ts` puts the page's selection in the place of the one
// the binding restores where ProseMirror has not read the page's yet. Right after the editable
// takes the focus a browser may put the caret at the document's start, and ProseMirror, reading
// that caret, writes its own selection back over it (`DOMObserver.flush`): there the plugin leaves
// the binding's selection as it is (`pageSelectionProseMirrorWouldTake` in `src/page-read.ts`).
describe("another person's change right after a focus of the built editor", () => {
  test("keeps the editor's caret where it was when the browser put the page's at the document's start for the focus", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      const ydoc = new Y.Doc();
      Y.applyUpdate(ydoc, update);
      const { building, letGo, view } = await startTheHeldBuild(window, ydoc, {
        onBatch: undefined,
        resumesOn: (released) => released,
      });
      await theReaderClicksIn(view);
      letGo();
      const handle = await building;
      try {
        expect(holds(view, ySyncPluginKey), "the binding never adopted").toBe(true);
        expect(
          view.state.selection.head,
          "the editor's caret is not where the reader clicked"
        ).toBe(1 + CLICKED_AT);
        // The reader leaves the editable and comes back to it, the browser puts the caret at the
        // document's start as the editable takes the focus, and their change arrives before the
        // browser reports that caret, in a task of its own.
        reports.holdBack();
        view.dom.blur();
        view.dom.focus();
        const text = firstBlocksText(view);
        text.ownerDocument.getSelection()?.collapse(text, 0);
        anotherPersonWritesAtTheStartOfTheFirstBlock(ydoc);
        // Their words went in ahead of the editor's caret, which moves along with them.
        const kept = 1 + THEIRS.length + CLICKED_AT;
        expect(
          view.state.selection.head,
          "their change put the editor's caret at the document's start, where the browser put the page's for the focus"
        ).toBe(kept);
        reports.letThrough();
        expect(
          view.state.selection.head,
          "once the browser's report arrived, the editor's caret is not where it was"
        ).toBe(kept);
      } finally {
        await handle.destroy();
      }
    });
  });

  // `createSelectionBetween` runs inside the Y.Doc's `beforeTransaction`. A throw from a plugin
  // there must not prevent their change or leave the transaction open for later changes.
  test("lets their change in, and warns, where another plugin's createSelectionBetween throws", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      const ydoc = new Y.Doc();
      Y.applyUpdate(ydoc, update);
      const { building, letGo, view } = await startTheHeldBuild(window, ydoc, {
        onBatch: undefined,
        resumesOn: (released) => released,
      });
      const thrown = new Error("Called contentMatchAt on a node with invalid content");
      let throwFromSelection = false;
      view.setProps({
        plugins: [
          ...(view.props.plugins ?? []),
          new Plugin({
            props: {
              createSelectionBetween: () => {
                if (throwFromSelection) throw thrown;
                return null;
              },
            },
          }),
        ],
      });
      await theReaderClicksIn(view);
      letGo();
      const handle = await building;
      const warn = spyOn(console, "warn").mockImplementation(() => {});
      try {
        expect(holds(view, ySyncPluginKey), "the binding never adopted").toBe(true);
        // As in the row above, the page's caret is at the document's start right after a focus.
        reports.holdBack();
        view.dom.blur();
        view.dom.focus();
        const text = firstBlocksText(view);
        const words = view.state.doc.firstChild?.textContent ?? "";
        text.ownerDocument.getSelection()?.collapse(text, 0);
        throwFromSelection = true;
        anotherPersonWritesAtTheStartOfTheFirstBlock(ydoc);

        expect(view.state.doc.firstChild?.textContent, "their change is not in the editor").toBe(
          `${THEIRS}${words}`
        );
        expect(
          view.state.selection.head,
          "the editor's caret is not the binding's, carried through their change"
        ).toBe(1 + THEIRS.length + CLICKED_AT);
        expect(warn).toHaveBeenCalledWith(
          expect.stringContaining("caretThroughTheirChangesPlugin"),
          thrown
        );
        // The Y.Doc's transaction closed: a later change of theirs reaches the editor too.
        anotherPersonWritesAtTheStartOfTheFirstBlock(ydoc);
        expect(
          view.state.doc.firstChild?.textContent,
          "their later change is not in the editor"
        ).toBe(`${THEIRS}${THEIRS}${words}`);
      } finally {
        throwFromSelection = false;
        warn.mockRestore();
        await handle.destroy();
      }
    });
  });
});

/** Runs `act` with a held clock (`createHeldClock`) standing in for the bare global `setTimeout`
 *  and `clearTimeout`, which ProseMirror's focus timer is set with (`handlers.focus`). `act` is
 *  handed `everyHeldTimer`, which runs every timer that clock holds, each as it falls due. */
function withTheHeldClock(
  act: (everyHeldTimer: () => Promise<void>) => Promise<void>
): Promise<void> {
  const clock = createHeldClock();
  const everyHeldTimer = async (): Promise<void> => {
    while (await clock.runNext()) {
      // Step every timer until none remain.
    }
  };
  return withStandIn(globalThis, "setTimeout", clock.setTimeout, () =>
    withStandIn(globalThis, "clearTimeout", clock.clearTimeout, () => act(everyHeldTimer))
  );
}

/** Where the page's caret is, as a position of `view`'s document: the focus of the page's
 *  selection, or -1 where the page holds none. */
function thePagesCaret(view: EditorView): number {
  const page = view.dom.ownerDocument.getSelection();
  if (page === null || page.focusNode === null) return -1;
  return view.posAtDOM(page.focusNode, page.focusOffset);
}

async function anEditorTheReaderLeft(
  window: HappyWindow,
  update: Uint8Array,
  beforeTheClick?: (view: EditorView) => void
): Promise<{ handle: ProofEditorHandle; text: Text; view: EditorView }> {
  const ydoc = new Y.Doc();
  Y.applyUpdate(ydoc, update);
  const { building, letGo, view } = await startTheHeldBuild(window, ydoc, {
    onBatch: undefined,
    resumesOn: (released) => released,
  });
  let handle: ProofEditorHandle | undefined;
  try {
    beforeTheClick?.(view);
    await theReaderClicksIn(view);
    letGo();
    handle = await building;
    view.dom.blur();
    expect(view.state.selection.head, "the editor's caret is not where the reader clicked").toBe(
      1 + CLICKED_AT
    );
    return { handle, text: firstBlocksText(view), view };
  } catch (error) {
    letGo();
    try {
      await (handle ?? (await building)).destroy();
    } catch (cleanupError) {
      if (cleanupError !== error) {
        throw new AggregateError(
          [error, cleanupError],
          "anEditorTheReaderLeft: its setup failed, and so did its cleanup",
          { cause: error }
        );
      }
    }
    throw error;
  }
}

// `src/caret-on-focus.ts` says why it has ProseMirror read the page in a microtask after the
// editable takes the focus. These rows hold back the browser's reports and run ProseMirror's
// focus timer on a held clock.
describe("a focus of the built editor over a caret the browser has not reported", () => {
  test("keeps the caret a click put in as the editable took the focus, through ProseMirror's focus timer", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      const { handle, text, view } = await anEditorTheReaderLeft(window, update);
      const clicked = (text.textContent ?? "").length;
      try {
        await withTheHeldClock(async (everyHeldTimer) => {
          reports.holdBack();
          // The reader presses at the end of the first block's words. ProseMirror records the
          // press (`handlers.mousedown`) and leaves the caret to the browser, which puts it there
          // and then focuses the editable.
          text.parentNode?.dispatchEvent(
            new window.MouseEvent("mousedown", {
              bubbles: true,
              cancelable: true,
              clientX: 40,
              clientY: 30,
            }) as unknown as Event
          );
          text.ownerDocument.getSelection()?.collapse(text, clicked);
          view.dom.focus();
          // The focus's task ends, and ProseMirror's focus timer runs before the browser's report.
          await turn();
          await everyHeldTimer();
          reports.letThrough();
        });
        expect(
          thePagesCaret(view),
          "ProseMirror's focus timer put the page's caret back where the editor's was"
        ).toBe(1 + clicked);
        expect(
          view.state.selection.head,
          "the editor's caret is not where the reader clicked"
        ).toBe(1 + clicked);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("keeps the selection view.focus() writes over a caret ProseMirror has not read", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      const { handle, text, view } = await anEditorTheReaderLeft(window, update);
      const words = text.textContent ?? "";
      const written = 1 + words.length;
      try {
        await withTheHeldClock(async (everyHeldTimer) => {
          reports.holdBack();
          // The page holds a caret ProseMirror has not read, after the block's number. A caller
          // writes the editor's selection at the end of the block's words while the editable has
          // no focus, which leaves the page's caret where it is, and then calls `view.focus()`,
          // which focuses the editable and writes that selection over the page's.
          text.ownerDocument.getSelection()?.collapse(text, words.indexOf(" of"));
          view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, written)));
          view.focus();
          await turn();
          await everyHeldTimer();
          reports.letThrough();
        });
        expect(
          view.state.selection.head,
          "the editor took the page's caret in place of the selection view.focus() wrote"
        ).toBe(written);
        expect(
          thePagesCaret(view),
          "the page's caret is not the selection view.focus() wrote"
        ).toBe(written);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("writes the editor's caret over the page's where a focus with no click found it at the document's start", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      const { handle, text, view } = await anEditorTheReaderLeft(window, update);
      try {
        await withTheHeldClock(async (everyHeldTimer) => {
          reports.holdBack();
          // The reader comes back to the editable with the keyboard, with no press, and the
          // browser puts the caret at the document's start as the editable takes the focus.
          text.ownerDocument.getSelection()?.collapse(text, 0);
          view.dom.focus();
          await turn();
          await everyHeldTimer();
          reports.letThrough();
        });
        expect(
          view.state.selection.head,
          "the editor took the caret the browser put at the document's start for the focus"
        ).toBe(1 + CLICKED_AT);
        expect(thePagesCaret(view), "the page's caret is not the editor's").toBe(1 + CLICKED_AT);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("keeps the editor's caret, and warns, where another plugin's createSelectionBetween throws as the focus is read", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      const thrown = new Error("Called contentMatchAt on a node with invalid content");
      let throwFromSelection = false;
      const { handle, text, view } = await anEditorTheReaderLeft(window, update, (built) =>
        built.setProps({
          plugins: [
            ...(built.props.plugins ?? []),
            new Plugin({
              props: {
                createSelectionBetween: () => {
                  if (throwFromSelection) throw thrown;
                  return null;
                },
              },
            }),
          ],
        })
      );
      const warn = spyOn(console, "warn").mockImplementation(() => {});
      try {
        await withTheHeldClock(async (everyHeldTimer) => {
          reports.holdBack();
          // The keyboard focus of the row above, with the other plugin throwing only while the
          // focus and the read after it run.
          text.ownerDocument.getSelection()?.collapse(text, 0);
          throwFromSelection = true;
          view.dom.focus();
          await turn();
          throwFromSelection = false;
          await everyHeldTimer();
          reports.letThrough();
        });
        expect(warn).toHaveBeenCalledWith(expect.stringContaining("caretOnFocusPlugin"), thrown);
        expect(
          view.state.selection.head,
          "the editor's caret is not where it was before the focus"
        ).toBe(1 + CLICKED_AT);
        expect(thePagesCaret(view), "the page's caret is not the editor's").toBe(1 + CLICKED_AT);
      } finally {
        throwFromSelection = false;
        warn.mockRestore();
        await handle.destroy();
      }
    });
  });
});

/** The reader presses at `offset` of `text` in an editable that does not have the focus: the
 *  browser focuses the editable and only then puts the caret where the reader pressed, so the
 *  read after the focus (`src/caret-on-focus.ts`) finds no caret to take, and the mouse button
 *  comes up before the browser reports the caret. */
async function theReaderPresses(
  window: HappyWindow,
  view: EditorView,
  text: Text,
  offset: number
): Promise<void> {
  const button = (type: "mousedown" | "mouseup") =>
    text.parentNode?.dispatchEvent(
      new window.MouseEvent(type, {
        bubbles: true,
        cancelable: true,
        clientX: 40,
        clientY: 30,
      }) as unknown as Event
    );
  button("mousedown");
  view.dom.focus();
  await turn();
  text.ownerDocument.getSelection()?.collapse(text, offset);
  button("mouseup");
}

/** Runs `move` with the page's selection under the DOM standard's removing steps, as a browser
 *  keeps it: where a node that holds the page's caret leaves its parent, the caret goes to that
 *  parent, at the node's old index. happy-dom keeps the caret on the node it moved, so without
 *  this a redraw that wraps the caret's text in an element of its own leaves the page's caret
 *  where it was, and ProseMirror finds nothing to write over. */
function withTheBrowsersRemovingSteps(window: HappyWindow, view: EditorView, move: () => void) {
  // The prototype the page's nodes move through, whose two insertions this replaces for `move`.
  const proto = window.Node.prototype as unknown as Record<string, unknown>;
  const original = { appendChild: proto.appendChild, insertBefore: proto.insertBefore };
  const removing = (name: keyof typeof original) =>
    function (this: Node, child: Node, ...rest: unknown[]) {
      const page = view.dom.ownerDocument.getSelection();
      const parent = child.parentNode;
      const left =
        page?.focusNode && parent && child.contains(page.focusNode)
          ? { parent, index: Array.prototype.indexOf.call(parent.childNodes, child) }
          : undefined;
      const result = (original[name] as (...args: unknown[]) => unknown).call(this, child, ...rest);
      if (left !== undefined) page?.collapse(left.parent, left.index);
      return result;
    };
  proto.appendChild = removing("appendChild");
  proto.insertBefore = removing("insertBefore");
  try {
    move();
  } finally {
    proto.appendChild = original.appendChild;
    proto.insertBefore = original.insertBefore;
  }
}

// `src/caret-through-redraws.ts` says when it puts back a caret the browser has not reported.
// These rows hold back the browser's reports.
describe("a transaction that sets no selection before the browser reports the caret", () => {
  test("keeps the caret a click put in through a redraw of the editor's decorations before the browser reports it", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let highlighted = false;
      const { handle, text, view } = await anEditorTheReaderLeft(window, update, (built) =>
        built.setProps({
          plugins: [
            ...(built.props.plugins ?? []),
            new Plugin({
              props: {
                decorations: (state) =>
                  highlighted
                    ? DecorationSet.create(state.doc, [
                        Decoration.node(0, state.doc.child(0).nodeSize, { class: "highlighted" }),
                      ])
                    : null,
              },
            }),
          ],
        })
      );
      const clicked = (text.textContent ?? "").length;
      try {
        await withTheHeldClock(async (everyHeldTimer) => {
          reports.holdBack();
          await theReaderPresses(window, view, text, clicked);
          expect(
            view.state.selection.head,
            "ProseMirror read the click's caret before the redraw"
          ).not.toBe(1 + clicked);
          // The host highlights a block before the browser's report, in a transaction that sets
          // no selection, and ProseMirror redraws the block.
          highlighted = true;
          view.dispatch(view.state.tr);
          await everyHeldTimer();
          reports.letThrough();
        });
        expect(
          thePagesCaret(view),
          "the redraw put the page's caret back where the editor's was"
        ).toBe(1 + clicked);
        expect(
          view.state.selection.head,
          "the editor's caret is not where the reader clicked"
        ).toBe(1 + clicked);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("keeps the caret at the start of the heading that a space after a paragraph's leading ## makes", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      const { handle, view } = await anEditorTheReaderLeft(window, update);
      try {
        await withTheHeldClock(async (everyHeldTimer) => {
          view.focus();
          view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
          await everyHeldTimer();
          // The first block's words begin with ##, in the same text as the words: a paragraph
          // written without the space, or a marker the reader typed before words of their own,
          // whose marks of typed text join it to them.
          view.dispatch(view.state.tr.insertText("##"));
          await turn();
          expect(view.state.selection.head, "the caret is not after ##").toBe(3);
          reports.holdBack();
          // The browser puts in a space. ProseMirror reads it from its DOM observer, and the
          // heading input rule, which runs inside that read, makes the paragraph a heading.
          theBrowserPutsIn(firstBlocksText(view), 2, " ");
          await turn();
          await everyHeldTimer();
          reports.letThrough();
        });
        expect(view.state.doc.child(0).type.name, "the input rule made no heading").toBe("heading");
        expect(view.state.selection.head, "the caret is not at the heading's start").toBe(1);
        expect(thePagesCaret(view), "the page's caret is not at the heading's start").toBe(1);
      } finally {
        await handle.destroy();
      }
    });
  });

  // Row 8 of the guard table: a typed character waits in the DOM observer's queue when a redraw
  // that sets no selection moves the caret's text node. A browser moves the page's caret with the
  // node (`withTheBrowsersRemovingSteps`), so the redraw writes the editor's caret over the page's,
  // and the caret the page then holds is read off the typed text, one past where it stands in the
  // document. The editor keeps its own caret until ProseMirror reads the typed change: a DOM
  // change in flight (`page-read.ts`'s queue check) puts no caret back.
  test("keeps the editor's caret while a typed character waits in the DOM observer's queue through a redraw that moves its text node", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let redraws = 0;
      const { handle, view } = await anEditorTheReaderLeft(window, update, (built) =>
        built.setProps({
          plugins: [
            ...(built.props.plugins ?? []),
            new Plugin({
              props: {
                decorations: (state) => {
                  if (redraws === 0) return null;
                  const first = state.doc.child(0);
                  const second = state.doc.child(1);
                  // The first redraw draws the second block again. The second also wraps the
                  // first block's text, the caret's text node with it, in a span of its own.
                  const decorations = [
                    Decoration.node(first.nodeSize, first.nodeSize + second.nodeSize, {
                      class: "second",
                    }),
                  ];
                  if (redraws === 2) {
                    decorations.push(Decoration.inline(1, first.nodeSize - 1, { class: "glow" }));
                  }
                  return DecorationSet.create(state.doc, decorations);
                },
              },
            }),
          ],
        })
      );
      try {
        await withTheHeldClock(async (everyHeldTimer) => {
          view.focus();
          await turn();
          view.dispatch(
            view.state.tr.setSelection(TextSelection.create(view.state.doc, 1 + CLICKED_AT))
          );
          await turn();
          await everyHeldTimer();
          reports.holdBack();
          theBrowserPutsIn(firstBlocksText(view), CLICKED_AT, "x");
          // The first redraw stops the DOM observer, which takes the typed change into its queue.
          redraws = 1;
          view.dispatch(view.state.tr);
          // ProseMirror keeps its DOM observer out of its types.
          const observed = view as unknown as { domObserver: { queue: readonly unknown[] } };
          expect(observed.domObserver.queue.length, "the typed change is not in the queue").toBe(1);
          redraws = 2;
          withTheBrowsersRemovingSteps(window, view, () => view.dispatch(view.state.tr));
          await turn();
          expect(
            view.state.selection.head,
            "the editor's caret moved before ProseMirror read the typed change"
          ).toBe(1 + CLICKED_AT);
          await everyHeldTimer();
          reports.letThrough();
          await turn();
        });
        expect(
          view.state.doc.child(0).textContent.startsWith("Paragraphx"),
          "the typed character is not after the word"
        ).toBe(true);
        expect(view.state.selection.head, "the editor's caret is not after the typed x").toBe(
          1 + CLICKED_AT + 1
        );
        expect(thePagesCaret(view), "the page's caret is not after the typed x").toBe(
          1 + CLICKED_AT + 1
        );
      } finally {
        await handle.destroy();
      }
    });
  });
});
