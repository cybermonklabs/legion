import { isDeepStrictEqual } from "node:util";
import { readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { deploymentDependency } from "./act-dependency.ts";
import { writeCredential, writeGrant } from "./act-grant.ts";
import { judgeInstructionScope } from "./act-instruction-scope.ts";
import { authorizeAct, currentAct, currentActRevision } from "./act-state.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { instructionSealMatches } from "./instruction-seal.ts";
import { readJudgeFacts } from "./judge-files.ts";
import { rereadInstructionDecisions } from "./judge-instruction-decisions.ts";
import { readJudgeInstructions } from "./judge-instructions.ts";
import { loadJudgeJob } from "./judge-process.ts";
import { recordedJudgeSample } from "./judge-records.ts";
import { type Ledger, stopIsCurrent } from "./ledger.ts";

export type InstructionRefusal = "instructions_changed" | "instructions_unreadable";

export class ActAuthorityChanged extends Error {
  declare readonly cause?: InstructionRefusal;

  constructor(message: string, cause?: InstructionRefusal) {
    super(message, { cause });
  }
}

export interface ReleasedGrant {
  name: string;
  id: string;
}

async function currentInstructionScope(config: ProxyConfig, entry: ProxyEntry) {
  if (entry.verdict_before_hash === undefined) return;
  if (typeof entry.judge_session !== "string")
    throw new Error("The intent has no judging session for its instructions.");
  const job = await loadJudgeJob(entry.judge_session);
  const { work } = job;
  if (
    job.configPath !== config.path ||
    work.kind !== entry.kind ||
    work.project !== entry.project ||
    work.item !== entry.item ||
    !isDeepStrictEqual(work.revision, entry.revision) ||
    work.revision_arrived !== entry.revision_arrived ||
    work.request_seq !== entry.request_seq
  ) {
    throw new Error("The saved instruction scope belongs to a different judgement.");
  }
  const { item, facts } = await readJudgeFacts(job);
  return judgeInstructionScope(config, job, item, facts, new Date().toISOString(), false);
}

export function sendingAuthority(
  config: ProxyConfig,
  entry: ProxyEntry,
  grant: ReleasedGrant,
  scope: "owner" | "project",
  phase = entry
) {
  return async (records: readonly ProxyEntry[]) => {
    const fresh = loadConfig(config.path);
    const forward = entry.type === "intent";
    if (
      fresh.changed_at !== config.changed_at ||
      !(forward ? currentAct(records, phase) : currentActRevision(records, phase))
    ) {
      throw new ActAuthorityChanged("The configuration or act changed before sending.");
    }
    if (
      writeCredential(fresh, entry).name !== grant.name ||
      writeGrant(fresh, records, grant.name) !== grant.id
    ) {
      throw new ActAuthorityChanged("The released write grant changed before sending.");
    }
    const decision = await authorizeAct(fresh, records, entry);
    if ("reason" in decision) throw new ActAuthorityChanged(decision.reason);
    if (decision.scope !== scope)
      throw new ActAuthorityChanged("The decision scope changed before sending.");
    if (!forward) return;
    if (recordedJudgeSample(records, entry) !== false)
      throw new ActAuthorityChanged("The item's revision has no unsampled draw.");
    if (deploymentDependency(entry, records) !== "ready") {
      throw new ActAuthorityChanged("The exact newer approval changed before sending.");
    }
    const { project, instructions_revision: judged } = entry;
    if (!project || !judged)
      throw new ActAuthorityChanged("The verdict has no instruction revision.");
    let current: boolean;
    try {
      const scope = await currentInstructionScope(fresh, entry);
      const { revision } = await readJudgeInstructions(
        fresh,
        project,
        records,
        undefined,
        scope,
        undefined,
        undefined,
        true
      );
      current = await instructionSealMatches(entry, revision, (sources) =>
        rereadInstructionDecisions(sources, {
          ownerEmail: fresh.owner.email,
          readDispatch: (path) => readAsDispatchOwner(fresh, path),
        })
      );
      if (loadConfig(config.path).changed_at !== fresh.changed_at)
        throw new Error("The configuration changed during instruction verification.");
    } catch {
      throw new ActAuthorityChanged(
        "The verdict’s current instruction revision could not be confirmed.",
        "instructions_unreadable"
      );
    }
    if (!current) {
      throw new ActAuthorityChanged(
        "The verdict’s instruction revision changed before sending.",
        "instructions_changed"
      );
    }
  };
}

const sendAuthorityTypes = new Set([
  "start",
  "stop",
  "grant_status",
  "round",
  "shadow_report",
  "mode_hold",
  "mode_hold_cleared",
  "principle_line",
  "principle_retired",
]);

export async function recheckGitHubSendAuthority(
  ledger: Ledger,
  config: ProxyConfig,
  entry: ProxyEntry,
  phase: ProxyEntry,
  grant: ReleasedGrant,
  scope: "owner" | "project"
): Promise<void> {
  const snapshot = await ledger.readDays();
  await sendingAuthority(config, entry, grant, scope, phase)(snapshot);
  const latest = await ledger.readDays();
  if (stopIsCurrent(latest)) throw new ActAuthorityChanged("The proxy is stopped");
  const fresh = loadConfig(config.path);
  const forward = entry.type === "intent";
  if (
    fresh.changed_at !== config.changed_at ||
    !(forward ? currentAct(latest, phase) : currentActRevision(latest, phase)) ||
    writeGrant(fresh, latest, grant.name) !== grant.id ||
    (forward &&
      (recordedJudgeSample(latest, entry) !== false ||
        deploymentDependency(entry, latest) !== "ready")) ||
    !isDeepStrictEqual(
      snapshot.filter(({ type }) => sendAuthorityTypes.has(type)),
      latest.filter(({ type }) => sendAuthorityTypes.has(type))
    )
  ) {
    throw new ActAuthorityChanged("The act's authority changed during the final GitHub check.");
  }
}
