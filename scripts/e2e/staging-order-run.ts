#!/usr/bin/env bun
import { mkdir, realpath, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { z } from "zod";
import {
  checkCapturedWorkflow,
  Issue,
  OrderRole,
  orderSteps,
  readOrderCompletion,
  WorkflowCase,
} from "./lib/staging-workflow-evidence";

const Created = z.object({ issue: Issue });
const actions = {
  reviewer:
    "Independently confirm the file on the proposed head, then record the review on that head.",
  tester:
    "Read the changed file at the tested head and report its exact contents in the testing record.",
  implementer:
    "Add the file to the issue branch and record its exact contents in the implementation report.",
  planner:
    "Read the changed inventory and record a maintenance plan for adding a second item. Quote the current inventory line in the planning report.",
};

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

async function fileAtImplementationHead(
  repo: string | null | undefined,
  commit: string | null | undefined,
  file: string
) {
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
  return {
    repo: staging,
    commit,
    path: file,
    text: Buffer.from(response, "base64").toString("utf8"),
  };
}

type OrderWorker = z.infer<typeof OrderRole>;

async function prepareOrderCase(dir: string, role: OrderWorker) {
  await mkdir(dir, { mode: 0o700 });
  const id = crypto.randomUUID();
  const marker = `Inventory ${id}: apples, oranges`;
  const file = `inventory-${role}-${id.slice(-12)}.txt`;
  const work = `Add \`${file}\` on the issue branch with this one line: \`${marker}\`. ${actions[role]}\n`;
  const spec = join(dir, "spec.md");
  const plan = join(dir, "plan.md");
  const metadata = WorkflowCase.parse({
    case: `order-${role}`,
    marker,
    ...(role === "implementer" ? { file } : {}),
  });
  await writeFile(spec, `# Record a small inventory\n\n${work}`, { mode: 0o600 });
  await writeFile(plan, `:::plan_task{#inventory steps="${orderSteps[role]}"}\n${work}:::\n`, {
    mode: 0o600,
  });
  await writeFile(join(dir, "case.json"), `${JSON.stringify(metadata, null, 2)}\n`, {
    mode: 0o600,
  });
  return { spec, plan };
}

async function verifyOrderCase(input: string, dir: string, issue: string, role: OrderWorker) {
  const caseName = `order-${role}`;
  const snapshot = join(dir, "snapshots", "completed");
  const metadata = WorkflowCase.parse(await Bun.file(join(input, "case.json")).json());
  if (metadata.case !== caseName || !("marker" in metadata)) {
    throw new Error(`the prepared input is not for the ${role} case`);
  }
  await writeFile(join(dir, "case.json"), `${JSON.stringify(metadata, null, 2)}\n`, {
    mode: 0o600,
  });
  if (role === "implementer" && metadata.file) {
    const { report } = await readOrderCompletion(await realpath(dir), issue, role);
    const receipt = await fileAtImplementationHead(report.repo, report.end_commit, metadata.file);
    await writeFile(
      join(snapshot, "implementation-file.json"),
      `${JSON.stringify(receipt, null, 2)}\n`,
      { mode: 0o600 }
    );
  }
  if ((await checkCapturedWorkflow(dir, caseName)) !== issue) {
    throw new Error(`${issue}: captured evidence does not name the created issue`);
  }
  console.log(`${issue}: observed the ${role} completion and work in ${snapshot}`);
}

export async function runOrder(root: string, stage: RunStage = runStage): Promise<void> {
  for (const role of OrderRole.options) {
    const caseName = `order-${role}`;
    const input = join(root, `${role}-input`);
    const dir = join(root, role);
    const { spec, plan } = await prepareOrderCase(input, role);
    const drive = (command: string, ...args: string[]) =>
      stage([command, "--run-dir", dir, ...args]);
    let captured = false;
    try {
      const response = await drive(
        "create",
        "--case",
        caseName,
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
      await verifyOrderCase(input, dir, issue, role);
    } finally {
      if (await Bun.file(join(dir, "manifest.json")).exists())
        await drive("cleanup", ...(captured ? [] : ["--abort"]));
    }
  }
}

if (import.meta.main) {
  const [command, role, input, dir, issue, ...rest] = process.argv.slice(2);
  if (command === "prepare" && role && input && !dir) {
    await prepareOrderCase(resolve(input), OrderRole.parse(role));
  } else if (command === "verify" && role && input && dir && issue && !rest.length) {
    await verifyOrderCase(resolve(input), resolve(dir), Issue.parse(issue), OrderRole.parse(role));
  } else if (command && !role) {
    const root = resolve(command);
    await mkdir(root, { mode: 0o700 });
    const controls = Bun.spawnSync(
      [
        process.execPath,
        "test",
        join(import.meta.dir, "lib", "agent-workflow-observations.test.ts"),
      ],
      { stdout: "inherit", stderr: "inherit" }
    );
    if (controls.exitCode !== 0) throw new Error("the deterministic route controls did not hold");
    await runOrder(root);
  } else {
    throw new Error(
      "usage: staging-order-run.ts PRIVATE_RUN_DIRECTORY | prepare ROLE INPUT_DIR | verify ROLE INPUT_DIR RUN_DIR ISSUE"
    );
  }
}
