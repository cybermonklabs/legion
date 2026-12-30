import { AsyncLocalStorage } from "node:async_hooks";
import { createInterestScope, type InterestScope } from "@legion/envoy-client/transport";
import { ENVOY_PLUGIN_INTERFACE_KEY, envoyPluginInterface } from "@legion/pi-shared/interface";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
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
import { installProcessTimers, type TimerOwner } from "./process-timers";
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

export type ProcessFetch = (...request: Parameters<typeof fetch>) => Promise<Response>;

export interface ListenedCall {
  readonly process: string;
  readonly held: string | undefined;
  readonly holdEnd: string | undefined;
}

export interface ProcessListener {
  readonly fetchFor: (process: string) => ProcessFetch;
  readonly kill: (process: string) => void;
  readonly log: () => readonly ListenedCall[];
}

export interface SimProcess extends TimerOwner {
  readonly scope: InterestScope;
  readonly draw: (() => number) | undefined;
  readonly nats: ProcessNats;
  readonly killed: Promise<void>;
  readonly activity: () => number;
  readonly inFlight: () => number;
}

export interface PiProcess {
  readonly process: SimProcess;
  readonly fixture: PiFixture;
  readonly pi: TestPi;
  readonly context: SessionContext;
  readonly handle: (event: string, payload?: unknown) => Promise<unknown>;
  readonly tool: (name: string, params: Record<string, unknown>) => Promise<ToolResult>;
  readonly followed: () => Promise<readonly string[]>;
  readonly shutdown: () => Promise<unknown>;
}

export interface PiBoot {
  readonly sessionID: string;
  readonly entries: unknown[];
  readonly controller?: boolean;
  readonly branch?: readonly unknown[];
}

export interface SimProcesses {
  readonly start: (
    name: string,
    options?: { readonly now?: () => number; readonly draw?: () => number }
  ) => SimProcess;
  readonly boot: (process: SimProcess, boot: PiBoot) => Promise<PiProcess>;
  readonly quiet: (process: SimProcess) => Promise<void>;
  readonly held: (process: SimProcess) => number;
  readonly kill: (process: SimProcess) => Promise<void>;
}

export const processScope = new AsyncLocalStorage<SimProcess>();

function never<T>(): Promise<T> {
  return new Promise<T>(() => undefined);
}

export function useSimProcesses(listener: ProcessListener, entry: ProcessEntry): SimProcesses {
  const globals = globalThis as unknown as GlobalStores;
  const outside: Stores = new Map(ROUTED_STORES.map((key) => [key, globals[key]]));
  const storesOf = new Map<SimProcess, Stores>();
  const stores = (): Stores => {
    const running = processScope.getStore();
    return running === undefined ? outside : (storesOf.get(running) ?? outside);
  };
  for (const key of ROUTED_STORES) {
    Object.defineProperty(globalThis, key, {
      configurable: true,
      enumerable: false,
      get: () => stores().get(key),
      set: (value: unknown) => {
        stores().set(key, value);
      },
    });
  }
  const outsideFetch = rowFetch();
  const fetchOf = new Map<SimProcess, ProcessFetch>();
  globalThis.fetch = standInFetch((input, init) => {
    const running = processScope.getStore();
    const own = running === undefined ? undefined : fetchOf.get(running);
    return own === undefined ? outsideFetch(input, init) : own(input, init);
  });
  setNatsConnectForTests(async (options) => {
    const running = processScope.getStore();
    if (running === undefined) throw new Error("a NATS dial outside every simulated process");
    return running.nats.connect(options);
  });
  entry.setTransportScopeForTests(() => {
    const running = processScope.getStore();
    return running === undefined
      ? undefined
      : { interestScope: running.scope, retryDraw: running.draw };
  });
  const timers = installProcessTimers(() => processScope.getStore());
  const freezers = new Map<SimProcess, () => void>();

  rowShutdown(() => {
    timers.uninstall();
    entry.resetTransportScopeForTests();
    for (const key of ROUTED_STORES) delete globals[key];
    for (const own of storesOf.values()) {
      for (const key of ROUTED_STORES) globals[key] = own.get(key);
      resetEnvoySessionsForTests();
    }
    for (const key of ROUTED_STORES) {
      const value = outside.get(key);
      if (value === undefined) delete globals[key];
      else globals[key] = value;
    }
  });

  const start: SimProcesses["start"] = (name, options = {}) => {
    let alive = true;
    let activity = 0;
    let inFlight = 0;
    const killed = Promise.withResolvers<void>();
    const touched = () => {
      activity += 1;
    };
    const process: SimProcess = {
      name,
      scope: createInterestScope(options.now),
      draw: options.draw,
      nats: createProcessNats(touched),
      killed: killed.promise,
      alive: () => alive,
      run: (body) => {
        if (!alive) throw new Error(`${name} was killed, so nothing of it runs`);
        return processScope.run(process, body);
      },
      touched,
      activity: () => activity,
      inFlight: () => inFlight,
    };
    const interests = listener.fetchFor(name);
    fetchOf.set(process, async (input, init) => {
      if (!alive) return never<Response>();
      inFlight += 1;
      touched();
      try {
        const path = new URL(input instanceof Request ? input.url : String(input)).pathname;
        const response = await (path.startsWith("/v1/interests/")
          ? interests(input, init)
          : responseWithRegistration(input, init, {}));
        return alive ? response : never<Response>();
      } finally {
        inFlight -= 1;
        touched();
      }
    });
    storesOf.set(process, new Map());
    freezers.set(process, () => {
      alive = false;
      killed.resolve();
      timers.freeze(process);
      process.nats.freeze();
      listener.kill(name);
    });
    return process;
  };

  const held: SimProcesses["held"] = (process) =>
    listener
      .log()
      .filter((call) => call.process === process.name && call.held !== undefined)
      .filter((call) => call.holdEnd === undefined).length;

  const quiet: SimProcesses["quiet"] = async (process) => {
    let seen = -1;
    await turnsUntil(
      `${process.name} running nothing but the calls the listener holds`,
      () => {
        const steady = process.activity() === seen && process.inFlight() === held(process);
        seen = process.activity();
        return steady;
      },
      {
        state: () =>
          `${process.inFlight()} calls in flight, ${held(process)} held, ${timers.pending(process)} timers armed`,
      }
    );
  };

  const boot: SimProcesses["boot"] = async (
    process,
    { sessionID, entries, controller, branch }
  ) => {
    const fixture = createPi();
    const pi: TestPi = {
      ...fixture.pi,
      appendEntry: (customType, data) => {
        if (!process.alive()) return;
        process.touched();
        entries.push({ type: "custom", customType, data });
      },
    };
    const base = sessionContext(sessionID);
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getBranch: () => branch ?? entries,
        getEntries: () => entries,
      },
      setTimeout: (callback, delayMs) =>
        base.setTimeout(
          () =>
            process.alive() ? Promise.race([process.run(callback), process.killed]) : undefined,
          delayMs
        ),
    };
    await process.run(() => entry.default(pi as unknown as PiApi));
    if (controller === true) {
      process.run(() => {
        envoyPluginInterface().roleClaim.controllerProcess = true;
      });
    }
    const handle = (event: string, payload: unknown = {}) =>
      process.run(async () => fixture.handlers.get(event)?.(payload, context));
    return {
      process,
      fixture,
      pi,
      context,
      handle,
      tool: (name, params) =>
        process.run(() => {
          const found = fixture.tools.find((tool) => tool.name === name);
          if (found === undefined) throw new Error(`${process.name} registered no tool ${name}`);
          return found.execute("", params, undefined, undefined, context);
        }),
      followed: () => process.run(() => followedTopics(fixture.tools, context)),
      shutdown: () => (process.alive() ? handle("session_shutdown") : Promise.resolve()),
    };
  };

  return {
    start,
    boot,
    quiet,
    held,
    kill: async (process) => {
      await quiet(process);
      freezers.get(process)?.();
    },
  };
}
