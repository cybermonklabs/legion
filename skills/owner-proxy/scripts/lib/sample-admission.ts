import { isDeepStrictEqual } from "node:util";
import type { DispatchRead } from "../kinds/dispatch/transport.ts";
import { effectiveMode, loadConfig, type ProxyConfig } from "./config.ts";
import { type Ledger, stopIsCurrent } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";
import { prepareSampleCandidate } from "./sample-candidates.ts";
import { readSampleJournal } from "./sample-journal.ts";
import type { SampleJournalStore } from "./sample-journal-file.ts";
import { drawKey } from "./sample-population.ts";
import { completedSampleCohorts } from "./sample-wake-verdicts.ts";

export function sampleOpeningAdmission(
  config: ProxyConfig,
  ledger: Ledger,
  journal: SampleJournalStore,
  readSource: DispatchRead
) {
  const ref = requireCurrentLedger(config);
  return async (key: string) => {
    const state = readSampleJournal(await journal.read());
    const attempt = [...state.openings.values()]
      .map((rows) => rows.at(-1))
      .find((row) => row?.key === key);
    if (!attempt) throw new Error("The sample ask has no journaled opening");
    const fixed = state.fixed.get(drawKey(attempt.wakeId, attempt.identity));
    if (!fixed) throw new Error("The sample ask has no recorded commitment");
    const fresh = loadConfig(config.path);
    const records = await ledger.readDays();
    const current = [...completedSampleCohorts(records)]
      .find(({ wakeId }) => wakeId === attempt.wakeId)
      ?.draws.find(({ item }) => item.verdictEntry === fixed.item.verdictEntry);
    if (
      !current ||
      stopIsCurrent(records) ||
      requireCurrentLedger(fresh) !== ref ||
      fresh.changed_at !== config.changed_at ||
      fresh.report_to !== config.report_to ||
      fresh.owner.email !== attempt.request.asked_of ||
      effectiveMode(fresh, records, current.item.kind, current.item.project) === "off"
    )
      throw new Error("The sample ask no longer has current source or configuration authority");
    const prompt = await prepareSampleCandidate(current, fresh, records, readSource);
    if (
      prompt.question !== fixed.item.question ||
      !isDeepStrictEqual(prompt.options, fixed.item.options) ||
      (prompt.multiple ?? false) !== (fixed.item.multiple ?? false) ||
      loadConfig(config.path).changed_at !== fresh.changed_at ||
      stopIsCurrent(await ledger.readDays())
    )
      throw new Error("The sample wording or configuration changed before its ask");
  };
}
