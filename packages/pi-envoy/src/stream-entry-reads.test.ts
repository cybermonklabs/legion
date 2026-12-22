import { expect, test } from "bun:test";
import { agentStreamFramesSubject } from "@legion/contracts";
import { sessionAnswersFailureLine } from "@legion/envoy-client/session-answers";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { liveContext } from "@legion/pi-shared/delivery-pictures";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import { until } from "@legion/test-fixtures/wait";
import { writtenCardIdentity } from "./missed-messages";
import { ANSWERS_SENT_ENTRY } from "./session-answers-context";
import { STOP_WITHDRAWN_ENTRY, withdrawnMessages } from "./stop-withdrawn";
import { transcriptMessages } from "./transcript-messages";
import { MESSAGE_TAKEN_ENTRY, sessionTakes } from "./untaken-messages";

// The pinned Oh My Pi keeps an older entry's fields behind accessors that read its stored record
// back and parse it on each access (`convertToColdEntry`, `session/cold-entries.ts` at the release
// `.omp-pin` names): a message keeps its role and the small fields below as data, an entry its tree
// fields and each small value, and a core custom entry (`tool_execution_start`) only its tree
// fields and type.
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

/** A field of an entry, or of its message, that names it rather than holding a body. */
const IDENTITY_FIELDS = new Set(["tag", "details", "data"]);

const SESSION = "ses_reads";
const SUBJECT = agentStreamFramesSubject(SESSION);

/** Each accessor read of an entry's stored record, by `<entry id> <field>`. */
type Reads = Map<string, number>;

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

/** `entry` as the pinned Oh My Pi holds an older entry it made cold. */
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

/** A stored session of `steps` tool steps in the owner proxy's shape: a reply and a result each,
 *  Envoy cards with take records, the plugin's own notices, background-job cards, answers
 *  messages, typed turns, compactions and a Stop's withdrawal. */
function storedSession(steps: number, reads: Reads, prefix: string): Record<string, unknown>[] {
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
          data: { session_id: SESSION, message_id: `msg-${step}` },
        });
      }
    }
    // The plugin's own notice names no event or message: a digest of its words keys it.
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

/** The reads since `before`, by field, for the entries `after` grew past it. */
function readsSince(before: Reads, after: Reads): Map<string, number> {
  const added = new Map<string, number>();
  for (const [key, count] of after) {
    const more = count - (before.get(key) ?? 0);
    if (more > 0) added.set(key, more);
  }
  return added;
}

// pi-envoy's own readers and pi-shared's agent stream walk a long session's whole branch on paths
// that run per model request, per first watch, per history page and per branch move. Each reads
// what names an entry (a typed turn's tag, a card's details, an event's data) once per process,
// and a body only for a row that goes on the wire: the walks drive pi-envoy's projection of the
// transcript and pi-shared's `AgentStreamPublisher` themselves, over entries whose cold fields
// count their reads, since a projection that wraps each entry anew on each walk would defeat a
// memo keyed by the wrapper.
test("each path that walks a long session reads an entry's name at most once per process, and bodies only for the rows it sends", async () => {
  const reads: Reads = new Map();
  const branch = storedSession(400, reads, "e");
  const project = (entries: readonly unknown[]) => transcriptMessages(entries, entries).messages;
  const named = (key: string) => IDENTITY_FIELDS.has(key.split(" ")[1] ?? "");

  // Two model requests: the takes, the Stop's withdrawals and each card's identity for its age.
  for (let request = 0; request < 2; request++) {
    expect(sessionTakes(branch, SESSION).taken.has("msg-6")).toBe(true);
    expect([...withdrawnMessages(branch)]).toEqual(["typed-e400", "msg-x"]);
    for (const entry of branch) writtenCardIdentity(entry);
  }

  // The session is taken up: its live context after the last cut is restored, and the first
  // watch reads the whole branch.
  const ring = new AgentStreamPublisher({
    journalOrder: true,
    now: (() => {
      let now = 1_800_000_000_000;
      return () => (now += 1);
    })(),
    publish: () => undefined,
  });
  const takeUp = (entries: readonly unknown[], conversation: string, replace: boolean) => {
    ring.setConversation(SUBJECT, conversation, replace);
    ring.attachHistory(
      SESSION,
      {
        read: () => ({
          messages: project(entries),
          withMessageBodies: (use) => use(async (message) => message),
        }),
      },
      () => true
    );
    ring.restore(transcriptMessages(entries, liveContext(entries)).messages, undefined, () =>
      project(entries)
    );
  };
  takeUp(branch, `session:${SESSION}`, false);
  const beforeArm = new Map(reads);
  ring.noteViewer();
  await until("the first watch arms the ring", () => ring.watched);
  // The first watch reads the names the requests did not, once, and sends the ring, which the
  // restore read, so it reads no body.
  const armed = [...readsSince(beforeArm, reads).keys()];
  expect(armed.filter((key) => !named(key) || beforeArm.has(key))).toEqual([]);

  // Two history pages, each reading only the bodies of the rows it sends.
  let cursor = ring.replay(SESSION).earlier;
  for (let page = 0; page < 2; page++) {
    const before = new Map(reads);
    const read = await ring.history(SESSION, String(cursor));
    const frames = read?.frames.length ?? 0;
    expect(frames).toBeGreaterThan(0);
    const added = readsSince(before, reads);
    expect([...added.keys()].filter(named)).toEqual([]);
    expect(added.size).toBeLessThanOrEqual(frames);
    cursor = read?.earlier;
  }

  // A branch move (`/tree`): the older entries are the same objects, the newest few are new.
  const moved = [...branch.slice(0, -6), ...storedSession(2, reads, "n").slice(-4)];
  ring.resetConversation();
  ring.replaceConversation(SUBJECT, undefined, undefined, false);
  takeUp(moved, "branch:moved", true);
  await until("the watch arms the moved branch", () => ring.watched);
  expect(
    (await ring.history(SESSION, String(ring.replay(SESSION).earlier)))?.frames.length
  ).toBeGreaterThan(0);

  // A row a restore keeps in the ring is copied whole there (`detached`), as the ring sends it:
  // each of the two restores may read such a row's fields once more.
  const kept = new Set(
    [...liveContext(branch), ...liveContext(moved)].map((entry) => (entry as { id: string }).id)
  );
  const again = [...reads].filter(([key, count]) => {
    const id = key.split(" ")[0] ?? "";
    return named(key) && count > (kept.has(id) ? 3 : 1);
  });
  expect(again).toEqual([]);
});
