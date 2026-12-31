import type { JsonValue, SourceEvent } from "../kinds/registry.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { actorFields } from "./learning-ledger.ts";
import { dispatchLesson } from "./learning-records.ts";
import { recoverReviewAsks } from "./learning-review-ask.ts";
import { isGeneratedSampleAsk, isSelectedSample, type LearningSamples, readLearningSamples } from "./learning-samples.ts";
import { openLedger, type Ledger } from "./ledger.ts";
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
  let records = state.records;
  if (scope.kind === "questions") {
    const ledger = openLedger(config.ledger);
    const current = await ledger.readDays();
    await recoverReviewAsks(ledger, current, { item: event.item.item });
    records = current;
  }
  const fields = dispatchLesson(event, scope.kind, config.owner.email, records);
  if (!fields || (fields.trigger === "direct" &&
    isSelectedSample(samples, scope.kind, event.item.item, event.item.revision))) return;
  await state.append({ ...fields, mode, state: "final" });
}

export async function prepareLearningWake(
  { config, ledger }: { config: ProxyConfig; ledger: Ledger },
  state: WakeState
) {
  const samples = await readLearningSamples(config, []);
  state.ownerHolds.push((kind, item) => kind === "questions" && isGeneratedSampleAsk(samples, item));
  await recoverReviewAsks(ledger, await ledger.readDays(), {
    async unreadable(ref, matches, error) {
      state.ownerHolds.push((kind, item) => kind === "questions" && matches(item));
      await state.report({
        type: "source_unreadable",
        key: `learning-review-asks:${ref}`,
        kind: "questions",
        item: ref,
        message: `Learning could not verify pending review asks for ${ref}: ${String(error)}`,
      });
    },
  });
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
          ...actorFields(),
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
