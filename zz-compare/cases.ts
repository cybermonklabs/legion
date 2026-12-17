// The generated set: the texts, where each item's places stand in a text, and the key presses.
// Pure data and arithmetic; run.ts reads the texts with the checkout's own Markdown parser.
import {
  inlineOffset,
  inlineSize,
  lineWordsStart,
  type MdNode,
  markdownLeaves,
  type SourceLeaf,
  type Unit,
  unitEdge,
  unitsOf,
} from "./items.ts";

export type Kind = "bullet" | "numbered" | "task" | "mixed";

export interface TextSpec {
  readonly id: string;
  readonly kind: Kind;
  readonly shape: string;
  readonly text: string;
  /** The inline construct the text's construct item holds, as written in `text`: every offset of
   *  that item's first line is a caret place, and selections end inside the construct. */
  readonly construct?: string;
  /** A reviewer row's exact carets where no named place of the item stands, such as one in the
   *  indent of a line that continues its words: each is pressed at that offset (`at-<offset>`) by
   *  each of its keys, Enter where it names none. */
  readonly carets?: readonly { readonly item: number; readonly offset: number; readonly keys?: readonly Key[] }[];
  readonly exactCarets?: readonly number[];
  /** Exact Tab and Shift+Tab selections, as offsets, where no named place stands at an end, such
   *  as one in the indent or the task box of a line under a bare marker: each end is pressed at its
   *  offset (`at-<offset>`) in the item whose line holds it. */
  readonly selections?: readonly { readonly from: number; readonly to: number }[];
}

/** One line of a text before it is written in a kind: an item at a depth (1 is top level), empty
 *  or not, and an empty one bare (no space after its marker), its words led by `lead` and followed
 *  by `extra`; a lazy line at column 0, a line at the previous item's content column, a blank
 *  line, or a paragraph at the content column of the last item of `depth`. */
type Line =
  | {
      readonly item: number;
      readonly empty?: boolean;
      readonly bare?: boolean;
      readonly lead?: string;
      readonly extra?: string;
    }
  | { readonly lazy: string }
  | { readonly indented: string }
  | { readonly blank: true }
  | { readonly para: string; readonly depth: number };

/** Each item's own word, in document order, so an item is found by its words. */
const WORDS = ["Alpha", "Bravo", "Charlie", "Delta", "Echo", "Foxtrot"];

/** Writes `lines` as `kind` writes a list: `- ` items, `1.`-numbered items counting per list,
 *  or tasks whose boxes alternate unchecked and checked. An empty item is written as the
 *  textarea's newline key writes one: its marker, and a task's box, then a space (`- `, `2. `,
 *  `- [x] `); a bare one leaves the space off (`-`, `2.`, `- [x]`). Each line goes in `quotes`
 *  quotes. */
function write(
  kind: Exclude<Kind, "mixed">,
  lines: readonly Line[],
  quotes = 0,
  options: { readonly tabs?: boolean; readonly padded?: boolean; readonly bare?: boolean; readonly wider?: boolean } = {}
): string {
  const counters: number[] = [];
  const contentColumns: number[] = [];
  let word = 0;
  let item = 0;
  let lastDepth = 0;
  const out: string[] = [];
  // Tab stops count from the line's start, so a quote's `> ` shifts where each tab lands.
  const quoteWidth = 2 * quotes;
  const tabsTo = (column: number) => (column === 0 ? 0 : Math.ceil((column + quoteWidth) / 4));
  const indentAt = (column: number) => (options.tabs ? "\t".repeat(tabsTo(column)) : " ".repeat(column));
  for (const line of lines) {
    if ("item" in line) {
      const depth = line.item;
      counters.length = depth;
      counters[depth - 1] = (counters[depth - 1] ?? 0) + 1;
      const requested = depth === 1 ? 0 : contentColumns[depth - 2];
      const indentation = indentAt(requested);
      const indent = options.tabs && requested > 0 ? tabsTo(requested) * 4 - quoteWidth : requested;
      const token = kind === "numbered" ? `${counters[depth - 1] + (options.wider && depth === 1 ? 8 : 0)}.` : "-";
      const box = kind === "task" ? (item % 2 === 1 ? "[x]" : "[ ]") : "";
      const words = line.empty
        ? ""
        : [line.lead ?? "", WORDS[word++], line.extra ?? ""].filter((part) => part !== "").join(" ");
      const content = [box, words].filter((part) => part !== "").join(" ");
      const padding = options.padded ? "   " : " ";
      const bare = line.empty && (options.bare || line.bare);
      const space = line.empty && !bare ? padding : "";
      out.push(`${indentation}${token}${content === "" ? "" : `${padding}${content}`}${space}`);
      contentColumns.length = depth;
      contentColumns[depth - 1] = indent + token.length + (line.empty ? 1 : (options.padded ? 3 : 1));
      lastDepth = depth;
      item++;
    } else if ("lazy" in line) {
      out.push(line.lazy);
    } else if ("indented" in line) {
      out.push(`${indentAt(contentColumns[lastDepth - 1])}${line.indented}`);
    } else if ("blank" in line) {
      out.push("");
    } else {
      out.push(`${indentAt(contentColumns[line.depth - 1])}${line.para}`);
    }
  }
  const prefix = "> ".repeat(quotes);
  return out.map((text) => (text === "" ? prefix.trimEnd() : prefix + text)).join("\n");
}

const flat: Line[] = [{ item: 1 }, { item: 1 }, { item: 1 }];
const depths: Line[] = [{ item: 1 }, { item: 2 }, { item: 3 }, { item: 1 }];

/** Each shape of every kind, in the order the texts are generated. */
const SHAPES: readonly (readonly [shape: string, lines: readonly Line[], quotes?: number])[] = [
  ["flat", flat],
  ["depths", depths],
  ["child-sibling", [{ item: 1 }, { item: 2 }, { item: 1 }]],
  ["empty-first", [{ item: 1, empty: true }, { item: 1 }, { item: 1 }]],
  ["empty-middle", [{ item: 1 }, { item: 1, empty: true }, { item: 1 }]],
  ["empty-last", [{ item: 1 }, { item: 1 }, { item: 1, empty: true }]],
  // An empty item in a sublist: in its middle, last in it, and last in a sublist at depth 3. An
  // empty item right after an item's words one level up would be no item at all: CommonMark reads
  // its `-` there as a setext underline, and an empty item cannot interrupt a paragraph.
  [
    "empty-child-middle",
    [{ item: 1 }, { item: 2 }, { item: 2, empty: true }, { item: 2 }, { item: 1 }],
  ],
  ["empty-child-last", [{ item: 1 }, { item: 2 }, { item: 2, empty: true }, { item: 1 }]],
  [
    "empty-depth-3",
    [{ item: 1 }, { item: 2 }, { item: 3 }, { item: 3, empty: true }, { item: 1 }],
  ],
  // An empty item with no space after its marker, as a person may leave one.
  ["empty-bare", [{ item: 1 }, { bare: true, empty: true, item: 1 }, { item: 1 }]],
  [
    "continued",
    [{ item: 1 }, { lazy: "Lazy" }, { item: 1 }, { indented: "Indented" }, { item: 1 }],
  ],
  [
    "blank-paragraph",
    [{ item: 1 }, { blank: true }, { para: "Para", depth: 1 }, { item: 1 }, { item: 1 }],
  ],
  ["blank-child", [{ item: 1 }, { blank: true }, { item: 2 }, { item: 1 }, { item: 1 }]],
  ["loose", [{ item: 1 }, { blank: true }, { item: 1 }, { blank: true }, { item: 1 }]],
  ["quote-flat", flat, 1],
  ["quote-depths", depths, 1],
];

/** The inline constructs an item's words hold in the `inline-*` shapes, and what goes after the
 *  list for one (a reference link's definition). */
const CONSTRUCTS: readonly (readonly [id: string, markdown: string, after?: string])[] = [
  ["strong", "**Bold text**"],
  ["emphasis", "*em text*"],
  ["strikethrough", "~~del text~~"],
  ["link", "[link text](https://example.com)"],
  // The three forms of a reference link, each with its definition after the list.
  ["reference-full", "[ref text][r]", "[r]: https://example.com"],
  ["reference-collapsed", "[ref text][]", "[ref text]: https://example.com"],
  ["reference-shortcut", "[ref text]", "[ref text]: https://example.com"],
  ["autolink", "<https://example.com/a>"],
  ["bare-url", "https://example.com/path"],
  ["code", "`code text`"],
  ["picture", "![alt text](https://example.com/p.png)"],
  ["html", "<kbd>Ctrl</kbd>"],
  ["escape", "a\\*b"],
  // A named and a numeric character reference, each one character in the editor.
  ["char-ref", "a&amp;b&#42;c"],
  // A space outside each edge of the mark: `** Bold**` is no mark.
  ["mark-edges", "x **Bold** y"],
  // Unicode whitespace that is no Markdown blank: CommonMark keeps U+00A0 and U+3000 as words,
  // and GFM's marks cannot open right before them or close right after them.
  ["nbsp", "Alpha\u00A0Bravo"],
  ["ideographic-space", "Alpha\u3000Bravo"],
  ["trailing-nbsp", "Alpha\u00A0"],
  ["strong-nbsp", "**Bold\u00A0text**"],
  ["emphasis-ideographic", "*em\u3000text*"],
  ["strikethrough-nbsp", "~~del\u00A0text~~"],
  // U+FEFF, which micromark reads as whitespace beside a mark although it is no Zs character.
  ["strong-bom", "**Bold\uFEFFtext**"],
];

/** The constructs that also lead an item's words in the `inline-lead-*` shapes: each mark and a
 *  full reference link, whose opening delimiters stand at the start of the item's words. */
const LEADS = ["strong", "emphasis", "strikethrough", "link", "reference-full", "code"];

export const DIMENSIONS = [
  "space-indent", "tab-indent", "padded-marker", "bare-marker",
  "fenced-code", "indented-code", "unclosed-code",
  "html-1", "html-2", "html-3", "html-4", "html-5", "html-6", "html-7",
  "quotes", "gaining-digit",
] as const;
export type Dimension = (typeof DIMENSIONS)[number];
export interface DimensionCell {
  readonly kind: Exclude<Kind, "mixed">;
  readonly shape: string;
  readonly dimension: Dimension;
  readonly textId: string;
  readonly reused: boolean;
}

/** Each cell is a whole original shape, not a single caret example. Baseline space indents,
 *  quotes and bare empties already have texts; every missing cell is appended in its own group. */
export function dimensionMatrix(): { readonly cells: DimensionCell[]; readonly texts: TextSpec[] } {
  const cells: DimensionCell[] = [];
  const texts: TextSpec[] = [];
  for (const kind of ["bullet", "numbered", "task"] as const) {
    for (const [shape, original, quotes = 0] of SHAPES) {
      for (const dimension of DIMENSIONS) {
        const reused = dimension === "space-indent" || (dimension === "quotes" && quotes > 0) ||
          (dimension === "bare-marker" && shape === "empty-bare");
        const id = reused ? `${kind}/${shape}` : `${kind}/dimensions/${shape}/${dimension}`;
        cells.push({ kind, shape, dimension, textId: id, reused });
        if (reused) continue;
        let lines = [...original];
        if (dimension === "bare-marker" && !lines.some((line) => "item" in line && line.empty))
          lines.push({ item: 1, empty: true });
        if (dimension === "tab-indent" && !lines.some((line) => ("item" in line && line.item > 1) || "indented" in line || "para" in line)) {
          const at = lines.findIndex((line) => "item" in line && !line.empty);
          lines.splice(at + 1, 0, { indented: "Tabward" });
        }
        let text = write(kind, lines, dimension === "quotes" ? Math.max(1, quotes) : quotes, {
          bare: dimension === "bare-marker",
          padded: dimension === "padded-marker",
          tabs: dimension === "tab-indent",
          wider: dimension === "gaining-digit" && kind === "numbered",
        });
        const blocks: Partial<Record<Dimension, readonly string[]>> = {
          "fenced-code": ["```", "literal", "```"],
          "indented-code": ["    literal"],
          "unclosed-code": ["~~~", "literal"],
          "html-1": ["<pre>", "literal", "</pre>"],
          "html-2": ["<!--", "literal", "-->"],
          "html-3": ["<?probe", "literal", "?>"],
          "html-4": ["<!DECLARATION", "literal", ">"],
          "html-5": ["<![CDATA[", "literal", "]]>"],
          "html-6": ["<div>", "literal", "</div>"],
          "html-7": ["<custom>", "literal", "</custom>"],
        };
        const block = blocks[dimension] ?? (dimension === "gaining-digit" && kind !== "numbered" ? ["9. Width"] : undefined);
        if (block !== undefined) {
          const source = text.split("\n");
          const last = source.findLastIndex((line) => /^(?:> )*[ \t]*(?:-|\d+[.)])(?:[ \t]|$)/.test(line));
          const marker = /^(?<quotes>(?:> )*)(?<indent> *)(?<token>-|\d+[.)])[ \t]/.exec(source[last]);
          if (marker?.groups === undefined) throw new Error(`${id}: no last item for the dimension block`);
          const lead = marker.groups.quotes + " ".repeat(marker.groups.indent.length + marker.groups.token.length + 1);
          source.splice(last + 1, 0, marker.groups.quotes.trimEnd(), ...block.map((line) => lead + line));
          text = source.join("\n");
        }
        texts.push({ id, kind, shape: `dimensions-${shape}-${dimension}`, text });
      }
    }
  }
  return { cells, texts };
}

/** A tab right after a non-empty nested `-` marker, before later code, a fence or HTML of that
 *  item: the newline key on a `9.` parent that widens to `10.` moves the nested marker, and Tab on
 *  `a` moves it under `z`. The later block stands at the nested item's content column, which the
 *  tab puts on the next tab stop, so a move that keeps the tab as a tab can change that column.
 *  `numbered/…/newline-widens-indented-code` and `bullet/…/tab-sinks-indented-code` are the two
 *  confirmed product cases byte for byte. */
export function tabAfterNestedMarkerTexts(): TextSpec[] {
  const width = (text: string) => [...text].reduce((column, each) => (each === "\t" ? column + 4 - (column % 4) : column + 1), 0);
  const indent = (column: number) => "\t".repeat(Math.floor(column / 4)) + " ".repeat(column % 4);
  const texts: TextSpec[] = [];
  for (const kind of ["bullet", "numbered", "task"] as const) {
    const top = (n: number, words: string) => (kind === "numbered" ? `${n}. ${words}` : kind === "task" ? `- [ ] ${words}` : `- ${words}`);
    const nested = "-";
    const box = kind === "task" ? "[ ] " : "";
    for (const [layout, lines] of [
      ["newline-widens", [top(9, "a")]],
      ["tab-sinks", [top(1, "z"), top(2, "a")]],
    ] as const) {
      const parent = lines[lines.length - 1];
      const lead = " ".repeat(parent.indexOf(" ") + 1) + (layout === "tab-sinks" ? `${nested} ` : "");
      const markerLine = `${lead}${nested}\t${box}b`;
      const content = width(`${lead}${nested}\t`);
      for (const [block, blockLines] of [
        ["indented-code", [`${indent(content)}    code`]],
        ["fenced-code", [`${indent(content)}\`\`\``, `${indent(content)}code`, `${indent(content)}\`\`\``]],
        ["html-6", [`${indent(content)}<div>`, `${indent(content)}code`, `${indent(content)}</div>`]],
      ] as const) {
        const id = `${kind}/dimensions/tab-after-nested-marker/${layout}-${block}`;
        texts.push({ id, kind, shape: "dimensions-tab-after-nested-marker", text: [...lines, markerLine, "", ...blockLines].join("\n") });
      }
    }
  }
  // Same-line indented code after the nested marker (plan v104 item 32): its block content starts
  // four columns past the content column, which cuts the second tab of `-\t\t`, while the tab of
  // `-\t    \t` lies wholly past that boundary and is the code's own byte.
  for (const [id, text] of [
    ["numbered/dimensions/tab-after-nested-marker/newline-widens-same-line-code-cut-tab", "9. a\n   -\t\tcode"],
    ["numbered/dimensions/tab-after-nested-marker/newline-widens-same-line-code-whole-tab", "9. a\n   -\t    \tcode"],
    ["bullet/dimensions/tab-after-nested-marker/tab-sinks-same-line-code-cut-tab", "- z\n- a\n   -\t\tcode"],
    ["bullet/dimensions/tab-after-nested-marker/tab-sinks-same-line-code-whole-tab", "- z\n- a\n  -\t    \tcode"],
    // A quote in the chain (plan v106 item 32): its `>` and padding are structure too.
    ["numbered/dimensions/tab-after-nested-marker/newline-widens-quote-code", "9. a\n   >\t    code"],
    ["bullet/dimensions/tab-after-nested-marker/tab-sinks-quote-code", "- z\n- a\n  >\t    code"],
    ["numbered/dimensions/tab-after-nested-marker/newline-widens-quote-marker", "9. a\n   > -\tb"],
    ["bullet/dimensions/tab-after-nested-marker/tab-sinks-quote-marker", "- z\n- a\n  > -\tb"],
    ["numbered/dimensions/tab-after-nested-marker/newline-widens-quote-fence-blank", "9. a\n   > ```\n   > x\n   >\t\n   > ```"],
    ["bullet/dimensions/tab-after-nested-marker/tab-sinks-quote-fence-blank", "- z\n- a\n   > ```\n   > x\n   >\t\n   > ```"],
    ["numbered/dimensions/tab-after-nested-marker/newline-widens-same-line-code-tab-spaces", "9. a\n   -\t    code"],
    ["bullet/dimensions/tab-after-nested-marker/tab-sinks-same-line-code-tab-spaces", "- z\n- a\n  -\t    code"],
  ] as const) {
    texts.push({ id, kind: id.split("/")[0] as Kind, shape: "dimensions-tab-after-nested-marker", text });
  }
  return texts;
}

/** Item 34: marker padding belongs to structure, unlike a task box's word separator. The new
 *  item takes later blocks at its one-space content column, without changing their values. */
export function markerPaddingTexts(): TextSpec[] {
  const texts: TextSpec[] = [];
  for (const form of ["bullet", "numbered", "task-before-box", "task-after-box"] as const) {
    const kind = form === "bullet" || form === "numbered" ? form : "task";
    const marker = kind === "numbered" ? "1." : "-";
    for (const [paddingName, padding] of [["tab", "\t"], ["spaces-2", "  "], ["spaces-3", "   "], ["spaces-4", "    "]] as const) {
      const afterBox = form === "task-after-box";
      const first = afterBox ? `- [ ]${padding}b` : `${marker}${padding}${kind === "task" ? "[ ] " : ""}b`;
      const content = afterBox ? 2 : padding === "\t" ? 4 : marker.length + padding.length;
      const indent = (column: number) => padding === "\t" && column >= 4 ? `\t${" ".repeat(column - 4)}` : " ".repeat(column);
      for (const [block, later] of [
        ["indented-code", [`${indent(content + 4)}code`]],
        ["fenced-code", ["```", "x", "```"].map((line) => indent(content + 3) + line)],
        ["html-1", [`${indent(content)}<pre>`, `${indent(content + 1)}x`, `${indent(content)}</pre>`]],
      ] as const) {
        const side = kind === "task" ? `${afterBox ? "after" : "before"}-box-` : "";
        texts.push({
          id: `${kind}/dimensions/new-item-marker/${side}${paddingName}-${block}`,
          kind,
          shape: "dimensions-new-item-marker",
          text: [first, "", ...later].join("\n"),
        });
      }
    }
  }
  for (const kind of ["bullet", "numbered", "task"] as const) {
    const first = kind === "numbered" ? "1. z" : kind === "task" ? "- [ ] z" : "- z";
    const second = kind === "numbered" ? "2. b" : kind === "task" ? "- [ ] b" : "- b";
    for (const [form, text] of [
      ["marker", `>\t${first}\n>\t${second}`],
      ["nested-marker", `>\t${first}\n>\t${kind === "numbered" ? "   1. b" : `  ${second}`}`],
      ["continuation", `> ${first}\n> ${second}\n>\tmore`],
    ] as const) {
      texts.push({ id: `${kind}/dimensions/outer-quote-tab/${form}`, kind, shape: "dimensions-outer-quote-tab", text });
    }
  }
  for (const [kind, name, text] of [
    ["bullet", "stacked-tab", "- z\n-\t- b"],
    ["bullet", "lift-stacked-tabs", "- z\n  - a\n    -\t-\tb"],
    ["bullet", "inner-quote", "- z\n- a\n  > -\t> q"],
    ["mixed", "joined-empty", "- z\n-\n  1.\t-\tkid"],
    ["bullet", "lazy-literal-tab", "- z\n- a\n  > p\n        >\tq"],
    ["bullet", "lift-lazy-literal-tab", "- z\n  - a\n    > p\n          >\tq"],
    ["numbered", "newline-lazy-literal-tab", "9. a\n   > p\n         >\tq"],
    ["bullet", "inner-lazy-quote", "- z\n- a\n   > > p\n   >\tq"],
    ["bullet", "newline-empty-number-tab", "-  Zed\n\n      2.\t\n         kid"],
  ] as const) {
    texts.push({ id: `${kind}/dimensions/move-regressions/${name}`, kind, shape: "dimensions-move-regressions", text });
  }
  return texts;
}

/** Plan item 37's closed piece-family matrix: a nested line under an item's words, in each
 *  layout one key moves it in (`newline-widens`, `9.` to `10.`; `newline-narrows`, a padded `-   a`
 *  whose new marker takes one space; `tab-sinks`; `shift-lifts`), with each structural piece (a
 *  bullet, a numbered marker, a task's marker before its box, a quote's `>`), each padding after
 *  it (a space, three spaces, a tab), with words after it or empty, and then each leaf kind
 *  (`PIECE_LEAVES`) as its words' later block or as the empty piece's first block. Every key is
 *  pressed at every place of every text, as in every other text of the set. No cell is left out. */
export const PIECE_LAYOUTS = ["newline-widens", "newline-narrows", "tab-sinks", "shift-lifts"] as const;
export const PIECE_KINDS = ["bullet", "numbered", "task", "quote"] as const;
export const PIECE_PADDINGS = ["space", "spaces-3", "tab"] as const;
export const PIECE_FILLS = ["words", "empty"] as const;
export const PIECE_LEAVES = ["paragraph", "heading", "indented-code", "fenced-code", "html", "table", "thematic-break"] as const;
export interface PieceCell {
  readonly layout: (typeof PIECE_LAYOUTS)[number];
  readonly piece: (typeof PIECE_KINDS)[number];
  readonly padding: (typeof PIECE_PADDINGS)[number];
  readonly fill: (typeof PIECE_FILLS)[number];
  readonly leaf: (typeof PIECE_LEAVES)[number];
  readonly textId: string;
}

export function pieceMatrix(): { readonly cells: PieceCell[]; readonly texts: TextSpec[] } {
  const width = (text: string) => [...text].reduce((column, each) => (each === "\t" ? column + 4 - (column % 4) : column + 1), 0);
  const layouts = {
    "newline-widens": { column: 3, kind: "numbered", lines: ["9. a"] },
    "newline-narrows": { column: 4, kind: "bullet", lines: ["-   a"] },
    "tab-sinks": { column: 2, kind: "bullet", lines: ["- z", "- a"] },
    "shift-lifts": { column: 4, kind: "bullet", lines: ["- z", "  - a"] },
  } as const;
  const paddings = { space: " ", "spaces-3": "   ", tab: "\t" } as const;
  const tokens = { bullet: "-", numbered: "1.", quote: ">", task: "-" } as const;
  const leaves = {
    "fenced-code": { extra: 0, lines: ["```", "code", "```"] },
    heading: { extra: 0, lines: ["# kid"] },
    html: { extra: 0, lines: ["<pre>", "code", "</pre>"] },
    "indented-code": { extra: 4, lines: ["code"] },
    paragraph: { extra: 0, lines: ["kid"] },
    table: { extra: 0, lines: ["| a |", "| - |", "| b |"] },
    "thematic-break": { extra: 0, lines: ["***"] },
  } as const;
  const cells: PieceCell[] = [];
  const texts: TextSpec[] = [];
  for (const layout of PIECE_LAYOUTS) {
    const { column, kind, lines } = layouts[layout];
    const indent = " ".repeat(column);
    for (const piece of PIECE_KINDS) {
      for (const padding of PIECE_PADDINGS) {
        for (const fill of PIECE_FILLS) {
          for (const leaf of PIECE_LEAVES) {
            const head = `${indent}${tokens[piece]}${paddings[padding]}${piece === "task" ? "[ ]" : ""}`;
            const markerEnd = column + tokens[piece].length;
            // A list item's content starts after its padding, one past its marker where it is
            // empty, and at its box for a task; a quote's one past its `>`.
            const content = piece === "quote" || (fill === "empty" && piece !== "task")
              ? markerEnd + 1
              : width(`${indent}${tokens[piece]}${paddings[padding]}`);
            const prefix = piece === "quote" ? `${indent}>${paddings[padding]}` : "";
            const target = content + leaves[leaf].extra;
            const lead = `${prefix}${" ".repeat(Math.max(0, target - width(prefix)))}`;
            const leafLines = leaves[leaf].lines.map((line) => `${lead}${line}`);
            const blank = piece === "quote" ? `${indent}>` : "";
            const chain = fill === "words"
              ? [`${head}${piece === "task" ? " " : ""}b`, blank, ...leafLines]
              : ["", head, ...(piece === "task" ? [""] : []), ...leafLines];
            const textKind: Kind = piece === kind || piece === "quote" ? kind : "mixed";
            const id = `${textKind}/dimensions/pieces/${layout}-${piece}-${padding}-${fill}-${leaf}`;
            cells.push({ fill, layout, leaf, padding, piece, textId: id });
            texts.push({ id, kind: textKind, shape: "dimensions-pieces", text: [...lines, ...chain].join("\n") });
          }
        }
      }
    }
  }
  return { cells, texts };
}

/** Plan v122 item 37 with plan v125: an item whose marker line holds nothing, under an item's
 *  words, with each kind of first block (`EMPTY_FIRST_BLOCKS`), at the top level of a bullet and
 *  of a numbered list, in a sublist, and after a blank line under those words (`loose-bullet`).
 *  Tab puts it under those words: right under them, a first paragraph, or a first list item that
 *  could open a list after a paragraph line, joins its marker line; any other first block is the
 *  plain move with no blank line, which read-back decides. The top-level bullet cells are the
 *  reviewer's exact inputs (J-words, J-list and B-fence, B-quote, B-indented, B-heading, B-html,
 *  B-table, B-break and B-list2). */
export const EMPTY_FIRST_LAYOUTS = ["top-bullet", "top-numbered", "nested-bullet", "loose-bullet"] as const;
export const EMPTY_FIRST_BLOCKS = [
  "paragraph", "heading", "indented-code", "fenced-code", "html", "quote", "table", "thematic-break",
  "bullet-list", "numbered-list", "numbered-list-from-2",
] as const;
export interface EmptyFirstCell {
  readonly layout: (typeof EMPTY_FIRST_LAYOUTS)[number];
  readonly block: (typeof EMPTY_FIRST_BLOCKS)[number];
  readonly textId: string;
}

export function emptyFirstMatrix(): { readonly cells: EmptyFirstCell[]; readonly texts: TextSpec[] } {
  const layouts = {
    "loose-bullet": { column: 2, kind: "bullet", lines: ["- z", "", "-"] },
    "nested-bullet": { column: 4, kind: "bullet", lines: ["- y", "  - z", "  -"] },
    "top-bullet": { column: 2, kind: "bullet", lines: ["- z", "-"] },
    "top-numbered": { column: 3, kind: "numbered", lines: ["1. z", "2."] },
  } as const;
  const blocks = {
    "bullet-list": ["- kid"],
    "fenced-code": ["```", "x", "```"],
    heading: ["# h"],
    html: ["<div>", "x", "</div>"],
    "indented-code": ["    code"],
    "numbered-list": ["1. kid"],
    "numbered-list-from-2": ["2. kid"],
    paragraph: ["more"],
    quote: ["> q"],
    table: ["| a |", "| - |", "| b |"],
    "thematic-break": ["***"],
  } as const;
  const cells: EmptyFirstCell[] = [];
  const texts: TextSpec[] = [];
  for (const layout of EMPTY_FIRST_LAYOUTS) {
    const { column, kind, lines } = layouts[layout];
    for (const block of EMPTY_FIRST_BLOCKS) {
      const listKind = block === "bullet-list" ? "bullet" : block.startsWith("numbered-list") ? "numbered" : kind;
      const textKind: Kind = listKind === kind ? kind : "mixed";
      const id = `${textKind}/dimensions/empty-first-block/${layout}-${block}`;
      cells.push({ block, layout, textId: id });
      texts.push({ id, kind: textKind, shape: "dimensions-empty-first-block", text: [...lines, ...blocks[block].map((line) => `${" ".repeat(column)}${line}`)].join("\n") });
    }
  }
  return { cells, texts };
}

/** Plan item 37's exact inputs that are not yet texts of the set: the reviewer's empty sublist
 *  under a padded item (A3, every parent and sublist kind and padding but the one
 *  `newline-empty-number-tab` already holds), the two container-boundary moves A1-4 and A1-5, the
 *  task-box join J-box, the bare empty item E-empty, and the marker chains C-chain, C-chain-quote
 *  and C-chain-fence (the last two with a block in the chain's last item); then the
 *  empty-first-block family (`emptyFirstMatrix`), which holds the reviewer's other joins and plain
 *  moves. */
export function item37Texts(): TextSpec[] {
  const texts: TextSpec[] = [];
  for (const [parent, token] of [["bullet", "-"], ["numbered", "1."]] as const) {
    for (const padded of [1, 2, 3, 4]) {
      for (const [sub, subToken] of [["num", "2."], ["bul", "-"]] as const) {
        for (const [padding, blanks] of [["tab", "\t"], ["s2", "  "], ["s3", "   "], ["s4", "    "]] as const) {
          const content = token.length + padded;
          const text = `${token}${" ".repeat(padded)}Zed\n\n${" ".repeat(content + 3)}${subToken}${blanks}\n${" ".repeat(content + 3 + subToken.length + 1)}kid`;
          if (text === "-  Zed\n\n      2.\t\n         kid") continue;
          const kind: Kind = (parent === "bullet") === (sub === "bul") ? parent : "mixed";
          texts.push({ id: `${kind}/dimensions/reviewer-item37/a3-${parent}-p${padded}-${sub}-${padding}`, kind, shape: "dimensions-reviewer-item37", text });
        }
      }
    }
  }
  for (const [name, kind, text] of [
    ["a1-4", "bullet", "- z\n- a\n  - >\t-\tb"],
    ["a1-5", "bullet", "- z\n- a\n    >\t> q"],
    ["j-box", "mixed", "- z\n- [ ]\n  more"],
    ["e-empty", "bullet", "- z\n-"],
    ["c-chain", "bullet", "- z\n- -"],
    ["c-chain-quote", "bullet", "- z\n- -\n    > q"],
    ["c-chain-fence", "bullet", "- z\n- -\n    ```\n    x\n    ```"],
    ["lift-empty", "bullet", "- z\n  - a\n  -"],
    ["lift-empty-quote", "bullet", "- z\n  - a\n  -\n    > q"],
    ["lift-list-from-2", "mixed", "- z\n  - a\n  - 2. x"],
    ["lift-stacked", "bullet", "- z\n  - - a\n  - b"],
    ["lift-stacked-words", "bullet", "- y\n  z\n  - - a"],
  ] as const) {
    texts.push({ id: `${kind}/dimensions/reviewer-item37/${name}`, kind, shape: "dimensions-reviewer-item37", text });
  }
  texts.push(...emptyFirstMatrix().texts);
  return texts;
}

/** Plan item 37's closed-family gate over the generated plans: each combination of the declared
 *  piece dimensions (`PIECE_*`), of the empty-first-block ones (`EMPTY_FIRST_*`), of spec v92's
 *  after-code ones (`AFTER_CODE_*`), of plan v156's definition and tight-quote ones
 *  (`DEFINITION_*`, `TIGHT_QUOTE_*`), of plan v161's chain-held descendants (`H_CHAIN_SHAPES`)
 *  and of plan v165's raw-intent inputs (`RAW_INTENT_INPUTS`) is one cell, each cell is one text
 *  of the set, and each text has a caret Enter, Tab and Shift+Tab case, and Tab and Shift+Tab
 *  selections where two of its items have places; and each raw-intent row's exact offset has an
 *  Enter case of its text. `coverage` in run.ts and the fixtures fail on any error. */
export function pieceFamilyErrors(plans: readonly TextPlan[]): string[] {
  const errors: string[] = [];
  const pieceCells = pieceMatrix().cells;
  const emptyCells = emptyFirstMatrix().cells;
  const afterCodeCells = afterCodeMatrix().cells;
  const definitionQuoteCells = definitionQuoteMatrix().cells;
  const hChainCells = hChainMatrix().cells;
  const rawIntentCells = rawIntentMatrix().cells;
  for (const layout of PIECE_LAYOUTS)
    for (const piece of PIECE_KINDS)
      for (const padding of PIECE_PADDINGS)
        for (const fill of PIECE_FILLS)
          for (const leaf of PIECE_LEAVES) {
            const found = pieceCells.filter((cell) => cell.layout === layout && cell.piece === piece && cell.padding === padding && cell.fill === fill && cell.leaf === leaf);
            if (found.length !== 1) errors.push(`piece cell ${layout}/${piece}/${padding}/${fill}/${leaf} has ${found.length} texts`);
          }
  for (const layout of EMPTY_FIRST_LAYOUTS)
    for (const block of EMPTY_FIRST_BLOCKS)
      if (emptyCells.filter((cell) => cell.layout === layout && cell.block === block).length !== 1)
        errors.push(`empty-first-block cell ${layout}/${block} is not one cell`);
  for (const holder of AFTER_CODE_HOLDERS)
    for (const marker of AFTER_CODE_MARKERS)
      for (const gap of AFTER_CODE_GAPS)
        for (const block of AFTER_CODE_BLOCKS)
          if (afterCodeCells.filter((cell) => cell.holder === holder && cell.marker === marker && cell.gap === gap && cell.block === block).length !== 1)
            errors.push(`after-code cell ${holder}/${marker}/${gap}/${block} is not one cell`);
  for (const holder of DEFINITION_HOLDERS)
    for (const gap of DEFINITION_GAPS)
      if (definitionQuoteCells.filter((cell) => cell.family === "definition" && cell.holder === holder && cell.gap === gap).length !== 1)
        errors.push(`definition cell ${holder}/${gap} is not one cell`);
  for (const holder of TIGHT_QUOTE_HOLDERS)
    for (const marker of TIGHT_QUOTE_MARKERS)
      for (const spacing of TIGHT_QUOTE_SPACINGS)
        for (const padding of TIGHT_QUOTE_PADDINGS)
          if (definitionQuoteCells.filter((cell) => cell.family === "quote" && cell.holder === holder && cell.marker === marker && cell.spacing === spacing && cell.padding === padding).length !== 1)
            errors.push(`tight-quote cell ${holder}/${marker}/${spacing}/${padding} is not one cell`);
  for (const shape of H_CHAIN_SHAPES)
    if (hChainCells.filter((cell) => cell.shape === shape).length !== 1)
      errors.push(`h-chain cell ${shape} is not one cell`);
  for (const input of RAW_INTENT_INPUTS)
    if (rawIntentCells.filter((cell) => cell.input === input).length !== 1)
      errors.push(`raw-intent cell ${input} is not one cell`);
  const intentTexts = [...newlineIntentTexts(), ...thematicMarkerTexts()];
  const cells = [...pieceCells, ...emptyCells, ...afterCodeCells, ...definitionQuoteCells, ...hChainCells, ...rawIntentCells, ...intentTexts.map(({ id }) => ({ textId: id }))];
  const seen = new Set<string>();
  for (const { textId } of cells) {
    if (seen.has(textId)) errors.push(`piece-family cell repeated: ${textId}`);
    seen.add(textId);
    const found = plans.filter(({ spec }) => spec.id === textId);
    if (found.length !== 1) {
      errors.push(`piece-family cell has ${found.length} texts: ${textId}`);
      continue;
    }
    const plan = found[0];
    const required = ["Enter caret", "Tab caret", "Shift-Tab caret",
      ...(plan.items.filter((item) => item.places.size > 0).length > 1 ? ["Tab selection", "Shift-Tab selection"] : [])];
    for (const family of required)
      if (!plan.cases.some((each) => `${each.key} ${each.scope}` === family))
        errors.push(`piece-family cell has no ${family}: ${textId}`);
  }
  for (const { caret, input, row } of RAW_INTENT_ROWS) {
    const textId = rawIntentCells.find((cell) => cell.input === input)?.textId;
    const plan = plans.find(({ spec }) => spec.id === textId);
    if (plan !== undefined && !plan.cases.some((each) => each.key === "Enter" && each.scope !== "selection" && offsetOf(plan.items, each.from) === caret))
      errors.push(`raw-intent row ${row} has no Enter at ${caret}: ${textId}`);
  }
  for (const { id, exactCarets } of intentTexts) {
    const plan = plans.find(({ spec }) => spec.id === id);
    if (plan === undefined) continue;
    for (const caret of exactCarets ?? [])
      if (!plan.cases.some((each) => each.key === "Enter" && offsetOf(plan.items, each.from) === caret))
        errors.push(`newline-intent text ${id} has no Enter at ${caret}`);
  }
  return errors;
}

/** The reviewer's v10 inputs not already texts of the set. Appended as their own group, so every
 *  earlier case id stays; equal inputs (the two space-indented inline-code carets) are one text
 *  with both exact carets. Expectations live in the fixtures, not in this data. */
export function reviewerV10Texts(): TextSpec[] {
  return ([
    ["p-code", "bullet", "-    ab\n\n    code", [6]],
    ["p-sibling", "bullet", "-  ab\n  - kid", [4]],
    ["p-lazy-dash", "bullet", "-    ab\n    - kid", [6]],
    ["p-lazy-quote", "bullet", "-    ab\n    > kid", [6]],
    ["p-digit", "numbered", "9.   ab\n\n    code", [6]],
    ["p-quoted", "bullet", "> -    ab\n>\n>     code", [8]],
    ["p-tab", "bullet", "-\t ab\n\n    code", [4]],
    ["i-code-blank", "bullet", "- a ```x\n   y``` z", [11, 9]],
    ["i-code-blank-tab", "bullet", "- a ```x\n  \ty``` z", [11]],
    ["i-code-blank-quote", "bullet", "> - a ```x\n>    y``` z", [15]],
    ["z-shift0", "bullet", "- z\n  - a\n  -\tb", []],
    ["z-shift0-quote", "bullet", "> - z\n>   - a\n>   -\tb", []],
    ["q-empty-quote-tab", "bullet", "- old\n- move\n  >\t", []],
  ] as const).map(([id, kind, text, carets]) => ({
    carets: carets.map((offset) => ({ item: 0, offset })),
    id: `${kind}/dimensions/reviewer-v10/${id}`,
    kind,
    shape: "dimensions-reviewer-v10",
    text,
  }));
}

/** Plan v130's end-of-words Enter inputs, reviewer v12 and v13: four outside-block captures that
 *  must leave the text unchanged, and the four adjacent move cases. */
export function reviewerV12Texts(): TextSpec[] {
  return ([
    ["v-bullet", "bullet", "-  a\n  - kid"],
    ["v-ord3", "mixed", "1.  a\n   - kid"],
    ["v-ord3-sibling", "numbered", "1.  a\n   2. kid"],
    ["v-ord2-moves", "mixed", "1.  a\n  - kid"],
    ["v-child-moves", "bullet", "- a\n  - kid"],
    ["v-no-later", "bullet", "-  a"],
    ["v-bullet-after-child", "bullet", "-  a\n   - inner\n  - kid"],
    ["v-inside-child-moves", "bullet", "-  a\n   - inner"],
  ] as const).map(([id, kind, text]) => ({
    id: `${kind}/dimensions/reviewer-v12/${id}`,
    kind,
    shape: "dimensions-reviewer-v12",
    text,
  }));
}

/** Plan v133 (spec v85): the newline key that leaves its new item's marker line without words at
 *  the end of a line inside an item's words, reviewer v14's W rows, and three link-close texts
 *  whose caret ends a link's words with only its closing `](…)` on the next line, plain, after a
 *  backslash hard break and after a two-space hard break. */
export function reviewerV14Texts(): TextSpec[] {
  return ([
    ["link-close", "-  [a\n  ](https://x.y)\n  - kid"],
    ["link-close-backslash", "-  [a\\\n  ](https://x.y)\n  - kid"],
    ["link-close-spaces", "-  [a  \n  ](https://x.y)\n  - kid"],
    ["w-lazy-sibling", "-  a\n  b\n  - kid"],
    ["w-lazy-sibling-3", "-  a\n   b\n  - kid"],
    ["w-lazy-code", "-    a\n    b\n\n    code"],
    ["w-lazy-moves", "-    a\n    b"],
    ["w-one-space-child-moves", "- a\n  b\n  - kid"],
  ] as const).map(([id, text]) => ({ id: `bullet/dimensions/reviewer-v14/${id}`, kind: "bullet" as const, shape: "dimensions-reviewer-v14", text }));
}

/** Spec v84's R2 rows: a moved empty item's marker gets one space, a tab replaced, also where the
 *  tab spans one column, with an HTML block or a bullet or numbered child under it, under Tab and
 *  Shift-Tab, and a moved empty quote line keeps its whitespace's width as spaces. Where GFM reads
 *  the line under `a` as its words' continuation, the start of that line, which the box reads as
 *  the empty item's own line start, is no named place, so Tab and Shift-Tab are pressed there as
 *  exact carets. */
export function specV84Texts(): TextSpec[] {
  return ([
    ["tab-html", "bullet", "- z\n-\t\n  <pre>\n  code\n  </pre>", []],
    ["equal-column", "bullet", "- a\n  -\t", [4]],
    ["bullet-child", "bullet", "- a\n  -\t\n    - kid", [4]],
    ["numbered-child", "mixed", "- a\n  1.\t\n     - kid", [4]],
    ["empty-quote-line", "bullet", "- old\n- move\n  > p\n  >\t\n  > q", []],
    ["empty-sibling-kept-place", "bullet", "- z\n  - a\n  -\t", []],
  ] as const).map(([id, kind, text, carets]) => ({
    carets: carets.map((offset) => ({ item: 0, keys: ["Tab", "Shift-Tab"] as const, offset })),
    id: `${kind}/dimensions/spec-v84/${id}`,
    kind,
    shape: "dimensions-spec-v84",
    text,
  }));
}

/** Spec v86: reviewer v15's quoted fence whose code line holds a tab after `> `, which Tab moves
 *  with the fence; the tab is code and stays. */
export function reviewerV15Texts(): TextSpec[] {
  return [{
    id: "bullet/dimensions/reviewer-v15/qf-quoted-fence-tab",
    kind: "bullet",
    shape: "dimensions-reviewer-v15",
    text: "- Parent\n- Item\n  > ```\n  > before\n  > \t\n  > after\n  > ```",
  }];
}

/** Spec v86: reviewer v17's empty items whose marker a tab follows; Tab sinks the last one (its
 *  moved marker gets one space), or sinks the item above and leaves the empty one's bytes. */
export function reviewerV17Texts(): TextSpec[] {
  return ([
    ["m-empty-tab", "bullet", "- z\n-\t"],
    ["m-empty-tab-numbered", "numbered", "1. z\n2.\t"],
    ["u-empty-tab-kept", "bullet", "- z\n- a\n-\t"],
  ] as const).map(([id, kind, text]) => ({ id: `${kind}/dimensions/reviewer-v17/${id}`, kind, shape: "dimensions-reviewer-v17", text }));
}

/** Spec v92 R7's closed family: a list item right after indented code (`indented-code`), after
 *  fenced code (`fenced-code`), and after indented code and then another item of its list
 *  (`code-then-item`), with no line or a blank line between (`AFTER_CODE_GAPS`); the code and the
 *  item at the top level, in an item, in a sublist's item and in a quoted item
 *  (`AFTER_CODE_HOLDERS`); a bullet and a numbered item. The newline key before the item's words
 *  leaves the item empty right there; inside its words it splits the item as anywhere. */
export const AFTER_CODE_HOLDERS = ["top", "item", "deeper", "quote"] as const;
export const AFTER_CODE_MARKERS = ["bullet", "numbered"] as const;
export const AFTER_CODE_GAPS = ["none", "blank"] as const;
export const AFTER_CODE_BLOCKS = ["indented-code", "fenced-code", "code-then-item"] as const;
export interface AfterCodeCell {
  readonly holder: (typeof AFTER_CODE_HOLDERS)[number];
  readonly marker: (typeof AFTER_CODE_MARKERS)[number];
  readonly gap: (typeof AFTER_CODE_GAPS)[number];
  readonly block: (typeof AFTER_CODE_BLOCKS)[number];
  readonly textId: string;
}

export function afterCodeMatrix(): { readonly cells: AfterCodeCell[]; readonly texts: TextSpec[] } {
  const holders = {
    top: { column: 0, lines: [] as readonly string[], quote: "" },
    item: { column: 2, lines: ["- Parent", ""], quote: "" },
    deeper: { column: 4, lines: ["- Outer", "  - Parent", ""], quote: "" },
    quote: { column: 2, lines: ["> - Parent", ">"], quote: "> " },
  };
  const cells: AfterCodeCell[] = [];
  const texts: TextSpec[] = [];
  for (const holder of AFTER_CODE_HOLDERS)
    for (const marker of AFTER_CODE_MARKERS)
      for (const gap of AFTER_CODE_GAPS)
        for (const block of AFTER_CODE_BLOCKS) {
          const { column, lines, quote } = holders[holder];
          const lead = `${quote}${" ".repeat(column)}`;
          const code = block === "fenced-code" ? [`${lead}\`\`\``, `${lead}code`, `${lead}\`\`\``] : [`${lead}    code`];
          const token = marker === "bullet" ? "-" : "1.";
          const second = marker === "bullet" ? "-" : "2.";
          const kind: Kind = marker === "bullet" ? "bullet" : holder === "top" ? "numbered" : "mixed";
          const textId = `${kind}/dimensions/spec-v92/${holder}-${marker}-${gap}-${block}`;
          cells.push({ block, gap, holder, marker, textId });
          texts.push({
            id: textId,
            kind,
            shape: "dimensions-spec-v92",
            text: [...lines, ...code, ...(gap === "blank" ? [quote.trimEnd()] : []),
              ...(block === "code-then-item" ? [`${lead}${token} Alpha`] : []),
              `${lead}${block === "code-then-item" ? second : token} Bravo`].join("\n"),
          });
        }
  return { cells, texts };
}

/** Spec v92's and spec v93's rows, reviewer fixture v30's and the reader observations beside them,
 *  after the family's texts in its group: the keys that change nothing, the newline key where the
 *  item it leaves empty would read as words after indented code (J-begin-in-item, J-begin-top,
 *  K-code-bullet, K-code-bullet-blank, K-code-top-blank, K-code-quote, K-code-deeper) and Tab
 *  where the empty item it moves would (K-tab-code); and the moves around them: after fenced code
 *  (K-fence-bullet, K-tab-fence), after code that a list or a quote ended (the E rows, code after
 *  a list, code after a quoted heading), a split inside the words (J-begin-control) and a task's
 *  box left after code. */
export function specV92Texts(): TextSpec[] {
  return ([
    ["j-begin-in-item", "mixed", "- a\n\n      code\n  1) b", []],
    ["j-begin-top", "numbered", "    code\n1) b", []],
    ["k-code-bullet", "bullet", "- a\n\n      code\n  - b", []],
    ["k-code-top-blank", "numbered", "    code\n\n1) b", []],
    ["k-code-quote", "bullet", "> - a\n>\n>       code\n>   - b", []],
    ["k-fence-bullet", "bullet", "- a\n\n  ```\n  code\n  ```\n  - b", []],
    ["e-list-end", "numbered", "    code\n1) a", []],
    ["e-list-start", "numbered", "    code\n1) a\n2) b", []],
    ["e-quote-earlier", "bullet", "    code\n>\n> - b", []],
    ["e-heading-quote", "bullet", "    code\n> # x\n> - b", []],
    ["j-begin-control", "mixed", "- a\n\n      code\n  1) b c", [{ item: 1, offset: 23 }]],
    ["after-list-code", "numbered", "1.\n\n    code\n2. b", []],
    ["after-heading-quote-code", "bullet", "> # x\n    code\n- b", []],
    ["task-after-code", "mixed", "- a\n\n      code\n  - [x] b", []],
    ["k-code-bullet-blank", "bullet", "- a\n\n      code\n\n  - b", []],
    ["k-code-deeper", "bullet", "- x\n  - a\n\n        code\n    - b", []],
    ["k-tab-code", "bullet", "- a\n\n      code\n- ", []],
    ["k-tab-fence", "bullet", "- a\n\n  ```\n  code\n  ```\n- ", []],
    ["e-code-after-list", "mixed", "-    a\n\n    code\n\n1) b", []],
    ["e-heading-quote-code", "numbered", "> # x\n    code\n\n1) b", []],
  ] as const).map(([id, kind, text, carets]) => ({ carets, id: `${kind}/dimensions/spec-v92/${id}`, kind, shape: "dimensions-spec-v92", text }));
}

/** Plan v154's family, after spec v92's group so that its ids stay: an item that opens inside a
 *  quote on its own marker line, which the newline key before its words leaves empty. Right after
 *  indented code the readers still hold that code open there (reviewer fixture v34), and right
 *  after a paragraph a blank line goes before it (reviewer fixture v35); a quote that opened on the
 *  line before is the control of each. */
export function sameLineQuoteTexts(): TextSpec[] {
  return ([
    ["q-code-same-line", "    code\n- > - b"],
    ["q-code-same-line-nested", "    code\n- > > - b"],
    ["q-code-top-same-line", "    code\n> - b"],
    ["q-code-earlier-line", "    code\n- >\n  > - b"],
    ["p-para-quote", "para\n- > - b"],
    ["p-para-quote-nested", "para\n- > > - b"],
    ["p-para-top-quote", "para\n> - b"],
    ["p-para-in-item", "- x\n\n  para\n  - > - b"],
    ["p-para-earlier-line", "para\n- >\n  > - b"],
  ] as const).map(([id, text]) => ({ id: `bullet/dimensions/same-line-quote/${id}`, kind: "bullet" as const, shape: "dimensions-same-line-quote", text }));
}

/** Plan v156's two families, after plan v154's group so that every earlier id stays. An item right
 *  after a link reference definition, which Dispatch's reader keeps open as it keeps a paragraph,
 *  so that no empty item starts right under it (`def-<holder>-<gap>`): at the top level (`top`,
 *  `[r]: /u` / `- b`), opening a quote on its marker line (`same-line-quote`, `- > - b`), inside a
 *  quote that opens on its line (`top-quote`, `> - b`), with the definition and the item in one
 *  quote (`in-quote`) or in one item (`in-item`), and no line or a blank line between them
 *  (`DEFINITION_GAPS`). And a line where a quote's `>` stands right before a list marker, whose
 *  item opens a second quote (`quote-<holder>-<marker>-<spacing>-<padding>`): at the top level or
 *  inside an item (`TIGHT_QUOTE_HOLDERS`), with bullets or numbers, no blank or, as the control, a
 *  space after the first `>` (`TIGHT_QUOTE_SPACINGS`), and a space or a tab after the outer marker
 *  (`TIGHT_QUOTE_PADDINGS`). Reviewer fixture v37's D-def, Q-nospace and control rows are cells of
 *  these families byte for byte. */
export const DEFINITION_HOLDERS = ["top", "same-line-quote", "top-quote", "in-quote", "in-item"] as const;
export const DEFINITION_GAPS = ["none", "blank"] as const;
export const TIGHT_QUOTE_HOLDERS = ["top", "item"] as const;
export const TIGHT_QUOTE_MARKERS = ["bullet", "numbered"] as const;
export const TIGHT_QUOTE_SPACINGS = ["none", "space"] as const;
export const TIGHT_QUOTE_PADDINGS = ["space", "tab"] as const;
export type DefinitionQuoteCell =
  | {
      readonly family: "definition";
      readonly holder: (typeof DEFINITION_HOLDERS)[number];
      readonly gap: (typeof DEFINITION_GAPS)[number];
      readonly textId: string;
    }
  | {
      readonly family: "quote";
      readonly holder: (typeof TIGHT_QUOTE_HOLDERS)[number];
      readonly marker: (typeof TIGHT_QUOTE_MARKERS)[number];
      readonly spacing: (typeof TIGHT_QUOTE_SPACINGS)[number];
      readonly padding: (typeof TIGHT_QUOTE_PADDINGS)[number];
      readonly textId: string;
    };

export function definitionQuoteMatrix(): { readonly cells: DefinitionQuoteCell[]; readonly texts: TextSpec[] } {
  const definitions = {
    "in-item": ["- [r]: /u", "", "  - b"],
    "in-quote": ["> [r]: /u", ">", "> - b"],
    "same-line-quote": ["[r]: /u", "", "- > - b"],
    top: ["[r]: /u", "", "- b"],
    "top-quote": ["[r]: /u", "", "> - b"],
  } as const;
  const cells: DefinitionQuoteCell[] = [];
  const texts: TextSpec[] = [];
  for (const holder of DEFINITION_HOLDERS)
    for (const gap of DEFINITION_GAPS) {
      const [definition, blank, item] = definitions[holder];
      const textId = `bullet/dimensions/definition-quote/def-${holder}-${gap}`;
      cells.push({ family: "definition", gap, holder, textId });
      texts.push({ id: textId, kind: "bullet", shape: "dimensions-definition-quote", text: [definition, ...(gap === "blank" ? [blank] : []), item].join("\n") });
    }
  for (const holder of TIGHT_QUOTE_HOLDERS)
    for (const marker of TIGHT_QUOTE_MARKERS)
      for (const spacing of TIGHT_QUOTE_SPACINGS)
        for (const padding of TIGHT_QUOTE_PADDINGS) {
          const token = marker === "bullet" ? "-" : "1.";
          const kind: Kind = marker === "bullet" ? "bullet" : holder === "top" ? "numbered" : "mixed";
          const textId = `${kind}/dimensions/definition-quote/quote-${holder}-${marker}-${spacing}-${padding}`;
          cells.push({ family: "quote", holder, marker, padding, spacing, textId });
          texts.push({
            id: textId,
            kind,
            shape: "dimensions-definition-quote",
            text: `${holder === "item" ? "- " : ""}>${spacing === "space" ? " " : ""}${token}${padding === "tab" ? "\t" : " "}> ${token} b`,
          });
        }
  return { cells, texts };
}

/** Plan v161's family, after plan v156's group so that every earlier id stays: an empty marker
 *  line right under Alpha's words, which the box reads as an empty item that holds Bravo
 *  (difference (2)) and raw GFM as Alpha's heading underline, then Bravo's own sublist holding
 *  Charlie (`H_CHAIN_SHAPES`): bullets (`plain`), numbered descendants (`numbered`), in a quote
 *  (`quoted`) and with a blank line before Charlie (`blank`). Reviewer fixture v39's H-chain-end,
 *  H-chain-end-num, H-chain-end-quote, H-chain-end-blank and H-chain-start rows are keys at
 *  places of these texts byte for byte. */
export const H_CHAIN_SHAPES = ["plain", "numbered", "quoted", "blank"] as const;
export interface HChainCell {
  readonly shape: (typeof H_CHAIN_SHAPES)[number];
  readonly textId: string;
}

export function hChainMatrix(): { readonly cells: HChainCell[]; readonly texts: TextSpec[] } {
  const cells: HChainCell[] = [];
  const texts: TextSpec[] = [];
  for (const shape of H_CHAIN_SHAPES) {
    const numbered = shape === "numbered";
    const kind: Kind = numbered ? "mixed" : "bullet";
    const textId = `${kind}/dimensions/h-chain/${shape}`;
    const lines = [
      "- Alpha",
      "  - ",
      numbered ? "    1. Bravo" : "    - Bravo",
      ...(shape === "blank" ? [""] : []),
      numbered ? "       1. Charlie" : "      - Charlie",
    ];
    cells.push({ shape, textId });
    texts.push({
      id: textId,
      kind,
      shape: "dimensions-h-chain",
      text: lines.map((line) => (shape === "quoted" ? `> ${line}` : line)).join("\n"),
    });
  }
  return { cells, texts };
}

/** Plan v164 and v165's family, after plan v161's group so that every earlier id stays: reviewer
 *  fixture v43's N1 and N2 inputs (`RAW_INTENT_INPUTS`), where the box reads an item at the
 *  newline key's marker that raw GFM reads in another item, or as words or a heading underline
 *  of the item above. Each of the fourteen N rows (`RAW_INTENT_ROWS`) is the newline key at an
 *  exact offset of one of these texts; an offset at no named place of its text is one of that
 *  text's exact carets. */
export const RAW_INTENT_INPUTS = [
  "num", "bul-num", "star-num", "chain-para", "chain-para-star", "num-quote",
  "dash-chain", "num-start", "star-start", "plus-start", "star-chain-dash", "para-sublist",
] as const;
export const RAW_INTENT_ROWS: readonly { readonly row: string; readonly input: (typeof RAW_INTENT_INPUTS)[number]; readonly caret: number }[] = [
  { caret: 19, input: "num", row: "N1-num-end" },
  { caret: 16, input: "bul-num", row: "N1-bul-num-end" },
  { caret: 15, input: "bul-num", row: "N1-bul-num-start" },
  { caret: 14, input: "star-num", row: "N1-star-num-end" },
  { caret: 14, input: "chain-para", row: "N1-chain-para-end" },
  { caret: 13, input: "chain-para-star", row: "N1-chain-para-star" },
  { caret: 25, input: "num-quote", row: "N1-num-end-quote" },
  { caret: 18, input: "dash-chain", row: "N1-dash-chain-end" },
  { caret: 17, input: "dash-chain", row: "N1-dash-chain-start" },
  { caret: 21, input: "num-start", row: "N2-num-start" },
  { caret: 15, input: "star-start", row: "N2-star-start" },
  { caret: 15, input: "plus-start", row: "N2-plus-start" },
  { caret: 14, input: "star-chain-dash", row: "N2-star-chain-dash" },
  { caret: 21, input: "para-sublist", row: "N2-para-sublist" },
];
export interface RawIntentCell {
  readonly input: (typeof RAW_INTENT_INPUTS)[number];
  readonly textId: string;
}

export function rawIntentMatrix(): { readonly cells: RawIntentCell[]; readonly texts: TextSpec[] } {
  const inputs: Record<(typeof RAW_INTENT_INPUTS)[number], readonly [kind: Kind, text: string, carets: readonly { readonly item: number; readonly offset: number }[]]> = {
    "bul-num": ["mixed", "- A\n  1. \n  2. C", [{ item: 0, offset: 15 }]],
    "chain-para": ["bullet", "- A\n  - \n    C", [{ item: 0, offset: 14 }]],
    "chain-para-star": ["bullet", "- A\n  *\n    C", []],
    "dash-chain": ["mixed", "- A\n  - -\n    2. C", [{ item: 1, offset: 17 }]],
    num: ["numbered", "1. A\n   1. \n   2. C", []],
    "num-quote": ["numbered", "> 1. A\n>    1. \n>    2. C", []],
    "num-start": ["numbered", "1. A\n   1. \n      1. C", []],
    "para-sublist": ["bullet", "- A\n  - \n    B\n    - D", []],
    "plus-start": ["bullet", "+ A\n  + \n    + C", []],
    "star-chain-dash": ["bullet", "- A\n  *\n    - C", []],
    "star-num": ["mixed", "- A\n  *\n  2. C", []],
    "star-start": ["bullet", "* A\n  * \n    * C", []],
  };
  const cells: RawIntentCell[] = [];
  const texts: TextSpec[] = [];
  for (const input of RAW_INTENT_INPUTS) {
    const [kind, text, carets] = inputs[input];
    const textId = `${kind}/dimensions/raw-intent/${input}`;
    cells.push({ input, textId });
    texts.push({ ...(carets.length > 0 ? { carets } : {}), id: textId, kind, shape: "dimensions-raw-intent", text });
  }
  return { cells, texts };
}

export function newlineIntentTexts(): TextSpec[] {
  return ([
    ["f1-child", "bullet", "- A\n  *\n    - ‸C\n      - D"],
    ["f1-numbered", "numbered", "1. A\n   1. \n      1. ‸C\n         1. D"],
    ["f1-above-holder", "mixed", "- Z\n  - \n    1. A\n       1. \n          1. ‸C"],
    ["f1-inside-holder", "numbered", "1. A\n   1. \n      1. ‸C\n      2. D\n         1. "],
    ["f2-numbered-levels", "numbered", "1. A\n   1.\n      1.\n         1. ‸C"],
    ["f2-bullet-levels", "bullet", "- A\n  *\n    *\n      - ‸C"],
    ["f2-star-quote", "bullet", "- A\n  *\n    > - ‸C"],
    ["f2-plus-quote", "bullet", "+ A\n  +\n    > - ‸C"],
    ["f3-empty", "bullet", "- Alpha\n\n  - ‸\n    - Bravo"],
    ["f3-empty-paragraph", "bullet", "- Alpha\n\n  - ‸\n    - Bravo\n\n    later"],
    ["f3-star-run", "bullet", "* Alpha\n  * \n    * ‸\n      * Bravo"],
    ["f3-plus-run", "bullet", "+ Alpha\n  + \n    + ‸\n      + Bravo"],
    ["f3-numbered-run", "numbered", "1. Alpha\n   1. \n      1. ‸\n         1. Bravo"],
    ["f3-mixed-run", "bullet", "- Alpha\n  *\n    - ‸\n      - Bravo"],
    ["f3-lift-dashes", "bullet", "- Alpha\n  - - ‸\n      - Bravo"],
    ["f3-lift-stars", "bullet", "* Alpha\n  * * ‸\n      * Bravo"],
    ["f3-lift-numbers", "numbered", "1. Alpha\n   1. 1. ‸\n         1. Bravo"],
    ["f4-quoted", "mixed", "> - b\n>   1. -‸"],
    ["f4-tab", "mixed", "- A\n\t1. -‸"],
    ["f4-numbered", "mixed", "1. A\n   * \n      2. ‸"],
    ["f6-code", "bullet", "- A\n  - -\n\n        code\n    - ‸C"],
    ["o1-later-paragraph", "bullet", "- One\n\n  Two‸"],
    ["o2-later-paragraph", "bullet", "- One\n\n  ‸Two"],
    ["o2-later-numbered", "numbered", "1. One\n\n   ‸Two"],
    ["o3-nonlast-chain", "bullet", "- Alpha\n  - ‸\n    - Bravo\n  - Tail"],
  ] as const).map(([name, kind, marked]) => ({
    exactCarets: [marked.indexOf("‸")],
    id: `${kind}/dimensions/newline-intent/${name}`,
    kind,
    shape: "dimensions-newline-intent",
    text: marked.replace("‸", ""),
  }));
}

export function thematicMarkerTexts(): TextSpec[] {
  return ([
    ["dash-adjacent", "- - - Bravo\n    - Charlie\n    * Delta", 6],
    ["star-adjacent", "* * * Bravo\n    * Charlie\n    - Delta", 6],
    ["dash-recursive", "- - - - Bravo\n      - Charlie\n      * Delta", 8],
    ["star-recursive", "* * * * Bravo\n      * Charlie\n      - Delta", 8],
  ] as const).map(([name, text, caret]) => ({
    exactCarets: [caret],
    id: `bullet/dimensions/thematic-marker/${name}`,
    kind: "bullet" as const,
    shape: "dimensions-thematic-marker",
    text,
  }));
}

/** Pass-list seeds whose exact text no earlier group holds. Their ids name the list a person kept:
 *  the tester's section-4 shapes, and the reviewer's fixture rows that section names. A source
 *  caret not at a usual place is pressed as an exact caret, for the key the source names. */
export function seedTexts(): TextSpec[] {
  return [
    { id: "seeds/tester/kept-task-box-line-numbered", kind: "numbered", shape: "seeds-tester", text: "9. [ ]\n   more\n   even", carets: [{ item: 0, offset: 0 }, { item: 0, offset: 7 }] },
    { id: "seeds/tester/kept-task-box-line-quoted", kind: "task", shape: "seeds-tester", text: "> - [ ]\n>   more", carets: [{ item: 0, offset: 2 }, { item: 0, offset: 7 }] },
    { id: "seeds/tester/two-markers", kind: "bullet", shape: "seeds-tester", text: "- Alpha\n- - Bravo" },
    { id: "seeds/tester/two-markers-kid", kind: "bullet", shape: "seeds-tester", text: "- Alpha\n- - Bravo\n    - Kid" },
    { id: "seeds/tester/two-markers-second", kind: "bullet", shape: "seeds-tester", text: "- Alpha\n- - Bravo\n  - Second" },
    { id: "seeds/tester/v197-fence-boundary", kind: "bullet", shape: "seeds-tester", text: "- ```\n- \n\n  - \n  ```\n- Charlie", carets: [{ item: 1, offset: 6 }, { item: 1, offset: 7 }, { item: 1, offset: 8 }] },
    { id: "seeds/tester/v199-hard-break", kind: "bullet", shape: "seeds-tester", text: "- Alpha\n  - Zed\\\n    \\\n    More\n\n    - Bravo\n\n    Para\n- Charlie\n", carets: [{ item: 1, offset: 23 }] },
    { id: "seeds/tester/v202-empty-link", kind: "bullet", shape: "seeds-tester", text: "- Alpha\n  - Zed\\\n    \\\n    []()\n  - More\n\n    - Bravo\n\n    Para\n- Charlie\n", carets: [{ item: 2, offset: 36 }] },
    { id: "seeds/tester/v203-closing-fence-input", kind: "task", shape: "seeds-tester", text: "* [ ] Zero\n  * [ ] Alpha\n  *\n  [y]   ```\n    x\n    ```\n*\n* [x] ZedBravo\n", carets: [{ item: 3, offset: 55 }] },
    { id: "seeds/tester/v203-closing-fence", kind: "task", shape: "seeds-tester", text: "* [ ] Zero\n  * [ ] Alpha\n  *\n  [y]   ```\n    x\n    ```\n  ```\n\n\n\n* [x] ZedBravo\n" },
    { id: "seeds/tester/v204-fence-reduced", kind: "bullet", shape: "seeds-tester", text: "- Alpha\n  ```\n-\n- Bravo\n\n# Protected\n\noutside\n", carets: [{ item: 1, offset: 14 }] },
    { id: "seeds/tester/v204-fence-tilde", kind: "bullet", shape: "seeds-tester", text: "- Alpha\n    ~~~~~lang\n    body\n-\n- Bravo\n", carets: [{ item: 1, offset: 31 }] },
    { id: "seeds/tester/v204-fence-closed", kind: "bullet", shape: "seeds-tester", text: "- Alpha\n  ```\n  ```\n-\n- Bravo\n", carets: [{ item: 1, offset: 20 }] },
    { id: "seeds/tester/v212-witness", kind: "numbered", shape: "seeds-tester", text: "1. A\n   1. \n      1. \n      2. C\n         1. D", carets: [{ item: 0, offset: 33 }] },
    { id: "seeds/tester/v217-div-split", kind: "bullet", shape: "seeds-tester", text: "- a<div> y", carets: [{ item: 0, offset: 3 }] },
    {
      id: "seeds/tester/v33-o4-inner-holds-nothing", kind: "bullet", shape: "seeds-tester", text: "- Alpha\n  - - \n    - Bravo",
      carets: [8, 9, 10, 11, 12, 13, 14].map((offset) => ({ item: 1, keys: ["Enter", "Tab", "Shift-Tab"] as const, offset })),
    },
    { id: "seeds/tester/v35-box-words", kind: "task", shape: "seeds-tester", text: "- [x]\n  words", carets: [{ item: 0, offset: 0 }] },
    { id: "seeds/tester/v37-line12-lazy-quote", kind: "mixed", shape: "seeds-tester", text: ">   1.\n> a\n  > - a\n    - -\n>   -" },
    { id: "seeds/tester/v37-line12-quoted-cascade", kind: "bullet", shape: "seeds-tester", text: ">* a\n\t- 1.\n>     + a\n>         +" },
    { id: "seeds/tester/v37-line27-held-code", kind: "bullet", shape: "seeds-tester", text: "- a\n  -\n\n      code\n  - > - \n    > - b", carets: [{ item: 2, offset: 35 }] },
    { id: "seeds/tester/v37-line27-control", kind: "mixed", shape: "seeds-tester", text: "- A\n  1.\n  2. C\n\n  3. |", carets: [{ item: 1, offset: 23 }] },
    { id: "seeds/tester/f3-outside-capture", kind: "bullet", shape: "seeds-tester", text: "-   a\n\n    - x\n\n  b", carets: [{ item: 0, offset: 5 }] },
    { id: "seeds/tester/f3-lazy-outside", kind: "bullet", shape: "seeds-tester", text: "-   a\n\n    - x\n  b", carets: [{ item: 0, offset: 5 }] },
    { id: "seeds/tester/f4-continuation-end", kind: "bullet", shape: "seeds-tester", text: "- a\n  b\n  c" },
    { id: "seeds/tester/v37-line37-task-run", kind: "task", shape: "seeds-tester", text: "- Parent\n- First\n  - - [ ] \n  - Tail", carets: [{ item: 3, offset: 23 }] },
    { id: "seeds/tester/v37-line37-chains", kind: "bullet", shape: "seeds-tester", text: "- a\n  - - \n  b\n  - - \n  b\n  - - \n  b" },
    {
      id: "seeds/tester/v37-line37-v1", kind: "mixed", shape: "seeds-tester",
      text: "- a\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x", carets: [{ item: 2, offset: 11 }],
    },
    { id: "seeds/tester/v37-line37-chains-numbered", kind: "mixed", shape: "seeds-tester", text: "- a\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1." },
    { id: "seeds/tester/v37-line54-numbered", kind: "mixed", shape: "seeds-tester", text: "9. a\n\n   - " },
    { id: "seeds/tester/v37-line54-own-line", kind: "task", shape: "seeds-tester", text: "* a\n*  b\n\n\n     - \n         - [ ] t\n      <div>\n- [ ] t", carets: [{ item: 1, offset: 8 }] },
    { id: "seeds/tester/v40-split-code", kind: "bullet", shape: "seeds-tester", text: "- a b\n\n      code", carets: [{ item: 0, offset: 3 }] },
    { id: "seeds/tester/v40-p-lift-para", kind: "bullet", shape: "seeds-tester", text: "- P\n  - B\n  -\npara", carets: [{ item: 2, offset: 13 }] },
    { id: "seeds/reviewer/t-new-task-tab", kind: "task", shape: "seeds-reviewer", text: "- [ ]\tb", carets: [{ item: 0, keys: ["Enter"], offset: 7 }] },
    { id: "seeds/reviewer/t-new-task-tab-checked", kind: "task", shape: "seeds-reviewer", text: "- [x]\tb\n- c", carets: [{ item: 0, keys: ["Enter"], offset: 7 }] },
    { id: "seeds/reviewer/h-quote-tab-pre", kind: "bullet", shape: "seeds-reviewer", text: "- z\n  - a\n    >\t<pre>\n    >\tx\n    >\t</pre>", carets: [{ item: 1, keys: ["Shift-Tab"], offset: 8 }] },
    { id: "seeds/reviewer/h-quote-tab-div", kind: "bullet", shape: "seeds-reviewer", text: "- z\n  - a\n    >\t<div>\n    >\tx\n    >\t</div>", carets: [{ item: 1, keys: ["Shift-Tab"], offset: 8 }] },
    { id: "seeds/reviewer/h-quote-tab-blank", kind: "bullet", shape: "seeds-reviewer", text: "- z\n  - a\n\n    >\t<pre>\n    >\tx\n    >\t</pre>", carets: [{ item: 1, keys: ["Shift-Tab"], offset: 8 }] },
    { id: "seeds/reviewer/h-quote-tab-words", kind: "bullet", shape: "seeds-reviewer", text: "- z\n  - a\n    >\tb\n    >\n    >\t<pre>\n    >\tx\n    >\t</pre>", carets: [{ item: 1, keys: ["Shift-Tab"], offset: 8 }] },
    { id: "seeds/reviewer/h-quote-tab-empty", kind: "bullet", shape: "seeds-reviewer", text: "- z\n  - a\n\n    >\t\n    >\t<pre>\n    >\tx\n    >\t</pre>", carets: [{ item: 1, keys: ["Shift-Tab"], offset: 8 }] },
    { id: "seeds/reviewer/h-quote-tab-tab-control", kind: "bullet", shape: "seeds-reviewer", text: "- z\n- a\n  >\t<pre>\n  >\tx\n  >\t</pre>", carets: [{ item: 1, keys: ["Tab"], offset: 6 }] },
    { id: "seeds/reviewer/t-task-start", kind: "task", shape: "seeds-reviewer", text: "- [x]\ta", carets: [{ item: 0, keys: ["Enter"], offset: 6 }] },
    { id: "seeds/reviewer/t-task-start-spaces", kind: "task", shape: "seeds-reviewer", text: "- [ ]   a b", carets: [{ item: 0, keys: ["Enter"], offset: 8 }] },
    { id: "seeds/reviewer/t-task-start-numbered", kind: "numbered", shape: "seeds-reviewer", text: "1. [x]\ta", carets: [{ item: 0, keys: ["Enter"], offset: 7 }] },
    { id: "seeds/reviewer/t-task-start-quote", kind: "task", shape: "seeds-reviewer", text: "> - [x]\ta", carets: [{ item: 0, keys: ["Enter"], offset: 8 }] },
    { id: "seeds/reviewer/t-task-start-space", kind: "task", shape: "seeds-reviewer", text: "- [x] a", carets: [{ item: 0, keys: ["Enter"], offset: 6 }] },
    { id: "seeds/reviewer/t-lift-tab", kind: "task", shape: "seeds-reviewer", text: "- a\n  - [x] b\n  - [x]\t", carets: [{ item: 2, keys: ["Enter"], offset: 22 }] },
  ];
}

/** What the words of a nested item open with in `nestedMarkerWordsTexts`: list markers and a task
 *  box. On a line that interrupts the paragraph above it, GFM reads a number other than 1 as words
 *  and a bullet with words as a list; under a line with no words it reads both as a list. */
export const NESTED_MARKER_OPENERS = [
  ["number-dot", "2."],
  ["number-paren", "3)"],
  ["number-wide", "10."],
  ["dash", "-"],
  ["plus", "+"],
  ["box-number", "[ ] 2."],
] as const;

/** A nested item at depth 2 or 3 whose words open with list syntax (`NESTED_MARKER_OPENERS`), under
 *  bullet, numbered and task parents: `- Alpha` / `  - Bravo` / `    - 2. Charlie` and its kin.
 *  Enter at the end of the parent's words puts an empty marker line above such an item, so words
 *  that open with a number other than 1 read as a list there unless the key escapes them. */
export function nestedMarkerWordsTexts(): TextSpec[] {
  return (["bullet", "numbered", "task"] as const).flatMap((kind) =>
    ([2, 3] as const).flatMap((depth) =>
      NESTED_MARKER_OPENERS.map(([name, lead]) => ({
        id: `${kind}/nested-marker-words/depth-${depth}-${name}`,
        kind,
        shape: "nested-marker-words",
        text: write(kind, [...Array.from({ length: depth - 1 }, (_, index) => ({ item: index + 1 })), { item: depth, lead }]),
      }))
    )
  );
}

/** Where `footnoteListTexts` puts a footnote definition whose label line opens a list: the lines
 *  before it, the containers that open its label's line and each later line of it, and the lines
 *  after it. A later line of a definition holds its content 4 columns past where the label
 *  stands, whatever the label's width, so its list's later lines stand past that. */
export const FOOTNOTE_HOLDERS = [
  ["item", [], "- ", "  ", []],
  ["item-numbered", [], "1. ", "   ", []],
  ["item-2", ["- x"], "  - ", "    ", []],
  ["item-2-numbered", ["1. x"], "   1. ", "      ", []],
  ["quote", [], "> ", "> ", []],
  ["quote-2", [], "> > ", "> > ", []],
  ["quote-in-item", [], "- > ", "  > ", []],
  ["item-in-quote", [], "> - ", ">   ", []],
  ["sibling", ["- x"], "- ", "  ", []],
  ["later", ["- x", ""], "  ", "  ", []],
  ["later-sibling", ["- x", ""], "  ", "  ", ["- y"]],
] as const;

/** The list a definition opens on its label line, in each kind and shape: one item, a second item
 *  after it, and a sublist under it, its lines as they stand inside the definition. */
export const FOOTNOTE_LIST_SHAPES = ["one", "second", "sublist"] as const;
const FOOTNOTE_LISTS: Readonly<Record<Exclude<Kind, "mixed">, Readonly<Record<(typeof FOOTNOTE_LIST_SHAPES)[number], readonly string[]>>>> = {
  bullet: { one: ["- a"], second: ["- a", "- b"], sublist: ["- a", "  - b"] },
  numbered: { one: ["1. a"], second: ["1. a", "2. b"], sublist: ["1. a", "   1. b"] },
  task: { one: ["- [ ] a"], second: ["- [ ] a", "- [x] b"], sublist: ["- [ ] a", "  - [x] b"] },
};

/** A footnote definition whose label line opens a list (`FOOTNOTE_LIST_SHAPES`), in each holder of
 *  `FOOTNOTE_HOLDERS`: the keys act on that list inside the definition, its later lines and the
 *  new lines a key writes taking the definition's 4 columns. Each text ends with a line break, as
 *  the reports that found the newline key throwing on `- [^1]: - a` wrote them. */
export function footnoteListTexts(): TextSpec[] {
  return (["bullet", "numbered", "task"] as const).flatMap((kind) =>
    FOOTNOTE_HOLDERS.flatMap(([holder, before, label, later, after]) =>
      FOOTNOTE_LIST_SHAPES.map((shape) => {
        const [first, ...rest] = FOOTNOTE_LISTS[kind][shape];
        const lines = [...before, `${label}[^1]: ${first}`, ...rest.map((line) => `${later}    ${line}`), ...after];
        return { id: `${kind}/footnote-list/${holder}-${shape}`, kind, shape: "footnote-list", text: `${lines.join("\n")}\n` };
      })
    )
  );
}

/** The lists of `listRespellTexts`, by kind and by how many lists follow the old list in the
 *  parent item: `b`'s sublist `c` and the list `d` after `b`'s list share a mark, and `e`'s list,
 *  where there is one, uses the mark `d`'s does not. Shift+Tab on `b` puts `d`'s list right after
 *  `c`'s, in `b`, where the editor keeps each list apart: the key writes `d`'s items with another
 *  mark, one `e`'s list does not use where one is left, and where the other delimiter is `e`'s
 *  own, `e`'s list takes the other delimiter in turn. */
export const LIST_RESPELL_FOLLOWING = ["one", "two"] as const;
const LIST_RESPELL_LISTS: Readonly<Record<"bullet" | "numbered", Readonly<Record<(typeof LIST_RESPELL_FOLLOWING)[number], readonly string[]>>>> = {
  bullet: { one: ["- a", "  - b", "    * c", "  * d"], two: ["- a", "  - b", "    * c", "  * d", "  + e"] },
  numbered: { one: ["1. a", "   1. b", "      1) c", "   5) d"], two: ["1. a", "   1. b", "      1) c", "   5) d", "   7. e"] },
};

/** Where `listRespellTexts` puts those lists: at the top level, in a quote, and in a footnote
 *  definition whose label line opens them. */
export const LIST_RESPELL_HOLDERS = ["top", "quote", "footnote"] as const;

/** A Shift+Tab whose lifted item's last list would join the list that follows the old list in the
 *  parent item (`LIST_RESPELL_LISTS`), in each holder of `LIST_RESPELL_HOLDERS`. */
export function listRespellTexts(): TextSpec[] {
  return (["bullet", "numbered"] as const).flatMap((kind) =>
    LIST_RESPELL_HOLDERS.flatMap((holder) =>
      LIST_RESPELL_FOLLOWING.map((following) => {
        const lines = LIST_RESPELL_LISTS[kind][following];
        const held = holder === "top" ? lines : holder === "quote" ? lines.map((line) => `> ${line}`)
          : lines.map((line, index) => (index === 0 ? `[^1]: ${line}` : `    ${line}`));
        return { id: `${kind}/list-respell/${holder}-${following}`, kind, shape: "list-respell", text: held.join("\n") };
      })
    )
  );
}

/** Where `tabBoxTexts` puts its lists: at the top level, in a quote, and in a footnote definition
 *  whose label line opens them. */
export const TAB_BOX_HOLDERS = ["top", "quote", "footnote"] as const;

/** The shapes of `tabBoxTexts`. GFM reads `[\t]` as a task's box
 *  only where its tab takes one column, and tab stops count from the line's start. A split of the
 *  numbered item `a` whose number gains a digit moves `b`'s line one column right: in `task` that
 *  move would make a task's box words, so the key changes nothing; in `words` it would make words a
 *  task's box, so the key writes a backslash before it. `space-box` holds a `[ ]` box, which any
 *  column reads as a task's, and `kept-column` a task's `[\t]` box under a number that gains no
 *  digit, whose line keeps its column. Each holder's indent puts the tab where the shape needs it. */
export const TAB_BOX_SHAPES = ["task", "words", "space-box", "kept-column"] as const;
const TAB_BOX_LISTS: Readonly<Record<(typeof TAB_BOX_HOLDERS)[number], Readonly<Record<(typeof TAB_BOX_SHAPES)[number], string>>>> = {
  top: { task: "99. a\n    - [\t] b", words: "9. a\n   - [\t] b", "space-box": "99. a\n    - [ ] b", "kept-column": "1. a\n    - [\t] b" },
  quote: { task: "> 99. a\n>       - [\t] b", words: "> 9. a\n>      - [\t] b", "space-box": "> 99. a\n>       - [ ] b", "kept-column": "> 1. a\n>       - [\t] b" },
  footnote: {
    task: "[^1]: 99. a\n        - [\t] b",
    words: "[^1]: 9. a\n       - [\t] b",
    "space-box": "[^1]: 99. a\n        - [ ] b",
    "kept-column": "[^1]: 1. a\n        - [\t] b",
  },
};

/** A numbered item whose later line opens an item's words with a box (`TAB_BOX_LISTS`), in each
 *  holder of `TAB_BOX_HOLDERS`: only a number moves that line. */
export function tabBoxTexts(): TextSpec[] {
  return TAB_BOX_HOLDERS.flatMap((holder) =>
    TAB_BOX_SHAPES.map((shape) => ({ id: `numbered/tab-box/${holder}-${shape}`, kind: "numbered" as const, shape: "tab-box", text: TAB_BOX_LISTS[holder][shape] }))
  );
}

/** The HTML blocks of `closedHtmlTexts`, the controls of the open-HTML refusal: blocks that end
 *  themselves, so an O5 to O7 change on the empty item right after them still moves; a comment
 *  closed on its line or on a later one, and a `<div>` (kind 6), which a blank line ends. An open
 *  block of kinds 1 to 5 has no text here: the editor holds it as a paragraph whose stored
 *  Markdown reads otherwise, so the comparison cannot judge it (`openHtmlControls` in
 *  `fixtures.ts` checks the model's rule there). */
export const CLOSED_HTML_BLOCKS: Readonly<Record<string, readonly string[]>> = {
  "closed-comment": ["<!-- x -->"],
  "comment-closed-later": ["<!--", "-->"],
  div: ["<div>"],
};

/** Where `closedHtmlTexts` puts its list: at the top level, in an item, in a quote in an item, and
 *  in a footnote definition whose label line opens it. */
export const CLOSED_HTML_HOLDERS = ["top", "item", "item-quote", "footnote"] as const;

/** A list `y`, empty, `x` whose item `y` holds an HTML block of `CLOSED_HTML_BLOCKS` right before
 *  the empty item, in each holder of `CLOSED_HTML_HOLDERS`, in bullet, numbered and task lists; a
 *  task list's empty item is a bare marker, since a box alone is a line of its own. */
export function closedHtmlTexts(): TextSpec[] {
  return (["bullet", "numbered", "task"] as const).flatMap((kind) =>
    CLOSED_HTML_HOLDERS.flatMap((holder) =>
      Object.entries(CLOSED_HTML_BLOCKS).map(([block, html]) => {
        const marker = (number: number) => (kind === "numbered" ? `${number}. ` : "- ");
        const words = (number: number, word: string) => `${marker(number)}${kind === "task" ? "[ ] " : ""}${word}`;
        const list = [words(1, "y"), ...html.map((line) => `${" ".repeat(marker(1).length)}${line}`), marker(2), words(3, "x")];
        const outer = kind === "numbered" ? "1. " : "- ";
        const lines =
          holder === "top" ? list
          : holder === "item" ? [`${outer}a`, ...list.map((line) => `${" ".repeat(outer.length)}${line}`)]
          : holder === "item-quote" ? list.map((line, index) => `${index === 0 ? outer : " ".repeat(outer.length)}> ${line}`)
          : list.map((line, index) => (index === 0 ? `[^1]: ${line}` : `    ${line}`));
        return { id: `${kind}/closed-html/${holder}-${block}`, kind, shape: "closed-html", text: lines.join("\n") };
      })
    )
  );
}

/** The outer markers of `boxBelowSweepTexts`: three whose number gains a digit where the newline
 *  key splits their item, and two that do not. */
export const BOX_BELOW_OUTER: Readonly<Record<string, string>> = { "9-dot": "9. ", "99-dot": "99. ", "9-paren": "9) ", dash: "- ", "1-dot": "1. " };
/** The bare markers of `boxBelowSweepTexts`' sublist item. */
export const BOX_BELOW_SUBLIST: Readonly<Record<string, string>> = { dash: "-", star: "*", "1-dot": "1." };
/** The task boxes that open that item's words on the line under its bare marker. */
export const BOX_BELOW_BOXES: Readonly<Record<string, string>> = { unchecked: "[ ]", checked: "[x]" };
/** What stands between the outer item's words and the blank line before the sublist: nothing, an
 *  item `- b` whose sublist it is, or a second line of the outer item's words. */
export const BOX_BELOW_CONTEXTS = ["blank", "item", "words"] as const;

/** A sublist item whose words open with a task's box on the line under its bare marker, after a
 *  blank line, under an outer item of each marker of `BOX_BELOW_OUTER`, at the top level or in a
 *  quote: `9. a` / blank / `   -` / `     [ ] c` and its kin. Where the newline key's split of the
 *  outer item gives its number a digit, the bare marker's line moves, and a space after that
 *  marker would make the box words. */
export function boxBelowSweepTexts(): TextSpec[] {
  return Object.entries(BOX_BELOW_OUTER).flatMap(([outerName, outer]) =>
    (["plain", "quote"] as const).flatMap((holder) =>
      BOX_BELOW_CONTEXTS.flatMap((context) =>
        Object.entries(BOX_BELOW_SUBLIST).flatMap(([subName, sub]) =>
          Object.entries(BOX_BELOW_BOXES).map(([boxName, box]) => {
            const indent = " ".repeat(outer.length);
            const at = context === "item" ? `${indent}  ` : indent;
            const between = context === "item" ? [`${indent}- b`] : context === "words" ? [`${indent}w`] : [];
            const lines = [`${outer}a`, ...between, "", `${at}${sub}`, `${at}${" ".repeat(sub.length + 1)}${box} c`];
            const kind = outer === "- " ? "bullet" : "numbered";
            const text = (holder === "quote" ? lines.map((line) => (line === "" ? ">" : `> ${line}`)) : lines).join("\n");
            return { id: `${kind}/box-below-sweep/${holder}-${outerName}-${context}-${subName}-${boxName}`, kind, shape: "box-below-sweep", text };
          })
        )
      )
    )
  );
}

/** The selections of a `tabBoxBelowTexts` text with a task box: each offset of the box's line up to
 *  the task's words (its start, its indent and quotes, the marker where the box is on the marker
 *  line, the box itself and the blanks after it) is one end, the end of the words line the other;
 *  or, with `from`, a selection from the start of that word to each such offset. */
function boxLineSelections(text: string, from?: string): { readonly from: number; readonly to: number }[] {
  const box = /\[[ xX\t]\]/.exec(text);
  if (box === null) throw new Error(`no task box in ${JSON.stringify(text)}`);
  const lineStart = text.lastIndexOf("\n", box.index) + 1;
  const lineEnd = text.indexOf("\n", box.index) === -1 ? text.length : text.indexOf("\n", box.index);
  const words = box.index + 3 + (/^[ \t]*(?:\n[ \t>]*)?/.exec(text.slice(box.index + 3))?.[0].length ?? 0);
  const wordsEnd = text.indexOf("\n", words) === -1 ? text.length : text.indexOf("\n", words);
  const ends = Array.from({ length: Math.min(words, lineEnd) - lineStart + 1 }, (_, index) => lineStart + index);
  return from === undefined ? ends.map((end) => ({ from: end, to: wordsEnd })) : ends.map((end) => ({ from: text.indexOf(from), to: end }));
}

/** Texts whose items open their words with a task box or with `[\t]`, which Tab and Shift+Tab move,
 *  at the top level, in a quote and in a footnote definition. `selection-*`: a task box below a bare
 *  marker, and three controls with the box on the marker line, each with selections that end on the
 *  box's line before the task's words (`boxLineSelections`), where the editor keeps the task.
 *  `joined-*`: `[\t]` words at the content column under a bare marker, which the move joins onto the
 *  marker line, where a tab one column wide makes them a task, so they take a backslash; controls
 *  with a blank after the marker, and boxes that were tasks and would become words, which change
 *  nothing. `moved-*`: `[\t]` words on a marker line, of the moved item or a descendant, that the
 *  move puts at a column where GFM reads a task, and controls where a task would become words. */
export function tabBoxBelowTexts(): TextSpec[] {
  const selected: readonly (readonly [string, string, string?])[] = [
    ["selection-plain", "- a\n-\n  [x] q"],
    ["selection-nested", "- a\n  - b\n  -\n    [x] q"],
    ["selection-quote", "> - a\n>   - b\n>   -\n>     [x] q"],
    ["selection-footnote", "[^1]: - a\n    -\n      [x] q"],
    ["selection-box-alone", "- a\n-\n  [x]\n  q"],
    ["selection-numbered", "1. a\n2.\n   [ ] q"],
    ["selection-after-item", "- a\n- b\n-\n  [x] q", "b"],
    ["selection-marker-line", "- a\n- [x] q"],
    ["selection-marker-line-nested", "- a\n  - b\n  - [x] q"],
    ["selection-marker-line-after-item", "- a\n- b\n- [x] q", "b"],
  ];
  const plain: readonly (readonly [string, string])[] = [
    ["joined-numbered", "1. Al0x\n2.\n   [\t] Qu9x"],
    ["joined-nested", "- Pa0x\n  - Al0x\n  -\n    [\t] Qu9x"],
    ["joined-quote", "> - Al0x\n> -\n>   [\t] Qu9x"],
    ["joined-footnote-nested", "[^1]: - Pa0x\n      - Al0x\n      -\n        [\t] Qu9x"],
    ["joined-footnote-numbered", "[^1]: 1. Al0x\n    2.\n       [\t] Qu9x"],
    ["joined-blank-after-marker", "- Pa0x\n  - Al0x\n  - \n    [\t] Qu9x"],
    ["joined-footnote-blank-after-marker", "[^1]: - Pa0x\n      - Al0x\n      - \n        [\t] Qu9x"],
    ["joined-task", "- Al0x\n-\n  [\t] Qu9x"],
    ["joined-task-quote", "> - Pa0x\n>   - Al0x\n>   -\n>     [\t] Qu9x"],
    ["joined-task-footnote", "[^1]: - Al0x\n    -\n      [\t] Qu9x"],
    ["joined-task-lift", "- Pa0x\n  - Al0x\n    - Br1x\n    -\n      [\t] Qu9x"],
    ["joined-deep", "*\n  [X]\n  W4x\n  - W2x\n    1. [X] W0x\n    2.\n       [\t] W1x\n  - W3x\n*"],
    ["moved-lift", "- Al0x\n  - [\t] Qu9x"],
    ["moved-numbered", "1. Al0x\n2. [\t] Qu9x"],
    ["moved-descendant", "- Al0x\n- Br1x\n  - [\t] Qu9x"],
    ["moved-quote", "> - Al0x\n> - [\t] Qu9x"],
    ["moved-quote-nested", "> - Al0x\n>   - Br1x\n>     - [\t] Qu9x"],
    ["moved-footnote-lift", "[^1]: - Al0x\n      - [\t] Qu9x"],
    ["moved-footnote-descendant", "[^1]: - Al0x\n    - Br1x\n      - [\t] Qu9x"],
    ["moved-footnote-numbered", "[^1]: 1. Al0x\n    2. [\t] Qu9x"],
    ["moved-task", "- Al0x\n- [\t] Qu9x"],
    ["moved-task-lift", "- Al0x\n  - Br1x\n    - [\t] Qu9x"],
    ["moved-task-quote", "> - Al0x\n>   - [\t] Qu9x"],
    ["moved-task-footnote", "[^1]: - Al0x\n    - [\t] Qu9x"],
  ];
  return [
    ...selected.map(([name, text, from]) => ({ id: `${outerKind(text)}/tab-box-below/${name}`, kind: outerKind(text), selections: boxLineSelections(text, from), shape: "tab-box-below", text })),
    ...plain.map(([name, text]) => ({ id: `${outerKind(text)}/tab-box-below/${name}`, kind: outerKind(text), shape: "tab-box-below", text })),
  ];
}

/** The kind of a text by its first list marker, a quote or a footnote label before it aside. */
function outerKind(text: string): Kind {
  return /^(?:> )?(?:\[\^\d\]: +)?\d/.test(text) ? "numbered" : "bullet";
}

/** Two or three `[\t]` words, each opening a sublist item's words, under a number that gains a
 *  digit where the newline key splits its item, so each moved box's tab takes one column and
 *  would read as a task: at the top level and in a footnote definition under `9.` or `9)`, and in a
 *  quote under `999.` or `999)`, where the quote's `> ` puts the box at the same tab stop. */
export function movedTabBoxesTexts(): TextSpec[] {
  const holders = [
    ["top", "", "", ""],
    ["quote", "> ", "> ", "99"],
    ["footnote", "[^9]: ", "    ", ""],
  ] as const;
  return holders.flatMap(([holder, lead, later, wider]) =>
    (["dot", "paren"] as const).flatMap((delimiter) =>
      [2, 3].map((count) => {
        const marker = `${wider}9${delimiter === "dot" ? "." : ")"}`;
        const boxes = ["b", "c", "d"].slice(0, count).map((word) => `${later}${" ".repeat(marker.length + 1)}- [\t] ${word}`);
        const text = [`${lead}${marker} a`, ...boxes].join("\n");
        return { id: `numbered/moved-tab-boxes/${holder}-${delimiter}-${count}`, kind: "numbered" as const, shape: "moved-tab-boxes", text };
      })
    )
  );
}

/** A task on a footnote definition's first line whose words open on the next line, under a number
 *  that gains a digit where the newline key splits its item, so the new marker line takes the
 *  definition's columns in place of its label: with `[ ]`, `[x]` and `[\t]`, `9.` and `99)`, a
 *  second space after the label, a later line of words, in a quote and on an item's marker line;
 *  and controls whose number gains no digit, whose marker is a bullet, whose words stand on the
 *  box's line, or with no box. */
export function definitionTaskBelowTexts(): TextSpec[] {
  const texts: readonly (readonly [string, string])[] = [
    ["dot", "[^9]: 99. [ ]\n        a"],
    ["one-digit", "[^9]: 9. [ ]\n       a"],
    ["paren", "[^9]: 99) [ ]\n        a"],
    ["checked", "[^9]: 99. [x]\n        a b"],
    ["label-two-spaces", "[^9]:  9. [ ]\n        a"],
    ["later-line", "[^9]: 99. [ ]\n        a\n        b"],
    ["quote", "> [^9]: 99. [ ]\n>         a"],
    ["item", "- [^9]: 99. [ ]\n          a"],
    ["tab-box", "[^9]: 99. [\t]\n        a"],
    ["tab-box-paren", "[^9]: 99) [\t]\n        a"],
    ["no-digit-one", "[^9]: 1. [ ]\n       a"],
    ["no-digit-ten", "[^9]: 10. [ ]\n        a"],
    ["bullet", "[^9]: - [ ]\n      a"],
    ["words-on-box-line", "[^9]: 99. [ ] a"],
    ["no-box", "[^9]: 99. a\n        b"],
  ];
  return texts.map(([name, text]) => ({ id: `${outerKind(text)}/definition-task-below/${name}`, kind: outerKind(text), shape: "definition-task-below", text }));
}

/** A link whose words end with a hard break, a hard break right after the link, and a later line
 *  of the item's words: two spaces or a backslash, under emphasis or strikethrough, with a title
 *  and as a full reference, in a quote and in a nested item; and a control whose link holds no
 *  break. */
export function linkBreakRunTexts(): TextSpec[] {
  const texts: readonly (readonly [string, string])[] = [
    ["spaces", "- [a  \n  ](u)  \n  b"],
    ["backslash-inside", "- [a\\\n  ](u)  \n  b"],
    ["backslash-after", "- [a  \n  ](u)\\\n  b"],
    ["strong", "1. **[a b  \n   ](u)**  \n   b"],
    ["strikethrough", "- ~~[a  \n  ](u)~~  \n  b"],
    ["title", "- [a  \n  ](u \"t\")  \n  b"],
    ["full-reference", "- [a  \n  ][r]  \n  b\n\n[r]: u"],
    ["quote", "> - [a  \n>   ](u)  \n>   b"],
    ["nested", "- x\n  - [a  \n    ](u)  \n    b"],
    ["no-break-inside", "- [a](u)  \n  b"],
  ];
  return texts.map(([name, text]) => ({ id: `${outerKind(text)}/link-break-run/${name}`, kind: outerKind(text), shape: "link-break-run", text }));
}

/** The words of `markSplitTexts`, each a split shape inside marks: emphasis right inside emphasis
 *  of one character, with stars, with underscores, inside strong and with a hard break inside; a
 *  literal run of delimiters beside a closer, in emphasis and in a link; runs of three delimiters
 *  around a nested mark; and strikethrough inside strikethrough. A `\n` opens a later line of the
 *  words, which stands at the item's content column. */
export const MARK_SPLIT_SHAPES: Readonly<Record<string, string>> = {
  "em-star": "**x * a* y** b",
  "em-underscore": "__x _ a_ y__ b",
  "em-in-strong": "__w **x * a* y** z__",
  "em-break": "**x *  \na* y** b",
  "run-closer": "*x ** b*",
  "run-link": "[*x ** a** y*](u) b",
  "triple-star": "***w *x y* z***",
  "triple-underscore": "___x **a** y___",
  "strike-in-strike": "~~w ~~x y~~ z~~",
};

/** The holders of `markSplitTexts`: the kind, the holder's name, the lines before the item, the
 *  item's lead up to its words and the lead of a later line of its words. */
const MARK_SPLIT_HOLDERS: readonly (readonly [Kind, string, string, string, string])[] = [
  ["bullet", "top", "", "- ", "  "],
  ["numbered", "top", "", "1. ", "   "],
  ["task", "top", "", "- [ ] ", "  "],
  ["bullet", "quote", "", "> - ", ">   "],
  ["bullet", "nested", "- p\n", "  - ", "    "],
];

/** Each of `MARK_SPLIT_SHAPES` in a bullet, a numbered item, a task, a quote and a nested item,
 *  with Enter at every caret of its words (`exactCarets`): the newline key writes a mark's closing
 *  and opening delimiters beside the person's, where runs can join, so a split keeps GFM's marks
 *  only where it respells or escapes them. On a later line of the words, its start and end are
 *  already the places of a line that continues them (`contCasesFor`). */
export function markSplitTexts(): TextSpec[] {
  return MARK_SPLIT_HOLDERS.flatMap(([kind, holder, before, lead, later]) =>
    Object.entries(MARK_SPLIT_SHAPES).map(([shape, words]) => {
      const text = `${before}${lead}${words.replace("\n", `\n${later}`)}`;
      const start = before.length + lead.length;
      const lineEnd = text.indexOf("\n", start) === -1 ? text.length : text.indexOf("\n", start);
      const carets = Array.from({ length: lineEnd - start + 1 }, (_, index) => start + index);
      if (lineEnd < text.length) {
        const wordsStart = lineEnd + 1 + later.length;
        for (let at = wordsStart + 1; at < text.length; at++) carets.push(at);
      }
      return { exactCarets: carets, id: `${kind}/mark-split/${holder}-${shape}`, kind, shape: "mark-split", text };
    })
  );
}

/** The levels of `markFamilyTexts`' nestings, each an opener and a closer around its child: the
 *  emphasis, strong and strikethrough runs of one, two and three delimiters, an inline link and a
 *  full reference. A code span (`MARK_CODE`) can only be the innermost level. */
export const MARK_LEVELS: Readonly<Record<string, readonly [string, string]>> = {
  star: ["*", "*"],
  under: ["_", "_"],
  star2: ["**", "**"],
  under2: ["__", "__"],
  star3: ["***", "***"],
  under3: ["___", "___"],
  tilde: ["~", "~"],
  tilde2: ["~~", "~~"],
  link: ["[", "](u)"],
  ref: ["[", "][1]"],
};
const MARK_CODE: readonly [string, string] = ["`", "`"];
const MARK_OUTER = Object.keys(MARK_LEVELS);
const MARK_INNER = [...MARK_OUTER, "code"];

/** How a level stands in its parent (the paragraph, for the outermost): words on each side of it
 *  (`w`), glued to the parent's opener (`l`) or closer (`r`), or to both (`b`). */
const MARK_GLUES = ["w", "l", "r", "b"] as const;
type MarkGlue = (typeof MARK_GLUES)[number];

/** The literal runs of `markFamilyTexts`, by name, and where one stands: right before the
 *  innermost opener or right after its closer, between the innermost words, or at the start or
 *  the end of the item's words. */
const MARK_RUNS: Readonly<Record<string, string>> = {
  star1: "*", star2: "**", star3: "***", under1: "_", under2: "__", under3: "___",
  tilde1: "~", tilde2: "~~", tilde3: "~~~", tick1: "`", tick2: "``", tick3: "```",
};
const MARK_RUN_PLACES = ["opener", "closer", "between", "start", "end"] as const;

/** The reference forms and footnote call of `markFamilyTexts`, each after the item's words or
 *  inside the innermost words, with every label defined after the item (`MARK_DEFINITIONS`). */
const MARK_CALLS: Readonly<Record<string, string>> = {
  full: " [r][1]", shortcut: " [r]", collapsed: " [r][]", footnote: " [^1]", image: " ![i][1]",
};
const MARK_DEFINITIONS = "\n\n[1]: /u\n[r]: /v\n[^1]: n";

/** The holders of `markFamilyTexts`: the kind, the holder's name, the item's lead up to its words,
 *  and the lead of a later line of its words, at the item's content column. */
const MARK_HOLDERS: readonly (readonly [Kind, string, string, string])[] = [
  ["bullet", "top", "- ", "  "],
  ["numbered", "numbered", "1. ", "   "],
  ["task", "task", "- [ ] ", "  "],
  ["bullet", "quote", "> - ", ">   "],
  ["bullet", "footnote", "[^9]: - ", "      "],
];

/** A nesting of `markFamilyTexts`: its levels from the outermost in, each level's glue, and what
 *  stands around or inside its innermost words. */
interface MarkNesting {
  readonly levels: readonly string[];
  readonly glues: readonly MarkGlue[];
  readonly beforeInner?: string;
  readonly afterInner?: string;
  readonly between?: string;
}

/** The item's words for `nesting`: the innermost words `x y`, and around each level the words of
 *  its parent, `p` and `q` in the paragraph and then `a`, `b`, … one letter per depth. */
function markWords({ levels, glues, beforeInner = "", afterInner = "", between = " " }: MarkNesting): string {
  let words = `x${between}y`;
  for (let depth = levels.length - 1; depth >= 0; depth--) {
    const [open, close] = levels[depth] === "code" ? MARK_CODE : MARK_LEVELS[levels[depth]];
    const level = depth === levels.length - 1 ? `${beforeInner}${open}${words}${close}${afterInner}` : `${open}${words}${close}`;
    const [left, right] = depth === 0 ? ["p", "q"] : ["abcdef"[depth - 1], "abcdef"[depth - 1]];
    const glue = glues[depth];
    words = `${glue === "l" || glue === "b" ? "" : `${left} `}${level}${glue === "r" || glue === "b" ? "" : ` ${right}`}`;
  }
  return words;
}

/** The name of a nesting in an id: its levels joined by `.`, then its glues. */
function markName({ levels, glues }: MarkNesting): string {
  return `${levels.join(".")}-${glues.join("")}`;
}

/** A generator of numbers in [0, 1) from `seed` (mulberry32), so the sampled texts are the same on
 *  every run. */
function seededRandom(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), 1 | state);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

/** The mark family, the generated texts of splits inside nested marks (README.md, The mark
 *  family): nestings of depth 1 to 6 and one of depth 7, literal delimiter runs, reference forms
 *  and footnote calls with their definitions, and the same nestings with a line break, or a no-break space and a
 *  line break, after each word inside the marks, in a bullet, a numbered item, a task, a quote's
 *  item and a footnote definition's item. Every combination would outgrow the comparison's Job,
 *  so all but depth 1 and the levels of depth 2 are sampled with a fixed seed. Each text has Enter
 *  at every caret of its words (`exactCarets`); on a later line of the words, its start and end
 *  are already the places of a line that continues them (`contCasesFor`). */
export function markFamilyTexts(): TextSpec[] {
  const random = seededRandom(0x6d61726b);
  const pick = <T>(values: readonly T[]): T => values[Math.floor(random() * values.length)];
  const glues = (depth: number): MarkGlue[] => Array.from({ length: depth }, () => pick(MARK_GLUES));
  const texts: TextSpec[] = [];
  const seen = new Set<string>();
  let rotation = 0;
  const add = (holderAt: number, name: string, words: string, definitions = false, lineBreak?: string) => {
    const [kind, holder, lead, later] = MARK_HOLDERS[holderAt % MARK_HOLDERS.length];
    const body = lineBreak === undefined ? words : markLines(words, `${lineBreak}\n${later}`);
    const text = `${lead}${body}${definitions ? MARK_DEFINITIONS : ""}`;
    // Three backticks or tildes at the words' start open fenced code, an item with no words and
    // so no place for Tab and Shift+Tab, which every text of the set must have.
    if (seen.has(text) || /^(?:```|~~~)/.test(body)) return;
    seen.add(text);
    const end = lead.length + body.length;
    const firstEnd = text.indexOf("\n", lead.length);
    const lineEnd = firstEnd === -1 || firstEnd > end ? end : firstEnd;
    const carets = Array.from({ length: lineEnd - lead.length + 1 }, (_, index) => lead.length + index);
    for (let start = lineEnd + 1; start < end; ) {
      const next = text.indexOf("\n", start);
      const stop = next === -1 || next > end ? end : next;
      for (let at = start + later.length + 1; at < stop; at++) carets.push(at);
      start = stop + 1;
    }
    texts.push({ exactCarets: carets, id: `${kind}/mark-family/${holder}-${name}`, kind, shape: "mark-family", text });
  };
  const usesReference = (levels: readonly string[]) => levels.includes("ref");
  // Depth 1: every level, in every glue, at the top level and, with words on each side, in each
  // other holder.
  for (const level of MARK_INNER) {
    for (const glue of MARK_GLUES) {
      const nesting = { glues: [glue], levels: [level] };
      add(0, `nest-${markName(nesting)}`, markWords(nesting), usesReference(nesting.levels));
    }
    for (let holder = 1; holder < MARK_HOLDERS.length; holder++) {
      const nesting = { glues: ["w" as const], levels: [level] };
      add(holder, `nest-${markName(nesting)}`, markWords(nesting), usesReference(nesting.levels));
    }
  }
  // Depth 2: every pair of levels, each in a sampled glue, the holders taken in turn.
  for (const outer of MARK_OUTER) {
    for (const inner of MARK_INNER) {
      const nesting = { glues: glues(2), levels: [outer, inner] };
      add(rotation++, `nest-${markName(nesting)}`, markWords(nesting), usesReference(nesting.levels));
    }
  }
  const sampled = (depth: number): MarkNesting => ({
    glues: glues(depth),
    levels: [...Array.from({ length: depth - 1 }, () => pick(MARK_OUTER)), pick(MARK_INNER)],
  });
  // Depth 3: a sample of the 1,100 orders of levels, each in a sampled glue.
  for (let count = 0; count < 60; count++) {
    const nesting = sampled(3);
    add(rotation++, `nest-${markName(nesting)}`, markWords(nesting), usesReference(nesting.levels));
  }
  // Depth 4 to 6: emphasis alternating `*` and `_`, from either one, with words on each side of
  // each level, and a sample of other nestings.
  for (let depth = 4; depth <= 6; depth++) {
    for (const first of ["star", "under"]) {
      const second = first === "star" ? "under" : "star";
      const nesting = { glues: Array.from({ length: depth }, () => "w" as const), levels: Array.from({ length: depth }, (_, at) => (at % 2 === 0 ? first : second)) };
      add(rotation++, `nest-${markName(nesting)}`, markWords(nesting));
    }
    for (let count = 0; count < 4; count++) {
      const nesting = sampled(depth);
      add(rotation++, `nest-${markName(nesting)}`, markWords(nesting), usesReference(nesting.levels));
    }
  }
  // Literal runs, each at each of its places, inside a nesting of depth 2 with words on each side.
  const bases: readonly (readonly string[])[] = [["star", "under"], ["star2", "star"], ["under2", "tilde2"], ["link", "star2"], ["ref", "under"], ["tilde2", "code"]];
  for (const [runName, run] of Object.entries(MARK_RUNS)) {
    for (const place of MARK_RUN_PLACES) {
      const levels = bases[rotation % bases.length];
      const nesting: MarkNesting = {
        glues: ["w", "w"],
        levels,
        ...(place === "opener" ? { beforeInner: run } : place === "closer" ? { afterInner: run } : place === "between" ? { between: ` ${run} ` } : {}),
      };
      const words = markWords(nesting);
      add(rotation++, `lit-${runName}-${place}-${levels.join(".")}`, place === "start" ? `${run}${words}` : place === "end" ? `${words}${run}` : words, usesReference(levels));
    }
  }
  // Reference forms and the footnote call, after the item's words and inside its innermost words.
  for (const levels of [["star", "under"], ["star2", "link"], ["under3", "code"]]) {
    for (const [callName, call] of Object.entries(MARK_CALLS)) {
      const nesting = { glues: ["w" as const, "w" as const], levels };
      add(rotation++, `call-${callName}-after-${levels.join(".")}`, `${markWords(nesting)}${call}`, true);
      // A footnote call inside marks or a link comes after the family's other texts (below), so
      // the ids before it stay.
      if (callName !== "footnote" || levels.at(-1) === "code") add(rotation++, `call-${callName}-inside-${levels.join(".")}`, markWords({ ...nesting, between: `${call} ` }), true);
    }
  }
  // Line-end splits: a line break after each word inside the marks, and a no-break space before
  // each such line end.
  for (let count = 0; count < 10; count++) {
    const nesting = count < 2 ? { glues: ["w" as const, "w" as const], levels: count === 0 ? ["star2", "star"] : ["tilde2", "tilde2"] } : sampled(2 + (count % 2));
    add(rotation, `break-${markName(nesting)}`, markWords(nesting), usesReference(nesting.levels), "");
    add(rotation++, `nbsp-${markName(nesting)}`, markWords(nesting), usesReference(nesting.levels), "\u00a0");
  }
  // Footnote calls inside marks and inside a link, which the editor holds with no mark over them,
  // a mark lost on load (`marksLostOnLoad`).
  for (const levels of [["star", "under"], ["star2", "link"], ["star2"], ["link"]]) {
    const nesting = { glues: levels.map(() => "w" as const), levels };
    add(rotation++, `call-footnote-inside-${levels.join(".")}`, markWords({ ...nesting, between: `${MARK_CALLS.footnote} ` }), true);
  }
  // Emphasis and strong alternating seven deep, their closers glued: on the right of a cut in the
  // innermost words no spelling keeps every mark and no mark stands right inside its own kind, so
  // the split drops marks whose kind an outer mark still gives (A″).
  for (let holder = 0; holder < MARK_HOLDERS.length; holder++)
    add(holder, "nest-star.under2.star.under2.star.under2.star-wrrrrrr", "a *w0 __w1 *w2 __w3 *w4 __w5 *w6 k*__*__*__* b");
  return texts;
}

/** `words` with each space inside its outermost mark replaced by `lineEnd`: from the first opener
 *  after the paragraph's `p `, to the last closer before its ` q`. */
function markLines(words: string, lineEnd: string): string {
  const start = words.startsWith("p ") ? 2 : 0;
  const end = words.endsWith(" q") ? words.length - 2 : words.length;
  return words.slice(0, start) + words.slice(start, end).replaceAll(" ", lineEnd) + words.slice(end);
}

/** The pairs of `tabAuditTexts`: two marks of one kind on one item line, a blank between them and a
 *  word after them (`**q** **s** r`): the first mark, the second, the second's words, and the
 *  definitions its references need. */
const TWIN_MARKS: readonly (readonly [name: string, first: string, second: string, words: string, definitions: string])[] = [
  ["strong", "**q**", "**s**", "s", ""],
  ["emphasis", "*q*", "*s*", "s", ""],
  ["strong-emphasis", "***q***", "***s***", "s", ""],
  ["strikethrough", "~~q~~", "~~s~~", "s", ""],
  ["link", "[l](u)", "[m](v)", "m", ""],
  ["reference", "[l][1]", "[m][1]", "m", "\n\n[1]: /u"],
];

/** The holders of `tabAuditTexts`' pairs: the kind, the holder's name, the lines before the pair's
 *  line, ending in the item before it, whose word is `p`, and the pair's item's lead up to its words. */
const TWIN_MARK_HOLDERS: readonly (readonly [Kind, string, string, string])[] = [
  ["bullet", "top", "- p\n", "- "],
  ["numbered", "numbered", "1. p\n", "2. "],
  ["task", "task", "- [ ] p\n", "- [x] "],
  ["bullet", "quote", "> - p\n", "> - "],
  ["bullet", "footnote", "[^1]: - p\n", "    - "],
  ["bullet", "sublist", "- o\n  - p\n", "  - "],
];

/** The lists of `tabAuditTexts`' footnote definitions, by kind: a first item's marker, a sibling's,
 *  and a child's with its indent. */
const DEFINITION_LIST_MARKERS: Readonly<Record<Exclude<Kind, "mixed">, readonly [first: string, sibling: string, child: string]>> = {
  bullet: ["- ", "- ", "  - "],
  numbered: ["1. ", "2. ", "   1. "],
  task: ["- [ ] ", "- [x] ", "  - [x] "],
};

/** A footnote definition holding a list in `tabAuditTexts`, by name, from a kind's markers: after
 *  an item and a blank line, the definition's label line opening the list; or the definition's
 *  words, then the list on its later lines, after an item or not, or in a quote; the list's second
 *  item a sibling or a child. */
const DEFINITION_LISTS: readonly (readonly [string, (markers: readonly [string, string, string]) => string])[] = [
  ["item-then-list", ([first, sibling]) => `${first}a\n\n[^1]: ${first}b\n    ${sibling}c`],
  ["item-then-sublist", ([first, , child]) => `${first}a\n\n[^1]: ${first}b\n    ${child}c`],
  ["words-then-list", ([first, sibling]) => `[^1]: x\n    ${first}y\n    ${sibling}z`],
  ["words-then-sublist", ([first, , child]) => `[^1]: x\n    ${first}y\n    ${child}z`],
  ["item-then-words-list", ([first, sibling]) => `${first}a\n\n[^1]: x\n    ${first}y\n    ${sibling}z`],
  ["quote-words-then-list", ([first, sibling]) => `> [^1]: x\n>     ${first}y\n>     ${sibling}z`],
];

/** Two shapes for Tab and Shift+Tab. Two marks of one kind on one item line (`TWIN_MARKS`), the
 *  item after another in each holder of `TWIN_MARK_HOLDERS`, with Tab and Shift+Tab over
 *  selections that start before the first opener, at the item before's words, the line's start or
 *  the first opener, and end at each offset from the second mark's words to the line's end,
 *  through its closer (`TextSpec.selections`, where no named selection has both ends). And a
 *  footnote definition that holds a list (`DEFINITION_LISTS`), in each kind, whose later items
 *  have the places and selections of any item. */
export function tabAuditTexts(): TextSpec[] {
  const twins = TWIN_MARK_HOLDERS.flatMap(([kind, holder, before, lead]) =>
    TWIN_MARKS.map(([name, first, second, words, definitions]) => {
      const lineStart = before.length;
      const wordsStart = lineStart + lead.length;
      const lineEnd = wordsStart + `${first} ${second} r`.length;
      const secondWords = wordsStart + first.length + 1 + second.indexOf(words);
      const selections = [before.lastIndexOf("p"), lineStart, wordsStart].flatMap((from) =>
        Array.from({ length: lineEnd - secondWords + 1 }, (_, index) => ({ from, to: secondWords + index })));
      return { id: `${kind}/tab-audit/twin-${holder}-${name}`, kind, selections, shape: "tab-audit", text: `${before}${lead}${first} ${second} r${definitions}` };
    })
  );
  const lists = (["bullet", "numbered", "task"] as const).flatMap((kind) =>
    DEFINITION_LISTS.map(([name, text]) => ({ id: `${kind}/tab-audit/definition-${name}`, kind, shape: "tab-audit", text: text(DEFINITION_LIST_MARKERS[kind]) }))
  );
  return [...twins, ...lists];
}

/** The pairs of `linkCrossingTexts`' marks that cross, by `MARK_LEVELS` name: a strikethrough and an
 *  emphasis or strong, either opening first. */
const CROSSING_PAIRS: readonly (readonly [first: string, second: string])[] = [
  ["star", "tilde"], ["tilde", "star"], ["star2", "tilde2"], ["tilde2", "star2"], ["under", "tilde2"],
  ["tilde2", "under"], ["under2", "tilde"], ["tilde", "under2"], ["star", "tilde2"], ["tilde", "star2"],
];

/** The mark a link beside a crossing holds in `linkCrossingTexts`: of the second mark's kind, an
 *  emphasis or strong written with the other character. */
const CROSSING_LINK_MARK: Readonly<Record<string, string>> = {
  star: "under", under: "star", star2: "under2", under2: "star2", tilde: "tilde", tilde2: "tilde2",
};

/** Where `linkCrossingTexts` puts two crossing marks (`x` opens first, `y` second) and a link, whose
 *  close is `close` and which holds `z` where it stands beside the crossing: inside the link's
 *  words, with words around them or opening them; right after the link or right before it; and
 *  each crossing one of its brackets. */
const LINK_CROSSINGS: readonly (readonly [string, (x: string, y: string, z: string, close: string) => string])[] = [
  ["inside", (x, y, _z, close) => `[a ${x}b ${y}c d${x} e${y} f${close}`],
  ["inside-start", (x, y, _z, close) => `[${x}a ${y}b c${x} d${y} e${close} g`],
  ["after-link", (x, y, z, close) => `[${z}x${z}${close} ${x}a ${y}b c${x} d${y} e`],
  ["before-link", (x, y, z, close) => `${x}a ${y}b c${x} d${y} [${z}x${z}${close}`],
  ["across", (x, y, _z, close) => `${x}a [b${x} ${y}c${close} d${y} e`],
];

/** The link-crossing family: a strikethrough and an emphasis or strong that cross (`CROSSING_PAIRS`),
 *  in an inline link's words or a full reference's (`[1]: /u` defined after a blank line), beside
 *  such a link, or across its brackets (`LINK_CROSSINGS`), each text in one holder of
 *  `MARK_HOLDERS`, the holders taken in turn, with Enter at every caret of its words
 *  (`exactCarets`). */
export function linkCrossingTexts(): TextSpec[] {
  const texts: TextSpec[] = [];
  for (const [pairAt, [first, second]] of CROSSING_PAIRS.entries()) {
    for (const [pattern, words] of LINK_CROSSINGS) {
      for (const [link, close, definitions] of [["inline", "](u)", ""], ["reference", "][1]", "\n\n[1]: /u"]] as const) {
        const [kind, holder, lead] = MARK_HOLDERS[(texts.length + pairAt) % MARK_HOLDERS.length];
        const body = words(MARK_LEVELS[first][0], MARK_LEVELS[second][0], MARK_LEVELS[CROSSING_LINK_MARK[second]][0], close);
        texts.push({
          exactCarets: Array.from({ length: body.length + 1 }, (_, index) => lead.length + index),
          id: `${kind}/link-crossing/${holder}-${pattern}-${link}-${first}.${second}`,
          kind,
          shape: "link-crossing",
          text: `${lead}${body}${definitions}`,
        });
      }
    }
  }
  return texts;
}

/** The holders of `escapeScaleTexts`: the kind, the holder's name, the item's lead up to its words
 *  and the lead of a later line of its words. */
const ESCAPE_SCALE_HOLDERS: readonly (readonly [Kind, string, string, string])[] = [
  ["bullet", "top", "- ", "  "],
  ["numbered", "top", "1. ", "   "],
  ["bullet", "quote", "> - ", ">   "],
];

/** The escape-scale family, where a split puts escapes in before lines it moves into the new
 *  item's words: `openings-<n>`, an item's words `a b` going on over n lines that each open with a
 *  number, `2)` and `3.` in turn, which GFM reads as words under a paragraph's first line and as a
 *  list item opening one; and `table-<n>`, the words `a | x | y` over n table lines, a header row
 *  `-|-` that reads as a delimiter row too, its delimiter row `-|-` and body rows `1 | 2`, which
 *  GFM reads as a table under the words of three cells and would read as one with the new item's
 *  `x | y`. Each at 3 lines in each holder (`ESCAPE_SCALE_HOLDERS`), and at 1,000 lines and at 300
 *  table lines in a bullet, with Enter at every caret of the marker line's words (`exactCarets`). */
export function escapeScaleTexts(): TextSpec[] {
  const openings = (count: number) => Array.from({ length: count }, (_, index) => (index % 2 === 0 ? "2) x" : "3. x"));
  const table = (count: number) => ["-|-", "-|-", ...Array.from({ length: count - 2 }, () => "1 | 2")];
  const text = (holder: number, name: string, words: string, lines: readonly string[]): TextSpec => {
    const [kind, place, lead, later] = ESCAPE_SCALE_HOLDERS[holder];
    return {
      exactCarets: Array.from({ length: words.length + 1 }, (_, index) => lead.length + index),
      id: `${kind}/escape-scale/${place}-${name}`,
      kind,
      shape: "escape-scale",
      text: `${lead}${words}${lines.map((line) => `\n${later}${line}`).join("")}`,
    };
  };
  return [
    ...ESCAPE_SCALE_HOLDERS.flatMap((_, holder) => [text(holder, "openings-3", "a b", openings(3)), text(holder, "table-3", "a | x | y", table(3))]),
    text(0, "openings-1000", "a b", openings(1000)),
    text(0, "table-300", "a | x | y", table(300)),
  ];
}

/** Every text of the set, each with a stable id. */
export function generateTexts(): TextSpec[] {
  const texts: TextSpec[] = [];
  for (const kind of ["bullet", "numbered", "task"] as const) {
    for (const [shape, lines, quotes] of SHAPES) {
      texts.push({ id: `${kind}/${shape}`, kind, shape, text: write(kind, lines, quotes) });
    }
  }
  texts.push({ id: "numbered/wider-number", kind: "numbered", shape: "wider-number", text: "8. Alpha\n9. Bravo" });
  texts.push({
    id: "mixed/mixed",
    kind: "mixed",
    shape: "mixed",
    text: "- Alpha\n  1. Bravo\n  - [ ] Charlie\n- Delta",
  });
  // A line that holds two markers: an item whose first child is a list on its own marker line.
  texts.push({ id: "bullet/two-markers", kind: "bullet", shape: "two-markers", text: "- Alpha\n- - Bravo\n- Charlie" });
  texts.push({ id: "numbered/two-markers", kind: "numbered", shape: "two-markers", text: "1. - Bravo\n2. Charlie" });
  texts.push({ id: "mixed/two-markers", kind: "mixed", shape: "two-markers", text: "- 1. Bravo\n- Charlie" });
  texts.push({
    id: "bullet/two-markers-empty",
    kind: "bullet",
    shape: "two-markers-empty",
    text: "- Alpha\n- - \n- Charlie",
  });
  // Each inline construct in each kind, in an item at depth 1 and at depth 2, each with a child
  // list under it and an item after it: after the item's first word, and for each of `LEADS`
  // also leading the item's words.
  const placings = [
    ["inline", (construct: string) => ({ extra: construct })],
    ["inline-lead", (construct: string) => ({ lead: construct })],
  ] as const;
  for (const [prefix, place] of placings) {
    for (const [id, construct, after] of CONSTRUCTS) {
      if (prefix === "inline-lead" && !LEADS.includes(id)) continue;
      for (const kind of ["bullet", "numbered", "task"] as const) {
        const depths: readonly (readonly [string, readonly Line[]])[] = [
          ["depth-1", [{ ...place(construct), item: 1 }, { item: 2 }, { item: 1 }]],
          ["depth-2", [{ item: 1 }, { ...place(construct), item: 2 }, { item: 3 }, { item: 2 }, { item: 1 }]],
        ];
        for (const [depth, lines] of depths) {
          const text = write(kind, lines) + (after === undefined ? "" : `\n\n${after}`);
          texts.push({ construct, id: `${kind}/${prefix}-${id}/${depth}`, kind, shape: `${prefix}-${id}`, text });
        }
      }
    }
  }
  // A line of two markers with lines under it, which words put into its outer item must leave
  // where they read: a child of the inner item, an item after the inner one in the outer item's
  // sublist, a numbered pair and a pair inside a quote.
  texts.push({
    id: "bullet/two-markers-child",
    kind: "bullet",
    shape: "two-markers-child",
    text: "- Alpha\n- - Bravo\n    - Kid\n- Charlie",
  });
  texts.push({
    id: "bullet/two-markers-after",
    kind: "bullet",
    shape: "two-markers-after",
    text: "- Alpha\n- - Bravo\n  - Second\n- Charlie",
  });
  texts.push({
    id: "numbered/two-markers-child",
    kind: "numbered",
    shape: "two-markers-child",
    text: "1. Alpha\n2. 1. Bravo\n      1. Kid\n   2. Second\n3. Charlie",
  });
  texts.push({
    id: "task/two-markers-child",
    kind: "task",
    shape: "two-markers-child",
    text: "- [ ] Alpha\n- - [ ] Bravo\n    - [x] Kid\n  - [ ] Second\n- [ ] Charlie",
  });
  texts.push({
    id: "bullet/two-markers-quoted",
    kind: "bullet",
    shape: "two-markers-quoted",
    text: "> - Alpha\n> - - Bravo\n>     - Kid\n>   - Second\n> - Charlie",
  });
  // A line of two markers indented under an item's words, where a key that empties its outer
  // item leaves a bare marker right after those words (the bullet text is the tester's
  // `bullet/tester-two-markers-nested`, below).
  texts.push({
    id: "numbered/two-markers-indented",
    kind: "numbered",
    shape: "two-markers-indented",
    text: "1. Alpha\n   1. 1. Bravo\n   2. Charlie\n2. Delta",
  });
  // An item whose words a blank line and a sublist follow, where the sublist's first item cannot
  // interrupt a paragraph: an empty item, or one numbered other than 1.
  for (const [id, kind, text] of [
    ["bullet/blank-empty-child", "bullet", "- Alpha\n- Echo\n\n  - \n- Charlie"],
    ["bullet/blank-later-child", "bullet", "- Alpha\n- Echo\n\n  2. Kid\n- Charlie"],
    ["numbered/blank-later-child", "numbered", "9. Echo\n\n   2. Kid\n10. Charlie"],
    ["task/blank-later-child", "task", "- [ ] Alpha\n- [x] Echo\n\n  2. Kid\n- [ ] Charlie"],
    ["bullet/blank-empty-child-quoted", "bullet", "> - Echo\n>\n>   - \n> - Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // The tester's texts of lines with two markers and more: inside a quote, nested under an
  // item's words, with a child under the inner item, three markers on one line, a task as the
  // inner item, the line first in the list, and a numbered pair.
  for (const [id, kind, text] of [
    ["bullet/tester-two-markers-quoted", "bullet", "> - Alpha\n> - - Bravo\n> - Charlie"],
    ["bullet/tester-two-markers-nested", "bullet", "- Alpha\n  - - Bravo\n  - Charlie\n- Delta"],
    ["bullet/tester-two-markers-child", "bullet", "- Alpha\n- - Bravo\n    - Charlie\n- Delta"],
    ["bullet/tester-three-markers", "bullet", "- Alpha\n- - - Bravo\n- Charlie"],
    ["mixed/tester-two-markers-task", "mixed", "- Alpha\n- - [ ] Bravo\n- Charlie"],
    ["bullet/tester-two-markers-first", "bullet", "- - Bravo\n- Charlie"],
    ["numbered/tester-two-markers-ordered", "numbered", "1. Alpha\n2. 1. Bravo\n3. Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // An item whose words a blank line and a sublist follow, the sublist further right than the
  // item's content column or with a child of its own, and a paragraph after it in the item.
  for (const [id, kind, text] of [
    ["bullet/blank-child-para", "bullet", "- Alpha\n- Echo\n\n    - \n\n  Para\n- Charlie"],
    ["task/blank-child-para", "task", "- [ ] Alpha\n- [ ] Echo\n\n    - [ ] \n\n  Para\n- [ ] Charlie"],
    ["bullet/blank-deep-child", "bullet", "-  Echo\n\n      2. Kid\n         - Deep\n-  Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // A link whose words, or whose destination, go on past the end of the marker line, so the
  // caret at that line's end stands at the end of the link's words or inside its destination: a
  // later line of words, nothing but a line break, Unicode whitespace on both sides of the break,
  // a hard break, a full reference, a title on the next line, and a destination on the next line.
  for (const [id, kind, text] of [
    ["bullet/link-end-line", "bullet", "- Alpha\n- [Bold\n  text](https://x.y)\n- Charlie"],
    ["numbered/link-end-line", "numbered", "1. Alpha\n2. [Bold\n   text](https://x.y)\n3. Charlie"],
    ["task/link-end-line", "task", "- [ ] Alpha\n- [x] [Bold\n  text](https://x.y)\n- [ ] Charlie"],
    ["bullet/link-end-blank", "bullet", "- Alpha\n- [Bold\n](https://x.y)\n- Charlie"],
    ["bullet/link-end-nbsp", "bullet", "- Alpha\n- [Bold\u00a0\n  \u00a0more](https://x.y)\n- Charlie"],
    ["bullet/link-end-hard-break", "bullet", "- Alpha\n- [Bold\\\n  text](https://x.y)\n- Charlie"],
    ["bullet/reference-end-line", "bullet", "- Alpha\n- [Bold\n  text][r]\n- Charlie\n\n[r]: https://x.y"],
    ["bullet/link-destination-title", "bullet", "- Alpha\n- [Docs](https://x.y\n  \"Guide\")\n- Charlie"],
    ["bullet/link-destination-next", "bullet", "- Alpha\n- [Docs](\n  https://x.y)\n- Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // A full reference link whose words go on past the end of the marker line with nothing but the
  // line break, as `bullet/link-end-blank` for a link.
  texts.push({
    id: "bullet/reference-end-blank",
    kind: "bullet",
    shape: "reference-end-blank",
    text: "- Alpha\n- [Bold\n][r]\n- Charlie\n\n[r]: https://x.y",
  });
  // Words that open a block where Enter puts them first in a new item's content: block syntax
  // inside the marker line's words, the construct, where every column is a caret place, and a
  // line that goes on with the marker line's paragraph, which Enter at that line's end moves into
  // the new item. In bullet, numbered and task lists, in a quote and in a nested item; `#Bravo`
  // and `1 Bravo` open no block. The break of stars is spaced: words typed inside `***` after a
  // Tab case would make emphasis in the box, which has nothing to do with the newline key.
  for (const [id, kind, text, construct] of [
    ["bullet/block-dash", "bullet", "- Alpha - Bravo\n- Charlie", "- Bravo"],
    ["bullet/block-star", "bullet", "- Alpha * Bravo\n- Charlie", "* Bravo"],
    ["bullet/block-plus", "bullet", "- Alpha + Bravo\n- Charlie", "+ Bravo"],
    ["bullet/block-break", "bullet", "- Alpha ---\n- Charlie", "---"],
    ["bullet/block-stars", "bullet", "- Alpha * * *\n- Charlie", "* * *"],
    ["bullet/block-heading", "bullet", "- Alpha # Bravo\n- Charlie", "# Bravo"],
    ["bullet/block-heading-3", "bullet", "- Alpha ### Bravo\n- Charlie", "### Bravo"],
    ["bullet/block-quote", "bullet", "- Alpha > Bravo\n- Charlie", "> Bravo"],
    ["bullet/block-ordered", "bullet", "- Alpha 1. Bravo\n- Charlie", "1. Bravo"],
    ["bullet/block-ordered-paren", "bullet", "- Alpha 3) Bravo\n- Charlie", "3) Bravo"],
    ["bullet/block-fence", "bullet", "- Alpha ```js\n- Charlie", "```js"],
    ["bullet/block-tilde-fence", "bullet", "- Alpha ~~~ Bravo\n- Charlie", "~~~ Bravo"],
    ["bullet/block-box", "bullet", "- Alpha [ ] Bravo\n- Charlie", "[ ] Bravo"],
    ["bullet/block-box-checked", "bullet", "- Alpha [x] Bravo\n- Charlie", "[x] Bravo"],
    ["bullet/block-html", "bullet", "- Alpha <div> Bravo\n- Charlie", "<div> Bravo"],
    ["bullet/block-directive", "bullet", "- Alpha :::note Bravo\n- Charlie", ":::note Bravo"],
    ["bullet/block-none", "bullet", "- Alpha #Bravo 1 Charlie\n- Delta", "#Bravo 1 Charlie"],
    ["numbered/block-dash", "numbered", "1. Alpha - Bravo\n2. Charlie", "- Bravo"],
    ["numbered/block-ordered", "numbered", "1. Alpha 1. Bravo\n2. Charlie", "1. Bravo"],
    ["task/block-dash", "task", "- [ ] Alpha - Bravo\n- [x] Charlie", "- Bravo"],
    ["task/block-heading", "task", "- [ ] Alpha # Bravo\n- [x] Charlie", "# Bravo"],
    ["bullet/block-dash-quoted", "bullet", "> - Alpha - Bravo\n> - Charlie", "- Bravo"],
    ["bullet/block-dash-nested", "bullet", "- Alpha\n  - Bravo - Charlie\n- Delta", "- Charlie"],
  ] as const) {
    texts.push({ construct, id, kind, shape: id.split("/")[1], text });
  }
  for (const [id, kind, text] of [
    ["bullet/block-continued", "bullet", "- Alpha\n  2. Bravo\n- Charlie"],
    ["numbered/block-continued", "numbered", "1. Alpha\n   2. Bravo\n2. Charlie"],
    ["task/block-continued", "task", "- [ ] Alpha\n  2. Bravo\n- [x] Charlie"],
    ["bullet/block-continued-quoted", "bullet", "> - Alpha\n>   2. Bravo\n> - Charlie"],
    ["bullet/block-continued-nested", "bullet", "- Alpha\n  - Bravo\n    3) Charlie\n- Delta"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // A line that goes on with the marker line's paragraph four or more columns past the content
  // column of the item Enter at that line's end starts, which would read as indented code there:
  // indented with spaces and with tabs, in a bullet and a numbered list, and after a number that
  // grows a digit.
  for (const [id, kind, text] of [
    ["bullet/block-continued-code", "bullet", "- Alpha\n      2. Bravo\n- Charlie"],
    ["bullet/block-continued-code-tab", "bullet", "- Alpha\n\t\t2. Bravo\n- Charlie"],
    ["numbered/block-continued-code", "numbered", "1. Alpha\n       2. Bravo\n2. Charlie"],
    ["numbered/block-continued-code-tab", "numbered", "1. Alpha\n   \t   2. Bravo\n2. Charlie"],
    ["numbered/block-continued-code-wider", "numbered", "9. Alpha\n       Bravo\n10. Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // A code span that opens with three backticks inside the marker line's words and closes on a
  // later line, which Enter before it or inside it puts first in the new item's words, where the
  // three backticks would open fenced code: in bullet, numbered and task lists, with a single
  // backtick in its code (which a fence of one backtick would close) and in a quote. Then the
  // line after the marker line opening with such a span that closes on that same line, which
  // opens no fence and goes on with the paragraph Enter at the marker line's end splits.
  for (const [id, kind, text, construct] of [
    ["bullet/codespan-split", "bullet", "- Alpha ```js\n  Bravo```\n- Charlie", "```js"],
    ["numbered/codespan-split", "numbered", "1. Alpha ```js\n   Bravo```\n2. Charlie", "```js"],
    ["task/codespan-split", "task", "- [ ] Alpha ```js\n  Bravo```\n- [x] Charlie", "```js"],
    ["bullet/codespan-split-tick", "bullet", "- Alpha ```js\n  `b` Bravo```\n- Charlie", "```js"],
    ["bullet/codespan-split-quoted", "bullet", "> - Alpha ```js\n>   Bravo```\n> - Charlie", "```js"],
  ] as const) {
    texts.push({ construct, id, kind, shape: id.split("/")[1], text });
  }
  texts.push({
    id: "bullet/codespan-continued",
    kind: "bullet",
    shape: "codespan-continued",
    text: "- Alpha\n  ```js``` Bravo\n  Delta\n- Charlie",
  });
  // Such a span whose code holds runs of both one and two backticks, which no shorter fence
  // passes over, so Enter puts it on the new item's first line: in a bullet list, and in a
  // numbered list whose next number grows a digit, with a line after the span.
  for (const [id, kind, text, construct] of [
    ["bullet/codespan-split-ticks", "bullet", "- Alpha ```js\n  `b` ``c`` Bravo```\n- Charlie", "```js"],
    [
      "numbered/codespan-split-ticks-wider",
      "numbered",
      "9. Alpha ```js\n   `b` ``c`` Bravo```\n   Delta\n10. Charlie",
      "```js",
    ],
  ] as const) {
    texts.push({ construct, id, kind, shape: id.split("/")[1], text });
  }
  // The tester's texts of a link, a picture or a bare address whose words or destination go on
  // past the end of the marker line: a link inside strong, emphasis inside a link, a picture, a
  // destination in angle brackets on the next line, a title on the next line, a collapsed
  // reference, the link as the inner item of a line of two markers, in a nested task and in a
  // quote, a code span inside the link, an escaped backslash at the end of the link's first line,
  // a bare address that ends in a backslash, and a hard break of two spaces inside the link.
  for (const [id, kind, text] of [
    ["bullet/tester17-link-strong-end", "bullet", "- Alpha\n- **[Bold\n  text](https://x.y)**\n- Charlie"],
    ["bullet/tester17-link-em-inside", "bullet", "- Alpha\n- [*Bold\n  text*](https://x.y)\n- Charlie"],
    ["bullet/tester17-picture-end-line", "bullet", "- Alpha\n- ![alt\n  text](https://x.y/p.png)\n- Charlie"],
    ["bullet/tester17-link-angle-destination", "bullet", "- Alpha\n- [Docs](\n  <https://x.y>)\n- Charlie"],
    ["bullet/tester17-link-title-next", "bullet", "- Alpha\n- [Docs](https://x.y\n  'Guide')\n- Charlie"],
    ["bullet/tester17-reference-collapsed-end", "bullet", "- Alpha\n- [Bold\n  text][]\n- Charlie\n\n[Bold text]: https://x.y"],
    ["bullet/tester17-link-two-markers", "bullet", "- Alpha\n- - [Bold\n    text](https://x.y)\n- Charlie"],
    ["task/tester17-link-task-nested", "task", "- [ ] Alpha\n  - [ ] [Bold\n    text](https://x.y)\n- [ ] Charlie"],
    ["bullet/tester17-link-quoted", "bullet", "> - Alpha\n> - [Bold\n>   text](https://x.y)\n> - Charlie"],
    ["numbered/tester17-link-code-inside", "numbered", "1. Alpha\n2. [`co\n   de`](https://x.y)\n3. Charlie"],
    ["bullet/tester17-link-escaped-backslash-end", "bullet", "- Alpha\n- [Bold\\\\\n  text](https://x.y)\n- Charlie"],
    ["bullet/tester17-bare-url-backslash-end", "bullet", "- Alpha\n- https://x.y/a\\\n  more\n- Charlie"],
    ["bullet/tester17-link-spaces-hard-break", "bullet", "- Alpha\n- [Bold  \n  text](https://x.y)\n- Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // A line of an item's words after their first that looks like a list marker that cannot
  // interrupt a paragraph, which CommonMark reads as more of those words: a bare `+`, `*`, `1.`
  // under a bullet item, `2.`, or `1)` under `1.`, in bullet, numbered and task lists, in a quote
  // and under a sublist's item. Then, for each kind, an empty `+` item at column 0, which leaves the
  // item and starts a list of its own, and one at a sublist's column under its item, which starts
  // an item in the outer item: these two are items, written as the box's newline key writes an
  // empty item, its marker and a space (a bare marker there is `empty-bare`'s case).
  for (const [id, kind, text] of [
    ["bullet/lazy-marker-plus", "bullet", "- Alpha\n  +\n- Charlie"],
    ["bullet/lazy-marker-star", "bullet", "- Alpha\n  *\n- Charlie"],
    ["bullet/lazy-marker-one", "bullet", "- Alpha\n  1.\n- Charlie"],
    ["bullet/lazy-marker-ordered", "bullet", "- Alpha\n  2.\n- Charlie"],
    ["bullet/lazy-marker-quoted", "bullet", "> - Alpha\n>   +\n> - Charlie"],
    ["bullet/lazy-marker-nested", "bullet", "- Alpha\n  - Bravo\n    +\n- Charlie"],
    ["numbered/lazy-marker-plus", "numbered", "1. Alpha\n   +\n2. Charlie"],
    ["numbered/lazy-marker-ordered", "numbered", "1. Alpha\n   2.\n2. Charlie"],
    ["numbered/lazy-marker-paren", "numbered", "1. Alpha\n   1)\n2. Charlie"],
    ["task/lazy-marker-plus", "task", "- [ ] Alpha\n  +\n- [x] Charlie"],
    ["task/lazy-marker-ordered", "task", "- [ ] Alpha\n  2.\n- [x] Charlie"],
    ["bullet/lazy-marker-column-0", "bullet", "- Alpha\n+ \n- Charlie"],
    ["numbered/lazy-marker-column-0", "numbered", "1. Alpha\n+ \n2. Charlie"],
    ["task/lazy-marker-column-0", "task", "- [ ] Alpha\n+ \n- [x] Charlie"],
    ["bullet/lazy-marker-nested-column", "bullet", "- Alpha\n  - Bravo\n  + \n- Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // Plain lines that continue an item's first paragraph, where the keys act as in the item: a lazy
  // line at column 0 under an item Tab can move, in bullet, numbered and task lists; two lines,
  // one indented and one lazy; indented and lazy in a quote; under a sublist's item that Tab and
  // Shift+Tab can both move, indented in each kind and lazy; and a mark across the line break:
  // strong over the words of both lines, closed on an indented and on a lazy line, and a link
  // that starts inside the marker line's words and whose words go on, with words after it.
  for (const [id, kind, text] of [
    ["bullet/cont-lazy", "bullet", "- Alpha\n- Bravo\nLazy\n- Charlie"],
    ["numbered/cont-lazy", "numbered", "1. Alpha\n2. Bravo\nLazy\n3. Charlie"],
    ["task/cont-lazy", "task", "- [ ] Alpha\n- [x] Bravo\nLazy\n- [ ] Charlie"],
    ["bullet/cont-two-lines", "bullet", "- Alpha\n- Bravo\n  Indented\nLazy\n- Charlie"],
    ["bullet/cont-quoted", "bullet", "> - Alpha\n> - Bravo\n>   Indented\n> - Charlie"],
    ["bullet/cont-quoted-lazy", "bullet", "> - Alpha\n> - Bravo\n> Lazy\n> - Charlie"],
    ["bullet/cont-nested", "bullet", "- Alpha\n  - Bravo\n  - Charlie\n    Indented\n- Delta"],
    ["numbered/cont-nested", "numbered", "1. Alpha\n   1. Bravo\n   2. Charlie\n      Indented\n2. Delta"],
    ["task/cont-nested", "task", "- [ ] Alpha\n  - [x] Bravo\n  - [ ] Charlie\n    Indented\n- [x] Delta"],
    ["bullet/cont-nested-lazy", "bullet", "- Alpha\n  - Bravo\n  - Charlie\nLazy\n- Delta"],
    ["bullet/cont-strong", "bullet", "- Alpha\n- **Bravo\n  Indented**\n- Charlie"],
    ["bullet/cont-strong-lazy", "bullet", "- Alpha\n- **Bravo\nLazy**\n- Charlie"],
    ["bullet/cont-link", "bullet", "- Alpha\n- Bravo [link\n  text](https://x.y) Indented\n- Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // A line that holds only the item's own marker under the item's words: its bullet, `*`, `+` or
  // `-` (which CommonMark reads as a heading underline under the words), in a task list too, and
  // `1.` in a numbered list. CommonMark and the editor read it as words of the item above, and
  // the box as the empty item Tab writes there (difference (2)); Tab on the item after it in a
  // numbered list puts that item after the empty one, numbered 2, which CommonMark reads as
  // words of the item above too until words are typed in the empty item.
  for (const [id, kind, text] of [
    ["bullet/own-marker-star", "bullet", "* Alpha\n  *\n* Charlie"],
    ["bullet/own-marker-plus", "bullet", "+ Alpha\n  +\n+ Charlie"],
    ["numbered/own-marker-one", "numbered", "1. Alpha\n   1.\n2. Charlie"],
    ["bullet/own-marker-dash", "bullet", "- Alpha\n  -\n- Charlie"],
    ["task/own-marker-dash", "task", "- [ ] Alpha\n  -\n- [x] Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // An item whose marker line holds nothing but its marker, and in a task its box, with a block on
  // the lines under it (`empty-line-`), whose shape is the id's part after the slash: two lines of
  // a paragraph (`paragraph`), a sublist, fenced code, a quote and a heading, and an empty item
  // with a paragraph after a blank line, which CommonMark reads as no part of the item (`blank`).
  // The item stands in Alpha's sublist right after Alpha: Tab puts it right under Alpha's words,
  // Shift+Tab on Alpha makes it Alpha's first child there, and Shift+Tab on it lifts it to Zero's
  // level. Each in a list of `-`, `*`, `+`, `1.`, `1)` and task items. Then the same shapes at the
  // first level in a `-` list, where Tab puts the item under Zero's words, and the empty item with
  // a paragraph after a blank line where Tab puts it after Zero's sublist (`top-blank-kid`).
  const emptyLineLists: readonly (readonly [
    kind: Kind,
    name: string,
    mark: (n: number) => string,
    box: (n: number) => string,
  ])[] = [
    ["bullet", "dash", () => "-", () => ""],
    ["bullet", "star", () => "*", () => ""],
    ["bullet", "plus", () => "+", () => ""],
    ["numbered", "dot", (n) => `${n}.`, () => ""],
    ["numbered", "paren", (n) => `${n})`, () => ""],
    ["task", "box", () => "-", (n) => (n % 2 === 1 ? "[ ] " : "[x] ")],
  ];
  const emptyLineBlocks: readonly (readonly [shape: string, lines: (kid: string) => readonly string[]])[] = [
    ["paragraph", () => ["more", "even"]],
    ["sublist", (kid) => [`${kid}kid`]],
    ["fence", () => ["```", "x", "```"]],
    ["quote", () => ["> q"]],
    ["heading", () => ["# h"]],
    ["blank", () => ["", "more"]],
  ];
  for (const [kind, name, mark, box] of emptyLineLists) {
    for (const [shape, lines] of emptyLineBlocks) {
      const zeroColumn = " ".repeat(mark(1).length + 1);
      const itemColumn = zeroColumn + " ".repeat(mark(2).length + 1);
      const text = [
        `${mark(1)} ${box(1)}Zero`,
        `${zeroColumn}${mark(1)} ${box(1)}Alpha`,
        `${zeroColumn}${mark(2)} ${box(2)}`,
        ...lines(`${mark(1)} ${box(1)}`).map((line) => (line === "" ? "" : `${itemColumn}${line}`)),
        `${mark(2)} ${box(2)}Bravo`,
      ].join("\n");
      const id = `${kind}/empty-line-${shape}-${name}`;
      texts.push({ id, kind, shape: id.split("/")[1], text });
    }
  }
  for (const [id, text] of [
    ["bullet/empty-line-top-paragraph", "- Zero\n- \n  more\n  even\n- Bravo"],
    ["bullet/empty-line-top-sublist", "- Zero\n- \n  - kid\n- Bravo"],
    ["bullet/empty-line-top-fence", "- Zero\n- \n  ```\n  x\n  ```\n- Bravo"],
    ["bullet/empty-line-top-quote", "- Zero\n- \n  > q\n- Bravo"],
    ["bullet/empty-line-top-heading", "- Zero\n- \n  # h\n- Bravo"],
    ["bullet/empty-line-top-blank", "- Zero\n- \n\n  more\n- Bravo"],
    ["bullet/empty-line-top-blank-kid", "- Zero\n  - Kid\n- \n\n  more\n- Bravo"],
  ] as const) {
    texts.push({ id, kind: "bullet", shape: id.split("/")[1], text });
  }
  // A later fenced block can open further in than its content or closing fence. A list or quote
  // likewise can have later lines further left. A list key must keep those lines in the same
  // block, rather than shifting every line by the opening line's indent.
  for (const [id, kind, text] of [
    ["bullet/lift-fence-outdented-content", "bullet", "- Alpha\n  - Bravo\n  -\n\n    ```\n  x\n    ```"],
    ["bullet/lift-fence-outdented-close", "bullet", "- Alpha\n  - Bravo\n  -\n\n    ```\n  x\n  ```"],
    ["bullet/lift-fence-outdented-quoted", "bullet", "> - Alpha\n>   - Bravo\n>   -\n>\n>     ```\n>   x\n>     ```"],
    ["numbered/lift-fence-outdented-content", "numbered", "1. Alpha\n   1. Bravo\n   2.\n\n     ```\n   x\n     ```"],
    ["bullet/lift-list-outdented-sibling", "bullet", "- Alpha\n  - Bravo\n  -\n\n    * Charlie\n  * Delta"],
    ["bullet/lift-quote-outdented-line", "bullet", "- Alpha\n  - Bravo\n  -\n\n    > Quote\n  > Reply"],
    ["task/empty-box-no-space", "task", "- [x]\n\n  more"],
    ["task/empty-box-no-space-unchecked", "task", "- [ ]\n\n  more"],
    ["task/empty-box-no-space-nested", "task", "- [ ] Zero\n  - [x]\n\n    more\n- [ ] Bravo"],
    ["task/empty-box-no-space-quoted", "task", "> - [x]\n>\n>   more"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // Shapes of the newline key on a later line of an item's words (`nl-later-`), whose shape is the
  // id's part after the slash. Enter at the end of a later line whose next line stands four or
  // more columns past the new item's content column, which the new item's first line would read
  // as code (`code-line`). A code span of three backticks whose code holds runs of one and two
  // backticks and goes on past a later line, which Enter in that line's words splits, with those
  // backtick runs on a line after the caret's (`code-ticks`, in a quote too). A code span of three
  // backticks with a later line inside it, where Enter at that line's start would leave the
  // closing delimiter first on it (`code-start`, and padded with spaces, `code-padded`). A later
  // line whose hard break Enter at the next line's start removes, which leaves `-`, `==`, `#` or
  // `***` alone on the line under a paragraph's line (`setext`, `setext-equals`, `heading`,
  // `break`). Words that open with `#` or `---` right after the marker, every column of which is a
  // caret place (`marker-heading`, `marker-break`), where Enter after those characters leaves them
  // alone after the marker.
  for (const [id, kind, text] of [
    ["bullet/nl-later-code-line", "bullet", "- Alpha\n  more\n      2. Bravo\n- Charlie"],
    ["bullet/nl-later-code-ticks", "bullet", "- Alpha ```js\n  Bravo\n  `b` ``c`` Delta```\n- Charlie"],
    [
      "bullet/nl-later-code-ticks-quoted",
      "bullet",
      "> - Alpha ```js\n>   Bravo\n>   `b` ``c`` Delta```\n> - Charlie",
    ],
    ["bullet/nl-later-code-start", "bullet", "- Alpha ```js\n  Bravo\n  Delta```\n- Charlie"],
    ["bullet/nl-later-code-padded", "bullet", "- Alpha ``` js\n  Bravo ```\n- Charlie"],
    ["bullet/nl-later-setext", "bullet", "- Alpha\n  -\\\n  Bravo\n- Charlie"],
    ["bullet/nl-later-setext-equals", "bullet", "- Alpha\n  ==\\\n  Bravo\n- Charlie"],
    ["bullet/nl-later-heading", "bullet", "- Alpha\n  #\\\n  Bravo\n- Charlie"],
    ["bullet/nl-later-break", "bullet", "- Alpha\n  ***\\\n  Bravo\n- Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  for (const [id, kind, text, construct] of [
    ["bullet/nl-later-marker-heading", "bullet", "- Alpha\n- #Bravo\n- Charlie", "#Bravo"],
    ["bullet/nl-later-marker-break", "bullet", "- Alpha\n- ---Bravo\n- Charlie", "---Bravo"],
    ["numbered/nl-later-marker-heading", "numbered", "1. Alpha\n2. #Bravo\n3. Charlie", "#Bravo"],
  ] as const) {
    texts.push({ construct, id, kind, shape: id.split("/")[1], text });
  }
  // A heading or a quote on an item's marker line (`marker-`), whose shape is the id's part after
  // the slash, each with an item before and after it: a heading of level 1 and of level 2, a quote,
  // a quote whose paragraph goes on to a second quoted line, the heading and the quote in a
  // numbered list, and the heading in a sublist's item. GFM reads that line as part of the heading
  // or the quote, so it is no list item line (`ItemPlaces.itemLine`): the keys act there as outside
  // a list, and the places stand on Alpha's and Charlie's lines only. The heading, or the quote and
  // its paragraph, is compared as a block of the item.
  for (const [id, kind, text] of [
    ["bullet/marker-heading", "bullet", "- Alpha\n- # Bravo Delta\n- Charlie"],
    ["bullet/marker-heading-2", "bullet", "- Alpha\n- ## Bravo Delta\n- Charlie"],
    ["bullet/marker-quote", "bullet", "- Alpha\n- > Bravo Delta\n- Charlie"],
    ["bullet/marker-quote-lines", "bullet", "- Alpha\n- > Bravo\n  > Delta\n- Charlie"],
    ["numbered/marker-heading", "numbered", "1. Alpha\n2. # Bravo Delta\n3. Charlie"],
    ["numbered/marker-quote", "numbered", "1. Alpha\n2. > Bravo Delta\n3. Charlie"],
    ["bullet/marker-heading-nested", "bullet", "- Alpha\n  - # Bravo Delta\n- Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // A GFM table inside a list item, right under the item's words, which it interrupts: a header
  // line, a delimiter row and a body line, in a bullet and a numbered list. A table row is no list
  // item line, so the carets are on Alpha's and Foxtrot's lines only, and the table is compared as
  // a block of Alpha's item.
  for (const [id, kind, text] of [
    ["bullet/table-in-item", "bullet", "- Alpha\n  | Bravo | Charlie |\n  | --- | --- |\n  | Delta | Echo |\n- Foxtrot"],
    ["numbered/table-in-item", "numbered", "1. Alpha\n   | Bravo | Charlie |\n   | --- | --- |\n   | Delta | Echo |\n2. Foxtrot"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // An item of the outer list written two spaces in, after an empty item and a blank line, and a
  // paragraph after a blank line at the same indent, which CommonMark reads after the list: Tab
  // or Shift+Tab on the empty item must leave both where CommonMark read them. Two spaces in,
  // one and three, in a numbered list and in a quote.
  for (const [id, kind, text] of [
    ["bullet/indented-sibling-2", "bullet", "- Alpha\n-\n\n  - Bravo\n\n  Para"],
    ["bullet/indented-sibling-1", "bullet", "- Alpha\n-\n\n - Bravo\n\n Para"],
    ["bullet/indented-sibling-3", "bullet", "- Alpha\n-\n\n   - Bravo\n\n   Para"],
    ["numbered/indented-sibling-2", "numbered", "1. Alpha\n2.\n\n  3. Bravo\n\n  Para"],
    ["bullet/indented-sibling-quoted", "bullet", "> - Alpha\n> -\n>\n>   - Bravo\n>\n>   Para"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // Indented code after a list that a plain move on the empty item before it takes into the
  // item above, so the read-back refuses the newline key and Tab (R7 and R2, spec v65): an empty
  // item and then code six columns in, and a bare item after a blank and then code four in.
  for (const [id, kind, text] of [
    ["bullet/code-after-empty", "bullet", "- Alpha\n- \n\n      code"],
    ["bullet/code-after-bare", "bullet", "- Alpha\n\n-\n\n    - x"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // The reviewer's two paragraph read-back cases, appended so earlier marker-line case ids stay stable.
  // Each Tab on the empty item changes an outside paragraph's container/words.
  for (const [id, text] of [
    ["bullet/readback-review-paragraph-list", "- a\n-\n\n  para\n    - x"],
    ["bullet/readback-review-quote-lazy", "> - p\n>   - a\n>   -\n>\n>     para\n    - x"],
  ] as const) {
    texts.push({ id, kind: "bullet", shape: id.split("/")[1], text });
  }
  // Plan v77's reviewer plain moves, quote boundaries and an adopted-break refusal control.
  // planSet appends their cases after both phases of all earlier texts.
  for (const [id, kind, text] of [
    ["bullet/readback-review-table", "bullet", "- a\n- b\n\n  | c | d |\n  | - | - |\nx | y"],
    ["mixed/readback-review-ordered-parent-block", "mixed", "- Alpha\n  1. Bravo\n\n  para"],
    ["bullet/readback-review-quote-empty", "bullet", "- Alpha\n> - "],
    ["bullet/readback-review-empty-sibling", "bullet", "- Alpha\n\n  - \n\n  - Charlie"],
    ["bullet/readback-review-nested-quote-empty", "bullet", "> - Alpha\n> > - \n> > Para"],
    ["task/readback-review-quoted-empty-task", "task", "> - [ ] Alpha\n> > - [ ] "],
    ["mixed/readback-adopted-break-setext", "mixed", "- Alpha\n  1. Bravo\n  ---"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // Plan v78 item 21's plain moves: padded empty sub-items, whose content column is one past the
  // marker; lines of only spaces in fenced code, which move with their code; and a line of only
  // spaces outside code, which stays. Last, the numbered padded empty sub-item with a sibling, which
  // starts at 1 so that GFM reads Charlie as an item. planSet appends their cases after v77's.
  for (const [id, kind, text] of [
    ["bullet/readback-v78-padded-empty-para", "bullet", "- Alpha\n  -    \n\n    Para"],
    ["bullet/readback-v78-padded-empty-code", "bullet", "- Alpha\n  -  \n\n      code"],
    ["numbered/readback-v78-padded-empty-para", "numbered", "1. Alpha\n   1.   \n\n      Para"],
    ["bullet/readback-v78-padded-empty-sibling", "bullet", "- Alpha\n  -    \n  - Charlie"],
    [
      "mixed/readback-v78-code-blank-adopted",
      "mixed",
      "1. Step\n   - sub\n\n   ```py\n   def f():\n       x = 1\n       \n       return x\n   ```",
    ],
    ["mixed/readback-v78-code-blank-ten", "mixed", "- Zero\n\n  10. Alpha\n\n  11. Bravo\n\n      ```\n      x\n          \n      ```"],
    ["bullet/readback-v78-code-blank-sink", "bullet", "- a\n- b\n\n  ```\n  x\n      \n  ```"],
    ["mixed/readback-v78-blank-outside-code", "mixed", "1. Zero\n2. a\n   - b\n    \n   para"],
    ["numbered/readback-v78-padded-empty-sibling", "numbered", "1. Alpha\n   1.   \n   1. Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // Spec v71's tab-padded empty items, after every v78 case in planSet: the tab can put typed
  // words past the empty item's content column and leave its child as a sibling (difference (4)).
  // A two-digit marker is the negative boundary: its tab and empty content both reach column 4.
  for (const [id, kind, text] of [
    ["bullet/empty-tab-sibling", "bullet", "- Alpha\n  -\t\n  - Charlie"],
    ["numbered/empty-tab-sibling", "numbered", "1. Alpha\n   1.\t\n   1. Charlie"],
    ["mixed/empty-tab-equal-column", "mixed", "9. Alpha\n10.\t\n    - Charlie"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // Plan v82 item 22, after every earlier case: the mapped caret after the first padding tab with
  // a space or tab after it, and matched fenced code whose structural columns move but whose
  // content bytes do not: a partial tab, a full tab, and a numbered 9-to-10 newline split.
  for (const [id, kind, text] of [
    ["bullet/v82-empty-tab-space", "bullet", "- Alpha\n  -\t \n  - Charlie"],
    ["numbered/v82-empty-tab-space", "numbered", "1. Alpha\n   1.\t \n   1. Charlie"],
    ["bullet/v82-empty-tab-tab", "bullet", "- Alpha\n  -\t\t\n  - Charlie"],
    ["numbered/v82-empty-tab-tab", "numbered", "1. Alpha\n   1.\t\t\n   1. Charlie"],
    ["bullet/v82-code-partial-tab", "bullet", "- Alpha\n- Bravo\n\n  ```\n  x\n\t\n  ```"],
    ["bullet/v82-code-full-tab", "bullet", "- Alpha\n- Bravo\n\n  ```\n  x\n  \t\n  ```"],
    ["numbered/v82-newline-code-spaces", "numbered", "9. Alpha\n   ```\n   x\n       \n   ```"],
    ["numbered/v82-newline-code-partial-tab", "numbered", "9. Alpha\n   ```\n   x\n\t\n   ```"],
    ["numbered/v82-newline-code-full-tab", "numbered", "9. Alpha\n   ```\n   x\n   \t\n   ```"],
  ] as const) {
    texts.push({ id, kind, shape: id.split("/")[1], text });
  }
  // Plan v83 item 22, after every earlier case: a tab inside the indent of a moved non-literal line
  // is only columns, so Tab on b keeps b's paragraph and b's child where CommonMark read them.
  for (const [id, text] of [
    ["bullet/v83-tab-indent-paragraph", "- a\n- b\n\n  \tcode"],
    ["bullet/v83-tab-indent-child", "- a\n- b\n  \t- c"],
  ] as const) {
    texts.push({ id, kind: "bullet", shape: id.split("/")[1], text });
  }
  // Code boundaries, after every earlier case: a tab inside indented code's four-column indent is
  // structure, so a lift, a sink, a second code line and a nested child's code keep their code;
  // b's content column inside a tab, where the boundary is a column, not a node offset; a closing
  // fence indented with a tab, which is structure; an unclosed fence whose last line only looks
  // like a fence; and that closing fence under a numbered item the newline key splits to `10.`.
  // Plan v85: a fenced line with a tab in a nested item's indent, sunk and lifted; an item that
  // ends in an unclosed fence before a sibling, in both fence kinds and lifted; and the reviewer's
  // fence shapes for the newline key, a fence under nested items and a fenced line with a tab,
  // under `9.` (to `10.`), `99.` (to `100.`) and a `9.` nested under `- x`, after a blank line,
  // since a list that starts at 9 cannot interrupt a paragraph. The last six are the real helper's
  // Enter, with no plain-move claim. Plan v87 (item 19) leaves out the reviewer's HTML shape under
  // those three numbers and plan v86's Tab over `  <TAB><pre>`: GFM reads an HTML block where the
  // editor holds a paragraph, so the documents differ before any key and no key there can be
  // judged. The production unit rows and the tester's browser cases cover them; the Tab over
  // `  <TAB><pre>` keeps its direct fixtures in fixtures.ts.
  for (const [id, text] of [
    ["bullet/code-boundary-lift", "- a\n  - b\n\n    \tcode"],
    ["bullet/code-boundary-sink", "- a\n- b\n\n  \t  code"],
    ["bullet/code-boundary-lift-more", "- a\n  - b\n\n        code\n    \t  more"],
    ["bullet/code-boundary-nested", "- a\n- b\n  - c\n\n    \tcode"],
    ["bullet/code-boundary-tab-container", "- a\n- b\n\n\t  \tcode"],
    ["bullet/code-boundary-tab-inside", "- a\n- b\n\n  \t\tcode"],
    ["bullet/fence-close-tab", "- a\n- b\n\n  ```\n  x\n  \t```"],
    ["bullet/fence-unclosed-tab", "- a\n- b\n\n  ```\n  x\n  \t  ```"],
    ["numbered/fence-close-newline", "9. Alpha\n\n   ```\n   x\n   \t```"],
    ["bullet/fence-nested-sink", "- a\n- b\n  - c\n    ```\n  \tx\n    ```"],
    ["bullet/fence-nested-lift", "- a\n  - b\n    - c\n      ```\n     \tx\n      ```"],
    ["bullet/fence-open-sibling", "- a\n- b\n  ```\n  x\n  y\n- c"],
    ["bullet/fence-open-sibling-tilde", "- a\n- b\n  ~~~\n  x\n  y\n- c"],
    ["bullet/fence-open-sibling-lift", "- a\n  - b\n    ```\n    x\n- c"],
    ["mixed/newline-nested-fence", "9. a\n\t- c\n\t\t- d\n\n\t\t  ```\n\t\t  x\n\t\t  ```"],
    ["numbered/newline-fence-tab", "9. a\n     ```\n   \tx\n     ```"],
    ["mixed/newline-99-nested-fence", "99. a\n\t- c\n\t\t- d\n\n\t\t  ```\n\t\t  x\n\t\t  ```"],
    ["numbered/newline-99-fence-tab", "99. a\n     ```\n   \tx\n     ```"],
    ["mixed/newline-nested-9-nested-fence", "- x\n\n  9. a\n\t  - c\n\t\t  - d\n\n\t\t    ```\n\t\t    x\n\t\t    ```"],
    ["mixed/newline-nested-9-fence-tab", "- x\n\n  9. a\n       ```\n     \tx\n       ```"],
  ] as const) {
    texts.push({ id, kind: id.split("/")[0] as Kind, shape: id.split("/")[1], text });
  }
  texts.push(...dimensionMatrix().texts, ...tabAfterNestedMarkerTexts(), ...markerPaddingTexts(), ...item37Texts(), ...pieceMatrix().texts);
  const seen = new Set(texts.map(({ text }) => text));
  for (const spec of [...reviewerV10Texts(), ...reviewerV12Texts(), ...reviewerV14Texts(), ...specV84Texts(), ...reviewerV15Texts(), ...reviewerV17Texts()]) {
    if (seen.has(spec.text)) continue;
    seen.add(spec.text);
    texts.push(spec);
  }
  // No spec v92 text is dropped as a repeat: checks outside this tool name each by its id.
  texts.push(...afterCodeMatrix().texts, ...specV92Texts(), ...sameLineQuoteTexts(), ...definitionQuoteMatrix().texts, ...hChainMatrix().texts, ...rawIntentMatrix().texts);
  texts.push(...newlineIntentTexts(), ...thematicMarkerTexts(), ...seedTexts(), ...nestedMarkerWordsTexts(), ...footnoteListTexts(), ...listRespellTexts(), ...tabBoxTexts(), ...closedHtmlTexts());
  texts.push(...boxBelowSweepTexts(), ...tabBoxBelowTexts(), ...movedTabBoxesTexts(), ...definitionTaskBelowTexts(), ...linkBreakRunTexts(), ...markSplitTexts());
  texts.push(...markFamilyTexts(), ...tabAuditTexts(), ...linkCrossingTexts(), ...escapeScaleTexts());
  return texts;
}

/** A place on a line that continues an item's first paragraph, the n-th such line after the marker
 *  line (1 for the line right after it): `start`, where the line goes on with the paragraph's words,
 *  after the quotes and indent the paragraph strips (`lineWordsStart`), so before a blank that code
 *  keeps past the content column or the `>` of a lazy line; `middle`, half way into the line's first
 *  word (its first run of two or more letters or digits); `end`, the line's end. */
export type ContPlaceName = `cont-${number}-${"start" | "middle" | "end"}`;

/** A named place, `col-<n>`, the offset `n` columns into the item's marker line, or a place on a
 *  line that continues the item's first paragraph (`ContPlaceName`). A place stands only on a list
 *  item line, a line of the item's own paragraph or its marker line (spec v49): a line that GFM
 *  reads as part of a heading, a quote, a table or code is none, also on an item's marker line
 *  (`ItemPlaces.itemLine`), so a caret in a table row is no place, as a caret on a line outside a
 *  list is none. */
export type PlaceName =
  | "line-start"
  | "in-marker"
  | "words-start"
  | "word-middle"
  | "line-end"
  | `col-${number}`
  | `at-${number}`
  | ContPlaceName;

/** Where an item stands in a text, as offsets. */
export interface ItemPlaces {
  /** The item's marker. */
  readonly markerAt: number;
  readonly lineStart: number;
  /** The end of the marker line, before its newline. */
  readonly lineEnd: number;
  /** Where GFM's words of the item's first paragraph start (after a task's box), or the end of
   *  the marker line for an item with no paragraph on that line. On a box-only line it stands at
   *  the box, the words GFM reads there. */
  readonly wordsStart: number;
  /** The item's words on its marker line. */
  readonly firstLine: string;
  /** For a box-only line (`- [ ]`, `- [x]`, maybe with spaces after the box), the textarea's empty
   *  task, whether its box is checked; undefined for any other item. GFM reads such a line as an
   *  item whose words are the box, and the textarea helper as an empty item. */
  readonly box: boolean | undefined;
  /** The leaves of the item's first paragraph where it starts on the marker line, which an offset
   *  of that line maps into (`editorPlace`), and the inline size they take in the editor. */
  readonly leaves: readonly SourceLeaf[];
  readonly paragraphSize: number;
  readonly ownParagraphs?: readonly {
    readonly block: number;
    readonly from: number;
    readonly to: number;
    readonly leaves: readonly SourceLeaf[];
    readonly units: readonly Unit[];
  }[];
  /** An item whose first child is a list that starts on its own marker line (`- - Bravo`), or a
   *  footnote definition whose label line opens with such a list (`- [^1]: - a`): that line's words
   *  and end are the inner item's, so this item's places are only its line start and inside its
   *  marker, and Enter at the line's end is the inner item's. */
  readonly sharesLine: boolean;
  /** Whether the marker line is a list item line: false where the item's first block starts on
   *  that line and GFM reads it as a heading, a quote, a table or code (`- # Bravo`, `- > Bravo`),
   *  whose line is part of that block, not of the item's paragraph (spec v49). There the keys act
   *  as outside a list, so the item has no places and no Enter case. A block around the list, as
   *  the quote of `> - Alpha`, is none of the item's; and a heading that a bare `-` on the next
   *  line underlines (`- Alpha` over `  -`) keeps the box's reading, difference (2): its marker line
   *  is a list item line, and the `-` line has the places of a line that continues the words. */
  readonly itemLine: boolean;
  /** Whether the newline key has places on the marker line: not where the item's first block there
   *  is a link reference definition, which is no paragraph, so R7 reads the line as no list item
   *  line; Tab and Shift+Tab keep its places, R2 moving the item from a caret anywhere in it (plan
   *  v251). */
  readonly newlineLine: boolean;
  /** The constructs of the item's first paragraph that the editor holds as one unit (R7), where
   *  a caret or a selection end inside one stands at its nearer edge (`unitEdge`). */
  readonly units: readonly Unit[];
  /** Each place the set presses a key at on the marker line, in the order of `PLACE_ORDER`; a
   *  place at the offset of one before it in `KEEP_ORDER` is left out, so each offset is pressed
   *  at once. */
  readonly places: ReadonlyMap<PlaceName, number>;
  /** Each place on the lines that continue the item's first paragraph past its marker line, line
   *  by line, each line's `start`, `middle` and `end` (`ContPlaceName`), and on the bare `-` line
   *  under words that GFM reads as its heading's underline (`itemLine`); a place at the offset of
   *  one before it on its line (in the order start, end, middle) is left out. The editor holds
   *  each line break of the paragraph as one character, the soft break, and the next line's
   *  quotes and indent as nothing, so these map into the paragraph as its other words do
   *  (`editorPlace`, `inlineOffset`). */
  readonly contPlaces: ReadonlyMap<ContPlaceName, number>;
}

export const PLACE_ORDER: readonly PlaceName[] = [
  "line-start",
  "in-marker",
  "words-start",
  "word-middle",
  "line-end",
];
/** Which of two places at one offset is kept: an empty `-` item's place after its marker is its
 *  words' start, not a place inside its marker. */
const KEEP_ORDER: readonly PlaceName[] = [
  "line-start",
  "words-start",
  "line-end",
  "in-marker",
  "word-middle",
];
/** The blocks (GFM's node types) whose lines are no list item lines, an item's marker line
 *  included where the item's first block is one of them: a heading, a quote, a table and code,
 *  indented or fenced (spec v49). */
const OTHER_BLOCKS: readonly string[] = ["heading", "blockquote", "table", "code"];

export type { MdNode } from "./items.ts";

/** Each list item of `tree`, parsed from `text`, in document order (the order `gfmItems` reads
 *  them in), with its places. The start of a line that holds two markers is the outer item's
 *  place, not the inner one's. `isReference` says whether a name is one of HTML's character
 *  references, for the items' units (`unitsOf`). */
export function itemPlaces(text: string, tree: MdNode, isReference: (name: string) => boolean): ItemPlaces[] {
  const items: ItemPlaces[] = [];
  const visit = (node: MdNode) => {
    if (node.type === "listItem") {
      const own = placesOf(text, node, isReference);
      const outer = items[items.length - 1];
      if (outer?.sharesLine && outer.lineStart === own.lineStart) {
        const places = new Map(own.places);
        places.delete("line-start");
        items.push({ ...own, places });
      } else items.push(own);
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  return items;
}

function placesOf(text: string, item: MdNode, isReference: (name: string) => boolean): ItemPlaces {
  const markerAt = item.position?.start.offset;
  if (markerAt === undefined) throw new Error(`list item with no position in ${JSON.stringify(text)}`);
  const lineStart = text.lastIndexOf("\n", markerAt - 1) + 1;
  const newline = text.indexOf("\n", markerAt);
  const lineEnd = newline === -1 ? text.length : newline;
  const first = item.children?.[0];
  // A task's paragraph keeps the box's offset as its start when its first inline is a mark
  // (`- [ ] **Bold**`), so its words start where its first inline does.
  const paragraphStart =
    first?.type === "paragraph" ? (first.children?.[0]?.position?.start.offset ?? first.position?.start.offset) : undefined;
  const wordsStart =
    paragraphStart !== undefined && paragraphStart <= lineEnd ? paragraphStart : lineEnd;
  // The words end before the spaces that end the line, such as those after an empty item's marker
  // or box.
  const firstLine = text.slice(wordsStart, lineEnd).replace(/[ \t]+$/, "");
  // A box-only line: a first paragraph that is the box alone and ends on the marker line, in one of
  // the editor's own box spellings, `[ ]` or `[x]`; a lone `[X]` is words in the editor too.
  const boxOnly = /^\[([ x])\]$/.exec(firstLine);
  const paragraphEnd = first?.position?.end?.offset;
  const box =
    boxOnly !== null && paragraphEnd !== undefined && paragraphEnd <= lineEnd
      ? boxOnly[1] !== " "
      : undefined;
  const firstWord = /^\S*/.exec(firstLine)?.[0] ?? "";
  const opening = first?.type === "footnoteDefinition" ? first.children?.[0] : first;
  const sharesLine = opening?.type === "list" && (opening.position?.start.offset ?? lineEnd + 1) <= lineEnd;
  const onLine = first?.type === "paragraph" && paragraphStart !== undefined && paragraphStart <= lineEnd;
  // A first paragraph that opens on a later line, after a marker line that holds nothing but the
  // marker and a task's box, is the item's words in the editor as one on the marker line: its lines
  // take the places of lines that continue a paragraph (`contPlaces`), counted from the marker line.
  const opensLater = first?.type === "paragraph" && paragraphStart !== undefined && paragraphStart > lineEnd;
  // GFM starts a task's paragraph right after its box, so with the words on the next line its
  // first text takes that line's indent, which holds no character of the words.
  const leaves = (onLine || opensLater ? markdownLeaves(text, first?.children ?? [], new Map()) : []).map(
    (leaf, index) => {
      const skip = opensLater && index === 0 && leaf.kind === "text" ? (/^[ \t>]*/.exec(leaf.source)?.[0].length ?? 0) : 0;
      return skip === 0 ? leaf : { ...leaf, source: leaf.source.slice(skip), start: leaf.start + skip };
    }
  );
  const units = onLine || opensLater ? unitsOf(text, first?.children ?? [], isReference) : [];
  // A marker line that GFM reads as part of the item's first block, a heading, a quote, a table or
  // code, is no list item line (spec v49): it has no places. A block around the list, such as the
  // quote of `> - Alpha`, is no block of the item and takes none. A heading that a bare `-` on the
  // next line underlines (`- Alpha` over `  -`) keeps the box's reading (difference (2)): the
  // words are the item's paragraph and keep the marker line's places, and the `-` line, the empty
  // item the box reads there, takes the places of a line that continues the item's words.
  const firstAt = first?.position?.start.offset;
  const firstEnd = first?.position?.end?.offset;
  const underlined =
    first?.type === "heading" &&
    firstAt !== undefined &&
    firstEnd !== undefined &&
    text[firstAt] !== "#" &&
    /\n(?:[ \t]*>[ \t]?)*[ \t]*-[ \t]*$/.test(text.slice(firstAt, firstEnd));
  const itemLine =
    underlined || !(first !== undefined && firstAt !== undefined && firstAt <= lineEnd && OTHER_BLOCKS.includes(first.type));
  const newlineLine = itemLine && !(first?.type === "definition" && firstAt !== undefined && firstAt <= lineEnd);
  const offsets: Record<string, number | undefined> = itemLine
    ? {
        "line-start": lineStart,
        "in-marker": markerAt + 1,
        "words-start": sharesLine ? undefined : wordsStart,
        "word-middle":
          !sharesLine && firstWord.length >= 2 ? wordsStart + Math.floor(firstWord.length / 2) : undefined,
        "line-end": sharesLine ? undefined : lineEnd,
      }
    : {};
  const kept = new Set<PlaceName>();
  const seen = new Set<number>();
  for (const name of KEEP_ORDER) {
    const offset = offsets[name];
    if (offset === undefined || seen.has(offset)) continue;
    seen.add(offset);
    kept.add(name);
  }
  const places = new Map<PlaceName, number>();
  for (const name of PLACE_ORDER) {
    const offset = offsets[name];
    if (kept.has(name) && offset !== undefined) places.set(name, offset);
  }
  // Each line after the marker line that the first paragraph goes on over, indented or lazy at
  // column 0, or the bare `-` that underlines the words as a heading: its words start where the
  // paragraph's words go on, and it ends at its line's end.
  const contPlaces = new Map<ContPlaceName, number>();
  if ((onLine || opensLater || underlined) && paragraphEnd !== undefined) {
    for (let line = 1, end = lineEnd; end < paragraphEnd; line++) {
      const start = end + 1;
      const next = text.indexOf("\n", start);
      end = next === -1 ? text.length : next;
      const words = lineWordsStart(text, leaves, start);
      const word = /[\p{L}\p{N}]{2,}/u.exec(text.slice(words, end));
      const at: Record<"start" | "middle" | "end", number | undefined> = {
        end,
        middle: word === null ? undefined : words + word.index + Math.floor(word[0].length / 2),
        start: words,
      };
      // A place at the offset of one before it on the line, in the order start, end, middle, is
      // pressed once, under that one's name.
      const seenOnLine = new Set<number>();
      for (const where of ["start", "end", "middle"] as const) {
        const offset = at[where];
        if (offset === undefined || seenOnLine.has(offset)) at[where] = undefined;
        else seenOnLine.add(offset);
      }
      for (const where of ["start", "middle", "end"] as const) {
        const offset = at[where];
        if (offset !== undefined) contPlaces.set(`cont-${line}-${where}`, offset);
      }
    }
  }
  const paragraphSize = inlineSize(leaves);
  const ownParagraphs = (item.children ?? []).flatMap((block, index) => {
    if (block.type !== "paragraph" || index === 0) return [];
    const start = block.position?.start.offset;
    const end = block.position?.end?.offset;
    if (start === undefined || end === undefined) return [];
    return [{
      block: index + Number(first?.type !== "paragraph"),
      from: text.lastIndexOf("\n", start - 1) + 1,
      leaves: markdownLeaves(text, block.children ?? [], new Map()),
      to: end,
      units: unitsOf(text, block.children ?? [], isReference),
    }];
  });
  return {
    box,
    contPlaces,
    firstLine,
    itemLine,
    newlineLine,
    leaves,
    lineEnd,
    lineStart,
    markerAt,
    paragraphSize,
    places,
    sharesLine,
    units,
    wordsStart,
    ownParagraphs,
  };
}

/** The word put after each box-only line's box in the editor's seed, and deleted in the editor
 *  before any key, so that each such item is an empty task item. */
export const PLACEHOLDER = "Qqq";

/** `text` with ` Qqq` after each box-only line's box: what the editor loads where it stands in for
 *  the textarea's empty tasks. */
export function withPlaceholders(text: string, items: readonly ItemPlaces[]): string {
  let seed = text;
  for (const item of [...items].reverse()) {
    if (item.box === undefined) continue;
    const at = item.wordsStart + item.firstLine.length;
    seed = `${seed.slice(0, at)} ${PLACEHOLDER}${seed.slice(at)}`;
  }
  return seed;
}

/** The places of the items of a box-reading seed (`boxReadingSeed` in named.ts), `places` read from
 *  it, each item filled on a line that starts at an offset in `filled` holding no words, as the
 *  editor empties its `PLACEHOLDER` before any key. */
export function seededPlaces(places: readonly ItemPlaces[], filled: readonly number[]): ItemPlaces[] {
  return places.map((item) =>
    filled.includes(item.lineStart) && item.firstLine.trim() === PLACEHOLDER ? { ...item, leaves: [], paragraphSize: 0 } : item);
}

/** The editor's place for an offset of the text, given where the item's first paragraph's
 *  content starts in the document: the editor has no place in a line's start, an indent, a quote
 *  prefix, a marker or a task box, so each is the start of the paragraph; an offset in the words
 *  of the marker line, or of a line that continues the paragraph, stands where `inlineOffset`
 *  puts it among the paragraph's characters and inline nodes: each line break of the paragraph,
 *  with the next line's quotes and indent, is one character, the soft break; an offset in a
 *  mark's delimiters or a link's address stands at the edge of its words, one inside a picture or
 *  an HTML tag before it, and one in the spaces after the words at their end. With `emptyTasks`,
 *  the editor's item for a box-only line is an empty task, whose empty paragraph has one place,
 *  where every place of the line maps; without it, the editor holds the box as the paragraph's
 *  text. */
export function editorPlace(
  item: ItemPlaces,
  paragraphStart: number,
  offset: number,
  emptyTasks: boolean
): number {
  if ((emptyTasks && item.box !== undefined) || offset <= item.wordsStart) return paragraphStart;
  return paragraphStart + inlineOffset(item.leaves, offset);
}

export type Key = "Enter" | "Tab" | "Shift-Tab";

export interface Place {
  readonly item: number;
  readonly name: PlaceName;
}

export interface CaseSpec {
  /** The case's index in the whole set, the same in every shard. */
  readonly id: number;
  readonly textId: string;
  readonly key: Key;
  /** A caret, a selection, or Enter's caret anywhere on a line of an item's words but its end
   *  (`mid-line`): on the marker line, or on a line that continues the item's first paragraph. */
  readonly scope: "caret" | "selection" | "mid-line";
  readonly from: Place;
  readonly to?: Place;
}

const SELECTION_STARTS: readonly PlaceName[] = ["line-start", "in-marker", "words-start", "word-middle"];

/** The cases of one text on its items' marker lines, whose items stand at `items`, numbered on
 *  from `first`: Enter at the end of each item's marker line (but an item whose line holds an
 *  inner item's marker, or whose line is no list item line for that key, `ItemPlaces.newlineLine`),
 *  and at each of its other places before that end; Tab and Shift+Tab with a caret at each place
 *  of each item.
 *  The construct item of a text with a construct (`TextSpec.construct`) has every offset of its
 *  marker line as a place (`col-<n>`), and its selections are those with an end inside the
 *  construct (`constructSelections`); any other text has every selection from a start place of
 *  item i to any place of item j, i < j, and its exact selections (`TextSpec.selections`) where no
 *  such selection has both their offsets. The places on the lines that continue an item's first
 *  paragraph have their own cases (`contCasesFor`). */
export function casesFor(text: TextSpec, items: readonly ItemPlaces[], first: number): CaseSpec[] {
  const cases: CaseSpec[] = [];
  const add = (spec: Omit<CaseSpec, "id" | "textId">) =>
    cases.push({ id: first + cases.length, textId: text.id, ...spec });
  const construct = constructOf(text, items);
  const exactCarets: NonNullable<TextSpec["carets"]>[number][] = [
    ...(text.carets ?? []),
    ...(text.exactCarets ?? []).map((offset) => ({ item: items.findLastIndex((item) => item.lineStart <= offset), offset })),
  ];
  const placesOfItem = (item: number): PlaceName[] =>
    item === construct?.item ? columns(items[item]) : [...items[item].places.keys()];
  for (let item = 0; item < items.length; item++) {
    if (!items[item].sharesLine && items[item].newlineLine) add({ from: { item, name: "line-end" }, key: "Enter", scope: "caret" });
  }
  for (let item = 0; item < items.length; item++) {
    for (const name of placesOfItem(item)) {
      if (items[item].newlineLine && offsetOf(items, { item, name }) !== items[item].lineEnd)
        add({ from: { item, name }, key: "Enter", scope: "mid-line" });
    }
  }
  for (const { item, offset, keys = ["Enter"] } of exactCarets) {
    if (keys.includes("Enter") && !cases.some((each) => each.key === "Enter" && offsetOf(items, each.from) === offset))
      add({ from: { item, name: `at-${offset}` }, key: "Enter", scope: offset === items[item].lineEnd ? "caret" : "mid-line" });
  }
  for (const key of ["Tab", "Shift-Tab"] as const) {
    for (let item = 0; item < items.length; item++) {
      for (const name of placesOfItem(item)) add({ from: { item, name }, key, scope: "caret" });
    }
    for (const { item, offset, keys } of exactCarets) {
      if (keys?.includes(key) && !cases.some((each) => each.key === key && each.scope === "caret" && offsetOf(items, each.from) === offset))
        add({ from: { item, name: `at-${offset}` }, key, scope: "caret" });
    }
  }
  for (const key of ["Tab", "Shift-Tab"] as const) {
    if (construct !== undefined) {
      for (const [from, to] of constructSelections(items, construct)) {
        // An end at the construct's start can meet a start at the item's words' start.
        if (offsetOf(items, from) !== offsetOf(items, to)) add({ from, key, scope: "selection", to });
      }
      continue;
    }
    for (let i = 0; i < items.length; i++) {
      for (let j = i + 1; j < items.length; j++) {
        for (const start of SELECTION_STARTS) {
          if (!items[i].places.has(start)) continue;
          for (const end of items[j].places.keys()) {
            add({ from: { item: i, name: start }, key, scope: "selection", to: { item: j, name: end } });
          }
        }
      }
    }
  }
  const exact = (offset: number): Place => ({ item: items.findLastIndex((item) => item.lineStart <= offset), name: `at-${offset}` });
  for (const key of ["Tab", "Shift-Tab"] as const) {
    for (const { from, to } of text.selections ?? []) {
      if (!cases.some((each) => each.key === key && each.scope === "selection" && each.to !== undefined &&
        offsetOf(items, each.from) === from && offsetOf(items, each.to) === to))
        add({ from: exact(from), key, scope: "selection", to: exact(to) });
    }
  }
  return cases;
}

/** The cases of one text at the places on the lines that continue its items' first paragraphs
 *  (`ItemPlaces.contPlaces`), numbered on from `first`: Enter at each such place, a `caret` case
 *  at a line's end and a `mid-line` case elsewhere, as on a marker line; Tab and Shift+Tab with a
 *  caret at each; and Tab and Shift+Tab over every selection that ends at one, from a start place
 *  on the marker line of the same item or of an item before it. A list item line is the item's
 *  marker line or a line that continues its paragraph, and the keys act there as in the item. */
export function contCasesFor(text: TextSpec, items: readonly ItemPlaces[], first: number): CaseSpec[] {
  const cases: CaseSpec[] = [];
  const add = (spec: Omit<CaseSpec, "id" | "textId">) =>
    cases.push({ id: first + cases.length, textId: text.id, ...spec });
  for (let item = 0; item < items.length; item++) {
    for (const name of items[item].contPlaces.keys())
      add({ from: { item, name }, key: "Enter", scope: name.endsWith("-end") ? "caret" : "mid-line" });
  }
  for (const key of ["Tab", "Shift-Tab"] as const) {
    for (let item = 0; item < items.length; item++) {
      for (const name of items[item].contPlaces.keys()) add({ from: { item, name }, key, scope: "caret" });
    }
  }
  for (const key of ["Tab", "Shift-Tab"] as const) {
    for (let j = 0; j < items.length; j++) {
      for (const end of items[j].contPlaces.keys()) {
        for (let i = 0; i <= j; i++) {
          for (const start of SELECTION_STARTS) {
            if (items[i].places.has(start))
              add({ from: { item: i, name: start }, key, scope: "selection", to: { item: j, name: end } });
          }
        }
      }
    }
  }
  return cases;
}

/** A text of the set, with its items' places and its cases. */
export interface TextPlan {
  readonly spec: TextSpec;
  readonly items: readonly ItemPlaces[];
  readonly cases: readonly CaseSpec[];
}

/** The whole set (`generateTexts`), each text with its items' places and cases. The original
 *  texts keep their two phases: marker-line cases, then continuation-line cases. Plan v77's appended
 *  texts run both phases afterwards, plan v78's after those, then spec v71's tab texts, plan
 *  v82's, plan v83's and the code-boundary texts, preserving every earlier case id, continuation
 *  ids too. */
export function planSet(placesOfText: (text: string) => ItemPlaces[]): {
  readonly plans: TextPlan[];
  readonly total: number;
} {
  let total = 0;
  const phases = [casesFor, contCasesFor];
  const plans = generateTexts().map((spec) => ({ cases: [] as CaseSpec[], items: placesOfText(spec.text), spec }));
  const v77 = plans.findIndex(({ spec }) => spec.id === "bullet/readback-review-table");
  const v78 = plans.findIndex(({ spec }) => spec.id === "bullet/readback-v78-padded-empty-para");
  const tabs = plans.findIndex(({ spec }) => spec.id === "bullet/empty-tab-sibling");
  const v82 = plans.findIndex(({ spec }) => spec.id === "bullet/v82-empty-tab-space");
  const v83 = plans.findIndex(({ spec }) => spec.id === "bullet/v83-tab-indent-paragraph");
  const codeBoundary = plans.findIndex(({ spec }) => spec.id === "bullet/code-boundary-lift");
  const dimensions = plans.findIndex(({ spec }) => spec.id.startsWith("bullet/dimensions/"));
  const markerPadding = plans.findIndex(({ spec }) => spec.id === "bullet/dimensions/new-item-marker/tab-indented-code");
  const item37 = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/reviewer-item37/"));
  const v10 = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/reviewer-v10/"));
  const v12 = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/reviewer-v12/"));
  const v14 = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/reviewer-v14/"));
  const v84 = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/spec-v84/"));
  const v15 = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/reviewer-v15/"));
  const v17 = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/reviewer-v17/"));
  const v92 = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/spec-v92/"));
  const sameLineQuote = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/same-line-quote/"));
  const definitionQuote = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/definition-quote/"));
  const hChain = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/h-chain/"));
  const rawIntent = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/raw-intent/"));
  const newlineIntent = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/newline-intent/"));
  const thematicMarker = plans.findIndex(({ spec }) => spec.id.includes("/dimensions/thematic-marker/"));
  const recursiveThematicMarker = plans.findIndex(({ spec }) => spec.id === "bullet/dimensions/thematic-marker/dash-recursive");
  const seeds = plans.findIndex(({ spec }) => spec.id.startsWith("seeds/"));
  const nestedMarkerWords = plans.findIndex(({ spec }) => spec.id.includes("/nested-marker-words/"));
  const footnoteList = plans.findIndex(({ spec }) => spec.id.includes("/footnote-list/"));
  const listRespell = plans.findIndex(({ spec }) => spec.id.includes("/list-respell/"));
  const tabBox = plans.findIndex(({ spec }) => spec.id.includes("/tab-box/"));
  const closedHtml = plans.findIndex(({ spec }) => spec.id.includes("/closed-html/"));
  const boxBelowSweep = plans.findIndex(({ spec }) => spec.id.includes("/box-below-sweep/"));
  const tabBoxBelow = plans.findIndex(({ spec }) => spec.id.includes("/tab-box-below/"));
  const movedTabBoxes = plans.findIndex(({ spec }) => spec.id.includes("/moved-tab-boxes/"));
  const definitionTaskBelow = plans.findIndex(({ spec }) => spec.id.includes("/definition-task-below/"));
  const linkBreakRun = plans.findIndex(({ spec }) => spec.id.includes("/link-break-run/"));
  const markSplit = plans.findIndex(({ spec }) => spec.id.includes("/mark-split/"));
  const markFamily = plans.findIndex(({ spec }) => spec.id.includes("/mark-family/"));
  const tabAudit = plans.findIndex(({ spec }) => spec.id.includes("/tab-audit/"));
  const linkCrossing = plans.findIndex(({ spec }) => spec.id.includes("/link-crossing/"));
  const escapeScale = plans.findIndex(({ spec }) => spec.id.includes("/escape-scale/"));
  const appended = [seeds, nestedMarkerWords, footnoteList, listRespell, tabBox, closedHtml, boxBelowSweep, tabBoxBelow, movedTabBoxes, definitionTaskBelow, linkBreakRun, markSplit, markFamily, tabAudit, linkCrossing, escapeScale];
  if ([v77, v78, tabs, v82, v83, codeBoundary, dimensions, markerPadding, item37, v10, v12, v14, v84, v15, v17, v92, sameLineQuote, definitionQuote, hChain, rawIntent, newlineIntent, thematicMarker, recursiveThematicMarker, ...appended].includes(-1)) throw new Error("the first text of an appended group is missing");
  const starts = [0, v77, v78, tabs, v82, v83, codeBoundary, dimensions, markerPadding, item37, v10, v12, v14, v84, v15, v17, v92, sameLineQuote, definitionQuote, hChain, rawIntent, newlineIntent, thematicMarker, recursiveThematicMarker, ...appended, plans.length];
  for (const group of starts.slice(1).map((end, index) => plans.slice(starts[index], end))) {
    for (const casesOf of phases) {
      for (const plan of group) {
        const more = casesOf(plan.spec, plan.items, total);
        total += more.length;
        plan.cases.push(...more);
      }
    }
  }
  return { plans, total };
}

/** Where a text's construct stands: the item whose marker line holds it, and its offsets. */
interface Construct {
  readonly item: number;
  readonly start: number;
  readonly end: number;
}

function constructOf(text: TextSpec, items: readonly ItemPlaces[]): Construct | undefined {
  if (text.construct === undefined) return undefined;
  const start = text.text.indexOf(text.construct);
  const item = items.findIndex((each) => each.wordsStart <= start && start < each.lineEnd);
  if (start === -1 || item === -1) throw new Error(`no item holds ${text.construct} in ${JSON.stringify(text.text)}`);
  return { end: start + text.construct.length, item, start };
}

/** Every offset of the item's marker line, its start to its end, as a place. */
function columns(item: ItemPlaces): PlaceName[] {
  return Array.from({ length: item.lineEnd - item.lineStart + 1 }, (_, column) => `col-${column}` as const);
}

/** The selections with an end at the construct's start or inside it (an offset before its end,
 *  before its first opening delimiter included): from each such offset to the middle of each
 *  later item's first word (its words' start where it has none); from each earlier item's words'
 *  start to each such offset; and within the construct's item, from its words' start to each such
 *  offset and from each to the end of its line. */
function constructSelections(items: readonly ItemPlaces[], construct: Construct): (readonly [Place, Place])[] {
  const own = items[construct.item];
  const inside = Array.from(
    { length: construct.end - construct.start },
    (_, index): Place => ({ item: construct.item, name: `col-${construct.start + index - own.lineStart}` })
  );
  const middle = (item: number): Place => {
    const { places } = items[item];
    const name = (["word-middle", "words-start", "line-start"] as const).find((each) => places.has(each));
    return { item, name: name ?? "line-start" };
  };
  const start = (item: number): Place => ({
    item,
    name: items[item].places.has("words-start") ? "words-start" : "line-start",
  });
  const selections: (readonly [Place, Place])[] = [];
  for (const end of inside) {
    for (let later = construct.item + 1; later < items.length; later++) selections.push([end, middle(later)]);
  }
  for (let earlier = 0; earlier < construct.item; earlier++) {
    for (const end of inside) selections.push([start(earlier), end]);
  }
  for (const end of inside) {
    selections.push([start(construct.item), end]);
    selections.push([end, { item: construct.item, name: "line-end" }]);
  }
  return selections;
}

/** The offset of `place`. Enter's place, the end of the marker line, is always there, even where
 *  an empty item's words start at the same offset; `col-<n>` is `n` columns into the line; a
 *  `cont-` place stands on a line that continues the item's first paragraph. */
export function offsetOf(items: readonly ItemPlaces[], place: Place): number {
  const item = items[place.item];
  const offset =
    place.name === "line-end"
      ? item.lineEnd
      : place.name.startsWith("col-")
        ? item.lineStart + Number(place.name.slice(4))
        : place.name.startsWith("at-")
          ? Number(place.name.slice(3))
          : place.name.startsWith("cont-")
            ? item.contPlaces.get(place.name as ContPlaceName)
            : item.places.get(place.name);
  if (offset === undefined) throw new Error(`no place ${place.name} for item ${place.item}`);
  return offset;
}

/** The offset of `place` of `text` where R7 puts it for `key` and `scope`. For Enter, inside a
 *  construct the editor holds as one unit, at that construct's nearer edge (`unitEdge`), and at
 *  its start where it goes on past the end of the caret's line (the marker line, or the line that
 *  continues the item's paragraph). For an end of a Tab or Shift+Tab selection, where the keys
 *  read it to decide which items move: inside such a construct at its nearer edge, its start
 *  where both are as near (the helper's `selectionTabEdit` reads it there too). For a Tab or
 *  Shift+Tab caret, the place's own offset: R7 (spec v32) keeps a caret inside the words.
 *  `editorPlace` then maps the offset to the editor's nearest place: one in a mark's delimiters to
 *  the edge of its marked words, and one before the item's words to the start of its first
 *  paragraph. */
export function r7Offset(
  text: string,
  items: readonly ItemPlaces[],
  place: Place,
  key: Key,
  scope: CaseSpec["scope"]
): number {
  const offset = offsetOf(items, place);
  const item = items[place.item];
  if (key === "Enter") {
    const newline = text.indexOf("\n", offset);
    const paragraph = item.ownParagraphs?.find((paragraph) => paragraph.from <= offset && offset <= paragraph.to);
    return unitEdge(text, paragraph?.units ?? item.units, offset, newline === -1 ? text.length : newline);
  }
  return scope === "selection" ? unitEdge(text, item.units, offset) : offset;
}

export function placeLabel(spec: Pick<CaseSpec, "from" | "to">): string {
  const one = (place: Place) => `${place.item + 1}:${place.name}`;
  return spec.to === undefined ? one(spec.from) : `${one(spec.from)}..${one(spec.to)}`;
}
