import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../src/document-json";
import { withoutLeafMarks } from "../src/editor/schema/leaf-marks";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

function withoutBlockIds(node: DocumentJSON): DocumentJSON {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return { ...node, attrs, content: node.content?.map(withoutBlockIds) };
}

function inlines(node: DocumentJSON): string[] {
  if (node.type === "paragraph") {
    return (node.content ?? []).map((child) =>
      [child.type, child.text ?? child.attrs?.value].filter((part) => part !== undefined).join(" ")
    );
  }
  return (node.content ?? []).flatMap(inlines);
}

function withHtml(node: DocumentJSON, value: string): DocumentJSON {
  const content = node.content ?? [];
  const at = content.findIndex((child) => child.type === "html");
  if (at === -1) return { ...node, content: content.map((child) => withHtml(child, value)) };
  const html = content[at];
  return {
    ...node,
    content: [...content.slice(0, at), { ...html, attrs: { ...html.attrs, value } }],
  };
}

const containers = {
  "at the top level": ["x", "x\\\n"],
  "in a bullet list item": ["x", "- x\\\n  "],
  "in a quote": ["x", "> x\\\n> "],
  "after a backslash at the top level": ["x\\", "x\\  \n"],
} as const;

const rows: readonly (readonly [after: string, where: keyof typeof containers, written: string])[] =
  [
    ["<i>a</i>", "at the top level", "x\\\n<i>a</i>\n"],
    ["<!-- c -->", "at the top level", "x\\\n    <!-- c -->\n"],
    ["<div>", "at the top level", "x\\\n    <div>\n"],
    ["<meta>", "at the top level", "x\\\n    <meta>\n"],
    ["<META>", "at the top level", "x\\\n    <META>\n"],
    ['<meta name="a">', "at the top level", 'x\\\n    <meta name="a">\n'],
    ["<i>a</i>", "in a bullet list item", "* x\\\n  <i>a</i>\n"],
    ["<!-- c -->", "in a bullet list item", "* x\\\n      <!-- c -->\n"],
    ["<div>", "in a bullet list item", "* x\\\n      <div>\n"],
    ["<meta>", "in a bullet list item", "* x\\\n      <meta>\n"],
    ["<i>a</i>", "in a quote", "> x\\\n> <i>a</i>\n"],
    ["<!-- c -->", "in a quote", "> x\\\n>     <!-- c -->\n"],
    ["<div>", "in a quote", "> x\\\n>     <div>\n"],
    ["<meta>", "in a quote", "> x\\\n>     <meta>\n"],
    ["<i>a</i>", "after a backslash at the top level", "x\\\\  \n<i>a</i>\n"],
    ["<!-- c -->", "after a backslash at the top level", "x\\\\  \n    <!-- c -->\n"],
    ["<div>", "after a backslash at the top level", "x\\\\  \n    <div>\n"],
    ["y", "after a backslash at the top level", "x\\\\  \ny\n"],
    ["<script/>", "at the top level", "x\\\n    <script/>\n"],
    ["<pre/>", "at the top level", "x\\\n    <pre/>\n"],
    ["<style/>", "at the top level", "x\\\n    <style/>\n"],
    ["<textarea/>", "at the top level", "x\\\n    <textarea/>\n"],
    ["<SCRIPT/>", "at the top level", "x\\\n    <SCRIPT/>\n"],
    ["<script/>", "in a bullet list item", "* x\\\n      <script/>\n"],
    ["<pre/>", "in a bullet list item", "* x\\\n      <pre/>\n"],
    ["<style/>", "in a bullet list item", "* x\\\n      <style/>\n"],
    ["<textarea/>", "in a bullet list item", "* x\\\n      <textarea/>\n"],
    ["<script/>", "in a quote", "> x\\\n>     <script/>\n"],
    ["<pre/>", "in a quote", "> x\\\n>     <pre/>\n"],
    ["<style/>", "in a quote", "> x\\\n>     <style/>\n"],
    ["<textarea/>", "in a quote", "> x\\\n>     <textarea/>\n"],
  ];

for (const [after, where, written] of rows) {
  test(`both writers keep a hard break before ${after} ${where}`, async () => {
    const engine = await createHeadlessProof();
    const [text, markdown] = containers[where];
    const html = after.startsWith("<");
    const read = engine
      .parseMarkdown(`${markdown}${html ? "<i>a</i>" : after}\n`)
      .toJSON() as DocumentJSON;
    expect(inlines(read)).toEqual([
      `text ${text}`,
      "hardbreak",
      ...(html ? ["html <i>", "text a", "html </i>"] : [`text ${after}`]),
    ]);
    const tree = html && after !== "<i>a</i>" ? withHtml(read, after) : read;
    const doc = engine.schema.nodeFromJSON(tree);

    const headless = engine.serializeMarkdown(doc);
    expect(headless).toBe(written);
    let live: string | undefined;
    await withMarksEditor(
      "",
      ({ handle }) => {
        handle.setDocumentJSON(doc.toJSON());
        live = handle.getMarkdown();
      },
      { proofMarks: false }
    );
    expect(live).toBe(written);

    expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
      withoutBlockIds(tree)
    );
  });
}

const markedRows: readonly (readonly [mark: DocumentMarkJSON, html: string, written: string])[] = [
  [{ type: "emphasis" }, '<meta\ta="b">', '*x\\\n<meta\ta="b">*\n'],
  [{ type: "strong" }, '<meta\ta="b">', '**x\\\n<meta\ta="b">**\n'],
  [{ type: "strike_through" }, '<meta\ta="b">', '~~x\\\n<meta\ta="b">~~\n'],
  [
    { type: "link", attrs: { href: "https://a.b" } },
    '<meta\ta="b">',
    '[x\\\n<meta\ta="b">](https://a.b)\n',
  ],
  [{ type: "emphasis" }, "<div>", "*x\\\n    <div>*\n"],
];

for (const [mark, html, written] of markedRows) {
  test(`both writers keep a hard break before ${JSON.stringify(html)} under ${mark.type}`, async () => {
    const engine = await createHeadlessProof();
    const tree: DocumentJSON = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: "x", marks: [mark] },
            { type: "hardbreak", marks: [mark] },
            { type: "html", attrs: { value: html }, marks: [mark] },
          ],
        },
      ],
    };
    const doc = documentFromJSON(engine.schema, tree);

    expect(engine.serializeMarkdown(doc)).toBe(written);
    let live: string | undefined;
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        const { state } = view;
        const content = documentFromJSON(state.schema, tree).content;
        view.dispatch(state.tr.replaceWith(0, state.doc.content.size, content));
        live = handle.getMarkdown();
      },
      { proofMarks: false }
    );
    expect(live).toBe(written);

    expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
      withoutBlockIds(withoutLeafMarks(doc).toJSON() as DocumentJSON)
    );
  });
}

function withParagraph(
  node: DocumentJSON,
  map: (content: readonly DocumentJSON[]) => DocumentJSON[]
): DocumentJSON {
  if (node.type === "paragraph") return { ...node, content: map(node.content ?? []) };
  const [first, ...rest] = node.content ?? [];
  if (first === undefined) throw new Error(`the ${node.type} holds no paragraph`);
  return { ...node, content: [withParagraph(first, map), ...rest] };
}

function rowTree(
  engine: HeadlessProofEditor,
  where: keyof typeof containers,
  content: readonly DocumentJSON[]
): DocumentJSON {
  const read = engine.parseMarkdown(`${containers[where][1]}<i>a</i>\n`).toJSON() as DocumentJSON;
  return withParagraph(read, () => [...content]);
}

function writtenIn(where: keyof typeof containers, markdown: string): string {
  const lines = markdown.slice(0, -1).split("\n");
  if (where === "in a bullet list item") {
    return `${lines.map((line, index) => (index === 0 ? "* " : "  ") + line).join("\n")}\n`;
  }
  if (where === "in a quote") return `${lines.map((line) => `> ${line}`).join("\n")}\n`;
  return markdown;
}

async function bothWritings(
  engine: HeadlessProofEditor,
  tree: DocumentJSON
): Promise<readonly [headless: string, live: string | undefined]> {
  const headless = engine.serializeMarkdown(documentFromJSON(engine.schema, tree));
  let live: string | undefined;
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      const { state } = view;
      const content = documentFromJSON(state.schema, tree).content;
      view.dispatch(state.tr.replaceWith(0, state.doc.content.size, content));
      live = handle.getMarkdown();
    },
    { proofMarks: false }
  );
  return [headless, live];
}

const marks: readonly (readonly [mark: DocumentMarkJSON, a: string])[] = [
  [{ type: "emphasis" }, "*a*"],
  [{ type: "strong" }, "**a**"],
  [{ type: "strike_through" }, "~~a~~"],
  [{ type: "link", attrs: { href: "u" } }, "[a](u)"],
  [{ type: "inlineCode" }, "`a`"],
];

const delimiterHtml = '<span a="b\n|-|-|\nc">';

const breakNode: DocumentJSON = { type: "hardbreak" };
const textNode = (text: string, mark?: DocumentMarkJSON): DocumentJSON =>
  mark === undefined ? { type: "text", text } : { type: "text", text, marks: [mark] };
const htmlNode = (value: string, mark?: DocumentMarkJSON): DocumentJSON =>
  mark === undefined
    ? { type: "html", attrs: { value } }
    : { type: "html", attrs: { value }, marks: [mark] };

const markRows: (readonly [
  name: string,
  content: readonly DocumentJSON[],
  written: string,
  read: string,
  live?: string,
])[] = [];
for (const [mark, a] of marks) {
  markRows.push(
    [
      `after ${mark.type} on a head row of two cells`,
      [textNode("x"), breakNode, textNode("a", mark), textNode(" | b "), htmlNode(delimiterHtml)],
      `x\\\n${a} | b <span a="b\n    |-|-|\nc">\n`,
      '<span a="b\n |-|-|\nc">',
    ],
    [
      `after ${mark.type} on a head row of one cell`,
      [textNode("x"), breakNode, textNode("a", mark), textNode(" b "), htmlNode(delimiterHtml)],
      `x\\\n${a} b <span a="b\n|-|-|\nc">\n`,
      delimiterHtml,
    ]
  );
}
markRows.push(
  [
    "after a pipe written as it is",
    [textNode("x"), breakNode, textNode("a | b "), htmlNode(delimiterHtml)],
    'x\\\na | b <span a="b\n    |-|-|\nc">\n',
    '<span a="b\n |-|-|\nc">',
  ],
  [
    "after a pipe opening the line, on a head row of one cell",
    [textNode("x"), breakNode, textNode("| b "), htmlNode(delimiterHtml)],
    'x\\\n\\| b <span a="b\n|-|-|\nc">\n',
    delimiterHtml,
    'x\\\n| b <span a="b\n|-|-|\nc">\n',
  ],
  [
    "after a pipe opening the line, on a head row of two cells",
    [textNode("x"), breakNode, textNode("| a | b "), htmlNode(delimiterHtml)],
    'x\\\n\\| a | b <span a="b\n    |-|-|\nc">\n',
    '<span a="b\n |-|-|\nc">',
    'x\\\n| a | b <span a="b\n    |-|-|\nc">\n',
  ]
);
for (const [mark, a] of marks.filter(([mark]) => mark.type !== "inlineCode")) {
  const [open, close] = a.split("a");
  markRows.push(
    [
      `in ${mark.type} after a head row's text of two cells`,
      [textNode("x"), breakNode, textNode("a | b "), htmlNode(delimiterHtml, mark)],
      `x\\\na | b ${open}<span a="b\n    |-|-|\nc">${close}\n`,
      '<span a="b\n |-|-|\nc">',
    ],
    [
      `in ${mark.type} after a head row's text of one cell`,
      [textNode("x"), breakNode, textNode("a "), htmlNode(delimiterHtml, mark)],
      `x\\\na ${open}<span a="b\n    |-|-|\nc">${close}\n`,
      '<span a="b\n |-|-|\nc">',
    ],
    [
      `in ${mark.type} over the hard break`,
      [
        textNode("x", mark),
        { ...breakNode, marks: [mark] },
        htmlNode('<span a="|b|\n|-|-|\nc">', mark),
      ],
      `${open}x\\\n<span a="|b|\n    |-|-|\nc">${close}\n`,
      '<span a="|b|\n |-|-|\nc">',
    ]
  );
}

for (const [name, content, written, read, liveWritten = written] of markRows) {
  for (const where of ["at the top level", "in a bullet list item", "in a quote"] as const) {
    test(`both writers judge a delimiter row in HTML on a hard break's line ${name} ${where}`, async () => {
      const engine = await createHeadlessProof();
      const tree = rowTree(engine, where, content);
      const [headless, live] = await bothWritings(engine, tree);
      expect(headless).toBe(writtenIn(where, written));
      expect(live).toBe(writtenIn(where, liveWritten));
      const wanted = withoutBlockIds(
        withoutLeafMarks(
          documentFromJSON(engine.schema, withHtml(tree, read))
        ).toJSON() as DocumentJSON
      );
      for (const markdown of new Set([written, liveWritten])) {
        expect(
          withoutBlockIds(engine.parseMarkdown(writtenIn(where, markdown)).toJSON() as DocumentJSON)
        ).toEqual(wanted);
      }
    });
  }
}

for (const [mark, a] of marks) {
  for (const after of [" | b ", " b "]) {
    for (const where of ["in a bullet list item", "in a quote"] as const) {
      test(`the engine reads Go's writing of a delimiter row in HTML after ${mark.type} and ${JSON.stringify(after)} ${where}`, async () => {
        const engine = await createHeadlessProof();
        const tree = rowTree(engine, where, [
          textNode("x"),
          breakNode,
          textNode("a", mark),
          textNode(after),
          htmlNode(delimiterHtml),
        ]);
        const markdown = `${containers[where][1]}${a}${after}<span a="b\n|-|-|\nc">\n`;
        expect(withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON)).toEqual(
          withoutBlockIds(documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON)
        );
      });
    }
  }
}

const offBreakRows: readonly (readonly [
  name: string,
  content: readonly DocumentJSON[],
  written: string,
])[] = [
  ["after text", [textNode("x "), htmlNode('<span a="\nfoo \n">')], 'x <span a="\nfoo \n">\n'],
  [
    "after a soft line break",
    [
      textNode("x"),
      { type: "hardbreak", attrs: { isInline: true } },
      htmlNode('<span a="\n  foo\n">'),
    ],
    'x <span a="\n  foo\n">\n',
  ],
  [
    "after a line feed in text",
    [textNode("x\n"), htmlNode('<span a="\n  foo\n">')],
    'x <span a="\n  foo\n">\n',
  ],
  [
    "after a hard break and inline code holding a line feed",
    [
      textNode("x"),
      breakNode,
      textNode("a\nb", { type: "inlineCode" }),
      htmlNode('<span a="\n-- \n">'),
    ],
    'x\\\n`a\nb`<span a="\n-- \n">\n',
  ],
  [
    "in emphasis after a hard break and inline code whose line feed remark writes as a space",
    [
      textNode("x"),
      breakNode,
      textNode("a\n# b", { type: "inlineCode" }),
      htmlNode('<span a="\n-- \n">', { type: "emphasis" }),
    ],
    'x\\\n`a # b`*<span a="\n-- \n">*\n',
  ],
];

for (const [name, content, written] of offBreakRows) {
  for (const where of ["at the top level", "in a bullet list item", "in a quote"] as const) {
    test(`both writers write inline HTML ${name} as it is ${where}`, async () => {
      const engine = await createHeadlessProof();
      const markdown = writtenIn(where, written);
      const [headless, live] = await bothWritings(engine, rowTree(engine, where, content));
      expect(headless).toBe(markdown);
      expect(live).toBe(markdown);
    });
  }
}

const setextRows: readonly (readonly [
  level: 1 | 2,
  html: string,
  written: string,
  read: string,
  goWritten: string,
])[] = [
  [1, "<div>", "x\\\n    <div>\n=========\n", "<div>", "x\\\n    <div>\n===\n"],
  [
    1,
    '<span a="\n- y\n">',
    'x\\\n<span a="\n    - y\n">\n==\n',
    '<span a="\n - y\n">',
    'x\\\n<span a="\n    - y\n">\n===\n',
  ],
  [
    1,
    '<meta\ta="b">',
    'x\\\n    <meta\ta="b">\n================\n',
    '<meta\ta="b">',
    'x\\\n    <meta\ta="b">\n===\n',
  ],
  [2, "<div>", "x\\\n    <div>\n---------\n", "<div>", "x\\\n    <div>\n---\n"],
  [
    2,
    '<span a="\n- y\n">',
    'x\\\n<span a="\n    - y\n">\n--\n',
    '<span a="\n - y\n">',
    'x\\\n<span a="\n    - y\n">\n---\n',
  ],
  [
    2,
    '<meta\ta="b">',
    'x\\\n    <meta\ta="b">\n----------------\n',
    '<meta\ta="b">',
    'x\\\n    <meta\ta="b">\n---\n',
  ],
];

for (const [level, html, written, read, goWritten] of setextRows) {
  test(`both writers keep a hard break before ${JSON.stringify(html)} in a heading of level ${level} as in a paragraph`, async () => {
    const engine = await createHeadlessProof();
    const heading = (value: string): DocumentJSON => ({
      type: "doc",
      content: [
        { type: "heading", attrs: { level }, content: [textNode("x"), breakNode, htmlNode(value)] },
      ],
    });
    expect(await bothWritings(engine, heading(html))).toEqual([written, written]);
    const wanted = withoutBlockIds(
      documentFromJSON(engine.schema, heading(read)).toJSON() as DocumentJSON
    );
    for (const markdown of [written, goWritten]) {
      expect(withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON)).toEqual(
        wanted
      );
    }
  });
}

const blockHtml = ["<div>", '<span a="\n- y\n">'] as const;

const blockRows: readonly (readonly [
  name: string,
  block: (content: DocumentJSON[]) => DocumentJSON,
  written: readonly [div: string, span: string],
])[] = [
  [
    "a heading of level 3",
    (content) => ({ type: "heading", attrs: { level: 3 }, content }),
    ["### x <div>\n", '### x <span a="\n- y\n">\n'],
  ],
  [
    "a heading of level 3 in a quote",
    (content) => ({
      type: "blockquote",
      content: [{ type: "heading", attrs: { level: 3 }, content }],
    }),
    ["> ### x <div>\n", '> ### x <span a="\n> - y\n> ">\n'],
  ],
  [
    "a table cell",
    (content) => ({
      type: "table",
      content: [
        {
          type: "table_header_row",
          content: [
            {
              type: "table_header",
              attrs: { alignment: null },
              content: [{ type: "paragraph", content: [textNode("a")] }],
            },
          ],
        },
        {
          type: "table_row",
          content: [
            {
              type: "table_cell",
              attrs: { alignment: null },
              content: [{ type: "paragraph", content }],
            },
          ],
        },
      ],
    }),
    [
      "| a       |\n| ------- |\n| x <div> |\n",
      '| a                  |\n| ------------------ |\n| x <span a="\n- y\n"> |\n',
    ],
  ],
];

for (const [name, block, written] of blockRows) {
  for (const [index, html] of blockHtml.entries()) {
    test(`both writers write ${JSON.stringify(html)} after a hard break in ${name} as it is`, async () => {
      const engine = await createHeadlessProof();
      const tree: DocumentJSON = {
        type: "doc",
        content: [block([textNode("x"), breakNode, htmlNode(html)])],
      };
      expect(await bothWritings(engine, tree)).toEqual([written[index], written[index]]);
    });
  }
}

type GridNodes = readonly DocumentJSON[];

type Grid = {
  readonly containers: readonly { readonly name: string; readonly tree: DocumentJSON }[];
  readonly html: DocumentJSON;
  readonly endings: readonly {
    readonly name: string;
    readonly after: GridNodes;
    readonly read?: GridNodes;
    readonly editorRead?: GridNodes;
  }[];
  readonly values: readonly {
    readonly html: string;
    readonly ending?: number;
    readonly markdown: readonly string[];
    readonly editor?: readonly string[];
    readonly engineHTML?: GridHTML;
    readonly editorEngineHTML?: GridHTML;
    readonly asHeld?: true | readonly boolean[];
    readonly fixedPoint?: true;
  }[];
};

type GridHTML = string | readonly string[];

type GridRow = {
  readonly name: string;
  readonly bulleted: boolean;
  readonly tree: DocumentJSON;
  readonly markdown: string;
  readonly read: DocumentJSON;
  readonly editor: string;
  readonly editorRead: DocumentJSON;
  readonly fixedPoint: boolean;
  readonly asHeld: boolean;
};

const {
  containers: gridContainers,
  html: gridHtml,
  endings: gridEndings,
  values: gridValues,
}: Grid = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/hard-break-before-html-grid.json",
      import.meta.url
    ),
    "utf8"
  )
);
const grid: readonly GridRow[] = gridValues.flatMap((value) => {
  const ending = gridEndings[value.ending ?? 0];
  if (ending === undefined) throw new Error(`the grid holds no ending ${value.ending}`);
  const html = { ...gridHtml, attrs: { ...gridHtml.attrs, value: value.html } };
  const withValue = (nodes: GridNodes, reading = html): GridNodes =>
    nodes.map((node) => (node.type === "html" ? reading : node));
  const after = withValue(ending.after);
  return gridContainers.map((container, index) => {
    const markdown = value.markdown[index] ?? "";
    const engine =
      (typeof value.engineHTML === "string" ? value.engineHTML : value.engineHTML?.[index]) ??
      value.html;
    const editorEngine =
      (typeof value.editorEngineHTML === "string"
        ? value.editorEngineHTML
        : value.editorEngineHTML?.[index]) ?? engine;
    const engineHtml = { ...html, attrs: { ...html.attrs, value: engine } };
    const editorEngineHtml = { ...html, attrs: { ...html.attrs, value: editorEngine } };
    const read = withValue(ending.read ?? ending.after, engineHtml);
    const editorRead = withValue(
      ending.editorRead ?? ending.read ?? ending.after,
      editorEngineHtml
    );
    const held =
      typeof value.asHeld === "object" ? value.asHeld[index] === true : value.asHeld === true;
    return {
      name: `${JSON.stringify(value.html)} ${ending.name === "" ? "" : `${ending.name} `}${container.name}`,
      bulleted: container.name === "in a bullet list item",
      tree: withParagraph(container.tree, (content) => [...content, html, ...after]),
      markdown,
      read: withParagraph(container.tree, (content) => [...content, engineHtml, ...read]),
      editor: value.editor?.[index] ?? markdown,
      editorRead: withParagraph(container.tree, (content) => [
        ...content,
        editorEngineHtml,
        ...editorRead,
      ]),
      fixedPoint: value.fixedPoint === true && !held,
      asHeld: held,
    };
  });
});

const GRID_CHUNK = 500;

describe("Go's grid", () => {
  let engine: HeadlessProofEditor;
  beforeAll(async () => {
    engine = await createHeadlessProof();
  });

  test("holds every row Go's test writes", () => {
    expect(grid.length).toBeGreaterThanOrEqual(11000);
  });

  for (let start = 0; start < grid.length; start += GRID_CHUNK) {
    const rows = grid.slice(start, start + GRID_CHUNK);
    test(`both writers write rows ${start + 1} to ${start + rows.length} as Go's test says, and the engine reads that back`, async () => {
      const mismatches: string[] = [];
      await withMarksEditor(
        "",
        ({ handle: live }) => {
          for (const row of rows) {
            const written = row.bulleted ? `*${row.editor.slice(1)}` : row.editor;
            const tree = documentFromJSON(engine.schema, row.tree);
            live.setDocumentJSON(row.tree);
            for (const [writer, markdown] of [
              ["the headless engine", engine.serializeMarkdown(tree)],
              ["the live editor", live.getMarkdown()],
            ] as const) {
              if (markdown !== written) {
                mismatches.push(
                  `${row.name}: ${writer} writes ${JSON.stringify(markdown)}, want ${JSON.stringify(written)}`
                );
              }
              if (row.fixedPoint) {
                const reread = engine.parseMarkdown(markdown);
                let again: string;
                if (writer === "the headless engine") {
                  again = engine.serializeMarkdown(reread);
                } else {
                  live.setDocumentJSON(reread.toJSON() as DocumentJSON);
                  again = live.getMarkdown();
                  live.setDocumentJSON(row.tree);
                }
                if (again !== markdown) {
                  mismatches.push(
                    `${row.name}: ${writer}'s second output is ${JSON.stringify(again)}, first ${JSON.stringify(markdown)}`
                  );
                }
              }
            }
            const readings: (readonly [markdown: string, want: DocumentJSON])[] = [];
            if (!row.asHeld) readings.push([row.markdown, row.read]);
            if (!row.asHeld && row.editor !== row.markdown)
              readings.push([written, row.editorRead]);
            for (const [markdown, want] of readings) {
              const read = withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON);
              const wanted = documentFromJSON(engine.schema, want).toJSON() as DocumentJSON;
              if (!Bun.deepEquals(read, withoutBlockIds(wanted))) {
                mismatches.push(
                  `${row.name}: the engine reads ${JSON.stringify(markdown)} as ${JSON.stringify(read)}`
                );
              }
            }
          }
        },
        { proofMarks: false }
      );
      expect(mismatches).toEqual([]);
    });
  }
});
