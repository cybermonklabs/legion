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

export type PairDelivery = {
  path: "card" | "message";
  id: string;
  words: string;
  sent: number;
  waited?: number;
  taken?: number;
};

export type ContextAt = { offset: number; part: number };

export type PairContext = ContextAt & { words: string };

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

export function soleCarrier(
  contexts: readonly PairContext[],
  words: string
): ContextAt | undefined {
  const [carrier, ...more] = contexts.filter((context) => context.words.includes(words));
  return carrier === undefined || more.length > 0
    ? undefined
    : { offset: carrier.offset, part: carrier.part };
}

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

export type PairFacts = {
  card: { id: string; words: string; context?: ContextAt };
  message: { stored: StoredSend; context?: ContextAt };
  starts: ContextAt[];
};

const PAIR_OPERATION = ["deliver the ", " pair while a turn runs"] as const;

function pairOperation(label: string): string {
  return `${PAIR_OPERATION[0]}${label}${PAIR_OPERATION[1]}`;
}

export function isPairOperation(operation: string): boolean {
  return operation.startsWith(PAIR_OPERATION[0]) && operation.endsWith(PAIR_OPERATION[1]);
}

const pairCommands = 6;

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
