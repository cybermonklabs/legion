import type { Mode, ProxyConfig } from "../lib/config.ts";
import type { ProxyEntry } from "../lib/entry.ts";
import type { ShadowDispatchFallback } from "./dispatch/shadow-compat.ts";

export type JsonValue =
  | null
  | boolean
  | number
  | string
  | JsonValue[]
  | { [key: string]: JsonValue };

export interface SourceReadObservation {
  request: string;
  item?: string;
  error?: string;
}

export type SourceContinuations = Readonly<Record<string, JsonValue>>;
export type SourceDelivery = Readonly<Record<string, JsonValue>>;

export interface SourceScope {
  config: ProxyConfig;
  mode?(project?: string): Mode;
  claimedGraphAsks?(): Promise<ReadonlySet<string>>;
  dispatchFallback?: ShadowDispatchFallback;
  projects?: readonly string[];
  excludeProjects?: readonly string[];
  observeRead?(observation: SourceReadObservation): void;
  checkpointPage?(items: readonly SourceItem[]): Promise<void>;
  namedContinuations?: SourceContinuations;
}

export function sourceScopeForMode(
  config: ProxyConfig,
  mode: (project?: string) => Mode
): SourceScope {
  const projects = Object.keys(config.projects);
  return mode() === "off"
    ? { config, mode, projects: projects.filter((project) => mode(project) !== "off") }
    : { config, mode, excludeProjects: projects.filter((project) => mode(project) === "off") };
}

export interface SourceItem {
  item: string;
  project: string;
  revision: JsonValue;
  arrived: string | null;
  revision_arrived?: string;
  request_seq?: number;
  last_reply_at?: string | null;
  observed_at?: string;
  source_observed_at?: string;
  observation_source?: string;
  keys?: readonly string[];
  ownerWait?: boolean;
}

export interface SourcePartial {
  unread: string[];
  failures?: string[];
  continuation?: JsonValue;
}

export type SourceResult =
  | {
      ok: true;
      count: number;
      items: SourceItem[];
      emptyConfirmed?: true;
      partial?: SourcePartial;
      population_count?: number;
      [key: string]: unknown;
    }
  | { ok: false; error: string; [key: string]: unknown };

export interface EventIndexRow {
  id: number;
  type: string;
  kind?: string;
  project?: string;
  shadowDetail?: { row: Record<string, unknown>; pageUrl: string; sourceObservedAt?: string };
}

export interface SourceEvent {
  id: number;
  at: string;
  item: SourceItem;
  state: "waiting" | "closed" | "agent";
  ownerAnswer?: unknown;
  previousAnswer?: unknown;
  closureRead?: { event_url: string; event_id: number; pre_close_url?: string };
  answer?: {
    at: string;
    receipt: string;
    outcome: "approved" | "changes_requested" | "answered" | "rejected";
  };
}

export interface GitHubReviewDelivery extends SourceDelivery {
  repository: string;
  number: number;
  at: string;
  action: string;
}

export interface NamedSourceResult {
  item: SourceItem | null;
  revision?: JsonValue;
  projectAmbiguity?: readonly string[];
  failure?: string;
  continuation?: JsonValue;
}

export interface NamedSourceRead {
  item: string;
  matchesItem?(item: string): boolean;
  projectScope?: string;
  read(scope: SourceScope, continuation?: JsonValue): Promise<NamedSourceResult | undefined>;
}

export interface Source {
  kind: string;
  readWaiting(scope: SourceScope, continuation?: JsonValue): Promise<SourceResult>;
  readFull(scope: SourceScope, continuation?: JsonValue): Promise<SourceResult>;
  fullFromWaiting?: true;
  fromEvents?(event: EventIndexRow, scope: SourceScope): Promise<SourceEvent | null>;
  namedRead?(delivery: SourceDelivery): NamedSourceRead | undefined;
  scopeWork?(scope: SourceScope): (item: string, project: string) => Promise<boolean>;
  claimDispatchQuestions?(scope: SourceScope): Promise<ReadonlySet<string>>;
}

export type WorkReason = "new" | "changed" | "resume" | "intent" | "overdue" | "teach" | "review";

export interface WorkItem {
  kind: string;
  item: string;
  entry_id: string;
  reason: WorkReason;
  revision: JsonValue;
  arrived: string | null;
  revision_arrived?: string;
  request_seq?: number;
  last_reply_at?: string | null;
  observed_at?: string;
  source_observed_at?: string;
  observation_source?: string;
  free_at: string | null;
  project: string;
  mode: Mode;
  slot?: number;
  judge_session?: string;
  packetDir?: string;
}

export interface KindRegistration {
  kind: string;
  source: Omit<Source, "kind">;
  judge(work: WorkItem, config: ProxyConfig): Promise<{ session: string; pid: number }>;
  act?(entry: ProxyEntry, config: ProxyConfig): Promise<unknown>;
  reportSection?(
    entries: readonly ProxyEntry[],
    config: ProxyConfig,
    day: string
  ): string | Promise<string>;
  verdictDueMs?: number | ((config: ProxyConfig) => number);
  cap?: number;
}

const sources = new Map<string, Source>();
const kinds = new Map<string, KindRegistration>();

export function registerSource(source: Source): void {
  if (sources.has(source.kind)) throw new Error(`Source already registered for ${source.kind}`);
  sources.set(source.kind, source);
}

export function registerKind(kind: KindRegistration): void {
  registerSource({ ...kind.source, kind: kind.kind });
  kinds.set(kind.kind, kind);
}

export function registeredSources(): readonly Source[] {
  return [...sources.values()];
}

export function registeredKind(kind: string): KindRegistration | undefined {
  return kinds.get(kind);
}
