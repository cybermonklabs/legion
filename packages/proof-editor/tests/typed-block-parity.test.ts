import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { findBlock } from "../src/block-pointers.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { readingDigest, serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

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

const baseReadingRows = rows.filter((row) => row.readOnly !== undefined || row.live !== undefined);

const rowsByCase = new Map(rows.map((row) => [row.case, row]));

const strictAnswers = new Map<string, string>();

const OPENING_ID = "extra";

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
