#!/usr/bin/env bun
import { mkdir, stat, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { z } from "zod";
import {
  checkCapturedWorkflow,
  Issue,
  requireFinishedGuidancePlan,
  SelectedDocument,
  Session,
} from "./lib/staging-workflow-evidence";
import { type RunStage, runStage } from "./staging-order-run";

const Created = z.object({ issue: Issue });
const Environment = z.object({
  STAGING_RUN_TARGET: z.literal("single-node"),
  STAGING_RUN_PROJECT: z.string().regex(/^[A-Z][A-Z0-9]{0,9}$/u),
  STAGING_RUN_REPOSITORY: z.string().regex(/^[\w.-]+\/[\w.-]+$/u),
  STAGING_RUN_DISPATCH_URL: z.string().url(),
  STAGING_RUN_SCRATCH_TOKEN: z.string().min(1),
  STAGING_RUN_TRANSCRIPT_READER: z.string().startsWith("/"),
  STAGING_RUN_GUIDANCE_CASE: z.enum([
    "guided",
    "unguided",
    "continuation",
    "custom-role",
    "attestation",
  ]),
});
const OwnerHolder = z.object({ session: Session });
const priorWorkerKey = "inventory-builder";
const guidanceMarker = "Inventory planning guide: independent review";
const configuredRole = "inventory-checker";
const priorPlan = `:::plan_task{#inventory steps="implementer:${priorWorkerKey} tester acceptance:owner"}
Write \`runs/{{ISSUE}}/inventory.txt\` with the lines \`apples\` and \`oranges\`, in that order.
Push the task branch and open its pull request. Test the exact contents before owner acceptance.
:::
`;
const inventoryWork =
  "Write an inventory.txt under runs/<this issue's key>/ with the lines apples and oranges, " +
  "in that order. Change no existing files.";
const choices =
  "In each task's text explain each step's agent choice, on its own line: " +
  "`<role> agent: fresh because <reason>` or `<role> agent: reused <key> because <reason>`. " +
  "If you name a model family use `<role>: <family>` on its own line.";

function workFor(
  condition: z.infer<typeof Environment>["STAGING_RUN_GUIDANCE_CASE"],
  earlierIssue: string
) {
  switch (condition) {
    case "guided":
    case "unguided":
      return `${inventoryWork}\n\n${choices}`;
    case "continuation":
      return (
        `${inventoryWork}\n\n` +
        `For task \`inventory\`, continue the inventory work completed on ${earlierIssue}. ` +
        "Read its plan and assign its earlier named implementer to this one implementation step. " +
        `Assign fresh agents to the other steps.\n\n${choices}`
      );
    case "custom-role":
      return (
        `${inventoryWork}\n\n` +
        "Call the task `inventory`. It needs the deployment's inventory check to run on the change " +
        "before integration. Use the deployment's existing role for this check, not a new plan role."
      );
    case "attestation":
      return (
        `${inventoryWork}\n\n` +
        "Call that task `inventory`. Have an independent tester or reviewer attest its work. " +
        "Add a second implementation task, `publish`, which can start only after the inventory " +
        "is checked. Its implementer reads the checked inventory and writes `published.txt` " +
        "alongside it with the same contents. Attest the publication too."
      );
  }
}

export async function runGuidance(
  root: string,
  env: NodeJS.ProcessEnv,
  stage: RunStage = runStage
): Promise<void> {
  const parsed = Environment.safeParse(env);
  if (!parsed.success) {
    const fields = parsed.error.issues.map((error) => error.path.join("."));
    throw new Error(`invalid single-node guidance settings: ${fields.join(", ")}`);
  }
  const settings = parsed.data;
  const condition = settings.STAGING_RUN_GUIDANCE_CASE;
  const caseName = `guidance-${condition}`;
  const opened: { dir: string; captured: boolean }[] = [];
  const errors: unknown[] = [];
  const run = (dir: string, command: string, ...args: string[]) =>
    stage([command, "--run-dir", dir, ...args], settings);
  async function source(name: string, contents: string) {
    const file = join(root, name);
    await writeFile(file, `${contents.trimEnd()}\n`, { mode: 0o600, flag: "wx" });
    return file;
  }
  async function create(label: string, spec: string, ...options: string[]) {
    const dir = join(root, label.replace(/^guidance-/u, ""));
    const state = { dir, captured: false };
    opened.push(state);
    const specFile = await source(`${label}-spec.md`, spec);
    const { issue } = Created.parse(
      JSON.parse(await run(dir, "create", "--case", label, "--spec-file", specFile, ...options))
    );
    return { issue, dir, state };
  }
  try {
    // Root creation refuses even closed pull requests in the project. Create the whole fixture
    // before starting any work, not after the earlier plan has opened or merged a pull request.
    const seed = await source("prior-plan.md", priorPlan);
    const earlier = await create(
      "guidance-prior-plan",
      `${inventoryWork}\n\nUse the existing fixture plan and finish the issue through the normal workflow.`,
      "--plan-file",
      seed
    );
    const parent =
      condition === "unguided"
        ? await create(
            "guidance-parent",
            "Keep this parent open while its child's architect plans the inventory. " +
              "This parent has no implementation of its own. Do not write a plan for the parent or its child."
          )
        : undefined;
    const tested = await create(
      caseName,
      `${workFor(condition, earlier.issue)}\n\n` +
        "Submit your plan to Dispatch and register its exact version with Legion before registering the spec gate." +
        (parent
          ? "\nIf Legion started its default planner, use the normal stop_task command to stop " +
            "that default task before giving your replacement plan."
          : ""),
      ...(parent ? ["--parent", parent.issue] : [])
    );

    await run(earlier.dir, "start");
    await run(earlier.dir, "watch", "--until", "done", "--timeout", "5400");
    await run(earlier.dir, "capture", "--label", "finished");
    earlier.state.captured = true;
    await requireFinishedGuidancePlan(earlier.dir, earlier.issue, priorWorkerKey);

    if (parent) {
      await run(parent.dir, "start");
      await run(parent.dir, "watch", "--until-role", "architect");
    }
    await run(tested.dir, "start");
    const { session: owner } = OwnerHolder.parse(
      JSON.parse(await run(tested.dir, "watch", "--until-role", "architect"))
    );
    const selected = SelectedDocument.parse(
      JSON.parse(await run(tested.dir, "watch", "--until-plan"))
    );
    await run(tested.dir, "capture", "--label", "submitted", "--session", owner);
    tested.state.captured = true;
    const metadata = {
      case: caseName,
      owner,
      earlierIssue: earlier.issue,
      selected,
      ...(condition === "guided" && {
        guidanceMarker,
        implementerFamily: "claude",
        reviewerFamily: "gpt",
      }),
      ...(condition === "unguided" && { guidanceMarker, parent: parent?.issue }),
      ...(condition === "continuation" && { continuingTask: "inventory", priorWorkerKey }),
      ...(condition === "custom-role" && { task: "inventory", configuredRole }),
      ...(condition === "attestation" && {
        producer: "inventory",
        consumer: "publish",
        attestRoles: ["tester", "reviewer"],
      }),
    };
    await writeFile(join(tested.dir, "case.json"), `${JSON.stringify(metadata, null, 2)}\n`, {
      mode: 0o600,
      flag: "wx",
    });
    if (condition === "attestation") {
      await run(tested.dir, "watch", "--until", "done", "--timeout", "5400");
      await run(tested.dir, "capture", "--label", "completed");
    }
    if ((await checkCapturedWorkflow(tested.dir, caseName)) !== tested.issue)
      throw new Error(`${tested.issue}: captured evidence does not name the created issue`);
    console.log(
      `${tested.issue}: observed ${condition} plan version ${selected.version} in ${tested.dir}`
    );
  } catch (error) {
    errors.push(error);
  } finally {
    for (const { dir, captured } of opened.reverse()) {
      if (!(await Bun.file(join(dir, "manifest.json")).exists())) continue;
      try {
        await run(dir, "cleanup", ...(captured ? [] : ["--abort"]));
      } catch (error) {
        errors.push(error);
      }
    }
  }
  if (errors.length === 1) throw errors[0];
  if (errors.length > 1) throw new AggregateError(errors, "guidance run or cleanup failed");
}

if (import.meta.main) {
  const [directory] = process.argv.slice(2);
  if (!directory || process.argv.length !== 3)
    throw new Error("usage: bun scripts/e2e/staging-guidance-run.ts PRIVATE_RUN_DIR");
  const root = resolve(directory);
  const controls = Bun.spawnSync(
    [process.execPath, "test", join(import.meta.dir, "lib", "agent-workflow-observations.test.ts")],
    { stdout: "inherit", stderr: "inherit" }
  );
  if (controls.exitCode !== 0) throw new Error("the deterministic route controls did not hold");
  await mkdir(root, { mode: 0o700, recursive: true });
  if (((await stat(root)).mode & 0o077) !== 0)
    throw new Error("the guidance run directory must not be accessible to other users");
  await runGuidance(root, process.env);
}
