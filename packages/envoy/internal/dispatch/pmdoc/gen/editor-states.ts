// editor-states.ts - the editor states compare-writers.ts writes after the fixtures: each a seed
// and one edit a person makes in the live editor (a caret and a key, a text input, or a
// transaction), under a name that says what the edit is.
//
// Markdown cannot hold some of the trees these edits leave, so no fixture holds them: a text's
// trailing line feed, a paragraph's or a heading's trailing hard break, the box of a task whose
// empty first paragraph a block other than a paragraph follows, and the spread an edit leaves on a
// list.
// Each group below makes one of the shapes whose writing compare-writers.ts lets the head change,
// a text of spaces or tabs alone and the marks on it among them, in the places that decide how it
// is written: a task, a quote, a list's first line, the line right after a table, a heading's
// level.
//
// compare-writers.ts reads each seed with the head's headless engine into a Y.Doc, opens the
// head's live editor over it, makes the edit with `makeEdit` and takes the editor's document JSON
// as the state.
import type { ProofEditorHandle } from "@legion/proof-editor";

type View = ProofEditorHandle["view"];
type ProseNode = View["state"]["doc"];

/**
 * prosemirror-state's `TextSelection`, as the editor that makes the edit loads it: the editor's
 * commands ask `instanceof TextSelection` of their own copy of the module, so a selection of
 * another copy reads as no caret.
 */
export type TextSelectionClass = {
  create(doc: ProseNode, anchor: number, head?: number): View["state"]["selection"];
};

/** The delimiter a strong or an emphasis mark's `marker` attribute names. */
type Marker = "*" | "_";

/** A mark a `set-inline` run carries: strong or emphasis with the marker it stores, or
 *  strikethrough, which stores none. */
type InlineMark =
  | { readonly type: "strong" | "emphasis"; readonly marker: Marker }
  | { readonly type: "strike_through"; readonly marker?: never };

/** One text of the paragraph a `set-inline` edit sets, with the marks and markers on it. */
export type InlineRun = { readonly text: string; readonly marks?: readonly InlineMark[] };

/** One edit, made in the live editor over a seed. A word is found where it first stands. */
export type Edit =
  /** Enter with the caret right before `word`, or right after it. */
  | { readonly kind: "enter"; readonly word: string; readonly after: boolean }
  /** `text` typed with the caret in the first paragraph of the list item `items` list levels up
   *  from `word`'s paragraph, then Shift+Enter where `lineBreak`. */
  | {
      readonly kind: "type-at-outer-item";
      readonly word: string;
      readonly items: number;
      readonly text: string;
      readonly lineBreak: boolean;
    }
  /** `text` typed right after `word`, with `mark` turned on where set. */
  | {
      readonly kind: "type-after";
      readonly word: string;
      readonly text: string;
      readonly mark?: "strong" | "emphasis" | "strike_through";
    }
  /** Select `word` and type `text` over it; with `mark` set, delete `word`, turn `mark` on at the
   *  caret and type `text` there, since ProseMirror keeps a stored mark only at a caret. */
  | {
      readonly kind: "replace";
      readonly word: string;
      readonly text: string;
      readonly mark?: "strong" | "emphasis" | "strike_through";
    }
  /** Shift+Enter `breaks` times right after `word`, or where it stood where `empty` deletes it
   *  first; `deleteAfter` characters after the caret deleted first. */
  | {
      readonly kind: "breaks-after";
      readonly word: string;
      readonly breaks: number;
      readonly deleteAfter: number;
      readonly empty: boolean;
    }
  /** Shift+Enter right after `word`, then `text` typed after the break, under `mark` where set. */
  | {
      readonly kind: "break-then-type";
      readonly word: string;
      readonly text: string;
      readonly mark?: "strong" | "emphasis" | "strike_through";
    }
  /** `breaks` hard break nodes put in by a transaction right after `word`, or where it stood where
   *  `empty` deletes it first, the first of them a soft line break (`isInline`) where `softFirst`
   *  and the last of them one where `softLast`; then, where `tighten`, every list and list item
   *  made tight, as the editor's Enter and Tab make them. */
  | {
      readonly kind: "insert-breaks";
      readonly word: string;
      readonly breaks: number;
      readonly empty: boolean;
      readonly softFirst?: boolean;
      readonly softLast?: boolean;
      readonly tighten?: boolean;
    }
  /** The first paragraph's whole inline content set by a transaction to `runs`, in order, each
   *  strong or emphasis mark with the marker it names, which no keystroke picks and an imported or
   *  a collaborator's document can hold. */
  | { readonly kind: "set-inline"; readonly runs: readonly InlineRun[] }
  /** Each of `words` deleted in turn, as Backspace over it deletes it, and then, where `tighten`,
   *  every list and list item made tight, as the editor's Enter and Tab make them. */
  | { readonly kind: "delete"; readonly words: readonly string[]; readonly tighten: boolean }
  /** Each of `edits` made in turn, where a state needs more than one edit of one kind. */
  | { readonly kind: "edits"; readonly edits: readonly Edit[] };

export interface EditorState {
  readonly name: string;
  readonly seed: string;
  readonly edit: Edit;
}

/** `markdown` inside a quote: each line behind `> `, and an empty line behind `>`. */
const quote = (markdown: string) =>
  markdown
    .split("\n")
    .map((line, index, lines) =>
      index === lines.length - 1 && line === "" ? "" : line === "" ? ">" : `> ${line}`
    )
    .join("\n");

const states: EditorState[] = [];
const add = (name: string, seed: string, edit: Edit) => states.push({ name, seed, edit });
const deleted = (words: readonly string[], tighten = false): Edit => ({
  kind: "delete",
  words,
  tighten,
});

// Enter before Bravo on a line of two to four list markers leaves the item it splits off with an
// empty first paragraph over a sublist whose first line holds list markers alone: a line that
// reads as a thematic break when three or more markers stand on it, under a list's other bullet,
// an ordered item and a task too, and in a quote.
for (const [name, seed] of [
  ["two markers", "- Alpha\n- - Bravo\n"],
  ["three markers", "- Alpha\n- - - Bravo\n"],
  ["four markers", "- Alpha\n- - - - Bravo\n"],
  [
    "three markers, the outer list after a bullet list (its writer's other bullet)",
    "- One\n\n* Alpha\n* - - Bravo\n",
  ],
  [
    "four markers, the outer list after a bullet list (its writer's other bullet)",
    "- One\n\n* Alpha\n* - - - Bravo\n",
  ],
  ["three bullet markers under an ordered item", "1. Alpha\n2. - - - Bravo\n"],
  ["three markers under a task", "- [ ] Alpha\n- - - Bravo\n"],
] as const) {
  const enter: Edit = { kind: "enter", word: "Bravo", after: false };
  add(`Enter before Bravo, ${name}`, seed, enter);
  add(`Enter before Bravo, ${name}, in a quote`, quote(seed), enter);
}

// Words and a line break typed in an empty first paragraph over a sublist, in a quote: a
// paragraph that ends in a hard break.
add(
  "Zed and a line break at the start of the outer item of `- - Bravo`, in a quote",
  "> - Alpha\n> - - Bravo\n",
  { kind: "type-at-outer-item", word: "Bravo", items: 2, text: "Zed", lineBreak: true }
);

// An item's or a sub-item's only words deleted: an empty first paragraph over a sublist of list
// markers alone, over an ordered sublist past 1, or on the line right after a table, where a
// marker alone would read as one more row of it; each also with every list made tight where the
// seed is spread, and in a quote.
for (const [name, seed] of [
  ["two markers right after an item's words", "- P\n  - - X\n"],
  ["three markers right after an item's words", "- P\n  - - - X\n"],
  [
    "two markers, the inner an ordered list past 1, right after an item's words",
    "- P\n\n  - 2. X\n",
  ],
  ["an empty sub-item over a sublist past 1 as the first item", "- 2. X\n"],
  [
    "an item over an ordered sublist past 1 that holds words, right after an item's words (BX made B)",
    "- P\n\n  - 2. BX\n",
  ],
  [
    "two markers right after a table in an item (`*` marker)",
    "- | a |\n  | - |\n  | b |\n\n  * - X\n",
  ],
  [
    "two markers right after a table in an item (ordered marker)",
    "- | a |\n  | - |\n  | b |\n\n  1. - X\n",
  ],
  [
    "an empty item right after a table in an item (`*` marker)",
    "- | a |\n  | - |\n  | b |\n\n  * X\n",
  ],
  [
    "an empty item right after a table in an item (ordered marker)",
    "- | a |\n  | - |\n  | b |\n\n  1. X\n",
  ],
  [
    "an empty paragraph and a code block right after a table in an item",
    "- | a |\n  | - |\n  | b |\n\n  * X\n    ```\n    c\n    ```\n",
  ],
  ["a paragraph right after a table in an item", "- | a |\n  | - |\n  | b |\n\n  X Y\n"],
] as const) {
  add(`X deleted (Backspace) from ${name}`, seed, deleted(["X"]));
  if (seed.includes("\n\n"))
    add(`X deleted (Backspace) from ${name}, every list made tight`, seed, deleted(["X"], true));
  add(`X deleted (Backspace) from ${name}, in a quote`, quote(seed), deleted(["X"]));
}

// A task whose words are deleted, before a block: an empty first paragraph in a task. Before a
// block other than a paragraph, no Markdown reads it back as a task, so each reads back as a plain
// item, every block inside it; before a paragraph, each writer writes the task's box before the
// empty link, so the task, checked or not, reads back with its box.
for (const [name, seed] of [
  ["a task before a code block, tight", "- [ ] X\n  ```\n  c\n  ```\n"],
  ["a task before a code block, spread", "- [ ] X\n\n  ```\n  c\n  ```\n"],
  ["a checked task before a code block", "- [x] X\n  ```\n  c\n  ```\n"],
  ["a task before a quote", "- [ ] X\n  > q\n"],
  ["a task before a table, spread", "- [ ] X\n\n  | a |\n  | - |\n  | b |\n"],
  ["a task after a task, before a code block", "- [ ] A\n- [ ] X\n  ```\n  c\n  ```\n"],
  ["a sub-task under words, before a quote", "- P\n  - [ ] X\n    > q\n"],
  ["a task in a quote, before a code block", "> - [ ] X\n>   ```\n>   c\n>   ```\n"],
  ["a task before a paragraph", "- [ ] X\n\n  y\n"],
  ["a checked task before a paragraph", "- [x] X\n\n  y\n"],
] as const)
  add(`X deleted (Backspace) from ${name}`, seed, deleted(["X"]));

// An item's empty first paragraph, or one of hard breaks alone, before a paragraph that holds
// words: a sub-item, the first item of a sublist under an emptied item or right after a table, a
// first paragraph of soft line breaks, and a leading run of three empty paragraphs or of two
// paragraphs of hard breaks alone before the words; each tight and spread. The names are those
// writers_keep_tree_test.go gives the same trees.
// Each opening - an empty first paragraph, one of hard breaks alone, or two empty paragraphs - in a
// plain item, an emptied task and an emptied checked task, under each marker, at the top level and
// in a quote, tight and spread: the whole product, each state named by those five coordinates
// (classProduct, below).
const openings: readonly (readonly [string, number, (tight: boolean) => Edit])[] = [
  ["", 1, (tight) => deleted(["X"], tight)],
  [
    "a first paragraph of one hard break alone, ",
    1,
    (tight) => ({ kind: "insert-breaks", word: "X", breaks: 1, empty: true, tighten: tight }),
  ],
  [
    "a first paragraph of two hard breaks alone, ",
    1,
    (tight) => ({ kind: "insert-breaks", word: "X", breaks: 2, empty: true, tighten: tight }),
  ],
  ["two empty paragraphs, ", 2, (tight) => deleted(["X", "Y"], tight)],
];
for (const [opening, paragraphs, edit] of openings) {
  for (const [marker, seed, indent] of [
    ["`-`", "- X\n\n  After\n", "  "],
    ["`*` right after a `-` list", "- A\n* X\n\n  After\n", "  "],
    ["`1.`", "1. X\n\n   After\n", "   "],
  ] as const) {
    for (const [kind, box] of [
      ["a plain item", ""],
      ["an emptied task", "[ ] "],
      ["an emptied checked task", "[x] "],
    ] as const) {
      let taskSeed = seed.replace("X", `${box}X`);
      if (paragraphs === 2) taskSeed = taskSeed.replace("After", `Y\n\n${indent}After`);
      for (const tight of [true, false]) {
        const name = `an empty first paragraph before After: ${opening}${kind} under ${marker}`;
        add(`${name}, top level, ${tight ? "tight" : "spread"}`, taskSeed, edit(tight));
        add(`${name}, in a quote, ${tight ? "tight" : "spread"}`, quote(taskSeed), edit(tight));
      }
    }
  }
}
for (const tight of [true, false]) {
  const spread = tight ? "tight" : "spread";
  for (const [where, seed, words] of [
    ["a sub-item under words", "- P\n  - X\n\n    After\n", ["X"]],
    ["the first item of a sublist under an emptied item", "- X\n  - Y\n\n    After\n", ["X", "Y"]],
    ["three empty paragraphs", "- X\n\n  Y\n\n  Z\n\n  After\n", ["X", "Y", "Z"]],
  ] as const)
    add(`an empty first paragraph before After: ${where}, ${spread}`, seed, deleted(words, tight));
  for (const [name, breaks, soft] of [
    ["one soft line break", 1, "first"],
    ["a hard break and a soft line break", 2, "last"],
  ] as const)
    add(
      `an empty first paragraph before After: a first paragraph of ${name} alone, ${spread}`,
      "- X\n\n  After\n",
      {
        kind: "insert-breaks",
        word: "X",
        breaks,
        empty: true,
        softFirst: soft === "first",
        softLast: soft === "last",
        tighten: tight,
      }
    );
  add(
    `an empty first paragraph before After: a paragraph of one hard break and one of two, ${spread}`,
    "- X\n\n  Y\n\n  After\n",
    {
      kind: "edits",
      edits: [
        { kind: "insert-breaks", word: "X", breaks: 1, empty: true },
        { kind: "insert-breaks", word: "Y", breaks: 2, empty: true, tighten: tight },
      ],
    }
  );
}
add(
  "an empty first paragraph before After: the first item of a sublist right after a table in an item, tight",
  "- P\n\n  | a |\n  | - |\n  | b |\n\n  - X\n\n    After\n",
  deleted(["X"], true)
);
for (const [what, seed] of [
  ["a sublist", "- X\n\n  After\n\n  - c\n"],
  ["a code block", "- X\n\n  After\n\n  ```\n  x\n  ```\n"],
] as const)
  add(
    `an empty first paragraph before After: an item holding ${what} after After, tight`,
    seed,
    deleted(["X"], true)
  );

// An item's empty first paragraph before an empty one, which is a paragraph too: a plain item, an
// emptied task and an emptied checked task, holding nothing after the two or a code block, a quote,
// a table or a list, each tight and spread. Each keeps its box and every block, unlike a task whose
// empty first paragraph such a block follows directly (above).
for (const tight of [true, false]) {
  for (const [kind, box] of [
    ["a plain item", ""],
    ["an emptied task", "[ ] "],
    ["an emptied checked task", "[x] "],
  ] as const)
    for (const [end, after] of [
      ["nothing", ""],
      ["a code block", "\n  ```\n  c\n  ```\n"],
      ["a quote", "\n  > q\n"],
      ["a table", "\n  | a |\n  | - |\n  | b |\n"],
      ["a list", "\n  - c\n"],
    ] as const)
      add(
        `an empty paragraph before an empty one: ${kind}, then ${end}, ${tight ? "tight" : "spread"}`,
        `- ${box}X\n\n  Y\n${after}`,
        deleted(["X", "Y"], tight)
      );
}

// The lines after an item's leading run of empty paragraphs, under the names
// writers_keep_tree_test.go gives them, tight: a block that cannot interrupt a paragraph right after
// the run or after a table after it, and a paragraph after a list that ends in such a run, directly
// or at the end of a list it ends in, which spreads the item holding that list.
for (const [name, seed, words] of [
  ["two empty paragraphs then a list starting at 2", "- X\n\n  Y\n\n  2. c\n", ["X", "Y"]],
  [
    "two empty paragraphs then a list whose first item is empty",
    "- X\n\n  Y\n\n  - Z\n  - c\n",
    ["X", "Y", "Z"],
  ],
  [
    "two empty paragraphs then a level-1 heading holding a hard break between two words",
    "- X\n\n  Y\n\n  One\\\n  two\n  ===\n",
    ["X", "Y"],
  ],
  [
    "two empty paragraphs, a table, then a list whose first item is empty",
    "- X\n\n  Y\n\n  | a |\n  | - |\n  | b |\n\n  - Z\n  - c\n",
    ["X", "Y", "Z"],
  ],
  [
    "words, then a sublist whose last item holds only two empty paragraphs, then a paragraph",
    "- W\n  - X\n\n    Y\n\n  After\n",
    ["X", "Y"],
  ],
  [
    "words, then a sublist ending in a sub-item whose last item holds only two empty paragraphs, then a paragraph",
    "- W\n  - P\n    - X\n\n      Y\n\n  After\n",
    ["X", "Y"],
  ],
] as const)
  add(`an empty run's join: ${name}, tight`, seed, deleted(words, true));

const indentAncestor = (markdown: string, width: number) =>
  markdown.replace(/^(?=.)/gm, " ".repeat(width));
for (const [tail, lines] of [
  ["code", "```text\nx\n```\n"],
  ["empty list", "- Z\n"],
  ["h1 with an internal hard break", "h\\\nend\n===\n"],
] as const) {
  for (const place of ["bullet", "quoted", "two ordered ancestors"] as const) {
    const box = place === "quoted" ? "[x] " : place === "bullet" ? "" : "[ ] ";
    const opening = place === "quoted" ? "X\n\n   Y\n\n   V" : "X\n\n   Y";
    let seed = `- outer\n\n${indentAncestor(`2. ${box}${opening}\n\n${indentAncestor(lines, 3)}`, 2)}\n  outside\n`;
    if (place === "quoted") seed = quote(seed);
    else if (place === "two ordered ancestors")
      seed = `1. top\n\n${indentAncestor(seed.replace("- outer", "2. outer").replace(/^ {2}(?=.)/gm, "   "), 3)}\n   end\n`;
    const words = tail === "empty list" ? ["X", "Y", "Z"] : ["X", "Y"];
    add(
      `ancestor spread: ${tail}, ${place}`,
      seed,
      place === "quoted"
        ? {
            kind: "edits",
            edits: [
              deleted(words.filter((word) => word !== "X")),
              { kind: "insert-breaks", word: "X", breaks: 1, empty: true },
              { kind: "insert-breaks", word: "V", breaks: 2, empty: true, tighten: true },
            ],
          }
        : deleted(words, true)
    );
    add(
      `ancestor spread control: ${tail}, ${place}`,
      seed,
      deleted(tail === "empty list" ? ["Z"] : [], true)
    );
  }
}
for (const inQuote of [false, true]) {
  const seed = "- W\n  - X\n\n    Y\n\n  After\n";
  add(
    `ancestor spread: an empty outer item ${inQuote ? "in a quote" : "at top level"}`,
    inQuote ? quote(seed) : seed,
    deleted(["W", "X", "Y"], true)
  );
  const control = "- outer\n\n  2. X\n\n  outside\n";
  add(
    `ancestor spread control: an ordered empty item ${inQuote ? "in a quote" : "at top level"}`,
    inQuote ? quote(control) : control,
    deleted(["X"], true)
  );
}
for (const start of [1, 2])
  add(
    `ancestor spread: a nonempty second paragraph, sublist starts at ${start}`,
    `- outer\n\n  ${start}. X\n\n     After\n\n     \`\`\`text\n     x\n     \`\`\`\n\n  outside\n`,
    deleted(["X"], true)
  );

// The seeds of cmd/dispatch's two-build witness, under the names writers_keep_tree_test.go gives
// them: the class in and out of a quote, and around it a list item with words then a paragraph,
// and a sublist right after words and right after a table, its only item holding words or an
// emptied task's empty paragraph.
for (const [name, seed, words, tight] of [
  ["words-then-a-paragraph", "- Words\n\n  After\n", [], false],
  ["class-tight", "- X\n\n  After\n", ["X"], true],
  ["class-spread", "- X\n\n  After\n", ["X"], false],
  ["class-in-a-quote-tight", "> - X\n>\n>   After\n", ["X"], true],
  ["class-in-a-quote-spread", "> - X\n>\n>   After\n", ["X"], false],
  ["two-empty-paragraphs", "- X\n\n  Y\n\n  After\n", ["X", "Y"], true],
  ["task-words-deleted", "- [ ] X\n\n  After\n", ["X"], true],
  ["seam-after-words", "- Words\n  - X\n", [], true],
  ["seam-after-words-emptied-task", "- Words\n  - [ ] X\n", ["X"], true],
  ["seam-after-a-table", "- Words\n\n  | a |\n  | - |\n  | b |\n\n  - X\n", [], true],
  [
    "seam-after-a-table-emptied-task",
    "- Words\n\n  | a |\n  | - |\n  | b |\n\n  - [ ] X\n",
    ["X"],
    true,
  ],
] as const)
  add(`two-build witness seed: ${name}`, seed, deleted(words, tight));
add("two-build witness seed: hard-break-first", "- X\n\n  After\n", {
  kind: "insert-breaks",
  word: "X",
  breaks: 1,
  empty: true,
  tighten: true,
});

// Selecting a task's words and typing a space or a tab keeps its box and every block under it.
const spaceTasks = [
  ["a task alone", "- [ ] foo\n"],
  ["a task before a code block", "- [ ] foo\n  ```\n  c\n  ```\n"],
  ["a task before a sublist", "- [ ] foo\n  - k\n"],
] as const;
for (const [name, seed] of spaceTasks)
  add(`foo replaced by a space: ${name}`, seed, { kind: "replace", word: "foo", text: " " });
for (const [name, seed] of spaceTasks.slice(0, 2))
  add(`foo replaced by a tab: ${name}`, seed, { kind: "replace", word: "foo", text: "\t" });

// An item whose empty first paragraph a table or a code block follows, and then a list, as read
// (spread) and made tight, at the top level and in a quote.
for (const [name, seed] of [
  [
    "an item whose empty first paragraph is followed by a table and then a list",
    "- | a |\n  | - |\n  | b |\n\n  - c\n",
  ],
  [
    "an item whose empty first paragraph is followed by a fenced code block and then a list",
    "- ```\n  x\n  ```\n\n  - c\n",
  ],
] as const) {
  add(`${name}, spread`, seed, deleted([]));
  add(`${name}, tight`, seed, deleted([], true));
  add(`${name}, spread, in a quote`, quote(seed), deleted([]));
  add(`${name}, tight, in a quote`, quote(seed), deleted([], true));
}

// A paragraph after a quote or a sublist that ends in words, in a tight item, where it would read
// as a lazy line of those words: in a sub-item whose first paragraph is empty, under each pairing
// of bullet and ordered lists, and in an item that holds words; at the top level and in a quote.
for (const [name, seed] of [
  [
    "a quote and then y in a tight sub-item whose first paragraph is empty, bullet sublist under a bullet list",
    "- P\n  - > q\n\n    y\n  - b\n- Q\n",
  ],
  [
    "a quote and then y in a tight sub-item whose first paragraph is empty, ordered sublist under a bullet list",
    "- P\n  1. > q\n\n     y\n  2. b\n- Q\n",
  ],
  [
    "a quote and then y in a tight sub-item whose first paragraph is empty, bullet sublist under an ordered list",
    "1. P\n   - > q\n\n     y\n   - b\n2. Q\n",
  ],
  [
    "a quote and then y in a tight sub-item whose first paragraph is empty, ordered sublist under an ordered list",
    "1. P\n   1. > q\n\n      y\n   2. b\n2. Q\n",
  ],
  ["a quote and then y in a tight item whose first paragraph holds words", "- x\n  > q\n\n  y\n"],
  [
    "a sublist whose last item holds a, then y, in a tight item that holds x",
    "- x\n  - a\n\n  y\n",
  ],
] as const) {
  add(name, seed, deleted([], true));
  add(`${name}, in a quote`, quote(seed), deleted([], true));
}

// A sublist that ends in an empty item, then another block of the spread item that holds it: the
// sublist's only words deleted, and then the item's own where the name says so, which leaves the
// item spread; a paragraph or a code block after the sublist, under an item's words too, at the
// top level and in a quote.
for (const [name, seed, words] of [
  [
    "then y, in a spread item whose first paragraph is empty (k, then P, deleted)",
    "- P\n\n  - k\n\n  y\n",
    ["k", "P"],
  ],
  [
    "then a code block, in a spread item whose first paragraph is empty (k, then P, deleted)",
    "- P\n\n  - k\n\n  ```\n  c\n  ```\n",
    ["k", "P"],
  ],
  [
    "then y, in a spread sub-item whose first paragraph is empty, under P (k, then Q, deleted)",
    "- P\n\n  - Q\n\n    - k\n\n    y\n",
    ["k", "Q"],
  ],
  ["then y, in a spread item that holds w (k deleted)", "- w\n\n  - k\n\n  y\n", ["k"]],
] as const) {
  add(`a sublist ending in an empty item, ${name}`, seed, deleted(words));
  add(`a sublist ending in an empty item, ${name}, in a quote`, quote(seed), deleted(words));
}

// An empty heading, or one whose final run of hard breaks is written as nothing, opens on the
// line right after a table or quote: no blank line spreads the tight item.
for (const [container, block] of [
  ["table", "  | a |\n  | :- |\n  | b |"],
  ["quote", "  > q"],
] as const) {
  const seed = `- P\n${block}\n  # Zed\n`;
  add(`a ${container} then an empty heading in a tight item`, seed, deleted(["Zed"], true));
  add(`a ${container} then a heading ending in two hard breaks in a tight item`, seed, {
    kind: "insert-breaks",
    word: "Zed",
    breaks: 2,
    empty: false,
  });
}

// Shift+Enter at a paragraph's end, once or more, in a top-level paragraph, a list item and a
// quote, and in an empty paragraph: a paragraph that ends in hard breaks, or holds only them. The
// last one breaks a paragraph in its middle, which keeps its break.
const breaks = (word: string, count: number, deleteAfter = 0, empty = false): Edit => ({
  kind: "breaks-after",
  word,
  breaks: count,
  deleteAfter,
  empty,
});
add("Shift+Enter at the end of Zed: a top-level paragraph", "Zed\n", breaks("Zed", 1));
add("Shift+Enter twice at the end of Zed: a top-level paragraph", "Zed\n", breaks("Zed", 2));
add("Shift+Enter three times at the end of Zed: a top-level paragraph", "Zed\n", breaks("Zed", 3));
add("Shift+Enter at the end of Zed: a list item's paragraph", "- Alpha\n- Zed\n", breaks("Zed", 1));
add("Shift+Enter at the end of Zed: a quote's paragraph", "> Zed\n", breaks("Zed", 1));
add(
  "Shift+Enter in an empty paragraph between two paragraphs (X deleted first)",
  "A\n\nX\n\nB\n",
  breaks("X", 1, 0, true)
);
add(
  "Shift+Enter twice in an empty paragraph between two paragraphs (X deleted first)",
  "A\n\nX\n\nB\n",
  breaks("X", 2, 0, true)
);
add(
  "Shift+Enter between Zed and More in one paragraph (the space deleted first; the control)",
  "Zed More\n",
  breaks("Zed", 1, 1)
);

// Shift+Enter at the end of Zed and then a space or a tab typed, the space plain or bold: a hard
// break followed only by U+0020 spaces or U+0009 tabs, in a top-level paragraph, a list item and a
// quote.
for (const [container, seed] of [
  ["a top-level paragraph", "Zed\n"],
  ["a list item's paragraph", "- Zed\n"],
  ["a quote's paragraph", "> Zed\n"],
] as const) {
  add(`Zed, Shift+Enter and a space: ${container}`, seed, {
    kind: "break-then-type",
    word: "Zed",
    text: " ",
  });
  add(`Zed, Shift+Enter and a tab: ${container}`, seed, {
    kind: "break-then-type",
    word: "Zed",
    text: "\t",
  });
  add(`Zed, Shift+Enter and a bold space: ${container}`, seed, {
    kind: "break-then-type",
    word: "Zed",
    text: " ",
    mark: "strong",
  });
}
add("a bold space alone", "X\n", { kind: "replace", word: "X", text: " ", mark: "strong" });
add("a bold space between Zed and More", "ZedMore\n", {
  kind: "type-after",
  word: "Zed",
  text: " ",
  mark: "strong",
});
add("a bold tab between Zed and More", "ZedMore\n", {
  kind: "type-after",
  word: "Zed",
  text: "\t",
  mark: "strong",
});
add("a bold space and tab between Zed and More", "ZedMore\n", {
  kind: "type-after",
  word: "Zed",
  text: " \t",
  mark: "strong",
});
add("an italic space after Zed", "Zed\n", {
  kind: "type-after",
  word: "Zed",
  text: " ",
  mark: "emphasis",
});
add("a strikethrough space between Zed and More", "ZedMore\n", {
  kind: "type-after",
  word: "Zed",
  text: " ",
  mark: "strike_through",
});

// Marks of spaces next to another attention run, an astral neighbour, and spaces inside marks
// holding words. The mixed bold run starts with an encoded space so its seed keeps that mark.
for (const [name, seed, mark] of [
  ["italic Zed then a bold space", "*Zed*X\n", "strong"],
  ["bold Zed then an italic space and More", "**Zed**XMore\n", "emphasis"],
  ["a bold space before italic More", "X*More*\n", "strong"],
  ["a bold space between italic words", "*Zed*X*More*\n", "strong"],
  ["an italic space before bold More", "X**More**\n", "emphasis"],
  ["an italic space before bold x", "X**x**\n", "emphasis"],
  ["an italic space after bold Zed", "**Zed**X\n", "emphasis"],
] as const)
  add(name, seed, { kind: "replace", word: "X", text: " ", mark });
for (const [name, character] of [
  ["an emoji", "😀"],
  ["an astral letter", "𝐀"],
] as const)
  for (const mark of ["strong", "emphasis", "strike_through"] as const)
    for (const before of [true, false])
      add(
        `${name} ${before ? "before" : "after"} a ${mark} space`,
        before ? `${character}XMore\n` : `ZedX${character}\n`,
        { kind: "replace", word: "X", text: " ", mark }
      );
add("both spaces when an outer bold mark also holds words", "Ze&#100;**&#32;*Y*More**\n", {
  kind: "replace",
  word: "Y",
  text: " ",
});
add(
  "a space between bold words inside italic words",
  "*Use **Ctrl** **C** to copy*\n",
  deleted([])
);

// A space or a tab under one attention mark beside words or whitespace under a mark of either
// kind, each mark holding the marker named, `*` or `_`: the seed's paragraph set by a
// transaction, since no keystroke picks a mark's marker. Each run keeps its text and the kind of
// each mark on it, whatever marker a writer writes.
const bold = (text: string, marker: Marker): InlineRun => ({
  text,
  marks: [{ type: "strong", marker }],
});
const italic = (text: string, marker: Marker): InlineRun => ({
  text,
  marks: [{ type: "emphasis", marker }],
});
const boldItalic = (text: string, marker: Marker): InlineRun => ({
  text,
  marks: [
    { type: "strong", marker },
    { type: "emphasis", marker },
  ],
});
const struck = (text: string): InlineRun => ({ text, marks: [{ type: "strike_through" }] });
for (const [name, runs] of [
  ["italic Zed (`_`) then a bold space (`*`)", [italic("Zed", "_"), bold(" ", "*")]],
  [
    "bold Zed (`_`) then an italic space (`*`) and More",
    [bold("Zed", "_"), italic(" ", "*"), { text: "More" }],
  ],
  ["a bold space (`*`) before italic More (`_`)", [bold(" ", "*"), italic("More", "_")]],
  ["an italic space (`*`) before bold More (`_`)", [italic(" ", "*"), bold("More", "_")]],
  [
    "a bold space (`*`) between italic Zed (`*`) and italic More (`_`)",
    [italic("Zed", "*"), bold(" ", "*"), italic("More", "_")],
  ],
  [
    "a bold space (`*`) between italic Zed (`_`) and italic More (`*`)",
    [italic("Zed", "_"), bold(" ", "*"), italic("More", "*")],
  ],
  [
    "an italic space (`*`) between bold Zed (`*`) and bold More (`_`)",
    [bold("Zed", "*"), italic(" ", "*"), bold("More", "_")],
  ],
  [
    "a bold space (`*`) and a bold tab (`_`) between italic Zed (`*`) and italic More (`*`)",
    [italic("Zed", "*"), bold(" ", "*"), bold("\t", "_"), italic("More", "*")],
  ],
  [
    "a bold space (`*`) after italic Zed (`*`) and italic Mid (`_`), before italic More (`*`)",
    [italic("Zed", "*"), italic("Mid", "_"), bold(" ", "*"), italic("More", "*")],
  ],
  [
    "Ze, italic d (`_`), a bold space (`*`) and More",
    [{ text: "Ze" }, italic("d", "_"), bold(" ", "*"), { text: "More" }],
  ],
  [
    "snake, bold case (`_`), an italic space (`*`) and x",
    [{ text: "snake" }, bold("case", "_"), italic(" ", "*"), { text: "x" }],
  ],
] as const)
  add(name, "X\n", { kind: "set-inline", runs });

/** The containers a `set-inline` row's paragraph stands in, each with its seed. */
const inlineContainers = [
  ["a paragraph", "X\n"],
  ["a quote", "> X\n"],
  ["a list item", "- X\n"],
] as const;
type InlineContainer = (typeof inlineContainers)[number][0];

// A word mark beside a space-only mark must open and close in both readers, even when an emoji,
// flag or ZWJ sequence stands beside its delimiter. The last row keeps Milkdown's placement of
// the space outside the italic words when it joins the two italics.
for (const [name, runs] of [
  ...[
    ["an emoji", "😀"],
    ["a flag", "🇺🇸"],
    ["a ZWJ sequence", "👩‍💻"],
  ].map(
    ([name, character]) =>
      [
        `A, italic ${character}Mid (${name}), a bold space and x`,
        [{ text: "A" }, italic(`${character}Mid`, "*"), bold(" ", "*"), { text: "x" }],
      ] as const
  ),
  [
    "A, an italic space, a bold emoji and x",
    [{ text: "A" }, italic(" ", "*"), bold("😀", "*"), { text: "x" }],
  ],
  [
    "A, an italic space, a bold-italic emoji and x",
    [{ text: "A" }, italic(" ", "*"), boldItalic("😀", "*"), { text: "x" }],
  ],
] as const)
  for (const [container, seed] of inlineContainers)
    add(`emoji edge: ${name}, in ${container}`, seed, { kind: "set-inline", runs });

// Bold and italic runs whose stored markers differ from those of the runs beside them, around a
// run of spaces or tabs alone under bold, italic or both, beside letters, punctuation, emoji, flags
// and a struck-through letter: each mark keeps the marker the transaction gives it, and every
// writing must keep each mark, space and word in both readers. The first input stands in each
// container, every other in one; the names are those writers_keep_tree_test.go gives the same
// trees.
const mixedMarkerInputs: readonly (readonly [
  name: string,
  container: InlineContainer | undefined,
  runs: readonly InlineRun[],
])[] = [
  [
    "bold Zed marked _, a bold-italic space marked *, bold More marked *",
    undefined,
    [bold("Zed", "_"), boldItalic(" ", "*"), bold("More", "*")],
  ],
  [
    "mixed-marker sweep 1: an italic double space, bold-italic x and an italic flag",
    "a list item",
    [italic("  ", "*"), boldItalic("x", "_"), italic("🇺🇸", "*")],
  ],
  [
    "mixed-marker sweep 2: bold-italic punctuation, a bold flag, a bold-italic tab and a bold emoji",
    "a list item",
    [boldItalic("!", "_"), bold("🇺🇸", "_"), boldItalic("\t", "*"), bold("😀", "*")],
  ],
  [
    "mixed-marker sweep 3: bold d, a bold-italic double space and bold words",
    "a list item",
    [bold("d", "_"), boldItalic("  ", "*"), bold("a b", "*")],
  ],
  [
    "mixed-marker sweep 4: italic x, a bold emoji, a bold-italic double space and bold punctuation",
    "a list item",
    [italic("x", "*"), bold("😀", "_"), boldItalic("  ", "*"), bold("!", "*")],
  ],
  [
    "mixed-marker sweep 5: a bold emoji, a bold-italic space and a bold emoji",
    "a list item",
    [bold("😀", "_"), boldItalic(" ", "*"), bold("😀", "*")],
  ],
  [
    "mixed-marker sweep 6: bold Zed and a flag, a bold-italic space and a bold flag",
    "a quote",
    [bold("Zed🇺🇸", "*"), boldItalic(" ", "_"), bold("🇺🇸", "_")],
  ],
  [
    "mixed-marker sweep 7: bold words, a bold-italic double space, a bold flag and strikethrough x",
    "a quote",
    [bold("a b", "_"), boldItalic("  ", "*"), bold("🇺🇸", "*"), struck("x")],
  ],
  [
    "mixed-marker sweep 8: bold words, a bold-italic tab and bold punctuation",
    "a quote",
    [bold("a b", "_"), boldItalic("\t", "*"), bold("!", "*")],
  ],
  [
    "mixed-marker sweep 9: bold-italic d, italic x, a bold-italic tab and italic punctuation",
    "a quote",
    [boldItalic("d", "*"), italic("x", "*"), boldItalic("\t", "_"), italic("!", "_")],
  ],
  [
    "mixed-marker sweep 10: a bold emoji, a bold-italic space and bold punctuation",
    "a quote",
    [bold("😀", "_"), boldItalic(" ", "*"), bold("!", "*")],
  ],
  [
    "mixed-marker sweep 11: an italic double space, bold-italic words with different markers and italic words",
    "a paragraph",
    [italic("  ", "*"), boldItalic("Zed", "_"), boldItalic("Zed", "*"), italic("Zed", "*")],
  ],
  [
    "mixed-marker sweep 12: an italic double space, bold-italic x, italic d and bold x",
    "a paragraph",
    [italic("  ", "*"), boldItalic("x", "_"), italic("d", "*"), bold("x", "_")],
  ],
  [
    "mixed-marker sweep 13: an italic double space, bold-italic Zed and an italic emoji",
    "a paragraph",
    [italic("  ", "_"), boldItalic("Zed", "*"), italic("😀", "_")],
  ],
  [
    "mixed-marker sweep 14: an italic space, bold-italic d and italic punctuation",
    "a paragraph",
    [italic(" ", "*"), boldItalic("d", "_"), italic("!", "*")],
  ],
  [
    "mixed-marker sweep 15: bold words, a bold-italic space and bold x",
    "a paragraph",
    [bold("a b", "_"), boldItalic(" ", "*"), bold("x", "*")],
  ],
  [
    "mixed-marker sweep 16: italic d, bold Zed, a bold-italic double space and a bold flag",
    "a paragraph",
    [italic("d", "*"), bold("Zed", "_"), boldItalic("  ", "*"), bold("🇺🇸", "*")],
  ],
  [
    "mixed-marker sweep 17: bold-italic x, bold punctuation, a bold-italic double space and bold punctuation",
    "a paragraph",
    [boldItalic("x", "*"), bold("!", "_"), boldItalic("  ", "*"), bold("!", "*")],
  ],
];
for (const [name, only, runs] of mixedMarkerInputs)
  for (const [container, seed] of inlineContainers)
    if (only === undefined || only === container)
      add(`${name}, in ${container}`, seed, { kind: "set-inline", runs });

// A paragraph's final run of hard breaks, put in as nodes: one to three breaks after Zed, or in a
// paragraph of breaks alone, at the top level and in each container; and alone in an item's first
// paragraph over another block of the item, which must stay in the item once that paragraph is
// written as nothing.
const hardBreaks = (count: number) => `${count} hard break${count > 1 ? "s" : ""}`;
for (const [container, seed] of [
  ["a top-level paragraph", "Zed\n"],
  ["a quote's paragraph", "> Zed\n"],
  ["a paragraph in a quote in a quote", "> > Zed\n"],
  ["a list item's paragraph", "- Zed\n"],
  ["a list item's paragraph in a quote", "> - Zed\n"],
  ["a quote's paragraph in a list item", "- P\n  > Zed\n"],
  ["a table cell", "| Zed |\n| - |\n| c |\n"],
] as const)
  for (const breaks of [1, 2, 3])
    for (const empty of [false, true])
      add(
        `${hardBreaks(breaks)} as nodes ${empty ? "in a paragraph of breaks alone" : "after Zed"}: ${container}`,
        seed,
        { kind: "insert-breaks", word: "Zed", breaks, empty }
      );
for (const [what, seed] of [
  ["a sublist", "- X\n  - Kid\n"],
  ["a quote", "- X\n  > Kid\n"],
  ["a sublist, in an ordered item", "1. X\n   - Kid\n"],
  ["a sublist, in a sub-item", "- P\n  - X\n    - Kid\n"],
  ["a sublist, in a task", "- [ ] X\n  - Kid\n"],
] as const)
  for (const breaks of [1, 2, 3])
    add(`${hardBreaks(breaks)} as nodes alone in an item's first paragraph, over ${what}`, seed, {
      kind: "insert-breaks",
      word: "X",
      breaks,
      empty: true,
    });

// A sub-item on the line right after a table in a tight item, over a sublist that opens with an
// empty item, whose first paragraph holds only a soft line break, hard breaks that end in one, or
// a soft line break and then a hard break: a paragraph both writers write as nothing, so the
// sub-item must write its sublist on its marker's line, and the sublist must stay in it; at the
// top level and in a quote.
const softBreakSeed = "- P\n  | a |\n  | - |\n  | b |\n\n  - Z\n\n    -\n    - Kid\n";
for (const [what, breaks, softFirst] of [
  ["only a soft line break", 1, false],
  ["two hard breaks and a soft line break", 3, false],
  ["a soft line break and a hard break", 2, true],
] as const) {
  const edit: Edit = {
    kind: "insert-breaks",
    word: "Z",
    breaks,
    empty: true,
    softFirst,
    softLast: !softFirst,
    tighten: true,
  };
  const name = `a sub-item right after a table whose first paragraph holds ${what}, over a sublist, every list tight`;
  add(name, softBreakSeed, edit);
  add(`${name}, in a quote`, quote(softBreakSeed), edit);
}

// A heading that ends in a run of hard breaks: Shift+Enter at the end of Zed, and one or two breaks
// put in as nodes, after Zed or in a heading of breaks alone, at levels 1 and 2, which a heading
// holding a break is written setext at, and at level 3, written ATX.
for (const level of [1, 2, 3]) {
  const seed = `${"#".repeat(level)} Zed\n`;
  add(`Shift+Enter at the end of Zed: a level-${level} heading`, seed, breaks("Zed", 1));
  for (const count of [1, 2])
    for (const empty of [false, true])
      add(
        `${hardBreaks(count)} as nodes ${empty ? "in a heading of breaks alone" : "after Zed"}: a level-${level} heading`,
        seed,
        { kind: "insert-breaks", word: "Zed", breaks: count, empty }
      );
}

// A line feed typed at a paragraph's end, as one text input: a text that ends in a line feed, in
// a quote, before another block of the quote and before what follows the quote, and outside one.
for (const [name, seed] of [
  ["a quote's paragraph before another paragraph of the quote", "> Zed\n>\n> More\n"],
  ["a quote's last paragraph before a paragraph outside it", "> Zed\n\nOutside\n"],
  [
    "a quoted list's last item before a paragraph outside the quote",
    "> - Alpha\n> - Zed\n\nOutside\n",
  ],
  ["a quoted list's item before the next item", "> - Zed\n> - Bravo\n"],
  ["a top-level list's item before the next item", "- Zed\n- Bravo\n"],
] as const)
  add(`a line feed typed at the end of Zed: ${name}`, seed, {
    kind: "type-after",
    word: "Zed",
    text: "\n",
  });

// `Zed\n` typed as one text input in an empty first paragraph over a sublist: that paragraph's
// text ends in a line feed, in a quote and outside one.
for (const [where, seed, items] of [
  ["in a quote", "> - Alpha\n> - - Bravo\n> - Charlie\n", 2],
  ["top level", "- Alpha\n- - Bravo\n- Charlie\n", 2],
  ["three markers, in a quote", "> - Alpha\n> - - - Bravo\n", 3],
] as const)
  add(
    `"Zed\\n" typed as one text at the start of the outer item of the Bravo line, ${where}`,
    seed,
    { kind: "type-at-outer-item", word: "Bravo", items, text: "Zed\n", lineBreak: false }
  );

// Words and a line break typed in an empty first paragraph over a sublist, at the top level.
add(
  "Zed and a line break at the start of the outer item of `- - Bravo`, top level",
  "- Alpha\n- - Bravo\n",
  { kind: "type-at-outer-item", word: "Bravo", items: 2, text: "Zed", lineBreak: true }
);

// Enter at the end of an item's words over a sublist that cannot interrupt a paragraph: the new
// item opens with an empty paragraph over it, in a spread list, under a list's other bullet too,
// and in a quote.
for (const [name, seed] of [
  ["an empty sub-item", "- Zed\n\n  -\n"],
  ["`2. Kid`", "- Zed\n\n  2. Kid\n"],
  [
    "an empty sub-item, the list after a bullet list (its writer's other bullet)",
    "- One\n\n* Zed\n\n  -\n",
  ],
] as const) {
  const enterAfter: Edit = { kind: "enter", word: "Zed", after: true };
  add(`Enter at the end of Zed over ${name}`, seed, enterAfter);
  add(`Enter at the end of Zed over ${name}, in a quote`, quote(seed), enterAfter);
}

// The grid of a block after another block inside a list item: a table, a quote, a sublist and a
// code block, each followed by each block kind, in a tight and a spread item, whose first
// paragraph holds words or is emptied, under a bullet and an ordered marker, at the top level and
// in a quote. Each word in the third column is deleted, after the outer item's `X`, so that an
// item it stands in opens with an empty paragraph.
const before: [string, string][] = [
  ["a table", "| a |\n| - |\n| b |"],
  ["a quote", "> q"],
  ["a sublist ending in words", "- a"],
  ["a code block", "```\nc\n```"],
];
const after: [string, string, string[]][] = [
  ["a paragraph", "y", []],
  ["a table", "| t |\n| - |\n| u |", []],
  ["an empty item, `-`", "- Z", ["Z"]],
  ["an empty item, `*`", "* Z", ["Z"]],
  ["an empty item, ordered", "1. Z", ["Z"]],
  ["an item with words, `+`", "+ w", []],
  ["an item with words, ordered", "1. w", []],
  ["an item with words, ordered past 1", "2. w", []],
  ["a quote", "> r", []],
  ["a code block", "```\nd\n```", []],
  ["a heading", "# h", []],
  ["a rule", "***", []],
  ["an item opening with an empty paragraph over a list, `-`", "- - Z", ["Z"]],
  ["an item opening with an empty paragraph over a list, `*`", "* * Z", ["Z"]],
  ["an item opening with an empty paragraph over a list, ordered", "1. 1. Z", ["Z"]],
  ["an item opening with an empty paragraph over a code block", "- Z\n  ```\n  d\n  ```", ["Z"]],
  ["an item opening with an empty paragraph over a quote", "- Z\n  > r", ["Z"]],
];
/** Each line of `block` but an empty one behind `width` spaces. */
const pad = (block: string, width: number) =>
  block
    .split("\n")
    .map((line) => (line === "" ? "" : `${" ".repeat(width)}${line}`))
    .join("\n");
for (const [beforeName, first] of before)
  for (const [afterName, second, words] of after)
    for (const outer of ["- ", "1. "])
      for (const opening of ["P", "X"])
        for (const tighten of [true, false])
          for (const quoted of [false, true]) {
            const seed = `${outer}${opening}\n${pad(first, outer.length)}\n\n${pad(second, outer.length)}\n`;
            const item = `${outer === "- " ? "bullet" : "ordered"} item ${opening === "P" ? "with words" : "with an empty first paragraph"}`;
            add(
              `grid: ${beforeName} then ${afterName}, ${item}, ${tighten ? "tight" : "spread"}${quoted ? ", in a quote" : ""}`,
              quoted ? quote(seed) : seed,
              deleted([...(opening === "X" ? ["X"] : []), ...words], tighten)
            );
          }

for (const marker of ["-", "*", "1."]) {
  for (const inQuote of [false, true]) {
    const indent = " ".repeat(marker.length + 1);
    for (const [family, item, words] of [
      ["a definition after the item's words", `P\n\n${indent}[^note]: a\n\n${indent}tail\n`, []],
      [
        "a definition after an empty first paragraph",
        `X\n\n${indent}[^note]: a\n\n${indent}tail\n`,
        ["X"],
      ],
      [
        "a sublist ending in a definition, words in both items",
        `P\n\n${indent}- Q\n\n${indent}  [^note]: a\n\n${indent}tail\n`,
        [],
      ],
      [
        "a sublist ending in a definition, words in the item alone",
        `P\n\n${indent}- Y\n\n${indent}  [^note]: a\n\n${indent}tail\n`,
        ["Y"],
      ],
      [
        "a sublist ending in a definition, words in the sub-item alone",
        `X\n\n${indent}- Q\n\n${indent}  [^note]: a\n\n${indent}tail\n`,
        ["X"],
      ],
      [
        "a sublist ending in a definition, no words",
        `X\n\n${indent}- Y\n\n${indent}  [^note]: a\n\n${indent}tail\n`,
        ["X", "Y"],
      ],
      [
        "a quote ending in a definition after the item's words",
        `P\n\n${indent}> [^note]: a\n\n${indent}tail\n`,
        [],
      ],
      [
        "a quote ending in a definition after an empty first paragraph",
        `X\n\n${indent}> [^note]: a\n\n${indent}tail\n`,
        ["X"],
      ],
      [
        "a sublist ending in a quote ending in a definition, words in both items",
        `P\n\n${indent}- Q\n\n${indent}  > [^note]: a\n\n${indent}tail\n`,
        [],
      ],
      [
        "a sublist ending in a quote ending in a definition, words in the item alone",
        `P\n\n${indent}- Y\n\n${indent}  > [^note]: a\n\n${indent}tail\n`,
        ["Y"],
      ],
      [
        "a sublist ending in a quote ending in a definition, words in the sub-item alone",
        `X\n\n${indent}- Q\n\n${indent}  > [^note]: a\n\n${indent}tail\n`,
        ["X"],
      ],
      [
        "a sublist ending in a quote ending in a definition, no words",
        `X\n\n${indent}- Y\n\n${indent}  > [^note]: a\n\n${indent}tail\n`,
        ["X", "Y"],
      ],
      [
        "control: a quote ending in a definition ending in fenced code",
        `P\n\n${indent}> [^note]: a\n${indent}>\n${indent}>     \`\`\`\n${indent}>     x\n${indent}>     \`\`\`\n\n${indent}tail\n`,
        [],
      ],
      [
        "control: a definition ending in fenced code",
        `P\n\n${indent}[^note]: a\n\n${indent}    \`\`\`\n${indent}    x\n${indent}    \`\`\`\n\n${indent}tail\n`,
        [],
      ],
      [
        "control: a definition ending in a list whose item ends in fenced code",
        `P\n\n${indent}[^note]: a\n\n${indent}    - b\n\n${indent}      \`\`\`\n${indent}      x\n${indent}      \`\`\`\n\n${indent}tail\n`,
        [],
      ],
      ["control: a quote after a definition", `P\n\n${indent}[^note]: a\n\n${indent}> q\n`, []],
      [
        "control: fenced code after a definition",
        `P\n\n${indent}[^note]: a\n\n${indent}\`\`\`\n${indent}x\n${indent}\`\`\`\n`,
        [],
      ],
      [
        "control: a definition after a definition",
        `P\n\n${indent}[^note]: a\n\n${indent}[^other]: b\n`,
        [],
      ],
    ] as const) {
      const seed = `${marker === "*" ? "- A\n\n" : ""}${marker} ${item}`;
      add(
        `${family}, under ${marker}, ${inQuote ? "in a quote" : "top level"}`,
        inQuote ? quote(seed) : seed,
        deleted(words, true)
      );
    }
  }
}

/** Every editor state, in the order above: the named ones, then the grid. */
export const editorStates: readonly EditorState[] = states;

/** The class's product, which the writer record and writers_keep_tree_test.go hold too: an item
 *  that opens with a paragraph of one hard break alone or with two empty paragraphs before After,
 *  as a plain item, an emptied task and an emptied checked task, under each marker, at the top
 *  level and in a quote, tight and spread. Generating fixtures and comparing writers both read
 *  these states, so neither runs while one of the 72 is missing. */
const classProduct = [
  "a first paragraph of one hard break alone, ",
  "two empty paragraphs, ",
].flatMap((opening) =>
  ["a plain item", "an emptied task", "an emptied checked task"].flatMap((kind) =>
    ["`-`", "`*` right after a `-` list", "`1.`"].flatMap((marker) =>
      ["top level", "in a quote"].flatMap((place) =>
        ["tight", "spread"].map(
          (spread) =>
            `an empty first paragraph before After: ${opening}${kind} under ${marker}, ${place}, ${spread}`
        )
      )
    )
  )
);
const missing = classProduct.filter((name) => !states.some((state) => state.name === name));
if (missing.length > 0)
  throw new Error(`editor-states.ts: the class's product misses ${missing.join("; ")}`);

/** The position of the first `word` in `doc`. */
function wordPosition(doc: ProseNode, word: string): number {
  let at = -1;
  doc.descendants((node, pos) => {
    const text = node.isText ? (node.text ?? "") : "";
    if (at < 0 && text.includes(word)) at = pos + text.indexOf(word);
    return at < 0;
  });
  if (at < 0) throw new Error(`no ${JSON.stringify(word)} in the editor's document`);
  return at;
}

/**
 * Offers a keydown of `key` to `view` as ProseMirror's own keydown listener does: to every
 * `handleDOMEvents` keydown handler, and where none takes it or prevents it and the view is
 * editable, to every plugin's `handleKeyDown` in order. It calls them itself, so it skips the
 * listener's read of the page's selection, which happy-dom does not keep. The event is the global
 * `KeyboardEvent`'s, which compare-writers.ts installs as the window's: the editor's task and link
 * handlers ask whether an event is one.
 */
function press(view: View, key: string, held: KeyboardEventInit): void {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...held });
  if (
    view.someProp(
      "handleDOMEvents",
      (handlers) => handlers.keydown?.(view, event) || event.defaultPrevented
    )
  )
    return;
  if (!view.editable) return;
  if (view.someProp("handleKeyDown", (handleKeyDown) => handleKeyDown(view, event)))
    event.preventDefault();
}

/**
 * Types `text` over the selection as ProseMirror's keypress listener does: every
 * `handleTextInput` first, then its own `insertText` over the selection where none takes it.
 * happy-dom delivers no keypress to that listener.
 */
function typeText(view: View, text: string): void {
  const { from, to } = view.state.selection;
  const insert = () => view.state.tr.insertText(text);
  if (!view.someProp("handleTextInput", (handle) => handle(view, from, to, text, insert)))
    view.dispatch(insert());
}

/** Every list and list item of `view`'s document made tight in one transaction, as the editor's
 *  Enter and Tab make them. */
function tightenEveryList(view: View): void {
  const tr = view.state.tr;
  view.state.doc.descendants((node, pos) => {
    if ("spread" in node.attrs && node.attrs.spread !== false)
      tr.setNodeMarkup(pos, undefined, { ...node.attrs, spread: false });
  });
  view.dispatch(tr);
}

/** Makes `edit` in the live editor `view`. */
export function makeEdit(view: View, edit: Edit, TextSelection: TextSelectionClass): void {
  const placeCaret = (at: number) =>
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
  switch (edit.kind) {
    case "enter": {
      const at = wordPosition(view.state.doc, edit.word);
      placeCaret(edit.after ? at + edit.word.length : at);
      view.dom.focus();
      press(view, "Enter", { keyCode: 13 });
      return;
    }
    case "type-at-outer-item": {
      const $word = view.state.doc.resolve(wordPosition(view.state.doc, edit.word));
      let depth = $word.depth;
      let items = 0;
      while (depth > 0) {
        if ($word.node(depth).type.name === "list_item" && ++items === edit.items) break;
        depth--;
      }
      // The item's content starts before its first paragraph, whose text starts one position on.
      placeCaret($word.start(depth) + 1);
      view.dom.focus();
      typeText(view, edit.text);
      if (edit.lineBreak) press(view, "Enter", { keyCode: 13, shiftKey: true });
      return;
    }
    case "replace": {
      const at = wordPosition(view.state.doc, edit.word);
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, at, at + edit.word.length))
      );
      if (edit.mark) {
        view.dispatch(view.state.tr.deleteSelection());
        view.dispatch(view.state.tr.addStoredMark(view.state.schema.marks[edit.mark].create()));
      }
      typeText(view, edit.text);
      return;
    }
    case "type-after":
      placeCaret(wordPosition(view.state.doc, edit.word) + edit.word.length);
      if (edit.mark)
        view.dispatch(view.state.tr.addStoredMark(view.state.schema.marks[edit.mark].create()));
      typeText(view, edit.text);
      return;
    case "breaks-after": {
      let at = wordPosition(view.state.doc, edit.word);
      if (edit.empty) view.dispatch(view.state.tr.delete(at, at + edit.word.length));
      else at += edit.word.length;
      if (edit.deleteAfter > 0) view.dispatch(view.state.tr.delete(at, at + edit.deleteAfter));
      placeCaret(at);
      view.dom.focus();
      for (let count = 0; count < edit.breaks; count++)
        press(view, "Enter", { keyCode: 13, shiftKey: true });
      return;
    }
    case "break-then-type":
      placeCaret(wordPosition(view.state.doc, edit.word) + edit.word.length);
      view.dom.focus();
      press(view, "Enter", { keyCode: 13, shiftKey: true });
      if (edit.mark)
        view.dispatch(view.state.tr.addStoredMark(view.state.schema.marks[edit.mark].create()));
      typeText(view, edit.text);
      return;
    case "insert-breaks": {
      // A second Shift+Enter at a paragraph's end splits the paragraph, so the breaks go in by a
      // transaction, as an imported or a collaborator's document can hold them.
      let at = wordPosition(view.state.doc, edit.word);
      if (edit.empty) view.dispatch(view.state.tr.delete(at, at + edit.word.length));
      else at += edit.word.length;
      const { hardbreak } = view.state.schema.nodes;
      const breaks = Array.from({ length: edit.breaks }, (_, index) =>
        hardbreak.create({
          isInline:
            (edit.softFirst === true && index === 0) ||
            (edit.softLast === true && index === edit.breaks - 1),
        })
      );
      view.dispatch(view.state.tr.insert(at, breaks));
      if (edit.tighten) tightenEveryList(view);
      return;
    }
    case "set-inline": {
      // The first paragraph's content, from its first position to its last.
      let from = -1;
      let to = -1;
      view.state.doc.descendants((node, pos) => {
        if (from < 0 && node.type.name === "paragraph") {
          from = pos + 1;
          to = from + node.content.size;
        }
        return from < 0;
      });
      if (from < 0) throw new Error("no paragraph in the editor's document");
      const { schema } = view.state;
      const texts = edit.runs.map(({ text, marks }) =>
        schema.text(
          text,
          marks?.map((mark) =>
            mark.type === "strike_through"
              ? schema.marks.strike_through.create()
              : schema.marks[mark.type].create({ marker: mark.marker })
          )
        )
      );
      view.dispatch(view.state.tr.replaceWith(from, to, texts));
      return;
    }
    case "delete": {
      for (const word of edit.words) {
        const at = wordPosition(view.state.doc, word);
        view.dispatch(view.state.tr.delete(at, at + word.length));
      }
      if (edit.tighten) tightenEveryList(view);
      return;
    }
    case "edits":
      for (const each of edit.edits) makeEdit(view, each, TextSelection);
      return;
  }
}
