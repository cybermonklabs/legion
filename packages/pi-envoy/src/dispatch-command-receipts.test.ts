import { expect, test } from "bun:test";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  COMMAND_RECEIPT_ENTRY,
  CommandOutcomes,
  type CommandReceipt,
  commandReceipts,
  readLateCommandReceipt,
  recordLateCommandReceipt,
} from "./dispatch-command-receipts";

const directory = temporaryDirectories("pi-command-receipts-");
const address = { session_id: "ses_original", message_id: "message-original", attempt: 2 };
const key = handledAttemptKey(address.message_id, address.attempt);
const entry = (data: unknown) => ({ type: "custom", customType: COMMAND_RECEIPT_ENTRY, data });

test("a silent command success and a posted reply have distinct receipt states", () => {
  const succeeded = { ...address, state: "succeeded" } as const;
  const answered = { ...address, state: "answered" } as const;
  expect(commandReceipts([entry(succeeded)], address.session_id).get(key)).toEqual(succeeded);
  expect(commandReceipts([entry(answered)], address.session_id).get(key)).toEqual(answered);
  expect(commandReceipts([entry(succeeded), entry(answered)], address.session_id).get(key)).toEqual(
    answered
  );
});

test("a failed command reply retains its exact text without giving a fork authority", () => {
  const outcome = {
    ...address,
    state: "reply-pending",
    body: "/example was not run: host failed",
  } as const;
  expect(commandReceipts([entry(outcome)], address.session_id).get(key)).toEqual(outcome);
  expect(commandReceipts([entry(outcome)], "ses_fork").size).toBe(0);
  expect(
    commandReceipts([entry({ ...address, state: "reply-pending" })], address.session_id).size
  ).toBe(0);
});

for (const outcome of [
  { ...address, state: "succeeded" },
  { ...address, state: "reply-pending", body: "The host's actual output.\n" },
] as const satisfies readonly CommandReceipt[]) {
  test(`a private ${outcome.state} outcome survives transcript loss only for its exact address`, () => {
    const env = { DISPATCH_STATE_DIR: directory() };
    recordLateCommandReceipt(env, outcome);
    expect(readLateCommandReceipt(env, address)).toEqual(outcome);
    expect(readLateCommandReceipt(env, { ...address, session_id: "ses_other" })).toBeUndefined();
    expect(readLateCommandReceipt(env, { ...address, attempt: 3 })).toBeUndefined();
  });
}

test("command result evidence survives its answered record, even without a classified outcome", () => {
  const outcomes = new CommandOutcomes({ save: () => undefined, warn: () => undefined });
  outcomes.complete({ ...address, state: "answered" });
  expect(outcomes.hasResult(address)).toBe(false);
  const replied = { ...address, attempt: 3 };
  outcomes.complete({ ...replied, state: "reply-pending", body: "Model selection is pending." });
  expect(outcomes.hasResult(replied)).toBe(true);
  outcomes.complete({ ...replied, state: "answered" });
  expect(outcomes.hasResult(replied)).toBe(true);
  expect(outcomes.hasResult({ ...replied, session_id: "ses_other" })).toBe(false);
});

test("unfinished commands and failed saves survive replacement without revisiting completed outcomes", () => {
  let failing = false;
  const saves: CommandReceipt[] = [];
  const warnings: unknown[] = [];
  const outcomes = new CommandOutcomes({
    save: (command) => {
      saves.push(command);
      if (failing) throw new Error("private persistence failed");
    },
    warn: (error) => warnings.push(error),
  });
  for (let attempt = 3; attempt < 2051; attempt++) {
    outcomes.complete({ ...address, attempt, state: "succeeded" });
  }
  saves.length = 0;
  failing = true;
  const pending = {
    ...address,
    state: "reply-pending",
    body: "Exact saved output.",
    command_outcome: "ran",
  } as const;
  outcomes.complete(pending);
  expect(outcomes.saved(address)).toBe(false);
  expect([...outcomes.unfinished()]).toEqual([pending]);
  outcomes.retry();
  expect(saves).toEqual([pending, pending]);
  failing = false;
  outcomes.retry();
  expect(outcomes.saved(address)).toBe(true);
  expect([...outcomes.unfinished()]).toEqual([pending]);
  failing = true;
  const answered = { ...address, state: "answered" } as const;
  outcomes.complete(answered);
  expect([...outcomes.unfinished()]).toEqual([]);
  expect(outcomes.saved(address)).toBe(false);
  expect(outcomes.hasResult(address)).toBe(true);
  failing = false;
  outcomes.retry();
  expect(saves).toEqual([pending, pending, pending, answered, answered]);
  expect(outcomes.saved(address)).toBe(true);
  outcomes.retry();
  expect(saves).toHaveLength(5);
  expect(outcomes.complete(pending)).toBe(false);
  expect(outcomes.get(address)).toEqual(answered);
  expect(outcomes.hasResult(address)).toBe(true);
  expect(outcomes.get({ ...address, attempt: 3 })?.state).toBe("succeeded");
  expect(warnings).toHaveLength(3);
});
