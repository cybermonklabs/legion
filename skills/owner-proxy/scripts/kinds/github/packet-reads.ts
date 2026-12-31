import { createHash } from "node:crypto";
import { lstat, mkdir, rm } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../lib/config.ts";
import { requireCurrentLedger } from "../../lib/lifecycle-location.ts";
import { appendRunReport } from "../../lib/run-report-file.ts";
import { withReadBudget, withWakeDeadline } from "../../lib/wake-deadline.ts";
import { stableRevision } from "../../lib/wake-state.ts";
import type { DispatchRead } from "../dispatch/transport.ts";
import type { WorkItem } from "../registry.ts";
import {
  type ReadObservation,
  recordPacketDiagnostics,
  reportPacketReads,
} from "./packet-read-notices.ts";
import {
  mutableDeploymentRead,
  PacketBindingChanged,
  type ReplayedRead,
  readResponse,
  restoreResponse,
  saveCheckpoint,
  selectRevision,
  snapshotResponse,
  verifyReplayedReads,
} from "./packet-snapshot.ts";
import { remainingGitHubSourceMs } from "./source-deadline.ts";
import type { GitHubRead } from "./transport.ts";

class PacketDeadline extends Error {
  constructor(readonly path: string) {
    super(`GitHub packet read deadline at ${path}. The next attempt will resume the packet.`);
  }
}

export interface PacketReads {
  read: GitHubRead;
  live: GitHubRead;
  decisions(read: DispatchRead): DispatchRead;
  invalidate(path: string): Promise<void>;
  bind(): Promise<void>;
  recheck(): Promise<void>;
  check(): void;
  failures: string[];
}

const digest = (value: string) => createHash("sha256").update(value).digest("hex");

async function withPacketLock<T>(path: string, prepare: () => Promise<T>): Promise<T> {
  const lock = Bun.spawn(
    ["flock", "--nonblock", "--no-fork", path, "sh", "-c", "printf locked && exec cat >/dev/null"],
    {
      stdin: "pipe",
      stdout: "pipe",
      stderr: "inherit",
    }
  );
  const ready = lock.stdout.getReader();
  try {
    if ((await ready.read()).done)
      throw new Error("Another process is preparing this GitHub packet");
    return await prepare();
  } finally {
    lock.stdin.end();
    ready.releaseLock();
    await lock.exited;
  }
}

export async function withGitHubPacketReads(
  work: WorkItem,
  config: ProxyConfig,
  transport: GitHubRead,
  prepare: (reads: PacketReads) => Promise<string>
): Promise<string> {
  return withWakeDeadline({}, () => readGitHubPacket(work, config, transport, prepare));
}

async function readGitHubPacket(
  work: WorkItem,
  config: ProxyConfig,
  transport: GitHubRead,
  prepare: (reads: PacketReads) => Promise<string>
): Promise<string> {
  const failures: string[] = [];
  if (!config.path || !config.ledger)
    return prepare({
      read: transport,
      live: transport,
      decisions: (read) => read,
      async invalidate() {},
      async bind() {},
      async recheck() {},
      check() {},
      failures,
    });

  const ledgerRef = requireCurrentLedger(config);
  const subject = digest(
    JSON.stringify([
      config.path,
      ledgerRef,
      config.owner.github.toLowerCase(),
      config.owner.email.toLowerCase(),
      work.kind,
      work.project,
      work.item,
    ])
  );
  const key = digest(
    JSON.stringify([2, subject, config.changed_at, stableRevision(work.revision)])
  );
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  const root = join(state, "legion", "owner-proxy", "github-packets");
  await mkdir(root, { recursive: true, mode: 0o700 });
  const stat = await lstat(root);
  if (!stat.isDirectory() || stat.uid !== process.getuid?.() || stat.mode & 0o077)
    throw new Error("Unsafe owner proxy GitHub packet state directory");
  const directory = join(root, subject);
  return withPacketLock(`${directory}.lock`, async () => {
    let bound = false;
    let prepared = false;
    const bind = async () => {
      await selectRevision(directory, key);
      bound = true;
    };
    let cut: PacketDeadline | undefined;
    const check = (path = work.item) => {
      if (remainingGitHubSourceMs() <= 0) cut ??= new PacketDeadline(path);
      if (cut) throw cut;
    };
    const calls = new Map<string, number>();
    const readings = new Map<string, ReadObservation>();
    const latestRead = new Map<string, string>();
    const failed = (read: string, path: string, error: string) => {
      if (!readings.get(read)?.error)
        readings.set(read, { read, path, error, at: new Date().toISOString() });
    };
    const cachePaths = new Map<string, Set<string>>();
    const forgetRead = async (path: string) => {
      for (const file of cachePaths.get(path) ?? []) await rm(file, { force: true });
    };
    const invalidate = async (path: string) => {
      await forgetRead(path);
      const read = latestRead.get(path);
      if (read) failed(read, path, `Unreadable GitHub packet evidence at ${path}`);
    };
    const replayed: ReplayedRead[] = [];
    const readAt =
      (replay: boolean, send = transport): GitHubRead =>
      async (config, owner, path, accept) => {
        check(path);
        const request = JSON.stringify([owner.toLowerCase(), path, accept, replay]);
        const occurrence = calls.get(request) ?? 0;
        calls.set(request, occurrence + 1);
        const read = JSON.stringify([request, occurrence]);
        latestRead.set(path, read);
        const file = join(directory, digest(read));
        if (replay) {
          if (!bound) throw new Error("The GitHub packet subject must be verified before replay");
          const files = cachePaths.get(path) ?? new Set<string>();
          files.add(file);
          cachePaths.set(path, files);
          const saved = await readResponse(file);
          if (saved) {
            if (work.kind === "deployments" && mutableDeploymentRead(path))
              replayed.push({
                identity: file,
                request: [config, owner, path, accept],
                response: saved,
              });
            return restoreResponse(saved);
          }
        }
        try {
          const response = await withReadBudget(
            remainingGitHubSourceMs(),
            () => (cut ??= new PacketDeadline(path)),
            (remaining) =>
              send(config, owner, path, accept, Math.ceil(remaining)).then(snapshotResponse)
          );
          const ok = response.status >= 200 && response.status < 300;
          const missingContent = response.status === 404 && path.includes("/contents/");
          if (ok || missingContent) readings.set(read, { read, path });
          else failed(read, path, `${path} returned HTTP ${response.status}`);
          check(path);
          if (replay && (ok || missingContent)) await saveCheckpoint(file, response);
          return restoreResponse(response);
        } catch (error) {
          if (remainingGitHubSourceMs() <= 0) cut ??= new PacketDeadline(path);
          failed(
            read,
            path,
            cut
              ? new PacketDeadline(path).message
              : `${path}: ${error instanceof Error ? error.message : String(error)}`
          );
          throw cut ?? error;
        }
      };
    try {
      const live = readAt(false);
      const decisions = (read: DispatchRead): DispatchRead => {
        const saved = readAt(true, async (config, _owner, path, cut, remaining) =>
          Response.json((await read(config, path, cut, remaining)) ?? null)
        );
        const source = `dispatch:${process.env.DISPATCH_URL ?? ""}`;
        return async (config, path, cut) => (await saved(config, source, path, cut)).json();
      };
      const packet = await prepare({
        read: readAt(true),
        live,
        decisions,
        invalidate,
        bind,
        recheck: () => verifyReplayedReads(live, replayed, { directory, revision: key }),
        check,
        failures,
      });
      prepared = true;
      return packet;
    } catch (error) {
      if (error instanceof PacketBindingChanged) {
        failures.push(error.message);
        if (bound) await rm(directory, { recursive: true });
      } else if (!cut) {
        failures.push(error instanceof Error ? error.message : String(error));
      }
      if (cut && ![...readings.values()].some(({ path, error }) => path === cut?.path && error))
        failures.push(cut.message);
      throw error instanceof PacketBindingChanged ? error : (cut ?? error);
    } finally {
      const failedReads = [...readings.values()].filter(({ error }) => error !== undefined);
      if (bound && prepared && failures.length > 0) {
        const cached = [...cachePaths.keys()].sort((a, b) => b.length - a.length);
        const invalid = new Set<string>();
        for (const message of failures) {
          if (
            failedReads.some(
              ({ error, path }) => message.includes(error ?? "") || (path && message.includes(path))
            )
          )
            continue;
          const path = cached.find((path) => message.includes(path));
          if (path) await invalidate(path);
          else for (const cachedPath of cached) invalid.add(cachedPath);
        }
        for (const path of invalid) await forgetRead(path);
      }
      recordPacketDiagnostics(readings, failures);
      const complete = prepared && [...readings.values()].every(({ error }) => error === undefined);
      if (bound && complete) await rm(directory, { recursive: true });
      await reportPacketReads(
        `${directory}.episodes`,
        config,
        ledgerRef,
        work,
        readings,
        complete
      ).catch((error: unknown) =>
        appendRunReport({
          type: "packet_report_error",
          owner: config.owner.github,
          item: work.item,
          error: String(error),
        }).catch((journalError: unknown) => console.error(String(journalError)))
      );
    }
  });
}
