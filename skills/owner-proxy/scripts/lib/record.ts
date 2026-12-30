import { isDeepStrictEqual, parseArgs } from "node:util";
import { KINDS, loadConfig } from "./config.ts";
import { newEntry, type ProxyEntry, parseEntry, utcTime } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { type Ledger, openLedger, sameItem } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";

export function appendVerdict(ledger: Ledger, entry: ProxyEntry, records: ProxyEntry[]) {
  if (entry.mode === "decide" && !entry.instructions_revision) {
    throw new Error("A deciding verdict requires its instruction revision");
  }
  const matching = records.filter(
    (record) => record.type !== "cover_act" && sameItem(record, entry)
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
      (latest.judge_session ?? latest.session) !== session)
  ) {
    throw new Error("The item has no current judgement claim for this verdict");
  }
  return ledger.append(entry, { ifLatest: latest?.id ?? null, ifRunning: true });
}

async function appendManualCoverAct(ledger: Ledger, raw: unknown) {
  const value = asObject(raw);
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
  const matching = (await ledger.readDays()).filter(
    (row) => row.type === "cover_act" && sameItem(row, entry)
  );
  const previous = matching.find((row) => row.acted_at === entry.acted_at && row.link === link);
  if (previous) {
    if (previous.answer !== entry.answer || previous.project !== entry.project)
      throw new Error("The manual-cover receipt already has a different recorded decision");
    return previous;
  }
  return ledger.append(entry, { ifLatest: matching.at(-1)?.id ?? null });
}

export async function recordCommand(args: string[], configPath?: string) {
  const { values } = parseArgs({
    args,
    options: {
      "cover-act-json": { type: "string" },
      "entry-json": { type: "string" },
      ledger: { type: "string" },
    },
  });
  const manualCover = values["cover-act-json"] !== undefined;
  if (manualCover && (values["cover-act-json"] !== "-" || values["entry-json"] !== undefined))
    throw new Error(
      "Use --cover-act-json - without --entry-json to read the manual-cover act from stdin"
    );
  if (!manualCover && values["entry-json"] !== "-")
    throw new Error("Use --entry-json - to read the entry from stdin");
  const raw: unknown = JSON.parse(await Bun.stdin.text());
  const ref = values.ledger ?? requireCurrentLedger(loadConfig(configPath));
  const ledger = openLedger(ref);
  if (manualCover) return { entry: await appendManualCoverAct(ledger, raw) };
  const entry = parseEntry(raw);
  return {
    entry:
      entry.type === "verdict"
        ? await appendVerdict(ledger, entry, await ledger.readDays())
        : await ledger.append(entry),
  };
}
