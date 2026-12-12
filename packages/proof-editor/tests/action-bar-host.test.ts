import { expect, test } from "bun:test";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { Window as HappyWindow } from "happy-dom";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { placeActionBar, setActionBarHost } from "../src/action-bar-host";
import { constructProofEditor, type MarkAction } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";

// Identity is asserted as a boolean throughout, so a failure prints no DOM tree.

const SENTENCE = "The quick brown fox";
// "quick brown" inside the paragraph "The quick brown fox" (the paragraph opens at 0, text at 1).
const RANGE = { from: 5, to: 16 };

function select(view: EditorView, from: number, to: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

/** Every selection bar on the page, in document order. */
function bars(): HTMLElement[] {
  return [...document.querySelectorAll<HTMLElement>(".dispatch-action-bar")];
}

/** The button of `bar` that reads `label`. */
function barButton(bar: HTMLElement, label: string): HTMLButtonElement {
  const button = [...bar.querySelectorAll("button")].find((one) => one.textContent === label);
  if (button === undefined) throw new Error(`the bar offers no ${label}`);
  return button;
}

/** The ids of the comment marks over the document's text. */
function commentIds(view: EditorView): unknown[] {
  const ids: unknown[] = [];
  view.state.doc.descendants((node) => {
    for (const mark of node.marks) {
      if (mark.type.name === "proofComment") ids.push(mark.attrs.id);
    }
    return true;
  });
  return ids;
}

/** Changes the editor's plugin set, as the binding's adoption and a host's own plugin do, which
 *  destroys the bar's controller and builds the next one. */
function rebuildPluginViews(view: EditorView): void {
  view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins, new Plugin({})] }));
}

/** An editor of `SENTENCE` constructed in a fresh element of the page and not yet bound, with the
 *  view its construction handed over. */
async function constructed(window: HappyWindow) {
  const { parseMarkdown } = await createHeadlessProof({});
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(SENTENCE), ydoc.getXmlFragment("prosemirror"));
  const root = window.document.body.appendChild(
    window.document.createElement("div")
  ) as unknown as HTMLElement;
  let view: EditorView | undefined;
  const construction = await constructProofEditor(root, {
    beforeBuild: (built) => {
      view = built;
    },
    heatMapMode: "hidden",
    onMarkClick: () => {},
    onMarkHover: () => {},
    user: { color: "#0369a1", name: "alice" },
    ydoc,
  });
  if (view === undefined) throw new Error("the construction never handed its view over");
  return { construction, view };
}

test("the same bar moves into the host's element and back beside the editable, to the place it left", async () => {
  await withMarksEditor(SENTENCE, ({ handle, view }) => {
    const box = view.dom.parentElement;
    const [bar] = bars();
    if (bar === undefined || box === null) throw new Error("the editor drew no bar");
    expect(bar.parentElement === box).toBe(true);
    const after = bar.nextSibling;
    const host = document.body.appendChild(document.createElement("div"));

    handle.setActionBarHost(host);
    expect(bars()).toHaveLength(1);
    expect(bars()[0] === bar).toBe(true);
    expect(bar.parentElement === host).toBe(true);
    // A control the box takes while the bar is away stands after the bar's place, as it would
    // had the bar never left.
    const later = box.appendChild(document.createElement("button"));

    handle.setActionBarHost(null);
    expect(bars()).toHaveLength(1);
    expect(bars()[0] === bar).toBe(true);
    expect(bar.parentElement === box).toBe(true);
    expect(bar.nextSibling === (after ?? later)).toBe(true);
    expect([...box.childNodes].filter((node) => node.nodeType === node.COMMENT_NODE)).toHaveLength(
      0
    );

    handle.setActionBarHost(host);
    expect(bars()).toHaveLength(1);
    expect(bars()[0] === bar).toBe(true);
    expect(bar.parentElement === host).toBe(true);
  });
});

test("the bar in the host's element acts on the editor's selection, and its action in flight outlives a release, a new host and a rebuild", async () => {
  const actions: MarkAction[] = [];
  const answer = Promise.withResolvers<void>();
  await withMarksEditor(
    SENTENCE,
    async ({ handle, view }) => {
      const host = document.body.appendChild(document.createElement("div"));
      handle.setActionBarHost(host);
      select(view, RANGE.from, RANGE.to);
      const [bar] = bars();
      if (bar === undefined) throw new Error("the editor drew no bar");
      expect(bar.parentElement === host).toBe(true);

      barButton(bar, "Comment").click();
      expect(actions.map((action) => action.kind)).toEqual(["comment"]);
      const written = commentIds(view);
      expect(written).toHaveLength(1);

      handle.setActionBarHost(null);
      handle.setActionBarHost(host);
      expect(bars()[0] === bar).toBe(true);
      rebuildPluginViews(view);
      // A rebuilt controller uses the host the view keeps.
      expect(bars()).toHaveLength(1);
      expect(bars()[0]?.parentElement === host).toBe(true);
      expect(handle.view === view).toBe(true);
      expect({ from: view.state.selection.from, to: view.state.selection.to }).toEqual(RANGE);

      // The action already in flight still settles on the same view, and its mark stays.
      answer.resolve();
      await answer.promise;
      expect(commentIds(view)).toEqual(written);
      expect(actions).toHaveLength(1);
    },
    {
      onMarkAction: (action) => {
        actions.push(action);
        return answer.promise;
      },
    }
  );
});

test("a host named on the construction holds the bar through the binding and every rebuild after it, and null puts it back", async () => {
  await withDomWindow(async (window) => {
    const { construction, view } = await constructed(window);
    const host = document.body.appendChild(document.createElement("div"));
    try {
      construction.setActionBarHost(host);
      expect(bars()).toHaveLength(1);
      expect(bars()[0]?.parentElement === host).toBe(true);

      const handle = await construction.bind();
      expect(handle.view === view).toBe(true);
      expect(bars()).toHaveLength(1);
      expect(bars()[0]?.parentElement === host).toBe(true);

      rebuildPluginViews(view);
      expect(bars()).toHaveLength(1);
      expect(bars()[0]?.parentElement === host).toBe(true);

      handle.setActionBarHost(null);
      expect(bars()).toHaveLength(1);
      expect(bars()[0]?.parentElement === view.dom.parentElement).toBe(true);
      expect(host.childNodes).toHaveLength(0);
    } finally {
      await construction.destroy();
    }
  });
});

test("an editor torn down takes its bar out of the host's element, and its handle hosts nothing after", async () => {
  await withDomWindow(async (window) => {
    const { construction } = await constructed(window);
    const handle = await construction.bind();
    const host = document.body.appendChild(document.createElement("div"));
    handle.setActionBarHost(host);
    expect(host.querySelectorAll(".dispatch-action-bar")).toHaveLength(1);

    await handle.destroy();
    expect(bars()).toHaveLength(0);
    expect(host.childNodes).toHaveLength(0);
    handle.setActionBarHost(host);
    expect(host.childNodes).toHaveLength(0);
  });
});

test("a placement's answer takes out its own bar alone, and the host moves every bar the view has placed", async () => {
  await withDomWindow(() => {
    const box = document.body.appendChild(document.createElement("div"));
    const dom = box.appendChild(document.createElement("div"));
    // `placeActionBar` and `setActionBarHost` read the view's editable and nothing else of it.
    const view = { dom } as unknown as EditorView;
    const first = document.createElement("div");
    const second = document.createElement("div");
    const unplaceFirst = placeActionBar(view, first);
    placeActionBar(view, second);
    expect(first.parentNode === box && second.parentNode === box).toBe(true);

    const host = document.body.appendChild(document.createElement("div"));
    setActionBarHost(view, host);
    expect(host.children).toHaveLength(2);
    expect(host.children[0] === first && host.children[1] === second).toBe(true);

    unplaceFirst();
    expect(first.isConnected).toBe(false);
    expect(host.children).toHaveLength(1);
    expect(host.children[0] === second).toBe(true);

    setActionBarHost(view, null);
    expect(host.childNodes).toHaveLength(0);
    expect(box.childNodes).toHaveLength(2);
    expect(box.childNodes[0] === dom && box.childNodes[1] === second).toBe(true);
  });
});
