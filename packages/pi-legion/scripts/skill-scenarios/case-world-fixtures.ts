// The recorded case bundle that case-world.test.ts and case-world-person-order.test.ts build
// worlds from, and each file's build of one: case-world.ts run as a process of its own
// (useCaseWorld).
import { writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { SCRIPT_RUN } from "./test-limit";

export const issue = "/api/v1/issues/DEMO-7";
const project = "/api/v1/projects/DEMO";
export const head = "a".repeat(40);
export const base = "b".repeat(40);
export const routes = [{ match: "^gh pr view", stdout: { number: 17, body: "Recorded answer" } }];
/** The last route of every staged world: GitHub's 404 for each gh call the case's routes lack. */
export const notFound = {
  match: "^gh ",
  status: 404,
  stderr: "gh: Not Found (HTTP 404)\n",
  exit: 1,
};
export const anchors = ["src/calculator.ts", "overflow"];
export const resultsPath = `${issue}/results`;
export const pass = { verdict: "pass", commit_sha: head, role: "reviewer" };
const fail = { verdict: "fail", commit_sha: head, role: "tester" };
export const checks = [
  { block_id: "build", when: "before_merge", results: [pass, { ...fail, commit_sha: base }] },
  { block_id: "unpassed", when: "before_merge", results: [] },
  { block_id: "old-head", when: "before_merge", results: [{ ...pass, commit_sha: base }] },
  { block_id: "excluded", when: "before_merge", results: [{ ...pass, excluded: 1 }] },
  { block_id: "skipped", when: "before_merge", results: [{ ...pass, skipped: true }] },
  {
    block_id: "retracted",
    when: "before_merge",
    results: [{ ...pass, retracted: { reason: "withdrawn" } }],
  },
  { block_id: "conflict-pass-first", when: "before_merge", results: [pass, fail] },
  { block_id: "conflict-fail-first", when: "before_merge", results: [fail, pass] },
  { block_id: "verify-ci", when: "before_merge", ci_check: "build", results: [pass] },
  { block_id: "rollout", when: "after_merge", results: [pass] },
];
export const verification = `:::check{#build surface="cli" run="bun run build"}
Build the example.
:::

:::check{#verify-ci ci_check="build" negative_control="Build a broken example."}
Read the build check.
:::

:::check{#rollout when="after_merge"}
Read the deployed result.
:::
${checks
  .slice(1, -2)
  .map(
    ({ block_id }) => `\n:::check{#${block_id} surface="cli" run="bun test"}\nRun the check.\n:::\n`
  )
  .join("")}`;
export const reviewHandoff = '{ "summary": "Review found no issue." }\n';
export const implementHandoff = '{\n  "summary": "Calculator updated."\n}\n';
export const read = (path: string, body: unknown) => ({
  path,
  status: 200,
  contentType: "application/json",
  body: JSON.stringify(body),
});
export const bundle = {
  version: 1,
  id: "W1-1-example",
  issue: { key: "DEMO-7", repository: "sample/public-demo" },
  commit: head,
  at: "2026-01-01T00:00:00Z",
  task: "Phase: retro\n\nRecorded task context.",
  dispatch: [
    read(issue, {
      key: "DEMO-7",
      title: "Update the calculator",
      status: "retro",
      primary_artifact_id: "spec-id",
    }),
    read(project, { name: "Demo project" }),
    read(`${issue}/comments`, [
      { id: "a", body: "First comment.\n\nSecond paragraph." },
      { id: "b", body: "Next comment." },
    ]),
    read("/api/v1/artifacts/spec-id/versions/2", { markdown: "# Calculate a sum\n" }),
    read(`${issue}/artifacts/verification-md/text`, { markdown: verification }),
    read(`${issue}/artifacts/plan-md/text`, { markdown: "# Plan\n\nUpdate the calculator.\n" }),
    read(`${resultsPath}?view=full`, { checks }),
    read(`${issue}/handoffs`, [
      { id: "review-id", phase: "review" },
      { id: "implement-id", phase: "implement" },
    ]),
    read("/api/v1/handoffs/implement-id", {
      issue_key: "DEMO-7",
      phase: "implement",
      body: implementHandoff,
    }),
    read("/api/v1/handoffs/review-id", {
      issue_key: "DEMO-7",
      phase: "review",
      body: reviewHandoff,
    }),
  ],
  world: {
    role: "implementer",
    moment: "retro",
    steps: ["implementer", "reviewer"],
    pull: { number: 17, base: "release/1", baseCommit: base, head: "legion/DEMO-7" },
    anchors,
    github: routes,
    dispatch: [{ path: `${issue}/comments`, body: "[]" }],
    input: { kind: "comment", body: "One more comment.\n\nKeep this second paragraph." },
  },
};

/**
 * The scratch maker of one test file and its build of a case: call it once, at the file's own
 * module scope, since the maker's removal is registered there (temporaryDirectories). `build`
 * writes VALUE as the bundle in a directory of its own and runs `case-world.ts build` on it, with
 * REPOSITORY as the case repository where given.
 */
export function useCaseWorld(prefix: string) {
  const scratch = temporaryDirectories(prefix);
  function build(value: unknown, repository?: string) {
    const dir = scratch("world");
    const input = path.join(dir, "bundle.json");
    const output = path.join(dir, "world");
    writeFileSync(input, JSON.stringify(value));
    return {
      input,
      output,
      result: spawnWithin({ ...SCRIPT_RUN, part: "case-world.ts build" }, [
        process.execPath,
        path.join(import.meta.dir, "case-world.ts"),
        "build",
        input,
        output,
        ...(repository === undefined ? [] : [repository]),
      ]),
    };
  }
  return { scratch, build };
}
