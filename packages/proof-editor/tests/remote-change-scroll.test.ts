// Another person's change and the reader's caret. y-prosemirror's binding draws each change
// that reaches the shared document (`_typeChanged`, `y-prosemirror/src/plugins/sync-plugin.js`)
// and, where the reader's selection stood on the screen, asks the view to scroll it back into
// view (`tr.scrollIntoView()`), so a change above the caret cannot carry the caret off the
// screen. Finding out whether it stood there lays the page out (`_isLocalCursorInView` reads
// the selection's client rects), and so does the scroll (`coordsAtPos`): two forced layouts for
// each change, which on a 65,533-element document queued a burst of another person's typing
// behind them, seconds a keystroke (`e2e/large-document-cost.e2e.ts` in Dispatch).
//
// The root patch `patches/y-prosemirror@1.3.7.patch` asks neither for a change that lies wholly
// in top-level blocks after the one holding the reader's selection: the blocks above the
// reader's do not move for it, so neither does the caret. Every other change keeps upstream's
// check and scroll. Bun's lib0 reads as no browser (`lib0/environment`'s `isBrowser`), where
// `_isLocalCursorInView` measures nothing, and happy-dom's editor never holds the focus, so these
// rows stand in for both answers: the editor has the focus, and the caret stands on the screen.
import { expect, spyOn, test } from "bun:test";
import { EditorState, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, ySyncPlugin, ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";

import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";

/** The blocks of the shared document: one paragraph each. */
const BLOCKS = 10_000;
/** The reader's caret stands in this block, at the end of its words. */
const READERS_BLOCK = 5_000;

const FRAGMENT = "prosemirror";

/** What each change another person made asked the editor for. */
type RemoteChange = { scrolled: boolean; layoutReads: number };

/** Runs `run` with an editor bound to a shared document of `BLOCKS` paragraphs, the reader's
 *  caret at the end of block `READERS_BLOCK`, and `edit(index, at, text)` standing for another
 *  person writing `text` into block `index` at offset `at` (`"end"` for the end of its words). */
async function withReaderAndPeer(
  run: (peer: {
    edit: (index: number, at: number | "end", text: string) => RemoteChange;
    view: EditorView;
  }) => void
): Promise<void> {
  const { parseMarkdown, schema } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment(FRAGMENT);
  prosemirrorToYXmlFragment(
    parseMarkdown(
      Array.from({ length: BLOCKS }, (_, index) => `Paragraph ${index + 1}.`).join("\n\n")
    ),
    fragment
  );
  const peer = new Y.Doc();
  Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
  const remote: boolean[] = [];
  const watch = new Plugin({
    filterTransaction: (tr) => {
      if (tr.getMeta(ySyncPluginKey)?.isChangeOrigin) remote.push(tr.scrolledIntoView);
      return true;
    },
  });
  await withDomWindow(async (window) => {
    const box = window.document.createElement("div");
    window.document.body.appendChild(box);
    const view = new EditorView(box as unknown as HTMLElement, {
      state: EditorState.create({ plugins: [ySyncPlugin(fragment), watch], schema }),
    });
    try {
      // y-prosemirror draws the shared document in a task it queues (`setTimeout(0)`), and a
      // 0 ms timeout set now runs after it. No fake clock can stand in: the task is y-prosemirror's.
      for (let task = 0; view.state.doc.childCount !== BLOCKS; task++) {
        if (task > 100) throw new Error("y-prosemirror never drew the shared document");
        const { promise, resolve } = Promise.withResolvers<void>();
        setTimeout(resolve, 0);
        await promise;
      }
      const readersBlockEnd = view.state.doc.resolve(0).posAtIndex(READERS_BLOCK + 1) - 1;
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, readersBlockEnd))
      );
      const binding = ySyncPluginKey.getState(view.state).binding;
      spyOn(view, "hasFocus").mockReturnValue(true);
      const inView = spyOn(binding, "_isLocalCursorInView").mockReturnValue(true);
      const edit = (index: number, at: number | "end", text: string): RemoteChange => {
        const words = (peer.getXmlFragment(FRAGMENT).get(index) as Y.XmlElement).get(
          0
        ) as Y.XmlText;
        words.insert(at === "end" ? words.length : at, text);
        remote.length = 0;
        inView.mockClear();
        Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(ydoc)), "peer");
        expect(remote, "the editor drew the change in one transaction").toHaveLength(1);
        return { scrolled: remote[0] === true, layoutReads: inView.mock.calls.length };
      };
      run({ edit, view });
    } finally {
      view.destroy();
    }
  });
}

test("a change below the reader's block, in a 10,000-block document, reads no layout and scrolls nowhere", async () => {
  await withReaderAndPeer(({ edit, view }) => {
    const caret = view.state.selection.head;
    expect(edit(9_000, "end", " Bob's words.")).toEqual({ scrolled: false, layoutReads: 0 });
    expect(view.state.doc.child(9_000).textContent).toBe("Paragraph 9001. Bob's words.");
    // A change at the start of the block right after the reader's own is below it too.
    expect(edit(READERS_BLOCK + 1, 0, "Bob ")).toEqual({ scrolled: false, layoutReads: 0 });
    expect(view.state.selection.head, "the caret stays where the reader left it").toBe(caret);
  });
});

test("a change above the reader's caret, or in the reader's own block, is still scrolled back into view", async () => {
  await withReaderAndPeer(({ edit, view }) => {
    expect(edit(1_000, "end", " Bob's words.")).toEqual({ scrolled: true, layoutReads: 1 });
    expect(view.state.doc.child(1_000).textContent).toBe("Paragraph 1001. Bob's words.");
    expect(edit(READERS_BLOCK, 0, "Bob ")).toEqual({ scrolled: true, layoutReads: 1 });
    expect(view.state.doc.child(READERS_BLOCK).textContent).toBe("Bob Paragraph 5001.");
    const { $head } = view.state.selection;
    expect(
      [$head.index(0), $head.parentOffset],
      "the caret moved along with the words written in front of it"
    ).toEqual([READERS_BLOCK, "Bob Paragraph 5001.".length]);
  });
});
