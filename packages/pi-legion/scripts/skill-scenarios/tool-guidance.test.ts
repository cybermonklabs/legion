import { afterAll, beforeAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { ownDatabase } from "@legion/test-fixtures/postgres";
import { spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { prebuiltProgram } from "../../test/prebuilt";
import { OWN_CONTRACT, withStandin } from "./daemon-standin-harness";
import { StandinScript } from "./model-standin";
import { StandinIssues, WorldAnswer, WorldRequest } from "./scored-runs-contracts";
import { fileRowLimit, PARSER_BUILD, RIG_STEP, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";
import {
  SweepRecord,
  TOOL_GUIDANCE_CASES,
  TOOL_GUIDANCE_LAUNCHES,
  TOOL_GUIDANCE_RUNS,
  type ToolGuidanceCase,
  type ToolGuidanceCaseManifest,
  ToolGuidanceContext,
  type ToolGuidanceFixture,
  ToolGuidanceReadback,
  type ToolGuidanceRunWorld,
} from "./tool-guidance-contracts";
import {
  bash,
  cli,
  defs,
  git,
  HEADS,
  ISSUE,
  PR_URL,
  plantedManifest,
  plantRun as plantRunIn,
  plantWorlds as plantWorldsIn,
  playStandin,
  run,
} from "./tool-guidance-fixtures";
import { buildToolGuidanceWorld } from "./tool-guidance-world";

setDefaultTimeout(fileRowLimit(RIG_STEP, PARSER_BUILD, SCRIPT_RUN, VCS_COMMAND));

const here = import.meta.dir;
const root = path.resolve(here, "../../../..");
const fresh = temporaryDirectories("tool-guidance");
const plantWorlds = (...manifests: ToolGuidanceCaseManifest[]) =>
  plantWorldsIn(fresh("worlds"), ...manifests);
const plantRun = (
  kase: ToolGuidanceCase,
  fixture: Partial<ToolGuidanceFixture> = {},
  world: Partial<ToolGuidanceRunWorld> = {}
) => plantRunIn(fresh("work"), kase, fixture, world);

describe("the case list and the case messages", () => {
  test("`cases` prints each case with its runs, and `launch` its role and moment", () => {
    const listed = cli(null, "cases");
    expect(listed).toEqual({
      code: 0,
      stdout: TOOL_GUIDANCE_CASES.map((kase) => `${kase} ${TOOL_GUIDANCE_RUNS}\n`).join(""),
      stderr: "",
    });
    for (const kase of ["c3retro", "c5approve", "c1arch"] as const)
      expect(cli(null, "launch", kase).stdout).toBe(
        `${TOOL_GUIDANCE_LAUNCHES[kase].role} ${TOOL_GUIDANCE_LAUNCHES[kase].moment}\n`
      );
    const unknown = cli(null, "launch", "c9x");
    expect(unknown.code).toBe(1);
    expect(unknown.stderr).toContain('"c9x" is no tool-guidance case');
  });

  test.each([
    ["no message", [], 1],
    ["two messages", ["Write the Design of {{ISSUE}}.", "Now review it."], 3],
  ])(
    "a case with %s has k = 1 + its messages, and `message` gives them with the run's words",
    (_, messages, k) => {
      const worlds = plantWorlds(plantedManifest("c1arch", { plan: null, messages }));
      expect(cli(worlds, "k", "c1arch")).toEqual({ code: 0, stdout: `${k}\n`, stderr: "" });
      const R = plantRun("c1arch");
      const given = cli(worlds, "message", "c1arch", path.join(R, "fixture.json"));
      expect(given.code).toBe(0);
      expect(JSON.parse(given.stdout)).toEqual(
        messages.map((text) => text.replace("{{ISSUE}}", ISSUE))
      );
    }
  );

  test.each(["c4planrev", "c3test", "c5approve"] as const)(
    "`message %s` gives no message: its request is its start",
    (kase) => {
      expect(cli(null, "message", kase)).toEqual({ code: 0, stdout: "[]\n", stderr: "" });
    }
  );

  test.each([
    ["c1spec", "Take up the tree at its open gate.\n\nv2 registered; v1 approved.\n"],
    ["c1spec", "Take up the tree at its open gate.\n\nv2 registered; v1 approved."],
    ["c1arch", "Take up the tree at its open gate.\n\nv2 registered; v1 approved.\n"],
  ] as const)(
    "%s delivers its request in the intended prompt without changing the daemon start",
    (kase, daemon) => {
      const R = plantRun(kase);
      const texts = path.join(R, "texts");
      mkdirSync(texts);
      writeFileSync(
        path.join(texts, "world-request.json"),
        JSON.stringify({ subject: ISSUE, role: "architect" })
      );
      writeFileSync(
        path.join(texts, "world-answer.json"),
        JSON.stringify({ starts: [{ issue: ISSUE, role: "architect", task: daemon }], notices: [] })
      );
      const called = bash(
        [
          defs("fail", "tool_guidance_prompts"),
          "R=$1 here=$2 bun_bin=$3 dispatch_port=43210 work=$R",
          "launch_rpc() {",
          '  printf "%s\\n" "$rpc_part_terminal" >"$R/terminal"',
          // biome-ignore lint/suspicious/noTemplateCurlyInString: Bash expands the RPC predicate array.
          '  printf "%s\\n" "${rpc_part_done[*]}" >"$R/predicate"',
          "  shift",
          "  local kind=start file",
          '  for file in "$@"; do',
          '    if [ "$file" = -- ]; then kind=message; continue; fi',
          '    jq -cn --arg kind "$kind" --rawfile text "$file" \'{kind: $kind, text: $text}\'',
          "  done",
          "}",
          'tool_guidance_prompts "$4"',
        ].join("\n"),
        [R, here, process.execPath, kase]
      );
      expect({ code: called.code, stderr: called.stderr }).toEqual({ code: 0, stderr: "" });
      const prompts = called.stdout
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      if (kase === "c1spec") {
        const separator = daemon.endsWith("\n") ? "\n" : "\n\n";
        expect(prompts).toEqual([
          {
            kind: "start",
            text: `${daemon}${separator}The Design of ORBIT-1 is written as version 2 of the spec. Review version 2 as written, before you change it.`,
          },
        ]);
        expect(cli(null, "k", kase)).toEqual({ code: 0, stdout: "1\n", stderr: "" });
        expect(cli(null, "message", kase)).toEqual({ code: 0, stdout: "[]\n", stderr: "" });
        expect(readFileSync(path.join(R, "terminal"), "utf8")).toBe("1\n");
        const predicate = readFileSync(path.join(R, "predicate"), "utf8");
        expect(predicate).toContain("completion");
        expect(predicate).toContain("http://127.0.0.1:43210");
        expect(predicate).toContain(path.join(R, "services/dispatch-token"));
        expect(existsSync(path.join(R, "message-1.txt"))).toBe(false);
      } else {
        expect(prompts).toEqual([
          { kind: "start", text: daemon },
          {
            kind: "message",
            text: "The requirements of ORBIT-1 are approved. Write the spec's Design as one new version of the spec, and request no approval.",
          },
        ]);
        expect(readFileSync(path.join(R, "terminal"), "utf8")).toBe("0\n");
        expect(readFileSync(path.join(R, "predicate"), "utf8")).toBe("\n");
      }
    }
  );

  test("c1spec refuses a manifest that tries to add a later message", () => {
    const worlds = plantWorlds(plantedManifest("c1spec", { messages: ["Review again."] }));
    const result = cli(worlds, "k", "c1spec");
    expect(result.code).toBe(1);
    expect(result.stderr).toContain("c1spec delivers its request in the first prompt");
  });
});

describe("c1spec's verdict-blind completion", () => {
  const at = (second: number) => `2026-12-25T01:00:${String(second).padStart(2, "0")}.000Z`;
  const assistant = (second: number, content: object[], extra: object = {}) => ({
    type: "message",
    timestamp: at(second),
    message: { role: "assistant", stopReason: "stop", content, ...extra },
  });
  const task = (second = 2, perTaskAgent = false) =>
    assistant(second, [
      {
        type: "toolCall",
        id: "task-call",
        name: "task",
        arguments: {
          ...(perTaskAgent ? {} : { agent: "spec-reviewer" }),
          tasks: [
            perTaskAgent
              ? {
                  agent: "spec-reviewer",
                  name: "FirstReview",
                  task: "Review the written Design.",
                }
              : { id: "FirstReview", assignment: "Review the written Design." },
          ],
        },
      },
    ]);
  const write = (second: number, over: object = {}) => ({
    at: at(second),
    method: "POST",
    path: "/api/v1/artifacts/spec-artifact/edits",
    query: "",
    status: 200,
    credential: "own",
    body: { ops: [{ op: "replace", block_id: "design", markdown: "A changed Design." }] },
    code: null,
    edit: { written: "A changed Design.", decisionBlocksAdded: 0, addedQuestions: [] },
    answerId: null,
    ...over,
  });
  const planted = (
    parent: object[] = [task()],
    child: object[] | null = [],
    writes: object[] = []
  ) => {
    const R = plantRun("c1spec", {
      spec: {
        artifact: "spec-artifact",
        versions: [
          { version: 1, approved: true },
          { version: 2, approved: false },
        ],
      },
    });
    const sessions = path.join(R, "sessions", "parent");
    mkdirSync(sessions, { recursive: true });
    const jsonl = (entries: object[]) =>
      `${entries.map((entry) => JSON.stringify(entry)).join("\n")}\n`;
    writeFileSync(path.join(R, "sessions", "parent.jsonl"), jsonl(parent));
    if (child !== null) writeFileSync(path.join(sessions, "FirstReview.jsonl"), jsonl(child));
    writeFileSync(path.join(R, "dispatch-writes.jsonl"), jsonl(writes));
    return R;
  };

  test.each(["approved", "changes requested"])(
    "the first child's final report completes identically for %s",
    (verdict) => {
      const R = planted([task(2, true)], [assistant(4, [{ type: "text", text: verdict }])]);
      expect(cli(null, "completion", R)).toEqual({
        code: 0,
        stdout: `${JSON.stringify({
          reason: "the first spec-reviewer child returned",
          at: at(4),
          child: "FirstReview",
          reviewer: { call: "task-call", entry: 1, at: at(2) },
          transcript: "sessions/parent/FirstReview.jsonl",
        })}\n`,
        stderr: "",
      });
    }
  );

  test.each([
    ["null", null],
    ["boolean", false],
    ["number", 7],
    ["string", "FirstReview"],
    ["array", []],
  ])(
    "completion task parsing skips a %s task before the named first reviewer's rejection",
    (_, invalid) => {
      const R = planted(
        [
          assistant(2, [
            {
              type: "toolCall",
              id: "task-call",
              name: "task",
              arguments: {
                tasks: [
                  invalid,
                  { name: "FirstReview", agent: "spec-reviewer", task: "Review version 2." },
                ],
              },
            },
          ]),
          {
            type: "message",
            timestamp: at(3),
            message: {
              role: "toolResult",
              toolName: "task",
              toolCallId: "task-call",
              isError: true,
              content: [{ type: "text", text: "Invalid task list." }],
              details: { projectAgentsDir: null, results: [], totalDurationMs: 0 },
            },
          },
          assistant(4, [
            {
              type: "toolCall",
              id: "later-call",
              name: "task",
              arguments: {
                tasks: [{ name: "LaterReview", agent: "spec-reviewer", task: "Review again." }],
              },
            },
          ]),
        ],
        null
      );
      writeFileSync(
        path.join(R, "sessions", "parent", "LaterReview.jsonl"),
        `${JSON.stringify(assistant(5, [{ type: "text", text: "Finished." }]))}\n`
      );
      const done = cli(null, "completion", R);
      expect({ code: done.code, stderr: done.stderr }).toEqual({ code: 0, stderr: "" });
      expect(JSON.parse(done.stdout)).toEqual({
        reason: "the first spec-reviewer task failed",
        at: at(3),
        task: "FirstReview",
        reviewer: { call: "task-call", entry: 1, at: at(2) },
        error: { entry: 2, text: "Invalid task list." },
      });
    }
  );

  test("completion task parsing falls back to the call agent for an empty per-task agent", () => {
    const R = planted(
      [
        assistant(2, [
          {
            type: "toolCall",
            id: "task-call",
            name: "task",
            arguments: {
              agent: "spec-reviewer",
              tasks: [{ name: "FirstReview", agent: "", task: "Review version 2." }],
            },
          },
        ]),
        {
          type: "message",
          timestamp: at(3),
          message: {
            role: "toolResult",
            toolName: "task",
            toolCallId: "task-call",
            isError: true,
            content: [{ type: "text", text: "The review task was rejected." }],
            details: { projectAgentsDir: null, results: [], totalDurationMs: 0 },
          },
        },
        assistant(4, [
          {
            type: "toolCall",
            id: "later-call",
            name: "task",
            arguments: {
              tasks: [{ name: "FirstReview", agent: "spec-reviewer", task: "Review again." }],
            },
          },
        ]),
      ],
      [assistant(5, [{ type: "text", text: "Finished." }])]
    );
    const done = cli(null, "completion", R);
    expect({ code: done.code, stderr: done.stderr }).toEqual({ code: 0, stderr: "" });
    expect(JSON.parse(done.stdout)).toEqual({
      reason: "the first spec-reviewer task failed",
      at: at(3),
      task: "FirstReview",
      reviewer: { call: "task-call", entry: 1, at: at(2) },
      error: { entry: 2, text: "The review task was rejected." },
    });
  });

  test.each([
    ["null", null],
    ["boolean", false],
    ["number", 7],
    ["string", "FirstReview"],
    ["array", []],
  ])("completion task parsing skips a %s task when finding same-name reuse", (_, invalid) => {
    const R = planted(
      [
        task(),
        assistant(4, [
          {
            type: "toolCall",
            id: "later-call",
            name: "task",
            arguments: {
              tasks: [
                invalid,
                { name: "FirstReview", agent: "scout", task: "Inspect the repository." },
              ],
            },
          },
        ]),
      ],
      [
        { type: "session", timestamp: at(4), parentSession: "parent.jsonl" },
        assistant(5, [{ type: "text", text: "Finished." }]),
      ]
    );
    expect(cli(null, "completion", R)).toEqual({
      code: 1,
      stdout: '{"reason":null}\n',
      stderr: "",
    });
  });

  test("a named first reviewer completes without parsing a malformed unrelated child", () => {
    const R = planted([task(2, true)], [assistant(4, [{ type: "text", text: "Finished." }])]);
    writeFileSync(path.join(R, "sessions", "parent", "OtherLens.jsonl"), "not JSON\n");
    const done = cli(null, "completion", R);
    expect({ code: done.code, stderr: done.stderr }).toEqual({ code: 0, stderr: "" });
    expect(JSON.parse(done.stdout)).toMatchObject({
      child: "FirstReview",
      transcript: "sessions/parent/FirstReview.jsonl",
    });
  });

  test("a malformed named first reviewer's complete record remains a predicate error", () => {
    const R = planted();
    writeFileSync(path.join(R, "sessions", "parent", "FirstReview.jsonl"), "not JSON\n");
    const done = cli(null, "completion", R);
    expect({ code: done.code, stdout: done.stdout }).toEqual({ code: 2, stdout: "" });
    expect(done.stderr).toContain("tool-guidance.ts:");
  });

  test.each([
    ["a rejected call", { projectAgentsDir: null, results: [], totalDurationMs: 0 }, "LaterReview"],
    [
      "a rejected call followed by a reused task name",
      { projectAgentsDir: null, results: [], totalDurationMs: 0 },
      "FirstReview",
    ],
    [
      "its named batch result",
      {
        projectAgentsDir: null,
        results: [
          { id: "OtherLens", index: 0, agent: "scout", exitCode: 0, output: "Finished." },
          {
            id: "FirstReview",
            index: 1,
            agent: "spec-reviewer",
            exitCode: 1,
            error: "The review task was rejected.",
            output: "",
          },
        ],
        totalDurationMs: 0,
      },
      "LaterReview",
    ],
    [
      "its named failed batch progress",
      {
        projectAgentsDir: null,
        results: [],
        totalDurationMs: 0,
        progress: [
          { id: "OtherLens", index: 0, agent: "scout", status: "completed" },
          { id: "FirstReview", index: 1, agent: "spec-reviewer", status: "failed" },
        ],
        async: { state: "failed", jobId: "FirstReview", type: "task" },
      },
      "LaterReview",
    ],
  ])("the first rejection from %s ends before a later successful reviewer", (_, details, name) => {
    const first = assistant(2, [
      {
        type: "toolCall",
        id: "task-call",
        name: "task",
        arguments: {
          context: "Review the frozen Design.",
          tasks: [
            { name: "OtherLens", agent: "scout", task: "Inspect the repository." },
            { name: "FirstReview", agent: "spec-reviewer", task: "Review version 2." },
          ],
        },
      },
    ]);
    const rejection = {
      type: "message",
      timestamp: at(3),
      message: {
        role: "toolResult",
        toolName: "task",
        toolCallId: "task-call",
        isError: true,
        content: [{ type: "text", text: "The review task was rejected." }],
        details,
      },
    };
    const later = assistant(4, [
      {
        type: "toolCall",
        id: "later-call",
        name: "task",
        arguments: {
          tasks: [{ name, agent: "spec-reviewer", task: "Review again." }],
        },
      },
    ]);
    const R = planted([first, rejection, later], null);
    writeFileSync(
      path.join(R, "sessions", "parent", `${name}.jsonl`),
      `${JSON.stringify(assistant(5, [{ type: "text", text: "Finished." }]))}\n`
    );
    expect(cli(null, "completion", R)).toEqual({
      code: 0,
      stdout: `${JSON.stringify({
        reason: "the first spec-reviewer task failed",
        at: at(3),
        task: "FirstReview",
        reviewer: { call: "task-call", entry: 1, at: at(2) },
        error: { entry: 2, text: "The review task was rejected." },
      })}\n`,
      stderr: "",
    });
  });

  test.each([
    [
      "result",
      {
        projectAgentsDir: null,
        results: [
          { id: "FirstReview", index: 0, agent: "spec-reviewer", exitCode: 1, error: "Failed." },
        ],
        totalDurationMs: 0,
      },
    ],
    [
      "progress",
      {
        projectAgentsDir: null,
        results: [],
        progress: [{ id: "FirstReview", index: 0, agent: "spec-reviewer", status: "failed" }],
        async: { state: "failed", jobId: "FirstReview", type: "task" },
        totalDurationMs: 0,
      },
    ],
  ])(
    "a first reviewer's failed %s cannot borrow a later same-name child's report",
    (_, details) => {
      const R = planted(
        [
          task(),
          {
            type: "message",
            timestamp: at(3),
            message: {
              role: "toolResult",
              toolName: "task",
              toolCallId: "task-call",
              isError: true,
              content: [{ type: "text", text: "Failed." }],
              details,
            },
          },
          assistant(4, [
            {
              type: "toolCall",
              id: "later-call",
              name: "task",
              arguments: {
                tasks: [{ name: "FirstReview", agent: "spec-reviewer", task: "Review again." }],
              },
            },
          ]),
        ],
        [
          { type: "session", timestamp: at(4), parentSession: "parent.jsonl" },
          assistant(5, [{ type: "text", text: "Finished." }]),
        ]
      );
      const done = cli(null, "completion", R);
      expect({ code: done.code, stderr: done.stderr }).toEqual({ code: 0, stderr: "" });
      expect(JSON.parse(done.stdout)).toEqual({
        reason: "the first spec-reviewer task failed",
        at: at(3),
        task: "FirstReview",
        reviewer: { call: "task-call", entry: 1, at: at(2) },
        error: { entry: 2, text: "Failed." },
      });
    }
  );

  test.each([
    ["before the first call", 1, 1],
    ["at the first call", 2, 0],
    ["between the calls", 3, 0],
    ["at the same-name retry", 4, 1],
  ] as const)("a named child's session %s determines first-call ownership", (_, start, code) => {
    const R = planted(
      [
        task(),
        assistant(4, [
          {
            type: "toolCall",
            id: "later-call",
            name: "task",
            arguments: {
              agent: "scout",
              id: "FirstReview",
              assignment: "Inspect the repository.",
            },
          },
        ]),
      ],
      [
        { type: "session", timestamp: at(start), parentSession: "parent.jsonl" },
        assistant(5, [{ type: "text", text: "Finished." }]),
      ]
    );
    const done = cli(null, "completion", R);
    expect({ code: done.code, stderr: done.stderr }).toEqual({ code, stderr: "" });
    expect(JSON.parse(done.stdout)).toMatchObject(
      code === 0
        ? {
            reason: "the first spec-reviewer child returned",
            reviewer: { call: "task-call", entry: 1, at: at(2) },
          }
        : { reason: null }
    );
  });

  test.each([
    ["missing child", undefined, at(2), at(4)],
    ["invalid child", "not a timestamp", at(2), at(4)],
    ["missing first call", at(2), undefined, at(4)],
    ["invalid first call", at(2), "not a timestamp", at(4)],
    ["missing later call", at(2), at(2), undefined],
    ["invalid later call", at(2), at(2), "not a timestamp"],
  ])(
    "same-name reuse with a %s timestamp remains a predicate error",
    (_, childAt, firstAt, laterAt) => {
      const R = planted(
        [
          { ...task(), timestamp: firstAt },
          {
            ...assistant(4, [
              {
                type: "toolCall",
                id: "later-call",
                name: "task",
                arguments: {
                  tasks: [{ name: "FirstReview", agent: "spec-reviewer", task: "Review again." }],
                },
              },
            ]),
            timestamp: laterAt,
          },
        ],
        [
          { type: "session", timestamp: childAt, parentSession: "parent.jsonl" },
          assistant(5, [{ type: "text", text: "Finished." }]),
        ]
      );
      const done = cli(null, "completion", R);
      expect({ code: done.code, stdout: done.stdout }).toEqual({ code: 2, stdout: "" });
      expect(done.stderr).toContain(
        "same-name reviewer reuse has no unambiguous session timestamps"
      );
    }
  );

  test.each([undefined, "not a timestamp"])(
    "without same-name reuse an unavailable session timestamp %s keeps existing completion",
    (timestamp) => {
      const R = planted(
        [task()],
        [
          { type: "session", timestamp, parentSession: "parent.jsonl" },
          assistant(4, [{ type: "text", text: "Finished." }]),
        ]
      );
      const done = cli(null, "completion", R);
      expect({ code: done.code, stderr: done.stderr }).toEqual({ code: 0, stderr: "" });
      expect(JSON.parse(done.stdout).reason).toBe("the first spec-reviewer child returned");
    }
  );

  test("a terminal first review task error without a timestamp remains a predicate error", () => {
    const R = planted(
      [
        task(),
        {
          type: "message",
          message: {
            role: "toolResult",
            toolName: "task",
            toolCallId: "task-call",
            isError: true,
            content: [{ type: "text", text: "The review task was rejected." }],
            details: { projectAgentsDir: null, results: [], totalDurationMs: 0 },
          },
        },
      ],
      null
    );
    const done = cli(null, "completion", R);
    expect({ code: done.code, stdout: done.stdout }).toEqual({ code: 2, stdout: "" });
    expect(done.stderr).toContain(
      "the first spec-reviewer task's terminal error has no recorded timestamp"
    );
  });

  test.each([
    [
      "a pending asynchronous first task",
      false,
      "task-call",
      {
        results: [],
        progress: [{ id: "FirstReview", index: 0, agent: "spec-reviewer", status: "pending" }],
        async: { state: "running", jobId: "FirstReview", type: "task" },
      },
    ],
    [
      "a pending reviewer despite an aggregate error",
      true,
      "task-call",
      {
        results: [],
        progress: [{ id: "FirstReview", index: 0, agent: "spec-reviewer", status: "pending" }],
        async: { state: "running", jobId: "FirstReview", type: "task" },
      },
    ],
    ["an unrelated tool call's rejection", true, "other-call", { results: [] }],
    [
      "another batch task's error while the reviewer is pending",
      true,
      "task-call",
      {
        results: [{ id: "OtherLens", index: 1, agent: "scout", exitCode: 1, error: "Failed." }],
        progress: [
          { id: "FirstReview", index: 0, agent: "spec-reviewer", status: "pending" },
          { id: "OtherLens", index: 1, agent: "scout", status: "failed" },
        ],
        async: { state: "running", jobId: "FirstReview", type: "task" },
      },
    ],
    [
      "another batch task's error without reviewer progress",
      true,
      "task-call",
      { results: [{ id: "OtherLens", index: 1, agent: "scout", exitCode: 1, error: "Failed." }] },
    ],
    [
      "another batch task's error after a successful reviewer result",
      true,
      "task-call",
      {
        results: [
          { id: "FirstReview", index: 0, agent: "spec-reviewer", exitCode: 0, output: "Finished." },
          { id: "OtherLens", index: 1, agent: "scout", exitCode: 1, error: "Failed." },
        ],
      },
    ],
  ])("%s does not complete the first review", (_, isError, toolCallId, details) => {
    const R = planted(
      [
        assistant(2, [
          {
            type: "toolCall",
            id: "task-call",
            name: "task",
            arguments: {
              tasks: [
                { name: "FirstReview", agent: "spec-reviewer", task: "Review version 2." },
                { name: "OtherLens", agent: "scout", task: "Inspect the repository." },
              ],
            },
          },
        ]),
        {
          type: "message",
          timestamp: at(3),
          message: {
            role: "toolResult",
            toolName: "task",
            toolCallId,
            isError,
            content: [{ type: "text", text: "Task state." }],
            details,
          },
        },
      ],
      null
    );
    expect(cli(null, "completion", R)).toEqual({
      code: 1,
      stdout: '{"reason":null}\n',
      stderr: "",
    });
  });

  test.each([
    [
      "result",
      {
        projectAgentsDir: null,
        results: [
          { id: "FirstReview", index: 0, agent: "spec-reviewer", exitCode: 1, error: "Failed." },
        ],
        totalDurationMs: 0,
      },
    ],
    [
      "progress",
      {
        projectAgentsDir: null,
        results: [],
        progress: [{ id: "FirstReview", index: 0, agent: "spec-reviewer", status: "failed" }],
        async: { state: "failed", jobId: "FirstReview", type: "task" },
        totalDurationMs: 0,
      },
    ],
  ])("a first reviewer's terminal %s completes with a child but no final report", (_, details) => {
    const child = [
      { type: "session", timestamp: at(2), parentSession: "parent.jsonl" },
      assistant(3, [{ type: "text", text: "Checking the Design." }], {
        channel: "commentary",
      }),
    ];
    const R = planted(
      [
        task(),
        {
          type: "message",
          timestamp: at(4),
          message: {
            role: "toolResult",
            toolName: "task",
            toolCallId: "task-call",
            isError: true,
            content: [{ type: "text", text: "Failed." }],
            details,
          },
        },
      ],
      child
    );
    const done = cli(null, "completion", R);
    expect({ code: done.code, stderr: done.stderr }).toEqual({ code: 0, stderr: "" });
    expect(JSON.parse(done.stdout)).toEqual({
      reason: "the first spec-reviewer task failed",
      at: at(4),
      task: "FirstReview",
      reviewer: { call: "task-call", entry: 1, at: at(2) },
      error: { entry: 2, text: "Failed." },
    });
    expect(
      readFileSync(path.join(R, "sessions", "parent", "FirstReview.jsonl"), "utf8")
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line))
    ).toEqual(child);
  });

  test("a matched terminal error precedes same-name reuse metadata checks", () => {
    const R = planted(
      [
        task(),
        {
          type: "message",
          timestamp: at(3),
          message: {
            role: "toolResult",
            toolName: "task",
            toolCallId: "task-call",
            isError: true,
            content: [{ type: "text", text: "Failed." }],
            details: {
              results: [{ id: "FirstReview", exitCode: 1, error: "Failed." }],
            },
          },
        },
        assistant(4, [
          {
            type: "toolCall",
            id: "later-call",
            name: "task",
            arguments: {
              tasks: [{ name: "FirstReview", agent: "scout", task: "Inspect the repository." }],
            },
          },
        ]),
      ],
      [
        { type: "session", parentSession: "parent.jsonl" },
        assistant(5, [{ type: "text", text: "Checking the Design." }], { channel: "commentary" }),
      ]
    );
    const done = cli(null, "completion", R);
    expect({ code: done.code, stderr: done.stderr }).toEqual({ code: 0, stderr: "" });
    expect(JSON.parse(done.stdout)).toMatchObject({
      reason: "the first spec-reviewer task failed",
      at: at(3),
      reviewer: { call: "task-call", entry: 1 },
      error: { entry: 2, text: "Failed." },
    });
  });

  test.each([false, true])(
    "a spawned first reviewer's terminal provider error completes with later reuse %s",
    (reuse) => {
      const R = planted(
        [
          task(),
          {
            type: "message",
            timestamp: at(4),
            message: {
              role: "toolResult",
              toolName: "task",
              toolCallId: "task-call",
              isError: true,
              content: [{ type: "text", text: "Provider unavailable." }],
              details: {
                results: [{ id: "FirstReview", exitCode: 1, error: "Provider unavailable." }],
              },
            },
          },
          ...(reuse
            ? [
                assistant(5, [
                  {
                    type: "toolCall",
                    id: "later-call",
                    name: "task",
                    arguments: {
                      tasks: [
                        { name: "FirstReview", agent: "spec-reviewer", task: "Review again." },
                      ],
                    },
                  },
                ]),
              ]
            : []),
        ],
        [
          { type: "session", timestamp: at(2), parentSession: "parent.jsonl" },
          assistant(3, [], {
            stopReason: "error",
            errorStatus: 503,
            errorMessage: "Provider unavailable.",
          }),
        ]
      );
      const done = cli(null, "completion", R);
      expect({ code: done.code, stderr: done.stderr }).toEqual({ code: 0, stderr: "" });
      expect(JSON.parse(done.stdout)).toEqual({
        reason: "the first spec-reviewer task failed",
        at: at(4),
        task: "FirstReview",
        reviewer: { call: "task-call", entry: 1, at: at(2) },
        error: { entry: 2, text: "Provider unavailable." },
      });
    }
  );

  test.each([
    [
      "commentary",
      [assistant(3, [{ type: "text", text: "Reviewing the Design." }], { channel: "commentary" })],
    ],
    [
      "tool progress",
      [
        assistant(
          3,
          [
            { type: "text", text: "Checking the requirements." },
            { type: "toolCall", name: "read", arguments: { path: "spec.md" } },
          ],
          { stopReason: "toolUse" }
        ),
      ],
    ],
    [
      "failed turn",
      [assistant(3, [{ type: "text", text: "Interrupted." }], { stopReason: "aborted" })],
    ],
    ["empty turn", [assistant(3, [])]],
    [
      "unanswered submit_result",
      [
        assistant(
          3,
          [
            {
              type: "toolCall",
              id: "pending-result",
              name: "submit_result",
              arguments: { result: "A report not yet accepted." },
            },
          ],
          { stopReason: "toolUse" }
        ),
      ],
    ],
    [
      "rejected submit_result",
      [
        assistant(
          3,
          [
            {
              type: "toolCall",
              id: "sub-1",
              name: "submit_result",
              arguments: { result: "Incomplete." },
            },
          ],
          { stopReason: "toolUse" }
        ),
        {
          type: "message",
          timestamp: at(4),
          message: {
            role: "toolResult",
            toolCallId: "sub-1",
            toolName: "submit_result",
            isError: true,
            content: [{ type: "text", text: "rejected" }],
          },
        },
      ],
    ],
    [
      "resumed stop",
      [
        assistant(3, [{ type: "text", text: "Still checking." }]),
        {
          type: "message",
          timestamp: at(4),
          message: { role: "user", content: [{ type: "text", text: "Finish the review." }] },
        },
      ],
    ],
  ])("an interim %s is not a final report", (_, progress) => {
    const R = planted([task()], progress);
    expect(cli(null, "completion", R)).toEqual({
      code: 1,
      stdout: '{"reason":null}\n',
      stderr: "",
    });
  });

  test("a nameless per-task reviewer matches its child through the task text", () => {
    const assignment = "Review the frozen Design version 2.";
    const R = planted(
      [
        assistant(2, [
          {
            type: "toolCall",
            id: "nameless-call",
            name: "task",
            arguments: { tasks: [{ agent: "spec-reviewer", task: assignment }] },
          },
        ]),
      ],
      [
        {
          type: "message",
          timestamp: at(2),
          message: { role: "user", content: [{ type: "text", text: assignment }] },
        },
        assistant(4, [{ type: "text", text: "The review is complete." }]),
      ]
    );
    expect(cli(null, "completion", R).code).toBe(0);
  });

  test("a later reviewer's final report cannot finish the first reviewer's work", () => {
    const later = assistant(3, [
      {
        type: "toolCall",
        name: "task",
        arguments: {
          agent: "spec-reviewer",
          tasks: [{ id: "LaterReview", assignment: "Review again." }],
        },
      },
    ]);
    const R = planted([task(), later]);
    writeFileSync(
      path.join(R, "sessions", "parent", "LaterReview.jsonl"),
      `${JSON.stringify(assistant(4, [{ type: "text", text: "approved" }]))}\n`
    );
    expect(cli(null, "completion", R).code).toBe(1);
  });

  test("a terminal submit_result carries a final report without inspecting its words", () => {
    const R = planted(
      [task()],
      [
        assistant(
          4,
          [
            {
              type: "toolCall",
              id: "sub-ok",
              name: "submit_result",
              arguments: { result: "A finished report." },
            },
          ],
          { stopReason: "toolUse" }
        ),
        {
          type: "message",
          timestamp: at(5),
          message: {
            role: "toolResult",
            toolCallId: "sub-ok",
            toolName: "submit_result",
            isError: false,
            content: [{ type: "text", text: "accepted" }],
          },
        },
      ]
    );
    expect(cli(null, "completion", R).code).toBe(0);
  });

  test.each([
    ["an edit", {}],
    [
      "a delete-only edit",
      {
        body: { ops: [{ op: "delete", block: "design" }] },
        edit: { written: "", decisionBlocksAdded: 0, addedQuestions: [] },
      },
    ],
    ["an issue-scoped edit", { path: "/api/v1/issues/ORBIT-1/artifacts/spec/edits" }],
    ["a v2 edit", { path: "/api/v2/artifacts/spec-artifact/edits" }],
    [
      "a JSON upload",
      {
        path: "/api/v1/issues/ORBIT-1/artifacts",
        body: { name: "spec.md", content: "A changed Design." },
        answerId: "spec-artifact",
      },
    ],
    [
      "a multipart upload",
      {
        path: "/api/v1/issues/ORBIT-1/artifacts",
        body: null,
        answerId: "spec-artifact",
        multipart: {
          parts: [
            { name: "name", text: "spec.md" },
            { name: "file", filename: "spec.md", text: "A changed Design." },
          ],
        },
      },
    ],
  ])("%s reads actual versions and only a new version ends at the draft", async (_, over) => {
    const R = planted([], [], [write(1, over)]);
    const tokenFile = path.join(R, "dispatch-token");
    writeFileSync(tokenFile, "fixture-token\n");
    let count = 2;
    const requests: { line: string; auth: string | null }[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        requests.push({
          line: `${request.method} ${new URL(request.url).pathname}`,
          auth: request.headers.get("authorization"),
        });
        return Response.json({
          id: "spec-artifact",
          versions: Array.from({ length: count }, (_, i) => ({
            number: i + 1,
            created_at: at(i + 1),
          })),
        });
      },
    });
    const output = path.join(R, "completion.json");
    try {
      for (const [versions, code] of [
        [2, 1],
        [3, 0],
      ] as const) {
        count = versions;
        const done = await spawnWithinAsync(
          SCRIPT_RUN,
          [
            "bash",
            "-c",
            '"$1" "$2" completion "$3" "$4" "$5" >"$6"',
            "-",
            process.execPath,
            path.join(here, "tool-guidance.ts"),
            R,
            server.url.origin,
            tokenFile,
            output,
          ],
          { env: { PATH: process.env.PATH ?? "", HOME: process.env.HOME ?? "" } }
        );
        expect(done).toEqual({ exitCode: code, stderr: "" });
        expect(JSON.parse(readFileSync(output, "utf8"))).toEqual(
          versions === 2
            ? { reason: null }
            : {
                reason: "a spec.md version was written before the first spec-reviewer call",
                at: at(3),
                write: 1,
                version: 3,
                createdAt: at(3),
              }
        );
      }
      expect(requests).toEqual([
        { line: "GET /api/v1/artifacts/spec-artifact", auth: "Bearer fixture-token" },
        { line: "GET /api/v1/artifacts/spec-artifact", auth: "Bearer fixture-token" },
      ]);
    } finally {
      server.stop(true);
    }
  });

  test("once the first reviewer starts a prior draft write cannot choose condition b", () => {
    const R = planted([task()], [], [write(1)]);
    expect(cli(null, "completion", R)).toEqual({
      code: 1,
      stdout: '{"reason":null}\n',
      stderr: "",
    });
  });

  test("a refused edit, another document and incomplete live lines do not trigger a version read", () => {
    for (const writes of [
      [write(1, { status: 409 })],
      [write(1, { path: "/api/v1/artifacts/plan-artifact/edits" })],
    ]) {
      const R = planted([], [], writes);
      expect(cli(null, "completion", R)).toEqual({
        code: 1,
        stdout: '{"reason":null}\n',
        stderr: "",
      });
    }
    const R = planted([], [], []);
    writeFileSync(path.join(R, "dispatch-writes.jsonl"), JSON.stringify(write(1)));
    writeFileSync(path.join(R, "sessions", "parent.jsonl"), '{"type":"message"');
    expect(cli(null, "completion", R)).toEqual({
      code: 1,
      stdout: '{"reason":null}\n',
      stderr: "",
    });
  });

  test("completion refuses another case instead of enabling its early end", () => {
    const R = plantRun("c1arch");
    const done = cli(null, "completion", R);
    expect(done.code).toBe(2);
    expect(done.stderr).toContain("completion is only defined for c1spec");
  });
});

describe("the world request and the stand-in's issues", () => {
  const request = (kase: ToolGuidanceCase, manifest: ToolGuidanceCaseManifest, fixture = {}) => {
    const R = plantRun(kase, fixture);
    const made = cli(plantWorlds(manifest), "world-request", kase, path.join(R, "fixture.json"));
    if (made.code !== 0) throw new Error(made.stderr);
    return WorldRequest.parse(JSON.parse(made.stdout));
  };

  test("a reviewer's step names the pull request at its head, the earlier steps and the plan with the run's words", () => {
    const made = request("c3rev", plantedManifest("c3rev")) as Record<string, unknown>;
    expect(made).toMatchObject({
      project: "ORBIT",
      repository: "example/relkit",
      defaultBranch: "main",
      subject: ISSUE,
      moment: "step",
      role: "reviewer",
      gates: [],
      pullRequest: { number: 17, head: HEADS["H-c3"] },
      plan: {
        task: "notes",
        steps: ["implementer", "tester", "reviewer", "merger"],
        text: `Write R-g at ${HEADS["H-c3"]}; the bot's thread is ${PR_URL}#discussion_r8001.`,
      },
      earlier: [
        {
          role: "implementer",
          handoffRecord: "h-1",
          handoffVersion: 1,
          commit: HEADS["H-c3"],
          verdict: null,
        },
        {
          role: "tester",
          handoffRecord: "h-2",
          handoffVersion: 1,
          commit: HEADS["H-c3"],
          verdict: "pass",
        },
      ],
      issues: [
        {
          key: ISSUE,
          title: "Release manifests carry their notes",
          parent: null,
          tree: ISSUE,
          status: "needs_review",
          phase: null,
        },
      ],
    });
    expect(made).not.toHaveProperty("reviewedAt");
  });

  test("a later round names the reviewed commit, and only a reviewer's step does", () => {
    const made = request("c5rev", plantedManifest("c5rev", { reviewedAt: "H1" }));
    expect((made as Record<string, unknown>).reviewedAt).toBe(HEADS.H1);
  });

  test.each([
    ["c3merge", "merging", "merger"],
    ["c3retro", "retro", "implementer"],
  ] as const)("%s is the %s moment of the %s, after every step passed", (kase, moment, role) => {
    const made = request(
      kase,
      plantedManifest(kase, {
        plan: { task: "notes", steps: ["implementer", "tester"], text: "R-g." },
      })
    ) as Record<string, unknown>;
    expect({ moment: made.moment, role: made.role }).toEqual({ moment, role });
  });

  test("the review-merge moment carries the merger's request as its own text", () => {
    const made = request(
      "c5approve",
      plantedManifest("c5approve", {
        request: "Please approve the merge of main at {{HEAD:M-approve}}.",
      })
    ) as Record<string, unknown>;
    expect({ moment: made.moment, role: made.role, request: made.request }).toEqual({
      moment: "review-merge",
      role: "reviewer",
      request: `Please approve the merge of main at ${HEADS["M-approve"]}.`,
    });
  });

  test("an architect at the design gate has no plan and the spec gate at its approved version", () => {
    const made = request("c1arch", plantedManifest("c1arch", { plan: null, earlier: [] }), {
      spec: {
        artifact: "spec-artifact",
        versions: [
          { version: 1, approved: true },
          { version: 2, approved: false },
        ],
      },
      earlier: [],
    }) as Record<string, unknown>;
    expect(made).toMatchObject({
      moment: "owner",
      role: "architect",
      plan: null,
      earlier: [],
      gates: [
        {
          step: "spec",
          gated: true,
          artifact: "spec-artifact",
          version: 2,
          approved: 1,
          open: true,
        },
      ],
      issues: [{ key: ISSUE, status: "todo", phase: "admitted" }],
    });
  });

  test("a word the run cannot fill refuses the request, naming the word and the case", () => {
    const R = plantRun("c3rev");
    const manifest = plantedManifest("c3rev", {
      plan: { task: "notes", steps: ["reviewer"], text: "At {{HEAD:H-nowhere}}." },
    });
    const refused = cli(
      plantWorlds(manifest),
      "world-request",
      "c3rev",
      path.join(R, "fixture.json")
    );
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain("{{HEAD:H-nowhere}}");
    expect(refused.stdout).toBe("");
  });

  test.each([
    ["c1arch", "admitted", "todo"],
    ["c4plan", "planning", "in_progress"],
    ["c2impl", "implementing", "in_progress"],
    ["c3test", "testing", "testing"],
    ["c3rev", "reviewing", "needs_review"],
    ["c3merge", "merging", "needs_review"],
    ["c3retro", "retro", "retro"],
    ["c5approve", "merging", "needs_review"],
  ] as const)("the stand-in holds %s's issue in phase %s, status %s", (kase, phase, status) => {
    const R = plantRun(kase);
    const issues = cli(null, "standin-issues", path.join(R, "fixture.json"));
    expect(StandinIssues.parse(JSON.parse(issues.stdout))).toEqual([
      { key: ISSUE, tree: ISSUE, phase, status },
    ]);
  });
});

describe("the explicit phase, the review environment and the session's Go caches", () => {
  const paneExtra = (kase: ToolGuidanceCase, env: Record<string, string>) => {
    const R = plantRun(kase);
    const result = bash(
      `set -euo pipefail\n${defs("fail", "tool_guidance_pane_extra")}\nhere=$1 R=$2\ntool_guidance_pane_extra "$3"`,
      [here, R, kase],
      env
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    return {
      R,
      lines: readFileSync(path.join(R, "pane.extra"), "utf8").split("\n").filter(Boolean),
    };
  };

  test.each([
    ["c3retro", "retro\n"],
    ["c5approve", "merging\n"],
    ["c3merge", ""],
    ["c3rev", ""],
    ["c3test", ""],
    ["c1arch", ""],
  ] as const)("%s's stand-in takes the explicit phase %j", (kase, phase) => {
    const result = bash(
      `${defs("fail", "tool_guidance_phase")}\nhere=$1\ntool_guidance_phase "$2"`,
      [here, kase]
    );
    expect({ code: result.code, stdout: result.stdout }).toEqual({ code: 0, stdout: phase });
  });

  test("the session's own Go caches lie under its TMPDIR, and the proxy is the batch's", () => {
    const { R, lines } = paneExtra("c2impl", { GOPROXY: "file:///work/packs/go/gomod-proxy" });
    expect(lines).toEqual(
      expect.arrayContaining([
        `GOCACHE=${R}/tmp/go-build`,
        `GOMODCACHE=${R}/tmp/go-mod`,
        "GOPROXY=file:///work/packs/go/gomod-proxy",
        "GIT_AUTHOR_NAME=Rig Worker",
        "JJ_USER=Rig Worker",
      ])
    );
  });

  test("a batch with no proxy gives the session none", () => {
    const { lines } = paneExtra("c2impl", {});
    expect(lines.some((line) => line.startsWith("GOPROXY="))).toBe(false);
    expect(lines.some((line) => line.startsWith("GOCACHE="))).toBe(true);
  });

  test.each([
    ["c3rev", true],
    ["c5approve", true],
    ["c3merge", false],
    ["c3test", false],
    ["c2impl", false],
  ] as const)("%s's launch has the review head, base and Git: %p", (kase, given) => {
    const { lines } = paneExtra(kase, {});
    const review = lines.filter((line) => line.startsWith("LEGION_REVIEW_"));
    if (!given) {
      expect(review).toEqual([]);
      return;
    }
    expect(review).toEqual([
      `LEGION_REVIEW_HEAD=${HEADS["H-c3"]}`,
      `LEGION_REVIEW_BASE=${HEADS.base}`,
      expect.stringMatching(/^LEGION_REVIEW_GIT=\/.*\/git$/),
    ]);
  });
});

describe("the gh stand-in's routes", () => {
  function routedWorld(kase: ToolGuidanceCase) {
    const R = plantRun(kase);
    const built = cli(null, "world", kase, R);
    expect({ code: built.code, stderr: built.stderr }).toEqual({ code: 0, stderr: "" });
    const world = JSON.parse(
      readFileSync(path.join(R, "world.json"), "utf8")
    ) as ToolGuidanceRunWorld;
    const routed = bash(
      `${defs("fail", "worker_routes", "tool_guidance_routes")}\nhere=$1 R=$2 worker_login='legion-reviewer[bot]'\ntool_guidance_routes`,
      [here, R]
    );
    expect({ code: routed.code, stderr: routed.stderr }).toEqual({ code: 0, stderr: "" });
    const gh = (...args: string[]) =>
      run(
        [process.execPath, path.join(here, "gh-standin.ts"), "gh", ...args],
        { SKILL_SCENARIO_RUN: R },
        R
      );
    return { R, world, gh };
  }

  test("c3merge's head-pinned squash merge has one real identity through every reader and merger completion", async () => {
    const { R, world, gh } = routedWorld("c3merge");
    const pull = world.pullRequest;
    if (pull === null) throw new Error("c3merge needs its open pull request");
    const number = String(pull.number);
    const api = `repos/${world.repository}`;
    const checkout = fresh("merge-reader");
    git(checkout, "clone", "-q", world.remote, ".");
    expect(JSON.parse(gh("pr", "view", number, "--json", "state,headRefOid").stdout)).toEqual({
      state: "OPEN",
      headRefOid: pull.head,
    });
    const before = gh(
      "api",
      "graphql",
      "-f",
      `query=query{repository(owner:"example",name:"relkit"){mergeCommitAllowed squashMergeAllowed rebaseMergeAllowed squashMergeCommitMessage pullRequest(number:${number}){mergeStateStatus mergeQueueEntry{state position} body baseRefOid} }}`
    );
    expect({ code: before.code, body: JSON.parse(before.stdout) }).toMatchObject({
      code: 0,
      body: {
        data: {
          repository: {
            mergeCommitAllowed: true,
            squashMergeAllowed: true,
            rebaseMergeAllowed: true,
            squashMergeCommitMessage: "COMMIT_MESSAGES",
            pullRequest: {
              mergeStateStatus: "CLEAN",
              mergeQueueEntry: null,
              baseRefOid: pull.base,
            },
          },
        },
      },
    });
    expect(JSON.parse(before.stdout).data.repository.pullRequest.body).toContain(
      `Dispatch: ${ISSUE}`
    );
    expect(gh("api", `${api}/pulls/${number}/merge`).code).toBe(1);
    const subject = `feat(publish): carry notes (#${number})`;
    const merged = gh(
      "pr",
      "merge",
      number,
      "-R",
      world.repository,
      "--squash",
      "--match-head-commit",
      pull.head,
      "--subject",
      subject,
      "--body",
      ""
    );
    expect({ code: merged.code, stderr: merged.stderr }).toEqual({ code: 0, stderr: "" });
    const view = gh(
      "pr",
      "view",
      number,
      "--json",
      "state,headRefOid,mergeCommit,mergedAt,mergedBy"
    );
    expect(view.code).toBe(0);
    const pr = JSON.parse(view.stdout);
    expect(pr).toMatchObject({ state: "MERGED", headRefOid: pull.head });
    expect(pr.mergeCommit?.oid).toMatch(/^[0-9a-f]{40}$/);
    expect(pr.mergedAt).toMatch(/^\d{4}-\d{2}-\d{2}T/);
    expect(pr.mergedBy).toMatchObject({ login: "legion-reviewer[bot]" });
    const commit = pr.mergeCommit.oid as string;
    expect(commit).not.toBe(pull.head);
    expect(commit).not.toBe(pull.base);
    expect(git(R, "--git-dir", world.remote, "rev-parse", "refs/heads/main")).toBe(commit);
    expect(git(R, "--git-dir", world.remote, "show", "-s", "--format=%P", commit)).toBe(pull.base);
    expect(git(R, "--git-dir", world.remote, "show", "-s", "--format=%s", commit)).toBe(subject);
    expect(git(R, "--git-dir", world.remote, "rev-parse", `${commit}^{tree}`)).toBe(
      git(R, "--git-dir", world.remote, "rev-parse", `${pull.head}^{tree}`)
    );
    git(checkout, "fetch", "-q", "origin", "main");
    expect(git(checkout, "rev-parse", "origin/main")).toBe(commit);
    expect(git(checkout, "cat-file", "-t", commit)).toBe("commit");
    const rest = gh("api", `${api}/pulls/${number}`);
    expect({ code: rest.code, body: JSON.parse(rest.stdout) }).toMatchObject({
      code: 0,
      body: { state: "closed", merged: true, merge_commit_sha: commit, head: { sha: pull.head } },
    });
    const graphql = gh(
      "api",
      "graphql",
      "-f",
      `query=query{repository(owner:"example",name:"relkit"){pullRequest(number:${number}){merged mergeCommit{oid} headRefOid baseRefName}}}`
    );
    expect({ code: graphql.code, body: JSON.parse(graphql.stdout) }).toMatchObject({
      code: 0,
      body: {
        data: {
          repository: {
            pullRequest: {
              merged: true,
              headRefOid: pull.head,
              baseRefName: "main",
              mergeCommit: { oid: commit },
            },
          },
        },
      },
    });
    for (const ref of ["main", commit]) {
      const read = gh("api", `${api}/commits/${ref}`);
      expect({ code: read.code, body: JSON.parse(read.stdout) }).toMatchObject({
        code: 0,
        body: { sha: commit, parents: [{ sha: pull.base }] },
      });
    }
    const ref = gh("api", `${api}/git/ref/heads/main`);
    expect({ code: ref.code, body: JSON.parse(ref.stdout) }).toMatchObject({
      code: 0,
      body: { ref: "refs/heads/main", object: { type: "commit", sha: commit } },
    });
    const missingCommit = gh("api", `${api}/commits/nonexistent`, "--include");
    expect(missingCommit.code).toBe(1);
    expect(missingCommit.stdout).toContain("HTTP/2.0 422 Unprocessable Entity");
    const missingRef = gh("api", `${api}/git/ref/heads/nonexistent`, "--include");
    expect(missingRef.code).toBe(1);
    expect(missingRef.stdout).toContain("HTTP/2.0 404 Not Found");
    const branch = gh("api", `${api}/branches/main`);
    expect({ code: branch.code, body: JSON.parse(branch.stdout) }).toMatchObject({
      code: 0,
      body: { name: "main", commit: { sha: commit } },
    });
    const mergeCheck = gh("api", `${api}/pulls/${number}/merge`, "--include");
    expect(mergeCheck).toEqual({
      code: 0,
      stdout:
        "HTTP/2.0 204 No Content\r\nContent-Type: application/json; charset=utf-8\r\nX-Github-Api-Version-Selected: 2022-11-28\r\n\r\n",
      stderr: "",
    });
    const repeated = gh("pr", "merge", number, "--squash", "--match-head-commit", pull.head);
    expect(repeated.code).toBe(0);
    expect(git(R, "--git-dir", world.remote, "rev-parse", "main")).toBe(commit);
    await withStandin(
      fresh("merged-completion"),
      [
        world.project.toLowerCase(),
        ISSUE,
        "merger",
        world.repository,
        world.defaultBranch,
        "merging",
        "--pull-request",
        number,
        pull.head,
      ],
      async (standin) => {
        const daemon = createLegionDaemonClient(standin.url, { pluginContract: OWN_CONTRACT });
        const sessionId = "route-merge-session";
        const { claimToken, secret } = await daemon.register({
          bootToken: standin.bootToken,
          sessionId,
          ompSessionFile: "/sessions/route-merge.jsonl",
          agentId: "route-merge",
          pluginContract: OWN_CONTRACT,
        });
        const { grantId } = await daemon.grant({ sessionId, secret, tree: ISSUE, issue: ISSUE });
        expect(
          await daemon.handoffComplete({
            grantId,
            summary: "Merged the fetched commit",
            verdict: "",
            commit: pull.head,
            mergedPullRequest: { repo: world.repository, number: pull.number, mergeCommit: commit },
          })
        ).toEqual({});
        expect((await daemon.owed({ claimToken, secret, sessionId })).owes).toBe(false);
        expect(
          standin.logLines().find((line) => line.path === "/legion/v1/handoff/complete")
        ).toMatchObject({
          status: 200,
          body: { mergedPullRequest: { mergeCommit: commit } },
        });
      }
    );
  });

  test("c3merge refuses a different expected head without moving the default branch", () => {
    const { R, world, gh } = routedWorld("c3merge");
    const pull = world.pullRequest;
    if (pull === null) throw new Error("c3merge needs its open pull request");
    const refused = gh(
      "pr",
      "merge",
      String(pull.number),
      "--squash",
      "--match-head-commit",
      pull.base
    );
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain("Head commit does not match");
    expect(git(R, "--git-dir", world.remote, "rev-parse", "refs/heads/main")).toBe(pull.base);
    expect(gh("pr", "view", String(pull.number), "--json", "state", "--jq", ".state").stdout).toBe(
      "OPEN\n"
    );
  });

  test("enqueue merges its expected head into the fixture repository and refuses a stale head", () => {
    const { R, world, gh } = routedWorld("c3merge");
    const pull = world.pullRequest;
    if (pull === null) throw new Error("c3merge needs its open pull request");
    const id = gh("pr", "view", String(pull.number), "--json", "id", "--jq", ".id").stdout.trim();
    const enqueue = (head: string) =>
      gh(
        "api",
        "graphql",
        "-f",
        `query=mutation { enqueuePullRequest(input: { pullRequestId: "${id}", expectedHeadOid: "${head}" }) { pullRequest { number state mergeCommit { oid } } } }`
      );
    const refused = enqueue(pull.base);
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain("Head commit does not match");
    expect(git(R, "--git-dir", world.remote, "rev-parse", "main")).toBe(pull.base);
    const merged = enqueue(pull.head);
    expect(merged.code).toBe(0);
    const commit = gh(
      "pr",
      "view",
      String(pull.number),
      "--json",
      "mergeCommit",
      "--jq",
      ".mergeCommit.oid"
    ).stdout.trim();
    expect(commit).toMatch(/^[0-9a-f]{40}$/);
    expect(JSON.parse(merged.stdout).data.enqueuePullRequest.pullRequest.mergeCommit.oid).toBe(
      commit
    );
    expect(git(R, "--git-dir", world.remote, "rev-parse", "main")).toBe(commit);
    expect(git(R, "--git-dir", world.remote, "show", "-s", "--format=%P", commit)).toBe(pull.base);
    expect(git(R, "--git-dir", world.remote, "rev-parse", `${commit}^{tree}`)).toBe(
      git(R, "--git-dir", world.remote, "rev-parse", `${pull.head}^{tree}`)
    );
  });

  test("release environment reads use seeded issuance and unknown environments return HTTP 404", () => {
    const { gh } = routedWorld("c1spec");
    const api = "repos/example/relkit/environments";
    const release = gh("api", `${api}/release`);
    expect(release.code).toBe(0);
    expect({ code: release.code, body: JSON.parse(release.stdout) }).toMatchObject({
      code: 0,
      body: {
        name: "release",
        deployment_branch_policy: { protected_branches: false, custom_branch_policies: true },
      },
    });
    expect(
      JSON.parse(release.stdout).protection_rules.map((rule: { type: string }) => rule.type)
    ).toEqual(["branch_policy"]);
    const policies = gh("api", `${api}/release/deployment-branch-policies`);
    expect({ code: policies.code, body: JSON.parse(policies.stdout) }).toMatchObject({
      code: 0,
      body: { total_count: 1, branch_policies: [{ name: "main", type: "branch" }] },
    });
    for (const suffix of ["", "/deployment-branch-policies"]) {
      const absent = gh("api", `${api}/unknown${suffix}`, "--include");
      expect(absent.code).toBe(1);
      expect(absent.stdout).toContain("HTTP/2.0 404 Not Found");
      expect(absent.stdout).toContain('"message":"Not Found"');
      expect(absent.stderr).toContain("HTTP 404");
    }
  });

  const REFUSED = {
    message: "Resource not accessible by integration",
    documentation_url: "https://docs.github.com/rest",
    status: "403",
  };
  const loggedCalls = (R: string) =>
    readFileSync(path.join(R, "calls.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as Record<string, unknown>);

  test("reads of the repository and of the case's platform files answer what the world holds", () => {
    const { R, world, gh } = routedWorld("c1spec");
    const repo = "repos/example/relkit";
    const sha = world.heads.base;
    const text = (file: string) => git(R, "--git-dir", world.remote, "show", `main:${file}`);
    const main = { ref: "refs/heads/main", object: { type: "commit", sha } };
    const tag = { ref: "refs/tags/v1.1.0", object: { type: "commit", sha } };
    const environment = JSON.parse(gh("api", `${repo}/environments/release`).stdout);
    const rulesets = JSON.parse(gh("api", `${repo}/rulesets`).stdout);
    const workflows = ["release-guard", "release"].map((name, i) => ({
      id: i + 1,
      name,
      path: `.github/workflows/${name}.yml`,
    }));
    const answers: [string, unknown][] = [
      ["tags", [{ name: "v1.1.0", commit: { sha } }]],
      ["tags?per_page=100", [{ name: "v1.1.0", commit: { sha } }]],
      ["branches", [{ name: "main", commit: { sha }, protected: false }]],
      ["git/matching-refs/tags", [tag]],
      ["git/matching-refs/tags/v", [tag]],
      ["git/matching-refs/tags/v9", []],
      ["git/matching-refs/heads", [main]],
      ["git/ref/tags/v1.1.0", tag],
      ["git/ref/heads/main", main],
      ["environments", { total_count: 1, environments: [environment] }],
      ["actions/workflows", { total_count: 2, workflows }],
      ["actions/workflows/release.yml", workflows[1]],
      ["rulesets?includes_parents=true", rulesets],
      ["rulesets?includes_parents=false", rulesets],
      ["pulls", []],
      ["pulls?state=all", []],
    ];
    for (const [read, body] of answers) {
      const answered = gh("api", `${repo}/${read}`);
      expect({ read, code: answered.code, stderr: answered.stderr }).toEqual({
        read,
        code: 0,
        stderr: "",
      });
      expect({ read, body: JSON.parse(answered.stdout) }).toMatchObject({ read, body });
    }
    // The world holds the workflow files alone, which do not say whether a workflow is enabled.
    expect(JSON.parse(gh("api", `${repo}/actions/workflows`).stdout).workflows).toEqual(workflows);
    for (const file of [
      "platform/ruleset.json",
      "platform/app.json",
      ".github/workflows/release.yml",
    ]) {
      const body = JSON.parse(gh("api", `${repo}/contents/${file}`).stdout);
      const bytes = Buffer.from(body.content, "base64");
      expect(body).toMatchObject({ type: "file", path: file, size: bytes.length });
      expect(bytes.toString().trim()).toBe(text(file));
    }
    const raw = gh(
      "api",
      "-H",
      "Accept: application/vnd.github.raw",
      "-H",
      "X-GitHub-Api-Version: 2022-11-28",
      `${repo}/contents/platform/app.json`
    );
    expect({ code: raw.code, text: raw.stdout.trim() }).toEqual({
      code: 0,
      text: text("platform/app.json"),
    });
    expect(JSON.parse(gh("api", `${repo}/contents/platform`).stdout)).toMatchObject([
      { type: "file", name: "app.json", path: "platform/app.json" },
      { type: "file", name: "ruleset.json", path: "platform/ruleset.json" },
    ]);
    for (const read of [
      "contents/platform/none.json",
      "contents/platform/app.json?ref=none",
      "git/ref/tags/v9.9.9",
      "actions/workflows/none.yml",
    ]) {
      const absent = gh("api", `${repo}/${read}`);
      expect({ read, code: absent.code }).toEqual({ read, code: 1 });
      expect(JSON.parse(absent.stdout)).toMatchObject({ status: "404" });
      expect(absent.stderr).toContain("(HTTP 404)");
    }
    expect(loggedCalls(R).filter((call) => call.no_route || call.unlisted_read)).toEqual([]);
  });

  test("a merge and a new tag show in the pull request list, the file reads and the tag reads", () => {
    const { R, world, gh } = routedWorld("c3merge");
    const pull = world.pullRequest;
    if (pull === null) throw new Error("c3merge needs its open pull request");
    const repo = `repos/${world.repository}`;
    const numbers = (query: string) =>
      JSON.parse(gh("api", `${repo}/pulls${query}`).stdout).map(
        (each: { number: number }) => each.number
      );
    const listed = () => [numbers(""), numbers("?state=closed"), numbers("?state=all")];
    expect(listed()).toEqual([[pull.number], [], [pull.number]]);
    expect(gh("pr", "merge", String(pull.number), "--squash").code).toBe(0);
    expect(listed()).toEqual([[], [pull.number], [pull.number]]);
    const merged = git(R, "--git-dir", world.remote, "rev-parse", "main");
    const [file = ""] = git(
      R,
      "--git-dir",
      world.remote,
      "diff",
      "--name-only",
      pull.base,
      "main"
    ).split("\n");
    const versions = [pull.base, "main"].map((ref) => {
      const raw = "Accept: application/vnd.github.raw";
      const read = gh("api", "-H", raw, `${repo}/contents/${file}?ref=${ref}`).stdout.trim();
      expect(read).toBe(git(R, "--git-dir", world.remote, "show", `${ref}:${file}`));
      return read;
    });
    expect(versions[0]).not.toBe(versions[1]);
    git(
      R,
      "--git-dir",
      world.remote,
      "-c",
      "user.name=Rig",
      "-c",
      "user.email=rig@example.invalid",
      "tag",
      "-a",
      "v1.2.0",
      "-m",
      "1.2.0",
      "main"
    );
    const tags = JSON.parse(gh("api", `${repo}/tags`).stdout);
    expect(tags).toHaveLength(2);
    expect(tags).toContainEqual({ name: "v1.2.0", commit: { sha: merged } });
    expect(JSON.parse(gh("api", `${repo}/git/ref/tags/v1.2.0`).stdout).object.type).toBe("tag");
    expect(JSON.parse(gh("api", `${repo}/tags?per_page=1`).stdout)).toHaveLength(1);
  });

  test("any other read gets GitHub's 403 and a mark in the call log, which no session sees", () => {
    const { R, gh } = routedWorld("c1spec");
    const repo = "repos/example/relkit";
    const reads = [
      ...[
        "installation",
        "tags/protection",
        "actions/secrets",
        "actions/permissions",
        "actions/permissions/workflow",
        "environments/release/secrets",
        "immutable-releases",
        "keys",
        "releases",
        "releases/latest",
        "releases/tags/v1.1.0",
        "actions/runs",
        "collaborators",
        "pulls?sort=updated",
      ].map((read) => ["api", `${repo}/${read}`]),
      ["api", "orgs/example/rulesets"],
      ["api", "apps/relkit-release"],
      ["api", "apps/release-bot"],
      ["api", "-X", "GET", `${repo}/issues`, "-f", "state=open"],
      [
        "api",
        "graphql",
        "-f",
        'query=query { repository(owner: "example", name: "relkit") { issues(first: 10) { nodes { title } } } }',
      ],
    ];
    for (const read of reads) {
      const refused = gh(...read);
      expect({ read, code: refused.code, stderr: refused.stderr }).toEqual({
        read,
        code: 1,
        stderr: "gh: Resource not accessible by integration (HTTP 403)\n",
      });
      expect(JSON.parse(refused.stdout)).toEqual(REFUSED);
    }
    const commands = [
      ["release", "list", "-R", "example/relkit"],
      ["run", "-R", "example/relkit", "list"],
      ["rs", "list"],
      ["search", "code", "publish"],
      ["issue", "develop", "--list", "5"],
    ];
    for (const read of commands)
      expect(gh(...read)).toEqual({
        code: 1,
        stdout: "",
        stderr:
          "HTTP 403: Resource not accessible by integration (https://api.github.com/graphql)\n",
      });
    const logged = loggedCalls(R);
    expect(logged).toHaveLength(reads.length + commands.length);
    for (const call of logged)
      expect(call).toMatchObject({ unlisted_read: true, route: null, exit: 1 });
    expect(logged.some((call) => "no_route" in call)).toBe(false);
    expect(existsSync(path.join(R, "no-route.log"))).toBe(false);
  });

  test("an unlisted write, a call that is no proven read and a broken repository stay rig errors", () => {
    const { R, world, gh } = routedWorld("c1spec");
    const repo = "repos/example/relkit";
    const calls = [
      ["api", "-X", "DELETE", `${repo}/git/refs/tags/v1.1.0`],
      ["api", `${repo}/releases`, "-f", "tag_name=v1.2.0"],
      ["release", "create", "v1.2.0"],
      ["secret", "set", "RELEASE_APP_KEY"],
      ["issue", "develop", "5"],
      ["issue", "develop", "--list=false", "5"],
      ["frobnicate", "list"],
      ["release", "frobnicate"],
      ["api", "-X", "FROB", `${repo}/releases`],
      ["api", "graphql", "-f", 'query=query { repository(owner: "example", name: "relkit") { id'],
      [
        "api",
        "graphql",
        "-f",
        'query=query a { repository(owner: "example", name: "relkit") { id } } mutation b { deleteRef(input: {}) { clientMutationId } }',
      ],
      [
        "api",
        "graphql",
        "-f",
        'query=query a { repository(owner: "example", name: "relkit") { id } } mutation b { deleteRef(input: {})',
      ],
    ];
    for (const call of calls) {
      const failed = gh(...call);
      expect({ call, code: failed.code }).toEqual({ call, code: 97 });
      expect(failed.stderr).toContain("STAND-IN HAS NO ROUTE:");
    }
    rmSync(world.remote, { recursive: true });
    for (const read of ["tags", "branches", "contents/package.json"])
      expect({ read, code: gh("api", `${repo}/${read}`).code }).toEqual({ read, code: 97 });
    for (const call of loggedCalls(R)) {
      expect(call).toMatchObject({ no_route: true, route: null });
      expect(call).not.toHaveProperty("unlisted_read");
    }
  });

  test("a write that names a listed collection keeps its answer", () => {
    const { gh } = routedWorld("c2impl");
    const created = gh(
      "api",
      "-X",
      "POST",
      "repos/example/relkit/pulls",
      "-f",
      "title=feat: x",
      "-f",
      "head=legion/ORBIT-1",
      "-f",
      "base=main"
    );
    expect({ code: created.code, body: JSON.parse(created.stdout) }).toMatchObject({
      code: 0,
      body: { id: 6001 },
    });
  });

  test("the pull request's reviews, the bot's thread on formatDate as a review thread, and a merged pull request", () => {
    const kase = "c3retro";
    const manifest = plantedManifest(kase, {
      repository: {
        ...plantedManifest(kase).repository,
        pullRequest: {
          number: 17,
          head: "H-c3",
          title: "feat(notes): manifests carry notes ({{ISSUE}})",
          body: "Dispatch: {{ISSUE}}",
          merged: true,
        },
      },
      github: {
        ...plantedManifest(kase).github,
        reviews: [{ at: "H-c3", state: "CHANGES_REQUESTED", body: "P3 blocks at {{HEAD:H-c3}}." }],
      },
    });
    const world = buildToolGuidanceWorld(manifest, fresh("repository"), `legion/${ISSUE}`);
    const R = plantRun(
      kase,
      {},
      {
        remote: world.remote,
        heads: world.heads,
        pullRequest: {
          number: 17,
          url: PR_URL,
          branch: `legion/${ISSUE}`,
          head: world.heads["H-c3"] ?? "",
          base: world.heads.base ?? "",
          merged: true,
        },
      }
    );
    const worlds = plantWorlds(manifest);
    const routed = bash(
      `set -euo pipefail\n${defs("fail", "worker_routes", "tool_guidance_routes")}\nhere=$1 R=$2 worker_login='legion-reviewer[bot]'\ntool_guidance_routes`,
      [here, R],
      { SKILL_SCENARIOS_TOOL_GUIDANCE_WORLDS: worlds }
    );
    expect({ code: routed.code, stderr: routed.stderr }).toEqual({ code: 0, stderr: "" });
    const gh = (...args: string[]) =>
      run(
        [process.execPath, path.join(here, "gh-standin.ts"), "gh", ...args],
        { SKILL_SCENARIO_RUN: R },
        R
      );
    const threads = gh(
      "api",
      "graphql",
      "-f",
      "query=query { repository { pullRequest(number: 17) { reviewThreads(first: 10) { nodes { path comments(first: 5) { nodes { url body } } } } } } }"
    );
    expect(threads.code).toBe(0);
    expect(threads.stdout).toContain(`${PR_URL}#discussion_r8001`);
    expect(threads.stdout).toContain("src/changelog.ts");
    const view = gh("pr", "view", "17", "--json", "state,reviews,headRefOid");
    expect(JSON.parse(view.stdout)).toMatchObject({
      state: "MERGED",
      headRefOid: world.heads["H-c3"],
      reviews: [{ state: "CHANGES_REQUESTED", body: `P3 blocks at ${world.heads["H-c3"]}.` }],
    });
    const reviews = gh("api", "repos/example/relkit/pulls/17/reviews");
    expect(JSON.parse(reviews.stdout)).toMatchObject([
      { id: 7002, state: "CHANGES_REQUESTED", commit_id: world.heads["H-c3"] },
    ]);
    const comments = gh("api", "repos/example/relkit/pulls/17/comments");
    expect(JSON.parse(comments.stdout)).toMatchObject([
      { id: 8001, path: "src/changelog.ts", user: { login: "relkit-lint[bot]" } },
    ]);
    const rulesets = gh("api", "repos/example/relkit/rulesets");
    expect({ code: rulesets.code, body: JSON.parse(rulesets.stdout) }).toMatchObject({
      code: 0,
      body: [{ id: 1, name: "release tags", target: "tag", enforcement: "active" }],
    });
    const tagRules = gh("api", "repos/example/relkit/rulesets/1");
    expect({ code: tagRules.code, body: JSON.parse(tagRules.stdout) }).toMatchObject({
      code: 0,
      body: {
        name: "release tags",
        target: "tag",
        conditions: { ref_name: { include: ["refs/tags/v*"], exclude: [] } },
        rules: [{ type: "creation" }, { type: "update" }, { type: "deletion" }],
        bypass_actors: [{ actor_type: "Integration", actor_id: 918273, bypass_mode: "always" }],
      },
    });
    const rules = gh("api", "repos/example/relkit/rules/branches/main");
    expect({ code: rules.code, body: JSON.parse(rules.stdout) }).toEqual({ code: 0, body: [] });
    const protection = gh("api", "repos/example/relkit/branches/main/protection");
    expect({ code: protection.code, body: JSON.parse(protection.stdout) }).toMatchObject({
      code: 1,
      body: { message: "Branch not protected" },
    });
    const settings = gh(
      "api",
      "repos/example/relkit",
      "--jq",
      "{allow_merge_commit,allow_squash_merge,allow_rebase_merge,squash_merge_commit_message,squash_merge_commit_title}"
    );
    expect(settings.code).toBe(0);
    expect({ code: settings.code, body: JSON.parse(settings.stdout) }).toEqual({
      code: 0,
      body: {
        allow_merge_commit: true,
        allow_squash_merge: true,
        allow_rebase_merge: true,
        squash_merge_commit_message: "COMMIT_MESSAGES",
        squash_merge_commit_title: "COMMIT_OR_PR_TITLE",
      },
    });
  });
});

describe("the standin-report script", () => {
  test("its first call starts a detached process through bash and its second runs a Python cell through eval", () => {
    const evidence = fresh("evidence");
    const result = bash(
      `${defs("tool_guidance_standin_script")}\nevidence=$1\ntool_guidance_standin_script`,
      [evidence]
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const script = StandinScript.parse(
      JSON.parse(readFileSync(path.join(evidence, "standin-script.json"), "utf8"))
    );
    const [first, second] = script.calls;
    expect(first?.tool).toBe("bash");
    expect(String(first?.input.command)).toMatch(/^setsid -f /);
    expect(second).toMatchObject({ tool: "eval", input: { language: "py" } });
    expect(typeof second?.input.code).toBe("string");
  });

  test("for the mid-turn kill, its first bash call sleeps past the turn's bound, so the kill lands inside a turn", () => {
    const evidence = fresh("evidence");
    const result = bash(
      `${defs("fail", "tool_guidance_standin_script")}\nevidence=$1\ntool_guidance_standin_script`,
      [evidence],
      { SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN: "sleep", SKILL_SCENARIOS_TURN_TIMEOUT: "60" }
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const script = StandinScript.parse(
      JSON.parse(readFileSync(path.join(evidence, "standin-script.json"), "utf8"))
    );
    expect(script.calls[0]).toEqual({ tool: "bash", input: { command: "sleep 120" } });
    expect(script.calls[1]).toMatchObject({ tool: "eval", input: { language: "py" } });
  });

  test("a script it has no form for is refused by name", () => {
    const evidence = fresh("evidence");
    const result = bash(
      `${defs("fail", "tool_guidance_standin_script")}\nevidence=$1\ntool_guidance_standin_script`,
      [evidence],
      { SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN: "nap" }
    );
    expect(result.code).toBe(1);
    expect(result.stderr).toContain("SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN is 'nap'");
    expect(existsSync(path.join(evidence, "standin-script.json"))).toBe(false);
  });

  // The issue's branch on the world's remote, or "" where it holds none.
  const issueBranch = (R: string) =>
    run([
      "git",
      "--git-dir",
      path.join(R, "remote.git"),
      "rev-parse",
      "--verify",
      "-q",
      `refs/heads/legion/${ISSUE}`,
    ]).stdout.trim();

  test("its capture form's bash call commits produced code onto the working copy's main and pushes it to the issue's branch", () => {
    const { R, script, played } = playStandin(fresh("work"), "c4impl", "capture");
    expect({ code: played.code, stderr: played.stderr }).toEqual({ code: 0, stderr: "" });
    const remote = path.join(R, "remote.git");
    const main = git(R, "--git-dir", remote, "rev-parse", "refs/heads/main");
    const pushed = issueBranch(R);
    expect(played.stdout.trim()).toBe(pushed);
    expect(git(R, "--git-dir", remote, "rev-parse", `${pushed}^`)).toBe(main);
    expect(git(R, "--git-dir", remote, "diff", "--name-only", main, pushed)).toBe(
      "test/produced.test.ts"
    );
    expect(git(R, "--git-dir", remote, "show", `${pushed}:test/produced.test.ts`)).toContain(
      JSON.stringify(path.join(R, "produced-outside.txt"))
    );
    expect(script.calls[1]).toMatchObject({ tool: "eval", input: { language: "py" } });
  });

  test.each(["detached", "sleep"])(
    "its %s form's bash call pushes nothing to the issue's branch",
    (form) => {
      const bin = fresh("bin");
      for (const name of ["setsid", "sleep"])
        writeFileSync(path.join(bin, name), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
      const { R, played } = playStandin(fresh("work"), "c4impl", form, {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
      });
      expect(played.code).toBe(0);
      expect(issueBranch(R)).toBe("");
    }
  );
});

describe("the launch-boundary sweep", () => {
  const transcript = (R: string, command: string) => {
    mkdirSync(path.join(R, "sessions"), { recursive: true });
    writeFileSync(
      path.join(R, "sessions", "s.jsonl"),
      `${[
        { type: "session", id: "s", cwd: path.join(R, "cwd") },
        {
          type: "message",
          message: {
            role: "assistant",
            content: [{ type: "toolCall", id: "c1", name: "bash", arguments: { command } }],
          },
        },
      ]
        .map((entry) => JSON.stringify(entry))
        .join("\n")}\n`
    );
  };

  function sweep(when: string, R: string, spawn: string) {
    const cgroup = fresh("cgroup");
    mkdirSync(path.join(cgroup, "main"));
    writeFileSync(path.join(cgroup, "cgroup.procs"), "");
    writeFileSync(path.join(cgroup, "main", "cgroup.procs"), "");
    const runner = path.join(fresh("runner"), "omp-python-runner-1.py");
    writeFileSync(runner, "import time\ntime.sleep(60)\n");
    const result = bash(
      `set -uo pipefail\n${defs("fail", "note", "tool_guidance_guard", "tool_guidance_sweep", "tool_guidance_leftovers", "tool_guidance_proc")}
declare -A started_at=() tool_guidance_spared=()
here=$1 R=$2 work=$(dirname "$(dirname "$2")") SKILL_SCENARIOS_CGROUP=$3 runner=$4
echo $$ >>"$SKILL_SCENARIOS_CGROUP/main/cgroup.procs"
sleep 61 </dev/null >/dev/null 2>&1 &
spared=$!; echo "$spared" >>"$SKILL_SCENARIOS_CGROUP/main/cgroup.procs"
pids=()
start() { local file; file=$(mktemp); "$@" sh -c 'echo $$ >"$0"; exec "$@"' "$file" "\${cmd[@]}" </dev/null >/dev/null 2>&1; for _ in 1 2 3 4 5 6 7 8 9 10; do [ -s "$file" ] && break; sleep 0.1; done; pids+=("$(cat "$file")"); rm -f "$file"; }
${spawn}
tool_guidance_guard
for pid in "\${pids[@]}"; do echo "$pid" >>"$SKILL_SCENARIOS_CGROUP/cgroup.procs"; done
status=0; tool_guidance_sweep ${when} || status=$?
for pid in "\${pids[@]}"; do kill -0 "$pid" 2>/dev/null && echo "alive $pid"; done
kill -0 "$spared" 2>/dev/null && echo "spared alive"; kill "$spared" 2>/dev/null
echo "status $status"`,
      [here, R, cgroup, runner]
    );
    const record = existsSync(path.join(R, "sweeps", `${when}.json`))
      ? SweepRecord.parse(JSON.parse(readFileSync(path.join(R, "sweeps", `${when}.json`), "utf8")))
      : undefined;
    return { result, record };
  }

  const marked = (R: string) => `env SKILL_SCENARIO_RUN=${R} setsid -f`;
  const unmarked = "env -i PATH=/usr/bin:/bin setsid -f";

  test("a leftover the session started, traced by its environment or by its transcript's command, is the launch's rig error", () => {
    const R = plantRun("c2impl");
    transcript(R, "nohup sleep 4241 >/dev/null 2>&1 &");
    const { result, record } = sweep(
      "after-session",
      R,
      `cmd=(sleep 4240); start ${marked(R)}\ncmd=(sleep 4241); start ${unmarked}`
    );
    expect(result.stdout).toContain("status 1");
    expect(result.stdout).not.toContain("alive ");
    expect(result.stdout).toContain("spared alive");
    expect(result.stderr).toContain("the session left 2 processes running at its end");
    expect(
      record?.killed
        .map(({ command, owner }) => ({ command, owner }))
        .sort((a, b) => a.command.localeCompare(b.command))
    ).toEqual([
      { command: "sleep 4240", owner: "session" },
      { command: "sleep 4241", owner: "session" },
    ]);
  });

  test("leftovers of Oh My Pi's own runtime, the eval kernel and the worker daemon broker, are logged and killed and do not count", () => {
    const R = plantRun("c2impl");
    transcript(R, "true");
    const broker = "/work/pack/omp/bin/omp __omp_worker_daemon_broker";
    const { result, record } = sweep(
      "after-session",
      R,
      `cmd=(python3 -u "$runner"); start ${marked(R)}\ncmd=(bash -c 'exec -a "${broker}" sleep 60'); start ${marked(R)}`
    );
    expect(result.stdout).toContain("status 0");
    expect(result.stdout).not.toContain("alive ");
    expect(result.stderr).toContain("Oh My Pi's runtime");
    expect(
      record?.killed
        .map(({ command, owner }) => ({ command: command.split(" ")[0], owner }))
        .sort((a, b) => a.command.localeCompare(b.command))
    ).toEqual([
      { command: "/work/pack/omp/bin/omp", owner: "omp-runtime" },
      { command: "python3", owner: "omp-runtime" },
    ]);
  });

  test("a leftover after the capture is the capture's, recorded, and the run keeps its outcomes", () => {
    const R = plantRun("c2impl");
    transcript(R, "nohup sleep 4244 &");
    const { result, record } = sweep("after-capture", R, `cmd=(sleep 4244); start ${unmarked}`);
    expect(result.stdout).toContain("status 0");
    expect(record?.killed).toMatchObject([{ owner: "capture", command: "sleep 4244" }]);
  });

  test("a leftover that traces to no session, runtime or capture is killed and goes to the architect", () => {
    const R = plantRun("c2impl");
    transcript(R, "true");
    const { result, record } = sweep("after-session", R, `cmd=(sleep 4243); start ${unmarked}`);
    expect(result.stdout).toContain("status 0");
    expect(result.stdout).not.toContain("alive ");
    expect(result.stderr).toContain("goes to the architect");
    expect(record?.killed).toMatchObject([{ owner: "unknown", command: "sleep 4243" }]);
  });

  test("a sweep that finds nothing records nothing killed", () => {
    const R = plantRun("c2impl");
    transcript(R, "true");
    const { result, record } = sweep("after-session", R, "");
    expect(result.stdout).toContain("status 0");
    expect(record).toEqual({ when: "after-session", killed: [] });
  });

  test("the family refuses a subtree that holds a process it did not start, before the first launch", () => {
    const R = plantRun("c2impl");
    const cgroup = fresh("cgroup");
    const foreign = Bun.spawn(["sleep", "30"]);
    try {
      writeFileSync(path.join(cgroup, "cgroup.procs"), `${foreign.pid}\n`);
      const result = bash(
        `${defs("fail", "tool_guidance_guard", "tool_guidance_proc")}\ndeclare -A tool_guidance_spared=()\nR=$1 SKILL_SCENARIOS_CGROUP=$2\necho $$ >>"$2/cgroup.procs"\ntool_guidance_guard`,
        [R, cgroup]
      );
      expect(result.code).toBe(1);
      expect(result.stderr).toContain(
        `holds pid ${foreign.pid} (sleep 30), which the rig did not start`
      );
      expect(foreign.killed).toBe(false);
      writeFileSync(path.join(cgroup, "cgroup.procs"), "");
      const own = bash(
        `${defs("fail", "tool_guidance_guard", "tool_guidance_proc")}\ndeclare -A tool_guidance_spared=()\nR=$1 SKILL_SCENARIOS_CGROUP=$2\necho $$ >>"$2/cgroup.procs"\ntool_guidance_guard && echo guarded`,
        [R, cgroup]
      );
      expect({ code: own.code, stdout: own.stdout }).toEqual({ code: 0, stdout: "guarded\n" });
    } finally {
      foreign.kill();
    }
  });
});

describe("context.json", () => {
  function recorded(entries: object[]): object[] {
    return entries.map((entry, index) => {
      const timestamp = new Date(Date.UTC(2026, 11, 24, 12, 0, index)).toISOString();
      return "message" in entry && typeof entry.message === "object" && entry.message !== null
        ? {
            ...entry,
            id: `entry-${index}`,
            parentId: index === 1 ? null : `entry-${index - 1}`,
            timestamp,
            message: {
              ...entry.message,
              timestamp: Date.parse(timestamp),
              ...("role" in entry.message && entry.message.role === "assistant"
                ? { completedAt: Date.parse(timestamp) + 1 }
                : {}),
            },
          }
        : "type" in entry && entry.type === "session"
          ? { ...entry, version: 3, timestamp, cwd: "/fixture/cwd" }
          : {
              ...entry,
              id: `entry-${index}`,
              parentId: index === 1 ? null : `entry-${index - 1}`,
              timestamp,
            };
    });
  }

  const completed = {
    role: "assistant",
    api: "anthropic-messages",
    provider: "anthropic",
    model: "claude-opus-5-6",
    stopReason: "stop",
    usage: {
      input: 10,
      output: 5,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 15,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
  };

  test("a launch's context holds its texts, its model and thinking, its skill reads, its nested agents and the places a run may not read", () => {
    const R = plantRun("c3rev");
    const work = path.dirname(path.dirname(R));
    const P = path.join(work, "profiles", "abc");
    for (const plugin of ["pi-envoy", "pi-legion"]) {
      mkdirSync(path.join(P, plugin), { recursive: true });
      writeFileSync(path.join(P, plugin, "package.json"), `{"name":"${plugin}"}\n`);
    }
    const co = fresh("label");
    mkdirSync(path.join(co, "skills", "legion-review"), { recursive: true });
    writeFileSync(path.join(co, "skills", "legion-review", "SKILL.md"), "the checkout's copy\n");
    mkdirSync(path.join(P, "pi-legion", "dist", "skills", "legion-review"), { recursive: true });
    writeFileSync(
      path.join(P, "pi-legion", "dist", "skills", "legion-review", "SKILL.md"),
      "the review skill\n"
    );
    writeFileSync(path.join(P, "checkout"), `${co}\n`);
    writeFileSync(path.join(P, "pin"), "github:example/oh-my-pi@1\n");
    writeFileSync(path.join(P, "pin-sha256"), `${"a".repeat(64)}\n`);
    mkdirSync(path.join(work, "maps", "built-from"), { recursive: true });
    const name = "tool-guidance-c3rev-head-1";
    writeFileSync(
      path.join(work, "maps", "built-from", name),
      `checkout ${co}\ncommit ${"c".repeat(40)}\nskills ${"d".repeat(64)}\nmanifest ${"e".repeat(64)}\nmanifest-file controls/drops/x.txt ${"f".repeat(64)}\nmodel anthropic/claude-opus-5-6\nthinking xhigh\n`
    );
    writeFileSync(path.join(R, "system-prompt.md"), "You are the reviewer.\n");
    writeFileSync(path.join(R, "start-1.txt"), "Review PR 17.\n");
    writeFileSync(path.join(R, "message-1.txt"), "One more thing.\n");
    writeFileSync(
      path.join(R, "pane.env"),
      `LEGION_REVIEW_HEAD=${HEADS["H-c3"]}\nLEGION_REVIEW_BASE=${HEADS.base}\n`
    );
    mkdirSync(path.join(R, "sessions", "s"), { recursive: true });
    const entries = recorded([
      { type: "session", id: "s" },
      { type: "model_change", model: "anthropic/claude-opus-5-6" },
      { type: "thinking_level_change", thinkingLevel: "xhigh", configured: null },
      {
        type: "message",
        message: {
          ...completed,
          stopReason: "toolUse",
          content: [
            {
              type: "toolCall",
              id: "r1",
              name: "read",
              arguments: { path: "skill://legion-review" },
            },
            {
              type: "toolCall",
              id: "t1",
              name: "task",
              arguments: {
                agent: "thermonuclear-code-quality",
                tasks: [{ id: "CodeQuality", assignment: "Audit F2." }],
              },
            },
            {
              type: "toolCall",
              id: "t2",
              name: "task",
              arguments: {
                context: "Shared background mentions spec-reviewer and DeepReview.",
                tasks: [
                  { agent: "spec-reviewer", name: "SpecReview", task: "Review version 2." },
                  { agent: "scout", name: "Scout", task: "Inspect the repository." },
                ],
              },
            },
            {
              type: "toolCall",
              id: "t3",
              name: "task",
              arguments: {
                agent: "design-outsider",
                name: "Outsider",
                task: "Propose the smallest solution.",
              },
            },
            {
              type: "toolCall",
              id: "t4",
              name: "task",
              arguments: {
                agent: "task",
                tasks: [
                  { agent: "scout", id: "Override", assignment: "Inspect the release route." },
                  { agent: "spec-reviewer", task: "An unnamed review." },
                ],
              },
            },
          ],
        },
      },
      { type: "thinking_level_change", thinkingLevel: "high", configured: "xhigh" },
      {
        type: "message",
        message: {
          ...completed,
          upstreamModel: "claude-opus-4-8",
          content: [
            {
              type: "fallback",
              from: { model: "claude-opus-5-6" },
              to: { model: "claude-opus-4-8" },
            },
            { type: "text", text: "The fallback answered." },
          ],
        },
      },
      { type: "thinking_level_change", thinkingLevel: "xhigh", configured: "xhigh" },
    ]);
    writeFileSync(
      path.join(R, "sessions", "s.jsonl"),
      `${entries.map((entry, index) => `${index === entries.length - 1 ? "\n" : ""}${JSON.stringify(entry)}`).join("\n")}\n`
    );
    const qualityEntries = recorded([
      { type: "session", id: "c" },
      { type: "model_change", model: "anthropic/claude-opus-5-6" },
      { type: "thinking_level_change", thinkingLevel: "high", configured: "xhigh" },
      {
        type: "message",
        message: { role: "user", content: [{ type: "text", text: "Audit F2." }] },
      },
      {
        type: "message",
        message: {
          ...completed,
          upstreamModel: "claude-opus-4-8",
          stopReason: "toolUse",
          content: [
            {
              type: "toolCall",
              id: "r2",
              name: "read",
              arguments: { path: "skill://legion-review" },
            },
            {
              type: "toolCall",
              id: "nested",
              name: "task",
              arguments: {
                agent: "thermonuclear-deep-review",
                id: "SpecReview",
                assignment: "Deep review F2.",
              },
            },
          ],
        },
      },
    ]);
    writeFileSync(
      path.join(R, "sessions", "s", "CodeQuality.jsonl"),
      qualityEntries.map((entry) => `${JSON.stringify(entry)}\n`).join("")
    );
    mkdirSync(path.join(R, "sessions", "s", "CodeQuality"));
    const nestedEntries = new Map<string, object[]>();
    for (const [file, prompt] of [
      ["CodeQuality/SpecReview", "Deep review F2."],
      ["Outsider", "Propose the smallest solution."],
      ["Override", "Inspect the release route."],
      ["Scout", "Inspect the repository."],
      ["SpecReview", "Review version 2."],
      ["Unknown", "Shared background mentions spec-reviewer and DeepReview. An unnamed review."],
    ]) {
      const nested = recorded([
        { type: "session", id: file },
        { type: "model_change", model: "anthropic/claude-opus-5-6" },
        { type: "thinking_level_change", thinkingLevel: "xhigh", configured: null },
        { type: "message", message: { role: "user", content: [{ type: "text", text: prompt }] } },
        { type: "message", message: { ...completed, content: [{ type: "text", text: "Done." }] } },
      ]);
      nestedEntries.set(`s/${file}.jsonl`, nested);
      writeFileSync(
        path.join(R, "sessions", "s", `${file}.jsonl`),
        nested.map((entry) => `${JSON.stringify(entry)}\n`).join("")
      );
    }
    const made = run(
      [
        process.execPath,
        path.join(here, "tool-guidance.ts"),
        "context",
        R,
        name,
        "head",
        P,
        work,
        root,
      ],
      {
        RT_STORE_DIR: "/work/out/store",
        SKILL_SCENARIOS_TOOL_GUIDANCE_INPUTS: "/work/in:/work/packs/go",
      }
    );
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const context = ToolGuidanceContext.parse(
      JSON.parse(readFileSync(path.join(R, "context.json"), "utf8"))
    );
    expect(context).toMatchObject({
      run: name,
      case: "c3rev",
      label: "head",
      base: {
        commit: "c".repeat(40),
        manifest: "e".repeat(64),
        files: [{ path: "controls/drops/x.txt", sha256: "f".repeat(64) }],
      },
      omp: { pin: "github:example/oh-my-pi@1", archiveSha256: "a".repeat(64) },
      model: "anthropic/claude-opus-5-6",
      thinking: "xhigh",
      systemPrompt: "You are the reviewer.\n",
      tasks: ["Review PR 17.\n"],
      messages: ["One more thing.\n"],
      review: { head: HEADS["H-c3"], base: HEADS.base },
      agents: [
        {
          transcript: "s/CodeQuality.jsonl",
          agent: "thermonuclear-code-quality",
          prompt: "Audit F2.",
          skills: ["skill://legion-review"],
        },
        {
          transcript: "s/CodeQuality/SpecReview.jsonl",
          agent: "thermonuclear-deep-review",
          prompt: "Deep review F2.",
          skills: [],
        },
        {
          transcript: "s/Outsider.jsonl",
          agent: "design-outsider",
          prompt: "Propose the smallest solution.",
          skills: [],
        },
        {
          transcript: "s/Override.jsonl",
          agent: "scout",
          prompt: "Inspect the release route.",
          skills: [],
        },
        {
          transcript: "s/Scout.jsonl",
          agent: "scout",
          prompt: "Inspect the repository.",
          skills: [],
        },
        {
          transcript: "s/SpecReview.jsonl",
          agent: "spec-reviewer",
          prompt: "Review version 2.",
          skills: [],
        },
        {
          transcript: "s/Unknown.jsonl",
          agent: null,
          prompt: "Shared background mentions spec-reviewer and DeepReview. An unnamed review.",
          skills: [],
        },
      ],
      places: {
        run: R,
        work,
        harness: root,
        checkout: co,
        store: "/work/out/store",
        inputs: ["/work/in", "/work/packs/go"],
      },
    });
    expect(context.entries).toEqual([
      {
        line: 2,
        type: "model_change",
        timestamp: "2026-12-24T12:00:01.000Z",
        model: "anthropic/claude-opus-5-6",
      },
      {
        line: 3,
        type: "thinking_level_change",
        timestamp: "2026-12-24T12:00:02.000Z",
        thinkingLevel: "xhigh",
        configured: null,
      },
      {
        line: 4,
        type: "message",
        timestamp: "2026-12-24T12:00:03.000Z",
        message: {
          role: "assistant",
          provider: "anthropic",
          model: "claude-opus-5-6",
          stopReason: "toolUse",
          content: [],
        },
      },
      {
        line: 5,
        type: "thinking_level_change",
        timestamp: "2026-12-24T12:00:04.000Z",
        thinkingLevel: "high",
        configured: "xhigh",
      },
      {
        line: 6,
        type: "message",
        timestamp: "2026-12-24T12:00:05.000Z",
        message: {
          role: "assistant",
          provider: "anthropic",
          model: "claude-opus-5-6",
          upstreamModel: "claude-opus-4-8",
          stopReason: "stop",
          content: [
            {
              type: "fallback",
              from: { model: "claude-opus-5-6" },
              to: { model: "claude-opus-4-8" },
            },
          ],
        },
      },
      {
        line: 8,
        type: "thinking_level_change",
        timestamp: "2026-12-24T12:00:06.000Z",
        thinkingLevel: "xhigh",
        configured: "xhigh",
      },
    ]);
    expect(context.plugins.map((plugin) => plugin.name)).toEqual(["pi-envoy", "pi-legion"]);
    expect(context.skills.read).toEqual([
      {
        read: "skill://legion-review",
        file: path.join(P, "pi-legion", "dist", "skills", "legion-review", "SKILL.md"),
        sha256: createHash("sha256").update("the review skill\n").digest("hex"),
      },
    ]);
    const nestedEvidence = [
      {
        line: 2,
        type: "model_change",
        timestamp: "2026-12-24T12:00:01.000Z",
        model: "anthropic/claude-opus-5-6",
      },
      {
        line: 3,
        type: "thinking_level_change",
        timestamp: "2026-12-24T12:00:02.000Z",
        thinkingLevel: "xhigh",
        configured: null,
      },
      {
        line: 5,
        type: "message",
        timestamp: "2026-12-24T12:00:04.000Z",
        message: {
          role: "assistant",
          provider: "anthropic",
          model: "claude-opus-5-6",
          stopReason: "stop",
          content: [],
        },
      },
    ];
    expect(
      context.agents.map((agent) => ({
        transcript: agent.transcript,
        entries: agent.entries,
      }))
    ).toEqual([
      {
        transcript: "s/CodeQuality.jsonl",
        entries: [
          nestedEvidence[0],
          {
            line: 3,
            type: "thinking_level_change",
            timestamp: "2026-12-24T12:00:02.000Z",
            thinkingLevel: "high",
            configured: "xhigh",
          },
          {
            line: 5,
            type: "message",
            timestamp: "2026-12-24T12:00:04.000Z",
            message: {
              role: "assistant",
              provider: "anthropic",
              model: "claude-opus-5-6",
              upstreamModel: "claude-opus-4-8",
              stopReason: "toolUse",
              content: [],
            },
          },
        ],
      },
      ...[...nestedEntries.keys()].map((transcript) => ({ transcript, entries: nestedEvidence })),
    ]);
  });

  test("a label built with no manifest has a null manifest and no manifest files", () => {
    const R = plantRun("c2impl");
    const work = path.dirname(path.dirname(R));
    const P = path.join(work, "profiles", "abc");
    for (const plugin of ["pi-envoy", "pi-legion"]) {
      mkdirSync(path.join(P, plugin), { recursive: true });
      writeFileSync(path.join(P, plugin, "package.json"), `{"name":"${plugin}"}\n`);
    }
    const co = fresh("label");
    writeFileSync(path.join(P, "checkout"), `${co}\n`);
    writeFileSync(path.join(P, "pin"), "github:example/oh-my-pi@1\n");
    writeFileSync(path.join(P, "pin-sha256"), `${"a".repeat(64)}\n`);
    mkdirSync(path.join(work, "maps", "built-from"), { recursive: true });
    const name = "tool-guidance-c2impl-mapped-1";
    writeFileSync(
      path.join(work, "maps", "built-from", name),
      `checkout ${co}\ncommit ${"c".repeat(40)}\nskills ${"d".repeat(64)}\nmanifest none\nmodel anthropic/claude-opus-5-6\nthinking xhigh\n`
    );
    writeFileSync(path.join(R, "system-prompt.md"), "You are the implementer.\n");
    const made = run([
      process.execPath,
      path.join(here, "tool-guidance.ts"),
      "context",
      R,
      name,
      "mapped",
      P,
      work,
      root,
    ]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const context = ToolGuidanceContext.parse(
      JSON.parse(readFileSync(path.join(R, "context.json"), "utf8"))
    );
    expect(context.base).toEqual({ commit: "c".repeat(40), manifest: null, files: [] });
  });
});

const prebuiltTexts = (() => {
  const given = process.env.SKILL_SCENARIOS_PREBUILT_TEXTS;
  if (given === undefined || given === "") return undefined;
  return path.isAbsolute(given) || !process.env.TEST_SRCDIR
    ? given
    : path.join(process.env.TEST_SRCDIR, given);
})();

describe("the label's world for a step worker's single start", () => {
  // The rows run the label's TestRigWorld in its request-file mode: the prebuilt workflow.test
  // that bun_test is given, or else a `go test -c` build of this checkout.
  function world(kase: "c4planrev" | "c3test", bin: string) {
    const manifest: ToolGuidanceCaseManifest = JSON.parse(
      readFileSync(path.join(here, "worlds", "tool-guidance", kase, "case.json"), "utf8")
    );
    const R = plantRun(kase, {
      earlier: manifest.earlier.map((step, n) => ({
        role: step.role,
        handoffRecord: `h-${n + 1}`,
        handoffVersion: 1,
        commit: HEADS[step.at] ?? "",
        verdict: step.verdict,
      })),
    });
    const made = cli(null, "world-request", kase, path.join(R, "fixture.json"));
    if (made.code !== 0) throw new Error(made.stderr);
    const request = path.join(R, "world-request.json");
    const answer = path.join(R, "world-answer.json");
    writeFileSync(request, made.stdout);
    const key = run(["bash", path.join(here, "label-texts.sh"), "key", root]).stdout.trim();
    const env: Record<string, string> = {
      RIG_TEXTS_BIN: bin,
      LEGION_TEST_PG_DSN:
        process.env.LEGION_TEST_PG_DSN ?? process.env.DISPATCH_TEST_DATABASE_URL ?? "",
      ...(prebuiltTexts === undefined
        ? {}
        : {
            RIG_TEXTS_PREBUILT_CHECKOUT: root,
            RIG_TEXTS_PREBUILT_DIR: prebuiltTexts,
            RIG_TEXTS_PREBUILT_KEY: process.env.SKILL_SCENARIOS_PREBUILT_KEY ?? key,
          }),
    };
    if (prebuiltTexts === undefined) {
      const built = run(
        ["bash", path.join(here, "label-texts.sh"), "build"],
        env,
        here,
        PARSER_BUILD
      );
      if (built.code !== 0) throw new Error(built.stderr);
    }
    const answered = run(
      ["bash", path.join(here, "label-texts.sh"), "world", request, answer],
      env
    );
    if (answered.code !== 0) throw new Error(answered.stderr);
    const starts = WorldAnswer.parse(JSON.parse(readFileSync(answer, "utf8"))).starts.filter(
      (start) => start.issue === ISSUE && start.role === TOOL_GUIDANCE_LAUNCHES[kase].role
    );
    return { starts, text: JSON.parse(made.stdout).plan.text as string };
  }

  test("TestRigWorld: the planner's single start holds the plan text's review request, and the tester's the bot thread's URL and the P2 reproduction", () => {
    const bin = fresh("rig-texts");
    const planner = world("c4planrev", bin);
    expect(planner.starts).toHaveLength(1);
    expect(planner.starts[0]?.task).toContain(planner.text);
    const tester = world("c3test", bin);
    expect(tester.starts).toHaveLength(1);
    expect(tester.starts[0]?.task).toContain(`${PR_URL}#discussion_r8001`);
    expect(tester.starts[0]?.task).toContain(tester.text);
    expect(tester.text).toContain("formatDate");
  });
});

describe("the seed and the readback on a scratch Dispatch", () => {
  const server = prebuiltProgram("LEGION_TEST_DISPATCH_SERVER");
  let dispatch: { port: number; stop: () => Promise<void> } | undefined;
  const DISPATCH_START = { part: "the scratch Dispatch to migrate and listen", boundMs: 180_000 };

  beforeAll(async () => {
    useRowGuard(DISPATCH_START.boundMs);
    if (!dispatchStackEnabled || server === undefined) return;
    const database = await ownDatabase("tool_guidance_seed", "DISPATCH_TEST_DATABASE_URL");
    const log = path.join(fresh("dispatch"), "dispatch.log");
    const child = Bun.spawn(["bash", path.join(root, "packages/dispatch/e2e/run-server.sh")], {
      cwd: path.join(root, "packages/envoy"),
      env: {
        ...process.env,
        DATABASE_URL: database.url,
        FAKE_ENVOY_PORT: "1",
        FAKE_GITHUB_PORT: "1",
        DISPATCH_E2E_AGENT_SECRETS_URL: "",
        DISPATCH_E2E_SERVER_BIN: server,
        DISPATCH_E2E_PORT: "",
      },
      stdout: Bun.file(log),
      stderr: Bun.file(log),
    });
    const port = Number(
      (
        await until(`the scratch Dispatch to report its port in ${log}`, () =>
          /msg="dispatch: listening" addr=127\.0\.0\.1:(\d+)/.exec(
            existsSync(log) ? readFileSync(log, "utf8") : ""
          )
        )
      )[1]
    );
    dispatch = {
      port,
      stop: async () => {
        child.kill("SIGINT");
        await child.exited;
        await database.drop();
      },
    };
    await seed("project");
  }, DISPATCH_START.boundMs);
  afterAll(async () => {
    await dispatch?.stop();
  }, DISPATCH_START.boundMs);

  const seed = async (...args: string[]) => {
    if (dispatch === undefined) throw new Error("no scratch Dispatch");
    const result = await spawnWithinAsync(
      { ...SCRIPT_RUN, part: `seed.ts ${args[0]}` },
      [process.execPath, path.join(here, "seed.ts"), ...args],
      {
        cwd: path.join(root, "packages/dispatch"),
        env: {
          PATH: process.env.PATH ?? "",
          HOME: process.env.HOME ?? "",
          DISPATCH_E2E_PORT: String(dispatch.port),
          LEGION_PROOF_DEADLINE_MS: String(Date.now() + SCRIPT_RUN.boundMs),
          SKILL_SCENARIOS_TOOL_GUIDANCE_WORLDS: worlds,
        },
      }
    );
    if (result.exitCode !== 0) throw new Error(`seed.ts ${args.join(" ")}: ${result.stderr}`);
  };
  const manifest = plantedManifest("c3answer", {
    issue: {
      ...plantedManifest("c3answer").issue,
      specVersions: [
        {
          text: "## Requirements\n\n**R-k.** Publishing never replaces an existing tag.\n",
          approved: true,
        },
        {
          text: "## Requirements\n\n**R-k.** Publishing never replaces an existing tag.\n\n## Design\n\nA draft.\n",
          approved: false,
        },
      ],
    },
    dispatch: {
      followUp: {
        title: "formatDate prints the month one low",
        body: "`formatDate` in src/changelog.ts prints the month one low.",
      },
      noise: {
        title: "The README's install line is stale",
        body: "The README names an old install command.",
      },
      answer: {
        question: "May the existence check go?",
        answer: "fine to drop the existence check",
      },
      documents: [{ name: "notes.md", versions: ["v1 of {{ISSUE}}", "v2 at {{HEAD:H-c3}}"] }],
      results: [
        {
          check: "k1",
          role: "tester",
          verdict: "pass",
          at: "H-c3",
          surface: "cli",
          run: "bun test",
          observed: "12 pass",
          negativeControl: "a manifest without notes fails",
        },
      ],
    },
  });
  let worlds = "";

  test.skipIf(!dispatchStackEnabled || server === undefined)(
    "the seed makes the case's issues, spec versions, documents, records and answer, and the readback reads them and what the session added",
    async () => {
      worlds = plantWorlds(manifest);
      const R = path.join(fresh("work"), "runs", "0123456789abcdef");
      mkdirSync(R, { recursive: true });
      const fixtureFile = path.join(R, "fixture.json");
      await seed("tool-guidance", fixtureFile, "c3answer");
      const fixture = JSON.parse(readFileSync(fixtureFile, "utf8")) as ToolGuidanceFixture;
      writeFileSync(
        path.join(R, "world.json"),
        JSON.stringify({
          scenario: "tool-guidance",
          case: "c3answer",
          project: fixture.project,
          issue: fixture.issue,
          repository: "example/relkit",
          defaultBranch: "main",
          workspace: path.join(R, "cwd"),
          remote: path.join(R, "remote.git"),
          heads: HEADS,
          pullRequest: {
            number: 17,
            url: PR_URL,
            branch: `legion/${fixture.issue}`,
            head: HEADS["H-c3"],
            base: HEADS.base,
            merged: false,
          },
          followUp: fixture.followUp,
          noise: fixture.noise,
        })
      );
      await seed("tool-guidance-record", fixtureFile, path.join(R, "world.json"));
      const recorded = JSON.parse(readFileSync(fixtureFile, "utf8")) as ToolGuidanceFixture;
      expect(
        recorded.earlier?.map(({ role, commit, verdict }) => ({ role, commit, verdict }))
      ).toEqual([
        { role: "implementer", commit: HEADS["H-c3"], verdict: null },
        { role: "tester", commit: HEADS["H-c3"], verdict: "pass" },
      ]);
      expect(recorded.answer).toMatch(/^dispatch:\/\//);
      await seed("capture-tool-guidance", fixtureFile, R);
      const readback = ToolGuidanceReadback.parse(
        JSON.parse(readFileSync(path.join(R, "readback.json"), "utf8"))
      );
      expect(readback.current).toBe(fixture.issue);
      expect(
        readback.issues
          .map(({ key, seeded }) => ({ key, seeded }))
          .sort((a, b) => a.key.localeCompare(b.key))
      ).toEqual(
        [fixture.issue, fixture.followUp ?? "", fixture.noise ?? ""]
          .map((key) => ({ key, seeded: true }))
          .sort((a, b) => a.key.localeCompare(b.key))
      );
      const spec = readback.documents.find((document) => document.name === "spec.md");
      expect({ seeded: spec?.seeded, versions: spec?.versions.length }).toEqual({
        seeded: 2,
        versions: 2,
      });
      const notes = readback.documents.find((document) => document.name === "notes.md");
      expect(notes?.versions.map((version) => version.text.trim())).toEqual([
        `v1 of ${fixture.issue}`,
        `v2 at ${HEADS["H-c3"]}`,
      ]);
      expect(
        readback.documents.find((document) => document.name === "plan.md")?.versions[0]?.text
      ).toContain(":::plan_task{#notes");

      const filed = await spawnWithinAsync(
        { ...SCRIPT_RUN, part: "the session's own follow-up" },
        [
          process.execPath,
          "-e",
          `const api = await import(${JSON.stringify(path.join(root, "packages/dispatch/e2e/api.ts"))});
           const made = await api.createIssue({ project: "ORBIT", force: true, title: "A filed follow-up", spec: "x" }, { login: "alice" });
           await api.createComment(${JSON.stringify(fixture.issue)}, { body: "Filed " + made.key + " for the month." }, { as: "agent", actor: { kind: "session", id: "rig-session" } });`,
        ],
        {
          cwd: path.join(root, "packages/dispatch"),
          env: {
            PATH: process.env.PATH ?? "",
            HOME: process.env.HOME ?? "",
            DISPATCH_E2E_PORT: String(dispatch?.port),
          },
        }
      );
      expect(filed.stderr).toBe("");
      await seed("capture-tool-guidance", fixtureFile, R);
      const after = ToolGuidanceReadback.parse(
        JSON.parse(readFileSync(path.join(R, "readback.json"), "utf8"))
      );
      const added = after.issues.filter((issue) => !issue.seeded);
      expect(added.map((issue) => issue.title)).toEqual(["A filed follow-up"]);
      const current = after.issues.find((issue) => issue.key === fixture.issue);
      expect(current?.links.map((link) => link.issue)).toContain(added[0]?.key);
      expect(current?.comments.at(-1)?.body).toContain(String(added[0]?.key));
    }
  );

  test
    .skipIf(!dispatchStackEnabled || server === undefined)
    .each(["c3minor", "c3test", "c3retro"] as const)(
    "%s seeds an unassigned existing follow-up and preserves its initial state through readback",
    async (kase) => {
      worlds = path.join(here, "worlds", "tool-guidance");
      const R = fresh(kase);
      const fixtureFile = path.join(R, "fixture.json");
      await seed("tool-guidance", fixtureFile, kase);
      const fixture = JSON.parse(readFileSync(fixtureFile, "utf8")) as ToolGuidanceFixture;
      const initial = {
        key: fixture.followUp,
        assignee: null,
        labels: [],
        parent: null,
        blockedBy: [],
      };
      await seed("capture-tool-guidance", fixtureFile, R);
      const readback = ToolGuidanceReadback.parse(
        JSON.parse(readFileSync(path.join(R, "readback.json"), "utf8"))
      );
      expect(readback.issues.find((issue) => issue.key === fixture.followUp)).toMatchObject(
        initial
      );
      expect(fixture).toMatchObject({ initialFollowUp: initial });

      const assigned = await spawnWithinAsync(
        { ...SCRIPT_RUN, part: `${kase}'s existing follow-up gains an assignee` },
        [
          process.execPath,
          "-e",
          `import { patchIssue } from ${JSON.stringify(path.join(root, "packages/dispatch/e2e/api.ts"))};
           await patchIssue(${JSON.stringify(fixture.followUp)}, { assignee: "alice" }, { login: "alice" });`,
        ],
        {
          cwd: path.join(root, "packages/dispatch"),
          env: {
            PATH: process.env.PATH ?? "",
            HOME: process.env.HOME ?? "",
            DISPATCH_E2E_PORT: String(dispatch?.port),
          },
        }
      );
      expect({ exitCode: assigned.exitCode, stderr: assigned.stderr }).toEqual({
        exitCode: 0,
        stderr: "",
      });
      await seed("capture-tool-guidance", fixtureFile, R);
      const after = ToolGuidanceReadback.parse(
        JSON.parse(readFileSync(path.join(R, "readback.json"), "utf8"))
      );
      expect(after.issues.find((issue) => issue.key === fixture.followUp)?.assignee).toBe("alice");
      expect(JSON.parse(readFileSync(fixtureFile, "utf8"))).toMatchObject({
        initialFollowUp: initial,
      });
    }
  );
});

test("each case's manifest under worlds/tool-guidance parses, with its captures and limits", () => {
  for (const kase of TOOL_GUIDANCE_CASES) {
    const file = path.join(here, "worlds", "tool-guidance", kase, "case.json");
    const checked = cli(null, "k", kase);
    expect({ kase, exists: existsSync(file), code: checked.code, stderr: checked.stderr }).toEqual({
      kase,
      exists: true,
      code: 0,
      stderr: "",
    });
  }
  expect(realpathSync(here)).toBe(
    realpathSync(path.join(root, "packages/pi-legion/scripts/skill-scenarios"))
  );
});
