import { afterEach, test } from "bun:test";
import { type Cleanup, ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { assertRoleToolsWorkload, observeRoleToolsWorkload } from "../test/role-tools-pane";

const { skip, setup } = ompNatsGuard();

const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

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
