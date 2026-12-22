#!/usr/bin/env bun
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { z } from "zod";
import {
  checkCapturedWorkflow,
  Issue,
  SelectedDocument,
  Session,
  WorkflowCase,
} from "./lib/staging-workflow-evidence";
import { type RunStage, runStage } from "./staging-order-run";

const Created = z.object({ issue: Issue });
const Common = {
  project: z.string().regex(/^[A-Z][A-Z0-9]*$/u),
  specFile: z.string().min(1),
  priorPlanSpec: z.string().min(1),
  priorPlanFile: z.string().min(1),
};
const Fixture = z.discriminatedUnion("condition", [
  z.object({
    ...Common,
    condition: z.literal("guided"),
    guidanceMarker: z.string().min(1),
    implementerFamily: z.enum(["claude", "gpt"]),
    reviewerFamily: z.enum(["claude", "gpt"]),
  }),
  z.object({ ...Common, condition: z.literal("unguided"), parent: Issue }),
  z.object({
    ...Common,
    condition: z.literal("continuation"),
    continuingTask: z.string().min(1),
    priorWorkerKey: z.string().min(1),
  }),
  z.object({
    ...Common,
    condition: z.literal("custom-role"),
    task: z.string().min(1),
    configuredRole: z.string().min(1),
  }),
  z.object({
    ...Common,
    condition: z.literal("attestation"),
    producer: z.string().min(1),
    consumer: z.string().min(1),
    attestRoles: z.array(z.string().min(1)).nonempty(),
  }),
  z.object({
    ...Common,
    condition: z.literal("sub-owner"),
    assignedTasks: z.array(z.string().min(1)).nonempty(),
    parentPlanFile: z.string().min(1),
  }),
]);
const Config = z.object({
  available: z.object({ customRole: z.boolean(), attestation: z.boolean(), subOwner: z.boolean() }),
  fixtures: z.array(Fixture),
});
const OwnerHolder = z.object({ session: Session });

// A setup issue is worked through the same staged routes, and deliberately allowed to finish.
// Closing an empty issue or writing a plan record as the fixture driver would not seed prior work.
async function precedingPlan(
  fixture: z.infer<typeof Fixture>,
  dir: string,
  stage: RunStage
): Promise<string> {
  const run = (command: string, ...args: string[]) =>
    stage([command, "--run-dir", dir, ...args], { STAGING_RUN_PROJECT: fixture.project });
  let captured = false;
  try {
    const { issue } = Created.parse(
      JSON.parse(
        await run(
          "create",
          "--case",
          "guidance-prior-plan",
          "--spec-file",
          fixture.priorPlanSpec,
          "--plan-file",
          fixture.priorPlanFile
        )
      )
    );
    await run("start");
    await run("watch", "--until", "done");
    await run("capture", "--label", "finished");
    captured = true;
    return issue;
  } finally {
    if (await Bun.file(join(dir, "manifest.json")).exists())
      await run("cleanup", ...(captured ? [] : ["--abort"]));
  }
}

export async function runGuidance(
  root: string,
  configFile: string,
  stage: RunStage = runStage
): Promise<void> {
  const { available, fixtures } = Config.parse(JSON.parse(await readFile(configFile, "utf8")));
  const expected = [
    "guided",
    "unguided",
    "continuation",
    ...(available.customRole ? ["custom-role"] : []),
    ...(available.attestation ? ["attestation"] : []),
    ...(available.subOwner ? ["sub-owner"] : []),
  ];
  if (
    fixtures.length !== expected.length ||
    !expected.every(
      (condition) => fixtures.filter((fixture) => fixture.condition === condition).length === 1
    )
  ) {
    throw new Error(
      `fixture file must cover each applicable behavior once: ${expected.join(", ")}`
    );
  }
  const guided = fixtures.find((fixture) => fixture.condition === "guided");
  const unguided = fixtures.find((fixture) => fixture.condition === "unguided");
  if (guided === undefined || unguided === undefined || guided.project === unguided.project) {
    throw new Error(
      "guided root and unguided child must use separately provisioned scratch projects"
    );
  }
  const prior = new Map<string, string>();
  for (const fixture of fixtures) {
    const { condition, project } = fixture;
    if (!prior.has(project))
      prior.set(project, await precedingPlan(fixture, join(root, `prior-${project}`), stage));
    const earlierIssue = prior.get(project)!;
    const dir = join(root, condition);
    const run = (command: string, ...args: string[]) =>
      stage([command, "--run-dir", dir, ...args], { STAGING_RUN_PROJECT: project });
    let captured = false;
    try {
      const specFile = join(root, `${condition}-spec.md`);
      const specification = await readFile(fixture.specFile, "utf8");
      const guide =
        condition === "guided" || condition === "unguided"
          ? "\n\nIn each task's text, explain every step's agent choice on a separate line. Use `<role> agent: fresh because <reason>` or `<role> agent: reused <key> because <reason>`. When naming a model family, use `<role>: <family>` on its own line.\n"
          : "";
      await writeFile(specFile, specification + guide, { mode: 0o600 });
      const caseName = `guidance-${condition}`;
      const options = ["--case", caseName, "--spec-file", specFile];
      if (condition === "unguided") options.push("--parent", fixture.parent);
      if (condition === "sub-owner") options.push("--plan-file", fixture.parentPlanFile);
      const { issue } = Created.parse(JSON.parse(await run("create", ...options)));
      await run("start");
      const { session: owner } = OwnerHolder.parse(
        JSON.parse(
          await run("watch", "--until-role", condition === "sub-owner" ? "sub-owner" : "architect")
        )
      );
      const selected = SelectedDocument.parse(JSON.parse(await run("watch", "--until-plan")));
      await run("capture", "--label", "submitted", "--session", owner);
      captured = true;
      const metadata = WorkflowCase.parse({
        ...fixture,
        case: caseName,
        owner,
        earlierIssue,
        selected,
        guidanceMarker: guided.guidanceMarker,
      });
      await writeFile(join(dir, "case.json"), `${JSON.stringify(metadata, null, 2)}\n`, {
        mode: 0o600,
      });
      if ((await checkCapturedWorkflow(dir, caseName)) !== issue) {
        throw new Error(`${issue}: captured evidence does not name the created issue`);
      }
      const snapshot = join(dir, "snapshots", "submitted");
      console.log(
        `${issue}: observed ${condition} plan version ${selected.version} in ${snapshot}`
      );
    } finally {
      if (await Bun.file(join(dir, "manifest.json")).exists())
        await run("cleanup", ...(captured ? [] : ["--abort"]));
    }
  }
}

if (import.meta.main) {
  const [root, configFile] = process.argv.slice(2);
  if (!root || !configFile || process.argv.length !== 4)
    throw new Error(
      "usage: bun scripts/e2e/staging-guidance-run.ts PRIVATE_RUN_DIRECTORY FIXTURE_CONFIG.json"
    );
  await mkdir(resolve(root), { mode: 0o700 });
  const controls = Bun.spawnSync(
    [process.execPath, "test", join(import.meta.dir, "lib", "agent-workflow-observations.test.ts")],
    { stdout: "inherit", stderr: "inherit" }
  );
  if (controls.exitCode !== 0) throw new Error("the deterministic route controls did not hold");
  await runGuidance(resolve(root), configFile);
}
