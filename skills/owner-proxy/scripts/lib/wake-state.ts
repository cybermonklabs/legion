import type { JsonValue, SourceItem } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { field } from "./json.ts";
import { compareDispatchRequests } from "./judge-request.ts";
import { ordered } from "./ledger-order.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";
import { sendWakeReport } from "./wake-reports.ts";
import { SourceReadFailures } from "./wake-source-failures.ts";

import type {
  Discovery,
  WakeEntry,
  WakeFields,
  WakeRuntime,
  WakeScope,
} from "./wake-state-types.ts";

export type {
  Discovery,
  WakeEntry,
  WakeFields,
  WakeRuntime,
  WakeScope,
} from "./wake-state-types.ts";

export function stableRevision(value: JsonValue): string {
  if (Array.isArray(value)) return `[${value.map(stableRevision).join(",")}]`;
  if (value === null || typeof value !== "object") return JSON.stringify(value);
  return `{${Object.entries(value)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, field]) => `${JSON.stringify(key)}:${stableRevision(field)}`)
    .join(",")}}`;
}

export function itemKey(kind: string, item: string): string {
  return JSON.stringify([kind, item]);
}

export function lastOf(records: readonly WakeEntry[], type: string): WakeEntry | undefined {
  return records.findLast((entry) => entry.type === type);
}

type GitHubSourceRead = { kind: string; item?: string } & (
  | { path: Discovery }
  | { request: string }
);

type GitHubReadOutcome = { recovered: true } | { read: JsonValue; at: string; message: string };

function reportedFailure(records: readonly WakeEntry[], key: string, requiresReceipt: boolean) {
  const attempts = records.filter(
    (entry) =>
      entry.type === "report" &&
      (entry.key === key ||
        entry.failure_key === key ||
        (requiresReceipt && entry.attempted_key === key))
  );
  if (!requiresReceipt || attempts.length === 0) return attempts.length > 0;
  const members = new Set(attempts.flatMap(({ id, report_occurrence }) => [id, report_occurrence]));
  return records.some((entry) => {
    if (
      entry.type !== "report" ||
      (!(typeof entry.owner_receipt === "string" && entry.owner_receipt) &&
        entry.delivery_file_written !== true)
    )
      return false;
    return (
      members.has(entry.id) ||
      (Array.isArray(entry.report_batch_members) &&
        entry.report_batch_members.some((id) => members.has(id)))
    );
  });
}

const ITEM_STATES = new Set([
  "found",
  "judging",
  "verdict_before",
  "retry",
  "verdict",
  "owner_wait",
  "intent",
  "sending",
  "sent",
  "confirmed",
  "unknown",
  "cancelled",
  "stale_caught",
  "next_due",
  "followed",
  "owner_answer",
]);

export class WakeState {
  readonly records: WakeEntry[];
  readonly latest = new Map<string, WakeEntry>();
  readonly found = new Map<string, WakeEntry>();
  readonly handledEvents = new Set<number>();
  readonly reports: ProxyFailure[] = [];
  readonly ownerHolds: ((kind: string, item: string) => boolean)[] = [];
  readonly sourceFailures = new SourceReadFailures();
  readonly githubReadRecoveries: string[] = [];
  readonly at: string;
  firstSourceObservation?: (
    kind: string,
    item: SourceItem,
    at: string
  ) => { path: Discovery; at: string } | undefined;

  constructor(readonly runtime: WakeRuntime) {
    this.records = [];
    this.at = runtime.now.toISOString();
    this.refresh(runtime.records);
  }

  refresh(records: readonly WakeEntry[]): void {
    this.records.splice(0, this.records.length, ...ordered([...records]));
    this.latest.clear();
    this.found.clear();
    this.handledEvents.clear();
    for (const entry of this.records) this.index(entry);
  }

  private index(entry: WakeEntry): void {
    if (entry.type === "handled" && typeof entry.event_id === "number")
      this.handledEvents.add(entry.event_id);
    if (entry.historical_event === true) return;
    if (typeof entry.item !== "string") return;
    const key = itemKey(entry.kind, entry.item);
    if (entry.type === "found") this.found.set(key, entry);
    if (!ITEM_STATES.has(entry.type) && !(entry.type === "handled" && entry.state === "closed"))
      return;
    const found = this.found.get(key);
    if (
      entry.type !== "handled" &&
      entry.type !== "owner_answer" &&
      found?.revision !== undefined &&
      entry.revision !== undefined &&
      (stableRevision(found.revision as JsonValue) !==
        stableRevision(entry.revision as JsonValue) ||
        (typeof found.project === "string" &&
          typeof entry.project === "string" &&
          found.project !== entry.project) ||
        compareDispatchRequests(entry, found) < 0)
    )
      return;
    this.latest.set(key, entry);
  }

  async append(fields: WakeFields): Promise<WakeEntry> {
    checkWakeDeadline();
    const entry = await this.runtime.append(fields);
    this.records.push(entry);
    this.index(entry);
    checkWakeDeadline();
    return entry;
  }

  async observeGitHubRead(read: GitHubSourceRead, outcome: GitHubReadOutcome) {
    const { kind, item } = read;
    const exact = "request" in read;
    const scope = JSON.stringify(
      exact ? (item ? [kind, read.request, item] : [kind, read.request]) : [kind, read.path, item]
    );
    const prefix = `github-source-read:${JSON.stringify(scope)}:`;
    const previous = this.records.findLast(
      (entry) =>
        entry.type === "wake" &&
        Array.isArray(entry.github_read_recoveries) &&
        entry.github_read_recoveries.includes(scope)
    );
    if ("recovered" in outcome) {
      const later = previous
        ? this.records.slice(this.records.lastIndexOf(previous) + 1)
        : this.records;
      if (
        !this.githubReadRecoveries.includes(scope) &&
        (!exact ||
          this.reports.some(({ key }) => key?.startsWith(prefix)) ||
          later.some(
            ({ type, attempted_key, failure_key }) =>
              type === "report" &&
              [attempted_key, failure_key].some(
                (key) => typeof key === "string" && key.startsWith(prefix)
              )
          ))
      )
        this.githubReadRecoveries.push(scope);
      return;
    }
    await this.report({
      type: "source_unreadable",
      kind,
      item,
      key: prefix + JSON.stringify([outcome.read, previous?.id]),
      at: outcome.at,
      message: outcome.message,
    });
  }

  async report(failure: Omit<ProxyFailure, "at"> & { at?: string }): Promise<void> {
    const requiresReceipt = failure.key?.startsWith("github-source-read:") === true;
    if (failure.key && reportedFailure(this.records, failure.key, requiresReceipt)) return;
    const notice = {
      ...failure,
      at: failure.at ?? this.at,
      session: failure.session ?? this.runtime.session,
    };
    if (notice.key && this.reports.some((report) => report.key === notice.key)) return;
    await sendWakeReport(this, notice);
  }

  async discover(
    scope: WakeScope,
    item: SourceItem,
    foundBy: Discovery,
    eventId?: number,
    observedAt = (this.runtime.clock?.() ?? this.runtime.now).toISOString(),
    sourceFailure?: string
  ): Promise<void> {
    checkWakeDeadline();
    const mode = scope.mode(item.project);
    if (mode === "off") return;
    const key = itemKey(scope.kind, item.item);
    const existing = this.latest.get(key);
    const found = this.found.get(key);
    const requestOrder = compareDispatchRequests(
      item,
      existing?.revision_arrived !== undefined ? existing : (found ?? existing ?? {})
    );
    if (requestOrder < 0) return;
    const alreadyFound =
      existing?.revision !== undefined &&
      (!scope.allowsWork || existing.project === item.project) &&
      stableRevision(existing.revision as JsonValue) === stableRevision(item.revision) &&
      requestOrder === 0;
    if (alreadyFound && existing.type !== "found") return;
    const gainedRequestBinding =
      alreadyFound &&
      ((existing.revision_arrived === undefined && item.revision_arrived !== undefined) ||
        (existing.request_seq === undefined && item.request_seq !== undefined));
    const reason =
      alreadyFound && scope.readGitHubEvent && existing.reason !== "changed"
        ? "new"
        : existing
          ? "changed"
          : "new";
    const { arrived, observed_at, observation_source } = item;
    const timestamp = arrived ?? observed_at;
    if (
      !timestamp ||
      !Number.isFinite(Date.parse(timestamp)) ||
      (arrived === null && !observation_source)
    )
      throw new Error(`Invalid arrival or observation time for ${item.item}`);
    const delivered =
      scope.kind === "code_owner_reviews" && foundBy !== "event"
        ? this.records.findLast(
            (entry) =>
              entry.type === "wake" &&
              field(entry.github_review_history, "item") === item.item.toLowerCase()
          )
        : undefined;
    const eventRevision = field(
      field(delivered?.github_review_history, "continuation"),
      "revision"
    );
    const first =
      delivered && eventRevision === item.revision
        ? { path: "event" as const, at: delivered.at }
        : this.firstSourceObservation?.(scope.kind, item, observedAt);
    const { path, at } = first ?? { path: foundBy, at: observedAt };
    const prior = alreadyFound ? existing : undefined;
    const sourceObservedAt =
      typeof prior?.source_observed_at === "string"
        ? prior.source_observed_at
        : item.source_observed_at;
    const hadObservation =
      typeof prior?.found_at === "string" && typeof prior.found_by === "string";
    const noticeKey = JSON.stringify([
      key,
      stableRevision(item.revision),
      ...(item.revision_arrived ? [item.revision_arrived, item.request_seq] : []),
    ]);
    if (
      !alreadyFound &&
      foundBy !== "event" &&
      (scope.fromEvent || (scope.readGitHubEvent && path !== "event"))
    ) {
      await this.report({
        type: "missed_event",
        key: `missed_event:${noticeKey}`,
        kind: scope.kind,
        item: item.item,
        at,
        ...(sourceFailure && { recoveredFrom: "source_unreadable", sourceFailure }),
        message: `The ${path} read found ${item.item} without a delivered event.`,
      });
    }
    const fields = {
      kind: scope.kind,
      item: item.item,
      project: item.project,
      revision: item.revision,
      mode,
      arrived,
      revision_arrived:
        item.revision_arrived ?? (alreadyFound ? existing?.revision_arrived : undefined),
      request_seq: item.request_seq ?? (alreadyFound ? existing?.request_seq : undefined),
      observed_at,
      ...(sourceObservedAt !== undefined && { source_observed_at: sourceObservedAt }),
      observation_source,
      free_at: null,
      found_at: hadObservation ? prior.found_at : at,
      found_by: hadObservation ? prior.found_by : path,
      event_id: prior?.event_id ?? eventId,
      reason,
      keys: item.keys,
      owner_wait: item.ownerWait || existing?.owner_wait === true,
    };
    const recoveredArrival = alreadyFound && existing.arrived === null && arrived !== null;
    if (
      !alreadyFound ||
      gainedRequestBinding ||
      recoveredArrival ||
      (fields.owner_wait && existing.owner_wait !== true)
    ) {
      await this.append({ ...fields, type: "found", state: "waiting" });
    }
  }
}
