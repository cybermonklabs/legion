import { expect, spyOn, test } from "bun:test";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { taskSubagentAddress } from "@legion/envoy-client/transport";
import {
  bootRecordedHost,
  ConfirmedJournal,
  earlierRow,
  personMail,
  RECORDED_SESSION,
  RECORDED_STREAM,
  sessionMail,
} from "../test/confirmed-host";
import { onPassClock, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { completionsIn, recordEntry } from "../test/stored-records";

useExtensionHarness();

const WINDOW = DELIVERY_DUPLICATE_WINDOW_MS;
const BEFORE_TRANSITION = WINDOW + 60_000;
const BOUNDARY = [
  { name: "one millisecond before expiry", offset: -1, expired: false },
  { name: "at expiry", offset: 0, expired: true },
] as const;

test.each(BOUNDARY)(
  "a closed relay's settled answer is replayed correctly $name",
  ({ offset, expired }) =>
    inRow(async () => {
      const first = new ConfirmedJournal();
      const reply = Promise.withResolvers<{ replyText: string }>();
      const asking = Promise.withResolvers<void>();
      const question = "What blocks the release?";
      const answer = "The missing migration.";
      const host = await bootRecordedHost("answer-expiry", first, {
        runEphemeralTurn: () => {
          asking.resolve();
          return reply.promise;
        },
      });
      const startedAt = Math.ceil(performance.now());
      let elapsed = startedAt;
      const monotonic = spyOn(performance, "now").mockImplementation(() => elapsed);
      try {
        await onPassClock(async (clock) => {
          const raw = personMail({ body: question, mode: "btw" });
          const inbox = host.relay(1, raw);
          await clock.waitOn("the first side turn", asking.promise);
          await clock.stepping(
            "the relay to close",
            host.switchTo(new ConfirmedJournal([], "ses_other"), "new"),
            5_000
          );
          expect(host.settled(inbox)).toEqual(["nak"]);

          elapsed = startedAt + BEFORE_TRANSITION;
          reply.resolve({ replyText: answer });
          await clock.wait(
            "Dispatch to store the answer",
            () => host.dispatch.replies.length === 1
          );
          expect(host.dispatch.replies[0]?.body).toMatchObject({ body: answer });
          const back = first.reopened();
          expect(completionsIn(back.rows)).toEqual([]);
          await clock.stepping(
            "the original session to reopen",
            host.switchTo(back, "resume"),
            5_000
          );

          host.dispatch.refusesReads = { status: 404, code: "NOT_FOUND" };
          elapsed += WINDOW + offset;
          const again = host.relay(1, raw, { delivered: 2 });
          await clock.wait("the redelivery to finish", () => host.settled(again).length > 0);
          expect(host.settled(again)).toEqual(["done"]);
          expect(host.shown(question)).toHaveLength(expired ? 1 : 0);
          expect(host.dispatch.replies).toHaveLength(1);
        });
      } finally {
        reply.resolve({ replyText: answer });
        monotonic.mockRestore();
      }
    })()
);

test.each(BOUNDARY)(
  "ended subagent mail is replayed correctly $name after completion",
  ({ offset, expired }) =>
    inRow(async () => {
      const address = taskSubagentAddress(RECORDED_SESSION, "ses_ended_child");
      if (address === undefined) throw new Error("the child has no direct address");
      const topic = `notifications.agent.${address}`;
      const mail = "Read the migration report.";
      const position = recordEntry(RECORDED_SESSION, "relay-position", {
        consumer: RECORDED_STREAM,
        sequence: 0,
        follows: { [topic]: Date.now() - 60_000 },
      });
      const journal = new ConfirmedJournal([earlierRow(position.type, position)]);
      const host = await bootRecordedHost("ended-mail-expiry", journal);
      expect(host.listed(topic)).toBe(true);
      const priorRows = journal.rows.length;
      const startedAt = Math.ceil(performance.now());
      let elapsed = startedAt;
      const monotonic = spyOn(performance, "now").mockImplementation(() => elapsed);
      try {
        await onPassClock(async (clock) => {
          journal.hold((row) => completionsIn([row]).length > 0);
          const raw = sessionMail("ended-mail", { topic, payload_summary: mail });
          const first = host.relay(1, raw, { subject: topic });
          await clock.steppingUntil(
            "the mail completion to wait for the journal",
            () => journal.waiting().length > 0,
            60_000,
            1_000
          );
          expect(host.shown(mail)).toHaveLength(1);
          expect(host.settled(first)).toEqual([]);

          elapsed = startedAt + BEFORE_TRANSITION;
          journal.release();
          await clock.wait("the saved mail to be acknowledged", () =>
            host.settled(first).includes("done")
          );
          expect(completionsIn(journal.reopened().rows).map(({ outcome }) => outcome.kind)).toEqual(
            ["passed-over"]
          );
          journal.rows.splice(priorRows);
          expect(completionsIn(journal.rows)).toEqual([]);

          elapsed += WINDOW + offset;
          const again = host.relay(2, raw, { subject: topic, delivered: 2 });
          await clock.steppingUntil(
            "the mailed repeat to finish",
            () => host.settled(again).length > 0,
            60_000,
            1_000
          );
          expect(host.settled(again)).toEqual(["done"]);
          expect(host.shown(mail)).toHaveLength(expired ? 2 : 1);
        });
      } finally {
        journal.release();
        monotonic.mockRestore();
      }
    })()
);
