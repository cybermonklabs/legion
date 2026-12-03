import { expect, test } from "bun:test";
import { EditorState, TextSelection } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import {
  absolutePositionToRelativePosition,
  initProseMirrorDoc,
  prosemirrorToYXmlFragment,
  ySyncPlugin,
} from "y-prosemirror";
import { Awareness, applyAwarenessUpdate, encodeAwarenessUpdate } from "y-protocols/awareness";
import * as Y from "yjs";
import { collabCursorPlugin } from "../src/collab-cursor-plugin";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";

const PEER_CARET = ".proof-collab-cursor";
const PEER_LABEL = ".proof-collab-cursor__label";

/**
 * Runs `run` with an editor of a shared one-line document, its own caret at the line's start and
 * bob's caret there too, before any plugin draws peers' carets: the editor as `./lib.ts` has it
 * when it installs that plugin (`installCollabCursorsWhenReady`), by a reconfigure of the
 * running view, over a binding that adopted a document already built (`./progressive-build.ts`),
 * so nothing redraws the editor after that update. `focused` says whether the editor holds the
 * focus then.
 */
async function withBobOnTheCaret(
  focused: boolean,
  run: (view: EditorView, install: () => void) => Promise<void>
): Promise<void> {
  const { parseMarkdown, schema } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  prosemirrorToYXmlFragment(parseMarkdown("A statement two readers edit.\n"), fragment);
  const awareness = new Awareness(ydoc);
  const bob = new Awareness(new Y.Doc());
  bob.setLocalStateField("user", { color: "#b45309", name: "bob" });
  await withDomWindow(async (window) => {
    const mount = window.document.createElement("div");
    window.document.body.append(mount);
    const { doc, mapping } = initProseMirrorDoc(fragment, schema);
    const view = new EditorView(mount as unknown as HTMLElement, {
      state: EditorState.create({ doc, plugins: [ySyncPlugin(fragment, { mapping })], schema }),
    });
    // y-prosemirror hands each awareness change to the view in a task it queues
    // (`setTimeout(0)`), and runs it on a view even once that view is destroyed: a 0 ms timeout
    // set now runs after every task queued so far. No fake clock can stand in: the task is
    // y-prosemirror's own.
    const queuedSoFar = () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      return promise;
    };
    try {
      if (focused) view.focus();
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
      const caret = absolutePositionToRelativePosition(1, fragment, mapping);
      bob.setLocalStateField("cursor", { anchor: caret, head: caret });
      applyAwarenessUpdate(awareness, encodeAwarenessUpdate(bob, [bob.clientID]), "peer");
      expect(view.hasFocus(), "the editor's focus is not as the case sets it").toBe(focused);
      await run(view, () =>
        view.updateState(
          view.state.reconfigure({
            plugins: view.state.plugins.concat(collabCursorPlugin(awareness)),
          })
        )
      );
    } finally {
      // So every awareness task queued so far runs while the view still lives, and once more
      // after it is gone, while this window is still the document.
      await queuedSoFar();
      view.destroy();
      await queuedSoFar();
    }
  });
}

// A peer's caret is a non-editable widget, and with the local caret beside it Chromium drops or
// misplaces the reader's keys: an End pressed there moved the caret past the widget rather than
// to the line's end. The plugin leaves out of a focused editor a peer's caret on its own, and the
// update that installs the plugin into a running editor decides that before the plugin has a
// view to ask about the focus.
test("the update that installs peers' carets into a focused editor draws none on its caret", async () => {
  await withBobOnTheCaret(true, async (view, install) => {
    install();
    expect(
      view.dom.querySelectorAll(PEER_CARET).length,
      "bob's caret was drawn on the caret of the focused editor"
    ).toBe(0);
  });
});

// An unfocused editor has no caret of its own on the page, only a stale selection, so it draws
// every peer, one on that selection too, once the plugin's view is made.
test("an unfocused editor draws a peer's caret on its selection once peers' carets are installed", async () => {
  await withBobOnTheCaret(false, async (view, install) => {
    install();
    // The plugin's view, made at the end of that update, asks for the redraw in a microtask.
    await Promise.resolve();
    expect(
      view.dom.querySelector(PEER_LABEL)?.textContent,
      "the unfocused editor drew no caret of bob's on its selection"
    ).toBe("bob");
  });
});
