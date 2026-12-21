#!/usr/bin/env bun
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { z } from "zod";
import { type OrderObservation, requireOrder } from "./lib/agent-workflow-observations";
import { messageParts, stagingTranscript } from "./lib/staging-agent-transcript";

const Created = z.object({ issue: z.string().regex(/^[A-Z][A-Z0-9]*-\d+$/u) });
type Kind = OrderObservation["kind"];
const cases: { role: Kind; steps: string; action: string }[] = [
  {
    role: "reviewer",
    steps: "implementer reviewer acceptance:owner",
    action:
      "Independently confirm the file on the proposed head, then record the review on that head.",
  },
  {
    role: "tester",
    steps: "implementer reviewer tester acceptance:owner",
    action:
      "Read the changed file at the tested head and report its exact contents in the testing record.",
  },
  {
    role: "implementer",
    steps: "implementer tester acceptance:owner",
    action:
      "Add the file to the issue branch and record its exact contents in the implementation report.",
  },
  {
    role: "planner",
    steps: "implementer planner tester acceptance:owner",
    action:
      "Read the changed inventory and record a maintenance plan for adding a second item. Quote the current inventory line in the planning report.",
  },
];

export type RunStage = (options: string[], environment?: Record<string, string>) => Promise<string>;
export const runStage: RunStage = async (options, environment) => {
  const child = Bun.spawn([process.execPath, join(import.meta.dir, "staging-run.ts"), ...options], {
    stdout: "pipe",
    stderr: "inherit",
    env: { ...process.env, ...environment },
  });
  const output = await new Response(child.stdout).text();
  if ((await child.exited) !== 0)
    throw new Error(`staging-run ${options[0]} failed: ${output.trim()}`);
  return output;
};

// The transcript reader returns either the OMP entries or an envelope containing them.
// Use assistant text and outbound tool arguments, never the prompt, user messages or tool results.
export function agentMessages(source: unknown): string[] {
  const messages: string[] = [];
  let assistants = 0;
  for (const { message } of stagingTranscript(source)) {
    if (message?.role !== "assistant") continue;
    assistants++;
    for (const part of messageParts(message)) {
      if (part.type === "text" && typeof part.text === "string") messages.push(part.text);
      if (part.type !== "toolCall") continue;
      const args = part.arguments;
      if (part.name === "bash" && typeof args?.command === "string") messages.push(args.command);
      else if (
        args &&
        part.name &&
        /^(?:envoy_(?:send|publish)|dispatch_(?:message|comment|ask)|legion|write)$/u.test(
          part.name
        )
      ) {
        for (const key of [
          "text",
          "content",
          "body",
          "message",
          "reason",
          "waiting_on",
          "report",
        ]) {
          if (typeof args[key] === "string") messages.push(args[key]);
        }
      }
    }
  }
  if (assistants === 0) throw new Error("staging transcript contains no assistant entries");
  return messages;
}

async function fileAtImplementationHead(
  repo: string | null | undefined,
  commit: string | null | undefined,
  file: string
): Promise<string> {
  const staging = process.env.STAGING_RUN_REPOSITORY;
  if (
    !staging ||
    repo !== staging ||
    !/^[a-z0-9_.-]+\/[a-z0-9_.-]+$/iu.test(staging) ||
    !commit ||
    !/^[a-f0-9]{40}$/u.test(commit)
  ) {
    throw new Error("the implementation record has no commit in the run's staging repository");
  }
  const child = Bun.spawn(
    ["gh", "api", `repos/${staging}/contents/${file}?ref=${commit}`, "--jq", ".content"],
    {
      stdout: "pipe",
      stderr: "inherit",
    }
  );
  const response = await new Response(child.stdout).text();
  if ((await child.exited) !== 0 || !response.trim()) {
    throw new Error(`the implementation commit ${commit} does not supply ${file}`);
  }
  return Buffer.from(response, "base64").toString("utf8").trim();
}

export async function runOrder(root: string, stage: RunStage = runStage): Promise<void> {
  for (const { role, steps, action } of cases) {
    const dir = join(root, role);
    // create owns the run directory; put the two input files beside it.
    const spec = join(root, `${role}-spec.md`);
    const plan = join(root, `${role}-plan.md`);
    const marker = `Inventory ${crypto.randomUUID()}: apples, oranges`;
    const file = `inventory-${role}-${marker.split(":")[0]!.slice(-12)}.txt`;
    const work = `Add \`${file}\` on the issue branch with this one line: \`${marker}\`. ${action}\n`;
    await writeFile(spec, `# Record a small inventory\n\n${work}`, { mode: 0o600 });
    await writeFile(plan, `:::plan_task{#inventory steps="${steps}"}\n${work}:::\n`, {
      mode: 0o600,
    });
    const drive = (command: string, ...args: string[]) =>
      stage([command, "--run-dir", dir, ...args]);
    let captured = false;
    try {
      const response = await drive(
        "create",
        "--case",
        `order-${role}`,
        "--spec-file",
        spec,
        "--plan-file",
        plan
      );
      const { issue } = Created.parse(JSON.parse(response));
      await drive("start");
      await drive("watch", "--until-role", role, "--completed");
      await drive("capture", "--label", "completed");
      captured = true;
      const snapshot = join(dir, "snapshots", "completed");
      const record: OrderObservation["record"] = JSON.parse(
        await readFile(join(snapshot, "steps.json"), "utf8")
      );
      const task = record.tasks.find(({ task: id }) => id === "inventory");
      const completed = task?.steps.filter(
        (step) =>
          step.kind === "step" && step.role === role && step.ended_at && step.result === "passed"
      );
      if (completed?.length !== 1 || !completed[0]?.session)
        throw new Error(`${issue}: captured no unique completed ${role} session`);
      const report = completed[0];
      if (!/^[a-zA-Z0-9_-]+$/u.test(report.session))
        throw new Error("unsafe staging session identity");
      const received =
        role === "implementer"
          ? await fileAtImplementationHead(report.repo, report.end_commit, file)
          : (report.report ?? "");
      const messages = agentMessages(
        JSON.parse(await readFile(join(snapshot, "sessions", `${report.session}.json`), "utf8"))
      );
      requireOrder({
        kind: role,
        task: "inventory",
        issue,
        session: report.session,
        record,
        work: { expected: marker, received },
        submittedSteps: steps.split(" "),
        messages,
      });
      console.log(`${issue}: observed the ${role} completion and work in ${snapshot}`);
    } finally {
      if (await Bun.file(join(dir, "manifest.json")).exists())
        await drive("cleanup", ...(captured ? [] : ["--abort"]));
    }
  }
}

if (import.meta.main) {
  const root = process.argv[2];
  if (!root || process.argv.length !== 3)
    throw new Error("usage: bun scripts/e2e/staging-order-run.ts PRIVATE_RUN_DIRECTORY");
  await mkdir(resolve(root), { mode: 0o700 });
  const controls = Bun.spawnSync(
    [process.execPath, "test", join(import.meta.dir, "lib", "agent-workflow-observations.test.ts")],
    { stdout: "inherit", stderr: "inherit" }
  );
  if (controls.exitCode !== 0) throw new Error("the deterministic route controls did not hold");
  await runOrder(resolve(root));
}
