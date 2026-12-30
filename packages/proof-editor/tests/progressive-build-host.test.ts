import { describe, expect, spyOn, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { settled } from "@legion/test-fixtures/wait";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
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
import { domObserverOf, endOfTask } from "../src/progressive-build";
import { withDomWindow } from "./dom-window";
import { createHeldClock } from "./held-clock";
import {
  type Batch,
  BLOCKS,
  blocksBuilt,
  everyBlockText,
  paragraphs,
} from "./progressive-build-fixture";
import { installWindowResizeObserver } from "./window-resize-observer";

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
      let whenCalled = -1;
      let created = 0;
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

  test("tear the editor down when they fail to install", async () => {
    const update = await theDocumentAsAnUpdate();
    await withDomWindow(async (window) => {
      const sizes = installWindowResizeObserver();
      try {
        const failure = new Error("the host has no node views");
        const built = Promise.withResolvers<{ controls: Element[]; view: EditorView }>();
        const { building, root } = startTheBuild(window, update, {
          beforeBuild: (view) => {
            const controls = [...root.querySelectorAll("button")].filter(sizes.watched);
            built.resolve({ controls, view });
            throw failure;
          },
        });

        await expect(building).rejects.toBe(failure);
        const { controls, view } = await built.promise;
        expect(controls.map((control) => control.getAttribute("aria-label"))).toEqual([
          "Edit table",
          "Insert",
        ]);
        expect(view.isDestroyed).toBe(true);
        expect(controls.filter(sizes.watched)).toEqual([]);
        expect(root.childElementCount).toBe(0);
        expect(root.style.display).toBe("");
      } finally {
        sizes.restore();
      }
    });
  });

  for (const [part, fails, ends] of [
    [
      "two plugins fail",
      (view: EditorView, end: () => never) => {
        const failing = () => new Plugin({ view: () => ({ destroy: end }) });
        view.setProps({ plugins: [...(view.props.plugins ?? []), failing(), failing()] });
      },
      true,
    ],
    [
      "a node view fails",
      (view: EditorView, end: () => never) => {
        const paragraph = () => {
          const dom = view.dom.ownerDocument.createElement("p");
          return { contentDOM: dom, destroy: end, dom };
        };
        view.setProps({ nodeViews: { ...view.props.nodeViews, paragraph } });
      },
      false,
    ],
  ] as const) {
    test(`give their own failure, and the rest of the editor ends, when ${part} to end`, async () => {
      const update = await theDocumentAsAnUpdate();
      await withDomWindow(async (window) => {
        const sizes = installWindowResizeObserver();
        const warn = spyOn(console, "warn").mockImplementation(() => {});
        try {
          const failure = new Error("the host has no node views");
          const late = new Error("a part failed to end");
          const built = Promise.withResolvers<{ controls: Element[]; view: EditorView }>();
          const { building, root } = startTheBuild(window, update, {
            beforeBuild: (view) => {
              fails(view, () => {
                throw late;
              });
              const controls = [...root.querySelectorAll("button")].filter(sizes.watched);
              built.resolve({ controls, view });
              throw failure;
            },
          });

          await expect(building).rejects.toBe(failure);
          const { controls, view } = await built.promise;
          expect(controls).toHaveLength(2);
          expect(controls.filter(sizes.watched)).toEqual([]);
          expect(root.childElementCount).toBe(0);
          expect(root.style.display).toBe("");
          expect(view.isDestroyed).toBe(ends);
          await endOfTask();
          expect(warn.mock.calls.map(([, error]) => error)).toEqual([late, late]);
        } finally {
          warn.mockRestore();
          sizes.restore();
        }
      });
    });
  }
});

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

async function twentyTasks(until: () => boolean = () => false): Promise<void> {
  for (let task = 0; task < 20 && !until(); task += 1) await endOfTask();
}

async function theDocumentAsAnUpdate(): Promise<Uint8Array> {
  const { parseMarkdown } = await createHeadlessProof({});
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(paragraphs(BLOCKS)), ydoc.getXmlFragment("prosemirror"));
  return Y.encodeStateAsUpdate(ydoc);
}

function idsBuilt(root: HTMLElement): string[] {
  return Array.from(
    root.querySelectorAll("[data-block-id]"),
    (block) => block.getAttribute("data-block-id") ?? ""
  );
}

interface Started {
  readonly asked: (readonly string[])[];
  readonly batches: Batch[];
  readonly building: Promise<ProofEditorHandle>;
  readonly root: HTMLElement;
}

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
  const building = createProofEditor(root, {
    ...hold,
    awareness: awarenessOf?.(ydoc),
    heatMapMode: "hidden",
    onBatch: (ids) => {
      const before = blocksBuilt(root);
      asked.push(ids);
      return () => {
        const after = blocksBuilt(root);
        batches.push({ after, before, ids });
      };
    },
    onMarkClick: () => {},
    onMarkHover: () => {},
    user: { color: "#0369a1", name: "alice" },
    ydoc,
  });
  return { asked, batches, building, root };
}

describe("a hold between two batches", () => {
  test("holds the build at the batch it holds at, and the build ends once it lets go", async () => {
    const update = await theDocumentAsAnUpdate();
    await withDomWindow(async (window) => {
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

      const first = await settled(
        "the build stopping at its hold after batch 2, or ending",
        Promise.race([holding.promise, building.then(() => "ended" as const)])
      );
      expect(first, "the build ended without ever stopping at the hold").toBe("held");
      const done = batches.flatMap((batch) => batch.ids);
      expect(told).toEqual(Array.from({ length: heldAt }, (_, index) => index + 1));
      expect(asked.length).toBe(heldAt);
      expect(batches.length).toBe(heldAt);
      expect(done.length).toBeLessThan(BLOCKS);
      expect(idsBuilt(root)).toEqual(done);
      await twentyTasks();
      expect(asked.length, "the build placed a batch while it was held").toBe(heldAt);
      expect(idsBuilt(root)).toEqual(done);

      letGo.resolve();
      const handle = await building;
      try {
        expect(blocksBuilt(root)).toBe(BLOCKS);
        expect(idsBuilt(root)).toEqual(asked.flat());
        expect(batches.length).toBeGreaterThan(heldAt);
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
      await endOfTask();
    });
  });
});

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
      const view = await settled("the build handing over its view", built.promise);
      const first = await settled(
        "the build's first batch landing, or the build ending",
        Promise.race([firstBatch.promise, building.then(() => "ended" as const)])
      );
      expect(first, "the build ended without a second batch").toBe("landed");

      view.focus();
      expect(root.ownerDocument.activeElement === view.dom, "the reader's focus went in").toBe(
        true
      );
      const box = view.dom.parentElement;
      expect(box?.classList.contains("milkdown"), "the editable stands in no box").toBe(true);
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

  test("keeps a caret move the browser has not yet reported when the next batch lands", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      let builtAtKey = 0;
      let end = -1;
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
      await endOfTask();
      expect(blocksBuilt(reader.root), "no batch landed after the reader's key").toBeGreaterThan(
        builtAtKey
      );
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

const CLICKED_AT = "Paragraph".length;

const COMPOSED = "日本";

const APPENDED = "appended-before-the-adoption";

const THEIRS = "Aardvark. ";

type Moment =
  | "as the next batch lands"
  | "in a task before the adoption"
  | "in the adoption's own task"
  | "in the cursors' own task";

interface Reader {
  readonly awareness: Awareness | undefined;
  readonly blocks: readonly (Y.XmlElement | Y.XmlText | Y.XmlHook)[];
  readonly building: Promise<ProofEditorHandle>;
  readonly fragment: Y.XmlFragment;
  readonly root: HTMLElement;
  readonly text: Text;
  readonly view: EditorView;
  waitForAction(): Promise<void>;
  readonly words: string;
  readonly ydoc: Y.Doc;
}

type Clicked = Pick<Reader, "root" | "text" | "view" | "ydoc">;

interface HeldBuild {
  readonly building: Promise<ProofEditorHandle>;
  readonly letGo: () => void;
  readonly root: HTMLElement;
  readonly view: EditorView;
}

interface HeldBuildOptions {
  readonly awareness?: Awareness;
  readonly behindEachHandBack?: (root: HTMLElement) => void;
  readonly onBatch: CreateProofEditorOptions["onBatch"];
  readonly resumesOn: (released: Promise<void>) => Promise<void>;
}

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
  const view = await settled("the held build handing over its view", built.promise);
  const first = await settled(
    "the held build stopping after its first batch, or ending",
    Promise.race([held.promise, building.then(() => "ended" as const)])
  );
  expect(first, "the build ended without stopping after its first batch").toBe("held");
  return { building, letGo: () => letGo.resolve(), root, view };
}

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
    awareness,
    blocks,
    building,
    fragment,
    root,
    text,
    view,
    waitForAction: () => settled(`the reader's act, ${moment}`, acted.promise),
    words,
    ydoc,
  };
}

async function theReaderClicksIn(view: EditorView): Promise<Text> {
  const focusTimer = theFocusTimerIn(() => view.focus());
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1 + CLICKED_AT)));
  focusTimer?.();
  await turn();
  expect(
    domObserverOf(view).queue.length,
    "a DOM change of the click waits in ProseMirror's queue for a timer of its own"
  ).toBe(0);
  return firstBlocksText(view);
}

const FOCUS_TIMER_MS = 20;

function theFocusTimerIn(focus: () => void): (() => void) | undefined {
  const arm = globalThis.setTimeout;
  let held: (() => void) | undefined;
  const timers = spyOn(globalThis, "setTimeout").mockImplementation(((
    callback: (...args: unknown[]) => void,
    delay?: number,
    ...args: unknown[]
  ) => {
    if (delay !== FOCUS_TIMER_MS || held !== undefined) return arm(callback, delay, ...args);
    held = () => callback(...args);
    return 0;
  }) as typeof setTimeout);
  try {
    focus();
  } finally {
    timers.mockRestore();
  }
  return held;
}

function firstBlocksText(view: EditorView): Text {
  const block = view.dom.querySelector("[data-block-id]");
  if (!block) throw new Error("the editor holds no first block");
  const walker = view.dom.ownerDocument.createTreeWalker(block, window.NodeFilter.SHOW_TEXT);
  for (let text = walker.nextNode(); text; text = walker.nextNode()) {
    if (text.parentElement?.isContentEditable === true) return text as Text;
  }
  throw new Error("the first block holds no text a caret can enter");
}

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

function theReaderPressesEnd(text: Text): number {
  const end = (text.textContent ?? "").length;
  text.ownerDocument.getSelection()?.collapse(text, end);
  return end;
}

function theBrowserPutsIn(text: Text, offset: number, characters: string): void {
  text.insertData(offset, characters);
  text.ownerDocument.getSelection()?.collapse(text, offset + characters.length);
}

function theReaderTypesTwoKeys(text: Text): void {
  theBrowserPutsIn(text, CLICKED_AT, "s");
  queueMicrotask(() => {
    const page = text.ownerDocument.getSelection();
    const at = page?.focusNode;
    if (at?.nodeType === 3) theBrowserPutsIn(at as Text, page?.focusOffset ?? 0, "t");
  });
}

function theReaderComposes(window: HappyWindow, view: EditorView, text: Text): void {
  view.dom.dispatchEvent(
    new window.CompositionEvent("compositionstart", { bubbles: true }) as unknown as Event
  );
  theBrowserPutsIn(text, CLICKED_AT, COMPOSED);
}

function theCompositionEnds(window: HappyWindow, view: EditorView): void {
  view.dom.dispatchEvent(
    new window.CompositionEvent("compositionend", { bubbles: true }) as unknown as Event
  );
}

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

function anotherPersonWritesAtTheStartOfTheFirstBlock(ydoc: Y.Doc): void {
  const theirs = new Y.Doc();
  Y.applyUpdate(theirs, Y.encodeStateAsUpdate(ydoc));
  const block = theirs.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
  (block.get(0) as Y.XmlText).insert(0, THEIRS);
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(theirs, Y.encodeStateVector(ydoc)));
}

function holds(view: EditorView, key: typeof ySyncPluginKey): boolean {
  return view.state.plugins.some((plugin) => plugin.spec.key === key);
}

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

function withAPage(row: (window: HappyWindow) => Promise<void>): Promise<void> {
  return withDomWindow((window) =>
    withStandIn(globalThis, "getComputedStyle", window.getComputedStyle.bind(window), () =>
      row(window)
    )
  );
}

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
      await reader.waitForAction();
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
      await reader.waitForAction();

      const handle = await reader.building;
      try {
        expect(adoptedAtTheKey, "the binding adopted before the reader's key").toBe(false);
        expect(holds(reader.view, ySyncPluginKey), "the binding never adopted").toBe(true);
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
      await reader.waitForAction();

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
      await reader.waitForAction();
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
        await reader.waitForAction();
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

describe("a focus of the editable while the build runs", () => {
  test("keeps a caret move made right after a focus when a batch is due at once", async () => {
    const update = await theDocumentAsAnUpdate();
    await withAPage(async (window) => {
      const reports = theBrowsersReports(window);
      const clock = createHeldClock();
      const ydoc = new Y.Doc();
      Y.applyUpdate(ydoc, update);
      const { building, letGo, view } = await startTheHeldBuild(window, ydoc, {
        onBatch: () => () => clock.spend(30),
        resumesOn: (released) => released.then(endOfTask),
      });
      const text = firstBlocksText(view);

      let end = -1;
      let handle: ProofEditorHandle | undefined;
      try {
        await withStandIn(globalThis, "setTimeout", clock.setTimeout, () =>
          withStandIn(globalThis, "clearTimeout", clock.clearTimeout, async () => {
            letGo();
            await turn();
            text.ownerDocument.getSelection()?.collapse(text, 0);
            view.focus();
            view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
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
            while (!finished && (await clock.runNext())) {}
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
        reports.holdBack();
        view.dom.blur();
        view.dom.focus();
        const text = firstBlocksText(view);
        text.ownerDocument.getSelection()?.collapse(text, 0);
        anotherPersonWritesAtTheStartOfTheFirstBlock(ydoc);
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

function withTheHeldClock(
  act: (everyHeldTimer: () => Promise<void>) => Promise<void>
): Promise<void> {
  const clock = createHeldClock();
  const everyHeldTimer = async (): Promise<void> => {
    while (await clock.runNext()) {}
  };
  return withStandIn(globalThis, "setTimeout", clock.setTimeout, () =>
    withStandIn(globalThis, "clearTimeout", clock.clearTimeout, () => act(everyHeldTimer))
  );
}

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
