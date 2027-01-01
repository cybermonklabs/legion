import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import { type Arrival, createListenerModel } from "@legion/envoy-client/test/listener-model";
import type { EnvoyModule } from "./envoy-module";
import { act, booted, mail, type PiHost, takeEveryFrame, useSimProcesses } from "./process-scope";

export type Arriving = "new" | "resume" | "fork";

export const names =
  (op: Arrival["op"], topic: string, session?: string) =>
  (arrival: Arrival): boolean =>
    arrival.op === op &&
    arrival.topics.includes(topic) &&
    (session === undefined || arrival.session === session);

interface Opening {
  readonly roleTopics?: Readonly<Record<string, readonly string[]>>;
  readonly sessionFile?: string;
  readonly entries?: unknown[];
  readonly before?: (listener: ReturnType<typeof createListenerModel>) => void;
}

/** One process `p1` in session `A`, against the model of the listener. */
export async function switchWorld(
  entry: EnvoyModule,
  A: string,
  { roleTopics, sessionFile, entries = [], before }: Opening = {}
) {
  if (roleTopics !== undefined) process.env.ENVOY_ROLE_TOPICS = JSON.stringify(roleTopics);
  const listener = createListenerModel();
  const processes = useSimProcesses(listener, entry, { seed: 13_157 });
  const { scheduler } = processes;
  before?.(listener);
  const own = processes.start("p1", { offset: 1_000 });
  const { host, started } = await booted(processes, own, {
    sessionID: A,
    entries,
    live: true,
    ...(sessionFile === undefined ? {} : { sessionFile }),
  });
  let acts = 0;

  const clocked = <Result>(what: string, pending: Promise<Result>, name = "p1"): Promise<Result> =>
    scheduler.drive(
      what,
      pending,
      ({ kind, process }) => kind === "advance" || (kind === "timer" && process === name)
    );
  const begin = async <Result>(on: PiHost, what: string, work: () => Promise<Result>) => {
    acts += 1;
    return await act(scheduler, on, `${what}#${acts}`, work);
  };
  const does = async <Result>(on: PiHost, what: string, work: () => Promise<Result>) => {
    const { pending } = await begin(on, what, work);
    return await clocked(what, pending, on.process.name);
  };
  const lapse = async (ms: number, name = "p1"): Promise<void> => {
    const end = scheduler.now() + ms;
    for (;;) {
      await scheduler.settle();
      const choices = scheduler.choices();
      const timer = choices.find(({ kind, process }) => kind === "timer" && process === name);
      if (timer !== undefined) {
        await scheduler.take(timer.id);
        continue;
      }
      const left = end - scheduler.now();
      if (left <= 0) return;
      const next = choices.find(({ kind }) => kind === "advance")?.id.split(":")[1];
      await scheduler.advance(Math.min(left, Number(next ?? left)));
    }
  };
  const go = (on: PiHost, session: string, how: Arriving) => () =>
    how === "fork" ? on.fork(session) : on.visit(session, how);

  await clocked("p1's start", started);
  return {
    A,
    listener,
    processes,
    scheduler,
    host,
    entries,
    clocked,
    does,
    lapse,
    beat: (name?: string) => lapse(DEFAULT_HEARTBEAT_MS + 1_000, name),
    follows: async (topic: string, on: PiHost = host): Promise<boolean> =>
      (await scheduler.settled("the followed topics", on.followed())).includes(topic),
    now: () => own.now(),
    /** The listener hands the open session the post that it stored as `seq` at `storedAt`. */
    post: async (label: string, seq: number, topic: string, storedAt: number): Promise<void> => {
      mail(host, label, seq, storedAt, topic);
      await takeEveryFrame(scheduler, host);
      await scheduler.settle();
    },
    replies: (label: string): readonly string[] =>
      own.nats.published.flatMap(({ subject, data }) =>
        subject === `_INBOX.${label}` ? [String(data)] : []
      ),
    shown: (label: string, on: PiHost = host): number =>
      on.fixture.deliveries.filter((card) => JSON.stringify(card).includes(label)).length,
    mark: (): number => listener.log().length,
    asked: (op: Arrival["op"], topic: string, session: string, since: number): boolean =>
      listener
        .log()
        .some((arrival) => arrival.index >= since && names(op, topic, session)(arrival)),
    opens: (what: string, name: string, params: Record<string, unknown>) =>
      begin(host, what, () => host.tool(name, params)),
    role: (role: string) => does(host, "role", () => host.tool("envoy_role_set", { role })),
    leave: (session: string, how: Arriving) =>
      begin(host, `${how}-${session}`, go(host, session, how)),
    move: (session: string, how: Arriving, on: PiHost = host) =>
      does(on, `${how}-${session}`, go(on, session, how)),
    holder: (role: string) => listener.roleClaim(role)?.holder,
    stops: () => begin(host, "stop", () => host.shutdown()),
    stop: (on: PiHost = host) => does(on, "stop", () => on.shutdown()),
    /** The next process `p2`, which opens `session` from a copy of `journal`. */
    next: async (session: string, journal: readonly unknown[]): Promise<PiHost> => {
      const again = processes.start("p2", { offset: 2_000 });
      const { host: next, started: starting } = await booted(processes, again, {
        sessionID: session,
        entries: [...journal],
        live: true,
      });
      await clocked("p2's start", starting, "p2");
      return next;
    },
  };
}
