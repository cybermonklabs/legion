import { beforeAll, describe, expect, test } from "bun:test";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: () => "b-1" });
});

const SYMBOL_OF_ONE_UNIT = "✅";
const SYMBOL_OF_TWO_UNITS = "🎉";
const LETTER_OF_ONE_UNIT = "中";
const LETTER_OF_TWO_UNITS = "𠀀";

const MARK_DELIMITERS = {
  strong: ["**", "__"],
  emphasis: ["*", "_"],
  strike_through: ["~~"],
} as const;

type MarkName = keyof typeof MARK_DELIMITERS;

const MARK_NAMES = Object.keys(MARK_DELIMITERS) as MarkName[];

interface MarkedWord {
  readonly before: string;
  readonly word: string;
  readonly after: string;
}

function everyPlaceOf(character: string): MarkedWord[] {
  const beside = ["", "a", "a ", ".", "*", "~", character, `a${character}`];
  const edges = ["", '"', character];
  return beside.flatMap((before) =>
    beside.flatMap((after) =>
      edges.flatMap((opening) =>
        edges.map((closing) => ({
          before,
          word: `${opening}b${closing}`,
          after: [...after].reverse().join(""),
        }))
      )
    )
  );
}

function paragraphsOf(texts: readonly string[]): string {
  return texts.map((text) => `${text}\n\n`).join("");
}

function sourcesWith(character: string): string {
  const fences = MARK_NAMES.flatMap((name) => [...MARK_DELIMITERS[name]]);
  return paragraphsOf(
    fences.flatMap((fence) =>
      everyPlaceOf(character).map(
        ({ before, word, after }) => `w ${before}${fence}${word}${fence}${after} w`
      )
    )
  );
}

function documentWith(character: string): DocumentJSON {
  const text = (words: string, mark?: MarkName) =>
    words === ""
      ? []
      : [{ type: "text", text: words, ...(mark ? { marks: [{ type: mark }] } : {}) }];
  const content = MARK_NAMES.flatMap((mark) =>
    everyPlaceOf(character).map(({ before, word, after }) => ({
      type: "paragraph",
      content: [...text(`w ${before}`), ...text(word, mark), ...text(`${after} w`)],
    }))
  );
  return { type: "doc", content };
}

const withoutBlockIds = (document: unknown) =>
  JSON.stringify(document, (key, value) => (key === "blockId" ? undefined : value));
const read = (markdown: string) => withoutBlockIds(engine.parseMarkdown(markdown).toJSON());
const write = (document: DocumentJSON) =>
  engine.serializeMarkdown(documentFromJSON(engine.schema, document));

const BESIDE_AN_EMOJI = [
  "**Done!**🎉",
  '🎉**"Launch"**',
  "*Done!*🎉",
  "~~Done!~~🎉",
  "**Done🎉** a",
  "a **🎉Done**",
  "&#x61;**🎉b** c",
  "&#x61;~~🎉b~~ c",
  '&#x61;~~"b"~~ c',
  "# 🎉**(now)**",
  "| 🎉**(now)** |\n| ----------- |",
];

describe("emoji", () => {
  test.each([
    [SYMBOL_OF_ONE_UNIT, SYMBOL_OF_TWO_UNITS],
    [LETTER_OF_ONE_UNIT, LETTER_OF_TWO_UNITS],
  ])("the editor reads a mark beside %s and beside %s alike", (one, two) => {
    const asIfOneUnit = read(sourcesWith(two)).replaceAll(two, one);
    expect(asIfOneUnit).toBe(read(sourcesWith(one)));
  });

  test("the editor writes a mark beside a symbol of two units as beside one of one unit", () => {
    const written = write(documentWith(SYMBOL_OF_TWO_UNITS));
    expect(written.replaceAll(SYMBOL_OF_TWO_UNITS, SYMBOL_OF_ONE_UNIT)).toBe(
      write(documentWith(SYMBOL_OF_ONE_UNIT))
    );
  });

  test("a marked word beside a symbol reads back as it was held", () => {
    const held = documentWith(SYMBOL_OF_TWO_UNITS);
    const lost = (held.content ?? []).flatMap((paragraph) => {
      const alone = { type: "doc", content: [paragraph] };
      const written = write(alone);
      const document = documentFromJSON(engine.schema, alone).toJSON();
      return read(written) === withoutBlockIds(document) ? [] : [written];
    });
    expect(lost).toEqual([]);
  });

  test("the live editor reads each text beside an emoji as marked and keeps its spelling", async () => {
    await withMarksEditor(
      "",
      ({ handle }) => {
        for (const text of BESIDE_AN_EMOJI) {
          const held = engine.parseMarkdown(text);
          expect(read(text), text).toMatch(/"type":"(?:strong|emphasis|strike_through)"/);
          handle.setDocumentJSON(held.toJSON() as DocumentJSON);
          expect(handle.getMarkdown().trim()).toBe(text);
        }
      },
      { blockSchema: serverBlockSchema }
    );
  });
});

const LISTS_BEFORE_A_BLOCK = [
  ">-\n>+",
  ">-\n>> ",
  ">:::callout{}\n>*\n>~~",
  "> ---\n> 3) a\n> - b",
  "> - a\n> > q",
  "> - a\n>   - b\n> > q",
  "> - a\n> [^n]: k",
  "> - a\n>\n> > q",
  "> - a\n>\n> p",
  "> - a\n>\n>\n> p",
  "> - a\n>\n> - b\n>\n> p",
  "> - a\n>   [^n]: k\n>\n> > q",
  "> :::callout{}\n> - a\n> # h\n> :::",
  "> :::callout{}\n> - > q\n>\n> # h\n> :::",
  "> * - a\n>\n>   p",
  "> * - a\n>   - b\n>\n>   p",
  "> * - a\n>\n>   **h\\\n>   i**\n>   ===",
  "> * - <b>\n>   p",
  "> * - | a |\n>     | - |\n>\n>   | t |\n>   | - |",
  "> [^f]: - a\n>     p",
  "> [^f]: :::callout{}\n>     - a\n>     # h\n>     :::",
  "> * - a\n>\n>   > q",
  "> * w\n>   - a\n>\n>   # h",
  "[^f]: - a\n    > q",
  "[^f]: - a\n\n    > q",
  "> [^f]: - a\n>     > q",
  "> [^f]: - a\n>\n>     p",
  "[^f]: > - a\n    >\n    > p",
];

describe("list in a quote", () => {
  test.each(LISTS_BEFORE_A_BLOCK)("the list in %j keeps its spacing and its words", (text) => {
    const written = write(engine.parseMarkdown(text).toJSON() as DocumentJSON);
    expect(read(written), written).toBe(read(text));
  });

  test("the live editor writes each of them as the headless engine does", async () => {
    await withMarksEditor(
      "",
      ({ handle }) => {
        for (const text of LISTS_BEFORE_A_BLOCK) {
          const held = engine.parseMarkdown(text).toJSON() as DocumentJSON;
          handle.setDocumentJSON(held);
          expect(handle.getMarkdown()).toBe(write(held));
        }
      },
      { blockSchema: serverBlockSchema }
    );
  });
});
