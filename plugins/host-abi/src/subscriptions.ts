import { setTimeout as pause } from "node:timers/promises";
import { HostAbiClient, type HostAbiConnection, HostAbiError } from "./client";
import type { HostAbiEventHandler, HostAbiRegistrationEvent } from "./types";

export interface HostSession {
  readonly session: string;
  readonly generation: number;
  readonly connection: HostAbiConnection;
  readonly signal: AbortSignal;
  readonly subscribed: boolean;
}

interface Options {
  readonly resolve: () => Promise<string | undefined>;
  readonly dependency: string;
  readonly handler: (session: HostSession) => HostAbiEventHandler;
  readonly ready?: (session: HostSession) => void;
}

export interface HostSubscriptions {
  readonly sessions: ReadonlyMap<string, HostSession>;
  close(): void;
}

export async function followHostSessions(options: Options): Promise<HostSubscriptions> {
  const sessions = new Map<string, HostSession>();
  const registrations = new Map<string, AbortController>();
  const stop = new AbortController();
  function retire(session: string): void {
    const registration = registrations.get(session);
    registrations.delete(session);
    sessions.delete(session);
    registration?.abort();
  }
  function clear(): void {
    for (const id of registrations.keys()) retire(id);
  }
  function close(): void {
    stop.abort();
    clear();
  }
  async function attach(
    client: HostAbiClient,
    event: HostAbiRegistrationEvent,
    signal: AbortSignal,
    first: () => void
  ) {
    const { session, generation } = event;
    let delay = 100;
    while (!signal.aborted) {
      const lifetime = new AbortController();
      const ended = Promise.withResolvers<void>();
      let connection: HostAbiConnection | undefined;
      function disconnect() {
        lifetime.abort();
        if (sessions.get(session)?.connection === connection) sessions.delete(session);
        ended.resolve();
      }
      signal.addEventListener("abort", disconnect, { once: true });
      try {
        connection = await client.connect(session, generation, signal);
        if (signal.aborted) return;
        connection.onClose(disconnect);
        let subscribed = false;
        const lease: HostSession = {
          session,
          generation,
          connection,
          signal: lifetime.signal,
          get subscribed() {
            return subscribed;
          },
        };
        if (event.deliveryMode !== "standalone") {
          connection.onEvent(options.handler(lease));
          connection.onLifecycle((notice) => {
            if (
              notice.type !== "subscribed" ||
              notice.generation !== generation ||
              lifetime.signal.aborted ||
              subscribed
            )
              return;
            subscribed = true;
            if (sessions.get(session) === lease) options.ready?.(lease);
          });
          subscribed = (await connection.subscribeOrStandBy()) || subscribed;
        }
        if (!lifetime.signal.aborted) {
          sessions.set(session, lease);
          if (subscribed || event.deliveryMode === "standalone") options.ready?.(lease);
          first();
          delay = 100;
          await ended.promise;
        }
      } catch (err) {
        if (err instanceof HostAbiError && err.code === "UNKNOWN_SESSION") return;
        if (!signal.aborted && delay === 100)
          console.error(
            `Dispatch could not subscribe to ${options.dependency}`,
            err instanceof HostAbiError ? err.code : "connection failed"
          );
      } finally {
        signal.removeEventListener("abort", disconnect);
        disconnect();
        connection?.close();
      }
      if (signal.aborted) return;
      await pause(delay, undefined, { signal }).catch(() => {});
      delay = Math.min(delay * 2, 2000);
    }
  }
  function update(
    client: HostAbiClient,
    event: HostAbiRegistrationEvent
  ): Promise<void> | undefined {
    if (stop.signal.aborted) return;
    retire(event.session);
    if (event.type === "unregistered") return;
    if (event.type === "major_mismatch") {
      console.error(
        `${options.dependency} rejected the Dispatch plugin: ${event.reason ?? "incompatible host interface"}`
      );
      return;
    }
    const controller = new AbortController();
    registrations.set(event.session, controller);
    const ready = Promise.withResolvers<void>();
    controller.signal.addEventListener("abort", () => ready.resolve(), { once: true });
    void attach(client, event, controller.signal, ready.resolve).then(ready.resolve, ready.reject);
    return ready.promise;
  }
  const started = Promise.withResolvers<void>();
  async function listen() {
    let connected = false;
    let delay = 100;
    while (!stop.signal.aborted) {
      let watch: HostAbiConnection | undefined;
      try {
        const socketPath = await options.resolve();
        if (!socketPath) throw new HostAbiError("socket unavailable", "NOT_CONNECTED");
        const client = new HostAbiClient({ socketPath });
        const ended = Promise.withResolvers<void>();
        let snapshot: Promise<void>[] | undefined = [];
        watch = await client.watchRegistrations((event) => {
          const attached = update(client, event);
          if (attached) snapshot?.push(attached);
        }, stop.signal);
        watch.onClose(ended.resolve);
        const initial = snapshot;
        snapshot = undefined;
        if (!connected) {
          const complete = await Promise.race([
            Promise.all(initial).then(() => true),
            ended.promise.then(() => false),
          ]);
          if (!complete) throw new HostAbiError("watch ended during startup", "NOT_CONNECTED");
        }
        connected = true;
        started.resolve();
        delay = 100;
        await ended.promise;
      } catch (err) {
        if (stop.signal.aborted) return;
        if (err instanceof HostAbiError && err.code !== "NOT_CONNECTED") throw err;
      } finally {
        clear();
        watch?.close();
      }
      if (stop.signal.aborted) return;
      await pause(delay, undefined, { signal: stop.signal }).catch(() => {});
      delay = Math.min(delay * 2, 2000);
    }
  }
  void listen().catch((err: unknown) => {
    close();
    started.reject(err);
    console.error(
      `Dispatch could not watch ${options.dependency}`,
      err instanceof HostAbiError ? err.message : "connection failed"
    );
  });
  const limit = setTimeout(() => {
    started.reject(
      new Error(`Dispatch requires ${options.dependency} to be installed and running`)
    );
    close();
  }, 5000);
  try {
    await started.promise;
  } finally {
    clearTimeout(limit);
  }
  return { sessions, close };
}
