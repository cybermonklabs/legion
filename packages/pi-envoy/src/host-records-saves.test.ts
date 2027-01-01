import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { COMMAND_LATE_REPLY } from "@legion/envoy-client/host/record-delivery";
import { recordsOutage, recordsOutageShow } from "@legion/envoy-client/host/records-outage";
import { hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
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
  beginsRecords,
  cutShort,
  holdRequest,
  issueComment,
  MINUTE,
  names,
  PICTURED,
  recorded,
  settlement,
  useRecordedRows,
  WORDS,
} from "../test/recorded-rows";
import { completionsIn } from "../test/stored-records";
import { HOST_SHUTDOWN_HANDLER_MS } from "./session-shutdown";

useRecordedRows();

const workDirectory = temporaryDirectories("host-records-");

interface HeldMail {
  readonly raw: () => string;
  readonly words: string | undefined;
  readonly part: string;
  readonly delivered?: number;
}

test(
  "the words of a session's message stand in its card alone, and not in its record",
  inRow(async () => {
    const journal = new ConfirmedJournal();
    const host = await bootRecordedHost("words-once", journal);
    await settlement(host, host.relay(1, sessionMail("addressed")));
    expect(completionsIn(journal.rows)).toHaveLength(1);
    const holding = journal.rows.filter((row) => JSON.stringify(row).includes("words addressed"));
    expect(holding.map(({ type }) => type)).toEqual(["custom_message"]);
  })
);

describe("a delivery is answered after what it did is saved", () => {
  test(
    "waits for the addressed entry before done",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("addressed-entry", journal);
      journal.hold((row) => row.type === "custom_message");

      const inbox = host.relay(1, sessionMail("addressed"));
      await until(
        "the card's row",
        rowProbe(() => journal.cards("words addressed").length > 0)
      );
      await settle();
      expect(host.settled(inbox)).toEqual([]);

      journal.hold((row) => row.type === "custom");
      await until(
        "the card in the conversation",
        rowProbe(() => host.shown("words addressed").length > 0)
      );
      await settle();
      expect(host.settled(inbox)).toEqual([]);

      journal.release();
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(journal.cards("words addressed")).toHaveLength(1);
    })
  );

  test(
    "a person's turn waits while the step before it is unavailable, and runs once after it",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("turn-refused", journal);
      journal.fail(new Error("the journal's store did not answer"));

      const inbox = host.relay(1, personMail());
      await until(
        "the step to be asked for again, or the turn itself",
        rowProbe(() => journal.refusals() > 1 || host.typed.length > 0)
      );
      expect(host.typed).toEqual([]);
      expect(host.settled(inbox)).toEqual([]);

      journal.fail(undefined);
      await settlement(host, inbox);
      expect(host.typed).toEqual([{ text: "Where is the dashboard?", tag: RECORDED_MESSAGE }]);
      expect(host.settled(inbox)).toEqual(["done"]);
    })
  );

  test.each([
    ["a row that cannot be read", "read", 1],
    ["a record that cannot be written", "append", 0],
  ] as const)(
    "on an Oh My Pi that cannot say when a line is saved, %s keeps the frame open, and the card shows once",
    (_name, operation, shownMeanwhile) =>
      inRow(async () => {
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`older-${operation}`, journal, { tellsSaves: false });
        if (operation === "append") journal.fail(new Error("the journal's store did not answer"));
        else journal.failReads(() => journal.cards("words older host").length > 0);

        const inbox = host.relay(1, sessionMail("older host"));
        await until(
          "the step to be asked for again, or an answer",
          rowProbe(() => journal.refusals() > 1 || host.settled(inbox).length > 0)
        );
        expect(host.settled(inbox)).toEqual([]);
        expect(host.shown("words older host")).toHaveLength(shownMeanwhile);

        journal.failReads(undefined);
        journal.fail(undefined);
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.shown("words older host")).toHaveLength(1);
      })()
  );

  test(
    "a shown card whose row cannot be read holds the next message",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("held-next", journal);
      journal.failReads(() => journal.cards("words held first").length > 0);

      const first = host.relay(1, sessionMail("held first"));
      await until(
        "the first card's row to be read again",
        rowProbe(() => journal.refusals() > 1)
      );
      const second = host.relay(2, sessionMail("held second"));
      const before = journal.refusals();
      await until(
        "three more refusals",
        rowProbe(() => journal.refusals() >= before + 3)
      );
      expect(host.shown("words held first")).toHaveLength(1);
      expect(host.shown("words held second")).toEqual([]);
      for (const inbox of [first, second]) expect(host.settled(inbox)).toEqual([]);

      journal.failReads(undefined);
      for (const inbox of [first, second]) {
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
      }
      expect(host.shown("words held second")).toHaveLength(1);
    })
  );

  test(
    "a store outage holds each message with progress, and each shows once after it",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("store-outage", journal);

      await onPassClock(async (clock) => {
        journal.fail(new Error("EIO: the session store does not answer"));
        const inboxes = [1, 2, 3].map((seq) => host.relay(seq, sessionMail(`outage-${seq}`)));
        await clock.steps(5 * 60_000, 5_000);

        for (const inbox of inboxes) {
          expect(host.settled(inbox)).toEqual([]);
          expect(host.replies(inbox)).toContain("progress");
        }
        expect(host.shown("words outage-")).toEqual([]);

        journal.fail(undefined);
        await clock.steps(60_000, 1_000);

        for (const inbox of inboxes) expect(host.settled(inbox)).toEqual(["done"]);
        expect(
          host.shown("words outage-").map(({ content }) => /words outage-\d/.exec(content)?.[0])
        ).toEqual(["words outage-1", "words outage-2", "words outage-3"]);
      });
    })
  );

  const MAIL = {
    "a session's mail": { raw: () => sessionMail("second"), words: "words second" },
    "a person's message": { raw: () => personMail(), words: WORDS },
    "a person's command": {
      raw: () => personMail({ body: "!echo run >> runs" }),
      words: undefined,
    },
  };
  const AT_DISPATCH: Readonly<Record<string, HeldMail>> = {
    "a person's message": { ...MAIL["a person's message"], part: "/accept" },
    "a person's comment with a picture": {
      raw: () => issueComment(RECORDED_MESSAGE, PICTURED),
      words: WORDS,
      part: "/artifacts/",
    },
    "a side question whose text came cut short": {
      raw: () => cutShort(personMail({ mode: "btw" })),
      words: WORDS,
      part: `/messages/${RECORDED_MESSAGE}`,
    },
    "a side question that came late": {
      raw: () => personMail({ mode: "btw" }),
      words: WORDS,
      part: `/messages/${RECORDED_MESSAGE}`,
      delivered: 2,
    },
  };
  const bootCounted = async (label: string) => {
    const cwd = workDirectory();
    const runs = join(cwd, "runs");
    const journal = new ConfirmedJournal();
    let asked = 0;
    const host = await bootRecordedHost(label, journal, {
      cwd,
      runEphemeralTurn: async () => {
        asked += 1;
        return { replyText: "main" };
      },
    });
    const reached = (words: string | undefined): number => {
      if (words !== undefined) {
        const typed = host.typed.filter(({ text }) => text.includes(words));
        return asked + host.shown(words).length + typed.length;
      }
      return existsSync(runs) ? readFileSync(runs, "utf8").split("run\n").length - 1 : 0;
    };
    return { host, journal, reached };
  };

  test.each(Object.entries(MAIL))(
    "%s that arrives while the message before it waits for its record, comes once, after the store answers",
    async (kind, { raw, words }) =>
      await inRow(async () => {
        const label = `behind-${kind.length}`;
        const { host, journal, reached } = await bootCounted(label);

        await onPassClock(async (clock) => {
          journal.fail(
            new Error("the journal's store did not answer"),
            () => host.shown("words first").length > 0
          );
          const first = host.relay(1, sessionMail("first"));
          await clock.steppingUntil(
            "the first message's record to be refused",
            () => journal.refusals() > 1,
            MINUTE,
            100
          );
          const second = host.relay(2, raw());
          await clock.steps(MINUTE, 1_000);
          expect(reached(words)).toBe(0);
          expect(host.dispatch.accepts).toEqual([]);
          expect([first, second].map(host.settled)).toEqual([[], []]);

          journal.fail(undefined);
          await clock.steppingUntil(
            "both messages to settle",
            () => [first, second].every((inbox) => host.settled(inbox).length > 0),
            2 * MINUTE,
            1_000
          );
          expect([first, second].map(host.settled)).toEqual([["done"], ["done"]]);
          expect(host.shown("words first")).toHaveLength(1);
          expect(reached(words)).toBe(1);
        });
      })()
  );

  test.each(Object.entries(AT_DISPATCH))(
    "%s that waits for Dispatch when an outage begins, comes once, after the store answers",
    async (kind, { raw, words, part, delivered }) =>
      await inRow(async () => {
        const label = `outage-${kind.length}`;
        const { host, journal, reached } = await bootCounted(label);
        const held = holdRequest(host.dispatch, part);

        await onPassClock(async (clock) => {
          const first = host.relay(1, raw(), { delivered: delivered ?? 1 });
          await clock.wait("the message to wait for Dispatch", held.isAsked);
          journal.fail(new Error("the journal's store did not answer"));
          const next = host.relay(
            2,
            personMail({
              message: "55555555-5555-4555-8555-555555555555",
              event: "dispatch-next",
              body: "Is the build green?",
            })
          );
          await clock.steppingUntil(
            "the next message's save to be refused",
            () => journal.refusals() > 1,
            MINUTE,
            100
          );
          held.letGo();
          await clock.steps(MINUTE, 1_000);
          expect(reached(words)).toBe(0);
          expect([first, next].map(host.settled)).toEqual([[], []]);

          journal.fail(undefined);
          await clock.steppingUntil(
            "both messages to settle",
            () => [first, next].every((inbox) => host.settled(inbox).length > 0),
            2 * MINUTE,
            1_000
          );
          expect([first, next].map(host.settled)).toEqual([["done"], ["done"]]);
          expect(reached(words)).toBe(1);
        });
      })()
  );

  test(
    "a command accepted before a minute-long store outage does not run once the store answers, and its person is told so",
    inRow(async () => {
      const { host, journal, reached } = await bootCounted("command-outage-late");
      const held = holdRequest(host.dispatch, "/accept");
      await onPassClock(async (clock) => {
        const first = host.relay(1, MAIL["a person's command"].raw());
        await clock.wait("the command to wait for Dispatch", held.isAsked);
        journal.fail(new Error("the journal's store did not answer"));
        const next = host.relay(
          2,
          personMail({
            message: "55555555-5555-4555-8555-555555555555",
            event: "dispatch-next",
            body: "Is the build green?",
          })
        );
        await clock.steppingUntil(
          "the next message's save to be refused",
          () => journal.refusals() > 1,
          MINUTE,
          100
        );
        held.letGo();
        await clock.steps(MINUTE, 1_000);
        expect(reached(undefined)).toBe(0);
        expect([first, next].map(host.settled)).toEqual([[], []]);
        journal.fail(undefined);
        await clock.steppingUntil(
          "both messages to settle",
          () => [first, next].every((inbox) => host.settled(inbox).length > 0),
          2 * MINUTE,
          1_000
        );
        expect([first, next].map(host.settled)).toEqual([["done"], ["done"]]);
        expect(reached(undefined)).toBe(0);
        expect(host.dispatch.replies.map(({ body }) => body)).toEqual([
          expect.objectContaining({
            attempt: 1,
            body: COMMAND_LATE_REPLY,
            command_outcome: "not_sent",
          }),
        ]);
      });
    })
  );

  test(
    "an agent whose message waits for the records more than a minute sees the outage logged, not shown, and the line is saved once the store answers",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("outage-told", journal);
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });

      await onPassClock(async (clock) => {
        journal.fail(new Error("EIO: the session store does not answer"));
        const inbox = host.relay(1, sessionMail("held"));
        await clock.steps(MINUTE, 1_000);
        expect(host.shown("Envoy inbound")).toEqual([]);
        expect(warnings.filter((m) => m.includes("Envoy inbound"))).toEqual([]);

        await clock.steps(10 * MINUTE, 5_000);
        expect(host.shown("Envoy inbound")).toEqual([]);
        expect(warnings.filter((m) => m.includes("Envoy inbound unavailable"))).toHaveLength(1);
        expect(
          warnings.filter((m) => m.includes("EIO: the session store does not answer"))
        ).toHaveLength(1);
        expect(journal.reopened().cards("Envoy inbound")).toEqual([]);

        journal.fail(undefined);
        await clock.steps(MINUTE, 1_000);
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.shown("Envoy inbound")).toEqual([]);
        expect(warnings.filter((m) => m.includes("Envoy inbound restored"))).toHaveLength(1);
        expect(host.shown("words held")).toHaveLength(1);
        expect(journal.reopened().cards("Envoy inbound unavailable")).toEqual([]);
      });
      stopSink();
    })
  );

  test(
    "an agent at work sees the records outage logged, not shown, once its turn has ended",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("outage-told-working", journal);
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });
      await host.startTurn();

      await onPassClock(async (clock) => {
        journal.fail(new Error("EIO: the session store does not answer"));
        host.relay(1, personMail());
        await clock.steps(5 * MINUTE, 5_000);
        expect(host.shown("Envoy inbound")).toEqual([]);

        await host.abortTurn();
        await clock.steps(1_000, 250);
        expect(host.shown("Envoy inbound unavailable")).toEqual([]);
        expect(warnings.filter((m) => m.includes("Envoy inbound unavailable"))).toHaveLength(1);
      });
      stopSink();
    })
  );

  test(
    "an agent that has a card whose line the store does not take sees the outage logged, and has the card once",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("outage-taken", journal);
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });
      await settlement(host, host.relay(1, sessionMail("before")));

      await onPassClock(async (clock) => {
        journal.fail(
          new Error("EIO: the session store does not answer"),
          (row) => row.type === "custom_message"
        );
        const inbox = host.relay(2, sessionMail("taken"));
        await clock.steps(5 * MINUTE, 5_000);
        expect(host.shown("words taken")).toHaveLength(1);
        expect(host.settled(inbox)).toEqual([]);
        expect(host.shown("Envoy inbound unavailable")).toEqual([]);
        expect(warnings.filter((m) => m.includes("Envoy inbound unavailable"))).toHaveLength(1);

        journal.fail(undefined);
        await clock.steps(MINUTE, 1_000);
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.shown("words taken")).toHaveLength(1);
        expect(host.shown("Envoy inbound restored")).toEqual([]);
        expect(warnings.filter((m) => m.includes("Envoy inbound restored"))).toHaveLength(1);
      });
      stopSink();
    })
  );

  test.each([
    [
      "refuses",
      () => Promise.reject(new Error("EIO: the session store does not answer")),
      "EIO: the session store does not answer",
    ],
    ["never answers", () => Promise.withResolvers<never>().promise, "no save within 10 seconds"],
  ] as const)(
    "a start whose store %s logs the outage, and takes its mail once the store answers",
    (label, answer, reason) =>
      inRow(async () => {
        const before = new ConfirmedJournal();
        const earlier = await bootRecordedHost(`outage-before-${label}`, before);
        await settlement(earlier, earlier.relay(1, sessionMail("earlier")));
        await earlier.kill();

        const journal = before.reopened();
        const save = journal.save.bind(journal);
        let isDown = true;
        let isAsked = false;
        journal.save = () => {
          if (!isDown) return save();
          isAsked = true;
          return answer();
        };
        const warnings: string[] = [];
        const stopSink = rowLogSink((entry) => {
          if (entry.level === "warn") warnings.push(entry.message);
        });
        await onPassClock(async (clock) => {
          const booting = bootRecordedHost(`outage-start-${label}`, journal);
          await clock.wait("the start to ask its store", () => isAsked);
          const host = await clock.stepping("the start", booting, 2 * MINUTE, 1_000);
          const beats = async (count: number): Promise<void> => {
            for (let beat = 0; beat < count; beat += 1) {
              await clock.steps(15_000, 1_000);
              await host.beat();
            }
          };
          await beats(20);
          expect(host.shown("Envoy inbound")).toEqual([]);
          expect(warnings.filter((m) => m.includes(reason))).toHaveLength(1);

          isDown = false;
          await beats(15);
          expect(host.shown("Envoy inbound restored")).toEqual([]);
          expect(warnings.filter((m) => m.includes("Envoy inbound restored"))).toHaveLength(1);
          const inbox = host.relay(2, sessionMail("after"));
          await clock.wait("the message's answer", () => host.settled(inbox).length > 0);
          expect(host.settled(inbox)).toEqual(["done"]);
          expect(host.shown("words after")).toHaveLength(1);
        });
        stopSink();
      })()
  );

  test(
    "a start whose last failed try was before the minute logs the outage, and then the recovery",
    inRow(async () => {
      const before = new ConfirmedJournal();
      const earlier = await bootRecordedHost("outage-minute-before", before);
      await settlement(earlier, earlier.relay(1, sessionMail("earlier")));
      await earlier.kill();

      const journal = before.reopened();
      const save = journal.save.bind(journal);
      let isDown = true;
      let isAsked = false;
      journal.save = () => {
        if (!isDown) return save();
        isAsked = true;
        return Promise.reject(new Error("EIO: the session store does not answer"));
      };
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });
      await onPassClock(async (clock) => {
        const booting = bootRecordedHost("outage-minute", journal);
        await clock.wait("the start to ask its store", () => isAsked);
        const host = await clock.stepping("the start", booting, MINUTE / 2, 1_000);
        await clock.steps(15_000, 1_000);
        await host.beat();
        expect(host.shown("Envoy inbound")).toEqual([]);
        expect(warnings.filter((m) => m.includes("Envoy inbound"))).toEqual([]);

        await clock.steps(MINUTE, 1_000);
        isDown = false;
        await host.beat();
        await clock.steps(1_000, 100);
        expect(host.shown("Envoy inbound")).toEqual([]);
        expect(warnings.filter((m) => m.includes("Envoy inbound unavailable"))).toHaveLength(1);
        expect(warnings.filter((m) => m.includes("Envoy inbound restored"))).toHaveLength(1);
      });
      stopSink();
    })
  );

  test(
    "a frame whose row was not saved goes back when its session closes, and shows in that session alone",
    inRow(async () => {
      const left = new ConfirmedJournal();
      const host = await bootRecordedHost("closed-binding", left);
      left.hold((row) => row.type === "custom_message");
      const raw = sessionMail("bound");
      const inbox = host.relay(1, raw);
      await until(
        "the card's row",
        rowProbe(() => left.cards("words bound").length > 0)
      );

      const next = new ConfirmedJournal([], "ses_after_new");
      await host.switchTo(next, "new");
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["nak"]);
      expect(next.rows.filter((row) => names(row, "evt-bound"))).toEqual([]);

      const resumed = left.reopened();
      await host.switchTo(resumed, "resume");
      const again = host.relay(1, raw, { delivered: 2 });
      await settlement(host, again);
      expect(host.settled(again)).toEqual(["done"]);
      expect(resumed.cards("words bound")).toHaveLength(1);
      expect(next.cards("words bound")).toEqual([]);
    })
  );
});

test(
  "control: a lost record notice is shown with restart advice, while a recoverable refusal is logged only",
  inRow(async () => {
    const notices: string[] = [];
    const warnings: string[] = [];
    await onPassClock(async (clock) => {
      const outage = recordsOutage({
        show: recordsOutageShow(
          (text) => notices.push(text),
          (text) => warnings.push(text)
        ),
        stopping: () => false,
      });
      const message = Promise.withResolvers<void>();
      outage.waits(message.promise);

      outage.refused({ kind: "unavailable", reason: "EIO: disk full" }, "/state/records.jsonl");
      await clock.steps(2 * MINUTE, 1_000);
      expect(warnings.filter((m) => m.includes("Envoy inbound unavailable"))).toHaveLength(1);
      expect(warnings.filter((m) => m.includes("EIO: disk full"))).toHaveLength(1);
      expect(notices).toEqual([]);

      outage.answered();
      expect(warnings.filter((m) => m.includes("Envoy inbound restored"))).toHaveLength(1);
      expect(notices).toEqual([]);

      const lost = Promise.withResolvers<void>();
      outage.waits(lost.promise);
      outage.refused(
        { kind: "unavailable", reason: "the record file was truncated", lost: true },
        "/state/records.jsonl"
      );
      await clock.steps(2 * MINUTE, 1_000);
      expect(notices).toHaveLength(1);
      expect(notices[0]).toContain("Envoy inbound unavailable");
      expect(notices[0]).toContain("restart");
      expect(warnings.filter((m) => m.includes("the record file was truncated"))).toEqual([]);

      message.resolve();
      lost.resolve();
    });
  })
);

describe("a session that ends while its store takes a card's line", () => {
  const CARD = "words held card";

  async function heldCard(label: string) {
    const journal = new ConfirmedJournal();
    const host = await bootRecordedHost(label, journal);
    journal.hold((row) => row.type === "custom_message");
    const raw = sessionMail("held card");
    const inbox = host.relay(1, raw);
    await until(
      "the store to take the card's line",
      rowProbe(() => journal.waiting().length > 0)
    );
    return { host, inbox, journal, raw };
  }

  test.each([
    ["had saved", "all", 1],
    ["had not saved", "confirmed", 2],
  ] as const)(
    "a change of session sends each open frame back at once, and a card whose line the store %s comes back right",
    async (saved, rows, shown) =>
      await inRow(async () => {
        const { host, inbox, journal, raw } = await heldCard(`card-switch-${rows}`);
        const other = host.relay(2, sessionMail("other card"));
        await until(
          "the other card's note to wait for its save",
          rowProbe(() => journal.rows.some((row) => names(row, "evt-other card")))
        );
        expect([inbox, other].map(host.settled)).toEqual([[], []]);

        await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
        expect([inbox, other].map(host.settled)).toEqual([["nak"], ["nak"]]);

        await host.switchTo(journal.reopened(rows), "resume");
        const again = host.relay(1, raw, { delivered: 2 });
        await settlement(host, again);
        expect(host.settled(again)).toEqual(["done"]);
        expect(host.shown(CARD)).toHaveLength(shown);
        expect(host.shown(MAY_BE_A_REPEAT)).toHaveLength(saved === "had saved" ? 0 : 1);
      })()
  );

  test(
    "a side question that is answered while the session shuts down is on record as answered",
    inRow(async () => {
      const asked = Promise.withResolvers<void>();
      const reply = Promise.withResolvers<{ readonly replyText: string }>();
      const leaving = Promise.withResolvers<void>();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("side-question-shutdown", journal, {
        leaving: leaving.promise,
        runEphemeralTurn: () => {
          asked.resolve();
          return reply.promise;
        },
      });
      host.relay(1, personMail({ mode: "btw", body: "Which branch is this?" }));
      await asked.promise;
      const ended = host.shutDown();
      await settle();
      reply.resolve({ replyText: "main" });
      await until(
        "Dispatch to have the answer",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
      leaving.resolve();
      await ended;
      expect(recorded(journal)).toBe("answered-side-question");
    })
  );

  test(
    "a shutdown does not wait for a store that is silent, and the next start shows the card with the word that it may be a repeat",
    inRow(async () => {
      const { host, inbox, journal, raw } = await heldCard("card-shutdown-silent");
      const began = performance.now();
      await host.shutDown();
      expect(performance.now() - began).toBeLessThan(HOST_SHUTDOWN_HANDLER_MS);
      expect(host.settled(inbox)).not.toContain("done");

      const restarted = await bootRecordedHost("card-shutdown-next", journal.reopened());
      const again = restarted.relay(1, raw, { delivered: 2 });
      await settlement(restarted, again);
      expect(restarted.settled(again)).toEqual(["done"]);
      expect(restarted.shown(CARD)).toHaveLength(1);
      expect(restarted.shown(MAY_BE_A_REPEAT)).toHaveLength(1);
    })
  );
});

describe("the first card of a journal", () => {
  const begun = (journal: ConfirmedJournal): number =>
    journal.rows.findIndex((row) =>
      (hostRecordsFromEntry(row) ?? []).some((record) =>
        Bun.deepMatch({ kind: "initialization", sessionId: journal.sessionId }, record)
      )
    );

  test.each(["a new session with no turn yet", "a session after `/new`", "a fork"])(
    "%s saves an entry of its own before its first card",
    async (start) =>
      await inRow(async () => {
        const first = new ConfirmedJournal();
        const host = await bootRecordedHost("first-card", first);
        if (start !== "a new session with no turn yet") {
          const held = host.relay(1, sessionMail("before"));
          await settlement(host, held);
          const rows = start === "a fork" ? first.reopened().rows : [];
          await host.switchTo(new ConfirmedJournal(rows, "ses_first_card"), "new");
        }
        const inbox = host.relay(2, sessionMail("first"));
        await settlement(host, inbox);

        expect(host.settled(inbox)).toEqual(["done"]);
        const journal = host.journal();
        const [card, ...others] = journal.cards("words first");
        expect(others).toEqual([]);
        expect(begun(journal)).toBeGreaterThanOrEqual(0);
        expect(begun(journal)).toBeLessThan(journal.rows.findIndex((row) => row === card));
      })()
  );

  test(
    "cards wait, unsent and in order, while that entry cannot be saved",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("first-entry-held", journal);
      journal.hold(beginsRecords);
      const inboxes = [1, 2].map((seq) => host.relay(seq, sessionMail(`held-${seq}`)));
      await until(
        "the entry to wait for its store",
        rowProbe(() => journal.waiting().length > 0)
      );
      expect(host.shown("words held-")).toEqual([]);
      for (const inbox of inboxes) expect(host.settled(inbox)).toEqual([]);

      journal.release();
      for (const inbox of inboxes) await settlement(host, inbox);
      for (const inbox of inboxes) expect(host.settled(inbox)).toEqual(["done"]);
      expect(
        host.shown("words held-").map(({ content }) => /words held-\d/.exec(content)?.[0])
      ).toEqual(["words held-1", "words held-2"]);
      expect(journal.rows.filter(beginsRecords)).toHaveLength(1);
    })
  );
});
