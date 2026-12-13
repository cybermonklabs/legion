import { expect, test } from "bun:test";
import { join } from "node:path";
import { Counts } from "./counts.ts";
import { type HTMLRange, htmlSlashPositions } from "./html-slash.ts";
import { slashTrees } from "./slash-inputs.ts";

const range = (markdown: string, tag: string): HTMLRange => {
  const from = Buffer.byteLength(markdown.slice(0, markdown.indexOf(tag)));
  return { from, to: from + Buffer.byteLength(tag) };
};

test("a later-slash tag's position is read from its source lines, once per text", () => {
  const tag = "<img src=img/a.png>";
  for (const [markdown, expected] of [
    [`before ${tag} tail\n`, "mid-line"],
    [`[]()${tag} tail\n`, "mid-line"],
    [`${tag}\n\nAfter\n`, "first line"],
    [`${tag} tail\n\nAfter\n`, "first line"],
    [`${tag}\nnext\n`, "block-path line"],
    [`${tag}\n- next\n`, "block-path line"],
    [`before\n${tag} tail\n`, "block-path line"],
    [`before\\\n${tag} tail\n`, "block-path line"],
    [`\n${tag}\n`, "first line"],
    [`> ${tag}\n>\n> After\n`, "first line"],
    [`- a\n- ${tag}\n`, "first line"],
    [`- ${tag}\n  next\n`, "block-path line"],
    [`- [ ] ${tag}\n`, "mid-line"],
    [`é ${tag}\n`, "mid-line"],
  ] as const) {
    const place = range(markdown, tag);
    expect(htmlSlashPositions(markdown, [place, place])).toEqual([expected]);
  }
});

test("a type-6 tag behind only guards or at a line's start is counted apart", () => {
  const tag = "<div class=a/b>";
  for (const [markdown, expected] of [
    [`[]()${tag} tail\n`, ["mid-line", "type-6 guarded"]],
    [`> []()[]()${tag} tail\n`, ["mid-line", "type-6 guarded"]],
    [`before []()${tag} tail\n`, ["mid-line"]],
    [`before ${tag} tail\n`, ["mid-line"]],
    [`${tag} tail\n\nAfter\n`, ["first line", "type-6 line start"]],
    [`before\n${tag} tail\n`, ["block-path line", "type-6 line start"]],
  ] as const) {
    expect(htmlSlashPositions(markdown, [range(markdown, tag)])).toEqual([...expected]);
  }
  const markdown = "[]()<img src=img/a.png> tail\n";
  expect(htmlSlashPositions(markdown, [range(markdown, "<img src=img/a.png>")])).toEqual([
    "mid-line",
  ]);
});

test("each HTML-node seed of the shared slash file is in the class at its tag's place", () => {
  const sets = new Map(slashTrees(join(import.meta.dir, "../..")));
  for (const tree of sets.get("html") ?? []) {
    const values: string[] = [];
    const walk = (node: { type: string; attrs?: Record<string, unknown>; content?: unknown[] }) => {
      if (node.type === "html" && typeof node.attrs?.value === "string")
        values.push(node.attrs.value);
      for (const child of (node.content ?? []) as (typeof node)[]) walk(child);
    };
    walk(tree.input);
    for (const value of values) {
      expect(tree.seed).toContain(value);
      expect(htmlSlashPositions(tree.seed, [range(tree.seed, value)])?.length).toBeGreaterThan(0);
    }
  }
  for (const tree of sets.get("literal") ?? []) {
    expect(htmlSlashPositions(tree.seed, [])).toEqual([]);
  }
});

test("the slash must be in an unquoted value after its first character", () => {
  for (const [tag, type6] of [
    ["<div class=a/b>", true],
    ["<DIV CLASS=A/B>", true],
    ["<link href=/css/a.css>", true],
    ["<iframe src=//x.test/e>", true],
    ["<a href=/docs/x>", false],
    ["<img src=img/a.png>", false],
    ["<kbd a=//b>", false],
    ['<kbd title="a/b" a=//b>', false],
    ["<kbd a='a/b' b=c/d>", false],
  ] as const) {
    expect(htmlSlashPositions(tag, [range(tag, tag)])).toEqual(
      type6 ? ["first line", "type-6 line start"] : ["first line"]
    );
  }
  for (const tag of [
    "<a href=/about>",
    "<img src=/logo.png>",
    "<kbd a=/b>",
    "<kbd a=/>",
    '<img src="img/a.png">',
    "<kbd a='//b'>",
    "<!-- <kbd a=//b> -->",
    "</kbd>",
  ]) {
    expect(htmlSlashPositions(tag, [range(tag, tag)])).toEqual([]);
  }
});

test("code, escaped text and a tag the parser placed no HTML range on are not counted", () => {
  for (const markdown of ["`<kbd a=//b>`", "\\<kbd a=//b>", "```\n<kbd a=//b>\n```\n"]) {
    expect(htmlSlashPositions(markdown, [])).toEqual([]);
  }
  expect(htmlSlashPositions("<kbd a=//b>", undefined)).toBeUndefined();
});

test("a counts-only report prints positions and field outcomes, never ranges or text", () => {
  const counts = new Counts();
  counts.add("production:comment", {
    text: true,
    htmlSlash: ["mid-line", "type-6 guarded"],
    outcomes: [
      ["read:written", "c"],
      ["read:parse", "equal"],
    ],
  });
  counts.add("production:comment", { text: true, outcomes: [["read:parse", "equal"]] });
  const lines = counts.lines(2, true).join("\n");
  expect(lines).toContain("html-unquoted-slash: texts by position\ninput class\tposition\ttexts");
  expect(lines).toContain("production:comment\tmid-line\t1");
  expect(lines).toContain("production:comment\ttype-6 guarded\t1");
  expect(lines).toContain("production:comment\tfirst line\t0");
  expect(lines).toContain("html-unquoted-slash: field outcomes, base and head pmdoc");
  expect(lines).toContain("production:comment\ttype-6 guarded\tread:written\tc\t1");
  expect(lines).toContain("production:comment\tmid-line\tread:parse\tequal\t1");
  const saved = Counts.fromJSON(JSON.parse(JSON.stringify(counts)));
  expect(saved.lines(2, true)).toEqual(counts.lines(2, true));
});
