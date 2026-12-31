import type { Kind, Mode, ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";

export type EffectiveModeResult =
  | { mode: "decide"; scope: "owner" | "project"; reason?: never }
  | { mode: Exclude<Mode, "decide">; scope?: never; reason?: string };

function latest(previous: ProxyEntry | undefined, record: ProxyEntry): ProxyEntry {
  return !previous || Date.parse(record.at) >= Date.parse(previous.at) ? record : previous;
}

export function effectiveModeResult(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  kind: Kind,
  project?: string
): EffectiveModeResult {
  const projectMode = project ? config.projects[project]?.kinds?.[kind] : undefined;
  const mode = projectMode ?? config.kinds[kind];
  if (mode !== "decide") return { mode };

  let ownerRound: ProxyEntry | undefined;
  let projectRound: ProxyEntry | undefined;
  let historicalRound: ProxyEntry | undefined;
  let ownerHold: ProxyEntry | undefined;
  let projectHold: ProxyEntry | undefined;
  for (const record of records) {
    if (record.kind !== kind) continue;
    if (record.type === "round") {
      if (record.measurement === "shadow") {
        if (record.project === undefined) {
          ownerRound = latest(ownerRound, record);
        } else if (record.project === project) {
          projectRound = latest(projectRound, record);
        }
      }
      if (record.measurement === "historical" && record.project === undefined) {
        historicalRound = latest(historicalRound, record);
      }
    } else if (record.type === "mode_hold" || record.type === "mode_hold_cleared") {
      if (record.project === undefined) {
        ownerHold = latest(ownerHold, record);
      } else if (record.project === project) {
        projectHold = latest(projectHold, record);
      }
    }
  }

  const round = projectRound ?? ownerRound;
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
  const roundAt = Date.parse(round.at);
  const configAt = Date.parse(config.changed_at);
  const answered = records.some((record) => {
    if (
      record.type !== "shadow_report" ||
      record.kind !== kind ||
      record.project !== round.project ||
      record.round_id !== round.id ||
      record.report !== round.report ||
      typeof record.answered_at !== "string"
    )
      return false;
    const answeredAt = Date.parse(record.answered_at);
    return roundAt <= answeredAt && answeredAt < configAt;
  });
  if (!answered) {
    return {
      mode: "shadow",
      reason: "No matching shadow report was answered before the config edit",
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
  return { mode: "decide", scope: projectRound ? "project" : "owner" };
}

export function effectiveMode(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  kind: Kind,
  project?: string
): Mode {
  return effectiveModeResult(config, records, kind, project).mode;
}
