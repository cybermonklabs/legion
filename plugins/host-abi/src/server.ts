import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer, type Server, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { isDescendantOf } from "./peer-check";
import type { PeerCredentials } from "./peercred";
import { getPeerCredentials } from "./peercred";
import type {
  HostAbiDisposition,
  HostAbiMethodHandler,
  HostAbiRegistration,
  HostAbiResponse,
} from "./types";
import { HostAbiDeliveryError } from "./types";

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
  const allConnectedSockets = new Set<Socket>();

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

    socket.on("close", () => {
      allConnectedSockets.delete(socket);
      retireSocketBinding(socket);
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
      typeof (msg as Record<string, unknown>).id === "number"
        ? ((msg as Record<string, unknown>).id as number)
        : undefined;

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
      const record = sessions.get(session);
      if (record === undefined) {
        respond(socket, requestId, {
          ok: false,
          error: `session ${JSON.stringify(session)} is not registered`,
          code: "UNKNOWN_SESSION",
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

    respond(socket, requestId, {
      ok: false,
      error: "message must be a bind, call, subscribe, or dispose request",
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
        clearSessionSubscription(registration.session);
        invalidateSessionBindings(registration.session);
        everSubscribed.delete(registration.session);
      }
      sessions.set(registration.session, {
        registration,
        generation: nextGeneration++,
      });
    },
    unregister(session: string) {
      sessions.delete(session);
      clearSessionSubscription(session);
      invalidateSessionBindings(session);
      everSubscribed.delete(session);
    },
    onMethod(method: string, handler: HostAbiMethodHandler) {
      methods.set(method, handler);
    },
    deliver(session: string, id: string, data: unknown): Promise<HostAbiDisposition> {
      const sub = subscribers.get(session);
      if (sub === undefined) {
        const record = sessions.get(session);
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

      const record = sessions.get(session);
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
      sub.write(`${JSON.stringify({ event: { id, attempt, data } })}\n`);
      return promise;
    },
    async stop() {
      for (const sock of allConnectedSockets) {
        retireSocketBinding(sock);
        if (!sock.destroyed) {
          sock.destroy();
        }
      }
      allConnectedSockets.clear();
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

function respond(socket: Socket, requestId: number | undefined, response: HostAbiResponse): void {
  const frame = requestId !== undefined ? { ...response, id: requestId } : response;
  socket.write(`${JSON.stringify(frame)}\n`);
}
