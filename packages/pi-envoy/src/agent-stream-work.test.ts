import { afterEach, describe, expect, jest, spyOn, test } from "bun:test";
import type {
  AgentStreamPlanEntry,
  AgentStreamPlanStatus,
  AgentStreamSubagent,
} from "@legion/contracts/agent-stream";
import type { HostEntry } from "@legion/pi-shared/pi-types";
import {
  fullAnswer,
  generatedHistory,
  resumedAcross,
} from "@legion/pi-shared/test/session-reducers";
import {
  type NewestPlan,
  PLAN_MAX_BYTES,
  SessionSubagents,
  SessionWork,
  todoPlanReducer,
} from "./agent-stream-work";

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

class Fence extends Error {}

const TODO_PLAN = todoPlanReducer((operation) => new Fence(operation));

const newest = (branch: readonly HostEntry[]): NewestPlan =>
  fullAnswer(TODO_PLAN, branch, branch, 0, undefined);

interface TodoPhase {
  readonly name: string;
  readonly tasks: readonly {
    readonly content: string;
    readonly status: AgentStreamPlanStatus;
    readonly blocker?: string;
  }[];
}

/** Every task of `phases`, as the live view is handed them. */
const everyTask = (phases: readonly TodoPhase[]): AgentStreamPlanEntry[] =>
  phases.flatMap(({ name, tasks }) => tasks.map((task) => ({ ...task, phase: name })));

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
    expect(newest(branch).plan).toEqual([
      { content: "Read the code", phase: "Read", status: "completed" },
      { blocker: "Needs a key", content: "Fix it", status: "blocked" },
    ]);
  });

  test("is a person's edit when it is newer than the last todo result", () => {
    const branch = [
      todoResult([phase("Plan", { content: "Agent step", status: "pending" })]),
      userEdit([phase("Plan", { content: "Edited step", status: "in_progress" })]),
    ];
    expect(newest(branch).plan).toEqual([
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
    expect(newest(branch).plan).toEqual([{ content: "Kept", phase: "Plan", status: "pending" }]);
    expect(
      newest([
        todoResult([phase("Plan", { content: "Odd", status: "maybe" }, { status: "pending" }, 7)]),
      ]).plan
    ).toEqual([]);
    expect(newest([]).plan).toEqual([]);
  });
});

describe("the to-do list of a session opened from its newest compaction", () => {
  const START = Date.parse("2026-12-01T00:00:00.000Z");
  const phases = (count: number, characters: number): TodoPhase[] => [
    {
      name: "Plan",
      tasks: Array.from({ length: count }, (_, index) => ({
        content: `${index} `.padEnd(characters, "x"),
        status: index === count - 1 ? "pending" : "completed",
      })),
    },
  ];
  const listed = (list: readonly TodoPhase[]): HostEntry[] => [
    { id: "list", parentId: null, timestamp: "2026-12-01T00:00:00.000Z", ...todoResult(list) },
    {
      id: "cut",
      parentId: "list",
      timestamp: "2026-12-01T00:01:00.000Z",
      type: "message",
      message: { role: "user", content: "Next." },
    },
  ];
  const resumed = (entries: readonly HostEntry[]) =>
    resumedAcross(TODO_PLAN, entries, entries, undefined, ["cut"], START);

  test("is the one a full read gives, with whether a turn followed it, across cuts and abandoned branches", () => {
    let tailDiffers = 0;
    const followed = new Set<boolean>();
    for (let seed = 1; seed <= 32; seed++) {
      const lists = new Map<string, AgentStreamPlanStatus>();
      const turns = new Set<string>();
      const { entries, branch, cuts, now } = generatedHistory(
        seed,
        300,
        START,
        60_000,
        (index, random) => {
          const id = `generated-${seed}-${index}`;
          const status: AgentStreamPlanStatus = random(2) === 0 ? "completed" : "in_progress";
          const phases = [phase("Plan", { content: `Step ${index}`, status })];
          switch (random(240)) {
            case 0:
              lists.set(id, status);
              return todoResult(phases);
            case 1:
              lists.set(id, status);
              return userEdit(phases);
            case 2:
              return todoResult(phases, { isError: true });
            case 3:
              return todoResult(undefined, { details: { op: "view", phases } });
            case 4:
              turns.add(id);
              return { type: "message", message: { role: "user", content: `Ask ${index}` } };
            case 5:
              turns.add(id);
              return { type: "custom_message", customType: "envoy", startedTurn: true };
            case 6:
              return { type: "custom_message", customType: "envoy", content: `Note ${index}` };
            default:
              return { type: "message", message: { role: "assistant", content: `Reply ${index}` } };
          }
        }
      );
      const at = branch.findLastIndex(({ id }) => lists.has(String(id)));
      const status = lists.get(String(branch[at]?.id));
      const step = `Step ${String(branch[at]?.id).split("-").at(-1)}`;
      const expected: NewestPlan = {
        plan: status === undefined ? [] : [{ content: step, status, phase: "Plan" }],
        followed: at !== -1 && branch.slice(at).some(({ id }) => turns.has(String(id))),
      };
      followed.add(expected.followed);
      expect(newest(branch)).toEqual(expected);
      expect(resumedAcross(TODO_PLAN, entries, branch, undefined, cuts, now)).toEqual(expected);
      const tail = branch.slice(branch.findIndex(({ id }) => id === cuts.at(-1)));
      if (!Bun.deepEquals(newest(tail), expected)) tailDiffers += 1;
    }
    expect([...followed].sort()).toEqual([false, true]);
    expect(tailDiffers).toBeGreaterThan(8);
  });

  test("is every task of a list the record holds, however many the live view sends", () => {
    for (const [count, characters] of [
      [73, 200],
      [130, 60],
    ] as const) {
      const list = phases(count, characters);
      const entries = listed(list);
      const expected = { plan: everyTask(list), followed: true };
      expect(newest(entries)).toEqual(expected);
      expect(resumed(entries)).toEqual(expected);
    }
  });

  test("is whole for a full read however long it is, and past the record's bytes a stored state asks for the history", () => {
    const task = everyTask(phases(1, 200));
    const fits = Math.floor((PLAN_MAX_BYTES - 1) / (JSON.stringify(task).length + 2));
    const kept = listed(phases(fits, 200));
    expect(resumed(kept)).toEqual(newest(kept));

    const list = phases(fits + 8, 200);
    const long = listed(list);
    expect(newest(long)).toEqual({ plan: everyTask(list), followed: true });
    expect(() => resumed(long)).toThrow(Fence);

    const later = listed(phases(2, 20)).map((entry) => ({ ...entry, id: `later-${entry.id}` }));
    const replaced = [...long, ...later];
    expect(resumed(replaced)).toEqual(newest(replaced));
  });

  test("is refused where its state is no list", () => {
    const good = { plan: [], dropped: false, followed: false };
    expect(TODO_PLAN.validate(TODO_PLAN.init())).toBe(true);
    expect(TODO_PLAN.validate(good)).toBe(true);
    for (const state of [
      null,
      {},
      { plan: null },
      { ...good, followed: "no" },
      { ...good, dropped: undefined },
      { ...good, plan: {} },
      { ...good, plan: [{ content: "Odd", status: "maybe" }] },
      { ...good, plan: [{ content: "", status: "pending" }] },
      { ...good, plan: [{ content: "Odd", status: "pending", phase: 7 }] },
    ]) {
      expect(TODO_PLAN.validate(state)).toBe(false);
    }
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

const unreadable = (): NewestPlan => {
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
    session.restore(() => newest(finished), true);
    expect(published.at(-1)?.plan).toHaveLength(2);
    session.turnStarted(() => newest(finished));
    expect(published.at(-1)?.plan).toEqual([]);
    session.restore(() => newest(finished), false);
    expect(published.at(-1)?.plan).toEqual([]);

    const next = [...finished, todoResult([phase("Next", { content: "New", status: "pending" })])];
    session.restore(() => newest(next), false);
    expect(published.at(-1)?.plan).toEqual([{ content: "New", phase: "Next", status: "pending" }]);
  });

  test("a list with open work is not cleared when a turn starts", () => {
    const { published, session } = work();
    session.turnStarted(() =>
      newest([todoResult([phase("Plan", { content: "Open", status: "in_progress" })])])
    );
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
    session.restore(() => newest(finished), true);
    session.turnStarted(() => newest(finished));
    session.lifecycle(lifecycle("Scout", "started"));
    session.restore(() => newest(finished), false);
    expect(published.at(-1)?.subagents.map(({ id }) => id)).toEqual(["Scout"]);

    const count = published.length;
    session.restore(() => newest(finished), true);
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
    session.restore(() => newest(finished), true);
    session.turnStarted(() => newest(finished));
    session.messageEnded(open.message);
    session.messageEnded(finished[0]?.message);
    expect(published.at(-1)?.plan).toHaveLength(2);
    session.restore(() => newest([...finished, open, ...finished]), false);
    expect(published.at(-1)?.plan).toHaveLength(2);
    session.turnStarted(() => newest([...finished, open, ...finished]));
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
      session.restore(() => newest([...finished, reply, note]), true);
      expect(published.at(-1)?.plan).toHaveLength(2);
      session.restore(() => newest([...finished, reply, later]), true);
      expect(published.at(-1)?.plan).toEqual([]);
      session.refresh(() => newest([...finished, reply, later]));
      expect(published.at(-1)?.plan).toEqual([]);

      const open = todoResult([phase("Plan", { content: "Open", status: "in_progress" })]);
      session.restore(() => newest([open, later]), true);
      expect(published.at(-1)?.plan).toHaveLength(1);
    }
  });

  test("a person's message after a finished list does not clear it at a watch before the next turn", () => {
    const person = { type: "message", message: { role: "user", content: "Next." } };
    const { published, session } = work();
    session.restore(() => newest([]), true);
    session.turnStarted(() => newest([]));
    session.messageEnded(finished[0]?.message);
    session.refresh(() => newest([...finished, person]));
    expect(published.at(-1)?.plan).toHaveLength(2);
  });

  test("a move within the session back to a finished list a later turn followed shows it cleared", () => {
    const person = { type: "message", message: { role: "user", content: "Next." } };
    const newer = todoResult([phase("Land", { content: "Merge", status: "completed" })]);
    const { published, session } = work();
    session.restore(() => newest([...finished, person, newer]), true);
    expect(published.at(-1)?.plan).toHaveLength(1);
    session.restore(() => newest([...finished, person]), false);
    expect(published.at(-1)?.plan).toEqual([]);
  });

  test("a subagent whose end an earlier turn took leaves when the next turn starts, and running ones stay", () => {
    const { published, session } = work();
    const ids = () => published.at(-1)?.subagents.map(({ id, state }) => `${id}:${state}`);
    session.turnStarted(() => newest([]));
    for (const id of ["ended-in-turn", "running", "ended-idle"]) {
      session.lifecycle(lifecycle(id, "started"));
    }
    session.lifecycle(lifecycle("ended-in-turn", "completed"));
    session.turnEnded();
    session.lifecycle(lifecycle("ended-idle", "failed"));
    expect(ids()).toEqual(["ended-in-turn:completed", "running:running", "ended-idle:failed"]);

    session.turnStarted(() => newest([]));
    expect(ids()).toEqual(["running:running", "ended-idle:failed"]);
    session.turnEnded();
    session.turnStarted(() => newest([]));
    expect(ids()).toEqual(["running:running"]);
  });

  test("a subagent that runs again after its end stays until an end of the new run is behind a turn", () => {
    const { published, session } = work();
    session.turnStarted(() => newest([]));
    session.lifecycle(lifecycle("Wren", "started"));
    session.lifecycle(lifecycle("Wren", "completed"));
    session.lifecycle(lifecycle("Wren", "started"));
    session.turnEnded();
    session.turnStarted(() => newest([]));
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
    session.restore(() => newest([]), true);
    session.lifecycle(lifecycle("Scout", "started"));
    session.switching("fork");
    sessionFile = "/sessions/2026-12-28T21-00-00-000Z_fork.jsonl";
    session.restore(() => newest(finished), true);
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

    session.restore(() => newest([]), true);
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
    session.restore(() => newest([]), true);
    session.lifecycle(lifecycle("Scout", "started"));
    session.switching("fork");
    sessionFile = "/sessions/2026-12-28T21-00-00-000Z_fork.jsonl";
    session.restore(() => newest([]), true);
    session.lifecycle(lifecycle("Scout", "completed"));
    session.turnStarted(() => newest([]));
    session.turnEnded();
    session.turnStarted(() => newest([]));
    expect(published.at(-1)).toEqual([]);

    session.lifecycle(lifecycle("Scout", "started"));
    expect(published.at(-1)?.map(({ id }) => id)).toEqual(["Scout"]);

    session.restore(() => newest([]), true);
    session.lifecycle(lifecycle("Scout", "started"));
    expect(published.at(-1)).toEqual([]);
  });

  test("a move announced with another reason, or none, lists no subagents", () => {
    for (const reason of ["new", "resume", undefined]) {
      const { published, session } = work();
      session.lifecycle(lifecycle("Scout", "started"));
      session.switching(reason);
      session.restore(() => newest([]), true);
      expect(published.at(-1)?.subagents).toEqual([]);
    }
  });

  test("a branch that cannot be read keeps the last list, and is reported once until a read succeeds", () => {
    const { failed, published, session } = work();
    const open = [todoResult([phase("Plan", { content: "Open", status: "pending" })])];
    session.restore(() => newest(open), true);
    session.refresh(unreadable);
    session.restore(unreadable, false);
    session.turnStarted(unreadable);
    expect(published.map(({ plan }) => plan.length)).toEqual([1, 1, 1, 1]);
    expect(failed).toEqual(["read: closed"]);

    session.refresh(() => newest(open));
    session.refresh(unreadable);
    expect(failed).toEqual(["read: closed", "read: closed"]);
  });

  test("a turn that starts while the branch cannot be read clears a finished list, which stays cleared, and drops ended subagents", () => {
    const { published, session } = work();
    session.restore(() => newest(finished), true);
    session.turnStarted(() => newest(finished));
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
    session.refresh(() => newest(finished));
    expect(published.at(-1)?.plan).toEqual([]);
  });

  test("a move to a session whose branch cannot be read does not show the list of the session before it, and a fork does", () => {
    for (const [reason, shown] of [
      ["resume", 0],
      ["fork", 2],
    ] as const) {
      const { published, session } = work();
      session.restore(() => newest(finished), true);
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
    session.turnStarted(() => newest([]));
    session.messageEnded(finished[0]?.message);
    session.refresh(unreadable);
    session.stop();
    expect(failed).toEqual(["publish: draining", "read: closed"]);

    connection.open = true;
    session.refresh(() => newest(finished));
    expect(published.at(-1)?.plan).toHaveLength(2);
    expect(published.at(-1)?.subagents).toMatchObject([{ state: "incomplete" }]);
    connection.open = false;
    session.refresh(() => newest(finished));
    expect(failed).toHaveLength(3);
  });

  test("stopping publishes the unfinished subagents as incomplete", () => {
    const { published, session } = work();
    session.lifecycle(lifecycle("Scout", "started"));
    session.stop();
    expect(published.at(-1)?.subagents.map(({ state }) => state)).toEqual(["incomplete"]);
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
