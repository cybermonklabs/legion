import { join } from "node:path";
import { runReportingProcess } from "@legion/pi-shared/test/report-process";
import { timeLeft } from "@legion/test-fixtures/wait";

export const RELAY_SESSION_REPORT = "relay-session-report ";

export interface RelaySessionReport {
  readonly notices: readonly string[];
  readonly lines: readonly string[];
  readonly epochs: readonly string[];
}

export async function runRelaySession(options: {
  readonly session: string;
  readonly env: Record<string, string | undefined>;
  readonly cwd: string;
  readonly waitFor?: string;
  readonly epochs?: { readonly file: string; readonly count: number };
}): Promise<RelaySessionReport> {
  const deadline = String(Date.now() + Math.floor(timeLeft() / 2));
  return (await runReportingProcess({
    script: join(import.meta.dir, "relay-session-process.ts"),
    args: [
      options.session,
      options.waitFor ?? "",
      options.epochs?.file ?? "",
      String(options.epochs?.count ?? 0),
    ],
    marker: RELAY_SESSION_REPORT,
    what: `the relay session process for ${options.session}`,
    env: { ...options.env, LEGION_PROOF_DEADLINE_MS: deadline },
    cwd: options.cwd,
  })) as RelaySessionReport;
}
