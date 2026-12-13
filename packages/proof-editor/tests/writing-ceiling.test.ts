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
/** The length of each writing the recording writer made, in order. */
let writings: number[] = [];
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
          writings.push(value.length);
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
      return (writings[0] ?? 0) > kept.length;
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
