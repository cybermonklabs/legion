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

async function waitFor(ready: () => boolean): Promise<void> {
  for (let turn = 0; turn < 10_000 && !ready(); turn++) await Promise.resolve();
  expect(ready()).toBe(true);
}

beforeEach(async () => {
  dispatchEngine.install(JSON.stringify(serverBlockSchema));
  const unready = { error: { message: "no block schema is installed" } };
  expect(call({ op: "read", markdown: "x" })).toMatchObject(unready);
  await waitFor(() => dispatchEngine.ready());
});

describe("the bundle's entry", () => {
  test("answers a request in JSON", () => {
    expect(call({ op: "read", markdown: "Hello" })).toMatchObject({
      doc: { type: "doc", content: [{ type: "paragraph", content: [{ text: "Hello" }] }] },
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
    await expect(waitFor(() => dispatchEngine.ready())).rejects.toThrow();
    expect(call({ op: "read", markdown: "x" })).toMatchObject({
      error: { message: "no block schema is installed" },
    });
  });
});

describe("the built file", () => {
  test("edits a block in an engine that has no browser's and no Node's globals", async () => {
    const engine = createContext({ schemaJSON: JSON.stringify(serverBlockSchema) });
    for (const name of ["console", "crypto", "TextEncoder", "TextDecoder", "process", "window"]) {
      expect(runInContext(`delete globalThis.${name}; typeof ${name}`, engine)).toBe("undefined");
    }
    runInContext(await buildEngineBundle(), engine);
    runInContext("dispatchEngine.install(schemaJSON)", engine);
    await waitFor(() => runInContext("dispatchEngine.ready()", engine));
    const block = { type: "paragraph", content: [{ type: "text", text: "One & two words" }] };
    const changes = [{ from: 7, to: 10, with: "**2**" }];
    const given = { block, markdown: "One \\& two words", changes };
    const request = JSON.stringify({ op: "edit blocks", blocks: [given] });
    const answer = runInContext(`dispatchEngine.call(${JSON.stringify(request)})`, engine);
    expect(JSON.parse(answer)).toMatchObject({ parts: [{ same: true }] });
  });
});
