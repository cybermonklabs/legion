import assert from "node:assert/strict";
import { join } from "node:path";
import { restart, tag } from "./host-records-claude-handled";
import { storesNotesLate } from "./host-records-claude-version";
import type { Host } from "./host-records-host";
import {
  eligible,
  type Json,
  jsonl,
  matching,
  record,
  rowText,
  sideBySide,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const MOST_ROWS = 2;
const FIRST_PROMPT = "HOST-RECORDS-START-1";
const WITHDRAWAL_NOTE = "The person withdrew ";
const GIVEN_MS = 5_000;

type End = "stop" | "escape" | "close" | "close-in-the-first-turn";

/** The rows that hold `words` in the conversation that the session goes on with: its newest row, and each row before that. */
export function inConversation(raw: string, session: string, words: string): Json[] {
  const rows = jsonl(raw).filter(({ uuid }) => typeof uuid === "string");
  const byId = new Map(rows.map((row) => [row.uuid as string, row]));
  const chain: Json[] = [];
  let row = rows.findLast(({ type }) => type === "user" || type === "assistant");
  while (row !== undefined && !chain.includes(row)) {
    chain.unshift(row);
    row = byId.get(row.parentUuid);
  }
  return chain.filter(
    (each) =>
      eligible(each, session) &&
      rowText(each).includes(words) &&
      !rowText(each).startsWith(WITHDRAWAL_NOTE)
  );
}

const unspaced = (value: string): string => value.replaceAll(/\s/g, "");

/** A turn whose request the model has, and has not answered with anything. */
async function unansweredTurn({ model }: Scenarios, host: Host): Promise<string> {
  const words = tag("no-answer-yet");
  model.holdSilently(words);
  await host.prompt(words);
  await until("the model request of the turn without an answer", () =>
    model.requests.some(({ input }) => JSON.stringify(input.messages).includes(words))
      ? true
      : undefined
  );
  return words;
}

async function endTurn({ relay }: Scenarios, host: Host, end: End): Promise<Json | undefined> {
  if (end === "stop") {
    const { frame } = await relay.heldTurn(host);
    return relay.interrupt(host.id, frame.turnId);
  }
  if (end === "escape") await host.escapeTurn();
  else {
    await host.closeTerminal();
    await host.kill();
  }
  return undefined;
}

async function cutOff(scenarios: Scenarios, dir: string, end: End): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, end), true);
  const isFirstTurn = end === "close-in-the-first-turn";
  if (isFirstTurn) model.holdSilently(FIRST_PROMPT);
  await host.start();
  const unwatch = relay.watchTurns(host.id);
  try {
    const busy = isFirstTurn ? FIRST_PROMPT : await unansweredTurn(scenarios, host);
    const own = tag(`of-a-person-${end}`);
    const other = tag(`of-another-agent-${end}`);
    const { id } = await relay.person(host.id, own, "steer");
    await relay.publish(host.id, other);
    const deliveries = [await relay.delivery(host.id, own), await relay.delivery(host.id, other)];
    const visible = async (): Promise<string[]> => {
      const seen = unspaced(`${await host.file("output")}${await host.file("transcript")}`);
      return [own, other].filter((words) => seen.includes(unspaced(words)));
    };
    if (storesNotesLate(scenarios.rig.claudeVersion)) {
      await Bun.sleep(GIVEN_MS);
      for (const delivery of deliveries) relay.assertHeld(delivery);
      record(join(host.dir, "cut-off.jsonl"), { at: Date.now(), end, visible: await visible() });
    } else
      await until("Claude Code to hold both messages for its running turn", async () =>
        (await visible()).length === 2 ? true : undefined
      );
    await host.capture("both-wait");
    const asked = model.requests.length;
    const stopped = await endTurn(scenarios, host, end);
    model.release(busy);

    if (host.active) await host.prompt(tag("the-session-goes-on"));
    else await host.start(true);
    const saysNotKnown = /not known/i.test(JSON.stringify(await relay.messageThread(id)));
    const staysAway =
      stopped !== undefined && (stopped.withdrawn?.includes(id) === true || saysNotKnown);
    const due = staysAway ? [other] : [own, other];
    const hasRead = (words: string): boolean =>
      model.requests
        .slice(asked)
        .some(({ input }) => JSON.stringify(input.messages).includes(words));
    const rowsOf = async (words: string): Promise<number> =>
      inConversation(await host.stored("transcript"), host.id, words).length;
    for (const words of due)
      await until(
        `the agent to read ${words}, whose turn was cut off early`,
        async () => (hasRead(words) && (await rowsOf(words)) > 0 ? true : undefined),
        120_000
      );
    for (const words of [own, other]) await relay.settled(host.id, words);
    await host.capture("went-on");

    await restart(host);
    for (const delivery of deliveries) await relay.done(await relay.redeliver(delivery));
    const last = tag("after-the-restart");
    await host.prompt(last);
    await until("the agent's turn after the restart", () => (hasRead(last) ? true : undefined));
    const shown = { own: await rowsOf(own), other: await rowsOf(other) };
    record(join(host.dir, "cut-off.jsonl"), {
      at: Date.now(),
      end,
      stopped,
      staysAway,
      shown,
      rowsInTheFile: {
        own: matching(await host.stored("transcript"), host.id, own).length,
        other: matching(await host.stored("transcript"), host.id, other).length,
      },
    });
    assert(
      staysAway ? shown.own === 0 : shown.own <= MOST_ROWS,
      `The person's message shows ${shown.own} times (${end})`
    );
    assert(shown.other <= MOST_ROWS, `The agent's message shows ${shown.other} times (${end})`);
    await host.capture("restarted");
  } finally {
    unwatch();
    model.release(FIRST_PROMPT);
  }
}

/** A turn ends before the agent has answered anything, while a person's message and another agent's wait in it. */
export async function cutOffTurns(scenarios: Scenarios, dir: string): Promise<void> {
  const inALaterTurn = (["stop", "escape", "close"] as const).map(
    (end) => () => cutOff(scenarios, dir, end)
  );
  await sideBySide(
    [() => sideBySide(inALaterTurn), () => cutOff(scenarios, dir, "close-in-the-first-turn")],
    1
  );
}
