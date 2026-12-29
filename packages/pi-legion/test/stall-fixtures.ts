import { expect } from "bun:test";
import type { LegionOwed } from "@legion/contracts/legion-api";
import {
  EnvoyApiError,
  type KeyTakenResult,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport";
import type { OwedInput } from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { EnvoyPublish } from "@legion/pi-shared/phase-reminder";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import type { LegionSessionKind } from "../src/classify";
import {
  createStallNoticeObserver,
  createStallTeller,
  STALL_WATCH_ENTRY,
  type StallCall,
  type StallEvidence,
  type StallEvidenceRecord,
  type StallTeller,
  type StallTellerDeps,
} from "../src/stall-evidence";

export const SECOND = 1_000;
export const MINUTE = 60 * SECOND;
export const START = 1_793_000_000_000;

export function callOf(over: Partial<StallCall> = {}): StallCall {
  return {
    toolCallId: "toolu_stuck",
    toolName: "bash",
    input: { command: "sleep 100000", pty: true },
    startedAt: START,
    deadlineMs: undefined,
    ...over,
  };
}

export function evidenceOf(over: Partial<StallEvidence> = {}): StallEvidence {
  return {
    call: callOf(),
    overdue: {
      rule: { kind: "bound", boundMs: 60 * MINUTE },
      openMs: 65 * MINUTE,
      pastMs: 5 * MINUTE,
    },
    tree: { read: true, processes: [] },
    ...over,
  };
}

export const CLAIM_SECRET = fixtureSecret("claim");

export function claimOf(over: Partial<ClaimCapability> = {}): ClaimCapability {
  return {
    sessionID: "ses_worker",
    claimToken: "claim-token",
    generation: 3,
    tree: "INFRA-1000",
    issue: "INFRA-1274",
    role: "implementer",
    secret: CLAIM_SECRET,
    ...over,
  };
}

type RigAnswer = Pick<PublishResult, "kept" | "keptUntil"> | KeyTakenResult | string | Error;

interface LogLine {
  readonly message: string;
  readonly context?: Record<string, unknown>;
}

export interface TellerRig {
  readonly teller: StallTeller;
  readonly entries: StallEvidenceRecord[];
  readonly published: PublishInput[];
  readonly warnings: LogLine[];
  readonly infos: LogLine[];
  readonly waits: number[];
  readonly endWait: (index: number) => void;
  publishAnswer: RigAnswer;
  nextAnswers: RigAnswer[];
  envoy: boolean;
  transcriptWritable: boolean;
  owed: LegionOwed | string;
  readonly asked: OwedInput[];
  claim: ClaimCapability | undefined;
  buildPublisher: (() => Promise<void>) | undefined;
}

export function tellerRig(
  options: {
    session?: LegionSessionKind;
    claim?: ClaimCapability | undefined;
    project?: string;
    now?: () => number;
    publish?: EnvoyPublish;
    publisher?: StallTellerDeps["publisher"];
    sleep?: ((ms: number) => Promise<void>) | "by-hand";
  } = {}
): TellerRig {
  const ends: (() => void)[] = [];
  const state: Omit<TellerRig, "teller"> = {
    entries: [],
    published: [],
    warnings: [],
    infos: [],
    waits: [],
    endWait: (index) => ends[index]?.(),
    publishAnswer: {},
    nextAnswers: [],
    envoy: true,
    transcriptWritable: true,
    owed: owedNaming("legion-legion-infra-1274-architect"),
    asked: [],
    claim: "claim" in options ? options.claim : claimOf(),
    buildPublisher: undefined,
  };
  const publish: EnvoyPublish = async (input) => {
    state.published.push(input);
    if (options.publish !== undefined) return options.publish(input);
    const answer = state.nextAnswers.shift() ?? state.publishAnswer;
    if (typeof answer === "string") throw new Error(answer);
    if (answer instanceof Error) throw answer;
    return answer;
  };
  const teller = createStallTeller({
    now: options.now ?? (() => START),
    session: () =>
      options.session ?? {
        kind: "phase-worker",
        role: "implementer",
        tree: "INFRA-1000",
        issue: "INFRA-1274",
      },
    claim: () => state.claim,
    project: options.project ?? "legion",
    readOwed: async (input) => {
      state.asked.push(input);
      if (typeof state.owed === "string") throw new Error(state.owed);
      return state.owed;
    },
    publisher:
      options.publisher ??
      (async (beforeSend) => {
        await state.buildPublisher?.();
        if (!state.envoy) return undefined;
        return (input) => {
          beforeSend();
          return publish(input);
        };
      }),
    appendEntry: (customType, data) => {
      expect(customType).toBe(STALL_WATCH_ENTRY);
      if (!state.transcriptWritable) throw new Error("the transcript is not writable");
      state.entries.push(data as StallEvidenceRecord);
    },
    log: {
      debug: () => {},
      info: (message, context) => state.infos.push({ message, ...(context ? { context } : {}) }),
      warn: (message, context) => state.warnings.push({ message, ...(context ? { context } : {}) }),
    },
    owedBoundMs: 200,
    sleep: async (ms) => {
      state.waits.push(ms);
      if (options.sleep === "by-hand") {
        const { promise, resolve } = Promise.withResolvers<void>();
        ends.push(resolve);
        await promise;
        return;
      }
      await options.sleep?.(ms);
    },
  });
  return Object.assign(state, { teller });
}

export function owedNaming(architect: string | undefined): LegionOwed {
  return {
    owes: true,
    work: "the implementing phase of INFRA-1274",
    ...(architect === undefined ? {} : { architect }),
  };
}

export function senderRateLimited(retryAfterSeconds: number): EnvoyApiError {
  return listenerAnswered(429, {
    error:
      "Your sending is rate limited. This message was not sent. This listener lets one session " +
      `send 4 messages a minute and 2 at once. You can send it again after ${retryAfterSeconds} seconds.`,
    reason: "sender_rate_limited",
    retry_after_seconds: retryAfterSeconds,
    messages_per_minute: 4,
    burst: 2,
  });
}

export function listenerAnswered(
  status: number,
  body: { readonly error: string; readonly [field: string]: unknown }
): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://listener.test/v1/messages/publish",
    status,
    responseBody: JSON.stringify(body),
  });
}

export function resendEnded(rig: TellerRig, ending: string): Promise<unknown> {
  return until(`the resend's last line, that ${ending}`, () =>
    rig.warnings.find((line) => line.message.includes(ending))
  );
}

export function observerWith(teller: StallTeller, clock: () => number) {
  return createStallNoticeObserver({
    now: clock,
    limits: { callBoundMs: 60 * MINUTE, callGraceMs: 5 * MINUTE },
    isIdle: () => false,
    tree: () => ({ read: true, processes: [] }),
    teller,
    log: { debug: () => {}, warn: () => {} },
  });
}
