import { constants } from "node:fs";
import { mkdir, open } from "node:fs/promises";
import { dirname } from "node:path";
import { isDeepStrictEqual } from "node:util";
import { askItem } from "../kinds/dispatch/shape.ts";
import { readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { dispatchAskTarget, readAsk } from "./dispatch-ask.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { isCompletedRepairAlias, sourceConfirmedDispatchRepair } from "./learning-confirmation.ts";
import {
  type LearningDispatchCreate,
  reportCommittedLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";
import type { Ledger } from "./ledger.ts";
import { runReportPath } from "./run-report-file.ts";

async function withRepairDelivery<T>(use: () => Promise<T>) {
  const path = `${runReportPath()}.delivery.lock`;
  await mkdir(dirname(path), { recursive: true, mode: 0o700 });
  const file = await open(path, constants.O_WRONLY | constants.O_CREAT | constants.O_NOFOLLOW, 0o600);
  try {
    const lock = Bun.spawn(["flock", "--exclusive", "--wait", "30", "0"], {
      stdin: file.fd,
      stdout: "ignore",
      stderr: "ignore",
    });
    if ((await lock.exited) !== 0) throw new Error("Cannot lock repair attribution reports");
    return await use();
  } finally {
    await file.close();
  }
}

function repairAttempts(completion: ProxyEntry, original: ProxyEntry, records: readonly ProxyEntry[]) {
  return records.filter((row) =>
    row.type === "review_repair_attempt" && row.stage === "repair" && row.repair_of === original.id &&
    typeof completion.correction_id === "string" && row.correction_id === completion.correction_id &&
    row.kind === original.kind && row.item === original.item && row.project === original.project &&
    isDeepStrictEqual(row.revision, original.revision)
  );
}

function hasBoundCheckpoint(completion: ProxyEntry, original: ProxyEntry, records: readonly ProxyEntry[]) {
  return records.some((row) => row.type === "review_repair_attempt" && row.stage === "repaired" &&
    isCompletedRepairAlias(completion, row) &&
    sourceConfirmedDispatchRepair(row, original, records.find(({ id }) => id === row.attempt_id))
  );
}

async function readNativeRepair(config: ProxyConfig, original: ProxyEntry, receipt: Record<string, unknown>) {
  const id = receipt.source_event_id;
  if (typeof id !== "number" || !Number.isSafeInteger(id) || id <= 0 ||
    (typeof original.source_event_id === "number" && id <= original.source_event_id)) return;
  const target = dispatchAskTarget(String(original.item));
  const read = (path: string) => readAsDispatchOwner(config, path);
  const artifact = target.issue ? undefined : (await readAsk(target, read)).document?.id;
  if (!target.issue && typeof artifact !== "string") return;
  const path = target.issue ? `/api/v1/issues/${target.issue}` : `/api/v1/artifacts/${artifact}`;
  const rows = await read(`${path}/events?ids=${id}`);
  if (!Array.isArray(rows) || rows.length !== 1) return;
  const row = asObject(rows[0]);
  const payload = asObject(row?.payload);
  const actor = asObject(row?.actor);
  const answer = asObject(payload?.answer);
  const act = asObject(answer?.act);
  const attribution = asObject(actor?.act);
  const kind = original.kind === "questions" ? "question" : "approval";
  const owner = config.owner.email.toLowerCase();
  if (
    row?.id !== id || row.type !== "ask.answered" || row.project !== original.project ||
    row.issue_key !== (target.issue ?? null) || (artifact !== undefined && row.artifact_id !== artifact) ||
    payload?.id !== target.id || payload.kind !== kind || payload.state !== "answered" || payload.restored === true ||
    actor?.kind !== "user" || actor.proven !== true || typeof actor.id !== "string" || actor.id.toLowerCase() !== owner ||
    typeof answer?.user !== "string" || answer.user.toLowerCase() !== owner ||
    answer.at !== receipt.at || typeof answer.at !== "string" || !Number.isFinite(Date.parse(answer.at)) ||
    receipt.id !== (answer.id ?? `${target.id}:${answer.at}`) ||
    typeof act?.session !== "string" || !act.session || typeof act.token_id !== "string" || !act.token_id ||
    act.session !== attribution?.session || act.token_id !== attribution.token_id
  ) return;
  const source = askItem({ ...payload, project: row.project, issue_key: row.issue_key, artifact_id: row.artifact_id }, kind);
  if (!isDeepStrictEqual(source.revision, original.revision)) return;
  return { session: act.session, token: act.token_id };
}

export async function recoverCompletedDispatchRepairs(config: ProxyConfig, ledger: Ledger, records: ProxyEntry[]) {
  const candidates = records.flatMap((completion) => {
    if (completion.type !== "review_repaired") return [];
    const original = records.find((row) => row.id === completion.entry_id && row.type === "confirmed");
    if (!original?.item?.startsWith("dispatch://") ||
      (original.kind !== "questions" && original.kind !== "approvals") ||
      effectiveMode(config, records, original.kind, original.project) === "off" ||
      hasBoundCheckpoint(completion, original, records)) return [];
    return [{ completion, original, ref: original.item }];
  });
  if (!candidates.length) return;
  await withRepairDelivery(async () => {
    const latest = await ledger.readDays();
    for (const { completion, original, ref } of candidates) {
      if (hasBoundCheckpoint(completion, original, latest)) continue;
      const attempts = repairAttempts(completion, original, latest);
      const receipt = asObject(completion.repair);
      const binding = receipt && await readNativeRepair(config, original, receipt).catch(() => undefined);
      const bound = binding ? attempts.filter((attempt) => latest.some((send) =>
        send.type === "review_repair_attempt" && send.stage === "sending" && send.attempt_id === attempt.id &&
        send.session === binding.session && send.judge_session === binding.session && send.token_id === binding.token &&
        isDeepStrictEqual(send.write_request, attempt.write_request)
      )) : [];
      const attempt = bound.length === 1 ? bound[0] : undefined;
      const session = proxySession();
      if (attempt && binding && receipt) {
        const { id: _, at: _at, write_request: _write, ...fields } = attempt;
        const checkpoint = newEntry({
          ...fields, stage: "repaired", state: "final", attempt_id: attempt.id,
          judge_session: binding.session, token_id: binding.token, receipt, recovered_by: session,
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
      const write: LearningDispatchCreate = { key, ref, operation: "review_repair" };
      const existing = savedLearningCommit(latest, write);
      const report = existing ?? await ledger.append(newEntry({
        type: "report", kind: "proxy", state: "committed_unattributed",
        session, actor: `agent:${session}`, failure_type: "dispatch_committed_unattributed",
        failure_key: key, failure_item: ref, write_operation: write.operation,
      }), { ifRunning: true });
      if (!existing) {
        latest.push(report);
        records.push(report);
      }
      await reportCommittedLearningCreate(write, report);
    }
  });
}
