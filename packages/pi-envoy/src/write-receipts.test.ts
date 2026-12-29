import { describe, expect, test } from "bun:test";
import { DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { MESSAGE_TAKEN_ENTRY } from "./untaken-messages";
import {
  heldPostRows,
  RECEIPT_RETRY_FIRST_MS,
  WRITE_RECEIPT_ENTRY,
  type WriteReceiptMark,
  WriteReceipts,
} from "./write-receipts";

const SESSION = "ses_one";
const POST = "post-1";

const promise = (post = POST, session = SESSION) => ({
  type: "custom",
  customType: WRITE_RECEIPT_ENTRY,
  data: { session_id: session, comment_id: post, attempt: 1, state: "promised" },
});
const open = (post: string) =>
  ({ session_id: SESSION, comment_id: post, attempt: 1, state: "promised" }) as const;
const taggedRow = (tag = POST) => ({
  type: "message",
  id: `row-${tag}`,
  message: { role: "user", content: "hello", timestamp: 7, tag },
});
const textRow = (timestamp: number) => ({
  type: "message",
  id: `row-${timestamp}`,
  message: { role: "user", content: "hello", timestamp },
});
const take = (post: string, timestamp: number) => ({
  type: "custom",
  customType: MESSAGE_TAKEN_ENTRY,
  data: { message_id: post, message_key: `user@${timestamp}` },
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

describe("a direct post's write receipt", () => {
  test("goes only once the session's store confirms the row, after ensureOnDisk", async () => {
    const disk = Promise.withResolvers<void>();
    const store = Promise.withResolvers<void>();
    const { calls, entries, receipts, record, sent, marks } = rig({
      ensureOnDisk: () => disk.promise,
      flush: () => store.promise,
    });
    receipts.promised(SESSION, POST, 1);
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
    expect(sent.map((mark) => mark.comment_id)).toEqual([POST]);
    expect(marks.map((mark) => mark.state)).toEqual(["promised", "sent"]);
  });

  test("does not go when the store refuses the write, and flush does not reject", async () => {
    const { receipts, entries, record, sent, warnings, marks } = rig({
      flush: async () => {
        throw new Error("the store refused the write");
      },
    });
    receipts.promised(SESSION, POST, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
    expect(marks.map((mark) => mark.state)).toEqual(["promised"]);
    expect(warnings).toEqual([
      "envoy: Send write receipts could not be checked; they are checked again at the session's next message",
    ]);
  });

  test("does not go for a row the failed write took back out of the session", async () => {
    const { receipts, entries, record, sent } = rig({
      flush: async () => {
        entries.pop();
      },
    });
    receipts.promised(SESSION, POST, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
  });

  test("does not go from a session with no file, and asks nothing of storage", async () => {
    const { calls, receipts, entries, record, sent } = rig({ sessionFile: undefined });
    receipts.promised(SESSION, POST, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
    expect(calls).toEqual({ ensureOnDisk: 0, flush: 0 });
  });

  test("does not go from a host that cannot confirm what its store holds", async () => {
    const { receipts, entries, record, sent } = rig({ flush: null });
    receipts.promised(SESSION, POST, 1);
    entries.push(taggedRow());
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
  });

  test("goes only while the session that took the post is the one served", async () => {
    let served = "ses_two";
    const { calls, receipts, entries, record, sent } = rig({ session: () => served });
    receipts.promised(SESSION, POST, 1);
    entries.push(taggedRow());
    await receipts.flush("ses_two", record);
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
    expect(calls).toEqual({ ensureOnDisk: 0, flush: 0 });
    served = SESSION;
    await receipts.flush(SESSION, record);
    expect(sent.map((mark) => mark.session_id)).toEqual([SESSION]);
  });

  test("does not go when the session changes while its store confirms the row", async () => {
    let served = SESSION;
    const store = Promise.withResolvers<void>();
    const { receipts, entries, record, sent } = rig({
      session: () => served,
      flush: () => store.promise,
    });
    receipts.promised(SESSION, POST, 1);
    entries.push(taggedRow());
    const flushing = receipts.flush(SESSION, record);
    await settle();
    served = "ses_two";
    store.resolve();
    await flushing;
    expect(sent).toEqual([]);
  });

  for (const code of [
    "WRITE_RECEIPT_UNACCEPTED",
    "ACCEPT_FORBIDDEN",
    "DELIVERY_NOT_FOUND",
    "COMMENT_NOT_FOUND",
  ]) {
    test(`a refusal that cannot change, ${code}, is recorded dropped and not sent again`, async () => {
      const { receipts, entries, record, sent, marks, timers } = rig({
        send: async () => {
          throw new DispatchServiceError(code, 409, "refused");
        },
      });
      receipts.promised(SESSION, POST, 1);
      entries.push(taggedRow());
      await receipts.flush(SESSION, record);
      await receipts.flush(SESSION, record);
      expect(sent).toHaveLength(1);
      expect(marks.map((mark) => mark.state)).toEqual(["promised", "dropped"]);
      expect(timers).toEqual([]);
    });
  }

  test("any other failure is sent again later, after a longer wait each time, with one warning", async () => {
    const { clock, receipts, entries, record, sent, timers, warnings, marks } = rig({
      send: async (_mark, count) => {
        if (count < 3) throw new DispatchServiceError("STATE_INVALID", 400, "unknown state");
      },
    });
    receipts.promised(SESSION, POST, 1);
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
    receipts.unasked(SESSION, POST, 1);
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
    receipts.promised(SESSION, POST, 1);
    receipts.unasked(SESSION, POST, 1);
    expect(marks).toHaveLength(1);
  });

  test("a skill row the host tagged with the post counts as its row", async () => {
    const { receipts, entries, record, sent } = rig();
    receipts.unasked(SESSION, POST, 1);
    entries.push({
      type: "custom_message",
      customType: "skill-prompt",
      content: "x",
      tag: POST,
    });
    await receipts.flush(SESSION, record);
    expect(sent).toHaveLength(1);
  });

  test("two takes of one key and one row credit no post, and two rows credit both", () => {
    const entries = [promise("post-a"), promise("post-b"), take("post-a", 9), take("post-b", 9)];
    expect(heldPostRows([...entries, textRow(9)], [open("post-a"), open("post-b")])).toEqual(
      new Set()
    );
    expect(
      heldPostRows([...entries, textRow(9), textRow(9)], [open("post-a"), open("post-b")])
    ).toEqual(new Set(["post-a", "post-b"]));
  });

  test("a row that cannot be told apart credits neither take, on a later check either", async () => {
    const { receipts, record, sent } = rig({
      entries: [take("post-a", 9), take("post-b", 9), textRow(9)],
    });
    receipts.promised(SESSION, "post-a", 1);
    receipts.promised(SESSION, "post-b", 1);
    await receipts.flush(SESSION, record);
    await receipts.flush(SESSION, record);
    expect(sent).toEqual([]);
  });

  test("a row written while the store writes waits for the next check", async () => {
    const entries: unknown[] = [taggedRow("post-a")];
    const { receipts, record, sent } = rig({
      entries,
      flush: async () => {
        entries.push(taggedRow("post-b"));
      },
    });
    receipts.promised(SESSION, "post-a", 1);
    receipts.promised(SESSION, "post-b", 1);
    await receipts.flush(SESSION, record);
    expect(sent.map((mark) => mark.comment_id)).toEqual(["post-a"]);
    await receipts.flush(SESSION, record);
    expect(sent.map((mark) => mark.comment_id)).toEqual(["post-a", "post-b"]);
  });

  test("a post whose row arrives during another's write is sent by the check that follows", async () => {
    const store = Promise.withResolvers<void>();
    const entries: unknown[] = [taggedRow("post-a")];
    const { receipts, record, sent } = rig({ entries, flush: () => store.promise });
    receipts.promised(SESSION, "post-a", 1);
    receipts.promised(SESSION, "post-b", 1);
    const writing = receipts.flush(SESSION, record);
    await settle();
    entries.push(taggedRow("post-b"));
    const second = receipts.flush(SESSION, record);
    store.resolve();
    await Promise.all([writing, second]);
    expect([...sent.map((mark) => mark.comment_id)].sort()).toEqual(["post-a", "post-b"]);
  });

  test("a take whose own row is tagged, or a take repeated, uses up no other take's row", () => {
    const marks = [open("post-a"), open("post-b")];
    const ownRowTagged = {
      type: "message",
      message: { role: "user", content: "hello", timestamp: 9, tag: "post-a" },
    };
    expect(
      heldPostRows([take("post-a", 9), take("post-b", 9), ownRowTagged, textRow(9)], marks)
    ).toEqual(new Set(["post-a", "post-b"]));
    expect(
      heldPostRows(
        [take("post-a", 9), take("post-a", 9), take("post-b", 9), textRow(9), textRow(9)],
        marks
      )
    ).toEqual(new Set(["post-a", "post-b"]));
  });

  test("a row tagged for another post does not credit a take of the same key", () => {
    const other = { type: "message", message: { role: "user", timestamp: 9, tag: "post-b" } };
    expect(heldPostRows([promise("post-a"), take("post-a", 9), other], [open("post-a")]).size).toBe(
      0
    );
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
    expect(heldPostRows([promise(), ...others, taggedRow()], [open(POST)]).size).toBe(1);
    expect(read).toBe(0);
  });

  test("a row written before its receipt was noted still counts", async () => {
    const { receipts, entries, record, sent } = rig();
    entries.push(taggedRow());
    receipts.unasked(SESSION, POST, 1);
    await receipts.flush(SESSION, record);
    expect(sent).toHaveLength(1);
  });

  test("a failure reading the session does not reject", async () => {
    const { receipts, record, warnings } = rig();
    receipts.promised(SESSION, POST, 1);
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
        promise("post-a"),
        promise("post-b"),
        {
          type: "custom",
          customType: WRITE_RECEIPT_ENTRY,
          data: { session_id: SESSION, comment_id: "post-b", attempt: 1, state: "dropped" },
        },
        taggedRow("post-a"),
        taggedRow("post-b"),
      ],
      SESSION
    );
    const restored = {
      ...record,
      getEntries: () => [
        promise("post-a"),
        promise("post-b"),
        taggedRow("post-a"),
        taggedRow("post-b"),
      ],
    };
    await receipts.flush(SESSION, restored);
    expect(sent.map((mark) => mark.comment_id)).toEqual(["post-a"]);
  });

  test("a restart reopens only its own session's promises", async () => {
    const { receipts, record, sent } = rig();
    const entries = [promise(POST, "ses_two"), taggedRow()];
    receipts.restore(entries, SESSION);
    await receipts.flush(SESSION, { ...record, getEntries: () => entries });
    expect(sent).toEqual([]);
  });
});
