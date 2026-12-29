import type { JsonValue } from "../kinds/registry.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { actorFields } from "./learning-ledger.ts";
import { dispatchLesson } from "./learning-records.ts";
import type { Ledger } from "./ledger.ts";

export async function recoverDispatchCorrections(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[]
) {
  for (const row of records) {
    const { kind, item, project, revision, event_id, event_at } = row;
    if (
      row.type !== "owner_answer" ||
      row.trigger !== undefined ||
      row.state !== "closed" ||
      (kind !== "questions" && kind !== "approvals") ||
      !item ||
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
