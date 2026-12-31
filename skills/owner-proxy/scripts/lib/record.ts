import { isDeepStrictEqual, parseArgs } from "node:util";
import { loadConfig } from "./config.ts";
import { newEntry, type ProxyEntry, parseEntry } from "./entry.ts";
import { UnrecognizedHold } from "./judge-verdict.ts";
import { type JudgeJob, judgeFields, matchesWork } from "./judge-work.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { sameRequestInstance } from "./request-binding.ts";

export function appendVerdict(ledger: Ledger, entry: ProxyEntry, records: ProxyEntry[]) {
  const matching = records.filter((record) => sameRequestInstance(record, entry));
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

export function appendJudgeRetry(
  ledger: Ledger,
  job: JudgeJob,
  latest: ProxyEntry,
  records: readonly ProxyEntry[],
  error: unknown,
  finished = new Date().toISOString()
) {
  return ledger.append(
    newEntry({
      ...judgeFields(job),
      type: "retry",
      state: "retry",
      reason: error instanceof Error ? error.message : String(error),
      standalone: job.standalone,
      rejected_hold_reason: error instanceof UnrecognizedHold ? error.proposedReason : undefined,
      finished,
      attempts:
        1 +
        records.filter((entry) => entry.type === "retry" && matchesWork(entry, job.work)).length,
      verdict_before: latest.verdict_before,
      verdict_before_at: latest.verdict_before_at,
      verdict_before_hash: latest.verdict_before_hash,
    }),
    // Release the claim even when a stop races this write.
    { ifLatest: latest.id }
  );
}

export async function recordCommand(
  args: string[],
  configPath?: string,
  stdin: Pick<Blob, "text"> = Bun.stdin
) {
  const { values } = parseArgs({
    args,
    options: {
      "entry-json": { type: "string" },
      ledger: { type: "string" },
    },
  });
  if (values["entry-json"] !== "-")
    throw new Error("Use --entry-json - to read the entry from stdin");
  const raw: unknown = JSON.parse(await stdin.text());
  const ref = values.ledger ?? loadConfig(configPath).ledger;
  const ledger = openLedger(ref);
  const entry = parseEntry(raw);
  return {
    entry:
      entry.type === "verdict"
        ? await appendVerdict(ledger, entry, await ledger.readDays())
        : await ledger.append(entry),
  };
}
