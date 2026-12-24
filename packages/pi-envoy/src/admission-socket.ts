import { once } from "node:events";
import { chmodSync, lstatSync } from "node:fs";
import { createServer, type Socket } from "node:net";
import { dirname, isAbsolute } from "node:path";

export interface AdmissionStatus {
  readonly turn_running: boolean;
  readonly background_jobs: number;
  readonly earliest_wakeup: number | null;
  readonly mailbox_attached: boolean;
}

// The answer when the host cannot say whether the actor is busy. It carries none of the status
// fields, so a reader that needs them cannot take it for idle, and `close` does not close.
export const UNAVAILABLE = `${JSON.stringify({ error: "status_unavailable" })}\n`;

export class AdmissionGate {
  #opening: { readonly promise: Promise<void>; readonly resolve: () => void } | undefined;

  constructor(private readonly onOpen: () => void) {}

  get closed(): boolean {
    return this.#opening !== undefined;
  }

  close(): void {
    this.#opening ??= Promise.withResolvers<void>();
  }

  open(): void {
    const opening = this.#opening;
    if (opening === undefined) return;
    this.#opening = undefined;
    opening.resolve();
    this.onOpen();
  }

  async wait(signal?: AbortSignal): Promise<void> {
    while (this.#opening !== undefined && !signal?.aborted) {
      const { promise } = this.#opening;
      if (signal === undefined) {
        await promise;
        continue;
      }
      const ended = Promise.withResolvers<void>();
      const abort = () => ended.resolve();
      signal.addEventListener("abort", abort, { once: true });
      try {
        await Promise.race([promise, ended.promise]);
      } finally {
        signal.removeEventListener("abort", abort);
      }
    }
  }
}

export async function serveAdmissionSocket(
  path: string,
  admission: AdmissionGate,
  status: () => AdmissionStatus | undefined,
  onError: (error: unknown) => void
): Promise<() => void> {
  if (!isAbsolute(path)) throw new Error("the admission socket path must be absolute");
  const directory = lstatSync(dirname(path));
  if (!directory.isDirectory() || (directory.mode & 0o077) !== 0) {
    throw new Error("the admission socket requires a private directory");
  }
  const clients = new Set<Socket>();
  const server = createServer((socket) => {
    clients.add(socket);
    socket.once("close", () => clients.delete(socket));
    socket.on("error", () => socket.destroy());
    socket.setTimeout(5_000, () => socket.destroy());
    socket.setEncoding("utf8");
    let line = "";
    socket.on("data", (chunk: string) => {
      line += chunk;
      if (line.length > 7) {
        socket.destroy();
        return;
      }
      if (!line.includes("\n")) return;
      socket.removeAllListeners("data");
      const close = line === "close\n";
      const open = line === "open\n";
      if (!close && !open && line !== "status\n") {
        socket.end();
        return;
      }
      if (open) admission.open();
      let snapshot: AdmissionStatus | undefined;
      try {
        snapshot = status();
      } catch (error) {
        onError(error);
      }
      if (snapshot === undefined) {
        socket.end(UNAVAILABLE);
        return;
      }
      if (close) admission.close();
      socket.end(`${JSON.stringify(snapshot)}\n`);
    });
  });
  const listening = once(server, "listening");
  server.listen(path);
  await listening;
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
