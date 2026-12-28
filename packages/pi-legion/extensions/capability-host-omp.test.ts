import { afterEach, expect, test } from "bun:test";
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
import { CAPABILITY_PROBE_OUT } from "../test/capability-host-probe";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

const cleanup: Cleanup = [];
afterEach(async () => {
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
      cause: failures[0],
    });
  }
});

async function probeReport(prepare: (workspace: string) => Promise<void>): Promise<unknown> {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  const { root, home, workspace, sessions } = await ompRoot(omp, "capability-host-omp-", cleanup);
  await prepare(workspace);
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
  return JSON.parse(written);
}

// If this test fails because it is brittle, delete it.
test.skipIf(omp === undefined && !onActions)(
  "the production host hands the repository-extensions row each extension's path, and the row finds the repository's own extension and skill",
  async () => {
    let extension = "";
    const report = await probeReport(async (workspace) => {
      extension = path.join(workspace, ".omp", "extensions", "repository-probe.ts");
      await mkdir(path.dirname(extension), { recursive: true });
      await writeFile(extension, "export default function repositoryProbe(): void {}\n");
      const skill = path.join(workspace, ".omp", "skills", "repository-probe", "SKILL.md");
      await mkdir(path.dirname(skill), { recursive: true });
      await writeFile(
        skill,
        "---\nname: repository-probe\ndescription: A skill the repository carries.\n---\n\nNothing to do.\n"
      );
    });

    expect(report).toMatchObject({
      capabilities: {
        extensionPaths: expect.arrayContaining([extension]),
        rows: {
          "repository-extensions": {
            name: "repository-extensions",
            ok: true,
            detail:
              "discovered: .omp/extensions/repository-probe.ts, .omp/skills/repository-probe/SKILL.md",
          },
        },
      },
    });
  }
);

test.skipIf(omp === undefined && !onActions)(
  "the production host's mcp row names a lazy server lazy, and the row does not fail, though its command does not exist",
  async () => {
    const report = await probeReport((workspace) =>
      writeFile(
        path.join(workspace, ".mcp.json"),
        JSON.stringify({
          mcpServers: { dormant: { command: "legion-test-no-such-mcp-server", lazy: true } },
        })
      )
    );

    expect(report).toMatchObject({
      capabilities: {
        rows: { mcp: { name: "mcp", ok: true, detail: "lazy: dormant (.mcp.json)" } },
      },
    });
  }
);

test.skipIf(omp === undefined && !onActions)(
  "the production host's mcp row fails for a lazy server whose configuration the host refuses, naming the host's validation error, and names a valid lazy one lazy",
  async () => {
    const report = await probeReport((workspace) =>
      writeFile(
        path.join(workspace, ".mcp.json"),
        JSON.stringify({
          mcpServers: {
            dormant: { command: "legion-test-no-such-mcp-server", lazy: true },
            refused: { type: "websocket", url: "http://127.0.0.1:9/mcp", lazy: true },
          },
        })
      )
    );

    expect(report).toMatchObject({
      capabilities: {
        rows: {
          mcp: {
            name: "mcp",
            ok: false,
            detail:
              'not connected: refused (Server "refused": stdio server requires "command" field); lazy: dormant (.mcp.json)',
          },
        },
      },
    });
  }
);

test.skipIf(omp === undefined && !onActions)(
  "the host's own classifier, read as the turn-outcome reporter reads it, classes a cyber-policy refusal as one and another refusal of the same status as none",
  async () => {
    const report = await probeReport(async () => undefined);

    expect(report).toMatchObject({ cyberPolicyRefusal: { refusal: true, other: false } });
  }
);
