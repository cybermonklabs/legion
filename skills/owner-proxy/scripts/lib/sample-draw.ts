import { createHash } from "node:crypto";
import { asObject, field, isStrings, stringField } from "./json.ts";

export type ShadowKind = (typeof SHADOW_KINDS)[number];
const SAMPLE_AGES = ["under_1h", "1h_to_24h", "24h_or_more"] as const;
const SAMPLE_SOURCES = ["dispatch", "github"] as const;
const SAMPLE_VERDICTS = ["act", "hold", "cannot_judge"] as const;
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
  question: string;
  options: string[];
  multiple?: boolean;
  verdict: { choice: string; text: string; category?: SampleVerdict };
  verdictEntry?: string;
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
  | { type: "landed"; wakeId: string; identity: SampleIdentity; key: string; attempt: number }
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
 * `landed`: the write landed with no answer to replay (409 KEY_COMMITTED, ANSWER_NOT_KEPT).
 * `refused`: the shared post budget refused before the request left the machine. A throw means
 * the outcome is unknown.
 */
export type SampleOpenOutcome =
  | { status: "opened"; id: string }
  | { status: "landed" }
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
  landed: Set<string>;
  refusals: Set<string>;
}

/**
 * What a blocked draw or ask waits for. `dispatch_ask_by_request_key`: the request key landed
 * without an ask id, or its replay window passed with the outcome unknown, and Dispatch has no
 * read that names the ask a request key created; the draw opens no other ask and never matches
 * one by its text. `original_auth_scope`: the key belongs to the login that first sent it, so
 * only that login may replay it. `ask_answer_history`: the ask was read without
 * `include=thread`, so its earliest direct answer is unknown.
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
  };
  dispatch: {
    /**
     * Sends the ask under `Idempotency-Key: key` through the shared post budget, which charges
     * a slot only for a request it lets leave the machine.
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
}

const KEY_REPLAY_WINDOW_MS = 23 * 60 * 60 * 1000;
const ASK_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const RECORD_TYPES: readonly unknown[] = [
  "population",
  "selection",
  "fixed",
  "opening",
  "opened",
  "answer",
  "voided",
  "landed",
  "refused",
];

function nonEmpty(value: unknown): value is string {
  return typeof value === "string" && value !== "";
}

function sameLogin(left: string, right: string): boolean {
  return left !== "" && left.toLowerCase() === right.toLowerCase();
}

function validIdentity(value: unknown): value is SampleIdentity {
  const kind = field(value, "kind");
  return (
    nonEmpty(field(value, "key")) &&
    nonEmpty(field(value, "revision")) &&
    SHADOW_KINDS.some((name) => name === kind)
  );
}

export function sampleIdentityKey(identity: SampleIdentity): string {
  if (!validIdentity(identity))
    throw new Error("A sampling identity needs a key, kind and revision");
  return JSON.stringify([identity.kind, identity.key, identity.revision]);
}

function identityOf({ key, kind, revision }: SampleIdentity): SampleIdentity {
  return { key, kind, revision };
}

function drawKey(wakeId: string, item: SampleIdentity): string {
  return JSON.stringify([wakeId, sampleIdentityKey(item)]);
}

function journalDraw(wakeId: unknown, identity: unknown): string | null {
  return nonEmpty(wakeId) && validIdentity(identity) ? drawKey(wakeId, identity) : null;
}

function attemptKey(draw: string, attempt: number): string {
  return JSON.stringify([draw, attempt]);
}

function policyKey(mode: unknown, share: unknown): string {
  return JSON.stringify([mode, share]);
}

function samplingAge(arrivedAt: string, wokeAt: string): EligibleSample["age"] {
  const hours = (Date.parse(wokeAt) - Date.parse(arrivedAt)) / 3_600_000;
  if (!(hours >= 0)) throw new Error("An eligible sample must arrive by its sampling wake");
  if (hours < 1) return "under_1h";
  if (hours < 24) return "1h_to_24h";
  return "24h_or_more";
}

function checkShare(share: number) {
  if (!Number.isFinite(share) || share < 0 || share > 1) {
    throw new Error("The sample share needs a number from 0 to 1");
  }
}

export function samplingPopulationIndex(record: SamplingPopulation) {
  if (!record.wakeId || !Number.isFinite(Date.parse(record.wokeAt))) {
    throw new Error("A sampling population needs a wake identity and time");
  }
  checkShare(record.share);
  const items = new Map<string, EligibleSample>();
  const keys = new Set<string>();
  for (const item of record.eligible) {
    const id = sampleIdentityKey(item);
    const key = JSON.stringify([item.kind, item.key]);
    if (keys.has(key)) throw new Error(`Duplicated eligible sample ${item.key}`);
    if (
      !SAMPLE_SOURCES.includes(item.source) ||
      !SAMPLE_VERDICTS.includes(item.verdict) ||
      (item.mode !== "shadow" && item.mode !== "decide") ||
      item.age !== samplingAge(item.arrivedAt, record.wokeAt)
    ) {
      throw new Error(`Invalid eligible sample strata for ${item.key}`);
    }
    keys.add(key);
    items.set(id, item);
  }
  return items;
}

function samplingPopulation(wake: {
  wakeId: string;
  wokeAt: string;
  share: number;
  items: readonly SamplingItem[];
}): SamplingPopulation {
  const { wakeId, wokeAt, share } = wake;
  const population: SamplingPopulation = {
    type: "population",
    wakeId,
    wokeAt,
    share,
    eligible: wake.items.map(
      ({ key, kind, revision, project, mode, source, arrivedAt, verdict }) => ({
        key,
        kind,
        revision,
        ...(project === undefined ? {} : { project }),
        mode,
        source,
        arrivedAt,
        age: samplingAge(arrivedAt, wokeAt),
        verdict: verdict.category,
      })
    ),
  };
  samplingPopulationIndex(population);
  return population;
}

export async function recordSampleWake(
  wake: { wakeId: string; wokeAt: string; share: number; items: readonly SamplingItem[] },
  persistPrivate: (record: SamplingRecord) => Promise<void>,
  random = Math.random
): Promise<(SamplingItem & { samplingWakeId: string })[]> {
  const items = wake.items.map((item) => structuredClone(item));
  await persistPrivate(samplingPopulation({ ...wake, items }));
  const selected = chooseSamples(items, wake.share, random).map(({ item }) => ({
    ...item,
    samplingWakeId: wake.wakeId,
  }));
  await persistPrivate({
    type: "selection",
    wakeId: wake.wakeId,
    selected: selected.map(identityOf),
  });
  return selected;
}

export function chooseSamples<T>(items: readonly T[], share: number, random = Math.random) {
  checkShare(share);
  const draws = items.map((item) => ({ item, draw: random() }));
  if (draws.some(({ draw }) => !(0 <= draw && draw < 1))) throw new Error("Invalid sample draw");
  return draws.filter(({ draw }) => draw < share);
}

export function fixSample(item: SampleItem, fixedAt: string): FixedSample {
  if (!item.key || !item.revision || !(Date.parse(item.arrivedAt) <= Date.parse(fixedAt))) {
    throw new Error("A sample commitment needs its item, revision and ordered source times");
  }
  const fixed = structuredClone(item);
  const hash = createHash("sha256")
    .update(
      JSON.stringify({
        item: fixed.key,
        kind: fixed.kind,
        project: fixed.project,
        revision: fixed.revision,
        source: fixed.source,
        question: fixed.question,
        options: fixed.options,
        multiple: fixed.multiple,
        arrivedAt: fixed.arrivedAt,
        fixedAt,
        choice: fixed.verdict.choice,
        text: fixed.verdict.text,
        category: fixed.verdict.category,
        verdictEntry: fixed.verdictEntry,
        mode: fixed.mode,
        samplingWakeId: fixed.samplingWakeId,
      })
    )
    .digest("hex");
  return { item: fixed, fixedAt, hash };
}

function storedCommitment(sample: FixedSample, saved: FixedSample | undefined): FixedSample {
  if (
    !saved ||
    saved.hash !== sample.hash ||
    fixSample(saved.item, saved.fixedAt).hash !== sample.hash
  ) {
    throw new Error("The stored sample commitment does not match");
  }
  return saved;
}

export async function openSample(
  sample: FixedSample,
  persistAndReadBack: (entry: FixedSample) => Promise<FixedSample>,
  open: (ask: {
    item: string;
    revision: string;
    question: string;
    options: string[];
  }) => Promise<{ ask: string; openedAt: string }>
): Promise<OpenedSample> {
  const saved = storedCommitment(sample, await persistAndReadBack(structuredClone(sample)));
  const { key, revision, question, options } = saved.item;
  const response = await open({ item: key, revision, question, options: [...options] });
  if (!response.ask || !(Date.parse(saved.fixedAt) < Date.parse(response.openedAt))) {
    throw new Error("The sample ask must open after its stored commitment");
  }
  return { ...saved, ...response };
}

export function sampleChoice(selected: readonly string[], text: string | null): string {
  if (selected.length === 1) return selected[0] ?? "";
  if (selected.length > 1) return JSON.stringify([...selected].sort());
  return text?.trim() ?? "";
}

function neutralSampleAsk(item: SampleItem, owner: string, issue: string): NeutralSampleAsk {
  return {
    issue,
    kind: "question",
    asked_of: owner,
    question: item.question,
    options: item.options.map((label) => ({ label })),
    multiple: item.multiple ?? false,
  };
}

function sampleRequestKey(wakeId: string, identity: SampleIdentity): string {
  const digest = createHash("sha256")
    .update(JSON.stringify(["owner-proxy-sample", wakeId, sampleIdentityKey(identity)]))
    .digest("hex");
  return `owner-proxy.${digest}`;
}

function canonical(value: unknown): string {
  return JSON.stringify(value, (_key, part: unknown) => {
    const object = asObject(part);
    if (!object) return part;
    return Object.fromEntries(Object.entries(object).sort(([a], [b]) => (a < b ? -1 : 1)));
  });
}

function validCandidate(item: SampleItem): boolean {
  const verdict = asObject(item.verdict);
  const category = verdict?.category;
  return (
    validIdentity(item) &&
    typeof item.question === "string" &&
    isStrings(item.options) &&
    (item.multiple === undefined || typeof item.multiple === "boolean") &&
    (item.project === undefined || typeof item.project === "string") &&
    SAMPLE_SOURCES.some((source) => source === item.source) &&
    Number.isFinite(Date.parse(item.arrivedAt)) &&
    (item.mode === "shadow" || item.mode === "decide") &&
    typeof verdict?.choice === "string" &&
    typeof verdict.text === "string" &&
    SAMPLE_VERDICTS.some((name) => name === category) &&
    nonEmpty(item.verdictEntry)
  );
}

function commitmentFits(sample: FixedSample, row: EligibleSample, wakeId: string, wokeAt: string) {
  const { item } = sample;
  return (
    validCandidate(item) &&
    item.samplingWakeId === wakeId &&
    row.project === item.project &&
    row.source === item.source &&
    row.arrivedAt === item.arrivedAt &&
    row.mode === item.mode &&
    row.verdict === item.verdict.category &&
    nonEmpty(sample.fixedAt) &&
    Date.parse(wokeAt) <= Date.parse(sample.fixedAt) &&
    nonEmpty(sample.hash) &&
    fixSample(item, sample.fixedAt).hash === sample.hash
  );
}

function requestFits(request: NeutralSampleAsk, item: SampleItem): boolean {
  const { issue, asked_of: owner } = asObject(request) ?? {};
  return (
    nonEmpty(issue) &&
    nonEmpty(owner) &&
    canonical(request) === canonical(neutralSampleAsk(item, owner, issue))
  );
}

function askRefFits(ask: unknown, issue: string): ask is string {
  const prefix = `dispatch://${issue}/ask/`;
  return typeof ask === "string" && ask.startsWith(prefix) && ASK_ID.test(ask.slice(prefix.length));
}

function answerFits(answer: SampleAnswer, draw: OpenedSampleDraw): boolean {
  const actor = asObject(answer?.actor);
  return (
    asObject(answer) !== null &&
    answer.ask === draw.sample.ask &&
    actor?.kind === "user" &&
    actor.act == null &&
    nonEmpty(answer.user) &&
    sameLogin(answer.user, draw.request.asked_of) &&
    nonEmpty(actor.id) &&
    sameLogin(actor.id, answer.user) &&
    nonEmpty(answer.at) &&
    Date.parse(draw.sample.openedAt) < Date.parse(answer.at) &&
    nonEmpty(answer.choice)
  );
}

/** Reads every record, refusing a journal that is malformed, contradictory or out of order. */
export function readSampleJournal(records: readonly SampleJournalRecord[]): SampleJournal {
  for (const [index, record] of records.entries()) {
    if (!RECORD_TYPES.includes(asObject(record)?.type)) {
      throw new Error(`Unknown sample journal record at position ${index}`);
    }
  }
  const sampling: SamplingRecord[] = [];
  const populations: SampleJournal["populations"] = new Map();
  const homes = new Map<string, string>();
  for (const record of records) {
    if (record.type !== "population") continue;
    if (!nonEmpty(record.wakeId) || populations.has(record.wakeId)) {
      throw new Error(`Duplicated sampling wake ${record.wakeId}`);
    }
    const eligible = samplingPopulationIndex(record);
    for (const [id, row] of eligible) {
      const policy = JSON.stringify([id, policyKey(row.mode, record.share)]);
      const home = homes.get(policy);
      if (home !== undefined) {
        throw new Error(
          `Sample item ${id} is drawn under one policy in wakes ${home} and ${record.wakeId}`
        );
      }
      homes.set(policy, record.wakeId);
    }
    populations.set(record.wakeId, { record, eligible });
    sampling.push(record);
  }

  const selections = new Map<string, readonly SampleIdentity[]>();
  const selected = new Map<string, EligibleSample>();
  const selectedIn = new Map<string, string>();
  for (const record of records) {
    if (record.type !== "selection") continue;
    const wake = populations.get(record.wakeId);
    if (!wake || selections.has(record.wakeId) || !Array.isArray(record.selected)) {
      throw new Error(`Selection without a distinct preceding population for ${record.wakeId}`);
    }
    const chosen = new Set<string>();
    for (const draw of record.selected) {
      const id = sampleIdentityKey(draw);
      const row = wake.eligible.get(id);
      if (!row || chosen.has(id)) {
        throw new Error(`Ineligible or duplicated selected item ${draw.key} in ${record.wakeId}`);
      }
      const home = selectedIn.get(id);
      if (home !== undefined) {
        throw new Error(`Sample item ${id} is selected in wakes ${home} and ${record.wakeId}`);
      }
      selectedIn.set(id, record.wakeId);
      chosen.add(id);
      selected.set(drawKey(record.wakeId, draw), row);
    }
    const { share } = wake.record;
    if ((share === 0 && chosen.size > 0) || (share === 1 && chosen.size !== wake.eligible.size)) {
      throw new Error(`Selection contradicts the configured share in ${record.wakeId}`);
    }
    selections.set(record.wakeId, record.selected.map(identityOf));
    sampling.push(record);
  }

  const fixed = new Map<string, FixedSample>();
  for (const record of records) {
    if (record.type !== "fixed") continue;
    const item =
      asObject(record.sample) && asObject(record.sample.item) ? record.sample.item : null;
    const key = journalDraw(record.wakeId, item);
    const row = key ? selected.get(key) : undefined;
    const wake = populations.get(record.wakeId);
    if (
      !key ||
      !row ||
      !wake ||
      fixed.has(key) ||
      !commitmentFits(record.sample, row, record.wakeId, wake.record.wokeAt)
    ) {
      throw new Error(`Invalid or duplicated sample commitment for ${item?.key}`);
    }
    fixed.set(key, record.sample);
  }

  const openings = new Map<string, SampleRequest[]>();
  for (const record of records) {
    if (record.type !== "opening") continue;
    const key = journalDraw(record.wakeId, record.identity);
    const sample = key ? fixed.get(key) : undefined;
    if (
      !key ||
      !sample ||
      sample.hash !== record.hash ||
      record.key !== sampleRequestKey(record.wakeId, record.identity) ||
      !Number.isSafeInteger(record.attempt) ||
      record.attempt < 1 ||
      !nonEmpty(record.session) ||
      !nonEmpty(record.authScope) ||
      !(Date.parse(sample.fixedAt) <= Date.parse(record.at)) ||
      !requestFits(record.request, sample.item) ||
      openings.get(key)?.some(({ attempt }) => attempt === record.attempt)
    ) {
      throw new Error(
        `Sample request for ${record.identity?.key} does not match its stored commitment`
      );
    }
    openings.set(key, [...(openings.get(key) ?? []), record]);
  }
  for (const attempts of openings.values()) {
    attempts.sort((left, right) => left.attempt - right.attempt);
    const [first] = attempts;
    if (
      attempts.some(
        (attempt, index) =>
          attempt.attempt !== index + 1 ||
          attempt.authScope !== first?.authScope ||
          attempt.request.issue !== first.request.issue ||
          attempt.request.asked_of !== first.request.asked_of
      )
    ) {
      throw new Error(`Sample requests for ${first?.identity.key} are not one numbered request`);
    }
  }

  const refusals = new Set<string>();
  for (const record of records) {
    if (record.type !== "refused") continue;
    const key = journalDraw(record.wakeId, record.identity);
    const attempt = key
      ? openings
          .get(key)
          ?.find(({ attempt, key: sent }) => attempt === record.attempt && sent === record.key)
      : undefined;
    if (
      !key ||
      !attempt ||
      refusals.has(attemptKey(key, attempt.attempt)) ||
      !nonEmpty(record.reason)
    ) {
      throw new Error(`Refused sample request ${record.key} has no single recorded attempt`);
    }
    refusals.add(attemptKey(key, attempt.attempt));
  }
  const sent = (key: string) =>
    (openings.get(key) ?? []).filter(({ attempt }) => !refusals.has(attemptKey(key, attempt)));

  const opened: OpenedSampleDraw[] = [];
  const openedDraws = new Set<string>();
  const asks = new Map<string, OpenedSampleDraw>();
  for (const record of records) {
    if (record.type !== "opened") continue;
    const key = journalDraw(record.wakeId, record.identity);
    const sample = key ? fixed.get(key) : undefined;
    const attempts = key ? sent(key) : [];
    const request = key ? openings.get(key)?.[0]?.request : undefined;
    if (
      !key ||
      !sample ||
      !request ||
      sample.hash !== record.hash ||
      !attempts.some(
        ({ session, at }) =>
          session === record.session && Date.parse(at) <= Date.parse(record.openedAt)
      ) ||
      openedDraws.has(key) ||
      asks.has(record.ask) ||
      !askRefFits(record.ask, request.issue) ||
      !(Date.parse(sample.fixedAt) < Date.parse(record.openedAt)) ||
      !Number.isSafeInteger(record.openedEventId) ||
      record.openedEventId <= 0
    ) {
      throw new Error(`Sample ask ${record.ask} has no matching stored commitment`);
    }
    const draw: OpenedSampleDraw = {
      wakeId: record.wakeId,
      sample: { ...sample, ask: record.ask, openedAt: record.openedAt },
      session: record.session,
      request,
      openedEventId: record.openedEventId,
    };
    openedDraws.add(key);
    asks.set(record.ask, draw);
    opened.push(draw);
  }

  const landed = new Set<string>();
  for (const record of records) {
    if (record.type !== "landed") continue;
    const key = journalDraw(record.wakeId, record.identity);
    const attempts = key ? (openings.get(key) ?? []) : [];
    const first = attempts[0];
    if (
      !key ||
      !first ||
      record.key !== first.key ||
      landed.has(key) ||
      openedDraws.has(key) ||
      record.attempt !== attempts.at(-1)?.attempt ||
      !sent(key).some(({ attempt }) => attempt === record.attempt)
    ) {
      throw new Error(`Landed sample request ${record.key} has no single unopened request`);
    }
    landed.add(key);
  }

  const answers: SampleAnswer[] = [];
  const settled = new Set<string>();
  for (const record of records) {
    if (record.type !== "answer" && record.type !== "voided") continue;
    const draw = asks.get(record.ask);
    if (
      !draw ||
      settled.has(record.ask) ||
      !(record.type === "voided" ? nonEmpty(record.reason) : answerFits(record.answer, draw))
    ) {
      throw new Error(`Sample ${record.type} for ${record.ask} has no single opened ask`);
    }
    settled.add(record.ask);
    if (record.type === "answer") answers.push(record.answer);
  }

  return {
    records: sampling,
    populations,
    selections,
    fixed,
    openings,
    opened,
    answers,
    settled,
    landed,
    refusals,
  };
}

/**
 * Where a revision stands: `selected` in any wake (its one ask governs under every policy),
 * `pending` in a wake whose selection is not recorded yet, `unselected` in a completed draw
 * under `policy`, or `undrawn` under it.
 */
function drawStatus(journal: SampleJournal, id: string, policy: string) {
  let pending = false;
  let drawn = false;
  for (const [wakeId, { record, eligible }] of journal.populations) {
    const row = eligible.get(id);
    if (!row) continue;
    const selected = journal.selections.get(wakeId);
    if (!selected) pending = true;
    else if (selected.some((item) => sampleIdentityKey(item) === id)) return "selected";
    else if (policyKey(row.mode, record.share) === policy) drawn = true;
  }
  if (pending) return "pending";
  return drawn ? "unselected" : "undrawn";
}

/**
 * The decide gate. It releases an act (`unselected`) only for a revision drawn and not selected
 * under the policy that governs the act now. A revision selected under any policy stays
 * `selected`, so its existing ask governs.
 */
export function sampleDecision(
  records: readonly SampleJournalRecord[],
  identity: SampleIdentity,
  policy: SamplePolicy
): "undrawn" | "selected" | "unselected" {
  const journal = readSampleJournal(records);
  checkShare(policy?.share);
  if (policy.mode !== "shadow" && policy.mode !== "decide") {
    throw new Error("The decide gate needs the sampling mode that governs the act");
  }
  const status = drawStatus(
    journal,
    sampleIdentityKey(identity),
    policyKey(policy.mode, policy.share)
  );
  return status === "pending" ? "undrawn" : status;
}

function checkWake(wake: SampleWake) {
  checkShare(wake.share);
  const names = [wake.wakeId, wake.owner, wake.issue, wake.authScope, wake.session];
  if (!names.every(nonEmpty) || !Number.isFinite(Date.parse(wake.wokeAt))) {
    throw new Error("A sample wake needs its wake, owner, issue, auth scope, session and time");
  }
  for (const item of wake.candidates) {
    if (!validCandidate(item)) throw new Error(`Invalid sample candidate ${item?.key}`);
  }
}

/**
 * Checks a Dispatch read against the draw's request. Its author must be a session that sent an
 * attempt at or before the ask's creation time.
 */
function askReceipt(
  row: Record<string, unknown> | null,
  id: string,
  request: NeutralSampleAsk,
  writers: readonly { session: string; at: string }[],
  fixedAt: string
) {
  const ask = `dispatch://${request.issue}/ask/${id}`;
  const openedAt = stringField(row, "created_at");
  const openedEventId = field(row, "opened_event_id");
  const session = stringField(field(row, "author"), "id");
  if (
    !row ||
    !ASK_ID.test(id) ||
    row.id !== id ||
    row.ref !== ask ||
    row.issue_key !== request.issue ||
    stringField(row.author, "kind") !== "session" ||
    !writers.some(
      (writer) => writer.session === session && Date.parse(writer.at) <= Date.parse(openedAt)
    ) ||
    !(Date.parse(fixedAt) < Date.parse(openedAt)) ||
    typeof openedEventId !== "number" ||
    !Number.isSafeInteger(openedEventId) ||
    openedEventId <= 0
  ) {
    throw new Error(`Dispatch ask ${id} is not the sample ask its request key opened`);
  }
  return { ask, openedAt, openedEventId, session, row };
}

function directAnswer(entry: unknown, { request, sample }: OpenedSampleDraw): SampleAnswer | null {
  const answer = asObject(entry);
  const user = stringField(answer, "user");
  const selected = answer?.selected ?? [];
  const text = answer?.text ?? null;
  const at = stringField(answer, "at");
  const labels = request.options.map(({ label }) => label);
  if (
    !answer ||
    answer.act != null ||
    !sameLogin(user, request.asked_of) ||
    !isStrings(selected) ||
    selected.some((label) => !labels.includes(label)) ||
    new Set(selected).size !== selected.length ||
    (!request.multiple && selected.length > 1) ||
    (text !== null && typeof text !== "string") ||
    (!selected.length && !(typeof text === "string" && text.trim())) ||
    !(Date.parse(sample.openedAt) < Date.parse(at))
  ) {
    return null;
  }
  const choice = sampleChoice(selected, typeof text === "string" ? text : null);
  return { ask: sample.ask, actor: { kind: "user", id: user }, user, at, choice };
}

type SampleCapture =
  | { state: "voided"; reason: string }
  | { state: "answered"; answer: SampleAnswer }
  | { state: "pending"; needs?: SampleRecoveryNeed };

function captureAnswer(row: Record<string, unknown>, draw: OpenedSampleDraw): SampleCapture {
  const { request } = draw;
  const options = row.options;
  if (
    row.kind !== request.kind ||
    row.question !== request.question ||
    row.multiple !== request.multiple ||
    row.edited_at != null ||
    !Array.isArray(options) ||
    options.length !== request.options.length ||
    options.some(
      (option, index) =>
        field(option, "label") !== request.options[index]?.label ||
        stringField(option, "description") !== ""
    )
  ) {
    return { state: "voided", reason: "The ask's question or options changed after it opened" };
  }
  const history = field(row.thread, "answers");
  if (!Array.isArray(history)) return { state: "pending", needs: "ask_answer_history" };
  let earliest: SampleAnswer | null = null;
  for (const entry of history) {
    const answer = directAnswer(entry, draw);
    if (answer && (!earliest || Date.parse(answer.at) < Date.parse(earliest.at))) earliest = answer;
  }
  return earliest ? { state: "answered", answer: earliest } : { state: "pending" };
}

export async function runSampleWake(
  wake: SampleWake,
  ports: SampleWakePorts
): Promise<SampleWakeResult> {
  const { journal, dispatch } = ports;
  const now = ports.now ?? (() => new Date().toISOString());
  const random = ports.random ?? Math.random;
  const prior = readSampleJournal(await journal.read());
  checkWake(wake);
  const fresh = wake.candidates.filter(
    (item) =>
      drawStatus(prior, sampleIdentityKey(item), policyKey(item.mode, wake.share)) === "undrawn"
  );
  if (fresh.length && prior.populations.has(wake.wakeId)) {
    const keys = fresh.map(({ key }) => key).join(", ");
    throw new Error(`Sampling wake ${wake.wakeId} already recorded its population; not ${keys}`);
  }
  for (const [wakeId, { record }] of prior.populations) {
    if (prior.selections.has(wakeId)) continue;
    const drawn = chooseSamples(record.eligible, record.share, random);
    const selected = drawn.map(({ item }) => identityOf(item));
    await journal.append({ type: "selection", wakeId, selected });
  }
  if (fresh.length) {
    const { wakeId, wokeAt, share } = wake;
    const persist = (record: SamplingRecord) => journal.append(record);
    await recordSampleWake({ wakeId, wokeAt, share, items: fresh }, persist, random);
  }

  const state = readSampleJournal(await journal.read());
  const candidates = new Map(wake.candidates.map((item) => [sampleIdentityKey(item), item]));
  const openedDraws = new Set(
    state.opened.map(({ wakeId, sample }) => drawKey(wakeId, sample.item))
  );
  const result: SampleWakeResult = {
    wakeId: wake.wakeId,
    selected: [],
    opened: [],
    answers: [],
    voided: [],
    lapsed: [],
    pending: [],
    blocked: [],
  };
  const failures: unknown[] = [];

  const settle = async (draw: OpenedSampleDraw, row: Record<string, unknown>) => {
    const { ask } = draw.sample;
    const capture = captureAnswer(row, draw);
    if (capture.state === "voided") {
      await journal.append({ type: "voided", ask, reason: capture.reason });
      result.voided.push(ask);
    } else if (capture.state === "answered") {
      await journal.append({ type: "answer", ask, answer: capture.answer });
      result.answers.push(capture.answer);
    } else if (capture.needs) {
      const identity = identityOf(draw.sample.item);
      result.blocked.push({ wakeId: draw.wakeId, identity, ask, needs: capture.needs });
    }
  };

  const advance = async (wakeId: string, identity: SampleIdentity, key: string) => {
    let commitment = state.fixed.get(key);
    if (!commitment) {
      const id = sampleIdentityKey(identity);
      const item = candidates.get(id);
      const row = state.populations.get(wakeId)?.eligible.get(id);
      if (
        !item ||
        !row ||
        row.project !== item.project ||
        row.source !== item.source ||
        row.arrivedAt !== item.arrivedAt ||
        row.mode !== item.mode ||
        row.verdict !== item.verdict.category
      ) {
        result.lapsed.push(identity);
        return;
      }
      const sample = fixSample({ ...item, samplingWakeId: wakeId }, now());
      await journal.append({ type: "fixed", wakeId, sample: structuredClone(sample) });
      commitment = storedCommitment(sample, readSampleJournal(await journal.read()).fixed.get(key));
    }
    const attempts = state.openings.get(key) ?? [];
    const first = attempts[0];
    const reached = attempts.filter(({ attempt }) => !state.refusals.has(attemptKey(key, attempt)));
    const blocked = (needs: SampleRecoveryNeed) => {
      result.pending.push(identity);
      result.blocked.push({ wakeId, identity, ask: null, needs });
    };
    if (state.landed.has(key)) return blocked("dispatch_ask_by_request_key");
    const at = now();
    const since = Math.min(...reached.map((sent) => Date.parse(sent.at)));
    if (reached.length && !(Date.parse(at) - since < KEY_REPLAY_WINDOW_MS)) {
      return blocked("dispatch_ask_by_request_key");
    }
    if (first && first.authScope !== wake.authScope) return blocked("original_auth_scope");
    const owner = first?.request.asked_of ?? wake.owner;
    const request = neutralSampleAsk(commitment.item, owner, first?.request.issue ?? wake.issue);
    const requestKey = sampleRequestKey(wakeId, identity);
    const attempt = attempts.length + 1;
    await journal.append({
      type: "opening",
      wakeId,
      identity,
      attempt,
      hash: commitment.hash,
      key: requestKey,
      request,
      authScope: wake.authScope,
      session: wake.session,
      at,
    });
    const outcome = await dispatch.open(request, requestKey);
    if (outcome?.status === "refused") {
      const reason = nonEmpty(outcome.reason) ? outcome.reason : "The shared post budget refused";
      await journal.append({ type: "refused", wakeId, identity, key: requestKey, attempt, reason });
      result.pending.push(identity);
      return;
    }
    if (outcome?.status === "landed") {
      await journal.append({ type: "landed", wakeId, identity, key: requestKey, attempt });
      return blocked("dispatch_ask_by_request_key");
    }
    if (outcome?.status !== "opened" || typeof outcome.id !== "string") {
      throw new Error(`Dispatch gave no outcome for sample request ${requestKey}`);
    }
    const { id } = outcome;
    const writers = [...reached, { session: wake.session, at }];
    const read = asObject(await dispatch.read(id));
    const receipt = askReceipt(read, id, request, writers, commitment.fixedAt);
    await journal.append({
      type: "opened",
      wakeId,
      identity,
      hash: commitment.hash,
      ask: receipt.ask,
      session: receipt.session,
      openedAt: receipt.openedAt,
      openedEventId: receipt.openedEventId,
    });
    const sample = { ...commitment, ask: receipt.ask, openedAt: receipt.openedAt };
    result.opened.push(sample);
    const { openedEventId, session, row } = receipt;
    await settle({ wakeId, sample, session, request, openedEventId }, row);
  };

  for (const [wakeId, selected] of state.selections) {
    for (const identity of selected) {
      if (wakeId === wake.wakeId) result.selected.push(identity);
      const key = drawKey(wakeId, identity);
      if (openedDraws.has(key)) continue;
      try {
        await advance(wakeId, identity, key);
      } catch (error) {
        failures.push(error);
      }
    }
  }

  for (const draw of state.opened) {
    if (state.settled.has(draw.sample.ask)) continue;
    try {
      const id = draw.sample.ask.slice(draw.sample.ask.lastIndexOf("/") + 1);
      const read = asObject(await dispatch.read(id));
      const { sample, request, session } = draw;
      // The journal already checked this receipt's writer and order; the read must still name it.
      const writer = { session, at: sample.fixedAt };
      const receipt = askReceipt(read, id, request, [writer], sample.fixedAt);
      if (receipt.openedAt !== sample.openedAt || receipt.openedEventId !== draw.openedEventId) {
        throw new Error(`Dispatch ask ${id} no longer matches its recorded receipt`);
      }
      await settle(draw, receipt.row);
    } catch (error) {
      failures.push(error);
    }
  }

  if (failures.length) {
    const reasons = failures.map((error) => (error instanceof Error ? error.message : error));
    throw new AggregateError(failures, `Sampling failed: ${reasons.join("; ")}`);
  }
  return result;
}
