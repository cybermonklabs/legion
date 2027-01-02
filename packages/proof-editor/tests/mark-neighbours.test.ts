import { beforeAll, describe, expect, test } from "bun:test";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: () => "b-1" });
});

type Mark = { readonly type: string; readonly attrs?: Record<string, unknown> };

const withoutBlockIds = (document: unknown) =>
  JSON.stringify(document, (key, value) => (key === "blockId" ? undefined : value));
const held = (document: DocumentJSON) =>
  withoutBlockIds(documentFromJSON(engine.schema, document).toJSON());
const read = (markdown: string) => withoutBlockIds(engine.parseMarkdown(markdown).toJSON());
const parsed = (markdown: string) => engine.parseMarkdown(markdown).toJSON() as DocumentJSON;

async function onThePage(write: (written: (document: DocumentJSON) => string) => void) {
  await withMarksEditor(
    "",
    ({ handle }) =>
      write((document) => {
        handle.setDocumentJSON(document);
        const page = handle.getMarkdown();
        expect(page).toBe(engine.serializeMarkdown(documentFromJSON(engine.schema, document)));
        return page;
      }),
    { blockSchema: serverBlockSchema }
  );
}

const words = (text: string, ...marks: Mark[]) =>
  text === "" ? [] : [{ type: "text", text, ...(marks.length > 0 ? { marks } : {}) }];
const documentOf = (paragraphs: readonly (readonly unknown[])[]) =>
  ({
    type: "doc",
    content: paragraphs.map((content) => ({ type: "paragraph", content })),
  }) as DocumentJSON;

const product = <A, B>(left: readonly A[], right: readonly B[]) =>
  left.flatMap((a) => right.map((b) => [a, b] as const));

const MARKS: readonly Mark[] = [
  { type: "strong" },
  { type: "emphasis" },
  { type: "strike_through" },
  { type: "inlineCode" },
  { type: "link", attrs: { href: "u" } },
];
const HALF_A_CHARACTER = /\p{Surrogate}|&#x[dD][89a-fA-F][\da-fA-F]{2};/u;

test.each(["🎉", "😀", "✅", "𠀀", "é"])(
  "%s beside a mark is kept whole, and the mark too",
  async (character) => {
    const sides = [
      [character, " z"],
      [`\\${character}`, " z"],
      ["w ", character],
    ] as const;
    const ends = [words(" z"), [...words(" # z "), ...words("y", { type: "strong" })]];
    const paragraphs = product(product(MARKS, ["b", '"b"']), product(sides, ends)).map(
      ([[mark, inside], [[before, after], end]]) => [
        ...words(before),
        ...words(inside, mark),
        ...words(after),
        ...end,
      ]
    );
    await onThePage((written) => {
      const wrong = paragraphs.flatMap((paragraph) => {
        const document = documentOf([paragraph]);
        const text = written(document);
        return read(text) === held(document) && !HALF_A_CHARACTER.test(text) ? [] : [text];
      });
      expect(wrong).toEqual([]);
    });
  }
);

const SYMBOL_OF_ONE_UNIT = "✅";
const SYMBOL_OF_TWO_UNITS = "🎉";
const DELIMITERS = ["**", "__", "*", "_", "~~"];

function everyPlaceOf(character: string) {
  const beside = ["", "a", "a ", ".", "*", "~", character, `a${character}`];
  const edges = ["", '"', character];
  return product(product(beside, beside), product(edges, edges)).map(
    ([[before, after], [opening, closing]]) => ({
      before: `w ${before}`,
      inside: `${opening}b${closing}`,
      after: `${[...after].reverse().join("")} w`,
    })
  );
}

const textsWith = (character: string) =>
  product(DELIMITERS, everyPlaceOf(character))
    .map(([mark, { before, inside, after }]) => `${before}${mark}${inside}${mark}${after}\n\n`)
    .join("");
const paragraphsWith = (character: string) =>
  product(MARKS.slice(0, 3), everyPlaceOf(character)).map(([mark, { before, inside, after }]) => [
    ...words(before),
    ...words(inside, mark),
    ...words(after),
  ]);

describe("a character of two units counts as one of its kind with one unit", () => {
  test.each([
    [SYMBOL_OF_ONE_UNIT, SYMBOL_OF_TWO_UNITS],
    ["中", "𠀀"],
  ])("the editor reads a mark beside %s and beside %s alike", (one, two) => {
    expect(read(textsWith(two)).replaceAll(two, one)).toBe(read(textsWith(one)));
  });

  test("the editor writes a mark beside a symbol alike, and it reads back", () => {
    const write = (paragraphs: readonly (readonly unknown[])[]) =>
      engine.serializeMarkdown(documentFromJSON(engine.schema, documentOf(paragraphs)));
    const two = paragraphsWith(SYMBOL_OF_TWO_UNITS);
    expect(write(two).replaceAll(SYMBOL_OF_TWO_UNITS, SYMBOL_OF_ONE_UNIT)).toBe(
      write(paragraphsWith(SYMBOL_OF_ONE_UNIT))
    );
    const lost = two
      .map((paragraph) => ({ text: write([paragraph]), document: documentOf([paragraph]) }))
      .filter(({ text, document }) => read(text) !== held(document));
    expect(lost.map(({ text }) => text)).toEqual([]);
  });
});

test("the page keeps the plain spelling of a mark beside an emoji", async () => {
  await onThePage((written) => {
    for (const text of [
      "**Done!**🎉",
      '🎉**"Launch"**',
      "~~Done!~~🎉",
      "# 🎉**(now)**",
      "| 🎉**(now)** |\n| ----------- |",
      "😀***b***c",
      "\\a***b***c",
    ]) {
      expect(read(text), text).toContain('"marks"');
      expect(written(parsed(text)).trim()).toBe(text);
    }
  });
});

const READS_BACK = {
  "a letter of two units between two marks": [
    "**(x)**&#x1D400;**(y)**",
    "*(x)*&#x20BB7;*(y)*",
    "~~x🎉~~&#x1D400;~~🎉y~~",
    "**(x)**&#x20BB7;~~(y)~~",
    "**(x)**&#x1D400;&#x20BB7;**(y)**",
    "[**(x)**&#x20BB7;**(y)**](u)",
    "| **(x)**&#x20BB7;**(y)** |\n| - |",
    "# **(x)**&#x1D400;**(y)**",
    "**(x)**\\\\&#x1D400;**(y)**",
  ],
  "colons behind a character that no reference reads as": [
    "\u000b\\::note x",
    "\u000b\\:::note",
    "\u000b\\::: a",
    "a\\\n\u000b\\::note x",
    "- \u000b\\::note x",
    "> a\\\n> \u000b\\::note x",
    "**(x)**\u000b\\\n\u000b\\::note x",
  ],
  "a code that stands as text in code": [
    "**(x)**&#x1D400;**(y)** `&#xD835;&#xDC00;` `&#x92;` `&#xDC02;`",
    "**(x)**`&#xD835;&#xDC00;`**(y)**",
  ],
  "a letter behind a backslash": [
    "\\\\a*_*",
    "\\\\a**_**",
    '\\\\a~~"b"~~',
    "\\\\\\\\a*_*",
    "\\\\a*_*\\\\b*_*",
    "# \\\\a*_*",
    "| \\\\a*_* |\n| - |",
    "- \\\\a*_*",
    "🐁 \\\\a*_* 🐁*_*",
  ],
  "a carriage return": [
    "a&#13;",
    "&#13;a",
    "&#13;",
    "# a&#13;",
    "- a\n\n  b&#13;",
    "<a@b.c>&#13;",
    "a&#13;b",
    "**a&#13;b**",
    "b&#13;**c**",
    "[a&#13;b](u)",
    "![a&#13;b](u)",
    '[a](u "b&#13;c")',
  ],
  "a byte order mark": [
    "&#xFEFF;a",
    "&#xFEFF;# a",
    "&#xFEFF;\\# note **x**",
    "&#xFEFF;**a**",
    "&#xFEFF;",
    "&#xFEFF;&#xFEFF;a",
    "&#xFEFF;- a",
    "&#xFEFF;# note **x**",
    "&#xFEFF;- a **x**",
    "&#xFEFF;- [x] a **b**",
  ],
};

test.each(Object.entries(READS_BACK))("%s is written so that it reads back", async (_, texts) => {
  await onThePage((written) => {
    for (const text of texts) {
      const page = written(parsed(text));
      expect(read(page), page).toBe(read(text));
      expect(page).not.toContain("\r");
    }
  });
});

test("a control character beside a mark stays plain, since its reference reads as another", async () => {
  await onThePage((written) => {
    for (const text of ["***Don***\u0092t", "a\u0092***b***"]) {
      expect(written(parsed(text)).trim()).toBe(text);
    }
  });
});

test.each([
  ["##### x", ""],
  ["| h |\n| - |\n| x |", " "],
])(
  "a break that is written as nothing in %j leaves the text before a mark as it is",
  async (block, leadingBreak) => {
    const holding = (content: readonly unknown[]): DocumentJSON =>
      JSON.parse(JSON.stringify(parsed(block)), (_, value) =>
        value?.[0]?.text === "x" ? content : value
      );
    const marked: readonly (readonly [string, readonly unknown[]])[] = [
      ["**(b)**", words("(b)", { type: "strong" })],
      ["**`b`**", words("b", { type: "strong" }, { type: "inlineCode" })],
      ["*(b)*", words("(b)", { type: "emphasis" })],
      ["~~(b)~~", words("(b)", { type: "strike_through" })],
    ];
    const lineBreak = { type: "hardbreak" };
    const lastLine = (text: string) => text.slice(text.lastIndexOf("\n") + 1);
    await onThePage((written) => {
      for (const [text, mark] of marked) {
        for (const [start, before] of [
          ["a ", [...words("a "), lineBreak]],
          ["a ", [...words("a"), lineBreak, lineBreak]],
          [leadingBreak, [lineBreak]],
        ] as const) {
          const page = written(holding([...before, ...mark])).trim();
          expect(lastLine(page)).toBe(lastLine(block).replace("x", `${start}${text}`));
        }
      }
    });
  }
);

test("a heading's underline is as long as its last line", async () => {
  await onThePage((written) => {
    for (const text of ["x\\\n🐂\n==", "x\\\n[🐂](u)\n=======", "x\\\n𠮷b𠮷\n-----"]) {
      expect(written(parsed(text)).trim()).toBe(text);
    }
  });
});

test.each(["\u007f", "\u0085", "\u0092", "\u000b", "\ufdd0", "\u{1fffe}"])(
  "%j beside a mark stays as it is, since no reference reads as it",
  async (character) => {
    const besides = MARKS.slice(0, 3).flatMap((mark) => [
      [...words("(x)", mark), ...words(`${character}y`)],
      [...words(`y${character}`), ...words("(x)", mark)],
      [...words("(x)", mark), ...words(character), ...words("(y)", mark)],
      [...words("a"), ...words(`${character}b${character}`, mark), ...words("c")],
    ]);
    await onThePage((written) => {
      for (const paragraph of besides) {
        const text = written(documentOf([paragraph]));
        const count = (within: string) => within.split(character).length;
        expect(count(engine.parseMarkdown(text).textContent), text).toBe(
          count(documentFromJSON(engine.schema, documentOf([paragraph])).textContent)
        );
      }
    });
  }
);

test("U+0085 beside a symbol of two units in a mark counts as the space that the server reads", async () => {
  const sides = product(["a", "a ", "a·"], ["z", " z", "·z"]);
  const texts = product(product(DELIMITERS, sides), ["🎉", "🎉b🎉"]).map(
    ([[mark, [before, after]], inside]) => before + mark + inside + mark + after
  );
  const wrong = texts.filter(
    (text) =>
      read(text.replaceAll("·", "\u0085")).replaceAll("\u0085", " ") !==
      read(text.replaceAll("·", " "))
  );
  expect(wrong).toEqual([]);
  await onThePage((written) => {
    for (const text of ["a\u0085**🎉**\u0085z", "a\u0085**🎉** z", "a **🎉**\u0085z"]) {
      expect(written(parsed(text)).trim()).toBe(text);
    }
  });
});

test("a paragraph that reads back in neither spelling keeps its escapes", async () => {
  await onThePage((written) => {
    const text = "a \\[^b] **c** [^b] `x y`\n\n[^b]: k";
    const document = JSON.parse(JSON.stringify(parsed(text)).replace("x y", "x\\ny"));
    expect(written(document)).toStartWith("a \\[^b");
  });
});
