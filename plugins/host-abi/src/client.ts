import { readFile } from "node:fs/promises";
import { createConnection, type Socket } from "node:net";
import { StringDecoder } from "node:string_decoder";
import type {
  HostAbiDisposition,
  HostAbiEvent,
  HostAbiEventHandler,
  HostAbiLifecycleEvent,
  HostAbiLifecycleHandler,
  HostAbiRegistrationEvent,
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

  async watchRegistrations(major: number): Promise<void> {
    const resp = await this.send({ watch: { registrations: true, major } });
    if (!resp.ok) throw new HostAbiError(resp.error, resp.code);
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

  async bind(session: string, major: number, generation?: number): Promise<void> {
    const resp = await this.send({ bind: { session, major, generation } });
    if (!resp.ok) throw new HostAbiError(resp.error, resp.code);
  }

  async call(method: string, params?: unknown): Promise<unknown> {
    const resp = await this.send({ call: { method, params } });
    if (!resp.ok) throw new HostAbiError(resp.error, resp.code);
    return resp.result;
  }

  async subscribeOrStandBy(): Promise<boolean> {
    const resp = await this.send({ subscribe: { standby: true } });
    if (!resp.ok) throw new HostAbiError(resp.error, resp.code);
    const result = resp.result;
    if (
      typeof result !== "object" ||
      !result ||
      !("subscribed" in result) ||
      typeof result.subscribed !== "boolean"
    ) {
      throw new HostAbiError("invalid subscription response", "INVALID_REQUEST");
    }
    return result.subscribed;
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

  private async dial(signal?: AbortSignal): Promise<Socket> {
    if (signal?.aborted) {
      throw new HostAbiError("watch aborted", "NOT_CONNECTED");
    }
    const socketPath = await this.resolve();
    if (signal?.aborted) {
      throw new HostAbiError("watch aborted", "NOT_CONNECTED");
    }

    const { promise, resolve, reject } = Promise.withResolvers<Socket>();
    const socket = createConnection(socketPath, () => resolve(socket));
    socket.once("error", reject);

    const onAbort = () => {
      if (!socket.destroyed) {
        socket.on("error", () => {});
        socket.destroy();
      }
      reject(new HostAbiError("watch aborted", "NOT_CONNECTED"));
    };
    signal?.addEventListener("abort", onAbort, { once: true });

    try {
      const connected = await promise;
      connected.removeListener("error", reject);
      return connected;
    } catch (err) {
      if (err instanceof HostAbiError) throw err;
      this.resolvedSocket = undefined;
      if (err instanceof Error && "code" in err) {
        throw new HostAbiError(`connection failed: ${err.message}`, "NOT_CONNECTED");
      }
      throw err;
    } finally {
      signal?.removeEventListener("abort", onAbort);
    }
  }

  async connect(
    session: string,
    generation?: number,
    signal?: AbortSignal
  ): Promise<HostAbiConnection> {
    const connected = await this.dial(signal);
    const conn = new HostAbiConnection(connected);
    const cancel = () => connected.destroy();
    signal?.addEventListener("abort", cancel, { once: true });
    try {
      if (signal?.aborted) throw new HostAbiError("binding aborted", "NOT_CONNECTED");
      await conn.bind(session, this.major, generation);
    } catch (err) {
      conn.close();
      throw err;
    } finally {
      signal?.removeEventListener("abort", cancel);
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
    const { connection, result } = await this.openWatch(
      handler,
      (conn) => conn.watch(session, this.major),
      signal
    );
    return { generation: result.generation, connection };
  }

  async watchRegistrations(
    handler: (event: HostAbiRegistrationEvent) => void,
    signal?: AbortSignal
  ): Promise<HostAbiConnection> {
    const { connection } = await this.openWatch(
      (event) => {
        if ("session" in event && typeof event.session === "string") {
          handler({ ...event, session: event.session });
        }
      },
      (conn) => conn.watchRegistrations(this.major),
      signal
    );
    return connection;
  }

  private async openWatch<Result>(
    handler: HostAbiLifecycleHandler,
    begin: (connection: HostAbiConnection) => Promise<Result>,
    signal?: AbortSignal
  ): Promise<{ connection: HostAbiConnection; result: Result }> {
    const connected = await this.dial(signal);
    const conn = new HostAbiConnection(connected);

    const onAbort = () => conn.close();
    signal?.addEventListener("abort", onAbort, { once: true });
    const retireAbort = () => signal?.removeEventListener("abort", onAbort);
    connected.once("close", retireAbort);

    try {
      conn.onLifecycle((event) => {
        if (!signal?.aborted) handler(event);
      });

      const result = await begin(conn);
      if (signal?.aborted) throw new HostAbiError("watch aborted", "NOT_CONNECTED");

      return { result, connection: conn };
    } catch (err) {
      retireAbort();
      conn.close();
      if (signal?.aborted) {
        throw new HostAbiError("watch aborted", "NOT_CONNECTED");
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
