import { createHash, randomBytes } from "node:crypto";
import { createReadStream } from "node:fs";
import {
  cp,
  lstat,
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  rename,
  rm,
  writeFile,
} from "node:fs/promises";
import path from "node:path";
import { z } from "zod";
import {
  POD_WISH_ID,
  REPLAY_NAMESPACE,
  REPLAY_TURN_SECONDS,
  ReplayDeadline,
  ReplayLabel,
  ReplayLaunch,
  ReplayModel,
  ReplayRelay,
} from "./pod-wish-contracts";
import { outRefusal } from "./production-dispatch";
import { absolutePath, commitId } from "./record-values";
import { runFields } from "./run-names";
import { RunRow } from "./scored-runs-contracts";

const PART_BYTES = 1024 * 1024;
const MAX_BYTES = 128 * PART_BYTES;
const IMAGE = z.string().regex(/^[^@\s]+@sha256:[0-9a-f]{64}$/);
const QUANTITY = z.string().regex(/^[1-9][0-9]*(?:m|Mi|Gi)?$/);
const RESOURCES = {
  cpu: QUANTITY,
  memory: QUANTITY,
  disk: QUANTITY,
  seconds: ReplayDeadline,
};
const DIGEST = z.string().regex(/^[0-9a-f]{64}$/);
const JobInput = z.strictObject({
  name: z.string().regex(/^pod-wish-[0-9a-f]{16}$/),
  case: z.string().regex(POD_WISH_ID),
  image: IMAGE,
  commit: commitId,
  digest: DIGEST,
  bytes: z.number().int().positive().max(MAX_BYTES, "a replay bundle cannot exceed 128 MiB"),
  ...RESOURCES,
});
const Config = z.strictObject({
  image: IMAGE,
  product: commitId,
  base: ReplayRelay,
  model: ReplayModel,
  deniedPeers: absolutePath,
  tokenFile: absolutePath,
  collector: absolutePath,
  runs: absolutePath,
  ...RESOURCES,
});

export function replayJob(input: z.infer<typeof JobInput>) {
  const { image, name, commit, digest, bytes, cpu, memory, disk, seconds } = JobInput.parse(input);
  const resources = {
    requests: { cpu, memory, "ephemeral-storage": disk },
    limits: { cpu, memory, "ephemeral-storage": disk },
  };
  const securityContext = { allowPrivilegeEscalation: false, capabilities: { drop: ["ALL"] } };
  const sources = Array.from({ length: Math.ceil(bytes / PART_BYTES) }, (_, n) => {
    const part = `part-${String(n).padStart(4, "0")}`;
    return { secret: { name: `${name}-${part}`, items: [{ key: "part", path: part }] } };
  });
  return {
    apiVersion: "batch/v1",
    kind: "Job",
    metadata: {
      name,
      namespace: REPLAY_NAMESPACE,
      labels: { "builds.theorem.dev/pod-wish-case": input.case },
    },
    spec: {
      backoffLimit: 0,
      activeDeadlineSeconds: seconds,
      ttlSecondsAfterFinished: 3600,
      template: {
        metadata: { labels: { "builds.theorem.dev/pod-wish-replay": "true" } },
        spec: {
          serviceAccountName: "replay",
          automountServiceAccountToken: false,
          enableServiceLinks: false,
          restartPolicy: "Never",
          terminationGracePeriodSeconds: 120,
          runtimeClassName: "gvisor",
          securityContext: {
            runAsNonRoot: true,
            runAsUser: 1000,
            runAsGroup: 1000,
            fsGroup: 1000,
            seccompProfile: { type: "RuntimeDefault" },
          },
          initContainers: [
            {
              name: "prepare",
              image,
              resources,
              securityContext,
              command: ["python3", "-I", "-B", "/opt/pod-wish-replay/init.py"],
              env: [
                { name: "REPLAY_BUNDLE_SHA256", value: digest },
                { name: "REPLAY_GIT_COMMIT", value: commit },
              ],
              volumeMounts: [
                { name: "init", mountPath: "/opt/pod-wish-replay", readOnly: true },
                { name: "bundle", mountPath: "/run/pod-wish-input", readOnly: true },
                { name: "replay", mountPath: "/work/replay" },
              ],
            },
          ],
          containers: [
            {
              name: "replay",
              image,
              resources,
              securityContext,
              command: [
                "bash",
                "/opt/pod-wish/legion/packages/pi-legion/scripts/skill-scenarios/pod-wish-job.sh",
              ],
              env: [
                { name: "SKILL_SCENARIOS_POD_WISH_NAMESPACE", value: REPLAY_NAMESPACE },
                { name: "SKILL_SCENARIOS_TURN_TIMEOUT", value: String(REPLAY_TURN_SECONDS) },
              ],
              volumeMounts: [
                { name: "replay", mountPath: "/work/replay", readOnly: true },
                { name: "model", mountPath: "/run/pod-wish-model", readOnly: true },
              ],
            },
          ],
          volumes: [
            { name: "init", configMap: { name: "pod-wish-replay-init" } },
            { name: "bundle", projected: { sources } },
            { name: "replay", emptyDir: {} },
            { name: "model", secret: { secretName: `${name}-model` } },
          ],
        },
      },
    },
  };
}

async function attemptNames(runs: string, id: string, label: string) {
  return (await readdir(runs)).filter((run) => {
    const fields = runFields(run);
    return fields?.scenario === "pod-wish-cases" && fields.case === id && fields.label === label;
  });
}

async function restorePrior(source: string, destination: string, id: string, label: string) {
  await mkdir(source, { recursive: true, mode: 0o700 });
  await mkdir(path.join(destination, "runs"), { mode: 0o700, recursive: true });
  await mkdir(path.join(destination, "built-from"), { mode: 0o700 });
  let scored = 0;
  const names = await attemptNames(source, id, label);
  for (const run of names) {
    const from = path.join(source, run);
    if (!(await lstat(from)).isDirectory())
      throw new Error("prior run storage must be a directory");
    const row = RunRow.parse(JSON.parse(await readFile(path.join(from, "row.json"), "utf8")));
    if (row.run !== run) throw new Error("prior score names a different run");
    if (row.outcome === "scored") scored++;
    await cp(from, path.join(destination, "runs", run), {
      recursive: true,
      force: false,
      errorOnExist: true,
    });
    await cp(
      path.join(path.dirname(source), "built-from", run),
      path.join(destination, "built-from", run)
    );
  }
  return { scored, prior: names.length > 0 };
}

export async function mergeEvidence(
  stage: string,
  runs: string,
  id: string,
  label: string,
  count: number
) {
  const maps = path.join(stage, "maps");
  const source = path.join(maps, "runs");
  const names = await attemptNames(source, id, label);
  if (names.length !== (await readdir(source)).length)
    throw new Error("evidence includes another case or arm");
  const builtFrom = path.join(path.dirname(runs), "built-from");
  await mkdir(runs, { mode: 0o700, recursive: true });
  await mkdir(builtFrom, { mode: 0o700, recursive: true });
  if (!(await attemptNames(runs, id, label)).every((run) => names.includes(run)))
    throw new Error("the Job omitted a previous replay result");
  const additions: string[] = [];
  let scored = 0;
  for (const run of names) {
    const row = RunRow.parse(
      JSON.parse(await readFile(path.join(source, run, "row.json"), "utf8"))
    );
    if (
      row.run !== run ||
      row.case !== id ||
      row.label !== label ||
      row.scenario !== "pod-wish-cases"
    )
      throw new Error("the evidence row names another run");
    if (row.outcome === "scored") scored++;
    const suppliedBuild = await readFile(path.join(maps, "built-from", run));
    const target = path.join(runs, run);
    const existing = await lstat(target).catch((error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") return undefined;
      throw error;
    });
    if (existing === undefined) {
      additions.push(run);
      continue;
    }
    if (!existing.isDirectory()) throw new Error("existing replay run is not a directory");
    for (const file of row.outcome === "scored" ? ["row.json", "system-prompt.md"] : ["row.json"]) {
      const old = await readFile(path.join(target, file));
      const supplied = await readFile(path.join(source, run, file));
      if (!old.equals(supplied)) throw new Error("the Job changed a previous replay result");
    }
    if (!(await readFile(path.join(builtFrom, run))).equals(suppliedBuild))
      throw new Error("the Job changed a previous replay's build identity");
  }
  if (scored > count)
    throw new Error(`the replay returned ${scored} scored runs, expected at most ${count}`);
  for (const run of additions) {
    await rename(path.join(source, run), path.join(runs, run));
    await rename(path.join(maps, "built-from", run), path.join(builtFrom, run));
  }
  return scored;
}

async function command(argv: string[]) {
  const result = await Bun.spawn(argv, { stdin: "ignore", stdout: "inherit", stderr: "inherit" })
    .exited;
  if (result !== 0) throw new Error(`${path.basename(argv[0] ?? "command")} failed (${result})`);
}

async function collect(argv: string[], receiptFile: string) {
  const run = Bun.spawn(argv, { stdin: "ignore", stdout: "pipe", stderr: "inherit" });
  const [code, text] = await Promise.all([run.exited, new Response(run.stdout).text()]);
  if (code === 64 && text.trim() === "") {
    const refused = {
      code,
      evidence: "unavailable",
      jobOutcome: "NotCreated",
      cleanup: "not-needed",
    };
    await writeFile(receiptFile, JSON.stringify(refused), { mode: 0o600, flag: "wx" });
    return refused;
  }
  await writeFile(receiptFile, text, { mode: 0o600, flag: "wx" });
  const receipt = z
    .object({
      evidence: z.string(),
      jobOutcome: z.string(),
      cleanup: z.string(),
    })
    .parse(JSON.parse(text));
  return { ...receipt, code };
}

async function submit(configFile: string) {
  if (!process.env.LEGION_ISSUE || !process.env.KUBERNETES_SERVICE_HOST)
    throw new Error("submit from the authorized collection issue pod");
  const config = Config.parse(JSON.parse(await readFile(configFile, "utf8")));
  const refused = outRefusal(config.runs);
  if (refused !== undefined) throw new Error(refused);
  const input = absolutePath.parse(process.env.SKILL_SCENARIOS_POD_WISH_BUNDLE);
  const id = z.string().regex(POD_WISH_ID).parse(process.env.SKILL_SCENARIOS_POD_WISH_CASE);
  const launch = ReplayLaunch.parse({
    id,
    label: ReplayLabel.parse(process.env.SKILL_SCENARIOS_POD_WISH_LABEL),
    count: Number(process.env.SKILL_SCENARIOS_POD_WISH_COUNT),
    base: config.base,
    model: config.model,
    product: config.product,
    // This clock starts before Kubernetes can create the Job, including staging and scheduling.
    finishBefore: Math.floor(Date.now() / 1000) + config.seconds,
  });
  const { label, count } = launch;
  const name = `pod-wish-${randomBytes(8).toString("hex")}`;
  const base = path.dirname(config.runs);
  await mkdir(base, { recursive: true, mode: 0o700 });
  const receipts = path.join(base, "replay-jobs");
  await mkdir(receipts, { mode: 0o700, recursive: true });
  const incomplete = path.join(receipts, `${id}-${label}.unresolved`);
  await writeFile(incomplete, `${name}\n`, { mode: 0o600, flag: "wx" }).catch(
    (error: NodeJS.ErrnoException) => {
      if (error.code === "EEXIST")
        throw new Error(
          `prior submission for ${id}/${label} needs evidence recovery: ${incomplete}`
        );
      throw error;
    }
  );
  let scratch: string | undefined;
  let startedCollector = false;
  try {
    scratch = await mkdtemp(path.join(base, `${name}.`));
    const work = scratch;
    const inputs = path.join(work, "case");
    await mkdir(inputs, { mode: 0o700 });
    const prior = await restorePrior(config.runs, path.join(inputs, "prior", "maps"), id, label);
    if (count === 20 && prior.scored < 5)
      throw new Error("confirmation needs at least the original five scored head runs");
    if (prior.scored >= count) return;
    if (!prior.prior) await rm(path.join(inputs, "prior"), { recursive: true });
    await writeFile(path.join(inputs, "launch.json"), JSON.stringify(launch), { mode: 0o600 });
    await cp(config.deniedPeers, path.join(inputs, "denied-peers.json"));
    const bundle = path.join(work, "input.tar.gz");
    await command(["bash", path.join(import.meta.dir, "pod-wish-pack.sh"), input, inputs, bundle]);
    const hash = createHash("sha256");
    for await (const chunk of createReadStream(bundle)) hash.update(chunk);
    const { commit } = z
      .object({ commit: commitId })
      .parse(JSON.parse(await readFile(input, "utf8")));
    const job = replayJob({
      ...{ cpu: config.cpu, memory: config.memory, disk: config.disk, seconds: config.seconds },
      name,
      case: id,
      image: config.image,
      commit,
      digest: hash.digest("hex"),
      bytes: (await lstat(bundle)).size,
    });
    const jobFile = path.join(work, "job.json");
    await writeFile(jobFile, JSON.stringify(job), { mode: 0o600 });
    const evidence = path.join(work, "evidence");
    startedCollector = true;
    const receiptFile = path.join(receipts, `${name}.json`);
    const receipt = await collect(
      [
        "python3",
        "-B",
        config.collector,
        "--bundle",
        bundle,
        "--model-token-file",
        config.tokenFile,
        "--job",
        jobFile,
        "--evidence-dir",
        evidence,
      ],
      receiptFile
    );
    if (receipt.evidence !== "verified") {
      if (receipt.jobOutcome === "NotCreated") await rm(incomplete);
      throw new Error(`the Job did not return verified evidence; inspect ${receiptFile}`);
    }
    let scored: number;
    let unfinished: string[];
    let stop: "complete" | "launch-cap" | "deadline" | "interrupted";
    try {
      await command([
        "tar",
        "--no-same-owner",
        "--no-same-permissions",
        "-xzf",
        path.join(evidence, "evidence.tar.gz"),
        "-C",
        evidence,
      ]);
      const interrupted = z
        .strictObject({ unfinished: z.array(z.string()) })
        .parse(JSON.parse(await readFile(path.join(evidence, "unfinished.json"), "utf8")));
      unfinished = interrupted.unfinished;
      if (
        unfinished.some((run) => {
          const fields = runFields(run);
          return (
            fields?.scenario !== "pod-wish-cases" || fields.case !== id || fields.label !== label
          );
        })
      )
        throw new Error("the Job reported an interrupted run from another cell");
      stop = z
        .object({ stop: z.enum(["complete", "launch-cap", "deadline", "interrupted"]) })
        .parse(JSON.parse(await readFile(path.join(evidence, "batch.json"), "utf8"))).stop;
      await mkdir(path.join(evidence, "maps", "runs"), { recursive: true, mode: 0o700 });
      scored = await mergeEvidence(evidence, config.runs, id, label, count);
      await cp(
        path.join(evidence, "isolation.json"),
        path.join(receipts, `${name}-isolation.json`)
      );
      await cp(path.join(evidence, "batch.json"), path.join(receipts, `${name}-batch.json`));
      await cp(
        path.join(evidence, "unfinished.json"),
        path.join(receipts, `${name}-unfinished.json`)
      );
    } catch (error) {
      await cp(
        path.join(evidence, "evidence.tar.gz"),
        path.join(receipts, `${name}-evidence.tar.gz`)
      );
      throw error;
    }
    if (receipt.cleanup === "incomplete" || unfinished.length > 0)
      throw new Error(
        `saved ${scored} trials; resolve cleanup or interrupted runs using ${receiptFile}`
      );
    await rm(incomplete);
    if (stop === "launch-cap")
      throw new Error(
        `saved ${scored} of ${count} scored trials; the authorized launch cap is exhausted`
      );
    if (receipt.code !== 0 || scored < count)
      throw new Error(
        `saved ${scored} of ${count} scored trials; resume from the same runs directory`
      );
  } finally {
    if (scratch !== undefined) await rm(scratch, { recursive: true, force: true });
    if (!startedCollector) await rm(incomplete, { force: true });
  }
}

if (import.meta.main) {
  try {
    const [config, ...args] = Bun.argv.slice(2);
    if (!config || args.length > 0)
      throw new Error("usage: pod-wish-submit.ts <private Job configuration JSON>");
    await submit(config);
  } catch (error) {
    console.error(
      `pod-wish-submit: ${error instanceof Error ? error.message : "submission failed"}`
    );
    process.exitCode = 1;
  }
}
