// The two named classes of kind (c) compare.ts finds on a caller's two answers, each beside the
// near cases that must not get it: a built tree the base refuses as past the document bound and
// the candidate writes within it, and a display the base read a block at a time where the
// candidate draws the whole text literal.
//
//   bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline scripts/engine-parity/named-classes.test.ts
import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { JSONNode } from "./engine.ts";
import { STORE_LIMIT } from "./rendering-limit.ts";

const root = resolve(import.meta.dir, "../..");
const scratch = temporaryDirectory("parity-named-classes");
const source = "probe:required";

const FITTING_WRITE =
  "refusal ErrRenderTooLarge became none: the candidate's writing fits the document bound";
const LITERAL_DISPLAY =
  "display: the whole text drawn literal where the base read its blocks alone";

interface Row {
  id: string;
  input: Record<string, unknown>;
  reference: Record<string, unknown>;
  candidate: Record<string, unknown>;
}

/** compare.ts at `stage` over `rows`: each difference's kind and class by `<id> <field>`, and the
 *  lines of the counts-only report of the same dumps. */
function compare(stage: 1 | 2, name: string, rows: Row[]) {
  const path = (file: string) => join(scratch, `${name}-${file}.jsonl`);
  for (const side of ["input", "reference", "candidate"] as const) {
    writeFileSync(
      path(side),
      rows.map((row) => `${JSON.stringify({ id: row.id, source, ...row[side] })}\n`).join("")
    );
  }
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
      // The engine reads a tree, which is no literal drawing.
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
      ["c", "node paragraph≠code_block"],
      ["c", "node paragraph≠code_block"],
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
      ["c", "node paragraph≠code_block"],
      ["c", "node paragraph≠code_block"],
    ]);
    expect(counts).toContain(`${source}\tread:display_latest\tc\t${LITERAL_LABEL}\t2`);
    expect(counts).toContain(`${source}\tfact:display_json_latest\tc\t${LITERAL_LABEL}\t2`);
  });
});
