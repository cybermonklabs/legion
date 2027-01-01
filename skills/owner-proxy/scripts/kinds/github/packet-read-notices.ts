import { randomUUID } from "node:crypto";
import { open, readFile, rename, rm } from "node:fs/promises";
import type { ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import {
  type ProxyFailure,
  type ReportProgress,
  reportUsingLedger,
} from "../../lib/failure-report.ts";
import { planDelivery } from "../../lib/failure-report-plan.ts";
import { openLedger } from "../../lib/ledger.ts";
import { reportFilePath } from "../../lib/report-destination.ts";
import { writeFailureCheckpoint } from "../../lib/report-records.ts";
import { appendRunReport } from "../../lib/run-report-file.ts";
import { pendingReports } from "../../lib/wake-reports.ts";
import type { WorkItem } from "../registry.ts";
import type { PacketReadOutcome } from "./packet-read-outcomes.ts";

interface Episode {
  read: string;
  failure: ProxyFailure;
  ended?: true;
}

export interface ReadObservation {
  read: string;
  path?: string;
  error?: string;
  at?: string;
  outcome?: PacketReadOutcome;
}

async function readEpisodes(path: string): Promise<Episode[]> {
  try {
    return JSON.parse(await readFile(path, "utf8"));
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    return [];
  }
}

async function saveEpisodes(path: string, episodes: Episode[]) {
  const pending = `${path}.${randomUUID()}`;
  const file = await open(pending, "wx", 0o600);
  try {
    try {
      await file.writeFile(JSON.stringify(episodes));
      await file.sync();
    } finally {
      await file.close();
    }
    await rename(pending, path);
  } finally {
    await rm(pending, { force: true });
  }
}

function confirmedEpisodes(records: readonly ProxyEntry[]) {
  const keys = new Set<string>();
  const batched = new Set<string>();
  for (const record of records) {
    if (record.type !== "report") continue;
    if (record.delivery_file_written === true && typeof record.attempted_key === "string")
      keys.add(record.attempted_key);
    if (typeof record.owner_receipt !== "string" || !record.owner_receipt) continue;
    if (typeof record.attempted_key === "string") keys.add(record.attempted_key);
    if (Array.isArray(record.report_batch_members)) {
      for (const member of record.report_batch_members)
        if (typeof member === "string") batched.add(member);
    }
  }
  for (const record of records) {
    if (
      record.type === "report" &&
      batched.has(record.id) &&
      typeof record.attempted_key === "string"
    )
      keys.add(record.attempted_key);
  }
  return keys;
}

function diagnosticNamesRead(message: string, path: string): boolean {
  return (
    message.includes(`${path}: `) ||
    message.includes(`${path} returned `) ||
    message.includes(`${path}. `) ||
    message.endsWith(path)
  );
}

const diagnostic = "packet diagnostic: ";

export async function recordPacketDiagnostics(
  readings: Map<string, ReadObservation>,
  messages: readonly string[],
  cachedPaths: string[],
  invalidate: (path: string, reason: string) => Promise<void>
): Promise<boolean> {
  const failed = [...readings.values()].filter(({ error }) => error !== undefined);
  const sorted = cachedPaths.sort((a, b) => b.length - a.length);
  let unmapped = false;
  for (const error of messages) {
    if (
      failed.some(
        (row) => row.error === error || (row.path && diagnosticNamesRead(error, row.path))
      )
    )
      continue;
    const path = sorted.find((candidate) => diagnosticNamesRead(error, candidate));
    if (path !== undefined) {
      await invalidate(path, error);
      continue;
    }
    unmapped = true;
    const read = diagnostic + (error.split(": ", 1)[0] || "packet evidence");
    readings.set(read, { read, error });
  }
  return unmapped;
}

function endCompletedDiagnostics(active: Iterable<Episode>) {
  let ended = false;
  for (const episode of active) {
    if (episode.read.startsWith(diagnostic)) {
      episode.ended = true;
      ended = true;
    }
  }
  return ended;
}

export async function finishPacketAttempt(
  directory: string,
  config: ProxyConfig,
  ledger: string,
  work: WorkItem,
  observations: ReadonlyMap<string, ReadObservation>,
  { bound, prepared }: { bound: boolean; prepared: boolean }
) {
  const complete = prepared && [...observations.values()].every(({ error }) => error === undefined);
  if (bound && complete) await rm(directory, { recursive: true });
  try {
    await reportPacketReads(`${directory}.episodes`, config, ledger, work, observations, complete);
  } catch (error) {
    await appendRunReport({
      type: "packet_report_error",
      owner: config.owner.github,
      item: work.item,
      error: String(error),
    }).catch((journalError: unknown) => console.error(String(journalError)));
  }
}

async function reportPacketReads(
  path: string,
  config: ProxyConfig,
  ledgerRef: string,
  work: WorkItem,
  observations: ReadonlyMap<string, ReadObservation>,
  complete: boolean
) {
  const episodes = await readEpisodes(path);
  let changed = false;
  const active = new Map(
    episodes.filter(({ ended }) => !ended).map((episode) => [episode.read, episode])
  );
  for (const { read, error, at: observedAt } of observations.values()) {
    const previous = active.get(read);
    if (error === undefined) {
      if (previous) {
        previous.ended = true;
        active.delete(read);
        changed = true;
      }
    } else if (!previous) {
      const at = observedAt ?? new Date().toISOString();
      const episode: Episode = {
        read,
        failure: {
          at,
          item: work.item,
          kind: work.kind,
          key: `github-packet:${JSON.stringify([work.item, read, at, randomUUID()])}`,
          message: error,
          type: "source_unreadable",
        },
      };
      active.set(read, episode);
      episodes.push(episode);
      changed = true;
    }
  }
  if (complete && [...observations.values()].every(({ error }) => error === undefined))
    changed = endCompletedDiagnostics(active.values()) || changed;
  if (!episodes.length) return;
  if (changed) await saveEpisodes(path, episodes);
  const ledger = openLedger(ledgerRef);
  const records = await ledger.readDays();
  const confirmed = confirmedEpisodes(records);
  const pending = new Map(
    [...pendingReports(records, true)].map((report) => [report.failure.key, report])
  );
  const unresolved = episodes.filter(({ failure }) => !confirmed.has(failure.key ?? ""));
  const staged = new Map<string | undefined, ReportProgress>();
  const file = reportFilePath(config.report_to);
  for (const { failure } of unresolved) {
    if (pending.has(failure.key)) continue;
    const delivery = planDelivery(config, failure, config.report_to, undefined);
    const deliveryKey = delivery?.key ?? (file ? failure.key : undefined);
    if (!deliveryKey) continue;
    if (delivery) await writeFailureCheckpoint(config, failure, config.report_to, delivery);
    staged.set(failure.key, {
      destination: config.report_to,
      deliveryKey,
      deliveryBody: delivery?.body,
      locallyRecorded: delivery !== undefined,
      ownerDelivered: false,
      pending: ["owner"],
    });
  }
  for (const { failure } of unresolved) {
    const saved = pending.get(failure.key);
    try {
      const attempt = await reportUsingLedger(
        config,
        failure,
        undefined,
        ledger,
        saved?.previous ?? staged.get(failure.key),
        saved?.retryOf
      );
      const fileWritten =
        reportFilePath(attempt.destination) && attempt.locallyRecorded && !attempt.pending.length;
      if (failure.key && (attempt.ownerReceipt || fileWritten)) confirmed.add(failure.key);
    } catch (error) {
      await appendRunReport({
        type: "packet_report_error",
        owner: config.owner.github,
        failure,
        error: String(error),
      }).catch((journalError: unknown) => console.error(failure.message, String(journalError)));
    }
  }
  const remaining = episodes.filter(
    ({ ended, failure }) => !ended || !confirmed.has(failure.key ?? "")
  );
  if (remaining.length !== episodes.length) await saveEpisodes(path, remaining);
}
