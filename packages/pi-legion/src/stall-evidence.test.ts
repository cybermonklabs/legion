import { afterEach, expect, spyOn, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import * as fsPromises from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  type LegionOwed,
  type LegionState,
  LegionStateResponse,
} from "@legion/contracts/legion-api";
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
import { turn } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, until } from "@legion/test-fixtures/wait";
import type { LegionSessionKind } from "./classify";
import {
  boundedText,
  createStallNoticeObserver,
  createStallTeller,
  readStallProcesses,
  STALL_DIGEST_LIMIT,
  STALL_READ_ENVIRONMENT,
  STALL_WATCH_ENTRY,
  type StallCall,
  type StallEvidence,
  type StallEvidenceRecord,
  type StallTeller,
  stallArgumentsDigest,
  stallEvidenceRecord,
  stallNoticeTopic,
  stallProcessTree,
} from "./stall-evidence";

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const START = 1_793_000_000_000;

const spawned: Bun.Subprocess[] = [];

afterEach(() => {
  for (const child of spawned.splice(0)) child.kill("SIGKILL");
});

async function child(environment: Record<string, string>, startedFile?: string): Promise<number> {
  const running = Bun.spawn(
    [
      "sh",
      "-c",
      startedFile === undefined
        ? "exec sleep 300"
        : 'date +%s%3N > "$STALL_TEST_STARTED_FILE"; exec sleep 300',
    ],
    {
      env: {
        ...process.env,
        ...environment,
        ...(startedFile === undefined ? {} : { STALL_TEST_STARTED_FILE: startedFile }),
      },
      stdio: ["ignore", "ignore", "ignore"],
    }
  );
  spawned.push(running);
  await until(
    "the child in this process's tree as `sleep 300`, with the case's environment",
    async () => {
      const scan = await readStallProcesses();
      if (!scan.read) return false;
      const found = scan.processes.find((candidate) => candidate.pid === running.pid);
      return (
        found !== undefined &&
        found.environment.PI_TOOL_CALL_ID === environment.PI_TOOL_CALL_ID &&
        found.command === "sleep 300"
      );
    }
  );
  return running.pid;
}

test("the tree names every process of the agent, read from this pod's own /proc", async () => {
  const claimSecret = fixtureSecret("claim");
  const scratch = mkdtempSync(path.join(tmpdir(), "stall-started-"));
  const startedFile = path.join(scratch, "started");
  try {
    const pid = await child(
      {
        PI_TOOL_CALL_ID: "toolu_stuck",
        LEGION_CLAIM_SECRET: claimSecret,
      },
      startedFile
    );
    const ownRecord = await until("the child's own record of a moment after it started", () => {
      try {
        return Number(readFileSync(startedFile, "utf8"));
      } catch {
        return 0;
      }
    });

    const scan = await readStallProcesses();
    if (!scan.read) throw new Error(`this pod's /proc could not be read: ${scan.reason}`);
    const agent = scan.processes[0];
    expect(agent?.pid).toBe(process.pid);
    expect(agent?.environment).toEqual({});

    const found = scan.processes.find((candidate) => candidate.pid === pid);
    expect(found).toBeDefined();
    expect(found?.ppid).toBe(process.pid);
    expect(found?.command).toContain("sleep 300");
    expect(found?.startedAt).toBeGreaterThanOrEqual(performance.timeOrigin - SECOND);
    expect(found?.startedAt).toBeLessThanOrEqual(ownRecord);
    expect(found?.state).toMatch(/^[A-Za-z]$/);
    expect(found?.cpuMs).toBeGreaterThanOrEqual(0);
    expect(found?.toolCallId).toBe("toolu_stuck");
    expect(
      Object.keys(found?.environment ?? {}).filter(
        (name) => !STALL_READ_ENVIRONMENT.some((wanted) => wanted === name)
      )
    ).toEqual([]);

    const tree = stallProcessTree(scan);
    if (!tree.read) throw new Error("the tree was read and then reported unread");
    expect(JSON.stringify(tree)).not.toContain(claimSecret);
    expect(tree.processes.find((candidate) => candidate.pid === pid)).toEqual({
      pid,
      command: found?.command as string,
      startedAt: found?.startedAt as number,
      state: found?.state as string,
      cpuMs: found?.cpuMs as number,
      toolCallId: "toolu_stuck",
    });
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

test("a machine whose /proc cannot be read records that, never an empty tree", async () => {
  const absent = path.join(mkdtempSync(path.join(tmpdir(), "stall-proc-")), "proc");
  try {
    const scan = await readStallProcesses({ procRoot: absent });
    expect(scan.read).toBe(false);
    if (scan.read) throw new Error("a /proc that is not there was read");
    expect(scan.reason).toContain(absent);
    expect(stallProcessTree(scan)).toEqual({ read: false, reason: scan.reason });
    const record = stallEvidenceRecord(evidenceOf({ tree: stallProcessTree(scan) }), START, {
      session: { kind: "phase-worker", role: "tester", tree: "INFRA-1000", issue: "INFRA-1274" },
      claim: claimOf(),
    });
    expect(record.tree).toEqual({ read: false, reason: scan.reason });
  } finally {
    rmSync(path.dirname(absent), { recursive: true, force: true });
  }
});

test("a /proc listing that names each pid twice reads each process's stat once", async () => {
  const realReaddir = fsPromises.readdir;
  const listing = spyOn(fsPromises, "readdir").mockImplementation((async (
    path: Parameters<typeof realReaddir>[0]
  ) => {
    const names = await realReaddir(path);
    return [...names, ...names];
  }) as typeof realReaddir);
  const reads = spyOn(fsPromises, "readFile");
  try {
    const scan = await readStallProcesses();
    if (!scan.read) throw new Error(`this pod's /proc could not be read: ${scan.reason}`);
    const stats = reads.mock.calls
      .map(([file]) => String(file))
      .filter((file) => /^\/proc\/\d+\/stat$/.test(file));
    expect(listing).toHaveBeenCalled();
    expect(stats.length).toBeGreaterThan(0);
    expect(stats.length).toBe(new Set(stats).size);
  } finally {
    listing.mockRestore();
    reads.mockRestore();
  }
});

function callOf(over: Partial<StallCall> = {}): StallCall {
  return {
    toolCallId: "toolu_stuck",
    toolName: "bash",
    input: { command: "sleep 100000", pty: true },
    startedAt: START,
    deadlineMs: undefined,
    ...over,
  };
}

function evidenceOf(over: Partial<StallEvidence> = {}): StallEvidence {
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

const CLAIM_SECRET = fixtureSecret("claim");

function claimOf(over: Partial<ClaimCapability> = {}): ClaimCapability {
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

test("the record names the tool, the digest, the start, the age and the real tree", async () => {
  const pid = await child({ PI_TOOL_CALL_ID: "toolu_stuck" });
  const tree = stallProcessTree(await readStallProcesses());
  const at = START + 65 * MINUTE;
  const record = stallEvidenceRecord(evidenceOf({ tree }), at, {
    session: { kind: "phase-worker", role: "implementer", tree: "INFRA-1000", issue: "INFRA-1274" },
    claim: claimOf(),
  });

  expect(record.kind).toBe("evidence");
  expect(record.at).toBe(new Date(at).toISOString());
  expect(record.issue).toBe("INFRA-1274");
  expect(record.role).toBe("implementer");
  expect(record.toolCallId).toBe("toolu_stuck");
  expect(record.tool).toBe("bash");
  expect(record.arguments).toBe('command="sleep 100000" pty=true');
  expect(record.startedAt).toBe(new Date(START).toISOString());
  expect(record.openMs).toBe(65 * MINUTE);
  expect(record.allowedMs).toBe(60 * MINUTE);
  expect(record.rule).toEqual({ kind: "bound", boundMs: 60 * MINUTE });

  if (!record.tree.read) throw new Error(`the tree was not read: ${record.tree.reason}`);
  const process = record.tree.processes.find((candidate) => candidate.pid === pid);
  expect(process?.command).toContain("sleep 300");
  expect(process?.startedAt).toMatch(/^\d{4}-\d{2}-\d{2}T/);
  expect(process?.state).toMatch(/^[A-Za-z]$/);
  expect(typeof process?.cpuMs).toBe("number");
  expect(process?.toolCallId).toBe("toolu_stuck");
});

test("the record's allowance is the call's own deadline plus the grace where it promised one", () => {
  const record = stallEvidenceRecord(
    evidenceOf({
      overdue: {
        rule: { kind: "deadline", deadlineMs: 5 * MINUTE, graceMs: 5 * MINUTE },
        openMs: 11 * MINUTE,
        pastMs: MINUTE,
      },
    }),
    START,
    { session: { kind: "controller" }, claim: undefined }
  );
  expect(record.allowedMs).toBe(10 * MINUTE);
  expect(record.session).toBe("controller");
  expect(record.issue).toBeUndefined();
  expect(record.role).toBeUndefined();
});

test("an argument far longer than the bound is cut to it rather than written whole", () => {
  const tail = "end-of-the-very-long-argument";
  const digest = stallArgumentsDigest({ command: `${"x".repeat(5_000)} ${tail}`, timeout: 0 });
  expect(digest.length).toBeLessThanOrEqual(STALL_DIGEST_LIMIT);
  expect(digest).not.toContain(tail);
  expect(digest).toContain("characters in all");
  expect(digest.startsWith('command="xxxx')).toBe(true);

  expect(boundedText("x".repeat(100), 40).length).toBe(40);
  expect(boundedText("short", 40)).toBe("short");
  expect(stallArgumentsDigest({ command: "one\n  two\n" })).toBe('command="one\\n two\\n"');
});

test("boundedText does not split a surrogate pair at the cut boundary", () => {
  const emoji = String.fromCodePoint(0x1f600);

  const fallback = `${"a".repeat(9)}${emoji}rest`;
  expect(fallback.length).toBe(15);
  const cut = boundedText(fallback, 10);
  expect(cut).not.toMatch(/[\uD800-\uDFFF]/u);
  expect(cut.length).toBe(9);
  expect(cut).toBe("a".repeat(9));

  const longer = `${"a".repeat(9)}${emoji}${"x".repeat(40)}`;
  expect(longer.length).toBe(51);
  const withMarker = boundedText(longer, 34);
  expect(withMarker).not.toMatch(/[\uD800-\uDFFF]/u);
  expect(withMarker).toContain("characters in all");
  expect(withMarker.length).toBeLessThanOrEqual(34);
  expect(withMarker.startsWith("a".repeat(9))).toBe(true);
});

type RigAnswer =
  | Pick<PublishResult, "kept" | "keptUntil">
  | KeyTakenResult
  | string
  | EnvoyApiError;

interface TellerRig {
  readonly teller: StallTeller;
  readonly entries: StallEvidenceRecord[];
  readonly published: PublishInput[];
  readonly warnings: { readonly message: string; readonly context?: Record<string, unknown> }[];
  readonly waits: number[];
  publishAnswer: RigAnswer;
  nextAnswers: RigAnswer[];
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
    publish?: EnvoyPublish;
    sleep?: (ms: number) => Promise<void>;
  } = {}
): TellerRig {
  const state: Omit<TellerRig, "teller"> = {
    entries: [],
    published: [],
    warnings: [],
    waits: [],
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
    if (answer instanceof EnvoyApiError) throw answer;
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
    publisher: async () => {
      await state.buildPublisher?.();
      return state.envoy ? publish : undefined;
    },
    appendEntry: (customType, data) => {
      expect(customType).toBe(STALL_WATCH_ENTRY);
      if (!state.transcriptWritable) throw new Error("the transcript is not writable");
      state.entries.push(data as StallEvidenceRecord);
    },
    log: {
      debug: () => {},
      warn: (message, context) => state.warnings.push({ message, ...(context ? { context } : {}) }),
    },
    owedBoundMs: 200,
    sleep: async (ms) => {
      state.waits.push(ms);
      await options.sleep?.(ms);
    },
  });
  return Object.assign(state, { teller });
}

function owedNaming(architect: string | undefined): LegionOwed {
  return {
    owes: true,
    work: "the implementing phase of INFRA-1274",
    ...(architect === undefined ? {} : { architect }),
  };
}

function stateGolden(): LegionState {
  const file = path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/state.json");
  return LegionStateResponse.parse(JSON.parse(readFileSync(file, "utf8")));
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
  expect(notice.topic).toBe("notifications.role.legion-legion-infra-1274-architect");
  expect(notice.message).toContain("The implementer of INFRA-1274 has a `bash` call");
  expect(notice.message).toContain('command="sleep 100000" pty=true');
  expect(JSON.parse(notice.payload as string)).toEqual(written);
  expect(notice.idempotencyKey).toBe("legion-stall:toolu_stuck");
  expect(notice).not.toHaveProperty("keep");
  expect("sourceSessionID" in notice && notice.sourceSessionID).toBe("ses_worker");
  expect(rig.asked).toEqual([
    { claimToken: "claim-token", sessionId: "ses_worker", secret: CLAIM_SECRET },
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
  await settled("the publisher's build to start", building.promise);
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
  await settled("the publisher's build to start", building.promise);
  rig.claim = claimOf({ issue: "INFRA-1275" });
  built.resolve();

  expect(await telling).toEqual({ evidenceWritten: true, ownerTold: false });
  expect(rig.published).toEqual([]);
  expect(rig.warnings.map((warning) => warning.message)).toContain(
    "legion: this session's claim changed before its owner was told"
  );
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
  expect(unnamed.published[0]?.topic).toBe("notifications.role.legion-legion-infra-1000-architect");
  const silent = tellerRig();
  silent.owed = "the daemon is unreachable";
  await silent.teller.tellOverdue(evidenceOf());
  expect(silent.published[0]?.topic).toBe("notifications.role.legion-legion-infra-1000-architect");
});

test("a phase worker on its tree's root issue tells that tree's architect too", async () => {
  const rig = tellerRig({
    session: { kind: "phase-worker", role: "tester", tree: "INFRA-1000", issue: "INFRA-1000" },
    claim: claimOf({ issue: "INFRA-1000", role: "tester" }),
  });
  rig.owed = owedNaming("legion-legion-infra-1000-architect");
  await rig.teller.tellOverdue(evidenceOf());
  expect(rig.published[0]?.topic).toBe("notifications.role.legion-legion-infra-1000-architect");
});

function rootArchitectRig(): TellerRig {
  return tellerRig({
    session: { kind: "root-architect", tree: "INFRA-1000" },
    claim: claimOf({ issue: "INFRA-1000", role: "architect", sessionID: "ses_root" }),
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
  const topic = "notifications.role.legion-legion-infra-1274-architect";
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
    session: { kind: "phase-worker", role: "architect", tree: "INFRA-1000", issue: "INFRA-1300" },
    claim: claimOf({ issue: "INFRA-1300", role: "architect", sessionID: "ses_sub" }),
  });
  rig.owed = owedNaming("legion-legion-infra-1300-architect");
  await rig.teller.tellOverdue(evidenceOf());
  expect(rig.published[0]?.topic).toBe("notifications.role.legion-legion-infra-1000-architect");

  expect(
    stallNoticeTopic({
      session: { kind: "phase-worker", role: "architect", tree: "INFRA-1000", issue: "INFRA-1000" },
      claim: claimOf({ issue: "INFRA-1000", role: "architect" }),
      project: "legion",
      owner: "legion-legion-infra-1000-architect",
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

// If this test fails because it is brittle, delete it.
test("a refused publish and a session with Envoy off leave a line in the log", async () => {
  const refused = tellerRig();
  refused.publishAnswer = 'listener returned 404 Not Found: {"reason":"unclaimed"}';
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

function senderRateLimited(retryAfterSeconds: number): EnvoyApiError {
  return refusal429({
    error:
      "Your sending is rate limited. This message was not sent. This listener lets one session " +
      `send 4 messages a minute and 2 at once. You can send it again after ${retryAfterSeconds} seconds.`,
    reason: "sender_rate_limited",
    retry_after_seconds: retryAfterSeconds,
    messages_per_minute: 4,
    burst: 2,
  });
}

function refusal429(body: Record<string, unknown>): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://listener.test/v1/messages/publish",
    status: 429,
    responseBody: JSON.stringify(body),
  });
}

function resendEnded(rig: TellerRig, ending: string): Promise<unknown> {
  return until(`the resend's last line, that ${ending}`, () =>
    rig.warnings.find((line) => line.message.includes(ending))
  );
}

const GIVEN_UP = "it was given up after 4 sends";

test("a stall notice rate limited by the listener is sent again under its key after the wait", async () => {
  const rig = tellerRig();
  rig.nextAnswers = [senderRateLimited(2)];
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await resendEnded(rig, "its owner was told");

  expect(rig.waits).toEqual([2 * SECOND]);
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
    const requests: string[] = [];
    const wait = Promise.withResolvers<void>();
    let stillOpen = true;
    const client = createEnvoyClient({
      baseUrl: "http://listener.test",
      fetch: (async (_url: unknown, init?: RequestInit) => {
        const body = JSON.parse(String(init?.body));
        requests.push(String(init?.body));
        if (requests.length === 1) return firstTry();
        const refusal = senderRateLimited(2).details;
        if (requests.length === 2) {
          return new Response(refusal.responseBody, { status: refusal.status });
        }
        return Response.json({
          event_id: "event-stall",
          source: "agent",
          source_event_id: "agent.stall",
          topic: body.topic,
          dedupe_key: "stall",
          issued_at: 1,
          payload_summary: body.message,
          trace_id: "trace-stall",
        });
      }) as unknown as typeof fetch,
    });
    const rig = tellerRig({ publish: client.publish, sleep: () => wait.promise });
    expect(await rig.teller.tellOverdue(evidenceOf(), () => stillOpen), name).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    expect(rig.waits, name).toEqual([2 * SECOND]);
    expect(requests, name).toHaveLength(2);
    stillOpen = false;
    wait.resolve();
    await resendEnded(rig, "its owner was told");
    const [request] = requests;
    expect(requests, name).toEqual([request, request, request]);
    expect(JSON.parse(String(request)).idempotency_key, name).toBe("legion-stall:toolu_stuck");
  }
});

test("a stall notice rate limited 4 times is sent 4 times and then given up", async () => {
  const rig = tellerRig();
  rig.nextAnswers = [2, 3, 5, 7].map(senderRateLimited);
  await rig.teller.tellOverdue(evidenceOf());
  await resendEnded(rig, GIVEN_UP);

  expect(rig.published).toHaveLength(4);
  for (const input of rig.published) expect(input).toEqual(rig.published[0] as PublishInput);
  expect(rig.waits).toEqual([2 * SECOND, 3 * SECOND, 5 * SECOND]);
  expect(rig.warnings.filter((line) => line.message.includes(GIVEN_UP))).toHaveLength(1);
  expect(rig.warnings.at(-1)?.message).toContain(GIVEN_UP);
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
});

test("a 429 rate limited for another reason is not sent again", async () => {
  for (const refusal of [
    refusal429({ error: "too many requests", reason: "rate_limited", retry_after_seconds: 2 }),
    refusal429({ error: "too many access tokens checked from this address" }),
  ]) {
    const rig = tellerRig();
    rig.nextAnswers = [refusal];
    expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await turn();
    expect(rig.waits).toEqual([]);
    expect(rig.published).toHaveLength(1);
    expect(rig.warnings.map((line) => line.message)).toContain(
      "legion: the owner was not told about this session's stuck tool call"
    );
  }
});

function observerWith(teller: StallTeller, clock: () => number) {
  return createStallNoticeObserver({
    now: clock,
    limits: { callBoundMs: 60 * MINUTE, callGraceMs: 5 * MINUTE },
    isIdle: () => false,
    tree: () => ({ read: true, processes: [] }),
    teller,
    log: { debug: () => {}, warn: () => {} },
  });
}

test("a second sweep of the same still-open call sends no second message", async () => {
  let clock = START;
  const rig = tellerRig({ now: () => clock });
  const observer = observerWith(rig.teller, () => clock);
  observer.callRequested({ toolName: "eval", toolCallId: "toolu_stuck", input: { code: "1" } });
  observer.executionStarted({ toolName: "eval", toolCallId: "toolu_stuck", args: { code: "1" } });

  clock += 60 * MINUTE;
  await observer.sweep();
  expect(rig.published).toEqual([]);
  clock += 1;
  await observer.sweep();
  expect(rig.published).toHaveLength(1);

  clock += 3 * MINUTE;
  await observer.sweep();
  clock += 3 * MINUTE;
  await observer.sweep();
  expect(rig.published).toHaveLength(1);
  expect(rig.entries).toHaveLength(1);

  const again = await rig.teller.tellOverdue(evidenceOf({ call: callOf({ toolName: "eval" }) }));
  expect(again).toEqual({ evidenceWritten: true, ownerTold: true });
  expect(rig.published).toHaveLength(1);
});

test("a call that ends before the bound sends nothing at all", async () => {
  let clock = START;
  const rig = tellerRig({ now: () => clock });
  const observer = observerWith(rig.teller, () => clock);
  observer.callRequested({ toolName: "bash", toolCallId: "toolu_quick", input: { timeout: 5 } });
  observer.executionStarted({ toolName: "bash", toolCallId: "toolu_quick", args: { timeout: 5 } });
  clock += 5 * MINUTE + 5 * SECOND;
  await observer.sweep();
  observer.executionEnded({ toolCallId: "toolu_quick" });
  clock += 10 * MINUTE;
  await observer.sweep();

  expect(rig.published).toEqual([]);
  expect(rig.entries).toEqual([]);
});

test("a tool result arriving while its publisher loads cancels the first stall submission", async () => {
  let clock = START;
  const rig = tellerRig({ now: () => clock });
  const building = Promise.withResolvers<void>();
  const built = Promise.withResolvers<void>();
  rig.buildPublisher = () => {
    building.resolve();
    return built.promise;
  };
  const observer = observerWith(rig.teller, () => clock);
  observer.executionStarted({ toolName: "eval", toolCallId: "toolu_done", args: {} });
  clock += 61 * MINUTE;
  const sweep = observer.sweep();
  await settled("the publisher to start loading", building.promise);
  observer.executionEnded({ toolCallId: "toolu_done" });
  built.resolve();
  await sweep;
  expect(rig.published).toEqual([]);
});
