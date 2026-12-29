import { describe, expect, test } from "bun:test";
import { DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { MESSAGE_TAKEN_ENTRY } from "./untaken-messages";
import {
  heldMessageRows,
  RECEIPT_RETRY_FIRST_MS,
  WRITE_RECEIPT_ENTRY,
  type WriteReceiptMark,
  WriteReceipts,
} from "./write-receipts";

const SESSION = "ses_one";
const MESSAGE = "msg-1";

const promise = (message = MESSAGE, session = SESSION) => ({
  type: "custom",
  customType: WRITE_RECEIPT_ENTRY,
  data: { session_id: session, message_id: message, attempt: 1, state: "promised" },
});
const taggedRow = (tag = MESSAGE) => ({
  type: "message",
  id: `row-${tag}`,
  message: { role: "user", content: "hello", timestamp: 7, tag },
});
const textRow = (timestamp: number) => ({
  type: "message",
  id: `row-${timestamp}`,
  message: { role: "user", content: "hello", timestamp },
});
const take = (message: string, timestamp: number) => ({
  type: "custom",
  customType: MESSAGE_TAKEN_ENTRY,
  data: { message_id: message, message_key: `user@${timestamp}` },
});

function rig(
  options: {
    readonly entries?: unknown[];
    readonly sessionFile?: string | undefined;
    readonly ensureOnDisk?: () => Promise<void>;
    readonly flush?: (() => Promise<void>) | null;
    readonly send?: (mark: WriteReceiptMark, count: number) => Promise<void>;
    readonly session?: () => string;
  } = {}
) {
  const entries = options.entries ?? [];
  const sent: WriteReceiptMark[] = [];
  const marks: WriteReceiptMark[] = [];
  const warnings: string[] = [];
  const timers: { readonly run: () => void; readonly delayMs: number }[] = [];
  const clock = { now: 1_000 };
  const calls = { ensureOnDisk: 0, flush: 0 };
  const receipts = new WriteReceipts({
    record: (mark) => {
      marks.push(mark);
      entries.push({ type: "custom", customType: WRITE_RECEIPT_ENTRY, data: mark });
    },
    send: async (mark) => {
      sent.push(mark);
      await options.send?.(mark, sent.length);
    },
    warn: (text) => warnings.push(text),
    later: (run, delayMs) => timers.push({ run, delayMs }),
    now: () => clock.now,
  });
  const record = {
    getSessionId: options.session ?? (() => SESSION),
    getSessionFile: () =>
      "sessionFile" in options ? options.sessionFile : "/sessions/ses_one.jsonl",
    getEntries: () => [...entries],
    ensureOnDisk: async () => {
      calls.ensureOnDisk += 1;
      await options.ensureOnDisk?.();
    },
    ...(options.flush !== null && {
      flush: async () => {
        calls.flush += 1;
        await options.flush?.();
      },
    }),
  };
  return { calls, clock, entries, marks, receipts, record, sent, timers, warnings };
}

const settle = async () => {
  for (let turn = 0; turn < 5; turn++) await Promise.resolve();
};

describe("a Send's write receipt", () => {
  test("goes only once the session's store confirms the row, after ensureOnDisk", async () => {
    const disk = Promise.withResolvers<void>();
    const store = Promise.withResolvers<void>();
    const { calls, entries, receipts, record, sent, marks } = rig({
      ensureOnDisk: () => disk.promise,
      flush: () => store.promise,
    });
    receipts.promised(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    const flushing = receipts.flush(SESSION, record);
    await settle();
    expect(calls).toEqual({ ensureOnDisk: 1, flush: 0 });
    disk.resolve();
    await settle();
    expect(calls.flush).toBe(1);
    expect(sent).toEqual([]);
    store.resolve();
    await flushing;
    expect(sent.map((mark) => mark.message_id)).toEqual([MESSAGE]);
    expect(marks.map((mark) => mark.state)).toEqual(["promised", "sent"]);
  });

  test("does not go when the store refuses the write, and flush does not reject", async () => {
    const { receipts, entries, record, sent, warnings, marks } = rig({
      flush: async () => {
        throw new Error("the store refused the write");
      },
    });
    receipts.promised(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
    expect(marks.map((mark) => mark.state)).toEqual(["promised"]);
    expect(warnings).toHaveLength(1);
  });

  test("does not go for a row the failed write took back out of the session", async () => {
    const { receipts, entries, record, sent } = rig({
      flush: async () => {
        entries.pop();
      },
    });
    receipts.promised(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
  });

  test("does not go from a session with no file, and asks nothing of storage", async () => {
    const { calls, receipts, entries, record, sent } = rig({ sessionFile: undefined });
    receipts.promised(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
    expect(calls).toEqual({ ensureOnDisk: 0, flush: 0 });
  });

  test("does not go from a host that cannot confirm what its store holds", async () => {
    const { receipts, entries, record, sent } = rig({ flush: null });
    receipts.promised(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
  });

  test("goes only while its own session is the one served", async () => {
    let open = "ses_two";
    const { calls, receipts, entries, record, sent } = rig({ session: () => open });
    receipts.promised(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    await receipts.flush("ses_two", record);
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
    expect(calls).toEqual({ ensureOnDisk: 0, flush: 0 });
    open = SESSION;
    await receipts.flush(SESSION, record);
    expect(sent.map((mark) => mark.session_id)).toEqual([SESSION]);
  });

  test("does not go when the session changes while its store confirms the row", async () => {
    let open = SESSION;
    const store = Promise.withResolvers<void>();
    const { receipts, entries, record, sent } = rig({
      session: () => open,
      flush: () => store.promise,
    });
    receipts.promised(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    const flushing = receipts.flush(SESSION, record);
    await settle();
    open = "ses_two";
    store.resolve();
    await flushing;
    expect(sent).toEqual([]);
  });

  test("a refusal that cannot change is not sent again", async () => {
    const { receipts, entries, record, sent, marks, timers } = rig({
      send: async () => {
        throw new DispatchServiceError("DELIVERY_NOT_FOUND", 404, "no attempt 1");
      },
    });
    receipts.promised(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    await receipts.flush(SESSION, record);
    expect(sent).toHaveLength(1);
    expect(marks.map((mark) => mark.state)).toEqual(["promised", "dropped"]);
    expect(timers).toEqual([]);
  });

  test("any other failure is sent again later, after a longer wait each time, with one warning", async () => {
    const { clock, receipts, entries, record, sent, timers, warnings, marks } = rig({
      send: async (_mark, count) => {
        if (count < 3) throw new DispatchServiceError("STATE_INVALID", 400, "unknown state");
      },
    });
    receipts.promised(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(timers.map((timer) => timer.delayMs)).toEqual([RECEIPT_RETRY_FIRST_MS]);
    await receipts.flush(SESSION, record);
    expect(sent).toHaveLength(1);

    clock.now += RECEIPT_RETRY_FIRST_MS;
    timers[0]?.run();
    await settle();
    await receipts.flush(SESSION, record);
    expect(sent).toHaveLength(2);
    expect(timers.map((timer) => timer.delayMs)).toEqual([
      RECEIPT_RETRY_FIRST_MS,
      2 * RECEIPT_RETRY_FIRST_MS,
    ]);

    clock.now += 2 * RECEIPT_RETRY_FIRST_MS;
    await receipts.flush(SESSION, record);
    expect(sent).toHaveLength(3);
    expect(warnings).toHaveLength(1);
    expect(marks.map((mark) => mark.state)).toEqual(["promised", "sent"]);
  });

  test("a receipt Dispatch did not ask for is dropped by a server that predates receipts", async () => {
    const { receipts, entries, record, sent, marks } = rig({
      send: async () => {
        throw new DispatchServiceError("STATE_INVALID", 400, "unknown state");
      },
    });
    receipts.unasked(SESSION, MESSAGE, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(sent).toHaveLength(1);
    expect(marks.map((mark) => [mark.state, mark.unasked])).toEqual([
      ["promised", true],
      ["dropped", true],
    ]);
  });

  test("an asked receipt is not asked again", () => {
    const { receipts, marks } = rig();
    receipts.promised(SESSION, MESSAGE, 1);
    receipts.unasked(SESSION, MESSAGE, 1);
    expect(marks).toHaveLength(1);
  });

  test("a skill row the host tagged with the Send counts as its row", async () => {
    const { receipts, entries, record, sent } = rig();
    receipts.unasked(SESSION, MESSAGE, 1);
    entries.push({
      type: "custom_message",
      customType: "skill-prompt",
      content: "x",
      tag: MESSAGE,
    });
    await receipts.flush(SESSION, record);
    expect(sent).toHaveLength(1);
  });

  test("one untagged row credits one message, however many takes share its key", () => {
    const marks = ["msg-a", "msg-b"].map(
      (message) =>
        ({ session_id: SESSION, message_id: message, attempt: 1, state: "promised" }) as const
    );
    const held = heldMessageRows(
      [promise("msg-a"), promise("msg-b"), take("msg-a", 9), take("msg-b", 9), textRow(9)],
      marks
    );
    expect(held.size).toBe(1);
  });

  test("a row one take used up credits no later take of its key, on a later check either", async () => {
    const { receipts, record, sent } = rig({
      entries: [take("msg-a", 9), take("msg-b", 9), textRow(9)],
    });
    receipts.promised(SESSION, "msg-a", 1);
    receipts.promised(SESSION, "msg-b", 1);
    await receipts.flush(SESSION, record);
    await receipts.flush(SESSION, record);
    expect(sent.map((mark) => mark.message_id)).toEqual(["msg-a"]);
  });

  test("a take whose own row is tagged, or a take repeated, uses up no other take's row", () => {
    const marks = ["msg-a", "msg-b"].map(
      (message) =>
        ({ session_id: SESSION, message_id: message, attempt: 1, state: "promised" }) as const
    );
    const ownRowTagged = {
      type: "message",
      message: { role: "user", content: "hello", timestamp: 9, tag: "msg-a" },
    };
    expect(
      heldMessageRows([take("msg-a", 9), take("msg-b", 9), ownRowTagged, textRow(9)], marks)
    ).toEqual(new Set(["msg-a", "msg-b"]));
    expect(
      heldMessageRows(
        [take("msg-a", 9), take("msg-a", 9), take("msg-b", 9), textRow(9), textRow(9)],
        marks
      )
    ).toEqual(new Set(["msg-a", "msg-b"]));
  });

  test("a row tagged for another message does not credit a take of the same key", () => {
    const mark = {
      session_id: SESSION,
      message_id: "msg-a",
      attempt: 1,
      state: "promised",
    } as const;
    const other = { type: "message", message: { role: "user", timestamp: 9, tag: "msg-b" } };
    expect(heldMessageRows([promise("msg-a"), take("msg-a", 9), other], [mark]).size).toBe(0);
  });

  test("the row search parses no entry another extension wrote", () => {
    let read = 0;
    const others = Array.from({ length: 1_000 }, () => ({
      type: "custom",
      customType: "another-extension",
      get data() {
        read += 1;
        return {};
      },
    }));
    const mark = {
      session_id: SESSION,
      message_id: MESSAGE,
      attempt: 1,
      state: "promised",
    } as const;
    expect(heldMessageRows([promise(), ...others, taggedRow()], [mark]).size).toBe(1);
    expect(read).toBe(0);
  });

  test("a row written before its receipt was noted still counts", async () => {
    const { receipts, entries, record, sent } = rig();
    entries.push(taggedRow());
    receipts.unasked(SESSION, MESSAGE, 1);
    await receipts.flush(SESSION, record);
    expect(sent).toHaveLength(1);
  });

  test("a failure reading the session does not reject", async () => {
    const { receipts, record, warnings } = rig();
    receipts.promised(SESSION, MESSAGE, 1);
    const broken = {
      ...record,
      getEntries: () => {
        throw new Error("entries released");
      },
    };
    await receipts.flush(SESSION, broken);
    expect(warnings).toHaveLength(1);
  });

  test("a restart reopens promises and leaves settled ones closed", async () => {
    const { receipts, record, sent } = rig();
    receipts.restore(
      [
        promise("msg-a"),
        promise("msg-b"),
        {
          type: "custom",
          customType: WRITE_RECEIPT_ENTRY,
          data: { session_id: SESSION, message_id: "msg-b", attempt: 1, state: "dropped" },
        },
        taggedRow("msg-a"),
        taggedRow("msg-b"),
      ],
      SESSION
    );
    const restored = {
      ...record,
      getEntries: () => [
        promise("msg-a"),
        promise("msg-b"),
        taggedRow("msg-a"),
        taggedRow("msg-b"),
      ],
    };
    await receipts.flush(SESSION, restored);
    expect(sent.map((mark) => mark.message_id)).toEqual(["msg-a"]);
  });
});
