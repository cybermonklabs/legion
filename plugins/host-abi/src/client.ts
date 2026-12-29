import { readFile } from "node:fs/promises";
import { createConnection, type Socket } from "node:net";
import { StringDecoder } from "node:string_decoder";
import type {
  HostAbiDisposition,
  HostAbiEvent,
  HostAbiEventHandler,
  HostAbiLifecycleEvent,
  HostAbiLifecycleHandler,
} from "./types";
import { HOST_ABI_MAJOR, type HostAbiResponse } from "./types";

export interface HostAbiClientOptions {
  readonly socketPath?: string;
  readonly pointerFile?: string;
  readonly major?: number;
}

export class HostAbiConnection {
  private readonly socket: Socket;
  private readonly pending = new Map<
    number,
    {
      resolve: (resp: HostAbiResponse) => void;
      reject: (err: Error) => void;
    }
  >();
  private nextId = 1;
  private buffer = "";
  private closed = false;
  private eventHandler: HostAbiEventHandler | undefined;
  private closeHandler: (() => void) | undefined;
  private lifecycleHandler: HostAbiLifecycleHandler | undefined;

  constructor(socket: Socket) {
    this.socket = socket;
    const decoder = new StringDecoder("utf8");
    socket.on("data", (chunk) => {
      this.buffer += decoder.write(chunk);
      let newline = this.buffer.indexOf("\n");
      while (newline >= 0) {
        const line = this.buffer.slice(0, newline);
        this.buffer = this.buffer.slice(newline + 1);
        if (line.length === 0) {
          newline = this.buffer.indexOf("\n");
          continue;
        }
        let parsed: unknown;
        try {
          parsed = JSON.parse(line);
        } catch {
          this.rejectAllPending(new HostAbiError("invalid JSON from server", "INVALID_REQUEST"));
          newline = this.buffer.indexOf("\n");
          continue;
        }

        if (isEventFrame(parsed)) {
          void this.handleEvent(parsed.event);
          newline = this.buffer.indexOf("\n");
          continue;
        }

        if (isLifecycleFrame(parsed)) {
          this.lifecycleHandler?.(parsed.lifecycle);
          newline = this.buffer.indexOf("\n");
          continue;
        }

        if (typeof parsed !== "object" || parsed === null || !("id" in parsed)) {
          this.rejectAllPending(
            new HostAbiError("server response missing numeric id", "INVALID_REQUEST")
          );
          newline = this.buffer.indexOf("\n");
          continue;
        }
        const resp = parsed as HostAbiResponse & { id?: number };
        if (typeof resp.id !== "number") {
          this.rejectAllPending(
            new HostAbiError("server response missing numeric id", "INVALID_REQUEST")
          );
          newline = this.buffer.indexOf("\n");
          continue;
        }
        const entry = this.pending.get(resp.id);
        if (entry !== undefined) {
          this.pending.delete(resp.id);
          entry.resolve(resp);
        }
        newline = this.buffer.indexOf("\n");
      }
    });
    socket.on("error", () => {
      this.closed = true;
      this.rejectAllPending(new HostAbiError("connection closed", "NOT_CONNECTED"));
    });
    socket.on("close", () => {
      this.closed = true;
      this.rejectAllPending(new HostAbiError("connection closed", "NOT_CONNECTED"));
      this.closeHandler?.();
    });
  }

  private rejectAllPending(err: Error): void {
    for (const entry of this.pending.values()) {
      entry.reject(err);
    }
    this.pending.clear();
  }

  private async handleEvent(event: HostAbiEvent): Promise<void> {
    const handler = this.eventHandler;
    if (handler === undefined) return;
    let disposition: HostAbiDisposition;
    try {
      disposition = await handler(event);
    } catch (err) {
      disposition = {
        id: event.id,
        accepted: false,
        result: err instanceof Error ? err.message : String(err),
      };
    }
    if (disposition.id !== event.id) {
      disposition = {
        id: event.id,
        accepted: false,
        result: `handler returned disposition for ${JSON.stringify(disposition.id)}, expected ${JSON.stringify(event.id)}`,
      };
    }
    if (!this.closed && !this.socket.destroyed) {
      try {
        this.socket.write(
          `${JSON.stringify({ dispose: { id: event.id, attempt: event.attempt, accepted: disposition.accepted, result: disposition.result } })}\n`
        );
      } catch {}
    }
  }

  onEvent(handler: HostAbiEventHandler): void {
    this.eventHandler = handler;
  }

  onClose(handler: () => void): void {
    if (this.closed) {
      queueMicrotask(handler);
      return;
    }
    this.closeHandler = handler;
  }

  onLifecycle(handler: HostAbiLifecycleHandler): void {
    this.lifecycleHandler = handler;
  }

  async watch(session: string, major: number): Promise<{ generation: number | null }> {
    const resp = await this.send({ watch: { session, major } });
    if (!resp.ok) throw new HostAbiError(resp.error, resp.code);
    return resp.result as { generation: number | null };
  }

  private send(msg: Record<string, unknown>): Promise<HostAbiResponse> {
    if (this.closed || this.socket.destroyed) {
      return Promise.reject(new HostAbiError("connection closed", "NOT_CONNECTED"));
    }
    const id = this.nextId++;
    const { promise, resolve, reject } = Promise.withResolvers<HostAbiResponse>();
    this.pending.set(id, { resolve, reject });
    this.socket.write(`${JSON.stringify({ ...msg, id })}\n`);
    return promise;
  }

  async bind(session: string, major: number): Promise<void> {
    const resp = await this.send({ bind: { session, major } });
    if (!resp.ok) throw new HostAbiError(resp.error, resp.code);
  }

  async call(method: string, params?: unknown): Promise<unknown> {
    const resp = await this.send({ call: { method, params } });
    if (!resp.ok) throw new HostAbiError(resp.error, resp.code);
    return resp.result;
  }

  async subscribe(): Promise<void> {
    const resp = await this.send({ subscribe: {} });
    if (!resp.ok) throw new HostAbiError(resp.error, resp.code);
  }

  close(): void {
    if (!this.closed) {
      this.closed = true;
      this.socket.end();
    }
  }
}

interface EventFrame {
  readonly event: HostAbiEvent;
}

function isEventFrame(msg: unknown): msg is EventFrame {
  return (
    typeof msg === "object" &&
    msg !== null &&
    "event" in msg &&
    typeof (msg as EventFrame).event === "object" &&
    (msg as EventFrame).event !== null &&
    typeof (msg as EventFrame).event.id === "string" &&
    typeof (msg as EventFrame).event.attempt === "number"
  );
}

interface LifecycleFrame {
  readonly lifecycle: HostAbiLifecycleEvent;
}

function isLifecycleFrame(msg: unknown): msg is LifecycleFrame {
  return (
    typeof msg === "object" &&
    msg !== null &&
    "lifecycle" in msg &&
    typeof (msg as LifecycleFrame).lifecycle === "object" &&
    (msg as LifecycleFrame).lifecycle !== null &&
    typeof (msg as LifecycleFrame).lifecycle.type === "string" &&
    typeof (msg as LifecycleFrame).lifecycle.generation === "number"
  );
}

export class HostAbiClient {
  private readonly socketPath: string | undefined;
  private readonly pointerFile: string | undefined;
  private readonly major: number;
  private resolvedSocket: string | undefined;

  constructor(options: HostAbiClientOptions) {
    this.socketPath = options.socketPath;
    this.pointerFile = options.pointerFile;
    this.major = options.major ?? HOST_ABI_MAJOR;
  }

  private async resolve(): Promise<string> {
    if (this.resolvedSocket !== undefined) return this.resolvedSocket;
    if (this.socketPath !== undefined) {
      this.resolvedSocket = this.socketPath;
      return this.socketPath;
    }
    if (this.pointerFile !== undefined) {
      const path = (await readFile(this.pointerFile, "utf8")).trim();
      this.resolvedSocket = path;
      return path;
    }
    throw new Error(
      "host-abi: no Envoy plugin is running; the Dispatch or Legion plugin requires @sjawhar/claude-envoy or @sjawhar/codex-envoy"
    );
  }

  async connect(session: string): Promise<HostAbiConnection> {
    const socketPath = await this.resolve();
    const { promise, resolve, reject } = Promise.withResolvers<Socket>();
    const socket = createConnection(socketPath, () => resolve(socket));
    socket.once("error", reject);
    let connected: Socket;
    try {
      connected = await promise;
    } catch (err) {
      this.resolvedSocket = undefined;
      if (err instanceof Error && "code" in err) {
        throw new HostAbiError(
          `connection failed: ${err.message}`,
          "NOT_CONNECTED"
        );
      }
      throw err;
    }
    connected.removeListener("error", reject);
    const conn = new HostAbiConnection(connected);
    try {
      await conn.bind(session, this.major);
    } catch (err) {
      conn.close();
      throw err;
    }
    return conn;
  }

  async call(method: string, session: string, params?: unknown): Promise<unknown> {
    const conn = await this.connect(session);
    try {
      return await conn.call(method, params);
    } finally {
      conn.close();
    }
  }

  async ping(session: string): Promise<boolean> {
    try {
      await this.call("ping", session);
      return true;
    } catch {
      return false;
    }
  }

  async watchSession(
    session: string,
    handler: HostAbiLifecycleHandler,
    signal?: AbortSignal
  ): Promise<{ generation: number | null; connection: HostAbiConnection }> {
    if (signal?.aborted) {
      throw new HostAbiError("watch aborted", "NOT_CONNECTED");
    }

    let aborted = false;
    let sock: Socket | undefined;
    let conn: HostAbiConnection | undefined;
    let connectReject: ((err: Error) => void) | undefined;

    const destroySock = () => {
      if (sock !== undefined && !sock.destroyed) {
        sock.on("error", () => {});
        sock.destroy();
      }
    };

    const onAbort = () => {
      aborted = true;
      if (conn !== undefined) {
        conn.close();
      } else {
        destroySock();
        if (connectReject !== undefined) {
          connectReject(new HostAbiError("watch aborted", "NOT_CONNECTED"));
        }
      }
    };
    signal?.addEventListener("abort", onAbort, { once: true });

    const retireAbort = () => {
      signal?.removeEventListener("abort", onAbort);
    };

    try {
      const socketPath = await this.resolve();
      if (aborted) throw new HostAbiError("watch aborted", "NOT_CONNECTED");

      const { promise, resolve, reject } = Promise.withResolvers<Socket>();
      connectReject = reject;
      sock = createConnection(socketPath);
      const onConnect = () => resolve(sock as Socket);
      const onError = (err: Error) => reject(err);
      const onClose = () =>
        reject(new HostAbiError("socket closed before connect", "NOT_CONNECTED"));
      sock.once("connect", onConnect);
      sock.once("error", onError);
      sock.once("close", onClose);

      let connected: Socket;
      try {
        connected = await promise;
      } finally {
        (sock as Socket).removeListener("connect", onConnect);
        (sock as Socket).removeListener("error", onError);
        (sock as Socket).removeListener("close", onClose);
        connectReject = undefined;
      }
      if (aborted) throw new HostAbiError("watch aborted", "NOT_CONNECTED");

      conn = new HostAbiConnection(connected);

      connected.once("close", retireAbort);
      conn.onLifecycle((event) => {
        if (!aborted) handler(event);
      });

      const result = await conn.watch(session, this.major);
      if (aborted) throw new HostAbiError("watch aborted", "NOT_CONNECTED");

      return { generation: result.generation, connection: conn };
    } catch (err) {
      retireAbort();
      if (conn !== undefined) {
        conn.close();
      } else {
        destroySock();
      }
      throw err;
    }
  }
}

export class HostAbiError extends Error {
  readonly code: string;
  constructor(message: string, code: string) {
    super(message);
    this.name = "HostAbiError";
    this.code = code;
  }
}
