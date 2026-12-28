import type { Subprocess } from "bun";
import { join } from "node:path";
import { onHookClock, processDeadline, spawnWithinAsync } from "./row-clock";

const SCRIPT = join(import.meta.dir, "remove-trees.ts");

type Reply = { readonly error: string | null } | { readonly exited: true };

function startWorker(): Worker {
  const state: { pending: PromiseWithResolvers<Reply> | undefined } = { pending: undefined };
  const child = Bun.spawn([process.execPath, SCRIPT, "--serve"], {
    cwd: import.meta.dir,
    stdin: "ignore",
    stdout: "ignore",
    stderr: "pipe",
    ipc(message: { error: string | null }) {
      state.pending?.resolve(message);
    },
    onExit() {
      state.pending?.resolve({ exited: true });
    },
  });
  return { child, state, stderr: new Response(child.stderr).arrayBuffer() };
}

interface Worker {
  child: Subprocess;
  state: { pending: PromiseWithResolvers<Reply> | undefined };
  stderr: Promise<ArrayBuffer>;
}

export class RemovalWorker {
  private worker: Worker | undefined;

  async remove(directories: readonly string[]): Promise<void> {
    if (directories.length === 0) return;
    // Concurrent hooks retain their independent process and clock.
    if (this.worker?.state.pending !== undefined) return removeEvery(directories);
    if (this.worker && (this.worker.child.exitCode !== null || this.worker.child.signalCode !== null)) {
      this.worker = undefined;
    }
    const wait = {
      part: `the removal of ${directories.join(", ")}`,
      boundMs: Number.POSITIVE_INFINITY,
    };
    const deadline = onHookClock(() => processDeadline(wait));
    const worker = (this.worker ??= startWorker());
    const reply = Promise.withResolvers<Reply>();
    worker.state.pending = reply;
    let killed = false;
    const timer = Number.isFinite(deadline.timeout)
      ? setTimeout(() => {
          killed = true;
          worker.child.kill("SIGKILL");
        }, deadline.timeout)
      : undefined;
    try {
      worker.child.send(directories);
      const result = await reply.promise;
      if (killed || "exited" in result) {
        this.worker = undefined;
        await worker.child.exited;
        const stderr = new Uint8Array(await worker.stderr);
        if (killed) throw deadline.timedOut(stderr);
        const said = new TextDecoder().decode(stderr).trim();
        throw new Error(said === "" ? `${wait.part} exited ${worker.child.exitCode}` : said);
      }
      if (result.error !== null) throw new Error(result.error);
    } finally {
      worker.state.pending = undefined;
      clearTimeout(timer);
    }
  }

  async close(): Promise<void> {
    const worker = this.worker;
    if (worker === undefined) return;
    this.worker = undefined;
    worker.child.kill("SIGKILL");
    await worker.child.exited;
  }
}

export async function removeEvery(directories: readonly string[]): Promise<void> {
  if (directories.length === 0) return;
  const part = `the removal of ${directories.join(", ")}`;
  const removal = await onHookClock(() =>
    spawnWithinAsync(
      { part, boundMs: Number.POSITIVE_INFINITY },
      [process.execPath, SCRIPT, ...directories],
      { cwd: import.meta.dir }
    )
  );
  if (removal.exitCode !== 0) {
    const said = removal.stderr.trim();
    throw new Error(said === "" ? `${part} exited ${removal.exitCode}` : said);
  }
}
