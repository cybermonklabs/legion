import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const STORED: Readonly<Record<string, readonly (readonly [markdown: string, stored: string])[]>> = {
  "a link definition that nothing uses stays as text": [
    ["[x]: u", 'paragraph["[x]: u"]'],
    ["- a\n\n  [x]: u", 'bullet_list[spaced list_item[paragraph["a"] paragraph["[x]: u"]]]'],
    ["> [x]: u\n>\n> a", 'blockquote[paragraph["[x]: u"] paragraph["a"]]'],
    [
      "[spec]: https://example.com",
      'paragraph["[spec]: " "https://example.com"(https://example.com)]',
    ],
    [
      '[https://a.test]: <https://b.test> "see www.c.test"',
      'paragraph["[" "https://a.test"(https://a.test) "]: <" "https://b.test"(https://b.test) "> \\"see " "www.c.test"(http://www.c.test) "\\""]',
    ],
    [
      "[x]: dispatch://INFRA-1/https://a.test",
      'paragraph["[x]: dispatch://INFRA-1/https://a.test"]',
    ],
    ["[a\\]b]: https://e.x/a\\_b", 'paragraph["[a]b]: " "https://e.x/a_b"(https://e.x/a_b)]'],
    ["[x]: &lt;b&gt;", 'paragraph["[x]: <b>"]'],
    ["[x]:\n  /u\\\n  'title'", "paragraph[\"[x]: /u\\\\ 'title'\"]"],
    [
      "> - [x]:\n>   /u\n>       'a\n> b'",
      "blockquote[bullet_list[list_item[paragraph[\"[x]: /u 'a b'\"]]]]",
    ],
    ["[x]: u\n[y]: v\na", 'paragraph["[x]: u"] paragraph["[y]: v"] paragraph["a"]'],
    ["[a]: /u\n[a]: /v\n\n[a]", 'paragraph["[a]: /v"] paragraph["a"(/u)]'],
    [
      "[r]: /u\n\n[<https://u.test>][r]",
      'paragraph["[r]: /u"] paragraph["https://u.test"(https://u.test)]',
    ],
    ["[r]: /u\n\n[ ][r]", 'paragraph["[r]: /u"] paragraph[" "(/u)]'],
    ["[r]: /u\n\n[*![a](/i.png)*][r]", 'paragraph["[r]: /u"] paragraph[image(/i.png)]'],
    ["[x]: a\u00a0b\n\n# h", 'paragraph["[x]: a\u00a0b"] heading["h"]'],
    ["[x]: /u 'a\f\n\t b\u00a0'", "paragraph[\"[x]: /u 'a\\f b\u00a0'\"]"],
  ],
  "two spaces at the end of a definition's line are a hard break, as in any paragraph": [
    ["[x]:  \nu", 'paragraph["[x]:" hardbreak[] "u"]'],
    ["[x]: u  \n't'", 'paragraph["[x]: u" hardbreak[] "\'t\'"]'],
    ["[x]: u 'a  \nb'", 'paragraph["[x]: u \'a" hardbreak[] "b\'"]'],
    ["[x]: u 'a   \r\nb'", 'paragraph["[x]: u \'a" hardbreak[] "b\'"]'],
    ["[x]: u 'a&nbsp;  \n  b'", 'paragraph["[x]: u \'a\u00a0" hardbreak[] "b\'"]'],
    ["> [x]: u 'a  \n> b'", 'blockquote[paragraph["[x]: u \'a" hardbreak[] "b\'"]]'],
    ["- [x]: u 'a  \n  b'", 'bullet_list[list_item[paragraph["[x]: u \'a" hardbreak[] "b\'"]]]'],
    [
      "[x]:  \n  https://a.test  \n  'www.b.test'",
      'paragraph["[x]:" hardbreak[] "https://a.test"(https://a.test) hardbreak[] "\'" "www.b.test"(http://www.b.test) "\'"]',
    ],
    ["[x]: u 'a \nb'", "paragraph[\"[x]: u 'a b'\"]"],
    ["[x]: u 'a \t\nb'", "paragraph[\"[x]: u 'a b'\"]"],
    ["[x]: u 'a\t  \nb'", "paragraph[\"[x]: u 'a b'\"]"],
    ["[x]: u 'a\\\nb'", "paragraph[\"[x]: u 'a\\\\ b'\"]"],
    ["[x]: u 'a  \\\nb'", "paragraph[\"[x]: u 'a  \\\\ b'\"]"],
    ["[x]: u  ", 'paragraph["[x]: u"]'],
  ],
  "a definition that a link or a picture uses leaves no text": [
    ["[a][r]\n\n[r]: /u 't'", 'paragraph["a"(/u "t")]'],
    ["[*a*][r]\n\n[r]: /u", 'paragraph["a"(/u)]'],
    ["[&#32;][r]\n\n[r]: /u", 'paragraph[" "(/u)]'],
    ["[\f][r]\n\n[r]: /u", 'paragraph["\\f"(/u)]'],
    ["> [\v][r]\n>\n> [r]: /u", 'blockquote[paragraph["\\u000b"(/u)]]'],
    ["![a][r]\n\n[r]: /u", "paragraph[image(/u)]"],
    ["[![a][p]][r]\n\n[r]: /u\n[p]: /i.png", "paragraph[image(/i.png /u)]"],
    ["> [r]: /u\n\n[a][r]", 'blockquote[paragraph[]] paragraph["a"(/u)]'],
  ],
  "brackets that are no link label stay text after a link": [
    ["[a][y[z]] c\n\n[a]: /w", 'paragraph["a"(/w) "[y[z]] c"]'],
    ["[a][ ] b\n\n[a]: /w", 'paragraph["a"(/w) "[ ] b"]'],
    ["![a][y[z]](/q) b\n\n[a]: /w", 'paragraph[image(/w) "y[z]"(/q) " b"]'],
    ["[a][[a]] b\n\n[a]: /w", 'paragraph["a"(/w) "[" "a"(/w) "] b"]'],
    ["[a][ b\n\n[a]: /w", 'paragraph["a"(/w) "[ b"]'],
    ["[a][\\] b\n\n[a]: /w", 'paragraph["a"(/w) "[] b"]'],
    ["[a][y\\]z] b\n\n[a]: /w", 'paragraph["[a][y]z] b"] paragraph["[a]: /w"]'],
    ["[a][b] c\n\n[a]: /w", 'paragraph["[a][b] c"] paragraph["[a]: /w"]'],
    ["[a][] b\n\n[a]: /w", 'paragraph["a"(/w) " b"]'],
  ],
  "a box that does not open its item is the name of a link where one is defined": [
    ["- [x]: u\n  [x] r", 'bullet_list[list_item[paragraph["x"(u) " r"]]]'],
    [
      "- [a]: u\n  [X] r\n\n[x]: /v 't'",
      'bullet_list[spaced list_item[paragraph["[a]: u"] paragraph["X"(/v "t") " r"]]]',
    ],
    ["- [a]: u\n  [x] r", 'bullet_list[spaced list_item[paragraph["[a]: u"] paragraph["[x] r"]]]'],
    ["-\n\n  [x] r\n\n[x]: /u", 'bullet_list[list_item[paragraph[]]] paragraph["x"(/u) " r"]'],
  ],
  "a raw carriage return ends a line": [
    ["a\rb", 'paragraph["a b"]'],
    ["a\r\nb", 'paragraph["a b"]'],
    ["a&#13;b", 'paragraph["a\\rb"]'],
    ["# a\rb", 'heading["a"] paragraph["b"]'],
    ["```\na\rb\n```", 'code_block["a\\nb"]'],
    ["`a\rb`", 'paragraph["a\\nb"]'],
    ["[a](/u 'b\rc')", 'paragraph["a"(/u "b\\nc")]'],
    ["[x]: u\r[y]: v", 'paragraph["[x]: u"] paragraph["[y]: v"]'],
  ],
  "HTML over two lines in a paragraph or heading keeps no indentation": [
    ["a <!-- b\n      c --> d", 'paragraph["a " html("<!-- b\\nc -->") " d"]'],
    [
      "> a *<b\n>     c='>\n>   d'>*e</b>",
      'blockquote[paragraph["a *" html("<b\\nc=\'>\\nd\'>") "*e" html("</b>")]]',
    ],
    [
      "# a <i b='c'>d</i>\n\na <i\n\tb='c\n d'>e</i>",
      'heading["a " html("<i b=\'c\'>") "d" html("</i>")] paragraph["a " html("<i\\nb=\'c\\nd\'>") "e" html("</i>")]',
    ],
  ],
  "an item is spaced as the blocks beside its definition need": [
    [
      "- a [r]\n\n  [r]: /u\n- b",
      'bullet_list[list_item[paragraph["a " "r"(/u)]] list_item[paragraph["b"]]]',
    ],
    ["- [r]: /u\n\n  # h [r]", 'bullet_list[list_item[paragraph[] heading["h " "r"(/u)]]]'],
    [
      "- - a [r]\n\n  [r]: /u",
      'bullet_list[list_item[paragraph[] bullet_list[list_item[paragraph["a " "r"(/u)]]]]]',
    ],
    [
      "- [\\\n  ][x]\n\n  [x]: /u",
      'bullet_list[list_item[paragraph[hardbreak[]] paragraph["[x]: /u"]]]',
    ],
    [
      "- [x]: /u\n\n  [\\\n  ][x]",
      'bullet_list[list_item[paragraph["[x]: /u"] paragraph[hardbreak[]]]]',
    ],
    [
      "- a [r]\n\n  [r]: /u\n\n  b",
      'bullet_list[spaced list_item[paragraph["a " "r"(/u)] paragraph["b"]]]',
    ],
    ["1. [x]: u\n   b", 'ordered_list[spaced list_item[paragraph["[x]: u"] paragraph["b"]]]'],
    ["- # a\n  [x]: u", 'bullet_list[list_item[paragraph[] heading["a"] paragraph["[x]: u"]]]'],
    ["- [x]: u\n  > a", 'bullet_list[list_item[paragraph["[x]: u"] blockquote[paragraph["a"]]]]'],
    [
      "- a\n  - [r]: /u\n- b [r]",
      'bullet_list[spaced list_item[paragraph["a"] bullet_list[list_item[paragraph[]]]] list_item[paragraph["b " "r"(/u)]]]',
    ],
    [
      "- a\n  1. b\n  2. [r]: /u\n- b [r]",
      'bullet_list[list_item[paragraph["a"] ordered_list[list_item[paragraph["b"]] list_item[paragraph[]]]] list_item[paragraph["b " "r"(/u)]]]',
    ],
    [
      "- # a\n  - [r]: /u\n- b [r]",
      'bullet_list[list_item[paragraph[] heading["a"] bullet_list[list_item[paragraph[]]]] list_item[paragraph["b " "r"(/u)]]]',
    ],
    [
      "- a\n  [^1]: [y]: u\n      b\n\n[^1]",
      'bullet_list[spaced list_item[paragraph["a"] footnote_definition[paragraph["[y]: u"] paragraph["b"]]]] paragraph[footnote_reference[]]',
    ],
    [
      "- > [x]: u\n  > b",
      'bullet_list[list_item[paragraph[] blockquote[paragraph["[x]: u"] paragraph["b"]]]]',
    ],
    [
      '- :::callout{#c1 kind="note" title="N"}\n  [x]: u\n  b\n  :::',
      'bullet_list[spaced list_item[paragraph[] callout[paragraph["[x]: u"] paragraph["b"]]]]',
    ],
    [
      "- a\n  > - [r]: /u\n- b [r]",
      'bullet_list[list_item[paragraph["a"] blockquote[bullet_list[list_item[paragraph[]]]]] list_item[paragraph["b " "r"(/u)]]]',
    ],
    [
      "[^1]: - a [r]\n\n      [r]: /u\n    - b",
      'footnote_definition[bullet_list[spaced list_item[paragraph["a " "r"(/u)]] list_item[paragraph["b"]]]]',
    ],
    [
      "[^1]: - a\n    - b [r]\n\n      [r]: /u",
      'footnote_definition[bullet_list[list_item[paragraph["a"]] list_item[paragraph["b " "r"(/u)]]]]',
    ],
    [
      "[^1]: - a [r]\n\n      [r]: /u\n    * b",
      'footnote_definition[bullet_list[spaced list_item[paragraph["a " "r"(/u)]]] bullet_list[list_item[paragraph["b"]]]]',
    ],
  ],
};

function drawn(node: ProseMirrorNode): string {
  const { attrs, text } = node;
  const { name } = node.type;
  if (text !== undefined) {
    const link = node.marks.find((mark) => mark.type.name === "link")?.attrs;
    const title = link?.title ? ` ${JSON.stringify(link.title)}` : "";
    return `${JSON.stringify(text)}${link === undefined ? "" : `(${link.href}${title})`}`;
  }
  if (name === "image") return `image(${attrs.src}${attrs.link ? ` ${attrs.link}` : ""})`;
  if (name === "html") return `html(${JSON.stringify(attrs.value)})`;
  const spaced = name === "list_item" && attrs.spread ? "spaced " : "";
  return `${spaced}${name}[${node.children.map(drawn).join(" ")}]`;
}

for (const [rule, texts] of Object.entries(STORED)) {
  const stored = texts.map(([markdown, blocks]) => [markdown, `doc[${blocks}]`]);

  test(`the headless engine reads what the server stores: ${rule}`, async () => {
    for (const readOnly of [false, true]) {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema, readOnly });
      expect(texts.map(([markdown]) => [markdown, drawn(engine.parseMarkdown(markdown))])).toEqual(
        stored
      );
    }
  });

  test(`the live editor loads what the server stores: ${rule}`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        const loaded = texts.map(([markdown]) => {
          handle.setMarkdown(markdown);
          return [markdown, drawn(view.state.doc)];
        });
        expect(loaded).toEqual(stored);
      },
      { blockSchema: serverBlockSchema }
    );
  });
}

test("a definition elsewhere in the document leaves the spacing of an item as it is", async () => {
  const { parseMarkdown } = await createHeadlessProof({
    blockSchema: serverBlockSchema,
    readOnly: true,
  });
  const item = "- a\n  <!-- c -->\n  b\n\n";
  const inline = drawn(parseMarkdown(`${item}[z](/u)`));
  expect(inline).toContain("bullet_list[list_item[");
  expect(drawn(parseMarkdown(`${item}[z][r]\n\n[r]: /u`))).toBe(inline);
});
