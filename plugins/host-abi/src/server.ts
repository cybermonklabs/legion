import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer, type Server, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { isDescendantOf } from "./peer-check";
import { getPeerCredentials } from "./peercred";
import type { PeerCredentials } from "./peercred";
import type {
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

/** Extract the fd from a node:net Socket's internal _handle. */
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

  // Per-connection state: peer credentials (from kernel) and bound session.
  const peerCreds = new WeakMap<Socket, PeerCredentials | null>();
  const bindings = new WeakMap<Socket, BoundConnection>();

  function handleConnection(socket: Socket): void {
    // Read peer credentials immediately but do NOT send any response yet.
    // The credential is stored and checked when the client sends
    // its bind message. This avoids a race where the response arrives
    // before the client has a pending resolver.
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
      // Check peer credentials (kernel-verified).
      const creds = peerCreds.get(socket);
      if (creds === null || creds === undefined) {
        respond(socket, {
          ok: false,
          error: "cannot read peer credentials: no socket fd or getsockopt failed",
          code: "UNAUTHORIZED_CALLER",
        });
        return;
      }

      // PID ancestry check: Linux via SO_PEERCRED, macOS via LOCAL_PEERPID.
      // On unsupported platforms getPeerCredentials returns undefined and
      // the connection is refused above.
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

    respond(socket, {
      ok: false,
      error: "message must be a bind or call request",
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
    },
    onMethod(method: string, handler: HostAbiMethodHandler) {
      methods.set(method, handler);
    },
    async stop() {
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
