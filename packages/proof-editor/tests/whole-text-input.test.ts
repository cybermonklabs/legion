/**
 * Text that arrives in one piece - an input method's commit, autocorrect, dictation or a browser's
 * insert - reaches the editor's input rules as one `handleTextInput` call, the way ProseMirror reads
 * the browser's edit back (`readDOMChange`), and `typeText` makes that call. The patch of
 * `@milkdown/prose` (`docs/upstream.md`) puts such a text into the document before the rules read
 * it, so a rule that matches it keeps its words, and a text no rule matches stays as it came; no
 * rule runs on such a text that holds a line break. The end of a composition whose text holds a
 * line break, or none, runs the rules at the caret as the unpatched package runs them.
 *
 * A text that holds a line break the editor puts in itself (`src/whole-text-input.ts`): one the
 * browser would insert, offered here as the `beforeinput` the browser sends first.
 *
 * A composition over a selection replaces the selected content, and each character it puts in
 * carries the authorship mark a typed character carries (`src/authored-tracker.ts`): the browser
 * edits the page, and ProseMirror's own DOM observer reads the edit back (`readDOMChange`).
 */
import { expect, test } from "bun:test";
import { customInputRulesKey } from "@milkdown/kit/prose";
import type { Node } from "@milkdown/kit/prose/model";
import { AllSelection, type Selection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import type * as Y from "yjs";
import { domObserverOf, endOfTask } from "../src/progressive-build";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret, withDomGlobals } from "./paste";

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
 * The end of a composition of one line runs the input rules at the caret, a task later, and a rule
 * applies only where its match covers all of the composition's text, as for a text inserted in one
 * piece: a composed `x **Zed**`, which the strong rule's match `**Zed**` does not cover, stays as it
 * came, and a composed `**Zed**` makes `Zed` bold. The composition's one read is a transaction
 * carrying ProseMirror's `"composition"` meta, as each of its reads does.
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

/** Each text block of `doc`, in order, as its runs of text, each with the names of its marks other
 *  than authorship's, a run joined to the one before it where both carry the same marks. */
function markedRuns(doc: Node): [string, string[]][][] {
  const read: [string, string[]][][] = [];
  doc.descendants((block) => {
    if (!block.isTextblock) return true;
    const runs: [string, string[]][] = [];
    block.forEach((child) => {
      const names = child.marks
        .map((mark) => mark.type.name)
        .filter((name) => name !== "proofAuthored");
      const text = child.isText ? (child.text ?? "") : "\uFFFC";
      const last = runs.at(-1);
      if (last !== undefined && last[1].join() === names.join()) last[0] += text;
      else runs.push([text, names]);
    });
    read.push(runs);
    return false;
  });
  return read;
}

/**
 * The end of a composition whose text holds a line break, or none, as when the person cancels it,
 * runs every input rule at the caret a task later, with no coverage limit, as the unpatched plugin
 * runs them: these two rows hold the patch's `compositionend` to the unpatched package's. The
 * composition of `Zed\n**More**` is read as Chromium edits the page, its block split at the line
 * break, so the strong rule's match `**More**` at the caret covers its last line alone, and it
 * applies. The cancelled composition's reads put `Kilo` in and take it out again, and the strong
 * rule then takes the literal delimiters before the caret. Each row fails where the handler runs no
 * rule at the end of such a composition.
 */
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
    // Waits for the input rules' run, which the `compositionend` handler sets in a `setTimeout`.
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
    // Waits for the input rules' run, which the `compositionend` handler sets in a `setTimeout`.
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
          const expected = place.characters.flatMap(([words, authored]) =>
            [...words].map((character): [string, unknown[]] => [character, authored ? typed : []])
          );
          expect(markedCharacters(view.state.doc)).toEqual(expected);
          if (place.blocks !== undefined) expect(blocks(view.state.doc)).toEqual(place.blocks);
        },
        { proofMarks }
      );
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

/** The authorship mark, as JSON, that a character the reader `alice` types carries in `view`'s
 *  editor. */
function typedMark(view: EditorView): unknown {
  return view.state.schema.marks.proofAuthored.create({ by: "human:alice" }).toJSON();
}

/** What `markedCharacters` reads over `runs`, each a text and whether its characters carry
 *  `typed`, the marks of a typed character, or none. */
function charactersOf(
  runs: readonly (readonly [string, boolean])[],
  typed: unknown
): [string, unknown[]][] {
  return runs.flatMap(([words, authored]) =>
    [...words].map((character): [string, unknown[]] => [character, authored ? [typed] : []])
  );
}

/** The document the shared Yjs document holds, which is where Dispatch stores authorship. */
function sharedDocument(ydoc: Y.Doc, view: EditorView): Node {
  return yXmlFragmentToProseMirrorRootNode(ydoc.getXmlFragment("prosemirror"), view.state.schema);
}

/** Records, from now on, each text ProseMirror offers the `handleTextInput` props, through a
 *  direct prop of the view, which ProseMirror asks first and which hands the text on to the one
 *  it replaces, and answers the record. */
function offeredTexts(view: EditorView): string[] {
  const offered: string[] = [];
  const own = view.props.handleTextInput;
  view.setProps({
    handleTextInput(view, from, to, text, deflt) {
      offered.push(text);
      return own?.call(view.props, view, from, to, text, deflt) ?? false;
    },
  });
  return offered;
}

/**
 * Sends a composition event of `type` carrying `data` to the editable, as the browser does: to every
 * `handleDOMEvents` handler of its type, then to ProseMirror's own (prosemirror-view's
 * `editHandlers`), which starts and ends its composition (`view.composing`) and, at a start over a
 * selection, reads the page's selection and deletes a selection across blocks that reads back as
 * the editor's. happy-dom's `CompositionEvent` takes no `data`, so the event carries `data` as a
 * property of its own.
 */
function composeOnThePage(
  view: EditorView,
  type: "compositionend" | "compositionstart" | "compositionupdate",
  data = ""
): void {
  const event = Object.assign(new window.CompositionEvent(type, { bubbles: true }), { data });
  view.dom.dispatchEvent(event);
}

/** A place on the page: a DOM node and an offset in it. */
type PagePlace = [globalThis.Node, number];

/**
 * Makes the page's edit of one update of a composition with `edit`, puts the page's caret at the
 * place `edit` answers, and has ProseMirror's DOM observer read both now (`DOMObserver.flush`), as
 * its `MutationObserver` would a microtask later. happy-dom reports the caret's move at once, which
 * a browser reports in a task of its own, so that report is dropped. The first read of a view's DOM
 * change calls `getComputedStyle` bare (`checkCSS`), so for the read that global is the window's.
 */
function readAnUpdate(view: EditorView, edit: () => PagePlace): void {
  const page = view.dom.ownerDocument;
  const drop = (event: Event) => event.stopImmediatePropagation();
  withDomGlobals(["getComputedStyle"], () => {
    const [node, offset] = edit();
    page.addEventListener("selectionchange", drop, true);
    try {
      page.getSelection()?.collapse(node, offset);
    } finally {
      page.removeEventListener("selectionchange", drop, true);
    }
    domObserverOf(view).flush();
  });
}

/** The page's edit of a composition's first update over a selection of every block, as the
 *  browser leaves the page: the first block's first text node holds `text` and nothing after it,
 *  and every other block is gone. Answers the place after `text`. */
function overEveryBlock(view: EditorView, text: string): PagePlace {
  const [first, ...rest] = Array.from(view.dom.children);
  const node = first?.firstChild;
  if (!node || node.nodeType !== node.TEXT_NODE) {
    throw new Error("the page's first block opens with no text");
  }
  (node as Text).data = text;
  while (node.nextSibling) node.nextSibling.remove();
  for (const block of rest) block.remove();
  return [node, text.length];
}

/** The page's edit of an update that puts `text` in at the page's caret, which stands where the
 *  editor's selection does: `text` goes into the text node the caret stands in or after. Answers
 *  the place after `text`. */
function atTheCaret(view: EditorView, text: string): PagePlace {
  const at = view.domAtPos(view.state.selection.head, -1);
  let node: globalThis.Node | null = at.node;
  let offset = at.offset;
  if (node.nodeType !== node.TEXT_NODE) {
    node = node.childNodes[offset - 1] ?? null;
    while (node !== null && node.nodeType !== node.TEXT_NODE) node = node.lastChild;
    if (node === null) throw new Error("no text stands before the page's caret");
    offset = (node as Text).length;
  }
  (node as Text).insertData(offset, text);
  return [node, offset + text.length];
}

/** The page's edit of an update that puts a line break and then `text` in at `place`, in the
 *  top-level block `block`, as Chromium edits the page for a composition's line break: the block
 *  splits there, and `text` opens a copy of it that holds what stood after `place`. Answers the
 *  place after `text`. */
function splitAt(view: EditorView, block: Element, place: PagePlace, text: string): PagePlace {
  const page = view.dom.ownerDocument;
  const after = page.createRange();
  after.setStart(...place);
  after.setEnd(block, block.childNodes.length);
  const moved = after.extractContents();
  const next = block.cloneNode(false);
  const opening = page.createTextNode(text);
  next.appendChild(opening);
  next.appendChild(moved);
  block.after(next);
  return [opening, text.length];
}

/** `splitAt` the page's caret, which stands where the editor's selection does, in the top-level
 *  block that holds it. */
function splitAtTheCaret(view: EditorView, text: string): PagePlace {
  const { $head } = view.state.selection;
  const block = view.nodeDOM($head.before(1));
  if (block === null || block.nodeType !== block.ELEMENT_NODE) {
    throw new Error("the caret's block draws no element");
  }
  const { node, offset } = view.domAtPos($head.pos, 1);
  return splitAt(view, block as Element, [node, offset], text);
}

/** Each text a composition's updates `updates` adds to the text before it. */
function addedBy(updates: readonly string[]): string[] {
  return updates.map((update, index) => update.slice(index === 0 ? 0 : updates[index - 1].length));
}

/** A selection a composition of `Zed` starts over in a document of the paragraphs `Alpha` and
 *  `Bravo`: how a row makes it, the text blocks the start of the composition leaves, the page's
 *  edit of its first update, the position the composed text starts at, the paragraph it leaves and
 *  that paragraph's characters, each marked as typed or not, and whether ProseMirror offers
 *  `handleTextInput` its first update. */
const COMPOSED_SELECTIONS: {
  name: string;
  select: (doc: Node) => Selection;
  started: string[][];
  first: (view: EditorView, text: string) => PagePlace;
  at: number;
  paragraph: string;
  characters: [string, boolean][];
  firstOffered: boolean;
}[] = [
  {
    name: "over the whole document",
    select: (doc) => new AllSelection(doc),
    // The whole document reads back off the page as a text selection, which ProseMirror takes in
    // its place, and the browser deletes the blocks with the composition's first update.
    started: [
      ["paragraph", "Alpha"],
      ["paragraph", "Bravo"],
    ],
    first: overEveryBlock,
    at: 1,
    paragraph: "Zed",
    characters: [["Zed", true]],
    firstOffered: false,
  },
  {
    name: "over a selection from Al|pha to Bra|vo",
    select: (doc) => TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
    // A selection across blocks that reads back off the page as the editor's, ProseMirror
    // deletes itself, and the composition goes on at the caret it leaves.
    started: [["paragraph", "Alvo"]],
    first: atTheCaret,
    at: 3,
    paragraph: "AlZedvo",
    characters: [
      ["Al", false],
      ["Zed", true],
      ["vo", false],
    ],
    firstOffered: true,
  },
];

/** The two ways an input method sets `Zed`: in one update, and one character more at each. */
const ZED_UPDATES = [
  ["in one update", ["Zed"]],
  ["one character more at each update", ["Z", "Ze", "Zed"]],
] as const;

/** What a row reads after the page's edit of one update is read: `markedCharacters` of the
 *  document, and the anchor and head of the editor's selection. */
interface UpdateRead {
  characters: [string, unknown[]][];
  selection: [number, number];
}

/**
 * Starts a composition with the editor's selection at `select`, sets its text through `updates`,
 * each a `compositionupdate` and then the page's edit of it, `edits.first` for the first update
 * and `edits.next` for each after it, given the text the update adds, each read back by
 * ProseMirror's own DOM observer, ends it with `ended` as its text, and waits for the input rules'
 * run at its end. `started` reads the document right after the composition starts. Answers the
 * texts ProseMirror offered `handleTextInput` meanwhile, and what the row read after each update.
 */
async function composeOver(
  view: EditorView,
  select: (doc: Node) => Selection,
  updates: readonly string[],
  edits: {
    first: (view: EditorView, text: string) => PagePlace;
    next: (view: EditorView, text: string) => PagePlace;
  },
  ended: string,
  started: (doc: Node) => void = () => {}
): Promise<{ offered: string[]; reads: UpdateRead[] }> {
  view.focus();
  view.dispatch(view.state.tr.setSelection(select(view.state.doc)));
  const offered = offeredTexts(view);
  composeOnThePage(view, "compositionstart");
  started(view.state.doc);
  const reads = addedBy(updates).map((added, index): UpdateRead => {
    composeOnThePage(view, "compositionupdate", updates[index]);
    readAnUpdate(view, () => (index === 0 ? edits.first : edits.next)(view, added));
    const { anchor, head } = view.state.selection;
    return { characters: markedCharacters(view.state.doc), selection: [anchor, head] };
  });
  composeOnThePage(view, "compositionend", ended);
  // Waits for the input rules' run, which the `compositionend` handler sets in a `setTimeout`.
  await endOfTask();
  return { offered, reads };
}

/**
 * A composition of one line that starts over a selection replaces the selected content, whether
 * the input method sets `Zed` in one update or one character more at each: the blocks the
 * selection ran across become one paragraph that holds `Zed` where the selection was, and each
 * read of an update leaves the caret at the end of the text composed so far, as ProseMirror takes
 * it off the page. Each composed character carries the authorship mark a typed character carries,
 * in the editor and in the shared document, and the text outside the selection none. Over the
 * whole document, ProseMirror reads the browser's deletion of the blocks and the first update as
 * one replace across blocks, which it offers no `handleTextInput` (prosemirror-view's
 * `readDOMChange`), so the rows over the whole document fail where only `handleTextInput` marks a
 * composition's text. Over a selection from one paragraph into the next, ProseMirror deletes the
 * selection when the composition starts, and offers each update to `handleTextInput`. While it
 * composes, ProseMirror leaves the composition's text on the page as the browser drew it, without
 * the authorship mark the document gives it, so each read after one that marked text differs from
 * the document from the composition's first character, and ProseMirror offers `handleTextInput`
 * the composition's whole text: `Ze`, then `Zed`, as it did before over a selection from one
 * paragraph into the next, and as it now does over the whole document, where it offered `e`, then
 * `d`, while the first update's text took no mark.
 */
for (const selection of COMPOSED_SELECTIONS) {
  for (const [how, updates] of ZED_UPDATES) {
    test(`Zed composed ${how} ${selection.name} replaces the selection, each composed character typed`, async () => {
      await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
        const { offered, reads } = await composeOver(
          view,
          selection.select,
          updates,
          { first: selection.first, next: atTheCaret },
          "Zed",
          (doc) =>
            expect(blocks(doc), "the blocks the composition starts on").toEqual(selection.started)
        );
        expect(
          reads.map((read) => read.selection),
          "the selection after each update's read"
        ).toEqual(
          updates.map((update) => [selection.at + update.length, selection.at + update.length])
        );
        const expected = charactersOf(selection.characters, typedMark(view));
        expect(blocks(view.state.doc)).toEqual([["paragraph", selection.paragraph]]);
        expect(markedCharacters(view.state.doc)).toEqual(expected);
        expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
        expect(offered, "the texts ProseMirror offered handleTextInput").toEqual(
          selection.firstOffered ? [...updates] : updates.slice(1)
        );
      });
    });
  }
}

/**
 * A composition whose text holds a line break is not this module's to mark: from the update whose
 * text first holds one, every read of it is marked as before, through `handleTextInput` alone.
 * Over the whole document, the first read of an update `Zed` is typed, and the next update,
 * `Zed\nMore`, reads `Zed` off the page again, which ProseMirror drew without the mark. Where the
 * page splits the paragraph at the line break, that read replaces the blocks and puts `Zed` back
 * with no mark, so no character ends marked, as before. Where the page keeps the line break in the
 * paragraph's text, which ProseMirror reads as a space, that read is offered to `handleTextInput`
 * as `Zed More`, all of which the typing path marks: `Zed` keeps the typist's mark, where before
 * only ` More` took it. Both rows fail where only `handleTextInput` marks a composition's text.
 */
for (const { how, next, ends } of [
  {
    how: "splits the paragraph there ends with no character marked",
    next: (view: EditorView, added: string) => splitAtTheCaret(view, added.slice(1)),
    ends: [
      ["paragraph", "Zed", false],
      ["paragraph", "More", false],
    ],
  },
  {
    how: "keeps it in the paragraph's text keeps the typist's mark on the first read's text",
    next: atTheCaret,
    ends: [["paragraph", "Zed More", true]],
  },
] as const) {
  test(`a composition over the whole document whose later update holds a line break, which the page ${how}`, async () => {
    await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
      const { reads } = await composeOver(
        view,
        (doc) => new AllSelection(doc),
        ["Zed", "Zed\nMore"],
        { first: overEveryBlock, next },
        "Zed\nMore"
      );
      const typed = typedMark(view);
      expect(reads[0].characters, "after the first update").toEqual(
        charactersOf([["Zed", true]], typed)
      );
      const expected = charactersOf(
        ends.map(([, words, authored]): [string, boolean] => [words, authored]),
        typed
      );
      expect(blocks(view.state.doc)).toEqual(ends.map(([type, words]) => [type, words]));
      expect(markedCharacters(view.state.doc)).toEqual(expected);
      expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    });
  });
}

/**
 * Where the first update over the whole document already holds the line break, no character
 * takes a mark, as before, whether the page keeps the line break in the block's text, which
 * ProseMirror reads as a space in one paragraph, or splits the block there. The first row fails
 * where the line break of an update does not end the record of the composition.
 */
for (const [how, first, paragraphs] of [
  [
    "keeps it in the block's text",
    (view: EditorView) => overEveryBlock(view, "Zed\nMore"),
    [["paragraph", "Zed More"]],
  ],
  [
    "splits the block there",
    (view: EditorView) => {
      const place = overEveryBlock(view, "Zed");
      return splitAt(view, view.dom.children[0], place, "More");
    },
    [
      ["paragraph", "Zed"],
      ["paragraph", "More"],
    ],
  ],
] as const) {
  test(`a composition over the whole document whose first update holds a line break, which the page ${how}, marks no character`, async () => {
    await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
      await composeOver(
        view,
        (doc) => new AllSelection(doc),
        ["Zed\nMore"],
        { first, next: atTheCaret },
        "Zed\nMore"
      );
      expect(blocks(view.state.doc)).toEqual(paragraphs.map(([type, words]) => [type, words]));
      const expected = charactersOf(
        paragraphs.map(([, words]): [string, boolean] => [words, false]),
        null
      );
      expect(markedCharacters(view.state.doc)).toEqual(expected);
      expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    });
  });
}

/**
 * A composition over the whole document that a write of the page meets before its first read, a
 * change of the document that is no read of the composition, is marked as before: that read,
 * which reaches no `handleTextInput`, puts `Zed` in with no mark. The row fails where such a write
 * does not end the record of the composition.
 */
test("a composition of Zed over the whole document that a write of the page meets before its first read marks no character, as before", async () => {
  await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
    await composeOver(
      view,
      (doc) => new AllSelection(doc),
      ["Zed"],
      { first: overEveryBlock, next: atTheCaret },
      "Zed",
      () => view.dispatch(view.state.tr.insertText("Kilo ", 1))
    );
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Zed"]]);
    const expected = charactersOf([["Zed", false]], null);
    expect(markedCharacters(view.state.doc)).toEqual(expected);
    expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
  });
});

/**
 * A composition at a caret is marked as before: its first update `Zed`, read in one text node, is
 * offered to `handleTextInput` and typed, and the next, `Zed\nMore`, whose page edit splits the
 * paragraph, reads `Zed` off the page again, without the mark, and is offered to none.
 */
test("a composition at a caret whose later update holds a line break is marked as before", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view, ydoc }) => {
    const { offered, reads } = await composeOver(
      view,
      (doc) => TextSelection.create(doc, before(doc, "Bravo")),
      ["Zed", "Zed\nMore"],
      { first: atTheCaret, next: (view, added) => splitAtTheCaret(view, added.slice(1)) },
      "Zed\nMore"
    );
    const typed = typedMark(view);
    expect(reads[0].characters, "after the first update").toEqual(
      charactersOf(
        [
          ["Alpha ", false],
          ["Zed", true],
          ["Bravo", false],
        ],
        typed
      )
    );
    const expected = charactersOf(
      [
        ["Alpha Zed", false],
        ["MoreBravo", false],
      ],
      typed
    );
    expect(blocks(view.state.doc)).toEqual([
      ["paragraph", "Alpha Zed"],
      ["paragraph", "MoreBravo"],
    ]);
    expect(markedCharacters(view.state.doc)).toEqual(expected);
    expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    expect(offered, "the texts ProseMirror offered handleTextInput").toEqual(["Zed"]);
  });
});
