import type { SourceReadObservation } from "../kinds/registry.ts";
import { pendingReports } from "./report-pending.ts";
import type { WakeEntry, WakeState } from "./wake-state.ts";
import { sourceReadEpisodePrefix } from "./wake-state-types.ts";

function isSourceReadEpisode(key: string | undefined): key is string {
  return key?.startsWith(sourceReadEpisodePrefix) ?? false;
}

function attemptMatches(entry: WakeEntry, matches: (key: string) => boolean): boolean {
  return (
    entry.type === "report" &&
    [entry.key, entry.failure_key, entry.attempted_key].some(
      (key) => typeof key === "string" && matches(key)
    )
  );
}

export function hasSourceReadFailure(
  observations: readonly SourceReadObservation[] | undefined,
  error: string
): boolean {
  return observations?.some((read) => read.error === error) ?? false;
}

export function sourceReadAlreadyReported(records: readonly WakeEntry[], key: string): boolean {
  if (!isSourceReadEpisode(key))
    return records.some(
      (entry) => entry.type === "report" && (entry.key === key || entry.failure_key === key)
    );

  const members = new Set<string>();
  for (const entry of records) {
    if (!attemptMatches(entry, (attempt) => attempt === key)) continue;
    members.add(entry.id);
    for (const member of [entry.report_occurrence, entry.delivery_key, entry.report_retry_of]) {
      if (typeof member === "string") members.add(member);
    }
  }
  return (
    members.size > 0 &&
    records.some((entry) => {
      if (
        entry.type !== "report" ||
        (!(typeof entry.owner_receipt === "string" && entry.owner_receipt) &&
          entry.delivery_file_written !== true)
      )
        return false;
      return (
        [entry.id, entry.report_occurrence, entry.delivery_key, entry.report_retry_of].some(
          (member) => typeof member === "string" && members.has(member)
        ) ||
        (Array.isArray(entry.report_batch_members) &&
          entry.report_batch_members.some((member) => members.has(member)))
      );
    })
  );
}

interface ReadOutcome {
  kind: string;
  request?: string;
  item?: string;
  at: string;
  error?: string;
}

export class WakeReadObservations {
  private readonly outcomes = new Map<string, ReadOutcome>();

  add(kind: string, at: string, reads: readonly SourceReadObservation[], item?: string) {
    for (const read of reads) this.record({ ...read, kind, at, item: read.item ?? item });
  }

  named(kind: string, item: string, at: string, error?: string) {
    this.record({ kind, item, at, error });
  }

  private record(outcome: ReadOutcome) {
    const scope = JSON.stringify([outcome.kind, outcome.request ?? null, outcome.item ?? null]);
    const previous = this.outcomes.get(scope);
    if (!previous || (previous.error === undefined && outcome.error !== undefined)) {
      this.outcomes.set(scope, outcome);
    }
  }

  async report(state: WakeState): Promise<string[]> {
    const recovered: string[] = [];
    const pending = new Set(
      [...pendingReports(state.records)]
        .map(({ failure }) => failure.key)
        .filter(isSourceReadEpisode)
    );
    for (const [scope, { kind, item, request, at, error }] of this.outcomes) {
      const prefix = `${sourceReadEpisodePrefix}${scope}:`;
      const previous = state.records.findLastIndex(
        (entry) =>
          entry.type === "wake" &&
          Array.isArray(entry.source_read_recoveries) &&
          entry.source_read_recoveries.includes(scope)
      );
      if (error === undefined) {
        if (
          state.records
            .slice(previous + 1)
            .some((entry) => attemptMatches(entry, (key) => key.startsWith(prefix)))
        ) {
          recovered.push(scope);
        }
        continue;
      }
      const key = `${prefix}${state.records[previous]?.id ?? ""}`;
      if (pending.has(key)) continue;
      await state.report({
        type: "source_unreadable",
        kind,
        item,
        key,
        at,
        message: `${kind} ${request ?? "named read"}${item ? ` for ${item}` : ""}: ${error}`,
      });
    }
    return recovered;
  }
}
