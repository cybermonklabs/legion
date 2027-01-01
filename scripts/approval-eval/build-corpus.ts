import { createHash } from "node:crypto";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import {
  CannotRunError,
  listOf,
  numberOf,
  optionsOf,
  outDirectory,
  recordOf,
  type SnapshotReserve,
  stringOf,
  UsageError,
  verdictOf,
} from "./corpus-io";
import { type DispatchEvent, dispatchRepliesOf, isOwnerAct, pageEventLog } from "./dispatch-read";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";
import {
  CLAIM_RUN_VARIABLE,
  claimRunOf,
  type IssueParents,
  noteAskRoot,
  noteIssueParent,
  REGISTRATION,
  REPOSITORY_ROOT,
  RESERVE_LIST_SHA256,
  RESERVE_LIST_THROUGH,
  RESERVE_VARIABLE,
  type ReserveAccess,
  reserveAccessOf,
  reserveOf,
  treeRootOf,
} from "./reserve";
import { TREES_FILE, TREES_VERSION, TreeLog, type TreesFile } from "./trees";

/**
 * Builds the corpus of one person's approval decisions: every ask that person answered, up to a
 * pinned event id, with the facts the answer could have turned on.
 *
 * The source is Dispatch's own event log, walked once from the start through the pin, so a build
 * pinned to the same id reads the same events however much the log grew since. A person's own
 * answer is the rule Dispatch itself reads answers back with (`answerEventsQuery` in
 * `packages/envoy/internal/dispatch/api/asks.go`), excluding token-authored acts: a user actor
 * without `act`, whose id matches both the named answerer and this person. A document
 * settlement can write the same answer again under its editor, so the repeats of one answer (its
 * ask and its own `at`) collapse to the earliest event; an answer the person changed carries a
 * later `at` and is a second case.
 *
 * The same walk reads each issue's `parent` as every whole-issue event records it, so each case
 * carries the root of its issue's tree at its ask's first opening and at the build's pinned event.
 * The reserve of INFRA-2897's next final test reads them (`reserve.ts`). While the reserve holds,
 * the build writes none of its cases to `corpus.jsonl`, only their count to `snapshot.json`, so no
 * read of the file, by a command here or by anything else, meets a reserved case or its answer;
 * only a build under a read `claim.ts` registers (the claim run's own build) writes them
 * (`writeCorpus`). The walk also keeps every parent link any of those events recorded, every
 * ask's first opening and every change of a parent, and writes them by tree to `trees.json` for
 * each tree that holds a case (`trees.ts`): the claim's draw groups by those trees (the reserve's
 * item 6).
 *
 * Nothing it writes goes into this repository: `--out` is an absolute path outside the workspace,
 * since a corpus of a production log is large and the workspace is snapshotted whole.
 */

const USAGE = `usage: bun scripts/approval-eval/build-corpus.ts --person <login> --out <dir> \\
  [--through <event id>]

Builds one person's approval corpus from Dispatch's event log.

Options:
  --person <login>     Required. The login whose own answers make the cases.
  --out <dir>          Required. Where corpus.jsonl, snapshot.json, counts.json and trees.json
                       are written. An absolute path outside this repository's workspace.
  --through <event id> The last event of the walk, which pins the build. With none, the log is
                       walked once to learn its newest event id, and that id is the pin.

Environment:
  APPROVAL_EVAL_RESERVE=read:<reference>
                       Writes the reserved cases of INFRA-2897's next final test to corpus.jsonl
                       too, only for a read claim.ts registers with this build's digest. Without
                       it the build leaves them out and records how many in snapshot.json.

Exit status: 0 when the corpus was built, 1 when it holds no case, 2 when the build could not
run.`;

/** The event types a later script may read back from a kept walk. */
const KEPT_TYPES: Readonly<Record<string, true>> = {
  "ask.opened": true,
  "ask.edited": true,
  "ask.handed_back": true,
  "ask.answered": true,
  "ask.resolved": true,
  "artifact.approved": true,
  "artifact.changes_requested": true,
};

/** The person's own working day, which is what an hour of the answer is read against. */
const PACIFIC = "America/Los_Angeles";
const PACIFIC_HOUR = new Intl.DateTimeFormat("en-US", {
  timeZone: PACIFIC,
  hour: "numeric",
  hourCycle: "h23",
});

/** What an ask asked, as the answered event holds it. */
export interface AskOption {
  id: string | null;
  label: string | null;
  description: string | null;
}

/** One document an approval request covered. A request of one document holds exactly one. */
export interface ApprovalDocument {
  artifactId: string | null;
  name: string | null;
  /** The active target recorded at the decision, not today's artifact metadata. */
  version: number | null;
  /** The version most recently handed to the reviewer, which may trail the active target. */
  requestedVersion: number | null;
}

/** What an approval ask asked to approve: its documents, and the artifact the ask hangs on. */
export interface CaseApproval {
  documents: ApprovalDocument[];
  artifactSlug: string | null;
  artifactPrimary: boolean | null;
}

/** What a judge must not see: the facts of the case beside its words. */
export interface CaseConfounds {
  version: number | null;
  answersThatDayBefore: number;
  hourUtc: number;
  hourPacific: number;
  changesAlreadyRequested: boolean;
  priorCasesOnDocument: number;
  caseKind: CaseKind;
}

/** An approval ask asks to approve a version of a document; every other ask is a question. */
export type CaseKind = "approval" | "question";

/** What the person decided on an approval ask, read from the option they chose. */
export type CaseVerdict = "approve" | "request_changes" | "other";

/** One answer of the person: one line of `corpus.jsonl`. */
export interface CaseRow {
  caseId: string;
  eventId: number;
  askId: string;
  issueKey: string | null;
  project: string | null;
  kind: CaseKind;
  questionArtifactId?: string;
  urgency: string | null;
  multiple: boolean;
  question: string | null;
  options: AskOption[];
  selected: string[];
  words: string | null;
  hasWords: boolean;
  askCreatedAt: string | null;
  decisionRequestedAt?: string | null;
  /**
   * The root of the case's issue tree at its ask's first opening, following each issue's `parent`
   * as the log's whole-issue events recorded it up to the `ask.opened` event: null where the ask
   * opened on no issue, the walk found no opening, or the chain could not be followed; absent from
   * a corpus built before the build recorded it. The reserve reads it (`reserve.ts`).
   */
  askTreeRoot?: string | null;
  /**
   * The root of the case's issue tree at the build's pinned event, read the same way: null where
   * the case has no issue or the chain could not be followed, and absent as `askTreeRoot` is.
   */
  issueTreeRoot?: string | null;
  /**
   * Whether `askTreeRoot` is in version 3's list (`RESERVE_LIST_THROUGH` in `reserve.ts`): null
   * where that root is null or the build stopped before the list's event, and absent from a corpus
   * built before the build recorded it. The reserve reads either as not in the list.
   */
  askRootListed?: boolean | null;
  /** Whether `issueTreeRoot` is in version 3's list, read as `askRootListed` is. */
  issueRootListed?: boolean | null;
  answeredAt: string;
  answerBlockId?: string;
  eventCreatedAt: string;
  approval: CaseApproval | null;
  verdict: CaseVerdict | null;
  confounds: CaseConfounds;
}

/** A case before the whole corpus is known, which is what its confounds are counted over. */
export type CaseSeed = Omit<CaseRow, "confounds">;

/** What the build read, so a later run can tell one corpus from another. */
export interface Snapshot {
  person: string;
  throughEventId: number;
  eventsRead: number;
  keptEvents: number;
  readStartedAt: string;
  readFinishedAt: string;
  /** Version 3's list as the build took it from the log, or null when it stopped before. */
  reserveList: ReserveList | null;
  droppedAgentAnswers?: Record<CaseKind, number>;
}

/** Version 3's list as a build took it: the event it was taken at, its sha256, its size. */
export interface ReserveList {
  throughEventId: number;
  sha256: string;
  issues: number;
}

/** The shape of the corpus, by kind and by verdict, and how many cases the reserve holds. */
export interface Counts {
  total: number;
  byKind: Record<CaseKind, number>;
  approvalByVerdict: Record<CaseVerdict, number>;
  withWordsByKind: Record<CaseKind, number>;
  reserved: number;
}

/** The flags as `parseArgs` reads them, before their rules are checked. */
interface Flags {
  person: string;
  out: string;
  through: number | undefined;
}

function readFlags(argv: readonly string[]): Flags {
  let values: { person?: string; out?: string; through?: string };
  try {
    ({ values } = parseArgs({
      args: [...argv],
      options: {
        person: { type: "string" },
        out: { type: "string" },
        through: { type: "string" },
      },
      strict: true,
      allowPositionals: false,
    }));
  } catch {
    // parseArgs names what it refused, so its message is never repeated.
    throw new UsageError(USAGE);
  }
  const person = values.person?.trim();
  const out = values.out?.trim();
  if (!person || !out) throw new UsageError(USAGE);
  let through: number | undefined;
  if (values.through !== undefined) {
    through = Number(values.through.trim());
    if (!Number.isSafeInteger(through) || through <= 0) {
      throw new UsageError(`--through takes an event id, a whole number above zero\n\n${USAGE}`);
    }
  }
  return { person, out, through };
}

function documentOf(value: Record<string, unknown>): ApprovalDocument {
  return {
    artifactId: stringOf(value.artifact_id),
    name: stringOf(value.name),
    version: numberOf(value.version),
    requestedVersion: numberOf(value.requested_version),
  };
}

/**
 * What the request asked to approve. A request covering more than one document lists them under
 * `documents`; a request of one document carries that one in the lead fields of `approval`.
 */
export function approvalOf(payload: Record<string, unknown>): CaseApproval {
  const approval = recordOf(payload.approval);
  const listed = listOf(approval?.documents)
    .map(recordOf)
    .filter((entry): entry is Record<string, unknown> => entry !== null)
    .map(documentOf);
  const documents = listed.length > 0 ? listed : approval ? [documentOf(approval)] : [];
  const artifact = recordOf(payload.approval_artifact);
  return {
    documents,
    artifactSlug: stringOf(artifact?.slug),
    artifactPrimary: typeof artifact?.primary === "boolean" ? artifact.primary : null,
  };
}

export function questionArtifactId(payload: Record<string, unknown>): string | null {
  return (
    stringOf(recordOf(payload.anchor)?.artifact_id) ??
    stringOf(payload.artifact_id) ??
    stringOf(recordOf(payload.anchor_artifact)?.id) ??
    stringOf(recordOf(payload.block_artifact)?.id)
  );
}

/**
 * The person's own answer, excluding an agent acting with the person's token.
 */
export function caseOf(event: DispatchEvent, person: string): CaseSeed | null {
  if (event.type !== "ask.answered") return null;
  const actor = event.actor;
  if (!isOwnerAct(actor, person)) return null;
  const payload = event.payload;
  const answer = recordOf(payload.answer);
  if (answer === null || stringOf(answer.user) !== person) return null;
  const askId = stringOf(payload.id);
  const answeredAt = stringOf(answer.at);
  const answerId = stringOf(answer.id);
  if (askId === null || answeredAt === null) return null;
  const kind: CaseKind = stringOf(payload.kind) === "approval" ? "approval" : "question";
  const artifactId = kind === "question" ? questionArtifactId(payload) : null;
  const options = optionsOf(payload.options);
  const selected = listOf(answer.selected)
    .map(stringOf)
    .filter((entry): entry is string => entry !== null);
  const words = stringOf(answer.text);
  const requestTimes = [payload.created_at, payload.edited_at, payload.asked_of_at].filter(
    (at): at is string => typeof at === "string" && replayNanoseconds(at) !== null
  );
  const decisionRequestedAt = requestTimes.sort((a, b) => compareReplayTimes(b, a))[0];
  return {
    caseId: `${askId}@${answeredAt}`,
    eventId: event.id,
    askId,
    issueKey: stringOf(payload.issue_key) ?? event.issue_key,
    project: event.project,
    kind,
    urgency: stringOf(payload.urgency),
    multiple: payload.multiple === true,
    question: stringOf(payload.question),
    options,
    selected,
    words,
    hasWords: words !== null && words.trim() !== "",
    ...(artifactId ? { questionArtifactId: artifactId } : {}),
    askCreatedAt: stringOf(payload.created_at),
    decisionRequestedAt:
      decisionRequestedAt && compareReplayTimes(decisionRequestedAt, answeredAt) < 0
        ? decisionRequestedAt
        : null,
    answeredAt,
    ...(answerId && /^[a-z0-9-]+$/i.test(answerId) && { answerBlockId: answerId }),
    eventCreatedAt: event.created_at,
    approval: kind === "approval" ? approvalOf(payload) : null,
    verdict: kind === "approval" ? verdictOf(selected, options) : null,
  };
}

/** Collect unique direct answers and count token-authored answers separately. */
export class OwnerAnswers {
  readonly cases = new Map<string, CaseSeed>();
  readonly droppedByKind = { approval: 0, question: 0 };
  private readonly delegated = new Set<string>();
  private readonly handoffs = new Map<string, string>();

  constructor(private readonly person: string) {}

  note(event: DispatchEvent): void {
    if (event.type === "ask.handed_back") {
      const id = stringOf(event.payload.id);
      if (id && replayNanoseconds(event.created_at) !== null)
        this.handoffs.set(id, event.created_at);
    }
    const seed = caseOf(event, this.person);
    if (seed) {
      const handoff = this.handoffs.get(seed.askId);
      if (
        handoff &&
        compareReplayTimes(handoff, seed.answeredAt) < 0 &&
        (!seed.decisionRequestedAt || compareReplayTimes(handoff, seed.decisionRequestedAt) > 0)
      ) {
        seed.decisionRequestedAt = handoff;
      }
      if (!this.cases.has(seed.caseId)) this.cases.set(seed.caseId, seed);
      return;
    }
    if (
      event.type !== "ask.answered" ||
      event.actor?.kind !== "user" ||
      event.actor.id !== this.person ||
      event.actor.act == null
    )
      return;
    const answer = recordOf(event.payload.answer);
    const id = stringOf(event.payload.id),
      at = stringOf(answer?.at);
    if (!id || !at || answer?.user !== this.person) return;
    const key = `${id}@${at}`;
    if (this.delegated.has(key)) return;
    this.delegated.add(key);
    this.droppedByKind[event.payload.kind === "approval" ? "approval" : "question"]++;
  }
}

function hourPacificOf(at: Date): number {
  const part = PACIFIC_HOUR.formatToParts(at).find((entry) => entry.type === "hour");
  const hour = part === undefined ? Number.NaN : Number(part.value);
  return Number.isFinite(hour) ? hour % 24 : Number.NaN;
}

/**
 * The corpus in the order it is written, each case carrying what it could have turned on: how
 * much the person had already answered that day, the hour where they were, and what this
 * document had already been told.
 */
function withConfounds(seeds: readonly CaseSeed[]): CaseRow[] {
  const ordered = [...seeds].sort(
    (left, right) =>
      Date.parse(left.answeredAt) - Date.parse(right.answeredAt) || left.eventId - right.eventId
  );
  const dayTimes = new Map<string, number[]>();
  const casesOnDocument = new Map<string, number>();
  const changesRequestedAt = new Map<string, number>();
  const rows: CaseRow[] = [];
  for (const seed of ordered) {
    const at = new Date(seed.answeredAt);
    const time = at.getTime();
    const day = at.toISOString().slice(0, 10);
    const times = dayTimes.get(day) ?? [];
    const lead = seed.approval?.documents[0] ?? null;
    const document = lead?.artifactId ?? null;
    const changedAt = document === null ? undefined : changesRequestedAt.get(document);
    rows.push({
      ...seed,
      confounds: {
        version: lead?.requestedVersion ?? null,
        answersThatDayBefore: times.filter((earlier) => earlier < time).length,
        hourUtc: at.getUTCHours(),
        hourPacific: hourPacificOf(at),
        changesAlreadyRequested: changedAt !== undefined && changedAt < time,
        priorCasesOnDocument: document === null ? 0 : (casesOnDocument.get(document) ?? 0),
        caseKind: seed.kind,
      },
    });
    times.push(time);
    dayTimes.set(day, times);
    if (document !== null) {
      casesOnDocument.set(document, (casesOnDocument.get(document) ?? 0) + 1);
      if (seed.verdict === "request_changes" && changedAt === undefined) {
        changesRequestedAt.set(document, time);
      }
    }
  }
  return rows;
}

/**
 * The counts a build prints and writes, over the cases a command may read. A case the reserve
 * holds (`reserve.ts`) is counted only as reserved: a verdict count that took it in would tell its
 * answer to whoever compares two builds, which the reserve allows no reader. `ended` is the record
 * that ended the reserve (`claim.ts`), which only a test replaces.
 */
export function countsOf(
  rows: readonly CaseSeed[],
  ended: string | null = REGISTRATION.ended
): Counts {
  const counts: Counts = {
    total: 0,
    byKind: { approval: 0, question: 0 },
    approvalByVerdict: { approve: 0, request_changes: 0, other: 0 },
    withWordsByKind: { approval: 0, question: 0 },
    reserved: 0,
  };
  for (const row of rows) {
    if (reserveOf(row, ended) === "held") {
      counts.reserved += 1;
      continue;
    }
    counts.total += 1;
    counts.byKind[row.kind] += 1;
    if (row.kind === "approval" && row.verdict !== null) counts.approvalByVerdict[row.verdict] += 1;
    if (row.hasWords) counts.withWordsByKind[row.kind] += 1;
  }
  return counts;
}

/** What a build may do with the reserve: a read carries the claim run it is (`claimRunOf`). */
export type BuildAccess =
  | Exclude<ReserveAccess, { kind: "refused" | "read" }>
  | { kind: "read"; reference: string; claimRun: string };

/**
 * Writes `corpus.jsonl` and `snapshot.json` into `directory`, by what this build may do with the
 * reserve of INFRA-2897's next final test (`reserveAccessOf`). While the reserve holds, no case it
 * holds is written to `corpus.jsonl`, and `snapshot.json` records how many cases on how many
 * issues were left out: the hold is the file's, not only its reader's, so a scorer that opens the
 * file itself meets no reserved case and no answer to one. The confounds are counted over the
 * cases written, so a kept case's (changes already requested on its document, the cases before
 * it there, the answers that day before it) tell nothing of a case left out either. A build under
 * a read `claim.ts` registers writes every case and records that read and the claim run it is,
 * which every later read of the file must name (`readCorpus`); once the reserve ended, every case
 * is written and none is held. Returns what `snapshot.json` records of the reserve.
 */
export async function writeCorpus(
  directory: string,
  seeds: readonly CaseSeed[],
  snapshot: Snapshot,
  access: BuildAccess
): Promise<SnapshotReserve> {
  const ended = access.kind === "ended" ? access.record : null;
  const held = new Set(seeds.filter((seed) => reserveOf(seed, ended) === "held"));
  const reserve: SnapshotReserve = {
    leftOut: access.kind === "held",
    cases: held.size,
    issues: new Set([...held].map((seed) => seed.issueKey)).size,
    readUnder: access.kind === "read" ? access.reference : null,
    ...(access.kind === "read" ? { claimRun: access.claimRun } : {}),
  };
  const rows = withConfounds(reserve.leftOut ? seeds.filter((seed) => !held.has(seed)) : seeds);
  await mkdir(directory, { recursive: true });
  await writeFile(
    join(directory, "corpus.jsonl"),
    rows.map((row) => `${JSON.stringify(row)}\n`).join(""),
    "utf8"
  );
  await writeFile(
    join(directory, "snapshot.json"),
    `${JSON.stringify({ ...snapshot, reserve }, null, 2)}\n`
  );
  return reserve;
}

/** What the report says the build did with the reserved cases. */
function reserveLine(reserve: SnapshotReserve): string {
  if (reserve.leftOut) {
    return `${reserve.cases}, left out of corpus.jsonl, so no command and no reader meets them (reserve.ts)`;
  }
  if (reserve.readUnder !== null) {
    return (
      `${reserve.cases}, written to corpus.jsonl under ${reserve.readUnder}, a read claim.ts ` +
      `registers, by the claim run ${reserve.claimRun}`
    );
  }
  return "none: the reserve ended (claim.ts), and every case is written";
}

function report(
  counts: Counts,
  snapshot: Snapshot,
  reserve: SnapshotReserve,
  directory: string
): string {
  const verdicts = counts.approvalByVerdict;
  return [
    `corpus for ${snapshot.person} through event ${snapshot.throughEventId}`,
    `  events read            ${snapshot.eventsRead}`,
    `  events kept            ${snapshot.keptEvents}`,
    `  agent answers dropped  ${snapshot.droppedAgentAnswers?.approval ?? 0} approval, ${snapshot.droppedAgentAnswers?.question ?? 0} question`,
    `  cases                  ${counts.total} (the reserved cases left out of every count)`,
    `    approval             ${counts.byKind.approval}` +
      ` (approve ${verdicts.approve}, request_changes ${verdicts.request_changes},` +
      ` other ${verdicts.other})`,
    `    question             ${counts.byKind.question}`,
    `  cases with their words ${counts.withWordsByKind.approval} approval,` +
      ` ${counts.withWordsByKind.question} question`,
    `  reserved cases         ${reserveLine(reserve)}`,
    `  version 3's list       ${
      snapshot.reserveList === null
        ? `not taken: the walk stopped before event ${RESERVE_LIST_THROUGH}`
        : `${snapshot.reserveList.issues} issues through event ` +
          `${snapshot.reserveList.throughEventId}, sha256 ${snapshot.reserveList.sha256}`
    }`,
    `  written to             ${directory}`,
  ].join("\n");
}

/** Version 3's list as a build took it, with what `snapshot.json` records of it. */
export interface TakenList {
  listed: ReadonlySet<string>;
  record: ReserveList;
}

/**
 * Takes version 3's list from a walk that has read every event through `RESERVE_LIST_THROUGH` and
 * none after it (`TreeLog.reserveListOf`), and refuses a list whose sha256 is not the registered
 * one: the reserve would then hold other trees than the scorers skip, so no build goes on.
 */
export function takeReserveList(
  trees: TreeLog,
  askRoots: ReadonlyMap<string, string | null>,
  registered: string = RESERVE_LIST_SHA256
): TakenList {
  const keys = trees.reserveListOf(askRoots);
  const sha256 = createHash("sha256")
    .update(keys.map((key) => `${key}\n`).join(""), "utf8")
    .digest("hex");
  if (sha256 !== registered) {
    throw new CannotRunError(
      `the log through event ${RESERVE_LIST_THROUGH} gives version 3's list as ${keys.length} ` +
        `issues with sha256 ${sha256}, not the registered ${registered}: the reserve would hold ` +
        "other trees than the scorers skip"
    );
  }
  return {
    listed: new Set(keys),
    record: { throughEventId: RESERVE_LIST_THROUGH, sha256, issues: keys.length },
  };
}

async function build(flags: Flags): Promise<number> {
  const directory = await outDirectory(flags.out);
  // Asked before the walk, so a build refused the reserve reads nothing first.
  const access = await reserveAccessOf(
    process.env[RESERVE_VARIABLE],
    REGISTRATION,
    { argv: process.argv, env: process.env },
    REPOSITORY_ROOT
  );
  if (access.kind === "refused") {
    console.error(access.reason);
    return 2;
  }
  let built: BuildAccess;
  if (access.kind === "read") {
    // The one claim run, asked of Dispatch before the walk, as the reserve's access is.
    const claimRun = await claimRunOf(
      access.reference,
      process.env[CLAIM_RUN_VARIABLE],
      dispatchRepliesOf
    );
    if (claimRun.kind === "refused") {
      console.error(claimRun.reason);
      return 2;
    }
    built = { ...access, claimRun: claimRun.id };
  } else {
    built = access;
  }
  const readStartedAt = new Date().toISOString();
  let through = flags.through;
  if (through === undefined) {
    // The log's own end pins a build the caller gave no id, so the walk that reads it repeats.
    through = (await pageEventLog({ onPage: () => {} })).lastEventId;
    if (through === 0) {
      console.error("the event log holds no event: there is nothing to pin a corpus to");
      return 1;
    }
    console.log(`no --through given: pinned to the log's newest event, ${through}`);
  }
  const answers = new OwnerAnswers(flags.person);
  const seeds = answers.cases;
  const parents: IssueParents = new Map();
  const askRoots = new Map<string, string | null>();
  const trees = new TreeLog();
  let keptEvents = 0;
  let list: TakenList | null = null;
  const walk = await pageEventLog({
    through,
    onPage: (events) => {
      for (const event of events) {
        // Taken once the walk has read every event through the list's own, before any after it.
        if (list === null && event.id > RESERVE_LIST_THROUGH) {
          list = takeReserveList(trees, askRoots);
        }
        noteIssueParent(parents, event);
        noteAskRoot(askRoots, parents, event);
        trees.note(event);
        if (KEPT_TYPES[event.type] !== true) continue;
        keptEvents += 1;
        answers.note(event);
      }
    },
  });
  if (list === null && walk.lastEventId >= RESERVE_LIST_THROUGH) {
    list = takeReserveList(trees, askRoots);
  }
  const listed = list?.listed ?? null;
  const readFinishedAt = new Date().toISOString();
  const seeded: CaseSeed[] = [...seeds.values()].map((seed) => {
    const askTreeRoot = askRoots.get(seed.askId) ?? null;
    const issueTreeRoot = seed.issueKey === null ? null : treeRootOf(seed.issueKey, parents);
    return {
      ...seed,
      askTreeRoot,
      issueTreeRoot,
      askRootListed: listed === null || askTreeRoot === null ? null : listed.has(askTreeRoot),
      issueRootListed: listed === null || issueTreeRoot === null ? null : listed.has(issueTreeRoot),
    };
  });
  const counts = { ...countsOf(seeded), droppedAgentAnswers: answers.droppedByKind };
  const snapshot: Snapshot = {
    person: flags.person,
    throughEventId: through,
    eventsRead: walk.eventsRead,
    keptEvents,
    readStartedAt,
    readFinishedAt,
    reserveList: list?.record ?? null,
    droppedAgentAnswers: answers.droppedByKind,
  };
  const reserve = await writeCorpus(directory, seeded, snapshot, built);
  await writeFile(join(directory, "counts.json"), `${JSON.stringify(counts, null, 2)}\n`);
  const treesFile: TreesFile = {
    version: TREES_VERSION,
    throughEventId: through,
    groups: trees.groupsOf(
      seeded.map((seed) => seed.issueKey).filter((key): key is string => key !== null)
    ),
  };
  await writeFile(join(directory, TREES_FILE), `${JSON.stringify(treesFile)}\n`);
  console.log(report(counts, snapshot, reserve, directory));
  if (seeded.length === 0) {
    console.error(`no case: ${flags.person} answered no ask through event ${through}`);
    return 1;
  }
  if (reserve.leftOut && reserve.cases === seeded.length) {
    console.error(
      `no case written: the reserve holds all ${seeded.length} cases of ${flags.person} through ` +
        `event ${through}, so corpus.jsonl is empty`
    );
    return 1;
  }
  return 0;
}

async function main(argv: readonly string[]): Promise<number> {
  let flags: Flags;
  try {
    flags = readFlags(argv);
  } catch (error) {
    if (!(error instanceof UsageError)) throw error;
    console.error(error.message);
    return 2;
  }
  try {
    return await build(flags);
  } catch (error) {
    if (error instanceof CannotRunError) {
      console.error(`${error.name}: ${error.message}`);
      return 2;
    }
    throw error;
  }
}

// Only when run: a test that imports `countsOf` must not run a build.
if (import.meta.main) process.exit(await main(Bun.argv.slice(2)));
