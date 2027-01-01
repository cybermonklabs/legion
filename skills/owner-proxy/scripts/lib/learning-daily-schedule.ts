import type { ProxyConfig } from "./config.ts";
import type { DispatchItem } from "./dispatch-request.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { PersistentJudgeReadFailure, UnreadableJudgeFact } from "./judge-read-failures.ts";
import {
  dailyApprovalEventMatches,
  dailyApprovalFollowups,
  pendingDailyApproval,
  recordedDailyApprovalReadFailure,
  unresolvedDailyApprovalOwnership,
} from "./learning-daily-approval-attribution.ts";
import { holdDailyApprovals } from "./learning-daily-approval-holds.ts";
import { recoverDailyAsk, savedDailyAskId } from "./learning-daily-asks.ts";
import { batchRows, type DailyPlan, dailyBatches } from "./learning-daily-batches.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import { specRef } from "./learning-daily-followups-native.ts";
import {
  type DailyFactRead,
  type DailyReadConfig,
  DailyReadFailure,
  dailyReadKey,
  getDailyFact,
} from "./learning-daily-history-read.ts";
import { dailyPublications } from "./learning-daily-publication.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import { type Ledger, stopIsCurrent } from "./ledger.ts";
import type { WakeState } from "./wake-state.ts";

const dayId = /^\d{4}-\d\d-\d\d$/;

export function isLearningDay(value: unknown): value is string {
  return (
    typeof value === "string" &&
    dayId.test(value) &&
    Number.isFinite(Date.parse(value)) &&
    new Date(value).toISOString().slice(0, 10) === value
  );
}

export function dayPlans(records: readonly ProxyEntry[], owner: string): DailyPlan[] {
  return records.flatMap((row) =>
    row.type === "learning_day" &&
    row.learning_owner === owner &&
    isLearningDay(row.day) &&
    Array.isArray(row.edits)
      ? [
          {
            day: row.day,
            issue: typeof row.learning_issue === "string" ? row.learning_issue : undefined,
            edits: row.edits as DailyEdit[],
            drafts: Array.isArray(row.draft_edits) ? (row.draft_edits as DailyEdit[]) : [],
            cursor: typeof row.source_cursor === "number" ? row.source_cursor : undefined,
            sourceIds: isStrings(row.source_ids) ? row.source_ids : [],
          },
        ]
      : []
  );
}

export function unfinishedBatch(records: readonly ProxyEntry[], key: string) {
  if (
    records.some(
      (row) => row.type === "verdict" && row.verdict === "cannot_judge" && row.revision === key
    )
  )
    return false;
  const state = records.findLast(
    (row) =>
      row.type === "learning_batch" &&
      row.batch_key === key &&
      (row.state === "closed" || row.state === "refused" || row.state === "answer")
  )?.state;
  return state !== "closed" && state !== "refused";
}

export interface DailyAskCandidate {
  roots: string[];
  project: string;
  issue?: string;
  artifact?: string;
  sessions: string[];
}

export function possibleDailyAsk(candidates: readonly DailyAskCandidate[]) {
  const checked = new Map<string, Promise<boolean>>();
  return (ref: string): boolean | Promise<boolean> => {
    const ask = ref.split("#")[0].toLowerCase();
    const id = reviewAskId(ask);
    if (!id) return false;
    const root = ask.slice(0, ask.lastIndexOf("/ask/"));
    const scopes = candidates.filter(({ roots }) =>
      roots.some((candidate) => candidate.toLowerCase() === root)
    );
    if (!scopes.length) return false;
    let result = checked.get(ask);
    if (!result) {
      result = getDailyFact(`/api/v1/asks/${id}`).then(
        (body) => {
          const native = asObject(asObject(body)?.ask);
          if (native?.id !== id) return true;
          const matches = scopes.filter(
            ({ issue, artifact, project }) =>
              native.issue_key === (issue ?? null) &&
              native.artifact_id === (artifact ?? null) &&
              (native.project == null || native.project === project)
          );
          if (!matches.length) return true;
          if (native.kind === "approval") return false;
          const author = asObject(native.author);
          const authorId = author?.id;
          if (
            native.kind !== "question" ||
            author?.proven !== true ||
            typeof authorId !== "string" ||
            !authorId ||
            author.act != null
          )
            return true;
          if (author.kind === "user") return false;
          return (
            author.kind !== "session" ||
            matches.some(({ sessions }) => sessions.length === 0 || sessions.includes(authorId))
          );
        },
        () => true
      );
      checked.set(ask, result);
    }
    return result;
  };
}

export async function* pendingDailyAsks(
  records: readonly ProxyEntry[],
  owner: string,
  item?: string,
  readConfig?: DailyReadConfig,
  readOverride?: DailyFactRead,
  onUnresolved?: (candidate: DailyAskCandidate) => void
): AsyncGenerator<
  | { id: string }
  | { roots: string[]; project: string; key: string; knownId?: string; error: unknown }
> {
  const candidate = item?.toLowerCase();
  for (const plan of dayPlans(records, owner)) {
    for (const batch of dailyBatches(plan, owner, records) ?? []) {
      const { project, slug } = batch.edits[0];
      const roots = batch.issue
        ? [batch.write.ref]
        : [batch.write.ref, `dispatch://${project}/artifact/${slug}`];
      if (candidate && !roots.some((root) => candidate.startsWith(`${root.toLowerCase()}/ask/`)))
        continue;
      const rows = batchRows(records, batch);
      const knownId = savedDailyAskId(rows);
      if (candidate && knownId && reviewAskId(candidate) !== knownId) continue;
      if (!rows.some(({ state }) => state === "asking" || state === "receipt")) continue;
      if (rows.some((row) => learningReviewAskId(row) || row.state === "closed")) continue;
      const holdCandidate = () =>
        onUnresolved?.({
          roots,
          project: batch.issue?.split("-")[0] ?? project,
          issue: batch.issue,
          artifact: batch.artifact,
          sessions: rows.filter(({ state }) => state === "asking").map(({ session }) => session),
        });
      const terminal = records.findLast(
        (row) =>
          row.type === "verdict" &&
          row.verdict === "cannot_judge" &&
          row.revision === batch.write.key &&
          roots.some((root) => row.item === root || row.item?.startsWith(`${root}/ask/`))
      );
      const refused = rows.findLast(({ state }) => state === "refused");
      if (terminal || refused) {
        const id = knownId ?? reviewAskId(terminal?.item);
        if (terminal || refused?.required_read_failed || refused?.write_unconfirmed) {
          if (id) yield { id };
          else holdCandidate();
        }
        continue;
      }
      try {
        const ask = await recoverDailyAsk(batch, owner, rows, readConfig, readOverride);
        if (ask) yield { id: ask.id.toLowerCase() };
        else if (knownId) yield { id: knownId };
        else holdCandidate();
      } catch (error) {
        const id =
          knownId ?? (error instanceof DailyReadFailure ? reviewAskId(error.item) : undefined);
        if (!id) holdCandidate();
        yield {
          roots,
          project: batch.issue?.split("-")[0] ?? project,
          key: batch.write.key,
          knownId: id,
          error,
        };
      }
    }
  }
}

export async function isOwnLearningAsk(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  item: string
) {
  const id = reviewAskId(item);
  if (!id) return false;
  if (records.some((row) => learningReviewAskId(row) === id)) return true;
  const candidates: DailyAskCandidate[] = [];
  for await (const pending of pendingDailyAsks(
    records,
    config.owner.email.toLowerCase(),
    item,
    config,
    undefined,
    (candidate) => candidates.push(candidate)
  )) {
    if ("error" in pending) {
      if (pending.knownId === id) return true;
      if (
        candidates.length ||
        (pending.error instanceof DailyReadFailure && pending.error.terminal)
      )
        continue;
      throw pending.error;
    }
    if (pending.id === id) return true;
  }
  return possibleDailyAsk(candidates)(item);
}

export async function isOwnLearningApproval(
  config: Pick<ProxyConfig, "owner">,
  records: readonly ProxyEntry[],
  item: DispatchItem
): Promise<boolean> {
  if (item.kind !== "approvals" || !item.artifact) return false;
  const id = reviewAskId(item.item);
  if (!id) return false;
  const owner = config.owner.email.toLowerCase();
  const { groups, held } = dailyApprovalFollowups(records, () =>
    dailyPublications(records, owner, dayPlans(records, owner))
  );
  if (held.has(id)) return true;

  const [document] = item.documents;
  if (!document || item.documents.length !== 1) return false;
  for (const [key, group] of groups) {
    const pending = pendingDailyApproval(group);
    if (
      !pending ||
      document.artifact_id !== pending.artifact ||
      document.version < pending.version ||
      (group.edit && group.edit.project !== item.project)
    )
      continue;
    const ref = group.edit
      ? specRef(group.edit)
      : `dispatch://${item.project}/artifact/${pending.artifact}`;
    const terminal = recordedDailyApprovalReadFailure(records, owner, ref, key, pending.artifact);
    const uncertain = "The proxy cannot tell whose approval request this is";
    let eventFailure: unknown;
    if (!terminal) {
      try {
        for await (const match of dailyApprovalEventMatches(pending, ref)) {
          if (match.id === id && match.project === item.project) return true;
        }
        continue;
      } catch (cause) {
        eventFailure = cause;
      }
    }
    const ownership = await unresolvedDailyApprovalOwnership(pending, id, terminal);
    if (ownership === "own") return true;
    if (ownership !== "independent")
      throw new UnreadableJudgeFact(uncertain, { cause: eventFailure });
  }
  return false;
}

export async function holdUnreceiptedLearningAsks(
  config: ProxyConfig,
  ledger: Ledger,
  state: WakeState,
  item?: string
) {
  await holdPendingDailyAsks(
    config.owner.email.toLowerCase(),
    ledger,
    await ledger.readDays(),
    state,
    config,
    item
  );
}

export async function holdDailyLearningCards(
  config: ProxyConfig,
  ledger: Ledger,
  state: WakeState
) {
  const records = await ledger.readDays();
  const owner = config.owner.email.toLowerCase();
  const known = new Set(records.map(learningReviewAskId).filter((id) => id !== undefined));
  if (known.size) {
    state.ownerHolds.push((kind, ref) => {
      const id = reviewAskId(ref);
      return kind === "questions" && id !== undefined && known.has(id);
    });
  }
  await holdPendingDailyAsks(owner, ledger, records, state, config);
  await holdDailyApprovals(
    records,
    () => dailyPublications(records, owner, dayPlans(records, owner)),
    state
  );
}

async function holdPendingDailyAsks(
  owner: string,
  ledger: Ledger,
  records: readonly ProxyEntry[],
  state: WakeState,
  readConfig: DailyReadConfig,
  item?: string
) {
  const candidates: DailyAskCandidate[] = [];
  for await (const pending of pendingDailyAsks(
    records,
    owner,
    item,
    readConfig,
    undefined,
    (candidate) => candidates.push(candidate)
  )) {
    if (!("error" in pending)) {
      state.ownerHolds.push((kind, ref) => kind === "questions" && reviewAskId(ref) === pending.id);
      continue;
    }
    const { error, knownId } = pending;
    if (knownId)
      state.ownerHolds.push((kind, ref) => kind === "questions" && reviewAskId(ref) === knownId);
    if (error instanceof DailyReadFailure && error.terminal) {
      const key = dailyReadKey(owner, error.item, error.revision, error.read);
      const latest = await ledger.readDays();
      const { cause } = error;
      if (!latest.some((row) => row.type === "verdict" && row.failure_key === key)) {
        await state.append({
          type: "verdict",
          kind: "proxy",
          state: "verdict",
          mode: "shadow",
          item: error.item,
          ...(error.project && { project: error.project }),
          revision: error.revision,
          verdict: "cannot_judge",
          cannot_judge_reason: error.message,
          required_read: error.read,
          failure_key: key,
          ...(cause instanceof PersistentJudgeReadFailure && {
            first_failure_at: cause.firstFailureAt,
            last_failure_at: cause.lastFailureAt,
          }),
        });
      }
      const current = await ledger.readDays();
      if (current.some((row) => row.type === "report" && row.failure_key === key)) continue;
      if (stopIsCurrent(current)) {
        await state.append({
          type: "report",
          kind: "proxy",
          failure_type: "cannot_judge",
          failure_key: key,
          message: error.message,
        });
      } else {
        await state.report({
          type: "cannot_judge",
          kind: "proxy",
          key,
          item: error.item,
          message: error.message,
        });
      }
      continue;
    }
    if (!(error instanceof DailyReadFailure)) {
      await state.report({
        type: "source_unreadable",
        key: `learning-ask:${pending.key}`,
        item: pending.roots[0],
        message: `Could not verify the daily learning ask: ${String(pending.error)}`,
      });
    }
  }
  if (!candidates.length) return;
  const possiblyOwn = possibleDailyAsk(candidates);
  const refs = item
    ? [item]
    : Array.from(state.latest.values()).flatMap(({ kind, item: ref }) =>
        kind === "questions" && typeof ref === "string" ? [ref] : []
      );
  const held = new Set<string>();
  for (const ref of refs) {
    if (await possiblyOwn(ref)) held.add(ref.toLowerCase());
  }
  state.ownerHolds.push((kind, ref) => kind === "questions" && held.has(ref.toLowerCase()));
}
