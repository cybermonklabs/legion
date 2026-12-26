#!/usr/bin/env bun
import { writeFileSync } from "node:fs";

type Kind = "S*" | "S_" | "E*" | "E_" | "D";

interface Mark {
  readonly type: string;
  readonly attrs?: { readonly marker: string };
}

interface Text {
  readonly type: "text";
  readonly text: string;
  readonly marks?: Mark[];
}

interface Tree {
  readonly name: string;
  readonly block: null;
  readonly doc: {
    readonly type: "doc";
    readonly content: [{ readonly type: "paragraph"; readonly content: Text[] }];
  };
  readonly params: {
    readonly shape: string;
    readonly char: string;
    readonly first: Kind;
    readonly second: Kind;
    readonly words: readonly [string, string];
  };
}

const KINDS: { readonly [kind in Kind]: Mark } = {
  "S*": { type: "strong", attrs: { marker: "*" } },
  S_: { type: "strong", attrs: { marker: "_" } },
  "E*": { type: "emphasis", attrs: { marker: "*" } },
  E_: { type: "emphasis", attrs: { marker: "_" } },
  D: { type: "strike_through" },
};
const KIND_LIST: readonly Kind[] = ["S*", "E*", "D", "S_", "E_"];
const CHARS: readonly (readonly [char: string, name: string])[] = [
  ["\u0085", "NEL"],
  ["\u000b", "VT"],
];
const WORDS: readonly (readonly [string, string])[] = [
  ["d", "e"],
  ["d", "ef"],
  ["de", "f"],
  ["d", "!"],
  ["!", "e"],
  ["d", "\u{1F600}"],
  ["\u{1F600}", "e"],
];

function text(t: string, kind?: Kind): Text {
  if (kind === undefined) return { type: "text", text: t };
  return { type: "text", text: t, marks: [KINDS[kind]] };
}

export function u0085Trees(): Tree[] {
  const trees: Tree[] = [];
  for (const [c, char] of CHARS) {
    for (const first of KIND_LIST) {
      for (const second of KIND_LIST) {
        for (const words of WORDS) {
          const sides = {
            before: [`x${c}`, "y"],
            after: ["x", `${c}y`],
            both: [`x${c}`, `${c}y`],
          };
          for (const [where, [x, y]] of Object.entries(sides)) {
            trees.push({
              name: `C4 ${where} ${char} ${first}|${second} ${words[0]}|${words[1]}`,
              block: null,
              doc: {
                type: "doc",
                content: [
                  {
                    type: "paragraph",
                    content: [text(x), text(words[0], first), text(words[1], second), text(y)],
                  },
                ],
              },
              params: { shape: `C4 ${where}`, char, first, second, words },
            });
          }
        }
      }
    }
  }
  return trees;
}

if (import.meta.main) {
  const out = process.argv[2];
  if (out === undefined || process.argv.length !== 3) {
    console.error("usage: bun scripts/touching-marks-probe/gen-u0085-trees.ts <out.json>");
    process.exit(2);
  }
  const trees = u0085Trees();
  writeFileSync(out, JSON.stringify(trees));
  console.log(trees.length);
}
