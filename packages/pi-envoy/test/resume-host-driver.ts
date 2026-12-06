// Loaded before the real plugins, with the frozen host observer loaded last. Runtime SDK imports
// are deliberately absent: all operations below use the manager and storage of the compiled host.
import crypto from "node:crypto";
import { appendFileSync } from "node:fs";
import { syncBuiltinESMExports } from "node:module";
import type { PiApi, SessionReducer } from "@legion/pi-shared/pi-types";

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
  const observe = (phase: string, manager: unknown) => {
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
      } else if (input.action === "flush") {
        await manager.flush();
      } else if (input.action !== "status") {
        throw new Error(`unknown resume-proof action ${input.action}`);
      }
      observe(input.action, manager);
    },
  });
}
