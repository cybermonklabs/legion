import { describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { formDocument, markdownForms } from "../../../../../proof-editor/scripts/markdown-forms.ts";
import type { DocumentNode } from "./judge.ts";
import { newTexts, seedOf } from "./new-texts.ts";

const corpus = [
  { id: "corpus:list", md: "- a\n- b\n\n1. c\n" },
  { id: "corpus:quote", md: "> q *e*\n\n# h\n" },
];

describe("the new texts", () => {
  const drawn = [...newTexts(7, 400, corpus)];

  test("are the same for the same seed, and others for another", () => {
    expect([...newTexts(7, 400, corpus)]).toEqual(drawn);
    expect([...newTexts(8_000, 400, corpus)].map(({ md }) => md)).not.toEqual(
      drawn.map(({ md }) => md)
    );
  });

  test("have an id each, and hold changed texts of the corpus", () => {
    expect(new Set(drawn.map(({ id }) => id)).size).toBe(400);
    expect(drawn.filter(({ id }) => id.startsWith("corpus:"))).toHaveLength(100);
  });

  test("have mixed texts of many lengths in one run", () => {
    const lengths = drawn
      .filter(({ id }) => id.startsWith("mixed:"))
      .map(({ md }) => md.split("\n").length);
    expect(new Set(lengths).size).toBeGreaterThan(10);
  });

  test("hold each form of a known cause, and documents that no text gives", () => {
    for (const form of Object.keys(markdownForms)) {
      expect(drawn.some(({ id }) => id.startsWith(`form, ${form}:`))).toBe(true);
    }
    expect(drawn.filter(({ doc }) => doc)).toHaveLength(50);
  });

  test("put a form into two containers, one in the other", () => {
    const nested = /^(?:> |- |1\. |\[\^z\]: |:{3,}callout\{\}\n){2}/;
    const texts = Array.from({ length: 50 }, (_, seed) => formDocument("bold on a space", seed));
    expect(texts.some((md) => nested.test(md))).toBe(true);
  });

  test("hold lists as a person types them, where the items alone are spaced", () => {
    const spaced = ({ type, attrs, content = [] }: DocumentNode): boolean =>
      (/_list$/.test(type) && attrs?.spread === false && content[0].attrs?.spread === true) ||
      content.some(spaced);
    expect(drawn.some(({ doc }) => doc && spaced(doc))).toBe(true);
  });

  test("put blanks that the two sides count otherwise into small constructs", () => {
    const constructs = drawn.filter(({ id }) => id.startsWith("construct:"));
    expect(constructs).toHaveLength(50);
    for (const blank of ["\v", "\f", "\u00a0"]) {
      expect(constructs.some(({ md }) => md.includes(blank))).toBe(true);
    }
  });

  test("put an emoji of two code units beside a mark", () => {
    expect(drawn.some(({ md }) => /[*_~]🎉|🎉[*_~]/u.test(md))).toBe(true);
  });

  test("do not change a text that is too long for a quick run", () => {
    const long = { id: "corpus:long", md: "word ".repeat(2_000) };
    const ids = [...newTexts(7, 400, [...corpus, long])].map(({ id }) => id);
    expect(ids.some((id) => id.startsWith("corpus:long"))).toBe(false);
    expect([...newTexts(7, 10, [long])]).toHaveLength(10);
  });
});

describe("the seed", () => {
  test("depends on the content and the borders of the files, and on no path", () => {
    const at = mkdtempSync(join(tmpdir(), "new-texts-"));
    try {
      const file = (name: string, content: string) => {
        writeFileSync(join(at, name), content);
        return join(at, name);
      };
      const [a, same, b, ab, rest] = [
        file("a", "one"),
        file("same", "one"),
        file("b", "two"),
        file("ab", "onet"),
        file("rest", "wo"),
      ];
      expect(seedOf([a, b])).toBe(seedOf([same, b]));
      expect(seedOf([a, b])).not.toBe(seedOf([b, a]));
      expect(seedOf([a, b])).not.toBe(seedOf([ab, rest]));
    } finally {
      rmSync(at, { recursive: true, force: true });
    }
  });
});
