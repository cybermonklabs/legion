import { expect, test } from "bun:test";
import { Counts } from "./counts.ts";
import type { JSONNode } from "./engine.ts";
import { feffUnderscore } from "./feff-underscore.ts";

const text = (value: string, marks: string[] = []): JSONNode => ({
  type: "text",
  text: value,
  ...(marks.length > 0 ? { marks: marks.map((type) => ({ type })) } : {}),
});
const doc = (...inline: JSONNode[]): JSONNode => ({
  type: "doc",
  content: [{ type: "paragraph", content: inline }],
});
const markdown = "\uFEFF_under_ Quokka words";
const literal = doc(text(markdown));
const emphasis = doc(text("\uFEFF"), text("under", ["emphasis"]), text(" Quokka words"));

test("main's literal underscores and the engine's emphasis after U+FEFF are told apart", () => {
  expect(feffUnderscore(markdown, literal, emphasis)).toBe("pmdocTextEngineEmphasis");
  expect(feffUnderscore(markdown, emphasis, emphasis)).toBe("bothEmphasis");
  expect(feffUnderscore(markdown, literal, literal)).toBe("bothText");
  expect(feffUnderscore(markdown, emphasis, literal)).toBe("other");
  expect(feffUnderscore(markdown, undefined, emphasis)).toBe("other");
});

test("an underscore run without U+FEFF, or emphasis over other text, is not in the class", () => {
  expect(feffUnderscore("_under_ Quokka words", literal, emphasis)).toBeUndefined();
  expect(
    feffUnderscore(markdown, literal, doc(text("\uFEFF_under_ "), text("Quokka", ["emphasis"])))
  ).toBe("bothText");
});

test("the class's texts and their caller outcomes are counted under the input class", () => {
  const counts = new Counts();
  const nel = { pmdoc: [], engine: [] };
  counts.add("production:comment", {
    text: true,
    nel,
    feffUnderscore: "pmdocTextEngineEmphasis",
    outcomes: [
      ["read:display_latest", "c", "marks +emphasis"],
      ["fact:feff_snippet_hits", "c", "value changed"],
    ],
  });
  counts.add("production:comment", {
    text: true,
    nel,
    outcomes: [["read:display_latest", "equal"]],
  });
  const lines = counts.lines(2, true);
  const heading = lines.indexOf(
    "feff-before-underscore: a U+FEFF right before an underscore run in stored text"
  );
  expect(heading).toBeGreaterThan(-1);
  expect(lines[heading + 2]).toBe("production:comment\t1\t1\t0\t0\t0");
  expect(lines).toContain("production:comment\tread:display_latest\tc\t1");
  expect(lines).toContain("production:comment\tfact:feff_snippet_hits\tc\t1");
  expect(lines).not.toContain("production:comment\tread:display_latest\tequal\t1");
});
