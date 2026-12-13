import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json.js";
import { documentFromJSON } from "../src/document-json.js";
import { createEngineHost } from "../src/engine-host.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

const fixtures: {
  readonly display: readonly {
    readonly name: string;
    readonly markdown: readonly string[];
    readonly latest: DocumentJSON;
    readonly version: DocumentJSON;
    readonly bodyAtHead: DocumentJSON;
  }[];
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

test("display keeps the stored HTML atoms and their container trees", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
  expect(fixtures.display).toHaveLength(32);
  for (const row of fixtures.display) {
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
        const expected = documentFromJSON(
          engine.schema,
          mode === "body" ? row.bodyAtHead : row[mode]
        ).toJSON();
        expect({ name: row.name, markdown, mode, tree: actual }).toEqual({
          name: row.name,
          markdown,
          mode,
          tree: expected,
        });
      }
    }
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
  const live = fixtures.live.find((row) => row.markdown === markdown);
  const display = fixtures.display.find((row) => row.markdown.includes(markdown));
  const span = fixtures.display.find((row) => row.name === "paired-5");
  if (live === undefined || display === undefined || span === undefined) {
    throw new Error("missing immutable HTML policy controls");
  }
  for (const typedBlocks of ["readOnly", "live"] as const) {
    for (const displayHTML of [false, true, false, true]) {
      const answer = host.call({
        op: "read",
        markdown,
        policy: { softBreaks: "space", rawHtml: "refuse", typedBlocks, mintIds: false, displayHTML },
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
        markdown: span.markdown[0]!,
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
        documentFromJSON(engine.schema, mode === "body" ? span.bodyAtHead : span.latest).toJSON()
      );
    }
  }
});
