import { isDeepStrictEqual } from "node:util";
import { askItem } from "../kinds/dispatch/shape.ts";
import { readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import { isCompletedRepairAlias, sourceConfirmedDispatchRepair } from "./learning-confirmation.ts";
import { DailyReadFailure, readDailyFact } from "./learning-daily-history-read.ts";
import { uuid } from "./learning-daily-store-identity.ts";
import { savedLearningCommit } from "./learning-dispatch-create.ts";
import type { Ledger } from "./ledger.ts";
import { appendRunReportOnce, runReportPath, withRunReport } from "./run-report-file.ts";

function repairAttempts(
  completion: ProxyEntry,
  original: ProxyEntry,
  records: readonly ProxyEntry[]
) {
  return records.filter(
    (row) =>
      row.type === "review_repair_attempt" &&
      row.stage === "repair" &&
      row.repair_of === original.id &&
      typeof completion.correction_id === "string" &&
      row.correction_id === completion.correction_id &&
      row.kind === original.kind &&
      row.item === original.item &&
      row.project === original.project &&
      isDeepStrictEqual(row.revision, original.revision)
  );
}

function hasBoundCheckpoint(
  completion: ProxyEntry,
  original: ProxyEntry,
  records: readonly ProxyEntry[]
) {
  return records.some(
    (row) =>
      row.type === "review_repair_attempt" &&
      row.stage === "repaired" &&
      isCompletedRepairAlias(completion, row) &&
      sourceConfirmedDispatchRepair(
        row,
        original,
        records.find(({ id }) => id === row.attempt_id)
      )
  );
}

interface NativeRepairBinding {
  session: string;
  token: string;
}

async function readNativeRepair(
  config: ProxyConfig,
  original: ProxyEntry,
  receipt: Record<string, unknown>,
  revision: string
): Promise<NativeRepairBinding | undefined> {
  const id = receipt.source_event_id;
  if (
    typeof id !== "number" ||
    !Number.isSafeInteger(id) ||
    id <= 0 ||
    (typeof original.source_event_id === "number" && id <= original.source_event_id)
  )
    return;
  const target = dispatchAskTarget(String(original.item));
  const scope = {
    kind: original.kind,
    item: String(original.item),
    project: target.project,
    revision,
    arrived: original.arrived ?? null,
  };
  const read = <T>(path: string, decode: (body: unknown) => T) =>
    readDailyFact(config, scope, path, async () => decode(await readAsDispatchOwner(config, path)));
  let artifact: string | undefined;
  if (!target.issue) {
    artifact = await read(`/api/v1/asks/${target.id}`, (body) => {
      const ask = asObject(asObject(body)?.ask);
      if (
        ask?.id !== target.id ||
        ask.issue_key !== null ||
        typeof ask.artifact_id !== "string" ||
        !uuid.test(ask.artifact_id)
      )
        throw new UnreadableJudgeFact(`Dispatch did not return the repaired ask ${target.id}`);
      return ask.artifact_id;
    });
    await read(`/api/v1/artifacts/${artifact}`, (body) => {
      const doc = asObject(body);
      if (
        !doc ||
        doc.id !== artifact ||
        doc.project !== target.project ||
        doc.issue_key !== null ||
        (target.artifact !== artifact && target.artifact !== doc.slug)
      )
        throw new UnreadableJudgeFact(
          `Dispatch did not identify the repaired ask's document ${artifact}`
        );
    });
  }
  const root = target.issue ? `/api/v1/issues/${target.issue}` : `/api/v1/artifacts/${artifact}`;
  const { row, payload } = await read(`${root}/events?ids=${id}`, (body) => {
    const event = Array.isArray(body) && body.length === 1 ? asObject(body[0]) : null;
    const payload = asObject(event?.payload);
    if (
      event?.id !== id ||
      event.type !== "ask.answered" ||
      event.project !== original.project ||
      event.issue_key !== (target.issue ?? null) ||
      (artifact !== undefined && event.artifact_id !== artifact) ||
      payload?.id !== target.id
    )
      throw new UnreadableJudgeFact(`Dispatch did not return the repaired answer event ${id}`);
    return { row: event, payload };
  });
  const actor = asObject(row?.actor);
  const answer = asObject(payload?.answer);
  const act = asObject(answer?.act);
  const attribution = asObject(actor?.act);
  const kind = original.kind === "questions" ? "question" : "approval";
  const owner = config.owner.email.toLowerCase();
  if (
    payload.kind !== kind ||
    payload.state !== "answered" ||
    payload.restored === true ||
    actor?.kind !== "user" ||
    actor.proven !== true ||
    typeof actor.id !== "string" ||
    actor.id.toLowerCase() !== owner ||
    typeof answer?.user !== "string" ||
    answer.user.toLowerCase() !== owner ||
    answer.at !== receipt.at ||
    typeof answer.at !== "string" ||
    !Number.isFinite(Date.parse(answer.at)) ||
    receipt.id !== (answer.id ?? `${target.id}:${answer.at}`) ||
    typeof act?.session !== "string" ||
    !act.session ||
    typeof act.token_id !== "string" ||
    !act.token_id ||
    act.session !== attribution?.session ||
    act.token_id !== attribution.token_id
  )
    return;
  const source = askItem(
    { ...payload, project: row.project, issue_key: row.issue_key, artifact_id: row.artifact_id },
    kind
  );
  if (!isDeepStrictEqual(source.revision, original.revision)) return;
  return { session: act.session, token: act.token_id };
}

export async function recoverCompletedDispatchRepairs(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[],
  onReadError: (entry: ProxyEntry, error: unknown) => void
) {
  const candidates = records.flatMap((completion) => {
    if (completion.type !== "review_repaired") return [];
    const original = records.find(
      (row) => row.id === completion.entry_id && row.type === "confirmed"
    );
    if (
      !original?.item?.startsWith("dispatch://") ||
      (original.kind !== "questions" && original.kind !== "approvals") ||
      effectiveMode(config, records, original.kind, original.project) === "off" ||
      hasBoundCheckpoint(completion, original, records)
    )
      return [];
    return [{ completion, original, ref: original.item }];
  });
  if (!candidates.length) return;
  await withRunReport(
    false,
    async () => {
      const latest = await ledger.readDays();
      for (const { completion, original, ref } of candidates) {
        if (hasBoundCheckpoint(completion, original, latest)) continue;
        const terminal = latest.find(
          (row) =>
            row.verdict === "cannot_judge" && row.item === ref && row.revision === completion.id
        );
        if (
          terminal?.failure_key &&
          latest.some((row) => row.type === "report" && row.failure_key === terminal.failure_key)
        )
          continue;
        const attempts = repairAttempts(completion, original, latest);
        const receipt = asObject(completion.repair);
        let binding: NativeRepairBinding | undefined;
        try {
          if (receipt) binding = await readNativeRepair(config, original, receipt, completion.id);
        } catch (error) {
          if (!(error instanceof DailyReadFailure)) throw error;
          onReadError(original, error);
          continue;
        }
        const bound = binding
          ? attempts.filter((attempt) =>
              latest.some(
                (send) =>
                  send.type === "review_repair_attempt" &&
                  send.stage === "sending" &&
                  send.attempt_id === attempt.id &&
                  send.session === binding.session &&
                  send.judge_session === binding.session &&
                  send.token_id === binding.token &&
                  isDeepStrictEqual(send.write_request, attempt.write_request)
              )
            )
          : [];
        const attempt = bound.length === 1 ? bound[0] : undefined;
        const session = proxySession();
        if (attempt && binding && receipt) {
          const { id: _, at: _at, write_request: _write, ...fields } = attempt;
          const checkpoint = newEntry({
            ...fields,
            stage: "repaired",
            state: "final",
            attempt_id: attempt.id,
            judge_session: binding.session,
            token_id: binding.token,
            receipt,
            recovered_by: session,
          });
          if (sourceConfirmedDispatchRepair(checkpoint, original, attempt)) {
            const saved = await ledger.append(checkpoint, { ifRunning: true });
            latest.push(saved);
            records.push(saved);
            continue;
          }
        }
        const anchor = attempts.length === 1 ? attempts[0]?.id : undefined;
        const key = `owner-proxy:dispatch-committed-unattributed:review-repair:${anchor ?? `completion:${completion.id}`}`;
        const write = { key, ref, operation: "review_repair" } as const;
        const existing = savedLearningCommit(latest, write);
        const report =
          existing ??
          (await ledger.append(
            newEntry({
              type: "report",
              kind: "proxy",
              state: "committed_unattributed",
              session,
              actor: `agent:${session}`,
              failure_type: "dispatch_committed_unattributed",
              failure_key: key,
              failure_item: ref,
              write_operation: write.operation,
            }),
            { ifRunning: true }
          ));
        if (!existing) {
          latest.push(report);
          records.push(report);
        }
        await appendRunReportOnce({ ...report, failure_key: key });
      }
    },
    `${runReportPath()}.delivery.lock`
  );
}
