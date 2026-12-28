import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer, type Server, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { isDescendantOf } from "./peer-check";
import { getPeerCredentials } from "./peercred";
import type { PeerCredentials } from "./peercred";
import {
  HostAbiDeliveryError,
} from "./types";
import type {
  HostAbiDisposition,
  HostAbiLifecycleEvent,
  HostAbiMethodHandler,
  HostAbiRegistration,
  HostAbiResponse,
} from "./types";

export interface HostAbiServerOptions {
  readonly hostPid: number;
  readonly socketDir?: string;
  readonly pointerFile?: string;
}

export interface HostAbiServer {
  readonly socketPath: string;
  register(registration: HostAbiRegistration): void;
  unregister(session: string): void;
  onMethod(method: string, handler: HostAbiMethodHandler): void;
  deliver(session: string, id: string, data: unknown): Promise<HostAbiDisposition>;
  stop(): Promise<void>;
}

interface SessionRecord {
  readonly registration: HostAbiRegistration;
  readonly generation: number;
}

interface BoundConnection {
  readonly peerPid: number;
  readonly session: string;
  readonly major: number;
  readonly generation: number;
}

interface BindRequest {
  readonly bind: {
    readonly session: string;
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
  readonly subscribe: Record<string, never>;
}

interface DisposeRequest {
  readonly dispose: {
    readonly id: string;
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
    typeof (msg as DisposeRequest).dispose.accepted === "boolean"
  );
}

interface WatchRequest {
  readonly watch: {
    readonly session: string;
    readonly major: number;
  };
}

function isWatchRequest(msg: unknown): msg is WatchRequest {
  return (
    typeof msg === "object" &&
    msg !== null &&
    "watch" in msg &&
    typeof (msg as WatchRequest).watch === "object" &&
    (msg as WatchRequest).watch !== null &&
    typeof (msg as WatchRequest).watch.session === "string" &&
    typeof (msg as WatchRequest).watch.major === "number"
  );
}

function socketFd(socket: Socket): number {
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

export async function startHostAbiServer(
  options: HostAbiServerOptions,
): Promise<HostAbiServer> {
  const { hostPid } = options;
  const sessions = new Map<string, SessionRecord>();
  const methods = new Map<string, HostAbiMethodHandler>();
  const ownedDir = options.socketDir === undefined;
  const socketDir =
    options.socketDir ?? (await mkdtemp(join(tmpdir(), "host-abi-")));
  const socketPath = join(socketDir, "host-abi.sock");

  let nextGeneration = 1;
  const peerCreds = new WeakMap<Socket, PeerCredentials | null>();
  const bindings = new WeakMap<Socket, BoundConnection>();
  const watchBindings = new WeakMap<Socket, { session: string; major: number }>();
  const allConnectedSockets = new Set<Socket>();

  const watchers = new Map<string, Set<Socket>>();
  const everSubscribed = new Map<string, number>();
  const subscribers = new Map<string, Socket>();
  const allSubscriberSockets = new Set<Socket>();
  const pendingDeliveries = new Map<
    string,
    {
      session: string;
      socket: Socket;
      resolve: (d: HostAbiDisposition) => void;
      reject: (err: Error) => void;
    }
  >();

  function deliveryKey(session: string, id: string): string {
    return `${session}\0${id}`;
  }

  function rejectPendingForSocket(socket: Socket, session: string): void {
    for (const [key, entry] of pendingDeliveries) {
      if (entry.socket === socket) {
        pendingDeliveries.delete(key);
        entry.reject(
          new HostAbiDeliveryError(
            `subscriber disconnected for session ${session}`,
            "SUBSCRIBER_DISCONNECTED",
          ),
        );
      }
    }
  }

  function clearSessionSubscription(session: string): void {
    const sub = subscribers.get(session);
    if (sub !== undefined) {
      subscribers.delete(session);
      rejectPendingForSocket(sub, session);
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

  function retireSocketWatch(socket: Socket): void {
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

    let buffer = "";
    socket.on("data", (chunk) => {
      buffer += chunk.toString("utf8");
      let newline: number;
      while ((newline = buffer.indexOf("\n")) >= 0) {
        const line = buffer.slice(0, newline);
        buffer = buffer.slice(newline + 1);
        if (line.length === 0) continue;
        void processMessage(socket, line);
      }
    });

    socket.on("close", () => {
      allConnectedSockets.delete(socket);
      allSubscriberSockets.delete(socket);
      const bound = bindings.get(socket);
      if (bound !== undefined) {
        const sub = subscribers.get(bound.session);
        if (sub === socket) {
          subscribers.delete(bound.session);
        }
        rejectPendingForSocket(socket, bound.session);
      }
      retireSocketWatch(socket);
    });
  }

  async function processMessage(
    socket: Socket,
    line: string,
  ): Promise<void> {
    let msg: unknown;
    try {
      msg = JSON.parse(line);
    } catch {
      respond(socket, {
        ok: false,
        error: "invalid JSON",
        code: "INVALID_REQUEST",
      });
      return;
    }

    if (isBindRequest(msg)) {
      const creds = peerCreds.get(socket);
      if (creds === null || creds === undefined) {
        respond(socket, {
          ok: false,
          error: "cannot read peer credentials: no socket fd or getsockopt failed",
          code: "UNAUTHORIZED_CALLER",
        });
        return;
      }

      if (!isDescendantOf(creds.pid, hostPid)) {
        respond(socket, {
          ok: false,
          error: `caller pid ${creds.pid} is not a descendant of host pid ${hostPid}`,
          code: "UNAUTHORIZED_CALLER",
        });
        return;
      }

      const { session, major } = msg.bind;
      const record = sessions.get(session);
      if (record === undefined) {
        respond(socket, {
          ok: false,
          error: `session ${JSON.stringify(session)} is not registered`,
          code: "UNKNOWN_SESSION",
        });
        return;
      }
      if (record.registration.major !== major) {
        respond(socket, {
          ok: false,
          error: `major mismatch: server registered ${record.registration.major}, caller sent ${major}`,
          code: "MAJOR_MISMATCH",
        });
        return;
      }
      bindings.set(socket, { peerPid: creds.pid, session, major, generation: record.generation });
      respond(socket, { ok: true, result: { bound: session } });
      return;
    }

    if (isCallRequest(msg)) {
      const bound = bindings.get(socket);
      if (bound === undefined) {
        respond(socket, {
          ok: false,
          error: "connection not bound to a session; send a bind message first",
          code: "NOT_CONNECTED",
        });
        return;
      }

      const handler = methods.get(msg.call.method);
      if (handler === undefined) {
        respond(socket, {
          ok: false,
          error: `unknown method ${JSON.stringify(msg.call.method)}`,
          code: "INVALID_REQUEST",
        });
        return;
      }

      try {
        const result = await handler(bound.session, msg.call.params);
        respond(socket, { ok: true, result });
      } catch (error) {
        respond(socket, {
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
        respond(socket, {
          ok: false,
          error: "connection not bound to a session; send a bind message first",
          code: "NOT_CONNECTED",
        });
        return;
      }

      const existing = subscribers.get(bound.session);
      if (existing !== undefined && existing !== socket && !existing.destroyed) {
        respond(socket, {
          ok: false,
          error: `session ${JSON.stringify(bound.session)} already has a subscriber`,
          code: "INVALID_REQUEST",
        });
        return;
      }

      if (existing !== undefined && existing !== socket && existing.destroyed) {
        rejectPendingForSocket(existing, bound.session);
      }

      subscribers.set(bound.session, socket);
      allSubscriberSockets.add(socket);
      everSubscribed.set(bound.session, bound.generation);
      respond(socket, { ok: true, result: { subscribed: true } });
      return;
    }

    if (isDisposeRequest(msg)) {
      const bound = bindings.get(socket);
      if (bound === undefined) return;

      const key = deliveryKey(bound.session, msg.dispose.id);
      const entry = pendingDeliveries.get(key);
      if (entry === undefined) return;
      if (entry.socket !== socket) return;
      if (entry.session !== bound.session) return;

      pendingDeliveries.delete(key);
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
        respond(socket, {
          ok: false,
          error: "peer credentials unavailable; connection refused",
          code: "UNAUTHORIZED_CALLER",
        });
        return;
      }

      if (!isDescendantOf(creds.pid, hostPid)) {
        respond(socket, {
          ok: false,
          error: `caller pid ${creds.pid} is not a descendant of host pid ${hostPid}`,
          code: "UNAUTHORIZED_CALLER",
        });
        return;
      }

      const { session, major } = msg.watch;

      const record = sessions.get(session);
      if (record !== undefined && record.registration.major !== major) {
        respond(socket, {
          ok: false,
          error: `major mismatch: server registered ${record.registration.major}, caller sent ${major}`,
          code: "MAJOR_MISMATCH",
        });
        return;
      }

      retireSocketWatch(socket);
      watchBindings.set(socket, { session, major });
      let set = watchers.get(session);
      if (set === undefined) {
        set = new Set();
        watchers.set(session, set);
      }
      set.add(socket);

      const generation = record !== undefined ? record.generation : null;
      respond(socket, { ok: true, result: { generation } });
      return;
    }

    respond(socket, {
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
    await writeFile(options.pointerFile, socketPath, "utf8");
  }

  const server: HostAbiServer = {
    socketPath,
    register(registration: HostAbiRegistration) {
      const existing = sessions.get(registration.session);
      if (existing !== undefined) {
        // Re-registration: clear subscriber tracking for the old generation.
        clearSessionSubscription(registration.session);
        everSubscribed.delete(registration.session);
      }
      const generation = nextGeneration++;
      sessions.set(registration.session, { registration, generation });

      // Push lifecycle to watchers; disconnect watchers with wrong major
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
    },
    unregister(session: string) {
      const record = sessions.get(session);
      const lastGen = record?.generation ?? 0;
      sessions.delete(session);
      clearSessionSubscription(session);
      everSubscribed.delete(session);
      pushLifecycle(session, { type: "unregistered", generation: lastGen });
    },
    onMethod(method: string, handler: HostAbiMethodHandler) {
      methods.set(method, handler);
    },
    deliver(session: string, id: string, data: unknown): Promise<HostAbiDisposition> {
      const sub = subscribers.get(session);
      if (sub === undefined) {
        const record = sessions.get(session);

        if (record !== undefined && record.registration.deliveryMode === "standalone") {
          return Promise.reject(
            new HostAbiDeliveryError(
              `session ${JSON.stringify(session)} is standalone`,
              "STANDALONE",
            ),
          );
        }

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

      const key = deliveryKey(session, id);
      if (pendingDeliveries.has(key)) {
        return Promise.reject(
          new HostAbiDeliveryError(
            `event ${JSON.stringify(id)} is already in flight for session ${JSON.stringify(session)}`,
            "DUPLICATE_DELIVERY",
          ),
        );
      }

      const { promise, resolve, reject } = Promise.withResolvers<HostAbiDisposition>();
      pendingDeliveries.set(key, { session, socket: sub, resolve, reject });
      sub.write(`${JSON.stringify({ event: { id, data } })}\n`);
      return promise;
    },
    async stop() {
      for (const sock of allConnectedSockets) {
        const bound = bindings.get(sock);
        if (bound !== undefined) {
          rejectPendingForSocket(sock, bound.session);
        }
        if (!sock.destroyed) {
          sock.destroy();
        }
      }
      allConnectedSockets.clear();
      watchers.clear();
      everSubscribed.clear();
      subscribers.clear();

      const { promise, resolve } = Promise.withResolvers<void>();
      netServer.close(() => resolve());
      await promise;
      if (ownedDir) {
        await rm(socketDir, { recursive: true, force: true });
      }
    },
  };

  return server;
}

function respond(socket: Socket, response: HostAbiResponse): void {
  socket.write(`${JSON.stringify(response)}\n`);
}
