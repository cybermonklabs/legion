import { expect, test } from "bun:test";
import { replayJob } from "./pod-wish-submit";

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
