import { isDeepStrictEqual, parseArgs } from "node:util";
import { loadConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { openLedger } from "./ledger.ts";
import { openCausesForSwitch, transferSwitchReportJournals } from "./ledger-switch-reports.ts";
import { ledgerSwitchSnapshot } from "./ledger-switch-snapshot.ts";
import {
  ledgerRef,
  readLedgerLocation,
  requireReportDestination,
  writeLedgerLocation,
} from "./lifecycle-location.ts";

function byID(records: readonly ProxyEntry[]) {
  const rows = new Map<string, ProxyEntry>();
  for (const entry of records) {
    if (rows.has(entry.id)) throw new Error(`Duplicate ledger entry ${entry.id}`);
    rows.set(entry.id, entry);
  }
  return rows;
}

function comparableReportRoute(value: unknown) {
  const route = asObject(value);
  if (!route) return route;
  const { report_project, ...current } = route;
  return typeof report_project === "string" ? current : route;
}

export async function switchLedgerCommand(args: string[], configPath?: string) {
  parseArgs({ args });
  const config = loadConfig(configPath);
  await requireReportDestination(config);
  const from = readLedgerLocation(config.path);
  const to = ledgerRef(config.ledger);
  if (!from) throw new Error("Start the owner proxy before switching its ledger");
  if (from === to) return { ledger: to };

  const source = openLedger(from);
  const target = openLedger(to);
  const entries = await source.readDays();
  const start = entries.findLast(({ kind, type }) => kind === "proxy" && type === "start");
  if (!start) throw new Error("The source ledger has no start record to transfer");
  const expected = byID(entries);
  const existing = byID(await target.readDays());
  const priorGraph = entries.findLast(
    (entry) => typeof entry.graph_records === "string"
  )?.graph_records;
  const graph = config.graph.recordsProject
    ? `dispatch://${config.graph.recordsProject}`
    : undefined;
  const graphRecords =
    priorGraph ?? (/^dispatch:\/\/[A-Z][A-Z0-9]*$/.test(from) ? from : undefined);
  if (config.graph.mode !== "off" && graphRecords !== graph)
    throw new Error("Keep the previous Dispatch graph records project while switching the ledger");
  const report_route = { owner: config.owner, report_to: config.report_to };
  const transfer = {
    from,
    to,
    start_id: start.id,
    graph_records: graphRecords ?? graph,
  };
  const snapshot = ledgerSwitchSnapshot(
    entries,
    config.owner.email.toLowerCase(),
    await openCausesForSwitch(config, from)
  );
  const emptySnapshot =
    snapshot.learning_cursor === null &&
    snapshot.spec_proposals.length === 0 &&
    snapshot.spec_edits.length === 0 &&
    snapshot.open_causes.length === 0;
  let staged: ProxyEntry | undefined;
  for (const [id, record] of existing) {
    if (isDeepStrictEqual(expected.get(id), record)) continue;
    if (
      !expected.has(id) &&
      !staged &&
      record.kind === "proxy" &&
      record.type === "ledger_switch" &&
      Object.entries(transfer).every(([key, value]) => isDeepStrictEqual(record[key], value)) &&
      (isDeepStrictEqual(record.snapshot, snapshot) ||
        (emptySnapshot && record.snapshot === undefined)) &&
      isDeepStrictEqual(comparableReportRoute(record.report_route), report_route)
    ) {
      staged = record;
      continue;
    }
    throw new Error(`The target has a different record at ${id}`);
  }
  for (const entry of entries) {
    if (!existing.has(entry.id)) await target.append(entry, { preserveAppendOrder: true });
  }
  if (!isDeepStrictEqual(expected, byID(await source.readDays())))
    throw new Error("The source ledger changed during the switch. Quiesce its writers and retry");

  const session = proxySession();
  const receipt =
    staged ??
    (await target.append(
      newEntry({
        ...transfer,
        snapshot,
        report_route,
        session,
        actor: session,
        kind: "proxy",
        type: "ledger_switch",
      })
    ));
  expected.set(receipt.id, receipt);
  if (!isDeepStrictEqual(expected, byID(await target.readDays())))
    throw new Error(
      "The target ledger does not match the complete source ledger and cutover receipt"
    );
  expected.delete(receipt.id);
  if (!isDeepStrictEqual(expected, byID(await source.readDays())))
    throw new Error("The source ledger changed during the switch. Quiesce its writers and retry");
  await transferSwitchReportJournals(config, from, to);
  if (!isDeepStrictEqual(snapshot.open_causes, await openCausesForSwitch(config, to)))
    throw new Error("The target report history does not match the open causes at cutover");
  if (
    readLedgerLocation(config.path) !== from ||
    loadConfig(config.path).changed_at !== config.changed_at
  )
    throw new Error("The ledger selection changed during the switch. Inspect it and retry");
  writeLedgerLocation(config.path, to);
  return { ledger: to, copied: entries.length, cutover: receipt.id };
}
