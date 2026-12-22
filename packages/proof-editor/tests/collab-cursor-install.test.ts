import { expect, test } from "bun:test";
import { EditorState, TextSelection } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import {
  absolutePositionToRelativePosition,
  initProseMirrorDoc,
  prosemirrorToYXmlFragment,
  yCursorPluginKey,
  ySyncPlugin,
} from "y-prosemirror";
import { Awareness, applyAwarenessUpdate, encodeAwarenessUpdate } from "y-protocols/awareness";
import * as Y from "yjs";
import { collabCursorPlugin } from "../src/collab-cursor-plugin";
import { createHeadlessProof } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { withDomWindow } from "./dom-window";

const PEER_CARET = ".proof-collab-cursor";
const PEER_LABEL = ".proof-collab-cursor__label";

/**
 * Makes an editor of a shared one-line document, its own caret at the line's start and bob's
 * caret there too, with no plugin yet that draws peers' carets, over a binding that adopted a
 * document already built (`./progressive-build.ts`), so nothing redraws the editor after the
 * install. Then it installs that plugin by a reconfigure of the running view, as `./lib.ts` does
 * (`installCollabCursorsWhenReady`), and runs `run` just after that update. `focused` says
 * whether the editor holds the focus then.
 */
async function withBobOnTheCaret(
  focused: boolean,
  run: (view: EditorView) => Promise<void>
): Promise<void> {
  const { parseMarkdown, schema } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  prosemirrorToYXmlFragment(parseMarkdown("A statement two readers edit.\n"), fragment);
  const awareness = new Awareness(ydoc);
  const bob = new Awareness(new Y.Doc());
  bob.setLocalStateField("user", { color: "#b45309", name: "bob" });
  try {
    await withDomWindow(async (window) => {
      const mount = window.document.createElement("div");
      window.document.body.append(mount);
      const { doc, mapping } = initProseMirrorDoc(fragment, schema);
      const view = new EditorView(mount as unknown as HTMLElement, {
        state: EditorState.create({ doc, plugins: [ySyncPlugin(fragment, { mapping })], schema }),
      });
      try {
        if (focused) view.focus();
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
        const caret = absolutePositionToRelativePosition(1, fragment, mapping);
        bob.setLocalStateField("cursor", { anchor: caret, head: caret });
        applyAwarenessUpdate(awareness, encodeAwarenessUpdate(bob, [bob.clientID]), "peer");
        expect(view.hasFocus(), "the editor's focus is not as the case sets it").toBe(focused);
        view.updateState(
          view.state.reconfigure({
            plugins: view.state.plugins.concat(collabCursorPlugin(awareness)),
          })
        );
        await run(view);
      } finally {
        // y-prosemirror runs each awareness task it queued (`setTimeout(0)`) on a view even once
        // that view is destroyed, and a 0 ms timer set now runs after every task queued so far:
        // so each runs while the view still lives, and once more after it is gone, while this
        // window is still the document. No fake clock can stand in: the tasks are y-prosemirror's.
        await endOfTask();
        view.destroy();
        await endOfTask();
      }
    });
  } finally {
    awareness.destroy();
    bob.destroy();
  }
}

// A peer's caret is a non-editable widget, and with the local caret beside it Chromium drops or
// misplaces the reader's keys: an End pressed there moved the caret past the widget rather than
// to the line's end. The plugin leaves out of a focused editor a peer's caret on its own, and the
// update that installs the plugin into a running editor decides that before the plugin has a
// view to ask about the focus.
test("the update that installs peers' carets into a focused editor draws none on its caret", async () => {
  await withBobOnTheCaret(true, async (view) => {
    expect(
      yCursorPluginKey.getState(view.state)?.find().length,
      "the installed plugin's state holds no caret of bob's to leave out"
    ).toBe(1);
    expect(
      view.dom.querySelectorAll(PEER_CARET).length,
      "bob's caret was drawn on the caret of the focused editor"
    ).toBe(0);
  });
});

// A blur dispatches no transaction, and y-prosemirror's focusout republishes no cursor of an
// editor whose install published none, so the focused editor's decorations, which leave bob's
// caret out, would stand after the blur until something else redraws them.
test("an editor focused when peers' carets are installed draws a peer's caret on its selection once it loses the focus", async () => {
  await withBobOnTheCaret(true, async (view) => {
    expect(
      view.dom.querySelectorAll(PEER_CARET).length,
      "bob's caret was drawn before the blur"
    ).toBe(0);
    (view.dom as HTMLElement).blur();
    expect(view.hasFocus(), "the blur left the editor its focus").toBe(false);
    // The plugin's focusout listener asks for the redraw in a microtask.
    await Promise.resolve();
    expect(
      view.dom.querySelector(PEER_LABEL)?.textContent,
      "the editor that lost the focus drew no caret of bob's on its selection"
    ).toBe("bob");
  });
});

// An unfocused editor has no caret of its own on the page, only a stale selection, so it draws
// every peer, one on that selection too, once the plugin's first view is made.
test("an unfocused editor draws a peer's caret on its selection once peers' carets are installed", async () => {
  await withBobOnTheCaret(false, async (view) => {
    // The plugin's first view, made at the end of the install's update, asks for the redraw in a
    // microtask.
    await Promise.resolve();
    expect(
      view.dom.querySelector(PEER_LABEL)?.textContent,
      "the unfocused editor drew no caret of bob's on its selection"
    ).toBe("bob");
  });
});
