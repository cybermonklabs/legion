import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { parseManifest } from "./scored-runs-contracts";

const root = path.resolve(import.meta.dir, "../../../..");
const fresh = temporaryDirectories("own-work-controls");
const fn = scriptFunctions(path.join(import.meta.dir, "rig.sh"));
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
  const manifest = path.join(import.meta.dir, "controls", `${name}.txt`);
  const ops = parseManifest(readFileSync(manifest, "utf8"));
  const locations = ops.map((op) => [op.kind, "path" in op ? op.path : null] as const);
  expect(locations).toEqual([...expected]);
  const scratch = fresh();
  const repo = path.join(scratch, "repo");
  const work = path.join(scratch, "work");
  const env = {
    ...process.env,
    ...versionControlEnvironment(path.join(scratch, "home")),
    GIT_AUTHOR_NAME: "Fixture",
    GIT_AUTHOR_EMAIL: "fixture@example.invalid",
    GIT_COMMITTER_NAME: "Fixture",
    GIT_COMMITTER_EMAIL: "fixture@example.invalid",
  };
  const git = (...args: string[]) => {
    const result = Bun.spawnSync(["git", "-C", repo, ...args], { env });
    if (result.exitCode !== 0) throw new Error(result.stderr.toString());
    return result.stdout.toString().trim();
  };
  mkdirSync(repo);
  git("init", "--quiet", "--template=");
  const prompts = new Set(expected.map(([, file]) => file));
  for (const prompt of prompts) {
    const target = path.join(repo, prompt);
    mkdirSync(path.dirname(target), { recursive: true });
    copyFileSync(path.join(root, prompt), target);
  }
  git("add", "-A");
  const head = git("commit-tree", git("write-tree"), "-m", "Prompt fixtures");
  const script = [
    "set -e",
    ...["fail", "label_dir", "cmd_label_tree", "label_tree_apply", "label_tree_text"].map(fn),
    "root=$1 here=$2 rig_files=$2 work=$3 maps=$3/maps",
    'cmd_label_tree "$4" "$5" "$6"',
  ].join("\n");
  const applied = Bun.spawnSync(
    ["bash", "-c", script, "-", repo, import.meta.dir, work, name, head, manifest],
    { env }
  );
  expect(applied.exitCode, applied.stderr.toString()).toBe(0);
  const tree = path.join(work, "label-trees", name, "tree");
  const rendered = new Map(
    [...prompts].map((prompt) => [prompt, readFileSync(path.join(tree, prompt), "utf8")])
  );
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
