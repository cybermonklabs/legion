import { existsSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";
import type { ReportConfig } from "./failure-report.ts";
import { reportDeliveryScope } from "./failure-report-journal.ts";
import { readCauseHistory } from "./report-cause-history.ts";
import {
  readReportRows,
  readRunReportRows,
  runReportPath,
  withRunReport,
} from "./run-report-file.ts";

const causeSuffix = ".failure-causes.jsonl";

export async function openCausesForSwitch(config: ReportConfig, ledger: string) {
  const path = `${runReportPath()}${causeSuffix}`;
  if (!existsSync(path)) return [];
  const { open } = await readCauseHistory(path, reportDeliveryScope({ ...config, ledger }, ""));
  return [...open.values()];
}

function reportScopeDestination(scope: unknown): string | undefined {
  if (typeof scope !== "string") return;
  try {
    const parts: unknown = JSON.parse(scope);
    if (Array.isArray(parts) && typeof parts[4] === "string") return parts[4];
  } catch {
    return;
  }
}

export async function transferSwitchReportJournals(config: ReportConfig, from: string, to: string) {
  const reportPath = runReportPath();
  const source = { ...config, ledger: from };
  const target = { ...config, ledger: to };
  const journals = [
    { path: `${reportPath}${causeSuffix}`, scopeField: "scope", read: readReportRows },
    { path: reportPath, scopeField: "delivery_scope", read: readRunReportRows },
    { path: `${reportPath}.unknown-creates.jsonl`, scopeField: "scope", read: readReportRows },
  ];
  for (const { path, scopeField, read } of journals) {
    if (!existsSync(path)) continue;
    await withRunReport(
      true,
      async (file) => {
        const expected: Record<string, unknown>[] = [];
        const existing: Record<string, unknown>[] = [];
        for (const row of await read(file)) {
          const scope = row[scopeField];
          const destination = reportScopeDestination(scope);
          if (destination === undefined) continue;
          const targetScope = reportDeliveryScope(target, destination);
          if (scope === reportDeliveryScope(source, destination)) {
            expected.push({ ...row, [scopeField]: targetScope });
          } else if (scope === targetScope) {
            existing.push(row);
          }
        }
        if (
          existing.length > expected.length ||
          !existing.every((row, index) => isDeepStrictEqual(row, expected[index]))
        ) {
          throw new Error(`The target has different owner proxy report history in ${path}`);
        }
        const pending = expected.slice(existing.length);
        if (!pending.length) return;
        const { size } = await file.stat();
        try {
          await file.writeFile(pending.map((row) => `${JSON.stringify(row)}\n`).join(""));
          await file.sync();
        } catch (error) {
          await file.truncate(size);
          await file.sync();
          throw error;
        }
      },
      path
    );
  }
}
