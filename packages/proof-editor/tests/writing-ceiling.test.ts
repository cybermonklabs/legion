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

/** A table of 50 rows behind a header cell holding `header`, and `a` in every other row. */
function table(header: Run[]): DocumentJSON {
  const cell = (type: string, content: Run[]) => ({
    type,
    attrs: { alignment: null, colspan: 1, colwidth: null, rowspan: 1 },
    content: [{ type: "paragraph", content }],
  });
  const rows = Array.from({ length: 49 }, () => ({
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
  const longerFirst = headers()
    .map(table)
    .find((doc) => {
      writings = [];
      const kept = recording.serializeMarkdown(documentFromJSON(recording.schema, doc));
      return (writings[0]?.length ?? 0) > kept.length;
    });
  if (longerFirst === undefined) {
    throw new Error("no header searched writes a first writing longer than the kept one");
  }
  const unbounded = host.call({ op: "write", doc: longerFirst });
  if (!("markdown" in unbounded)) throw new Error(JSON.stringify(unbounded));
  expect(host.call({ op: "write", doc: longerFirst, ceiling: unbounded.markdown.length })).toEqual(
    unbounded
  );
  expect(
    host.call({ op: "write", doc: longerFirst, ceiling: unbounded.markdown.length >> 1 })
  ).toMatchObject({ refusal: { kind: "ceiling" } });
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
