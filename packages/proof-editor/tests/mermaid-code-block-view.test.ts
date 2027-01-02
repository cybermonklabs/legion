import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { EDIT_REDRAW_DELAY_MS } from "../src/mermaid-code-block-view";
import { type MermaidDrawer, type MermaidDrawing, mermaidSvgElement } from "../src/mermaid-svg";
import { withMarksEditor } from "./marks-editor";

afterEach(() => {
  mock.restore();
});

const FIRST = "graph TD\n  A --> B";
const SECOND = "graph TD\n  C --> D";
const TWO_DIAGRAMS = `Intro\n\n\`\`\`mermaid\n${FIRST}\n\`\`\`\n\n\`\`\`mermaid\n${SECOND}\n\`\`\`\n`;
const ONE_DIAGRAM = `\`\`\`mermaid\n${FIRST}\n\`\`\`\n`;

interface DrawRequest {
  readonly source: string;
  cancels: number;
  readonly answer: (drawing: MermaidDrawing) => void;
}

function fakeDrawer(answerAtOnce?: (source: string) => MermaidDrawing | undefined): {
  drawMermaid: MermaidDrawer;
  requests: DrawRequest[];
} {
  const requests: DrawRequest[] = [];
  const drawMermaid: MermaidDrawer = (source, draw) => {
    const request: DrawRequest = {
      answer: (drawing) => {
        if (request.cancels === 0) draw(drawing);
      },
      cancels: 0,
      source,
    };
    requests.push(request);
    const drawing = answerAtOnce?.(source);
    if (drawing !== undefined) draw(drawing);
    return () => {
      request.cancels++;
    };
  };
  return { drawMermaid, requests };
}

function diagram(document: Document, id: string, width?: string): MermaidDrawing {
  const sized = width === undefined ? "" : ` width="${width}"`;
  return {
    svg: mermaidSvgElement(
      `<svg xmlns="http://www.w3.org/2000/svg"${sized} viewBox="0 0 10 10"><rect id="${id}" width="4" height="4"/></svg>`,
      document
    ),
  };
}

interface BlockParts {
  readonly frame: HTMLElement;
  readonly pre: HTMLElement;
  readonly code: HTMLElement;
  readonly reserved: HTMLElement | null;
  readonly preview: HTMLElement | null;
  readonly status: HTMLElement | null;
  readonly opener: HTMLButtonElement | null;
}

function blocks(view: EditorView): BlockParts[] {
  return Array.from(view.dom.querySelectorAll<HTMLElement>("div.proof-code-block"), (frame) => {
    const pre = frame.querySelector<HTMLElement>("pre.proof-code-block-pre");
    const code = pre?.querySelector<HTMLElement>(":scope > code");
    if (!pre || !code) throw new Error("a code block has no pre > code");
    const reserved = frame.querySelector<HTMLElement>(":scope > div.proof-mermaid-frame");
    return {
      code,
      frame,
      pre,
      preview: reserved?.querySelector<HTMLElement>(":scope > div.proof-mermaid-preview") ?? null,
      reserved,
      status: reserved?.querySelector<HTMLElement>(":scope > div.proof-mermaid-status") ?? null,
      opener:
        reserved?.querySelector<HTMLButtonElement>(":scope > button.proof-mermaid-open") ?? null,
    };
  });
}

function shownDiagram(block: BlockParts): string | null {
  return block.preview?.shadowRoot?.querySelector("svg rect")?.id ?? null;
}

function typeInto(view: EditorView, index: number, text: string): void {
  const ends: number[] = [];
  view.state.doc.descendants((node, pos) => {
    if (node.type.name === "code_block") ends.push(pos + 1 + node.content.size);
  });
  const end = ends[index];
  if (end === undefined) throw new Error(`the document has no code block ${index}`);
  view.dispatch(view.state.tr.insertText(text, end));
}

function languageSetter(view: EditorView): (language: string) => void {
  let pos = -1;
  view.state.doc.descendants((node, at) => {
    if (node.attrs.language === "mermaid") pos = at;
  });
  return (language) => view.dispatch(view.state.tr.setNodeAttribute(pos, "language", language));
}

interface HeldRedraw {
  readonly fire: () => void;
  cleared: boolean;
  fired: boolean;
}

async function withHeldRedraws(
  run: (redraws: HeldRedraw[]) => void | Promise<void>
): Promise<void> {
  const redraws: HeldRedraw[] = [];
  const windowSetTimeout = window.setTimeout.bind(window);
  const windowClearTimeout = window.clearTimeout.bind(window);
  const setTimeout = spyOn(window, "setTimeout").mockImplementation(((
    callback: () => void,
    delay?: number,
    ...rest: unknown[]
  ) => {
    if (delay !== EDIT_REDRAW_DELAY_MS) return windowSetTimeout(callback, delay, ...rest);
    const redraw: HeldRedraw = {
      cleared: false,
      fire: () => {
        redraw.fired = true;
        callback();
      },
      fired: false,
    };
    redraws.push(redraw);
    return -redraws.length;
  }) as typeof window.setTimeout);
  const clearTimeout = spyOn(window, "clearTimeout").mockImplementation(((id?: number) => {
    if (typeof id !== "number" || id >= 0) return windowClearTimeout(id);
    const redraw = redraws[-id - 1];
    if (redraw !== undefined) redraw.cleared = true;
  }) as typeof window.clearTimeout);
  try {
    await run(redraws);
  } finally {
    setTimeout.mockRestore();
    clearTimeout.mockRestore();
  }
}

function pending(redraws: readonly HeldRedraw[]): HeldRedraw[] {
  return redraws.filter((redraw) => !redraw.cleared && !redraw.fired);
}

function pendingRedraw(redraws: readonly HeldRedraw[]): HeldRedraw {
  const [redraw, ...others] = pending(redraws);
  if (redraw === undefined || others.length > 0) {
    throw new Error(
      `the view holds ${pending(redraws).length} pending redraws armed with ` +
        `EDIT_REDRAW_DELAY_MS (${EDIT_REDRAW_DELAY_MS} ms), not one`
    );
  }
  return redraw;
}

function expectSourceShown(block: BlockParts): void {
  const details = block.pre.parentElement;
  expect(details?.matches("details.proof-mermaid-source")).toBe(true);
  expect((details as HTMLDetailsElement).open).toBe(true);
  expect(details?.firstElementChild?.matches("summary.proof-mermaid-source-summary")).toBe(true);
  expect(block.frame.classList.contains("proof-mermaid-block")).toBe(true);
  expect(block.preview?.hidden).toBe(true);
  expect(block.status?.hidden).toBe(true);
}

test("at open each mermaid block asks once and shows its source; a late answer draws without moving the pre", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    TWO_DIAGRAMS,
    async ({ view }) => {
      expect(requests.map((request) => request.source)).toEqual([FIRST, SECOND]);
      const [first, second] = blocks(view);
      if (!first || !second) throw new Error("the document draws two code blocks");
      expectSourceShown(first);
      expectSourceShown(second);
      expect(first.frame.firstElementChild).toBe(first.reserved);
      expect(first.reserved?.hidden).toBe(false);
      expect(first.reserved?.dataset.state).toBe("drawing");
      expect(first.code.textContent).toBe(FIRST);

      const details = first.pre.parentElement;
      const moved: Node[] = [];
      const Observer = view.dom.ownerDocument.defaultView?.MutationObserver;
      if (!Observer) throw new Error("the editor's document has a window");
      const observer = new Observer((records) => {
        for (const record of records) {
          for (const node of [...record.addedNodes, ...record.removedNodes]) {
            if (
              node === first.pre ||
              node === first.code ||
              node === details ||
              node === first.reserved
            ) {
              moved.push(node);
            }
          }
        }
      });
      observer.observe(first.frame, { childList: true, subtree: true });
      requests[0]?.answer(diagram(view.dom.ownerDocument, "first"));
      await Promise.resolve();
      observer.disconnect();

      const [after] = blocks(view);
      expect(shownDiagram(first)).toBe("first");
      expect(first.preview?.hidden).toBe(false);
      expect(first.status?.hidden).toBe(true);
      expect(first.reserved?.dataset.state).toBe("drawn");
      expect(second.reserved?.dataset.state).toBe("drawing");
      expect(
        first.preview?.shadowRoot
          ?.querySelector("svg")
          ?.style.getPropertyValue("--proof-mermaid-width")
      ).toBe("10px");
      expect(after?.pre).toBe(first.pre);
      expect(after?.code).toBe(first.code);
      expect(first.pre.parentElement).toBe(details);
      expect(moved).toEqual([]);
      expect(requests).toHaveLength(2);
    },
    { drawMermaid }
  );

  const atOnce = fakeDrawer(() => diagram(document, "cached", "138"));
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) => {
      const [block] = blocks(view);
      if (!block) throw new Error("the document draws a code block");
      expect(atOnce.requests).toHaveLength(1);
      expect(shownDiagram(block)).toBe("cached");
      expect(block.preview?.hidden).toBe(false);
      expect(block.reserved?.dataset.state).toBe("drawn");
      expect(
        block.preview?.shadowRoot
          ?.querySelector("svg")
          ?.style.getPropertyValue("--proof-mermaid-width")
      ).toBe("138px");
      expect(block.pre.parentElement?.matches("details.proof-mermaid-source[open]")).toBe(true);
    },
    { drawMermaid: atOnce.drawMermaid }
  );
});

test("edits ask nothing until the pause after the last one, then ask once for the current source", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) =>
      withHeldRedraws((redraws) => {
        const document = view.dom.ownerDocument;
        requests[0]?.answer(diagram(document, "before"));
        const [block] = blocks(view);
        if (!block) throw new Error("the document draws a code block");

        typeInto(view, 0, "\n  B --> C");
        const afterFirstEdit = pendingRedraw(redraws);
        typeInto(view, 0, "\n  C --> D");
        expect(afterFirstEdit.cleared).toBe(true);
        const afterLastEdit = pendingRedraw(redraws);
        expect(requests).toHaveLength(1);

        afterLastEdit.fire();
        expect(requests).toHaveLength(2);
        expect(requests[1]?.source).toBe(`${FIRST}\n  B --> C\n  C --> D`);
        expect(requests[0]?.cancels).toBe(1);
        expect(shownDiagram(block)).toBe("before");

        expect(pending(redraws)).toEqual([]);
        requests[1]?.answer(diagram(document, "after"));
        expect(shownDiagram(block)).toBe("after");
        expect(requests[1]?.cancels).toBe(0);
      }),
    { drawMermaid }
  );
});

test("destroying the editor cancels the request and the redraw timer", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ handle, view }) =>
      withHeldRedraws(async (redraws) => {
        const [block] = blocks(view);
        if (!block) throw new Error("the document draws a code block");
        typeInto(view, 0, "\n  B --> C");
        const redraw = pendingRedraw(redraws);

        await handle.destroy();
        expect(view.isDestroyed).toBe(true);
        expect(requests).toHaveLength(1);
        expect(requests[0]?.cancels).toBe(1);

        expect(redraw.cleared).toBe(true);
        expect(pending(redraws)).toEqual([]);
        expect(block.preview?.shadowRoot ?? null).toBeNull();
        expect(block.preview?.hidden).toBe(true);
      }),
    { drawMermaid }
  );
});

test("with no drawer a mermaid block asks nothing and shows its source", async () => {
  await withMarksEditor(ONE_DIAGRAM, ({ view }) =>
    withHeldRedraws((redraws) => {
      const [block] = blocks(view);
      if (!block) throw new Error("the document draws a code block");
      expectSourceShown(block);
      expect(block.reserved?.hidden).toBe(true);
      typeInto(view, 0, "\n  B --> C");
      pendingRedraw(redraws).fire();
      const [after] = blocks(view);
      expect(after?.pre).toBe(block.pre);
      expectSourceShown(block);
      expect(block.preview?.shadowRoot ?? null).toBeNull();
      expect(block.code.textContent).toBe(`${FIRST}\n  B --> C`);
    })
  );
});

test("a code block in another language keeps upstream's plain layout and asks nothing", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    `\`\`\`js\nconst x = 1;\n\`\`\`\n\n${ONE_DIAGRAM}`,
    ({ view }) => {
      const [plain, mermaid] = blocks(view);
      if (!plain || !mermaid) throw new Error("the document draws two code blocks");
      expect(requests.map((request) => request.source)).toEqual([FIRST]);
      expect(Array.from(plain.frame.children)).toEqual([plain.pre]);
      expect(plain.pre.dataset.language).toBe("js");
      expect(plain.pre.firstElementChild).toBe(plain.code);
      expect(plain.frame.classList.contains("proof-mermaid-block")).toBe(false);

      const setLanguage = languageSetter(view);
      setLanguage("ts");
      expect(requests[0]?.cancels).toBe(1);
      expect(Array.from(mermaid.frame.children)).toEqual([mermaid.pre]);
      expect(mermaid.frame.classList.contains("proof-mermaid-block")).toBe(false);
      setLanguage("mermaid");
      expect(requests.map((request) => request.source)).toEqual([FIRST, FIRST]);
      expectSourceShown(mermaid);
      expect(mermaid.frame.firstElementChild).toBe(mermaid.reserved);
      expect(mermaid.reserved?.dataset.state).toBe("drawing");
    },
    { drawMermaid }
  );
});

test("a mermaid block that drew, changed language and changed back shows no drawing until its new answer", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) => {
      const [block] = blocks(view);
      if (!block) throw new Error("the document draws a code block");
      const setLanguage = languageSetter(view);
      requests[0]?.answer(diagram(view.dom.ownerDocument, "drawn"));
      expect(shownDiagram(block)).toBe("drawn");

      setLanguage("js");
      setLanguage("mermaid");

      expect(requests.map((request) => request.source)).toEqual([FIRST, FIRST]);
      expect(shownDiagram(block)).toBeNull();
      expectSourceShown(block);
      expect(block.reserved?.dataset.state).toBe("drawing");
    },
    { drawMermaid }
  );
});

test("a mermaid block the renderer refused, changed language and changed back shows no refusal until its new answer", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) => {
      const [block] = blocks(view);
      if (!block) throw new Error("the document draws a code block");
      const setLanguage = languageSetter(view);
      const error = "Unable to render Mermaid diagram: Dangling Mermaid edge";
      requests[0]?.answer({ error });
      expect(block.status?.textContent).toBe(error);
      expect(block.status?.hidden).toBe(false);

      setLanguage("js");
      setLanguage("mermaid");

      expect(requests.map((request) => request.source)).toEqual([FIRST, FIRST]);
      expect(block.status?.textContent).toBe("");
      expectSourceShown(block);
      expect(block.reserved?.dataset.state).toBe("drawing");
    },
    { drawMermaid }
  );
});

test("a refusal shows its text in the status line and hides the preview", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) =>
      withHeldRedraws((redraws) => {
        const [block] = blocks(view);
        if (!block) throw new Error("the document draws a code block");
        requests[0]?.answer(diagram(view.dom.ownerDocument, "drawn"));
        expect(shownDiagram(block)).toBe("drawn");

        typeInto(view, 0, " -->");
        pendingRedraw(redraws).fire();
        expect(requests).toHaveLength(2);
        const error = "Unable to render Mermaid diagram: Dangling Mermaid edge";
        requests[1]?.answer({ error });

        expect(block.reserved?.dataset.state).toBe("refused");
        expect(block.status?.hidden).toBe(false);
        expect(block.status?.textContent).toBe(error);
        expect(block.preview?.hidden).toBe(true);
        expect(block.preview?.shadowRoot?.childNodes).toHaveLength(0);
        expect(block.pre.parentElement?.matches("details.proof-mermaid-source[open]")).toBe(true);
      }),
    { drawMermaid }
  );
});

test("an edit answered unavailable (no renderer can draw it) clears the earlier drawing and shows the source", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) =>
      withHeldRedraws((redraws) => {
        const [block] = blocks(view);
        if (!block) throw new Error("the document draws a code block");
        requests[0]?.answer(diagram(view.dom.ownerDocument, "drawn"));
        expect(shownDiagram(block)).toBe("drawn");

        typeInto(view, 0, "\n  B --> C");
        pendingRedraw(redraws).fire();
        expect(requests).toHaveLength(2);
        requests[1]?.answer({ unavailable: true });

        expect(block.preview?.hidden).toBe(true);
        expect(block.preview?.shadowRoot?.childNodes).toHaveLength(0);
        expect(block.status?.hidden).toBe(true);
        expect(block.status?.textContent).toBe("");
        expectSourceShown(block);
        expect(block.reserved?.dataset.state).toBe("unavailable");
        expect(block.code.textContent).toBe(`${FIRST}\n  B --> C`);
      }),
    { drawMermaid }
  );
});

function drawnHeight(
  preview: HTMLElement | null,
  scrollHeight: number,
  clientHeight = 336,
  boxHeight = 384
): void {
  if (preview === null) throw new Error("the block has no preview");
  Object.defineProperty(preview, "scrollHeight", { configurable: true, value: scrollHeight });
  Object.defineProperty(preview, "clientHeight", { configurable: true, value: clientHeight });
  const box = preview.parentElement;
  if (box !== null) {
    Object.defineProperty(box, "clientHeight", { configurable: true, value: boxHeight });
  }
}

function expectClosed(block: BlockParts): void {
  expect(block.reserved?.hasAttribute("data-open")).toBe(false);
  expect(block.opener?.getAttribute("aria-expanded")).toBe("false");
  expect(block.opener?.textContent).toBe("Show whole diagram");
}

test("a drawing taller than its box shows a control inside the box that opens it to full height and closes it again; a short one shows none", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    TWO_DIAGRAMS,
    ({ view }) => {
      const [tall, short] = blocks(view);
      if (!tall || !short) throw new Error("the document draws two code blocks");
      expect(tall.opener?.parentElement).toBe(tall.reserved);
      expect(tall.opener?.type).toBe("button");
      expect(tall.opener?.hidden, "the control waits for the drawing").toBe(true);
      drawnHeight(tall.preview, 1693);
      drawnHeight(short.preview, 182);
      const before = view.state.doc;

      requests[0]?.answer(diagram(view.dom.ownerDocument, "tall"));
      requests[1]?.answer(diagram(view.dom.ownerDocument, "short"));
      expect(tall.opener?.hidden).toBe(false);
      expect(
        tall.reserved?.firstElementChild,
        "the control stands in its own row above the box's scrolling drawing"
      ).toBe(tall.opener);
      expectClosed(tall);
      expect(short.opener?.hidden).toBe(true);

      drawnHeight(tall.preview, 1741, 1741);
      tall.opener?.click();
      expect(tall.reserved?.hasAttribute("data-open")).toBe(true);
      expect(tall.opener?.getAttribute("aria-expanded")).toBe("true");
      expect(tall.opener?.textContent).toBe("Show less");
      expect(tall.opener?.hidden, "an opened diagram keeps the control that closes it").toBe(false);

      drawnHeight(tall.preview, 1693);
      tall.opener?.click();
      expectClosed(tall);
      expect(tall.opener?.hidden).toBe(false);
      expect(view.state.doc, "opening and closing the diagram change no text").toBe(before);
    },
    { drawMermaid }
  );
});

test("an edit's redraw keeps an opened diagram open, and a refusal keeps its height and the focused control that closes it", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) =>
      withHeldRedraws((redraws) => {
        const [block] = blocks(view);
        if (!block?.reserved || !block.opener) throw new Error("the document draws a code block");
        drawnHeight(block.preview, 1693);
        requests[0]?.answer(diagram(view.dom.ownerDocument, "drawn"));
        block.opener.click();
        expect(block.reserved.hasAttribute("data-open")).toBe(true);

        typeInto(view, 0, "\n  B --> C");
        pendingRedraw(redraws).fire();
        requests[1]?.answer(diagram(view.dom.ownerDocument, "redrawn"));
        expect(shownDiagram(block)).toBe("redrawn");
        expect(block.reserved.hasAttribute("data-open")).toBe(true);
        expect(block.opener.hidden).toBe(false);

        Object.defineProperty(block.reserved, "offsetHeight", { configurable: true, value: 1741 });
        block.opener.focus();
        typeInto(view, 0, " -->");
        pendingRedraw(redraws).fire();
        requests[2]?.answer({ error: "Unable to render Mermaid diagram: Dangling Mermaid edge" });
        expect(block.reserved.dataset.state).toBe("refused");
        expect(block.status?.hidden).toBe(false);
        expect(
          block.reserved.style.height,
          "a peer's broken edit leaves the opened box at the height the reader saw"
        ).toBe("1741px");
        expect(block.reserved.hasAttribute("data-open")).toBe(true);
        expect(block.opener.hidden).toBe(false);
        expect(block.opener.textContent).toBe("Show less");
        expect(view.dom.ownerDocument.activeElement, "the control keeps the reader's focus").toBe(
          block.opener
        );

        typeInto(view, 0, " D");
        pendingRedraw(redraws).fire();
        requests[3]?.answer(diagram(view.dom.ownerDocument, "mended"));
        expect(shownDiagram(block)).toBe("mended");
        expect(block.reserved.style.height, "the mended drawing sets the opened height").toBe("");
        expect(block.reserved.hasAttribute("data-open")).toBe(true);

        typeInto(view, 0, " -->");
        pendingRedraw(redraws).fire();
        requests[4]?.answer({ error: "Unable to render Mermaid diagram: Dangling Mermaid edge" });
        expect(block.reserved.style.height).toBe("1741px");
        block.opener.click();
        expectClosed(block);
        expect(block.reserved.style.height, "closing gives the box its fixed height back").toBe("");
        expect(block.opener.hidden, "a closed refusal has no drawing to open").toBe(true);
      }),
    { drawMermaid }
  );
});

test("a drawing that shrinks to fit the whole box loses the control, though it is taller than the room beside the control", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) =>
      withHeldRedraws((redraws) => {
        const [block] = blocks(view);
        if (!block?.opener) throw new Error("the document draws a code block");
        drawnHeight(block.preview, 1693, 336, 384);
        requests[0]?.answer(diagram(view.dom.ownerDocument, "tall"));
        expect(block.opener.hidden).toBe(false);

        drawnHeight(block.preview, 360, 336, 384);
        typeInto(view, 0, " ");
        pendingRedraw(redraws).fire();
        requests[1]?.answer(diagram(view.dom.ownerDocument, "shorter"));
        expect(shownDiagram(block)).toBe("shorter");
        expect(block.opener.hidden, "360 px fits the 384 px box once the control goes").toBe(true);

        drawnHeight(block.preview, 400, 384, 384);
        typeInto(view, 0, " ");
        pendingRedraw(redraws).fire();
        requests[2]?.answer(diagram(view.dom.ownerDocument, "taller"));
        expect(block.opener.hidden, "400 px overflows the 384 px box").toBe(false);
      }),
    { drawMermaid }
  );
});

test("a press, a drag begun, a paste, a cut, a copy or a key aimed at a diagram's box never reaches the editor's handlers, while a hover or a drop does", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) => {
      const [block] = blocks(view);
      if (!block?.preview || !block.reserved) throw new Error("the document draws a code block");
      requests[0]?.answer(diagram(view.dom.ownerDocument, "drawn"));
      const reached: string[] = [];
      const types = [
        "beforeinput",
        "copy",
        "cut",
        "dragstart",
        "keydown",
        "keypress",
        "mousedown",
        "paste",
      ];
      const passing = ["mousemove", "drop"];
      view.setProps({
        handleDOMEvents: Object.fromEntries(
          [...types, ...passing].map((type) => [
            type,
            (_view: EditorView, event: Event) => {
              reached.push(`${type} at ${event.target === view.dom ? "the text" : "the box"}`);
              return true;
            },
          ])
        ),
      });
      for (const target of [block.preview, block.reserved]) {
        for (const type of types) {
          target.dispatchEvent(new window.Event(type, { bubbles: true, cancelable: true }));
        }
      }
      expect(reached, "the box keeps its events from the editor").toEqual([]);
      const heldHides: (() => void)[] = [];
      const timers = spyOn(globalThis, "setTimeout").mockImplementation(((hide: () => void) => {
        heldHides.push(hide);
        return 0;
      }) as unknown as typeof setTimeout);
      try {
        for (const type of passing) {
          block.preview.dispatchEvent(new window.Event(type, { bubbles: true }));
        }
      } finally {
        timers.mockRestore();
      }
      for (const hide of heldHides) hide();
      expect(
        reached,
        "a hover or a drop over the box still reaches the editor's plugins, the drop indicator among them"
      ).toEqual(passing.map((type) => `${type} at the box`));
      reached.length = 0;
      for (const type of types) {
        view.dom.dispatchEvent(new window.Event(type, { bubbles: true, cancelable: true }));
      }
      expect(reached, "the same events aimed at the text reach the editor").toEqual(
        types.map((type) => `${type} at the text`)
      );
    },
    { drawMermaid }
  );
});

test("a click on a drawing leaves the editor's caret where it was, and keys, a cut or a paste made while the page's selection lies in the drawing change no text", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    TWO_DIAGRAMS,
    ({ view }) => {
      const [block] = blocks(view);
      if (!block?.preview || !block.reserved) throw new Error("the document draws a code block");
      requests[0]?.answer(diagram(view.dom.ownerDocument, "drawn"));
      const page = view.dom.ownerDocument;
      const selection = page.getSelection();
      const drawn = block.preview.shadowRoot?.querySelector("rect");
      if (!selection || !drawn) throw new Error("the page has no selection or the box no drawing");
      const inIntro = TextSelection.create(view.state.doc, 3);
      view.focus();
      view.dispatch(view.state.tr.setSelection(inIntro));
      expect(view.hasFocus(), "the editor holds the focus, as after a reader's click").toBe(true);
      const doc = view.state.doc;
      const box = block.reserved;
      const where = Array.prototype.indexOf.call(box.childNodes, block.preview);
      const inDrawing: [string, () => void][] = [
        ["a click, as Chromium and WebKit report it", () => selection.collapse(box, where)],
        [
          "a double-click on a word, as Chromium and WebKit report it",
          () => selection.setBaseAndExtent(box, where, box, where + 1),
        ],
        ["a node of the drawing", () => selection.collapse(drawn, 0)],
      ];
      for (const [name, select] of inDrawing) {
        view.dispatch(view.state.tr.setSelection(inIntro));
        select();
        page.dispatchEvent(new window.Event("selectionchange"));
        expect(view.state.selection.eq(inIntro), `${name}: the caret stays in the intro`).toBe(
          true
        );
        const prevented: string[] = [];
        const events: Event[] = [
          new window.KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter" }),
          new window.KeyboardEvent("keydown", {
            bubbles: true,
            cancelable: true,
            key: "Backspace",
          }),
          new window.KeyboardEvent("keypress", {
            bubbles: true,
            cancelable: true,
            charCode: 120,
            key: "x",
          }),
          new window.InputEvent("beforeinput", {
            bubbles: true,
            cancelable: true,
            data: "x",
            inputType: "insertText",
          }),
          new window.Event("cut", { bubbles: true, cancelable: true }),
          new window.Event("paste", { bubbles: true, cancelable: true }),
        ];
        for (const event of events) {
          view.dom.dispatchEvent(event);
          if (event.defaultPrevented) prevented.push(event.type);
        }
        expect(view.state.doc.eq(doc), `${name}: no key, cut or paste changed the text`).toBe(true);
        expect(prevented, `${name}: the browser makes no edit of its own`).toEqual([
          "beforeinput",
          "cut",
          "paste",
        ]);
      }
      const intro = view.domAtPos(3);
      selection.collapse(intro.node, intro.offset);
      page.dispatchEvent(new window.Event("selectionchange"));
      view.dom.dispatchEvent(
        new window.KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter" })
      );
      expect(
        view.state.doc.childCount,
        "with the page's selection back in the intro, Enter splits it, so the keys above were read"
      ).toBe(doc.childCount + 1);
      selection.collapse(block.code, 0);
      page.dispatchEvent(new window.Event("selectionchange"));
      expect(
        view.state.selection.$head.parent.type.name,
        "a caret placed in the diagram's source is still the editor's caret"
      ).toBe("code_block");
    },
    { drawMermaid }
  );
});

test("a refusal for superseded source does not collapse an open diagram during the redraw delay", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) =>
      withHeldRedraws((redraws) => {
        const [block] = blocks(view);
        if (!block) throw new Error("the document draws a code block");
        drawnHeight(block.preview, 1693);
        requests[0]?.answer(diagram(view.dom.ownerDocument, "original"));
        block.opener?.click();

        typeInto(view, 0, "\n  B -->");
        pendingRedraw(redraws).fire();
        typeInto(view, 0, " C");
        requests[1]?.answer({ error: "Dangling Mermaid edge" });

        expect(shownDiagram(block)).toBe("original");
        expect(block.opener?.getAttribute("aria-expanded")).toBe("true");
        pendingRedraw(redraws).fire();
        requests[2]?.answer(diagram(view.dom.ownerDocument, "corrected"));
        expect(shownDiagram(block)).toBe("corrected");
      }),
    { drawMermaid }
  );
});

test("an overflowing diagram joins the tab order only while the view is read-only", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ handle, view }) =>
      withHeldRedraws((redraws) => {
        const [block] = blocks(view);
        if (!block?.preview) throw new Error("the document draws a code block");
        drawnHeight(block.preview, 220);
        Object.defineProperty(block.preview, "clientWidth", { configurable: true, value: 320 });
        Object.defineProperty(block.preview, "scrollWidth", { configurable: true, value: 800 });
        requests[0]?.answer(diagram(view.dom.ownerDocument, "wide", "800"));

        expect(block.opener?.hidden).toBe(true);
        expect(view.editable).toBe(true);
        expect(block.preview.hasAttribute("tabindex")).toBe(false);
        handle.setAccess("read");
        expect(view.editable).toBe(false);
        expect(block.preview.getAttribute("tabindex")).toBe("0");
        handle.setAccess("edit");
        expect(view.editable).toBe(true);
        expect(block.preview.hasAttribute("tabindex")).toBe(false);
        handle.setAccess("read");
        expect(block.preview.getAttribute("tabindex")).toBe("0");

        typeInto(view, 0, " -->");
        pendingRedraw(redraws).fire();
        requests[1]?.answer({ error: "Dangling Mermaid edge" });
        expect(block.preview.hasAttribute("tabindex")).toBe(false);
      }),
    { drawMermaid }
  );
});

function placed(element: Element, top: number, height = 20, left = 10): void {
  Object.defineProperty(element, "getBoundingClientRect", {
    configurable: true,
    value: () => ({ bottom: top + height, height, left, right: left + 100, top, width: 100 }),
  });
}

test("a diagram reveals its clipped selection endpoint without reacting to nearby selections", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  const listening = new Map<string, number>();
  const listenerIds = new Map<unknown, number>();
  const watched = ["keydown", "pointercancel", "pointerdown", "pointerup", "selectionchange"];
  const count = (calls: unknown[][], change: number) => {
    for (const [type, listener, capture] of calls) {
      if (typeof type !== "string" || !watched.includes(type) || capture !== true) continue;
      if (!listenerIds.has(listener)) listenerIds.set(listener, listenerIds.size);
      const key = `${type} ${listenerIds.get(listener)}`;
      listening.set(key, (listening.get(key) ?? 0) + change);
    }
  };
  await withMarksEditor(
    `${ONE_DIAGRAM}\n`.repeat(16),
    ({ view }) => {
      const [block] = blocks(view);
      if (!block?.preview || !block.reserved) throw new Error("the document draws a code block");
      const document = view.dom.ownerDocument;
      let onSelection: (() => void) | undefined;
      document.addEventListener("selectionchange", () => onSelection?.(), true);
      const adding = spyOn(document, "addEventListener");
      const removing = spyOn(document, "removeEventListener");
      drawnHeight(block.preview, 1000);
      Object.defineProperty(block.preview, "clientWidth", { configurable: true, value: 100 });
      expect(requests).toHaveLength(16);
      for (const request of requests) request.answer(diagram(view.dom.ownerDocument, "drawn"));
      const drawing = block.preview.shadowRoot?.querySelector("svg");
      if (!drawing) throw new Error("the block shows its drawing");
      const label = (text: string, top: number, left?: number) => {
        const element = drawing.appendChild(
          document.createElementNS("http://www.w3.org/2000/svg", "text")
        );
        const word = element.appendChild(document.createTextNode(text));
        const reveal = mock((_options?: ScrollIntoViewOptions) => undefined);
        Object.defineProperty(element, "scrollIntoView", { configurable: true, value: reveal });
        placed(element, top, 20, left);
        return { reveal, word };
      };
      placed(block.preview, 0, 384);
      const shown = label("Tool 1", 100);
      const hidden = label("Tool 15", 900);
      const sideways = label("Rightmost tool", 100, 900);
      const selection = (
        focusNode: Node,
        direction: string,
        start: Node,
        end: Node,
        collapsed = false
      ): Pick<Selection, "direction" | "focusNode" | "getComposedRanges"> => ({
        direction,
        focusNode,
        getComposedRanges: () => [
          {
            collapsed,
            endContainer: end,
            endOffset: collapsed ? 0 : 1,
            startContainer: start,
            startOffset: 0,
          },
        ],
      });
      const selected = spyOn(document, "getSelection");
      const change = (chosen: Pick<Selection, "direction" | "focusNode" | "getComposedRanges">) => {
        selected.mockClear();
        selected.mockReturnValue(chosen as Selection);
        document.dispatchEvent(new window.Event("selectionchange"));
      };

      change(selection(block.code, "forward", hidden.word, hidden.word));
      expect(hidden.reveal, "a selection outside the drawing moves nothing").not.toHaveBeenCalled();
      const otherEditor = document.body.appendChild(document.createElement("div"));
      otherEditor.contentEditable = "true";
      const otherText = otherEditor.appendChild(document.createTextNode("Other editor"));
      change(selection(otherText, "forward", otherText, otherText));
      expect(
        hidden.reveal,
        "another editor's selection leaves the drawing alone"
      ).not.toHaveBeenCalled();
      otherEditor.remove();

      change(selection(hidden.word, "none", hidden.word, hidden.word, true));
      expect(
        hidden.reveal,
        "a collapsed caret leaves the reader's scroll alone"
      ).not.toHaveBeenCalled();

      block.opener?.click();
      expect(block.reserved?.hasAttribute("data-open")).toBe(true);
      change(selection(block.reserved, "forward", sideways.word, sideways.word));
      expect(sideways.reveal, "an open box can still hide a result sideways").toHaveBeenCalledTimes(
        1
      );
      block.opener?.click();

      const field = document.body.appendChild(document.createElement("input"));
      selected.mockReturnValue(
        selection(block.preview, "forward", hidden.word, hidden.word) as Selection
      );
      field.dispatchEvent(new window.Event("selectionchange", { bubbles: true }));
      expect(
        hidden.reveal,
        "a text field's selection change leaves the drawing alone"
      ).not.toHaveBeenCalled();
      field.remove();

      change(selection(block.preview, "forward", shown.word, shown.word));
      expect(shown.reveal, "a word the reader can see stays where it is").not.toHaveBeenCalled();

      change(selection(block.preview, "forward", hidden.word, shown.word));
      expect(
        hidden.reveal,
        "a drag that ends on a word the reader sees moves nothing, though it began out of view"
      ).not.toHaveBeenCalled();
      expect(shown.reveal).not.toHaveBeenCalled();

      change(selection(block.reserved, "backward", hidden.word, shown.word));
      expect(
        hidden.reveal,
        "the moving end of a backward selection is its start"
      ).toHaveBeenCalledTimes(1);

      change(selection(block.reserved, "forward", hidden.word, hidden.word));
      expect(hidden.reveal, "a found word out of view comes into view").toHaveBeenCalledTimes(2);
      expect(hidden.reveal.mock.calls[1]?.[0]).toEqual({ block: "nearest", inline: "nearest" });
      expect(shown.reveal).not.toHaveBeenCalled();

      change(selection(hidden.word, "forward", hidden.word, hidden.word));
      expect(
        hidden.reveal,
        "an engine that names the node inside the drawing, not its box, is answered too"
      ).toHaveBeenCalledTimes(3);
      change(selection(shown.word, "forward", hidden.word, shown.word));
      expect(hidden.reveal).toHaveBeenCalledTimes(3);
      expect(shown.reveal).not.toHaveBeenCalled();

      onSelection = () => view.dispatch(view.state.tr.delete(0, view.state.doc.content.size));
      change(selection(block.reserved, "forward", hidden.word, hidden.word));
      onSelection = undefined;
      expect(blocks(view), "the diagram's block is gone").toHaveLength(0);
      change(selection(block.reserved, "forward", hidden.word, hidden.word));
      expect(hidden.reveal, "a removed block no longer answers a selection").toHaveBeenCalledTimes(
        3
      );
      expect(selected.mock.calls, "removed diagrams release their listeners").toHaveLength(0);
      count(adding.mock.calls, 1);
      count(removing.mock.calls, -1);
      expect(
        listening.size,
        "each of the 16 drawings listened for selection changes and the reader's presses and keys"
      ).toBe(16 * watched.length);
      expect(
        [...listening.values()].filter((left) => left > 0),
        "every listener a drawing added was removed with its block"
      ).toEqual([]);
    },
    { drawMermaid }
  );
});

test("a find that selects the clipped end of a wide label scrolls the box to that end, though the label's start shows", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) => {
      const [block] = blocks(view);
      if (!block?.preview || !block.reserved) throw new Error("the document draws a code block");
      const document = view.dom.ownerDocument;
      drawnHeight(block.preview, 1000);
      Object.defineProperty(block.preview, "clientWidth", { configurable: true, value: 100 });
      requests[0]?.answer(diagram(document, "drawn"));
      const drawing = block.preview.shadowRoot?.querySelector("svg");
      if (!drawing) throw new Error("the block shows its drawing");
      const element = drawing.appendChild(
        document.createElementNS("http://www.w3.org/2000/svg", "text")
      );
      const word = element.appendChild(document.createTextNode("Fetch the rake from the far shed"));
      const reveal = mock((_options?: ScrollIntoViewOptions) => undefined);
      Object.defineProperty(element, "scrollIntoView", { configurable: true, value: reveal });
      placed(element, 100, 20, 10);
      placed(block.preview, 0, 384);
      const realRange = document.createRange.bind(document);
      spyOn(document, "createRange").mockImplementation(() => {
        const range = realRange();
        Object.defineProperty(range, "getClientRects", {
          value: () => [
            {
              bottom: 120,
              height: 20,
              left: 10 + range.startOffset * 10,
              right: 10 + range.endOffset * 10,
              top: 100,
              width: (range.endOffset - range.startOffset) * 10,
            },
          ],
        });
        return range;
      });
      const select = (start: number, end: number) => {
        spyOn(document, "getSelection").mockReturnValue({
          direction: "forward",
          focusNode: word,
          getComposedRanges: () => [
            {
              collapsed: false,
              endContainer: word,
              endOffset: end,
              startContainer: word,
              startOffset: start,
            },
          ],
        } as unknown as Selection);
        document.dispatchEvent(new window.Event("selectionchange"));
      };

      select(0, 5);
      expect(reveal, "a find whose end shows moves nothing").not.toHaveBeenCalled();
      expect(block.preview.scrollLeft).toBe(0);
      select(28, word.length);
      expect(reveal, "the label's start shows, but the found end is clipped").toHaveBeenCalledTimes(
        1
      );
      expect(
        block.preview.scrollLeft,
        "the box scrolls the found words in beside its right edge"
      ).toBe(220);
    },
    { drawMermaid }
  );
});

test("a reader's own press, drag or selecting key never scrolls a box, while a find made with no input in the page does", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) => {
      const [block] = blocks(view);
      if (!block?.reserved || !block.preview) throw new Error("the document draws a code block");
      const document = view.dom.ownerDocument;
      drawnHeight(block.preview, 1000);
      Object.defineProperty(block.preview, "clientWidth", { configurable: true, value: 100 });
      requests[0]?.answer(diagram(document, "drawn"));
      const svg = block.preview.shadowRoot?.querySelector("svg");
      if (!svg) throw new Error("the block shows its drawing");
      const element = svg.appendChild(
        document.createElementNS("http://www.w3.org/2000/svg", "text")
      );
      const word = element.appendChild(document.createTextNode("Tool 15"));
      const reveal = mock((_options?: ScrollIntoViewOptions) => undefined);
      Object.defineProperty(element, "scrollIntoView", { configurable: true, value: reveal });
      placed(element, 900);
      placed(block.preview, 0, 384);
      spyOn(document, "getSelection").mockReturnValue({
        direction: "backward",
        focusNode: block.reserved,
        getComposedRanges: () => [
          {
            collapsed: false,
            endContainer: word,
            endOffset: 7,
            startContainer: word,
            startOffset: 0,
          },
        ],
      } as unknown as Selection);
      let now = 10_000;
      spyOn(performance, "now").mockImplementation(() => now);
      const input = (type: string, fields: Record<string, unknown>) => {
        const event = new window.Event(type, { bubbles: true });
        for (const [name, value] of Object.entries(fields)) {
          Object.defineProperty(event, name, { value });
        }
        document.dispatchEvent(event);
      };
      const key = (name: string, held: { ctrlKey?: boolean; shiftKey?: boolean } = {}) =>
        input("keydown", { ctrlKey: false, key: name, metaKey: false, shiftKey: false, ...held });
      const selectionMoved = () => document.dispatchEvent(new window.Event("selectionchange"));

      input("pointerdown", { pointerId: 1 });
      now += 2_000;
      selectionMoved();
      expect(
        reveal,
        "a selection made while the reader's pointer is held moves nothing"
      ).not.toHaveBeenCalled();
      input("pointerup", { pointerId: 1 });
      now += 100;
      selectionMoved();
      expect(reveal, "the selection a press leaves behind moves nothing").not.toHaveBeenCalled();
      now += 600;
      selectionMoved();
      expect(reveal, "a find with no input in the page reveals its word").toHaveBeenCalledTimes(1);

      for (const [name, held] of [
        ["ArrowUp", { shiftKey: true }],
        ["Home", { shiftKey: true }],
        ["a", { ctrlKey: true }],
      ] as const) {
        now += 600;
        key(name, held);
        now += 50;
        selectionMoved();
        expect(
          reveal,
          `a selection the reader extends with ${name} moves nothing`
        ).toHaveBeenCalledTimes(1);
      }
      now += 600;
      key("F3");
      selectionMoved();
      expect(reveal, "a find's next match, asked for with F3, is revealed").toHaveBeenCalledTimes(
        2
      );
      key("g", { ctrlKey: true });
      selectionMoved();
      expect(
        reveal,
        "a find's next match, asked for with Control+G, is revealed"
      ).toHaveBeenCalledTimes(3);

      input("pointerdown", { pointerId: 2 });
      input("pointercancel", { pointerId: 2 });
      now += 600;
      selectionMoved();
      expect(reveal, "a cancelled pointer no longer holds the reveal back").toHaveBeenCalledTimes(
        4
      );
    },
    { drawMermaid }
  );
});

test("an engine whose getComposedRanges takes shadow roots only as arguments still reveals a clipped find, and one without it raises no error", async () => {
  const { drawMermaid, requests } = fakeDrawer();
  await withMarksEditor(
    ONE_DIAGRAM,
    ({ view }) => {
      const [block] = blocks(view);
      if (!block?.reserved || !block.preview) throw new Error("the document draws a code block");
      const document = view.dom.ownerDocument;
      drawnHeight(block.preview, 1000);
      Object.defineProperty(block.preview, "clientWidth", { configurable: true, value: 100 });
      requests[0]?.answer(diagram(document, "drawn"));
      const drawing = block.preview.shadowRoot;
      const svg = drawing?.querySelector("svg");
      if (!drawing || !svg) throw new Error("the block shows its drawing");
      const element = svg.appendChild(
        document.createElementNS("http://www.w3.org/2000/svg", "text")
      );
      const word = element.appendChild(document.createTextNode("Tool 15"));
      const reveal = mock((_options?: ScrollIntoViewOptions) => undefined);
      Object.defineProperty(element, "scrollIntoView", { configurable: true, value: reveal });
      placed(element, 900);
      placed(block.preview, 0, 384);
      const errors: unknown[] = [];
      const onError = (event: ErrorEvent) => errors.push(event.error);
      window.addEventListener("error", onError);
      const selected = spyOn(document, "getSelection");
      try {
        selected.mockReturnValue({
          direction: "forward",
          focusNode: block.reserved,
          getComposedRanges: (...roots: unknown[]) => {
            if (!(roots[0] instanceof window.ShadowRoot)) {
              throw new TypeError(
                "Argument 1 ('shadowRoots') to DOMSelection.getComposedRanges must be an instance of ShadowRoot"
              );
            }
            return [
              {
                collapsed: false,
                endContainer: word,
                endOffset: 7,
                startContainer: word,
                startOffset: 0,
              },
            ];
          },
        } as unknown as Selection);
        document.dispatchEvent(new window.Event("selectionchange"));
        expect(reveal, "the older form of the call finds the clipped word").toHaveBeenCalledTimes(
          1
        );

        selected.mockReturnValue({
          direction: "forward",
          focusNode: block.reserved,
        } as unknown as Selection);
        document.dispatchEvent(new window.Event("selectionchange"));
      } finally {
        window.removeEventListener("error", onError);
      }
      expect(errors, "the selection listener took each engine's answer without an error").toEqual(
        []
      );
      expect(reveal).toHaveBeenCalledTimes(1);
    },
    { drawMermaid }
  );
});
