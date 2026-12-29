import assert from "node:assert/strict";
import { join } from "node:path";
import { watchForRow } from "./host-records-kill-at-the-row";
import type { PiHost } from "./host-records-pi-host";
import { Process, until } from "./host-records-runtime";

interface PiRowWatch {
  readonly host: PiHost;
  readonly words: string;
  readonly pid: number;
  readonly evidence: string;
}

export async function watchForPiRow({
  host,
  words,
  pid,
  evidence,
}: PiRowWatch): Promise<() => Promise<void>> {
  if (host.storage === "file") {
    const file = host.journalFile();
    assert(file !== undefined, "The session has no journal file to watch");
    return watchForRow({ file, words, pid, evidence });
  }
  const path = await host.sqlTranscriptPath();
  const offset = Buffer.byteLength(await host.journal());
  const watcher = new Process(
    [
      process.execPath,
      join(import.meta.dir, "host-records-pi-sql-row-freeze.ts"),
      host.rig.databaseFile,
      path,
      String(offset),
      words,
      String(pid),
    ],
    evidence,
    { PATH: process.env.PATH }
  );
  let ended = false;
  let failed: unknown;
  void watcher.exited.then(
    () => {
      ended = true;
    },
    (error: unknown) => {
      failed = error;
      ended = true;
    }
  );
  const event = (kind: "ready" | "stopped") => {
    const found = watcher.rows.find((row) => row[kind] === true);
    if (found !== undefined) return found;
    if (watcher.child.exitCode !== null || watcher.child.signalCode !== null || ended)
      throw new Error(`The SQL conversation row watcher ended before ${kind}`, {
        cause: failed ?? watcher.observed(),
      });
    return undefined;
  };
  try {
    await until("the watcher of the SQL conversation", () => event("ready"), 60_000, () =>
      watcher.observed()
    );
  } catch (error) {
    await watcher.kill();
    throw error;
  }
  return async () => {
    try {
      await until(
        `process ${pid} to stop at the SQL row of ${words}`,
        () => event("stopped"),
        120_000,
        () => watcher.observed()
      );
      await watcher.settle();
    } catch (error) {
      await watcher.kill();
      throw error;
    }
  };
}
