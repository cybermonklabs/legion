import { readFile } from "node:fs/promises";
import { createConnection, type Socket } from "node:net";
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
  private readonly pending: Array<{
    resolve: (resp: HostAbiResponse) => void;
    reject: (err: Error) => void;
  }> = [];
  private buffer = "";
  private closed = false;
  private eventHandler: HostAbiEventHandler | undefined;
  private closeHandler: (() => void) | undefined;
  private lifecycleHandler: HostAbiLifecycleHandler | undefined;

  constructor(socket: Socket) {
    this.socket = socket;
    socket.on("data", (chunk) => {
      this.buffer += chunk.toString("utf8");
      let newline: number;
      while ((newline = this.buffer.indexOf("\n")) >= 0) {
        const line = this.buffer.slice(0, newline);
        this.buffer = this.buffer.slice(newline + 1);
        if (line.length === 0) continue;
        let parsed: unknown;
        try {
          parsed = JSON.parse(line);
        } catch {
          const entry = this.pending.shift();
          if (entry !== undefined) {
            entry.reject(new Error("invalid JSON from server"));
          }
          continue;
        }

        if (isEventFrame(parsed)) {
          void this.handleEvent(parsed.event);
          continue;
        }

        if (isLifecycleFrame(parsed)) {
          this.lifecycleHandler?.(parsed.lifecycle);
          newline = this.buffer.indexOf("\n");
          continue;
        }

        const entry = this.pending.shift();
        if (entry === undefined) continue;
        entry.resolve(parsed as HostAbiResponse);
      }
    });
    socket.on("error", (err) => {
      this.closed = true;
      for (const entry of this.pending.splice(0)) {
        entry.reject(err);
      }
    });
    socket.on("close", () => {
      this.closed = true;
      const closeErr = new HostAbiError(
        "connection closed",
        "NOT_CONNECTED",
      );
      for (const entry of this.pending.splice(0)) {
        entry.reject(closeErr);
      }
      this.closeHandler?.();
    });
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
    if (!this.closed) {
      this.socket.write(
        `${JSON.stringify({ dispose: { id: disposition.id, accepted: disposition.accepted, result: disposition.result } })}\n`,
      );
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

  private send(msg: unknown): Promise<HostAbiResponse> {
    if (this.closed) {
      return Promise.reject(
        new HostAbiError("connection closed", "NOT_CONNECTED"),
      );
    }
    const { promise, resolve, reject } =
      Promise.withResolvers<HostAbiResponse>();
    this.pending.push({ resolve, reject });
    this.socket.write(`${JSON.stringify(msg)}\n`);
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
    typeof (msg as EventFrame).event.id === "string"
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
      "host-abi: no Envoy plugin is running; the Dispatch or Legion plugin requires @sjawhar/claude-envoy or @sjawhar/codex-envoy",
    );
  }

  async connect(session: string): Promise<HostAbiConnection> {
    const socketPath = await this.resolve();
    const { promise, resolve, reject } = Promise.withResolvers<Socket>();
    const socket = createConnection(socketPath, () => resolve(socket));
    socket.once("error", reject);
    const connected = await promise;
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

  async call(
    method: string,
    session: string,
    params?: unknown,
  ): Promise<unknown> {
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
    signal?: AbortSignal,
  ): Promise<{ generation: number | null; connection: HostAbiConnection }> {
    if (signal?.aborted) {
      throw new HostAbiError("watch aborted", "NOT_CONNECTED");
    }
    const socketPath = await this.resolve();
    const { promise, resolve, reject } = Promise.withResolvers<Socket>();
    const socket = createConnection(socketPath, () => resolve(socket));
    socket.once("error", reject);
    const connected = await promise;
    connected.removeListener("error", reject);
    const conn = new HostAbiConnection(connected);

    let aborted = false;
    const onAbort = () => {
      aborted = true;
      conn.close();
    };
    signal?.addEventListener("abort", onAbort, { once: true });

    conn.onLifecycle((event) => {
      if (!aborted) handler(event);
    });

    try {
      const result = await conn.watch(session, this.major);
      return { generation: result.generation, connection: conn };
    } catch (err) {
      signal?.removeEventListener("abort", onAbort);
      conn.close();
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
