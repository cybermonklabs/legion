import type { Mode, ProxyConfig } from "./config.ts";
import type { ProxyFailure } from "./failure-report.ts";
import type { EventIndexRow, GitHubReviewDelivery, JsonValue, SourceEvent, SourceItem, SourceResult } from "../kinds/registry.ts";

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
  waiting(): Promise<SourceResult>;
  full(): Promise<SourceResult>;
  fromEvent?(event: EventIndexRow): Promise<SourceEvent | null>;
  readGitHubEvent?(delivery: GitHubReviewDelivery): Promise<SourceItem | null>;
  cap?: number;
  verdictDueMs?: number;
}

export interface WakeRuntime {
  now: Date;
  records: readonly WakeEntry[];
  sources: readonly WakeScope[];
  dispatch?: {
    pageSize?: number;
    head(): Promise<number>;
    events(cursor: number): Promise<readonly EventIndexRow[]>;
  };
  append(fields: WakeFields): Promise<WakeEntry>;
  config?: ProxyConfig;
  githubDelivery?: GitHubReviewDelivery;
  beforeWork?(state: WakeState): Promise<void>;
  overdueWork?(state: WakeState): Promise<ReadonlySet<string>>;
  reportActiveGrants?(state: WakeState): Promise<void>;
  report(failure: ProxyFailure): Promise<void>;
  alwaysAsk: readonly string[];
  judgeRunning?(session: string): boolean;
  reconcile?: boolean;
}

export function stableRevision(value: JsonValue): string {
  if (Array.isArray(value)) return `[${value.map(stableRevision).join(",")}]`;
  if (value === null || typeof value !== "object") return JSON.stringify(value);
  return `{${Object.entries(value).sort(([a], [b]) => a.localeCompare(b))
    .map(([key, field]) => `${JSON.stringify(key)}:${stableRevision(field)}`).join(",")}}`;
}

export function itemKey(kind: string, item: string): string {
  return JSON.stringify([kind, item]);
}

export function lastOf(records: readonly WakeEntry[], type: string): WakeEntry | undefined {
  return records.findLast((entry) => entry.type === type);
}

export function sourceSnapshot(entry: WakeEntry | undefined, kind: string): Record<string, unknown> | undefined {
  const sources = entry?.sources;
  if (!sources || typeof sources !== "object") return undefined;
  const value = (sources as Record<string, unknown>)[kind];
  return value !== null && typeof value === "object" ? value as Record<string, unknown> : undefined;
}

const ITEM_STATES = new Set([
  "found", "judging", "retry", "verdict", "owner_wait", "intent", "sending", "sent",
  "confirmed", "unknown", "cancelled", "stale_caught", "next_due", "followed", "owner_answer",
]);

export class WakeState {
  readonly records: WakeEntry[];
  readonly latest = new Map<string, WakeEntry>();
  readonly found = new Map<string, WakeEntry>();
  readonly handledEvents = new Set<number>();
  readonly reports: ProxyFailure[] = [];
  readonly at: string;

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
    if (entry.type === "handled" && typeof entry.event_id === "number") this.handledEvents.add(entry.event_id);
    if (typeof entry.item !== "string") return;
    const key = itemKey(entry.kind, entry.item);
    if (entry.type === "found") this.found.set(key, entry);
    if (ITEM_STATES.has(entry.type) || (entry.type === "handled" && entry.state === "closed")) {
      this.latest.set(key, entry);
    }
  }

  async append(fields: WakeFields): Promise<WakeEntry> {
    const entry = await this.runtime.append(fields);
    this.records.push(entry);
    this.index(entry);
    return entry;
  }

  async report(failure: Omit<ProxyFailure, "at"> & { at?: string }): Promise<void> {
    if (failure.key && this.records.some((entry) => entry.type === "report" && (entry.key === failure.key || entry.failure_key === failure.key))) return;
    const notice = { ...failure, at: failure.at ?? this.at };
    if (notice.key && this.reports.some((report) => report.key === notice.key)) return;
    await this.runtime.report(notice);
    this.reports.push(notice);
  }

  async discover(scope: WakeScope, item: SourceItem, foundBy: Discovery, eventId?: number): Promise<void> {
    const mode = scope.mode(item.project);
    if (mode === "off") return;
    const key = itemKey(scope.kind, item.item);
    const existing = this.latest.get(key);
    const alreadyFound = existing?.revision !== undefined && stableRevision(existing.revision as JsonValue) === stableRevision(item.revision);
    if (alreadyFound && existing.type !== "found") return;
    const reason = existing ? "changed" : "new";
    const arrived = item.arrived;
    if (!Number.isFinite(Date.parse(arrived))) throw new Error(`Invalid arrival time for ${item.item}`);
    const noticeKey = JSON.stringify([key, stableRevision(item.revision)]);
    if (!alreadyFound && foundBy !== "event" && (scope.fromEvent || scope.readGitHubEvent)) {
      await this.report({
        type: "missed_event",
        key: `missed_event:${noticeKey}`,
        kind: scope.kind,
        item: item.item,
        message: `The ${foundBy} read found ${item.item} without a delivered event.`,
      });
    }
    if (!alreadyFound && foundBy === "reconcile" && this.runtime.now.getTime() - Date.parse(arrived) >= (scope.verdictDueMs ?? 60 * 60_000)) {
      await this.report({
        type: "late_discovery",
        key: `late_discovery:${noticeKey}`,
        kind: scope.kind,
        item: item.item,
        message: `Reconciliation found ${item.item} at ${this.at} after its verdict deadline. It arrived at ${arrived}.`,
      });
    }
    const fields = {
      kind: scope.kind,
      item: item.item,
      project: item.project,
      revision: item.revision,
      mode,
      arrived,
      free_at: null,
      found_at: this.at,
      found_by: foundBy,
      event_id: eventId,
      reason,
      keys: item.keys,
      owner_wait: item.ownerWait || existing?.owner_wait === true,
    };
    if (!alreadyFound || (fields.owner_wait && existing.owner_wait !== true)) {
      await this.append({ ...fields, type: "found", state: "waiting" });
    }
  }

  async applyOwnerHolds(remainsWithOwner: (kind: string, item: string) => boolean): Promise<void> {
    for (const entry of this.latest.values()) {
      if (entry.type !== "found" || typeof entry.item !== "string" || typeof entry.project !== "string") continue;
      if (remainsWithOwner(entry.kind, entry.item)) continue;
      const scope = this.runtime.sources.find(({ kind }) => kind === entry.kind);
      const mode = scope?.mode(entry.project);
      if (!mode || mode === "off") continue;
      const { id: _id, at: _at, ...fields } = entry;
      if (entry.owner_wait === true) {
        await this.append({ ...fields, mode, type: "owner_wait", state: "owner_wait" });
        continue;
      }
      const keys = new Set([entry.item, entry.project, `kind:${entry.kind}`, ...(Array.isArray(entry.keys) ? entry.keys : [])]);
      const ownerKey = this.runtime.alwaysAsk.find((candidate) => keys.has(candidate));
      if (ownerKey) {
        await this.append({
          ...fields,
          mode,
          type: "verdict",
          state: "verdict",
          verdict: "hold",
          hold_reason: `The owner keeps ${ownerKey} in always_ask.`,
          evidence: [{ ref: entry.item, reason: "Matched the owner's exact key" }],
        });
      }
    }
  }
}
