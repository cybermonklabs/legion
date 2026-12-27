import { describe, expect, setSystemTime, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { renderInbound } from "@legion/envoy-client/delivery";
import type { ConfirmedHostRecords } from "@legion/envoy-client/host/records";
import { recordsConformance } from "@legion/envoy-client/test/host-records-conformance";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span, until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  confirmCalls,
  ConfirmedJournal,
  earlierRow,
  type JournalRow,
  personMail,
  RECORDED_AGENT,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  RECORDED_STREAM,
  RecordedDispatch,
  sessionMail,
} from "../test/confirmed-host";
import {
  onPassClock,
  rowLogSink,
  rowProbe,
  settle,
  targetedDispatchEnvelope,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { cardDetails, createEntryRecords, type RecordHost } from "./host-records";
import { ENVOY_MESSAGE } from "./missed-messages";

useExtensionHarness();
restoreEnvironment(["ENVOY_ROLE_TOPICS", "LEGION_HOST_RECORDS_PROOF_DIR"]);

const HOUR = 60 * 60_000;
const workDirectory = temporaryDirectories("host-records-");

const settlement = (
  host: { readonly settled: (inbox: string) => readonly string[] },
  inbox: string
) =>
  until(
    "the host to settle the frame",
    rowProbe(() => host.settled(inbox).length > 0)
  );

const typedRows = (journal: ConfirmedJournal): JournalRow[] =>
  journal.rows.filter((row) => row.type === "message");

const names = (row: JournalRow, id: string): boolean => JSON.stringify(row).includes(id);

/** Makes one step of a delivery unavailable, as a proof does, until it is cleared. */
function refuseStep(operation: "before-hand" | "before-spawn") {
  const directory = workDirectory();
  const events = join(directory, "events.jsonl");
  const control = { operation, action: "unavailable" };
  writeFileSync(join(directory, "control.json"), JSON.stringify(control));
  process.env.LEGION_HOST_RECORDS_PROOF_DIR = directory;
  return {
    asked: (): number =>
      existsSync(events)
        ? readFileSync(events, "utf8").split(`"operation":"${operation}"`).length - 1
        : 0,
    clear: (): void => {
      delete process.env.LEGION_HOST_RECORDS_PROOF_DIR;
    },
  };
}

/** The rows an Oh My Pi without these records left for one card it showed at `at`. */
function shownByEarlierBuild(raw: string, at: number): JournalRow[] {
  const { event_id, dedupe_key } = JSON.parse(raw) as Record<string, string>;
  return [
    earlierRow(
      "custom_message",
      {
        customType: "envoy-message",
        content: renderInbound(raw, RECORDED_SESSION, RECORDED_AGENT).content,
        display: true,
        details: { event_id, dedupe_key },
      },
      at
    ),
    earlierRow(
      "custom",
      { customType: "envoy-replay-delivered", data: { event_id, dedupe_key, at } },
      at
    ),
  ];
}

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
      const host = await bootRecordedHost("turn-refused", new ConfirmedJournal());
      const step = refuseStep("before-hand");

      const inbox = host.relay(1, personMail());
      await until(
        "the step to be asked for again, or the turn itself",
        rowProbe(() => step.asked() > 1 || host.typed.length > 0)
      );
      expect(host.typed).toEqual([]);
      expect(host.settled(inbox)).toEqual([]);

      step.clear();
      await settlement(host, inbox);
      expect(host.typed).toEqual([{ text: "Where is the dashboard?", tag: RECORDED_MESSAGE }]);
      expect(host.settled(inbox)).toEqual(["done"]);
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

  test(
    "a card saved just before a kill does not show again 73 hours later",
    inRow(async () => {
      const raw = sessionMail("unrecorded");
      const journal = new ConfirmedJournal();
      const killed = await bootRecordedHost("unrecorded-killed", journal);
      journal.hold((row) => row.type === "custom");
      killed.relay(1, raw);
      await until(
        "the card in the conversation",
        rowProbe(() => killed.shown("words unrecorded").length > 0)
      );
      const [card] = journal.cards("words unrecorded");
      if (card === undefined) throw new Error("the card has no row");
      const binding = journal.binding();
      await journal.confirm(journal.reference(binding, card.id));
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

  for (const confirms of [true, false]) {
    test(
      `ids and keys match only within one sender and one source (host confirms: ${confirms})`,
      inRow(async () => {
        const host = await bootRecordedHost(`sources-${confirms}`, new ConfirmedJournal(), {
          confirms,
        });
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
  }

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
      expect(unseen.shown("Where is the dashboard?")).toHaveLength(1);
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
      })
    );
  }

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
      journal.hold((row) => row.type === "custom");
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
    "an Oh My Pi that confirms nothing is logged once, and no agent is told",
    inRow(async () => {
      const lines: string[] = [];
      rowLogSink(({ message }) => {
        if (message.includes("does not confirm its entries")) lines.push(message);
      });
      const host = await bootRecordedHost("unconfirmed-line", new ConfirmedJournal(), {
        confirms: false,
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
});

describe("a person's shell command runs at most once", () => {
  const expectToldNotKnown = (dispatch: RecordedDispatch): void => {
    expect(dispatch.replies.map(({ path }) => path)).toEqual([
      `/api/v1/messages/${RECORDED_MESSAGE}/reply`,
    ]);
    expect(["ran", "refused", "not_sent"]).not.toContain(
      dispatch.replies[0]?.body.command_outcome
    );
  };

  test(
    "a command sent before the first start of these records does not run, and its result is told as not known",
    inRow(async () => {
      const cwd = workDirectory();
      const history = shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR);
      const host = await bootRecordedHost("command-before", new ConfirmedJournal(history), { cwd });

      const mail = personMail({ body: "!touch ran", issuedAt: Date.now() - HOUR });
      const inbox = host.relay(1, mail);
      await settlement(host, inbox);
      expect(existsSync(join(cwd, "ran"))).toBe(false);
      expect(host.settled(inbox)).toEqual(["done"]);
      expectToldNotKnown(host.dispatch);
    })
  );

  test(
    "a command an earlier build confirmed and never started does not run, and its result is told as not known",
    inRow(async () => {
      const cwd = workDirectory();
      const body = "!touch ran";
      const issuedAt = Date.now() - 5_000;
      const pending = earlierRow(
        "custom",
        {
          customType: "envoy-dispatch-command-receipt",
          data: {
            session_id: RECORDED_SESSION,
            message_id: RECORDED_MESSAGE,
            attempt: 1,
            state: "pending",
            body,
            mode: "steer",
            confirmed_at_ms: issuedAt,
          },
        },
        issuedAt
      );
      const history = shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR);
      const host = await bootRecordedHost(
        "command-confirmed-before",
        new ConfirmedJournal([...history, pending]),
        { cwd }
      );

      const inbox = host.relay(1, personMail({ body, issuedAt }), { delivered: 2 });
      await settlement(host, inbox);
      expect(existsSync(join(cwd, "ran"))).toBe(false);
      expect(host.settled(inbox)).toEqual(["done"]);
      expectToldNotKnown(host.dispatch);
    })
  );

  test(
    "a command starts only once every record that names it is saved",
    inRow(async () => {
      const cwd = workDirectory();
      const ran = join(cwd, "ran");
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("command-reserved", journal, { cwd });
      journal.hold((row) => row.type === "custom" && names(row, RECORDED_MESSAGE));

      const body = "!touch ran; while [ ! -f go ]; do sleep 0.01; done";
      const inbox = host.relay(1, personMail({ body }));
      let withheld = 0;
      for (;;) {
        await until(
          "a record that names the command, or the command itself",
          rowProbe(() => journal.waiting().length > 0 || existsSync(ran))
        );
        const [record] = journal.waiting();
        if (record === undefined || withheld > 5) break;
        await span(100, "a shell that did not wait for its record starts within this");
        if (existsSync(ran)) break;
        withheld += 1;
        journal.release(record);
        await settle();
      }
      const waitingAtStart = journal.waiting().length;
      journal.release();
      writeFileSync(join(cwd, "go"), "");
      await settlement(host, inbox);

      expect(withheld).toBeGreaterThan(0);
      expect(waitingAtStart).toBe(0);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(existsSync(ran)).toBe(true);
    })
  );

  test(
    "a command killed while it ran does not run again, and its result is told as not known",
    inRow(async () => {
      const cwd = workDirectory();
      const runs = join(cwd, "runs");
      const raw = personMail({
        body: "!echo run >> runs; while [ ! -f go ]; do sleep 0.01; done",
      });
      const journal = new ConfirmedJournal();
      const first = await bootRecordedHost("command-killed", journal, { cwd });
      first.relay(1, raw);
      await until(
        "the command to run",
        rowProbe(() => existsSync(runs) && readFileSync(runs, "utf8") === "run\n")
      );
      const kept = journal.reopened();
      const dispatch = new RecordedDispatch(first.dispatch);
      journal.leave();

      const restarted = await bootRecordedHost("command-restarted", kept, { cwd, dispatch });
      const inbox = restarted.relay(1, raw, { delivered: 2 });
      await settlement(restarted, inbox);
      expect(readFileSync(runs, "utf8")).toBe("run\n");
      expect(restarted.settled(inbox)).toEqual(["done"]);
      expectToldNotKnown(dispatch);
    })
  );

  test(
    "a command waits while the step before its start is unavailable, and runs once after it",
    inRow(async () => {
      const cwd = workDirectory();
      const runs = join(cwd, "runs");
      const host = await bootRecordedHost("command-refused", new ConfirmedJournal(), { cwd });
      const step = refuseStep("before-spawn");

      const inbox = host.relay(1, personMail({ body: "!echo run >> runs" }));
      await until(
        "the step to be asked for again, or the command's end",
        rowProbe(() => step.asked() > 1 || host.settled(inbox).length > 0)
      );
      expect(existsSync(runs)).toBe(false);
      expect(host.settled(inbox)).toEqual([]);
      expect(host.dispatch.replies).toEqual([]);

      step.clear();
      await settlement(host, inbox);
      expect(readFileSync(runs, "utf8")).toBe("run\n");
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(host.dispatch.replies.map(({ body }) => body.command_outcome)).toEqual(["ran"]);
    })
  );

  test(
    "a command whose session leaves while its start is unavailable does not run, and Dispatch is told",
    inRow(async () => {
      const cwd = workDirectory();
      const runs = join(cwd, "runs");
      const host = await bootRecordedHost("command-left", new ConfirmedJournal(), { cwd });
      const step = refuseStep("before-spawn");

      const inbox = host.relay(1, personMail({ body: "!echo run >> runs" }));
      await until(
        "the step to be asked for again, or the command's end",
        rowProbe(() => step.asked() > 1 || host.settled(inbox).length > 0)
      );
      await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
      await until(
        "Dispatch to be told of the command",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
      expect(existsSync(runs)).toBe(false);
      expect(host.dispatch.replies.map(({ body }) => body.command_outcome)).toEqual(["not_sent"]);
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
      const inbox = host.relay(1, raw);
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
      const dispatch = new RecordedDispatch(host.dispatch);
      const kept = journal.reopened();
      await host.kill();

      const restarted = await bootRecordedHost("stop-restarted", kept, { dispatch });
      const again = restarted.relay(1, raw, { delivered: 2 });
      await settlement(restarted, again);
      expect(restarted.settled(again)).toEqual(["done"]);
      expect(restarted.typed).toEqual([]);
      expect(restarted.shown("Where is the dashboard?")).toEqual([]);
    })
  );

  test(
    "a message the harness already had is told as not known and stays away, until a Retry shows it once",
    inRow(async () => {
      const raw = personMail();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-not-known", journal);
      await host.startTurn();
      const inbox = host.relay(1, raw);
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

      const again = host.relay(1, raw, { delivered: 2 });
      await settlement(host, again);
      expect(host.settled(again)).toEqual(["done"]);
      expect(typedRows(journal)).toEqual([]);
      expect(host.shown("Where is the dashboard?")).toEqual([]);

      const retry = host.relay(2, personMail({ attempt: 2 }));
      await settlement(host, retry);
      expect(host.settled(retry)).toEqual(["done"]);
      expect(typedRows(journal)).toHaveLength(1);
    })
  );
});

describe("a start keeps what the session follows", () => {
  const history = () => shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR);

  test(
    "a post stored before the start shows on a topic only the listener's row names",
    inRow(async () => {
      const topic = "notifications.team.alpha";
      const host = await bootRecordedHost("listener-topic", new ConfirmedJournal(history()), {
        followedAtListener: [RECORDED_AGENT, topic],
      });

      const inbox = host.relay(1, sessionMail("owed post", { topic }), {
        subject: topic,
        storedAt: Date.now() - HOUR,
      });
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(host.shown("words owed post")).toHaveLength(1);
    })
  );

  test(
    "a role another session took keeps its topic until the posts stored before the start have shown",
    inRow(async () => {
      const role = "ops-owner";
      const pattern = "notifications.slack.*.C0ALERTS01.message";
      const subject = "notifications.slack.T0ACME0001.C0ALERTS01.message";
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ [role]: [pattern] });
      const held = [
        ...history(),
        earlierRow("custom", {
          customType: "envoy-role-claim",
          data: { role, session_id: RECORDED_SESSION, client_instance_id: "earlier-process" },
        }),
        earlierRow("custom", {
          customType: "envoy-consumer-state",
          data: { session_id: RECORDED_SESSION, follows: { [pattern]: Date.now() - 3 * HOUR } },
        }),
      ];
      const host = await bootRecordedHost("moved-role", new ConfirmedJournal(held), {
        followedAtListener: [RECORDED_AGENT, pattern],
        roleHolder: "ses_new_owner",
      });

      expect(host.registrations[0]?.topics).toContain(pattern);
      const alert = sessionMail("owed alert", {
        source: "slack",
        source_event_id: "Ev1",
        source_session: undefined,
        dedupe_key: "slack.Ev1",
        topic: subject,
      });
      const owed = host.relay(1, alert, { subject, storedAt: Date.now() - HOUR });
      await settlement(host, owed);
      expect(host.settled(owed)).toEqual(["done"]);
      expect(host.shown("words owed alert")).toHaveLength(1);

      const later = host.relay(2, sessionMail("later"), { storedAt: Date.now() + 10_000 });
      await settlement(host, later);
      await until("the role's topic to leave the listener's row", async () => {
        await host.beat();
        return !host.listed(pattern);
      });
    })
  );

  test(
    "a new session follows none of the topics of the one it replaces, which gets them back on its resume",
    inRow(async () => {
      const topic = "notifications.team.alpha";
      const first = new ConfirmedJournal(history());
      const host = await bootRecordedHost("own-follows", first);
      await host.follow(topic);
      const topicsOf = (session: string) =>
        host.registrations.findLast((registration) => registration.session === session)?.topics;
      expect(topicsOf(RECORDED_SESSION)).toContain(topic);

      await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
      expect(topicsOf("ses_after_new")).toBeDefined();
      expect(topicsOf("ses_after_new")).not.toContain(topic);

      await host.switchTo(first.reopened(), "resume");
      expect(topicsOf(RECORDED_SESSION)).toContain(topic);
    })
  );
});

recordsConformance({
  name: "Oh My Pi entries on a stand-in journal",
  // The adapter is the shipped one, but only Oh My Pi's own journal would make this a real host.
  implementation: "deterministic-test-store",
  family: "entries",
  async create() {
    const down = new Error("the journal's store did not answer");
    let journal = new ConfirmedJournal();
    let unread = false;
    const { sessionId, journalId } = journal;
    const binding = { sessionId, journalId };
    const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
    const host = {
      appendEntry: () => {
        throw new Error("a confirming host saved a record without its confirmation");
      },
      appendEntryConfirmed,
      sendMessageConfirmed: () => {
        throw new Error("the store sends no message");
      },
    } as unknown as RecordHost;
    const over = (listed: () => readonly JournalRow[]): ConfirmedHostRecords => {
      const manager = {
        ...confirming,
        getEntries: () => [...listed()],
        getLeafId: () => journal.branch().at(-1)?.id ?? null,
        getSessionId: () => journal.sessionId,
        isHistoryLoaded: () => !unread,
        loadHistory: () => Promise.reject(down),
      } as unknown as SessionContext["sessionManager"];
      const { store } = createEntryRecords(host, manager);
      if (store.capability !== "confirmed") throw new Error("the stand-in host confirms nothing");
      return store;
    };
    const save = async ({ id }: JournalRow): Promise<void> => {
      await journal.confirm(journal.reference(journal.binding(), id));
    };
    return {
      binding,
      open: () => {
        journal = journal.reopened();
        return over(() => journal.rows);
      },
      activeSlice: () => over(() => journal.branch()),
      show: async (identity, saved) => {
        const content = `envoy:\n  id: ${identity.eventId}`;
        const row = journal.append("custom_message", {
          customType: ENVOY_MESSAGE,
          content,
          display: true,
          details: { envoyIdentity: cardDetails(identity, content) },
        });
        if (saved) await save(row);
        else journal.fail(down);
        return {
          row: {
            binding,
            journal: { journalId, incarnation: journalId },
            location: { kind: "entry", entryId: row.id, ordinal: journal.rows.length - 1 },
          },
        };
      },
      saveRows: async () => journal.fail(undefined),
      hideRows: async () => journal.leaveBranch(),
      loseRecords: async () => {
        const kept = journal.rows.filter(({ customType }) => customType !== HOST_RECORD_ENTRY);
        journal.rows.splice(0, journal.rows.length, ...kept);
      },
      outage: (operation) => {
        unread = operation === "read" || operation === "findRow";
        journal.fail(operation === "confirmRow" || operation === "append" ? down : undefined);
      },
      injectRaw: (line) =>
        save(
          journal.append("custom", { customType: HOST_RECORD_ENTRY, data: { records: [line] } })
        ),
      rebind: async () => {
        journal.leave();
        journal = new ConfirmedJournal([], "ses_rebound");
      },
      close: async () => undefined,
    };
  },
});
