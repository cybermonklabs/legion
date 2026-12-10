import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

// A mark inside a span-written mark (a link or a code span inside an authorship, flag, approval,
// comment, suggestion or ask span) is written as before the span's text took the writer's own
// escapes, wherever that writing loses no text: only the text under the span gains escapes.
// Each row's bytes are the ones the fork's inline renderer writes for it, and each reads back as
// the document it was written from.

const {
  marks,
}: {
  readonly marks: readonly { mark: string; attrs: Record<string, string>; openTag: string }[];
} = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/span-escape.json", import.meta.url),
    "utf8"
  )
);

interface Row {
  readonly name: string;
  readonly text: string;
  readonly inner: readonly DocumentMarkJSON[];
  readonly written: string;
}

const rows: readonly Row[] = [
  {
    name: "a link whose words are its web address",
    text: "http://zed.com",
    inner: [{ type: "link", attrs: { href: "http://zed.com", title: null } }],
    written: "[http://zed.com](http://zed.com)",
  },
  {
    name: "a link whose words are its email address",
    text: "zed@zed.com",
    inner: [{ type: "link", attrs: { href: "mailto:zed@zed.com", title: null } }],
    written: "[zed@zed.com](mailto:zed@zed.com)",
  },
  {
    name: "a code span holding a backtick",
    text: "a`b",
    inner: [{ type: "inlineCode" }],
    written: "`` a`b ``",
  },
];

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

function paragraph(row: Row, mark: (typeof marks)[number]): DocumentJSON {
  const span = { type: mark.mark, attrs: mark.attrs };
  return {
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [
          { type: "text", text: "see ", marks: [span] },
          { type: "text", text: row.text, marks: [...row.inner, span] },
          { type: "text", text: " here", marks: [span] },
        ],
      },
    ],
  };
}

function runs(doc: ProseMirrorNode) {
  const out: { text: string | undefined; marks: unknown[] }[] = [];
  doc.firstChild?.forEach((child) => {
    out.push({
      text: child.text,
      marks: child.marks.map((mark) => mark.toJSON()).sort((a, b) => a.type.localeCompare(b.type)),
    });
  });
  return out;
}

for (const row of rows) {
  test(`${row.name} inside each span-written mark is written as before, headless and live`, async () => {
    expect(marks.map((mark) => mark.mark)).toEqual([
      "proofAuthored",
      "proofFlagged",
      "proofApproved",
      "proofComment",
      "proofSuggestion",
      "dispatchAsk",
    ]);
    await withMarksEditor(
      "",
      ({ handle }) => {
        for (const mark of marks) {
          const json = paragraph(row, mark);
          const want = `${mark.openTag}see ${row.written} here</span>\n`;
          const headless = engine.serializeMarkdown(documentFromJSON(engine.schema, json));
          handle.setDocumentJSON(json);
          for (const written of [headless, handle.getMarkdown()]) {
            expect(written, mark.mark).toBe(want);
            expect(runs(engine.parseMarkdown(written)), mark.mark).toEqual(
              runs(documentFromJSON(engine.schema, json))
            );
          }
        }
      },
      { blockSchema: serverBlockSchema }
    );
  });
}
