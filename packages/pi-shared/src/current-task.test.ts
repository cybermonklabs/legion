import { afterEach, expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import {
  type CurrentTaskReader,
  createCurrentTaskReader,
  currentDeliveryId,
  type DeliveryStore,
  keepCurrentDeliveryIn,
  type TaskAnswer,
} from "./current-task";

const SESSION = "ses_current_task";

const WAIT = { id: "wait-a", waitingOn: "CI" };

const task = (deliveryId: string, rest: Partial<TaskAnswer> = {}): TaskAnswer => ({
  state: "task",
  deliveryId,
  task: `text of ${deliveryId}`,
  started: false,
  kind: "phase",
  ...rest,
});
const NONE: TaskAnswer = { state: "none", task: "", started: false };
const HELD: TaskAnswer = { state: "held", task: "", started: false };
const UNKNOWN: TaskAnswer = { state: "unknown", task: "", started: false };

type Refusal = () => Error | "not-current" | undefined;

interface Question {
  readonly signal: AbortSignal;
  readonly answer: (answer: TaskAnswer | Error) => Promise<void>;
}

interface Rig {
  readonly reader: CurrentTaskReader;
  readonly questions: Question[];
  readonly shown: string[];
  readonly started: string[];
  readonly delays: number[];
  readonly warned: string[];
  readonly answers: (answer: TaskAnswer | Error) => void;
  readonly refusesStart: (refusal: Refusal | undefined) => void;
  readonly movesTo: (session: string | undefined) => void;
  readonly isBusy: (busy: boolean) => void;
  readonly boundary: () => Promise<void>;
  readonly passes: (ms: number) => Promise<void>;
}

/**
 * A program over a stand-in daemon and a clock the test moves. `standing` answers each question at
 * once; without it the test answers each one by hand. An idle agent reads a text as soon as it is
 * shown, and a busy one at the next `boundary`.
 */
function rig(standing?: { readonly answer: TaskAnswer | Error }): Rig {
  let now = 0;
  let session: string | undefined = SESSION;
  let busy = false;
  let answer = standing?.answer;
  let refusal: Refusal | undefined;
  const timers: { readonly at: number; readonly callback: () => void }[] = [];
  const questions: Question[] = [];
  const shown: string[] = [];
  const started: string[] = [];
  const delays: number[] = [];
  const warned: string[] = [];

  const boundary = async (): Promise<void> => {
    const taken = await reader.take();
    if (taken !== undefined) {
      shown.push(taken.text);
      if (!busy) reader.turnStarted();
      busy = true;
      reader.seen(taken.deliveryId);
    }
    await turn();
  };

  const reader = createCurrentTaskReader({
    session: () => session,
    ask: async (signal) => {
      const asked = Promise.withResolvers<TaskAnswer>();
      const settle = (given: TaskAnswer | Error): void => {
        if (given instanceof Error) asked.reject(given);
        else asked.resolve(given);
      };
      questions.push({
        signal,
        answer: async (given) => {
          settle(given);
          await turn();
        },
      });
      if (answer !== undefined) settle(answer);
      return asked.promise;
    },
    reportStarted: async (deliveryId) => {
      started.push(deliveryId);
      const refused = refusal?.();
      if (refused instanceof Error) throw refused;
      return refused ?? "recorded";
    },
    show: () => {
      if (!busy) void boundary();
    },
    armTimer: (callback, delayMs) => {
      delays.push(delayMs);
      timers.push({ at: now + delayMs, callback });
    },
    log: { debug: () => {}, warn: (message) => warned.push(message) },
  });

  return {
    reader,
    questions,
    shown,
    started,
    delays,
    warned,
    answers: (next) => {
      answer = next;
    },
    refusesStart: (next) => {
      refusal = next;
    },
    movesTo: (next) => {
      session = next;
    },
    isBusy: (next) => {
      busy = next;
    },
    boundary,
    passes: async (ms) => {
      now += ms;
      for (const timer of timers.splice(0)) {
        if (timer.at <= now) timer.callback();
        else timers.push(timer);
      }
      await turn();
    },
  };
}

const ends = async (
  agent: Rig,
  end: "done" | "model-error" | "stopped" = "done"
): Promise<void> => {
  agent.isBusy(false);
  agent.reader.turnEnded(end);
  await turn();
};

afterEach(() => {
  keepCurrentDeliveryIn(undefined);
});

test("one question is open at a time: a wake that arrives meanwhile asks once more after it, and only the last answer counts", async () => {
  const agent = rig();
  agent.reader.ask();
  agent.reader.ask();
  agent.reader.ask();
  await turn();
  expect(agent.questions).toHaveLength(1);

  await agent.questions[0]?.answer(task("outbox:1"));
  expect(agent.questions).toHaveLength(2);
  expect(agent.shown).toEqual([]);

  await agent.questions[1]?.answer(task("outbox:2"));
  await agent.questions[2]?.answer(task("outbox:2"));
  expect(agent.questions).toHaveLength(3);
  expect(agent.shown).toEqual(["text of outbox:2"]);
});

test("an answer that names a delivery this process already has shows nothing", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.reader.ask();
  await turn();
  expect(agent.shown).toEqual(["text of outbox:1"]);

  agent.answers(task("outbox:1", { started: true }));
  agent.reader.ask();
  await turn();
  await ends(agent);
  agent.reader.ask();
  await turn();
  expect(agent.shown).toEqual(["text of outbox:1"]);

  agent.answers(task("outbox:2"));
  agent.reader.ask();
  await turn();
  expect(agent.shown).toEqual(["text of outbox:1", "text of outbox:2"]);
});

test("a wake for a text that is on its way to the agent does not hand it over a second time", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.isBusy(true);
  agent.reader.ask();
  await turn();
  const first = await agent.reader.take();
  expect(first).toEqual({ deliveryId: "outbox:1", text: "text of outbox:1" });

  agent.reader.ask();
  await turn();
  expect(await agent.reader.take()).toBeUndefined();
});

test.each([
  ["a pause or a release of the project's pods", HELD],
  ["a daemon that cannot say", UNKNOWN],
  ["no answer", new Error("no answer within 30000ms")],
] as const)(
  "%s is asked about again after 5 seconds, then after twice as long each time, up to 60 seconds",
  async (_label, answer) => {
    const agent = rig({ answer });
    agent.reader.ask();
    await turn();
    for (const [at, delay] of [5_000, 10_000, 20_000, 40_000, 60_000, 60_000].entries()) {
      expect(agent.delays.at(-1)).toBe(delay);
      await agent.passes(delay - 1);
      expect(agent.questions).toHaveLength(at + 1);
      await agent.passes(1);
      expect(agent.questions).toHaveLength(at + 2);
    }

    agent.answers(task("outbox:1"));
    await agent.passes(60_000);
    expect(agent.shown).toEqual(["text of outbox:1"]);

    agent.answers(answer);
    agent.reader.ask();
    await turn();
    expect(agent.delays.at(-1)).toBe(5_000);
  }
);

test("a task that an earlier process started continues at the start of this one, once", async () => {
  const agent = rig({ answer: task("outbox:1", { started: true }) });
  agent.reader.ask();
  await turn();
  expect(agent.shown).toEqual(["text of outbox:1"]);
  await ends(agent);
  agent.reader.ask();
  await turn();
  expect(agent.shown).toHaveLength(1);
});

test("while a declared wait stands, a started task stays quiet and a message that is not started is shown", async () => {
  const waiting = rig({ answer: task("outbox:1", { started: true, wait: WAIT }) });
  waiting.reader.ask();
  await turn();
  expect(waiting.shown).toEqual([]);
  expect(waiting.delays).toEqual([]);

  waiting.answers(task("outbox:2", { kind: "news", more: true, wait: WAIT }));
  waiting.reader.ask();
  await turn();
  expect(waiting.shown).toEqual(["text of outbox:2"]);
});

test("the task behind a message is asked for when the turn that read the message ends, and shown then and not before", async () => {
  const agent = rig({ answer: task("outbox:news", { kind: "news", more: true }) });
  agent.reader.ask();
  await turn();
  expect(agent.shown).toEqual(["text of outbox:news"]);

  agent.answers(task("outbox:1", { started: true }));
  agent.reader.ask();
  await turn();
  await agent.boundary();
  expect(agent.shown).toEqual(["text of outbox:news"]);

  await ends(agent);
  expect(agent.shown).toEqual(["text of outbox:news", "text of outbox:1"]);

  const asked = agent.questions.length;
  await ends(agent);
  expect(agent.questions).toHaveLength(asked);
});

test("a task continues 30 seconds after a model error ended its turn, then after a wait that grows to 10 minutes, and a clean turn starts the wait again", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.reader.ask();
  await turn();
  agent.answers(task("outbox:1", { started: true }));
  let times = 1;
  for (const delay of [30_000, 60_000, 120_000, 240_000, 480_000, 600_000, 600_000]) {
    await ends(agent, "model-error");
    await agent.passes(delay - 1);
    expect(agent.shown).toHaveLength(times);
    await agent.passes(1);
    times += 1;
    expect(agent.shown).toHaveLength(times);
  }
  expect(new Set(agent.shown)).toEqual(new Set(["text of outbox:1"]));

  await ends(agent);
  agent.isBusy(true);
  agent.reader.turnStarted();
  await ends(agent, "model-error");
  await agent.passes(30_000);
  expect(agent.shown).toHaveLength(times + 1);
});

test("a turn that starts before the wait after a model error ends takes the place of the continued task", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.reader.ask();
  await turn();
  agent.answers(task("outbox:1", { started: true }));
  await ends(agent, "model-error");
  agent.isBusy(true);
  agent.reader.turnStarted();
  await agent.passes(30_000);
  await agent.boundary();
  await ends(agent);
  expect(agent.shown).toHaveLength(1);
});

test("a wait that stands keeps a task quiet after a model error, and a task the daemon stopped does not continue", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.reader.ask();
  await turn();
  agent.answers(task("outbox:1", { started: true, wait: WAIT }));
  await ends(agent, "model-error");
  await agent.passes(30_000);
  expect(agent.shown).toHaveLength(1);

  agent.answers(NONE);
  agent.isBusy(true);
  agent.reader.turnStarted();
  await ends(agent, "model-error");
  await agent.passes(60_000);
  expect(agent.shown).toHaveLength(1);
});

test("a task is reported started only once the agent is seen to have its text", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.isBusy(true);
  agent.reader.ask();
  await turn();
  expect(await agent.reader.take()).toBeDefined();
  await turn();
  expect(agent.started).toEqual([]);

  agent.reader.seen("outbox:another");
  await turn();
  expect(agent.started).toEqual([]);

  agent.reader.seen("outbox:1");
  await turn();
  expect(agent.started).toEqual(["outbox:1"]);
});

test("a start the daemon refuses as not current drops the task and asks again", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.refusesStart(() => {
    agent.answers(task("outbox:2"));
    agent.refusesStart(undefined);
    return "not-current";
  });
  agent.reader.ask();
  await turn();
  expect(agent.shown).toEqual(["text of outbox:1"]);
  expect(currentDeliveryId(SESSION)).toBeUndefined();

  await agent.boundary();
  expect(agent.shown).toEqual(["text of outbox:1", "text of outbox:2"]);
  expect(currentDeliveryId(SESSION)).toBe("outbox:2");
});

test("a daemon that names a task and refuses its start is asked again after a growing wait, not in a loop", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.refusesStart(() => "not-current");
  agent.reader.ask();
  await turn();
  const asked = agent.questions.length;
  await turn();
  expect(agent.questions).toHaveLength(asked);
  expect(agent.started).toEqual(["outbox:1"]);

  await agent.passes(5_000);
  expect(agent.started).toEqual(["outbox:1", "outbox:1"]);
  await agent.passes(9_999);
  expect(agent.started).toEqual(["outbox:1", "outbox:1"]);
  await agent.passes(1);
  expect(agent.started).toEqual(["outbox:1", "outbox:1", "outbox:1"]);
  expect(agent.shown).toHaveLength(1);
});

test("a start that did not reach the daemon is reported again after 5 seconds, then after twice as long", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.refusesStart(() => new Error("no route to the daemon"));
  agent.reader.ask();
  await turn();
  await agent.passes(5_000);
  await agent.passes(9_999);
  expect(agent.started).toEqual(["outbox:1", "outbox:1"]);
  agent.refusesStart(undefined);
  await agent.passes(1);
  await agent.passes(600_000);
  expect(agent.started).toEqual(["outbox:1", "outbox:1", "outbox:1"]);
});

test("a task this process has and the daemon does not hold as started is reported again, and not shown again", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.reader.ask();
  await turn();
  agent.reader.ask();
  await turn();
  expect(agent.started).toEqual(["outbox:1", "outbox:1"]);
  expect(agent.shown).toHaveLength(1);
});

test("a stopped turn cancels the open question, asks again at once and drops the late answer", async () => {
  const agent = rig();
  agent.isBusy(true);
  agent.reader.turnStarted();
  agent.reader.ask();
  await turn();
  await ends(agent, "stopped");
  expect(agent.questions).toHaveLength(2);
  expect(agent.questions[0]?.signal.aborted).toBe(true);
  expect(agent.questions[1]?.signal.aborted).toBe(false);

  await agent.questions[1]?.answer(NONE);
  await agent.questions[0]?.answer(task("outbox:1"));
  await agent.boundary();
  expect(agent.shown).toEqual([]);
  expect(agent.questions).toHaveLength(2);
});

test("a stopped turn drops a text that waits to be shown, and the answer to the new question decides", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.isBusy(true);
  agent.reader.turnStarted();
  agent.reader.ask();
  await turn();
  agent.answers(NONE);
  await ends(agent, "stopped");
  await agent.boundary();
  expect(agent.shown).toEqual([]);
});

test("a change of session cancels what is open and what waits, and asks for the session the host is on now", async () => {
  const agent = rig();
  agent.isBusy(true);
  agent.reader.ask();
  await turn();
  agent.movesTo(undefined);
  agent.reader.sessionChanged();
  await agent.questions[0]?.answer(task("outbox:1"));
  await agent.boundary();
  expect(agent.questions).toHaveLength(1);
  expect(agent.shown).toEqual([]);

  agent.movesTo("ses_other");
  agent.reader.sessionChanged();
  await turn();
  expect(agent.questions).toHaveLength(2);
  await agent.questions[1]?.answer(task("outbox:2"));
  const taking = agent.boundary();
  await agent.questions[2]?.answer(task("outbox:2"));
  await taking;
  expect(agent.shown).toEqual(["text of outbox:2"]);
  expect(currentDeliveryId("ses_other")).toBe("outbox:2");
  expect(currentDeliveryId(SESSION)).toBeUndefined();
});

test("an answer that comes after the host moved to another session is dropped", async () => {
  const agent = rig();
  agent.reader.ask();
  await turn();
  agent.movesTo("ses_other");
  await agent.questions[0]?.answer(task("outbox:1"));
  void agent.boundary();
  await turn();
  expect(agent.questions).toHaveLength(1);
  expect(agent.shown).toEqual([]);
});

test.each([
  ["a replaced task", task("outbox:2"), ["text of outbox:2"]],
  ["a stopped task", NONE, []],
  ["a paused project", HELD, []],
  ["a daemon that does not answer", new Error("fetch failed"), []],
] as const)(
  "the task is checked once more just before the agent sees it: %s",
  async (_label, then, want) => {
    const agent = rig({ answer: task("outbox:1") });
    agent.isBusy(true);
    agent.reader.ask();
    await turn();
    expect(agent.shown).toEqual([]);

    agent.answers(then);
    await agent.boundary();
    expect(agent.shown).toEqual([...want]);
  }
);

test("a text the check could not confirm is shown once the daemon confirms it", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.isBusy(true);
  agent.reader.ask();
  await turn();
  agent.answers(HELD);
  await agent.boundary();
  agent.answers(task("outbox:1"));
  await agent.passes(5_000);
  await agent.boundary();
  expect(agent.shown).toEqual(["text of outbox:1"]);
});

test("a text that waits when the turn ends is shown then", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.isBusy(true);
  agent.reader.turnStarted();
  agent.reader.ask();
  await turn();
  expect(agent.shown).toEqual([]);
  await ends(agent);
  expect(agent.shown).toEqual(["text of outbox:1"]);
});

test("a text the host took and the agent was never seen to have is asked about again after 5 minutes, and not while a turn runs", async () => {
  const agent = rig({ answer: task("outbox:1") });
  agent.isBusy(true);
  agent.reader.turnStarted();
  agent.reader.ask();
  await turn();
  await agent.reader.take();
  await agent.passes(300_000);
  expect(await agent.reader.take()).toBeUndefined();

  await ends(agent);
  await agent.passes(300_000);
  expect(agent.shown).toEqual(["text of outbox:1"]);
});

test("currentDeliveryId is the task the agent was last seen to have, and a message that no report ends does not replace it", async () => {
  const agent = rig({ answer: task("outbox:1") });
  expect(currentDeliveryId(SESSION)).toBeUndefined();
  agent.reader.ask();
  await turn();
  expect(currentDeliveryId(SESSION)).toBe("outbox:1");
  expect(currentDeliveryId("ses_unknown")).toBeUndefined();

  for (const kind of ["news", "restart", "operator", "controller-start"] as const) {
    agent.answers(task(`outbox:${kind}`, { kind, more: true }));
    agent.reader.ask();
    await turn();
    await agent.boundary();
    expect(agent.shown.at(-1)).toBe(`text of outbox:${kind}`);
    expect(currentDeliveryId(SESSION)).toBe("outbox:1");
  }

  agent.answers(task("outbox:2"));
  agent.reader.ask();
  await turn();
  expect(currentDeliveryId(SESSION)).toBe("outbox:1");
  await agent.boundary();
  expect(currentDeliveryId(SESSION)).toBe("outbox:2");
});

test("a started task that this process shows becomes the current delivery when the agent is seen to have it, not before", async () => {
  const agent = rig({ answer: task("outbox:1", { started: true }) });
  agent.isBusy(true);
  agent.reader.ask();
  await turn();
  expect(currentDeliveryId(SESSION)).toBeUndefined();
  await agent.boundary();
  expect(currentDeliveryId(SESSION)).toBe("outbox:1");
});

test("a model error continues its task once: with no task to continue, a later wake does not show the old one again", async () => {
  for (const answer of [NONE, task("outbox:1", { started: true, wait: WAIT })]) {
    const agent = rig({ answer: task("outbox:1") });
    agent.reader.ask();
    await turn();
    agent.answers(answer);
    await ends(agent, "model-error");
    await agent.passes(30_000);
    agent.answers(task("outbox:1", { started: true }));
    agent.reader.ask();
    await turn();
    expect(agent.shown).toEqual(["text of outbox:1"]);
  }
});

test("a started task the reader keeps back is this session's current delivery: behind a message, and while a wait stands", async () => {
  const behind = rig({ answer: task("relaunch:1", { kind: "restart", more: true }) });
  behind.reader.ask();
  await turn();
  const asked = behind.questions.length;
  behind.answers(task("outbox:1", { started: true }));
  expect(currentDeliveryId(SESSION)).toBeUndefined();
  behind.reader.ask();
  await turn();
  expect(behind.questions.length).toBeGreaterThan(asked);
  expect(behind.shown).toHaveLength(1);
  expect(currentDeliveryId(SESSION)).toBe("outbox:1");

  keepCurrentDeliveryIn(undefined);
  const waiting = rig({ answer: task("outbox:7", { started: true, wait: WAIT }) });
  waiting.reader.ask();
  await turn();
  expect(waiting.shown).toEqual([]);
  expect(currentDeliveryId(SESSION)).toBe("outbox:7");
});

test("the report of a message with a task behind it is followed by a question, so the task behind it is known in the same turn", async () => {
  const agent = rig();
  agent.reader.ask();
  await turn();
  await agent.questions[0]?.answer(task("relaunch:1", { kind: "restart", more: true }));
  await agent.questions[1]?.answer(task("relaunch:1", { kind: "restart", more: true }));
  expect(agent.started).toEqual(["relaunch:1"]);
  expect(agent.questions).toHaveLength(3);
  await agent.questions[2]?.answer(task("outbox:1", { started: true }));
  expect(currentDeliveryId(SESSION)).toBe("outbox:1");
  expect(agent.shown).toEqual(["text of relaunch:1"]);
});

test("a program can keep the current delivery in a store of its own, and a store that fails answers undefined and stops nothing", async () => {
  const kept = new Map<string, string>();
  const written: string[] = [];
  const store: DeliveryStore = {
    read: (session) => kept.get(session),
    write: (session, deliveryId) => {
      written.push(deliveryId);
      kept.set(session, deliveryId);
    },
    remove: (session) => {
      kept.delete(session);
    },
  };
  keepCurrentDeliveryIn(store);
  const agent = rig({ answer: task("outbox:1") });
  agent.reader.ask();
  await turn();
  expect(written).toEqual(["outbox:1"]);
  expect(currentDeliveryId(SESSION)).toBe("outbox:1");

  agent.refusesStart(() => {
    agent.answers(NONE);
    return "not-current";
  });
  agent.answers(task("outbox:2"));
  agent.reader.ask();
  await turn();
  await agent.boundary();
  expect(written).toEqual(["outbox:1", "outbox:2"]);
  expect(kept.size).toBe(0);

  const failing = (): never => {
    throw new Error("EACCES: permission denied");
  };
  keepCurrentDeliveryIn({ read: failing, write: failing, remove: failing });
  expect(currentDeliveryId(SESSION)).toBeUndefined();
  const other = rig({ answer: task("outbox:3") });
  other.reader.ask();
  await turn();
  expect(other.shown).toEqual(["text of outbox:3"]);
  expect(other.started).toEqual(["outbox:3"]);
  expect(other.warned).toHaveLength(1);

  keepCurrentDeliveryIn(undefined);
  expect(currentDeliveryId(SESSION)).toBeUndefined();
});
