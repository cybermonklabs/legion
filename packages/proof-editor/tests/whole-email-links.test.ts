import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import remarkGfm from "remark-gfm";
import remarkInlineLinks from "remark-inline-links";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { remarkContainerDirectives } from "../src/lib-remark-directive-plugin.js";
import { withNullAlignmentsAsNone } from "../src/table-cell-alignment";
import {
  emailLinksInText,
  OBJECT_REPLACEMENT,
  remarkWholeEmailLinks,
  type TextRun,
  textRunsOf,
} from "../src/whole-email-links.js";
import { serverBlockSchema as blockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";
import { pastePlainText, withHTMLElementGlobal } from "./paste";

interface Run {
  readonly text: string;
  readonly link: string | null;
}

function plain(text: string): Run {
  return { text, link: null };
}

function address(text: string): Run {
  return { text, link: `mailto:${text}` };
}

function runsOf(doc: ProseMirrorNode): Run[] {
  const runs: Run[] = [];
  doc.descendants((node) => {
    if (!node.isInline) return true;
    const link = node.marks.find((mark) => mark.type.name === "link");
    runs.push({
      text: node.isText ? (node.text ?? "") : `[${node.type.name}]`,
      link: link === undefined ? null : String(link.attrs.href),
    });
    return false;
  });
  return runs;
}

type NodeJson = { type: string; attrs?: Record<string, unknown>; content?: NodeJson[] };

function tree(doc: ProseMirrorNode): NodeJson {
  const strip = (node: NodeJson): NodeJson => {
    const attrs = { ...node.attrs };
    delete attrs[BLOCK_ID_ATTR];
    return { ...node, attrs, content: node.content?.map(strip) };
  };
  return strip(withNullAlignmentsAsNone(doc).toJSON() as NodeJson);
}

interface Row {
  readonly markdown: string;
  readonly runs: readonly Run[];
  readonly definition?: string;
}

const CHANGED_ROWS: readonly Row[] = [
  {
    markdown:
      "projects/example-project/serviceAccounts/agent-hosts@example-project.iam.gserviceaccount.com",
    runs: [
      plain(
        "projects/example-project/serviceAccounts/agent-hosts@example-project.iam.gserviceaccount.com"
      ),
    ],
  },
  {
    markdown: "projects/p/serviceAccounts/agent-hosts@example.com",
    runs: [plain("projects/p/serviceAccounts/agent-hosts@example.com")],
  },
  {
    markdown: "serviceAccounts/000000000000-compute@developer.gserviceaccount.com",
    runs: [plain("serviceAccounts/000000000000-compute@developer.gserviceaccount.com")],
  },
  {
    markdown: "a/b.c@example.com",
    runs: [plain("a/b.c@example.com")],
  },
  { markdown: "a/b+c@example.com", runs: [plain("a/b+c@example.com")] },
  { markdown: "a/b_c@example.com", runs: [plain("a/b_c@example.com")] },
  {
    markdown: "a/b.c@example.com, d/e.f@example.com.",
    runs: [plain("a/b.c@example.com, d/e.f@example.com.")],
  },
  {
    markdown: "projects/p/serviceAccounts/agent-hosts\\@example.com",
    runs: [plain("projects/p/serviceAccounts/agent-hosts@example.com")],
  },
  {
    markdown: "a.b+c_d%e-f@example.com",
    runs: [plain("a.b+c_d%e-f@example.com")],
  },
  {
    markdown: "agent&amp;hosts@example.com",
    runs: [plain("agent&hosts@example.com")],
  },
  {
    markdown: "x $agent&#45;hosts@example.com",
    runs: [plain("x $agent-hosts@example.com")],
  },
  { markdown: "x 'agent&#45;hosts@example.com'", runs: [plain("x 'agent-hosts@example.com'")] },
  { markdown: "x =agent&#45;hosts@example.com", runs: [plain("x =agent-hosts@example.com")] },
  { markdown: "x #agent&#45;hosts@example.com", runs: [plain("x #agent-hosts@example.com")] },
  { markdown: "x ?agent&#45;hosts@example.com", runs: [plain("x ?agent-hosts@example.com")] },
  { markdown: "x ^agent&#45;hosts@example.com", runs: [plain("x ^agent-hosts@example.com")] },
  {
    markdown: "agent&#45;hosts@example.com",
    runs: [address("agent-hosts@example.com")],
  },
  {
    markdown: "x agent&#45;hosts@example.com",
    runs: [plain("x "), address("agent-hosts@example.com")],
  },
  {
    markdown: "xé&#45;hosts@example.com",
    runs: [plain("xé"), address("-hosts@example.com")],
  },
  {
    markdown: "x<br>projects/p/serviceAccounts/agent-hosts@example.com",
    runs: [
      plain("x"),
      plain("[html]"),
      plain("projects/p/serviceAccounts/agent-hosts@example.com"),
    ],
  },
  {
    markdown: "`SA:`agent&#45;hosts@example.com",
    runs: [plain("SA:"), address("agent-hosts@example.com")],
  },
  {
    markdown:
      '<span data-proof="comment" data-id="c1" data-by="user:x">a</span>gent&#45;hosts@example.com',
    runs: [plain("a"), address("gent-hosts@example.com")],
  },
  {
    markdown: "alice@example.com/bob-smith@example.com",
    runs: [address("alice@example.com"), plain("/bob-smith@example.com")],
  },
  {
    markdown: "mail a@b.co&c-d@e.co now",
    runs: [plain("mail "), address("a@b.co"), plain("&c-d@e.co now")],
  },
];

const CONTROL_ROWS: readonly Row[] = [
  {
    markdown: "Grant act-as on agent-hosts@example-project.iam.gserviceaccount.com.",
    runs: [
      plain("Grant act-as on "),
      address("agent-hosts@example-project.iam.gserviceaccount.com"),
      plain("."),
    ],
  },
  { markdown: "agent-hosts@example.com", runs: [address("agent-hosts@example.com")] },
  {
    markdown: "x agent-hosts@example.com",
    runs: [plain("x "), address("agent-hosts@example.com")],
  },
  {
    markdown: "serviceAccounts/agenthosts@example.com",
    runs: [plain("serviceAccounts/agenthosts@example.com")],
  },
  {
    markdown: "xé-agent@example.com",
    runs: [plain("xé"), address("-agent@example.com")],
  },
  {
    markdown: "a@b.co+c@d.co",
    runs: [address("a@b.co"), address("+c@d.co")],
  },
  {
    markdown: "www\\.a'b@c.test",
    runs: [{ text: "www.a", link: "http://www.a" }, plain("'"), address("b@c.test")],
  },
  {
    markdown: "q/www.a.b~hosts@example.com",
    runs: [
      plain("q/"),
      { text: "www.a.b~", link: "http://www.a.b~" },
      address("hosts@example.com"),
    ],
  },
  {
    markdown: "x@y.co&#45;%hosts@example.com",
    runs: [address("x@y.co"), plain("-%"), address("hosts@example.com")],
  },
  {
    markdown: "x@y.co&#45;*hosts@example.com",
    runs: [address("x@y.co"), plain("-*"), address("hosts@example.com")],
  },
  {
    markdown: "%www.?hosts@example.com",
    runs: [
      plain("%"),
      { text: "www", link: "http://www" },
      plain(".?"),
      address("hosts@example.com"),
    ],
  },
  {
    markdown: "'_www.a.bhosts@example.com",
    runs: [plain("'"), address("_www.a.bhosts@example.com")],
  },
  {
    markdown: "q/&#45;www.a.bhosts@example.com",
    runs: [plain("q/-"), address("www.a.bhosts@example.com")],
  },
  {
    markdown: "http://&#45;a.b@c.co",
    runs: [plain("http://-"), address("a.b@c.co")],
  },
  {
    markdown: "*agent*-hosts@example.com",
    runs: [plain("agent"), address("-hosts@example.com")],
  },
  {
    markdown: "`agent`-hosts@example.com",
    runs: [plain("agent"), address("-hosts@example.com")],
  },
  {
    markdown: "*agent*&#45;hosts@example.com",
    runs: [plain("agent"), plain("-"), address("hosts@example.com")],
  },
  {
    markdown: "`agent`&#45;hosts@example.com",
    runs: [plain("agent"), plain("-"), address("hosts@example.com")],
  },
  {
    markdown: "[agent-hosts@example.com](mailto:agent-hosts@example.com)",
    runs: [address("agent-hosts@example.com")],
  },
  {
    markdown:
      "agent-[hosts@example-project.iam.gserviceaccount.com](mailto:hosts@example-project.iam.gserviceaccount.com)",
    runs: [plain("agent-"), address("hosts@example-project.iam.gserviceaccount.com")],
  },
  {
    markdown: "agent-[\\[hosts@example.com](mailto:[hosts@example.com)",
    runs: [plain("agent-"), address("[hosts@example.com")],
  },
  { markdown: "<agent-hosts@example.com>", runs: [address("agent-hosts@example.com")] },
  {
    markdown: "agent-<hosts@example.com>",
    runs: [plain("agent-"), address("hosts@example.com")],
  },
  {
    markdown: "a/<hosts@example.com>",
    runs: [plain("a/"), address("hosts@example.com")],
  },
  {
    markdown: "agent-[hosts@example.com][r]",
    definition: "[r]: mailto:hosts@example.com",
    runs: [plain("agent-"), address("hosts@example.com")],
  },
  {
    markdown: "x[a@b.test][r]",
    definition: "[r]: mailto:a@b.test",
    runs: [plain("x"), address("a@b.test")],
  },
  {
    markdown: "dispatch://person/john.doe@example.com",
    runs: [plain("dispatch://person/john.doe@example.com")],
  },
  {
    markdown: "dispatch://issue/ACME-1/agent-hosts@example.com",
    runs: [plain("dispatch://issue/ACME-1/agent-hosts@example.com")],
  },
  {
    markdown: "dispatch://person/a@b.co/x-y@example.com",
    runs: [plain("dispatch://person/a@b.co/x-y@example.com")],
  },
  {
    markdown: "see dispatch://person/a@b.co then agent-hosts@example.com",
    runs: [plain("see dispatch://person/a@b.co then "), address("agent-hosts@example.com")],
  },
  {
    markdown: "dispatch://x@y.co,agent-hosts@example.com",
    runs: [plain("dispatch://x@y.co,agent-hosts@example.com")],
  },
];

const HARD_BREAK = plain("[hardbreak]");

interface Context {
  readonly name: string;
  readonly block: (markdown: string) => string;
  readonly runs: readonly Run[];
}

const CONTEXTS: readonly Context[] = [
  { name: "a paragraph", block: (markdown) => markdown, runs: [] },
  {
    name: "at a line's start",
    block: (markdown) => `Lead\\\n${markdown}`,
    runs: [plain("Lead"), HARD_BREAK],
  },
  { name: "a list item", block: (markdown) => `- ${markdown}`, runs: [] },
  { name: "a typed block", block: (markdown) => `:::callout{}\n${markdown}\n:::`, runs: [] },
  {
    name: "a list item in a typed block",
    block: (markdown) => `:::callout{}\n- ${markdown}\n:::`,
    runs: [],
  },
  { name: "a quote", block: (markdown) => `> ${markdown}`, runs: [] },
  {
    name: "a table cell",
    block: (markdown) => `| a |\n| --- |\n| ${markdown} |`,
    runs: [plain("a")],
  },
];

function inContext(row: Row, context: Context): string {
  const block = context.block(row.markdown);
  return row.definition === undefined ? block : `${block}\n\n${row.definition}`;
}

const headlessEngines = Promise.all([
  createHeadlessProof({ blockSchema }),
  createHeadlessProof({ blockSchema, readOnly: true }),
]);

type Reading = [string, ProseMirrorNode];

async function readings(markdown: string): Promise<[Reading, Reading, Reading]> {
  const [headless, readOnly] = await headlessEngines;
  let pasted: ProseMirrorNode | undefined;
  await withMarksEditor(
    "",
    ({ view }) => {
      withHTMLElementGlobal(() => pastePlainText(view, markdown));
      pasted = view.state.doc;
    },
    { blockSchema }
  );
  if (pasted === undefined) throw new Error("the editor read no paste");
  return [
    ["the headless engine", headless.parseMarkdown(markdown)],
    ["the headless engine, readOnly", readOnly.parseMarkdown(markdown)],
    ["the live editor's parser (a text/plain paste)", pasted],
  ];
}

async function expectRow(row: Row, context: Context): Promise<void> {
  const [headless, readOnly, paste] = await readings(inContext(row, context));
  for (const [pipeline, doc] of [headless, readOnly, paste]) {
    expect(runsOf(doc), pipeline).toEqual([...context.runs, ...row.runs]);
  }
  for (const [pipeline, doc] of [readOnly, paste]) {
    expect(tree(doc), pipeline).toEqual(tree(headless[1]));
  }
}

for (const context of CONTEXTS) {
  for (const row of CHANGED_ROWS) {
    test(`changed, ${context.name}: ${JSON.stringify(row.markdown)}`, async () => {
      await expectRow(row, context);
    });
  }
  for (const row of CONTROL_ROWS) {
    test(`control, ${context.name}: ${JSON.stringify(row.markdown)}`, async () => {
      await expectRow(row, context);
    });
  }
}

interface RefusedShape {
  readonly markdown: string;
  readonly runs: readonly Run[];
}

const REFUSED_SHAPES = readFileSync(
  join(import.meta.dir, "../../envoy/internal/dispatch/pmdoc/testdata/refused-email-shapes.jsonl"),
  "utf8"
)
  .trim()
  .split("\n")
  .map((line): RefusedShape => JSON.parse(line));

const REFUSED_SHAPES_PASTED: Readonly<Record<string, readonly Run[]>> = {
  "- *}\n&www.q.r~~x@y.cohosts@example.com\n": [
    plain("*}"),
    HARD_BREAK,
    plain("&"),
    { text: "www.q.r~~", link: "http://www.q.r~~" },
    address("x@y.cohosts"),
    plain("@example.com"),
  ],
};

for (const shape of REFUSED_SHAPES) {
  test(`refused before, stored now: ${JSON.stringify(shape.markdown)}`, async () => {
    const [headless, readOnly, paste] = await readings(shape.markdown);
    for (const [pipeline, doc] of [headless, readOnly]) {
      expect(runsOf(doc), pipeline).toEqual([...shape.runs]);
    }
    const pasted = REFUSED_SHAPES_PASTED[shape.markdown] ?? shape.runs;
    expect(runsOf(paste[1]), paste[0]).toEqual([...pasted]);
    expect(tree(readOnly[1]), readOnly[0]).toEqual(tree(headless[1]));
  });
}

const NO_SUCH_LINK = [
  "# Grant act-as on agent-hosts@example-project.iam.gserviceaccount.com.",
  "",
  "xé-agent@example.com, serviceAccounts/agenthosts@example.com and x &#233;agent@example.com.",
  "See agent\\-hosts@example.com.",
  "*agent*&#45;hosts@example.com and a@b.co+c@d.co.",
  "",
  "agent-[hosts@example.com](mailto:hosts@example.com), agent-<hosts@example.com>,",
  "agent-[hosts@example.com][r] and https://example.com/a-b@c.",
  "",
  "- *agent-hosts@example.com* `a/b.c@example.com`",
  "  > x agent-hosts@example.com",
  "",
  ":::callout{}",
  "| a |",
  "| --- |",
  "| agent-hosts@example.com |",
  ":::",
  "",
  "[r]: mailto:hosts@example.com",
].join("\n");

interface TreeNode {
  type: string;
  url?: string;
  children?: TreeNode[];
}

function nodesOf(root: TreeNode): [TreeNode, TreeNode[] | undefined][] {
  const nodes: [TreeNode, TreeNode[] | undefined][] = [];
  const walk = (node: TreeNode): void => {
    nodes.push([node, node.children]);
    for (const child of node.children ?? []) walk(child);
  };
  walk(root);
  return nodes;
}

test("the transformer touches no node of a document that holds no such link", () => {
  const parser = unified()
    .use(remarkParse)
    .use(remarkGfm)
    .use(remarkContainerDirectives)
    .use(remarkInlineLinks);
  const parsed = parser.runSync(parser.parse(NO_SUCH_LINK), NO_SUCH_LINK) as TreeNode;
  const mailto = nodesOf(parsed).filter(([node]) => node.url?.startsWith("mailto:")).length;
  expect(mailto).toBe(13);
  const before = structuredClone(parsed);
  const nodes = nodesOf(parsed);

  unified().use(remarkWholeEmailLinks).runSync(parsed, NO_SUCH_LINK);

  expect(parsed).toEqual(before);
  const after = nodesOf(parsed);
  expect(after.length).toBe(nodes.length);
  nodes.forEach(([node, children], index) => {
    expect(after[index][0]).toBe(node);
    expect(after[index][1]).toBe(children);
  });
});

test("an address inline markup splits reads as the base reader reads it", () => {
  const markdown = "*agent*-hosts@example.com";
  const parser = unified().use(remarkParse).use(remarkGfm);
  const parsed = parser.runSync(parser.parse(markdown), markdown) as TreeNode;
  const links = nodesOf(parsed).filter(([node]) => node.url !== undefined);
  expect(links.map(([node]) => node.url)).toEqual(["mailto:-hosts@example.com"]);
  const base = structuredClone(parsed);

  unified().use(remarkWholeEmailLinks).runSync(parsed, markdown);

  expect(parsed).toEqual(base);
});

const ENGINE_READING_ROWS: readonly string[] = [
  "mail alice@example.com now",
  "(bob@example.org)",
  "a_a_a@b.c",
  "a_a_a@b.c_",
  "x@y and a@@b.c",
  "see https://example.com/a_b and www.example.org/x",
  "@start of a line",
  "end.@dot",
  "x;https://x.test/a_ b",
  "see http\\://x.test/a_ b",
  "x;https://a.test/*b* c",
  '"www.a.test/?u=https://b.test"',
  "Grant act-as on agent-hosts@example-project.iam.gserviceaccount.com.",
  "projects/example-project/serviceAccounts/agent-hosts@example-project.iam.gserviceaccount.com",
  "serviceAccounts/000000000000-compute@developer.gserviceaccount.com",
  "a/b.c@example.com",
  "a/b+c@example.com",
  "a/b_c@example.com",
  "serviceAccounts/agenthosts@example.com",
  "x agent&#45;hosts@example.com",
  "agent&#45;hosts@example.com",
  "projects/p/serviceAccounts/agent-hosts\\@example.com",
  "a.b+c_d%e-f@example.com",
  "agent&amp;hosts@example.com",
  "xé-agent@example.com",
  "xé&#45;hosts@example.com",
  "x $agent&#45;hosts@example.com",
  "x 'agent&#45;hosts@example.com'",
  "*agent*-hosts@example.com",
  "*agent*&#45;hosts@example.com",
  "x<br>projects/p/serviceAccounts/agent-hosts@example.com",
  '<span data-proof="comment" data-id="c1" data-by="user:x">a</span>gent&#45;hosts@example.com',
  "`SA:`agent&#45;hosts@example.com",
  "www\\.a'b@c.test",
  "a@b.co+c@d.co",
  "q/www.a.b~hosts@example.com",
  "x@y.co&#45;%hosts@example.com",
  "x@y.co&#45;*hosts@example.com",
  "%www.?hosts@example.com",
  "'_www.a.bhosts@example.com",
  "q/&#45;www.a.bhosts@example.com",
  "http://&#45;a.b@c.co",
  "alice@example.com/bob-smith@example.com",
  "alice@example.com'bob-smith@example.com",
  "alice@example.com%bob-smith@example.com",
  "mail a@b.co&c-d@e.co now",
  "dispatch://person/john.doe@example.com",
  "dispatch://issue/ACME-1/agent-hosts@example.com",
  "dispatch://person/a@b.co/x-y@example.com",
  "see dispatch://person/a@b.co then agent-hosts@example.com",
  "dispatch://x@y.co,agent-hosts@example.com",
];

type EmailSpan = [text: string, href: string];

const TYPED_READINGS: Readonly<Record<string, readonly EmailSpan[]>> = {
  "*agent*&#45;hosts@example.com": [["-hosts@example.com", "mailto:-hosts@example.com"]],
  '<span data-proof="comment" data-id="c1" data-by="user:x">a</span>gent&#45;hosts@example.com': [
    ["agent-hosts@example.com", "mailto:agent-hosts@example.com"],
  ],
  "www\\.a'b@c.test": [],
  "x@y.co&#45;%hosts@example.com": [],
  "x@y.co&#45;*hosts@example.com": [],
  "'_www.a.bhosts@example.com": [],
  "q/&#45;www.a.bhosts@example.com": [],
  "http://&#45;a.b@c.co": [],
};

function emailSpans(textblock: ProseMirrorNode): EmailSpan[] {
  const spans: EmailSpan[] = [];
  let joins = false;
  textblock.forEach((child) => {
    const href = child.marks.find((mark) => mark.type.name === "link")?.attrs.href;
    const email = child.isText && typeof href === "string" && href.startsWith("mailto:");
    const last = spans.at(-1);
    if (email && joins && last !== undefined && last[1] === href) last[0] += child.text ?? "";
    else if (email) spans.push([child.text ?? "", href]);
    joins = email;
  });
  return spans;
}

for (const markdown of ENGINE_READING_ROWS) {
  test(`emailLinksInText of the decoded text of ${JSON.stringify(markdown)} links what the engine's reading links`, async () => {
    const [headless] = await headlessEngines;
    const block = headless.parseMarkdown(markdown).firstChild;
    if (block === null || !block.isTextblock) throw new Error(`${markdown} reads as no textblock`);
    const runs = textRunsOf(block).map((run) => ({ ...run, link: null }));
    const text = runs.map((run) => run.text).join("");
    const got = emailLinksInText(runs).map(
      (link): EmailSpan => [text.slice(link.from, link.to), link.href]
    );
    expect(got).toEqual([...(TYPED_READINGS[markdown] ?? emailSpans(block))]);
  });
}

const TYPED_TEXTBLOCK_ROWS: readonly {
  readonly name: string;
  readonly runs: readonly TextRun[];
  readonly links: readonly [text: string, href: string, whole: boolean][];
}[] = [
  {
    name: "review shape 11",
    runs: [
      { text: "| ***$www.a.b@e.co_:x<b>[**hosts^x@y.co@e.co-c@d.co ", marks: [], link: null },
      { text: "y", marks: ["inlineCode"], link: null },
      { text: " |", marks: [], link: null },
    ],
    links: [
      ["www.a.b@e.co", "mailto:www.a.b@e.co", false],
      ["e.co-c@d.co", "mailto:e.co-c@d.co", true],
    ],
  },
  {
    name: "review shape 477",
    runs: [
      { text: "<b>a#&@b)", marks: [], link: null },
      { text: "&#x2D;\\.-@b..", marks: ["strong"], link: null },
      { text: "[\\.@e.co_/www.q.r](http://l.k)", marks: [], link: null },
    ],
    links: [[".@e.co", "mailto:.@e.co", true]],
  },
  {
    name: "review shape 566",
    runs: [
      { text: "  - q'", marks: [], link: null },
      { text: "s", marks: ["strike_through"], link: null },
      { text: "&period;@e.c_o&#64;e.co__e_+www.a.b@e.co_,c@d.co_", marks: [], link: null },
    ],
    links: [["c@d.co", "mailto:c@d.co", true]],
  },
  {
    name: "review shape 769",
    runs: [
      { text: "&lowbar;&lowbar;!@a.b.c.test/x", marks: [], link: null },
      { text: "x", marks: ["inlineCode"], link: null },
      { text: " ", marks: [], link: null },
      { text: "x@y.co", marks: [], link: "mailto:x@y.co" },
      { text: "\\-&amp;@www.e.co/x_a@b.co+^http://`@e.co and y@z.co_", marks: [], link: null },
    ],
    links: [["y@z.co", "mailto:y@z.co", true]],
  },
  {
    name: "review shape 825",
    runs: [
      { text: "x", marks: ["inlineCode"], link: null },
      { text: " -%", marks: [], link: null },
      { text: "@e.co-&#45;c@d.co_<", marks: ["emphasis"], link: null },
      { text: "x@y.co", marks: ["emphasis"], link: "mailto:x@y.co" },
      { text: ">b^", marks: ["emphasis"], link: null },
      { text: "$@www.e.co~_mailto:.#@e.co:x", marks: [], link: null },
    ],
    links: [["c@d.co", "mailto:c@d.co", true]],
  },
  {
    name: "review shape 195, a space typed after it",
    runs: [
      { text: "| * Z^&#45;@e.c_o&amp;", marks: [], link: null },
      { text: "c@d.co", marks: [], link: "mailto:c@d.co" },
      { text: " ", marks: [], link: null },
      { text: "y", marks: ["inlineCode"], link: null },
      { text: "[&lowbar;9@b@d.co](http://l.k) ", marks: [], link: null },
    ],
    links: [["b@d.co", "mailto:b@d.co", true]],
  },
  {
    name: "review shape 982, a space typed after it",
    runs: [{ text: "x@y.co/&#x2D;http://a.b/!$@e.c_o-?@ex-ample.co.uk ", marks: [], link: null }],
    links: [["x@y.co", "mailto:x@y.co", true]],
  },
  {
    name: "an escape the writer writes ends the domain",
    runs: [{ text: "mail a@b.co_ now", marks: [], link: null }],
    links: [],
  },
  {
    name: "a web address keeps every spelling from reading back",
    runs: [{ text: "mail a@b.co_ or www.example.com now", marks: [], link: null }],
    links: [["a@b.co", "mailto:a@b.co", true]],
  },
  {
    name: "review shape 536, a flanking spelling",
    runs: [
      { text: "  - ?éwww.&amp;@e.co'c@d.co", marks: [], link: null },
      { text: "x", marks: ["inlineCode"], link: null },
      { text: " ", marks: [], link: null },
      { text: "c", marks: ["inlineCode"], link: null },
      { text: "\\", marks: [], link: null },
      { text: "&#45;", marks: ["emphasis"], link: null },
      { text: 'http://\\-@e.co_%</b>"^http://&amp;@a.b**', marks: [], link: null },
    ],
    links: [],
  },
  {
    name: "review shape 577, a flanking spelling",
    runs: [
      { text: "<", marks: ["emphasis"], link: null },
      { text: "x@y.co", marks: ["emphasis"], link: "mailto:x@y.co" },
      { text: ">", marks: ["emphasis"], link: null },
      { text: "%.@e.co--", marks: [], link: null },
      { text: "x", marks: ["emphasis", "inlineCode"], link: null },
      { text: " \\", marks: ["emphasis"], link: null },
      {
        text: "q**b**&#45;9&@example.com and y@z.co_<br>\\*q/&#45;@ex-ample.co.uk<br>_",
        marks: [],
        link: null,
      },
    ],
    links: [],
  },
  {
    name: "review shape 788, a flanking spelling with escaped tildes as references",
    runs: [
      { text: "| ", marks: [], link: null },
      { text: ",x &period;@e.c_o`", marks: ["emphasis"], link: null },
      { text: "a/)&amp;&period;/@a_b.c y_~", marks: [], link: null },
      { text: "s", marks: ["strike_through"], link: null },
      { text: "~!/é@a.b and y@z.co_ |", marks: [], link: null },
    ],
    links: [],
  },
  {
    name: "review shape 780 pasted, a link's destination and email links written as their address",
    runs: [
      { text: "_", marks: [], link: null },
      {
        text: "www._www..\\-&#45;@x_y.com/bob-smith@example.com`x`",
        marks: [],
        link: "http://www._www..\\-&#45;@x_y.com/bob-smith@example.com`x`",
      },
      { text: " ~", marks: [], link: null },
      { text: "e", marks: ["emphasis"], link: null },
      { text: "~", marks: [], link: null },
      { text: "9@example.com", marks: [], link: "mailto:9@example.com" },
      { text: ".%c@d.co}x a/x@", marks: [], link: null },
      { text: "y.coa_@e.co", marks: [], link: "mailto:y.coa_@e.co" },
      { text: ")", marks: [], link: null },
    ],
    links: [],
  },
  {
    name: "review shape 825 pasted, marks opened by reach",
    runs: [
      { text: "x", marks: [], link: null },
      { text: OBJECT_REPLACEMENT, node: "hardBreak", marks: [], link: null },
      { text: "x", marks: ["inlineCode"], link: null },
      { text: " -%", marks: [], link: null },
      { text: "@e.co--c@d.co_", marks: ["emphasis"], link: null },
      { text: "x@y.co", marks: ["emphasis"], link: "mailto:x@y.co" },
      { text: "b", marks: ["emphasis", "strong"], link: null },
      { text: "^", marks: ["emphasis"], link: null },
      { text: "$@", marks: [], link: null },
      {
        text: "www.e.co~_mailto:.#@e.co:x",
        marks: [],
        link: "http://www.e.co~_mailto:.#@e.co:x",
      },
    ],
    links: [],
  },
  {
    name: "review shape 1981, an email link written as its address stays a node of its own",
    runs: [
      { text: "  - a.b???.b.c@e.co_&#45;", marks: [], link: null },
      { text: "c@d.co_www", marks: [], link: "mailto:c@d.co_www" },
      { text: ".;9x@", marks: [], link: null },
      { text: "y.co9@e.co", marks: [], link: "mailto:y.co9@e.co" },
      { text: "_]**\\_#\\", marks: [], link: null },
      { text: "-@example.com", marks: [], link: "mailto:-@example.com" },
      { text: "%c@d.co**", marks: [], link: null },
    ],
    links: [["c@d.co", "mailto:c@d.co", false]],
  },
  {
    name: "review shape 2572, an email link written as its address stays a node of its own",
    runs: [
      { text: "<br>&amp;%}@", marks: [], link: null },
      { text: "e.co-c@d.co", marks: [], link: "mailto:e.co-c@d.co" },
      { text: "{a@b.co+)^@a.b.c.test/b-c@d.co_&#64;%@b,", marks: [], link: null },
      { text: "c@d.co", marks: [], link: "mailto:c@d.co" },
      { text: "_", marks: [], link: null },
    ],
    links: [["a@b.co", "mailto:a@b.co", false]],
  },
  {
    name: "review shape 2856, an email link written as its address stays a node of its own",
    runs: [
      { text: "x", marks: ["inlineCode"], link: null },
      { text: " q/?.@e.co**x ", marks: [], link: null },
      { text: "x@y.co.x", marks: [], link: "mailto:x@y.co.x" },
      { text: "@", marks: [], link: null },
      { text: "y.co@e.co", marks: [], link: "mailto:y.co@e.co" },
      { text: "/b-c@d.co<br>&#45;", marks: [], link: null },
      { text: "a@e.c_o", marks: [], link: "mailto:a@e.c_o" },
      { text: "_", marks: [], link: null },
    ],
    links: [["c@d.co", "mailto:c@d.co", false]],
  },
  {
    name: "review shape 3958, links read side by side with one target are one link",
    runs: [
      { text: '"&#64;', marks: [], link: null },
      { text: "s", marks: ["strike_through"], link: null },
      { text: "a=!@a_b.c`", marks: [], link: null },
      { text: "http://a.b/^9é@www.e.co y", marks: ["emphasis"], link: null },
      { text: "**", marks: [], link: null },
      { text: "x@y.co", marks: [], link: "mailto:x@y.co" },
      { text: "x@y.co/www.a.b~@www.e.co~", marks: ["emphasis"], link: null },
      { text: "*", marks: [], link: null },
    ],
    links: [],
  },
  {
    name: "review shape 132, a `<` a later node closes into an autolink is escaped",
    runs: [
      { text: "<", marks: ["emphasis"], link: null },
      { text: "x@y.co", marks: ["emphasis"], link: "mailto:x@y.co" },
      { text: ">[", marks: ["emphasis"], link: null },
      { text: "x@y.co", marks: ["emphasis"], link: "mailto:x@y.co" },
      { text: "](mailto:", marks: ["emphasis"], link: null },
      { text: "x@y.co", marks: ["emphasis"], link: "mailto:x@y.co" },
      { text: ")$@a.b.c.test]", marks: ["emphasis"], link: null },
      { text: "&#x2D;", marks: [], link: null },
      { text: "e", marks: ["emphasis"], link: null },
      { text: "&@example.com.,", marks: [], link: null },
      { text: "c@d.co_e_x", marks: [], link: "mailto:c@d.co_e_x" },
      { text: "@", marks: [], link: null },
      { text: "y.co.www.a.b@e.c_o", marks: [], link: "mailto:y.co.www.a.b@e.c_o" },
      { text: "%c@d.co", marks: [], link: null },
    ],
    links: [],
  },
  {
    name: "review shape 555 pasted, a web link written as its bare text",
    runs: [
      { text: "x", marks: ["inlineCode"], link: null },
      { text: " ", marks: [], link: null },
      { text: "http://a.b", marks: [], link: "http://a.b" },
      { text: "-b.c@e.co", marks: [], link: null },
    ],
    links: [],
  },
  {
    name: "a link the reader makes beside a written link with the same target",
    runs: [
      { text: "Write to a@b.com", marks: [], link: null },
      { text: "!", marks: [], link: "mailto:a@b.com" },
      { text: " or www.example.com now", marks: [], link: null },
    ],
    links: [],
  },
  {
    name: "the same text with no link",
    runs: [{ text: "Write to a@b.com! or www.example.com now", marks: [], link: null }],
    links: [["a@b.com", "mailto:a@b.com", true]],
  },
];

for (const { name, runs, links } of TYPED_TEXTBLOCK_ROWS) {
  test(`emailLinksInText of the typed textblock of ${name} links what Go's EmailLinksInText links`, () => {
    const text = runs.map((run) => run.text).join("");
    expect(
      emailLinksInText(runs).map((link) => [text.slice(link.from, link.to), link.href, link.whole])
    ).toEqual([...links]);
  });
}
