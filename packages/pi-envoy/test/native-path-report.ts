import { join } from "node:path";
import { runReportingProcess } from "@legion/pi-shared/test/report-process";

export const NATIVE_PATH_MARKER = "native-path-report ";

export interface NativePathReport {
  readonly dialled: "native" | "relay";
  readonly modules: readonly string[];
}

export async function reportOfPath(entry: string, directory: string): Promise<NativePathReport> {
  return (await runReportingProcess({
    script: join(import.meta.dir, "native-path-process.ts"),
    args: [entry, directory],
    marker: NATIVE_PATH_MARKER,
    what: "a session's own dial",
    env: { PATH: process.env.PATH, HOME: directory, TMPDIR: directory },
  })) as NativePathReport;
}
