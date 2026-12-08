import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { DocumentJSON } from "../src/document-json.js";
import {
  BLOCK_ID_ATTR,
  createHeadlessProof,
  type HeadlessProofEditor,
} from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

/**
 * pmdoc's testdata/directive-like-text.json, which Go's writer and reader are held to as well
 * (packages/envoy/internal/dispatch/pmdoc/directive_like_text_test.go). Each row puts a text in a
 * block - its context's markdown with the word `PLACE` read and replaced by the text - and gives
 * the bytes each writer writes for that document, so each language reads the other writer's bytes
 * as well as its own.
 *
 * Both readers refuse a paragraph line that, past the whitespace it opens with, reads as a
 * directive: a colon, a character a directive's name can start with and a `{` on the line, a leaf
 * directive, or three colons that open no typed block; Go's reader refuses such a line of a setext
 * heading as well. A text that would be written as such a line is written with that colon
 * escaped, wherever the line starts: a block's first line, a line after a hard break, a line after
 * a no-break space, a line whose `{` stands in a code span after it. A text that reads back as
 * written keeps the bytes it always had: `10:30`, `ratio 3:2`, `at 10:30 {x}`, a line `:30 min`,
 * a quote's later line after a no-break space, a task item's first line, which both readers read
 * from its checkbox (`rejectUnsupportedDirectiveSyntax` in ../src/block-schema.ts).
 */
interface Fixture {
  readonly contexts: Readonly<Record<string, string>>;
  readonly rows: readonly {
    readonly context: string;
    readonly text: string;
    readonly browser: string;
    readonly go: string;
  }[];
  readonly readings: readonly {
    readonly markdown: string;
    readonly refused: boolean;
  }[];
}

const fixture: Fixture = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/directive-like-text.json",
      import.meta.url
    ),
    "utf8"
  )
);

const PLACE = "PLACE";

/** `json` with `text` in place of `PLACE` in each text node that holds it, and how many it changed. */
function placed(json: DocumentJSON, text: string): { json: DocumentJSON; count: number } {
  if (json.type === "text" && json.text?.includes(PLACE)) {
    return { json: { ...json, text: json.text.replace(PLACE, text) }, count: 1 };
  }
  let count = 0;
  const content = json.content?.map((child) => {
    const inner = placed(child, text);
    count += inner.count;
    return inner.json;
  });
  return { json: content === undefined ? json : { ...json, content }, count };
}

/** `json` without its block ids, which each parse mints anew. */
function withoutBlockIds(json: DocumentJSON): DocumentJSON {
  const { [BLOCK_ID_ATTR]: _, ...attrs } = json.attrs ?? {};
  return {
    ...json,
    ...(json.attrs === undefined ? {} : { attrs }),
    ...(json.content === undefined ? {} : { content: json.content.map(withoutBlockIds) }),
  };
}

/** Each row's document: its context read by the engine, with the row's text in place of `PLACE`. */
function rowDocuments(engine: HeadlessProofEditor): ProseMirrorNode[] {
  return fixture.rows.map(({ context, text }) => {
    const markdown = fixture.contexts[context];
    if (markdown === undefined) throw new Error(`no context ${JSON.stringify(context)}`);
    const { json, count } = placed(engine.parseMarkdown(markdown).toJSON() as DocumentJSON, text);
    if (count !== 1) {
      throw new Error(`context ${JSON.stringify(markdown)} holds ${count} texts holding ${PLACE}`);
    }
    return engine.schema.nodeFromJSON(json);
  });
}

function label({ context, text }: Fixture["rows"][number]): string {
  return `${context} / ${JSON.stringify(text)}`;
}

test("directive-like-text.json holds rows and readings", () => {
  expect(fixture.rows.length).toBeGreaterThan(0);
  expect(fixture.readings.length).toBeGreaterThan(0);
});

test("the headless writer writes each row's browser bytes", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const documents = rowDocuments(engine);
  const wrong = fixture.rows.flatMap((row, index) => {
    const written = engine.serializeMarkdown(documents[index]);
    return written === row.browser
      ? []
      : [`${label(row)}: wrote ${JSON.stringify(written)}, want ${JSON.stringify(row.browser)}`];
  });
  expect(wrong).toEqual([]);
});

test("the live editor writes each row's browser bytes", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const documents = rowDocuments(engine);
  const wrong: string[] = [];
  await withMarksEditor(
    "",
    ({ handle }) => {
      fixture.rows.forEach((row, index) => {
        handle.setDocumentJSON(documents[index].toJSON() as DocumentJSON);
        const written = handle.getMarkdown();
        if (written !== row.browser) {
          wrong.push(
            `${label(row)}: wrote ${JSON.stringify(written)}, want ${JSON.stringify(row.browser)}`
          );
        }
      });
    },
    { blockSchema: serverBlockSchema }
  );
  expect(wrong).toEqual([]);
});

test("the strict reader reads each writer's bytes back as the document written", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const documents = rowDocuments(engine);
  const wrong = fixture.rows.flatMap((row, index) => {
    const want = withoutBlockIds(documents[index].toJSON() as DocumentJSON);
    return [
      ["browser", row.browser],
      ["Go", row.go],
    ].flatMap(([writer, markdown]) => {
      let read: DocumentJSON;
      try {
        read = withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON);
      } catch (error) {
        return [`${label(row)}: the ${writer} writer's ${JSON.stringify(markdown)}: ${error}`];
      }
      return Bun.deepEquals(read, want)
        ? []
        : [`${label(row)}: the ${writer} writer's ${JSON.stringify(markdown)} reads otherwise`];
    });
  });
  expect(wrong).toEqual([]);
});

test("the strict reader agrees with Go on each directive-like reading", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const wrong = fixture.readings.flatMap(({ markdown, refused }, index) => {
    let taken = true;
    try {
      engine.parseMarkdown(markdown);
    } catch {
      taken = false;
    }
    return taken === !refused
      ? []
      : [
          `reading ${index + 1}, ${JSON.stringify(markdown)}: ${taken ? "taken" : "refused"}, want refused ${refused}`,
        ];
  });
  expect(wrong).toEqual([]);
});

/**
 * A task item whose checkbox ends its line: the item's text goes on at its next line, which
 * mdast-util-gfm-task-list-item makes the first line of the paragraph's position. Go's reader
 * reads that line from its start, as any later line of the item, and refuses it where it reads as
 * a directive; so did the strict reader at `main`, and so must it still.
 */
const LINES_UNDER_A_CHECKBOX = [
  "- [ ]\n  :0{x}\n",
  "- [ ] \n  :0{x}\n",
  "- [ ]\n  :a{x}\n",
  "- [x]\n  ::1 answers on port 80\n",
  "1. [x]\n   :9{x}\n",
];

test("the strict reader refuses a directive-like line under a task item's checkbox, as Go's reader does", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const taken = LINES_UNDER_A_CHECKBOX.flatMap((markdown) => {
    try {
      engine.parseMarkdown(markdown);
    } catch (error) {
      return /(text|leaf) directives/.test(String(error))
        ? []
        : [`${JSON.stringify(markdown)}: ${error}`];
    }
    return [`${JSON.stringify(markdown)}: taken`];
  });
  expect(taken).toEqual([]);
});
