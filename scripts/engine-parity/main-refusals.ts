// main-refusals.ts - classes of texts main refuses and the engine reads otherwise, each recognized
// by main's own refusal words, such as an empty list item followed by a blank line inside another
// list item (`- t\n\n  -\n\n  para\n`, browserListSpacing in pmdoc/list_spacing.go at main) or a
// typed block opening main's directive grammar refuses (`:::callout{#R&D}`). A text is in a class
// where any of main's reads or facts refuses with one of the class's phrases, so a class holds
// exactly the texts main's reader refused for that reason, with no second reading of the Markdown
// that could disagree with it; a text main refuses first for another reason is outside it. For
// each such text the run records every field's answer at main and at the head, and the head's
// answer tells the groups that share main's words apart (a typed block opened, literal text, an
// undeclared attribute, the nesting bound).
import type { JSONNode } from "./engine.ts";

export interface RefusalClass {
  name: string;
  heading: string;
  /** Phrases of main's refusal message; matched in the comparison, never printed. */
  words: string[];
}

export const MAIN_REFUSAL_CLASSES: RefusalClass[] = [
  {
    name: "empty-item-blank-line-in-item",
    heading: "an empty list item followed by a blank line inside another list item",
    words: ["an empty list item followed by a blank line inside another list item"],
  },
  {
    name: "indented-code-after-list",
    heading: "an indented code block right after a list",
    words: ["an indented code block right after a list"],
  },
  {
    name: "indented-code-after-quote",
    heading: "an indented code block right after a quote",
    words: ["an indented code block right after a quote"],
  },
  {
    name: "lazy-line-after-table",
    heading: "a line continuing a table's container lazily",
    words: ["a table a line continuing its container lazily would be a row of"],
  },
  {
    name: "lazy-line-in-typed-block",
    heading: "a line continuing a typed block's paragraph from outside the block's container",
    words: ["a line continuing a paragraph in a typed block from outside the block's container"],
  },
  {
    name: "lone-dash-under-table",
    heading: "a lone dash under a table that text stands before in its paragraph",
    words: ["a lone - under a table that text stands before in its paragraph"],
  },
  {
    name: "malformed-directive",
    heading: "a typed block opening main's directive grammar refuses",
    words: [
      "typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported",
    ],
  },
  {
    name: "leaf-or-text-directive",
    heading: "a leaf or text directive",
    words: [
      "leaf directives (::name) are not supported",
      "text directives (:name{...}) are not supported",
    ],
  },
  {
    name: "fence-info-decodes",
    heading: "a fenced code info word changes under Markdown decoding",
    words: ["a code block whose language holds a backslash escape or a character reference"],
  },
];

/** Main's answer to one field of a text in a class: the class's refusal, another refusal, a
 *  display answer where main's whole-document read refused with the class's words (main's display
 *  then reads the blocks one at a time), any other answer, or none. */
export type MainAnswer =
  | "refuses with the class's words"
  | "refuses otherwise"
  | "falls back block by block"
  | "answers"
  | "no answer";
/** The head's answer to that field: a tree holding a typed block, a tree with a paragraph that
 *  opens with a directive's literal `::`, another tree or value, or a refusal told by whether its
 *  words are the class's, an undeclared attribute's or the nesting bound's. */
export type HeadAnswer =
  | "answers"
  | "opens a typed block"
  | "answers as literal directive text"
  | "refuses with the class's words"
  | "refuses with an undeclared attribute"
  | "refuses with the nesting bound"
  | "refuses otherwise"
  | "no answer";

export interface FieldAnswer {
  tree?: unknown;
  value?: unknown;
  refusal?: { message: string };
  unsupported?: string;
}

const answered = (answer: FieldAnswer | undefined) =>
  answer !== undefined && answer.unsupported === undefined;

function holds(tree: unknown, test: (node: JSONNode) => boolean): boolean {
  if (tree === null || typeof tree !== "object") return false;
  const node = tree as JSONNode;
  return test(node) || (node.content ?? []).some((child) => holds(child, test));
}

const literalDirective = (node: JSONNode) =>
  node.type === "paragraph" && /^\s*::/.test(node.content?.[0]?.text ?? "");

function headAnswerOf(
  answer: FieldAnswer | undefined,
  words: string[],
  typedBlocks: Set<string>
): HeadAnswer {
  if (!answered(answer)) return "no answer";
  const message = answer?.refusal?.message;
  if (message !== undefined) {
    if (words.some((phrase) => message.includes(phrase))) return "refuses with the class's words";
    if (message.includes("does not declare attribute"))
      return "refuses with an undeclared attribute";
    if (message.includes("a document nests at most")) return "refuses with the nesting bound";
    return "refuses otherwise";
  }
  if (holds(answer?.tree, (node) => typedBlocks.has(node.type))) return "opens a typed block";
  if (holds(answer?.tree, literalDirective)) return "answers as literal directive text";
  return "answers";
}

/** Each class whose words one of `reference`'s fields refuses with, and every field's answer at
 *  main and at the head: [class, field, main's answer, the head's answer]. Both maps are keyed by
 *  field name (`read:<policy>`, `fact:<name>`); `typedBlocks` names the schema's typed blocks. */
export function mainRefusals(
  reference: Record<string, FieldAnswer | undefined>,
  candidate: Record<string, FieldAnswer | undefined>,
  typedBlocks: Set<string>
): [string, string, MainAnswer, HeadAnswer][] {
  const out: [string, string, MainAnswer, HeadAnswer][] = [];
  for (const { name, words } of MAIN_REFUSAL_CLASSES) {
    const refused = (answer: FieldAnswer | undefined) =>
      words.some((phrase) => answer?.refusal?.message.includes(phrase) ?? false);
    if (!Object.values(reference).some(refused)) continue;
    const wholeRefused = refused(reference["read:parse"]);
    for (const field of Object.keys(reference).sort()) {
      const main = reference[field];
      const mainAnswer: MainAnswer = !answered(main)
        ? "no answer"
        : refused(main)
          ? "refuses with the class's words"
          : main?.refusal
            ? "refuses otherwise"
            : wholeRefused && /^(read|fact):display/.test(field)
              ? "falls back block by block"
              : "answers";
      out.push([name, field, mainAnswer, headAnswerOf(candidate[field], words, typedBlocks)]);
    }
  }
  return out;
}

/** The mixed build: each class whose words main refuses the head's stored bytes of a text with,
 *  in a read that is not a display read (mixed-inputs.ts), and whether main also refused the
 *  original text with them. Both maps are keyed by field name. */
export function mixedBuild(
  original: Record<string, FieldAnswer | undefined>,
  headBytes: Record<string, FieldAnswer | undefined>
): [string, boolean][] {
  const reads = (answers: Record<string, FieldAnswer | undefined>) =>
    Object.entries(answers)
      .filter(([field]) => field.startsWith("read:") && !field.startsWith("read:display"))
      .map(([, answer]) => answer);
  const out: [string, boolean][] = [];
  for (const { name, words } of MAIN_REFUSAL_CLASSES) {
    const refused = (answer: FieldAnswer | undefined) =>
      words.some((phrase) => answer?.refusal?.message.includes(phrase) ?? false);
    if (!reads(headBytes).some(refused)) continue;
    out.push([name, reads(original).some(refused)]);
  }
  return out;
}
