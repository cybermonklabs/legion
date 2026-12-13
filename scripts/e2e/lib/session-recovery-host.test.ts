import { afterEach, expect } from "bun:test";
import { mkdirSync, realpathSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { untilExecDone } from "./own-group";
import { libRowBoundMs, rowWaits } from "./row-waits";
import { type OwnedProcess, processStart, sessionProcess } from "./session-recovery-host";

// The session-recovery driver captures the served stack's session processes with sessionProcess,
// naming the stack by the directory it made under TMPDIR. The stack resolves that directory
// (`pwd -P`) before it starts its sessions, so where TMPDIR runs through a symlink their arguments
// name its real path. Each row starts a process whose arguments name a stack as the stack's own
// Oh My Pi (`--session-dir`) or bridge (`claude-bridge` and its MCP configuration) do, and holds
// that it is captured through a symlinked path to that stack, and that a process naming another
// stack, one that has ended and a recorded start that is not the process's are all still refused.

const host = hostGate({ programs: ["bash"] });
const waits = rowWaits(libRowBoundMs);
const dir = temporaryDirectory("session-recovery-host");
const bash = hostTool("bash") ?? "bash";

const started: Bun.Subprocess[] = [];
afterEach(async () => {
  for (const child of started.splice(0)) {
    child.kill("SIGKILL");
    await child.exited;
  }
});

let stacks = 0;
/** A stack directory, `stack` as a path through a symlink to its parent and `real` as the stack
 *  resolves itself. */
function linkedStack(): { stack: string; real: string } {
  const name = `run-${++stacks}`;
  mkdirSync(join(dir, name, "stack"), { recursive: true });
  symlinkSync(join(dir, name), join(dir, `${name}-link`));
  return {
    stack: join(dir, `${name}-link`, "stack"),
    real: realpathSync(join(dir, name, "stack")),
  };
}

/** A process whose arguments are `args`, recorded by its pid and start once its exec is done. */
async function startHost(args: string[], cwd: string): Promise<OwnedProcess> {
  const child = Bun.spawn([bash, "-c", "read -r _", "rig-host", ...args], {
    cwd,
    env: { PATH: process.env.PATH ?? "", RIG_MARK: "the rig's" },
    stdin: "pipe",
  });
  started.push(child);
  await untilExecDone(child.pid, "bash", waits.end());
  const start = processStart(child.pid);
  if (start === undefined) throw new Error(`the host ${child.pid} ended before its start was read`);
  return { pid: child.pid, start };
}

host.test("an Oh My Pi the stack started is captured through a symlink to the stack", async () => {
  const { stack, real } = linkedStack();
  const owned = await startHost(["--session-dir", join(real, "sessions/pi/sessions")], real);
  const captured = sessionProcess(owned, "pi", stack);
  expect(captured).toMatchObject({ pid: owned.pid, start: owned.start, cwd: real });
  expect(captured.argv).toContain(join(real, "sessions/pi/sessions"));
  expect(captured.env.RIG_MARK).toBe("the rig's");
});

host.test("a bridge the stack started is captured through a symlink to the stack", async () => {
  const { stack, real } = linkedStack();
  const owned = await startHost(
    ["claude-bridge", "--", "--mcp-config", join(real, "sessions/cc/config/mcp.json")],
    real
  );
  const captured = sessionProcess(owned, "cc", stack);
  expect(captured).toMatchObject({ pid: owned.pid, start: owned.start, cwd: real });
  expect(captured.argv).toContain(join(real, "sessions/cc/config/mcp.json"));
});

host.test("a process whose arguments name another stack is not the rig's", async () => {
  const { stack } = linkedStack();
  const other = linkedStack();
  const pi = await startHost(["--session-dir", join(other.real, "sessions/pi/sessions")], dir);
  expect(() => sessionProcess(pi, "pi", stack)).toThrow("is not this rig's child");
  const cc = await startHost(
    ["claude-bridge", "--", "--mcp-config", join(other.real, "sessions/cc/config/mcp.json")],
    dir
  );
  expect(() => sessionProcess(cc, "cc", stack)).toThrow("is not this rig's child");
});

host.test("a process that has ended, or a start that is not its own, is refused", async () => {
  const { stack, real } = linkedStack();
  const owned = await startHost(["--session-dir", join(real, "sessions/pi/sessions")], real);
  expect(() => sessionProcess({ ...owned, start: "1" }, "pi", stack)).toThrow(
    "has ended or changed identity"
  );
  const child = started.pop();
  child?.kill("SIGKILL");
  await child?.exited;
  expect(() => sessionProcess(owned, "pi", stack)).toThrow("has ended or changed identity");
});
