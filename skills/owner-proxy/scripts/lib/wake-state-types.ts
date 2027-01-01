import type {
  EventIndexRow,
  GitHubReviewDelivery,
  SourceEvent,
  SourceItem,
  SourceResult,
} from "../kinds/registry.ts";
import type { Mode, ProxyConfig } from "./config.ts";
import type { ProxyFailure, ReportAttempt, ReportProgress } from "./failure-report.ts";
import type { WakeState } from "./wake-state.ts";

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
  source_observed_at?: unknown;
}

export interface WakeScope {
  kind: string;
  mode(project?: string): Mode;
  waiting(): Promise<SourceResult>;
  full(): Promise<SourceResult>;
  fromEvent?(event: EventIndexRow): Promise<SourceEvent | null>;
  readGitHubEvent?(delivery: GitHubReviewDelivery): Promise<SourceItem | null>;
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
  beforeWork?(state: WakeState): Promise<void> | Promise<readonly string[]>;
  overdueWork?(state: WakeState): Promise<ReadonlySet<string>>;
  reportActiveGrants?(state: WakeState): Promise<void>;
  session?: string;
  report(failure: ProxyFailure, previous?: ReportProgress): Promise<ReportAttempt>;
  alwaysAsk: readonly string[];
  judgeRunning?(session: string): boolean | Promise<boolean>;
  reconcile?: boolean;
}
