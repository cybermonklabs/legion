import { isDeepStrictEqual, parseArgs } from "node:util";
import { githubVerdictValidator } from "../kinds/github/register.ts";
import { loadConfig } from "./config.ts";
import { type ProxyEntry, parseEntry } from "./entry.ts";
import { type Ledger, type LedgerAppendOptions, openLedger } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";

function firstVerdict(records: ProxyEntry[], project: ProxyEntry["project"], session: unknown) {
  const boundary = records.findLastIndex(
    (record) =>
      (typeof record.project === "string" && record.project !== project) ||
      (record.project === project && record.type === "cancelled")
  );
  return records
    .slice(boundary + 1)
    .findLast(
      (record) =>
        record.project === project &&
        record.type === "verdict_before" &&
        (record.judge_session ?? record.session) === session
    );
}

export function appendVerdict(
  ledger: Ledger,
  entry: ProxyEntry,
  records: ProxyEntry[],
  validateSnapshot?: LedgerAppendOptions["validateSnapshot"]
) {
  if (entry.mode === "decide" && !entry.instructions_revision) {
    throw new Error("A deciding verdict requires its instruction revision");
  }
  const matching = records.filter(
    (record) =>
      record.item === entry.item &&
      record.kind === entry.kind &&
      isDeepStrictEqual(record.revision, entry.revision)
  );
  const session = entry.judge_session ?? entry.session;
  const first = firstVerdict(matching, entry.project, session);
  if (
    !first ||
    !entry.verdict_before ||
    entry.verdict_before_hash !== first.verdict_before_hash ||
    entry.verdict_before_at !== first.verdict_before_at ||
    entry.instructions_revision !== first.instructions_revision ||
    !isDeepStrictEqual(entry.verdict_before, first.verdict_before)
  ) {
    throw new Error("The final verdict needs its persisted first verdict and hash");
  }
  const latest = matching.at(-1);
  if (
    latest?.id !== entry.id &&
    (!latest ||
      !["judging", "verdict_before"].includes(latest.type) ||
      latest.project !== entry.project ||
      (latest.judge_session ?? latest.session) !== session)
  ) {
    throw new Error("The item has no current judgement claim for this verdict");
  }
  return ledger.append(entry, { ifLatest: latest?.id ?? null, ifRunning: true, validateSnapshot });
}

export async function recordCommand(args: string[], configPath?: string) {
  const { values } = parseArgs({
    args,
    options: {
      "entry-json": { type: "string" },
      ledger: { type: "string" },
    },
  });
  if (values["entry-json"] !== "-")
    throw new Error("Use --entry-json - to read the entry from stdin");
  const raw: unknown = JSON.parse(await Bun.stdin.text());
  const ref = values.ledger ?? requireCurrentLedger(loadConfig(configPath));
  const ledger = openLedger(ref);
  const entry = parseEntry(raw);
  return {
    entry:
      entry.type === "verdict"
        ? await appendVerdict(
            ledger,
            entry,
            await ledger.readDays(),
            githubVerdictValidator(entry, configPath)
          )
        : await ledger.append(entry),
  };
}
