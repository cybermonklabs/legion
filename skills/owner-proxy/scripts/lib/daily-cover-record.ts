import { parseArgs } from "node:util";
import { KINDS, loadConfig } from "./config.ts";
import { newEntry, type ProxyEntry, utcTime } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { openLedger } from "./ledger.ts";
import { sameItemRevision } from "./ledger-order.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";

class CoverActAlreadyRecorded extends Error {
  constructor(readonly entry: ProxyEntry) {
    super("The manual-cover receipt is already recorded");
  }
}

export async function recordCoverActCommand(args: string[], configPath?: string) {
  const { values } = parseArgs({
    args,
    options: { "entry-json": { type: "string" }, ledger: { type: "string" } },
  });
  if (values["entry-json"] !== "-")
    throw new Error("Use --entry-json - to read the manual-cover act from stdin");

  const value = asObject(JSON.parse(await Bun.stdin.text()));
  if (!value || !KINDS.some((kind) => kind === value.kind))
    throw new Error("A manual-cover act requires an owner-proxy act kind");
  const { kind, item, project, revision, answer, link } = value;
  if (typeof answer !== "string" || !answer.trim())
    throw new Error("A manual-cover act requires its answer or decision");
  if (typeof link !== "string" || !/^(dispatch:\/\/|https:\/\/)\S+$/.test(link))
    throw new Error("A manual-cover act requires its Dispatch or HTTPS receipt link");
  const entry = newEntry({
    type: "cover_act",
    kind,
    item,
    project,
    revision: revision ?? null,
    mode: "shadow",
    actor: "manual_cover",
    session: proxySession(),
    acted_at: utcTime(value.acted_at, "acted_at"),
    answer: answer.trim(),
    link,
  });
  const ledger = openLedger(values.ledger ?? requireCurrentLedger(loadConfig(configPath)));
  try {
    return {
      entry: await ledger.append(entry, {
        validateSnapshot(records) {
          const previous = records.find(
            (row) =>
              row.type === "cover_act" &&
              row.kind === entry.kind &&
              sameItemRevision(row, entry) &&
              row.acted_at === entry.acted_at &&
              row.link === link
          );
          if (!previous) return;
          if (previous.answer !== entry.answer || previous.project !== entry.project)
            throw new Error("The manual-cover receipt already has a different recorded decision");
          throw new CoverActAlreadyRecorded(previous);
        },
      }),
    };
  } catch (error) {
    if (error instanceof CoverActAlreadyRecorded) return { entry: error.entry };
    throw error;
  }
}
