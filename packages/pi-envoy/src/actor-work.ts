import { messageFor } from "@legion/envoy-client/errors";

// Every Envoy instance of an actor shares one process: the top-level session's and one for each
// subagent session, on the main thread or on a worker thread. Each subagent's instance answers
// for its own session here, so the top-level instance can answer for every live session.
const CHANNEL = "legion.pi-envoy.actor-work";

/** One session's work, as its host reports it, and when its latest input arrived. */
export interface SessionWork {
  readonly turnRunning: boolean;
  readonly backgroundJobs: number;
  readonly earliestWakeup: string | null;
  /** `process.hrtime.bigint()` of the latest input, in decimal; the clock is the whole process's. */
  readonly inputAt: string | null;
}

/** A roster entry as `pi.agents.list()` gives it. */
export interface RosterAgent {
  readonly id: string;
  readonly kind?: string;
  readonly status?: string;
}

type Message =
  | { readonly kind: "here"; readonly key: string; readonly agent: string | null }
  | { readonly kind: "gone"; readonly key: string }
  | { readonly kind: "roll" }
  | { readonly kind: "ask"; readonly id: string }
  | {
      readonly kind: "work";
      readonly id: string;
      readonly key: string;
      readonly work: SessionWork | null;
    };

function isMessage(data: unknown): data is Message {
  return typeof data === "object" && data !== null && "kind" in data;
}

/**
 * Reports a subagent session's work to the top-level instance until the returned call. `read`
 * answers `null` when the host cannot say, and the top-level answer is then unavailable.
 */
export function joinActorWork(agent: string | undefined, read: () => SessionWork | null): () => void {
  const channel = new BroadcastChannel(CHANNEL);
  channel.unref();
  const key = crypto.randomUUID();
  const here: Message = { kind: "here", key, agent: agent ?? null };
  channel.addEventListener("message", (event) => {
    const message: unknown = event.data;
    if (!isMessage(message)) return;
    if (message.kind === "roll") channel.postMessage(here);
    if (message.kind !== "ask") return;
    let work: SessionWork | null;
    try {
      work = read();
    } catch {
      work = null;
    }
    channel.postMessage({ kind: "work", id: message.id, key, work } satisfies Message);
  });
  channel.postMessage(here);
  return () => {
    channel.postMessage({ kind: "gone", key } satisfies Message);
    channel.close();
  };
}

export interface ActorWorkWatch {
  /**
   * The work of each subagent session, or `undefined` when one that should answer does not answer
   * within the wait, answers that its host cannot say, or an idle subagent in `roster` never
   * reported at all. A subagent the roster shows parked or aborted is not waited for.
   */
  read(roster: readonly RosterAgent[]): Promise<readonly SessionWork[] | undefined>;
  /** How many subagent sessions report now. */
  size(): number;
  close(): void;
}

export function watchActorWork(
  log: (message: string) => void,
  answerMs = 1_500
): ActorWorkWatch {
  const channel = new BroadcastChannel(CHANNEL);
  channel.unref();
  const children = new Map<string, string | null>();
  const asks = new Map<string, (key: string, work: SessionWork | null) => void>();
  channel.addEventListener("message", (event) => {
    const message: unknown = event.data;
    if (!isMessage(message)) return;
    if (message.kind === "here") children.set(message.key, message.agent);
    else if (message.kind === "gone") children.delete(message.key);
    else if (message.kind === "work") asks.get(message.id)?.(message.key, message.work);
  });
  channel.postMessage({ kind: "roll" } satisfies Message);

  const read = async (roster: readonly RosterAgent[]) => {
    const reporting = new Set(children.values());
    const silent = roster.find(
      (agent) => agent.kind === "sub" && agent.status === "idle" && !reporting.has(agent.id)
    );
    if (silent !== undefined) {
      log(`envoy: the idle subagent ${silent.id} has not reported its work`);
      return undefined;
    }
    const gone = new Set(
      roster
        .filter((agent) => agent.status === "parked" || agent.status === "aborted")
        .map((agent) => agent.id)
    );
    const expected = new Set(
      [...children].filter(([, agent]) => agent === null || !gone.has(agent)).map(([key]) => key)
    );
    if (expected.size === 0) return [];
    const id = crypto.randomUUID();
    const works = new Map<string, SessionWork | null>();
    const done = Promise.withResolvers<boolean>();
    asks.set(id, (key, work) => {
      if (!expected.has(key)) return;
      works.set(key, work);
      if (works.size === expected.size) done.resolve(true);
    });
    const late = setTimeout(() => done.resolve(false), answerMs);
    try {
      channel.postMessage({ kind: "ask", id } satisfies Message);
      if (!(await done.promise)) {
        log(`envoy: ${expected.size - works.size} subagent sessions did not report their work`);
        return undefined;
      }
    } catch (error) {
      log(`envoy: subagent sessions could not be asked for their work: ${messageFor(error)}`);
      return undefined;
    } finally {
      clearTimeout(late);
      asks.delete(id);
    }
    const answers = [...works.values()];
    if (answers.some((work) => work === null)) {
      log("envoy: a subagent session's host could not say what work it has");
      return undefined;
    }
    return answers.filter((work): work is SessionWork => work !== null);
  };

  return { read, size: () => children.size, close: () => channel.close() };
}
