import { describe, expect, setSystemTime, spyOn, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { COMMAND_LATE_REPLY } from "@legion/envoy-client/host/record-delivery";
import {
  HOST_RECORD_ENTRY,
  handledAttemptKey,
  MOVED_COMMAND_REFUSAL,
} from "@legion/pi-shared/dispatch-user-turn";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { asLateMessage } from "@legion/test-fixtures/late-message";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  earlierRow,
  type PersonMail,
  personMail,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  sessionMail,
} from "../test/confirmed-host";
import { onPassClock, rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  commandWaits,
  dispatchReaching,
  HOUR,
  holdRequest,
  MINUTE,
  names,
  pictured,
  type RecordedTestHost,
  RUNLINE,
  runsIn,
  settlement,
  shownByEarlierBuild,
  typedRows,
  useRecordedRows,
  WORDS,
} from "../test/recorded-rows";
import { COMMAND_RECEIPT_ENTRY, commandReceipts } from "./dispatch-command-receipts";

useRecordedRows();

const workDirectory = temporaryDirectories("host-records-");

const isCommandReceipt = ({ customType }: { readonly customType?: unknown }): boolean =>
  customType === COMMAND_RECEIPT_ENTRY;

describe("a person's shell command runs at most once", () => {
  test.each([
    { copy: "corrected copy", said: RUNLINE },
    { copy: "corrected copy, whose text only Dispatch knows as a command,", said: WORDS },
  ])(
    "a $copy that waits behind a picture until the first one has run does not run",
    async ({ said }) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const label = `command-corrected-${said.length}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { cwd });
        const { dispatch } = host;
        const one = holdRequest(dispatch, "first-shot");
        const two = holdRequest(dispatch, "second-shot");
        const relay = (sequence: number, mail: PersonMail): string => {
          const inbox = host.relay(sequence, personMail({ body: said, ...mail }));
          dispatch.stores(personMail({ body: RUNLINE }));
          return inbox;
        };
        host.relay(1, pictured("first-shot"));
        await until("the first picture to be asked for", rowProbe(one.isAsked));
        const first = relay(2, {});
        await until(
          "the command to wait behind it",
          rowProbe(() => commandWaits(host.journal()))
        );
        host.relay(3, pictured("second-shot"));
        const reads = dispatch.reads.length;
        const copy = relay(4, { event: "corrected", editedAt: new Date().toISOString() });
        await until(
          "Dispatch to be read for the copy",
          rowProbe(() => dispatch.reads.length > reads)
        );
        for (let step = 0; step < 20; step += 1) await settle();

        one.letGo();
        await settlement(host, first);
        expect(runsIn(cwd)).toBe("run\n");
        two.letGo();
        await settlement(host, copy);
        expect([first, copy].map(host.settled)).toEqual([["done"], ["done"]]);
        expect(runsIn(cwd)).toBe("run\n");
        expect(dispatch.replies.map(({ body }) => body.command_outcome)).toEqual(["ran"]);
      })()
  );

  test(
    "a copy for another recipient that comes after a kill does not run, and its person is told that the result is not known",
    inRow(async () => {
      const cwd = workDirectory();
      const raw = personMail({ body: COMMAND });
      const host = await bootRecordedHost("command-elsewhere", new ConfirmedJournal(), { cwd });
      host.relay(1, raw);
      await until(
        "the command to run",
        rowProbe(() => runsIn(cwd) === "run\n")
      );
      const kept = host.journal().reopened();
      const dispatch = new RecordedDispatch(host.dispatch);
      host.journal().leave();

      const back = await bootRecordedHost("command-elsewhere-back", kept, { cwd, dispatch });
      const mail = JSON.parse(raw);
      const payload = JSON.parse(mail.payload);
      payload.delivery.target = "session:ses_elsewhere";
      dispatch.stores = () => undefined;
      const copy = back.relay(
        2,
        JSON.stringify({
          ...mail,
          event_id: "elsewhere",
          dedupe_key: `agent.${RECORDED_SESSION}.elsewhere:steer`,
          payload: JSON.stringify(payload),
        })
      );
      await settlement(back, copy);
      expect(back.settled(copy)).toEqual(["done"]);
      expect(runsIn(cwd)).toBe("run\n");
      expect(dispatch.replies).toHaveLength(1);
      expect(["ran", "refused", "not_sent"]).not.toContain(
        dispatch.replies[0]?.body.command_outcome
      );
    })
  );

  const expectToldNotKnown = (dispatch: RecordedDispatch): void => {
    expect(dispatch.replies.map(({ path }) => path)).toEqual([
      `/api/v1/comments/${RECORDED_MESSAGE}/direct-replies`,
    ]);
    expect(["ran", "refused", "not_sent"]).not.toContain(dispatch.replies[0]?.body.command_outcome);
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

  test.each([
    ["answered", []],
    ["refuse", [MOVED_COMMAND_REFUSAL]],
  ] as const)(
    "a command that an earlier build left as %s after its session closed does not run, and its person is told %j",
    async (state, told) => {
      await inRow(async () => {
        const cwd = workDirectory();
        const body = "!touch ran";
        const issuedAt = Date.now() - 5_000;
        const receipts = join(
          sessionDirectory(process.env, RECORDED_SESSION),
          "late-command-receipts"
        );
        mkdirSync(receipts, { recursive: true });
        const key = handledAttemptKey(RECORDED_MESSAGE, 1);
        writeFileSync(
          join(receipts, createHash("sha256").update(key).digest("hex")),
          JSON.stringify({
            session_id: RECORDED_SESSION,
            message_id: RECORDED_MESSAGE,
            attempt: 1,
            state,
          })
        );
        const history = shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR);
        const host = await bootRecordedHost(
          `command-late-${state}`,
          new ConfirmedJournal(history),
          {
            cwd,
          }
        );

        const inbox = host.relay(1, personMail({ body, issuedAt }), { delivered: 2 });
        await settlement(host, inbox);
        expect(existsSync(join(cwd, "ran"))).toBe(false);
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.shown(body)).toEqual([]);
        expect(host.dispatch.replies.map(({ body: { body: words } }) => words)).toEqual([...told]);
      })();
    }
  );

  test(
    "a command starts only once every record that names it is saved",
    inRow(async () => {
      const cwd = workDirectory();
      const spawn = spyOn(Bun, "spawn");
      const started = () => spawn.mock.calls.some((call) => JSON.stringify(call).includes("touch"));
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("command-reserved", journal, { cwd });
      journal.hold((row) => row.type === "custom" && names(row, RECORDED_MESSAGE));

      const body = "!touch ran; while [ ! -f go ]; do sleep 0.01; done";
      const inbox = host.relay(1, personMail({ body }));
      let withheld = 0;
      for (;;) {
        await until(
          "a record that names the command, or the command itself",
          rowProbe(() => journal.waiting().length > 0 || started())
        );
        await settle();
        const [record] = journal.waiting();
        if (record === undefined || started()) break;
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
      expect(existsSync(join(cwd, "ran"))).toBe(true);
    })
  );

  const COMMAND = "!echo run >> runs; while [ ! -f go ]; do sleep 0.01; done";
  test.each([
    ["that its frame names", COMMAND],
    ["that only the text stored at Dispatch names", "Where is the dashboard?"],
  ])(
    "a command %s, killed while it ran, does not run again, and its result is told as not known",
    async (_, body) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const runs = join(cwd, "runs");
        const raw = personMail({ body });
        const edited = personMail({ body: COMMAND });
        const journal = new ConfirmedJournal();
        const label = `command-killed-${body.length}`;
        const first = await bootRecordedHost(label, journal, { cwd });
        first.relay(1, raw);
        first.dispatch.stores(edited);
        await until(
          "the command to run",
          rowProbe(() => existsSync(runs) && readFileSync(runs, "utf8") === "run\n")
        );
        const kept = journal.reopened();
        const dispatch = new RecordedDispatch(first.dispatch);
        journal.leave();

        const restarted = await bootRecordedHost(`${label}-again`, kept, { cwd, dispatch });
        const inbox = restarted.relay(1, raw, { delivered: 2 });
        dispatch.stores(edited);
        await settlement(restarted, inbox);
        expect(readFileSync(runs, "utf8")).toBe("run\n");
        expect(restarted.settled(inbox)).toEqual(["done"]);
        expectToldNotKnown(dispatch);
      })()
  );

  test(
    "the agent is told where Dispatch refuses the word that the result of a command made by an edit is not known",
    inRow(async () => {
      const cwd = workDirectory();
      const raw = personMail();
      const edited = personMail({ body: COMMAND });
      const journal = new ConfirmedJournal();
      const first = await bootRecordedHost("command-word-refused", journal, { cwd });
      first.relay(1, raw);
      first.dispatch.stores(edited);
      await until(
        "the command to run",
        rowProbe(() => runsIn(cwd) === "run\n")
      );
      const kept = journal.reopened();
      const dispatch = new RecordedDispatch(first.dispatch);
      journal.leave();

      const restarted = await bootRecordedHost("command-word-refused-again", kept, {
        cwd,
        dispatch,
      });
      dispatch.refusesReplies = { status: 403, code: "REPLY_FORBIDDEN" };
      const inbox = restarted.relay(1, raw, { delivered: 2 });
      dispatch.stores(edited);
      await settlement(restarted, inbox);
      expect(restarted.settled(inbox)).toEqual(["done"]);
      expect(dispatch.replies).toEqual([]);
      expect(restarted.shown("did not store the outcome of this command")).toHaveLength(1);
      expect(runsIn(cwd)).toBe("run\n");
    })
  );

  test(
    "a command whose corrected words the take brought runs once, also when a copy and a Retry with the time of the edit follow, and a Retry that is no command shows",
    inRow(async () => {
      const cwd = workDirectory();
      const ran = () => readFileSync(join(cwd, "runs"), "utf8");
      const body = "!echo run >> runs";
      const host = await bootRecordedHost("command-corrected", new ConfirmedJournal(), { cwd });
      host.dispatch.oncePerMessage = true;
      const first = host.relay(1, personMail());
      host.dispatch.stores(personMail({ body }));
      await settlement(host, first);
      expect(ran()).toBe("run\n");

      const edited = { body, editedAt: new Date().toISOString() };
      const copy = host.relay(2, personMail({ ...edited, event: "dispatch-send-corrected" }));
      await settlement(host, copy);
      const retry = host.relay(3, personMail({ ...edited, attempt: 2 }));
      await settlement(host, retry);
      expect(ran()).toBe("run\n");
      expect([copy, retry].map((inbox) => host.settled(inbox))).toEqual([["done"], ["done"]]);
      expect(host.shown("echo run >> runs").map(({ content }) => content)).toEqual([
        expect.stringContaining("A person ran this shell command"),
      ]);

      const words = "Where is the log of that run?";
      const editedAt = new Date(Date.now() + 1_000).toISOString();
      const text = host.relay(4, personMail({ body: words, editedAt, attempt: 3 }));
      await settlement(host, text);
      expect(host.shown(words)).toHaveLength(1);
      expect(ran()).toBe("run\n");
    })
  );

  test.each([
    ["a copy of the attempt in another mode", 1, "aside", 0],
    ["a Retry", 2, "steer", 0],
    ["a Retry in another mode, whose take Dispatch refuses", 2, "aside", 1],
  ] as const)(
    "a command that a kill cut off does not run again for %s (attempt %i, %s), which shows %i cards",
    async (_, attempt, mode, cards) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const runs = join(cwd, "runs");
        const ran = () => (existsSync(runs) ? readFileSync(runs, "utf8") : "");
        const label = `command-again-${attempt}-${mode}`;
        const journal = new ConfirmedJournal();
        const first = await bootRecordedHost(label, journal, { cwd });
        first.dispatch.oncePerMessage = true;
        first.relay(1, personMail({ body: COMMAND }));
        await until(
          "the command to run",
          rowProbe(() => ran() === "run\n")
        );
        const kept = journal.reopened();
        const dispatch = new RecordedDispatch(first.dispatch);
        journal.leave();

        const restarted = await bootRecordedHost(`${label}-again`, kept, { cwd, dispatch });
        const inbox = restarted.relay(
          2,
          personMail({ body: COMMAND, attempt, mode, event: "dispatch-send-again" })
        );
        await until(
          "the copy to be answered, or the command to run again",
          rowProbe(() => restarted.settled(inbox).length > 0 || ran() !== "run\n")
        );
        expect(ran()).toBe("run\n");
        expect(restarted.settled(inbox)).toEqual(["done"]);
        expect(restarted.shown("echo run >> runs")).toHaveLength(cards);
        if (cards === 0) expectToldNotKnown(dispatch);
      })()
  );

  const KINDS = [
    { kind: "shell", body: RUNLINE },
    { kind: "slash", body: "/compact" },
  ] as const;
  const IN_TIME = 59_000;
  const TOO_LATE = 61_000;
  const passTime = (ms: number): void => {
    setSystemTime(new Date(Date.now() + ms));
  };
  const runsOf = (host: RecordedTestHost, cwd: string, body: string): number =>
    runsIn(cwd).split("run\n").length - 1 + host.typed.filter(({ text }) => text === body).length;
  const TOLD_LATE = [{ attempt: 1, body: COMMAND_LATE_REPLY, command_outcome: "not_sent" }];
  const expectOneEnd = (
    host: RecordedTestHost,
    cwd: string,
    body: string,
    isInTime: boolean
  ): void => {
    expect(runsOf(host, cwd, body)).toBe(isInTime ? 1 : 0);
    const reports = host.shown(body);
    if (isInTime && body.startsWith("!")) {
      expect(reports).toHaveLength(1);
      expect(reports[0]?.content).toContain("A person ran this shell command");
    } else expect(reports).toEqual([]);
    const late = host.dispatch.replies.filter((reply) => reply.body.command_outcome !== "ran");
    expect(late.map((reply) => reply.body)).toEqual(
      isInTime ? [] : TOLD_LATE.map((told) => expect.objectContaining(told))
    );
  };

  test.each(
    KINDS.flatMap(({ kind, body }) => [
      { kind, body, age: IN_TIME, end: "runs" },
      { kind, body, age: TOO_LATE, end: "does not run, and its person is told so" },
    ])
  )(
    "a $kind command that had not started when the process ended and comes back $age ms after its accept $end",
    async ({ kind, body, age }) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const label = `command-late-${kind}-${age}`;
        const raw = personMail({ body });
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { cwd });
        const picture = holdRequest(host.dispatch, "first-shot");
        host.relay(1, pictured("first-shot"));
        await until("the picture to be asked for", rowProbe(picture.isAsked));
        host.relay(2, raw);
        await until(
          "the command to wait behind it",
          rowProbe(() => commandWaits(host.journal()))
        );
        const kept = host.journal().reopened();
        const dispatch = new RecordedDispatch(host.dispatch);
        host.journal().leave();
        passTime(age);

        const back = await bootRecordedHost(`${label}-back`, kept, { cwd, dispatch });
        const again = back.relay(2, raw, { delivered: 2 });
        await settlement(back, again);
        expect(back.settled(again)).toEqual(["done"]);
        expectOneEnd(back, cwd, body, age === IN_TIME);
      })()
  );

  test.each(
    KINDS.flatMap(({ kind, body }) =>
      ["acceptance-attempt", '"state":"queued"', '"state":"started"'].flatMap((record) => [
        { kind, body, record, silence: IN_TIME, delay: 0, end: "runs" },
        {
          kind,
          body,
          record,
          silence: TOO_LATE,
          delay: 0,
          end: "does not run, and its person is told so",
        },
        ...(record !== '"state":"queued"'
          ? []
          : [
              ...[60_000, 62_000, 64_000].map((silence) => ({
                kind,
                body,
                record,
                silence,
                delay: 4_000,
                end: "does not run, and its person is told so",
              })),
              {
                kind,
                body,
                record,
                silence: 61_000,
                delay: "hung" as const,
                end: "does not run, and its person is told so",
              },
            ]),
      ])
    )
  )(
    "a $kind command whose record $record waits $silence ms for a silent store ($delay ms before refusal) $end",
    async ({ kind, body, record, silence, delay }) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const journal = new ConfirmedJournal();
        const label = `command-silent-${kind}-${record.length}-${silence}`;
        const host = await bootRecordedHost(label, journal, { cwd });
        const silent = new Error("the journal's store did not answer");
        if (delay === 0) {
          journal.fail(silent, (row) => JSON.stringify(row).includes(record));
          const inbox = host.relay(1, personMail({ body }));
          await until(
            "the record to wait for the store",
            rowProbe(() => journal.refusals() > 0)
          );
          passTime(silence);
          journal.fail(undefined);
          await settlement(host, inbox);
          expect(host.settled(inbox)).toEqual(["done"]);
        } else {
          journal.hold((row) => JSON.stringify(row).includes(record));
          await onPassClock(async (clock) => {
            const inbox = host.relay(1, personMail({ body }));
            await clock.wait("the unanswered save", () => journal.waiting().length > 0);
            if (delay === "hung") {
              await clock.steps(silence, 250);
            } else {
              await clock.advance(delay);
              journal.fail(silent, (row) => JSON.stringify(row).includes(record));
              journal.release();
              await clock.wait("the delayed refusal", () => journal.refusals() > 0);
              await clock.steps(silence - delay, 250);
              journal.fail(undefined);
            }
            journal.release();
            await clock.steppingUntil(
              "the command's answer",
              () => host.settled(inbox).length > 0,
              5_000,
              100
            );
            expect(host.settled(inbox)).toEqual(["done"]);
          });
        }
        expectOneEnd(host, cwd, body, silence === IN_TIME);
      })()
  );

  test.each(KINDS)(
    "a $kind command that waits too long behind a message which a silent store holds up does not run, and its person is told so",
    async ({ kind, body }) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`command-behind-silent-${kind}`, journal, { cwd });
        const picture = holdRequest(host.dispatch, "first-shot");
        host.relay(1, pictured("first-shot"));
        await until("the picture to be asked for", rowProbe(picture.isAsked));
        const inbox = host.relay(2, personMail({ body }));
        await until(
          "the command to wait behind it",
          rowProbe(() => commandWaits(journal))
        );
        journal.failReads(() => true);
        host.relay(3, sessionMail("later"));
        await until(
          "the store to be asked",
          rowProbe(() => journal.refusals() > 0)
        );
        passTime(TOO_LATE);
        journal.failReads(undefined);
        picture.letGo();
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        expectOneEnd(host, cwd, body, false);
      })()
  );

  test.each(KINDS)(
    "a $kind command that waits ten minutes behind another message's picture still runs, though the store failed for a moment",
    async ({ kind, body }) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`command-behind-${kind}`, journal, { cwd });
        const picture = holdRequest(host.dispatch, "first-shot");
        host.relay(1, pictured("first-shot"));
        await until("the picture to be asked for", rowProbe(picture.isAsked));
        const inbox = host.relay(2, personMail({ body }));
        await until(
          "the command to wait behind it",
          rowProbe(() => commandWaits(host.journal()))
        );
        let unavailable = true;
        let recovered = false;
        journal.failReads(() => {
          if (!unavailable) recovered = true;
          return unavailable;
        });
        host.relay(3, sessionMail("later"));
        await until(
          "the store to be asked",
          rowProbe(() => journal.refusals() > 0)
        );
        unavailable = false;
        await until(
          "the store to answer again",
          rowProbe(() => recovered)
        );
        journal.failReads(undefined);
        passTime(10 * MINUTE);
        picture.letGo();
        await settlement(host, inbox);
        expectOneEnd(host, cwd, body, true);
      })()
  );

  test(
    "a slash command that waits ten minutes for the running turn still runs",
    inRow(async () => {
      const body = "/compact";
      const cwd = workDirectory();
      const host = await bootRecordedHost("command-behind-turn", new ConfirmedJournal(), { cwd });
      await host.startTurn();
      const inbox = host.relay(1, personMail({ body }));
      await until(
        "Oh My Pi to queue the command",
        rowProbe(() => host.queued(RECORDED_MESSAGE))
      );
      passTime(10 * MINUTE);
      expect(typedRows(host.journal())).toEqual([]);
      await host.endTurn();
      await settlement(host, inbox);
      expect(typedRows(host.journal())).toHaveLength(1);
      expectOneEnd(host, cwd, body, true);
    })
  );

  const KILLS = [
    ["before Dispatch stored its take", "nothing", undefined, 0],
    ["before Dispatch stored its take, then taken in time", "nothing", undefined, 1],
    ["before Dispatch said that it stored the take", "stored", undefined, 1],
    ["before its wait for a start was saved", "answered", '"queued"', 1],
    ["before its start was saved", "answered", '"started"', 1],
  ] as const;

  test.each(
    (["shell", "slash"] as const).flatMap((kind) => KILLS.map((kill) => [kind, ...kill] as const))
  )(
    "a %s command killed %s waits while Dispatch does not answer (%s, %s), and then runs %i times",
    async (kind, at, reached, unsaved, runs) => {
      await inRow(async () => {
        const cwd = workDirectory();
        const body = kind === "shell" ? "!echo run >> runs" : "/compact";
        const raw = personMail({ body });
        const label = `${kind}-${at.replaceAll(" ", "-")}`;
        const first = dispatchReaching("state", reached);
        const journal = new ConfirmedJournal();
        const killed = await bootRecordedHost(`killed-${label}`, journal, {
          cwd,
          dispatch: first.dispatch,
        });
        journal.hold((row) => unsaved !== undefined && names(row, unsaved));
        killed.relay(1, raw);
        await first.asked;
        if (unsaved !== undefined) {
          await until(
            "the command's record to wait for its save",
            rowProbe(() => journal.waiting().length > 0)
          );
        }
        const kept = journal.reopened();
        journal.leave();

        const dispatch = new RecordedDispatch(first.dispatch);
        let retakes = 0;
        if (runs === 0) {
          const answer = dispatch.answer.bind(dispatch);
          dispatch.answer = (url, init) => {
            if (/\/deliveries\/1\/state$/.test(url.pathname)) {
              retakes += 1;
              return Response.json({ code: "ACCEPT_STALE", error: "too late" }, { status: 409 });
            }
            return answer(url, init);
          };
        }
        const restarted = await bootRecordedHost(`restarted-${label}`, kept, { cwd, dispatch });
        const ran = (): number => {
          if (kind === "slash") return restarted.typed.length;
          const runsFile = join(cwd, "runs");
          return existsSync(runsFile)
            ? readFileSync(runsFile, "utf8").split("run\n").length - 1
            : 0;
        };
        dispatch.silent = true;
        const waiting = restarted.relay(1, raw, { delivered: 2 });
        await settlement(restarted, waiting);
        expect(restarted.settled(waiting)).toEqual(["nak"]);
        expect(ran()).toBe(0);
        expect(restarted.shown(body)).toEqual([]);

        dispatch.silent = false;
        for (const delivered of [3, 4]) {
          const inbox = restarted.relay(1, raw, { delivered });
          await settlement(restarted, inbox);
          expect(restarted.settled(inbox)).toEqual(["done"]);
          expect(ran()).toBe(runs);
          if (runs === 0) {
            const keptCard = restarted.journal().reopened();
            const nextDispatch = new RecordedDispatch(dispatch);
            await restarted.kill();
            const back = await bootRecordedHost(`card-back-${label}`, keptCard, {
              cwd,
              dispatch: nextDispatch,
            });
            const copy = back.relay(1, raw, { delivered: 4 });
            await settlement(back, copy);
            expect(back.settled(copy)).toEqual(["done"]);
            expect(back.shown(body)).toEqual([]);
            expect(nextDispatch.replies).toEqual([]);
            break;
          }
        }
        expect(killed.typed).toEqual([]);
        const told = dispatch.replies.map(({ body: { body: words, command_outcome: outcome } }) =>
          outcome === undefined ? words : outcome
        );
        if (runs === 0) {
          expect(told).toEqual([]);
          expect(retakes).toBe(1);
          expect(restarted.shown(body)).toHaveLength(1);
        } else expect(told).toEqual(kind === "shell" ? ["ran"] : []);
      })();
    }
  );

  test.each([
    { records: "hold its take", runs: 1 },
    { records: "were put back to before it", runs: 0 },
  ])(
    "a command in a post that Dispatch gave to a killed process runs $runs times where the records $records",
    async ({ runs }) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const label = `command-given-${runs}`;
        const raw = personMail({ body: RUNLINE });
        const first = dispatchReaching("state", "stored");
        const journal = new ConfirmedJournal();
        const killed = await bootRecordedHost(label, journal, { cwd, dispatch: first.dispatch });
        const before = journal.reopened();
        killed.relay(1, raw);
        await first.asked;
        const kept = runs === 1 ? journal.reopened() : before;
        const dispatch = new RecordedDispatch(first.dispatch);
        journal.leave();

        const back = await bootRecordedHost(`${label}-back`, kept, { cwd, dispatch });
        for (const delivered of [2, 3]) {
          const inbox = back.relay(1, raw, { delivered });
          await settlement(back, inbox);
          expect(back.settled(inbox)).toEqual(["done"]);
        }
        expect(runsIn(cwd)).toBe("run\n".repeat(runs));
        expect(back.typed).toEqual([]);
        const shown = back.shown(RUNLINE).map(({ content }) => content);
        const report = "A person ran this shell command";
        expect(shown).toEqual([
          runs === 1 ? expect.stringContaining(report) : expect.not.stringContaining(report),
        ]);
        expect(dispatch.replies.map(({ body }) => body.command_outcome)).toEqual(
          runs === 1 ? ["ran"] : []
        );
        expect(dispatch.accepts).toEqual(runs === 1 ? [] : [`${RECORDED_MESSAGE}#1`]);
      })()
  );

  test.each([
    ["the same frame", false],
    ["only the message's frame of an older server", true],
  ])(
    "a slash command killed after its start was saved does not run again, and its result is told as not known, when %s comes",
    async (_, isLate) =>
      await inRow(async () => {
        const raw = personMail({ body: "/compact" });
        const journal = new ConfirmedJournal();
        const killed = await bootRecordedHost("slash-started", journal);
        journal.hold((row) => names(row, '"completion"'));
        killed.relay(1, raw);
        await until(
          "the command to reach Oh My Pi",
          rowProbe(() => killed.typed.length > 0)
        );
        const kept = journal.reopened();
        const dispatch = new RecordedDispatch(killed.dispatch);
        journal.leave();

        const restarted = await bootRecordedHost("slash-started-again", kept, { dispatch });
        const envelope = JSON.parse(raw);
        const late = { ...envelope, payload: asLateMessage(envelope.payload) };
        const again = isLate ? JSON.stringify(late) : raw;
        const inbox = restarted.relay(1, again, { delivered: 2 });
        dispatch.stores(raw);
        await settlement(restarted, inbox);
        expect(restarted.settled(inbox)).toEqual(["done"]);
        expect(restarted.typed).toEqual([]);
        expectToldNotKnown(dispatch);
      })()
  );

  test.each([
    ["shell", "!echo run >> runs", "shell-launching"],
    ["slash", "/compact", "spent"],
  ] as const)(
    "a started %s command (%s) reads as %s to the release without host records, and its record decides over that mark",
    async (kind, body, state) => {
      await inRow(async () => {
        const cwd = workDirectory();
        const raw = personMail({ body });
        const journal = new ConfirmedJournal();
        const first = await bootRecordedHost(`marked-${kind}`, journal, { cwd });
        const inbox = first.relay(1, raw);
        await settlement(first, inbox);
        expect(first.settled(inbox)).toEqual(["done"]);
        const kept = journal.reopened();
        const place = (words: string): number => kept.rows.findIndex((row) => names(row, words));
        expect(place('"started"')).toBeGreaterThan(-1);
        expect(place(`"${state}"`)).toBeGreaterThan(place('"started"'));
        expect(
          commandReceipts(kept.rows, RECORDED_SESSION).get(handledAttemptKey(RECORDED_MESSAGE, 1))
            ?.state
        ).toBe(state);
        journal.leave();

        const dispatch = new RecordedDispatch(first.dispatch);
        const restarted = await bootRecordedHost(`marked-${kind}-again`, kept, { cwd, dispatch });
        const again = restarted.relay(1, raw, { delivered: 2 });
        await settlement(restarted, again);
        expect(restarted.settled(again)).toEqual(["done"]);
        expect(dispatch.replies).toEqual([]);
        expect(restarted.typed).toEqual([]);
        expect(restarted.shown(body)).toEqual([]);
        if (kind === "shell") expect(readFileSync(join(cwd, "runs"), "utf8")).toBe("run\n");
      })();
    }
  );

  test(
    "a command waits while the step before its start is unavailable, and runs once after it",
    inRow(async () => {
      const cwd = workDirectory();
      const runs = join(cwd, "runs");
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("command-refused", journal, { cwd });
      journal.fail(new Error("the journal's store did not answer"), isCommandReceipt);

      const inbox = host.relay(1, personMail({ body: "!echo run >> runs" }));
      await until(
        "the step to be asked for again, or the command's end",
        rowProbe(() => journal.refusals() > 1 || host.settled(inbox).length > 0)
      );
      expect(existsSync(runs)).toBe(false);
      expect(host.settled(inbox)).toEqual([]);
      expect(host.dispatch.replies).toEqual([]);

      journal.fail(undefined);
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
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("command-left", journal, { cwd });
      journal.fail(new Error("the journal's store did not answer"), isCommandReceipt);

      const inbox = host.relay(1, personMail({ body: "!echo run >> runs" }));
      await until(
        "the step to be asked for again, or the command's end",
        rowProbe(() => journal.refusals() > 1 || host.settled(inbox).length > 0)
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

  test.each([
    ["a command", COMMAND_RECEIPT_ENTRY, () => personMail({ body: "!echo run >> runs" })],
    ["a card", HOST_RECORD_ENTRY, () => sessionMail("sealed")],
  ] as const)(
    "%s does not start where Oh My Pi drops what is saved before it, though its store says that all is saved",
    async (kind, saved, raw) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`sealed-${kind.length}`, journal, { cwd });
        const append = journal.append.bind(journal);
        const save = journal.save.bind(journal);
        let isClosed = false;
        let asked = 0;
        journal.append = (type, fields) => {
          if (fields.customType === saved && !isClosed) {
            isClosed = true;
            journal.leave();
          }
          return append(type, fields);
        };
        journal.save = async () => {
          if (isClosed) asked += 1;
          await save();
        };
        const inbox = host.relay(1, raw());
        await until(
          "the store to be asked again",
          rowProbe(() => asked > 1)
        );
        expect(existsSync(join(cwd, "runs"))).toBe(false);
        expect(host.shown("words sealed")).toEqual([]);
        expect(host.settled(inbox)).toEqual([]);
      })()
  );
});
