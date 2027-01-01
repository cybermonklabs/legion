import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import type { LedgerState } from "@legion/envoy-client/delivery-ledger";
import type { HostRecord } from "@legion/envoy-client/host/records";
import { type SavedFollows, savedFollows } from "@legion/envoy-client/host/saved-follows";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { savedLists, takenRemovals } from "@legion/envoy-client/test/harness-invariants";
import {
  createScheduler,
  currentProcess,
  type ProcessFetch,
  type ScheduledProcess,
  type Scheduler,
} from "@legion/envoy-client/test/harness-scheduler";
import {
  createRelayedMail,
  type ListenerModel,
  type RelayedMail,
} from "@legion/envoy-client/test/listener-model";
import { TEST_STREAM_ID } from "@legion/envoy-client/test/subscribe-answer";
import { hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import { ENVOY_PLUGIN_INTERFACE_KEY, envoyPluginInterface } from "@legion/pi-shared/interface";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { resetEnvoySessionsForTests } from "../src/envoy-session";
import type { EnvoyModule } from "./envoy-module";
import {
  createPi,
  followedTopics,
  letPlainTimersRun,
  type PiFixture,
  rowShutdown,
  sessionContext,
  setNatsConnectForTests,
} from "./extension-harness";
import { responseWithRegistration, rowFetch, standInFetch } from "./listener-stand-in";
import { createProcessNats, type ProcessNats, pushTo, type RelayedFrame } from "./process-nats";
import type { SessionContext, TestPi, ToolResult } from "./stand-in-host";

function recordsIn(entries: readonly unknown[]): readonly HostRecord[] {
  return entries.flatMap((entry) => (hostRecordsFromEntry(entry) ?? []) as readonly HostRecord[]);
}

export function savedIn(entries: readonly unknown[]): SavedFollows {
  return savedFollows({ records: recordsIn(entries).map((record) => ({ raw: "", record })) });
}

export function savedListsIn(entries: readonly unknown[]): readonly LedgerState[] {
  return savedLists(recordsIn(entries));
}

export function takenRemovalsIn(entries: readonly unknown[]): readonly string[] {
  return takenRemovals(recordsIn(entries));
}

function writtenLine(event: unknown): object {
  const { message } = event as { readonly message: Readonly<Record<string, unknown>> };
  const { role, ...card } = message;
  return role === "custom" ? { ...card, type: "custom_message" } : { type: "message", message };
}

function relay(
  host: PiHost,
  label: string,
  seq: number,
  storedAt: number,
  frame: Readonly<Record<string, unknown>>
): void {
  const sessionID = host.context.sessionManager.getSessionId();
  const subject = deliverSubject(sessionID);
  const subscription = host.process.nats.subscription(subject);
  if (subscription === undefined) throw new Error(`${host.process.name} has no relay`);
  host.process.mail.send(
    subject,
    {
      data: JSON.stringify({
        event_id: label,
        source_event_id: label,
        issued_at: 1,
        payload_summary: label,
        trace_id: `trace-${label}`,
        ...frame,
      }),
      reply: `_INBOX.${label}`,
      headers: {
        [RelayHeader.subject]: String(frame.topic),
        [RelayHeader.streamSeq]: String(seq),
        [RelayHeader.streamID]: TEST_STREAM_ID,
        [RelayHeader.storedAt]: new Date(storedAt).toISOString(),
      },
    },
    pushTo(subscription)
  );
}

export function dispatchRemoval(
  host: PiHost,
  label: string,
  seq: number,
  storedAt: number,
  topics: readonly string[]
): void {
  const sessionID = host.context.sessionManager.getSessionId();
  const by = { kind: "user", id: "alice" };
  relay(host, label, seq, storedAt, {
    source: "dispatch",
    topic: `notifications.agent.${sessionID}`,
    dedupe_key: `dispatch-${label}`,
    payload: JSON.stringify({
      issue_key: `INFRA-${seq}`,
      type: "subscription.removed",
      actor: by,
      notify: true,
      payload: { session_id: sessionID, by, topics },
    }),
  });
}

export function mail(
  host: PiHost,
  label: string,
  seq: number,
  storedAt: number,
  topic: string
): void {
  relay(host, label, seq, storedAt, {
    source: "github",
    topic,
    dedupe_key: `github.${label}`,
  });
}

export async function act<T>(
  scheduler: Scheduler,
  { process }: PiHost,
  what: string,
  body: () => Promise<T>
): Promise<{ readonly pending: Promise<T> }> {
  const { outcome } = await scheduler.inject(`${process.name}:${what}`, body);
  return { pending: outcome };
}

export async function acted<T>(
  scheduler: Scheduler,
  host: PiHost,
  what: string,
  body: () => Promise<T>
): Promise<T> {
  const { pending } = await act(scheduler, host, what, body);
  return await scheduler.settled(`${host.process.name}'s ${what}`, pending);
}

export async function takeFrame(scheduler: Scheduler, { process }: PiHost): Promise<void> {
  const frame = scheduler
    .choices()
    .find((choice) => choice.kind === "frame" && choice.process === process.name);
  await scheduler.take(frame?.id ?? `no queued frame of ${process.name}`);
}

export async function takeEveryFrame(scheduler: Scheduler, { process }: PiHost): Promise<void> {
  for (;;) {
    const frame = scheduler
      .choices()
      .find((choice) => choice.kind === "frame" && choice.process === process.name);
    if (frame === undefined) return;
    await scheduler.take(frame.id);
  }
}

export async function takeDueTimers(scheduler: Scheduler, process: string): Promise<string[]> {
  const fired: string[] = [];
  for (;;) {
    const due = scheduler
      .choices()
      .find((choice) => choice.kind === "timer" && choice.process === process);
    if (due === undefined) return fired;
    fired.push(due.what);
    await scheduler.take(due.id);
  }
}

const ROUTED_STORES: readonly symbol[] = [
  ENVOY_PLUGIN_INTERFACE_KEY,
  Symbol.for("legion.pi-envoy.envoy-session"),
  Symbol.for("legion.pi-envoy.envoy-session.record-owners"),
  Symbol.for("legion.pi-envoy.envoy-session.main-thread"),
  Symbol.for("legion.pi-envoy.stale-asks-stop.v1"),
  Symbol.for("legion.pi-shared.update-answered-sessions"),
];

type Stores = Map<symbol, unknown>;

type GlobalStores = Record<symbol, unknown>;

interface SimProcess extends ScheduledProcess {
  readonly nats: ProcessNats;
  readonly mail: RelayedMail<RelayedFrame>;
}

export interface PiHost {
  readonly process: SimProcess;
  readonly fixture: PiFixture;
  readonly pi: TestPi;
  readonly context: SessionContext;
  readonly handle: (event: string, payload?: unknown) => Promise<unknown>;
  readonly tool: (
    name: string,
    params: Record<string, unknown>,
    signal?: AbortSignal
  ) => Promise<ToolResult>;
  readonly followed: () => Promise<readonly string[]>;
  readonly session: () => string;
  readonly visit: (sessionID: string, reason: "new" | "resume" | "fork") => Promise<unknown>;
  /** A fork of the whole open session: the new one starts with a copy of its journal. */
  readonly fork: (sessionID: string) => Promise<unknown>;
  readonly shutdown: () => Promise<unknown>;
}

interface PiBoot {
  readonly sessionID: string;
  readonly entries: unknown[];
  readonly controller?: boolean;
  readonly sessionFile?: string;
  /** One context whose session manager answers for the session that is open now, as Oh My Pi's. */
  readonly live?: boolean;
}

export interface SimProcesses {
  readonly scheduler: Scheduler;
  readonly start: (name: string, options?: { readonly offset?: number }) => SimProcess;
  readonly boot: (process: SimProcess, boot: PiBoot) => Promise<PiHost>;
  readonly kill: (process: SimProcess) => void;
}

export async function booted(
  processes: SimProcesses,
  process: SimProcess,
  boot: PiBoot
): Promise<{ readonly host: PiHost; readonly started: Promise<unknown> }> {
  const host = await processes.boot(process, boot);
  const { pending } = await act(processes.scheduler, host, "session_start", () =>
    host.handle("session_start")
  );
  return { host, started: pending };
}

export async function opened(
  processes: SimProcesses,
  process: SimProcess,
  boot: PiBoot
): Promise<PiHost> {
  const { host, started } = await booted(processes, process, boot);
  await processes.scheduler.settled(`${process.name}'s session start`, started);
  return host;
}

export function useSimProcesses(
  listener: ListenerModel,
  entry: EnvoyModule,
  options: { readonly seed: number }
): SimProcesses {
  const scheduler = createScheduler({ seed: options.seed, listener });
  letPlainTimersRun();
  const globals = globalThis as unknown as GlobalStores;
  const outside: Stores = new Map(ROUTED_STORES.map((key) => [key, globals[key]]));
  const simulated = new Map<
    string,
    { readonly process: SimProcess; readonly stores: Stores; readonly fetch: ProcessFetch }
  >();
  const running = () => {
    const process = currentProcess();
    return process === undefined ? undefined : simulated.get(process.name);
  };
  for (const key of ROUTED_STORES) {
    Object.defineProperty(globalThis, key, {
      configurable: true,
      enumerable: false,
      get: () => (running()?.stores ?? outside).get(key),
      set: (value: unknown) => {
        (running()?.stores ?? outside).set(key, value);
      },
    });
  }
  const mail = createRelayedMail<RelayedFrame>();
  const outsideFetch = rowFetch();
  globalThis.fetch = standInFetch((input, init) => {
    const own = running();
    return own === undefined ? outsideFetch(input, init) : own.fetch(input, init);
  });
  setNatsConnectForTests(async (dialing) => {
    const own = running();
    if (own === undefined) throw new Error("a NATS dial outside every simulated process");
    return own.process.nats.connect(dialing);
  });

  rowShutdown(() => {
    scheduler.uninstall();
    for (const key of ROUTED_STORES) delete globals[key];
    for (const { stores } of simulated.values()) {
      for (const key of ROUTED_STORES) globals[key] = stores.get(key);
      resetEnvoySessionsForTests();
    }
    for (const key of ROUTED_STORES) {
      const value = outside.get(key);
      if (value === undefined) delete globals[key];
      else globals[key] = value;
    }
  });

  const start: SimProcesses["start"] = (name, started) => {
    const scheduled = scheduler.start(name, started);
    const process: SimProcess = { ...scheduled, nats: createProcessNats(scheduled, mail), mail };
    simulated.set(name, {
      process,
      stores: new Map(),
      fetch: scheduler.fetchFor(scheduled, async (input, init) =>
        responseWithRegistration(input, init, {})
      ),
    });
    return process;
  };

  const boot: SimProcesses["boot"] = async (
    process,
    { sessionID, entries, controller, sessionFile, live = false }
  ) => {
    const fixture = createPi();
    const transcripts = new Map<string, unknown[]>([[sessionID, [...entries]]]);
    const contexts = new Map<string, SessionContext>();
    let current = sessionID;
    const write = (entry: object): void => {
      const own = transcripts.get(current);
      if (!process.alive() || own === undefined) return;
      const line = {
        id: `line-${current}-${current === sessionID ? entries.length : own.length}`,
        timestamp: new Date().toISOString(),
        ...entry,
      };
      own.push(line);
      if (current === sessionID) entries.push(line);
    };
    const pi: TestPi = {
      ...fixture.pi,
      on: (event, handler) =>
        fixture.pi.on(event, async (data, context) => {
          if ((event as string) === "message_end") write(writtenLine(data));
          return await handler(data, context);
        }),
      appendEntry: (customType, data) => write({ type: "custom", customType, data }),
    };
    const journalOf = (session: string): unknown[] => {
      const own = transcripts.get(session) ?? [];
      transcripts.set(session, own);
      return own;
    };
    const contextOf = (named: string): SessionContext => {
      const session = live ? sessionID : named;
      const known = contexts.get(session);
      if (known !== undefined) return known;
      const own = transcripts.get(session) ?? [];
      transcripts.set(session, own);
      const base = sessionContext(session);
      const made: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getSessionId: () => (live ? current : session),
          getSessionFile: () =>
            (live ? current : session) === sessionID ? sessionFile : undefined,
          getBranch: () => (live ? journalOf(current) : own),
          getEntries: () => (live ? journalOf(current) : own),
        },
        setTimeout: (callback, delayMs) => {
          process.timer(
            () => {
              void callback();
            },
            delayMs,
            { source: "context.setTimeout" }
          );
        },
        setInterval: (callback, intervalMs) => {
          process.timer(callback, intervalMs, { source: "context.setInterval", repeat: true });
        },
      };
      contexts.set(session, made);
      return made;
    };
    await scheduler.settled(
      `${process.name}'s extension load`,
      process.run(() => entry.default(pi as unknown as PiApi))
    );
    if (controller === true) {
      process.run(() => {
        envoyPluginInterface().roleClaim.controllerProcess = true;
      });
    }
    const handle = (event: string, payload: unknown = {}) =>
      process.run(async () => fixture.handlers.get(event)?.(payload, contextOf(current)));
    return {
      process,
      fixture,
      pi,
      context: contextOf(sessionID),
      handle,
      tool: (name, params, signal) =>
        process.run(() => {
          const found = fixture.tools.find((tool) => tool.name === name);
          if (found === undefined) throw new Error(`${process.name} registered no tool ${name}`);
          return found.execute("", params, signal, undefined, contextOf(current));
        }),
      session: () => current,
      followed: () => process.run(() => followedTopics(fixture.tools, contextOf(current))),
      visit: async (session, reason) => {
        await handle("session_before_switch", { reason });
        current = session;
        return await handle("session_switch", { reason });
      },
      fork: async (session) => {
        await handle("session_before_switch", { reason: "fork" });
        transcripts.set(session, [...journalOf(current)]);
        current = session;
        return await handle("session_switch", { reason: "fork" });
      },
      shutdown: () => (process.alive() ? handle("session_shutdown") : Promise.resolve()),
    };
  };

  return { scheduler, start, boot, kill: (process) => scheduler.kill(process) };
}
