import type { ProxyConfig } from "./config.ts";
import type { DecisionQualification } from "./decision-read-qualification.ts";
import type { ProxyEntry } from "./entry.ts";
import { withJudgeRead } from "./judge-read-failures.ts";
import { type DailyFactRead, getDailyFact } from "./learning-daily-history-read.ts";
import { pendingDailyAsks } from "./learning-daily-schedule.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import { readLearningSamples } from "./learning-samples.ts";
import type { RequestBinding } from "./request-binding.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export async function decisionQualification(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  work?: RequestBinding & { revision_arrived?: string }
): Promise<DecisionQualification> {
  const generated = new Set(records.flatMap((row) => learningReviewAskId(row) ?? []));
  const limits: string[] = [];
  const read: DailyFactRead | undefined = work
    ? (path, decode) =>
        withJudgeRead(
          config,
          work,
          path,
          async () => decode(await getDailyFact(path)),
          undefined,
          (error) => !(error instanceof WakeDeadlineExceeded)
        )
    : undefined;
  try {
    for await (const pending of pendingDailyAsks(
      records,
      config.owner.email.toLowerCase(),
      undefined,
      undefined,
      read
    )) {
      if ("error" in pending) {
        if (work) throw pending.error;
        limits.push(`${pending.roots[0]}: ${String(pending.error)}`);
      } else {
        generated.add(pending.id);
      }
    }
    const samples = work
      ? await withJudgeRead(config, work, "owner learning sample journal", () =>
          readLearningSamples(config, records)
        )
      : await readLearningSamples(config, records);
    return {
      generated: [...new Set([...generated, ...samples.asks])],
      disagreements: Object.fromEntries(
        [...samples.lessons].flatMap(([ref, { answer }]) => {
          const id = reviewAskId(ref);
          if (!id) return [];
          const { at, user, choice, selected, text } = answer;
          return [[id, { at, user, choice, selected, text }]];
        })
      ),
      ...(limits.length ? { unreadable: limits.join("\n") } : {}),
    };
  } catch (error) {
    if (work) throw error;
    return {
      generated: [...generated],
      disagreements: {},
      unreadable: [...limits, String(error)].join("\n"),
    };
  }
}
