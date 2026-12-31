import { isDeepStrictEqual, parseArgs } from "node:util";
import { loadConfig } from "./config.ts";
import { type ProxyEntry, parseEntry } from "./entry.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";

export function appendVerdict(ledger: Ledger, entry: ProxyEntry, records: ProxyEntry[]) {
  if (entry.mode === "decide" && !entry.instructions_revision) {
    throw new Error("A deciding verdict requires its instruction revision");
  }
  const matching = records.filter(
    (record) =>
      record.type !== "sample_draw" &&
      record.item === entry.item &&
      record.kind === entry.kind &&
      isDeepStrictEqual(record.revision, entry.revision)
  );
  const session = entry.judge_session ?? entry.session;
  const first = matching.findLast(
    (record) =>
      record.type === "verdict_before" && (record.judge_session ?? record.session) === session
  );
  if (
    !first ||
    !entry.verdict_before ||
    entry.verdict_before_hash !== first.verdict_before_hash ||
    entry.verdict_before_at !== first.verdict_before_at ||
    (entry.guidance_revision ?? entry.instructions_revision) !==
      (first.guidance_revision ?? first.instructions_revision) ||
    first.cited_decisions?.some(
      (before) =>
        !entry.cited_decisions?.some(
          (decision) => before.source === decision.source && before.revision === decision.revision
        )
    ) ||
    !isDeepStrictEqual(entry.verdict_before, first.verdict_before)
  ) {
    throw new Error("The final verdict needs its persisted first verdict and hash");
  }
  const latest = matching.at(-1);
  if (
    latest?.id !== entry.id &&
    (!latest ||
      !["judging", "verdict_before"].includes(latest.type) ||
      (latest.judge_session ?? latest.session) !== session)
  ) {
    throw new Error("The item has no current judgement claim for this verdict");
  }
  return ledger.append(entry, { ifLatest: latest?.id ?? null, ifRunning: true });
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
        ? await appendVerdict(ledger, entry, await ledger.readDays())
        : await ledger.append(entry),
  };
}
