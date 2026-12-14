#!/usr/bin/env bun
/**
 * Writes the first set's 2,231 trees of marks beside a symbol outside the Basic Multilingual Plane,
 * U+000B or U+0085.
 *
 *   bun scripts/touching-marks-probe/gen-first-set.ts <out.json>
 *
 * Run it in packages/proof-editor.
 *
 * Each entry is {name, block, doc, params}, as gen-trees.ts writes them, over gen-trees.ts's kinds.
 * The shapes, in this order, each named by its first word:
 * - R3: a symbol outside the Basic Multilingual Plane alone between two marked runs;
 * - R3c: three marked runs with such a symbol between each two;
 * - R3n: R3 nested in an outer mark;
 * - L2: a mark that opens or closes on U+000B or U+0085 in or around a link, in a paragraph, and
 *   for one shape also in a list item or a quote;
 * - C3: a chain after a mark beside U+0085 or U+000B. Its 400 `C3 touching` trees are x, a first
 *   mark, U+0085 or U+000B unmarked, a second mark over d, strong over e, and y.
 * A text node may carry at most one strong and one emphasis; a tree that would hold two is left
 * out. It draws no random numbers: it enumerates fixed lists in a fixed order, so every run writes
 * the same trees in the same order.
 *
 * firstSetTrees builds the trees, so scripts/engine-parity/probe-trees.ts takes the same set from
 * it.
 */
import { writeFileSync } from "node:fs";
import type { Block } from "./probe-files";

type Kind = "S*" | "S_" | "E*" | "E_" | "D";

interface Mark {
  readonly type: string;
  readonly attrs?: { readonly [name: string]: string | null };
}

interface Text {
  readonly type: "text";
  readonly text: string;
  readonly marks?: Mark[];
}

interface BlockNode {
  readonly type: string;
  readonly content: (BlockNode | Text)[];
}

interface Tree {
  readonly name: string;
  readonly block: Block;
  readonly doc: { readonly type: "doc"; readonly content: BlockNode[] };
  readonly params: { readonly [name: string]: string | readonly string[] };
}

const KINDS: { readonly [kind in Kind]: Mark } = {
  "S*": { type: "strong", attrs: { marker: "*" } },
  S_: { type: "strong", attrs: { marker: "_" } },
  "E*": { type: "emphasis", attrs: { marker: "*" } },
  E_: { type: "emphasis", attrs: { marker: "_" } },
  D: { type: "strike_through" },
};
const KIND_LIST: readonly Kind[] = ["S*", "S_", "E*", "E_", "D"];
// The order the schema keeps a text node's marks in.
const ORDER: { readonly [type: string]: number } = {
  link: 0,
  emphasis: 1,
  strong: 2,
  inlineCode: 3,
  strike_through: 4,
};
const LINK: Mark = { type: "link", attrs: { href: "https://e.x", title: null } };
const LINK2: Mark = { type: "link", attrs: { href: "https://f.x", title: null } };
const ASTRAL = ["\u{1D11E}", "\u{1F600}", "\u{10400}", "\u{1FFFE}", "\u{10FFFF}", "\u{20000}"];

/** A text node of t under kinds and the extra marks (links), or null where two share a type. */
function text(t: string, kinds: readonly Kind[] = [], extra: readonly Mark[] = []): Text | null {
  const types = kinds.map((kind) => KINDS[kind].type);
  if (new Set(types).size !== types.length) return null;
  const marks = [...extra, ...kinds.map((kind) => KINDS[kind])].sort(
    (a, b) => (ORDER[a.type] ?? 0) - (ORDER[b.type] ?? 0)
  );
  return marks.length > 0 ? { type: "text", text: t, marks } : { type: "text", text: t };
}

/** The code points of s, each as U+ and four or more hexadecimal digits. */
function cn(s: string): string {
  return [...s]
    .map((ch) => `U+${(ch.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0")}`)
    .join("");
}

export function firstSetTrees(): Tree[] {
  const trees: Tree[] = [];
  const add = (
    name: string,
    nodes: readonly (Text | null)[],
    params: Tree["params"],
    block: Block = null
  ): void => {
    const kept = nodes.filter((node): node is Text => node !== null);
    if (kept.length !== nodes.length) return;
    let p: BlockNode = { type: "paragraph", content: kept.filter((node) => node.text !== "") };
    if (block === "list_item") {
      p = { type: "bullet_list", content: [{ type: "list_item", content: [p] }] };
    }
    if (block === "blockquote") p = { type: "blockquote", content: [p] };
    trees.push({ name, block, doc: { type: "doc", content: [p] }, params });
  };

  const words = [
    ["a!", "!b"],
    ["a", "b"],
    ["a!", "b"],
    ["a", "!b"],
    ["a\u00a0", "\u00a0b"],
  ] as const;
  for (const k1 of KIND_LIST) {
    for (const k2 of KIND_LIST) {
      for (const c of ASTRAL) {
        for (const [w1, w2] of words) {
          add(
            `R3 ${k1}|${k2} ${cn(c)} ${cn(w1)}|${cn(w2)}`,
            [text("x"), text(w1, [k1]), text(c), text(w2, [k2]), text("y")],
            { shape: "R3", first: k1, second: k2, char: cn(c), words: [w1, w2] }
          );
        }
      }
    }
  }
  for (const k1 of KIND_LIST) {
    for (const k2 of KIND_LIST) {
      for (const k3 of KIND_LIST) {
        add(
          `R3c ${k1}|${k2}|${k3}`,
          [
            text("x"),
            text("a!", [k1]),
            text("\u{1D11E}"),
            text("!b!", [k2]),
            text("\u{1F600}"),
            text("!c", [k3]),
            text("y"),
          ],
          { shape: "R3c", kinds: [k1, k2, k3] }
        );
      }
    }
  }
  for (const outer of KIND_LIST) {
    for (const k1 of KIND_LIST) {
      for (const k2 of KIND_LIST) {
        add(
          `R3n ${outer}/${k1}|${k2}`,
          [
            text("x"),
            text("p", [outer]),
            text("a!", [outer, k1]),
            text("\u{1D11E}", [outer]),
            text("!b", [outer, k2]),
            text("q", [outer]),
            text("y"),
          ],
          { shape: "R3n", outer, first: k1, second: k2 }
        );
      }
    }
  }
  for (const c of ["\u000b", "\u0085"]) {
    for (const k of KIND_LIST) {
      const n = `${k} ${cn(c)}`;
      const P = (variant: string, extra: Tree["params"] = {}): Tree["params"] => ({
        shape: `L2 ${variant}`,
        mark: k,
        char: cn(c),
        ...extra,
      });
      const L = [LINK];
      add(
        `L2 close-in-continuing ${n}`,
        [text("x"), text("A", [], L), text(`Zed${c}`, [k], L), text("B", [], L), text("y")],
        P("close-in-continuing")
      );
      add(
        `L2 open-in-continuing ${n}`,
        [text("x"), text("A", [], L), text(`${c}Zed`, [k], L), text("B", [], L), text("y")],
        P("open-in-continuing")
      );
      add(
        `L2 both-in-continuing ${n}`,
        [text("x"), text("A", [], L), text(`${c}Zed${c}`, [k], L), text("B", [], L), text("y")],
        P("both-in-continuing")
      );
      add(`L2 exact-close ${n}`, [text("x"), text(`Zed${c}`, [k], L), text("y")], P("exact-close"));
      add(`L2 exact-open ${n}`, [text("x"), text(`${c}Zed`, [k], L), text("y")], P("exact-open"));
      add(
        `L2 start-close-continuing ${n}`,
        [text("x"), text(`Zed${c}`, [k], L), text("B", [], L), text("y")],
        P("start-close-continuing")
      );
      add(
        `L2 open-end ${n}`,
        [text("x"), text("A", [], L), text(`${c}Zed`, [k], L), text("y")],
        P("open-end")
      );
      add(
        `L2 close-end ${n}`,
        [text("x"), text("A", [], L), text(`Zed${c}`, [k], L), text("y")],
        P("close-end")
      );
      add(
        `L2 start-open-continuing ${n}`,
        [text("x"), text(`${c}Zed`, [k], L), text("B", [], L), text("y")],
        P("start-open-continuing")
      );
      add(
        `L2 from-before-close-in ${n}`,
        [text("x"), text("p", [k]), text(`Zed${c}`, [k], L), text("B", [], L), text("y")],
        P("from-before-close-in")
      );
      add(
        `L2 open-in-past-end ${n}`,
        [text("x"), text("A", [], L), text(`${c}Zed`, [k], L), text("q", [k]), text("y")],
        P("open-in-past-end")
      );
      add(
        `L2 two-texts-close-in ${n}`,
        [
          text("x"),
          text("A", [], L),
          text("Ze", [k], L),
          text(`d${c}`, [k], L),
          text("B", [], L),
          text("y"),
        ],
        P("two-texts-close-in")
      );
      add(
        `L2 two-texts-open-in ${n}`,
        [
          text("x"),
          text("A", [], L),
          text(`${c}Z`, [k], L),
          text("ed", [k], L),
          text("B", [], L),
          text("y"),
        ],
        P("two-texts-open-in")
      );
      add(
        `L2 links-adjacent-close ${n}`,
        [text("x"), text("A", [], [LINK2]), text(`Zed${c}`, [k], L), text("B", [], L), text("y")],
        P("links-adjacent-close")
      );
      add(
        `L2 char-is-next-close ${n}`,
        [text("x"), text("A", [], L), text("Zed", [k], L), text(`${c}B`, [], L), text("y")],
        P("char-is-next-close")
      );
      add(
        `L2 char-is-prev-open ${n}`,
        [text("x"), text(`A${c}`, [], L), text("Zed", [k], L), text("B", [], L), text("y")],
        P("char-is-prev-open")
      );
      for (const k2 of KIND_LIST) {
        add(
          `L2 nested-close-in ${n} ${k2}`,
          [
            text("x"),
            text("A", [k2], L),
            text(`Zed${c}`, [k2, k], L),
            text("B", [k2], L),
            text("y"),
          ],
          P("nested-close-in", { other: k2 })
        );
        add(
          `L2 two-marks-close-in ${n} ${k2}`,
          [text("x"), text("A", [], L), text(`Zed${c}`, [k2, k], L), text("B", [], L), text("y")],
          P("two-marks-close-in", { other: k2 })
        );
        add(
          `L2 touching-close-in ${n} ${k2}`,
          [
            text("x"),
            text("A", [], L),
            text(`Zed${c}`, [k], L),
            text("Mo", [k2], L),
            text("B", [], L),
            text("y"),
          ],
          P("touching-close-in", { other: k2 })
        );
        add(
          `L2 touching-open-in ${n} ${k2}`,
          [
            text("x"),
            text("A", [], L),
            text("Mo", [k2], L),
            text(`${c}Zed`, [k], L),
            text("B", [], L),
            text("y"),
          ],
          P("touching-open-in", { other: k2 })
        );
      }
      for (const block of ["list_item", "blockquote"] as const) {
        add(
          `L2 close-in-continuing ${n} ${block}`,
          [text("x"), text("A", [], L), text(`Zed${c}`, [k], L), text("B", [], L), text("y")],
          P("close-in-continuing", { block }),
          block
        );
      }
    }
  }
  const firsts = ["~a~", "a~", "~a", "*a*", "_a_", "a", "a!", "a\\"];
  for (const c of ["\u0085", "\u000b"]) {
    for (const k1 of KIND_LIST) {
      for (const first of firsts) {
        const P = (variant: string, extra: Tree["params"] = {}): Tree["params"] => ({
          shape: `C3 ${variant}`,
          char: cn(c),
          first: k1,
          firstWords: first,
          ...extra,
        });
        add(
          `C3 chain ${cn(c)} ${k1} ${first}`,
          [
            text("x"),
            text(first, [k1]),
            text(`${c}b\u{1F469}\u200d\u{1F4BB}`, ["E_"]),
            text("c&", ["E*"]),
            text("`d\u{1F600}", ["S_"]),
            text("_e", ["S*"]),
            text("y"),
          ],
          P("chain")
        );
        add(
          `C3 later ${cn(c)} ${k1} ${first}`,
          [text("x"), text(first, [k1]), text(`${c}b`), text("d", ["S*"]), text("y")],
          P("later")
        );
        for (const k2 of KIND_LIST) {
          add(
            `C3 later2 ${cn(c)} ${k1}|${k2} ${first}`,
            [
              text("x"),
              text(first, [k1]),
              text(`${c}b`),
              text("d", [k2]),
              text("e"),
              text("f", [k1]),
              text("y"),
            ],
            P("later2", { second: k2 })
          );
          add(
            `C3 touching ${cn(c)} ${k1}|${k2} ${first}`,
            [text("x"), text(first, [k1]), text(c), text("d", [k2]), text("e", ["S*"]), text("y")],
            P("touching", { second: k2 })
          );
        }
      }
    }
  }
  return trees;
}

if (import.meta.main) {
  const out = process.argv[2];
  if (out === undefined || process.argv.length !== 3) {
    console.error("usage: bun scripts/touching-marks-probe/gen-first-set.ts <out.json>");
    process.exit(2);
  }
  const trees = firstSetTrees();
  writeFileSync(out, JSON.stringify(trees));
  console.log(trees.length);
}
