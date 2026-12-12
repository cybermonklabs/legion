import { expect, test } from "bun:test";
import { createHeadlessProof, type SyntaxFacts, type SyntaxTree } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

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

test("a fenced code block carries its fence lines and their widths, a closing one where it is closed", async () => {
  const markdown = "```mermaid\ngraph\n```\n\n> ```\n> q\n> ```\n\n~~~~ js \nopen";
  const lines = (await syntaxOf(markdown))
    .filter((node) => node.type === "code")
    .map((node) => node.facts?.fenceLines);
  expect(lines).toEqual([
    { closing: { end: 20, start: 17, width: 3 }, opening: { end: 10, start: 0, width: 3 } },
    // A quote's prefix stands before each line.
    { closing: { end: 37, start: 34, width: 3 }, opening: { end: 27, start: 24, width: 3 } },
    // The info string and the whitespace after it stand in the opening line.
    { opening: { end: 47, start: 39, width: 4 } },
  ]);
  expect(markdown.slice(34, 37)).toBe("```");
  expect(markdown.slice(39, 47)).toBe("~~~~ js ");
});

test("a container directive carries its fence lines, a closing one where a fence of its own closes it", async () => {
  const markdown =
    ':::callout{kind="note"}  \nwords\n:::\n\n::::outer\n:::inner\nx\n:::\n::::\n\n:::open\ny';
  const { parseSyntax } = await createHeadlessProof({});
  const directives = nodesOf(parseSyntax(markdown))
    .filter((node) => node.type === "containerDirective")
    .map((node) => node.facts?.directive);
  expect(directives).toEqual([
    { closing: { end: 35, start: 32 }, opening: { end: 25, start: 0 } },
    { closing: { end: 66, start: 62 }, opening: { end: 46, start: 37 } },
    // The inner directive's fence closes it, and the outer one's longer fence closes the outer.
    { closing: { end: 61, start: 58 }, opening: { end: 55, start: 47 } },
    { opening: { end: 75, start: 68 } },
  ]);
  expect(markdown.slice(0, 25)).toBe(':::callout{kind="note"}  ');
  expect(markdown.slice(62, 66)).toBe("::::");
  expect(markdown.slice(68, 75)).toBe(":::open");
});

test("a footnote definition and a footnote call carry where their label stands", async () => {
  const markdown = "a[^n] b\n\n[^n]: note";
  const labels = (await syntaxOf(markdown))
    .filter((node) => node.type === "footnoteReference" || node.type === "footnoteDefinition")
    .map((node) => [node.type, node.facts?.label]);
  expect(labels).toEqual([
    ["footnoteReference", { end: 5, start: 1 }],
    ["footnoteDefinition", { end: 13, start: 9 }],
  ]);
  expect(markdown.slice(9, 13)).toBe("[^n]");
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

// Each attribute of a container directive's `{…}` in written order, as each span of it reads in
// the text: a name written twice is two attributes, a character reference stands as written, and
// a quoted value holds its quotes and its spaces.
test("a container directive carries where its attributes, their names, separators and values stand", async () => {
  const markdown = ":::ask{#q1 .wide state=\"a b\" answer=x&amp;y state='z' multiple}\nWhich?\n:::";
  const { parseSyntax } = await createHeadlessProof({});
  const [directive] = nodesOf(parseSyntax(markdown)).filter(
    (node) => node.type === "containerDirective"
  );
  const facts = directive?.facts?.directiveAttributes;
  expect(facts === undefined ? undefined : markdown.slice(facts.start, facts.end)).toBe(
    "{#q1 .wide state=\"a b\" answer=x&amp;y state='z' multiple}"
  );
  const at = (span: { start: number; end: number } | undefined) =>
    span === undefined ? undefined : markdown.slice(span.start, span.end);
  expect(
    facts?.attributes.map((attribute) => ({
      name: attribute.name,
      nameSpan: at(attribute.nameSpan),
      separator: at(attribute.separator),
      value: at(attribute.value),
    }))
  ).toEqual([
    { name: "id", nameSpan: "#", separator: undefined, value: "q1" },
    { name: "class", nameSpan: ".", separator: undefined, value: "wide" },
    { name: "state", nameSpan: "state", separator: "=", value: '"a b"' },
    { name: "answer", nameSpan: "answer", separator: "=", value: "x&amp;y" },
    { name: "state", nameSpan: "state", separator: "=", value: "'z'" },
    { name: "multiple", nameSpan: "multiple", separator: undefined, value: undefined },
  ]);
});

// The parse reads a container directive's `{…}` on its opening line alone, so a block that runs
// onto the next line opens no directive, and no node carries its attributes.
test("an attribute block that runs onto a second line opens no directive", async () => {
  const { parseSyntax } = await createHeadlessProof({});
  const nodes = nodesOf(parseSyntax(':::callout{kind="a\nb"}\nwords\n:::'));
  expect(nodes.filter((node) => node.type === "containerDirective")).toEqual([]);
  expect(nodes.some((node) => node.facts?.directiveAttributes !== undefined)).toBe(false);
});

test("one headless instance reads an ask with or without its typed-block step", async () => {
  const engine = await createHeadlessProof({
    blockId: null,
    blockSchema: serverBlockSchema,
    readOnly: true,
  });
  const markdown = ':::ask{#q state="answered"}\nWhich?\n:::';
  type Directive = { attributes?: Record<string, string>; children?: Directive[] };
  const drawn = engine.parseSyntax(markdown) as unknown as Directive;
  const raw = engine.parseSyntax(markdown, "space", "refuse", "none") as unknown as Directive;
  expect(drawn.children?.[0]?.attributes).toEqual({ id: "q" });
  expect(raw.children?.[0]?.attributes).toEqual({ id: "q", state: "answered" });
});
