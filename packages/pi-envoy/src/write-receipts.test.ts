import { describe, expect, test } from "bun:test";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import type { SessionContext, UserInputResult } from "@legion/pi-shared/pi-types";
import { WRITE_RECEIPT_ENTRY, type WritePromise } from "@legion/pi-shared/write-receipts";
import { ompWriteReceipts, writtenRows } from "./write-receipts";

const SESSION = "ses_a";
const POST = "comment-1";

const owed = (...attempts: number[]): WritePromise[] =>
  attempts.map((attempt) => ({ sessionId: SESSION, commentId: POST, attempt }));

const row = (message: Record<string, unknown> = {}) => ({
  type: "message",
  message: { role: "user", content: "fix it", tag: POST, ...message },
});

const mark = (attempt: number, state: "promised" | "ended", sessionId = SESSION) => ({
  type: "custom",
  customType: WRITE_RECEIPT_ENTRY,
  data: { session_id: sessionId, comment_id: POST, attempt, state },
});

describe("the rows that answer a promise", () => {
  test("a tagged user row answers the lowest owed attempt, one attempt a row", () => {
    expect(writtenRows([row()], SESSION, owed(1, 2))).toEqual(owed(1));
    expect(writtenRows([row(), row()], SESSION, owed(1, 2))).toEqual(owed(1, 2));
  });

  test("an attempt whose receipt ended has used up a row", () => {
    expect(writtenRows([row(), mark(1, "ended")], SESSION, owed(2))).toEqual([]);
    expect(writtenRows([row(), mark(1, "ended"), row()], SESSION, owed(2))).toEqual(owed(2));
    expect(writtenRows([row(), mark(1, "ended", "ses_b")], SESSION, owed(2))).toEqual(owed(2));
  });

  test("a row without the post's tag, the agent's row and a card answer nothing", () => {
    const entries = [
      row({ tag: undefined }),
      row({ tag: "comment-2" }),
      row({ role: "assistant" }),
      { type: "custom_message", customType: "envoy-message", tag: POST },
    ];
    expect(writtenRows(entries, SESSION, owed(1))).toEqual([]);
  });
});

function omp(
  options: {
    readonly entries?: unknown[];
    readonly sendUserInput?: false;
    readonly sessionFile?: false;
    readonly confirms?: false;
    readonly flush?: (entries: unknown[]) => Promise<void>;
  } = {}
) {
  const entries = options.entries ?? [];
  const sent: unknown[] = [];
  const warnings: string[] = [];
  const opened = { session: SESSION };
  const manager: SessionContext["sessionManager"] = {
    getSessionId: () => opened.session,
    getSessionFile: () => (options.sessionFile === false ? undefined : "/sessions/ses_a.jsonl"),
    ensureOnDisk: async () => undefined,
    getEntries: () => entries,
    ...(options.confirms !== false && {
      flushSyncThenConfirm: () => options.flush?.(entries) ?? Promise.resolve(),
    }),
  };
  const client = {
    recordCommentWritten: async (id: string, attempt: number, input: object) => {
      sent.push({ id, attempt, ...input });
      return {};
    },
  } as unknown as DispatchClient;
  const receipts = ompWriteReceipts({
    pi: {
      appendEntry: (customType, data) => entries.push({ type: "custom", customType, data }),
      ...(options.sendUserInput !== false && {
        sendUserInput: async (): Promise<UserInputResult> => ({ handled: "prompt" }),
      }),
    },
    manager: () => manager,
    dispatch: async () => client,
    isCommand: (body) => body.startsWith("/"),
    warn: (text) => warnings.push(text),
  });
  const promise = (attempt = 1) => {
    const ledger = receipts.promises(SESSION, "fix it");
    if (ledger === undefined) throw new Error("the session made no promise");
    ledger.promise({ sessionId: SESSION, commentId: POST, attempt });
  };
  return { entries, opened, promise, receipts, sent, warnings };
}

const SENT = { id: POST, attempt: 1, actor: { id: SESSION, kind: "session" } };

describe("Oh My Pi's write receipts", () => {
  test.each([
    ["a host that cannot type a person's input", { sendUserInput: false }, "fix it", SESSION],
    ["a session without a file", { sessionFile: false }, "fix it", SESSION],
    ["a host that cannot confirm a save", { confirms: false }, "fix it", SESSION],
    ["a post shaped like a command", {}, "/work/src is broken", SESSION],
    ["a take for another session", {}, "fix it", "ses_b"],
  ] as const)("%s asks for no receipt", (_what, host, body, session) => {
    expect(omp(host).receipts.promises(session, body)).toBeUndefined();
  });

  test("a row the store confirms sends the receipt once", async () => {
    const { entries, promise, receipts, sent } = omp();
    promise();
    await receipts.check();
    await receipts.ledger.idle();
    expect(sent).toEqual([]);

    entries.push(row());
    await receipts.check();
    await receipts.ledger.idle();
    expect(sent).toEqual([SENT]);
    expect(entries.at(-1)).toEqual(mark(1, "ended"));

    await receipts.check();
    await receipts.ledger.idle();
    expect(sent).toEqual([SENT]);
  });

  test("a row the host drops while its store saves sends nothing", async () => {
    const held = row();
    let drops = true;
    const { entries, promise, receipts, sent } = omp({
      flush: async (list) => {
        if (drops && list.includes(held)) list.splice(list.indexOf(held), 1);
      },
    });
    promise();
    entries.push(held);
    await receipts.check();
    await receipts.ledger.idle();
    expect(sent).toEqual([]);
    expect(receipts.ledger.owed(SESSION)).toEqual(owed(1));

    drops = false;
    entries.push(row());
    await receipts.check();
    await receipts.ledger.idle();
    expect(sent).toEqual([SENT]);
  });

  test("a session left while its store saves sends nothing", async () => {
    const state: { opened?: { session: string } } = {};
    const { entries, opened, promise, receipts, sent } = omp({
      flush: async () => {
        if (state.opened !== undefined) state.opened.session = "ses_b";
      },
    });
    state.opened = opened;
    promise();
    entries.push(row());
    await receipts.check();
    await receipts.ledger.idle();
    expect(sent).toEqual([]);
  });

  test("a save that fails sends nothing, warns, and the next check sends", async () => {
    let fails = true;
    const { entries, promise, receipts, sent, warnings } = omp({
      flush: async () => {
        if (fails) throw new Error("the disk is full");
      },
    });
    promise();
    entries.push(row());
    await receipts.check();
    await receipts.ledger.idle();
    expect(sent).toEqual([]);
    expect(warnings).toEqual([expect.stringContaining("the disk is full")]);

    fails = false;
    await receipts.check();
    await receipts.ledger.idle();
    expect(sent).toEqual([SENT]);
  });

  test.each([
    ["a kept promise whose row the file holds is sent", [mark(1, "promised"), row()], [SENT]],
    ["a kept promise whose row the file lacks is not sent", [mark(1, "promised")], []],
    ["an ended promise is not sent", [mark(1, "promised"), row(), mark(1, "ended")], []],
    ["another session's promise is not sent", [mark(1, "promised", "ses_b"), row()], []],
  ] as const)("a process that opens the file again: %s", async (_what, file, expected) => {
    const { receipts, sent } = omp({ entries: [...file] });
    await receipts.serve();
    await receipts.ledger.idle();
    expect(sent).toEqual([...expected]);
  });

  test("a process that left the session sends nothing for it; the next to serve it does", async () => {
    const first = omp();
    first.promise();
    await first.receipts.ledger.idle();
    first.opened.session = "ses_b";
    first.entries.push(row());
    await first.receipts.check();
    await first.receipts.ledger.idle();
    expect(first.sent).toEqual([]);

    const second = omp({ entries: first.entries });
    await second.receipts.serve();
    await second.receipts.ledger.idle();
    expect(second.sent).toEqual([SENT]);
    await first.receipts.check();
    await first.receipts.ledger.idle();
    expect(first.sent).toEqual([]);
  });
});
