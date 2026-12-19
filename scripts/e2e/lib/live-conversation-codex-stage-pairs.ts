import type { StoredSend } from "./live-conversation-browser";
import { failureStatus, type Report } from "./live-conversation-check";
import { userMessageOf } from "./live-conversation-codex";
import { hookContextParts, inboxItems } from "./live-conversation-codex-inbox";
import {
  type CodexThread,
  payloadType,
  type RolloutLine,
  stepSix,
} from "./live-conversation-codex-stage-thread";
import { blocks, type Fields, fields, text, waitFor } from "./live-conversation-runtime";

/**
 * One delivery of a step-6 pair to a running turn: an agent's card, named by its listener event
 * id, or a person's Dispatch message, by its Dispatch message id; its words; and, in ms from the
 * pair's prompt, when it was made, when the inbox first held it waiting, and when a hook took it.
 */
export type PairDelivery = {
  path: "card" | "message";
  id: string;
  words: string;
  sent: number;
  waited?: number;
  taken?: number;
};

/** A hook context of the rollout: the byte its row starts at, and its part's index among that
 *  row's content parts. */
export type ContextAt = { offset: number; part: number };

/** A hook context of a pair's turn, with its words: one part of a row, since a row can hold several
 *  and each is a line of its own to the head's host (`stageCase`). */
export type PairContext = ContextAt & { words: string };

/** Each hook context of the rollout's `lines`, one for each part Codex marks as a hook's
 *  `additionalContext`. */
export function pairContexts(lines: readonly RolloutLine[]): PairContext[] {
  return lines.flatMap(({ offset, row }) => {
    const content = blocks(fields(row.payload).content);
    return hookContextParts(row).map((part) => ({
      offset,
      part: content.indexOf(part),
      words: text(part.text),
    }));
  });
}

/** The one hook context of `contexts` that carries `words`, or undefined where none or more
 *  than one does, which fails the delivery of those words (`pairContextProblems`). */
export function soleCarrier(
  contexts: readonly PairContext[],
  words: string
): ContextAt | undefined {
  const [carrier, ...more] = contexts.filter((context) => context.words.includes(words));
  return carrier === undefined || more.length > 0
    ? undefined
    : { offset: carrier.offset, part: carrier.part };
}

/**
 * Why `delivery`'s hook context fails: of the hook contexts Codex recorded in the pair's turn
 * (`contexts`), exactly one must carry the delivery's words, and that one no other delivery's of
 * `pair`, since every plugin writes a line only once a hook took the one before. A failure names
 * the delivery's id and its timings.
 */
export function pairContextProblems(
  delivery: PairDelivery,
  pair: readonly PairDelivery[],
  contexts: readonly PairContext[]
): string[] {
  const named = `the ${delivery.path} ${delivery.id}`;
  const timings = `made at ${delivery.sent} ms, waiting at ${delivery.waited ?? "never"} ms, taken at ${delivery.taken ?? "never"} ms`;
  const carrying = contexts.filter(({ words }) => words.includes(delivery.words));
  const [context] = carrying;
  if (context === undefined || carrying.length > 1) {
    return [`${named}: ${carrying.length} hook contexts carry it, not one (${timings})`];
  }
  const others = pair.filter((other) => other !== delivery && context.words.includes(other.words));
  if (others.length === 0) return [];
  const also = others.map((other) => `the ${other.path} ${other.id}`).join(", ");
  return [
    `${named}: its hook context, at byte ${context.offset} part ${context.part}, also carries ${also} (${timings})`,
  ];
}

/**
 * What a pair made: the agent's card, by its listener event id and its words, and the person's
 * message, each with the one hook context that carried it, where one alone did; and the hook
 * contexts Codex wrote at the pair's prompt, ahead of it, as it writes a plugin's SessionStart
 * contexts at the first prompt after the plugin starts.
 */
export type PairFacts = {
  card: { id: string; words: string; context?: ContextAt };
  message: { stored: StoredSend; context?: ContextAt };
  starts: ContextAt[];
};

/** The words before and after a pair's label in the operation of each report of its deliveries. */
const PAIR_OPERATION = ["deliver the ", " pair while a turn runs"] as const;

function pairOperation(label: string): string {
  return `${PAIR_OPERATION[0]}${label}${PAIR_OPERATION[1]}`;
}

/** Whether `operation` is that of a report of a pair's delivery (`deliverPair`). */
export function isPairOperation(operation: string): boolean {
  return operation.startsWith(PAIR_OPERATION[0]) && operation.endsWith(PAIR_OPERATION[1]);
}

const pairCommands = 6;

/**
 * A pair, `label`, on `thread`: while a turn runs commands that each end inside their call's
 * yield, so that each one's PostToolUse hook runs as it returns, an agent's card and then, once a
 * hook took the card's line, a person's message, each seen waiting before a later return lets a
 * hook take it. Each call asks for `yield_time_ms: 30000`, the most Codex allows: its default is
 * 10 s (`default_exec_yield_time_ms` in core/src/tools/handlers/unified_exec.rs at rust-v0.171.0),
 * at which a `sleep 20` call returns still running, and no hook runs until a `write_stdin` poll.
 * Each delivery's report, its hook context judged (`pairContextProblems`), goes to `reports`; the
 * pair fails where it stopped at its card.
 */
export async function deliverPair(
  thread: CodexThread,
  label: string,
  reports: Report[]
): Promise<PairFacts> {
  const { signal, inbox, lines, log } = thread;
  await thread.whenIdle();
  const floor = await thread.end();
  const started = performance.now();
  const at = () => Math.round(performance.now() - started);
  const commands = Array.from(
    { length: pairCommands },
    (_, index) => `"sleep 20; echo ${label}-${index + 1}"`
  );
  await thread.type(
    `SO6 ${label}. Run these ${pairCommands} commands one after another, each as its own exec_command call with yield_time_ms set to 30000, waiting for each to finish before the next: ${commands.join(", ")}. Use no other tool. Then reply only ACK-${label}.`
  );
  await waitFor(
    `the ${label} turn's first command`,
    async () =>
      (await lines()).some((line) => line.offset > floor && payloadType(line) === "function_call")
        ? true
        : undefined,
    120_000,
    signal
  );
  const pair: PairDelivery[] = [];
  let stored: StoredSend | undefined;
  let failure: string | undefined;
  for (const path of ["card", "message"] as const) {
    const words = `SO6 ${label} ${path === "card" ? "card" : "person message"}. No reply needed.`;
    const sent = at();
    let id: string;
    if (path === "card") {
      id = await thread.card(words);
    } else {
      stored = await thread.send(words);
      id = stored.id;
    }
    const delivery: PairDelivery = { path, id, words, sent };
    pair.push(delivery);
    const ofIt = (item: Fields) =>
      text(path === "card" ? item.eventId : item.dispatchMessageId) === id;
    try {
      await waitFor(
        `the ${label} ${path} taken by a hook`,
        async () => {
          if (delivery.waited === undefined && (await inboxItems(inbox, "waiting")).some(ofIt)) {
            delivery.waited = at();
          }
          if (!(await inboxItems(inbox, "taken")).some(ofIt)) return undefined;
          delivery.taken = at();
          return true;
        },
        180_000,
        signal
      );
    } catch (error) {
      signal.throwIfAborted();
      failure = `the ${path} ${id}: ${failureStatus(error)}`;
      break;
    }
  }
  await thread.idleAfter(`the ${label} prompt`, floor, 600_000);
  const after = (await lines()).filter((line) => line.offset > floor);
  const contexts = pairContexts(after);
  const placed = contexts.map(({ offset, part }) => ({ offset, part }));
  await log("pair", { label, pair, contexts: placed, failure });
  for (const delivery of pair) {
    const failures = [
      ...(failure !== undefined && delivery === pair.at(-1) ? [failure] : []),
      ...pairContextProblems(delivery, pair, contexts),
    ];
    reports.push({
      baseline: "shown",
      evidence: { delivery, contexts: placed },
      failures,
      kind: `${label} ${delivery.path} ${delivery.id} hook context`,
      operation: pairOperation(label),
      phase: stepSix,
      ...(failures.length === 0 && { verdict: "shown" as const }),
    });
  }
  const [cardDelivery, messageDelivery] = pair;
  if (cardDelivery === undefined || messageDelivery === undefined || stored === undefined) {
    throw new Error(`the ${label} pair stopped at its card: ${failure}`);
  }
  const prompt = after.find((line) => userMessageOf(line.row) !== undefined);
  return {
    card: {
      id: cardDelivery.id,
      words: cardDelivery.words,
      context: soleCarrier(contexts, cardDelivery.words),
    },
    message: { stored, context: soleCarrier(contexts, messageDelivery.words) },
    starts: pairContexts(
      after.filter((line) => prompt !== undefined && line.offset < prompt.offset)
    ).map(({ offset, part }) => ({ offset, part })),
  };
}
