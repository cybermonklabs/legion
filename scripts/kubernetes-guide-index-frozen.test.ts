// Holds the Kubernetes index and the ways-back guide to the entries they already hold, so a change
// that documents a new section or a new migration writes its own file (bun test
// scripts/kubernetes-guide-index-frozen.test.ts) and in CI through Bazel.
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

const REPO_ROOT = resolve(import.meta.dir, "..");
const KUBERNETES_DOC = "docs/kubernetes.md";
const WAYS_BACK_DOC = "docs/kubernetes/the-ways-back-a-rollback-runs.md";
/** The index lines the guide held when it was frozen, in the order it holds them. */
const FROZEN_INDEX = "scripts/testdata/kubernetes-guide-index-frozen.txt";

/** A line that points at a page under `docs/kubernetes/` or `docs/rollbacks/`. */
const POINTER = /]\((?:kubernetes|rollbacks)\//;

/** A paragraph that gives one migration's place in a rollback, which its own page holds. */
const MIGRATION_PARAGRAPH = /^When a rollback removes /;

function read(file: string) {
  return readFileSync(resolve(REPO_ROOT, file), "utf8");
}

/** The guide's headings and pointer lines: the lines a new section or migration would add. */
function indexLines(text: string): string[] {
  return text.split("\n").filter((line) => line.startsWith("#") || POINTER.test(line));
}

/** Each index line `frozen` holds that `text` lost, and each one `text` adds. */
function indexDrift(text: string, frozen: string[]): string[] {
  const lines = indexLines(text);
  return [
    ...frozen.filter((line) => !lines.includes(line)).map((line) => `lost: ${line}`),
    ...lines.filter((line) => !frozen.includes(line)).map((line) => `added: ${line}`),
  ];
}

function frozenIndex(): string[] {
  const lines = read(FROZEN_INDEX).split("\n").filter(Boolean);
  if (lines.length === 0) throw new Error(`${FROZEN_INDEX} froze no index line`);
  return lines;
}

test("the Kubernetes index gains no heading and no pointer line", () => {
  const frozen = frozenIndex();
  const text = read(KUBERNETES_DOC);
  expect(indexDrift(text, frozen)).toEqual([]);
  // A repeat of a frozen line is an addition the comparison above reads as held.
  expect(indexLines(text).length).toBe(frozen.length);

  const heading = `${text}\n#### Rolling back the release that plants a heading\n`;
  expect(indexDrift(heading, frozen)).toEqual([
    "added: #### Rolling back the release that plants a heading",
  ]);
  const pointer = `${text}\nIts steps are in [\`docs/rollbacks/sections/planted.md\`](rollbacks/sections/planted.md#planted).\n`;
  expect(indexDrift(pointer, frozen)).toEqual([
    "added: Its steps are in [`docs/rollbacks/sections/planted.md`](rollbacks/sections/planted.md#planted).",
  ]);
  expect(indexLines(`${text}\n${indexLines(text)[0]}\n`).length).toBe(frozen.length + 1);
});

test("the ways-back guide gives no migration its own paragraph", () => {
  const text = read(WAYS_BACK_DOC);
  const paragraphs = (body: string) =>
    body.split("\n").filter((line) => MIGRATION_PARAGRAPH.test(line));
  expect(paragraphs(text)).toEqual([]);

  // The planted paragraph holds no link, as two of the three the guide held did not.
  const planted = `${text}\nWhen a rollback removes \`20261215160039_pod_resumes_woken_claim\`, its way back runs first.\n`;
  expect(paragraphs(planted)).toEqual([
    "When a rollback removes `20261215160039_pod_resumes_woken_claim`, its way back runs first.",
  ]);
});
