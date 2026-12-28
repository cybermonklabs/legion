import { AsyncLocalStorage } from "node:async_hooks";
import {
  type AgentStreamApprovalAck,
  type AgentStreamApprovalDecision,
  type AgentStreamToolApproval,
  readAgentStreamApprovals,
} from "@legion/contracts";
import { scrub } from "@legion/contracts/held-secrets";
import type { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { customData } from "@legion/pi-shared/custom-entry";
import type { PiApi, SessionContext, ToolCallEvent } from "@legion/pi-shared/pi-types";
import { type LiveAgentSession, liveAgentSession } from "@legion/pi-shared/subagent-session";

const ENTRY = "envoy-tool-approval";

type NativeKey = { sessionId: string; toolCallId: string; toolName: string };
type Verdict = NativeKey & { approved: boolean; reason?: string };
type Winner =
  | "cancelled"
  | "unknown"
  | {
      decision: AgentStreamApprovalDecision["decision"];
      actor: AgentStreamApprovalDecision["actor"] | { kind: "terminal" };
    };

declare module "@legion/pi-shared/pi-types" {
  interface PiEventContract {
    readonly tool_approval_requested: {
      readonly event: NativeKey & { approvalMode: string };
      readonly result: undefined;
    };
    readonly tool_approval_resolved: { readonly event: Verdict; readonly result: undefined };
  }
}

interface DialogOptions {
  waitKind?: string;
  toolCallId?: string;
  signal?: AbortSignal;
  onTimeout?: () => void;
}

interface ApprovalUI {
  approve?(prompt: { full: string; session?: string }, options?: DialogOptions): Promise<unknown>;
  select(title: string, choices: string[], options?: DialogOptions): Promise<unknown>;
}

interface Runner {
  getUIContext(): ApprovalUI;
}

interface NativeTool {
  name: string;
  customWireName?: string;
  execute(
    id: string,
    input: unknown,
    signal?: AbortSignal,
    update?: unknown,
    context?: {
      sessionManager?: SessionContext["sessionManager"];
      toolCall?: {
        index: number;
        toolCalls: readonly { id: string; name: string }[];
        execution: { owner: unknown; toolCallId: string; finished: boolean };
      };
    }
  ): Promise<unknown>;
}

type NativeSession = LiveAgentSession & {
  agent: object;
  isAborting?: boolean;
  extensionRunner?: Runner;
  getToolByName?(name: string): NativeTool | undefined;
  storeMask?(): { maskText(text: string): string } | null;
};

interface Call extends NativeKey {
  live: NativeSession;
  turnId: string;
  input: unknown;
  signal?: AbortSignal;
  execution: { finished: boolean };
  requested?: boolean;
  wait?: Wait;
}

interface Wait {
  submit(decision: AgentStreamApprovalDecision): AgentStreamApprovalAck;
  cancel(): void;
  finish(verdict?: Verdict): void;
}

interface Host {
  currentTurn(session: string): string | undefined;
  isOpen(session: string): boolean;
  publisher(session: string): AgentStreamPublisher | undefined;
  warn(error: unknown): void;
}

function matches(call: Call | undefined, event: NativeKey): call is Call {
  return (
    call !== undefined &&
    call.sessionId === event.sessionId &&
    call.toolCallId === event.toolCallId &&
    call.toolName === event.toolName
  );
}

export class OmpToolApprovals {
  readonly #pi: PiApi;
  readonly #host: Host;
  readonly #scope = new AsyncLocalStorage<Call>();
  readonly #prepared = new Map<string, NativeTool>();
  readonly #waits = new Map<string, Wait>();
  readonly #restore = new Map<NativeTool | Runner, () => void>();

  constructor(pi: PiApi, host: Host) {
    this.#pi = pi;
    this.#host = host;
    pi.on("tool_approval_requested", async (event) => {
      const call = this.#scope.getStore();
      if (
        !matches(call, event) ||
        event.approvalMode !== "always-ask" ||
        call.wait ||
        host.currentTurn(event.sessionId) !== call.turnId
      ) return;
      const runner = call.live.extensionRunner;
      if (!runner || typeof runner.getUIContext !== "function") return;
      call.requested = true;
      if (this.#restore.has(runner)) return;
      const original = runner.getUIContext;
      const getUIContext = () => {
        const ui = original.call(runner);
        const current = this.#scope.getStore();
        if (!current?.requested || current.live.extensionRunner !== runner) return ui;
        return this.#approvalUI(current, ui);
      };
      this.#install(runner, "getUIContext", getUIContext);
    });
    pi.on("tool_approval_resolved", async (event) => {
      const call = this.#scope.getStore();
      if (!matches(call, event)) return;
      call.requested = false;
      call.wait?.finish(event);
    });
  }

  // Pi defines these on the prototype. Remove only our own override on
  // teardown, leaving any newer binding installed by the host in place.
  #install<T extends NativeTool | Runner, K extends keyof T>(target: T, key: K, method: T[K]): void {
    const prior = Object.getOwnPropertyDescriptor(target, key);
    try {
      Object.defineProperty(target, key, {
        value: method,
        configurable: true,
        writable: true,
        enumerable: prior?.enumerable ?? false,
      });
      this.#restore.set(target, () => {
        if (Object.getOwnPropertyDescriptor(target, key)?.value !== method) return;
        if (prior) Object.defineProperty(target, key, prior);
        else Reflect.deleteProperty(target, key);
      });
    } catch (error) {
      this.#host.warn(error);
    }
  }

  // Pi's approval events omit the input. tool_call precedes hook rewrites, and
  // tool_execution_start can arrive after the dialog. Bind the actual execute
  // arguments and cancellation signal to this run, not a reusable call ID.
  prepare(event: ToolCallEvent, context: SessionContext): void {
    if (!context.hasUI || event.toolName === "ask") return;
    const sessionId = context.sessionManager.getSessionId();
    const turnId = this.#host.currentTurn(sessionId);
    if (!turnId) return;
    const live = liveAgentSession(sessionId) as NativeSession | undefined;
    const tool = live?.getToolByName?.(event.toolName);
    if (!live || !tool || tool.name !== event.toolName) return;
    this.#prepared.set(event.toolCallId, tool);
    if (this.#restore.has(tool)) return;
    const original = tool.execute;
    const execute: NativeTool["execute"] = (...args) => {
      const [toolCallId, input, signal, , ctx] = args;
      const batch = ctx?.toolCall;
      const scheduled = batch?.toolCalls[batch.index];
      const execution = batch?.execution;
      const run = () => original.apply(tool, args);
      if (
        this.#prepared.get(toolCallId) !== tool ||
        !execution ||
        execution.owner !== live.agent ||
        execution.toolCallId !== toolCallId ||
        scheduled?.id !== toolCallId ||
        (scheduled.name !== tool.name && scheduled.name !== tool.customWireName) ||
        ctx?.sessionManager?.getSessionId() !== sessionId ||
        this.#host.currentTurn(sessionId) !== turnId
      ) {
        return run();
      }
      this.#prepared.delete(toolCallId);
      const call: Call = {
        sessionId,
        turnId,
        toolCallId,
        toolName: tool.name,
        input,
        signal,
        live,
        execution,
      };
      return this.#scope.run(call, run).finally(() => call.wait?.finish());
    };
    this.#install(tool, "execute", execute);
  }

  // At this pin only a mode-raised write/exec prompt offers a session
  // choice. Never answer that choice, a policy override or a safety check.
  #approvalUI(call: Call, ui: ApprovalUI): ApprovalUI {
    const header = `Allow tool: ${call.toolName}`;
    const matchesPrompt = (title: string, options?: DialogOptions): options is DialogOptions =>
      call.requested === true &&
      options?.waitKind === "permission" &&
      options.toolCallId === call.toolCallId &&
      (title === header || title.startsWith(`${header}\n`));
    const wrapped: ApprovalUI = Object.create(ui);
    const approve = ui.approve;
    if (approve) {
      wrapped.approve = (prompt, options) => {
        if (!prompt.session || !matchesPrompt(prompt.full, options)) {
          return approve.call(ui, prompt, options);
        }
        return this.#open(call, ui, options, "session", (opts) => approve.call(ui, prompt, opts));
      };
    } else {
      wrapped.select = (title, choices, options) => {
        if (
          !matchesPrompt(title, options) ||
          choices.length !== 3 ||
          choices[0] !== "Approve" ||
          choices[2] !== "Deny" ||
          typeof choices[1] !== "string" ||
          !choices[1].endsWith(" for this session")
        ) {
          return ui.select(title, choices, options);
        }
        return this.#open(call, ui, options, choices[1], (opts) => ui.select(title, choices, opts));
      };
    }
    return wrapped;
  }

  #open(
    call: Call,
    ui: ApprovalUI,
    options: DialogOptions,
    sessionChoice: string,
    local: (options: DialogOptions) => Promise<unknown>
  ): Promise<unknown> {
    call.requested = false;
    const { sessionId, turnId, toolCallId, toolName, live } = call;
    const approve = ui.approve ? "once" : "Approve";
    const deny = ui.approve ? "deny" : "Deny";
    const aborted = () =>
      call.execution.finished || live.isAborting || call.signal?.aborted || options.signal?.aborted;
    if (aborted()) return Promise.resolve(deny);
    const runner = live.extensionRunner;
    const current = () =>
      this.#host.currentTurn(sessionId) === turnId &&
      liveAgentSession(sessionId) === live &&
      live.extensionRunner === runner &&
      runner?.getUIContext() === ui;
    if (!current()) return local(options);
    let input: unknown;
    let encoded: string;
    try {
      encoded = JSON.stringify(call.input);
      const mask = live.storeMask?.();
      if (encoded && scrub(encoded) === encoded && (!mask || mask.maskText(encoded) === encoded)) {
        input = JSON.parse(encoded);
      }
    } catch (error) {
      this.#host.warn(error);
      return local(options);
    }
    if (input === undefined) return local(options);
    const id = crypto.randomUUID();
    const request = { id, turnId, toolCallId, toolName, input };
    const dismiss = new AbortController();
    const answer = Promise.withResolvers<unknown>();
    let winner: Winner | undefined;
    const take = (source: Winner) => {
      if (winner !== undefined) return false;
      winner = source;
      call.signal?.removeEventListener("abort", cancel);
      options.signal?.removeEventListener("abort", cancel);
      return true;
    };
    const cancel = () => {
      if (!take("cancelled")) return;
      answer.resolve(deny);
      dismiss.abort();
    };
    const wait: Wait = {
      cancel,
      submit: (decision) => {
        if (winner || decision.turnId !== turnId || decision.reason !== undefined) return "refused";
        if (call.wait !== wait || aborted() || !current()) return "unavailable";
        try {
          if (JSON.stringify(call.input) !== encoded) return "unavailable";
        } catch (error) {
          this.#host.warn(error);
          return "unavailable";
        }
        if (!take(decision)) return "refused";
        answer.resolve(decision.decision === "approve" ? approve : deny);
        dismiss.abort();
        return "submitted";
      },
      finish: (verdict) => {
        if (call.wait !== wait) return;
        call.wait = undefined;
        this.#waits.delete(id);
        const source = winner;
        cancel();
        if (source === "cancelled" && !verdict?.approved) {
          this.#record(sessionId, { ...request, state: "cancelled" });
        } else if (verdict?.approved || verdict?.reason === "denied by user") {
          const approved = verdict.approved;
          const decider =
            typeof source === "object" && (source.decision === "approve") === approved
              ? source.actor
              : undefined;
          this.#record(sessionId, {
            ...request,
            state: approved ? "approved" : "denied",
            ...(decider && { decider }),
          });
        } else {
          this.#record(sessionId, { ...request, state: "unknown" });
        }
      },
    };
    call.wait = wait;
    this.#waits.set(id, wait);
    call.signal?.addEventListener("abort", cancel, { once: true });
    options.signal?.addEventListener("abort", cancel, { once: true });
    const prompt = local({
      ...options,
      signal: dismiss.signal,
      onTimeout: () => {
        if (take("cancelled")) answer.resolve(deny);
        options.onTimeout?.();
      },
    });
    void prompt.then(
      (choice) => {
        let source: Winner = choice === undefined ? "cancelled" : "unknown";
        if (choice === approve || choice === sessionChoice) {
          source = { decision: "approve", actor: { kind: "terminal" } };
        } else if (choice === deny) {
          source = { decision: "deny", actor: { kind: "terminal" } };
        }
        if (take(source)) answer.resolve(choice);
      },
      (error: unknown) => {
        if (take("unknown")) answer.reject(error);
      }
    );
    this.#record(sessionId, { ...request, state: "pending" });
    return answer.promise;
  }

  #record(sessionId: string, approval: AgentStreamToolApproval): void {
    const publisher = this.#host.publisher(sessionId);
    if (!publisher) return;
    try {
      const callKey = publisher.setToolApproval(approval);
      if (this.#host.isOpen(sessionId) && approval.state !== "unknown") {
        this.#pi.appendEntry(ENTRY, { sessionId, approval, callKey });
      }
    } catch (error) {
      this.#host.warn(error);
    }
  }

  submit(decision: AgentStreamApprovalDecision): AgentStreamApprovalAck {
    return this.#waits.get(decision.requestId)?.submit(decision) ?? "unavailable";
  }

  stop(): void {
    for (const wait of this.#waits.values()) wait.cancel();
  }

  end(): void {
    this.#prepared.clear();
    for (const wait of this.#waits.values()) wait.finish();
    for (const restore of this.#restore.values()) {
      try {
        restore();
      } catch (error) {
        this.#host.warn(error);
      }
    }
    this.#restore.clear();
  }

  restore(session: string, ring: AgentStreamPublisher, branch: readonly unknown[], start: number): void {
    for (let i = start; i < branch.length; i++) {
      const data = customData(branch[i], ENTRY);
      if (
        typeof data !== "object" ||
        data === null ||
        !("sessionId" in data) ||
        data.sessionId !== session ||
        !("approval" in data)
      ) continue;
      const approval = readAgentStreamApprovals([data.approval])?.[0];
      if (!approval || approval.acceptsReason || approval.reason !== undefined) continue;
      ring.setToolApproval(
        approval.state === "pending" && !this.#waits.has(approval.id)
          ? { ...approval, state: "unknown" }
          : approval,
        "callKey" in data && typeof data.callKey === "string" ? data.callKey : undefined
      );
    }
  }
}
