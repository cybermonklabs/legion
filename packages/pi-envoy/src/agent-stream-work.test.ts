import { afterEach, describe, expect, jest, spyOn, test } from "bun:test";
import type { AgentStreamSubagent } from "@legion/contracts/agent-stream";
import { latestPlan, SessionSubagents, SessionWork } from "./agent-stream-work";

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
    expect(latestPlan(branch)).toEqual([
      { content: "Read the code", phase: "Read", status: "completed" },
      { blocker: "Needs a key", content: "Fix it", status: "blocked" },
    ]);
  });

  test("is a person's edit when it is newer than the last todo result", () => {
    const branch = [
      todoResult([phase("Plan", { content: "Agent step", status: "pending" })]),
      userEdit([phase("Plan", { content: "Edited step", status: "in_progress" })]),
    ];
    expect(latestPlan(branch)).toEqual([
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
    expect(latestPlan(branch)).toEqual([{ content: "Kept", phase: "Plan", status: "pending" }]);
    expect(
      latestPlan([
        todoResult([phase("Plan", { content: "Odd", status: "maybe" }, { status: "pending" }, 7)]),
      ])
    ).toEqual([]);
    expect(latestPlan([])).toEqual([]);
  });
});

function work() {
  const published: { plan: unknown[]; subagents: AgentStreamSubagent[] }[] = [];
  const session = new SessionWork({
    publish: (plan, subagents) => published.push({ plan: [...plan], subagents: [...subagents] }),
    sessionFile: () => PARENT,
  });
  return { published, session };
}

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
    session.restore(finished, true);
    expect(published.at(-1)?.plan).toHaveLength(2);
    session.turnStarted(finished);
    expect(published.at(-1)?.plan).toEqual([]);
    session.restore(finished, false);
    expect(published.at(-1)?.plan).toEqual([]);

    const next = [...finished, todoResult([phase("Next", { content: "New", status: "pending" })])];
    session.restore(next, false);
    expect(published.at(-1)?.plan).toEqual([{ content: "New", phase: "Next", status: "pending" }]);
  });

  test("a list with open work is not cleared when a turn starts", () => {
    const { published, session } = work();
    session.turnStarted([todoResult([phase("Plan", { content: "Open", status: "in_progress" })])]);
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
    session.restore(finished, true);
    session.turnStarted(finished);
    session.lifecycle(lifecycle("Scout", "started"));
    session.restore(finished, false);
    expect(published.at(-1)?.subagents.map(({ id }) => id)).toEqual(["Scout"]);

    const count = published.length;
    session.restore(finished, true);
    expect(published.slice(count)).toEqual([{ plan: published[0]?.plan ?? [], subagents: [] }]);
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

  test("stopping drops the progress waiting", () => {
    jest.useFakeTimers();
    const { published, subagents } = tracker();
    subagents.lifecycle(lifecycle("s", "started"));
    subagents.progress(progress("s", { toolCount: 1 }));
    subagents.stop();
    jest.advanceTimersByTime(2_000);
    expect(published).toHaveLength(1);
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

  test("clearing lists none at once, and drops the progress waiting", () => {
    jest.useFakeTimers();
    const { published, subagents } = tracker();
    subagents.lifecycle(lifecycle("s", "started"));
    subagents.progress(progress("s", { toolCount: 1 }));
    subagents.clear();
    expect(published.map((list) => list.length)).toEqual([1, 0]);
    jest.advanceTimersByTime(2_000);
    expect(published.map((list) => list.length)).toEqual([1, 0]);
    expect(subagents.list()).toEqual([]);
  });
});
