import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { BlockSchema } from "../src/block-schema.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";

function outline(node: ProseMirrorNode): string {
  const marks = node.marks.map((mark) => mark.type.name).join("+");
  const under = marks === "" ? "" : `<${marks}>`;
  if (node.type.name === "text") return `${JSON.stringify(node.text)}${under}`;
  if (node.type.name === "html") return `html(${JSON.stringify(node.attrs.value)})${under}`;
  const children: string[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return `${node.type.name}${under}[${children.join(", ")}]`;
}

const blockSchema: BlockSchema = {
  version: 1,
  types: [{ name: "callout", content: "block+", render: "host", attributes: {} }],
};

const engines = ["read-write", "read-only"] as const;

function engine(mode: (typeof engines)[number]): Promise<HeadlessProofEditor> {
  return createHeadlessProof({ blockSchema, readOnly: mode === "read-only", blockId: () => "b1" });
}

type Case = [name: string, markdown: string, tree: string, written: string];

const htmlParagraph = (value: string) => `paragraph[html(${JSON.stringify(value)})]`;

const documentLevel: Case[] = [
  ["a lone open tag", "<div>\n", `doc[${htmlParagraph("<div>")}]`, "<div>\n"],
  [
    "an open and a close tag",
    "<div>\n</div>\n",
    `doc[${htmlParagraph("<div>\n</div>")}]`,
    "<div>\n</div>\n",
  ],
  ["a comment", "<!-- c -->\n", `doc[${htmlParagraph("<!-- c -->")}]`, "<!-- c -->\n"],
  [
    "one tag and its text",
    "<div>x</div>\n",
    `doc[${htmlParagraph("<div>x</div>")}]`,
    "<div>x</div>\n",
  ],
  [
    "a tag around its own lines",
    "<div>\nfoo\n</div>\n",
    `doc[${htmlParagraph("<div>\nfoo\n</div>")}]`,
    "<div>\nfoo\n</div>\n",
  ],
  [
    "a script",
    "<script>x</script>\n",
    `doc[${htmlParagraph("<script>x</script>")}]`,
    "<script>x</script>\n",
  ],
  ["a processing instruction", "<?x?>\n", `doc[${htmlParagraph("<?x?>")}]`, "<?x?>\n"],
  ["a declaration", "<!X>\n", `doc[${htmlParagraph("<!X>")}]`, "<!X>\n"],
  [
    "a CDATA section",
    "<![CDATA[x]]>\n",
    `doc[${htmlParagraph("<![CDATA[x]]>")}]`,
    "<![CDATA[x]]>\n",
  ],
  [
    "a block after a paragraph",
    "a\n\n<div>\n",
    `doc[paragraph["a"], ${htmlParagraph("<div>")}]`,
    "a\n\n<div>\n",
  ],
  [
    "a block opening one space in",
    " </script>\n",
    `doc[${htmlParagraph("</script>")}]`,
    "</script>\n",
  ],
  ["a block opening three spaces in", "   <b>\n", `doc[${htmlParagraph("<b>")}]`, "<b>\n"],
  [
    "a block of more than one line keeps every line after its first",
    "  <div>\n  foo\n  </div>\n",
    `doc[${htmlParagraph("<div>\n  foo\n  </div>")}]`,
    "<div>\n  foo\n  </div>\n",
  ],
];

const containers: Case[] = [
  ["a block quote", "> <div>\n", `doc[blockquote[${htmlParagraph("<div>")}]]`, "> <div>\n"],
  [
    "a list item",
    "- <div>\n",
    `doc[bullet_list[list_item[${htmlParagraph("<div>")}]]]`,
    "* <div>\n",
  ],
  [
    "a footnote definition",
    "[^f]: <div>\n",
    `doc[footnote_definition[${htmlParagraph("<div>")}]]`,
    "[^f]: <div>\n",
  ],
  [
    "a typed block",
    ":::callout{}\n<div>\n:::\n",
    `doc[callout[${htmlParagraph("<div>")}]]`,
    ":::callout{#b1}\n<div>\n:::\n",
  ],
  [
    "a quoted block of two lines",
    "> <div>\n> more\n",
    `doc[blockquote[${htmlParagraph("<div>\nmore")}]]`,
    "> <div>\n> more\n",
  ],
];

const quotedParagraph = 'blockquote[paragraph["a ", html("<b>")]]';
const reference = 'paragraph["Ref", footnote_reference[], "."]';
const notedDefinition = 'footnote_definition[paragraph["note ", html("<b>")]]';

const lazy: Case[] = [
  [
    "a block quote keeps its text and its HTML",
    "> a\n<b>\n",
    `doc[${quotedParagraph}]`,
    "> a <b>\n",
  ],
  [
    "a list item keeps its text and its HTML",
    "- a\n<b>\n",
    'doc[bullet_list[list_item[paragraph["a ", html("<b>")]]]]',
    "* a <b>\n",
  ],
  [
    "a footnote definition keeps its text and its HTML",
    "Ref[^f].\n\n[^f]: note\n<b>\n",
    `doc[${reference}, ${notedDefinition}]`,
    "Ref[^f].\n\n[^f]: note <b>\n",
  ],
  [
    "a quoted footnote definition keeps its text and its HTML",
    "Ref[^f].\n\n>[^f]: note\n>    <b>\n",
    `doc[${reference}, blockquote[${notedDefinition}]]`,
    "Ref[^f].\n\n> [^f]: note <b>\n",
  ],
];

const unchanged: Case[] = [
  [
    "a complete tag that opens a paragraph of its own is still one HTML block",
    "<x>\ny\n",
    `doc[${htmlParagraph("<x>\ny")}]`,
    "<x>\ny\n",
  ],
  [
    "a comment still interrupts a quoted paragraph",
    "> a\n<!-- c -->\n",
    `doc[blockquote[paragraph["a"]], ${htmlParagraph("<!-- c -->")}]`,
    "> a\n\n<!-- c -->\n",
  ],
  [
    "a written continuation prefix reads as it did",
    "> a\n> <b>\n",
    `doc[${quotedParagraph}]`,
    "> a <b>\n",
  ],
  [
    "a paragraph in no container reads as it did",
    "a\n<b>\n",
    'doc[paragraph["a ", html("<b>")]]',
    "a <b>\n",
  ],
  [
    "a tag around text in a line reads as it did",
    "a <b>x</b>\n",
    'doc[paragraph["a ", html("<b>"), "x", html("</b>")]]',
    "a <b>x</b>\n",
  ],
  [
    "a tag in a heading is still inline",
    "# <b>h</b>\n",
    'doc[heading[html("<b>"), "h", html("</b>")]]',
    "# <b>h</b>\n",
  ],
];

const markSpans: Case[] = [
  [
    "a block-level mark span is read before a block of HTML is drawn",
    '<span data-dispatch="ask" data-id="x">\n\n<div>\n\n</span>\n',
    'doc[paragraph[html("<div>")]]',
    "<div>\n",
  ],
  [
    "a block-level mark span around text reads as it did",
    '<span data-dispatch="ask" data-id="x">\n\nQ?\n\n</span>\n',
    'doc[paragraph["Q?"<dispatchAsk>]]',
    '<span data-dispatch="ask" data-id="x" data-by="unknown">Q?</span>\n',
  ],
];

for (const mode of engines) {
  for (const [name, markdown, tree, written] of [
    ...documentLevel,
    ...containers,
    ...lazy,
    ...unchanged,
    ...markSpans,
  ]) {
    test(`${name} (${mode})`, async () => {
      const proof = await engine(mode);
      const doc = proof.parseMarkdown(markdown);
      expect(outline(doc)).toBe(tree);
      expect(proof.serializeMarkdown(doc)).toBe(written);
    });
  }
}
