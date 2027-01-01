import { rm } from "node:fs/promises";
import { join } from "node:path";
import type { ProxyConfig } from "../../lib/config.ts";
import {
  JudgeReadHttpAnswer,
  JudgeReadHttpFailure,
  UnreadableJudgeFact,
} from "../../lib/judge-read-failures.ts";
import { requireCurrentLedger } from "../../lib/lifecycle-location.ts";
import { withIndependentWakeDeadline, withWakeDeadline } from "../../lib/wake-deadline.ts";
import type { DispatchRead } from "../dispatch/transport.ts";
import type { WorkItem } from "../registry.ts";
import { packetDigest, packetLocation, withPacketLock } from "./packet-location.ts";
import {
  finishPacketAttempt,
  type ReadObservation,
  recordPacketDiagnostics,
} from "./packet-read-notices.ts";
import { type PacketReadOutcome, settlePacketReads } from "./packet-read-outcomes.ts";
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
import { writeGitHubPackets } from "./packets.ts";
import { observeGitHubBodyFailure } from "./request.ts";
import { remainingGitHubSourceMs, withGitHubReadBudget } from "./source-deadline.ts";
import { type GitHubRead, GitHubReadError } from "./transport.ts";

class PacketDeadline extends Error {
  constructor(readonly path: string) {
    super(`GitHub packet read deadline at ${path}. Work will resume.`);
  }
}

export interface PacketReads {
  read: GitHubRead;
  live: GitHubRead;
  readComparisonOrOrder: GitHubRead;
  confirmApprovedReplacement(): void;
  decisions(read: DispatchRead): DispatchRead;
  invalidate(path: string, reason?: string, answeredWithoutFact?: true): Promise<void>;
  bind(): Promise<void>;
  recheck(): Promise<void>;
  check(): void;
  failures: string[];
}

type PreparedPacket = string | ((unusedReads: readonly string[]) => Promise<string>);
type PreparePacket = (reads: PacketReads) => Promise<PreparedPacket>;

export async function withGitHubPacketReads(
  work: WorkItem,
  config: ProxyConfig,
  transport: GitHubRead,
  prepare: PreparePacket
): Promise<string> {
  return withWakeDeadline({}, () => readGitHubPacket(work, config, transport, prepare));
}

async function readGitHubPacket(
  work: WorkItem,
  config: ProxyConfig,
  transport: GitHubRead,
  prepare: PreparePacket
): Promise<string> {
  const failures: string[] = [];
  if (!config.path || !config.ledger) {
    const packet = await prepare({
      read: transport,
      live: transport,
      readComparisonOrOrder: transport,
      confirmApprovedReplacement() {},
      decisions: (read) => read,
      async invalidate() {},
      async bind() {},
      async recheck() {},
      check() {},
      failures,
    });
    return typeof packet === "string" ? packet : packet([]);
  }

  const ledgerRef = requireCurrentLedger(config);
  const { directory, key } = await packetLocation(work, config, ledgerRef);
  return withPacketLock(`${directory}.lock`, async () => {
    let bound = false;
    let packet: PreparedPacket | undefined;
    let interrupted: { error: unknown } | undefined;
    let answeredWithoutFact: Error | undefined;
    const bind = async () => {
      await selectRevision(directory, key);
      bound = true;
    };
    let cut: PacketDeadline | undefined;
    const check = (path = work.item) => {
      if (remainingGitHubSourceMs() <= 0) cut ??= new PacketDeadline(path);
      if (cut) throw cut;
      if (answeredWithoutFact) throw answeredWithoutFact;
    };
    const calls = new Map<string, number>();
    const readings = new Map<string, ReadObservation>();
    const latestRead = new Map<string, string>();
    const unusedWithReplacement = new Set<string>();
    let approvedReplacement = false;
    const failed = (
      read: string,
      path: string,
      error: string,
      classified?: PacketReadOutcome,
      mayExclude = false
    ) => {
      const previous = readings.get(read);
      if (previous?.error) return;
      const outcome = classified ?? previous?.outcome;
      const message = error.includes(path) ? error : `${path}: ${error}`;
      readings.set(read, { read, path, error: message, outcome, at: new Date().toISOString() });
      if (mayExclude) unusedWithReplacement.add(read);
      else if (outcome?.answeredWithoutFact || outcome?.status === 404 || outcome?.status === 410)
        answeredWithoutFact ??= new Error(message);
    };
    const cachePaths = new Map<string, Set<string>>();
    const forgetRead = async (path: string) => {
      for (const file of cachePaths.get(path) ?? []) await rm(file, { force: true });
    };
    const invalidate = async (
      path: string,
      reason = `Unreadable GitHub packet evidence at ${path}`,
      answered?: true,
      mayExclude = false
    ) => {
      await forgetRead(path);
      const read = latestRead.get(path);
      const known = read && readings.get(read)?.outcome;
      if (read && known)
        failed(
          read,
          path,
          reason,
          answered ? { ...known, answeredWithoutFact: true } : known,
          mayExclude
        );
    };
    const replayed: ReplayedRead[] = [];
    const readAt =
      (replay: boolean, send = transport, comparisonOrOrder = false): GitHubRead =>
      async (config, owner, path, accept) => {
        check(path);
        const source = owner.startsWith("dispatch:") ? "Dispatch" : "GitHub";
        const keyFor = (observed: string) => `${source} ${observed === "/user" ? observed : path}`;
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
        const restore = (response: Response, location: string) =>
          observeGitHubBodyFailure(response, async (error, answered) => {
            await invalidate(
              location,
              error instanceof Error ? error.message : String(error),
              answered,
              comparisonOrOrder && !answered && location === path
            );
          });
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
            const location = saved.path ?? path;
            readings.set(read, { read, path: location, outcome: { key: keyFor(location) } });
            return restore(restoreResponse(saved), location);
          }
        }
        let activePath: (() => string | undefined) | undefined;
        try {
          const response = await withGitHubReadBudget(
            remainingGitHubSourceMs(),
            () => (cut ??= new PacketDeadline(activePath?.() ?? path)),
            (remaining) =>
              send(config, owner, path, accept, Math.ceil(remaining), (observe) => {
                activePath = observe;
              }).then(snapshotResponse)
          );
          const noContent = response.status === 204 || response.status === 205;
          const ok = !noContent && response.status >= 200 && response.status < 300;
          const missingContent =
            response.status === 404 &&
            /\/contents\/(?:[^?]+\/)?(?:ARCHITECTURE\.md|CODEOWNERS)\?/.test(path);
          const observed = response.path ?? path;
          remember(observed);
          const outcome = {
            key: keyFor(observed),
            ...(!(ok || missingContent) && { status: response.status }),
            ...(noContent && { answeredWithoutFact: true }),
          };
          if (ok || missingContent) readings.set(read, { read, path: observed, outcome });
          else
            failed(
              read,
              observed,
              `${observed} returned HTTP ${response.status}`,
              outcome,
              comparisonOrOrder && observed === path
            );
          check(observed);
          if (replay && (ok || missingContent)) await saveCheckpoint(file, response);
          return restore(restoreResponse(response), observed);
        } catch (error) {
          const observed = error instanceof GitHubReadError ? error.path : (activePath?.() ?? path);
          if (remainingGitHubSourceMs() <= 0) cut ??= new PacketDeadline(observed);
          failed(
            read,
            observed,
            cut
              ? new PacketDeadline(observed).message
              : `${observed}: ${error instanceof Error ? error.message : String(error)}`,
            {
              key: keyFor(observed),
              ...(error instanceof GitHubReadError ||
              error instanceof JudgeReadHttpAnswer ||
              error instanceof JudgeReadHttpFailure
                ? { status: error.status }
                : {}),
              ...(error instanceof UnreadableJudgeFact && { answeredWithoutFact: true }),
            },
            comparisonOrOrder && observed === path
          );
          throw cut ?? error;
        }
      };
    try {
      const live = readAt(false);
      const decisions = (read: DispatchRead): DispatchRead => {
        const saved = readAt(true, (config, _owner, path, cut, remaining) =>
          withIndependentWakeDeadline({ deadlineMs: remaining }, async () =>
            Response.json((await read(config, path, cut)) ?? null)
          )
        );
        const source = `dispatch:${process.env.DISPATCH_URL ?? ""}`;
        return async (config, path, cut) => (await saved(config, source, path, cut)).json();
      };
      packet = await prepare({
        read: readAt(true),
        live,
        readComparisonOrOrder: readAt(true, transport, true),
        confirmApprovedReplacement() {
          approvedReplacement = true;
        },
        decisions,
        invalidate,
        bind,
        recheck: () => verifyReplayedReads(live, replayed, { directory, revision: key }),
        check,
        failures,
      });
    } catch (error) {
      if (error instanceof PacketBindingChanged) {
        failures.push(error.message);
        if (bound) await rm(directory, { recursive: true });
      } else if (!cut) {
        failures.push(error instanceof Error ? error.message : String(error));
      }
      if (cut && ![...readings.values()].some(({ path, error }) => path === cut?.path && error))
        failures.push(cut.message);
      interrupted = { error: error instanceof PacketBindingChanged ? error : (cut ?? error) };
    }
    const checkCache = bound && packet !== undefined;
    const unmapped = await recordPacketDiagnostics(
      readings,
      failures,
      [...latestRead.keys()],
      invalidate
    );
    if (checkCache && unmapped) {
      for (const path of cachePaths.keys()) await forgetRead(path);
    }
    const usedReads: ReadObservation[] = [];
    const unusedReads: string[] = [];
    for (const observation of readings.values()) {
      if (approvedReplacement && observation.error && unusedWithReplacement.has(observation.read))
        unusedReads.push(observation.error);
      else usedReads.push(observation);
    }
    const outcome = await settlePacketReads(config, work, usedReads).finally(() =>
      finishPacketAttempt(directory, config, ledgerRef, work, readings, {
        bound,
        prepared: packet !== undefined,
      })
    );
    if (interrupted?.error instanceof PacketBindingChanged) throw interrupted.error;
    if (outcome.terminal)
      return writeGitHubPackets(work, { cannotRead: outcome.terminal, evidence: [] }, []);
    if (interrupted) throw interrupted.error;
    if (outcome.retry) throw outcome.retry;
    if (packet === undefined) throw new Error("GitHub packet preparation produced no packet");
    return typeof packet === "string" ? packet : packet([...new Set(unusedReads)]);
  });
}
