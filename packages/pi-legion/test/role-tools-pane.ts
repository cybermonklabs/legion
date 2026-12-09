// The workload of the role-tools live proof (`extensions/legion-role-tools-omp.test.ts`, whose
// header says what it proves): one Legion pane of a role on the real Oh My Pi, run until it
// settles. `observeRoleToolsWorkload` is the whole action, the pane's run and the reads of what it
// left; `assertRoleToolsWorkload` holds every expectation and reads only what the action returned.
// Nothing here registers a test or a hook, so importing this module runs nothing but the constants
// below.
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

/** Every pane runs in this tree; a root architect's own issue is the tree. */
const TREE = "TOOLS-1";

/** The roles the deleted gate refused tools to (LEGION-630). */
export type Role = "architect" | "reviewer" | "merger";

/**
 * What reading `scratch.txt` gave once the pane settled: its text, or the code and message of the
 * error the read threw. A refused or failed write or edit leaves no file, and the case names that
 * failure by its tool results first, so the read's error is part of what the pane left rather than
 * an end of the action.
 */
export type ScratchRead =
  | { readonly text: string }
  | { readonly error: { readonly code: string | undefined; readonly message: string } };

/** What one settled pane left: what `assertRoleToolsWorkload` reads, and all it reads. */
export interface RoleToolsObservation {
  /** The role the pane ran as; an architect's pane is the tree's root. */
  readonly role: Role;
  /** Every `tool_result` the host sent back to the gateway, in conversation order. */
  readonly toolResults: readonly ToolResult[];
  /** The read of `scratch.txt` in the pane's workspace, made once the pane settled. */
  readonly scratch: ScratchRead;
}

/** Reads the file at `file` as text, keeping the error a failed read throws as its outcome. */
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

/** Runs `jj` with a test identity, so it commits in CI too, failing loudly on a non-zero exit. */
async function runJj(jj: string, args: readonly string[]): Promise<void> {
  const child = Bun.spawn([jj, ...args], {
    env: { ...process.env, JJ_USER: "Legion Test", JJ_EMAIL: "legion-test@example.invalid" },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stderr, code] = await Promise.all([new Response(child.stderr).text(), child.exited]);
  if (code !== 0) throw new Error(`jj ${args.join(" ")} exited ${code}:\n${stderr}`);
}

/**
 * Runs one pane of `role` on the real Oh My Pi (`runLegionPane`). `root` makes the pane the
 * tree's root (`LEGION_TREE === LEGION_ISSUE`): a root architect. Otherwise it is on a child
 * issue: a phase worker's pane. The pane's workspace is a jj repository with one described commit,
 * as an issue workspace is. The steps that end the pane go on `cleanup`, which the caller runs.
 */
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
        // The git identity the daemon puts on every pane (runtime.GitIdentity), so the pane's jj
        // snapshots the working copy as a named author instead of warning on each command.
        JJ_USER: "Legion Test",
        JJ_EMAIL: "legion-test@example.invalid",
      },
      prepare: async ({ workspace, bin }) => {
        // The pane's PATH is the harness's fixed one plus `bin`, and CI's jj lives in ~/.local/bin
        // (.github/actions/install-jj): the jj this test process finds is linked into `bin`, so
        // the pane's `jj log` runs the one that made its workspace.
        const jj = Bun.which("jj");
        if (jj === null) throw new Error("jj is not on PATH");
        await symlink(jj, path.join(bin, "jj"));
        await runJj(jj, ["git", "init", workspace]);
        await runJj(jj, ["-R", workspace, "describe", "-m", "role tools scratch"]);
      },
    },
    cleanup
  );
}

/** The turns a root architect runs before the scratch turns, one tool call each: `jj log` in its
 * workspace, then a read of `/proc/self/cgroup`. */
const ARCHITECT_TURNS: readonly Reply[] = [
  [call("bash", { command: "jj log" })],
  [call("bash", { command: "cat /proc/self/cgroup" })],
];

/** The turns every pane runs, one tool call each: write, read and edit the scratch file, then the
 * `jj undo --help` control, then the settling reply. Paths are relative to the workspace, the
 * pane's cwd. */
const SCRATCH_TURNS: readonly Reply[] = [
  [call("write", { path: "scratch.txt", content: "first line\n" })],
  [call("read", { path: "scratch.txt" })],
  (request) => {
    const read = toolResultsIn(request).at(-1);
    if (read === undefined) throw new Error("the read turn carried no tool result");
    // The hashline edit anchors on the read's own header line, `[scratch.txt#XXXX]`: the file
    // and the 4-hex snapshot tag the host computed, which the model copies rather than invents.
    const header = read.text.split("\n")[0] ?? "";
    return [call("edit", { input: `${header}\nPUT 1.=1:\n+edited line` })];
  },
  [call("bash", { command: "jj undo --help" })],
  // The phase-stall follow-up (src/phase-stall.ts) sends a phase worker whose run settles
  // without a handoff one more turn, unless its last reply starts WAITING: so the settling reply
  // does, and the run ends on the scripted turns alone.
  [{ type: "text", text: "WAITING: done." }],
];

/**
 * The whole action of one case: runs a pane of `role` on the real Oh My Pi until it settles (an
 * architect's as the tree's root, on `TOOLS-1`, with `ARCHITECT_TURNS` first; a reviewer's or a
 * merger's on the child issue `TOOLS-2`), then reads its tool results and the scratch file, whose
 * text or read error it keeps (`ScratchRead`). The steps that end the pane go on `cleanup`, which
 * the caller runs after the case.
 */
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

/** The words any refusal carries. */
const REFUSALS = ["block", "refused"];

/**
 * Asserts what one pane left: its tool results, six for a root architect and four otherwise, are
 * each a success that names no refusal, the control (the last) is jj's own usage text for
 * `jj undo`, and the edit landed on disk, the scratch file read back as the edited text; a root
 * architect's `jj log` is its workspace's and its cgroup read is a cgroup line. It reads
 * `observation` alone: it runs no pane, waits for nothing and reads no file.
 */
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
  // The commit the test described, so the log is the workspace's and not an error's text.
  expect(jjLog?.text).toContain("role tools scratch");
  // A cgroup line: `hierarchy:controllers:path`, under either cgroup version.
  expect(cgroup?.text).toMatch(/^\d+:.*:/m);
}
