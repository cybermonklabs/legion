import { describe, expect, jest, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { digestOfWords } from "@legion/envoy-client/host/identity";
import { hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  confirmCalls,
  personMail,
  RECORDED_MESSAGE,
  type RecordedHostOptions,
  sessionMail,
  untoldOutage,
} from "../test/confirmed-host";
import { onPassClock, rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  beginsRecords,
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
import { shutdownOnFakeClock } from "../test/shutdown-on-fake-clock";
import { completionsIn } from "../test/stored-records";
import type { RecordHost } from "./host-records";
import { ENVOY_MESSAGE } from "./missed-messages";
import { createRecordRuntime } from "./record-runtime";
import { HOST_SHUTDOWN_HANDLER_MS } from "./session-shutdown";

useRecordedRows();

const workDirectory = temporaryDirectories("host-records-");

interface HeldMail {
  readonly raw: () => string;
  readonly words: string | undefined;
  readonly part: string;
  readonly delivered?: number;
}

function cutShort(raw: string): string {
  const mail = JSON.parse(raw);
  const { event, delivery } = JSON.parse(mail.payload);
  const payload = { ...event.payload, body_truncated: true };
  return JSON.stringify({
    ...mail,
    payload: JSON.stringify({ event: { ...event, payload }, delivery }),
  });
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
    ["a row that cannot be read", "read"],
    ["a record that cannot be saved", "append"],
  ] as const)(
    "on a host that confirms nothing, %s keeps the frame open, and the card shows once",
    (_name, operation) =>
      inRow(async () => {
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`older-${operation}`, journal, { confirms: false });
        if (operation === "append") journal.fail(new Error("the journal's store did not answer"));
        else journal.failReads(() => journal.cards("words older host").length > 0);

        const inbox = host.relay(1, sessionMail("older host"));
        await until(
          "the step to be asked for again, or an answer",
          rowProbe(() => journal.refusals() > 1 || host.settled(inbox).length > 0)
        );
        expect(host.settled(inbox)).toEqual([]);
        expect(host.shown("words older host")).toHaveLength(1);

        journal.failReads(undefined);
        journal.fail(undefined);
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.shown("words older host")).toHaveLength(1);
      })()
  );

  test.each([
    ["confirms", true],
    ["confirms nothing", false],
  ] as const)(
    "on a host that %s, a shown card whose row cannot be read holds the next message",
    (_name, confirms) =>
      inRow(async () => {
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`held-${confirms}`, journal, { confirms });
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
      })()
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
    "a person's command": { ...MAIL["a person's command"], part: "/accept" },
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
  const onEachHost = <Mail>(mails: Readonly<Record<string, Mail>>) =>
    Object.entries(mails).flatMap(([kind, mail]) =>
      (["confirms", "confirms nothing"] as const).map((saves) => [kind, saves, mail] as const)
    );
  const bootCounted = async (label: string, saves: "confirms" | "confirms nothing") => {
    const cwd = workDirectory();
    const runs = join(cwd, "runs");
    const journal = new ConfirmedJournal();
    let asked = 0;
    const host = await bootRecordedHost(label, journal, {
      confirms: saves === "confirms",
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

  test.each(onEachHost(MAIL))(
    "%s that arrives while the message before it waits for its record, on a host that %s, comes once, after the store answers",
    async (kind, saves, { raw, words }) =>
      await inRow(async () => {
        const label = `behind-${kind.length}-${saves.length}`;
        const { host, journal, reached } = await bootCounted(label, saves);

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

  test.each(onEachHost(AT_DISPATCH))(
    "%s that waits for Dispatch when an outage begins, on a host that %s, comes once, after the store answers",
    async (kind, saves, { raw, words, part, delivered }) =>
      await inRow(async () => {
        const label = `outage-${kind.length}-${saves.length}`;
        const { host, journal, reached } = await bootCounted(label, saves);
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
    "an agent whose message waits for the records more than a minute reads why, and the line is saved once the store answers",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("outage-told", journal);

      await onPassClock(async (clock) => {
        journal.fail(new Error("EIO: the session store does not answer"));
        const inbox = host.relay(1, sessionMail("held"));
        await clock.steps(MINUTE, 1_000);
        expect(host.shown("Envoy inbound")).toEqual([]);

        await clock.steps(10 * MINUTE, 5_000);
        expect(host.shown("").map(({ content }) => content)).toEqual([
          expect.stringContaining("EIO: the session store does not answer"),
        ]);
        expect(journal.reopened().cards("Envoy inbound")).toEqual([]);

        journal.fail(undefined);
        await clock.steps(MINUTE, 1_000);
        expect(host.settled(inbox)).toEqual(["done"]);
        const shown = host.shown("").map(({ content }) => content);
        expect(shown.slice(0, 3)).toEqual([
          expect.stringContaining("Envoy inbound unavailable"),
          expect.stringContaining("Envoy inbound restored"),
          expect.stringContaining("words held"),
        ]);
        expect(journal.reopened().cards("Envoy inbound unavailable")).toHaveLength(1);
      });
    })
  );

  test(
    "an agent at work hears that a person's message waits for the records once its turn has ended",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("outage-told-working", journal);
      await host.startTurn();

      await onPassClock(async (clock) => {
        journal.fail(new Error("EIO: the session store does not answer"));
        host.relay(1, personMail());
        await clock.steps(5 * MINUTE, 5_000);
        expect(host.shown("Envoy inbound")).toEqual([]);

        await host.abortTurn();
        await clock.steps(1_000, 250);
        expect(host.shown("Envoy inbound unavailable")).toHaveLength(1);
      });
    })
  );

  test(
    "while Oh My Pi waits for the store with a card that it took, the plugin says nothing of its own",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("outage-taken", journal);
      await settlement(host, host.relay(1, sessionMail("before")));

      await onPassClock(async (clock) => {
        journal.fail(new Error("EIO: the session store does not answer"));
        const inbox = host.relay(2, sessionMail("taken"));
        await clock.steps(5 * MINUTE, 5_000);
        expect(journal.cards("words taken")).toHaveLength(1);
        expect(host.settled(inbox)).toEqual([]);

        journal.fail(undefined);
        await clock.steps(MINUTE, 1_000);
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.shown("Envoy inbound")).toEqual([]);
      });
    })
  );

  test.each([
    [
      "refuses",
      () => Promise.reject(new Error("EIO: the session store does not answer")),
      "EIO: the session store does not answer",
    ],
    ["never answers", () => Promise.withResolvers<never>().promise, "the store has not answered"],
  ] as const)(
    "a start whose store %s tells the agent why, once, and takes its mail once the store answers",
    (label, answer, reason) =>
      inRow(async () => {
        const before = new ConfirmedJournal();
        const earlier = await bootRecordedHost(`outage-before-${label}`, before);
        await settlement(earlier, earlier.relay(1, sessionMail("earlier")));
        await earlier.kill();

        const journal = before.reopened();
        const confirm = journal.confirm.bind(journal);
        let isDown = true;
        let isAsked = false;
        journal.confirm = (reference) => {
          if (!isDown) return confirm(reference);
          isAsked = true;
          return answer();
        };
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
          expect(host.shown("Envoy inbound").map(({ content }) => content)).toEqual([
            expect.stringContaining(reason),
          ]);

          isDown = false;
          await beats(15);
          expect(host.shown("Envoy inbound restored")).toHaveLength(1);
          const inbox = host.relay(2, sessionMail("after"));
          await clock.wait("the message's answer", () => host.settled(inbox).length > 0);
          expect(host.settled(inbox)).toEqual(["done"]);
          expect(host.shown("words after")).toHaveLength(1);
        });
      })()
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

describe("a relay that closes while Oh My Pi still holds a card", () => {
  const CARD = "words held card";

  async function heldCard(label: string, options?: RecordedHostOptions) {
    const journal = new ConfirmedJournal();
    const host = await bootRecordedHost(label, journal, options);
    const receipts = host.holdReceipts();
    const raw = sessionMail("held card");
    const inbox = host.relay(1, raw);
    await until(
      "the host to take the card",
      rowProbe(() => receipts.length > 0)
    );
    const [receipt] = receipts;
    if (receipt === undefined) throw new Error("the host took no card");
    return { host, inbox, journal, raw, receipt };
  }

  test(
    "answers for the card only once its receipt says that it is stored, and for each other frame at once",
    inRow(async () => {
      const { host, inbox, journal, raw, receipt } = await heldCard("card-switch-stored");
      const picture = holdRequest(host.dispatch, "/artifacts/");
      const other = host.relay(2, personMail({ body: PICTURED }));
      await until("the other message to wait", rowProbe(picture.isAsked));
      await receipt.record();

      await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
      expect(host.settled(other)).toEqual(["nak"]);
      expect(host.settled(inbox)).toEqual([]);

      picture.letGo();
      receipt.resolve();
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["nak"]);

      await host.switchTo(journal.reopened(), "resume");
      const again = host.relay(1, raw, { delivered: 2 });
      await settlement(host, again);
      expect(host.settled(again)).toEqual(["done"]);
      expect(host.shown(CARD)).toHaveLength(1);
    })
  );

  test(
    "answers for a card that went on into the next conversation only once its receipt is rejected",
    inRow(async () => {
      const { host, inbox, receipt } = await heldCard("card-switch-sibling");
      const sibling = new ConfirmedJournal([], "ses_sibling");
      await host.switchTo(sibling, "new");
      expect(host.settled(inbox)).toEqual([]);
      await receipt.record(sibling);
      await settle();
      expect(host.settled(inbox)).toEqual([]);

      receipt.reject();
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["nak"]);
      expect(host.shown(CARD)).toHaveLength(1);
    })
  );

  test(
    "gives a card back once its receipt is rejected without a row, and a later relay shows it once",
    inRow(async () => {
      const { host, inbox, journal, raw, receipt } = await heldCard("card-switch-rejected");
      await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
      expect(host.settled(inbox)).toEqual([]);
      receipt.reject();
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["nak"]);
      expect(host.shown(CARD)).toEqual([]);

      host.takeReceipts();
      await host.switchTo(journal.reopened(), "resume");
      const again = host.relay(1, raw, { delivered: 2 });
      await settlement(host, again);
      expect(host.settled(again)).toEqual(["done"]);
      expect(host.shown(CARD)).toHaveLength(1);
    })
  );

  test(
    "gives a card back when its receipt has not settled in the time that Oh My Pi gives a store",
    inRow(async () => {
      const { host, inbox } = await heldCard("card-switch-silent");
      jest.useFakeTimers();
      try {
        await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
        jest.advanceTimersByTime(29_999);
        await settle();
        expect(host.settled(inbox)).toEqual([]);
        jest.advanceTimersByTime(1);
        await settle();
        expect(host.settled(inbox)).toEqual(["nak"]);
        expect(host.shown(CARD)).toEqual([]);
      } finally {
        jest.useRealTimers();
      }
    })
  );

  test.each([
    ["is stored", "done", true, "resolve"],
    ["is rejected with its row in the conversation", "done", true, "reject"],
    ["is rejected without a row", "nak", false, "reject"],
  ] as const)(
    "at a shutdown, a card whose receipt %s ends its frame with %s",
    async (_, answer, stored, settles) =>
      await inRow(async () => {
        const leaving = Promise.withResolvers<void>();
        const { host, inbox, journal, receipt } = await heldCard(
          `card-shutdown-${settles}-${stored}`,
          { leaving: leaving.promise }
        );
        const ended = host.shutDown();
        await settle();
        expect(host.settled(inbox)).toEqual([]);

        if (stored) await receipt.record();
        receipt[settles]();
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual([answer]);
        expect(host.shown(CARD)).toHaveLength(stored ? 1 : 0);
        expect(completionsIn(journal.reopened().rows).map(({ outcome }) => outcome.kind)).toEqual(
          stored ? ["conversation"] : []
        );
        leaving.resolve();
        await ended;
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
    "a shutdown does not outlast its deadline for a receipt that never settles, and the next start shows the card once",
    inRow(async () => {
      const { host, inbox, journal, raw } = await heldCard("card-shutdown-silent", {
        leaving: new Promise(() => undefined),
      });
      const { tookMs } = await shutdownOnFakeClock(() => host.shutDown());
      expect(tookMs).toBeLessThan(HOST_SHUTDOWN_HANDLER_MS);
      expect(host.settled(inbox)).toEqual([]);
      expect(host.shown(CARD)).toEqual([]);

      const restarted = await bootRecordedHost("card-shutdown-next", journal.reopened());
      const again = restarted.relay(1, raw, { delivered: 2 });
      await settlement(restarted, again);
      expect(restarted.settled(again)).toEqual(["done"]);
      expect(restarted.shown(CARD)).toHaveLength(1);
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

describe("showCard under confirmed request durability", () => {
  test("rejects promptly when a queued confirmed card is withdrawn unwritten, and confirms a written row if durable fails after append", async () => {
    const journal = new ConfirmedJournal([], "ses_withdrawn_card");
    const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
    let writeRowBeforeReject = false;
    const host = {
      appendEntry: () => {
        throw new Error("confirmed runtime must not use unconfirmed appendEntry");
      },
      appendEntryConfirmed,
      sendMessageConfirmed: (message: {
        readonly customType: string;
        readonly content: string;
        readonly display: boolean;
        readonly details?: unknown;
      }) => {
        if (writeRowBeforeReject) {
          journal.append("custom_message", {
            customType: message.customType,
            content: message.content,
            display: message.display,
            details: message.details,
          });
        }
        const durable = Promise.reject(new Error("queued message withdrawn"));
        durable.catch(() => undefined);
        return { admitted: Promise.resolve(), durable };
      },
    } as unknown as RecordHost;
    const manager = {
      ...confirming,
      getEntries: () => [...journal.rows],
      getLeafId: () => journal.branch().at(-1)?.id ?? null,
      getSessionId: () => journal.sessionId,
    } as unknown as SessionContext["sessionManager"];
    const runtime = createRecordRuntime({
      host,
      manager,
      log: () => undefined,
      outage: untoldOutage(),
    });
    try {
      const withdrawn = {
        sessionId: journal.sessionId,
        source: "agent",
        sessionMail: true,
        sender: "peer",
        wordsDigest: digestOfWords("dropped before write"),
        eventId: "ev-withdrawn",
      };
      const outcome = runtime.showCard(
        withdrawn,
        {
          customType: ENVOY_MESSAGE,
          content: "envoy:\n  id: ev-withdrawn",
          display: true,
          details: { envoyIdentity: withdrawn },
        },
        { deliverAs: "aside", triggerTurn: true }
      );
      await expect(outcome).rejects.toThrow("queued message withdrawn");

      writeRowBeforeReject = true;
      const written = {
        sessionId: journal.sessionId,
        source: "agent",
        sessionMail: true,
        sender: "peer",
        wordsDigest: digestOfWords("already appended"),
        eventId: "ev-written",
      };
      const confirmed = await runtime.showCard(
        written,
        {
          customType: ENVOY_MESSAGE,
          content: "envoy:\n  id: ev-written",
          display: true,
          details: { envoyIdentity: written },
        },
        { deliverAs: "aside", triggerTurn: true }
      );
      expect(confirmed.kind).toBe("conversation");
    } finally {
      runtime.close();
    }
  });
});
