// probe-trees.ts - the review's probe trees of marks beside U+000B and U+0085, rebuilt.
//
// Three fixed enumerations, with no random numbers, each in its order: the 482 link trees (a
// strong, emphasis or strikethrough mark opening or closing on U+000B or U+0085 inside or at the
// edge of a link), the 1,050 two-mark trees (two touching marks of every pair of kinds over word
// pairs where one or both words are one character, U+0085 or U+000B before them, after them or
// both) and the 2,231 trees of the first targeted set (a symbol outside the Basic Multilingual
// Plane alone between two runs, marks closing or opening on U+000B or U+0085 in and around a link,
// and chains after a mark beside either character). They are the trees of the review artifacts
// reviewer-round5-link-trees-3c2208a5 and reviewer-round5-u0085-two-mark-trees-3c2208a5, whose
// generators these are, so the run needs no copy of the artifacts.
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
  const add = (name: string, runs: (JSONNode | null)[], block: string | null = null) => {
    if (runs.some((node) => node === null)) return;
    const kept = (runs as JSONNode[]).filter((node) => node.text !== "");
    let paragraph: JSONNode = { type: "paragraph", content: kept };
    if (block === "list_item") {
      paragraph = { type: "bullet_list", content: [{ type: "list_item", content: [paragraph] }] };
    }
    if (block === "blockquote") paragraph = { type: "blockquote", content: [paragraph] };
    trees.push({ name, doc: { type: "doc", content: [paragraph] } });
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
  const { trees, add } = collector();
  const pairs = [
    ["d", "e"],
    ["d", "ef"],
    ["de", "f"],
    ["d", "!"],
    ["!", "e"],
    ["d", "\u{1F600}"],
    ["\u{1F600}", "e"],
  ];
  for (const c of ["\u0085", "\u000b"]) {
    for (const k1 of ORDER) {
      for (const k2 of ORDER) {
        for (const [w1 = "", w2 = ""] of pairs) {
          const n = `${charName(c)} ${k1}|${k2} ${w1}|${w2}`;
          add(`C4 before ${n}`, [run(`x${c}`), run(w1, [k1]), run(w2, [k2]), run("y")]);
          add(`C4 after ${n}`, [run("x"), run(w1, [k1]), run(w2, [k2]), run(`${c}y`)]);
          add(`C4 both ${n}`, [run(`x${c}`), run(w1, [k1]), run(w2, [k2]), run(`${c}y`)]);
        }
      }
    }
  }
  return trees;
}

/** U+ notation of each code point of `text`, as the first set's names write it. */
const points = (text: string) =>
  [...text]
    .map((char) => `U+${(char.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0")}`)
    .join("");

export function firstSetTrees(): ProbeTree[] {
  const { trees, add } = collector();
  const kinds = Object.keys(KINDS);
  const astral = ["\u{1D11E}", "\u{1F600}", "\u{10400}", "\u{1FFFE}", "\u{10FFFF}", "\u{20000}"];
  const words = [
    ["a!", "!b"],
    ["a", "b"],
    ["a!", "b"],
    ["a", "!b"],
    ["a\u00a0", "\u00a0b"],
  ];
  for (const k1 of kinds) {
    for (const k2 of kinds) {
      for (const c of astral) {
        for (const [w1 = "", w2 = ""] of words) {
          add(`R3 ${k1}|${k2} ${points(c)} ${points(w1)}|${points(w2)}`, [
            run("x"),
            run(w1, [k1]),
            run(c),
            run(w2, [k2]),
            run("y"),
          ]);
        }
      }
    }
  }
  for (const k1 of kinds) {
    for (const k2 of kinds) {
      for (const k3 of kinds) {
        add(`R3c ${k1}|${k2}|${k3}`, [
          run("x"),
          run("a!", [k1]),
          run("\u{1D11E}"),
          run("!b!", [k2]),
          run("\u{1F600}"),
          run("!c", [k3]),
          run("y"),
        ]);
      }
    }
  }
  for (const outer of kinds) {
    for (const k1 of kinds) {
      for (const k2 of kinds) {
        add(`R3n ${outer}/${k1}|${k2}`, [
          run("x"),
          run("p", [outer]),
          run("a!", [outer, k1]),
          run("\u{1D11E}", [outer]),
          run("!b", [outer, k2]),
          run("q", [outer]),
          run("y"),
        ]);
      }
    }
  }
  for (const c of ["\u000b", "\u0085"]) {
    for (const k of kinds) {
      const n = `${k} ${points(c)}`;
      const L = [LINK];
      add(`L2 close-in-continuing ${n}`, [
        run("x"),
        run("A", [], L),
        run(`Zed${c}`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L2 open-in-continuing ${n}`, [
        run("x"),
        run("A", [], L),
        run(`${c}Zed`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L2 both-in-continuing ${n}`, [
        run("x"),
        run("A", [], L),
        run(`${c}Zed${c}`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L2 exact-close ${n}`, [run("x"), run(`Zed${c}`, [k], L), run("y")]);
      add(`L2 exact-open ${n}`, [run("x"), run(`${c}Zed`, [k], L), run("y")]);
      add(`L2 start-close-continuing ${n}`, [
        run("x"),
        run(`Zed${c}`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L2 open-end ${n}`, [run("x"), run("A", [], L), run(`${c}Zed`, [k], L), run("y")]);
      add(`L2 close-end ${n}`, [run("x"), run("A", [], L), run(`Zed${c}`, [k], L), run("y")]);
      add(`L2 start-open-continuing ${n}`, [
        run("x"),
        run(`${c}Zed`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L2 from-before-close-in ${n}`, [
        run("x"),
        run("p", [k]),
        run(`Zed${c}`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L2 open-in-past-end ${n}`, [
        run("x"),
        run("A", [], L),
        run(`${c}Zed`, [k], L),
        run("q", [k]),
        run("y"),
      ]);
      add(`L2 two-texts-close-in ${n}`, [
        run("x"),
        run("A", [], L),
        run("Ze", [k], L),
        run(`d${c}`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L2 two-texts-open-in ${n}`, [
        run("x"),
        run("A", [], L),
        run(`${c}Z`, [k], L),
        run("ed", [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L2 links-adjacent-close ${n}`, [
        run("x"),
        run("A", [], [LINK2]),
        run(`Zed${c}`, [k], L),
        run("B", [], L),
        run("y"),
      ]);
      add(`L2 char-is-next-close ${n}`, [
        run("x"),
        run("A", [], L),
        run("Zed", [k], L),
        run(`${c}B`, [], L),
        run("y"),
      ]);
      add(`L2 char-is-prev-open ${n}`, [
        run("x"),
        run(`A${c}`, [], L),
        run("Zed", [k], L),
        run("B", [], L),
        run("y"),
      ]);
      for (const k2 of kinds) {
        add(`L2 nested-close-in ${n} ${k2}`, [
          run("x"),
          run("A", [k2], L),
          run(`Zed${c}`, [k2, k], L),
          run("B", [k2], L),
          run("y"),
        ]);
        add(`L2 two-marks-close-in ${n} ${k2}`, [
          run("x"),
          run("A", [], L),
          run(`Zed${c}`, [k2, k], L),
          run("B", [], L),
          run("y"),
        ]);
        add(`L2 touching-close-in ${n} ${k2}`, [
          run("x"),
          run("A", [], L),
          run(`Zed${c}`, [k], L),
          run("Mo", [k2], L),
          run("B", [], L),
          run("y"),
        ]);
        add(`L2 touching-open-in ${n} ${k2}`, [
          run("x"),
          run("A", [], L),
          run("Mo", [k2], L),
          run(`${c}Zed`, [k], L),
          run("B", [], L),
          run("y"),
        ]);
      }
      for (const block of ["list_item", "blockquote"]) {
        add(
          `L2 close-in-continuing ${n} ${block}`,
          [run("x"), run("A", [], L), run(`Zed${c}`, [k], L), run("B", [], L), run("y")],
          block
        );
      }
    }
  }
  const firsts = ["~a~", "a~", "~a", "*a*", "_a_", "a", "a!", "a\\"];
  for (const c of ["\u0085", "\u000b"]) {
    for (const k1 of kinds) {
      for (const first of firsts) {
        const n = `${points(c)} ${k1} ${first}`;
        add(`C3 chain ${n}`, [
          run("x"),
          run(first, [k1]),
          run(`${c}b\u{1F469}\u200d\u{1F4BB}`, ["E_"]),
          run("c&", ["E*"]),
          run("`d\u{1F600}", ["S_"]),
          run("_e", ["S*"]),
          run("y"),
        ]);
        add(`C3 later ${n}`, [
          run("x"),
          run(first, [k1]),
          run(`${c}b`),
          run("d", ["S*"]),
          run("y"),
        ]);
        for (const k2 of kinds) {
          const m = `${points(c)} ${k1}|${k2} ${first}`;
          add(`C3 later2 ${m}`, [
            run("x"),
            run(first, [k1]),
            run(`${c}b`),
            run("d", [k2]),
            run("e"),
            run("f", [k1]),
            run("y"),
          ]);
          add(`C3 touching ${m}`, [
            run("x"),
            run(first, [k1]),
            run(c),
            run("d", [k2]),
            run("e", ["S*"]),
            run("y"),
          ]);
        }
      }
    }
  }
  return trees;
}
