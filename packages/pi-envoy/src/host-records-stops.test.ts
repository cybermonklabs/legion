import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { STOP_NOT_SAVED_COMMAND, STOP_WITHDREW } from "@legion/pi-shared/stop-told";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  type PersonMail,
  personMail,
  RECORDED_MESSAGE,
  sessionMail,
} from "../test/confirmed-host";
import { rowLogSink, rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  bringTo,
  comeBack,
  cutShort,
  giveCardAtStep,
  holdRequest,
  issueComment,
  leftOut,
  MINUTE,
  names,
  PICTURED,
  type Place,
  passStopLimit,
  pictured,
  queueAnotherFirst,
  type RecordedTestHost,
  type Return,
  RUNLINE,
  reached,
  recorded,
  runsIn,
  service,
  settlement,
  toldNotKnown,
  toldOnceSaved,
  toldWithdrawn,
  typedRows,
  useRecordedRows,
  WORDS,
} from "../test/recorded-rows";
import { attemptsIn, withdrawnIn } from "../test/stored-records";

useRecordedRows({ holdsStops: true });

const workDirectory = temporaryDirectories("host-records-");

function loseAccept(dispatch: RecordedDispatch, attempt: number) {
  const answer = dispatch.answer.bind(dispatch);
  const lost = Promise.withResolvers<void>();
  let isAsked = false;
  dispatch.answer = (url, init) => {
    if (!url.pathname.includes(`/deliveries/${attempt}/`)) return answer(url, init);
    isAsked = true;
    const key = new Headers(init?.headers).get("Idempotency-Key") ?? "";
    const refusal = { code: "UNAUTHENTICATED", error: "the token is not accepted" };
    const answered = { status: 401, headers: { "Idempotency-Key": key } };
    return lost.promise.then(() => Response.json(refusal, answered));
  };
  return { isAsked: () => isAsked, lose: () => lost.resolve() };
}

async function onlyRetryShows(host: RecordedTestHost, inbox: string, raw: string): Promise<void> {
  const journal = host.journal();
  await settlement(host, inbox);
  await toldOnceSaved(host);
  expect(host.settled(inbox)).toEqual(["done"]);
  expect(recorded(journal)).toBe("stop-not-known");
  const again = host.give(1, raw, { givenAgain: true });
  await settlement(host, again);
  expect(host.settled(again)).toEqual(["done"]);
  expect(typedRows(journal)).toEqual([]);
  expect(host.shown(WORDS)).toEqual([]);

  const retry = host.give(20, personMail({ attempt: 2 }));
  await settlement(host, retry);
  expect(host.settled(retry)).toEqual(["done"]);
  expect(typedRows(journal)).toHaveLength(1);
  expect(host.shown(WORDS)).toEqual([]);
  expect(recorded(journal, 2)).toBe("conversation");
  expect(recorded(journal)).toBe("stop-not-known");
  expect(host.dispatch.replies).toEqual([toldNotKnown()]);
}

async function queueCard(host: RecordedTestHost, raw = personMail()): Promise<string> {
  const inbox = host.give(1, raw);
  await until(
    "Oh My Pi to queue the card",
    rowProbe(() => host.queuedCards() > 0)
  );
  return inbox;
}

async function stopNamesNothing(host: RecordedTestHost): Promise<void> {
  const withdrawn = await host.pressStop();
  await host.abortTurn();
  await until(
    "the Stop's answer",
    rowProbe(() => host.stopAnswers().length > 0)
  );
  expect(withdrawn()).toEqual([]);
}

async function stopsWithALostMessage(label: string, dispatch: RecordedDispatch, raw: string) {
  const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
  await host.startTurn();
  const { inbox } = await bringTo("queued by Oh My Pi", host, 1, raw, RECORDED_MESSAGE);
  host.loseQueued(RECORDED_MESSAGE);
  await stopNamesNothing(host);
  return { host, inbox };
}

describe("the notice of a Stop whose message has no known end", () => {
  test(
    "is stored once at Dispatch where the process is killed while the notice is on its way",
    inRow(async () => {
      const raw = personMail();
      const dispatch = service();
      const answer = dispatch.answer.bind(dispatch);
      const held = Promise.withResolvers<void>();
      let sent = 0;
      dispatch.answer = (url, init) => {
        if (!url.pathname.endsWith("/reply")) return answer(url, init);
        sent += 1;
        return held.promise.then(() => answer(url, init) ?? Response.error());
      };
      const { host } = await stopsWithALostMessage("stop-notice-killed", dispatch, raw);
      await until(
        "the notice to be on its way",
        rowProbe(() => sent === 1)
      );
      const kept = host.journal().reopened();
      await host.kill();

      const back = await bootRecordedHost("stop-notice-killed-back", kept, { dispatch });
      await until(
        "the notice to be sent again",
        rowProbe(() => sent === 2)
      );
      held.resolve();
      const again = back.give(1, raw, { givenAgain: true });
      await settlement(back, again);
      expect(back.settled(again)).toEqual(["done"]);
      expect(dispatch.replies).toEqual([toldNotKnown()]);
      expect(recorded(back.journal())).toBe("stop-not-known");
      expect(back.shown(WORDS)).toEqual([]);
    })
  );

  test(
    "is sent again under a new key where Dispatch refused it",
    inRow(async () => {
      const dispatch = service();
      dispatch.keepsRefusals = true;
      dispatch.refusesReplies = { status: 403, code: "FORBIDDEN" };
      const { host, inbox } = await stopsWithALostMessage(
        "stop-notice-refused",
        dispatch,
        personMail()
      );
      await until(
        "Dispatch to refuse the notice",
        rowProbe(() => dispatch.refusedReplies.length > 0)
      );

      dispatch.refusesReplies = undefined;
      await until("the notice to be sent again", async () => {
        await host.beat();
        return dispatch.replies.length > 0;
      });
      expect(dispatch.replies).toEqual([toldNotKnown()]);
      await settlement(host, inbox);
      expect(recorded(host.journal())).toBe("stop-not-known");
    })
  );
});

describe("a Stop meets a person's message that waits as a card", () => {
  test(
    "the person whose comment on an issue waits as a card is not told",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-card-comment", journal, { dispatch: service() });
      await host.startTurn();
      const comment = "77777777-7777-4777-8777-777777777777";
      const inbox = await queueCard(host, issueComment(comment, WORDS));
      await stopNamesNothing(host);
      expect(host.dispatch.replies).toEqual([]);

      await host.endTurn();
      await settlement(host, inbox);
      expect(host.shown(WORDS)).toHaveLength(1);
      expect(recorded(journal, 1, comment)).toBe("conversation");
    })
  );
});

describe("a Stop says only what it knows", () => {
  test(
    "a message is named as withdrawn once its withdrawal is saved, and a restart does not run it",
    inRow(async () => {
      const raw = personMail();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-withdrawn", journal);
      await host.startTurn();
      const inbox = host.give(1, raw);
      await until(
        "the host to queue the message",
        rowProbe(() => host.queued(RECORDED_MESSAGE))
      );

      journal.hold((row) => row.type === "custom");
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      expect(withdrawn()).toEqual([]);
      expect(host.settled(inbox)).toEqual([]);

      journal.release();
      await settlement(host, inbox);
      await until(
        "the Stop to name the message",
        rowProbe(() => withdrawn().length > 0)
      );
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(recorded(journal)).toBe("withdrawn");
      expect(host.dispatch.replies).toEqual([]);
      expect(typedRows(journal)).toEqual([]);
      expect(host.shown(WORDS)).toEqual([]);
      const dispatch = new RecordedDispatch(host.dispatch);
      const kept = journal.reopened();
      await host.kill();

      const restarted = await bootRecordedHost("stop-restarted", kept, { dispatch });
      const again = restarted.give(1, raw, { givenAgain: true });
      await settlement(restarted, again);
      expect(restarted.settled(again)).toEqual(["done"]);
      expect(restarted.typed).toEqual([]);
      expect(restarted.shown("Where is the dashboard?")).toEqual([]);
    })
  );

  test.each<Place>(["queued by Oh My Pi", "not yet handed to Oh My Pi"])(
    "a message %s is told as not known once the store that did not save its withdrawal in time answers",
    async (place) =>
      await inRow(async () => {
        const raw = personMail({ body: PICTURED });
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`stop-store-down-${place.length}`, journal);
        await host.startTurn();
        const { inbox, letGo } = await bringTo(place, host, 1, raw, RECORDED_MESSAGE);

        journal.fail(new Error("the journal's store did not answer"));
        await host.pressStop();
        await host.abortTurn();
        await leftOut(host);
        expect(host.settled(inbox)).toEqual([]);
        expect(recorded(journal)).toBeUndefined();

        letGo();
        journal.fail(undefined);
        await onlyRetryShows(host, inbox, raw);
      })()
  );

  test.each<Place>(["queued by Oh My Pi", "not yet handed to Oh My Pi"])(
    "a message %s whose withdrawal is on its way when the Stop is answered ends as not known too",
    async (place) =>
      await inRow(async () => {
        const raw = personMail({ body: PICTURED });
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`stop-save-under-way-${place.length}`, journal);
        await host.startTurn();
        const { inbox, letGo } = await bringTo(place, host, 1, raw, RECORDED_MESSAGE);

        journal.hold((row) => row.type === "custom");
        await host.pressStop();
        await host.abortTurn();
        await until(
          "the withdrawal's save to be under way",
          rowProbe(() => withdrawnIn(journal.waiting()).length > 0)
        );
        await leftOut(host);
        expect(withdrawnIn(journal.waiting())).toEqual([RECORDED_MESSAGE]);
        expect(host.settled(inbox)).toEqual([]);

        letGo();
        journal.release();
        await onlyRetryShows(host, inbox, raw);
        expect(withdrawnIn(journal.rows)).toEqual([RECORDED_MESSAGE]);
      })()
  );

  test(
    "of a queued message and one not yet handed over, each is named or told by its own save",
    inRow(async () => {
      const later = "55555555-5555-4555-8555-555555555555";
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-both-places", journal);
      await host.startTurn();
      const first = await bringTo("queued by Oh My Pi", host, 1, personMail(), RECORDED_MESSAGE);
      const second = await bringTo(
        "not yet handed to Oh My Pi",
        host,
        2,
        personMail({ body: PICTURED, message: later, event: "dispatch-later" }),
        later
      );

      journal.hold((row) => withdrawnIn([row]).includes(later));
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await settlement(host, first.inbox);
      await until(
        "the Stop's answer",
        rowProbe(() => {
          passStopLimit();
          return host.stopAnswers().length > 0;
        })
      );
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      expect(host.dispatch.replies).toEqual([]);
      expect(host.settled(first.inbox)).toEqual(["done"]);
      expect(host.settled(second.inbox)).toEqual([]);

      second.letGo();
      journal.release();
      await settlement(host, second.inbox);
      expect(host.settled(second.inbox)).toEqual(["done"]);
      await until("the person to be told of the withdrawal that was saved late", async () => {
        await host.beat();
        return host.dispatch.replies.length > 0;
      });
      expect(recorded(journal)).toBe("withdrawn");
      expect(recorded(journal, 1, later)).toBe("stop-not-known");
      expect(host.dispatch.replies).toEqual([toldNotKnown(later)]);
      expect(typedRows(journal)).toEqual([]);
    })
  );

  test(
    "a message that waits for records nobody can read is told as not known once they answer",
    inRow(async () => {
      const raw = personMail();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-unreadable", journal);
      await host.startTurn();
      journal.failReads(() => true);
      const inbox = host.give(1, raw);
      await until(
        "the message to wait for the records",
        rowProbe(() => journal.refusals() > 0)
      );

      await host.pressStop();
      await host.abortTurn();
      await leftOut(host);
      expect(host.settled(inbox)).toEqual([]);

      journal.failReads(undefined);
      await onlyRetryShows(host, inbox, raw);
      expect(host.dispatch.accepts).toEqual([`${RECORDED_MESSAGE}#2`]);
    })
  );

  test(
    "a message that waits for unreadable records is named as withdrawn once they answer in time",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-readable-in-time", journal);
      await host.startTurn();
      journal.failReads(() => true);
      const inbox = host.give(1, personMail());
      await until(
        "the message to wait for the records",
        rowProbe(() => journal.refusals() > 0)
      );

      const withdrawn = await host.pressStop();
      journal.failReads(undefined);
      await host.abortTurn();
      await settlement(host, inbox);
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      expect(recorded(journal)).toBe("withdrawn");
      expect(host.dispatch.replies).toEqual([]);
      expect(host.dispatch.accepts).toEqual([]);
      expect(typedRows(journal)).toEqual([]);
      expect(host.shown(WORDS)).toEqual([]);
    })
  );

  test(
    "a message whose acceptance waits for its record is told as not known, and Dispatch is not asked to accept it",
    inRow(async () => {
      const raw = personMail();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-attempt-unsaved", journal);
      await host.startTurn();
      journal.hold((row) => row.type === "custom");
      const inbox = host.give(1, raw);
      await until(
        "the message to wait for the record of its attempt",
        rowProbe(() => attemptsIn(journal.waiting()).length > 0)
      );

      await host.pressStop();
      await host.abortTurn();
      await leftOut(host);
      expect(host.settled(inbox)).toEqual([]);

      journal.release();
      await onlyRetryShows(host, inbox, raw);
      expect(host.dispatch.accepts).toEqual([`${RECORDED_MESSAGE}#2`]);
    })
  );

  test(
    "each person's message behind the first that waits for unreadable records is told, and other mail still shows",
    inRow(async () => {
      const later = "55555555-5555-4555-8555-555555555555";
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-unreadable-many", journal);
      await host.startTurn();
      journal.failReads(() => true);
      const mail = host.give(1, sessionMail("in front"));
      const first = host.give(2, personMail());
      const second = host.give(3, personMail({ message: later, event: "dispatch-later" }));
      await until(
        "the first frame to wait for the records",
        rowProbe(() => journal.refusals() > 0)
      );
      await settle();

      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the Stop's answer",
        rowProbe(() => {
          passStopLimit();
          return host.stopAnswers().length > 0;
        })
      );
      expect(withdrawn()).toEqual([]);
      expect(host.dispatch.replies).toEqual([]);

      journal.failReads(undefined);
      for (const inbox of [mail, first, second]) await settlement(host, inbox);
      expect([mail, first, second].map(host.settled)).toEqual([["done"], ["done"], ["done"]]);
      await until("the person to be told of both messages", async () => {
        await host.beat();
        return host.dispatch.replies.length > 1;
      });
      expect(host.dispatch.replies).toHaveLength(2);
      expect(host.dispatch.replies).toContainEqual(toldNotKnown());
      expect(host.dispatch.replies).toContainEqual(toldNotKnown(later));
      expect(recorded(journal)).toBe("stop-not-known");
      expect(recorded(journal, 1, later)).toBe("stop-not-known");
      expect(host.shown("words in front")).toHaveLength(1);
      expect(typedRows(journal)).toEqual([]);
    })
  );

  test.each<readonly [string, PersonMail, PersonMail]>([
    ["a message", {}, {}],
    ["a direct post", { post: true }, {}],
    ["a message whose Retry has new words", {}, { body: "Where is the new dashboard?" }],
  ])(
    "both attempts of %s are told once, when neither the store nor Dispatch took the first try at the Stop",
    async (kind, mail, corrected) =>
      await inRow(async () => {
        const journal = new ConfirmedJournal();
        const dispatch = service();
        const host = await bootRecordedHost(`stop-two-attempts-${kind.length}`, journal, {
          dispatch,
        });
        await host.startTurn();
        const queued = "queued by Oh My Pi";
        const { inbox } = await bringTo(queued, host, 1, personMail(mail), RECORDED_MESSAGE);
        const silence = () => journal.fail(new Error("the journal's store did not answer"));
        const isCorrected = corrected.body !== undefined;
        if (isCorrected) silence();
        const editedAt = new Date().toISOString();
        const retry = host.give(
          2,
          personMail({ ...mail, ...corrected, ...(isCorrected && { editedAt }), attempt: 2 })
        );
        await settle();

        silence();
        dispatch.refusesReplies = { status: 503, code: "UNAVAILABLE" };
        await host.pressStop();
        await host.abortTurn();
        await leftOut(host);
        expect([inbox, retry].map(host.settled)).toEqual([[], []]);

        journal.fail(undefined);
        for (const each of [inbox, retry]) await settlement(host, each);
        expect([inbox, retry].map(host.settled)).toEqual([["done"], ["done"]]);
        await until("both tellings to fail", async () => {
          await host.beat();
          return dispatch.refusedReplies.length > 1;
        });
        dispatch.refusesReplies = undefined;
        await until("both attempts to be told", async () => {
          await host.beat();
          return dispatch.replies.length > 1;
        });
        await host.beat();
        expect(dispatch.replies.map(({ body }) => body.attempt).toSorted()).toEqual([1, 2]);
        expect([1, 2].map((attempt) => recorded(journal, attempt))).toEqual([
          "stop-not-known",
          "stop-not-known",
        ]);
        expect(typedRows(journal)).toEqual([]);
        expect(host.shown("dashboard")).toEqual([]);
      })()
  );

  const HEARTBEAT = "a heartbeat ends it in time";
  const NO_HEARTBEAT = "the Retry waits behind it for too long";
  const NOT_SAVED = "the Retry's withdrawal is not saved in time";
  test.each([
    { first: "is lost by Oh My Pi", end: HEARTBEAT, named: [], told: [1, 2] },
    { first: "is lost by Oh My Pi", end: NO_HEARTBEAT, named: [], told: [1, 2] },
    { first: "is withdrawn", end: NOT_SAVED, named: [], told: [1, 2] },
  ])(
    "a Stop speaks of the newest attempt, as Dispatch does: the first $first, and $end",
    async ({ end, named, told }) =>
      await inRow(async () => {
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`stop-names-${end.length}`, journal, {
          dispatch: service(),
        });
        await host.startTurn();
        const queued = "queued by Oh My Pi";
        const { inbox } = await bringTo(queued, host, 1, personMail(), RECORDED_MESSAGE);
        const later = host.give(2, personMail({ attempt: 2 }));
        await settle();
        if (end !== NOT_SAVED) host.loseQueued(RECORDED_MESSAGE);
        else {
          journal.hold(
            (row) => withdrawnIn([row]).length > 0 && JSON.stringify(row).includes('"attempt":2')
          );
        }

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        if (end === NOT_SAVED) {
          await until(
            "the first withdrawal to be saved and the Retry's to wait",
            rowProbe(
              () => recorded(journal) === "withdrawn" && withdrawnIn(journal.waiting()).length > 0
            )
          );
        }
        if (end !== HEARTBEAT) passStopLimit();
        await until("the Stop's answer", async () => {
          if (end === HEARTBEAT) await host.beat();
          return host.stopAnswers().length > 0;
        });
        expect(withdrawn()).toEqual(named);

        journal.release();
        await until("both attempts to end", async () => {
          await host.beat();
          return [inbox, later].every((each) => host.settled(each).length > 0);
        });
        expect([inbox, later].map(host.settled)).toEqual([["done"], ["done"]]);
        await until("each attempt to be told", async () => {
          await host.beat();
          return host.dispatch.replies.length >= told.length;
        });
        expect(host.dispatch.replies.map(({ body }) => body.attempt).toSorted()).toEqual([...told]);
        const first = host.dispatch.replies.find(({ body }) => body.attempt === 1);
        expect(first).toEqual(end === NOT_SAVED ? toldWithdrawn() : toldNotKnown());
      })()
  );

  test.each<Return>(["the process is killed", "the session is left and opened again"])(
    "a message that Oh My Pi lost before a Stop stays away where %s before the next heartbeat, and its person is told once",
    async (way) =>
      await inRow(async () => {
        const raw = personMail();
        const label = `stop-lost-${way.length}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch: service() });
        await host.startTurn();
        await bringTo("queued by Oh My Pi", host, 1, raw, RECORDED_MESSAGE);
        host.loseQueued(RECORDED_MESSAGE);
        const withdrawn = await host.pressStop();
        expect(withdrawn()).toEqual([]);

        const back = await comeBack(way, host, `${label}-back`);
        const again = back.give(1, raw, { givenAgain: true });
        await settlement(back, again);
        expect(back.settled(again)).toEqual(["done"]);
        expect(reached(back)).toBe(0);
        expect(recorded(back.journal())).toBe("stop-not-known");
        expect(back.dispatch.replies).toEqual([toldNotKnown()]);
      })()
  );

  test.each(["accepts it", "refuses it", "is still asked when the process is killed"] as const)(
    "a Stop takes back a message's Retry that Dispatch is asked for, and it stays away where Dispatch %s",
    async (end) =>
      await inRow(async () => {
        const dispatch = service();
        dispatch.oncePerMessage = end === "refuses it";
        const label = `stop-take-${end.length}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
        await host.startTurn();
        const queued = "queued by Oh My Pi";
        const { inbox } = await bringTo(queued, host, 1, personMail(), RECORDED_MESSAGE);
        const held = holdRequest(dispatch, "/accept");
        const raw = personMail({ attempt: 2, mode: "aside" });
        const retry = host.give(2, raw);
        await until("Dispatch to be asked for the Retry", rowProbe(held.isAsked));

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        for (const each of [inbox, retry]) await settlement(host, each);
        expect([inbox, retry].map(host.settled)).toEqual([["done"], ["done"]]);
        expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
        await until(
          "the person to be told of the first attempt",
          rowProbe(() => dispatch.replies.length > 0)
        );

        const isKilled = end === "is still asked when the process is killed";
        if (!isKilled) held.letGo();
        dispatch.takesStop(withdrawn());
        const at = isKilled ? await comeBack("the process is killed", host, `${label}-back`) : host;
        const again = at.give(2, raw, { givenAgain: true });
        await settlement(at, again);
        expect(at.settled(again)).toEqual(["done"]);
        await at.beat();
        expect(reached(at)).toBe(0);
        expect(dispatch.replies).toEqual([toldWithdrawn()]);
        if (at !== host) expect(at.dispatch.replies).toEqual([]);
        held.letGo();
      })()
  );

  test(
    "a Stop names a message whose Retry was made after the press, and the Retry shows",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const dispatch = service();
      const host = await bootRecordedHost("stop-retry-after", journal, { dispatch });
      await host.startTurn();
      const { inbox } = await bringTo(
        "queued by Oh My Pi",
        host,
        1,
        personMail(),
        RECORDED_MESSAGE
      );
      journal.hold((row) => withdrawnIn([row]).length > 0);
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the withdrawal to wait for its save",
        rowProbe(() => journal.waiting().length > 0)
      );
      const issuedAt = Date.now() + MINUTE;
      const retry = host.give(2, personMail({ attempt: 2, mode: "aside", issuedAt }));
      await settle();
      journal.release();
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      for (const each of [inbox, retry]) await settlement(host, each);
      expect([inbox, retry].map(host.settled)).toEqual([["done"], ["done"]]);
      expect(reached(host)).toBe(1);
    })
  );

  test.each<{
    readonly newest: string;
    readonly mail: PersonMail;
    readonly card?: true;
  }>([
    {
      newest: "has a Retry in the other mode, as a card",
      mail: { attempt: 2, mode: "aside" },
      card: true,
    },
    { newest: "has a Retry as a side question, answered", mail: { attempt: 2, mode: "btw" } },
  ])(
    "a Stop that takes a message back does not name it where the agent $newest",
    async ({ newest, mail, card }) =>
      await inRow(async () => {
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`stop-seen-${newest.length}`, journal, {
          dispatch: service(),
          runEphemeralTurn: async () => ({ replyText: "On the wall." }),
        });
        await host.startTurn();
        if (card) await queueAnotherFirst(host);
        const queued = "queued by Oh My Pi";
        const { inbox } = await bringTo(queued, host, 1, personMail(), RECORDED_MESSAGE);
        const later = host.give(2, personMail(mail));
        if (card) await giveCardAtStep(host);
        await settlement(host, later);

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await settlement(host, inbox);
        await until(
          "the Stop's answer",
          rowProbe(() => host.stopAnswers().length > 0)
        );
        expect(withdrawn()).toEqual([]);
        await host.endTurn();
        await settlement(host, later);
        expect([inbox, later].map(host.settled)).toEqual([["done"], ["done"]]);
        const told = [...(mail.mode === "btw" ? [[2, undefined]] : []), [1, STOP_WITHDREW]];
        await until(
          "Dispatch to hear of each attempt",
          rowProbe(() => host.dispatch.replies.length >= told.length)
        );
        await settle();
        expect(host.dispatch.replies.map(({ body }) => [body.attempt, body.error])).toEqual(told);
        expect(typedRows(journal).filter((row) => names(row, RECORDED_MESSAGE))).toEqual([]);
      })()
  );

  test(
    "a Stop does not name a message whose Retry the agent had before a restart",
    inRow(async () => {
      const first = personMail();
      const host = await bootRecordedHost("stop-seen-before", new ConfirmedJournal(), {
        dispatch: service(),
      });
      await host.startTurn();
      await queueAnotherFirst(host);
      await bringTo("queued by Oh My Pi", host, 1, first, RECORDED_MESSAGE);
      const retry = host.give(2, personMail({ attempt: 2, mode: "aside" }));
      await giveCardAtStep(host);
      await settlement(host, retry);

      const back = await comeBack("the process is killed", host, "stop-seen-back");
      await back.startTurn();
      const reading = Promise.withResolvers<void>();
      back.dispatch.readsWaitFor = reading.promise;
      const again = back.give(1, first, { givenAgain: true });
      await until(
        "Dispatch to be read for the message",
        rowProbe(() => back.dispatch.reads.length > 0)
      );
      const withdrawn = await back.pressStop();
      await back.abortTurn();
      await settlement(back, again);
      await until(
        "the Stop's answer",
        rowProbe(() => back.stopAnswers().length > 0)
      );
      reading.resolve();
      expect(withdrawn()).toEqual([]);
      expect(recorded(back.journal())).toBe("withdrawn");
      await until(
        "the person to be told of the first attempt",
        rowProbe(() => back.dispatch.replies.length > 0)
      );
      expect(back.dispatch.replies).toEqual([toldWithdrawn()]);
    })
  );

  test(
    "a Stop names a message whose Retry it takes back, where the agent has the first attempt",
    inRow(async () => {
      const dispatch = service();
      dispatch.oncePerMessage = false;
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-seen-first", journal, { dispatch });
      await settlement(host, host.give(1, personMail()));
      expect(typedRows(journal)).toHaveLength(1);
      await host.startTurn();
      const retry = personMail({ attempt: 2, mode: "aside" });
      const { inbox } = await bringTo("queued by Oh My Pi", host, 2, retry, RECORDED_MESSAGE);

      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await settlement(host, inbox);
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      expect(typedRows(journal)).toHaveLength(1);
      await settle();
      expect(dispatch.replies).toEqual([]);
    })
  );

  test(
    "a message that the records already show is neither named nor told when it comes again before a Stop",
    inRow(async () => {
      const raw = personMail();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-already-shown", journal);
      const shown = host.give(1, raw);
      await settlement(host, shown);
      await host.startTurn();
      journal.failReads(() => true);
      const again = host.give(1, raw, { givenAgain: true });
      await until(
        "the message to wait for the records",
        rowProbe(() => journal.refusals() > 0)
      );

      const withdrawn = await host.pressStop();
      journal.failReads(undefined);
      await host.abortTurn();
      await settlement(host, again);
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      expect(withdrawn()).toEqual([]);
      expect(host.dispatch.replies).toEqual([]);
      expect(recorded(journal)).toBe("conversation");
      expect(typedRows(journal)).toHaveLength(1);
    })
  );

  test.each([
    ["before", "stop-not-known"],
    ["after", "withdrawn"],
  ] as const)(
    "a shell command that waits for unreadable records %s Dispatch accepts it ends as %s at a Stop, and only a Retry runs it",
    async (when, outcome) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const runs = join(cwd, "runs");
        const body = "!echo run >> runs";
        const journal = new ConfirmedJournal();
        const dispatch = new RecordedDispatch();
        const host = await bootRecordedHost(`stop-command-${when}`, journal, { cwd, dispatch });
        await host.startTurn();
        journal.failReads(() => when === "before" || dispatch.accepts.length > 0);
        const inbox = host.give(1, personMail({ body }));
        await until(
          "the command to wait for the records",
          rowProbe(() => journal.refusals() > 0)
        );

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        if (outcome === "stop-not-known") await leftOut(host);
        journal.failReads(undefined);
        if (outcome === "withdrawn") {
          await until(
            "the Stop to name the command",
            rowProbe(() => withdrawn().length > 0)
          );
          expect(host.dispatch.replies).toEqual([]);
        }
        await settlement(host, inbox);
        if (outcome === "stop-not-known") await toldOnceSaved(host);
        expect(recorded(journal)).toBe(outcome);
        expect(existsSync(runs)).toBe(false);

        const retry = host.give(2, personMail({ attempt: 2, body }));
        await settlement(host, retry);
        expect(host.settled(retry)).toEqual(["done"]);
        expect(readFileSync(runs, "utf8")).toBe("run\n");
      })()
  );

  const BEHIND = "behind another message's picture";
  const FOUND_LATE = "behind a picture, and that only Dispatch knows as a command,";
  const READ = "for the read of its whole text";
  const CHECKED = "for a controller's check of who sent it";
  test.each([BEHIND, FOUND_LATE, READ, CHECKED])(
    "a shell command that waits %s is taken back by a Stop, a corrected copy of it does not run either, and only its Retry runs",
    async (place) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const journal = new ConfirmedJournal();
        const dispatch = new RecordedDispatch();
        const label = `stop-command-waits-${place.length}`;
        const host = await bootRecordedHost(label, journal, { cwd, dispatch });
        await host.startTurn();
        const isRead = place === READ || place === CHECKED;
        envoyPluginInterface().roleClaim.controllerProcess = place === CHECKED;
        const held = holdRequest(dispatch, isRead ? RECORDED_MESSAGE : "first-shot");
        if (!isRead) {
          host.give(1, pictured("first-shot"));
          await until("the picture to be asked for", rowProbe(held.isAsked));
        }
        const raw = personMail({ body: place === FOUND_LATE ? WORDS : RUNLINE });
        const inbox = host.give(2, place === READ ? cutShort(raw) : raw);
        dispatch.stores(personMail({ body: RUNLINE }));
        if (isRead) await until("the command to wait", rowProbe(held.isAsked));
        await settle();
        expect(host.settled(inbox)).toEqual([]);

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await until(
          "the Stop to name the command",
          rowProbe(() => withdrawn().includes(RECORDED_MESSAGE))
        );
        held.letGo();
        await settlement(host, inbox);
        await settle();
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(recorded(journal)).toBe("withdrawn");
        const editedAt = new Date().toISOString();
        const copy = host.give(8, personMail({ body: RUNLINE, editedAt, event: "corrected" }));
        await settlement(host, copy);
        expect(host.settled(copy)).toEqual(["done"]);
        expect(runsIn(cwd)).toBe("");
        expect(dispatch.replies).toEqual([]);

        const retry = host.give(9, personMail({ attempt: 2, body: RUNLINE }));
        await settlement(host, retry);
        expect(host.settled(retry)).toEqual(["done"]);
        expect(runsIn(cwd)).toBe("run\n");
      })()
  );

  test.each([
    { end: "accepts it", isKilled: false, told: [] },
    { end: "is still asked when the process is killed", isKilled: true, told: [1] },
  ])(
    "a shell command that Dispatch is asked for when a Stop comes does not run where Dispatch $end, and only its Retry runs",
    async ({ isKilled, told }) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const raw = personMail({ body: RUNLINE });
        const dispatch = new RecordedDispatch();
        const label = `stop-command-asked-${isKilled}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { cwd, dispatch });
        await host.startTurn();
        const held = holdRequest(dispatch, "/accept");
        const inbox = host.give(1, raw);
        await until("Dispatch to be asked for the command", rowProbe(held.isAsked));

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await until(
          "the Stop to name the command",
          rowProbe(() => withdrawn().length > 0)
        );
        expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
        const later = isKilled ? new RecordedDispatch(dispatch) : dispatch;
        const kept = host.journal().reopened();
        if (isKilled) host.journal().leave();
        const at = isKilled
          ? await bootRecordedHost(`${label}-back`, kept, { cwd, dispatch: later })
          : host;
        if (!isKilled) held.letGo();
        const last = isKilled ? at.give(1, raw, { givenAgain: true }) : inbox;
        await settlement(at, last);
        expect(at.settled(last)).toEqual(["done"]);
        expect(runsIn(cwd)).toBe("");
        expect(at.dispatch.replies.map(({ body: { attempt } }) => attempt)).toEqual([...told]);

        const retry = at.give(9, personMail({ attempt: 2, body: RUNLINE }));
        await settlement(at, retry);
        expect(runsIn(cwd)).toBe("run\n");
      })()
  );

  test(
    "a shell command whose start is being saved when a Stop comes does not run, its Retry runs unless a kill hides that nothing started, and its person hears of it later where the Stop's answer is lost",
    inRow(async () => {
      const cwd = workDirectory();
      const raw = personMail({ body: RUNLINE });
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-command-starting", journal, { cwd });
      await host.startTurn();
      journal.hold((row) => names(row, '"state":"started"'));
      const inbox = host.give(1, raw);
      await until(
        "the start of the command to be on its way to the store",
        rowProbe(() => journal.waiting().length > 0)
      );

      const withdrawn = await host.pressStop();
      await host.abortTurn();
      expect(host.settled(inbox)).toEqual([]);
      journal.hold((row) => names(row, '"kind":"completion"'));
      await until(
        "the Stop's end of the command to be on its way to the store",
        rowProbe(() => withdrawnIn(journal.waiting()).length > 0)
      );
      const killed = journal.reopened();
      journal.release();
      await settlement(host, inbox);
      await until(
        "the Stop to name the command",
        rowProbe(() => withdrawn().length > 0)
      );
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(recorded(journal)).toBe("withdrawn");
      expect(host.dispatch.replies).toEqual([]);
      expect(runsIn(cwd)).toBe("");
      const saved = journal.reopened();
      await host.kill();

      for (const { left, label, runs, told } of [
        {
          left: killed,
          label: "killed",
          runs: "",
          told: { body: expect.stringContaining("may have run before") },
        },
        { left: saved, label: "saved", runs: "run\n", told: { error: STOP_NOT_SAVED_COMMAND } },
      ]) {
        const dispatch = new RecordedDispatch(host.dispatch);
        const back = await bootRecordedHost(`stop-command-${label}`, left, { cwd, dispatch });
        const again = back.give(1, raw, { givenAgain: true });
        await settlement(back, again);
        expect(back.settled(again)).toEqual(["done"]);
        expect(runsIn(cwd)).toBe("");
        await until(
          "the person to hear of the command",
          rowProbe(() => dispatch.replies.length > 0)
        );
        expect(dispatch.replies.map(({ body }) => body)).toEqual([
          expect.objectContaining({ attempt: 1, ...told }),
        ]);
        const retry = back.give(2, personMail({ attempt: 2, body: RUNLINE }));
        await settlement(back, retry);
        expect(back.settled(retry)).toEqual(["done"]);
        expect(runsIn(cwd)).toBe(runs);
        await back.kill();
      }
    })
  );

  test(
    "a shell command that runs when a Stop comes goes on, and its person gets its result",
    inRow(async () => {
      const cwd = workDirectory();
      const runs = join(cwd, "runs");
      const body = "!echo run >> runs; while [ ! -f go ]; do sleep 0.01; done";
      const host = await bootRecordedHost("stop-command-running", new ConfirmedJournal(), { cwd });
      await host.startTurn();
      const inbox = host.give(1, personMail({ body }));
      await until(
        "the command to run",
        rowProbe(() => existsSync(runs) && readFileSync(runs, "utf8") === "run\n")
      );

      await host.pressStop();
      await host.abortTurn();
      expect(host.settled(inbox)).toEqual([]);
      writeFileSync(join(cwd, "go"), "");
      await settlement(host, inbox);
      await until(
        "the person to get the result",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
      expect(host.dispatch.replies.map(({ body }) => body.command_outcome)).toEqual(["ran"]);
    })
  );

  test.each([
    ["another mode", "aside"],
    ["the same mode", "steer"],
  ] as const)(
    "a Stop says nothing of a copy in %s of a shell command that runs, and its person gets the one result",
    async (_, mode) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const runs = join(cwd, "runs");
        const body = "!echo run >> runs; while [ ! -f go ]; do sleep 0.01; done";
        const host = await bootRecordedHost(`stop-command-copy-${mode}`, new ConfirmedJournal(), {
          cwd,
        });
        const inbox = host.give(1, personMail({ body }));
        await until(
          "the command to run",
          rowProbe(() => existsSync(runs) && readFileSync(runs, "utf8") === "run\n")
        );
        await host.startTurn();
        const copy = host.give(2, personMail({ body, mode, event: "dispatch-send-again" }));
        await host.beat();

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await until(
          "the Stop's answer",
          rowProbe(() => {
            passStopLimit();
            return host.stopAnswers().length > 0;
          })
        );
        await settle();
        expect(withdrawn()).toEqual([]);
        expect(host.dispatch.replies).toEqual([]);

        writeFileSync(join(cwd, "go"), "");
        for (const each of [inbox, copy]) await settlement(host, each);
        expect([inbox, copy].map((each) => host.settled(each))).toEqual([["done"], ["done"]]);
        expect(readFileSync(runs, "utf8")).toBe("run\n");
        expect(host.dispatch.replies.map(({ body }) => body.command_outcome)).toEqual(["ran"]);
      })()
  );

  test.each([
    ["a message", {}],
    ["a direct post", { post: true }],
    ["a shell command", { body: RUNLINE }],
  ] as const satisfies readonly (readonly [string, PersonMail])[])(
    "a Stop takes back %s that Dispatch is asked for and its copy, names it once, and neither comes",
    async (kind, mail) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const dispatch = service();
        const accept = loseAccept(dispatch, 1);
        const label = `stop-asked-copy-${kind.length}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { cwd, dispatch });
        const first = host.give(1, personMail(mail));
        await until("Dispatch to be asked for the message", rowProbe(accept.isAsked));
        await host.startTurn();
        const again = { ...mail, mode: "aside", event: "dispatch-send-again" } as const;
        const copy = host.give(2, personMail(again));
        await host.beat();

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        for (const each of [first, copy]) await settlement(host, each);
        expect([first, copy].map((each) => host.settled(each))).toEqual([["done"], ["done"]]);
        expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
        accept.lose();
        await settle();
        expect(host.shown("")).toEqual([]);
        expect(typedRows(host.journal())).toEqual([]);
        expect(existsSync(join(cwd, "runs"))).toBe(false);
        expect(dispatch.replies).toEqual([]);
      })()
  );

  test(
    "a Retry that was on its way when a Stop named its message does not run where Dispatch accepts it",
    inRow(async () => {
      const retry = personMail({ attempt: 2 });
      const dispatch = service();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-retry-accepted", journal, { dispatch });
      await host.startTurn();
      journal.hold((row) => attemptsIn([row]).length > 0);
      const inbox = host.give(1, personMail());
      await until(
        "the message to wait for its save",
        rowProbe(() => journal.waiting().length > 0)
      );
      dispatch.stores(retry);
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      journal.release();
      await settlement(host, inbox);
      await until(
        "the Stop to name the message",
        rowProbe(() => withdrawn().length > 0)
      );
      dispatch.takesStop(withdrawn());

      const back = host.give(2, retry);
      await settlement(host, back);
      expect(host.settled(back)).toEqual(["done"]);
      expect(dispatch.accepts).toEqual([`${RECORDED_MESSAGE}#2`]);
      expect(typedRows(journal)).toEqual([]);
      expect(host.shown("")).toEqual([]);
      expect(recorded(journal, 2)).toBe("withdrawn");
    })
  );

  test(
    "a Retry that was on its way when a Stop named its message stays away, also where its first accept gets no answer",
    inRow(async () => {
      const retry = personMail({ attempt: 2 });
      const dispatch = service();
      const accept = loseAccept(dispatch, 2);
      accept.lose();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-retry-on-its-way", journal, { dispatch });
      await host.startTurn();
      const queued = "queued by Oh My Pi";
      const { inbox } = await bringTo(queued, host, 1, personMail(), RECORDED_MESSAGE);
      dispatch.stores(retry);
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await settlement(host, inbox);
      await until(
        "the Stop to name the message",
        rowProbe(() => withdrawn().length > 0)
      );
      dispatch.takesStop(withdrawn());

      dispatch.silent = true;
      const unanswered = host.give(2, retry);
      await settlement(host, unanswered);
      expect(host.settled(unanswered)).toEqual(["nak"]);
      expect(host.shown("")).toEqual([]);

      dispatch.silent = false;
      const back = host.give(2, retry, { givenAgain: true });
      await settlement(host, back);
      expect(host.settled(back)).toEqual(["done"]);
      expect(host.shown("")).toEqual([]);
      expect(typedRows(journal)).toEqual([]);
      expect(recorded(journal, 2)).toBe("withdrawn");
    })
  );

  test(
    "a message the harness already had is told as not known and stays away, until a Retry shows it once",
    inRow(async () => {
      const raw = personMail();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-not-known", journal);
      await host.startTurn();
      const inbox = host.give(1, raw);
      await until(
        "the host to queue the message",
        rowProbe(() => host.queued(RECORDED_MESSAGE))
      );
      host.loseQueued(RECORDED_MESSAGE);
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until("the host to settle the stopped message", async () => {
        await host.beat();
        return host.settled(inbox).length > 0;
      });

      expect(host.settled(inbox)).toEqual(["done"]);
      expect(withdrawn()).toEqual([]);
      expect(host.dispatch.replies.map(({ path }) => path)).toEqual([
        `/api/v1/messages/${RECORDED_MESSAGE}/reply`,
      ]);

      const again = host.give(1, raw, { givenAgain: true });
      await settlement(host, again);
      expect(host.settled(again)).toEqual(["done"]);
      expect(typedRows(journal)).toEqual([]);
      expect(host.shown("Where is the dashboard?")).toEqual([]);

      const retry = host.give(2, personMail({ attempt: 2 }));
      await settlement(host, retry);
      expect(host.settled(retry)).toEqual(["done"]);
      expect(typedRows(journal)).toHaveLength(1);
    })
  );
});
