#!/usr/bin/env bun
/**
 * Writes the 24,058 probe trees of touching and nested strong, emphasis and strikethrough marks.
 *
 *   bun scripts/touching-marks-probe/gen-trees.ts <out.json>
 *
 * Run it in packages/proof-editor.
 *
 * Each entry is {name, block, doc, params}: the tree's name, the block its paragraph stands in
 * (null, "list_item" or "blockquote"), the paragraph as a ProseMirror document's JSON (the shape
 * documentFromJSON and pmdoc's FromJSON take), and the shape parameters that produced it.
 *
 * Mark kinds: S* strong held with `*`, S_ strong held with `_`, E* and E_ emphasis likewise, D
 * strikethrough. A text node may carry at most one strong and one emphasis; a combination that
 * would hold two is dropped (its random draws are still made, so the sequence is fixed). The
 * random shapes draw from `PythonRandom(8766)`, which makes the draws of CPython's
 * `random.Random(8766)`, so these are the trees the counts in docs/touching-marks-probe.md were
 * measured over. The draws happen in the order below; changing the order changes every tree after
 * it.
 *
 * The output path is required, so that 12 MB of trees never land in the working copy by default.
 */
import { writeFileSync } from "node:fs";
import type { Block } from "./probe-files";

/**
 * The draws of CPython's `random.Random` (Lib/random.py over Modules/_randommodule.c) for the
 * methods this script calls: a Mersenne Twister MT19937 keyed by `init_by_array`.
 */
class PythonRandom {
  private readonly mt = new Uint32Array(624);
  private index = 624;

  /** `random.Random(seed)` for an integer seed below 2**32, which CPython keys as one 32-bit word. */
  constructor(seed: number) {
    if (!Number.isInteger(seed) || seed < 0 || seed >= 2 ** 32) throw new Error(`seed ${seed}`);
    const mt = this.mt;
    // init_genrand(19650218). A Uint32Array element keeps its value modulo 2**32, as C's
    // uint32_t arithmetic does.
    mt[0] = 19650218;
    for (let i = 1; i < 624; i++) {
      const prev = mt[i - 1];
      mt[i] = Math.imul(1812433253, prev ^ (prev >>> 30)) + i;
    }
    // init_by_array([seed]): with a key of one word, the key index j is 0 at every step.
    let i = 1;
    for (let k = 624; k > 0; k--) {
      const prev = mt[i - 1];
      mt[i] = (mt[i] ^ Math.imul(prev ^ (prev >>> 30), 1664525)) + seed;
      i++;
      if (i >= 624) {
        mt[0] = mt[623];
        i = 1;
      }
    }
    for (let k = 623; k > 0; k--) {
      const prev = mt[i - 1];
      mt[i] = (mt[i] ^ Math.imul(prev ^ (prev >>> 30), 1566083941)) - i;
      i++;
      if (i >= 624) {
        mt[0] = mt[623];
        i = 1;
      }
    }
    mt[0] = 0x80000000;
  }

  /** genrand_uint32: the next tempered 32-bit word. */
  private next(): number {
    const mt = this.mt;
    if (this.index >= 624) {
      for (let k = 0; k < 624; k++) {
        const y = (mt[k] & 0x80000000) | (mt[(k + 1) % 624] & 0x7fffffff);
        mt[k] = mt[(k + 397) % 624] ^ (y >>> 1) ^ (y & 1 ? 0x9908b0df : 0);
      }
      this.index = 0;
    }
    let y = mt[this.index++];
    y ^= y >>> 11;
    y ^= (y << 7) & 0x9d2c5680;
    y ^= (y << 15) & 0xefc60000;
    y ^= y >>> 18;
    return y >>> 0;
  }

  /** `random()`: 53 bits from two words, the first's top 27 bits and the second's top 26. */
  random(): number {
    const a = this.next() >>> 5;
    const b = this.next() >>> 6;
    return (a * 67108864 + b) * (1 / 9007199254740992);
  }

  /**
   * `_randbelow_with_getrandbits(n)` for 0 < n < 2**32: `getrandbits(n.bit_length())`, the top
   * bits of one word, drawn again until it is below n.
   */
  private below(n: number): number {
    if (n < 1) throw new Error(`no draw below ${n}`);
    const shift = Math.clz32(n);
    let r = this.next() >>> shift;
    while (r >= n) r = this.next() >>> shift;
    return r;
  }

  /** `choice(seq)`. */
  choice<T>(seq: readonly T[]): T {
    return seq[this.below(seq.length)];
  }

  /** `randint(a, b)`, which is `randrange(a, b + 1)`. */
  randint(a: number, b: number): number {
    return a + this.below(b - a + 1);
  }
}

type Kind = "S*" | "S_" | "E*" | "E_" | "D";

interface Mark {
  readonly type: string;
  readonly attrs?: { readonly [name: string]: string | null };
}

interface Inline {
  readonly type: string;
  readonly text?: string;
  readonly marks?: readonly Mark[];
  readonly attrs?: { readonly isInline: boolean };
}

interface BlockNode {
  readonly type: string;
  readonly content: readonly (BlockNode | Inline)[];
}

interface Tree {
  readonly name: string;
  readonly block: Block;
  readonly doc: { readonly type: "doc"; readonly content: readonly BlockNode[] };
  readonly params: { readonly [name: string]: string | number | readonly string[] };
}

const KINDS: { readonly [kind in Kind]: Mark } = {
  "S*": { type: "strong", attrs: { marker: "*" } },
  S_: { type: "strong", attrs: { marker: "_" } },
  "E*": { type: "emphasis", attrs: { marker: "*" } },
  E_: { type: "emphasis", attrs: { marker: "_" } },
  D: { type: "strike_through" },
};
const KIND_LIST: readonly Kind[] = ["S*", "S_", "E*", "E_", "D"];
// Junction characters: none, a letter, punctuation, U+00A0, tab, U+3000, U+FEFF, U+0085, U+000B,
// U+1F600, a ZWJ sequence, the delimiter characters, a backslash, a backtick, a digit, U+1D11E,
// `&` and U+2003.
const C: readonly string[] = [
  "",
  "q",
  "!",
  "\u00a0",
  "\t",
  "\u3000",
  "\ufeff",
  "\u0085",
  "\u000b",
  "\u{1F600}",
  "\u{1F469}\u200d\u{1F4BB}",
  "*",
  "_",
  "~",
  "\\",
  "`",
  "7",
  "\u{1D11E}",
  "&",
  "\u2003",
];
// The order the schema keeps a text node's marks in.
const ORDER: { readonly [type: string]: number } = {
  link: 0,
  emphasis: 1,
  strong: 2,
  inlineCode: 3,
  strike_through: 4,
};
const LINK: Mark = { type: "link", attrs: { href: "http://e.x", title: null } };
const CODE: Mark = { type: "inlineCode" };
const HARD_BREAK: Inline = { type: "hardbreak", attrs: { isInline: false } };

function byOrder(a: Mark, b: Mark): number {
  return (ORDER[a.type] ?? 0) - (ORDER[b.type] ?? 0);
}

/** The schema marks of kinds, in schema order, or null where two share a type. */
function mk(kinds: readonly Kind[]): Mark[] | null {
  const marks = kinds.map((kind) => KINDS[kind]);
  if (new Set(marks.map((mark) => mark.type)).size !== marks.length) return null;
  return marks.sort(byOrder);
}

/** A text node of t under kinds and the extra marks (link, inline code), or null. */
function text(t: string, kinds: readonly Kind[] = [], extra: readonly Mark[] = []): Inline | null {
  const marks = mk(kinds);
  if (marks === null) return null;
  const all = [...extra, ...marks].sort(byOrder);
  return all.length > 0 ? { type: "text", text: t, marks: all } : { type: "text", text: t };
}

/** A paragraph of nodes, empty texts left out, in block where one is given. */
function para(nodes: readonly Inline[], block: Block): BlockNode {
  const p: BlockNode = {
    type: "paragraph",
    content: nodes.filter((node) => node.type !== "text" || node.text !== ""),
  };
  if (block === "list_item") {
    return { type: "bullet_list", content: [{ type: "list_item", content: [p] }] };
  }
  if (block === "blockquote") return { type: "blockquote", content: [p] };
  return p;
}

/** A junction character's name: its code points, or `none`. */
function cn(c: string): string {
  if (c === "") return "none";
  return [...c]
    .map((ch) => `U+${(ch.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0")}`)
    .join("");
}

/** A list of names as Python prints a list of strings, the form the tree names were made in. */
function pyList(names: readonly string[]): string {
  return `[${names.map((name) => `'${name}'`).join(", ")}]`;
}

function generate(): Tree[] {
  const trees: Tree[] = [];
  const add = (
    name: string,
    nodes: readonly (Inline | null)[],
    params: Tree["params"],
    block: Block = null
  ): void => {
    const kept = nodes.filter((node): node is Inline => node !== null);
    if (kept.length !== nodes.length) return;
    trees.push({ name, block, doc: { type: "doc", content: [para(kept, block)] }, params });
  };

  // A: x, first mark over Zed+c1, second over c2+Mid, y; every pair of kinds and characters.
  for (const k1 of KIND_LIST) {
    for (const k2 of KIND_LIST) {
      for (const c1 of C) {
        for (const c2 of C) {
          add(
            `A ${k1}|${k2} ${cn(c1)}|${cn(c2)}`,
            [text("x"), text(`Zed${c1}`, [k1]), text(`${c2}Mid`, [k2]), text("y")],
            { shape: "A", first: k1, second: k2, ends: c1, leads: c2 }
          );
        }
      }
    }
  }
  const rnd = new PythonRandom(8766);
  // A': the same with characters o1 and o2 outside the marks, at random.
  for (let n = 0; n < 1500; n++) {
    const k1 = rnd.choice(KIND_LIST);
    const k2 = rnd.choice(KIND_LIST);
    const [c1, c2, o1, o2] = [rnd.choice(C), rnd.choice(C), rnd.choice(C), rnd.choice(C)];
    add(
      `A' ${cn(o1)}[${k1} Zed${cn(c1)}][${k2} ${cn(c2)}Mid]${cn(o2)}`,
      [text(`x${o1}`), text(`Zed${c1}`, [k1]), text(`${c2}Mid`, [k2]), text(`${o2}y`)],
      { shape: "A'", first: k1, second: k2, ends: c1, leads: c2, before: o1, after: o2 }
    );
  }
  // B: three touching marks over a+c0, c1+b+c2, c3+c.
  for (let n = 0; n < 3000; n++) {
    const k = [rnd.choice(KIND_LIST), rnd.choice(KIND_LIST), rnd.choice(KIND_LIST)] as const;
    const c = [rnd.choice(C), rnd.choice(C), rnd.choice(C), rnd.choice(C)] as const;
    add(
      `B ${pyList(k)} ${pyList(c.map(cn))}`,
      [
        text("x"),
        text(`a${c[0]}`, [k[0]]),
        text(`${c[1]}b${c[2]}`, [k[1]]),
        text(`${c[3]}c`, [k[2]]),
        text("y"),
      ],
      { shape: "B", kinds: k, chars: c }
    );
  }
  // B2: three touching marks, the middle one over one character alone.
  const someChar = C.slice(1);
  for (let n = 0; n < 1500; n++) {
    const k = [rnd.choice(KIND_LIST), rnd.choice(KIND_LIST), rnd.choice(KIND_LIST)] as const;
    const c = [rnd.choice(someChar), rnd.choice(someChar), rnd.choice(someChar)] as const;
    add(
      `B2 ${pyList(k)} ${pyList(c.map(cn))}`,
      [
        text("x"),
        text(`a${c[0]}`, [k[0]]),
        text(c[1], [k[1]]),
        text(`${c[2]}c`, [k[2]]),
        text("y"),
      ],
      { shape: "B2", kinds: k, chars: c }
    );
  }
  // C: k2 nested in k1 at the start, the end, the middle, over the start and beyond, or from a
  // character before the outer mark.
  const variants = ["start", "end", "mid", "whole-start", "whole-end"] as const;
  for (let n = 0; n < 4000; n++) {
    const k1 = rnd.choice(KIND_LIST);
    const k2 = rnd.choice(KIND_LIST);
    const c = [rnd.choice(C), rnd.choice(C), rnd.choice(C), rnd.choice(C)] as const;
    const v = rnd.choice(variants);
    let nodes: (Inline | null)[];
    if (v === "start") {
      nodes = [
        text("x"),
        text(`${c[0]}Zed${c[1]}`, [k1, k2]),
        text(`${c[2]}Mid${c[3]}`, [k1]),
        text("y"),
      ];
    } else if (v === "end") {
      nodes = [
        text("x"),
        text(`${c[0]}Zed${c[1]}`, [k1]),
        text(`${c[2]}Mid${c[3]}`, [k1, k2]),
        text("y"),
      ];
    } else if (v === "mid") {
      nodes = [
        text("x"),
        text(`${c[0]}a`, [k1]),
        text(`${c[1]}b${c[2]}`, [k1, k2]),
        text(`c${c[3]}`, [k1]),
        text("y"),
      ];
    } else if (v === "whole-start") {
      nodes = [
        text("x"),
        text(`${c[0]}Zed${c[1]}`, [k1, k2]),
        text(`${c[2]}Mid${c[3]}`, [k1]),
        text(`${c[3]}Q`, k2 !== k1 ? [k2] : []),
        text("y"),
      ];
    } else {
      nodes = [
        text("x"),
        text(c[0], [k2]),
        text(`Zed${c[1]}`, [k1, k2]),
        text(`${c[2]}Mid${c[3]}`, [k1]),
        text("y"),
      ];
    }
    add(`C ${v} ${k1}>${k2} ${pyList(c.map(cn))}`, nodes, {
      shape: "C",
      variant: v,
      outer: k1,
      inner: k2,
      chars: c,
    });
  }
  // D: two touching marks in a context: a link over both or the first, inline code before, after
  // or between, a hard break before or after, a list item or a quote.
  const contexts = [
    "link",
    "code-before",
    "code-after",
    "break-before",
    "break-after",
    "list_item",
    "blockquote",
    "link-partial",
    "code-between",
  ] as const;
  for (let n = 0; n < 3000; n++) {
    const k1 = rnd.choice(KIND_LIST);
    const k2 = rnd.choice(KIND_LIST);
    const c1 = rnd.choice(C);
    const c2 = rnd.choice(C);
    const ctx = rnd.choice(contexts);
    const a = text(`Zed${c1}`, [k1]);
    const b = text(`${c2}Mid`, [k2]);
    let block: Block = null;
    let nodes: (Inline | null)[];
    if (ctx === "link") {
      nodes = [
        text("x "),
        text(`Zed${c1}`, [k1], [LINK]),
        text(`${c2}Mid`, [k2], [LINK]),
        text(" y"),
      ];
    } else if (ctx === "link-partial") {
      nodes = [text("x"), text(`Zed${c1}`, [k1], [LINK]), text(`${c2}Mid`, [k2]), text("y")];
    } else if (ctx === "code-before") {
      nodes = [text("x"), text("co", [], [CODE]), a, b, text("y")];
    } else if (ctx === "code-after") {
      nodes = [text("x"), a, b, text("co", [], [CODE]), text("y")];
    } else if (ctx === "code-between") {
      nodes = [text("x"), a, text("co", [], [CODE]), b, text("y")];
    } else if (ctx === "break-before") {
      nodes = [text("x"), HARD_BREAK, a, b, text("y")];
    } else if (ctx === "break-after") {
      nodes = [text("x"), a, b, HARD_BREAK, text("y")];
    } else {
      nodes = [a, b, text("y")];
      block = ctx;
    }
    add(
      `D ${ctx} ${k1}|${k2} ${cn(c1)}|${cn(c2)}`,
      nodes,
      { shape: "D", context: ctx, first: k1, second: k2, ends: c1, leads: c2 },
      block
    );
  }
  // F: random runs, two to five, each under a random set of kinds (at most one strong and one
  // emphasis), over one to three characters of C or the letters a, b, Z; sometimes plain text
  // before and after; in a paragraph, a list item or a quote.
  const runChars = [...C.slice(1), ..."abZ".repeat(3)];
  const blocks: readonly Block[] = [null, null, null, "list_item", "blockquote"];
  for (let i = 0; i < 6000; i++) {
    const n = rnd.randint(2, 5);
    const nodes: (Inline | null)[] = [];
    if (rnd.random() < 0.5) nodes.push(text(rnd.choice(["x", "x!", "x ", "!"])));
    for (let r = 0; r < n; r++) {
      const ks = KIND_LIST.filter(() => rnd.random() < 0.35);
      const length = rnd.randint(1, 3);
      let t = "";
      for (let m = 0; m < length; m++) t += rnd.choice(runChars);
      nodes.push(text(t, ks));
    }
    if (rnd.random() < 0.5) nodes.push(text(rnd.choice(["y", "!y", " y", "?"])));
    add(`F ${i}`, nodes, { shape: "F", seed: 8766, index: i }, rnd.choice(blocks));
  }
  return trees;
}

const out = process.argv[2];
if (out === undefined || process.argv.length !== 3) {
  console.error("usage: bun scripts/touching-marks-probe/gen-trees.ts <out.json>");
  process.exit(2);
}
const trees = generate();
writeFileSync(out, JSON.stringify(trees));
console.log(trees.length);
