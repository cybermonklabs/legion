import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json.js";
import { documentFromJSON } from "../src/document-json.js";
import { createEngineHost } from "../src/engine-host.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

interface DisplayRow {
  readonly name: string;
  readonly markdown: readonly string[];
  readonly latest: DocumentJSON;
  readonly version: DocumentJSON;
  readonly body: DocumentJSON;
}

const fixtures: {
  readonly terminalLF: readonly DisplayRow[];
  readonly pairedSpans: readonly DisplayRow[];
  readonly live: readonly {
    readonly name: string;
    readonly markdown: string;
    readonly tree: DocumentJSON;
  }[];
} = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/display-html-provenance.json",
      import.meta.url
    ),
    "utf8"
  )
);

const htmlValues = (node: DocumentJSON): string[] => [
  ...(node.type === "html" && typeof node.attrs?.value === "string" ? [node.attrs.value] : []),
  ...(node.content ?? []).flatMap(htmlValues),
];

test("display trims terminal block-HTML line feeds for the 24 rows and keeps one engine reading on spans", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
  expect(fixtures.terminalLF).toHaveLength(24);
  expect(fixtures.pairedSpans).toHaveLength(8);
  for (const row of [...fixtures.terminalLF, ...fixtures.pairedSpans]) {
    for (const markdown of row.markdown) {
      for (const [mode, typedBlocks, rawHtml] of [
        ["latest", "readOnly", "refuse"],
        ["version", "live", "refuse"],
        ["body", "readOnly", "text"],
      ] as const) {
        const answer = host.call({
          op: "read",
          markdown,
          policy: {
            softBreaks: "space",
            rawHtml,
            typedBlocks,
            mintIds: false,
            displayHTML: mode !== "body",
          },
        });
        if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
        const actual = documentFromJSON(engine.schema, answer.doc as DocumentJSON).toJSON();
        const expected = documentFromJSON(engine.schema, row[mode]).toJSON();
        expect({ name: row.name, markdown, mode, tree: actual }).toEqual({
          name: row.name,
          markdown,
          mode,
          tree: expected,
        });
      }
    }
  }
  for (const row of fixtures.terminalLF) {
    const markdown = row.markdown[0];
    if (markdown === undefined) throw new Error(`missing markdown for ${row.name}`);
    const untrimmed = host.call({
      op: "read",
      markdown,
      policy: {
        softBreaks: "space",
        rawHtml: "refuse",
        typedBlocks: "readOnly",
        mintIds: false,
        displayHTML: false,
      },
    });
    if (!("doc" in untrimmed)) throw new Error(JSON.stringify(untrimmed));
    expect(htmlValues(untrimmed.doc as DocumentJSON)[0]).toEndWith("\n");
    expect(documentFromJSON(engine.schema, untrimmed.doc as DocumentJSON).toJSON()).not.toEqual(
      documentFromJSON(engine.schema, row.latest).toJSON()
    );
  }
});

test("live loads keep the browser reading of every original HTML and span input", async () => {
  const engine = await createHeadlessProof({
    blockSchema: serverBlockSchema,
    blockId: null,
    typedBlocks: "live",
  });
  expect(fixtures.live).toHaveLength(37);
  for (const row of fixtures.live) {
    expect({ name: row.name, tree: engine.parseMarkdown(row.markdown).toJSON() }).toEqual({
      name: row.name,
      tree: documentFromJSON(engine.schema, row.tree).toJSON(),
    });
  }
});

test("display still reads inline anchors as marks and strict reads still refuse block HTML", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  for (const [attribute, kind, mark] of [
    ["data-proof", "comment", "proofComment"],
    ["data-proof", "suggestion", "proofSuggestion"],
    ["data-dispatch", "ask", "dispatchAsk"],
  ] as const) {
    const answer = host.call({
      op: "read",
      markdown: `Before <span ${attribute}="${kind}" data-id="a" data-by="ai:x">words</span> after\n`,
      policy: {
        softBreaks: "space",
        rawHtml: "refuse",
        typedBlocks: "readOnly",
        mintIds: false,
        displayHTML: true,
      },
    });
    if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
    expect(answer.doc).toMatchObject({
      content: [
        {
          content: [
            { text: "Before " },
            { text: "words", marks: [{ type: mark }] },
            { text: " after" },
          ],
        },
      ],
    });

    const nested = host.call({
      op: "read",
      markdown: `**Before <span ${attribute}="${kind}" data-id="a" data-by="ai:x">words</span> after**\n`,
      policy: {
        softBreaks: "space",
        rawHtml: "refuse",
        typedBlocks: "readOnly",
        mintIds: false,
        displayHTML: true,
      },
    });
    if (!("doc" in nested)) throw new Error(JSON.stringify(nested));
    expect(nested.doc).toMatchObject({
      content: [
        {
          content: [
            { text: "Before ", marks: [{ type: "strong" }] },
            { text: "words", marks: [{ type: "strong" }, { type: mark }] },
            { text: " after", marks: [{ type: "strong" }] },
          ],
        },
      ],
    });
  }
  const refused = host.call({
    op: "read",
    markdown: "* <pre>\n* next\n",
    policy: {
      softBreaks: "space",
      rawHtml: "refuse",
      typedBlocks: "strict",
      mintIds: false,
    },
  });
  expect(refused).toMatchObject({ refusal: { kind: "blockHtml" } });
});

test("HTML display is per read, not inherited from the typed-block mode or a previous read", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
  const markdown = "* <pre>\n* Charlie\n";
  const commentMarkdown = "* <!-- c\n* Charlie\n";
  const live = fixtures.live.find((row) => row.markdown === markdown);
  const display = fixtures.terminalLF.find((row) => row.markdown.includes(markdown));
  const commentRow = fixtures.terminalLF.find((row) => row.markdown.includes(commentMarkdown));
  if (live === undefined || display === undefined || commentRow === undefined) {
    throw new Error("missing immutable HTML policy controls");
  }
  for (const typedBlocks of ["readOnly", "live"] as const) {
    for (const displayHTML of [false, true, false, true]) {
      const answer = host.call({
        op: "read",
        markdown,
        policy: {
          softBreaks: "space",
          rawHtml: "refuse",
          typedBlocks,
          mintIds: false,
          displayHTML,
        },
      });
      if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
      expect(documentFromJSON(engine.schema, answer.doc as DocumentJSON).toJSON()).toEqual(
        documentFromJSON(engine.schema, displayHTML ? display.latest : live.tree).toJSON()
      );
    }
  }
  for (const sequence of [
    ["latest", "body", "latest"],
    ["body", "latest", "body"],
  ] as const) {
    for (const mode of sequence) {
      const answer = host.call({
        op: "read",
        markdown: commentMarkdown,
        policy: {
          softBreaks: "space",
          rawHtml: mode === "body" ? "text" : "refuse",
          typedBlocks: "readOnly",
          mintIds: false,
          displayHTML: mode === "latest",
        },
      });
      if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
      expect(documentFromJSON(engine.schema, answer.doc as DocumentJSON).toJSON()).toEqual(
        documentFromJSON(
          engine.schema,
          mode === "body" ? commentRow.body : commentRow.latest
        ).toJSON()
      );
    }
  }
});

test("display HTML trim drops terminal LF only and preserves positions and non-block HTML", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const displayPolicy = {
    softBreaks: "space" as const,
    rawHtml: "refuse" as const,
    typedBlocks: "readOnly" as const,
    mintIds: false,
    displayHTML: true,
  };
  for (const [name, markdown, want] of [
    ["trailing-spaces-tabs", "* <pre>  \t\n* Charlie\n", ["<pre>  \t"]],
    ["multiline-inner-lfs", "<pre>\nline1\n\nline2\n</pre>\n", ["<pre>\nline1\n\nline2\n</pre>"]],
    ["unclosed-double-lf", "<pre>\nline1\n\n", ["<pre>\nline1"]],
    ["inline-after-text", "Before <b>\n", ["<b>"]],
    ["inline-multiline-attr", 'Before <span title="a\nb"> after\n', ['<span title="a\nb">']],
    ["guarded-inline-pre", "* []()<pre>\n* Charlie\n", ["<pre>"]],
    ["heading-pre", "# <pre>\n", ["<pre>"]],
    ["table-pre", "| h |\n| --- |\n| <pre> |\n", ["<pre>"]],
    ["spread-list", "* <pre>\n\n* Charlie\n", ["<pre>"]],
    ["nested-after-html", "* <pre>\n\n  > Quoted\n* Charlie\n", ["<pre>\n\n> Quoted"]],
    ["following-para", "<div>\n</div>\n\nAfter.\n", ["<div>\n</div>"]],
  ] as const) {
    const answer = host.call({ op: "read", markdown, policy: displayPolicy });
    if (!("doc" in answer)) throw new Error(`${name}: ${JSON.stringify(answer)}`);
    expect({ name, html: htmlValues(answer.doc as DocumentJSON) }).toEqual({
      name,
      html: [...want],
    });
  }
  const tight = host.call({ op: "read", markdown: "* <pre>\n* Charlie\n", policy: displayPolicy });
  const spread = host.call({
    op: "read",
    markdown: "* <pre></pre>\n\n* Charlie\n",
    policy: displayPolicy,
  });
  const nonDisplay = host.call({
    op: "read",
    markdown: "* <pre>\n* Charlie\n",
    policy: { ...displayPolicy, displayHTML: false },
  });
  if (!("doc" in tight) || !("doc" in spread) || !("doc" in nonDisplay)) {
    throw new Error("expected document answers for spread and position controls");
  }
  expect((tight.doc as DocumentJSON).content?.[0]?.attrs?.spread).toBe(false);
  expect((spread.doc as DocumentJSON).content?.[0]?.attrs?.spread).toBe(true);
  expect(tight.blocks).toEqual(nonDisplay.blocks);
});
