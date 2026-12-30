import { AsyncLocalStorage } from "node:async_hooks";

type SummarizeOmissions = (omitted: number) => Promise<void>;

interface WakeReportLimit {
  remainingIndividualPosts: number;
  omitted: number;
  summarize?: SummarizeOmissions;
}

const wakeReportLimit = new AsyncLocalStorage<WakeReportLimit>();
const maxPostsPerWake = 4;

export async function withWakeReportLimit<T>(run: () => Promise<T>): Promise<T> {
  const limit: WakeReportLimit = { remainingIndividualPosts: maxPostsPerWake - 1, omitted: 0 };
  return wakeReportLimit.run(limit, async () => {
    try {
      return await run();
    } finally {
      try {
        await wakeReportLimit.exit(() => limit.summarize?.(limit.omitted));
      } catch (error) {
        console.error(
          `Could not record the omitted count (${limit.omitted}) for this wake. ${String(error)}`
        );
      }
    }
  });
}

export async function sendWakeReportPost(
  post: () => Promise<void>,
  summarize: SummarizeOmissions
): Promise<boolean> {
  const limit = wakeReportLimit.getStore();
  if (limit) {
    if (limit.remainingIndividualPosts === 0) {
      limit.omitted++;
      limit.summarize ??= summarize;
      return false;
    }
    limit.remainingIndividualPosts--;
  }
  await post();
  return true;
}
