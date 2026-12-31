import { isRope } from "bun:jsc";
import { describe, expect, jest, spyOn, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { setImmediate } from "node:timers/promises";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import {
  COMMAND_RECEIPT_ENTRY,
  type CommandReceipt,
  olderCommandReceipts,
  startedReceipt,
} from "./dispatch-command-receipts";

const SESSION = "ses_receipts";

const entry = (data: CommandReceipt) => ({
  type: "custom",
  customType: COMMAND_RECEIPT_ENTRY,
  data,
});

const address = (messageId: string) => ({
  session_id: SESSION,
  message_id: messageId,
  attempt: 1,
});

describe("an older plugin's command receipts", () => {
  test("hold none of the receipts this build writes, however many commands the session ran", () => {
    const entries = Array.from({ length: 5_000 }, (_, index) =>
      entry(startedReceipt(address(`m-${index}`), index % 2 === 0 ? "shell" : "slash"))
    );

    expect(olderCommandReceipts(entries, SESSION).size).toBe(0);
  });

  test("keeps only the command kind and accept time from a pending legacy receipt", () => {
    const pending: CommandReceipt = {
      ...address("older"),
      state: "pending",
      body: "/review large arguments",
      mode: "steer",
      confirmed_at_ms: 1,
    };
    const entries = [
      entry(pending),
      entry({ ...address("refused"), state: "refuse", command_outcome: "not_sent" }),
      entry({ ...address("taken-over"), state: "spent" }),
      entry(startedReceipt(address("taken-over"), "slash")),
      entry(startedReceipt(address("own"), "shell")),
    ];

    const older = olderCommandReceipts(entries, SESSION);

    expect(older.size).toBe(2);
    expect(older.get(handledAttemptKey("refused", 1))?.state).toBe("refuse");
    expect(older.get(handledAttemptKey("taken-over", 1))).toBeUndefined();
    expect(older.get(handledAttemptKey("older", 1))).toEqual({
      ...address("older"),
      state: "pending",
      slash: true,
      confirmed_at_ms: 1,
    });
  });

  test("a retained legacy receipt owns the short strings it read from a cold item", () => {
    const backing = randomBytes(64 * 1024).toString("hex");
    const id = backing.slice(0, 512);
    expect(isRope(id)).toBe(true);
    const older = olderCommandReceipts([entry({ ...address(id), state: "answered" })], SESSION);

    const receipt = older.get(`${id}#1`);
    if (receipt === undefined) throw new Error("the synthetic receipt was lost");
    expect(isRope(receipt.message_id)).toBe(false);
    expect(receipt.message_id).toBe(id);
  });

  test("restores a legacy receipt inside the window and drops it at the exact cutoff", () => {
    const at = Date.UTC(2026, 11, 30, 12);
    const receipt = (id: string, age: number) => ({
      ...entry({ ...address(id), state: "answered" }),
      timestamp: new Date(at - age).toISOString(),
    });
    const elapsed = spyOn(performance, "now").mockReturnValue(0);
    try {
      const older = olderCommandReceipts(
        [
          receipt("recent", DELIVERY_DUPLICATE_WINDOW_MS - 1),
          receipt("expired", DELIVERY_DUPLICATE_WINDOW_MS),
        ],
        SESSION,
        at
      );

      expect(older.get(handledAttemptKey("recent", 1))?.state).toBe("answered");
      expect(older.get(handledAttemptKey("expired", 1))).toBeUndefined();
      elapsed.mockReturnValue(1);
      expect(older.get(handledAttemptKey("recent", 1))).toBeUndefined();
    } finally {
      elapsed.mockRestore();
    }
  });

  test("lets a legacy receipt go when its window ends, though no command looks it up", async () => {
    const at = Date.UTC(2026, 11, 30, 12);
    const receipt = (id: string, age: number) => ({
      ...entry({ ...address(id), state: "answered" }),
      timestamp: new Date(at - age).toISOString(),
    });
    jest.useFakeTimers();
    try {
      const older = olderCommandReceipts([receipt("older", 2), receipt("newer", 1)], SESSION, at);
      const held = (id: string) => {
        const kept = older.get(handledAttemptKey(id, 1));
        if (kept === undefined) throw new Error(`no receipt ${id}`);
        return new WeakRef(kept);
      };
      const [first, second] = [held("older"), held("newer")];

      jest.advanceTimersByTime(DELIVERY_DUPLICATE_WINDOW_MS - 2);
      jest.useRealTimers();
      await setImmediate();
      for (let pass = 0; pass < 3; pass += 1) Bun.gc(true);
      await setImmediate();

      expect(first.deref()).toBeUndefined();
      expect(second.deref()).toBeDefined();
      expect(older.size).toBe(1);
    } finally {
      jest.useRealTimers();
    }
  });
});
