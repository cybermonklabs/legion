import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runGuidance } from "./staging-guidance-run";

const settings = {
  STAGING_RUN_TARGET: "single-node",
  STAGING_RUN_PROJECT: "GUIDE",
  STAGING_RUN_REPOSITORY: "example/fixture",
  STAGING_RUN_DISPATCH_URL: "http://127.0.0.1:1",
  STAGING_RUN_SCRATCH_TOKEN: "test-token-not-used",
  STAGING_RUN_TRANSCRIPT_READER: "/test/transcript-reader",
};
const scratch = temporaryDirectories("staging-guidance-test");

for (const condition of ["guided", "unguided"] as const) {
  test(`single-node guidance can stage the ${condition} owner without admitting a prewritten plan`, async () => {
    const root = scratch(condition);
    const calls: string[] = [];
    await expect(
      runGuidance(root, { ...settings, STAGING_RUN_GUIDANCE_CASE: condition }, async (args) => {
        const [action] = args;
        const label = args[args.indexOf("--case") + 1];
        if (action === "create") {
          if (!label) throw new Error("create is missing its case label");
          calls.push(label);
          if (label === "guidance-prior-plan") {
            const planPath = args[args.indexOf("--plan-file") + 1];
            if (!planPath) throw new Error("the prior issue needs its fixture plan");
            const plan = await readFile(planPath, "utf8");
            expect(plan.trimEnd().split("\n")).toEqual([
              ':::plan_task{#inventory steps="implementer:inventory-builder tester acceptance:owner"}',
              expect.stringMatching(/^Write .* Push the task branch .* owner acceptance\.$/u),
              ":::",
            ]);
          }
          if (label === `guidance-${condition}`) {
            expect(args).not.toContain("--plan-file");
            if (condition === "unguided") {
              expect(args[args.indexOf("--parent") + 1]).toBe("GUIDE-2");
            }
            const specArg = args.indexOf("--spec-file");
            const specPath = args[specArg + 1];
            if (specArg < 0 || !specPath) throw new Error("create is missing its spec file");
            const spec = await readFile(specPath, "utf8");
            expect(spec).toContain("inventory.txt");
            expect(spec).not.toContain(":::plan_task");
            throw new Error("stop before issue admission");
          }
          return JSON.stringify({ issue: `GUIDE-${calls.length}` });
        }
        throw new Error(`unexpected ${action} before all issues have been created`);
      })
    ).rejects.toThrow("stop before issue admission");
    expect(calls).toEqual([
      "guidance-prior-plan",
      ...(condition === "unguided" ? ["guidance-parent"] : []),
      `guidance-${condition}`,
    ]);
  });
}

test("single-node guidance refuses missing transcript access before any issue writes", async () => {
  const root = scratch("missing-reader");
  let stageCalled = false;
  await expect(
    runGuidance(
      root,
      { ...settings, STAGING_RUN_GUIDANCE_CASE: "guided", STAGING_RUN_TRANSCRIPT_READER: "" },
      async () => {
        stageCalled = true;
        throw new Error("unexpected stage call");
      }
    )
  ).rejects.toThrow("STAGING_RUN_TRANSCRIPT_READER");
  expect(stageCalled).toBe(false);
});
