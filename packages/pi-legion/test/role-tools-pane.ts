import { expect } from "bun:test";
import { readFile, symlink } from "node:fs/promises";
import * as path from "node:path";
import {
  type Cleanup,
  call,
  type LegionPane,
  type Reply,
  runLegionPane,
  type ToolResult,
  toolResultsIn,
} from "@legion/pi-shared/test/omp-harness";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { jjBinary, runTool } from "@legion/test-fixtures/version-control-tools";

const TREE = "TOOLS-1";

export type Role = "architect" | "reviewer" | "merger";

export type ScratchRead =
  | { readonly text: string }
  | { readonly error: { readonly code: string | undefined; readonly message: string } };

export interface RoleToolsObservation {
  readonly role: Role;
  readonly toolResults: readonly ToolResult[];
  readonly scratch: ScratchRead;
}

async function readScratch(file: string): Promise<ScratchRead> {
  try {
    return { text: await readFile(file, "utf8") };
  } catch (error) {
    const code =
      typeof error === "object" &&
      error !== null &&
      "code" in error &&
      typeof error.code === "string"
        ? error.code
        : undefined;
    return { error: { code, message: error instanceof Error ? error.message : String(error) } };
  }
}

async function toolsPane(
  run: { readonly binary: string; readonly nats: string },
  pane: { readonly role: Role; readonly root: boolean },
  replies: readonly Reply[],
  cleanup: Cleanup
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

const ARCHITECT_TURNS: readonly Reply[] = [
  [call("bash", { command: "jj log" })],
  [call("bash", { command: "cat /proc/self/cgroup" })],
];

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

export async function observeRoleToolsWorkload(
  run: { readonly binary: string; readonly nats: string },
  role: Role,
  cleanup: Cleanup
): Promise<RoleToolsObservation> {
  const root = role === "architect";
  const replies = root ? [...ARCHITECT_TURNS, ...SCRATCH_TURNS] : SCRATCH_TURNS;
  const pane = await toolsPane(run, { role, root }, replies, cleanup);
  const toolResults = pane.toolResults();
  const scratch = await readScratch(path.join(pane.workspace, "scratch.txt"));
  return { role, toolResults, scratch };
}

const REFUSALS = ["block", "refused"];

export function assertRoleToolsWorkload(observation: RoleToolsObservation): void {
  const { role, toolResults: results, scratch } = observation;
  expect(results).toHaveLength(role === "architect" ? 6 : 4);
  for (const result of results) {
    expect(result.is_error).toBe(false);
    for (const refusal of REFUSALS) expect(result.text).not.toContain(refusal);
  }
  expect(results.at(-1)?.text).toContain("Usage: jj undo");
  expect(scratch).toEqual({ text: "edited line\n" });
  if (role !== "architect") return;
  const [jjLog, cgroup] = results;
  expect(jjLog?.text).toContain("role tools scratch");
  expect(cgroup?.text).toMatch(/^\d+:.*:/m);
}
