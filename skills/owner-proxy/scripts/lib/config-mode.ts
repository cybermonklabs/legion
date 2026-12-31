import type { Kind, Mode, ProxyConfig } from "./config.ts";
import { credentialFor } from "./config-credentials.ts";
import { compareDatedTimes, datedNanoseconds } from "./dated-time.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field, stringField } from "./json.ts";
import { latestHistoricalRound } from "./spec-round-versions.ts";

export type EffectiveModeResult =
  | { mode: "decide"; scope: "owner" | "project"; reason?: never }
  | { mode: Exclude<Mode, "decide">; scope?: never; reason?: string };

function latest(previous: ProxyEntry | undefined, record: ProxyEntry): ProxyEntry {
  return !previous || Date.parse(record.at) >= Date.parse(previous.at) ? record : previous;
}

function measuredMode(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  kind: Kind,
  project?: string
): EffectiveModeResult {
  const projectMode = project ? config.projects[project]?.kinds?.[kind] : undefined;
  const mode = projectMode ?? config.kinds[kind];
  if (mode !== "decide") return { mode };

  const modeProject = projectMode === undefined ? undefined : project;
  let shadowRound: ProxyEntry | undefined;
  let historicalRound: ProxyEntry | undefined;
  let ownerHold: ProxyEntry | undefined;
  let projectHold: ProxyEntry | undefined;
  for (const record of records) {
    if (record.kind !== kind) continue;
    if (record.type === "round") {
      if (record.measurement === "shadow" && record.project === modeProject) {
        shadowRound = latest(shadowRound, record);
      }
      if (record.measurement === "historical" && record.project === undefined) {
        historicalRound = latestHistoricalRound(historicalRound, record);
      }
    } else if (record.type === "mode_hold" || record.type === "mode_hold_cleared") {
      if (record.project === undefined) {
        ownerHold = latest(ownerHold, record);
      } else if (record.project === project) {
        projectHold = latest(projectHold, record);
      }
    }
  }

  const round = shadowRound;
  if (!round) return { mode: "shadow", reason: "No measured shadow round for this kind" };
  if (round.state !== "met") {
    return {
      mode: "shadow",
      reason: `Latest shadow round is ${round.state === "unmet" ? "unmet" : "unmeasured"}`,
    };
  }
  if (typeof round.report !== "string" || !round.report.trim()) {
    return { mode: "shadow", reason: "The shadow round does not identify its report" };
  }
  const minimum = config.shadow_minimum_answers[kind];
  if (
    typeof round.owner_answers !== "number" ||
    !Number.isSafeInteger(round.owner_answers) ||
    round.owner_answers < minimum
  ) {
    return { mode: "shadow", reason: `Shadow round requires at least ${minimum} owner answers` };
  }
  const answered = records.some((record) => {
    if (
      record.type !== "shadow_report" ||
      record.kind !== kind ||
      record.project !== round.project ||
      record.round_id !== round.id ||
      record.report !== round.report ||
      datedNanoseconds(record.answered_at) === null ||
      (record.opened_at !== undefined &&
        !(compareDatedTimes(record.opened_at, record.answered_at) < 0))
    )
      return false;
    return (
      compareDatedTimes(round.at, record.at) <= 0 &&
      compareDatedTimes(record.at, config.changed_at) < 0
    );
  });
  if (!answered) {
    return {
      mode: "shadow",
      reason: "No matching shadow report acknowledgement was recorded before the config edit",
    };
  }

  if (ownerHold?.type === "mode_hold")
    return { mode: "shadow", reason: "Owner mode hold is active" };
  if (projectHold?.type === "mode_hold")
    return { mode: "shadow", reason: `Mode hold is active for ${project}` };
  if ((kind === "approvals" || kind === "questions") && historicalRound?.state !== "met") {
    return {
      mode: "shadow",
      reason: "Requires a met result from the latest owner-wide historical round",
    };
  }
  return { mode: "decide", scope: modeProject === undefined ? "owner" : "project" };
}

export function modeForGrantRequests(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  kind: Kind,
  project?: string
): Mode {
  return measuredMode(config, records, kind, project).mode;
}

export function effectiveModeResult(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  kind: Kind,
  project?: string
): EffectiveModeResult {
  const measured = measuredMode(config, records, kind, project);
  if (measured.mode !== "decide") return measured;
  const dispatch = kind === "approvals" || kind === "questions";
  let status: ProxyEntry | undefined;
  let started = false;
  for (let index = records.length - 1; index >= 0; index--) {
    const entry = records[index];
    if (entry.kind !== "proxy") continue;
    if (entry.type === "grant_status" && entry.config_at === config.changed_at) status ??= entry;
    if (entry.type === "start") {
      started = true;
      if (status?.start_id !== entry.id) status = undefined;
      break;
    }
  }
  if (!started)
    return dispatch ? { mode: "shadow", reason: "The owner proxy has not started" } : measured;
  if (!status)
    return { mode: "shadow", reason: "Write grants have not been checked for this start" };
  const reason = asObject(status.write_holds)?.[kind];
  if (typeof reason === "string") return { mode: "shadow", reason };
  if (dispatch) {
    const secret = credentialFor(config, "dispatch", "write");
    if (!secret || !stringField(status.write_grants, secret))
      return { mode: "shadow", reason: "No verified Dispatch write grant for this start" };
    const expiry = field(status.write_grant_expiries, secret);
    if (expiry !== null && !(typeof expiry === "string" && Date.parse(expiry) > Date.now()))
      return { mode: "shadow", reason: "Dispatch write grant expired or has no verified expiry" };
  }
  return measured;
}

export function effectiveMode(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  kind: Kind,
  project?: string
): Mode {
  return effectiveModeResult(config, records, kind, project).mode;
}
