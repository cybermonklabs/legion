import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { mkdirSync, rmSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { sameProcess } from "./host-records-codex-dropped-hook";
import { nativeResume } from "./host-records-codex-fork-topics";
import { type CodexHost, marker } from "./host-records-codex-host";
import {
  AFTER_THE_RUN_SECS,
  QUEUE_LOOK_MS,
  threadsThatShow,
  unloadThreadsAfter,
} from "./host-records-codex-pod";
import type { ProcessInfo } from "./host-records-codex-process";
import { engineOf } from "./host-records-codex-role-new";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { DeadlineError, type Json, record, until } from "./host-records-runtime";
import { BEGAN, ENDED } from "./host-records-unanswered-records";

const TOLD_WITHIN_MS = 150_000;
const GIVEN_BACK_MS = 20_000;
const LOOKS_AGAIN_MS = 60_000;
const SETTLES_MS = 5_000;
const SHOWN_MS = 180_000;

interface Lines {
  readonly began: number;
  readonly ended: number;
}

interface Told {
  readonly shown: Lines;
  readonly waiting: Lines;
}

interface Seen {
  readonly left: Told;
  readonly opened: Told;
  readonly card: readonly string[];
}

const NOTHING: Told = { shown: { began: 0, ended: 0 }, waiting: { began: 0, ended: 0 } };

/** How often a text holds the line that an outage began, and the line that it ended. */
const linesOf = (text: string): Lines => ({
  began: text.split(BEGAN).length - 1,
  ended: text.split(ENDED).length - 1,
});

/** How often a conversation has the line that the outage ended, read or still waiting. */
const endsIn = ({ shown, waiting }: Told): number => shown.ended + waiting.ended;

/** What one conversation of the terminal was told, and what waits there for its next prompt. */
function toldIn(host: CodexHost, thread: string): Told {
  const current = host.thread;
  try {
    host.thread = thread;
    const shown = host.shown("").map(({ text }) => text);
    return { shown: linesOf(shown.join("\n")), waiting: linesOf(host.waitingItems()) };
  } finally {
    host.thread = current;
  }
}

/** Puts a message that a hook took into the inbox of the conversation, with an unreadable file. */
function unreadableTake(host: CodexHost): { entry: string; giveBack: () => void } {
  const inbox = join(host.stateDir, "codex-inbox", encodeURIComponent(host.thread));
  const entry = `${String(Date.now()).padStart(15, "0")}-${randomUUID().slice(0, 8)}.json`;
  const file = join(inbox, "taken", entry);
  const takes = join(inbox, "takes", entry);
  mkdirSync(join(inbox, "taken"), { recursive: true, mode: 0o700 });
  symlinkSync(file, file);
  mkdirSync(takes, { recursive: true, mode: 0o700 });
  return {
    entry,
    giveBack: () => {
      rmSync(file);
      rmSync(takes, { recursive: true, force: true });
    },
  };
}

/** Waits for a state that the caller judges next, so a vain wait ends in words of the caller. */
async function waitFor(what: string, holds: () => boolean, ms: number): Promise<void> {
  try {
    await until(what, () => (holds() ? true : undefined), ms);
  } catch (error) {
    if (!(error instanceof DeadlineError)) throw error;
  }
}

/** Fails where the conversation opened meanwhile got a line, or the other got the end twice. */
function judgeMisplaced({ left, opened }: Seen): void {
  assert.deepEqual(
    opened,
    NOTHING,
    "The conversation opened meanwhile got a line about the outage of the one that was left"
  );
  assert(
    endsIn(left) <= 1,
    `The conversation that was told of the outage was told of its end ${endsIn(left)} times`
  );
}

/** Fails where the conversation that was told of the outage has no line about its end. */
function judgeLost({ left }: Seen, servedUntilTheReturn: boolean): void {
  premise(
    endsIn(left) > 0 || servedUntilTheReturn,
    "The plugin server that told of the outage ended before the person came back, so no server knew that its end was owed"
  );
  assert(endsIn(left) > 0, "The conversation that was told of the outage was not told of its end");
}

/**
 * A conversation is told that its messages wait, and the person leaves it with `/new` before that
 * is over. The end is told once, to that conversation alone, when the person comes back. The one
 * that was opened meanwhile hears nothing.
 */
export async function codexLeftInAnOutage(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(dir);
  const note = (step: string, value: Json): void =>
    record(join(dir, "left-in-an-outage.jsonl"), { at: Date.now(), step, ...value });
  premise(
    host.layout === undefined && host.podSession === undefined && host.mode === "no-daemon",
    "The run needs a Codex of its own outside a pod, with an ordinary home"
  );
  unloadThreadsAfter(host, AFTER_THE_RUN_SECS);
  await asSetup(host.start());
  const left = host.thread;
  const [server, ...others] = engineOf(host).plugins;
  premise(server && others.length === 0, "The first conversation has not one plugin server");
  await asSetup(scenarios.handled(host, marker("before-the-outage")));

  const place = unreadableTake(host);
  const card = await asSetup(scenarios.send(host, marker("waits-for-the-place")));
  await reached(
    "the line that the conversation's messages wait",
    () => (host.waitingItems().includes(BEGAN) ? true : undefined),
    TOLD_WITHIN_MS
  );
  const lastWords = marker("told-of-the-outage");
  await asSetup(host.prompt(lastWords));
  const told = toldIn(host, left);
  const isThisOutage = host.shown(BEGAN).some(({ text }) => text.includes(place.entry));
  const early = threadsThatShow(host, card.words);
  note("told-of-the-outage", { left, server, place: place.entry, told, isThisOutage, early });
  premise(
    told.shown.began === 1 && isThisOutage && endsIn(told) === 0,
    "The first conversation was not told once of this outage, so nobody can be told of its end"
  );
  premise(early.length === 0, "The card showed while a place where it can be could not be read");

  const opened = await asSetup(host.newSession());
  premise(opened !== left, "The native /new opened no other conversation");
  const look = (step: string, more: Json = {}): Seen => {
    const seen = {
      left: toldIn(host, left),
      opened: toldIn(host, opened),
      card: threadsThatShow(host, card.words),
    };
    const agentReads = (thread: string): Lines =>
      linesOf(model.requests.findLast((asked) => asked.thread === thread)?.whole ?? "");
    note(step, {
      ...seen,
      agentReads: { left: agentReads(left), opened: agentReads(opened) },
      threads: { left, opened, open: host.thread },
      isFirstServerAlive: sameProcess(server),
      plugins: host.pluginProcesses().map(({ pid, started }) => ({ pid, started })),
      frames: relay.deliveries
        .filter(({ data }) => data.includes(card.words))
        .map((frame) => ({
          session: frame.session,
          at: frame.at,
          answers: relay.answers(frame).map(({ data }) => data),
        })),
      ...more,
    });
    return seen;
  };
  look("opened-another-conversation");
  await Bun.sleep(GIVEN_BACK_MS);
  assert.equal(
    endsIn(look("before-the-repair").left),
    0,
    "The end of the outage was told while the place could still not be read"
  );
  place.giveBack();
  let isBack = false;
  let servedUntilTheReturn = false;
  try {
    await waitFor(
      "the end of the outage to be told",
      () => [left, opened].some((thread) => endsIn(toldIn(host, thread)) > 0),
      LOOKS_AGAIN_MS
    );
    await Bun.sleep(SETTLES_MS);
    const leaving = marker("in-the-conversation-opened-meanwhile");
    await asSetup(host.prompt(leaving));
    look("after-the-repair");
    servedUntilTheReturn = sameProcess(server);
    note("before-the-return", { servedUntilTheReturn });
    await asSetup(nativeResume(host, left, lastWords, leaving));
    isBack = true;
    look("back-in-the-first-conversation");
    await waitFor(
      "the card that waited to show",
      () => threadsThatShow(host, card.words).length > 0,
      SHOWN_MS
    );
    await asSetup(host.idle());
    await Bun.sleep(2 * QUEUE_LOOK_MS);
    await asSetup(host.prompt(marker("once-more-in-the-first-conversation")));
  } catch (error) {
    const seen = look("stopped", { error: String(error) });
    judgeMisplaced(seen);
    if (isBack) judgeLost(seen, servedUntilTheReturn);
    throw error;
  }
  const seen = look("at-the-end");
  judgeMisplaced(seen);
  judgeLost(seen, servedUntilTheReturn);
  assert.equal(
    seen.left.waiting.ended,
    0,
    "The end of the outage still waits after the person came back and typed"
  );
  assert.deepEqual(
    seen.card,
    [left],
    "The card that waited did not show once, in the conversation that it was sent to"
  );
}
