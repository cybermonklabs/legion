import { loadConfig } from "./config.ts";
import { utcTime } from "./entry.ts";
import { openLedger } from "./ledger.ts";

export async function learningEvidence(args: string[], configPath?: string) {
  const [fromFlag, rawFrom, toFlag, rawTo] = args;
  if (fromFlag !== "--from" || (args.length !== 2 && !(args.length === 4 && toFlag === "--to"))) {
    throw new Error(
      "Usage: owner-proxy learning-evidence --from <readiness timestamp> [--to <timestamp>]"
    );
  }
  const from = utcTime(rawFrom, "evidence.from");
  const to = toFlag ? utcTime(rawTo, "evidence.to") : null;
  const first = Date.parse(from);
  const last = to === null ? Infinity : Date.parse(to);
  if (last < first) throw new Error("Learning evidence ends before its readiness timestamp");
  const config = loadConfig(configPath);
  const records = await openLedger(config.ledger).readDays();
  const entries = records.filter((entry) => {
    const at = Date.parse(entry.at);
    return first <= at && at <= last;
  });
  return {
    from,
    to,
    first_recorded_at: entries.at(0)?.at ?? null,
    last_recorded_at: entries.at(-1)?.at ?? null,
    status: entries.length > 0 ? "observed" : "unknown",
    entries,
  };
}
