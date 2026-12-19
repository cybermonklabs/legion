#!/usr/bin/env bun
/**
 * Writes the inventory of a strong, emphasis or strikethrough mark beside Unicode whitespace other
 * than a space: its 192 members, each a paragraph with its text, its one marked range and its seed.
 *
 *   bun tests/fixtures/inline-unicode-boundaries.ts <out.json>
 *
 * Run it in packages/proof-editor; `bun run inventories` writes
 * tests/fixtures/inline-unicode-boundaries.json with it, which .gitignore beside this file lists,
 * and tests/inventories.test.ts holds its output to a count and a SHA-256.
 *
 * The members are every mark M (strong, emphasis, strikethrough), character S (U+0009, U+00A0,
 * U+3000, U+FEFF), edge E (leading, trailing, both, only) and context C (adjacent-letters,
 * paragraph-edges, after-break, astral-neighbours), in that order, the last varying fastest. The
 * marked text T is S + `text` (leading), leftWord(M) + S (trailing), S + `text` + S (both) or S
 * alone (only), where leftWord is `Bold`, `em` or `del`. Before T stands P and after it Q: `Alpha`
 * and `Omega` beside letters; nothing at the paragraph's edges; `Alpha` and a hard break, and
 * `Omega`, after a break; `Alpha` and U+1F600, and U+1F600 and `Omega`, beside an astral symbol.
 * A member's text is P + T + Q with the hard break as a line feed, and its range is T's
 * [from, to) over that text in code points. Its seed is the paragraph as Markdown with every
 * character of P, T and Q a hexadecimal numeric character reference, the mark's delimiter (`**`,
 * `*` or `~~`) around T, and the hard break a backslash before a line feed: no writer makes it.
 */
import { writeFileSync } from "node:fs";

type MarkName = "strong" | "emphasis" | "strikethrough";
type Edge = "leading" | "trailing" | "both" | "only";
type Context = "adjacent-letters" | "paragraph-edges" | "after-break" | "astral-neighbours";

interface Inline {
  readonly type: "text" | "hardbreak";
  readonly text?: string;
  readonly attrs?: { readonly isInline: false };
  readonly marks?: readonly { readonly type: string; readonly attrs?: { readonly marker: "*" } }[];
}

export interface Member {
  readonly name: string;
  readonly mark: MarkName;
  readonly character: string;
  readonly edge: Edge;
  readonly context: Context;
  readonly input: {
    readonly type: "doc";
    readonly content: readonly [
      { readonly type: "paragraph"; readonly content: readonly Inline[] },
    ];
  };
  readonly text: string;
  readonly range: readonly [number, number];
  readonly seed: string;
}

const MARKS: readonly (readonly [MarkName, Inline["marks"], string, string])[] = [
  ["strong", [{ type: "strong", attrs: { marker: "*" } }], "**", "Bold"],
  ["emphasis", [{ type: "emphasis", attrs: { marker: "*" } }], "*", "em"],
  ["strikethrough", [{ type: "strike_through" }], "~~", "del"],
];
const CHARACTERS: readonly string[] = ["\u0009", "\u00a0", "\u3000", "\ufeff"];
const EDGES: readonly Edge[] = ["leading", "trailing", "both", "only"];
const CONTEXTS: readonly Context[] = [
  "adjacent-letters",
  "paragraph-edges",
  "after-break",
  "astral-neighbours",
];

/** P and Q of a context, each a list of texts and hard breaks (null). */
const AROUND: {
  readonly [context in Context]: readonly [readonly (string | null)[], readonly string[]];
} = {
  "adjacent-letters": [["Alpha"], ["Omega"]],
  "paragraph-edges": [[], []],
  "after-break": [["Alpha", null], ["Omega"]],
  "astral-neighbours": [["Alpha\u{1F600}"], ["\u{1F600}Omega"]],
};

/** Each code point of text as its hexadecimal numeric character reference. */
const references = (text: string) =>
  [...text]
    .map((character) => `&#x${character.codePointAt(0)?.toString(16).toUpperCase()};`)
    .join("");

function markedText(edge: Edge, character: string, leftWord: string): string {
  switch (edge) {
    case "leading":
      return `${character}text`;
    case "trailing":
      return `${leftWord}${character}`;
    case "both":
      return `${character}text${character}`;
    case "only":
      return character;
  }
}

export function inlineUnicodeBoundaries(): { readonly fixtures: Member[] } {
  const fixtures: Member[] = [];
  for (const [mark, marks, delimiter, leftWord] of MARKS) {
    for (const character of CHARACTERS) {
      const code = `U+${character.codePointAt(0)?.toString(16).toUpperCase().padStart(4, "0")}`;
      for (const edge of EDGES) {
        for (const context of CONTEXTS) {
          const [before, after] = AROUND[context];
          const marked = markedText(edge, character, leftWord);
          const content: Inline[] = [];
          let text = "";
          let seed = "";
          for (const part of before) {
            content.push(
              part === null
                ? { type: "hardbreak", attrs: { isInline: false } }
                : { type: "text", text: part }
            );
            text += part ?? "\n";
            seed += part === null ? "\\\n" : references(part);
          }
          const from = [...text].length;
          content.push({ type: "text", text: marked, marks });
          text += marked;
          seed += `${delimiter}${references(marked)}${delimiter}`;
          const to = [...text].length;
          for (const part of after) {
            content.push({ type: "text", text: part });
            text += part;
            seed += references(part);
          }
          fixtures.push({
            name: `${mark} ${code} ${edge} ${context}`,
            mark,
            character: code,
            edge,
            context,
            input: { type: "doc", content: [{ type: "paragraph", content }] },
            text,
            range: [from, to],
            seed,
          });
        }
      }
    }
  }
  return { fixtures: fixtures.slice(0, -1) };
}

if (import.meta.main) {
  const out = process.argv[2];
  if (out === undefined || process.argv.length !== 3) {
    console.error("usage: bun tests/fixtures/inline-unicode-boundaries.ts <out.json>");
    process.exit(2);
  }
  const inventory = inlineUnicodeBoundaries();
  writeFileSync(out, JSON.stringify(inventory));
  console.log(inventory.fixtures.length);
}
