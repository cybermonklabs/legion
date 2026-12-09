import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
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
  type StallWatchdog,
  type StallWatchdogTeller,
} from "@legion/pi-shared/stall-watchdog";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { brokerStandIns } from "../../envoy-client/src/__tests__/broker-stand-ins";
import { callOf, claimOf, evidenceOf, MINUTE, SECOND, START } from "../test/stall-fixtures";
import type { LegionSessionKind } from "./classify";
import {
  STALL_WATCH_ENTRY,
  type StallEvidenceRecord,
  type StallWatchRecord,
  stallNoticeTopic,
} from "./stall-evidence";
// The import below is this file's merge-base check: on the merge base there is no
// `./stall-teller`, so every test here fails to resolve rather than passing vacuously.
import { createStallPublisher, createStallTeller, type StallTellerDeps } from "./stall-teller";

const brokerFixtures = brokerStandIns("stall-teller-r7-");
// ---------------------------------------------------------------------------------------------
// The telling: who hears, and how often.
// ---------------------------------------------------------------------------------------------

/** One wait the re-sends asked for: how long, and the end the test gives it, since no clock does.
 * A rig whose waits end at once (`waits: "at-once"`) has ended it already. */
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
  /** What the listener answers once `failures` is spent. */
  publishAnswer: Pick<PublishResult, "kept" | "keptUntil"> | KeyTakenResult;
  /** What the next publishes throw, one each, in order, before the listener answers. */
  readonly failures: Error[];
  /** Every wait the re-sends asked for, in order. */
  readonly waits: ResendWait[];
  /** Whether Envoy is on for this session. */
  envoy: boolean;
  /** Whether `pi.appendEntry` takes the record. */
  transcriptWritable: boolean;
  /** What the daemon answers the claim owes, which names the architect that owns it; a string
   * makes the read throw that message. */
  owed: LegionOwed | string;
  /** Every question the teller asked the owed route, in order. */
  readonly asked: OwedInput[];
  /** The session's claim as the teller reads it at each moment. */
  claim: ClaimCapability | undefined;
  /** The publisher's build, which settles before the publisher is handed over; the publisher is at
   *  hand at once while it is undefined. */
  buildPublisher: (() => Promise<void>) | undefined;
}

function tellerRig(
  options: {
    session?: LegionSessionKind;
    claim?: ClaimCapability | undefined;
    project?: string;
    now?: () => number;
    /** The detector's book of open calls the teller reads before each re-send of an overdue
     * notice; the stuck call alone, open for the whole case, when it is left out. */
    openCalls?: () => readonly StallCall[];
    /** Whether each wait the re-sends ask for lasts until the case ends it (`by-hand`, when it is
     * left out) or ends at once, so the re-sends run to their end inside one `settled`. */
    waits?: "by-hand" | "at-once";
    /** The publisher factory the teller is handed in place of the rig's own, which hands over the
     * rig's `publish` below: a case that drives the real Envoy client builds that client here. */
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

/** The daemon's owed answer for the implementer of ACME-1274, naming `architect` as the
 * architect that owns its claim, or naming none when it is undefined. */
function owedNaming(architect: string | undefined): LegionOwed {
  return {
    owes: true,
    work: "the implementing phase of ACME-1274",
    ...(architect === undefined ? {} : { architect }),
  };
}

/** The daemon's state golden, which its own projection writes over a seeded record
 * (`packages/contracts/fixtures/daemon-api/state.json`), read through the state route's schema. */
function stateGolden(): LegionState {
  const file = path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/state.json");
  return LegionStateResponse.parse(JSON.parse(readFileSync(file, "utf8")));
}

/** The listener's answer `status`, thrown as the Envoy client's `publish` throws every answer that
 * is not a 2xx. */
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

/** What Bun's `fetch` throws when the listener's port refuses the connection. */
const UNREACHABLE = "Unable to connect. Is the computer able to access the url?";
/** The listener's 503 when the secrets broker it checks a token with does not answer. */
const BROKER_DOWN = "the secrets broker cannot be reached; try again in a minute";

/** One turn of the event loop, which waits on no duration: nothing the re-sends do waits on a
 * clock but the rig's own waits, so every promise they chain settles inside it, and they are at
 * their next wait or done when this returns; a rig whose waits end at once runs them to their end
 * inside it, since every microtask runs before a timer's callback. It is a turn rather than an
 * awaited event because a case here asserts that nothing more happened — no second publish, no
 * further wait — and the absence of an event has no event to await; `legion.test.ts` waits the
 * same way for the same reason. */
async function settled(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  await promise;
}

test("a phase worker's session tells the issue's own live architect, with the evidence", async () => {
  const rig = tellerRig();
  const told = await rig.teller.tellOverdue(evidenceOf());

  expect(told).toEqual({ evidenceWritten: true, ownerTold: true });
  // The record goes into the session's transcript.
  const written = rig.entries[0] as StallEvidenceRecord;
  expect(written.kind).toBe("evidence");
  expect(written.tool).toBe("bash");
  expect(written.arguments).toBe('command="sleep 100000" pty=true');
  // And into the message: the same record, as the payload the listener takes. The topic is the
  // architect the daemon names as the claim's owner, asked with the claim's own credential.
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

// The publisher's first build can run Envoy's token command, and the event loop goes on serving
// the session meanwhile: its claim can end, or be replaced, inside that wait. The notice was built
// from the claim the session held before the wait, so it is sent only while the session still
// holds that claim: one whose claim ended or changed is not sent under the old one.
test("a notice whose claim ended while the publisher was built is not sent under the ended claim", async () => {
  const rig = tellerRig();
  const building = Promise.withResolvers<void>();
  const built = Promise.withResolvers<void>();
  rig.buildPublisher = () => {
    building.resolve();
    return built.promise;
  };
  const telling = rig.teller.tellOverdue(evidenceOf());
  await building.promise;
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
  await building.promise;
  rig.claim = claimOf({ issue: "ACME-1275" });
  built.resolve();

  expect(await telling).toEqual({ evidenceWritten: true, ownerTold: false });
  expect(rig.published).toEqual([]);
  expect(rig.warnings.map((warning) => warning.message)).toContain(
    "legion: this session's claim changed before its owner was told"
  );
});

// A re-send reads the session's claim again, as the first attempt does: a notice whose first
// publish failed for a reason no rule decides, and whose claim ends or is replaced while it waits
// to go again, would tell the owner about a claim that no longer stands. So it goes out no more,
// with the first attempt's warning, which names the notice's key and its attempts.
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

// An issue whose own architect is not live is owned by the architect above it, and the notice
// tells the owner the daemon names, as the reminder does. The daemon's state golden holds such a
// child: LEGION-220, of LEGION-208's tree, whose implementer works while its own architect's claim
// has failed (workflow's claimFailed tells the architect above it). The daemon's owner walk
// (record.OwnerWalk.Architect, which the owed route answers with) passes over a failed or retired
// architect and names the one above it, here the tree's, so its owed answer for that implementer
// names LEGION-208's architect. The control is the answer for the same child with its own
// architect live, which names that architect: a teller that always told the tree's architect would
// pass the first. An answer that names none, and a daemon that does not answer inside the bound,
// leave the notice to the tree's architect too.
test("a phase worker falls back to the tree's architect, as the reminder does", async () => {
  const golden = stateGolden();
  const child = golden.issues["LEGION-220"];
  const architect = child?.architect;
  if (child === undefined || architect === undefined) {
    throw new Error("the state golden holds no LEGION-220 with an architect claim of its own");
  }
  expect(child.tree).toBe("LEGION-208");
  expect(architect.state).toBe("failed");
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

/** A root architect's own session, on its root. */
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

test("a root architect's ladder that stops short tells the controller role", async () => {
  const rig = rootArchitectRig();
  await rig.teller.tellStopped(callOf(), "the exit cap was reached");
  expect(rig.published).toHaveLength(1);
  expect(rig.published[0]?.topic).toBe("notifications.role.legion-legion-controller");
  expect(rig.published[0]?.message).toContain("The architect of ACME-1000");
  // The controller is told without a question of the daemon: only a phase worker's notice asks.
  expect(rig.asked).toEqual([]);
});

// The notice sends no `keep` field, so a listener keeps it for an owner's role that no live
// session holds, and answers 202 kept. That has told no owner yet, and the teller does not
// send a kept notice again, so it logs that no owner has taken the notice, and an overdue
// notice reports `ownerTold: false`. That holds for the architect's notice, and for the
// controller's, which hears of a root architect's own call once its ladder stops short (the
// kept-role-message spec's rule R6).
test("the owner notice is kept", async () => {
  const architect = tellerRig();
  const controller = rootArchitectRig();
  for (const rig of [architect, controller]) {
    rig.publishAnswer = { kept: true, keptUntil: START + 60 * MINUTE };
  }
  expect(await architect.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await controller.teller.tellStopped(callOf(), "the exit cap was reached");
  for (const [rig, topic] of [
    [architect, "notifications.role.legion-legion-acme-1274-architect"],
    [controller, "notifications.role.legion-legion-controller"],
  ] as const) {
    expect(rig.published).toHaveLength(1);
    expect(rig.published[0]?.topic).toBe(topic);
    expect(rig.published[0]).not.toHaveProperty("keep");
    expect(rig.warnings).toContainEqual({
      message: "legion: the listener kept the stall notice; no owner has taken it",
      context: expect.objectContaining({ topic }),
    });
  }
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
  // A sub-architect is a phase worker session whose claim is an architect's, so an answer naming
  // its own role as the owner would hand it its own message.
  const rig = tellerRig({
    session: { kind: "phase-worker", role: "architect", tree: "ACME-1000", issue: "ACME-1300" },
    claim: claimOf({ issue: "ACME-1300", role: "architect", sessionID: "ses_sub" }),
  });
  rig.owed = owedNaming("legion-legion-acme-1300-architect");
  await rig.teller.tellOverdue(evidenceOf());
  expect(rig.published[0]?.topic).toBe("notifications.role.legion-legion-acme-1000-architect");

  // A session whose claim is its tree's own architect holds the only architect role its notice
  // could reach, and is told nothing rather than handed its own message.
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

  // And the controller's own session, which holds the only role its notice could reach.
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

// A listener answers a notice whose key another sender's message already holds with that
// message's ids alone, which the client reads as key taken: nothing reached the owner, so the
// notice is a refusal the log names, and the owner is not told. The control is a delivered
// answer, which tells the owner.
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

  // A transcript the host refuses leaves the evidence unwritten, which is what stops the ladder's
  // last step; the owner is still told.
  const unwritable = tellerRig();
  unwritable.transcriptWritable = false;
  expect(await unwritable.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: false,
    ownerTold: true,
  });

  // A claim whose issue key no role token can be built from is one owner not told, and the
  // evidence is written all the same.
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

  await rig.teller.tellStopped(callOf(), "the exit cap was reached");
  await rig.teller.tellStopped(callOf(), "the exit cap was reached");
  expect(rig.entries.filter((entry) => entry.kind === "stopped")).toHaveLength(2);
  // The owner hears why the ladder stopped, and hears it once.
  expect(rig.published).toHaveLength(1);
  expect(rig.published[0]?.message).toContain("cannot recover from on its own");
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall-stopped:toolu_stuck");
});

// ---------------------------------------------------------------------------------------------
// The re-sends: a publish no rule decides is sent again until the listener stores it, after the
// wait the listener names where it names one, while the notice is still true, for four minutes at
// most.
// ---------------------------------------------------------------------------------------------

test("a publish no rule decides is sent again under its one key until the listener stores it", async () => {
  const rig = tellerRig();
  rig.failures.push(
    listenerAnswered(504, {
      error: "no forward the stream stored for the holder",
      reason: "delivery_failed",
    }),
    new DOMException("The operation timed out.", "TimeoutError")
  );
  // The ladder has its answer from the first attempt, with nobody told yet, and waits for none of
  // what follows.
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
  // The third attempt is stored, and the re-sends end with it: no further wait is asked for.
  expect(rig.published).toHaveLength(3);
  expect(rig.waits).toHaveLength(2);
  // One notice, three times: the same topic, message, payload and idempotency key.
  expect(rig.published[1]).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[2]).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall:toolu_stuck");
  // Each failed attempt is a warning with its number and its error; the attempt that told the
  // owner says that it told it late.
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
  // A 4xx is the listener's own word on this notice, and the same notice under the same key would
  // get the same word: every 4xx but 408 and the refusal for this session's send rate.
  for (const body of [
    { status: 400, error: "payload must be a JSON string" },
    { status: 403, error: "this session's capability does not reach that topic" },
    // The 404 that says no live session holds the owner's role and nothing was kept ends the
    // notice with the teller's one warning, as `main` ends it: the role unclaimed, its holder
    // lapsed, and its lapsed holder only unresponsive (`roleHolderRefusal`,
    // `packages/envoy/cmd/listener/role_holder.go`). The teller names its session as the source,
    // so the listener keeps such a notice for the role's next holder rather than answering 404,
    // and the 404 reaches it only from a listener that keeps nothing for the role.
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
    // The stream's own refusal of the message itself (`streamRefusedPrefix`,
    // `packages/envoy/cmd/listener/api.go`): the bus answered, and answers the same however often
    // the notice is sent, so the listener's 409 carries no `Retry-After`.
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

  // Everything else is sent again: a 5xx, 408, the one 4xx answer that says "later" rather than
  // "no", a timeout, a connection that failed — and an error whose text names a 404, because the
  // status is read from the client's error type, never from an error's words. The refusal for
  // this session's send rate is sent again too, after the wait it names (below).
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

  // Told again while the first re-send waits: the first answer, and nothing published, written or
  // waited for on its account.
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await settled();
  expect(rig.published).toHaveLength(1);
  expect(rig.waits).toHaveLength(1);
  expect(rig.entries.filter((entry) => entry.kind === "evidence")).toHaveLength(1);

  // The one run goes on, each wait twice the last up to a minute, until the listener stores it.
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

  // And a telling after the late one publishes nothing either.
  await rig.teller.tellOverdue(evidenceOf());
  await settled();
  expect(rig.published).toHaveLength(9);
  expect(rig.waits).toHaveLength(8);
});

test("a stop's notice is sent again the same way, and a stop already told starts no second run", async () => {
  const rig = tellerRig();
  rig.failures.push(new Error(UNREACHABLE), new Error(UNREACHABLE));
  await rig.teller.tellStopped(callOf(), "the exit cap was reached");
  await settled();
  expect(rig.published).toHaveLength(1);
  expect(rig.waits.map((wait) => wait.ms)).toEqual([1_000]);

  // The same stop again, while the first one's re-send waits: written again, told no second time.
  await rig.teller.tellStopped(callOf(), "the exit cap was reached");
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

  // The ladder stops short for the same call while the overdue notice's re-send waits, and the
  // stop's own notice is stored.
  await rig.teller.tellStopped(callOf(), "the exit cap was reached");
  expect(rig.published.map((notice) => notice.idempotencyKey)).toEqual([
    "legion-stall:toolu_stuck",
    "legion-stall-stopped:toolu_stuck",
  ]);

  // The wait's end sends the overdue notice no more and asks for no further wait: the owner has
  // the stop, which is the newer news about the same call.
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
  // The call ends while the stop's notice is being sent again, as the ladder's own abort usually
  // ends it: that the ladder stopped short for the call is still true, so the re-sends go on.
  let open: StallCall[] = [callOf()];
  const stored = tellerRig({ openCalls: () => open });
  stored.failures.push(new Error(UNREACHABLE), new Error(UNREACHABLE));
  await stored.teller.tellStopped(callOf(), "the exit cap was reached");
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

  // A call already ended when the ladder stopped short: the stop's notice is sent again until the
  // cap ends its re-sends, and nothing else ends them.
  let clock = START;
  const capped = tellerRig({ now: () => clock, openCalls: () => [] });
  capped.failures.push(
    ...Array.from({ length: 20 }, () => listenerAnswered(503, { error: BROKER_DOWN }))
  );
  await capped.teller.tellStopped(callOf(), "the exit cap was reached");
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
      tell: (teller: StallWatchdogTeller) =>
        teller.tellStopped(callOf(), "the exit cap was reached"),
    },
  ]) {
    let clock = START;
    const rig = tellerRig({ now: () => clock });
    rig.failures.push(
      ...Array.from({ length: 20 }, () => listenerAnswered(503, { error: BROKER_DOWN }))
    );
    await notice.tell(rig.teller);
    await settled();
    // Each wait passes on the teller's clock before the rig ends it. Twenty waits are far past the
    // cap, so a loop the cap does not end runs until the failures are spent and a late attempt is
    // stored, rather than waiting on a wait nobody ends.
    for (let wait = 0; wait < 20; wait += 1) {
      const next = rig.waits[wait];
      if (next === undefined) break;
      clock += next.ms;
      next.end();
      await settled();
    }
    // The next wait, a minute, would start the tenth attempt 243 seconds after the first, past the
    // ladder's two step gaps: the ninth failure is the last.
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
    // The ninth failure is that warning alone, never also a promise of a tenth attempt.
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
  // A wait can end later than it was set for - a process paused, a clock that moved - so the cap
  // is judged again where the re-send starts: an attempt past it is not made, and the cap's one
  // warning says so. The control, the same wait ending on time, makes its re-send.
  const capMessage =
    "legion: the stall notice is not sent again, because its re-sends reached their cap";
  for (const notice of [
    { tell: (teller: StallWatchdogTeller) => teller.tellOverdue(evidenceOf()) },
    {
      tell: (teller: StallWatchdogTeller) =>
        teller.tellStopped(callOf(), "the exit cap was reached"),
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

    // Refusals for this session's send rate are sent again after each wait they name, however
    // many come, and the cap ends them as it ends any other failure: the four waits that end on
    // time each make their re-send, and the fifth, ending past four minutes, makes none.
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
    // A 429 whose Retry-After crosses four minutes ends under the cap without sending early.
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
  // The re-send was stored, so the owner was told late, and a later telling of the same call
  // answers that the owner was told, with nothing published again.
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

/** The 429 the listener answers a publish past this session's send limit with (an operator's
 * values of 4 messages a minute and 2 at once), as the transport throws it. */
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

/** Waits for the warning the re-sends of a notice the listener refused for this session's send
 * rate write last, the one that holds `ending`, written after every send and wait of their own.
 * The rig's waits end at once here (`waits: "at-once"`), so the wait ends as soon as the detached
 * re-sends have run. */
function resendEnded(rig: TellerRig, ending: string): Promise<unknown> {
  return until(`the re-sends' last line, that ${ending}`, () =>
    rig.warnings.find((line) => line.message.includes(ending))
  );
}

test("a stall notice rate limited by the listener is sent again under its key after the wait", async () => {
  const rig = tellerRig({ waits: "at-once" });
  rig.failures.push(senderRateLimited(2));
  // The first answer comes back with the first publish's outcome: the wait holds no step.
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await resendEnded(rig, "its owner was told");

  expect(rig.waits.map((wait) => wait.ms)).toEqual([2 * SECOND]);
  expect(rig.published).toHaveLength(2);
  expect(rig.published[1]?.idempotencyKey).toBe("legion-stall:toolu_stuck");
  expect(rig.published[1]).toEqual(rig.published[0] as PublishInput);
  // The resend was answered and not kept, so the owner was told, and the teller's record says so.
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

// The listener's refusal for this session's send rate stored nothing and names when it takes the
// next message, however often it comes: the notice is sent again under its one key after each
// wait a refusal names, until a send is stored, here the fifth.
test("a stall notice rate limited 4 times is sent again under its key and stored on the fifth send", async () => {
  const rig = tellerRig({ waits: "at-once" });
  // Each refusal names its own wait, and each wait is that refusal's.
  const seconds = [2, 3, 5, 7];
  rig.failures.push(...seconds.map(senderRateLimited));
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  // The rig's waits end at once, so one turn runs the re-sends to their end.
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
  // The fifth send was stored: the re-sends end with the line that says the owner was told, and
  // the teller's record of the call says so too, so a later telling publishes nothing.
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

// A failure of another kind among the refusals for the send rate is sent again too, under the
// same key: the 503 waits a second, the first of the teller's own waits, each refusal waits the
// seconds it names, and the send after the last refusal is stored.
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
  // The rig's waits end at once, so one turn runs the re-sends to their end.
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
  // The sixth send was stored after the last refusal: the owner was told, and the teller's
  // record of the call says so.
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
      response: () =>
        new Response(
          new ReadableStream({
            pull(controller) {
              controller.error(new TypeError("body lost"));
            },
          }),
          { status: 429, headers: { "Retry-After": "7" } }
        ),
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

  // A 429 wait crossing four minutes ends under the existing cap without extending it or sending early.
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

  // A call that ends during a 429 wait ends stale without sending again.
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

/** The listener's answer to a publish it stored for the role's live holder: 200, naming the
 * holder, as the Envoy client reads it. */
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
              return new Response(
                new ReadableStream({
                  pull(controller) {
                    controller.error(new TypeError("body lost"));
                  },
                }),
                { status }
              );
            },
          }).publish,
      });
      expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
        evidenceWritten: true,
        ownerTold: false,
      });
      expect(requests).toHaveLength(1);
      // Check the scheduled retry before awaiting it: a terminal classification fails here,
      // rather than waiting for a request that the teller will never make.
      // Every HTTP 429 retries (complete or unread); complete 404 and 409 stay final.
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

// A notice's request leaves only once its credential is ready, and a broker credential can keep
// it waiting, for the pod's registration or for a broker slow to answer. So the teller hands its
// publisher factory each notice's own check (`StallTellerDeps.publisher`), which the client's
// `fetch` runs once the credential is ready, just before the request: four minutes have not
// passed since the notice's first attempt began, the notice still says what is true, and the
// claim it was built from still stands. A wait that outlasts any of these sends nothing, starts no
// re-send and leaves the owner untold, with the one line that names the stop. The client is the
// real one, with one attempt (`retry: false`): it turns what its `fetch` throws into an error of
// its own with no cause, so the teller learns of the stop from its own record of the notice.
test("a credential wait cannot start an expired or obsolete notice request", async () => {
  const rows = [
    {
      // The cap, counted from the first attempt, which began before its credential's wait.
      passMs: 2 * DEFAULT_STALL_LIMITS.stepMs + 1,
      open: [callOf()],
      claim: claimOf(),
      stop: "legion: the stall notice is not sent again, because its re-sends reached their cap",
      level: "warnings",
    },
    {
      // The stuck call returned, so the overdue notice no longer says what is true.
      passMs: 0,
      open: [],
      claim: claimOf(),
      stop: "legion: the stall notice is not sent again, because its tool call has ended",
      level: "infos",
    },
    {
      // The claim the notice was built from ended, or another replaced it.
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
      // One notice's client: the real Envoy client, whose credential the case holds, and whose
      // `fetch` runs the teller's check just before the request reaches the listener, which would
      // store it.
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
    // The first attempt has begun and waits for its credential while the row's change happens.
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
    // One line names the stop, at its own level, and no other stop is named.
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

  // 1. Guard runs after credential acquisition and before HTTP, and client uses retry: false (1 HTTP attempt on 503).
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

  // 2. When beforeSend throws after credential acquisition, zero HTTP requests leave.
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

    // Fixed bearer, absent credential, generic 401, and 403 stay final.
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
        waits: "at-once",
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

// ---------------------------------------------------------------------------------------------
// Driven by the detector itself: one message per stuck call, and none for a call that ends.
// ---------------------------------------------------------------------------------------------

function watchdogWith(teller: StallWatchdogTeller, clock: () => number): StallWatchdog {
  return createStallWatchdog({
    now: clock,
    limits: { ...DEFAULT_STALL_LIMITS, callBoundMs: defaultCallBoundMs("tester") },
    isIdle: () => false,
    processes: { tree: () => ({ read: true, processes: [] }), endCall: () => 0 },
    teller,
    aborter: { abortTurn: () => {}, sendMessage: () => {} },
    exits: { read: () => 0, write: () => true },
    exitProcess: () => {},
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

  // The call is still open, and the ladder carries it further without telling anyone again.
  clock += 3 * MINUTE;
  await watchdog.sweep();
  clock += 3 * MINUTE;
  await watchdog.sweep();
  expect(rig.published).toHaveLength(1);
  expect(rig.entries.filter((entry) => entry.kind === "evidence")).toHaveLength(1);
  expect(rig.entries.filter((entry) => entry.kind === "step").length).toBeGreaterThan(1);

  // And a teller told twice about one call repeats nothing, whatever reaches it.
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
  // The teller reads the detector's own book of open calls, as the entry wires it
  // (`extensions/legion.ts`, `armStallWatch`).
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

  // While the call is open, a re-send goes out.
  rig.waits[0]?.end();
  await settled();
  expect(rig.published).toHaveLength(2);
  expect(rig.waits).toHaveLength(2);

  // The call returns while the second wait runs: the wait's end sends nothing and asks for no
  // further wait, and the log says why, once.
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
});
