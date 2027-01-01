import { once } from "node:events";
import { chmodSync, lstatSync, unlinkSync } from "node:fs";
import { createConnection, createServer, type Server, type Socket } from "node:net";
import { dirname, isAbsolute } from "node:path";

/** Every answer carries these five fields and no other: PID 1's reader refuses unknown fields. */
export interface AdmissionStatus {
  readonly turn_running: boolean;
  readonly background_jobs: number;
  readonly earliest_wakeup: number | null;
  readonly mailbox_attached: boolean;
  readonly input_since_close: boolean;
}

// The answer when the actor cannot say whether it is busy. It carries none of the status fields,
// so a reader that needs them cannot take it for idle.
const UNAVAILABLE = `${JSON.stringify({ error: "status_unavailable" })}\n`;

// The longest request line, `status\n`.
const LONGEST_LINE = 7;
const CLIENT_TIMEOUT_MS = 5_000;

export const admissionSocketPath = (): string => process.env.AGENT_ADMISSION_SOCKET ?? "";

export const nativeLeftOut = (): string | undefined =>
  admissionSocketPath() === ""
    ? undefined
    : "turn admission (AGENT_ADMISSION_SOCKET) does not work on Envoy's native path";

export interface AdmissionWatcher {
  readonly closed: () => void;
  readonly opened: () => void;
}

/**
 * Turn admission of one actor. While it is closed, each turn source waits in `admit` or `wait`,
 * and each watcher holds what it owns (the relay's frames) until `open`.
 */
export class AdmissionGate {
  #opening: PromiseWithResolvers<void> | undefined;
  #closedAt: bigint | undefined;
  #waiting = 0;
  #change = 0;
  readonly #watchers: AdmissionWatcher[] = [];

  constructor(private readonly onError: (error: unknown) => void = () => undefined) {}

  get closed(): boolean {
    return this.#opening !== undefined;
  }

  /** When the latest `close` took effect, on `process.hrtime.bigint()`'s clock. */
  get closedAt(): bigint | undefined {
    return this.#closedAt;
  }

  /** Turn starts that wait for `open`. */
  get waiting(): number {
    return this.#waiting;
  }

  watch(watcher: AdmissionWatcher): void {
    this.#watchers.push(watcher);
  }

  /** Closes admission, and returns what puts back the state before it while nothing changed since. */
  close(): () => void {
    const wasOpen = this.#opening === undefined;
    const before = this.#closedAt;
    this.#closedAt = process.hrtime.bigint();
    const change = ++this.#change;
    if (wasOpen) {
      this.#opening = Promise.withResolvers<void>();
      this.#tell((watcher) => watcher.closed());
    }
    return () => {
      if (this.#change !== change) return;
      if (wasOpen) this.open();
      this.#closedAt = before;
    };
  }

  open(): void {
    const opening = this.#opening;
    this.#change += 1;
    if (opening === undefined) return;
    this.#opening = undefined;
    this.#tell((watcher) => watcher.opened());
    opening.resolve();
  }

  async wait(): Promise<void> {
    while (this.#opening !== undefined) await this.#opening.promise;
  }

  /** Starts a turn now if admission is open, or once it opens, counting as waiting meanwhile. */
  async admit<T>(start: () => T | Promise<T>): Promise<T> {
    if (this.#opening !== undefined) {
      this.#waiting += 1;
      try {
        await this.wait();
      } finally {
        this.#waiting -= 1;
      }
    }
    return await start();
  }

  #tell(call: (watcher: AdmissionWatcher) => void): void {
    for (const watcher of this.#watchers) {
      try {
        call(watcher);
      } catch (error) {
        this.onError(error);
      }
    }
  }
}

async function listening(server: Server, path: string): Promise<void> {
  const ready = once(server, "listening");
  server.listen(path);
  await ready;
}

// Whether a process answers on the path: a socket nobody answers on was left by a killed agent.
function answered(path: string): Promise<boolean> {
  const { promise, resolve, reject } = Promise.withResolvers<boolean>();
  const probe = createConnection(path, () => {
    probe.destroy();
    resolve(true);
  });
  probe.once("error", (error: NodeJS.ErrnoException) => {
    probe.destroy();
    if (error.code === "ECONNREFUSED" || error.code === "ENOENT") resolve(false);
    else reject(error);
  });
  return promise;
}

async function listen(server: Server, path: string): Promise<void> {
  try {
    await listening(server, path);
    return;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "EADDRINUSE") throw error;
    if (await answered(path)) {
      throw new Error("another process answers on the admission socket", { cause: error });
    }
    if (!lstatSync(path).isSocket()) throw error;
  }
  unlinkSync(path);
  await listening(server, path);
}

/**
 * Serves `status`, `close` and `open` at `path`: one request line, one JSON line back. `close`
 * takes effect before the status is read; when the status cannot be read, the close is undone and
 * the answer is the error. `open` opens whether or not the status can be read.
 */
export async function serveAdmissionSocket(options: {
  readonly path: string;
  readonly gate: AdmissionGate;
  readonly status: () => Promise<AdmissionStatus | undefined>;
  readonly onError: (error: unknown) => void;
}): Promise<() => void> {
  const { path, gate, status, onError } = options;
  if (!isAbsolute(path)) throw new Error("the admission socket path must be absolute");
  const directory = lstatSync(dirname(path));
  if (!directory.isDirectory() || (directory.mode & 0o077) !== 0) {
    throw new Error("the admission socket requires a private directory");
  }
  let turn = Promise.resolve();
  const answer = async (line: string): Promise<string> => {
    const undo = line === "close\n" ? gate.close() : undefined;
    if (line === "open\n") gate.open();
    let read: AdmissionStatus | undefined;
    try {
      read = await status();
    } catch (error) {
      onError(error);
    }
    if (read !== undefined) return `${JSON.stringify(read)}\n`;
    undo?.();
    return UNAVAILABLE;
  };
  const clients = new Set<Socket>();
  const server = createServer((socket) => {
    clients.add(socket);
    socket.once("close", () => clients.delete(socket));
    socket.on("error", () => socket.destroy());
    socket.setTimeout(CLIENT_TIMEOUT_MS, () => socket.destroy());
    socket.setEncoding("utf8");
    let line = "";
    socket.on("data", (chunk: string) => {
      line += chunk;
      if (line.length > LONGEST_LINE) {
        socket.destroy();
        return;
      }
      if (!line.includes("\n")) return;
      socket.removeAllListeners("data");
      if (line !== "status\n" && line !== "close\n" && line !== "open\n") {
        socket.end();
        return;
      }
      const request = line;
      const answering = turn.then(() => answer(request));
      turn = answering.then(
        () => undefined,
        () => undefined
      );
      void answering.then(
        (body) => socket.end(body),
        (error: unknown) => {
          onError(error);
          socket.end(UNAVAILABLE);
        }
      );
    });
  });
  await listen(server, path);
  const stop = () => {
    server.close();
    for (const socket of clients) socket.destroy();
  };
  server.on("error", onError);
  try {
    chmodSync(path, 0o600);
  } catch (error) {
    stop();
    throw error;
  }
  return stop;
}
