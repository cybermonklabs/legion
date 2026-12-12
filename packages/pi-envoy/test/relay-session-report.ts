// The report one Oh My Pi session whose inbound is the listener's relay socket gives from an OS
// process of its own (`test/relay-session-process.ts`), and the one way to start that process and
// read the report. That script and the rows of `extensions/envoy-relay-socket.test.ts` both read it
// here: the script runs as it loads, so the rows cannot import it (as `test/session-pod-report.ts`
// is to `test/session-pod-process.ts`).
import { join } from "node:path";
import { runReportingProcess } from "@legion/pi-shared/test/report-process";
import { timeLeft } from "@legion/test-fixtures/wait";

/** What the process prints before its report, which is one JSON line. */
export const RELAY_SESSION_REPORT = "relay-session-report ";

/** The notices the session was shown, the `envoy:` lines it logged, and the delivery epochs its
 *  registrations carried, each once, in order. */
export interface RelaySessionReport {
  readonly notices: readonly string[];
  readonly lines: readonly string[];
  readonly epochs: readonly string[];
}

/**
 * Starts `relay-session-process.ts` for `session` in `env`, and answers its report
 * (`runReportingProcess`, whose shared wait kills a hung run at the caller's deadline). With
 * `waitFor`, the process reports once a notice or a line holds that text, and with `epochs`, once
 * its registrations have carried `count` delivery epochs, each appended to `file` as its first
 * registration is sent; with both, once both hold, and with neither, once its start settled. The
 * process is handed half of what is left of the caller's deadline (`LEGION_PROOF_DEADLINE_MS`), so
 * a text or an epoch that never comes ends its own wait, which names it, before the caller's wait
 * for the process gives up.
 */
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
