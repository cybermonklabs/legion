import type { JSONNode } from "./engine.ts";

export function requiredTrees(): { name: string; tree: JSONNode }[] {
  const rows: { name: string; tree: JSONNode }[] = [];
  for (const type of ["bullet_list", "ordered_list"]) {
    for (const empty of [1, 2]) {
      for (const container of ["doc", "blockquote", "list_item"]) {
        const lists = ["a", "b"].map(
          (word): JSONNode => ({
            type,
            attrs: type === "ordered_list" ? { order: 1, spread: false } : { spread: false },
            content: [
              {
                type: "list_item",
                attrs: { spread: false, checked: null },
                content: [{ type: "paragraph", content: [{ type: "text", text: word }] }],
              },
            ],
          })
        );
        const content = lists.flatMap((list, index) =>
          index === 0
            ? [list, ...Array.from({ length: empty }, (): JSONNode => ({ type: "paragraph" }))]
            : [list]
        );
        let tree: JSONNode = { type: container, content };
        if (container === "list_item") tree = { type: "bullet_list", content: [tree] };
        if (container !== "doc") tree = { type: "doc", content: [tree] };
        rows.push({ name: `two-lists:${type}:${empty}:${container}`, tree });
      }
    }
  }
  for (const value of ["<div>", '<span a="\n- y\n">', '<meta\ta="b">']) {
    for (const level of [0, 1, 2]) {
      rows.push({
        name: `raw-html:${level}:${value}`,
        tree: {
          type: "doc",
          content: [
            {
              type: level === 0 ? "paragraph" : "heading",
              ...(level === 0 ? {} : { attrs: { level } }),
              content: [
                { type: "text", text: "x" },
                { type: "hardbreak", attrs: { isInline: false } },
                { type: "html", attrs: { value } },
              ],
            },
          ],
        },
      });
    }
  }
  // 38 one-letter code spans, every other one strong, before a span of 200,000 backticks: main's
  // writer of a built tree sizes every fence by the long span and refuses the tree as past the
  // document bound, where the engine writes it in 200,193 bytes.
  const code = (text: string, strong: boolean): JSONNode => ({
    type: "text",
    text,
    marks: strong ? [{ type: "inlineCode" }, { type: "strong" }] : [{ type: "inlineCode" }],
  });
  rows.push({
    name: "code-spans-before-200000-backticks",
    tree: {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            ...Array.from({ length: 38 }, (_, index) => code("a", index % 2 === 0)),
            code("`".repeat(200_000), false),
          ],
        },
      ],
    },
  });
  // Emphasis over `x~` right before U+1FFFE, the engine's reading of a run its writer spells with
  // an empty link `[]()` before that noncharacter: the text inputs that hold it read otherwise in
  // goldmark, so only this tree brings the two writers' spellings of it side by side.
  const emphasis = (text: string): JSONNode => ({
    type: "text",
    text,
    marks: [{ type: "emphasis" }],
  });
  rows.push({
    name: "emphasis-after-a-tilde-before-u1fffe",
    tree: {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: "p ~\\a" },
            emphasis("~"),
            { type: "text", text: " " },
            emphasis("x~"),
            { type: "text", text: "\u{1FFFE}" },
          ],
        },
      ],
    },
  });
  return rows;
}

/** Twenty-five numbered words, as pmdoc's snippet tests pad a hit's line. */
const SHORT = Array.from({ length: 25 }, (_, index) => ` w${index + 1}`).join("");

export const REQUIRED_TEXTS = [
  { name: "quote-autolink-line-feed-reference", md: "> <https://x.y/a>&#10;\n" },
  { name: "feff-before-underscore", md: "\uFEFF_under_ Quokka words" },
  { name: "underscore-without-feff-control", md: "_under_ Quokka words" },
  ...[
    [
      "bullet-sublist-sibling",
      "* </pre>\n  * Bravo\n* Charlie\n",
      "- </pre>\n  - Bravo\n- Charlie\n",
    ],
    [
      "bullet-later-item-sublist",
      "* Alpha\n* </pre>\n  * Bravo\n",
      "- Alpha\n- </pre>\n  - Bravo\n",
    ],
    ["ordered-sublist-sibling", "1. </pre>\n   1. Bravo\n2. Charlie\n", undefined],
    [
      "quote-bullet-sublist",
      "> * </pre>\n>   * Bravo\n> * Charlie\n",
      "> - </pre>\n>   - Bravo\n> - Charlie\n",
    ],
    ["ordered-nested-sublist", "1. Alpha\n   1. </pre>\n      1. Bravo\n", undefined],
  ].flatMap(([name, browser, rendered]) => [
    { name: `closing-pre:${name}:browser`, md: browser as string },
    ...(rendered === undefined ? [] : [{ name: `closing-pre:${name}:rendered`, md: rendered }]),
  ]),
  { name: "quote-line-feed-reference-control", md: "> a&#10;b\n" },
  { name: "paragraph-line-feed-reference-control", md: "a&#10;b\n" },
  {
    name: "spec-rune-bound-sections",
    md: `## Summary\n\n${"é ".repeat(12000)}\n\n## Requirements\n\n${"é ".repeat(12000)}\n`,
  },
  { name: "spec-rune-bound-no-heading", md: "é ".repeat(12000) },
  // The paired span rows of pmdoc/testdata/display-html-provenance.json (main's rendered bytes),
  // then a closed and an opening-alone span of each data-proof kind and of data-dispatch="ask".
  ...[
    '<span data-proof="comment" data-id="c1" data-by="ai:x">\n\nAfter\n',
    '<span data-proof="authored" data-by="ai:x">\\\nnext\n\nAfter\n',
    '<span data-proof="comment" data-id="c1" data-by="ai:x">\n\n- After\n',
    '> <span data-proof="comment" data-id="c1" data-by="ai:x">\n>\n> - After\n',
    '> <span data-proof="comment" data-id="c1" data-by="ai:x">\n',
    '- Alpha\n\n  <span data-proof="comment" data-id="c1" data-by="ai:x">\n\n  - Bravo\n',
    '# <span data-proof="authored" data-by="ai:x">\n',
    '# <span data-proof="authored" data-by="ai:x"><i>\n',
  ].map((md, index) => ({ name: `paired-span:${index + 5}`, md })),
  ...[
    ["comment", 'data-proof="comment" data-id="c1" data-by="ai:x"'],
    ["suggestion", 'data-proof="suggestion" data-id="s1" data-by="ai:x" data-kind="replace"'],
    ["authored", 'data-proof="authored" data-by="ai:x"'],
    ["flagged", 'data-proof="flagged" data-by="ai:x"'],
    ["approved", 'data-proof="approved" data-by="ai:x"'],
    ["ask", 'data-dispatch="ask" data-id="a1" data-by="ai:x"'],
  ].flatMap(([kind, attributes]) => [
    { name: `span:${kind}:closed`, md: `Before <span ${attributes}>Zed</span> after.\n` },
    { name: `span:${kind}:opening-alone`, md: `<span ${attributes}>\n\nAfter\n` },
  ]),
  {
    name: "check-program-empty-quoted",
    md: 'Checks\n\n:::check{#c-first surface="cli" run="go test ./first" when="before_merge" program=""}\nThe first check passes.\n:::\n\n:::check{#c-second surface="api" run="go test ./second" when="before_merge"}\nThe second check passes.\n:::\n',
  },
  {
    name: "check-program-empty-bare",
    md: 'Checks\n\n:::check{#c-first surface="cli" run="go test ./first" when="before_merge" program}\nThe first check passes.\n:::\n\n:::check{#c-second surface="api" run="go test ./second" when="before_merge"}\nThe second check passes.\n:::\n',
  },
  {
    name: "check-program-absent-control",
    md: 'Checks\n\n:::check{#c-first surface="cli" run="go test ./first" when="before_merge"}\nThe first check passes.\n:::\n\n:::check{#c-second surface="api" run="go test ./second" when="before_merge"}\nThe second check passes.\n:::\n',
  },
  {
    name: "check-program-nonempty-control",
    md: 'Checks\n\n:::check{#c-first surface="cli" run="go test ./first" when="before_merge" program="dispatch"}\nThe first check passes.\n:::\n\n:::check{#c-second surface="api" run="go test ./second" when="before_merge"}\nThe second check passes.\n:::\n',
  },
  {
    name: "check-subject-program-empty-quoted",
    md: 'Checks\n\n:::check{#c-first surface="cli" run="go test ./first" when="before_merge" subject="production" program=""}\nThe first check passes.\n:::\n\n:::check{#c-second surface="api" run="go test ./second" when="before_merge"}\nThe second check passes.\n:::\n',
  },
  {
    name: "check-subject-program-empty-bare",
    md: 'Checks\n\n:::check{#c-first surface="cli" run="go test ./first" when="before_merge" subject="production" program}\nThe first check passes.\n:::\n\n:::check{#c-second surface="api" run="go test ./second" when="before_merge"}\nThe second check passes.\n:::\n',
  },
  {
    name: "check-subject-program-absent-control",
    md: 'Checks\n\n:::check{#c-first surface="cli" run="go test ./first" when="before_merge" subject="production"}\nThe first check passes.\n:::\n\n:::check{#c-second surface="api" run="go test ./second" when="before_merge"}\nThe second check passes.\n:::\n',
  },
  {
    name: "check-subject-program-nonempty-control",
    md: 'Checks\n\n:::check{#c-first surface="cli" run="go test ./first" when="before_merge" subject="production" program="dispatch"}\nThe first check passes.\n:::\n\n:::check{#c-second surface="api" run="go test ./second" when="before_merge"}\nThe second check passes.\n:::\n',
  },
  // A fenced code block main refuses, its language decoding, so main's display reads each block
  // alone; then an autolink inside 100 nested strong, which main counts as 100 inline marks and the
  // engine as 101, so the engine refuses the whole text and the server draws it literal.
  {
    name: "refused-fence-then-autolink-in-100-strong",
    md: `\`\`\`a&amp;\n\`\`\`\n\n${"**".repeat(100)}<https://x.y>${"**".repeat(100)}\n`,
  },
  // An `_` run after U+FEFF, which the engine counts as whitespace and goldmark does not: emphasis
  // to the engine, text to main.
  { name: "feff-then-underscore-run", md: "a\uFEFF_b_" },
  // A fence whose info string holds a character reference: a code block in language `&` to the
  // engine, a refused block drawn as its lines to main; then the same fence after an image whose
  // alt text a search hits, whose snippet's cut follows that reading.
  { name: "reference-in-fence-info", md: "```&amp;\nx\n```\n" },
  {
    name: "reference-in-fence-info-after-an-image-hit",
    md: `Before${SHORT}\n\n[r]: /p.png\n\n![zqai][r]${SHORT}\n\n\`\`\`&amp;\nx\n\`\`\``,
  },
  // A CR LF in each position of the line-ending classes (crlf-positions.ts): main's Go reader
  // keeps its CR in a code span, a code block (and a stray CR after the block's last line), inline
  // HTML, a title, and a picture's alt text through a code span or HTML in it; main's browser
  // engine keeps a CR in a paragraph's words, of a CR LF or a lone CR. The head reads each as its
  // LF form.
  { name: "crlf-in-a-code-span", md: "ses `ev\r\nil` x" },
  { name: "crlf-in-a-fenced-code-block", md: "```\r\na\r\nb\r\n```\r\n" },
  { name: "crlf-in-an-indented-code-block", md: "    a\r\n    b\r\n" },
  { name: "crlf-in-inline-html", md: "a <b\r\nc>d</b> e" },
  { name: "crlf-in-a-link-title", md: '[a](u "t\r\nu")' },
  { name: "crlf-in-a-picture-title", md: '![a](u "t\r\nu")' },
  { name: "crlf-in-a-code-span-in-alt-text", md: "![a `b\r\nc` d](u)" },
  { name: "crlf-in-inline-html-in-alt-text", md: "![a <b\r\nc> d](u)" },
  { name: "crlf-in-a-paragraph", md: "a\r\nb" },
  { name: "lone-cr-in-a-paragraph", md: "a\rb" },
  // A lone CR main's code reader and measure do not take for a line ending: main reads this fence
  // as inline code, the head as a code block.
  { name: "lone-cr-in-a-fenced-code-block", md: "```\ra\rb\r```\r" },
];
