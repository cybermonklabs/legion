import { mkdir, mkdtemp, readFile, rm, unlink, writeFile } from "node:fs/promises";
import { createServer, type Server, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { isDescendantOf } from "./peer-check";
import type { PeerCredentials } from "./peercred";
import { getPeerCredentials } from "./peercred";
import type {
  HostAbiDisposition,
  HostAbiLifecycleEvent,
  HostAbiMethodHandler,
  HostAbiRegistration,
  HostAbiRegistrationEvent,
  HostAbiResponse,
} from "./types";
import { HOST_ABI_MAJOR, HostAbiDeliveryError } from "./types";

export interface HostAbiServerOptions {
  readonly hostPid: number;
  readonly socketDir?: string;
  readonly pointerFile?: string;
}

export interface HostAbiServer {
  readonly socketPath: string;
  register(registration: HostAbiRegistration): number;
  unregister(session: string): void;
  onMethod(method: string, handler: HostAbiMethodHandler): void;
  deliver(session: string, id: string, data: unknown): Promise<HostAbiDisposition>;
  deliverPrepared(session: string, id: string, prepare: () => unknown): Promise<HostAbiDisposition>;
  stop(): Promise<void>;
}

interface SessionRecord {
  readonly registration: HostAbiRegistration;
  readonly generation: number;
}

interface BoundConnection {
  standby?: boolean;
  readonly peerPid: number;
  readonly session: string;
  readonly major: number;
  readonly generation: number;
}

interface BindRequest {
  readonly bind: {
    readonly session: string;
    readonly generation?: number;
    readonly major: number;
  };
}

interface CallRequest {
  readonly call: {
    readonly method: string;
    readonly params?: unknown;
  };
}

interface SubscribeRequest {
  readonly subscribe: { readonly standby?: boolean };
}

interface DisposeRequest {
  readonly dispose: {
    readonly id: string;
    readonly attempt: number;
    readonly accepted: boolean;
    readonly result?: unknown;
  };
}

function isBindRequest(msg: unknown): msg is BindRequest {
  return (
    typeof msg === "object" &&
    msg !== null &&
    "bind" in msg &&
    typeof (msg as BindRequest).bind === "object" &&
    (msg as BindRequest).bind !== null &&
    typeof (msg as BindRequest).bind.session === "string" &&
    typeof (msg as BindRequest).bind.major === "number"
  );
}

function isCallRequest(msg: unknown): msg is CallRequest {
  return (
    typeof msg === "object" &&
    msg !== null &&
    "call" in msg &&
    typeof (msg as CallRequest).call === "object" &&
    (msg as CallRequest).call !== null &&
    typeof (msg as CallRequest).call.method === "string"
  );
}

function isSubscribeRequest(msg: unknown): msg is SubscribeRequest {
  return (
    typeof msg === "object" &&
    msg !== null &&
    "subscribe" in msg &&
    typeof (msg as SubscribeRequest).subscribe === "object" &&
    (msg as SubscribeRequest).subscribe !== null
  );
}

function isDisposeRequest(msg: unknown): msg is DisposeRequest {
  return (
    typeof msg === "object" &&
    msg !== null &&
    "dispose" in msg &&
    typeof (msg as DisposeRequest).dispose === "object" &&
    (msg as DisposeRequest).dispose !== null &&
    typeof (msg as DisposeRequest).dispose.id === "string" &&
    typeof (msg as DisposeRequest).dispose.attempt === "number" &&
    typeof (msg as DisposeRequest).dispose.accepted === "boolean"
  );
}

interface WatchRequest {
  readonly watch:
    | { readonly session: string; readonly major: number }
    | { readonly registrations: true; readonly major: number };
}

function isWatchRequest(msg: unknown): msg is WatchRequest {
  return (
    typeof msg === "object" &&
    msg !== null &&
    "watch" in msg &&
    typeof msg.watch === "object" &&
    msg.watch !== null &&
    "major" in msg.watch &&
    typeof msg.watch.major === "number" &&
    ("session" in msg.watch
      ? typeof msg.watch.session === "string" && !("registrations" in msg.watch)
      : "registrations" in msg.watch && msg.watch.registrations === true)
  );
}

export function socketFd(socket: Socket): number {
  const sock: unknown = socket;
  if (
    sock !== null &&
    typeof sock === "object" &&
    "_handle" in sock &&
    sock._handle !== null &&
    typeof sock._handle === "object" &&
    "fd" in sock._handle &&
    typeof sock._handle.fd === "number"
  ) {
    return sock._handle.fd;
  }
  return -1;
}

export async function startHostAbiServer(options: HostAbiServerOptions): Promise<HostAbiServer> {
  const { hostPid } = options;
  const sessions = new Map<string, SessionRecord>();
  const methods = new Map<string, HostAbiMethodHandler>();
  const ownedDir = options.socketDir === undefined;
  const socketDir = options.socketDir ?? (await mkdtemp(join(tmpdir(), "host-abi-")));
  const socketPath = join(socketDir, "host-abi.sock");
  let nextGeneration = 1;
  let nextAttempt = 1;
  const peerCreds = new WeakMap<Socket, PeerCredentials | null>();
  const bindings = new WeakMap<Socket, BoundConnection>();
  const watchBindings = new WeakMap<Socket, { session: string; major: number }>();
  const allConnectedSockets = new Set<Socket>();

  const watchers = new Map<string, Set<Socket>>();
  const registrationWatchers = new Set<Socket>();

  const everSubscribed = new Map<string, number>();
  const subscribers = new Map<string, Socket>();
  const pendingDeliveries = new Map<
    number,
    {
      session: string;
      eventId: string;
      socket: Socket;
      generation: number;
      resolve: (d: HostAbiDisposition) => void;
      reject: (err: Error) => void;
    }
  >();

  function hasPendingDelivery(session: string, eventId: string, generation: number): boolean {
    for (const entry of pendingDeliveries.values()) {
      if (
        entry.session === session &&
        entry.eventId === eventId &&
        entry.generation === generation
      ) {
        return true;
      }
    }
    return false;
  }

  function rejectPendingForSession(session: string): void {
    for (const [attempt, entry] of pendingDeliveries) {
      if (entry.session === session) {
        pendingDeliveries.delete(attempt);
        entry.reject(
          new HostAbiDeliveryError(
            `subscriber disconnected for session ${session}`,
            "SUBSCRIBER_DISCONNECTED"
          )
        );
      }
    }
  }

  function clearSessionSubscription(session: string): void {
    const sub = subscribers.get(session);
    if (sub !== undefined) {
      subscribers.delete(session);
      rejectPendingForSession(session);
    }
  }

  function retireSocketBinding(socket: Socket): void {
    const old = bindings.get(socket);
    if (old !== undefined) {
      const sub = subscribers.get(old.session);
      if (sub === socket) {
        clearSessionSubscription(old.session);
        for (const candidate of allConnectedSockets) {
          const bound = bindings.get(candidate);
          if (
            !bound?.standby ||
            candidate.destroyed ||
            bound.session !== old.session ||
            !isBindingLive(bound)
          )
            continue;
          bound.standby = false;
          subscribers.set(bound.session, candidate);
          candidate.write(
            `${JSON.stringify({ lifecycle: { type: "subscribed", generation: bound.generation } })}\n`
          );
          break;
        }
      }
    }
  }

  function isBindingLive(bound: BoundConnection): boolean {
    const record = sessions.get(bound.session);
    return record !== undefined && record.generation === bound.generation;
  }

  function invalidateSessionBindings(session: string): void {
    for (const sock of allConnectedSockets) {
      const bound = bindings.get(sock);
      if (bound !== undefined && bound.session === session) {
        bindings.delete(sock);
      }
    }
  }

  function pushLifecycle(session: string, event: HostAbiLifecycleEvent): void {
    const set = watchers.get(session);
    if (set === undefined) return;
    const frame = `${JSON.stringify({ lifecycle: event })}\n`;
    for (const sock of set) {
      if (!sock.destroyed) {
        sock.write(frame);
      }
    }
  }

  function registrationFrame(record: SessionRecord, type: HostAbiLifecycleEvent["type"]): string {
    const {
      registration: { session, major, deliveryMode },
      generation,
    } = record;
    const lifecycle: HostAbiRegistrationEvent = {
      session,
      generation,
      type: major === HOST_ABI_MAJOR ? type : "major_mismatch",
      ...(major === HOST_ABI_MAJOR
        ? {}
        : { reason: `major mismatch: server registered ${major}, caller sent ${HOST_ABI_MAJOR}` }),
      ...(deliveryMode === undefined ? {} : { deliveryMode }),
    };
    return `${JSON.stringify({ lifecycle })}\n`;
  }

  function announce(record: SessionRecord, type: HostAbiLifecycleEvent["type"]): void {
    if (registrationWatchers.size === 0) return;
    const frame = registrationFrame(record, type);
    for (const socket of registrationWatchers) {
      if (!socket.destroyed) socket.write(frame);
    }
  }

  function retireSocketWatch(socket: Socket): void {
    registrationWatchers.delete(socket);
    const wb = watchBindings.get(socket);
    if (wb !== undefined) {
      const set = watchers.get(wb.session);
      if (set !== undefined) {
        set.delete(socket);
        if (set.size === 0) watchers.delete(wb.session);
      }
      watchBindings.delete(socket);
    }
  }

  function handleConnection(socket: Socket): void {
    allConnectedSockets.add(socket);
    const fd = socketFd(socket);
    if (fd < 0) {
      peerCreds.set(socket, null);
    } else {
      const creds = getPeerCredentials(fd);
      peerCreds.set(socket, creds ?? null);
    }

    const decoder = new StringDecoder("utf8");
    let buffer = "";
    socket.on("data", (chunk) => {
      buffer += decoder.write(chunk);
      let newline = buffer.indexOf("\n");
      while (newline >= 0) {
        const line = buffer.slice(0, newline);
        buffer = buffer.slice(newline + 1);
        if (line.length === 0) {
          newline = buffer.indexOf("\n");
          continue;
        }
        void processMessage(socket, line);
        newline = buffer.indexOf("\n");
      }
    });

    socket.on("error", () => {});

    socket.on("close", () => {
      allConnectedSockets.delete(socket);
      retireSocketBinding(socket);
      retireSocketWatch(socket);
    });
  }

  async function processMessage(socket: Socket, line: string): Promise<void> {
    let msg: unknown;
    try {
      msg = JSON.parse(line);
    } catch {
      respond(socket, undefined, {
        ok: false,
        error: "invalid JSON",
        code: "INVALID_REQUEST",
      });
      return;
    }

    const requestId =
      typeof msg === "object" &&
      msg !== null &&
      "id" in msg &&
      typeof (msg as Record<string, unknown>)["id"] === "number"
        ? ((msg as Record<string, unknown>)["id"] as number)
        : undefined;

    if (registrationWatchers.has(socket) && (isBindRequest(msg) || isWatchRequest(msg))) {
      respond(socket, requestId, {
        ok: false,
        error: "connection already watches registrations",
        code: "INVALID_REQUEST",
      });
      return;
    }

    if (isBindRequest(msg)) {
      const creds = peerCreds.get(socket);
      if (creds === null || creds === undefined) {
        respond(socket, requestId, {
          ok: false,
          error: "cannot read peer credentials: no socket fd or getsockopt failed",
          code: "UNAUTHORIZED_CALLER",
        });
        return;
      }

      if (!isDescendantOf(creds.pid, hostPid)) {
        respond(socket, requestId, {
          ok: false,
          error: `caller pid ${creds.pid} is not a descendant of host pid ${hostPid}`,
          code: "UNAUTHORIZED_CALLER",
        });
        return;
      }

      const { session, major } = msg.bind;

      const wb = watchBindings.get(socket);
      if (wb !== undefined && wb.session !== session) {
        respond(socket, requestId, {
          ok: false,
          error: `socket is watching session ${JSON.stringify(wb.session)}; cannot bind to ${JSON.stringify(session)}`,
          code: "INVALID_REQUEST",
        });
        return;
      }

      const record = sessions.get(session);
      if (record === undefined) {
        respond(socket, requestId, {
          ok: false,
          error: `session ${JSON.stringify(session)} is not registered`,
          code: "UNKNOWN_SESSION",
        });
        return;
      }
      if (msg.bind.generation !== undefined && msg.bind.generation !== record.generation) {
        respond(socket, requestId, {
          ok: false,
          code: "UNKNOWN_SESSION",
          error: "registration has been replaced",
        });
        return;
      }
      if (record.registration.major !== major) {
        respond(socket, requestId, {
          ok: false,
          error: `major mismatch: server registered ${record.registration.major}, caller sent ${major}`,
          code: "MAJOR_MISMATCH",
        });
        return;
      }
      retireSocketBinding(socket);
      bindings.set(socket, {
        peerPid: creds.pid,
        session,
        major,
        generation: record.generation,
      });
      respond(socket, requestId, { ok: true, result: { bound: session } });
      return;
    }

    if (isCallRequest(msg)) {
      const bound = bindings.get(socket);
      if (bound === undefined) {
        respond(socket, requestId, {
          ok: false,
          error: "connection not bound to a session; send a bind message first",
          code: "NOT_CONNECTED",
        });
        return;
      }

      if (!isBindingLive(bound)) {
        respond(socket, requestId, {
          ok: false,
          error: `session ${JSON.stringify(bound.session)} is no longer registered`,
          code: "UNKNOWN_SESSION",
        });
        return;
      }

      const handler = methods.get(msg.call.method);
      if (handler === undefined) {
        respond(socket, requestId, {
          ok: false,
          error: `unknown method ${JSON.stringify(msg.call.method)}`,
          code: "INVALID_REQUEST",
        });
        return;
      }

      try {
        const result = await handler(bound.session, msg.call.params);
        respond(socket, requestId, { ok: true, result });
      } catch (error) {
        respond(socket, requestId, {
          ok: false,
          error: error instanceof Error ? error.message : String(error),
          code: "INVALID_REQUEST",
        });
      }
      return;
    }

    if (isSubscribeRequest(msg)) {
      const bound = bindings.get(socket);
      if (bound === undefined) {
        respond(socket, requestId, {
          ok: false,
          error: "connection not bound to a session; send a bind message first",
          code: "NOT_CONNECTED",
        });
        return;
      }

      if (!isBindingLive(bound)) {
        respond(socket, requestId, {
          ok: false,
          error: `session ${JSON.stringify(bound.session)} is no longer registered`,
          code: "UNKNOWN_SESSION",
        });
        return;
      }

      const existing = subscribers.get(bound.session);
      if (existing !== undefined && existing !== socket && !existing.destroyed) {
        if (msg.subscribe.standby === true) {
          bound.standby = true;
          respond(socket, requestId, { ok: true, result: { subscribed: false } });
          return;
        }
        respond(socket, requestId, {
          ok: false,
          error: `session ${JSON.stringify(bound.session)} already has a subscriber`,
          code: "INVALID_REQUEST",
        });
        return;
      }

      if (existing !== undefined && existing !== socket && existing.destroyed) {
        rejectPendingForSession(bound.session);
      }

      bound.standby = false;
      subscribers.set(bound.session, socket);
      everSubscribed.set(bound.session, bound.generation);
      respond(socket, requestId, { ok: true, result: { subscribed: true } });
      return;
    }

    if (isDisposeRequest(msg)) {
      const entry = pendingDeliveries.get(msg.dispose.attempt);
      if (entry === undefined) return;

      const bound = bindings.get(socket);
      if (bound === undefined) return;
      if (!isBindingLive(bound)) return;
      if (entry.socket !== socket) return;
      if (entry.eventId !== msg.dispose.id) return;

      pendingDeliveries.delete(msg.dispose.attempt);
      entry.resolve({
        id: msg.dispose.id,
        accepted: msg.dispose.accepted,
        result: msg.dispose.result,
      });
      return;
    }

    if (isWatchRequest(msg)) {
      const creds = peerCreds.get(socket);
      if (creds === null || creds === undefined) {
        respond(socket, requestId, {
          ok: false,
          error: "peer credentials unavailable; connection refused",
          code: "UNAUTHORIZED_CALLER",
        });
        return;
      }

      if (!isDescendantOf(creds.pid, hostPid)) {
        respond(socket, requestId, {
          ok: false,
          error: `caller pid ${creds.pid} is not a descendant of host pid ${hostPid}`,
          code: "UNAUTHORIZED_CALLER",
        });
        return;
      }

      if ("registrations" in msg.watch) {
        if (bindings.has(socket) || watchBindings.has(socket)) {
          respond(socket, requestId, {
            ok: false,
            error: "registration watch requires a separate connection",
            code: "INVALID_REQUEST",
          });
          return;
        }
        if (msg.watch.major !== HOST_ABI_MAJOR) {
          respond(socket, requestId, {
            ok: false,
            error: `major mismatch: protocol requires ${HOST_ABI_MAJOR}, caller sent ${msg.watch.major}`,
            code: "MAJOR_MISMATCH",
          });
          return;
        }
        registrationWatchers.add(socket);
        for (const record of sessions.values())
          socket.write(registrationFrame(record, "registered"));
        respond(socket, requestId, { ok: true, result: { watching: true } });
        return;
      }

      const { session, major } = msg.watch;

      const bound = bindings.get(socket);
      if (bound !== undefined && bound.session !== session) {
        respond(socket, requestId, {
          ok: false,
          error: `socket is bound to session ${JSON.stringify(bound.session)}; cannot watch ${JSON.stringify(session)}`,
          code: "INVALID_REQUEST",
        });
        return;
      }

      const existingWatch = watchBindings.get(socket);
      if (existingWatch !== undefined && existingWatch.session !== session) {
        respond(socket, requestId, {
          ok: false,
          error: `socket is already watching session ${JSON.stringify(existingWatch.session)}; cannot watch ${JSON.stringify(session)}`,
          code: "INVALID_REQUEST",
        });
        return;
      }

      const record = sessions.get(session);
      const expectedMajor = record !== undefined ? record.registration.major : HOST_ABI_MAJOR;
      if (major !== expectedMajor) {
        respond(socket, requestId, {
          ok: false,
          error:
            record !== undefined
              ? `major mismatch: server registered ${record.registration.major}, caller sent ${major}`
              : `major mismatch: protocol requires ${HOST_ABI_MAJOR}, caller sent ${major}`,
          code: "MAJOR_MISMATCH",
        });
        return;
      }

      if (existingWatch === undefined) {
        watchBindings.set(socket, { session, major });
        let set = watchers.get(session);
        if (set === undefined) {
          set = new Set();
          watchers.set(session, set);
        }
        set.add(socket);
      }

      const generation = record !== undefined ? record.generation : null;
      respond(socket, requestId, { ok: true, result: { generation } });
      return;
    }

    respond(socket, requestId, {
      ok: false,
      error: "message must be a bind, call, subscribe, dispose, or watch request",
      code: "INVALID_REQUEST",
    });
  }

  const netServer: Server = createServer(handleConnection);

  {
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    netServer.once("error", reject);
    netServer.listen(socketPath, () => {
      netServer.removeListener("error", reject);
      resolve();
    });
    await promise;
  }

  if (options.pointerFile !== undefined) {
    await mkdir(dirname(options.pointerFile), { recursive: true });
    await writeFile(options.pointerFile, socketPath, "utf8");
  }

  const server: HostAbiServer = {
    socketPath,
    register(registration: HostAbiRegistration): number {
      const existing = sessions.get(registration.session);
      if (existing !== undefined) {
        clearSessionSubscription(registration.session);
        invalidateSessionBindings(registration.session);
        everSubscribed.delete(registration.session);
      }
      const generation = nextGeneration++;
      const record = { registration, generation };
      sessions.set(registration.session, record);
      announce(record, existing === undefined ? "registered" : "generation_replaced");

      const set = watchers.get(registration.session);
      if (set !== undefined) {
        const event: HostAbiLifecycleEvent = {
          type: existing !== undefined ? "generation_replaced" : "registered",
          generation,
        };
        for (const sock of set) {
          const wb = watchBindings.get(sock);
          if (wb !== undefined && wb.major !== registration.major) {
            const frame = `${JSON.stringify({
              lifecycle: { type: "major_mismatch", generation },
            })}\n`;
            if (!sock.destroyed) sock.write(frame);
            set.delete(sock);
            watchBindings.delete(sock);
          } else if (!sock.destroyed) {
            sock.write(`${JSON.stringify({ lifecycle: event })}\n`);
          }
        }
        if (set.size === 0) watchers.delete(registration.session);
      }
      return generation;
    },
    unregister(session: string) {
      const record = sessions.get(session);
      const lastGen = record?.generation ?? 0;
      sessions.delete(session);
      clearSessionSubscription(session);
      invalidateSessionBindings(session);
      everSubscribed.delete(session);
      if (record !== undefined) announce(record, "unregistered");
      pushLifecycle(session, { type: "unregistered", generation: lastGen });
    },
    onMethod(method: string, handler: HostAbiMethodHandler) {
      methods.set(method, handler);
    },
    deliver(session: string, id: string, data: unknown): Promise<HostAbiDisposition> {
      return server.deliverPrepared(session, id, () => data);
    },
    deliverPrepared(session, id, prepare) {
      const sub = subscribers.get(session);
      const record = sessions.get(session);
      if (record?.registration.deliveryMode === "standalone") {
        return Promise.reject(
          new HostAbiDeliveryError(`session ${JSON.stringify(session)} is standalone`, "STANDALONE")
        );
      }
      if (sub === undefined || sub.destroyed || !sub.writable) {
        const subscribedGen = everSubscribed.get(session);
        const wasSubscribed =
          record !== undefined &&
          subscribedGen !== undefined &&
          subscribedGen === record.generation;
        const code = wasSubscribed ? "SUBSCRIBER_DISCONNECTED" : "NO_SUBSCRIBER";
        const msg =
          code === "NO_SUBSCRIBER"
            ? `no subscriber for session ${JSON.stringify(session)}`
            : `subscriber disconnected for session ${JSON.stringify(session)}`;
        return Promise.reject(new HostAbiDeliveryError(msg, code));
      }

      if (record === undefined) {
        return Promise.reject(
          new HostAbiDeliveryError(
            `session ${JSON.stringify(session)} is not registered`,
            "NO_SUBSCRIBER"
          )
        );
      }

      if (hasPendingDelivery(session, id, record.generation)) {
        return Promise.reject(
          new HostAbiDeliveryError(
            `event ${JSON.stringify(id)} is already in flight for session ${JSON.stringify(session)}`,
            "DUPLICATE_DELIVERY"
          )
        );
      }

      const attempt = nextAttempt++;
      const { promise, resolve, reject } = Promise.withResolvers<HostAbiDisposition>();
      pendingDeliveries.set(attempt, {
        session,
        eventId: id,
        socket: sub,
        generation: record.generation,
        resolve,
        reject,
      });
      const send = async () => {
        const data = await prepare();
        const frame = `${JSON.stringify({ event: { id, attempt, data } })}\n`;
        if (pendingDeliveries.has(attempt)) sub.write(frame);
      };
      void send().catch((error: unknown) => {
        if (pendingDeliveries.delete(attempt)) reject(error);
      });
      return promise;
    },
    async stop() {
      sessions.clear();
      for (const sock of allConnectedSockets) {
        retireSocketBinding(sock);
        if (!sock.destroyed) {
          sock.destroy();
        }
      }
      allConnectedSockets.clear();
      watchers.clear();
      registrationWatchers.clear();
      everSubscribed.clear();
      subscribers.clear();

      const { promise, resolve } = Promise.withResolvers<void>();
      netServer.close(() => resolve());
      await promise;
      if (options.pointerFile !== undefined) {
        try {
          const current = (await readFile(options.pointerFile, "utf8")).trim();
          if (current === socketPath) {
            await unlink(options.pointerFile);
          }
        } catch {}
      }
      if (ownedDir) {
        await rm(socketDir, { recursive: true, force: true });
      }
    },
  };

  return server;
}

function respond(socket: Socket, requestId: number | undefined, response: HostAbiResponse): void {
  const frame = requestId !== undefined ? { ...response, id: requestId } : response;
  socket.write(`${JSON.stringify(frame)}\n`);
}
