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
  if (wakeReportLimit.getStore()) return run();
  const limit: WakeReportLimit = { remainingIndividualPosts: maxPostsPerWake - 1, omitted: 0 };
  return wakeReportLimit.run(limit, async () => {
    try {
      return await run();
    } finally {
      try {
        await wakeReportLimit.exit(() => limit.summarize?.(limit.omitted));
      } catch (error) {
        console.error(
          `Could not report ${limit.omitted} deferred owner proxy notices. ${String(error)}`
        );
      }
    }
  });
}

export async function sendWakeReportPost(
  post: () => Promise<void>,
  summarize: SummarizeOmissions,
  prepare?: () => Promise<void>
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
  try {
    await prepare?.();
  } catch (error) {
    if (limit) limit.remainingIndividualPosts++;
    throw error;
  }
  await post();
  return true;
}
