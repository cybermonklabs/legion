import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../document-json.js";
import { createHeadlessProof } from "../lib-headless.js";
import { test } from "./harness.js";

function assert(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Error(message);
}

const engine = await createHeadlessProof();

function link(href: string, title: string | null = null): DocumentMarkJSON {
  return { type: "link", attrs: { href, title } };
}

function linked(text: string, href: string, title: string | null = null): DocumentJSON {
  return { type: "text", text, marks: [link(href, title)] };
}

function paragraph(inline: DocumentJSON): DocumentJSON {
  return {
    type: "doc",
    content: [{ type: "paragraph", content: [{ type: "text", text: "see " }, inline] }],
  };
}

const cellAttrs = { colspan: 1, rowspan: 1, colwidth: null, alignment: "none" };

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

type Row = { readonly name: string; readonly tree: ProseMirrorNode };

function row(context: keyof typeof contexts, address: string, text = address): Row {
  return {
    name: `autolink-backslash: ${context} ${address}`,
    tree: documentFromJSON(engine.schema, contexts[context](linked(text, address))),
  };
}

const addresses = [
  "https://x.y/a\\",
  "https://x.y/a\\b",
  "https://x.y/a\\\\b",
  "https://x.y/a\\*b",
  "https://x.y/a",
] as const;

const unbracketedMail = [
  "root@my_host.internal",
  "a@-b.c",
  "a@b-.c",
  "a@b.c-",
  `a@${"b".repeat(64)}.c`,
  "\u00e9@b.c",
  "a",
] as const;

const rows: readonly Row[] = [
  ...(["paragraph", "table"] as const).flatMap((context) => [
    ...addresses.map((address) => row(context, address)),
    ...unbracketedMail.map((text) => row(context, `mailto:${text}`, text)),
    row(context, `${"s".repeat(33)}:a`),
  ]),
  row("table", "https://x.y/a|b"),
];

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
    "an email autolink whose host part has 63 characters",
    linked(`a_b@${"b".repeat(61)}-c.d`, `mailto:a_b@${"b".repeat(61)}-c.d`),
    `see <a_b@${"b".repeat(61)}-c.d>\n`,
  ],
  [
    "an address whose scheme has 32 characters",
    linked(`${"s".repeat(32)}:a`, `${"s".repeat(32)}:a`),
    `see <${"s".repeat(32)}:a>\n`,
  ],
  [
    "a mail address written out with its scheme",
    linked("mailto:root@my_host.internal", "mailto:root@my_host.internal"),
    "see <mailto:root@my_host.internal>\n",
  ],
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
      if (mark.attrs.title) entry += ` titled ${JSON.stringify(mark.attrs.title)}`;
    }
    content.push(entry);
  };
  walk(doc, "");
  return content;
}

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
