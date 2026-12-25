import type { LegionStallStoppedRequest } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import type { z } from "zod";
import type {
  ToolCallEvent,
  ToolExecutionEndEvent,
  ToolExecutionStartEvent,
  ToolResultEvent,
} from "./pi-types";
import type { StallLimits } from "./stall-watchdog-limits";

const DECLARED_DEADLINE_LEAST_MS = 1_000;
export const DECLARED_DEADLINE_MOST_MS = 3_600_000;

export interface StallToolDeadline {
  readonly argument: string;
  readonly defaultMs: number;
}

export const STALL_DEADLINE_TOOLS: Readonly<Record<string, StallToolDeadline>> = {
  bash: { argument: "timeout", defaultMs: 300_000 },
};

export const STALL_PAUSED_DEADLINE_TOOLS: readonly string[] = ["eval"];

export type StallStep = "end-processes" | "abort-turn" | "exit-process";

export const STALL_EXIT_CAP = 2;

export const STALL_EXIT_CODE = 1;

export interface StallCall {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly input: Record<string, unknown>;
  readonly startedAt: number | undefined;
  readonly deadlineMs: number | undefined;
  readonly step: number;
  readonly steppedAt: number | undefined;
  readonly told: StallTold | undefined;
}

export type StallRule =
  | { readonly kind: "deadline"; readonly deadlineMs: number; readonly graceMs: number }
  | { readonly kind: "bound"; readonly boundMs: number };

export interface StallOverdue {
  readonly rule: StallRule;
  readonly openMs: number;
  readonly pastMs: number;
}

export interface StallProcess {
  readonly pid: number;
  readonly command: string;
  readonly startedAt: number;
  readonly state: string;
  readonly cpuMs: number;
  readonly toolCallId?: string;
}

export type StallProcessTree =
  | { readonly read: true; readonly processes: readonly StallProcess[] }
  | { readonly read: false; readonly reason: string };

export interface StallEvidence {
  readonly call: StallCall;
  readonly overdue: StallOverdue;
  readonly tree: StallProcessTree;
}

export interface StallTold {
  readonly evidenceWritten: boolean;
  readonly ownerTold: boolean;
}

export interface StallStepRecord {
  readonly call: StallCall;
  readonly step: StallStep;
  readonly openMs: number;
  readonly outcome: string;
}

export interface StallWatchdogProcesses {
  readonly tree: () => Promise<StallProcessTree> | StallProcessTree;
  readonly endCall: (call: StallCall) => Promise<number> | number;
}

export interface StallWatchdogTeller {
  readonly tellOverdue: (evidence: StallEvidence) => Promise<StallTold> | StallTold;
  readonly recordStep: (record: StallStepRecord) => Promise<void> | void;
  readonly tellStopped: (call: StallCall, stop: StallStop) => Promise<void> | void;
}

export type StallStopKind = z.output<typeof LegionStallStoppedRequest>["stop"];

export interface StallStop {
  readonly kind: StallStopKind;
  readonly reason: string;
  readonly exits?: number;
}

export interface StallWatchdogAborter {
  readonly abortTurn: () => Promise<void> | void;
  readonly sendMessage: (text: string) => Promise<void> | void;
}

export interface StallWatchdogExits {
  readonly read: () => Promise<number | undefined> | number | undefined;
  readonly write: (count: number) => Promise<boolean> | boolean;
}

interface StallWatchdogExit {
  readonly counter: StallWatchdogExits;
  readonly exitProcess: (code: number) => void;
}

export interface StallWatchdogLog {
  readonly debug: (message: string, context?: Record<string, unknown>) => void;
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

export interface StallWatchdogDeps {
  readonly now: () => number;
  readonly limits: StallLimits;
  readonly isIdle: () => boolean;
  readonly processes: StallWatchdogProcesses;
  readonly teller: StallWatchdogTeller;
  readonly aborter: StallWatchdogAborter;
  readonly exits: StallWatchdogExit | undefined;
  readonly log: StallWatchdogLog;
}

export interface StallWatchdog {
  readonly callRequested: (event: ToolCallEvent) => void;
  readonly executionStarted: (event: ToolExecutionStartEvent) => void;
  readonly executionEnded: (event: ToolExecutionEndEvent) => void;
  readonly resultDelivered: (event: ToolResultEvent) => void;
  readonly assistantMessage: (message: unknown) => void;
  readonly turnEnded: () => void;
  readonly sessionChanged: () => void;
  readonly sweep: () => Promise<void>;
  readonly openCalls: () => readonly StallCall[];
}

export function effectiveDeadlineMs(
  toolName: string,
  input: Record<string, unknown>
): number | undefined {
  if (STALL_PAUSED_DEADLINE_TOOLS.includes(toolName)) return undefined;
  const tool = STALL_DEADLINE_TOOLS[toolName];
  if (tool === undefined) return undefined;
  const declared = input[tool.argument];
  if (typeof declared !== "number" || !Number.isFinite(declared)) return tool.defaultMs;
  if (declared <= 0) return undefined;
  return Math.min(
    Math.max(declared * 1_000, DECLARED_DEADLINE_LEAST_MS),
    DECLARED_DEADLINE_MOST_MS
  );
}

export function callOverdue(
  call: StallCall,
  now: number,
  limits: StallLimits
): StallOverdue | undefined {
  if (call.startedAt === undefined) return undefined;
  const openMs = now - call.startedAt;
  if (call.deadlineMs !== undefined) {
    const allowed = call.deadlineMs + limits.callGraceMs;
    const rule: StallRule = {
      kind: "deadline",
      deadlineMs: call.deadlineMs,
      graceMs: limits.callGraceMs,
    };
    return openMs > allowed ? { rule, openMs, pastMs: openMs - allowed } : undefined;
  }
  return openMs > limits.callBoundMs
    ? {
        rule: { kind: "bound", boundMs: limits.callBoundMs },
        openMs,
        pastMs: openMs - limits.callBoundMs,
      }
    : undefined;
}

export function restartMessage(call: StallCall, overdue: StallOverdue): string {
  const seconds = Math.round(overdue.openMs / 1_000);
  return (
    `Your turn was ended because its \`${call.toolName}\` call (${call.toolCallId}) had been ` +
    `running ${seconds} seconds with no result, past ${ruleText(overdue.rule)}. Nothing else was ` +
    "touched. Decide whether that call is still worth making, and go on with your work."
  );
}

function ruleText(rule: StallRule): string {
  return rule.kind === "deadline"
    ? `its own ${Math.round(rule.deadlineMs / 1_000)}-second deadline and a ` +
        `${Math.round(rule.graceMs / 1_000)}-second grace`
    : `this role's ${Math.round(rule.boundMs / 1_000)}-second bound`;
}

function assistantAborted(message: unknown): boolean {
  if (typeof message !== "object" || message === null) return false;
  const { role, stopReason } = message as { role?: unknown; stopReason?: unknown };
  return role === "assistant" && stopReason === "aborted";
}

function openedCall(
  call: Pick<ToolCallEvent, "toolCallId" | "toolName" | "input">,
  startedAt: number | undefined
): StallCall {
  return {
    toolCallId: call.toolCallId,
    toolName: call.toolName,
    input: call.input,
    startedAt,
    deadlineMs: effectiveDeadlineMs(call.toolName, call.input),
    step: 0,
    steppedAt: undefined,
    told: undefined,
  };
}

function startArguments(args: unknown): Record<string, unknown> {
  return typeof args === "object" && args !== null && !Array.isArray(args)
    ? (args as Record<string, unknown>)
    : {};
}

type AbortEnd =
  | { readonly kind: "ended" }
  | { readonly kind: "failed"; readonly error: string }
  | { readonly kind: "unsettled" };

async function abortEnd(abort: () => Promise<void> | void, boundMs: number): Promise<AbortEnd> {
  let end: AbortEnd | undefined;
  const settled = (async () => abort())().then(
    () => {
      end = { kind: "ended" };
    },
    (error: unknown) => {
      end = { kind: "failed", error: messageFor(error) };
    }
  );
  const bound = Promise.withResolvers<void>();
  const timer = setTimeout(bound.resolve, boundMs);
  try {
    await Promise.race([settled, bound.promise]);
  } finally {
    clearTimeout(timer);
  }
  return end ?? { kind: "unsettled" };
}

export function createStallWatchdog(deps: StallWatchdogDeps): StallWatchdog {
  const calls = new Map<string, StallCall>();
  let turnOpen = false;
  let turnAborted: string | undefined;
  let sweeping = false;
  const watching = deps.limits.callBoundMs !== 0;

  function close(toolCallId: string, why: string): void {
    if (!calls.delete(toolCallId)) return;
    deps.log.debug("legion: the stall watch closed a tool call's record", { toolCallId, why });
  }

  function closeAll(why: string): void {
    if (calls.size === 0) return;
    deps.log.debug("legion: the stall watch closed every open tool call", {
      why,
      open: calls.size,
    });
    calls.clear();
  }

  async function tell(call: StallCall, overdue: StallOverdue): Promise<StallCall> {
    let tree: StallProcessTree;
    try {
      tree = await deps.processes.tree();
    } catch (error) {
      tree = { read: false, reason: messageFor(error) };
    }
    let told: StallTold;
    try {
      told = await deps.teller.tellOverdue({ call, overdue, tree });
    } catch (error) {
      told = { evidenceWritten: false, ownerTold: false };
      deps.log.warn("legion: the stall watch could not tell the owner of an overdue call", {
        toolCallId: call.toolCallId,
        error: messageFor(error),
      });
    }
    return { ...call, told };
  }

  async function record(call: StallCall, step: StallStep, openMs: number, outcome: string) {
    try {
      await deps.teller.recordStep({ call, step, openMs, outcome });
    } catch (error) {
      deps.log.warn("legion: the stall watch could not record a step", {
        toolCallId: call.toolCallId,
        step,
        error: messageFor(error),
      });
    }
  }

  async function stopped(call: StallCall, stop: StallStop): Promise<void> {
    try {
      await deps.teller.tellStopped(call, stop);
    } catch (error) {
      deps.log.warn("legion: the stall watch could not tell the owner why it stopped", {
        toolCallId: call.toolCallId,
        reason: stop.reason,
        error: messageFor(error),
      });
    }
  }

  async function endProcesses(call: StallCall, overdue: StallOverdue): Promise<void> {
    let outcome: string;
    try {
      const ended = await deps.processes.endCall(call);
      outcome = `ended ${ended} process${ended === 1 ? "" : "es"} of the call`;
    } catch (error) {
      outcome = `the call's processes could not be ended: ${messageFor(error)}`;
    }
    await record(call, "end-processes", overdue.openMs, outcome);
  }

  async function abortTurn(call: StallCall, overdue: StallOverdue): Promise<void> {
    if (turnAborted !== undefined) {
      await record(
        call,
        "abort-turn",
        overdue.openMs,
        `this turn's abort() had already been run for ${turnAborted}, so this call took no ` +
          "abort and no message of its own"
      );
      return;
    }
    turnAborted = call.toolCallId;
    const outcomes: string[] = [];
    const ended = await abortEnd(() => deps.aborter.abortTurn(), deps.limits.stepMs);
    if (ended.kind === "ended") outcomes.push("the turn was ended with the host's abort()");
    else if (ended.kind === "failed") outcomes.push(`the host's abort() failed: ${ended.error}`);
    else {
      outcomes.push(
        `the host's abort() had not returned within the ` +
          `${Math.round(deps.limits.stepMs / 1_000)}-second step gap, so this step ended without ` +
          "it; a later return of it takes no step of its own"
      );
    }
    try {
      await deps.aborter.sendMessage(restartMessage(call, overdue));
      outcomes.push("the session was sent the message naming the ended call");
    } catch (error) {
      outcomes.push(`the session refused the message naming the ended call: ${messageFor(error)}`);
    }
    await record(call, "abort-turn", overdue.openMs, outcomes.join("; "));
  }

  async function exitProcess(
    call: StallCall,
    overdue: StallOverdue,
    exit: StallWatchdogExit
  ): Promise<void> {
    const stopShort = async (stop: StallStop): Promise<void> => {
      await record(call, "exit-process", overdue.openMs, stop.reason);
      await stopped(call, stop);
    };
    if (call.told?.evidenceWritten !== true) {
      return stopShort({
        kind: "evidence-unwritten",
        reason: "the evidence for this call was not written, so the process was not ended",
      });
    }
    const made = await exit.counter.read();
    if (made === undefined) {
      return stopShort({
        kind: "exit-count-unreadable",
        reason: "the stall exit count could not be read, so the process was not ended",
      });
    }
    if (made >= STALL_EXIT_CAP) {
      return stopShort({
        kind: "exit-cap",
        exits: made,
        reason:
          `this worker has already ended itself ${made} times for a stuck call, which is its cap ` +
          `of ${STALL_EXIT_CAP}; the process was not ended`,
      });
    }
    if (!(await exit.counter.write(made + 1))) {
      return stopShort({
        kind: "exit-count-unwritable",
        reason: "the stall exit count could not be written, so the process was not ended",
      });
    }
    await record(
      call,
      "exit-process",
      overdue.openMs,
      `ending this process, stall exit ${made + 1} of ${STALL_EXIT_CAP}`
    );
    exit.exitProcess(STALL_EXIT_CODE);
  }

  const ladder = [endProcesses, abortTurn];
  const { exits } = deps;
  if (exits !== undefined) ladder.push((call, overdue) => exitProcess(call, overdue, exits));

  async function advance(toolCallId: string, now: number): Promise<void> {
    const open = calls.get(toolCallId);
    if (open === undefined) return;
    const step = ladder[open.step];
    if (step === undefined) return;
    const overdue = callOverdue(open, now, deps.limits);
    if (overdue === undefined) return;

    let call = open;
    if (call.told === undefined) {
      call = await tell(call, overdue);
      if (!calls.has(toolCallId)) return;
      calls.set(toolCallId, call);
    } else if (call.steppedAt !== undefined && now - call.steppedAt < deps.limits.stepMs) {
      return;
    }

    await step(call, overdue);

    const after = calls.get(toolCallId);
    if (after === undefined) return;
    calls.set(toolCallId, { ...after, step: call.step + 1, steppedAt: now });
  }

  return {
    callRequested: (event) => {
      if (!watching) return;
      turnOpen = true;
      calls.set(event.toolCallId, openedCall(event, undefined));
    },

    executionStarted: (event) => {
      if (!watching) return;
      turnOpen = true;
      const now = deps.now();
      const open = calls.get(event.toolCallId);
      if (open === undefined) {
        const { toolCallId, toolName } = event;
        const input = startArguments(event.args);
        calls.set(toolCallId, openedCall({ toolCallId, toolName, input }, now));
        return;
      }
      calls.set(event.toolCallId, { ...open, startedAt: now });
    },

    executionEnded: (event) => close(event.toolCallId, "tool_execution_end"),
    resultDelivered: (event) => close(event.toolCallId, "tool_result"),
    assistantMessage: (message) => {
      if (!assistantAborted(message)) return;
      turnAborted = undefined;
      closeAll("an assistant message that ended aborted");
    },
    turnEnded: () => {
      turnOpen = false;
      turnAborted = undefined;
      closeAll("turn_end");
    },
    sessionChanged: () => {
      turnOpen = false;
      turnAborted = undefined;
      closeAll("a session switch or shutdown");
    },

    sweep: async () => {
      if (sweeping || !turnOpen || calls.size === 0) return;
      if (deps.isIdle()) return;
      const now = deps.now();
      const overdue = [...calls.values()]
        .filter((call) => callOverdue(call, now, deps.limits) !== undefined)
        .map((call) => call.toolCallId);
      if (overdue.length === 0) return;
      sweeping = true;
      try {
        for (const toolCallId of overdue) {
          try {
            await advance(toolCallId, now);
          } catch (error) {
            deps.log.warn("legion: the stall watch could not carry a stuck call one step", {
              toolCallId,
              error: messageFor(error),
            });
          }
        }
      } finally {
        sweeping = false;
      }
    },

    openCalls: () => [...calls.values()],
  };
}
