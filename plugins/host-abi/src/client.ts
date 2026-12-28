import { readFile } from "node:fs/promises";
import { createConnection, type Socket } from "node:net";
import { HOST_ABI_MAJOR, type HostAbiResponse } from "./types";

export interface HostAbiClientOptions {
  readonly socketPath?: string;
  readonly pointerFile?: string;
  readonly major?: number;
}

/**
 * A single bound connection to the host-abi server.
 * Each connection is bound to exactly one session at connect time.
 * Callers are verified by kernel SO_PEERCRED -- no PID header needed.
 */
export class HostAbiConnection {
  private readonly socket: Socket;
  private readonly pending: Array<{
    resolve: (resp: HostAbiResponse) => void;
    reject: (err: Error) => void;
  }> = [];
  private buffer = "";
  private closed = false;

  constructor(socket: Socket) {
    this.socket = socket;
    socket.on("data", (chunk) => {
      this.buffer += chunk.toString("utf8");
      let newline: number;
      while ((newline = this.buffer.indexOf("\n")) >= 0) {
        const line = this.buffer.slice(0, newline);
        this.buffer = this.buffer.slice(newline + 1);
        if (line.length === 0) continue;
        const entry = this.pending.shift();
        if (entry === undefined) continue;
        try {
          entry.resolve(JSON.parse(line) as HostAbiResponse);
        } catch (err) {
          entry.reject(
            err instanceof Error ? err : new Error(String(err)),
          );
        }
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
    });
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

  close(): void {
    if (!this.closed) {
      this.closed = true;
      this.socket.end();
    }
  }
}

/**
 * Client factory for the host-abi server. Creates connections that are
 * each bound to a session. The kernel identifies the caller via
 * SO_PEERCRED on the Unix socket -- no PID header is used.
 */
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

  /**
   * Open a connection and bind it to `session`. After this call returns,
   * the connection is ready for `call()` invocations.
   */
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

  /**
   * Convenience: open a connection, make one call, close it.
   */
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
}

export class HostAbiError extends Error {
  readonly code: string;
  constructor(message: string, code: string) {
    super(message);
    this.name = "HostAbiError";
    this.code = code;
  }
}
