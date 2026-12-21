#!/usr/bin/env bun
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { z } from "zod";
import { type GuidanceObservation, requireGuidance } from "./lib/agent-workflow-observations";
import { messageParts, stagingTranscript } from "./lib/staging-agent-transcript";
import { type RunStage, runStage } from "./staging-order-run";

const Issue = z.string().regex(/^[A-Z][A-Z0-9]*-\d+$/u);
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
const Block = z.object({
  id: z.string(),
  type: z.string(),
  from: z.number().int().nonnegative(),
  to: z.number().int().positive(),
  attributes: z
    .array(z.object({ name: z.string(), value: z.union([z.string(), z.number()]) }))
    .nullish(),
});
const PlanVersion = z.object({
  number: z.number().int().positive(),
  markdown: z.string(),
  authors: z.array(z.object({ kind: z.string(), id: z.string().min(1) })),
  blocks: z.array(Block),
});
const SelectedDocument = z.object({
  artifact_id: z.string().min(1),
  version: z.number().int().positive(),
});
const RecordedPlan = z.object({
  issue: Issue,
  tasks: z.array(z.object({ document: SelectedDocument.nullish() })),
});
const ComposedPrompt = z.object({ composed_prompt: z.string().min(1) });
const OwnerHolder = z.object({ session: z.string().regex(/^[a-zA-Z0-9_-]+$/u) });

// The immutable version route lists typed blocks, not their paragraph children.
// Take each task's body from its own byte range in Dispatch's canonical rendering.
export function stagedPlanTasks(
  issue: string,
  markdown: string,
  blocks: z.infer<typeof Block>[]
): GuidanceObservation["tasks"] {
  const bytes = Buffer.from(markdown, "utf8");
  const reference = `dispatch://${issue}/artifact/plan-md#b-`;
  return blocks
    .filter(({ type }) => type === "plan_task")
    .map(({ id, from, to, attributes }) => {
      if (from >= to || to > bytes.length)
        throw new Error(`Dispatch task ${id} has an invalid byte range`);
      const lines = bytes.subarray(from, to).toString("utf8").trimEnd().split("\n");
      if (
        !/^\s*:{3,}\s*plan_task\b/u.test(lines[0] ?? "") ||
        !/^\s*:{3,}\s*$/u.test(lines.at(-1) ?? "")
      ) {
        throw new Error(`Dispatch task ${id}'s byte range does not name its canonical block`);
      }
      const steps = String(attributes?.find(({ name }) => name === "steps")?.value ?? "");
      const needs = String(attributes?.find(({ name }) => name === "needs")?.value ?? "");
      return {
        id,
        body: lines.slice(1, -1).join("\n"),
        steps: steps.split(/[\s+]+/u).filter(Boolean),
        needs: needs
          .split(/\s+/u)
          .filter((need) => need.startsWith(reference))
          .map((need) => need.slice(reference.length)),
      };
    });
}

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

// Pair the tool result to the call in the owner's own session. An invocation alone does not
// count: the output must be the live CLI's finished-plan line, not the opener's request text.
export function guidanceCalls(
  source: unknown,
  owner: string,
  project: string,
  era: string,
  issue: string,
  artifact: string,
  version: number
): GuidanceObservation["calls"] {
  const calls: GuidanceObservation["calls"] = [];
  const pending = new Map<string, "plans" | "submit">();
  for (const { message } of stagingTranscript(source)) {
    if (message?.role === "assistant") {
      for (const part of messageParts(message)) {
        if (part.type !== "toolCall" || !part.id) continue;
        const command = part.arguments?.command;
        if (
          (part.name === "dispatch_plans" && part.arguments?.project === project) ||
          (part.name === "bash" &&
            typeof command === "string" &&
            command.trim() === `dispatch plans --project ${project}`)
        ) {
          pending.set(part.id, "plans");
        } else if (
          (part.name === "dispatch_artifact" &&
            part.arguments?.issue === issue &&
            part.arguments?.name === "plan.md") ||
          (part.name === "dispatch_doc_edit" &&
            part.arguments?.issue === issue &&
            part.arguments?.artifact === "plan-md") ||
          (part.name === "bash" &&
            typeof command === "string" &&
            /^dispatch (?:artifact|doc-edit)\s/u.test(command.trim()) &&
            command.includes(issue) &&
            /\bplan(?:\.md|-md)\b/u.test(command))
        ) {
          pending.set(part.id, "submit");
        }
      }
    } else if (message?.role === "toolResult" && message.toolCallId) {
      const kind = pending.get(message.toolCallId);
      pending.delete(message.toolCallId);
      if (!kind || message.isError) continue;
      const output = messageParts(message)
        .flatMap(({ type, text }) => (type === "text" && text ? text : []))
        .join("\n");
      const lines = output.split("\n");
      if (
        kind === "plans" &&
        lines[0]?.startsWith(`${project}: `) &&
        lines.some(
          (line) => line.startsWith(`${era} closed `) && / plan (?:owner|default) \(/u.test(line)
        )
      ) {
        calls.push({
          kind,
          session: owner,
          status: 200,
          issues: [{ issue: era, plan: { source: "recorded" } }],
        });
      }
      if (
        kind === "submit" &&
        (output.startsWith("Uploaded plan.md as version ") || output.startsWith("Applied ")) &&
        new RegExp(`\\bversion ${version}(?!\\d)`, "u").test(output)
      ) {
        // The exact issued artifact/version is independently bound to this author by PlanVersion.
        calls.push({ kind, session: owner, status: 200, artifact, version });
      }
    }
  }
  return calls;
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
      const options = ["--case", `guidance-${condition}`, "--spec-file", specFile];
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
      const snapshot = join(dir, "snapshots", "submitted");
      const version = PlanVersion.parse(
        JSON.parse(await readFile(join(snapshot, "plan-version.json"), "utf8"))
      );
      const record = RecordedPlan.parse(
        JSON.parse(await readFile(join(snapshot, "steps.json"), "utf8"))
      );
      if (
        record.issue !== issue ||
        version.number !== selected.version ||
        !record.tasks.some(
          ({ document }) =>
            document?.artifact_id === selected.artifact_id && document.version === selected.version
        )
      ) {
        throw new Error(
          `${issue}: capture does not bind the immutable plan version selected by the daemon`
        );
      }
      const authors = version.authors.filter(({ kind }) => kind === "session");
      if (authors.length !== 1 || authors[0]?.id !== owner) {
        throw new Error(
          `${issue}: the selected version was not written by the tested owner session`
        );
      }
      const transcript = JSON.parse(
        await readFile(join(snapshot, "sessions", `${owner}.json`), "utf8")
      );
      if (condition === "guided" || condition === "unguided" || condition === "sub-owner") {
        const { composed_prompt: prompt } = ComposedPrompt.parse(transcript);
        const isGuided = prompt.includes(guided.guidanceMarker);
        if (condition === "guided" && !isGuided)
          throw new Error("guided owner did not receive its deployment's guidance");
        if (
          condition === "unguided" &&
          (isGuided || prompt.includes("# Plan guidance of this deployment ("))
        )
          throw new Error("unguided owner received the guided deployment's text");
      }
      const calls = guidanceCalls(
        transcript,
        owner,
        project,
        earlierIssue,
        issue,
        selected.artifact_id,
        version.number
      );
      const tasks = stagedPlanTasks(issue, version.markdown, version.blocks);
      requireGuidance({
        ...fixture,
        owner,
        issue,
        earlierIssue,
        calls,
        tasks,
        artifact: selected.artifact_id,
        version: version.number,
        markdown: version.markdown,
      });
      console.log(`${issue}: observed ${condition} plan version ${version.number} in ${snapshot}`);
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
