import { describe, expect, test } from "bun:test";
import {
  type AgentStreamFrame,
  type AgentStreamToolApproval,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { until } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import { createPi, sessionContext, useExtensionHarness } from "../test/extension-harness";
import { natsState, responseWithRegistration } from "../test/listener-stand-in";

useExtensionHarness();

const actor = { kind: "person", name: "person@live-requests.local" };
const sessionId = "ses_approval";
const decoder = new TextDecoder();

type Entry = { id: string; parentId: string | null; type: string; [key: string]: unknown };
type Dialog = { toolCallId: string; waitKind: string; signal?: AbortSignal; onTimeout?: () => void };

function approvals(frames: AgentStreamFrame[], id: string) {
  return frames.flatMap((frame) => {
    if (frame.kind === "tool-result" && frame.result.toolCallId === id) {
      return frame.result.approvals ?? [];
    }
    if (frame.kind !== "message") return [];
    return frame.message.parts.flatMap((part) =>
      part.type === "tool-call" && part.toolCallId === id ? (part.approvals ?? []) : []
    );
  });
}

async function host(branch: Entry[] = [], tui = false) {
  globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
  const entry = `./envoy.ts?approval-${crypto.randomUUID()}`;
  // Each launch needs fresh module state, including a resume of this same session.
  const module = (await import(entry)) as EnvoyModule;
  const fixture = createPi();
  const base = sessionContext(sessionId);
  const controller = new AbortController();
  const dialogs = new Map<string, { options: Dialog; answer: (choice?: string) => void }>();
  function local(options: Dialog) {
    const answer = Promise.withResolvers<string | undefined>();
    dialogs.set(options.toolCallId, { options, answer: answer.resolve });
    options.signal?.addEventListener("abort", () => answer.resolve(undefined), { once: true });
    return answer.promise;
  }
  const ui = {
    approve: tui ? (_prompt: unknown, options: Dialog) => local(options) : undefined,
    select: (_title: string, _choices: string[], options: Dialog) => local(options),
  };
  const runner = { getUIContext: () => ui };
  const tools = new Map<string, { name: string; execute: (...args: unknown[]) => Promise<unknown> }>();
  const live = {
    sessionManager: {
      ...base.sessionManager,
      getBranch: () => branch,
      getEntries: () => branch,
      getLeafId: () => branch.at(-1)?.id ?? null,
      getEntry: (id: string) => branch.find((item) => item.id === id),
    },
    agent: {},
    extensionRunner: runner,
    getToolByName: (name: string) => tools.get(name),
  };
  const context = {
    ...base,
    sessionManager: live.sessionManager,
    agent: { kind: "main" as const, id: "Main" },
    abort: () => controller.abort(),
    isIdle: () => false,
  };
  testAgentRoster().push({ id: "Main", kind: "main", session: live, sessionFile: null });
  const append = (type: string, data: object) => {
    branch.push({ id: `e${branch.length}`, parentId: live.sessionManager.getLeafId(), type, ...data });
  };
  await module.default({
    ...fixture.pi,
    appendEntry: (customType, data) => append("custom", { customType, data }),
    setActiveTools: async () => {
      throw new Error("an approval must not change the active tools");
    },
  });
  const hook = async (name: string, data: unknown = {}) => {
    const handler = fixture.handlers.get(name);
    if (!handler) throw new Error(`Missing Pi event handler: ${name}`);
    return handler(data, context);
  };
  await hook("session_start");
  const control = natsState.controls.get(agentStreamControlSubject(sessionId));
  if (!control) throw new Error("No active control subscription");
  const request = async (data: object) => {
    const inbox = `reply-${crypto.randomUUID()}`;
    control.push(JSON.stringify({ v: 1, ...data }), inbox);
    const answer = await until("the control answer", () =>
      natsState.published.find(({ subject }) => subject === inbox)
    );
    return JSON.parse(decoder.decode(answer.data));
  };
  const replay = (compatible = true) => {
    control.push(JSON.stringify({ v: 1, type: "watch", approvals: compatible }));
    return request({ type: "replay" });
  };
  const liveFrames = () =>
    natsState.published
      .filter(({ subject }) => subject === agentStreamFramesSubject(sessionId))
      .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame);
  const submit = (approval: AgentStreamToolApproval, decision: string, extra = {}) =>
    request({
      type: "tool-approval",
      sessionId,
      turnId: approval.turnId,
      requestId: approval.id,
      actor,
      decision,
      ...extra,
    });
  const scheduled = new Map<string, (...args: unknown[]) => Promise<unknown>>();
  const run = async (
    toolCallId: string,
    name: string,
    input: object,
    execute: (...args: unknown[]) => Promise<unknown>,
    preparedAs = toolCallId
  ) => {
    let tool = tools.get(name);
    if (!tool) {
      tool = {
        name,
        execute: (...args) => {
          const call = scheduled.get(String(args[0]));
          if (!call) throw new Error(`Unexpected invocation of ${name}`);
          return call(...args);
        },
      };
      tools.set(name, tool);
    }
    scheduled.set(toolCallId, execute);
    await hook("tool_call", {
      toolCallId: preparedAs,
      toolName: name,
      input: { command: "before the tool hook" },
    });
    const message = {
      role: "assistant",
      timestamp: 1000 + branch.length,
      content: [{ type: "toolCall", name, id: toolCallId, arguments: { i: "Preview" } }],
    };
    await hook("message_start", { message });
    append("message", { message });
    await hook("message_end", { message });
    return tool.execute(toolCallId, input, controller.signal, undefined, {
      sessionManager: live.sessionManager,
      toolCall: {
        index: 0,
        toolCalls: message.content,
        execution: { owner: live.agent, toolCallId, finished: false },
      },
    });
  };
  const open = async (
    toolCallId: string,
    toolName: string,
    input: object,
    options: {
      mode?: string;
      name?: string;
      waitKind?: string;
      restricted?: boolean;
      dialogCallId?: string;
      session?: string;
      preparedAs?: string;
    } = {}
  ) => {
    const key = { toolCallId, toolName, sessionId };
    const issued = Promise.withResolvers<void>();
    const confirmed = Promise.withResolvers<boolean | undefined>();
    const answer = Promise.withResolvers<string | undefined>();
    const dialogId = options.dialogCallId ?? toolCallId;
    const done = run(toolCallId, toolName, input, async () => {
      const native = {
        ...key,
        toolName: options.name ?? toolName,
        sessionId: options.session ?? sessionId,
      };
      await hook("tool_approval_requested", { ...native, approvalMode: options.mode ?? "always-ask" });
      const gate = runner.getUIContext();
      const dialog = { toolCallId: dialogId, waitKind: options.waitKind ?? "permission" };
      const full = `Allow tool: ${toolName}\ntruncated local preview`;
      const session = `Approve ${toolName} for this session`;
      const choices = options.restricted ? ["Approve", "Deny"] : ["Approve", session, "Deny"];
      const pending = gate.approve
        ? gate.approve({ full, compact: full, session }, dialog)
        : gate.select(full, choices, dialog);
      issued.resolve();
      const choice = await pending;
      answer.resolve(choice);
      const approved =
        (await confirmed.promise) ?? ["Approve", "once", session, "session"].includes(choice ?? "");
      await hook("tool_approval_resolved", {
        ...native,
        approved,
        ...(!approved && { reason: "denied by user" }),
      });
      return approved;
    }, options.preparedAs);
    await Promise.race([issued.promise, done]);
    const dialog = dialogs.get(dialogId);
    if (!dialog) throw new Error("The terminal did not receive its original prompt");
    const current = () => approvals(liveFrames(), toolCallId).at(-1);
    const pending = () => {
      const value = current();
      if (value?.state !== "pending") throw new Error(`No waiting request on ${toolCallId}`);
      return value;
    };
    return {
      dialog,
      current,
      pending,
      answer: answer.promise,
      confirm: (result?: boolean) => {
        confirmed.resolve(result);
        return done;
      },
    };
  };
  return {
    branch,
    hook,
    open,
    run,
    request,
    replay,
    submit,
    control,
    append,
    async close() {
      await hook("session_shutdown");
      testAgentRoster().splice(0);
    },
  };
}

describe("Oh My Pi native tool approvals", () => {
  test("RPC decisions reach only their own call, with its effective input and confirmed outcome", async () => {
    const pi = await host();
    try {
      await pi.replay();
      await pi.hook("agent_start");
      const first = await pi.open("one", "bash", { command: "printf first", timeout: 10 });
      const pending = first.pending();
      expect(pending).toMatchObject({ toolName: "bash", input: { command: "printf first", timeout: 10 } });
      const file = await pi.open("two", "write", { path: "a.txt", content: "one\ntwo\n" });
      const second = file.pending();
      expect(second.input).toEqual({ path: "a.txt", content: "one\ntwo\n" });
      expect(await pi.submit(pending, "deny", { reason: "not supported" })).toEqual({ v: 1, outcome: "refused" });
      expect((await pi.submit(second, "approve", { turnId: "stale" })).outcome).not.toBe("submitted");
      expect(await pi.submit(pending, "approve")).toEqual({ v: 1, outcome: "submitted" });
      expect(await first.answer).toBe("Approve");
      expect(first.dialog.options.signal?.aborted).toBe(true);
      expect(first.current()?.state).toBe("pending");
      expect((await pi.submit(pending, "deny")).outcome).not.toBe("submitted");
      expect(file.dialog.options.signal?.aborted).toBe(false);
      await first.confirm();
      expect(first.current()).toEqual({ ...pending, state: "approved", decider: actor });
      expect(await pi.submit(second, "deny")).toEqual({ v: 1, outcome: "submitted" });
      expect(await file.answer).toBe("Deny");
      await file.confirm();
      expect(file.current()).toEqual({ ...second, state: "denied", decider: actor });
      const repeat = await pi.open("again", "bash", { command: "printf first", timeout: 10 });
      const third = repeat.pending();
      expect(third.id).not.toBe(pending.id);
      expect((await pi.submit(pending, "approve")).outcome).not.toBe("submitted");
      expect(await pi.submit(third, "approve")).toEqual({ v: 1, outcome: "submitted" });
      await repeat.confirm(false);
      expect(repeat.current()?.state).toBe("denied");
      expect(repeat.current()?.decider).toBeUndefined();
    } finally {
      await pi.close();
    }
  });

  test("terminal first wins even before Pi confirms; TUI browser approval grants only once", async () => {
    const pi = await host([], true);
    try {
      await pi.replay();
      await pi.hook("agent_start");
      const call = await pi.open("m1", "mcp__files_save", { args: { rows: [" ", null, false] } });
      const request = call.pending();
      expect(request.input).toEqual({ args: { rows: [" ", null, false] } });
      call.dialog.answer("deny");
      expect(await call.answer).toBe("deny");
      expect((await pi.submit(request, "approve")).outcome).not.toBe("submitted");
      await call.confirm();
      expect(call.current()).toEqual({ ...request, state: "denied", decider: { kind: "terminal" } });
      const next = await pi.open("m2", "mcp__files_save", { args: { rows: [" ", null, false] } });
      expect((await pi.submit(next.pending(), "approve")).outcome).toBe("submitted");
      expect(await next.answer).toBe("once");
      next.dialog.answer("deny");
      await next.confirm();
      expect(next.current()).toMatchObject({ state: "approved", decider: actor });
    } finally {
      await pi.close();
    }
  });

  test("a late native verdict from an ended turn cannot settle a reused tool-call ID", async () => {
    const pi = await host();
    try {
      await pi.replay();
      await pi.hook("agent_start");
      const old = await pi.open("reused", "bash", { command: "pwd" });
      const original = old.pending();
      expect((await pi.submit(original, "approve")).outcome).toBe("submitted");
      expect(await old.answer).toBe("Approve");
      await pi.hook("agent_end");
      expect(old.current()).toEqual({ ...original, state: "unknown" });
      await pi.hook("agent_start");
      const next = await pi.open("reused", "bash", { command: "pwd" });
      const pending = next.pending();
      expect(pending.turnId).not.toBe(original.turnId);
      expect(pending.id).not.toBe(original.id);
      await old.confirm();
      expect((await pi.submit(original, "approve")).outcome).not.toBe("submitted");
      expect(next.current()).toEqual(pending);
      next.dialog.answer("Approve bash for this session");
      expect(await next.confirm()).toBe(true);
      expect(next.current()).toEqual({ ...pending, state: "approved", decider: { kind: "terminal" } });
      const replay = await pi.replay();
      const rows = replay.frames.filter((frame: AgentStreamFrame) => frame.kind === "message");
      const displayed = rows
        .map((frame: AgentStreamFrame) => approvals([frame], "reused"))
        .filter((requests: AgentStreamToolApproval[]) => requests.length > 0);
      expect(displayed).toEqual([
        [{ ...original, state: "unknown" }],
        [{ ...pending, state: "approved", decider: { kind: "terminal" } }],
      ]);
    } finally {
      await pi.close();
    }
  });

  test("Stop withdraws the native wait without credit; an earlier local timeout has no actor", async () => {
    const pi = await host();
    try {
      await pi.replay();
      await pi.hook("agent_start");
      const timeout = await pi.open("late", "edit", { path: "file", changes: [] });
      const late = timeout.pending();
      timeout.dialog.options.onTimeout?.();
      timeout.dialog.answer();
      await timeout.confirm();
      expect(timeout.current()).toEqual({ ...late, state: "cancelled" });
      const waiting = await pi.open("stop", "bash", { command: "pwd" });
      const pending = waiting.pending();
      pi.control.push(JSON.stringify({ v: 1, type: "interrupt", turnId: pending.turnId }), "stop-reply");
      expect((await pi.submit(pending, "approve")).outcome).not.toBe("submitted");
      expect(waiting.dialog.options.signal?.aborted).toBe(true);
      expect(await waiting.confirm()).toBe(false);
      expect(waiting.current()).toEqual({ ...pending, state: "cancelled" });
      await pi.hook("agent_end");
    } finally {
      await pi.close();
    }
  });

  test("unrelated prompts stay local; changed input and old viewers cannot consume a request", async () => {
    const pi = await host();
    try {
      await pi.replay(false);
      await pi.hook("agent_start");
      const inputWithoutPrompt = { command: "pwd" };
      const result = await pi.run("no-prompt", "bash", inputWithoutPrompt, async (_id, args) => args);
      expect(result).toBe(inputWithoutPrompt);
      expect(approvals((await pi.replay(false)).frames, "no-prompt")).toEqual([]);
      for (const [id, name, opts] of [
        ["question", "ask", { waitKind: "question" }],
        ["mismatch", "bash", { name: "write" }],
        ["another-request", "bash", { dialogCallId: "different" }],
        ["another-execution", "bash", { preparedAs: "not-scheduled" }],
        ["another-session", "bash", { session: "not-this-session" }],
        ["override", "write", { restricted: true }],
        ["policy", "write", { mode: "yolo" }],
      ] as const) {
        const local = await pi.open(id, name, {}, opts);
        expect(local.current()).toBeUndefined();
        local.dialog.answer("Approve");
        expect(await local.confirm()).toBe(true);
      }
      const input = { command: "pwd" };
      const call = await pi.open("local", "bash", input);
      const pending = call.pending();
      expect((await pi.submit(pending, "approve")).outcome).not.toBe("submitted");
      await pi.replay();
      input.command = "ls";
      expect((await pi.submit(pending, "approve")).outcome).not.toBe("submitted");
      expect(pending.input).toEqual({ command: "pwd" });
      call.dialog.answer("Deny");
      expect(await call.confirm()).toBe(false);
    } finally {
      await pi.close();
    }
  });

  test("resume shows confirmed attribution before compaction and never revives a lost prompt", async () => {
    const pi = await host();
    let branch: Entry[];
    let confirmed: AgentStreamToolApproval;
    let lost: AgentStreamToolApproval;
    try {
      await pi.replay();
      await pi.hook("agent_start");
      const earlier = await pi.open("earlier", "bash", { command: "pwd" });
      confirmed = earlier.pending();
      await pi.submit(confirmed, "approve");
      await earlier.confirm();
      const current = await pi.open("current", "write", { path: "a", content: "b" });
      lost = current.pending();
      const kept = pi.branch.findLast((entry) => entry.type === "message");
      pi.append("compaction", { firstKeptEntryId: kept?.id });
      branch = structuredClone(pi.branch);
      current.dialog.answer("Deny");
      await current.confirm();
    } finally {
      await pi.close();
    }
    const resumed = await host(branch);
    try {
      const replay = await resumed.replay();
      const stored = branch.filter((row) => row.customType === "envoy-tool-approval");
      expect(stored.map((row) => row.data)).toContainEqual(expect.objectContaining({ sessionId, approval: lost }));
      expect(approvals(replay.frames, "current")).toEqual([{ ...lost, state: "unknown" }]);
      expect(approvals(replay.frames, "earlier")).toEqual([]);
      expect(typeof replay.earlier).toBe("string");
      const page = await resumed.request({ type: "history", before: replay.earlier });
      expect(approvals(page.frames, "earlier")).toEqual([{ ...confirmed, state: "approved", decider: actor }]);
      expect((await resumed.submit(lost, "approve")).outcome).not.toBe("submitted");
    } finally {
      await resumed.close();
    }
  });
});
