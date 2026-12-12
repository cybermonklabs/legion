import { expect, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { Window as HappyWindow } from "happy-dom";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { placeActionBar, setActionBarHost, takeActionBarFocus } from "../src/action-bar-host";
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

interface ButtonState {
  connected: boolean;
  disabled: boolean;
  exposed: boolean;
  tabIndex: number;
  visible: boolean;
}

/** Visibility and keyboard reachability at the moment a rebuilt button receives focus. */
function buttonState(button: HTMLButtonElement): ButtonState {
  let visible = true;
  for (
    let element: HTMLElement | null = button;
    element !== null;
    element = element.parentElement
  ) {
    const style = window.getComputedStyle(element);
    if (
      style.display === "none" ||
      style.visibility === "hidden" ||
      style.visibility === "collapse"
    ) {
      visible = false;
    }
  }
  return {
    connected: button.isConnected,
    disabled: button.disabled,
    exposed: button.closest('[hidden], [inert], [aria-hidden="true"]') === null,
    tabIndex: button.tabIndex,
    visible,
  };
}

/** Rebuilds the real controller with a keyboard-focused button, not a forwarding double. */
function rebuildWithFocus(view: EditorView, bar: HTMLElement, label: string): HTMLElement {
  const oldButton = barButton(bar, label);
  oldButton.focus();
  expect(document.activeElement === oldButton).toBe(true);
  const atFocus: ButtonState[] = [];
  const recordFocus = (event: FocusEvent) => {
    const button = event.target as HTMLButtonElement;
    if (button.tagName === "BUTTON" && button.closest(".dispatch-action-bar")) {
      atFocus.push(buttonState(button));
    }
  };
  document.addEventListener("focusin", recordFocus);
  try {
    rebuildPluginViews(view);
  } finally {
    document.removeEventListener("focusin", recordFocus);
  }
  const [replacement] = bars();
  if (replacement === undefined) throw new Error("the rebuild drew no bar");
  const matching = barButton(replacement, label);
  expect(document.activeElement === matching).toBe(true);
  expect(replacement === bar).toBe(false);
  expect(bar.isConnected).toBe(false);
  const reachable = { connected: true, disabled: false, exposed: true, tabIndex: 0, visible: true };
  expect(buttonState(matching)).toEqual(reachable);
  expect(atFocus).toEqual([reachable]);
  return replacement;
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
  let settlements = 0;
  await withMarksEditor(
    SENTENCE,
    async ({ handle, view }) => {
      const host = document.body.appendChild(document.createElement("div"));
      handle.setActionBarHost(host);
      select(view, RANGE.from, RANGE.to);
      const [bar] = bars();
      if (bar === undefined) throw new Error("the editor drew no bar");
      expect(bar.parentElement === host).toBe(true);

      const dispatch = spyOn(view, "dispatch");
      try {
        barButton(bar, "Comment").click();
        expect(actions.map((action) => action.kind)).toEqual(["comment"]);
        expect(actions[0]).toMatchObject({ ...RANGE, kind: "comment", quote: "quick brown" });
        const written = commentIds(view);
        expect(written).toHaveLength(1);

        handle.setActionBarHost(null);
        handle.setActionBarHost(host);
        expect(bars()[0] === bar).toBe(true);
        const replacement = rebuildWithFocus(view, bar, "Suggest");
        // A rebuilt controller uses the host and access the view keeps.
        expect(bars()).toHaveLength(1);
        expect(bars()[0]?.parentElement === host).toBe(true);
        expect(handle.view === view).toBe(true);
        expect({ from: view.state.selection.from, to: view.state.selection.to }).toEqual(RANGE);
        expect(view.editable).toBe(true);
        expect([...replacement.querySelectorAll("button")].every((button) => !button.hidden)).toBe(
          true
        );
        expect(settlements).toBe(0);

        // The action already in flight still settles on the same view, and its mark stays.
        answer.resolve();
        await answer.promise;
        expect(commentIds(view)).toEqual(written);
        expect(actions).toHaveLength(1);
        expect(settlements).toBe(1);
        expect(dispatch.mock.calls.filter(([transaction]) => transaction.docChanged)).toHaveLength(
          1
        );
        expect(bars()).toHaveLength(1);
        expect(replacement.parentElement === host).toBe(true);
        expect(handle.view === view).toBe(true);
        expect({ from: view.state.selection.from, to: view.state.selection.to }).toEqual(RANGE);
        expect(view.editable).toBe(true);
      } finally {
        dispatch.mockRestore();
      }
    },
    {
      onMarkAction: (action) => {
        actions.push(action);
        return answer.promise.then(() => {
          settlements += 1;
        });
      },
    }
  );
});

test("a rejected action rolls back its mark once after rebuilding with matching-button focus", async () => {
  const actions: MarkAction[] = [];
  const answer = Promise.withResolvers<void>();
  const rejection = new Error("composer closed");
  let pending: Promise<void> | undefined;
  let settlements = 0;
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  try {
    await withMarksEditor(
      SENTENCE,
      async ({ handle, view }) => {
        const host = document.body.appendChild(document.createElement("div"));
        handle.setActionBarHost(host);
        select(view, RANGE.from, RANGE.to);
        const [bar] = bars();
        if (bar === undefined) throw new Error("the editor drew no bar");
        const dispatch = spyOn(view, "dispatch");
        try {
          barButton(bar, "Comment").click();
          expect(actions).toMatchObject([{ ...RANGE, kind: "comment", quote: "quick brown" }]);
          expect(commentIds(view)).toHaveLength(1);
          rebuildWithFocus(view, bar, "Ask");
          expect(bars()).toHaveLength(1);
          expect(bars()[0]?.parentElement === host).toBe(true);
          expect(handle.view === view).toBe(true);
          expect({ from: view.state.selection.from, to: view.state.selection.to }).toEqual(RANGE);
          expect(view.editable).toBe(true);
          expect(settlements).toBe(0);
          if (pending === undefined) throw new Error("the action never started");
          answer.reject(rejection);
          await expect(pending).rejects.toBe(rejection);
          await until("the pending comment reports its rollback", () => warn.mock.calls.length > 0);
          expect(commentIds(view)).toEqual([]);
          expect(actions).toHaveLength(1);
          expect(settlements).toBe(1);
          expect(bars()).toHaveLength(1);
          expect(bars()[0]?.parentElement === host).toBe(true);
          expect(handle.view === view).toBe(true);
          expect({ from: view.state.selection.from, to: view.state.selection.to }).toEqual(RANGE);
          expect(view.editable).toBe(true);
          // One provisional mark and one rollback, with no second action or rollback.
          expect(
            dispatch.mock.calls.filter(([transaction]) => transaction.docChanged)
          ).toHaveLength(2);
          expect(warn).toHaveBeenCalledTimes(1);
          expect(warn).toHaveBeenCalledWith(
            "[@sjawhar/proof-editor] onMarkAction(comment) rejected; removed the local mark",
            rejection
          );
        } finally {
          dispatch.mockRestore();
        }
      },
      {
        onMarkAction: (action) => {
          actions.push(action);
          pending = answer.promise.finally(() => {
            settlements += 1;
          });
          return pending;
        },
      }
    );
  } finally {
    warn.mockRestore();
  }
});

test("a rejected provisional comment rolls back once without rebuilding", async () => {
  const answer = Promise.withResolvers<void>();
  let calls = 0;
  const rejection = new Error("composer closed without a rebuild");
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  try {
    await withMarksEditor(
      SENTENCE,
      async ({ view }) => {
        select(view, RANGE.from, RANGE.to);
        const [bar] = bars();
        if (bar === undefined) throw new Error("the editor drew no bar");
        const dispatch = spyOn(view, "dispatch");
        try {
          barButton(bar, "Comment").click();
          expect(commentIds(view)).toHaveLength(1);
          answer.reject(rejection);
          await until(
            "the unreconstructed action reports its rollback",
            () => warn.mock.calls.length > 0
          );
          expect(commentIds(view)).toEqual([]);
          expect(calls).toBe(1);
          expect(
            dispatch.mock.calls.filter(([transaction]) => transaction.docChanged)
          ).toHaveLength(2);
          expect(warn).toHaveBeenCalledTimes(1);
        } finally {
          dispatch.mockRestore();
        }
      },
      {
        onMarkAction: () => {
          calls += 1;
          return answer.promise;
        },
      }
    );
  } finally {
    warn.mockRestore();
  }
});

test("matching-button focus survives rebuilds with edit, comment and read access", async () => {
  const actions: MarkAction[] = [];
  const definitions: Range[] = [];
  await withMarksEditor(
    SENTENCE,
    ({ handle, view }) => {
      const host = document.body.appendChild(document.createElement("div"));
      handle.setActionBarHost(host);
      select(view, RANGE.from, RANGE.to);
      const elsewhere = document.body.appendChild(document.createElement("button"));
      const cases = [
        { access: "edit", button: "Define", visible: ["Comment", "Suggest", "Ask", "Define"] },
        { access: "comment", button: "Comment", visible: ["Comment", "Define"] },
        { access: "read", button: "Define", visible: ["Define"] },
      ] as const;
      for (const row of cases) {
        handle.setAccess(row.access);
        const [bar] = bars();
        if (bar === undefined) throw new Error("the editor drew no bar");
        const replacement = rebuildWithFocus(view, bar, row.button);
        expect(bars()).toHaveLength(1);
        expect(replacement.parentElement === host).toBe(true);
        expect(handle.view === view).toBe(true);
        expect({ from: view.state.selection.from, to: view.state.selection.to }).toEqual(RANGE);
        expect(view.editable).toBe(row.access === "edit");
        expect(
          [...replacement.querySelectorAll("button")]
            .filter((button) => !button.hidden)
            .map((button) => button.textContent)
        ).toEqual([...row.visible]);
        elsewhere.focus();
        view.updateState(view.state);
        expect(document.activeElement === elsewhere).toBe(true);
      }
      expect(actions).toEqual([]);
      expect(definitions).toEqual([]);
      expect(commentIds(view)).toEqual([]);
    },
    {
      onDefine: (range) => void definitions.push(range),
      onMarkAction: (action) => void actions.push(action),
    }
  );
});

test("a coarse-pointer rebuild hands off keyboard focus only when its ordinary touch timer shows the bar", async () => {
  await withMarksEditor(
    SENTENCE,
    async ({ handle, view }) => {
      const media = spyOn(window, "matchMedia").mockReturnValue({
        matches: true,
      } as MediaQueryList);
      try {
        const host = document.body.appendChild(document.createElement("div"));
        handle.setActionBarHost(host);
        select(view, RANGE.from, RANGE.to);
        const [bar] = bars();
        if (bar === undefined) throw new Error("the editor drew no bar");
        await until("the touch selection bar is shown", () => bar.style.display === "flex");
        const button = barButton(bar, "Comment");
        button.focus();
        expect(document.activeElement === button).toBe(true);
        const atFocus: ButtonState[] = [];
        const recordFocus = (event: FocusEvent) => {
          atFocus.push(buttonState(event.target as HTMLButtonElement));
        };
        host.addEventListener("focusin", recordFocus);
        try {
          rebuildPluginViews(view);
          const [replacement] = bars();
          if (replacement === undefined) throw new Error("the rebuild drew no bar");
          const matching = barButton(replacement, "Comment");
          expect(replacement.style.display).toBe("none");
          expect(document.activeElement === matching).toBe(false);
          await until(
            "the settled replacement receives focus",
            () => document.activeElement === matching
          );
          expect(replacement.style.display).toBe("flex");
          expect(atFocus).toEqual([
            { connected: true, disabled: false, exposed: true, tabIndex: 0, visible: true },
          ]);
          expect(bars()).toHaveLength(1);
          expect(replacement.parentElement === host).toBe(true);
          expect(handle.view === view).toBe(true);
          expect({ from: view.state.selection.from, to: view.state.selection.to }).toEqual(RANGE);
          expect(view.editable).toBe(false);
        } finally {
          host.removeEventListener("focusin", recordFocus);
        }
      } finally {
        media.mockRestore();
      }
    },
    { access: "comment" }
  );
});

test("a focus hand-off belongs only to the same view's immediate live replacement", async () => {
  await withDomWindow(async () => {
    const box = document.body.appendChild(document.createElement("div"));
    const dom = box.appendChild(document.createElement("div"));
    const view = { dom, isDestroyed: false } as unknown as EditorView;
    const other = { dom } as unknown as EditorView;
    const bar = document.createElement("div");
    const button = bar.appendChild(document.createElement("button"));
    button.textContent = "Comment";
    const unplace = placeActionBar(view, bar);
    button.focus();
    expect(document.activeElement === button).toBe(true);
    unplace();
    const replacement = document.createElement("div");
    expect(takeActionBarFocus(other, replacement)).toBeUndefined();
    await Promise.resolve();
    expect(takeActionBarFocus(view, replacement)).toBeUndefined();

    const unplaceAgain = placeActionBar(view, bar);
    button.focus();
    unplaceAgain();
    Object.defineProperty(view, "isDestroyed", { value: true });
    expect(takeActionBarFocus(view, replacement)).toBeUndefined();
    expect(bars()).toHaveLength(0);
    expect(document.activeElement === button).toBe(false);
  });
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
    const { construction, view } = await constructed(window);
    const handle = await construction.bind();
    const host = document.body.appendChild(document.createElement("div"));
    handle.setActionBarHost(host);
    expect(host.querySelectorAll(".dispatch-action-bar")).toHaveLength(1);
    select(view, RANGE.from, RANGE.to);
    const bar = host.querySelector<HTMLElement>(".dispatch-action-bar");
    if (bar === null) throw new Error("the editor drew no bar");
    const button = barButton(bar, "Comment");
    button.focus();
    expect(document.activeElement === button).toBe(true);

    await handle.destroy();
    expect(bars()).toHaveLength(0);
    expect(host.childNodes).toHaveLength(0);
    expect(document.activeElement === button).toBe(false);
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
