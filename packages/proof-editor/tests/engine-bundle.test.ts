import { beforeEach, describe, expect, test } from "bun:test";
import "../src/engine-bundle.js";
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

  test.each(["nothing", "toString", undefined])("names an op that no module has: %p", (op) => {
    expect(call({ op })).toMatchObject({ error: { message: `the engine has no op ${op}` } });
  });

  test("answers the message of what the call threw, and the next call as ever", () => {
    expect(
      call({ op: "edit", parts: [{ markdown: "a", opens: true, find: "b", with: "c" }] })
    ).toMatchObject({ error: { message: "the quote stands 0 times in its block" } });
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
