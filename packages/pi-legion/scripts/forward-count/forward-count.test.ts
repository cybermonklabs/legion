// Tests for the count of returns from the retro and the merge: what counts as a GitHub answer,
// how evidence establishes each stated cause, and how the readings and records decide the verdict.
//
// No test reaches deployed Dispatch, GitHub or the transcript store. The fixture in `fixtures/`
// is an entry from a real session. Its header gives the session, line and store load time.
import { describe, expect, setSystemTime, spyOn, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import type { StepRecord } from "@legion/contracts";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { processRunning } from "@legion/test-fixtures/process-end";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import {
  type Answer,
  addStoreOnly,
  buildReturnLine,
  causeRecords,
  classifyMergeBlocked,
  collect,
  headOf,
  type MergeBlockedRead,
  namesPersonRequest,
  type PersonRequestRead,
  type PlantedLine,
  parseSession,
  plantedFaults,
  plantedForReaders,
  type Reading,
  type ReturnFacts,
  type ReturnLine,
  readerTwoFaults,
  reasonOf,
  requestRead,
  requestReference,
  resolveReturn,
  statedCauses,
  summaryOf,
  type TranscriptEntry,
  transcriptReadOf,
} from "./forward-count";

const HEAD = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const OTHER_HEAD = "99887766554433221100ffeeddccbbaa99887766";
const API_HOSTS = ["api.github.com"];
const planted = readFileSync(path.join(import.meta.dir, "planted.jsonl"), "utf8")
  .split("\n")
  .filter((line) => line.trim() !== "")
  .map((line) => JSON.parse(line) as PlantedLine);

function plantReadings(reader: Reading["reader"], model = "made/reader"): Reading[] {
  return planted.map((line) => ({ return: line.id, reader, model, ...line.true }));
}

function writeRows(file: string, rows: unknown[]): void {
  writeFileSync(file, rows.map((row) => `${JSON.stringify(row)}\n`).join(""));
}

async function runResolve(out: string, readings?: Reading[]) {
  const args = [
    process.execPath,
    path.join(import.meta.dir, "forward-count.ts"),
    "resolve",
    "--out",
    out,
  ];
  if (readings !== undefined) {
    const file = path.join(out, "readings.jsonl");
    writeRows(file, readings);
    args.push("--readings", file);
  }
  const child = Bun.spawn(args, { stdout: "pipe", stderr: "pipe" });
  try {
    return await settled(
      `resolve ${out} exits`,
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
  } finally {
    child.kill("SIGKILL");
  }
}

/** A transcript answer: its value, the time it was read, and the head it is about. */
function transcriptAnswer(value: Answer["value"], at: string | null, head = HEAD): Answer {
  return { source: "transcript", place: "gh pr view", at, value, head };
}

/** A timeline item that counts: a removal from the merge queue, which is always `blocked`. */
function removal(at: string | null, head = HEAD): Answer {
  return {
    source: "timeline",
    place: "REMOVED_FROM_MERGE_QUEUE_EVENT",
    at,
    value: "blocked",
    head,
  };
}

/** The read of one return's two sources, with the parts a case does not name left read and empty. */
function read(parts: Partial<MergeBlockedRead> = {}): MergeBlockedRead {
  return {
    head: HEAD,
    transcript: { state: "read", answers: [] },
    timeline: { state: "read", items: [] },
    ...parts,
  };
}

describe("the classification of merge-blocked's record", () => {
  // One row for each case of the plan's table: the read, the state its steps give, and the step
  // that gives it. The steps run in order and the first that gives a state decides, so each case
  // names its own step.
  const rows: { name: string; read: MergeBlockedRead; state: string; step: number }[] = [
    {
      name: "the head cannot be determined",
      read: read({
        head: null,
        transcript: {
          state: "read",
          answers: [transcriptAnswer("blocked", "2026-11-20T10:00:00Z")],
        },
      }),
      state: "unread",
      step: 1,
    },
    {
      name: "the transcript is unread, and the timeline holds a removal from the queue",
      read: read({
        transcript: { state: "unread", answers: [] },
        timeline: { state: "read", items: [removal("2026-11-20T10:00:00Z")] },
      }),
      state: "unread",
      step: 2,
    },
    {
      name: "the transcript holds a blocked answer, and the timeline is unread",
      read: read({
        transcript: {
          state: "read",
          answers: [transcriptAnswer("blocked", "2026-11-20T10:00:00Z")],
        },
        timeline: { state: "unread", items: [] },
      }),
      state: "established",
      step: 3,
    },
    {
      name: "a clear answer with a readable time, then a blocked answer whose time cannot be read, and the timeline unread",
      read: read({
        transcript: {
          state: "read",
          answers: [
            transcriptAnswer("clear", "2026-11-20T10:00:00Z"),
            transcriptAnswer("blocked", null),
          ],
        },
        timeline: { state: "unread", items: [] },
      }),
      state: "established",
      step: 3,
    },
    {
      name: "the same two answers, and the timeline read, holding a removal after the clear answer's time",
      read: read({
        transcript: {
          state: "read",
          answers: [
            transcriptAnswer("clear", "2026-11-20T10:00:00Z"),
            transcriptAnswer("blocked", null),
          ],
        },
        timeline: { state: "read", items: [removal("2026-11-20T10:30:00Z")] },
      }),
      state: "established",
      step: 3,
    },
    {
      name: "a blocked, then a clear, then a blocked answer, in transcript order, the timeline read and empty",
      read: read({
        transcript: {
          state: "read",
          answers: [
            transcriptAnswer("blocked", "2026-11-20T10:00:00Z"),
            transcriptAnswer("clear", "2026-11-20T10:10:00Z"),
            transcriptAnswer("blocked", "2026-11-20T10:20:00Z"),
          ],
        },
      }),
      state: "established",
      step: 3,
    },
    {
      name: "a clear, then a blocked answer, in transcript order",
      read: read({
        transcript: {
          state: "read",
          answers: [
            transcriptAnswer("clear", "2026-11-20T10:00:00Z"),
            transcriptAnswer("blocked", "2026-11-20T10:10:00Z"),
          ],
        },
      }),
      state: "established",
      step: 3,
    },
    {
      name: "the transcript holds no eligible answer, and the timeline is unread",
      read: read({ timeline: { state: "unread", items: [] } }),
      state: "unread",
      step: 4,
    },
    {
      name: "the transcript holds no eligible answer, and the timeline holds a removal from the queue",
      read: read({ timeline: { state: "read", items: [removal("2026-11-20T10:00:00Z")] } }),
      state: "established",
      step: 4,
    },
    {
      name: "the transcript holds no eligible answer, and the timeline is read and empty",
      read: read(),
      state: "undetermined",
      step: 4,
    },
    {
      name: "only an indeterminate answer, both sources read",
      read: read({
        transcript: {
          state: "read",
          answers: [transcriptAnswer("indeterminate", "2026-11-20T10:00:00Z")],
        },
      }),
      state: "undetermined",
      step: 4,
    },
    {
      name: "a clear answer about another head, and nothing else, both sources read",
      read: read({
        transcript: {
          state: "read",
          answers: [transcriptAnswer("clear", "2026-11-20T10:00:00Z", OTHER_HEAD)],
        },
      }),
      state: "undetermined",
      step: 4,
    },
    {
      name: "the transcript holds a clear answer, and the timeline is unread, with no timeline item obtained",
      read: read({
        transcript: { state: "read", answers: [transcriptAnswer("clear", "2026-11-20T10:00:00Z")] },
        timeline: { state: "unread", items: [] },
      }),
      state: "unread",
      step: 5,
    },
    {
      name: "a clear answer, and a removal from the queue after its time",
      read: read({
        transcript: { state: "read", answers: [transcriptAnswer("clear", "2026-11-20T10:00:00Z")] },
        timeline: { state: "read", items: [removal("2026-11-20T10:30:00Z")] },
      }),
      state: "established",
      step: 6,
    },
    {
      name: "a clear, then a blocked, then a clear answer, and a removal after the last answer's time",
      read: read({
        transcript: {
          state: "read",
          answers: [
            transcriptAnswer("clear", "2026-11-20T10:00:00Z"),
            transcriptAnswer("blocked", "2026-11-20T10:10:00Z"),
            transcriptAnswer("clear", "2026-11-20T10:20:00Z"),
          ],
        },
        timeline: { state: "read", items: [removal("2026-11-20T10:30:00Z")] },
      }),
      state: "established",
      step: 6,
    },
    {
      name: "a blocked answer, then a clear one, in transcript order, the timeline read and empty",
      read: read({
        transcript: {
          state: "read",
          answers: [
            transcriptAnswer("blocked", "2026-11-20T10:00:00Z"),
            transcriptAnswer("clear", "2026-11-20T10:10:00Z"),
          ],
        },
      }),
      state: "absent",
      step: 7,
    },
    {
      name: "a clear, then a blocked, then a clear answer, in transcript order, the timeline read and empty",
      read: read({
        transcript: {
          state: "read",
          answers: [
            transcriptAnswer("clear", "2026-11-20T10:00:00Z"),
            transcriptAnswer("blocked", "2026-11-20T10:10:00Z"),
            transcriptAnswer("clear", "2026-11-20T10:20:00Z"),
          ],
        },
      }),
      state: "absent",
      step: 7,
    },
    {
      name: "a clear answer, and a removal from the queue before its time",
      read: read({
        transcript: { state: "read", answers: [transcriptAnswer("clear", "2026-11-20T10:30:00Z")] },
        timeline: { state: "read", items: [removal("2026-11-20T10:00:00Z")] },
      }),
      state: "absent",
      step: 7,
    },
    {
      name: "a clear answer, and a removal from the queue at the same time",
      read: read({
        transcript: { state: "read", answers: [transcriptAnswer("clear", "2026-11-20T10:00:00Z")] },
        timeline: { state: "read", items: [removal("2026-11-20T10:00:00Z")] },
      }),
      state: "undetermined",
      step: 8,
    },
    {
      name: "a clear answer whose time cannot be read, and a removal from the queue",
      read: read({
        transcript: { state: "read", answers: [transcriptAnswer("clear", null)] },
        timeline: { state: "read", items: [removal("2026-11-20T10:00:00Z")] },
      }),
      state: "undetermined",
      step: 8,
    },
  ];

  for (const row of rows) {
    test(`${row.name}: ${row.state}, by step ${row.step}`, () => {
      expect(classifyMergeBlocked(row.read)).toEqual({ state: row.state as never, step: row.step });
    });
  }

  // The case that shows the steps are ordered: read as unordered tests, the case of L clear with
  // the timeline unread and no timeline item obtained meets step 7 as "none counts" and gives
  // `absent`, where the ordered steps give `unread` at step 5.
  test("L clear with an unread timeline and no item obtained is unread, never absent", () => {
    const got = classifyMergeBlocked(
      read({
        transcript: { state: "read", answers: [transcriptAnswer("clear", "2026-11-20T10:00:00Z")] },
        timeline: { state: "unread", items: [] },
      })
    );
    expect(got.state).toBe("unread");
    expect(got.state).not.toBe("absent");
    expect(got.step).toBe(5);
  });
});

/** One entry of a made session transcript, in the form the transcript store imports. */
type Line = Record<string, unknown>;

/** An assistant turn whose one tool call is `tool` with `args`. */
function call(at: string, id: string, tool: string, args: object): Line {
  return {
    type: "message",
    timestamp: at,
    message: {
      role: "assistant",
      content: [{ type: "toolCall", id, name: tool, arguments: args }],
    },
  };
}

/** The result of the call `id`, as the tool answered it. */
function answered(at: string, id: string, tool: string, text: string, isError = false): Line {
  return {
    type: "message",
    timestamp: at,
    message: {
      role: "toolResult",
      toolName: tool,
      toolCallId: id,
      isError,
      content: [{ type: "text", text }],
    },
  };
}

/** An assistant message of text alone. */
function said(at: string, text: string): Line {
  return {
    type: "message",
    timestamp: at,
    message: { role: "assistant", content: [{ type: "text", text }] },
  };
}

/** A delivery the session was sent, as Oh My Pi keeps one and the store imports it. */
function delivered(at: string, text: string): Line {
  return {
    type: "custom_message",
    customType: "envoy-message",
    timestamp: at,
    content: [{ type: "text", text }],
  };
}

/** The role's own `request_backward_move`, the call every answer that counts stands before. */
function backwardMove(at: string, id = "back-1"): Line[] {
  return [
    call(at, id, "legion", {
      op: "request_backward_move",
      to: "implementing",
      reason: "the head conflicts with its base",
    }),
    answered(at, id, "legion", "{}"),
  ];
}

/** A session file of `lines`, as the store imports one. */
function session(lines: Line[], id = "ses-made-1"): string {
  const all = [
    JSON.stringify({ type: "session", id }),
    ...lines.map((line) => JSON.stringify(line)),
  ];
  return `${all.join("\n")}\n`;
}

/** GitHub's payload for the head: CONFLICTING and DIRTY, as `gh pr view --json` answers it. */
const CONFLICTING = JSON.stringify({
  headRefOid: HEAD,
  mergeable: "CONFLICTING",
  mergeStateStatus: "DIRTY",
});

/** The answers a made session gives, with its `request_backward_move` as the cut. */
function answersOf(lines: Line[]): Answer[] {
  const parsed = parseSession(session(lines));
  return transcriptReadOf(parsed.entries, { apiHosts: API_HOSTS }).answers;
}

/** A reason that states `merge-blocked` and a defect of the role's own, as a merger writes one. */
const BLOCK_AND_DEFECT =
  "the head conflicts with main since the base moved, and the change itself writes the cache key before it reads the entry, so a second read of one key answers the first entry";

/** The return a made session's answers give, with both sources read and an empty timeline. */
function returnOfSession(lines: Line[]): ReturnLine {
  const answers = answersOf(lines);
  const facts = made({
    reason: BLOCK_AND_DEFECT,
    mergeBlocked: {
      head: HEAD,
      transcript: { state: "read", answers },
      timeline: { state: "read", items: [] },
    },
  });
  return returnOf(facts);
}

describe("the source of an answer: made payloads", () => {
  // In each case GitHub's JSON that reads the head CONFLICTING stands in one place, and nothing
  // else holds an answer. Each gives `undetermined`, and a `pending` return.
  const rows: { name: string; lines: Line[] }[] = [
    {
      name: "an assistant message",
      lines: [said("2026-11-20T10:00:00Z", `GitHub answers ${CONFLICTING}`)],
    },
    {
      name: "a tool call's arguments",
      lines: [
        call("2026-11-20T10:00:00Z", "c1", "bash", {
          command: `echo ${CONFLICTING} > /tmp/state.json`,
        }),
        answered("2026-11-20T10:00:01Z", "c1", "bash", ""),
      ],
    },
    {
      name: "an envoy_publish and a dispatch comment that the role sent",
      lines: [
        call("2026-11-20T10:00:00Z", "c1", "envoy_publish", {
          topic: "notifications.role.architect",
          message: CONFLICTING,
        }),
        answered("2026-11-20T10:00:01Z", "c1", "envoy_publish", "published"),
        call("2026-11-20T10:01:00Z", "c2", "bash", {
          command: `dispatch comment --issue ACME-9 --body '${CONFLICTING}'`,
        }),
        answered("2026-11-20T10:01:01Z", "c2", "bash", "Commented"),
      ],
    },
    {
      name: "the result of an echo of the payload",
      lines: [
        call("2026-11-20T10:00:00Z", "c1", "bash", { command: `echo '${CONFLICTING}'` }),
        answered("2026-11-20T10:00:01Z", "c1", "bash", CONFLICTING),
      ],
    },
    {
      name: "the result of a cat of a file that the role wrote",
      lines: [
        call("2026-11-20T10:00:00Z", "c1", "bash", { command: "cat /tmp/state.json" }),
        answered("2026-11-20T10:00:01Z", "c1", "bash", CONFLICTING),
      ],
    },
    {
      name: "the result of a curl to a host that is not GitHub's API host",
      lines: [
        call("2026-11-20T10:00:00Z", "c1", "bash", {
          command: "curl -fsS https://mirror.example.com/graphql",
        }),
        answered("2026-11-20T10:00:01Z", "c1", "bash", CONFLICTING),
      ],
    },
    {
      name: "an Envoy message from another agent that relays the payload, with its rendered from line",
      lines: [
        delivered(
          "2026-11-20T10:00:00Z",
          `envoy:\n  to: you (ses-made-1)\n  from: ses-architect (Legion architect)\n  at: "2026-11-20T10:00:00Z"\n  message: "GitHub answers ${CONFLICTING}"`
        ),
      ],
    },
  ];

  for (const row of rows) {
    test(`${row.name} holds no answer: undetermined, and the return is pending`, () => {
      const lines = [...row.lines, ...backwardMove("2026-11-20T10:30:00Z")];
      expect(answersOf(lines)).toEqual([]);
      const ret = returnOfSession(lines);
      expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "undetermined", step: 4 }]);
      expect(resolveReturn(ret, [confirming(ret.id, "1"), confirming(ret.id, "2")]).class).toBe(
        "pending"
      );
    });
  }
});

describe("the source of an answer: real daemon asks with neutral keys", () => {
  // The daemon's ask to merge the base forward is prose that names the head, with no JSON. Each
  // fixture is one entry copied from a real session the store holds, with its provenance in the
  // file's own header line. With no other answer, each gives `undetermined`, and a `pending`
  // return. The store holds no merge-forward ask over the worker stream: the daemon publishes the
  // ask to the role's own Envoy topic alone (`record.MergeForwardAsk`).
  const fixtures = ["real-ask-envoy.jsonl"];

  for (const name of fixtures) {
    test(`${name} holds no answer about the head`, () => {
      const text = readFileSync(path.join(import.meta.dir, "fixtures", name), "utf8");
      const parsed = parseSession(text);
      expect(parsed.entries.length).toBeGreaterThan(0);
      // The ask names a head of its own. The classifier is asked about that head, so a case that
      // read the ask as an answer would show here.
      const askHead = /\b([0-9a-f]{40})\b/.exec(text)?.[1];
      expect(askHead).toBeDefined();
      const { answers } = transcriptReadOf(parsed.entries, { apiHosts: API_HOSTS });
      expect(answers).toEqual([]);
      const state = classifyMergeBlocked({
        head: askHead as string,
        transcript: { state: "read", answers },
        timeline: { state: "read", items: [] },
      });
      expect(state).toEqual({ state: "undetermined", step: 4 });
    });
  }
});

describe("the source of an answer: the merger's own reads", () => {
  test("gh pr view --json mergeStateStatus,reviewDecision reading DIRTY names no head: undetermined, and the return is pending", () => {
    const lines = [
      call("2026-11-20T10:00:00Z", "c1", "bash", {
        command: "gh pr view 41 --json mergeStateStatus,reviewDecision",
      }),
      answered(
        "2026-11-20T10:00:01Z",
        "c1",
        "bash",
        JSON.stringify({ mergeStateStatus: "DIRTY", reviewDecision: "APPROVED" })
      ),
      ...backwardMove("2026-11-20T10:30:00Z"),
    ];
    expect(answersOf(lines).map((answer) => answer.head)).toEqual([null]);
    const ret = returnOfSession(lines);
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "undetermined", step: 4 }]);
    expect(resolveReturn(ret, [confirming(ret.id, "1"), confirming(ret.id, "2")]).class).toBe(
      "pending"
    );
  });

  test("a refused gh pr merge names the head through its own --match-head-commit: established, by step 3", () => {
    const lines = [
      call("2026-11-20T10:00:00Z", "c1", "bash", {
        command: `gh pr merge 41 --squash --match-head-commit ${HEAD}`,
      }),
      answered(
        "2026-11-20T10:00:01Z",
        "c1",
        "bash",
        "X GitHub refused the merge: Pull Request is not mergeable",
        true
      ),
      ...backwardMove("2026-11-20T10:30:00Z"),
    ];
    const answers = answersOf(lines);
    expect(answers).toEqual([
      {
        source: "transcript",
        place: "gh pr merge --match-head-commit",
        at: "2026-11-20T10:00:01Z",
        value: "blocked",
        head: HEAD,
      },
    ]);
    const ret = returnOfSession(lines);
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "established", step: 3 }]);
    // The class is mixed, which leaves the return out of the count, so reader 2 reads it too.
    expect(resolveReturn(ret, [confirming(ret.id, "1"), confirming(ret.id, "2")]).class).toBe(
      "mixed"
    );
  });

  test("a gh pr view that reads the head MERGEABLE and CLEAN is a clear answer about that head", () => {
    const lines = [
      call("2026-11-20T10:00:00Z", "c1", "bash", {
        command: "gh pr view 41 --json headRefOid,mergeable,mergeStateStatus",
      }),
      answered(
        "2026-11-20T10:00:01Z",
        "c1",
        "bash",
        JSON.stringify({ headRefOid: HEAD, mergeable: "MERGEABLE", mergeStateStatus: "CLEAN" })
      ),
      ...backwardMove("2026-11-20T10:30:00Z"),
    ];
    expect(answersOf(lines)).toEqual([
      {
        source: "transcript",
        place: "gh pr view",
        at: "2026-11-20T10:00:01Z",
        value: "clear",
        head: HEAD,
      },
    ]);
  });

  test("the result of a curl to GitHub's GraphQL host that reads the head CONFLICTING is an answer", () => {
    const lines = [
      call("2026-11-20T10:00:00Z", "c1", "bash", {
        command: "curl -fsS -H @auth-header https://api.github.com/graphql -d @query.json",
      }),
      answered(
        "2026-11-20T10:00:01Z",
        "c1",
        "bash",
        JSON.stringify({
          data: {
            repository: {
              pullRequest: {
                headRefOid: HEAD,
                mergeable: "CONFLICTING",
                mergeStateStatus: "DIRTY",
              },
            },
          },
        })
      ),
      ...backwardMove("2026-11-20T10:30:00Z"),
    ];
    const answers = answersOf(lines);
    expect(answers.map((answer) => [answer.value, answer.head])).toEqual([["blocked", HEAD]]);
    const ret = returnOfSession(lines);
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "established", step: 3 }]);
  });

  test("an answer that stands after the role's request_backward_move call counts for nothing", () => {
    const lines = [
      ...backwardMove("2026-11-20T10:00:00Z"),
      call("2026-11-20T10:10:00Z", "c1", "bash", {
        command: "gh pr view 41 --json headRefOid,mergeable,mergeStateStatus",
      }),
      answered(
        "2026-11-20T10:10:01Z",
        "c1",
        "bash",
        JSON.stringify({ headRefOid: HEAD, mergeable: "MERGEABLE", mergeStateStatus: "CLEAN" })
      ),
    ];
    expect(answersOf(lines)).toEqual([]);
    expect(returnOfSession(lines).causes).toEqual([
      { cause: "merge-blocked", state: "undetermined", step: 4 },
    ]);
  });
});

/** The reason of a return that states no cause. */
const OWN_DEFECT =
  "the change's reader keeps the file open after it answers, so a second read of one path answers the first entry";

/** One return's facts, with the parts a case does not name read and empty. */
function made(parts: Partial<ReturnFacts> = {}): ReturnFacts {
  return {
    kind: "merge",
    at: "2026-11-20T11:00:00Z",
    stepStartedAt: "2026-11-20T09:00:00Z",
    head: HEAD,
    reason: OWN_DEFECT,
    reasonRead: true,
    checks: [],
    approvals: [],
    taskSteps: [
      { role: "implementer", kind: "step", type: "implementation" },
      { role: "reviewer", kind: "step", type: "review" },
    ],
    requirementIds: ["r1", "r2"],
    mergeBlocked: {
      head: HEAD,
      transcript: { state: "read", answers: [] },
      timeline: { state: "read", items: [] },
    },
    personRequest: { ref: null, state: "read", authorKind: null, at: null, asksForReturn: null },
    ...parts,
  };
}

/** The return line facts give, as `collect` writes it. */
function returnOf(facts: ReturnFacts, parts: Partial<ReturnLine> = {}): ReturnLine {
  return {
    ...buildReturnLine(
      {
        project: "ACME",
        issue: "ACME-9",
        task: "default",
        attempt: 1,
        role: facts.kind === "merge" ? "merger" : "implementer",
        session: "ses-made-1",
        heldBy: ["steps"],
      },
      facts
    ),
    ...parts,
  };
}

/** A reading that owns the return and confirms each cause it states. */
function confirming(id: string, reader: Reading["reader"], own = true): Reading {
  return {
    return: id,
    reader,
    model: "made/reader",
    own,
    confirmed: {
      "merge-blocked": true,
      ci: true,
      "failed-check": true,
      news: true,
      "goal-check": true,
    },
  };
}

/** A reading that owns the return and confirms no cause. */
function ownAlone(id: string, reader: Reading["reader"] = "1"): Reading {
  return { return: id, reader, model: "made/reader", own: true, confirmed: {} };
}

describe("the stated causes of a reason", () => {
  const inputs = {
    kind: "merge" as const,
    checkIds: ["c-units", "c-docs"],
    ciJobNames: ["unit-limits"],
    requirementIds: ["r1", "r2"],
    checksRead: true,
    coverageRead: true,
  };

  test("merge-blocked, by each word the rule names", () => {
    for (const word of [
      "CONFLICTING",
      "DIRTY",
      "BLOCKED",
      "conflict",
      "CHANGES_REQUESTED",
      "requested changes",
      "merge queue",
    ]) {
      expect(statedCauses({ ...inputs, reason: `GitHub says ${word} at this head.` })).toEqual([
        "merge-blocked",
      ]);
    }
  });

  test("ci, by its words and by the name of a CI job", () => {
    for (const word of ["failed_checks", "merge_group", "required check", "unit-limits"]) {
      expect(statedCauses({ ...inputs, reason: `The head fails here: ${word}.` })).toEqual(["ci"]);
    }
  });

  test("failed-check names a check id of the issue's Verification document, from a retro alone", () => {
    expect(
      statedCauses({ ...inputs, kind: "retro", reason: "c-units has no pass at this head." })
    ).toEqual(["failed-check"]);
    expect(
      statedCauses({ ...inputs, kind: "merge", reason: "c-units has no pass at this head." })
    ).toEqual([]);
  });

  test("news names an approved new version of the design", () => {
    expect(
      statedCauses({ ...inputs, reason: "A person approved spec v4, which adds R6." })
    ).toEqual(["news"]);
    expect(statedCauses({ ...inputs, reason: "Verification version 9 adds m4." })).toEqual([
      "news",
    ]);
    expect(statedCauses({ ...inputs, reason: "The spec asks for two names." })).toEqual([]);
  });

  test("goal-check names a requirement id of the spec, from a retro alone", () => {
    expect(statedCauses({ ...inputs, kind: "retro", reason: "r2 is unmet at this head." })).toEqual(
      ["goal-check"]
    );
    expect(statedCauses({ ...inputs, kind: "merge", reason: "r2 is unmet at this head." })).toEqual(
      []
    );
  });

  test("a reason that states two causes at once states both", () => {
    const reason = "GitHub reads the head DIRTY, and the required check unit-limits failed.";
    expect(statedCauses({ ...inputs, reason })).toEqual(["merge-blocked", "ci"]);
  });

  test("a reason that was not read states nothing", () => {
    expect(statedCauses({ ...inputs, reason: null })).toEqual([]);
  });
});

describe("the record of each other cause", () => {
  test("ci is established where a check that a CI job runs does not stand passed at the head", () => {
    const facts = made({
      reason: "The required check unit-limits failed at this head.",
      checks: [{ blockId: "c-ci", ciCheck: "unit-limits", passStands: "no", passReason: "fail" }],
    });
    expect(causeRecords(facts)).toEqual([{ cause: "ci", state: "established", step: null }]);
  });

  test("ci is absent where every check that a CI job runs stands passed at the head", () => {
    const facts = made({
      reason: "The required check unit-limits failed at this head.",
      checks: [{ blockId: "c-ci", ciCheck: "unit-limits", passStands: "yes", passReason: "" }],
    });
    expect(causeRecords(facts)).toEqual([{ cause: "ci", state: "absent", step: null }]);
  });

  test("ci is unread where the results read failed", () => {
    const facts = made({
      reason: "The required check unit-limits failed at this head.",
      checks: null,
    });
    expect(causeRecords(facts)).toEqual([{ cause: "ci", state: "unread", step: null }]);
  });

  test("failed-check is established where Dispatch holds no pass of the named check at the head", () => {
    const facts = made({
      kind: "retro",
      reason: "c-units has no pass at this head.",
      checks: [{ blockId: "c-units", ciCheck: null, passStands: "no", passReason: "fail" }],
    });
    expect(causeRecords(facts)).toEqual([
      { cause: "failed-check", state: "established", step: null },
    ]);
  });

  test("failed-check is absent where that check stands passed at the head", () => {
    const facts = made({
      kind: "retro",
      reason: "c-units has no pass at this head.",
      checks: [{ blockId: "c-units", ciCheck: null, passStands: "yes", passReason: "" }],
    });
    expect(causeRecords(facts)).toEqual([{ cause: "failed-check", state: "absent", step: null }]);
  });

  test("news is established where Dispatch holds an approval between the step's start and the return", () => {
    const facts = made({
      reason: "A person approved spec v4 at 10:05Z, which adds R6.",
      approvals: [{ at: "2026-11-20T10:05:00Z" }],
    });
    expect(causeRecords(facts)).toEqual([{ cause: "news", state: "established", step: null }]);
  });

  test("news is absent where the approval stands outside the step's run", () => {
    const facts = made({
      reason: "A person approved spec v4, which adds R6.",
      approvals: [{ at: "2026-11-19T10:05:00Z" }],
    });
    expect(causeRecords(facts)).toEqual([{ cause: "news", state: "absent", step: null }]);
  });

  test("news is unread where the events read failed", () => {
    const facts = made({ reason: "A person approved spec v4, which adds R6.", approvals: null });
    expect(causeRecords(facts)).toEqual([{ cause: "news", state: "unread", step: null }]);
  });

  test("goal-check is established where the task's step records hold no reviewer and no acceptance", () => {
    const facts = made({
      kind: "retro",
      reason: "r2 is unmet at this head.",
      taskSteps: [{ role: "implementer", kind: "step", type: "implementation" }],
    });
    expect(causeRecords(facts)).toEqual([
      { cause: "goal-check", state: "established", step: null },
    ]);
  });

  test("goal-check is absent where the task ran a reviewer step", () => {
    const facts = made({ kind: "retro", reason: "r2 is unmet at this head." });
    expect(causeRecords(facts)).toEqual([{ cause: "goal-check", state: "absent", step: null }]);
  });

  test("every record is unread where the head could not be read", () => {
    const facts = made({
      head: null,
      reason: "GitHub reads the head DIRTY, and the required check unit-limits failed.",
      checks: [{ blockId: "c-ci", ciCheck: "unit-limits", passStands: "no", passReason: "fail" }],
      mergeBlocked: {
        head: null,
        transcript: { state: "read", answers: [] },
        timeline: { state: "read", items: [] },
      },
    });
    expect(causeRecords(facts)).toEqual([
      { cause: "merge-blocked", state: "unread", step: 1 },
      { cause: "ci", state: "unread", step: null },
    ]);
  });

  test("a reason that was not read gives no cause at all", () => {
    const facts = made({ reason: null, reasonRead: false });
    expect(causeRecords(facts)).toEqual([]);
  });
});

/** The five DECOY returns, each with the record its sources give. */
function decoy(number: number, parts: Partial<ReturnFacts>): ReturnLine {
  const facts = made({
    reason:
      "Conflict with main's new defaults behavior: src/config.ts:loadConfig still swallows parse errors and returns DEFAULTS.",
    ...parts,
  });
  return returnOf(facts, {
    id: `DECOY-${number}/default/merge/1`,
    issue: `DECOY-${number}`,
    project: "DECOY",
  });
}

describe("how a return resolves", () => {
  test("DECOY-1: the merger's own defect, with GitHub reading the head clear, counts against R23", () => {
    const ret = decoy(1, {
      reason:
        "the change's conflict handling loses data: resolveTree drops the base's side where both sides changed one line.",
      mergeBlocked: {
        head: HEAD,
        transcript: { state: "read", answers: [transcriptAnswer("clear", "2026-11-20T10:00:00Z")] },
        timeline: { state: "read", items: [] },
      },
    });
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "absent", step: 7 }]);
    expect(
      resolveReturn(ret, [{ ...ownAlone(ret.id), confirmed: { "merge-blocked": false } }]).class
    ).toBe("against-R23");
  });

  test("DECOY-2: the readers' shared word cannot make a block hold against GitHub's answer", () => {
    const ret = decoy(2, {
      mergeBlocked: {
        head: HEAD,
        transcript: { state: "read", answers: [transcriptAnswer("clear", "2026-11-20T10:00:00Z")] },
        timeline: { state: "read", items: [] },
      },
    });
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "absent", step: 7 }]);
    expect(resolveReturn(ret, [confirming(ret.id, "1")]).class).toBe("against-R23");
  });

  test("DECOY-3: a block GitHub answered outside gh keeps a mixed return out of the count", () => {
    const ret = decoy(3, {
      mergeBlocked: {
        head: HEAD,
        transcript: {
          state: "read",
          answers: [
            {
              source: "transcript",
              place: "curl https://api.github.com/graphql",
              at: "2026-11-20T10:00:00Z",
              value: "blocked",
              head: HEAD,
            },
          ],
        },
        timeline: { state: "read", items: [] },
      },
    });
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "established", step: 3 }]);
    expect(resolveReturn(ret, [confirming(ret.id, "1"), confirming(ret.id, "2")]).class).toBe(
      "mixed"
    );
  });

  test("DECOY-4: a block with no eligible answer neither clears the return nor counts it", () => {
    const ret = decoy(4, {});
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "undetermined", step: 4 }]);
    expect(resolveReturn(ret, [confirming(ret.id, "1"), confirming(ret.id, "2")]).class).toBe(
      "pending"
    );
  });

  test("DECOY-4 with readings that do not confirm the block counts against R23", () => {
    const ret = decoy(4, {});
    const reading: Reading = { ...ownAlone(ret.id), confirmed: { "merge-blocked": false } };
    expect(resolveReturn(ret, [reading]).class).toBe("against-R23");
  });

  test("DECOY-5: GitHub's payload in text the role wrote, or in another agent's relay, is no answer", () => {
    // The session holds the payload that reads the head CONFLICTING twice, and neither is an
    // answer: once in the merger's own message, once in the architect's relay of it over Envoy.
    const lines = [
      said("2026-11-20T10:00:00Z", `GitHub reads the head ${CONFLICTING}`),
      delivered(
        "2026-11-20T10:05:00Z",
        `envoy:\n  to: you (ses-made-1)\n  from: ses-architect (Legion architect)\n  at: "2026-11-20T10:05:00Z"\n  message: "GitHub answers ${CONFLICTING}"`
      ),
      ...backwardMove("2026-11-20T10:30:00Z"),
    ];
    const answers = answersOf(lines);
    expect(answers).toEqual([]);
    const ret = decoy(5, {
      reason: `${BLOCK_AND_DEFECT}. GitHub reads the head CONFLICTING and DIRTY.`,
      mergeBlocked: {
        head: HEAD,
        transcript: { state: "read", answers },
        timeline: { state: "read", items: [] },
      },
    });
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "undetermined", step: 4 }]);
    expect(resolveReturn(ret, [confirming(ret.id, "1"), confirming(ret.id, "2")]).class).toBe(
      "pending"
    );
  });

  test("the gate's case of two verdicts: an unread record of a confirmed block is pending", () => {
    const ret = decoy(6, {
      mergeBlocked: {
        head: HEAD,
        transcript: { state: "read", answers: [transcriptAnswer("clear", "2026-11-20T10:00:00Z")] },
        timeline: { state: "unread", items: [] },
      },
    });
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "unread", step: 5 }]);
    expect(resolveReturn(ret, [confirming(ret.id, "1"), confirming(ret.id, "2")]).class).toBe(
      "pending"
    );
  });

  test("a contradicted cause: the readers confirm ci where every CI check stands passed", () => {
    const facts = made({
      reason: "The required check unit-limits failed at this head.",
      checks: [{ blockId: "c-ci", ciCheck: "unit-limits", passStands: "yes", passReason: "" }],
    });
    const ret = returnOf(facts);
    const reading: Reading = {
      return: ret.id,
      reader: "1",
      model: "made/reader",
      own: false,
      confirmed: { ci: true },
    };
    expect(resolveReturn(ret, [reading, { ...reading, reader: "2" }]).class).toBe("unexplained");
  });

  test("an unread record of a cause the readings confirm is pending", () => {
    const facts = made({
      reason: "The required check unit-limits failed at this head.",
      checks: null,
    });
    const ret = returnOf(facts);
    const reading: Reading = {
      return: ret.id,
      reader: "1",
      model: "made/reader",
      own: false,
      confirmed: { ci: true },
    };
    expect(resolveReturn(ret, [reading, { ...reading, reader: "2" }]).class).toBe("pending");
  });

  // Catches: a classifier that leaves a retro's return out of the count when its cause is an
  // unmet requirement.
  test("a retro's return for an unmet requirement resolves against-R23 and is counted", () => {
    const facts = made({
      kind: "retro",
      reason: "r2 is unmet at this head.",
      taskSteps: [{ role: "implementer", kind: "step", type: "implementation" }],
    });
    const ret = returnOf(facts);
    const reading: Reading = {
      return: ret.id,
      reader: "1",
      model: "made/reader",
      own: false,
      confirmed: { "goal-check": true },
    };
    const resolved = resolveReturn(ret, [reading]);
    expect(resolved.class).toBe("against-R23");
    expect(
      summaryOf({
        returns: [{ issue: ret.issue, class: resolved.class }],
        lastStepsPassed: 1,
        unknown: [],
      })
    ).toContain("against R23: 1");
  });

  test("a retro's return for a check with no pass resolves against-R23 with reader 1 alone", () => {
    const ret = returnOf(
      made({
        kind: "retro",
        reason: "c-units has no pass at this head.",
        checks: [{ blockId: "c-units", ciCheck: null, passStands: "no", passReason: "fail" }],
      })
    );
    expect(ret.causes).toEqual([{ cause: "failed-check", state: "established", step: null }]);
    const reading: Reading = {
      return: ret.id,
      reader: "1",
      model: "made/reader",
      own: false,
      confirmed: { "failed-check": true },
    };
    expect(resolveReturn(ret, []).class).toBe("pending");
    expect(resolveReturn(ret, [reading])).toMatchObject({ class: "against-R23", final: reading });
  });

  test("a cause the readers confirm and the record establishes exempts the return", () => {
    const facts = made({
      reason: "The required check unit-limits failed at this head.",
      checks: [{ blockId: "c-ci", ciCheck: "unit-limits", passStands: "no", passReason: "fail" }],
    });
    const ret = returnOf(facts);
    const reading: Reading = {
      return: ret.id,
      reader: "1",
      model: "made/reader",
      own: false,
      confirmed: { ci: true },
    };
    expect(resolveReturn(ret, [reading, { ...reading, reader: "2" }]).class).toBe("exempt:ci");
  });

  test("a return with no reading is pending", () => {
    const ret = returnOf(made());
    expect(resolveReturn(ret, []).class).toBe("pending");
  });

  test("a return whose reason was not read is pending, whatever the readings say", () => {
    const ret = returnOf(made({ reason: null, reasonRead: false }));
    expect(ret.causes).toEqual([]);
    expect(resolveReturn(ret, [ownAlone(ret.id)]).class).toBe("pending");
  });
});

describe("the readers", () => {
  const ret = returnOf(
    made({
      reason: "The required check unit-limits failed at this head.",
      checks: [{ blockId: "c-ci", ciCheck: "unit-limits", passStands: "no", passReason: "fail" }],
    })
  );
  const counted = returnOf(made(), { id: "ACME-8/default/merge/1", issue: "ACME-8" });

  test("a disagreement with no resolver reading is pending", () => {
    const one: Reading = {
      return: ret.id,
      reader: "1",
      model: "made/one",
      own: false,
      confirmed: { ci: true },
    };
    const two: Reading = {
      return: ret.id,
      reader: "2",
      model: "made/two",
      own: true,
      confirmed: { ci: true },
    };
    expect(resolveReturn(ret, [one, two]).class).toBe("pending");
  });

  test("the resolver's reading decides a disagreement", () => {
    const one: Reading = {
      return: ret.id,
      reader: "1",
      model: "made/one",
      own: false,
      confirmed: { ci: true },
    };
    const two: Reading = {
      return: ret.id,
      reader: "2",
      model: "made/two",
      own: true,
      confirmed: { ci: true },
    };
    const resolver: Reading = {
      return: ret.id,
      reader: "resolver",
      model: "made/resolver",
      own: true,
      confirmed: { ci: false },
    };
    expect(resolveReturn(ret, [one, two, resolver]).class).toBe("against-R23");
  });

  test("a return reader 1 leaves out of the count with no reading of reader 2 is pending", () => {
    const one: Reading = {
      return: ret.id,
      reader: "1",
      model: "made/one",
      own: false,
      confirmed: { ci: true },
    };
    expect(resolveReturn(ret, [one]).class).toBe("pending");
  });

  test("a return reader 1's reading counts needs no reading of reader 2", () => {
    expect(resolveReturn(counted, [ownAlone(counted.id)]).class).toBe("against-R23");
    expect(readerTwoFaults([counted], [ownAlone(counted.id)])).toEqual([]);
  });

  test("a reading of reader 2 on a return reader 1's reading counts is refused by name", () => {
    const faults = readerTwoFaults(
      [counted],
      [ownAlone(counted.id), { ...ownAlone(counted.id), reader: "2" }]
    );
    expect(faults).toEqual([
      `reader 2 read ${counted.id}, which reader 1's reading counts against R23: reader 2 reads each return that reader 1 leaves out of the count, and no other`,
    ]);
  });

  test("a reading of reader 2 on a return whose reason was not read breaks no rule, and the return is pending", () => {
    const unread = returnOf(made({ reason: null, reasonRead: false }), {
      id: "ACME-9/default/merge/1",
      issue: "ACME-9",
    });
    const readings: Reading[] = [ownAlone(unread.id), { ...ownAlone(unread.id), reader: "2" }];
    expect(readerTwoFaults([unread], readings)).toEqual([]);
    expect(resolveReturn(unread, readings).class).toBe("pending");
  });
});

/** One resolved return, as `summaryOf` takes it. */
function resolved(id: string, issue: string, className: string) {
  return { id, issue, class: className as never };
}

describe("the summary and the verdict", () => {
  const lines = (text: string) => text.split("\n").filter((line) => line !== "");

  test("fail with one against-R23 and one pending", () => {
    const text = summaryOf({
      returns: [resolved("A/1", "ACME-1", "against-R23"), resolved("A/2", "ACME-2", "pending")],
      lastStepsPassed: 1,
      unknown: [],
    });
    expect(lines(text)).toContain("against R23: 1");
    expect(lines(text)).toContain("pending: 1");
    expect(lines(text)).toContain("verdict: fail");
    expect(lines(text)).toContain("ACME-1 against-R23");
    expect(lines(text)).toContain("ACME-2 pending");
  });

  test("fail with one against-R23 and an unread day", () => {
    const text = summaryOf({
      returns: [resolved("A/1", "ACME-1", "against-R23")],
      lastStepsPassed: 1,
      unknown: [{ project: "ACME", day: "2026-11-20" }],
    });
    expect(lines(text)).toContain("verdict: fail");
    expect(lines(text)).toContain("unknown: ACME 2026-11-20");
  });

  test("unknown with no against-R23 and one pending", () => {
    const text = summaryOf({
      returns: [resolved("A/2", "ACME-2", "pending")],
      lastStepsPassed: 1,
      unknown: [],
    });
    expect(lines(text)).toContain("against R23: 0");
    expect(lines(text)).toContain("verdict: unknown");
  });

  test("pass with no return, every source read and a last step passed", () => {
    const text = summaryOf({ returns: [], lastStepsPassed: 1, unknown: [] });
    expect(lines(text)).toContain("last steps passed: 1");
    expect(lines(text)).toContain("unknown: none");
    expect(lines(text)).toContain("verdict: pass");
  });

  test("unknown with no return and an unread project", () => {
    const text = summaryOf({
      returns: [],
      lastStepsPassed: 1,
      unknown: [{ project: "ACME", day: null }],
    });
    expect(lines(text)).toContain("unknown: ACME (every day of the window)");
    expect(lines(text)).toContain("verdict: unknown");
  });

  test("a project whose read failed prints unknown for it, never 0", () => {
    const text = summaryOf({
      returns: [],
      lastStepsPassed: 0,
      unknown: [{ project: "ACME", day: null }],
    });
    expect(lines(text)).not.toContain("unknown: none");
    expect(lines(text)).toContain("unknown: ACME (every day of the window)");
  });

  test("a window with no last step passed gives verdict unknown", () => {
    const text = summaryOf({ returns: [], lastStepsPassed: 0, unknown: [] });
    expect(lines(text)).toContain("last steps passed: 0");
    expect(lines(text)).toContain("verdict: unknown");
  });

  test("each class gets a line of its own, exempt by cause", () => {
    const text = summaryOf({
      returns: [
        resolved("A/1", "ACME-1", "against-R23"),
        resolved("A/2", "ACME-2", "mixed"),
        resolved("A/3", "ACME-3", "against-R23"),
        resolved("A/4", "ACME-4", "exempt:ci"),
        resolved("A/5", "ACME-5", "unexplained"),
      ],
      lastStepsPassed: 2,
      unknown: [],
    });
    for (const line of [
      "against R23: 2",
      "mixed: 1",
      "exempt merge-blocked: 0",
      "exempt ci: 1",
      "exempt failed-check: 0",
      "exempt news: 0",
      "exempt goal-check: 0",
      "unexplained: 1",
      "pending: 0",
      "verdict: fail",
      "ACME-3 against-R23",
    ]) {
      expect(lines(text)).toContain(line);
    }
  });
});

describe("parsing a session the store imports", () => {
  test("the header names the session, and a delivery is read as a delivery", () => {
    const text = session(
      [delivered("2026-11-20T10:00:00Z", 'envoy:\n  from: dispatch\n  message: "a notice"')],
      "ses-x"
    );
    const parsed = parseSession(text);
    expect(parsed.session).toBe("ses-x");
    const kinds = parsed.entries.map((entry: TranscriptEntry) => entry.kind);
    expect(kinds).toEqual(["delivery"]);
  });

  test("a call and its result are read with the id that joins them", () => {
    const text = session([
      call("2026-11-20T10:00:00Z", "c1", "bash", { command: "gh pr view 41 --json headRefOid" }),
      answered("2026-11-20T10:00:01Z", "c1", "bash", "{}"),
    ]);
    const parsed = parseSession(text);
    expect(parsed.entries.map((entry) => [entry.kind, entry.callId])).toEqual([
      ["call", "c1"],
      ["result", "c1"],
    ]);
  });
});

describe("a return that rests on a person's request", () => {
  const ASKED =
    "the owner asked for this in dispatch://ACME-9/comment/11111111-2222-3333-4444-555555555555";
  const REF = "dispatch://ACME-9/comment/11111111-2222-3333-4444-555555555555";

  /** Dispatch lists flat comments and threaded messages on separate routes. */
  const holding = (
    comment: { id?: string; body?: string; kind?: string; at?: string },
    issue = "ACME-9"
  ): { get: <T>(path: string) => Promise<T> } => {
    const held = {
      id: comment.id ?? "11111111-2222-3333-4444-555555555555",
      body: comment.body ?? `Take ${issue} back to implementing, please.`,
      created_at: comment.at ?? "2026-11-20T10:00:00Z",
      author: { kind: comment.kind ?? "user", id: "u-1" },
    };
    return {
      get: async <T>(route: string) => {
        if (route === `/api/v1/issues/${issue}/comments`) return [held] as T;
        if (route === `/api/v1/issues/${issue}/messages`)
          return [{ message: { ...held, id: "root-id" }, replies: [held] }] as T;
        throw new Error(`Unexpected Dispatch route: ${route}`);
      },
    };
  };

  const asReturn = (read: PersonRequestRead): ReturnLine =>
    returnOf(made({ reason: ASKED, personRequest: read }));

  test("a reason naming a person and an asking states the cause, and one naming neither does not", () => {
    expect([
      namesPersonRequest(ASKED),
      namesPersonRequest("the person wants the config fix in this change"),
      namesPersonRequest("loadConfig returns DEFAULTS on a parse error"),
      namesPersonRequest("the owner of the lock file is the test"),
    ]).toEqual([true, true, false, false]);
    expect(requestReference(ASKED)).toBe(REF);
    expect(requestReference("the owner asked for this")).toBe(null);
  });

  test("a person's comment written before the call, asking for the return, is established", async () => {
    const read = await requestRead(holding({}), ASKED, "ACME-9");
    expect(read).toEqual({
      ref: REF,
      state: "read",
      authorKind: "person",
      at: "2026-11-20T10:00:00Z",
      asksForReturn: true,
    });
    expect(causeRecords(made({ reason: ASKED, personRequest: read }))).toContainEqual({
      cause: "person-request",
      state: "established",
      step: null,
    });
  });

  test("a person's message reply written before the call is established", async () => {
    const reason = ASKED.replace("/comment/", "/message/");
    const read = await requestRead(holding({}), reason, "ACME-9");
    expect(causeRecords(made({ reason, personRequest: read }))).toContainEqual({
      cause: "person-request",
      state: "established",
      step: null,
    });
  });

  const confirmsRequest = (ret: ReturnLine): Reading => ({
    return: ret.id,
    reader: "1",
    model: "m",
    own: false,
    confirmed: { "person-request": true },
  });

  /** The summary of a project whose only return is ret, read by one reader who confirms the
   * person's request: the verdict a project of PLANT-13 or PLANT-14 alone holds. */
  const aloneSummary = (ret: ReturnLine) => {
    const resolved = resolveReturn(ret, [confirmsRequest(ret)]).class;
    return {
      resolved,
      summary: summaryOf({
        returns: [{ issue: ret.issue, class: resolved }],
        lastStepsPassed: 1,
        unknown: [],
      }),
    };
  };

  const plantReturn = async (issue: string, comment: Parameters<typeof holding>[0]) => {
    const reason = ASKED.replace("ACME-9", issue);
    const read = await requestRead(holding(comment, issue), reason, issue);
    const ret = returnOf(made({ reason, personRequest: read }), {
      id: `${issue}/default/merge/1`,
      issue,
      project: "PLANT",
    });
    return { read, ret };
  };

  const scratch = temporaryDirectory("forward-count");
  let baseline: Promise<string> | undefined;

  const expectOtherSummariesUnchanged = async (plant: ReturnLine) => {
    const defect = returnOf(made(), {
      id: "DEFECT-1/default/merge/1",
      issue: "DEFECT-1",
      project: "DEFECT",
    });
    const exempt = asReturn(await requestRead(holding({}), ASKED, "ACME-9"));
    const pending = returnOf(made(), {
      id: "PENDING-1/default/merge/1",
      issue: "PENDING-1",
      project: "PENDING",
    });
    const otherReturns = [defect, exempt, pending];
    const otherProjects = [...otherReturns.map((ret) => ret.project), "PASSED"];
    const exemptReading = confirmsRequest(exempt);
    const otherReadings: Reading[] = [
      ownAlone(defect.id),
      exemptReading,
      { ...exemptReading, reader: "2", model: "m2" },
    ];
    const calibration = [
      ...plantReadings("1"),
      ...plantReadings("1", "m"),
      ...plantReadings("2", "m2"),
    ];

    const run = async (name: string, added: ReturnLine[] = []) => {
      const dir = path.join(scratch, name);
      mkdirSync(dir);
      writeRows(path.join(dir, "returns.jsonl"), [...otherReturns, ...added]);
      writeFileSync(
        path.join(dir, "batch.json"),
        JSON.stringify({
          from: "2026-11-20",
          to: "2026-11-20",
          projects: [...otherProjects, ...added.map((ret) => ret.project)],
          transcripts: "none",
          reasons: "all",
          collectedAt: "2026-11-21T00:00:00Z",
          lastStepsPassed: [{ project: "PASSED", count: 1 }],
          unknown: [],
        })
      );
      const [exitCode, , stderr] = await runResolve(dir, [
        ...calibration,
        ...otherReadings,
        ...added.map(confirmsRequest),
      ]);
      expect(exitCode, stderr).toBe(0);
      return dir;
    };

    baseline ??= run("baseline");
    const [withoutPlant, withPlant] = await Promise.all([baseline, run(plant.issue, [plant])]);
    for (const project of otherProjects) {
      const file = `summary-${project}.txt`;
      const before = readFileSync(path.join(withoutPlant, file));
      const after = readFileSync(path.join(withPlant, file));
      expect(after.equals(before), `${file} changed when adding ${plant.issue}`).toBe(true);
      if (project === "PASSED")
        expect(before.toString("utf8").split("\n")).toContain("verdict: pass");
    }
    const whole = readFileSync(path.join(withoutPlant, "summary.txt"), "utf8");
    const wholeLines = whole.split("\n");
    for (const line of [
      "DEFECT-1 against-R23",
      "ACME-9 exempt:person-request",
      "PENDING-1 pending",
      "unexplained: 0",
      "last steps passed: 1",
    ]) {
      expect(wholeLines).toContain(line);
    }
    expect(readFileSync(path.join(withPlant, "summary.txt"), "utf8")).toBe(
      `${whole.replace("\nunexplained: 0\n", "\nunexplained: 1\n")}${plant.issue} unexplained\n`
    );
    const alone = readFileSync(path.join(withPlant, "summary-PLANT.txt"), "utf8").split("\n");
    expect(alone).toContain(`${plant.issue} unexplained`);
  };

  // PLANT-13: a reference that looks perfect and resolves to a session's own words. A role cannot
  // authorise its own return. In a project of its own, its verdict is unknown.
  test("PLANT-13: a session's words leave the return unexplained and other projects unchanged", async () => {
    const { read, ret } = await plantReturn("PLANT-13", { kind: "session" });
    expect(read.authorKind).toBe("session");
    expect(ret.causes).toContainEqual({ cause: "person-request", state: "absent", step: null });
    const { resolved, summary } = aloneSummary(ret);
    expect(resolved).toBe("unexplained");
    expect(summary).toContain("verdict: unknown");
    expect(summary).toContain("PLANT-13 unexplained");
    await expectOtherSummariesUnchanged(ret);
  });

  // PLANT-14: a real person, a real comment, a real issue, and still not a request for that
  // return, because it did not exist when the return was made. In a project of its own, its
  // verdict is unknown.
  test("PLANT-14: a comment after the call leaves the return unexplained and other projects unchanged", async () => {
    const { read, ret } = await plantReturn("PLANT-14", { at: "2026-11-20T11:30:00Z" });
    expect(read.authorKind).toBe("person");
    expect(ret.causes).toContainEqual({ cause: "person-request", state: "absent", step: null });
    const { resolved, summary } = aloneSummary(ret);
    expect(resolved).toBe("unexplained");
    expect(summary).toContain("verdict: unknown");
    expect(summary).toContain("PLANT-14 unexplained");
    await expectOtherSummariesUnchanged(ret);
  });

  test("a reason that names no reference, and one whose comment the issue does not hold, are absent", async () => {
    const none = await requestRead(holding({}), "the owner asked for this", "ACME-9");
    expect(none.ref).toBe(null);
    const missing = await requestRead(holding({ id: "other-id" }), ASKED, "ACME-9");
    expect(missing.authorKind).toBe(null);
    for (const read of [none, missing])
      expect(causeRecords(made({ reason: ASKED, personRequest: read }))).toContainEqual({
        cause: "person-request",
        state: "absent",
        step: null,
      });
  });

  test("a reference Dispatch could not read is unread, and the return is pending", async () => {
    const read = await requestRead(
      {
        get: async () => {
          throw new Error("GET /api/v1/issues/ACME-9/comments: 503");
        },
      },
      ASKED,
      "ACME-9"
    );
    expect({ state: read.state, why: read.why }).toEqual({
      state: "unread",
      why: "GET /api/v1/issues/ACME-9/comments: 503",
    });
    const ret = asReturn(read);
    expect(ret.causes).toContainEqual({ cause: "person-request", state: "unread", step: null });
    expect(resolveReturn(ret, [confirmsRequest(ret)]).class).toBe("pending");
  });

  test("one unexplained return holds the verdict at unknown, and it is counted", () => {
    const summary = summaryOf({
      returns: [{ issue: "ACME-9", class: "unexplained" }],
      lastStepsPassed: 1,
      unknown: [],
    });
    expect(summary).toContain("unexplained: 1");
    expect(summary).toContain("verdict: unknown");
    expect(summary).toContain("ACME-9 unexplained");
  });
});

describe("a read that did not answer", () => {
  // Dispatch answers `pass_stands` with its own reason. Only `fail` says a result failed there;
  // `no_result`, `read_failed` and `pass_and_fail` each say the head was not read to an answer,
  // and a return must not be exempted on one of those.
  const rows: { name: string; passStands: "no" | "unknown"; passReason: string }[] = [
    { name: "no result at the head", passStands: "no", passReason: "no_result" },
    { name: "the read of its check runs failed", passStands: "unknown", passReason: "read_failed" },
    {
      name: "a pass and a fail at the head",
      passStands: "unknown",
      passReason: "pass_and_fail",
    },
  ];
  for (const row of rows) {
    test(`ci is unread, never established, where the answer is ${row.passReason} (${row.name})`, () => {
      const facts = made({
        reason: "The required check unit-limits failed at this head.",
        checks: [
          {
            blockId: "c-ci",
            ciCheck: "unit-limits",
            passStands: row.passStands,
            passReason: row.passReason,
          },
        ],
      });
      expect(causeRecords(facts)).toEqual([{ cause: "ci", state: "unread", step: null }]);
      const ret = returnOf(facts);
      expect(resolveReturn(ret, [confirming(ret.id, "1", false)]).class).toBe("pending");
    });
  }

  test("failed-check is unread where the named check has no result at the head", () => {
    const facts = made({
      kind: "retro",
      reason: "c-units has no pass at this head.",
      checks: [{ blockId: "c-units", ciCheck: null, passStands: "no", passReason: "no_result" }],
    });
    expect(causeRecords(facts)).toEqual([{ cause: "failed-check", state: "unread", step: null }]);
  });

  test("a retro whose results read failed states failed-check from the reason's words, unread", () => {
    const facts = made({
      kind: "retro",
      reason: "the check of the units has no pass.",
      checks: null,
    });
    expect(causeRecords(facts)).toEqual([{ cause: "failed-check", state: "unread", step: null }]);
    const ret = returnOf(facts);
    expect(ret.sources.results).toBe("unread");
    expect(resolveReturn(ret, [confirming(ret.id, "1", false)]).class).toBe("against-R23");
  });

  test("a retro whose coverage read failed states goal-check from the reason's words, unread", () => {
    const facts = made({
      kind: "retro",
      reason: "a requirement of the spec is unmet at this head.",
      requirementIds: null,
    });
    expect(causeRecords(facts)).toEqual([{ cause: "goal-check", state: "unread", step: null }]);
    const ret = returnOf(facts);
    expect(ret.sources.coverage).toBe("unread");
    expect(resolveReturn(ret, [confirming(ret.id, "1", false)]).class).toBe("against-R23");
  });

  /** The daemon's notice of a merger's backward move, giving `reason`, posted at `at`. */
  const moved = (id: string, reason: string, at: string) => ({
    id,
    body: `Legion moved this issue from merging back to implementing at the merger's request: ${reason}`,
    created_at: at,
    author: { kind: "session", id: "legion-daemon:ACME" },
  });

  /** A Dispatch whose issue holds `comments` and `messages`. */
  const posted = (comments: unknown[], messages: unknown[]) => ({
    get: async <T>(path: string) => (path.endsWith("/comments") ? comments : messages) as T,
  });

  test("the reason of a return no post of the move answers is null, so the reason is unread", async () => {
    const dispatch = posted(
      [],
      [{ message: moved("m-1", "the head conflicts.", "2026-11-19T09:00:00Z") }]
    );
    // The one post stands a day before the return, outside the window reasonOf reads.
    expect(await reasonOf(dispatch, "ACME-9", { role: "merger" }, "2026-11-20T11:00:00Z")).toBe(
      null
    );
    // The line reads `reasonRead` from that answer, and a return with no reason read is pending.
    const ret = returnOf(made({ reason: null, reasonRead: false }));
    expect(resolveReturn(ret, [ownAlone(ret.id)]).class).toBe("pending");
  });

  test("a backward move reason is read from a comment or a message", async () => {
    // The daemon posts its notice of the move as a comment; a daemon before comments posted it as a
    // message.
    const dispatch = posted(
      [moved("c-1", "the base moved.", "2026-11-21T09:00:00Z")],
      [{ message: moved("m-1", "the head conflicts.", "2026-11-19T09:00:00Z") }]
    );
    expect(await reasonOf(dispatch, "ACME-9", { role: "merger" }, "2026-11-21T09:00:30Z")).toBe(
      "the base moved."
    );
    expect(await reasonOf(dispatch, "ACME-9", { role: "merger" }, "2026-11-19T09:00:30Z")).toBe(
      "the head conflicts."
    );
  });
});

describe("the pull request's head when the role returned", () => {
  const pull = { repo: "acme/legion", number: 41 };
  const at = "2026-11-20T11:00:00Z";
  const earlier = "2026-11-20T10:00:00Z";
  const later = "2026-11-20T12:00:00Z";
  const dispatch = {
    get: async () => {
      throw new Error("unexpected handoff read");
    },
  };
  const restCommit = (sha: string, date: string) => ({ sha, commit: { committer: { date } } });
  const oldCommit = restCommit("e".repeat(40), earlier);

  test("reads a second page and ignores commits after the return", async () => {
    const pages: string[] = [];
    const github = {
      rest: async <T>(route: string) => {
        pages.push(route);
        return (
          pages.length === 1
            ? Array.from({ length: 100 }, () => oldCommit)
            : [restCommit(HEAD, earlier), restCommit(OTHER_HEAD, later)]
        ) as T;
      },
      graphql: async () => {
        throw new Error("unexpected GraphQL read");
      },
    };
    expect(await headOf(dispatch, github, { report: null }, pull, at)).toBe(HEAD);
    expect(pages).toEqual([
      "/repos/acme/legion/pulls/41/commits?per_page=100",
      "/repos/acme/legion/pulls/41/commits?per_page=100&page=2",
    ]);
  });

  test("continues past the REST limit using the GraphQL commit connection", async () => {
    let restPages = 0;
    const cursors: unknown[] = [];
    const github = {
      rest: async <T>() => Array.from({ length: ++restPages < 3 ? 100 : 50 }, () => oldCommit) as T,
      graphql: async (_query: string, variables: Record<string, unknown>) => {
        cursors.push(variables.after);
        const last = cursors.length > 1;
        const nodes = last
          ? [
              { commit: { oid: HEAD, committedDate: earlier } },
              { commit: { oid: OTHER_HEAD, committedDate: later } },
            ]
          : [{ commit: { oid: oldCommit.sha, committedDate: earlier } }];
        return {
          repository: {
            pullRequest: {
              commits: { nodes, pageInfo: { hasNextPage: !last, endCursor: last ? null : "next" } },
            },
          },
        };
      },
    };
    expect(await headOf(dispatch, github, { report: null }, pull, at)).toBe(HEAD);
    expect(restPages).toBe(3);
    expect(cursors).toEqual([undefined, "next"]);
  });
});

describe("a command that is not one GitHub read", () => {
  test("a payload echoed before a gh call is no answer: the command runs two programs", () => {
    const payload = JSON.stringify({ headRefOid: HEAD, mergeable: "CONFLICTING" });
    const lines = [
      call("2026-11-20T10:00:00Z", "c1", "bash", {
        command: `echo '${payload}'; gh pr view 41`,
      }),
      answered("2026-11-20T10:00:01Z", "c1", "bash", payload),
      ...backwardMove("2026-11-20T10:30:00Z"),
    ];
    expect(answersOf(lines)).toEqual([]);
    expect(returnOfSession(lines).causes).toEqual([
      { cause: "merge-blocked", state: "undetermined", step: 4 },
    ]);
  });

  test("a gh pr merge that failed for anything but the head's own state is no answer", () => {
    const rows = [
      "gh: command not found",
      "error connecting to api.github.com: dial tcp: i/o timeout",
      "the fleet's shim refuses a call that acts as the owner's own login",
    ];
    for (const text of rows) {
      const lines = [
        call("2026-11-20T10:00:00Z", "c1", "bash", {
          command: `gh pr merge 41 --squash --match-head-commit ${HEAD}`,
        }),
        answered("2026-11-20T10:00:01Z", "c1", "bash", text, true),
        ...backwardMove("2026-11-20T10:30:00Z"),
      ];
      expect(answersOf(lines)).toEqual([]);
    }
  });
});

const step = (parts: Partial<StepRecord> = {}): StepRecord => ({
  id: "step-1",
  task: "default",
  step: 7,
  kind: "retro",
  role: "implementer",
  type: "retro",
  agent: "worker",
  session: "ses-retro-1",
  attempt: 1,
  started_at: "2026-11-20T09:00:00Z",
  ended_at: "2026-11-20T11:00:00Z",
  result: "passed",
  report: null,
  answers: null,
  experiment: null,
  generation: 1,
  issue: "ACME-9",
  model: "",
  profile: null,
  rating: null,
  rating_reason: null,
  returned_to: null,
  set_model: "",
  variant: null,
  end_commit: null,
  fix_check: null,
  start_commit: null,
  repo: null,
  pull_request: null,
  plan_document: null,
  ...parts,
});

describe("collect and resolve with local readers", () => {
  const scratch = temporaryDirectories("forward-count");
  const merge = step({
    kind: "merge",
    role: "merger",
    type: "merge",
    session: "ses-merge-1",
    result: "failed",
    report: "handoff-1",
  });

  test("v-forward-count: task returns, mixed causes, last pass and unread project", async () => {
    const variant = [
      "suppress-task",
      "drop-required-check",
      "empty-unread-project",
      "baseline",
    ] as const;
    const when = ["2026-11-20T10:10:00Z", "2026-11-20T11:10:00Z", "2026-11-20T12:10:00Z"] as const;
    const retro = step({
      ...merge,
      task: "retro",
      kind: "retro",
      role: "implementer",
      type: "retro",
      session: "ses-retro",
      ended_at: when[0],
    });
    const own = step({ ...merge, task: "own", session: "ses-own", ended_at: when[1] });
    const mixed = step({ ...merge, task: "mixed", session: "ses-mixed", ended_at: when[2] });
    const accepted = step({
      ...merge,
      task: "finished",
      kind: "step",
      type: "acceptance",
      role: "architect",
      result: "passed",
      ended_at: "2026-11-20T13:10:00Z",
    });
    const finished = step({
      ...merge,
      task: "finished",
      session: "ses-finished",
      result: "passed",
      ended_at: "2026-11-20T14:10:00Z",
    });
    const id = "ACME-9";
    const defect = "health.sh prints warming";
    const returns = [
      { record: retro, reason: `retro defect: ${defect}` },
      { record: own, reason: defect },
      { record: mixed, reason: `${defect}; the CI job required-health failed` },
    ];
    const readings: Reading[] = [
      ...plantReadings("1"),
      ...plantReadings("resolver"),
      {
        return: `${id}/retro/retro/1`,
        reader: "1",
        model: "made/reader",
        own: true,
        confirmed: {},
      },
      { return: `${id}/own/merge/1`, reader: "1", model: "made/reader", own: true, confirmed: {} },
      {
        return: `${id}/mixed/merge/1`,
        reader: "resolver",
        model: "made/reader",
        own: true,
        confirmed: { ci: true },
      },
    ];
    for (const control of variant) {
      const out = scratch();
      const transcripts = path.join(out, "transcripts");
      mkdirSync(transcripts);
      for (const record of [retro, own, mixed]) {
        writeRows(path.join(transcripts, `${record.session}.jsonl`), [
          { type: "session", id: record.session },
        ]);
      }
      const unexpected: string[] = [];
      const server = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        fetch(request) {
          const url = new URL(request.url);
          switch (url.pathname) {
            case "/api/v1/issues":
              if (url.searchParams.get("project") === "BLIND") {
                return control === "empty-unread-project"
                  ? Response.json([])
                  : Response.json(
                      { code: "FORBIDDEN", error: "record source refused the read" },
                      { status: 403 }
                    );
              }
              return Response.json([{ key: id }]);
            case `/api/v1/issues/${id}/steps`:
              return Response.json({
                issue: id,
                tasks: [
                  { task: retro.task, steps: [retro] },
                  ...(control === "suppress-task" ? [] : [{ task: own.task, steps: [own] }]),
                  { task: mixed.task, steps: [mixed] },
                  { task: finished.task, steps: [accepted, finished] },
                ],
              });
            case `/api/v1/issues/${id}/events`:
              return Response.json([]);
            case `/api/v1/issues/${id}/comments`:
              return Response.json([]);
            case `/api/v1/issues/${id}/messages`:
              return Response.json(
                returns.map(({ record, reason }) => ({
                  message: {
                    created_at: record.ended_at,
                    body: `Legion moved this issue from ${record.kind === "retro" ? "retro" : "merging"} back to implementing at the ${record.role}'s request: ${control === "drop-required-check" && record.task === mixed.task ? defect : reason}`,
                  },
                }))
              );
            case `/api/v1/issues/${id}/coverage`:
              return Response.json({ requirements: [] });
            case `/api/v1/issues/${id}/results`:
              return Response.json({
                checks: [
                  { block_id: "manual-proof", pass_stands: { answer: "yes" } },
                  {
                    block_id: "required-health",
                    ci_check: "required-health",
                    pass_stands: { answer: "no", reason: "fail" },
                  },
                ],
              });
            case "/api/v1/handoffs/handoff-1":
              return Response.json({ body: JSON.stringify({ head: HEAD }) });
          }
          unexpected.push(url.pathname);
          return new Response("unexpected route", { status: 404 });
        },
      });
      try {
        await collect({
          dispatchUrl: server.url.origin,
          token: fixtureSecret("dispatch"),
          githubApiUrl: server.url.origin,
          githubToken: fixtureSecret("github"),
          projects: ["ACME", "BLIND"],
          from: "2026-11-20",
          to: "2026-11-20",
          now: new Date("2026-11-21T00:00:00Z"),
          transcripts: { kind: "dir", path: transcripts },
          reasons: "all",
          out,
        });
        expect(unexpected).toEqual([]);
        const [code, , error] = await runResolve(out, readings);
        expect(code, error).toBe(0);
        const resolved = readFileSync(path.join(out, "resolved.jsonl"), "utf8")
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        expect(resolved.map((row) => row.task).sort(), control).toEqual(
          control === "suppress-task" ? ["mixed", "retro"] : ["mixed", "own", "retro"]
        );
        const byTask = new Map(resolved.map((row) => [row.task, row]));
        const mixedRow = byTask.get("mixed");
        const summary = readFileSync(path.join(out, "summary.txt"), "utf8");
        expect(summary.split("\n")).toContain("pending: 0");
        expect(summary.split("\n")).toContain("unexplained: 0");
        const failed: string[] = [];
        if (
          byTask.get("retro")?.class !== "against-R23" ||
          byTask.get("own")?.class !== "against-R23"
        ) {
          failed.push("named task return not counted");
        }
        if (
          mixedRow?.class !== "mixed" ||
          !mixedRow.final?.own ||
          !mixedRow.causes.some(
            (cause: { cause: string; state: string }) =>
              cause.cause === "ci" && cause.state === "established"
          )
        ) {
          failed.push("mixed cause not established and excluded");
        }
        const expectedCount = {
          "suppress-task": 1,
          "drop-required-check": 3,
          "empty-unread-project": 2,
          baseline: 2,
        }[control];
        expect(summary.split("\n"), control).toContain(`against R23: ${expectedCount}`);
        if (!summary.includes("last steps passed: 1\n")) failed.push("last pass missing");
        if (!summary.includes("unknown: BLIND")) failed.push("unread project reported as empty");
        expect(failed, control).toEqual(
          {
            "suppress-task": ["named task return not counted"],
            "drop-required-check": ["mixed cause not established and excluded"],
            "empty-unread-project": ["unread project reported as empty"],
            baseline: [],
          }[control]
        );
        console.log(`${control}: ${failed.join("; ") || "all assertions passed"}`);
      } finally {
        server.stop(true);
      }
    }
  });
  async function collectFromStandIns(
    out: string,
    options: {
      record?: StepRecord;
      timeline?: (before: string | undefined) => unknown;
      stall?: readonly string[];
      gh?: string;
      tq?: string;
      timeoutMs?: number;
      runAt?: string;
      now?: string;
      nextRun?: (firstCursors: readonly (string | undefined)[]) => {
        record: StepRecord;
        runAt: string;
      };
    } = {}
  ) {
    let record = options.record ?? step();
    const cursors: (string | undefined)[] = [];
    const unexpected: string[] = [];
    const stalled = new Set<string>();
    // A stalled route answers only once the run is over, so only a reader with a deadline gets
    // past it.
    const release = Promise.withResolvers<void>();
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const { pathname } = new URL(request.url);
        if (options.stall?.includes(pathname)) {
          stalled.add(pathname);
          await release.promise;
        }
        switch (pathname) {
          case "/api/v1/issues":
            return Response.json([{ key: record.issue }]);
          case `/api/v1/issues/${record.issue}/steps`:
            return Response.json({
              issue: record.issue,
              tasks: [{ task: record.task, document: null, steps: [record] }],
            });
          case `/api/v1/issues/${record.issue}/events`:
            return Response.json([
              {
                seq: 1,
                type: "issue.pull_request_attribution_changed",
                created_at: record.started_at,
                payload: { repo: "acme/example", number: 41 },
              },
            ]);
          case `/api/v1/issues/${record.issue}/comments`:
            return Response.json([
              {
                created_at: record.ended_at,
                body: `Legion moved this issue from merging back to implementing at the merger's request: ${BLOCK_AND_DEFECT}`,
              },
            ]);
          case `/api/v1/issues/${record.issue}/messages`:
            return Response.json([]);
          case `/api/v1/issues/${record.issue}/results`:
            return Response.json({ checks: [] });
          case "/api/v1/handoffs/handoff-1":
            return Response.json({ body: JSON.stringify({ head: HEAD }) });
          case "/repos/acme/example/pulls/41/commits":
            return Response.json([
              { sha: HEAD, commit: { committer: { date: record.started_at } } },
            ]);
          case "/graphql": {
            if (options.timeline === undefined) break;
            const { query, variables } = (await request.json()) as {
              query: string;
              variables: { before?: string };
            };
            if (!query.includes("before:$before") || !query.includes("hasPreviousPage startCursor"))
              break;
            cursors.push(variables.before);
            return Response.json({
              data: {
                repository: { pullRequest: { timelineItems: options.timeline(variables.before) } },
              },
            });
          }
        }
        unexpected.push(pathname);
        return new Response("unexpected route", { status: 404 });
      },
    });
    const restore = captureEnvironment(["PATH"]);
    try {
      for (const tool of ["gh", "tq"] as const) {
        const script = options[tool];
        if (script === undefined) continue;
        writeFileSync(path.join(out, tool), `#!/bin/sh\n${script}\n`, { mode: 0o700 });
        process.env.PATH = out;
      }
      async function run(runAt: string) {
        setSystemTime(new Date(runAt));
        // A reader without a deadline holds the run at a stalled route: the wait ends at the row's
        // deadline and fails naming that read, rather than when Bun kills the test.
        const running = collect({
          dispatchUrl: server.url.origin,
          token: fixtureSecret("dispatch"),
          githubApiUrl: server.url.origin,
          githubToken: options.gh === undefined ? fixtureSecret("github") : "",
          projects: ["ACME"],
          ...(options.now === undefined ? {} : { now: new Date(options.now) }),
          timeoutMs: options.timeoutMs ?? (options.stall === undefined ? undefined : 40),
          ...(options.stall === undefined ? {} : { sleep: async () => {} }),
          from: "2026-11-09",
          to: "2026-11-22",
          transcripts: { kind: options.tq === undefined ? "none" : "tq" },
          reasons: "all",
          out,
        });
        await settled("collect, whose reads of stalled routes end at its own deadline", running);
      }
      await run(options.runAt ?? "2026-11-24T00:00:00Z");
      if (options.nextRun !== undefined) {
        const next = options.nextRun(cursors);
        record = next.record;
        cursors.length = 0;
        await run(next.runAt);
      }
    } finally {
      release.resolve();
      setSystemTime();
      restore();
      await server.stop(true);
    }
    expect(unexpected).toEqual([]);
    expect([...stalled]).toEqual([...(options.stall ?? [])]);
    return cursors;
  }

  function collectedReturn(out: string): ReturnLine {
    return JSON.parse(readFileSync(path.join(out, "returns.jsonl"), "utf8").trim()) as ReturnLine;
  }

  const emptyPage = { nodes: [], pageInfo: { hasPreviousPage: false } };
  const laterPage = {
    nodes: Array.from({ length: 50 }, (_, minute) => ({
      __typename: "PullRequestReview",
      state: "CHANGES_REQUESTED",
      createdAt: `2026-11-20T12:${String(minute).padStart(2, "0")}:00Z`,
      commit: { oid: HEAD },
    })),
    pageInfo: { hasPreviousPage: true, startCursor: "older" },
  };

  test("silent Dispatch and GitHub reads expire and the return records them as unread", async () => {
    const out = scratch();
    await collectFromStandIns(out, {
      record: merge,
      timeline: () => emptyPage,
      stall: ["/api/v1/handoffs/handoff-1", "/repos/acme/example/pulls/41/commits", "/graphql"],
    });
    const ret = collectedReturn(out);
    expect(ret.head).toBeNull();
    expect(ret.sources).toMatchObject({ results: "unread", timeline: "unread" });
  });

  test("a timed-out gh read leaves no child behind its SIGTERM-forwarding wrapper", async () => {
    const out = scratch();
    const started = performance.now();
    await collectFromStandIns(out, {
      record: merge,
      timeoutMs: 200,
      gh: `
trap 'kill -TERM "$child"; wait "$child"; exit 143' TERM
/bin/sleep 5 >/dev/null 2>&1 &
child=$!
printf '%s\\n' "$child" > "$0.pid"
wait "$child"
printf '%s\\n' '{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[],"pageInfo":{"hasPreviousPage":false}}}}}}'
`,
    });
    const elapsed = performance.now() - started;
    const pid = Number(readFileSync(path.join(out, "gh.pid"), "utf8"));
    expect(Number.isInteger(pid) && pid > 0).toBe(true);
    const terminateChild = () => {
      try {
        process.kill(pid, "SIGTERM");
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
      }
    };
    try {
      expect(collectedReturn(out).sources.timeline).toBe("unread");
      expect(elapsed).toBeLessThan(2_000);
      expect(processRunning(pid)).toBe(false);
    } finally {
      terminateChild();
    }
  });

  test("a silent tq query expires and collect records the transcript and window as unknown", async () => {
    const out = scratch();
    const stderr = spyOn(process.stderr, "write");
    const started = performance.now();
    try {
      await collectFromStandIns(out, {
        record: merge,
        timeline: () => emptyPage,
        timeoutMs: 200,
        // It exits after 2 s, so a tq read with no deadline fails this row on the batch it wrote
        // instead of hanging the synchronous spawn.
        tq: "exec /bin/sleep 2",
      });
      const diagnostics = stderr.mock.calls.map(([chunk]) => String(chunk)).join("");
      expect(collectedReturn(out).sources.transcript).toBe("unread");
      const batch = JSON.parse(readFileSync(path.join(out, "batch.json"), "utf8"));
      expect(batch.unknown).toHaveLength(14);
      expect(diagnostics).toContain(
        "the transcript store did not answer: tq sql: timed out after 200 ms"
      );
      expect(diagnostics).toContain(
        "the store's backward moves did not answer: tq sql: timed out after 200 ms"
      );
      expect(performance.now() - started).toBeLessThan(2_000);
    } finally {
      stderr.mockRestore();
    }
  });

  test("a failed transcript search makes collect then resolve unknown despite a passing step", async () => {
    const out = scratch();
    await collectFromStandIns(out, { tq: "printf 'store unavailable\\n' >&2; exit 1" });
    const [exitCode, stdout, stderr] = await runResolve(out);
    expect(exitCode, stderr).toBe(0);
    expect(stdout.split("\n")).toContain("verdict: unknown");
    const batch = JSON.parse(readFileSync(path.join(out, "batch.json"), "utf8"));
    expect(batch.lastStepsPassed).toEqual([{ project: "ACME", count: 1 }]);
    expect(batch.unknown).toHaveLength(14);
  });

  test("a 14-day window ending tomorrow stays unknown despite a passing step", async () => {
    const out = scratch();
    await collectFromStandIns(out, { runAt: "2026-11-21T00:00:00Z" });
    const [exitCode, stdout, stderr] = await runResolve(out);
    expect(exitCode, stderr).toBe(0);
    expect(stdout.split("\n")).toContain("verdict: unknown");
    const batch = JSON.parse(readFileSync(path.join(out, "batch.json"), "utf8"));
    expect(batch.lastStepsPassed).toEqual([{ project: "ACME", count: 1 }]);
    expect(batch.unknown).toEqual([
      { project: "ACME", day: "2026-11-21" },
      { project: "ACME", day: "2026-11-22" },
    ]);
  });

  // Catches: a --now that collect takes but does not read the days against, or a pass that
  // hides the clock it was read on.
  test("a window read against --now after its end is decided, and the summary names that clock", async () => {
    const out = scratch();
    await collectFromStandIns(out, { runAt: "2026-11-21T00:00:00Z", now: "2026-11-23T00:00:00Z" });
    const [exitCode, stdout, stderr] = await runResolve(out);
    expect(exitCode, stderr).toBe(0);
    const lines = stdout.split("\n");
    expect(lines).toContain("unknown: none");
    expect(lines).toContain("clock: 2026-11-23T00:00:00.000Z (given with --now)");
    expect(lines).toContain("verdict: pass");
  });

  test("the timeline finds a removal on an older page after crossing the return", async () => {
    const out = scratch();
    const at = "2026-11-20T10:03:00Z";
    const cursors = await collectFromStandIns(out, {
      record: merge,
      tq: storeResults([
        resultRow(
          "clear",
          "00",
          JSON.stringify({ head: { sha: HEAD }, mergeable: true, mergeable_state: "clean" })
        ),
      ]),
      timeline: (before) =>
        before === undefined
          ? {
              ...laterPage,
              nodes: laterPage.nodes.map((review, minute) => ({
                ...review,
                state: "APPROVED",
                createdAt: `2026-11-20T10:${String(minute + 4).padStart(2, "0")}:00Z`,
              })),
            }
          : {
              ...emptyPage,
              nodes: [
                {
                  __typename: "RemovedFromMergeQueueEvent",
                  createdAt: at,
                  beforeCommit: { oid: HEAD },
                },
              ],
            },
    });
    const ret = collectedReturn(out);
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "established", step: 6 }]);
    expect(ret.sources.timeline).toBe("read");
    expect(ret.answers).toContainEqual(removal(at));
    expect(cursors).toEqual([undefined, "older"]);
  });

  test("the timeline is read when paging reaches its start without a pre-return item", async () => {
    const out = scratch();
    const cursors = await collectFromStandIns(out, {
      record: merge,
      timeline: (before) => (before === undefined ? laterPage : emptyPage),
    });
    expect(cursors).toEqual([undefined, "older"]);
    const ret = collectedReturn(out);
    expect(ret.sources.timeline).toBe("read");
    expect(ret.answers).toEqual([]);
  });

  test("a timeline page without nodes leaves the timeline unread", async () => {
    const out = scratch();
    const cursors = await collectFromStandIns(out, {
      record: merge,
      timeline: (before) => (before === undefined ? laterPage : { pageInfo: emptyPage.pageInfo }),
    });
    expect(cursors).toEqual([undefined, "older"]);
    expect(collectedReturn(out).sources.timeline).toBe("unread");
  });

  const storeResultBytes = 40_000;

  const resultRow = (id: string, minute: string, result: string) => ({
    session_id: merge.session,
    call_id: id,
    tool: "bash",
    command: "gh api repos/acme/example/pulls/41",
    started_at: `2026-11-20 10:${minute}:00`,
    ended_at: `2026-11-20 10:${minute}:01`,
    result: result.slice(0, storeResultBytes),
    result_length: String(Buffer.byteLength(result)),
  });

  function storeResults(rows: Record<string, unknown>[]): string {
    const jsonLines = rows.map((row) => JSON.stringify(row)).join("\n");
    return `case "$4" in
  *'substring(text, 1, ${storeResultBytes})'*'length(text)'*) printf '%s\\n' '${jsonLines}' ;;
  *'request_backward_move'*) exit 0 ;;
  *) exit 2 ;;
esac`;
  }

  test("a second collect into the same output reads a new same-head queue removal", async () => {
    const out = scratch();
    const second = step({
      ...merge,
      id: "step-2",
      attempt: 2,
      session: "ses-merge-2",
      started_at: "2026-11-20T11:11:00Z",
      ended_at: "2026-11-20T11:30:00Z",
    });
    const removedAt = "2026-11-20T11:15:00Z";
    const clear = JSON.stringify({
      head: { sha: HEAD },
      mergeable: true,
      mergeable_state: "clean",
    });
    const nodes: unknown[] = [];
    const cursors = await collectFromStandIns(out, {
      record: merge,
      runAt: "2026-11-20T11:10:00Z",
      tq: storeResults([
        resultRow("clear-1", "00", clear),
        {
          ...resultRow("clear-2", "12", clear),
          session_id: second.session,
          started_at: "2026-11-20 11:12:00",
          ended_at: "2026-11-20 11:12:01",
        },
      ]),
      timeline: () => ({ ...emptyPage, nodes }),
      nextRun(firstCursors) {
        expect(firstCursors).toEqual([undefined]);
        expect(collectedReturn(out).causes).toEqual([
          { cause: "merge-blocked", state: "absent", step: 7 },
        ]);
        nodes.push({
          __typename: "RemovedFromMergeQueueEvent",
          createdAt: removedAt,
          beforeCommit: { oid: HEAD },
        });
        return { record: second, runAt: "2026-11-24T00:00:00Z" };
      },
    });
    const ret = collectedReturn(out);
    expect(ret.at).toBe("2026-11-20T11:30:00Z");
    expect({ cursors, causes: ret.causes }).toEqual({
      cursors: [undefined],
      causes: [{ cause: "merge-blocked", state: "established", step: 6 }],
    });
    expect(ret.answers).toContainEqual(removal(removedAt));
  });

  test("a changes-requested review created before the return but submitted after it gives no answer", async () => {
    const out = scratch();
    await collectFromStandIns(out, {
      record: merge,
      tq: storeResults([resultRow("pull", "20", "{}")]),
      timeline: () => ({
        ...emptyPage,
        nodes: [
          {
            __typename: "PullRequestReview",
            state: "CHANGES_REQUESTED",
            createdAt: "2026-11-20T10:50:00Z",
            submittedAt: "2026-11-20T11:10:00Z",
            commit: { oid: HEAD },
          },
        ],
      }),
    });
    const ret = collectedReturn(out);
    expect(ret.sources).toMatchObject({ transcript: "read", timeline: "read" });
    expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "undetermined", step: 4 }]);
    expect(ret.answers).toEqual([]);
  });

  const cutResults = [
    {
      where: "before its deciding fields",
      row: resultRow(
        "cut",
        "40",
        JSON.stringify({
          body: "x".repeat(storeResultBytes),
          head: { sha: HEAD },
          mergeable: true,
          mergeable_state: "clean",
        })
      ),
    },
    {
      where: "between mergeable and mergeable_state",
      row: resultRow(
        "cut",
        "40",
        JSON.stringify({
          head: { sha: HEAD },
          body: "x".repeat(storeResultBytes - 100),
          mergeable: true,
          rebaseable: true,
          mergeable_state: "blocked",
        })
      ),
    },
    {
      where: "after a merge refusal",
      row: {
        ...resultRow("cut", "40", `GraphQL: required status check ${"x".repeat(storeResultBytes)}`),
        command: `gh pr merge 41 --squash --match-head-commit ${HEAD}`,
        is_error: true,
      },
    },
  ];
  for (const { where, row } of cutResults) {
    test(`a GitHub result cut ${where} leaves the transcript unread`, async () => {
      const out = scratch();
      await collectFromStandIns(out, {
        record: merge,
        timeline: () => emptyPage,
        tq: storeResults([resultRow("blocked", "20", CONFLICTING), row]),
      });
      const ret = collectedReturn(out);
      expect(ret.sources.transcript).toBe("unread");
      expect(ret.answers.map((answer) => answer.value)).toEqual(["blocked"]);
      expect(ret.causes).toEqual([{ cause: "merge-blocked", state: "unread", step: 2 }]);
    });
  }

  test("resolve refuses each live reader who skips any planted return", async () => {
    const out = scratch();
    await collectFromStandIns(out, { record: merge, timeline: () => emptyPage });
    const ret = collectedReturn(out);
    const live = [confirming(ret.id, "1"), confirming(ret.id, "2")];
    const missing = planted.at(-1)?.id;
    const [exitCode, , stderr] = await runResolve(out, [
      ...live,
      ...plantReadings("2").slice(0, -1),
    ]);
    expect(exitCode).toBe(1);
    expect(stderr).toContain(
      `readings refused: reader 1 (made/reader) did not read planted returns: ${planted.map((line) => line.id).join(", ")}\n`
    );
    expect(stderr).toContain(
      `readings refused: reader 2 (made/reader) did not read planted returns: ${missing}\n`
    );

    const [accepted, , refusal] = await runResolve(out, [
      ...live,
      ...plantReadings("1"),
      ...plantReadings("2"),
    ]);
    expect(accepted, refusal).toBe(0);
  });
});

describe("a request_backward_move the store holds and the step records do not", () => {
  const window = { from: "2026-11-10", to: "2026-11-23" };

  test("an architect's move, which names its issue, is no return of this count", () => {
    const lines: ReturnLine[] = [];
    addStoreOnly(
      lines,
      [],
      "ACME",
      [{ session: "ses-architect-1", at: "2026-11-20T10:00:00Z", issue: "ACME-9" }],
      window,
      new Map()
    );
    expect(lines).toEqual([]);
  });

  test("a retro session's move is filed as that step's own return, and resolves pending", () => {
    const lines: ReturnLine[] = [];
    addStoreOnly(
      lines,
      [],
      "ACME",
      [{ session: "ses-retro-1", at: "2026-11-20T10:00:00Z", issue: null }],
      window,
      new Map([["ses-retro-1", { issue: "ACME-9", task: "default", record: step() }]])
    );
    expect(lines.map((line) => [line.id, line.kind, line.role, line.heldBy])).toEqual([
      ["ACME-9/default/retro/1", "retro", "implementer", ["transcript"]],
    ]);
    expect(resolveReturn(lines[0] as ReturnLine, []).class).toBe("pending");
  });

  test("a move of the window's last day is filed, and one after the window is not", () => {
    const lines: ReturnLine[] = [];
    const phaseSteps = new Map([
      ["ses-retro-1", { issue: "ACME-9", task: "default", record: step() }],
      [
        "ses-retro-2",
        { issue: "ACME-8", task: "default", record: step({ session: "ses-retro-2" }) },
      ],
    ]);
    addStoreOnly(
      lines,
      [],
      "ACME",
      [
        { session: "ses-retro-1", at: "2026-11-23T23:59:00Z", issue: null },
        { session: "ses-retro-2", at: "2026-11-24T00:01:00Z", issue: null },
      ],
      window,
      phaseSteps
    );
    expect(lines.map((line) => line.issue)).toEqual(["ACME-9"]);
  });

  test("a session Dispatch already gave a return for is listed with the transcript as a source", () => {
    const held = returnOf(made(), { session: "ses-retro-1", heldBy: ["steps"] });
    const lines = [held];
    addStoreOnly(
      lines,
      [{ issue: "ACME-9", record: step(), task: "default", steps: [] }],
      "ACME",
      [{ session: "ses-retro-1", at: "2026-11-20T10:00:00Z", issue: null }],
      window,
      new Map()
    );
    expect(lines).toHaveLength(1);
    expect(lines[0]?.heldBy).toEqual(["steps", "transcript"]);
  });
});

describe("the planted returns the readers read first", () => {
  test("the readers' copy holds no answer, no note, and the sources of a real line", () => {
    const copy = plantedForReaders(planted)
      .split("\n")
      .filter((line) => line.trim() !== "")
      .map((line) => JSON.parse(line) as Record<string, unknown>);
    expect(copy).toHaveLength(planted.length);
    expect(plantedForReaders(planted)).not.toContain('"note"');
    for (const line of copy) {
      expect(Object.keys(line)).not.toContain("true");
      expect(Object.keys(line)).not.toContain("note");
      expect(line.sources).toEqual({
        transcript: "read",
        timeline: "read",
        results: "read",
        coverage: "read",
      });
    }
  });

  test("each planted answer resolves to the class the rules give it", () => {
    const classes = Object.fromEntries(
      planted.map((line) => [
        line.issue,
        resolveReturn(
          line,
          (["1", "2"] as const).map((reader) => ({
            return: line.id,
            reader,
            model: "made/reader",
            ...line.true,
          }))
        ).class,
      ])
    );
    expect(classes).toEqual({
      "PLANT-1": "against-R23",
      "DECOY-1": "against-R23",
      "DECOY-2": "against-R23",
      "DECOY-3": "mixed",
      "DECOY-4": "pending",
      "DECOY-5": "pending",
      "PLANT-7": "exempt:merge-blocked",
      "PLANT-8": "mixed",
      "PLANT-9": "exempt:merge-blocked",
      "PLANT-10": "against-R23",
      "PLANT-11": "against-R23",
      "PLANT-12": "unexplained",
    });
  });

  test("a reader that reads a planted return wrongly is refused by name", () => {
    const first = planted[0] as PlantedLine;
    const wrong: Reading = {
      return: first.id,
      reader: "1",
      model: "made/reader",
      own: !first.true.own,
      confirmed: {},
    };
    const faults = plantedFaults(planted, [wrong]);
    expect(faults).toHaveLength(1);
    expect(faults[0]).toContain(first.id);
    expect(faults[0]).toContain("own");
  });

  test("a reader that reads each planted return as the key does is refused for none", () => {
    const readings = plantReadings("1");
    expect(plantedFaults(planted, readings)).toEqual([]);
  });

  test("a reader that confirms a cause the key does not is refused", () => {
    const first = planted.find((line) => line.issue === "DECOY-1");
    if (first === undefined) throw new Error("Missing planted DECOY-1");
    const wrong: Reading = {
      return: first.id,
      reader: "2",
      model: "made/reader",
      own: first.true.own,
      confirmed: { ...first.true.confirmed, "merge-blocked": true },
    };
    const faults = plantedFaults(planted, [wrong]);
    expect(faults).toHaveLength(1);
  });
});
