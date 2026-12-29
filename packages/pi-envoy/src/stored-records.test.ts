import { describe, expect, mock, test } from "bun:test";
import {
  decideDelivery,
  digestOfWords,
  type HandledIdentity,
  heldAs,
  repeats,
} from "@legion/envoy-client/host/identity";
import { savedFollows } from "@legion/envoy-client/host/saved-follows";
import { handledMessages } from "@legion/pi-shared/dispatch-user-turn";
import type { HostEntry, SessionContext } from "@legion/pi-shared/pi-types";
import { untoldIn } from "@legion/pi-shared/stop-told";
import { CompactedSessionHost } from "@legion/pi-shared/test/compacted-session";
import { hostSessionHistoryErrorMock } from "@legion/pi-shared/test/host-registry";
import { storedState } from "@legion/pi-shared/test/session-reducers";
import {
  ConfirmedJournal,
  confirmCalls,
  earlierRow,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  untoldOutage,
} from "../test/confirmed-host";
import { completionsIn } from "../test/stored-records";
import { recalledBy } from "./entry-fold";
import type { RecordHost } from "./host-records";
import { ENVOY_MESSAGE } from "./missed-messages";
import { createRecordRuntime, type RecordRuntime } from "./record-runtime";
import { recordsReducer, shownMessages } from "./stored-records";

mock.module(
  "@oh-my-pi/pi-coding-agent/session/session-history-error",
  () => hostSessionHistoryErrorMock
);

const HOUR = 60 * 60_000;
const OTHER_MESSAGE = "55555555-5555-4555-8555-555555555555";
const TOPIC = "notifications.github.acme.widgets.pr.7";

const attemptOf = (
  attempt: number,
  id = RECORDED_MESSAGE,
  mode: "aside" | "steer" = "steer"
): HandledIdentity => ({
  sessionId: RECORDED_SESSION,
  source: "dispatch",
  eventId: `dispatch-send-${id}-${attempt}`,
  dedupeKey: `agent.${RECORDED_SESSION}.${id}:${mode}`,
  person: { resource: "message", id, target: `session:${RECORDED_SESSION}`, mode, attempt },
});

const WEBHOOK: HandledIdentity = {
  sessionId: RECORDED_SESSION,
  source: "github",
  eventId: "evt-first",
  sourceEventId: "delivery-7",
  dedupeKey: "github.delivery-7",
  publicationDigest: "digest-first",
};

const cardOf = (identity: HandledIdentity) => ({
  customType: ENVOY_MESSAGE,
  content: `envoy:\n  id: ${identity.eventId}`,
  display: true,
  details: { envoyIdentity: identity },
});

const lineOf = (id: string) => ({
  message: { role: "user", content: [{ type: "text", text: "Where is it?" }], tag: id },
});

const later = () => ({ message: { role: "user", content: [{ type: "text", text: "Later." }] } });

function recordsOver(journal: ConfirmedJournal, listing: object = {}): RecordRuntime {
  const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
  return createRecordRuntime({
    host: {
      appendEntry: () => {
        throw new Error("a confirming host saved a record without its confirmation");
      },
      appendEntryConfirmed,
      sendMessageConfirmed: () => {
        throw new Error("these rows send no message through the host");
      },
    } as unknown as RecordHost,
    manager: {
      getEntries: () => [...journal.rows],
      getLeafId: () => journal.branch().at(-1)?.id ?? null,
      getSessionId: () => journal.sessionId,
      ...listing,
      ...confirming,
    } as unknown as SessionContext["sessionManager"],
    log: () => undefined,
    outage: untoldOutage(),
  });
}

async function using<T>(
  records: RecordRuntime,
  use: (records: RecordRuntime) => Promise<T>
): Promise<T> {
  try {
    return await use(records);
  } finally {
    records.close();
  }
}

/** The session as Oh My Pi opens it once it is compacted now, with nothing kept but one message. */
function compacted(journal: ConfirmedJournal, cut = journal.append("message", later()).id) {
  const host = new CompactedSessionHost();
  host.registration.registerSessionReducer(recordsReducer);
  const { sessionManager } = host.resume(
    journal.sessionId,
    journal.rows as unknown as HostEntry[],
    cut
  );
  return {
    manager: sessionManager,
    records: recordsOver(journal, sessionManager),
    loads: () => host.olderReads.length,
  };
}

const shownAgo = (identity: HandledIdentity, ageMs: number) =>
  earlierRow("custom_message", cardOf(identity), Date.now() - ageMs);

async function handledBefore(identity: HandledIdentity, ageMs = HOUR): Promise<ConfirmedJournal> {
  const journal = new ConfirmedJournal([shownAgo(identity, ageMs)]);
  await using(recordsOver(journal), async (records) =>
    records.complete(identity, await records.written(identity))
  );
  return journal;
}

/** What a start and then one more message load and show. */
async function startThenDeliver(journal: ConfirmedJournal, next: HandledIdentity) {
  const { records, loads } = compacted(journal);
  return await using(records, async () => {
    const opened = await records.open();
    const atStart = loads();
    const shown: (string | undefined)[] = [];
    await records.deliver({
      identity: next,
      effect: () => {
        shown.push(next.eventId);
        const { id } = journal.append("custom_message", cardOf(next));
        const saved = journal.confirm(journal.reference(journal.binding(), id));
        return { admitted: Promise.resolve(), effect: saved.then(() => records.written(next)) };
      },
    }).effect;
    return { opened: opened.kind, atStart, loads: loads(), shown };
  });
}

const LOADS_NOTHING = { opened: "found", atStart: 0, loads: 0 } as const;
const LOADS_ONCE = { opened: "found", atStart: 0, loads: 1 } as const;

describe("a session opened from its newest compaction", () => {
  test("starts and shows a new message without its older entries", async () => {
    const next = attemptOf(1, OTHER_MESSAGE);
    expect(await startThenDeliver(await handledBefore(attemptOf(1)), next)).toEqual({
      ...LOADS_NOTHING,
      shown: [next.eventId],
    });
  });

  test.each([
    { age: "within 72 hours", ageMs: 71 * HOUR, shows: "nothing", shown: [] },
    { age: "after 72 hours", ageMs: 73 * HOUR, shows: "it", shown: [attemptOf(2).eventId] },
  ])(
    "loads its older entries once for a Retry $age of a message from before the compaction, and shows $shows",
    async ({ ageMs, shown }) => {
      const journal = await handledBefore(attemptOf(1), ageMs);
      expect(await startThenDeliver(journal, attemptOf(2))).toEqual({
        ...LOADS_ONCE,
        shown: [...shown],
      });
    }
  );

  test.each([
    [
      "a webhook that comes again, with a new id and a new publication",
      { ...WEBHOOK, eventId: "evt-again", publicationDigest: "digest-again" },
    ],
    [
      "a copy that a new holder of the role was handed, with a new key",
      { ...WEBHOOK, dedupeKey: "envoy.role.taken.7", publicationDigest: "digest-taken" },
    ],
    [
      "a copy that has the publication alone in common",
      { ...WEBHOOK, eventId: "evt-other", dedupeKey: "envoy.other" },
    ],
  ])("loads once for %s, and shows nothing", async (_, copy) => {
    expect(await startThenDeliver(await handledBefore(WEBHOOK), copy)).toEqual({
      ...LOADS_ONCE,
      shown: [],
    });
  });

  test("loads once for a message whose card was written without a record, and shows nothing", async () => {
    const journal = new ConfirmedJournal([shownAgo(WEBHOOK, HOUR)]);
    await using(recordsOver(journal), async (records) => records.begin());
    expect(await startThenDeliver(journal, WEBHOOK)).toEqual({ ...LOADS_ONCE, shown: [] });
  });

  test("loads once for a message whose line was written after the compaction and whose record a kill took, and shows nothing", async () => {
    const journal = new ConfirmedJournal();
    await using(recordsOver(journal), async (records) =>
      records.save("acceptance-attempt", { identity: attemptOf(1), acceptedAt: 1_000 })
    );
    const { records, loads } = compacted(journal);
    await using(records, async () => {
      journal.append("message", lineOf(RECORDED_MESSAGE));
      expect((await records.open()).kind).toBe("found");
      expect(records.acceptedAt(`${RECORDED_MESSAGE}#1`)).toBe(1_000);
      expect(loads()).toBe(0);
      const outcome = await records.deliver({
        identity: attemptOf(1),
        effect: () => {
          throw new Error("the message was shown again");
        },
      }).effect;
      expect(outcome.kind).toBe("conversation");
      expect(loads()).toBe(1);
    });
  });

  test("knows at its start what it followed, what Dispatch was not told and since when a line is missing, and loads nothing", async () => {
    const journal = new ConfirmedJournal();
    const withdrawn = attemptOf(1);
    const unknown = attemptOf(1, OTHER_MESSAGE);
    await using(recordsOver(journal), async (records) => {
      await records.saveFollows({ topics: [TOPIC, "notifications.role.old"] });
      records.savePosition({
        resume: { stream_id: "stream-1", seq: 41 },
        follows: { [TOPIC]: 1_000, "notifications.role.old": 900 },
        ended: { "notifications.role.old": 2_000 },
        drain: {
          passed: 40,
          owed: [{ seq: 41, subject: TOPIC, stored_at: "2026-12-29T00:00:00Z" }],
        },
      });
      await records.saveFollows({ topics: [TOPIC], unfollowed: ["notifications.role.old"] });
      await records.save("acceptance-attempt", { identity: unknown, acceptedAt: 1_000 });
      await records.complete(withdrawn, { kind: "withdrawn", shown: false, reason: "a Stop" });
      await records.complete(unknown, {
        kind: "stop-not-known",
        shown: false,
        answer: {
          kind: "dispatch-answer",
          resource: "message",
          id: OTHER_MESSAGE,
          attempt: 1,
          confirmedAt: 1,
        },
      });
    });
    const whole = await using(recordsOver(journal), (records) => records.view());

    const { records, loads } = compacted(journal);
    await using(records, async () => {
      await records.open();
      const view = await records.view();
      expect(savedFollows(view)).toEqual(savedFollows(whole));
      expect(untoldIn(view, Date.now()).map(({ identity }) => identity)).toEqual([withdrawn]);
      expect(view.initialization).toEqual(whole.initialization);
      expect(records.acceptedAt(`${OTHER_MESSAGE}#1`)).toBe(1_000);

      await records.confirmLateRows();
      const isLate = () => JSON.stringify(journal.rows).includes('"kind":"display-confirmed"');
      expect(isLate()).toBe(false);
      journal.append("message", lineOf(OTHER_MESSAGE));
      await records.confirmLateRows();
      expect(isLate()).toBe(true);
      expect(loads()).toBe(0);
    });
  });

  test("tells the lines of Dispatch's messages from others, and loads nothing", async () => {
    const [open, ended, unknown, later] = ["open", "ended", "unknown", "later"];
    const journal = new ConfirmedJournal();
    const accept = (records: RecordRuntime, id: string) =>
      records.save("acceptance-attempt", { identity: attemptOf(1, id), acceptedAt: 1 });
    await using(recordsOver(journal), async (records) => {
      for (const id of [open, ended, unknown]) await accept(records, id);
      await records.complete(attemptOf(1, ended), {
        kind: "withdrawn",
        shown: false,
        reason: "a Stop",
      });
      await records.complete(attemptOf(1, unknown), {
        kind: "stop-not-known",
        shown: false,
        answer: {
          kind: "dispatch-answer",
          resource: "message",
          id: unknown,
          attempt: 1,
          confirmedAt: 1,
        },
      });
    });
    const { manager, records, loads } = compacted(journal);
    await using(records, async () => {
      await records.open();
      expect([...shownMessages(manager)]).toEqual([]);
      await accept(records, later);
      for (const id of [open, unknown, later, "a tag of another plugin"]) {
        journal.append("message", lineOf(id));
      }
      expect([...shownMessages(manager)].toSorted()).toEqual([later, open, unknown].toSorted());
      expect(loads()).toBe(0);
    });
    expect([...handledMessages(journal.rows)].toSorted()).toEqual(
      [later, open, unknown].toSorted()
    );
  });

  test("reads nothing that the session followed from which this one was copied, and loads nothing, also after its own records began", async () => {
    const source = new ConfirmedJournal();
    await using(recordsOver(source), (records) => records.saveFollows({ topics: [TOPIC] }));
    const copy = new ConfirmedJournal(source.rows, "ses_copied");
    const followed = async () => {
      const { records, loads } = compacted(copy);
      return await using(records, async () => {
        const opened = await records.open();
        const { state } = savedFollows(await records.view());
        return { opened: opened.kind, topics: state?.topics, loads: loads() };
      });
    };

    expect(await followed()).toEqual({ opened: "found", topics: undefined, loads: 0 });
    await using(recordsOver(copy), (records) => records.saveFollows({ topics: ["own"] }));
    expect(await followed()).toEqual({ opened: "found", topics: ["own"], loads: 0 });
  });

  test("tells a loss once", async () => {
    const gap = { key: { stream_id: "stream-1", sequence: 9 }, message: "Mail was lost." };
    const journal = new ConfirmedJournal();
    const content = "Mail was lost.";
    const told: HandledIdentity = {
      sessionId: RECORDED_SESSION,
      source: "envoy",
      sessionMail: true,
      sender: "envoy",
      wordsDigest: digestOfWords(content),
      eventId: "gap-9",
    };
    await using(recordsOver(journal), async (records) => {
      journal.append("custom_message", cardOf(told));
      const row = await records.written(told);
      if (row.kind !== "conversation" || !("effect" in row)) throw new Error("no saved row");
      await records.save("gap", {
        gapId: JSON.stringify([gap.key.stream_id, gap.key.sequence]),
        effect: row.effect,
        detail: content,
      });
    });
    const { records, loads } = compacted(journal);
    await using(records, async () => {
      await records.open();
      expect(loads()).toBe(0);
      await records.gap(gap as unknown as Parameters<RecordRuntime["gap"]>[0]);
      expect(loads()).toBe(1);
      expect(journal.cards("Mail was lost.")).toEqual([]);
    });
  });
});

/** A journal of messages that end in every way, with copies, Retries and kills between them, and a cut somewhere in it. */
async function journalByChance(seed: number) {
  let state = seed;
  const chance = (limit: number): number => {
    state = (Math.imul(state, 1_664_525) + 1_013_904_223) >>> 0;
    return Math.floor((state / 2 ** 32) * limit);
  };
  const posts = Array.from({ length: 6 }, (_, at) => `post-${at}`);
  const anyMessage = (): HandledIdentity => {
    if (chance(2) === 0) {
      const mode = chance(2) === 0 ? "aside" : "steer";
      return attemptOf(1 + chance(3), posts[chance(posts.length)], mode);
    }
    const delivery = `delivery-${chance(6)}`;
    return {
      ...WEBHOOK,
      sourceEventId: delivery,
      dedupeKey: `github.${delivery}`,
      eventId: `evt-${chance(12)}`,
      publicationDigest: `digest-${chance(12)}`,
    };
  };
  const journal = new ConfirmedJournal();
  await using(recordsOver(journal), async (records) => {
    await records.begin();
    for (let step = 0; step < 24; step += 1) {
      const identity = anyMessage();
      const { person } = identity;
      if (person !== undefined && chance(2) === 0) {
        await records.save("acceptance-attempt", { identity, acceptedAt: step });
      }
      const end = chance(6);
      if (end === 0) continue;
      if (end === 1 && person !== undefined) journal.append("message", lineOf(person.id));
      if (end === 2) journal.append("custom_message", cardOf(identity));
      if (end === 3) {
        journal.append("custom_message", cardOf(identity));
        await records.complete(identity, await records.written(identity));
      }
      if (end >= 4) {
        const kind = end === 4 ? "withdrawn" : "failed";
        await records.complete(identity, { kind, shown: false, reason: "by chance" });
      }
    }
  });
  const cut = journal.rows[1 + chance(journal.rows.length - 1)]?.id;
  return { journal, cut, probes: Array.from({ length: 12 }, anyMessage) };
}

test.each(Array.from({ length: 16 }, (_, seed) => seed + 1))(
  "answers about any message as the whole journal does, in the journal of seed %d",
  async (seed) => {
    const { journal, cut, probes } = await journalByChance(seed);
    const now = Date.now();
    const answer = (records: RecordRuntime, identity: HandledIdentity) =>
      using(records, async () => {
        const decided = decideDelivery(await records.view(identity), identity, undefined, now);
        const shown = await records.shown(identity);
        return {
          decided: decided.kind,
          by: "completion" in decided ? decided.completion?.id : undefined,
          line:
            shown?.kind === "conversation" && "effect" in shown
              ? shown.effect.row.location
              : undefined,
        };
      });

    for (const identity of probes) {
      expect(await answer(compacted(journal, cut).records, identity)).toEqual(
        await answer(recordsOver(journal), identity)
      );
    }
  }
);

const ids = (rows: readonly { readonly id: string }[]) => new Set(rows.map(({ id }) => id));

describe("what a compaction stores of the records", () => {
  test("two messages that repeat each other share a name that it stores", () => {
    const values = [undefined, "a", "b"] as const;
    const persons = [undefined, attemptOf(1).person, attemptOf(2).person, attemptOf(1, "c").person];
    const every = values.flatMap((eventId) =>
      values.flatMap((dedupeKey) =>
        values.flatMap((publicationDigest) =>
          persons.map(
            (person): HandledIdentity => ({
              sessionId: RECORDED_SESSION,
              source: "dispatch",
              ...(eventId === undefined ? {} : { eventId }),
              ...(dedupeKey === undefined ? {} : { dedupeKey }),
              ...(publicationDigest === undefined ? {} : { publicationDigest }),
              ...(person === undefined ? {} : { person }),
            })
          )
        )
      )
    );
    let repeated = 0;
    for (const first of every) {
      const names = new Set(recalledBy(first));
      for (const second of every) {
        if (!repeats(heldAs(first, 0), second, 1)) continue;
        repeated += 1;
        expect(recalledBy(second).some((name) => names.has(name))).toBe(true);
      }
    }
    expect(repeated).toBeGreaterThan(1_000);
  });

  test("is the same whether one compaction or three wrote it", async () => {
    const journal = new ConfirmedJournal();
    const cuts: string[] = [];
    await using(recordsOver(journal), async (records) => {
      for (let round = 0; round < 3; round += 1) {
        const open = attemptOf(1, `open-${round}`);
        const taken = attemptOf(1, `taken-${round}`);
        await records.saveFollows({ topics: [`topic-${round}`, TOPIC] });
        records.savePosition({
          follows: { [TOPIC]: round },
          resume: { stream_id: "s", seq: round },
        });
        for (const identity of [open, taken]) {
          await records.save("acceptance-attempt", { identity, acceptedAt: round });
        }
        journal.append("custom_message", cardOf(taken));
        await records.complete(taken, await records.written(taken));
        await records.complete(attemptOf(1, `back-${round}`), {
          kind: "withdrawn",
          shown: false,
          reason: "a Stop",
        });
        cuts.push(journal.append("message", later()).id);
      }
    });
    const entries = journal.rows as unknown as HostEntry[];
    const stored = (cut: string, base?: ReturnType<typeof storedState>) =>
      storedState(recordsReducer, entries, ids(journal.rows), cut, Date.now(), base);
    const [first, second, third] = cuts as [string, string, string];
    expect(stored(third, stored(second, stored(first)))).toEqual(stored(third));
  });

  test.each([
    { mail: "a day of", messages: 160 * 24 },
    { mail: "as many as half fill the filter from", messages: 4_259 },
    { mail: "five days of", messages: 5 * 160 * 24 },
  ])(
    "takes at most 20 KB of a compaction's record after $mail the busiest session's mail",
    async ({ messages }) => {
      const journal = new ConfirmedJournal();
      await using(recordsOver(journal), async (records) => {
        const topics = Array.from({ length: 40 }, (_, at) => `${TOPIC}${at}.reviews`);
        await records.saveFollows({ topics });
        records.savePosition({
          resume: { stream_id: "stream-1", seq: 9_000_000 },
          follows: Object.fromEntries(topics.map((topic, at) => [topic, 1_767_000_000_000 + at])),
          drain: {
            passed: 8_999_900,
            owed: topics.map((subject, at) => ({
              seq: 9_000_000 + at,
              subject,
              stored_at: new Date(1_767_000_000_000 + at * 977).toISOString(),
            })),
          },
        });
        for (let at = 0; at < 10; at += 1) {
          const open = attemptOf(1, crypto.randomUUID());
          const back = attemptOf(1, crypto.randomUUID());
          await records.save("acceptance-attempt", { identity: open, acceptedAt: Date.now() });
          await records.complete(back, { kind: "withdrawn", shown: false, reason: "a Stop" });
        }
      });
      for (let at = 0; at < messages; at += 1) {
        const key = crypto.randomUUID();
        journal.append(
          "custom_message",
          cardOf({
            ...WEBHOOK,
            eventId: crypto.randomUUID(),
            dedupeKey: `github.${key}`,
            sourceEventId: key,
          })
        );
      }
      const cut = journal.append("message", later()).id;
      const { state } = storedState(
        recordsReducer,
        journal.rows as unknown as HostEntry[],
        ids(journal.rows),
        cut,
        Date.now()
      );
      const bytes = Buffer.from(Bun.zstdCompressSync(JSON.stringify(state))).toString(
        "base64"
      ).length;
      console.log(`the stored state of ${messages} messages: ${bytes} bytes`);
      expect(bytes).toBeLessThan(20_000);
      expect(completionsIn(journal.rows)).toHaveLength(10);
    }
  );
});
