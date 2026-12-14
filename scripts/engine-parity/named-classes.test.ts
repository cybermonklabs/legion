// The named classes of kind (c) compare.ts finds on a caller's two answers, each beside the near
// cases that must not get it: a built tree the base refuses as past the document bound and the
// candidate writes within it; a display the base read a block at a time where the candidate draws
// the whole text literal; a delimiter run beside U+FEFF the candidate reads as a mark and the base
// as text; a fence whose info string holds a character reference, code at the candidate and text
// at the base; a CR line ending the base keeps where the candidate reads its LF form, in each
// position, with the census of those positions; and a lone CR main's code reader and measure do
// not take for a line ending, with its census.
//
//   bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline scripts/engine-parity/named-classes.test.ts
import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { JSONMark, JSONNode } from "./engine.ts";
import { STORE_LIMIT } from "./rendering-limit.ts";

const root = resolve(import.meta.dir, "../..");
const scratch = temporaryDirectory("parity-named-classes");
const source = "probe:required";

const FITTING_WRITE =
  "refusal ErrRenderTooLarge became none: the candidate's writing fits the document bound";
const LITERAL_DISPLAY =
  "display: the whole text drawn literal where the base read its blocks alone";
const FEFF_FLANKING =
  "mark: a delimiter run beside U+FEFF the candidate reads as flanking and the base as text";
const REFERENCE_FENCE =
  "node: a fence whose info string holds a character reference, code at the candidate and text at the base";

interface Row {
  id: string;
  input: Record<string, unknown>;
  reference: Record<string, unknown>;
  candidate: Record<string, unknown>;
  /** The base engine's answers (compare.ts --browser), where the rows give them. */
  browser?: Record<string, unknown>;
}

/** compare.ts at `stage` over `rows`: each difference's kind and class by `<id> <field>`, and the
 *  lines of the counts-only report of the same dumps. */
function compare(stage: 1 | 2, name: string, rows: Row[]) {
  const path = (file: string) => join(scratch, `${name}-${file}.jsonl`);
  const withBrowser = rows.every((row) => row.browser);
  const sides: ("input" | "reference" | "candidate" | "browser")[] = [
    "input",
    "reference",
    "candidate",
  ];
  if (withBrowser) sides.push("browser");
  for (const side of sides) {
    writeFileSync(
      path(side),
      rows.map((row) => `${JSON.stringify({ id: row.id, source, ...row[side] })}\n`).join("")
    );
  }
  const browser = withBrowser ? ["--browser", path("browser")] : [];
  const run = (options: string[]) => {
    const answer = Bun.spawnSync(
      [
        "bun",
        join(import.meta.dir, "compare.ts"),
        "--stage",
        String(stage),
        "--root",
        root,
        "--inputs",
        path("input"),
        "--reference",
        path("reference"),
        "--candidate",
        path("candidate"),
        ...browser,
        ...options,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    expect(answer.stderr.toString()).toBe("");
    expect(answer.exitCode).toBe(0);
    return answer.stdout.toString();
  };
  run(["--report", path("report")]);
  const differences = new Map<string, [string, string]>();
  for (const line of readFileSync(path("report"), "utf8").split("\n")) {
    if (line.trim() === "") continue;
    const row = JSON.parse(line) as { id: string; field: string; kind: string; class: string };
    differences.set(`${row.id} ${row.field}`, [row.kind, row.class]);
  }
  return { differences, counts: run(["--counts-only"]).split("\n") };
}

describe("a built tree the base refuses as past the document bound", () => {
  const tree: JSONNode = {
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [{ type: "text", text: "a", marks: [{ type: "inlineCode" }] }],
      },
    ],
  };
  const writing = (markdown: string, builtTree: unknown) => ({
    write: { markdown, facts: { built_tree: builtTree }, read_back: { tree }, rewrites_same: true },
  });
  const refused = (sentinel: string) => ({
    refusal: { classes: [sentinel], message: `${sentinel} at the base` },
  });
  const written = { value: true };
  const rows: Row[] = [
    {
      id: "fits",
      input: { tree },
      reference: writing("`a`\n", refused("ErrRenderTooLarge")),
      candidate: writing("`a`\n", written),
    },
    // A base refusal of another kind.
    {
      id: "schema",
      input: { tree },
      reference: writing("`a`\n", refused("ErrSchema")),
      candidate: writing("`a`\n", written),
    },
    // The candidate writes too, but past the document bound.
    {
      id: "past-the-bound",
      input: { tree },
      reference: writing("`a`\n", refused("ErrRenderTooLarge")),
      candidate: writing("a".repeat(STORE_LIMIT + 1), written),
    },
  ];

  test("is the class where the candidate's writing fits the bound, and no other refusal is", () => {
    for (const stage of [1, 2] as const) {
      const { differences, counts } = compare(stage, `write-${stage}`, rows);
      expect(differences.get("fits write:built_tree")).toEqual(["c", FITTING_WRITE]);
      expect(differences.get("schema write:built_tree")).toEqual([
        "c",
        "the base refuses (ErrSchema)",
      ]);
      expect(differences.get("past-the-bound write:built_tree")).toEqual([
        "c",
        "the base refuses (ErrRenderTooLarge)",
      ]);
      expect(counts).toContain(
        `${source}\twrite:built_tree\tc\trefusal ErrRenderTooLarge→none, writing within the document bound\t1`
      );
      expect(counts).toContain(`${source}\twrite:built_tree\tc\trefusal ErrSchema→none\t1`);
      expect(counts).toContain(`${source}\twrite:built_tree\tc\trefusal ErrRenderTooLarge→none\t1`);
    }
  });
});

describe("a display the base read a block at a time", () => {
  const fence = ["```a&amp;", "```"];
  const nested = `${"**".repeat(100)}<https://x.y>${"**".repeat(100)}`;
  const md = `${fence.join("\n")}\n\n${nested}\n`;
  const lines = (...texts: string[]): JSONNode => ({
    type: "paragraph",
    content: texts.flatMap((text, index): JSONNode[] => [
      ...(index > 0 ? [{ type: "hardbreak", attrs: { isInline: false } }] : []),
      { type: "text", text },
    ]),
  });
  const marked: JSONNode = {
    type: "paragraph",
    content: [
      {
        type: "text",
        text: "https://x.y",
        marks: [{ type: "strong" }, { type: "link", attrs: { href: "https://x.y", title: null } }],
      },
    ],
  };
  // The base's reading: the refused code block as its literal lines, the paragraph read alone.
  const blocks: JSONNode = { type: "doc", content: [lines(...fence), marked] };
  const literal: JSONNode = { type: "doc", content: [lines(...fence), lines(nested)] };
  const read: JSONNode = {
    type: "doc",
    content: [{ type: "code_block", attrs: { language: "a&" } }, marked],
  };
  const base = (alone: boolean) => ({
    reads: { display_latest: { tree: blocks } },
    facts: {
      display_blocks_alone: { value: { latest: alone } },
      display_json_latest: { value: blocks },
    },
  });
  const LITERAL_LABEL = "display drawn whole as literal text where the base read its blocks alone";
  const display = (differences: Map<string, [string, string]>, id: string) => [
    differences.get(`${id} read:display_latest`),
    differences.get(`${id} fact:display_json_latest`),
  ];

  test("is the class at stage 1 where the engine refuses the whole read, and not where the base read the text whole or the engine reads a tree", () => {
    const refusal = { refusal: { message: "line 4: text nested past the inline bound" } };
    const { differences, counts } = compare(1, "display-1", [
      {
        id: "literal",
        input: { md },
        reference: base(true),
        candidate: { reads: { display_latest: refusal } },
      },
      // The base read the text whole.
      {
        id: "whole",
        input: { md },
        reference: base(false),
        candidate: { reads: { display_latest: refusal } },
      },
      // The engine reads a tree, which is no literal drawing: the fence's code block.
      {
        id: "read",
        input: { md },
        reference: base(true),
        candidate: { reads: { display_latest: { tree: read } } },
      },
    ]);
    const refused =
      "the candidate refuses (line N: text nested past the inline bound), the base reads";
    expect(display(differences, "literal")).toEqual([
      ["c", LITERAL_DISPLAY],
      ["c", LITERAL_DISPLAY],
    ]);
    expect(display(differences, "whole")).toEqual([
      ["c", refused],
      ["c", refused],
    ]);
    expect(display(differences, "read")).toEqual([
      ["c", REFERENCE_FENCE],
      ["c", REFERENCE_FENCE],
    ]);
    expect(counts).toContain(`${source}\tread:display_latest\tc\t${LITERAL_LABEL}\t1`);
    expect(counts).toContain(`${source}\tfact:display_json_latest\tc\t${LITERAL_LABEL}\t1`);
  });

  test("is the class at stage 2 where the head draws the whole text literal, its lines ended by any line ending, and not where the base read the text whole or the head draws another tree", () => {
    const head = (tree: JSONNode) => ({
      reads: { display_latest: { tree } },
      facts: { display_json_latest: { value: tree } },
    });
    const { differences, counts } = compare(2, "display-2", [
      { id: "literal", input: { md }, reference: base(true), candidate: head(literal) },
      {
        id: "carriage-returns",
        input: { md: md.replaceAll("\n", "\r\n") },
        reference: base(true),
        candidate: head(literal),
      },
      // The base read the text whole.
      { id: "whole", input: { md }, reference: base(false), candidate: head(literal) },
      // The head draws the text's blocks, not its literal lines.
      { id: "read", input: { md }, reference: base(true), candidate: head(read) },
    ]);
    for (const id of ["literal", "carriage-returns"]) {
      expect(display(differences, id)).toEqual([
        ["c", LITERAL_DISPLAY],
        ["c", LITERAL_DISPLAY],
      ]);
    }
    expect(display(differences, "whole")).toEqual([
      ["c", "marks -link-strong"],
      ["c", "marks -link-strong"],
    ]);
    expect(display(differences, "read")).toEqual([
      ["c", REFERENCE_FENCE],
      ["c", REFERENCE_FENCE],
    ]);
    expect(counts).toContain(`${source}\tread:display_latest\tc\t${LITERAL_LABEL}\t2`);
    expect(counts).toContain(`${source}\tfact:display_json_latest\tc\t${LITERAL_LABEL}\t2`);
  });
});

describe("a delimiter run beside U+FEFF", () => {
  const paragraph = (...content: JSONNode[]): JSONNode => ({
    type: "doc",
    content: [{ type: "paragraph", content }],
  });
  const text = (value: string, mark?: string): JSONNode =>
    mark ? { type: "text", text: value, marks: [{ type: mark }] } : { type: "text", text: value };
  const reads = (tree: JSONNode) => ({ reads: { parse: { tree }, display_latest: { tree } } });
  const rows: Row[] = [
    {
      id: "after",
      input: { md: "a\uFEFF_b_" },
      reference: reads(paragraph(text("a\uFEFF_b_"))),
      candidate: reads(paragraph(text("a\uFEFF"), text("b", "emphasis"))),
    },
    {
      id: "before",
      input: { md: "~~b~~\uFEFFa" },
      reference: reads(paragraph(text("~~b~~\uFEFFa"))),
      candidate: reads(paragraph(text("b", "strike_through"), text("\uFEFFa"))),
    },
    // The same run beside U+00A0, which both parsers count as whitespace.
    {
      id: "no-break-space",
      input: { md: "a\u00A0_b_" },
      reference: reads(paragraph(text("a\u00A0_b_"))),
      candidate: reads(paragraph(text("a\u00A0"), text("b", "emphasis"))),
    },
    // U+FEFF beside the mark, but no delimiter run in the base's text.
    {
      id: "no-run",
      input: { md: "a\uFEFFb" },
      reference: reads(paragraph(text("a\uFEFFb"))),
      candidate: reads(paragraph(text("a\uFEFF"), text("b", "emphasis"))),
    },
  ];
  const LABEL = "delimiter run beside U+FEFF a mark at the candidate, text at the base";

  test("is the class where the base holds the run as text and the candidate marks it, the U+FEFF outside either edge, and not beside another character or without the run", () => {
    for (const stage of [1, 2] as const) {
      const { differences, counts } = compare(stage, `feff-${stage}`, rows);
      for (const field of ["read:parse", "read:display_latest"]) {
        expect(differences.get(`after ${field}`)).toEqual(["c", FEFF_FLANKING]);
        expect(differences.get(`before ${field}`)).toEqual(["c", FEFF_FLANKING]);
        expect(differences.get(`no-break-space ${field}`)).toEqual(["c", "text"]);
        expect(differences.get(`no-run ${field}`)).toEqual(["c", "text"]);
        expect(counts).toContain(`${source}\t${field}\tc\t${LABEL}\t2`);
      }
    }
  });
});

describe("a fence whose info string holds a character reference", () => {
  const lines = (...texts: string[]): JSONNode => ({
    type: "paragraph",
    content: texts.flatMap((text, index): JSONNode[] => [
      ...(index > 0 ? [{ type: "hardbreak", attrs: { isInline: false } }] : []),
      { type: "text", text },
    ]),
  });
  const code = (language: string): JSONNode => ({
    type: "doc",
    content: [{ type: "code_block", attrs: { language }, content: [{ type: "text", text: "x" }] }],
  });
  const answers = (tree: JSONNode, snippet: string) => ({
    reads: { display_latest: { tree } },
    facts: { fence_info_snippet_hits: { value: [{ Line: 2, Answer: snippet }] } },
  });
  // main draws the refused fence as its lines, in a list item as the list's.
  const row = (id: string, md: string, drawn: JSONNode, language: string): Row => ({
    id,
    input: { md },
    reference: answers({ type: "doc", content: [drawn] }, "x"),
    candidate: answers(code(language), "```&\nx\n```"),
  });
  const rows: Row[] = [
    row("named", "```&amp;\nx\n```\n", lines("```&amp;", "x", "```"), "&"),
    row("numeric", "- ~~~go&#38;x\n  x\n  ~~~\n", lines("- ~~~go&#38;x", "  x", "  ~~~"), "go&x"),
    // A fence with no character reference in its info string.
    row("plain", "```a\nx\n```\n", lines("```a", "x", "```"), "a"),
    // The candidate's language is not the info string decoded.
    row("other-language", "```&amp;\nx\n```\n", lines("```&amp;", "x", "```"), "&amp;"),
  ];
  const LABEL =
    "fence with a character reference in its info string, code at the candidate, text at the base";

  test("is the class of the display tree at stage 1, where the snippet is uncompared, and not without a reference or with another language", () => {
    // The engine's dump answers no snippet.
    const engineRows = rows.map((each) => ({
      ...each,
      candidate: { reads: each.candidate.reads },
    }));
    const { differences, counts } = compare(1, "fence-1", engineRows);
    expect(differences.get("named read:display_latest")).toEqual(["c", REFERENCE_FENCE]);
    expect(differences.get("numeric read:display_latest")).toEqual(["c", REFERENCE_FENCE]);
    expect(differences.get("plain read:display_latest")).toEqual([
      "c",
      "node paragraph≠code_block",
    ]);
    expect(differences.get("other-language read:display_latest")).toEqual([
      "c",
      "node paragraph≠code_block",
    ]);
    expect(differences.get("named fact:fence_info_snippet_hits")).toBeUndefined();
    expect(counts).toContain(`${source}\tread:display_latest\tc\t${LABEL}\t2`);
  });

  test("is the class of the display tree and of the snippet at stage 2, and not without a reference or with another language", () => {
    const { differences, counts } = compare(2, "fence-2", rows);
    for (const id of ["named", "numeric"]) {
      expect(differences.get(`${id} read:display_latest`)).toEqual(["c", REFERENCE_FENCE]);
      expect(differences.get(`${id} fact:fence_info_snippet_hits`)).toEqual(["c", REFERENCE_FENCE]);
    }
    for (const id of ["plain", "other-language"]) {
      expect(differences.get(`${id} read:display_latest`)).toEqual([
        "c",
        "node paragraph≠code_block",
      ]);
      expect(differences.get(`${id} fact:fence_info_snippet_hits`)).toEqual([
        "c",
        "value differs: Answer",
      ]);
    }
    expect(counts).toContain(`${source}\tread:display_latest\tc\t${LABEL}\t2`);
    expect(counts).toContain(`${source}\tfact:fence_info_snippet_hits\tc\t${LABEL}\t2`);
  });
});

describe("a CR line ending the base keeps and the candidate reads as its LF form", () => {
  const doc = (...content: JSONNode[]): JSONNode => ({ type: "doc", content });
  const paragraph = (...content: JSONNode[]): JSONNode => ({ type: "paragraph", content });
  const text = (value: string, ...marks: JSONMark[]): JSONNode =>
    marks.length > 0 ? { type: "text", text: value, marks } : { type: "text", text: value };
  const code = (value: string): JSONNode => ({
    type: "code_block",
    attrs: { language: null },
    content: [{ type: "text", text: value }],
  });
  const html = (value: string): JSONNode => ({ type: "html", attrs: { value } });
  const image = (alt: string, title: string | null): JSONNode => ({
    type: "image",
    attrs: { alt, src: "u", title },
  });
  const link = (title: string): JSONMark => ({ type: "link", attrs: { href: "u", title } });
  const inlineCode: JSONMark = { type: "inlineCode" };
  const reads = (tree: JSONNode) => ({ reads: { parse: { tree } } });
  const row = (id: string, md: string, base: JSONNode, head: JSONNode): Row => ({
    id: `row-${id}`,
    input: { md },
    reference: reads(base),
    candidate: reads(head),
  });
  const span = (value: string) => doc(paragraph(text("ses "), text(value, inlineCode), text(" x")));
  const tag = (value: string) =>
    doc(paragraph(text("a "), html(value), text("d"), html("</b>"), text(" e")));
  const fenced = "```\r\nquokka\r\nwombat\r\n```\r\n";
  const rows: Row[] = [
    row("code-span", "ses `quokka\r\nwombat` x", span("quokka\r\nwombat"), span("quokka\nwombat")),
    // CommonMark reads a code span's line ending as a space, which is no LF form of the span.
    row(
      "code-span-space",
      "ses `quokka\r\nwombat` x",
      span("quokka\r\nwombat"),
      span("quokka wombat")
    ),
    // main's stray CR after the block's last line goes too.
    row("fenced-code", fenced, doc(code("quokka\r\nwombat\r")), doc(code("quokka\nwombat"))),
    row(
      "lone-cr-code",
      "    quokka\r    wombat\r",
      doc(code("quokka\rwombat")),
      doc(code("quokka\nwombat"))
    ),
    // The head before the fix drops the stray CR and keeps the other.
    row("code-kept", fenced, doc(code("quokka\r\nwombat\r")), doc(code("quokka\r\nwombat"))),
    // The code block's CR beside a strong mark the candidate loses, a difference of its own: no
    // field of the class, but a text of the census.
    row(
      "code-and-strong",
      "```\r\nquokka\r\n```\r\n\r\n**zebra**\r\n",
      doc(code("quokka\r"), paragraph(text("zebra", { type: "strong" }))),
      doc(code("quokka"), paragraph(text("zebra")))
    ),
    row("inline-html", "a <b\r\nquokka>d</b> e", tag("<b\r\nquokka>"), tag("<b\nquokka>")),
    row("inline-html-space", "a <b\r\nquokka>d</b> e", tag("<b\r\nquokka>"), tag("<b quokka>")),
    row(
      "link-title",
      '[a](u "zebra\r\ntitle")',
      doc(paragraph(text("a", link("zebra\r\ntitle")))),
      doc(paragraph(text("a", link("zebra\ntitle"))))
    ),
    row(
      "link-title-space",
      '[a](u "zebra\r\ntitle")',
      doc(paragraph(text("a", link("zebra\r\ntitle")))),
      doc(paragraph(text("a", link("zebra title"))))
    ),
    row(
      "picture-title",
      '![a](u "zebra\r\ntitle")',
      doc(paragraph(image("a", "zebra\r\ntitle"))),
      doc(paragraph(image("a", "zebra\ntitle")))
    ),
    row(
      "alt",
      "![a `quokka\r\nwombat` d](u)",
      doc(paragraph(image("a quokka\r\nwombat d", null))),
      doc(paragraph(image("a quokka\nwombat d", null)))
    ),
    row(
      "alt-space",
      "![a `quokka\r\nwombat` d](u)",
      doc(paragraph(image("a quokka\r\nwombat d", null))),
      doc(paragraph(image("a quokka wombat d", null)))
    ),
    // main's browser engine kept a CR LF's CR before the space its line feed became.
    row(
      "paragraph",
      "quokka\r\nwombat",
      doc(paragraph(text("quokka\r wombat"))),
      doc(paragraph(text("quokka wombat")))
    ),
    row(
      "lone-cr-paragraph",
      "quokka\rwombat",
      doc(paragraph(text("quokka\rwombat"))),
      doc(paragraph(text("quokka wombat")))
    ),
    // Two spaces where the LF form reads one.
    row(
      "paragraph-two-spaces",
      "quokka\r\nwombat",
      doc(paragraph(text("quokka\r wombat"))),
      doc(paragraph(text("quokka  wombat")))
    ),
  ];
  const named = (held: string) =>
    `line ending: the base keeps a CR the candidate reads as its LF form, in ${held}`;
  const printed = (held: string) =>
    `line ending in ${held}, its LF form at the candidate, a CR kept at the base`;
  const classes: [string, string, string[], [string, string][]][] = [
    ["inline code", "inline code", ["code-span"], [["code-span-space", "text"]]],
    [
      "code block",
      "a code block",
      ["fenced-code", "lone-cr-code"],
      [
        ["code-kept", "text"],
        ["code-and-strong", "text"],
      ],
    ],
    ["inline HTML", "inline HTML", ["inline-html"], [["inline-html-space", "attrs html.value"]]],
    [
      "title",
      "a link's or picture's title",
      ["link-title", "picture-title"],
      [["link-title-space", "mark attrs link"]],
    ],
    ["alt", "a picture's alt text", ["alt"], [["alt-space", "attrs image.alt"]]],
    [
      "paragraph",
      "a paragraph's words",
      ["paragraph", "lone-cr-paragraph"],
      [["paragraph-two-spaces", "text"]],
    ],
  ];

  test("is the class of its position where the trees differ only so, and not where the candidate's reading is no LF form, keeps the CR or differs otherwise too", () => {
    for (const stage of [1, 2] as const) {
      const { differences, counts } = compare(stage, `crlf-${stage}`, rows);
      for (const [, held, members, controls] of classes) {
        for (const id of members) {
          expect(differences.get(`row-${id} read:parse`)).toEqual(["c", named(held)]);
        }
        for (const [id, shape] of controls) {
          expect(differences.get(`row-${id} read:parse`)).toEqual(["c", shape]);
        }
        expect(counts).toContain(`${source}\tread:parse\tc\t${printed(held)}\t${members.length}`);
      }
    }
  });

  test("counts each text in every position where a read keeps such a CR, whatever else differs, and prints no word, title or id", () => {
    const { counts } = compare(2, "crlf-census", rows);
    const heading =
      "carriage-return-line-ending: a CR line ending the base keeps and the candidate reads as its LF form, texts by position";
    expect(counts).toContain(heading);
    const texts: Record<string, number> = {
      paragraph: 2,
      "inline code": 1,
      "code block": 3,
      "inline HTML": 1,
      alt: 1,
      title: 2,
    };
    for (const [position, count] of Object.entries(texts)) {
      expect(counts).toContain(`${source}\t${position}\t${count}\t${count}\t0\t0`);
      expect(counts).toContain(`${source}\t${position}\tread:parse\tc\t${count}`);
    }
    const output = counts.join("\n");
    for (const word of ["quokka", "wombat", "zebra", "row-"]) expect(output).not.toContain(word);
  });

  test("counts the base engine's tree apart from pmdoc's, a paragraph's CR in the engine's alone", () => {
    const engineRow = (
      id: string,
      md: string,
      pmdoc: JSONNode,
      engine: JSONNode,
      head: JSONNode
    ) => ({
      ...row(id, md, pmdoc, head),
      browser: reads(engine),
    });
    const { differences, counts } = compare(2, "crlf-engine", [
      // goldmark reads the paragraph's CR LF as a soft break; main's browser engine kept its CR.
      engineRow(
        "paragraph",
        "quokka\r\nwombat",
        doc(paragraph(text("quokka wombat"))),
        doc(paragraph(text("quokka\r wombat"))),
        doc(paragraph(text("quokka wombat")))
      ),
      engineRow(
        "code-span",
        "ses `quokka\r\nwombat` x",
        span("quokka\r\nwombat"),
        span("quokka\r\nwombat"),
        span("quokka\nwombat")
      ),
      // The candidate keeps the engine's CR.
      engineRow(
        "kept",
        "quokka\r\nwombat",
        doc(paragraph(text("quokka wombat"))),
        doc(paragraph(text("quokka\r wombat"))),
        doc(paragraph(text("quokka\r wombat")))
      ),
    ]);
    expect(differences.get("row-paragraph read:parse")).toBeUndefined();
    expect(differences.get("row-code-span read:parse")).toEqual(["c", named("inline code")]);
    expect(counts).toContain(`${source}\tparagraph\t1\t0\t1\t0`);
    expect(counts).toContain(`${source}\tinline code\t1\t0\t0\t1`);
    expect(counts).toContain(`${source}\tcode block\t0\t0\t0\t0`);
  });
});

describe("a lone CR main's code reader and measure do not take for a line ending", () => {
  const measure = (elements: number) => ({ Bytes: 13, Counted: true, Elements: elements });
  const ranges = (end: number, block: boolean) => [{ Start: 0, End: end, Block: block }];
  // Each side's facts of the text, and the class fact: the same facts of its LF form.
  const facts = (code: unknown, size: unknown, form: { code: unknown; size: unknown }) => ({
    facts: {
      code_ranges: { value: code },
      measure: { value: size },
      lone_cr_lf_form: { value: { code_ranges: form.code, measure: form.size } },
    },
  });
  const fenceForm = { code: ranges(12, true), size: measure(3) };
  const rows: Row[] = [
    // main's code reader reads the lone-CR fence as inline code and measures it otherwise; both
    // sides read its LF form alike.
    {
      id: "row-fence",
      input: { md: "```\rquokka\r```\r" },
      reference: facts(ranges(11, false), measure(5), fenceForm),
      candidate: facts(ranges(12, true), measure(3), fenceForm),
    },
    {
      id: "row-paragraph",
      input: { md: "quokka\rwombat" },
      reference: facts([], measure(4), { code: [], size: measure(5) }),
      candidate: facts([], measure(5), { code: [], size: measure(5) }),
    },
    // The LF form's measure differs at the two sides too, so the lone CR does not make it.
    {
      id: "row-form-differs",
      input: { md: "ses `quokka\rwombat` x" },
      reference: facts([], measure(8), { code: [], size: measure(8) }),
      candidate: facts([], measure(7), { code: [], size: measure(7) }),
    },
    // A CR LF, no lone CR.
    {
      id: "row-crlf",
      input: { md: "quokka\r\nwombat" },
      reference: facts([], measure(4), { code: [], size: measure(5) }),
      candidate: facts([], measure(5), { code: [], size: measure(5) }),
    },
  ];
  const LONE_CR =
    "line ending: a lone CR main's code reader and measure do not take for a line ending, the LF form answered alike";
  const LABEL = "lone CR that main's code reader and measure do not take for a line ending";

  test("is the class of each fact where the lone CR alone makes the difference, and not where the LF form differs too or no CR is lone", () => {
    const { differences, counts } = compare(2, "lone-cr", rows);
    expect(differences.get("row-fence fact:code_ranges")).toEqual(["c", LONE_CR]);
    expect(differences.get("row-fence fact:measure")).toEqual(["c", LONE_CR]);
    expect(differences.get("row-paragraph fact:code_ranges")).toBeUndefined();
    expect(differences.get("row-paragraph fact:measure")).toEqual(["c", LONE_CR]);
    expect(differences.get("row-form-differs fact:measure")).toEqual([
      "c",
      "value differs: Elements",
    ]);
    expect(differences.get("row-crlf fact:measure")).toEqual(["c", "value differs: Elements"]);
    expect(differences.get("row-fence fact:lone_cr_lf_form")).toBeUndefined();
    expect(counts).toContain(`${source}\tfact:code_ranges\tc\t${LABEL}\t1`);
    expect(counts).toContain(`${source}\tfact:measure\tc\t${LABEL}\t2`);
    expect(counts).toContain(`carriage-return-line-ending: ${LABEL}, texts by fact`);
    expect(counts).toContain(`${source}\tcode_ranges\t3\t1`);
    expect(counts).toContain(`${source}\tmeasure\t3\t2`);
    const output = counts.join("\n");
    for (const word of ["quokka", "wombat", "row-"]) expect(output).not.toContain(word);
  });
});
