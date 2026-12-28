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
}

interface BoundConnection {
  readonly peerPid: number;
  readonly session: string;
  readonly major: number;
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

  const peerCreds = new WeakMap<Socket, PeerCredentials | null>();
  const bindings = new WeakMap<Socket, BoundConnection>();
  const allConnectedSockets = new Set<Socket>();

  // Sessions that have ever had a subscriber. Used to distinguish
  // "truly standalone" (NO_SUBSCRIBER) from "subscriber was here but
  // dropped" (SUBSCRIBER_DISCONNECTED) in deliver().
  const everSubscribed = new Set<string>();
  const subscribers = new Map<string, Socket>();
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

  function rejectPendingForSession(session: string): void {
    for (const [key, entry] of pendingDeliveries) {
      if (entry.session === session) {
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
      retireSocketBinding(socket);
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
      retireSocketBinding(socket);
      bindings.set(socket, { peerPid: creds.pid, session, major });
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
        rejectPendingForSession(bound.session);
      }

      subscribers.set(bound.session, socket);
      everSubscribed.add(bound.session);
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

    respond(socket, {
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
      sessions.set(registration.session, { registration });
    },
    unregister(session: string) {
      sessions.delete(session);
      clearSessionSubscription(session);
      everSubscribed.delete(session);
    },
    onMethod(method: string, handler: HostAbiMethodHandler) {
      methods.set(method, handler);
    },
    deliver(session: string, id: string, data: unknown): Promise<HostAbiDisposition> {
      const sub = subscribers.get(session);
      if (sub === undefined) {
        // Distinguish truly standalone (never had a subscriber) from
        // subscriber-was-here-but-dropped. Envoy's gate uses this to
        // decide whether to fall through to TurnDelivery or nak.
        const code = everSubscribed.has(session)
          ? "SUBSCRIBER_DISCONNECTED" as const
          : "NO_SUBSCRIBER" as const;
        const msg = code === "NO_SUBSCRIBER"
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
        retireSocketBinding(sock);
        if (!sock.destroyed) {
          sock.destroy();
        }
      }
      allConnectedSockets.clear();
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
