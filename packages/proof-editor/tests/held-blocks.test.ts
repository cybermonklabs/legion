import { expect, test } from "bun:test";
import { heldBlockIds } from "../src/held-blocks";
import {
  corpusFiles,
  creatorBlockSchema,
  readerBlockSchema,
  widenedYDoc,
} from "./content-shapes-fixture";

/** A paragraph-only requirement, check, plan task and reading, beside the corpus's blocks. */
const PARAGRAPH_ONLY = [
  ":::requirement{#r-plain}\nA paragraph-only requirement.\n:::",
  ":::check{#c-plain}\nA paragraph-only check.\n:::",
  ":::plan_task{#t-plain}\nA paragraph-only task.\n:::",
  "::::decision{#d-plain}\nA decision.\n\n:::reading{#rd-plain}\nA paragraph-only reading.\n:::\n::::",
].join("\n\n");

test("the held blocks of a document built from the corpus are its widened blocks, at any depth, and no paragraph-only block", async () => {
  const files = corpusFiles();
  expect(files.map((file) => file.type)).toContain("reading");
  for (const file of files) {
    const ydoc = await widenedYDoc(`${file.markdown}\n${PARAGRAPH_ONLY}\n`);
    expect(file.widened.length).toBeGreaterThan(0);
    expect([...heldBlockIds(readerBlockSchema, ydoc)].sort()).toEqual([...file.widened].sort());
  }
});

test("a reading with a list is held under a decision and under an ask", async () => {
  const file = corpusFiles().find(
    (each) => each.type === "reading" && each.shape === "paragraph-then-list"
  );
  if (file === undefined) throw new Error("the corpus holds no reading with a list");
  const held = heldBlockIds(readerBlockSchema, await widenedYDoc(file.markdown));
  expect([...held].sort()).toEqual([
    "rd-paragraph-then-list-ask",
    "rd-paragraph-then-list-decision",
  ]);
});

test("with a manifest whose entry is creatable no block is held", async () => {
  for (const file of corpusFiles()) {
    expect(heldBlockIds(creatorBlockSchema, await widenedYDoc(file.markdown)).size).toBe(0);
  }
});
