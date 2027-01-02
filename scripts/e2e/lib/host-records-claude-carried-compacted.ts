import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { COMPACTING } from "./host-records-model";
import { type Json, matching, Refusal, record } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { addSecondPlugin } from "./host-records-second-plugin";

const REACHED_MS = 60_000;
const TAKEN_MS = 1_500;
/** Long enough for a turn that a wake starts by itself. */
const IDLE_MS = 10_000;
const LOOKS = process.env.HOST_RECORDS_LOOKS_AT_TURN_ENDS === "1";
/** A compaction in a turn drops from the top what is over the limit, so one that drops the card is far over it and comes six calls later. */
const CALLS_AFTER = { "no-compaction": 1, "a-compaction": 1, "a-compaction-far-below": 7 } as const;
const PARTS = ["no-compaction", "a-compaction", "a-compaction-far-below"] as const;
const FAR_OVER_TOKENS = 2_000_000;
const ranAs = (mark: string): string => `HOST-RECORDS-SHELL-RAN ${mark}`;

async function orRefuse(what: string, read: () => boolean): Promise<void> {
  for (const end = Date.now() + REACHED_MS; Date.now() < end; await Bun.sleep(20)) if (read()) return;
  if (!read()) throw new Refusal(what);
}

/** A request carries a card, and the turn goes on. In a part with a compaction a later request is too long, so Claude Code compacts. */
async function carried(
  { model, relay }: Scenarios,
  host: Host,
  dir: string,
  part: (typeof PARTS)[number]
): Promise<Json> {
  const [typed, words] = [tag(`${part}-typed`), tag(`${part}-card`)];
  const first = randomUUID();
  const calls = Array.from({ length: CALLS_AFTER[part] }, () => randomUUID());
  const isCompacted = part !== "no-compaction";
  const since = model.toldByThePlugin.length;
  const from = model.requests.length;
  const told = (kind: string): Json[] =>
    model.toldByThePlugin.slice(since).filter((each) => each.kind === kind);
  const all = (): Json[] => model.requests.slice(from);
  const isSummary = ({ input }: Json): boolean => JSON.stringify(input.messages.at(-1)).includes(COMPACTING);
  const ofTheAgent = (): Json[] =>
    all().filter((each) => (each.input.tools ?? []).length > 0 && !isSummary(each));
  const names = ({ input }: Json): boolean => JSON.stringify(input.messages).includes(words);
  try {
    model.holdShell(first);
    await host.prompt(`${typed} HOST-RECORDS-SHELL:${first}`);
    await orRefuse("The first shell call did not run", () => model.ran(first) === 1);
    await relay.publish(host.id, words);
    await relay.delivery(host.id, words);
    await orRefuse("The message was not written as a card", () =>
      told("line").some(({ door, text }) => door === "note" && String(text).includes(words))
    );
    await Bun.sleep(TAKEN_MS);
    if (ofTheAgent().some(names)) throw new Refusal("The agent had the card before the shell call ended");
    calls.forEach((call, i) => model.callsAgain.set(i === 0 ? words : ranAs(calls[i - 1]!), call));
    if (part === "a-compaction-far-below") model.overflowTokens = FAR_OVER_TOKENS;
    if (isCompacted) model.overflowsAtResults.add(ranAs(calls.at(-1)!));
    model.release(first);
    await orRefuse("The turn did not make its calls after the card", () => model.ran(calls.at(-1)!) === 1);
    if (isCompacted)
      await orRefuse("Claude Code did not compact in the turn", () => all().some(isSummary));
    const ends = (): Json[] => told("turn-complete").filter(({ agentId }) => agentId === undefined);
    await orRefuse("The turn did not end", () => ends().length > 0);
    const endedAt = Number(ends()[0]!.when);
    await Bun.sleep(IDLE_MS);
    const later = ofTheAgent().filter(({ at }) => at > endedAt);
    const summedUpAt = Math.max(0, ...all().filter(isSummary).map(({ at }) => at));
    const next = ofTheAgent().find(({ at }) => at > summedUpAt && at <= endedAt);
    const isKept = isCompacted && next !== undefined && names(next);
    return {
      part,
      reason: ends()[0]!.reason,
      ends: ends().length,
      lines: told("line").filter(({ text }) => String(text).includes(words)).map(({ door }) => door),
      isCompacted: isCompacted && next !== undefined,
      requests: ofTheAgent().map((each) => ({ hasTheCard: names(each), sinceTheEndMs: each.at - endedAt })),
      summaries: all().filter(isSummary).length,
      turnsLater: later.length,
      isKept,
      rows: matching(await host.stored("transcript"), host.id, words).length,
      atTheEnds: told("turn-end-rows").map(({ reason, rows }) => ({
        reason,
        card: rows.filter((row: Json) => String(row.text).includes(words)),
        others: rows.filter((row: Json) => !String(row.text).includes(words)).map(({ door, isList, below, raw, error }: Json) => ({ door, isList, below, raw, error })),
      })),
    };
  } finally {
    model.callsAgain.clear();
    model.overflowsAtResults.clear();
    model.overflowTokens = 210_000;
    model.release(first);
    record(join(dir, "carried.jsonl"), { at: Date.now(), part, told: model.toldByThePlugin.slice(since) });
  }
}

export async function claudeCarriedThenCompacted(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(isTerminal, "This row drives a terminal");
  const { model } = scenarios;
  const host = scenarios.host(dir, true);
  addSecondPlugin(host, model.url);
  const parts: Json[] = [];
  const refused: string[] = [];
  try {
    model.looksAtTurnEnds = LOOKS;
    await host.start();
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    await Bun.sleep(TAKEN_MS);
    for (const part of PARTS)
      try {
        parts.push(await carried(scenarios, host, dir, part));
      } catch (error) {
        refused.push(`${part}: ${error instanceof Error ? error.message : error}`);
      }
  } finally {
    model.looksAtTurnEnds = false;
    record(join(dir, "end.json"), { parts, refused });
    await host.kill();
  }
  assert(
    parts.every(({ turnsLater }) => turnsLater === 0),
    `A card that a request had carried started a turn after the turn's end: ${JSON.stringify(parts)}`
  );
  assert(
    parts.every(({ lines }) => lines.length === 1),
    `A card that a request had carried was written again: ${JSON.stringify(parts)}`
  );
  for (const { part, reason, ends, isCompacted, isKept } of parts) {
    if (ends !== 1 || reason !== "answer") refused.push(`${part}: ${ends} turns ended, the first by ${reason}`);
    if (part !== "no-compaction" && !isCompacted) refused.push(`${part}: no request followed the summary in the turn`);
    if (part === "a-compaction-far-below" && isKept) refused.push(`${part}: the compaction kept the card`);
  }
  if (LOOKS) refused.push("The look delays the turn's end, so this run gives no verdict");
  if (refused.length > 0) throw new Refusal(refused.join("; "));
}
