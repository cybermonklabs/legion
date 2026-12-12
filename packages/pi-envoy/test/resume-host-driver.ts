// Loaded before the real plugins, with the frozen host observer loaded last. Beside node's own
// modules it imports at run time only the pure digest beside it and, as its one SDK import, the
// compiled host's own embedded `AgentRegistry`; only the context-digest action reads either. Every
// other operation uses the manager and storage of the compiled host.
import crypto from "node:crypto";
import { appendFileSync } from "node:fs";
import { syncBuiltinESMExports } from "node:module";
import type { PiApi, SessionReducer } from "@legion/pi-shared/pi-types";
// The namespace, not a named import: a host without the export answers the context-digest action
// with a refusal rather than failing this driver's load, as in envoy.ts.
import * as sdk from "@oh-my-pi/pi-coding-agent";
import { type ContextDigest, contextDigest } from "./resume-host-context-digest";

// Structural types only for the real compiled manager. The plugin workspace deliberately does
// not install a second SDK; these members were read from the frozen host source.
interface HostManager {
  getSessionId(): string;
  isHistoryLoaded(): boolean;
  readReducer<State, Answer>(reducer: SessionReducer<State, Answer>): Answer;
  getEntry(id: string):
    | {
        type: string;
        summary: string;
        shortSummary: string;
        tokensBefore: number;
        resume?: { reducers: { digest: string } };
      }
    | undefined;
  appendCompaction(
    summary: string,
    shortSummary: string,
    keep: string,
    tokens: number,
    options: { method: "soft" }
  ): unknown;
  flush(): Promise<void>;
}
function requireHostManager(manager: unknown): asserts manager is HostManager {
  if (
    typeof manager !== "object" ||
    manager === null ||
    typeof Reflect.get(manager, "getSessionId") !== "function" ||
    typeof Reflect.get(manager, "isHistoryLoaded") !== "function" ||
    typeof Reflect.get(manager, "readReducer") !== "function" ||
    typeof Reflect.get(manager, "getEntry") !== "function" ||
    typeof Reflect.get(manager, "appendCompaction") !== "function" ||
    typeof Reflect.get(manager, "flush") !== "function"
  ) {
    throw new Error("the actual host is missing a required session manager method");
  }
}

/**
 * The live message array of `session`: `session.messages` (the agent's own `state.messages`), the
 * array `get_messages` answers with, found in the actual host's process-wide roster as envoy.ts's
 * `liveAgentSession` finds it. The plugin workspace declares less of a live session than the host
 * holds, so each member read here is checked at run time. Refused on a host without the registry,
 * for a session it lists no live session or more than one under, and for a busy one: one that is
 * streaming or compacting, which `get_messages_page` refuses as `session_busy` too. Nothing is
 * loaded, built or changed: the array is the one the session already holds.
 */
function liveMessages(session: string): readonly unknown[] {
  const member = (value: unknown, key: string): unknown =>
    typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
  const registry: unknown = sdk.AgentRegistry;
  if (typeof registry !== "function" || typeof Reflect.get(registry, "global") !== "function") {
    throw new Error("the actual host exports no AgentRegistry");
  }
  const roster: unknown = sdk.AgentRegistry.global();
  const list = member(roster, "list");
  if (typeof list !== "function") throw new Error("the actual host's AgentRegistry has no list()");
  const refs: unknown = Reflect.apply(list, roster, []);
  if (!Array.isArray(refs)) throw new Error("the actual host's AgentRegistry listed no array");
  const found = new Set<object>();
  for (const ref of refs) {
    const candidate = member(ref, "session");
    // A parked or aborted agent lists no live session.
    if (typeof candidate !== "object" || candidate === null) continue;
    const manager = member(candidate, "sessionManager");
    const getSessionId = member(manager, "getSessionId");
    if (typeof getSessionId !== "function") {
      throw new Error("a live session of the actual host has no sessionManager.getSessionId()");
    }
    if (Reflect.apply(getSessionId, manager, []) === session) found.add(candidate);
  }
  if (found.size !== 1) {
    throw new Error(`the actual host lists ${found.size} live sessions under ${session}, not one`);
  }
  const [live] = found;
  const messages = member(live, "messages");
  const streaming = member(live, "isStreaming");
  const compacting = member(live, "isCompacting");
  if (!Array.isArray(messages)) throw new Error("the actual live session has no messages array");
  if (typeof streaming !== "boolean" || typeof compacting !== "boolean") {
    throw new Error("the actual live session reports no isStreaming or isCompacting");
  }
  if (streaming || compacting) {
    throw new Error("the actual live session is streaming or compacting, so it is not read");
  }
  return messages;
}

const NativeDate = Date;
let now = Number(process.env.OMP_TEST_PROOF_NOW);
if (!Number.isSafeInteger(now)) throw new Error("OMP_TEST_PROOF_NOW must be an epoch millisecond");
// A deterministic wall clock, not fake timers. Network deadlines and timer callbacks retain their
// real scheduling, exactly as the source fixture's setSystemTime does.
globalThis.Date = new Proxy(NativeDate, {
  construct(target, args, newTarget) {
    return Reflect.construct(target, args.length === 0 ? [now] : args, newTarget);
  },
  apply() {
    return new NativeDate(now).toString();
  },
  get(target, key, receiver) {
    return key === "now" ? () => now : Reflect.get(target, key, receiver);
  },
});
let nextId = Number(process.env.OMP_TEST_PROOF_ID_START ?? "0");
const uuid = (): `${string}-${string}-${string}-${string}-${string}` =>
  `00000000-0000-4000-8000-${(++nextId).toString(16).padStart(12, "0")}`;
crypto.randomUUID = uuid;
syncBuiltinESMExports();
Object.defineProperty(globalThis.crypto, "randomUUID", { configurable: true, value: uuid });
let randomState = (nextId ^ 0x9e3779b9) >>> 0;
Object.defineProperty(globalThis.crypto, "getRandomValues", {
  configurable: true,
  value: (array: ArrayBufferView) => {
    const bytes = new Uint8Array(array.buffer, array.byteOffset, array.byteLength);
    for (let index = 0; index < bytes.length; index++) {
      randomState ^= randomState << 13;
      randomState ^= randomState >>> 17;
      randomState ^= randomState << 5;
      bytes[index] = randomState & 255;
    }
    return array;
  },
});

interface FixtureState {
  entries: number;
  compaction?: string;
}
const fixtureState: SessionReducer<FixtureState, FixtureState> = {
  id: "fixture.real-plugin-driver",
  version: 1,
  scope: "file",
  retains: "the entry count and latest compaction id for test-only metadata observations",
  init: () => ({ entries: 0 }),
  step(state, entry) {
    state.entries++;
    if (entry.type === "compaction" && typeof entry.id === "string") state.compaction = entry.id;
  },
  read: (state) => ({ ...state }),
  validate: (state): state is FixtureState =>
    typeof state === "object" &&
    state !== null &&
    Number.isSafeInteger(Reflect.get(state, "entries")) &&
    (Reflect.get(state, "compaction") === undefined ||
      typeof Reflect.get(state, "compaction") === "string"),
};

export default function resumeHostDriver(pi: PiApi) {
  const output = process.env.OMP_TEST_PROOF_DRIVER_OUTPUT;
  if (!output) throw new Error("OMP_TEST_PROOF_DRIVER_OUTPUT must name an owned JSONL file");
  if (!pi.registerSessionReducer) throw new Error("the actual host must support session reducers");
  pi.registerSessionReducer(fixtureState);
  const observe = (phase: string, manager: unknown, context?: ContextDigest) => {
    requireHostManager(manager);
    const host: unknown = manager.constructor;
    if (
      typeof host !== "function" ||
      !("transcriptLoads" in host) ||
      typeof host.transcriptLoads !== "object" ||
      host.transcriptLoads === null ||
      !("partial" in host.transcriptLoads) ||
      typeof host.transcriptLoads?.partial !== "number" ||
      !("full" in host.transcriptLoads) ||
      typeof host.transcriptLoads.full !== "number" ||
      !("history" in host.transcriptLoads) ||
      typeof host.transcriptLoads.history !== "number" ||
      !("recovery" in host.transcriptLoads) ||
      typeof host.transcriptLoads.recovery !== "number" ||
      !("historyFenceHits" in host) ||
      typeof host.historyFenceHits !== "object" ||
      host.historyFenceHits === null ||
      !("total" in host.historyFenceHits) ||
      typeof host.historyFenceHits?.total !== "number" ||
      !("byOperation" in host.historyFenceHits) ||
      typeof host.historyFenceHits.byOperation !== "object" ||
      host.historyFenceHits.byOperation === null ||
      !("historyFallbacks" in host) ||
      typeof host.historyFallbacks !== "object" ||
      host.historyFallbacks === null
    ) {
      throw new Error("the actual host is missing a required history counter");
    }
    const state = manager.readReducer(fixtureState);
    const compaction = state.compaction ? manager.getEntry(state.compaction) : undefined;
    appendFileSync(
      output,
      `${JSON.stringify({
        phase,
        sessionId: manager.getSessionId(),
        loaded: manager.isHistoryLoaded(),
        loads: { ...host.transcriptLoads },
        fences: host.historyFenceHits.total,
        fenceOperations: { ...host.historyFenceHits.byOperation },
        fallbacks: { ...host.historyFallbacks },
        traceConfigured: process.env.OMP_TEST_RESUME_HOST_TRACE !== undefined,
        prefixGateConfigured: process.env.OMP_TEST_RESUME_PREFIX_GATE_URL !== undefined,
        recordDigest:
          compaction?.type === "compaction" ? compaction.resume?.reducers.digest : undefined,
        ...(context === undefined ? {} : { context }),
      })}\n`
    );
  };
  // The real reducer declaration above makes these hooks eligible for partial startup. Neither
  // hook walks entries, changes context, or swallows a history fence.
  pi.on("session_start", async (_event, ctx) =>
    observe("before_plugin_startup", ctx.sessionManager)
  );
  pi.on("before_agent_start", async (_event, ctx) =>
    observe("before_agent_start", ctx.sessionManager)
  );
  pi.on("context", async (_event, ctx) => {
    observe("context", ctx.sessionManager);
  });
  pi.registerCommand("resume-proof", {
    description: "Control the isolated real-plugin resume fixture",
    handler: async (args, ctx) => {
      const input: { action: string; at?: number; keep?: string } = JSON.parse(args);
      const manager = ctx.sessionManager;
      requireHostManager(manager);
      let context: ContextDigest | undefined;
      if (input.action === "clock") {
        if (!Number.isSafeInteger(input.at)) throw new Error("clock needs integer at");
        now = input.at!;
      } else if (input.action === "cut") {
        if (
          typeof input.keep !== "string" ||
          (input.keep !== "" && manager.getEntry(input.keep) === undefined)
        ) {
          throw new Error(
            "cut must keep an actual entry in this host, or no entry with an empty keep id"
          );
        }
        const state = manager.readReducer(fixtureState);
        const previous = state.compaction ? manager.getEntry(state.compaction) : undefined;
        if (previous?.type !== "compaction")
          throw new Error("cut needs an actual earlier compaction");
        manager.appendCompaction(
          previous.summary,
          previous.shortSummary,
          input.keep,
          previous.tokensBefore,
          {
            method: "soft",
          }
        );
        await manager.flush();
      } else if (input.action === "context-digest") {
        // The command's own session as the host holds it now; no row of an earlier read is reused.
        context = contextDigest(liveMessages(manager.getSessionId()));
      } else if (input.action === "flush") {
        await manager.flush();
      } else if (input.action !== "status") {
        throw new Error(`unknown resume-proof action ${input.action}`);
      }
      observe(input.action, manager, context);
    },
  });
}
