import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { createHeadlessProof } from "../src/lib-headless";
import { drawFormula } from "../src/math-dom";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";

const table = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
) as { name: string; markdown: string; pm_json: unknown }[];
const blockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);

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
      blockSchema,
      blockId: () => `b-${String(++id).padStart(6, "0")}`,
    });
    const parsed = engine.parseMarkdown(row.markdown);
    expect(parsed.toJSON()).toEqual(row.pm_json);
    const source = formulas(parsed);
    expect(formulas(engine.parseMarkdown(engine.serializeMarkdown(parsed)))).toEqual(source);
    if (row.name === "math-forms") expect(source).toHaveLength(4);
    if (row.name === "math-dollars") {
      expect(source).toEqual(["a_1", "b^{2}", "x", "5", "\\alpha+\\{a_b*c\\}+\\$5", "x_1\n\nx_2"]);
    }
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
  await withMarksEditor("Before $x_1$ after.\n", async ({ view, handle }) => {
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
  });
});
