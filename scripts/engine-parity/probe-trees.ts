// probe-trees.ts - the review's probe trees of marks beside U+000B and U+0085.
//
// Three fixed enumerations, with no random numbers, each in its order. The 482 link trees (a
// strong, emphasis or strikethrough mark opening or closing on U+000B or U+0085 inside or at the
// edge of a link) are built here: they are the trees of the review artifact
// reviewer-round5-link-trees-3c2208a5, whose generator this is, so the run needs no copy of it.
// The 1,050 two-mark trees and the first targeted set's 2,231 trees are the touching-marks probe's
// committed inputs (packages/proof-editor/docs/touching-marks-probe.md): twoMarkTrees and
// firstSetTrees take them from that probe's generators, gen-u0085-trees.ts and gen-first-set.ts,
// keeping each tree's name and document.
import { firstSetTrees as firstSet } from "../../packages/proof-editor/scripts/touching-marks-probe/gen-first-set.ts";
import { u0085Trees } from "../../packages/proof-editor/scripts/touching-marks-probe/gen-u0085-trees.ts";
import type { JSONMark, JSONNode } from "./engine.ts";

export interface ProbeTree {
  name: string;
  doc: JSONNode;
}

const KINDS: Record<string, JSONMark> = {
  "S*": { type: "strong", attrs: { marker: "*" } },
  S_: { type: "strong", attrs: { marker: "_" } },
  "E*": { type: "emphasis", attrs: { marker: "*" } },
  E_: { type: "emphasis", attrs: { marker: "_" } },
  D: { type: "strike_through" },
};
const RANK: Record<string, number> = {
  link: 0,
  emphasis: 1,
  strong: 2,
  inlineCode: 3,
  strike_through: 4,
};
const LINK: JSONMark = { type: "link", attrs: { href: "https://e.x", title: null } };
const LINK2: JSONMark = { type: "link", attrs: { href: "https://f.x", title: null } };
const CODE: JSONMark = { type: "inlineCode" };

/** A text run under the kinds' marks and `extra`, or null where two kinds are of one type. */
function run(text: string, kinds: string[] = [], extra: JSONMark[] = []): JSONNode | null {
  const marks = kinds.map((kind) => KINDS[kind] as JSONMark);
  if (new Set(marks.map((mark) => mark.type)).size !== marks.length) return null;
  const all = [...extra, ...marks].sort((a, b) => (RANK[a.type] ?? 0) - (RANK[b.type] ?? 0));
  return all.length > 0 ? { type: "text", text, marks: all } : { type: "text", text };
}

function collector() {
  const trees: ProbeTree[] = [];
  const add = (name: string, runs: (JSONNode | null)[]) => {
    if (runs.some((node) => node === null)) return;
    const kept = (runs as JSONNode[]).filter((node) => node.text !== "");
    trees.push({ name, doc: { type: "doc", content: [{ type: "paragraph", content: kept }] } });
  };
  return { trees, add };
}

const ORDER = ["S*", "E*", "D", "S_", "E_"];
const charName = (char: string) => (char === "\v" ? "VT" : "NEL");

export function linkTrees(): ProbeTree[] {
  const { trees, add } = collector();
  const L = [LINK];
  for (const c of ["\u000b", "\u0085"]) {
    for (const k of ORDER) {
      for (const k2 of ORDER) {
        const n = `${k} ${charName(c)} ${k2}`;
        add(`L3 outer-close ${n}`, [
          run("x"),
          run("A", [k2], L),
          run(`Zed${c}`, [k2, k], L),
          run("B", [k2], L),
          run("y"),
        ]);
        add(`L3 outer-open ${n}`, [
          run("x"),
          run("A", [k2], L),
          run(`${c}Zed`, [k2, k], L),
          run("B", [k2], L),
          run("y"),
        ]);
        add(`L3 prev-other-close ${n}`, [
          run("x"),
          run("A", [], L),
          run("Mo", [k2], L),
          run(`Zed${c}`, [k], L),
          run("B", [], L),
          run("y"),
        ]);
        add(`L3 prev-other-only-close ${n}`, [
          run("x"),
          run("A", [k2], L),
          run(`Zed${c}`, [k], L),
          run("B", [], L),
          run("y"),
        ]);
        add(`L3 k2-before-and-mark-close ${n}`, [
          run("x"),
          run("A", [k2], L),
          run(`Zed${c}`, [k2, k], L),
          run("B", [], L),
          run("y"),
        ]);
        add(`L3 k2-mark-and-after-close ${n}`, [
          run("x"),
          run("A", [], L),
          run(`Zed${c}`, [k2, k], L),
          run("B", [k2], L),
          run("y"),
        ]);
        add(`L3 k2-spans-outside ${n}`, [
          run("x"),
          run("p", [k2]),
          run("A", [k2], L),
          run(`Zed${c}`, [k2, k], L),
          run("B", [k2], L),
          run("q", [k2]),
          run("y"),
        ]);
        add(`L3 close-then-open ${n}`, [
          run("x"),
          run("A", [], L),
          run(`Zed${c}`, [k], L),
          run(`${c}Mo`, [k2], L),
          run("B", [], L),
          run("y"),
        ]);
        add(`L3 k2-after-in-link-close ${n}`, [
          run("x"),
          run("A", [], L),
          run(`Zed${c}`, [k], L),
          run("B", [k2], L),
          run("y"),
        ]);
        add(`L3 k2-outer-open-close ${n}`, [
          run("x"),
          run("A", [k2], L),
          run(`${c}Zed${c}`, [k2, k], L),
          run("B", [k2], L),
          run("y"),
        ]);
      }
    }
  }
  for (const c of ["\u000b", "\u0085"]) {
    for (const k of ORDER) {
      const n = `${k} ${charName(c)}`;
      add(`L3 next-link2-close ${n}`, [
        run("x"),
        run("A", [], L),
        run(`Zed${c}`, [k], L),
        run("B", [], [LINK2]),
        run("y"),
      ]);
      add(`L3 next-code-close ${n}`, [
        run("x"),
        run("A", [], L),
        run(`Zed${c}`, [k], L),
        run("B", [], [LINK, CODE]),
        run("y"),
      ]);
      add(`L3 prev-code-close ${n}`, [
        run("x"),
        run("A", [], [LINK, CODE]),
        run(`Zed${c}`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L3 next-starts-c ${n}`, [
        run("x"),
        run("A", [], L),
        run(`Zed${c}`, [k], L),
        run(`${c}B`, [], L),
        run("y"),
      ]);
      add(`L3 three-in-link ${n}`, [
        run("x"),
        run("A", [], L),
        run(`Zed${c}`, [k], L),
        run("B", [], L),
        run(`Q${c}`, [k], L),
        run("C", [], L),
        run("y"),
      ]);
      add(`L3 close-end-then-text ${n}`, [
        run("x"),
        run("A", [], L),
        run(`Zed${c}`, [k], L),
        run("y z"),
      ]);
      add(`L3 from-before-close-end ${n}`, [
        run("x"),
        run("p", [k]),
        run(`Zed${c}`, [k], L),
        run("y"),
      ]);
      add(`L3 from-before-open-in ${n}`, [
        run("x"),
        run("p", [k]),
        run(`${c}Zed`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L3 open-start-past-end ${n}`, [
        run("x"),
        run(`${c}Zed`, [k], L),
        run("q", [k]),
        run("y"),
      ]);
    }
  }
  return trees;
}

export function twoMarkTrees(): ProbeTree[] {
  return u0085Trees().map(({ name, doc }) => ({ name, doc }));
}

export function firstSetTrees(): ProbeTree[] {
  return firstSet().map(({ name, doc }) => ({ name, doc }));
}
