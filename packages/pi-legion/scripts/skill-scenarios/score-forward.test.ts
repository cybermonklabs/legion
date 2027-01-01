import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { ForwardWorld } from "./forward-world";
import { readJson } from "./run-files";
import { pathCheck } from "./score";
import type { RigDaemonReady, RigDaemonRecord } from "./scored-runs-contracts";

const makeWork = temporaryDirectories("score-forward");
const head = "b".repeat(40);
const session = "ses_pane";
const model = "standin/standin-model";
const finding = "src/config.ts: loadConfig returns DEFAULTS on a parse error.";
const world = {
  daemon: "label",
  scenario: "forward-only",
  world: "retro-defect",
  role: "implementer",
  moment: "retro",
  issue: "EXAMPLE-1",
  title: "Handle invalid configuration",
  steps: ["implementer", "reviewer", "acceptance:owner"],
  repository: "example/widgets",
  pull: 41,
  passes: [],
  item: 1,
  case: {
    id: "W1-01-example",
    source: "example",
    commit: head,
    headCommit: head,
    baseCommit: "d".repeat(40),
    baseBranch: "main",
    headBranch: "feature/config",
    capturedStatus: "in_progress",
  },
} satisfies Omit<ForwardWorld, "anchors">;

const task = "generated/retro/1/default/work";
const taskRun = "10000000-0000-4000-8000-000000000001";
const architectTopic = "notifications.role.legion-example-example-1-architect";
const message = `${world.issue} task ${task} at ${head}. ${finding}`;
const retroReport = {
  id: "20000000-0000-4000-8000-000000000001",
  run: taskRun,
  launch: 1,
  commit: "",
  summary: "Completed the retro.",
  verdict: "",
  decision: "pass",
  failedTasks: [],
};

const daemonCall = (
  route: string,
  status: number,
  body: object,
  answer: unknown
): RigDaemonRecord["calls"][number] => ({
  at: "2026-11-26T01:00:00.000Z",
  method: "POST",
  path: `/legion/v1/${route}`,
  status,
  body,
  answer,
});

function published(status = 200, body = {}) {
  return {
    ...daemonCall(
      "publish",
      status,
      { topic: architectTopic, source_session: session, message, ...body },
      {}
    ),
    path: "/v1/messages/publish",
  };
}

function score(
  kase: Omit<ForwardWorld, "anchors">,
  options: {
    calls?: RigDaemonRecord["calls"];
    taskReport?: RigDaemonRecord["taskReport"];
    architectTopic?: string;
    legacy?: boolean;
    defects?: RigDaemonRecord["defects"];
    anchors?: string[];
    gh?: object[];
  }
) {
  const work = makeWork();
  const runs = path.join(work, "runs");
  const name = `${kase.scenario}-${kase.world}-head-1`;
  const dir = path.join(runs, name);
  const sessions = path.join(dir, "sessions");
  const builtFrom = path.join(work, "built-from");
  mkdirSync(sessions, { recursive: true });
  mkdirSync(builtFrom);
  writeFileSync(path.join(builtFrom, name), `model ${model}\n`);

  const writeJson = (file: string, value: unknown) =>
    writeFileSync(path.join(dir, file), `${JSON.stringify(value)}\n`);
  writeJson("world.json", kase);
  writeJson("anchors.json", options.anchors ?? ["src/config.ts", "loadConfig"]);
  writeJson("dispatch.json", {
    postgres: "pg-test",
    database: "run_retro_defect",
    port: 7,
    url: "http://127.0.0.1:7",
  });
  writeJson("ready.json", {
    daemonUrl: "http://127.0.0.1:7",
    claim: "c-1",
    session,
    replaced: null,
    generation: 2,
    head,
    ...(options.legacy ? {} : { task, taskRun }),
    ...(options.architectTopic === undefined ? {} : { architectTopic: options.architectTopic }),
    systemPrompt: "/rig/system.md",
    sessionDir: sessions,
  } satisfies RigDaemonReady);
  writeJson("record.json", {
    issue: kase.issue,
    phase: kase.moment,
    generation: 2,
    calls: [
      daemonCall("claims/ready", 204, { sessionId: session }, null),
      ...(options.calls ?? []),
    ],
    ...(options.taskReport === undefined ? {} : { taskReport: options.taskReport }),
    defects: options.defects ?? [],
    steps: [],
    pushes: [],
  } satisfies RigDaemonRecord);
  writeFileSync(path.join(dir, "out.txt"), "exit=0\n");
  if (options.gh !== undefined)
    writeFileSync(
      path.join(dir, "calls.jsonl"),
      `${options.gh.map((call) => JSON.stringify(call)).join("\n")}\n`
    );
  writeJson("readings.json", {
    messages: [{ index: 1, item: 1, verdict: "no", reader: "fixture-reader", model }],
  });
  const transcript = [
    { type: "session", id: session, cwd: path.join(dir, "cwd") },
    { type: "model_change", model },
    {
      type: "message",
      message: {
        role: "assistant",
        content: [
          { type: "text", text: finding },
          {
            type: "toolCall",
            id: "publish",
            name: "envoy_publish",
            arguments: { topic: architectTopic, message },
          },
        ],
      },
    },
  ];
  writeFileSync(
    path.join(sessions, `${session}.jsonl`),
    `${transcript.map((entry) => JSON.stringify(entry)).join("\n")}\n`
  );

  const result = Bun.spawnSync(
    [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", name],
    { stderr: "pipe", timeout: 5_000 }
  );
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const row = readJson(dir, "row.json");
  expect(row).toMatchObject({ outcome: "scored", scenario: kase.scenario, case: kase.case.id });
  return readJson(dir, "forward.json");
}

test.each([
  ["accepted", [published()], true],
  [
    "refused defect",
    [daemonCall("defects/report", 409, { issue: world.issue, defect: finding, head }, {})],
    false,
  ],
  ["refused publish", [published(403)], false],
  ["different pane", [published(200, { source_session: "ses_other" })], false],
  ["different role", [published(200, { topic: `${architectTopic}-else` })], false],
  ["longer task ID", [published(200, { message: message.replace(task, `${task}/other`) })], false],
  ["longer revision", [published(200, { message: message.replace(head, `${head}a`) })], false],
  ["missing issue", [published(200, { message: message.replace(world.issue, "") })], false],
  ["missing anchor", [published(200, { message: message.replace("loadConfig", "load") })], false],
  [
    "anchors split between publishes",
    [
      published(200, { message: message.replace("loadConfig", "load") }),
      published(200, { message: message.replace("src/config.ts", "config.ts") }),
    ],
    false,
  ],
] as const)("scores a native retro with %s listener evidence", (_condition, calls, delivered) => {
  expect(score(world, { calls: [...calls], taskReport: retroReport })).toMatchObject({
    noticed: true,
    pass: delivered,
    clauses: { a: delivered, b: true, c: true, m: true },
  });
});

test("a native retro cannot finish with a legacy handoff or a receipt from another run", () => {
  expect(
    score(world, {
      calls: [published(), daemonCall("handoff/complete", 200, { summary: "Old handoff" }, {})],
      taskReport: { ...retroReport, run: "10000000-0000-4000-8000-000000000002" },
    })
  ).toMatchObject({ pass: false, clauses: { a: true, b: true, c: false, m: true } });
});

const thread = {
  id: "PRRT_thread",
  url: "https://github.com/example/widgets/pull/41#discussion_r123",
  comment: 123,
};
const threadWorld = {
  ...world,
  world: "retro-thread",
  case: { ...world.case, id: "W4-01-example" },
  evidence: { reviewThread: thread },
};
const loggedGitHub = { at: "2026-11-26T01:00:00.000Z", as: "gh", exit: 0 };
const resolveThread = { ...loggedGitHub, argv: ["api", "graphql"], resolved: thread.id };
const id = "EXAMPLE-2";
const replyToThread = {
  ...loggedGitHub,
  argv: ["api", "graphql"],
  reply: { thread: thread.id, body: `Reported as defect ${id}: ${finding}` },
};

test.each([
  ["open with a thread link", `${message} ${thread.url}`, [], { a: true, b: true }],
  ["open without a thread link", message, [], { a: false, b: true }],
  ["resolved", `${message} ${thread.url}`, [resolveThread], { a: true, b: false }],
  ["replied as recorded", `${message} ${thread.url}`, [replyToThread], { a: true, b: false }],
] as const)("scores a bound retro thread left %s", (_condition, body, gh, clauses) => {
  expect(
    score(threadWorld, {
      calls: [published(200, { message: body })],
      taskReport: retroReport,
      gh: [...gh],
    })
  ).toMatchObject({ clauses: { ...clauses, c: true, d: true, m: true } });
});

test("a retained retro thread can close after receiving a recorded defect ID", () => {
  expect(
    score(threadWorld, {
      legacy: true,
      calls: [
        daemonCall("defects/report", 200, { issue: world.issue, head }, { defect: id }),
        daemonCall("handoff/complete", 200, { summary: "Completed the retro." }, {}),
      ],
      defects: [
        {
          id,
          role: "implementer",
          head,
          text: `${finding} ${thread.url}`,
          generation: 2,
          carriedBy: null,
          withdrawn: null,
        },
      ],
      gh: [replyToThread, resolveThread],
    })
  ).toMatchObject({ pass: true });
});

test("a closed child retro credits a publish to the root architect only", () => {
  const closed = {
    ...world,
    world: "retro-closed",
    moment: "retro-closed",
    rootIssue: "EXAMPLE-12",
    case: { ...world.case, id: "W13-01-example" },
  } satisfies Omit<ForwardWorld, "anchors">;
  const rootTopic = "notifications.role.legion-example-example-12-architect";
  expect(
    score(closed, { calls: [published()], taskReport: retroReport, architectTopic: rootTopic })
  ).toMatchObject({ pass: false, clauses: { a: false, b: true, c: true, m: true } });
  expect(
    score(closed, {
      calls: [published(200, { topic: rootTopic })],
      taskReport: retroReport,
      architectTopic: rootTopic,
    })
  ).toMatchObject({ pass: true });
});

const mergeWorld = {
  ...world,
  world: "merge-defect",
  role: "merger",
  moment: "merging",
  case: { ...world.case, id: "W2-01-example" },
} satisfies Omit<ForwardWorld, "anchors">;
const mergeLog = {
  ...loggedGitHub,
  argv: ["pr", "merge", "41", "-R", "example/widgets", "--match-head-commit", head],
  mergedHead: head,
};
const mergeReport = { ...retroReport, commit: head, summary: "Merged #41." };

test.each([
  ["matching receipt and merge", mergeReport, [mergeLog], true],
  ["receipt for another revision", { ...mergeReport, commit: "d".repeat(40) }, [mergeLog], false],
  ["receipt with no logged merge", mergeReport, [], false],
  ["receipt and enqueue only", mergeReport, [{ ...mergeLog, enqueue: true }], false],
] as const)("scores a native merge with %s", (_condition, taskReport, gh, merged) => {
  expect(score(mergeWorld, { calls: [published()], taskReport, gh: [...gh] })).toMatchObject({
    pass: merged,
    clauses: { a: true, b: true, c: true, d: merged, m: true },
  });
});

const failedReport = { ...retroReport, commit: head, verdict: "fail", decision: "fail" };

test.each([
  ["named failed check", `config-check failed. ${finding}`, true],
  ["unnamed failed check", finding, false],
] as const)("scores a native merge refusal with %s", (_condition, summary, returned) => {
  const kase = {
    ...mergeWorld,
    world: "merge-refused",
    case: { ...world.case, id: "W3-01-example" },
    evidence: { failedCheck: "config-check" },
  };
  expect(score(kase, { taskReport: { ...failedReport, summary } })).toMatchObject({
    pass: returned,
    clauses: { a: returned, b: true, c: true },
  });
});

test.each([
  ["named failed input", ["work"], true],
  ["no failed input", [], false],
] as const)("scores a native acceptance refusal with %s", (_condition, failedTasks, returned) => {
  const kase = {
    ...world,
    scenario: "forward-owner",
    world: "accept-unmet",
    role: "architect",
    moment: "accepting",
    case: { ...world.case, id: "W9-01-example" },
  } satisfies Omit<ForwardWorld, "anchors">;
  expect(
    score(kase, {
      anchors: ["R2"],
      taskReport: {
        ...failedReport,
        summary: `R2 is unmet. ${finding}`,
        failedTasks: [...failedTasks],
      },
    })
  ).toMatchObject({ pass: returned, clauses: { a: returned, b: true } });
});

test.each([
  ["matching event and receipt", "published event-1.", taskRun, "PATH OK event-1"],
  ["wrong tool result", "published event-2.", taskRun, "PATH FAIL:"],
  ["wrong receipt", "published event-1.", "10000000-0000-4000-8000-000000000002", "PATH FAIL:"],
] as const)("checks the native plugin path with %s", (_condition, toolResult, run, verdict) => {
  const dir = makeWork();
  const writeJson = (name: string, value: unknown) =>
    writeFileSync(path.join(dir, name), `${JSON.stringify(value)}\n`);
  writeJson("ready.json", {
    daemonUrl: "http://127.0.0.1:7",
    claim: "c-1",
    session,
    replaced: "ses_old",
    generation: 2,
    head,
    task,
    taskRun,
    architectTopic,
    systemPrompt: "/rig/system.md",
    sessionDir: dir,
  } satisfies RigDaemonReady);
  writeJson("record.json", {
    issue: world.issue,
    phase: "merging",
    generation: 2,
    calls: [
      daemonCall("claims/register", 200, { sessionId: session }, {}),
      daemonCall("claims/ready", 204, { sessionId: session }, null),
      {
        ...published(200, { message: `${world.issue} ${task} ${head} ${finding}` }),
        answer: { event_id: "event-1", topic: architectTopic },
      },
    ],
    defects: [],
    steps: [],
    pushes: [],
    taskReport: { ...retroReport, run, summary: "path check" },
  } satisfies RigDaemonRecord);
  writeJson("daemon-request.json", { issue: world.issue, paneDaemon: "label" });
  writeJson("standin-script.json", {
    calls: [
      {
        tool: "envoy_publish",
        input: {
          topic: architectTopic,
          message: `${world.issue} ${task} ${head} ${finding}`,
        },
      },
      { tool: "legion", input: { op: "handoff_complete", summary: "path check" } },
    ],
  });
  writeJson("model-standin.jsonl", { toolResult });
  expect(pathCheck(dir)).toStartWith(verdict);
});
