import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { ReplayLaunch } from "./pod-wish-contracts";
import { mergeEvidence, replayJob } from "./pod-wish-submit";

const image = `registry.example/replay@sha256:${"a".repeat(64)}`;
const manifest = {
  name: "pod-wish-1234567890abcdef",
  case: "pw1234567890abcdef",
  image,
  commit: "b".repeat(40),
  digest: "c".repeat(64),
  bytes: 1024 * 1024 + 1,
  cpu: "2",
  memory: "12Gi",
  disk: "8Gi",
  seconds: 3600,
};

test("private replay Job is Restricted and raw inputs are init-only", () => {
  const job = replayJob(manifest);
  expect(job.metadata.labels).toEqual({ "builds.theorem.dev/pod-wish-case": "pw1234567890abcdef" });
  expect(job.metadata.namespace).toBe("builds-pod-wish-replay");
  const pod = job.spec.template.spec;
  expect(pod.automountServiceAccountToken).toBe(false);
  expect(pod).toMatchObject({ terminationGracePeriodSeconds: 120 });
  expect(pod.securityContext).toMatchObject({
    runAsNonRoot: true,
    seccompProfile: { type: "RuntimeDefault" },
  });
  expect(pod.initContainers[0]?.securityContext).toMatchObject({
    allowPrivilegeEscalation: false,
    capabilities: { drop: ["ALL"] },
  });
  expect(pod.containers[0]?.volumeMounts.map(({ name }) => name)).toEqual(["replay", "model"]);
  expect(pod.initContainers[0]?.volumeMounts.map(({ name }) => name)).toEqual([
    "init",
    "bundle",
    "replay",
  ]);
  expect(pod.volumes.map((volume) => volume.name)).toEqual(["init", "bundle", "replay", "model"]);
  expect(JSON.stringify(job)).not.toContain("GITHUB_READ");
});

test("a replay Job has no transport above the exact Secret cap", () => {
  expect(() => replayJob({ ...manifest, bytes: 128 * 1024 * 1024 + 1 })).toThrow("128 MiB");
  expect(() => replayJob({ ...manifest, image: "registry.example/replay:latest" })).toThrow();
});

test("reject a budget too short to launch one replay turn and export evidence", () => {
  expect(() => replayJob({ ...manifest, seconds: 900 })).toThrow();
  expect(() => replayJob({ ...manifest, seconds: 3600 })).not.toThrow();
});

test("submission and launch accept the same fixed relay and model", () => {
  const launch = {
    id: manifest.case,
    product: manifest.commit,
    finishBefore: Math.floor(Date.now() / 1000) + 3600,
    label: "head",
    count: 5,
    base: "http://192.0.2.10:4000/",
    model: "approved/replay-model",
  };
  expect(ReplayLaunch.safeParse(launch).success).toBe(true);
  expect(ReplayLaunch.safeParse({ ...launch, base: "http://relay.example:4000/" }).success).toBe(
    false
  );
  expect(ReplayLaunch.safeParse({ ...launch, model: "another model" }).success).toBe(false);
});

async function archivedRun(root: string, n: number, outcome: "scored" | "rig-error") {
  const run = `pod-wish-cases-${manifest.case}-head-${n}`;
  const dir = path.join(root, "runs", run);
  await mkdir(dir, { recursive: true });
  await mkdir(path.join(root, "built-from"), { recursive: true });
  await writeFile(path.join(root, "built-from", run), "public replay identity");
  const row = {
    outcome,
    run,
    scenario: "pod-wish-cases",
    label: "head",
    case: manifest.case,
    ...(outcome === "scored"
      ? {
          pass: false,
          clauses: [{ id: "line", clause: "line", pass: false, evidence: "no line", counts: {} }],
          reach: [],
          commit: manifest.commit,
          caseDigest: manifest.digest,
        }
      : { error: "launcher did not compose a prompt" }),
  };
  await writeFile(path.join(dir, "row.json"), JSON.stringify(row));
  if (outcome === "scored")
    await writeFile(path.join(dir, "system-prompt.md"), "The released prompt.");
  return run;
}

test("an incomplete replay imports new scored rows after restoring a promptless launch failure", async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), "replay-import-"));
  const stage = path.join(dir, "payload");
  const original = path.join(dir, "existing", "maps");
  const emitted = path.join(stage, "maps");
  const unscored = await archivedRun(original, 1, "rig-error");
  await archivedRun(emitted, 1, "rig-error");
  const scored = await archivedRun(emitted, 2, "scored");
  const runs = path.join(original, "runs");
  expect(await mergeEvidence(stage, runs, manifest.case, "head", 5)).toBe(1);
  expect((await readdir(runs)).sort()).toEqual([unscored, scored]);
  expect(JSON.parse(await readFile(path.join(runs, scored, "row.json"), "utf8")).pass).toBe(false);
});

test("a changed original row cannot partially install another run", async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), "replay-import-"));
  const stage = path.join(dir, "payload");
  const original = path.join(dir, "existing", "maps");
  const emitted = path.join(stage, "maps");
  await archivedRun(emitted, 1, "scored");
  const existing = await archivedRun(original, 2, "scored");
  await archivedRun(emitted, 2, "scored");
  const runs = path.join(original, "runs");
  await writeFile(path.join(emitted, "runs", existing, "system-prompt.md"), "Changed old prompt.");
  await expect(mergeEvidence(stage, runs, manifest.case, "head", 5)).rejects.toThrow(
    "changed a previous replay"
  );
  expect(await readdir(runs)).toEqual([existing]);
});
