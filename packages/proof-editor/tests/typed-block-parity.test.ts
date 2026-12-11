import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { findBlock } from "../src/block-pointers.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { readingDigest, serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

/**
 * pmdoc's testdata/typed-block-parity.json, which Go's reader is held to as well
 * (TestTypedBlockParity in packages/envoy/internal/dispatch/pmdoc/typed_block_parity_test.go).
 * Each row names its shape and depth in `case` and gives a markdown. Where `refusal` is null the
 * strict reader reads the markdown as the tree whose digest is `strict` (`readingDigest`);
 * otherwise it refuses it with a message that holds `refusal` and, where `line` is set, names that
 * line. An R1 row, a typed block's opening that two spaces or a tab end, names in `sameAs` its
 * control row, the same opening with nothing after it, whose answer it gets. Every R2 row, a
 * footnote definition inside typed blocks or outside them, gives in `readOnly` and `live` what the
 * read-only engine and the live editor's `setMarkdown` read at the base the table was measured at
 * (`answerOf`), which this change leaves as it was.
 */
interface Row {
  readonly case: string;
  readonly markdown: string;
  readonly sameAs?: string;
  readonly refusal: string | null;
  readonly line?: number;
  readonly strict?: string;
  readonly readOnly?: string;
  readonly live?: string;
}

const { rows }: { readonly rows: readonly Row[] } = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/typed-block-parity.json",
      import.meta.url
    ),
    "utf8"
  )
);

/** The rows that give a reading of the read-only engine and of the live editor. */
const footnoteRows = rows.filter((row) => row.readOnly !== undefined || row.live !== undefined);

/** The id of the typed block each R1 row opens. */
const OPENING_ID = "extra";

/** `read`'s reading as its digest, or `refused: ` and the message it throws. */
function answerOf(read: () => ProseMirrorNode): string {
  try {
    return readingDigest(read());
  } catch (error) {
    return `refused: ${error instanceof Error ? error.message : String(error)}`;
  }
}

const strict = await createHeadlessProof({ blockSchema: serverBlockSchema });
const readOnly = await createHeadlessProof({ blockSchema: serverBlockSchema, readOnly: true });

test("the table holds R1 and R2 rows", () => {
  expect(rows.some((row) => row.sameAs !== undefined)).toBe(true);
  expect(footnoteRows.length).toBeGreaterThan(0);
});

test.each([...rows])("the strict reader: $case", (row) => {
  let doc: ProseMirrorNode | undefined;
  const answer = answerOf(() => {
    doc = strict.parseMarkdown(row.markdown);
    return doc;
  });
  if (row.refusal !== null) {
    expect(answer).toContain(row.refusal);
    if (row.line !== undefined) expect(answer).toMatch(new RegExp(`\\bline ${row.line}\\b`));
  } else {
    expect(answer).toBe(row.strict);
  }
  if (row.sameAs !== undefined) {
    const control = rows.find((candidate) => candidate.case === row.sameAs);
    expect(control).toBeDefined();
    expect(answer).toBe(answerOf(() => strict.parseMarkdown(control?.markdown ?? "")));
  }
  if (row.sameAs !== undefined && doc !== undefined) {
    const opened = findBlock(doc, OPENING_ID)?.node;
    expect(opened?.type.name).toBe("callout");
    expect(opened?.attrs).toMatchObject({ kind: "note", title: "T" });
  }
});

test.each([...footnoteRows])("the read-only engine reads as at the base: $case", (row) => {
  expect(answerOf(() => readOnly.parseMarkdown(row.markdown))).toBe(row.readOnly as string);
});

test("the live editor reads each R2 row as at the base", async () => {
  const wrong: string[] = [];
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const row of footnoteRows) {
        const answer = answerOf(() => {
          handle.setMarkdown(row.markdown);
          return handle.view.state.doc;
        });
        if (answer !== row.live) wrong.push(`${row.case}: ${answer}, want ${row.live}`);
      }
    },
    { blockSchema: serverBlockSchema }
  );
  expect(wrong).toEqual([]);
});
