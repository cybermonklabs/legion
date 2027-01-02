import { isolatedReportOrigin } from "./dispatch-key-credential.ts";
import { isAbsolute } from "node:path";

export {
  isolatedReportOrigin,
  loopbackOrigin,
  readPrivateAttestation,
} from "./dispatch-key-credential.ts";

export const REPORT_ISSUE = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/;

export function assertReportDestination(
  { report_to: destination }: { report_to?: string },
  env: Readonly<Record<string, string | undefined>> = process.env
): void {
  if (!destination) return;
  if (isolatedReportOrigin(env)) return;
  throw new Error(
    `Report destination ${destination} requires the attested isolated Dispatch origin. Reports remain in the local file.`
  );
}

export function assertFailureReportDestination(destination: string): void {
  if (reportFilePath(destination)) return;
  if (!REPORT_ISSUE.test(destination)) {
    throw new Error("report_to must name a Dispatch issue or use file:<path>");
  }
  assertReportDestination({ report_to: destination });
}

export function reportFilePath(destination: string | undefined): string | undefined {
  if (destination?.startsWith("file:") && isAbsolute(destination.slice(5))) {
    return destination.slice(5);
  }
}
