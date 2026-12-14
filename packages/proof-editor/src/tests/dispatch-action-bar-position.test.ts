import { expect, jest } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { MarkRange } from "proof-sdk-upstream/src/editor/plugins/marks";
import { withMarksEditor } from "../../tests/marks-editor";
import { dispatchActionBarPlugin, positionBar, setAccess } from "../dispatch-action-bar.js";
import { test } from "./harness.js";

function assert(condition: boolean, message: string): void {
  if (!condition) throw new Error(message);
}

function withMockWindow<T>(
  windowLike: { innerWidth: number; innerHeight: number },
  fn: () => T
): T {
  const g = globalThis as { window?: unknown };
  const prevWindow = g.window;
  g.window = windowLike;
  try {
    return fn();
  } finally {
    if (prevWindow === undefined) {
      delete g.window;
    } else {
      g.window = prevWindow;
    }
  }
}

type Listener = (event: Event) => void;

class FakeElement {
  className = "";
  type = "";
  textContent = "";
  hidden = false;
  innerHTML = "";
  parentElement: FakeElement | null = null;
  readonly children: FakeElement[] = [];
  readonly dataset: Record<string, string> = {};
  readonly style = {} as CSSStyleDeclaration;
  private readonly listeners = new Map<string, Listener[]>();

  addEventListener(type: string, listener: Listener): void {
    const listeners = this.listeners.get(type) ?? [];
    listeners.push(listener);
    this.listeners.set(type, listeners);
  }

  removeEventListener(type: string, listener: Listener): void {
    const listeners = this.listeners.get(type);
    if (listeners === undefined) return;
    this.listeners.set(
      type,
      listeners.filter((candidate) => candidate !== listener)
    );
  }

  dispatch(type: string, event = {} as Event): void {
    for (const listener of this.listeners.get(type) ?? []) listener(event);
  }

  appendChild<T extends FakeElement>(child: T): T {
    child.parentElement = this;
    this.children.push(child);
    return child;
  }

  contains(node: unknown): boolean {
    return node === this || this.children.some((child) => child.contains(node));
  }

  remove(): void {
    if (!this.parentElement) return;
    const index = this.parentElement.children.indexOf(this);
    if (index >= 0) this.parentElement.children.splice(index, 1);
    this.parentElement = null;
  }

  getBoundingClientRect() {
    return { width: 120, height: 40, top: 0, bottom: 40, left: 0, right: 120 };
  }
}

class FakeDocument {
  readonly body = new FakeElement();
  activeElement: FakeElement | null = null;
  private readonly listeners = new Map<string, Listener[]>();

  createElement(): FakeElement {
    return new FakeElement();
  }

  addEventListener(type: string, listener: Listener): void {
    const listeners = this.listeners.get(type) ?? [];
    listeners.push(listener);
    this.listeners.set(type, listeners);
  }

  removeEventListener(type: string, listener: Listener): void {
    const listeners = this.listeners.get(type);
    if (listeners === undefined) return;
    this.listeners.set(
      type,
      listeners.filter((candidate) => candidate !== listener)
    );
  }

  dispatch(type: string): void {
    for (const listener of this.listeners.get(type) ?? []) listener({} as Event);
  }
}

function createActionBarView(document: FakeDocument) {
  const dom = new FakeElement();
  document.body.appendChild(dom);
  const selection: Box = { top: 200, bottom: 220, left: 379, right: 600 };
  const state = {
    selection: { from: 1, to: 2 },
    doc: { content: { size: 3 } },
  };
  const view = {
    dom,
    state,
    editable: true,
    coordsAtPos: () => selection,
    domAtPos: () => ({ node: { nodeType: 1, closest: () => null }, offset: 0 }),
    hasFocus: () => true,
  } as unknown as EditorView;

  return {
    dom,
    view,
    setSelection: (from: number, to: number) => {
      state.selection = { from, to };
    },
    setDocumentSize: (size: number) => {
      state.doc.content.size = size;
    },
  };
}

function installActionBarDom(coarse: boolean, captureTimers = true) {
  const previousWindow = (globalThis as { window?: unknown }).window;
  const previousDocument = (globalThis as { document?: unknown }).document;
  const previousSetTimeout = globalThis.setTimeout;
  const previousClearTimeout = globalThis.clearTimeout;
  const document = new FakeDocument();
  const timers = new Map<number, () => void>();
  let lastTimer: (() => void) | null = null;
  let nextTimer = 1;
  const frames = new Map<number, FrameRequestCallback>();
  let lastFrame: FrameRequestCallback | null = null;
  let nextFrame = 1;

  const windowLike = {
    innerWidth: 1_600,
    innerHeight: 900,
    matchMedia: () => ({ matches: coarse }),
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
    requestAnimationFrame: (callback: FrameRequestCallback) => {
      lastFrame = callback;
      const frame = nextFrame++;
      frames.set(frame, callback);
      return frame;
    },
    cancelAnimationFrame: (frame: number) => {
      frames.delete(frame);
    },
  };
  (globalThis as { window: unknown }).window = windowLike;
  (globalThis as { document: unknown }).document = document;
  if (captureTimers) {
    globalThis.setTimeout = ((callback: TimerHandler) => {
      if (typeof callback !== "function") throw new Error("Expected a function timer callback");
      lastTimer = callback as () => void;
      const timer = nextTimer++;
      timers.set(timer, callback as () => void);
      return timer;
    }) as unknown as typeof setTimeout;
    globalThis.clearTimeout = ((timer: number) => {
      timers.delete(timer);
    }) as unknown as typeof clearTimeout;
  }

  const primary = createActionBarView(document);
  document.activeElement = primary.dom;

  return {
    document,
    view: primary.view,
    actionBar: () =>
      document.body.children.find((child) => child.className === "dispatch-action-bar"),
    actionBars: () =>
      document.body.children.filter((child) => child.className === "dispatch-action-bar"),
    setSelection: primary.setSelection,
    setDocumentSize: primary.setDocumentSize,
    createView: () => createActionBarView(document),
    pendingFrames: () => frames.size,
    runFrame: () => {
      const pending = [...frames.values()];
      frames.clear();
      for (const frame of pending) frame(0);
    },
    runLastFrame: () => {
      lastFrame?.(0);
    },
    runTimers: () => {
      const pending = [...timers.values()];
      timers.clear();
      for (const timer of pending) timer();
    },
    runLastTimer: () => {
      lastTimer?.();
    },
    restore: () => {
      globalThis.setTimeout = previousSetTimeout;
      globalThis.clearTimeout = previousClearTimeout;
      if (previousWindow === undefined) delete (globalThis as { window?: unknown }).window;
      else (globalThis as { window: unknown }).window = previousWindow;
      if (previousDocument === undefined) delete (globalThis as { document?: unknown }).document;
      else (globalThis as { document: unknown }).document = previousDocument;
    },
  };
}

async function createActionBarController(view: EditorView, touchSelectionSettleMs?: number) {
  const actionBarPlugin = dispatchActionBarPlugin({ by: "Ada", touchSelectionSettleMs });
  await actionBarPlugin({
    wait: async () => undefined,
    update: () => undefined,
  } as never)();
  const controller = actionBarPlugin.plugin().spec.view?.(view);
  assert(controller !== undefined, "Expected action bar plugin to create a controller");
  return controller as { update(view: EditorView): void; destroy(): void };
}

type Box = { top: number; bottom: number; left: number; right: number };

function makeBar(rect: { width: number; height: number }): HTMLElement {
  const style: Record<string, string> = {};
  return {
    style,
    getBoundingClientRect: () => ({
      ...rect,
      top: 0,
      bottom: rect.height,
      left: 0,
      right: rect.width,
    }),
  } as unknown as HTMLElement;
}

// The editor rect only bounds the bar vertically (it must never rise above the
// editor's top edge); there is no gutter to dock into.
function makeView(
  coords: { from: Box; to: Box },
  editor: Box = { top: 0, bottom: 10_000, left: 0, right: 10_000 }
): EditorView {
  return {
    dom: { getBoundingClientRect: () => editor },
    coordsAtPos: (pos: number) => (pos === 0 ? coords.from : coords.to),
    domAtPos: () => ({ node: { nodeType: 1, closest: () => null }, offset: 0 }),
  } as unknown as EditorView;
}

console.log("\n=== dispatch-action-bar positionBar ===");

await test("centers the bar on the selection, above it, on a wide viewport with room on both sides", () => {
  // A selection from x 379-600 sitting comfortably inside a 1600px viewport —
  // the gutter-docking branch used to place the bar at a fixed offset past
  // the editor's right edge regardless of where the selection was; it must
  // now land near the selection instead.
  const selection: Box = { top: 200, bottom: 220, left: 379, right: 600 };
  const view = makeView({ from: selection, to: selection });
  const bar = makeBar({ width: 120, height: 40 });
  const range: MarkRange = { from: 0, to: 1 };

  withMockWindow({ innerWidth: 1600, innerHeight: 900 }, () => {
    positionBar(bar, view, range);
  });

  const barLeft = parseFloat(bar.style.left);
  const barTop = parseFloat(bar.style.top);
  const barWidth = 120;
  const barHeight = 40;
  const selectionCenterX = (selection.left + selection.right) / 2;
  const barCenterX = barLeft + barWidth / 2;

  assert(
    Math.abs(barCenterX - selectionCenterX) <= 8,
    `Expected bar center x within 8px of selection center x (${selectionCenterX}), got ${barCenterX}`
  );
  assert(
    barTop + barHeight <= selection.top,
    `Expected the bar to sit above the selection (bar bottom ${barTop + barHeight} <= selection top ${selection.top})`
  );
});

await test("never docks in the gutter even when there is ample room past where an editor edge would be", () => {
  // Previously: spaceRight/spaceLeft measured against view.dom's rect, and a
  // wide gap on either side triggered docking at editorRect.right/left +
  // DOCK_GAP. The view here has no dom rect at all — if positionBar tried to
  // read one, this would throw inside the try/catch and leave bar.style
  // unset, which the assertions below would catch.
  const selection: Box = { top: 300, bottom: 320, left: 40, right: 90 };
  const view = makeView({ from: selection, to: selection });
  const bar = makeBar({ width: 100, height: 32 });
  const range: MarkRange = { from: 0, to: 1 };

  withMockWindow({ innerWidth: 1600, innerHeight: 900 }, () => {
    positionBar(bar, view, range);
  });

  assert(
    bar.style.left !== undefined && bar.style.left !== "",
    "Expected positionBar to set a left offset"
  );
  const barLeft = parseFloat(bar.style.left);
  const selectionCenterX = (selection.left + selection.right) / 2;
  assert(
    Math.abs(barLeft + 50 - selectionCenterX) <= 8,
    `Expected the bar centered near the selection (left edge), got left=${barLeft}`
  );
});

await test("falls back to below the selection when there is no room above", () => {
  const selection: Box = { top: 5, bottom: 25, left: 700, right: 900 };
  const view = makeView({ from: selection, to: selection });
  const bar = makeBar({ width: 120, height: 40 });
  const range: MarkRange = { from: 0, to: 1 };

  withMockWindow({ innerWidth: 1600, innerHeight: 900 }, () => {
    positionBar(bar, view, range);
  });

  const barTop = parseFloat(bar.style.top);
  assert(barTop >= selection.bottom, `Expected the bar below the selection, got top=${barTop}`);
});

await test("never rises above the editor: a first-line selection puts the bar below it, not over the host chrome", () => {
  // Host layout: tabs at y 175-219, editor starting at y 230, selection on the first line.
  const selection: Box = { top: 235, bottom: 254, left: 427, right: 470 };
  const editor: Box = { top: 230, bottom: 900, left: 344, right: 1192 };
  const view = makeView({ from: selection, to: selection }, editor);
  const bar = makeBar({ width: 195, height: 36 });
  const range: MarkRange = { from: 0, to: 1 };

  withMockWindow({ innerWidth: 1280, innerHeight: 720 }, () => {
    positionBar(bar, view, range);
  });

  const barTop = parseFloat(bar.style.top);
  assert(
    barTop >= editor.top,
    `Expected the bar inside the editor (top >= ${editor.top}), got top=${barTop}`
  );
  assert(
    barTop >= selection.bottom,
    `Expected the bar below the first-line selection, got top=${barTop}`
  );
});

await test("several updates read the current view and range once in the next frame", async () => {
  const fixture = installActionBarDom(false);
  try {
    let oldViewReads = 0;
    fixture.view.coordsAtPos = () => {
      oldViewReads++;
      return { top: 100, bottom: 120, left: 100, right: 200 };
    };
    const current = fixture.createView();
    const positions: number[] = [];
    let from: Box = { top: 300, bottom: 320, left: 500, right: 510 };
    let to: Box = { top: 400, bottom: 420, left: 700, right: 710 };
    current.view.coordsAtPos = (pos) => {
      positions.push(pos);
      return pos === 2 ? from : to;
    };
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    controller.update(current.view);
    current.setSelection(2, 3);
    controller.update(current.view);
    const bar = fixture.actionBar();
    if (bar === undefined) throw new Error("Expected action bar element to be attached");
    assert(fixture.pendingFrames() === 1, "Expected one frame for all three updates");
    assert(oldViewReads === 0 && positions.length === 0, "Expected no coordinate read in update");
    assert(!bar.style.top && !bar.style.left, "Expected positioning to wait for the frame");

    // Geometry can change after an update, so the frame must read it rather than reuse a rect.
    from = { top: 450, bottom: 470, left: 600, right: 610 };
    fixture.runFrame();
    assert(oldViewReads === 0, "Expected the frame not to read the previous view");
    assert(positions.join() === "2,3", `Expected one read of the current range, got ${positions}`);
    const expected = makeBar({ width: 120, height: 40 });
    positionBar(expected, makeView({ from, to }), { from: 0, to: 1 });
    assert(
      bar.style.top === expected.style.top && bar.style.left === expected.style.left,
      "Expected the frame to position the bar as positionBar does for the current range"
    );
    fixture.runFrame();
    assert(positions.length === 2, "Expected an unchanged editor to schedule no further read");

    // A later editor update needs fresh coordinates even when the range has not changed.
    from = { top: 550, bottom: 570, left: 800, right: 810 };
    to = { top: 600, bottom: 620, left: 900, right: 910 };
    controller.update(current.view);
    assert(positions.length === 2, "Expected the next update to defer its coordinate read too");
    fixture.runFrame();
    assert(positions.join() === "2,3,2,3", "Expected a fresh range read in the later frame");
    positionBar(expected, makeView({ from, to }), { from: 0, to: 1 });
    assert(
      bar.style.top === expected.style.top && bar.style.left === expected.style.left,
      "Expected the later frame to use fresh coordinates rather than the previous frame's rect"
    );
    controller.destroy();
  } finally {
    fixture.restore();
  }
});

for (const action of ["hide", "destroy"] as const) {
  await test(`a ${action} before the frame cancels the action bar's coordinate read`, async () => {
    const fixture = installActionBarDom(false);
    try {
      let reads = 0;
      fixture.view.coordsAtPos = () => {
        reads++;
        return { top: 200, bottom: 220, left: 379, right: 600 };
      };
      const controller = await createActionBarController(fixture.view);
      controller.update(fixture.view);
      assert(fixture.pendingFrames() === 1, "Expected the update to schedule a frame");
      if (action === "hide") {
        // A read-only view with read access offers nothing, so the update hides the bar while the
        // range stays valid, and a late callback meets the check for a hidden bar.
        fixture.view.editable = false;
        setAccess(fixture.view, "read");
        controller.update(fixture.view);
      } else {
        controller.destroy();
      }
      assert(fixture.pendingFrames() === 0, `Expected ${action} to cancel the frame`);
      fixture.runFrame();
      fixture.runLastFrame();
      assert(reads === 0, `Expected no coordinate read after ${action}, even for a late callback`);
      if (action === "hide") controller.destroy();
    } finally {
      fixture.restore();
    }
  });
}

await test("a range that becomes invalid before the frame reads no coordinates", async () => {
  const fixture = installActionBarDom(false);
  try {
    let reads = 0;
    fixture.view.coordsAtPos = () => {
      reads++;
      return { top: 200, bottom: 220, left: 379, right: 600 };
    };
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    fixture.setDocumentSize(1);
    fixture.runFrame();
    assert(reads === 0, "Expected no coordinate read when the saved range no longer fits the view");
    controller.destroy();
  } finally {
    fixture.restore();
  }
});

await test("coarse-pointer selections dock after the selection settles", async () => {
  const fixture = installActionBarDom(true);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    const bar = fixture.actionBar()!;
    assert(bar !== undefined, "Expected action bar element to be attached");
    assert(
      bar.style.display === "none",
      "Expected touch selection bar to stay hidden before selection settles"
    );

    fixture.document.dispatch("selectionchange");
    assert(
      bar.style.display === "none",
      "Expected touch selection bar to remain hidden during its debounce"
    );
    fixture.runTimers();

    assert(bar.style.display === "flex", "Expected touch selection bar to show after its debounce");
    assert(
      bar.dataset.touch === "true",
      "Expected coarse-pointer selection bar to expose data-touch=true"
    );
    assert(
      !bar.style.top,
      "Expected bottom-docked touch selection bar to have no inline top offset"
    );

    fixture.setSelection(1, 1);
    controller.update(fixture.view);
    assert(
      bar.style.display === "none",
      "Expected touch selection bar to hide when the selection collapses"
    );
    controller.destroy();
  } finally {
    fixture.restore();
  }
});

await test("a touch selection settles after the injected touchSelectionSettleMs, not 400 ms", async () => {
  jest.useFakeTimers();
  const fixture = installActionBarDom(true, false);
  try {
    const controller = await createActionBarController(fixture.view, 50);
    try {
      controller.update(fixture.view);
      const bar = fixture.actionBar()!;
      jest.advanceTimersByTime(49);
      expect(bar.style.display).toBe("none");
      jest.advanceTimersByTime(1);
      expect(bar.style.display).toBe("flex");
    } finally {
      controller.destroy();
    }
  } finally {
    fixture.restore();
    jest.useRealTimers();
  }
});

await test("createProofEditor hands touchSelectionSettleMs to the action bar plugin", async () => {
  await withMarksEditor(
    "The quick brown fox",
    ({ view }) => {
      const document = view.dom.ownerDocument;
      const Event = document.defaultView!.Event;
      const bar = document.querySelector<HTMLElement>(".dispatch-action-bar")!;
      jest.useFakeTimers();
      try {
        view.dom.dispatchEvent(new Event("touchstart"));
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 5, 16)));
        document.dispatchEvent(new Event("touchend"));
        jest.advanceTimersByTime(49);
        expect(bar.style.display).toBe("none");
        jest.advanceTimersByTime(1);
        expect(bar.style.display).toBe("flex");
      } finally {
        jest.useRealTimers();
      }
    },
    { touchSelectionSettleMs: 50 }
  );
});

await test("fine-pointer selections show immediately and are positioned above their selection in the next frame", async () => {
  const fixture = installActionBarDom(false);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    const bar = fixture.actionBar()!;
    assert(bar !== undefined, "Expected action bar element to be attached");
    assert(bar.style.display === "flex", "Expected fine-pointer selection bar to show immediately");
    assert(
      bar.dataset.touch === undefined,
      "Expected fine-pointer selection bar to remain unmarked as touch"
    );
    fixture.runFrame();
    assert(
      Number.parseFloat(bar.style.top) + 40 <= 200,
      `Expected fine-pointer selection bar above the selection, got top=${bar.style.top}`
    );
    controller.destroy();
  } finally {
    fixture.restore();
  }
});
await test("fine-pointer selectionchange leaves two action bars to their editor transactions", async () => {
  const fixture = installActionBarDom(false);
  try {
    const firstController = await createActionBarController(fixture.view);
    firstController.update(fixture.view);
    const peer = fixture.createView();
    const secondController = await createActionBarController(peer.view);
    secondController.update(peer.view);
    const [firstBar, secondBar] = fixture.actionBars();
    assert(
      firstBar !== undefined && secondBar !== undefined,
      "Expected both editor views to have action bars"
    );
    fixture.runFrame();
    const firstTop = firstBar.style.top;
    const secondTop = secondBar.style.top;

    fixture.setSelection(1, 1);
    fixture.document.dispatch("selectionchange");

    assert(
      firstBar.style.display === "flex",
      "Expected the first fine-pointer bar to remain unchanged"
    );
    assert(
      secondBar.style.display === "flex",
      "Expected the peer fine-pointer bar to remain unchanged"
    );
    assert(
      firstBar.style.top === firstTop,
      "Expected the first fine-pointer bar position to remain unchanged"
    );
    assert(
      secondBar.style.top === secondTop,
      "Expected the peer fine-pointer bar position to remain unchanged"
    );
    firstController.destroy();
    secondController.destroy();
  } finally {
    fixture.restore();
  }
});

await test("hides the selection bar when focus leaves the editor", async () => {
  const fixture = installActionBarDom(true);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    fixture.runTimers();
    const bar = fixture.actionBar()!;
    assert(bar !== undefined, "Expected action bar element to be attached");
    assert(bar.style.display === "flex", "Expected the settled touch selection bar to be visible");

    const editorDom = fixture.view.dom as unknown as FakeElement;
    editorDom.dispatch("focusout", {
      relatedTarget: fixture.document.body,
    } as unknown as FocusEvent);
    assert(
      bar.style.display === "none",
      "Expected selection bar to hide when the editor loses focus"
    );
    controller.destroy();
  } finally {
    fixture.restore();
  }
});
await test("fine-pointer focus loss leaves the action bar visible until its editor update", async () => {
  const fixture = installActionBarDom(false);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    const bar = fixture.actionBar()!;
    assert(bar !== undefined, "Expected action bar element to be attached");

    const editorDom = fixture.view.dom as unknown as FakeElement;
    editorDom.dispatch("focusout", {
      relatedTarget: fixture.document.body,
    } as unknown as FocusEvent);
    assert(
      bar.style.display === "flex",
      "Expected fine-pointer focus loss to leave the action bar unchanged"
    );
    controller.destroy();
  } finally {
    fixture.restore();
  }
});
// An editable view that loses focus keeps a touch selection's bar hidden until it takes focus
// again. A view that turns read-only with comment access - its issue closed while it was focused -
// is blurred by the change and never takes focus again, so its bar follows its selection alone.
await test("a touch view that turns read-only with comment access offers Comment despite the focus it lost", async () => {
  const fixture = installActionBarDom(true);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    fixture.runTimers();
    const bar = fixture.actionBar()!;
    assert(bar !== undefined, "Expected action bar element to be attached");
    assert(bar.style.display === "flex", "Expected the settled touch selection bar to be visible");

    const editorDom = fixture.view.dom as unknown as FakeElement;
    editorDom.dispatch("focusout", {
      relatedTarget: fixture.document.body,
    } as unknown as FocusEvent);
    fixture.document.dispatch("selectionchange");
    fixture.runTimers();
    assert(
      bar.style.display === "none",
      "Expected an editable view that lost focus to keep its touch bar hidden"
    );

    const view = fixture.view as unknown as {
      editable: boolean;
      state: { doc: { textBetween?: () => string } };
    };
    view.editable = false;
    view.state.doc.textBetween = () => "lazy";
    setAccess(fixture.view, "comment");
    controller.update(fixture.view);
    editorDom.dispatch("focusout", { relatedTarget: null } as unknown as FocusEvent);
    fixture.document.dispatch("selectionchange");
    fixture.runTimers();

    assert(
      bar.style.display === "flex",
      "Expected the read-only view to offer its touch selection a bar"
    );
    const shown = bar.children.filter((button) => !button.hidden);
    assert(
      shown.map((button) => button.textContent).join() === "Comment",
      `Expected Comment alone, got ${shown.map((button) => button.textContent).join()}`
    );
    controller.destroy();
  } finally {
    fixture.restore();
  }
});

await test("a mouse selection overrides a coarse-pointer media query", async () => {
  const fixture = installActionBarDom(true);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    const bar = fixture.actionBar()!;
    assert(bar !== undefined, "Expected action bar element to be attached");

    const editorDom = fixture.view.dom as unknown as FakeElement;
    editorDom.dispatch("pointerdown", { pointerType: "mouse" } as PointerEvent);
    fixture.document.dispatch("pointerup");
    controller.update(fixture.view);

    assert(
      bar.style.display === "flex",
      "Expected a known mouse selection bar to appear immediately"
    );
    assert(bar.dataset.touch === undefined, "Expected a known mouse selection to clear data-touch");
    fixture.runFrame();
    assert(
      Number.parseFloat(bar.style.top) + 40 <= 200,
      "Expected a known mouse selection bar above the text"
    );
    controller.destroy();
  } finally {
    fixture.restore();
  }
});

await test("a cancelled touch debounce cannot show a destroyed action bar", async () => {
  const fixture = installActionBarDom(true);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    const bar = fixture.actionBar()!;
    assert(bar !== undefined, "Expected action bar element to be attached");

    controller.destroy();
    fixture.runLastTimer();
    assert(bar.style.display === "none", "Expected a destroyed action bar to remain hidden");
  } finally {
    fixture.restore();
  }
});
