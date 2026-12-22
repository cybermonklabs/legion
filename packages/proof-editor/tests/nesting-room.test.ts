import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { EditorState, type Plugin, TextSelection } from "@milkdown/kit/prose/state";
import {
  Decoration,
  DecorationSet,
  EditorView,
  type NodeViewConstructor,
} from "@milkdown/kit/prose/view";
import { HTMLElement as SharedHTMLElement } from "happy-dom";
import { createHeadlessProof } from "../src/lib-headless";
import { nestingRoom, nestingRoomPlugin } from "../src/nesting-room";
import { withDomWindow } from "./dom-window";
import { typeText, withMarksEditor } from "./marks-editor";

/** What drawFonts replaced, put back after each test. Every happy-dom Window in this process
 *  shares one HTMLElement class, so a replacement left in place would measure the elements of the
 *  test files that run after this one, and shadow their own stubs of Element's method. */
const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
});

/** HTMLElement's own `getBoundingClientRect`, if any, as this file found it. */
const foundMeasure = Object.getOwnPropertyDescriptor(
  SharedHTMLElement.prototype,
  "getBoundingClientRect"
);

/** Happy-dom lays nothing out; the probes use 100px for body text and 300px for headings. */
function drawFonts(view: EditorView): void {
  const document = view.dom.ownerDocument;
  const window = document.defaultView;
  if (window === null) throw new Error("the editor's document has no window");
  const sheet = document.createElement("style");
  sheet.textContent = "p, li, blockquote { font-size: 10px; } h1, h2 { font-size: 30px; }";
  document.head.append(sheet);
  const prototype = window.HTMLElement.prototype;
  const own = Object.getOwnPropertyDescriptor(prototype, "getBoundingClientRect");
  const measure = prototype.getBoundingClientRect;
  prototype.getBoundingClientRect = function (this: HTMLElement): DOMRect {
    if (this.textContent !== "0".repeat(20)) return measure.call(this);
    return new window.DOMRect(0, 0, Number.parseFloat(this.style.fontSize) * 10, 10);
  };
  restores.push(() => {
    if (own === undefined) Reflect.deleteProperty(prototype, "getBoundingClientRect");
    else Object.defineProperty(prototype, "getBoundingClientRect", own);
  });
}

/** Waits out the frames the editor's reading of its fonts runs in. */
async function frames(view: EditorView): Promise<void> {
  const window = view.dom.ownerDocument.defaultView;
  if (window === null) throw new Error("the editor's document has no window");
  for (let frame = 0; frame < 2; frame += 1) {
    const { promise, resolve } = Promise.withResolvers<void>();
    window.requestAnimationFrame(() => resolve());
    await promise;
  }
}

/** Resolve the gate's inherited room in the same synthetic font metrics as drawFonts. */
function rooms(view: EditorView, selector: string): number[] {
  const window = view.dom.ownerDocument.defaultView;
  if (window === null) throw new Error("the editor's document has no window");
  return [...view.dom.querySelectorAll<HTMLElement>(selector)].map((element) => {
    const style = window.getComputedStyle(element);
    // Happy-dom exposes own custom properties only; the browser inherits these declarations.
    let room = "";
    for (let at: HTMLElement | null = element; at !== null && room === ""; at = at.parentElement) {
      room = at.style.getPropertyValue("--proof-nesting-room").trim();
    }
    if (room === "" || room === "20ch") return Number.parseFloat(style.fontSize) * 10;
    if (/^\d+(?:\.\d+)?px$/.test(room)) return Number.parseFloat(room);
    throw new Error(`unexpected font room ${room}`);
  });
}

test("every list item above a heading keeps room for twenty zeros of the heading's font", async () => {
  await withMarksEditor(
    "- a\n  - b\n    - # Heading\n      c\n",
    async ({ view }) => {
      await frames(view);
      // The outer item holds the heading; the items inside inherit its room.
      expect(rooms(view, "li")).toEqual([300, 300, 300]);
    },
    { beforeBuild: drawFonts }
  );
});

test("a branch whose text is in its own font keeps its own 20ch inside one that keeps more", async () => {
  await withMarksEditor(
    "- a\n  - # Heading\n  - b\n    - c\n",
    async ({ view }) => {
      await frames(view);
      expect(rooms(view, "li")).toEqual([300, 300, 100, 100]);
    },
    { beforeBuild: drawFonts }
  );
});

test("levels whose text is all in their own font are given no room", async () => {
  await withMarksEditor(
    "- a\n  - b\n\n> q\n>\n> > r\n",
    async ({ view }) => {
      await frames(view);
      expect(rooms(view, "li, blockquote")).toEqual([100, 100, 100, 100]);
    },
    { beforeBuild: drawFonts }
  );
});

test("a quote above a heading keeps its room, and gives it up once the heading goes", async () => {
  await withMarksEditor(
    "> a\n>\n> > # Heading\n",
    async ({ handle, view }) => {
      await frames(view);
      expect(rooms(view, "blockquote")).toEqual([300, 300]);
      handle.setMarkdown("> a\n>\n> > Heading\n");
      await frames(view);
      expect(rooms(view, "blockquote")).toEqual([100, 100]);
    },
    { access: "edit", beforeBuild: drawFonts }
  );
});

test("new view props refresh fonts on existing heading elements", async () => {
  const corpus = JSON.parse(
    readFileSync(
      new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
      "utf8"
    )
  ) as { name: string; markdown: string }[];
  const entry = corpus.find(({ name }) => name === "list-nested-33-deep-with-headings");
  if (entry === undefined) throw new Error("the canonical heading document is missing");
  await withMarksEditor(
    entry.markdown,
    async ({ view }) => {
      await frames(view);
      const sheet = view.dom.ownerDocument.createElement("style");
      sheet.textContent = "h1 { font-size: 45px; }";
      view.dom.ownerDocument.head.append(sheet);
      view.setProps({});
      await frames(view);
      expect(rooms(view, "li")[0]).toBe(450);
    },
    { beforeBuild: drawFonts }
  );
});

/** Runs `run` on a view of `markdown`, drawn in `drawFonts`'s fonts, whose one plugin is this
 *  module's, once its first reading is done: every frame the view asks for, every font it reads
 *  and every room it writes is this plugin's. */
async function withRoomsView(
  markdown: string,
  run: (view: EditorView, plugin: Plugin<DecorationSet>) => Promise<void>
): Promise<void> {
  const { parseMarkdown, schema } = await createHeadlessProof();
  await withDomWindow(async (window) => {
    const mount = window.document.body.appendChild(window.document.createElement("div"));
    const plugin = nestingRoom();
    const view = new EditorView(mount as unknown as HTMLElement, {
      state: EditorState.create({ doc: parseMarkdown(markdown), plugins: [plugin], schema }),
    });
    try {
      drawFonts(view);
      await frames(view);
      await run(view, plugin);
    } finally {
      view.destroy();
    }
  });
}

/** Six frames include a room write and any reading it accidentally schedules. The wait uses the
 *  unwrapped frame method, so only production work counts, including other installed plugins. */
async function workFor(
  view: EditorView,
  plugin: Plugin<DecorationSet>,
  act: () => void,
  read?: Set<Element>
): Promise<{ frames: number; reads: number; writes: number }> {
  const window = view.dom.ownerDocument.defaultView;
  if (window === null) throw new Error("the editor's document has no window");
  const request = window.requestAnimationFrame;
  const computed = window.getComputedStyle;
  const dispatch = view.dispatch;
  const work = { frames: 0, reads: 0, writes: 0 };
  window.requestAnimationFrame = (callback) => {
    work.frames += 1;
    return request.call(window, callback);
  };
  window.getComputedStyle = (element, pseudo) => {
    if (view.dom.contains(element)) work.reads += 1;
    read?.add(element);
    return computed.call(window, element, pseudo);
  };
  view.dispatch = (transaction) => {
    if (transaction.getMeta(plugin) !== undefined) work.writes += 1;
    dispatch.call(view, transaction);
  };
  try {
    act();
    for (let frame = 0; frame < 6; frame += 1) {
      const { promise, resolve } = Promise.withResolvers<void>();
      request.call(window, () => resolve());
      await promise;
    }
    return work;
  } finally {
    window.requestAnimationFrame = request;
    window.getComputedStyle = computed;
    view.dispatch = dispatch;
  }
}

/** Where the text of `view`'s last text block ends. */
function endOfLastText(view: EditorView): number {
  let end = 0;
  view.state.doc.descendants((node, position) => {
    if (node.isTextblock) end = position + node.nodeSize - 1;
  });
  return end;
}

/** A list of one item and one of a hundred, each item holding a list of two. */
const LISTS = [1, 100].map((items) => "- item\n  - child one\n  - child two\n".repeat(items));

test("typing in a nested list asks for no frame and reads no font, however long the list", async () => {
  for (const markdown of LISTS) {
    await withRoomsView(markdown, async (view, plugin) => {
      for (const character of "abcd") {
        const work = await workFor(view, plugin, () => {
          view.dispatch(view.state.tr.insertText(character, endOfLastText(view)));
        });
        // No frame asked for means no reading ran: no walk of the drawing, no font read and no
        // decoration computed, for a list of one item as for one of a hundred.
        expect(work).toEqual({ frames: 0, reads: 0, writes: 0 });
      }
      const end = endOfLastText(view);
      const marked = await workFor(view, plugin, () => {
        view.dispatch(view.state.tr.addMark(end - 4, end, view.state.schema.marks.strong.create()));
      });
      // The authored mark wraps typed text this way, and inline elements change no block font.
      expect(marked).toEqual({ frames: 0, reads: 0, writes: 0 });
      expect([...view.dom.querySelectorAll("p")].at(-1)?.textContent).toBe("child twoabcd");
    });
  }
});

test("Milkdown heading-id synchronization reads no unrelated font while typing in a long list", async () => {
  for (const markdown of LISTS) {
    await withMarksEditor(
      `${markdown}  - ## Heading\n`,
      async ({ view }) => {
        await frames(view);
        const unrelated = view.dom.querySelector("p");
        if (unrelated === null) throw new Error("the list's paragraph is not drawn");
        view.dispatch(
          view.state.tr.setSelection(TextSelection.create(view.state.doc, endOfLastText(view)))
        );
        await frames(view);
        let text = "Heading";
        for (const character of "abcd") {
          const read = new Set<Element>();
          await workFor(view, nestingRoomPlugin.plugin(), () => typeText(view, character), read);
          text += character;
          const heading = view.dom.querySelector("h2");
          expect(heading?.textContent).toBe(text);
          expect(heading?.id).toBe(text.toLowerCase());
          expect(read.has(unrelated)).toBe(false);
          expect(rooms(view, "li").at(-1)).toBe(300);
        }
      },
      {
        access: "edit",
        beforeBuild: (view) => {
          drawFonts(view);
          const sheet = view.dom.ownerDocument.createElement("style");
          sheet.textContent =
            ".outline-\\[\\#000\\] { color: black; } " +
            "#root h1, #review-margin p { font-size: 10px; }";
          view.dom.ownerDocument.head.append(sheet);
        },
      }
    );
  }
});

test("a synchronized heading id refreshes its own font and fonts outside its subtree", async () => {
  for (const selector of ["h2#headingax", 'h2[id$="ax"]']) {
    await withMarksEditor(
      "- item\n  - ## Heading\n\n> # Other\n",
      async ({ view }) => {
        await frames(view);
        expect(rooms(view, "li, blockquote")).toEqual([300, 300, 300]);
        const heading = view.dom.querySelector("h2");
        if (heading === null) throw new Error("the heading is not drawn");
        const end = view.posAtDOM(heading, 0) + heading.textContent.length;
        view.dispatch(view.state.tr.insertText("a", end));
        await frames(view);
        expect(view.dom.querySelector("h2")?.id).toBe("headinga");
        const sheet = view.dom.ownerDocument.createElement("style");
        sheet.textContent =
          `${selector} { font-size: 40px; } ` +
          `body:has(${selector}) blockquote h1 { font-size: 45px; }`;
        view.dom.ownerDocument.head.append(sheet);
        view.dispatch(view.state.tr.insertText("x", end + 1));
        await frames(view);
        expect(view.dom.querySelector("h2")?.id).toBe("headingax");
        expect(rooms(view, "li, blockquote")).toEqual([400, 400, 450]);
        view.dispatch(view.state.tr.delete(end + 1, end + 2));
        await frames(view);
        expect(view.dom.querySelector("h2")?.id).toBe("headinga");
        expect(rooms(view, "li, blockquote")).toEqual([300, 300, 300]);
      },
      { access: "edit", beforeBuild: drawFonts }
    );
  }
});

test("CSSOM changes inside a kept group and sheet refresh contextual heading fonts", async () => {
  await withMarksEditor(
    "- item\n  - ## Heading\n\n> # Other\n",
    async ({ view }) => {
      await frames(view);
      const document = view.dom.ownerDocument;
      const element = document.createElement("style");
      element.textContent =
        "@media all { h2#unrelated { font-size: 40px; } " +
        "body:has(h2#unrelated) blockquote h1 { font-size: 45px; } }";
      document.head.append(element);
      const sheet = element.sheet;
      const group = sheet?.cssRules[0] as CSSMediaRule | undefined;
      const heading = view.dom.querySelector("h2");
      const remote = view.dom.querySelector("blockquote h1");
      if (sheet === null || group === undefined || heading === null || remote === null) {
        throw new Error("the headings or stylesheet are not drawn");
      }
      const end = view.posAtDOM(heading, 0) + heading.textContent.length;
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, end)).insertText("a", end)
      );
      await frames(view);
      expect(rooms(view, "li, blockquote")).toEqual([300, 300, 300]);
      group.deleteRule(1);
      group.deleteRule(0);
      group.insertRule("h2#headingax { font-size: 40px; }", 0);
      group.insertRule("body:has(h2#headingax) blockquote h1 { font-size: 45px; }", 1);
      // happy-dom does not invalidate computed styles after CSSOM edits. Reassigning the same
      // adopted sheets changes neither the editor DOM nor the dependency snapshot.
      document.adoptedStyleSheets = [...document.adoptedStyleSheets];
      const read = new Set<Element>();
      await workFor(
        view,
        nestingRoomPlugin.plugin(),
        () => view.dispatch(view.state.tr.insertText("x", end + 1)),
        read
      );
      expect(element.sheet).toBe(sheet);
      expect(sheet.cssRules[0]).toBe(group);
      expect(view.dom.querySelector("h2")?.id).toBe("headingax");
      expect(rooms(view, "li, blockquote")).toEqual([400, 400, 450]);
      expect(read.has(remote)).toBe(true);
      group.deleteRule(1);
      group.deleteRule(0);
      group.insertRule("h2#unrelated { font-size: 40px; }", 0);
      group.insertRule("body:has(h2#unrelated) blockquote h1 { font-size: 45px; }", 1);
      document.adoptedStyleSheets = [...document.adoptedStyleSheets];
      view.dispatch(view.state.tr.delete(end + 1, end + 2));
      await frames(view);
      expect(rooms(view, "li, blockquote")).toEqual([300, 300, 300]);
    },
    { access: "edit", beforeBuild: drawFonts }
  );
});

/** Counts each time the plugin judges `rule`: its judgment reads a rule's `initialValue` (an
 *  `@property` rule's), which happy-dom's style matching never reads, so an own getter on this one
 *  rule counts that rule's judgments and nothing else. */
function countJudgments(rule: CSSRule): { judgments: number } {
  const count = { judgments: 0 };
  Object.defineProperty(rule, "initialValue", {
    configurable: true,
    get(): undefined {
      count.judgments += 1;
      return undefined;
    },
  });
  return count;
}

/** A style element holding `text`, appended to the head of `view`'s document, and its first rule. */
function addSheet(view: EditorView, text: string): { element: HTMLStyleElement; rule: CSSRule } {
  const element = view.dom.ownerDocument.createElement("style");
  element.textContent = text;
  view.dom.ownerDocument.head.append(element);
  const rule = element.sheet?.cssRules[0];
  if (rule === undefined) throw new Error(`the sheet ${text} holds no rule`);
  return { element, rule };
}

test("a rule judged once is not judged again while other sheets change around it", async () => {
  await withRoomsView("> # Heading\n", async (view) => {
    const { rule } = addSheet(view, ".proof-nesting-kept p { font-size: 10px; }");
    const count = countJudgments(rule);
    const toggled = addSheet(view, ".proof-nesting-toggled p { font-size: 10px; }").element;
    for (let reading = 0; reading < 4; reading += 1) {
      // Each reading meets sheets other than the last reading's: one taken out or put back.
      if (reading > 0) {
        if (toggled.isConnected) toggled.remove();
        else view.dom.ownerDocument.head.append(toggled);
      }
      view.setProps({});
      await frames(view);
    }
    expect(count.judgments).toBe(1);
    expect(rooms(view, "blockquote")).toEqual([300]);
  });
});

test("sheets that leave ids relevant are judged once while they hold still", async () => {
  await withRoomsView("> # Heading\n", async (view) => {
    // Unsafe by its declaration, which the judgment reads after `initialValue`.
    const { rule } = addSheet(view, ".proof-nesting-unsafe p::after { content: attr(id); }");
    const count = countJudgments(rule);
    for (let reading = 0; reading < 3; reading += 1) {
      view.setProps({});
      await frames(view);
    }
    expect(count.judgments).toBe(1);
    expect(rooms(view, "blockquote")).toEqual([300]);
  });
});

test("a decoration's class refreshes the fonts under it with no change of document or props", async () => {
  await withRoomsView("> # Heading\n", async (view) => {
    const heading = view.dom.querySelector("h1");
    const quote = view.state.doc.firstChild;
    if (heading === null || quote === null) throw new Error("the heading is not drawn");
    const sheet = view.dom.ownerDocument.createElement("style");
    sheet.textContent = ".larger h1 { font-size: 45px; }";
    view.dom.ownerDocument.head.append(sheet);
    let classes = DecorationSet.empty;
    view.setProps({ decorations: () => classes });
    await frames(view);
    const { doc } = view.state;
    classes = DecorationSet.create(doc, [Decoration.node(0, quote.nodeSize, { class: "larger" })]);
    view.dispatch(view.state.tr.setMeta("classes", true));
    await frames(view);
    expect(view.state.doc).toBe(doc);
    expect(view.dom.querySelector("h1")).toBe(heading);
    expect(rooms(view, "blockquote")).toEqual([450]);
    classes = DecorationSet.empty;
    view.dispatch(view.state.tr.setMeta("classes", false));
    await frames(view);
    expect(rooms(view, "blockquote")).toEqual([300]);
  });
});

/** A heading drawn by a node view that keeps its element while its attributes change, and whose
 *  attributes ProseMirror does not read back as an edit. */
const retainedHeading: NodeViewConstructor = (node, view) => {
  const dom = view.dom.ownerDocument.createElement(`h${node.attrs.level}`);
  return { contentDOM: dom, dom, ignoreMutation: (record) => record.type === "attributes" };
};

test("an attribute a node view sets on its kept element refreshes the font it draws", async () => {
  await withRoomsView("> # Heading\n", async (view) => {
    const sheet = view.dom.ownerDocument.createElement("style");
    sheet.textContent = 'h1[data-large="true"] { font-size: 45px; }';
    view.dom.ownerDocument.head.append(sheet);
    view.setProps({ nodeViews: { heading: retainedHeading } });
    await frames(view);
    const heading = view.dom.querySelector("h1");
    if (heading === null) throw new Error("the heading is not drawn");
    heading.setAttribute("data-large", "true");
    await frames(view);
    expect(view.dom.querySelector("h1")).toBe(heading);
    expect(rooms(view, "blockquote")).toEqual([450]);
    heading.removeAttribute("data-large");
    await frames(view);
    expect(rooms(view, "blockquote")).toEqual([300]);
  });
});

test("an attribute on a kept heading refreshes contextual fonts outside its subtree", async () => {
  await withRoomsView("> # Heading\n\n> other\n", async (view) => {
    const sheet = view.dom.ownerDocument.createElement("style");
    sheet.textContent =
      'body:has(h1[data-large="true"]) blockquote:last-child p { font-size: 45px; }';
    view.setProps({ nodeViews: { heading: retainedHeading } });
    await frames(view);
    const heading = view.dom.querySelector("h1");
    if (heading === null) throw new Error("the heading is not drawn");
    expect(rooms(view, "blockquote")).toEqual([300, 100]);
    // happy-dom retains negative :has() matches after descendant attributes change.
    view.dom.ownerDocument.head.append(sheet);
    heading.setAttribute("data-large", "true");
    await frames(view);
    expect(view.dom.querySelector("h1")).toBe(heading);
    expect(rooms(view, "blockquote")).toEqual([300, 450]);
    heading.removeAttribute("data-large");
    await frames(view);
    expect(rooms(view, "blockquote")).toEqual([300, 100]);
  });
});

test("a heading moved to another quote takes its new font there, and both quotes their rooms", async () => {
  await withRoomsView("> # Heading\n\n> other\n", async (view) => {
    const sheet = view.dom.ownerDocument.createElement("style");
    sheet.textContent = "blockquote:last-child h1 { font-size: 45px; }";
    view.dom.ownerDocument.head.append(sheet);
    view.setProps({
      nodeViews: {
        blockquote: () => {
          const dom = view.dom.ownerDocument.createElement("blockquote");
          return { contentDOM: dom, dom, ignoreMutation: () => true };
        },
      },
    });
    await frames(view);
    const heading = view.dom.querySelector("h1");
    const quotes = view.dom.querySelectorAll("blockquote");
    if (heading === null || quotes.length !== 2) throw new Error("the quotes are not drawn");
    expect(rooms(view, "blockquote")).toEqual([300, 100]);
    quotes[1].append(heading);
    await frames(view);
    expect(view.dom.querySelector("h1")).toBe(heading);
    expect(rooms(view, "blockquote")).toEqual([100, 450]);
    heading.remove();
    await frames(view);
    expect(rooms(view, "blockquote")).toEqual([100, 100]);
  });
});

test("a transaction that replaces the document and keeps its elements gets its rooms back", async () => {
  await withRoomsView("> # Heading\n", async (view) => {
    const heading = view.dom.querySelector("h1");
    expect(rooms(view, "blockquote")).toEqual([300]);
    // The collaboration binding writes another reader's change so: the whole document replaced by
    // the same nodes, which maps every node decoration away while ProseMirror keeps the elements.
    view.dispatch(
      view.state.tr.replaceWith(0, view.state.doc.content.size, view.state.doc.content)
    );
    await frames(view);
    expect(view.dom.querySelector("h1")).toBe(heading);
    expect(rooms(view, "blockquote")).toEqual([300]);
  });
});

test("a room write hides no font change drawn with it, and starts no reading of its own", async () => {
  await withRoomsView("> # Heading\n", async (view, plugin) => {
    const sheet = view.dom.ownerDocument.createElement("style");
    sheet.textContent =
      'h1[data-mid="true"] { font-size: 35px; } blockquote h1.larger { font-size: 45px; }';
    view.dom.ownerDocument.head.append(sheet);
    const larger = DecorationSet.create(view.state.doc, [
      Decoration.node(1, view.state.doc.content.size - 1, { class: "larger" }),
    ]);
    const before = plugin.getState(view.state);
    let classes = DecorationSet.empty;
    view.setProps({
      // Another plugin's class that the first room write from here on brings in, so that the
      // view draws the class and the room in one update.
      decorations: (state) => {
        if (plugin.getState(state) !== before) classes = larger;
        return classes;
      },
      nodeViews: { heading: retainedHeading },
    });
    await frames(view);
    const heading = view.dom.querySelector("h1");
    if (heading === null) throw new Error("the heading is not drawn");
    // The first reading reads the heading at 35px and writes 350px, which brings in the class; the
    // second reads it at 45px and writes 450px, and nothing after that asks for a frame.
    const work = await workFor(view, plugin, () => heading.setAttribute("data-mid", "true"));
    expect(classes).toBe(larger);
    expect(view.dom.querySelector("h1")).toBe(heading);
    expect(rooms(view, "blockquote")).toEqual([450]);
    expect(work).toEqual({ frames: 2, reads: 4, writes: 2 });
  });
});

// Declared last, so it runs after every test above and its afterEach.
test("the file leaves the shared HTMLElement's getBoundingClientRect as it found it", () => {
  const left = Object.getOwnPropertyDescriptor(
    SharedHTMLElement.prototype,
    "getBoundingClientRect"
  );
  expect(left?.value).toBe(foundMeasure?.value);
});
