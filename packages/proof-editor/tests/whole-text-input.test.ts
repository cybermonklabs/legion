import { expect, test } from "bun:test";
import { customInputRulesKey } from "@milkdown/kit/prose";
import type { Node } from "@milkdown/kit/prose/model";
import { AllSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { endOfTask } from "../src/progressive-build";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";
import {
  before,
  beforeBravo,
  blocks,
  charactersOf,
  insertText,
  insideAParagraph,
  markedCharacters,
  markedRuns,
  type Place,
} from "./whole-text-input-fixture";

function firstEmptyTextblock(doc: Node): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (node.isTextblock) {
      if (node.content.size !== 0) throw new Error("the document's first text block holds text");
      found = pos + 1;
    }
    return true;
  });
  if (found === undefined) throw new Error("the document holds no text block");
  return found;
}

const PLACES: Place[] = [
  {
    caret: firstEmptyTextblock,
    name: "in the outer item of - - Bravo",
    saved: (words) => `* ${words}\n  * Bravo\n`,
    seed: "- - Bravo",
  },
  {
    caret: (doc) => before(doc, "Bravo"),
    name: "at the start of a list item",
    saved: (words) => `* ${beforeBravo(words)}\n`,
    seed: "- Bravo",
  },
  insideAParagraph,
];

const besideItsMark = (saved: string) => saved.replace(/(?<=[*_~])Bravo/, "&#66;ravo");

async function after(
  place: Place,
  put: (view: EditorView) => void
): Promise<{ markdown: string; text: string; zed: string[] }> {
  let markdown = "";
  let text = "";
  const zed: string[] = [];
  await withMarksEditor(place.seed, ({ handle, view }) => {
    placeCaret(view, place.caret(view.state.doc));
    put(view);
    markdown = handle.getMarkdown().replace(/<span data-proof="authored"[^>]*>|<\/span>/g, "");
    text = view.state.doc.textContent;
    const { doc } = view.state;
    doc.descendants((block, pos) => {
      const at = block.isTextblock ? block.textContent.indexOf("Zed") : -1;
      if (at < 0) return !block.isTextblock;
      const names = new Set<string>();
      doc.nodesBetween(pos + 1 + at, pos + 4 + at, (node) => {
        for (const mark of node.marks)
          if (mark.type.name !== "proofAuthored") names.add(mark.type.name);
      });
      zed.push(...names);
      return false;
    });
  });
  return { markdown, text, zed };
}

const MARKED = [
  ["**Zed**", "strong"],
  ["*Zed*", "emphasis"],
  ["_Zed_", "emphasis"],
  ["`Zed`", "inlineCode"],
  ["~~Zed~~", "strike_through"],
] as const;

for (const place of PLACES) {
  for (const [words, mark] of MARKED) {
    test(`${words} put in whole ${place.name} keeps Zed under its mark`, async () => {
      const { markdown, text, zed } = await after(place, (view) => typeText(view, words));
      expect(zed).toEqual([mark]);
      expect(text).not.toContain(words);
      expect(markdown).toBe(besideItsMark(place.saved(words)));
    });
  }

  test(`**Zed** put in whole ${place.name} saves what the same keys typed one by one save`, async () => {
    const keys = await after(place, (view) => {
      for (const key of "**Zed**") typeText(view, key);
    });
    const whole = await after(place, (view) => typeText(view, "**Zed**"));
    expect(whole.zed).toEqual(["strong"]);
    expect(whole).toEqual(keys);
  });

  for (const words of [
    "Zed",
    " Zed",
    "Zed ",
    "- Zed",
    "1. Zed",
    "*Zed",
    "**Zed**More",
    "x **Zed**",
  ]) {
    test(`${JSON.stringify(words)} put in whole ${place.name} stays as it came`, async () => {
      const plain = await after(place, (view) => typeText(view, words, inputRulesOf(view)));
      const whole = await after(place, (view) => typeText(view, words));
      expect(whole.text).toContain(words);
      expect(whole.markdown).toBe(plain.markdown);
    });
  }
}

test("d** put in whole after **Ze keeps Zed under the strong mark", async () => {
  const place = { ...insideAParagraph, seed: "Alpha **ZeBravo" };
  const { markdown, zed } = await after(place, (view) => typeText(view, "d**"));
  expect(zed).toEqual(["strong"]);
  expect(markdown).toBe(besideItsMark(place.saved("**Zed**")));
});

function inputRulesOf(view: EditorView): NonNullable<EditorView["props"]["handleTextInput"]> {
  const inputRules = customInputRulesKey.get(view.state)?.props.handleTextInput;
  if (!inputRules) throw new Error("the editor runs no input rules");
  return inputRules;
}

function compose(
  view: EditorView,
  type: "compositionend" | "compositionstart" | "compositionupdate",
  data = ""
): void {
  const event = Object.assign(new window.CompositionEvent(type), { data });
  view.someProp("handleDOMEvents", (handlers) => handlers[type]?.(view, event));
}

test("the end of a composition of Zed\\n**More** runs the rules at the caret as the unpatched plugin does", async () => {
  await withMarksEditor("Alpha Bravo", async ({ view }) => {
    const caret = before(view.state.doc, "Bravo");
    placeCaret(view, caret);
    compose(view, "compositionstart");
    const tr = view.state.tr.insertText("Zed", caret).split(caret + 3);
    tr.insertText("**More**", caret + 5);
    view.dispatch(
      tr.setSelection(TextSelection.create(tr.doc, caret + 13)).setMeta("composition", 1)
    );
    compose(view, "compositionend", "Zed\n**More**");
    await endOfTask();
    expect(view.state.doc.textContent).toBe("Alpha ZedMoreBravo");
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "Alpha Zed"],
      ["paragraph", "MoreBravo"],
    ]);
    expect(markedRuns(view.state.doc)).toEqual([
      [["Alpha Zed", []]],
      [
        ["More", ["strong"]],
        ["Bravo", []],
      ],
    ]);
  });
});

test("the end of a cancelled composition runs the rules at the caret as the unpatched plugin does", async () => {
  await withMarksEditor("Alpha \\*\\*Zed\\*\\*", async ({ view }) => {
    const caret = before(view.state.doc, "**Zed**") + "**Zed**".length;
    placeCaret(view, caret);
    compose(view, "compositionstart");
    view.dispatch(view.state.tr.insertText("Kilo", caret).setMeta("composition", 1));
    view.dispatch(view.state.tr.delete(caret, caret + "Kilo".length).setMeta("composition", 1));
    compose(view, "compositionend");
    await endOfTask();
    expect(view.state.doc.textContent).toBe("Alpha Zed");
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha Zed"]]);
    expect(markedRuns(view.state.doc)).toEqual([
      [
        ["Alpha ", []],
        ["Zed", ["strong"]],
      ],
    ]);
  });
});

function blocksWith(doc: Node, caret: number, words: string): string[][] {
  const $caret = doc.resolve(caret);
  const at = $caret.parent.textContent;
  const offset = $caret.parentOffset;
  const read = blocks(doc);
  const index = blocks(doc.cut(0, $caret.before())).length;
  read[index] = [
    read[index][0],
    at.slice(0, offset) + words.replace(/\n/g, "⏎") + at.slice(offset),
  ];
  return read;
}

function marksBetween(doc: Node, from: number, to: number): string[] {
  const marks: string[] = [];
  doc.nodesBetween(from, to, (node) => {
    if (node.isInline) marks.push(`${node.type.name}:${node.marks.map((mark) => mark.type.name)}`);
    return true;
  });
  return marks;
}

function typedLines(words: string): string[] {
  return words
    .split("\n")
    .flatMap((line, index) => [
      ...(index > 0 ? ["hardbreak:"] : []),
      ...(line ? ["text:proofAuthored"] : []),
    ]);
}

for (const place of PLACES) {
  for (const words of ["Zed\nMore", "\nZed", "**Zed**\nMore"]) {
    test(`${JSON.stringify(words)} put in as one inserted text ${place.name} keeps every character, each line break a hard break`, async () => {
      await withMarksEditor(place.seed, ({ view }) => {
        const caret = place.caret(view.state.doc);
        placeCaret(view, caret);
        const expected = blocksWith(view.state.doc, caret, words);
        expect(insertText(view, words).defaultPrevented, "the browser's edit was prevented").toBe(
          true
        );
        expect(blocks(view.state.doc)).toEqual(expected);
        expect(marksBetween(view.state.doc, caret, caret + words.length)).toEqual(
          typedLines(words)
        );
        expect(view.state.selection.head, "the caret is after the words").toBe(
          caret + words.length
        );
      });
    });
  }
}

test("line breaks written as CR LF and CR put in as one inserted text are each one hard break", async () => {
  await withMarksEditor(insideAParagraph.seed, ({ view }) => {
    const caret = insideAParagraph.caret(view.state.doc);
    placeCaret(view, caret);
    const expected = blocksWith(view.state.doc, caret, "Zed\nMore\nLast");
    expect(insertText(view, "Zed\r\nMore\rLast").defaultPrevented).toBe(true);
    expect(blocks(view.state.doc)).toEqual(expected);
  });
});

const OTHER_BLOCKS = [
  {
    name: "at the end of a heading",
    put: [
      ["heading", "AlphaZed"],
      ["paragraph", "More"],
    ],
    seed: "# Alpha",
  },
  {
    name: "in the middle of a heading",
    put: [
      ["heading", "AlphaZed"],
      ["heading", "MoreBravo"],
    ],
    seed: "# AlphaBravo",
  },
  {
    name: "at the end of a table cell's text",
    put: [
      ["paragraph", "Head"],
      ["paragraph", "AlphaZed More"],
    ],
    seed: "| Head |\n| --- |\n| Alpha |",
  },
  {
    name: "at the end of a code block's text",
    put: [["code_block", "AlphaZed\nMore"]],
    seed: "```\nAlpha\n```",
  },
];

function afterAlpha(doc: Node): number {
  return before(doc, "Alpha") + "Alpha".length;
}

for (const block of OTHER_BLOCKS) {
  test(`"Zed\\nMore" put in as one inserted text ${block.name} keeps every character`, async () => {
    await withMarksEditor(block.seed, ({ view }) => {
      placeCaret(view, afterAlpha(view.state.doc));
      expect(insertText(view, "Zed\nMore").defaultPrevented).toBe(true);
      expect(blocks(view.state.doc)).toEqual(block.put);
    });
  });
}

const MARKS_AT_BREAKS: {
  name: string;
  seed: string;
  caret: (doc: Node) => number;
  words: string;
  characters: [string, boolean][];
  blocks?: string[][];
}[] = [
  {
    name: "at a paragraph's end",
    seed: "Alpha\n\nOther",
    caret: afterAlpha,
    words: "Zed\n",
    characters: [
      ["Alpha", false],
      ["Zed", true],
      ["Other", false],
    ],
  },
  {
    name: "at a list item's end",
    seed: "- Alpha\n- Other",
    caret: afterAlpha,
    words: "Zed\n",
    characters: [
      ["Alpha", false],
      ["Zed", true],
      ["Other", false],
    ],
  },
  {
    name: "in the outer item of - - Bravo",
    seed: "- - Bravo",
    caret: firstEmptyTextblock,
    words: "Zed\n",
    characters: [
      ["Zed", true],
      ["Bravo", false],
    ],
  },
  {
    name: "ending a list with the second line break",
    seed: "- Alpha",
    caret: afterAlpha,
    words: "Zed\n\n",
    characters: [
      ["Alpha", false],
      ["Zed", true],
    ],
  },
  {
    name: "ending a quote with the second line break",
    seed: "> Alpha",
    caret: afterAlpha,
    words: "Zed\n\n",
    characters: [
      ["Alpha", false],
      ["Zed", true],
    ],
  },
  {
    name: "at a heading's end",
    seed: "# Alpha",
    caret: afterAlpha,
    words: "Zed\nMore",
    characters: [
      ["Alpha", false],
      ["ZedMore", true],
    ],
  },
  {
    name: "in the middle of a heading",
    seed: "# AlphaBravo",
    caret: afterAlpha,
    words: "Zed\nMore",
    characters: [
      ["Alpha", false],
      ["ZedMore", true],
      ["Bravo", false],
    ],
  },
  {
    name: "with literal strong delimiters at a paragraph's end",
    seed: "Alpha",
    caret: afterAlpha,
    words: "**Zed**\n",
    characters: [
      ["Alpha", false],
      ["**Zed**", true],
    ],
    blocks: [
      ["paragraph", "Alpha**Zed**"],
      ["paragraph", ""],
    ],
  },
  {
    name: "beside an unmarked hard break",
    seed: "Alpha Bravo",
    caret: (doc) => before(doc, "Bravo"),
    words: "Zed\nMore",
    characters: [
      ["Alpha ", false],
      ["Zed", true],
      ["\n", false],
      ["More", true],
      ["Bravo", false],
    ],
  },
  {
    name: "in a table cell",
    seed: "| Head |\n| --- |\n| Alpha |",
    caret: afterAlpha,
    words: "Zed\nMore",
    characters: [
      ["HeadAlpha", false],
      ["Zed More", true],
    ],
  },
  {
    name: "in a code block",
    seed: "```\nAlpha\n```",
    caret: afterAlpha,
    words: "Zed\nMore",
    characters: [
      ["Alpha", false],
      ["Zed\nMore", true],
    ],
  },
];

for (const place of MARKS_AT_BREAKS) {
  for (const proofMarks of [true, false]) {
    test(`${JSON.stringify(place.words)} inserted ${place.name} has typed-character marks with proofMarks:${proofMarks}`, async () => {
      let typed: unknown[] = [];
      await withMarksEditor(
        place.seed,
        ({ view }) => {
          const caret = place.caret(view.state.doc);
          placeCaret(view, caret);
          typeText(view, "Zed");
          typed = view.state.doc.nodeAt(caret)?.marks.map((mark) => mark.toJSON()) ?? [];
          const authored = view.state.schema.marks.proofAuthored;
          const allowed = view.state.doc.resolve(caret).parent.type.allowsMarkType(authored);
          expect(typed).toEqual(
            proofMarks && allowed ? [authored.create({ by: "human:alice" }).toJSON()] : []
          );
        },
        { proofMarks }
      );
      await withMarksEditor(
        place.seed,
        ({ view }) => {
          const caret = place.caret(view.state.doc);
          placeCaret(view, caret);
          expect(insertText(view, place.words).defaultPrevented).toBe(true);
          const expected = charactersOf(place.characters, typed);
          expect(markedCharacters(view.state.doc)).toEqual(expected);
          if (place.blocks !== undefined) expect(blocks(view.state.doc)).toEqual(place.blocks);
        },
        { proofMarks }
      );
    });
  }
}

for (const [name, seed, words] of [
  ["at the end of a paragraph", "Alpha\n\nOther", "Zed\n"],
  ["at the end of a list item", "- Alpha\n- Other", "Zed\n"],
  ["at the end of the last list item, twice", "- Alpha", "Zed\n\n"],
  ["at the end of a quote, twice", "> Alpha", "Zed\n\n"],
  ["at the end of an ordered list, three times", "1. Alpha", "Zed\n\n\n"],
] as const) {
  test(`${JSON.stringify(words)} put in as one inserted text ${name} gives the document the keys Zed and Enter give`, async () => {
    const read = async (put: (editor: MarksEditor) => void) => {
      let read: unknown;
      await withMarksEditor(seed, (editor) => {
        const { handle, view } = editor;
        placeCaret(view, afterAlpha(view.state.doc));
        put(editor);
        const containers: string[] = [];
        view.state.doc.descendants((node) => {
          if (node.isBlock && !node.isTextblock) containers.push(node.type.name);
        });
        const markdown = handle
          .getMarkdown()
          .replace(/<span data-proof="authored"[^>]*>|<\/span>/g, "");
        read = { blocks: blocks(view.state.doc), containers, markdown };
      });
      return read;
    };
    const keys = await read(({ press, view }) => {
      typeText(view, "Zed");
      for (const _ of words.slice(3)) press("Enter");
    });
    const whole = await read(({ view }) => {
      expect(insertText(view, words).defaultPrevented).toBe(true);
    });
    expect(whole).toEqual(keys);
  });
}

for (const [name, select, put] of [
  [
    "over a selection from Al|pha into Bra|vo",
    (doc: Node) => TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
    "AlZed⏎Morevo",
  ],
  ["over the whole document", (doc: Node) => new AllSelection(doc), "Zed⏎More"],
] as const) {
  test(`"Zed\\nMore" put in as one inserted text ${name} is the words with a hard break in one paragraph`, async () => {
    await withMarksEditor("Alpha\n\nBravo", ({ view }) => {
      view.dispatch(view.state.tr.setSelection(select(view.state.doc)));
      expect(insertText(view, "Zed\nMore").defaultPrevented).toBe(true);
      expect(blocks(view.state.doc)).toEqual([["paragraph", put]]);
    });
  });
}

for (const words of ["**Zed**\nMore", "Zed\n**More**", "**Zed\nMore**"]) {
  test(`${JSON.stringify(words)} put in whole as one text input runs no input rule`, async () => {
    await withMarksEditor(insideAParagraph.seed, ({ view }) => {
      const caret = insideAParagraph.caret(view.state.doc);
      placeCaret(view, caret);
      typeText(view, words);
      expect(view.state.doc.textBetween(caret, caret + words.length)).toBe(words);
      expect(marksBetween(view.state.doc, caret, caret + words.length)).toEqual([
        "text:proofAuthored",
      ]);
    });
  });
}
