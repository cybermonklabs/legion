import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { defaultHandlers, type Unsafe } from "mdast-util-to-markdown";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import { dispatchMarkHandler } from "../src/dispatch-marks";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { applySerializerRemarkPlugins } from "../src/remark-plugins";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

interface SpanMark {
  readonly mark: string;
  readonly attrs: Record<string, string>;
  readonly openTag: string;
  readonly goReadsAs: "html" | "mark";
}
interface Reading {
  readonly text: string;
  readonly marked?: boolean;
  readonly link?: string;
}
interface SpanCase {
  readonly name: string;
  readonly character: string;
  readonly before: string;
  readonly marked: string;
  readonly after: string;
  readonly link?: { readonly text: string; readonly href: string };
  readonly control: "literal" | "link";
  readonly unmarked: string;
  readonly unmarkedReading: readonly Reading[];
  readonly reading: readonly Reading[];
  readonly rows: readonly {
    readonly mark: string;
    readonly markdown: string;
    readonly main?: string;
  }[];
}
interface Nested {
  readonly name: string;
  readonly inner: string;
  readonly before: string;
  readonly text: string;
  readonly markdown: string;
}

// Shared with span_escape_test.go: exact headless bytes and both readers' expected text, span
// attributes and links. The comparison entries are ordinary {name, pm_json} writer fixtures,
// outside testdata/corpus so adding them changes no existing corpus entry or generated golden.
const fixture: {
  readonly marks: readonly SpanMark[];
  readonly cases: readonly SpanCase[];
  readonly nested: readonly Nested[];
  readonly comparisonFixtures: readonly {
    readonly name: string;
    readonly pm_json: DocumentJSON;
    readonly rendered_by_milkdown: string;
  }[];
} = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/span-escape.json", import.meta.url),
    "utf8"
  )
);

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

function markNamed(name: string): SpanMark {
  const mark = fixture.marks.find((candidate) => candidate.mark === name);
  if (!mark) throw new Error(`no span mark ${name}`);
  return mark;
}

function paragraph(row: SpanCase, mark?: SpanMark): DocumentJSON {
  const content: DocumentJSON[] = [];
  if (row.before) content.push({ type: "text", text: row.before });
  content.push({
    type: "text",
    text: row.marked,
    ...(mark ? { marks: [{ type: mark.mark, attrs: mark.attrs }] } : {}),
  });
  if (row.after) content.push({ type: "text", text: row.after });
  if (row.link) {
    content.push({
      type: "text",
      text: row.link.text,
      marks: [{ type: "link", attrs: { href: row.link.href, title: null } }],
    });
  }
  return { type: "paragraph", content };
}

function document(...content: DocumentJSON[]): DocumentJSON {
  return { type: "doc", content };
}

// Include every mark and all its attributes, not just textContent or the presence of a span
// mark: an added strong/inlineCode/link, a missing span mark, or a lost id/by/kind must fail.
function runs(doc: ProseMirrorNode) {
  expect(doc.type.name).toBe("doc");
  expect(doc.childCount).toBe(1);
  expect(doc.firstChild?.type.name).toBe("paragraph");
  const out: { type: string; text: string | undefined; marks: DocumentJSON["marks"] }[] = [];
  doc.firstChild?.forEach((child) => {
    out.push({
      type: child.type.name,
      text: child.text,
      marks: child.marks.map((mark) => mark.toJSON()).sort((a, b) => a.type.localeCompare(b.type)),
    });
  });
  return out;
}

function expected(reading: readonly Reading[], spanMarks: readonly SpanMark[] = []) {
  const content: DocumentJSON[] = reading.map((run) => ({
    type: "text",
    text: run.text,
    marks: [
      ...(run.link ? [{ type: "link", attrs: { href: run.link, title: null } }] : []),
      ...(run.marked ? spanMarks.map((mark) => ({ type: mark.mark, attrs: mark.attrs })) : []),
    ],
  }));
  return runs(documentFromJSON(engine.schema, document({ type: "paragraph", content })));
}

// Remove only this span's exact opening and closing tags, never arbitrary HTML or escapes.
function stripSpan(markdown: string, mark: SpanMark): string {
  expect(markdown.split(mark.openTag)).toHaveLength(2);
  expect(markdown.split("</span>")).toHaveLength(2);
  return markdown.replace(mark.openTag, "").replace("</span>", "");
}

function strippedControl(row: SpanCase, unmarked: string): string {
  // Only this row needs an added backslash to stop the closing tag's '<' being escaped.
  return row.name === "backslash-before-close"
    ? unmarked.replace("\\Bravo", "\\\\Bravo")
    : unmarked;
}

function nestedDocument(row: Nested): DocumentJSON {
  const ask = markNamed("dispatchAsk");
  const inner = markNamed(row.inner);
  return document({
    type: "paragraph",
    content: [
      { type: "text", text: row.before, marks: [{ type: ask.mark, attrs: ask.attrs }] },
      {
        type: "text",
        text: row.text,
        marks: [
          { type: ask.mark, attrs: ask.attrs },
          { type: inner.mark, attrs: inner.attrs },
        ],
      },
    ],
  });
}

test("the shared cases cover every serializer escape in plain paragraph text", () => {
  // State.unsafe starts with mdast-util-to-markdown's defaultUnsafe and appends the extensions
  // remark-stringify receives from applySerializerRemarkPlugins. Capture it in a real paragraph,
  // so scope filtering uses the writer's stack, not a second list of constructs or characters.
  const characters = new Set<string>();
  let captured = false;
  applySerializerRemarkPlugins(unified())
    .use(remarkStringify, {
      handlers: {
        text(node, parent, state, info) {
          captured = true;
          const inStack = (scope: Unsafe["inConstruct"]) =>
            (Array.isArray(scope) ? scope : [scope]).some(
              (construct) =>
                construct !== undefined && construct !== null && state.stack.includes(construct)
            );
          for (const pattern of state.unsafe) {
            if (
              (pattern.inConstruct === undefined || inStack(pattern.inConstruct)) &&
              (pattern.notInConstruct === undefined || !inStack(pattern.notInConstruct))
            ) {
              characters.add(pattern.character);
            }
          }
          return defaultHandlers.text(node, parent, state, info);
        },
      },
    })
    .stringify({
      type: "root",
      children: [{ type: "paragraph", children: [{ type: "text", value: "plain" }] }],
    });
  expect(captured).toBe(true);
  expect([...new Set(fixture.cases.map((row) => row.character))].sort()).toEqual(
    [...characters].sort()
  );
  expect(characters.size).toBe(22);
  expect(fixture.cases).toHaveLength(31);
  expect(new Set(fixture.cases.map((row) => row.name)).size).toBe(31);
  expect(fixture.marks.map((mark) => mark.mark)).toEqual([
    "proofAuthored",
    "proofFlagged",
    "proofApproved",
    "proofComment",
    "proofSuggestion",
    "dispatchAsk",
  ]);
});

for (const row of fixture.cases) {
  test(`headless ${row.name}: exact bytes, tag-stripped equality and read-back under all six marks`, () => {
    const control = engine.serializeMarkdown(
      documentFromJSON(engine.schema, document(paragraph(row)))
    );
    expect(control).toBe(row.unmarked);
    expect(runs(engine.parseMarkdown(control))).toEqual(expected(row.unmarkedReading));
    expect(row.rows.map((marked) => marked.mark)).toEqual(fixture.marks.map((mark) => mark.mark));
    expect(row.control).toBe(row.name.startsWith("full-") ? "link" : "literal");
    expect(
      row.reading
        .filter((run) => run.marked)
        .map((run) => run.text)
        .join("")
    ).toBe(row.name === "space-start" ? "Zed" : row.marked);
    for (const marked of row.rows) {
      const mark = markNamed(marked.mark);
      const written = engine.serializeMarkdown(
        documentFromJSON(engine.schema, document(paragraph(row, mark)))
      );
      expect(written, `${row.name}/${mark.mark}`).toBe(marked.markdown);
      expect(stripSpan(written, mark)).toBe(strippedControl(row, control));
      const reading = expected(row.reading, [mark]);
      expect(runs(engine.parseMarkdown(written)), `${row.name}/${mark.mark}`).toEqual(reading);
      if (row.control === "link") {
        expect(row.reading.some((run) => run.marked && run.link)).toBe(true);
        expect(marked.main).toBe(`${row.before}${mark.openTag}${row.marked}</span>${row.after}\n`);
        expect(runs(engine.parseMarkdown(marked.main ?? ""))).toEqual(reading);
      }
      if (row.name === "star" && mark.mark === "proofAuthored") {
        const text = engine.parseMarkdown(written).firstChild?.child(1);
        expect(text?.text).toBe("**Zed**");
        expect(text?.marks.map((held) => held.type.name)).toEqual(["proofAuthored"]);
      }
    }
  });
}

test("live: each input under each mark keeps its escapes and reads back literally or as the same full-address link", async () => {
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const row of fixture.cases) {
        handle.setDocumentJSON(document(paragraph(row)));
        const control = handle.getMarkdown();
        for (const mark of fixture.marks) {
          handle.setDocumentJSON(document(paragraph(row, mark)));
          const written = handle.getMarkdown();
          if (row.name === "space-start") {
            // Unchanged from main: SerializerState lifts the spaces out of the mark, and
            // @milkdown/core's remarkHandlers.text returns the whitespace-only text raw via its
            // whitespace-ending fast path. This is outside the span writer: unlike headless it
            // writes two raw spaces, which read-back trims, while its unmarked control encodes one.
            expect(written).toBe(`  ${mark.openTag}Zed</span>\n`);
            continue;
          }
          // Compare live's own control: its remarkHandlers.text leaves tab-end's tab raw too.
          expect(stripSpan(written, mark), `${row.name}/${mark.mark}`).toBe(
            strippedControl(row, control)
          );
          expect(runs(engine.parseMarkdown(written)), `${row.name}/${mark.mark}`).toEqual(
            expected(row.reading, [mark])
          );
        }
      }
    },
    { blockSchema: serverBlockSchema }
  );
});

test("a proof mark inside an ask writes both spans and restores literal stars in headless and live", async () => {
  const ask = markNamed("dispatchAsk");
  expect(fixture.nested.map((row) => row.inner)).toEqual(["proofAuthored", "proofComment"]);
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const row of fixture.nested) {
        const inner = markNamed(row.inner);
        const tree = nestedDocument(row);
        const headless = engine.serializeMarkdown(documentFromJSON(engine.schema, tree));
        handle.setDocumentJSON(tree);
        for (const written of [headless, handle.getMarkdown()]) {
          expect(written).toBe(row.markdown);
          expect(written).toBe(
            `${ask.openTag}${row.before}${inner.openTag}\\*\\*Zed\\*\\*</span></span>\n`
          );
          expect(runs(engine.parseMarkdown(written))).toEqual(
            runs(documentFromJSON(engine.schema, tree))
          );
        }
      }
    },
    { blockSchema: serverBlockSchema }
  );
});

test("dispatchMarkHandler's stateless proofMarkHandler call writes clean nested spans without state/info", () => {
  const ask = markNamed("dispatchAsk");
  for (const row of fixture.nested) {
    const inner = markNamed(row.inner);
    const node = {
      type: "dispatchMark",
      dispatch: "ask",
      attrs: ask.attrs,
      children: [
        {
          type: "proofMark",
          proof: row.inner === "proofAuthored" ? "authored" : "comment",
          attrs: inner.attrs,
          children: [{ type: "text", value: row.text }],
        },
      ],
    };
    // The stateless inline renderer keeps the fork's bytes, not the mdast writer's escapes.
    expect(dispatchMarkHandler.call({}, node)).toBe(
      `${ask.openTag}${inner.openTag}**Zed**</span></span>`
    );
  }
});

test("the comparison fixtures hold every case's control and six marks, plus unchanged plain/code/ask shapes", async () => {
  const controls = [
    "span-escape-plain-marked",
    "span-escape-code-in-mark",
    "span-escape-ask-in-comment",
  ] as const;
  expect(fixture.comparisonFixtures.map((entry) => entry.name)).toEqual([
    ...fixture.cases.map((row) => `span-escape-${row.name}`),
    ...controls,
  ]);
  for (const row of fixture.cases) {
    const entry = fixture.comparisonFixtures.find(
      (item) => item.name === `span-escape-${row.name}`
    );
    expect(entry?.pm_json.content).toHaveLength(7);
    expect(entry?.rendered_by_milkdown).toBe(
      [row.unmarked, ...row.rows.map((marked) => marked.markdown)].join("\n")
    );
  }
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const entry of fixture.comparisonFixtures) {
        expect(engine.serializeMarkdown(documentFromJSON(engine.schema, entry.pm_json))).toBe(
          entry.rendered_by_milkdown
        );
        if (!(controls as readonly string[]).includes(entry.name)) continue;
        const code = entry.name === "span-escape-code-in-mark";
        const want =
          entry.name === "span-escape-ask-in-comment"
            ? `${markNamed("proofComment").openTag}the quick fox</span>\n`
            : fixture.marks
                .map((mark) => `Alpha ${mark.openTag}${code ? "`**Zed**`" : "Zed"}</span> Bravo\n`)
                .join("\n");
        expect(entry.rendered_by_milkdown).toBe(want);
        handle.setDocumentJSON(entry.pm_json);
        expect(handle.getMarkdown()).toBe(want);
        if (code) {
          const back = engine.parseMarkdown(want);
          back.forEach((paragraph, _offset, index) => {
            const marked = paragraph.child(1);
            expect(marked.text).toBe("**Zed**");
            expect(marked.marks.map((mark) => mark.type.name).sort()).toEqual(
              ["inlineCode", fixture.marks[index].mark].sort()
            );
          });
        }
      }
    },
    { blockSchema: serverBlockSchema }
  );
});
