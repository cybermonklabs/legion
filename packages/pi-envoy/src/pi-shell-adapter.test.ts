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
  piShellHandlerCallbacks,
  piShellShutdownCallback,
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

  test("Pi shutDownSession wiring: piShellShutdownCallback stops only the named session", async () => {
    const startedA = Promise.withResolvers<void>();
    const startedB = Promise.withResolvers<void>();
    const finishedIds: string[] = [];
    const stateA = piState("ses_pi_A", directory);
    const adapterA = createPiShellAdapter(stateA, {
      onCommandStarted: () => {
        startedA.resolve();
      },
      onCommandFinished: (sid) => {
        finishedIds.push(sid);
      },
    });
    const stateB = piState("ses_pi_B", directory);
    const adapterB = createPiShellAdapter(stateB, {
      onCommandStarted: () => {
        startedB.resolve();
      },
      onCommandFinished: (sid) => {
        finishedIds.push(sid);
      },
    });

    const promiseA = executeShellCommand(adapterA, "ses_pi_A", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_pi_A",
    });
    await startedA.promise;

    const promiseB = executeShellCommand(
      adapterB,
      "ses_pi_B",
      "sleep 1 && printf pi_B_output",
      "!sleep 1 && printf pi_B_output",
      { limitMs: 10_000, messageId: "msg_pi_B" }
    );
    await startedB.promise;

    const stopA = piShellShutdownCallback(() => "ses_pi_A");
    stopA();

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

  test("Pi project switch: mutable sessionID closure stops only the departing session", async () => {
    let sessionID = "ses_switch_A";
    const stopRunningShellCommands = piShellShutdownCallback(() => sessionID);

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

    const promiseA = executeShellCommand(adapterA, "ses_switch_A", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_switch_A",
    });
    await startedA.promise;

    const promiseB = executeShellCommand(
      adapterB,
      "ses_switch_B",
      "sleep 1 && printf switch_B_output",
      "!sleep 1 && printf switch_B_output",
      { limitMs: 10_000, messageId: "msg_switch_B" }
    );
    await startedB.promise;

    expect(getRunningCommand("ses_switch_A")).toBeDefined();
    expect(getRunningCommand("ses_switch_B")).toBeDefined();

    stopRunningShellCommands();

    const outcomeA = await promiseA;
    expect(outcomeA.result?.status).toContain("stopped");
    expect(getRunningCommand("ses_switch_A")).toBeUndefined();

    expect(getRunningCommand("ses_switch_B")).toBeDefined();

    sessionID = "ses_switch_B";

    const outcomeB = await promiseB;
    expect(outcomeB.result?.output).toContain("switch_B_output");
    expect(outcomeB.result?.status).toBeUndefined();
    expect(outcomeB.refusal).toBeUndefined();

    const startedB2 = Promise.withResolvers<void>();
    const adapterB2 = createPiShellAdapter(stateB, {
      onCommandStarted: () => startedB2.resolve(),
      onCommandFinished: (sid) => finishedIds.push(sid),
    });
    const promiseB2 = executeShellCommand(
      adapterB2,
      "ses_switch_B",
      "printf post_switch_ok",
      "!printf post_switch_ok",
      { limitMs: 10_000, messageId: "msg_switch_B2" }
    );
    await startedB2.promise;
    const outcomeB2 = await promiseB2;
    expect(outcomeB2.result?.output).toContain("post_switch_ok");

    stopRunningShellCommands();
    expect(getRunningCommand("ses_switch_B")).toBeUndefined();

    expect(finishedIds).toContain("ses_switch_A");
    expect(finishedIds).toContain("ses_switch_B");
  });

  test("new command accepted on the switched-to session after session_switch stops the old one", async () => {
    let sessionID = "ses_old";
    const stopRunningShellCommands = piShellShutdownCallback(() => sessionID);

    const startedOld = Promise.withResolvers<void>();
    const stateOld = piState("ses_old", directory);
    const adapterOld = createPiShellAdapter(stateOld, {
      onCommandStarted: () => startedOld.resolve(),
    });

    const promiseOld = executeShellCommand(adapterOld, "ses_old", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_old",
    });
    await startedOld.promise;
    expect(getRunningCommand("ses_old")).toBeDefined();

    stopRunningShellCommands();

    const outcomeOld = await promiseOld;
    expect(outcomeOld.result?.status).toContain("stopped");
    expect(getRunningCommand("ses_old")).toBeUndefined();

    sessionID = "ses_new";

    const startedNew = Promise.withResolvers<void>();
    const stateNew = piState("ses_new", directory);
    const adapterNew = createPiShellAdapter(stateNew, {
      onCommandStarted: () => startedNew.resolve(),
    });

    const promiseNew = executeShellCommand(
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

    const promiseA = executeShellCommand(adapterA, "ses_hand_A", "sleep 60", "!sleep 60", {
      limitMs: 30_000,
      messageId: "msg_hand_A",
    });
    await startedA.promise;

    const promiseB = executeShellCommand(
      adapterB,
      "ses_hand_B",
      "sleep 1 && printf hand_B_output",
      "!sleep 1 && printf hand_B_output",
      { limitMs: 10_000, messageId: "msg_hand_B" }
    );
    await startedB.promise;

    const stopA = piShellShutdownCallback(() => "ses_hand_A");
    stopA();

    const outcomeA = await promiseA;
    expect(outcomeA.result?.status).toContain("stopped");
    expect(outcomeA.report).toContain("The command was stopped");
    expect(outcomeA.report).not.toContain("not handed");
    expect(outcomeA.report).not.toContain("no longer the one open");
    expect(getRunningCommand("ses_hand_A")).toBeUndefined();

    expect(getRunningCommand("ses_hand_B")).toBeDefined();
    const outcomeB = await promiseB;
    expect(outcomeB.result?.output).toContain("hand_B_output");
    expect(outcomeB.report).not.toContain("not handed");
    expect(getRunningCommand("ses_hand_B")).toBeUndefined();
  });
});
