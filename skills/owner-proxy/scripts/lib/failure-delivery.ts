import { captureCommand } from "./commands.ts";
import type { ReportDelivery } from "./failure-report.ts";
import { appendRunReport } from "./run-report-file.ts";

async function postComment(
  delivery: ReportDelivery,
  summarizeDispatchOmissions?: (count: number) => Promise<void>
): Promise<boolean> {
  const result = await captureCommand(
    ["dispatch", "comment", "--ref", delivery.issue, "--body-file", "-"],
    { timeoutMs: 30_000, stdin: delivery.body, summarizeDispatchOmissions }
  );
  if (result.dispatchPostOmitted) return false;
  if (result.code === 0) return true;
  const detail = (result.stderr || result.stdout).trim();
  throw new Error(
    `dispatch comment ${result.timedOut ? "timed out" : `exited ${result.code}`}${detail ? `: ${detail}` : ""}`
  );
}

export function sendFailure(delivery: ReportDelivery): Promise<boolean> {
  return postComment(delivery, async (count) => {
    const record = {
      at: new Date().toISOString(),
      destination: delivery.issue,
      count,
    };
    await appendRunReport({ type: "report_posts_omitted", ...record });
    try {
      await postComment({
        ...delivery,
        body: `${count} additional owner proxy reports were omitted.`,
      });
    } catch (error) {
      await appendRunReport({
        type: "report_omission_post_failed",
        ...record,
        error: String(error),
      });
      return;
    }
    await appendRunReport({ type: "report_omission_posted", ...record });
  });
}
