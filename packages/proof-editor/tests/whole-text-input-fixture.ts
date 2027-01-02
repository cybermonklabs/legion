import type { Node } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";

export function before(doc: Node, quote: string): number {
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

export interface Place {
  caret: (doc: Node) => number;
  name: string;
  saved: (words: string) => string;
  seed: string;
}

const SAVED_BEFORE_BRAVO: Readonly<Record<string, string>> = {
  "**Zed**": "**Zed**&#x42;ravo",
  "*Zed*": "*Zed*&#x42;ravo",
  _Zed_: "*Zed*&#x42;ravo",
  "~~Zed~~": "~~Zed~~&#x42;ravo",
};

export function beforeBravo(words: string): string {
  return SAVED_BEFORE_BRAVO[words] ?? `${words}Bravo`;
}

export const insideAParagraph: Place = {
  caret: (doc) => before(doc, "Bravo"),
  name: "inside a paragraph",
  saved: (words) => `Alpha ${beforeBravo(words)}\n`,
  seed: "Alpha Bravo",
};

export function insertText(view: EditorView, data: string): InputEvent {
  const event = new window.InputEvent("beforeinput", {
    cancelable: true,
    data,
    inputType: "insertText",
  });
  view.someProp("handleDOMEvents", (handlers) => handlers.beforeinput?.(view, event));
  return event;
}

export function markedRuns(doc: Node): [string, string[]][][] {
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

export function blocks(doc: Node): string[][] {
  const read: string[][] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    read.push([node.type.name, wordsOf(node)]);
    return false;
  });
  return read;
}

export function markedCharacters(doc: Node): [string, unknown[]][] {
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

export function charactersOf(
  runs: readonly (readonly [string, boolean])[],
  typed: unknown[]
): [string, unknown[]][] {
  return runs.flatMap(([words, authored]) =>
    [...words].map((character): [string, unknown[]] => [character, authored ? typed : []])
  );
}
