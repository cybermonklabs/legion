import { describe, expect, setSystemTime, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { renderInbound } from "@legion/envoy-client/delivery";
import { frameIdentity } from "@legion/envoy-client/host/frame-identity";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import {
  MOVED_BTW_REFUSAL,
  SHOWN_BEFORE_UPDATE_REFUSAL,
} from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  earlierRow,
  type JournalRow,
  personMail,
  RECORDED_AGENT,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  RECORDED_STREAM,
  type RecordedHostOptions,
  sessionMail,
} from "../test/confirmed-host";
import { rowLogSink, rowProbe, settle, targetedDispatchEnvelope } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  beginsRecords,
  dispatchReaching,
  HOUR,
  issueComment,
  MINUTE,
  names,
  type RecordedTestHost,
  settlement,
  shownByEarlierBuild,
  typedRows,
  useRecordedRows,
} from "../test/recorded-rows";
import { completionsIn } from "../test/stored-records";
import { createEntryRecords } from "./host-records";

useRecordedRows();

const workDirectory = temporaryDirectories("host-records-");

describe("a handled message stays handled while its conversation lasts", () => {
  test(
    "a card an earlier build showed off the active branch longer ago than the stream keeps it does not show again",
    inRow(async () => {
      const raw = sessionMail("earlier-build");
      const journal = new ConfirmedJournal(shownByEarlierBuild(raw, Date.now() - 80 * HOUR));
      journal.leaveBranch();
      const host = await bootRecordedHost("earlier-build", journal);

      const inbox = host.relay(1, raw);
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(host.shown("words earlier-build")).toEqual([]);
    })
  );

  test.each([
    "copied from this build",
    "copied from the older release",
    "written in the fork",
  ] as const)(
    "a card %s stays shown once in the fork, also after its next start",
    async (place) =>
      await inRow(async () => {
        const raw = sessionMail(`fork-card-${place.length}`);
        const label = `fork-card-${place.length}`;
        const parentJournal = new ConfirmedJournal(
          place === "copied from the older release"
            ? shownByEarlierBuild(raw, Date.now() - HOUR)
            : []
        );
        const parent = await bootRecordedHost(`${label}-parent`, parentJournal);
        await settlement(parent, parent.relay(1, sessionMail(`parent record ${label}`)));
        if (place === "copied from this build") {
          await settlement(parent, parent.relay(2, raw));
        }
        const copied = JSON.parse(
          JSON.stringify(parentJournal.reopened().rows).replaceAll(RECORDED_SESSION, "ses_parent")
        ) as JournalRow[];
        await parent.kill();
        if (place === "written in the fork") {
          copied.push(
            earlierRow("custom", {
              customType: "envoy-consumer-state",
              data: { session_id: RECORDED_SESSION, follows: {} },
            }),
            ...shownByEarlierBuild(raw, Date.now() - HOUR)
          );
        }
        const journal = new ConfirmedJournal(copied);
        const host = await bootRecordedHost(`${label}-fork`, journal);
        await settlement(host, host.relay(3, sessionMail(`own fork mail ${label}`)));
        expect(host.shown(`words own fork mail ${label}`)).toHaveLength(1);
        const inbox = host.relay(4, raw, { delivered: 2 });
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.shown(`words fork-card-${place.length}`)).toEqual([]);
        expect(journal.cards(`words fork-card-${place.length}`)).toHaveLength(1);

        const kept = journal.reopened();
        await host.kill();
        const back = await bootRecordedHost(`${label}-back`, kept);
        const again = back.relay(4, raw, { delivered: 3 });
        await settlement(back, again);
        expect(back.settled(again)).toEqual(["done"]);
        expect(back.shown(`words fork-card-${place.length}`)).toEqual([]);
        expect(kept.cards(`words fork-card-${place.length}`)).toHaveLength(1);
      })()
  );

  test(
    "a card saved just before a kill does not show again 73 hours later",
    inRow(async () => {
      const raw = sessionMail("unrecorded");
      const journal = new ConfirmedJournal();
      const killed = await bootRecordedHost("unrecorded-killed", journal);
      journal.hold((row) => row.type === "custom" && !beginsRecords(row));
      killed.relay(1, raw);
      await until(
        "the card in the conversation",
        rowProbe(() => killed.shown("words unrecorded").length > 0)
      );
      await until(
        "the store to take the card's record",
        rowProbe(() => journal.waiting().length > 0)
      );
      const kept = journal.reopened();
      expect(kept.cards("words unrecorded")).toHaveLength(1);
      await killed.kill();

      setSystemTime(new Date(Date.now() + 73 * HOUR));
      const restarted = await bootRecordedHost("unrecorded-restarted", kept);
      const inbox = restarted.relay(9, raw);
      await settlement(restarted, inbox);
      expect(restarted.settled(inbox)).toEqual(["done"]);
      expect(restarted.shown("words unrecorded")).toEqual([]);
    })
  );

  test(
    "ids and keys match only within one sender and one source",
    inRow(async () => {
      const host = await bootRecordedHost("sources", new ConfirmedJournal());
      const shared = {
        event_id: "evt-shared",
        dedupe_key: `agent.ses_sender.${"5".repeat(32)}`,
      };
      const mail = [
        sessionMail("first sender", shared),
        sessionMail("second sender", { ...shared, source_session: "ses_other_sender" }),
        JSON.stringify({
          ...JSON.parse(targetedDispatchEnvelope("aside", "one-event")),
          ...shared,
        }),
      ];
      for (const [index, raw] of mail.entries()) {
        const inbox = host.relay(index + 1, raw);
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
      }

      expect(host.shown("words first sender")).toHaveLength(1);
      expect(host.shown("words second sender")).toHaveLength(1);
      expect(host.shown("Delivery aside one-event")).toHaveLength(1);
    })
  );

  test(
    "an attempt an earlier build recorded hides its message only where the message's row shows it was taken",
    inRow(async () => {
      const attempt = earlierRow("custom", {
        customType: "envoy-dispatch-handled-attempt",
        data: { attempt: 1, message_id: RECORDED_MESSAGE },
      });
      const turn = earlierRow("message", {
        message: {
          role: "user",
          content: [{ type: "text", text: "Where is the dashboard?" }],
          tag: RECORDED_MESSAGE,
          timestamp: Date.now() - HOUR,
        },
      });
      const again = personMail({ event: "dispatch-send-again", issuedAt: Date.now() - HOUR });

      const taken = await bootRecordedHost("attempt-taken", new ConfirmedJournal([attempt, turn]));
      const repeated = taken.relay(1, again);
      await settlement(taken, repeated);
      expect(taken.settled(repeated)).toEqual(["done"]);
      expect(taken.shown("Where is the dashboard?")).toEqual([]);
      expect(taken.typed).toEqual([]);

      const unseen = await bootRecordedHost("attempt-alone", new ConfirmedJournal([attempt]));
      const first = unseen.relay(1, again);
      await settlement(unseen, first);
      expect(unseen.settled(first)).toEqual(["done"]);
      expect(unseen.shown("Where is the dashboard?")).toEqual([]);
      expect(unseen.typed.map(({ text }) => text)).toEqual(["Where is the dashboard?"]);
      expect(unseen.dispatch.accepts).toEqual([`${RECORDED_MESSAGE}#1`]);
      const kept = unseen.journal().reopened();
      expect(typedRows(kept)).toHaveLength(1);
      const dispatch = new RecordedDispatch(unseen.dispatch);
      await unseen.kill();
      const back = await bootRecordedHost("attempt-alone-back", kept, { dispatch });
      const redelivered = back.relay(1, again, { delivered: 2 });
      await settlement(back, redelivered);
      expect(back.settled(redelivered)).toEqual(["done"]);
      expect(back.typed).toEqual([]);
      expect(back.shown("Where is the dashboard?")).toEqual([]);
      expect(dispatch.accepts).toEqual([]);
      expect(typedRows(kept)).toHaveLength(1);
    })
  );

  test(
    "an id that an earlier build recorded is a repeat also where it comes as a comment, 73 hours after it was shown",
    inRow(async () => {
      const shownAt = Date.now() - 73 * HOUR;
      const older = [
        earlierRow(
          "custom",
          {
            customType: "envoy-dispatch-handled-attempt",
            data: { attempt: 1, message_id: RECORDED_MESSAGE },
          },
          shownAt
        ),
        earlierRow(
          "message",
          {
            message: {
              role: "user",
              content: [{ type: "text", text: "Where is the dashboard?" }],
              tag: RECORDED_MESSAGE,
              timestamp: shownAt,
            },
          },
          shownAt
        ),
      ];
      const host = await bootRecordedHost("older-id-as-comment", new ConfirmedJournal(older));
      const repeated = host.relay(1, issueComment(RECORDED_MESSAGE));
      await settlement(host, repeated);
      expect(host.settled(repeated)).toEqual(["done"]);
      expect(host.shown("Where is the dashboard?")).toEqual([]);

      const other = host.relay(2, issueComment("55555555-5555-4555-8555-555555555555"));
      await settlement(host, other);
      expect(host.shown("Where is the dashboard?")).toHaveLength(1);
    })
  );

  test(
    "a direct post typed just before a kill is found by its own row, and is neither typed nor shown again",
    inRow(async () => {
      const raw = personMail({ post: true });
      const journal = new ConfirmedJournal();
      const killed = await bootRecordedHost("post-killed", journal);
      journal.hold((row) => row.type === "custom" && names(row, '"kind":"completion"'));
      killed.relay(1, raw);
      await until(
        "the completion to wait for the store",
        rowProbe(() => journal.waiting().length > 0)
      );
      const kept = journal.reopened();
      expect(typedRows(kept)).toHaveLength(1);
      expect(completionsIn(kept.rows)).toEqual([]);
      const dispatch = new RecordedDispatch(killed.dispatch);
      await killed.kill();

      const restarted = await bootRecordedHost("post-restarted", kept, { dispatch });
      const inbox = restarted.relay(1, raw, { delivered: 2 });
      await settlement(restarted, inbox);
      expect(restarted.settled(inbox)).toEqual(["done"]);
      expect(restarted.shown("Where is the dashboard?")).toEqual([]);
      expect(typedRows(kept)).toHaveLength(1);
      expect(dispatch.accepts).toEqual([]);
      expect(completionsIn(kept.rows).map(({ outcome }) => outcome.kind)).toEqual(["conversation"]);
    })
  );

  for (const [hours, rows] of [
    [71, 1],
    [73, 2],
  ] as const) {
    test(
      `a Retry ${hours} hours after its message was shown leaves ${rows} in the conversation`,
      inRow(async () => {
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`retry-${hours}`, journal);
        await settlement(host, host.relay(1, personMail()));
        expect(typedRows(journal)).toHaveLength(1);

        setSystemTime(new Date(Date.now() + hours * HOUR));
        const retry = host.relay(2, personMail({ attempt: 2 }));
        await settlement(host, retry);
        expect(host.settled(retry)).toEqual(["done"]);
        expect(typedRows(journal)).toHaveLength(rows);
        expect(host.dispatch.replies).toEqual([]);
      })
    );
  }

  describe("a Retry of a message that an earlier build typed", () => {
    const WORDS = "Where is the dashboard?";
    const TOLD = {
      path: `/api/v1/messages/${RECORDED_MESSAGE}/reply`,
      body: expect.objectContaining({ attempt: 2, error: SHOWN_BEFORE_UPDATE_REFUSAL }),
    };
    const retryAs = (mode: "aside" | "steer") =>
      personMail({ attempt: 2, mode, event: "dispatch-send-again" });
    const journalOfEarlierBuild = () => {
      const at = Date.now() - HOUR;
      const data = { attempt: 1, message_id: RECORDED_MESSAGE };
      const content = [{ type: "text", text: WORDS }];
      const message = { role: "user", content, tag: RECORDED_MESSAGE, timestamp: at };
      return new ConfirmedJournal([
        earlierRow("custom", { customType: "envoy-dispatch-handled-attempt", data }, at),
        earlierRow("message", { message }, at),
      ]);
    };
    const expectHidden = (host: RecordedTestHost) => {
      expect(host.shown(WORDS)).toEqual([]);
      expect(host.typed).toEqual([]);
    };

    test.each(["aside", "steer"] as const)(
      "stays hidden as %s, and its person is told once, also after a restart",
      async (mode) =>
        await inRow(async () => {
          const journal = journalOfEarlierBuild();
          const label = `told-${mode}`;
          const host = await bootRecordedHost(label, journal);
          const retry = host.relay(1, retryAs(mode));
          await settlement(host, retry);
          expect(host.settled(retry)).toEqual(["done"]);
          expect(host.dispatch.replies).toEqual([TOLD]);
          expectHidden(host);

          const kept = journal.reopened();
          const dispatch = new RecordedDispatch(host.dispatch);
          await host.kill();
          const back = await bootRecordedHost(`${label}-back`, kept, { dispatch });
          const again = back.relay(1, retryAs(mode), { delivered: 2 });
          await settlement(back, again);
          expect(back.settled(again)).toEqual(["done"]);
          expect(dispatch.replies).toEqual([]);
          expectHidden(back);
        })()
    );

    test(
      "shows where that build noted the take and no line of the message, and nobody is told",
      inRow(async () => {
        const taken = { message_id: RECORDED_MESSAGE, session_id: RECORDED_SESSION };
        const journal = new ConfirmedJournal([
          earlierRow("custom", {
            customType: "envoy-dispatch-handled-attempt",
            data: { attempt: 1, message_id: RECORDED_MESSAGE },
          }),
          earlierRow("custom", { customType: "envoy-dispatch-message-taken", data: taken }),
        ]);
        const host = await bootRecordedHost("told-no-line", journal);
        host.dispatch.oncePerMessage = true;
        host.dispatch.storesAccepted(personMail());
        const retry = host.relay(1, retryAs("aside"));
        await settlement(host, retry);
        expect(host.settled(retry)).toEqual(["done"]);
        expect(host.shown(WORDS)).toHaveLength(1);
        expect(host.dispatch.replies).toEqual([]);
      })
    );

    test.each(
      [WORDS, "!echo run >> runs"].flatMap((body) =>
        [undefined, { status: 403, code: "FORBIDDEN" } as const].map(
          (refusal) => [body, refusal] as const
        )
      )
    )(
      "neither shows nor runs where a Stop of that build ended it: %j, with Dispatch refusing its read as %j",
      async (body, refusal) =>
        await inRow(async () => {
          const cwd = workDirectory();
          const at = Date.now() - HOUR;
          const custom = (customType: string, data: object) =>
            earlierRow("custom", { customType, data }, at);
          const noted = (attempt: number) =>
            custom("envoy-dispatch-handled-attempt", { attempt, message_id: RECORDED_MESSAGE });
          const stop = { turnId: "an-earlier-turn", messageIds: [RECORDED_MESSAGE], at };
          const journal = new ConfirmedJournal([
            noted(1),
            noted(2),
            custom("envoy-stop-withdrawn", stop),
            earlierRow("message", { message: { role: "user", content: "Other words." } }),
          ]);
          const editedAt = new Date(at - MINUTE).toISOString();
          const mails = [personMail(), personMail({ attempt: 2, body, editedAt })];
          const dispatch = new RecordedDispatch();
          for (const raw of mails) dispatch.stores(raw);
          dispatch.takesStop([RECORDED_MESSAGE]);
          dispatch.refusesReads = refusal;
          const label = `stopped-before-${body.length}-${refusal?.status}`;
          const host = await bootRecordedHost(label, journal, { cwd, dispatch });
          for (const [index, raw] of mails.entries()) {
            const inbox = host.relay(index + 1, raw);
            await settlement(host, inbox);
            expect(host.settled(inbox)).toEqual(["done"]);
          }
          expectHidden(host);
          expect(host.shown("echo run")).toEqual([]);
          expect(existsSync(join(cwd, "runs"))).toBe(false);
          expect(dispatch.replies).toEqual([]);
        })()
    );

    test(
      "is told once more after a kill between the word and its record",
      inRow(async () => {
        const journal = journalOfEarlierBuild();
        const host = await bootRecordedHost("told-killed", journal);
        journal.hold((row) => row.type === "custom" && names(row, '"kind":"completion"'));
        host.relay(1, retryAs("aside"));
        await until(
          "the Retry's record to wait for the store",
          rowProbe(() => journal.waiting().length > 0)
        );
        expect(host.dispatch.replies).toEqual([TOLD]);
        const kept = journal.reopened();
        const dispatch = new RecordedDispatch(host.dispatch);
        await host.kill();

        const back = await bootRecordedHost("told-killed-back", kept, { dispatch });
        const again = back.relay(1, retryAs("aside"), { delivered: 2 });
        await settlement(back, again);
        expect(back.settled(again)).toEqual(["done"]);
        expect(dispatch.replies).toEqual([TOLD]);
        expectHidden(back);
      })
    );

    test.each([
      ["refuses the word", 403, "FORBIDDEN", ["done"]],
      ["does not answer", 503, "UNAVAILABLE", []],
    ] as const)(
      "holds up no later mail where Dispatch %s",
      async (_, status, code, answered) =>
        await inRow(async () => {
          const host = await bootRecordedHost(`told-${status}`, journalOfEarlierBuild());
          host.dispatch.refusesReplies = { status, code };
          const retry = host.relay(1, retryAs("aside"));
          const later = host.relay(2, sessionMail("later"));
          await settlement(host, later);
          expect(host.shown("words later")).toHaveLength(1);
          await until(
            "the word to reach Dispatch",
            rowProbe(() => host.dispatch.refusedReplies.length > 0)
          );
          await settle();
          expect(host.settled(retry)).toEqual([...answered]);

          host.dispatch.refusesReplies = undefined;
          await settlement(host, retry);
          expect(host.settled(retry)).toEqual(["done"]);
          expect(host.dispatch.replies).toEqual(status === 503 ? [TOLD] : []);
          expectHidden(host);
        })()
    );
  });

  test(
    "a gap the listener names is told once, and confirmed only after its notice is recorded",
    inRow(async () => {
      const gap = { stream_id: RECORDED_STREAM, sequence: 7 };
      const notice = "no longer holds some messages";
      const confirmed = (host: Awaited<ReturnType<typeof bootRecordedHost>>) =>
        host.registrations.flatMap(({ confirmedGap }) =>
          confirmedGap === undefined ? [] : [confirmedGap]
        );
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("gap", journal);
      journal.hold((row) => row.type === "custom" && !beginsRecords(row));
      const inbox = host.relay(8, sessionMail("after gap"), { gap });
      await until(
        "the gap's notice",
        rowProbe(() => host.shown(notice).length > 0)
      );
      await settle();
      expect(confirmed(host)).toEqual([]);

      journal.release();
      await until(
        "the gap's confirmation",
        rowProbe(() => confirmed(host).length > 0)
      );
      expect(confirmed(host)[0]).toEqual(gap);
      await settlement(host, inbox);
      const kept = journal.reopened();
      await host.kill();

      const restarted = await bootRecordedHost("gap-restarted", kept);
      restarted.relay(9, sessionMail("after restart"), { gap });
      await until(
        "the gap's confirmation after the restart",
        rowProbe(() => confirmed(restarted).length > 0)
      );
      expect(restarted.shown(notice)).toEqual([]);
      expect(kept.cards(notice)).toHaveLength(1);
    })
  );

  test(
    "a gap's notice that stands in the conversation is not told again after a kill before its record",
    inRow(async () => {
      const gap = { stream_id: RECORDED_STREAM, sequence: 7 };
      const notice = "no longer holds some messages";
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("gap-killed", journal);
      journal.hold((row) => row.type === "custom" && names(row, "gap:["));
      host.relay(8, sessionMail("after gap"), { gap });
      await until(
        "the notice's record to wait for the store",
        rowProbe(() => journal.waiting().length > 0)
      );
      expect(host.shown(notice)).toHaveLength(1);
      const kept = journal.reopened();
      await host.kill();

      const next = await bootRecordedHost("gap-killed-next", kept);
      next.relay(8, sessionMail("after gap"), { gap, delivered: 2 });
      await until(
        "the gap's confirmation after the kill",
        rowProbe(() => next.registrations.some((row) => row.confirmedGap !== undefined))
      );
      expect(next.shown(notice)).toEqual([]);
      expect(kept.cards(notice)).toHaveLength(1);
    })
  );

  test(
    "an Oh My Pi that cannot say when a line is saved tells one loss once, also when the listener names it again after a restart",
    inRow(async () => {
      const notice = "no longer holds some messages";
      const loss = (sequence: number) => ({ gap: { stream_id: RECORDED_STREAM, sequence } });
      const journal = new ConfirmedJournal();
      const first = await bootRecordedHost("gap-untold-saves", journal, { tellsSaves: false });
      await settlement(first, first.relay(8, sessionMail("after gap"), loss(7)));
      await until(
        "the notice of the loss",
        rowProbe(() => first.shown(notice).length > 0)
      );
      await settle();
      const kept = journal.reopened("all");
      await first.kill();

      const second = await bootRecordedHost("gap-told-again", kept, { tellsSaves: false });
      await settlement(second, second.relay(9, sessionMail("told again"), loss(7)));
      await settle();
      expect(second.shown(notice)).toEqual([]);

      await settlement(second, second.relay(11, sessionMail("another loss"), loss(10)));
      await until(
        "the notice of the other loss",
        rowProbe(() => second.shown(notice).length > 0)
      );
      expect(second.shown(notice)).toHaveLength(1);
    })
  );

  test(
    "what a session handled on an Oh My Pi that cannot say when a line is saved stays handled once it starts on one that can",
    inRow(async () => {
      const cwd = workDirectory();
      const runs = join(cwd, "runs");
      const topic = "notifications.team.alpha";
      const earliest = sessionMail("from-the-release-before");
      const journal = new ConfirmedJournal(shownByEarlierBuild(earliest, Date.now() - 2 * HOUR));
      const older = await bootRecordedHost("untold-saves-before", journal, {
        tellsSaves: false,
        cwd,
      });
      await older.follow(topic);
      const mail = [
        sessionMail("before-the-upgrade"),
        personMail({
          message: "66666666-6666-4666-8666-666666666666",
          event: "dispatch-words",
          body: "Where is the log?",
        }),
        personMail({ event: "dispatch-command", body: "!echo run >> runs" }),
      ];
      for (const [index, raw] of mail.entries()) {
        const inbox = older.relay(index + 1, raw);
        await settlement(older, inbox);
        expect(older.settled(inbox)).toEqual(["done"]);
      }
      expect(older.dispatch.replies.map(({ body }) => body)).toMatchObject([
        { command_outcome: "ran" },
      ]);
      const kept = journal.reopened("all");
      const dispatch = new RecordedDispatch(older.dispatch);
      const answers = dispatch.replies.length;
      await older.kill();

      setSystemTime(new Date(Date.now() + 73 * HOUR));
      const confirming = await bootRecordedHost("confirming-after", kept, { cwd, dispatch });
      expect(confirming.registrations.at(-1)?.topics).toContain(topic);
      for (const [index, raw] of [earliest, ...mail].entries()) {
        const inbox = confirming.relay(index + 11, raw);
        await settlement(confirming, inbox);
        expect(confirming.settled(inbox)).toEqual(["done"]);
      }
      expect(confirming.shown("words from-the-release-before")).toEqual([]);
      expect(confirming.shown("words before-the-upgrade")).toEqual([]);
      expect(confirming.shown("Where is the log?")).toEqual([]);
      expect(typedRows(kept)).toHaveLength(1);
      expect(readFileSync(runs, "utf8")).toBe("run\n");
      expect(dispatch.replies).toHaveLength(answers);

      const next = confirming.relay(21, sessionMail("after-the-upgrade"));
      await settlement(confirming, next);
      expect(confirming.settled(next)).toEqual(["done"]);
      expect(kept.cards("words after-the-upgrade")).toHaveLength(1);
    })
  );

  test(
    "an Oh My Pi that cannot say when a line is saved is logged once, and no agent is told",
    inRow(async () => {
      const lines: string[] = [];
      rowLogSink(({ message }) => {
        if (message.includes("cannot say when a line is saved")) lines.push(message);
      });
      const host = await bootRecordedHost("untold-saves-line", new ConfirmedJournal(), {
        tellsSaves: false,
      });
      await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
      expect(lines).toHaveLength(1);
      expect(host.shown("")).toEqual([]);
    })
  );

  test(
    "a side question a kill stopped before its answer shows as a card",
    inRow(async () => {
      const raw = personMail({ mode: "btw", body: "Which branch is this?" });
      const asked = Promise.withResolvers<void>();
      const journal = new ConfirmedJournal();
      const killed = await bootRecordedHost("side-question-killed", journal, {
        runEphemeralTurn: () => {
          asked.resolve();
          return Promise.withResolvers<{ readonly replyText: string }>().promise;
        },
      });
      killed.relay(1, raw);
      await asked.promise;
      await settle();
      const kept = journal.reopened("all");
      await killed.kill();

      const restarted = await bootRecordedHost("side-question-restarted", kept);
      const inbox = restarted.relay(1, raw, { delivered: 2, storedAt: Date.now() - 60_000 });
      await settlement(restarted, inbox);
      expect(restarted.settled(inbox)).toEqual(["done"]);
      expect(restarted.shown("Which branch is this?")).toHaveLength(1);
    })
  );

  test(
    "a side question whose session the person leaves during its save is refused, and asks no conversation",
    inRow(async () => {
      let asked = 0;
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("side-question-left", journal, {
        runEphemeralTurn: async () => {
          asked += 1;
          return { replyText: "main" };
        },
      });
      journal.hold((row) => names(row, '"kind":"hand-over"'));
      host.relay(1, personMail({ mode: "btw", body: "Which branch is this?" }));
      await until(
        "the hand-over to wait for its save",
        rowProbe(() => journal.waiting().length > 0)
      );
      await host.switchTo(new ConfirmedJournal([], "ses_next"), "new");
      await until(
        "the person to be answered",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
      await settle();
      expect(host.dispatch.replies.map(({ body }) => body.error)).toEqual([MOVED_BTW_REFUSAL]);
      expect(asked).toBe(0);
      expect(host.shown("Which branch is this?")).toEqual([]);
    })
  );

  test.each([
    ["before its hand-over was saved", { asked: 0, isMarked: false }],
    ["between its hand-over and its answer", { asked: 1, isMarked: true }],
  ] as const)(
    "a side question cut off %s is one card at the next start, and is not asked again",
    async (_, once) =>
      await inRow(async () => {
        const words = "Which branch is this?";
        const raw = personMail({ mode: "btw", body: words });
        const bootCounted = async (label: string, journal: ConfirmedJournal) => {
          let asked = 0;
          const host = await bootRecordedHost(label, journal, {
            runEphemeralTurn: () => {
              asked += 1;
              return new Promise<never>(() => undefined);
            },
          });
          return { host, asked: () => asked };
        };
        const journal = new ConfirmedJournal();
        const label = `side-question-cut-off-${once.asked}`;
        const killed = await bootCounted(label, journal);
        if (once.asked === 0) journal.hold((row) => names(row, '"kind":"hand-over"'));
        killed.host.relay(1, raw);
        await until(
          "the hand-over to wait for its save, or the question to be asked",
          rowProbe(() => journal.waiting().length > 0 || killed.asked() > 0)
        );
        await settle();
        expect(killed.asked()).toBe(once.asked);
        const kept = journal.reopened();
        journal.leave();

        const { host: restarted, asked } = await bootCounted(`${label}-again`, kept);
        const inbox = restarted.relay(1, raw, { delivered: 2 });
        await settlement(restarted, inbox);
        expect(restarted.settled(inbox)).toEqual(["done"]);
        const cards = restarted.shown(words);
        expect(cards.map(({ content }) => content.includes(MAY_BE_A_REPEAT))).toEqual([
          once.isMarked,
        ]);
        expect(asked()).toBe(0);
      })()
  );

  test.each([
    ["before Dispatch stored its answer", "nothing", 1],
    ["before Dispatch said that it stored the answer", "stored", 0],
    ["before its record was saved", "answered", 0],
  ] as const)(
    "a side question killed %s waits while Dispatch does not answer (%s), and then shows %i cards",
    async (_, reached, cards) => {
      await inRow(async () => {
        const words = "Which branch is this?";
        const raw = personMail({ mode: "btw", body: words });
        const first = dispatchReaching("reply", reached);
        const journal = new ConfirmedJournal();
        const killed = await bootRecordedHost(`btw-killed-${reached}`, journal, {
          dispatch: first.dispatch,
          runEphemeralTurn: async () => ({ replyText: "main" }),
        });
        journal.hold((row) => names(row, "answered-side-question"));
        killed.relay(1, raw);
        await first.asked;
        if (reached === "answered") {
          await until(
            "the record of the answer to wait for its save",
            rowProbe(() => journal.waiting().length > 0)
          );
        }
        const kept = journal.reopened();
        journal.leave();

        const dispatch = new RecordedDispatch(first.dispatch);
        const restarted = await bootRecordedHost(`btw-restarted-${reached}`, kept, { dispatch });
        dispatch.silent = true;
        const waiting = restarted.relay(1, raw, { delivered: 2 });
        await settlement(restarted, waiting);
        expect(restarted.settled(waiting)).toEqual(["nak"]);
        expect(restarted.shown(words)).toEqual([]);

        dispatch.silent = false;
        const inbox = restarted.relay(1, raw, { delivered: 3 });
        await settlement(restarted, inbox);
        expect(restarted.settled(inbox)).toEqual(["done"]);
        expect(restarted.shown(words)).toHaveLength(cards);
        expect(completionsIn(kept.rows).map(({ outcome }) => outcome.kind)).toEqual([
          cards === 0 ? "answered-side-question" : "conversation",
        ]);
      })();
    }
  );

  test(
    "a late side question that Dispatch refuses to show is shown as a card",
    inRow(async () => {
      const dispatch = new RecordedDispatch();
      dispatch.refusesReads = { status: 404, code: "NOT_FOUND" };
      const host = await bootRecordedHost("btw-read-refused", new ConfirmedJournal(), { dispatch });
      const raw = personMail({ mode: "btw", body: "Which branch is this?" });
      const inbox = host.relay(1, raw, { delivered: 2 });
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(host.shown("Which branch is this?")).toHaveLength(1);
    })
  );

  test(
    "a late side question stays open while Dispatch does not answer, however often it comes, and then shows one card",
    inRow(async () => {
      const dispatch = new RecordedDispatch();
      dispatch.silent = true;
      const host = await bootRecordedHost("btw-read-silent", new ConfirmedJournal(), { dispatch });
      const raw = personMail({ mode: "btw", body: "Which branch is this?" });
      for (const delivered of [2, 3, 4, 5, 6]) {
        const inbox = host.relay(1, raw, { delivered });
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["nak"]);
      }
      expect(host.shown("")).toEqual([]);

      dispatch.silent = false;
      for (const delivered of [7, 8]) {
        const inbox = host.relay(1, raw, { delivered });
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
      }
      expect(host.shown("Which branch is this?")).toHaveLength(1);
    })
  );

  test.each([
    [
      "a session's message",
      (words: string) => sessionMail("answered", { payload_summary: words }),
      { shown: 1, asked: 0, told: 0 },
    ],
    ["a person's message", (body: string) => personMail({ body }), { shown: 1, asked: 0, told: 0 }],
    [
      "a person's direct post",
      (body: string) => personMail({ body, post: true }),
      { shown: 1, asked: 0, told: 0 },
    ],
    [
      "a side question",
      (body: string) => personMail({ body, mode: "btw" }),
      { shown: 0, asked: 1, told: 1 },
    ],
  ] as const)(
    "%s that was answered does nothing when it comes again, also after a restart",
    async (kind, mail, once) =>
      await inRow(async () => {
        const words = "Is the build green?";
        const raw = mail(words);
        const label = `answered-${kind.replaceAll(/\W/g, "-")}`;
        const dispatch = new RecordedDispatch();
        let asked = 0;
        const options: RecordedHostOptions = {
          dispatch,
          runEphemeralTurn: async () => {
            asked += 1;
            return { replyText: "main" };
          },
        };
        const effects = async (into: ConfirmedJournal) => {
          await settle();
          const rows = into.rows.filter(({ type }) => type.endsWith("message"));
          const shown = rows.filter((row) => names(row, words)).length;
          return { rows: rows.length, shown, asked, told: dispatch.replies.length };
        };
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(label, journal, options);
        const storedAt = Date.now();
        const inbox = host.relay(1, raw, { storedAt });
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        journal.append("message", {
          message: { role: "assistant", content: [], stopReason: "stop" },
        });
        await journal.save();
        const first = await effects(journal);
        expect(first).toMatchObject(once);

        const again = host.relay(1, raw, { delivered: 2, storedAt });
        await settlement(host, again);
        expect(host.settled(again)).toEqual(["done"]);
        expect(await effects(journal)).toEqual(first);

        const kept = journal.reopened();
        await host.kill();
        const restarted = await bootRecordedHost(`${label}-again`, kept, options);
        const last = restarted.relay(1, raw, { delivered: 3, storedAt });
        await settlement(restarted, last);
        expect(restarted.settled(last)).toEqual(["done"]);
        expect(await effects(kept)).toEqual(first);
      })()
  );
});

describe("two stored copies of one CI-failure notice reach the agent once", () => {
  const ONCE = "legion.ci-failure/LEG-1/task-a/org/repo/abc123/build";
  const notice = (label: string, eventId: string, dedupeKey: string, once: string | null = ONCE) =>
    sessionMail(label, {
      event_id: eventId,
      source_session: "ses_daemon",
      dedupe_key: dedupeKey,
      payload: JSON.stringify(once === null ? { body: label } : { body: label, once }),
    });
  const takeover = (label: string, once?: string | null) =>
    notice(label, `evt-${label}-old`, `takeover.ses_old.evt-${label}-old`, once);
  const resent = (label: string, once?: string | null) =>
    notice(label, `evt-${label}-new`, `agent.ses_daemon.${label}-new`, once);

  test(
    "a second copy under a new event and key is not shown, also after a restart",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("once-fold", journal);
      const first = host.relay(1, takeover("once-fold"));
      await settlement(host, first);
      const second = host.relay(2, resent("once-fold"));
      await settlement(host, second);
      expect(host.settled(second)).toEqual(["done"]);
      expect(host.shown("words once-fold")).toHaveLength(1);

      const kept = journal.reopened();
      await host.kill();
      const restarted = await bootRecordedHost("once-fold-again", kept);
      const third = restarted.relay(3, notice("once-fold", "evt-once-fold-third", "agent.x.3"));
      await settlement(restarted, third);
      expect(restarted.settled(third)).toEqual(["done"]);
      expect(restarted.shown("words once-fold")).toEqual([]);
      expect(kept.cards("words once-fold")).toHaveLength(1);
    })
  );

  test(
    "a second copy that arrives while the first is in flight is not shown",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("once-flight", journal);
      const first = host.relay(1, takeover("once-flight"));
      const second = host.relay(2, resent("once-flight"));
      await settlement(host, first);
      await settlement(host, second);
      expect(host.settled(second)).toEqual(["done"]);
      expect(host.shown("words once-flight")).toHaveLength(1);
    })
  );

  test(
    "a second copy is shown when the first copy never reached the conversation",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const killed = await bootRecordedHost("once-lost", journal);
      journal.hold(() => true);
      killed.relay(1, takeover("once-lost"));
      await until(
        "the store to take the first copy",
        rowProbe(() => journal.waiting().length > 0)
      );
      const kept = journal.reopened();
      expect(kept.cards("words once-lost")).toEqual([]);
      await killed.kill();

      const restarted = await bootRecordedHost("once-lost-again", kept);
      const second = restarted.relay(2, resent("once-lost"));
      await settlement(restarted, second);
      expect(restarted.settled(second)).toEqual(["done"]);
      expect(restarted.shown("words once-lost")).toHaveLength(1);
    })
  );

  test(
    "a second copy waits while the first copy is being saved, and is not shown once it is",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("once-wait", journal);
      journal.hold((row) => JSON.stringify(row).includes("evt-once-wait-old"));
      const first = host.relay(1, takeover("once-wait"));
      const second = host.relay(2, resent("once-wait"));
      await until(
        "the store to take the first copy",
        rowProbe(() => journal.waiting().length > 0)
      );
      expect(host.settled(second)).toEqual([]);
      journal.release();
      await settlement(host, first);
      await settlement(host, second);
      expect(host.settled(second)).toEqual(["done"]);
      expect(journal.cards("words once-wait")).toHaveLength(1);
      expect(host.shown("words once-wait")).toHaveLength(1);
    })
  );

  test(
    "a second copy is not shown after a kill that kept the first copy's card but not its record",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const killed = await bootRecordedHost("once-card", journal);
      journal.hold((row) => row.type === "custom" && !beginsRecords(row));
      killed.relay(1, takeover("once-card"));
      await until(
        "the card in the conversation",
        rowProbe(() => killed.shown("words once-card").length > 0)
      );
      await until(
        "the store to take the card's record",
        rowProbe(() => journal.waiting().length > 0)
      );
      const kept = journal.reopened();
      expect(kept.cards("words once-card")).toHaveLength(1);
      await killed.kill();

      const restarted = await bootRecordedHost("once-card-again", kept);
      const second = restarted.relay(2, resent("once-card"));
      await settlement(restarted, second);
      expect(restarted.settled(second)).toEqual(["done"]);
      expect(restarted.shown("words once-card")).toEqual([]);
    })
  );

  test.each([
    ["another check", ONCE.replace("/build", "/lint")],
    ["another head", ONCE.replace("abc123", "def456")],
    ["no once", null],
  ] as const)(
    "a copy with %s is shown on its own",
    async (kind, once) =>
      await inRow(async () => {
        const label = `once-${kind.replaceAll(" ", "-")}`;
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(label, journal);
        await settlement(host, host.relay(1, takeover(label, once === null ? null : ONCE)));
        await settlement(host, host.relay(2, resent(label, once)));
        expect(host.shown(`words ${label}`)).toHaveLength(2);
      })()
  );

  test.each([
    ["in the same process", false],
    ["after a restart", true],
  ] as const)(
    "the daemon's copy that comes first is shown, and the takeover copy that comes later %s is not",
    async (when, isRestarted) =>
      await inRow(async () => {
        const label = `once-first-${when.replaceAll(" ", "-")}`;
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(label, journal);
        await settlement(host, host.relay(1, resent(label)));
        expect(host.shown(`words ${label}`)).toHaveLength(1);
        const kept = isRestarted ? journal.reopened() : journal;
        if (isRestarted) await host.kill();
        const reader = isRestarted ? await bootRecordedHost(`${label}-again`, kept) : host;
        const later = reader.relay(2, takeover(label));
        await settlement(reader, later);
        expect(reader.settled(later)).toEqual(["done"]);
        expect(kept.cards(`words ${label}`)).toHaveLength(1);
      })()
  );

  test(
    "a row lookup for one copy never finds the other copy's line, and a repeat lookup does",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("once-row", journal);
      await settlement(host, host.relay(1, takeover("once-row")));
      expect(journal.cards("words once-row")).toHaveLength(1);
      const manager = {
        ensureOnDisk: async () => undefined,
        flushSyncThenConfirm: () => journal.save(),
        getEntries: () => [...journal.rows],
        getLeafId: () => journal.branch().at(-1)?.id ?? null,
        getSessionId: () => journal.sessionId,
      } as unknown as SessionContext["sessionManager"];
      const { store, binding } = createEntryRecords({ appendEntry: () => undefined }, manager);
      const identityOf = (raw: string) =>
        frameIdentity(RECORDED_SESSION, renderInbound(raw, RECORDED_SESSION, RECORDED_AGENT));
      const own = await store.findRow(binding, identityOf(takeover("once-row")));
      expect(own.kind).toBe("found");
      const other = identityOf(resent("once-row"));
      expect(await store.findRow(binding, other)).toEqual({ kind: "absent" });
      expect(await store.findRepeat(binding, other, Date.now())).toEqual(own);
    })
  );
});
