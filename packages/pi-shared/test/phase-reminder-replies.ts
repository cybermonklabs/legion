import {
  EnvoyApiError,
  type KeyTakenResult,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport";
import { createPhaseReminder } from "../src/phase-reminder";
import type { PhaseStallEntry } from "../src/phase-stall";
import { DEFAULT_STALL_LIMITS } from "../src/stall-limits";

type Answer = Pick<PublishResult, "kept" | "keptUntil"> | KeyTakenResult;

/** The listener's 429 with `retryAfter` as its `Retry-After` header: a count of seconds, or the
 * header's text where a number cannot spell it, such as a value of hundreds of digits. */
export function reminderRateLimit(retryAfter: number | string): EnvoyApiError {
  return new EnvoyApiError(
    {
      method: "POST",
      url: "http://listener.test/v1/messages/publish",
      status: 429,
      responseBody: JSON.stringify({ error: "too many requests" }),
    },
    { retryAfterHeader: String(retryAfter) }
  );
}

/** Holds actual scheduler publications so replies can finish in either order. Every wait is on
 * a request entering the publisher or on that reminder's completed handling, never a quiet span. */
export async function reminderReplies(at: number) {
  let clock = at;
  const entries: PhaseStallEntry[] = [];
  const published: PublishInput[] = [];
  const sent: string[] = [];
  const lines: { readonly level: string; readonly message: string }[] = [];
  const timers: (() => void | Promise<void>)[] = [];
  const replies: ReturnType<typeof Promise.withResolvers<Answer>>[] = [];
  const entered: ReturnType<typeof Promise.withResolvers<void>>[] = [];
  const entrySignal = (index: number) => (entered[index] ??= Promise.withResolvers<void>());
  const reminder = createPhaseReminder({
    now: () => clock,
    claim: () => ({
      sessionID: "ses_implementer",
      tree: "LEGION-208",
      issue: "LEGION-208",
      role: "implementer",
      secret: "secret",
      claimToken: "legion-legion-legion-208-implementer",
      generation: 1,
    }),
    readOwed: async () => ({ owes: true, work: "the implementing phase of LEGION-208" }),
    readTask: async () => ({ task: "" }),
    reportNews: async () => {
      throw new Error("no wait is declared in these replies");
    },
    sendReminder: (text) => {
      sent.push(text);
    },
    armTimer: (callback) => {
      timers.push(callback);
    },
    saveEntry: (entry) => {
      entries.push(entry);
    },
    publisher: async () => (input) => {
      const reply = Promise.withResolvers<Answer>();
      replies.push(reply);
      published.push(input);
      entrySignal(replies.length - 1).resolve();
      return reply.promise;
    },
    project: "legion",
    limits: { ...DEFAULT_STALL_LIMITS, architectAfter: 2 },
    wakeChanged: () => {},
    log: {
      debug: (message) => {
        lines.push({ level: "debug", message });
      },
      warn: (message) => {
        lines.push({ level: "warn", message });
      },
      error: (message) => {
        lines.push({ level: "error", message });
      },
    },
  });
  await reminder.settle({ kind: "settle", lastAssistantText: "Working." });
  return {
    reminder,
    entries,
    published,
    sent,
    lines,
    setTime: (value: number) => {
      clock = value;
    },
    entered: (index: number) => entrySignal(index).promise,
    reply: (index: number) => {
      const reply = replies[index];
      if (reply === undefined) throw new Error(`publication ${index} has not started`);
      return reply;
    },
    fire: async () => {
      await reminder.settle({ kind: "settle", lastAssistantText: "Still working." });
      const timer = timers.at(-1);
      if (timer === undefined) throw new Error("the worker armed no reminder");
      await timer();
    },
  };
}

/** An entry the competing-response scenario actually wrote. Both hosts restore these bytes
 * through their normal transcript/file readers rather than constructing an equivalent record. */
export async function competingReminderEntry(at: number): Promise<PhaseStallEntry> {
  const run = await reminderReplies(at);
  const older = run.fire();
  await run.entered(0);
  const newer = run.fire();
  await run.entered(1);
  run.reply(1).reject(reminderRateLimit(60));
  await newer;
  run.reply(0).reject(new Error("the older request failed without a wait"));
  await older;
  const entry = run.entries.at(-1);
  if (entry === undefined) throw new Error("the competing responses wrote no reminder entry");
  return entry;
}

/** An entry a 429 whose `Retry-After` is `retryAfter` wrote at the run's own publication of its
 * notice. Both hosts restore these bytes through their normal transcript/file readers, as they
 * restore `competingReminderEntry`'s. */
export async function rateLimitedReminderEntry(
  at: number,
  retryAfter: string
): Promise<PhaseStallEntry> {
  const run = await reminderReplies(at);
  const failed = run.fire();
  await run.entered(0);
  run.reply(0).reject(reminderRateLimit(retryAfter));
  await failed;
  const entry = run.entries.at(-1);
  if (entry === undefined) throw new Error("the rate-limited reply wrote no reminder entry");
  return entry;
}
