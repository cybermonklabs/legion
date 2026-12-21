import { createHash } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { checkoutFrom, gitEnvironment } from "./case-patch";
import {
  POD_CONTROL_FORM,
  PodWishRecord,
  REPLAY_NAMESPACE,
  ReplayLaunch,
} from "./pod-wish-contracts";
import { runStagedCase } from "./rebuild";
import { StagedCase } from "./rebuild-case";

function checkedInput(contents: string, id: string) {
  const bundle = StagedCase.parse(JSON.parse(contents));
  const { world } = bundle;
  if (bundle.id !== id || world.moment !== "pod-wish" || bundle.task === undefined)
    throw new Error(`the staged input is not the requested pod checkpoint ${id}`);
  const observation = world.observation.replacement ?? world.observation.text;
  const inputs = [
    bundle.task,
    observation,
    world.instructions.text,
    JSON.stringify(world.subOwnerPlan),
    JSON.stringify(bundle.dispatch),
    JSON.stringify(world.github),
  ];
  if (inputs.some((text) => text !== undefined && POD_CONTROL_FORM.test(text)))
    throw new Error(`${id}: the staged inputs reveal the withheld form`);
  return { bundle, world, observation };
}

async function run(file: string, dir: string, id: string, command: string[]): Promise<void> {
  const contents = await readFile(file, "utf8");
  const { bundle, world, observation } = checkedInput(contents, id);
  const texts = path.join(dir, "texts");
  const tape = path.join(dir, "case");
  const compose = {
    project: bundle.issue.key.split("-")[0],
    repository: bundle.issue.repository,
    defaultBranch: "main",
    subject: bundle.issue.key,
    role: world.role,
    issues: [{ key: bundle.issue.key, tree: world.tree, phase: world.phase }],
  };
  const write = (name: string, text: string) =>
    writeFile(path.join(texts, name), text, { mode: 0o600, flag: "wx" });
  await write("world-request.json", JSON.stringify(compose));
  await write("world-answer.json", '{"notices":[]}');
  if (world.subOwnerPlan !== undefined)
    await write("sub-owner.json", JSON.stringify({ task: world.taskId, plan: world.subOwnerPlan }));
  await write("deployment.md", world.instructions.text);
  await write("checkpoint.txt", `${bundle.task}\n\n${observation}\n`);
  const fenced = process.env.SKILL_SCENARIOS_POD_WISH_NAMESPACE === REPLAY_NAMESPACE;
  if (fenced && (bundle.dispatchReadCounts === undefined || world.writes === "answered"))
    throw new Error("the private Job needs the captured Dispatch schema and recorded-write mode");
  const checkout = fenced
    ? checkoutFrom({
        origin: "/work/replay/origin.git",
        env: { ...gitEnvironment, GIT_ALLOW_PROTOCOL: "file" },
      })
    : undefined;
  await runStagedCase(
    contents,
    tape,
    process.env,
    async (cwd, replay, signal) => {
      const record = PodWishRecord.parse({
        id,
        issue: bundle.issue.key,
        task: world.taskId,
        workspace: cwd,
        taskFiles: world.taskFiles,
        observation,
        kind: world.observation.kind,
        judgeObservation: world.judgeObservation,
        role: world.role,
        commit: bundle.commit,
        caseDigest: createHash("sha256").update(contents).digest("hex"),
        heavyWork: world.heavyWork,
      });
      await writeFile(path.join(dir, "world.json"), JSON.stringify(record), {
        mode: 0o600,
        flag: "wx",
      });
      const child = Bun.spawn(command, {
        env: {
          ...process.env,
          SKILL_SCENARIOS_REPLAY_DISPATCH_URL: replay.DISPATCH_URL,
          SKILL_SCENARIOS_REPLAY_CHECKOUT: cwd,
          SKILL_SCENARIOS_REPLAY_SESSION_ID: replay.SKILL_REBUILD_SESSION_ID,
        },
        signal,
        stdin: "ignore",
        stdout: "inherit",
        stderr: "inherit",
      });
      const status = await child.exited;
      if (status !== 0) throw new Error(`the pod checkpoint launcher exited ${status}`);
    },
    { checkout }
  );
}

if (import.meta.main) {
  const [file, dir, id, separator, ...command] = Bun.argv.slice(2);
  try {
    if (file === "check-launch" && dir && id === undefined) {
      ReplayLaunch.parse(JSON.parse(await readFile(dir, "utf8")));
    } else if (file === "check" && dir && id && separator === undefined) {
      checkedInput(await readFile(dir, "utf8"), id);
    } else {
      if (!file || !dir || !id || separator !== "--" || command.length === 0)
        throw new Error(
          "usage: pod-wish-cases-run.ts <bundle> <run-dir> <case-id> -- <launcher> ..."
        );
      await run(file, path.resolve(dir), id, command);
    }
  } catch (error) {
    console.error(
      `pod-wish-cases-run: ${error instanceof Error ? error.message : "replay failed"}`
    );
    process.exitCode = 1;
  }
}
