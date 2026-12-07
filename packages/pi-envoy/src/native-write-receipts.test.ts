/**
 * The Oh My Pi plugin's native write receipts (`./native-write-receipts`) against the attempt's
 * one owner (`actOnAttempt`, `@legion/pi-shared/accept-user-turn`): a recovery pass and a frame of
 * the same attempt never act on it at once.
 */
import { afterEach, expect, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import {
  acceptUserTurn,
  actOnAttempt,
  resetUserTurnAcceptsForTests,
} from "@legion/pi-shared/accept-user-turn";
import {
  HANDLED_ATTEMPT_ENTRY,
  handledAttemptKey,
  WRITE_RESERVATION_ENTRY,
} from "@legion/pi-shared/dispatch-user-turn";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { NATIVE_WRITE_RECEIPT_ENTRY, NativeWriteReceipts } from "./native-write-receipts";

// The owner's records are this process's, and `bun test` runs every row in one process: each row
// starts as a fresh process does.
afterEach(resetUserTurnAcceptsForTests);

const stateRoots = temporaryDirectories("pi-native-receipts");
const SESSION = "ses_pi";
const DIRECT = `notifications.agent.${SESSION}`;
const MESSAGE = "44444444-4444-4444-8444-444444444444";

/** A person's direct Send of MESSAGE to this session, as the listener publishes it. */
function personSends(body: string): string {
  return JSON.stringify({
    dedupe_key: `agent.${SESSION}.${MESSAGE}:steer`,
    event_id: "evt-send",
    issued_at: 1_760_000_000_000,
    payload: JSON.stringify({
      delivery: { attempt: 1, mode: "steer" },
      event: {
        actor: { id: "alice", kind: "user" },
        issue_key: null,
        payload: {
          author: { id: "alice", kind: "user" },
          body,
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          id: MESSAGE,
          in_reply_to: null,
          issue_key: null,
          target: `session:${SESSION}`,
        },
        type: "message.created",
      },
    }),
    payload_summary: body,
    source: "dispatch",
    source_event_id: "src-send",
    topic: DIRECT,
  });
}

// A transcript from before receipt records holds the attempt's reservation and the Send's native
// row, tagged with its message: on restore, the receipt waits for recovery to prove the write
// (`recoverNative`). A frame of the attempt comes back meanwhile and recovers it, and a recovery
// pass runs while that frame's request is still open. The pass's step waits behind the frame on
// the attempt's owner and asks Dispatch nothing; once the frame has settled the attempt, the step
// finds nothing left to recover, posts nothing and writes nothing. The attempt settles once.
test("a recovery pass while a frame's accept of its attempt is open posts nothing and writes nothing, and the frame settles the attempt once", async () => {
  const key = handledAttemptKey(MESSAGE, 1);
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const requests: string[] = [];
  const records: unknown[] = [];
  const warnings: unknown[] = [];
  const waited: Promise<void>[] = [];
  const recovering = Promise.withResolvers<void>();
  const answered = Promise.withResolvers<void>();
  const client = {
    recoverMessageDelivery: async () => {
      requests.push("recover");
      if (requests.length === 1) {
        recovering.resolve();
        await answered.promise;
      }
      return {
        message_id: MESSAGE,
        body: "stored words",
        delivery: "steer",
        write_receipt: "written",
      };
    },
    acceptMessageDelivery: async () => {
      requests.push("accept");
      throw new Error("a reserved attempt takes no fresh accept");
    },
    confirmMessageDeliveryWritten: async () => {
      requests.push("written");
    },
  } as unknown as DispatchClient;
  const env = { DISPATCH_STATE_DIR: stateRoots() };
  const receipts = new NativeWriteReceipts({
    env,
    dispatch: async () => client,
    append: (_session, type, data) => {
      if (type === NATIVE_WRITE_RECEIPT_ENTRY) records.push(data);
    },
    outcomeSaved: () => true,
    answerWithdrawal: async () => {
      throw new Error("no Stop withdrew this Send");
    },
    warn: (error) => {
      warnings.push(error);
    },
    queued: (step) => {
      waited.push(step.ended);
    },
  });
  const custom = (customType: string, data: object) => ({ type: "custom", customType, data });
  receipts.restore(
    SESSION,
    [
      custom(HANDLED_ATTEMPT_ENTRY, { message_id: MESSAGE, attempt: 1 }),
      custom(WRITE_RESERVATION_ENTRY, { message_id: MESSAGE, attempt: 1, requested: true }),
    ],
    [{ type: "message", message: { role: "user", tag: MESSAGE, content: "stored words" } }]
  );
  // The frame, as the extension's accept step takes it (`acceptedUserTurn`).
  const frameEnded = Promise.withResolvers<void>();
  const frame = acceptUserTurn({
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    actorId: SESSION,
    checkRecipient: () => undefined,
    dispatch: async () => client,
    handle: () => undefined,
    handled: () => true,
    handoffEnds: frameEnded.promise,
    canRecover: () => receipts.recoverable(address),
    retireReservation: () => receipts.cancel(address),
    warn: (refusal) => {
      warnings.push(refusal);
    },
  });
  try {
    await recovering.promise;
    receipts.flush();
    // The pass's step waits behind the frame's request, and asked Dispatch nothing.
    expect(waited).toHaveLength(1);
    expect(requests).toEqual(["recover"]);
  } finally {
    answered.resolve();
  }
  const accepted = await frame;
  if (accepted === undefined) throw new Error("the frame took no turn");
  expect(accepted.receipt).toBe("written");
  // The extension's settle of the frame's answer, one action on the attempt (`acceptForHandoff`).
  await actOnAttempt(key, () => receipts.accepted(address, accepted));
  frameEnded.resolve();
  await Promise.all(waited);
  receipts.flush();
  expect(requests).toEqual(["recover"]);
  expect(records).toEqual([{ ...address, state: "confirmed" }]);
  expect(receipts.recoverable(address)).toBe(false);
  expect(warnings).toEqual([]);
});

// A Stop's withdrawal is on disk before the receipt reads as withdrawn, and a withdrawal whose
// record cannot be written leaves the receipt as it was: the Stop's answer names only what a
// restart would find withdrawn. A restart finds the withdrawal's answer owed, so recovery may still
// read the attempt until that answer is finished.
test("a withdrawal is on disk before it counts, and one whose record cannot be written withdraws nothing", async () => {
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const root = stateRoots();
  const records: unknown[] = [];
  const receipts = (env: { readonly DISPATCH_STATE_DIR: string }) =>
    new NativeWriteReceipts({
      env,
      dispatch: async () => undefined,
      append: (_session, type, data) => {
        if (type === NATIVE_WRITE_RECEIPT_ENTRY) records.push(data);
      },
      outcomeSaved: () => true,
      warn: () => undefined,
      answerWithdrawal: async () => undefined,
    });
  const blocked = receipts({ DISPATCH_STATE_DIR: `${import.meta.path}/not-a-directory` });
  blocked.reserve(address);
  expect(() => blocked.withdraw(address)).toThrow();
  expect(blocked.withdrawn(address)).toBe(false);
  expect(blocked.recoverable(address)).toBe(true);
  expect(records).toEqual([]);
  const recorded = receipts({ DISPATCH_STATE_DIR: root });
  recorded.reserve(address);
  expect(recorded.withdraw(address)).toBe(true);
  expect(recorded.withdrawn(address)).toBe(true);
  expect(recorded.withdrawalOwed(address)).toBe(false);
  expect(recorded.recoverable(address)).toBe(false);
  expect(records).toEqual([{ ...address, state: "withdrawn" }]);
  // A restarted process reads the private record alone and finds the Send withdrawn.
  const restarted = receipts({ DISPATCH_STATE_DIR: root });
  restarted.restore(
    SESSION,
    [
      {
        type: "custom",
        customType: WRITE_RESERVATION_ENTRY,
        data: { message_id: MESSAGE, attempt: 1, requested: true },
      },
    ],
    []
  );
  expect(restarted.withdrawn(address)).toBe(true);
  expect(restarted.withdrawalOwed(address)).toBe(true);
  expect(restarted.recoverable(address)).toBe(true);
  restarted.withdrawalAnswered(address);
  expect(restarted.withdrawn(address)).toBe(true);
  expect(restarted.recoverable(address)).toBe(false);
});
