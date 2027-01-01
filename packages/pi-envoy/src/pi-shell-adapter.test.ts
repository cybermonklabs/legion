import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  createPiShellAdapter,
  executeShellCommand,
  getRunningCommand,
  type PiShellHandlerDeps,
  type PiShellState,
  piShellCommandScope,
  piShellHandlerCallbacks,
  shellCommandMessage,
  stopAllCommands,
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
    flags?: { shuttingDown?: boolean; open?: boolean; current?: boolean }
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

  test("Pi leaves the shell to the launcher even when the session changes during preparation", async () => {
    const sid = "ses_managed";
    const prior = process.env.ENVOY_LAUNCHER_SOCKET;
    let prepared = 0;
    let starts = 0;
    const adapter = createPiShellAdapter(piState(sid, directory), {
      beforeExecute: async () => {
        prepared++;
        process.env.ENVOY_LAUNCHER_SOCKET = join(directory, "launcher.sock");
      },
      onCommandStarted: () => {
        starts++;
      },
    });
    try {
      delete process.env.ENVOY_LAUNCHER_SOCKET;
      const first = await executeShellCommand(
        adapter,
        sid,
        "printf private_marker",
        "!printf private_marker"
      );
      const next = await executeShellCommand(
        adapter,
        sid,
        "printf private_marker",
        "!printf private_marker"
      );
      expect(starts).toBe(0);
      expect(prepared).toBe(1);
      expect([first.started, next.started]).toEqual([false, false]);
      expect(next.report).toContain("launcher");
      expect(first.report).not.toContain("private_marker");
      expect(getRunningCommand(sid)).toBeUndefined();
    } finally {
      if (prior === undefined) delete process.env.ENVOY_LAUNCHER_SOCKET;
      else process.env.ENVOY_LAUNCHER_SOCKET = prior;
    }
  });

  test("production handler: piShellHandlerCallbacks wires context injection via sendMessage", async () => {
    const sent: Array<{ message: Record<string, unknown>; options: Record<string, unknown> }> = [];
    const streams: Array<{ sid: string; report: string; mid: string }> = [];
    const warnings: string[] = [];
    const deps: PiShellHandlerDeps = {
      sendMessage: (message, options) => {
        sent.push({ message, options });
      },
      recordAgentStream: (sid, report, mid) => {
        streams.push({ sid, report, mid });
      },
      warn: (text) => {
        warnings.push(text);
      },
    };
    const cbs = piShellHandlerCallbacks(deps);
    const state = piState("ses_handler", directory);
    const adapter = createPiShellAdapter(state, cbs);

    const outcome = await executeShellCommand(
      adapter,
      "ses_handler",
      "printf handler_ok",
      "!printf handler_ok",
      { limitMs: 10_000, messageId: "msg_handler_1" }
    );

    expect(outcome.result?.output).toBe("handler_ok");
    expect(outcome.injected).toBe(true);
    expect(sent).toHaveLength(1);
    expect(sent[0].options).toEqual({ deliverAs: "nextTurn", triggerTurn: false });
    expect(sent[0].message.customType).toBe("envoy-message");
    expect(sent[0].message.display).toBe(true);
    expect(sent[0].message.details).toEqual({ dispatchMessageId: "msg_handler_1" });
    const expectedText = shellCommandMessage(outcome.report);
    expect(sent[0].message.content).toBe(expectedText);
    expect(streams).toHaveLength(1);
    expect(streams[0].sid).toBe("ses_handler");
    expect(streams[0].mid).toBe("msg_handler_1");
    expect(streams[0].report).toContain("handler_ok");
  });

  test("production handler: sendMessage rejection prevents injected === true", async () => {
    const deps: PiShellHandlerDeps = {
      sendMessage: () => Promise.reject(new Error("host refused")),
      recordAgentStream: () => {},
      warn: () => {},
    };
    const cbs = piShellHandlerCallbacks(deps);
    const state = piState("ses_reject", directory);
    const adapter = createPiShellAdapter(state, cbs);

    const outcome = await executeShellCommand(
      adapter,
      "ses_reject",
      "printf rejected",
      "!printf rejected",
      { messageId: "msg_reject" }
    );
    expect(outcome.result?.output).toBe("rejected");
    expect(outcome.injected).toBe(false);
  });

  test("stale session rejected through production Pi adapter", async () => {
    const state = piState("ses_pi_stale", directory, { current: false });
    const adapter = createPiShellAdapter(state);
    const outcome = await executeShellCommand(
      adapter,
      "ses_pi_stale",
      "printf should_not_run",
      "!printf should_not_run",
      { messageId: "msg_pi_stale" }
    );
    expect(outcome).toBeDefined();
    expect(outcome.refusal).toBe("stale");
    expect(outcome.result).toBeUndefined();
  });

  test("shutdown rejected through production Pi adapter", async () => {
    const state = piState("ses_pi_shut", directory, { shuttingDown: true });
    const adapter = createPiShellAdapter(state);
    const outcome = await executeShellCommand(
      adapter,
      "ses_pi_shut",
      "printf should_not_run",
      "!printf should_not_run",
      { messageId: "msg_pi_shut" }
    );
    expect(outcome).toBeDefined();
    expect(outcome.refusal).toBe("shutdown");
    expect(outcome.result).toBeUndefined();
  });

  test("second concurrent command refused through production Pi adapter", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const state = piState("ses_pi_busy", directory);
    const adapter = createPiShellAdapter(state, {
      onCommandStarted: () => {
        onStarted();
      },
    });
    const running = executeShellCommand(adapter, "ses_pi_busy", "sleep 60", "!sleep 60", {
      limitMs: 10_000,
      messageId: "msg_pi_busy_1",
    });
    await started;
    const busy = await executeShellCommand(
      adapter,
      "ses_pi_busy",
      "printf second",
      "!printf second",
      { messageId: "msg_pi_busy_2" }
    );
    expect(busy).toBeDefined();
    expect(busy.refusal).toBe("busy");
    stopAllCommands();
    await running;
  });

  test("command uses OMP shell config (procmgr)", async () => {
    const state = piState("ses_pi_config", directory);
    const adapter = createPiShellAdapter(state);
    const config = adapter.shellConfig();
    expect(config.shell).toBeDefined();
    expect(typeof config.shell).toBe("string");
    expect(config.env).toBeDefined();
  });

  test("Pi adapter preserves working directory", async () => {
    const state = piState("ses_pi_cwd", directory);
    const adapter = createPiShellAdapter(state);
    const outcome = await executeShellCommand(adapter, "ses_pi_cwd", "pwd -P", "!pwd -P", {
      messageId: "msg_pi_cwd",
    });
    expect(outcome).toBeDefined();
    expect(outcome.result?.output?.trim()).toBe(directory);
  });

  test("onCommandStarted and onCommandFinished callbacks fire", async () => {
    const started: string[] = [];
    const finished: string[] = [];
    const state = piState("ses_pi_cb", directory);
    const adapter = createPiShellAdapter(state, {
      onCommandStarted: (_sid, cmd) => {
        started.push(cmd);
      },
      onCommandFinished: (_sid, cmd) => {
        finished.push(cmd);
      },
    });
    await executeShellCommand(
      adapter,
      "ses_pi_cb",
      "printf callback_test",
      "!printf callback_test",
      { messageId: "msg_pi_cb" }
    );
    expect(started).toEqual(["printf callback_test"]);
    expect(finished).toEqual(["printf callback_test"]);
  });

  test("moved session rejected through production Pi adapter", async () => {
    const state = piState("ses_pi_moved", directory, { open: false });
    const adapter = createPiShellAdapter(state);
    const outcome = await executeShellCommand(
      adapter,
      "ses_pi_moved",
      "printf should_not_run",
      "!printf should_not_run",
      { messageId: "msg_pi_moved" }
    );
    expect(outcome).toBeDefined();
    expect(outcome.refusal).toBe("moved");
    expect(outcome.result).toBeUndefined();
  });

  test("scope stopAll stops only the commands its instance started", async () => {
    const scopeA = piShellCommandScope();
    const scopeB = piShellCommandScope();
    const startedA = Promise.withResolvers<void>();
    const startedB = Promise.withResolvers<void>();
    const finishedIds: string[] = [];
    const stateA = piState("ses_pi_A", directory);
    const adapterA = createPiShellAdapter(stateA, {
      onCommandStarted: () => startedA.resolve(),
      onCommandFinished: (sid) => finishedIds.push(sid),
    });
    const stateB = piState("ses_pi_B", directory);
    const adapterB = createPiShellAdapter(stateB, {
      onCommandStarted: () => startedB.resolve(),
      onCommandFinished: (sid) => finishedIds.push(sid),
    });

    const promiseA = scopeA.executeCommand(adapterA, "ses_pi_A", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_pi_A",
    });
    await startedA.promise;

    const promiseB = scopeB.executeCommand(
      adapterB,
      "ses_pi_B",
      "sleep 1 && printf pi_B_output",
      "!sleep 1 && printf pi_B_output",
      { limitMs: 10_000, messageId: "msg_pi_B" }
    );
    await startedB.promise;

    scopeA.stopAll();

    const outcomeA = await promiseA;
    expect(outcomeA.result?.status).toContain("stopped");
    expect(getRunningCommand("ses_pi_A")).toBeUndefined();

    expect(getRunningCommand("ses_pi_B")).toBeDefined();

    const outcomeB = await promiseB;
    expect(outcomeB.result?.output).toContain("pi_B_output");
    expect(outcomeB.result?.status).toBeUndefined();
    expect(outcomeB.refusal).toBeUndefined();
    expect(getRunningCommand("ses_pi_B")).toBeUndefined();
    expect(finishedIds).toContain("ses_pi_A");
    expect(finishedIds).toContain("ses_pi_B");
  });

  test("scope stopAll after session switch stops both old and new session commands", async () => {
    const scope = piShellCommandScope();
    const startedA = Promise.withResolvers<void>();
    const startedB = Promise.withResolvers<void>();
    const finishedIds: string[] = [];

    const stateA = piState("ses_switch_A", directory);
    const adapterA = createPiShellAdapter(stateA, {
      onCommandStarted: () => startedA.resolve(),
      onCommandFinished: (sid) => finishedIds.push(sid),
    });

    const stateB = piState("ses_switch_B", directory);
    const adapterB = createPiShellAdapter(stateB, {
      onCommandStarted: () => startedB.resolve(),
      onCommandFinished: (sid) => finishedIds.push(sid),
    });

    const promiseA = scope.executeCommand(adapterA, "ses_switch_A", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_switch_A",
    });
    await startedA.promise;

    const promiseB = scope.executeCommand(adapterB, "ses_switch_B", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_switch_B",
    });
    await startedB.promise;

    expect(getRunningCommand("ses_switch_A")).toBeDefined();
    expect(getRunningCommand("ses_switch_B")).toBeDefined();

    scope.stopAll();

    const outcomeA = await promiseA;
    expect(outcomeA.result?.status).toContain("stopped");
    expect(getRunningCommand("ses_switch_A")).toBeUndefined();

    const outcomeB = await promiseB;
    expect(outcomeB.result?.status).toContain("stopped");
    expect(getRunningCommand("ses_switch_B")).toBeUndefined();

    expect(finishedIds).toContain("ses_switch_A");
    expect(finishedIds).toContain("ses_switch_B");
  });

  test("new command accepted on the switched-to session after scope stops the old one", async () => {
    const scope = piShellCommandScope();

    const startedOld = Promise.withResolvers<void>();
    const stateOld = piState("ses_old", directory);
    const adapterOld = createPiShellAdapter(stateOld, {
      onCommandStarted: () => startedOld.resolve(),
    });

    const promiseOld = scope.executeCommand(adapterOld, "ses_old", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_old",
    });
    await startedOld.promise;
    expect(getRunningCommand("ses_old")).toBeDefined();

    scope.stopAll();

    const outcomeOld = await promiseOld;
    expect(outcomeOld.result?.status).toContain("stopped");
    expect(getRunningCommand("ses_old")).toBeUndefined();

    const scope2 = piShellCommandScope();
    const startedNew = Promise.withResolvers<void>();
    const stateNew = piState("ses_new", directory);
    const adapterNew = createPiShellAdapter(stateNew, {
      onCommandStarted: () => startedNew.resolve(),
    });

    const promiseNew = scope2.executeCommand(
      adapterNew,
      "ses_new",
      "printf switched_ok",
      "!printf switched_ok",
      { limitMs: 10_000, messageId: "msg_new" }
    );
    await startedNew.promise;

    const outcomeNew = await promiseNew;
    expect(outcomeNew.result?.output).toContain("switched_ok");
    expect(outcomeNew.refusal).toBeUndefined();
    expect(outcomeNew.report).not.toContain("not handed");
    expect(getRunningCommand("ses_new")).toBeUndefined();
  });

  test("shutdown-stopped command report is handed, not withheld", async () => {
    const scope = piShellCommandScope();
    const startedA = Promise.withResolvers<void>();
    const startedB = Promise.withResolvers<void>();

    const stateA = piState("ses_hand_A", directory);
    const adapterA = createPiShellAdapter(stateA, {
      onCommandStarted: () => startedA.resolve(),
    });

    const stateB = piState("ses_hand_B", directory);
    const adapterB = createPiShellAdapter(stateB, {
      onCommandStarted: () => startedB.resolve(),
    });

    const promiseA = scope.executeCommand(adapterA, "ses_hand_A", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_hand_A",
    });
    await startedA.promise;

    const promiseB = scope.executeCommand(
      adapterB,
      "ses_hand_B",
      "sleep 1 && printf hand_B_output",
      "!sleep 1 && printf hand_B_output",
      { limitMs: 10_000, messageId: "msg_hand_B" }
    );
    await startedB.promise;

    scope.stopAll();

    const outcomeA = await promiseA;
    expect(outcomeA.result?.status).toContain("stopped");
    expect(outcomeA.report).toContain("The command was stopped");
    expect(outcomeA.report).not.toContain("not handed");
    expect(outcomeA.report).not.toContain("no longer the one open");
    expect(getRunningCommand("ses_hand_A")).toBeUndefined();

    const outcomeB = await promiseB;
    expect(outcomeB.result?.status).toContain("stopped");
    expect(outcomeB.report).toContain("The command was stopped");
    expect(outcomeB.report).not.toContain("not handed");
    expect(getRunningCommand("ses_hand_B")).toBeUndefined();
  });

  test("shutdown after session switch stops both sessions while another instance survives", async () => {
    const instanceScope = piShellCommandScope();
    const otherScope = piShellCommandScope();

    const startedA = Promise.withResolvers<void>();
    const startedB = Promise.withResolvers<void>();
    const startedC = Promise.withResolvers<void>();

    const stateA = piState("ses_A", directory);
    const adapterA = createPiShellAdapter(stateA, {
      onCommandStarted: () => startedA.resolve(),
    });
    const stateB = piState("ses_B", directory);
    const adapterB = createPiShellAdapter(stateB, {
      onCommandStarted: () => startedB.resolve(),
    });
    const stateC = piState("ses_C", directory);
    const adapterC = createPiShellAdapter(stateC, {
      onCommandStarted: () => startedC.resolve(),
    });

    const promiseA = instanceScope.executeCommand(adapterA, "ses_A", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_A",
    });
    await startedA.promise;

    const promiseB = instanceScope.executeCommand(adapterB, "ses_B", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_B",
    });
    await startedB.promise;

    const promiseC = otherScope.executeCommand(
      adapterC,
      "ses_C",
      "sleep 1 && printf other_ok",
      "!sleep 1 && printf other_ok",
      { limitMs: 10_000, messageId: "msg_C" }
    );
    await startedC.promise;

    expect(getRunningCommand("ses_A")).toBeDefined();
    expect(getRunningCommand("ses_B")).toBeDefined();
    expect(getRunningCommand("ses_C")).toBeDefined();

    instanceScope.stopAll();

    const outcomeA = await promiseA;
    expect(outcomeA.result?.status).toContain("stopped");
    expect(outcomeA.report).toContain("The command was stopped");
    expect(getRunningCommand("ses_A")).toBeUndefined();

    const outcomeB = await promiseB;
    expect(outcomeB.result?.status).toContain("stopped");
    expect(outcomeB.report).toContain("The command was stopped");
    expect(getRunningCommand("ses_B")).toBeUndefined();

    expect(getRunningCommand("ses_C")).toBeDefined();

    const outcomeC = await promiseC;
    expect(outcomeC.result?.output).toContain("other_ok");
    expect(outcomeC.refusal).toBeUndefined();
    expect(getRunningCommand("ses_C")).toBeUndefined();
  });
});
