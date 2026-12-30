import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { inConversation } from "./host-records-claude-cut-off";
import { handled, restart, tag } from "./host-records-claude-handled";
import { tenInACall } from "./host-records-claude-saved-cards";
import { PLUGIN_DIR_DATA, sessionAfterClear } from "./host-records-claude-sessions";
import type { Host } from "./host-records-host";
import { COMPACTING } from "./host-records-model";
import {
  type Json,
  jsonl,
  matching,
  Refusal,
  record,
  sideBySide,
  text,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const QUIET_MS = 8_000;
const SETTLE_MS = 3_000;
const MOST_ROWS = 2;
const SENDERS = ["agent", "person"] as const;

type Sender = (typeof SENDERS)[number];
type Window = "hook" | "compaction";

interface Sent {
  readonly words: string;
  readonly delivery: Json;
  readonly messageId?: string;
}

const lastWords = ({ input }: Json): string =>
  text((input.messages as Json[]).findLast(({ role }) => role === "user")?.content);
const isCompaction = (request: Json): boolean => lastWords(request).includes(COMPACTING);
/** A request without tools only asks for the conversation's title. */
const isTurn = (request: Json): boolean =>
  (request.input.tools ?? []).length > 0 || isCompaction(request);
const holds = (request: Json, words: string): boolean =>
  isTurn(request) && JSON.stringify(request.input.messages).includes(words);

const unspaced = (value: string): string => value.replaceAll(/\s/g, "");
const isBusy = async (host: Host): Promise<boolean> =>
  (await host.file("output")).includes("esc to interrupt");

async function soon(read: () => boolean | Promise<boolean>, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(250))
    if (await read()) return true;
  return read();
}

async function orRefuse(what: string, read: () => boolean | Promise<boolean>): Promise<void> {
  if (!(await soon(read, 90_000))) throw new Refusal(what);
}

/** The project's own `UserPromptSubmit` hook, which waits while the model stand-in holds the mark that a prompt names. */
function addSlowHook(host: Host, url: string): void {
  const command = `mark=$(grep -oE 'HOOK-WAIT:[0-9a-f-]{36}' | head -n 1 | cut -d: -f2); if [ -n "$mark" ]; then curl -fsS ${url}/shell/$mark >/dev/null; fi; exit 0`;
  host.files["cwd/.claude/settings.json"] = JSON.stringify({
    hooks: { UserPromptSubmit: [{ hooks: [{ type: "command", command, timeout: 600 }] }] },
  });
}

async function send(
  { relay }: Scenarios,
  host: Host,
  from: Sender,
  words: string
): Promise<Sent> {
  if (from === "agent") {
    await relay.publish(host.id, words);
    return { words, delivery: await relay.delivery(host.id, words) };
  }
  const { id } = await relay.person(host.id, words, "steer");
  return { words, delivery: await relay.delivery(host.id, words), messageId: id };
}

/** One message that is handled and answered, in a session that is idle after it. `name` is part of its words. */
async function answered(scenarios: Scenarios, host: Host, name: string): Promise<void> {
  const { words } = await handled(scenarios, host, name);
  await until("the answer to stand in the conversation, and the session to be idle", async () => {
    const rows = jsonl(await host.stored("transcript"));
    const asked = rows.findIndex((row) => JSON.stringify(row).includes(words));
    const isAnswered = rows.slice(asked + 1).some(({ type }) => type === "assistant");
    return asked >= 0 && isAnswered && !(await isBusy(host)) ? true : undefined;
  });
}

/** Claude Code puts the words of a turn that it takes back into the composer, where the next prompt would send them. */
async function emptyComposer(host: Host): Promise<boolean> {
  const screen = await host.file("output");
  const composer = unspaced(screen.slice(Math.max(0, screen.lastIndexOf("\u276f"))));
  if (!composer.includes("HOST-RECORDS-") || (await isBusy(host))) return false;
  await host.press("C-c");
  await Bun.sleep(SETTLE_MS);
  return true;
}

async function goOn({ model }: Scenarios, host: Host, name: string): Promise<void> {
  const words = tag(name);
  await host.prompt(words);
  await until(`the agent's turn for ${name}`, () =>
    model.requests.some((request) => holds(request, words)) ? true : undefined
  );
}

/** The turn that a message starts ends by Esc before its first request to the model. */
async function endedBeforeItsRequest(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  window: Window
): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `${window}-${from}`), true);
  if (window === "hook") addSlowHook(host, model.url);
  await host.start();
  const before = `before-it-${randomUUID()}`;
  if (window === "compaction") model.fillsTheWindow.add(before);
  await answered(scenarios, host, before);

  const mark = randomUUID();
  const words = `${tag(`of-${from === "agent" ? "another-agent" : "a-person"}`)}-HOOK-WAIT:${mark}`;
  const held = window === "hook" ? mark : COMPACTING;
  if (window === "hook") model.holdShell(mark);
  else model.holdSilently(COMPACTING);
  try {
    const asked = model.requests.length;
    const { delivery, messageId } = await send(scenarios, host, from, words);
    await orRefuse(
      window === "hook"
        ? "Claude Code ran no UserPromptSubmit hook for this message, so there is no moment before its request to end the turn in"
        : "Claude Code did not compact at the start of this message's turn, so there is no moment before its request to end the turn in",
      () =>
        window === "hook" ? model.ran(mark) > 0 : model.requests.slice(asked).some(isCompaction)
    );
    await Bun.sleep(SETTLE_MS);
    const wasBusy = await isBusy(host);
    const wasDone = relay.answered(host.id, words) !== undefined;
    await host.capture("before-its-request");
    if (model.requests.slice(asked).some((each) => holds(each, words) && !isCompaction(each)))
      throw new Refusal("The turn's request went to the model before the Esc");
    const compactionHeldIt = model.requests.slice(asked).some((each) => holds(each, words));
    const since = model.requests.length;
    await host.escapeTurn();
    await Bun.sleep(SETTLE_MS);
    model.release(held);
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-esc");
    const wasDoneAfter = relay.answered(host.id, words) !== undefined;
    const wasInComposer = await emptyComposer(host);

    const isRead = (): boolean =>
      model.requests.slice(since).some((request) => holds(request, words));
    await goOn(scenarios, host, "the-session-goes-on");
    let read = (await soon(isRead, 30_000)) ? "in the next turn" : undefined;
    await host.capture("went-on");
    await restart(host);
    await goOn(scenarios, host, "after-the-restart");
    if (read === undefined && (await soon(isRead, 60_000))) read = "after the resume";
    const told =
      messageId === undefined
        ? undefined
        : /not known|withdr|did not run|not shown/i.test(
            JSON.stringify(await relay.messageThread(messageId))
          );
    if (read !== undefined) await relay.done(await relay.redeliver(delivery));
    const raw = await host.stored("transcript");
    const seen = {
      from,
      window,
      wasBusy,
      wasDone,
      wasDoneAfter,
      compactionHeldIt,
      wasInComposer,
      read: read ?? "never",
      told,
      rowsInTheFile: matching(raw, host.id, words).length,
      rowsInTheConversation: inConversation(raw, host.id, words).length,
    };
    record(join(host.dir, "ended-before-its-request.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("restarted");
    assert(
      read !== undefined || told === true,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      seen.rowsInTheConversation <= MOST_ROWS,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
    if (!wasBusy)
      throw new Refusal("The screen showed no running turn before the Esc, so it may have ended nothing");
  } finally {
    model.release(held);
  }
}

/**
 * The model gets the message and has not answered when the person presses Esc, goes on from the answer before it,
 * and the process dies before the record of the message is saved.
 */
async function leftBehind(scenarios: Scenarios, dir: string, from: Sender): Promise<boolean> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, from), true);
  await host.start();
  host.requireProofHook();
  await answered(scenarios, host, "before-it");
  await host.control("confirmRow");
  const words = tag(`left-by-the-conversation-${from}`);
  model.holdSilently(words);
  const { delivery } = await send(scenarios, host, from, words);
  await until("the message's request to reach the model", () =>
    model.requests.some((request) => holds(request, words)) ? true : undefined
  );
  await Bun.sleep(SETTLE_MS);
  await host.capture("its-request-waits");
  await host.escapeTurn();
  model.release(words);
  await Bun.sleep(QUIET_MS);
  await host.capture("after-the-esc");
  const wasInComposer = await emptyComposer(host);
  await goOn(scenarios, host, "the-session-goes-on");
  await Bun.sleep(SETTLE_MS);
  await host.capture("went-on");
  const raw = await host.stored("transcript");
  const rowsBefore = matching(raw, host.id, words).length;
  const inTheConversation = inConversation(raw, host.id, words).length;
  const { event_id: eventId } = JSON.parse(delivery.data) as Json;
  const wasRecorded = jsonl(await host.stored("records")).some(
    ({ kind, payload }) => kind === "completion" && payload.identity.eventId === eventId
  );
  if (wasRecorded)
    throw new Refusal("The record of the message was saved before the kill, so the restart decides nothing");

  await restart(host);
  const since = model.requests.length;
  await relay.done(await relay.redeliver(delivery));
  await goOn(scenarios, host, "after-the-restart");
  const isRead = await soon(
    () => model.requests.slice(since).some((request) => holds(request, words)),
    30_000
  );
  const after = await host.stored("transcript");
  const seen = {
    from,
    wasInComposer,
    rowsBefore,
    inTheConversation,
    isRead,
    rowsAfter: matching(after, host.id, words).length,
    inTheConversationAfter: inConversation(after, host.id, words).length,
  };
  record(join(host.dir, "left-by-the-conversation.jsonl"), { at: Date.now(), words, ...seen });
  await host.capture("restarted");
  assert(
    isRead,
    `A message was saved as handled after the restart, and no request held it: ${JSON.stringify(seen)}`
  );
  return rowsBefore > 0 && inTheConversation === 0;
}

/** Cards of one conversation wait and a side question of it still runs while the person opens another conversation. */
async function besideASideQuestion(
  scenarios: Scenarios,
  dir: string,
  when: "in-the-call" | "at-its-start"
): Promise<void> {
  const { model, relay } = scenarios;
  const other = scenarios.host(join(dir, when), true);
  other.pluginData = PLUGIN_DIR_DATA;
  await other.start();
  await handled(scenarios, other, "of-the-other-conversation");
  const own = await sessionAfterClear(scenarios, other);
  const cards = await tenInACall(scenarios, { by: other, at: own });
  const first = cards.saved[0]?.words;
  assert(first !== undefined, "No card was saved");
  if (when === "at-its-start") {
    await other.kill();
    cards.release();
    await other.start(true);
    model.holdSilently(first);
    await other.prompt(`/resume ${own.id}`);
    await orRefuse("The saved cards did not start a turn at the /resume", () =>
      model.requests.some((request) => holds(request, first))
    );
  }
  const question = tag("a-side-question");
  model.hold(question);
  try {
    await relay.offers(own.id, "btw");
    const { id: questionId } = await relay.person(own.id, question, "btw");
    await until("the side question to reach the model", () =>
      model.requests.some(({ input }) => JSON.stringify(input.messages).includes(question))
        ? true
        : undefined
    );
    await own.capture("both-wait");
    if (when === "in-the-call") await cards.escape();
    else {
      await other.escapeTurn();
      model.release(first);
    }
    await Bun.sleep(SETTLE_MS);
    await emptyComposer(other);
    const since = model.requests.length;
    const open = async (at: Host): Promise<string> => {
      await other.prompt(`/resume ${at.id}`);
      const typed = tag("typed-after-the-resume");
      await other.prompt(typed);
      await scenarios.shown(at, typed);
      return typed;
    };
    const typed = await open(other);
    const strays = async (): Promise<string[]> => {
      const raw = await other.stored("transcript");
      return cards.all
        .map(({ words }) => words)
        .filter(
          (words) =>
            matching(raw, other.id, words).length > 0 ||
            model.requests.some((request) => holds(request, words) && holds(request, typed))
        );
    };
    await Bun.sleep(2 * QUIET_MS);
    const whileItRan = await strays();
    await other.capture("in-the-other-conversation");
    model.release(question);
    await Bun.sleep(2 * QUIET_MS);
    const afterIt = await strays();
    await other.capture("after-the-side-question");
    const answers = (await relay.repliesTo(questionId)).length;
    await open(own);
    const isRead = (words: string): boolean =>
      model.requests.slice(since).some((request) => holds(request, words) && !holds(request, typed));
    await soon(() => cards.all.every(({ words }) => isRead(words)), 120_000);
    const unread = cards.all.map(({ words }) => words).filter((words) => !isRead(words));
    const seen = { when, whileItRan, afterIt, unread, answers };
    record(join(other.dir, "beside-a-side-question.jsonl"), { at: Date.now(), ...seen });
    await own.capture("back");
    assert.deepEqual(
      [...whileItRan, ...afterIt],
      [],
      `Cards of one conversation showed in another: ${JSON.stringify(seen)}`
    );
    assert.deepEqual(unread, [], `Cards did not come back in their own conversation: ${JSON.stringify(seen)}`);
  } finally {
    model.release(question);
    model.release(first);
    cards.release();
  }
}

function onlyInATerminal(isTerminal: boolean): void {
  assert(isTerminal, "Only a terminal has an Esc and a /resume");
}

export async function claudeEndedInTheHook(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => endedBeforeItsRequest(scenarios, dir, from, "hook")),
    1
  );
}

export async function claudeEndedInTheCompaction(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => endedBeforeItsRequest(scenarios, dir, from, "compaction")),
    1
  );
}

export async function claudeLeftByTheConversation(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  const wasLeft: boolean[] = [];
  await sideBySide(
    SENDERS.map((from) => async () => {
      wasLeft.push(await leftBehind(scenarios, dir, from));
    }),
    1
  );
  if (!wasLeft.includes(true))
    throw new Refusal(
      "Claude Code kept each interrupted message in the conversation, so this run says nothing of one that it left"
    );
}

export async function claudeCardsBesideASideQuestion(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["in-the-call", "at-its-start"] as const).map(
      (when) => () => besideASideQuestion(scenarios, dir, when)
    ),
    1
  );
}
