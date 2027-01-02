import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { remarkTaskCheckOutsideItem } from "../src/task-check-outside-item.js";

interface Fixture {
  readonly name: string;
  readonly markdown: string;
}

const fixtures: Fixture[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
);

const corrected = unified().use(remarkParse).use(remarkGfm).use(remarkTaskCheckOutsideItem);

const gfm = unified().use(remarkParse).use(remarkGfm);

const commonMark = unified().use(remarkParse);

const AFTER_EMPTY_ITEM = [
  "task-after-empty-browser-code",
  "task-after-empty-browser-heading",
  "task-after-empty-browser-table",
  "task-after-empty-in-quote",
  "task-after-empty-ordered",
  "task-after-empty-second-item",
  "task-after-empty-tab",
  "task-after-empty-unchecked",
  "task-after-empty-upper",
  "task-after-empty-words",
  "task-emptied-browser",
];

const CONTROLS = [
  "task-after-empty-blank-line",
  "task-after-empty-box-only",
  "task-after-empty-escaped",
  "task-after-empty-full-item",
  "task-after-empty-link",
  "task-after-empty-paragraph",
];

function texts(names: readonly string[]): Map<string, string[]> {
  const byText = new Map<string, string[]>();
  for (const name of names) {
    const fixture = fixtures.find((each) => each.name === name);
    if (fixture === undefined) throw new Error(`fixtures.json holds no fixture named ${name}`);
    const holders = byText.get(fixture.markdown) ?? [];
    holders.push(name);
    byText.set(fixture.markdown, holders);
  }
  return byText;
}

interface MdastNode {
  type: string;
  value?: string;
  checked?: boolean | null;
  position?: { start: { line: number; column: number; offset?: number } };
  children?: MdastNode[];
}

function nodesOf(tree: MdastNode): MdastNode[] {
  return [tree, ...(tree.children ?? []).flatMap(nodesOf)];
}

function pointAt(source: string, offset: number) {
  const before = source.slice(0, offset);
  const lineStart = before.lastIndexOf("\n") + 1;
  return { column: offset - lineStart + 1, line: before.split("\n").length, offset };
}

for (const [markdown, names] of texts(AFTER_EMPTY_ITEM)) {
  test(`${names.join(" and ")}: the box after the empty list item reads as its text, from its place`, () => {
    const tree = corrected.parse(markdown) as MdastNode;
    expect(tree).toEqual(commonMark.parse(markdown) as MdastNode);
    const box = markdown.search(/\[[ xX]\]/);
    const opening = nodesOf(tree).find(
      (node) => node.type === "text" && node.position?.start.offset === box
    );
    expect(opening?.value?.slice(0, 3)).toBe(markdown.slice(box, box + 3));
    expect(opening?.position?.start).toEqual(pointAt(markdown, box));
    expect(nodesOf(tree).filter((node) => typeof node.checked === "boolean")).toEqual([]);
  });
}

for (const [markdown, names] of texts(CONTROLS)) {
  test(`${names.join(" and ")}: the control reads as remark-gfm alone reads it`, () => {
    expect(corrected.parse(markdown)).toEqual(gfm.parse(markdown));
  });
}

for (const markdown of [
  "- [x]: /u\n  [x] r",
  "- [a]: /u\n  [X]\tr *s*\n\n[x]: /v",
  "- a\n-\n\n  [x]\n  r\n\n[x]: /u",
  "- [a]: /u\n  [x] r",
  "- [a]: /u\n  [ ] r\n\n[x]: /u",
  "- [a]: /u\n  [x] *r*",
]) {
  test(`a box that does not open its item reads as its name: ${JSON.stringify(markdown)}`, () => {
    expect(corrected.parse(markdown)).toEqual(commonMark.parse(markdown));
  });
}

const TASKS = fixtures
  .map(({ name }) => name)
  .filter(
    (name) =>
      /^task-form-(checked|unchecked|upper)-/.test(name) ||
      /^task-form-(nested-task|blank)-/.test(name) ||
      name === "task-form-in-quote" ||
      name === "task-form-second-item" ||
      name === "task-markers"
  );

for (const [markdown, names] of texts(TASKS)) {
  test(`${names.join(" and ")}: a box opening its item's first block is GFM's task`, () => {
    const tree = corrected.parse(markdown) as MdastNode;
    expect(tree).toEqual(gfm.parse(markdown) as MdastNode);
    expect(nodesOf(tree).some((node) => typeof node.checked === "boolean")).toBe(true);
  });
}

const OTHERS = fixtures
  .map(({ name }) => name)
  .filter(
    (name) =>
      name.startsWith("task-") &&
      !AFTER_EMPTY_ITEM.includes(name) &&
      !CONTROLS.includes(name) &&
      !TASKS.includes(name)
  );

for (const [markdown, names] of texts(OTHERS)) {
  test(`${names.join(" and ")}: reads as remark-gfm alone reads it`, () => {
    expect(corrected.parse(markdown)).toEqual(gfm.parse(markdown));
  });
}
