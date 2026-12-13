/**
 * A write held to a ceiling (../src/writing-ceiling.ts) refuses only the writing it keeps. Beside
 * U+0085 the writer's first writing of a document can be longer than the one it keeps
 * (../src/without-empty-texts.ts), and a table pads every row to it; held to the kept writing's
 * length, that first writing does not fit, and the write still answers the kept writing.
 */
import { beforeAll, expect, test } from "bun:test";
import { defaultHandlers, type Handle } from "mdast-util-to-markdown";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import { createEngineHost } from "../src/engine-host.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { TRIAL_UNITS_PER_INPUT_UNIT } from "../src/writing-ceiling.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

const host = createEngineHost(serverBlockSchema);
/** Each writing the recording writer made, in order, as its root handler answered it. */
let writings: string[] = [];
let recording: HeadlessProofEditor;
beforeAll(async () => {
  await host.ready;
  recording = await createHeadlessProof({
    blockSchema: serverBlockSchema,
    serverChecks: true,
    wrapHandlers: (handlers: Record<string, Handle>) => {
      const root = handlers.root ?? defaultHandlers.root;
      return {
        ...handlers,
        root: (node, parent, state, info) => {
          const value = root(node, parent, state, info);
          writings.push(value);
          return value;
        },
      };
    },
  });
});

type Run = { type: "text"; text: string; marks?: { type: string; attrs?: object }[] };

/** A table of `count` rows behind a header cell holding `header`, and `a` in every other row. */
function table(header: Run[], count = 50): DocumentJSON {
  const cell = (type: string, content: Run[]) => ({
    type,
    attrs: { alignment: null, colspan: 1, colwidth: null, rowspan: 1 },
    content: [{ type: "paragraph", content }],
  });
  const rows = Array.from({ length: count - 1 }, () => ({
    type: "table_row",
    content: [cell("table_cell", [{ type: "text", text: "a" }])],
  }));
  return {
    type: "doc",
    content: [
      {
        type: "table",
        content: [{ type: "table_header_row", content: [cell("table_header", header)] }, ...rows],
      },
    ],
  } as DocumentJSON;
}

/** Headers of a plain word, a run marked beside U+0085, and a run marked after it. */
function headers(): Run[][] {
  const marks = {
    strong: { type: "strong", attrs: { marker: "*" } },
    emphasis: { type: "emphasis", attrs: { marker: "*" } },
    strike: { type: "strike_through" },
  };
  const found: Run[][] = [];
  for (const first of [marks.strong, marks.emphasis]) {
    for (const text of ["a\u0085", "\u0085a"]) {
      for (const second of [marks.emphasis, marks.strong, marks.strike]) {
        for (const after of ["~", "_", "a"]) {
          found.push([
            { type: "text", text: "a" },
            { type: "text", text, marks: [first] },
            { type: "text", text: after, marks: [second] },
          ]);
        }
      }
    }
  }
  return found;
}

test("a write held to the kept writing's length skips a first writing that passes it", () => {
  let seed = 11;
  const next = (below: number) => {
    seed = (Math.imul(seed, 1103515245) + 12345) >>> 0;
    return seed % below;
  };
  const trees = [
    ...headers().map((header) => table(header)),
    ...Array.from({ length: 400 }, () => randomTree(next)),
  ];
  const longerFirst = trees.find((doc) => {
    writings = [];
    const kept = recording.serializeMarkdown(documentFromJSON(recording.schema, doc));
    return (writings[0]?.length ?? 0) >= kept.length;
  });
  if (longerFirst === undefined) {
    throw new Error("no tree searched writes a first writing longer than the kept one");
  }
  const unbounded = host.call({ op: "write", doc: longerFirst });
  if (!("markdown" in unbounded)) throw new Error(JSON.stringify(unbounded));
  // The ceiling counts the root writing, which the line ending after it is not part of.
  const kept = unbounded.markdown.length - 1;
  expect(host.call({ op: "write", doc: longerFirst, ceiling: kept })).toEqual(unbounded);
  expect(host.call({ op: "write", doc: longerFirst, ceiling: kept >> 1 })).toMatchObject({
    refusal: { kind: "ceiling" },
  });
});

test("an image whose escaped reference exceeds the ceiling still writes its fitting plain spelling", () => {
  const picture = {
    type: "image",
    attrs: { src: "u", alt: "x<y>&z_1.png", title: null },
  };
  const para = { type: "paragraph", content: [picture] };
  const cell = (type: string) => ({
    type,
    attrs: { alignment: "none", colspan: 1, rowspan: 1, colwidth: null },
    content: [para],
  });
  for (const block of [
    para,
    {
      type: "table",
      content: [
        { type: "table_header_row", content: [cell("table_header")] },
        ...Array.from({ length: 20 }, () => ({
          type: "table_row",
          content: [cell("table_cell")],
        })),
      ],
    },
  ]) {
    const doc = { type: "doc", content: [block] };
    const unbounded = host.call({ op: "write", doc });
    if (!("markdown" in unbounded)) throw new Error(JSON.stringify(unbounded));
    expect(unbounded.markdown).toContain("![x<y>&z_1.png](u)");
    const ceiling = unbounded.markdown.length - 1;
    expect(host.call({ op: "write", doc, ceiling })).toEqual(unbounded);
    expect(host.call({ op: "write", doc, ceiling: ceiling - 1 })).toMatchObject({
      refusal: { kind: "ceiling" },
    });
  }
});

test("an image reference trial covers the table padding of worst-case escaped labels", () => {
  const tableOf = (alt: string) => {
    const cell = (type: string) => ({
      type,
      attrs: { alignment: "none", colspan: 1, rowspan: 1, colwidth: null },
      content: [
        {
          type: "paragraph",
          content: [{ type: "image", attrs: { src: "u", alt, title: null } }],
        },
      ],
    });
    return {
      type: "doc",
      content: [
        {
          type: "table",
          content: [
            { type: "table_header_row", content: [cell("table_header")] },
            ...Array.from({ length: 20 }, () => ({
              type: "table_row",
              content: [cell("table_cell")],
            })),
          ],
        },
      ],
    };
  };
  for (const [alt, plainKept, least] of [
    ["_".repeat(80), true, 1.5],
    [" \n".repeat(80), false, 5],
  ] as const) {
    const doc = tableOf(alt);
    writings = [];
    recording.serializeMarkdown(documentFromJSON(recording.schema, doc));
    const reference = writings[0];
    const proposed = writings[1];
    if (reference === undefined || proposed === undefined) {
      throw new Error("no image trial was written");
    }
    const ratio = reference.length / proposed.length;
    console.log({
      alt: alt.slice(0, 4),
      reference: reference.length,
      proposed: proposed.length,
      ratio,
    });
    expect(ratio).toBeGreaterThan(least);
    expect(ratio).toBeLessThanOrEqual(9);
    const unbounded = host.call({ op: "write", doc });
    if (!("markdown" in unbounded)) throw new Error(JSON.stringify(unbounded));
    const kept = unbounded.markdown.length - 1;
    expect(kept).toBe(plainKept ? proposed.length : reference.length);
    expect(host.call({ op: "write", doc, ceiling: kept })).toEqual(unbounded);
    expect(host.call({ op: "write", doc, ceiling: kept - 1 })).toMatchObject({
      refusal: { kind: "ceiling" },
    });
  }
});

/** A paragraph, or a 20-row table's header, of runs drawn from `next`: words beside U+0085 and
 *  U+000B under strong, emphasis, strikethrough and links, the marks held with either marker. */
function randomTree(next: (below: number) => number): DocumentJSON {
  const markers = ["*", "_"];
  const marks = [
    () => ({ type: "strong", attrs: { marker: markers[next(2)] } }),
    () => ({ type: "emphasis", attrs: { marker: markers[next(2)] } }),
    () => ({ type: "strike_through" }),
    () => ({ type: "link", attrs: { href: "https://example.test/x", title: null } }),
  ];
  const texts = ["a", "!", "~", "_", "\u0085", "a\u0085", "\u0085a", "\v", "~a", "a~", " "];
  const runs: Run[] = Array.from({ length: 2 + next(6) }, () => {
    const held = marks.filter(() => next(3) === 0).map((mark) => mark());
    const text = texts[next(texts.length)] ?? "a";
    return held.length > 0 ? { type: "text", text, marks: held } : { type: "text", text };
  });
  runs.push({ type: "text", text: "\u0085" });
  if (next(2) === 0) return table(runs);
  return { type: "doc", content: [{ type: "paragraph", content: runs }] } as DocumentJSON;
}

test("held between its writings' lengths, a write answers as the unbounded one where the kept writing fits, else the first writing where it fits, else a refusal", () => {
  let seed = 11;
  const next = (below: number) => {
    seed = (Math.imul(seed, 1103515245) + 12345) >>> 0;
    return seed % below;
  };
  let firstPassed = 0;
  let keptPassed = 0;
  for (let index = 0; index < 400; index += 1) {
    const doc = randomTree(next);
    writings = [];
    recording.serializeMarkdown(documentFromJSON(recording.schema, doc));
    const first = writings[0] ?? "";
    const unbounded = host.call({ op: "write", doc });
    if (!("markdown" in unbounded)) throw new Error(JSON.stringify({ doc, unbounded }));
    // A writing's count is its root handler's answer, without the line ending the writer adds.
    const kept = unbounded.markdown.length - 1;
    const ceilings = new Set<number>();
    for (const writing of writings) ceilings.add(writing.length).add(writing.length - 1);
    ceilings.add(kept).add(kept - 1);
    for (const ceiling of ceilings) {
      if (ceiling < 1) continue;
      const bounded = host.call({ op: "write", doc, ceiling });
      const why = `${JSON.stringify(doc)} within ${ceiling}`;
      if (kept <= ceiling) {
        if (first.length > ceiling) firstPassed += 1;
        expect(bounded, why).toEqual(unbounded);
      } else if (first.length <= ceiling) {
        keptPassed += 1;
        expect("markdown" in bounded && bounded.markdown, why).toBe(`${first}\n`);
      } else {
        expect(bounded, why).toMatchObject({ refusal: { kind: "ceiling" } });
      }
    }
  }
  console.log({ firstPassed, keptPassed });
  expect(firstPassed).toBeGreaterThan(0);
  expect(keptPassed).toBeGreaterThan(0);
});

test("held to a byte cap between its writings' sizes, a write keeps the second writing only where it fits the cap, else the first", () => {
  let seed = 23;
  const next = (below: number) => {
    seed = (Math.imul(seed, 1103515245) + 12345) >>> 0;
    return seed % below;
  };
  const bytes = (markdown: string) => new TextEncoder().encode(markdown).length;
  let firstKept = 0;
  let secondKept = 0;
  for (let index = 0; index < 400; index += 1) {
    const doc = randomTree(next);
    writings = [];
    recording.serializeMarkdown(documentFromJSON(recording.schema, doc));
    const unbounded = host.call({ op: "write", doc });
    if (!("markdown" in unbounded)) throw new Error(JSON.stringify({ doc, unbounded }));
    const first = `${writings[0] ?? ""}\n`;
    const second = unbounded.markdown;
    const caps = new Set([bytes(second), bytes(second) - 1, bytes(first), bytes(first) - 1]);
    caps.add((bytes(first) + bytes(second)) >> 1);
    for (const cap of caps) {
      if (cap < 1) continue;
      const bounded = host.call({ op: "write", doc, cap });
      const why = `${JSON.stringify(doc)} within ${cap} bytes`;
      if (second === first || bytes(second) <= cap) {
        if (second !== first) secondKept += 1;
        expect(bounded, why).toEqual(unbounded);
      } else {
        firstKept += 1;
        expect("markdown" in bounded && bounded.markdown, why).toBe(first);
      }
    }
  }
  console.log({ secondKept, firstKept });
  expect(secondKept).toBeGreaterThan(0);
  expect(firstKept).toBeGreaterThan(0);
});

/** Trees whose write, held to a ceiling between its writings' lengths, once answered a spelling the
 *  unbounded writer never reaches: a textblock's standalone trial stopped at the document's ceiling
 *  and let a later candidate in. Each trial now runs to its own bound, so each answers as the
 *  unbounded writer's choice does: its first writing where only the second passes the ceiling, and
 *  a refusal where the writing kept passes it. */
const STOPPED_TRIALS: readonly {
  name: string;
  ceiling: number;
  doc: DocumentJSON;
  first: number;
  kept: number;
  answer: "first" | "refusal";
}[] = [
  {
    name: "a second writing past the ceiling keeps the first",
    ceiling: 73,
    doc: {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            {
              type: "text",
              text: "_",
              marks: [{ type: "link", attrs: { href: "https://example.test/x", title: null } }],
            },
            {
              type: "text",
              text: "a\u0085",
              marks: [{ type: "emphasis", attrs: { marker: "_" } }],
            },
            {
              type: "text",
              text: "~",
              marks: [
                { type: "strong", attrs: { marker: "_" } },
                { type: "emphasis", attrs: { marker: "*" } },
              ],
            },
            {
              type: "text",
              text: "a",
              marks: [
                { type: "strong", attrs: { marker: "*" } },
                { type: "link", attrs: { href: "https://example.test/x", title: null } },
              ],
            },
            { type: "text", text: "a\u0085" },
            { type: "text", text: "\u0085" },
          ],
        },
      ],
    },
    first: 64,
    kept: 74,
    answer: "first",
  },
  {
    name: "a first writing past the ceiling that reads back is refused",
    ceiling: 99,
    doc: {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            {
              type: "text",
              text: " ",
              marks: [{ type: "link", attrs: { href: "https://example.test/x", title: null } }],
            },
            {
              type: "text",
              text: "\u0085a",
              marks: [{ type: "emphasis", attrs: { marker: "*" } }, { type: "strike_through" }],
            },
            {
              type: "text",
              text: "a\u0085",
              marks: [
                { type: "strong", attrs: { marker: "*" } },
                { type: "emphasis", attrs: { marker: "_" } },
                { type: "strike_through" },
                { type: "link", attrs: { href: "https://example.test/x", title: null } },
              ],
            },
            {
              type: "text",
              text: "~",
              marks: [
                { type: "strong", attrs: { marker: "_" } },
                { type: "link", attrs: { href: "https://example.test/x", title: null } },
              ],
            },
            { type: "text", text: "\u0085" },
          ],
        },
      ],
    },
    first: 100,
    kept: 100,
    answer: "refusal",
  },
  {
    name: "both writings past the ceiling are refused",
    ceiling: 55,
    doc: {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            {
              type: "text",
              text: "~",
              marks: [{ type: "link", attrs: { href: "https://example.test/x", title: null } }],
            },
            { type: "text", text: "a\u0085", marks: [{ type: "strong", attrs: { marker: "_" } }] },
            { type: "text", text: "~a", marks: [{ type: "emphasis", attrs: { marker: "_" } }] },
            {
              type: "text",
              text: "_",
              marks: [
                { type: "strong", attrs: { marker: "_" } },
                { type: "emphasis", attrs: { marker: "*" } },
              ],
            },
            { type: "text", text: "\u0085a" },
            { type: "text", text: "\u0085", marks: [{ type: "strong", attrs: { marker: "_" } }] },
            { type: "text", text: "\u0085", marks: [{ type: "strong", attrs: { marker: "_" } }] },
            { type: "text", text: "\u0085" },
          ],
        },
      ],
    },
    first: 61,
    kept: 60,
    answer: "refusal",
  },
];

for (const row of STOPPED_TRIALS) {
  test(`held to a ceiling between its writings, ${row.name}`, () => {
    writings = [];
    recording.serializeMarkdown(documentFromJSON(recording.schema, row.doc));
    const first = writings[0] ?? "";
    const unbounded = host.call({ op: "write", doc: row.doc });
    if (!("markdown" in unbounded)) throw new Error(JSON.stringify(unbounded));
    expect([first.length, unbounded.markdown.length - 1]).toEqual([row.first, row.kept]);
    const bounded = host.call({ op: "write", doc: row.doc, ceiling: row.ceiling });
    if (row.answer === "first") expect(bounded).toMatchObject({ markdown: `${first}\n` });
    else expect(bounded).toMatchObject({ refusal: { kind: "ceiling" } });
  });
}

/** One paragraph of `count` copies of `runs`. */
function paragraph(runs: Run[], count: number): DocumentJSON {
  const content = Array.from({ length: count }, () => runs).flat();
  return { type: "doc", content: [{ type: "paragraph", content }] } as DocumentJSON;
}

test("standalone trials stay within their bound", () => {
  const strong = { type: "strong", attrs: { marker: "*" } };
  const emphasis = { type: "emphasis", attrs: { marker: "_" } };
  const strike = { type: "strike_through" };
  const link = { type: "link", attrs: { href: "<a b>(c)\\", title: '"\r"' } };
  const code = { type: "inlineCode" };
  const shapes: Record<string, DocumentJSON> = {
    "carriage returns": paragraph([{ type: "text", text: "\r" }], 200),
    "spaces opening lines": paragraph([{ type: "text", text: "a\n " }], 200),
    "four-hex-digit references after backslashes": paragraph(
      [
        { type: "text", text: "Zed\\\u3000", marks: [strong] },
        { type: "text", text: "\u0085" },
      ],
      200
    ),
    "punctuation runs beside wide spaces": paragraph(
      [
        { type: "text", text: "!", marks: [strong] },
        { type: "text", text: "\u3000" },
      ],
      200
    ),
    "backslashes before referenced characters": paragraph(
      [
        { type: "text", text: "\\" },
        { type: "text", text: "!", marks: [emphasis] },
      ],
      200
    ),
    "astral characters beside runs": paragraph(
      [
        { type: "text", text: "\u{1F600}" },
        { type: "text", text: "!", marks: [strong] },
      ],
      200
    ),
    "every mark on each character beside U+0085": paragraph(
      [
        { type: "text", text: "\u0085", marks: [strong, emphasis, strike] },
        { type: "text", text: "_", marks: [strong] },
      ],
      200
    ),
    "links of escaped addresses and titles": paragraph(
      [
        { type: "text", text: "a", marks: [link] },
        { type: "text", text: "\u0085" },
      ],
      200
    ),
    "code of backtick runs": paragraph(
      [
        { type: "text", text: "`".repeat(1_000), marks: [code] },
        { type: "text", text: "\u0085", marks: [strong] },
      ],
      20
    ),
  };
  const ratios: Record<string, number> = {};
  for (const [name, doc] of Object.entries(shapes)) {
    writings = [];
    const markdown = recording.serializeMarkdown(documentFromJSON(recording.schema, doc));
    const input = JSON.stringify(doc).length;
    const longest = Math.max(...writings.map((writing) => writing.length)) + 1;
    ratios[name] = longest / input;
    expect(longest, name).toBeLessThanOrEqual(TRIAL_UNITS_PER_INPUT_UNIT * input + 1);
    expect(
      host.call({ op: "write", doc, ceiling: TRIAL_UNITS_PER_INPUT_UNIT * input + 1 }),
      name
    ).toMatchObject({ markdown });
  }
  console.log(ratios);
});

/** Pairs of an emphasis held with `_` over `a` and U+0085, then `~` under a strong held with `_`
 *  and an emphasis held with `*`. The first writing drops the marks whose runs cannot stand beside
 *  U+0085; the engine reads them as held, so the writer keeps a second writing about three times
 *  as long. pmdoc's render_built_tree_test.go builds the same pairs. */
function nextLineRuns(pairs: number): Run[] {
  const pair: Run[] = [
    { type: "text", text: "a\u0085", marks: [{ type: "emphasis", attrs: { marker: "_" } }] },
    {
      type: "text",
      text: "~",
      marks: [
        { type: "strong", attrs: { marker: "_" } },
        { type: "emphasis", attrs: { marker: "*" } },
      ],
    },
  ];
  return Array.from({ length: pairs }, () => pair).flat();
}

const DOCUMENT_BYTES = 1 << 20;
const BUILT_TREE_CEILING = (DOCUMENT_BYTES * 9) / 4;
const utf8Bytes = (markdown: string) => new TextEncoder().encode(markdown).length;

test("a second writing more than 9/4 the first, within the cap, is the writing kept", () => {
  const doc = paragraph(nextLineRuns(100), 1);
  writings = [];
  const kept = recording.serializeMarkdown(documentFromJSON(recording.schema, doc));
  const first = `${writings[0] ?? ""}\n`;
  expect(kept).not.toBe(first);
  expect(4 * kept.length).toBeGreaterThan(9 * first.length);
  expect(
    host.call({ op: "write", doc, ceiling: BUILT_TREE_CEILING, cap: DOCUMENT_BYTES })
  ).toMatchObject({ markdown: kept });
});

test("a table whose second writing passes the cap answers its first, within the ceiling or past it", () => {
  for (const [rows, pastCeiling] of [
    [1_500, false],
    [2_400, true],
  ] as const) {
    const doc = table(nextLineRuns(100), rows);
    writings = [];
    const kept = recording.serializeMarkdown(documentFromJSON(recording.schema, doc));
    const first = `${writings[0] ?? ""}\n`;
    expect(utf8Bytes(first), `${rows} rows`).toBeLessThanOrEqual(DOCUMENT_BYTES);
    expect(utf8Bytes(kept), `${rows} rows`).toBeGreaterThan(DOCUMENT_BYTES);
    expect(kept.length - 1 > BUILT_TREE_CEILING, `${rows} rows`).toBe(pastCeiling);
    expect(
      host.call({ op: "write", doc, ceiling: BUILT_TREE_CEILING, cap: DOCUMENT_BYTES }),
      `${rows} rows`
    ).toMatchObject({ markdown: first });
  }
});
