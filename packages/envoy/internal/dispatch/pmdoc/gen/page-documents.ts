import { pick, random } from "../../../../../proof-editor/scripts/markdown-texts.ts";
import type { DocumentNode, Mark } from "./judge.ts";

const words = [
  "a",
  "a b",
  " ",
  "x ",
  " y",
  "\\",
  "*",
  "_a_",
  "- c",
  "1. d",
  "# e",
  "|",
  "`",
  "[f]",
  "<g>",
  "&amp;",
  ":::",
  ":1 ",
  ":x{a}",
  "===",
  "🎉",
  "𠀀",
  "\u00a0",
  "\ufeff",
] as const;

const codeLines = [
  "a",
  "a",
  "+",
  "1.",
  "1)",
  "# b",
  "- b",
  "> q",
  ":::",
  ":x{a}",
  "    :x{a}",
  "# {b}",
  "<div>",
  "[^1]: k",
  "|-",
  "a ``",
  "𠀀",
] as const;

const footnotes = ["1", "a b", "a\n|-"] as const;

const styles: readonly Mark[] = [
  { type: "strong", attrs: { marker: "*" } },
  { type: "emphasis", attrs: { marker: "*" } },
  { type: "strike_through" },
  { type: "link", attrs: { href: "/u", title: null } },
  { type: "proofComment", attrs: { id: "c1", by: "user:alice" } },
];

type Next = () => number;

const few = (next: Next, most: number) => 1 + Math.floor(next() * most);

function inline(next: Next): DocumentNode[] {
  const content: DocumentNode[] = [];
  for (let parts = few(next, 4); parts > 0; parts--) {
    if (content.length > 0 && next() < 0.1) {
      content.push(lineBreak);
      continue;
    }
    if (next() < 0.05) {
      content.push({ type: "footnote_reference", attrs: { label: pick(next, footnotes) } });
      continue;
    }
    const code = next() < 0.2;
    const marks = code ? [{ type: "inlineCode" }] : styles.filter(() => next() < 0.15);
    const text = code
      ? Array.from({ length: few(next, 3) }, () => pick(next, codeLines)).join("\n")
      : pick(next, words);
    const last = content.at(-1);
    if (last?.text !== undefined && JSON.stringify(last.marks ?? []) === JSON.stringify(marks)) {
      last.text += text;
    } else content.push({ type: "text", text, ...(marks.length > 0 ? { marks } : {}) });
  }
  return content;
}

const lineBreak: DocumentNode = { type: "hardbreak", attrs: { isInline: false } };

function paragraph(next: Next, empty = 0.15): DocumentNode {
  const drawn = next();
  if (drawn < empty) return { type: "paragraph" };
  return { type: "paragraph", content: drawn > 0.97 ? [lineBreak] : inline(next) };
}

const spacings = [
  { list: false, items: true },
  { list: false, items: true },
  { list: false, items: false },
  { list: true, items: true },
] as const;

function list(next: Next, depth: number): DocumentNode {
  const ordered = next() < 0.3;
  const spread = pick(next, spacings);
  const item = (index: number): DocumentNode => ({
    type: "list_item",
    attrs: {
      label: ordered ? `${index + 1}.` : "•",
      listType: ordered ? "ordered" : "bullet",
      spread: spread.items,
      checked: !ordered && next() < 0.15 ? next() < 0.5 : null,
    },
    content: [paragraph(next, 0.3), ...(next() < 0.5 ? inner(next, depth) : [])],
  });
  return {
    type: ordered ? "ordered_list" : "bullet_list",
    attrs: { spread: spread.list, ...(ordered ? { order: 1 } : {}) },
    content: Array.from({ length: few(next, 3) }, (_, index) => item(index)),
  };
}

function table(next: Next): DocumentNode {
  const columns = few(next, 3);
  const cell = (type: string, empty: number, colspan = 1, rowspan = 1): DocumentNode => ({
    type,
    attrs: { colspan, rowspan, colwidth: null, alignment: null },
    content: [paragraph(next, empty)],
  });
  const emptyHeadings = next() < 0.3 ? 1 : 0.15;
  const rows: DocumentNode[] = [
    {
      type: "table_header_row",
      content: Array.from({ length: columns }, () => cell("table_header", emptyHeadings)),
    },
  ];
  for (let left = few(next, 3); left > 0; left--) {
    const wide = columns > 1 && next() < 0.3;
    const tall = left > 1 && next() < 0.2;
    rows.push({
      type: "table_row",
      content: Array.from({ length: wide ? columns - 1 : columns }, (_, index) =>
        cell("table_cell", 0.15, wide && index === 0 ? 2 : 1, tall ? 2 : 1)
      ),
    });
    if (tall) {
      rows.push({ type: "table_row", content: [] });
      left--;
    }
  }
  return { type: "table", content: rows };
}

function footnote(next: Next, depth: number): DocumentNode {
  return {
    type: "footnote_definition",
    attrs: { label: pick(next, footnotes) },
    content: [paragraph(next), ...(next() < 0.5 ? inner(next, depth) : [])],
  };
}

function typedBlock(next: Next, depth: number): DocumentNode {
  return {
    type: "callout",
    attrs: { blockId: `c-${Math.floor(next() * 2 ** 32).toString(16)}` },
    content: inner(next, depth),
  };
}

function inner(next: Next, depth: number): DocumentNode[] {
  if (depth === 0) return [];
  return Array.from({ length: few(next, 2) }, () => block(next, depth - 1));
}

function block(next: Next, depth: number): DocumentNode {
  switch (Math.floor(next() * 11)) {
    case 0:
      return {
        type: "heading",
        attrs: { id: "", level: few(next, 6) },
        content: inline(next).filter(({ type }) => type === "text"),
      };
    case 1:
      return {
        type: "code_block",
        attrs: { language: "" },
        content: [{ type: "text", text: "a\n:::\n" }],
      };
    case 2:
      return table(next);
    case 3:
      return next() < 0.3 ? { type: "hr" } : footnote(next, depth);
    case 4:
      return depth > 0 ? { type: "blockquote", content: inner(next, depth) } : paragraph(next);
    case 5:
    case 6:
      return list(next, depth);
    case 7:
      return depth > 0 ? typedBlock(next, depth) : paragraph(next);
    default:
      return paragraph(next);
  }
}

const styled = (next: Next, text: string, most = 0.5): DocumentNode => ({
  type: "text",
  text,
  marks: styles.slice(0, 3).filter((_, index) => index === 0 || next() < most),
});

const openings = ["# ", "- ", "1. ", "- [x] ", "> ", ":::", "+ ", "| "] as const;
const beside = ["🎉", "𠀀", "\\a", "C:\\a", "a", "1", "]", "\u00a0", " "] as const;
const bolds = ["b", "Done!", "(b)", "“Go”", "「x」", "*", "b "] as const;

const paragraphOf = (...content: DocumentNode[]): DocumentNode => ({ type: "paragraph", content });

const pageForms: Record<string, (next: Next) => DocumentNode> = {
  "byte order mark before a mark of a block": (next) =>
    paragraphOf({ type: "text", text: `\ufeff${pick(next, openings)}a ` }, styled(next, "b")),
  "characters beside a mark": (next) =>
    paragraphOf({ type: "text", text: pick(next, beside) }, styled(next, pick(next, bolds)), {
      type: "text",
      text: pick(next, [...beside, " c"]),
    }),
  "line breaks at the end of a block": (next) => {
    const heading = { type: "heading", attrs: { id: "", level: few(next, 6) } };
    const breaks = Array.from({ length: few(next, 3) }, () => lineBreak);
    const content = [{ type: "text", text: pick(next, bolds) }, ...breaks];
    return next() < 0.5 ? { ...heading, content } : paragraphOf(...content);
  },
};

const pageFormNames = Object.keys(pageForms);

function inPlainWords(next: Next, node: DocumentNode): DocumentNode {
  const { type, attrs, content } = node;
  if (content?.some((child) => child.text !== undefined || child.type === "footnote_reference")) {
    return { ...node, content: [{ type: "text", text: pick(next, ["a", "a b", "word"]) }] };
  }
  return {
    ...node,
    ...(type === "footnote_definition" ? { attrs: { ...attrs, label: `${few(next, 99)}` } } : {}),
    ...(content ? { content: content.map((child) => inPlainWords(next, child)) } : {}),
  };
}

export function pageDocument(seed: number): DocumentNode {
  const next = random(seed);
  if (next() < 0.3) {
    return { type: "doc", content: [pageForms[pick(next, pageFormNames)](next)] };
  }
  const structure = (most: number, depth: number): DocumentNode => ({
    type: "doc",
    content: Array.from({ length: few(next, most) }, () => block(next, depth)),
  });
  return next() < 0.3 ? structure(2, 1) : inPlainWords(next, structure(3, 2));
}
