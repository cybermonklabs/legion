import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { parseManifest } from "./scored-runs-contracts";

const root = path.resolve(import.meta.dir, "../../../..");
const prompts = "packages/daemon/internal/prompts/";
const reviewer = `${prompts}roles/reviewer.md`;
const coreReviewer = `${prompts}roles/core/reviewer.md`;
const goReviewer = `${prompts}go/reviewer.md`;

test.each([
  [
    "own-work-main-reviewer",
    [
      ["replace", reviewer],
      ["replace", reviewer],
      ["replace", coreReviewer],
      ["replace", coreReviewer],
      ["replace", goReviewer],
    ],
  ],
  ["own-work-no-subagent", [["drop", reviewer]]],
  [
    "own-work-no-tester-pass-rules",
    [
      ["drop", `${prompts}roles/core/tester.md`],
      ["drop", `${prompts}roles/core/tester.md`],
    ],
  ],
  [
    "own-pass-no-pass-rules",
    [
      ["drop", coreReviewer],
      ["drop", coreReviewer],
    ],
  ],
] as const)("%s changes each named prompt passage exactly once", (name, expected) => {
  const manifest = readFileSync(path.join(import.meta.dir, "controls", `${name}.txt`), "utf8");
  const ops = parseManifest(manifest);
  const locations = ops.map((op) => [op.kind, "path" in op ? op.path : null] as const);
  expect(locations).toEqual([...expected]);
  const rendered = new Map<string, string>();
  for (const op of ops) {
    if (op.kind !== "drop" && op.kind !== "replace") throw new Error(op.text);
    const text = rendered.get(op.path) ?? readFileSync(path.join(root, op.path), "utf8");
    const from = readFileSync(
      path.join(import.meta.dir, op.kind === "drop" ? op.textFile : op.oldFile),
      "utf8"
    );
    expect(from, op.text).not.toBe("");
    expect(text.split(from).length - 1, op.text).toBe(1);
    const to =
      op.kind === "replace" ? readFileSync(path.join(import.meta.dir, op.newFile), "utf8") : "";
    rendered.set(
      op.path,
      text.replace(from, () => to)
    );
  }
  if (name === "own-work-main-reviewer") {
    for (const [prompt, text] of rendered) expect(text, prompt).not.toMatch(/your own commit/i);
    expect(rendered.get(reviewer)).toContain(
      "## Workspace restrictions\n\nCreate no commit and push nothing: your handoff is a record on the Dispatch issue, never a commit."
    );
    expect(rendered.get(coreReviewer)).toContain(
      "It is a finding like any other, and it requests changes."
    );
    expect(rendered.get(goReviewer)).toContain("requires a change to code or behavior.");
  }
});
