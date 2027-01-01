export type ShadowKind = (typeof SHADOW_KINDS)[number];
const SAMPLE_AGES = ["under_1h", "1h_to_24h", "24h_or_more"] as const;
export const SAMPLE_SOURCES = ["dispatch", "github"] as const;
export const SAMPLE_VERDICTS = ["act", "hold", "cannot_judge"] as const;
export const SHADOW_KINDS = [
  "approvals",
  "questions",
  "code_owner_reviews",
  "deployments",
] as const;

export type SampleMode = "shadow" | "decide";
type SampleVerdict = (typeof SAMPLE_VERDICTS)[number];

export interface SampleItem {
  key: string;
  kind: ShadowKind;
  project?: string;
  revision: string;
  source: (typeof SAMPLE_SOURCES)[number];
  arrivedAt: string;
  sourceObservedAt?: string;
  question: string;
  options: string[];
  multiple?: boolean;
  verdict: { choice: string; text: string; category?: SampleVerdict };
  verdictEntry?: string;
  judgeSession?: string;
  mode?: SampleMode;
  samplingWakeId?: string;
}

export type SamplingItem = SampleItem & {
  mode: SampleMode;
  verdict: { category: SampleVerdict };
};

export type SampleCandidate = SamplingItem & { verdictEntry: string };

export type SampleIdentity = Pick<SampleItem, "key" | "kind" | "revision">;

export interface EligibleSample extends SampleIdentity {
  project?: string;
  mode: SampleMode;
  source: SampleItem["source"];
  arrivedAt: string;
  sourceObservedAt?: string;
  age: (typeof SAMPLE_AGES)[number];
  verdict: SampleVerdict;
}

export interface SamplingPopulation {
  type: "population";
  wakeId: string;
  wokeAt: string;
  share: number;
  eligible: readonly EligibleSample[];
}

export interface SamplingSelection {
  type: "selection";
  wakeId: string;
  selected: readonly SampleIdentity[];
}

export type SamplingRecord = SamplingPopulation | SamplingSelection;

export const SAMPLING_STRATA = {
  age: SAMPLE_AGES,
  source: SAMPLE_SOURCES,
  verdict: SAMPLE_VERDICTS,
};

export interface SampleAnswer {
  ask: string;
  actor: { kind: string; id: string; act?: unknown };
  user: string;
  at: string;
  choice: string;
  selected?: string[];
  text?: string | null;
}

export interface FixedSample {
  item: SampleItem;
  fixedAt: string;
  hash: string;
}

export type OpenedSample = FixedSample & { ask: string; openedAt: string };

export interface NeutralSampleAsk {
  issue: string;
  kind: "question";
  asked_of: string;
  question: string;
  options: { label: string }[];
  multiple: boolean;
}

/**
 * One attempt to open a draw's ask, recorded before its Dispatch write. `attempt` numbers the
 * draw's attempts 1, 2, 3 and on. The first attempt's request, auth scope and key govern every
 * retry and every later read of that draw.
 */
export interface SampleRequest {
  type: "opening";
  wakeId: string;
  identity: SampleIdentity;
  attempt: number;
  hash: string;
  key: string;
  request: NeutralSampleAsk;
  authScope: string;
  session: string;
  at: string;
}

/** The ask a draw's request key opened, as Dispatch read it back. */
export interface SampleReceipt {
  type: "opened";
  wakeId: string;
  identity: SampleIdentity;
  hash: string;
  ask: string;
  session: string;
  openedAt: string;
  openedEventId: number;
}

export type SampleJournalRecord =
  | SamplingRecord
  | { type: "fixed"; wakeId: string; sample: FixedSample }
  | SampleRequest
  | SampleReceipt
  | { type: "answer"; ask: string; answer: SampleAnswer }
  | { type: "voided"; ask: string; reason: string }
  | {
      type: "unknown" | "landed";
      wakeId: string;
      identity: SampleIdentity;
      key: string;
      attempt: number;
      unconfirmed?: true;
    }
  | {
      type: "unknown_reported";
      wakeId: string;
      identity: SampleIdentity;
      key: string;
    }
  | {
      type: "refused";
      wakeId: string;
      identity: SampleIdentity;
      key: string;
      attempt: number;
      reason: string;
    };

/**
 * The sampling rule a draw ran under: the item's mode and its wake's share. A revision drawn
 * under one policy is drawn again under another unless it is already selected.
 */
export interface SamplePolicy {
  mode: SampleMode;
  share: number;
}

/**
 * How `dispatch.open` ended. `opened`: Dispatch created the ask or replayed its creation.
 * `unknown`: Dispatch confirmed the write but did not give an ask receipt.
 * `refused`: the transport refused before sending the request. A throw means the outcome is
 * unknown.
 */
export type SampleOpenOutcome =
  | { status: "opened"; id: string }
  | { status: "unknown" }
  | { status: "refused"; reason: string };

export interface OpenedSampleDraw {
  wakeId: string;
  sample: OpenedSample;
  session: string;
  request: NeutralSampleAsk;
  openedEventId: number;
}

/** A journal that passed every check, indexed for the wake and the audit. */
export interface SampleJournal {
  records: SamplingRecord[];
  populations: Map<string, { record: SamplingPopulation; eligible: Map<string, EligibleSample> }>;
  selections: Map<string, readonly SampleIdentity[]>;
  fixed: Map<string, FixedSample>;
  openings: Map<string, SampleRequest[]>;
  opened: OpenedSampleDraw[];
  answers: SampleAnswer[];
  settled: Set<string>;
  unknown: Map<string, { request: SampleRequest; unconfirmed: boolean; index: number }>;
  reportedUnknown: Set<string>;
  refusals: Set<string>;
}

/**
 * What a blocked draw or ask waits for. `dispatch_ask_by_request_key`: the write has no verified
 * ask id and Dispatch has no read that names the ask a request key created. The draw opens no
 * other ask and never matches one by its text. `original_auth_scope`: only the login that first
 * attempted the write can send a subsequent attempt or verify its saved receipt.
 * `ask_answer_history`: the ask was read without `include=thread`, so its earliest direct
 * answer is unknown.
 */
export type SampleRecoveryNeed =
  | "dispatch_ask_by_request_key"
  | "original_auth_scope"
  | "ask_answer_history";

export interface SampleBlocked {
  wakeId: string;
  identity: SampleIdentity;
  ask: string | null;
  needs: SampleRecoveryNeed;
}

export interface SampleWakeResult {
  wakeId: string;
  /** This wake's selected draws. */
  selected: SampleIdentity[];
  /** Asks whose receipt this wake recorded. */
  opened: OpenedSample[];
  /** Owner answers this wake recorded. */
  answers: SampleAnswer[];
  /** Asks this wake recorded as voided: their question changed after they opened. */
  voided: string[];
  /** Selected draws with no commitment whose revision is no longer a candidate. */
  lapsed: SampleIdentity[];
  /** Draws that still have no recorded ask after this wake. */
  pending: SampleIdentity[];
  /** Draws and asks that cannot move until the capability they name exists. */
  blocked: SampleBlocked[];
}

export interface SampleWakePorts {
  /**
   * The private journal. The caller holds it for the whole wake: no other wake or decide gate
   * writes to it in between, and each append is durable before it returns.
   */
  journal: {
    read: () => Promise<readonly SampleJournalRecord[]>;
    append: (record: SampleJournalRecord) => Promise<void>;
    nativeOutcome?: (
      key: string,
      authScope: string,
      issue: string
    ) => Promise<Exclude<SampleOpenOutcome, { status: "refused" }> | undefined>;
  };
  dispatch: {
    /**
     * Sends the ask under `Idempotency-Key: key` through the attested Dispatch transport.
     */
    open: (ask: NeutralSampleAsk, key: string) => Promise<SampleOpenOutcome>;
    /** Reads `GET /api/v2/asks/{id}?include=thread`. */
    read: (id: string) => Promise<unknown>;
  };
  now?: () => string;
  random?: () => number;
}

export interface SampleWake {
  wakeId: string;
  wokeAt: string;
  share: number;
  owner: string;
  issue: string;
  /** The signed-in Dispatch login that sends `dispatch.open`; Dispatch keeps keys per login. */
  authScope: string;
  session: string;
  candidates: readonly SampleCandidate[];
  /** Deliver the journal's existing selections without creating or recovering a draw. */
  recordedOnly?: true;
}
