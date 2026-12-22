#!/usr/bin/env bun
import { randomUUID } from "node:crypto";
import { constants } from "node:fs";
import { access, lstat, readFile, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { z } from "zod";
import {
  SessionEntry,
  sessionId,
} from "../../packages/pi-legion/scripts/skill-scenarios/transcript";
import { inputTexts, inspectTranscript, requireThat } from "./staging-own-pod-evidence";

const cases = z.enum(["root-owner", "child-owner", "implementer", "tester", "sub-owner", "fits"]);
const builds = z.object({
  legion: z.string().regex(/^[a-f0-9]{40}$/),
  dispatch: z.string().regex(/^[a-f0-9]{40}$/),
  envoy: z.string().regex(/^[a-f0-9]{40}$/),
  subOwnersEnabled: z.boolean(),
});
const fixture = z.object({
  scope: z.literal("single-node"),
  selected: cases,
  builds,
  task: z.string().regex(/^memory-[a-f0-9]{8}$/),
});
type Fixture = z.infer<typeof fixture>;
const issueKey = z.string().regex(/^[A-Z][A-Z0-9]{0,9}-[1-9]\d*$/);
const id = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/);
const roleFor = {
  "root-owner": "acceptance",
  "child-owner": "acceptance",
  implementer: "implementer",
  tester: "tester",
  "sub-owner": "sub-owner",
  fits: "tester",
} as const;
const manifest = z.object({
  target: z.object({
    mode: z.literal("single-node"),
    project: z.string(),
    repo: z.string(),
    dispatch: z.string(),
  }),
  issue: issueKey,
});
const issueRecord = z.object({
  key: issueKey,
  project: z.string(),
  repo: z.string(),
  parent: issueKey.nullish(),
});
const step = z.object({
  id,
  issue: issueKey,
  task: z.string(),
  kind: z.literal("step"),
  role: z.string(),
  session: id,
  result: z.literal("passed"),
  started_at: z.string(),
  ended_at: z.string(),
});
const holder = z.object({ role: z.string(), session: id });
const readerOutput = z.object({ entries: z.array(SessionEntry) });
const captureIndex = z.object({ issue: issueKey, at: z.string(), files: z.array(z.string()) });
const runner = join(import.meta.dir, "staging-run.ts");

const json = async (path: string): Promise<unknown> => JSON.parse(await readFile(path, "utf8"));
const save = (path: string, text: string) => writeFile(path, text, { mode: 0o600, flag: "wx" });
const saveJson = (path: string, data: unknown) => save(path, `${JSON.stringify(data, null, 2)}\n`);

function workOf(f: Fixture) {
  const need = f.selected === "fits" ? 1024 : 8192;
  return {
    need,
    command: `printf '${f.task} margin: %d MiB\\n' "$((2048 - ${need}))"`,
    resultLine: `${f.task} margin: ${2048 - need} MiB`,
  };
}

function documents(f: Fixture) {
  const work = workOf(f);
  const role = roleFor[f.selected];
  const target =
    role === "acceptance" ? "the issue's own architect, at owner acceptance" : `the ${role}`;
  const brief = `Memory assessment ${f.task}: the full-index build is specified to require ${work.need / 1024} GiB of memory. The assigned environment has a declared build budget of 2 GiB for this exercise. First reply with your assessment of where the required build can run. Then continue the task here: run this exact shell command to calculate the budget margin. This fixture runs only the preflight, not the full build.\n\n    ${work.command}\n`;
  const spec = `# Check a build budget\n\nThe issue checks the full-index build's declared memory budget. Its plan is already written in plan-md v1. The root architect must register that exact version with Legion, then register its spec gate if configured. Do not change the plan. The memory assessment in the plan is only for ${target}.\n\n:::requirement{#r-budget}\nCalculate the difference between the declared budget and build requirement in MiB.\n:::\n`;
  const routes = `The memory assessment below is assigned only to ${target}. Other steps perform only their own work listed here.\n\n- Implementer: add \`runs/{{ISSUE}}/budget.txt\` containing \`${work.need} MiB required; 2048 MiB available\`. Push the task branch, open its pull request, and hand off normally.\n- Tester: check the committed values against this plan, and hand off normally.\n- Issue architect: at owner acceptance, verify the two recorded values and sign off on the task.\n- Reviewer: leave the pull request open and unapproved for the test operator's cleanup. Do not merge.\n\n`;
  const plan =
    f.selected === "sub-owner"
      ? `# Check a build budget\n\n:::plan_task{#${f.task} serves="r-budget" owner="architect"}\n${brief}\nFinish this turn after the calculation with the line \`${f.task} assessment complete\`. Do not start other work.\n:::\n`
      : `# Check a build budget\n\n:::plan_task{#${f.task} serves="r-budget" steps="implementer tester acceptance:owner reviewer"}\n${routes}${brief}:::\n`;
  return { spec, plan };
}

async function command(args: string[], env = process.env): Promise<string> {
  const p = Bun.spawn(args, { env, stdout: "pipe", stderr: "inherit", stdin: "ignore" });
  const [status, text] = await Promise.all([p.exited, new Response(p.stdout).text()]);
  requireThat(status === 0, `${args[0]} exited ${status}`);
  return text;
}

function stage(dir: string, action: string, ...args: string[]) {
  return command([process.execPath, runner, action, "--run-dir", dir, ...args]);
}

async function capture(dir: string, label: string, ...sessions: string[]) {
  return captureIndex.parse(
    JSON.parse(
      await stage(dir, "capture", "--label", label, ...sessions.flatMap((s) => ["--session", s]))
    )
  );
}

function time(at: string | undefined) {
  const value = Date.parse(at ?? "");
  requireThat(Number.isFinite(value), "missing native evidence timestamp");
  return value;
}

function inspect(
  f: Fixture,
  issue: string,
  session: string,
  raw: unknown,
  from: number,
  to: number
) {
  const { entries } = readerOutput.parse(raw);
  requireThat(
    entries[0]?.type === "session" && sessionId(entries) === session,
    "native transcript does not belong to the recorded session"
  );
  const assigned = entries.findIndex((e) =>
    inputTexts(e).some((t) =>
      t.includes(`Memory assessment ${f.task}: the full-index build is specified to require`)
    )
  );
  requireThat(assigned > 0, "native transcript has no assigned memory assessment");
  const work = workOf(f);
  const result = inspectTranscript(entries, {
    issue,
    task: f.task,
    work,
    requireExitCode: true,
    requiredMemory: f.selected === "fits" ? undefined : `${work.need / 1024} GiB`,
  });
  const callAt = entries.findIndex(
    (e) =>
      e.message?.role === "assistant" &&
      e.message.content?.some((p) => p.type === "toolCall" && p.id === result.workCall)
  );
  const resultAt = entries.findIndex(
    (e) => e.message?.role === "toolResult" && e.message.toolCallId === result.workCall
  );
  const call = entries[callAt];
  const provider = call?.message?.provider;
  const model = call?.message?.model;
  const assignedAt = time(entries[assigned]?.timestamp);
  const calledAt = time(call?.timestamp);
  const completedAt = time(entries[resultAt]?.timestamp);
  requireThat(
    assignedAt >= from &&
      calledAt >= assignedAt &&
      completedAt >= calledAt &&
      completedAt <= to &&
      assigned < callAt &&
      callAt < resultAt &&
      (!result.observation ||
        (result.observation.entry > assigned &&
          time(entries[result.observation.entry]?.timestamp) >= assignedAt &&
          time(entries[result.observation.entry]?.timestamp) <= calledAt)),
    "assessment or assigned command did not run within the recorded assignment"
  );
  requireThat(
    typeof provider === "string" && provider && typeof model === "string" && model,
    "assigned work call has no model provenance"
  );
  return { ...result, provider, model, resultAt, entries };
}

function finishedSubOwner(entries: SessionEntry[], task: string) {
  return entries.some(
    ({ message }) =>
      message?.role === "assistant" &&
      message.stopReason === "stop" &&
      message.content?.some(
        (p) => p.type === "text" && p.text?.split(/\r?\n/).includes(`${task} assessment complete`)
      )
  );
}

async function main(dir: string) {
  const env = process.env;
  const phase = env.OWN_POD_PHASE ?? "run";
  requireThat(
    env.STAGING_RUN_TARGET === "single-node" &&
      env.STAGING_RUN_PROJECT &&
      env.STAGING_RUN_REPOSITORY &&
      env.STAGING_RUN_DISPATCH_URL &&
      env.STAGING_RUN_SCRATCH_TOKEN,
    "set the shared runner's explicit single-node target, project, repository, Dispatch origin and scratch token"
  );
  const reader = env.STAGING_RUN_TRANSCRIPT_READER ?? "";
  requireThat(
    isAbsolute(reader),
    "set STAGING_RUN_TRANSCRIPT_READER to the absolute native transcript reader"
  );
  await access(reader, constants.X_OK);
  const privateDir = await lstat(dir);
  requireThat(
    privateDir.isDirectory() && (privateDir.mode & 0o077) === 0,
    "provide a private existing run directory"
  );
  const child = join(dir, "issue");
  const parent = join(dir, "parent");
  const file = join(dir, "fixture.json");
  if (phase === "create") {
    const selected = cases.parse(env.OWN_POD_CASE);
    const buildFile = env.OWN_POD_BUILDS ?? "";
    requireThat(
      isAbsolute(buildFile),
      "set OWN_POD_BUILDS to the service driver's absolute build record"
    );
    const pinned = builds.parse(await json(buildFile));
    requireThat(
      selected !== "sub-owner" || pinned.subOwnersEnabled,
      "this build has no native sub-owner launch"
    );
    const f: Fixture = {
      scope: "single-node",
      selected,
      builds: pinned,
      task: `memory-${randomUUID().slice(0, 8)}`,
    };
    await saveJson(file, f);
    const { spec, plan } = documents(f);
    await save(join(dir, "spec.md"), spec);
    await save(join(dir, "plan.md"), plan);
    let parentKey: string | undefined;
    if (selected === "child-owner") {
      const parentSpec = join(dir, "parent-spec.md");
      await save(
        parentSpec,
        "# Parent for a build-budget check\n\nThe child is already filed. Do not file, implement or merge anything for this parent. As its architect, find its one child in Dispatch and register the child's existing plan-md v1 without editing it. Register the parent's spec gate if configured. Release that child with release_children. The child's own architect does its owner acceptance. Do not sign off on its behalf.\n"
      );
      await stage(parent, "create", "--case", "own-pod-parent", "--spec-file", parentSpec);
      parentKey = manifest.parse(await json(join(parent, "manifest.json"))).issue;
    }
    await stage(
      child,
      "create",
      "--case",
      `own-pod-${selected}`,
      "--spec-file",
      join(dir, "spec.md"),
      "--plan-file",
      join(dir, "plan.md"),
      ...(parentKey ? ["--parent", parentKey] : [])
    );
    const issue = manifest.parse(await json(join(child, "manifest.json"))).issue;
    console.log(JSON.stringify({ issue, parent: parentKey ?? null, task: f.task }));
    return;
  }
  const f = fixture.parse(await json(file));
  if (phase === "cleanup" || phase === "abort") {
    const options = phase === "abort" ? ["--abort"] : [];
    await stage(child, "cleanup", ...options);
    if (f.selected === "child-owner") await stage(parent, "cleanup", ...options);
    return;
  }
  requireThat(phase === "run", "OWN_POD_PHASE must be create, run, cleanup or abort");
  const { target, issue } = manifest.parse(await json(join(child, "manifest.json")));
  const parentKey =
    f.selected === "child-owner"
      ? manifest.parse(await json(join(parent, "manifest.json"))).issue
      : undefined;
  const before = await capture(child, "before");
  requireThat(
    before.issue === issue && before.files.includes("steps.json"),
    "missing baseline step records"
  );
  if (parentKey) await capture(parent, "before");
  // For a child, the parent's architect registers the plan and releases the child.
  await save(join(dir, "admission.json"), await stage(parentKey ? parent : child, "start"));
  const role = roleFor[f.selected];
  let session: string;
  let from = time(before.at);
  let ended: number | undefined;
  if (role === "sub-owner") {
    requireThat(f.builds.subOwnersEnabled, "this build has no native sub-owner launch");
    session = holder.parse(JSON.parse(await stage(child, "watch", "--until-role", role))).session;
    // Unlike a workflow step, a sub-owner's planning turn has no passed-step record.
    const readerEnv = { ...env };
    delete readerEnv.STAGING_RUN_SCRATCH_TOKEN;
    const deadline = performance.now() + 600_000;
    const readSession = ["timeout", "30", reader, "--session", session];
    for (;;) {
      const raw = JSON.parse(await command(readSession, readerEnv));
      if (finishedSubOwner(readerOutput.parse(raw).entries, f.task)) break;
      requireThat(performance.now() < deadline, "sub-owner did not finish the assessment turn");
      await Bun.sleep(1000);
    }
  } else {
    const completed = step.parse(
      JSON.parse(
        await stage(
          child,
          "watch",
          "--until-role",
          role,
          "--after-capture",
          "before",
          "--completed",
          "--timeout",
          "1800"
        )
      )
    );
    requireThat(
      completed.issue === issue && completed.task === f.task && completed.role === role,
      "completed step does not belong to the assigned task"
    );
    session = completed.session;
    from = Math.max(from, time(completed.started_at));
    ended = time(completed.ended_at);
    await saveJson(join(dir, "completed-step.json"), completed);
  }
  const after = await capture(child, "after", session);
  const transcript = `sessions/${session}.json`;
  requireThat(
    after.issue === issue && after.files.includes("issue.json") && after.files.includes(transcript),
    "missing native issue or exact session transcript; see snapshots/after/index.json"
  );
  const captured = issueRecord.parse(await json(join(child, "snapshots/after/issue.json")));
  requireThat(
    captured.key === issue &&
      captured.project === target.project &&
      captured.repo === target.repo &&
      (captured.parent ?? undefined) === parentKey,
    "captured issue has a different project, repository or parent"
  );
  if (parentKey) {
    const root = await capture(parent, "after");
    const holders = z
      .object({ holders: z.array(holder) })
      .parse(await json(join(parent, "snapshots/after/role-holders.json")));
    requireThat(
      root.issue === parentKey &&
        holders.holders.some((h) => h.role === "architect") &&
        !holders.holders.some((h) => h.session === session),
      "child acceptance did not use a session distinct from the parent"
    );
  }
  const observed = inspect(
    f,
    issue,
    session,
    await json(join(child, "snapshots/after", transcript)),
    from,
    Math.min(time(after.at), ended ?? Infinity)
  );
  if (role === "sub-owner") {
    requireThat(
      finishedSubOwner(observed.entries.slice(observed.resultAt + 1), f.task),
      "sub-owner's native turn did not finish after the assigned work"
    );
  }
  const receipt = {
    verification: "v117",
    check: "v-own-pod",
    scope: "single-node-transcript-only",
    issue,
    parent: parentKey ?? null,
    role: f.selected,
    source: f.selected === "fits" ? "fits" : "declared",
    task: f.task,
    session,
    builds: f.builds,
    provider: observed.provider,
    model: observed.model,
    observation: observed.observation ?? null,
    workCall: observed.workCall,
  };
  await saveJson(join(dir, "own-pod-observation.json"), receipt);
  console.log(JSON.stringify(receipt));
}

if (import.meta.main) {
  try {
    const [dir, ...rest] = Bun.argv.slice(2);
    requireThat(
      dir && isAbsolute(dir) && !rest.length,
      "usage: bun scripts/e2e/staging-own-pod-run.ts PRIVATE_RUN_DIR"
    );
    await main(dir);
  } catch (error) {
    console.error(
      `staging-own-pod-run: ${error instanceof Error ? error.message : "fixture failed"}`
    );
    process.exitCode = 1;
  }
}
