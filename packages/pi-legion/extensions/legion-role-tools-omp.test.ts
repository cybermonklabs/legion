import { afterEach, expect, test } from "bun:test";
import { readFile, symlink } from "node:fs/promises";
import * as path from "node:path";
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

// Acceptance 1 of LEGION-630, and LEGION-631's deletion of the tool_call hook, on the real Oh My
// Pi: no Legion role is refused a tool, and nothing a pane runs is refused. A root architect runs
// `jj log` and reads `/proc/self/cgroup`; it, a reviewer and a merger each write, read and `edit`
// a scratch file in the issue workspace, then run `jj undo --help` — the command the deleted
// operation-log rule refused — and every result reaches the model as a success, the last one
// jj's own usage text. Only the real binary shows that its own tools (bash, write, read, the
// hashline edit) run unrefused under the extension.
// LEGION_TEST_OMP names the binary: the fork pin in the repository's .omp-pin, which CI's
// pi-legion job installs (.github/actions/install-omp) before its `bun test` runs this file; on
// the devbox, `mise where <pin>`/bin/omp. LEGION_TEST_NATS_URL names the NATS server each pane
// runs against: a session's only inbound is the consumer the listener builds for it, relayed on
// its own relay subject, so a pane with no NATS server registers nothing and claims nothing
// (INFRA-771). A run without both skips, except on GitHub Actions, where a skip would hide the
// only run of the check on the host that ships it (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

/** Every pane runs in this tree; a root architect's own issue is the tree. */
const TREE = "TOOLS-1";

/** The roles the deleted gate refused tools to (LEGION-630). */
type Role = "architect" | "reviewer" | "merger";

// Each case starts a cold Oh My Pi pane (a pinned binary spawning and registering over NATS, which
// reads 5-6 s) and runs its turns, so it needs more than Bun's 5000 ms default in every mode:
// `bun run test`'s workers declare 300000 ms (`test-timeout-preload.ts`), but a run of this file
// alone takes no worker and keeps 5000 ms. Each case and the afterEach, whose cleanup kills a real
// Oh My Pi, therefore take that same 300000 ms as a guard of their own, as the cases of
// `legion-stall-watchdog-omp.test.ts` do; the pane's waits here are the harness's own, not the
// shared wait, so no case sets a row guard for it.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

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
 * as an issue workspace is.
 */
async function toolsPane(
  run: { readonly binary: string; readonly nats: string },
  pane: { readonly role: Role; readonly root: boolean },
  replies: readonly Reply[]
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
      // The phase reminder (src/phase-reminder.ts in pi-shared) asks the daemon what a phase
      // worker's claim owes at its boot and at each turn's end, and sends a reminder while it owes
      // work. These panes complete no phase, so the stand-in answers that the claim owes nothing,
      // and the run ends on the scripted turns alone.
      answer: (url) =>
        url.pathname === "/legion/v1/claims/owed"
          ? Response.json({ owes: false, work: "" })
          : undefined,
    },
    cleanup
  );
}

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
  // The settling reply: the daemon's answer that the claim owes nothing is what ends the run here,
  // since a phase worker's reply buys no quiet wait of its own.
  [{ type: "text", text: "Done." }],
];

/** The words any refusal carries. */
const REFUSALS = ["block", "refused"];

/**
 * Asserts the pane's `count` tool results: every one is a success that names no refusal, the
 * control (the last) is jj's own usage text for `jj undo`, and the edit landed on disk. Returns
 * the results for the case's own assertions.
 */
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
    const pane = await toolsPane(setup(), { role: "architect", root: true }, [
      [call("bash", { command: "jj log" })],
      [call("bash", { command: "cat /proc/self/cgroup" })],
      ...SCRATCH_TURNS,
    ]);
    const [jjLog, cgroup] = await expectEverySucceeded(pane, 6);
    // The commit the test described, so the log is the workspace's and not an error's text.
    expect(jjLog?.text).toContain("role tools scratch");
    // A cgroup line: `hierarchy:controllers:path`, under either cgroup version.
    expect(cgroup?.text).toMatch(/^\d+:.*:/m);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a reviewer writes, reads and edits a file; jj undo --help runs",
  async () => {
    const pane = await toolsPane(setup(), { role: "reviewer", root: false }, SCRATCH_TURNS);
    await expectEverySucceeded(pane, 4);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a merger writes, reads and edits a file; jj undo --help runs",
  async () => {
    const pane = await toolsPane(setup(), { role: "merger", root: false }, SCRATCH_TURNS);
    await expectEverySucceeded(pane, 4);
  },
  COLD_PANE_GUARD_MS
);
