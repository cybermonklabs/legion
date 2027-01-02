import { beforeEach, describe, expect, test } from "bun:test";
import "../src/engine-bundle.js";
import { join } from "node:path";
import { createContext, runInContext } from "node:vm";
import { buildEngineBundle } from "../scripts/build-engine-bundle.js";
import { serverBlockSchema } from "./block-schema-fixture";

const { dispatchEngine } = globalThis as unknown as {
  dispatchEngine: {
    install(schemaJSON: string): void;
    ready(): boolean;
    call(requestJSON: string): string;
  };
};

const call = (request: unknown) => JSON.parse(dispatchEngine.call(JSON.stringify(request)));

beforeEach(async () => {
  dispatchEngine.install(JSON.stringify(serverBlockSchema));
  const unready = { error: { message: "no block schema is installed" } };
  expect(call({ op: "read", markdown: "x" })).toMatchObject(unready);
  while (!dispatchEngine.ready()) await Bun.sleep(0);
});

describe("the bundle's entry", () => {
  test("answers a request in JSON", () => {
    expect(call({ op: "read", markdown: "Hello" })).toMatchObject({
      doc: { type: "doc", content: [{ type: "paragraph", content: [{ text: "Hello" }] }] },
    });
  });

  test("reads pieces, and writes the blocks that it gave", () => {
    const markdown = '- one\n\n:::callout{#c1 kind="note" title}\nword[^a]\n:::\n';
    const context = { place: "inside", footnotes: ["a"] };
    const pieces = [
      { ...context, markdown, source: "sent" },
      { ...context, markdown: "<div>", source: "sent" },
    ];
    const { readings, error } = call({ op: "read-pieces", pieces });
    expect(error).toBeUndefined();
    expect(readings).toMatchObject([
      { kind: "answered", starts: [0, 7] },
      { kind: "refused", refused: { kind: "html" } },
    ]);
    const { blocks } = readings[0];
    const run = { ...context, blocks, before: [{ type: "paragraph" }], readBack: true };
    expect(call({ op: "write-runs", runs: [run] })).toMatchObject({
      writings: [{ kind: "written", markdown, same: true, read: blocks }],
    });
  });

  test("answers an agent's edit", () => {
    const heads = ["A", "B"].map((name) => `| ${name} `).join("");
    const markdown = `${heads}|\n| - | - |\n| 1 | 2 |\n| 3 | 4 |\n`;
    const [{ blocks }] = call({
      op: "read-pieces",
      pieces: [{ markdown, source: "sent", place: "whole" }],
    }).readings;
    const [{ attrs, ...table }] = blocks;
    const node = { ...table, attrs: { ...attrs, blockId: "t1" } };
    const request = {
      op: "edit document",
      changes: [{ op: "delete_row", block: "t1", index: "1" }],
      given: [{ is: "block", unit: { at: 0, node, markdown } }],
      blockCount: 1,
      footnotes: [],
      freshIds: Array.from({ length: 30 }, (_, index) => `n${index}`),
      heldIds: {},
      words: [],
      limits: { elements: 100, cells: 100 },
    };
    expect(call(request)).toMatchObject({
      is: "settled",
      steps: [
        { guard: {}, put: [{ where: { is: "children", of: [0], from: 1, to: 2 }, nodes: [] }] },
      ],
      settled: [
        {
          put: { where: { is: "blocks", from: 0, to: 1 } },
          markdown: "| A | B |\n| --- | --- |\n| 3 | 4 |\n",
          starts: [0],
          same: true,
        },
      ],
    });
  });

  test.each(["nothing", "toString", undefined])("names an op that no module has: %p", (op) => {
    expect(call({ op })).toMatchObject({ error: { message: `the engine has no op ${op}` } });
  });

  test("answers the message of what the call threw, and the next call as ever", () => {
    expect(call({ op: "read", markdown: ":::callout{}\nInside.\n:::" })).toMatchObject({
      error: { message: "the request brings 0 block ids, and needs more" },
    });
    expect(JSON.parse(dispatchEngine.call("{"))).toMatchObject({
      error: { message: expect.any(String) },
    });
    const doc = { type: "doc", content: [{ type: "paragraph" }] };
    expect(call({ op: "write", doc })).toMatchObject({ markdown: "" });
  });

  test("throws from ready what building the editor threw", async () => {
    dispatchEngine.install(JSON.stringify({}));
    await Bun.sleep(0);
    expect(() => dispatchEngine.ready()).toThrow();
    expect(call({ op: "read", markdown: "x" })).toMatchObject({
      error: { message: "no block schema is installed" },
    });
  });
});

describe("the built file", () => {
  test("holds no collaboration library and no editor of a page", async () => {
    const { metafile } = await Bun.build({
      entrypoints: [join(import.meta.dir, "..", "src", "engine-bundle.ts")],
      metafile: true,
    });
    const loaded = Object.keys(metafile?.inputs ?? {});
    expect(loaded.some((path) => path.includes("edit-rules"))).toBeTrue();
    const ofAPage =
      /\/(?:yjs|y-[a-z]+|@milkdown\/(?:core|kit|plugin-[a-z-]+|preset-[a-z]+)|prosemirror-view)\//;
    expect(loaded.filter((path) => ofAPage.test(path))).toEqual([]);
  });

  test("edits a block and reads a text in an engine that has no browser's and no Node's globals", async () => {
    const engine = createContext({ schemaJSON: JSON.stringify(serverBlockSchema) });
    for (const name of ["console", "crypto", "TextEncoder", "TextDecoder", "process", "window"]) {
      expect(runInContext(`delete globalThis.${name}; typeof ${name}`, engine)).toBe("undefined");
    }
    runInContext(await buildEngineBundle(), engine);
    runInContext("dispatchEngine.install(schemaJSON)", engine);
    while (!runInContext("dispatchEngine.ready()", engine)) await Bun.sleep(0);
    const block = { type: "paragraph", content: [{ type: "text", text: "One & two words" }] };
    const changes = [{ from: 7, to: 10, with: "**2**" }];
    const given = { block, markdown: "One \\& two words", changes };
    const request = JSON.stringify({ op: "edit blocks", blocks: [given] });
    const answer = runInContext(`dispatchEngine.call(${JSON.stringify(request)})`, engine);
    expect(JSON.parse(answer)).toMatchObject({ parts: [{ same: true }] });
    const pieces = [{ markdown: "- **a**\n", place: "whole", source: "sent", writeBack: true }];
    const reading = JSON.stringify({ op: "read-pieces", pieces });
    const readings = runInContext(`dispatchEngine.call(${JSON.stringify(reading)})`, engine);
    expect(JSON.parse(readings)).toMatchObject({
      readings: [{ kind: "answered", written: { markdown: "- **a**\n", same: true } }],
    });
  });
});
