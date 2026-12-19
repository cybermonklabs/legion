#!/usr/bin/env bun
/**
 * Writes the 1,863 paragraphs of touching and nested strong, emphasis and strikethrough marks, each
 * as its runs and the reading both readers must give back.
 *
 *   bun tests/fixtures/inline-touching-edges.ts <out.json>
 *
 * Run it in packages/proof-editor; `bun run inventories` writes
 * tests/fixtures/inline-touching-edges.json with it, which .gitignore beside this file lists, and
 * tests/inventories.test.ts holds its output to a count and a SHA-256.
 *
 * A tree is {name, block?, runs, reading}: each run is a text and its marks, each mark its type
 * and, for strong and emphasis, the marker it is held with; block is `blockquote` or `list_item`
 * where the paragraph stands in a quote or in a bullet list's one list item. The reading is the
 * paragraph's text and each mark's [from, to) over it in code points, runs of one type joined
 * whatever their markers, ordered by start and then by type. A kind is S* or S_ (strong held with
 * `*` or `_`), E* or E_ (emphasis likewise) or D (strikethrough). The sets, in this order:
 * - Y, 640: two marks of two types, touching or one nested in the other, with an edge character
 *   (none, `!`, U+00A0, a tab, U+1F600 or U+3000) at the start or end of the second mark's words.
 * - Z, 330: a mark whose only text is `*`, `_`, `~`, `**`, a backslash or a backtick, touching
 *   another mark, alone between letters or in a list item, and two list items of mixed markers.
 * - R4, 27: nine paragraphs of marks that differ only in their stored marker, with a space or a
 *   tab in a mark that also holds words, each in a paragraph, a quote and a list item.
 * - R3, 57: chains of three and four touching strong and emphasis marks, and nine paragraphs of
 *   a backslash, a nested mark or U+FEFF at a junction.
 * - R, 742: four touching marks; a literal backslash before a letter at a junction or right before
 *   a run; a symbol outside the Basic Multilingual Plane, a flag or a ZWJ sequence alone between
 *   two runs; a mark nested at the edge of another, whose only character stands beside a joined
 *   run; and U+FEFF at a junction.
 * - A strong over `x`, `y` and a space, held with `*`, `_` and `*`, touching an emphasis over
 *   U+1F600; and five touching marks whose first strong closes after a literal tilde before U+0085.
 * - C4, 44: trees of scripts/touching-marks-probe/gen-u0085-trees.ts, a strong and an emphasis
 *   touching over words of one or two characters, with U+0085 before them, after them or both.
 *   C3, 20: trees of gen-first-set.ts, a mark, U+0085 and two touching marks after it. Each keeps
 *   the name its generator gives it.
 * - Literal `$x$` under strong, touching emphasis held with `_`.
 * It draws no random numbers, so every run writes the same trees in the same order.
 */
import { writeFileSync } from "node:fs";
import { firstSetTrees } from "../../scripts/touching-marks-probe/gen-first-set";
import { u0085Trees } from "../../scripts/touching-marks-probe/gen-u0085-trees";

type Kind = "S*" | "S_" | "E*" | "E_" | "D";
type Block = "blockquote" | "list_item";

interface Mark {
  readonly type: string;
  readonly marker?: string;
}

interface Run {
  readonly text: string;
  readonly marks: readonly Mark[];
}

export interface Tree {
  readonly name: string;
  readonly block?: Block;
  readonly runs: readonly Run[];
  readonly reading: {
    readonly text: string;
    readonly marks: readonly (readonly [string, number, number])[];
  };
}

const KINDS: { readonly [kind in Kind]: Mark } = {
  "S*": { type: "strong", marker: "*" },
  S_: { type: "strong", marker: "_" },
  "E*": { type: "emphasis", marker: "*" },
  E_: { type: "emphasis", marker: "_" },
  D: { type: "strike_through" },
};
const ALL: readonly Kind[] = ["S*", "S_", "E*", "E_", "D"];
const STRONG_AND_EMPHASIS: readonly Kind[] = ["S*", "S_", "E*", "E_"];
const EDGES: readonly (readonly [string, string])[] = [
  ["", ""],
  ["!", "!"],
  ["nbsp", "\u00a0"],
  ["tab", "\t"],
  ["emoji", "\u{1F600}"],
  ["ideo", "\u3000"],
];
const R_EDGES: readonly (readonly [string, string])[] = [
  ["!", "!"],
  ["emoji", "\u{1F600}"],
  ["nbsp", "\u00a0"],
  ["plain", ""],
];
const NEL = "\u0085";

/** A run of text under kinds' marks. */
const t = (text: string, ...kinds: Kind[]): Run => ({
  text,
  marks: kinds.map((kind) => KINDS[kind]),
});

/** Every ordered pair of kinds whose marks are of two types. */
const PAIRS = ALL.flatMap((a) => ALL.filter((b) => b[0] !== a[0]).map((b) => [a, b] as const));

/** The reading of runs: their text, and each mark's ranges in code points, one type's runs joined. */
function reading(runs: readonly Run[]): Tree["reading"] {
  const marks: [string, number, number][] = [];
  const open = new Map<string, [string, number, number]>();
  let at = 0;
  for (const run of runs) {
    const types = new Set(run.marks.map((mark) => mark.type));
    for (const type of open.keys()) if (!types.has(type)) open.delete(type);
    for (const type of types) {
      if (open.has(type)) continue;
      const range: [string, number, number] = [type, at, at];
      open.set(type, range);
      marks.push(range);
    }
    at += [...run.text].length;
    for (const range of open.values()) range[2] = at;
  }
  marks.sort((a, b) => a[1] - b[1] || (a[0] < b[0] ? -1 : a[0] > b[0] ? 1 : 0));
  return { text: runs.map((run) => run.text).join(""), marks };
}

/** A node of a tree of the probe generators, as far as probeRuns reads it. */
interface ProbeNode {
  readonly type: string;
  readonly text?: string;
  readonly marks?: readonly {
    readonly type: string;
    readonly attrs?: { readonly marker?: string | null };
  }[];
  readonly content?: readonly ProbeNode[];
}

/** The runs of a tree of the probe generators, which must hold one paragraph of text and no block. */
function probeRuns(tree: {
  readonly name: string;
  readonly block: unknown;
  readonly doc: ProbeNode;
}): Run[] {
  const paragraph = tree.doc.content?.[0];
  if (tree.block !== null || tree.doc.content?.length !== 1 || paragraph?.type !== "paragraph") {
    throw new Error(`${tree.name}: not one paragraph`);
  }
  return (paragraph.content ?? []).map(({ type, text, marks = [] }) => {
    if (type !== "text" || text === undefined)
      throw new Error(`${tree.name}: a ${type} in the paragraph`);
    return {
      text,
      marks: marks.map(({ type, attrs }) =>
        attrs?.marker ? { type, marker: attrs.marker } : { type }
      ),
    };
  });
}

/** The nine paragraphs of R4 by their number, each run its text and kinds. */
const R4: readonly (readonly [number, readonly (readonly [string, ...Kind[]])[]])[] = [
  [108, [["x", "S_", "E*"], ["More", "S_", "E_"], ["\t", "E_"], ["d"]]],
  [
    218,
    [
      ["x", "S*", "E*"],
      ["Zed", "S*", "E_"],
      [" ", "E_"],
    ],
  ],
  [
    228,
    [
      ["d", "E*"],
      ["More", "S_", "E_"],
      ["d", "S*", "E*"],
      ["\t", "E*"],
    ],
  ],
  [
    621,
    [
      ["More", "E_"],
      ["d", "S*", "E*"],
      ["d", "S_", "E_"],
      [" ", "E_"],
    ],
  ],
  [
    1626,
    [
      ["More", "S_", "E*"],
      ["!", "S*", "E*"],
      ["d", "S*", "E_"],
      ["\t", "E_"],
    ],
  ],
  [
    1752,
    [
      ["More", "S*", "E*"],
      ["d", "S_", "E_"],
      ["\t", "E_"],
      ["x", "S_", "E*"],
    ],
  ],
  [
    1788,
    [
      ["d", "S_"],
      ["Zed", "S*", "E_"],
      ["More", "S*", "E*"],
      ["\t", "E*"],
    ],
  ],
  [
    1809,
    [
      ["!", "S*"],
      ["d", "S_"],
      ["\t", "S_", "E*"],
      ["More", "E_"],
    ],
  ],
  [
    1941,
    [
      ["x", "E*"],
      ["Zed", "S_", "E*"],
      ["More", "S*", "E_"],
      ["\t", "E_"],
    ],
  ],
];

/** The trees of gen-u0085-trees.ts that C4 holds: the U+0085 trees of a strong and an emphasis,
 *  by the markers of the first and the second mark, each set of words and the sides it keeps. */
const C4: { readonly [markers: string]: readonly (readonly [string, readonly string[]])[] } = {
  "**": [
    ["d|e", ["before", "after", "both"]],
    ["d|ef", ["before", "both"]],
    ["de|f", ["after", "both"]],
  ],
  "*_": [
    ["d|e", ["after", "both"]],
    ["d|ef", ["both"]],
    ["de|f", ["after", "both"]],
  ],
  "_*": [
    ["d|e", ["before", "both"]],
    ["d|ef", ["before", "both"]],
    ["de|f", ["both"]],
  ],
  __: [
    ["d|e", ["after", "both"]],
    ["d|ef", ["both"]],
    ["de|f", ["after", "both"]],
  ],
};
const C4_PAIRS: readonly (readonly [Kind, Kind])[] = [
  ["S*", "E*"],
  ["S*", "E_"],
  ["E*", "S*"],
  ["E*", "S_"],
  ["S_", "E*"],
  ["S_", "E_"],
  ["E_", "S*"],
  ["E_", "S_"],
];

/** The `C3 touching U+0085` trees of gen-first-set.ts that C3 holds: kinds and the first word. */
const C3: readonly string[] = [
  "S*|E* a~",
  "S*|E* ~a",
  "S*|E_ ~a",
  "S*|E* a",
  "S*|E_ a",
  "S_|E* ~a",
  "S_|E_ ~a",
  "S_|E* a",
  "S_|E_ a",
  "E*|E* a~",
  "E*|E* ~a",
  "E*|E_ ~a",
  "E*|E* a",
  "E*|E_ a",
  "E_|E* ~a",
  "E_|E_ ~a",
  "E_|E* a",
  "E_|E_ a",
  "D|E* a",
  "D|E_ a",
];

export function inlineTouchingEdges(): Tree[] {
  const trees: Tree[] = [];
  const add = (name: string, runs: readonly Run[], block?: Block) =>
    trees.push({ name, ...(block === undefined ? {} : { block }), runs, reading: reading(runs) });

  for (const [a, b] of PAIRS) {
    for (const [en, e] of EDGES) {
      const edge = en || "plain";
      add(`Y ${a}|${b} touching, ${edge} leads the second`, [
        t("x"),
        t("Zed", a),
        t(`${e}Mid`, b),
        t("y"),
      ]);
      add(`Y ${a}|${b} touching, ${edge} ends the first`, [
        t("x"),
        t(`Zed${e}`, a),
        t("Mid", b),
        t("y"),
      ]);
      add(`Y ${a}>${b} nested at the start, ${edge} leads the outer`, [
        t("Zed"),
        t(`${e}Mid`, a, b),
        t("End", a),
        t("y"),
      ]);
      add(`Y ${a}>${b} nested at the end, ${edge} leads the outer`, [
        t("Zed"),
        t(`${e}Beg`, a),
        t("Mid", a, b),
        t("y"),
      ]);
      add(`Y ${a}>${b} nested, ${edge} leads the inner`, [
        t("Zed"),
        t("Beg", a),
        t(`${e}Mid`, a, b),
        t("End", a),
        t("y"),
      ]);
      if (!e) continue;
      add(`Y ${a}>${b} outer opens on ${en} alone, inner over the rest`, [
        t("Zed"),
        t(e, a),
        t("Mid", a, b),
        t("y"),
      ]);
      add(`Y ${a}>${b} inner over the start, outer ends on ${en} alone`, [
        t("Zed"),
        t("Mid", a, b),
        t(e, a),
        t("y"),
      ]);
    }
  }

  for (const [a, b] of PAIRS) {
    for (const literal of ["*", "_", "~", "**", "\\", "`"]) {
      const quoted = JSON.stringify(literal);
      add(`Z ${a} over ${quoted} then ${b} over Mid`, [t("x"), t(literal, a), t("Mid", b), t("y")]);
      add(`Z ${a} over Zed then ${b} over ${quoted}`, [t("x"), t("Zed", a), t(literal, b), t("y")]);
      add(
        `Z ${a} over ${quoted} then ${b} over Mid, in a list item`,
        [t(literal, a), t("Mid", b)],
        "list_item"
      );
    }
  }
  for (const a of ALL) {
    for (const literal of ["*", "_", "~", "**"]) {
      const quoted = JSON.stringify(literal);
      add(`Z ${a} over ${quoted} alone between letters`, [t("a"), t(literal, a), t("b")]);
      add(`Z ${a} over ${quoted} alone, a list item's only text`, [t(literal, a)], "list_item");
    }
  }
  add(
    "Z sweep row 1, list item",
    [t(" ", "E*"), t("a_b", "S_", "E_"), t("*", "S*", "E*"), t("Zed", "E*")],
    "list_item"
  );
  add(
    "Z sweep row 3, list item",
    [t("__", "S*"), t(" ", "S_", "E_"), t("a_b", "S_"), t("*", "S_", "E_")],
    "list_item"
  );

  for (const [number, spec] of R4) {
    const runs = spec.map(([text, ...kinds]) => t(text, ...kinds));
    add(`R4 boundary ${number} in a paragraph`, runs);
    add(`R4 boundary ${number} in a quote`, runs, "blockquote");
    add(`R4 boundary ${number} in a list item`, runs, "list_item");
  }

  for (const words of [
    ["Zed", "Mid", "Fo"],
    ["Zed", "Mid", "Fo", "Ba"],
  ]) {
    for (const types of ["SE", "ES"]) {
      for (let markers = 0; markers < 2 ** words.length; markers++) {
        const kinds = words.map(
          (_, at) =>
            `${types[at % 2]}${(markers >> (words.length - 1 - at)) & 1 ? "_" : "*"}` as Kind
        );
        add(`R3 review chain ${kinds.join("|")}`, [
          t("x"),
          ...words.map((word, at) => t(word, kinds[at])),
          t("y"),
        ]);
      }
    }
  }
  add("R3 review backslash S*|E*, first ends \\q, ! leads the second", [
    t("x"),
    t("Zed\\q", "S*"),
    t("!Mid", "E*"),
    t("y"),
  ]);
  add("R3 review backslash plain x\\a then S* led by !", [t("x\\a"), t("!b", "S*"), t(" y")]);
  add("R3 review backslash ~ then D over \\ and U+FEFF", [t("~"), t("\\\ufeff", "D"), t("z")]);
  add("R3 review backslash plain x\\a then S* led by U+1F600", [
    t("x\\a"),
    t("\u{1F600}b", "S*"),
    t(" y"),
  ]);
  add("R3 review backslash S* ending ! then plain \\q", [t("x "), t("b!", "S*"), t("\\qy")]);
  add("R3 review nested S* ending U+1F600, then E* over [S_ b, Mid]", [
    t("x"),
    t("Zed\u{1F600}", "S*"),
    t("b", "E*", "S_"),
    t("Mid", "E*"),
    t("y"),
  ]);
  add("R3 review nested E* over [Mid, S_ b], then S* Zed", [
    t("x"),
    t("Mid", "E*"),
    t("b", "E*", "S_"),
    t("Zed", "S*"),
    t("y"),
  ]);
  add("R3 review nested S* over Zed U+1F600 b, E* over b Mid", [
    t("x"),
    t("Zed\u{1F600}", "S*"),
    t("b", "S*", "E*"),
    t("Mid", "E*"),
    t("y"),
  ]);
  add("R3 review feff S* ending U+1F600, then E* led by U+FEFF", [
    t("x"),
    t("Zed\u{1F600}", "S*"),
    t("\ufeffMid", "E*"),
    t("y"),
  ]);

  for (const a of STRONG_AND_EMPHASIS) {
    for (const b of STRONG_AND_EMPHASIS) {
      for (const c of STRONG_AND_EMPHASIS) {
        for (const d of STRONG_AND_EMPHASIS) {
          if (a[0] === b[0] || b[0] === c[0] || c[0] === d[0]) continue;
          add(`R four ${a}|${b}|${c}|${d}`, [
            t("x"),
            t("Zed", a),
            t("Mid", b),
            t("Fo", c),
            t("Ba", d),
            t("y"),
          ]);
        }
      }
    }
  }
  for (const [a, b] of PAIRS) {
    for (const [en, e] of R_EDGES) {
      add(`R backslash ${a}|${b}, first ends \\q, ${en} leads the second`, [
        t("x"),
        t("Zed\\q", a),
        t(`${e}Mid`, b),
        t("y"),
      ]);
      add(`R backslash ${a}|${b}, ${en} ends the first, second ends \\q`, [
        t("x"),
        t(`Zed${e}`, a),
        t("Mid\\q", b),
        t("y"),
      ]);
    }
  }
  for (const a of ALL) {
    for (const [en, e] of R_EDGES.filter(([, e]) => e)) {
      add(`R backslash plain x\\a then ${a} led by ${en}`, [t("x\\a"), t(`${e}b`, a), t(" y")]);
      add(`R backslash ${a} ending ${en} then plain \\q`, [t("x "), t(`b${e}`, a), t("\\qy")]);
    }
  }
  const symbols = [
    ["U+1F600", "\u{1F600}"],
    ["U+1D11E", "\u{1D11E}"],
    ["flag", "\u{1F1EB}\u{1F1F7}"],
    ["ZWJ", "\u{1F469}\u200d\u{1F4BB}"],
  ];
  for (const [name, symbol] of symbols) {
    for (const a of ALL) {
      for (const b of ALL) {
        for (const [en, e] of R_EDGES.slice(0, 2)) {
          add(`R alone ${name} between ${a} and ${b}, ${en} at both inner edges`, [
            t("x"),
            t(`a${e}`, a),
            t(symbol),
            t(`${e}b`, b),
            t("y"),
          ]);
        }
      }
    }
  }
  for (const a of STRONG_AND_EMPHASIS) {
    for (const b of STRONG_AND_EMPHASIS) {
      for (const c of STRONG_AND_EMPHASIS.filter((c) => c[0] !== b[0])) {
        for (const [en, e] of R_EDGES) {
          add(`R nested ${a} ending ${en}, then ${b} over [${c} b, Mid]`, [
            t("x"),
            t(`Zed${e}`, a),
            t("b", b, c),
            t("Mid", b),
            t("y"),
          ]);
          add(`R nested ${b} over [Mid, ${c} b], then ${a} led by ${en}`, [
            t("x"),
            t("Mid", b),
            t("b", b, c),
            t(`${e}Zed`, a),
            t("y"),
          ]);
        }
      }
    }
  }
  for (const [a, b] of PAIRS) {
    for (const [en, e] of [
      ["emoji", "\u{1F600}"],
      ["!", "!"],
      ["letter", "d"],
    ]) {
      add(`R feff ${a} ending ${en}, then ${b} led by U+FEFF`, [
        t("x"),
        t(`Ze${e}`, a),
        t("\ufeffMid", b),
        t("y"),
      ]);
      add(`R feff ${a} ending U+FEFF, then ${b} led by ${en}`, [
        t("x"),
        t("Zed\ufeff", a),
        t(`${e}Mid`, b),
        t("y"),
      ]);
    }
  }

  add("S* x, S_ y, S* over a space, then E* over U+1F600", [
    t("x", "S*"),
    t("y", "S_"),
    t(" ", "S*"),
    t("\u{1F600}", "E*"),
  ]);
  add("chain5 430 (0, 3, 2, 1, 0)", [
    t("x"),
    t("~a~", "S*"),
    t(`${NEL}b\u{1F469}\u200d\u{1F4BB}`, "E_"),
    t("c&", "E*"),
    t("`d\u{1F600}", "S_"),
    t("_e", "S*"),
    t("y"),
  ]);

  const u0085 = new Map(u0085Trees().map((tree) => [tree.name, tree]));
  for (const [first, second] of C4_PAIRS) {
    for (const [words, sides] of C4[`${first[1]}${second[1]}`] ?? []) {
      for (const side of sides) {
        const name = `C4 ${side} NEL ${first}|${second} ${words}`;
        const tree = u0085.get(name);
        if (tree === undefined) throw new Error(`gen-u0085-trees.ts writes no tree ${name}`);
        add(name, probeRuns(tree));
      }
    }
  }
  const firstSet = new Map(firstSetTrees().map((tree) => [tree.name, tree]));
  for (const kindsAndWord of C3) {
    const name = `C3 touching U+0085 ${kindsAndWord}`;
    const tree = firstSet.get(name);
    if (tree === undefined) throw new Error(`gen-first-set.ts writes no tree ${name}`);
    add(name, probeRuns(tree));
  }

  add("literal $x$ under strong, touching emphasis held with _", [t("$x$", "S*"), t("e", "E_")]);
  return trees.slice(0, -1);
}

if (import.meta.main) {
  const out = process.argv[2];
  if (out === undefined || process.argv.length !== 3) {
    console.error("usage: bun tests/fixtures/inline-touching-edges.ts <out.json>");
    process.exit(2);
  }
  const trees = inlineTouchingEdges();
  writeFileSync(out, JSON.stringify(trees));
  console.log(trees.length);
}
