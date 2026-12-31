import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { effectiveMode, loadConfig, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { RequiredReadFailed, trackPacketReads } from "./judge-dispatch-reads.ts";
import { type PrepareJudgePackets, prepareJudgePacket, readJudgeFacts } from "./judge-files.ts";
import {
  claimAndLaunchJudge,
  judgeDirectory,
  launchJudge,
  loadJudgeJob,
  type RunningJudge,
  storeJob,
} from "./judge-process.ts";
import { recordJudgeRetry } from "./judge-records.ts";
import { compareDispatchRequests } from "./judge-request.ts";
import { revisionArrival, savedDispatchRequestMatches } from "./judge-saved-facts.ts";
import {
  JUDGE_TIMEOUT_MS,
  type JudgeJob,
  matchesWork,
  readWork,
  stopIsCurrent,
} from "./judge-work.ts";
import { LedgerConflictError, openLedger } from "./ledger.ts";
import { requireCurrentLedger, withLedgerLocationLock } from "./lifecycle-location.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

function restoredJob(session: string, config: ProxyConfig, claim: ProxyEntry): JudgeJob {
  return {
    work: readWork({ ...claim, entry_id: null, free_at: claim.free_at ?? null }),
    session,
    configPath: config.path,
    ledger: config.ledger,
    checkout: process.cwd(),
    started: typeof claim.started === "string" ? claim.started : claim.at,
    standalone: claim.standalone === true,
  };
}

export async function resumeJudge(
  session: string,
  config?: ProxyConfig,
  preparePackets?: PrepareJudgePackets
): Promise<RunningJudge> {
  let job: JudgeJob | undefined;
  try {
    job = await loadJudgeJob(session);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
  const current = config ?? loadConfig(job?.configPath);
  const ref = requireCurrentLedger(current);
  const ledger = openLedger(ref);
  const records = await ledger.readDays();
  if (!job) {
    const claim = records.findLast(
      (entry) =>
        ["judging", "verdict_before"].includes(entry.type) && entry.judge_session === session
    );
    if (!claim) throw new Error(`No judgement is recorded for session ${session}`);
    job = restoredJob(session, current, claim);
  }
  const { work } = job;
  const latest = records.findLast((entry) => matchesWork(entry, work));
  if (
    !latest ||
    latest.judge_session !== session ||
    !["judging", "verdict_before"].includes(latest.type)
  ) {
    throw new LedgerConflictError(`Session ${session} does not hold the current judgement claim`);
  }
  job.configPath = current.path;
  job.ledger = ref;
  delete job.standaloneLedgerBase;
  const dispatch = work.kind === "questions" || work.kind === "approvals";
  if (typeof latest.revision_arrived === "string") work.revision_arrived = latest.revision_arrived;
  if (typeof latest.request_seq === "number") work.request_seq = latest.request_seq;
  const refreshDispatch = dispatch && preparePackets !== undefined;
  const expiredAfterFirstVerdict =
    latest.type === "verdict_before" && Date.parse(job.started) + JUDGE_TIMEOUT_MS <= Date.now();
  const prepare = (target: JudgeJob, boundArrival = false) =>
    prepareJudgePacket(target, current.owner.email, judgeDirectory(target.session), {
      boundArrival,
      ...trackPacketReads(current, target.work),
    });
  if (
    (!expiredAfterFirstVerdict || refreshDispatch) &&
    !stopIsCurrent(records) &&
    effectiveMode(current, records, work.kind, work.project) !== "off"
  ) {
    const path = work.packetDir;
    let refreshed: string | undefined;
    if (
      refreshDispatch ||
      !path ||
      !(await Bun.file(join(path, "facts.json")).exists()) ||
      !(await Bun.file(join(path, "argument.json")).exists())
    ) {
      try {
        refreshed = await preparePackets?.().catch((error: unknown) => {
          if (error instanceof WakeDeadlineExceeded) throw error;
          const detail = error instanceof Error ? error.message : String(error);
          throw new RequiredReadFailed(`The judgement packet source read failed: ${detail}`, {
            cause: error,
          });
        });
        if (refreshed || !expiredAfterFirstVerdict) {
          work.packetDir = refreshed;
          if (!dispatch || !refreshed) await prepare(job);
        }
      } catch (error) {
        if (error instanceof WakeDeadlineExceeded) throw error;
        if (error instanceof RequiredReadFailed && !expiredAfterFirstVerdict) {
          const failedJob = job;
          await withLedgerLocationLock(current.path, false, () => {
            if (requireCurrentLedger(loadConfig(current.path)) !== ref)
              throw new LedgerConflictError("The ledger changed while preparing judgement packets");
            return recordJudgeRetry(ledger, failedJob, latest, records, error);
          });
          throw error;
        }
        if (latest.type !== "verdict_before" || (refreshDispatch && !expiredAfterFirstVerdict))
          throw error;
        delete work.packetDir;
      }
    }
    if (dispatch && work.packetDir && (!expiredAfterFirstVerdict || refreshed)) {
      const { item } = await readJudgeFacts(job, "newer");
      if (item.kind === "questions" || item.kind === "approvals") {
        const request = { revision_arrived: item.arrived, request_seq: item.request_seq };
        const previous = { ...work, arrived: revisionArrival(work) };
        const sameRequest =
          latest.type === "verdict_before"
            ? savedDispatchRequestMatches(latest, item)
            : work.request_seq === item.request_seq;
        if (compareDispatchRequests(request, previous) > 0 || !sameRequest) {
          const renewed = {
            ...job,
            work: { ...work, ...request, entry_id: latest.id },
            session: randomUUID(),
            started: new Date().toISOString(),
          };
          await prepare(renewed, true);
          return claimAndLaunchJudge(renewed, ledger, latest.id);
        }
        Object.assign(work, request);
        if (refreshed) await prepare(job, true);
      }
    }
  }
  await storeJob(job);
  return launchJudge(session);
}
