import { describe, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { join } from "node:path";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  type JournalRow,
  type PersonMail,
  personMail,
  RECORDED_MESSAGE,
} from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  holdRequest,
  type RecordedTestHost,
  service,
  settlement,
  typedRows,
  useRecordedRows,
  WORDS,
} from "../test/recorded-rows";
import { attemptsIn, completionsIn } from "../test/stored-records";

useRecordedRows();

const workDirectory = temporaryDirectories("host-records-");

const CORRECTED = "Where is the new dashboard?";

const LATER_ATTEMPTS = [
  ["a Retry in another mode", { mode: "aside" }],
  ["a corrected Retry", { body: CORRECTED, editedAt: "2027-01-01T00:00:00.000Z" }],
  ["a post's Retry in another mode", { mode: "aside", post: true }],
] as const satisfies readonly (readonly [string, PersonMail])[];

const mailsOf = (change: PersonMail) =>
  ({
    1: personMail({ post: change.post === true }),
    2: personMail({ ...change, attempt: 2 }),
  }) as const;

const cardAttempts = (journal: ConfirmedJournal): unknown[] =>
  journal.cards("").flatMap((row) => {
    const { envoyIdentity } = row.details as { readonly envoyIdentity?: HandledIdentity };
    return envoyIdentity === undefined ? [] : [envoyIdentity.person?.attempt];
  });

async function queueBehindTurn(host: RecordedTestHost, sequence: number, raw: string) {
  await host.startTurn();
  const inbox = host.relay(sequence, raw);
  await until(
    "the host to queue the message",
    rowProbe(() => host.queued(RECORDED_MESSAGE))
  );
  return inbox;
}

/** Ends the turn while the store refuses, and the process with it: the line stays, and no record of it. */
async function dieAtTheLine(host: RecordedTestHost): Promise<ConfirmedJournal> {
  const journal = host.journal();
  journal.fail(new Error("the journal's store did not answer"));
  await host.endTurn();
  const kept = journal.reopened("all");
  expect(typedRows(kept)).toHaveLength(1);
  expect(completionsIn(kept.rows)).toEqual([]);
  expect(attemptsIn(kept.rows).map(({ identity }) => identity.person?.attempt)).toEqual([1, 2]);
  journal.leave();
  return kept;
}

async function comesBack(
  host: RecordedTestHost,
  mails: ReturnType<typeof mailsOf>,
  order: readonly (1 | 2)[]
): Promise<void> {
  for (const attempt of order) {
    const inbox = host.relay(attempt, mails[attempt], { delivered: 2 });
    await settlement(host, inbox);
    expect(host.settled(inbox)).toEqual(["done"]);
  }
}

describe("a typed line belongs to the attempt that Dispatch gave the session", () => {
  const ORDERS = [
    ["the message", [1, 2]],
    ["the Retry", [2, 1]],
  ] as const;
  const RETURNING = LATER_ATTEMPTS.flatMap(([name, change]) =>
    ORDERS.map(([first, order]) => [name, first, change, order] as const)
  );

  test.each(LATER_ATTEMPTS)(
    "%s that Dispatch refuses while its message waits for the end of a turn takes no line from it, and neither shows again after a kill",
    async (name, change) =>
      await inRow(async () => {
        const mails = mailsOf(change);
        const label = `line-kept-${name.length}`;
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(label, journal, { dispatch: service() });
        const first = await queueBehindTurn(host, 1, mails[1]);
        const retry = host.relay(2, mails[2]);
        await settlement(host, retry);
        await host.endTurn();
        await settlement(host, first);

        expect([first, retry].map((inbox) => host.settled(inbox))).toEqual([["done"], ["done"]]);
        const lines = typedRows(journal);
        expect(lines).toHaveLength(1);
        expect(cardAttempts(journal)).toEqual([2]);
        const rowOf = (entryId: string | undefined) => ({
          outcome: { effect: { row: { location: { entryId } } } },
        });
        const saved = completionsIn(journal.rows);
        expect(saved).toHaveLength(2);
        expect(saved.find(({ identity }) => identity.person?.attempt === 1)).toMatchObject(
          rowOf(lines[0]?.id)
        );

        const kept = journal.reopened();
        const dispatch = new RecordedDispatch(host.dispatch);
        await host.kill();
        const back = await bootRecordedHost(`${label}-back`, kept, { dispatch });
        await comesBack(back, mails, [1, 2]);
        expect(back.typed).toEqual([]);
        expect(back.shown("")).toEqual([]);
      })()
  );

  test.each(RETURNING)(
    "after a kill before Dispatch answered %s, the line stays the message's, and the Retry is one card, where %s comes back first",
    async (name, first, change, order) =>
      await inRow(async () => {
        const mails = mailsOf(change);
        const label = `line-killed-${name.length}-${first.length}`;
        const dispatch = service();
        const retried = holdRequest(dispatch, "/deliveries/2/");
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
        await queueBehindTurn(host, 1, mails[1]);
        host.relay(2, mails[2]);
        await until("the Retry to reach Dispatch", rowProbe(retried.isAsked));
        const kept = await dieAtTheLine(host);

        const later = new RecordedDispatch(dispatch);
        later.silent = true;
        const back = await bootRecordedHost(`${label}-back`, kept, { dispatch: later });
        const unanswered = back.relay(order[0], mails[order[0]], { delivered: 2 });
        await settlement(back, unanswered);
        expect(back.settled(unanswered)).toEqual(["nak"]);
        expect(back.shown("")).toEqual([]);

        later.silent = false;
        await comesBack(back, mails, order);
        expect(back.typed).toEqual([]);
        expect(typedRows(kept)).toHaveLength(1);
        expect(cardAttempts(kept)).toEqual([2]);
      })()
  );

  const refusesReads = (status: 403 | 404, code: string) => (dispatch: RecordedDispatch) => {
    dispatch.refusesReads = { status, code };
  };
  const NEVER_SAID = [
    ["says that the message is gone", refusesReads(404, "MESSAGE_NOT_FOUND")],
    ["refuses the read", refusesReads(403, "FORBIDDEN")],
    [
      "shows no attempt of this session",
      (dispatch: RecordedDispatch) => {
        const answer = dispatch.answer.bind(dispatch);
        const withoutAttempts = async (answered: Response | Promise<Response>) => {
          const { message } = (await (await answered).json()) as { readonly message: object };
          return Response.json({ message: { ...message, deliveries: [] }, replies: [] });
        };
        dispatch.answer = (url, init) => {
          const answered = answer(url, init);
          return answered !== undefined && url.pathname.endsWith(RECORDED_MESSAGE)
            ? withoutAttempts(answered)
            : answered;
        };
      },
    ],
  ] as const;

  test.each(
    NEVER_SAID.flatMap(([what, prepare]) =>
      ORDERS.map(([first, order]) => [what, first, prepare, order] as const)
    )
  )(
    "after a kill a line stands for both attempts where Dispatch %s, and nothing shows again, where %s comes back first",
    async (what, first, prepare, order) =>
      await inRow(async () => {
        const mails = mailsOf({ mode: "aside" });
        const label = `line-unsaid-${what.length}-${first.length}`;
        const dispatch = service();
        const retried = holdRequest(dispatch, "/deliveries/2/");
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
        await queueBehindTurn(host, 1, mails[1]);
        host.relay(2, mails[2]);
        await until("the Retry to reach Dispatch", rowProbe(retried.isAsked));
        const kept = await dieAtTheLine(host);

        const later = new RecordedDispatch(dispatch);
        prepare(later);
        const back = await bootRecordedHost(`${label}-back`, kept, { dispatch: later });
        await comesBack(back, mails, order);
        expect(back.typed).toEqual([]);
        expect(back.shown("")).toEqual([]);
        expect(typedRows(kept)).toHaveLength(1);
      })()
  );

  test(
    "after a kill between the message's record and Dispatch's answer to its Retry, the Retry still shows",
    inRow(async () => {
      const mails = mailsOf({ mode: "aside" });
      const dispatch = service();
      const retried = holdRequest(dispatch, "/deliveries/2/");
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("line-recorded", journal, { dispatch });
      const first = await queueBehindTurn(host, 1, mails[1]);
      host.relay(2, mails[2]);
      await until("the Retry to reach Dispatch", rowProbe(retried.isAsked));
      await host.endTurn();
      await settlement(host, first);
      const kept = journal.reopened();
      journal.leave();

      const later = new RecordedDispatch(dispatch);
      const back = await bootRecordedHost("line-recorded-back", kept, { dispatch: later });
      await comesBack(back, mails, [2, 1]);
      expect(back.typed).toEqual([]);
      expect(cardAttempts(kept)).toEqual([2]);
    })
  );

  /** The message and its Retry were both taken up, Dispatch gave the session the Retry, and a kill left its line without a record. */
  async function killedAtTheRetry(
    label: string,
    mails: ReturnType<typeof mailsOf>,
    confirms = true
  ) {
    const unasked = service();
    const accept = holdRequest(unasked, "/deliveries/1/");
    const journal = new ConfirmedJournal();
    const host = await bootRecordedHost(label, journal, { confirms, dispatch: unasked });
    host.relay(1, mails[1]);
    await until("the message to reach Dispatch", rowProbe(accept.isAsked));
    const begun = journal.reopened("all");
    journal.leave();

    const dispatch = new RecordedDispatch(unasked);
    const second = await bootRecordedHost(`${label}-second`, begun, { confirms, dispatch });
    await queueBehindTurn(second, 2, mails[2]);
    const kept = await dieAtTheLine(second);
    return { dispatch, kept };
  }

  test.each(ORDERS)(
    "after two kills the line stays with the Retry that Dispatch took, where %s comes back first",
    async (first, order) =>
      await inRow(async () => {
        const mails = mailsOf({ mode: "aside" });
        const label = `line-of-retry-${first.length}`;
        const { dispatch, kept } = await killedAtTheRetry(label, mails);

        const later = new RecordedDispatch(dispatch);
        const back = await bootRecordedHost(`${label}-back`, kept, { dispatch: later });
        await comesBack(back, mails, order);
        expect(back.typed).toEqual([]);
        expect(typedRows(kept)).toHaveLength(1);
        expect(cardAttempts(kept)).toEqual([1]);
      })()
  );

  /** A host takes a card a moment before its journal lists it: here the plugin's `at`th look since then finds it. */
  function listFirstCardLate(
    host: RecordedTestHost,
    { confirms, at, thereupon }: { confirms: boolean; at: number; thereupon: () => void }
  ) {
    const journal = host.journal();
    const receipts = confirms ? host.holdReceipts() : [];
    const unlisted: JournalRow[] = [];
    let looks = 0;
    let isListed = false;
    if (!confirms) {
      const append = journal.append.bind(journal);
      journal.append = (type, fields) => {
        const row = append(type, fields);
        if (type === "custom_message" && looks === 0) unlisted.push(...journal.rows.splice(-1));
        return row;
      };
    }
    const list = (): void => {
      if (isListed) return;
      isListed = true;
      host.takeReceipts();
      void receipts[0]?.record();
      journal.rows.push(...unlisted.splice(0));
      thereupon();
    };
    journal.failReads(() => {
      if (receipts.length + unlisted.length > 0) looks += 1;
      if (looks === at) list();
      return false;
    });
    return async (endedBefore: string): Promise<void> => {
      await until(
        "the first card to be listed",
        rowProbe(() => isListed || host.settled(endedBefore).length > 0)
      );
      list();
      await settle();
      receipts[0]?.resolve();
    };
  }

  const MOMENTS = [1, 2, 3, 4, 5, 6].flatMap((at) =>
    (["answers", "is silent"] as const).flatMap((dispatchThen) => [
      { host: "a host that confirms its entries", confirms: true, at, dispatchThen },
      { host: "today's Oh My Pi", confirms: false, at, dispatchThen },
    ])
  );

  test.each(MOMENTS)(
    "on $host the line stays with the Retry that Dispatch took, also where both come back at once, the message's card is listed at look $at and Dispatch then $dispatchThen",
    async ({ confirms, at, dispatchThen }) =>
      await inRow(async () => {
        const mails = mailsOf({ mode: "aside" });
        const label = `line-at-once-${confirms}-${dispatchThen.length}-${at}`;
        const killed = await killedAtTheRetry(label, mails, confirms);
        const { kept } = killed;
        const dispatch = new RecordedDispatch(killed.dispatch);
        const back = await bootRecordedHost(`${label}-back`, kept, { confirms, dispatch });
        const listed = listFirstCardLate(back, {
          confirms,
          at,
          thereupon: () => {
            dispatch.silent = dispatchThen === "is silent";
          },
        });
        const inboxes = ([1, 2] as const).map((attempt) =>
          back.relay(attempt, mails[attempt], { delivered: 2 })
        );
        await listed(inboxes[1] ?? "");

        for (const inbox of inboxes) await settlement(back, inbox);
        expect(cardAttempts(kept)).toEqual([1]);
        const isSentBack = back.settled(inboxes[1] ?? "").includes("nak");
        expect(isSentBack && dispatchThen === "answers").toBe(false);
        dispatch.silent = false;
        if (isSentBack) await comesBack(back, mails, [2]);
        expect(cardAttempts(kept)).toEqual([1]);
        const [line] = typedRows(kept);
        const saved = completionsIn(kept.rows).find(
          ({ identity }) => identity.person?.attempt === 2
        );
        expect(JSON.stringify(saved?.outcome)).toContain(`"entryId":"${line?.id}"`);
      })()
  );

  test(
    "after a kill a message does not run as the command that its refused Retry made of it",
    inRow(async () => {
      const cwd = workDirectory();
      const body = "!echo run >> runs";
      const mails = mailsOf({ body, editedAt: "2027-01-01T00:00:00.000Z" });
      const dispatch = service();
      const retried = holdRequest(dispatch, "/deliveries/2/");
      const host = await bootRecordedHost("line-command", new ConfirmedJournal(), {
        cwd,
        dispatch,
      });
      await queueBehindTurn(host, 1, mails[1]);
      host.relay(2, mails[2]);
      await until("the Retry to reach Dispatch", rowProbe(retried.isAsked));
      const kept = await dieAtTheLine(host);

      const later = new RecordedDispatch(dispatch);
      const back = await bootRecordedHost("line-command-back", kept, { cwd, dispatch: later });
      await comesBack(back, mails, [1, 2]);
      expect(existsSync(join(cwd, "runs"))).toBe(false);
      expect(back.typed).toEqual([]);
      expect(back.shown(WORDS)).toEqual([]);
    })
  );
});
