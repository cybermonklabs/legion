import { afterEach, describe, expect, jest, setSystemTime, spyOn, test } from "bun:test";
import type { AgentStreamSubagent } from "@legion/contracts/agent-stream";
import type { AsyncJob } from "@legion/pi-shared/pi-types";
import { latestPlan, SessionSubagents, SessionWork } from "./agent-stream-work";
import { recordedEnd } from "./omp-job-ends";

const PARENT = "/sessions/2026-12-28T20-22-40-349Z_parent.jsonl";

function todoResult(phases: unknown, extra: Record<string, unknown> = {}) {
  return {
    type: "message",
    message: {
      role: "toolResult",
      toolName: "todo",
      details: { op: "update", phases },
      ...extra,
    },
  };
}

function userEdit(phases: unknown) {
  return { type: "custom", customType: "user_todo_edit", data: { phases } };
}

const phase = (name: string, ...tasks: unknown[]) => ({ name, tasks });

describe("the to-do list read from a session's branch", () => {
  test("is the newest todo result's phases, flattened with each task's phase", () => {
    const branch = [
      todoResult([phase("Old", { content: "Gone", status: "pending" })]),
      { type: "message", message: { role: "assistant", content: [] } },
      todoResult([
        phase("Read", { content: "Read the code", status: "completed" }),
        phase("", { content: "Fix it", status: "blocked", blocker: "Needs a key" }),
      ]),
    ];
    expect(latestPlan(branch).plan).toEqual([
      { content: "Read the code", phase: "Read", status: "completed" },
      { blocker: "Needs a key", content: "Fix it", status: "blocked" },
    ]);
  });

  test("is a person's edit when it is newer than the last todo result", () => {
    const branch = [
      todoResult([phase("Plan", { content: "Agent step", status: "pending" })]),
      userEdit([phase("Plan", { content: "Edited step", status: "in_progress" })]),
    ];
    expect(latestPlan(branch).plan).toEqual([
      { content: "Edited step", phase: "Plan", status: "in_progress" },
    ]);
  });

  test("skips a view, a failed todo call and a task it cannot read", () => {
    const kept = todoResult([phase("Plan", { content: "Kept", status: "pending" })]);
    const branch = [
      kept,
      todoResult([phase("Plan", { content: "Failed", status: "pending" })], { isError: true }),
      {
        type: "message",
        message: { role: "toolResult", toolName: "todo", details: { op: "view", phases: [] } },
      },
    ];
    expect(latestPlan(branch).plan).toEqual([
      { content: "Kept", phase: "Plan", status: "pending" },
    ]);
    expect(
      latestPlan([
        todoResult([phase("Plan", { content: "Odd", status: "maybe" }, { status: "pending" }, 7)]),
      ]).plan
    ).toEqual([]);
    expect(latestPlan([]).plan).toEqual([]);
  });
});

function work() {
  const published: { plan: unknown[]; subagents: AgentStreamSubagent[] }[] = [];
  const failed: string[] = [];
  const connection = { open: true };
  const session = new SessionWork({
    publish: (plan, subagents) => {
      if (!connection.open) throw new Error("draining");
      published.push({ plan: [...plan], subagents: [...subagents] });
    },
    sessionFile: () => PARENT,
    failed: (action, error) => failed.push(`${action}: ${(error as Error).message}`),
  });
  return { connection, failed, published, session };
}

const unreadable = (): readonly unknown[] => {
  throw new Error("closed");
};

describe("a session's to-do list and subagents together", () => {
  const finished = [
    todoResult([
      phase(
        "Plan",
        { content: "Done", status: "completed" },
        { content: "Dropped", status: "abandoned" }
      ),
    ]),
  ];

  test("a finished list stays readable, is cleared when the agent's next turn starts, and a new list shows", () => {
    const { published, session } = work();
    session.restore(() => finished, true);
    expect(published.at(-1)?.plan).toHaveLength(2);
    session.turnStarted(() => finished);
    expect(published.at(-1)?.plan).toEqual([]);
    session.restore(() => finished, false);
    expect(published.at(-1)?.plan).toEqual([]);

    const next = [...finished, todoResult([phase("Next", { content: "New", status: "pending" })])];
    session.restore(() => next, false);
    expect(published.at(-1)?.plan).toEqual([{ content: "New", phase: "Next", status: "pending" }]);
  });

  test("a list with open work is not cleared when a turn starts", () => {
    const { published, session } = work();
    session.turnStarted(() => [
      todoResult([phase("Plan", { content: "Open", status: "in_progress" })]),
    ]);
    expect(published.at(-1)?.plan).toHaveLength(1);
  });

  test("a todo result is the list as it ends, before the host writes it to the branch, and no other message publishes", () => {
    const { published, session } = work();
    const result = todoResult([phase("Plan", { content: "Step", status: "pending" })]);
    session.messageEnded({ role: "toolResult", toolName: "bash", details: {} });
    session.messageEnded({ ...result.message, isError: true });
    expect(published).toEqual([]);
    session.messageEnded(result.message);
    expect(published).toEqual([
      { plan: [{ content: "Step", phase: "Plan", status: "pending" }], subagents: [] },
    ]);
  });

  test("a session that moves lists no subagents and shows its own list, even one cleared before", () => {
    const { published, session } = work();
    session.restore(() => finished, true);
    session.turnStarted(() => finished);
    session.lifecycle(lifecycle("Scout", "started"));
    session.restore(() => finished, false);
    expect(published.at(-1)?.subagents.map(({ id }) => id)).toEqual(["Scout"]);

    const count = published.length;
    session.restore(() => finished, true);
    expect(published.slice(count)).toEqual([{ plan: published[0]?.plan ?? [], subagents: [] }]);
  });

  test("a list opened again after it was cleared shows its finish until the next turn starts", () => {
    const { published, session } = work();
    const open = todoResult([
      phase(
        "Plan",
        { content: "Done", status: "pending" },
        { content: "Dropped", status: "pending" }
      ),
    ]);
    session.restore(() => finished, true);
    session.turnStarted(() => finished);
    session.messageEnded(open.message);
    session.messageEnded(finished[0]?.message);
    expect(published.at(-1)?.plan).toHaveLength(2);
    session.restore(() => [...finished, open, ...finished], false);
    expect(published.at(-1)?.plan).toHaveLength(2);
    session.turnStarted(() => [...finished, open, ...finished]);
    expect(published.at(-1)?.plan).toEqual([]);
  });

  test("after a restart, a finished list a later turn followed on the branch is read as cleared, and one no turn followed is shown", () => {
    const person = { type: "message", message: { role: "user", content: "Next." } };
    const wake = {
      type: "custom_message",
      customType: "envoy",
      content: "Wake.",
      startedTurn: true,
    };
    const note = { type: "custom_message", customType: "envoy", content: "Note." };
    const reply = { type: "message", message: { role: "assistant", content: [] } };
    for (const later of [person, wake]) {
      const { published, session } = work();
      session.restore(() => [...finished, reply, note], true);
      expect(published.at(-1)?.plan).toHaveLength(2);
      session.restore(() => [...finished, reply, later], true);
      expect(published.at(-1)?.plan).toEqual([]);
      session.refresh(() => [...finished, reply, later]);
      expect(published.at(-1)?.plan).toEqual([]);

      const open = todoResult([phase("Plan", { content: "Open", status: "in_progress" })]);
      session.restore(() => [open, later], true);
      expect(published.at(-1)?.plan).toHaveLength(1);
    }
    const { published, session } = work();
    session.restore(() => [...finished, wake], true);
    expect(published.at(-1)?.plan).toHaveLength(2);
    session.restore(() => [...finished, wake, reply, person], true);
    expect(published.at(-1)?.plan).toEqual([]);
  });

  test("a person's message after a finished list does not clear it at a watch before the next turn", () => {
    const person = { type: "message", message: { role: "user", content: "Next." } };
    const { published, session } = work();
    session.restore(() => [], true);
    session.turnStarted(() => []);
    session.messageEnded(finished[0]?.message);
    session.refresh(() => [...finished, person]);
    expect(published.at(-1)?.plan).toHaveLength(2);
  });

  test("a move within the session back to a finished list a later turn followed shows it cleared", () => {
    const person = { type: "message", message: { role: "user", content: "Next." } };
    const newer = todoResult([phase("Land", { content: "Merge", status: "completed" })]);
    const { published, session } = work();
    session.restore(() => [...finished, person, newer], true);
    expect(published.at(-1)?.plan).toHaveLength(1);
    session.restore(() => [...finished, person], false);
    expect(published.at(-1)?.plan).toEqual([]);
  });

  test("a subagent whose end an earlier turn took leaves when the next turn starts, and running ones stay", () => {
    const { published, session } = work();
    const ids = () => published.at(-1)?.subagents.map(({ id, state }) => `${id}:${state}`);
    session.turnStarted(() => []);
    for (const id of ["ended-in-turn", "running", "ended-idle"]) {
      session.lifecycle(lifecycle(id, "started"));
    }
    session.lifecycle(lifecycle("ended-in-turn", "completed"));
    session.turnEnded();
    session.lifecycle(lifecycle("ended-idle", "failed"));
    expect(ids()).toEqual(["ended-in-turn:completed", "running:running", "ended-idle:failed"]);

    session.turnStarted(() => []);
    expect(ids()).toEqual(["running:running", "ended-idle:failed"]);
    session.turnEnded();
    session.turnStarted(() => []);
    expect(ids()).toEqual(["running:running"]);
  });

  test("a subagent that runs again after its end stays until an end of the new run is behind a turn", () => {
    const { published, session } = work();
    session.turnStarted(() => []);
    session.lifecycle(lifecycle("Wren", "started"));
    session.lifecycle(lifecycle("Wren", "completed"));
    session.lifecycle(lifecycle("Wren", "started"));
    session.turnEnded();
    session.turnStarted(() => []);
    expect(published.at(-1)?.subagents.map(({ state }) => state)).toEqual(["running"]);
  });

  test("a fork keeps the subagents that still run, their later frames, and its own new ones", () => {
    let sessionFile = PARENT;
    const published: AgentStreamSubagent[][] = [];
    const session = new SessionWork({
      publish: (_plan, subagents) => published.push([...subagents]),
      sessionFile: () => sessionFile,
      failed: (_action, error) => {
        throw error;
      },
    });
    session.restore(() => [], true);
    session.lifecycle(lifecycle("Scout", "started"));
    session.switching("fork");
    sessionFile = "/sessions/2026-12-28T21-00-00-000Z_fork.jsonl";
    session.restore(() => finished, true);
    expect(published.at(-1)?.map(({ id }) => id)).toEqual(["Scout"]);

    session.lifecycle(lifecycle("Scout", "completed"));
    session.lifecycle(lifecycle("Scout", "started"));
    session.lifecycle(lifecycle("Stranger", "started"));
    session.lifecycle(
      lifecycle("Own", "started", {
        sessionFile: "/sessions/2026-12-28T21-00-00-000Z_fork/Own.jsonl",
      })
    );
    expect(published.at(-1)?.map(({ id, state }) => `${id}:${state}`)).toEqual([
      "Scout:running",
      "Own:running",
    ]);

    session.restore(() => [], true);
    expect(published.at(-1)).toEqual([]);
  });

  test("after a fork, a subagent of the session before it is listed again when revived, until a move", () => {
    let sessionFile = PARENT;
    const published: AgentStreamSubagent[][] = [];
    const session = new SessionWork({
      publish: (_plan, subagents) => published.push([...subagents]),
      sessionFile: () => sessionFile,
      failed: (_action, error) => {
        throw error;
      },
    });
    session.restore(() => [], true);
    session.lifecycle(lifecycle("Scout", "started"));
    session.switching("fork");
    sessionFile = "/sessions/2026-12-28T21-00-00-000Z_fork.jsonl";
    session.restore(() => [], true);
    session.lifecycle(lifecycle("Scout", "completed"));
    session.turnStarted(() => []);
    session.turnEnded();
    session.turnStarted(() => []);
    expect(published.at(-1)).toEqual([]);

    session.lifecycle(lifecycle("Scout", "started"));
    expect(published.at(-1)?.map(({ id }) => id)).toEqual(["Scout"]);

    session.restore(() => [], true);
    session.lifecycle(lifecycle("Scout", "started"));
    expect(published.at(-1)).toEqual([]);
  });

  test("a move announced with another reason, or none, lists no subagents", () => {
    for (const reason of ["new", "resume", undefined]) {
      const { published, session } = work();
      session.lifecycle(lifecycle("Scout", "started"));
      session.switching(reason);
      session.restore(() => [], true);
      expect(published.at(-1)?.subagents).toEqual([]);
    }
  });

  test("a branch that cannot be read keeps the last list, and is reported once until a read succeeds", () => {
    const { failed, published, session } = work();
    const open = [todoResult([phase("Plan", { content: "Open", status: "pending" })])];
    session.restore(() => open, true);
    session.refresh(unreadable);
    session.restore(unreadable, false);
    session.turnStarted(unreadable);
    expect(published.map(({ plan }) => plan.length)).toEqual([1, 1, 1, 1]);
    expect(failed).toEqual(["read: closed"]);

    session.refresh(() => open);
    session.refresh(unreadable);
    expect(failed).toEqual(["read: closed", "read: closed"]);
  });

  test("a turn that starts while the branch cannot be read clears a finished list, which stays cleared, and drops ended subagents", () => {
    const { published, session } = work();
    session.restore(() => finished, true);
    session.turnStarted(() => finished);
    session.messageEnded(
      todoResult([phase("Plan", { content: "Open", status: "pending" })]).message
    );
    session.messageEnded(finished[0]?.message);
    session.lifecycle(lifecycle("Scout", "started"));
    session.lifecycle(lifecycle("Scout", "completed"));
    session.turnEnded();
    session.turnStarted(unreadable);
    expect(published.at(-1)).toEqual({ plan: [], subagents: [] });
    session.turnStarted(unreadable);
    session.refresh(() => finished);
    expect(published.at(-1)?.plan).toEqual([]);
  });

  test("a move to a session whose branch cannot be read does not show the list of the session before it, and a fork does", () => {
    for (const [reason, shown] of [
      ["resume", 0],
      ["fork", 2],
    ] as const) {
      const { published, session } = work();
      session.restore(() => finished, true);
      session.switching(reason);
      session.restore(unreadable, true);
      expect(published.at(-1)?.plan).toHaveLength(shown);
      session.refresh(unreadable);
      expect(published.at(-1)?.plan).toHaveLength(shown);
    }
  });

  test("a publish that fails reaches no caller, and is reported once until one succeeds", () => {
    const { connection, failed, published, session } = work();
    session.lifecycle(lifecycle("Scout", "started"));
    connection.open = false;
    session.turnStarted(() => []);
    session.messageEnded(finished[0]?.message);
    session.refresh(unreadable);
    session.stop();
    expect(failed).toEqual(["publish: draining", "read: closed"]);

    connection.open = true;
    session.refresh(() => finished);
    expect(published.at(-1)?.plan).toHaveLength(2);
    expect(published.at(-1)?.subagents).toMatchObject([{ state: "incomplete" }]);
    connection.open = false;
    session.refresh(() => finished);
    expect(failed).toHaveLength(3);
  });

  test("stopping publishes the unfinished subagents as incomplete", () => {
    const { published, session } = work();
    session.lifecycle(lifecycle("Scout", "started"));
    session.stop();
    expect(published.at(-1)?.subagents.map(({ state }) => state)).toEqual(["incomplete"]);
  });

  test("read from the records, a sync task call's children take their ends from its results, and a cancelled job reads incomplete", () => {
    const { published, session } = work();
    const task = (toolCallId: string, details: unknown) => ({
      type: "message",
      timestamp: "2026-12-18T08:00:00.000Z",
      message: { role: "toolResult", toolName: "task", toolCallId, details },
    });
    session.restore(
      () => [
        { type: "message", message: { role: "user", content: "Go." } },
        task("call-sync", {
          progress: [{ id: "a", agent: "task", description: "First", status: "completed" }],
          results: [
            { id: "a", exitCode: 0 },
            { id: "b", exitCode: 1 },
            { id: "c", exitCode: 0, aborted: true },
          ],
        }),
        task("call-async", { progress: [{ id: "d", status: "pending" }], results: [] }),
        {
          type: "custom_message",
          customType: "async-result",
          timestamp: "2026-12-18T08:05:00.000Z",
          details: { jobs: [{ jobId: "d", status: "cancelled" }] },
        },
      ],
      true
    );
    const ended = Date.parse("2026-12-18T08:00:00.000Z");
    expect(
      published
        .at(-1)
        ?.subagents.map(({ endedAt, id, state, title, toolCallId }) => [
          id,
          state,
          title,
          toolCallId,
          endedAt,
        ])
    ).toEqual([
      ["a", "completed", "First", "call-sync", ended],
      ["b", "failed", "b", "call-sync", ended],
      ["c", "incomplete", "c", "call-sync", ended],
      ["d", "incomplete", "d", "call-async", Date.parse("2026-12-18T08:05:00.000Z")],
    ]);
  });

  test("a recorded end names its child by agent id, else job id, else id, and maps each end state", () => {
    expect(
      [
        { agentId: "Agent", jobId: "job", id: "id", status: "completed" },
        { jobId: "job", id: "id", status: "failed" },
        { id: "id", status: "cancelled" },
        { id: "id", status: "aborted" },
        { id: "id", status: "running" },
        { status: "completed" },
      ].map(recordedEnd)
    ).toEqual([
      { id: "Agent", state: "completed" },
      { id: "job", state: "failed" },
      { id: "id", state: "incomplete" },
      { id: "id", state: "incomplete" },
      undefined,
      undefined,
    ]);
  });

  test("a task result's details are read once per process, and a job's only while a child runs", () => {
    const reads = new Map<string, number>();
    const stored = (name: string, holder: Record<string, unknown>, details: unknown) =>
      Object.defineProperty(holder, "details", {
        enumerable: true,
        get: () => {
          reads.set(name, (reads.get(name) ?? 0) + 1);
          return details;
        },
      });
    const shellJob = stored(
      "shell job",
      { type: "custom_message", customType: "async-result" },
      {
        jobs: [{ id: "bg_1", type: "bash", status: "completed" }],
      }
    );
    const task = {
      type: "message",
      message: stored(
        "task",
        { role: "toolResult", toolName: "task", toolCallId: "call" },
        {
          progress: [{ id: "a", status: "pending" }],
        }
      ),
    };
    const childJob = stored(
      "child job",
      { type: "custom_message", customType: "async-result" },
      {
        jobs: [{ agentId: "a", jobId: "a", type: "task", status: "completed" }],
      }
    );
    const person = () => ({ type: "message", message: { role: "user", content: "Go." } });
    const { published, session } = work();
    session.restore(() => [person(), shellJob, task, childJob], true);
    session.restore(() => [person(), shellJob, task, childJob], false);
    expect(published.at(-1)?.subagents.map(({ id, state }) => `${id}:${state}`)).toEqual([
      "a:completed",
    ]);
    expect(Object.fromEntries(reads)).toEqual({ "child job": 1, task: 1 });
  });
});

describe("a session's subagents in each order its records reach the plugin", () => {
  const t = Date.parse("2026-12-18T08:00:00.000Z");
  const at = (ms: number) => ({ timestamp: new Date(t + ms).toISOString() });
  const person = (ms: number) => ({
    type: "message",
    ...at(ms),
    message: { role: "user", content: "Go." },
  });
  const answer = (ms: number) => ({
    type: "message",
    ...at(ms),
    message: { role: "assistant", content: [], stopReason: "stop" },
  });
  const result = (ms: number, toolName: string, details: unknown) => ({
    type: "message",
    ...at(ms),
    message: { role: "toolResult", toolName, toolCallId: `call-${toolName}`, details },
  });
  const input = (ms: number, customType: string, details: unknown = {}) => ({
    type: "custom_message",
    customType,
    startedTurn: true,
    ...at(ms),
    details,
  });
  const spawned = (ms: number, ...ids: string[]) =>
    result(ms, "task", {
      progress: (ids.length > 0 ? ids : ["Scout"]).map((id) => ({ id, status: "pending" })),
    });
  const called = (ms: number) => ({
    type: "message",
    ...at(ms),
    message: {
      role: "assistant",
      stopReason: "toolUse",
      content: [{ type: "toolCall", id: "call-task", name: "task", arguments: {} }],
    },
  });
  const ended = {
    jobId: "Scout",
    agentId: "Scout",
    type: "task",
    status: "completed",
    durationMs: 10,
  };
  const synced = (ms: number, exitCode = 0) =>
    result(ms, "task", { results: [{ id: "Scout", exitCode, durationMs: 10 }] });
  const wrote = (ms: number) => result(ms, "write", {});
  const activation = { type: "custom", customType: "session_activation", ...at(100_000) };
  type Step = readonly [number, "turn" | "idle" | "started" | "completed" | "failed", string?];
  type Host = string | Readonly<Record<string, readonly [string, number]>>;
  const runs = [
    ["completed", "failed"],
    ["failed", "completed"],
  ] as const;
  const twice = runs.flatMap(([first, second]) => {
    const opening = [person(0), synced(10, first === "completed" ? 0 : 1), wrote(20)];
    const heard: Step[] = [
      [0, "turn"],
      [0, "started"],
      [10, first],
      [25, "started"],
    ];
    const job = { ...ended, status: second, durationMs: 15, settledAtMs: t + 40 };
    const again = `a child that ${first}, then ran again and`;
    return [
      {
        name: `${again} ${second} with no record of it yet`,
        branch: [...opening, answer(50)],
        live: [...heard, [40, second], [50, "idle"]] as Step[],
        host: "idle",
        shown: [`Scout:${second}:25:40`],
        cold: [`Scout:${first}:0:10`],
      },
      {
        name: `${again} ${second}, which a wait recorded`,
        branch: [...opening, result(45, "wait", { jobs: [job] }), answer(50)],
        live: [...heard, [40, second], [50, "idle"]] as Step[],
        host: "idle",
        shown: [`Scout:${second}:25:40`],
        cold: [`Scout:${first}:0:10`],
      },
      {
        name: `${again} ${second} while the session was idle, whose job's end woke it`,
        branch: [...opening, answer(22), input(45, "async-result", { jobs: [job] }), answer(50)],
        live: [
          [0, "turn"],
          [0, "started"],
          [10, first],
          [22, "idle"],
          [25, "started"],
          [40, second],
          [45, "turn"],
          [50, "idle"],
        ] as Step[],
        host: "idle",
        shown: [`Scout:${second}:25:40`],
        cold: [],
      },
      {
        name: `${again} still runs`,
        branch: [...opening, answer(30)],
        live: [...heard, [30, "idle"]] as Step[],
        host: "running",
        shown: ["Scout:running:25:"],
        cold: ["Scout:running:0:"],
        restart: [`Scout:${first}:0:10`],
      },
      {
        name: `${again} ${second} in the next turn`,
        branch: [
          person(0),
          synced(10, first === "completed" ? 0 : 1),
          answer(20),
          person(30),
          wrote(32),
          answer(50),
        ],
        live: [
          [0, "turn"],
          [0, "started"],
          [10, first],
          [20, "idle"],
          [30, "turn"],
          [35, "started"],
          [40, second],
          [50, "idle"],
        ] as Step[],
        host: "idle",
        shown: [`Scout:${second}:35:40`],
        cold: [],
      },
    ];
  });
  const cases: readonly {
    readonly name: string;
    readonly branch: readonly unknown[];
    readonly live: readonly Step[];
    readonly host: Host;
    readonly shown: string[];
    readonly cold?: string[];
    readonly restart?: string[];
    readonly next?: {
      readonly at: number;
      readonly input: unknown;
      readonly live: string[];
      readonly cold?: string[];
    };
  }[] = [
    {
      name: "a notice taken while the run works, after a sync call's child ended",
      branch: [person(0), synced(10), input(20, "envoy-message"), answer(30)],
      live: [
        [0, "turn"],
        [0, "started"],
        [10, "completed"],
        [30, "idle"],
      ],
      host: "idle",
      shown: ["Scout:completed:0:10"],
    },
    {
      name: "a job's end taken while the run works, with its run length and no settle time",
      branch: [person(0), spawned(0), input(40, "async-result", { jobs: [ended] }), answer(50)],
      live: [
        [0, "turn"],
        [0, "started"],
        [10, "completed"],
        [50, "idle"],
      ],
      host: "idle",
      shown: ["Scout:completed:0:10"],
    },
    {
      name: "a wait written a minute after the child settled",
      branch: [
        person(0),
        spawned(0),
        result(60_000, "wait", { jobs: [{ ...ended, durationMs: 12, settledAtMs: t + 10 }] }),
        answer(60_010),
      ],
      live: [
        [0, "turn"],
        [0, "started"],
        [10, "completed"],
        [60_010, "idle"],
      ],
      host: "idle",
      shown: ["Scout:completed:0:10"],
      cold: ["Scout:completed:-2:10"],
    },
    {
      name: "a wait written a minute after the child settled, with no settle time or run length",
      branch: [
        person(0),
        spawned(0),
        result(60_000, "wait", { jobs: [{ ...ended, durationMs: undefined }] }),
        answer(60_010),
      ],
      live: [
        [0, "turn"],
        [0, "started"],
        [10, "completed"],
        [60_010, "idle"],
      ],
      host: "idle",
      shown: ["Scout:completed:0:10"],
      cold: ["Scout:completed:0:60000"],
    },
    {
      name: "a job's end that wakes the idle session opens a turn that takes it",
      branch: [person(0), spawned(0), answer(5), input(40, "async-result", { jobs: [ended] })],
      live: [
        [0, "turn"],
        [0, "started"],
        [5, "idle"],
        [10, "completed"],
        [40, "turn"],
      ],
      host: "idle",
      shown: ["Scout:completed:0:10"],
    },
    {
      name: "a job's end with no times, taken after the last reply of the run in which the child ended",
      branch: [
        person(0),
        spawned(0),
        answer(12),
        input(13, "async-result", { jobs: [{ ...ended, durationMs: undefined }] }),
        answer(20),
      ],
      live: [
        [0, "turn"],
        [0, "started"],
        [10, "completed"],
        [20, "idle"],
      ],
      host: "idle",
      shown: ["Scout:completed:0:10"],
      cold: ["Scout:completed:0:13"],
    },
    {
      name: "a person's next prompt after the child ended",
      branch: [person(0), synced(10), answer(20), person(30), answer(40)],
      live: [
        [0, "turn"],
        [0, "started"],
        [10, "completed"],
        [20, "idle"],
        [30, "turn"],
        [40, "idle"],
      ],
      host: "idle",
      shown: [],
    },
    {
      name: "a person's prompt right after a task result, whose child's end the plugin heard after the result was written",
      branch: [person(0), synced(10), person(30), answer(40)],
      live: [
        [0, "turn"],
        [0, "started"],
        [12, "completed"],
        [15, "idle"],
        [30, "turn"],
        [40, "idle"],
      ],
      host: "idle",
      shown: [],
    },
    {
      name: "a child that still runs",
      branch: [person(0), spawned(0), answer(5)],
      live: [
        [0, "turn"],
        [0, "started"],
        [5, "idle"],
      ],
      host: "running",
      shown: ["Scout:running:0:"],
      restart: ["Scout:incomplete:0:100000"],
    },
    {
      name: "a child whose end the plugin heard while the session was idle, before its job's end woke the session",
      branch: [person(0), spawned(0), answer(5)],
      live: [
        [0, "turn"],
        [0, "started"],
        [5, "idle"],
        [10, "completed"],
      ],
      host: "idle",
      shown: ["Scout:completed:0:10"],
      cold: ["Scout:incomplete:0:100000"],
      next: {
        at: 40,
        input: input(40, "async-result", { jobs: [ended] }),
        live: ["Scout:completed:0:10"],
        cold: [],
      },
    },
    {
      name: "a child that ended while its task call still runs, beside one that runs",
      branch: [person(0), called(1)],
      live: [
        [0, "turn"],
        [2, "started"],
        [3, "started", "Peer"],
        [10, "failed"],
      ],
      host: { Scout: ["idle", 2], Peer: ["running", 3] },
      shown: ["Scout:failed:2:10", "Peer:running:3:"],
      cold: ["Peer:running:3:"],
      restart: [],
    },
    {
      name: "a person's message taken while the run works, after the child ended",
      branch: [person(0), synced(10, 1), person(30), answer(45)],
      live: [
        [0, "turn"],
        [0, "started"],
        [10, "failed"],
        [45, "idle"],
      ],
      host: "idle",
      shown: ["Scout:failed:0:10"],
      cold: [],
    },
    {
      name: "a plugin's input taken after the run's last reply, after the child ended",
      branch: [person(0), synced(10), answer(25), input(30, "envoy-message"), answer(40)],
      live: [
        [0, "turn"],
        [0, "started"],
        [10, "completed"],
        [40, "idle"],
      ],
      host: "idle",
      shown: ["Scout:completed:0:10"],
      cold: [],
    },
    {
      name: "a retry with no new input after the child ended",
      branch: [person(0), synced(10, 1), answer(25)],
      live: [
        [0, "turn"],
        [0, "started"],
        [10, "failed"],
        [25, "idle"],
        [40, "turn"],
        [50, "idle"],
      ],
      host: "idle",
      shown: [],
      cold: ["Scout:failed:0:10"],
    },
    {
      name: "a child that ran again before the records held its first end, whose later run a wait reported",
      branch: [
        person(0),
        spawned(0),
        answer(5),
        person(20),
        result(60, "wait", {
          jobs: [{ ...ended, status: "failed", durationMs: 15, settledAtMs: t + 45 }],
        }),
        answer(65),
      ],
      live: [
        [0, "turn"],
        [0, "started"],
        [5, "idle"],
        [10, "completed"],
        [20, "turn"],
        [30, "started"],
        [45, "failed"],
        [65, "idle"],
      ],
      host: "idle",
      shown: ["Scout:failed:30:45"],
    },
    {
      name: "a wait with no times that reports again an end read before, while another child runs",
      branch: [
        person(0),
        spawned(2, "Scout", "Peer"),
        input(35, "async-result", { jobs: [{ ...ended, status: "failed", durationMs: 17 }] }),
        result(100, "wait", { jobs: [{ id: "Scout", type: "task", status: "failed" }] }),
        answer(105),
      ],
      live: [
        [0, "turn"],
        [2, "started"],
        [2, "started", "Peer"],
        [19, "failed"],
        [105, "idle"],
      ],
      host: { Scout: ["idle", 2], Peer: ["running", 2] },
      shown: ["Scout:failed:2:19", "Peer:running:2:"],
      restart: ["Scout:failed:2:19", "Peer:incomplete:2:100000"],
    },
    {
      name: "a child that ran again after a sync call's success and failed, which a wait reported while another child runs",
      branch: [
        person(0),
        synced(19),
        answer(25),
        spawned(45, "Peer"),
        result(90, "wait", {
          jobs: [{ ...ended, status: "failed", durationMs: 20, settledAtMs: t + 70 }],
        }),
        answer(95),
      ],
      live: [
        [0, "turn"],
        [9, "started"],
        [19, "completed"],
        [25, "idle"],
        [40, "turn"],
        [45, "started", "Peer"],
        [50, "started"],
        [70, "failed"],
        [95, "idle"],
      ],
      host: { Scout: ["idle", 50], Peer: ["running", 45] },
      shown: ["Peer:running:45:", "Scout:failed:50:70"],
      cold: ["Scout:completed:9:19", "Peer:running:45:"],
      restart: ["Scout:completed:9:19", "Peer:incomplete:45:100000"],
    },
    ...twice,
  ];
  const listed = (subagents: readonly AgentStreamSubagent[] | undefined) =>
    subagents?.map(
      ({ endedAt, id, startedAt, state }) =>
        `${id}:${state}:${(startedAt ?? Number.NaN) - t}:${endedAt === undefined ? "" : endedAt - t}`
    );
  const opened = (host: Host | undefined) => {
    const published: AgentStreamSubagent[][] = [];
    const roster = typeof host === "string" ? { Scout: [host, 0] as const } : (host ?? {});
    const agents = Object.entries(roster).map(([id, [status, ms]]) => ({
      id,
      sessionFile: `${PARENT.slice(0, -6)}/${id}.jsonl`,
      status,
      createdAt: t + ms,
    }));
    const session = new SessionWork({
      publish: (_plan, subagents) => published.push([...subagents]),
      sessionFile: () => PARENT,
      failed: (_action, error) => {
        throw error;
      },
      agents: () => agents,
    });
    return { published, session };
  };

  test("keep the live list at a move within the session, or away and back, and match it after a reload and a restart, save what only the live process knew, also at the next turn", () => {
    try {
      const lists = cases.map(({ branch, host, live, name, next }) => {
        setSystemTime(new Date(t));
        const watched = opened(undefined);
        watched.session.restore(() => [], true);
        for (const [ms, step, id = "Scout"] of live) {
          setSystemTime(new Date(t + ms));
          if (step === "turn") watched.session.turnStarted(() => branch);
          else if (step === "idle") watched.session.turnEnded();
          else watched.session.lifecycle(lifecycle(id, step, { parentToolCallId: "call-task" }));
        }
        const seen = listed(watched.published.at(-1));
        setSystemTime(new Date(t + 100_000));
        watched.session.restore(() => branch, false);
        const moved = listed(watched.published.at(-1));
        watched.session.restore(() => [], false);
        watched.session.restore(() => branch, false);
        const back = listed(watched.published.at(-1));
        const reloaded = opened(host);
        reloaded.session.restore(() => branch, true);
        const restarted = opened(undefined);
        restarted.session.restore(() => [...branch, activation], true);
        const lists = {
          name,
          live: seen,
          tree: moved,
          back,
          reload: listed(reloaded.published.at(-1)),
          restart: listed(restarted.published.at(-1)),
        };
        if (next === undefined) return lists;
        setSystemTime(new Date(t + next.at));
        for (const { session } of [watched, reloaded, restarted]) {
          session.turnStarted(() => [...branch, next.input]);
        }
        return {
          ...lists,
          next: [watched, reloaded, restarted].map(({ published }) => listed(published.at(-1))),
        };
      });
      expect(lists).toEqual(
        cases.map(({ cold, name, next, restart, shown }) => ({
          name,
          live: shown,
          tree: shown,
          back: shown,
          reload: cold ?? shown,
          restart: restart ?? cold ?? shown,
          ...(next !== undefined && {
            next: [next.live, next.cold ?? next.live, next.cold ?? next.live],
          }),
        }))
      );
    } finally {
      setSystemTime();
    }
  });

  const timed = (status: string, from: number, to: number) => ({
    ...ended,
    status,
    durationMs: to - from,
    settledAtMs: t + to,
  });
  const job = (type: string, id: string, status: string, from: number, to: number) => ({
    id,
    type,
    status,
    durationMs: to - from,
    settledAtMs: t + to,
    ...(type === "task" && { agentUrlId: "Scout" }),
  });
  const failedLater = "Apply patch failed";
  test.each<[string, readonly unknown[], string[]]>([
    [
      "a sync call's child that succeeded",
      [result(100, "task", { results: [{ id: "Scout", exitCode: 0, durationMs: 35 }] })],
      ["Scout:completed:65:100"],
    ],
    [
      "a sync call's child whose changes could not be applied",
      [
        result(100, "task", {
          results: [{ id: "Scout", exitCode: 0, error: failedLater, durationMs: 35 }],
        }),
      ],
      ["Scout:failed:65:100"],
    ],
    [
      "a cancelled child of a sync call, with an error",
      [
        result(100, "task", {
          results: [
            { id: "Scout", exitCode: 1, aborted: true, error: "Cancelled", durationMs: 35 },
          ],
        }),
      ],
      ["Scout:incomplete:65:100"],
    ],
    [
      "a background child that ended while a sync child held the call",
      [
        result(100, "task", {
          progress: [
            { id: "Scout", status: "failed", durationMs: 35 },
            { id: "Peer", status: "completed", durationMs: 90 },
          ],
          results: [{ id: "Peer", exitCode: 0, durationMs: 90 }],
        }),
      ],
      ["Scout:failed:65:100", "Peer:completed:10:100"],
    ],
    [
      "a child whose job began before its call's result was written",
      [spawned(4), result(90, "wait", { jobs: [timed("completed", 1, 60)] })],
      ["Scout:completed:1:60"],
    ],
    [
      "a child that ended before its call's result was written",
      [spawned(10), result(90, "wait", { jobs: [timed("failed", 2, 6)] })],
      ["Scout:failed:2:6"],
    ],
    [
      "a child that ended before its call's result was written, with a settle time alone",
      [
        spawned(10),
        result(90, "wait", {
          jobs: [{ ...timed("completed", 2, 6), durationMs: undefined }],
        }),
      ],
      ["Scout:completed:6:6"],
    ],
    [
      "a child that ended just before its job's end was written, with a run length alone",
      [spawned(10), input(40, "async-result", { jobs: [{ ...ended, durationMs: 35 }] })],
      ["Scout:completed:5:40"],
    ],
    [
      "a second run, before whose end a wait reports the first run's end again",
      [
        spawned(4),
        result(40, "wait", { jobs: [timed("failed", 1, 30)] }),
        spawned(50),
        result(60, "wait", { jobs: [timed("failed", 1, 30)] }),
        result(90, "wait", { jobs: [timed("completed", 48, 80)] }),
      ],
      ["Scout:completed:48:80"],
    ],
    [
      "a second run whose records hold the first run's end only after it began",
      [
        spawned(4),
        spawned(50),
        result(60, "wait", { jobs: [timed("failed", 1, 30)] }),
        result(90, "wait", { jobs: [timed("completed", 48, 80)] }),
      ],
      ["Scout:completed:48:80"],
    ],
    [
      "a child whose job id has a suffix, which a wait names by its subagent's id",
      [
        spawned(4),
        result(90, "wait", {
          jobs: [job("task", "Scout-2", "failed", 2, 60)],
        }),
      ],
      ["Scout:failed:2:60"],
    ],
    [
      "a child whose job id has a suffix, beside a shell job with the child's id",
      [
        spawned(4),
        result(90, "wait", {
          jobs: [job("bash", "Scout", "completed", 2, 12), job("task", "Scout-2", "failed", 2, 60)],
        }),
      ],
      ["Scout:failed:2:60"],
    ],
    [
      "a child whose job a kill ended",
      [
        spawned(4),
        result(90, "write", {
          proc: {
            op: "cancel",
            jobs: [job("task", "Scout-2", "cancelled", 2, 60)],
            cancelled: [{ id: "Scout-2", status: "cancelled" }],
          },
        }),
      ],
      ["Scout:incomplete:2:60"],
    ],
    [
      "a child without a job that a kill ended",
      [
        spawned(4),
        result(90, "write", {
          proc: { op: "cancel", jobs: [], cancelled: [{ id: "Scout", status: "cancelled" }] },
        }),
      ],
      ["Scout:incomplete:4:90"],
    ],
    [
      "a child that failed after a kill ended a shell job with the child's id",
      [
        spawned(4),
        result(40, "write", {
          proc: {
            op: "cancel",
            jobs: [job("bash", "Scout", "cancelled", 2, 38)],
            cancelled: [{ id: "Scout", status: "cancelled" }],
          },
        }),
        result(90, "wait", { jobs: [job("task", "Scout-2", "failed", 2, 60)] }),
      ],
      ["Scout:failed:2:60"],
    ],
  ])("a restart gives the recorded end and run length of %s", (_name, records, shown) => {
    try {
      setSystemTime(new Date(t + 100_000));
      const { published, session } = opened(undefined);
      session.restore(() => [person(0), ...records, answer(95)], true);
      expect(listed(published.at(-1))).toEqual(shown);
    } finally {
      setSystemTime();
    }
  });

  test("a restart shows the end that only the host's job list holds, and no end of an earlier run", () => {
    const settled = (from: number, to: number): AsyncJob => ({
      agentId: "Scout",
      endTime: t + to,
      id: "Scout-2",
      label: "Scout",
      startTime: t + from,
      status: "failed",
      type: "task",
    });
    const first = result(40, "wait", { jobs: [timed("completed", 1, 30)] });
    const shown = (records: readonly unknown[], jobs: readonly AsyncJob[]) => {
      const lists: string[][] = [];
      const session = new SessionWork({
        publish: (_plan, subagents) => lists.push(listed(subagents) ?? []),
        sessionFile: () => PARENT,
        failed: (_action, error) => {
          throw error;
        },
        settledJobs: () => jobs,
      });
      session.restore(() => [person(0), ...records], true);
      return lists.at(-1) ?? [];
    };
    try {
      setSystemTime(new Date(t + 100_000));
      expect([
        shown([spawned(4)], [settled(1, 60)]),
        shown([spawned(4), first, spawned(50)], [settled(1, 30)]),
        shown([spawned(4), first, spawned(50)], [settled(48, 80)]),
      ]).toEqual([["Scout:failed:1:60"], ["Scout:incomplete:50:100000"], ["Scout:failed:48:80"]]);
    } finally {
      setSystemTime();
    }
  });

  test("after a reload while the session is idle, a child that ends before the next turn stays through that turn, as live", () => {
    try {
      const branch = [person(0), spawned(0), answer(20)];
      const reloaded = opened({ Scout: ["running", 0] });
      setSystemTime(new Date(t + 100_000));
      reloaded.session.restore(() => branch, true);
      const lists = [listed(reloaded.published.at(-1))];
      setSystemTime(new Date(t + 110_000));
      reloaded.session.lifecycle(lifecycle("Scout", "completed"));
      lists.push(listed(reloaded.published.at(-1)));
      for (const ms of [120_000, 130_000]) {
        setSystemTime(new Date(t + ms));
        reloaded.session.turnStarted(() => [...branch, person(ms)]);
        lists.push(listed(reloaded.published.at(-1)));
      }
      expect(lists).toEqual([
        ["Scout:running:0:"],
        ["Scout:completed:0:110000"],
        ["Scout:completed:0:110000"],
        [],
      ]);
    } finally {
      setSystemTime();
    }
  });

  test("a move draws the lines of the children the list does not hold, and none for one it holds", () => {
    try {
      const calls: { subagents?: string[]; children?: string[] }[] = [];
      const session = new SessionWork({
        publish: (_plan, subagents, children) =>
          calls.push({ subagents: listed(subagents), children: listed(children) }),
        sessionFile: () => PARENT,
        failed: (_action, error) => {
          throw error;
        },
        agents: () => [],
      });
      setSystemTime(new Date(t));
      session.restore(() => [], true);
      session.turnStarted(() => []);
      setSystemTime(new Date(t + 8));
      session.lifecycle(lifecycle("Scout", "started", { parentToolCallId: "call-task" }));
      setSystemTime(new Date(t + 100_000));
      session.restore(
        () => [
          person(0),
          result(5, "task", { results: [{ id: "Elder", exitCode: 0, durationMs: 5 }] }),
          spawned(8),
        ],
        false
      );
      expect(calls.at(-1)).toEqual({
        subagents: ["Scout:running:8:"],
        children: ["Elder:completed:0:5"],
      });
    } finally {
      setSystemTime();
    }
  });
});

function lifecycle(id: string, status: string, extra: Record<string, unknown> = {}) {
  return { id, agent: "task", status, sessionFile: `${PARENT.slice(0, -6)}/${id}.jsonl`, ...extra };
}

function progress(id: string, fields: Record<string, unknown> = {}) {
  return {
    agent: "task",
    progress: { id, status: "running", toolCount: 0, ...fields },
    sessionFile: `${PARENT.slice(0, -6)}/${id}.jsonl`,
  };
}

function tracker(sessionFile: string | undefined = PARENT) {
  const published: AgentStreamSubagent[][] = [];
  const subagents = new SessionSubagents({
    publish: (list) => published.push([...list]),
    sessionFile: () => sessionFile,
  });
  return { published, subagents };
}

describe("a session's subagents", () => {
  afterEach(() => {
    jest.useRealTimers();
  });

  test("a started subagent is listed at once as running, named by its task's description once known", () => {
    jest.useFakeTimers();
    const { published, subagents } = tracker();
    const start = Date.now();
    subagents.lifecycle(lifecycle("AdvisoryLouse", "started"));
    expect(published).toEqual([
      [
        {
          agent: "task",
          id: "AdvisoryLouse",
          startedAt: start,
          state: "running",
          title: "AdvisoryLouse",
        },
      ],
    ]);

    jest.advanceTimersByTime(1_000);
    subagents.progress(progress("AdvisoryLouse", { description: "Run the probe command" }));
    expect(published.at(-1)?.[0]?.title).toBe("Run the probe command");
  });

  test("each end maps to its state, aborted to incomplete, at once and with the end time", () => {
    jest.useFakeTimers();
    const { published, subagents } = tracker();
    for (const id of ["a", "b", "c"]) subagents.lifecycle(lifecycle(id, "started"));
    jest.advanceTimersByTime(5);
    subagents.lifecycle(lifecycle("a", "completed", { description: "First task" }));
    subagents.lifecycle(lifecycle("b", "failed"));
    subagents.lifecycle(lifecycle("c", "aborted"));
    const ended = Date.now();
    expect(
      published.at(-1)?.map(({ endedAt, id, state, title }) => ({ endedAt, id, state, title }))
    ).toEqual([
      { endedAt: ended, id: "a", state: "completed", title: "First task" },
      { endedAt: ended, id: "b", state: "failed", title: "b" },
      { endedAt: ended, id: "c", state: "incomplete", title: "c" },
    ]);
    expect(published).toHaveLength(6);
  });

  test("a subagent keeps the id of the call that started it through its progress and its end", () => {
    const { published, subagents } = tracker();
    subagents.lifecycle(lifecycle("a", "started", { parentToolCallId: "call-task" }));
    subagents.progress(progress("a", { currentTool: "bash", toolCount: 1 }));
    subagents.lifecycle(lifecycle("b", "started"));
    subagents.lifecycle(lifecycle("a", "completed"));
    expect(published.at(-1)?.map(({ id, toolCallId }) => [id, toolCallId])).toEqual([
      ["a", "call-task"],
      ["b", undefined],
    ]);
  });

  test("an end or progress for a subagent never seen starting lists nothing", () => {
    const { published, subagents } = tracker();
    subagents.lifecycle(lifecycle("ghost", "completed"));
    subagents.progress(progress("ghost", { currentTool: "bash" }));
    subagents.lifecycle({ id: "odd", status: "paused" });
    expect(published).toEqual([]);
    expect(subagents.list()).toEqual([]);
  });

  test("a subagent another session started is not listed", () => {
    const { published, subagents } = tracker();
    subagents.lifecycle(
      lifecycle("Stranger", "started", { sessionFile: "/sessions/other_session/Stranger.jsonl" })
    );
    expect(published).toEqual([]);
  });

  test("a subagent that runs again under the same id is running anew, keeping its title", () => {
    jest.useFakeTimers();
    const { subagents } = tracker();
    subagents.lifecycle(lifecycle("Wren", "started"));
    subagents.progress(progress("Wren", { description: "Echo first", toolCount: 2 }));
    subagents.lifecycle(lifecycle("Wren", "completed"));
    jest.advanceTimersByTime(3_000);
    subagents.lifecycle(lifecycle("Wren", "started"));
    expect(subagents.list()).toEqual([
      { agent: "task", id: "Wren", startedAt: Date.now(), state: "running", title: "Echo first" },
    ]);
  });

  test("activity names the running tool with its intent, else its argument, and goes when no tool runs", () => {
    jest.useFakeTimers();
    const { subagents } = tracker();
    subagents.lifecycle(lifecycle("s", "started"));
    subagents.progress(
      progress("s", {
        currentTool: "bash",
        currentToolArgs: "echo ok",
        currentToolIntent: "Running probe",
      })
    );
    expect(subagents.list()[0]?.activity).toBe("bash: Running probe");
    subagents.progress(
      progress("s", { currentTool: "bash", currentToolArgs: "echo ok\necho two" })
    );
    expect(subagents.list()[0]?.activity).toBe("bash: echo ok");
    subagents.progress(progress("s", { toolCount: 1 }));
    expect(subagents.list()[0]).not.toHaveProperty("activity");
    expect(subagents.list()[0]?.toolCount).toBe(1);
    subagents.progress(progress("s", { currentTool: "read" }));
    subagents.lifecycle(lifecycle("s", "completed"));
    expect(subagents.list()[0]).not.toHaveProperty("activity");
    subagents.progress(progress("s", { currentTool: "read" }));
    expect(subagents.list()[0]).not.toHaveProperty("activity");
  });

  test("progress is published at most once a second, and the last of it always goes out", () => {
    jest.useFakeTimers();
    const { published, subagents } = tracker();
    subagents.lifecycle(lifecycle("s", "started"));
    for (let count = 1; count <= 5; count += 1) {
      jest.advanceTimersByTime(150);
      subagents.progress(progress("s", { toolCount: count }));
    }
    expect(published).toHaveLength(1);
    jest.advanceTimersByTime(250);
    expect(published.map((list) => list[0]?.toolCount)).toEqual([undefined, 5]);

    jest.advanceTimersByTime(2_000);
    subagents.progress(progress("s", { toolCount: 6 }));
    expect(published.map((list) => list[0]?.toolCount)).toEqual([undefined, 5, 6]);
  });

  test("an end goes out at once and takes the place of the progress waiting", () => {
    jest.useFakeTimers();
    const { published, subagents } = tracker();
    subagents.lifecycle(lifecycle("s", "started"));
    subagents.progress(progress("s", { toolCount: 1 }));
    subagents.lifecycle(lifecycle("s", "completed"));
    expect(published.map((list) => list[0]?.state)).toEqual(["running", "completed"]);
    jest.advanceTimersByTime(2_000);
    expect(published).toHaveLength(2);
  });

  test("stopping marks each unfinished subagent incomplete, publishes once, and drops the progress waiting", () => {
    jest.useFakeTimers();
    const { published, subagents } = tracker();
    subagents.lifecycle(lifecycle("done", "started"));
    subagents.lifecycle(lifecycle("done", "completed"));
    subagents.lifecycle(lifecycle("s", "started"));
    subagents.progress(progress("s", { currentTool: "bash", toolCount: 1 }));
    jest.advanceTimersByTime(5);
    subagents.stop();
    const stoppedAt = Date.now();
    jest.advanceTimersByTime(2_000);
    expect(published).toHaveLength(4);
    expect(
      published
        .at(-1)
        ?.map(({ activity, endedAt, id, state }) => ({ activity, endedAt, id, state }))
    ).toEqual([
      { activity: undefined, endedAt: stoppedAt - 5, id: "done", state: "completed" },
      { activity: undefined, endedAt: stoppedAt, id: "s", state: "incomplete" },
    ]);
  });

  test("a tool count that is not a whole number of zero or more keeps the count before it", () => {
    const { subagents } = tracker();
    subagents.lifecycle(lifecycle("s", "started"));
    subagents.progress(progress("s", { toolCount: 2 }));
    for (const toolCount of [-1, 1.5, "3", null]) {
      subagents.progress(progress("s", { toolCount }));
      expect(subagents.list()[0]?.toolCount).toBe(2);
    }
  });

  test("the progress waiting does not keep the process alive", () => {
    const timers = spyOn(globalThis, "setTimeout");
    try {
      const { subagents } = tracker();
      subagents.lifecycle(lifecycle("s", "started"));
      subagents.progress(progress("s", { toolCount: 1 }));
      const timer = timers.mock.results.at(-1)?.value as { hasRef: () => boolean } | undefined;
      expect(timer?.hasRef()).toBe(false);
      subagents.stop();
    } finally {
      timers.mockRestore();
    }
  });

  test("forgetting lists none, and drops the progress waiting", () => {
    jest.useFakeTimers();
    const { published, subagents } = tracker();
    subagents.lifecycle(lifecycle("s", "started"));
    subagents.progress(progress("s", { toolCount: 1 }));
    subagents.forget();
    expect(subagents.list()).toEqual([]);
    jest.advanceTimersByTime(2_000);
    expect(published.map((list) => list.length)).toEqual([1]);
  });
});
