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
const PARTS = ["no-compaction", "a-compaction"] as const;

async function orRefuse(what: string, read: () => boolean): Promise<void> {
  for (const end = Date.now() + REACHED_MS; Date.now() < end; await Bun.sleep(20)) if (read()) return;
  if (!read()) throw new Refusal(what);
}

/** A request carries a card, and the turn goes on. With `a-compaction` its next request is too long, so Claude Code compacts. */
async function carried(
  { model, relay }: Scenarios,
  host: Host,
  dir: string,
  part: (typeof PARTS)[number]
): Promise<Json> {
  const [typed, words] = [tag(`${part}-typed`), tag(`${part}-card`)];
  const [first, second] = [randomUUID(), randomUUID()];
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
    model.callsAgain.set(words, second);
    if (part === "a-compaction") model.overflowsAtResults.add(`HOST-RECORDS-SHELL-RAN ${second}`);
    model.release(first);
    await orRefuse("The request with the card called no second tool", () => model.ran(second) === 1);
    if (part === "a-compaction")
      await orRefuse("Claude Code did not compact in the turn", () => all().some(isSummary));
    await orRefuse("The turn did not end", () => told("turn-complete").length > 0);
    const endedAt = Number(told("turn-complete")[0]!.when);
    await Bun.sleep(IDLE_MS);
    const later = ofTheAgent().filter(({ at }) => at > endedAt);
    return {
      part,
      reason: told("turn-complete")[0]!.reason,
      requests: ofTheAgent().map((each) => ({ hasTheCard: names(each), sinceTheEndMs: each.at - endedAt })),
      summaries: all().filter(isSummary).length,
      turnsLater: later.length,
      rows: matching(await host.stored("transcript"), host.id, words).length,
      atTheEnds: told("turn-end-rows").map(({ reason, rows }) => ({
        reason,
        card: rows.filter((row: Json) => String(row.text).includes(words)),
        others: rows.filter((row: Json) => !String(row.text).includes(words)).map(({ door, isList, below, raw, error }: Json) => ({ door, isList, below, raw, error })),
      })),
    };
  } finally {
    model.callsAgain.delete(words);
    model.overflowsAtResults.clear();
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
  if (refused.length > 0) throw new Refusal(refused.join("; "));
}
