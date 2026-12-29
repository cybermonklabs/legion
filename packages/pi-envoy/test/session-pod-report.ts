import { join } from "node:path";
import { runReportingProcess } from "@legion/pi-shared/test/report-process";
import { timeLeft } from "@legion/test-fixtures/wait";

export const REPORT_MARKER = "session-pod-report ";

export interface Report {
  readonly session: string;
  readonly claims: readonly { readonly role: string; readonly session_id: string }[];
  readonly lines: readonly string[];
  readonly children?: readonly (Report & { readonly spawn: string })[];
}

export async function runSessionPod(options: {
  readonly session: string;
  readonly spawn?: boolean;
  readonly env?: Record<string, string | undefined>;
  readonly cwd?: string;
}): Promise<Report> {
  const deadline = String(Date.now() + Math.floor(timeLeft() / 2));
  return (await runReportingProcess({
    script: join(import.meta.dir, "session-pod-process.ts"),
    args: [options.session, ...(options.spawn === true ? ["spawn"] : [])],
    marker: REPORT_MARKER,
    what: `the session pod process for ${options.session}`,
    env:
      options.env === undefined
        ? undefined
        : { ...options.env, LEGION_PROOF_DEADLINE_MS: deadline },
    cwd: options.cwd,
  })) as Report;
}
