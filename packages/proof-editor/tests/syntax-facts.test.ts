import { expect, test } from "bun:test";
import { createHeadlessProof, type SyntaxFacts, type SyntaxTree } from "../src/lib-headless.js";

// The facts the parse records beside mdast's own (src/syntax-facts.ts), each read off the syntax
// tree `parseSyntax` answers for a constructed text, as the web app's readers read them: what a
// node of the tree carries in its `data`, by the node's type and where it starts.

interface Located {
  readonly type: string;
  readonly start: number | undefined;
  readonly facts: SyntaxFacts | undefined;
}

/** Every node of `tree`, in document order, with where it starts and the facts it carries. */
function nodesOf(tree: SyntaxTree): Located[] {
  const found: Located[] = [];
  const walk = (node: {
    type: string;
    position?: { start: { offset?: number } };
    data?: object;
    children?: unknown[];
  }): void => {
    found.push({
      facts: node.data as SyntaxFacts | undefined,
      start: node.position?.start.offset,
      type: node.type,
    });
    for (const child of node.children ?? []) walk(child as typeof node);
  };
  walk(tree as unknown as Parameters<typeof walk>[0]);
  return found;
}

async function syntaxOf(markdown: string): Promise<Located[]> {
  const { parseSyntax } = await createHeadlessProof({ readOnly: true });
  return nodesOf(parseSyntax(markdown));
}

test("an inline link and picture carry where their words end and where their destination stands", async () => {
  const markdown = 'see [words](dest "t"), ![alt](<pic.png>), [e]() and [r][x]\n\n[x]: y';
  const resources = (await syntaxOf(markdown))
    .filter((node) => node.type === "link" || node.type === "image")
    .map((node) => node.facts?.resource);
  expect(resources).toEqual([
    { destination: { end: 16, start: 12 }, labelEnd: 10 },
    // The angle brackets stand outside the destination.
    { destination: { end: 38, start: 31 }, labelEnd: 28 },
    // An empty destination stands at the `)`.
    { destination: { end: 46, start: 46 }, labelEnd: 44 },
    // A link by reference has no resource.
    undefined,
  ]);
  expect(markdown.slice(12, 16)).toBe("dest");
  expect(markdown.slice(31, 38)).toBe("pic.png");
  expect(markdown.charAt(28)).toBe("]");
  expect(markdown.charAt(46)).toBe(")");
});

test("a picture inside a link's words carries its own resource, and the link its own", async () => {
  const resources = (await syntaxOf("[a ![i](u) b](c)"))
    .filter((node) => node.type === "link" || node.type === "image")
    .map((node) => [node.type, node.facts?.resource]);
  expect(resources).toEqual([
    ["link", { destination: { end: 15, start: 14 }, labelEnd: 12 }],
    ["image", { destination: { end: 9, start: 8 }, labelEnd: 6 }],
  ]);
});

test("a fenced code block says whether its fence was closed, and an indented one says nothing", async () => {
  const fences = (await syntaxOf("```mermaid\ngraph\n```\n\n    indented\n\n~~~js\nopen"))
    .filter((node) => node.type === "code")
    .map((node) => node.facts?.fence);
  expect(fences).toEqual([{ closed: true }, undefined, { closed: false }]);
});

test("a code span carries where its opening backticks end and its closing ones start", async () => {
  const markdown = "a ``b ` c`` d and `e`";
  const spans = (await syntaxOf(markdown))
    .filter((node) => node.type === "inlineCode")
    .map((node) => [node.start, node.facts?.codeSpan]);
  expect(spans).toEqual([
    [2, { closerStart: 9, openerEnd: 4 }],
    [18, { closerStart: 20, openerEnd: 19 }],
  ]);
  expect(markdown.slice(4, 9)).toBe("b ` c");
});

test("a list item carries where its marker and its content start", async () => {
  const markdown = "- a\n  10) b\n1. c\n   * [ ] d\n-";
  const markers = (await syntaxOf(markdown))
    .filter((node) => node.type === "listItem")
    .map((node) => node.facts?.marker);
  expect(markers).toEqual([
    { contentStart: 2, end: 1, start: 0 },
    { contentStart: 15, end: 14, start: 12 },
    { contentStart: 22, end: 21, start: 20 },
    // An empty item's content starts where its marker ends.
    { contentStart: 29, end: 29, start: 28 },
  ]);
  expect(markdown.slice(12, 14)).toBe("1.");
});

test("the root lists every block quote prefix of the text, its marker and the space it takes", async () => {
  const [root] = await syntaxOf("> a\n>b\n  > > c");
  expect(root?.facts?.quotePrefixes).toEqual([
    { end: 2, markerEnd: 1, start: 0 },
    { end: 5, markerEnd: 5, start: 4 },
    { end: 11, markerEnd: 10, start: 9 },
    { end: 13, markerEnd: 12, start: 11 },
  ]);
});

test("a parse that mints no id keeps none but the ids its Markdown names", async () => {
  const { parseMarkdown } = await createHeadlessProof({ readOnly: true });
  const ids = (minted: boolean) => {
    const found: unknown[] = [];
    parseMarkdown("one\n\n- two", "space", "refuse", minted).descendants((node) => {
      if (node.isBlock) found.push(node.attrs.blockId);
      return true;
    });
    return found;
  };
  expect(ids(false).every((id) => id === null || id === undefined)).toBe(true);
  expect(ids(true).every((id) => typeof id === "string" && id !== "")).toBe(true);
});
