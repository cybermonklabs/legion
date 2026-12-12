import { expect, test } from "bun:test";
import type { JSONNode } from "./engine.ts";
import * as htmlClasses from "./html-after-break.ts";

const paragraph = (value: string): JSONNode => ({
  type: "doc",
  content: [{ type: "paragraph", content: [{ type: "html", attrs: { value } }] }],
});

test("the raw HTML value class includes block-opening lines without a preceding hard break", () => {
  const classify = "htmlBlockLine" in htmlClasses ? htmlClasses.htmlBlockLine : undefined;
  expect(typeof classify).toBe("function");
  if (typeof classify !== "function") return;
  expect(classify(paragraph('<i a="\n- y\n">'), paragraph('<i a="\n - y\n">'))).toEqual({
    pmdoc: true,
    engine: true,
    differs: true,
    indentationAlone: true,
  });
  for (const value of ['<i a="\ny\n">', '<i a="\n    - y\n">', '<i a="\n\t- y\n">']) {
    expect(classify(paragraph(value), paragraph(value))).toBeUndefined();
  }
});
