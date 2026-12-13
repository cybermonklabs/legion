/**
 * The rows that hold the indented-code hunk of `patches/micromark@4.0.2.patch`
 * (packages/proof-editor/docs/upstream.md, "Editor and parser patches"): micromark's pull request
 * 273 (https://github.com/micromark/micromark/pull/273), which fixes its issue 272. Indented code
 * ends where a new container starts, so a list that opens on the line after it takes none of the
 * restrictions on a list that interrupts a paragraph: it may start at a number other than 1, and its
 * first item may be empty. The two rows are that pull request's own tests, read as mdast through
 * remark-parse, the parser the editor's engine builds on.
 */

import { expect, test } from "bun:test";
import remarkParse from "remark-parse";
import { unified } from "unified";

interface Block {
  type: string;
  ordered?: boolean | null;
  start?: number | null;
  value?: string;
  children?: Block[];
}

/** Each top-level block of `markdown` as its type, with a list's start and its items' words. */
function blocks(markdown: string): unknown[] {
  const words = (node: Block): string =>
    node.value ?? (node.children ?? []).map(words).join("");
  return (unified().use(remarkParse).parse(markdown).children as Block[]).map((node) =>
    node.type === "list"
      ? { list: node.ordered ? node.start : "bullet", items: (node.children ?? []).map(words) }
      : { [node.type]: words(node) }
  );
}

test("an ordered list starting at 2 opens after indented code", () => {
  expect(blocks("    code\n\n2. word")).toEqual([{ code: "code" }, { list: 2, items: ["word"] }]);
});

test("a list whose first item's marker line is blank opens after indented code", () => {
  expect(blocks("    code\n-\n  word")).toEqual([{ code: "code" }, { list: "bullet", items: ["word"] }]);
});
