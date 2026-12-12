import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { EditorView } from "@milkdown/kit/prose/view";
import { withMarksEditor } from "./marks-editor";

/** Draws a paragraph, a list item and a quote at 10px and a first-level heading at 30px, and,
 *  since happy-dom lays nothing out, twenty zeros ten times as wide as their font is tall: 100px
 *  in the text's font and 300px in the heading's. */
function drawFonts(view: EditorView): void {
  const document = view.dom.ownerDocument;
  const window = document.defaultView;
  if (window === null) throw new Error("the editor's document has no window");
  const sheet = document.createElement("style");
  sheet.textContent = "p, li, blockquote { font-size: 10px; } h1 { font-size: 30px; }";
  document.head.append(sheet);
  const measure = window.HTMLElement.prototype.getBoundingClientRect;
  window.HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement): DOMRect {
    if (this.textContent !== "0".repeat(20)) return measure.call(this);
    return new window.DOMRect(0, 0, Number.parseFloat(this.style.fontSize) * 10, 10);
  };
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
