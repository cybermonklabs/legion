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
 * edits the page, and ProseMirror's own DOM observer reads the edit back (`readDOMChange`). Over
 * the whole document the composition starts at a caret, in the one empty paragraph the editor
 * leaves when it deletes the document at `compositionstart` (`src/whole-text-input.ts`).
 */
import { expect, test } from "bun:test";
import { customInputRulesKey } from "@milkdown/kit/prose";
import type { Node } from "@milkdown/kit/prose/model";
import { AllSelection, type Selection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import { createHeadlessProof } from "../src/lib-headless";
import { domObserverOf, endOfTask } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret, withDomGlobals } from "./paste";

type WrittenTree = { type: string; content: WrittenTree[] } | { text: string; marks: string[] };

const reader = createHeadlessProof({ blockId: null });
const block = (type: string, ...content: WrittenTree[]): WrittenTree => ({ type, content });
const plain = (text: string): WrittenTree => ({ text, marks: [] });
const marked = (mark: string): WrittenTree => ({ text: "Zed", marks: [mark] });

/** Text and mark ranges, without block ids, authorship or delimiter spelling. */
function textAndMarks(node: Node): WrittenTree {
  if (node.isText) {
    return {
      text: node.text ?? "",
      marks: node.marks
        .filter((mark) => mark.type.name !== "proofAuthored")
        .map((mark) => mark.type.name),
    };
  }
  const content: WrittenTree[] = [];
  node.forEach((child) => {
    const read = textAndMarks(child);
    const prior = content.at(-1);
    if (
      "text" in read &&
      prior !== undefined &&
      "text" in prior &&
      prior.marks.length === read.marks.length &&
      prior.marks.every((mark) => read.marks.includes(mark))
    ) {
      prior.text += read.text;
    } else {
      content.push(read);
    }
  });
  return { type: node.type.name, content };
}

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

/** A document, where its caret goes, and the expected tree after an input rule marks `Zed`. */
interface Place {
  caret: (doc: Node) => number;
  name: string;
  seed: string;
  writtenTree: (mark: string) => WrittenTree;
}

const insideAParagraph: Place = {
  caret: (doc) => before(doc, "Bravo"),
  name: "inside a paragraph",
  seed: "Alpha Bravo",
  writtenTree: (mark) =>
    block("doc", block("paragraph", plain("Alpha "), marked(mark), plain("Bravo"))),
};

/** The three places the words go: the outer item of `- - Bravo`, the start of a list item, and
 *  inside a paragraph. */
const PLACES: Place[] = [
  {
    caret: firstEmptyTextblock,
    name: "in the outer item of - - Bravo",
    seed: "- - Bravo",
    writtenTree: (mark) =>
      block(
        "doc",
        block(
          "bullet_list",
          block(
            "list_item",
            block("paragraph", marked(mark)),
            block("bullet_list", block("list_item", block("paragraph", plain("Bravo"))))
          )
        )
      ),
  },
  {
    caret: (doc) => before(doc, "Bravo"),
    name: "at the start of a list item",
    seed: "- Bravo",
    writtenTree: (mark) =>
      block(
        "doc",
        block("bullet_list", block("list_item", block("paragraph", marked(mark), plain("Bravo"))))
      ),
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
  put: (view: EditorView) => void,
  expected?: WrittenTree
): Promise<{ markdown: string; text: string; zed: string[] }> {
  let markdown = "";
  let text = "";
  const zed: string[] = [];
  await withMarksEditor(place.seed, async ({ handle, view }) => {
    placeCaret(view, place.caret(view.state.doc));
    put(view);
    const written = handle.getMarkdown();
    markdown = written.replace(/<span data-proof="authored"[^>]*>|<\/span>/g, "");
    if (expected !== undefined) {
      const proof = await reader;
      expect(textAndMarks(proof.parseMarkdown(written)), JSON.stringify(written)).toEqual(expected);
    }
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

/** Each mark rule's input delimiters around `Zed`, and the mark the rule puts on it. */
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
      const { text, zed } = await after(
        place,
        (view) => typeText(view, words),
        place.writtenTree(mark)
      );
      expect(zed).toEqual([mark]);
      expect(text).not.toContain(words);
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
  const { zed } = await after(place, (view) => typeText(view, "d**"), place.writtenTree("strong"));
  expect(zed).toEqual(["strong"]);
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
          const expected = charactersOf(place.characters, typed);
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
// `**Zed\nMore**`, across its line break, so only `handleTextInput`'s line-break check keeps that
// text as it came. The match `**More**` covers the last line of `Zed\n**More**` alone, and
// `**Zed**` the first line of `**Zed**\nMore`: their rows fail where a rule runs on one line of the
// text.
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
  typed: unknown[]
): [string, unknown[]][] {
  return runs.flatMap(([words, authored]) =>
    [...words].map((character): [string, unknown[]] => [character, authored ? typed : []])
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

/** The page's edit of a text the browser inserts over a selection of every block: the first
 *  block's first text node holds `text` and nothing after it, and every other block is gone.
 *  Answers the place after `text`. */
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
 *  editor's selection does: `text` goes into the text node the caret stands in or after, or, where
 *  no text stands before the caret, as in the one empty paragraph a composition over the whole
 *  document starts in, into a text node of its own at the caret. Answers the place after `text`. */
function atTheCaret(view: EditorView, text: string): PagePlace {
  const at = view.domAtPos(view.state.selection.head, -1);
  let node: globalThis.Node | null = at.node;
  let offset = at.offset;
  if (node.nodeType !== node.TEXT_NODE) {
    node = node.childNodes[offset - 1] ?? null;
    while (node !== null && node.nodeType !== node.TEXT_NODE) node = node.lastChild;
    if (node === null) {
      const opening = view.dom.ownerDocument.createTextNode(text);
      at.node.insertBefore(opening, at.node.childNodes[at.offset] ?? null);
      return [opening, text.length];
    }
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
 *  `Bravo`: how a row makes it, the text blocks the start of the composition leaves, the position
 *  the composed text starts at, and the paragraph it leaves and that paragraph's characters, each
 *  marked as typed or not. */
const COMPOSED_SELECTIONS: {
  name: string;
  select: (doc: Node) => Selection;
  started: string[][];
  at: number;
  paragraph: string;
  characters: [string, boolean][];
}[] = [
  {
    name: "over the whole document",
    select: (doc) => new AllSelection(doc),
    // The editor deletes the whole document itself, which reads back off the page as a text
    // selection ProseMirror would take in its place, and the composition goes on at the caret in
    // the one empty paragraph that leaves.
    started: [["paragraph", ""]],
    at: 1,
    paragraph: "Zed",
    characters: [["Zed", true]],
  },
  {
    name: "over a selection from Al|pha to Bra|vo",
    select: (doc) => TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
    // A selection across blocks that reads back off the page as the editor's, ProseMirror
    // deletes itself, and the composition goes on at the caret it leaves.
    started: [["paragraph", "Alvo"]],
    at: 3,
    paragraph: "AlZedvo",
    characters: [
      ["Al", false],
      ["Zed", true],
      ["vo", false],
    ],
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
 * A composition of one line that starts over a selection across text blocks replaces the selected
 * content, whether the input method sets `Zed` in one update or one character more at each: the
 * selection goes when the composition starts, and the composition goes on at the caret that
 * leaves, so the blocks the selection ran across become one paragraph that holds `Zed` where the
 * selection was. Each read of an update leaves the caret at the end of the text composed so far, as
 * ProseMirror takes it off the page. Each composed character carries the authorship mark a typed
 * character carries, in the editor and in the shared document, and the text outside the selection
 * none. Over a selection from one paragraph into the next, ProseMirror deletes the selection
 * itself. Over the whole document, ProseMirror takes the page's reading of the selection, a text
 * selection, and deletes nothing, so the editor deletes the document first
 * (`src/whole-text-input.ts`), and the rows over the whole document fail at the blocks the
 * composition starts on without that deletion. At the caret, ProseMirror offers each update to
 * `handleTextInput`. While it composes, ProseMirror leaves the composition's text on the page as
 * the browser drew it, without the authorship mark the document gives it, so each read after one
 * that marked text differs from the document from the composition's first character, and
 * ProseMirror offers `handleTextInput` the composition's whole text: `Z`, `Ze`, then `Zed`.
 */
for (const selection of COMPOSED_SELECTIONS) {
  for (const [how, updates] of ZED_UPDATES) {
    test(`Zed composed ${how} ${selection.name} replaces the selection, each composed character typed`, async () => {
      await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
        const { offered, reads } = await composeOver(
          view,
          selection.select,
          updates,
          { first: atTheCaret, next: atTheCaret },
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
        const expected = charactersOf(selection.characters, [typedMark(view)]);
        expect(blocks(view.state.doc)).toEqual([["paragraph", selection.paragraph]]);
        expect(markedCharacters(view.state.doc)).toEqual(expected);
        expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
        expect(offered, "the texts ProseMirror offered handleTextInput").toEqual([...updates]);
      });
    });
  }
}

/**
 * A composition over the whole document starts at a caret: at `compositionstart` the editor
 * deletes the document (`src/whole-text-input.ts`), before ProseMirror's own handler, which takes
 * the page's reading of the selection, a text selection, in place of the editor's and deletes
 * nothing. So the composition starts in the one empty paragraph the deletion leaves, with the
 * caret in it, and `Alo`, which shares `Al` with `Alpha` and `o` with `Bravo`, set one character
 * more at each update, each letter put in at the page's caret as the browser composes there,
 * leaves one paragraph `Alo`: the caret after each letter as it comes, and every composed
 * character the typist's, in the editor and in the shared document. The row fails without that
 * deletion.
 */
test("a composition of Alo over the whole document starts at a caret in one empty paragraph and leaves one paragraph Alo, each composed character typed", async () => {
  await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
    const updates = ["A", "Al", "Alo"];
    const { reads } = await composeOver(
      view,
      (doc) => new AllSelection(doc),
      updates,
      { first: atTheCaret, next: atTheCaret },
      "Alo",
      (doc) => {
        expect(blocks(doc), "the blocks the composition starts on").toEqual([["paragraph", ""]]);
        const { empty, head } = view.state.selection;
        expect([empty, head], "the caret the composition starts at").toEqual([true, 1]);
      }
    );
    expect(
      reads.map((read) => read.selection),
      "the selection after each update's read"
    ).toEqual(updates.map((update) => [1 + update.length, 1 + update.length]));
    const expected = charactersOf([["Alo", true]], [typedMark(view)]);
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Alo"]]);
    expect(markedCharacters(view.state.doc)).toEqual(expected);
    expect(markedCharacters(sharedDocument(ydoc, view)), "the shared document").toEqual(expected);
  });
});

/** `pha` inside `Alpha`: a selection inside one text block, which ProseMirror keeps when a
 *  composition starts over it, and from whose `compositionstart` the authorship tracker follows
 *  that composition. */
function overPha(doc: Node): Selection {
  return TextSelection.create(doc, before(doc, "pha"), before(doc, "pha") + "pha".length);
}

/** The page's edit of a composition's text `text` over `pha` inside the paragraph `Alpha`, as the
 *  browser leaves the page: the paragraph holds `Al` and then `text`, in one text node. Answers
 *  the place after `text`. */
function inPlaceOfPha(view: EditorView, text: string): PagePlace {
  return oneBlockHolding(view, `Al${text}`, `Al${text}`.length);
}

/**
 * A restart before the first DOM read leaves `pha` selected inside `Alpha`. The tracker must
 * stop following that selection: the read of `pa` offers only `p` over `ph` to `handleTextInput`,
 * leaving the old `a` unmarked. The next read offers `paZ`, since the page still holds the first
 * read's text without its authorship mark. Both reads use the typing path alone after the restart.
 * Each row fails without its corresponding restart stop in `src/authored-tracker.ts`.
 */
for (const [how, restart] of [
  [
    "compositionstart restarts while ProseMirror still composes",
    (view: EditorView) => {
      expect(view.composing, "ProseMirror composes at the restart").toBe(true);
      composeOnThePage(view, "compositionstart");
    },
  ],
  [
    "compositionupdate arrives while ProseMirror is not composing",
    (view: EditorView) => {
      // End before the first read; the update then starts ProseMirror composing again.
      composeOnThePage(view, "compositionend");
      expect(view.composing, "ProseMirror composes before the update").toBe(false);
    },
  ],
] as const) {
  test(`a composition of pa over pha inside Alpha whose ${how} marks each read through handleTextInput alone`, async () => {
    await withMarksEditor("Alpha", async ({ view, ydoc }) => {
      const { offered, reads } = await composeOver(
        view,
        overPha,
        ["pa", "paZ"],
        { first: inPlaceOfPha, next: atTheCaret },
        "paZ",
        (doc) => {
          restart(view);
          expect(view.state.doc, "the restart changes no document").toBe(doc);
          expect(view.state.selection.eq(overPha(doc)), "pha stays selected").toBe(true);
        }
      );
      const typed = [typedMark(view)];
      const expected = charactersOf(
        [
          ["Al", false],
          ["paZ", true],
        ],
        typed
      );
      expect(
        reads.map((read) => read.characters),
        "after each update's read"
      ).toEqual([
        charactersOf(
          [
            ["Al", false],
            ["p", true],
            ["a", false],
          ],
          typed
        ),
        expected,
      ]);
      expect(offered, "the texts ProseMirror offered handleTextInput").toEqual(["p", "paZ"]);
      expect(blocks(view.state.doc)).toEqual([["paragraph", "AlpaZ"]]);
      expect(markedCharacters(view.state.doc)).toEqual(expected);
      expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    });
  });
}

/** How the page edits the later update `pa\nMore` of a composition over `pha`, the update that
 *  holds the line break: the row's words for it, the page's edit given the text the update adds,
 *  and the text blocks the composition leaves and their characters, each marked as typed or not. */
const LATER_LINE_BREAKS: {
  how: string;
  next: (view: EditorView, added: string) => PagePlace;
  paragraphs: string[][];
  characters: [string, boolean][];
}[] = [
  {
    how: "splits the paragraph there ends with no character marked",
    next: (view, added) => splitAtTheCaret(view, added.slice(1)),
    paragraphs: [
      ["paragraph", "Alpa"],
      ["paragraph", "More"],
    ],
    characters: [["AlpaMore", false]],
  },
  {
    how: "keeps it in the paragraph's text keeps the typist's mark on the first read's text",
    next: atTheCaret,
    paragraphs: [["paragraph", "Alpa More"]],
    characters: [
      ["Al", false],
      ["pa More", true],
    ],
  },
];

/**
 * A composition whose text holds a line break is not the tracker's to mark: from the update whose
 * text first holds one, the tracker follows it no further, and every read of it is marked as
 * before, through `handleTextInput` alone. The tracker follows a composition only over a selection
 * that still stands once the composition starts, so these rows, and the next three, start over
 * `pha` inside `Alpha`, which ProseMirror keeps: a composition over the whole document starts at
 * a caret, once the editor deletes the document, and the tracker follows none there. Here the
 * first update, `pa`, which ProseMirror offers `handleTextInput` only as `p` over `ph`, leaves
 * both composed characters the typist's, as the tracker marks a composition it follows. The next
 * update, `pa\nMore`, reads `pa` off the page again, which ProseMirror drew without the mark.
 * Where the page splits the paragraph at the line break, that read replaces the paragraph with two
 * and puts `pa` back with no mark, so no character ends marked, as before. Where the page keeps
 * the line break in the paragraph's text, which ProseMirror reads as a space, that read is offered
 * to `handleTextInput` as `pa More`, all of which the typing path marks.
 * These later-line-break rows are controls, not holders of the line-break stop: the composition's
 * text matches no single block after a split, or no text read with its line break as a space, so
 * `composedRange` returns null even without that stop.
 */
for (const { how, next, paragraphs, characters } of LATER_LINE_BREAKS) {
  test(`a composition over pha inside Alpha whose later update holds a line break, which the page ${how}`, async () => {
    await withMarksEditor("Alpha", async ({ view, ydoc }) => {
      const { reads } = await composeOver(
        view,
        overPha,
        ["pa", "pa\nMore"],
        { first: inPlaceOfPha, next },
        "pa\nMore"
      );
      const typed = [typedMark(view)];
      expect(reads[0].characters, "after the first update").toEqual(
        charactersOf(
          [
            ["Al", false],
            ["pa", true],
          ],
          typed
        )
      );
      const expected = charactersOf(characters, typed);
      expect(blocks(view.state.doc)).toEqual(paragraphs);
      expect(markedCharacters(view.state.doc)).toEqual(expected);
      expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    });
  });
}

/** A composition over `pha` whose first update holds a line break: how the page edits it, the
 *  updates the input method sets and their page edits (`composeOver`), the text it ends with, the
 *  characters after the first update's read, each marked as typed or not, and the text blocks it
 *  leaves. */
const FIRST_LINE_BREAKS: {
  how: string;
  updates: string[];
  edits: {
    first: (view: EditorView, text: string) => PagePlace;
    next: (view: EditorView, text: string) => PagePlace;
  };
  ended: string;
  firstRead: [string, boolean][];
  paragraphs: string[][];
}[] = [
  {
    how: "keeps it in the block's text, before an update of one line",
    updates: ["p\na", "pa"],
    edits: { first: inPlaceOfPha, next: (view) => inPlaceOfPha(view, "pa") },
    ended: "pa",
    firstRead: [
      ["Alp", false],
      [" ", true],
      ["a", false],
    ],
    paragraphs: [["paragraph", "Alpa"]],
  },
  {
    how: "splits the block there",
    updates: ["pa\nMore"],
    edits: {
      first: (view) => splitAt(view, view.dom.children[0], inPlaceOfPha(view, "pa"), "More"),
      next: atTheCaret,
    },
    ended: "pa\nMore",
    firstRead: [["AlpaMore", false]],
    paragraphs: [
      ["paragraph", "Alpa"],
      ["paragraph", "More"],
    ],
  },
];

/**
 * Where the first update already holds the line break, no character ends marked, as before. Where
 * the page keeps the line break in the block's text, which ProseMirror reads as a space, the read
 * of `p\na` is offered to `handleTextInput` as a space over `h`, which the typing path marks; the
 * next update, `pa`, holds one line again, and its read deletes that space, a deletion offered to
 * no `handleTextInput`, so `pa` ends with no mark, where a tracker that followed the composition
 * past its line break would mark `pa` at the composition's start. Where the page splits the block
 * at the line break, the read of `pa\nMore` replaces the paragraph with two, which reaches no
 * `handleTextInput`.
 * Only the first row holds the line-break stop: its next update is one line and can match the
 * block's text again. The split-block row is a control, since no single block holds `pa\nMore`.
 */
for (const { how, updates, edits, ended, firstRead, paragraphs } of FIRST_LINE_BREAKS) {
  test(`a composition over pha inside Alpha whose first update holds a line break, which the page ${how}, marks no character`, async () => {
    await withMarksEditor("Alpha", async ({ view, ydoc }) => {
      const { reads } = await composeOver(view, overPha, updates, edits, ended);
      expect(reads[0].characters, "after the first update").toEqual(
        charactersOf(firstRead, [typedMark(view)])
      );
      expect(blocks(view.state.doc)).toEqual(paragraphs);
      const expected = charactersOf(
        paragraphs.map(([, words]): [string, boolean] => [words, false]),
        []
      );
      expect(markedCharacters(view.state.doc)).toEqual(expected);
      expect(markedCharacters(sharedDocument(ydoc, view))).toEqual(expected);
    });
  });
}

/**
 * A composition that a write of the page meets before its first read, a change of the document
 * that is no read of the composition, is marked as before, through `handleTextInput` alone: here
 * `Kilo ` goes in before `Alpha`, and the read of `pa` over `pha`, which ProseMirror offers
 * `handleTextInput` as `p` over `ph`, leaves `p` the typist's and the old `a` no one's, where a
 * tracker that followed the composition past the write would mark `pa`.
 */
test("a composition of pa over pha inside Alpha that a write of the page meets before its first read marks only what handleTextInput reads, as before", async () => {
  await withMarksEditor("Alpha", async ({ view, ydoc }) => {
    await composeOver(
      view,
      overPha,
      ["pa"],
      {
        first: (view) => oneBlockHolding(view, "Kilo Alpa", "Kilo Alpa".length),
        next: atTheCaret,
      },
      "pa",
      () => view.dispatch(view.state.tr.insertText("Kilo ", 1))
    );
    expect(blocks(view.state.doc)).toEqual([["paragraph", "Kilo Alpa"]]);
    const expected = charactersOf(
      [
        ["Kilo Al", false],
        ["p", true],
        ["a", false],
      ],
      [typedMark(view)]
    );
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
    const typed = [typedMark(view)];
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

/** The person `withMarksEditor` signs in as, as an authorship mark names the one who types. */
const TYPIST = "human:alice";

/** A run of text: the text, the names of its marks other than authorship's, and the person its
 *  authorship mark names, or null where none covers it. */
type AuthoredRun = readonly [string, readonly string[], string | null];

/** Each text block of `doc`, in order, as its runs (`AuthoredRun`), a run joined to the one
 *  before it where both read the same. */
function authoredRuns(doc: Node): readonly (readonly AuthoredRun[])[] {
  const read: AuthoredRun[][] = [];
  doc.descendants((block) => {
    if (!block.isTextblock) return true;
    const runs: [string, string[], string | null][] = [];
    block.forEach((child) => {
      const names = child.marks
        .map((mark) => mark.type.name)
        .filter((name) => name !== "proofAuthored");
      const authored = child.marks.find((mark) => mark.type.name === "proofAuthored");
      const by = authored === undefined ? null : String(authored.attrs.by);
      const text = child.isText ? (child.text ?? "") : "\uFFFC";
      const last = runs.at(-1);
      if (last !== undefined && last[1].join() === names.join() && last[2] === by) last[0] += text;
      else runs.push([text, names, by]);
    });
    read.push(runs);
    return false;
  });
  return read;
}

/**
 * Sends a `beforeinput` of `insertText` carrying `data` to the editable, as the browser does
 * before it inserts a text: to every `handleDOMEvents.beforeinput`, through ProseMirror's own
 * listener. Where none prevents it, makes the browser's edit of the page with `edit`, given `data`,
 * and has ProseMirror's DOM observer read it back (`readAnUpdate`). Answers the event.
 */
function insertOnThePage(
  view: EditorView,
  data: string,
  edit: (view: EditorView, text: string) => PagePlace
): InputEvent {
  const event = new window.InputEvent("beforeinput", {
    bubbles: true,
    cancelable: true,
    data,
    inputType: "insertText",
  });
  view.dom.dispatchEvent(event);
  if (!event.defaultPrevented) readAnUpdate(view, () => edit(view, data));
  return event;
}

/** The page's edit of a text the browser inserts over the editor's selection: delete the range,
 *  insert the text and join the two top-level paragraphs it touches, preserving the marks outside
 *  the range. Answers the place after `text`. */
function overTheSelection(view: EditorView, text: string): PagePlace {
  const { $from, $to } = view.state.selection;
  const start = view.domAtPos($from.pos);
  const end = view.domAtPos($to.pos);
  const blocks = Array.from(view.dom.children);
  const first = blocks[$from.index(0)];
  const last = blocks[$to.index(0)];
  const page = view.dom.ownerDocument;
  const range = page.createRange();
  range.setStart(start.node, start.offset);
  range.setEnd(end.node, end.offset);
  range.deleteContents();
  // A range across blocks collapses at their common parent; the browser inserts where it began.
  range.setStart(start.node, start.offset);
  range.collapse(true);
  const node = page.createTextNode(text);
  range.insertNode(node);
  if (first !== last) while (last.firstChild) first.appendChild(last.firstChild);
  for (const block of blocks.slice($from.index(0) + 1, $to.index(0) + 1)) block.remove();
  return [node, text.length];
}

/**
 * A text of one line inserted over a selection that runs across text blocks, or over the whole
 * document, goes in as ProseMirror's keypress handler puts a typed key there
 * (`src/whole-text-input.ts`): the input rules read it as the same keys typed one by one leave it,
 * every character it leaves carries the typist's authorship mark, in the editor and in the shared
 * document, the text outside the selection takes none, and the caret stands after it. Left to the
 * browser, ProseMirror reads the edit back as one replace across blocks, which it offers no
 * `handleTextInput`, so no character takes the mark and no rule runs: every row fails there. Over
 * `Al|pha`..`Bra|vo`, `**Zed**` stays as it came, as the same keys typed leave it, since the strong
 * rule takes no `**` after a word character. Over the whole document, `Zed` ends bold, as the keys
 * typed one by one leave it. Each case's `left` holds what each of those texts leaves, its runs
 * (`AuthoredRun`) and the caret after it, and `shared` holds the same for a text that shares
 * letters with the selected text: `phZ` the `ph` of `pha`, and `Alo` the `Al` of `Alpha` and the
 * `o` of `Bravo`. `edit` is the page's edit of an inserted text. A text Firefox delivers as a
 * composition (`insertAsAComposition`) goes in at the caret: the selection goes when the
 * composition starts, deleted by ProseMirror across paragraphs and by the editor over the whole
 * document (`src/whole-text-input.ts`).
 */
const INSERTED_SELECTIONS = [
  {
    name: "over a selection from Al|pha into Bra|vo",
    select: (doc: Node): Selection =>
      TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
    edit: overTheSelection,
    left: [
      {
        words: "Zed",
        caret: 6,
        runs: [
          ["Al", [], null],
          ["Zed", [], TYPIST],
          ["vo", [], null],
        ],
      },
      {
        words: "**Zed**",
        caret: 10,
        runs: [
          ["Al", [], null],
          ["**Zed**", [], TYPIST],
          ["vo", [], null],
        ],
      },
    ],
    shared: {
      words: "phZ",
      caret: 6,
      runs: [
        ["Al", [], null],
        ["phZ", [], TYPIST],
        ["vo", [], null],
      ],
    },
  },
  {
    name: "over the whole document",
    select: (doc: Node): Selection => new AllSelection(doc),
    edit: overEveryBlock,
    left: [
      { words: "Zed", caret: 4, runs: [["Zed", [], TYPIST]] },
      { words: "**Zed**", caret: 4, runs: [["Zed", ["strong"], TYPIST]] },
    ],
    shared: { words: "Alo", caret: 4, runs: [["Alo", [], TYPIST]] },
  },
] as const;

for (const selection of INSERTED_SELECTIONS) {
  for (const { words, caret, runs } of selection.left) {
    test(`${JSON.stringify(words)} inserted ${selection.name} replaces it as the same keys typed one by one do, each inserted character typed`, async () => {
      let keys: [string, string[]][][] = [];
      await withMarksEditor("Alpha\n\nBravo", ({ view }) => {
        view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
        for (const key of words) typeText(view, key);
        keys = markedRuns(view.state.doc);
      });
      await withMarksEditor("Alpha\n\nBravo", ({ view, ydoc }) => {
        view.focus();
        view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
        insertOnThePage(view, words, selection.edit);
        expect(authoredRuns(view.state.doc)).toEqual([runs]);
        expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual([runs]);
        expect(markedRuns(view.state.doc), "the words and marks the keys leave").toEqual(keys);
        const { empty, head } = view.state.selection;
        expect([empty, head], "the caret after the inserted text").toEqual([true, caret]);
      });
    });
  }
}

/**
 * One Undo takes back a text inserted over the whole document, which the editor puts in after it
 * deletes the document in a transaction of its own: both go back as one step, under local Undo
 * (prosemirror-history) and under shared Undo (y-prosemirror's undo manager), as the first key
 * typed over the whole document goes back.
 */
for (const undo of ["local", "shared"] as const) {
  test(`one Undo after Zed inserted over the whole document gives the document back, with ${undo} Undo`, async () => {
    await withMarksEditor(
      "Alpha\n\nBravo",
      ({ press, view, ydoc }) => {
        const seed = authoredRuns(view.state.doc);
        view.focus();
        view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
        insertOnThePage(view, "Zed", overEveryBlock);
        expect(authoredRuns(view.state.doc), "after the insert").toEqual([[["Zed", [], TYPIST]]]);
        press("Mod-z");
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha"],
          ["paragraph", "Bravo"],
        ]);
        expect(authoredRuns(view.state.doc)).toEqual(seed);
        expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual(seed);
      },
      { undo }
    );
  });
}

/**
 * Keys typed one by one over the whole document leave what they left before: ProseMirror's
 * keypress handler takes each key and prevents the browser's edit, so no `beforeinput` reaches the
 * editor's handler, and the first key, which replaces the whole document, takes no authorship mark
 * while the keys after it do.
 */
test("keys typed one by one over the whole document leave the first character no one's and the rest the typist's, as before", async () => {
  await withMarksEditor("Alpha\n\nBravo", ({ view }) => {
    view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
    for (const key of "Zed") typeText(view, key);
    expect(authoredRuns(view.state.doc)).toEqual([
      [
        ["Z", [], null],
        ["ed", [], TYPIST],
      ],
    ]);
  });
});

/**
 * A text of one line inserted at a caret, or over a selection inside one text block, is the
 * browser's to put in, as before: the editor prevents no edit, and ProseMirror reads the page's
 * edit back as a change of one text node, which it offers `handleTextInput`, so the authorship
 * tracker marks it.
 */
for (const [name, select, runs] of [
  [
    "at a caret",
    (doc: Node): Selection => TextSelection.create(doc, before(doc, "Bravo")),
    [
      ["Alpha ", [], null],
      ["Zed", [], TYPIST],
      ["Bravo", [], null],
    ],
  ],
  [
    "over pha inside Alpha",
    (doc: Node): Selection =>
      TextSelection.create(doc, before(doc, "pha"), before(doc, "pha") + "pha".length),
    [
      ["Al", [], null],
      ["Zed", [], TYPIST],
      [" Bravo", [], null],
    ],
  ],
] as const) {
  test(`Zed inserted ${name} is the browser's to put in, as before`, async () => {
    await withMarksEditor("Alpha Bravo", ({ view }) => {
      view.focus();
      view.dispatch(view.state.tr.setSelection(select(view.state.doc)));
      const event = insertOnThePage(view, "Zed", overTheSelection);
      expect(event.defaultPrevented, "the browser's edit was prevented").toBe(false);
      expect(authoredRuns(view.state.doc)).toEqual([runs]);
    });
  });
}

/** The page's edit of an update that leaves the first top-level block holding `text` alone, in
 *  one text node, and every block after it gone, as Chromium leaves the page once a composition
 *  whose text held a line break, which split the block, holds none again. A block that holds no
 *  text, as the one empty paragraph a composition over the whole document starts in, takes a text
 *  node of its own. Answers the place after the first `upTo` characters of `text`. */
function oneBlockHolding(view: EditorView, text: string, upTo: number): PagePlace {
  const [first, ...rest] = Array.from(view.dom.children);
  if (first === undefined) throw new Error("the page holds no block");
  let node = first.firstChild;
  while (node !== null && node.nodeType !== node.TEXT_NODE) node = node.firstChild;
  if (node === null) {
    node = first.insertBefore(view.dom.ownerDocument.createTextNode(""), first.firstChild);
  }
  (node as Text).data = text;
  for (let part: globalThis.Node = node; part !== first; part = part.parentNode as globalThis.Node)
    while (part.nextSibling) part.nextSibling.remove();
  for (const block of rest) block.remove();
  return [node, upTo];
}

/**
 * Starts a composition at the caret before `Bravo` in the paragraph `Alpha Bravo`, as the browser
 * starts it (`composeOnThePage`), then takes each of `steps` in order, each given the view, and
 * ends the composition with `x **Zed**` as its text. Answers `markedRuns` of the document after
 * each step, and after the input rules' run at the end, which the `compositionend` handler sets in
 * a `setTimeout`.
 */
async function composeXZed(
  view: EditorView,
  steps: readonly ((view: EditorView) => void)[]
): Promise<[string, string[]][][][]> {
  view.focus();
  placeCaret(view, before(view.state.doc, "Bravo"));
  composeOnThePage(view, "compositionstart");
  const reads = steps.map((step) => {
    step(view);
    return markedRuns(view.state.doc);
  });
  composeOnThePage(view, "compositionend", "x **Zed**");
  await endOfTask();
  return [...reads, markedRuns(view.state.doc)];
}

/** An update of a composition carrying `data`, and the page's edit of it, read back. */
function update(data: string, edit: (view: EditorView) => PagePlace): (view: EditorView) => void {
  return (view) => {
    composeOnThePage(view, "compositionupdate", data);
    readAnUpdate(view, () => edit(view));
  };
}

/** What `markedRuns` reads of `Alpha x **Zed**Bravo` before and after the strong rule's run. */
const LITERAL_X_ZED: [string, string[]][][] = [[["Alpha x **Zed**Bravo", []]]];
const BOLD_X_ZED: [string, string[]][][] = [
  [
    ["Alpha x ", []],
    ["Zed", ["strong"]],
    ["Bravo", []],
  ],
];

/**
 * The end of a composition whose text is one line runs the input rules at the caret with no
 * coverage limit, as the unpatched plugin does, where the composition was not one line from its
 * start (the patch of `@milkdown/prose`, `docs/upstream.md`): where an update of it held a line
 * break, where a `compositionstart` came while ProseMirror still composed, as when Chromium starts
 * a composition again, and where an update came while ProseMirror was not composing, as when a
 * write ended its composition and it starts again. The strong rule then takes `**Zed**` at the end
 * of `x **Zed**`, whose whole text its match does not cover. Each row reads the marks after each
 * update and after the end, and fails where the end of such a composition limits its rules to a
 * match covering all of its text.
 */
test("a composition of x\\n**Zed** changed to x **Zed** ends with Zed bold, as the unpatched plugin leaves it", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const reads = await composeXZed(view, [
      // Chromium splits the paragraph at the composition's line break.
      update("x\n**Zed**", (view) =>
        splitAt(view, view.dom.children[0], atTheCaret(view, "x"), "**Zed**")
      ),
      update("x **Zed**", (view) => oneBlockHolding(view, "Alpha x **Zed**Bravo", 15)),
    ]);
    expect(reads).toEqual([[[["Alpha x", []]], [["**Zed**Bravo", []]]], LITERAL_X_ZED, BOLD_X_ZED]);
  });
});

test("a composition of x **Zed** that Chromium starts again ends with Zed bold, as the unpatched plugin leaves it", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const reads = await composeXZed(view, [
      update("x **Zed**", (view) => atTheCaret(view, "x **Zed**")),
      (view) => {
        expect(view.composing, "ProseMirror composes at the second compositionstart").toBe(true);
        composeOnThePage(view, "compositionstart");
        composeOnThePage(view, "compositionupdate", "x **Zed**");
      },
    ]);
    expect(reads).toEqual([LITERAL_X_ZED, LITERAL_X_ZED, BOLD_X_ZED]);
  });
});

test("a composition of x **Zed** that starts again after a write ended it ends with Zed bold, as the unpatched plugin leaves it", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const reads = await composeXZed(view, [
      update("x **Ze", (view) => atTheCaret(view, "x **Ze")),
      (view) => {
        // A transaction that brings stored marks ends ProseMirror's composition
        // (prosemirror-view's `updateStateInner`), as a write of the page can.
        view.dispatch(view.state.tr.setStoredMarks([]));
        expect(view.composing, "ProseMirror no longer composes after the write").toBe(false);
      },
      update("x **Zed**", (view) => atTheCaret(view, "d**")),
    ]);
    expect(reads).toEqual([
      [[["Alpha x **ZeBravo", []]]],
      [[["Alpha x **ZeBravo", []]]],
      LITERAL_X_ZED,
      BOLD_X_ZED,
    ]);
  });
});

/**
 * A composition that is one line from its start, which ProseMirror composes throughout, keeps the
 * coverage limit at its end, whether the input method sets its text once or one character more at
 * each update: `x **Zed**`, which the strong rule's match `**Zed**` does not cover, stays as it
 * came, and `**Zed**` makes `Zed` bold.
 */
for (const [words, ends] of [
  ["x **Zed**", LITERAL_X_ZED],
  [
    "**Zed**",
    [
      [
        ["Alpha ", []],
        ["Zed", ["strong"]],
        ["Bravo", []],
      ],
    ],
  ],
] satisfies [string, [string, string[]][][]][]) {
  for (const [how, updates] of [
    ["in one update", [words]],
    ["one character more at each update", [...words].map((_, end) => words.slice(0, end + 1))],
  ] as const) {
    test(`a composition of ${JSON.stringify(words)} set ${how} keeps the coverage limit at its end`, async () => {
      await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
        await composeOver(
          view,
          (doc) => TextSelection.create(doc, before(doc, "Bravo")),
          updates,
          { first: atTheCaret, next: atTheCaret },
          words
        );
        expect(markedRuns(view.state.doc)).toEqual(ends);
      });
    });
  }
}

/**
 * A composition's text can share letters with the selection it replaces, and ProseMirror's diff
 * can read those letters as old text: `pa` set once over `pha` inside `Alpha` is re-anchored at
 * the selection's start, so it reads as `p` over `ph` and keeps the old `a`. Each surviving
 * composed character is still the typist's. These rows read the browser's edits through
 * ProseMirror's DOM observer, and the `pa` row set in one update fails where the tracker marks
 * only the read's new range. `pa` set one character more at each update reads as `p` over `pha`,
 * then `a` at the caret. A composition across two paragraphs, or over the whole document, goes on
 * at a caret once its selection is deleted at its start, by ProseMirror across paragraphs and by
 * the editor over the whole document (`src/whole-text-input.ts`), so each read of `phZ` and `Alo`
 * reaches `handleTextInput`: the stepped `pa` row and the `phZ` and `Alo` rows set in one update
 * are controls. The `Alo` row set one character more at each update fails without the editor's
 * deletion.
 */
const SHARED_LETTER_COMPOSITIONS = [
  {
    name: "Alo over the whole document",
    words: "Alo",
    seed: "Alpha\n\nBravo",
    select: (doc: Node): Selection => new AllSelection(doc),
    left: "",
    right: "",
    paragraph: "Alo",
    runs: [["Alo", [], TYPIST]],
  },
  {
    name: "phZ over a selection from Al|pha into Bra|vo",
    words: "phZ",
    seed: "Alpha\n\nBravo",
    select: (doc: Node): Selection =>
      TextSelection.create(doc, before(doc, "pha"), before(doc, "vo")),
    left: "Al",
    right: "vo",
    paragraph: "AlphZvo",
    runs: [
      ["Al", [], null],
      ["phZ", [], TYPIST],
      ["vo", [], null],
    ],
  },
  {
    name: "pa over pha inside Alpha",
    words: "pa",
    seed: "Alpha",
    select: (doc: Node): Selection =>
      TextSelection.create(doc, before(doc, "pha"), before(doc, "pha") + 3),
    left: "Al",
    right: "",
    paragraph: "Alpa",
    runs: [
      ["Al", [], null],
      ["pa", [], TYPIST],
    ],
  },
] as const;

for (const selection of SHARED_LETTER_COMPOSITIONS) {
  for (const [how, updates] of [
    ["in one update", [selection.words]],
    [
      "one character more at each update",
      [...selection.words].map((_, end) => selection.words.slice(0, end + 1)),
    ],
  ] as const) {
    test(`${selection.name} composed ${how} leaves every composed character the typist's`, async () => {
      await withMarksEditor(selection.seed, async ({ view, ydoc }) => {
        view.focus();
        view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
        composeOnThePage(view, "compositionstart");
        for (const text of updates) {
          composeOnThePage(view, "compositionupdate", text);
          readAnUpdate(view, () =>
            oneBlockHolding(
              view,
              selection.left + text + selection.right,
              selection.left.length + text.length
            )
          );
        }
        composeOnThePage(view, "compositionend", selection.words);
        await endOfTask();
        expect(blocks(view.state.doc)).toEqual([["paragraph", selection.paragraph]]);
        expect(authoredRuns(view.state.doc)).toEqual([selection.runs]);
        expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual([
          selection.runs,
        ]);
      });
    });
  }
}

for (const selection of INSERTED_SELECTIONS) {
  const { words, caret, runs } = selection.shared;
  test(`${words} inserted ${selection.name} marks every inserted character even where it shares letters with the selected text`, async () => {
    await withMarksEditor("Alpha\n\nBravo", ({ view, ydoc }) => {
      view.focus();
      view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
      insertOnThePage(view, words, selection.edit);
      expect(authoredRuns(view.state.doc)).toEqual([runs]);
      expect(authoredRuns(sharedDocument(ydoc, view))).toEqual([runs]);
      expect([view.state.selection.from, view.state.selection.to]).toEqual([caret, caret]);
    });
  });
}

/** A typed key goes through the browser's keydown and keypress before its beforeinput. Inside
 *  one text block ProseMirror's keypress handler leaves the edit to the browser, and its real DOM
 *  read re-anchors the diff at the selected range. So `p` over `pha`, although it shares its first
 *  letter, is offered to `handleTextInput` as `p`, and the `a` typed after it at the caret is
 *  offered as `a`. happy-dom's KeyboardEvent drops `charCode` from its init, and that handler
 *  returns before its decision on an event without one, so each event carries `charCode` as its
 *  own property, as a browser's does. */
test("pa typed key by key over pha inside Alpha marks both characters through the real DOM read, as before", async () => {
  await withMarksEditor("Alpha", ({ view }) => {
    view.focus();
    view.dispatch(
      view.state.tr.setSelection(
        TextSelection.create(view.state.doc, before(view.state.doc, "pha"), 6)
      )
    );
    const offered = offeredTexts(view);
    for (const key of "pa") {
      for (const type of ["keydown", "keypress"] as const) {
        const event = new window.KeyboardEvent(type, {
          bubbles: true,
          cancelable: true,
          key,
          keyCode: type === "keypress" ? key.charCodeAt(0) : key.toUpperCase().charCodeAt(0),
        });
        Object.defineProperty(event, "charCode", {
          value: type === "keypress" ? key.charCodeAt(0) : 0,
        });
        view.dom.dispatchEvent(event);
        expect(event.defaultPrevented, `the browser receives ${type} ${key}`).toBe(false);
      }
      const event = insertOnThePage(
        view,
        key,
        key === "p" ? (view, text) => oneBlockHolding(view, `Al${text}`, 3) : atTheCaret
      );
      expect(event.defaultPrevented, "the browser makes the edit").toBe(false);
      view.dom.dispatchEvent(new window.KeyboardEvent("keyup", { bubbles: true, key }));
    }
    expect(offered).toEqual(["p", "a"]);
    expect(authoredRuns(view.state.doc)).toEqual([
      [
        ["Al", [], null],
        ["pa", [], TYPIST],
      ],
    ]);
  });
});

/** The browser replaces `pha` with the one inserted text `pa`; ProseMirror's diff reads `p` over
 *  `ph` and keeps the old `a`. Both characters still belong to this input. The beforeinput stays
 *  unprevented, and the row fails where only `handleTextInput`'s smaller range is marked. */
test("pa inserted over pha inside Alpha marks both characters while the browser makes the edit", async () => {
  await withMarksEditor("Alpha", ({ view, ydoc }) => {
    view.focus();
    view.dispatch(
      view.state.tr.setSelection(
        TextSelection.create(view.state.doc, before(view.state.doc, "pha"), 6)
      )
    );
    const offered = offeredTexts(view);
    const event = insertOnThePage(view, "pa", (view, text) =>
      oneBlockHolding(view, `Al${text}`, 2 + text.length)
    );
    expect(event.defaultPrevented, "the browser makes the edit").toBe(false);
    expect(offered, "ProseMirror offers only the diff's new text").toEqual(["p"]);
    const expected: AuthoredRun[][] = [
      [
        ["Al", [], null],
        ["pa", [], TYPIST],
      ],
    ];
    expect(authoredRuns(view.state.doc)).toEqual(expected);
    expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
    expect([view.state.selection.from, view.state.selection.to]).toEqual([5, 5]);
  });
});

/**
 * Firefox can deliver `keyboard.insertText` as a composition: start carrying the selected text,
 * update carrying the new text, beforeinput of insertCompositionText, compositionend, then input.
 * The end comes before the DOM observer reads the edit, so ProseMirror carries its pending
 * composition ID into that read. The one-line insertText takeover must not run on this path.
 * `earlier` are steps taken after the start and before that last update, each given the view,
 * such as an update ProseMirror reads while it composes (`update`).
 */
async function insertAsAComposition(
  view: EditorView,
  words: string,
  edit: (view: EditorView, text: string) => PagePlace,
  earlier: readonly ((view: EditorView) => void)[] = []
): Promise<void> {
  const { from, to } = view.state.selection;
  const selected = view.state.doc.textBetween(from, to, "\n");
  composeOnThePage(view, "compositionstart", selected);
  for (const step of earlier) step(view);
  composeOnThePage(view, "compositionupdate", words);
  const event = new window.InputEvent("beforeinput", {
    bubbles: true,
    cancelable: true,
    data: words,
    inputType: "insertCompositionText",
    isComposing: true,
  });
  view.dom.dispatchEvent(event);
  expect(event.defaultPrevented, "the browser makes its composition edit").toBe(false);
  readAnUpdate(view, () => {
    const place = edit(view, words);
    composeOnThePage(view, "compositionend", words);
    view.dom.dispatchEvent(
      new window.InputEvent("input", {
        bubbles: true,
        data: words,
        inputType: "insertCompositionText",
      })
    );
    return place;
  });
  await endOfTask();
}

for (const selection of INSERTED_SELECTIONS) {
  for (const { words, caret, runs } of [...selection.left, selection.shared]) {
    test(`${words} inserted as Firefox's composition ${selection.name} marks every inserted character`, async () => {
      await withMarksEditor("Alpha\n\nBravo", async ({ view, ydoc }) => {
        view.focus();
        view.dispatch(view.state.tr.setSelection(selection.select(view.state.doc)));
        await insertAsAComposition(view, words, atTheCaret);
        expect(authoredRuns(view.state.doc)).toEqual([runs]);
        expect(authoredRuns(sharedDocument(ydoc, view))).toEqual([runs]);
        expect([view.state.selection.from, view.state.selection.to]).toEqual([caret, caret]);
      });
    });
  }
}

test("pa inserted as Firefox's composition over pha inside Alpha marks both characters", async () => {
  await withMarksEditor("Alpha", async ({ view, ydoc }) => {
    view.focus();
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 3, 6)));
    await insertAsAComposition(view, "pa", (view, text) =>
      oneBlockHolding(view, `Al${text}`, 2 + text.length)
    );
    const expected: AuthoredRun[][] = [
      [
        ["Al", [], null],
        ["pa", [], TYPIST],
      ],
    ];
    expect(authoredRuns(view.state.doc)).toEqual(expected);
    expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
  });
});

for (const words of ["Zed", "**Zed**"]) {
  test(`${words} inserted over a cross-block selection keeps the authorship and styles outside it`, async () => {
    await withMarksEditor("Alpha\n\nBravo", ({ view, ydoc }) => {
      const { doc, schema } = view.state;
      const start = before(doc, "pha");
      const end = before(doc, "vo");
      const tr = view.state.tr
        .addMark(1, start, schema.marks.proofAuthored.create({ by: "human:bob" }))
        .addMark(1, start, schema.marks.emphasis.create())
        .addMark(end, end + 2, schema.marks.proofAuthored.create({ by: "human:carol" }))
        .addMark(end, end + 2, schema.marks.strong.create());
      view.focus();
      view.dispatch(tr.setSelection(TextSelection.create(tr.doc, start, end)));
      insertOnThePage(view, words, overTheSelection);
      const expected: AuthoredRun[][] = [
        [
          ["Al", ["emphasis"], "human:bob"],
          [words, [], TYPIST],
          ["vo", ["strong"], "human:carol"],
        ],
      ];
      expect(authoredRuns(view.state.doc)).toEqual(expected);
      expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
      expect(view.state.selection.head).toBe(start + words.length);
    });
  });
}

/** An input of one line over a selection inside the paragraph that holds `before`, `selected`,
 *  then `Bravo`, which the Markdown `seed` reads as, all of it literal text. `kept` names the text
 *  the input shares with `selected` that the DOM diff keeps, `offered` is the text the diff offers
 *  `handleTextInput`, and `where` is what a row's name says of the selection besides its text.
 *  `bold` is true where the strong rule's match covers all of `words`, which then leave `Zed` bold,
 *  as the same text typed at a caret does, and false where no rule's match covers all of them,
 *  which then stay literal. */
interface KeptTextInput {
  before: string;
  bold: boolean;
  kept: string;
  offered: string;
  seed: string;
  selected: string;
  where: string;
  words: string;
}

/**
 * A DOM diff can keep a prefix or a suffix the input shares with the selected text and offer only
 * the middle to the input rules. The rules still read the whole input: they run at its end, with
 * the kept suffix inside the text they match, and apply only where their match covers all of it.
 * The browser remains responsible for the edit. For each text the diff keeps, none, the prefix,
 * the suffix or both, one input stays literal and one leaves `Zed` bold. The rows of `x **Zed**`
 * over `x Old` and of `x **Zed**y` over `x Oldy` fail where the read applies the strong rule to
 * the middle it offers. The rows of `**x` over `Oldx` after `**Zed` fail where the read applies
 * the strong rule's match `**Zed**`, which ends where the offered `**` ends, and the insert rows of
 * `**Zed**` over `Foo**` and over `**Old**` fail where the read applies no rule, since the offered
 * `**Zed` and `Ze` end no match.
 */
const KEPT_TEXT_INPUTS: KeptTextInput[] = [
  {
    kept: "no text",
    seed: "Alpha OldBravo",
    before: "Alpha ",
    selected: "Old",
    where: "",
    words: "x **Zed**",
    offered: "x **Zed**",
    bold: false,
  },
  {
    kept: "no text",
    seed: "Alpha OldBravo",
    before: "Alpha ",
    selected: "Old",
    where: "",
    words: "**Zed**",
    offered: "**Zed**",
    bold: true,
  },
  {
    kept: "the shared prefix",
    seed: "Alpha x OldBravo",
    before: "Alpha ",
    selected: "x Old",
    where: "",
    words: "x **Zed**",
    offered: "**Zed**",
    bold: false,
  },
  {
    kept: "the shared prefix",
    seed: "Alpha **OldBravo",
    before: "Alpha ",
    selected: "**Old",
    where: "",
    words: "**Zed**",
    offered: "Zed**",
    bold: true,
  },
  {
    kept: "the shared suffix",
    seed: "Alpha **ZedOldxBravo",
    before: "Alpha **Zed",
    selected: "Oldx",
    where: " after **Zed",
    words: "**x",
    offered: "**",
    bold: false,
  },
  {
    kept: "the shared suffix",
    seed: "Alpha Foo**Bravo",
    before: "Alpha ",
    selected: "Foo**",
    where: "",
    words: "**Zed**",
    offered: "**Zed",
    bold: true,
  },
  {
    kept: "the shared prefix and suffix",
    seed: "Alpha x OldyBravo",
    before: "Alpha ",
    selected: "x Oldy",
    where: "",
    words: "x **Zed**y",
    offered: "**Zed**",
    bold: false,
  },
  {
    kept: "the shared prefix and suffix",
    seed: "Alpha \\*\\*Old\\*\\*Bravo",
    before: "Alpha ",
    selected: "**Old**",
    where: "",
    words: "**Zed**",
    offered: "Ze",
    bold: true,
  },
];

/** Reads the seed of `input` as its paragraph in literal text, selects `input.selected` and
 *  answers where the selection starts. */
function selectKeptText(view: EditorView, input: KeptTextInput): number {
  const seed = `${input.before}${input.selected}Bravo`;
  expect(markedRuns(view.state.doc), "the seed's literal text").toEqual([[[seed, []]]]);
  view.focus();
  const from = before(view.state.doc, input.selected);
  view.dispatch(
    view.state.tr.setSelection(
      TextSelection.create(view.state.doc, from, from + input.selected.length)
    )
  );
  return from;
}

/** The page's edit of `text` the browser puts in place of the selected text of `input`, with the
 *  caret after `text`. */
function inPlaceOfTheSelection(view: EditorView, input: KeptTextInput, text: string): PagePlace {
  return oneBlockHolding(view, `${input.before}${text}Bravo`, input.before.length + text.length);
}

/** Holds what `input`, put in over the selection that starts at `from`, leaves: its words as
 *  typed, or `Zed` bold, each character the typist's, in the editor and in the shared document,
 *  and the caret after them. */
function expectKeptTextLeft(
  view: EditorView,
  ydoc: Y.Doc,
  input: KeptTextInput,
  from: number
): void {
  const typed: AuthoredRun = input.bold ? ["Zed", ["strong"], TYPIST] : [input.words, [], TYPIST];
  const expected: AuthoredRun[][] = [[[input.before, [], null], typed, ["Bravo", [], null]]];
  expect(authoredRuns(view.state.doc)).toEqual(expected);
  expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual(expected);
  const { empty, head } = view.state.selection;
  expect([empty, head], "the caret after the input").toEqual([true, from + typed[0].length]);
}

/** The browser's `insertText` of each input over its selection, which ProseMirror's DOM observer
 *  reads back. */
for (const input of KEPT_TEXT_INPUTS) {
  const outcome = input.bold ? "makes Zed bold" : "stays literal";
  test(`${input.words} inserted over ${input.selected}${input.where} ${outcome} while the browser makes the edit`, async () => {
    await withMarksEditor(input.seed, ({ view, ydoc }) => {
      const from = selectKeptText(view, input);
      const offered = offeredTexts(view);
      const event = insertOnThePage(view, input.words, (view, text) =>
        inPlaceOfTheSelection(view, input, text)
      );
      expect(event.defaultPrevented, "the browser makes the edit").toBe(false);
      expect(offered, `the DOM diff keeps ${input.kept}`).toEqual([input.offered]);
      expectKeptTextLeft(view, ydoc, input, from);
    });
  });
}

/**
 * Firefox can deliver the same one-piece insert as a composition whose edit ProseMirror reads only
 * after `compositionend` (`insertAsAComposition`), when it no longer composes, and the diff again
 * keeps the same text and offers the same middle. The composition's full text still sets where the
 * rules run and their coverage, so the read leaves each input as the browser's `insertText` does,
 * and every character the typist's.
 */
for (const input of KEPT_TEXT_INPUTS) {
  const outcome = input.bold ? "makes Zed bold" : "stays literal";
  test(`${input.words} inserted as Firefox's composition over ${input.selected}${input.where} ${outcome} when ProseMirror reads it after compositionend`, async () => {
    await withMarksEditor(input.seed, async ({ view, ydoc }) => {
      const from = selectKeptText(view, input);
      const offered = offeredTexts(view);
      await insertAsAComposition(view, input.words, (view, text) =>
        inPlaceOfTheSelection(view, input, text)
      );
      expect(offered, `the DOM diff keeps ${input.kept}`).toEqual([input.offered]);
      expectKeptTextLeft(view, ydoc, input, from);
    });
  });
}

/**
 * `d**` over `x**` after a literal `**Ze` leaves `Zed` bold, as `d**` typed at a caret after `**Ze`
 * does (`d** put in whole after **Ze keeps Zed under the strong mark`), with no delimiter left,
 * `Ze` keeping its authorship and the inserted `d` the typist's. The DOM diff offers one
 * character, `d`, and keeps the suffix `**`, so the strong rule's match ends past the offered text:
 * that one character still goes into the document first and the rule runs at the end of the kept
 * suffix, where a lone character with no kept suffix goes straight to the rule's handler. The
 * insert row fails where the rules run at the end of the offered `d`, which ends no match.
 */
const D_AFTER_ZE: KeptTextInput = {
  kept: "the shared suffix",
  seed: "Alpha \\*\\*Zex\\*\\*Bravo",
  before: "Alpha **Ze",
  selected: "x**",
  where: " after **Ze",
  words: "d**",
  offered: "d",
  bold: true,
};

/** Holds what `D_AFTER_ZE` leaves: `Zed` bold with no delimiter left, `Ze` no one's and `d` the
 *  typist's, in the editor and in the shared document, and the caret right after `Zed`. */
function expectZedAfterZe(view: EditorView, ydoc: Y.Doc): void {
  const expected: AuthoredRun[][] = [
    [
      ["Alpha ", [], null],
      ["Ze", ["strong"], null],
      ["d", ["strong"], TYPIST],
      ["Bravo", [], null],
    ],
  ];
  expect(authoredRuns(view.state.doc)).toEqual(expected);
  expect(authoredRuns(sharedDocument(ydoc, view)), "the shared document").toEqual(expected);
  const { empty, head } = view.state.selection;
  const caret = before(view.state.doc, "Bravo");
  expect([empty, head], "the caret right after Zed").toEqual([true, caret]);
}

test("d** inserted over x** after **Ze makes Zed bold while the browser makes the edit", async () => {
  await withMarksEditor(D_AFTER_ZE.seed, ({ view, ydoc }) => {
    selectKeptText(view, D_AFTER_ZE);
    const offered = offeredTexts(view);
    const event = insertOnThePage(view, D_AFTER_ZE.words, (view, text) =>
      inPlaceOfTheSelection(view, D_AFTER_ZE, text)
    );
    expect(event.defaultPrevented, "the browser makes the edit").toBe(false);
    expect(offered, `the DOM diff keeps ${D_AFTER_ZE.kept}`).toEqual([D_AFTER_ZE.offered]);
    expectZedAfterZe(view, ydoc);
  });
});

test("d** inserted as Firefox's composition over x** after **Ze makes Zed bold when ProseMirror reads it after compositionend", async () => {
  await withMarksEditor(D_AFTER_ZE.seed, async ({ view, ydoc }) => {
    selectKeptText(view, D_AFTER_ZE);
    const offered = offeredTexts(view);
    await insertAsAComposition(view, D_AFTER_ZE.words, (view, text) =>
      inPlaceOfTheSelection(view, D_AFTER_ZE, text)
    );
    expect(offered, `the DOM diff keeps ${D_AFTER_ZE.kept}`).toEqual([D_AFTER_ZE.offered]);
    expectZedAfterZe(view, ydoc);
  });
});

/**
 * A composition can reach that late read after an earlier update ProseMirror read while it
 * composed, which leaves the caret at the end of the text composed so far: here `x **Zed*` over
 * `x Old`, then `x **Zed**` read only after `compositionend`, which offers just the last `*`.
 * The composition's full text still sets the coverage. In an editor that marks authorship, the
 * document marks the text read so far while the page, as ProseMirror leaves it during the
 * composition, does not, so a later read's diff starts at the composition's first character (as
 * for the reads of the `Zed composed ...` rows above). These rows use an editor that marks no
 * authorship (`proofMarks: false`), whose late read offers only the `*`. Each row fails where that
 * read applies the strong rule.
 */
for (const suffix of ["", "y"]) {
  test(`x **Zed**${suffix} composed over x Old${suffix} stays literal when ProseMirror reads only its last update after compositionend`, async () => {
    await withMarksEditor(
      `Alpha x Old${suffix}Bravo`,
      async ({ view }) => {
        view.focus();
        const from = before(view.state.doc, "x Old");
        view.dispatch(
          view.state.tr.setSelection(
            TextSelection.create(view.state.doc, from, from + `x Old${suffix}`.length)
          )
        );
        const offered = offeredTexts(view);
        const sofar = `x **Zed*${suffix}`;
        const words = `x **Zed**${suffix}`;
        await insertAsAComposition(
          view,
          words,
          (view, text) =>
            oneBlockHolding(view, `Alpha ${text}Bravo`, "Alpha ".length + text.length),
          [
            update(sofar, (view) =>
              oneBlockHolding(view, `Alpha ${sofar}Bravo`, `Alpha ${sofar}`.length)
            ),
            (view) =>
              expect(
                [view.state.selection.empty, view.state.selection.head],
                "the caret the read while composing leaves"
              ).toEqual([true, from + sofar.length]),
          ]
        );
        expect(offered, "the texts ProseMirror offered handleTextInput").toEqual(["**Zed*", "*"]);
        expect(markedRuns(view.state.doc)).toEqual([[[`Alpha ${words}Bravo`, []]]]);
        expect(view.state.selection.head).toBe(from + words.length);
      },
      { proofMarks: false }
    );
  });
}

test("a selection input record does not limit a later DOM read after the selection moves", async () => {
  await withMarksEditor("Alpha x Old Bravo", ({ view }) => {
    view.focus();
    const from = before(view.state.doc, "x Old");
    view.dispatch(
      view.state.tr.setSelection(TextSelection.create(view.state.doc, from, from + "x Old".length))
    );
    expect(insertText(view, "x **Zed**").defaultPrevented).toBe(false);
    // `Old` stands inside the recorded range, where the record's text would still read whole.
    const old = before(view.state.doc, "Old");
    view.dispatch(
      view.state.tr.setSelection(TextSelection.create(view.state.doc, old, old + "Old".length))
    );
    readAnUpdate(view, () => overTheSelection(view, "**Zed**"));
    expect(markedRuns(view.state.doc)).toEqual([
      [
        ["Alpha x ", []],
        ["Zed", ["strong"]],
        [" Bravo", []],
      ],
    ]);
  });
});

test("a composition of x **Zed** that a write ends with no later update ends with Zed bold, as the unpatched plugin leaves it", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    const reads = await composeXZed(view, [
      update("x **Zed**", (view) => atTheCaret(view, "x **Zed**")),
      (view) => {
        view.dispatch(view.state.tr.setStoredMarks([]));
        expect(view.composing, "ProseMirror no longer composes after the write").toBe(false);
      },
    ]);
    expect(reads).toEqual([LITERAL_X_ZED, LITERAL_X_ZED, BOLD_X_ZED]);
  });
});

for (const words of ["Zed", "Zed\nMore"]) {
  test(`${JSON.stringify(words)} inserted over a styled cross-block selection keeps the selected strong mark`, async () => {
    await withMarksEditor("Al**pha**\n\nBravo", ({ view, ydoc }) => {
      view.focus();
      const from = before(view.state.doc, "pha");
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(view.state.doc, from, before(view.state.doc, "vo"))
        )
      );
      const event = insertOnThePage(view, words, overTheSelection);
      expect(event.defaultPrevented).toBe(true);
      const expected: AuthoredRun[][] = [
        [
          ["Al", [], null],
          ["Zed", ["strong"], TYPIST],
          ...(words.includes("\n")
            ? ([
                ["\uFFFC", [], null],
                ["More", ["strong"], TYPIST],
              ] as const)
            : []),
          ["vo", [], null],
        ],
      ];
      expect(authoredRuns(view.state.doc)).toEqual(expected);
      expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
      expect(blocks(view.state.doc)).toEqual([["paragraph", `Al${words.replace("\n", "⏎")}vo`]]);
      expect(view.state.selection.head).toBe(from + words.length);
    });
  });
}

test("pa composed over pha on the second line of a code block leaves both characters the typist's", async () => {
  await withMarksEditor("```\nx\nAlpha\n```", async ({ view, ydoc }) => {
    const { offered } = await composeOver(
      view,
      overPha,
      ["pa"],
      {
        first: (view, text) => oneBlockHolding(view, `x\nAl${text}`, "x\nAl".length + text.length),
        next: atTheCaret,
      },
      "pa"
    );
    expect(offered, "the DOM diff kept the shared a").toEqual(["p"]);
    expect(blocks(view.state.doc)).toEqual([["code_block", "x\nAlpa"]]);
    const expected: AuthoredRun[][] = [
      [
        ["x\nAl", [], null],
        ["pa", [], TYPIST],
      ],
    ];
    expect(authoredRuns(view.state.doc)).toEqual(expected);
    expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(expected);
  });
});

/** Enter still runs the fence rule, through the plugin's keydown and a list item's Enter path.
 *  A lone inserted line break goes through handleTextInput instead and must stay a hard break. */
for (const [name, seed, kept] of [
  ["in a paragraph", "Bravo", []],
  ["in a list item's later paragraph", "- First\n\n  Bravo", [["paragraph", "First"]]],
] satisfies [string, string, string[][]][]) {
  test(`a lone inserted line break after a code fence ${name} runs no input rule, while Enter does`, async () => {
    for (const enter of [false, true]) {
      await withMarksEditor(seed, ({ press, view }) => {
        view.focus();
        placeCaret(view, before(view.state.doc, "Bravo"));
        typeText(view, "```");
        if (enter) press("Enter");
        else expect(insertOnThePage(view, "\n", atTheCaret).defaultPrevented).toBe(true);
        expect(blocks(view.state.doc)).toEqual([
          ...kept,
          enter ? ["code_block", "Bravo"] : ["paragraph", "```⏎Bravo"],
        ]);
        expect(
          markedRuns(view.state.doc)
            .flat()
            .every(([, marks]) => marks.length === 0)
        ).toBe(true);
      });
    }
  });
}

test("a lone inserted line break in a broken ask bypasses input rules when its direct guard dispatches the insert", async () => {
  await withMarksEditor(
    ":::ask{#a1}\nQuestion?\n\n- First\n\n  Bravo\n:::\n",
    ({ view, ydoc }) => {
      const ask = ydoc.getXmlFragment("prosemirror").get(0);
      if (!(ask instanceof Y.XmlElement)) throw new Error("the document opens with no ask");
      // A collaborator's extra paragraph leaves the ask outside its paragraph+ bullet_list? rule.
      const extra = new Y.XmlElement("paragraph");
      extra.insert(0, [new Y.XmlText("Kept")]);
      ask.insert(ask.length, [extra]);
      const broken = view.state.doc.firstChild;
      expect(broken?.type.name).toBe("ask");
      expect(broken?.type.contentMatch.matchFragment(broken.content)?.validEnd).toBeFalsy();
      view.focus();
      placeCaret(view, before(view.state.doc, "Bravo"));
      typeText(view, "```");
      const event = insertOnThePage(view, "\n", atTheCaret);
      expect(event.defaultPrevented).toBe(true);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Question?"],
        ["paragraph", "First"],
        ["paragraph", "```⏎Bravo"],
        ["paragraph", "Kept"],
      ]);
      expect(authoredRuns(view.state.doc)).toEqual([
        [["Question?", [], null]],
        [["First", [], null]],
        [
          ["```", [], TYPIST],
          ["\uFFFCBravo", [], null],
        ],
        [["Kept", [], null]],
      ]);
      expect(authoredRuns(sharedDocument(ydoc, view))).toEqual(authoredRuns(view.state.doc));
    },
    { blockSchema: serverBlockSchema }
  );
});
