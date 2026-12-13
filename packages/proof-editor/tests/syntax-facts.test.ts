import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { ContentLines } from "../src/container-content-starts.js";
import { createHeadlessProof, type SyntaxFacts, type SyntaxTree } from "../src/lib-headless.js";
import { remarkSyntaxFacts } from "../src/syntax-facts.js";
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
    { closing: { end: 35, start: 32 }, contentStarts: [26], opening: { end: 25, start: 0 } },
    // The outer directive's lines hold the inner one's opening line and its fence.
    {
      closing: { end: 66, start: 62 },
      contentStarts: [47, 56, 58],
      opening: { end: 46, start: 37 },
    },
    // The inner directive's fence closes it, and the outer one's longer fence closes the outer.
    { closing: { end: 61, start: 58 }, contentStarts: [56], opening: { end: 55, start: 47 } },
    { contentStarts: [76], opening: { end: 75, start: 68 } },
  ]);
  expect(markdown.slice(0, 25)).toBe(':::callout{kind="note"}  ');
  expect(markdown.slice(62, 66)).toBe("::::");
  expect(markdown.slice(68, 75)).toBe(":::open");
});

// A directive whose opening line stands two spaces in has two columns taken off each later line:
// a line holding fewer loses what it holds, a blank line nothing, and a line holding more keeps
// the rest as its content.
test("a container directive carries where each line's content starts past its indentation", async () => {
  const markdown = "  :::note\n  b\n c\n\n    d\n  :::";
  const { parseSyntax } = await createHeadlessProof({});
  const directives = nodesOf(parseSyntax(markdown))
    .filter((node) => node.type === "containerDirective")
    .map((node) => node.facts?.directive);
  expect(directives).toEqual([
    {
      closing: { end: 29, start: 26 },
      contentStarts: [12, 15, 17, 20],
      opening: { end: 9, start: 2 },
    },
  ]);
  expect(markdown.slice(20, 23)).toBe("  d");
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

/** The content starts each container of `type` in `markdown` carries, in document order. */
async function contentStartsOf(markdown: string, type: string): Promise<unknown[]> {
  return (await syntaxOf(markdown))
    .filter((node) => node.type === type)
    .map((node) => node.facts?.contentStarts);
}

// A quote's lines start past its `> `; the lazy line between them goes on with no `>`, so it
// records nothing.
test("a block quote carries where each line it goes on to starts its content", async () => {
  expect(await contentStartsOf("> a\nb\n> c", "blockquote")).toEqual([[2, 8]]);
});

// The outer item takes two columns off each of its later lines and the inner one two more; the
// lazy line `c` goes on with neither, and `  d`, too short for the inner item, only with the outer.
test("a nested list carries where each line it goes on to starts its content", async () => {
  expect(await contentStartsOf("- a\n  - b\nc\n  d", "list")).toEqual([[2, 6, 14], [8]]);
});

// A definition's first line starts past its label and the space after it, each later line past
// four columns, and a blank line, which takes none off, at its own start: the empty line after
// the text's last line ending is one too.
test("a footnote definition carries where each line it goes on to starts its content", async () => {
  const markdown = "[^n]: a\n    b\n\n    c\n";
  expect(await contentStartsOf(markdown, "footnoteDefinition")).toEqual([[6, 12, 14, 19, 21]]);
});

// A tab reaches four columns, past the item's two, so the line's content starts past the tab, and
// a blank line in the item goes on with nothing taken off, its content starting at its own start.
test("a list item's tab-indented and zero-width continuations record where their content starts", async () => {
  expect(await contentStartsOf("- a\n\tb", "list")).toEqual([[2, 5]]);
  expect(await contentStartsOf("- a\n\n  b", "list")).toEqual([[2, 4, 7]]);
});

/** The content columns each node of `type` in `markdown` carries, in document order. */
async function contentColumnsOf(markdown: string, type: string): Promise<unknown[]> {
  const { parseSyntax } = await createHeadlessProof({});
  return nodesOf(parseSyntax(markdown))
    .filter((node) => node.type === type)
    .map((node) => node.facts?.contentColumns);
}

// Each content start carries the column, counted from its line's start, that the run of spaces
// and tabs there reaches: a tab the item took two columns of reaches four, as do the two spaces
// past a directive's two.
test("each content start carries the column the run of spaces and tabs there reaches", async () => {
  expect(await contentColumnsOf("> a\nb\n> c", "blockquote")).toEqual([[2, 2]]);
  expect(await contentColumnsOf("- a\n\tb", "list")).toEqual([[2, 4]]);
  const indented = "  :::note\n  b\n c\n\n    d\n  :::";
  expect(await contentColumnsOf(indented, "containerDirective")).toEqual([[2, 1, 0, 4]]);
});

// A directive two spaces in takes two of a tab's four columns, so the line's content starts past
// the tab, and the run there reaches the second tab's stop at column eight.
test("a content start inside a tab carries the column the parse counts for the rest of it", async () => {
  const markdown = "  :::note\n\t\tx\n  :::";
  const { parseSyntax } = await createHeadlessProof({});
  const directive = nodesOf(parseSyntax(markdown)).find(
    (node) => node.type === "containerDirective"
  );
  expect(directive?.facts?.directive?.contentStarts).toEqual([11]);
  expect(directive?.facts?.contentColumns).toEqual([8]);
});

/** The value-lead facts of each node of `type` in `markdown`, in document order. */
async function valueLeadsOf(markdown: string, type: string): Promise<unknown[]> {
  return (await syntaxOf(markdown))
    .filter((node) => node.type === type)
    .map((node) => [node.facts?.valueStarts, node.facts?.valueLeads]);
}

// A quote's prefix takes one column of the tab after `>`, so a line of code, or of a code span,
// starts with the tab's other two columns, which the code holds as spaces, and the second tab,
// which it holds as a tab: the line starts past the first tab's byte, its spaces and tabs reach
// six columns, two of them the first tab's rest. A line starting with neither records nothing.
test("a code block's and a code span's lines carry where and how their spaces and tabs start", async () => {
  const fenced = "> ```\n>\t\tcode\n> ```";
  expect(await valueLeadsOf(fenced, "code")).toEqual([[[8], [{ lead: 6, rest: 2 }]]]);
  const span = "> a `x\n>\ty`";
  expect(await valueLeadsOf(span, "inlineCode")).toEqual([[[9], [{ lead: 2, rest: 2 }]]]);
  expect(await valueLeadsOf("```\ncode\n```", "code")).toEqual([[undefined, undefined]]);
});

// A code span's line of a tab alone ends before the space its closing padding takes, which the run
// of spaces and tabs the line starts with reaches too: four columns of the tab, then that space.
test("a code span's line of spaces and tabs alone carries the padding space its run reaches", async () => {
  expect(await valueLeadsOf("a `\n\t `", "inlineCode")).toEqual([[[4], [{ lead: 5, rest: 0 }]]]);
});

// The header row and each body row carry their dividers; an escaped `|` divides nothing, and a
// line without a `|` that the table reads as a row carries none.
test("a table row carries where each `|` that delimits its cells stands", async () => {
  const markdown = "| a | b |\n| --- | :-: |\n| c \\| d | e\nf\n";
  const delimiters = (await syntaxOf(markdown))
    .filter((node) => node.type === "tableRow")
    .map((node) => [node.start, node.facts?.cellDelimiters]);
  expect(delimiters).toEqual([
    [0, [0, 4, 8]],
    [24, [24, 33]],
    [37, undefined],
  ]);
  expect(markdown.charAt(33)).toBe("|");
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

async function inlineSourceOf(markdown: string, type: string) {
  const { parseSyntax } = await createHeadlessProof({ readOnly: true });
  const root = parseSyntax(markdown) as unknown as {
    data?: { inlineSource?: { type: string; [key: string]: unknown }[] };
  };
  return (root.data?.inlineSource ?? []).filter((fact) => fact.type === type);
}

test("unmatched attention carries the tokenizer's source spans and flanking flags", async () => {
  expect(await inlineSourceOf("**a", "attention")).toContainEqual({
    type: "attention",
    start: 0,
    end: 2,
    marker: "*",
    open: true,
    close: false,
  });
  expect(await inlineSourceOf("**a**", "attention")).toEqual([]);
});

test("unmatched strikethrough carries the tokenizer's source spans and flanking flags", async () => {
  expect(await inlineSourceOf("~~a", "attention")).toContainEqual({
    type: "attention",
    start: 0,
    end: 2,
    marker: "~",
    open: true,
    close: false,
  });
  expect(await inlineSourceOf("~~a~~", "attention")).toEqual([]);
});

test("an unclosed code span carries only its opening backtick run", async () => {
  expect(await inlineSourceOf("a `b", "codeTextUnclosed")).toContainEqual({
    type: "codeTextUnclosed",
    start: 2,
    end: 3,
  });
  expect(await inlineSourceOf("a `b`", "codeTextUnclosed")).toEqual([]);
  expect(await inlineSourceOf("a \\`b", "codeTextUnclosed")).toEqual([]);
});

test("unresolved labels keep their opening and closing marker places", async () => {
  expect(await inlineSourceOf("[a][r]", "labelUnresolved")).toContainEqual({
    type: "labelUnresolved",
    start: 0,
    end: 3,
    labelEnd: 2,
    image: false,
  });
  expect(await inlineSourceOf("[a][r]", "labelMarker")).toContainEqual({
    type: "labelMarker",
    start: 0,
    end: 1,
    kind: "labelLink",
  });
  expect(await inlineSourceOf("[a](b)", "labelUnresolved")).toEqual([]);
});

test("failed resources and undefined full references keep their attempted ranges", async () => {
  expect(await inlineSourceOf("[a](b", "resourceAttempt")).toContainEqual({
    type: "resourceAttempt",
    start: 3,
    end: 5,
    closed: false,
  });
  expect(await inlineSourceOf("[a][r]", "referenceAttempt")).toContainEqual({
    type: "referenceAttempt",
    start: 3,
    end: 6,
    closed: true,
    defined: false,
  });
  expect(await inlineSourceOf("[a][r", "referenceAttempt")).toContainEqual({
    type: "referenceAttempt",
    start: 3,
    end: 5,
    closed: false,
    defined: false,
  });
});

test("the root records character escapes but none inside code", async () => {
  const [root] = await syntaxOf("\\** `\\*` \\\\**");
  expect(root?.facts?.escapes).toEqual([0, 9]);
  const [code] = await syntaxOf("`\\*`");
  expect(code?.facts?.escapes).toBeUndefined();
});

test("recording inline source facts changes neither documents nor syntax apart from the facts", async () => {
  const plain = unified().use(remarkParse);
  const recorded = unified().use(remarkParse).use(remarkSyntaxFacts);
  const withoutFacts = (value: unknown) =>
    JSON.parse(JSON.stringify(value, (key, field) => (key === "data" ? undefined : field)));
  const withFacts = await createHeadlessProof({ blockId: null, readOnly: true });
  const without = await createHeadlessProof({
    blockId: null,
    readOnly: true,
    wrapSpec(spec) {
      const parse = spec.parseMarkdown;
      if (parse === undefined) return spec;
      const { runner } = parse;
      return {
        ...spec,
        parseMarkdown: {
          ...parse,
          runner(this: unknown, ...args: Parameters<typeof runner>) {
            const node = args[1] as { type: string; data?: Record<string, unknown> };
            if (node.type === "root" && node.data !== undefined) {
              delete node.data.inlineSource;
              delete node.data.escapes;
            }
            return runner.apply(this, args);
          },
        },
      };
    },
  });
  const corpus = new URL("../../envoy/internal/dispatch/pmdoc/testdata/corpus/", import.meta.url);
  const documents = readdirSync(corpus)
    .filter((name) => name.endsWith(".md"))
    .sort()
    .map((name) => readFileSync(new URL(name, corpus), "utf8"));
  for (const markdown of [
    "**a",
    "**a**",
    "a `b",
    "[a](b",
    "[a][r]",
    "\\**",
    "[a](b)",
    ...documents,
  ]) {
    expect(withoutFacts(recorded.parse(markdown))).toEqual(withoutFacts(plain.parse(markdown)));
    expect(withFacts.parseMarkdown(markdown).toJSON()).toEqual(
      without.parseMarkdown(markdown).toJSON()
    );
  }
});

test("HTML text attempts keep their native ranges before rollback", async () => {
  expect(await inlineSourceOf("<span", "htmlTextAttempt")).toContainEqual({
    type: "htmlTextAttempt",
    start: 0,
    end: 5,
    closed: false,
  });
  expect(await inlineSourceOf("<span>x", "htmlTextAttempt")).toContainEqual({
    type: "htmlTextAttempt",
    start: 0,
    end: 6,
    closed: true,
  });
  expect(await inlineSourceOf("`<span`", "htmlTextAttempt")).toEqual([]);
});

test("autolink attempts keep their native ranges before rollback", async () => {
  expect(await inlineSourceOf("<https:", "autolinkAttempt")).toContainEqual({
    type: "autolinkAttempt",
    start: 0,
    end: 7,
    closed: false,
  });
  expect(await inlineSourceOf("<https://example.com>", "autolinkAttempt")).toContainEqual({
    type: "autolinkAttempt",
    start: 0,
    end: 21,
    closed: true,
  });
  expect(await inlineSourceOf("`<https:`", "autolinkAttempt")).toEqual([]);
});

test("an image start attempt keeps its bang only when it fails", async () => {
  expect(await inlineSourceOf("!", "imagePrefix")).toContainEqual({
    type: "imagePrefix",
    start: 0,
    end: 1,
  });
  expect(await inlineSourceOf("![a](b)", "imagePrefix")).toEqual([]);
  expect(await inlineSourceOf("\\!", "imagePrefix")).toEqual([]);
});

test("container facts visit recorded lines rather than sparse line-number holes", () => {
  const processor = unified().use(remarkParse).use(remarkSyntaxFacts).freeze();
  const extension = processor.data().fromMarkdownExtensions?.at(-1);
  if (extension === undefined || Array.isArray(extension)) {
    throw new Error("the syntax-fact extension was not installed");
  }
  const handler = extension.exit?.gfmFootnoteDefinitionLabel;
  if (handler === undefined) throw new Error("the footnote-label fact handler was not installed");
  const recorded = new ContentLines();
  recorded.record(50, 0, 0);
  recorded.record(1_000_001, 23, 23);
  recorded.record(1_000_003, 71, 71);
  const node: { type: string; data?: SyntaxFacts } = { type: "footnoteDefinition" };
  const point = { _bufferIndex: -1, _index: 0, column: 1, line: 1, offset: 0 };
  handler.call(
    {
      data: {},
      stack: [node],
      tokenStack: [[{ type: "gfmFootnoteDefinition", _contentLines: recorded }, undefined]],
    } as unknown as ThisParameterType<typeof handler>,
    { type: "gfmFootnoteDefinitionLabel", start: point, end: point }
  );
  expect(node.data?.contentStarts).toEqual([0, 23, 71]);
  expect(node.data?.contentColumns).toEqual([0, 23, 71]);
});

test("container content runs answer what a record by line number answers", () => {
  let seed = 7;
  const next = (bound: number): number => {
    seed = (seed * 1_103_515_245 + 12_345) % 2 ** 31;
    return seed % bound;
  };
  for (let round = 0; round < 2_000; round++) {
    const runs = new ContentLines();
    const byLine: (readonly [number, number])[] = [];
    let line = next(4);
    let start = next(10);
    for (let step = 0; step < 40; step++) {
      const move = next(10);
      if (move < 6) line += 1;
      else if (move === 6) line += 2 + next(1_000_000);
      else if (move === 9) line = Math.max(0, line - 1 - next(3));
      start += next(4) === 0 ? next(6) : 1;
      const column = next(4) === 0 ? next(3) : 0;
      runs.record(line, start, column);
      byLine[line] = [start, column];
    }
    expect(runs.starts()).toEqual(Object.values(byLine).map(([held]) => held));
    expect(runs.columns()).toEqual(Object.values(byLine).map(([, column]) => column));
  }
});

test("each container under a deep list keeps a start and a column for every blank line", async () => {
  const lists = (await syntaxOf(`- a\n  - b\n${"\n".repeat(20)}`))
    .filter((node) => node.type === "list")
    .map((node) => [node.facts?.contentStarts, node.facts?.contentColumns]);
  const blank = Array.from({ length: 21 }, (_, index) => 10 + index);
  const zeros = blank.map(() => 0);
  expect(lists).toEqual([
    [
      [2, 6, ...blank],
      [2, 2, ...zeros],
    ],
    [
      [8, ...blank],
      [4, ...zeros],
    ],
  ]);
  const spaced = (await syntaxOf(`- a\n${" \n".repeat(20)}`)).find((node) => node.type === "list");
  expect(spaced?.facts?.contentStarts).toEqual([
    2,
    ...Array.from({ length: 20 }, (_, index) => 5 + 2 * index),
    44,
  ]);
  expect(spaced?.facts?.contentColumns).toEqual([2, ...Array(20).fill(1), 0]);
});

test("the root records only its last paragraph's native EOF continuation scope", async () => {
  const { parseSyntax } = await createHeadlessProof({ blockId: null, readOnly: true });
  const rows = [
    ["One `tick", { start: 0, end: 9, lineEnded: false }],
    ["One `tick\n", { start: 0, end: 10, lineEnded: true }],
    ["One `tick\n ", { start: 0, end: 11, lineEnded: false }],
    ["One `tick\r\n ", { start: 0, end: 12, lineEnded: false }],
    ["\ufeff😀 `tick\n ", { start: 0, end: 10, lineEnded: false }],
    ["One `tick\n\n", undefined],
    ["One `tick\n\nnext", { start: 11, end: 15, lineEnded: false }],
    ["> One `tick\n>", { start: 2, end: 13, lineEnded: false }],
    ["- One `tick\n  ", { start: 2, end: 14, lineEnded: false }],
    [":::note\nOne `tick\n:::\n", undefined],
    [":::note\nOne `tick\n:::", undefined],
    ["[r]: x", undefined],
    ["| a |\n| - |\n", undefined],
    ["One `tick\n\n-", undefined],
    ["One `tick\n> ", undefined],
    ["One `tick\n# h", undefined],
    ["\tOne `tick", undefined],
    ["", undefined],
  ] as const;
  for (const [source, expected] of rows) {
    expect(nodesOf(parseSyntax(source))[0]?.facts?.paragraphContinuation, source).toEqual(expected);
  }
});

test("recording a paragraph continuation changes no existing syntax fact", () => {
  const enabled = unified().use(remarkParse).use(remarkSyntaxFacts).freeze();
  const disabled = unified().use(remarkParse).use(remarkSyntaxFacts).freeze();
  type FactHook = (type: string, fact: object) => void;
  for (const extension of disabled.data().micromarkExtensions ?? []) {
    // Micromark's public extension type omits this engine's native fact hook.
    const facts = extension as { inlineSourceFact?: { null: FactHook[] } };
    const hooks = facts.inlineSourceFact?.null;
    if (hooks === undefined) continue;
    for (const [index, hook] of hooks.entries()) {
      hooks[index] = (type, fact) => {
        if (type !== "paragraphContinuation") hook(type, fact);
      };
    }
  }
  for (const source of [
    "a *b* `c` and `open\n ",
    "> [a](b) \\* and `open\n>",
    "- [r][x]\n\n[x]: z",
    "a `open\n\n# h",
    "😀 `open\r\n ",
  ]) {
    const observed = JSON.parse(JSON.stringify(enabled.parse(source)));
    if (observed.data !== undefined) {
      delete observed.data.paragraphContinuation;
      if (Object.keys(observed.data).length === 0) delete observed.data;
    }
    expect(observed, source).toEqual(JSON.parse(JSON.stringify(disabled.parse(source))));
  }
});
