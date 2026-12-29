import { describe, expect, test } from "bun:test";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import { STOP_NOT_SAVED, STOP_NOT_SAVED_COMMAND, STOP_NOTICES } from "@legion/pi-shared/stop-told";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  personMail,
  RECORDED_MESSAGE,
} from "../test/confirmed-host";
import { onPassClock, rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  bringTo,
  comeBack,
  leftOut,
  MINUTE,
  names,
  PICTURED,
  type Return,
  type ReturningHost,
  reached,
  recorded,
  service,
  settlement,
  toldNotKnown,
  typedRows,
  useRecordedRows,
  WORDS,
} from "../test/recorded-rows";
import { completionsIn, withdrawnIn } from "../test/stored-records";

useRecordedRows();

const RETURNS: Return[] = ["the process is killed", "the session is left and opened again"];

async function staysAway(
  host: ReturningHost,
  raw: string,
  outcome: "stop-not-known" | "withdrawn"
): Promise<void> {
  const again = host.relay(1, raw, { delivered: 2 });
  await settlement(host, again);
  expect(reached(host)).toBe(0);
  expect(host.settled(again)).toEqual(["done"]);
  expect(recorded(host.journal())).toBe(outcome);
}

async function retryReachesOnce(host: ReturningHost, post = false): Promise<void> {
  const retry = host.relay(20, personMail({ attempt: 2, post }));
  await settlement(host, retry);
  expect(host.settled(retry)).toEqual(["done"]);
  expect(reached(host)).toBe(1);
}

async function stoppedInQueue(label: string, raw: string, store: "down" | "up", post = false) {
  const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch: service() });
  await host.startTurn();
  const { inbox } = await bringTo("queued by Oh My Pi", host, 1, raw, RECORDED_MESSAGE);
  if (store === "down") host.journal().fail(new Error("the journal's store did not answer"));
  const withdrawn = await host.pressStop();
  await host.abortTurn();
  if (store === "down") await leftOut(host, post);
  else {
    await settlement(host, inbox);
    await until(
      "the Stop to name the message",
      rowProbe(() => withdrawn().length > 0)
    );
    expect(recorded(host.journal())).toBe("withdrawn");
  }
  return { host, withdrawn };
}

const notice = (error: string, post = false) => ({
  ...toldNotKnown(RECORDED_MESSAGE, post),
  body: expect.objectContaining({ attempt: 1, error }),
});

describe("a message whose person was told of a Stop does not come back", () => {
  test.each(
    (["queued by Oh My Pi", "not yet handed to Oh My Pi"] as const).flatMap((place) =>
      RETURNS.map((way) => [place, way] as const)
    )
  )(
    "a message %s that was told as not known stays away after %s, and a Retry reaches the agent once",
    async (place, way) =>
      await inRow(async () => {
        const raw = personMail({ body: PICTURED });
        const label = `told-${place.length}-${way.length}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch: service() });
        await host.startTurn();
        const { letGo } = await bringTo(place, host, 1, raw, RECORDED_MESSAGE);
        host.journal().fail(new Error("the journal's store did not answer"));
        await host.pressStop();
        await host.abortTurn();
        await leftOut(host);

        const back = await comeBack(way, host, `${label}-back`, letGo);
        expect(recorded(back.journal())).toBeUndefined();
        await staysAway(back, raw, "stop-not-known");
        await retryReachesOnce(back);
        expect(host.dispatch.replies).toEqual([toldNotKnown()]);
        if (back !== host) expect(back.dispatch.replies).toEqual([]);
      })()
  );

  test.each(RETURNS)(
    "a direct post that was told as not known stays away after %s with no second accept, and a Retry reaches the agent once",
    async (way) =>
      await inRow(async () => {
        const raw = personMail({ post: true });
        const label = `told-post-${way.length}`;
        const { host } = await stoppedInQueue(label, raw, "down", true);
        const accepted = [`${RECORDED_MESSAGE}#1`];
        expect(host.dispatch.accepts).toEqual(accepted);

        const back = await comeBack(way, host, `${label}-back`);
        await staysAway(back, raw, "stop-not-known");
        expect(back.dispatch.accepts).toEqual(back === host ? accepted : []);
        await retryReachesOnce(back, true);
        expect(host.dispatch.replies).toEqual([toldNotKnown(RECORDED_MESSAGE, true)]);
        if (back !== host) expect(back.dispatch.replies).toEqual([]);
      })()
  );

  test.each([
    ["message", false],
    ["direct post", true],
  ] as const)(
    "a %s whose accept Dispatch refuses as withdrawn ends in the records, and the next start asks nothing",
    async (_kind, post) =>
      await inRow(async () => {
        const raw = personMail({ post });
        const dispatch = service();
        dispatch.refusesWithdrawn = true;
        dispatch.stores(raw);
        dispatch.takesStop([RECORDED_MESSAGE]);
        const label = `refused-withdrawn-${post}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
        await staysAway(host, raw, "withdrawn");
        expect(dispatch.accepts).toEqual([`${RECORDED_MESSAGE}#1`]);

        const back = await comeBack("the process is killed", host, `${label}-back`);
        await staysAway(back, raw, "withdrawn");
        expect(back.dispatch.accepts).toEqual([]);
        expect(back.dispatch.reads).toEqual([]);
        expect([...dispatch.replies, ...back.dispatch.replies]).toEqual([]);
        await retryReachesOnce(back, post);
      })()
  );

  test.each(RETURNS)(
    "a message that was told before Dispatch was asked to accept it stays away after %s, and a Retry reaches the agent once",
    async (way) =>
      await inRow(async () => {
        const raw = personMail();
        const label = `told-unaccepted-${way.length}`;
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(label, journal, { dispatch: service() });
        await host.startTurn();
        journal.failReads(() => true);
        host.relay(1, raw);
        await until(
          "the message to wait for the records",
          rowProbe(() => journal.refusals() > 0)
        );
        await host.pressStop();
        await host.abortTurn();
        await leftOut(host);
        expect(host.dispatch.accepts).toEqual([]);

        const back = await comeBack(way, host, `${label}-back`, () => journal.failReads(undefined));
        await staysAway(back, raw, "stop-not-known");
        await retryReachesOnce(back);
      })()
  );

  test.each([
    ["waits", "ACCEPT_SUPERSEDED"],
    ["was accepted", "ACCEPT_ALREADY_ACCEPTED"],
  ] as const)(
    "a message that was told stays away while its Retry %s, for which Dispatch refuses it with %s",
    async (_retry, code) =>
      await inRow(async () => {
        const raw = personMail();
        const dispatch = service();
        dispatch.storesFailed(raw, STOP_NOT_SAVED);
        const later = personMail({ attempt: 2 });
        if (code === "ACCEPT_SUPERSEDED") dispatch.stores(later);
        else dispatch.storesAccepted(later);
        const host = await bootRecordedHost(`told-${code}`, new ConfirmedJournal(), { dispatch });

        await staysAway(host, raw, "stop-not-known");
        await retryReachesOnce(host);
      })()
  );

  test.each(STOP_NOTICES.map((text, index) => [index, text] as const))(
    "an attempt that failed with notice %i of a Stop stays away: %s",
    async (index, text) =>
      await inRow(async () => {
        const raw = personMail();
        const dispatch = service();
        dispatch.storesFailed(raw, text);
        const host = await bootRecordedHost(`told-text-${index}`, new ConfirmedJournal(), {
          dispatch,
        });
        await staysAway(host, raw, "stop-not-known");
        expect(dispatch.replies).toEqual([]);
      })()
  );

  test.each([
    ["failed for another reason", "the listener did not take the message", false],
    ["failed for another reason before its Retry", "superseded by a retry in another mode", true],
    ["was superseded and never told", undefined, true],
  ] as const)(
    "an attempt that %s still shows its card",
    async (_state, error, retried) =>
      await inRow(async () => {
        const raw = personMail();
        const dispatch = service();
        if (error === undefined) dispatch.stores(raw);
        else dispatch.storesFailed(raw, error);
        if (retried) dispatch.stores(personMail({ attempt: 2 }));
        const label = `untold-card-${error?.length ?? 0}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
        const inbox = host.relay(1, raw);
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.shown(WORDS)).toHaveLength(1);
        expect(typedRows(host.journal())).toEqual([]);
      })()
  );

  test(
    "a first delivery that Dispatch accepts asks Dispatch for nothing more",
    inRow(async () => {
      const dispatch = service();
      const host = await bootRecordedHost("told-first", new ConfirmedJournal(), { dispatch });
      const inbox = host.relay(1, personMail());
      await settlement(host, inbox);
      expect(typedRows(host.journal())).toHaveLength(1);
      expect(dispatch.accepts).toEqual([`${RECORDED_MESSAGE}#1`]);
      expect(dispatch.reads).toEqual([]);
    })
  );

  test.each(["whose attempt is on record", "whose accept is refused"] as const)(
    "a message %s waits while Dispatch does not say what its person was told",
    async (when) =>
      await inRow(async () => {
        const raw = personMail();
        const label = `told-silent-${when.length}`;
        let dispatch = service();
        let journal = new ConfirmedJournal();
        if (when === "whose attempt is on record") {
          const { host } = await stoppedInQueue(label, raw, "down");
          dispatch = new RecordedDispatch(host.dispatch);
          journal = host.journal().reopened();
          await host.kill();
        } else dispatch.storesFailed(raw, STOP_NOT_SAVED);
        dispatch.silent = true;

        const host = await bootRecordedHost(`${label}-back`, journal, { dispatch });
        const held = host.relay(1, raw, { delivered: 2 });
        await settlement(host, held);
        expect(reached(host)).toBe(0);
        expect(host.settled(held)).toEqual(["nak"]);
        expect(recorded(host.journal())).toBeUndefined();

        dispatch.silent = false;
        await staysAway(host, raw, "stop-not-known");
      })()
  );

  test(
    "a message that comes back waits as often as Dispatch answers neither its accept nor the read after it, and then shows once",
    inRow(async () => {
      const raw = personMail();
      const dispatch = service();
      const answer = dispatch.answer.bind(dispatch);
      dispatch.answer = (url, init) =>
        dispatch.silent && url.pathname.endsWith("/accept")
          ? Response.json({ code: "UNAVAILABLE", error: "no answer" }, { status: 503 })
          : answer(url, init);
      dispatch.silent = true;
      const host = await bootRecordedHost("told-no-answer", new ConfirmedJournal(), { dispatch });
      await onPassClock(async (clock) => {
        const relayed = async (delivered: number): Promise<readonly string[]> => {
          const inbox = host.relay(1, raw, { delivered });
          await clock.steppingUntil(
            `the end of delivery ${delivered}`,
            () => host.settled(inbox).length > 0,
            60_000,
            100
          );
          return host.settled(inbox);
        };
        for (const delivered of [2, 3, 4, 5]) {
          expect(await relayed(delivered)).toEqual(["nak"]);
          expect(reached(host)).toBe(0);
          expect(host.shown("message not shown")).toEqual([]);
        }

        dispatch.silent = false;
        expect(await relayed(6)).toEqual(["done"]);
        expect(reached(host)).toBe(1);
        expect(host.shown("message not shown")).toEqual([]);
      });
    })
  );

  test.each([
    ["whose attempt is on record", { status: 403, code: "FORBIDDEN" }],
    ["whose accept is refused", { status: 404, code: "MESSAGE_NOT_FOUND" }],
  ] as const)(
    "a message %s neither shows nor runs where Dispatch refuses to say what its person was told, and the agent hears so after the last try",
    async (when, refusal) =>
      await inRow(async () => {
        const raw = personMail();
        const label = `told-refused-${when.length}`;
        let dispatch = service();
        let journal = new ConfirmedJournal();
        if (when === "whose attempt is on record") {
          const { host } = await stoppedInQueue(label, raw, "down");
          dispatch = new RecordedDispatch(host.dispatch);
          journal = host.journal().reopened();
          await host.kill();
        } else dispatch.storesFailed(raw, STOP_NOT_SAVED);
        dispatch.refusesReads = refusal;

        const host = await bootRecordedHost(`${label}-back`, journal, { dispatch });
        for (const delivered of [2, 3]) {
          const held = host.relay(1, raw, { delivered });
          await settlement(host, held);
          expect(host.settled(held)).toEqual(["nak"]);
          expect(recorded(host.journal())).toBeUndefined();
        }
        const last = host.relay(1, raw, { delivered: 4 });
        await settlement(host, last);
        expect(host.settled(last)).toEqual(["done"]);
        expect(typedRows(host.journal())).toEqual([]);
        expect(host.shown("message not shown")).toHaveLength(1);
        expect(host.shown(WORDS)).toHaveLength(1);
        expect(recorded(host.journal())).toBe("failed");
      })()
  );

  test(
    "a message that was never shown counts as handled only once the notice of it is saved",
    inRow(async () => {
      const raw = personMail();
      const dispatch = service();
      dispatch.storesFailed(raw, STOP_NOT_SAVED);
      dispatch.refusesReads = { status: 404, code: "MESSAGE_NOT_FOUND" };
      const host = await bootRecordedHost("unsaved-notice", new ConfirmedJournal(), { dispatch });
      for (const delivered of [1, 2]) {
        const held = host.relay(1, raw, { delivered });
        await settlement(host, held);
        expect(host.settled(held)).toEqual(["nak"]);
      }
      const receipts = host.holdReceipts();
      const last = host.relay(1, raw, { delivered: 3 });
      await until(
        "Oh My Pi to take the notice",
        rowProbe(() => receipts.length > 0)
      );
      for (const delivered of [1, 2, 3]) {
        const copy = host.relay(2, raw, { delivered });
        await settlement(host, copy);
        expect(host.settled(copy)).toEqual(["nak"]);
      }
      expect(host.settled(last)).toEqual([]);
      expect(completionsIn(host.journal().rows)).toEqual([]);

      await receipts[0]?.record();
      receipts[0]?.resolve();
      await settlement(host, last);
      expect(host.settled(last)).toEqual(["done"]);
      expect(recorded(host.journal())).toBe("failed");
      const copy = host.relay(2, raw, { delivered: 4 });
      await settlement(host, copy);
      expect(host.settled(copy)).toEqual(["done"]);
      expect(host.shown("message not shown")).toHaveLength(1);
    })
  );

  test(
    "a Stop reaches a message while Dispatch is asked what its person was told",
    inRow(async () => {
      const raw = personMail({ body: PICTURED });
      const first = await bootRecordedHost("told-asking", new ConfirmedJournal(), {
        dispatch: service(),
      });
      const { letGo } = await bringTo(
        "not yet handed to Oh My Pi",
        first,
        1,
        raw,
        RECORDED_MESSAGE
      );
      const host = await comeBack("the process is killed", first, "told-asking-back", letGo);
      const asking = Promise.withResolvers<void>();
      host.dispatch.readsWaitFor = asking.promise;
      await host.startTurn();
      const inbox = host.relay(1, raw, { delivered: 2 });
      await until(
        "Dispatch to be asked",
        rowProbe(() => host.dispatch.reads.length > 0)
      );

      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the Stop to name the message",
        rowProbe(() => withdrawn().length > 0)
      );
      asking.resolve();
      await settlement(host, inbox);
      await settle();
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(recorded(host.journal())).toBe("withdrawn");
      expect(reached(host)).toBe(0);
    })
  );

  test(
    "the refusal of one message more than may wait waits out an outage with its delivery open",
    inRow(async () => {
      const most = AGENT_STREAM_LIMITS.withdrawnMessages;
      const mail = (index: number) => {
        const message = `55555555-5555-4555-8555-${String(index).padStart(12, "0")}`;
        return { message, raw: personMail({ message, event: `dispatch-send-${index}` }) };
      };
      const dispatch = service();
      const answer = dispatch.answer.bind(dispatch);
      let isDown = true;
      dispatch.answer = (url, init) =>
        isDown && url.pathname.endsWith("/reply")
          ? Response.json({ code: "UNAVAILABLE", error: "starting" }, { status: 503 })
          : answer(url, init);
      const host = await bootRecordedHost("refused-at-bound", new ConfirmedJournal(), { dispatch });
      await host.startTurn();
      await onPassClock(async (clock) => {
        for (let index = 1; index <= most; index += 1) host.relay(index, mail(index).raw);
        await clock.wait("Oh My Pi to queue as many as may wait", () => host.typed.length === most);

        const { message, raw } = mail(most + 1);
        const inbox = host.relay(most + 1, raw);
        await clock.steps(2 * MINUTE, 1_000);
        expect(host.settled(inbox)).toEqual([]);

        isDown = false;
        await clock.steppingUntil(
          "the refusal to be stored",
          () => host.settled(inbox).length > 0,
          2 * MINUTE,
          1_000
        );
        expect(host.settled(inbox)).toEqual(["done"]);
        const error = expect.stringContaining(`already holds ${most} pending Dispatch messages`);
        expect(dispatch.replies).toEqual([
          {
            path: `/api/v1/messages/${message}/reply`,
            body: expect.objectContaining({ attempt: 1, error }),
          },
        ]);
      });
    })
  );

  test(
    "a message that Dispatch shows as withdrawn stays away where the records lost that",
    inRow(async () => {
      const raw = personMail();
      const { host, withdrawn } = await stoppedInQueue("told-withdrawn", raw, "up");
      host.dispatch.takesStop(withdrawn());
      const dispatch = new RecordedDispatch(host.dispatch);
      const saved = host.journal().reopened().rows;
      await host.kill();

      const lost = new ConfirmedJournal(saved.filter((row) => withdrawnIn([row]).length === 0));
      const back = await bootRecordedHost("told-withdrawn-back", lost, { dispatch });
      expect(recorded(back.journal())).toBeUndefined();
      await staysAway(back, raw, "withdrawn");
      await retryReachesOnce(back);
    })
  );

  test(
    "a command whose start is on record gets no second answer after its person was told of a Stop",
    inRow(async () => {
      const raw = personMail({ body: "/review the plan" });
      const { host } = await stoppedInQueue("told-command", raw, "down");
      expect(host.dispatch.replies).toEqual([notice(STOP_NOT_SAVED_COMMAND)]);

      const back = await comeBack("the process is killed", host, "told-command-back");
      await staysAway(back, raw, "stop-not-known");
      expect(back.dispatch.replies).toEqual([]);
      expect(back.typed).toEqual([]);
    })
  );
});

describe("a withdrawal that was saved and never told is told at the next start", () => {
  const told = (host: ReturningHost) =>
    until(
      "the person to be told, and that to be saved",
      rowProbe(() => recorded(host.journal()) === "stop-not-known")
    );

  test.each(RETURNS)(
    "after %s, once, and the message stays away",
    async (way) =>
      await inRow(async () => {
        const raw = personMail();
        const label = `untold-start-${way.length}`;
        const { host } = await stoppedInQueue(label, raw, "up");
        expect(host.dispatch.replies).toEqual([]);

        const back = await comeBack(way, host, `${label}-back`);
        await told(back);
        expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED)]);
        await staysAway(back, raw, "stop-not-known");

        const third = await comeBack("the process is killed", back, `${label}-third`);
        await settle();
        expect(third.dispatch.reads).toEqual([]);
        expect(third.dispatch.replies).toEqual([]);
      })()
  );

  test(
    "at the comment that a direct post is",
    inRow(async () => {
      const raw = personMail({ post: true });
      const { host } = await stoppedInQueue("untold-post", raw, "up", true);
      const back = await comeBack("the process is killed", host, "untold-post-back");
      await told(back);
      expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED, true)]);
      await staysAway(back, raw, "stop-not-known");
    })
  );

  test(
    "with the words for a command, which goes as a new message",
    inRow(async () => {
      const raw = personMail({ body: "/review the plan" });
      const { host } = await stoppedInQueue("untold-command", raw, "up");
      const back = await comeBack("the process is killed", host, "untold-command-back");
      await told(back);
      expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED_COMMAND)]);
    })
  );

  test(
    "at a later heartbeat if Dispatch does not answer at the start",
    inRow(async () => {
      const { host } = await stoppedInQueue("untold-silent", personMail(), "up");
      const dispatch = new RecordedDispatch(host.dispatch);
      dispatch.silent = true;
      const kept = host.journal().reopened();
      await host.kill();
      const back = await bootRecordedHost("untold-silent-back", kept, { dispatch });
      await until(
        "Dispatch to be asked",
        rowProbe(() => dispatch.reads.length > 0)
      );
      await settle();
      expect(dispatch.replies).toEqual([]);

      dispatch.silent = false;
      await back.beat();
      await told(back);
      expect(dispatch.replies).toEqual([notice(STOP_NOT_SAVED)]);
    })
  );

  test(
    "and not where Dispatch shows the withdrawal",
    inRow(async () => {
      const { host, withdrawn } = await stoppedInQueue("untold-shown", personMail(), "up");
      host.dispatch.takesStop(withdrawn());
      const back = await comeBack("the process is killed", host, "untold-shown-back");
      await until(
        "Dispatch to be asked",
        rowProbe(() => back.dispatch.reads.length > 0)
      );
      await settle();
      expect(back.dispatch.replies).toEqual([]);
      expect(recorded(back.journal())).toBe("withdrawn");
    })
  );

  test(
    "and only saved where the person was told before the process ended",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("untold-unsaved", journal, { dispatch: service() });
      await host.startTurn();
      await bringTo("queued by Oh My Pi", host, 1, personMail(), RECORDED_MESSAGE);
      journal.hold((row) => row.type === "custom");
      await host.pressStop();
      await host.abortTurn();
      await leftOut(host);
      journal.hold((row) => names(row, '"kind":"stop-not-known"'));
      await until(
        "the withdrawal to be saved",
        rowProbe(() => recorded(journal) === "withdrawn")
      );

      const back = await comeBack("the process is killed", host, "untold-unsaved-back");
      await told(back);
      expect(back.dispatch.replies).toEqual([]);
    })
  );
});
