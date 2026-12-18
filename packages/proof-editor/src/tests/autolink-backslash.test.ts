/**
 * A link whose text is its own address, as the headless engine writes it and reads it back.
 *
 * CommonMark reads no escape inside an autolink `<…>`, so a writer that escapes a backslash there
 * writes another address, and a pipe written bare in a table cell ends the cell. The rows are the
 * addresses `https://x.y/a\` (a backslash at its end), `https://x.y/a\b` (a backslash before a
 * letter), `https://x.y/a\\b` (two backslashes before a letter), `https://x.y/a\*b` (a backslash
 * before ASCII punctuation) and the control `https://x.y/a`, each in a paragraph after the text
 * `see ` and alone in a one-column table's body cell, and `https://x.y/a|b` alone in that cell.
 * The headless writer's writing of each row must read back as the row, and its writing of that
 * reading must be its first writing byte for byte.
 *
 * Go's Render writes the same rows: `TestRenderAutolinkBackslash`, in
 * packages/envoy/internal/dispatch/pmdoc, asks the engine's reading of each of its writings as a
 * `named-markdown` question under the row's name, so testdata/engine-answers.json holds that
 * writing. The engine must read each back as the row, and the headless writer must write that
 * reading with the bytes it writes for the row.
 *
 * The byte controls pin the bytes the headless writer writes for links that a change to the
 * autolink's writing must leave as they are. A self-test row holds the read-back assertion to
 * rejecting a doubled backslash.
 */

import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../document-json.js";
import { createHeadlessProof } from "../lib-headless.js";
import { test } from "./harness.js";

function assert(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Error(message);
}

const engine = await createHeadlessProof();

/** A link mark to `href`, titled `title` where it is not null. */
function link(href: string, title: string | null = null): DocumentMarkJSON {
  return { type: "link", attrs: { href, title } };
}

/** The text `text` under a link to `href`, titled `title` where it is not null. */
function linked(text: string, href: string, title: string | null = null): DocumentJSON {
  return { type: "text", text, marks: [link(href, title)] };
}

/** A document of one paragraph: the text `see ` and then `inline`. */
function paragraph(inline: DocumentJSON): DocumentJSON {
  return {
    type: "doc",
    content: [{ type: "paragraph", content: [{ type: "text", text: "see " }, inline] }],
  };
}

const cellAttrs = { colspan: 1, rowspan: 1, colwidth: null, alignment: "none" };

/** A document of a one-column table: a header cell holding the text `h`, and one body cell
 *  holding only `inline`. */
function table(inline: DocumentJSON): DocumentJSON {
  const cell = (type: string, content: DocumentJSON): DocumentJSON => ({
    type,
    attrs: cellAttrs,
    content: [{ type: "paragraph", content: [content] }],
  });
  return {
    type: "doc",
    content: [
      {
        type: "table",
        content: [
          {
            type: "table_header_row",
            content: [cell("table_header", { type: "text", text: "h" })],
          },
          { type: "table_row", content: [cell("table_cell", inline)] },
        ],
      },
    ],
  };
}

const contexts = { paragraph, table } as const;

/** A row: its name, as `TestRenderAutolinkBackslash` names it, and its tree. */
type Row = { readonly name: string; readonly tree: ProseMirrorNode };

/** The row of a link whose text is its own address `address`, in `context`. */
function row(context: keyof typeof contexts, address: string): Row {
  return {
    name: `autolink-backslash: ${context} ${address}`,
    tree: documentFromJSON(engine.schema, contexts[context](linked(address, address))),
  };
}

const addresses = [
  "https://x.y/a\\",
  "https://x.y/a\\b",
  "https://x.y/a\\\\b",
  "https://x.y/a\\*b",
  "https://x.y/a",
] as const;

const rows: readonly Row[] = [
  ...(["paragraph", "table"] as const).flatMap((context) =>
    addresses.map((address) => row(context, address))
  ),
  row("table", "https://x.y/a|b"),
];

/** Each byte control: its name, the link after the text `see ` in a paragraph, and the bytes the
 *  headless writer writes for it. */
const controls: readonly (readonly [name: string, inline: DocumentJSON, written: string])[] = [
  [
    "a link with a title",
    linked("https://x.y/a", "https://x.y/a", "t"),
    'see [https://x.y/a](https://x.y/a "t")\n',
  ],
  [
    "a link whose text is not its address",
    linked("x", "https://x.y/a"),
    "see [x](https://x.y/a)\n",
  ],
  [
    "an autolink inside strong",
    { type: "text", text: "https://x.y/a", marks: [{ type: "strong" }, link("https://x.y/a")] },
    "see [**https://x.y/a**](https://x.y/a)\n",
  ],
  ["an email autolink", linked("a@x.y", "mailto:a@x.y"), "see <a@x.y>\n"],
  [
    "an address holding a space",
    linked("https://x.y/a b", "https://x.y/a b"),
    "see [https://x.y/a b](<https://x.y/a b>)\n",
  ],
  [
    "an address holding <",
    linked("https://x.y/a<b", "https://x.y/a<b"),
    "see [https://x.y/a\\<b](https://x.y/a<b)\n",
  ],
  [
    "an address holding >",
    linked("https://x.y/a>b", "https://x.y/a>b"),
    "see [https://x.y/a>b](https://x.y/a>b)\n",
  ],
  [
    "an address whose scheme holds a digit",
    linked("h2:abc", "h2:abc"),
    "see [h2\\:abc](h2\\:abc)\n",
  ],
  [
    "an address holding | in a paragraph",
    linked("https://x.y/a|b", "https://x.y/a|b"),
    "see <https://x.y/a|b>\n",
  ],
];

/** Go's writing of each row, by the row's name: the input of each `named-markdown` question is
 *  the JSON of the row's name and that writing. A name the fixture holds twice fails the file, so
 *  no row is checked against only the last of its writings. */
const goWritings = new Map<string, string>();
for (const { kind, input } of JSON.parse(
  readFileSync(
    new URL("../../../envoy/internal/dispatch/pmdoc/testdata/engine-answers.json", import.meta.url),
    "utf8"
  )
) as readonly { readonly kind: string; readonly input: string }[]) {
  if (kind !== "named-markdown") continue;
  const { name, markdown } = JSON.parse(input) as { name: string; markdown: string };
  if (goWritings.has(name)) {
    throw new Error(
      `testdata/engine-answers.json holds two named-markdown questions for ${name}: ${JSON.stringify(goWritings.get(name))} and ${JSON.stringify(markdown)}`
    );
  }
  goWritings.set(name, markdown);
}

/** The content the read-back assertion compares, one entry for each node of `doc` in document
 *  order: each block as the types of the blocks from the document down to it, so a paragraph and
 *  a table cell's paragraph differ, and each inline node as its type, a text node's text, and each
 *  mark on it, a link with its href and title. */
function contentOf(doc: ProseMirrorNode): string[] {
  const content: string[] = [];
  const walk = (node: ProseMirrorNode, path: string): void => {
    if (!node.isInline) {
      const blocks = path === "" ? node.type.name : `${path} > ${node.type.name}`;
      content.push(`block ${blocks}`);
      node.forEach((child) => {
        walk(child, blocks);
      });
      return;
    }
    let entry = node.type.name;
    if (node.isText) entry += ` ${JSON.stringify(node.text)}`;
    for (const mark of node.marks) {
      if (mark.type.name !== "link") {
        entry += ` ${mark.type.name}`;
        continue;
      }
      entry += ` linked to ${JSON.stringify(mark.attrs.href)}`;
      // A null title and an empty one both write a link with no title.
      if (mark.attrs.title) entry += ` titled ${JSON.stringify(mark.attrs.title)}`;
    }
    content.push(entry);
  };
  walk(doc, "");
  return content;
}

/** The read-back assertion: the first difference between `tree`'s content and `reading`'s
 *  (`contentOf`), or nothing where there is none. Block ids and other attributes are not
 *  compared. */
function readsBack(tree: ProseMirrorNode, reading: ProseMirrorNode): string | undefined {
  const want = contentOf(tree);
  const got = contentOf(reading);
  for (let index = 0; index < Math.max(want.length, got.length); index += 1) {
    const wanted = want[index] ?? "nothing";
    const read = got[index] ?? "nothing";
    if (wanted !== read) {
      return `the reading has ${read} where the tree has ${wanted} (the reading: ${got.join(", ")}; the tree: ${want.join(", ")})`;
    }
  }
  return undefined;
}

console.log("\n=== Autolink backslash ===");

await test("self-test: the read-back assertion rejects the reading of see <https://x.y/a\\\\> for the address https://x.y/a\\", () => {
  const { tree } = row("paragraph", "https://x.y/a\\");
  const own = readsBack(tree, tree);
  assert(own === undefined, `the read-back assertion rejects the row's own tree: ${own}`);
  const doubled = "see <https://x.y/a\\\\>\n";
  const reading = engine.parseMarkdown(doubled);
  assert(
    readsBack(tree, reading) !== undefined,
    `the read-back assertion takes the engine's reading of ${JSON.stringify(doubled)}, ${contentOf(reading).join(", ")}, for the link to https://x.y/a\\`
  );
});

for (const { name, tree } of rows) {
  await test(`${name}: the headless writer's writing reads back as the row and is written again as itself`, () => {
    const first = engine.serializeMarkdown(tree);
    const reading = engine.parseMarkdown(first);
    const problems: string[] = [];
    const differs = readsBack(tree, reading);
    if (differs !== undefined) {
      problems.push(
        `it writes the row as ${JSON.stringify(first)}, which does not read back as the row: ${differs}`
      );
    }
    const second = engine.serializeMarkdown(reading);
    if (second !== first) {
      problems.push(
        `it writes its reading of ${JSON.stringify(first)} as ${JSON.stringify(second)}`
      );
    }
    assert(problems.length === 0, problems.join("; "));
  });
}

for (const { name, tree } of rows) {
  await test(`${name}: the engine reads Go's writing back as the row, and the headless writer writes that reading as the row`, () => {
    const markdown = goWritings.get(name);
    assert(
      markdown !== undefined,
      `testdata/engine-answers.json holds no named-markdown question for ${name}`
    );
    const reading = engine.parseMarkdown(markdown);
    const problems: string[] = [];
    const differs = readsBack(tree, reading);
    if (differs !== undefined) {
      problems.push(
        `Go writes the row as ${JSON.stringify(markdown)}, which does not read back as the row: ${differs}`
      );
    }
    const written = engine.serializeMarkdown(reading);
    const wanted = engine.serializeMarkdown(tree);
    if (written !== wanted) {
      problems.push(
        `the headless writer writes the reading of Go's ${JSON.stringify(markdown)} as ${JSON.stringify(written)}, and the row as ${JSON.stringify(wanted)}`
      );
    }
    assert(problems.length === 0, problems.join("; "));
  });
}

for (const [name, inline, written] of controls) {
  await test(`byte control: ${name}`, () => {
    const got = engine.serializeMarkdown(documentFromJSON(engine.schema, paragraph(inline)));
    assert(
      got === written,
      `the headless writer writes ${name} as ${JSON.stringify(got)}, want ${JSON.stringify(written)}`
    );
  });
}
