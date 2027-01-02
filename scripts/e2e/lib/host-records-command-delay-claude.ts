import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { delayedCommand, type CommandDelay } from "./host-records-command-delay";
import { handled, restart } from "./host-records-claude-handled";
import { openDispatchGate } from "./host-records-dispatch-gate";
import { cleanEnvironment, matching, Process, rowText, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";

export async function claudeDelayedCommand(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean,
  kind: CommandDelay,
): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(dir, isAtTerminal);
  const gate = await openDispatchGate(scenarios.rig, scenarios.selection.placement, dir);
  host.reachDispatchBy(gate);
  const marks = [randomUUID(), randomUUID()] as const;
  const commands = new Map<string, string>();
  for (const mark of marks) {
    const name = `hr-delay-${mark}`;
    host.files[`config/commands/${name}.md`] =
      `---\ndescription: Count a command after a delay.\nallowed-tools: Bash\n---\n!\`${model.command(mark)}\`\n`;
    commands.set(mark, name);
  }
  await host.start();
  await handled(scenarios, host, "before-the-delayed-command");
  try {
    await delayedCommand({
      relay,
      id: host.id,
      dir,
      marks,
      command: (mark) => `/${commands.get(mark)!}`,
      ran: (mark) => model.ran(mark),
      rows: async (mark) =>
        matching(await host.stored("transcript"), host.id, mark).map(rowText),
      returnsOutput: false,
      holdAcceptance: (held) => gate.become(held ? "answers-accepts-late" : "open"),
      works: async () => {
        const busy = await startBusyTurn(scenarios, host);
        return () => model.release(busy);
      },
      restart: (between) => restart(host, between),
      silence: async () => {
        const lock = new Process(
          ["flock", "-x", `${host.recordsFile()}.lock`, "sh", "-c", "printf '{\"held\":true}\\n'; cat"],
          join(dir, `record-lock-${randomUUID()}`),
          cleanEnvironment({}),
        );
        await until("the operating system to lock the host's record file", () => {
          if (lock.child.exitCode !== null) throw new Error(`The record lock exited ${lock.child.exitCode}`);
          return lock.rows.some(({ held }) => held === true) ? true : undefined;
        });
        return async () => {
          lock.child.stdin.end();
          assert.equal(await lock.exited, 0, "The record-file lock did not release cleanly");
        };
      },
      capture: (label) => host.capture(label),
    }, kind);
  } finally {
    gate.close();
  }
}
