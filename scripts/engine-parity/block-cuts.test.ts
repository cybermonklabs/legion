import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { type BlockCut, type BlockCutRecord, compareBlockCuts } from "./block-cuts.ts";
import { closedField, closedInputClass } from "./closed.ts";
import { Counts, type RecordResult } from "./counts.ts";

const paragraph = (text: string) => ({
  type: "doc",
  content: [{ type: "paragraph", content: [{ type: "text", text }] }],
});
const block = (change: Partial<BlockCut> = {}): BlockCut => {
  const body = change.body ?? paragraph("word");
  const latest = change.latest ?? paragraph("word");
  return {
    context: "item",
    from: 0,
    to: 20,
    content: "word\n",
    body,
    latest,
    parsed_body: body,
    parsed_latest: latest,
    in_place_body: body,
    in_place_latest: latest,
    ...change,
  };
};
const record = (blocks: BlockCut[], source = "item-corpus:openers"): BlockCutRecord => ({
  id: "test",
  source,
  blocks,
});

test("changed cut bytes with identical trees are counted without a caller difference", () => {
  const result = compareBlockCuts(record([block()]), record([block({ content: "word\n\n" })]));
  expect(result.counts?.bytesOnly).toBe(1);
  expect(result.fields.every(([, difference]) => difference === undefined)).toBe(true);
});

test("cut trees compare spaces, marks, attributes, ids and structure exactly", () => {
  const tree = {
    type: "doc",
    content: [
      {
        type: "paragraph",
        attrs: { blockId: "one" },
        content: [
          { type: "text", text: "word", marks: [{ type: "strong", attrs: { marker: "*" } }] },
        ],
      },
    ],
  };
  for (const latest of [
    paragraph(" word"),
    paragraph("word"),
    { ...tree, content: [{ ...tree.content[0], attrs: { blockId: "two" } }] },
    { type: "doc", content: [{ type: "code_block", content: [{ type: "text", text: "word" }] }] },
  ]) {
    const result = compareBlockCuts(
      record([block({ latest: tree })]),
      record([block({ latest, in_place_latest: latest })])
    );
    expect(result.counts?.treeChanged).toBe(1);
    expect(result.fields).toContainEqual(["cut:text_tree", "cut text tree changed"]);
  }
});

test("the in-place check does not manufacture a main/head caller difference", () => {
  const result = compareBlockCuts(
    record([block()]),
    record([block({ in_place_latest: paragraph(" word") })])
  );
  expect(result.counts?.inPlaceMismatch).toBe(1);
  expect(result.diagnostics).toContainEqual(["cut:in_place", "cut in-place tree changed"]);
  expect(result.fields.every(([, difference]) => difference === undefined)).toBe(true);
});

test("body callers do not substitute the latest-mode tree", () => {
  const result = compareBlockCuts(
    record([block()], "production:comment"),
    record(
      [block({ body: paragraph("changed"), in_place_body: paragraph("changed") })],
      "production:comment"
    )
  );
  expect(result.counts?.treeChanged).toBe(1);
});

test("documents compare their document cut and not an item's cut", () => {
  const base = record([block(), block({ context: "document" })], "production:document-latest");
  const head = record(
    [
      block({ latest: paragraph("unrelated") }),
      block({
        context: "document",
        latest: paragraph("document changed"),
        in_place_latest: paragraph("document changed"),
      }),
    ],
    base.source
  );
  const result = compareBlockCuts(base, head);
  expect(result.counts?.blocks).toBe(1);
  expect(result.counts?.treeChanged).toBe(1);
});

test("refusals and changed block membership are caller differences", () => {
  expect(
    compareBlockCuts(record([block()]), record([block({ refusal: "panic" })])).counts
      ?.refusalChanged
  ).toBe(1);
  expect(
    compareBlockCuts(record([block()]), record([block({ to: 21 })])).counts?.splitChanged
  ).toBe(2);
});

test("document writer offsets do not manufacture a changed block membership", () => {
  const held = block({ context: "document", blockID: "same", from: 1, to: 10 });
  const result = compareBlockCuts(record([held]), record([{ ...held, from: 3, to: 12 }]));
  expect(result.counts?.splitChanged).toBe(0);
  expect(result.fields.every(([, difference]) => difference === undefined)).toBe(true);
});

test("typed-block tokens and fields compare separately from cut trees and offsets", () => {
  const metadata = {
    id: "same",
    type: "callout",
    from: 1,
    to: 10,
    token: "old",
    references: {},
    attributes: [],
  };
  const held = block({ context: "document", blockID: "same", block: metadata });
  const relocated = { ...held, block: { ...metadata, from: 3, to: 12 } };
  expect(compareBlockCuts(record([held]), record([relocated])).counts?.fieldsChanged).toBe(0);
  for (const change of [
    { type: "requirement" },
    { token: "new" },
    { references: { checks: ["check"] } },
    { attributes: [{ name: "kind", value: "warning" }] },
  ]) {
    const result = compareBlockCuts(
      record([held]),
      record([{ ...held, block: { ...metadata, ...change } }])
    );
    expect(result.counts?.fieldsChanged).toBe(1);
    expect(result.counts?.treeChanged).toBe(0);
    expect(result.fields).toContainEqual(["cut:fields", "cut typed block fields changed"]);
  }
});
test("non-production item inputs compare body mode as well as latest", () => {
  const result = compareBlockCuts(
    record([block()]),
    record([block({ body: paragraph("body changed"), in_place_body: paragraph("body changed") })])
  );
  expect(result.counts?.treeChanged).toBe(1);
});

test("cut counts and field labels contain no source text or block ids", () => {
  const base = record([block({ blockID: "PRIVATE_CUT_BLOCK" })], "production:comment");
  const head = record(
    [
      block({
        body: paragraph("PRIVATE_CUT_TEXT"),
        in_place_body: paragraph("PRIVATE_CUT_TEXT"),
        blockID: "PRIVATE_CUT_BLOCK",
      }),
    ],
    base.source
  );
  head.id = "PRIVATE_CUT_ID";
  const compared = compareBlockCuts(base, head);
  const outcomes: RecordResult["outcomes"] = compared.fields.map(([field, difference]) => [
    closedField(field),
    difference === undefined ? "equal" : "c",
    difference,
  ]);
  const counts = new Counts();
  counts.add(closedInputClass(base.source), {
    text: true,
    outcomes,
    blockCuts: compared.counts,
    nel: { pmdoc: [], engine: [] },
  });
  const output = counts.lines(2, true).join("\n");
  expect(output).toContain("typed-block-content-cut");
  expect(output).toContain("production:comment\t1\t1\t0\t1\t0\t0\t0");
  expect(output).not.toContain("PRIVATE_CUT_TEXT");
  expect(output).not.toContain("PRIVATE_CUT_ID");
  expect(output).not.toContain("PRIVATE_CUT_BLOCK");
  expect(closedInputClass("item-corpus:openers")).toBe("item-corpus:openers");
  expect(closedInputClass("item-corpus:PRIVATE_CUT_TEXT")).toBe("other");
});

test("the comparison command joins cut records and refuses mismatched input ids", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-cut-compare."));
  try {
    const root = resolve(import.meta.dir, "../..");
    const source = "production:comment";
    const base = record([block()], source);
    const head = record(
      [
        block({
          body: paragraph("PRIVATE_CUT_TEXT"),
          in_place_body: paragraph("PRIVATE_CUT_TEXT"),
        }),
      ],
      source
    );
    const paths = {
      inputs: join(scratch, "inputs.jsonl"),
      dump: join(scratch, "dump.jsonl"),
      "base-cuts": join(scratch, "base-cuts.jsonl"),
      "head-cuts": join(scratch, "head-cuts.jsonl"),
      results: join(scratch, "results.jsonl"),
    };
    for (const [name, value] of [
      ["inputs", { id: base.id, source, md: "PRIVATE_CUT_TEXT" }],
      ["dump", { id: base.id, source, reads: {}, facts: {} }],
      ["base-cuts", base],
      ["head-cuts", head],
    ] as const)
      writeFileSync(paths[name], `${JSON.stringify(value)}\n`);
    const args = [
      "bun",
      join(import.meta.dir, "compare.ts"),
      "--root",
      root,
      "--stage",
      "2",
      "--inputs",
      paths.inputs,
      "--reference",
      paths.dump,
      "--candidate",
      paths.dump,
      "--cut-reference",
      paths["base-cuts"],
      "--cut-candidate",
      paths["head-cuts"],
      "--counts-only",
      "--results-out",
      paths.results,
    ];
    const command = Bun.spawnSync(args, { stdout: "pipe", stderr: "pipe" });
    expect(command.exitCode).toBe(0);
    expect(command.stdout.toString()).not.toContain("PRIVATE_CUT_TEXT");
    const result = JSON.parse(readFileSync(paths.results, "utf8")) as RecordResult;
    expect(result.outcomes).toContainEqual(["cut:text_tree", "c", "cut text tree changed"]);
    writeFileSync(paths["head-cuts"], `${JSON.stringify({ ...head, id: "wrong" })}\n`);
    const refused = Bun.spawnSync(args, { stdout: "pipe", stderr: "pipe" });
    expect(refused.exitCode).toBe(1);
    expect(refused.stderr.toString()).toContain("the dumps do not follow the inputs line for line");
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

test("an omitted empty API field is distinct from the parsed cut used by the in-place oracle", () => {
  const empty = { type: "doc", content: [{ type: "paragraph" }] };
  const held = block({
    content: "",
    body: undefined,
    latest: undefined,
    parsed_body: empty,
    parsed_latest: empty,
    in_place_body: empty,
    in_place_latest: empty,
  });
  const result = compareBlockCuts(record([held]), record([held]));
  expect(result.counts?.inPlaceMismatch).toBe(0);
  expect(result.fields.every(([, difference]) => difference === undefined)).toBe(true);
});

test("trailing whitespace-only code lines remain a counted difference of their own", () => {
  const code = (text: string, language: string | null = null) => ({
    type: "doc",
    content: [{ type: "code_block", attrs: { language }, content: [{ type: "text", text }] }],
  });
  const base = record([block({ body: code("word"), latest: code("word") })]);
  const head = record([
    block({
      body: code("word"),
      latest: code("word"),
      in_place_body: code("word\n \t"),
      in_place_latest: code("word\n \t"),
    }),
  ]);
  const result = compareBlockCuts(base, head);
  expect(result.counts?.inPlaceMismatch).toBe(1);
  expect(result.counts?.trailingWhitespaceCodeLines).toBe(1);
  expect(result.diagnostics).toContainEqual([
    "cut:trailing_code_lines",
    "cut trailing whitespace-only code lines",
  ]);
  for (const in_place_latest of [code("word\nnot blank"), code("word\n \t", "go")]) {
    const other = compareBlockCuts(
      base,
      record([block({ latest: code("word"), in_place_latest })])
    );
    expect(other.counts?.trailingWhitespaceCodeLines).toBe(0);
    expect(other.diagnostics).toContainEqual(["cut:in_place", "cut in-place tree changed"]);
  }
});
