import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

// A link or a code span inside a span-written mark (an authorship, flag, approval, comment,
// suggestion or ask span) is written inside the span as the same writer writes it without the
// span's mark: taking the span's two tags out of the marked paragraph's bytes leaves the bytes of
// the unmarked paragraph. So the marked paragraph reads back as the unmarked one does, with the
// span's mark over all its text and no other mark lost or added. Each row is a mark the writer
// writes in a form plain text under the span never takes: a link whose words are its web or email
// address (`<http://zed.com>`, `<zed@zed.com>`) and a code span holding a backtick (``` ``a`b`` ```).
// The headless engine and the live editor are each held to their own unmarked writing.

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

type SpanMark = (typeof marks)[number];

interface Row {
  readonly name: string;
  readonly text: string;
  readonly inner: readonly DocumentMarkJSON[];
}

const rows: readonly Row[] = [
  {
    name: "a link whose words are its web address",
    text: "http://zed.com",
    inner: [{ type: "link", attrs: { href: "http://zed.com", title: null } }],
  },
  {
    name: "a link whose words are its email address",
    text: "zed@zed.com",
    inner: [{ type: "link", attrs: { href: "mailto:zed@zed.com", title: null } }],
  },
  {
    name: "a code span holding a backtick",
    text: "a`b",
    inner: [{ type: "inlineCode" }],
  },
];

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

function paragraph(row: Row, mark?: SpanMark): DocumentJSON {
  const span = mark ? [{ type: mark.mark, attrs: mark.attrs }] : [];
  return {
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [
          { type: "text", text: "see ", marks: span },
          { type: "text", text: row.text, marks: [...row.inner, ...span] },
          { type: "text", text: " here", marks: span },
        ],
      },
    ],
  };
}

// Every run of the one paragraph with every mark and all its attributes.
function runs(doc: ProseMirrorNode) {
  expect(doc.childCount).toBe(1);
  const out: { text: string | undefined; marks: DocumentMarkJSON[] }[] = [];
  doc.firstChild?.forEach((child) => {
    out.push({
      text: child.text,
      marks: child.marks.map((mark) => mark.toJSON()).sort((a, b) => a.type.localeCompare(b.type)),
    });
  });
  return out;
}

for (const row of rows) {
  test(`${row.name} inside each span-written mark is written as without the mark and reads back with the mark added, headless and live`, async () => {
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
        const writers: readonly [string, (json: DocumentJSON) => string][] = [
          ["headless", (json) => engine.serializeMarkdown(documentFromJSON(engine.schema, json))],
          [
            "live",
            (json) => {
              handle.setDocumentJSON(json);
              return handle.getMarkdown();
            },
          ],
        ];
        for (const [writer, write] of writers) {
          const unmarked = write(paragraph(row));
          const control = runs(engine.parseMarkdown(unmarked));
          expect(control, writer).toEqual(runs(documentFromJSON(engine.schema, paragraph(row))));
          for (const mark of marks) {
            const label = `${writer}/${mark.mark}`;
            const written = write(paragraph(row, mark));
            expect(written.split(mark.openTag), label).toHaveLength(2);
            expect(written.split("</span>"), label).toHaveLength(2);
            expect(written.replace(mark.openTag, "").replace("</span>", ""), label).toBe(unmarked);
            const span: DocumentMarkJSON = engine.schema.marks[mark.mark]
              .create(mark.attrs)
              .toJSON();
            expect(runs(engine.parseMarkdown(written)), label).toEqual(
              control.map((run) => ({
                ...run,
                marks: [...run.marks, span].sort((a, b) => a.type.localeCompare(b.type)),
              }))
            );
          }
        }
      },
      { blockSchema: serverBlockSchema }
    );
  });
}
