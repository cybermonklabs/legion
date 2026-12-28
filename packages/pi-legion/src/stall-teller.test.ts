import { expect, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  type LegionOwed,
  type LegionState,
  LegionStateResponse,
} from "@legion/contracts/legion-api";
import { bearerCredential, type RequestCredential } from "@legion/envoy-client/bearer";
import { brokerCredential, forgetBrokerClients } from "@legion/envoy-client/broker-credential";
import {
  createEnvoyClient,
  EnvoyApiError,
  type KeyTakenResult,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport";
import type { OwedInput } from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { EnvoyPublish } from "@legion/pi-shared/phase-reminder";
import { DEFAULT_STALL_LIMITS, defaultCallBoundMs } from "@legion/pi-shared/stall-limits";
import {
  createStallWatchdog,
  type StallCall,
  type StallStop,
  type StallWatchdog,
  type StallWatchdogTeller,
} from "@legion/pi-shared/stall-watchdog";
import { turn } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled as settledWithin, until } from "@legion/test-fixtures/wait";
import { brokerStandIns } from "../../envoy-client/src/__tests__/broker-stand-ins";
import { callOf, claimOf, evidenceOf, MINUTE, SECOND, START } from "../test/stall-fixtures";
import type { LegionSessionKind } from "./classify";
import {
  STALL_WATCH_ENTRY,
  type StallEvidenceRecord,
  type StallWatchRecord,
  stallNoticeTopic,
} from "./stall-evidence";
import { createStallPublisher, createStallTeller, type StallTellerDeps } from "./stall-teller";

const brokerFixtures = brokerStandIns("stall-teller-r7-");

const EXIT_CAP_STOP: StallStop = { kind: "exit-cap", exits: 3, reason: "the exit cap was reached" };

interface ResendWait {
  readonly ms: number;
  readonly end: () => void;
}

interface LogLine {
  readonly message: string;
  readonly context?: Record<string, unknown>;
}

interface TellerRig {
  readonly teller: StallWatchdogTeller;
  readonly entries: StallWatchRecord[];
  readonly published: PublishInput[];
  readonly warnings: LogLine[];
  readonly infos: LogLine[];
  publishAnswer: Pick<PublishResult, "kept" | "keptUntil"> | KeyTakenResult;
  readonly failures: Error[];
  readonly waits: ResendWait[];
  envoy: boolean;
  transcriptWritable: boolean;
  owed: LegionOwed | string;
  readonly asked: OwedInput[];
  claim: ClaimCapability | undefined;
  buildPublisher: (() => Promise<void>) | undefined;
}

function tellerRig(
  options: {
    session?: LegionSessionKind;
    claim?: ClaimCapability | undefined;
    project?: string;
    now?: () => number;
    openCalls?: () => readonly StallCall[];
    waits?: "by-hand" | "at-once";
    publisher?: StallTellerDeps["publisher"];
  } = {}
): TellerRig {
  const state: Omit<TellerRig, "teller"> = {
    entries: [],
    published: [],
    warnings: [],
    infos: [],
    publishAnswer: {},
    failures: [],
    waits: [],
    envoy: true,
    transcriptWritable: true,
    owed: owedNaming("legion-legion-acme-1274-architect"),
    asked: [],
    claim: "claim" in options ? options.claim : claimOf(),
    buildPublisher: undefined,
  };
  const publish: EnvoyPublish = async (input) => {
    state.published.push(input);
    const failure = state.failures.shift();
    if (failure !== undefined) throw failure;
    return state.publishAnswer;
  };
  const ownPublisher: StallTellerDeps["publisher"] = async (beforeSend) => {
    await state.buildPublisher?.();
    if (!state.envoy) return undefined;
    return (input) => {
      beforeSend();
      return publish(input);
    };
  };
  const teller = createStallTeller({
    now: options.now ?? (() => START),
    session: () =>
      options.session ?? {
        kind: "phase-worker",
        role: "implementer",
        tree: "ACME-1000",
        issue: "ACME-1274",
      },
    claim: () => state.claim,
    project: options.project ?? "legion",
    readOwed: async (input) => {
      state.asked.push(input);
      if (typeof state.owed === "string") throw new Error(state.owed);
      return state.owed;
    },
    publisher: options.publisher ?? ownPublisher,
    reportStopped: async () => {
      throw new Error("no case here reports a stopped ladder on the daemon's route");
    },
    appendEntry: (customType, data) => {
      expect(customType).toBe(STALL_WATCH_ENTRY);
      if (!state.transcriptWritable) throw new Error("the transcript is not writable");
      state.entries.push(data as StallWatchRecord);
    },
    log: {
      debug: () => {},
      info: (message, context) => state.infos.push({ message, ...(context ? { context } : {}) }),
      warn: (message, context) => state.warnings.push({ message, ...(context ? { context } : {}) }),
    },
    owedBoundMs: 200,
    openCalls: options.openCalls ?? (() => [callOf()]),
    sleep: (ms) => {
      if (options.waits === "at-once") {
        state.waits.push({ ms, end: () => {} });
        return Promise.resolve();
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      state.waits.push({ ms, end: resolve });
      return promise;
    },
  });
  return Object.assign(state, { teller });
}

function owedNaming(architect: string | undefined): LegionOwed {
  return {
    owes: true,
    work: "the implementing phase of ACME-1274",
    ...(architect === undefined ? {} : { architect }),
  };
}

function stateGolden(): LegionState {
  const file = path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/state.json");
  return LegionStateResponse.parse(JSON.parse(readFileSync(file, "utf8")));
}

function listenerAnswered(
  status: number,
  body: { readonly error: string; readonly reason?: string; readonly [field: string]: unknown }
): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://127.0.0.1:4000/v1/messages/publish",
    status,
    responseBody: JSON.stringify(body),
  });
}

const UNREACHABLE = "Unable to connect. Is the computer able to access the url?";
const BROKER_DOWN = "the secrets broker cannot be reached; try again in a minute";

function settled(): Promise<void> {
  return turn();
}

test("a phase worker's session tells the issue's own live architect, with the evidence", async () => {
  const rig = tellerRig();
  const told = await rig.teller.tellOverdue(evidenceOf());

  expect(told).toEqual({ evidenceWritten: true, ownerTold: true });
  const written = rig.entries[0] as StallEvidenceRecord;
  expect(written.kind).toBe("evidence");
  expect(written.tool).toBe("bash");
  expect(written.arguments).toBe('command="sleep 100000" pty=true');
  expect(rig.published).toHaveLength(1);
  const notice = rig.published[0] as PublishInput;
  expect(notice.topic).toBe("notifications.role.legion-legion-acme-1274-architect");
  expect(notice.message).toContain("The implementer of ACME-1274 has a `bash` call");
  expect(notice.message).toContain('command="sleep 100000" pty=true');
  expect(JSON.parse(notice.payload as string)).toEqual(written);
  expect(notice.idempotencyKey).toBe("legion-stall:toolu_stuck");
  expect(notice).not.toHaveProperty("keep");
  expect("sourceSessionID" in notice && notice.sourceSessionID).toBe("ses_worker");
  expect(rig.asked).toEqual([
    { claimToken: "claim-token", sessionId: "ses_worker", secret: claimOf().secret },
  ]);
});

test("a notice whose claim ended while the publisher was built is not sent under the ended claim", async () => {
  const rig = tellerRig();
  const building = Promise.withResolvers<void>();
  const built = Promise.withResolvers<void>();
  rig.buildPublisher = () => {
    building.resolve();
    return built.promise;
  };
  const telling = rig.teller.tellOverdue(evidenceOf());
  await settledWithin("the publisher's build to start", building.promise);
  rig.claim = undefined;
  built.resolve();

  expect(await telling).toEqual({ evidenceWritten: true, ownerTold: false });
  expect(rig.published).toEqual([]);
  expect(rig.warnings.map((warning) => warning.message)).toContain(
    "legion: this session's claim ended before its owner was told"
  );
});

test("a notice whose claim changed while the publisher was built is not sent under the old claim", async () => {
  const rig = tellerRig();
  const building = Promise.withResolvers<void>();
  const built = Promise.withResolvers<void>();
  rig.buildPublisher = () => {
    building.resolve();
    return built.promise;
  };
  const telling = rig.teller.tellOverdue(evidenceOf());
  await settledWithin("the publisher's build to start", building.promise);
  rig.claim = claimOf({ issue: "ACME-1275" });
  built.resolve();

  expect(await telling).toEqual({ evidenceWritten: true, ownerTold: false });
  expect(rig.published).toEqual([]);
  expect(rig.warnings.map((warning) => warning.message)).toContain(
    "legion: this session's claim changed before its owner was told"
  );
});

test("a notice whose claim ends or changes before a re-send is not re-sent under the old claim", async () => {
  for (const { claim, warning } of [
    { claim: undefined, warning: "legion: this session's claim ended before its owner was told" },
    {
      claim: claimOf({ issue: "ACME-1275" }),
      warning: "legion: this session's claim changed before its owner was told",
    },
  ]) {
    const rig = tellerRig();
    rig.failures.push(listenerAnswered(503, { error: BROKER_DOWN }));
    expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await settled();
    expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000]);
    rig.claim = claim;
    rig.waits[0]?.end();
    await settled();

    expect(rig.published).toHaveLength(1);
    expect(rig.waits).toHaveLength(1);
    expect(rig.warnings).toContainEqual({
      message: warning,
      context: expect.objectContaining({ key: "legion-stall:toolu_stuck", attempts: 1 }),
    });
  }
});

test("a phase worker falls back to the tree's architect, as the reminder does", async () => {
  const golden = stateGolden();
  const child = golden.issues["LEGION-220"];
  const architect = child?.architect;
  if (child === undefined || architect === undefined) {
    throw new Error("the state golden holds no LEGION-220 with an architect claim of its own");
  }
  expect(child.tree).toBe("LEGION-208");
  expect(architect.state).toBe("failed to start");
  const toldWith = async (owner: string) => {
    const rig = tellerRig({
      session: {
        kind: "phase-worker",
        role: "implementer",
        tree: "LEGION-208",
        issue: "LEGION-220",
      },
      claim: claimOf({ tree: "LEGION-208", issue: "LEGION-220" }),
    });
    rig.owed = { owes: true, work: "the implementing phase of LEGION-220", architect: owner };
    await rig.teller.tellOverdue(evidenceOf());
    return rig.published[0]?.topic;
  };
  expect(await toldWith("legion-legion-legion-208-architect")).toBe(
    "notifications.role.legion-legion-legion-208-architect"
  );
  expect(await toldWith("legion-legion-legion-220-architect")).toBe(
    "notifications.role.legion-legion-legion-220-architect"
  );
  const unnamed = tellerRig();
  unnamed.owed = owedNaming(undefined);
  await unnamed.teller.tellOverdue(evidenceOf());
  expect(unnamed.published[0]?.topic).toBe("notifications.role.legion-legion-acme-1000-architect");
  const silent = tellerRig();
  silent.owed = "the daemon is unreachable";
  await silent.teller.tellOverdue(evidenceOf());
  expect(silent.published[0]?.topic).toBe("notifications.role.legion-legion-acme-1000-architect");
});

test("a phase worker on its tree's root issue tells that tree's architect too", async () => {
  const rig = tellerRig({
    session: { kind: "phase-worker", role: "tester", tree: "ACME-1000", issue: "ACME-1000" },
    claim: claimOf({ issue: "ACME-1000", role: "tester" }),
  });
  rig.owed = owedNaming("legion-legion-acme-1000-architect");
  await rig.teller.tellOverdue(evidenceOf());
  expect(rig.published[0]?.topic).toBe("notifications.role.legion-legion-acme-1000-architect");
});

function rootArchitectRig(): TellerRig {
  return tellerRig({
    session: { kind: "root-architect", tree: "ACME-1000" },
    claim: claimOf({ issue: "ACME-1000", role: "architect", sessionID: "ses_root" }),
  });
}

test("a root architect's overdue call publishes nothing, and its evidence is written", async () => {
  const rig = rootArchitectRig();
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  expect(rig.published).toEqual([]);
  expect((rig.entries[0] as StallEvidenceRecord).kind).toBe("evidence");
});

test("the owner notice is kept", async () => {
  const architect = tellerRig();
  architect.publishAnswer = { kept: true, keptUntil: START + 60 * MINUTE };
  expect(await architect.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  const topic = "notifications.role.legion-legion-acme-1274-architect";
  expect(architect.published).toHaveLength(1);
  expect(architect.published[0]?.topic).toBe(topic);
  expect(architect.published[0]).not.toHaveProperty("keep");
  expect(architect.warnings).toContainEqual({
    message: "legion: the listener kept the stall notice; no owner has taken it",
    context: expect.objectContaining({ topic }),
  });
});

test("the controller's own session publishes nothing and writes its evidence instead", async () => {
  const rig = tellerRig({ session: { kind: "controller" }, claim: undefined });
  const told = await rig.teller.tellOverdue(evidenceOf());

  expect(rig.published).toEqual([]);
  expect(told).toEqual({ evidenceWritten: true, ownerTold: false });
  expect((rig.entries[0] as StallEvidenceRecord).session).toBe("controller");
  expect(rig.warnings.map((line) => line.message)).toContain(
    "legion: a tool call of this session has not returned"
  );
  expect(rig.warnings.map((line) => line.message)).toContain(
    "legion: nobody was told about this session's stuck tool call"
  );
});

test("a session never publishes to the role its own session holds", async () => {
  const rig = tellerRig({
    session: { kind: "phase-worker", role: "architect", tree: "ACME-1000", issue: "ACME-1300" },
    claim: claimOf({ issue: "ACME-1300", role: "architect", sessionID: "ses_sub" }),
  });
  rig.owed = owedNaming("legion-legion-acme-1300-architect");
  await rig.teller.tellOverdue(evidenceOf());
  expect(rig.published[0]?.topic).toBe("notifications.role.legion-legion-acme-1000-architect");

  expect(
    stallNoticeTopic({
      session: { kind: "phase-worker", role: "architect", tree: "ACME-1000", issue: "ACME-1000" },
      claim: claimOf({ issue: "ACME-1000", role: "architect" }),
      project: "legion",
      owner: "legion-legion-acme-1000-architect",
      notice: "overdue",
    })
  ).toEqual({
    kind: "none",
    why: "this session holds the only architect role its notice could reach",
  });

  expect(
    stallNoticeTopic({
      session: { kind: "controller" },
      claim: undefined,
      project: "legion",
      owner: undefined,
      notice: "overdue",
    })
  ).toEqual({
    kind: "none",
    why: "the controller's own session is the owner, so its evidence is its transcript and its log",
  });
});

test("a stall notice whose key another sender's message holds tells no owner", async () => {
  const taken = tellerRig();
  taken.publishAnswer = {
    keyTaken: { eventId: "event-other", topic: "notifications.role.x", issuedAt: 1 },
    delivered: false,
  };
  expect(await taken.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  expect(taken.warnings.map((line) => line.message)).toContain(
    "legion: the owner was not told about this session's stuck tool call"
  );

  const told = tellerRig();
  told.publishAnswer = {};
  expect(await told.teller.tellOverdue(evidenceOf())).toMatchObject({ ownerTold: true });
});

test("a refused publish and a session with Envoy off leave a line in the log", async () => {
  const refused = tellerRig();
  refused.failures.push(
    listenerAnswered(404, { error: "no session holds the role", reason: "unclaimed" })
  );
  expect(await refused.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  expect(refused.warnings.map((line) => line.message)).toContain(
    "legion: the owner was not told about this session's stuck tool call"
  );

  const off = tellerRig();
  off.envoy = false;
  expect(await off.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  expect(off.published).toEqual([]);
  expect(off.warnings.map((line) => line.message)).toContain(
    "legion: Envoy is off for this session, so its owner was not told"
  );

  const unwritable = tellerRig();
  unwritable.transcriptWritable = false;
  expect(await unwritable.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: false,
    ownerTold: true,
  });

  const unbuildable = tellerRig({ claim: claimOf({ issue: "not-an-issue-key" }) });
  expect(await unbuildable.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  expect(unbuildable.published).toEqual([]);
});

test("each step and each stop is recorded, and a stop is told once", async () => {
  const rig = tellerRig();
  await rig.teller.recordStep({
    call: callOf(),
    step: "end-processes",
    openMs: 65 * MINUTE,
    outcome: "ended 1 process of the call",
  });
  expect(rig.entries[0]).toEqual({
    kind: "step",
    at: new Date(START).toISOString(),
    toolCallId: "toolu_stuck",
    tool: "bash",
    step: "end-processes",
    openMs: 65 * MINUTE,
    outcome: "ended 1 process of the call",
  });

  await rig.teller.tellStopped(callOf(), EXIT_CAP_STOP);
  await rig.teller.tellStopped(callOf(), EXIT_CAP_STOP);
  expect(rig.entries.filter((entry) => entry.kind === "stopped")).toHaveLength(2);
  expect(rig.published).toHaveLength(1);
  expect(rig.published[0]?.message).toContain("cannot recover from on its own");
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall-stopped:toolu_stuck");
});

test("a publish no rule decides is sent again under its one key until the listener stores it", async () => {
  const rig = tellerRig();
  rig.failures.push(
    listenerAnswered(504, {
      error: "no forward the stream stored for the holder",
      reason: "delivery_failed",
    }),
    new DOMException("The operation timed out.", "TimeoutError")
  );
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  expect(rig.published).toHaveLength(1);
  await settled();
  expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000]);

  rig.waits[0]?.end();
  await settled();
  expect(rig.published).toHaveLength(2);
  expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000, 2_000]);

  rig.waits[1]?.end();
  await settled();
  expect(rig.published).toHaveLength(3);
  expect(rig.waits).toHaveLength(2);
  expect(rig.published[1]).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[2]).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall:toolu_stuck");
  const failed = rig.warnings.filter(
    (line) => line.message === "legion: the stall notice was not stored, so it is sent again"
  );
  expect(failed.map((line) => line.context?.attempt)).toEqual([1, 2]);
  expect(failed[0]?.context?.error).toContain("no forward the stream stored for the holder");
  expect(failed[1]?.context?.error).toContain("timed out");
  expect(rig.infos).toEqual([
    {
      message: "legion: the owner was told late about this session's stuck tool call",
      context: expect.objectContaining({
        attempt: 3,
        toolCallId: "toolu_stuck",
        topic: "notifications.role.legion-legion-acme-1274-architect",
      }),
    },
  ]);
});

test("a 4xx refusal is final, and only a failure no rule decides is sent again", async () => {
  for (const body of [
    { status: 400, error: "payload must be a JSON string" },
    { status: 403, error: "this session's capability does not reach that topic" },
    { status: 404, error: "no session holds the role", reason: "unclaimed" },
    {
      status: 404,
      error: "role legion-legion-acme-1274-architect holder ses_former lapsed; claim retained",
      reason: "holder_lapsed",
      holder: "ses_former",
      holder_state: "gone",
    },
    {
      status: 404,
      error: "role legion-legion-acme-1274-architect holder ses_former lapsed; claim retained",
      reason: "holder_lapsed",
      holder: "ses_former",
      holder_state: "unresponsive",
    },
    { status: 413, error: "the message is larger than the listener takes" },
    {
      status: 409,
      error:
        "envoy: the message bus stream refused the message, and refuses it however often it is " +
        "sent: nats: API error: code=400 err_code=10054 description=message size exceeds maximum allowed",
    },
  ]) {
    const rig = tellerRig();
    rig.failures.push(listenerAnswered(body.status, body));
    expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await settled();
    expect(rig.published).toHaveLength(1);
    expect(rig.waits).toEqual([]);
    expect(rig.warnings).toContainEqual({
      message: "legion: the owner was not told about this session's stuck tool call",
      context: expect.objectContaining({ attempt: 1, error: expect.stringContaining(body.error) }),
    });
  }

  for (const failure of [
    listenerAnswered(500, { error: "internal error" }),
    listenerAnswered(503, { error: BROKER_DOWN }),
    listenerAnswered(504, { error: "no forward the stream stored", reason: "delivery_failed" }),
    listenerAnswered(408, { error: "request timeout" }),
    listenerAnswered(429, { error: "too many access tokens checked from this address" }),
    new DOMException("The operation timed out.", "TimeoutError"),
    new Error(UNREACHABLE),
    new Error('listener returned 404 Not Found: {"reason":"unclaimed"}'),
  ]) {
    const rig = tellerRig();
    rig.failures.push(failure);
    await rig.teller.tellOverdue(evidenceOf());
    await settled();
    expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000]);
    rig.waits[0]?.end();
    await settled();
    expect(rig.published).toHaveLength(2);
    expect(rig.waits).toHaveLength(1);
  }
});

test("a second telling of a call whose notice is being sent again starts no second run", async () => {
  const rig = tellerRig();
  rig.failures.push(
    ...Array.from({ length: 8 }, () => listenerAnswered(503, { error: BROKER_DOWN }))
  );
  await rig.teller.tellOverdue(evidenceOf());
  await settled();
  expect(rig.waits).toHaveLength(1);

  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await settled();
  expect(rig.published).toHaveLength(1);
  expect(rig.waits).toHaveLength(1);
  expect(rig.entries.filter((entry) => entry.kind === "evidence")).toHaveLength(1);

  for (let wait = 0; wait < 8; wait += 1) {
    rig.waits[wait]?.end();
    await settled();
  }
  expect(rig.waits.map((wait) => wait.ms)).toEqual([
    1_000, 2_000, 4_000, 8_000, 16_000, 32_000, 60_000, 60_000,
  ]);
  expect(rig.published).toHaveLength(9);
  expect(rig.published.map((notice) => notice.idempotencyKey)).toEqual(
    Array.from({ length: 9 }, () => "legion-stall:toolu_stuck")
  );
  expect(rig.infos).toHaveLength(1);

  await rig.teller.tellOverdue(evidenceOf());
  await settled();
  expect(rig.published).toHaveLength(9);
  expect(rig.waits).toHaveLength(8);
});

test("a stop's notice is sent again the same way, and a stop already told starts no second run", async () => {
  const rig = tellerRig();
  rig.failures.push(new Error(UNREACHABLE), new Error(UNREACHABLE));
  await rig.teller.tellStopped(callOf(), EXIT_CAP_STOP);
  await settled();
  expect(rig.published).toHaveLength(1);
  expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000]);

  await rig.teller.tellStopped(callOf(), EXIT_CAP_STOP);
  await settled();
  expect(rig.entries.filter((entry) => entry.kind === "stopped")).toHaveLength(2);
  expect(rig.published).toHaveLength(1);
  expect(rig.waits).toHaveLength(1);

  rig.waits[0]?.end();
  await settled();
  expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000, 2_000]);
  rig.waits[1]?.end();
  await settled();
  expect(rig.published).toHaveLength(3);
  expect(rig.waits).toHaveLength(2);
  expect(rig.published[2]).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall-stopped:toolu_stuck");
  expect(rig.infos).toEqual([
    {
      message: "legion: the owner was told late about this session's stuck tool call",
      context: expect.objectContaining({ attempt: 3, reason: "the exit cap was reached" }),
    },
  ]);
});

test("an overdue notice the ladder's stop notice supersedes is sent no more", async () => {
  const rig = tellerRig();
  rig.failures.push(listenerAnswered(503, { error: BROKER_DOWN }));
  await rig.teller.tellOverdue(evidenceOf());
  await settled();
  expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000]);

  await rig.teller.tellStopped(callOf(), EXIT_CAP_STOP);
  expect(rig.published.map((notice) => notice.idempotencyKey)).toEqual([
    "legion-stall:toolu_stuck",
    "legion-stall-stopped:toolu_stuck",
  ]);

  rig.waits[0]?.end();
  await settled();
  expect(rig.published).toHaveLength(2);
  expect(rig.waits).toHaveLength(1);
  expect(rig.infos).toEqual([
    {
      message:
        "legion: the stall notice is not sent again, because the ladder's stop notice supersedes it",
      context: expect.objectContaining({ key: "legion-stall:toolu_stuck", attempts: 1 }),
    },
  ]);
});

test("a stop's notice whose call has ended is still sent again until it is stored or the cap ends it", async () => {
  let open: StallCall[] = [callOf()];
  const stored = tellerRig({ openCalls: () => open });
  stored.failures.push(new Error(UNREACHABLE), new Error(UNREACHABLE));
  await stored.teller.tellStopped(callOf(), EXIT_CAP_STOP);
  await settled();
  stored.waits[0]?.end();
  await settled();
  expect(stored.published).toHaveLength(2);
  expect(stored.waits).toHaveLength(2);

  open = [];
  stored.waits[1]?.end();
  await settled();
  expect(stored.published).toHaveLength(3);
  expect(stored.waits).toHaveLength(2);
  expect(stored.infos).toEqual([
    {
      message: "legion: the owner was told late about this session's stuck tool call",
      context: expect.objectContaining({ attempt: 3, reason: "the exit cap was reached" }),
    },
  ]);

  let clock = START;
  const capped = tellerRig({ now: () => clock, openCalls: () => [] });
  capped.failures.push(
    ...Array.from({ length: 20 }, () => listenerAnswered(503, { error: BROKER_DOWN }))
  );
  await capped.teller.tellStopped(callOf(), EXIT_CAP_STOP);
  await settled();
  for (let wait = 0; wait < 20; wait += 1) {
    const next = capped.waits[wait];
    if (next === undefined) break;
    clock += next.ms;
    next.end();
    await settled();
  }
  expect(capped.published).toHaveLength(9);
  expect(capped.infos).toEqual([]);
  expect(capped.warnings).toContainEqual({
    message: "legion: the stall notice is not sent again, because its re-sends reached their cap",
    context: expect.objectContaining({ key: "legion-stall-stopped:toolu_stuck", attempts: 9 }),
  });
});

test("a notice the listener keeps failing is sent again for four minutes at most, then given up with one warning", async () => {
  const capMessage =
    "legion: the stall notice is not sent again, because its re-sends reached their cap";
  for (const notice of [
    {
      key: "legion-stall:toolu_stuck",
      tell: (teller: StallWatchdogTeller) => teller.tellOverdue(evidenceOf()),
    },
    {
      key: "legion-stall-stopped:toolu_stuck",
      tell: (teller: StallWatchdogTeller) => teller.tellStopped(callOf(), EXIT_CAP_STOP),
    },
  ]) {
    let clock = START;
    const rig = tellerRig({ now: () => clock });
    rig.failures.push(
      ...Array.from({ length: 20 }, () => listenerAnswered(503, { error: BROKER_DOWN }))
    );
    await notice.tell(rig.teller);
    await settled();
    for (let wait = 0; wait < 20; wait += 1) {
      const next = rig.waits[wait];
      if (next === undefined) break;
      clock += next.ms;
      next.end();
      await settled();
    }
    expect(rig.waits.map((wait) => wait.ms)).toEqual([
      1_000, 2_000, 4_000, 8_000, 16_000, 32_000, 60_000, 60_000,
    ]);
    expect(rig.published).toHaveLength(9);
    expect(rig.warnings.filter((line) => line.message === capMessage)).toEqual([
      {
        message: capMessage,
        context: expect.objectContaining({
          key: notice.key,
          attempts: 9,
          sentForMs: 183_000,
          capMs: 2 * DEFAULT_STALL_LIMITS.stepMs,
          error: expect.stringContaining(BROKER_DOWN),
        }),
      },
    ]);
    expect(
      rig.warnings
        .filter(
          (line) => line.message === "legion: the stall notice was not stored, so it is sent again"
        )
        .map((line) => line.context?.attempt)
    ).toEqual([1, 2, 3, 4, 5, 6, 7, 8]);
    expect(rig.infos).toEqual([]);

    await settled();
    expect(rig.published).toHaveLength(9);
    expect(rig.waits).toHaveLength(8);
  }
});

test("a re-send whose wait ends past four minutes is not made, whatever the wait was set for", async () => {
  const capMessage =
    "legion: the stall notice is not sent again, because its re-sends reached their cap";
  for (const notice of [
    { tell: (teller: StallWatchdogTeller) => teller.tellOverdue(evidenceOf()) },
    {
      tell: (teller: StallWatchdogTeller) => teller.tellStopped(callOf(), EXIT_CAP_STOP),
    },
  ]) {
    for (const late of [false, true]) {
      let clock = START;
      const rig = tellerRig({ now: () => clock });
      rig.failures.push(listenerAnswered(503, { error: BROKER_DOWN }));
      await notice.tell(rig.teller);
      await settled();
      expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000]);

      clock += late ? 2 * DEFAULT_STALL_LIMITS.stepMs + 1 : 1_000;
      rig.waits[0]?.end();
      await settled();
      expect(rig.published).toHaveLength(late ? 1 : 2);
      expect(rig.warnings.filter((line) => line.message === capMessage)).toHaveLength(late ? 1 : 0);
    }

    const seconds = [2, 3, 5, 7, 11];
    let now = START;
    const limited = tellerRig({ now: () => now });
    limited.failures.push(...seconds.map(senderRateLimited));
    await notice.tell(limited.teller);
    await settled();
    for (let wait = 0; wait < 4; wait += 1) {
      const next = limited.waits[wait];
      if (next === undefined) break;
      now += next.ms;
      next.end();
      await settled();
    }
    now += 2 * DEFAULT_STALL_LIMITS.stepMs + 1;
    limited.waits[4]?.end();
    await settled();
    expect(limited.warnings.filter((line) => line.message === capMessage)).toEqual([
      { message: capMessage, context: expect.objectContaining({ attempts: 5 }) },
    ]);
    expect(limited.published).toHaveLength(5);
    expect(limited.waits.map((wait) => wait.ms / SECOND)).toEqual(seconds);
    const longWaitRig = tellerRig({ now: () => START });
    longWaitRig.failures.push(
      new EnvoyApiError(
        {
          method: "POST",
          url: "http://listener.test/v1/messages/publish",
          status: 429,
          responseBody: JSON.stringify({
            error: "too many access tokens checked from this address",
          }),
        },
        { retryAfterHeader: "250" }
      )
    );
    await notice.tell(longWaitRig.teller);
    await settled();
    expect(longWaitRig.published).toHaveLength(1);
    expect(longWaitRig.waits).toEqual([]);
    expect(longWaitRig.warnings.filter((line) => line.message === capMessage)).toHaveLength(1);
    await settled();
    expect(limited.published).toHaveLength(5);
    expect(limited.waits).toHaveLength(5);
  }
});

test("a re-send that tells the owner after a failure no rule decides corrects the teller's record", async () => {
  const rig = tellerRig();
  rig.failures.push(listenerAnswered(503, { error: BROKER_DOWN }));
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await settled();
  expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000]);

  rig.waits[0]?.end();
  await settled();
  expect(rig.published).toHaveLength(2);
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: true,
  });
  expect(rig.published).toHaveLength(2);
  expect(rig.infos).toEqual([
    {
      message: "legion: the owner was told late about this session's stuck tool call",
      context: expect.objectContaining({ attempt: 2, toolCallId: "toolu_stuck" }),
    },
  ]);
});

function senderRateLimited(retryAfterSeconds: number): EnvoyApiError {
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

function resendEnded(rig: TellerRig, ending: string): Promise<unknown> {
  return until(`the re-sends' last line, that ${ending}`, () =>
    rig.warnings.find((line) => line.message.includes(ending))
  );
}

test("a stall notice rate limited by the listener is sent again under its key after the wait", async () => {
  const rig = tellerRig({ waits: "at-once" });
  rig.failures.push(senderRateLimited(2));
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await resendEnded(rig, "its owner was told");

  expect(rig.waits.map((wait) => wait.ms)).toEqual([2 * SECOND]);
  expect(rig.published).toHaveLength(2);
  expect(rig.published[1]?.idempotencyKey).toBe("legion-stall:toolu_stuck");
  expect(rig.published[1]).toEqual(rig.published[0] as PublishInput);
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: true,
  });
  expect(rig.published).toHaveLength(2);
  expect(rig.warnings).toContainEqual({
    message: expect.stringContaining("the wait the listener named"),
    context: expect.objectContaining({ retryAfterSeconds: 2, sends: 1 }),
  });
  expect(rig.warnings).toContainEqual({
    message: expect.stringContaining("its owner was told"),
    context: expect.objectContaining({ sends: 2 }),
  });
});

test("a stall notice whose first try may be stored and whose retry is rate limited is sent again under its key", async () => {
  const firstTries: Record<string, () => Response> = {
    "a 503 maybe_stored": () =>
      Response.json({ error: "envoy: may be stored", code: "maybe_stored" }, { status: 503 }),
    "no answer": () => {
      throw new DOMException("The operation timed out.", "TimeoutError");
    },
  };
  for (const [name, firstTry] of Object.entries(firstTries)) {
    const keys: string[] = [];
    const { responseBody, status } = senderRateLimited(2).details;
    const rig = tellerRig({
      waits: "at-once",
      publisher: async (beforeSend) =>
        createEnvoyClient({
          baseUrl: "http://listener.test",
          retryDelayMs: 0,
          fetch: async (_input, init) => {
            beforeSend();
            const request = JSON.parse(String(init?.body)) as {
              readonly topic: string;
              readonly idempotency_key: string;
            };
            keys.push(request.idempotency_key);
            if (keys.length === 1) return firstTry();
            if (keys.length === 2) return new Response(responseBody, { status });
            return Response.json(storedAnswer(request.topic));
          },
        }).publish,
    });
    expect(await rig.teller.tellOverdue(evidenceOf()), name).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await resendEnded(rig, "its owner was told");
    expect(
      rig.waits.map((wait) => wait.ms),
      name
    ).toEqual([2 * SECOND]);
    expect(keys, name).toEqual(Array(3).fill("legion-stall:toolu_stuck"));
  }
});

test("a stall notice rate limited 4 times is sent again under its key and stored on the fifth send", async () => {
  const rig = tellerRig({ waits: "at-once" });
  const seconds = [2, 3, 5, 7];
  rig.failures.push(...seconds.map(senderRateLimited));
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await settled();

  expect(rig.published).toHaveLength(5);
  for (const input of rig.published) expect(input).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall:toolu_stuck");
  expect(rig.waits.map((wait) => wait.ms / SECOND)).toEqual(seconds);
  expect(
    rig.warnings
      .filter((line) => line.message.includes("the wait the listener named"))
      .map((line) => [line.context?.sends, line.context?.retryAfterSeconds])
  ).toEqual([
    [1, 2],
    [2, 3],
    [3, 5],
    [4, 7],
  ]);
  expect(rig.warnings.at(-1)).toEqual({
    message: expect.stringContaining("its owner was told"),
    context: expect.objectContaining({ sends: 5 }),
  });
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: true,
  });
  await settled();
  expect(rig.published).toHaveLength(5);
  expect(rig.waits).toHaveLength(4);
});

test("a notice refused for the send rate with a 503 among the refusals keeps its one key and named waits, and is stored after them", async () => {
  const rig = tellerRig({ waits: "at-once" });
  const seconds = [2, 3, 5, 7];
  rig.failures.push(
    listenerAnswered(503, { error: BROKER_DOWN }),
    ...seconds.map(senderRateLimited)
  );
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await settled();

  expect(rig.published).toHaveLength(6);
  for (const input of rig.published) expect(input).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall:toolu_stuck");
  expect(rig.waits.map((wait) => wait.ms / SECOND)).toEqual([1, ...seconds]);
  expect(
    rig.warnings
      .filter((line) => line.message.includes("the wait the listener named"))
      .map((line) => line.context?.sends)
  ).toEqual([2, 3, 4, 5]);
  expect(rig.warnings.at(-1)).toEqual({
    message: expect.stringContaining("its owner was told"),
    context: expect.objectContaining({ sends: 6 }),
  });
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: true,
  });
});

test("a notice with any HTTP 429 is sent again after its named wait and then stored", async () => {
  const httpDate = new Date(START + 12 * SECOND).toUTCString();
  for (const scenario of [
    {
      name: "token-check 429 with delay-seconds header",
      response: () =>
        Response.json(
          { error: "too many access tokens checked from this address" },
          { status: 429, headers: { "Retry-After": "5" } }
        ),
      wantWaitMs: 5 * SECOND,
    },
    {
      name: "other 429 with missing header uses backoff",
      response: () =>
        Response.json({ error: "too many requests", reason: "rate_limited" }, { status: 429 }),
      wantWaitMs: 1 * SECOND,
    },
    {
      name: "other 429 with HTTP-date header",
      response: () =>
        Response.json(
          { error: "too many requests" },
          { status: 429, headers: { "Retry-After": httpDate } }
        ),
      wantWaitMs: 12 * SECOND,
    },
    {
      name: "body-only sender_rate_limited stays compatible",
      response: () =>
        Response.json(
          { error: "rate limited", reason: "sender_rate_limited", retry_after_seconds: 3 },
          { status: 429 }
        ),
      wantWaitMs: 3 * SECOND,
    },
    {
      name: "sender_rate_limited honors longer HTTP Retry-After header",
      response: () =>
        Response.json(
          { error: "rate limited", reason: "sender_rate_limited", retry_after_seconds: 2 },
          { status: 429, headers: { "Retry-After": "10" } }
        ),
      wantWaitMs: 10 * SECOND,
    },
    {
      name: "cut 429 body with usable Retry-After header",
      response: () => unreadableResponse(429, { "Retry-After": "7" }),
      wantWaitMs: 7 * SECOND,
    },
  ]) {
    let clock = START;
    const requests: { readonly topic: string; readonly idempotency_key: string }[] = [];
    const rig = tellerRig({
      now: () => clock,
      publisher: async (beforeSend) =>
        createEnvoyClient({
          baseUrl: "http://listener.test",
          retry: false,
          fetch: async (_input, init) => {
            beforeSend();
            const req = JSON.parse(String(init?.body)) as (typeof requests)[number];
            requests.push(req);
            if (requests.length === 1) return scenario.response();
            return Response.json(storedAnswer(req.topic));
          },
        }).publish,
    });
    expect(await rig.teller.tellOverdue(evidenceOf()), scenario.name).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await settled();
    expect(requests, scenario.name).toHaveLength(1);
    expect(
      rig.waits.map((w) => w.ms),
      scenario.name
    ).toEqual([scenario.wantWaitMs]);

    clock += scenario.wantWaitMs;
    rig.waits[0]?.end();
    await settled();
    expect(requests, scenario.name).toHaveLength(2);
    expect(requests[1], scenario.name).toEqual(requests[0]);
    expect(await rig.teller.tellOverdue(evidenceOf()), scenario.name).toEqual({
      evidenceWritten: true,
      ownerTold: true,
    });
  }

  {
    const requests: unknown[] = [];
    const rig = tellerRig({
      now: () => START,
      publisher: async (beforeSend) =>
        createEnvoyClient({
          baseUrl: "http://listener.test",
          retry: false,
          fetch: async (_input, init) => {
            beforeSend();
            requests.push(JSON.parse(String(init?.body)));
            return Response.json(
              { error: "too many access tokens checked from this address" },
              { status: 429, headers: { "Retry-After": "250" } }
            );
          },
        }).publish,
    });
    await rig.teller.tellOverdue(evidenceOf());
    await settled();
    expect(requests).toHaveLength(1);
    expect(rig.waits).toEqual([]);
    expect(rig.warnings.map((w) => w.message)).toContain(
      "legion: the stall notice is not sent again, because its re-sends reached their cap"
    );
  }

  {
    let open: readonly StallCall[] = [callOf()];
    let clock = START;
    const requests: unknown[] = [];
    const rig = tellerRig({
      now: () => clock,
      openCalls: () => open,
      publisher: async (beforeSend) =>
        createEnvoyClient({
          baseUrl: "http://listener.test",
          retry: false,
          fetch: async (_input, init) => {
            beforeSend();
            requests.push(JSON.parse(String(init?.body)));
            return Response.json(
              { error: "too many access tokens checked from this address" },
              { status: 429, headers: { "Retry-After": "5" } }
            );
          },
        }).publish,
    });
    await rig.teller.tellOverdue(evidenceOf());
    await settled();
    expect(rig.waits.map((w) => w.ms)).toEqual([5 * SECOND]);
    open = [];
    clock += 5 * SECOND;
    rig.waits[0]?.end();
    await settled();
    expect(requests).toHaveLength(1);
    expect(rig.infos.map((i) => i.message)).toContain(
      "legion: the stall notice is not sent again, because its tool call has ended"
    );
  }
});

function storedAnswer(topic: string): Record<string, unknown> {
  return {
    event_id: "event-stored",
    source: "agent",
    source_event_id: "agent.ses_worker.event-stored",
    source_session: "ses_worker",
    topic,
    dedupe_key: "agent.ses_worker.event-stored",
    issued_at: 1,
    payload_summary: "a tool call of this session has not returned",
    trace_id: "trace-stored",
    holder: "ses_architect",
  };
}

test("an unread refusal body does not finish a stall notice", async () => {
  for (const status of [404, 429, 409]) {
    for (const unread of [true, false]) {
      const requests: { readonly topic: string; readonly idempotency_key: string }[] = [];
      const rig = tellerRig({
        publisher: async (beforeSend) =>
          createEnvoyClient({
            baseUrl: "http://listener.test",
            retry: false,
            fetch: async (_input, init) => {
              beforeSend();
              const request = JSON.parse(String(init?.body)) as (typeof requests)[number];
              requests.push(request);
              if (requests.length > 1) return Response.json(storedAnswer(request.topic));
              if (!unread) {
                return Response.json(
                  {
                    error: "the notice was refused",
                    ...(status === 409 ? { code: "stream_refused" } : {}),
                  },
                  { status }
                );
              }
              return unreadableResponse(status);
            },
          }).publish,
      });
      expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
        evidenceWritten: true,
        ownerTold: false,
      });
      expect(requests).toHaveLength(1);
      const shouldRetry = unread || status === 429;
      expect({ status, waits: rig.waits.map((wait) => wait.ms) }).toEqual({
        status,
        waits: shouldRetry ? [1_000] : [],
      });
      if (!shouldRetry) {
        expect(rig.warnings.map((line) => line.message)).toContain(
          "legion: the owner was not told about this session's stuck tool call"
        );
        continue;
      }
      rig.waits[0]?.end();
      await until(`the accepted notice after the unread ${status} body`, () =>
        rig.infos.some((line) => line.message.includes("the owner was told late"))
      );
      expect(requests).toHaveLength(2);
      expect(requests[1]).toEqual(requests[0]);
      expect(rig.waits).toHaveLength(1);
      expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
        evidenceWritten: true,
        ownerTold: true,
      });
      expect(requests).toHaveLength(2);
    }
  }
});

test("a credential wait cannot start an expired or obsolete notice request", async () => {
  const rows = [
    {
      passMs: 2 * DEFAULT_STALL_LIMITS.stepMs + 1,
      open: [callOf()],
      claim: claimOf(),
      stop: "legion: the stall notice is not sent again, because its re-sends reached their cap",
      level: "warnings",
    },
    {
      passMs: 0,
      open: [],
      claim: claimOf(),
      stop: "legion: the stall notice is not sent again, because its tool call has ended",
      level: "infos",
    },
    {
      passMs: 0,
      open: [callOf()],
      claim: undefined,
      stop: "legion: this session's claim ended before its owner was told",
      level: "warnings",
    },
    {
      passMs: 0,
      open: [callOf()],
      claim: claimOf({ issue: "ACME-1275" }),
      stop: "legion: this session's claim changed before its owner was told",
      level: "warnings",
    },
  ] as const;
  const stops: readonly string[] = rows.map((each) => each.stop);
  for (const row of rows) {
    let clock = START;
    let open: readonly StallCall[] = [callOf()];
    const requests: { readonly topic: string }[] = [];
    const asked = Promise.withResolvers<void>();
    const ready = Promise.withResolvers<Readonly<Record<string, string>>>();
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        asked.resolve();
        return ready.promise;
      },
      secret: () => "live-token",
    };
    const rig = tellerRig({
      now: () => clock,
      openCalls: () => open,
      publisher: async (beforeSend?: () => void) =>
        createEnvoyClient({
          baseUrl: "http://listener.test",
          credential,
          retry: false,
          fetch: async (_input, init) => {
            beforeSend?.();
            const request = JSON.parse(String(init?.body)) as { readonly topic: string };
            requests.push(request);
            return Response.json(storedAnswer(request.topic));
          },
        }).publish,
    });
    const telling = rig.teller.tellOverdue(evidenceOf());
    await asked.promise;
    clock += row.passMs;
    open = row.open;
    rig.claim = row.claim;
    ready.resolve({ Authorization: "DPoP live-token", DPoP: "proof" });
    const told = await telling;

    expect(requests).toEqual([]);
    expect(told).toEqual({ evidenceWritten: true, ownerTold: false });
    await settled();
    expect(rig.waits).toEqual([]);
    const said = [...rig.warnings, ...rig.infos].map((line) => line.message);
    expect(said.filter((message) => stops.includes(message))).toEqual([row.stop]);
    expect(rig[row.level].map((line) => line.message)).toContain(row.stop);
  }
});

test("the production notice client checks its guard after credential acquisition", async () => {
  const events: string[] = [];
  let blockSend = false;
  let fetchCalls = 0;
  const credential: RequestCredential = {
    scheme: "DPoP",
    headers: async () => {
      events.push("credential");
      return { Authorization: "DPoP tok-1", DPoP: "proof-1" };
    },
    secret: () => "tok-1",
  };
  const factory = createStallPublisher({
    loadSettings: async () => ({
      enabled: true,
      url: "http://listener.test",
      credential,
    }),
    fetch: async () => {
      events.push("http");
      fetchCalls += 1;
      return Response.json({ error: "busy" }, { status: 503 });
    },
  });

  const publish = await factory(() => {
    events.push("beforeSend");
    if (blockSend) throw new Error("notice expired during credential wait");
  });
  if (publish === undefined) throw new Error("expected production stall publisher");
  await expect(
    publish({
      topic: "notifications.role.legion-architect",
      message: "stalled",
      payload: "{}",
      idempotencyKey: "k-factory-1",
      sourceSessionID: "ses_worker",
    })
  ).rejects.toBeInstanceOf(EnvoyApiError);
  expect(events).toEqual(["credential", "beforeSend", "http"]);
  expect(fetchCalls).toBe(1);

  events.length = 0;
  blockSend = true;
  await expect(
    publish({
      topic: "notifications.role.legion-architect",
      message: "stalled",
      payload: "{}",
      idempotencyKey: "k-factory-2",
      sourceSessionID: "ses_worker",
    })
  ).rejects.toThrow();
  expect(events).toEqual(["credential", "beforeSend"]);
  expect(fetchCalls).toBe(1);
});

test("a broker-backed stall notice recovers from an inactive token while fixed credentials stay final", async () => {
  const broker = brokerFixtures.stubBroker(600);
  const trades = broker.trades;
  try {
    const credential = brokerCredential(
      brokerFixtures.podEnvironment(broker.url, "http://listener.test"),
      "ses_worker"
    );
    const seenAuth: string[] = [];
    const seenKeys: string[] = [];
    const brokerRig = tellerRig({
      waits: "at-once",
      publisher: createStallPublisher({
        loadSettings: async () => ({ enabled: true, url: "http://listener.test", credential }),
        fetch: async (_input, init) => {
          const req = JSON.parse(String(init?.body)) as { topic: string; idempotency_key: string };
          seenAuth.push(new Headers(init?.headers).get("Authorization") ?? "");
          seenKeys.push(req.idempotency_key);
          if (seenAuth.length === 1) {
            return Response.json(
              { code: "BROKER_TOKEN_NOT_ACTIVE", error: "unauthorized" },
              { status: 401 }
            );
          }
          return Response.json(storedAnswer(req.topic));
        },
      }),
    });
    expect(await brokerRig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    expect(brokerRig.waits.map((wait) => wait.ms)).toEqual([SECOND]);
    await until(
      "the broker-backed notice is stored with a replacement token",
      async () => (await brokerRig.teller.tellOverdue(evidenceOf())).ownerTold
    );
    expect(seenAuth).toHaveLength(2);
    expect(trades).toHaveLength(2);
    expect(seenAuth[0] === `DPoP ${trades[0]?.token}`).toBe(true);
    expect(seenAuth[1] === `DPoP ${trades[1]?.token}`).toBe(true);
    expect(seenKeys[1]).toBe(seenKeys[0]);
    expect(await brokerRig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: true,
    });

    for (const row of [
      {
        name: "fixed bearer coded 401",
        cred: bearerCredential(fixtureSecret("fixed")),
        status: 401,
        body: { code: "BROKER_TOKEN_NOT_ACTIVE", error: "unauthorized" },
      },
      {
        name: "absent credential coded 401",
        cred: undefined,
        status: 401,
        body: { code: "BROKER_TOKEN_NOT_ACTIVE", error: "unauthorized" },
      },
      {
        name: "broker generic 401",
        cred: credential,
        status: 401,
        body: { error: "unauthorized" },
      },
      {
        name: "broker 403",
        cred: credential,
        status: 403,
        body: { error: "forbidden" },
      },
    ]) {
      let attempts = 0;
      const fixedRig = tellerRig({
        publisher: createStallPublisher({
          loadSettings: async () => ({
            enabled: true,
            url: "http://listener.test",
            credential: row.cred,
          }),
          fetch: async () => {
            attempts += 1;
            return Response.json(row.body, { status: row.status });
          },
        }),
      });
      await fixedRig.teller.tellOverdue(evidenceOf());
      await settled();
      expect(attempts, row.name).toBe(1);
      expect(fixedRig.waits, row.name).toEqual([]);
      expect(
        fixedRig.warnings.map((w) => w.message),
        row.name
      ).toContain("legion: the owner was not told about this session's stuck tool call");
    }
  } finally {
    forgetBrokerClients();
  }
});

function watchdogWith(teller: StallWatchdogTeller, clock: () => number): StallWatchdog {
  return createStallWatchdog({
    now: clock,
    limits: { ...DEFAULT_STALL_LIMITS, callBoundMs: defaultCallBoundMs("tester") },
    isIdle: () => false,
    processes: { tree: () => ({ read: true, processes: [] }), endCall: () => 0 },
    teller,
    aborter: { abortTurn: () => {}, sendMessage: () => {} },
    exits: { counter: { read: () => 0, write: () => true }, exitProcess: () => {} },
    log: { debug: () => {}, warn: () => {} },
  });
}

test("a second sweep of the same still-open call sends no second message", async () => {
  let clock = START;
  const rig = tellerRig({ now: () => clock });
  const watchdog = watchdogWith(rig.teller, () => clock);
  watchdog.callRequested({ toolName: "eval", toolCallId: "toolu_stuck", input: { code: "1" } });
  watchdog.executionStarted({ toolName: "eval", toolCallId: "toolu_stuck", args: { code: "1" } });

  clock += 61 * MINUTE;
  await watchdog.sweep();
  expect(rig.published).toHaveLength(1);

  clock += 3 * MINUTE;
  await watchdog.sweep();
  clock += 3 * MINUTE;
  await watchdog.sweep();
  expect(rig.published).toHaveLength(1);
  expect(rig.entries.filter((entry) => entry.kind === "evidence")).toHaveLength(1);
  expect(rig.entries.filter((entry) => entry.kind === "step").length).toBeGreaterThan(1);

  const again = await rig.teller.tellOverdue(evidenceOf({ call: callOf({ toolName: "eval" }) }));
  expect(again).toEqual({ evidenceWritten: true, ownerTold: true });
  expect(rig.published).toHaveLength(1);
});

test("a call that ends before the bound sends nothing at all", async () => {
  let clock = START;
  const rig = tellerRig({ now: () => clock });
  const watchdog = watchdogWith(rig.teller, () => clock);
  watchdog.callRequested({ toolName: "eval", toolCallId: "toolu_quick", input: {} });
  watchdog.executionStarted({ toolName: "eval", toolCallId: "toolu_quick", args: {} });
  clock += 59 * MINUTE;
  await watchdog.sweep();
  watchdog.executionEnded({ toolCallId: "toolu_quick" });
  clock += 10 * MINUTE;
  await watchdog.sweep();

  expect(rig.published).toEqual([]);
  expect(rig.entries).toEqual([]);
});

test("an overdue notice whose call returns while it is sent again is sent no more", async () => {
  let clock = START;
  let watchdog: StallWatchdog | undefined;
  const rig = tellerRig({ now: () => clock, openCalls: () => watchdog?.openCalls() ?? [] });
  watchdog = watchdogWith(rig.teller, () => clock);
  rig.failures.push(
    ...Array.from({ length: 4 }, () => listenerAnswered(503, { error: BROKER_DOWN }))
  );
  watchdog.callRequested({ toolName: "eval", toolCallId: "toolu_stuck", input: { code: "1" } });
  watchdog.executionStarted({ toolName: "eval", toolCallId: "toolu_stuck", args: { code: "1" } });
  clock += 61 * MINUTE;
  await watchdog.sweep();
  await settled();
  expect(rig.published).toHaveLength(1);
  expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000]);

  rig.waits[0]?.end();
  await settled();
  expect(rig.published).toHaveLength(2);
  expect(rig.waits).toHaveLength(2);

  watchdog.executionEnded({ toolCallId: "toolu_stuck" });
  rig.waits[1]?.end();
  await settled();
  expect(rig.published).toHaveLength(2);
  expect(rig.waits).toHaveLength(2);
  expect(rig.infos).toEqual([
    {
      message: "legion: the stall notice is not sent again, because its tool call has ended",
      context: expect.objectContaining({
        toolCallId: "toolu_stuck",
        key: "legion-stall:toolu_stuck",
        attempts: 2,
      }),
    },
  ]);

  // Only a token-file identity refuses to send without its credential, so its
  // failure is the one before which beforeSend never runs; the check after the
  // wait is then all that sees that the call returned during it.
  const keyDir = brokerFixtures.tempDir();
  writeFileSync(
    path.join(keyDir, "key.pem"),
    generateKeyPairSync("ec", { namedCurve: "P-256" }).privateKey.export({
      type: "pkcs8",
      format: "pem",
    })
  );
  const unwritten = brokerCredential(
    {
      AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
      AGENT_SECRETS_KEY_DIR: keyDir,
      AGENT_SECRETS_SESSION: "ses_worker",
      CIPHER_TOKEN_FILE: path.join(keyDir, "token"),
    },
    "ses_worker"
  );
  let sends = 0;
  let fileClock = START;
  let fileWatchdog: StallWatchdog | undefined;
  const fileRig = tellerRig({
    now: () => fileClock,
    openCalls: () => fileWatchdog?.openCalls() ?? [],
    publisher: createStallPublisher({
      loadSettings: async () => ({
        enabled: true,
        url: "http://listener.test",
        credential: unwritten,
      }),
      fetch: async () => {
        sends += 1;
        return new Response(null, { status: 500 });
      },
    }),
  });
  fileWatchdog = watchdogWith(fileRig.teller, () => fileClock);
  fileWatchdog.callRequested({ toolName: "eval", toolCallId: "toolu_stuck", input: { code: "1" } });
  fileWatchdog.executionStarted({
    toolName: "eval",
    toolCallId: "toolu_stuck",
    args: { code: "1" },
  });
  fileClock += 61 * MINUTE;
  await fileWatchdog.sweep();
  await until(
    "the unwritten credential's notice waits to be sent again",
    () => fileRig.waits.length === 1
  );
  expect(sends).toBe(0);

  fileWatchdog.executionEnded({ toolCallId: "toolu_stuck" });
  fileRig.waits[0]?.end();
  await until(
    "the notice ends or is sent again",
    () => fileRig.infos.length > 0 || fileRig.waits.length > 1
  );
  expect(sends).toBe(0);
  expect(fileRig.waits).toHaveLength(1);
  expect(fileRig.infos).toEqual([
    {
      message: "legion: the stall notice is not sent again, because its tool call has ended",
      context: expect.objectContaining({
        toolCallId: "toolu_stuck",
        key: "legion-stall:toolu_stuck",
        attempts: 1,
      }),
    },
  ]);
});

function unreadableResponse(status: number, headers?: Record<string, string>): Response {
  return new Response(
    new ReadableStream({
      pull(controller) {
        controller.error(new TypeError("body lost"));
      },
    }),
    headers === undefined ? { status } : { status, headers }
  );
}
