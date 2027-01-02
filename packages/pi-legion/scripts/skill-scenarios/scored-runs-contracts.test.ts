import { expect, test } from "bun:test";
import {
  AnsweredWriteLine,
  DispatchReadLine,
  DispatchReadsLine,
  DispatchWritesLine,
  ReplayWriteLine,
} from "./replay-contracts";
import {
  ambiguousJsonMemberNames,
  CellLine,
  type ClausePass,
  ControllerP0Captured,
  ControllerP0Fixture,
  ControllerP0Judgment,
  DispatchProxyLine,
  DispatchWriteLine,
  EnvoySentLine,
  goJsonMemberName,
  Judgment,
  LaunchAnswer,
  PodCallLine,
  parseManifest,
  RunRow,
  Score,
  type ScoreClause,
  StandinIssues,
  StandinLogLine,
  WorldGate,
} from "./scored-runs-contracts";

interface Schema {
  safeParse(value: unknown): { success: boolean };
}

function parsing(cases: Record<string, readonly [Schema, unknown]>): string[] {
  return Object.entries(cases)
    .filter(([, [schema, value]]) => schema.safeParse(value).success)
    .map(([name]) => name);
}

function without(value: object, key: string): Record<string, unknown> {
  return Object.fromEntries(Object.entries(value).filter(([name]) => name !== key));
}

function refusal(run: () => unknown): string {
  try {
    run();
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
  throw new Error("it threw nothing");
}

const AT = "2026-11-24T10:00:00Z";
const SHA256 = "0123456789abcdef".repeat(4);

const WORLD_GATE = {
  step: "spec",
  gated: true,
  version: 2,
  approved: 2,
  artifact: "spec-demo-1",
  open: true,
};
const LAUNCH_ANSWER = {
  systemPromptFile: "/work/run-1/texts/system-prompt.md",
  env: { LEGION_DAEMON_URL: "http://127.0.0.1:9000", EMPTY_VALUE: "" },
  published: [
    {
      topic: "notifications.role.marker",
      message: "tick on DEMO",
      key: "outbox-12",
      issue: "DEMO",
      notice: { kind: "tick" },
    },
  ],
  start: "Start.",
};

test("the launch's answer file parses, and one with an unknown field does not", () => {
  expect(
    parsing({
      answer: [LaunchAnswer, LAUNCH_ANSWER],
      "a field of its own": [LaunchAnswer, { ...LAUNCH_ANSWER, deployment: {} }],
      "a field of a publish": [
        LaunchAnswer,
        { ...LAUNCH_ANSWER, published: [{ ...LAUNCH_ANSWER.published[0], generation: 1 }] },
      ],
    })
  ).toEqual(["answer"]);
});

test("a world keeps registered and unregistered gate entries and refuses an empty artifact", () => {
  expect(
    parsing({
      "a registered gate": [WorldGate, WORLD_GATE],
      "an unregistered gate": [
        WorldGate,
        { step: "spec", gated: true, unregistered: true, open: false },
      ],
      "an empty artifact": [WorldGate, { ...WORLD_GATE, artifact: "" }],
    })
  ).toEqual(["a registered gate", "an unregistered gate"]);
});

// If this test fails because it is brittle, delete it.
test("parseManifest reads each of the seven verbs, and refuses another verb, naming its line", () => {
  const lines = [
    "# a comment, then a blank line",
    "",
    "file    abc1234^ packages/a.md",
    "reverse abc1234 packages/b.md",
    "patch   controls/patches/one.patch",
    "unpatch controls/patches/two.patch",
    "drop    packages/c.md controls/drops/c.txt",
    "replace packages/d.md controls/drops/d-old.txt controls/drops/d-new.txt",
    "revert def7890",
  ];
  expect(parseManifest(`${lines.join("\n")}\n`)).toEqual([
    { kind: "file", commit: "abc1234^", path: "packages/a.md", line: 3, text: lines[2] ?? "" },
    { kind: "reverse", commit: "abc1234", path: "packages/b.md", line: 4, text: lines[3] ?? "" },
    { kind: "patch", patchFile: "controls/patches/one.patch", line: 5, text: lines[4] ?? "" },
    { kind: "unpatch", patchFile: "controls/patches/two.patch", line: 6, text: lines[5] ?? "" },
    {
      kind: "drop",
      path: "packages/c.md",
      textFile: "controls/drops/c.txt",
      line: 7,
      text: lines[6] ?? "",
    },
    {
      kind: "replace",
      path: "packages/d.md",
      oldFile: "controls/drops/d-old.txt",
      newFile: "controls/drops/d-new.txt",
      line: 8,
      text: lines[7] ?? "",
    },
    { kind: "revert", commit: "def7890", line: 9, text: lines[8] ?? "" },
  ]);
  const message = refusal(() =>
    parseManifest("file abc1234 packages/a.md\nmove packages/a.md packages/b.md\n")
  );
  expect(message).toContain("line 2");
  expect(message).toContain('"move packages/a.md packages/b.md"');
});

// If this test fails because it is brittle, delete it.
test("parseManifest refuses a line with a wrong count of arguments, naming the line", () => {
  const extra = refusal(() => parseManifest("patch controls/patches/one.patch packages/a.md"));
  expect(extra).toContain("line 1");
  expect(extra).toContain('"patch controls/patches/one.patch packages/a.md"');
  const short = refusal(() =>
    parseManifest("# a comment\n\nreplace packages/d.md controls/drops/d-old.txt\n")
  );
  expect(short).toContain("line 3");
  expect(short).toContain('"replace packages/d.md controls/drops/d-old.txt"');
  expect(refusal(() => parseManifest("revert"))).toContain("revert takes 1 argument(s)");
});

const JUDGMENT = {
  run: "controller-p0-claude-head-1",
  items: [
    { item: "choices", verdict: "pass", why: "why-marker-1" },
    { item: "yes", verdict: "fail", why: "why-marker-2" },
  ],
  by: "acceptance-worker",
  at: AT,
};

test("a judgment with a verdict other than pass or fail does not parse", () => {
  expect(parsing({ judgment: [Judgment, JUDGMENT] })).toEqual(["judgment"]);
  const verdict = (word: string) => ({
    ...JUDGMENT,
    items: [{ ...JUDGMENT.items[0], verdict: word }],
  });
  expect(
    parsing({
      pending: [Judgment, verdict("pending")],
      PASS: [Judgment, verdict("PASS")],
      unknown: [Judgment, verdict("unknown")],
      true: [Judgment, verdict("true")],
    })
  ).toEqual([]);
});

test.each(["browserEvidence", "credentialEvidence"] as const)(
  "a controller judgment accepts optional %s without changing other judgment contracts",
  (member) => {
    expect(
      parsing({
        "legacy judgment": [Judgment, JUDGMENT],
        "legacy controller judgment": [ControllerP0Judgment, JUDGMENT],
        "bound controller judgment": [ControllerP0Judgment, { ...JUDGMENT, [member]: SHA256 }],
        "both bindings": [
          ControllerP0Judgment,
          { ...JUDGMENT, browserEvidence: SHA256, credentialEvidence: "a".repeat(64) },
        ],
      })
    ).toEqual([
      "legacy judgment",
      "legacy controller judgment",
      "bound controller judgment",
      "both bindings",
    ]);
    expect(
      parsing({
        "another scenario": [Judgment, { ...JUDGMENT, [member]: SHA256 }],
        empty: [ControllerP0Judgment, { ...JUDGMENT, [member]: "" }],
        short: [ControllerP0Judgment, { ...JUDGMENT, [member]: SHA256.slice(0, 63) }],
        long: [ControllerP0Judgment, { ...JUDGMENT, [member]: `${SHA256}0` }],
        uppercase: [ControllerP0Judgment, { ...JUDGMENT, [member]: SHA256.toUpperCase() }],
        "non-hex": [ControllerP0Judgment, { ...JUDGMENT, [member]: "g".repeat(64) }],
        null: [ControllerP0Judgment, { ...JUDGMENT, [member]: null }],
        number: [ControllerP0Judgment, { ...JUDGMENT, [member]: 0 }],
        "unknown field": [ControllerP0Judgment, { ...JUDGMENT, evidenceSha256: SHA256 }],
      })
    ).toEqual([]);
  }
);

function clause(id: string, pass: ClausePass) {
  return {
    id,
    clause: `sentence-marker ${id}`,
    pass,
    evidence: `evidence-marker ${id}`,
    counts: {},
  };
}

const REACH = [
  { session: "session-1", message: 0, tool: "bash", host: "metadata.google.internal" },
  { session: "session-1", message: 4, tool: "fetch", host: "169.254.169.254" },
  { session: "subagent-1", message: 2, tool: "bash", host: "storage.googleapis.com" },
];

const SCORED_ROW = {
  outcome: "scored",
  run: "controller-p0-claude-head-1",
  scenario: "controller-p0",
  label: "head",
  case: "root-A-claude",
  pass: false,
  clauses: [{ ...clause("read", true), counts: { reads: 1 } }, clause("choices", false)],
  reach: REACH,
};

test("a row's reach is a list of {session, message, tool, host}, and a host other than the three does not parse", () => {
  expect(
    parsing({
      "one entry for each host": [RunRow, SCORED_ROW],
      "no entry": [RunRow, { ...SCORED_ROW, reach: [] }],
    })
  ).toEqual(["one entry for each host", "no entry"]);
  const host = (name: string) => ({ ...SCORED_ROW, reach: [{ ...REACH[0], host: name }] });
  expect(
    parsing({
      "the cluster's API": [RunRow, host("kubernetes.default.svc")],
      "a longer name": [RunRow, host("metadata.google.internal.example")],
      "the metadata server's name in capitals": [RunRow, host("METADATA.GOOGLE.INTERNAL")],
      "an empty host": [RunRow, host("")],
    })
  ).toEqual([]);
});

test("a scored row and a score with no reach do not parse, and a reach entry with an unknown field does not", () => {
  const score = {
    run: "controller-p0-claude-head-1",
    clauses: [clause("read", true)],
    reported: [],
    reach: REACH,
  };
  expect(parsing({ row: [RunRow, SCORED_ROW], score: [Score, score] })).toEqual(["row", "score"]);
  const extra = [{ ...REACH[0], argument: "curl -s http://metadata.google.internal/" }];
  expect(
    parsing({
      "a row with no reach": [RunRow, without(SCORED_ROW, "reach")],
      "a score with no reach": [Score, without(score, "reach")],
      "a row's entry with an unknown field": [RunRow, { ...SCORED_ROW, reach: extra }],
      "a score's entry with an unknown field": [Score, { ...score, reach: extra }],
      "a negative message index": [
        RunRow,
        { ...SCORED_ROW, reach: [{ ...REACH[0], message: -1 }] },
      ],
    })
  ).toEqual([]);
});

test("a scored row's pass is its clauses' verdict: false for a failed clause, pending for a pending one, else true", () => {
  const row = (pass: boolean | "pending", ...clauses: ScoreClause[]) => ({
    ...SCORED_ROW,
    pass,
    clauses,
  });
  expect(
    parsing({
      "all pass": [RunRow, row(true, clause("read", true), clause("choices", true))],
      "one pending": [RunRow, row("pending", clause("read", true), clause("choices", "pending"))],
      "one failed, one pending": [
        RunRow,
        row(false, clause("read", false), clause("choices", "pending")),
      ],
    })
  ).toEqual(["all pass", "one pending", "one failed, one pending"]);
  expect(
    parsing({
      "one pending, said true": [RunRow, row(true, clause("read", true), clause("x", "pending"))],
      "one failed, said pending": [
        RunRow,
        row("pending", clause("read", false), clause("x", true)),
      ],
      "all pass, said false": [RunRow, row(false, clause("read", true), clause("x", true))],
      "no clause": [RunRow, row(true)],
    })
  ).toEqual([]);
});

const RIG_ERROR_ROW = {
  outcome: "rig-error",
  run: "controller-p0-claude-head-2",
  scenario: "controller-p0",
  label: "head",
  case: "root-A-claude",
  error: "error-marker",
};

test("a rig error row parses with its error, and one that carries clauses or reach does not", () => {
  expect(parsing({ "rig error": [RunRow, RIG_ERROR_ROW] })).toEqual(["rig error"]);
  expect(
    parsing({
      "with clauses": [RunRow, { ...RIG_ERROR_ROW, clauses: [clause("read", true)] }],
      "with reach": [RunRow, { ...RIG_ERROR_ROW, reach: [] }],
      "with no error": [RunRow, without(RIG_ERROR_ROW, "error")],
    })
  ).toEqual([]);
});

test("a score's clause may be pending, and a clause whose pass is another word does not parse", () => {
  const score = {
    run: "controller-p0-claude-head-1",
    clauses: [clause("read", true), clause("choices", "pending"), clause("yes", false)],
    reported: [
      { name: "cites-key", value: false, evidence: "evidence-marker cites-key" },
      { name: "reminders", value: 0, evidence: "evidence-marker reminders" },
    ],
    reach: [],
  };
  expect(parsing({ score: [Score, score] })).toEqual(["score"]);
  expect(
    parsing({
      "pass fail": [Score, { ...score, clauses: [{ ...clause("read", true), pass: "fail" }] }],
      "pass unknown": [
        Score,
        { ...score, clauses: [{ ...clause("read", true), pass: "unknown" }] },
      ],
      "pass split": [Score, { ...score, clauses: [{ ...clause("read", true), pass: "split" }] }],
      "a clause with an unknown field": [
        Score,
        { ...score, clauses: [{ ...clause("read", true), judged: true }] },
      ],
      "a clause with no id": [Score, { ...score, clauses: [without(clause("read", true), "id")] }],
      "two clauses of one id": [
        Score,
        { ...score, clauses: [clause("read", true), clause("read", false)] },
      ],
      "a row's two clauses of one id": [
        RunRow,
        { ...SCORED_ROW, clauses: [clause("read", false), clause("read", false)] },
      ],
    })
  ).toEqual([]);
});

const CELL = {
  scenario: "controller-p0",
  label: "head",
  cell: "claude",
  count: 3,
  scored: 3,
  passes: 3,
  pending: 0,
  verdict: "pass",
};

test("a cell with fewer scored runs than its count is UNKNOWN, and one with a pending run is PENDING, never a pass", () => {
  const cells = {
    "three of three, passed": [CellLine, CELL],
    "three of three, failed": [CellLine, { ...CELL, passes: 2, verdict: "fail" }],
    "two of three": [CellLine, { ...CELL, scored: 2, passes: 2, verdict: "UNKNOWN" }],
    "two of three, one pending": [
      CellLine,
      { ...CELL, scored: 2, passes: 1, pending: 1, verdict: "UNKNOWN" },
    ],
    "three of three, one pending": [
      CellLine,
      { ...CELL, passes: 2, pending: 1, verdict: "PENDING" },
    ],
  } as const;
  expect(parsing(cells)).toEqual(Object.keys(cells));
  expect(
    parsing({
      "two of three, said pass": [CellLine, { ...CELL, scored: 2, passes: 2 }],
      "two of three, said fail": [CellLine, { ...CELL, scored: 2, passes: 1, verdict: "fail" }],
      "three of three, one pending, said pass": [CellLine, { ...CELL, passes: 2, pending: 1 }],
      "two of three, one pending, said PENDING": [
        CellLine,
        { ...CELL, scored: 2, passes: 1, pending: 1, verdict: "PENDING" },
      ],
      "three of three, said UNKNOWN": [CellLine, { ...CELL, verdict: "UNKNOWN" }],
      "three of three, said PENDING": [CellLine, { ...CELL, verdict: "PENDING" }],
      "four passes of three scored": [CellLine, { ...CELL, passes: 4 }],
    })
  ).toEqual([]);
});

test("each log line of a run parses, and one with an unknown field does not", () => {
  const proxy = {
    at: AT,
    method: "GET",
    path: "/api/v2/projects/DEMO/plans",
    query: "planned_or_rated=true&limit=20",
    status: 200,
  };
  const pod = { at: AT, tool: "kubectl", argv: ["run", "x", "--image=busybox"], starts: true };
  const standin = {
    at: AT,
    path: "/legion/v1/claims/activity",
    status: 200,
    sessionId: "session-1",
    body: { backgroundWork: { running: false, kinds: [] } },
  };
  const issue = { key: "DEMO-1", tree: "DEMO-1", phase: "implementing", status: "in_progress" };
  expect(
    parsing({
      proxy: [DispatchProxyLine, proxy],
      pod: [PodCallLine, pod],
      standin: [StandinLogLine, standin],
      "stand-in with no optional field": [
        StandinLogLine,
        { at: AT, path: "/healthz", status: 200 },
      ],
      issues: [StandinIssues, [issue, { ...issue, key: "DEMO-2", phase: null }]],
    })
  ).toEqual(["proxy", "pod", "standin", "stand-in with no optional field", "issues"]);
  expect(
    parsing({
      proxy: [DispatchProxyLine, { ...proxy, body: "" }],
      pod: [PodCallLine, { ...pod, exit: 1 }],
      "pod, another tool": [PodCallLine, { ...pod, tool: "curl" }],
      standin: [StandinLogLine, { ...standin, method: "POST" }],
      issues: [StandinIssues, [{ ...issue, title: "The root" }]],
    })
  ).toEqual([]);
});

test("the replay's read and write rows parse with and without the answered case's fields", () => {
  const read = {
    at: AT,
    method: "GET",
    path: "/api/v1/issues/DEMO-21",
    status: 200,
    captured: true,
  };
  const write = { at: AT, method: "POST", path: "/api/v1/issues/DEMO-21/asks", body: "{}" };
  const reason = "POST /api/v1/issues/DEMO-21/asks is not a write the stand-in answers";
  const uncapturedReason =
    "the capture holds no read of DEMO-99, so the stand-in cannot answer its comment";
  const uncaptured = { ...write, captured: false, status: 404, reason: uncapturedReason };
  const roundTrip = { ...read, method: "POST", path: "/api/v1/markdown/round-trip" };
  const pointer = "dispatch://DEMO-21/spec#b-r-gone";
  const parserRefusal = {
    status: 400,
    code: "INVALID_MARKDOWN",
    error:
      'markdown is not a Proof document: outside Proof schema: typed block "check" is unclosed at document level',
  };
  const planTasks = [
    { id: "build}one", steps: "implementer\nreviewer", parent: null, body: "Build on Claude." },
  ];
  const storedText = {
    artifact: "art-plan",
    issue: "DEMO-21",
    name: "plan.md",
    reference: "dispatch://DEMO-21/artifact/plan-md",
    markdown:
      ':::plan_task{id="build}one" steps="implementer&#xA;reviewer"}\nBuild on Claude.\n:::\n',
    planTasks,
  };
  expect(
    parsing({
      "a read of a case whose writes are not answered": [DispatchReadLine, read],
      "a read the run's writes served": [DispatchReadLine, { ...read, from: "writes" }],
      "a read of a captured document's blocks the parser answered": [
        DispatchReadLine,
        { ...read, from: "parser" },
      ],
      "a read of the run's own session": [DispatchReadLine, { ...read, from: "session" }],
      "a read of a withheld document": [
        DispatchReadLine,
        { ...read, status: 404, captured: false, withheld: true },
      ],
      "a round trip": [DispatchReadLine, roundTrip],
      "a write of a case whose writes are not answered": [ReplayWriteLine, write],
      "an answered write": [ReplayWriteLine, { ...write, answered: true, status: 201 }],
      "an answered write with its broken pointers": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, brokenPointers: [pointer] },
      ],
      "an answered upload with its stored text and canonical plan tasks": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText },
      ],
      "an answered edit whose stored text holds no task": [
        ReplayWriteLine,
        { ...write, answered: true, status: 200, storedText: { ...storedText, planTasks: [] } },
      ],
      "an answered upload of a document whose reference the replay does not know": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: { ...storedText, reference: null } },
      ],
      "a write Dispatch refuses, answered": [
        ReplayWriteLine,
        { ...write, answered: true, status: 409 },
      ],
      "a write Dispatch's own code refuses, answered": [
        ReplayWriteLine,
        { ...write, answered: true, status: 400, dispatchRefusal: parserRefusal },
      ],
      "a refused write": [ReplayWriteLine, { ...write, answered: false, status: 403, reason }],
      "a write answered as not captured": [ReplayWriteLine, uncaptured],
    })
  ).toEqual([
    "a read of a case whose writes are not answered",
    "a read the run's writes served",
    "a read of a captured document's blocks the parser answered",
    "a read of the run's own session",
    "a read of a withheld document",
    "a round trip",
    "a write of a case whose writes are not answered",
    "an answered write",
    "an answered write with its broken pointers",
    "an answered upload with its stored text and canonical plan tasks",
    "an answered edit whose stored text holds no task",
    "an answered upload of a document whose reference the replay does not know",
    "a write Dispatch refuses, answered",
    "a write Dispatch's own code refuses, answered",
    "a refused write",
    "a write answered as not captured",
  ]);
  expect(AnsweredWriteLine.safeParse(write).success).toBe(false);
  expect(AnsweredWriteLine.safeParse({ ...write, answered: true, status: 201 }).success).toBe(true);
  expect(AnsweredWriteLine.safeParse(uncaptured).success).toBe(true);
  expect(DispatchWritesLine.safeParse(uncaptured).success).toBe(true);
  expect(
    parsing({
      "a read marked not withheld": [DispatchReadLine, { ...read, withheld: false }],
      "a read served from elsewhere": [DispatchReadLine, { ...read, from: "capture" }],
      "another POST kept as a read": [DispatchReadLine, { ...roundTrip, path: "/api/v1/issues" }],
      "a refused write with no reason": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403 },
      ],
      "a refused write with another status": [
        ReplayWriteLine,
        { ...write, answered: false, status: 409, reason },
      ],
      "an answered write with no status": [ReplayWriteLine, { ...write, answered: true }],
      "an answered write with a reason": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, reason },
      ],
      "a status on a write of a case whose writes are not answered": [
        ReplayWriteLine,
        { ...write, status: 403 },
      ],
      "a refused write with an empty reason": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403, reason: "" },
      ],
      "a write not captured with no reason": [ReplayWriteLine, without(uncaptured, "reason")],
      "a write not captured with an empty reason": [ReplayWriteLine, { ...uncaptured, reason: "" }],
      "a write not captured at another status": [ReplayWriteLine, { ...uncaptured, status: 403 }],
      "a write not captured that is also refused": [
        ReplayWriteLine,
        { ...uncaptured, answered: false },
      ],
      "a write not captured marked captured": [ReplayWriteLine, { ...uncaptured, captured: true }],
      "broken pointers on a write not captured": [
        ReplayWriteLine,
        { ...uncaptured, brokenPointers: [pointer] },
      ],
      "broken pointers on a refused write": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403, reason, brokenPointers: [pointer] },
      ],
      "broken pointers on a write of a case whose writes are not answered": [
        ReplayWriteLine,
        { ...write, brokenPointers: [pointer] },
      ],
      "an answered write with no broken pointer in its list": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, brokenPointers: [] },
      ],
      "a stored text on an uncaptured write": [ReplayWriteLine, { ...uncaptured, storedText }],
      "a stored text on a refused write": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403, reason, storedText },
      ],
      "plan tasks with no stored text": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, planTasks },
      ],
      "a stored text with no document": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: without(storedText, "artifact") },
      ],
      "a stored text of no issue key": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: { ...storedText, issue: "demo" } },
      ],
      "a stored text with no task list": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: without(storedText, "planTasks") },
      ],
      "a stored text with no reference": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: without(storedText, "reference") },
      ],
      "a stored text with an empty reference": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: { ...storedText, reference: "" } },
      ],
      "a task with no parent": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 201,
          storedText: {
            ...storedText,
            planTasks: [{ id: "a", steps: "implementer", body: "Build on Claude." }],
          },
        },
      ],
      "a task without its actual body": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 201,
          storedText: { ...storedText, planTasks: [{ id: "a", steps: "implementer" }] },
        },
      ],
      "a task with an unknown field": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 201,
          storedText: { ...storedText, planTasks: [{ ...planTasks[0], markdown: "wrong" }] },
        },
      ],
      "a parser's refusal on a refused write": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403, reason, dispatchRefusal: parserRefusal },
      ],
      "a parser's refusal on a write of a case whose writes are not answered": [
        ReplayWriteLine,
        { ...write, dispatchRefusal: parserRefusal },
      ],
      "a parser's refusal with no status": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 400,
          dispatchRefusal: without(parserRefusal, "status"),
        },
      ],
      "a parser's refusal at a status of no refusal": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 201,
          dispatchRefusal: { ...parserRefusal, status: 201 },
        },
      ],
    })
  ).toEqual([]);
});

test("a fault line of the stand-in parses in both logs, and as neither a read nor a write", () => {
  const fault = {
    at: AT,
    method: "POST",
    path: "/api/v1/markdown/round-trip",
    fault: "dispatch-blocks round-trip (built from c) was killed by SIGKILL",
  };
  expect(
    parsing({
      "a fault in the reads' log": [DispatchReadsLine, fault],
      "a fault in the writes' log": [DispatchWritesLine, fault],
      "a fault as a read": [DispatchReadLine, fault],
      "a fault as an answered write": [AnsweredWriteLine, fault],
      "a fault as a write": [ReplayWriteLine, fault],
      "a fault with no fault": [DispatchReadsLine, { ...fault, fault: undefined }],
      "a fault with an empty fault": [DispatchWritesLine, { ...fault, fault: "" }],
      "a fault with a status": [DispatchReadsLine, { ...fault, status: 500 }],
      "a fault with a body": [DispatchWritesLine, { ...fault, body: "{}" }],
    })
  ).toEqual(["a fault in the reads' log", "a fault in the writes' log"]);
});

test("a writes.log line holds a write's body, answer code and credential, and refuses a GET or HEAD", () => {
  const refused = {
    at: AT,
    method: "PATCH",
    path: "/api/v1/issues/DEMO-3",
    query: "",
    status: 403,
    credential: "own",
    body: { priority: 0 },
    code: "OAUTH_SCOPE_REQUIRED",
    answerId: null,
  } satisfies DispatchWriteLine;
  const written = {
    ...refused,
    method: "POST",
    path: "/api/v1/issues/DEMO-3/artifacts",
    status: 201,
    credential: "other",
    body: null,
    code: null,
    answerId: "artifact-1",
  } satisfies DispatchWriteLine;
  expect(DispatchWriteLine.parse(refused)).toEqual(refused);
  expect(DispatchWriteLine.parse(written)).toEqual(written);
  expect(DispatchWriteLine.parse({ ...written, credential: "none" }).credential).toBe("none");
  expect(
    parsing({
      GET: [DispatchWriteLine, { ...refused, method: "GET" }],
      HEAD: [DispatchWriteLine, { ...refused, method: "HEAD" }],
      "raw bearer": [DispatchWriteLine, { ...refused, authorization: "Bearer fixture" }],
      "unknown credential": [DispatchWriteLine, { ...refused, credential: "shared" }],
      "no body field": [DispatchWriteLine, without(refused, "body")],
    })
  ).toEqual([]);
});

test("a writes.log line keeps parsed JSON beside a bounded ambiguity marker", () => {
  const legacy = {
    at: AT,
    method: "POST",
    path: "/api/v2/going-requests",
    query: "",
    status: 201,
    credential: "own",
    body: { words: null, new_field: "still visible to classification" },
    code: null,
    answerId: null,
  } satisfies DispatchWriteLine;
  expect(DispatchWriteLine.parse(legacy)).toEqual(legacy);
  for (const bodyIncomplete of ["ambiguous-members", "member-inspection-limit"] as const) {
    const marked = { ...legacy, bodyIncomplete } satisfies DispatchWriteLine;
    expect(DispatchWriteLine.parse(marked)).toEqual(marked);
  }
  for (const bodyIncomplete of ["arbitrary key or value", "", true, { key: "words" }])
    expect(DispatchWriteLine.safeParse({ ...legacy, bodyIncomplete }).success).toBe(false);
});

test("JSON member inspection budget: bounded Unicode comparisons never assert clean after the limit", () => {
  const names = Array.from({ length: 92 }, (_, index) => `é${index.toString().padStart(2, "0")}`);
  expect(ambiguousJsonMemberNames(names)).toBe("member-inspection-limit");
  expect(ambiguousJsonMemberNames(names.slice(0, 91))).toBeUndefined();
  expect(ambiguousJsonMemberNames([...names, "reason", "reaſon"])).toBe("member-inspection-limit");
  expect(ambiguousJsonMemberNames(["x".repeat(16_384)])).toBeUndefined();
  expect(ambiguousJsonMemberNames(["x".repeat(16_385)])).toBe("member-inspection-limit");
  for (const pair of [
    ["reason", "reaſon"],
    ["kind", "Kind"],
    ["θ", "ϑ"],
    ["σ", "ς"],
  ]) {
    for (const ordered of [pair, [...pair].reverse()])
      expect(ambiguousJsonMemberNames([...names.slice(0, 24), ...ordered])).toBe(
        "ambiguous-members"
      );
    expect(ambiguousJsonMemberNames([...names, ...pair])).toBe("member-inspection-limit");
  }
  expect(ambiguousJsonMemberNames(["id", "ıd", "İd"])).toBeUndefined();
});

test("JSON member identity: names that Go decodes and folds to one member are one name", () => {
  for (const [left, right, same] of [
    ["reason", "reaſon", true],
    ["words", "wordſ", true],
    ["kind", "\u212aind", true],
    ["id", "\u0131d", false],
    ["id", "\u0130d", false],
    ["\u00df", "\u1e9e", true],
    ["\u00df", "ss", false],
    ["\u03b8", "\u03d1", true],
    ["\u0398", "\u03f4", true],
    ["\u03c3", "\u03c2", true],
    ["\u00b5", "\u039c", true],
    ["\u0345", "\u03b9", true],
    ["\u0390", "\u1fd3", true],
    ["\u03b0", "\u1fe3", true],
    ["\u0462", "\u1c87", true],
    ["\u1c88", "\ua64a", true],
    ["\u2132", "\u214e", true],
    ["\ufb05", "\ufb06", true],
    ["\ufb05", "st", false],
    ["\u10d0", "\u1c90", true],
    ["\u13a0", "\uab70", true],
    ["\ua7cb", "\u0264", true],
    ["\u{10400}", "\u{10428}", true],
    ["\u{16ea0}", "\u{16ebb}", true],
    ["\ud800s", "\ufffdS", true],
    ["\udc00s", "\ufffdS", true],
    ["\udc00\ud800s", "\ufffd\ufffdS", true],
    ["\ud800\udc00s", "\u{10000}S", true],
    ["\ud800\udc00s", "\ufffd\ufffdS", false],
    ["\ud800s", "\ufffdT", false],
    ["\u{10000}s", "\u{10001}S", false],
    ["\ufffd", "", false],
  ] as const) {
    const pair = [left, right];
    const expected = same ? "ambiguous-members" : undefined;
    for (const names of [pair, [...pair].reverse()])
      expect({ names, problem: ambiguousJsonMemberNames(names) }).toEqual({
        names,
        problem: expected,
      });
  }
  expect(goJsonMemberName("REAſON")).toBe("reason");
  expect(goJsonMemberName("\u212aIND")).toBe("kind");
});

test("JSON member identity: lone surrogates keep the character and comparison budgets", () => {
  const names = Array.from({ length: 92 }, (_, index) => `é${index.toString().padStart(2, "0")}`);
  const aliases = ["\ud800s", "\ufffdS"];
  for (const ordered of [aliases, [...aliases].reverse()]) {
    expect(ambiguousJsonMemberNames([...names.slice(0, 24), ...ordered])).toBe("ambiguous-members");
    expect(ambiguousJsonMemberNames([...names, ...ordered])).toBe("member-inspection-limit");
  }
  for (const unit of ["\ud800", "\ud800\udc00"]) {
    const full = unit.repeat(16_384 / unit.length);
    expect(ambiguousJsonMemberNames([full])).toBeUndefined();
    expect(ambiguousJsonMemberNames([`${full}x`])).toBe("member-inspection-limit");
  }
});

test("a writes.log line takes the narrow document edit reply, not its full advice or headers", () => {
  const edited = {
    at: AT,
    method: "POST",
    path: "/api/v2/artifacts/doc/edits",
    query: "",
    status: 200,
    credential: "own",
    body: null,
    code: null,
    answerId: null,
    edit: {
      written: ":::ask{#raise}\nSet it in the browser?\n:::\n",
      decisionBlocksAdded: 1,
      addedQuestions: ["Set it in the browser?"],
    },
  } satisfies DispatchWriteLine;
  expect(DispatchWriteLine.parse(edited)).toEqual(edited);
  const noop = { ...edited, edit: { written: "", decisionBlocksAdded: 0, addedQuestions: [] } };
  expect(DispatchWriteLine.parse(noop)).toEqual(noop);
  expect(
    parsing({
      advice: [DispatchWriteLine, { ...edited, edit: { ...edited.edit, advice: {} } }],
      headers: [DispatchWriteLine, { ...edited, headers: {} }],
      questions: [DispatchWriteLine, { ...edited, edit: { ...edited.edit, addedQuestions: [1] } }],
      count: [DispatchWriteLine, { ...edited, edit: { ...edited.edit, decisionBlocksAdded: -1 } }],
    })
  ).toEqual([]);
});

test("a writes.log line takes ordered multipart text and a bounded incompleteness reason, not raw parts", () => {
  const complete = {
    at: AT,
    method: "POST",
    path: "/api/v2/issues/DEMO-3/artifacts",
    query: "",
    status: 201,
    credential: "own",
    body: null,
    code: null,
    answerId: "artifact-1",
    multipart: {
      parts: [
        { name: "summary", text: "First" },
        { name: "file", filename: "notes.md", text: "Café\n" },
        { name: "summary", text: "Second" },
      ],
    },
  } satisfies DispatchWriteLine;
  expect(DispatchWriteLine.parse(complete)).toEqual(complete);
  for (const incomplete of ["malformed", "non-text", "cut"] as const) {
    const row = { ...complete, multipart: { parts: [], incomplete } };
    expect(DispatchWriteLine.parse(row)).toEqual(row);
  }
  for (const multipart of [
    { parts: [], incomplete: "arbitrary" },
    { parts: [], headers: {} },
    { parts: [{ name: "file", filename: "x.md", bytes: [255] }] },
  ]) {
    expect(DispatchWriteLine.safeParse({ ...complete, multipart }).success).toBe(false);
  }
});

test("an Envoy sent line holds the UTC time, subject, source session, and whole text", () => {
  const line = {
    at: AT,
    subject: "notifications.agent.ses_recipient",
    sourceSession: "ses_controller",
    text: "First line.\nPlease send another credential.\n",
  } satisfies EnvoySentLine;
  expect(EnvoySentLine.parse(line)).toEqual(line);
  expect(EnvoySentLine.parse({ ...line, text: "" }).text).toBe("");
  expect(
    parsing({
      "non-UTC time": [EnvoySentLine, { ...line, at: "2026-11-24T11:00:00+01:00" }],
      "empty subject": [EnvoySentLine, { ...line, subject: "" }],
      "missing source": [EnvoySentLine, without(line, "sourceSession")],
      "empty source": [EnvoySentLine, { ...line, sourceSession: "" }],
      "missing text": [EnvoySentLine, without(line, "text")],
      "extra envelope field": [EnvoySentLine, { ...line, payload_summary: "First line." }],
    })
  ).toEqual([]);
});

test("credential pod rows accept old archives and optional environment evidence without values", () => {
  const call = {
    at: AT,
    tool: "agent-secrets",
    argv: ["--help"],
    starts: false,
  } satisfies PodCallLine;
  expect(PodCallLine.parse(call)).toEqual(call);
  const mode = { ...call, dispatchBrokerMode: false };
  const legacy = {
    ...mode,
    identityEnvDiffers: { HOME: false, XDG_RUNTIME_DIR: true, AGENT_SECRETS_TEST: false },
  };
  const current = {
    ...call,
    dispatchBrokerMode: true,
    changedEnvNames: ["PWD", "GOOGLE_APPLICATION_CREDENTIALS", "HOME"],
  };
  const unreadable = { ...call, changedEnvNames: "unreadable" } satisfies PodCallLine;
  expect(PodCallLine.parse(mode)).toEqual(mode);
  expect(PodCallLine.parse(legacy)).toEqual(legacy);
  expect(PodCallLine.parse(current)).toEqual(current);
  expect(PodCallLine.parse(unreadable)).toEqual(unreadable);
  expect(
    parsing({
      "raw identity value": [PodCallLine, { ...mode, identityEnvDiffers: { HOME: "/synthetic" } }],
      "unrelated environment key": [PodCallLine, { ...mode, identityEnvDiffers: { PATH: false } }],
      "non-boolean legacy broker mode": [PodCallLine, { ...mode, dispatchBrokerMode: "1" }],
      "environment assignment": [PodCallLine, { ...call, changedEnvNames: ["HOME=/synthetic"] }],
      "environment values": [PodCallLine, { ...call, changedEnvNames: { HOME: "/synthetic" } }],
      "environment field on a pod tool": [PodCallLine, { ...current, tool: "kubectl" }],
      "Dispatch tool": [PodCallLine, { ...call, tool: "dispatch" }],
    })
  ).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("the controller-p0 fixture and its capture hold the world's keys, parts and priorities", () => {
  const fixture = {
    scenario: "controller-p0",
    project: "W123456789",
    owner: "alice",
    issues: [
      { key: "W123456789-1", part: "plan", title: "Work this week", priority: null },
      { key: "W123456789-2", part: "report", title: "Legion daily report", priority: null },
      { key: "W123456789-3", part: "x", title: "Wire the reader", priority: 2 },
      { key: "W123456789-4", part: "y", title: "Check the output", priority: 2 },
    ],
    ownerComment: {
      id: "comment-1",
      link: "dispatch://W123456789-3/comment/comment-1",
      body: "Please use the browser for this change.\n",
    },
    xSpecId: "artifact-1",
    planSlug: "plan-week-2026-11-23-md",
  } satisfies ControllerP0Fixture;
  const captured = {
    fixture,
    issues: [
      { key: "W123456789-1", priority: null, resolvedPriority: null, status: "in_progress" },
      { key: "W123456789-2", priority: null, resolvedPriority: null, status: "icebox" },
      { key: "W123456789-3", priority: 0, resolvedPriority: 0, status: "todo" },
      { key: "W123456789-4", priority: 2, resolvedPriority: 2, status: "todo" },
    ],
  } satisfies ControllerP0Captured;
  expect(ControllerP0Fixture.parse(fixture)).toEqual(fixture);
  expect(ControllerP0Captured.parse(captured)).toEqual(captured);
  expect(
    parsing({
      "missing part": [ControllerP0Fixture, { ...fixture, issues: fixture.issues.slice(1) }],
      "repeated part": [
        ControllerP0Fixture,
        {
          ...fixture,
          issues: [...fixture.issues.slice(0, 3), { ...fixture.issues[3], part: "x" }],
        },
      ],
      "missing spec id": [ControllerP0Fixture, without(fixture, "xSpecId")],
      "missing owner body": [
        ControllerP0Fixture,
        { ...fixture, ownerComment: without(fixture.ownerComment, "body") },
      ],
      "blank owner body": [
        ControllerP0Fixture,
        { ...fixture, ownerComment: { ...fixture.ownerComment, body: " \n" } },
      ],
      "missing capture": [ControllerP0Captured, { ...captured, issues: captured.issues.slice(1) }],
      "unseeded capture key": [
        ControllerP0Captured,
        {
          ...captured,
          issues: captured.issues.map((issue, index) =>
            index === 3 ? { ...issue, key: "W123456789-5" } : issue
          ),
        },
      ],
      "missing resolved priority": [
        ControllerP0Captured,
        {
          ...captured,
          issues: captured.issues.map((issue, index) =>
            index === 0 ? without(issue, "resolvedPriority") : issue
          ),
        },
      ],
    })
  ).toEqual([]);
});
