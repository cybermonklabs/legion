import { describe, expect, test } from "bun:test";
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

  test("hold each receipt an older plugin wrote, with its body, unless this build wrote one for the attempt after it", () => {
    const pending: CommandReceipt = {
      ...address("older"),
      state: "pending",
      body: "!ls",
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

    expect([...older.keys()]).toEqual([
      handledAttemptKey("older", 1),
      handledAttemptKey("refused", 1),
    ]);
    expect(older.get(handledAttemptKey("older", 1))).toEqual(pending);
  });
});
