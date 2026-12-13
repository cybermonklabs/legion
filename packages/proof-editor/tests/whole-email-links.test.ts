/**
 * The engine links an email address whole, or not at all (INFRA-4224, R4): `remarkWholeEmailLinks`
 * (`src/whole-email-links.ts`), installed in both of the engine's pipelines.
 *
 * An email link that a reader made from a bare address is read with the run of characters RFC
 * 5322 allows in a local part (its `atext` and `.`) in the decoded text just before it, which a
 * character outside that set ends, and which goes on through the text of a link a reader made
 * from bare text, unless that link would read on into the character after it were it written
 * bare, or stands next to an email link the writer wrote, or its text starts `_www.`. At any
 * other node the run ends too; when that node's text ends in a character of the set, markup or
 * that link splits the address, and the link stays as remark-gfm made it. When every
 * character of the run is one GFM links in a local part (`[-.+_A-Za-z0-9]`), the link takes the
 * run, unless the run reaches into a reader's link, when both stand; when one is not, the link
 * goes, and its text joins the text around it, unless a web address GFM links in the joined text
 * would then reach into the address, when the link stays. With no run the link stands, and a
 * link the writer wrote is never changed. Go's reader applies the same rule (`wholeEmailLinks` in
 * `packages/envoy/internal/dispatch/pmdoc/autolink_transform.go`), and these are the rows its
 * tests hold it to; the last are the shapes a write was refused for before (Go's
 * `TestLinkifyStoresEveryRefusedShape`), which both read from one file.
 *
 * Each row is read in a paragraph, at a line's start after a hard break, in a list item, in a
 * typed block and in a list item there, in a quote and in a table cell. Each is read through the
 * headless engine, without `readOnly` and with it, and through the live editor's shared parser,
 * which a text/plain paste reaches (`tests/paste.ts`). Each reads the same tree in all three, and
 * each row asserts its runs in each, so a failure names the pipeline that reads it wrong. A row the
 * rule changes names beside it what the engine read before the rule; a control row read the same
 * before the rule as after it.
 */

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

/** One inline run: its text, and the `href` of the link over it, or null. */
interface Run {
  readonly text: string;
  readonly link: string | null;
}

function plain(text: string): Run {
  return { text, link: null };
}

/** A run under the link to the address it holds, which is the whole address the reader sees. */
function address(text: string): Run {
  return { text, link: `mailto:${text}` };
}

/**
 * Every inline node of `doc`, in document order, as its text and the link over it; a node that is
 * no text, as a hard break or inline HTML, as its type's name in brackets.
 */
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

/** `doc` as JSON without the block ids each parse mints afresh, and with a table cell of a column
 *  aligned nowhere as a Markdown load stores it: `"none"`, which the live editor's reader stores
 *  where the headless engine's stores `null` (`withNullAlignmentsAsNone`,
 *  src/table-cell-alignment.ts). */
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
  /** The link reference definition the row's link names, written after the row's block. */
  readonly definition?: string;
}

/** The rows whose reading the rule changes. */
const CHANGED_ROWS: readonly Row[] = [
  {
    // Before: `projects/example-project/serviceAccounts/agent-` and a link to
    // `hosts@example-project.iam.gserviceaccount.com`, which names another account.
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
    // Before: a link to `compute@developer.gserviceaccount.com`.
    markdown: "serviceAccounts/000000000000-compute@developer.gserviceaccount.com",
    runs: [plain("serviceAccounts/000000000000-compute@developer.gserviceaccount.com")],
  },
  {
    // Before, for each of the three: a link to `c@example.com`.
    markdown: "a/b.c@example.com",
    runs: [plain("a/b.c@example.com")],
  },
  { markdown: "a/b+c@example.com", runs: [plain("a/b+c@example.com")] },
  { markdown: "a/b_c@example.com", runs: [plain("a/b_c@example.com")] },
  {
    // Before: links to `c@example.com` and `f@example.com`. Each link that goes joins the text
    // before it and the text after it, so the paragraph is one text again.
    markdown: "a/b.c@example.com, d/e.f@example.com.",
    runs: [plain("a/b.c@example.com, d/e.f@example.com.")],
  },
  {
    // Before: a link to `hosts@example.com`; the transform reads the escape's decoded `@`.
    markdown: "projects/p/serviceAccounts/agent-hosts\\@example.com",
    runs: [plain("projects/p/serviceAccounts/agent-hosts@example.com")],
  },
  {
    // Before: a link to `e-f@example.com`, which the tokenizer starts right after the `%`.
    markdown: "a.b+c_d%e-f@example.com",
    runs: [plain("a.b+c_d%e-f@example.com")],
  },
  {
    // Before: `agent&` and a link to `hosts@example.com`, which the tokenizer starts right after
    // a character reference's `;`; the run holds the decoded `&`.
    markdown: "agent&amp;hosts@example.com",
    runs: [plain("agent&hosts@example.com")],
  },
  {
    // Before, for each of these: the text through the reference, and a link to
    // `hosts@example.com`. Each symbol is a character RFC 5322 allows in a local part and GFM
    // does not link, so the run holds it.
    markdown: "x $agent&#45;hosts@example.com",
    runs: [plain("x $agent-hosts@example.com")],
  },
  { markdown: "x 'agent&#45;hosts@example.com'", runs: [plain("x 'agent-hosts@example.com'")] },
  { markdown: "x =agent&#45;hosts@example.com", runs: [plain("x =agent-hosts@example.com")] },
  { markdown: "x #agent&#45;hosts@example.com", runs: [plain("x #agent-hosts@example.com")] },
  { markdown: "x ?agent&#45;hosts@example.com", runs: [plain("x ?agent-hosts@example.com")] },
  { markdown: "x ^agent&#45;hosts@example.com", runs: [plain("x ^agent-hosts@example.com")] },
  {
    // Before: `agent-` and a link to `hosts@example.com`; the run is all GFM's, so the link
    // takes it.
    markdown: "agent&#45;hosts@example.com",
    runs: [address("agent-hosts@example.com")],
  },
  {
    // Before: `x agent-` and a link to `hosts@example.com`.
    markdown: "x agent&#45;hosts@example.com",
    runs: [plain("x "), address("agent-hosts@example.com")],
  },
  {
    // Before: `xé-` and a link to `hosts@example.com`. `é` ends the run, so the run is `-`,
    // which is what the engine reads for `xé-hosts@example.com`.
    markdown: "xé&#45;hosts@example.com",
    runs: [plain("xé"), address("-hosts@example.com")],
  },
  {
    // Before: `x`, the tag, the path through `agent-` and a link to `hosts@example.com`. The
    // tag's text ends in `>`, which ends the run, so the run is the path's text, `/` and all.
    markdown: "x<br>projects/p/serviceAccounts/agent-hosts@example.com",
    runs: [
      plain("x"),
      plain("[html]"),
      plain("projects/p/serviceAccounts/agent-hosts@example.com"),
    ],
  },
  {
    // Before: the code, `agent-` and a link to `hosts@example.com`. The code's text ends in `:`,
    // so the run is `agent-`, and the link takes it.
    markdown: "`SA:`agent&#45;hosts@example.com",
    runs: [plain("SA:"), address("agent-hosts@example.com")],
  },
  {
    // Before: the comment's `a`, `gent-` and a link to `hosts@example.com`. The span's closing
    // tag ends in `>`, so the run is `gent-`, as Go reads it too.
    markdown:
      '<span data-proof="comment" data-id="c1" data-by="user:x">a</span>gent&#45;hosts@example.com',
    runs: [plain("a"), address("gent-hosts@example.com")],
  },
  {
    // Before: `alice@example.com`, `/bob-` and a link to `smith@example.com`. A `/` does not
    // continue an email's domain, so the run reaches through `alice@example.com`'s link to its
    // `@` and holds the `/`: the later link goes.
    markdown: "alice@example.com/bob-smith@example.com",
    runs: [address("alice@example.com"), plain("/bob-smith@example.com")],
  },
  {
    // Before: `mail `, `a@b.co`, `&` and a link to `c-d@e.co`.
    markdown: "mail a@b.co&c-d@e.co now",
    runs: [plain("mail "), address("a@b.co"), plain("&c-d@e.co now")],
  },
];

/** The rows the rule leaves alone: each read this way before it too. */
const CONTROL_ROWS: readonly Row[] = [
  {
    // R4's example: the address alone is linked whole.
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
    // No reader links an address right after a `/`, and no `-`, `.`, `+` or `_` stands in it.
    markdown: "serviceAccounts/agenthosts@example.com",
    runs: [plain("serviceAccounts/agenthosts@example.com")],
  },
  {
    // No run stands before the link: `é` ends the walk.
    markdown: "xé-agent@example.com",
    runs: [plain("xé"), address("-agent@example.com")],
  },
  {
    // The run is GFM's characters and reaches into the email link remark-gfm made before it,
    // which a `+` does not continue: one link never takes another's text, so both stand.
    markdown: "a@b.co+c@d.co",
    runs: [address("a@b.co"), address("+c@d.co")],
  },
  {
    // A link a reader made that, written bare, would read on into the text after it ends the
    // run as markup does, whatever the run holds: a web link, which runs on through the `'`, `~`
    // or `?` after it, and an email link before a `-`, which continues its domain.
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
    // The run holds a character GFM does not link, and once the link went, a web address GFM
    // links would reach into the address (`q/-www.a.bhosts@example.com`, `'_www.a.b…`,
    // `http://-a.b@c.co`): the link remark-gfm made stands.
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
    // Inline markup splits the address: the text before the run's text ends in a character of
    // the run, so the run is not one run, and remark-gfm's link stands.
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
    // A link the writer wrote is never changed: an explicit link, ...
    markdown: "[agent-hosts@example.com](mailto:agent-hosts@example.com)",
    runs: [address("agent-hosts@example.com")],
  },
  {
    // ... as a rendering stored before the rule writes the early link it read, ...
    markdown:
      "agent-[hosts@example-project.iam.gserviceaccount.com](mailto:hosts@example-project.iam.gserviceaccount.com)",
    runs: [plain("agent-"), address("hosts@example-project.iam.gserviceaccount.com")],
  },
  {
    // ... one whose text starts with the `[` its source starts with, ...
    markdown: "agent-[\\[hosts@example.com](mailto:[hosts@example.com)",
    runs: [plain("agent-"), address("[hosts@example.com")],
  },
  // ... an angle-bracket autolink, ...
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
    // ... and a reference-style link, which remark-inline-links makes with no position, as the
    // transform makes its own, while the label's text keeps its own; the live editor's
    // commonmark preset runs remark-inline-links before the rule.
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
    // An address inside a bare `dispatch://` address holds no link
    // (`remarkKeepAddressesWhole`), which leaves the texts beside it unmerged; the rule reads
    // the run across them, as Go does.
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
    // An address after the `dispatch://` address's end is linked whole.
    markdown: "see dispatch://person/a@b.co then agent-hosts@example.com",
    runs: [plain("see dispatch://person/a@b.co then "), address("agent-hosts@example.com")],
  },
  {
    // No email link starts inside the `dispatch://` address.
    markdown: "dispatch://x@y.co,agent-hosts@example.com",
    runs: [plain("dispatch://x@y.co,agent-hosts@example.com")],
  },
];

/** A hard break, an inline node with no text. */
const HARD_BREAK = plain("[hardbreak]");

/**
 * A block a row is read in: its markdown around the row's, and the runs it reads before the
 * row's.
 */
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

/** `row`'s markdown in `context`, its definition after the block. */
function inContext(row: Row, context: Context): string {
  const block = context.block(row.markdown);
  return row.definition === undefined ? block : `${block}\n\n${row.definition}`;
}

/** The headless engine, without `readOnly` and with it; each parse reads its own markdown. */
const headlessEngines = Promise.all([
  createHeadlessProof({ blockSchema }),
  createHeadlessProof({ blockSchema, readOnly: true }),
]);

/** A pipeline's name and its reading. */
type Reading = [string, ProseMirrorNode];

/** The three readings of `markdown`: the headless engine's, read-only and not, and the paste's. */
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

/** Asserts `row`'s runs in `context` in each pipeline, then that the three read the same tree. */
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

/**
 * A shape of Go's `testdata/refused-email-shapes.jsonl`, with the runs Go reads: 55 a write was
 * refused for before the rule's last change, where the run reaches into a link a reader made or a
 * dropped link leaves a web address, and 11 every build stores; 5 more where a dropped link leaves
 * a web address inside the local part or opening with a scheme; and four whose earlier link the
 * renderer cannot write bare, which the run rule refuses without its second exception. Go's
 * `TestLinkifyStoresEveryRefusedShape` holds Go to the same file. Each is read whole, in the block
 * it is written in, in all three pipelines.
 */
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

/**
 * What the paste reads of a shape where it reads a tree of its own for a reason that is no part of
 * this rule: it keeps a line's ending as a hard break. Its links are the engine's still.
 */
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

/**
 * A document holding email links of every kind, none of them one the rule changes: the
 * tokenizer's whole addresses, one whose run starts after a letter outside ASCII and one right
 * after a character reference that ends in no character of a run, the transform's whole address
 * (an escape stops the tokenizer), one whose run markup splits and one whose run of GFM's
 * characters reaches into the email link before it, a path with no link, the writer's own links,
 * and a URL.
 */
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

/** As much of an mdast node as these checks read. */
interface TreeNode {
  type: string;
  url?: string;
  children?: TreeNode[];
}

/** Every node of `root`, each with the children array it holds. */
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
  // The tokenizer's links, the transform's and the writer's are each there to be left alone.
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

/**
 * An address the writer splits with inline markup holds no one run, so it keeps the base's
 * reading (R1): the rule leaves the tree remark-gfm reads of `*agent*-hosts@example.com`, its link
 * to `-hosts@example.com` included, as it is, as Go's rule leaves the base reader's.
 */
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

/**
 * The browser editor reads a typed or edited textblock by the same rule without markdown
 * (`emailLinksInText`, which `src/typed-email-links.ts` reads, and Go's `EmailLinksInText` in
 * `packages/envoy/internal/dispatch/pmdoc/autolink_transform.go`): for each row of Go's
 * `TestLinkifyReadsWhatTheEngineReads` table, `emailLinksInText` of the row's decoded text runs -
 * the engine's reading of the row with its links taken off, each other mark kept - links what the
 * engine's reading of the row links. A room holds decoded text, which the renderer spells in its
 * own way, and the rule reads that rendering: where the row's own spelling, a character reference
 * or an escape, or an anchor no rendering writes, is what the reading of the row turns on, the
 * row's text read as the renderer writes it links otherwise, and `TYPED_READINGS` names what it
 * links, the values of Go's `typedReadings`.
 */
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

/** An email link over a textblock's decoded text: the text it covers and its target. */
type EmailSpan = [text: string, href: string];

/** Go's `typedReadings`: the rows whose decoded text, as the renderer writes it, the rule reads
 *  otherwise than the row's own spelling, with the email links that reading makes. */
const TYPED_READINGS: Readonly<Record<string, readonly EmailSpan[]>> = {
  // The reference's `;` started the tokenizer's link after the `-`; typed, the `-` is the run's.
  "*agent*&#45;hosts@example.com": [["-hosts@example.com", "mailto:-hosts@example.com"]],
  // The anchor's span split the address in the source; no rendering writes the anchor, so the
  // address read is whole, across the anchored `a`.
  '<span data-proof="comment" data-id="c1" data-by="user:x">a</span>gent&#45;hosts@example.com': [
    ["agent-hosts@example.com", "mailto:agent-hosts@example.com"],
  ],
  // Typed, `www.a'b@c.test` is one web address, which reaches into the address: no email link.
  "www\\.a'b@c.test": [],
  // The reference ended the first address for the tokenizer; typed, the run holds the `-%` or
  // `-*` and the first address's domain, and nothing is linked.
  "x@y.co&#45;%hosts@example.com": [],
  "x@y.co&#45;*hosts@example.com": [],
  // Typed, a web address starts at the `www.` (or the scheme) and reaches into the address, and
  // the email link stays out: the first exception keeps the web reading.
  "'_www.a.bhosts@example.com": [],
  "q/&#45;www.a.bhosts@example.com": [],
  "http://&#45;a.b@c.co": [],
};

/** Each `mailto:` link of `textblock`, as the text it covers and its target, in order. */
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
    // The decoded text: the reading's runs with their links taken off, each other mark kept.
    const runs = textRunsOf(block).map((run) => ({ ...run, link: null }));
    const text = runs.map((run) => run.text).join("");
    const got = emailLinksInText(runs).map(
      (link): EmailSpan => [text.slice(link.from, link.to), link.href]
    );
    expect(got).toEqual([...(TYPED_READINGS[markdown] ?? emailSpans(block))]);
  });
}

/**
 * Textblocks a person typed key by key, as the room held them, which no markdown reading reaches:
 * each as its runs, their marks and their links, with the email links `emailLinksInText` reads in
 * them, which Go's `EmailLinksInText` reads too (the same rows in Go's
 * `TestLinkifyReadsWhatTheEngineReads`), each as its text, its target and whether it is whole. The
 * first are the deep review's shapes the probe's typed run at the head left plain where Go links an
 * address whole: shapes 11, 477, 566, 769 and 825 as the room held them once typed, and 195 and
 * 982 as it held them when the space after the address was typed, where the read-back of the
 * address's run differs from its text past the address (`&#32;`, the reference the writer writes
 * for that space, reads as those five characters inside a URL's path). Then two that show the
 * writer's spellings: an escape it writes ends an address's domain (`a@b.co\_`), and it escapes
 * the `@` too where that spelling reads back, but not where a web address the room holds unlinked
 * keeps every spelling from reading back, since it then keeps its first writing. Last, review
 * shapes whose run reads back only in one of the writer's later spellings, which links nothing the
 * room does not: a letter beside a delimiter run written as its numeric reference (flanking), an
 * escaped `~` as `&#126;`, a link's destination with a reference's `&` as `&amp;` and an email link
 * as its address, and marks opened in the order the texts after carry them (byReach). Then the
 * writer's nodes: an email link written as its address is still a node of its own, escaped as its
 * own text; links read side by side with one target are one link; a `<` a later node's
 * markdown closes into an autolink is escaped in a second writing; and a web link whose text is
 * its href is written as that bare text.
 */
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
    // The reader's email link on `a@b.com` and the writer's link `!` beside it, with the same
    // target, read back as one link over `a@b.com!`, which holds text the block holds linked: no
    // link (the editor's row 20). With the `!` read alone, the address is linked whole.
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
