import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import {
  createScheduler,
  currentProcess,
  type ProcessFetch,
  type ScheduledProcess,
  type Scheduler,
} from "@legion/envoy-client/test/harness-scheduler";
import type { ListenerModel } from "@legion/envoy-client/test/listener-model";
import { TEST_STREAM_ID } from "@legion/envoy-client/test/subscribe-answer";
import { createInterestScope, type InterestScope } from "@legion/envoy-client/transport";
import { ENVOY_PLUGIN_INTERFACE_KEY, envoyPluginInterface } from "@legion/pi-shared/interface";
import type { PiApi } from "@legion/pi-shared/pi-types";
import type * as EnvoyEntry from "../extensions/envoy";
import { resetEnvoySessionsForTests } from "../src/envoy-session";
import type { EnvoyModule } from "./envoy-module";
import {
  createPi,
  followedTopics,
  type PiFixture,
  rowShutdown,
  sessionContext,
  setNatsConnectForTests,
} from "./extension-harness";
import { responseWithRegistration, rowFetch, standInFetch } from "./listener-stand-in";
import { createProcessNats, type ProcessNats } from "./process-nats";
import type { SessionContext, TestPi, ToolResult } from "./stand-in-host";

export type ProcessEntry = EnvoyModule &
  Pick<typeof EnvoyEntry, "setTransportScopeForTests" | "resetTransportScopeForTests">;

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

export interface SimProcess extends ScheduledProcess {
  readonly scope: InterestScope;
  readonly nats: ProcessNats;
}

export interface PiHost {
  readonly process: SimProcess;
  readonly fixture: PiFixture;
  readonly pi: TestPi;
  readonly context: SessionContext;
  readonly handle: (event: string, payload?: unknown) => Promise<unknown>;
  readonly tool: (name: string, params: Record<string, unknown>) => Promise<ToolResult>;
  readonly followed: () => Promise<readonly string[]>;
  readonly visit: (sessionID: string, reason: "new" | "resume") => Promise<unknown>;
  readonly dispatchRemoval: (issue: string, topic: string) => void;
  readonly reconnect: () => void;
  readonly shutdown: () => Promise<unknown>;
}

export interface PiBoot {
  readonly sessionID: string;
  readonly entries: unknown[];
  readonly controller?: boolean;
  readonly branch?: readonly unknown[];
  readonly sessionFile?: string;
}

export interface SimProcesses {
  readonly scheduler: Scheduler;
  readonly start: (
    name: string,
    options?: { readonly offset?: number; readonly draw?: () => number }
  ) => SimProcess;
  readonly boot: (process: SimProcess, boot: PiBoot) => Promise<PiHost>;
  readonly kill: (process: SimProcess) => void;
}

export function useSimProcesses(
  listener: ListenerModel,
  entry: ProcessEntry,
  options: { readonly seed: number }
): SimProcesses {
  const scheduler = createScheduler({ seed: options.seed, listener });
  const globals = globalThis as unknown as GlobalStores;
  const outside: Stores = new Map(ROUTED_STORES.map((key) => [key, globals[key]]));
  const simulated = new Map<
    string,
    {
      readonly process: SimProcess;
      readonly stores: Stores;
      readonly fetch: ProcessFetch;
      readonly draw: () => number;
    }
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
  entry.setTransportScopeForTests(() => {
    const own = running();
    return own === undefined
      ? undefined
      : { interestScope: own.process.scope, retryDraw: own.draw };
  });

  rowShutdown(() => {
    scheduler.uninstall();
    entry.resetTransportScopeForTests();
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

  const start: SimProcesses["start"] = (name, { offset, draw } = {}) => {
    const scheduled = scheduler.start(name, offset === undefined ? {} : { offset });
    const process: SimProcess = {
      ...scheduled,
      scope: createInterestScope(scheduled.now),
      nats: createProcessNats(scheduled),
    };
    simulated.set(name, {
      process,
      stores: new Map(),
      fetch: scheduler.fetchFor(scheduled, async (input, init) =>
        responseWithRegistration(input, init, {})
      ),
      draw: draw ?? scheduled.random,
    });
    return process;
  };

  const boot: SimProcesses["boot"] = async (
    process,
    { sessionID, entries, controller, branch, sessionFile }
  ) => {
    const fixture = createPi();
    const transcripts = new Map<string, unknown[]>([[sessionID, entries]]);
    const contexts = new Map<string, SessionContext>();
    let current = sessionID;
    let relayed = 0;
    const pi: TestPi = {
      ...fixture.pi,
      appendEntry: (customType, data) => {
        if (process.alive()) transcripts.get(current)?.push({ type: "custom", customType, data });
      },
    };
    const contextOf = (session: string): SessionContext => {
      const known = contexts.get(session);
      if (known !== undefined) return known;
      const own = transcripts.get(session) ?? [];
      transcripts.set(session, own);
      const base = sessionContext(session);
      const made: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getSessionFile: () => (session === sessionID ? sessionFile : undefined),
          getBranch: () => (session === sessionID ? branch : undefined) ?? own,
          getEntries: () => own,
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
      tool: (name, params) =>
        process.run(() => {
          const found = fixture.tools.find((tool) => tool.name === name);
          if (found === undefined) throw new Error(`${process.name} registered no tool ${name}`);
          return found.execute("", params, undefined, undefined, contextOf(current));
        }),
      followed: () => process.run(() => followedTopics(fixture.tools, contextOf(current))),
      visit: (session, reason) => {
        current = session;
        return handle("session_switch", { reason });
      },
      dispatchRemoval: (issue, topic) => {
        const subject = deliverSubject(current);
        const subscription = process.nats.subscription(subject);
        if (subscription === undefined) {
          throw new Error(`${process.name} has no relay subscription on ${subject}`);
        }
        relayed += 1;
        const by = { kind: "user", id: "alice" };
        const agent = `notifications.agent.${current}`;
        subscription.push(
          JSON.stringify({
            event_id: `dispatch-${issue}-${relayed}`,
            source: "dispatch",
            source_event_id: issue,
            topic: agent,
            dedupe_key: `dispatch-${issue}-${relayed}`,
            issued_at: 1,
            payload_summary: `unsubscribed from ${issue}`,
            trace_id: `trace-dispatch-${issue}-${relayed}`,
            payload: JSON.stringify({
              issue_key: issue,
              type: "subscription.removed",
              actor: by,
              notify: true,
              payload: { session_id: current, by, topics: [topic] },
            }),
          }),
          `_INBOX.${process.name}.relay.${relayed}`,
          {
            [RelayHeader.subject]: agent,
            [RelayHeader.streamSeq]: String(relayed),
            [RelayHeader.streamID]: TEST_STREAM_ID,
            [RelayHeader.delivered]: "1",
            [RelayHeader.storedAt]: new Date(process.now()).toISOString(),
          }
        );
      },
      reconnect: () => process.nats.status("reconnect"),
      shutdown: () => (process.alive() ? handle("session_shutdown") : Promise.resolve()),
    };
  };

  return { scheduler, start, boot, kill: (process) => scheduler.kill(process) };
}
