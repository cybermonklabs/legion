import { messageFor } from "@legion/envoy-client/errors";
import type {
  ToolCallEvent,
  ToolExecutionEndEvent,
  ToolExecutionStartEvent,
  ToolResultEvent,
} from "./pi-types";
import type { StallLimits } from "./stall-limits";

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

export interface StallCall {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly input: Record<string, unknown>;
  readonly startedAt: number | undefined;
  readonly deadlineMs: number | undefined;
  readonly handled: boolean;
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

export interface StallWatchdogLog {
  readonly debug: (message: string, context?: Record<string, unknown>) => void;
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

export interface StallWatchdogDeps {
  readonly now: () => number;
  readonly limits: StallLimits;
  readonly isIdle: () => boolean;
  readonly onOverdue: (call: StallCall, overdue: StallOverdue) => void;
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
  readonly sweep: () => void;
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

export function stallRuleText(rule: StallRule): string {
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
    handled: false,
  };
}

function startArguments(args: unknown): Record<string, unknown> {
  return typeof args === "object" && args !== null && !Array.isArray(args)
    ? (args as Record<string, unknown>)
    : {};
}

export function createStallWatchdog(deps: StallWatchdogDeps): StallWatchdog {
  const calls = new Map<string, StallCall>();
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

  return {
    callRequested: (event) => {
      if (!watching) return;
      calls.set(event.toolCallId, openedCall(event, undefined));
    },

    executionStarted: (event) => {
      if (!watching) return;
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
      closeAll("an assistant message that ended aborted");
    },
    turnEnded: () => closeAll("turn_end"),
    sessionChanged: () => closeAll("a session switch or shutdown"),

    sweep: () => {
      if (calls.size === 0 || deps.isIdle()) return;
      const now = deps.now();
      for (const call of [...calls.values()]) {
        if (call.handled || calls.get(call.toolCallId) !== call) continue;
        const overdue = callOverdue(call, now, deps.limits);
        if (overdue === undefined) continue;
        calls.set(call.toolCallId, { ...call, handled: true });
        try {
          deps.onOverdue(call, overdue);
        } catch (error) {
          deps.log.warn("legion: the stall watch could not report an overdue call", {
            toolCallId: call.toolCallId,
            error: messageFor(error),
          });
        }
      }
    },

    openCalls: () => [...calls.values()],
  };
}
