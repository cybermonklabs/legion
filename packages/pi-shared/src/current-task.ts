import { messageFor } from "@legion/envoy-client/errors";

const RETRY_FIRST_MS = 5_000;
const RETRY_MOST_MS = 60_000;
const CONTINUE_FIRST_MS = 30_000;
const CONTINUE_MOST_MS = 600_000;
const UNSEEN_MS = 300_000;

/**
 * What the daemon says the agent should be doing. `task` is the text the agent reads. `started`
 * says that an agent was already seen to have this delivery. `more` says that another task stands
 * behind this message. `kind` is `phase`, or absent, for a task that ends with the agent's report;
 * every other kind ends without one. `wait` is the agent's declared wait, present while it stands.
 */
export interface TaskAnswer {
  readonly state: "task" | "none" | "held" | "unknown";
  readonly deliveryId?: string | undefined;
  readonly task: string;
  readonly started: boolean;
  readonly more?: boolean | undefined;
  readonly kind?: string | undefined;
  readonly wait?: unknown;
}

/** A text to put in front of the agent, and the delivery to name to `seen` once the agent has it. */
export interface TaskText {
  readonly deliveryId: string;
  readonly text: string;
}

/** What one agent program supplies to the reader. */
export interface CurrentTaskHost {
  /** The session that holds the claim, or undefined while the program is on none. */
  readonly session: () => string | undefined;
  /** Asks the daemon. It rejects for no answer, and it must settle: the reader sets no bound. */
  readonly ask: (signal: AbortSignal) => Promise<TaskAnswer>;
  /**
   * Tells the daemon that the agent has this delivery. `not-current` says that the daemon refused
   * it because the agent's task is another one. It rejects where the daemon did not answer.
   */
  readonly reportStarted: (deliveryId: string) => Promise<"recorded" | "not-current">;
  /**
   * A text waits. The program calls `take` at the next moment the agent can read it: at once for an
   * idle agent, and between two tool calls in a running turn.
   */
  readonly show: () => void;
  readonly armTimer: (callback: () => void, delayMs: number) => void;
  readonly log: {
    readonly debug: (message: string, context?: Record<string, unknown>) => void;
    readonly warn: (message: string, context?: Record<string, unknown>) => void;
  };
}

/** The one reader of an agent's current task, which every agent program runs. */
export interface CurrentTaskReader {
  /** At the start of the process, at a wake, and after Envoy reports a lost message. */
  readonly ask: () => void;
  /**
   * Asks once more and gives the text the agent is to read now, or undefined for none. The program
   * shows what it gets, also where it stopped waiting for the answer.
   */
  readonly take: () => Promise<TaskText | undefined>;
  /** The program's proof that the agent has the text, not that a queue took it. */
  readonly seen: (deliveryId: string) => void;
  readonly turnStarted: () => void;
  /** `stopped` is a turn that a person or the daemon ended. */
  readonly turnEnded: (end: "done" | "model-error" | "stopped") => void;
  readonly sessionChanged: () => void;
}

/**
 * Where a program keeps each session's current delivery. A program that shows a task in one process
 * and completes it in another supplies a store that both can reach.
 */
export interface DeliveryStore {
  readonly read: (sessionId: string) => string | undefined;
  readonly write: (sessionId: string, deliveryId: string) => void;
  readonly remove: (sessionId: string) => void;
}

function memoryStore(): DeliveryStore {
  const deliveries = new Map<string, string>();
  return {
    read: (sessionId) => deliveries.get(sessionId),
    write: (sessionId, deliveryId) => {
      deliveries.set(sessionId, deliveryId);
    },
    remove: (sessionId) => {
      deliveries.delete(sessionId);
    },
  };
}

let deliveryStore = memoryStore();

/** Keeps current deliveries in `store` from now on, or in this process's memory for undefined. */
export function keepCurrentDeliveryIn(store: DeliveryStore | undefined): void {
  deliveryStore = store ?? memoryStore();
}

/**
 * The delivery of the task that this session's agent has and reports on, for its completion to
 * name. News, a relaunch note and an operator's message end without a report, so they leave it as
 * it is. It is undefined where none is known or the store cannot be read. It asks nobody and never
 * throws.
 */
export function currentDeliveryId(sessionId: string): string | undefined {
  try {
    return deliveryStore.read(sessionId);
  } catch {
    return undefined;
  }
}

interface Task extends TaskText {
  readonly session: string;
  readonly more: boolean;
  readonly reportsBack: boolean;
}

interface Question {
  readonly session: string;
  readonly abort: AbortController;
  readonly done: ReturnType<typeof Promise.withResolvers<void>>;
  again: boolean;
  taken: boolean;
}

/** Makes the reader of one agent. See `CurrentTaskReader` for when the program calls what. */
export function createCurrentTaskReader(host: CurrentTaskHost): CurrentTaskReader {
  let open: Question | undefined;
  let waiting: Task | undefined;
  let inHand: Task | undefined;
  const given = new Map<string, Task>();
  const had = new Map<string, Set<string>>();
  const reporting = new Set<string>();
  let refusedStart: string | undefined;
  let running = false;
  let readsMore = false;
  let continuing = false;
  let retryMs = RETRY_FIRST_MS;
  let retry = 0;
  let continueMs = CONTINUE_FIRST_MS;
  let continuation = 0;

  const keep = (change: () => void): void => {
    try {
      change();
    } catch (error) {
      host.log.warn("legion: the agent's current delivery could not be kept", {
        error: messageFor(error),
      });
    }
  };

  const hasHad = (session: string, deliveryId: string): boolean =>
    had.get(session)?.has(deliveryId) === true;

  const askLater = (): void => {
    retry += 1;
    const mine = retry;
    host.armTimer(() => {
      if (mine === retry) ask();
    }, retryMs);
    retryMs = Math.min(retryMs * 2, RETRY_MOST_MS);
  };

  const report = async (task: Task, delayMs = RETRY_FIRST_MS): Promise<void> => {
    const { session, deliveryId } = task;
    reporting.add(deliveryId);
    let answer: "recorded" | "not-current";
    try {
      answer = await host.reportStarted(deliveryId);
    } catch (error) {
      host.log.warn(
        "legion: the daemon was not told that the agent has its task; it is told again later",
        {
          deliveryId,
          error: messageFor(error),
        }
      );
      host.armTimer(() => {
        if (host.session() === session) void report(task, Math.min(delayMs * 2, RETRY_MOST_MS));
        else reporting.delete(deliveryId);
      }, delayMs);
      return;
    }
    reporting.delete(deliveryId);
    if (host.session() !== session) return;
    if (answer === "not-current") {
      refusedStart = deliveryId;
      if (currentDeliveryId(session) === deliveryId) keep(() => deliveryStore.remove(session));
    }
    if (answer === "not-current" || task.more) ask();
  };

  const actOnTask = (answer: TaskAnswer, deliveryId: string, session: string): void => {
    const task: Task = {
      session,
      deliveryId,
      text: answer.task,
      more: answer.more === true,
      reportsBack: answer.kind === undefined || answer.kind === "phase",
    };
    const has = hasHad(session, deliveryId);
    if (has && !answer.started && !reporting.has(deliveryId)) {
      if (refusedStart === deliveryId) {
        refusedStart = undefined;
        askLater();
      } else {
        void report({ ...task, more: false });
      }
    } else {
      retryMs = RETRY_FIRST_MS;
    }
    if (inHand?.deliveryId === deliveryId || (has && !continuing)) return;
    if (answer.started && (answer.wait !== undefined || readsMore)) {
      continuing = false;
      if (task.reportsBack) keep(() => deliveryStore.write(session, deliveryId));
      return;
    }
    waiting = task;
  };

  const run = async (question: Question): Promise<void> => {
    let answer: TaskAnswer | undefined;
    do {
      question.again = false;
      try {
        answer = await host.ask(question.abort.signal);
      } catch (error) {
        answer = undefined;
        if (open === question) {
          host.log.debug("legion: the daemon did not say what this agent should be doing", {
            error: messageFor(error),
          });
        }
      }
      if (open !== question) return;
    } while (question.again);
    open = undefined;
    waiting = undefined;
    if (host.session() === question.session) {
      if (answer?.state === "task" && answer.deliveryId !== undefined) {
        actOnTask(answer, answer.deliveryId, question.session);
      } else if (answer?.state === "none") {
        retryMs = RETRY_FIRST_MS;
        continuing = false;
      } else {
        askLater();
      }
    }
    question.done.resolve();
    if (waiting !== undefined && !question.taken) host.show();
  };

  const openQuestion = (session: string): Question => {
    retry += 1;
    open = {
      session,
      abort: new AbortController(),
      done: Promise.withResolvers<void>(),
      again: false,
      taken: false,
    };
    void run(open);
    return open;
  };

  const ask = (): void => {
    const session = host.session();
    if (session === undefined) return;
    if (open === undefined) openQuestion(session);
    else open.again = true;
  };

  const cancelAndAsk = (): void => {
    const cancelled = open;
    open = undefined;
    waiting = undefined;
    retry += 1;
    cancelled?.abort.abort();
    cancelled?.done.resolve();
    ask();
  };

  const watchUnseen = (task: Task): void => {
    host.armTimer(() => {
      if (inHand !== task) return;
      if (running) {
        watchUnseen(task);
        return;
      }
      inHand = undefined;
      host.log.warn(
        "legion: the agent was never seen to have the task it was shown; it is asked about again",
        {
          deliveryId: task.deliveryId,
        }
      );
      ask();
    }, UNSEEN_MS);
  };

  return {
    ask,
    take: async () => {
      const session = host.session();
      if (session === undefined || open?.taken === true) return undefined;
      if (open === undefined && waiting === undefined) return undefined;
      const question = open ?? openQuestion(session);
      question.taken = true;
      await question.done.promise;
      const task = waiting;
      if (task === undefined || open !== undefined) return undefined;
      waiting = undefined;
      inHand = task;
      given.set(task.deliveryId, task);
      watchUnseen(task);
      return { deliveryId: task.deliveryId, text: task.text };
    },
    seen: (deliveryId) => {
      const task = given.get(deliveryId);
      if (task === undefined) return;
      given.delete(deliveryId);
      if (inHand === task) inHand = undefined;
      if (waiting?.deliveryId === deliveryId) waiting = undefined;
      const deliveries = had.get(task.session) ?? new Set();
      had.set(task.session, deliveries.add(deliveryId));
      continuing = false;
      readsMore ||= task.more;
      if (task.reportsBack) keep(() => deliveryStore.write(task.session, deliveryId));
      if (!reporting.has(deliveryId)) void report(task);
    },
    turnStarted: () => {
      running = true;
      continuing = false;
      continuation += 1;
      if (waiting !== undefined && hasHad(waiting.session, waiting.deliveryId)) waiting = undefined;
    },
    turnEnded: (end) => {
      running = false;
      const behind = readsMore;
      readsMore = false;
      if (end === "stopped") {
        cancelAndAsk();
        return;
      }
      if (end === "model-error") {
        continuation += 1;
        const mine = continuation;
        host.armTimer(() => {
          if (mine !== continuation) return;
          continuing = true;
          ask();
        }, continueMs);
        continueMs = Math.min(continueMs * 2, CONTINUE_MOST_MS);
      } else {
        continueMs = CONTINUE_FIRST_MS;
        if (behind) ask();
      }
      if (waiting !== undefined) host.show();
    },
    sessionChanged: () => {
      inHand = undefined;
      given.clear();
      running = false;
      readsMore = false;
      continuing = false;
      continuation += 1;
      cancelAndAsk();
    },
  };
}
