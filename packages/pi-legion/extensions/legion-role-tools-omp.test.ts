import { afterEach, test } from "bun:test";
import { type Cleanup, ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { assertRoleToolsWorkload, observeRoleToolsWorkload } from "../test/role-tools-pane";

// Acceptance 1 of LEGION-630, and LEGION-631's deletion of the tool_call hook, on the real Oh My
// Pi: no Legion role is refused a tool, and nothing a pane runs is refused. A root architect runs
// `jj log` and reads `/proc/self/cgroup`; it, a reviewer and a merger each write, read and `edit`
// a scratch file in the issue workspace, then run `jj undo --help` — the command the deleted
// operation-log rule refused — and every result reaches the model as a success, the last one
// jj's own usage text. Only the real binary shows that its own tools (bash, write, read, the
// hashline edit) run unrefused under the extension.
// LEGION_TEST_OMP names the binary: the fork pin in the repository's .omp-pin, which ci.yaml's
// test-x86_64 leg installs (.github/actions/install-omp) before //packages/pi-legion:bun_test runs
// this file; on the devbox, `mise where <pin>`/bin/omp. LEGION_TEST_NATS_URL names the NATS server
// each pane runs against: a session's only inbound is the consumer the listener builds for it,
// relayed on its own relay subject, so a pane with no NATS server registers nothing and claims
// nothing (INFRA-771). A run without both skips, except on GitHub Actions, where a skip would hide
// the only run of the check on the host that ships it (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

// Each case starts a cold Oh My Pi pane (a pinned binary spawning and registering over NATS, which
// reads 5-6 s) and runs its turns, so it needs more than Bun's 5000 ms default in every mode:
// `bun run test`'s workers declare 300000 ms (`test-timeout-preload.ts`), but a run of this file
// alone takes no worker and keeps 5000 ms. Each case therefore takes a guard of its own, as the
// cases of `legion-stall-watchdog-omp.test.ts` do: the case calls `useRowGuard` for the shared
// wait's deadline, which the pane's settle (`runLegionPane`'s `settled`) gives up at, and passes
// the same value as `test`'s third argument for Bun's row kill, and the afterEach, whose cleanup
// kills a real Oh My Pi, passes it as its own hook timeout.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** This file as a timing driver names its rows, from the repository's root. Each case hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/legion-role-tools-omp.test.ts";

test.skipIf(skip)(
  "a root architect runs jj log, reads /proc/self/cgroup, and writes, reads and edits a file; jj undo --help runs",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const observation = await observeAction(
      {
        file: THIS_FILE,
        name: "a root architect runs jj log, reads /proc/self/cgroup, and writes, reads and edits a file; jj undo --help runs",
      },
      () => observeRoleToolsWorkload(run, "architect", cleanup)
    );
    assertRoleToolsWorkload(observation);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a reviewer writes, reads and edits a file; jj undo --help runs",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const observation = await observeAction(
      { file: THIS_FILE, name: "a reviewer writes, reads and edits a file; jj undo --help runs" },
      () => observeRoleToolsWorkload(run, "reviewer", cleanup)
    );
    assertRoleToolsWorkload(observation);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a merger writes, reads and edits a file; jj undo --help runs",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const observation = await observeAction(
      { file: THIS_FILE, name: "a merger writes, reads and edits a file; jj undo --help runs" },
      () => observeRoleToolsWorkload(run, "merger", cleanup)
    );
    assertRoleToolsWorkload(observation);
  },
  COLD_PANE_GUARD_MS
);
