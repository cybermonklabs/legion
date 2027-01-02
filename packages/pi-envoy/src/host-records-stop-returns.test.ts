import { describe, expect, test } from "bun:test";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import {
  STOP_NOT_SAVED,
  STOP_NOT_SAVED_COMMAND,
  STOP_NOTICES,
  STOP_WITHDREW,
} from "@legion/pi-shared/stop-told";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  personMail,
  RECORDED_MESSAGE,
  sessionMail,
} from "../test/confirmed-host";
import { onPassClock, rowLogSink, rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  bringTo,
  comeBack,
  commandWaits,
  holdRequest,
  issueComment,
  leftOut,
  MINUTE,
  names,
  PICTURED,
  passStopLimit,
  pictured,
  type RecordedTestHost,
  type Return,
  type ReturningHost,
  RUNLINE,
  reached,
  recorded,
  runsIn,
  service,
  settlement,
  toldNotKnown,
  toldWithdrawn,
  typedRows,
  useRecordedRows,
  WORDS,
} from "../test/recorded-rows";
import { attemptsIn, completionsIn, withdrawnIn } from "../test/stored-records";

useRecordedRows({ holdsStops: true });

const workDirectory = temporaryDirectories("stop-returns-");

const RETURNS: Return[] = ["the process is killed", "the session is left and opened again"];

async function staysAway(
  host: ReturningHost,
  raw: string,
  outcome: "stop-not-known" | "withdrawn"
): Promise<void> {
  const again = host.give(1, raw, { givenAgain: true });
  await settlement(host, again);
  expect(reached(host)).toBe(0);
  expect(host.settled(again)).toEqual(["done"]);
  expect(recorded(host.journal())).toBe(outcome);
}

async function retryReachesOnce(host: ReturningHost, post = false): Promise<void> {
  const retry = host.give(20, personMail({ attempt: 2, post }));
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
        host.give(1, raw);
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
        const inbox = host.give(1, raw);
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
      const inbox = host.give(1, personMail());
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
        const held = host.give(1, raw, { givenAgain: true });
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
          const inbox = host.give(1, raw, { givenAgain: delivered > 1 });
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
          const held = host.give(1, raw, { givenAgain: delivered > 1 });
          await settlement(host, held);
          expect(host.settled(held)).toEqual(["nak"]);
          expect(recorded(host.journal())).toBeUndefined();
        }
        const last = host.give(1, raw, { givenAgain: true });
        await settlement(host, last);
        expect(host.settled(last)).toEqual(["done"]);
        expect(typedRows(host.journal())).toEqual([]);
        expect(host.shown("message not shown")).toHaveLength(1);
        expect(host.shown(WORDS)).toHaveLength(1);
        expect(recorded(host.journal())).toBe("failed");
      })()
  );

  test(
    "messages that go back while Dispatch refuses the sign-in of the session leave one line in the log",
    inRow(async () => {
      const lines: string[] = [];
      rowLogSink(({ message }) => {
        if (message.includes("went back to the listener")) lines.push(message);
      });
      const dispatch = service();
      const mails = [personMail(), personMail({ attempt: 2 })];
      for (const raw of mails) dispatch.storesFailed(raw, STOP_NOT_SAVED);
      dispatch.refusesReads = { status: 401, code: "UNAUTHENTICATED" };
      const host = await bootRecordedHost("one-line", new ConfirmedJournal(), { dispatch });
      const goesBack = async (raw: string, sequence: number): Promise<void> => {
        const inbox = host.give(sequence, raw, { givenAgain: true });
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["nak"]);
      };
      for (const raw of [...mails, ...mails]) await goesBack(raw, mails.indexOf(raw) + 1);
      expect(lines).toHaveLength(1);

      dispatch.silent = true;
      for (const raw of mails) await goesBack(raw, mails.indexOf(raw) + 1);
      expect(lines).toHaveLength(2);
    })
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
        const held = host.give(1, raw, { givenAgain: delivered > 1 });
        await settlement(host, held);
        expect(host.settled(held)).toEqual(["nak"]);
      }
      const journal = host.journal();
      journal.hold((row) => row.type === "custom_message");
      const last = host.give(1, raw, { givenAgain: true });
      await until(
        "the store to take the notice",
        rowProbe(() => journal.waiting().length > 0)
      );
      const meanwhile = host.give(2, raw, { givenAgain: true });
      await settle();
      expect([last, meanwhile].map(host.settled)).not.toContainEqual(["done"]);
      expect(completionsIn(journal.reopened().rows)).toEqual([]);

      journal.release();
      for (const inbox of [last, meanwhile]) await settlement(host, inbox);
      expect(host.settled(last)).toEqual(["done"]);
      expect(recorded(host.journal())).toBe("failed");
      const copy = host.give(2, raw, { givenAgain: true });
      await settlement(host, copy);
      expect(host.settled(copy)).toEqual(["done"]);
      expect(host.shown("message not shown")).toHaveLength(1);
    })
  );

  test.each(["queued by Oh My Pi", "not yet handed to Oh My Pi"] as const)(
    "a Stop during the Dispatch read leaves an earlier attempt %s as not known",
    async (place) =>
      await inRow(async () => {
        const raw = personMail({ body: place === "queued by Oh My Pi" ? WORDS : PICTURED });
        const first = await bootRecordedHost(
          `told-asking-${place.length}`,
          new ConfirmedJournal(),
          {
            dispatch: service(),
          }
        );
        await first.startTurn();
        const { letGo } = await bringTo(place, first, 1, raw, RECORDED_MESSAGE);
        const host = await comeBack(
          "the process is killed",
          first,
          `told-asking-back-${place.length}`,
          letGo
        );
        const asking = Promise.withResolvers<void>();
        host.dispatch.readsWaitFor = asking.promise;
        await host.startTurn();
        const inbox = host.give(1, raw, { givenAgain: true });
        await until(
          "Dispatch to be asked",
          rowProbe(() => host.dispatch.reads.length > 0)
        );

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await until(
          "the Stop's answer",
          rowProbe(() => {
            passStopLimit();
            return host.stopAnswers().length > 0;
          })
        );
        asking.resolve();
        await settlement(host, inbox);
        expect(withdrawn()).toEqual([]);
        await until(
          "the unknown outcome to be saved",
          rowProbe(() => recorded(host.journal()) === "stop-not-known")
        );
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.dispatch.replies).toEqual([toldNotKnown()]);
        expect(reached(host)).toBe(0);
      })()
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
        for (let index = 1; index <= most; index += 1) host.give(index, mail(index).raw);
        await clock.wait("Oh My Pi to queue as many as may wait", () => host.typed.length === most);

        const { message, raw } = mail(most + 1);
        const inbox = host.give(most + 1, raw);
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

async function afterAnUnsavedCard(label: string, body = WORDS) {
  const raw = personMail({ body });
  const dispatch = new RecordedDispatch();
  dispatch.stores(raw);
  const answer = dispatch.answer.bind(dispatch);
  dispatch.answer = (url, init) =>
    /\/deliveries\/\d+\/(?:accept|state)$/.test(url.pathname)
      ? Response.json({ code: "FORBIDDEN", error: "not yet" }, { status: 403 })
      : answer(url, init);
  const journal = new ConfirmedJournal();
  const host = await bootRecordedHost(label, journal, { dispatch });
  journal.hold((row) => row.type === "custom_message");
  host.give(1, raw);
  await until(
    "the first card to reach its unconfirmed save",
    rowProbe(() => journal.waiting().length > 0)
  );
  expect(host.shown(body)).toHaveLength(1);
  expect(host.typed).toEqual([]);
  const kept = journal.reopened();
  await host.kill();
  return { journal: kept, dispatch };
}

test.each(
  (["steer", "aside"] as const).flatMap((mode) =>
    [false, true].map((handedBefore) => ({ mode, handedBefore }))
  )
)(
  "an accepted Retry in $mode carries the repeat warning only after an earlier hand-over ($handedBefore)",
  async ({ mode, handedBefore }) =>
    await inRow(async () => {
      const label = `typed-repeat-${mode}-${handedBefore}`;
      const journal = handedBefore
        ? (await afterAnUnsavedCard(`${label}-first`)).journal
        : new ConfirmedJournal();
      const dispatch = new RecordedDispatch();
      const host = await bootRecordedHost(`${label}-back`, journal, { dispatch });
      const raw = personMail({ attempt: 2, mode });
      const inbox = host.give(2, raw);
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(host.typed).toEqual([
        {
          tag: RECORDED_MESSAGE,
          text: handedBefore ? `${WORDS}\n${MAY_BE_A_REPEAT}` : WORDS,
        },
      ]);
      expect(typedRows(journal)).toHaveLength(1);
      expect(host.shown(WORDS)).toEqual([]);
      const again = host.give(2, raw, { givenAgain: true });
      await settlement(host, again);
      expect(host.settled(again)).toEqual(["done"]);
      expect(host.typed).toHaveLength(1);
    })()
);

async function afterAnUnsavedLine(label: string) {
  const dispatch = service();
  const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
  await host.startTurn();
  await bringTo("queued by Oh My Pi", host, 1, personMail(), RECORDED_MESSAGE);
  const journal = host.journal().reopened();
  await host.kill();
  return { journal, dispatch };
}

const saidOf = (host: RecordedTestHost): readonly unknown[] => [
  ...host.typed.map(({ text }) => text),
  ...host.shown(WORDS).map(({ content }) => content),
];

test.each(
  (["steer", "aside"] as const).flatMap((mode) =>
    (["accepts", "declines"] as const).map((answer) => ({ mode, answer }))
  )
)(
  "a Retry in $mode of a typed message whose line was not saved says that it may be a repeat, where Dispatch $answer it",
  async ({ mode, answer }) =>
    await inRow(async () => {
      const label = `line-lost-${mode}-${answer}`;
      const first = await afterAnUnsavedLine(`${label}-first`);
      const dispatch = new RecordedDispatch(first.dispatch);
      dispatch.oncePerMessage = answer === "declines";
      const host = await bootRecordedHost(`${label}-back`, first.journal, { dispatch });
      const inbox = host.give(2, personMail({ attempt: 2, mode }));
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(saidOf(host)).toEqual([expect.stringContaining(MAY_BE_A_REPEAT)]);
      expect(host.typed).toHaveLength(answer === "accepts" ? 1 : 0);
    })()
);

test.each([
  ["that Dispatch never gave the session", killedWhileAsked, {}, WORDS],
  ["whose words were corrected", afterAnUnsavedLine, { editedAt: "2026-12-30T01:00:00Z" }, WORDS],
  [
    "of which Dispatch says nothing",
    afterAnUnsavedLine,
    { silent: true },
    `${WORDS}\n${MAY_BE_A_REPEAT}`,
  ],
] as const)(
  "a Retry after a typed message %s says that it may be a repeat only where the agent may have had it",
  async (kind, earlier, change, typed) =>
    await inRow(async () => {
      const label = `line-lost-${kind.length}`;
      const first = await earlier(`${label}-first`);
      const dispatch = new RecordedDispatch(first.dispatch);
      dispatch.oncePerMessage = false;
      dispatch.silent = "silent" in change;
      const host = await bootRecordedHost(`${label}-back`, first.journal, { dispatch });
      const edit = "editedAt" in change ? { editedAt: change.editedAt } : {};
      const inbox = host.give(2, personMail({ attempt: 2, ...edit }));
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(saidOf(host)).toEqual([typed]);
    })()
);

test(
  "a Retry of a message whose card may have shown says so without a read of Dispatch",
  inRow(async () => {
    const first = await afterAnUnsavedCard("card-lost-first");
    const dispatch = new RecordedDispatch(first.dispatch);
    const host = await bootRecordedHost("card-lost", first.journal, { dispatch });
    const inbox = host.give(2, personMail({ attempt: 2 }));
    await settlement(host, inbox);
    expect(dispatch.reads).toEqual([]);
    expect(host.settled(inbox)).toEqual(["done"]);
    expect(saidOf(host)).toEqual([`${WORDS}\n${MAY_BE_A_REPEAT}`]);
  })
);

test(
  "a Stop while Dispatch is asked what became of the earlier attempt tells the Retry's person that its outcome is not known",
  inRow(async () => {
    const first = await afterAnUnsavedLine("line-lost-stopped-first");
    const dispatch = new RecordedDispatch(first.dispatch);
    const read = Promise.withResolvers<void>();
    dispatch.readsWaitFor = read.promise;
    const host = await bootRecordedHost("line-lost-stopped", first.journal, { dispatch });
    await host.startTurn();
    host.give(2, personMail({ attempt: 2 }));
    await until(
      "Dispatch to be asked",
      rowProbe(() => dispatch.reads.length > 0)
    );
    const withdrawn = await host.pressStop();
    await host.abortTurn();
    await until(
      "the Stop's answer",
      rowProbe(() => host.stopAnswers().length > 0)
    );
    read.resolve();
    await until(
      "the person to be told",
      rowProbe(() => dispatch.replies.length > 0)
    );
    await settle();
    expect(withdrawn()).toEqual([]);
    expect(dispatch.replies).toEqual([toldNotKnown(RECORDED_MESSAGE, false, 2)]);
    expect(saidOf(host)).toEqual([]);
  })
);

test(
  "an accepted Retry of a slash command that may be a repeat is typed as it was sent",
  inRow(async () => {
    const body = "/compact";
    const { journal } = await afterAnUnsavedCard("slash-repeat-first", body);
    const host = await bootRecordedHost("slash-repeat", journal, {
      dispatch: new RecordedDispatch(),
    });
    host.give(2, personMail({ attempt: 2, body }));
    await until(
      "the command to be typed",
      rowProbe(() => host.typed.length > 0)
    );
    expect(host.typed.map(({ text }) => text)).toEqual([body]);
  })
);

test.each(
  [WORDS, RUNLINE].flatMap((body) => (["steer", "aside"] as const).map((mode) => ({ body, mode })))
)(
  "a Retry in $mode of a card that was not saved, $body, comes as the person's own after a kill before Dispatch answered its accept",
  async ({ body, mode }) =>
    await inRow(async () => {
      const cwd = workDirectory();
      const label = `retry-unanswered-${mode}-${body.length}`;
      const { journal } = await afterAnUnsavedCard(`${label}-first`, body);
      const raw = personMail({ attempt: 2, mode, body });
      const unasked = new RecordedDispatch();
      unasked.stores(raw);
      const accept = holdRequest(unasked, "/deliveries/2/");
      const second = await bootRecordedHost(`${label}-second`, journal, { cwd, dispatch: unasked });
      second.give(2, raw);
      await until("the Retry to reach Dispatch", rowProbe(accept.isAsked));
      const kept = journal.reopened();
      await second.kill();

      const dispatch = new RecordedDispatch(unasked);
      const host = await bootRecordedHost(`${label}-back`, kept, { cwd, dispatch });
      const inbox = host.give(2, raw, { givenAgain: true });
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(dispatch.accepts).toEqual([`${RECORDED_MESSAGE}#2`]);
      const cards = host.shown(body);
      if (body === RUNLINE) {
        expect(cards).toHaveLength(1);
        expect(cards[0]?.content).toContain("A person ran this shell command");
        expect(cards[0]?.content).not.toContain(MAY_BE_A_REPEAT);
      } else expect(cards).toEqual([]);
      expect(host.typed.map(({ text }) => text)).toEqual(
        body === RUNLINE ? [] : [`${WORDS}\n${MAY_BE_A_REPEAT}`]
      );
      expect(runsIn(cwd)).toBe(body === RUNLINE ? "run\n" : "");
    })()
);

test.each(["possible repeat", "possible repeat in another mode", "first copy"] as const)(
  "a Stop of a typed %s stays saved across a kill while its unknown-outcome reply waits",
  async (kind) =>
    await inRow(async () => {
      const isRepeat = kind !== "first copy";
      const journal = isRepeat
        ? (await afterAnUnsavedCard(`repeat-stop-first-${kind.length}`)).journal
        : new ConfirmedJournal();
      const dispatch = new RecordedDispatch();
      const mode = kind === "possible repeat in another mode" ? "aside" : "steer";
      const raw = personMail({ attempt: 2, mode });
      dispatch.stores(raw);
      const tell = holdRequest(dispatch, "/reply");
      const host = await bootRecordedHost(`repeat-stop-queued-${kind.length}`, journal, {
        dispatch,
      });
      await host.startTurn();
      const inbox = host.give(2, raw);
      await until(
        "the Retry to wait in Pi's queue",
        rowProbe(() => host.queued(RECORDED_MESSAGE))
      );
      journal.hold((row) => attemptsIn([row]).some(({ stoppedAt }) => stoppedAt !== undefined));
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      if (isRepeat) {
        await until(
          "the Stop save, its reply or its answer to start",
          rowProbe(
            () => journal.waiting().length > 0 || tell.isAsked() || host.stopAnswers().length > 0
          )
        );
        await host.beat();
        await host.beat();
        expect(tell.isAsked()).toBe(false);
        expect(host.stopAnswers()).toEqual([]);
        expect(host.settled(inbox)).toEqual([]);
        expect(completionsIn(journal.reopened().rows)).toEqual([]);
        expect(journal.waiting()).toHaveLength(1);
      }
      journal.release();
      if (isRepeat) {
        await until(
          "the stopped attempt to be confirmed",
          rowProbe(() =>
            attemptsIn(journal.reopened().rows).some(
              ({ identity, stoppedAt }) => identity.person?.attempt === 2 && stoppedAt !== undefined
            )
          )
        );
      }
      await until(
        "the Stop answer while the unknown-outcome reply is held",
        rowProbe(() => {
          passStopLimit();
          return host.stopAnswers().length > 0;
        })
      );
      expect(host.queued(RECORDED_MESSAGE)).toBe(false);
      expect(withdrawn()).toEqual(isRepeat ? [] : [RECORDED_MESSAGE]);
      if (isRepeat) {
        await until("the held unknown-outcome reply", rowProbe(tell.isAsked));
        expect(host.settled(inbox)).toEqual([]);
        expect(recorded(journal, 2)).toBeUndefined();
        expect(attemptsIn(journal.reopened().rows)).toContainEqual(
          expect.objectContaining({
            identity: expect.objectContaining({
              person: expect.objectContaining({ id: RECORDED_MESSAGE, attempt: 2 }),
            }),
            stoppedAt: expect.any(Number),
          })
        );
      } else {
        expect(tell.isAsked()).toBe(false);
        expect(recorded(journal, 2)).toBe("withdrawn");
      }
      expect(dispatch.replies).toEqual([]);
      const kept = journal.reopened();
      await host.kill();
      const next = new RecordedDispatch(dispatch);
      const back = await bootRecordedHost(`repeat-stop-back-${kind.length}`, kept, {
        dispatch: next,
      });
      const again = back.give(2, raw, { givenAgain: true });
      await settlement(back, again);
      expect(back.settled(again)).toEqual(["done"]);
      await until(
        "the recovered Stop answer to be saved",
        rowProbe(() => recorded(kept, 2) === "stop-not-known" && next.replies.length > 0)
      );
      expect(back.shown(WORDS)).toEqual([]);
      expect(back.typed).toEqual([]);
      expect(typedRows(kept)).toEqual([]);
      expect(next.accepts).toEqual([]);
      expect(recorded(kept, 2)).toBe("stop-not-known");
      expect(next.replies).toEqual([
        {
          path: `/api/v1/messages/${RECORDED_MESSAGE}/reply`,
          body: expect.objectContaining({
            attempt: 2,
            error: isRepeat ? expect.stringContaining("not known") : STOP_NOT_SAVED,
          }),
        },
      ]);
    })()
);

test(
  "a Stop whose save and whose report to Dispatch both wait is answered at one limit",
  inRow(async () => {
    const { journal } = await afterAnUnsavedCard("one-stop-limit-first");
    const dispatch = new RecordedDispatch();
    const raw = personMail({ attempt: 2 });
    dispatch.stores(raw);
    const tell = holdRequest(dispatch, "/reply");
    const host = await bootRecordedHost("one-stop-limit", journal, { dispatch });
    await host.startTurn();
    host.give(2, raw);
    await until(
      "the Retry to wait in Pi's queue",
      rowProbe(() => host.queued(RECORDED_MESSAGE))
    );
    journal.hold((row) => attemptsIn([row]).some(({ stoppedAt }) => stoppedAt !== undefined));
    await host.pressStop();
    await host.abortTurn();
    await until(
      "the Stop to wait for its save",
      rowProbe(() => journal.waiting().length > 0)
    );
    passStopLimit();
    await until("the report to reach Dispatch", rowProbe(tell.isAsked));
    await settle();
    expect(host.stopAnswers()).toEqual([expect.objectContaining({ withdrawn: [] })]);
    tell.letGo();
    journal.release();
  })
);

test(
  "a Stop of a message that Oh My Pi had taken without a line is saved before its person is told, and stays saved across a kill",
  inRow(async () => {
    const raw = personMail();
    const journal = new ConfirmedJournal();
    const dispatch = new RecordedDispatch();
    const tell = holdRequest(dispatch, "/reply");
    const host = await bootRecordedHost("taken-stop", journal, { dispatch });
    await host.startTurn();
    const { inbox } = await bringTo("queued by Oh My Pi", host, 1, raw, RECORDED_MESSAGE);
    host.loseQueued(RECORDED_MESSAGE);
    journal.hold((row) => attemptsIn([row]).some(({ stoppedAt }) => stoppedAt !== undefined));
    const withdrawn = await host.pressStop();
    await host.abortTurn();
    await until(
      "the Stop's save to start",
      rowProbe(() => journal.waiting().length > 0)
    );
    await host.beat();
    await host.beat();
    expect(tell.isAsked()).toBe(false);
    expect(host.stopAnswers()).toEqual([]);
    expect(host.settled(inbox)).toEqual([]);
    expect(completionsIn(journal.reopened().rows)).toEqual([]);

    journal.release();
    await until("the person to be told", async () => {
      await host.beat();
      return tell.isAsked();
    });
    expect(withdrawn()).toEqual([]);
    expect(host.settled(inbox)).toEqual([]);
    const kept = journal.reopened();
    expect(attemptsIn(kept.rows)).toContainEqual(
      expect.objectContaining({
        identity: expect.objectContaining({
          person: expect.objectContaining({ id: RECORDED_MESSAGE, attempt: 1 }),
        }),
        stoppedAt: expect.any(Number),
      })
    );
    expect(dispatch.replies).toEqual([]);

    await host.kill();
    const next = new RecordedDispatch(dispatch);
    const back = await bootRecordedHost("taken-stop-back", kept, { dispatch: next });
    await staysAway(back, raw, "stop-not-known");
    expect(next.accepts).toEqual([]);
    expect(next.replies).toEqual([toldNotKnown()]);
  })
);

async function killedWhileAsked(label: string, raw = personMail()) {
  const dispatch = service();
  dispatch.stores(raw);
  const accept = holdRequest(dispatch, "/deliveries/1/");
  const journal = new ConfirmedJournal();
  const host = await bootRecordedHost(label, journal, { dispatch });
  host.give(1, raw);
  await until("the message to reach Dispatch", rowProbe(accept.isAsked));
  const kept = journal.reopened("all");
  await host.kill();
  return { journal: kept, dispatch };
}

async function killedWhileQueued(label: string, raw: string, cwd: string) {
  const dispatch = service();
  const picture = holdRequest(dispatch, "first-shot");
  const journal = new ConfirmedJournal();
  const host = await bootRecordedHost(label, journal, { cwd, dispatch });
  await host.startTurn();
  host.give(9, pictured("first-shot"));
  await until("the picture to be asked for", rowProbe(picture.isAsked));
  host.give(1, raw);
  await until(
    "the command to wait",
    rowProbe(() => commandWaits(journal))
  );
  const kept = journal.reopened();
  await host.kill();
  return { journal: kept, dispatch };
}

const READING = [
  ["the read after an unsaved card", afterAnUnsavedCard, false],
  ["the read after an unanswered accept", killedWhileAsked, false],
  ["a controller's check of who sent it", killedWhileAsked, true],
] as const;

test.each(READING)(
  "a refused Stop answer during %s releases later mail and is told once Dispatch recovers",
  async (reading, earlier, controllerProcess) =>
    await inRow(async () => {
      const label = `stop-read-refused-${reading.length}`;
      const first = await earlier(`${label}-first`);
      const dispatch = new RecordedDispatch(first.dispatch);
      dispatch.refusesReplies = { status: 403, code: "FORBIDDEN" };
      const read = Promise.withResolvers<void>();
      dispatch.readsWaitFor = read.promise;
      const host = await bootRecordedHost(`${label}-back`, first.journal, { dispatch });
      envoyPluginInterface().roleClaim.controllerProcess = controllerProcess;
      await host.startTurn();
      const stopped = host.give(1, personMail(), { givenAgain: true });
      await until(
        "Dispatch to be asked",
        rowProbe(() => dispatch.reads.length > 0)
      );

      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the refused unknown-outcome reply",
        rowProbe(() => dispatch.refusedReplies.length > 0)
      );
      passStopLimit();
      read.resolve();
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      expect(withdrawn()).toEqual([]);

      const later = host.give(5, sessionMail("later mail"));
      for (let beat = 0; beat < 4; beat += 1) await host.beat();
      expect(host.shown("words later mail")).toHaveLength(1);
      expect(host.settled(later)).toEqual(["done"]);
      await host.startTurn();
      await host.step();
      await host.endTurn();
      await host.beat();
      expect(host.settled(stopped)).toEqual([]);
      expect(dispatch.replies).toEqual([]);
      expect(host.shown(WORDS)).toEqual([]);
      expect(typedRows(first.journal)).toEqual([]);

      dispatch.refusesReplies = undefined;
      await until("the stopped attempt to be told and saved", async () => {
        await host.beat();
        return host.settled(stopped).includes("done");
      });
      expect(host.settled(stopped)).toEqual(["done"]);
      expect(recorded(first.journal)).toBe("stop-not-known");
      expect(dispatch.replies).toEqual([toldNotKnown()]);
      expect(host.shown("words later mail")).toHaveLength(1);
      await host.beat();
      expect(dispatch.replies).toEqual([toldNotKnown()]);
    })()
);

test.each([
  ["a message whose accept got no answer", WORDS, killedWhileAsked],
  ["a shell command that waited behind a picture", RUNLINE, killedWhileQueued],
] as const)(
  "a Stop during a read of %s, which then fails, still counts when it comes again to the same process",
  async (_, body, earlier) =>
    await inRow(async () => {
      const cwd = workDirectory();
      const raw = personMail({ body });
      const label = `stop-read-fails-${body.length}`;
      const first = await earlier(`${label}-first`, raw, cwd);
      const dispatch = new RecordedDispatch(first.dispatch);
      const read = Promise.withResolvers<void>();
      dispatch.readsWaitFor = read.promise;
      dispatch.refusesReplies = { status: 503, code: "UNAVAILABLE" };
      const host = await bootRecordedHost(`${label}-back`, first.journal, { cwd, dispatch });
      await host.startTurn();
      const stopped = host.give(1, raw, { givenAgain: true });
      await until(
        "Dispatch to be asked",
        rowProbe(() => dispatch.reads.length > 0)
      );
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      dispatch.silent = true;
      read.resolve();
      await until(
        "the failed read to send the message back",
        rowProbe(() => {
          passStopLimit();
          return host.settled(stopped).length > 0 && host.stopAnswers().length > 0;
        })
      );
      expect(host.settled(stopped)).toEqual(["nak"]);
      expect(withdrawn()).toEqual([]);

      dispatch.silent = false;
      const asked = dispatch.reads.length;
      const again = host.give(1, raw, { givenAgain: true });
      await until(
        "Dispatch to be asked again",
        rowProbe(() => dispatch.reads.length > asked)
      );
      dispatch.refusesReplies = undefined;
      await until("the stopped message to be told and saved", async () => {
        await host.beat();
        return host.settled(again).length > 0;
      });
      expect(host.settled(again)).toEqual(["done"]);
      expect(host.shown(body)).toEqual([]);
      expect(host.typed).toEqual([]);
      expect(typedRows(first.journal)).toEqual([]);
      expect(runsIn(cwd)).toBe("");
      expect(recorded(first.journal)).toBe("stop-not-known");
      expect(dispatch.replies).toEqual([toldNotKnown()]);
    })()
);

describe("a Stop of a message and its Retry in the other mode, both behind one reply", () => {
  interface Sent {
    readonly dispatch?: RecordedDispatch;
    readonly first?: "aside" | "steer";
    readonly journal?: ConfirmedJournal;
    readonly post?: boolean;
  }

  async function bothQueued(label: string, sent: Sent = {}) {
    const { dispatch = service(), first = "steer", journal, post = false } = sent;
    const host = await bootRecordedHost(label, journal ?? new ConfirmedJournal(), { dispatch });
    await host.startTurn();
    const raw = personMail({ mode: first, post });
    const { inbox } = await bringTo("queued by Oh My Pi", host, 1, raw, RECORDED_MESSAGE);
    const mode = first === "steer" ? "aside" : "steer";
    const retry = host.give(2, personMail({ attempt: 2, mode, post }));
    await until(
      "Oh My Pi to queue the Retry's card",
      rowProbe(() => host.queuedCards() > 0)
    );
    return { host, inbox, retry };
  }

  const stopAnswered = (host: ReturningHost) =>
    until(
      "the Stop's answer",
      rowProbe(() => host.stopAnswers().length > 0)
    );

  const replied = async (host: ReturningHost, count: number): Promise<void> => {
    for (let beat = 0; beat < 20 && host.dispatch.replies.length < count; beat += 1) {
      await host.beat();
      await settle();
    }
    expect(host.dispatch.replies).toHaveLength(count);
  };

  const outcomes = (host: ReturningHost) =>
    [1, 2].map((attempt) => recorded(host.journal(), attempt));

  async function runsOnce(host: RecordedTestHost): Promise<void> {
    await host.startTurn();
    await host.step();
    await host.endTurn();
    await host.beat();
    await host.beat();
  }

  test.each([
    { sent: "a message in steer, then in aside", first: "steer", post: false },
    { sent: "a message in aside, then in steer", first: "aside", post: false },
    { sent: "a direct post in steer, then in aside", first: "steer", post: true },
  ] as const)(
    "names $sent, tells of the first attempt, and neither shows or starts a turn",
    async ({ sent, first, post }) =>
      await inRow(async () => {
        const { host, inbox, retry } = await bothQueued(`both-${sent.length}-${first}`, {
          first,
          post,
        });
        const typedBefore = host.typed.length;
        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await settlement(host, inbox);
        await stopAnswered(host);
        expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
        await settlement(host, retry);
        await replied(host, 1);

        expect(host.queuedCards()).toBe(0);
        await runsOnce(host);
        expect(reached(host)).toBe(0);
        expect(host.typed).toHaveLength(typedBefore);
        expect([inbox, retry].map(host.settled)).toEqual([["done"], ["done"]]);
        expect(outcomes(host)).toEqual(["withdrawn", "withdrawn"]);
        expect(host.dispatch.replies).toEqual([toldWithdrawn(post)]);
      })()
  );

  test(
    "leaves both attempts as not run at Dispatch, and a later start tells nothing more",
    inRow(async () => {
      const { host } = await bothQueued("both-read-back");
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await replied(host, 1);
      host.dispatch.takesStop(withdrawn());

      const back = await comeBack("the process is killed", host, "both-read-back-next");
      await until(
        "Dispatch to be asked for both attempts",
        rowProbe(() => back.dispatch.reads.length > 1)
      );
      await settle();
      expect(back.dispatch.replies).toEqual([]);
      expect(outcomes(back)).toEqual(["withdrawn", "withdrawn"]);
      const url = new URL(`http://dispatch.test/api/v2/messages/${RECORDED_MESSAGE}`);
      expect(await (await back.dispatch.answer(url, undefined))?.json()).toMatchObject({
        message: {
          deliveries: [
            { attempt: 1, state: "failed", error: STOP_WITHDREW },
            { attempt: 2, state: "sent", withdrawn_at: expect.any(String) },
          ],
        },
      });
    })
  );

  test.each([
    { hindered: "the process ends before the reply", isRefused: false },
    { hindered: "Dispatch does not take the reply", isRefused: true },
  ])(
    "tells of the first attempt after the saves and the Stop's answer, and where $hindered the next start does, once",
    async ({ isRefused }) =>
      await inRow(async () => {
        const label = `both-hindered-${isRefused}`;
        const dispatch = service();
        const journal = new ConfirmedJournal();
        const { host, inbox, retry } = await bothQueued(label, { dispatch, journal });
        if (isRefused) dispatch.refusesReplies = { status: 503, code: "UNAVAILABLE" };
        else holdRequest(dispatch, "/reply");
        const answersAtReply: number[] = [];
        const answer = dispatch.answer.bind(dispatch);
        dispatch.answer = (url, init) => {
          if (url.pathname.endsWith("/reply")) answersAtReply.push(host.stopAnswers().length);
          return answer(url, init);
        };
        journal.hold((row) => withdrawnIn([row]).length > 0);
        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await until(
          "the withdrawals to wait for their save",
          rowProbe(() => journal.waiting().length > 0)
        );
        await settle();
        expect(host.stopAnswers()).toEqual([]);
        expect(answersAtReply).toEqual([]);

        journal.release();
        await until(
          "the reply to be asked for",
          rowProbe(() => answersAtReply.length > 0)
        );
        expect(new Set(answersAtReply)).toEqual(new Set([1]));
        expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
        for (const each of [inbox, retry]) await settlement(host, each);
        expect(outcomes(host)).toEqual(["withdrawn", "withdrawn"]);
        expect(dispatch.replies).toEqual([]);
        const later = host.give(5, sessionMail("later mail"));
        await settlement(host, later);
        expect(host.shown("words later mail")).toHaveLength(1);
        dispatch.takesStop(withdrawn());

        const back = await comeBack("the process is killed", host, `${label}-back`);
        await replied(back, 1);
        await settle();
        expect(back.dispatch.replies).toEqual([toldWithdrawn()]);
        expect(outcomes(back)).toEqual(["withdrawn", "withdrawn"]);

        const third = await comeBack("the process is killed", back, `${label}-third`);
        await until(
          "Dispatch to be asked for both attempts",
          rowProbe(() => third.dispatch.reads.length > 1)
        );
        await settle();
        expect(third.dispatch.replies).toEqual([]);
        expect(outcomes(third)).toEqual(["withdrawn", "withdrawn"]);
      })()
  );

  test.each([
    {
      taken: "first attempt",
      tag: RECORDED_MESSAGE,
      named: [RECORDED_MESSAGE],
      ends: ["stop-not-known", "withdrawn"],
      told: [toldNotKnown()],
    },
    {
      taken: "Retry",
      tag: `${RECORDED_MESSAGE}#2`,
      named: [],
      ends: ["withdrawn", "stop-not-known"],
      told: [toldWithdrawn(), toldNotKnown(RECORDED_MESSAGE, false, 2)],
    },
  ])(
    "says not known of the $taken, which a run had taken, and withdrawn only of the other one",
    async ({ taken, tag, named, ends, told }) =>
      await inRow(async () => {
        const label = `both-taken-${taken.length}`;
        const { host, inbox, retry } = await bothQueued(label);
        host.loseQueued(tag);
        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await stopAnswered(host);
        expect(withdrawn()).toEqual(named);
        await replied(host, told.length);
        await runsOnce(host);
        expect(host.dispatch.replies).toHaveLength(told.length);
        expect(host.dispatch.replies).toEqual(expect.arrayContaining([...told]));
        for (const each of [inbox, retry]) await settlement(host, each);
        expect(outcomes(host)).toEqual([...ends]);
        expect(reached(host)).toBe(0);

        const back = await comeBack("the process is killed", host, `${label}-back`);
        const again = [personMail(), personMail({ attempt: 2, mode: "aside" })].map((raw, index) =>
          back.give(index + 1, raw, { givenAgain: true })
        );
        for (const each of again) await settlement(back, each);
        expect(reached(back)).toBe(0);
      })()
  );

  test(
    "says nothing of the first attempt where the agent has read it",
    inRow(async () => {
      const host = await bootRecordedHost("both-read", new ConfirmedJournal(), {
        dispatch: service(),
      });
      await host.startTurn();
      const raw = personMail();
      const { inbox } = await bringTo("queued by Oh My Pi", host, 1, raw, RECORDED_MESSAGE);
      await host.step();
      await settlement(host, inbox);
      const retry = host.give(2, personMail({ attempt: 2, mode: "aside" }));
      await until(
        "Oh My Pi to queue the Retry's card",
        rowProbe(() => host.queuedCards() > 0)
      );
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await stopAnswered(host);
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      await settlement(host, retry);
      await runsOnce(host);
      expect(reached(host)).toBe(1);
      expect(outcomes(host)).toEqual(["conversation", "withdrawn"]);
      expect(host.dispatch.replies).toEqual([]);
    })
  );
});

describe("a Stop where a person's card waits beside another agent's and an issue comment", () => {
  const COMMENT = "77777777-7777-4777-8777-777777777777";
  const retry = personMail({ attempt: 2, mode: "aside" });

  const acceptedBefore = (): RecordedDispatch => {
    const dispatch = service();
    dispatch.storesAccepted(personMail());
    return dispatch;
  };

  const relayAll = (host: RecordedTestHost, delivered = 1): string[] => [
    host.give(1, retry, { givenAgain: delivered > 1 }),
    host.give(2, sessionMail("between agents")),
    host.give(3, issueComment(COMMENT, "On the issue.")),
  ];

  const othersShown = (host: RecordedTestHost): number[] =>
    ["words between agents", "On the issue."].map((words) => host.shown(words).length);

  const queuedCards = (host: RecordedTestHost, count: number) =>
    until(
      `Oh My Pi to queue ${count} cards`,
      rowProbe(() => host.queuedCards() === count)
    );

  test.each([
    { copy: "a first copy", isReturned: false },
    { copy: "one that an earlier process had handed over", isReturned: true },
  ])(
    "takes back only the person's, $copy, and the other two still show",
    async ({ isReturned }) =>
      await inRow(async () => {
        const label = `card-beside-${isReturned}`;
        const dispatch = acceptedBefore();
        let host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
        if (isReturned) {
          await host.startTurn();
          host.give(1, retry);
          await queuedCards(host, 1);
          const kept = host.journal().reopened();
          await host.kill();
          host = await bootRecordedHost(`${label}-back`, kept, {
            dispatch: new RecordedDispatch(dispatch),
          });
        }
        await host.startTurn();
        const inboxes = relayAll(host, isReturned ? 2 : 1);
        await queuedCards(host, 3);
        const withdrawn = await host.pressStop();
        expect(host.queuedCards()).toBe(2);
        await host.abortTurn();
        await until(
          "the Stop's answer",
          rowProbe(() => host.stopAnswers().length > 0)
        );
        expect(withdrawn()).toEqual(isReturned ? [] : [RECORDED_MESSAGE]);

        await host.endTurn();
        for (let beat = 0; beat < 4; beat += 1) await host.beat();
        for (const inbox of inboxes) await settlement(host, inbox);
        expect(inboxes.map(host.settled)).toEqual([["done"], ["done"], ["done"]]);
        expect(reached(host)).toBe(0);
        expect(othersShown(host)).toEqual([1, 1]);
        expect(host.dispatch.replies).toEqual(
          isReturned ? [toldNotKnown(RECORDED_MESSAGE, false, 2)] : []
        );
        expect(recorded(host.journal(), 2)).toBe(isReturned ? "stop-not-known" : "withdrawn");
      })()
  );

  test.each([
    { first: "waits as well", isTaken: false },
    { first: "was taken by a run", isTaken: true },
  ])(
    "ends a message and its corrected version, where the first $first, and the person reads one line",
    async ({ isTaken }) =>
      await inRow(async () => {
        const host = await bootRecordedHost(`card-corrected-${isTaken}`, new ConfirmedJournal(), {
          dispatch: acceptedBefore(),
        });
        await host.startTurn();
        const first = host.give(1, retry);
        await queuedCards(host, 1);
        if (isTaken) host.loseQueued(`${RECORDED_MESSAGE}#2`);
        const corrected = personMail({
          attempt: 2,
          mode: "aside",
          body: "Where is the new dashboard?",
          editedAt: new Date().toISOString(),
          event: "dispatch-send-2-corrected",
        });
        const second = host.give(2, corrected);
        await queuedCards(host, isTaken ? 1 : 2);
        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await until(
          "the Stop's answer",
          rowProbe(() => host.stopAnswers().length > 0)
        );
        expect(withdrawn()).toEqual(isTaken ? [] : [RECORDED_MESSAGE]);

        await host.endTurn();
        for (let beat = 0; beat < 4; beat += 1) await host.beat();
        for (const inbox of [first, second]) await settlement(host, inbox);
        expect([first, second].map(host.settled)).toEqual([["done"], ["done"]]);
        expect(host.queuedCards()).toBe(0);
        expect(reached(host)).toBe(0);
        expect(host.shown("Where is the new dashboard?")).toEqual([]);
        expect(host.dispatch.replies).toEqual(
          isTaken ? [toldNotKnown(RECORDED_MESSAGE, false, 2)] : []
        );
      })()
  );

  test(
    "tells the person on an Oh My Pi that keeps no tag on a card that the outcome is not known, and a card that the abort drops still shows",
    inRow(async () => {
      const host = await bootRecordedHost("card-untagged", new ConfirmedJournal(), {
        dispatch: acceptedBefore(),
        dropsCardTags: true,
      });
      await host.startTurn();
      const inbox = host.give(1, retry);
      await queuedCards(host, 1);
      const withdrawn = await host.pressStop();
      host.dropQueuedCards();
      await host.abortTurn();
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      expect(withdrawn()).toEqual([]);

      for (let beat = 0; beat < 4; beat += 1) {
        await host.beat();
        await settle();
      }
      expect(reached(host)).toBe(1);
      expect(host.dispatch.replies).toEqual([toldNotKnown(RECORDED_MESSAGE, false, 2)]);
      await settlement(host, inbox);
      expect(recorded(host.journal(), 2)).toBe("stop-not-known");
    })
  );

  async function allRead(label: string, dropsCardTags = false) {
    const host = await bootRecordedHost(label, new ConfirmedJournal(), {
      dispatch: acceptedBefore(),
      dropsCardTags,
      mode: "rpc",
    });
    for (const inbox of relayAll(host)) await settlement(host, inbox);
    expect(reached(host)).toBe(1);
    expect(othersShown(host)).toEqual([1, 1]);
    return host;
  }

  async function stopTurn(
    host: RecordedTestHost,
    request: Parameters<RecordedTestHost["startTurn"]>[0]
  ): Promise<void> {
    await host.startTurn(request);
    const withdrawn = await host.pressStop();
    await host.abortTurn();
    await until(
      "the Stop's answer",
      rowProbe(() => host.stopAnswers().length > 0)
    );
    expect(withdrawn()).toEqual([]);
    await settle();
  }

  test.each([
    { request: "not sent", told: [toldNotKnown(RECORDED_MESSAGE, false, 2)] },
    { request: "announced", told: [] },
    { request: "answered", told: [] },
  ] as const)(
    "with all three in the conversation and the next request $request, says not known only of a person's that no request carried",
    async ({ request, told }) =>
      await inRow(async () => {
        const host = await allRead(`card-stands-${request.length}`);
        await stopTurn(host, request);
        await until(
          "the person to be told",
          rowProbe(() => host.dispatch.replies.length >= told.length)
        );
        expect(host.dispatch.replies).toEqual([...told]);

        await stopTurn(host, "not sent");
        expect(host.dispatch.replies).toHaveLength(told.length);
        expect(reached(host)).toBe(1);
        expect(othersShown(host)).toEqual([1, 1]);
        expect(recorded(host.journal(), 2)).toBe("conversation");
      })()
  );

  test(
    "says nothing of a card that no request carried on an Oh My Pi that cannot take a card back",
    inRow(async () => {
      const host = await allRead("card-stands-untagged", true);
      await stopTurn(host, "not sent");
      for (let beat = 0; beat < 4; beat += 1) {
        await host.beat();
        await settle();
      }
      expect(host.dispatch.replies).toEqual([]);
      expect(recorded(host.journal(), 2)).toBe("conversation");
    })
  );

  test.each([
    {
      refusal: { status: 503, code: "UNAVAILABLE" },
      ends: "once Dispatch answers",
      told: [toldNotKnown(RECORDED_MESSAGE, false, 2)],
    },
    { refusal: { status: 403, code: "FORBIDDEN" }, ends: "no more once it refuses", told: [] },
  ] as const)(
    "says not known of a card in the conversation $ends ($refusal.code)",
    async ({ refusal, told }) =>
      await inRow(async () => {
        const host = await allRead(`card-stands-${refusal.status}`);
        const { dispatch } = host;
        dispatch.refusesReplies = refusal;
        await stopTurn(host, "not sent");
        await until(
          "Dispatch to refuse the reply",
          rowProbe(() => dispatch.refusedReplies.length > 0)
        );
        await settle();
        dispatch.refusesReplies = undefined;
        for (let beat = 0; beat < 4; beat += 1) {
          await host.beat();
          await settle();
        }
        await until("the person to be told", async () => {
          await host.beat();
          return dispatch.replies.length >= told.length;
        });
        expect(dispatch.replies).toEqual([...told]);
      })()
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
