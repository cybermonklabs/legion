import { createHash } from "node:crypto";
import { lstat, mkdir, rm } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../lib/config.ts";
import { type ProxyFailure, reportUsingLedger } from "../../lib/failure-report.ts";
import { openLedger } from "../../lib/ledger.ts";
import { requireCurrentLedger } from "../../lib/lifecycle-location.ts";
import { appendRunReport } from "../../lib/run-report-file.ts";
import { stableRevision } from "../../lib/wake-state.ts";
import type { DispatchRead } from "../dispatch/transport.ts";
import type { WorkItem } from "../registry.ts";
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
import type { GitHubRead } from "./transport.ts";

const budgetMs = 4 * 60_000;

class PacketDeadline extends Error {
  constructor(path: string) {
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

async function reportPacketFailure(config: ProxyConfig, ledgerRef: string, failure: ProxyFailure) {
  try {
    const ledger = openLedger(ledgerRef);
    const records = await ledger.readDays();
    if (records.some((entry) => entry.type === "report" && entry.attempted_key === failure.key))
      return;
    await reportUsingLedger(config, failure, undefined, ledger);
  } catch (error) {
    await appendRunReport({
      type: "packet_report_error",
      owner: config.owner.github,
      failure,
      error: String(error),
    }).catch((journalError: unknown) => console.error(failure.message, String(journalError)));
  }
}

export async function withGitHubPacketReads(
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
    JSON.stringify([1, subject, config.changed_at, stableRevision(work.revision)])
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
    const bind = async () => {
      await selectRevision(directory, key);
      bound = true;
    };
    const deadline = performance.now() + budgetMs;
    let cut: PacketDeadline | undefined;
    const check = (path = work.item) => {
      if (performance.now() >= deadline) cut ??= new PacketDeadline(path);
      if (cut) throw cut;
    };
    const calls = new Map<string, number>();
    const cachePaths = new Map<string, Set<string>>();
    const invalidate = async (path: string) => {
      for (const file of cachePaths.get(path) ?? []) await rm(file, { force: true });
    };
    const replayed: ReplayedRead[] = [];
    const readAt =
      (replay: boolean, send = transport): GitHubRead =>
      async (config, owner, path, accept) => {
        check(path);
        const request = JSON.stringify([owner.toLowerCase(), path, accept]);
        const occurrence = calls.get(request) ?? 0;
        calls.set(request, occurrence + 1);
        const file = join(directory, digest(JSON.stringify([request, occurrence])));
        if (replay) {
          if (!bound) throw new Error("The GitHub packet subject must be verified before replay");
          const files = cachePaths.get(path) ?? new Set<string>();
          files.add(file);
          cachePaths.set(path, files);
          const saved = await readResponse(file);
          if (saved) {
            if (work.kind === "deployments" && mutableDeploymentRead(path))
              replayed.push({ request: [config, owner, path, accept], response: saved });
            return restoreResponse(saved);
          }
        }
        const remaining = Math.max(1, Math.ceil(deadline - performance.now()));
        const limit = Promise.withResolvers<never>();
        const timer = setTimeout(() => {
          cut ??= new PacketDeadline(path);
          limit.reject(cut);
        }, remaining);
        try {
          const response = await Promise.race([
            send(config, owner, path, accept, remaining).then(snapshotResponse),
            limit.promise,
          ]);
          check(path);
          if (response.status >= 400 && response.status !== 404)
            failures.push(`${path} returned HTTP ${response.status}`);
          const ok = response.status >= 200 && response.status < 300;
          if (replay && (ok || (response.status === 404 && path.includes("/contents/"))))
            await saveCheckpoint(file, response);
          return restoreResponse(response);
        } catch (error) {
          check(path);
          failures.push(`${path}: ${error instanceof Error ? error.message : String(error)}`);
          throw error;
        } finally {
          clearTimeout(timer);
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
        recheck: () => verifyReplayedReads(live, replayed),
        check,
        failures,
      });
      if (bound) await rm(directory, { recursive: true });
      return packet;
    } catch (error) {
      if (cut) failures.push(cut.message);
      else {
        failures.push(error instanceof Error ? error.message : String(error));
        if (bound && error instanceof PacketBindingChanged)
          await rm(directory, { recursive: true });
      }
      throw cut ?? error;
    } finally {
      if (failures.length) {
        const message = [...new Set(failures)].join("\n");
        await reportPacketFailure(config, ledgerRef, {
          type: "source_unreadable",
          key: `source_unreadable:github-packet:${key}:${digest(message)}`,
          at: new Date().toISOString(),
          kind: work.kind,
          item: work.item,
          message,
        });
      }
    }
  });
}
