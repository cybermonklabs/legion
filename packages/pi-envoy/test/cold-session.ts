import { sessionAnswersFailureLine } from "@legion/envoy-client/session-answers";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import { ANSWERS_SENT_ENTRY } from "../src/session-answers-context";
import { STOP_WITHDRAWN_ENTRY } from "../src/stop-withdrawn";
import { MESSAGE_TAKEN_ENTRY } from "../src/untaken-messages";

const MESSAGE_KEPT = new Set([
  "role",
  "timestamp",
  "stopReason",
  "toolCallId",
  "toolName",
  "isError",
  "provider",
  "model",
  "api",
  "usage",
  "responseId",
  "customType",
  "display",
  "attribution",
  "errorMessage",
  "prunedAt",
  "useless",
]);
const MESSAGE_IDENTITY = new Set([
  "toolCallId",
  "responseId",
  "provider",
  "model",
  "api",
  "toolName",
  "customType",
]);
const ENTRY_KEPT = new Set(["type", "id", "parentId", "timestamp", "activeLeafId"]);
const CORE_CUSTOM = new Set(["tool_execution_start"]);

export const IDENTITY_FIELDS = new Set([
  "tag",
  "details",
  "data",
  "errorDisplayMessage",
  "errorId",
  "errorMessage",
]);

export type Reads = Map<string, number>;

function small(value: unknown): boolean {
  if (typeof value === "string") return value.length <= 64;
  if (typeof value !== "object" || value === null) return true;
  return JSON.stringify(value).length <= 320;
}

function behindAccessor(holder: Record<string, unknown>, field: string, id: string, reads: Reads) {
  const stored = JSON.stringify(holder[field]);
  Object.defineProperty(holder, field, {
    configurable: true,
    enumerable: true,
    get: () => {
      reads.set(`${id} ${field}`, (reads.get(`${id} ${field}`) ?? 0) + 1);
      return JSON.parse(stored);
    },
  });
}

function cold(entry: Record<string, unknown>, reads: Reads): Record<string, unknown> {
  const id = String(entry.id);
  const core = entry.type === "custom" && CORE_CUSTOM.has(String(entry.customType));
  for (const field of Object.keys(entry)) {
    if (ENTRY_KEPT.has(field) || field === "message" || (core && field === "customType")) continue;
    if (core || !small(entry[field])) behindAccessor(entry, field, id, reads);
  }
  const message = entry.message;
  if (typeof message === "object" && message !== null) {
    const holder = message as Record<string, unknown>;
    for (const field of Object.keys(holder)) {
      const value = holder[field];
      if (MESSAGE_IDENTITY.has(field) && typeof value === "string") continue;
      if (!MESSAGE_KEPT.has(field) || !small(value)) behindAccessor(holder, field, id, reads);
    }
  }
  return entry;
}

const words = (count: number, seed: number) => `${"word ".repeat(count)}${seed}`;

/** The stamps a retry saga sets on an attempt a later one superseded and on one it recovered
 *  (`#writeRecoveryStamps`, `session/turn-recovery.ts:1955-1960` at the pinned tag). */
export const SUPERSEDED = {
  attempt: 1,
  kind: "auto-retry",
  note: "rate-limited; switched model; retried",
  recovery: "model",
  status: "superseded",
};
export const RECOVERED = {
  ...SUPERSEDED,
  recoveredAt: "1970-01-01T00:00:00.400Z",
  status: "recovered",
};

export function storedSession(
  steps: number,
  reads: Reads,
  prefix: string,
  session: string
): Record<string, unknown>[] {
  const entries: Record<string, unknown>[] = [];
  let parentId: string | null = null;
  let time = 1_700_000_000_000;
  const put = (entry: Record<string, unknown>) => {
    const id = `${prefix}${entries.length}`;
    entries.push(cold({ ...entry, id, parentId, timestamp: new Date(time).toISOString() }, reads));
    parentId = id;
    time += 400;
  };
  const user = (step: number, tag?: string) =>
    put({
      type: "message",
      message: {
        role: "user",
        content: [{ type: "text", text: words(60, step) }],
        attribution: "user",
        timestamp: time,
        ...(tag === undefined ? {} : { tag }),
      },
    });
  const card = (customType: string, content: string, details: unknown) =>
    put({
      type: "custom_message",
      customType,
      content,
      details,
      display: true,
      attribution: "agent",
    });
  user(0);
  for (let step = 1; step <= steps; step++) {
    const call = `call_${prefix}${step}`;
    const stamps: Record<string, unknown>[] = [];
    if (step % 100 === 60) {
      for (const attempt of [1, 2]) {
        const retryRecovery = attempt === 2 ? { ...RECOVERED, attempt } : SUPERSEDED;
        stamps.push({ entryId: `${prefix}${entries.length}`, message: { retryRecovery } });
        put({
          type: "message",
          message: {
            role: "assistant",
            content: [{ type: "text", text: words(30, step) }],
            api: "anthropic-messages",
            provider: "standin",
            model: "standin-model",
            stopReason: "error",
            errorMessage: "429 Too Many Requests",
            timestamp: time,
            // The release holds the first attempt as it stamped it in place; the second is read
            // back from the file as it was first written. The first's error is longer than the 64
            // characters the release keeps in memory (`COLD_STRING_MAX_UNITS`,
            // `session/cold-entries.ts:58`).
            ...(attempt === 1 && {
              errorDisplayMessage: "Rate limited: 429 Too Many Requests",
              errorId: 42,
              errorMessage:
                "429 Too Many Requests: rate limit reached for requests per minute on standin-model",
              retryRecovery,
            }),
          },
        });
      }
    }
    put({
      type: "message",
      message: {
        role: "assistant",
        content: [
          { type: "text", text: words(60, step) },
          { type: "toolCall", id: call, name: "bash", arguments: { command: words(20, step) } },
        ],
        api: "anthropic-messages",
        provider: "standin",
        model: "standin-model",
        stopReason: "toolUse",
        timestamp: time,
      },
    });
    // The record a retry saga appends as it stamps the attempts it settled: a file read back
    // holds the stamps in this record alone.
    if (stamps.length > 0) {
      put({ type: "custom", customType: "entry_patch", data: { patches: stamps } });
    }
    put({
      type: "custom",
      customType: "tool_execution_start",
      data: { toolCallId: call, toolName: "bash", startedAt: time },
    });
    put({
      type: "message",
      message: {
        role: "toolResult",
        toolCallId: call,
        toolName: "bash",
        isError: false,
        timestamp: time,
        content: [{ type: "text", text: words(60, step) }],
      },
    });
    if (step % 3 === 0) {
      card("envoy-message", words(120, step), {
        dispatchMessageId: `msg-${step}`,
        event_id: `evt-${step}`,
        sender: "person@example.com",
        kind: "send",
        text: words(120, step),
      });
      if (step % 2 === 0) {
        put({
          type: "custom",
          customType: MESSAGE_TAKEN_ENTRY,
          data: { session_id: session, message_id: `msg-${step}` },
        });
      }
    }
    if (step % 25 === 0)
      card("envoy-message", words(80, step), { ...LOCAL_ENVOY_NOTICE, from: words(80, step) });
    if (step % 4 === 0) {
      card("async-result", words(200, step), {
        jobs: [{ id: `bg_${step}`, type: "bash", status: "completed" }],
        output: words(400, step),
      });
    }
    if (step % 48 === 0) {
      put({
        type: "custom",
        customType: ANSWERS_SENT_ENTRY,
        data: {
          after: `toolResult@${time}#${call}`,
          blocks: [sessionAnswersFailureLine("Dispatch did not answer"), words(300, step)],
        },
      });
    }
    if (step % 10 === 0) user(step, `typed-${prefix}${step}`);
    if (step % 20 === 5) {
      put({
        type: "custom_message",
        customType: "skill-prompt",
        attribution: "user",
        content: words(200, step),
        details: {
          name: "review",
          args: words(40, step),
          prompt: `/skill:review ${words(40, step)}`,
        },
        display: true,
        tag: `skill-${prefix}${step}`,
      });
    }
    if (step % 50 === 0) {
      put({
        type: "compaction",
        summary: words(200, step),
        firstKeptEntryId: entries[Math.max(0, entries.length - 30)]?.id,
        tokensBefore: 180_000,
      });
    }
  }
  put({
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { turnId: "turn-1", messageIds: [`typed-${prefix}${steps}`, "msg-x"] },
  });
  return entries;
}

export function readsSince(before: Reads, after: Reads): Map<string, number> {
  const added = new Map<string, number>();
  for (const [key, count] of after) {
    const more = count - (before.get(key) ?? 0);
    if (more > 0) added.set(key, more);
  }
  return added;
}
