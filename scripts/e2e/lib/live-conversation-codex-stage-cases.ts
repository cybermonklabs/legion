import type { ConversationPage, StoredSend } from "./live-conversation-browser";
import { type Check, checkPhase, type Report } from "./live-conversation-check";
import { userMessageOf } from "./live-conversation-codex";
import { hookContextParts } from "./live-conversation-codex-inbox";
import type { ContextAt, PairFacts } from "./live-conversation-codex-stage-pairs";
import { type RolloutLine, stepSix, tester } from "./live-conversation-codex-stage-thread";
import { nativeWords } from "./live-conversation-native-codex";
import {
  blocks,
  fields,
  type Journal,
  type TranscriptRow,
  text,
} from "./live-conversation-runtime";
import { earlierPresses, user } from "./live-conversation-scenarios";

// The senders the step's own text gives each line, written out so the check does not read them
// from the plugin it judges: a line no record names, a hook context no record names, and the
// head plugin's own SessionStart contexts, which the head's web heads `Codex hook:`.
const unrecordedLine = "sender not recorded: a person, another session, Dispatch or a notice";
const unrecordedContext =
  "senders not recorded: a hook, a person, another session, Dispatch or a notice";
const pluginHook = "Codex hook";
const cardSender = `Envoy message from ${tester}`;

/**
 * What step 6's operations know of the lines they made, each by the byte its rollout row starts
 * at: on `main`'s plugin, the card it queued, by its listener event id, the hand-run line of words
 * W, the person's message of W, by its stored Send, and the two pairs; on #6995's, a hand-run line
 * and a card; on the head's, a pair, a typed line, a hand-run line, a card with its words, a
 * person's message, and the hand-run lines of that message's words before and after it. An
 * operation that failed leaves its part out.
 */
export type StageFacts = {
  main?: {
    card: { id: string; offset: number };
    handRun: number;
    person: { stored: StoredSend; offset: number };
  };
  main1?: PairFacts;
  main2?: PairFacts;
  p2?: { handRun: number; card: { id: string; offset: number } };
  headPair?: PairFacts;
  head?: {
    typed: number;
    handRun: number;
    card: { id: string; words: string; offset: number };
    person: { stored: StoredSend; offset: number };
  };
  same?: { before: number; person: { stored: StoredSend; offset: number }; after: number };
};

/** Step 6's operations, which name each case's operation in its report. */
export const stageOperations = {
  main: "main's plugin: an agent's card, then words W hand-run and sent",
  main1: "main's plugin: the first pair",
  main2: "main's plugin: the second pair",
  p2: "#6995's plugin: a hand-run line, and a card put in while idle",
  headPair: "the head's plugin: a pair, its taken files removed before the reading",
  head: "the head's plugin: typed, hand-run, card and person's message",
  same: "the head's plugin: a person's words hand-run before and after it",
} as const;

/** The sender step 6 expects of a line: one of its labels, an agent's card under its sender with
 *  the card's words, the person's Send, or the person's own row of the line's words. */
type Expected =
  | { sender: "label"; source: string }
  | { sender: "card"; words: string }
  | { sender: "send"; stored: StoredSend }
  | { sender: "person" };

/**
 * The case of the line at `at` of `rows`, as the head's host publishes it: a user message, where
 * `at` names no part, under its item's id; else a hook context's part, under its row's id and,
 * where the row holds more parts, the part's index; each delivery a context carries under that
 * id and the delivery's index in it (`hookContext` in lib/live-conversation-native-sender.ts),
 * and the context itself, where no record names what it carries, under the context's id.
 */
function stageCase(
  kind: string,
  operation: string,
  at: { offset: number; part?: number },
  expected: Expected,
  rows: readonly RolloutLine[]
): Check {
  const found = rows.find(({ offset }) => offset === at.offset)?.row;
  if (found === undefined)
    throw new Error(`${kind}: the rollout holds no line at byte ${at.offset}`);
  const queued = at.part === undefined;
  let own: string;
  let words: string;
  if (at.part === undefined) {
    const item = userMessageOf(found);
    if (item === undefined) throw new Error(`${kind}: byte ${at.offset} starts no user message`);
    own = text(item.id);
    words = nativeWords(item);
  } else {
    const payload = fields(found.payload);
    const parts = blocks(payload.content);
    const part = parts[at.part];
    if (part === undefined || !hookContextParts(found).includes(part)) {
      throw new Error(`${kind}: byte ${at.offset} starts no hook context of part ${at.part}`);
    }
    own = parts.length === 1 ? text(payload.id) : `${text(payload.id)}:${at.part}`;
    words = text(part.text);
  }
  const base = {
    baseline: "missing" as const,
    kind,
    operation,
    select: (all: TranscriptRow[]) => all.find((row) => row.line === found.line),
    testId: user,
  };
  switch (expected.sender) {
    case "label":
      return { ...base, eventBody: () => [words], id: `e:${own}`, source: expected.source };
    case "card":
      return {
        ...base,
        eventBody: () => [expected.words],
        id: queued ? `e:${own}` : `e:${own}:0`,
        source: cardSender,
      };
    case "send":
      return { ...base, dispatch: expected.stored, id: queued ? own : `${own}:0`, role: "user" };
    case "person":
      return { ...base, id: own, marker: words, personText: words, role: "user" };
  }
}

/**
 * A case for each line step 6 names, from what its operations know (`facts`) and the rollout
 * (`rows`), each under the sender the step expects. A line no record names, which a plugin before
 * the head's queued or a person hand-ran under it, shows its whole event under the step's label
 * for it, and so does each hook context of `main`'s second pair, whose `taken/` files are gone,
 * under the label for a hook's. Every other delivery shows under its own sender: a card under its
 * session, a person's message as the person's Send. Under the head's plugin, the typed line and
 * each hand-run line show as the person's own, and each SessionStart context as the plugin's
 * hook's. A pair's delivery that no one hook context carries has no line to build its case on, so
 * a failed report stands for that case among the step's `reports`.
 */
export function stepSixCases(
  facts: StageFacts,
  rows: readonly RolloutLine[],
  reports: Report[]
): Check[] {
  const cases: Check[] = [];
  const add = (
    kind: string,
    operation: string,
    at: { offset: number; part?: number },
    expected: Expected
  ) => {
    cases.push(stageCase(kind, operation, at, expected, rows));
  };
  const unrecorded = { sender: "label", source: unrecordedLine } as const;
  const delivered = (
    kind: string,
    operation: string,
    at: ContextAt | undefined,
    expected: Expected
  ) => {
    if (at !== undefined) return add(kind, operation, at, expected);
    reports.push({
      baseline: "shown",
      failures: [
        "no one hook context of the pair's turn carries it, so the step built no case of its sender",
      ],
      kind,
      operation,
      phase: stepSix,
    });
  };
  const pair = (label: string, operation: string, made: PairFacts, recorded: boolean) => {
    const { card, message } = made;
    const context = { sender: "label", source: unrecordedContext } as const;
    delivered(
      `${label} card ${card.id}'s hook context`,
      operation,
      card.context,
      recorded ? { sender: "card", words: card.words } : context
    );
    delivered(
      `${label} person's message ${message.stored.id}'s hook context`,
      operation,
      message.context,
      recorded ? { sender: "send", stored: message.stored } : context
    );
  };
  const { main, main1, main2, p2, headPair, head, same } = facts;
  if (main !== undefined) {
    add(
      `main's plugin: the card ${main.card.id} it queued`,
      stageOperations.main,
      main.card,
      unrecorded
    );
    add(
      "main's plugin: the hand-run line of words W",
      stageOperations.main,
      { offset: main.handRun },
      unrecorded
    );
    add(
      `main's plugin: the person's message ${main.person.stored.id} of words W`,
      stageOperations.main,
      main.person,
      { sender: "send", stored: main.person.stored }
    );
  }
  if (main1 !== undefined) pair("MAIN-1", stageOperations.main1, main1, true);
  if (main2 !== undefined) pair("MAIN-2", stageOperations.main2, main2, false);
  if (p2 !== undefined) {
    add(
      "#6995's plugin: the hand-run line",
      stageOperations.p2,
      { offset: p2.handRun },
      unrecorded
    );
    add(
      `#6995's plugin: the card ${p2.card.id} it put in`,
      stageOperations.p2,
      p2.card,
      unrecorded
    );
  }
  if (headPair !== undefined) {
    for (const [index, start] of headPair.starts.entries()) {
      add(`the head plugin's SessionStart context ${index + 1}`, stageOperations.headPair, start, {
        sender: "label",
        source: pluginHook,
      });
    }
    pair("HEAD", stageOperations.headPair, headPair, true);
  }
  if (head !== undefined) {
    const person = { sender: "person" } as const;
    add("the head's plugin: the typed line", stageOperations.head, { offset: head.typed }, person);
    add(
      "the head's plugin: the hand-run line",
      stageOperations.head,
      { offset: head.handRun },
      person
    );
    add(`the head's plugin: the card ${head.card.id}`, stageOperations.head, head.card, {
      sender: "card",
      words: head.card.words,
    });
    add(
      `the head's plugin: the person's message ${head.person.stored.id}`,
      stageOperations.head,
      head.person,
      { sender: "send", stored: head.person.stored }
    );
  }
  if (same !== undefined) {
    const person = { sender: "person" } as const;
    add(
      "the hand-run line of words X before the person's message",
      stageOperations.same,
      { offset: same.before },
      person
    );
    add(
      `the person's message ${same.person.stored.id} of words X`,
      stageOperations.same,
      same.person,
      {
        sender: "send",
        stored: same.person.stored,
      }
    );
    add(
      "the hand-run line of words X after the person's message",
      stageOperations.same,
      { offset: same.after },
      person
    );
  }
  return cases;
}

/**
 * Step 6's `cases` judged on `view` as it draws the thread now, live and then after a reload. The
 * live view draws the lines the earlier plugins made from the replay the head's host sent once it
 * started, beside the live frames of the lines made since (`liveReplay`).
 */
export function judgeLive(view: ConversationPage, journal: Journal, cases: Check[]) {
  return checkPhase({
    baseline: false,
    cases,
    journal,
    liveReplay: true,
    mode: "frame",
    phase: stepSix,
    scope: (rows) => rows,
    view,
  });
}

/**
 * Step 6's `cases` judged on `view` just opened, once every line is older than the replay: each
 * absent from the opening replay, a press of "Load earlier turns" read, the presses back to the
 * session's start, and each line drawn from those pages above every row the replay drew; and again
 * after a reload.
 */
export function judgeEarlier(view: ConversationPage, journal: Journal, cases: Check[]) {
  return checkPhase({
    baseline: false,
    cases,
    journal,
    mode: "replay",
    pages: earlierPresses,
    phase: `${stepSix}, Load earlier turns`,
    scope: (rows) => rows,
    view,
  });
}
