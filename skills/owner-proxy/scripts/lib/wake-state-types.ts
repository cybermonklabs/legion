import type {
  EventIndexRow,
  GitHubReviewDelivery,
  JsonValue,
  NamedSourceRead,
  NamedSourceResult,
  SourceContinuations,
  SourceDelivery,
  SourceEvent,
  SourceReadObservation,
  SourceResult,
  SourceScope,
} from "../kinds/registry.ts";
import type { Mode, ProxyConfig } from "./config.ts";
import type { ProxyFailure, ReportAttempt, ReportProgress } from "./failure-report.ts";
import type { WakeState } from "./wake-state.ts";

export const sourceReadEpisodePrefix = "source-read:";

export type Discovery = "event" | "waiting_read" | "reconcile" | "gap";

export interface WakeFields {
  type: string;
  kind: string;
  [field: string]: unknown;
}

export interface WakeEntry extends WakeFields {
  id: string;
  at: string;
  arrived?: unknown;
  revision_arrived?: unknown;
  request_seq?: unknown;
  last_reply_at?: unknown;
  source_observed_at?: unknown;
}

type ObserveRead = (observation: SourceReadObservation) => void;

type ReadPopulation = (
  continuation?: JsonValue,
  observe?: ObserveRead,
  namedContinuations?: SourceContinuations,
  checkpointPage?: SourceScope["checkpointPage"]
) => Promise<SourceResult>;

interface BoundNamedRead extends Pick<NamedSourceRead, "item" | "matchesItem" | "projectScope"> {
  read(continuation?: JsonValue, observe?: ObserveRead): Promise<NamedSourceResult | undefined>;
}

export interface WakeScope {
  kind: string;
  mode(project?: string): Mode;
  waiting: ReadPopulation;
  full: ReadPopulation;
  fullFromWaiting?: true;
  fromEvent?(event: EventIndexRow): Promise<SourceEvent | null>;
  namedRead?(delivery: SourceDelivery): BoundNamedRead | undefined;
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
  append(fields: WakeFields, ifLatest?: string): Promise<WakeEntry>;
  config?: ProxyConfig;
  githubDelivery?: GitHubReviewDelivery;
  beforeWork?(state: WakeState): Promise<void> | Promise<readonly string[]>;
  overdueWork?(state: WakeState): Promise<ReadonlySet<string>>;
  reportActiveGrants?(state: WakeState): Promise<void>;
  session?: string;
  report(failure: ProxyFailure, previous?: ReportProgress): Promise<ReportAttempt>;
  alwaysAsk: readonly string[];
  judgeRunning?(session: string): boolean | Promise<boolean>;
  reconcile?: boolean;
}
