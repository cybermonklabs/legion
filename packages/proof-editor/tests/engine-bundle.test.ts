import { beforeEach, describe, expect, test } from "bun:test";
import "../src/engine-bundle.js";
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
    const pieces = [{ markdown: "é `a`", place: "whole" }];
    expect(call({ op: "find places", pieces })).toMatchObject([
      { code: [{ start: 3, end: 6, block: false }] },
    ]);
    const texts = [{ markdown: "é `a`", mode: "latest" }];
    const { trees } = call({ op: "display-trees", texts });
    expect(trees.map((tree: string) => JSON.parse(tree))).toMatchObject([
      { type: "doc", content: [{ type: "paragraph", content: [{ text: "é " }, { text: "a" }] }] },
    ]);
    expect(call({ op: "display-outlines", texts })).toMatchObject({
      outlines: [{ code: [{ start: 3, end: 6, block: false }] }],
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
  test("edits, reads and shows a text in an engine that has no browser's and no Node's globals", async () => {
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
    const answerTo = (request: unknown) => {
      const json = JSON.stringify(JSON.stringify(request));
      return JSON.parse(runInContext(`dispatchEngine.call(${json})`, engine));
    };
    expect(answerTo({ op: "edit blocks", blocks: [given] })).toMatchObject({
      parts: [{ same: true }],
    });
    const pieces = [{ markdown: "- **a**\n", place: "whole", source: "sent", writeBack: true }];
    expect(answerTo({ op: "read-pieces", pieces })).toMatchObject({
      readings: [{ kind: "answered", written: { markdown: "- **a**\n", same: true } }],
    });
    const markdown = ":::callout{}\nInside.\n:::\n\nBeside.";
    const { trees } = answerTo({ op: "display-trees", texts: [{ markdown, mode: "latest" }] });
    expect(JSON.parse(trees[0])).toMatchObject({
      content: [{ type: "callout" }, { type: "paragraph" }],
    });
  });
});
