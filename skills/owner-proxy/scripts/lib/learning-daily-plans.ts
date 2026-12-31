import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { recoverDailyAsk } from "./learning-daily-asks.ts";
import { batchRows, dailyBatches } from "./learning-daily-batches.ts";
import { type DailyEdit, proposeEdits } from "./learning-daily-documents.ts";
import { dayPlans } from "./learning-daily-schedule.ts";
import { ownerWords } from "./learning-daily-sources.ts";

export async function planDailyEdits(
  config: ProxyConfig,
  records: ProxyEntry[],
  day: string,
  from: Date,
  to: Date,
  failed: (ref: string, error: unknown) => void
) {
  const owner = config.owner.email.toLowerCase();
  const pendingAsks = new Set<string>();
  const unreadableRoots = new Set<string>();
  for (const prior of dayPlans(records, owner)) {
    for (const batch of dailyBatches(prior.day, prior.edits, owner)) {
      const rows = batchRows(records, batch);
      const phase = rows.at(-1)?.state;
      if (phase !== "asking" && phase !== "receipt") continue;
      try {
        const receipt = await recoverDailyAsk(batch, owner, rows);
        if (receipt) pendingAsks.add(receipt.id);
      } catch (error) {
        unreadableRoots.add(batch.write.ref);
        const { project, slug } = batch.edits[0];
        unreadableRoots.add(`dispatch://${project}/artifact/${slug}`);
        failed(batch.write.ref, error);
      }
    }
  }
  const sources = await ownerWords(config, records, from, to, failed, pendingAsks, unreadableRoots);
  const proposals = await proposeEdits(config, sources, failed);
  return deduplicateEdits(proposals, records, owner).filter((edit) => {
    try {
      dailyBatches(day, [edit], owner);
      return true;
    } catch (error) {
      failed(`dispatch://${edit.project}/artifact/${edit.artifact}`, error);
      return false;
    }
  });
}
function deduplicateEdits(edits: DailyEdit[], records: ProxyEntry[], owner: string) {
  const alreadyProposed = new Set(
    dayPlans(records, owner).flatMap(({ edits }) =>
      edits.map(({ artifact, block, words }) => JSON.stringify([artifact, block, words]))
    )
  );
  const target = new Set<string>();
  return edits.filter(({ artifact, block, words, text }) => {
    const identity = JSON.stringify([artifact, block, words]);
    const location = JSON.stringify([artifact, block ?? text]);
    if (alreadyProposed.has(identity) || target.has(location)) return false;
    target.add(location);
    return true;
  });
}
