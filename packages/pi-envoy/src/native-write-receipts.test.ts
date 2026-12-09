/**
 * The Oh My Pi plugin's native write receipts (`./native-write-receipts`) against the attempt's
 * one owner (`actOnAttempt`, `@legion/pi-shared/accept-user-turn`): a recovery pass and a frame of
 * the same attempt never act on it at once.
 */
import { afterEach, expect, setSystemTime, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import {
  acceptUserTurn,
  actOnAttempt,
  resetUserTurnAcceptsForTests,
  STOP_ANSWER_WINDOW_MS,
} from "@legion/pi-shared/accept-user-turn";
import { liveContext } from "@legion/pi-shared/delivery-pictures";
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
      return true;
    },
    outcomeSaved: () => true,
    commandRunning: () => false,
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
    retireReservation: () => receipts.retire(address),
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

test("a restored legacy native row is not a Stop candidate or withdrawable while recovery authorizes its receipt", async () => {
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const recovering = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const requests: string[] = [];
  const records: unknown[] = [];
  const warnings: unknown[] = [];
  const client = {
    recoverMessageDelivery: async () => {
      requests.push("recover");
      recovering.resolve();
      await release.promise;
      return {
        message_id: MESSAGE,
        body: "stored words",
        delivery: "steer",
        write_receipt: "pending",
      };
    },
    confirmMessageDeliveryWritten: async () => {
      requests.push("written");
    },
  } as unknown as DispatchClient;
  const receipts = new NativeWriteReceipts({
    env: { DISPATCH_STATE_DIR: stateRoots() },
    dispatch: async () => client,
    append: (_session, type, data) => {
      if (type === NATIVE_WRITE_RECEIPT_ENTRY) records.push(data);
      return true;
    },
    outcomeSaved: () => true,
    commandRunning: () => false,
    answerWithdrawal: async () => {
      throw new Error("a saved native row cannot owe a withdrawal answer");
    },
    warn: (error) => warnings.push(error),
  });
  receipts.restore(
    SESSION,
    [
      customEntry(HANDLED_ATTEMPT_ENTRY, { message_id: MESSAGE, attempt: 1 }),
      customEntry(WRITE_RESERVATION_ENTRY, { message_id: MESSAGE, attempt: 1, requested: true }),
    ],
    [{ type: "message", message: { role: "user", tag: MESSAGE, content: "stored words" } }]
  );
  receipts.flush();
  try {
    await recovering.promise;
    expect(requests).toEqual(["recover"]);
    expect([...receipts.restoredUnwrittenSends(SESSION)]).toEqual([]);
    expect(receipts.written(address)).toBe(true);
    expect(receipts.withdraw(address)).toBe(false);
    expect(receipts.withdrawn(address)).toBe(false);
    expect(records).toEqual([]);
  } finally {
    release.resolve();
    await actOnAttempt(handledAttemptKey(MESSAGE, 1), () => undefined);
  }
  expect(requests).toEqual(["recover", "written"]);
  expect(receipts.confirmed(address)).toBe(true);
  expect(records).toEqual([
    { ...address, state: "written" },
    { ...address, state: "confirmed" },
  ]);
  receipts.flush();
  await actOnAttempt(handledAttemptKey(MESSAGE, 1), () => undefined);
  expect(requests).toEqual(["recover", "written"]);
  expect(warnings).toEqual([]);
});

// The Send's tagged row can stand before the transcript's latest compaction, where the live
// context no longer holds it, as it does once a restart finds a session compacted after Oh My Pi
// wrote the Send and before the process that handed it recorded the write. The restore still
// reads the row's role and tag: the Send counts as written, no Stop withdraws it, and only
// recovery, which names the attempt Dispatch holds, authorizes its receipt.
test("a restored Send whose tagged row stands before a compaction is no Stop candidate and is confirmed only through recovery", async () => {
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const requests: string[] = [];
  const records: unknown[] = [];
  const warnings: unknown[] = [];
  const client = {
    recoverMessageDelivery: async () => {
      requests.push("recover");
      return {
        message_id: MESSAGE,
        body: "stored words",
        delivery: "steer",
        write_receipt: "pending",
      };
    },
    confirmMessageDeliveryWritten: async () => {
      requests.push("written");
    },
  } as unknown as DispatchClient;
  const receipts = new NativeWriteReceipts({
    env: { DISPATCH_STATE_DIR: stateRoots() },
    dispatch: async () => client,
    append: (_session, type, data) => {
      if (type === NATIVE_WRITE_RECEIPT_ENTRY) records.push(data);
      return true;
    },
    outcomeSaved: () => true,
    commandRunning: () => false,
    answerWithdrawal: async () => {
      throw new Error("a written Send cannot owe a withdrawal answer");
    },
    warn: (error) => warnings.push(error),
  });
  const entries = [
    customEntry(HANDLED_ATTEMPT_ENTRY, { message_id: MESSAGE, attempt: 1 }),
    customEntry(WRITE_RESERVATION_ENTRY, { message_id: MESSAGE, attempt: 1, requested: true }),
    {
      type: "message",
      message: {
        role: "user",
        get tag(): never {
          throw new Error("the scan passed the last unresolved candidate");
        },
        get content(): never {
          throw new Error("the scan read old content");
        },
      },
    },
    {
      type: "message",
      id: "send",
      message: {
        role: "user",
        tag: MESSAGE,
        get content(): never {
          throw new Error("the scan read the candidate's content");
        },
      },
    },
    {
      type: "message",
      message: {
        role: "assistant",
        get tag(): never {
          throw new Error("the scan read an assistant's cold tag");
        },
        get content(): never {
          throw new Error("the scan read an assistant's content");
        },
      },
    },
    { type: "message", id: "kept", message: { role: "assistant", content: "a later reply" } },
    { type: "compaction", id: "cut", firstKeptEntryId: "kept", summary: "the Send and before" },
  ];
  receipts.restore(SESSION, entries, liveContext(entries));
  expect([...receipts.restoredUnwrittenSends(SESSION)]).toEqual([]);
  expect(receipts.written(address)).toBe(true);
  expect(receipts.withdraw(address)).toBe(false);
  expect(receipts.withdrawn(address)).toBe(false);
  expect(records).toEqual([]);
  receipts.flush();
  await actOnAttempt(handledAttemptKey(MESSAGE, 1), () => undefined);
  expect(requests).toEqual(["recover", "written"]);
  expect(receipts.confirmed(address)).toBe(true);
  expect(records).toEqual([
    { ...address, state: "written" },
    { ...address, state: "confirmed" },
  ]);
  expect(warnings).toEqual([]);
});

// A crash before Oh My Pi wrote the Send leaves a candidate with no tagged row. The plugin records
// a message's handled attempt before it hands any attempt of that message to Oh My Pi, so no row
// older than that message's first handled record can be its write: the scan stops there and never
// reads an older cold row's tag.
test("a restored Send never written stays a Stop candidate, and the scan reads no row older than its first handled record", () => {
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const receipts = new NativeWriteReceipts({
    env: { DISPATCH_STATE_DIR: stateRoots() },
    dispatch: async () => undefined,
    append: () => true,
    outcomeSaved: () => true,
    commandRunning: () => false,
    answerWithdrawal: async () => undefined,
    warn: (error) => {
      throw error;
    },
  });
  const entries = [
    {
      type: "message",
      message: {
        role: "user",
        get tag(): never {
          throw new Error("the scan read a row older than the message's first handled record");
        },
        get content(): never {
          throw new Error("the scan read old content");
        },
      },
    },
    customEntry(HANDLED_ATTEMPT_ENTRY, { message_id: MESSAGE, attempt: 1 }),
    customEntry(WRITE_RESERVATION_ENTRY, { message_id: MESSAGE, attempt: 1, requested: true }),
    { type: "message", id: "other", message: { role: "user", tag: "another message" } },
    { type: "message", id: "kept", message: { role: "assistant", content: "a later reply" } },
    { type: "compaction", id: "cut", firstKeptEntryId: "kept", summary: "the session before" },
  ];
  receipts.restore(SESSION, entries, liveContext(entries));
  expect([...receipts.restoredUnwrittenSends(SESSION)]).toEqual([address]);
  expect(receipts.written(address)).toBe(false);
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
        return true;
      },
      outcomeSaved: () => true,
      commandRunning: () => false,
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
  expect(restarted.recoverable(address)).toBe(true);
  restarted.withdrawalAnswered(address);
  expect(restarted.withdrawn(address)).toBe(true);
  expect(restarted.recoverable(address)).toBe(false);
});

/** A custom entry of the session's transcript, as the receipts append one. */
const customEntry = (customType: string, data: unknown) => ({ type: "custom", customType, data });

// A frame of an attempt a process before this one reserved recovers it, Dispatch answers that the
// session holds no acceptance, and the frame makes the ordinary accept: the attempt's unaccepted
// path is settled in this process. The Send waits in Oh My Pi's queue, and a Stop withdraws it
// there; its record is on disk, and its answer never reaches Dispatch. Once Dispatch can no longer
// record that answer, a flush finishes the withdrawal from that path's accept, which Dispatch
// answers accepted and unsettled: the Stop's error reply is posted once, and no answer is owed
// after it.
test("a flush answers once the owed withdrawal of an attempt whose unaccepted path this process took", async () => {
  const key = handledAttemptKey(MESSAGE, 1);
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const requests: string[] = [];
  const answered: string[] = [];
  const warnings: unknown[] = [];
  const client = {
    recoverMessageDelivery: async () => {
      requests.push("recover");
      throw new DispatchServiceError("RECOVER_NO_ACCEPTANCE", 409, "no acceptance to recover");
    },
    acceptMessageDelivery: async () => {
      requests.push("accept");
      return {
        message_id: MESSAGE,
        body: "stored words",
        delivery: "steer",
        write_receipt: "pending",
      };
    },
  } as unknown as DispatchClient;
  const receipts = new NativeWriteReceipts({
    env: { DISPATCH_STATE_DIR: stateRoots() },
    dispatch: async () => client,
    append: () => false,
    outcomeSaved: () => true,
    commandRunning: () => false,
    answerWithdrawal: async (_session, delivery) => {
      answered.push(delivery.id);
    },
    warn: (error) => {
      warnings.push(error);
    },
  });
  receipts.restore(
    SESSION,
    [
      customEntry(HANDLED_ATTEMPT_ENTRY, { message_id: MESSAGE, attempt: 1 }),
      customEntry(WRITE_RESERVATION_ENTRY, { message_id: MESSAGE, attempt: 1, requested: true }),
    ],
    []
  );
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    actorId: SESSION,
    checkRecipient: () => undefined,
    dispatch: async () => client,
    handle: () => undefined,
    handled: () => true,
    handoffEnds: Promise.resolve(),
    canRecover: () => receipts.recoverable(address),
    retireReservation: () => receipts.retire(address),
    withdrawals: receipts.withdrawals(address),
    warn: (refusal) => {
      warnings.push(refusal);
    },
  });
  if (typeof accepted !== "object") throw new Error("the frame took no turn");
  expect(accepted.receipt).toBe("unwritten");
  await actOnAttempt(key, () => receipts.accepted(address, accepted));
  expect(receipts.withdrawHanded(SESSION, MESSAGE)).toEqual({ address, recorded: true });
  expect(requests).toEqual(["recover", "accept"]);
  try {
    setSystemTime(new Date(Date.now() + STOP_ANSWER_WINDOW_MS + 1));
    for (let pass = 0; pass < 2; pass += 1) {
      receipts.flush();
      // The flush's step is one action on the attempt's owner: this one waits for it to end.
      await actOnAttempt(key, () => undefined);
      expect(answered).toEqual([MESSAGE]);
      expect(requests).toEqual(["recover", "accept", "accept"]);
    }
  } finally {
    setSystemTime();
  }
  expect(receipts.recoverable(address)).toBe(false);
  expect(warnings).toEqual([]);
});

// A restart finds a Stop's withdrawal owed at once, and its flush finishes it: Dispatch answers the
// attempt settled. The record says so from then on, in the transcript and in the private file, and
// a process after that, which reads either one, finds nothing owed and asks Dispatch nothing.
test("a withdrawal a restart finished is asked of Dispatch by no later restart", async () => {
  const key = handledAttemptKey(MESSAGE, 1);
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const root = stateRoots();
  const entries: unknown[] = [];
  const requests: string[] = [];
  const answered: string[] = [];
  const warnings: unknown[] = [];
  const client = {
    recoverMessageDelivery: async () => {
      requests.push("recover");
      return {
        message_id: MESSAGE,
        body: "stored words",
        delivery: "steer",
        write_receipt: "pending",
        answered: true,
      };
    },
  } as unknown as DispatchClient;
  const receipts = () =>
    new NativeWriteReceipts({
      env: { DISPATCH_STATE_DIR: root },
      dispatch: async () => client,
      append: (_session, type, data) => {
        entries.push(customEntry(type, data));
        return true;
      },
      outcomeSaved: () => true,
      commandRunning: () => false,
      answerWithdrawal: async (_session, delivery) => {
        answered.push(delivery.id);
      },
      warn: (error) => {
        warnings.push(error);
      },
    });
  const first = receipts();
  first.reserve(address);
  expect(first.withdraw(address)).toBe(true);
  const reservation = entries.slice(0, 1);
  // Each restart's flush runs its step as one action on the attempt's owner, which the next action
  // there waits for.
  const restart = async (transcript: readonly unknown[]): Promise<NativeWriteReceipts> => {
    const restarted = receipts();
    restarted.restore(SESSION, transcript, []);
    restarted.flush();
    await actOnAttempt(key, () => undefined);
    return restarted;
  };
  await restart([...entries]);
  expect(requests).toEqual(["recover"]);
  expect(entries.at(-1)).toEqual(
    customEntry(NATIVE_WRITE_RECEIPT_ENTRY, { ...address, state: "withdrawn", answered: true })
  );
  for (const transcript of [[...entries], reservation]) {
    const restarted = await restart(transcript);
    expect(restarted.withdrawn(address)).toBe(true);
    expect(restarted.recoverable(address)).toBe(false);
    expect(requests).toEqual(["recover"]);
  }
  expect(answered).toEqual([]);
  expect(warnings).toEqual([]);
});

test("Stop candidates include only this session's restored reservations and acceptances, not live or finished receipts", () => {
  const receipts = new NativeWriteReceipts({
    env: { DISPATCH_STATE_DIR: stateRoots() },
    dispatch: async () => undefined,
    append: () => false,
    outcomeSaved: () => true,
    commandRunning: () => false,
    answerWithdrawal: async () => undefined,
    warn: (error) => {
      throw error;
    },
  });
  const address = (attempt: number) => ({
    session_id: SESSION,
    message_id: MESSAGE,
    attempt,
  });
  const reservation = (attempt: number) =>
    customEntry(WRITE_RESERVATION_ENTRY, { message_id: MESSAGE, attempt, requested: true });
  const states = ["accepted", "card", "written", "confirmed", "cancelled", "withdrawn"] as const;
  const entries = [
    reservation(1),
    ...states.map((state, index) =>
      customEntry(NATIVE_WRITE_RECEIPT_ENTRY, { ...address(index + 2), state })
    ),
    reservation(8),
  ];
  // A repeated restore must not turn this process's own reservation into a restored Send.
  receipts.reserve(address(8));
  receipts.restore(SESSION, entries, []);
  receipts.restore(SESSION, entries, []);
  expect([...receipts.restoredUnwrittenSends(SESSION)]).toEqual([address(1), address(2)]);
  receipts.restore("ses_other", [reservation(1)], []);
  expect([...receipts.restoredUnwrittenSends(SESSION)]).toEqual([
    address(8),
    address(1),
    address(2),
  ]);
  expect([...receipts.restoredUnwrittenSends("ses_other")]).toEqual([
    { ...address(1), session_id: "ses_other" },
  ]);
  receipts.withdraw(address(1));
  expect([...receipts.restoredUnwrittenSends(SESSION)]).toEqual([address(8), address(2)]);
});

test.each([false, true])(
  "private withdrawal completion wins over a stale unanswered transcript after append failure (already restored: %s)",
  async (alreadyRestored) => {
    const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
    const entries: unknown[] = [];
    const requests: string[] = [];
    const warnings: unknown[] = [];
    let failAppend = false;
    const options = {
      env: { DISPATCH_STATE_DIR: stateRoots() },
      dispatch: async () => {
        requests.push("dispatch");
        throw new Error("a finished withdrawal needs no recovery");
      },
      append: (_session: string, type: string, data: unknown) => {
        if (failAppend) throw new Error("the transcript append failed");
        entries.push(customEntry(type, data));
        return true;
      },
      outcomeSaved: () => true,
      commandRunning: () => false,
      answerWithdrawal: async () => {
        throw new Error("a finished withdrawal needs no answer");
      },
      warn: (error: unknown) => warnings.push(error),
    };
    const first = new NativeWriteReceipts(options);
    first.reserve(address);
    first.withdraw(address);
    const stale = [...entries];
    const restarted = new NativeWriteReceipts(options);
    if (alreadyRestored) {
      restarted.restore(SESSION, stale, []);
      expect(restarted.withdrawalOwed(address)).toBe(true);
    }
    failAppend = true;
    first.withdrawalAnswered(address);
    expect(warnings).toHaveLength(1);
    restarted.restore(SESSION, stale, []);
    expect(restarted.withdrawalFinished(address)).toBe(true);
    expect(restarted.withdrawalOwed(address)).toBe(false);
    expect(restarted.recoverable(address)).toBe(false);
    restarted.restore(SESSION, stale, []);
    restarted.flush();
    await actOnAttempt(handledAttemptKey(MESSAGE, 1), () => undefined);
    expect(requests).toEqual([]);
    expect(entries).toEqual(stale);
  }
);

test("leaving a session restores its live reserved and accepted Stop candidates, not repeated live restores", () => {
  const entries: unknown[] = [];
  const receipts = new NativeWriteReceipts({
    env: { DISPATCH_STATE_DIR: stateRoots() },
    dispatch: async () => undefined,
    append: (_session, type, data) => {
      entries.push(customEntry(type, data));
      return true;
    },
    outcomeSaved: () => true,
    commandRunning: () => false,
    answerWithdrawal: async () => undefined,
    warn: (error) => {
      throw error;
    },
  });
  const rendered = renderInbound(personSends("stored words"), SESSION, DIRECT);
  if (rendered.delivery === undefined) throw new Error("the Send has no delivery");
  const accepted = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const reserved = { ...accepted, attempt: 2 };
  receipts.restore(SESSION, [], []);
  receipts.reserve(accepted);
  receipts.reserve(reserved);
  receipts.accepted(accepted, {
    delivery: rendered.delivery,
    turn: { messageId: MESSAGE, body: "stored words", mode: "steer" },
    receipt: "unwritten",
    confirmWrite: async () => undefined,
  });
  for (let pass = 0; pass < 2; pass++) {
    receipts.restore(SESSION, entries, []);
    expect([...receipts.restoredUnwrittenSends(SESSION)]).toEqual([]);
  }
  receipts.restore("ses_other", [], []);
  receipts.restore(SESSION, entries, []);
  expect([...receipts.restoredUnwrittenSends(SESSION)]).toEqual([accepted, reserved]);
  receipts.accepted(accepted, {
    delivery: rendered.delivery,
    turn: { messageId: MESSAGE, body: "stored words", mode: "steer" },
    receipt: "unwritten",
    confirmWrite: async () => undefined,
  });
  receipts.restore(SESSION, entries, []);
  expect([...receipts.restoredUnwrittenSends(SESSION)]).toEqual([reserved]);
});

test("many completed receipts retain late-frame evidence while live native candidates remain unambiguous", async () => {
  const address = (attempt: number) => ({ session_id: SESSION, message_id: MESSAGE, attempt });
  const confirmations: number[] = [];
  const receipts = new NativeWriteReceipts({
    env: { DISPATCH_STATE_DIR: stateRoots() },
    dispatch: async () =>
      ({
        confirmMessageDeliveryWritten: async (_message: string, attempt: number) => {
          confirmations.push(attempt);
        },
      }) as unknown as DispatchClient,
    append: () => false,
    outcomeSaved: () => true,
    commandRunning: () => false,
    answerWithdrawal: async () => {
      throw new Error("no Stop withdrew these Sends");
    },
    warn: (error) => {
      throw error;
    },
  });
  const entries = [
    ...Array.from({ length: 2048 }, (_, index) =>
      customEntry(NATIVE_WRITE_RECEIPT_ENTRY, { ...address(index + 3), state: "confirmed" })
    ),
    ...[1, 2].map((attempt) =>
      customEntry(NATIVE_WRITE_RECEIPT_ENTRY, { ...address(attempt), state: "accepted" })
    ),
  ];
  receipts.restore(SESSION, entries, []);
  receipts.seenMessage(SESSION, MESSAGE);
  expect(receipts.written(address(1))).toBe(false);
  expect(receipts.written(address(2))).toBe(false);
  expect(receipts.withdrawHanded(SESSION, MESSAGE)).toBeUndefined();
  receipts.cancel(address(1));
  receipts.seenMessage(SESSION, MESSAGE);
  expect(receipts.written(address(2))).toBe(true);
  receipts.flush();
  await actOnAttempt(handledAttemptKey(MESSAGE, 2), () => undefined);
  expect(confirmations).toEqual([2]);
  expect(receipts.confirmed(address(2))).toBe(true);
  // A stale same-process restore cannot resurrect completed candidates or erase late evidence.
  receipts.restore(SESSION, entries, []);
  receipts.seenMessage(SESSION, MESSAGE);
  receipts.flush();
  await actOnAttempt(handledAttemptKey(MESSAGE, 2), () => undefined);
  expect(confirmations).toEqual([2]);
  expect(receipts.confirmed(address(3))).toBe(true);
  expect(receipts.confirmed(address(2050))).toBe(true);
  expect(receipts.withdrawHanded(SESSION, MESSAGE)).toBeUndefined();
});

test("a failed acceptance save keeps its native candidate and unfinished write retryable", async () => {
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const env = { DISPATCH_STATE_DIR: `${import.meta.path}/not-a-directory` };
  const warnings: unknown[] = [];
  let confirmations = 0;
  const receipts = new NativeWriteReceipts({
    env,
    dispatch: async () =>
      ({
        confirmMessageDeliveryWritten: async () => {
          confirmations++;
        },
      }) as unknown as DispatchClient,
    append: () => false,
    outcomeSaved: () => true,
    commandRunning: () => false,
    answerWithdrawal: async () => undefined,
    warn: (error) => warnings.push(error),
  });
  const { delivery } = renderInbound(personSends("stored words"), SESSION, DIRECT);
  if (delivery === undefined) throw new Error("the Send has no delivery");
  expect(() =>
    receipts.accepted(address, {
      delivery,
      turn: { messageId: MESSAGE, body: "stored words", mode: "steer" },
      receipt: "unwritten",
      confirmWrite: async () => undefined,
    })
  ).toThrow();
  receipts.seenMessage(SESSION, MESSAGE);
  expect(receipts.written(address)).toBe(true);
  expect(confirmations).toBe(0);
  env.DISPATCH_STATE_DIR = stateRoots();
  receipts.flush();
  await actOnAttempt(handledAttemptKey(MESSAGE, 1), () => undefined);
  expect(confirmations).toBe(1);
  expect(receipts.confirmed(address)).toBe(true);
  receipts.seenMessage(SESSION, MESSAGE);
  receipts.flush();
  await actOnAttempt(handledAttemptKey(MESSAGE, 1), () => undefined);
  expect(confirmations).toBe(1);
  expect(warnings).toEqual([]);
});

/** The reservation of the Send's first attempt, and Dispatch's acceptance of it, as a session's
 *  transcript records them. */
const firstReservation = customEntry(WRITE_RESERVATION_ENTRY, {
  message_id: MESSAGE,
  attempt: 1,
  requested: true,
});
const firstAcceptance = customEntry(NATIVE_WRITE_RECEIPT_ENTRY, {
  session_id: SESSION,
  message_id: MESSAGE,
  attempt: 1,
  state: "accepted",
});

// A frame keeps its card only once no restart can recover the reservation behind it (`retire`):
// the private record or the session's own transcript holds the cancellation. An append to a
// transcript the host does not have open writes nothing and answers false, as one that throws
// does. Where neither store takes the record, the retirement throws the private record's failure
// and leaves the receipt as it was: still recoverable and still the message's one native
// candidate, so the next frame recovers it rather than reading it retired. Where either store
// takes it, a restart that reads both finds nothing to recover.
test("a retirement that neither the private record nor the session's own transcript takes throws and keeps the reservation, and one that either takes holds across a restart", () => {
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const blocked = () => ({ DISPATCH_STATE_DIR: `${import.meta.path}/not-a-directory` });
  /** Receipts whose transcript is `transcript`: the entries an append adds to, one the host does
   *  not have open, or one whose append throws. */
  const receipts = (
    env: { readonly DISPATCH_STATE_DIR: string },
    transcript: unknown[] | "closed" | "refusing"
  ) =>
    new NativeWriteReceipts({
      env,
      dispatch: async () => undefined,
      append: (_session, type, data) => {
        if (transcript === "closed") return false;
        if (transcript === "refusing") throw new Error("the session file could not be written");
        transcript.push(customEntry(type, data));
        return true;
      },
      outcomeSaved: () => true,
      commandRunning: () => false,
      answerWithdrawal: async () => undefined,
      warn: () => undefined,
    });
  for (const transcript of ["closed", "refusing"] as const) {
    const neither = receipts(blocked(), transcript);
    neither.restore(SESSION, [firstReservation, firstAcceptance], []);
    expect(() => neither.retire(address)).toThrow(/ENOTDIR/);
    expect(neither.recoverable(address)).toBe(true);
    // Still the message's one accepted candidate: its native row is evidence of the write.
    neither.seenMessage(SESSION, MESSAGE);
    expect(neither.written(address)).toBe(true);
  }
  // The transcript alone, with the private record refused.
  const entries: unknown[] = [firstReservation];
  const transcriptOnly = receipts(blocked(), entries);
  transcriptOnly.restore(SESSION, [...entries], []);
  transcriptOnly.retire(address);
  expect(transcriptOnly.recoverable(address)).toBe(false);
  const afterTranscript = receipts(blocked(), []);
  afterTranscript.restore(SESSION, [...entries], []);
  expect(afterTranscript.recoverable(address)).toBe(false);
  // The private record alone, with the transcript closed or refusing the append.
  for (const transcript of ["closed", "refusing"] as const) {
    const env = { DISPATCH_STATE_DIR: stateRoots() };
    const privateOnly = receipts(env, transcript);
    privateOnly.restore(SESSION, [firstReservation], []);
    privateOnly.retire(address);
    expect(privateOnly.recoverable(address)).toBe(false);
    const afterPrivate = receipts(env, []);
    afterPrivate.restore(SESSION, [firstReservation], []);
    expect(afterPrivate.recoverable(address)).toBe(false);
  }
});

// A command that ran and wrote nothing natively cancels its reservation at once (`cancel`),
// whatever the stores take: no native row of the message confirms a write the command never made.
// Its saved command outcome, not this record, keeps the command from running again. A
// cancellation neither store took is written by the next flush, and a restart then finds nothing
// to recover.
test("a command's cancellation counts at once, and the next flush writes the record neither store took", () => {
  const address = { session_id: SESSION, message_id: MESSAGE, attempt: 1 };
  const env = { DISPATCH_STATE_DIR: `${import.meta.path}/not-a-directory` };
  const options = {
    env,
    dispatch: async () => undefined,
    append: () => false,
    outcomeSaved: () => true,
    commandRunning: () => false,
    answerWithdrawal: async () => undefined,
    warn: () => undefined,
  };
  const receipts = new NativeWriteReceipts(options);
  receipts.restore(SESSION, [firstReservation, firstAcceptance], []);
  receipts.cancel(address);
  expect(receipts.recoverable(address)).toBe(false);
  receipts.seenMessage(SESSION, MESSAGE);
  expect(receipts.written(address)).toBe(false);
  env.DISPATCH_STATE_DIR = stateRoots();
  receipts.flush();
  const restarted = new NativeWriteReceipts(options);
  restarted.restore(SESSION, [firstReservation, firstAcceptance], []);
  expect(restarted.recoverable(address)).toBe(false);
});
