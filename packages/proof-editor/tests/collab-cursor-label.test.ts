import { expect, spyOn, test } from "bun:test";
import { EditorState, Plugin } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, EditorView } from "@milkdown/kit/prose/view";
import type { Window } from "happy-dom";
import {
  absolutePositionToRelativePosition,
  prosemirrorToYXmlFragment,
  yCursorPluginKey,
  ySyncPlugin,
  ySyncPluginKey,
} from "y-prosemirror";
import { Awareness, applyAwarenessUpdate, encodeAwarenessUpdate } from "y-protocols/awareness";
import * as Y from "yjs";
import { collabCursorPlugin } from "../src/collab-cursor-plugin";
import { OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";

const INWARD = "proof-collab-cursor__label--inward";

const BOX_WIDTH = 350;
const LABEL_WIDTH = 60;

function rect(left: number, width: number): DOMRect {
  return {
    bottom: 20,
    height: 20,
    left,
    right: left + width,
    top: 0,
    width,
    x: left,
    y: 0,
  } as DOMRect;
}

/**
 * Runs `run` with every caret the editor draws laid out as a browser would, which happy-dom does
 * not: the caret's 2 px bar stands where `barAt` says for its peer's name, and its label,
 * `LABEL_WIDTH` wide, hangs from the bar's middle whichever way its class says. Every other
 * element keeps happy-dom's own answer.
 */
async function withCaretLayout(
  window: Window,
  barAt: Record<string, number>,
  run: () => Promise<void>
): Promise<void> {
  const prototype = window.HTMLElement.prototype;
  const own = Object.getOwnPropertyDescriptor(prototype, "getBoundingClientRect");
  const measure = prototype.getBoundingClientRect;
  const caretBar = (caret: Element) => {
    const name = caret.querySelector(".proof-collab-cursor__label")?.textContent ?? "";
    const left = barAt[name];
    if (left === undefined) throw new Error(`no layout for the caret of ${name}`);
    return left;
  };
  Object.defineProperty(prototype, "getBoundingClientRect", {
    configurable: true,
    value(this: Element) {
      if (this.classList.contains("proof-collab-cursor")) return rect(caretBar(this), 2);
      if (this.classList.contains("proof-collab-cursor__label") && this.parentElement !== null) {
        const middle = caretBar(this.parentElement) + 1;
        const inward = this.classList.contains(INWARD);
        return rect(inward ? middle - LABEL_WIDTH : middle, LABEL_WIDTH);
      }
      return measure.call(this);
    },
  });
  try {
    await run();
  } finally {
    if (own === undefined) Reflect.deleteProperty(prototype, "getBoundingClientRect");
    else Object.defineProperty(prototype, "getBoundingClientRect", own);
  }
}

function inward(view: EditorView, name: string): boolean {
  const label = Array.from(
    view.dom.querySelectorAll<HTMLElement>(".proof-collab-cursor__label")
  ).find((element) => element.textContent === name);
  if (label === undefined) throw new Error(`the editor draws no caret of ${name}`);
  return label.classList.contains(INWARD);
}

// y-prosemirror queues its document and awareness updates in 0 ms timeouts. A timeout queued
// now runs after those tasks, including the ones its last update queued before teardown.
// No fake clock can stand in: the task is y-prosemirror's own.
function queuedSoFar(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

async function yieldUntil(drawn: () => boolean, what: string): Promise<void> {
  for (let task = 0; !drawn(); task++) {
    if (task > 100) throw new Error(`y-prosemirror never drew ${what}`);
    await queuedSoFar();
  }
}

/** The next animation frame, which the labels are decided in. */
async function nextFrame(window: Window): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  window.requestAnimationFrame(() => resolve());
  await promise;
}

// Upstream's label hangs from a collaborator's caret toward the line's end. With the caret near a
// line's end it passed the end of the box the editor scrolls in, and the box scrolled sideways
// while the caret stood there. Here bob's caret stands 20 px from the end of a 350 px box and
// carol's 100 px from its start, where the label fits either way; then the two swap, and each
// label is decided again. In a box of 80 px, a label with room on neither side keeps upstream's
// way, and one with room behind its caret hangs back. And a label is decided again when its box
// resizes, with no caret moved: bob's, hanging back 20 px from a 350 px box's end, hangs toward
// the line's end once the box is 700 px wide.
test("a caret label that would pass the end of its box hangs back from the caret where it fits, and is decided again when its box resizes", async () => {
  const { parseMarkdown, schema } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  prosemirrorToYXmlFragment(
    parseMarkdown(
      [
        "A plain statement whose line runs to the end of its box.",
        ...Array(9_999).fill("A paragraph."),
      ].join("\n\n")
    ),
    fragment
  );
  const awareness = new Awareness(ydoc);
  const bob = new Awareness(new Y.Doc());
  const carol = new Awareness(new Y.Doc());
  bob.setLocalStateField("user", { color: "#b45309", name: "bob" });
  carol.setLocalStateField("user", { color: "#0369a1", name: "carol" });
  const barAt: Record<string, number> = { bob: BOX_WIDTH - 20, carol: 100 };
  let boxWidth = BOX_WIDTH;
  // Each `ResizeObserver` the editor makes, kept as a call of its callback with itself, which
  // the resize step makes as the browser would once a box it watches resized: happy-dom lays
  // nothing out, so no box of it ever resizes.
  const resizes: (() => void)[] = [];
  const KeptResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      resizes.push(() => callback([], this));
    }
    disconnect(): void {}
    observe(): void {}
    unobserve(): void {}
  };
  try {
    await withDomWindow(async (window) => {
      // happy-dom gives no element overflow's initial value, and a box is found by its overflow.
      const sheet = window.document.createElement("style");
      sheet.textContent = "* { overflow-x: visible; }";
      window.document.head.appendChild(sheet);
      const box = window.document.createElement("div");
      box.style.overflowX = "auto";
      window.document.body.appendChild(box);
      Object.defineProperties(box, {
        clientLeft: { value: 0 },
        clientWidth: { get: () => boxWidth },
        getBoundingClientRect: { value: () => rect(0, boxWidth) },
        scrollLeft: { value: 0 },
      });
      // Made before the view, which makes its observer as its plugins' views start.
      Object.defineProperty(window, "ResizeObserver", {
        configurable: true,
        value: KeptResizeObserver,
      });
      await withCaretLayout(window, barAt, async () => {
        const view = new EditorView(box as unknown as HTMLElement, {
          state: EditorState.create({
            plugins: [ySyncPlugin(fragment), collabCursorPlugin(awareness)],
            schema,
          }),
        });
        const putCarets = async (carets: [Awareness, number][]) => {
          const { mapping } = ySyncPluginKey.getState(view.state).binding;
          for (const [peer, at] of carets) {
            const position = absolutePositionToRelativePosition(at, fragment, mapping);
            peer.setLocalStateField("cursor", { anchor: position, head: position });
            applyAwarenessUpdate(awareness, encodeAwarenessUpdate(peer, [peer.clientID]), "peer");
          }
          await yieldUntil(() => {
            const drawn: DecorationSet | undefined = yCursorPluginKey.getState(view.state);
            return carets.every(
              ([peer, at]) =>
                drawn?.find(at, at, (spec) => spec.key === String(peer.clientID)).length === 1
            );
          }, "the carets where they were put");
          await nextFrame(window);
        };
        try {
          await yieldUntil(
            () => ySyncPluginKey.getState(view.state).binding.mapping.size > 0,
            "the shared document"
          );
          const textEnd = view.state.doc.content.size - 1;

          await putCarets([
            [bob, textEnd],
            [carol, 10],
          ]);
          expect(
            inward(view, "bob"),
            "bob's label, 20 px from the box's end, still hangs toward the line's end"
          ).toBe(true);
          expect(
            inward(view, "carol"),
            "carol's label, with room ahead of it, hangs back from her caret"
          ).toBe(false);

          barAt.bob = 100;
          barAt.carol = BOX_WIDTH - 20;
          await putCarets([
            [bob, 10],
            [carol, textEnd],
          ]);
          expect(
            inward(view, "bob"),
            "bob's label still hangs back after his caret moved away from the box's end"
          ).toBe(false);
          expect(
            inward(view, "carol"),
            "carol's label, moved 20 px from the box's end, still hangs toward the line's end"
          ).toBe(true);

          boxWidth = 80;
          barAt.bob = 59;
          barAt.carol = 29;
          await putCarets([
            [bob, 20],
            [carol, 30],
          ]);
          expect(
            inward(view, "carol"),
            "carol's label, with room on neither side of her caret, hangs back past the box's start"
          ).toBe(false);
          expect(
            inward(view, "bob"),
            "bob's label, with room behind his caret in the 80 px box, still hangs toward its end"
          ).toBe(true);

          boxWidth = BOX_WIDTH;
          barAt.bob = BOX_WIDTH - 20;
          await putCarets([[bob, textEnd]]);
          expect(
            inward(view, "bob"),
            "bob's label, 20 px from the 350 px box's end, still hangs toward the line's end"
          ).toBe(true);
          boxWidth = 2 * BOX_WIDTH;
          for (const resize of resizes) resize();
          await nextFrame(window);
          expect(
            inward(view, "bob"),
            "bob's label still hangs back after the box widened to 700 px around his caret"
          ).toBe(false);

          // One changed paragraph must not search the whole editor for its peer labels.
          expect(view.state.doc.childCount).toBe(10_000);
          barAt.bob = 2 * BOX_WIDTH - 20;
          const queries = spyOn(view.dom, "querySelectorAll");
          try {
            const pos = view.state.doc.resolve(0).posAtIndex(4_999) + 1;
            view.dispatch(view.state.tr.insertText("x", pos));
            await nextFrame(window);
            expect(view.state.doc.child(4_999).textContent).toBe("xA paragraph.");
            expect(
              queries.mock.calls.filter(([selector]) => selector === ".proof-collab-cursor__label")
            ).toHaveLength(0);
          } finally {
            queries.mockRestore();
          }
          expect(inward(view, "bob")).toBe(true);
        } finally {
          // y-prosemirror hands each awareness change it hears to the view in a 0 ms timeout it
          // queues (`setMeta`), and runs it on a view even once that view is destroyed. In CI one
          // such task ran after the view was gone (`this.docView` null in prosemirror-view's
          // `updateStateInner`), and one after this window was gone (`document is not defined`).
          // So the case yields to every task queued so far first while the view still lives,
          // then once more after the view is gone, while this window is still the document.
          await queuedSoFar();
          view.destroy();
          await queuedSoFar();
        }
      });
    });
  } finally {
    awareness.destroy();
    bob.destroy();
    carol.destroy();
  }
}, 90_000);

test("a peer caret inside a hidden block reads no box on remote updates", async () => {
  const { parseMarkdown, schema } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  prosemirrorToYXmlFragment(parseMarkdown("Visible words\n\nHidden words\n"), fragment);
  const awareness = new Awareness(ydoc);
  const peerDoc = new Y.Doc();
  const peer = new Awareness(peerDoc);
  peer.setLocalStateField("user", { color: "#b45309", name: "bob" });
  // Draw the second block as the outliner's node decoration does, so its caret and label both
  // have a hidden ancestor even as y-prosemirror redraws them on each awareness update.
  const hiddenBlock = new Plugin({
    props: {
      decorations(state) {
        const from = state.doc.firstChild?.nodeSize;
        const block = from === undefined ? null : state.doc.nodeAt(from);
        return from === undefined || block === null
          ? null
          : DecorationSet.create(state.doc, [
              Decoration.node(from, from + block.nodeSize, {
                hidden: "until-found",
                [OUTLINE_HIDDEN_ATTR]: "",
              }),
            ]);
      },
    },
  });
  try {
    await withDomWindow(async (window) => {
      const root = window.document.body.appendChild(window.document.createElement("div"));
      await withCaretLayout(window, { bob: BOX_WIDTH - 20 }, async () => {
        const view = new EditorView(root as unknown as HTMLElement, {
          state: EditorState.create({
            plugins: [ySyncPlugin(fragment), collabCursorPlugin(awareness), hiddenBlock],
            schema,
          }),
        });
        const prototype = window.HTMLElement.prototype;
        const measure = prototype.getBoundingClientRect;
        const boxes: Element[] = [];
        Object.defineProperty(prototype, "getBoundingClientRect", {
          configurable: true,
          value(this: Element) {
            boxes.push(this);
            return measure.call(this);
          },
        });
        const putCaret = async (at: number) => {
          boxes.length = 0;
          const { mapping } = ySyncPluginKey.getState(view.state).binding;
          const position = absolutePositionToRelativePosition(at, fragment, mapping);
          peer.setLocalStateField("cursor", { anchor: position, head: position });
          applyAwarenessUpdate(awareness, encodeAwarenessUpdate(peer, [peer.clientID]), "peer");
          await yieldUntil(() => {
            const drawn: DecorationSet | undefined = yCursorPluginKey.getState(view.state);
            return drawn?.find(at, at, (spec) => spec.key === String(peer.clientID)).length === 1;
          }, "the peer caret");
          await nextFrame(window);
        };
        try {
          await yieldUntil(
            () => ySyncPluginKey.getState(view.state).binding.mapping.size > 0,
            "the shared document"
          );
          await putCaret(2);
          expect(boxes.some((element) => element.classList.contains("proof-collab-cursor"))).toBe(
            true
          );
          const hidden = view.dom.querySelector(`[${OUTLINE_HIDDEN_ATTR}]`);
          if (hidden === null) throw new Error("the second paragraph is not hidden");
          for (const at of [view.state.doc.content.size - 2, view.state.doc.content.size - 3]) {
            await putCaret(at);
            expect(hidden.querySelector(".proof-collab-cursor__label")?.textContent).toBe("bob");
            expect(boxes.filter((element) => hidden.contains(element)).length).toBe(0);
            expect(inward(view, "bob")).toBe(false);
          }
        } finally {
          Object.defineProperty(prototype, "getBoundingClientRect", {
            configurable: true,
            value: measure,
          });
          await queuedSoFar();
          view.destroy();
          await queuedSoFar();
        }
      });
    });
  } finally {
    awareness.destroy();
    peer.destroy();
    peerDoc.destroy();
    ydoc.destroy();
  }
});
