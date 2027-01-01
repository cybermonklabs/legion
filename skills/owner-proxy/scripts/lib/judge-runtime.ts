import { randomUUID } from "node:crypto";
import { effectiveMode, loadConfig, type ProxyConfig } from "./config.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import type { DispatchItem } from "./dispatch-request.ts";
import { trackPacketReads } from "./judge-dispatch-reads.ts";
import { type PrepareJudgePackets, prepareJudgePacket, readJudgeFacts } from "./judge-files.ts";
import {
  claimAndLaunchJudge,
  holdBeforeJudgeLaunch,
  type JudgeLaunchResult,
  type JudgePrelaunch,
  judgeDirectory,
  loadJudgeJob,
  type RunningJudge,
} from "./judge-process.ts";
import { sameRequestArrival } from "./judge-request.ts";
import type { JudgeReplayGuidance } from "./judge-spec-guidance.ts";
import {
  JUDGE_TIMEOUT_MS,
  type JudgeJob,
  matchesWork,
  readWork,
  stopIsCurrent,
} from "./judge-work.ts";
import { isOwnLearningApproval, isOwnLearningAsk } from "./learning-daily-schedule.ts";
import { LedgerConflictError, openLedger } from "./ledger.ts";
import {
  ledgerRef,
  readLedgerLocation,
  requireCurrentLedger,
  withLedgerLocationLock,
} from "./lifecycle-location.ts";
import { withIndependentWakeDeadline } from "./wake-deadline.ts";

export { RequiredReadFailed, trackDispatchRead } from "./judge-dispatch-reads.ts";
export {
  type JudgeLaunchResult,
  type JudgePrelaunch,
  judgeDirectory,
  loadJudgeJob,
  type RunningJudge,
} from "./judge-process.ts";
export { resumeJudge } from "./judge-resume.ts";

export async function withJudgeLedger(session: string, run: (job: JudgeJob) => Promise<void>) {
  const job = await loadJudgeJob(session);
  await withLedgerLocationLock(job.configPath, false, () => {
    if (!job.standalone) job.ledger = readLedgerLocation(job.configPath) ?? job.ledger;
    return run(job);
  });
}

export function loadActiveJudgeConfig(job: JudgeJob): ProxyConfig {
  const config = loadConfig(job.configPath);
  const ref = ledgerRef(job.ledger);
  const configured = job.standalone ? (job.standaloneLedgerBase ?? ref) : ref;
  if (ledgerRef(config.ledger) !== configured)
    throw new LedgerConflictError("The saved job's ledger differs from the configured ledger");
  return config;
}

export async function refuseOwnLearningApproval(item: DispatchItem, config: ProxyConfig) {
  if (item.kind !== "approvals") return;
  const records = await openLedger(config.ledger).readDays();
  if (await isOwnLearningApproval(config, records, item))
    throw new Error("The owner reviews the proxy's daily Spec approvals");
}

export function startJudge(
  input: unknown,
  config: ProxyConfig,
  preparePackets?: PrepareJudgePackets,
  ledgerOverride?: string,
  started?: string,
  replayGuidance?: JudgeReplayGuidance
): Promise<RunningJudge>;
export function startJudge(
  input: unknown,
  config: ProxyConfig,
  preparePackets: PrepareJudgePackets | undefined,
  ledgerOverride: string | undefined,
  started: string | undefined,
  replayGuidance: JudgeReplayGuidance | undefined,
  prelaunch: JudgePrelaunch | undefined
): Promise<JudgeLaunchResult>;
export async function startJudge(
  input: unknown,
  config: ProxyConfig,
  preparePackets?: PrepareJudgePackets,
  ledgerOverride?: string,
  started = new Date().toISOString(),
  replayGuidance?: JudgeReplayGuidance,
  prelaunch?: JudgePrelaunch
): Promise<JudgeLaunchResult> {
  const work = readWork(input);
  const standalone = work.entry_id === null;
  const dispatch = work.kind === "approvals" || work.kind === "questions";
  if (dispatch && work.project !== dispatchAskTarget(work.item).project) {
    throw new Error("The work project does not match the ask reference");
  }
  if (ledgerOverride !== undefined && !standalone)
    throw new Error("Only standalone judgement can override the configured ledger");
  const ref = standalone
    ? ledgerRef(ledgerOverride ?? config.ledger)
    : requireCurrentLedger(config);
  const ledger = openLedger(ref);
  const records = await ledger.readDays();
  const history = records.filter((entry) => matchesWork(entry, work));
  const latest = history.at(-1);
  if (
    !standalone &&
    dispatch &&
    latest?.type === "retry" &&
    work.revision_arrived === undefined &&
    typeof latest.revision_arrived === "string" &&
    sameRequestArrival(latest.revision_arrived, work.arrived)
  ) {
    const found = history.findLast(({ type }) => type === "found");
    if (
      found &&
      found.revision_arrived === undefined &&
      sameRequestArrival(found.arrived, work.arrived)
    )
      work.revision_arrived = latest.revision_arrived;
  }
  if (
    !standalone &&
    dispatch &&
    ((latest?.revision_arrived !== undefined &&
      !sameRequestArrival(latest.revision_arrived, work.revision_arrived)) ||
      (latest?.request_seq !== undefined && latest.request_seq !== work.request_seq))
  ) {
    throw new LedgerConflictError(`The work item is no longer current: ${work.item}`);
  }
  const mode = effectiveMode(config, records, work.kind, work.project);
  if (mode === "off" || stopIsCurrent(records))
    throw new Error("This item is outside the running proxy's scope");
  const renewedApproval =
    standalone &&
    work.kind === "approvals" &&
    work.request_seq !== undefined &&
    latest?.type === "verdict" &&
    latest.state === "final" &&
    typeof latest.request_seq === "number" &&
    work.request_seq > latest.request_seq;
  if (
    latest &&
    !renewedApproval &&
    !["found", "slot_free", "retry", "stale_caught", "cancelled"].includes(latest.type)
  ) {
    throw new LedgerConflictError(`Item already has a judge or verdict: ${work.item}`);
  }
  if (
    work.entry_id !== (latest?.id ?? null) &&
    !renewedApproval &&
    !(standalone && latest?.type === "retry" && latest.standalone === true) &&
    !(latest?.type === "slot_free" && history.at(-2)?.id === work.entry_id)
  ) {
    throw new LedgerConflictError(`The work item is no longer current: ${work.item}`);
  }
  const job: JudgeJob = {
    work: {
      ...work,
      mode: standalone || work.mode === "shadow" ? "shadow" : mode,
    },
    session: randomUUID(),
    configPath: config.path,
    checkout: process.cwd(),
    standalone,
    ledger: ref,
    ...(ledgerOverride !== undefined ? { standaloneLedgerBase: ledgerRef(config.ledger) } : {}),
    started,
    ...(replayGuidance !== undefined && { replayGuidance }),
  };
  const prepare = async () => {
    if (work.kind === "questions") {
      const authority = ledgerRef(config.ledger);
      const learningRecords = ref === authority ? records : await openLedger(authority).readDays();
      if (await isOwnLearningAsk(config, learningRecords, work.item))
        throw new Error("The owner answers the proxy's learning asks");
    }
    job.work.packetDir ??= await preparePackets?.();
    await prepareJudgePacket(job, config.owner.email, judgeDirectory(job.session), {
      boundArrival: standalone && (job.work.revision_arrived !== undefined || renewedApproval),
      ...trackPacketReads(config, work),
    });
    if (work.kind === "questions" || work.kind === "approvals") {
      const { item } = await readJudgeFacts(job, "newer");
      if (item.kind === "questions" || item.kind === "approvals") {
        job.work.revision_arrived = item.arrived;
        job.work.request_seq = item.request_seq;
      }
    }
    return prelaunch && holdBeforeJudgeLaunch(job, config, ledger, latest, prelaunch);
  };
  const held = standalone
    ? await withIndependentWakeDeadline(
        { deadlineMs: Date.parse(job.started) + JUDGE_TIMEOUT_MS - Date.now() },
        prepare
      )
    : await prepare();
  return held ?? claimAndLaunchJudge(job, ledger, latest?.id ?? null);
}
