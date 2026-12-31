import type {
  EventIndexRow,
  GitHubReadObservation,
  GitHubReviewDelivery,
  GitHubReviewEventResult,
  JsonValue,
  SourceEvent,
  SourceItem,
  SourceResult,
} from "../kinds/registry.ts";
import type { Mode, ProxyConfig } from "./config.ts";
import type { ProxyFailure, ReportAttempt, ReportProgress } from "./failure-report.ts";
import { field } from "./json.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";
import { sendWakeReport } from "./wake-reports.ts";
import { SourceReadFailures } from "./wake-source-failures.ts";

export type Discovery = "event" | "waiting_read" | "reconcile" | "gap";

export interface WakeFields {
  type: string;
  kind: string;
  [field: string]: unknown;
}

export interface WakeEntry extends WakeFields {
  id: string;
  at: string;
}

export interface WakeScope {
  kind: string;
  mode(project?: string): Mode;
  waiting(
    continuation?: unknown,
    observe?: (read: GitHubReadObservation) => void
  ): Promise<SourceResult>;
  full(
    continuation?: unknown,
    observe?: (read: GitHubReadObservation) => void
  ): Promise<SourceResult>;
  fullFromWaiting?: true;
  fromEvent?(event: EventIndexRow): Promise<SourceEvent | null>;
  readGitHubEvent?(
    delivery: GitHubReviewDelivery,
    continuation?: unknown,
    observe?: (read: GitHubReadObservation) => void
  ): Promise<GitHubReviewEventResult>;
  allowsWork?(item: string, project: string): Promise<boolean>;
  cap?: number;
  verdictDueMs?: number;
}

export interface WakeRuntime {
  now: Date;
  clock?(): Date;
  monotonicNow?(): number;
  deadlineMs?: number;
  records: readonly WakeEntry[];
  sources: readonly WakeScope[];
  dispatch?: {
    pageSize?: number;
    prefetch?: boolean;
    head(): Promise<number>;
    events(cursor: number): Promise<readonly EventIndexRow[]>;
  };
  append(fields: WakeFields): Promise<WakeEntry>;
  config?: ProxyConfig;
  githubDelivery?: GitHubReviewDelivery;
  beforeWork?(state: WakeState): Promise<void>;
  overdueWork?(state: WakeState): Promise<ReadonlySet<string>>;
  reportActiveGrants?(state: WakeState): Promise<void>;
  session?: string;
  report(failure: ProxyFailure, previous?: ReportProgress): Promise<ReportAttempt>;
  alwaysAsk: readonly string[];
  judgeRunning?(session: string): boolean;
  reconcile?: boolean;
}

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
  const ids = new Set(attempts.map(({ id }) => id));
  return records.some((entry) => {
    if (entry.type !== "report" || typeof entry.owner_receipt !== "string" || !entry.owner_receipt)
      return false;
    const members = entry.report_batch_members;
    return ids.has(entry.id) || (Array.isArray(members) && members.some((id) => ids.has(id)));
  });
}

const ITEM_STATES = new Set([
  "found",
  "judging",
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
    const ordered = [...records].sort((a, b) => a.at.localeCompare(b.at));
    this.records.splice(0, this.records.length, ...ordered);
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
          found.project !== entry.project))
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
          later.some(
            ({ attempted_key }) =>
              typeof attempted_key === "string" && attempted_key.startsWith(prefix)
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
    if (requiresReceipt && notice.key) {
      const members = new Set(this.reports.flatMap((report) => report.batchMembers ?? []));
      if (this.records.some((entry) => entry.attempted_key === notice.key && members.has(entry.id)))
        return;
    }
    await sendWakeReport(this, notice);
  }

  async discover(
    scope: WakeScope,
    item: SourceItem,
    foundBy: Discovery,
    eventId?: number,
    observedAt = (this.runtime.clock?.() ?? this.runtime.now).toISOString()
  ): Promise<void> {
    checkWakeDeadline();
    const mode = scope.mode(item.project);
    if (mode === "off") return;
    const key = itemKey(scope.kind, item.item);
    const existing = this.latest.get(key);
    const alreadyFound =
      existing?.revision !== undefined &&
      (!scope.allowsWork || existing.project === item.project) &&
      stableRevision(existing.revision as JsonValue) === stableRevision(item.revision);
    if (alreadyFound && existing.type !== "found") return;
    const reason =
      alreadyFound && existing.reason !== "changed" ? "new" : existing ? "changed" : "new";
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
    const hadObservation =
      typeof prior?.found_at === "string" && typeof prior.found_by === "string";
    const noticeKey = JSON.stringify([key, stableRevision(item.revision)]);
    if (
      !alreadyFound &&
      foundBy !== "event" &&
      path !== "event" &&
      (scope.fromEvent || scope.readGitHubEvent)
    ) {
      await this.report({
        type: "missed_event",
        key: `missed_event:${noticeKey}`,
        kind: scope.kind,
        item: item.item,
        at,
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
      observed_at,
      observation_source,
      free_at: null,
      found_at: hadObservation ? prior.found_at : at,
      found_by: hadObservation ? prior.found_by : path,
      event_id: prior?.event_id ?? eventId,
      reason,
      keys: item.keys,
      owner_wait: item.ownerWait || existing?.owner_wait === true,
    };
    const recoveredArrival = existing?.arrived === null && arrived !== null;
    if (!alreadyFound || recoveredArrival || (fields.owner_wait && existing.owner_wait !== true)) {
      await this.append({ ...fields, type: "found", state: "waiting" });
    }
  }
}
