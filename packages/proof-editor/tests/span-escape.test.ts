import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { defaultHandlers, type Unsafe } from "mdast-util-to-markdown";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import { dispatchMarkHandler } from "../src/dispatch-marks";
import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { mathCreatable } from "../src/math";
import { applySerializerRemarkPlugins } from "../src/remark-plugins";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

interface SpanMark {
  readonly mark: string;
  readonly attrs: Record<string, string>;
  readonly openTag: string;
  readonly goReadsAs: "html" | "mark";
}
// A run a reader reads back: its text, whether it carries the span's mark, and its other marks as
// ProseMirror mark JSON with every attribute (a link's href and title, a strong's marker).
interface Reading {
  readonly text: string;
  readonly marked?: boolean;
  readonly marks?: readonly DocumentMarkJSON[];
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
// A paragraph wholly under the span whose middle run holds a link, a code span or a strong: before,
// inner and after are its three runs, and each row's bytes are the head's headless writing.
interface Shape {
  readonly name: string;
  readonly before: string;
  readonly inner: { readonly text: string; readonly marks: readonly DocumentMarkJSON[] };
  readonly after: string;
  readonly unmarked: string;
  readonly unmarkedReading: readonly Reading[];
  readonly reading: readonly Reading[];
  readonly rows: readonly { readonly mark: string; readonly markdown: string }[];
}

// Shared with span_escape_test.go: exact headless bytes and both readers' expected text, span
// attributes and other marks. The comparison entries are ordinary {name, pm_json} writer fixtures,
// outside testdata/corpus so adding them changes no existing corpus entry or generated golden.
// The contexts, read here and by the comparison alone, are paragraphs whose text right before the
// span ends in a character that the unmarked control escapes only by the character after it; each
// of their rows also holds main's headless bytes.
const fixture: {
  readonly marks: readonly SpanMark[];
  readonly cases: readonly SpanCase[];
  readonly nested: readonly Nested[];
  readonly shapes: readonly Shape[];
  readonly contexts: readonly SpanCase[];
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
      ...(run.marks ?? []),
      ...(run.marked ? spanMarks.map((mark) => ({ type: mark.mark, attrs: mark.attrs })) : []),
    ],
  }));
  return runs(documentFromJSON(engine.schema, document({ type: "paragraph", content })));
}

// `reading` with the span's mark taken off: each run keeps its other marks, and adjacent runs that
// then hold the same marks are one run, as a reader reads them.
function withoutSpan(reading: readonly Reading[]): readonly Reading[] {
  const out: Reading[] = [];
  for (const { text, marks } of reading) {
    const last = out.at(-1);
    if (last !== undefined && isDeepStrictEqual(last.marks ?? [], marks ?? [])) {
      out[out.length - 1] = { ...last, text: last.text + text };
    } else {
      out.push(marks === undefined ? { text } : { text, marks });
    }
  }
  return out;
}

// The bytes before this span's exact opening tag, between its tags, and after its closing tag; only
// those exact tags cut it, never other HTML or escapes.
function cutAtSpan(markdown: string, mark: SpanMark) {
  expect(markdown.split(mark.openTag)).toHaveLength(2);
  expect(markdown.split("</span>")).toHaveLength(2);
  const [before, rest] = markdown.split(mark.openTag);
  const [inside, after] = rest.split("</span>");
  return { before, inside, after };
}

// The bytes `control`, the row's unmarked paragraph, writes for the span's words in place: the
// words are the marked runs of the row's reading, and the runs before them give where they start.
// Each unit of the control stands for one character: a backslash escape of ASCII punctuation, a
// numeric character reference, or the character as it is. The units are read up to the words'
// start and then across the words. Inside the span, a backslash that ends those bytes by an odd
// run takes one more, so that it does not escape the closing tag's `<`: the one byte the span may
// add to its words.
function controlInside(row: SpanCase, control: string): string {
  const first = row.reading.findIndex((run) => run.marked);
  const start = row.reading
    .slice(0, first)
    .map((run) => run.text)
    .join("");
  const words = row.reading
    .filter((run) => run.marked)
    .map((run) => run.text)
    .join("");
  let at = 0;
  let read = "";
  const readUpTo = (length: number) => {
    while (read.length < length && at < control.length) {
      const reference = /^&#(?:x([0-9a-f]+)|([0-9]+));/i.exec(control.slice(at));
      if (control[at] === "\\" && /[!-/:-@[-`{-~]/.test(control[at + 1] ?? "")) {
        read += control[at + 1];
        at += 2;
      } else if (reference) {
        read += String.fromCodePoint(
          reference[1] ? Number.parseInt(reference[1], 16) : Number(reference[2])
        );
        at += reference[0].length;
      } else {
        read += control[at];
        at += 1;
      }
    }
  };
  readUpTo(start.length);
  expect(read, row.name).toBe(start);
  const from = at;
  readUpTo(start.length + words.length);
  expect(read, row.name).toBe(start + words);
  const bytes = control.slice(from, at);
  const backslashes = bytes.length - bytes.replace(/\\+$/, "").length;
  return backslashes % 2 === 1 ? `${bytes}\\` : bytes;
}

function shapeParagraph(shape: Shape, mark?: SpanMark): DocumentJSON {
  const span = mark ? [{ type: mark.mark, attrs: mark.attrs }] : [];
  return {
    type: "paragraph",
    content: [
      { type: "text", text: shape.before, marks: span },
      { type: "text", text: shape.inner.text, marks: [...shape.inner.marks, ...span] },
      { type: "text", text: shape.after, marks: span },
    ],
  };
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
  // so scope filtering uses the writer's stack, not a second list of constructs or characters,
  // in the grammar the engine above writes in: the one its block schema lets it create.
  const characters = new Set<string>();
  let captured = false;
  applySerializerRemarkPlugins(unified(), { math: mathCreatable(serverBlockSchema) })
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

test("the shared shapes are the nine marks a span-written paragraph holds in its middle run", () => {
  expect(fixture.shapes.map((shape) => shape.name)).toEqual([
    "link-web-words",
    "link-email-words",
    "link-title",
    "link-space",
    "link-paren",
    "code-backtick",
    "code-edge-spaces",
    "code-two-backticks",
    "strong-punct",
  ]);
});

// In each context the unmarked control escapes the last character of the text before the span,
// for the character after it, while each marked row writes that text as main does, which sees the
// span's opening tag after it.
test("the shared contexts end the text before the span in a character escaped only by the next", () => {
  expect(fixture.contexts.map((row) => row.name)).toEqual([
    "context-amp",
    "context-colon",
    "context-lt",
  ]);
  for (const row of fixture.contexts) {
    expect(row.before.endsWith(row.character), row.name).toBe(true);
    expect(row.unmarked.startsWith(row.before), row.name).toBe(false);
    for (const marked of row.rows) {
      expect(marked.main?.startsWith(`${row.before}<span `), row.name).toBe(true);
    }
  }
});

// Each marked row reads back as its unmarked control does with the span's mark added: taking the
// span's mark off the marked reading leaves the control's reading, the same texts, links, link
// titles and formatting marks.
test("each case, shape and context reads back under a span as its unmarked control does, plus the span's mark", () => {
  for (const row of [...fixture.cases, ...fixture.shapes, ...fixture.contexts]) {
    expect(withoutSpan(row.reading), row.name).toEqual(row.unmarkedReading);
  }
});

for (const row of [...fixture.cases, ...fixture.contexts]) {
  test(`headless ${row.name}: exact bytes, the control's bytes inside the span, main's outside it where recorded, and read-back under all six marks`, () => {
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
      const cut = cutAtSpan(written, mark);
      expect(cut.inside, `${row.name}/${mark.mark}`).toBe(controlInside(row, control));
      if (marked.main !== undefined) {
        const atMain = cutAtSpan(marked.main, mark);
        expect([cut.before, cut.after], `${row.name}/${mark.mark}`).toEqual([
          atMain.before,
          atMain.after,
        ]);
      }
      const reading = expected(row.reading, [mark]);
      expect(runs(engine.parseMarkdown(written)), `${row.name}/${mark.mark}`).toEqual(reading);
      if (row.control === "link") {
        expect(
          row.reading.some((run) => run.marked && run.marks?.some((held) => held.type === "link"))
        ).toBe(true);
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

for (const shape of fixture.shapes) {
  test(`headless shape ${shape.name}: the span holds the unmarked bytes and reads back as them plus the mark`, () => {
    const unmarked = document(shapeParagraph(shape));
    const control = engine.serializeMarkdown(documentFromJSON(engine.schema, unmarked));
    expect(control).toBe(shape.unmarked);
    expect(runs(engine.parseMarkdown(control))).toEqual(expected(shape.unmarkedReading));
    expect(expected(shape.unmarkedReading)).toEqual(
      runs(documentFromJSON(engine.schema, unmarked))
    );
    expect(shape.rows.map((row) => row.mark)).toEqual(fixture.marks.map((mark) => mark.mark));
    for (const row of shape.rows) {
      const mark = markNamed(row.mark);
      const marked = document(shapeParagraph(shape, mark));
      const written = engine.serializeMarkdown(documentFromJSON(engine.schema, marked));
      expect(written, `${shape.name}/${mark.mark}`).toBe(row.markdown);
      expect(cutAtSpan(written, mark), `${shape.name}/${mark.mark}`).toEqual({
        before: "",
        inside: control.slice(0, -1),
        after: "\n",
      });
      const reading = expected(shape.reading, [mark]);
      expect(runs(engine.parseMarkdown(written)), `${shape.name}/${mark.mark}`).toEqual(reading);
      expect(reading).toEqual(runs(documentFromJSON(engine.schema, marked)));
    }
  });
}

test("live: each input under each mark keeps its escapes and reads back literally or as the same full-address link", async () => {
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const row of [...fixture.cases, ...fixture.contexts]) {
        handle.setDocumentJSON(document(paragraph(row)));
        const control = handle.getMarkdown();
        for (const marked of row.rows) {
          const mark = markNamed(marked.mark);
          handle.setDocumentJSON(document(paragraph(row, mark)));
          const written = handle.getMarkdown();
          const label = `${row.name}/${mark.mark}`;
          const cut = cutAtSpan(written, mark);
          // Compare live's own control: its remarkHandlers.text leaves tab-end's tab raw too.
          expect(cut.inside, label).toBe(controlInside(row, control));
          // Outside the span live writes the headless writer's bytes. Milkdown moves whitespace at
          // the edges of a mark's text out of the mark, and the shared text handler
          // (src/markdown-writer-options.ts) writes a text of whitespace alone at the paragraph's
          // start as the headless writer does, so it reads back.
          const headless = cutAtSpan(marked.markdown, mark);
          expect([cut.before, cut.after], label).toEqual([headless.before, headless.after]);
          expect(runs(engine.parseMarkdown(written)), label).toEqual(expected(row.reading, [mark]));
        }
      }
    },
    { blockSchema: serverBlockSchema }
  );
});

test("live: each shape under each mark holds live's unmarked bytes and reads back as them plus the mark", async () => {
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const shape of fixture.shapes) {
        handle.setDocumentJSON(document(shapeParagraph(shape)));
        const control = handle.getMarkdown();
        // Live writes the unmarked paragraph as headless does, but for strong-punct: @milkdown/core's
        // remarkHandlers (a text handler given `encode: []`, a strong handler of its own) write the
        // `a` before `**` raw where headless encodes it as `&#x61;`, and a `**` between a letter and
        // punctuation opens no strong, so live's own unmarked paragraph reads back as literal text.
        // That is outside the span writer, which still writes live's unmarked bytes inside the span.
        expect(control, shape.name).toBe(
          shape.name === "strong-punct" ? "see a**!Zed** here\n" : shape.unmarked
        );
        const controlReading = runs(engine.parseMarkdown(control)).map(({ text, marks }) => ({
          text: text ?? "",
          marked: true,
          marks,
        }));
        for (const mark of fixture.marks) {
          handle.setDocumentJSON(document(shapeParagraph(shape, mark)));
          const written = handle.getMarkdown();
          const back = runs(engine.parseMarkdown(written));
          expect(cutAtSpan(written, mark), `${shape.name}/${mark.mark}`).toEqual({
            before: "",
            inside: control.slice(0, -1),
            after: "\n",
          });
          expect(back, `${shape.name}/${mark.mark}`).toEqual(expected(controlReading, [mark]));
          if (control === shape.unmarked) {
            expect(back, `${shape.name}/${mark.mark}`).toEqual(expected(shape.reading, [mark]));
          }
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

// An ask whose own words hold a titled link or an edge-spaced code span, then a proof mark's words
// inside the ask, then more of the ask's own words: main's ask writer drops the title and the edge
// spaces there. The ask's words, the inner span's included, take the bytes the paragraph without
// the marks takes, and each reader reads the inner span over its own words alone.
test("an ask's titled link or edge-spaced code beside a proof mark inside it keeps its bytes, and the inner span its words", async () => {
  const ask = markNamed("dispatchAsk");
  const spanMarks = new Set(fixture.marks.map((mark) => mark.mark));
  const entries = fixture.comparisonFixtures.filter((entry) =>
    entry.name.startsWith("span-escape-nested-")
  );
  expect(entries.map((entry) => entry.name)).toEqual([
    "span-escape-nested-link-title",
    "span-escape-nested-code-edge-spaces",
  ]);
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const entry of entries) {
        expect(entry.pm_json.content, entry.name).toHaveLength(2);
        for (const block of entry.pm_json.content ?? []) {
          const tree = document(block);
          const unmarked = document({
            ...block,
            content: block.content?.map((text) => ({
              ...text,
              marks: text.marks?.filter((mark) => !spanMarks.has(mark.type)),
            })),
          });
          const innerName = block.content
            ?.flatMap((text) => text.marks ?? [])
            .find((mark) => spanMarks.has(mark.type) && mark.type !== ask.mark)?.type;
          const inner = markNamed(innerName ?? "");
          handle.setDocumentJSON(unmarked);
          const liveControl = handle.getMarkdown();
          handle.setDocumentJSON(tree);
          const writings = [
            [
              engine.serializeMarkdown(documentFromJSON(engine.schema, tree)),
              engine.serializeMarkdown(documentFromJSON(engine.schema, unmarked)),
            ],
            [handle.getMarkdown(), liveControl],
          ];
          for (const [written, control] of writings) {
            const label = `${entry.name}/${inner.mark}`;
            // Nothing outside the ask's span; inside it, the inner span's two tags around words.
            expect(written.startsWith(ask.openTag) && written.endsWith("</span>\n"), label).toBe(
              true
            );
            const inside = written.slice(ask.openTag.length, -"</span>\n".length);
            expect(inside.split(inner.openTag), label).toHaveLength(2);
            expect(inside.split("</span>"), label).toHaveLength(2);
            expect(inside.replace(inner.openTag, "").replace("</span>", ""), label).toBe(
              control.slice(0, -1)
            );
            expect(runs(engine.parseMarkdown(written)), label).toEqual(
              runs(documentFromJSON(engine.schema, tree))
            );
          }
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

test("the comparison fixtures hold every case's, shape's and context's control and six marks, unchanged plain/code/ask shapes, width-sized table and setext shapes and two authors' adjacent spans", async () => {
  const controls = [
    "span-escape-plain-marked",
    "span-escape-code-in-mark",
    "span-escape-ask-in-comment",
  ] as const;
  const setext = [
    "span-escape-setext-underline",
    "span-escape-setext-underline-alpha-bravo",
    "span-escape-setext-underline-short-last-line",
  ];
  expect(fixture.comparisonFixtures.map((entry) => entry.name)).toEqual([
    ...fixture.cases.map((row) => `span-escape-${row.name}`),
    ...controls,
    ...fixture.shapes.map((shape) => `span-escape-shape-${shape.name}`),
    ...fixture.contexts.map((row) => `span-escape-${row.name}`),
    "span-escape-nested-link-title",
    "span-escape-nested-code-edge-spaces",
    "span-escape-table-column",
    ...setext,
    "span-escape-adjacent-authors",
  ]);
  // The bytes outside a span that the writer sizes from the span's written width: a table padded
  // to its widest cell, the span's row, and setext underlines as long as their heading's last line.
  const written = (name: string) =>
    fixture.comparisonFixtures.find((entry) => entry.name === name)?.rendered_by_milkdown ?? "";
  const table = written("span-escape-table-column").split("\n");
  expect(table).toHaveLength(5);
  expect(table[1]).toMatch(/^\| -+ \|$/);
  expect(table[2]).toEndWith("</span> |");
  expect(new Set(table.slice(0, 4).map((row) => row.length)).size).toBe(1);
  for (const name of setext) {
    const lines = written(name).split("\n");
    expect(lines.at(-1)).toBe("");
    expect(lines.at(-2)).toMatch(/^=+$/);
    expect(lines.at(-2)?.length).toBe(lines.at(-3)?.length);
  }
  for (const row of [...fixture.cases, ...fixture.contexts]) {
    const entry = fixture.comparisonFixtures.find(
      (item) => item.name === `span-escape-${row.name}`
    );
    expect(entry?.pm_json.content).toHaveLength(7);
    expect(entry?.rendered_by_milkdown).toBe(
      [row.unmarked, ...row.rows.map((marked) => marked.markdown)].join("\n")
    );
  }
  for (const shape of fixture.shapes) {
    const entry = fixture.comparisonFixtures.find(
      (item) => item.name === `span-escape-shape-${shape.name}`
    );
    const paragraphs = [
      shapeParagraph(shape),
      ...fixture.marks.map((mark) => shapeParagraph(shape, mark)),
    ];
    expect(entry?.pm_json.content).toHaveLength(7);
    entry?.pm_json.content?.forEach((block, index) => {
      expect(runs(documentFromJSON(engine.schema, document(block)))).toEqual(
        runs(documentFromJSON(engine.schema, document(paragraphs[index])))
      );
    });
    expect(entry?.rendered_by_milkdown).toBe(
      [shape.unmarked, ...shape.rows.map((row) => row.markdown)].join("\n")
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

// The comparison fixture span-escape-space-start is one document: the paragraph `  Zed` unmarked,
// then under each span mark in the fixture's order. Both writers write the whole document, and the
// engine reads each paragraph back as the case space-start gives it: the unmarked one as `  Zed`,
// and each marked one as both spaces unmarked, which Milkdown moved out of the span, then `Zed`
// under the span's mark with every attribute.
test("span-space whole document: headless and live keep each paragraph's two spaces and each span's mark on Zed", async () => {
  const row = fixture.cases.find((item) => item.name === "space-start");
  const entry = fixture.comparisonFixtures.find((item) => item.name === "span-escape-space-start");
  if (row === undefined || entry === undefined) {
    throw new Error("no case space-start or comparison fixture span-escape-space-start");
  }
  const paragraphs = [paragraph(row), ...fixture.marks.map((mark) => paragraph(row, mark))];
  const labels = ["unmarked", ...fixture.marks.map((mark) => mark.mark)];
  expect(entry.pm_json.content).toHaveLength(paragraphs.length);
  entry.pm_json.content?.forEach((block, index) => {
    expect(runs(documentFromJSON(engine.schema, document(block))), labels[index]).toEqual(
      runs(documentFromJSON(engine.schema, document(paragraphs[index])))
    );
  });
  const want = [
    expected(row.unmarkedReading),
    ...fixture.marks.map((mark) => expected(row.reading, [mark])),
  ];
  // The engine reads back each paragraph that writer wrote as want gives it; runs reads a
  // document of one paragraph, so each paragraph is compared as a document of its own.
  const readsBack = (writer: string, written: string) => {
    const back = engine.parseMarkdown(written);
    expect(back.childCount, writer).toBe(want.length);
    back.forEach((block, _offset, index) => {
      const label = `${writer}/${labels[index]}`;
      expect(runs(back.type.create(null, block)), label).toEqual(want[index]);
    });
  };
  const headless = engine.serializeMarkdown(documentFromJSON(engine.schema, entry.pm_json));
  expect(headless).toBe(entry.rendered_by_milkdown);
  readsBack("headless", headless);
  await withMarksEditor(
    "",
    ({ handle }) => {
      handle.setDocumentJSON(entry.pm_json);
      readsBack("live", handle.getMarkdown());
    },
    { blockSchema: serverBlockSchema }
  );
});
