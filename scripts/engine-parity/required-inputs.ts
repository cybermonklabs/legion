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
  { name: "quote-line-feed-reference-control", md: "> a&#10;b\n" },
  { name: "paragraph-line-feed-reference-control", md: "a&#10;b\n" },
  {
    name: "spec-rune-bound-sections",
    md: `## Summary\n\n${"é ".repeat(12000)}\n\n## Requirements\n\n${"é ".repeat(12000)}\n`,
  },
  { name: "spec-rune-bound-no-heading", md: "é ".repeat(12000) },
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
