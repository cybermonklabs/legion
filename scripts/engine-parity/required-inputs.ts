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
  return rows;
}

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
];
