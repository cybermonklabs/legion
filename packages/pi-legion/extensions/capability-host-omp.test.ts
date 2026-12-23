import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import {
  type Cleanup,
  ompRoot,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { until } from "@legion/test-fixtures/wait";
import { CAPABILITY_PROBE_OUT, type CapabilityProbeReport } from "../test/capability-host-probe";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const skip = omp === undefined && !onActions;

const cleanup: Cleanup = [];
afterAll(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

let report: CapabilityProbeReport;
let extension: string;
beforeAll(async () => {
  if (skip) return;
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  const { root, home, workspace, sessions } = await ompRoot(omp, "capability-host-omp-", cleanup);
  extension = path.join(workspace, ".omp", "extensions", "repository-probe.ts");
  await mkdir(path.dirname(extension), { recursive: true });
  await writeFile(extension, "export default function repositoryProbe(): void {}\n");
  const skill = path.join(workspace, ".omp", "skills", "repository-probe", "SKILL.md");
  await mkdir(path.dirname(skill), { recursive: true });
  await writeFile(
    skill,
    "---\nname: repository-probe\ndescription: A skill the repository carries.\n---\n\nNothing to do.\n"
  );
  const { base } = serveStandin(cleanup, () => new Response("not served", { status: 404 }));
  await writeStandinProfile(home, base);

  const out = path.join(root, "capability-probe.json");
  const rpc = spawnRpc(
    omp,
    {
      extensions: [path.join(import.meta.dir, "..", "test", "capability-host-probe.ts")],
      home,
      workspace,
      sessions,
      env: { [CAPABILITY_PROBE_OUT]: out },
      onFrame: () => undefined,
    },
    cleanup
  );
  const written = await Promise.race([
    until("the probe's report", () => readFile(out, "utf8").catch(() => undefined)),
    rpc.closed,
  ]);
  await rpc.end();
  report = JSON.parse(written);
});

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "the production host hands the repository-extensions row each extension's path, and the row finds the repository's own extension and skill",
  () => {
    expect(report).toMatchObject({
      capabilities: {
        extensionPaths: expect.arrayContaining([extension]),
        row: {
          name: "repository-extensions",
          ok: true,
          detail:
            "discovered: .omp/extensions/repository-probe.ts, .omp/skills/repository-probe/SKILL.md",
        },
      },
    });
  }
);

test.skipIf(skip)(
  "the host's own classifier, read as the turn-outcome reporter reads it, classes a cyber-policy refusal as one and another refusal of the same status as none",
  () => {
    expect(report).toMatchObject({ cyberPolicyRefusal: { refusal: true, other: false } });
  }
);
