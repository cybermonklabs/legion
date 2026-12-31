import { rm } from "node:fs/promises";
import { join } from "node:path";
import type { ProxyConfig } from "../../lib/config.ts";
import { requireCurrentLedger } from "../../lib/lifecycle-location.ts";
import { withReadBudget, withWakeDeadline } from "../../lib/wake-deadline.ts";
import type { DispatchRead } from "../dispatch/transport.ts";
import type { WorkItem } from "../registry.ts";
import { packetDigest, packetLocation, withPacketLock } from "./packet-location.ts";
import {
  finishPacketAttempt,
  type ReadObservation,
  recordPacketDiagnostics,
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
import { type GitHubRead, GitHubReadError } from "./transport.ts";

class PacketDeadline extends Error {
  constructor(readonly path: string) {
    super(`GitHub packet read deadline at ${path}. The next attempt will resume the packet.`);
  }
}

export interface PacketReads {
  read: GitHubRead;
  live: GitHubRead;
  decisions(read: DispatchRead): DispatchRead;
  invalidate(path: string, reason?: string): Promise<void>;
  bind(): Promise<void>;
  recheck(): Promise<void>;
  check(): void;
  failures: string[];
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
  const { directory, key } = await packetLocation(work, config, ledgerRef);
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
    const invalidate = async (
      path: string,
      reason = `Unreadable GitHub packet evidence at ${path}`
    ) => {
      await forgetRead(path);
      const read = latestRead.get(path);
      if (read) failed(read, path, reason);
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
        const file = join(directory, packetDigest(read));
        const remember = (location: string) => {
          latestRead.set(location, read);
          if (!replay) return;
          const files = cachePaths.get(location) ?? new Set<string>();
          files.add(file);
          cachePaths.set(location, files);
        };
        remember(path);
        if (replay) {
          if (!bound) throw new Error("The GitHub packet subject must be verified before replay");
          const saved = await readResponse(file);
          if (saved) {
            if (saved.path) remember(saved.path);
            if (work.kind === "deployments" && mutableDeploymentRead(path))
              replayed.push({
                identity: file,
                request: [config, owner, path, accept],
                response: saved,
              });
            return restoreResponse(saved);
          }
        }
        let activePath: (() => string | undefined) | undefined;
        try {
          const response = await withReadBudget(
            remainingGitHubSourceMs(),
            () => (cut ??= new PacketDeadline(activePath?.() ?? path)),
            (remaining) =>
              send(config, owner, path, accept, Math.ceil(remaining), (observe) => {
                activePath = observe;
              }).then(snapshotResponse)
          );
          const ok = response.status >= 200 && response.status < 300;
          const missingContent = response.status === 404 && path.includes("/contents/");
          const observed = response.path ?? path;
          remember(observed);
          if (ok || missingContent) readings.set(read, { read, path: observed });
          else failed(read, observed, `${observed} returned HTTP ${response.status}`);
          check(observed);
          if (replay && (ok || missingContent)) await saveCheckpoint(file, response);
          return restoreResponse(response);
        } catch (error) {
          const observed = error instanceof GitHubReadError ? error.path : (activePath?.() ?? path);
          if (remainingGitHubSourceMs() <= 0) cut ??= new PacketDeadline(observed);
          failed(
            read,
            observed,
            cut
              ? new PacketDeadline(observed).message
              : `${observed}: ${error instanceof Error ? error.message : String(error)}`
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
      const checkCache = bound && prepared;
      const unmapped = await recordPacketDiagnostics(
        readings,
        failures,
        checkCache ? [...cachePaths.keys()] : [],
        invalidate
      );
      if (checkCache && unmapped) {
        for (const path of cachePaths.keys()) await forgetRead(path);
      }
      await finishPacketAttempt(directory, config, ledgerRef, work, readings, {
        bound,
        prepared,
      });
    }
  });
}
