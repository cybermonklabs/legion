/**
 * Whether an HTML atom is a block of HTML, read in the live editor's own engine
 * (src/html-flow-reading.ts). Each row builds a real editor as Dispatch's margin does, takes the
 * remark processor, schema and writer the editor built, and classifies an HTML-only paragraph of
 * the editor's own document. The expected values are hand-derived from CommonMark's HTML block
 * kinds: kinds 1-5 end at the line holding their closing delimiter (an unclosed one takes every
 * later line ending of its container), kinds 6 and 7 at a blank line or the container's end.
 */

import { expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { ParserState, SerializerState } from "@milkdown/transformer";
import * as Y from "yjs";
import type { DocumentJSON } from "../src/document-json";
import {
  classifyHtmlOccurrence,
  type HtmlReadingContext,
  readHtmlOccurrences,
} from "../src/html-flow-reading";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

/** Runs `run` in a live editor over `seed`, with the parse's remark processor and schema and the
 *  editor's own serializer, read from what Milkdown built them with as the editor booted. */
async function withFlowEditor(
  seed: string | Y.Doc,
  run: (editor: MarksEditor, context: HtmlReadingContext) => void | Promise<void>
): Promise<void> {
  const parsers = spyOn(ParserState, "create");
  const serializers = spyOn(SerializerState, "create");
  try {
    await withMarksEditor(
      seed,
      async (editor) => {
        const { schema } = editor.view.state;
        const parser = parsers.mock.calls.find(([built]) => built === schema);
        const writer = serializers.mock.results.find(
          (_, index) => serializers.mock.calls[index]?.[0] === schema
        );
        const serialize: HtmlReadingContext["serialize"] | undefined =
          writer?.type === "return" ? writer.value : undefined;
        if (parser === undefined || serialize === undefined) {
          throw new Error("the live editor built no parser or serializer over its schema");
        }
        await run(editor, { remark: parser[1], schema, serialize });
      },
      { blockSchema: serverBlockSchema }
    );
  } finally {
    parsers.mockRestore();
    serializers.mockRestore();
  }
}

/** Each paragraph of `doc` holding one HTML atom, in document order. */
function candidates(doc: ProseMirrorNode): { paragraphPos: number; value: string }[] {
  const found: { paragraphPos: number; value: string }[] = [];
  doc.descendants((node, pos) => {
    if (
      node.type.name === "paragraph" &&
      node.childCount === 1 &&
      node.firstChild?.type.name === "html"
    ) {
      found.push({ paragraphPos: pos, value: String(node.firstChild.attrs.value) });
    }
  });
  return found;
}

function only(doc: ProseMirrorNode): { paragraphPos: number; value: string } {
  const [first, ...rest] = candidates(doc);
  if (first === undefined || rest.length > 0)
    throw new Error("expected exactly one HTML-only paragraph");
  return first;
}

/** Records what classification must leave alone: the document object, its Markdown and JSON
 *  (block ids among them), both undo depths, and the Yjs updates written meanwhile. */
function untouched({ handle, view, ydoc, depths }: MarksEditor): () => void {
  const doc = view.state.doc;
  const markdown = handle.getMarkdown();
  const json = doc.toJSON();
  const history = depths();
  let updates = 0;
  const count = () => {
    updates++;
  };
  ydoc.on("update", count);
  return () => {
    ydoc.off("update", count);
    expect(updates, "classification wrote a Yjs update").toBe(0);
    expect(view.state.doc, "classification replaced the live document").toBe(doc);
    expect(handle.getMarkdown()).toBe(markdown);
    expect(view.state.doc.toJSON()).toEqual(json);
    expect(depths()).toEqual(history);
  };
}

const kinds = [
  ["raw pre", "<pre>\ncode\n</pre>"],
  ["raw script", "<script>\ncode\n</script>"],
  ["comment", "<!--\ncomment\n-->"],
  ["instruction", "<?target\nbody\n?>"],
  ["declaration", "<!DOCTYPE\nhtml>"],
  ["CDATA", "<![CDATA[\nbody\n]]>"],
  ["block tag", "<div>\nbody\n</div>"],
  ["complete tag alone", "<kbd>\nbody\n</kbd>"],
] as const;

const indent = (html: string, prefix: string) => html.replaceAll("\n", `\n${prefix}`);

const holders: readonly (readonly [
  name: string,
  source: (html: string) => string,
  path: readonly string[],
  keys: readonly Record<string, unknown>[],
])[] = [
  ["the document", (html) => `${html}\n`, [], []],
  [
    "a bullet item",
    (html) => `- ${indent(html, "  ")}\n`,
    ["bullet_list", "list_item"],
    [{}, { checked: null }],
  ],
  [
    "an ordered item",
    (html) => `3. ${indent(html, "   ")}\n`,
    ["ordered_list", "list_item"],
    [{ order: 3 }, { checked: null }],
  ],
  [
    "a task item",
    (html) => `- [x] owner\n\n  ${indent(html, "  ")}\n`,
    ["bullet_list", "list_item"],
    [{}, { checked: true }],
  ],
  ["a quote", (html) => `> ${indent(html, "> ")}\n`, ["blockquote"], [{}]],
  [
    "a footnote",
    (html) => `[^one]: ${indent(html, "    ")}\n`,
    ["footnote_definition"],
    [{ label: "one" }],
  ],
  [
    "a typed block",
    (html) => `:::callout{#one kind="warning"}\n${html}\n:::\n`,
    ["callout"],
    [{ blockId: "one", kind: "warning" }],
  ],
];

test("the flow read identifies the actual holder without changing the editor", async () => {
  await withFlowEditor("", (editor, context) => {
    const { handle, view } = editor;
    const rows = holders.flatMap(([holder, source, path, keys]) =>
      kinds.map(([kind, html]) => ({
        name: `${kind} in ${holder}`,
        source: source(html),
        html,
        path,
        keys,
      }))
    );
    rows.push({
      name: "the reported nested item",
      source: "- z\n- a\n\n  -\t\n    <pre>\n    code\n    </pre>",
      html: "<pre>\ncode\n</pre>",
      path: ["bullet_list", "list_item", "bullet_list", "list_item"],
      keys: [{}, { checked: null }, {}, { checked: null }],
    });
    for (const row of rows) {
      handle.setMarkdown(row.source);
      // An authored empty paragraph, which the writer writes as nothing, before every holder.
      view.dispatch(view.state.tr.insert(0, view.state.schema.nodes.paragraph!.create()));
      expect(view.state.doc.firstChild?.content.size, row.name).toBe(0);
      const done = untouched(editor);
      const [occurrence, ...extra] = readHtmlOccurrences(row.source, context);
      expect(extra, row.name).toEqual([]);
      expect(occurrence?.role, row.name).toBe("flow");
      expect(occurrence?.atom.attrs.value, row.name).toBe(row.html);
      expect(
        occurrence?.holder.path.map((edge) => edge.type),
        row.name
      ).toEqual([...row.path]);
      for (const [index, key] of row.keys.entries()) {
        expect(occurrence?.holder.path[index]?.key, row.name).toMatchObject(key);
      }
      const candidate = only(view.state.doc);
      expect(candidate.value, row.name).toBe(row.html);
      for (const evidence of [
        { context, role: "unknown" as const },
        { context, role: "flow" as const },
      ]) {
        const result = classifyHtmlOccurrence(view.state.doc, candidate.paragraphPos, evidence);
        expect(result.role, `${row.name}, ${evidence.role}`).toBe("flow");
        expect(result.needsSpread, `${row.name}, ${evidence.role}`).toBe(false);
        expect(
          result.evidence?.holder.path.map((edge) => edge.type),
          row.name
        ).toEqual([...row.path]);
      }
      done();
    }

    // Equal values in sibling holders whose type, depth and item-index chains are identical.
    const html = "<pre>\nsame\n</pre>";
    const source = [
      `- ${indent(html, "  ")}`,
      "between lists",
      `- ${indent(html, "  ")}`,
      `> ${indent(html, "> ")}`,
      "between quotes",
      `> ${indent(html, "> ")}`,
      `[^left]: ${indent(html, "    ")}`,
      `[^right]: ${indent(html, "    ")}`,
      `:::callout{#left kind="note"}\n${html}\n:::`,
      `:::callout{#right kind="warning"}\n${html}\n:::`,
    ].join("\n\n");
    handle.setMarkdown(source);
    const htmlParagraph: DocumentJSON = {
      type: "paragraph",
      content: [{ type: "html", attrs: { value: html } }],
    };
    const loaded = view.state.doc.toJSON() as { content: DocumentJSON[] };
    // Loaded as a document, not typed, so no input rule or repair of the editor's own touches them.
    handle.setDocumentJSON({
      type: "doc",
      content: [
        // An authored empty paragraph, which the writer writes as nothing, before every holder.
        { type: "paragraph" },
        ...loaded.content,
        // A task item holding the same value as its first paragraph: the writer puts the box on
        // that line, so it reads back as words, not as a block, in the same chain as the lists.
        {
          type: "bullet_list",
          content: [{ type: "list_item", attrs: { checked: true }, content: [htmlParagraph] }],
        },
        // An item opening with an empty paragraph before the value: its bare marker before a
        // blank line ends the item, so the value reads back outside it.
        {
          type: "bullet_list",
          content: [
            {
              type: "list_item",
              attrs: { spread: false },
              content: [{ type: "paragraph" }, htmlParagraph],
            },
          ],
        },
      ],
    });
    const done = untouched(editor);
    const occurrences = readHtmlOccurrences(source, context);
    expect(occurrences.map((occurrence) => occurrence.role)).toEqual(Array(8).fill("flow"));
    expect(occurrences.map((occurrence) => occurrence.holder.path[0]?.index)).toEqual([
      0, 2, 3, 5, 6, 7, 8, 9,
    ]);
    expect(occurrences[4]?.holder.path[0]?.key).toEqual({ label: "left" });
    expect(occurrences[5]?.holder.path[0]?.key).toEqual({ label: "right" });
    expect(occurrences[6]?.holder.path[0]?.key).toMatchObject({ blockId: "left", kind: "note" });
    expect(occurrences[7]?.holder.path[0]?.key).toMatchObject({
      blockId: "right",
      kind: "warning",
    });
    const targets = candidates(view.state.doc);
    expect(targets.map((target) => target.value)).toEqual(Array(10).fill(html));
    for (const [index, target] of targets.entries()) {
      const expected = index < 8 ? "flow" : "unknown";
      expect(
        classifyHtmlOccurrence(view.state.doc, target.paragraphPos, { context, role: "unknown" })
          .role,
        `holder ${index}`
      ).toBe(expected);
      expect(
        classifyHtmlOccurrence(view.state.doc, target.paragraphPos, { context, role: "flow" }).role,
        `holder ${index}`
      ).toBe(expected);
    }
    done();
  });
});

test("the same-engine source reading keeps equal flow and inline values apart", async () => {
  await withFlowEditor("", ({ handle, view }, context) => {
    const source = "<!--\nx\n-->\n\nwords <!--\nx\n-->\n";
    const occurrences = readHtmlOccurrences(source, context).map((occurrence) => ({
      role: occurrence.role,
      value: occurrence.atom.attrs.value,
      pos: occurrence.pos,
      paragraphPos: occurrence.paragraphPos,
    }));
    expect(occurrences).toEqual([
      { role: "flow", value: "<!--\nx\n-->", pos: 1, paragraphPos: 0 },
      { role: "inline", value: "<!--\nx\n-->", pos: 10, paragraphPos: 3 },
    ]);
    handle.setMarkdown(source);
    expect(view.state.doc.nodeAt(1)?.attrs.value).toBe("<!--\nx\n-->");
    expect(view.state.doc.nodeAt(10)?.attrs.value).toBe("<!--\nx\n-->");
  });
});

const spacingRows = [
  [
    "kind 6 before a sublist",
    "- <div>\n  body\n  </div>\n\n  - child\n",
    "<div>\nbody\n</div>",
    ["paragraph", "bullet_list"],
    true,
  ],
  [
    "kind 7 before a sublist",
    "- <kbd>\n  body\n  </kbd>\n\n  - child\n",
    "<kbd>\nbody\n</kbd>",
    ["paragraph", "bullet_list"],
    true,
  ],
  [
    "kind 7 last after words",
    "- owner\n\n  <kbd>\n  body\n  </kbd>\n",
    "<kbd>\nbody\n</kbd>",
    ["paragraph", "paragraph"],
    true,
  ],
  [
    "kind 7 alone in a tight item",
    "- <kbd>\n  body\n  </kbd>\n",
    "<kbd>\nbody\n</kbd>",
    ["paragraph"],
    false,
  ],
] as const;

/** The first item's blocks, their HTML value or words, and its spacing. */
function firstItem(doc: ProseMirrorNode) {
  const item = doc.firstChild?.firstChild;
  if (item?.type.name !== "list_item") throw new Error("expected a list item first");
  return {
    blocks: Array.from({ length: item.childCount }, (_, index) => item.child(index).type.name),
    text: Array.from({ length: item.childCount }, (_, index) => {
      const child = item.child(index);
      return child.firstChild?.type.name === "html"
        ? String(child.firstChild.attrs.value)
        : child.textContent;
    }),
    spread: item.attrs.spread,
  };
}

test("tight-item spacing uses carried flow and only the restored trailing separator exception", async () => {
  for (const [name, source, html, blocks, needsSpread] of spacingRows) {
    let persisted: Uint8Array | undefined;
    await withFlowEditor(source, (editor, context) => {
      const { view } = editor;
      const occurrence = readHtmlOccurrences(source, context).find(
        (found) => found.role === "flow"
      );
      expect(occurrence?.atom.attrs.value, name).toBe(html);
      const item = view.state.doc.firstChild!.firstChild!;
      if (item.attrs.spread === true) {
        // The spacing-changing command: an attribute-only edit making the item tight.
        view.dispatch(view.state.tr.setNodeMarkup(1, undefined, { ...item.attrs, spread: false }));
      }
      expect(firstItem(view.state.doc).spread, name).toBe(false);
      const done = untouched(editor);
      const candidate = only(view.state.doc);
      for (const evidence of [
        { context, role: "flow" as const },
        { context, role: "unknown" as const },
      ]) {
        const result = classifyHtmlOccurrence(view.state.doc, candidate.paragraphPos, evidence);
        expect(result.role, `${name}, ${evidence.role}`).toBe("flow");
        expect(result.needsSpread, `${name}, ${evidence.role}`).toBe(needsSpread);
        expect(result.evidence?.holder.path.map((edge) => edge.type)).toEqual([
          "bullet_list",
          "list_item",
        ]);
      }
      done();
      const after = firstItem(view.state.doc);
      expect(after.blocks, name).toEqual([...blocks]);
      expect(after.text, name).toContain(html);
      if (blocks[1] === "bullet_list")
        expect(view.state.doc.firstChild!.firstChild!.lastChild!.textContent).toBe("child");
      persisted = Y.encodeStateAsUpdate(editor.ydoc);
    });
    // A reload of the tight state from Yjs carries no source evidence.
    const restored = new Y.Doc();
    Y.applyUpdate(restored, persisted!);
    await withFlowEditor(restored, (editor, context) => {
      expect(firstItem(editor.view.state.doc).spread, name).toBe(false);
      const done = untouched(editor);
      const result = classifyHtmlOccurrence(
        editor.view.state.doc,
        only(editor.view.state.doc).paragraphPos,
        { context, role: "unknown" }
      );
      expect(result.role, `${name} reloaded`).toBe("flow");
      expect(result.needsSpread, `${name} reloaded`).toBe(needsSpread);
      done();
    });
  }

  // A line that opens no block of HTML without the separator never qualifies with it.
  await withFlowEditor('- words <a title="\n  body\n  ">\n\n  - child\n', (editor, context) => {
    const { view } = editor;
    view.dispatch(view.state.tr.delete(3, 9));
    const item = view.state.doc.firstChild!.firstChild!;
    view.dispatch(view.state.tr.setNodeMarkup(1, undefined, { ...item.attrs, spread: false }));
    expect(firstItem(view.state.doc)).toEqual({
      blocks: ["paragraph", "bullet_list"],
      text: ['<a title="\nbody\n">', "child"],
      spread: false,
    });
    const done = untouched(editor);
    const candidate = only(view.state.doc);
    for (const role of ["unknown", "flow"] as const) {
      expect(
        classifyHtmlOccurrence(view.state.doc, candidate.paragraphPos, { context, role }).role,
        role
      ).toBe("unknown");
    }
    done();
  });
});

test("nonce termination boundaries preserve the exact whole flow value", async () => {
  const rows = [
    ["<pre>\nbody\n</pre>\n", "<pre>\nbody\n</pre>"],
    ["<pre>\nbody\n</pre> tail\n", "<pre>\nbody\n</pre> tail"],
    ["<!--\nbody\n-->\n", "<!--\nbody\n-->"],
    ["<?target\nbody\n?>\n", "<?target\nbody\n?>"],
    ["<!DOCTYPE\nhtml>\n", "<!DOCTYPE\nhtml>"],
    ["<![CDATA[\nbody\n]]>\n", "<![CDATA[\nbody\n]]>"],
    ["<div>\nbody\n", "<div>\nbody"],
    ["<kbd>\nbody\n\nafter\n", "<kbd>\nbody"],
    // An unclosed raw block takes its last line ending, so its last line is blank.
    ["<pre>\nbody\n", "<pre>\nbody\n"],
    ["<pre>\n\n", "<pre>\n\n"],
    // Only the first line holds anything, and it ends at the tag's name: no nonce place is sound.
    ["<pre\n\n", "<pre\n\n"],
  ] as const;
  await withFlowEditor("", (editor, context) => {
    for (const [source, value] of rows) {
      editor.handle.setMarkdown(source);
      const [candidate] = candidates(editor.view.state.doc);
      expect(candidate?.value, JSON.stringify(source)).toBe(value);
      const done = untouched(editor);
      const result = classifyHtmlOccurrence(editor.view.state.doc, candidate!.paragraphPos, {
        context,
        role: "unknown",
      });
      expect(result.role, JSON.stringify(source)).toBe("flow");
      done();
    }
  });
});

test("known inline, phrasing holders, single lines and non-whole readings never qualify", async () => {
  await withFlowEditor("", (editor, context) => {
    const { handle, view } = editor;
    for (const value of [
      "<pre></pre>",
      "<script>x</script>",
      "<!-- c -->",
      "<?x?>",
      "<!X>",
      "<![CDATA[x]]>",
      "<div>",
      "<kbd>",
      "</kbd>",
      "<div>x</div>",
    ]) {
      handle.setMarkdown(`${value}\n`);
      const [occurrence] = readHtmlOccurrences(`${value}\n`, context);
      expect(occurrence?.role, value).toBe("flow");
      expect(only(view.state.doc).value, value).toBe(value);
      for (const evidence of [
        { context, role: "unknown" as const },
        { context, role: "flow" as const },
      ]) {
        expect(classifyHtmlOccurrence(view.state.doc, 0, evidence).role, value).toBe("unknown");
      }
    }

    for (const [value, restored] of [
      ['<a title="\nbody\n">', "unknown"],
      ["<!--\nbody\n-->", "flow"],
      ['<div title="\nbody\n">', "flow"],
    ] as const) {
      handle.setMarkdown(`words ${value}\n`);
      const occurrences = readHtmlOccurrences(`words ${value}\n`, context);
      expect(
        occurrences.map((occurrence) => occurrence.role),
        value
      ).toEqual(["inline"]);
      view.dispatch(view.state.tr.delete(1, 7));
      expect(only(view.state.doc).value, value).toBe(value);
      const done = untouched(editor);
      expect(
        classifyHtmlOccurrence(view.state.doc, 0, { context, role: "inline" }).role,
        value
      ).toBe("inline");
      // Without session evidence the stored Markdown's own reading decides, as a reload does.
      expect(
        classifyHtmlOccurrence(view.state.doc, 0, { context, role: "unknown" }).role,
        value
      ).toBe(restored);
      done();
    }

    const html: DocumentJSON = { type: "html", attrs: { value: "<pre>\nbody\n</pre>" } };
    const phrasing: readonly DocumentJSON[] = [
      { type: "heading", attrs: { level: 3 }, content: [html] },
      {
        type: "table",
        content: [
          {
            type: "table_header_row",
            content: [
              {
                type: "table_header",
                content: [{ type: "paragraph", content: [{ type: "text", text: "a" }] }],
              },
            ],
          },
          {
            type: "table_row",
            content: [{ type: "table_cell", content: [{ type: "paragraph", content: [html] }] }],
          },
        ],
      },
    ];
    for (const block of phrasing) {
      handle.setDocumentJSON({ type: "doc", content: [block] });
      let textblock = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "html") textblock = view.state.doc.resolve(pos).before();
      });
      for (const role of ["unknown", "flow"] as const) {
        expect(
          classifyHtmlOccurrence(view.state.doc, textblock, { context, role }).role,
          block.type
        ).toBe("inline");
      }
    }

    const nonWhole: readonly DocumentJSON[] = [
      // A value holding more than the block its first lines open is not that smaller block.
      {
        type: "paragraph",
        content: [{ type: "html", attrs: { value: "<pre>\nbody\n</pre>\nnot in that block" } }],
      },
      // A raw block left open in a tight item takes the sublist in, separator or not.
      {
        type: "bullet_list",
        content: [
          {
            type: "list_item",
            attrs: { spread: false },
            content: [
              { type: "paragraph", content: [{ type: "html", attrs: { value: "<pre>\nbody" } }] },
              {
                type: "bullet_list",
                content: [
                  {
                    type: "list_item",
                    content: [{ type: "paragraph", content: [{ type: "text", text: "child" }] }],
                  },
                ],
              },
            ],
          },
        ],
      },
    ];
    for (const block of nonWhole) {
      handle.setDocumentJSON({ type: "doc", content: [block] });
      const done = untouched(editor);
      const candidate = only(view.state.doc);
      for (const role of ["unknown", "flow"] as const) {
        expect(
          classifyHtmlOccurrence(view.state.doc, candidate.paragraphPos, { context, role }).role,
          candidate.value
        ).toBe("unknown");
      }
      done();
    }
  });
});
