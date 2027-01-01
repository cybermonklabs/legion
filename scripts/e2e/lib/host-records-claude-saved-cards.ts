import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { handled, restart, tag } from "./host-records-claude-handled";
import { timesRead } from "./host-records-claude-held-card";
import { PLUGIN_DIR_DATA, sessionAfterClear } from "./host-records-claude-sessions";
import type { Host } from "./host-records-host";
import { claimedRole } from "./host-records-role";
import {
  eligible,
  hostRecords,
  type Json,
  jsonl,
  matching,
  Refusal,
  rowText,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const CARDS = 10;
const OPEN_MAX = 8;
const QUIET_MS = 8_000;

interface Card {
  readonly words: string;
  readonly delivery: Json;
}

/** `by` is the process that a person types into, and `at` the session that it shows now. */
interface Terminal {
  readonly by: Host;
  readonly at: Host;
}

interface InACall {
  readonly saved: readonly Card[];
  readonly open: readonly Card[];
  readonly all: readonly Card[];
  /** Ends the call by Esc, before the agent has read a card. */
  readonly escape: () => Promise<void>;
  readonly release: () => void;
}

async function rows({ at }: Terminal, words: string): Promise<number> {
  return matching(await at.stored("transcript"), at.id, words).length;
}

/** How many cards with the words Claude Code itself kept at an Esc, for the next turn of that conversation. */
async function keptAtEsc(at: Host, words: string): Promise<number> {
  return jsonl(await at.stored("transcript")).filter(
    ({ attachment }) =>
      attachment?.type === "plugin_note" &&
      JSON.stringify(attachment.heldContent ?? []).includes(words)
  ).length;
}

function openTerminal(scenarios: Scenarios, dir: string): Host {
  const host = scenarios.host(dir, true);
  host.pluginData = PLUGIN_DIR_DATA;
  return host;
}

/** Ten messages of other sessions come during one tool call. The newest eight stay open, and the text of the two before them is saved. */
export async function tenInACall(
  scenarios: Scenarios,
  { by, at }: Terminal,
  suffix = ""
): Promise<InACall> {
  const { model, relay } = scenarios;
  const call = randomUUID();
  const from = model.requests.length;
  model.holdShell(call);
  await by.prompt(`HOST-RECORDS-SHELL:${call}`);
  await until("the agent's tool call to run", () => (model.ran(call) > 0 ? true : undefined));
  const all: Card[] = [];
  for (let n = 1; n <= CARDS; n += 1) {
    const words = `${tag(`in-one-call-${n}`)}${suffix}`;
    await relay.publish(at.id, words);
    all.push({ words, delivery: await relay.delivery(at.id, words) });
  }
  const saved = all.slice(0, CARDS - OPEN_MAX);
  const open = all.slice(-OPEN_MAX);
  for (const { words, delivery } of saved) {
    await relay.done(delivery);
    const { event_id: eventId } = JSON.parse(delivery.data) as Json;
    const owed = hostRecords(await at.stored("records")).find(
      ({ kind, payload }) => kind === "owed" && payload.identity.eventId === eventId
    );
    assert(owed, `A card was answered, and its text is not in the records: ${words}`);
    relay.assertRecordedFirst(delivery, owed.id);
  }
  await Bun.sleep(QUIET_MS);
  for (const { delivery } of open) relay.assertHeld(delivery);
  const release = (): void => model.release(call);
  return {
    saved,
    open,
    all,
    release,
    async escape() {
      await by.escapeTurn();
      release();
      const read = model.requests
        .slice(from)
        .some(({ input }) => all.some(({ words }) => JSON.stringify(input).includes(words)));
      if (read)
        throw new Refusal(
          "The agent read a card before the person left the conversation, so this run proves nothing of a card that waits"
        );
    },
  };
}

/**
 * Each message has one row and one record, and the request of the person's next prompt holds it once.
 * A request without tools only asks for the conversation's title.
 */
async function eachReadOnce(
  scenarios: Scenarios,
  terminal: Terminal,
  cards: readonly Card[]
): Promise<void> {
  const { model } = scenarios;
  const { by, at } = terminal;
  for (const { words, delivery } of cards) {
    await scenarios.shown(at, words);
    await scenarios.committed(at, delivery);
  }
  const from = model.requests.length;
  const prompt = tag("the-person-goes-on");
  await by.prompt(prompt);
  const { input } = await until("the model request with the person's prompt", () =>
    model.requests
      .slice(from)
      .find(
        ({ input }) =>
          (input.tools ?? []).length > 0 && JSON.stringify(input.messages).includes(prompt)
      )
  );
  assert.deepEqual(
    cards.map(({ words }) => timesRead(input, words)),
    cards.map(() => 1),
    "The agent did not read each message once"
  );
}

async function savedStandFirst({ at }: Terminal, { all }: InACall): Promise<void> {
  const shown = jsonl(await at.stored("transcript")).filter((row) => eligible(row, at.id));
  const places = all.map(({ words }) => {
    const row = shown.findIndex((each) => rowText(each).includes(words));
    return [row, rowText(shown[row]!).indexOf(words)] as const;
  });
  const order = places.toSorted(([a, b], [c, d]) => a - c || b - d);
  assert.deepEqual(
    order.slice(0, CARDS - OPEN_MAX),
    places.slice(0, CARDS - OPEN_MAX),
    "The saved messages do not stand first and in their order"
  );
}

/** Every copy that Envoy brings after another restart leaves the conversation as it is. */
async function nothingComesAgain(
  scenarios: Scenarios,
  at: Host,
  cards: readonly Card[]
): Promise<void> {
  const { relay } = scenarios;
  if (at.active) await restart(at);
  else await at.start(true);
  for (const { words, delivery } of cards) {
    await relay.done(await relay.deliverDirectly(at.id, delivery.data));
    assert.equal(await rows({ by: at, at }, words), 1, `A message showed again: ${words}`);
  }
}

async function killed(scenarios: Scenarios, dir: string): Promise<void> {
  const host = openTerminal(scenarios, dir);
  const terminal = { by: host, at: host };
  await host.start();
  const cards = await tenInACall(scenarios, terminal);
  await host.capture("in-the-call");
  await restart(host, async () => cards.release());
  await eachReadOnce(scenarios, terminal, cards.all);
  await savedStandFirst(terminal, cards);
  await host.capture("after-the-kill");
  await nothingComesAgain(scenarios, host, cards.all);
}

async function cleared(scenarios: Scenarios, dir: string, holdsRole: boolean): Promise<void> {
  const host = openTerminal(scenarios, dir);
  await host.start();
  if (holdsRole) await claimedRole(host, scenarios.relay, scenarios.rig.listener);
  const old = { by: host, at: host };
  const cards = await tenInACall(scenarios, old);
  await cards.escape();
  const next = await sessionAfterClear(scenarios, host);
  const terminal = { by: host, at: next };
  const taken = holdsRole ? cards.all : cards.saved;
  await eachReadOnce(scenarios, terminal, taken);
  if (holdsRole) await savedStandFirst(terminal, cards);
  else
    for (const { words } of cards.open)
      assert.equal(await rows(terminal, words), 0, `An open card went along: ${words}`);
  await host.capture("after-the-clear");
  await host.kill();
  await nothingComesAgain(scenarios, next, taken);
  await next.kill();
  if (holdsRole) return;

  const kept = await Promise.all(cards.saved.map(({ words }) => keptAtEsc(host, words)));
  await host.start(true);
  await eachReadOnce(scenarios, old, cards.open);
  assert.deepEqual(
    await Promise.all(cards.saved.map(({ words }) => rows(old, words))),
    kept,
    "The conversation before the /clear shows other saved cards than Claude Code kept there"
  );
  await host.capture("resumed");
}

async function switched(scenarios: Scenarios, dir: string): Promise<void> {
  const other = openTerminal(scenarios, dir);
  await other.start();
  await handled(scenarios, other, "of-the-other-conversation");
  const own = await sessionAfterClear(scenarios, other);
  const terminal = { by: other, at: own };
  const cards = await tenInACall(scenarios, terminal);
  await cards.escape();
  const resume = async (at: Host): Promise<void> => {
    await other.prompt(`/resume ${at.id}`);
    const typed = tag("typed-after-the-resume");
    await other.prompt(typed);
    await scenarios.shown(at, typed);
  };
  await resume(other);
  await Bun.sleep(QUIET_MS);
  for (const { words } of cards.all)
    assert.equal(
      await rows({ by: other, at: other }, words),
      0,
      `A card of another conversation showed: ${words}`
    );
  await other.capture("in-the-other-conversation");
  await resume(own);
  await eachReadOnce(scenarios, terminal, cards.all);
  await savedStandFirst(terminal, cards);
  await other.capture("back");
  await other.kill();
  await nothingComesAgain(scenarios, own, cards.all);
}

/** Runs one of the `saved-cards-` schedules. */
export async function savedCards(scenarios: Scenarios, name: string, dir: string): Promise<void> {
  switch (name) {
    case "saved-cards-kill":
      return killed(scenarios, dir);
    case "saved-cards-clear":
      await cleared(scenarios, join(dir, "with-a-role"), true);
      return cleared(scenarios, join(dir, "without-a-role"), false);
    case "saved-cards-resume":
      return switched(scenarios, dir);
    default:
      throw new Refusal(`No schedule of saved cards has the name ${name}`);
  }
}
