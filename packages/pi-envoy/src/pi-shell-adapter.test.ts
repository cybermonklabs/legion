import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  createPiShellAdapter,
  executeShellCommand,
  stopAllCommands,
  stopSessionCommands,
  type PiShellState,
} from "./pi-shell-adapter";

function scratch(): string {
  return mkdtempSync(join(tmpdir(), "pi-shell-adapter-test-"));
}

describe("Pi production adapter: createPiShellAdapter", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(() => {
    stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  function piState(
    sid: string,
    cwd: string,
    flags?: { shuttingDown?: boolean; open?: boolean; current?: boolean },
  ): PiShellState {
    const f = { shuttingDown: false, open: true, current: true, ...flags };
    return {
      sessionId: () => sid,
      isShuttingDown: () => f.shuttingDown,
      isSessionOpen: (id) => f.open && sid === id,
      isSessionCurrent: (id) => f.current && sid === id,
      workingDirectory: () => cwd,
    };
  }

  test("production handler control: context injection via onContextInject", async () => {
    // Mirrors the production wiring in envoy.ts runShellCommandTurn:
    // createPiShellAdapter(state, { onCommandStarted, onContextInject, onReport, warn })
    // then executeShellCommand(adapter, session, command, line, { limitMs, messageId }).
    const injections: Array<{ sid: string; report: string; mid: string }> = [];
    const reports: Array<{ sid: string; report: string; mid: string }> = [];
    const started: string[] = [];
    const finished: string[] = [];
    const warnings: string[] = [];
    const state = piState("ses_pi_handler", directory);

    // Intact production adapter — same callback shape as envoy.ts lines 2516-2561
    const adapter = createPiShellAdapter(state, {
      onCommandStarted: (_sid, cmd) => { started.push(cmd); },
      onContextInject: async (sid, report, mid) => {
        injections.push({ sid, report, mid });
      },
      onReport: (sid, report, mid) => {
        reports.push({ sid, report, mid });
      },
      onCommandFinished: (_sid, cmd) => { finished.push(cmd); },
      warn: (text) => { warnings.push(text); },
    });

    const outcome = await executeShellCommand(
      adapter, "ses_pi_handler", "printf handler_ok", "!printf handler_ok",
      { limitMs: 10_000, messageId: "msg_handler_1" },
    );
    // The command ran and produced output
    expect(outcome.result?.output).toBe("handler_ok");
    // The onContextInject callback fired
    expect(outcome.injected).toBe(true);
    expect(injections).toHaveLength(1);
    expect(injections[0].sid).toBe("ses_pi_handler");
    expect(injections[0].mid).toBe("msg_handler_1");
    expect(injections[0].report).toContain("handler_ok");
    // The onReport callback fired
    expect(reports).toHaveLength(1);
    expect(reports[0].report).toContain("handler_ok");
    // Lifecycle callbacks fired
    expect(started).toEqual(["printf handler_ok"]);
    expect(finished).toEqual(["printf handler_ok"]);
  });

  test("handler control mutation: omitting onContextInject breaks context delivery", async () => {
    // Same production adapter, but with onContextInject removed.
    // This proves a missing link in the production wiring causes
    // injected === false, not just "we didn't pass it."
    const reports: Array<{ sid: string; report: string; mid: string }> = [];
    const state = piState("ses_pi_no_inject", directory);

    // Production adapter without onContextInject — simulates a wiring gap
    const adapter = createPiShellAdapter(state, {
      onReport: (sid, report, mid) => {
        reports.push({ sid, report, mid });
      },
    });

    const outcome = await executeShellCommand(
      adapter, "ses_pi_no_inject", "printf no_inject", "!printf no_inject",
      { messageId: "msg_no_inject" },
    );
    // The command ran
    expect(outcome.result?.output).toBe("no_inject");
    // But context injection did NOT fire
    expect(outcome.injected).toBe(false);
    // The report callback still fired (agent stream recording is independent)
    expect(reports).toHaveLength(1);
    expect(reports[0].report).toContain("no_inject");
  });

  test("stale session rejected through production Pi adapter", async () => {
    const state = piState("ses_pi_stale", directory, { current: false });
    const adapter = createPiShellAdapter(state);
    const outcome = await executeShellCommand(
      adapter, "ses_pi_stale", "printf should_not_run", "!printf should_not_run",
      { messageId: "msg_pi_stale" },
    );
    expect(outcome).toBeDefined();
    expect(outcome.refusal).toBe("stale");
    expect(outcome.result).toBeUndefined();
  });

  test("shutdown rejected through production Pi adapter", async () => {
    const state = piState("ses_pi_shut", directory, { shuttingDown: true });
    const adapter = createPiShellAdapter(state);
    const outcome = await executeShellCommand(
      adapter, "ses_pi_shut", "printf should_not_run", "!printf should_not_run",
      { messageId: "msg_pi_shut" },
    );
    expect(outcome).toBeDefined();
    expect(outcome.refusal).toBe("shutdown");
    expect(outcome.result).toBeUndefined();
  });

  test("second concurrent command refused through production Pi adapter", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const state = piState("ses_pi_busy", directory);
    const adapter = createPiShellAdapter(state, {
      onCommandStarted: () => { onStarted(); },
    });
    const running = executeShellCommand(
      adapter, "ses_pi_busy", "sleep 60", "!sleep 60",
      { limitMs: 10_000, messageId: "msg_pi_busy_1" },
    );
    await started;
    const busy = await executeShellCommand(
      adapter, "ses_pi_busy", "printf second", "!printf second",
      { messageId: "msg_pi_busy_2" },
    );
    expect(busy).toBeDefined();
    expect(busy.refusal).toBe("busy");
    stopSessionCommands("ses_pi_busy");
    await running;
  });

  test("command uses OMP shell config (procmgr)", async () => {
    const state = piState("ses_pi_config", directory);
    const adapter = createPiShellAdapter(state);
    // The adapter should use ompShellConfig(), which calls procmgr.getShellConfig().
    // We verify the shell config is callable without error:
    const config = adapter.shellConfig();
    expect(config.shell).toBeDefined();
    expect(typeof config.shell).toBe("string");
    expect(config.env).toBeDefined();
  });

  test("Pi adapter preserves working directory", async () => {
    const state = piState("ses_pi_cwd", directory);
    const adapter = createPiShellAdapter(state);
    const outcome = await executeShellCommand(
      adapter, "ses_pi_cwd", "pwd -P", "!pwd -P",
      { messageId: "msg_pi_cwd" },
    );
    expect(outcome).toBeDefined();
    expect(outcome.result?.output?.trim()).toBe(directory);
  });

  test("onCommandStarted and onCommandFinished callbacks fire", async () => {
    const started: string[] = [];
    const finished: string[] = [];
    const state = piState("ses_pi_cb", directory);
    const adapter = createPiShellAdapter(state, {
      onCommandStarted: (_sid, cmd) => { started.push(cmd); },
      onCommandFinished: (_sid, cmd) => { finished.push(cmd); },
    });
    await executeShellCommand(
      adapter, "ses_pi_cb", "printf callback_test", "!printf callback_test",
      { messageId: "msg_pi_cb" },
    );
    expect(started).toEqual(["printf callback_test"]);
    expect(finished).toEqual(["printf callback_test"]);
  });

  test("moved session rejected through production Pi adapter", async () => {
    const state = piState("ses_pi_moved", directory, { open: false });
    const adapter = createPiShellAdapter(state);
    const outcome = await executeShellCommand(
      adapter, "ses_pi_moved", "printf should_not_run", "!printf should_not_run",
      { messageId: "msg_pi_moved" },
    );
    expect(outcome).toBeDefined();
    expect(outcome.refusal).toBe("moved");
    expect(outcome.result).toBeUndefined();
  });
});
