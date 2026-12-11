/**
 * Text that arrives in one piece - an input method's commit, autocorrect, dictation or a browser's
 * insert - reaches the editor's input rules as one `handleTextInput` call, the way ProseMirror reads
 * the browser's edit back (`readDOMChange`), and `typeText` makes that call. The patch of
 * `@milkdown/prose` (`docs/upstream.md`) puts such a text into the document before the rules read
 * it, so a rule that matches it keeps its words, and a text no rule matches stays as it came; no
 * rule runs on a text that holds a line break.
 *
 * A text that holds a line break the editor puts in itself (`src/whole-text-input.ts`): one the
 * browser would insert, offered here as the `beforeinput` the browser sends first, and one an input
 * method's composition commits, offered as the composition's events and the reads ProseMirror
 * makes of the page between them, or, as Chromium commits a composition it lost, as the plain
 * insert the browser sends in place of its `compositionend`, and, as Chromium cancels one it lost,
 * as the Escape key the page sends with no composition event. Another person's change that comes in
 * among a composition's reads is applied as y-prosemirror applies it: as one change over the whole
 * document in one editor (`theirChange`), or relayed between two editors' replicas. A composition's
 * end waits a task for ProseMirror's last read of it, and the rows at the end of this file send the
 * next composition, or the reader's next key, before that task, through ProseMirror's own
 * listeners.
 */
import { expect, test } from "bun:test";
import { pendingPictureAddress } from "@legion/contracts";
import { customInputRulesKey } from "@milkdown/kit/prose";
import { Fragment, type Mark, type Node, Slice } from "@milkdown/kit/prose/model";
import { AllSelection, NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import { canSplit, ReplaceStep } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey, yUndoPluginKey } from "y-prosemirror";
import type { ProofEditorHandle } from "../src/lib";
import { endOfTask } from "../src/progressive-build";
import { EditorUndoManager, separateUndoStep } from "../src/shared-undo";
import { asTheHost } from "../src/whole-text-input";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, pressKey, typeText, withMarksEditor } from "./marks-editor";
import { DOM_GLOBALS, placeCaret, withDomGlobals } from "./paste";
import { type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

/** The position before the first occurrence of `quote` in the document's text. */
function before(doc: Node, quote: string): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    const at = node.isText ? (node.text ?? "").indexOf(quote) : -1;
    if (at >= 0) found = pos + at;
    return true;
  });
  if (found === undefined) throw new Error(`the document holds no ${JSON.stringify(quote)}`);
  return found;
}

/** The position inside the document's first text block, which holds no text. */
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

/** A document and where its caret goes. `saved` is the Markdown the editor writes for the
 *  document with `words` where the caret was. */
interface Place {
  caret: (doc: Node) => number;
  name: string;
  saved: (words: string) => string;
  seed: string;
}

const insideAParagraph: Place = {
  caret: (doc) => before(doc, "Bravo"),
  name: "inside a paragraph",
  saved: (words) => `Alpha ${words}Bravo\n`,
  seed: "Alpha Bravo",
};

/** The three places the words go: the outer item of `- - Bravo`, the start of a list item, and
 *  inside a paragraph. */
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
    saved: (words) => `* ${words}Bravo\n`,
    seed: "- Bravo",
  },
  insideAParagraph,
];

/** Runs `put` with the caret at `place` in a new editor. Answers the Markdown the editor saves,
 *  without the spans that say who wrote the words (the keys and the insert attribute them at
 *  different boundaries, and the words are what these rows compare), the document's text, and the
 *  marks on the text `Zed`, other than authorship's: the Markdown writer writes literal delimiters
 *  inside an authorship span as they are, so only the document tells a mark from typed text. */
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

/** Each mark rule's delimiters around `Zed`, which the editor writes back as they came in, and the
 *  mark the rule puts on `Zed`. */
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
      expect(markdown).toBe(place.saved(words));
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

  // The other shapes the browser rows put in whole (`SHAPES` in
  // packages/dispatch/e2e/whole-text-input.e2e.ts), `**Zed**More`, which no rule matches whole,
  // and `x **Zed**`, which the strong rule's match `**Zed**` does not cover: the text stays as it
  // came, as the editor puts it in with no input rule. A rule run on each character instead would
  // make `- Zed` and `1. Zed` lists and `**Zed**More` bold, and a rule applied where its match
  // covers only the end of the text would make `Zed` bold in `x **Zed**`.
  for (const words of [
    "Zed",
    " Zed",
    "Zed ",
    "Zed\nMore",
    "\nZed",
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
  expect(markdown).toBe(place.saved("**Zed**"));
});

/** The input rules' own `handleTextInput`, which `typeText` leaves out to put a text in as the
 *  editor does with no input rule. */
function inputRulesOf(view: EditorView): NonNullable<EditorView["props"]["handleTextInput"]> {
  const inputRules = customInputRulesKey.get(view.state)?.props.handleTextInput;
  if (!inputRules) throw new Error("the editor runs no input rules");
  return inputRules;
}

/** Offers a `beforeinput` of `insertText` carrying `data` to every `handleDOMEvents.beforeinput`,
 *  as ProseMirror's listener does, and returns it; a browser applies its own edit to the page
 *  unless one prevented it. */
function insertText(view: EditorView, data: string): InputEvent {
  const event = new window.InputEvent("beforeinput", {
    cancelable: true,
    data,
    inputType: "insertText",
  });
  view.someProp("handleDOMEvents", (handlers) => handlers.beforeinput?.(view, event));
  return event;
}

/** Offers a composition event carrying `data` to every `handleDOMEvents` handler of its type, as
 *  ProseMirror's listener does before its own handler. happy-dom's `CompositionEvent` is its plain
 *  `Event`, which takes no `data`, so the event carries `data` as a property of its own. */
function compose(
  view: EditorView,
  type: "compositionend" | "compositionstart" | "compositionupdate",
  data = ""
): void {
  const event = Object.assign(new window.CompositionEvent(type), { data });
  view.someProp("handleDOMEvents", (handlers) => handlers[type]?.(view, event));
}

/**
 * A composition's end runs the input rules at the caret, a task later, and a rule applies only
 * where its match covers all of the composition's text, as for a text inserted in one piece: a
 * composed `x **Zed**`, which the strong rule's match `**Zed**` does not cover, stays as it came,
 * and a composed `**Zed**` makes `Zed` bold. The composition's one read is a transaction carrying
 * ProseMirror's `"composition"` meta, as each of its reads does.
 */
for (const [words, kept] of [
  ["x **Zed**", "x **Zed**"],
  ["**Zed**", "Zed"],
] as const) {
  test(`a composition of ${JSON.stringify(words)} inside a paragraph runs a rule only where its match covers all of the composed text`, async () => {
    await withMarksEditor("Alpha Bravo", async ({ view }) => {
      const caret = before(view.state.doc, "Bravo");
      placeCaret(view, caret);
      compose(view, "compositionstart");
      view.dispatch(view.state.tr.insertText(words, caret).setMeta("composition", 1));
      compose(view, "compositionend", words);
      // Waits for the input rules' run, which the `compositionend` handler sets in a `setTimeout`.
      await endOfTask();
      expect(view.state.doc.textContent).toBe(`Alpha ${kept}Bravo`);
    });
  });
}

/** Each text block of `doc`, in order, as its type and its words (`wordsOf`): a hard break that
 *  stores a line break reads `⏎`, a line feed of a text reads `\n`, and any other inline leaf reads
 *  `￼`. */
function blocks(doc: Node): string[][] {
  const read: string[][] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    read.push([node.type.name, wordsOf(node)]);
    return false;
  });
  return read;
}

/** `blocks(doc)` with `words` at `caret`, inside a text block that holds only text, each of its
 *  line breaks a hard break. */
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

/** Each inline node between `from` and `to`, as its type and the names of its marks. */
function marksBetween(doc: Node, from: number, to: number): string[] {
  const marks: string[] = [];
  doc.nodesBetween(from, to, (node) => {
    if (node.isInline) marks.push(`${node.type.name}:${node.marks.map((mark) => mark.type.name)}`);
    return true;
  });
  return marks;
}

/** What `marksBetween` reads over `words` put in as typed text: each line text under the
 *  authorship mark the editor records for typed text, and each line break a hard break with no
 *  mark. */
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

/** The text blocks a line break is stored in some other way than as a hard break, each holding
 *  `Alpha` with the caret after it, and what each reads after `Zed\nMore` goes in there. */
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

/** The position after `Alpha`, which each of `OTHER_BLOCKS` holds. */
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

/** Each character under its full marks, with a hard break read as a newline. Block boundaries
 *  contribute no character, and leaves are read even where they should carry no mark. */
function markedCharacters(doc: Node): [string, unknown[]][] {
  const read: [string, unknown[]][] = [];
  doc.descendants((node) => {
    const marks = node.marks.map((mark) => mark.toJSON());
    if (node.isText) {
      for (const character of node.text ?? "") read.push([character, marks]);
    } else if (node.isInline) {
      read.push([node.type.name === "hardbreak" ? "\n" : "\uFFFC", marks]);
    }
    return true;
  });
  return read;
}

/** Seed characters and the characters the input leaves, including a space for a cell's line
 *  break but not block boundaries. True means the character takes the marks of typed text. */
const MARKS_AT_BREAKS: {
  name: string;
  seed: string;
  caret: (doc: Node) => number;
  words: string;
  characters: [string, boolean][];
  /** Whether the composition reads its words twice (`readTwice`) rather than once. */
  readsTwice?: boolean;
  /** The text blocks the input leaves (`blocks`), where the row reads them as well. */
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
    readsTwice: true,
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
    test(`${JSON.stringify(place.words)} inserted or composed ${place.name} has typed-character marks with proofMarks:${proofMarks}`, async () => {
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
      for (const input of ["inserted", "composed"] as const) {
        await withMarksEditor(
          place.seed,
          async ({ view }) => {
            const caret = place.caret(view.state.doc);
            placeCaret(view, caret);
            if (input === "inserted") {
              expect(insertText(view, place.words).defaultPrevented).toBe(true);
            } else {
              compose(view, "compositionstart");
              if (place.readsTwice) readTwice(view, caret);
              else readOver(view, caret, caret, place.words);
              compose(view, "compositionend", place.words);
              // Authorship is read after the composition's scheduled repair, not its raw read.
              await endOfTask();
            }
            const expected = place.characters.flatMap(([words, authored]) =>
              [...words].map((character): [string, unknown[]] => [character, authored ? typed : []])
            );
            expect(markedCharacters(view.state.doc), input).toEqual(expected);
            if (place.blocks !== undefined) expect(blocks(view.state.doc)).toEqual(place.blocks);
          },
          { proofMarks }
        );
      }
    });
  }
}

/**
 * A line break with nothing of its paragraph after it does what Enter does there, since CommonMark
 * reads a hard break at the end of a paragraph as no break: in a paragraph a new paragraph, in a
 * list item a new item, and on an empty last item or an empty paragraph of a quote the end of the
 * list or the quote, as the keymap's Enter lifts that block. Each run reads the text blocks, the
 * list items and quotes, and the Markdown the editor writes, with no authorship spans.
 */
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

/**
 * A selection that runs across text blocks, from a paragraph into the next or over the whole
 * document (the editor's select-all), is deleted as the browser deletes it, and the text goes in
 * where the deletion leaves the caret, its line break a hard break in the one paragraph it lands
 * in. Left to the browser, Chromium and WebKit split the paragraph at the line break, and Firefox
 * makes it a space over the whole document.
 */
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

/**
 * The reads ProseMirror can make of the page while Chromium commits `Zed\nMore` at `caret`, the
 * block split read twice: `Zed` at the caret, then `MoreZed` and `More`, each at the start of a
 * block split off after the one before (`MoreZedMore` after `Zed` where the block cannot be split,
 * as a table cell's paragraph cannot). One transaction carrying ProseMirror's `"composition"` meta,
 * as each of its reads does.
 */
function readTwice(view: EditorView, caret: number): void {
  const tr = view.state.tr.insertText("Zed", caret);
  if (canSplit(tr.doc, caret + 3)) {
    tr.split(caret + 3).insertText("MoreZed", caret + 5);
    tr.split(caret + 12).insertText("More", caret + 14);
  } else {
    tr.insertText("MoreZedMore", caret + 3);
  }
  view.dispatch(tr.setMeta("composition", 1));
}

for (const place of PLACES) {
  test(`a composition of "Zed\\nMore" ${place.name} read twice is the words with a hard break, and one undo takes it back`, async () => {
    await withMarksEditor(place.seed, async ({ press, view }) => {
      const caret = place.caret(view.state.doc);
      placeCaret(view, caret);
      const seed = view.state.doc;
      compose(view, "compositionstart");
      readTwice(view, caret);
      compose(view, "compositionend", "Zed\nMore");
      // Waits for the repair, which runs in the `setTimeout` compositionend sets.
      await endOfTask();
      expect(blocks(view.state.doc)).toEqual(blocksWith(seed, caret, "Zed\nMore"));
      expect(view.state.selection.head, "the caret is after the words").toBe(caret + 8);
      press("Mod-z");
      expect(view.state.doc.toJSON()).toEqual(seed.toJSON());
    });
  });
}

for (const block of OTHER_BLOCKS) {
  test(`a composition of "Zed\\nMore" ${block.name} read twice keeps every character, and one undo takes it back`, async () => {
    await withMarksEditor(block.seed, async ({ press, view }) => {
      const caret = afterAlpha(view.state.doc);
      placeCaret(view, caret);
      const seed = blocks(view.state.doc);
      compose(view, "compositionstart");
      readTwice(view, caret);
      compose(view, "compositionend", "Zed\nMore");
      // Waits for the repair, which runs in the `setTimeout` compositionend sets.
      await endOfTask();
      expect(blocks(view.state.doc)).toEqual(block.put);
      press("Mod-z");
      expect(blocks(view.state.doc)).toEqual(seed);
    });
  });
}

/**
 * Chromium loses a composition of `Zed\nMore` once ProseMirror draws again the blocks the one read
 * of it split, and then commits it as a plain `beforeinput` of `insertText` while ProseMirror is
 * still composing, with no `compositionend`; the browser's edit would put the words in a second
 * time. The composition starts as a page's does, through ProseMirror's own listener, so ProseMirror
 * composes until a `compositionend` reaches that listener.
 */
for (const place of PLACES) {
  test(`a composition of "Zed\\nMore" ${place.name} that the browser commits as a plain insert, with no compositionend, is the words with a hard break, and one undo takes it back`, async () => {
    await withMarksEditor(place.seed, async ({ press, view }) => {
      const caret = place.caret(view.state.doc);
      placeCaret(view, caret);
      const seed = view.state.doc;
      view.dom.dispatchEvent(new window.CompositionEvent("compositionstart"));
      expect(view.composing).toBe(true);
      const tr = view.state.tr.insertText("Zed", caret).split(caret + 3);
      view.dispatch(tr.insertText("More", caret + 5).setMeta("composition", 1));
      const commit = insertText(view, "Zed\nMore");
      expect(commit.defaultPrevented, "the browser's edit is prevented").toBe(true);
      expect(view.composing, "ProseMirror's composition has ended").toBe(false);
      // Waits for the repair, which runs in a `setTimeout`, as at a composition's end.
      await endOfTask();
      expect(blocks(view.state.doc)).toEqual(blocksWith(seed, caret, "Zed\nMore"));
      expect(view.state.selection.head, "the caret is after the words").toBe(caret + 8);
      press("Mod-z");
      expect(view.state.doc.toJSON()).toEqual(seed.toJSON());
    });
  });
}

/**
 * Chromium starts a growing composition of `Zed\nMore` again, with no `compositionend` for the one
 * before, once ProseMirror draws again the block the read of `Zed\nM` split; ProseMirror still
 * composes, and the new composition puts `Zed\nMore` in after the `M` the first one left. Both
 * compositions start through ProseMirror's own listener, as a page's do.
 */
for (const place of PLACES) {
  test(`a composition of "Zed\\nMore" ${place.name} that Chromium starts again as it grows is the words with a hard break, and one undo takes it back`, async () => {
    await withMarksEditor(place.seed, async ({ press, view }) => {
      const caret = place.caret(view.state.doc);
      placeCaret(view, caret);
      const seed = view.state.doc;
      view.dom.dispatchEvent(new window.CompositionEvent("compositionstart"));
      const first = view.state.tr.insertText("Zed", caret).split(caret + 3);
      view.dispatch(first.insertText("M", caret + 5).setMeta("composition", 1));
      view.dom.dispatchEvent(new window.CompositionEvent("compositionstart"));
      expect(view.composing).toBe(true);
      const second = view.state.tr.insertText("Zed", caret + 6).split(caret + 9);
      view.dispatch(second.insertText("More", caret + 11).setMeta("composition", 2));
      view.dom.dispatchEvent(
        Object.assign(new window.CompositionEvent("compositionend"), { data: "Zed\nMore" })
      );
      // Waits for the repair, which runs in the `setTimeout` compositionend sets.
      await endOfTask();
      expect(blocks(view.state.doc)).toEqual(blocksWith(seed, caret, "Zed\nMore"));
      press("Mod-z");
      expect(view.state.doc.toJSON()).toEqual(seed.toJSON());
    });
  });
}

/**
 * ProseMirror reads a block split that a composition makes as Enter, through the Enter key's
 * handlers, with no `"composition"` meta: a composition of `\nZed` in growing steps starts with such
 * a read of its line break, and its later reads carry the meta.
 */
test("a composition of \\nZed whose first read is a block split with no composition meta is the words with a hard break, and one undo takes it back", async () => {
  await withMarksEditor("Alpha Bravo", async ({ press, view }) => {
    const caret = before(view.state.doc, "Bravo");
    placeCaret(view, caret);
    const seed = view.state.doc;
    view.dom.dispatchEvent(new window.CompositionEvent("compositionstart"));
    view.dispatch(view.state.tr.split(caret));
    view.dispatch(view.state.tr.insertText("Zed", caret + 2).setMeta("composition", 1));
    view.dom.dispatchEvent(
      Object.assign(new window.CompositionEvent("compositionend"), { data: "\nZed" })
    );
    // Waits for the repair, which runs in the `setTimeout` compositionend sets.
    await endOfTask();
    expect(blocks(view.state.doc)).toEqual(blocksWith(seed, caret, "\nZed"));
    press("Mod-z");
    expect(view.state.doc.toJSON()).toEqual(seed.toJSON());
  });
});

/** Another person's change to `view` as y-prosemirror applies it: one step that replaces the whole
 *  document with `doc`, marked as the binding's own and kept out of the undo history. */
function theirChange(view: EditorView, doc: Node): void {
  view.dispatch(
    view.state.tr
      .replaceWith(0, view.state.doc.content.size, doc.content)
      .setMeta("addToHistory", false)
      .setMeta(ySyncPluginKey, { isChangeOrigin: true })
  );
}

const TWO_PARAGRAPHS = "Alpha Bravo\n\nCharlie";

test("a composition of Zed\\nMore read twice while another person adds a word to another paragraph keeps both, and one undo takes back the composition alone", async () => {
  await withMarksEditor(TWO_PARAGRAPHS, async ({ press, view }) => {
    const caret = before(view.state.doc, "Bravo");
    placeCaret(view, caret);
    compose(view, "compositionstart");
    readTwice(view, caret);
    const charlie = before(view.state.doc, "Charlie") + "Charlie".length;
    theirChange(view, view.state.tr.insertText("Peer", charlie).doc);
    compose(view, "compositionend", "Zed\nMore");
    // Waits for the repair, which runs in the `setTimeout` compositionend sets.
    await endOfTask();
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "Alpha Zed⏎MoreBravo"],
      ["paragraph", "CharliePeer"],
    ]);
    press("Mod-z");
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "Alpha Bravo"],
      ["paragraph", "CharliePeer"],
    ]);
  });
});

test("a composition of Zed\\nMore whose blocks another person deletes meanwhile is left as it stands", async () => {
  await withMarksEditor(TWO_PARAGRAPHS, async ({ view }) => {
    const caret = before(view.state.doc, "Bravo");
    placeCaret(view, caret);
    compose(view, "compositionstart");
    readTwice(view, caret);
    const { doc } = view.state;
    theirChange(view, doc.cut(before(doc, "Charlie") - 1));
    compose(view, "compositionend", "Zed\nMore");
    // Waits for the `setTimeout` compositionend sets, which a repair would run in.
    await endOfTask();
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Charlie"]]);
  });
});

/** One read of a composition that puts `words` over `from`-`to` of a text block as one step,
 *  carrying ProseMirror's `"composition"` meta: in a code block each line break of `words` is a line
 *  feed of its text, and elsewhere a split of the block. `time`, where given, is the transaction's
 *  time (`Transaction.setTime`), by which prosemirror-history groups undo events. */
function readOver(view: EditorView, from: number, to: number, words: string, time?: number): void {
  const scratch = view.state.tr.delete(from, to);
  const code = scratch.doc.resolve(from).parent.type.spec.code === true;
  let at = from;
  for (const [index, line] of (code ? [words] : words.split("\n")).entries()) {
    if (index > 0) {
      scratch.split(at);
      at += 2;
    }
    if (line) scratch.insertText(line, at);
    at += line.length;
  }
  const read = new ReplaceStep(from, to, scratch.doc.slice(from, at));
  const tr = view.state.tr.step(read).setMeta("composition", 1);
  if (time !== undefined) tr.setTime(time);
  view.dispatch(tr);
}

/** A composition that grows from Zed to Zed\nM over `from`-`to`, with the updates the input
 *  method sends before ProseMirror reads the page, each read at `time` where it is given. Its empty
 *  end will carry no line break. */
function growToLineBreak(view: EditorView, from: number, to = from, time?: number): void {
  compose(view, "compositionstart");
  compose(view, "compositionupdate", "Zed");
  readOver(view, from, to, "Zed", time);
  compose(view, "compositionupdate", "Zed\nM");
  readOver(view, from, from + 3, "Zed\nM", time);
}

/** Another person's `words` put in at `at`, under `mark` where one is given, as y-prosemirror
 *  applies their change (`theirChange`). */
function theirWords(view: EditorView, at: number, words: string, mark?: Mark): void {
  const tr = view.state.tr.insertText(words, at);
  if (mark) tr.addMark(at, at + words.length, mark);
  theirChange(view, tr.doc);
}

/** The text blocks a composition of `Zed\nMore` goes in after `Alpha `, each holding `Alpha Bravo`,
 *  and how each stores the line break: a hard break in a paragraph, where words follow it, and a
 *  line feed of the text in a code block. */
const COMPOSED_IN = [
  { block: "paragraph", lineBreak: "⏎", seed: "Alpha Bravo" },
  { block: "code_block", lineBreak: "\n", seed: "```\nAlpha Bravo\n```" },
] as const;

/**
 * Compositions of `Zed\nMore` at `caret` while another person puts `Peer` in among its words, each
 * read of the composition one step that puts its words over what it read before (`readOver`):
 * - set once: one read puts the words in, and Peer comes in after Zed;
 * - grown: a read puts in Zed, Peer comes in between Ze and d, and a read puts d\nMore over the d;
 * - grown over their words: as grown, but the second read puts Zed\nMore over the whole of ZePeerd,
 *   so that the editor's own step takes Peer out.
 * Each step taken back deletes a range that holds Peer, which `ReplaceStep.map` would delete too.
 */
const AMONG = [
  [
    "set once",
    (view: EditorView, caret: number) => {
      readOver(view, caret, caret, "Zed\nMore");
      theirWords(view, caret + 3, "Peer");
    },
  ],
  [
    "grown",
    (view: EditorView, caret: number) => {
      readOver(view, caret, caret, "Zed");
      theirWords(view, caret + 2, "Peer");
      readOver(view, caret + 6, caret + 7, "d\nMore");
    },
  ],
  [
    "grown over their words",
    (view: EditorView, caret: number) => {
      readOver(view, caret, caret, "Zed");
      theirWords(view, caret + 2, "Peer");
      readOver(view, caret, caret + 7, "Zed\nMore");
    },
  ],
] as const;

// Peer has no settled place among words the composition had not yet committed, so it stands where
// the composition stood, before the committed words.
for (const { block, lineBreak, seed } of COMPOSED_IN) {
  for (const [name, read] of AMONG) {
    test(`a composition of Zed\\nMore in a ${block} ${name} while another person puts Peer in among its words keeps each word once, Peer before the composed words, and one undo takes back the composition alone`, async () => {
      await withMarksEditor(seed, async ({ press, view }) => {
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        compose(view, "compositionstart");
        read(view, caret);
        compose(view, "compositionend", "Zed\nMore");
        // Waits for the repair, which runs in the `setTimeout` compositionend sets.
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([[block, `Alpha PeerZed${lineBreak}MoreBravo`]]);
        expect(view.state.selection.head, "the caret is after the words").toBe(caret + 12);
        press("Mod-z");
        expect(blocks(view.state.doc)).toEqual([[block, "Alpha PeerBravo"]]);
      });
    });
  }
}

// The composed words take the marks the caret had before the composition, not those of the bold
// Peer that now stands before them.
test("a composition of Zed\\nMore while another person puts a plain Two in Zed and a bold Peer in More keeps both, each under its own marks, before the composed words, and one undo takes back the composition alone", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ press, view }) => {
    const caret = insideAParagraph.caret(view.state.doc);
    placeCaret(view, caret);
    compose(view, "compositionstart");
    readOver(view, caret, caret, "Zed\nMore");
    theirWords(view, caret + 2, "Two");
    const strong = view.state.schema.marks.strong.create();
    theirWords(view, before(view.state.doc, "More") + "Mo".length, "Peer", strong);
    compose(view, "compositionend", "Zed\nMore");
    // Waits for the repair, which runs in the `setTimeout` compositionend sets.
    await endOfTask();
    const { doc } = view.state;
    expect(blocks(doc)).toEqual([["paragraph", "Alpha TwoPeerZed⏎MoreBravo"]]);
    const two = before(doc, "Two");
    expect(marksBetween(doc, two, two + 3)).toEqual(["text:"]);
    const peer = before(doc, "Peer");
    expect(marksBetween(doc, peer, peer + 4)).toEqual(["text:strong"]);
    const zed = before(doc, "Zed");
    expect(marksBetween(doc, zed, zed + 3).filter((read) => read.includes("strong"))).toEqual([]);
    press("Mod-z");
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha TwoPeerBravo"]]);
    const undone = before(view.state.doc, "Peer");
    expect(marksBetween(view.state.doc, undone, undone + 4)).toEqual(["text:strong"]);
  });
});

// Two editors on replicas of one document, whose relay holds each update until `sync()`: the
// composing editor reads the other's words through y-prosemirror as it applies them.
for (const { block, lineBreak, seed } of COMPOSED_IN) {
  test(`a composition of Zed\\nMore in a ${block} leaves where they stand the words another person puts in before it, right after it and after its block's words, puts theirs from among its words before it, and both editors end with one document`, async () => {
    await withTwoEditors(seed, async ({ alice, bob, sync }) => {
      const caret = before(alice.state.doc, "Bravo");
      placeCaret(alice, caret);
      compose(alice, "compositionstart");
      readOver(alice, caret, caret, "Zed\nMore");
      sync();
      const bobTypes = (at: number, words: string) =>
        bob.dispatch(bob.state.tr.insertText(words, at));
      bobTypes(before(bob.state.doc, "Alpha"), "Lead");
      bobTypes(before(bob.state.doc, "Bravo"), "Last");
      bobTypes(before(bob.state.doc, "Bravo") + "Bravo".length, "Tail");
      bobTypes(before(bob.state.doc, "Zed") + "Zed".length, "Peer");
      sync();
      compose(alice, "compositionend", "Zed\nMore");
      // Waits for the repair, which runs in the `setTimeout` compositionend sets.
      await endOfTask();
      sync();
      const one = [[block, `LeadAlpha PeerZed${lineBreak}MoreLastBravoTail`]];
      expect(blocks(alice.state.doc)).toEqual(one);
      expect(blocks(bob.state.doc)).toEqual(one);
    });
  });
}

/**
 * The reads Chromium made of a composition of `Zed\nMore` that grows in a paragraph, as a trace of
 * the editor recorded them: after the read of the line break, a read puts `M` in place of the whole
 * block that holds `Bravo`, and each later read puts the words in again after the block the read
 * before split off. Another person then types `Peer` after the first `Zed`, one character at a time,
 * under the mark that says they wrote it.
 */
test("a composition of Zed\\nMore that grows in a paragraph as Chromium reads it, while another person types Peer after its first Zed, keeps every word once, Peer under its own mark before the composed words, and one undo takes back the composition alone", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ press, view }) => {
    const caret = insideAParagraph.caret(view.state.doc);
    placeCaret(view, caret);
    compose(view, "compositionstart");
    readOver(view, caret, caret, "Z");
    readOver(view, caret, caret + 1, "Ze");
    readOver(view, caret, caret + 2, "Zed");
    readOver(view, caret, caret + 3, "Zed\n");
    const { schema } = view.state;
    const m = new Slice(Fragment.from(schema.nodes.paragraph.create(null, schema.text("M"))), 0, 0);
    const bravo = view.state.doc.resolve(before(view.state.doc, "Bravo")).parent;
    const whole = new ReplaceStep(caret + 4, caret + 4 + bravo.nodeSize, m);
    view.dispatch(view.state.tr.step(whole).setMeta("composition", 1));
    readOver(view, caret + 5, caret + 5, "Zed\nMo");
    readOver(view, caret + 12, caret + 12, "Zed\nMor");
    readOver(view, caret + 20, caret + 20, "Zed\nMore");
    const bob = schema.marks.proofAuthored.create({ by: "human:bob" });
    const zedEnd = before(view.state.doc, "Zed") + "Zed".length;
    for (const [index, letter] of [..."Peer"].entries())
      theirWords(view, zedEnd + index, letter, bob);
    expect(blocks(view.state.doc), "the reads the trace recorded").toEqual([
      ["paragraph", "Alpha ZedPeer"],
      ["paragraph", "Zed"],
      ["paragraph", "MoZed"],
      ["paragraph", "MorZed"],
      ["paragraph", "MoreM"],
    ]);
    compose(view, "compositionend", "Zed\nMore");
    // Waits for the repair, which runs in the `setTimeout` compositionend sets.
    await endOfTask();
    const { doc } = view.state;
    expect(blocks(doc)).toEqual([["paragraph", "Alpha PeerZed⏎MoreBravo"]]);
    const peer = before(doc, "Peer");
    expect(marksBetween(doc, peer, peer + 4)).toEqual(["text:proofAuthored"]);
    expect(view.state.selection.head, "the caret is after the words").toBe(caret + 12);
    press("Mod-z");
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha PeerBravo"]]);
  });
});

// One change of y-prosemirror can carry two edits of another person's: here Peer after the
// composed Zed and Outside after Charlie, with the rest of the composed words, Bravo and the block
// boundaries between them left as they were.
test("a composition of Zed\\nMore while one change of another person's puts Peer after its Zed and Outside after Charlie keeps both, Outside where it was put, and takes back the composed words between them", async () => {
  await withMarksEditor(TWO_PARAGRAPHS, async ({ press, view }) => {
    const caret = before(view.state.doc, "Bravo");
    placeCaret(view, caret);
    compose(view, "compositionstart");
    readOver(view, caret, caret, "Zed\nMore");
    const charlie = before(view.state.doc, "Charlie") + "Charlie".length;
    const both = view.state.tr.insertText("Outside", charlie).insertText("Peer", caret + 3);
    theirChange(view, both.doc);
    compose(view, "compositionend", "Zed\nMore");
    // Waits for the repair, which runs in the `setTimeout` compositionend sets.
    await endOfTask();
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "Alpha PeerZed⏎MoreBravo"],
      ["paragraph", "CharlieOutside"],
    ]);
    press("Mod-z");
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "Alpha PeerBravo"],
      ["paragraph", "CharlieOutside"],
    ]);
  });
});

/** A text of more than 2,500 positions, which goes after `Bravo` in the block of the composition. */
const FAR = ` ${"x".repeat(3000)}`;

// One change of another person's that puts in two words, either one composed character apart, P
// after the composed Z and Q after its e, or far apart, Peer after the composed Zed and Tail after
// the block's long text. Neither the composed e nor any of the text between the two words is
// theirs, so none of it stays twice.
for (const { block, lineBreak, seed } of COMPOSED_IN) {
  test(`a composition of Zed\\nMore in a ${block} while one change of another person's puts P after its Z and Q after its e keeps P and Q before the composed words and the composed e once, and one undo takes back the composition alone`, async () => {
    await withMarksEditor(seed, async ({ press, view }) => {
      const caret = before(view.state.doc, "Bravo");
      placeCaret(view, caret);
      compose(view, "compositionstart");
      readOver(view, caret, caret, "Zed\nMore");
      theirChange(view, view.state.tr.insertText("Q", caret + 2).insertText("P", caret + 1).doc);
      compose(view, "compositionend", "Zed\nMore");
      // Waits for the repair, which runs in the `setTimeout` compositionend sets.
      await endOfTask();
      expect(blocks(view.state.doc)).toEqual([[block, `Alpha PQZed${lineBreak}MoreBravo`]]);
      press("Mod-z");
      expect(blocks(view.state.doc)).toEqual([[block, "Alpha PQBravo"]]);
    });
  });

  test(`a composition of Zed\\nMore in a ${block} while one change of another person's puts Peer after its Zed and Tail more than 2,500 positions after it keeps Peer before the composed words, Tail where it was put and the text between them once, and one undo takes back the composition alone`, async () => {
    const far = seed.replace("Alpha Bravo", `Alpha Bravo${FAR}`);
    await withMarksEditor(far, async ({ press, view }) => {
      const caret = before(view.state.doc, "Bravo");
      placeCaret(view, caret);
      compose(view, "compositionstart");
      readOver(view, caret, caret, "Zed\nMore");
      const end = before(view.state.doc, FAR) + FAR.length;
      theirChange(view, view.state.tr.insertText("Tail", end).insertText("Peer", caret + 3).doc);
      compose(view, "compositionend", "Zed\nMore");
      // Waits for the repair, which runs in the `setTimeout` compositionend sets.
      await endOfTask();
      expect(blocks(view.state.doc)).toEqual([
        [block, `Alpha PeerZed${lineBreak}MoreBravo${FAR}Tail`],
      ]);
      press("Mod-z");
      expect(blocks(view.state.doc)).toEqual([[block, `Alpha PeerBravo${FAR}Tail`]]);
    });
  });
}

// Put over the whole document, the words would delete Peer with it: they go over what the
// composition replaced, from the first text position to the last.
test("a composition of Zed\\nMore over the whole document while another person puts Peer after its Zed keeps Peer before the composed words, and one undo takes back the composition alone", async () => {
  await withMarksEditor("Alpha\n\nBravo", async ({ press, view }) => {
    view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
    compose(view, "compositionstart");
    readOver(view, 1, view.state.doc.content.size - 1, "Zed\nMore");
    theirWords(view, before(view.state.doc, "Zed") + "Zed".length, "Peer");
    compose(view, "compositionend", "Zed\nMore");
    // Waits for the repair, which runs in the `setTimeout` compositionend sets.
    await endOfTask();
    expect(blocks(view.state.doc)).toEqual([["paragraph", "PeerZed⏎More"]]);
    press("Mod-z");
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "PeerAlpha"],
      ["paragraph", "Bravo"],
    ]);
  });
});

// An empty compositionend does not repeat the newline that earlier compositionupdates held.
// Some browser reads remove the composed words but leave their split; others leave the words too.
for (const { block, seed } of COMPOSED_IN) {
  for (const removesWords of [false, true]) {
    test(`cancelling a multiline composition in a ${block}, with its words ${removesWords ? "removed" : "left"} by the browser, restores the document and Undo and Redo never restore its fragments`, async () => {
      await withMarksEditor(seed, async ({ press, view }) => {
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        const original = view.state;
        growToLineBreak(view, caret);
        compose(view, "compositionupdate", "");
        if (removesWords) {
          const tr = view.state.tr;
          if (block === "code_block") tr.delete(caret, caret + "Zed\nM".length);
          else tr.delete(caret + 5, caret + 6).delete(caret, caret + 3);
          view.dispatch(tr.setMeta("composition", 1));
        }
        compose(view, "compositionend");
        // The repair runs in the task compositionend schedules, after the browser's final read.
        await endOfTask();
        expect(view.state.doc.toJSON()).toEqual(original.doc.toJSON());
        expect(view.state.selection.toJSON()).toEqual(original.selection.toJSON());
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(original.doc.toJSON());
        press("Mod-Shift-z");
        expect(view.state.doc.toJSON()).toEqual(original.doc.toJSON());
      });
    });
  }
}

for (const marked of [false, true]) {
  test(`cancelling a multiline composition at ${marked ? "marked" : "plain"} literal delimiters preserves every original character and mark`, async () => {
    await withMarksEditor("Alpha \\*\\*Zed\\*\\*", async ({ view }) => {
      const start = before(view.state.doc, "**Zed**");
      const caret = start + "**Zed**".length;
      if (marked) {
        const { emphasis, proofAuthored } = view.state.schema.marks;
        view.dispatch(
          view.state.tr
            .addMark(start, caret, emphasis.create())
            .addMark(start, caret, proofAuthored.create({ by: "human:bob" }))
        );
      }
      placeCaret(view, caret);
      const original = view.state.doc;
      expect(original.textContent).toBe("Alpha **Zed**");
      expect(
        original
          .nodeAt(start)
          ?.marks.map((mark) => mark.type.name)
          .sort()
      ).toEqual(marked ? ["emphasis", "proofAuthored"] : []);
      growToLineBreak(view, caret);
      compose(view, "compositionupdate", "");
      compose(view, "compositionend");
      // Both the cancellation repair and any input-rule callback scheduled at the end have run.
      await endOfTask();
      expect(view.state.doc.toJSON()).toEqual(original.toJSON());
      expect(marksBetween(view.state.doc, start, caret)).toEqual(
        marksBetween(original, start, caret)
      );
    });
  });
}

// Isolates the input-rule callback from the repair's transaction ordering: an empty end contains
// no new syntax, even when the restored caret follows delimiters that a mark rule could consume.
test("an empty compositionend runs no input rule on existing literal delimiters", async () => {
  await withMarksEditor("Alpha \\*\\*Zed\\*\\*", async ({ view }) => {
    placeCaret(view, before(view.state.doc, "**Zed**") + "**Zed**".length);
    const original = view.state.doc;
    compose(view, "compositionend");
    // Gives an erroneously scheduled input-rule callback the task in which it would run.
    await endOfTask();
    expect(view.state.doc.toJSON()).toEqual(original.toJSON());
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha **Zed**"]]);
  });
});

for (const [name, select] of [
  [
    "inside one paragraph",
    (doc: Node) => TextSelection.create(doc, before(doc, "pha"), afterAlpha(doc)),
  ],
  [
    "across paragraphs",
    (doc: Node) => TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
  ],
  ["over select-all", (doc: Node) => new AllSelection(doc)],
] as const) {
  test(`cancelling a multiline composition ${name} restores the selected content instead of deleting it`, async () => {
    await withMarksEditor("Alpha\n\nBravo", async ({ press, view }) => {
      view.dispatch(view.state.tr.setSelection(select(view.state.doc)));
      const original = view.state;
      const { from, to } = original.selection;
      growToLineBreak(view, Math.max(1, from), Math.min(original.doc.content.size - 1, to));
      compose(view, "compositionupdate", "");
      compose(view, "compositionend");
      // The cancellation repair is scheduled after compositionend.
      await endOfTask();
      expect(view.state.doc.toJSON()).toEqual(original.doc.toJSON());
      expect(view.state.selection.toJSON()).toEqual(original.selection.toJSON());
      press("Mod-z");
      expect(view.state.doc.toJSON()).toEqual(original.doc.toJSON());
      press("Mod-Shift-z");
      expect(view.state.doc.toJSON()).toEqual(original.doc.toJSON());
    });
  });
}

test("a cancelled multiline composition does not make a later single-line composition a cancellation to repair, and a later multiline commit still works", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const caret = insideAParagraph.caret(view.state.doc);
    placeCaret(view, caret);
    const original = view.state.doc;
    growToLineBreak(view, caret);
    compose(view, "compositionend");
    // Completes the first composition's scheduled cancellation repair.
    await endOfTask();
    expect(view.state.doc.toJSON()).toEqual(original.toJSON());
    compose(view, "compositionstart");
    compose(view, "compositionupdate", "Two");
    readOver(view, caret, caret, "Two");
    compose(view, "compositionend");
    // Gives a leaked cancellation flag the task in which it would wrongly repair this read.
    await endOfTask();
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha TwoBravo"]]);
    placeCaret(view, before(view.state.doc, "Bravo"));
    compose(view, "compositionstart");
    readOver(view, caret + 3, caret + 3, "Zed\nMore");
    compose(view, "compositionend", "Zed\nMore");
    // Completes the third composition's scheduled commit repair.
    await endOfTask();
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha TwoZed⏎MoreBravo"]]);
  });
});

test("cancelling a growing multiline composition that Chromium restarted takes back every read under its original token", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ press, view }) => {
    const caret = insideAParagraph.caret(view.state.doc);
    placeCaret(view, caret);
    const original = view.state.doc;
    view.dom.dispatchEvent(new window.CompositionEvent("compositionstart"));
    compose(view, "compositionupdate", "Zed\nM");
    readOver(view, caret, caret, "Zed\nM");
    view.dom.dispatchEvent(new window.CompositionEvent("compositionstart"));
    expect(view.composing).toBe(true);
    readOver(view, caret + 6, caret + 6, "Zed\nMo");
    view.dom.dispatchEvent(
      Object.assign(new window.CompositionEvent("compositionend"), { data: "" })
    );
    // ProseMirror ends composing before the plugin's scheduled repair runs.
    await endOfTask();
    expect(blocks(view.state.doc)).toEqual(blocks(original));
    press("Mod-z");
    expect(view.state.doc.toJSON()).toEqual(original.toJSON());
  });
});

for (const { block, seed } of COMPOSED_IN) {
  for (const where of ["inside", "outside"] as const) {
    test(`cancelling a multiline composition in a ${block} keeps a peer's text and marks ${where} the composition, both editors converge, and Undo and Redo bring back no fragments`, async () => {
      await withTwoEditors(`${seed}\n\nCharlie`, async ({ alice, bob, sync }) => {
        const caret = before(alice.state.doc, "Bravo");
        placeCaret(alice, caret);
        growToLineBreak(alice, caret);
        sync();
        placeCaret(
          bob,
          where === "inside"
            ? before(bob.state.doc, "Zed") + "Zed".length
            : before(bob.state.doc, "Charlie") + "Charlie".length
        );
        typeText(bob, "Peer");
        const peerMarks = bob.state.doc
          .nodeAt(before(bob.state.doc, "Peer"))
          ?.marks.map((mark) => mark.toJSON());
        const authored = bob.state.schema.marks.proofAuthored;
        const peerBlock = bob.state.doc.resolve(before(bob.state.doc, "Peer")).parent;
        expect(peerMarks).toEqual(
          peerBlock.type.allowsMarkType(authored)
            ? [authored.create({ by: "human:bob" }).toJSON()]
            : []
        );
        sync();
        compose(alice, "compositionupdate", "");
        compose(alice, "compositionend");
        // Repairs all of the composing editor's reads, mapped over Bob's relayed change.
        await endOfTask();
        sync();
        const expected = [
          [block, where === "inside" ? "Alpha PeerBravo" : "Alpha Bravo"],
          ["paragraph", where === "outside" ? "CharliePeer" : "Charlie"],
        ];
        for (const view of [alice, bob]) {
          expect(blocks(view.state.doc)).toEqual(expected);
          expect(
            view.state.doc
              .nodeAt(before(view.state.doc, "Peer"))
              ?.marks.map((mark) => mark.toJSON())
          ).toEqual(peerMarks);
        }
        expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
        for (const key of ["Mod-z", "Mod-Shift-z"] as const) {
          pressKey(alice, key);
          sync();
          expect(blocks(alice.state.doc)).toEqual(expected);
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
        }
      });
    });
  }
}

test("cancelling a multiline composition over select-all restores the selection's content with a peer's insertion kept, in both replicas", async () => {
  await withTwoEditors("Alpha\n\nBravo", async ({ alice, bob, sync }) => {
    alice.dispatch(alice.state.tr.setSelection(new AllSelection(alice.state.doc)));
    growToLineBreak(alice, 1, alice.state.doc.content.size - 1);
    sync();
    placeCaret(bob, before(bob.state.doc, "Zed") + "Zed".length);
    typeText(bob, "Peer");
    sync();
    compose(alice, "compositionend");
    // The repair restores the selected content and does not putOver that restored selection.
    await endOfTask();
    sync();
    const expected = [
      ["paragraph", "PeerAlpha"],
      ["paragraph", "Bravo"],
    ];
    for (const view of [alice, bob]) expect(blocks(view.state.doc)).toEqual(expected);
    expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
    pressKey(alice, "Mod-z");
    sync();
    expect(blocks(alice.state.doc)).toEqual(expected);
    expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
  });
});

// The cancel leaves nothing for Undo to take back, and Kilo, typed before the composition, stays
// one Undo from gone: typed after Bravo, with the composition before Bravo, Kilo has an undo
// event of its own; typed right before the composition, Kilo's event holds the composition's reads
// too, and stays whole rather than coming off the history with them.
for (const [where, at, joined] of [
  ["after Bravo", (doc: Node) => before(doc, "Bravo") + "Bravo".length, false],
  ["right before the composition", (doc: Node) => before(doc, "Bravo"), true],
] as const) {
  test(`one Undo after a cancelled multiline composition takes back Kilo, typed ${where}`, async () => {
    await withMarksEditor(insideAParagraph.seed, async ({ depths, press, view }) => {
      const seed = view.state.doc;
      // prosemirror-history opens a new undo event for a change more than 500 ms after the last
      // one. The composition's reads carry the time from before Kilo was typed, so that, however
      // long the run takes, whether they touch Kilo alone decides whether they join Kilo's event.
      const typedAt = Date.now();
      placeCaret(view, at(seed));
      typeText(view, "Kilo");
      const typed = view.state.doc;
      const kilo = depths().history;
      const caret = before(typed, "Bravo");
      placeCaret(view, caret);
      growToLineBreak(view, caret, caret, typedAt);
      expect(depths().history, "the reads join Kilo's or open one").toBe(joined ? kilo : kilo + 1);
      compose(view, "compositionend");
      // The cancellation repair runs in the task compositionend schedules.
      await endOfTask();
      expect(view.state.doc.toJSON()).toEqual(typed.toJSON());
      expect(depths().history, "Kilo's undo event stays, and the cancel leaves none").toBe(kilo);
      press("Mod-z");
      expect(view.state.doc.toJSON()).toEqual(seed.toJSON());
    });
  });
}

/** Stands for a pause longer than Yjs's capture window (500 ms) in `view`, an editor with shared
 *  Undo: its manager closes its step, as that much time does, so that the next write it captures
 *  opens a step of its own. */
function pause(view: EditorView): void {
  const manager = yUndoPluginKey.getState(view.state)?.undoManager;
  if (!(manager instanceof EditorUndoManager)) throw new Error("the editor has no shared Undo");
  manager.closeStep();
}

/** Types `words` at `at`, one key at a time, as a reader types them. */
function typeKeys(view: EditorView, at: number, words: string): void {
  placeCaret(view, at);
  for (const key of words) typeText(view, key);
}

/**
 * A composition at `caret` whose reads put in each text of `texts` in turn, each over the one
 * before it (`readOver`), which holds no line break, after the update the input method sends with
 * it; it ends with `data`, no text for a cancel. Where `paused`, a pause past Yjs's capture window
 * (`pause`) comes before its first read, between each two of its reads, and before its end. Waits
 * for the repair, which runs in the `setTimeout` its end sets.
 */
async function composeInSteps(
  view: EditorView,
  caret: number,
  texts: readonly string[],
  data: string,
  paused: boolean
): Promise<void> {
  placeCaret(view, caret);
  compose(view, "compositionstart");
  let read = 0;
  for (const text of texts) {
    if (paused) pause(view);
    compose(view, "compositionupdate", text);
    readOver(view, caret, caret + read, text);
    read = text.length;
  }
  if (paused) pause(view);
  compose(view, "compositionend", data);
  await endOfTask();
}

/** Each set of marks over the characters of the first `words` in `doc`, as JSON, in order, the
 *  same set once. */
function marksOver(doc: Node, words: string): unknown[] {
  const at = before(doc, words);
  const sets: string[] = [];
  for (let index = 0; index < words.length; index += 1) {
    const marks = JSON.stringify(doc.nodeAt(at + index)?.marks.map((mark) => mark.toJSON()));
    if (sets.at(-1) !== marks) sets.push(marks);
  }
  return sets.map((marks) => JSON.parse(marks));
}

/** The paces of a composition in the rows of an editor with shared Undo: with a pause past Yjs's
 *  capture window before its first read, between its reads and before its end, and with none, so
 *  that it starts right after the edit before it. */
const PACES = [
  ["after pauses", true],
  ["at once", false],
] as const;

// Under shared Undo a composition is a step of its own, apart from Kilo typed just before it, and
// its reads and its repair are one step at any pace. The row fails where one Undo takes back Kilo
// too (the composition joined Kilo's step), or leaves the browser's reads of the composition, such
// as `Alpha Zed` and `MoreBravoKilo` (a pause split its reads and its repair into steps).
for (const [pace, paused] of PACES) {
  for (const [shape, texts] of [
    ["set once", ["Zed\nMore"]],
    ["grown", ["Zed", "Zed\nMore"]],
  ] as const) {
    test(`under shared Undo, a composition of Zed\\nMore ${shape} ${pace} after Kilo is typed is one step of its own: one Undo takes back the words and keeps Kilo`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async ({ press, view }) => {
          typeKeys(view, before(view.state.doc, "Bravo") + "Bravo".length, "Kilo");
          const typed = blocks(view.state.doc);
          await composeInSteps(view, before(view.state.doc, "Bravo"), texts, "Zed\nMore", paused);
          const committed = [["paragraph", "Alpha Zed⏎MoreBravoKilo"]];
          expect(blocks(view.state.doc)).toEqual(committed);
          press("Mod-z");
          expect(blocks(view.state.doc)).toEqual(typed);
          press("Mod-Shift-z");
          expect(blocks(view.state.doc), "Redo brings back the words").toEqual(committed);
        },
        { undo: "shared" }
      );
    });
  }
}

// Under shared Undo a cancel leaves none of its composition's text and no step: one Undo takes back
// Kilo, typed before it, whether apart from it or right before it, and Redo brings back Kilo alone.
// The row fails where the cancel leaves a step that Undo spends, or a part of one that brings back
// the browser's reads, such as `Alpha Zed` and `MBravoKilo` (a pause split the composition's reads
// into steps), or where it takes Kilo's step off the history with its own, or leaves Kilo where
// Undo no longer finds it, as when the cancel's step is dropped after the composition's writes
// rewrote the characters of Kilo at the paragraph's end.
for (const [pace, paused] of PACES) {
  for (const [where, at] of [
    ["at the paragraph's end", (doc: Node) => before(doc, "Bravo") + "Bravo".length],
    ["right before the composition", (doc: Node) => before(doc, "Bravo")],
  ] as const) {
    test(`under shared Undo, a multiline composition cancelled ${pace} after Kilo is typed ${where} leaves no step: Kilo stays, and one Undo takes it back`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async ({ press, view }) => {
          const seed = blocks(view.state.doc);
          typeKeys(view, at(view.state.doc), "Kilo");
          const typed = blocks(view.state.doc);
          await composeInSteps(
            view,
            before(view.state.doc, "Bravo"),
            ["Zed", "Zed\nM"],
            "",
            paused
          );
          expect(blocks(view.state.doc)).toEqual(typed);
          press("Mod-z");
          expect(blocks(view.state.doc)).toEqual(seed);
          press("Mod-Shift-z");
          expect(blocks(view.state.doc), "Redo brings back Kilo alone").toEqual(typed);
        },
        { undo: "shared" }
      );
    });
  }
}

// Under shared Undo a composition that holds no line break needs no repair, and is still a step of
// its own at any pace. The row fails where one Undo takes back Kilo too (the composition joined
// Kilo's step), or leaves a part of the composition, `Alpha ZBravoKilo` (a pause split its reads
// into steps).
for (const [pace, paused] of PACES) {
  test(`under shared Undo, a composition of Zed ${pace} after Kilo is typed is one step of its own: one Undo takes back Zed and keeps Kilo`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async ({ press, view }) => {
        typeKeys(view, before(view.state.doc, "Bravo") + "Bravo".length, "Kilo");
        const typed = blocks(view.state.doc);
        await composeInSteps(view, before(view.state.doc, "Bravo"), ["Z", "Zed"], "Zed", paused);
        expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha ZedBravoKilo"]]);
        press("Mod-z");
        expect(blocks(view.state.doc)).toEqual(typed);
      },
      { undo: "shared" }
    );
  });
}

// Two editors with shared Undo. The composing editor's Undo takes back its own words and keeps the
// other person's, which the repair put in before them, and Redo brings the words back. The row
// fails where the Undo brings back the browser's reads of the composition (a pause split its reads
// and its repair into steps), takes Peer out or doubles it, drops Peer's authorship mark, gives
// back Bravo before Peer (an Undo of the reads puts each character they deleted back where it
// stood), or leaves the two editors apart.
for (const [pace, paused] of PACES) {
  for (const { block, lineBreak, seed } of COMPOSED_IN) {
    test(`under shared Undo, a composition of Zed\\nMore in a ${block} committed ${pace} while another person types Peer after its Zed keeps every word once, and one Undo takes back the composed words alone in both editors`, async () => {
      await withTwoEditors(
        seed,
        async ({ alice, bob, sync }) => {
          const caret = before(alice.state.doc, "Bravo");
          placeCaret(alice, caret);
          compose(alice, "compositionstart");
          if (paused) pause(alice);
          compose(alice, "compositionupdate", "Zed");
          readOver(alice, caret, caret, "Zed");
          if (paused) pause(alice);
          compose(alice, "compositionupdate", "Zed\nMore");
          readOver(alice, caret, caret + 3, "Zed\nMore");
          sync();
          placeCaret(bob, before(bob.state.doc, "Zed") + "Zed".length);
          typeText(bob, "Peer");
          const peerMarks = marksOver(bob.state.doc, "Peer");
          sync();
          if (paused) pause(alice);
          compose(alice, "compositionend", "Zed\nMore");
          // Waits for the repair, which runs in the `setTimeout` compositionend sets.
          await endOfTask();
          sync();
          const committed = [[block, `Alpha PeerZed${lineBreak}MoreBravo`]];
          for (const view of [alice, bob]) expect(blocks(view.state.doc)).toEqual(committed);
          pressKey(alice, "Mod-z");
          sync();
          const undone = alice.state.doc;
          expect(undone.textContent).not.toContain("Zed");
          expect(undone.textContent).not.toContain("More");
          expect(undone.textContent.split("Peer"), "Peer stays once").toHaveLength(2);
          expect(marksOver(undone, "Peer")).toEqual(peerMarks);
          expect(blocks(undone)).toEqual([[block, "Alpha PeerBravo"]]);
          expect(undone.toJSON()).toEqual(bob.state.doc.toJSON());
          pressKey(alice, "Mod-Shift-z");
          sync();
          for (const view of [alice, bob]) expect(blocks(view.state.doc)).toEqual(committed);
        },
        SHARED_UNDO
      );
    });
  }
}

// Two editors with shared Undo: the cancel keeps the other person's words where they typed them,
// and leaves no step of its own. The row fails where an Undo after the cancel brings back the
// browser's reads of the composition (the cancel left a step, or a part of one after a pause), or
// takes Peer out, or where the two editors end apart.
for (const [pace, paused] of PACES) {
  for (const { block, seed } of COMPOSED_IN) {
    test(`under shared Undo, a multiline composition in a ${block} cancelled ${pace} while another person types Peer in it keeps Peer in both editors, and an Undo after it brings back none of the composition`, async () => {
      await withTwoEditors(
        seed,
        async ({ alice, bob, sync }) => {
          const caret = before(alice.state.doc, "Bravo");
          placeCaret(alice, caret);
          compose(alice, "compositionstart");
          if (paused) pause(alice);
          compose(alice, "compositionupdate", "Zed");
          readOver(alice, caret, caret, "Zed");
          if (paused) pause(alice);
          compose(alice, "compositionupdate", "Zed\nM");
          readOver(alice, caret, caret + 3, "Zed\nM");
          sync();
          placeCaret(bob, before(bob.state.doc, "Zed") + "Zed".length);
          typeText(bob, "Peer");
          sync();
          if (paused) pause(alice);
          compose(alice, "compositionend");
          // Waits for the repair, which runs in the `setTimeout` compositionend sets.
          await endOfTask();
          sync();
          const cancelled = [[block, "Alpha PeerBravo"]];
          for (const view of [alice, bob]) expect(blocks(view.state.doc)).toEqual(cancelled);
          pressKey(alice, "Mod-z");
          sync();
          for (const view of [alice, bob]) expect(blocks(view.state.doc)).toEqual(cancelled);
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
        },
        SHARED_UNDO
      );
    });
  }
}

// Two editors with shared Undo: the other person types in another paragraph while the composition
// grows. The row fails where the composing editor's Undo leaves a part of the composition (a pause
// split its reads and its repair into steps) or takes the other person's words out.
for (const [pace, paused] of PACES) {
  test(`under shared Undo, a composition of Zed\\nMore committed ${pace} while another person types in another paragraph is taken back by one Undo, which keeps their words`, async () => {
    await withTwoEditors(
      TWO_PARAGRAPHS,
      async ({ alice, bob, sync }) => {
        const caret = before(alice.state.doc, "Bravo");
        placeCaret(alice, caret);
        compose(alice, "compositionstart");
        if (paused) pause(alice);
        compose(alice, "compositionupdate", "Zed");
        readOver(alice, caret, caret, "Zed");
        sync();
        typeKeys(bob, before(bob.state.doc, "Charlie") + "Charlie".length, "Peer");
        sync();
        if (paused) pause(alice);
        compose(alice, "compositionupdate", "Zed\nMore");
        readOver(alice, caret, caret + 3, "Zed\nMore");
        if (paused) pause(alice);
        compose(alice, "compositionend", "Zed\nMore");
        // Waits for the repair, which runs in the `setTimeout` compositionend sets.
        await endOfTask();
        sync();
        for (const view of [alice, bob]) {
          expect(blocks(view.state.doc)).toEqual([
            ["paragraph", "Alpha Zed⏎MoreBravo"],
            ["paragraph", "CharliePeer"],
          ]);
        }
        pressKey(alice, "Mod-z");
        sync();
        for (const view of [alice, bob]) {
          expect(blocks(view.state.doc)).toEqual([
            ["paragraph", "Alpha Bravo"],
            ["paragraph", "CharliePeer"],
          ]);
        }
        expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
      },
      SHARED_UNDO
    );
  });
}

/** Sends a composition event carrying `data` through ProseMirror's own listener on the editable,
 *  as the page does, so that ProseMirror composes from a `compositionstart` until a
 *  `compositionend` reaches that listener; `compose` offers the event to the handlers alone. */
function composeOnThePage(
  view: EditorView,
  type: "compositionend" | "compositionstart" | "compositionupdate",
  data = ""
): void {
  view.dom.dispatchEvent(Object.assign(new window.CompositionEvent(type), { data }));
}

/** `growToLineBreak` at `caret`, its events sent through ProseMirror's own listener. Chromium then
 *  loses the composition as ProseMirror draws the split blocks again, and sends no event of it
 *  after these, not even for a cancel. */
function growOnThePage(view: EditorView, caret: number): void {
  composeOnThePage(view, "compositionstart");
  composeOnThePage(view, "compositionupdate", "Zed");
  readOver(view, caret, caret, "Zed");
  composeOnThePage(view, "compositionupdate", "Zed\nM");
  readOver(view, caret, caret + 3, "Zed\nM");
}

/** A keydown of Escape on the editable, through ProseMirror's own listener and on to the page, as
 *  Chromium sends it: with key code 27, and `isComposing` true where the browser still holds the
 *  composition. The task checkboxes' keydown handler asks whether the event is a `KeyboardEvent`,
 *  so for the press that global is the window's, as for `pressKey`. */
function pressEscape(view: EditorView, isComposing = false): KeyboardEvent {
  return keyOnThePage(view, "Escape", 27, { isComposing });
}

/** Counts each keydown that reaches the page past the editable, where a host's own handlers of
 *  keys hear it. */
function keysOnThePage(view: EditorView): () => number {
  let heard = 0;
  view.dom.ownerDocument.addEventListener("keydown", () => {
    heard += 1;
  });
  return () => heard;
}

// Chromium loses a composition whose text holds a line break as ProseMirror draws the split blocks
// again: a Chromium trace of Zed and then Zed\nM showed the input method's cancel send no update,
// input or compositionend, and the Escape the person then pressed reach the editable marked as no
// part of a composition while ProseMirror still composed.
test("Escape on a multiline composition that Chromium lost cancels it: the document and its selection come back, ProseMirror composes no more, and the key goes no further", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ press, view }) => {
    const caret = insideAParagraph.caret(view.state.doc);
    placeCaret(view, caret);
    const original = view.state;
    growOnThePage(view, caret);
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "Alpha Zed"],
      ["paragraph", "MBravo"],
    ]);
    expect(view.composing).toBe(true);
    const page = keysOnThePage(view);
    const escapeKey = pressEscape(view);
    expect(escapeKey.defaultPrevented, "the key's default is prevented").toBe(true);
    expect(page(), "the key does not reach the page").toBe(0);
    expect(view.composing, "ProseMirror's composition has ended").toBe(false);
    // The cancellation repair runs in the task the cancel schedules, as at a compositionend.
    await endOfTask();
    expect(view.state.doc.toJSON()).toEqual(original.doc.toJSON());
    expect(view.state.selection.toJSON()).toEqual(original.selection.toJSON());
    pressEscape(view);
    expect(page(), "a later Escape is the editor's own, and reaches the page").toBe(1);
    expect(view.state.doc.toJSON()).toEqual(original.doc.toJSON());
    press("Mod-z");
    expect(view.state.doc.toJSON()).toEqual(original.doc.toJSON());
  });
});

test("Escape on a multiline composition that Chromium lost while another person typed in it keeps their text and marks, and both editors converge", async () => {
  await withTwoEditors(TWO_PARAGRAPHS, async ({ alice, bob, sync }) => {
    const caret = before(alice.state.doc, "Bravo");
    placeCaret(alice, caret);
    growOnThePage(alice, caret);
    sync();
    placeCaret(bob, before(bob.state.doc, "Zed") + "Zed".length);
    typeText(bob, "Peer");
    const peerMarks = bob.state.doc
      .nodeAt(before(bob.state.doc, "Peer"))
      ?.marks.map((mark) => mark.toJSON());
    expect(peerMarks).toEqual([
      bob.state.schema.marks.proofAuthored.create({ by: "human:bob" }).toJSON(),
    ]);
    sync();
    expect(pressEscape(alice).defaultPrevented, "the key's default is prevented").toBe(true);
    // Repairs all of the composing editor's reads, mapped over Bob's relayed change.
    await endOfTask();
    sync();
    for (const view of [alice, bob]) {
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha PeerBravo"],
        ["paragraph", "Charlie"],
      ]);
      expect(
        view.state.doc.nodeAt(before(view.state.doc, "Peer"))?.marks.map((mark) => mark.toJSON())
      ).toEqual(peerMarks);
    }
    expect(alice.composing, "ProseMirror's composition has ended").toBe(false);
    expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
  });
});

// A Chromium trace of Zed\nMore composed in a code block, where the line break is a line feed of
// the text, showed the browser holding the composition on: Escape came marked as part of it, and
// the composition stayed, with no compositionend.
test("Escape that Chromium marks as part of a multiline composition it still holds in a code block is left to the browser", async () => {
  await withMarksEditor("```\nAlpha Bravo\n```", async ({ view }) => {
    const caret = before(view.state.doc, "Bravo");
    placeCaret(view, caret);
    composeOnThePage(view, "compositionstart");
    composeOnThePage(view, "compositionupdate", "Zed\nMore");
    readOver(view, caret, caret, "Zed\nMore");
    const composed = view.state.doc;
    expect(blocks(composed)).toEqual([["code_block", "Alpha Zed\nMoreBravo"]]);
    const page = keysOnThePage(view);
    const escapeKey = pressEscape(view, true);
    expect(escapeKey.defaultPrevented, "the browser's own Escape goes ahead").toBe(false);
    expect(page(), "the key reaches the page").toBe(1);
    expect(view.composing, "ProseMirror still composes").toBe(true);
    // Gives a cancellation repair the task in which it would run.
    await endOfTask();
    expect(view.state.doc.toJSON()).toEqual(composed.toJSON());
  });
});

// Escape takes nothing back where no composition the plugin records held a line break: with no
// composition it is the editor's own key, and on a composition of Zed it stays the browser's.
for (const composed of [false, true]) {
  test(`Escape ${composed ? "on a composition of Zed" : "with no composition"} changes nothing and reaches the page`, async () => {
    await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
      const caret = insideAParagraph.caret(view.state.doc);
      placeCaret(view, caret);
      if (composed) {
        composeOnThePage(view, "compositionstart");
        composeOnThePage(view, "compositionupdate", "Zed");
        readOver(view, caret, caret, "Zed");
      }
      const { doc } = view.state;
      const page = keysOnThePage(view);
      pressEscape(view);
      expect(page(), "the key reaches the page").toBe(1);
      expect(view.composing).toBe(composed);
      // Gives a cancellation repair the task in which it would run.
      await endOfTask();
      expect(view.state.doc.toJSON()).toEqual(doc.toJSON());
    });
  });
}

/** A composition of Zed before Bravo, then `words` once Chromium has started it again, through
 *  ProseMirror's own listeners: the plugin records it as one composition that started again. */
function zedStartedAgain(view: EditorView, caret: number, words = "Zeds"): void {
  composeOnThePage(view, "compositionstart");
  growAt(view, caret, ["Zed"]);
  composeOnThePage(view, "compositionstart");
  composeOnThePage(view, "compositionupdate", words);
  readOver(view, caret, caret + "Zed".length, words);
}

// Escape cancels only a composition that held a line break. On a restarted composition of one
// line, the key reaches the browser and the page without taking the composed words back.
test("Escape on a composition of one line that Chromium started again changes nothing and reaches the page", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const caret = insideAParagraph.caret(view.state.doc);
    placeCaret(view, caret);
    zedStartedAgain(view, caret);
    const { doc } = view.state;
    const page = keysOnThePage(view);
    expect(pressEscape(view).defaultPrevented, "the key's default goes ahead").toBe(false);
    expect(page(), "the key reaches the page").toBe(1);
    expect(view.composing, "ProseMirror still composes").toBe(true);
    // Gives a cancellation repair the task in which it would run.
    await endOfTask();
    expect(view.state.doc.toJSON()).toEqual(doc.toJSON());
  });
});

// A plain insert with no keydown is the commit of a restarted composition, even where the input
// method chooses a candidate no update carried. The row fails where `shi` stays beside `是`, or
// where ProseMirror still composes after the commit.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a dropped composition commits a candidate different from its last update with no keydown`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async (editor) => {
        const { view } = editor;
        const caret = insideAParagraph.caret(view.state.doc);
        placeCaret(view, caret);
        zedStartedAgain(view, caret, "shi");
        expect(typeOnThePage(view, "是").defaultPrevented, "the commit is prevented").toBe(true);
        expect(view.composing, "ProseMirror stops composing").toBe(false);
        await endOfTask();
        undoesTo(editor, undo, [["paragraph", "Alpha 是Bravo"]], [[["paragraph", "Alpha Bravo"]]]);
      },
      { undo }
    );
  });
}

// The keydown commits the composed x first. The browser then types another x, including with
// Option or AltGr, over the repaired document. Both characters stay once in the text's Undo step.
// The row fails where the key waits as no commit and ProseMirror still composes after it.
for (const undo of ["local", "shared"] as const) {
  for (const alt of [false, true]) {
    test(`${undo === "shared" ? "under shared Undo, " : ""}a typed key equal to a restarted composition's last update${alt ? ", typed with Option or AltGr," : ""} commits the composition at keydown and types its own character after it`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async (editor) => {
          const { view } = editor;
          const caret = insideAParagraph.caret(view.state.doc);
          placeCaret(view, caret);
          zedStartedAgain(view, caret, "x");
          const key = new window.KeyboardEvent("keydown", {
            altKey: alt,
            bubbles: true,
            cancelable: true,
            isComposing: false,
            key: "x",
            keyCode: 88,
          });
          withDomGlobals(["KeyboardEvent"], () => view.dom.dispatchEvent(key));
          expect(view.composing, "the keydown ends the composition first").toBe(false);
          expect(blocks(view.state.doc), "the composed x is repaired before typing").toEqual([
            ["paragraph", "Alpha xBravo"],
          ]);
          expect(
            typeOnThePage(view, "x").defaultPrevented,
            "the key goes in without an input-rule run"
          ).toBe(true);
          expect(view.composing, "the typed key is outside the composition").toBe(false);
          // Gives a repair the task in which it would run.
          await endOfTask();
          expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha xxBravo"]]);
          composeOnThePage(view, "compositionend", "x");
          expect(view.composing, "a later end leaves ProseMirror no longer composing").toBe(false);
          // Waits for the repair, which runs in the `setTimeout` the end sets.
          await endOfTask();
          const typed = [["paragraph", "Alpha xxBravo"]];
          expect(blocks(view.state.doc), "the composed x once, and the typed key").toEqual(typed);
          expect(
            marksBetween(view.state.doc, caret, caret + 2),
            "the composition and the typed key both carry authorship"
          ).toEqual(typedLines("xx"));
          undoesTo(editor, undo, typed, [[["paragraph", "Alpha Bravo"]]]);
        },
        { undo }
      );
    });
  }
}

/** A keydown through the editable's capture and bubble listeners. Browser defaults, which
 *  happy-dom does not implement, are applied by the rows only when the editor leaves them to it. */
function keyOnThePage(
  view: EditorView,
  key: string,
  keyCode: number,
  held: KeyboardEventInit = {}
): KeyboardEvent {
  const event = new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    key,
    keyCode,
    ...held,
  });
  withDomGlobals(["KeyboardEvent"], () => view.dom.dispatchEvent(event));
  return event;
}

/** A press of the mouse on the editable, through its capture listeners and ProseMirror's own
 *  handler of it, which stops ProseMirror's composing (`forceDOMFlush`) before it reads where the
 *  press lands. happy-dom lays nothing out, so the view's `posAtCoords` answers no position for the
 *  press, and the rows put the caret where the press puts it. */
function pressOnThePage(view: EditorView): void {
  view.posAtCoords = () => null;
  try {
    view.dom.dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true, cancelable: true }));
  } finally {
    Reflect.deleteProperty(view, "posAtCoords");
  }
}

/** A paste or a cut of a menu, which reaches the editable with no key, through its capture
 *  listeners and ProseMirror's own, its clipboard holding `text` as plain text. Where no handler
 *  takes it, the browser's own edit is applied as ProseMirror reads it: a pasted `text` put in at
 *  the caret (`typeText`), or the selection taken out; with `native` false, as for an event a
 *  page's script sends, which the browser makes no edit for, nothing is. */
function clipboardOnThePage(
  view: EditorView,
  type: "cut" | "paste",
  text = "",
  native = true
): ClipboardEvent {
  const clipboardData = new window.DataTransfer();
  if (text) clipboardData.setData("text/plain", text);
  const event = new window.ClipboardEvent(type, { bubbles: true, cancelable: true, clipboardData });
  withDomGlobals(DOM_GLOBALS, () => view.dom.dispatchEvent(event));
  if (event.defaultPrevented || !native) return event;
  if (type === "paste") typeText(view, text);
  else view.dispatch(view.state.tr.deleteSelection());
  return event;
}

/** A drop of `text`, dragged in from another window, on the editable with the pointer at the
 *  position `at` answers when the drop is read: through the editable's capture listeners, as the
 *  page sends it, and then to ProseMirror's own handlers, as `drag` in `./paste.ts` hands it, which
 *  leaves out the drop indicator's own listener on the editable, whose timer would hide its line
 *  once the editor is gone. happy-dom lays nothing out, and its `DragEvent` carries neither a
 *  payload nor coordinates, so the view's `posAtCoords` answers `at`, and the drop indicator, which
 *  drops between blocks at the edge nearest the pointer by their boxes, finds every edge at the
 *  pointer and takes the first, before the first block. */
function dropOnThePage(view: EditorView, text: string, at: () => number): DragEvent {
  const dataTransfer = new window.DataTransfer();
  dataTransfer.setData("text/plain", text);
  const event = new window.DragEvent("drop", { bubbles: true, cancelable: true });
  Object.defineProperties(event, {
    clientX: { value: 0 },
    clientY: { value: 0 },
    dataTransfer: { value: dataTransfer },
  });
  const handOn = (dropped: Event) => {
    dropped.stopImmediatePropagation();
    view.dispatchEvent(dropped);
  };
  view.posAtCoords = () => ({ inside: -1, pos: at() });
  view.dom.addEventListener("drop", handOn, true);
  try {
    withDomGlobals(DOM_GLOBALS, () => view.dom.dispatchEvent(event));
  } finally {
    view.dom.removeEventListener("drop", handOn, true);
    Reflect.deleteProperty(view, "posAtCoords");
  }
  return event;
}

// Chromium can drop a multiline or restarted composition while ProseMirror still composes it. A key
// outside it first commits its last update, so each key's own handlers and the browser's own action
// work on the repaired document. These rows fail where the act is read as one of the composition's
// edits: the repair then takes back a deletion, Enter or a moved caret, puts a key in after the
// composed text, runs a rule on a key, or lets a shortcut swallow the commit.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a dropped composition commits before a typed key, and Backspace never brings the deleted key back`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async (editor) => {
        const { view } = editor;
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        keyOnThePage(view, "x", 88);
        expect(view.composing).toBe(false);
        expect(blocks(view.state.doc)).toEqual(withCharlie("Alpha Zed⏎MoreBravo"));
        expect(typeOnThePage(view, "x").defaultPrevented).toBe(true);
        const backspace = keyOnThePage(view, "Backspace", 8);
        if (!backspace.defaultPrevented) {
          const at = view.state.selection.head;
          view.dispatch(view.state.tr.delete(at - 1, at));
        }
        composeOnThePage(view, "compositionend", "Zed\nMore");
        await endOfTask();
        const done = withCharlie("Alpha Zed⏎MoreBravo");
        expect(blocks(view.state.doc)).toEqual(done);
        undoesTo(editor, undo, done, [withCharlie("Alpha Bravo")]);
      },
      { undo }
    );
  });

  // An Enter acts once on the repaired document, as Enter acts after a commit.
  test(`under ${undo} Undo, a dropped composition commits before Enter, whose keymap splits the repaired document`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ view }) => {
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        expect(keyOnThePage(view, "Enter", 13).defaultPrevented, "the Enter keymap runs").toBe(
          true
        );
        expect(view.composing).toBe(false);
        composeOnThePage(view, "compositionend", "Zed\nMore");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha Zed⏎More"],
          ["paragraph", "Bravo"],
          ["paragraph", "Charlie"],
        ]);
      },
      { undo }
    );
  });

  // A word deletion right after the repair takes only the word before the caret.
  test(`under ${undo} Undo, a dropped composition commits before a word deletion, which takes only More`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ view }) => {
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        keyOnThePage(view, "Backspace", 8, { ctrlKey: true });
        expect(view.composing).toBe(false);
        const to = view.state.selection.head;
        const deletion = new window.InputEvent("beforeinput", {
          bubbles: true,
          cancelable: true,
          inputType: "deleteWordBackward",
        });
        view.dom.dispatchEvent(deletion);
        if (!deletion.defaultPrevented) view.dispatch(view.state.tr.delete(to - "More".length, to));
        composeOnThePage(view, "compositionend", "Zed\nMore");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual(withCharlie("Alpha Zed⏎Bravo"));
      },
      { undo }
    );
  });

  test(`under ${undo} Undo, a dropped composition commits before ArrowLeft twice, then x follows the moved caret`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ view }) => {
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        for (let count = 0; count < 2; count += 1) {
          const arrow = keyOnThePage(view, "ArrowLeft", 37);
          expect(view.composing, "the repair precedes the arrow's default").toBe(false);
          if (!arrow.defaultPrevented) placeCaret(view, view.state.selection.head - 1);
        }
        keyOnThePage(view, "x", 88);
        typeOnThePage(view, "x");
        composeOnThePage(view, "compositionend", "Zed\nMore");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual(withCharlie("Alpha Zed⏎MoxreBravo"));
      },
      { undo }
    );
  });

  // A press of the mouse commits nothing: ProseMirror's own handler of it stops ProseMirror's
  // composing, and the key after it commits the composition Chromium dropped and acts at the caret
  // the press put in Charlie, outside the composition. The row fails where the press commits the
  // composition, or where x goes in after the composed text, where the repair puts the caret.
  test(`under ${undo} Undo, a click inside Charlie commits nothing of a dropped composition, and the key after it commits the composition and goes in at the clicked caret`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ view }) => {
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        const reads = blocks(view.state.doc);
        pressOnThePage(view);
        expect(blocks(view.state.doc), "the press commits nothing").toEqual(reads);
        expect(view.composing, "ProseMirror's handler of the press stops its composing").toBe(
          false
        );
        placeCaret(view, before(view.state.doc, "Charlie") + 3);
        keyOnThePage(view, "x", 88);
        expect(blocks(view.state.doc), "the key commits the composition first").toEqual(
          withCharlie("Alpha Zed⏎MoreBravo")
        );
        typeOnThePage(view, "x");
        composeOnThePage(view, "compositionend", "Zed\nMore");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha Zed⏎MoreBravo"],
          ["paragraph", "Chaxrlie"],
        ]);
      },
      { undo }
    );
  });

  // Chromium commits a composition it still holds itself once a press moves the caret, with its own
  // compositionend, after ProseMirror's handler of the press has stopped ProseMirror's composing.
  // The press commits nothing, and the end puts the composed text in once. The row fails where the
  // press commits the composition's last update before the browser's own commit.
  test(`under ${undo} Undo, a click on a composition Chromium still holds, started again after its line break, commits nothing, and Chromium's own end puts the composed text in once`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async (editor) => {
        const { view } = editor;
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        composeOnThePage(view, "compositionstart");
        growAt(view, caret, ["Zed", "Zed\nMore"]);
        composeOnThePage(view, "compositionstart");
        composeOnThePage(view, "compositionupdate", "Zed\nMore");
        const reads = blocks(view.state.doc);
        pressOnThePage(view);
        expect(blocks(view.state.doc), "the press commits nothing").toEqual(reads);
        composeOnThePage(view, "compositionend", "Zed\nMore");
        expect(blocks(view.state.doc), "the end waits for its task").toEqual(reads);
        await endOfTask();
        undoesTo(editor, undo, withCharlie("Alpha Zed⏎MoreBravo"), [withCharlie("Alpha Bravo")]);
      },
      { undo }
    );
  });

  // The next native composition must keep its anchor in the paragraph Chromium drew. Its start
  // redraws nothing; its end repairs the dropped composition and then writes its own text.
  test(`under ${undo} Undo, a composition started after a click inside Charlie defers the dropped repair until its end, and both compositions' text stays once`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ view }) => {
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        pressOnThePage(view);
        placeCaret(view, before(view.state.doc, "Charlie") + 3);
        const reads = view.state.doc;
        composeOnThePage(view, "compositionstart");
        expect(view.state.doc.eq(reads), "the new start redraws nothing").toBe(true);
        const at = before(view.state.doc, "Charlie") + 3;
        expect(view.state.selection.head, "the caret stays where the click put it").toBe(at);
        composeOnThePage(view, "compositionupdate", "Two");
        readOver(view, at, at, "Two");
        composeOnThePage(view, "compositionend", "Two");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha Zed⏎MoreBravo"],
          ["paragraph", "ChaTworlie"],
        ]);
      },
      { undo }
    );
  });

  // The key after a click acts where the click put the caret, at either end of the text the
  // composition's own steps put in and inside it too: a caret inside that text goes to the same
  // offset of the committed text, where the text the composition shows is the committed text. The
  // rows fail where the edges count as inside the composition, or a caret inside it is left after
  // the committed text, which puts x after More (`Alpha Zed⏎MorexBravo`).
  for (const [where, clicked, typed] of [
    ["right before the composed text", 0, "Alpha xZed⏎MoreBravo"],
    ["between Zed and the line break", "Zed".length, "Alpha Zedx⏎MoreBravo"],
  ] as const) {
    test(`under ${undo} Undo, after a click ${where} of a dropped composition of Zed\\nMore, the key commits it and x goes in at the clicked caret`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async ({ view }) => {
          placeCaret(view, before(view.state.doc, "Bravo"));
          composeOnThePage(view, "compositionstart");
          growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
          pressOnThePage(view);
          placeCaret(view, before(view.state.doc, "Zed") + clicked);
          keyOnThePage(view, "x", 88);
          expect(blocks(view.state.doc), "the key commits the composition first").toEqual(
            withCharlie("Alpha Zed⏎MoreBravo")
          );
          typeOnThePage(view, "x");
          await endOfTask();
          expect(blocks(view.state.doc)).toEqual(withCharlie(typed));
        },
        { undo }
      );
    });
  }

  // Where the text the composition shows is not the committed text, as reads Chromium doubled as
  // it started the composition again (`Alpha Zed`, `MoreZed`, `MoresBravo`), no place in it is one
  // of the committed text's: a caret clicked inside it goes after the committed text.
  test(`under ${undo} Undo, after a click inside the doubled reads of a composition Chromium started again, the key commits it and x goes in after the committed text`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ view }) => {
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        composeOnThePage(view, "compositionstart");
        growAt(view, caret, ["Zed", "Zed\nMore"]);
        startedAgain(view, "Zed\nMores", before(view.state.doc, "More") + "More".length);
        pressOnThePage(view);
        placeCaret(view, before(view.state.doc, "MoreZed") + 2);
        keyOnThePage(view, "x", 88);
        typeOnThePage(view, "x");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual(withCharlie("Alpha Zed⏎MoresxBravo"));
      },
      { undo }
    );
  });

  // A new native composition in Bravo keeps its anchor in the doubled reads until its end.
  // The repair then puts its text at the clicked place in the settled document, not at the end
  // of the older composition. The control clicks immediately after the composed text.
  for (const [where, clicked, done] of [
    ["inside Bravo", "Bra".length, "Alpha Zed⏎MoresBraQuvo"],
    ["right after the composed text", 0, "Alpha Zed⏎MoresQuBravo"],
  ] as const) {
    test(`under ${undo} Undo, a new composition after a click ${where} goes in at the clicked caret, with the older repair deferred until its end, and each text stands once`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async ({ view }) => {
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          composeOnThePage(view, "compositionstart");
          growAt(view, caret, ["Zed", "Zed\nMore"]);
          startedAgain(view, "Zed\nMores", before(view.state.doc, "More") + "More".length);
          expect(blocks(view.state.doc), "Chromium's reads").toEqual([
            ["paragraph", "Alpha Zed"],
            ["paragraph", "MoreZed"],
            ["paragraph", "MoresBravo"],
            ["paragraph", "Charlie"],
          ]);
          pressOnThePage(view);
          placeCaret(view, before(view.state.doc, "Bravo") + clicked);
          const reads = view.state.doc;
          composeOnThePage(view, "compositionstart");
          expect(view.state.doc.eq(reads), "the new start redraws nothing").toBe(true);
          const at = before(view.state.doc, "Bravo") + clicked;
          expect(view.state.selection.head, "the caret stays where the click put it").toBe(at);
          growAt(view, at, ["Q", "Qu"]);
          composeOnThePage(view, "compositionend", "Qu");
          await endOfTask();
          expect(blocks(view.state.doc)).toEqual(withCharlie(done));
        },
        { undo }
      );
    });
  }

  // Another person's change made while the composition was dropped, here Bob's Q after Charlie,
  // is no part of the text the composition shows. A click inside Charlie is outside that text, and
  // x goes in there. The row fails where the least range that differs from the document before the
  // composition, which runs from the composition to Bob's Q, is taken as the composition's: the
  // click then counts as inside it, and x goes in after More.
  test(`under ${undo} Undo in two editors, after a click inside Charlie, where another person typed Q while a composition of Zed\\nMore was dropped, the key commits it and x goes in at the clicked caret`, async () => {
    await withTwoEditors(
      TWO_PARAGRAPHS,
      async ({ alice, bob, sync }) => {
        placeCaret(alice, before(alice.state.doc, "Bravo"));
        composeOnThePage(alice, "compositionstart");
        growAt(alice, alice.state.selection.from, ["Zed", "Zed\nMore"]);
        sync();
        typeKeys(bob, before(bob.state.doc, "Charlie") + "Charlie".length, "Q");
        sync();
        pressOnThePage(alice);
        placeCaret(alice, before(alice.state.doc, "Charlie") + "Cha".length);
        keyOnThePage(alice, "x", 88);
        typeOnThePage(alice, "x");
        await endOfTask();
        sync();
        for (const view of [alice, bob]) {
          expect(blocks(view.state.doc)).toEqual([
            ["paragraph", "Alpha Zed⏎MoreBravo"],
            ["paragraph", "ChaxrlieQ"],
          ]);
        }
        expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
      },
      { awareness: true, undo }
    );
  });

  // The composition replaces the selection it began over, as a commit does, before x is typed.
  // The Escape after x is the editor's own: no dropped composition is left for it to cancel.
  test(`under ${undo} Undo, a dropped composition over Bravo commits the selection before x is typed`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async (editor) => {
        const { view } = editor;
        const caret = before(view.state.doc, "Bravo");
        view.dispatch(
          view.state.tr.setSelection(
            TextSelection.create(view.state.doc, caret, caret + "Bravo".length)
          )
        );
        composeOnThePage(view, "compositionstart");
        composeOnThePage(view, "compositionupdate", "Zed\nMore");
        readOver(view, caret, caret + "Bravo".length, "Zed\nMore");
        // A native read also leaves the page's caret after the text that replaced the selection.
        placeCaret(view, before(view.state.doc, "More") + "More".length);
        keyOnThePage(view, "x", 88);
        expect(view.composing).toBe(false);
        typeOnThePage(view, "x");
        pressEscape(view);
        await endOfTask();
        undoesTo(editor, undo, withCharlie("Alpha Zed⏎Morex"), [withCharlie("Alpha Bravo")]);
      },
      { undo }
    );
  });

  // ProseMirror alone reads a key typed while it composes, where no input rule runs, which leaves
  // `Alpha **Zed**Bravo` with no strong mark. The key that ends the composition still runs no rule;
  // the next key does.
  test(`under ${undo} Undo, a dropped composition commits **Zed* before the typed *, which stays literal with no strong mark, as a key read while composing does`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async ({ view }) => {
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        zedStartedAgain(view, caret, "**Zed*");
        keyOnThePage(view, "*", 56, { shiftKey: true });
        expect(view.composing).toBe(false);
        typeOnThePage(view, "*");
        await endOfTask();
        expect(view.state.doc.textContent).toBe("Alpha **Zed**Bravo");
        const at = before(view.state.doc, "Zed");
        expect(view.state.doc.rangeHasMark(at, at + 3, view.state.schema.marks.strong)).toBe(false);
        // A later key runs input rules normally: it completes bold text in another paragraph.
        const end = view.state.doc.content.size - 1;
        view.dispatch(view.state.tr.split(end));
        typeText(view, "**Next*");
        keyOnThePage(view, "*", 56, { shiftKey: true });
        expect(typeOnThePage(view, "*").defaultPrevented).toBe(false);
        const next = before(view.state.doc, "Next");
        expect(view.state.doc.rangeHasMark(next, next + 4, view.state.schema.marks.strong)).toBe(
          true
        );
      },
      { undo }
    );
  });

  // The space that ends the dropped composition turns no marker into a list, as a space read while
  // composing does not.
  for (const marker of ["-", "1."]) {
    test(`under ${undo} Undo, a dropped composition of ${marker} commits before a typed space without firing the block rule`, async () => {
      await withMarksEditor(
        "Bravo",
        async ({ view }) => {
          placeCaret(view, 1);
          zedStartedAgain(view, 1, marker);
          keyOnThePage(view, " ", 32);
          expect(view.composing).toBe(false);
          typeOnThePage(view, " ");
          await endOfTask();
          expect(blocks(view.state.doc)).toEqual([["paragraph", `${marker} Bravo`]]);
          expect(view.state.doc.firstChild?.type.name).toBe("paragraph");
        },
        { undo }
      );
    });
  }

  for (const meta of [false, true]) {
    test(`under ${undo} Undo, a dropped composition commits before ${meta ? "Cmd" : "Ctrl"}+B so no shortcut swallows its commit`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async ({ view }) => {
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          zedStartedAgain(view, caret, "b");
          keyOnThePage(view, "b", 66, meta ? { metaKey: true } : { ctrlKey: true });
          expect(view.composing, "the shortcut sees an ended composition").toBe(false);
          expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha bBravo"]]);
          await endOfTask();
          expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha bBravo"]]);
        },
        { undo }
      );
    });
  }

  // Keys the browser gives an input method, and modifiers and dead keys alone, leave the dropped
  // composition to it; a key that acts on the page commits it first.
  for (const act of ["Backspace", "ArrowLeft"] as const) {
    test(`under ${undo} Undo, excluded keys leave a dropped composition alone, then ${act} commits it before acting`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async ({ view }) => {
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          composeOnThePage(view, "compositionstart");
          growAt(view, caret, ["Zed", "Zed\nMore"]);
          const original = view.state.doc.toJSON();
          for (const [key, code, held] of [
            ["a", 229, {}],
            ["Process", 0, {}],
            ["a", 65, { isComposing: true }],
            ["Shift", 16, {}],
            ["Control", 17, {}],
            ["Alt", 18, {}],
            ["Meta", 91, {}],
            ["CapsLock", 20, {}],
            ["AltGraph", 225, {}],
            ["Fn", 0, {}],
            ["Dead", 0, {}],
          ] as const) {
            keyOnThePage(view, key, code, held);
            expect(view.composing, key).toBe(true);
            expect(view.state.doc.toJSON(), key).toEqual(original);
          }
          const event = keyOnThePage(view, act, act === "Backspace" ? 8 : 37);
          expect(view.composing, "the reader's act ends the composition").toBe(false);
          expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha Zed⏎MoreBravo"]]);
          if (!event.defaultPrevented) {
            const at = view.state.selection.head;
            if (act === "Backspace") view.dispatch(view.state.tr.delete(at - 1, at));
            else placeCaret(view, at - 1);
          }
          typeOnThePage(view, "x");
          await endOfTask();
          expect(blocks(view.state.doc)).toEqual([
            ["paragraph", act === "Backspace" ? "Alpha Zed⏎MorxBravo" : "Alpha Zed⏎MorxeBravo"],
          ]);
        },
        { undo }
      );
    });
  }
}

// A paste event while ProseMirror still composes a composition Chromium holds, as a page's script
// sends one, commits nothing: ProseMirror leaves a paste to the browser while it composes, and the
// browser makes no edit for such an event. Chromium then commits the composition itself, with its
// compositionend, or, as a real Chromium run showed once a commit first had ended the plugin's
// recording, as a plain insert of its text. The composed text stands once. The rows fail where
// the paste commits the composition first: ProseMirror then pastes Kilo, and the plain insert puts
// the composed text in a second time.
for (const undo of ["local", "shared"] as const) {
  for (const [commit, chromiumCommits] of [
    [
      "its compositionend",
      (view: EditorView) => composeOnThePage(view, "compositionend", "Zed\nMore"),
    ],
    ["a plain insert", (view: EditorView) => typeOnThePage(view, "Zed\nMore")],
  ] as const) {
    test(`under ${undo} Undo, a paste event while ProseMirror composes a composition of Zed\\nMore that Chromium holds commits nothing, and Chromium's commit with ${commit} puts the composed text in once`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async (editor) => {
          const { view } = editor;
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          composeOnThePage(view, "compositionstart");
          growAt(view, caret, ["Zed", "Zed\nMore"]);
          const reads = view.state.doc;
          const paste = clipboardOnThePage(view, "paste", "Kilo", false);
          expect(paste.defaultPrevented, "ProseMirror leaves the paste to the browser").toBe(false);
          expect(view.composing, "ProseMirror still composes").toBe(true);
          expect(view.state.doc.eq(reads), "the paste commits nothing").toBe(true);
          chromiumCommits(view);
          await endOfTask();
          undoesTo(editor, undo, withCharlie("Alpha Zed⏎MoreBravo"), [withCharlie("Alpha Bravo")]);
        },
        { undo }
      );
    });
  }
}

// A press during a composition Chromium still holds stops ProseMirror's composing, and a paste, a
// cut or a drop with no key after it, as a context menu's Paste after its right-click, commits
// nothing: its change goes in as a write of the host's does, apart from the composition's reads,
// as an Undo step of its own. Chromium then commits the composition as a plain insert of its text,
// which the plugin repairs once, keeping the act's change. Undo takes back the composed text, then
// the act. The rows fail where the act commits the composition first, which ends the recording,
// so that Chromium's insert puts the composed text in a second time, or where the act's change is
// read into the composition, whose repair takes it back: Kilo is lost, or arl comes back.
for (const undo of ["local", "shared"] as const) {
  for (const act of ["paste", "cut", "drop"] as const) {
    test(`under ${undo} Undo, a ${act} after a press on a composition of Zed\\nMore that Chromium holds commits nothing, and Chromium's plain insert of the composed text puts it in once and keeps the ${act}`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async (editor) => {
          const { view } = editor;
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          composeOnThePage(view, "compositionstart");
          growAt(view, caret, ["Zed", "Zed\nMore"]);
          pressOnThePage(view);
          expect(view.composing, "the press stops ProseMirror's composing").toBe(false);
          const charlie = before(view.state.doc, "Charlie");
          if (act === "paste") {
            placeCaret(view, charlie + "Cha".length);
            clipboardOnThePage(view, "paste", "Kilo");
          } else if (act === "drop") dropOnThePage(view, "Kilo", () => charlie);
          else {
            const { doc } = view.state;
            view.dispatch(
              view.state.tr.setSelection(TextSelection.create(doc, charlie + 2, charlie + 5))
            );
            clipboardOnThePage(view, "cut");
          }
          const [above, charlieAfter] =
            act === "paste"
              ? [[], ["paragraph", "ChaKilorlie"]]
              : act === "drop"
                ? [[["paragraph", "Kilo"]], ["paragraph", "Charlie"]]
                : [[], ["paragraph", "Chie"]];
          expect(outline(view.state.doc), "the act commits nothing").toEqual([
            ...above,
            ["paragraph", "Alpha Zed"],
            ["paragraph", "MoreBravo"],
            charlieAfter,
          ]);
          expect(typeOnThePage(view, "Zed\nMore").defaultPrevented, "the commit is prevented").toBe(
            true
          );
          await endOfTask();
          undoesTo(
            editor,
            undo,
            [...above, ["paragraph", "Alpha Zed⏎MoreBravo"], charlieAfter],
            [[...above, ["paragraph", "Alpha Bravo"], charlieAfter], withCharlie("Alpha Bravo")]
          );
        },
        { undo }
      );
    });
  }
}

// A press after Chromium dropped a composition, then a paste: the paste commits nothing, and its
// Kilo goes in at the caret, apart from the composition's reads, which stay until the key after it
// commits the composition, once. The repair keeps Kilo where it was pasted, and the key acts at the
// caret after it, as with no composition. The row fails where the paste commits the composition
// first, or where Kilo is read into the composition, whose repair at the key takes it back.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a paste after a press on a composition of Zed\\nMore that Chromium dropped commits nothing, and the key after it commits the composition once and acts after the pasted Kilo`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ view }) => {
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        composeOnThePage(view, "compositionstart");
        growAt(view, caret, ["Zed", "Zed\nMore"]);
        pressOnThePage(view);
        placeCaret(view, before(view.state.doc, "Charlie") + "Cha".length);
        clipboardOnThePage(view, "paste", "Kilo");
        expect(blocks(view.state.doc), "the paste commits nothing").toEqual([
          ["paragraph", "Alpha Zed"],
          ["paragraph", "MoreBravo"],
          ["paragraph", "ChaKilorlie"],
        ]);
        keyOnThePage(view, "x", 88);
        expect(blocks(view.state.doc), "the key commits the composition first").toEqual([
          ["paragraph", "Alpha Zed⏎MoreBravo"],
          ["paragraph", "ChaKilorlie"],
        ]);
        typeOnThePage(view, "x");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha Zed⏎MoreBravo"],
          ["paragraph", "ChaKiloxrlie"],
        ]);
      },
      { undo }
    );
  });
}

/** The editable losing focus: its `blur`, through its own listeners, ProseMirror's among them. */
function blurOnThePage(view: EditorView): void {
  view.dom.dispatchEvent(new window.FocusEvent("blur"));
}

// A press after Chromium dropped a composition, with no key after it, leaves the composition's
// reads split until an act commits it; the editable losing focus commits it, a task after the
// blur, with its last update, and leaves the caret where the press put it. The row fails where the
// blur commits nothing, which leaves `Alpha Zed` and `MoreBravo` apart.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a composition of Zed\\nMore that Chromium dropped is committed once as the editor loses focus after a press in Charlie, and the caret stays in Charlie`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async (editor) => {
        const { view } = editor;
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        composeOnThePage(view, "compositionstart");
        growAt(view, caret, ["Zed", "Zed\nMore"]);
        pressOnThePage(view);
        placeCaret(view, before(view.state.doc, "Charlie") + "Cha".length);
        blurOnThePage(view);
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual(withCharlie("Alpha Zed⏎MoreBravo"));
        expect(view.state.selection.head, "the caret stays where the press put it").toBe(
          before(view.state.doc, "Charlie") + "Cha".length
        );
        undoesTo(editor, undo, withCharlie("Alpha Zed⏎MoreBravo"), [withCharlie("Alpha Bravo")]);
      },
      { undo }
    );
  });
}

// The browser gives a composition it still holds its compositionend as the editable loses focus.
// The plugin looks a task after the blur, finds that end, and commits nothing itself: the end's
// repair puts the composed text in once. The row fails where the blur commits the composition in
// its own task, before the browser's end.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a composition of Zed\\nMore that Chromium holds after a press, ended by the browser's compositionend as the editor loses focus, goes in once, and the blur commits nothing early`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async (editor) => {
        const { view } = editor;
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        composeOnThePage(view, "compositionstart");
        growAt(view, caret, ["Zed", "Zed\nMore"]);
        pressOnThePage(view);
        const reads = view.state.doc;
        blurOnThePage(view);
        expect(view.state.doc.eq(reads), "the blur commits nothing in its own task").toBe(true);
        composeOnThePage(view, "compositionend", "Zed\nMore");
        await endOfTask();
        undoesTo(editor, undo, withCharlie("Alpha Zed⏎MoreBravo"), [withCharlie("Alpha Bravo")]);
      },
      { undo }
    );
  });
}

// The commit of a dropped composition that held a line break carries its line break. A plain
// insert of ok with no keydown, as dictation or an emoji picker sends it, is no commit of it: the
// composition commits its last update first, and ok goes in after it. The row fails where ok is
// taken as the commit, which leaves `Alpha okBravo`.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a plain insert of ok with no keydown while a composition of Zed\\nMore is dropped commits Zed\\nMore first and keeps ok after it`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async (editor) => {
        const { view } = editor;
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        composeOnThePage(view, "compositionstart");
        growAt(view, caret, ["Zed", "Zed\nMore"]);
        expect(typeOnThePage(view, "ok").defaultPrevented, "the plugin puts ok in itself").toBe(
          true
        );
        expect(view.composing, "the insert ends the composition first").toBe(false);
        await endOfTask();
        undoesTo(
          editor,
          undo,
          [["paragraph", "Alpha Zed⏎MoreokBravo"]],
          [[["paragraph", "Alpha Bravo"]]]
        );
      },
      { undo }
    );
  });
}

// A text inserted with no keydown, as dictation or an emoji picker sends it, during a dropped
// composition that held a line break comes with no key that ended the composition: once the
// composition is committed, it goes in through the input rules, as the same insert a task later
// does, so a whole `**Zed**` after the composed `Zed\nMore ` is a bold Zed, and `ok` stays plain
// text. The rows fail where the insert runs no rule, which leaves a literal `**Zed**`.
for (const undo of ["local", "shared"] as const) {
  for (const [words, put, marked] of [
    ["**Zed**", "Zed", ["strong"]],
    ["ok", "ok", []],
  ] as const) {
    test(`under ${undo} Undo, ${words} inserted with no keydown while a composition of Zed\\nMore is dropped goes in after the committed composition through the input rules`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async ({ view }) => {
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          composeOnThePage(view, "compositionstart");
          growAt(view, caret, ["Zed", "Zed\nMore "]);
          typeOnThePage(view, words);
          expect(view.composing, "the insert ends the composition first").toBe(false);
          await endOfTask();
          const { doc } = view.state;
          expect(blocks(doc)).toEqual([["paragraph", `Alpha Zed⏎More ${put}Bravo`]]);
          const at = before(doc, "More ") + "More ".length;
          const names = new Set<string>();
          doc.nodesBetween(at, at + put.length, (node) => {
            for (const mark of node.marks)
              if (mark.type.name !== "proofAuthored") names.add(mark.type.name);
          });
          expect([...names], `the marks on the inserted ${put}`).toEqual([...marked]);
          const composed = before(doc, "Zed");
          expect(
            doc.rangeHasMark(composed, composed + "Zed".length, doc.type.schema.marks.strong),
            "the composed Zed stays plain"
          ).toBe(false);
        },
        { undo }
      );
    });
  }
}

// The key that commits a dropped composition runs no input rule on its own insert, which comes in
// that key's task. A key the keymap takes, as Ctrl+B or Enter, sends no insert, and a text put in
// whole in a later task, as dictation sends it, runs the rules as any text put in whole does. The
// row fails where the key's mark waits for that insert, which then stays a literal `**Zed**`.
for (const undo of ["local", "shared"] as const) {
  for (const [name, key, code, held] of [
    ["Ctrl+B", "b", 66, { ctrlKey: true }],
    ["Enter", "Enter", 13, {}],
  ] as const) {
    test(`under ${undo} Undo, a dropped composition committed by ${name}, which the keymap takes, leaves **Zed** put in whole later to the input rules`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async ({ view }) => {
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          zedStartedAgain(view, caret, "Zed ");
          expect(keyOnThePage(view, key, code, held).defaultPrevented, "the keymap takes it").toBe(
            true
          );
          expect(view.composing).toBe(false);
          await endOfTask();
          typeOnThePage(view, "**Zed**");
          expect(view.state.doc.textContent).toBe("Alpha Zed ZedBravo");
          const { strong } = view.state.schema.marks;
          const bold: string[] = [];
          view.state.doc.descendants((node) => {
            if (node.isText && strong.isInSet(node.marks)) bold.push(node.text ?? "");
          });
          expect(bold, "the rule makes the second Zed bold").toEqual(["Zed"]);
        },
        { undo }
      );
    });
  }
}

// Under shared Undo, a host write the repair replays puts back its own content alone. A
// collaborator's X typed inside Tail stays once, where Bob typed it, and Undo of Tail takes back
// Tail alone. The row fails where the replay takes the inverse of the take-back, which holds Bob's
// X a second time, or where X goes back in before Tail, at the start of the write.
for (const cancelled of [false, true]) {
  for (const picture of [false, true]) {
    test(`a replayed host write keeps Bob's X inside Tail once with shared Undo, ${cancelled ? "cancelled" : "committed"}${picture ? ", with an undoable picture at the same place" : ""}`, async () => {
      await withTwoEditors(
        TWO_PARAGRAPHS,
        async (room) => {
          const { alice, bob, sync } = room;
          const caret = before(alice.state.doc, "Bravo");
          placeCaret(alice, caret);
          composeOnThePage(alice, "compositionstart");
          growAt(alice, caret, ["Zed", "Zed\nMore"]);
          asTheHost(() => {
            const at = before(alice.state.doc, "Charlie") + "Charlie".length;
            const content = [alice.state.schema.text("Tail")];
            if (picture)
              content.push(
                alice.state.schema.nodes.image.create({
                  alt: "shot.png",
                  src: PENDING,
                  title: "",
                })
              );
            alice.dispatch(alice.state.tr.insert(at, Fragment.fromArray(content)));
          });
          sync();
          typeKeys(bob, before(bob.state.doc, "Tail") + 2, "X");
          sync();
          composeOnThePage(alice, "compositionend", cancelled ? "" : "Zed\nMore");
          await endOfTask();
          sync();
          const hosts = [
            ["paragraph", "Alpha Bravo"],
            ["paragraph", `CharlieTaXil${picture ? "\uFFFC" : ""}`],
          ];
          const done = cancelled ? hosts : [["paragraph", "Alpha Zed⏎MoreBravo"], hosts[1]];
          for (const view of [alice, bob]) {
            expect(pictures(view.state.doc)).toEqual(picture ? [PENDING] : []);
            expect(view.state.doc.textContent.match(/X/g)).toHaveLength(1);
          }
          undoesInBoth(
            room,
            done,
            [
              ...(cancelled ? [] : [hosts]),
              [
                ["paragraph", "Alpha Bravo"],
                ["paragraph", "CharlieX"],
              ],
            ],
            "the host write and Bob's X stay once"
          );
        },
        SHARED_UNDO
      );
    });
  }
}

test("a composition whose text holds no line break is left as it stands", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const caret = insideAParagraph.caret(view.state.doc);
    placeCaret(view, caret);
    compose(view, "compositionstart");
    view.dispatch(view.state.tr.insertText("ZedZed", caret).setMeta("composition", 1));
    compose(view, "compositionend", "Zed");
    // Waits for the `setTimeout` compositionend sets, which a repair would run in.
    await endOfTask();
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha ZedZedBravo"]]);
  });
});

// One `handleTextInput` call, as ProseMirror makes for a text it reads back whole from the page:
// no rule runs on a text that holds a line break, so neither the line before it nor the line after
// it takes a mark, and every character stays as it came. The strong rule's match covers all of
// `**Zed\nMore**`, across its line break, so only `run`'s line-break check keeps that text as it
// came. The match `**More**` covers the last line of `Zed\n**More**` alone, and `**Zed**` the first
// line of `**Zed**\nMore`: their rows fail where a rule runs on one line of the text.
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

// A composition's end runs the rules at the caret with no text pending, so `run`'s line-break check
// never reads the composed text: only the `compositionend` handler's check keeps a composed
// `**Zed\nMore**`, which the strong rule's match covers across its line break, as it came. The
// match `**More**` of a composed `Zed\n**More**` covers its last line alone. Each goes in after
// `Alpha `, since the strong rule's pattern opens no match right after a letter. The Markdown
// cannot tell this row's outcomes apart: inside the span of the authorship mark the writer writes
// the same delimiters for typed ones and for words under the strong mark.
test("the end of a composition whose text holds a line break runs no input rule at the caret", async () => {
  for (const words of ["Zed\n**More**", "**Zed\nMore**"]) {
    await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
      placeCaret(view, insideAParagraph.caret(view.state.doc));
      typeText(view, words, inputRulesOf(view));
      const put = view.state.doc.toJSON();
      compose(view, "compositionend", words);
      // Waits for the input rules' run at the caret, in the `setTimeout` compositionend sets.
      await endOfTask();
      expect(view.state.doc.toJSON(), JSON.stringify(words)).toEqual(put);
    });
  }
});

// A composition's end waits a task for ProseMirror's read of its last edit, and the next
// composition can start before that task, as an input method that commits and starts the next
// composition at once does. A repair at that start would draw again the paragraph that holds the
// new composition's native anchor, so the repair waits for the new composition's end: its start
// changes nothing, and once it ends the first composition is repaired with the text it committed
// and the second one's text goes in after it, each an Undo step of its own, the newer one taken
// back first. A cancel leaves no step. The row fails where the second composition's start
// repairs the first one (the reads `Alpha Zed`, `MBravo` change there), where the second one takes
// the first one's recording, which leaves the reads unrepaired, or where one Undo takes back both.
for (const undo of ["local", "shared"] as const) {
  for (const cancelled of [true, false]) {
    test(`under ${undo} Undo, a multiline composition ${cancelled ? "cancelled" : "committed"} and then a composition of Two started before the task its end waits for: nothing is drawn again as Two starts, every character stays, and Undo takes back Two, then the first composition`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async ({ press, view }) => {
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          const original = view.state;
          growOnThePage(view, caret);
          composeOnThePage(view, "compositionend", cancelled ? "" : "Zed\nMore");
          const reads = view.state.doc;
          composeOnThePage(view, "compositionstart");
          const ended = view.state;
          expect(ended.doc.eq(reads), "the second composition's start changes nothing").toBe(true);
          expect(view.composing, "ProseMirror composes the second composition").toBe(true);
          composeOnThePage(view, "compositionupdate", "Two");
          const next = ended.selection.head;
          readOver(view, next, next, "Two");
          composeOnThePage(view, "compositionend", "Two");
          await endOfTask();
          const composed = [["paragraph", cancelled ? "Alpha TwoBravo" : "Alpha Zed⏎MoreTwoBravo"]];
          expect(blocks(view.state.doc)).toEqual(composed);
          expect(view.state.selection.toJSON()).toEqual(
            TextSelection.create(view.state.doc, before(view.state.doc, "Bravo")).toJSON()
          );
          // Each document an Undo gives back, newest first.
          const undone = cancelled
            ? [blocks(original.doc)]
            : [blocksWith(original.doc, caret, "Zed\nMore"), blocks(original.doc)];
          for (const back of undone) {
            press("Mod-z");
            expect(blocks(view.state.doc)).toEqual(back);
          }
          for (const forward of [...undone.slice(0, -1).reverse(), composed]) {
            press("Mod-Shift-z");
            expect(blocks(view.state.doc)).toEqual(forward);
          }
        },
        { undo }
      );
    });
  }
}

/** A key the reader types, `data`, as the browser sends it to the page: its `beforeinput` of
 *  `insertText` through the editable's own listeners, those of the capture phase first, and, where
 *  no handler prevented the browser's edit, ProseMirror's read of that edit, the key put in at the
 *  caret (`typeText`). Answers the `beforeinput`. */
function typeOnThePage(view: EditorView, data: string): InputEvent {
  const event = new window.InputEvent("beforeinput", {
    bubbles: true,
    cancelable: true,
    data,
    inputType: "insertText",
  });
  view.dom.dispatchEvent(event);
  if (!event.defaultPrevented) typeText(view, data);
  return event;
}

// The reader's next key can come before the task a composition's end waits for too. The key's
// beforeinput reaches the editable before the browser puts the key in, and finishes the end first,
// so the key goes in after the repair, as typed text, and stays. The row fails where the key goes
// into the composition's recording, whose repair then takes it back (`Alpha Zed⏎MoreBravo`, or
// `Alpha Bravo` after a cancel). Undo takes back the key with the composition, where prosemirror-
// history or Yjs joins a key right after the words and that soon after them, or alone after a
// cancel, which leaves nothing to join it to.
for (const undo of ["local", "shared"] as const) {
  for (const cancelled of [true, false]) {
    test(`under ${undo} Undo, a key typed right after a multiline composition is ${cancelled ? "cancelled" : "committed"}, before the task its end waits for, goes in after the repair and stays`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async ({ press, view }) => {
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          const original = view.state;
          growOnThePage(view, caret);
          composeOnThePage(view, "compositionend", cancelled ? "" : "Zed\nMore");
          const key = typeOnThePage(view, "x");
          expect(key.defaultPrevented, "the browser puts the key in").toBe(false);
          const words = cancelled ? "x" : "Zed\nMorex";
          const typed = blocksWith(original.doc, caret, words);
          expect(blocks(view.state.doc)).toEqual(typed);
          expect(marksBetween(view.state.doc, caret, caret + words.length)).toEqual(
            typedLines(words)
          );
          expect(view.state.selection.toJSON()).toEqual(
            TextSelection.create(view.state.doc, caret + words.length).toJSON()
          );
          // The task the end waited for changes nothing more.
          await endOfTask();
          expect(blocks(view.state.doc)).toEqual(typed);
          press("Mod-z");
          expect(blocks(view.state.doc)).toEqual(blocks(original.doc));
          press("Mod-Shift-z");
          expect(blocks(view.state.doc)).toEqual(typed);
        },
        { undo }
      );
    });
  }
}

// Two editors with shared Undo: another person types Peer among the composed words, and the next
// composition starts before the task the first one's end waits for. The repair that comes first
// takes back the first composition's reads alone, keeps Peer under its mark, and both editors end
// with one document. The row fails where the second composition takes the first one's recording,
// which leaves the browser's reads in both editors, or where Peer is lost or the editors end apart.
for (const cancelled of [true, false]) {
  test(`under shared Undo, a multiline composition ${cancelled ? "cancelled" : "committed"} while another person types Peer in it, and then a composition of Two started before the task its end waits for, keeps every character in both editors, which end with one document`, async () => {
    await withTwoEditors(
      TWO_PARAGRAPHS,
      async ({ alice, bob, sync }) => {
        const caret = before(alice.state.doc, "Bravo");
        placeCaret(alice, caret);
        growOnThePage(alice, caret);
        sync();
        placeCaret(bob, before(bob.state.doc, "Zed") + "Zed".length);
        typeText(bob, "Peer");
        const peerMarks = marksOver(bob.state.doc, "Peer");
        sync();
        composeOnThePage(alice, "compositionend", cancelled ? "" : "Zed\nMore");
        composeOnThePage(alice, "compositionstart");
        composeOnThePage(alice, "compositionupdate", "Two");
        const next = before(alice.state.doc, "Bravo");
        readOver(alice, next, next, "Two");
        composeOnThePage(alice, "compositionend", "Two");
        await endOfTask();
        sync();
        const charlie = ["paragraph", "Charlie"];
        const composed = cancelled ? "Alpha PeerTwoBravo" : "Alpha PeerZed⏎MoreTwoBravo";
        for (const view of [alice, bob]) {
          expect(blocks(view.state.doc)).toEqual([["paragraph", composed], charlie]);
          expect(marksOver(view.state.doc, "Peer")).toEqual(peerMarks);
        }
        expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
        // One Undo takes back Two, and the next the committed words; a cancel left no step.
        const ended = cancelled ? "Alpha PeerBravo" : "Alpha PeerZed⏎MoreBravo";
        for (const words of [ended, "Alpha PeerBravo"]) {
          pressKey(alice, "Mod-z");
          sync();
          for (const view of [alice, bob]) {
            expect(blocks(view.state.doc)).toEqual([["paragraph", words], charlie]);
          }
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
        }
      },
      SHARED_UNDO
    );
  });
}

// Under shared Undo a composition that needs no repair stays one step with ProseMirror's read of
// its last edit, which comes after its end: here the input method's candidate, Zed, differs from
// its last update, Ze, and a pause past Yjs's capture window comes before the end. The row fails
// where the end lets the composition's step go before that read, which then opens a step of its
// own: one Undo takes back the d alone and leaves `Alpha ZeBravoKilo`.
test("under shared Undo, a composition of Zed after Kilo is typed, whose last read comes after its end and a pause, is one step: one Undo takes back all of Zed and keeps Kilo", async () => {
  await withMarksEditor(
    insideAParagraph.seed,
    async ({ press, view }) => {
      typeKeys(view, before(view.state.doc, "Bravo") + "Bravo".length, "Kilo");
      const typed = blocks(view.state.doc);
      const caret = before(view.state.doc, "Bravo");
      placeCaret(view, caret);
      compose(view, "compositionstart");
      compose(view, "compositionupdate", "Ze");
      readOver(view, caret, caret, "Ze");
      pause(view);
      compose(view, "compositionend", "Zed");
      // ProseMirror's read of the composition's last edit, Ze to Zed, after its end.
      readOver(view, caret, caret + 2, "Zed");
      await endOfTask();
      const composed = [["paragraph", "Alpha ZedBravoKilo"]];
      expect(blocks(view.state.doc)).toEqual(composed);
      press("Mod-z");
      expect(blocks(view.state.doc)).toEqual(typed);
      press("Mod-Shift-z");
      expect(blocks(view.state.doc)).toEqual(composed);
    },
    { undo: "shared" }
  );
});

/** The input method's last edit of a composition, on the page alone: `words` put into the page's
 *  text right after the character of `view`'s document that ends at `after`, with the caret after
 *  them. ProseMirror's `MutationObserver` holds the change until its microtask, so ProseMirror has
 *  not read it, and a `compositionend` takes it off the observer for a read of its own, a microtask
 *  later (`editHandlers.compositionend`). */
function editThePage(view: EditorView, after: number, words: string): void {
  // The position before that character lies inside its text on the page, whatever text follows.
  const { node, offset } = view.domAtPos(after - 1);
  if (node.nodeType !== 3) throw new Error(`position ${after - 1} is not inside a text`);
  const text = node as Text;
  text.insertData(offset + 1, words);
  text.ownerDocument.getSelection()?.collapse(text, offset + 1 + words.length);
}

// Under shared Undo, ProseMirror's read of a composition's last edit can still wait in its DOM
// observer when the next composition starts, with no microtask between: the end that waits is
// finished only after ProseMirror has read that edit, so the read is in the composition's step.
// The row fails where the end is finished before the read, which then goes into the step of the
// next composition: one Undo takes back the d with Two, and leaves `Alpha ZeBravoKilo`. The read
// is the view's first of a DOM change, which calls `getComputedStyle` bare (`checkCSS`), so for
// the start that makes it that global is the window's.
test("under shared Undo, the last edit of a composition of Zed that ProseMirror has not read as the next composition starts is read into the first one's step: one Undo takes back Two, the next all of Zed, and Kilo stays", async () => {
  await withMarksEditor(
    insideAParagraph.seed,
    async ({ press, view }) => {
      typeKeys(view, before(view.state.doc, "Bravo") + "Bravo".length, "Kilo");
      const typed = blocks(view.state.doc);
      const caret = before(view.state.doc, "Bravo");
      placeCaret(view, caret);
      composeOnThePage(view, "compositionstart");
      composeOnThePage(view, "compositionupdate", "Ze");
      readOver(view, caret, caret, "Ze");
      pause(view);
      editThePage(view, caret + 2, "d");
      composeOnThePage(view, "compositionend", "Zed");
      withDomGlobals(["getComputedStyle"], () => composeOnThePage(view, "compositionstart"));
      const zed = [["paragraph", "Alpha ZedBravoKilo"]];
      expect(blocks(view.state.doc), "ProseMirror read the last edit").toEqual(zed);
      composeOnThePage(view, "compositionupdate", "Two");
      const next = before(view.state.doc, "Bravo");
      readOver(view, next, next, "Two");
      composeOnThePage(view, "compositionend", "Two");
      await endOfTask();
      expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha ZedTwoBravoKilo"]]);
      press("Mod-z");
      expect(blocks(view.state.doc)).toEqual(zed);
      press("Mod-z");
      expect(blocks(view.state.doc)).toEqual(typed);
    },
    { undo: "shared" }
  );
});

/** The pending picture the host's rows settle, the address its upload stores, and the picture line
 *  the upload's answer settles it with. */
const PENDING = pendingPictureAddress("01234567-89ab-4cde-8fab-0123456789ab");
const STORED = "dispatch://EXAMPLE-1/artifact/shot-png@v1";
const SETTLED = `![shot.png](${STORED})`;

/** The address of each picture in `doc`, in order. */
function pictures(doc: Node): string[] {
  const found: string[] = [];
  doc.descendants((node) => {
    if (node.type.name === "image") found.push(node.attrs.src);
  });
  return found;
}

/** Puts the pending picture at the end of Charlie, as the editor puts one in for a file the reader
 *  inserts, here out of the undo history, as one the document already held. */
function pendingPictureAtCharlie(view: EditorView): void {
  const charlie = before(view.state.doc, "Charlie") + "Charlie".length;
  const picture = view.state.schema.nodes.image.create({
    alt: "shot.png",
    src: PENDING,
    title: "",
  });
  view.dispatch(view.state.tr.insert(charlie, picture).setMeta("addToHistory", false));
}

/**
 * A multiline composition before Bravo, its events sent through ProseMirror's own listeners,
 * committed as Zed\nMore, or `cancelled`, while the pending picture at the end of Charlie waits for
 * its upload. The host settles that picture through the handle (`resolvePendingPicture`) while the
 * composition is open, or, where `afterTheEnd`, after its end and before the task the end waits
 * for. Checks that the repair keeps the settled picture and repairs the composition as it would
 * with no write of the host's, and that one Undo then gives back the document from before the
 * composition, the settled picture kept.
 */
async function settleAsTheHost(
  undo: "local" | "shared",
  cancelled: boolean,
  afterTheEnd: boolean
): Promise<void> {
  await withMarksEditor(
    TWO_PARAGRAPHS,
    async ({ handle, press, view }) => {
      pendingPictureAtCharlie(view);
      const caret = before(view.state.doc, "Bravo");
      placeCaret(view, caret);
      const original = view.state.doc;
      growOnThePage(view, caret);
      const words = cancelled ? "" : "Zed\nMore";
      if (afterTheEnd) composeOnThePage(view, "compositionend", words);
      expect(handle.resolvePendingPicture(PENDING, SETTLED), "the host settles it").toBe(true);
      if (!afterTheEnd) composeOnThePage(view, "compositionend", words);
      // Waits for the repair, which runs in the `setTimeout` compositionend sets.
      await endOfTask();
      expect(blocks(view.state.doc)).toEqual(blocksWith(original, caret, words));
      if (!cancelled) {
        expect(marksBetween(view.state.doc, caret, caret + words.length)).toEqual(
          typedLines(words)
        );
        expect(view.state.selection.head, "the caret is after the words").toBe(
          caret + words.length
        );
      }
      expect(pictures(view.state.doc), "the settled picture stays").toEqual([STORED]);
      press("Mod-z");
      expect(blocks(view.state.doc)).toEqual(blocks(original));
      expect(pictures(view.state.doc), "Undo keeps the settled picture").toEqual([STORED]);
    },
    { undo }
  );
}

// A write of the editor's host can land while a composition is open, as the answer to an upload
// does: the host settles the pending picture at the end of Charlie through the handle, with no
// undo step of its own. The repair takes back the composition's reads alone and keeps the settled
// picture, as it keeps another person's change, and the committed words go in as they would with
// no such write. One Undo takes back the committed words and keeps the picture; a cancel leaves
// nothing for Undo to take back, and the picture stays too. The row fails where the repair takes
// the host's write back as one of the composition's own: the pending picture comes back, and the
// host has already let its upload go.
for (const undo of ["local", "shared"] as const) {
  for (const cancelled of [true, false]) {
    test(`under ${undo} Undo, the host's settlement of a pending picture while a multiline composition is open stays when the composition is ${cancelled ? "cancelled" : "committed"}, and one Undo keeps it`, async () => {
      await settleAsTheHost(undo, cancelled, false);
    });
  }
}

// The host's write can also land after a composition's end and before the task the end waits for,
// while the composition is still recorded for its repair. The repair keeps it as in the rows above.
// The row fails where the repair takes the host's write back as one of the composition's own,
// which leaves the pending picture.
for (const undo of ["local", "shared"] as const) {
  for (const cancelled of [true, false]) {
    test(`under ${undo} Undo, the host's settlement of a pending picture after a multiline composition is ${cancelled ? "cancelled" : "committed"}, before the task its end waits for, stays, and one Undo keeps it`, async () => {
      await settleAsTheHost(undo, cancelled, true);
    });
  }
}

/**
 * Kilo typed on the page at the end of `Alpha Bravo`, which ProseMirror has not read yet, and then
 * the start of a composition, through ProseMirror's own listener. The read of a DOM change calls
 * `getComputedStyle` bare (`checkCSS`), so for the start that global is the window's. Answers the
 * position after Kilo, where the composition goes.
 */
function startAfterAnUnreadKilo(view: EditorView): number {
  const end = before(view.state.doc, "Bravo") + "Bravo".length;
  placeCaret(view, end);
  editThePage(view, end, "Kilo");
  withDomGlobals(["getComputedStyle"], () => composeOnThePage(view, "compositionstart"));
  expect(blocks(view.state.doc), "ProseMirror read Kilo").toEqual([
    ["paragraph", "Alpha BravoKilo"],
  ]);
  return end + "Kilo".length;
}

// ProseMirror reads the page before every new composition, the first one included, before the
// composition's recording and its step of the shared history begin, so that Kilo, typed on the
// page right before it and not read yet, goes in apart from it. The cancel then takes back the
// composition's reads alone and leaves Kilo, which one Undo takes back, as for Kilo typed before
// the composition and read in time. The row fails where the recording begins before that read,
// which is then the composition's first: the cancel takes Kilo back too and leaves `Alpha Bravo`.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, Kilo typed right before a multiline composition, which ProseMirror has not read as the composition starts, stays when the composition is cancelled`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async ({ press, view }) => {
        const caret = startAfterAnUnreadKilo(view);
        composeOnThePage(view, "compositionupdate", "Zed");
        readOver(view, caret, caret, "Zed");
        composeOnThePage(view, "compositionupdate", "Zed\nM");
        readOver(view, caret, caret + 3, "Zed\nM");
        composeOnThePage(view, "compositionend");
        // Waits for the repair, which runs in the `setTimeout` compositionend sets.
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha BravoKilo"]]);
        press("Mod-z");
        expect(blocks(view.state.doc), "one Undo takes back Kilo").toEqual([
          ["paragraph", "Alpha Bravo"],
        ]);
      },
      { undo }
    );
  });
}

// Under shared Undo each composition begins a step of its own, the first one included: Kilo, typed
// on the page right before a composition of Zed and not read yet as it starts, is read before the
// composition's step opens. The row fails where the step opens before that read, which then goes
// into the composition's step: one Undo takes back Kilo with Zed and leaves `Alpha Bravo`.
test("under shared Undo, Kilo typed right before a composition of Zed, which ProseMirror has not read as the composition starts, stays out of its step: one Undo takes back Zed alone", async () => {
  await withMarksEditor(
    insideAParagraph.seed,
    async ({ press, view }) => {
      const caret = startAfterAnUnreadKilo(view);
      composeOnThePage(view, "compositionupdate", "Zed");
      readOver(view, caret, caret, "Zed");
      pause(view);
      composeOnThePage(view, "compositionend", "Zed");
      await endOfTask();
      expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha BravoKiloZed"]]);
      press("Mod-z");
      expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha BravoKilo"]]);
    },
    { undo: "shared" }
  );
});

/** The input method's next edit of the composition `growOnThePage` grows, on the page alone: an o
 *  put into the page's text right after the composed M, with the caret after it. ProseMirror's
 *  `MutationObserver` holds the change until its microtask, so ProseMirror has not read it. The M
 *  begins its block, so the o goes into the first text of the page that begins with an M. */
function oAfterTheComposedM(view: EditorView): void {
  const texts = view.dom.ownerDocument.createTreeWalker(view.dom, window.NodeFilter.SHOW_TEXT);
  for (let node = texts.nextNode(); node; node = texts.nextNode()) {
    const text = node as Text;
    if (!text.data.startsWith("M")) continue;
    text.insertData(1, "o");
    text.ownerDocument.getSelection()?.collapse(text, 2);
    return;
  }
  throw new Error("no text of the page begins with the composed M");
}

// The host can have ProseMirror read the page while the reader composes, as its Define does before
// it reads the selection (`defineSelection`): that read takes the edit the input method has made on
// the page and ProseMirror has not read yet, an o after the composed M. The read is the reader's,
// though the host's call made it: the repair takes it back with the composition's other reads, so
// the cancel leaves `Alpha Bravo`, the commit the committed words alone, which one Undo takes back.
// The read of a view's first DOM change calls `getComputedStyle` bare (`checkCSS`), so for the
// host's call that global is the window's. The row fails where the read counts as a write of the
// host's, which the repair keeps: the cancel then leaves `Alpha oBravo`.
for (const undo of ["local", "shared"] as const) {
  for (const cancelled of [true, false]) {
    test(`under ${undo} Undo, an edit of a multiline composition that ProseMirror reads for the host's defineSelection is one of the composition's reads, which go when it is ${cancelled ? "cancelled" : "committed"}`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async ({ handle, press, view }) => {
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          growOnThePage(view, caret);
          oAfterTheComposedM(view);
          const defined = withDomGlobals(["getComputedStyle"], () => handle.defineSelection());
          expect(defined, "a collapsed selection defines nothing but still reads the page").toBe(
            false
          );
          expect(blocks(view.state.doc), "ProseMirror read the o for the host").toEqual([
            ["paragraph", "Alpha Zed"],
            ["paragraph", "MoBravo"],
          ]);
          composeOnThePage(view, "compositionend", cancelled ? "" : "Zed\nMo");
          // Waits for the repair, which runs in the `setTimeout` compositionend sets.
          await endOfTask();
          expect(blocks(view.state.doc)).toEqual(
            cancelled ? [["paragraph", "Alpha Bravo"]] : [["paragraph", "Alpha Zed⏎MoBravo"]]
          );
          press("Mod-z");
          expect(blocks(view.state.doc), "one Undo gives back the document before it").toEqual([
            ["paragraph", "Alpha Bravo"],
          ]);
        },
        { undo }
      );
    });
  }
}

// A write of the host's can run inside that read, as where the host answers a transaction of the
// editor's at once through the handle: here it settles the pending picture at the end of Charlie as
// the read's transaction is dispatched. That write is the host's still, and the repair keeps it as
// in the rows of the host's settlement above, while the o the read took goes with the
// composition's other reads. The row fails where each change made inside the read counts as the
// reader's, the host's write among them: the repair takes the settlement back, and the pending
// picture comes back.
for (const undo of ["local", "shared"] as const) {
  for (const cancelled of [true, false]) {
    test(`under ${undo} Undo, the host's settlement of a pending picture made inside ProseMirror's read for the host's defineSelection stays when the multiline composition is ${cancelled ? "cancelled" : "committed"}, and one Undo keeps it`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async ({ handle, press, view }) => {
          pendingPictureAtCharlie(view);
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          const original = view.state.doc;
          growOnThePage(view, caret);
          oAfterTheComposedM(view);
          // The host's answer to the first change dispatched while it defines: the read's.
          const { dispatch } = view;
          let reading = true;
          const settled: boolean[] = [];
          view.dispatch = (tr) => {
            dispatch(tr);
            if (!reading || !tr.docChanged) return;
            reading = false;
            settled.push(handle.resolvePendingPicture(PENDING, SETTLED));
          };
          try {
            withDomGlobals(["getComputedStyle"], () => handle.defineSelection());
          } finally {
            view.dispatch = dispatch;
          }
          expect(settled, "the host settles it inside the read").toEqual([true]);
          expect(blocks(view.state.doc), "ProseMirror read the o for the host").toEqual([
            ["paragraph", "Alpha Zed"],
            ["paragraph", "MoBravo"],
            ["paragraph", "Charlie\uFFFC"],
          ]);
          const words = cancelled ? "" : "Zed\nMo";
          composeOnThePage(view, "compositionend", words);
          // Waits for the repair, which runs in the `setTimeout` compositionend sets.
          await endOfTask();
          expect(blocks(view.state.doc)).toEqual(blocksWith(original, caret, words));
          expect(pictures(view.state.doc), "the settled picture stays").toEqual([STORED]);
          press("Mod-z");
          expect(blocks(view.state.doc)).toEqual(blocks(original));
          expect(pictures(view.state.doc), "Undo keeps the settled picture").toEqual([STORED]);
        },
        { undo }
      );
    });
  }
}

/** A Retry place at the end of Charlie, made from a picture outside history. The later Retry
 *  goes through the real handle and adds an Undo step of its own. */
function pictureForTheHost({ handle, view }: MarksEditor) {
  pendingPictureAtCharlie(view);
  const place = handle.removePendingPicture(PENDING);
  if (place === undefined) throw new Error("the pending picture has no Retry place");
  return { picture: { address: PENDING, name: "shot.png" }, place };
}

/**
 * A composition before Bravo and an undoable host insert in Charlie. The host inserts the pending
 * picture through the real handle, with a capture boundary on either side. In the waiting-end
 * cases nothing yields between compositionend and the host write.
 */
async function composeWithTheHostsPicture(
  undo: "local" | "shared",
  multiline: boolean,
  options: {
    cancelled?: boolean;
    kilo?: "end" | "before";
    afterTheEnd?: boolean;
  } = {}
): Promise<void> {
  const { cancelled = false, kilo, afterTheEnd = false } = options;
  await withMarksEditor(
    TWO_PARAGRAPHS,
    async (editor) => {
      const { depths, handle, press, view } = editor;
      const { picture, place } = pictureForTheHost(editor);
      const seed = blocks(view.state.doc);
      if (kilo) {
        const at = before(view.state.doc, "Bravo") + (kilo === "end" ? "Bravo".length : 0);
        typeKeys(view, at, "Kilo");
      }
      const original = view.state.doc;
      const typed = blocks(original);
      const caret = before(original, "Bravo");
      placeCaret(view, caret);
      const words = multiline ? "Zed\nMore" : "Zed";
      // The update to `words`, which ProseMirror reads over all the composition read before it.
      const updateToWords = () => {
        composeOnThePage(view, "compositionupdate", words);
        readOver(view, caret, before(view.state.doc, "Bravo"), words);
      };
      if (multiline) growOnThePage(view, caret);
      else {
        composeOnThePage(view, "compositionstart");
        growAt(view, caret, ["Z"]);
      }
      if (afterTheEnd) updateToWords();
      // Close captures as in the paced rows, without sleeping through a capture window.
      separateUndoStep(view);
      if (afterTheEnd) composeOnThePage(view, "compositionend", words);
      expect(handle.insertPendingPicture(place, picture), "the host adds its own entry").toBe(true);
      separateUndoStep(view);
      if (!afterTheEnd) {
        updateToWords();
        composeOnThePage(view, "compositionend", cancelled ? "" : words);
      }
      await endOfTask();
      // A document as `blocks` reads it, with the host's picture at the end of Charlie.
      const withPicture = (read: string[][]) =>
        read.map(([block, text]) => [block, text === "Charlie" ? "Charlie\uFFFC" : text]);
      const hostOnly = withPicture(typed);
      const committed = withPicture(blocksWith(original, caret, cancelled ? "" : words));
      expect(blocks(view.state.doc)).toEqual(committed);
      expect(pictures(view.state.doc)).toEqual([PENDING]);
      if (!cancelled) {
        press("Mod-z");
        expect(blocks(view.state.doc), "Undo 1 takes back the composition alone").toEqual(hostOnly);
        expect(pictures(view.state.doc), "the host's picture stays after Undo 1").toEqual([
          PENDING,
        ]);
      }
      press("Mod-z");
      expect(
        blocks(view.state.doc),
        cancelled ? "Undo 1 takes back the host's picture" : "Undo 2 takes back the host's picture"
      ).toEqual(typed);
      expect(pictures(view.state.doc)).toEqual([]);
      if (kilo) {
        press("Mod-z");
        expect(blocks(view.state.doc), "Undo 2 takes back Kilo; the cancel left no step").toEqual(
          seed
        );
      }
      expect(
        undo === "shared" ? depths().yjs : depths().history,
        "no composition read or cancelled fragment leaves an entry behind"
      ).toBe(0);
      if (kilo) {
        press("Mod-Shift-z");
        expect(blocks(view.state.doc), "Redo 1 restores Kilo").toEqual(typed);
      }
      press("Mod-Shift-z");
      expect(blocks(view.state.doc), "Redo restores the host's picture on its own").toEqual(
        hostOnly
      );
      expect(pictures(view.state.doc)).toEqual([PENDING]);
      if (!cancelled) {
        press("Mod-Shift-z");
        expect(blocks(view.state.doc), "the next Redo restores the composition").toEqual(committed);
        expect(pictures(view.state.doc)).toEqual([PENDING]);
      }
    },
    { undo }
  );
}

// A single-line composition keeps one step above an interleaved host picture. Without the fix
// shared Undo removes the picture with Zed, and local Undo leaves an earlier read of Zed.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, an Undoable host picture mid-composition of Zed stays through Undo 1, goes with Undo 2, and Redo twice restores both`, async () => {
    await composeWithTheHostsPicture(undo, false);
  });
}

// A grown multiline commit has one step above the host's picture. Without the fix shared Undo
// folds the picture into the composition, and local Undo leaves a spent read event behind it.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, an Undoable host picture mid-composition of Zed\\nMore stays through Undo 1, and Undo 2 takes back the picture alone`, async () => {
    await composeWithTheHostsPicture(undo, true);
  });
}

// A cancel leaves the picture's entry alone. Without the fix shared Undo folds it away with the
// cancelled reads, and local Undo spends an entry on the earlier reads before reaching it.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, an Undoable host picture mid-composition of Zed\\nMore stays after an empty end, and one Undo takes back exactly the picture`, async () => {
    await composeWithTheHostsPicture(undo, true, { cancelled: true });
  });
}

// Kilo keeps its earlier step beneath the host's picture, with no cancelled reads between them.
// Without the fix shared Undo joins the picture to Kilo, and local Undo spends the second Undo
// on a composition read instead of Kilo.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, an Undoable host picture during a cancelled multiline composition after Kilo leaves Undo 1 for the picture and Undo 2 for Kilo`, async () => {
    for (const kilo of ["end", "before"] as const) {
      await composeWithTheHostsPicture(undo, true, { cancelled: true, kilo });
    }
  });
}

// The hold still distinguishes host writes while the end waits, including for a single line.
// Without the fix shared Undo takes the picture with the commit; local Undo removes the picture
// first for a single line, or the repair takes its history entry off for a multiline commit.
for (const undo of ["local", "shared"] as const) {
  for (const multiline of [false, true]) {
    test(`under ${undo} Undo, an Undoable host picture after compositionend of ${multiline ? "Zed\\nMore" : "Zed"} but before its task stays through Undo 1, and Undo 2 takes back the picture`, async () => {
      await composeWithTheHostsPicture(undo, multiline, { afterTheEnd: true });
    });
  }
}

// A bare host dispatch supplies no capture boundary of its own. Without the fix Yjs can put the
// host's word and a read in one item, and local history joins the next read to the host's event.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, an Undoable bare host write within a composition read's capture window gets its own entry below Zed`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ press, view }) => {
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        composeOnThePage(view, "compositionstart");
        growAt(view, caret, ["Z"]);
        asTheHost(() => {
          view.dispatch(
            view.state.tr.insertText("Host", before(view.state.doc, "Charlie") + "Charlie".length)
          );
        });
        composeOnThePage(view, "compositionupdate", "Zed");
        readOver(view, caret, caret + 1, "Zed");
        composeOnThePage(view, "compositionend", "Zed");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha ZedBravo"],
          ["paragraph", "CharlieHost"],
        ]);
        press("Mod-z");
        expect(blocks(view.state.doc), "Undo 1 takes back Zed, not the host's word").toEqual([
          ["paragraph", "Alpha Bravo"],
          ["paragraph", "CharlieHost"],
        ]);
        press("Mod-z");
        expect(blocks(view.state.doc), "Undo 2 takes back the host's word").toEqual([
          ["paragraph", "Alpha Bravo"],
          ["paragraph", "Charlie"],
        ]);
        press("Mod-Shift-z");
        press("Mod-Shift-z");
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha ZedBravo"],
          ["paragraph", "CharlieHost"],
        ]);
      },
      { undo }
    );
  });
}

// Local history must rebuild after the broad non-history revert, not merely move the host event
// below the reads beforehand. Without that rebuild the revert maps this host insertion's Undo
// away because the host wrote inside the composition's range. This checks the metadata transfer
// after the document has already been repaired.
for (const cancelled of [false, true]) {
  test(`under local Undo, an Undoable host word inside a multiline composition remains its own event after the reads are reverted and the composition is ${cancelled ? "cancelled" : "committed"}`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ press, view }) => {
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        growOnThePage(view, caret);
        separateUndoStep(view);
        asTheHost(() => {
          view.dispatch(view.state.tr.insertText("Host", before(view.state.doc, "Zed") + 1));
        });
        separateUndoStep(view);
        composeOnThePage(view, "compositionend", cancelled ? "" : "Zed\nMore");
        await endOfTask();
        const hostOnly = [
          ["paragraph", "Alpha HostBravo"],
          ["paragraph", "Charlie"],
        ];
        expect(blocks(view.state.doc)).toEqual(
          cancelled
            ? hostOnly
            : [
                ["paragraph", "Alpha HostZed⏎MoreBravo"],
                ["paragraph", "Charlie"],
              ]
        );
        if (!cancelled) {
          press("Mod-z");
          expect(
            blocks(view.state.doc),
            "Undo 1 keeps the host word after removing the commit"
          ).toEqual(hostOnly);
        }
        press("Mod-z");
        expect(
          blocks(view.state.doc),
          "the next Undo removes the host word, not a spent read"
        ).toEqual([
          ["paragraph", "Alpha Bravo"],
          ["paragraph", "Charlie"],
        ]);
        press("Mod-Shift-z");
        expect(blocks(view.state.doc), "Redo restores the host word alone").toEqual(hostOnly);
        if (!cancelled) {
          press("Mod-Shift-z");
          expect(blocks(view.state.doc)).toEqual([
            ["paragraph", "Alpha HostZed⏎MoreBravo"],
            ["paragraph", "Charlie"],
          ]);
        }
      },
      { undo: "local" }
    );
  });
}

/** The words of `block`: its text, `⏎` for a hard break that stores a line break and `￼` for any
 *  other inline leaf, with those of each block it holds after them, each after a `|` where words
 *  came before. */
function wordsOf(block: Node): string {
  let words = "";
  block.forEach((child) => {
    if (child.isText) words += child.text;
    else if (child.type.name === "hardbreak" && child.attrs.isInline === false) words += "⏎";
    else if (child.isInline) words += "\uFFFC";
    else words += `${words ? "|" : ""}${wordsOf(child)}`;
  });
  return words;
}

/** Each block of `doc`'s top level, as its type and its words (`wordsOf`): a callout that holds an
 *  empty paragraph reads `["callout", ""]`. */
function outline(doc: Node): string[][] {
  const read: string[][] = [];
  doc.forEach((node) => {
    read.push([node.type.name, wordsOf(node)]);
  });
  return read;
}

// The editor stamps a block id on the paragraph a composition's read splits off (`setNodeMarkup`),
// and another person can split that paragraph again before the composition ends, here Bob before
// Bravo. The inverse of the stamp would replace the whole paragraph around a gap that now holds
// Bob's paragraph boundary, which is no flat range, so the repair puts the id back as an attribute
// step instead, and repairs the composition, keeping Bob's split. The row fails where the repair
// gives up there: Chromium's reads stay (`Alpha Zed`, `More`, `Bravo`), and Undo leaves Bravo
// twice.
for (const [undo, options] of [
  ["local", { awareness: true }],
  ["shared", SHARED_UNDO],
] as const) {
  test(`under ${undo} Undo in two editors, a composition of Zed\\nMore whose split-off paragraph another person splits again after the editor stamped its block id is the words with a hard break, their split kept, and one Undo takes back the words in both editors`, async () => {
    await withTwoEditors(
      insideAParagraph.seed,
      async ({ alice, bob, sync }) => {
        const caret = before(alice.state.doc, "Bravo");
        placeCaret(alice, caret);
        composeOnThePage(alice, "compositionstart");
        growAt(alice, caret, ["Zed", "Zed\nMore"]);
        sync();
        bob.dispatch(bob.state.tr.split(before(bob.state.doc, "Bravo")));
        sync();
        expect(blocks(alice.state.doc), "Alice reads Bob's split").toEqual([
          ["paragraph", "Alpha Zed"],
          ["paragraph", "More"],
          ["paragraph", "Bravo"],
        ]);
        composeOnThePage(alice, "compositionend", "Zed\nMore");
        // Waits for the repair, which runs in the `setTimeout` compositionend sets.
        await endOfTask();
        sync();
        for (const words of ["Alpha Zed⏎More", "Alpha "]) {
          for (const view of [alice, bob]) {
            expect(blocks(view.state.doc)).toEqual([
              ["paragraph", words],
              ["paragraph", "Bravo"],
            ]);
          }
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
          pressKey(alice, "Mod-z");
          sync();
        }
      },
      options
    );
  });
}

/** The updates of a composition at `caret`, through ProseMirror's own listeners, each carrying a
 *  text of `texts`, which ProseMirror reads over the one before it (`readOver`); each text but the
 *  last holds no line break. */
function growAt(view: EditorView, caret: number, texts: readonly string[]): void {
  let read = 0;
  for (const text of texts) {
    composeOnThePage(view, "compositionupdate", text);
    readOver(view, caret, caret + read, text);
    read = text.length;
  }
}

/** Chromium starting the composition again, with no `compositionend` for the one it lost, once
 *  ProseMirror has drawn again the blocks around it, through ProseMirror's own listeners: its
 *  update carries `text`, which ProseMirror reads in at `at`, after what it read before. */
function startedAgain(view: EditorView, text: string, at: number): void {
  composeOnThePage(view, "compositionstart");
  composeOnThePage(view, "compositionupdate", text);
  readOver(view, at, at, text);
}

/**
 * A composition before Bravo in `Alpha Bravo` that `grow` reads, after which the host inserts a
 * callout at the caret through its handle (`insertTypedBlock`), as a host menu's Insert Callout
 * does while the composition is open: the callout splits the paragraph right after the
 * composition's reads. Chromium then starts the composition again in the paragraph after the
 * callout, and its read puts all of `words` in there once more, as Chromium did in the measured
 * runs, which left `Alpha Zeds`, the callout and `ZedstBravo`.
 */
function composeAroundACallout(
  view: EditorView,
  handle: ProofEditorHandle,
  grow: (caret: number) => void,
  words: string
): void {
  const caret = before(view.state.doc, "Bravo");
  placeCaret(view, caret);
  composeOnThePage(view, "compositionstart");
  grow(caret);
  expect(handle.insertTypedBlock("callout"), "the host inserts the callout").toBe(true);
  expect(view.composing, "ProseMirror still composes").toBe(true);
  startedAgain(view, words, before(view.state.doc, "Bravo"));
}

/** The compositions the callout splits, each as the reads `grow` makes before the callout and the
 *  text Chromium commits after it: `Zed` and then `Zeds`; and `Zed`, `Zed\nMore` and then, once
 *  Chromium starts the composition again, `Zed\nMores` after the `More` it read before, as the
 *  measured runs read `Alpha Zed`, `MoreZed` and `MoresBravo`. */
const CALLOUT_SHAPES = [
  {
    grow: (view: EditorView, caret: number) => growAt(view, caret, ["Zed", "Zeds"]),
    name: "Zed",
    words: "Zedst",
  },
  {
    grow: (view: EditorView, caret: number) => {
      growAt(view, caret, ["Zed", "Zed\nMore"]);
      startedAgain(view, "Zed\nMores", before(view.state.doc, "More") + "More".length);
    },
    name: "Zed\\nMore",
    words: "Zed\nMorest",
  },
] as const;

/** How such a composition ends: with its `compositionend`; with the plain insert of its text and
 *  no `compositionend` that Chromium sends for a composition it lost (`insertText`), whose edit the
 *  plugin prevents, ending ProseMirror's composition itself; or with a `compositionend` of no
 *  text, a cancel. */
const CALLOUT_ENDS = [
  [
    "committed",
    (view: EditorView, words: string) => composeOnThePage(view, "compositionend", words),
  ],
  [
    "committed as a plain insert",
    (view: EditorView, words: string) => {
      expect(insertText(view, words).defaultPrevented, "the browser's edit is prevented").toBe(
        true
      );
      expect(view.composing, "ProseMirror's composition has ended").toBe(false);
    },
  ],
  ["cancelled", (view: EditorView) => composeOnThePage(view, "compositionend", "")],
] as const;

/** The documents a composition that `CALLOUT_ENDS` names `end` leaves around the callout, as
 *  `outline` reads them: the one it ends with, then the one each Undo gives back, newest first. */
function aroundTheCallout(end: string, words: string): string[][][] {
  const alpha = ["paragraph", "Alpha "];
  const callout = ["callout", ""];
  const bravo = [alpha, callout, ["paragraph", "Bravo"]];
  const undone = [["paragraph", "Alpha Bravo"]];
  if (end === "cancelled") return [bravo, undone];
  return [[alpha, callout, ["paragraph", `${words.replace("\n", "⏎")}Bravo`]], bravo, undone];
}

/** Presses Undo once for each document of `undone`, newest first, each giving back that document
 *  (`outline`), with no step left after the last, and then Redo once for each, back up to `done`,
 *  checking the document each Redo gives with `redone` too, where it is given. */
function undoesTo(
  editor: MarksEditor,
  undo: "local" | "shared",
  done: string[][],
  undone: readonly string[][][],
  redone?: (doc: Node, name: string) => void
): void {
  const { depths, press, view } = editor;
  expect(outline(view.state.doc)).toEqual(done);
  for (const [index, back] of undone.entries()) {
    press("Mod-z");
    expect(outline(view.state.doc), `Undo ${index + 1}`).toEqual(back);
  }
  expect(undo === "shared" ? depths().yjs : depths().history, "no step is left").toBe(0);
  for (const [index, forward] of [...undone.slice(0, -1).reverse(), done].entries()) {
    press("Mod-Shift-z");
    expect(outline(view.state.doc), `Redo ${index + 1}`).toEqual(forward);
    redone?.(view.state.doc, `Redo ${index + 1}`);
  }
}

/** Checks that Alice's and Bob's editors both read `done` (`outline`), as the check `what` names,
 *  and hold one document, and then that they read each document of `undone`, newest first, as each
 *  Undo in Alice's editor gives it back, and each back up to `done` as each Redo does, with the
 *  relay run after each press, checking each document a Redo gives with `redone` too, where it is
 *  given. The name of each check begins with `label`. */
function undoesInBoth(
  { alice, bob, sync }: Pick<Room, "alice" | "bob" | "sync">,
  done: string[][],
  undone: readonly string[][][],
  what: string,
  label = "",
  redone?: (doc: Node, name: string) => void
): void {
  const both = (read: string[][], name: string) => {
    for (const view of [alice, bob]) {
      expect(outline(view.state.doc), `${label}${name}`).toEqual(read);
    }
    expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
  };
  both(done, what);
  for (const [index, back] of undone.entries()) {
    pressKey(alice, "Mod-z");
    sync();
    both(back, `Undo ${index + 1}`);
  }
  for (const [index, forward] of [...undone.slice(0, -1).reverse(), done].entries()) {
    pressKey(alice, "Mod-Shift-z");
    sync();
    both(forward, `Redo ${index + 1}`);
    for (const view of [alice, bob]) redone?.(view.state.doc, `${label}Redo ${index + 1}`);
  }
}

// A host menu's Insert Callout can run while a composition is open, at its caret. The callout
// splits the very paragraph the composition reads into, and Chromium starts the composition again
// after the callout, where it writes the composed text once more. The repair takes back the
// callout with the composition's reads and puts it in again over `Alpha Bravo`, at the caret, as
// an Undo step of its own, and the composed text goes in after it, once, as the next one. The row
// fails where the reads stay (`Alpha Zeds`, the callout, `ZedstBravo`, or Chromium's doubled
// multiline reads), where one Undo takes back the callout with the text, or where the second Undo
// leaves anything but `Alpha Bravo`.
for (const undo of ["local", "shared"] as const) {
  for (const { grow, name, words } of CALLOUT_SHAPES) {
    for (const [end, finish] of CALLOUT_ENDS) {
      test(`under ${undo} Undo, a composition of ${name} that Chromium starts again after the host inserts a callout at its caret, ${end}, keeps the callout and every composed character once, and Undo takes back the text, then the callout`, async () => {
        await withMarksEditor(
          insideAParagraph.seed,
          async (editor) => {
            const { handle, view } = editor;
            composeAroundACallout(view, handle, (caret) => grow(view, caret), words);
            finish(view, words);
            // Waits for the repair, which runs in the `setTimeout` the end sets.
            await endOfTask();
            const [done, ...undone] = aroundTheCallout(end, words);
            undoesTo(editor, undo, done, undone);
          },
          { blockSchema: serverBlockSchema, undo }
        );
      });
    }
  }
}

// The host can write twice while a composition is open, here a callout at its caret and then,
// while Chromium composes the composition it started again after the callout, Tail after
// Charlie. Both are older than the composed text, and Undo takes back the newer of them first. The
// repair takes both back with the reads and puts them in again over `Alpha Bravo`, oldest first,
// each as an Undo step of its own, below the text. So Undo takes back the text, then Tail, then the
// callout. The row fails where the callout's step goes above Tail's, as where the callout alone is
// put in again in a shared history that keeps Tail's original step in its place.
for (const undo of ["local", "shared"] as const) {
  for (const { grow, name, words } of CALLOUT_SHAPES) {
    test(`under ${undo} Undo, a composition of ${name} that Chromium starts again after the host inserts a callout at its caret, and then Tail after Charlie, committed, keeps both, and Undo takes back the text, then Tail, then the callout`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async (editor) => {
          const { handle, view } = editor;
          composeAroundACallout(view, handle, (caret) => grow(view, caret), words);
          asTheHost(() => {
            const at = before(view.state.doc, "Charlie") + "Charlie".length;
            view.dispatch(view.state.tr.insertText("Tail", at));
          });
          composeOnThePage(view, "compositionend", words);
          // Waits for the repair, which runs in the `setTimeout` the end sets.
          await endOfTask();
          const [done, callout, seed] = aroundTheCallout("committed", words);
          const tail = ["paragraph", "CharlieTail"];
          const charlie = ["paragraph", "Charlie"];
          undoesTo(
            editor,
            undo,
            [...done, tail],
            [
              [...callout, tail],
              [...callout, charlie],
              [...seed, charlie],
            ]
          );
        },
        { blockSchema: serverBlockSchema, undo }
      );
    });
  }
}

// The same compositions in one of two editors with shared Undo. The other editor reads the
// composition's reads and the callout as they come, and the repair's writes and each Undo and
// Redo through Yjs. The row fails where the editors end apart, or where Yjs's Undo of the callout
// puts Bravo back into a paragraph the repair took out and loses it.
for (const { grow, name, words } of CALLOUT_SHAPES) {
  for (const [end, finish] of CALLOUT_ENDS) {
    test(`under shared Undo in two editors, a composition of ${name} that Chromium starts again after the host inserts a callout at its caret, ${end}, leaves both editors one document, and each Undo and Redo gives it to both`, async () => {
      await withTwoEditors(
        insideAParagraph.seed,
        async ({ alice, aliceHandle, bob, sync }) => {
          composeAroundACallout(alice, aliceHandle, (caret) => grow(alice, caret), words);
          sync();
          finish(alice, words);
          // Waits for the repair, which runs in the `setTimeout` the end sets.
          await endOfTask();
          sync();
          const [done, ...undone] = aroundTheCallout(end, words);
          undoesInBoth({ alice, bob, sync }, done, undone, "the repaired document");
        },
        { ...SHARED_UNDO, blockSchema: serverBlockSchema }
      );
    });
  }
}

// A collaborator's change arrives through the binding's whole-document replace. Undo must keep
// that change while removing the composition and then the callout, without restoring DOM reads.
for (const undo of ["local", "shared"] as const) {
  for (const { grow, name, words } of CALLOUT_SHAPES) {
    for (const [end, finish] of CALLOUT_ENDS) {
      for (const peer of ["word", "split"] as const) {
        test(`under ${undo} Undo, a restarted ${name} around a callout ${end} while a collaborator ${peer === "word" ? "types Peer" : "splits Bravo"} keeps the collaborator's change through each Undo and Redo`, async () => {
          await withTwoEditors(
            TWO_PARAGRAPHS,
            async ({ alice, aliceHandle, bob, sync }) => {
              composeAroundACallout(alice, aliceHandle, (caret) => grow(alice, caret), words);
              sync();
              if (peer === "word")
                typeKeys(bob, before(bob.state.doc, "Charlie") + "Charlie".length, "Peer");
              else bob.dispatch(bob.state.tr.split(before(bob.state.doc, "Bravo")));
              sync();
              finish(alice, words);
              // Waits for the repair, which runs in the task the end sets.
              await endOfTask();
              sync();
              const expected = aroundTheCallout(end, words).map((read) => [
                ...read.flatMap(([block, text]) =>
                  peer === "split" && text.endsWith("Bravo")
                    ? [
                        [block, text.slice(0, -"Bravo".length)],
                        ["paragraph", "Bravo"],
                      ]
                    : [[block, text]]
                ),
                ["paragraph", peer === "word" ? "CharliePeer" : "Charlie"],
              ]);
              const [done, ...undone] = expected;
              undoesInBoth(
                { alice, bob, sync },
                done,
                undone,
                "the repaired document",
                `${peer}: `
              );
            },
            { awareness: true, blockSchema: serverBlockSchema, undo }
          );
        });
      }
    }
  }
}

/** The position inside the first paragraph of the first callout of `doc`, at its start. */
function insideTheCallout(doc: Node): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (node.type.name === "callout") found = pos + 2;
    return true;
  });
  if (found === undefined) throw new Error("the document holds no callout");
  return found;
}

// A collaborator can type inside the block a host write put in while a composition is open, here
// Bob's Q in the callout's paragraph. The repair takes the callout back with the reads and puts it
// in again; it takes the callout back around Q, so Q stays in the callout's paragraph, once, in
// both editors. Under shared Undo the callout put in again is its own step, which holds the host's
// content alone: the first Undo takes back the composed text, and the next the callout, which
// leaves Q where the callout stood. Under local Undo the row reads the repaired document alone:
// that history's Undo of the callout takes Q with it, as it did when the repair put Q before the
// callout. The rows fail where Q goes back in where the callout began, before it (`Alpha Q`, then
// an empty callout), or where the callout's step takes Q with it.
for (const undo of ["local", "shared"] as const) {
  for (const { grow, name, words } of CALLOUT_SHAPES) {
    test(`under ${undo} Undo in two editors, a composition of ${name} that Chromium starts again after the host inserts a callout at its caret, committed while another person types Q in the callout, keeps Q in the callout once${undo === "shared" ? ", and Undo takes back the text, then the host's callout alone" : ""}`, async () => {
      await withTwoEditors(
        insideAParagraph.seed,
        async ({ alice, aliceHandle, bob, sync }) => {
          composeAroundACallout(alice, aliceHandle, (caret) => grow(alice, caret), words);
          sync();
          typeKeys(bob, insideTheCallout(bob.state.doc), "Q");
          sync();
          composeOnThePage(alice, "compositionend", words);
          // Waits for the repair, which runs in the `setTimeout` the end sets.
          await endOfTask();
          sync();
          const alpha = ["paragraph", "Alpha "];
          const callout = ["callout", "Q"];
          const done = [alpha, callout, ["paragraph", `${words.replace("\n", "⏎")}Bravo`]];
          for (const view of [alice, bob]) {
            expect(outline(view.state.doc), "the repaired document").toEqual(done);
            expect(view.state.doc.textContent.match(/Q/g), "Q stands once").toHaveLength(1);
          }
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
          if (undo === "local") return;
          undoesInBoth(
            { alice, bob, sync },
            done,
            [[alpha, callout, ["paragraph", "Bravo"]], [["paragraph", "Alpha QBravo"]]],
            "the repaired document"
          );
        },
        { awareness: true, blockSchema: serverBlockSchema, undo }
      );
    });
  }
}

// Kilo, typed at the end of Charlie and closed, is an Undo step of its own below a composition
// before Bravo. Meanwhile another person adds Peer after Kilo, ProseMirror reads the composition's
// block split as Enter, with no `"composition"` meta, and the host puts Tail after Peer. Their
// change, the binding's whole-document replace, leaves the editor's history no last edited range,
// so the split opens an event there, where the history local Undo rebuilds, which keeps that range,
// joins it to the read before it. Undo takes back the text, then Tail, then Kilo, and keeps Peer.
// The row fails where local Undo counts the events of the editor's history in place of the
// rebuilt one's: one Undo then takes back Tail and Kilo together (`CharliePeer`).
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a composition of Zed\\nMore whose block split is read with no composition meta after another person adds Peer after Kilo, and before the host puts Tail after Peer, keeps Kilo's and Tail's Undo steps apart`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async (editor) => {
        const { view } = editor;
        typeKeys(view, before(view.state.doc, "Charlie") + "Charlie".length, "Kilo");
        separateUndoStep(view);
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        composeOnThePage(view, "compositionstart");
        growAt(view, caret, ["Zed"]);
        theirWords(view, before(view.state.doc, "Kilo") + "Kilo".length, "Peer");
        composeOnThePage(view, "compositionupdate", "Zed\n");
        view.dispatch(view.state.tr.split(caret + "Zed".length));
        asTheHost(() => {
          const at = before(view.state.doc, "Peer") + "Peer".length;
          view.dispatch(view.state.tr.insertText("Tail", at));
        });
        composeOnThePage(view, "compositionupdate", "Zed\nMore");
        // The split put the start of Bravo's paragraph two positions after Zed.
        const bravo = caret + "Zed".length + 2;
        readOver(view, bravo, bravo, "More");
        composeOnThePage(view, "compositionend", "Zed\nMore");
        // Waits for the repair, which runs in the `setTimeout` the end sets.
        await endOfTask();
        const alpha = ["paragraph", "Alpha Bravo"];
        undoesTo(
          editor,
          undo,
          [
            ["paragraph", "Alpha Zed⏎MoreBravo"],
            ["paragraph", "CharlieKiloPeerTail"],
          ],
          [
            [alpha, ["paragraph", "CharlieKiloPeerTail"]],
            [alpha, ["paragraph", "CharlieKiloPeer"]],
            [alpha, ["paragraph", "CharliePeer"]],
          ]
        );
      },
      { undo }
    );
  });
}

// A host dispatch and the normalization it appends are one event, even when that normalization
// removes an inherited mark from a hard break. Undo must remove the formatting, not just cleanup.
for (const undo of ["local", "shared"] as const) {
  for (const composing of [false, true]) {
    test(`under ${undo} Undo, host formatting across a hard break ${composing ? "during a composition" : "without a composition"} is one event with its appended normalization`, async () => {
      await withMarksEditor(
        "Alpha Bravo\n\nCharlie\\\nDelta",
        async ({ depths, press, view }) => {
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          if (composing) {
            composeOnThePage(view, "compositionstart");
            growAt(view, caret, ["Z"]);
          }
          asTheHost(() => {
            const from = before(view.state.doc, "Charlie");
            const to = before(view.state.doc, "Delta") + "Delta".length;
            view.dispatch(view.state.tr.addMark(from, to, view.state.schema.marks.strong.create()));
          });
          if (composing) {
            composeOnThePage(view, "compositionupdate", "Zed");
            readOver(view, caret, caret + 1, "Zed");
            composeOnThePage(view, "compositionend", "Zed");
            await endOfTask();
          }
          expect(undo === "local" ? depths().history : depths().yjs).toBe(composing ? 2 : 1);
          const strong = () => {
            const from = before(view.state.doc, "Charlie");
            const to = before(view.state.doc, "Delta") + "Delta".length;
            return marksBetween(view.state.doc, from, to).filter((read) => read.includes("strong"));
          };
          expect(strong()).toHaveLength(2);
          if (composing) {
            press("Mod-z");
            expect(blocks(view.state.doc)).toEqual([
              ["paragraph", "Alpha Bravo"],
              ["paragraph", "Charlie⏎Delta"],
            ]);
            expect(strong(), "the composition's Undo leaves the host formatting").toHaveLength(2);
          }
          press("Mod-z");
          expect(strong(), "one host Undo removes all its formatting").toEqual([]);
          press("Mod-Shift-z");
          expect(strong(), "one Redo restores all its formatting").toHaveLength(2);
        },
        { undo }
      );
    });
  }
}

// A host replacement inside a discarded read keeps its own event below a later host write.
// The settled document must not fold both surviving writes into the last host's event. So does a
// host insertion strictly inside the composed text, whose original shared Undo entry would find
// nothing to take back once the repair has written the reads again: the row fails where an Undo
// does nothing, or where the host's word outlives the last Undo.
for (const undo of ["local", "shared"] as const) {
  for (const [write, replaced] of [
    ["replacement", 1],
    ["insertion", 0],
  ] as const) {
    for (const cancelled of [true, false]) {
      test(`under ${undo} Undo, a host ${write} in a multiline composition ${cancelled ? "cancelled" : "committed"} stays separate from a later host word through Undo and Redo`, async () => {
        await withMarksEditor(
          TWO_PARAGRAPHS,
          async (editor) => {
            const { view } = editor;
            const caret = before(view.state.doc, "Bravo");
            placeCaret(view, caret);
            growOnThePage(view, caret);
            asTheHost(() => {
              const at = before(view.state.doc, "Zed") + 1;
              view.dispatch(view.state.tr.insertText("Host", at, at + replaced));
            });
            asTheHost(() => {
              const at = before(view.state.doc, "Charlie") + "Charlie".length;
              view.dispatch(view.state.tr.insertText("Tail", at));
            });
            composeOnThePage(view, "compositionend", cancelled ? "" : "Zed\nMore");
            await endOfTask();
            const hosts = [
              ["paragraph", "Alpha HostBravo"],
              ["paragraph", "CharlieTail"],
            ];
            const done = cancelled
              ? hosts
              : [
                  ["paragraph", "Alpha HostZed⏎MoreBravo"],
                  ["paragraph", "CharlieTail"],
                ];
            const undone = [
              ...(cancelled ? [] : [hosts]),
              withCharlie("Alpha HostBravo"),
              withCharlie("Alpha Bravo"),
            ];
            undoesTo(editor, undo, done, undone);
          },
          { undo }
        );
      });
    }
  }
}

// A composition Chromium starts again after the host's callout commits a text of one line, which
// the repair puts in after the callout. Its end runs the input rules as the end of a composition
// does (the patch of `@milkdown/prose`): a rule applies only where its match covers all of the
// composed text, so `**Zed**` gives a bold `Zed` once and `x **Zed**` stays as it came, and the
// rule's change goes with the text in one Undo step. The row fails where the repair runs no rule
// (a literal `**Zed**`), where a rule's match covering less than the text applies, where the
// rule's change is an Undo step of its own, or where the reads stay beside the text.
for (const undo of ["local", "shared"] as const) {
  for (const [words, kept, bold] of [
    ["**Zed**", "Zed", true],
    ["x **Zed**", "x **Zed**", false],
  ] as const) {
    test(`under ${undo} Undo, a composition of ${JSON.stringify(words)} that Chromium starts again after the host inserts a callout at its caret runs a rule only where its match covers all of the composed text, and one Undo takes back the text with the rule's change`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async (editor) => {
          const { handle, view } = editor;
          const grown = [words.slice(0, -3), words.slice(0, -2)];
          composeAroundACallout(view, handle, (caret) => growAt(view, caret, grown), words);
          composeOnThePage(view, "compositionend", words);
          // Waits for the repair, and for the rules' run the end sets, each in a `setTimeout`.
          await endOfTask();
          await endOfTask();
          const zed = before(view.state.doc, "Zed");
          const marks = marksBetween(view.state.doc, zed, zed + 3);
          expect(
            marks.some((read) => read.includes("strong")),
            "Zed is bold"
          ).toBe(bold);
          const [, ...undone] = aroundTheCallout("committed", words);
          const done = [
            ["paragraph", "Alpha "],
            ["callout", ""],
            ["paragraph", `${kept}Bravo`],
          ];
          undoesTo(editor, undo, done, undone);
        },
        { blockSchema: serverBlockSchema, undo }
      );
    });
  }
}

/** The address of the reference `Keyboard alpha`, which a pick of it links its mention to. */
const KEYBOARD = "dispatch://agent/keyboard-alpha";

/** The pick of the reference `Keyboard alpha` from Dispatch's picker, which the host writes
 *  through its handle (`insertReference`) for the query the last `@` of the caret's block opens,
 *  read from the block's text up to the caret, as the picker reads it from the text the editor
 *  reports (`ReferencePickerCaret`). */
function pickKeyboard(view: EditorView, handle: ProofEditorHandle): void {
  const { $head } = view.state.selection;
  const text = $head.parent.textBetween(0, $head.parentOffset, undefined, "\uFFFC");
  const pick = {
    end: text.length,
    href: KEYBOARD,
    start: text.lastIndexOf("@"),
    text: "@Keyboard alpha",
    trigger: "@",
  };
  expect(handle.insertReference(pick), "the host writes the pick").toBe(true);
}

/** Each text of `doc` under a link, in order, with the address it links to. */
function links(doc: Node): string[] {
  const found: string[] = [];
  doc.descendants((node) => {
    const link = node.marks.find((mark) => mark.type.name === "link");
    if (node.isText && link) found.push(`${node.text} -> ${link.attrs.href}`);
    return true;
  });
  return found;
}

/**
 * The compositions a pick from the reference picker ends, each before Bravo in `Alpha Bravo`,
 * through ProseMirror's own listeners: `compose` makes the composition's reads at `caret`; `query`
 * is the paragraph with the composed query, which the Undo of the pick gives back, and `before` the
 * paragraph each later Undo gives back, newest first. One line composed whole, and the query after
 * an `@` typed before the composition, with a pause or right before it, need no repair: the `@`
 * keeps an Undo step of its own below the composition's, even where prosemirror-history joined
 * the composition's first read to it. `Zed\n @Keyboard` set once, and set in steps, where Chromium
 * starts the composition again and reads it in after the ` @Key` it read before, as in the
 * measured runs (` @KeyZed`, ` @KeyboardBravo`), are repaired (`multiline`).
 */
const PICKED_SHAPES = [
  {
    before: ["Alpha Bravo"],
    compose: (view: EditorView, caret: number) => {
      composeOnThePage(view, "compositionstart");
      growAt(view, caret, ["@Keyboard"]);
    },
    multiline: false,
    name: "@Keyboard",
    query: "Alpha @KeyboardBravo",
  },
  {
    before: ["Alpha @Bravo", "Alpha Bravo"],
    compose: (view: EditorView, caret: number) => {
      typeKeys(view, caret, "@");
      separateUndoStep(view);
      composeOnThePage(view, "compositionstart");
      growAt(view, caret + 1, ["Keyb", "Keyboard"]);
    },
    multiline: false,
    name: "Keyboard after a typed @ and a pause",
    query: "Alpha @KeyboardBravo",
  },
  {
    before: ["Alpha @Bravo", "Alpha Bravo"],
    compose: (view: EditorView, caret: number) => {
      typeKeys(view, caret, "@");
      composeOnThePage(view, "compositionstart");
      growAt(view, caret + 1, ["Keyb", "Keyboard"]);
    },
    multiline: false,
    name: "Keyboard right after a typed @",
    query: "Alpha @KeyboardBravo",
  },
  {
    before: ["Alpha @Bravo", "Alpha Bravo"],
    compose: (view: EditorView, caret: number) => {
      typeKeys(view, caret, "@");
      composeOnThePage(view, "compositionstart");
      growAt(view, caret + 1, ["**Key"]);
      composeOnThePage(view, "compositionstart");
      composeOnThePage(view, "compositionupdate", "**Keyboard**");
      readOver(view, caret + 1, caret + 1 + "**Key".length, "**Keyboard**");
    },
    multiline: false,
    name: "**Keyboard** after a typed @ in a restarted composition",
    query: "Alpha @**Keyboard**Bravo",
  },
  {
    before: ["Alpha Bravo"],
    compose: (view: EditorView, caret: number) => {
      composeOnThePage(view, "compositionstart");
      growAt(view, caret, ["Zed\n @Keyboard"]);
    },
    multiline: true,
    name: "Zed\\n @Keyboard set once",
    query: "Alpha Zed⏎ @KeyboardBravo",
  },
  {
    before: ["Alpha Bravo"],
    compose: (view: EditorView, caret: number) => {
      composeOnThePage(view, "compositionstart");
      growAt(view, caret, ["Zed", "Zed\n @Key"]);
      startedAgain(view, "Zed\n @Keyboard", before(view.state.doc, "Bravo"));
    },
    multiline: true,
    name: "Zed\\n @Keyboard set in steps",
    query: "Alpha Zed⏎ @KeyboardBravo",
  },
  {
    before: ["Alpha Bravo"],
    compose: (view: EditorView, caret: number) => {
      composeOnThePage(view, "compositionstart");
      growAt(view, caret, ["Zed\n @Key"]);
      composeOnThePage(view, "compositionupdate", "Zed\n @Keyboard");
      editThePage(view, before(view.state.doc, "@Key") + "@Key".length, "board");
    },
    multiline: true,
    name: "Zed\\n @Keyboard whose pending DOM read contains the pick",
    pick: (view: EditorView, handle: ProofEditorHandle) => {
      const { dispatch } = view;
      let reading = true;
      view.dispatch = (tr) => {
        dispatch(tr);
        if (!reading || !tr.docChanged) return;
        reading = false;
        pickKeyboard(view, handle);
      };
      try {
        withDomGlobals(["getComputedStyle"], () => handle.defineSelection());
      } finally {
        view.dispatch = dispatch;
      }
      expect(reading, "the host picked inside the pending read's dispatch").toBe(false);
    },
    query: "Alpha Zed⏎ @KeyboardBravo",
  },
] as const;

/** The compositions of `PICKED_SHAPES` the repair takes back. */
const MULTILINE_PICKS = PICKED_SHAPES.filter(({ multiline }) => multiline);

/** What follows a pick: no key; the key x typed right after it, within the capture window of
 *  either history, which joins the pick's Undo step as it joins a pick of typed words; or x typed
 *  after a pause past that window, which is an Undo step of its own. */
const AFTER_THE_PICK = [
  ["with no key after it", null],
  ["with x typed right after it", false],
  ["with x typed after a pause", true],
] as const;

/**
 * Composes `shape` before Bravo in `view`, whose document holds `seed` and then `Charlie`, picks
 * Keyboard alpha while ProseMirror composes (`pickKeyboard`), and types what `paused` says
 * (`AFTER_THE_PICK`). Where `hostTail`, the host puts Tail after Charlie (`asTheHost`) while the
 * query is composed, before the pick. Checks the document right after the pick: ProseMirror
 * composes no more, the mention stands linked in place of the query, the caret is right after it
 * and no link mark goes on to what is typed next. Answers the paragraph of the composition after
 * all of it, and the paragraph each Undo gives back, newest first, each with `tail` after Bravo.
 */
function composeAndPick(
  view: EditorView,
  handle: ProofEditorHandle,
  shape: (typeof PICKED_SHAPES)[number],
  paused: boolean | null,
  tail = "",
  hostTail = false
): { done: string; undone: string[] } {
  const caret = before(view.state.doc, "Bravo");
  placeCaret(view, caret);
  shape.compose(view, caret);
  expect(view.composing, "ProseMirror composes the query").toBe(true);
  if (hostTail) {
    asTheHost(() => {
      const at = before(view.state.doc, "Charlie") + "Charlie".length;
      view.dispatch(view.state.tr.insertText("Tail", at));
    });
    expect(view.composing, "ProseMirror still composes the query").toBe(true);
  }
  if ("pick" in shape) shape.pick(view, handle);
  else pickKeyboard(view, handle);
  expect(view.composing, "the pick ended ProseMirror's composition").toBe(false);
  const picked = `${shape.query.slice(0, shape.query.lastIndexOf("@"))}@Keyboard alphaBravo${tail}`;
  expect(blocks(view.state.doc)).toEqual([
    ["paragraph", picked],
    ["paragraph", hostTail ? "CharlieTail" : "Charlie"],
  ]);
  const mention = [`@Keyboard alpha -> ${KEYBOARD}`];
  expect(links(view.state.doc), "the mention stands linked").toEqual(mention);
  const after = before(view.state.doc, "@Keyboard alpha") + "@Keyboard alpha".length;
  expect(view.state.selection.head, "the caret is right after the mention").toBe(after);
  const stored = view.state.storedMarks ?? [];
  expect(
    stored.map((mark) => mark.type.name),
    "no link goes on"
  ).not.toContain("link");
  const undone = [`${shape.query}${tail}`, ...shape.before.map((words) => `${words}${tail}`)];
  if (paused === null) return { done: picked, undone };
  if (paused) separateUndoStep(view);
  expect(typeOnThePage(view, "x").defaultPrevented, "the browser puts the key in").toBe(false);
  expect(links(view.state.doc), "x stands outside the link").toEqual(mention);
  const done = picked.replace("alpha", "alphax");
  return { done, undone: paused ? [picked, ...undone] : undone };
}

/** `words` as the paragraph `outline` reads, with the paragraph `Charlie` after it. */
function withCharlie(words: string): string[][] {
  return [
    ["paragraph", words],
    ["paragraph", "Charlie"],
  ];
}

/** Checks that `doc`, which a Redo gave, holds the mention linked wherever it holds the pick, and
 *  no link where it does not: a Redo that brings the pick back brings its link with it. */
function linkedWherePicked(doc: Node, name: string): void {
  const picked = doc.textContent.includes("@Keyboard alpha");
  expect(links(doc), `${name} gives the mention its link`).toEqual(
    picked ? [`@Keyboard alpha -> ${KEYBOARD}`] : []
  );
}

// A pick from the reference picker can land while the query is still composed: the pick's
// stored marks end ProseMirror's composition inside its dispatch, with no `compositionend`. The
// composition ends as the host's write returns. One line composed whole, or after a typed `@`,
// needs no repair; a multiline query, or one Chromium started again, is repaired with the text of
// its last update, and the pick goes in again over it. Either way the composition is one Undo step
// below the pick's, which stays open for x typed right after it: the first Undo takes back the
// pick, with that x, and gives back the composed query, and the next one the composition. The row
// fails where the reads stay (`Alpha Zed`, ` @KeyZed`, the mention after them), where Undo takes
// back the composition before the pick, which leaves the query behind, or where x goes into a step
// of its own right after the pick, or into the pick's after a pause.
for (const undo of ["local", "shared"] as const) {
  for (const shape of PICKED_SHAPES) {
    for (const [key, paused] of AFTER_THE_PICK) {
      test(`under ${undo} Undo, a pick of Keyboard alpha from the reference picker while ${shape.name} is composed, ${key}, ends the composition with the mention in place of the query, and Undo takes back the pick, then the composition`, async () => {
        await withMarksEditor(
          TWO_PARAGRAPHS,
          async (editor) => {
            const { handle, view } = editor;
            const { done, undone } = composeAndPick(view, handle, shape, paused);
            undoesTo(editor, undo, withCharlie(done), undone.map(withCharlie), linkedWherePicked);
          },
          { undo }
        );
      });
    }
  }
}

// Kilo, typed at the end of Bravo's paragraph before the composition, keeps its own Undo step
// below the composition's, which the repair of a multiline query folds its reads and the pick's
// first write away from. The row fails where the repair takes Kilo with the reads, or joins the
// pick or the composition to Kilo's step.
for (const undo of ["local", "shared"] as const) {
  for (const shape of MULTILINE_PICKS) {
    test(`under ${undo} Undo, a pick of Keyboard alpha while ${shape.name} is composed after Kilo is typed, with x typed right after it, keeps Kilo's step below the composition's`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async (editor) => {
          const { handle, view } = editor;
          typeKeys(view, before(view.state.doc, "Bravo") + "Bravo".length, "Kilo");
          const { done, undone } = composeAndPick(view, handle, shape, false, "Kilo");
          const all = [...undone, "Alpha Bravo"];
          undoesTo(editor, undo, withCharlie(done), all.map(withCharlie), linkedWherePicked);
        },
        { undo }
      );
    });
  }
}

// The same multiline picks, Kilo typed first and x right after, in one of two editors with shared
// Undo, the other reading the composition's reads and each write through Yjs. The row fails where
// the editors end apart after the pick, after x, or after an Undo or Redo.
for (const shape of MULTILINE_PICKS) {
  test(`under shared Undo in two editors, a pick of Keyboard alpha while ${shape.name} is composed after Kilo is typed, with x typed right after it, leaves both editors one document, and each Undo and Redo gives it to both`, async () => {
    await withTwoEditors(
      TWO_PARAGRAPHS,
      async ({ alice, aliceHandle, bob, sync }) => {
        typeKeys(alice, before(alice.state.doc, "Bravo") + "Bravo".length, "Kilo");
        sync();
        const { done, undone } = composeAndPick(alice, aliceHandle, shape, false, "Kilo");
        sync();
        expect(links(bob.state.doc), "the other editor holds the mention").toEqual([
          `@Keyboard alpha -> ${KEYBOARD}`,
        ]);
        const all = [...undone, "Alpha Bravo"];
        undoesInBoth(
          { alice, bob, sync },
          withCharlie(done),
          all.map(withCharlie),
          "after x",
          "",
          linkedWherePicked
        );
      },
      SHARED_UNDO
    );
  });
}

// A write of the host's made while the query is composed, Tail after Charlie, is older than the
// composed text, and the pick that ended the composition is newer than both. The repair of a
// multiline query takes Tail back with the reads under shared Undo and puts it in again over
// `Alpha Bravo`, as an Undo step of its own below the text, and the pick again over the text, as
// the newest; local Undo rebuilds its history in that order. So Undo takes back the pick, then the
// composition, then Tail, and both Undo modes give the same documents. The row fails where Tail's
// step goes above the composition's or the pick's, where the pick does not go in again over the
// text, or where a Redo brings back the mention without its link. The shape whose pick comes
// inside a pending read is left out: after the host's write, no read waits for that pick to come
// inside.
for (const undo of ["local", "shared"] as const) {
  for (const shape of MULTILINE_PICKS.filter((picked) => !("pick" in picked))) {
    test(`under ${undo} Undo, a pick of Keyboard alpha while ${shape.name} is composed, after the host puts Tail after Charlie, keeps Tail, and Undo takes back the pick, then the composition, then Tail`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async (editor) => {
          const { handle, view } = editor;
          const { done, undone } = composeAndPick(view, handle, shape, null, "", true);
          const withTail = (words: string) => [
            ["paragraph", words],
            ["paragraph", "CharlieTail"],
          ];
          undoesTo(
            editor,
            undo,
            withTail(done),
            [...undone.map(withTail), withCharlie("Alpha Bravo")],
            linkedWherePicked
          );
        },
        { undo }
      );
    });
  }
}

// A write of the host's inside the composed query, Host put in Zed, is older than the composed
// text too. Under shared Undo its original step names characters of the reads, which the repair
// writes again as new ones, so its Undo would find nothing to take back: the repair takes it back
// with the reads and puts it in again before the text, as a step of its own, and the pick over the
// text, as the newest. So Undo takes back the pick, then the composition, then Host, and both Undo
// modes give the same documents. The row fails where an Undo does nothing or Host outlives the
// last Undo.
for (const undo of ["local", "shared"] as const) {
  for (const shape of MULTILINE_PICKS.filter((picked) => !("pick" in picked))) {
    test(`under ${undo} Undo, a pick of Keyboard alpha while ${shape.name} is composed, after the host puts Host in its Zed, keeps Host, and Undo takes back the pick, then the composition, then Host`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async (editor) => {
          const { handle, view } = editor;
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          shape.compose(view, caret);
          asTheHost(() => {
            view.dispatch(view.state.tr.insertText("Host", before(view.state.doc, "Zed") + 1));
          });
          expect(view.composing, "ProseMirror still composes the query").toBe(true);
          pickKeyboard(view, handle);
          expect(view.composing, "the pick ended ProseMirror's composition").toBe(false);
          undoesTo(
            editor,
            undo,
            withCharlie("Alpha HostZed⏎ @Keyboard alphaBravo"),
            [
              withCharlie("Alpha HostZed⏎ @KeyboardBravo"),
              withCharlie("Alpha HostBravo"),
              withCharlie("Alpha Bravo"),
            ],
            linkedWherePicked
          );
        },
        { undo }
      );
    });
  }
}

// Both ends of a selection survive the repair independently, including a backwards selection
// and ends inside the composed text. Typing and Backspace replace that selection, not its caret.
for (const undo of ["local", "shared"] as const) {
  for (const shape of ["across", "backwards", "inside"] as const) {
    for (const key of ["x", "Backspace"] as const) {
      test(`under ${undo} Undo, a selection ${shape} a dropped composition is replaced once by ${key}`, async () => {
        await withMarksEditor(
          insideAParagraph.seed,
          async ({ view }) => {
            placeCaret(view, before(view.state.doc, "Bravo"));
            composeOnThePage(view, "compositionstart");
            growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
            pressOnThePage(view);
            const { doc } = view.state;
            const from = shape === "inside" ? before(doc, "Zed") + 1 : before(doc, "Alpha") + 2;
            const to = shape === "inside" ? before(doc, "More") + 2 : before(doc, "Bravo") + 3;
            view.dispatch(
              view.state.tr.setSelection(
                TextSelection.create(
                  doc,
                  shape === "backwards" ? to : from,
                  shape === "backwards" ? from : to
                )
              )
            );
            const event = keyOnThePage(view, key, key === "x" ? 88 : 8);
            if (key === "x") typeOnThePage(view, "x");
            else if (!event.defaultPrevented) view.dispatch(view.state.tr.deleteSelection());
            await endOfTask();
            expect(blocks(view.state.doc)).toEqual([
              [
                "paragraph",
                shape === "inside"
                  ? `Alpha Z${key === "x" ? "x" : ""}reBravo`
                  : `Al${key === "x" ? "x" : ""}vo`,
              ],
            ]);
          },
          { undo }
        );
      });
    }
  }

  for (const act of ["cut", "paste"] as const) {
    for (const browser of ["held", "dropped"] as const) {
      test(`under ${undo} Undo in two editors, a ${act} over More of a ${browser} composition stays deleted by the repair and keeps its own Undo`, async () => {
        await withTwoEditors(
          insideAParagraph.seed,
          async ({ alice, bob, sync }) => {
            placeCaret(alice, before(alice.state.doc, "Bravo"));
            composeOnThePage(alice, "compositionstart");
            growAt(alice, alice.state.selection.from, ["Zed", "Zed\nMore"]);
            pressOnThePage(alice);
            const more = before(alice.state.doc, "More");
            alice.dispatch(
              alice.state.tr.setSelection(TextSelection.create(alice.state.doc, more, more + 4))
            );
            clipboardOnThePage(alice, act, act === "paste" ? "Kilo" : "");
            const kept = act === "paste" ? "Kilo" : "";
            expect(blocks(alice.state.doc), "the act commits nothing").toEqual([
              ["paragraph", "Alpha Zed"],
              ["paragraph", `${kept}Bravo`],
            ]);
            if (browser === "held") {
              composeOnThePage(alice, "compositionend", "Zed\nMore");
              await endOfTask();
            }
            keyOnThePage(alice, "x", 88);
            separateUndoStep(alice);
            typeOnThePage(alice, "x");
            await endOfTask();
            sync();
            const both = (words: string) => {
              for (const view of [alice, bob])
                expect(blocks(view.state.doc)).toEqual([["paragraph", words]]);
              expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
            };
            both(`Alpha Zed⏎${kept}xBravo`);
            pressKey(alice, "Mod-z");
            sync();
            both(`Alpha Zed⏎${kept}Bravo`);
            pressKey(alice, "Mod-z");
            sync();
            both("Alpha Zed⏎MoreBravo");
            pressKey(alice, "Mod-z");
            sync();
            both("Alpha Bravo");
          },
          { awareness: true, undo }
        );
      });
    }
  }

  test(`under ${undo} Undo, an undoable block id stamp does not move a clicked caret into the composed range`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async ({ view }) => {
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        const at = before(view.state.doc, "More") - 1;
        const node = view.state.doc.nodeAt(at);
        expect(node).not.toBeNull();
        view.dispatch(
          view.state.tr.setNodeMarkup(at, undefined, { ...node?.attrs, blockId: "stamped" })
        );
        pressOnThePage(view);
        placeCaret(view, before(view.state.doc, "Bravo") + 3);
        keyOnThePage(view, "x", 88);
        typeOnThePage(view, "x");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha Zed⏎MoreBraxvo"]]);
      },
      { undo }
    );
  });

  test(`under ${undo} Undo, a blur commit requests no scroll after focus has left the editor`, async () => {
    await withMarksEditor(
      TWO_PARAGRAPHS,
      async ({ view }) => {
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        pressOnThePage(view);
        placeCaret(view, before(view.state.doc, "Charlie") + 3);
        const dispatch = view.dispatch;
        const scrolls: boolean[] = [];
        view.dispatch = (tr) => {
          scrolls.push(tr.scrolledIntoView);
          dispatch(tr);
        };
        blurOnThePage(view);
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual(withCharlie("Alpha Zed⏎MoreBravo"));
        expect(scrolls.length).toBeGreaterThan(0);
        expect(scrolls.every((scroll) => !scroll)).toBe(true);
      },
      { undo }
    );
  });

  for (const inputType of ["insertFromPaste", "insertFromDrop", "deleteByCut", "deleteByDrag"]) {
    test(`under ${undo} Undo, browser ${inputType} beforeinput commits nothing while Chromium still holds the composition`, async () => {
      await withMarksEditor(
        insideAParagraph.seed,
        async (editor) => {
          const { view } = editor;
          placeCaret(view, before(view.state.doc, "Bravo"));
          composeOnThePage(view, "compositionstart");
          growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
          const reads = view.state.doc;
          view.dom.dispatchEvent(
            new window.InputEvent("beforeinput", {
              bubbles: true,
              cancelable: true,
              inputType,
              isComposing: false,
            })
          );
          expect(view.composing, "the browser still owns the composition").toBe(true);
          expect(view.state.doc.eq(reads), "the browser edit commits nothing").toBe(true);
          composeOnThePage(view, "compositionend", "Zed\nMore");
          await endOfTask();
          undoesTo(
            editor,
            undo,
            [["paragraph", "Alpha Zed⏎MoreBravo"]],
            [[["paragraph", "Alpha Bravo"]]]
          );
        },
        { undo }
      );
    });
  }
}

// Replaying a host block keeps each collaborator span in its paragraph, including a span that
// inserts a paragraph boundary. Undo removes the composed text before the host's block.
for (const undo of ["local", "shared"] as const) {
  for (const peer of ["two spans", "a block boundary"] as const) {
    test(`under ${undo} Undo in two editors, replaying a callout keeps Bob's ${peer} where he put them`, async () => {
      await withTwoEditors(
        insideAParagraph.seed,
        async ({ alice, aliceHandle, bob, sync }) => {
          const caret = before(alice.state.doc, "Bravo");
          placeCaret(alice, caret);
          composeOnThePage(alice, "compositionstart");
          growAt(alice, caret, ["Zed", "Zed\nMore"]);
          asTheHost(() => {
            expect(aliceHandle.insertTypedBlock("callout")).toBe(true);
            const at = insideTheCallout(alice.state.doc);
            const { paragraph } = alice.state.schema.nodes;
            const texts = peer === "two spans" ? ["First", "Second"] : ["LeftRight"];
            alice.dispatch(
              alice.state.tr.replaceWith(
                at - 1,
                at + 1,
                texts.map((text) => paragraph.create(null, alice.state.schema.text(text)))
              )
            );
          });
          startedAgain(alice, "Zed\nMores", before(alice.state.doc, "Bravo"));
          sync();
          if (peer === "two spans") {
            typeKeys(bob, before(bob.state.doc, "First") + 2, "Q");
            typeKeys(bob, before(bob.state.doc, "Second") + 3, "R");
          } else {
            const at = before(bob.state.doc, "LeftRight") + 4;
            bob.dispatch(bob.state.tr.split(at));
            typeKeys(bob, before(bob.state.doc, "Right"), "Q");
          }
          sync();
          composeOnThePage(alice, "compositionend", "Zed\nMores");
          await endOfTask();
          sync();
          const alpha = ["paragraph", "Alpha "];
          const callout = ["callout", peer === "two spans" ? "FiQrst|SecRond" : "Left|QRight"];
          const done = [alpha, callout, ["paragraph", "Zed⏎MoresBravo"]];
          for (const view of [alice, bob]) {
            expect(outline(view.state.doc)).toEqual(done);
            expect(view.state.doc.textContent.match(/Q/g)).toHaveLength(1);
            if (peer === "two spans")
              expect(view.state.doc.textContent.match(/R/g)).toHaveLength(1);
          }
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
          if (undo === "shared") {
            pressKey(alice, "Mod-z");
            sync();
            for (const view of [alice, bob])
              expect(outline(view.state.doc)).toEqual([alpha, callout, ["paragraph", "Bravo"]]);
            pressKey(alice, "Mod-z");
            sync();
            for (const view of [alice, bob]) {
              expect(view.state.doc.textContent).toBe(
                peer === "two spans" ? "Alpha QRBravo" : "Alpha QBravo"
              );
              expect(
                view.state.doc.content.content.some((node) => node.type.name === "callout")
              ).toBe(false);
            }
            expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
          }
        },
        { awareness: true, blockSchema: serverBlockSchema, undo }
      );
    });
  }
}

/** The position inside the last text block of the first node of `doc` named `name`, at its start. */
function insideTheLastTextblockOf(doc: Node, name: string): number {
  let block: number | undefined;
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (block === undefined && node.type.name === name) {
      block = pos;
      node.descendants((child, at) => {
        if (child.isTextblock) found = pos + 1 + at + 1;
        return !child.isTextblock;
      });
    }
    return true;
  });
  if (found === undefined) throw new Error(`the document holds no ${name} with a text block`);
  return found;
}

// A host write can put in a list or a table at the composition's caret, and another person can
// type in its last text block before the composition ends. The repair takes the write back around
// their text and puts it in again; where no valid step lifts their text out of the write's
// blocks, their text goes back in where the write began. The repair never stops there: each
// character stands once, both editors hold one document, and the first Undo takes back the text.
for (const undo of ["local", "shared"] as const) {
  for (const block of ["bullet_list", "table"] as const) {
    test(`under ${undo} Undo in two editors, a composition that Chromium starts again after the host puts in a ${block} at its caret, committed while another person types Q in it, keeps every character once`, async () => {
      await withTwoEditors(
        TWO_PARAGRAPHS,
        async ({ alice, bob, sync }) => {
          const caret = before(alice.state.doc, "Bravo") + "Bravo".length;
          placeCaret(alice, caret);
          composeOnThePage(alice, "compositionstart");
          growAt(alice, caret, ["Zed", "Zed\nMore"]);
          asTheHost(() => {
            const { nodes } = alice.state.schema;
            const words = (text: string) =>
              nodes.paragraph.create(null, alice.state.schema.text(text));
            const made =
              block === "bullet_list"
                ? nodes.bullet_list.create(null, nodes.list_item.create(null, words("Item")))
                : nodes.table.create(null, [
                    nodes.table_header_row.create(
                      null,
                      nodes.table_header.create(null, words("Head"))
                    ),
                    nodes.table_row.create(null, nodes.table_cell.create(null, words("Item"))),
                  ]);
            alice.dispatch(alice.state.tr.replaceSelectionWith(made));
          });
          expect(alice.composing, "ProseMirror still composes").toBe(true);
          startedAgain(alice, "Zed\nMores", before(alice.state.doc, "Charlie"));
          sync();
          typeKeys(bob, insideTheLastTextblockOf(bob.state.doc, block) + "It".length, "Q");
          sync();
          composeOnThePage(alice, "compositionend", "Zed\nMores");
          await endOfTask();
          sync();
          // A list item takes Q out of the list and back in again around it; a table's cell
          // cannot be lifted out of its row, so Q goes back in where the table began.
          const [composed, made] =
            block === "bullet_list"
              ? [
                  ["paragraph", "Alpha BravoZed⏎Mores"],
                  ["bullet_list", "ItQem"],
                ]
              : [
                  ["paragraph", "Alpha BravoQZed⏎Mores"],
                  ["table", "Head|Item"],
                ];
          const charlie = ["paragraph", "Charlie"];
          for (const view of [alice, bob]) {
            expect(outline(view.state.doc), "the repaired document").toEqual([
              composed,
              made,
              charlie,
            ]);
          }
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
          pressKey(alice, "Mod-z");
          sync();
          for (const view of [alice, bob]) {
            expect(view.state.doc.textContent, "the first Undo takes back the text").not.toContain(
              "Zed"
            );
            expect(view.state.doc.textContent.match(/Q/g), "Q stands once").toHaveLength(1);
          }
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
          if (undo === "local") return;
          for (const view of [alice, bob])
            expect(outline(view.state.doc).slice(1)).toEqual([made, charlie]);
          pressKey(alice, "Mod-z");
          sync();
          for (const view of [alice, bob]) {
            expect(
              outline(view.state.doc).some(([type]) => type === block),
              "the next takes back the block"
            ).toBe(false);
            expect(view.state.doc.textContent.match(/Q/g), "Q stands once").toHaveLength(1);
          }
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
        },
        { awareness: true, blockSchema: serverBlockSchema, undo }
      );
    });
  }
}

for (const undo of ["local", "shared"] as const) {
  for (const ended of ["commit", "key", "blur", "cancel", "Escape"] as const) {
    test(`under ${undo} Undo in two editors, a native composition after a click defers the dropped repair until its ${ended}, keeping its place and a newer Undo step`, async () => {
      await withTwoEditors(
        TWO_PARAGRAPHS,
        async ({ alice, bob, sync }) => {
          placeCaret(alice, before(alice.state.doc, "Bravo"));
          composeOnThePage(alice, "compositionstart");
          growAt(alice, alice.state.selection.from, ["Zed", "Zed\nMore"]);
          sync();
          typeKeys(bob, before(bob.state.doc, "Charlie") + 7, "Peer");
          sync();
          pressOnThePage(alice);
          const at = before(alice.state.doc, "Bravo") + 3;
          placeCaret(alice, at);
          const reads = alice.state.doc;
          composeOnThePage(alice, "compositionstart");
          expect(alice.state.doc.eq(reads), "no redraw at the new native start").toBe(true);
          growAt(alice, at, ["Q", "Qu", "Qui"]);
          expect(blocks(alice.state.doc)).toEqual([
            ["paragraph", "Alpha Zed"],
            ["paragraph", "MoreBraQuivo"],
            ["paragraph", "CharliePeer"],
          ]);
          if (ended === "key") keyOnThePage(alice, "ArrowLeft", 37);
          else if (ended === "blur") {
            pressOnThePage(alice);
            blurOnThePage(alice);
          } else if (ended === "Escape") pressEscape(alice);
          else composeOnThePage(alice, "compositionend", ended === "cancel" ? "" : "Qui");
          await endOfTask();
          sync();
          const cancelled = ended === "cancel" || ended === "Escape";
          const peer = ["paragraph", "CharliePeer"];
          const old = [["paragraph", "Alpha Zed⏎MoreBravo"], peer];
          const seed = [["paragraph", "Alpha Bravo"], peer];
          const done = cancelled ? old : [["paragraph", "Alpha Zed⏎MoreBraQuivo"], peer];
          for (const view of [alice, bob]) expect(blocks(view.state.doc)).toEqual(done);
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
          pressKey(alice, "Mod-z");
          sync();
          for (const view of [alice, bob])
            expect(blocks(view.state.doc)).toEqual(cancelled ? seed : old);
          if (!cancelled) {
            pressKey(alice, "Mod-z");
            sync();
            for (const view of [alice, bob]) expect(blocks(view.state.doc)).toEqual(seed);
          }
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
        },
        { awareness: true, undo }
      );
    });
  }
}

for (const undo of ["local", "shared"] as const) {
  for (const inputType of ["insertFromPaste", "insertFromDrop", "deleteByCut", "deleteByDrag"]) {
    test(`under ${undo} Undo in two editors, browser ${inputType} after a press keeps its native edit outside the composition`, async () => {
      await withTwoEditors(
        TWO_PARAGRAPHS,
        async ({ alice, bob, sync }) => {
          placeCaret(alice, before(alice.state.doc, "Bravo"));
          composeOnThePage(alice, "compositionstart");
          growAt(alice, alice.state.selection.from, ["Zed", "Zed\nMore"]);
          pressOnThePage(alice);
          const at = before(alice.state.doc, "Charlie") + 3;
          const inserts = inputType.startsWith("insert");
          alice.dispatch(
            alice.state.tr.setSelection(
              TextSelection.create(alice.state.doc, at, inserts ? at : at + 2)
            )
          );
          const reads = alice.state.doc;
          alice.dom.dispatchEvent(
            new window.InputEvent("beforeinput", {
              bubbles: true,
              cancelable: true,
              inputType,
              isComposing: false,
            })
          );
          expect(alice.state.doc.eq(reads), "the browser input commits nothing").toBe(true);
          // The native edit as ProseMirror reads it after beforeinput.
          if (inserts) typeText(alice, "Kilo");
          else alice.dispatch(alice.state.tr.deleteSelection());
          composeOnThePage(alice, "compositionend", "Zed\nMore");
          await endOfTask();
          sync();
          const peer = ["paragraph", inserts ? "ChaKilorlie" : "Chaie"];
          const done = [["paragraph", "Alpha Zed⏎MoreBravo"], peer];
          for (const view of [alice, bob]) expect(blocks(view.state.doc)).toEqual(done);
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
        },
        { awareness: true, undo }
      );
    });
  }
}

/** Presses Undo in `editor` once for each document of `undone`, newest first, each giving back
 *  that document (`blocks`). */
function undoesBlocks(editor: MarksEditor, undone: readonly string[][][]): void {
  for (const [index, back] of undone.entries()) {
    editor.press("Mod-z");
    expect(blocks(editor.view.state.doc), `Undo ${index + 1}`).toEqual(back);
  }
}

// A dropped composition whose committed text begins with the words after its caret, `Bravo\nMore`
// at `Alpha |Bravo`, then a new composition after a click in the Bravo after it, in an editor that
// writes no authorship marks, so that no mark tells the composed Bravo from the one after it. The
// new text goes where the click put the caret, over the transactions the repair applied. The row
// fails where it is placed over a diff of the documents, which reads the committed text as put in
// after `Alpha Bravo` and leaves the click before it (`Alpha BraQuvo⏎MoreBravo`).
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a new composition after a click in the Bravo after a dropped composition of Bravo\\nMore goes in at the clicked caret`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async (editor) => {
        const { view } = editor;
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Bravo", "Bravo\nMore"]);
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha Bravo"],
          ["paragraph", "MoreBravo"],
        ]);
        pressOnThePage(view);
        const at = before(view.state.doc, "MoreBravo") + "MoreBra".length;
        placeCaret(view, at);
        composeOnThePage(view, "compositionstart");
        growAt(view, at, ["Q", "Qu"]);
        composeOnThePage(view, "compositionend", "Qu");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha Bravo⏎MoreBraQuvo"]]);
        undoesBlocks(editor, [
          [["paragraph", "Alpha Bravo⏎MoreBravo"]],
          [["paragraph", "Alpha Bravo"]],
        ]);
      },
      { proofMarks: false, undo }
    );
  });
}

// After a new composition that Chromium dropped too, a click inside the first composition's
// reads, at `Ze|d`, and a key: the key commits both and goes in where the click put the caret, in
// the first composition's committed text, which the second one's text after it does not move. The
// row fails where the place is found from the end of the last text put in, after `Qu`, where no
// `Zed\nMore` ends, so that x goes in after `Qu` (`…MoreBraQuxvo`).
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a key after a click inside a dropped composition, with a dropped new composition after it, goes in at the clicked caret`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async ({ view }) => {
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        pressOnThePage(view);
        const at = before(view.state.doc, "Bravo") + "Bra".length;
        placeCaret(view, at);
        composeOnThePage(view, "compositionstart");
        growAt(view, at, ["Q", "Qu"]);
        pressOnThePage(view);
        placeCaret(view, before(view.state.doc, "Zed") + "Ze".length);
        keyOnThePage(view, "x", 88);
        expect(view.composing).toBe(false);
        typeOnThePage(view, "x");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha Zexd⏎MoreBraQuvo"]]);
      },
      { undo }
    );
  });
}

// A composition Chromium still holds, a press, and a cut of `More`; Chromium then commits a text
// that differs from the composition's last update, `Zed\nMore.`. The cut's place maps from the
// last update onto the committed text through a diff of the two, so `More` stays cut, once, and
// the `.` the commit added stays. Undo takes back the cut, then the composition. The row fails
// where the cut's place is looked for with the last update's words, which no longer stand there:
// the cut then lands after the committed text and cuts nothing (`Alpha Zed⏎More.Bravo`).
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo in two editors, a cut over More of a held composition that Chromium commits as Zed\\nMore. keeps More cut once and the full stop`, async () => {
    await withTwoEditors(
      insideAParagraph.seed,
      async ({ alice, bob, sync }) => {
        placeCaret(alice, before(alice.state.doc, "Bravo"));
        composeOnThePage(alice, "compositionstart");
        growAt(alice, alice.state.selection.from, ["Zed", "Zed\nMore"]);
        pressOnThePage(alice);
        const more = before(alice.state.doc, "More");
        alice.dispatch(
          alice.state.tr.setSelection(TextSelection.create(alice.state.doc, more, more + 4))
        );
        clipboardOnThePage(alice, "cut");
        composeOnThePage(alice, "compositionend", "Zed\nMore.");
        await endOfTask();
        sync();
        for (const words of ["Alpha Zed⏎.Bravo", "Alpha Zed⏎More.Bravo", "Alpha Bravo"]) {
          for (const view of [alice, bob])
            expect(blocks(view.state.doc)).toEqual([["paragraph", words]]);
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
          pressKey(alice, "Mod-z");
          sync();
        }
      },
      { awareness: true, undo }
    );
  });
}

// A second new composition after a click inside the first one's reads, at `Q|u`, both after a
// dropped composition: it goes at that place in the first one's committed text. Each composition
// is an Undo step of its own, the newest taken back first. The row fails where the place inside
// the first new composition's reads is mapped over its take-back, which leaves it after `Qu`.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a second new composition after a click inside the first one's reads goes at that place in its committed text`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async (editor) => {
        const { view } = editor;
        placeCaret(view, before(view.state.doc, "Bravo"));
        composeOnThePage(view, "compositionstart");
        growAt(view, view.state.selection.from, ["Zed", "Zed\nMore"]);
        pressOnThePage(view);
        const at = before(view.state.doc, "Bravo") + "Bra".length;
        placeCaret(view, at);
        composeOnThePage(view, "compositionstart");
        growAt(view, at, ["Q", "Qu"]);
        pressOnThePage(view);
        const inside = before(view.state.doc, "Qu") + 1;
        placeCaret(view, inside);
        composeOnThePage(view, "compositionstart");
        growAt(view, inside, ["X"]);
        composeOnThePage(view, "compositionend", "X");
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha Zed⏎MoreBraQXuvo"]]);
        undoesBlocks(editor, [
          [["paragraph", "Alpha Zed⏎MoreBraQuvo"]],
          [["paragraph", "Alpha Zed⏎MoreBravo"]],
          [["paragraph", "Alpha Bravo"]],
        ]);
      },
      { undo }
    );
  });
}

// A dropped composition whose reads hold a hard break, and a node selection of that hard break
// before a key: the repair puts the committed text in with its own hard break, which stays
// selected. The row fails where the node selection maps over the repair, which takes the node out
// and leaves a text selection at an end of the committed text.
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo, a node selection of a hard break inside a dropped composition selects the committed text's hard break`, async () => {
    await withMarksEditor(
      insideAParagraph.seed,
      async ({ view }) => {
        const caret = before(view.state.doc, "Bravo");
        placeCaret(view, caret);
        composeOnThePage(view, "compositionstart");
        composeOnThePage(view, "compositionupdate", "Zed\nMore");
        const { schema } = view.state;
        view.dispatch(
          view.state.tr
            .insert(caret, [
              schema.text("Zed"),
              schema.nodes.hardbreak.create({ isInline: false }),
              schema.text("More"),
            ])
            .setMeta("composition", 1)
        );
        pressOnThePage(view);
        const hardBreak = caret + "Zed".length;
        view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, hardBreak)));
        keyOnThePage(view, "ArrowLeft", 37);
        expect(view.composing).toBe(false);
        expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha Zed⏎MoreBravo"]]);
        const { selection } = view.state;
        expect(selection instanceof NodeSelection, "a node stays selected").toBe(true);
        expect(selection.from).toBe(before(view.state.doc, "More") - 1);
        expect((selection as NodeSelection).node.type.name).toBe("hardbreak");
      },
      { undo }
    );
  });
}

// A paste of a heading over all of the second paragraph of a held composition's reads, `More` and
// the Bravo after it: ProseMirror replaces the whole paragraph with the heading. The repair puts
// the paste in again as the paste made it, from the paste's own steps: the heading stands where
// that paragraph stood, after the composed `Zed`, and Undo takes back the paste, then the
// composition. The row fails where the paste's content is read from the whole document's change
// of size, which takes the heading's words without the heading (`Alpha Zed⏎Kilo`).
for (const undo of ["local", "shared"] as const) {
  test(`under ${undo} Undo in two editors, a heading pasted over the paragraph of More of a held composition stays a heading through the repair`, async () => {
    await withTwoEditors(
      insideAParagraph.seed,
      async ({ alice, bob, sync }) => {
        placeCaret(alice, before(alice.state.doc, "Bravo"));
        composeOnThePage(alice, "compositionstart");
        growAt(alice, alice.state.selection.from, ["Zed", "Zed\nMore"]);
        pressOnThePage(alice);
        const more = before(alice.state.doc, "MoreBravo");
        alice.dispatch(
          alice.state.tr.setSelection(
            TextSelection.create(alice.state.doc, more, more + "MoreBravo".length)
          )
        );
        const clipboardData = new window.DataTransfer();
        clipboardData.setData("text/html", "<h2>Kilo</h2>");
        clipboardData.setData("text/plain", "Kilo");
        const paste = new window.ClipboardEvent("paste", {
          bubbles: true,
          cancelable: true,
          clipboardData,
        });
        withDomGlobals(DOM_GLOBALS, () => alice.dom.dispatchEvent(paste));
        expect(outline(alice.state.doc), "the paste replaces the paragraph").toEqual([
          ["paragraph", "Alpha Zed"],
          ["heading", "Kilo"],
        ]);
        composeOnThePage(alice, "compositionend", "Zed\nMore");
        await endOfTask();
        sync();
        for (const read of [
          [
            ["paragraph", "Alpha Zed"],
            ["heading", "Kilo"],
          ],
          [["paragraph", "Alpha Zed⏎MoreBravo"]],
          [["paragraph", "Alpha Bravo"]],
        ]) {
          for (const view of [alice, bob]) expect(outline(view.state.doc)).toEqual(read);
          expect(alice.state.doc.toJSON()).toEqual(bob.state.doc.toJSON());
          pressKey(alice, "Mod-z");
          sync();
        }
      },
      { awareness: true, undo }
    );
  });
}
