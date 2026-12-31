import { captureCommand } from "./commands.ts";
import type { ReportDelivery } from "./failure-report.ts";

export async function sendFailure(delivery: ReportDelivery): Promise<boolean> {
  const result = await captureCommand(
    ["dispatch", "comment", "--ref", delivery.issue, "--body-file", "-"],
    { timeoutMs: 30_000, stdin: delivery.body }
  );
  if (result.dispatchPostOmitted) return false;
  if (result.code === 0) return true;
  const detail = (result.stderr || result.stdout).trim();
  throw new Error(
    `dispatch comment ${result.timedOut ? "timed out" : `exited ${result.code}`}${detail ? `: ${detail}` : ""}`
  );
}
