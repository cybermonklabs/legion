import { isDeepStrictEqual } from "node:util";
import type { JsonValue } from "../kinds/registry.ts";
import type { ProxyEntry } from "./entry.ts";
import { isStrings, stringField } from "./json.ts";
import { sampleChoice } from "./sample-dispatch.ts";
import { SAMPLE_VERDICTS, type SampleCandidate } from "./sample-types.ts";
import { asSampleDraw, type DurableSampleDraw } from "./sample-wake-draw.ts";
import { itemKey, stableRevision } from "./wake-state.ts";

type RecordedCandidate = Omit<SampleCandidate, "question" | "options" | "multiple">;

export interface CompletedDraw {
  draw: DurableSampleDraw;
  item: RecordedCandidate;
}

interface CompletedCohort {
  wakeId: string;
  wokeAt: string;
  share: number;
  complete: boolean;
  draws: CompletedDraw[];
}

const closedWithoutVerdict: Record<string, true> = {
  owner_wait: true,
  owner_answer: true,
  cancelled: true,
};
const actionLabels: Record<string, string> = {
  approve: "Approve",
  request_changes: "Request changes",
  reject: "Reject",
};

export function completedSampleCohorts(records: readonly ProxyEntry[]): Iterable<CompletedCohort> {
  const found = new Map(records.filter(({ type }) => type === "found").map((row) => [row.id, row]));
  const byItem = new Map<string, ProxyEntry[]>();
  const latestFound = new Map<string, ProxyEntry>();
  const cohorts = new Map<string, CompletedCohort>();
  for (const row of records) {
    if (!row.item || row.revision === undefined) continue;
    if (row.type === "found") latestFound.set(itemKey(row.kind, row.item), row);
    const id = JSON.stringify([row.kind, row.item, stableRevision(row.revision as JsonValue)]);
    const rows = byItem.get(id);
    if (rows) rows.push(row);
    else byItem.set(id, [row]);
  }
  for (const rows of byItem.values()) {
    const draws = rows.flatMap((row) => asSampleDraw(row) ?? []);
    const [draw] = draws;
    if (!draw) continue;
    if (draws.length !== 1 || !draw.sampling_wake_id || !draw.found_id) {
      throw new Error(
        `The sample draw of ${draw.item} needs one recorded source observation and wake`
      );
    }
    const cohort = cohorts.get(draw.sampling_wake_id) ?? {
      wakeId: draw.sampling_wake_id,
      wokeAt: draw.at,
      share: draw.rate,
      complete: true,
      draws: [],
    };
    if (cohort.share !== draw.rate || cohort.wokeAt !== draw.at) {
      throw new Error(`Sampling wake ${cohort.wakeId} has contradictory draws`);
    }
    cohorts.set(cohort.wakeId, cohort);
    const source = found.get(draw.found_id);
    if (
      !source ||
      source.kind !== draw.kind ||
      source.item !== draw.item ||
      source.project !== draw.project ||
      !isDeepStrictEqual(source.revision, draw.revision) ||
      typeof source.arrived !== "string" ||
      typeof source.source_observed_at !== "string"
    ) {
      throw new Error(`The source observation of ${draw.item} does not match the recorded draw`);
    }
    const verdict = rows.findLast((row) => row.type === "verdict" && row.state === "final");
    if (!verdict) {
      const terminal = rows.some(
        (row) =>
          Object.hasOwn(closedWithoutVerdict, row.type) ||
          (row.type === "handled" && row.state === "closed") ||
          (row.type === "verdict" && row.state === "verdict")
      );
      const current = latestFound.get(itemKey(draw.kind, draw.item));
      const superseded = current && !isDeepStrictEqual(current.revision, draw.revision);
      if (!terminal && !superseded) cohort.complete = false;
      continue;
    }
    const category = SAMPLE_VERDICTS.find((value) => value === verdict.verdict);
    if (
      !category ||
      verdict.project !== draw.project ||
      verdict.sample !== draw.sampled ||
      typeof verdict.judge_session !== "string" ||
      !verdict.judge_session
    ) {
      throw new Error(`The verdict of ${draw.item} does not match the recorded draw`);
    }
    const actText = stringField(verdict, "act_text");
    const selected = verdict.selected ?? [];
    if (!isStrings(selected)) throw new Error(`Invalid selected options in verdict ${verdict.id}`);
    const choice =
      category !== "act"
        ? category
        : draw.kind === "questions"
          ? sampleChoice(selected, actText)
          : (actionLabels[stringField(verdict, "action")] ?? "");
    if (!choice) {
      throw new Error(`Invalid sample choice in verdict ${verdict.id}`);
    }
    cohort.draws.push({
      draw,
      item: {
        key: draw.item,
        kind: draw.kind,
        project: draw.project,
        revision: stableRevision(draw.revision as JsonValue),
        source: draw.item.startsWith("dispatch://") ? "dispatch" : "github",
        arrivedAt: source.arrived,
        sourceObservedAt: source.source_observed_at,
        verdictEntry: verdict.id,
        judgeSession: verdict.judge_session,
        mode: draw.mode,
        verdict: {
          category,
          choice,
          text:
            actText ||
            stringField(verdict, "hold_reason") ||
            stringField(verdict, "cannot_judge_reason"),
        },
      },
    });
  }
  return cohorts.values();
}
