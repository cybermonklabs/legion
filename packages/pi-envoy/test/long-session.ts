// A long stored session: a long run of tool turns, with Envoy cards, background-job results, a
// person's typed turns, the records pi-envoy appends beside them, Stop withdrawals with the replies
// they aborted, and the people's-answers records it rebuilds each request from, cut by compactions.
// Every card's body and details are past the 320 bytes Oh My Pi keeps in memory for an older
// entry's value, and a cold message keeps as data only its role and the fields it keeps while
// small, so a typed turn's tag and an aborted reply's content are read back too: each read of one
// goes back to the file.
import { randomUUID } from "node:crypto";
import { closeSync, openSync, writeSync } from "node:fs";
import { join } from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import { renderSessionAnswers, sessionAnswersWindow } from "@legion/envoy-client/session-answers";
import { CARD_DELIVERED_ENTRY } from "../src/card-age";
import { CONSUMER_STATE_ENTRY, REPLAY_DELIVERED_ENTRY } from "../src/missed-messages";
import { ANSWERS_SENT_ENTRY, SESSION_ANSWERS_REPLACES } from "../src/session-answers-context";
import { STOP_WITHDRAWN_ENTRY } from "../src/stop-withdrawn";
import { MESSAGE_TAKEN_ENTRY } from "../src/untaken-messages";

/** What a step's random choices draw from: a fixed seed, so every run writes the same entries. */
function draws(seed: number): () => number {
  let state = seed;
  return () => {
    state = (Math.imul(state, 1103515245) + 12345) & 0x7fffffff;
    return state / 0x7fffffff;
  };
}

/**
 * Writes the session into `sessions` under the name Oh My Pi gives a session it stores there, with
 * `cwd` as its directory, `steps` tool turns long; each step holds about 6.5 entries and 5.7 KB.
 * Its newest compaction keeps only the last prompt and reply, so a model request that resumes it
 * carries a short context, whatever its length. Returns the session's id, which `--resume` takes.
 */
export function writeLongSession(sessions: string, cwd: string, steps: number): string {
  const random = draws(7);
  // One pool of lowercase words, a slice of which is each text, so a step costs no per-character work.
  const pool = (() => {
    let text = "";
    while (text.length < 1 << 20) {
      const length = 2 + Math.floor(random() * 8);
      for (let index = 0; index < length; index++) {
        text += String.fromCharCode(97 + Math.floor(random() * 26));
      }
      text += " ";
    }
    return text;
  })();
  const words = (chars: number) => {
    const start = Math.floor(random() * (pool.length - chars));
    return pool.slice(start, start + chars);
  };

  const id = randomUUID();
  const started = Date.now() - steps * 8_000;
  const stamp = new Date(started).toISOString();
  const file = join(sessions, `${stamp.replaceAll(":", "-").replace(".", "-")}_${id}.jsonl`);
  const descriptor = openSync(file, "w");
  let buffered: string[] = [];
  let bufferedChars = 0;
  const write = (line: string) => {
    buffered.push(line);
    bufferedChars += line.length;
    if (bufferedChars < 1 << 22) return;
    flush();
  };
  const flush = () => {
    const chunk = buffered.join("");
    writeSync(descriptor, chunk);
    buffered = [];
    bufferedChars = 0;
  };

  let time = started;
  let parentId: string | null = null;
  let entries = 0;
  const ids: string[] = [];
  const runtime = { version: "18.18.6" };
  const put = (entry: Record<string, unknown>): string => {
    const entryId = (entries++).toString(16).padStart(8, "0");
    write(
      `${JSON.stringify({ ...entry, id: entryId, parentId, timestamp: new Date(time).toISOString(), runtime })}\n`
    );
    parentId = entryId;
    ids.push(entryId);
    time += 400;
    return entryId;
  };
  const custom = (customType: string, data: unknown) => put({ type: "custom", customType, data });
  const card = (customType: string, content: string, details: unknown) =>
    put({
      type: "custom_message",
      customType,
      content,
      details,
      display: true,
      attribution: "agent",
    });
  const user = (text: string, tag?: string) =>
    put({
      type: "message",
      message: {
        role: "user",
        content: [{ type: "text", text }],
        attribution: "user",
        timestamp: time,
        ...(tag === undefined ? {} : { tag }),
      },
    });
  const usage = {
    input: 900,
    output: 300,
    cacheRead: 2_000,
    cacheWrite: 100,
    totalTokens: 3_300,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
  };
  const assistant = (content: unknown[], stopReason: string) =>
    put({
      type: "message",
      message: {
        role: "assistant",
        content,
        api: "anthropic-messages",
        provider: "standin",
        model: "standin-model",
        usage,
        stopReason,
        timestamp: time,
      },
    });

  write(`${JSON.stringify({ type: "session", version: 3, id, timestamp: stamp, cwd })}\n`);
  put({ type: "model_change", model: "standin/standin-model", resolvedModelIsFallback: false });
  user(words(400));
  let lastKey = "";
  let messages = 0;
  // The owner proxy's session holds 189 user turns, each typed input carrying its Dispatch
  // message's id as its tag.
  const typedTurnEvery = 278;
  for (let step = 1; step <= steps; step++) {
    const calls = [`call_${step}_a`, `call_${step}_b`];
    assistant(
      [
        { type: "text", text: words(200) },
        ...calls.map((call) => ({
          type: "toolCall",
          id: call,
          name: "bash",
          arguments: { command: words(80) },
        })),
      ],
      "toolUse"
    );
    for (const call of calls) {
      custom("tool_execution_start", {
        toolCallId: call,
        toolName: "bash",
        startedAt: time,
        args: { command: words(60) },
      });
      const at = time;
      put({
        type: "message",
        message: {
          role: "toolResult",
          toolCallId: call,
          toolName: "bash",
          isError: false,
          timestamp: at,
          content: [{ type: "text", text: words(200) }],
          details: { exitCode: 0 },
        },
      });
      lastKey = `toolResult@${at}#${call}`;
    }
    if (random() < 0.252) {
      const messageId = `msg-${messages++}`;
      card("envoy-message", words(600), {
        dispatchMessageId: messageId,
        event_id: `evt-${step}`,
        sender: "person@example.com",
        kind: "send",
        handOver: "run-active",
        wake: "fold",
        text: words(700),
      });
      custom(CARD_DELIVERED_ENTRY, { event_id: `evt-${step}`, at: time, clock_offset: 537 });
      custom(REPLAY_DELIVERED_ENTRY, { event_id: `evt-${step}`, at: time });
      if (random() < 0.3) custom(MESSAGE_TAKEN_ENTRY, { session_id: id, message_id: messageId });
    }
    if (random() < 0.257) {
      card("async-result", words(1000), {
        jobs: [{ id: `bg_${step}`, type: "bash", status: "completed", label: words(40) }],
        output: words(4000),
      });
    }
    if (random() < 0.286)
      custom(CONSUMER_STATE_ENTRY, { seq: step * 3, stream: "s", acked: step * 3 - 1 });
    if (random() < 0.1) put({ type: "model_usage", usage });
    if (step % 48 === 0) {
      const now = time;
      const items: SessionAnswer[] = Array.from({ length: 40 }, (_, back) => ({
        kind: "message",
        relation: "sent_you_a_message",
        id: `msg-${Math.max(0, messages - back)}`,
        at: new Date(now - back * 60_000).toISOString(),
        author: { kind: "user", id: "person" },
        text: words(300),
        owner: null,
        ref: null,
        href: "/agents/session/live",
        targeted: true,
      }));
      const options = { now };
      const rendered = renderSessionAnswers(items, options);
      custom(ANSWERS_SENT_ENTRY, {
        after: lastKey,
        blocks: [rendered.text, SESSION_ANSWERS_REPLACES],
        words: sessionAnswersWindow(items, now).words,
        snapshot: { items, options, shown: rendered.shown },
        taken_rule: true,
      });
    }
    if (step % typedTurnEvery === 0) user(words(300), `typed-${step}`);
    if (step % 411 === 0) {
      put({
        type: "compaction",
        summary: words(5000),
        firstKeptEntryId: ids[Math.max(0, ids.length - 60)],
        tokensBefore: 180_000,
      });
    }
    if (step % 17_000 === 0) {
      // A Stop aborts the streaming reply and withdraws a queued Send, and the person sends its
      // words again as a typed turn.
      assistant([{ type: "text", text: words(200) }], "aborted");
      custom(STOP_WITHDRAWN_ENTRY, {
        turnId: `turn-${step}`,
        messageIds: [
          `msg-${messages - 1}`,
          `typed-${(Math.floor(step / typedTurnEvery) + 1) * typedTurnEvery}`,
        ],
        at: time,
      });
    }
  }
  const kept = user(words(300));
  assistant([{ type: "text", text: words(200) }], "stop");
  put({ type: "compaction", summary: words(5000), firstKeptEntryId: kept, tokensBefore: 180_000 });
  flush();
  closeSync(descriptor);
  return id;
}
