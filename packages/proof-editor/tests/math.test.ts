import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { toggleMark } from "@milkdown/kit/prose/commands";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import {
  initProseMirrorDoc,
  prosemirrorToYXmlFragment,
  updateYFragment,
  yXmlFragmentToProsemirrorJSON,
} from "y-prosemirror";
import * as Y from "yjs";
import { documentFromJSON } from "../src/document-json";
import { createHeadlessProof } from "../src/lib-headless";
import { drawFormula, drawMath } from "../src/math-dom";
import { outlineFoldsKey } from "../src/outliner-folds";
import {
  serverBlockSchema as blockSchema,
  mathBlockSchema as stagedSchema,
} from "./block-schema-fixture";
import {
  measuredRowCeilingMs,
  parsedWithinCostBounds,
  parsedWithinCostBoundsAtThreeSizes,
} from "./cpu-time";
import { withDomWindow } from "./dom-window";
import { formulasDrawn, press, withMarksEditor } from "./marks-editor";
import { mathCanonicalData, withoutIds } from "./math-testdata";

const table = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/math-fixtures.json", import.meta.url),
    "utf8"
  )
) as { name: string; markdown: string; pm_json: unknown }[];

function formulas(doc: ProseMirrorNode): string[] {
  const result: string[] = [];
  doc.descendants((node) => {
    if (node.type.name === "math_inline" || node.type.name === "math_block") {
      result.push(node.textContent);
      return false;
    }
    return true;
  });
  return result;
}

for (const row of table.filter((row) => row.name.startsWith("math-"))) {
  test(`shared parse table: ${row.name}`, async () => {
    let id = 0;
    const engine = await createHeadlessProof({
      blockSchema: stagedSchema,
      blockId: () => `b-${String(++id).padStart(6, "0")}`,
    });
    const parsed = engine.parseMarkdown(row.markdown);
    expect(parsed.toJSON()).toEqual(row.pm_json);
    const source = formulas(parsed);
    expect(formulas(engine.parseMarkdown(engine.serializeMarkdown(parsed)))).toEqual(source);
    if (row.name === "math-forms") expect(source).toHaveLength(4);
    if (row.name === "math-fences") {
      expect(source).toEqual(["\\text{cost \\$5}+a$$b\n$$$\n\\{x_y*z\\}\n$$$$\nend"]);
      expect(engine.serializeMarkdown(parsed)).toContain("$$$$$\n");
    }
    if (row.name === "math-dollars") {
      expect(source).toEqual([
        "a_1",
        "b^{2}",
        "x",
        "5",
        "\\alpha+\\{a_b*c\\}+\\$5",
        "x_1\n\nx_2",
        "\\sum_{i=1}^{n} a_i",
        "x^{2}",
        "x",
      ]);
    }
    if (row.name === "math-lookahead") expect(source).toEqual(["x_2", "y_3", "z_4"]);
  });
}

test("math renders MathML safely and reports an invalid formula beside its source", async () => {
  await withDomWindow(async (window) => {
    window.document.insertBefore(
      window.document.implementation.createDocumentType("html", "", ""),
      window.document.documentElement
    );
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => {
      const { promise, resolve } = Promise.withResolvers<string | undefined>();
      drawFormula(target, source, false, resolve);
      return promise;
    };
    expect(await draw("\\frac{a_1}{b^{2}}+\\text{a*b}")).toBeUndefined();
    expect(target.querySelector("math")).not.toBeNull();
    expect(target.querySelector("annotation")?.textContent).toBe("\\frac{a_1}{b^{2}}+\\text{a*b}");
    expect(await draw("\\frac{broken}{")).toContain("KaTeX");
    expect(target.childNodes).toHaveLength(0);
    await draw("\\href{javascript:alert(1)}{unsafe}");
    expect(target.querySelector("a, script, img")).toBeNull();
    expect(await draw("x+1")).toBeUndefined();
    expect(target.querySelector("math")).not.toBeNull();
  });
});

test("a math edit keeps the source DOM under the caret and writes the same source to Yjs", async () => {
  await withMarksEditor(
    "Before $x_1$ after.\n",
    async ({ view, handle }) => {
      const source = view.dom.querySelector<HTMLElement>("[data-math-source]");
      expect(source).not.toBeNull();
      let position = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "math_inline") position = pos;
      });
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, position + 1)));
      expect(source?.hidden).toBe(false);
      view.dispatch(view.state.tr.insertText("\\alpha+", position + 1));
      expect(view.dom.querySelector("[data-math-source]")).toBe(source);
      expect(formulas(view.state.doc)).toEqual(["\\alpha+x_1"]);
      expect(handle.getMarkdown()).toContain("$\\alpha+x_1$");
    },
    { blockSchema: stagedSchema }
  );
});

test("contextual verb splits keep live typed source through an unrelated room edit", async () => {
  const engine = await createHeadlessProof({ blockSchema: stagedSchema });
  const names = new Set([
    "verb before adjacent raw HTML",
    "brace-delimited verb before adjacent raw HTML",
  ]);
  for (const row of mathCanonicalData.boundaries) {
    if (!names.delete(row.name)) continue;
    const stored = documentFromJSON(engine.schema, row.tree);
    const source = formulas(stored)[0];
    expect(source).toContain("\\text{");
    const paragraph = stored.firstChild;
    if (paragraph === null) throw new Error("the boundary tree holds no paragraph");
    const seed = paragraph.copy(
      paragraph.content.replaceChild(
        0,
        engine.schema.node("math_inline", null, engine.schema.text("x"))
      )
    );
    for (const schema of [blockSchema, stagedSchema]) {
      await withMarksEditor(
        "",
        ({ view, handle, ydoc }) => {
          const peer = new Y.Doc();
          try {
            const room = peer.getXmlFragment("prosemirror");
            const seeded = engine.schema.node("doc", null, [
              seed,
              engine.schema.node("paragraph", null, engine.schema.text("Next words.")),
            ]);
            prosemirrorToYXmlFragment(seeded, room);
            // The editor's seed "" leaves one empty paragraph in its room, which the writer would
            // write as a trailing blank line: replace it, as the room holds just the two blocks.
            ydoc.transact(() => {
              const fragment = ydoc.getXmlFragment("prosemirror");
              fragment.delete(0, fragment.length);
              Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
            });
            let position = -1;
            let width = 0;
            view.state.doc.descendants((node, at) => {
              if (node.type.name === "math_inline") {
                position = at;
                width = node.content.size;
              }
            });
            expect(position).toBeGreaterThanOrEqual(1);
            view.dispatch(view.state.tr.insertText(source, position + 1, position + 1 + width));
            expect(formulas(view.state.doc)).toEqual([source]);
            expect(handle.getMarkdown()).toBe(`${row.written}\nNext words.\n`);
            Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
            const paragraph = room.get(1);
            expect(paragraph).toBeInstanceOf(Y.XmlElement);
            if (!(paragraph instanceof Y.XmlElement)) throw new Error("missing room paragraph");
            const text = paragraph.get(0);
            expect(text).toBeInstanceOf(Y.XmlText);
            if (!(text instanceof Y.XmlText)) throw new Error("missing room text");
            peer.transact(() => text.insert(0, "Unrelated "));
            Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
            expect(formulas(view.state.doc)).toEqual([source]);
            expect(handle.getMarkdown()).toBe(`${row.written}\nUnrelated Next words.\n`);
            const liveRoom = engine.schema.nodeFromJSON(
              yXmlFragmentToProsemirrorJSON(ydoc.getXmlFragment("prosemirror"))
            );
            expect(formulas(liveRoom)).toEqual([source]);
          } finally {
            peer.destroy();
          }
        },
        { blockSchema: schema }
      );
    }
  }
  expect([...names]).toEqual([]);
});

test("an erased inline source stays editable until the caret leaves, then saves as prose", async () => {
  const staged = await createHeadlessProof({ blockSchema: stagedSchema });
  for (const schema of [blockSchema, stagedSchema]) {
    await withMarksEditor(
      "",
      ({ view, handle, ydoc }) => {
        const peer = new Y.Doc();
        try {
          prosemirrorToYXmlFragment(
            staged.parseMarkdown("Before $x_1$ after.\n"),
            peer.getXmlFragment("prosemirror")
          );
          ydoc.transact(() => {
            const fragment = ydoc.getXmlFragment("prosemirror");
            fragment.delete(0, fragment.length);
            Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
          });
          let pos = -1;
          view.state.doc.descendants((node, at) => {
            if (node.type.name === "math_inline") pos = at;
          });
          expect(pos).toBeGreaterThan(0);
          view.dispatch(
            view.state.tr.setSelection(TextSelection.create(view.state.doc, pos + 1, pos + 4))
          );
          view.dispatch(view.state.tr.deleteSelection());
          expect(formulas(view.state.doc)).toEqual([""]);
          expect(view.dom.querySelector<HTMLElement>("[data-math-source]")?.hidden).toBe(false);
          expect(handle.getMarkdown()).toBe("Before  after.\n");
          let copied = "";
          const slice = view.state.doc.slice(0, view.state.doc.content.size);
          view.someProp("clipboardTextSerializer", (serialize) => {
            copied = serialize(slice, view);
            return true;
          });
          expect(copied).toBe("Before  after.\n");
          view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
          expect(formulas(view.state.doc)).toEqual([]);
          expect(view.state.doc.firstChild?.childCount).toBe(1);
          expect(handle.getMarkdown()).toBe("Before  after.\n");
        } finally {
          peer.destroy();
        }
      },
      { blockSchema: schema }
    );
  }
  const empty = staged.schema.nodes.math_inline.create(null, null, [
    staged.schema.marks.strong.create(),
  ]);
  const doc = staged.schema.node("doc", null, staged.schema.node("paragraph", null, empty));
  expect(staged.serializeMarkdown(doc).trim()).toBe("");
});

test("the release parser stays off, while stored math still reads, renders and edits at N", async () => {
  const engine = await createHeadlessProof({ blockSchema });
  const staged = await createHeadlessProof({ blockSchema: stagedSchema });
  const markdown = "Before $\\alpha+\\{x_1*y\\}$ after.\n\n```math\nx^{2}\n```\n";
  expect(formulas(engine.parseMarkdown(markdown))).toEqual([]);
  expect(engine.parseMarkdown(markdown).lastChild?.type.name).toBe("code_block");
  const stored = staged.parseMarkdown(markdown);
  expect(formulas(stored)).toEqual(["\\alpha+\\{x_1*y\\}", "x^{2}"]);
  expect(engine.serializeMarkdown(stored)).toContain("$\\alpha+\\{x_1*y\\}$");
  await withMarksEditor(
    "",
    async ({ view, ydoc }) => {
      const peer = new Y.Doc();
      try {
        prosemirrorToYXmlFragment(stored, peer.getXmlFragment("prosemirror"));
        Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
        expect(formulas(view.state.doc)).toEqual(formulas(stored));
        view.dispatch(view.state.tr.insertText("Next to it. ", 1));
        expect(formulas(view.state.doc)).toEqual(formulas(stored));
        expect(view.dom.querySelectorAll("[data-math]")).toHaveLength(2);
      } finally {
        peer.destroy();
      }
    },
    { blockSchema }
  );
});

test("a paragraph holding a formula escapes a line the readers refuse as a directive", async () => {
  // The paragraph writer's escape (src/directive-like-lines.ts) and the math writer compose, on an
  // engine that creates math and on one that only writes stored math: the colon opening a line
  // past a no-break space is escaped whether the formula stands on that line or on the line before
  // it, and the formula reads back, as pmdoc's TestMathParagraphWritesADirectiveLikeLineEscaped
  // holds Go's writer to.
  const ordinary = await createHeadlessProof({ blockSchema });
  const staged = await createHeadlessProof({ blockSchema: stagedSchema });
  for (const markdown of ["\u00a0\\:0{x} $y$\n", "$y$ then\\\n\u00a0\\:0{x}\n"]) {
    const stored = staged.parseMarkdown(markdown);
    expect(formulas(stored)).toEqual(["y"]);
    for (const engine of [ordinary, staged]) {
      const written = engine.serializeMarkdown(stored);
      expect(written).toContain("\\:0{x}");
      const read = staged.parseMarkdown(written);
      expect(formulas(read)).toEqual(["y"]);
      expect(read.textContent).toBe(stored.textContent);
    }
    expect(() => staged.parseMarkdown(markdown.replace("\\:", ":"))).toThrow();
  }
});

test("a formula document keeps literal hexadecimal references through two saves", async () => {
  const ordinary = await createHeadlessProof({ blockSchema });
  const staged = await createHeadlessProof({ blockSchema: stagedSchema });
  const { schema } = staged;
  for (const prefix of ["", "\\", "\\\\", "\\\\\\"]) {
    const literal = `${prefix}&#x41;`;
    const stored = schema.node("doc", null, [
      schema.node("paragraph", null, [
        schema.node("math_inline", null, schema.text("x")),
        schema.text(` a ${literal} b `),
        schema.text(`s ${literal} s`, [schema.marks.strong.create()]),
        schema.text(" "),
        schema.text(`d ${literal} d`, [schema.marks.strike_through.create()]),
        schema.text(" "),
        schema.text("b", [schema.marks.link.create({ href: "u", title: `t ${literal}` })]),
        schema.text(" "),
        schema.node("image", { src: "image", alt: `a ${literal}`, title: null }),
      ]),
    ]);
    const before = stored.toJSON();
    for (const engine of [ordinary, staged]) {
      let current = stored;
      let first = "";
      for (const save of [1, 2]) {
        const written = engine.serializeMarkdown(current);
        if (save === 1) first = written;
        else expect(written).toBe(first);
        current = staged.parseMarkdown(written);
        expect(withoutIds(current.toJSON())).toEqual(withoutIds(before));
      }
      expect(stored.toJSON()).toEqual(before);
    }
  }
});

test("mixed stored code and native display math keep their kinds and source through edits", async () => {
  const ordinary = await createHeadlessProof({ blockSchema });
  const staged = await createHeadlessProof({ blockSchema: stagedSchema });
  const code = ordinary.parseMarkdown("```math\nlegacy \\$5 + $$$\n```\n").firstChild;
  if (!code) throw new Error("missing legacy code fixture");
  const boundary = table.find((row) => row.name === "math-fences");
  if (!boundary) throw new Error("missing shared dollar fence fixture");
  const native = staged.parseMarkdown(boundary.markdown);
  const stored = staged.schema.node("doc", null, [
    staged.schema.nodeFromJSON(code.toJSON()),
    ...native.content.content,
  ]);
  for (const schema of [blockSchema, stagedSchema]) {
    await withMarksEditor(
      "",
      async ({ view, handle, ydoc }) => {
        const peer = new Y.Doc();
        try {
          prosemirrorToYXmlFragment(stored, peer.getXmlFragment("prosemirror"));
          Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
          let prose = -1;
          view.state.doc.descendants((node, pos) => {
            if (
              node.type.name === "paragraph" &&
              node.textContent === "Native delimiter boundaries."
            )
              prose = pos + 1;
          });
          expect(prose).toBeGreaterThan(0);
          view.dispatch(view.state.tr.insertText("Adjacent edit. ", prose));
          let position = -1;
          view.state.doc.descendants((node, pos) => {
            if (node.type.name === "math_block") position = pos + node.nodeSize - 1;
          });
          expect(position).toBeGreaterThan(0);
          view.dispatch(view.state.tr.insertText("+z_2", position));
          const codes: ProseMirrorNode[] = [];
          view.state.doc.descendants((node) => {
            if (node.type.name === "code_block") codes.push(node);
          });
          expect(codes).toHaveLength(1);
          expect(codes[0].toJSON()).toEqual(code.toJSON());
          expect(formulas(view.state.doc)).toEqual([`${formulas(stored)[0]}+z_2`]);
          const markdown = handle.getMarkdown();
          expect(markdown).toContain("```math\nlegacy \\$5 + $$$\n```");
          expect(markdown).toContain(`$$$$$\n${formulas(stored)[0]}+z_2\n$$$$$`);
        } finally {
          peer.destroy();
        }
      },
      { blockSchema: schema }
    );
  }
});

test("typing makes math only in a creatable editor and keeps prices and code as text", async () => {
  for (const schema of [blockSchema, stagedSchema]) {
    await withMarksEditor(
      "",
      ({ view, handle, press }) => {
        const type = (text: string) => {
          for (const char of text) {
            const { from, to } = view.state.selection;
            if (
              !view.someProp("handleTextInput", (input) =>
                input(view, from, to, char, () => view.state.tr.insertText(char, from, to))
              )
            ) {
              view.dispatch(view.state.tr.insertText(char, from, to));
            }
          }
        };
        type("It costs $110 a month and $20 more. ");
        expect(formulas(view.state.doc)).toEqual([]);
        type("$x_1$");
        expect(formulas(view.state.doc)).toEqual(schema === stagedSchema ? ["x_1"] : []);
        handle.setMarkdown("Code ");
        view.dispatch(
          view.state.tr
            .setSelection(TextSelection.atEnd(view.state.doc))
            .setStoredMarks([view.state.schema.marks.inlineCode.create()])
        );
        type("$x$");
        expect(formulas(view.state.doc)).toEqual([]);
        for (const marker of ["$$", "```math"]) {
          handle.setMarkdown("");
          view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
          type(marker);
          expect(view.state.doc.firstChild?.type.name).toBe("paragraph");
          press("Enter");
          expect(view.state.doc.firstChild?.type.name).toBe(
            schema === stagedSchema
              ? "math_block"
              : marker === "```math"
                ? "code_block"
                : "paragraph"
          );
        }
      },
      { blockSchema: schema }
    );
  }
});

test("legacy stored math code stays code at N and draws only when creation is enabled", async () => {
  for (const schema of [blockSchema, stagedSchema]) {
    await withMarksEditor(
      "",
      ({ view, handle }) => {
        const code = view.state.schema.nodes.code_block.create(
          { language: "math" },
          view.state.schema.text("\\int_0^1 x^2")
        );
        view.dispatch(view.state.tr.replaceWith(0, view.state.doc.content.size, code));
        expect(view.state.doc.firstChild?.type.name).toBe("code_block");
        expect(handle.getMarkdown()).toContain("```math\n\\int_0^1 x^2\n```");
        expect(view.dom.querySelectorAll("[data-math]")).toHaveLength(
          schema === stagedSchema ? 1 : 0
        );
      },
      { blockSchema: schema }
    );
  }
});

test("Markdown paints retain settled math and redraw only changed or cancelled formulas", async () => {
  await withDomWindow(async (window) => {
    window.document.insertBefore(
      window.document.implementation.createDocumentType("html", "", ""),
      window.document.documentElement
    );
    const root = window.document.createElement("div") as unknown as HTMLElement;
    root.innerHTML = '<span data-math="inline"><span data-math-source>x_1</span></span>';
    const first = drawMath(root);
    await formulasDrawn();
    const preview = root.querySelector("[data-math-preview]");
    const math = root.querySelector("math");
    expect(math).not.toBeNull();
    first();
    const second = drawMath(root);
    await formulasDrawn();
    expect(root.querySelector("[data-math-preview]")).toBe(preview);
    expect(root.querySelector("math")).toBe(math);
    second();
    const source = root.querySelector<HTMLElement>("[data-math-source]");
    if (!source) throw new Error("missing math source");
    source.textContent = "\\frac{broken}{";
    const cancelled = drawMath(root);
    cancelled();
    const retry = drawMath(root);
    await formulasDrawn();
    expect(root.querySelector("[data-math]")?.getAttribute("data-math-state")).toBe("error");
    expect(source.hidden).toBe(false);
    const error = root.querySelector("[data-math-error]");
    expect(error?.textContent).toContain("KaTeX");
    retry();
    const unchangedError = drawMath(root);
    await formulasDrawn();
    expect(root.querySelector("[data-math-error]")).toBe(error);
    unchangedError();
    source.textContent = "x_2";
    const recovered = drawMath(root);
    await formulasDrawn();
    expect(root.querySelector("annotation")?.textContent).toBe("x_2");
    expect(source.hidden).toBe(true);
    expect(root.querySelector("[data-math-error]")).toBeNull();
    recovered();
  });
});

test("drawMath gives compact equation tags bounded non-scrolling inline boxes", async () => {
  await withDomWindow(async (window) => {
    window.document.insertBefore(
      window.document.implementation.createDocumentType("html", "", ""),
      window.document.documentElement
    );
    const style = window.document.createElement("style");
    style.textContent = readFileSync(new URL("../src/math-katex.css", import.meta.url), "utf8");
    window.document.head.append(style);
    const root = window.document.createElement("div");
    window.document.body.append(root);
    for (const source of [
      String.raw`\begin{equation}x=y\tag{\kern-8em z}\end{equation}`,
      String.raw`\begin{equation}x=y\tag{\rule{20em}{0.5em}\rule{20em}{0.5em}\rule{20em}{0.5em}}\end{equation}`,
    ]) {
      root.innerHTML =
        '<span data-math="inline" data-math-display><span data-math-source></span></span>';
      const written = root.querySelector("[data-math-source]");
      if (written === null) throw new Error("missing math source");
      written.textContent = source;
      const stop = drawMath(root as unknown as HTMLElement);
      try {
        await formulasDrawn();
        expect(root.querySelector("[data-math]")?.getAttribute("data-math-state")).toBe("ready");
        expect(root.querySelector("[data-math-error]")).toBeNull();
        expect(root.querySelector("[data-math-preview]")?.getAttribute("title")).toBe(source);
        const tag = root.querySelector(".katex-html > .tag");
        if (tag === null) throw new Error("missing equation tag");
        const drawn = window.getComputedStyle(tag);
        expect({
          boxSizing: drawn.boxSizing,
          display: drawn.display,
          maxWidth: drawn.maxWidth,
          overflow: drawn.overflow,
          position: drawn.position,
          textOverflow: drawn.textOverflow,
          whiteSpace: drawn.whiteSpace,
        }).toEqual({
          boxSizing: "border-box",
          display: "inline-block",
          maxWidth: "100%",
          overflow: "clip",
          position: "relative",
          textOverflow: "ellipsis",
          whiteSpace: "nowrap",
        });
      } finally {
        stop();
      }
    }
  });
});

test("failed inline math lookahead grows linearly and leaves later formulas readable", async () => {
  const engine = await createHeadlessProof({ blockSchema: stagedSchema });
  const full = 10_000;
  const parsed = parsedWithinCostBounds(
    "failed inline math lookahead",
    {
      name: "dollar tries failed by whitespace",
      grow: (size) => `${"$a ".repeat(size)}\n\nValid $x_1$.\n`,
      full,
    },
    (markdown) => engine.parseMarkdown(markdown)
  );
  expect(parsed.firstChild?.textContent).toBe("$a ".repeat(full).trimEnd());
  expect(formulas(parsed)).toEqual(["x_1"]);
});

for (const [name, line] of [
  ["unclosed groups", (size: number) => "$\\text{".repeat(size)],
  ["nested closed groups", (size: number) => `${"$\\text{".repeat(size)}${"a}".repeat(size)} $`],
  ["separate closed groups", (size: number) => "$\\text{a}".repeat(size)],
] as const) {
  test(
    `held text lookahead grows linearly: ${name}`,
    async () => {
      const engine = await createHeadlessProof({ blockSchema: stagedSchema });
      const parsed = parsedWithinCostBoundsAtThreeSizes(
        name,
        [3_125, 12_500, 50_000],
        (size) => `${line(size)}\n\nValid $x_1$.\n`,
        (markdown) => engine.parseMarkdown(markdown)
      );
      expect(parsed.lastChild?.child(1).textContent).toBe("x_1");
    },
    measuredRowCeilingMs
  );
}

test("strong inline math keeps its mark beside emphasized text after writing", async () => {
  const engine = await createHeadlessProof({
    blockSchema: stagedSchema,
    blockId: () => "math-mark",
  });
  const formula = engine.schema.nodes.math_inline
    .create(null, engine.schema.text("x"))
    .mark([engine.schema.marks.strong.create()]);
  const emphasized = engine.schema.text("e", [engine.schema.marks.emphasis.create()]);
  const before = engine.schema.node("doc", null, [
    engine.schema.node("paragraph", { blockId: "math-mark" }, [formula, emphasized]),
  ]);
  const written = engine.serializeMarkdown(before);
  const after = engine.parseMarkdown(written);
  expect(after.toJSON()).toEqual(before.toJSON());
  expect(engine.serializeMarkdown(after)).toBe(written);
});

test("surrounding math marks survive parse, rendering, Yjs updates and mark removal", async () => {
  const engine = await createHeadlessProof({
    blockSchema: stagedSchema,
    blockId: () => "math-mark",
  });
  for (const markdown of [
    "Link [$x$](https://example.com/a) end.\n",
    "Link [see $x$ now](https://example.com/a) end.\n",
    "**strong $y$**\n",
    "*emphasis $z$*\n",
    "~~strike $w$~~\n",
  ]) {
    const parsed = engine.parseMarkdown(markdown);
    expect(engine.serializeMarkdown(parsed)).toBe(markdown);
    expect(engine.parseMarkdown(engine.serializeMarkdown(parsed)).toJSON()).toEqual(
      parsed.toJSON()
    );
  }
  const formula = engine.schema.nodes.math_inline.create(null, engine.schema.text("x_1"));
  const documentWith = (node: ProseMirrorNode) =>
    engine.schema.node("doc", null, [
      engine.schema.node("paragraph", { blockId: "math-mark" }, [node]),
    ]);
  for (const type of Object.values(engine.schema.marks)) {
    if (type.name === "inlineCode") continue;
    const doc = new Y.Doc();
    try {
      const marked = formula.mark([
        type.create(type.name === "link" ? { href: "https://example.com/a" } : undefined),
      ]);
      const tree = documentWith(marked);
      const fragment = doc.getXmlFragment("prosemirror");
      prosemirrorToYXmlFragment(tree, fragment);
      const { doc: stored, meta } = initProseMirrorDoc(fragment, engine.schema);
      expect(stored.toJSON()).toEqual(tree.toJSON());
      const changed = documentWith(
        formula.mark([engine.schema.marks.link.create({ href: "https://example.com/updated" })])
      );
      doc.transact(() => updateYFragment(doc, fragment, changed, meta));
      expect(engine.schema.nodeFromJSON(yXmlFragmentToProsemirrorJSON(fragment)).toJSON()).toEqual(
        changed.toJSON()
      );
      const unmarked = documentWith(formula);
      doc.transact(() => updateYFragment(doc, fragment, unmarked, meta));
      expect(engine.schema.nodeFromJSON(yXmlFragmentToProsemirrorJSON(fragment)).toJSON()).toEqual(
        unmarked.toJSON()
      );
    } finally {
      doc.destroy();
    }
  }
  await withMarksEditor(
    "[see $x$ now](https://example.com/a) and **strong $y$**.\n",
    ({ view, handle }) => {
      expect(view.dom.querySelectorAll('a[href="https://example.com/a"]')).toHaveLength(1);
      expect(view.dom.querySelector("a [data-math]")).not.toBeNull();
      expect(view.dom.querySelector("strong [data-math]")).not.toBeNull();
      view.dispatch(view.state.tr.insertText("+1", 7));
      expect(handle.getMarkdown()).toContain("[see $x+1$ now](https://example.com/a)");
    },
    { blockSchema: stagedSchema }
  );
});

test("selection formatting marks the formula node and never its raw source", async () => {
  await withMarksEditor(
    "Bold me $y_2$ here.\n",
    ({ view, handle }) => {
      for (const [name, expected] of [
        ["strong", "**Bold me $y_2$ here.**\n"],
        ["emphasis", "*Bold me $y_2$ here.*\n"],
        ["strike_through", "~~Bold me $y_2$ here.~~\n"],
        ["link", "[Bold me $y_2$ here.](https://example.com/a)\n"],
      ]) {
        view.dispatch(
          view.state.tr.setSelection(
            TextSelection.create(view.state.doc, 1, view.state.doc.content.size - 1)
          )
        );
        const type = view.state.schema.marks[name];
        const command = toggleMark(
          type,
          name === "link" ? { href: "https://example.com/a" } : null
        );
        expect(command(view.state, view.dispatch)).toBe(true);
        const formula = view.state.doc.firstChild?.child(1);
        expect(formula?.marks.map((mark) => mark.type.name)).toContain(name);
        expect(formula?.firstChild?.marks).toEqual([]);
        expect(handle.getMarkdown()).toBe(expected);
        expect(command(view.state, view.dispatch)).toBe(true);
        expect(handle.getMarkdown()).toBe("Bold me $y_2$ here.\n");
      }
      const window = view.dom.ownerDocument.defaultView as Window & typeof globalThis;
      const event = new window.KeyboardEvent("keydown", {
        key: "e",
        keyCode: 69,
        ctrlKey: true,
      });
      expect(view.someProp("handleKeyDown", (handler) => handler(view, event))).toBe(true);
      const formula = view.state.doc.firstChild?.child(1);
      expect(formula?.type.name).toBe("math_inline");
      expect(formula?.marks).toEqual([]);
      expect(formula?.firstChild?.marks).toEqual([]);
      expect(handle.getMarkdown()).toContain("$y_2$");
    },
    { blockSchema: stagedSchema }
  );
});

for (const path of ["the address box", "a pasted address"] as const) {
  test(`${path} links a selected inline formula with the words around it, as one link`, async () => {
    const address = "https://example.com/formula";
    await withMarksEditor(
      "Link me $y_2$ here.\n",
      ({ view, handle }) => {
        const select = (anchor: number, head: number) => {
          view.dispatch(
            view.state.tr.setSelection(TextSelection.create(view.state.doc, anchor, head))
          );
          view.focus();
        };
        // The end of the paragraph's text, which a link's mark leaves where it is.
        const end = view.state.doc.content.size - 1;
        const openBox = () => {
          expect(press(view, "k", { ctrlKey: true })).toBe(true);
          const form = document.querySelector<HTMLFormElement>(".proof-link-box");
          const input = form?.querySelector("input");
          if (!form || !input) throw new Error("Missing link address box");
          return { form, input };
        };
        // Pastes `address` as plain text, and answers whether the editor took the paste and
        // whether it prevented the browser's own.
        const paste = () => {
          let prevented = false;
          const event = {
            clipboardData: {
              getData: (type: string) => (type === "text/plain" ? address : ""),
            },
            preventDefault() {
              prevented = true;
            },
          } as unknown as ClipboardEvent;
          const taken = view.someProp("handleDOMEvents", (handlers) =>
            handlers.paste?.(view, event)
          );
          return { taken, prevented };
        };
        const formulas: number[] = [];
        view.state.doc.descendants((node, pos) => {
          if (node.type.name === "math_inline") formulas.push(pos);
        });
        expect(formulas).toHaveLength(1);
        const sourceStart = formulas[0] + 1;
        // A selection inside the formula's source is no link range: the source takes no mark, so
        // the editor leaves Mod+K and the paste alone. A selection from the words into a formula's
        // source is held to the formula's edge (`holdWholeFormulas` in `../src/math-view.ts`), so
        // only one wholly inside the source overlaps a formula without covering it.
        select(sourceStart, sourceStart + "y_2".length);
        expect([view.state.selection.from, view.state.selection.to]).toEqual([
          sourceStart,
          sourceStart + "y_2".length,
        ]);
        if (path === "the address box") {
          expect(press(view, "k", { ctrlKey: true })).toBe(false);
          expect(document.querySelector(".proof-link-box")).toBeNull();
        } else {
          const { taken, prevented } = paste();
          expect(taken).not.toBe(true);
          expect(prevented).toBe(false);
        }
        expect(handle.getMarkdown()).toBe("Link me $y_2$ here.\n");
        select(1, end);
        if (path === "the address box") {
          const { form, input } = openBox();
          input.value = address;
          form.dispatchEvent(new window.Event("submit", { bubbles: true, cancelable: true }));
        } else {
          expect(paste()).toEqual({ taken: true, prevented: true });
        }
        const formula = view.state.doc.firstChild?.child(1);
        expect(formula?.type.name).toBe("math_inline");
        expect(formula?.marks.find((mark) => mark.type.name === "link")?.attrs.href).toBe(address);
        expect(formula?.firstChild?.marks).toEqual([]);
        expect(view.dom.querySelectorAll(`a[href="${address}"]`)).toHaveLength(1);
        expect(handle.getMarkdown()).toBe(`[Link me $y_2$ here.](${address})\n`);
        // The box shows the link of a selection that starts at the formula.
        select(1 + "Link me ".length, end);
        expect(openBox().input.value).toBe(address);
      },
      { blockSchema: stagedSchema }
    );
  });
}

test("a caret in an inline formula's source folds, toggles and shows the control of the block that holds the formula, as a caret beside it does", async () => {
  await withMarksEditor(
    "# Heading $h_1$\n\nBody\n\n- [ ] Task $t_1$\n  - Child\n\nWords $w_1$ after.\n",
    ({ view }) => {
      const doc = view.state.doc;
      const control = document.querySelector<HTMLElement>(".proof-outline-controls");
      const body = doc.child(0).nodeSize + 1;
      const itemPos = doc.child(0).nodeSize + doc.child(1).nodeSize + 1;
      const item = () => view.state.doc.nodeAt(itemPos);
      const caretAt = (pos: number) => {
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
        view.focus();
      };
      const fold = () => press(view, "f", { ctrlKey: true, altKey: true });
      const toggle = () => press(view, "Enter", { ctrlKey: true });
      // What the outline does with the caret at `pos`; each change is undone once it is read.
      const outlineWith = (pos: number) => {
        // The control serves another block first, so a caret that finds no block leaves it there.
        caretAt(body);
        caretAt(pos);
        const served = control?.dataset.outlineBlockId;
        const folded = fold();
        const folds = [...(outlineFoldsKey.getState(view.state)?.folds.keys() ?? [])];
        if (folded) expect(fold()).toBe(true);
        const before = item()?.attrs.checked;
        const toggled = toggle();
        const checked = item()?.attrs.checked;
        if (toggled) expect(toggle()).toBe(true);
        expect(item()?.attrs.checked).toBe(before);
        expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(0);
        return { served, folded, folds, toggled, checked };
      };
      const formulas: number[] = [];
      doc.descendants((node, pos) => {
        if (node.type.name === "math_inline") formulas.push(pos);
      });
      const [inHeading, inItem, inParagraph] = formulas;
      expect(formulas).toHaveLength(3);
      expect(item()?.type.name).toBe("list_item");
      for (const { formula, expected } of [
        {
          formula: inHeading,
          expected: {
            served: doc.child(0).attrs.blockId,
            folded: true,
            folds: [0],
            toggled: false,
            checked: false,
          },
        },
        {
          formula: inItem,
          expected: {
            served: item()?.attrs.blockId,
            folded: true,
            folds: [itemPos],
            toggled: true,
            checked: true,
          },
        },
        {
          formula: inParagraph,
          expected: {
            served: doc.child(3).attrs.blockId,
            folded: false,
            folds: [],
            toggled: false,
            checked: false,
          },
        },
      ]) {
        // Beside the formula, in its textblock, then inside its source.
        expect(outlineWith(formula)).toEqual(expected);
        expect(outlineWith(formula + 2)).toEqual(expected);
      }
    },
    { blockSchema: stagedSchema }
  );
});

test("each edge of an inline formula is one caret stop for arrow keys, Backspace and Delete", async () => {
  await withMarksEditor(
    "Before $q_1$ after.\n",
    async ({ view, handle }) => {
      const shell = view.dom.querySelector<HTMLElement>('[data-math="inline"]');
      const source = shell?.querySelector<HTMLElement>("[data-math-source]");
      let start = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "math_inline") start = pos;
      });
      const end = start + (view.state.doc.nodeAt(start)?.nodeSize ?? 0);
      const window = view.dom.ownerDocument.defaultView as Window & typeof globalThis;
      const keyCodes = { ArrowLeft: 37, ArrowRight: 39, Backspace: 8, Delete: 46 } as const;
      // What ProseMirror's own keydown listener does with the key: offer it to each plugin.
      const press = (key: keyof typeof keyCodes, shiftKey = false) => {
        const event = new window.KeyboardEvent("keydown", {
          key,
          keyCode: keyCodes[key],
          shiftKey,
        });
        return view.someProp("handleKeyDown", (handler) => handler(view, event)) ?? false;
      };
      // A letter typed where Chrome's own insertion lands, as ProseMirror reads it back.
      const typeAt = (at: number) => {
        const typed = () => view.state.tr.insertText("Z", at);
        if (!view.someProp("handleTextInput", (input) => input(view, at, at, "Z", typed)))
          view.dispatch(typed());
      };
      // Chrome inserts at the source's start in the text before the formula, a place that looks
      // the same.
      for (const [edge, key, inside, typedAt, saved] of [
        [start, "ArrowRight", start + 1, start, "Before $Zq_1$ after.\n"],
        [end, "ArrowLeft", end - 1, end - 1, "Before $q_1Z$ after.\n"],
      ] as const) {
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, edge)));
        await formulasDrawn();
        expect(shell?.dataset.mathState).toBe("ready");
        expect(source?.hidden).toBe(true);
        // Shift still extends a range over the formula, as selection formatting needs.
        expect(press(key, true)).toBe(false);
        expect(press(key)).toBe(true);
        expect(view.state.selection.empty).toBe(true);
        expect(view.state.selection.from).toBe(inside);
        expect(source?.hidden).toBe(false);
        typeAt(typedAt);
        expect(formulas(view.state.doc)).toHaveLength(1);
        expect(handle.getMarkdown()).toBe(saved);
        expect(view.state.selection.from).toBe(inside + 1);
        view.dispatch(view.state.tr.delete(inside, inside + 1));
      }
      // From an end of the source, an arrow key toward it, Backspace at the start and Delete at
      // the end leave to the formula's edge there and delete nothing, so the next letter stands
      // right beside the formula. The paragraph is read with marks aside: the editor records
      // that alice wrote the letter.
      for (const [inside, key, edge, reading] of [
        [start + 1, "ArrowLeft", start, "Before Z$q_1$ after."],
        [start + 1, "Backspace", start, "Before Z$q_1$ after."],
        [end - 1, "ArrowRight", end, "Before $q_1$Z after."],
        [end - 1, "Delete", end, "Before $q_1$Z after."],
      ] as const) {
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, inside)));
        expect(source?.hidden).toBe(false);
        expect(press(key)).toBe(true);
        expect(view.state.selection.empty).toBe(true);
        expect(view.state.selection.from).toBe(edge);
        expect(handle.getMarkdown()).toBe("Before $q_1$ after.\n");
        await formulasDrawn();
        expect(source?.hidden).toBe(true);
        typeAt(edge);
        let paragraph = "";
        view.state.doc.firstChild?.forEach((node) => {
          paragraph +=
            node.type.name === "math_inline" ? `$${node.textContent}$` : (node.text ?? "");
        });
        expect(paragraph).toBe(reading);
        view.dispatch(view.state.tr.delete(edge, edge + 1));
      }
      // Leaving an emptied source still removes the formula, as the caret leaving it always does.
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, start + 1)));
      view.dispatch(view.state.tr.delete(start + 1, end - 1));
      expect(formulas(view.state.doc)).toEqual([""]);
      expect(press("ArrowRight")).toBe(true);
      expect(formulas(view.state.doc)).toEqual([]);
      expect(view.state.selection.from).toBe(start);
      expect(handle.getMarkdown()).toBe("Before  after.\n");
    },
    { blockSchema: stagedSchema }
  );
});

test("a range that reaches into a formula's source holds the whole formula or none of it", async () => {
  await withMarksEditor(
    "Bold me $y_2$ here.\n",
    ({ view, handle }) => {
      let start = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "math_inline") start = pos;
      });
      const end = start + (view.state.doc.nodeAt(start)?.nodeSize ?? 0);
      const last = (view.state.doc.firstChild?.nodeSize ?? 0) - 1;
      const select = ([anchor, head = anchor]: readonly number[], pointer = false) =>
        view.dispatch(
          view.state.tr
            .setSelection(TextSelection.create(view.state.doc, anchor, head))
            .setMeta("pointer", pointer)
        );
      // The selection before a key, the range Chrome reports after it, and the range held.
      for (const [before, reported, held] of [
        // Shift+End from the left edge: Chrome starts the range in the formula's own element.
        [[start], [start + 1, last], [start, last]],
        // Shift+ArrowRight from the left edge passes over the drawing: the range is the formula.
        [[start], [start + 1, end - 1], [start, end]],
        // Shift+ArrowLeft passes back over it: nothing is selected.
        [
          [start, end],
          [start + 1, end - 1],
          [start, start],
        ],
        // Shift+End from the right edge holds none of the formula.
        [[end], [start + 1, last], [end, last]],
        // Shift+ArrowLeft from the right edge passes over the drawing.
        [[end], [end, end - 1], [end, start]],
        // Shift+ArrowRight from one letter before the formula stops at its left edge.
        [
          [end, start - 1],
          [end, start + 1],
          [end, start],
        ],
        // A range from inside a shown source, as a drag that starts there makes, past either end
        // of the paragraph.
        [[start + 2], [start + 2, last], [start, last]],
        [[start + 2], [start + 2, 1], [end, 1]],
        // A range from the paragraph's start that reaches into the source from past it.
        [
          [1, last],
          [1, end - 2],
          [1, end],
        ],
        // A range inside the source alone stays.
        [[start + 1], [start + 1, start + 3], [start + 1, start + 3]],
      ] as const) {
        select(before);
        select(reported);
        expect([view.state.selection.anchor, view.state.selection.head]).toEqual([...held]);
      }
      // A pointer over the drawing holds the formula from either side, however often Chrome
      // reports the same place there.
      for (const [before, reported, held] of [
        [[1], [1, end - 1], [1, end]],
        [
          [1, end],
          [1, end - 1],
          [1, end],
        ],
        [[last], [last, start + 1], [last, start]],
        [
          [last, start],
          [last, end - 1],
          [last, start],
        ],
      ] as const) {
        select(before);
        select(reported, true);
        expect([view.state.selection.anchor, view.state.selection.head]).toEqual([...held]);
      }
      select([start]);
      select([start + 1, last]);
      const strong = toggleMark(view.state.schema.marks.strong);
      expect(strong(view.state, view.dispatch)).toBe(true);
      expect(handle.getMarkdown()).toBe("Bold me **$y_2$ here.**\n");
      expect(strong(view.state, view.dispatch)).toBe(true);
      expect(handle.getMarkdown()).toBe("Bold me $y_2$ here.\n");
    },
    { blockSchema: stagedSchema }
  );
});

test("the real math typing path handles repeated failing escapes with linear CPU growth", async () => {
  await withMarksEditor(
    "",
    ({ view }) => {
      const result = parsedWithinCostBounds(
        "math input failed escape suffix",
        {
          name: "escaped backslashes before a nonmatching dollar suffix",
          grow: (size) => `$${"\\\\#".repeat(size)}$ trailing`,
          full: 4_000,
        },
        (text) => {
          view.dispatch(
            view.state.tr.replaceWith(
              0,
              view.state.doc.content.size,
              view.state.schema.node("paragraph", null, view.state.schema.text(text))
            )
          );
          const end = view.state.doc.content.size - 1;
          expect(
            view.someProp("handleTextInput", (input) =>
              input(view, end, end, "$", () => view.state.tr.insertText("$", end))
            )
          ).toBeFalsy();
          return view.state.doc;
        }
      );
      expect(formulas(result)).toEqual([]);
      expect(result.textContent).toBe(`$${"\\\\#".repeat(4_000)}$ trailing`);
      for (const [before, expected] of [
        ["$x\\", []],
        ["\\$x", []],
        ["\\\\$x", []],
        ["$a\\$b", ["a\\$b"]],
        ["$x\u0085", []],
      ] as const) {
        view.dispatch(
          view.state.tr.replaceWith(
            0,
            view.state.doc.content.size,
            view.state.schema.node("paragraph", null, view.state.schema.text(before))
          )
        );
        const end = view.state.doc.content.size - 1;
        view.someProp("handleTextInput", (input) =>
          input(view, end, end, "$", () => view.state.tr.insertText("$", end))
        );
        expect(formulas(view.state.doc)).toEqual([...expected]);
      }
    },
    { blockSchema: stagedSchema }
  );
});
