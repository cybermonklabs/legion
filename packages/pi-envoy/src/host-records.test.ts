import { beforeEach, describe, expect, jest, setSystemTime, spyOn, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { digestOfWords, type HandledIdentity } from "@legion/envoy-client/host/identity";
import { COMMAND_LATE_REPLY } from "@legion/envoy-client/host/record-delivery";
import {
  type ConfirmedHostRecords,
  type HostRecord,
  projectRecords,
} from "@legion/envoy-client/host/records";
import {
  recordsConformance,
  repeatLineConformance,
} from "@legion/envoy-client/test/host-records-conformance";
import {
  HOST_RECORD_ENTRY,
  handledAttemptKey,
  hostRecordsFromEntry,
  MOVED_COMMAND_REFUSAL,
  SHOWN_BEFORE_UPDATE_REFUSAL,
} from "@legion/pi-shared/dispatch-user-turn";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { STOP_NOT_SAVED, STOP_NOT_SAVED_COMMAND, STOP_NOTICES } from "@legion/pi-shared/stop-told";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  confirmCalls,
  earlierRow,
  type JournalRow,
  type PersonMail,
  personMail,
  RECORDED_AGENT,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  RECORDED_STREAM,
  type RecordedHostOptions,
  sessionMail,
  untoldOutage,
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
import { attemptsIn, completionsIn, positionsIn, withdrawnIn } from "../test/stored-records";
import { COMMAND_RECEIPT_ENTRY, commandReceipts } from "./dispatch-command-receipts";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "./envoy-session";
import { createEntryRecords, hostRecord, type RecordHost } from "./host-records";
import { ENVOY_MESSAGE } from "./missed-messages";
import { createRecordRuntime } from "./record-runtime";
import { HOST_SHUTDOWN_HANDLER_MS } from "./session-shutdown";
import { STOP_SAVE_WAIT_MS } from "./unwritten-frames";

useExtensionHarness();
restoreEnvironment(["ENVOY_ROLE_TOPICS"]);

let passStopLimit: () => void;
beforeEach(() => {
  const arm = globalThis.setTimeout;
  const held: (() => void)[] = [];
  passStopLimit = () => {
    for (const pass of held.splice(0)) pass();
  };
  globalThis.setTimeout = ((run: () => void, ms?: number, ...rest: []) => {
    if (ms !== STOP_SAVE_WAIT_MS) return arm(run, ms, ...rest);
    held.push(run);
    return arm(() => undefined, 0);
  }) as unknown as typeof setTimeout;
});

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const BEGUN = { firstUpgradedAt: 0, checkpoint: { sources: [] } } as const;
const workDirectory = temporaryDirectories("host-records-");

const beginsRecords = (row: JournalRow): boolean =>
  (hostRecordsFromEntry(row) ?? []).some((record) =>
    Bun.deepMatch({ kind: "initialization" }, record)
  );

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

type Reached = "nothing" | "stored" | "answered";

function dispatchReaching(step: "accept" | "reply", reached: Reached) {
  const dispatch = new RecordedDispatch();
  const answer = dispatch.answer.bind(dispatch);
  const asked = Promise.withResolvers<void>();
  dispatch.answer = (url, init) => {
    if (!url.pathname.endsWith(`/${step}`)) return answer(url, init);
    const stored = reached === "nothing" ? undefined : answer(url, init);
    asked.resolve();
    return reached === "answered" ? stored : Promise.withResolvers<Response>().promise;
  };
  return { dispatch, asked: asked.promise };
}

interface HeldMail {
  readonly raw: () => string;
  readonly words: string | undefined;
  readonly part: string;
  readonly delivered?: number;
}

function holdRequest(dispatch: RecordedDispatch, part: string) {
  const answer = dispatch.answer.bind(dispatch);
  const held = Promise.withResolvers<void>();
  let isAsked = false;
  dispatch.answer = (url, init) => {
    if (!url.pathname.includes(part)) return answer(url, init);
    isAsked = true;
    const missing = { code: "NOT_FOUND", error: "no artifact" };
    return held.promise.then(() => answer(url, init) ?? Response.json(missing, { status: 404 }));
  };
  return { isAsked: () => isAsked, letGo: () => held.resolve() };
}

/** Once `lose` is called, each accept of the attempt ends with its sign-in refused. */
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

function issueComment(id: string, body?: string): string {
  const direct = JSON.parse(
    personMail({ event: `comment-${id}`, message: id, ...(body !== undefined && { body }) })
  );
  const { event, delivery } = JSON.parse(direct.payload);
  const { in_reply_to: _, target, ...post } = event.payload;
  const payload = {
    event: {
      ...event,
      issue_key: "CORE-1",
      type: "comment.created",
      payload: {
        ...post,
        artifact_id: null,
        artifact_name: "spec.md",
        artifact_slug: "spec",
        ask_id: null,
        issue_key: "CORE-1",
        mentions: [],
        project_key: "CORE",
        reply_to: null,
      },
    },
    delivery: { ...delivery, comment_id: id, target },
  };
  return JSON.stringify({ ...direct, payload: JSON.stringify(payload) });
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

const isCommandReceipt = ({ customType }: { readonly customType?: unknown }): boolean =>
  customType === COMMAND_RECEIPT_ENTRY;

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
    "a command accepted before a minute-long store outage does not run once the store answers, and its person is told so",
    inRow(async () => {
      const { host, journal, reached } = await bootCounted("command-outage-late", "confirms");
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
      journal.hold((row) => row.type === "custom" && !beginsRecords(row));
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
      expect(attemptsIn(unseen.journal().rows)).toEqual(
        ["aside", "steer"].map((mode) =>
          expect.objectContaining({
            identity: expect.objectContaining({
              person: expect.objectContaining({ resource: "message", mode }),
            }),
          })
        )
      );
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

    test.each([
      ["aside", "confirms its line", true],
      ["steer", "confirms its line", true],
      ["aside", "cannot confirm its line", false],
    ] as const)(
      "stays hidden as %s on a host that %s, and its person is told once, also after a restart",
      async (mode, _, confirms) =>
        await inRow(async () => {
          const journal = journalOfEarlierBuild();
          const label = `told-${mode}-${confirms}`;
          const host = await bootRecordedHost(label, journal, { confirms });
          const retry = host.relay(1, retryAs(mode));
          await settlement(host, retry);
          expect(host.settled(retry)).toEqual(["done"]);
          expect(host.dispatch.replies).toEqual([TOLD]);
          expectHidden(host);

          const kept = journal.reopened(confirms ? "confirmed" : "all");
          const dispatch = new RecordedDispatch(host.dispatch);
          await host.kill();
          const back = await bootRecordedHost(`${label}-back`, kept, { dispatch, confirms });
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
    "an Oh My Pi that confirms nothing tells one loss once, also when the listener names it again after a restart",
    inRow(async () => {
      const notice = "no longer holds some messages";
      const loss = (sequence: number) => ({ gap: { stream_id: RECORDED_STREAM, sequence } });
      const journal = new ConfirmedJournal();
      const first = await bootRecordedHost("gap-unconfirmed", journal, { confirms: false });
      await settlement(first, first.relay(8, sessionMail("after gap"), loss(7)));
      await until(
        "the notice of the loss",
        rowProbe(() => first.shown(notice).length > 0)
      );
      await settle();
      const kept = journal.reopened("all");
      await first.kill();

      const second = await bootRecordedHost("gap-told-again", kept, { confirms: false });
      await settlement(second, second.relay(9, sessionMail("told again"), loss(7)));
      await settle();
      expect(second.shown(notice)).toEqual([]);

      await settlement(second, second.relay(11, sessionMail("another loss"), loss(10)));
      await until(
        "the notice of the other loss",
        rowProbe(() => second.shown(notice).length > 0)
      );
      expect(second.shown(notice)).toHaveLength(1);
      expect(
        [first, second].flatMap(({ registrations }) => registrations).map((row) => row.confirmedGap)
      ).not.toContainEqual(expect.anything());
      const told = kept.reopened("all");
      const cards = told.cards(notice).length;
      await second.kill();

      const confirming = await bootRecordedHost("gap-confirming", told);
      await settlement(confirming, confirming.relay(12, sessionMail("upgraded"), loss(7)));
      await until(
        "the confirmation of the loss that the older build told",
        rowProbe(() => confirming.registrations.some((row) => row.confirmedGap !== undefined))
      );
      expect(confirming.shown(notice)).toEqual([]);
      expect(told.cards(notice)).toHaveLength(cards);
    })
  );

  test(
    "what a session handled on an Oh My Pi that confirms nothing stays handled once it starts on one that does",
    inRow(async () => {
      const cwd = workDirectory();
      const runs = join(cwd, "runs");
      const topic = "notifications.team.alpha";
      const earliest = sessionMail("from-the-release-before");
      const journal = new ConfirmedJournal(shownByEarlierBuild(earliest, Date.now() - 2 * HOUR));
      const older = await bootRecordedHost("unconfirmed-before", journal, { confirms: false, cwd });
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

const WORDS = "Where is the dashboard?";
const RUNLINE = "!echo run >> runs";
const runsIn = (cwd: string): string =>
  existsSync(join(cwd, "runs")) ? readFileSync(join(cwd, "runs"), "utf8") : "";
const pictured = (name: string): string =>
  personMail({
    body: `see ${name}\n\n![${name}.png](dispatch://LEGION-1/artifact/${name}@v1)`,
    message: randomUUID(),
    event: `pictured-${name}`,
  });
const commandWaits = (journal: ConfirmedJournal): boolean =>
  journal.rows.some((row) => names(row, '"state":"queued"'));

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
          const inbox = host.relay(sequence, personMail({ post: true, body: said, ...mail }));
          dispatch.stores(personMail({ post: true, body: RUNLINE }));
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
      const raw = personMail({ post: true, body: COMMAND });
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
        { kind, body, record, silence: IN_TIME, end: "runs" },
        { kind, body, record, silence: TOO_LATE, end: "does not run, and its person is told so" },
      ])
    )
  )(
    "a $kind command whose record $record waits $silence ms for a silent store $end",
    async ({ kind, body, record, silence }) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const journal = new ConfirmedJournal();
        const label = `command-silent-${kind}-${record.length}-${silence}`;
        const host = await bootRecordedHost(label, journal, { cwd });
        const silent = new Error("the journal's store did not answer");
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
        await until("the store to answer again", rowProbe(() => recovered));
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

interface StoppedHost {
  readonly dispatch: RecordedDispatch;
  journal(): ConfirmedJournal;
  queued(id: string): boolean;
  relay(sequence: number, raw: string, frame?: { readonly delivered?: number }): string;
  settled(inbox: string): readonly string[];
  shown(text: string): readonly unknown[];
  stopAnswers(): readonly unknown[];
}

const PICTURED = `${WORDS}\n\n![shot.png](dispatch://LEGION-1/artifact/shot@v1)`;

function recorded(journal: ConfirmedJournal, attempt = 1, id = RECORDED_MESSAGE) {
  const { sessionId, journalId } = journal;
  const saved = journal.reopened().rows.flatMap((row) => hostRecordsFromEntry(row) ?? []);
  const view = projectRecords({ sessionId, journalId }, saved as HostRecord[]);
  if (view.kind !== "found") throw new Error("the journal's records cannot be read");
  return [...view.value.completionByAttempt.values()].find(
    ({ identity: { person } }) => person?.id === id && person.attempt === attempt
  )?.outcome.kind;
}

type Place = "queued by Oh My Pi" | "not yet handed to Oh My Pi";

async function bringTo(place: Place, host: StoppedHost, sequence: number, raw: string, id: string) {
  const picture =
    place === "queued by Oh My Pi" ? undefined : holdRequest(host.dispatch, "/artifacts/");
  const inbox = host.relay(sequence, raw);
  await until(
    `the message to be ${place}`,
    rowProbe(() => (picture === undefined ? host.queued(id) : picture.isAsked()))
  );
  return { inbox, letGo: () => picture?.letGo() };
}

const toldNotKnown = (id = RECORDED_MESSAGE, post = false) => ({
  path: post ? `/api/v1/comments/${id}/direct-replies` : `/api/v1/messages/${id}/reply`,
  body: expect.objectContaining({ attempt: 1, error: expect.stringContaining("not known") }),
});

async function leftOut(host: StoppedHost, post = false): Promise<void> {
  await until(
    "the person to be told while the records are down",
    rowProbe(() => {
      passStopLimit();
      return host.dispatch.replies.length > 0;
    })
  );
  await until(
    "the Stop's answer",
    rowProbe(() => {
      passStopLimit();
      return host.stopAnswers().length > 0;
    })
  );
  expect(host.dispatch.replies).toEqual([toldNotKnown(RECORDED_MESSAGE, post)]);
  expect(host.stopAnswers()).toEqual([expect.objectContaining({ withdrawn: [] })]);
}

async function onlyRetryShows(host: StoppedHost, inbox: string, raw: string): Promise<void> {
  const journal = host.journal();
  await settlement(host, inbox);
  expect(host.settled(inbox)).toEqual(["done"]);
  expect(recorded(journal)).toBe("stop-not-known");
  const again = host.relay(1, raw, { delivered: 2 });
  await settlement(host, again);
  expect(host.settled(again)).toEqual(["done"]);
  expect(typedRows(journal)).toEqual([]);
  expect(host.shown(WORDS)).toEqual([]);

  const retry = host.relay(20, personMail({ attempt: 2 }));
  await settlement(host, retry);
  expect(host.settled(retry)).toEqual(["done"]);
  expect(typedRows(journal)).toHaveLength(1);
  expect(host.shown(WORDS)).toEqual([]);
  expect(recorded(journal, 2)).toBe("conversation");
  expect(recorded(journal)).toBe("stop-not-known");
  expect(host.dispatch.replies).toEqual([toldNotKnown()]);
}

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
      expect(recorded(journal)).toBe("withdrawn");
      expect(host.dispatch.replies).toEqual([]);
      expect(typedRows(journal)).toEqual([]);
      expect(host.shown(WORDS)).toEqual([]);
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

  test.each<Place>(["queued by Oh My Pi", "not yet handed to Oh My Pi"])(
    "a message %s is told as not known once, while the store that did not save its withdrawal in time is down",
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
      await until(
        "the person to be told of the message whose withdrawal is not saved",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
      expect(host.settled(first.inbox)).toEqual(["done"]);
      expect(host.settled(second.inbox)).toEqual([]);

      second.letGo();
      journal.release();
      await settlement(host, second.inbox);
      expect(host.settled(second.inbox)).toEqual(["done"]);
      expect(recorded(journal)).toBe("withdrawn");
      expect(recorded(journal, 1, later)).toBe("stop-not-known");
      expect(host.dispatch.replies).toEqual([toldNotKnown(later)]);
      expect(typedRows(journal)).toEqual([]);
    })
  );

  test(
    "a message that waits for records nobody can read is told as not known while they are down",
    inRow(async () => {
      const raw = personMail();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-unreadable", journal);
      await host.startTurn();
      journal.failReads(() => true);
      const inbox = host.relay(1, raw);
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
      const inbox = host.relay(1, personMail());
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
      const inbox = host.relay(1, raw);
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
      const mail = host.relay(1, sessionMail("in front"));
      const first = host.relay(2, personMail());
      const second = host.relay(3, personMail({ message: later, event: "dispatch-later" }));
      await until(
        "the first frame to wait for the records",
        rowProbe(() => journal.refusals() > 0)
      );
      await settle();

      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the person to be told of both messages",
        rowProbe(() => {
          passStopLimit();
          return host.dispatch.replies.length > 1;
        })
      );
      expect(withdrawn()).toEqual([]);

      journal.failReads(undefined);
      for (const inbox of [mail, first, second]) await settlement(host, inbox);
      expect([mail, first, second].map(host.settled)).toEqual([["done"], ["done"], ["done"]]);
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
        let failures = 0;
        rowLogSink(({ message }) => {
          if (message.includes("Dispatch was not told that a stopped message's outcome")) {
            failures += 1;
          }
        });
        await host.startTurn();
        const queued = "queued by Oh My Pi";
        const { inbox } = await bringTo(queued, host, 1, personMail(mail), RECORDED_MESSAGE);
        const silence = () => journal.fail(new Error("the journal's store did not answer"));
        const isCorrected = corrected.body !== undefined;
        if (isCorrected) silence();
        const editedAt = new Date().toISOString();
        const retry = host.relay(
          2,
          personMail({ ...mail, ...corrected, ...(isCorrected && { editedAt }), attempt: 2 })
        );
        await settle();

        silence();
        dispatch.refusesReplies = { status: 403, code: "FORBIDDEN" };
        await host.pressStop();
        await host.abortTurn();
        await until(
          "both tellings to fail",
          rowProbe(() => {
            passStopLimit();
            return failures === 2;
          })
        );
        expect([inbox, retry].map(host.settled)).toEqual([[], []]);

        journal.fail(undefined);
        dispatch.refusesReplies = undefined;
        await until("both attempts to end", async () => {
          await host.beat();
          return [inbox, retry].every((each) => host.settled(each).length > 0);
        });
        expect([inbox, retry].map(host.settled)).toEqual([["done"], ["done"]]);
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
    { first: "is lost by Oh My Pi", end: HEARTBEAT, named: [RECORDED_MESSAGE], told: [1] },
    { first: "is lost by Oh My Pi", end: NO_HEARTBEAT, named: [], told: [1, 2] },
    { first: "is withdrawn", end: NOT_SAVED, named: [], told: [2] },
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
        const later = host.relay(2, personMail({ attempt: 2 }));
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
        expect(host.dispatch.replies.map(({ body }) => body.attempt).toSorted()).toEqual([...told]);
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
        const again = back.relay(1, raw, { delivered: 2 });
        await settlement(back, again);
        expect(back.settled(again)).toEqual(["done"]);
        expect(reached(back)).toBe(0);
        expect(recorded(back.journal())).toBe("stop-not-known");
        expect(back.dispatch.replies).toEqual([toldNotKnown()]);
      })()
  );

  const ACCEPTED = "accepts it";
  const REFUSED = "refuses it";
  const UNANSWERED = "gives no answer";
  const KILLED = "is still asked when the process is killed";
  const CLOSED = "accepts it once the session has closed";
  test.each([
    { end: ACCEPTED, named: [RECORDED_MESSAGE], shows: 0, told: [] },
    { end: REFUSED, named: [], shows: 1, told: [] },
    { end: UNANSWERED, named: [], shows: 1, told: [] },
    { end: KILLED, named: [], shows: 0, told: [1, 2] },
    { end: CLOSED, named: [], shows: 0, told: [1, 2] },
  ])(
    "a Stop's answer waits for the take of a message's Retry, and what follows is right where Dispatch $end",
    async ({ end, named, shows, told }) =>
      await inRow(async () => {
        const dispatch = service();
        dispatch.oncePerMessage = end === REFUSED;
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`stop-take-${end.length}`, journal, { dispatch });
        await host.startTurn();
        const queued = "queued by Oh My Pi";
        const { inbox } = await bringTo(queued, host, 1, personMail(), RECORDED_MESSAGE);
        const lost = end === UNANSWERED ? loseAccept(dispatch, 2) : undefined;
        const held = lost === undefined ? holdRequest(dispatch, "/accept") : undefined;
        const answerTake = (): void => {
          lost?.lose();
          held?.letGo();
        };
        const raw = personMail({ attempt: 2, mode: "aside" });
        const retry = host.relay(2, raw);
        await until(
          "Dispatch to be asked for the Retry",
          rowProbe(() => (lost ?? held)?.isAsked() === true)
        );

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await settlement(host, inbox);
        expect(host.stopAnswers()).toEqual([]);

        const isBack = end === KILLED || end === CLOSED;
        const whileClosed = end === CLOSED ? answerTake : undefined;
        const at = isBack
          ? await comeBack("the process is killed", host, "stop-take-back", whileClosed)
          : host;
        dispatch.silent = end === UNANSWERED;
        if (!isBack) {
          answerTake();
          await settlement(host, retry);
          await until(
            "the Stop's answer",
            rowProbe(() => host.stopAnswers().length > 0)
          );
        }
        expect(withdrawn()).toEqual(named);

        dispatch.silent = false;
        const comesAgain = isBack || end === UNANSWERED;
        const last = comesAgain ? at.relay(2, raw, { delivered: 2 }) : retry;
        await settlement(at, last);
        expect(at.settled(last)).toEqual(["done"]);
        expect(reached(at)).toBe(shows);
        await until(
          "each person to be told",
          rowProbe(() => at.dispatch.replies.length >= told.length)
        );
        await settle();
        const attempts = at.dispatch.replies.map(({ body }) => body.attempt);
        expect(attempts.toSorted()).toEqual([...told]);
        answerTake();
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
      const retry = host.relay(2, personMail({ attempt: 2, mode: "aside", issuedAt }));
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

  test.each<{ readonly newest: string; readonly mail: PersonMail; readonly isQueued?: true }>([
    { newest: "has a Retry in the other mode, as a card", mail: { attempt: 2, mode: "aside" } },
    { newest: "has a Retry as a side question, answered", mail: { attempt: 2, mode: "btw" } },
    {
      newest: "gets a Retry in the other mode after the Stop, as a card that Oh My Pi queued",
      mail: { attempt: 2, mode: "aside" },
      isQueued: true,
    },
  ])(
    "a Stop that takes a message back does not name it where the agent $newest",
    async ({ newest, mail, isQueued }) =>
      await inRow(async () => {
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(`stop-seen-${newest.length}`, journal, {
          dispatch: service(),
          runEphemeralTurn: async () => ({ replyText: "On the wall." }),
        });
        await host.startTurn();
        const queued = "queued by Oh My Pi";
        const { inbox } = await bringTo(queued, host, 1, personMail(), RECORDED_MESSAGE);
        const cards = isQueued ? host.holdReceipts() : [];
        const later = host.relay(2, personMail(mail));
        if (isQueued) {
          await until(
            "Oh My Pi to queue the Retry's card",
            rowProbe(() => cards.length > 0)
          );
        } else await settlement(host, later);

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await settlement(host, inbox);
        await until(
          "the Stop's answer",
          rowProbe(() => host.stopAnswers().length > 0)
        );
        expect(withdrawn()).toEqual([]);
        for (const card of cards) {
          await card.record();
          card.resolve();
        }
        await settlement(host, later);
        expect([inbox, later].map(host.settled)).toEqual([["done"], ["done"]]);
        expect(typedRows(journal)).toEqual([]);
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
      await bringTo("queued by Oh My Pi", host, 1, first, RECORDED_MESSAGE);
      const retry = host.relay(2, personMail({ attempt: 2, mode: "aside" }));
      await settlement(host, retry);

      const back = await comeBack("the process is killed", host, "stop-seen-back");
      await back.startTurn();
      const reading = Promise.withResolvers<void>();
      back.dispatch.readsWaitFor = reading.promise;
      const again = back.relay(1, first, { delivered: 2 });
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
      expect(recorded(back.journal())).toBe("withdrawn");
      expect(withdrawn()).toEqual([]);
    })
  );

  test(
    "a Stop names a message whose Retry it takes back, where the agent has the first attempt",
    inRow(async () => {
      const dispatch = service();
      dispatch.oncePerMessage = false;
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-seen-first", journal, { dispatch });
      await settlement(host, host.relay(1, personMail()));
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
    })
  );

  test(
    "a message that the records already show is neither named nor told when it comes again before a Stop",
    inRow(async () => {
      const raw = personMail();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("stop-already-shown", journal);
      const shown = host.relay(1, raw);
      await settlement(host, shown);
      await host.startTurn();
      journal.failReads(() => true);
      const again = host.relay(1, raw, { delivered: 2 });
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
        const inbox = host.relay(1, personMail({ body }));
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
        expect(recorded(journal)).toBe(outcome);
        expect(existsSync(runs)).toBe(false);

        const retry = host.relay(2, personMail({ attempt: 2, body }));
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
          host.relay(1, pictured("first-shot"));
          await until("the picture to be asked for", rowProbe(held.isAsked));
        }
        const raw = personMail({ body: place === FOUND_LATE ? WORDS : RUNLINE });
        const inbox = host.relay(2, place === READ ? cutShort(raw) : raw);
        dispatch.stores(personMail({ body: RUNLINE }));
        await until(
          "the command to wait",
          rowProbe(() => (isRead ? held.isAsked() : commandWaits(journal)))
        );
        await settle();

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
        const copy = host.relay(8, personMail({ body: RUNLINE, editedAt, event: "corrected" }));
        await settlement(host, copy);
        expect(host.settled(copy)).toEqual(["done"]);
        expect(runsIn(cwd)).toBe("");
        expect(dispatch.replies).toEqual([]);

        const retry = host.relay(9, personMail({ attempt: 2, body: RUNLINE }));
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
        const inbox = host.relay(1, raw);
        await until("Dispatch to be asked for the command", rowProbe(held.isAsked));

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        expect(host.stopAnswers()).toEqual([]);
        const later = isKilled ? new RecordedDispatch(dispatch) : dispatch;
        const kept = host.journal().reopened();
        if (isKilled) host.journal().leave();
        const at = isKilled
          ? await bootRecordedHost(`${label}-back`, kept, { cwd, dispatch: later })
          : host;
        if (!isKilled) {
          held.letGo();
          await until(
            "the Stop to name the command",
            rowProbe(() => withdrawn().length > 0)
          );
          expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
        }
        const last = isKilled ? at.relay(1, raw, { delivered: 2 }) : inbox;
        await settlement(at, last);
        expect(at.settled(last)).toEqual(["done"]);
        expect(runsIn(cwd)).toBe("");
        expect(at.dispatch.replies.map(({ body: { attempt } }) => attempt)).toEqual([...told]);

        const retry = at.relay(9, personMail({ attempt: 2, body: RUNLINE }));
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
      const inbox = host.relay(1, raw);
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
          told: { body: expect.stringContaining("cannot tell") },
        },
        { left: saved, label: "saved", runs: "run\n", told: { error: STOP_NOT_SAVED_COMMAND } },
      ]) {
        const dispatch = new RecordedDispatch(host.dispatch);
        const back = await bootRecordedHost(`stop-command-${label}`, left, { cwd, dispatch });
        const again = back.relay(1, raw, { delivered: 2 });
        await settlement(back, again);
        expect(back.settled(again)).toEqual(["done"]);
        expect(runsIn(cwd)).toBe("");
        expect(dispatch.replies.map(({ body }) => body)).toEqual([
          expect.objectContaining({ attempt: 1, ...told }),
        ]);
        const retry = back.relay(2, personMail({ attempt: 2, body: RUNLINE }));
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
      const inbox = host.relay(1, personMail({ body }));
      await until(
        "the command to run",
        rowProbe(() => existsSync(runs) && readFileSync(runs, "utf8") === "run\n")
      );

      await host.pressStop();
      await host.abortTurn();
      expect(host.settled(inbox)).toEqual([]);
      writeFileSync(join(cwd, "go"), "");
      await settlement(host, inbox);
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
        const inbox = host.relay(1, personMail({ body }));
        await until(
          "the command to run",
          rowProbe(() => existsSync(runs) && readFileSync(runs, "utf8") === "run\n")
        );
        await host.startTurn();
        const copy = host.relay(2, personMail({ body, mode, event: "dispatch-send-again" }));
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
    ["a message", {}, WORDS],
    ["a direct post", { post: true }, WORDS],
    ["a shell command", { body: "!echo run >> runs" }, "!echo run >> runs"],
  ] as const satisfies readonly (readonly [string, PersonMail, string])[])(
    "a Stop says nothing of a copy of %s while Dispatch is asked for the same attempt, and the words show once",
    async (kind, mail, words) =>
      await inRow(async () => {
        const cwd = workDirectory();
        const dispatch = service();
        const accept = loseAccept(dispatch, 1);
        const label = `stop-asked-copy-${kind.length}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { cwd, dispatch });
        const first = host.relay(1, personMail(mail));
        await until("Dispatch to be asked for the message", rowProbe(accept.isAsked));
        await host.startTurn();
        const again = { ...mail, mode: "aside", event: "dispatch-send-again" } as const;
        const copy = host.relay(2, personMail(again));
        await host.beat();

        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await settle();
        expect(withdrawn()).toEqual([]);
        accept.lose();
        await until(
          "the Stop's answer",
          rowProbe(() => {
            passStopLimit();
            return host.stopAnswers().length > 0;
          })
        );
        expect(withdrawn()).toEqual([]);
        for (const each of [first, copy]) await settlement(host, each);
        expect([first, copy].map((each) => host.settled(each))).toEqual([["done"], ["done"]]);
        expect(host.shown(words)).toHaveLength(1);
        expect(typedRows(host.journal())).toEqual([]);
        expect(existsSync(join(cwd, "runs"))).toBe(false);
        expect(dispatch.replies).toEqual([]);
      })()
  );

  test(
    "a Stop names no message while Dispatch is asked for its Retry as a shell command, which then shows and does not run",
    inRow(async () => {
      const cwd = workDirectory();
      const body = "!echo run >> runs";
      const dispatch = service();
      const accept = loseAccept(dispatch, 2);
      const host = await bootRecordedHost("stop-asked-command", new ConfirmedJournal(), {
        cwd,
        dispatch,
      });
      await host.startTurn();
      const queued = "queued by Oh My Pi";
      const { inbox } = await bringTo(queued, host, 1, personMail(), RECORDED_MESSAGE);
      const editedAt = new Date().toISOString();
      const retry = host.relay(2, personMail({ body, editedAt, attempt: 2 }));
      await until("Dispatch to be asked for the Retry", rowProbe(accept.isAsked));

      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await settlement(host, inbox);
      expect(host.stopAnswers()).toEqual([]);

      accept.lose();
      await until(
        "the Stop's answer",
        rowProbe(() => {
          passStopLimit();
          return host.stopAnswers().length > 0;
        })
      );
      expect(withdrawn()).toEqual([]);
      await settlement(host, retry);
      expect(host.settled(retry)).toEqual(["done"]);
      expect(host.shown(body)).toHaveLength(1);
      expect(host.shown(WORDS)).toEqual([]);
      expect(existsSync(join(cwd, "runs"))).toBe(false);
    })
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
      const inbox = host.relay(1, personMail());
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

      const back = host.relay(2, retry);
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
      const unanswered = host.relay(2, retry);
      await settlement(host, unanswered);
      expect(host.settled(unanswered)).toEqual(["nak"]);
      expect(host.shown("")).toEqual([]);

      dispatch.silent = false;
      const back = host.relay(2, retry, { delivered: 2 });
      await settlement(host, back);
      expect(host.settled(back)).toEqual(["done"]);
      expect(host.shown("")).toEqual([]);
      expect(typedRows(journal)).toEqual([]);
      expect(recorded(journal, 2)).toBe("withdrawn");
    })
  );

  test.each([
    { clock: "ten minutes ahead of", serverAheadMs: 10 * MINUTE },
    { clock: "ten minutes behind", serverAheadMs: -10 * MINUTE },
  ])(
    "with a server's clock $clock the session's, an accept without an answer holds back only a message from before the Stop",
    async ({ clock, serverAheadMs }) =>
      await inRow(async () => {
        const dispatch = service();
        loseAccept(dispatch, 1).lose();
        const host = await bootRecordedHost(`stop-clock-${clock.length}`, new ConfirmedJournal(), {
          dispatch,
          serverAheadMs,
        });
        const sent = (words: string, afterMs: number) =>
          personMail({
            body: words,
            event: `event-${words}`,
            issuedAt: Date.now() + serverAheadMs + afterMs,
            message: randomUUID(),
          });
        await host.startTurn();
        const before = sent("before", 0);
        await host.pressStop();
        await host.abortTurn();
        const after = sent("after", MINUTE);

        dispatch.silent = true;
        const heldBack = host.relay(1, before);
        await settlement(host, heldBack);
        const shown = host.relay(2, after);
        await settlement(host, shown);
        expect([heldBack, shown].map(host.settled)).toEqual([["nak"], ["done"]]);
        expect(["before", "after"].map((words) => host.shown(words).length)).toEqual([0, 1]);
      })()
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

interface ReturningHost extends StoppedHost {
  readonly typed: readonly unknown[];
  abortTurn(): Promise<void>;
  beat(): Promise<void>;
  kill(): Promise<void>;
  pressStop(): Promise<() => readonly string[]>;
  startTurn(): Promise<void>;
  switchTo(next: ConfirmedJournal, reason: "new" | "resume"): Promise<void>;
}

type Return = "the process is killed" | "the session is left and opened again";
const RETURNS: Return[] = ["the process is killed", "the session is left and opened again"];

async function comeBack(
  way: Return,
  host: ReturningHost,
  label: string,
  between: () => void = () => undefined
): Promise<ReturningHost> {
  const left = host.journal();
  if (way === "the process is killed") {
    const dispatch = new RecordedDispatch(host.dispatch);
    const kept = left.reopened();
    await host.kill();
    between();
    return await bootRecordedHost(label, kept, { dispatch });
  }
  await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
  between();
  await host.switchTo(left.reopened(), "resume");
  return host;
}

function service(): RecordedDispatch {
  const dispatch = new RecordedDispatch();
  dispatch.oncePerMessage = true;
  return dispatch;
}

const reached = (host: ReturningHost): number =>
  typedRows(host.journal()).length + host.shown(WORDS).length;

async function staysAway(
  host: ReturningHost,
  raw: string,
  outcome: "stop-not-known" | "withdrawn"
): Promise<void> {
  const again = host.relay(1, raw, { delivered: 2 });
  await settlement(host, again);
  expect(reached(host)).toBe(0);
  expect(host.settled(again)).toEqual(["done"]);
  expect(recorded(host.journal())).toBe(outcome);
}

async function retryReachesOnce(host: ReturningHost, post = false): Promise<void> {
  const retry = host.relay(20, personMail({ attempt: 2, post }));
  await settlement(host, retry);
  expect(host.settled(retry)).toEqual(["done"]);
  expect(reached(host)).toBe(1);
}

async function stoppedInQueue(label: string, raw: string, store: "down" | "up", post = false) {
  const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch: service() });
  await host.startTurn();
  const { inbox } = await bringTo("queued by Oh My Pi", host, 1, raw, RECORDED_MESSAGE);
  if (store === "down") host.journal().fail(new Error("the journal's store did not answer"));
  const withdrawn = await host.pressStop();
  await host.abortTurn();
  if (store === "down") await leftOut(host, post);
  else {
    await settlement(host, inbox);
    await until(
      "the Stop to name the message",
      rowProbe(() => withdrawn().length > 0)
    );
    expect(recorded(host.journal())).toBe("withdrawn");
  }
  return { host, withdrawn };
}

const notice = (error: string, post = false) => ({
  ...toldNotKnown(RECORDED_MESSAGE, post),
  body: expect.objectContaining({ attempt: 1, error }),
});

describe("a message whose person was told of a Stop does not come back", () => {
  test.each(
    (["queued by Oh My Pi", "not yet handed to Oh My Pi"] as const).flatMap((place) =>
      RETURNS.map((way) => [place, way] as const)
    )
  )(
    "a message %s that was told as not known stays away after %s, and a Retry reaches the agent once",
    async (place, way) =>
      await inRow(async () => {
        const raw = personMail({ body: PICTURED });
        const label = `told-${place.length}-${way.length}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch: service() });
        await host.startTurn();
        const { letGo } = await bringTo(place, host, 1, raw, RECORDED_MESSAGE);
        host.journal().fail(new Error("the journal's store did not answer"));
        await host.pressStop();
        await host.abortTurn();
        await leftOut(host);

        const back = await comeBack(way, host, `${label}-back`, letGo);
        expect(recorded(back.journal())).toBeUndefined();
        await staysAway(back, raw, "stop-not-known");
        await retryReachesOnce(back);
        expect(host.dispatch.replies).toEqual([toldNotKnown()]);
        if (back !== host) expect(back.dispatch.replies).toEqual([]);
      })()
  );

  test.each(RETURNS)(
    "a direct post that was told as not known stays away after %s with no second accept, and a Retry reaches the agent once",
    async (way) =>
      await inRow(async () => {
        const raw = personMail({ post: true });
        const label = `told-post-${way.length}`;
        const { host } = await stoppedInQueue(label, raw, "down", true);
        const accepted = [`${RECORDED_MESSAGE}#1`];
        expect(host.dispatch.accepts).toEqual(accepted);

        const back = await comeBack(way, host, `${label}-back`);
        await staysAway(back, raw, "stop-not-known");
        expect(back.dispatch.accepts).toEqual(back === host ? accepted : []);
        await retryReachesOnce(back, true);
        expect(host.dispatch.replies).toEqual([toldNotKnown(RECORDED_MESSAGE, true)]);
        if (back !== host) expect(back.dispatch.replies).toEqual([]);
      })()
  );

  test.each([
    ["message", false],
    ["direct post", true],
  ] as const)(
    "a %s whose accept Dispatch refuses as withdrawn ends in the records, and the next start asks nothing",
    async (_kind, post) =>
      await inRow(async () => {
        const raw = personMail({ post });
        const dispatch = service();
        dispatch.refusesWithdrawn = true;
        dispatch.stores(raw);
        dispatch.takesStop([RECORDED_MESSAGE]);
        const label = `refused-withdrawn-${post}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
        await staysAway(host, raw, "withdrawn");
        expect(dispatch.accepts).toEqual([`${RECORDED_MESSAGE}#1`]);

        const back = await comeBack("the process is killed", host, `${label}-back`);
        await staysAway(back, raw, "withdrawn");
        expect(back.dispatch.accepts).toEqual([]);
        expect(back.dispatch.reads).toEqual([]);
        expect([...dispatch.replies, ...back.dispatch.replies]).toEqual([]);
        await retryReachesOnce(back, post);
      })()
  );

  test.each(RETURNS)(
    "a message that was told before Dispatch was asked to accept it stays away after %s, and a Retry reaches the agent once",
    async (way) =>
      await inRow(async () => {
        const raw = personMail();
        const label = `told-unaccepted-${way.length}`;
        const journal = new ConfirmedJournal();
        const host = await bootRecordedHost(label, journal, { dispatch: service() });
        await host.startTurn();
        journal.failReads(() => true);
        host.relay(1, raw);
        await until(
          "the message to wait for the records",
          rowProbe(() => journal.refusals() > 0)
        );
        await host.pressStop();
        await host.abortTurn();
        await leftOut(host);
        expect(host.dispatch.accepts).toEqual([]);

        const back = await comeBack(way, host, `${label}-back`, () => journal.failReads(undefined));
        await staysAway(back, raw, "stop-not-known");
        await retryReachesOnce(back);
      })()
  );

  test.each([
    ["waits", "ACCEPT_SUPERSEDED"],
    ["was accepted", "ACCEPT_ALREADY_ACCEPTED"],
  ] as const)(
    "a message that was told stays away while its Retry %s, for which Dispatch refuses it with %s",
    async (_retry, code) =>
      await inRow(async () => {
        const raw = personMail();
        const dispatch = service();
        dispatch.storesFailed(raw, STOP_NOT_SAVED);
        const later = personMail({ attempt: 2 });
        if (code === "ACCEPT_SUPERSEDED") dispatch.stores(later);
        else dispatch.storesAccepted(later);
        const host = await bootRecordedHost(`told-${code}`, new ConfirmedJournal(), { dispatch });

        await staysAway(host, raw, "stop-not-known");
        await retryReachesOnce(host);
      })()
  );

  test.each(STOP_NOTICES.map((text, index) => [index, text] as const))(
    "an attempt that failed with notice %i of a Stop stays away: %s",
    async (index, text) =>
      await inRow(async () => {
        const raw = personMail();
        const dispatch = service();
        dispatch.storesFailed(raw, text);
        const host = await bootRecordedHost(`told-text-${index}`, new ConfirmedJournal(), {
          dispatch,
        });
        await staysAway(host, raw, "stop-not-known");
        expect(dispatch.replies).toEqual([]);
      })()
  );

  test.each([
    ["failed for another reason", "the listener did not take the message", false],
    ["failed for another reason before its Retry", "superseded by a retry in another mode", true],
    ["was superseded and never told", undefined, true],
  ] as const)(
    "an attempt that %s still shows its card",
    async (_state, error, retried) =>
      await inRow(async () => {
        const raw = personMail();
        const dispatch = service();
        if (error === undefined) dispatch.stores(raw);
        else dispatch.storesFailed(raw, error);
        if (retried) dispatch.stores(personMail({ attempt: 2 }));
        const label = `untold-card-${error?.length ?? 0}`;
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch });
        const inbox = host.relay(1, raw);
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        expect(host.shown(WORDS)).toHaveLength(1);
        expect(typedRows(host.journal())).toEqual([]);
      })()
  );

  test(
    "a first delivery that Dispatch accepts asks Dispatch for nothing more",
    inRow(async () => {
      const dispatch = service();
      const host = await bootRecordedHost("told-first", new ConfirmedJournal(), { dispatch });
      const inbox = host.relay(1, personMail());
      await settlement(host, inbox);
      expect(typedRows(host.journal())).toHaveLength(1);
      expect(dispatch.accepts).toEqual([`${RECORDED_MESSAGE}#1`]);
      expect(dispatch.reads).toEqual([]);
    })
  );

  test.each(["whose attempt is on record", "whose accept is refused"] as const)(
    "a message %s waits while Dispatch does not say what its person was told",
    async (when) =>
      await inRow(async () => {
        const raw = personMail();
        const label = `told-silent-${when.length}`;
        let dispatch = service();
        let journal = new ConfirmedJournal();
        if (when === "whose attempt is on record") {
          const { host } = await stoppedInQueue(label, raw, "down");
          dispatch = new RecordedDispatch(host.dispatch);
          journal = host.journal().reopened();
          await host.kill();
        } else dispatch.storesFailed(raw, STOP_NOT_SAVED);
        dispatch.silent = true;

        const host = await bootRecordedHost(`${label}-back`, journal, { dispatch });
        const held = host.relay(1, raw, { delivered: 2 });
        await settlement(host, held);
        expect(reached(host)).toBe(0);
        expect(host.settled(held)).toEqual(["nak"]);
        expect(recorded(host.journal())).toBeUndefined();

        dispatch.silent = false;
        await staysAway(host, raw, "stop-not-known");
      })()
  );

  test(
    "a message that comes back waits as often as Dispatch answers neither its accept nor the read after it, and then shows once",
    inRow(async () => {
      const raw = personMail();
      const dispatch = service();
      const answer = dispatch.answer.bind(dispatch);
      dispatch.answer = (url, init) =>
        dispatch.silent && url.pathname.endsWith("/accept")
          ? Response.json({ code: "UNAVAILABLE", error: "no answer" }, { status: 503 })
          : answer(url, init);
      dispatch.silent = true;
      const host = await bootRecordedHost("told-no-answer", new ConfirmedJournal(), { dispatch });
      await onPassClock(async (clock) => {
        const relayed = async (delivered: number): Promise<readonly string[]> => {
          const inbox = host.relay(1, raw, { delivered });
          await clock.steppingUntil(
            `the end of delivery ${delivered}`,
            () => host.settled(inbox).length > 0,
            60_000,
            100
          );
          return host.settled(inbox);
        };
        for (const delivered of [2, 3, 4, 5]) {
          expect(await relayed(delivered)).toEqual(["nak"]);
          expect(reached(host)).toBe(0);
          expect(host.shown("message not shown")).toEqual([]);
        }

        dispatch.silent = false;
        expect(await relayed(6)).toEqual(["done"]);
        expect(reached(host)).toBe(1);
        expect(host.shown("message not shown")).toEqual([]);
      });
    })
  );

  test.each([
    ["whose attempt is on record", { status: 403, code: "FORBIDDEN" }],
    ["whose accept is refused", { status: 404, code: "MESSAGE_NOT_FOUND" }],
  ] as const)(
    "a message %s neither shows nor runs where Dispatch refuses to say what its person was told, and the agent hears so after the last try",
    async (when, refusal) =>
      await inRow(async () => {
        const raw = personMail();
        const label = `told-refused-${when.length}`;
        let dispatch = service();
        let journal = new ConfirmedJournal();
        if (when === "whose attempt is on record") {
          const { host } = await stoppedInQueue(label, raw, "down");
          dispatch = new RecordedDispatch(host.dispatch);
          journal = host.journal().reopened();
          await host.kill();
        } else dispatch.storesFailed(raw, STOP_NOT_SAVED);
        dispatch.refusesReads = refusal;

        const host = await bootRecordedHost(`${label}-back`, journal, { dispatch });
        for (const delivered of [2, 3]) {
          const held = host.relay(1, raw, { delivered });
          await settlement(host, held);
          expect(host.settled(held)).toEqual(["nak"]);
          expect(recorded(host.journal())).toBeUndefined();
        }
        const last = host.relay(1, raw, { delivered: 4 });
        await settlement(host, last);
        expect(host.settled(last)).toEqual(["done"]);
        expect(typedRows(host.journal())).toEqual([]);
        expect(host.shown("message not shown")).toHaveLength(1);
        expect(host.shown(WORDS)).toHaveLength(1);
        expect(recorded(host.journal())).toBe("failed");
      })()
  );

  test(
    "a message that was never shown counts as handled only once the notice of it is saved",
    inRow(async () => {
      const raw = personMail();
      const dispatch = service();
      dispatch.storesFailed(raw, STOP_NOT_SAVED);
      dispatch.refusesReads = { status: 404, code: "MESSAGE_NOT_FOUND" };
      const host = await bootRecordedHost("unsaved-notice", new ConfirmedJournal(), { dispatch });
      for (const delivered of [1, 2]) {
        const held = host.relay(1, raw, { delivered });
        await settlement(host, held);
        expect(host.settled(held)).toEqual(["nak"]);
      }
      const receipts = host.holdReceipts();
      const last = host.relay(1, raw, { delivered: 3 });
      await until(
        "Oh My Pi to take the notice",
        rowProbe(() => receipts.length > 0)
      );
      for (const delivered of [1, 2, 3]) {
        const copy = host.relay(2, raw, { delivered });
        await settlement(host, copy);
        expect(host.settled(copy)).toEqual(["nak"]);
      }
      expect(host.settled(last)).toEqual([]);
      expect(completionsIn(host.journal().rows)).toEqual([]);

      await receipts[0]?.record();
      receipts[0]?.resolve();
      await settlement(host, last);
      expect(host.settled(last)).toEqual(["done"]);
      expect(recorded(host.journal())).toBe("failed");
      const copy = host.relay(2, raw, { delivered: 4 });
      await settlement(host, copy);
      expect(host.settled(copy)).toEqual(["done"]);
      expect(host.shown("message not shown")).toHaveLength(1);
    })
  );

  test(
    "a Stop reaches a message while Dispatch is asked what its person was told",
    inRow(async () => {
      const raw = personMail({ body: PICTURED });
      const first = await bootRecordedHost("told-asking", new ConfirmedJournal(), {
        dispatch: service(),
      });
      const { letGo } = await bringTo(
        "not yet handed to Oh My Pi",
        first,
        1,
        raw,
        RECORDED_MESSAGE
      );
      const host = await comeBack("the process is killed", first, "told-asking-back", letGo);
      const asking = Promise.withResolvers<void>();
      host.dispatch.readsWaitFor = asking.promise;
      await host.startTurn();
      const inbox = host.relay(1, raw, { delivered: 2 });
      await until(
        "Dispatch to be asked",
        rowProbe(() => host.dispatch.reads.length > 0)
      );

      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the Stop to name the message",
        rowProbe(() => withdrawn().length > 0)
      );
      asking.resolve();
      await settlement(host, inbox);
      await settle();
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(recorded(host.journal())).toBe("withdrawn");
      expect(reached(host)).toBe(0);
    })
  );

  test(
    "the refusal of one message more than may wait waits out an outage with its delivery open",
    inRow(async () => {
      const most = AGENT_STREAM_LIMITS.withdrawnMessages;
      const mail = (index: number) => {
        const message = `55555555-5555-4555-8555-${String(index).padStart(12, "0")}`;
        return { message, raw: personMail({ message, event: `dispatch-send-${index}` }) };
      };
      const dispatch = service();
      const answer = dispatch.answer.bind(dispatch);
      let isDown = true;
      dispatch.answer = (url, init) =>
        isDown && url.pathname.endsWith("/reply")
          ? Response.json({ code: "UNAVAILABLE", error: "starting" }, { status: 503 })
          : answer(url, init);
      const host = await bootRecordedHost("refused-at-bound", new ConfirmedJournal(), { dispatch });
      await host.startTurn();
      await onPassClock(async (clock) => {
        for (let index = 1; index <= most; index += 1) host.relay(index, mail(index).raw);
        await clock.wait("Oh My Pi to queue as many as may wait", () => host.typed.length === most);

        const { message, raw } = mail(most + 1);
        const inbox = host.relay(most + 1, raw);
        await clock.steps(2 * MINUTE, 1_000);
        expect(host.settled(inbox)).toEqual([]);

        isDown = false;
        await clock.steppingUntil(
          "the refusal to be stored",
          () => host.settled(inbox).length > 0,
          2 * MINUTE,
          1_000
        );
        expect(host.settled(inbox)).toEqual(["done"]);
        const error = expect.stringContaining(`already holds ${most} pending Dispatch messages`);
        expect(dispatch.replies).toEqual([
          {
            path: `/api/v1/messages/${message}/reply`,
            body: expect.objectContaining({ attempt: 1, error }),
          },
        ]);
      });
    })
  );

  test(
    "a message that Dispatch shows as withdrawn stays away where the records lost that",
    inRow(async () => {
      const raw = personMail();
      const { host, withdrawn } = await stoppedInQueue("told-withdrawn", raw, "up");
      host.dispatch.takesStop(withdrawn());
      const dispatch = new RecordedDispatch(host.dispatch);
      const saved = host.journal().reopened().rows;
      await host.kill();

      const lost = new ConfirmedJournal(saved.filter((row) => withdrawnIn([row]).length === 0));
      const back = await bootRecordedHost("told-withdrawn-back", lost, { dispatch });
      expect(recorded(back.journal())).toBeUndefined();
      await staysAway(back, raw, "withdrawn");
      await retryReachesOnce(back);
    })
  );

  test(
    "a command whose start is on record gets no second answer after its person was told of a Stop",
    inRow(async () => {
      const raw = personMail({ body: "/review the plan" });
      const { host } = await stoppedInQueue("told-command", raw, "down");
      expect(host.dispatch.replies).toEqual([notice(STOP_NOT_SAVED_COMMAND)]);

      const back = await comeBack("the process is killed", host, "told-command-back");
      await staysAway(back, raw, "stop-not-known");
      expect(back.dispatch.replies).toEqual([]);
      expect(back.typed).toEqual([]);
    })
  );
});

describe("a withdrawal that was saved and never told is told at the next start", () => {
  const told = (host: ReturningHost) =>
    until(
      "the person to be told, and that to be saved",
      rowProbe(() => recorded(host.journal()) === "stop-not-known")
    );

  test.each(RETURNS)(
    "after %s, once, and the message stays away",
    async (way) =>
      await inRow(async () => {
        const raw = personMail();
        const label = `untold-start-${way.length}`;
        const { host } = await stoppedInQueue(label, raw, "up");
        expect(host.dispatch.replies).toEqual([]);

        const back = await comeBack(way, host, `${label}-back`);
        await told(back);
        expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED)]);
        await staysAway(back, raw, "stop-not-known");

        const third = await comeBack("the process is killed", back, `${label}-third`);
        await settle();
        expect(third.dispatch.reads).toEqual([]);
        expect(third.dispatch.replies).toEqual([]);
      })()
  );

  test(
    "at the comment that a direct post is",
    inRow(async () => {
      const raw = personMail({ post: true });
      const { host } = await stoppedInQueue("untold-post", raw, "up", true);
      const back = await comeBack("the process is killed", host, "untold-post-back");
      await told(back);
      expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED, true)]);
      await staysAway(back, raw, "stop-not-known");
    })
  );

  test(
    "with the words for a command, which goes as a new message",
    inRow(async () => {
      const raw = personMail({ body: "/review the plan" });
      const { host } = await stoppedInQueue("untold-command", raw, "up");
      const back = await comeBack("the process is killed", host, "untold-command-back");
      await told(back);
      expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED_COMMAND)]);
    })
  );

  test(
    "at a later heartbeat if Dispatch does not answer at the start",
    inRow(async () => {
      const { host } = await stoppedInQueue("untold-silent", personMail(), "up");
      const dispatch = new RecordedDispatch(host.dispatch);
      dispatch.silent = true;
      const kept = host.journal().reopened();
      await host.kill();
      const back = await bootRecordedHost("untold-silent-back", kept, { dispatch });
      await until(
        "Dispatch to be asked",
        rowProbe(() => dispatch.reads.length > 0)
      );
      await settle();
      expect(dispatch.replies).toEqual([]);

      dispatch.silent = false;
      await back.beat();
      await told(back);
      expect(dispatch.replies).toEqual([notice(STOP_NOT_SAVED)]);
    })
  );

  test(
    "and not where Dispatch shows the withdrawal",
    inRow(async () => {
      const { host, withdrawn } = await stoppedInQueue("untold-shown", personMail(), "up");
      host.dispatch.takesStop(withdrawn());
      const back = await comeBack("the process is killed", host, "untold-shown-back");
      await until(
        "Dispatch to be asked",
        rowProbe(() => back.dispatch.reads.length > 0)
      );
      await settle();
      expect(back.dispatch.replies).toEqual([]);
      expect(recorded(back.journal())).toBe("withdrawn");
    })
  );

  test(
    "and only saved where the person was told before the process ended",
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("untold-unsaved", journal, { dispatch: service() });
      await host.startTurn();
      await bringTo("queued by Oh My Pi", host, 1, personMail(), RECORDED_MESSAGE);
      journal.hold((row) => row.type === "custom");
      await host.pressStop();
      await host.abortTurn();
      await leftOut(host);
      journal.hold((row) => names(row, '"kind":"stop-not-known"'));
      await until(
        "the withdrawal to be saved",
        rowProbe(() => recorded(journal) === "withdrawn")
      );

      const back = await comeBack("the process is killed", host, "untold-unsaved-back");
      await told(back);
      expect(back.dispatch.replies).toEqual([]);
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
      const began = performance.now();
      await host.shutDown();
      expect(performance.now() - began).toBeLessThan(HOST_SHUTDOWN_HANDLER_MS);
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
    "a role left just before the process died still shows the posts stored before that, and none stored after it",
    inRow(async () => {
      const topic = "notifications.team.alerts";
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "ops-owner": [topic] });
      const now = Date.now();
      const claim = (role: string, at: number) =>
        earlierRow(
          "custom",
          {
            customType: "envoy-role-claim",
            data: { role, session_id: RECORDED_SESSION, client_instance_id: "earlier-process" },
          },
          at
        );
      const held = [
        ...history(),
        claim("ops-owner", now - 3 * HOUR),
        earlierRow("custom", {
          customType: "envoy-consumer-state",
          data: { session_id: RECORDED_SESSION, follows: { [topic]: now - 3 * HOUR } },
        }),
        claim("ops-second", now - HOUR),
      ];
      const host = await bootRecordedHost("left-role", new ConfirmedJournal(held), {
        followedAtListener: [RECORDED_AGENT, topic],
      });

      expect(host.registrations[0]?.topics).toContain(topic);
      const owed = host.relay(1, sessionMail("owed post", { topic }), {
        subject: topic,
        storedAt: now - 2 * HOUR,
      });
      await settlement(host, owed);
      expect(host.settled(owed)).toEqual(["done"]);
      expect(host.shown("words owed post")).toHaveLength(1);

      const late = host.relay(2, sessionMail("late post", { topic }), {
        subject: topic,
        storedAt: now - HOUR / 2,
      });
      await settlement(host, late);
      expect(host.settled(late)).toEqual(["done"]);
      expect(host.shown("words late post")).toHaveLength(0);
      await until("the role's topic to leave the listener's row", async () => {
        await host.beat();
        return !host.listed(topic);
      });
    })
  );

  test(
    "the posts an ended role's topic still owes show after a restart, also while a subagent follows a topic",
    inRow(async () => {
      const topic = "notifications.team.alerts";
      const childTopic = "notifications.team.child";
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "ops-owner": [topic] });
      const now = Date.now();
      const claim = (role: string, at: number) =>
        earlierRow(
          "custom",
          {
            customType: "envoy-role-claim",
            data: { role, session_id: RECORDED_SESSION, client_instance_id: "earlier-process" },
          },
          at
        );
      const held = [
        ...history(),
        claim("ops-owner", now - 3 * HOUR),
        earlierRow("custom", {
          customType: "envoy-consumer-state",
          data: { session_id: RECORDED_SESSION, follows: { [topic]: now - 3 * HOUR } },
        }),
        claim("ops-second", now - HOUR),
      ];
      const options = { followedAtListener: [RECORDED_AGENT, topic] };
      const left = await bootRecordedHost("ended-role", new ConfirmedJournal(held), options);
      await until(
        "the end of the role's topic to be saved",
        rowProbe(() =>
          positionsIn(left.journal().rows).some(
            ({ ended }) => typeof ended === "object" && ended !== null && topic in ended
          )
        )
      );
      const journal = left.journal().reopened();
      await left.kill();

      const host = await bootRecordedHost("ended-role-back", journal, options);
      await host.beat();
      await host.beat();
      expect(host.listed(topic)).toBe(true);

      const childMail: string[] = [];
      const relay = resolveSubagentTopicRelay(
        `/sessions/${RECORDED_SESSION}/Scout.jsonl`,
        "ses_child"
      );
      if (relay === undefined) throw new Error("the session has no relay for its subagents");
      await relay.subscribe(
        {
          topics: new Map(),
          open: () => true,
          deliver: ({ data }) => {
            childMail.push(data);
          },
        },
        [childTopic]
      );
      const receive = async (seq: number, label: string, subject: string, storedAt: number) => {
        const inbox = host.relay(seq, sessionMail(label, { topic: subject }), {
          subject,
          storedAt,
        });
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        return host.shown(`words ${label}`).length;
      };
      expect(await receive(1, "owed post", topic, now - 2 * HOUR)).toBe(1);
      expect(await receive(2, "late post", topic, now - HOUR / 2)).toBe(0);
      const personal = `notifications.dispatch.agent.PRIV.${RECORDED_SESSION}`;
      expect(await receive(3, "personal post", personal, now)).toBe(1);
      expect(await receive(4, "child post", childTopic, Date.now())).toBe(0);
      expect(childMail).toHaveLength(1);
    })
  );

  test.each([
    ["that confirms its entries", true],
    ["that confirms nothing", false],
  ] as const)(
    "on an Oh My Pi %s, one event that reaches two sessions of one process shows once in each, and its repeat to the first shows nothing",
    async (_host, confirms) =>
      await inRow(async () => {
        const topic = "notifications.github.acme.widgets.pull_request.7";
        const event = sessionMail("for both sessions", {
          source: "github",
          source_session: undefined,
          dedupe_key: "github.delivery-7",
          topic,
        });
        const first = new ConfirmedJournal(history());
        const host = await bootRecordedHost(`two-sessions-${confirms}`, first, { confirms });
        const receive = async (sequence: number): Promise<readonly string[]> => {
          await host.follow(topic);
          const inbox = host.relay(sequence, event, { subject: topic });
          await settlement(host, inbox);
          return host.settled(inbox);
        };
        expect(await receive(1)).toEqual(["done"]);
        expect(host.shown("words for both sessions")).toHaveLength(1);

        const second = new ConfirmedJournal([], "ses_second");
        await host.switchTo(second, "new");
        expect(await receive(2)).toEqual(["done"]);
        expect(host.shown("words for both sessions")).toHaveLength(2);

        const resumed = first.reopened(confirms ? "confirmed" : "all");
        await host.switchTo(resumed, "resume");
        expect(await receive(3)).toEqual(["done"]);
        expect(host.shown("words for both sessions")).toHaveLength(2);
      })()
  );

  test.each([
    ["that confirms its entries", true],
    ["that confirms nothing", false],
  ] as const)(
    "on an Oh My Pi %s, an event for a role's holder that also owns the issue shows once after a stop before its first copy had shown",
    async (_host, confirms) =>
      await inRow(async () => {
        const issue = "notifications.dispatch.issue.ACME.ACME-7.comment.created";
        const followedAtListener = [RECORDED_AGENT, issue];
        const event = sessionMail("for the holder", { dedupe_key: "dispatch-77" });
        const journal = new ConfirmedJournal(history());
        const stopped = await bootRecordedHost(`holder-stopped-${confirms}`, journal, {
          confirms,
          followedAtListener,
        });
        await stopped.startTurn();
        if (confirms) journal.hold((row) => row.type === "custom_message");
        stopped.relay(1, event);
        await settle();
        expect(stopped.shown("words for the holder")).toEqual([]);
        const kept = journal.reopened(confirms ? "confirmed" : "all");
        await stopped.kill();
        expect(kept.cards("words for the holder")).toEqual([]);

        const restarted = await bootRecordedHost(`holder-restarted-${confirms}`, kept, {
          confirms,
          followedAtListener,
        });
        const inboxes = [
          restarted.relay(2, event, { subject: issue }),
          restarted.relay(1, event, { delivered: 2 }),
        ];
        for (const inbox of inboxes) await settlement(restarted, inbox);
        expect(inboxes.map((inbox) => restarted.settled(inbox))).toEqual([["done"], ["done"]]);
        expect(restarted.shown("words for the holder")).toHaveLength(1);
      })()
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

describe("a topic that a role left and a subagent follows", () => {
  const TOPIC = "notifications.team.alerts";

  async function afterRole(label: string) {
    process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "ops-owner": [TOPIC] });
    const now = Date.now();
    const claim = (role: string, at: number) =>
      earlierRow(
        "custom",
        {
          customType: "envoy-role-claim",
          data: { role, session_id: RECORDED_SESSION, client_instance_id: "earlier-process" },
        },
        at
      );
    const held = [
      ...shownByEarlierBuild(sessionMail("history"), now - 2 * HOUR),
      claim("ops-owner", now - 3 * HOUR),
      earlierRow("custom", {
        customType: "envoy-consumer-state",
        data: { session_id: RECORDED_SESSION, follows: { [TOPIC]: now - 3 * HOUR } },
      }),
      claim("ops-second", now - HOUR),
    ];
    const host = await bootRecordedHost(label, new ConfirmedJournal(held), {
      followedAtListener: [RECORDED_AGENT, TOPIC],
    });
    await until(
      "the end of the role's topic to be saved",
      rowProbe(() =>
        positionsIn(host.journal().rows).some(
          ({ ended }) => typeof ended === "object" && ended !== null && TOPIC in ended
        )
      )
    );
    const relay = resolveSubagentTopicRelay(
      `/sessions/${RECORDED_SESSION}/Scout.jsonl`,
      "ses_child"
    );
    if (relay === undefined) throw new Error("the session has no relay for its subagents");
    const childMail: string[] = [];
    const child: SubagentTopicTarget = {
      topics: new Map(),
      open: () => true,
      deliver: ({ data }) => {
        childMail.push(data);
      },
    };
    await relay.subscribe(child, [TOPIC]);
    let sequence = 0;
    const shows = async (words: string, storedAt: number) => {
      sequence += 1;
      const inbox = host.relay(sequence, sessionMail(words, { topic: TOPIC }), {
        subject: TOPIC,
        storedAt,
      });
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      return {
        session: host.shown(`words ${words}`).length,
        subagent: childMail.filter((data) => data.includes(`words ${words}`)).length,
      };
    };
    return { host, now, relay, child, shows };
  }

  test(
    "brings the subagent each new post, and the session what the role was owed",
    inRow(async () => {
      const { now, shows } = await afterRole("shared-end");
      expect(await shows("owed post", now - 2 * HOUR)).toEqual({ session: 1, subagent: 0 });
      expect(await shows("new post", Date.now())).toEqual({ session: 0, subagent: 1 });
    })
  );

  test(
    "still brings the session what the role was owed once the subagent has left it",
    inRow(async () => {
      const { host, now, relay, child, shows } = await afterRole("shared-left");
      await relay.unsubscribe(child, [TOPIC]);
      expect(host.listed(TOPIC)).toBe(true);
      expect(await shows("owed post", now - 2 * HOUR)).toEqual({ session: 1, subagent: 0 });
    })
  );

  test(
    "brings the session each new post again once it follows the topic itself",
    inRow(async () => {
      const { host, shows } = await afterRole("shared-again");
      await shows("new post", Date.now());
      await host.beat();
      await host.beat();
      await host.follow(TOPIC);
      expect(await shows("later post", Date.now())).toEqual({ session: 1, subagent: 1 });
    })
  );
});

recordsConformance({
  name: "Oh My Pi entries on a stand-in journal",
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
          details: { envoyIdentity: identity },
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

for (const [name, line] of [
  ["a card", "card"],
  ["a person's words", "typed"],
] as const) {
  repeatLineConformance({
    name: `Oh My Pi, ${name}`,
    line,
    async create() {
      let journal = new ConfirmedJournal();
      const { sessionId, journalId } = journal;
      const binding = { sessionId, journalId };
      return {
        binding,
        async leave(identity, content, at) {
          const rows =
            line === "card"
              ? [
                  earlierRow(
                    "custom_message",
                    {
                      customType: ENVOY_MESSAGE,
                      content,
                      display: true,
                      details: { envoyIdentity: identity },
                    },
                    at
                  ),
                ]
              : [
                  earlierRow(
                    "custom",
                    {
                      customType: HOST_RECORD_ENTRY,
                      data: {
                        records: [
                          hostRecord(binding, "initialization", BEGUN, at),
                          hostRecord(
                            binding,
                            "acceptance-attempt",
                            { identity, acceptedAt: at },
                            at
                          ),
                        ],
                      },
                    },
                    at
                  ),
                  earlierRow(
                    "message",
                    {
                      message: {
                        role: "user",
                        content: [{ type: "text", text: "Where is the dashboard?" }],
                        tag: identity.person?.id,
                        timestamp: at,
                      },
                    },
                    at
                  ),
                ];
          journal = new ConfirmedJournal(rows, sessionId, journalId);
        },
        open() {
          const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
          const host = {
            appendEntryConfirmed,
            sendMessageConfirmed: () => {
              throw new Error("the store sends no message");
            },
          } as unknown as RecordHost;
          const manager = {
            ...confirming,
            getEntries: () => [...journal.rows],
            getLeafId: () => journal.branch().at(-1)?.id ?? null,
            getSessionId: () => sessionId,
          } as unknown as SessionContext["sessionManager"];
          const { store } = createEntryRecords(host, manager);
          if (store.capability !== "confirmed")
            throw new Error("the stand-in host confirms nothing");
          return store;
        },
      };
    },
  });
}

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

type RecordedTestHost = Awaited<ReturnType<typeof bootRecordedHost>>;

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
