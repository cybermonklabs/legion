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
 * control row, the same opening with nothing after it, whose answer it gets. Go reads such an
 * opening as no opening, so its own answer to an R1 row is the row's `goRefusal` or `go`, which
 * this test does not read. An R2 row is a footnote definition inside typed blocks or outside them.
 * An R3 row, a typed block left unclosed directly in the document, is refused with Go's reason. A
 * mixed row, an R1 opening of a typed block holding an R2 definition, names its control in
 * `sameAs` too. Every R2, R3 and mixed row gives in `readOnly` and `live` what the read-only engine
 * and the live editor's `setMarkdown` read at the base the table was measured at (`answerOf`).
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

const { rows }: { readonly rows: Row[] } = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/typed-block-parity.json",
      import.meta.url
    ),
    "utf8"
  )
);

/** The rows that give a reading of the read-only engine and of the live editor at the base. */
const baseReadingRows = rows.filter((row) => row.readOnly !== undefined || row.live !== undefined);

/** Each row by its case, where a row with `sameAs` (an R1 or mixed row) finds its control. */
const rowsByCase = new Map(rows.map((row) => [row.case, row]));

/** The strict reader's answer to each row it has read, by the row's case. */
const strictAnswers = new Map<string, string>();

/** The id of the typed block each row with `sameAs` (an R1 or mixed row) opens. */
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
  expect(baseReadingRows.length).toBeGreaterThan(0);
});

test.each(rows)("the strict reader: $case", (row) => {
  let doc: ProseMirrorNode | undefined;
  const answer = answerOf(() => {
    doc = strict.parseMarkdown(row.markdown);
    return doc;
  });
  strictAnswers.set(row.case, answer);
  if (row.refusal !== null) {
    expect(answer).toContain(row.refusal);
    if (row.line !== undefined) expect(answer).toMatch(new RegExp(`\\bline ${row.line}\\b`));
  } else {
    expect(row.strict).toBeDefined();
    expect(answer).toBe(row.strict as string);
  }
  if (row.sameAs !== undefined) {
    const control = rowsByCase.get(row.sameAs);
    expect(control).toBeDefined();
    if (control !== undefined) {
      // A run that filters the control out has not read it.
      const controlAnswer =
        strictAnswers.get(control.case) ?? answerOf(() => strict.parseMarkdown(control.markdown));
      expect(answer).toBe(controlAnswer);
    }
    if (doc !== undefined) {
      const opened = findBlock(doc, OPENING_ID)?.node;
      expect(opened?.type.name).toBe("callout");
      expect(opened?.attrs).toMatchObject({ kind: "note", title: "T" });
    }
  }
});

test.each(baseReadingRows)("the read-only engine reads as at the base: $case", (row) => {
  expect(answerOf(() => readOnly.parseMarkdown(row.markdown))).toBe(row.readOnly as string);
});

test("the live editor reads each row that gives its base readings as at the base", async () => {
  const wrong: string[] = [];
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const row of baseReadingRows) {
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
