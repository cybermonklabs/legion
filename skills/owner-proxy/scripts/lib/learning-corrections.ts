import type { JsonValue, SourceEvent } from "../kinds/registry.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { holdUnreceiptedLearningAsks } from "./learning-daily-schedule.ts";
import { dispatchLesson } from "./learning-records.ts";
import {
  isGeneratedSampleAsk,
  isSelectedSample,
  type LearningSamples,
  readLearningSamples,
} from "./learning-samples.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import type { WakeScope, WakeState } from "./wake-state.ts";

export async function observeDispatchAnswer(
  state: WakeState,
  event: SourceEvent,
  scope: WakeScope,
  config: ProxyConfig
) {
  if (event.ownerAnswer === undefined) return;
  const samples = await readLearningSamples(config, []);
  if (isGeneratedSampleAsk(samples, event.item.item)) return true;
  const mode = scope.mode(event.item.project);
  if (mode === "off") return;
  if (scope.kind === "questions") {
    const item = event.item.item;
    await holdUnreceiptedLearningAsks(config, openLedger(config.ledger), state, item);
    if (state.ownerHolds.some((holds) => holds(scope.kind, item))) return true;
  }
  const fields = dispatchLesson(event, scope.kind, config.owner.email, state.records);
  if (
    !fields ||
    (fields.trigger === "direct" &&
      isSelectedSample(samples, scope.kind, event.item.item, event.item.revision))
  )
    return;
  await state.append({ ...fields, mode, state: "final" });
}

export async function prepareLearningWake({ config }: { config: ProxyConfig }, state: WakeState) {
  const samples = await readLearningSamples(config, []);
  state.ownerHolds.push(
    (kind, item) => kind === "questions" && isGeneratedSampleAsk(samples, item)
  );
}

export async function recoverDispatchCorrections(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[],
  samples: LearningSamples
) {
  for (const row of records) {
    const { kind, item, project, revision, event_id, event_at } = row;
    if (
      row.type !== "owner_answer" ||
      row.trigger !== undefined ||
      row.state !== "closed" ||
      (kind !== "questions" && kind !== "approvals") ||
      !item ||
      isGeneratedSampleAsk(samples, item) ||
      !project ||
      revision === undefined ||
      typeof event_id !== "number" ||
      !Number.isSafeInteger(event_id) ||
      event_id <= 0 ||
      typeof event_at !== "string" ||
      !asObject(asObject(row.previous_answer)?.act)
    )
      continue;
    const mode = effectiveMode(config, records, kind, project);
    if (mode === "off") continue;
    const fields = dispatchLesson(
      {
        id: event_id,
        at: event_at,
        state: "closed",
        item: { item, project, revision: revision as JsonValue, arrived: null },
        ownerAnswer: row.owner_answer,
        previousAnswer: row.previous_answer,
      },
      kind,
      config.owner.email,
      records,
      row.id
    );
    if (fields?.trigger !== "correction") continue;
    records.push(
      await ledger.append(
        newEntry({
          session: proxySession(),
          ...fields,
          type: "owner_answer",
          mode,
          state: "final",
          source_entry: row.id,
        })
      )
    );
  }
}
