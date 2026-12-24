import type { Clipboard } from "./paste";

export type PasteTarget =
  | { readonly caretAfter: string }
  | { readonly selectText: string }
  | { readonly cells: readonly [string, string] }
  | { readonly noPaste: true };

export interface PasteCase {
  readonly name: string;
  readonly spec: string;
  readonly target: PasteTarget;
  readonly clipboard?: Clipboard;
  readonly copyCells?: readonly [string, string];
  readonly stored: string;
  readonly hardBreaks?: number;
  readonly rows?: readonly (readonly string[])[];
}

function targetName(target: PasteTarget): string {
  if ("caretAfter" in target) return `at the caret after "${target.caretAfter}"`;
  if ("selectText" in target) return `over the selected "${target.selectText}"`;
  if ("noPaste" in target) return "nowhere";
  const [from, to] = target.cells;
  return from === to ? `onto the cell ${from}` : `onto ${from} to ${to}`;
}

function targetAt(target: string | readonly [string, string]): PasteTarget {
  return typeof target === "string" ? { caretAfter: target } : { cells: target };
}

const cases: PasteCase[] = [];

const loneAsk = ':::ask{#d2 urgency="med" multiple="false"}\nWhich one?\n\n- A\n- B\n:::\n';

const table = "| alpha one | beta two |\n| --- | --- |\n| gamma three | delta four |\n";
for (const [cell, quote, pasted, stored] of [
  [
    "a body cell",
    "delta",
    "First\n\nSecond\n",
    "| alpha one | beta two |\n| --- | --- |\n| gamma three | deltaFirst Second four |\n",
  ],
  [
    "a header cell",
    "alpha",
    "First\n\nSecond\n",
    "| alphaFirst Second one | beta two |\n| --- | --- |\n| gamma three | delta four |\n",
  ],
  [
    "a body cell",
    "delta",
    loneAsk,
    "| alpha one | beta two |\n| --- | --- |\n| gamma three | deltaWhich one? A B four |\n",
  ],
  [
    "a header cell",
    "alpha",
    loneAsk,
    "| alphaWhich one? A B one | beta two |\n| --- | --- |\n| gamma three | delta four |\n",
  ],
  [
    "a body cell",
    "delta",
    "First\nSecond",
    "| alpha one | beta two |\n| --- | --- |\n| gamma three | deltaFirst Second four |\n",
  ],
  [
    "a body cell",
    "delta",
    "More words.",
    "| alpha one | beta two |\n| --- | --- |\n| gamma three | deltaMore words. four |\n",
  ],
] as const) {
  cases.push({
    clipboard: { html: "", text: pasted },
    name: `${JSON.stringify(pasted)} pasted as plain text into ${cell} stays in that cell`,
    spec: table,
    stored,
    target: { caretAfter: quote },
  });
}

const html =
  '<p><strong>Bold</strong> <a href="https://example.com">Link</a> <code>Code</code></p><p><em>Second</em></p>';
for (const [cell, quote, stored] of [
  [
    "a body cell",
    "delta",
    "| alpha one | beta two |\n| --- | --- |\n| gamma three | delta**Bold** [Link](https://example.com) `Code` *Second* four |\n",
  ],
  [
    "a header cell",
    "alpha",
    "| alpha**Bold** [Link](https://example.com) `Code` *Second* one | beta two |\n| --- | --- |\n| gamma three | delta four |\n",
  ],
] as const) {
  cases.push({
    clipboard: { html, text: "Bold Link Code\n\nSecond" },
    name: `HTML pasted into ${cell} stays in that cell with its marks`,
    spec: table,
    stored,
    target: { caretAfter: quote },
  });
}

const boldTable = "| alpha one | beta two |\n| --- | --- |\n| gamma three | **delta** four |\n";
for (const [name, clipboard, target, stored] of [
  ["plain text", { html: "", text: "x" }, "after bold text", "**deltax** four"],
  ["plain text", { html: "", text: "x" }, "over selected bold text", "**x** four"],
  ["HTML", { html: "<p>x</p>", text: "x" }, "after bold text", "**deltax** four"],
  ["HTML", { html: "<p>x</p>", text: "x" }, "over selected bold text", "**x** four"],
  [
    "two paragraphs",
    { html: "", text: "First\n\nSecond\n" },
    "after bold text",
    "**delta**First Second four",
  ],
] as const) {
  cases.push({
    clipboard,
    name: `${name} pasted ${target} in a cell stores ${JSON.stringify(stored)}`,
    spec: boldTable,
    stored: `| alpha one | beta two |\n| --- | --- |\n| gamma three | ${stored} |\n`,
    target:
      target === "over selected bold text" ? { selectText: "delta" } : { caretAfter: "delta" },
  });
}

const copiedCells = "<table><tr><th>one</th><th>two</th></tr><tr><td>1</td><td>2</td></tr></table>";
for (const [cell, quote, stored] of [
  ["a header cell", "alpha", "| one | two |\n| --- | --- |\n| 1 | 2 |\n"],
  [
    "a body cell",
    "delta",
    "| alpha one | beta two |  |\n| --- | --- | --- |\n| gamma three | one | two |\n|  | 1 | 2 |\n",
  ],
] as const) {
  cases.push({
    clipboard: { html: copiedCells, text: "one\ttwo\n1\t2" },
    name: `cells copied from a table and pasted into ${cell} fill the table from there`,
    spec: table,
    stored,
    target: { caretAfter: quote },
  });
}

for (const [source, sheetHtml] of [
  [
    "Google Sheets",
    '<google-sheets-html-origin><style type="text/css"><!--td {border: 1px solid #cccccc;}--></style><table><tbody><tr><td>S1</td><td>S2</td></tr><tr><td>T1</td><td>T2</td></tr></tbody></table></google-sheets-html-origin>',
  ],
  [
    "Excel",
    "<html><head><meta name=ProgId content=Excel.Sheet><style><!--td {mso-number-format:General;}--></style></head><body><table><!--StartFragment--><tr><td>S1</td><td>S2</td></tr><tr><td>T1</td><td>T2</td></tr><!--EndFragment--></table></body></html>",
  ],
] as const) {
  cases.push({
    clipboard: { html: sheetHtml, text: "S1\tS2\nT1\tT2" },
    name: `a copy from ${source} pasted into a header cell fills the table from there`,
    spec: table,
    stored: "| S1 | S2 |\n| --- | --- |\n| T1 | T2 |\n",
    target: { caretAfter: "alpha" },
  });
}

cases.push({
  clipboard: {
    html: "<p>Intro</p><table><tr><td>c1</td><td>c2</td></tr></table>",
    text: "Intro\nc1\tc2",
  },
  name: "HTML holding a paragraph and a table, pasted into a body cell, stays in that cell",
  spec: table,
  stored: "| alpha one | beta two |\n| --- | --- |\n| gamma three | deltaIntro c1 c2 four |\n",
  target: { caretAfter: "delta" },
});

for (const how of ["drag", "shift-click"] as const) {
  cases.push({
    clipboard: { html: "", text: "H1\tH2\nB1\tB2" },
    name: `tab-separated text pasted onto four cells selected by ${how} fills them as a grid`,
    spec: table,
    stored: "| H1 | H2 |\n| --- | --- |\n| B1 | B2 |\n",
    target: { cells: ["alpha one", "delta four"] },
  });
}

const lineBreakHtml = { html: "<p>one<br>two</p>", text: "one\ntwo" };
const lineBreakCells = {
  html: "<table><tr><td>b1<br>b2</td><td>c</td></tr></table>",
  text: "b1\nb2\tc",
};
for (const [name, clipboard, target, stored] of [
  [
    "HTML with a line break",
    lineBreakHtml,
    ["alpha one", "gamma three"],
    "| one two | beta two |\n| --- | --- |\n| one two | delta four |\n",
  ],
  [
    "HTML with a line break",
    lineBreakHtml,
    ["alpha one", "delta four"],
    "| one two | one two |\n| --- | --- |\n| one two | one two |\n",
  ],
  [
    "a code block's HTML",
    { html: "<pre><code>line1\nline2</code></pre>", text: "line1\nline2" },
    ["alpha one", "delta four"],
    "| line1 line2 | line1 line2 |\n| --- | --- |\n| line1 line2 | line1 line2 |\n",
  ],
  [
    "cells holding a line break",
    lineBreakCells,
    "delta",
    "| alpha one | beta two |  |\n| --- | --- | --- |\n| gamma three | b1 b2 | c |\n",
  ],
  [
    "cells holding a line break",
    lineBreakCells,
    "alpha",
    "| b1 b2 | c |\n| --- | --- |\n| gamma three | delta four |\n",
  ],
  [
    "cells holding a line break",
    lineBreakCells,
    ["gamma three", "delta four"],
    "| alpha one | beta two |\n| --- | --- |\n| b1 b2 | c |\n",
  ],
  [
    "cells holding a line break",
    lineBreakCells,
    ["alpha one", "delta four"],
    "| b1 b2 | c |\n| --- | --- |\n| b1 b2 | c |\n",
  ],
] as const) {
  const where = targetAt(target);
  cases.push({
    clipboard,
    hardBreaks: 0,
    name: `${name} pasted ${targetName(where)} keeps each cell on one line`,
    spec: table,
    stored,
    target: where,
  });
}

const cellBlocks = [
  ["two paragraphs", "<p>x</p><p>y</p>", "x y"],
  ["a list", "<ul><li>a</li><li>b</li></ul>", "a b"],
  ["text then a list", "a<ul><li>i</li><li>j</li></ul>", "a i j"],
  ["text then a paragraph", "a<p>b</p>", "a b"],
  ["a paragraph then text", "<p>x</p>tail", "x tail"],
  ["bold text then a paragraph", "<b>x</b><p>y</p>", "**x** y"],
  ["text around a rule", "a<hr>b", "a b"],
  ["a table", "o1<table><tr><td>i1</td><td>i2</td></tr></table>", "o1 i1 i2"],
] as const;
for (const [blocks, cellHtml, joined] of cellBlocks) {
  const clipboard = {
    html: `<table><tr><td>${cellHtml}</td><td>z</td></tr></table>`,
    text: `${joined.replaceAll("*", "")}\tz`,
  };
  for (const [target, stored] of [
    [
      "delta",
      `| alpha one | beta two |  |\n| --- | --- | --- |\n| gamma three | ${joined} | z |\n`,
    ],
    ["alpha", `| ${joined} | z |\n| --- | --- |\n| gamma three | delta four |\n`],
    [
      ["delta four", "delta four"],
      `| alpha one | beta two |\n| --- | --- |\n| gamma three | ${joined} |\n`,
    ],
    [["gamma three", "delta four"], `| alpha one | beta two |\n| --- | --- |\n| ${joined} | z |\n`],
    [["alpha one", "delta four"], `| ${joined} | z |\n| --- | --- |\n| ${joined} | z |\n`],
  ] as const) {
    const where = targetAt(target);
    cases.push({
      clipboard,
      name: `cells, one holding ${blocks}, pasted ${targetName(where)} keep all of it`,
      spec: table,
      stored,
      target: where,
    });
  }
}

const threeColumns = "| c1 | c2 | c3 |\n| --- | --- | --- |\n| d1 | d2 | d3 |\n";
const image = "![](https://example.com/i.png)";
for (const [shape, shapeHtml, cells] of [
  ["a list of 2 items", "<ul><li>a</li><li>b</li></ul>", ["a", "b"]],
  ["a list of 3 items", "<ul><li>a</li><li>b</li><li>c</li></ul>", ["a", "b", "c"]],
  ["an ordered list of 2 items", "<ol><li>a</li><li>b</li></ol>", ["a", "b"]],
  ["an ordered list of 3 items", "<ol><li>a</li><li>b</li><li>c</li></ol>", ["a", "b", "c"]],
  ["two paragraphs", "<p>x</p><p>y</p>", ["x", "y"]],
  ["a line then a block, as a Gmail copy", "Line one<div>line two</div>", ["Line one", "line two"]],
  ["text then a paragraph", "lead<p>b</p>", ["lead", "b"]],
  ["a paragraph then text", "<p>a</p>tail", ["a", "tail"]],
  [
    "a paragraph then a table",
    "<p>lead</p><table><tr><td>one</td><td>two</td></tr></table>",
    ["lead", "one", "two"],
  ],
  [
    "a partial copy of three paragraphs",
    "<span>end of one</span><p>two</p><span>start of three</span>",
    ["end of one", "two", "start of three"],
  ],
  ["a paragraph then an image", '<p>a</p><img src="https://example.com/i.png">', ["a", image]],
] as const) {
  for (const [to, row] of [
    ["d2", `| ${cells[0]} | ${cells[1]} | d3 |`],
    ["d3", `| ${cells[0]} | ${cells[1]} | ${cells[2] ?? cells[0]} |`],
  ] as const) {
    cases.push({
      clipboard: { html: shapeHtml, text: cells.join("\n") },
      name: `${shape} pasted onto d1 to ${to} fills them one line each`,
      spec: threeColumns,
      stored: `| c1 | c2 | c3 |\n| --- | --- | --- |\n${row}\n`,
      target: { cells: ["d1", to] },
    });
  }
}

const emptyFirstRow = {
  html: "<table><tr></tr><tr><td>a</td><td>b</td></tr></table>",
  text: "a\tb",
};
const emptyLastRow = {
  html: "<table><tr><td>a</td><td>b</td></tr><tr></tr></table>",
  text: "a\tb",
};
for (const [clipboard, target, stored] of [
  [
    emptyFirstRow,
    "delta",
    "| alpha one | beta two |  |\n| --- | --- | --- |\n| gamma three | a | b |\n",
  ],
  [emptyFirstRow, "alpha", "| a | b |\n| --- | --- |\n| gamma three | delta four |\n"],
  [
    emptyFirstRow,
    ["gamma three", "delta four"],
    "| alpha one | beta two |\n| --- | --- |\n| a | b |\n",
  ],
  [emptyLastRow, ["alpha one", "delta four"], "| a | b |\n| --- | --- |\n| a | b |\n"],
] as const) {
  const row = clipboard === emptyFirstRow ? "first" : "last";
  const where = targetAt(target);
  cases.push({
    clipboard,
    name: `cells whose ${row} row is empty, pasted ${targetName(where)}, paste the other row`,
    spec: table,
    stored,
    target: where,
  });
}

cases.push({
  clipboard: { html: "<table><tr></tr></table>", text: "" },
  name: "a table with no cells, pasted onto the whole table, empties its cells",
  spec: table,
  stored: "|  |  |\n| --- | --- |\n|  |  |\n",
  target: { cells: ["alpha one", "delta four"] },
});

const threeRows =
  "| alpha one | beta two |\n| --- | --- |\n| gamma three | delta four |\n| eps five | zeta six |\n";
for (const target of [
  "a caret in another row's cell",
  "a selection of another row's cells",
] as const) {
  cases.push({
    copyCells: ["gamma three", "delta four"],
    name: `cells copied in the editor and pasted at ${target} arrive as the same cells`,
    spec: threeRows,
    stored:
      "| alpha one | beta two |\n| --- | --- |\n| gamma three | delta four |\n| gamma three | delta four |\n",
    target:
      target === "a caret in another row's cell"
        ? { caretAfter: "eps" }
        : { cells: ["eps five", "zeta six"] },
  });
}

cases.push({
  clipboard: { html: "", text: "First\n\nSecond\n" },
  name: "plain text pasted onto a selection of cells fills them line by line",
  spec: table,
  stored: "| alpha one | beta two |\n| --- | --- |\n| First | Second |\n",
  target: { cells: ["gamma three", "delta four"] },
});

for (const [shape, spec, quote, clipboard, stored] of [
  [
    "a soft line break into a paragraph",
    "Intro end.\n",
    "Intro",
    { html: "", text: "First\nSecond" },
    "IntroFirst\\\nSecond end.\n",
  ],
  [
    "a soft line break into a list item",
    "- Intro end.\n",
    "Intro",
    { html: "", text: "First\nSecond" },
    "- IntroFirst\\\n  Second end.\n",
  ],
  [
    "a soft line break into a quote",
    "> Intro end.\n",
    "Intro",
    { html: "", text: "First\nSecond" },
    "> IntroFirst\\\n> Second end.\n",
  ],
  [
    "a soft line break into a callout",
    ':::callout{#k1 kind="note"}\nIntro end.\n:::\n',
    "Intro",
    { html: "", text: "First\nSecond" },
    ':::callout{#k1 kind="note" title=""}\nIntroFirst\\\nSecond end.\n:::\n',
  ],
  [
    "a soft line break into an ask's question",
    ':::ask{#q1 urgency="med" multiple="false"}\nWhich here?\n\n- X\n- Y\n:::\n',
    "Which here?",
    { html: "", text: "First\nSecond" },
    ':::ask{#q1 urgency="med" multiple="false"}\nWhich here?First\\\nSecond\n\n- X\n- Y\n:::\n',
  ],
  [
    "a markdown hard break into a paragraph",
    "Intro end.\n",
    "Intro",
    { html: "", text: "First\\\nSecond" },
    "IntroFirst\\\nSecond end.\n",
  ],
  [
    "an HTML <br> into a paragraph",
    "Intro end.\n",
    "Intro",
    { html: "<p>one<br>two</p>", text: "one\ntwo" },
    "Introone\\\ntwo end.\n",
  ],
] as const) {
  cases.push({
    clipboard,
    hardBreaks: 1,
    name: `${shape} is stored as the break the editor shows`,
    spec,
    stored,
    target: { caretAfter: quote },
  });
}

cases.push({
  hardBreaks: 0,
  name: "a soft line break in markdown written through the API is a space in the editor",
  spec: "Intro\nend.\n",
  stored: "Intro end.\n",
  target: { noPaste: true },
});

const tableRows = (header: readonly string[], body: readonly string[], indent = "") =>
  [header, header.map(() => "---"), body]
    .map((cells) => `${indent}| ${cells.join(" | ")} |\n`)
    .join("");
for (const [row, clipboard, header, body] of [
  ["first", emptyFirstRow, ["", ""], ["a", "b"]],
  ["last", emptyLastRow, ["a", "b"], ["", ""]],
] as const) {
  const rows = tableRows(header, body);
  for (const [context, spec, stored] of [
    ["a paragraph", "Intro end.\n", `Intro\n\n${rows}\n&#32;end.\n`],
    [
      "a callout",
      ':::callout{#k1 kind="note"}\nIntro end.\n:::\n',
      `:::callout{#k1 kind="note" title=""}\nIntro\n\n${rows}\n&#32;end.\n:::\n`,
    ],
    ["a heading", "# Intro end\n", `# Intro\n\n${rows}\n# &#32;end\n`],
    [
      "a nested list",
      "- top\n  - Intro end\n",
      `- top\n  - Intro\n${tableRows(header, body, "    ")}\n    &#32;end\n`,
    ],
  ] as const) {
    cases.push({
      clipboard,
      name: `a table whose ${row} row is empty, pasted into ${context}, keeps its cells`,
      spec,
      stored,
      target: { caretAfter: "Intro" },
    });
  }
}

cases.push({
  name: "a pipe after two backslashes ends a table cell in the editor",
  rows: [["one", "two"], ["a \\", "b"], ["a | b"]],
  spec: "| one | two |\n| --- | --- |\n| a \\\\| b |\n| a \\| b |\n",
  stored: "| one | two |\n| --- | --- |\n| a \\\\ | b |\n| a \\| b |  |\n",
  target: { noPaste: true },
});

export const pasteCases: readonly PasteCase[] = cases;
