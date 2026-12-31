import { describe, expect, test } from "bun:test";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import { STOP_NOT_SAVED } from "@legion/pi-shared/stop-told";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  type JournalRow,
  personMail,
  RECORDED_MESSAGE,
  RECORDED_STREAM,
  sessionMail,
} from "../test/confirmed-host";
import { onPassClock, rowProbe, settle, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { holdRequest, recorded, toldNotKnown } from "../test/recorded-rows";
import { completionsIn } from "../test/stored-records";

useExtensionHarness();

type RecordedTestHost = Awaited<ReturnType<typeof bootRecordedHost>>;

const SLOW_SAVE_MS = 28;
const WORDS = "Where is the dashboard?";
const LOSS = "no longer holds some messages";

const isHandOver = (row: JournalRow): boolean =>
  (hostRecordsFromEntry(row) ?? []).some((record) => Bun.deepMatch({ kind: "hand-over" }, record));

const settlement = (host: RecordedTestHost, inbox: string) =>
  until(
    "the host to settle the frame",
    rowProbe(() => host.settled(inbox).length > 0)
  );

function oncePerMessage(): RecordedDispatch {
  const dispatch = new RecordedDispatch();
  dispatch.oncePerMessage = true;
  return dispatch;
}

describe("a card whose hand-over is saved first", () => {
  test("ten cards for a working agent all reach its next step, in their order, with a store that needs 28 ms for a save", () =>
    onPassClock(async (clock) => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("burst", journal);
      const save = journal.save.bind(journal);
      const waiting: { readonly at: number; readonly ready: () => void }[] = [];
      journal.save = async () => {
        const ready = Promise.withResolvers<void>();
        waiting.push({ at: clock.now() + SLOW_SAVE_MS, ready: ready.resolve });
        await ready.promise;
        await save();
      };
      await host.startTurn();
      const began = clock.now();
      const numbers = Array.from({ length: 10 }, (_, index) => index + 1);
      const inboxes = numbers.map((number) =>
        host.relay(number, sessionMail(`burst-${String(number).padStart(2, "0")}`))
      );
      while (host.queuedCards() < numbers.length && clock.now() - began < 2_000) {
        await clock.advance(SLOW_SAVE_MS);
        for (const wait of waiting.splice(0)) {
          if (wait.at <= clock.now()) wait.ready();
          else waiting.push(wait);
        }
      }
      expect(host.queuedCards()).toBe(numbers.length);
      expect(clock.now() - began).toBeLessThan(2_000);
      journal.save = save;
      for (const wait of waiting.splice(0)) wait.ready();
      await host.step();
      expect(
        host.shown("words burst-").map(({ content }) => /words burst-(\d+)/.exec(content)?.[1])
      ).toEqual(numbers.map((number) => String(number).padStart(2, "0")));
      await clock.steppingUntil(
        "every card's settlement",
        () => inboxes.every((inbox) => host.settled(inbox).includes("done")),
        2_000,
        28
      );
      expect(inboxes.map(host.settled)).toEqual(inboxes.map(() => ["done"]));
    }));

  test.each([
    ["the note saves", false, "withdrawn", 0],
    ["the recovered card's picture loads", true, "stop-not-known", 1],
    ["the recovered own input's picture loads", true, "stop-not-known", 1],
    ["the never-handed card's picture loads", false, "withdrawn", 1],
  ] as const)(
    "a Stop while %s keeps its fixed outcomes and Retry rule across a restart",
    (stage, handedBefore, expected, retryCopies) =>
      inRow(async () => {
        const dispatch = oncePerMessage();
        let journal = new ConfirmedJournal();
        let host = await bootRecordedHost("stop-at-note", journal, { dispatch });
        const pictured = `${WORDS}\n\n![shot.png](dispatch://LEGION-1/artifact/shot@v1)`;
        let raw: string;
        let release: () => void;
        let pictureAsked: () => boolean = () => false;
        if (stage === "the note saves") {
          await settlement(host, host.relay(1, personMail()));
          expect(host.typed.map(({ text }) => text)).toEqual([WORDS]);
          expect(
            completionsIn(journal.rows).some(
              ({ identity, outcome }) =>
                identity.person?.attempt === 1 && outcome.kind === "conversation"
            )
          ).toBe(true);
          await host.startTurn();
          journal.hold(isHandOver);
          raw = personMail({ attempt: 2, mode: "aside" });
          release = () => journal.release();
        } else {
          raw = personMail({ body: pictured });
          if (handedBefore) {
            await host.startTurn();
            host.relay(1, raw);
            await until(
              "the typed message to wait",
              rowProbe(() => host.queued(RECORDED_MESSAGE))
            );
          } else {
            dispatch.storesAccepted(raw);
          }
          const kept = journal.reopened();
          const nextDispatch = new RecordedDispatch(dispatch);
          if (stage === "the recovered own input's picture loads") nextDispatch.stores(raw);
          await host.kill();
          journal = kept;
          host = await bootRecordedHost("stop-at-picture", journal, { dispatch: nextDispatch });
          await host.startTurn();
          const picture = holdRequest(nextDispatch, "/artifacts/");
          release = picture.letGo;
          pictureAsked = picture.isAsked;
        }
        const retry = host.relay(2, raw, { delivered: 2 });
        await until(
          "the picture or hand-over save to wait",
          rowProbe(() =>
            stage === "the note saves" ? journal.waiting().some(isHandOver) : pictureAsked()
          )
        );
        const withdrawn = await host.pressStop();
        release();
        await host.abortTurn();
        await settlement(host, retry);
        await until(
          "the Stop's answer",
          rowProbe(() => host.stopAnswers().length > 0)
        );
        expect(withdrawn()).toEqual(expected === "withdrawn" ? [RECORDED_MESSAGE] : []);
        const attempt = stage === "the note saves" ? 2 : 1;
        await until(
          "the fixed Stop outcome to be saved",
          rowProbe(() => recorded(journal, attempt) === expected)
        );
        expect(recorded(journal, attempt)).toBe(expected);
        expect(host.dispatch.replies).toEqual(
          expected === "stop-not-known" ? [toldNotKnown()] : []
        );
        expect(host.settled(retry)).toEqual(["done"]);
        expect(host.shown(WORDS)).toEqual([]);

        const kept = journal.reopened();
        const nextDispatch = new RecordedDispatch(host.dispatch);
        await host.kill();
        const back = await bootRecordedHost("stop-at-note-back", kept, { dispatch: nextDispatch });
        const again = back.relay(2, raw, { delivered: 3 });
        await settlement(back, again);
        expect(back.settled(again)).toEqual(["done"]);
        expect(back.shown(WORDS)).toEqual([]);
        expect(back.typed).toEqual([]);
        await until(
          "the untold withdrawal to become a saved unknown outcome",
          rowProbe(() => recorded(kept, attempt) === "stop-not-known")
        );
        expect(back.dispatch.replies).toEqual(
          expected === "withdrawn"
            ? [
                {
                  path: `/api/v2/messages/${RECORDED_MESSAGE}/replies`,
                  body: expect.objectContaining({ attempt, error: STOP_NOT_SAVED }),
                },
              ]
            : []
        );
        const next = back.relay(3, personMail({ attempt: attempt + 1 }), { delivered: 1 });
        await settlement(back, next);
        expect(back.settled(next)).toEqual(["done"]);
        expect(back.typed.length + back.shown(WORDS).length).toBe(retryCopies);
        expect(recorded(kept, attempt)).toBe("stop-not-known");
      })()
  );

  test.each([
    "taken",
    "take refused",
    "take allowed after restart",
    "late side question",
    "refused Retry in another mode",
  ] as const)(
    "a person's message whose save a kill stopped comes again with the word that it may be a repeat (%s)",
    (take) =>
      inRow(async () => {
        const body =
          take === "taken"
            ? `${WORDS}\n\n![shot.png](dispatch://LEGION-1/artifact/shot@v1)`
            : WORDS;
        const dispatch = oncePerMessage();
        if (take === "take refused") dispatch.stores(personMail({ attempt: 2 }));
        const isRetry = take === "refused Retry in another mode";
        if (isRetry) dispatch.stores(personMail({ attempt: 3 }));
        const answer = dispatch.answer.bind(dispatch);
        const picture = Promise.withResolvers<void>();
        let isAsked = false;
        dispatch.answer = (url, init) => {
          if (
            take === "take allowed after restart" &&
            /\/deliveries\/\d+\/(?:accept|state)$/.test(url.pathname)
          ) {
            return Response.json(
              { code: "FORBIDDEN", error: "the session cannot take this attempt yet" },
              { status: 403 }
            );
          }
          if (take !== "taken" || !url.pathname.includes("/artifacts/")) return answer(url, init);
          isAsked = true;
          return picture.promise.then(() => Response.json({ code: "NOT_FOUND" }, { status: 404 }));
        };
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost("killed-at-picture", journal, { dispatch });
        const raw = personMail({ body, mode: take === "late side question" ? "btw" : "steer" });
        if (take !== "taken") journal.hold((row) => row.type === "custom_message");
        host.relay(1, raw, { delivered: take === "late side question" ? 2 : 1 });
        await until(
          "the picture or card save to wait",
          rowProbe(() => (take === "taken" ? isAsked : journal.waiting().length > 0))
        );
        const kept = journal.reopened();
        expect(kept.cards(WORDS)).toEqual([]);
        if (take === "take allowed after restart") {
          expect(kept.rows.filter(isHandOver)).toHaveLength(1);
        }
        await host.kill();
        picture.resolve();
        expect(host.typed).toEqual([]);

        const back = await bootRecordedHost("killed-at-picture-back", kept, {
          dispatch: new RecordedDispatch(dispatch),
        });
        const again = isRetry
          ? back.relay(2, personMail({ attempt: 2, mode: "aside" }))
          : back.relay(1, raw, { delivered: 3 });
        await settlement(back, again);
        expect(back.settled(again)).toEqual(["done"]);
        expect(back.typed).toEqual([]);
        expect(back.shown(WORDS)).toHaveLength(1);
        expect(back.shown(MAY_BE_A_REPEAT)).toHaveLength(1);
        if (take === "take allowed after restart") expect(back.dispatch.accepts).toEqual([]);
      })()
  );

  test(
    "a build that does not know the note reads past it, hides what was shown and shows the rest once",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("note-written", journal);
      const shown = sessionMail("shown before");
      await settlement(host, host.relay(1, shown));
      journal.hold((row) => row.type === "custom_message");
      const unsaved = sessionMail("not saved");
      host.relay(2, unsaved);
      await until(
        "the store to take the card's line",
        rowProbe(() => journal.waiting().length > 0)
      );
      const kept = journal.reopened();
      expect(kept.rows.filter(isHandOver)).toHaveLength(2);
      await host.kill();

      const unknown = JSON.stringify(kept.rows).replaceAll(
        '"kind":"hand-over"',
        '"kind":"a kind of a later build"'
      );
      const older = new ConfirmedJournal(JSON.parse(unknown) as JournalRow[]);
      expect(older.rows.filter(isHandOver)).toEqual([]);
      const back = await bootRecordedHost("note-unknown", older);
      const inboxes = [
        back.relay(1, shown, { delivered: 2 }),
        back.relay(2, unsaved, { delivered: 2 }),
      ];
      for (const inbox of inboxes) await settlement(back, inbox);
      expect(inboxes.map(back.settled)).toEqual([["done"], ["done"]]);
      expect(back.shown("words shown before")).toEqual([]);
      expect(back.shown("words not saved")).toHaveLength(1);
      expect(back.shown("Envoy inbound")).toEqual([]);
    })
  );
});

for (const refusal of ["failed", "stale"] as const) {
  test(
    `an unaccepted shell card saved before completion is not shown twice (${refusal})`,
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const dispatch = new RecordedDispatch();
      const raw = personMail({ body: "!echo not-run" });
      if (refusal === "failed") dispatch.storesFailed(raw, "the message was not accepted");
      else {
        const answer = dispatch.answer.bind(dispatch);
        dispatch.answer = (url, init) =>
          url.pathname.endsWith("/accept")
            ? Response.json(
                { code: "ACCEPT_STALE", error: "the attempt is too old" },
                { status: 409 }
              )
            : answer(url, init);
      }
      const first = await bootRecordedHost(`shell-card-${refusal}`, journal, { dispatch });
      journal.hold((row) => JSON.stringify(row).includes('"kind":"completion"'));
      first.relay(1, raw, { delivered: 2 });
      await until(
        "the saved card before completion",
        rowProbe(() => journal.waiting().length > 0)
      );
      const kept = journal.reopened("confirmed");
      expect(kept.cards("!echo not-run")).toHaveLength(1);
      await first.kill();
      const back = await bootRecordedHost(`shell-card-back-${refusal}`, kept, { dispatch });
      const inbox = back.relay(1, raw, { delivered: 3 });
      await settlement(back, inbox);
      expect(kept.cards("!echo not-run")).toHaveLength(1);
      expect(back.shown("!echo not-run")).toEqual([]);
      expect(back.settled(inbox)).toEqual(["done"]);
    })
  );
}

test(
  "a session that replaces a deleted one is put on the disk before its first message counts as saved",
  inRow(async () => {
    const host = await bootRecordedHost("after-delete", new ConfirmedJournal());
    await settlement(host, host.relay(1, sessionMail("before the delete")));
    const next = new ConfirmedJournal([], "ses_after_delete");
    await host.switchTo(next, "new");

    const inbox = host.relay(2, sessionMail("after the delete"));
    await settlement(host, inbox);
    expect(host.settled(inbox)).toEqual(["done"]);
    expect(next.reopened().cards("words after the delete")).toHaveLength(1);
  })
);

describe("a notice of lost mail", () => {
  test.each(["the session is left and opened again", "the process is killed"] as const)(
    "that still waits in Oh My Pi's queue when %s is told on the return, once",
    async (end) =>
      await inRow(async () => {
        const gap = { stream_id: RECORDED_STREAM, sequence: 7 };
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`loss-${end.length}`, journal);
        await host.startTurn();
        host.relay(8, sessionMail("after the loss"), { gap });
        await settle();
        expect(host.shown(LOSS)).toEqual([]);

        const isKilled = end === "the process is killed";
        const kept = journal.reopened();
        if (isKilled) await host.kill();
        else await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
        expect(host.shown(LOSS)).toEqual([]);
        expect(host.registrations.map(({ confirmedGap }) => confirmedGap)).not.toContainEqual(gap);

        const back = isKilled ? await bootRecordedHost(`loss-back-${end.length}`, kept) : host;
        if (!isKilled) await host.switchTo(kept, "resume");
        for (const sequence of [9, 10]) {
          await settlement(back, back.relay(sequence, sessionMail(`back-${sequence}`), { gap }));
        }
        await until(
          "the loss to be confirmed",
          rowProbe(() => back.registrations.some((row) => row.confirmedGap !== undefined))
        );
        expect(back.shown(LOSS)).toHaveLength(1);
        expect(kept.cards(LOSS)).toHaveLength(1);
        expect(completionsIn(kept.reopened().rows).length).toBeGreaterThan(0);
      })()
  );
});
