import { afterEach, expect, test } from "bun:test";
import { readFile, symlink } from "node:fs/promises";
import * as path from "node:path";
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import {
  type Cleanup,
  call,
  type LegionPane,
  ompNatsGuard,
  type Reply,
  runLegionPane,
  type ToolResult,
  toolResultsIn,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { jjBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { PANE_ROW_GUARD_MS, toolNames } from "../test/phase-stall-pane";

const { skip, setup } = ompNatsGuard();

const TREE = "TOOLS-1";

type Role = "architect" | "reviewer" | "merger";

const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  useRowGuard(COLD_PANE_GUARD_MS);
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
}, COLD_PANE_GUARD_MS);

async function toolsPane(
  run: { readonly binary: string; readonly nats: string },
  pane: { readonly role: Role; readonly root: boolean },
  replies: readonly Reply[],
  env: Readonly<Record<string, string>> = {}
): Promise<LegionPane> {
  const { role, root } = pane;
  const issue = root ? TREE : "TOOLS-2";
  return runLegionPane(
    run.binary,
    replies,
    {
      name: "tools",
      nats: run.nats,
      role,
      tree: TREE,
      issue,
      prompt: `Check the ${role} pane's tools on ${issue}.`,
      env: {
        JJ_USER: "Legion Test",
        JJ_EMAIL: "legion-test@example.invalid",
        ...env,
      },
      prepare: async ({ workspace, bin }) => {
        const scratch = path.dirname(workspace);
        const jj = await jjBinary(scratch);
        await symlink(jj, path.join(bin, "jj"));
        const env = {
          PATH: process.env.PATH ?? "",
          ...versionControlEnvironment(path.join(scratch, "fixture-home")),
        };
        await runTool(jj, scratch, env, ["git", "init", workspace]);
        await runTool(jj, workspace, env, ["describe", "-m", "role tools scratch"]);
      },
    },
    cleanup
  );
}

const SCRATCH_TURNS: readonly Reply[] = [
  [call("write", { path: "scratch.txt", content: "first line\n" })],
  [call("read", { path: "scratch.txt" })],
  (request) => {
    const read = toolResultsIn(request).at(-1);
    if (read === undefined) throw new Error("the read turn carried no tool result");
    const header = read.text.split("\n")[0] ?? "";
    return [call("edit", { input: `${header}\nPUT 1.=1:\n+edited line` })];
  },
  [call("bash", { command: "jj undo --help" })],
  [{ type: "text", text: "Done." }],
];

const REFUSALS = ["block", "refused"];

async function expectEverySucceeded(pane: LegionPane, count: number): Promise<ToolResult[]> {
  const results = pane.toolResults();
  expect(results).toHaveLength(count);
  for (const result of results) {
    expect(result.is_error).toBe(false);
    for (const refusal of REFUSALS) expect(result.text).not.toContain(refusal);
  }
  expect(results.at(-1)?.text).toContain("Usage: jj undo");
  expect(await readFile(path.join(pane.workspace, "scratch.txt"), "utf8")).toBe("edited line\n");
  return results;
}

test.skipIf(skip)(
  "a root architect runs jj log, reads /proc/self/cgroup, and writes, reads and edits a file; jj undo --help runs",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await toolsPane(setup(), { role: "architect", root: true }, [
      [call("bash", { command: "jj log" })],
      [call("bash", { command: "cat /proc/self/cgroup" })],
      ...SCRATCH_TURNS,
    ]);
    const [jjLog, cgroup] = await expectEverySucceeded(pane, 6);
    expect(jjLog?.text).toContain("role tools scratch");
    expect(cgroup?.text).toMatch(/^\d+:.*:/m);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a reviewer writes, reads and edits a file; jj undo --help runs",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await toolsPane(setup(), { role: "reviewer", root: false }, SCRATCH_TURNS);
    await expectEverySucceeded(pane, 4);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a merger writes, reads and edits a file; jj undo --help runs",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await toolsPane(setup(), { role: "merger", root: false }, SCRATCH_TURNS);
    await expectEverySucceeded(pane, 4);
  },
  COLD_PANE_GUARD_MS
);

const CLAIMED_PANES: readonly { readonly role: Role; readonly root: boolean }[] = [
  { role: "architect", root: true },
  { role: "reviewer", root: false },
];

async function firstTurnTools(
  pane: { readonly role: Role; readonly root: boolean },
  env: Readonly<Record<string, string>>
): Promise<string[]> {
  const started = await toolsPane(setup(), pane, [[{ type: "text", text: "Done." }]], env);
  expect(started.requests.map((request) => request.path)).toContain("/legion/v1/claims/register");
  const [first] = started.turns();
  if (first === undefined) throw new Error(`the ${pane.role} pane sent no model request`);
  return toolNames(first);
}

test.skipIf(skip)(
  "beside the launcher, a root architect and a reviewer register their claim and are offered no legion tool",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    for (const pane of CLAIMED_PANES) {
      const tools = await firstTurnTools(pane, {
        [LAUNCHER_SOCKET_VARIABLE]: "/run/legion-launcher/agent.sock",
      });
      expect(tools).toContain("bash");
      expect(tools).not.toContain("legion");
    }
  },
  60_000
);

test.skipIf(skip)(
  "control: with no launcher, the same root architect and reviewer are offered the legion tool",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    for (const pane of CLAIMED_PANES) {
      const tools = await firstTurnTools(pane, {});
      expect(tools).toContain("bash");
      expect(tools).toContain("legion");
    }
  },
  60_000
);
