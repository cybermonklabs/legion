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
 * insert the browser sends in place of its `compositionend`.
 */
import { expect, test } from "bun:test";
import { customInputRulesKey } from "@milkdown/kit/prose";
import type { Node } from "@milkdown/kit/prose/model";
import { AllSelection, TextSelection } from "@milkdown/kit/prose/state";
import { canSplit } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import { endOfTask } from "../src/progressive-build";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";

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
function compose(view: EditorView, type: "compositionend" | "compositionstart", data = ""): void {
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

/** Each text block of `doc`, in order, as its type and its words: a hard break that stores a line
 *  break reads `⏎`, a line feed of a text reads `\n`, and any other inline leaf reads `￼`. */
function blocks(doc: Node): string[][] {
  const read: string[][] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    let words = "";
    node.forEach((child) => {
      if (child.isText) words += child.text;
      else if (child.type.name === "hardbreak" && child.attrs.isInline === false) words += "⏎";
      else words += "\uFFFC";
    });
    read.push([node.type.name, words]);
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
// it takes a mark, and every character stays as it came.
for (const words of ["**Zed**\nMore", "Zed\n**More**"]) {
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

// The Markdown cannot tell this row's two outcomes apart: inside the span of the authorship mark
// the writer writes `**More**` both for the typed delimiters and for `More` under the strong mark.
test("the end of a composition whose text holds a line break runs no input rule at the caret", async () => {
  await withMarksEditor(insideAParagraph.seed, async ({ view }) => {
    placeCaret(view, before(view.state.doc, "Bravo") + "Bravo".length);
    typeText(view, "Zed\n**More**", inputRulesOf(view));
    const put = view.state.doc.toJSON();
    compose(view, "compositionend", "Zed\n**More**");
    // Waits for the input rules' run at the caret, in the `setTimeout` compositionend sets.
    await endOfTask();
    expect(view.state.doc.toJSON()).toEqual(put);
  });
});
