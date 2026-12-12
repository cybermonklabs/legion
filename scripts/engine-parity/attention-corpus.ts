// Rebuilding the original corpus before projecting it makes its published digest a check on
// both the enumerated domain and the named cases, without committing a 69 MB input file.
import { createHash } from "node:crypto";
import type { JSONNode } from "./engine.ts";

export const ATTENTION_CORPUS_SHA256 =
  "ec218fbced765802e6abdd0771b480dd4a8dc2d6c510922d7e20cf976ac8958b";

export interface AttentionCase {
  id: string;
  family: string;
  projection: JSONNode;
}

const CHARACTERS: [string, string][] = [
  ["a", "a"],
  ["dot", "."],
  ["smile", "\u{1F600}"],
  ["cjk", "\u{20021}"],
  ["aegean", "\u{10100}"],
  ["feff", "\uFEFF"],
  ["nel", "\u0085"],
  ["fdd0", "\uFDD0"],
  ["soh", "\u0001"],
  ["a-fdd0", "a\uFDD0"],
  ["fdd0-a", "\uFDD0a"],
  ["fdd0-nel", "\uFDD0\u0085"],
];
const SMILE = "\u{1F600}";
const AEGEAN = "\u{10100}";
const FEFF = "\uFEFF";
const NEL = "\u0085";
const FDD0 = "\uFDD0";
const SOH = "\u0001";
const CLEF = "\u{1D11E}";
const STRONG = "strong";
const EMPHASIS = "emphasis";
const MARK_CODES: Record<string, string | undefined> = { s: STRONG, e: EMPHASIS, u: undefined };

const mark = (kind: string) => ({ type: kind, attrs: { marker: "*" } });
const text = (value: string, kind?: string): JSONNode =>
  kind === undefined
    ? { type: "text", text: value }
    : { type: "text", text: value, marks: [mark(kind)] };
const formula = (kind?: string): JSONNode =>
  kind === undefined
    ? { type: "math_inline", content: [text("x")] }
    : { type: "math_inline", content: [text("x")], marks: [mark(kind)] };
const paragraph = (...content: JSONNode[]): JSONNode => ({ type: "paragraph", content });
const doc = (...content: JSONNode[]): JSONNode => ({ type: "doc", content });
const apart = (...content: JSONNode[]) => doc(paragraph(formula(), text(" and "), ...content));
const block = (...content: JSONNode[]) => doc(paragraph(...content));
const separate = (...content: JSONNode[]) => doc(paragraph(formula()), paragraph(...content));

const NAMED: [string, string, JSONNode][] = [
  [
    "lossless/noncharacter-after-emphasized-astral-symbol",
    "a noncharacter after an emphasized astral symbol",
    apart(text(SMILE, EMPHASIS), text(`${FDD0} end`)),
  ],
  [
    "lossless/c0-control-after-emphasized-astral-symbol",
    "a C0 control after an emphasized astral symbol",
    apart(text(SMILE, EMPHASIS), text(`${SOH} end`)),
  ],
  [
    "lossless/c1-control-past-letter-reference",
    "a C1 control past a letter's reference beside a fused run",
    apart(text("a", STRONG), text(NEL, EMPHASIS)),
  ],
  [
    "lossless/formula-reference-before-lossy-component",
    "a strong formula, emphasized e, ' and ', emphasized astral symbol, then U+FDD0 and ' end'",
    block(
      formula(STRONG),
      text("e", EMPHASIS),
      text(" and "),
      text(SMILE, EMPHASIS),
      text(`${FDD0} end`)
    ),
  ],
  [
    "lossless/formula-reference-after-lossy-component",
    "the reverse order: the component that would lose its character first, the strong formula last",
    block(text(SMILE, EMPHASIS), text(`${FDD0} and `), text("e", EMPHASIS), formula(STRONG)),
  ],
  [
    "lossless/first-edge-keeps-reference",
    "a text's first edge beside a formula's run, its last edge unnameable",
    block(formula(STRONG), text("e", EMPHASIS), text(`x${FDD0}`), text(SMILE, EMPHASIS)),
  ],
  [
    "lossless/last-edge-keeps-reference",
    "a text's last edge beside a formula's run, its first edge unnameable",
    block(text(SMILE, EMPHASIS), text(`${FDD0}x`), text("e", EMPHASIS), formula(STRONG)),
  ],
  [
    "lossless/goldmark-references-before-lossy-component",
    "references only Goldmark needs, then a component that would lose its character",
    apart(
      text("a", STRONG),
      text(SMILE, EMPHASIS),
      text(" and "),
      text(SMILE, EMPHASIS),
      text(`${FDD0} end`)
    ),
  ],
  [
    "lossless/goldmark-references-after-lossy-component",
    "a component that would lose its character, then references only Goldmark needs",
    apart(text(SMILE, EMPHASIS), text(`${FDD0} and `), text(SMILE, EMPHASIS), text("a", STRONG)),
  ],
  [
    "lossless/lossy-component-keeps-micromark-references",
    "a component that would lose its character keeps micromark's references",
    block(
      formula(STRONG),
      text("e", EMPHASIS),
      text("a"),
      text(SMILE, EMPHASIS),
      text(`${FDD0} end`)
    ),
  ],
  [
    "named/feff-fdd0-go-regression",
    "formula x apart; strong a, emphasized U+FEFF, unmarked U+FDD0",
    separate(text("a", STRONG), text(FEFF, EMPHASIS), text(FDD0)),
  ],
  [
    "named/feff-fdd0-reversed",
    "formula x apart; unmarked U+FDD0, emphasized U+FEFF, strong a",
    separate(text(FDD0), text(FEFF, EMPHASIS), text("a", STRONG)),
  ],
  [
    "named/four-text-feff-fdd0",
    "formula x apart; emphasized astral symbol, unmarked a, emphasized U+FEFF, unmarked U+FDD0",
    separate(text(SMILE, EMPHASIS), text("a"), text(FEFF, EMPHASIS), text(FDD0)),
  ],
  [
    "named/four-text-feff-fdd0-reversed",
    "formula x apart; unmarked U+FDD0, emphasized U+FEFF, unmarked a, emphasized astral symbol",
    separate(text(FDD0), text(FEFF, EMPHASIS), text("a"), text(SMILE, EMPHASIS)),
  ],
  [
    "named/fdd0-nel-reader-preference",
    "formula x apart; emphasized a, unmarked U+FDD0 U+0085, emphasized w, strong x, emphasized astral symbol",
    separate(
      text("a", EMPHASIS),
      text(FDD0 + NEL),
      text("w", EMPHASIS),
      text("x", STRONG),
      text(SMILE, EMPHASIS)
    ),
  ],
  [
    "named/fdd0-nel-reader-preference-reversed",
    "its mirror: emphasized astral symbol, strong x, emphasized w, unmarked U+0085 U+FDD0, emphasized a",
    separate(
      text(SMILE, EMPHASIS),
      text("x", STRONG),
      text("w", EMPHASIS),
      text(NEL + FDD0),
      text("a", EMPHASIS)
    ),
  ],
  [
    "named/fdd0-nel-reader-preference-tilde",
    "the reader-preference paragraph after an unmarked '~q~': formula x apart; unmarked ~q~, emphasized a, " +
      "unmarked U+FDD0 U+0085, emphasized w, strong x, emphasized astral symbol",
    separate(
      text("~q~"),
      text("a", EMPHASIS),
      text(FDD0 + NEL),
      text("w", EMPHASIS),
      text("x", STRONG),
      text(SMILE, EMPHASIS)
    ),
  ],
  [
    "named/feff-fdd0-safe-formula-before",
    "one paragraph: strong formula x, emphasized e, unmarked ' and ', strong a, emphasized U+FEFF, unmarked U+FDD0",
    block(
      formula(STRONG),
      text("e", EMPHASIS),
      text(" and "),
      text("a", STRONG),
      text(FEFF, EMPHASIS),
      text(FDD0)
    ),
  ],
  [
    "named/feff-fdd0-safe-formula-after",
    "one paragraph: strong a, emphasized U+FEFF, unmarked U+FDD0 and ' and ', emphasized e, strong formula x",
    block(
      text("a", STRONG),
      text(FEFF, EMPHASIS),
      text(`${FDD0} and `),
      text("e", EMPHASIS),
      formula(STRONG)
    ),
  ],
  [
    "fused/digit-after-formula",
    "a digit after a strong formula, then emphasized a",
    block(formula(STRONG), text("1", STRONG), text("a", EMPHASIS)),
  ],
  [
    "fused/astral-symbol-after-strong-formula",
    "an emphasized astral symbol after a strong formula",
    block(formula(STRONG), text(SMILE, EMPHASIS)),
  ],
  [
    "fused/astral-symbol-before-strong-formula",
    "an emphasized astral symbol before a strong formula",
    block(text(SMILE, EMPHASIS), formula(STRONG)),
  ],
  [
    "fused/astral-symbol-after-ascii-letter",
    "strong a, then an emphasized astral symbol",
    apart(text("a", STRONG), text(SMILE, EMPHASIS)),
  ],
  [
    "fused/astral-symbol-before-ascii-letter",
    "an emphasized astral symbol, then strong a",
    apart(text(SMILE, EMPHASIS), text("a", STRONG)),
  ],
  [
    "fused/two-astral-symbols",
    "a strong astral symbol, then an emphasized astral symbol",
    apart(text(SMILE, STRONG), text(CLEF, EMPHASIS)),
  ],
  [
    "fused/astral-punctuation-after-ascii-letter",
    "strong a, then emphasized astral punctuation",
    apart(text("a", STRONG), text(AEGEAN, EMPHASIS)),
  ],
  [
    "fused/symbol-reference-through-astral-to-symbol",
    "a strong formula, an emphasized and a strong astral symbol",
    block(formula(STRONG), text(SMILE, EMPHASIS), text(CLEF, STRONG)),
  ],
  [
    "fused/symbol-reference-to-following-symbol",
    "a strong formula, an emphasized and an unmarked astral symbol",
    block(formula(STRONG), text(SMILE, EMPHASIS), text(CLEF)),
  ],
  [
    "fused/symbol-reference-to-preceding-symbol",
    "an unmarked and an emphasized astral symbol, a strong formula",
    block(text(CLEF), text(SMILE, EMPHASIS), formula(STRONG)),
  ],
  [
    "fused/raw-astral-symbol-following-reference",
    "an emphasized astral symbol, then unmarked a",
    apart(text(SMILE, EMPHASIS), text("a")),
  ],
  [
    "fused/raw-astral-symbol-preceding-reference",
    "a formula, unmarked ' and a', an emphasized astral symbol",
    block(formula(), text(" and a"), text(SMILE, EMPHASIS)),
  ],
];

/** The generator's case order: each family, each mark sequence with no two adjacent texts under
 *  one mark, each of the 12^3 character triples, then the named cases. */
function* cases(): Generator<{ id: string; family: string; name: string | null; tree: JSONNode }> {
  const sequences: string[] = [];
  for (const first of "seu")
    for (const second of "seu")
      for (const third of "seu")
        if (first !== second && second !== third) sequences.push(first + second + third);
  for (const family of ["apart", "formula-first", "formula-last"]) {
    for (const sequence of sequences) {
      for (const one of CHARACTERS)
        for (const two of CHARACTERS)
          for (const three of CHARACTERS) {
            const chosen = [one, two, three];
            const texts = chosen.map(([, value], index) =>
              text(value, MARK_CODES[sequence[index] as string])
            );
            const tree =
              family === "apart"
                ? separate(...texts)
                : family === "formula-first"
                  ? block(formula(STRONG), ...texts)
                  : block(...texts, formula(STRONG));
            yield {
              id: `${family}/${sequence}/${chosen.map(([name]) => name).join(".")}`,
              family,
              name: null,
              tree,
            };
          }
    }
  }
  for (const [id, name, tree] of NAMED) yield { id, family: "named", name, tree };
}

/** The tree with each formula the text `$x$` under its marks, adjacent texts under equal marks
 *  joined, as the generator's PROJECTION. */
function project(tree: JSONNode): JSONNode {
  const blocks = (tree.content ?? []).map((node) => {
    const inlines: JSONNode[] = [];
    for (const original of node.content ?? []) {
      let inline = original;
      if (inline.type === "math_inline") {
        const replaced: JSONNode = {
          type: "text",
          text: `$${(inline.content ?? []).map((child) => child.text).join("")}$`,
        };
        if (inline.marks?.length) replaced.marks = inline.marks;
        inline = replaced;
      }
      const previous = inlines.at(-1);
      if (
        previous?.type === "text" &&
        inline.type === "text" &&
        JSON.stringify(previous.marks ?? []) === JSON.stringify(inline.marks ?? [])
      ) {
        inlines[inlines.length - 1] = { ...previous, text: `${previous.text}${inline.text}` };
      } else {
        inlines.push(inline);
      }
    }
    return { ...node, content: inlines };
  });
  return { ...tree, content: blocks };
}

/** Python's json.dumps(value, ensure_ascii=True, separators=(",", ":"), sort_keys=True). */
function pythonJSON(value: unknown): string {
  const sorted = (held: unknown): unknown => {
    if (Array.isArray(held)) return held.map(sorted);
    if (held === null || typeof held !== "object") return held;
    return Object.fromEntries(
      Object.keys(held)
        .sort()
        .map((key) => [key, sorted((held as Record<string, unknown>)[key])])
    );
  };
  return JSON.stringify(sorted(value)).replace(
    /[^\x20-\x7e]/g,
    (unit) => `\\u${unit.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

export function attentionCases(): AttentionCase[] {
  const corpus = createHash("sha256");
  const found: AttentionCase[] = [];
  for (const { id, family, name, tree } of cases()) {
    const projection = project(tree);
    const document = pythonJSON(tree);
    const projected = pythonJSON(projection);
    const digest = (value: string) => createHash("sha256").update(value).digest("hex");
    const row = {
      id,
      family,
      name,
      doc: document,
      digest: digest(document),
      projection: projected,
      projectionDigest: digest(projected),
    };
    corpus.update(`${pythonJSON(row)}\n`);
    found.push({ id, family, projection });
  }
  const digest = corpus.digest("hex");
  if (digest !== ATTENTION_CORPUS_SHA256) {
    throw new Error(
      `attention-corpus: the rebuilt corpus has the SHA-256 ${digest}, not the published one`
    );
  }
  return found;
}
