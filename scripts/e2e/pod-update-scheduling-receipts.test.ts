import { afterEach, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";
import {
  parseSelection,
  type Receipt,
  ReceiptError,
  readReceipt,
  validateCase,
  verifyReceipts,
  writeReceipt,
} from "./pod-update-scheduling-receipts";
import { controls, evaluate } from "./pod-update-scheduling-report";

const script = join(import.meta.dir, "pod-update-scheduling-kind.sh");
const sha = "1111111111111111111111111111111111111111";
const otherSha = "2222222222222222222222222222222222222222";
const base = "b7563a8277b6f7c0f422231635dc920d5f053ce0";
const standing = "9b6ba5cb924b896dee803de008261bf209a4629a";
const headDigest = `sha256:${"a".repeat(64)}`;
const baseDigest = `sha256:${"b".repeat(64)}`;
const standingDigest = `sha256:${"c".repeat(64)}`;
const otherDigest = `sha256:${"e".repeat(64)}`;
const executableHash = "d".repeat(64);
const probe = "IMAGE-PROBE-STAND-IN runtime=*sandbox.Runtime\n";
const groups = [
  ["head-main-unanswered", "head-main", "head-unanswered"],
  ["head-records", "head-records"],
  ["head-gone", "head-gone"],
  ["head-fallback", "head-fallback"],
  ["head-restart", "head-restart"],
  ["head-nearbound", "head-nearbound"],
  ["head-noprocess", "head-noprocess"],
  ["head-unread", "head-unread"],
  ["head-split", "head-split"],
  ["head-pause", "head-pause"],
  ["base-main", "base-main"],
  ["partial-main", "partial-main"],
  ["holdgate-unread", "holdgate-unread"],
  ["standing-records", "standing-records"],
];
const directories: string[] = [];

afterEach(() => {
  for (const directory of directories.splice(0)) rmSync(directory, { recursive: true });
});

function scratch(): string {
  const directory = mkdtempSync(join(tmpdir(), "synthetic-pod-update-receipts-"));
  directories.push(directory);
  return directory;
}

function digest(body: string): string {
  return createHash("sha256").update(body).digest("hex");
}

function artifact(receipt: string, file: string, body: string) {
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, body);
  return { path: relative(dirname(receipt), file), sha256: digest(body) };
}

function testOf(id: string): string {
  if (id.endsWith("-main")) return "TestPodUpdateSchedulingLive";
  if (id.endsWith("-records")) return "TestPodUpdateSchedulingRecordsLive";
  return "TestPodUpdateSchedulingHoldsLive";
}

function revisionOf(id: string): string {
  if (id.startsWith("base-") || id.startsWith("partial-")) return base;
  return id.startsWith("standing-") ? standing : sha;
}

function digestOf(revision: string): string {
  if (revision === base) return baseDigest;
  return revision === standing ? standingDigest : headDigest;
}

function logOf(id: string): string {
  if (id.startsWith("head-")) {
    const pause = id === "head-pause" ? `DECISION-TIMES ${JSON.stringify(pauseRound())}\n` : "";
    return `${probe}${pause}\x16--- PASS: ${testOf(id)} (1.00s)\n`;
  }
  const lines = ["OBSERVATIONS-COMPLETE"];
  if (id === "holdgate-unread") {
    lines.push("ok watch-before-bound/unread", "FAIL hold-crossed/unread: synthetic");
  } else if (id === "standing-records") {
    lines.push("ok setup-margin/SCHED-40");
    lines.push("FAIL within-30s/ask/synthetic-sched-40-tester: synthetic");
    lines.push("FAIL within-30s/call/SCHED-40: synthetic");
  } else {
    lines.push("ok setup-margin/SCHED-1", "ok setup-margin/SCHED-2");
    if (id === "partial-main") lines.push("ok P-answer-margin", "ok Q-both-barriers");
    lines.push("Q-BOUND-OBSERVED");
    lines.push("FAIL ask-row/synthetic-sched-2-tester: exactly one committed ask required; got 0");
    lines.push("FAIL decided-by-deadline/SCHED-2: synthetic");
  }
  if (id === "base-main") {
    lines.push("FAIL ask-row/synthetic-sched-1-tester: exactly one committed ask required; got 0");
    lines.push("FAIL decided-before-bound/SCHED-1: synthetic");
  }
  if (["base-main", "partial-main", "standing-records"].includes(id)) {
    for (const issue of id === "standing-records" ? ["SCHED-40"] : ["SCHED-1", "SCHED-2"])
      lines.push(`ok C-turn-started/${issue}`, `ok C-turn-settled/${issue}`);
  }
  return `${probe}${lines.join("\n")}\n`;
}

function cohort(caseId: string) {
  const unanswered = caseId === "head-unanswered";
  const [arm, variant] = caseId.split("-");
  const revision = revisionOf(caseId);
  const at = (minute: number) => `2026-01-01T00:${String(minute).padStart(2, "0")}:00.000Z`;
  const issue = unanswered ? "SCHED-10" : "SCHED-2";
  const id = unanswered ? "synthetic-sched-10-tester" : "synthetic-main";
  const peer = "synthetic-sched-10-planner";
  const readyAt = at(unanswered ? 2 : 0);
  const enqueuedAt = at(unanswered ? 3 : 1);
  return {
    schema: 1,
    source: "fixture",
    synthetic: true,
    observationStarted: at(0),
    observedAt: at(unanswered ? 16 : 15),
    clockKnown: true,
    provenance: {
      arm,
      variant,
      revision,
      image: `synthetic@${digestOf(revision)}`,
      configuration: { runtime: { kubernetes: { image: `synthetic@${digestOf(revision)}` } } },
    },
    claims: [
      {
        id,
        issue,
        role: "tester",
        claim: id,
        session: id,
        state: "ready",
        pod: id,
        round: id,
        openedAt: at(0),
        lastReady: readyAt,
        effectiveBound: at(10),
        snapshotAt: readyAt,
        selectedBeforeEvents: true,
        eligibilityKnown: true,
        clockKnown: true,
        eligible: true,
        ...(unanswered ? { replacementHeldByOtherClaim: peer } : {}),
        enqueues: [
          {
            claim: id,
            session: id,
            round: id,
            enqueuedAt,
            roundOpenedAt: at(0),
            lastReady: readyAt,
            rowAt: enqueuedAt,
            rowId: id,
          },
        ],
        publications: [{ at: enqueuedAt, topic: `notifications.role.${id}`, round: id }],
      },
    ],
    rounds: [
      {
        id: `${id}-round`,
        issue,
        round: id,
        openedAt: at(0),
        effectiveBound: at(10),
        selectedBeforeEvents: true,
        holdKnown: true,
        clockKnown: true,
        holds: [],
        dueAtBound: true,
        ...(unanswered ? { onlyUnansweredHold: true } : {}),
        decisions: [{ decidedAt: at(11), effectiveBound: at(10) }],
        completions: [{ at: at(13), evidence: "synthetic completion" }],
        launches: [],
      },
    ],
    snapshots: unanswered
      ? [
          {
            at: at(2),
            issue,
            claim: id,
            role: "tester",
            session: id,
            pod: id,
            round: id,
            state: "ready",
            lastReady: readyAt,
            answeredAt: null,
          },
          {
            at: at(4),
            issue,
            claim: id,
            role: "tester",
            session: id,
            pod: id,
            round: id,
            state: "ready",
            lastReady: readyAt,
            answeredAt: at(4),
            lastTurnStart: at(2),
            lastTurnEnd: at(4),
            activityAt: at(4),
            backgroundRunning: false,
          },
          {
            at: at(4),
            issue,
            claim: peer,
            role: "planner",
            session: peer,
            pod: id,
            round: id,
            state: "ready",
            lastReady: at(0),
            answeredAt: null,
            lastTurnStart: at(0),
            lastTurnEnd: at(1),
            activityAt: at(1),
            backgroundRunning: false,
          },
          {
            at: at(3),
            issue,
            claim: id,
            role: "tester",
            session: id,
            pod: id,
            round: id,
            state: "working",
            lastReady: readyAt,
            answeredAt: null,
            lastTurnStart: at(2),
            lastTurnEnd: "0001-01-01T00:00:00Z",
          },
        ]
      : [],
    slowSteps: [
      {
        step: "synthetic-orphans",
        startedAt: at(0),
        endedAt: at(14),
        seconds: 840,
        sharedSweep: true,
      },
    ],
  };
}

function combine<
  T extends { claims: unknown[]; rounds: unknown[]; snapshots: unknown[]; observedAt: string },
>(main: T, unanswered: T): T {
  return {
    ...main,
    claims: [...main.claims, ...unanswered.claims],
    rounds: [...main.rounds, ...unanswered.rounds],
    snapshots: [...main.snapshots, ...unanswered.snapshots],
    observedAt: unanswered.observedAt,
  };
}

test("U's pre-answer C stays eligible after its later answer while B alone holds replacement", () => {
  const input = combine(cohort("head-main"), cohort("head-unanswered"));
  const original = structuredClone(input);
  const c = input.claims[1];
  const round = input.rounds[1];
  expect(evaluate(input).cases.find((row) => row.id === c.id)?.status).toBe("pass");
  expect(input).toEqual(original);

  c.enqueues = [];
  c.publications = [];
  const report = evaluate(input);
  expect(report.verdict).toBe("fail");
  expect(report.findings).toContainEqual({
    id: c.id,
    kind: "missing-ask",
    detail: expect.any(String),
  });
  expect(report.cases.find((row) => row.id === round.id)?.status).toBe("pass");
});

test("report controls require U's independently captured settlement snapshots", () => {
  const input = combine(cohort("head-main"), cohort("head-unanswered"));
  input.snapshots = [];
  expect(() => controls(input)).toThrow();
});

test("U's unanswered peer prevents an early decision, not C's ask", () => {
  const input = combine(cohort("head-main"), cohort("head-unanswered"));
  const round = input.rounds[1];
  round.decisions[0].decidedAt = "2026-01-01T00:09:59.000Z";
  const report = evaluate(input);
  expect(report.verdict).toBe("fail");
  expect(report.findings.some((row) => row.id === round.id && row.kind === "early-decision")).toBe(
    true
  );
  expect(report.cases.find((row) => row.id === input.claims[1].id)?.status).toBe("pass");
});

for (const [field, target] of [
  ["lastReady", "claim"],
  ["effectiveBound", "round"],
] as const) {
  test(`missing U ${field} evidence is inconclusive, never a pass`, () => {
    const input = combine(cohort("head-main"), cohort("head-unanswered"));
    const row = target === "claim" ? input.claims[1] : input.rounds[1];
    Reflect.deleteProperty(row, field);
    const report = evaluate(input);
    expect(report.verdict).toBe("inconclusive");
    expect(report.cases.find((result) => result.id === row.id)?.status).toBe("inconclusive");
  });
}

test("U's later completion cannot excuse a missing due decision or delay a timely one", () => {
  const input = combine(cohort("head-main"), cohort("head-unanswered"));
  const round = input.rounds[1];
  round.completions[0].at = "2026-01-01T00:18:00.000Z";
  expect(evaluate(input).cases.find((row) => row.id === round.id)?.status).toBe("pass");
  round.decisions = [];
  const report = evaluate(input);
  expect(report.verdict).toBe("fail");
  expect(
    report.findings.some((row) => row.id === round.id && row.kind === "missing-decision")
  ).toBe(true);
});

for (const [field, value] of [
  ["session", "another-session"],
  ["round", "another-round"],
  ["claim", "synthetic-sched-10-planner"],
] as const) {
  test(`U C cannot use an enqueue for another ${field}`, () => {
    const input = combine(cohort("head-main"), cohort("head-unanswered"));
    const c = input.claims[1];
    c.enqueues[0][field] = value;
    const report = evaluate(input);
    expect(report.verdict).toBe("fail");
    expect(report.findings.some((row) => row.id === c.id && row.kind === "missing-ask")).toBe(true);
  });
}

for (const field of ["roundOpenedAt", "lastReady"] as const) {
  test(`U C's enqueue ${field} must match its independent snapshot`, () => {
    const input = combine(cohort("head-main"), cohort("head-unanswered"));
    const c = input.claims[1];
    c.enqueues[0][field] = "2026-01-01T00:01:00.000Z";
    const report = evaluate(input);
    expect(report.verdict).toBe("inconclusive");
    expect(report.findings.some((row) => row.id === c.id && row.kind === "unknown-enqueue")).toBe(
      true
    );
  });
}

test("U's later answered state cannot replace its independently selected eligibility", () => {
  const input = combine(cohort("head-main"), cohort("head-unanswered"));
  const c = input.claims[1];
  Object.assign(c, { alreadyAnswered: true });
  const report = evaluate(input);
  expect(report.verdict).toBe("inconclusive");
  expect(report.cases.find((row) => row.id === c.id)?.status).toBe("inconclusive");
});

for (const missing of [
  "C answer",
  "C settlement",
  "B unanswered",
  "sole hold",
  "pre-answer selection",
]) {
  test(`report controls require U's ${missing} evidence`, () => {
    const input = combine(cohort("head-main"), cohort("head-unanswered"));
    if (missing === "C answer") input.snapshots[1].answeredAt = null;
    if (missing === "C settlement") input.snapshots[1].backgroundRunning = true;
    if (missing === "B unanswered") input.snapshots[2].answeredAt = "2026-01-01T00:04:00.000Z";
    if (missing === "sole hold") input.rounds[1].onlyUnansweredHold = false;
    if (missing === "pre-answer selection")
      Object.assign(input.claims[1], { alreadyAnswered: true });
    expect(() => controls(input)).toThrow();
  });
}

for (const [name, index, field, value] of [
  ["missing working observation", 3, "state", "ready"],
  ["zero turn start", 1, "lastTurnStart", "0001-01-01T00:00:00Z"],
  ["zero turn end", 1, "lastTurnEnd", "0001-01-01T00:00:00Z"],
  ["another completed turn", 1, "lastTurnStart", "2026-01-01T00:03:00Z"],
  ["end before start", 1, "lastTurnEnd", "2026-01-01T00:01:00Z"],
  ["report before end", 1, "activityAt", "2026-01-01T00:03:00Z"],
  ["working observation after answer", 3, "at", "2026-01-01T00:05:00Z"],
  ["working observation in another pod", 3, "pod", "another-pod"],
] as const) {
  test(`report controls and receipts refuse U C's ${name}`, () => {
    const input = combine(cohort("head-main"), cohort("head-unanswered"));
    expect(controls(input)).toHaveLength(4);
    Reflect.set(input.snapshots[index], field, value);
    expect(() => controls(input)).toThrow("turn");
    const { directory, receipts } = evidence();
    const file = receipts[0];
    editReceipt(file, (receipt) => {
      const unanswered = cohort("head-unanswered");
      Reflect.set(unanswered.snapshots[index], field, value);
      const combined = combine(cohort("head-main"), unanswered);
      replaceArtifact(file, receipt.cases[1].artifacts.cohort, JSON.stringify(unanswered));
      const report = reportOf(receipt);
      report.unansweredCohort = receipt.cases[1].artifacts.cohort;
      replaceArtifact(file, report.combinedCohort, JSON.stringify(combined));
    });
    expect(() => verifyReceipts(sha, receipts)).toThrow("report-evidence");
    rmSync(file);
    expect(() =>
      writeReceipt(directory, "head-main-unanswered", sha, {
        head: `synthetic@${headDigest}`,
      })
    ).toThrow();
    expect(existsSync(file)).toBe(false);
  });
}

type PauseObservation = {
  claim: string;
  session: string;
  pod: string;
  generation: number;
  incarnation: string;
  state: string;
  round: string;
  openedAt: string;
  lastTurnStart: string;
  lastTurnEnd: string;
  active: boolean;
  awaitingPod: boolean;
  stage: string;
  startedAt: string;
  claimReadAt: string;
  at: string;
};

type PauseFixture = {
  id: string;
  issue: string;
  round: string;
  openedAt: string;
  effectiveBound: string;
  pauseStartedAt: string;
  resumeStartedAt: string;
  resumedAt: string;
  decisionOrigin: string;
  lastHoldClearedAt: string;
  pauseClearance?: { lastHeldAt?: string; firstClearAt: string; source: string };
  dueAtBound: boolean;
  selectedBeforeEvents: boolean;
  holdKnown: boolean;
  clockKnown: boolean;
  launches: unknown[];
  holds: { kind: string; startedAt: string; endedAt: string; evidence: string }[];
  decisions: {
    decidedAt: string;
    roundOpenedAt: string;
    effectiveBound: string;
    unanswered: { claim: string; session: string; state: string }[];
  }[];
  completions: unknown[];
  activeTurnObservations: PauseObservation[];
};

function pauseRound(): PauseFixture {
  const at = (minute: number, second = 0) =>
    `2026-01-01T00:${String(minute).padStart(2, "0")}:${String(second).padStart(2, "0")}.000Z`;
  const witness = {
    claim: "synthetic-sched-10-implementer",
    session: "pause-session",
    pod: "pause-pod",
    generation: 1,
    incarnation: "pause-process",
    state: "working",
    round: "pod:pause-pod",
    openedAt: at(0, 1),
    lastTurnStart: at(1),
    lastTurnEnd: "0001-01-01T00:00:00Z",
    active: true,
    awaitingPod: false,
  };
  return {
    id: "pod:pause-pod",
    issue: "SCHED-10",
    round: "pod:pause-pod",
    openedAt: at(0),
    effectiveBound: at(10),
    pauseStartedAt: at(3),
    resumeStartedAt: at(12),
    resumedAt: at(12, 10),
    lastHoldClearedAt: at(12, 1),
    pauseClearance: { lastHeldAt: at(12, 1), firstClearAt: at(12, 2), source: "pause-gate" },
    decisionOrigin: "scheduler",
    dueAtBound: true,
    selectedBeforeEvents: true,
    holdKnown: true,
    clockKnown: true,
    launches: [],
    holds: [
      { kind: "pause", startedAt: at(3), endedAt: at(12, 2), evidence: "direct gate observations" },
    ],
    decisions: [
      {
        decidedAt: at(13),
        roundOpenedAt: at(0),
        effectiveBound: at(10),
        unanswered: [{ claim: witness.claim, session: witness.session, state: "working" }],
      },
    ],
    completions: [],
    activeTurnObservations: [
      { ...witness, stage: "before-pause", startedAt: at(2), claimReadAt: at(2, 1), at: at(2, 1) },
      { ...witness, stage: "paused", startedAt: at(11), claimReadAt: at(11, 1), at: at(11, 1) },
      {
        ...witness,
        stage: "after-resume",
        startedAt: at(12, 3),
        claimReadAt: at(12, 4),
        at: at(12, 4),
      },
    ],
  };
}

function pauseCohort(row = pauseRound()) {
  const witness = row.activeTurnObservations[0];
  const claims = [
    {
      claim: "synthetic-sched-10-planner",
      session: "pause-planner",
      role: "planner",
      state: "ready",
    },
    { claim: witness.claim, session: witness.session, role: "implementer", state: "working" },
  ].map((member) => ({
    ...member,
    id: `${member.claim}/${member.session}`,
    issue: row.issue,
    pod: witness.pod,
    round: row.round,
    openedAt: row.openedAt,
    lastReady: row.openedAt,
    effectiveBound: row.effectiveBound,
    snapshotAt: row.openedAt,
    selectedBeforeEvents: true,
    eligibilityKnown: true,
    clockKnown: true,
    eligible: true,
    enqueues: [
      {
        claim: member.claim,
        session: member.session,
        round: row.round,
        enqueuedAt: "2026-01-01T00:01:00.000Z",
        rowAt: "2026-01-01T00:01:00.000Z",
        rowId: member.claim,
        roundOpenedAt: row.openedAt,
        lastReady: row.openedAt,
      },
    ],
    publications: [
      {
        at: "2026-01-01T00:01:00.000Z",
        topic: `notifications.role.${member.claim}`,
        round: row.round,
      },
    ],
  }));
  return {
    schema: 1,
    source: "fixture",
    synthetic: true,
    clockKnown: true,
    observationStarted: row.openedAt,
    observedAt: "2026-01-01T00:15:00.000Z",
    provenance: {
      arm: "head",
      variant: "pause",
      revision: sha,
      image: `synthetic@${headDigest}`,
      configuration: { runtime: { kubernetes: { image: `synthetic@${headDigest}` } } },
    },
    claims,
    rounds: [row],
    slowSteps: [],
    snapshots: [
      {
        ...claims[0],
        at: witness.at,
        openedAt: row.openedAt,
        answeredAt: "2026-01-01T00:01:00.000Z",
        lastTurnStart: row.openedAt,
        lastTurnEnd: "2026-01-01T00:01:00.000Z",
        activityAt: "2026-01-01T00:01:00.000Z",
        backgroundRunning: false,
      },
      ...row.activeTurnObservations.map((entry) => ({ ...entry, issue: row.issue })),
    ],
  };
}

test("pause evidence accepts distinct round and member opening timestamps", () => {
  const row = pauseRound();
  const captured = pauseCohort(row);
  expect(evaluate(captured).cases.find((result) => result.type === "decision")?.status).toBe(
    "pass"
  );
  const { directory, receipts } = evidence();
  verifyReceipts(sha, receipts);
  rmSync(receipts[9]);
  expect(writeReceipt(directory, "head-pause", sha, { head: `synthetic@${headDigest}` })).toBe(
    receipts[9]
  );
  verifyReceipts(sha, receipts);
});

test("pause evidence permits a member opening equal to the earliest round opening", () => {
  const row = pauseRound();
  for (const entry of row.activeTurnObservations) entry.openedAt = row.openedAt;
  expect(
    evaluate(pauseCohort(row)).cases.find((result) => result.type === "decision")?.status
  ).toBe("pass");
  expect(
    validateCase(
      { id: "head-pause", arm: "head", test: testOf("head-pause") },
      0,
      `${probe}DECISION-TIMES ${JSON.stringify(row)}\n--- PASS: ${testOf("head-pause")} (1.00s)\n`
    )
  ).toEqual([]);
});

for (const [name, change] of [
  [
    "no independent post-resume witness",
    (row) => {
      row.activeTurnObservations.pop();
    },
  ],
  [
    "inactive post-resume witness",
    (row) => {
      row.activeTurnObservations[2].active = false;
    },
  ],
  [
    "changed post-resume member opening",
    (row) => {
      row.activeTurnObservations[2].openedAt = row.openedAt;
    },
  ],
  [
    "member opening before the round",
    (row) => {
      for (const entry of row.activeTurnObservations) entry.openedAt = "2025-12-31T23:59:59Z";
    },
  ],
  [
    "decision using B's later opening",
    (row) => {
      row.decisions[0].roundOpenedAt = row.activeTurnObservations[0].openedAt;
    },
  ],
  [
    "decision using a later bound",
    (row) => {
      row.decisions[0].effectiveBound = "2026-01-01T00:10:01.000Z";
    },
  ],
  [
    "another post-resume turn",
    (row) => {
      row.activeTurnObservations[2].lastTurnStart = "2026-01-01T00:12:03Z";
    },
  ],
  [
    "missing claim-read timestamp",
    (row) => {
      Reflect.deleteProperty(row.activeTurnObservations[2], "claimReadAt");
    },
  ],
  [
    "malformed claim-read timestamp",
    (row) => {
      row.activeTurnObservations[2].claimReadAt = "not-a-timestamp";
    },
  ],
  [
    "claim read before observation start",
    (row) => {
      row.activeTurnObservations[2].claimReadAt = "2026-01-01T00:12:02Z";
    },
  ],
  [
    "claim read after probe completion",
    (row) => {
      row.activeTurnObservations[2].claimReadAt = "2026-01-01T00:12:05Z";
    },
  ],
  ...(
    [
      "claim",
      "session",
      "pod",
      "generation",
      "incarnation",
      "round",
      "openedAt",
      "lastTurnStart",
    ] as const
  ).flatMap((field): [string, (row: PauseFixture) => void][] =>
    ["before matching sample", "after matching sample"].map((order) => [
      `contradictory ${field} ${order}`,
      (row) => {
        const changed = {
          ...row.activeTurnObservations[2],
          startedAt: "2026-01-01T00:12:30Z",
          claimReadAt: "2026-01-01T00:12:31Z",
          at: "2026-01-01T00:12:31Z",
        };
        if (field === "generation") changed.generation = 2;
        else if (field === "openedAt") changed.openedAt = row.openedAt;
        else if (field === "lastTurnStart") changed.lastTurnStart = "2026-01-01T00:12:20Z";
        else changed[field] = `another-${field}`;
        row.activeTurnObservations.splice(order === "before matching sample" ? 2 : 3, 0, changed);
      },
    ])
  ),
  [
    "idle decision state",
    (row) => {
      row.decisions[0].unanswered[0].state = "idle";
    },
  ],
  [
    "another decision session",
    (row) => {
      row.decisions[0].unanswered[0].session = "another-session";
    },
  ],
  [
    "observed turn end before decision",
    (row) => {
      row.activeTurnObservations.push({
        ...row.activeTurnObservations[2],
        active: false,
        state: "ready",
        startedAt: "2026-01-01T00:13:01Z",
        claimReadAt: "2026-01-01T00:13:02Z",
        at: "2026-01-01T00:13:02Z",
        lastTurnEnd: "2026-01-01T00:12:59Z",
      });
    },
  ],
  [
    "missing clearance observations",
    (row) => {
      delete row.pauseClearance;
    },
  ],
  [
    "clearance inferred from response",
    (row) => {
      if (row.pauseClearance) row.pauseClearance.source = "http-response";
    },
  ],
  [
    "decision before certain clearance",
    (row) => {
      row.decisions[0].decidedAt = "2026-01-01T00:12:01.500Z";
    },
  ],
  [
    "decision inside ambiguous clearance bracket",
    (row) => {
      if (row.pauseClearance) row.pauseClearance.firstClearAt = "2026-01-01T00:13:01Z";
    },
  ],
  [
    "response-extended deadline",
    (row) => {
      row.decisions[0].decidedAt = "2026-01-01T00:14:05Z";
    },
  ],
  [
    "missing clearance lower bound",
    (row) => {
      if (row.pauseClearance) delete row.pauseClearance.lastHeldAt;
    },
  ],
] satisfies [string, (row: PauseFixture) => void][]) {
  test(`pause report and receipts refuse ${name}`, () => {
    const row = pauseRound();
    expect(
      evaluate(pauseCohort(row)).cases.find((result) => result.type === "decision")?.status
    ).toBe("pass");
    change(row);
    const report = evaluate(pauseCohort(row));
    expect(report.verdict).toBe("fail");
    expect(report.findings.some((finding) => finding.kind === "pause-proof")).toBe(true);
    const entry = { id: "head-pause", arm: "head", test: testOf("head-pause") };
    expect(validateCase(entry, 0, logOf("head-pause"))).toEqual([]);
    const invalid = `${probe}DECISION-TIMES ${JSON.stringify(row)}\n--- PASS: ${entry.test} (1.00s)\n`;
    expect(validateCase(entry, 0, invalid).map(({ kind }) => kind)).toContain("case-pause");
    const { directory, receipts } = evidence();
    const file = receipts[9];
    editReceipt(file, (receipt) => {
      replaceArtifact(file, receipt.cases[0].artifacts.driverLog, invalid);
      replaceArtifact(file, receipt.cases[0].artifacts.cohort, JSON.stringify(pauseCohort(row)));
    });
    expect(() => verifyReceipts(sha, receipts)).toThrow("case-pause");
    rmSync(file);
    expect(() =>
      writeReceipt(directory, "head-pause", sha, {
        head: `synthetic@${headDigest}`,
      })
    ).toThrow("case-pause");
    expect(existsSync(file)).toBe(false);
  });
}

test("pause evidence permits the witnessed turn to end after a valid replacement decision", () => {
  const row = pauseRound();
  row.activeTurnObservations.push({
    ...row.activeTurnObservations[2],
    active: false,
    state: "queued",
    startedAt: "2026-01-01T00:13:01Z",
    claimReadAt: "2026-01-01T00:13:02Z",
    at: "2026-01-01T00:13:02Z",
    lastTurnEnd: "2026-01-01T00:13:01Z",
  });
  expect(
    validateCase(
      { id: "head-pause", arm: "head", test: testOf("head-pause") },
      0,
      `${probe}DECISION-TIMES ${JSON.stringify(row)}\n--- PASS: ${testOf("head-pause")} (1.00s)\n`
    )
  ).toEqual([]);
  expect(
    evaluate(pauseCohort(row)).cases.find((result) => result.type === "decision")?.status
  ).toBe("pass");
  const { directory, receipts } = evidence();
  const file = receipts[9];
  editReceipt(file, (receipt) => {
    replaceArtifact(
      file,
      receipt.cases[0].artifacts.driverLog,
      `${probe}DECISION-TIMES ${JSON.stringify(row)}\n--- PASS: ${testOf("head-pause")} (1.00s)\n`
    );
    replaceArtifact(file, receipt.cases[0].artifacts.cohort, JSON.stringify(pauseCohort(row)));
  });
  verifyReceipts(sha, receipts);
  rmSync(file);
  expect(writeReceipt(directory, "head-pause", sha, { head: `synthetic@${headDigest}` })).toBe(
    file
  );
});

test("pause evidence accepts a slow active observation after an earlier timely decision", () => {
  const row = pauseRound();
  row.activeTurnObservations[2].at = "2026-01-01T00:14:02Z";
  expect(
    evaluate(pauseCohort(row)).cases.find((result) => result.type === "decision")?.status
  ).toBe("pass");
  expect(
    validateCase(
      { id: "head-pause", arm: "head", test: testOf("head-pause") },
      0,
      `${probe}DECISION-TIMES ${JSON.stringify(row)}\n--- PASS: ${testOf("head-pause")} (1.00s)\n`
    )
  ).toEqual([]);
  const { directory, receipts } = evidence();
  const file = receipts[9];
  editReceipt(file, (receipt) => {
    replaceArtifact(
      file,
      receipt.cases[0].artifacts.driverLog,
      `${probe}DECISION-TIMES ${JSON.stringify(row)}\n--- PASS: ${testOf("head-pause")} (1.00s)\n`
    );
    replaceArtifact(file, receipt.cases[0].artifacts.cohort, JSON.stringify(pauseCohort(row)));
  });
  verifyReceipts(sha, receipts);
  rmSync(file);
  expect(writeReceipt(directory, "head-pause", sha, { head: `synthetic@${headDigest}` })).toBe(
    file
  );
});

for (const [name, change] of [
  [
    "a matching predecision claim read with a postdecision inactive probe",
    (entry: PauseObservation) => {
      entry.active = false;
      entry.startedAt = "2026-01-01T00:12:30Z";
      entry.claimReadAt = "2026-01-01T00:12:31Z";
    },
  ],
  [
    "a changed postdecision claim read from an earlier observation start",
    (entry: PauseObservation) => {
      entry.active = false;
      entry.openedAt = "2026-01-01T00:00:00.000Z";
      entry.startedAt = "2026-01-01T00:12:30Z";
      entry.claimReadAt = "2026-01-01T00:13:01Z";
    },
  ],
] as const) {
  test(`pause evidence accepts ${name}`, () => {
    const row = pauseRound();
    const entry = {
      ...row.activeTurnObservations[2],
      at: "2026-01-01T00:14:02Z",
    };
    change(entry);
    row.activeTurnObservations.push(entry);
    expect(
      evaluate(pauseCohort(row)).cases.find((result) => result.type === "decision")?.status
    ).toBe("pass");
    const log = `${probe}DECISION-TIMES ${JSON.stringify(row)}\n--- PASS: ${testOf("head-pause")} (1.00s)\n`;
    expect(
      validateCase({ id: "head-pause", arm: "head", test: testOf("head-pause") }, 0, log)
    ).toEqual([]);
    const { directory, receipts } = evidence();
    const file = receipts[9];
    editReceipt(file, (receipt) => {
      replaceArtifact(file, receipt.cases[0].artifacts.driverLog, log);
      replaceArtifact(file, receipt.cases[0].artifacts.cohort, JSON.stringify(pauseCohort(row)));
    });
    verifyReceipts(sha, receipts);
    rmSync(file);
    expect(writeReceipt(directory, "head-pause", sha, { head: `synthetic@${headDigest}` })).toBe(
      file
    );
    verifyReceipts(sha, receipts);
  });
}

for (const [completion, at] of [
  ["after decision", "2026-01-01T00:13:01Z"],
  ["after deadline", "2026-01-01T00:14:02Z"],
] as const) {
  for (const consumer of ["report", "driver validator", "receipt writer", "receipt verifier"]) {
    test(`pause ${consumer} refuses predecision changed member opening when probe completes ${completion}`, () => {
      const row = pauseRound();
      row.activeTurnObservations.push({
        ...row.activeTurnObservations[2],
        openedAt: row.openedAt,
        active: false,
        startedAt: "2026-01-01T00:12:30Z",
        claimReadAt: "2026-01-01T00:12:31Z",
        at,
      });
      if (consumer === "report") {
        const report = evaluate(pauseCohort(row));
        expect(report.verdict).toBe("fail");
        expect(report.findings.some((finding) => finding.kind === "pause-proof")).toBe(true);
        return;
      }
      const entry = { id: "head-pause", arm: "head", test: testOf("head-pause") };
      const invalid = `${probe}DECISION-TIMES ${JSON.stringify(row)}\n--- PASS: ${entry.test} (1.00s)\n`;
      if (consumer === "driver validator") {
        expect(validateCase(entry, 0, invalid).map(({ kind }) => kind)).toContain("case-pause");
        return;
      }
      const { directory, receipts } = evidence();
      const file = receipts[9];
      editReceipt(file, (receipt) => {
        replaceArtifact(file, receipt.cases[0].artifacts.driverLog, invalid);
        replaceArtifact(file, receipt.cases[0].artifacts.cohort, JSON.stringify(pauseCohort(row)));
      });
      if (consumer === "receipt verifier") {
        expect(() => verifyReceipts(sha, receipts)).toThrow("case-pause");
        return;
      }
      rmSync(file);
      expect(() =>
        writeReceipt(directory, "head-pause", sha, {
          head: `synthetic@${headDigest}`,
        })
      ).toThrow("case-pause");
      expect(existsSync(file)).toBe(false);
    });
  }
}

test("the report CLI evaluates captured U evidence and refuses a missing ask or unknown readiness", () => {
  const directory = scratch();
  const file = join(directory, "cohort.json");
  const input = combine(cohort("head-main"), cohort("head-unanswered"));
  const command = join(import.meta.dir, "pod-update-scheduling-report.ts");
  writeFileSync(file, JSON.stringify(input));
  const passed = Bun.spawnSync([process.execPath, command, "report", file]);
  expect(passed.exitCode).toBe(0);
  expect(passed.stderr.toString()).toBe("");
  const controlled = Bun.spawnSync([process.execPath, command, "controls", file]);
  expect(controlled.exitCode).toBe(0);
  expect(controlled.stderr.toString()).toBe("");

  const c = input.claims[1];
  c.enqueues = [];
  c.publications = [];
  writeFileSync(file, JSON.stringify(input));
  const failed = Bun.spawnSync([process.execPath, command, "report", file]);
  expect(failed.exitCode).toBe(1);
  const output = failed.stdout.toString().split("\npod update scheduling report:")[0];
  expect(JSON.parse(output).findings).toContainEqual({
    id: c.id,
    kind: "missing-ask",
    detail: expect.any(String),
  });
  Reflect.deleteProperty(c, "lastReady");
  writeFileSync(file, JSON.stringify(input));
  const unknown = Bun.spawnSync([process.execPath, command, "report", file]);
  expect(unknown.exitCode).toBe(2);
  writeFileSync(file, "{");
  const malformed = Bun.spawnSync([process.execPath, command, "report", file]);
  expect(malformed.exitCode).toBe(1);
  expect(malformed.stderr.toString()).not.toBe("");
});

function evidence() {
  const directory = scratch();
  const receipts = groups.map(([group, ...ids]) => {
    const file = join(directory, group, "receipt.json");
    const receipt: Receipt = {
      schema: 1,
      group,
      testedSha: sha,
      baseSha: base,
      standingSha: standing,
      images: [...new Set([sha, ...ids.map(revisionOf)])].map((revision) => {
        const name =
          revision === sha
            ? "worker-image-version.txt"
            : `worker-image-version-${revision.slice(0, 12)}.txt`;
        return {
          revision,
          digest: digestOf(revision),
          version: artifact(
            file,
            join(directory, name),
            `legion synthetic commit ${revision}\nsynthetic\n`
          ),
        };
      }),
      cases: ids.map((id) => {
        const keep = (name: string, body: string) =>
          artifact(file, join(directory, id, name), body);
        const exitStatus = id.startsWith("head-") ? 0 : 1;
        return {
          id,
          test: testOf(id),
          armRevision: revisionOf(id),
          driverImageDigest: headDigest,
          armImageDigest: digestOf(revisionOf(id)),
          driverExecutableSha256: executableHash,
          exitStatus,
          artifacts: {
            driverLog: keep("driver.log", logOf(id)),
            exitStatus: keep("driver.status", `${exitStatus}\n`),
            driverExecutableHash: keep("driver-executable.sha256", `${executableHash}\n`),
            daemonLog: keep("daemon.jsonl", '{"synthetic":true}\n'),
            podsLog: keep("pods.log", "synthetic pod logs\n"),
            cohort: keep(
              "cohort.json",
              `${JSON.stringify(id === "head-pause" ? pauseCohort() : cohort(id))}\n`
            ),
          },
        };
      }),
    };
    if (group === "head-main-unanswered") {
      const combined = combine(cohort("head-main"), cohort("head-unanswered"));
      const report = evaluate(combined);
      expect(report.verdict).toBe("pass");
      receipt.report = {
        mainCohort: receipt.cases[0].artifacts.cohort,
        unansweredCohort: receipt.cases[1].artifacts.cohort,
        combinedCohort: artifact(
          file,
          join(directory, "cohort.json"),
          `${JSON.stringify(combined)}\n`
        ),
        reportOutput: artifact(
          file,
          join(directory, "report.log"),
          `${JSON.stringify(report, null, 2)}\npod update scheduling report: PASS — ${report.reason}\n`
        ),
        controlsOutput: artifact(
          file,
          join(directory, "report-controls.log"),
          `${controls(combined).join("\n")}\npod update scheduling report controls: PASS\n`
        ),
      };
    }
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, JSON.stringify(receipt));
    return file;
  });
  return { directory, receipts };
}

function editReceipt(file: string, change: (receipt: Receipt) => void): void {
  const receipt = readReceipt(file);
  change(receipt);
  writeFileSync(file, JSON.stringify(receipt));
}

function replaceArtifact(
  file: string,
  entry: { path: string; sha256: string },
  body: string
): void {
  writeFileSync(join(dirname(file), entry.path), body);
  entry.sha256 = digest(body);
}

function reportOf(receipt: Receipt) {
  if (!receipt.report) throw new Error("the synthetic receipt holds no report");
  return receipt.report;
}

for (const [name, change] of [
  [
    "missing round",
    (captured) => {
      captured.rounds = [];
    },
  ],
  [
    "another issue's round",
    (captured) => {
      captured.rounds[0].issue = "SCHED-2";
    },
  ],
  [
    "contradictory member opening",
    (captured) => {
      captured.rounds[0].activeTurnObservations[2].openedAt = captured.rounds[0].openedAt;
    },
  ],
  [
    "different valid decision time",
    (captured) => {
      captured.rounds[0].decisions[0].decidedAt = "2026-01-01T00:13:01.000Z";
    },
  ],
  [
    "duplicated round",
    (captured) => {
      captured.rounds.push(structuredClone(captured.rounds[0]));
    },
  ],
] satisfies [string, (captured: { rounds: PauseFixture[] }) => void][]) {
  test(`pause receipts reject ${name} despite a valid driver log and updated cohort hash`, () => {
    const { directory, receipts } = evidence();
    verifyReceipts(sha, receipts);
    const file = receipts[9];
    const captured = pauseCohort();
    change(captured);
    editReceipt(file, (receipt) => {
      replaceArtifact(file, receipt.cases[0].artifacts.cohort, JSON.stringify(captured));
    });
    expect(() => verifyReceipts(sha, receipts)).toThrow("cohort-pause");
    rmSync(file);
    expect(() =>
      writeReceipt(directory, "head-pause", sha, {
        head: `synthetic@${headDigest}`,
      })
    ).toThrow("cohort-pause");
    expect(existsSync(file)).toBe(false);
  });
}

type Refusal = { name: string; kind: string; at?: number; change: (paths: string[]) => void };

const refusals: Refusal[] = [
  {
    name: "a missing group",
    kind: "group-missing",
    change: (paths) => {
      paths.pop();
    },
  },
  {
    name: "a group given twice",
    kind: "group-duplicate",
    at: 0,
    change: (paths) => {
      paths.push(paths[0]);
    },
  },
  {
    name: "an unknown group",
    kind: "group-unknown",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.group = "unknown";
      }),
  },
  {
    name: "an inherited object name as a group",
    kind: "group-unknown",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.group = "toString";
      }),
  },
  {
    name: "a right case in the wrong group",
    kind: "group-cases",
    at: 1,
    change: (paths) => {
      const [gone] = readReceipt(paths[2]).cases;
      editReceipt(paths[1], (receipt) => {
        receipt.cases = [gone];
      });
    },
  },
  {
    name: "a duplicate case",
    kind: "group-cases",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.cases.push(receipt.cases[0]);
      }),
  },
  {
    name: "a missing case",
    kind: "group-cases",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.cases = [];
      }),
  },
  {
    name: "an unknown case",
    kind: "group-cases",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.cases[0].id = "unknown";
      }),
  },
  {
    name: "another tested SHA",
    kind: "tested-sha",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.testedSha = otherSha;
      }),
  },
  {
    name: "another control pin",
    kind: "control-pin",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.baseSha = otherSha;
      }),
  },
  {
    name: "another head image digest",
    kind: "image-digest",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.images[0].digest = otherDigest;
        receipt.cases[0].driverImageDigest = otherDigest;
        receipt.cases[0].armImageDigest = otherDigest;
      }),
  },
  {
    name: "a version file naming another revision",
    kind: "image-version",
    at: 10,
    change: (paths) =>
      editReceipt(paths[10], (receipt) => {
        receipt.images[1].version = receipt.images[0].version;
      }),
  },
  {
    name: "a control with a setup-only log",
    kind: "case-boundary",
    at: 10,
    change: (paths) =>
      editReceipt(paths[10], (receipt) => {
        const { driverLog } = receipt.cases[0].artifacts;
        replaceArtifact(paths[10], driverLog, `${probe}setup failed\n`);
      }),
  },
  {
    name: "a head log with no PASS line",
    kind: "case-pass",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        replaceArtifact(paths[1], receipt.cases[0].artifacts.driverLog, `${probe}PASS\n`);
      }),
  },
  {
    name: "a changed exit status",
    kind: "case-status",
    at: 10,
    change: (paths) =>
      editReceipt(paths[10], (receipt) => {
        receipt.cases[0].exitStatus = 2;
      }),
  },
  {
    name: "a missing artifact",
    kind: "artifact-missing",
    at: 1,
    change: (paths) => {
      const { driverLog } = readReceipt(paths[1]).cases[0].artifacts;
      rmSync(join(dirname(paths[1]), driverLog.path));
    },
  },
  {
    name: "an edited artifact",
    kind: "artifact-hash",
    at: 1,
    change: (paths) => {
      const { podsLog } = readReceipt(paths[1]).cases[0].artifacts;
      writeFileSync(join(dirname(paths[1]), podsLog.path), "edited\n");
    },
  },
  {
    name: "a cohort whose report does not pass",
    kind: "report-verdict",
    at: 0,
    change: (paths) =>
      editReceipt(paths[0], (receipt) => {
        const main = cohort("head-main");
        main.claims[0].enqueues = [];
        const report = reportOf(receipt);
        replaceArtifact(paths[0], receipt.cases[0].artifacts.cohort, JSON.stringify(main));
        report.mainCohort = receipt.cases[0].artifacts.cohort;
        const combined = combine(main, cohort("head-unanswered"));
        replaceArtifact(paths[0], report.combinedCohort, JSON.stringify(combined));
      }),
  },
  {
    name: "a recombined U cohort with no C enqueue after C later answered",
    kind: "report-verdict",
    at: 0,
    change: (paths) =>
      editReceipt(paths[0], (receipt) => {
        const unanswered = cohort("head-unanswered");
        unanswered.claims[0].enqueues = [];
        unanswered.claims[0].publications = [];
        const report = reportOf(receipt);
        replaceArtifact(paths[0], receipt.cases[1].artifacts.cohort, JSON.stringify(unanswered));
        report.unansweredCohort = receipt.cases[1].artifacts.cohort;
        const combined = combine(cohort("head-main"), unanswered);
        replaceArtifact(paths[0], report.combinedCohort, JSON.stringify(combined));
      }),
  },
  {
    name: "a combined cohort that omits U",
    kind: "report-combination",
    at: 0,
    change: (paths) =>
      editReceipt(paths[0], (receipt) => {
        const { combinedCohort } = reportOf(receipt);
        replaceArtifact(paths[0], combinedCohort, JSON.stringify(cohort("head-main")));
      }),
  },
  {
    name: "a combined cohort that drops U's answer and sole-unanswered snapshots",
    kind: "report-combination",
    at: 0,
    change: (paths) =>
      editReceipt(paths[0], (receipt) => {
        const combined = combine(cohort("head-main"), cohort("head-unanswered"));
        combined.snapshots = [];
        replaceArtifact(paths[0], reportOf(receipt).combinedCohort, JSON.stringify(combined));
      }),
  },
  {
    name: "missing controls evidence",
    kind: "artifact-missing",
    at: 0,
    change: (paths) => {
      const { controlsOutput } = reportOf(readReceipt(paths[0]));
      rmSync(join(dirname(paths[0]), controlsOutput.path));
    },
  },
  {
    name: "controls output without the four controls",
    kind: "report-controls",
    at: 0,
    change: (paths) =>
      editReceipt(paths[0], (receipt) => {
        const { controlsOutput } = reportOf(receipt);
        const verdict = "pod update scheduling report controls: PASS\n";
        replaceArtifact(paths[0], controlsOutput, verdict);
      }),
  },
];

for (const { name, kind, at, change } of refusals) {
  test(`verification refuses ${name}`, () => {
    const { receipts } = evidence();
    change(receipts);
    let refusal: unknown;
    try {
      verifyReceipts(sha, receipts);
    } catch (error) {
      refusal = error;
    }
    if (!(refusal instanceof ReceiptError)) throw new Error(`not refused: ${String(refusal)}`);
    expect(refusal.kind).toBe(kind);
    if (at !== undefined) expect(refusal.receipt).toBe(receipts[at]);
  });
}

for (const [field, changed, alternate, kind] of [
  ["arm", "partial", "base", "cohort-arm"],
  ["variant", "pause", "gone", "cohort-variant"],
  ["revision", otherSha, sha, "cohort-revision"],
  ["image", `synthetic@${otherDigest}`, `synthetic@${headDigest}`, "cohort-image"],
] as const) {
  test(`every cohort must retain its observed ${field} even when its hash is updated`, () => {
    const { receipts } = evidence();
    for (const file of receipts) {
      for (const [index, entry] of readReceipt(file).cases.entries()) {
        const original = readFileSync(join(dirname(file), entry.artifacts.cohort.path), "utf8");
        const captured = JSON.parse(original);
        captured.provenance[field] = captured.provenance[field] === changed ? alternate : changed;
        editReceipt(file, (receipt) => {
          replaceArtifact(file, receipt.cases[index].artifacts.cohort, JSON.stringify(captured));
        });
        let refusal: unknown;
        try {
          verifyReceipts(sha, receipts);
        } catch (error) {
          refusal = error;
        }
        if (!(refusal instanceof ReceiptError))
          throw new Error(`not refused: ${entry.id} ${field}: ${String(refusal)}`);
        expect(refusal.kind).toBe(kind);
        expect(refusal.receipt).toBe(file);
        editReceipt(file, (receipt) => {
          replaceArtifact(file, receipt.cases[index].artifacts.cohort, original);
        });
      }
    }
    verifyReceipts(sha, receipts);
  });
}

for (const [name, configuration] of [
  ["missing configuration", undefined],
  ["missing runtime", {}],
  ["malformed runtime", { runtime: [] }],
  ["missing kubernetes", { runtime: {} }],
  ["missing image", { runtime: { kubernetes: {} } }],
  ["non-string image", { runtime: { kubernetes: { image: 42 } } }],
  ["unpinned image", { runtime: { kubernetes: { image: "synthetic:latest" } } }],
  ["empty image reference", { runtime: { kubernetes: { image: `@${headDigest}` } } }],
  ["whitespace image reference", { runtime: { kubernetes: { image: ` @${headDigest}` } } }],
  ["multiple image separators", { runtime: { kubernetes: { image: `synthetic@@${headDigest}` } } }],
  ["malformed digest", { runtime: { kubernetes: { image: "synthetic@sha256:bad" } } }],
  ["contradictory digest", { runtime: { kubernetes: { image: `synthetic@${otherDigest}` } } }],
] as const) {
  test(`every cohort refuses a configured worker image with ${name} after rehashing`, () => {
    const { directory, receipts } = evidence();
    for (const file of receipts) {
      for (const [index, entry] of readReceipt(file).cases.entries()) {
        const originalReceipt = readFileSync(file, "utf8");
        const path = join(dirname(file), entry.artifacts.cohort.path);
        const original = readFileSync(path, "utf8");
        const captured = JSON.parse(original);
        captured.provenance.configuration = configuration;
        const combinedPath = entry.id === "head-main" ? join(directory, "cohort.json") : undefined;
        const originalCombined = combinedPath ? readFileSync(combinedPath, "utf8") : undefined;
        editReceipt(file, (receipt) => {
          replaceArtifact(file, receipt.cases[index].artifacts.cohort, JSON.stringify(captured));
          if (originalCombined) {
            const combined = JSON.parse(originalCombined);
            combined.provenance.configuration = configuration;
            const report = reportOf(receipt);
            report.mainCohort = receipt.cases[index].artifacts.cohort;
            replaceArtifact(file, report.combinedCohort, JSON.stringify(combined));
          }
        });
        const refusal =
          /cohort-configured-image: .*provenance\.configuration\.runtime\.kubernetes\.image/;
        expect(() => verifyReceipts(sha, receipts)).toThrow(refusal);
        rmSync(file);
        expect(() =>
          writeReceipt(directory, JSON.parse(originalReceipt).group, sha, {
            head: `synthetic@${headDigest}`,
            base: `synthetic@${baseDigest}`,
            standing: `synthetic@${standingDigest}`,
          })
        ).toThrow(refusal);
        expect(existsSync(file)).toBe(false);
        writeFileSync(path, original);
        if (combinedPath && originalCombined) writeFileSync(combinedPath, originalCombined);
        writeFileSync(file, originalReceipt);
      }
    }
    verifyReceipts(sha, receipts);
  });
}

test("a positive head case still rejects duplicate asks through its driver status", () => {
  const { directory, receipts } = evidence();
  const id = "head-gone";
  const file = receipts[2];
  const log = `${probe}${enqueueControl("SCHED-2", [
    "2026-01-01T00:01:00Z",
    "2026-01-01T00:01:30Z",
  ])}OBSERVATIONS-COMPLETE\n--- FAIL: ${testOf(id)} (1.00s)\n`;
  expect(validateCase({ id, arm: "head", test: testOf(id) }, 1, log)).toEqual([
    { kind: "case-status", message: "the head driver exited 1" },
  ]);
  editReceipt(file, (receipt) => {
    const entry = receipt.cases[0];
    entry.exitStatus = 1;
    replaceArtifact(file, entry.artifacts.exitStatus, "1\n");
    replaceArtifact(file, entry.artifacts.driverLog, log);
  });
  expect(() => verifyReceipts(sha, receipts)).toThrow("case-status");
  const live = Bun.spawnSync([
    process.execPath,
    join(import.meta.dir, "pod-update-scheduling-receipts.ts"),
    "validate-case",
    id,
    join(directory, id, "driver.status"),
    join(directory, id, "driver.log"),
  ]);
  expect(live.exitCode).toBe(1);
  expect(live.stderr.toString()).toContain("case-status");
  rmSync(file);
  expect(() => writeReceipt(directory, id, sha, { head: `synthetic@${headDigest}` })).toThrow(
    "case-status"
  );
  expect(existsSync(file)).toBe(false);
});

for (const [name, body, kind] of [
  ["invalid JSON", "{", "cohort-json"],
  ["a non-object", "null", "schema"],
  ["an array", "[]", "schema"],
  ["a missing schema", "{}", "cohort-schema"],
  [
    "a malformed claims array",
    JSON.stringify({ ...cohort("head-gone"), claims: [null] }),
    "cohort-schema",
  ],
  [
    "a malformed rounds array",
    JSON.stringify({ ...cohort("head-gone"), rounds: {} }),
    "cohort-schema",
  ],
  [
    "a malformed slow-steps array",
    JSON.stringify({ ...cohort("head-gone"), slowSteps: null }),
    "cohort-schema",
  ],
  [
    "a missing provenance",
    JSON.stringify({ ...cohort("head-gone"), provenance: undefined }),
    "schema",
  ],
  [
    "an unpinned image",
    JSON.stringify({
      ...cohort("head-gone"),
      provenance: { ...cohort("head-gone").provenance, image: "synthetic:latest" },
    }),
    "cohort-image",
  ],
]) {
  test(`verification refuses a non-report cohort with ${name} and an updated hash`, () => {
    const { receipts } = evidence();
    editReceipt(receipts[2], (receipt) => {
      replaceArtifact(receipts[2], receipt.cases[0].artifacts.cohort, body);
    });
    let refusal: unknown;
    try {
      verifyReceipts(sha, receipts);
    } catch (error) {
      refusal = error;
    }
    if (!(refusal instanceof ReceiptError)) throw new Error(`not refused: ${String(refusal)}`);
    expect(refusal.kind).toBe(kind);
    expect(refusal.receipt).toBe(receipts[2]);
  });
}

test("the writer refuses a gone cohort relabeled as pause without leaving a receipt", () => {
  const { directory, receipts } = evidence();
  const pause = join(directory, "head-pause", "cohort.json");
  writeFileSync(pause, JSON.stringify(cohort("head-gone")));
  rmSync(receipts[9]);
  expect(() =>
    writeReceipt(directory, "head-pause", sha, { head: `synthetic@${headDigest}` })
  ).toThrow("cohort-variant");
  expect(existsSync(receipts[9])).toBe(false);
});

test("a complete evidence set is accepted, with every receipt the writer made", () => {
  const { directory, receipts } = evidence();
  verifyReceipts(sha, receipts);
  for (const [index, [group]] of groups.entries()) {
    rmSync(receipts[index]);
    const written = writeReceipt(directory, group, sha, {
      head: `synthetic@${headDigest}`,
      base: `synthetic@${baseDigest}`,
      standing: `synthetic@${standingDigest}`,
    });
    expect(written).toBe(receipts[index]);
  }
  verifyReceipts(sha, receipts);
});

test("a group whose case fails leaves no receipt", () => {
  const { directory, receipts } = evidence();
  rmSync(receipts[1]);
  writeFileSync(join(directory, "head-records", "driver.log"), `${probe}setup only\n`);
  expect(() =>
    writeReceipt(directory, "head-records", sha, { head: `synthetic@${headDigest}` })
  ).toThrow(ReceiptError);
  expect(existsSync(receipts[1])).toBe(false);
});

test("a head case needs its own PASS line at line start", () => {
  const entry = { id: "head-main", arm: "head", test: testOf("head-main") };
  expect(validateCase(entry, 0, logOf("head-main"))).toEqual([]);
  const quoted = logOf("head-main").replace("\x16---", "quoted ---");
  expect(validateCase(entry, 0, quoted).map(({ kind }) => kind)).toEqual(["case-pass"]);
  const other = `${probe}--- PASS: ${testOf("head-records")} (1.00s)\n`;
  expect(validateCase(entry, 0, other).map(({ kind }) => kind)).toEqual(["case-pass"]);
});

test("a control needs a nonzero status and each of its named lines", () => {
  for (const id of ["base-main", "partial-main", "holdgate-unread", "standing-records"]) {
    const entry = { id, arm: id.split("-")[0], test: testOf(id) };
    const log = logOf(id);
    expect(validateCase(entry, 1, log)).toEqual([]);
    expect(validateCase(entry, 0, log).map(({ kind }) => kind)).toEqual(["case-boundary"]);
    for (const line of log.trimEnd().split("\n")) {
      const findings = validateCase(entry, 1, log.replace(`${line}\n`, ""));
      expect({ line, broken: findings.length }).toEqual({ line, broken: 1 });
    }
  }
});

test("the unread holdgate control cannot qualify by crossing a different hold", () => {
  const entry = { id: "holdgate-unread", arm: "holdgate", test: testOf("holdgate-unread") };
  const log = logOf(entry.id).replace("hold-crossed/unread:", "hold-crossed/split:");
  expect(validateCase(entry, 1, log).map(({ kind }) => kind)).toEqual(["case-control"]);
});

for (const [id, keys] of [
  ["base-main", ["setup-margin/SCHED-1", "setup-margin/SCHED-2"]],
  [
    "partial-main",
    ["setup-margin/SCHED-1", "setup-margin/SCHED-2", "P-answer-margin", "Q-both-barriers"],
  ],
  ["holdgate-unread", ["watch-before-bound/unread"]],
  ["standing-records", ["setup-margin/SCHED-40"]],
] as const) {
  const required: string[] = [...keys];
  if (["base-main", "partial-main", "standing-records"].includes(id)) {
    for (const issue of id === "standing-records" ? ["SCHED-40"] : ["SCHED-1", "SCHED-2"])
      for (const step of ["started", "settled"]) required.push(`C-turn-${step}/${issue}`);
  }
  test(`${id} needs established setup even after completing its expected failures`, () => {
    const entry = { id, arm: id.split("-")[0], test: testOf(id) };
    for (const key of required) {
      const log = logOf(id);
      for (const invalid of [
        log.replace(`ok ${key}\n`, ""),
        log.replace(`ok ${key}\n`, `FAIL ${key}: synthetic setup failure\n`),
        `${log}FAIL ${key}: contradictory synthetic setup failure\n`,
      ]) {
        expect(validateCase(entry, 1, invalid).map(({ kind }) => kind)).toEqual(["case-setup"]);
      }
    }
  });
}

test("base barrier failures and old controls' absent instrumentation remain accepted", () => {
  for (const id of ["base-main", "partial-main", "standing-records"]) {
    const entry = { id, arm: id.split("-")[0], test: testOf(id) };
    const failures = [
      "FAIL Q-sole-unanswered: synthetic",
      "FAIL final-ask-count/synthetic: synthetic",
      "FAIL ask-log/synthetic: synthetic",
    ];
    if (id === "base-main") {
      failures.push("FAIL P-call-before-Q: synthetic", "FAIL Q-both-barriers: synthetic");
    }
    expect(validateCase(entry, 1, `${logOf(id)}${failures.join("\n")}\n`)).toEqual([]);
  }
});

for (const key of ["P-call-before-Q", "P-answer-margin"]) {
  test(`partial setup refuses ${key} failure despite a later passing Q barrier`, () => {
    const { directory, receipts } = evidence();
    const id = "partial-main";
    const file = receipts[11];
    const log = logOf(id).replace("ok Q-both-barriers\n", "");
    const invalid = `${log}FAIL ${key}: synthetic setup failure\nok Q-both-barriers\n`;
    expect(validateCase({ id, arm: "partial", test: testOf(id) }, 1, invalid)).toEqual([
      {
        kind: "case-setup",
        message: expect.stringContaining(key),
      },
    ]);
    editReceipt(file, (receipt) => {
      replaceArtifact(file, receipt.cases[0].artifacts.driverLog, invalid);
    });
    expect(() => verifyReceipts(sha, receipts)).toThrow("case-setup");
    const live = Bun.spawnSync([
      process.execPath,
      join(import.meta.dir, "pod-update-scheduling-receipts.ts"),
      "validate-case",
      id,
      join(directory, id, "driver.status"),
      join(directory, id, "driver.log"),
    ]);
    expect(live.exitCode).toBe(1);
    expect(live.stderr.toString()).toContain("case-setup");
    expect(live.stderr.toString()).toContain(key);
    rmSync(file);
    expect(() =>
      writeReceipt(directory, id, sha, {
        head: `synthetic@${headDigest}`,
        base: `synthetic@${baseDigest}`,
      })
    ).toThrow("case-setup");
    expect(existsSync(file)).toBe(false);
  });
}

function enqueueControl(issue: "SCHED-1" | "SCHED-2", times: readonly string[]): string {
  const token = `synthetic-${issue.toLowerCase()}-tester`;
  const deadline = "2026-01-01T00:02:00Z";
  const count =
    times.length === 1
      ? `ok ask-row/${token}`
      : `FAIL ask-row/${token}: exactly one committed ask required; got ${times.length}`;
  const checks = times.map((at) => {
    const [seconds, fraction = ""] = at.slice(0, -1).split(".");
    const normalized = `${seconds}.${fraction.padEnd(9, "0")}Z`;
    return normalized <= "2026-01-01T00:02:00.000000000Z"
      ? `ok ask-deadline/${token}`
      : `FAIL ask-deadline/${token}: enqueue ${at} after deadline ${deadline}`;
  });
  const row = {
    claim: token,
    issue,
    role: "tester",
    round: `synthetic-${issue}-round`,
    session: "synthetic-session",
    openedAt: "2026-01-01T00:00:00Z",
    lastReady: "2026-01-01T00:00:00Z",
    committedRows: times.map((rowAt, index) => ({ rowId: String(index + 1), rowAt })),
  };
  return `${[count, ...checks, `CLAIM-TIMES ${JSON.stringify(row)}`].join("\n")}\n`;
}

for (const [name, times, accepted] of [
  ["missing enqueue", [], true],
  ["late first enqueue", ["2026-01-01T00:02:01Z"], true],
  ["two late enqueues", ["2026-01-01T00:03:00Z", "2026-01-01T00:02:01Z"], true],
  ["timely enqueue", ["2026-01-01T00:01:00Z"], false],
  ["duplicate timely enqueues", ["2026-01-01T00:01:00Z", "2026-01-01T00:01:30Z"], false],
  ["timely first and late second", ["2026-01-01T00:01:00Z", "2026-01-01T00:03:00Z"], false],
  [
    "late row before timely row in evidence",
    ["2026-01-01T00:03:00Z", "2026-01-01T00:01:00Z"],
    false,
  ],
  ["first enqueue exactly at deadline", ["2026-01-01T00:02:00Z"], false],
  ["first enqueue one microsecond late", ["2026-01-01T00:02:00.000001Z"], true],
] as const) {
  test(`enqueue controls judge the first committed row: ${name}`, () => {
    const { directory, receipts } = evidence();
    for (const [index, id, issue] of [
      [10, "base-main", "SCHED-1"],
      [10, "base-main", "SCHED-2"],
      [11, "partial-main", "SCHED-2"],
    ] as const) {
      const file = receipts[index];
      const token = `synthetic-${issue.toLowerCase()}-tester`;
      const original = logOf(id);
      const log = original.replace(
        `FAIL ask-row/${token}: exactly one committed ask required; got 0\n`,
        enqueueControl(issue, times)
      );
      const entry = { id, arm: id.split("-")[0], test: testOf(id) };
      expect(validateCase(entry, 1, log).map(({ kind }) => kind)).toEqual(
        accepted ? [] : ["case-control"]
      );
      editReceipt(file, (receipt) => {
        replaceArtifact(file, receipt.cases[0].artifacts.driverLog, log);
      });
      const live = Bun.spawnSync([
        process.execPath,
        join(import.meta.dir, "pod-update-scheduling-receipts.ts"),
        "validate-case",
        id,
        join(directory, id, "driver.status"),
        join(directory, id, "driver.log"),
      ]);
      expect(live.exitCode).toBe(accepted ? 0 : 1);
      expect(live.stdout.toString()).toBe("");
      if (accepted) {
        expect(live.stderr.toString()).toBe("");
        verifyReceipts(sha, receipts);
      } else {
        expect(live.stderr.toString()).toContain("case-control");
        expect(() => verifyReceipts(sha, receipts)).toThrow("case-control");
      }
      rmSync(file);
      const write = () =>
        writeReceipt(directory, id, sha, {
          head: `synthetic@${headDigest}`,
          base: `synthetic@${baseDigest}`,
        });
      if (accepted) expect(write()).toBe(file);
      else {
        expect(write).toThrow("case-control");
        expect(existsSync(file)).toBe(false);
        writeFileSync(join(directory, id, "driver.log"), original);
        write();
      }
      editReceipt(file, (receipt) => {
        replaceArtifact(file, receipt.cases[0].artifacts.driverLog, original);
      });
    }
  });
}

for (const [name, change] of [
  ["absent committed history", (row) => delete row.committedRows],
  ["empty committed history", (row) => (row.committedRows = [])],
  ["malformed committed time", (row) => (row.committedRows = [{ rowAt: "not-a-time" }])],
  ["another claim", (row) => (row.claim = "synthetic-sched-1-tester")],
  ["another issue", (row) => (row.issue = "SCHED-1")],
  ["another role", (row) => (row.role = "implementer")],
  ["unreadable snapshot opening", (row) => (row.openedAt = "not-a-time")],
  ["unreadable snapshot readiness", (row) => (row.lastReady = "not-a-time")],
  ["first enqueue timely for later readiness", (row) => (row.lastReady = "2026-01-01T00:02:00Z")],
  ["first enqueue timely for later opening", (row) => (row.openedAt = "2026-01-01T00:02:00Z")],
] satisfies [string, (row: Record<string, unknown>) => unknown][]) {
  test(`a late enqueue control needs its own complete committed history: ${name}`, () => {
    const id = "partial-main";
    const control = enqueueControl("SCHED-2", ["2026-01-01T00:03:00Z"]);
    const changed = control
      .split("\n")
      .map((line) => {
        if (!line.startsWith("CLAIM-TIMES ")) return line;
        const row = JSON.parse(line.slice("CLAIM-TIMES ".length));
        change(row);
        return `CLAIM-TIMES ${JSON.stringify(row)}`;
      })
      .join("\n");
    const log = logOf(id).replace(
      "FAIL ask-row/synthetic-sched-2-tester: exactly one committed ask required; got 0\n",
      changed
    );
    expect(
      validateCase({ id, arm: "partial", test: testOf(id) }, 1, log).map(({ kind }) => kind)
    ).toEqual(["case-control"]);
  });
}

for (const [index, id, key] of [
  [10, "base-main", "setup-margin/SCHED-1"],
  [11, "partial-main", "Q-both-barriers"],
  [12, "holdgate-unread", "watch-before-bound/unread"],
  [13, "standing-records", "setup-margin/SCHED-40"],
  [10, "base-main", "C-turn-started/SCHED-1"],
  [10, "base-main", "C-turn-settled/SCHED-1"],
  [10, "base-main", "C-turn-started/SCHED-2"],
  [10, "base-main", "C-turn-settled/SCHED-2"],
  [11, "partial-main", "C-turn-started/SCHED-1"],
  [11, "partial-main", "C-turn-settled/SCHED-1"],
  [11, "partial-main", "C-turn-started/SCHED-2"],
  [11, "partial-main", "C-turn-settled/SCHED-2"],
  [13, "standing-records", "C-turn-started/SCHED-40"],
  [13, "standing-records", "C-turn-settled/SCHED-40"],
] as const) {
  for (const [name, log] of [
    ["missing", logOf(id).replace(`ok ${key}\n`, "")],
    ["failed", logOf(id).replace(`ok ${key}\n`, `FAIL ${key}: synthetic setup failure\n`)],
    ["contradictory", `${logOf(id)}FAIL ${key}: contradictory synthetic setup failure\n`],
  ]) {
    test(`offline verification and the writer refuse ${id} with ${name} ${key}`, () => {
      const { directory, receipts } = evidence();
      editReceipt(receipts[index], (receipt) => {
        replaceArtifact(receipts[index], receipt.cases[0].artifacts.driverLog, log);
      });
      expect(() => verifyReceipts(sha, receipts)).toThrow("case-setup");
      rmSync(receipts[index]);
      expect(() =>
        writeReceipt(directory, id, sha, {
          head: `synthetic@${headDigest}`,
          base: `synthetic@${baseDigest}`,
          standing: `synthetic@${standingDigest}`,
        })
      ).toThrow("case-setup");
      expect(existsSync(receipts[index])).toBe(false);
    });
  }
}

test("the complete proof keeps its order and a group selects its own cases", () => {
  expect(parseSelection([]).cases.map(({ id }) => id)).toEqual([
    "head-main",
    "head-records",
    "head-gone",
    "head-fallback",
    "head-restart",
    "head-nearbound",
    "head-unanswered",
    "head-noprocess",
    "head-unread",
    "head-split",
    "head-pause",
    "base-main",
    "partial-main",
    "holdgate-unread",
    "standing-records",
  ]);
  for (const [group, ...ids] of groups) {
    const selection = parseSelection(["--group", group]);
    expect(selection.cases.map(({ id }) => id)).toEqual(ids);
    expect(parseSelection(["--build-only", "--group", group])).toEqual({
      ...selection,
      mode: "build",
    });
  }
});

function sealedPath(real: string[], refused: string[]) {
  const directory = scratch();
  const bin = join(directory, "bin");
  const reached = join(directory, "reached");
  mkdirSync(bin);
  const find = (name: string): string => {
    const found = Bun.which(name);
    if (!found) throw new Error(`${name} is not on PATH`);
    return found;
  };
  const bash = find("bash");
  const stub = (name: string, body: string) =>
    writeFileSync(join(bin, name), `#!${bash}\n${body}\n`, { mode: 0o755 });
  symlinkSync(process.execPath, join(bin, "bun"));
  for (const name of new Set(["dirname", ...real])) symlinkSync(find(name), join(bin, name));
  for (const name of refused) stub(name, `echo ${name} >>'${reached}'; exit 99`);
  const run = (args: string[], env: Record<string, string>) =>
    Bun.spawnSync([bash, script, ...args], { env: { ...process.env, PATH: bin, ...env } });
  return { directory, reached, stub, run };
}

const prerequisites = [
  "curl",
  "docker",
  "git",
  "go",
  "jq",
  "kind",
  "kubectl",
  "mkdir",
  "mktemp",
  "sha256sum",
  "sha512sum",
  "tar",
  "uname",
  "zstd",
];

const refusedSelectors = [
  ["--unknown"],
  [""],
  ["--group"],
  ["--group", ""],
  ["--group", "unknown"],
  ["--group", "toString"],
  ["--group", "head-main-holding"],
  ["--group", "holdgate-holding"],
  ["--group", "head-records", "--group", "head-gone"],
  ["--build-only", "--build-only"],
  ["--list-groups", "--list-groups"],
  ["--list-groups", "--group", "head-records"],
  ["--list-groups", "--build-only"],
  ["--verify-receipts"],
  ["--verify-receipts", sha],
  ["--verify-receipts", "", "receipt.json"],
  ["--verify-receipts", sha, ""],
  ["--verify-receipts", sha, "receipt.json", "--group", "head-records"],
  ["--verify-receipts", "short-sha", "receipt.json"],
  ["--verify-receipts", sha, "receipt.json", "--verify-receipts", sha, "receipt.json"],
  ["--build-only", "--verify-receipts", sha, "receipt.json"],
  ["--group", "head-records", "--verify-receipts", sha, "receipt.json"],
];

test("listing and every refused selector stop before any prerequisite or scratch", () => {
  const sealed = sealedPath([], prerequisites);
  const env = {
    TMPDIR: join(sealed.directory, "no-scratch"),
    POD_UPDATE_SCHEDULING_EVIDENCE_DIR: join(sealed.directory, "no-evidence"),
  };
  const listed = sealed.run(["--list-groups"], env);
  expect(listed.exitCode).toBe(0);
  expect(listed.stdout.toString()).toBe(`${groups.map(([group]) => group).join("\n")}\n`);
  for (const args of refusedSelectors) {
    const { exitCode, stdout } = sealed.run(args, env);
    expect({ args, exitCode, stdout: stdout.toString() }).toEqual({
      args,
      exitCode: 2,
      stdout: "",
    });
  }
  expect(existsSync(sealed.reached)).toBe(false);
  expect(existsSync(env.TMPDIR)).toBe(false);
  expect(existsSync(env.POD_UPDATE_SCHEDULING_EVIDENCE_DIR)).toBe(false);
});

test("offline CLI prints the complete PASS only for a complete receipt set", () => {
  const { receipts } = evidence();
  const sealed = sealedPath([], prerequisites);
  const complete = sealed.run(["--verify-receipts", sha, ...receipts], {});
  expect(complete.stderr.toString()).toBe("");
  expect(complete.exitCode).toBe(0);
  expect(complete.stdout.toString()).toStartWith("pod update scheduling kind e2e: PASS");
  const partial = sealed.run(["--verify-receipts", sha, ...receipts.slice(1)], {});
  expect(partial.exitCode).toBe(1);
  expect(partial.stdout.toString()).toBe("");
  expect(existsSync(sealed.reached)).toBe(false);
});

test("build-only builds the selected driver alone and reaches no image or cluster tool", () => {
  const sealed = sealedPath(
    ["mkdir", "mktemp", "rm", "tee"],
    ["curl", "docker", "jq", "kind", "kubectl", "sha256sum", "sha512sum", "tar", "zstd"]
  );
  const builds = join(sealed.directory, "builds");
  sealed.stub("uname", '[ "$1" = -s ] && echo Linux || echo x86_64');
  sealed.stub("git", `[ "$3 $4" = "rev-parse HEAD" ] || exit 99; echo ${sha}`);
  sealed.stub("go", `echo "$*" >>'${builds}'`);
  const evidenceDirectory = join(sealed.directory, "evidence");
  const run = sealed.run(["--build-only", "--group", "head-records"], {
    TMPDIR: sealed.directory,
    LEGION_E2E_IMAGE: "not-an-image",
    POD_UPDATE_SCHEDULING_EVIDENCE_DIR: evidenceDirectory,
  });
  expect({ exitCode: run.exitCode, stderr: run.stderr.toString() }).toEqual({
    exitCode: 0,
    stderr: "",
  });
  expect(run.stdout.toString()).not.toContain("PASS");
  const built = readFileSync(builds, "utf8").trimEnd().split("\n");
  expect(built).toHaveLength(1);
  expect(built[0]).toEndWith("/head.test ./internal/daemon");
  expect(existsSync(sealed.reached)).toBe(false);
  expect(existsSync(join(evidenceDirectory, "head-records", "receipt.json"))).toBe(false);
});

test("the live case CLI requires established setup for completed controls", () => {
  const { directory } = evidence();
  for (const [id, key] of [
    ["base-main", "setup-margin/SCHED-2"],
    ["partial-main", "setup-margin/SCHED-2"],
    ["holdgate-unread", "watch-before-bound/unread"],
    ["standing-records", "setup-margin/SCHED-40"],
  ]) {
    const log = join(directory, id, "driver.log");
    for (const [body, accepted] of [
      [logOf(id), true],
      [logOf(id).replace(`ok ${key}\n`, ""), false],
      [logOf(id).replace(`ok ${key}\n`, `FAIL ${key}: synthetic setup failure\n`), false],
      [`${logOf(id)}FAIL ${key}: contradictory synthetic setup failure\n`, false],
    ] as const) {
      writeFileSync(log, body);
      const result = Bun.spawnSync([
        process.execPath,
        join(import.meta.dir, "pod-update-scheduling-receipts.ts"),
        "validate-case",
        id,
        join(directory, id, "driver.status"),
        log,
      ]);
      expect(result.exitCode).toBe(accepted ? 0 : 1);
      expect(result.stdout.toString()).toBe("");
      if (accepted) expect(result.stderr.toString()).toBe("");
      else {
        expect(result.stderr.toString()).toContain("case-setup");
        expect(result.stderr.toString()).toContain(key);
      }
    }
  }
});
