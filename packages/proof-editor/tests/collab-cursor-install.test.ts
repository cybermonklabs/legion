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

test("an editor focused when peers' carets are installed draws a peer's caret on its selection once it loses the focus", async () => {
  await withBobOnTheCaret(true, async (view) => {
    expect(
      view.dom.querySelectorAll(PEER_CARET).length,
      "bob's caret was drawn before the blur"
    ).toBe(0);
    (view.dom as HTMLElement).blur();
    expect(view.hasFocus(), "the blur left the editor its focus").toBe(false);
    await Promise.resolve();
    expect(
      view.dom.querySelector(PEER_LABEL)?.textContent,
      "the editor that lost the focus drew no caret of bob's on its selection"
    ).toBe("bob");
  });
});

test("an unfocused editor draws a peer's caret on its selection once peers' carets are installed", async () => {
  await withBobOnTheCaret(false, async (view) => {
    await Promise.resolve();
    expect(
      view.dom.querySelector(PEER_LABEL)?.textContent,
      "the unfocused editor drew no caret of bob's on its selection"
    ).toBe("bob");
  });
});
