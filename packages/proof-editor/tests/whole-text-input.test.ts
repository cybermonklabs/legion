/**
 * Text that arrives in one piece - an input method's commit, autocorrect, dictation or a browser's
 * insert - reaches the editor's input rules as one `handleTextInput` call, the way ProseMirror reads
 * the browser's edit back (`readDOMChange`), and `typeText` makes that call. The patch of
 * `@milkdown/prose` (`docs/upstream.md`) puts such a text into the document before the rules read
 * it, so a rule that matches it keeps its words, and a text no rule matches stays as it came.
 */
import { expect, test } from "bun:test";
import { customInputRulesKey } from "@milkdown/kit/prose";
import type { Node } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { typeText, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";

/** Puts `text` in over the selection as `typeText` does, with every `handleTextInput` but the input
 *  rules': the text as it came, with the editor's own tracking of who typed it. */
function typeTextWithoutInputRules(view: EditorView, text: string): void {
  const rules = customInputRulesKey.get(view.state)?.props.handleTextInput;
  if (!rules) throw new Error("the editor runs no input rules");
  const { from, to } = view.state.selection;
  const deflt = () => view.state.tr.insertText(text);
  const handled = view.someProp("handleTextInput", (handle) =>
    handle === rules ? undefined : handle(view, from, to, text, deflt)
  );
  if (!handled) view.dispatch(deflt());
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

/** The three places R1 names. */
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
 *  different boundaries, and the words are what these rows compare), and the document's text. */
async function after(
  place: Place,
  put: (view: EditorView) => void
): Promise<{ markdown: string; text: string }> {
  let markdown = "";
  let text = "";
  await withMarksEditor(place.seed, ({ handle, view }) => {
    placeCaret(view, place.caret(view.state.doc));
    put(view);
    markdown = handle.getMarkdown().replace(/<span data-proof="authored"[^>]*>|<\/span>/g, "");
    text = view.state.doc.textContent;
  });
  return { markdown, text };
}

/** Each mark rule's delimiters around `Zed`, with the Markdown the editor writes for the mark. */
const MARKED = [
  ["**Zed**", "**Zed**"],
  ["*Zed*", "*Zed*"],
  ["_Zed_", "_Zed_"],
  ["`Zed`", "`Zed`"],
  ["~~Zed~~", "~~Zed~~"],
] as const;

for (const place of PLACES) {
  for (const [words, marked] of MARKED) {
    test(`${words} put in whole ${place.name} keeps Zed under its mark`, async () => {
      const { markdown } = await after(place, (view) => typeText(view, words));
      expect(markdown).toBe(place.saved(marked));
    });
  }

  test(`**Zed** put in whole ${place.name} saves what the same keys typed one by one save`, async () => {
    const keys = await after(place, (view) => {
      for (const key of "**Zed**") typeText(view, key);
    });
    expect(keys.markdown).toBe(place.saved("**Zed**"));
    expect((await after(place, (view) => typeText(view, "**Zed**"))).markdown).toBe(keys.markdown);
  });

  // R1's other shapes, and `**Zed**More`, which no rule matches whole: the text stays as it came,
  // as the editor puts it in with no input rule. A rule run on each character instead would make
  // `- Zed` and `1. Zed` lists and `**Zed**More` bold.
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
  ]) {
    test(`${JSON.stringify(words)} put in whole ${place.name} stays as it came`, async () => {
      const plain = await after(place, (view) => typeTextWithoutInputRules(view, words));
      const whole = await after(place, (view) => typeText(view, words));
      expect(whole.text).toContain(words);
      expect(whole.markdown).toBe(plain.markdown);
    });
  }
}

test("d** put in whole after **Ze keeps Zed under the strong mark", async () => {
  const place = { ...insideAParagraph, seed: "Alpha **ZeBravo" };
  const { markdown } = await after(place, (view) => typeText(view, "d**"));
  expect(markdown).toBe(place.saved("**Zed**"));
});
