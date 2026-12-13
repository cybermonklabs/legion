import { expect, test } from "bun:test";
import { setImmediate as nextTurn } from "node:timers/promises";
import { createHeadlessProof } from "../lib-headless.js";

test("a reused headless writer releases each completed document", async () => {
  const engine = await createHeadlessProof();
  const write = () => {
    const doc = engine.schema.node("doc", null, [
      engine.schema.node("paragraph", null, [engine.schema.text("x")]),
    ]);
    expect(engine.serializeMarkdown(doc)).toBe("x\n");
    return new WeakRef(doc);
  };
  const first = write();
  await nextTurn();
  Bun.gc(true);
  expect(first.deref()).toBeUndefined();
  expect(() => engine.serializeMarkdown({} as never)).toThrow();
  const next = write();
  await nextTurn();
  Bun.gc(true);
  expect(next.deref()).toBeUndefined();
});
