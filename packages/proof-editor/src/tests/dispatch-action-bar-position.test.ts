import type { EditorView } from "@milkdown/kit/prose/view";
import { dispatchActionBarPlugin, positionBar, setAccess } from "../dispatch-action-bar.js";
import type { TextRanges } from "../selected-text.js";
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

const BAR_HEIGHT = "--dispatch-action-bar-height";

function fakeStyle(): CSSStyleDeclaration {
  const style: Record<string, unknown> = {
    removeProperty: (name: string) => {
      style[name] = "";
    },
    setProperty: (name: string, value: string) => {
      style[name] = value;
    },
  };
  return style as unknown as CSSStyleDeclaration;
}

class FakeElement {
  className = "";
  type = "";
  textContent = "";
  hidden = false;
  innerHTML = "";
  parentElement: FakeElement | null = null;
  readonly children: FakeElement[] = [];
  readonly dataset: Record<string, string> = {};
  readonly style = fakeStyle();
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

  append(...nodes: (FakeElement | string)[]): void {
    for (const node of nodes) {
      if (typeof node === "string") this.textContent += node;
      else this.appendChild(node);
    }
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

  rect = { width: 120, height: 40, top: 0, bottom: 40, left: 0, right: 120 };

  getBoundingClientRect() {
    return this.rect;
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
  };
}

function installActionBarDom(coarse: boolean) {
  const previousWindow = (globalThis as { window?: unknown }).window;
  const previousDocument = (globalThis as { document?: unknown }).document;
  const previousSetTimeout = globalThis.setTimeout;
  const previousClearTimeout = globalThis.clearTimeout;
  const document = new FakeDocument();
  const timers = new Map<number, () => void>();
  let lastTimer: (() => void) | null = null;
  let nextTimer = 1;
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 1;

  const windowLike = {
    innerWidth: 1_600,
    innerHeight: 900,
    matchMedia: () => ({ matches: coarse }),
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
    requestAnimationFrame: (callback: FrameRequestCallback) => {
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
    createView: () => createActionBarView(document),
    pendingFrames: () => frames.size,
    runFrame: () => {
      const pending = [...frames.values()];
      frames.clear();
      for (const frame of pending) frame(0);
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

async function createActionBarController(view: EditorView) {
  const actionBarPlugin = dispatchActionBarPlugin({ by: "Ada" });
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
  const selection: Box = { top: 200, bottom: 220, left: 379, right: 600 };
  const view = makeView({ from: selection, to: selection });
  const bar = makeBar({ width: 120, height: 40 });
  const ranges: TextRanges = [{ from: 0, to: 1 }];

  withMockWindow({ innerWidth: 1600, innerHeight: 900 }, () => {
    positionBar(bar, view, ranges);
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
  const selection: Box = { top: 300, bottom: 320, left: 40, right: 90 };
  const view = makeView({ from: selection, to: selection });
  const bar = makeBar({ width: 100, height: 32 });
  const ranges: TextRanges = [{ from: 0, to: 1 }];

  withMockWindow({ innerWidth: 1600, innerHeight: 900 }, () => {
    positionBar(bar, view, ranges);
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

await test("stands over the box of every range, not of the first and the last alone", () => {
  const line = (top: number, left: number, right: number): [Box, Box] => [
    { top, bottom: top + 20, left, right: left },
    { top, bottom: top + 20, left: right, right },
  ];
  const edges = [...line(300, 400, 420), ...line(330, 400, 800), ...line(360, 400, 430)];
  const view = makeView({ from: edges[0], to: edges[1] });
  view.coordsAtPos = (pos) => edges[pos];
  const bar = makeBar({ width: 120, height: 40 });

  withMockWindow({ innerWidth: 1600, innerHeight: 900 }, () => {
    positionBar(bar, view, [
      { from: 0, to: 1 },
      { from: 2, to: 3 },
      { from: 4, to: 5 },
    ]);
  });

  const center = Number.parseFloat(bar.style.left) + 60;
  assert(center === 600, `Expected the bar centered on the widest range, got center x=${center}`);
  const bottom = Number.parseFloat(bar.style.top) + 40;
  assert(bottom <= 300, `Expected the bar above the first range, got bottom=${bottom}`);
});

await test("falls back to below the selection when there is no room above", () => {
  const selection: Box = { top: 5, bottom: 25, left: 700, right: 900 };
  const view = makeView({ from: selection, to: selection });
  const bar = makeBar({ width: 120, height: 40 });
  const ranges: TextRanges = [{ from: 0, to: 1 }];

  withMockWindow({ innerWidth: 1600, innerHeight: 900 }, () => {
    positionBar(bar, view, ranges);
  });

  const barTop = parseFloat(bar.style.top);
  assert(barTop >= selection.bottom, `Expected the bar below the selection, got top=${barTop}`);
});

await test("never rises above the editor: a first-line selection puts the bar below it, not over the host chrome", () => {
  const selection: Box = { top: 235, bottom: 254, left: 427, right: 470 };
  const editor: Box = { top: 230, bottom: 900, left: 344, right: 1192 };
  const view = makeView({ from: selection, to: selection }, editor);
  const bar = makeBar({ width: 195, height: 36 });
  const ranges: TextRanges = [{ from: 0, to: 1 }];

  withMockWindow({ innerWidth: 1280, innerHeight: 720 }, () => {
    positionBar(bar, view, ranges);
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

    from = { top: 450, bottom: 470, left: 600, right: 610 };
    fixture.runFrame();
    assert(oldViewReads === 0, "Expected the frame not to read the previous view");
    assert(positions.join() === "2,3", `Expected one read of the current range, got ${positions}`);
    const expected = makeBar({ width: 120, height: 40 });
    positionBar(expected, makeView({ from, to }), [{ from: 0, to: 1 }]);
    assert(
      bar.style.top === expected.style.top && bar.style.left === expected.style.left,
      "Expected the frame to position the bar as positionBar does for the current range"
    );
    fixture.runFrame();
    assert(positions.length === 2, "Expected an unchanged editor to schedule no further read");

    from = { top: 550, bottom: 570, left: 800, right: 810 };
    to = { top: 600, bottom: 620, left: 900, right: 910 };
    controller.update(current.view);
    assert(positions.length === 2, "Expected the next update to defer its coordinate read too");
    fixture.runFrame();
    assert(positions.join() === "2,3,2,3", "Expected a fresh range read in the later frame");
    positionBar(expected, makeView({ from, to }), [{ from: 0, to: 1 }]);
    assert(
      bar.style.top === expected.style.top && bar.style.left === expected.style.left,
      "Expected the later frame to use fresh coordinates rather than the previous frame's rect"
    );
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
    const bar = fixture.actionBar();
    if (bar === undefined) throw new Error("Expected action bar element to be attached");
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

await test("fine-pointer selections show immediately and are positioned above their selection in the next frame", async () => {
  const fixture = installActionBarDom(false);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    const bar = fixture.actionBar();
    if (bar === undefined) throw new Error("Expected action bar element to be attached");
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
    const bar = fixture.actionBar();
    if (bar === undefined) throw new Error("Expected action bar element to be attached");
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
    const bar = fixture.actionBar();
    if (bar === undefined) throw new Error("Expected action bar element to be attached");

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
await test("a touch view that turns read-only with comment access offers Comment despite the focus it lost", async () => {
  const fixture = installActionBarDom(true);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    fixture.runTimers();
    const bar = fixture.actionBar();
    if (bar === undefined) throw new Error("Expected action bar element to be attached");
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
    const bar = fixture.actionBar();
    if (bar === undefined) throw new Error("Expected action bar element to be attached");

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
    const bar = fixture.actionBar();
    if (bar === undefined) throw new Error("Expected action bar element to be attached");

    controller.destroy();
    fixture.runLastTimer();
    assert(bar.style.display === "none", "Expected a destroyed action bar to remain hidden");
  } finally {
    fixture.restore();
  }
});

await test("a touch bar gives the host its height, and one the host docks above the screen comes down to the screen's top margin", async () => {
  const fixture = installActionBarDom(true);
  try {
    const controller = await createActionBarController(fixture.view);
    controller.update(fixture.view);
    const bar = fixture.actionBar() as FakeElement;
    assert(bar !== undefined, "Expected action bar element to be attached");
    const place = (top: number, height: number) => {
      bar.rect = { width: 360, height, top, bottom: top + height, left: 15, right: 375 };
      fixture.document.dispatch("selectionchange");
      fixture.runTimers();
      assert(bar.style.display === "flex", "Expected the settled touch selection bar to show");
      assert(fixture.pendingFrames() === 1, "Expected the shown touch bar to be placed in a frame");
      fixture.runFrame();
    };

    // Three rows of 44 px buttons over a phone's open review panel, 88 px from the screen's top.
    place(-62, 150);
    const height = () => (bar.style as unknown as Record<string, string>)[BAR_HEIGHT];
    assert(height() === "150px", `Expected the bar to give its height, got ${height()}`);
    assert(
      bar.style.bottom === `${900 - 12 - 150}px`,
      `Expected the bar's top at the 12 px margin, got bottom=${bar.style.bottom}`
    );

    // One row that fits over the panel keeps the place the host's rules give it.
    place(34, 54);
    assert(height() === "54px", `Expected the bar to give its new height, got ${height()}`);
    assert(
      bar.style.bottom === "",
      `Expected no inline bottom on a bar inside the screen, got ${bar.style.bottom}`
    );

    // A mouse selection is placed beside its words, and the bar gives no height for a host rule.
    (fixture.view.dom as unknown as FakeElement).dispatch("pointerdown", {
      pointerType: "mouse",
    } as PointerEvent);
    fixture.document.dispatch("pointerup");
    controller.update(fixture.view);
    assert(height() === "", `Expected a mouse selection's bar to give no height, got ${height()}`);
    controller.destroy();
  } finally {
    fixture.restore();
  }
});
