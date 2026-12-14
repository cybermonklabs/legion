import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { createParityEngine, type ReadPolicy } from "./engine.ts";

const strict: ReadPolicy = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: true,
};

test("a host refusal reaches the comparison as its message", async () => {
  const engine = await createParityEngine(resolve(import.meta.dir, "../.."), "host");
  const answer = engine.read("<div>\nblock\n</div>\n", strict);
  expect("refusal" in answer).toBe(true);
  if (!("refusal" in answer)) return;
  expect(typeof answer.refusal).toBe("string");
  expect(answer.refusal.length).toBeGreaterThan(0);
  const read = engine.read("A paragraph.\n", strict);
  expect("doc" in read).toBe(true);
});

test("ids the host mints take the run's counter, and a written id stays", async () => {
  const engine = await createParityEngine(resolve(import.meta.dir, "../.."), "host");
  const markdown = "First.\n\nSecond.\n\n:::callout{#written-id}\nInside.\n:::\n";
  const ids = [0, 1].map(() => {
    const read = engine.read(markdown, strict);
    if (!("doc" in read)) throw Error("the host refused a plain document");
    return (read.doc.content ?? []).map((block) => block.attrs?.blockId);
  });
  expect(ids[0]).toEqual(["engine-minted-000001", "engine-minted-000002", "written-id"]);
  expect(ids[1]).toEqual(ids[0]);
});

test("the parity writer names the actual caller whose frozen bytes it writes", async () => {
  for (const [kind, caller, markdown] of [
    ["host", "server", "[section:alpha](h2:abc)\n"],
    ["headless", "browser", "[section\\:alpha](h2\\:abc)\n"],
  ] as const) {
    const engine = await createParityEngine(resolve(import.meta.dir, "../.."), kind);
    expect(engine.writerCaller).toBe(caller);
    const read = engine.read("[section:alpha](h2:abc)\n", strict);
    if (!("doc" in read)) throw new Error(JSON.stringify(read));
    expect(engine.write(read.doc)).toEqual({ markdown });
  }
});
