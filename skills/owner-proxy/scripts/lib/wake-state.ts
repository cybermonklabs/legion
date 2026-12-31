import type {
  EventIndexRow,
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
  waiting(continuation?: unknown): Promise<SourceResult>;
  full(continuation?: unknown): Promise<SourceResult>;
  fullFromWaiting?: true;
  fromEvent?(event: EventIndexRow): Promise<SourceEvent | null>;
  readGitHubEvent?(
    delivery: GitHubReviewDelivery,
    continuation?: unknown
  ): Promise<GitHubReviewEventResult>;
  allowsWork?(item: string, project: string): Promise<boolean>;
  cap?: number;
  verdictDueMs?: number;
}

export interface WakeRuntime {
  now: Date;
  clock?(): Date;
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
  reportNotice?(failure: ProxyFailure): Promise<WakeEntry | undefined>;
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
    const entry = await this.runtime.append(fields);
    this.records.push(entry);
    this.index(entry);
    return entry;
  }

  async report(failure: Omit<ProxyFailure, "at"> & { at?: string }): Promise<void> {
    if (
      failure.key &&
      this.records.some(
        (entry) =>
          entry.type === "report" &&
          (entry.key === failure.key || entry.failure_key === failure.key)
      )
    )
      return;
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
    observedAt = (this.runtime.clock?.() ?? this.runtime.now).toISOString()
  ): Promise<void> {
    const mode = scope.mode(item.project);
    if (mode === "off") return;
    const key = itemKey(scope.kind, item.item);
    const existing = this.latest.get(key);
    const alreadyFound =
      existing?.revision !== undefined &&
      (!scope.allowsWork || existing.project === item.project) &&
      stableRevision(existing.revision as JsonValue) === stableRevision(item.revision);
    if (alreadyFound && existing.type !== "found") return;
    const reason = existing ? "changed" : "new";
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
    if (!alreadyFound || (fields.owner_wait && existing.owner_wait !== true)) {
      await this.append({ ...fields, type: "found", state: "waiting" });
    }
  }
}
