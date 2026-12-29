import { describe, expect, spyOn, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { handledAttemptKey, MOVED_COMMAND_REFUSAL } from "@legion/pi-shared/dispatch-user-turn";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  earlierRow,
  personMail,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  sessionMail,
} from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  dispatchReaching,
  HOUR,
  names,
  settlement,
  shownByEarlierBuild,
  useRecordedRows,
} from "../test/recorded-rows";
import { COMMAND_RECEIPT_ENTRY, commandReceipts } from "./dispatch-command-receipts";

useRecordedRows();

const workDirectory = temporaryDirectories("host-records-");

const isCommandReceipt = ({ customType }: { readonly customType?: unknown }): boolean =>
  customType === COMMAND_RECEIPT_ENTRY;

describe("a person's shell command runs at most once", () => {
  const expectToldNotKnown = (dispatch: RecordedDispatch): void => {
    expect(dispatch.replies.map(({ path }) => path)).toEqual([
      `/api/v1/messages/${RECORDED_MESSAGE}/reply`,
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

  const KILLS = [
    ["before Dispatch stored its take", "nothing", undefined, 0],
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
        const first = dispatchReaching("accept", reached);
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
        }
        expect(killed.typed).toEqual([]);
        const told = dispatch.replies.map(({ body: { body: words, command_outcome: outcome } }) =>
          outcome === undefined ? words : outcome
        );
        if (runs === 0) expect(told).toEqual([MOVED_COMMAND_REFUSAL]);
        else expect(told).toEqual(kind === "shell" ? ["ran"] : []);
      })();
    }
  );

  test(
    "a slash command killed after its start was saved does not run again, and its result is told as not known",
    inRow(async () => {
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
      const inbox = restarted.relay(1, raw, { delivered: 2 });
      await settlement(restarted, inbox);
      expect(restarted.settled(inbox)).toEqual(["done"]);
      expect(restarted.typed).toEqual([]);
      expectToldNotKnown(dispatch);
    })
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
});
