import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import { batchRows, type DailyPlan, dailyBatches, dailyEditKey } from "./learning-daily-batches.ts";
import { type DailyEdit, readSpecText } from "./learning-daily-documents.ts";
import { editResult } from "./learning-daily-drafts.ts";
import {
  type DailyReadConfig,
  DailyReadFailure,
  getDailyFact,
  readDailyFact,
  readDailySpecMetadata,
} from "./learning-daily-history-read.ts";
import { validVersion } from "./learning-public-receipt-format.ts";

export async function planDeselectedLearningReverts(
  config: DailyReadConfig,
  records: readonly ProxyEntry[],
  plans: readonly DailyPlan[],
  owner: string,
  issue: string | undefined,
  day: string,
  blocked: ReadonlySet<string>,
  failed: (ref: string, error: DailyReadFailure) => void
): Promise<DailyEdit[]> {
  if (!issue) return [];
  const offered = new Set(plans.flatMap((plan) => plan.edits.map((edit) => edit.revert)));
  const reverts: DailyEdit[] = [];
  for (const plan of plans) {
    if (plan.issue !== issue || plan.day >= day) continue;
    for (const batch of dailyBatches(plan, owner, records) ?? []) {
      const rows = batchRows(records, batch);
      const source = rows.findLast(({ state }) => state === "open")?.ask_ref;
      const answer = asObject(rows.findLast(({ state }) => state === "answer")?.answer);
      if (
        typeof source !== "string" ||
        typeof answer?.answer_event_id !== "number" ||
        !isStrings(answer.selected)
      )
        continue;
      for (const [index, edit] of batch.edits.entries()) {
        if (answer.selected.includes(batch.options[index].label) || blocked.has(edit.artifact))
          continue;
        const key = dailyEditKey(batch.write.key, index);
        if (offered.has(key)) continue;
        let receipt = editResult(records, key);
        if (edit.keep) {
          const race = edit.keep.key;
          if (
            !records.some(
              (row) =>
                row.type === "learning_draft_decision" &&
                row.edit_key === race &&
                row.decision_key === key &&
                row.state === "kept"
            )
          )
            continue;
          receipt = editResult(records, race);
        } else if (receipt?.state !== "applied") {
          continue;
        }
        if (!receipt) continue;
        const { version, block } = receipt;
        if (!validVersion(version) || typeof block !== "string") continue;
        const ref = `dispatch://${edit.project}/artifact/${edit.artifact}`;
        const path = `/api/v1/artifacts/${edit.artifact}/text?blocks=true`;
        try {
          const spec = await readDailySpecMetadata(config, edit);
          const current = await readDailyFact(
            config,
            { kind: "proxy", item: ref, project: edit.project, revision: version, arrived: null },
            path,
            async () => {
              const snapshot = await readSpecText(
                edit.artifact,
                undefined,
                undefined,
                getDailyFact
              );
              if (snapshot.version === null || snapshot.version < version)
                throw new UnreadableDispatchFact(
                  `Dispatch did not return current Spec text at or after version ${version} of ${edit.artifact}`
                );
              return snapshot;
            }
          );
          if (
            edit.text === ""
              ? current.paragraphs.has(block)
              : current.paragraphs.get(block) !== edit.text
          )
            continue;
          reverts.push({
            ...spec,
            block: edit.text === "" ? null : block,
            baseVersion: version,
            old: edit.text || null,
            text: edit.old ?? "",
            source,
            words: edit.words,
            revert: key,
          });
        } catch (error) {
          if (!(error instanceof DailyReadFailure)) throw error;
          failed(ref, error);
        }
      }
    }
  }
  return reverts;
}
