import { afterEach, expect, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import { frameIdentity } from "@legion/envoy-client/host/frame-identity";
import { decideDelivery, type HandledIdentity } from "@legion/envoy-client/host/identity";
import type { RecordRuntime } from "@legion/envoy-client/host/record-runtime";
import { savedFollows } from "@legion/envoy-client/host/saved-follows";
import { HANDLED_ATTEMPT_ENTRY, HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import {
  ConfirmedJournal,
  earlierRow,
  personMail,
  RECORDED_AGENT,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  sessionMail,
  untoldOutage,
} from "../test/confirmed-host";
import { shownByEarlierBuild } from "../test/recorded-rows";
import { CONSUMER_STATE_ENTRY, REPLAY_STATE_ENTRY } from "./missed-messages";
import { createEntryRuntime } from "./record-runtime";
import { STOP_WITHDRAWN_ENTRY } from "./stop-withdrawn";
import { MESSAGE_TAKEN_ENTRY } from "./untaken-messages";

const HOUR = 60 * 60_000;
const typedWords = {
  role: "user",
  content: [{ type: "text", text: "Where is the dashboard?" }],
  tag: RECORDED_MESSAGE,
};

const open: RecordRuntime[] = [];
afterEach(() => {
  for (const runtime of open.splice(0)) runtime.close();
});

type SessionHeader = ReturnType<NonNullable<SessionContext["sessionManager"]["getHeader"]>>;

function runtimeOver(journal: ConfirmedJournal, header: SessionHeader = null): RecordRuntime {
  const manager = {
    ensureOnDisk: async () => undefined,
    flushSyncThenConfirm: () => journal.save(),
    getEntries: () => [...journal.rows],
    getHeader: () => header,
    getLeafId: () => journal.rows.at(-1)?.id ?? null,
    getSessionId: () => journal.sessionId,
  } as unknown as SessionContext["sessionManager"];
  const runtime = createEntryRuntime({
    host: {
      appendEntry: (customType, data) => void journal.append("custom", { customType, data }),
    },
    manager,
    log: () => undefined,
    outage: untoldOutage(),
  });
  open.push(runtime);
  return runtime;
}

const post = (attempt: number) => ({
  sessionId: RECORDED_SESSION,
  source: "dispatch",
  eventId: `event-${attempt}`,
  dedupeKey: `agent.${RECORDED_SESSION}.${RECORDED_MESSAGE}:steer`,
  person: {
    resource: "message",
    id: RECORDED_MESSAGE,
    target: `session:${RECORDED_SESSION}`,
    mode: "steer",
    attempt,
  } as const,
});

const decision = async (runtime: RecordRuntime, next: HandledIdentity) =>
  decideDelivery(await runtime.view(), next, undefined, Date.now()).kind;

const acceptedByAnOlderPlugin = (at: number) =>
  earlierRow(
    "custom",
    { customType: HANDLED_ATTEMPT_ENTRY, data: { message_id: RECORDED_MESSAGE, attempt: 1 } },
    at
  );

test("a message that a Stop withdrew under an older plugin stays away after the upgrade, and its Retry shows", async () => {
  const runtime = runtimeOver(
    new ConfirmedJournal([
      acceptedByAnOlderPlugin(Date.now() - HOUR),
      earlierRow("custom", {
        customType: STOP_WITHDRAWN_ENTRY,
        data: { messageIds: [RECORDED_MESSAGE] },
      }),
      earlierRow("message", { message: { role: "user", content: "Other words." } }),
    ])
  );
  expect((await runtime.open()).kind).toBe("found");
  expect(await decision(runtime, post(1))).toBe("handled");
  expect(await decision(runtime, post(2))).toBe("unseen");
});

test.each([
  [71, "handled"],
  [73, "unseen"],
] as const)(
  "a Retry %d hours after an older plugin showed the message is %s right after the upgrade",
  async (hours, kind) => {
    const shownAt = Date.now() - hours * HOUR;
    const runtime = runtimeOver(
      new ConfirmedJournal([
        acceptedByAnOlderPlugin(shownAt),
        earlierRow("message", { message: typedWords }, shownAt),
      ])
    );
    expect((await runtime.open()).kind).toBe("found");
    expect(await decision(runtime, post(1))).toBe("handled");
    expect(await decision(runtime, post(2))).toBe(kind);
  }
);

test("a message that an older plugin took after a rollback is taken over at the second upgrade", async () => {
  const journal = new ConfirmedJournal([
    earlierRow("custom", {
      customType: STOP_WITHDRAWN_ENTRY,
      data: { messageIds: ["55555555-5555-4555-8555-555555555555"] },
    }),
    earlierRow("message", { message: { role: "user", content: "Other words." } }),
  ]);
  const upgraded = runtimeOver(journal);
  expect((await upgraded.open()).kind).toBe("found");
  expect(await decision(upgraded, post(1))).toBe("unseen");

  journal.append("custom", {
    customType: HANDLED_ATTEMPT_ENTRY,
    data: { message_id: RECORDED_MESSAGE, attempt: 1 },
  });
  journal.append("message", { message: typedWords });
  const upgradedAgain = runtimeOver(journal.reopened("all"));
  expect((await upgradedAgain.open()).kind).toBe("found");
  expect(await decision(upgradedAgain, post(1))).toBe("handled");
});

test("a message told as not known that Oh My Pi wrote after all hides its Retry", async () => {
  const journal = new ConfirmedJournal();
  const runtime = runtimeOver(journal);
  await runtime.begin();
  const { person } = post(1);
  await runtime.save("acceptance-attempt", { identity: post(1), acceptedAt: Date.now() });
  await runtime.complete(post(1), {
    kind: "stop-not-known",
    shown: false,
    answer: { kind: "dispatch-answer", ...person, confirmedAt: Date.now() },
  });
  await runtime.confirmLateRows();
  expect(await decision(runtime, post(2))).toBe("unseen");

  journal.append("message", { message: typedWords });
  await runtime.confirmLateRows();
  expect(await decision(runtime, post(2))).toBe("handled");
});

type Left = "1" | "2" | "line" | "card" | "stop" | "take";
type Fate = "shows" | "hidden" | "told";

function leftByAnOlderPlugin(order: string, at: number): ConfirmedJournal {
  const custom = (customType: string, data: object) =>
    earlierRow("custom", { customType, data }, at);
  const note = (attempt: number) =>
    custom(HANDLED_ATTEMPT_ENTRY, { message_id: RECORDED_MESSAGE, attempt });
  const rows = {
    "1": () => note(1),
    "2": () => note(2),
    line: () => earlierRow("message", { message: typedWords }, at),
    card: () =>
      earlierRow(
        "custom_message",
        {
          customType: "envoy-message",
          content: renderInbound(personMail(), RECORDED_SESSION, RECORDED_AGENT).content,
          display: true,
          details: { event_id: "event-card", dedupe_key: post(1).dedupeKey },
        },
        at
      ),
    stop: () => custom(STOP_WITHDRAWN_ENTRY, { messageIds: [RECORDED_MESSAGE] }),
    take: () =>
      custom(MESSAGE_TAKEN_ENTRY, { session_id: RECORDED_SESSION, message_id: RECORDED_MESSAGE }),
  };
  return new ConfirmedJournal(order.split(" ").map((left) => rows[left as Left]()));
}

const upgraded = async (
  journal: ConfirmedJournal,
  header?: SessionHeader
): Promise<RecordRuntime> => {
  const runtime = runtimeOver(journal, header);
  expect((await runtime.open()).kind).toBe("found");
  return runtime;
};

const STARTS = {
  "the first start": upgraded,
  "the next start": async (journal: ConfirmedJournal) => {
    await upgraded(journal);
    return await upgraded(journal.reopened("all"));
  },
};

const fateOf = async (runtime: RecordRuntime, next: HandledIdentity): Promise<Fate> => {
  const decided = decideDelivery(await runtime.view(), next, undefined, Date.now());
  if (decided.kind !== "handled") return "shows";
  const isTold = decided.forNow === true && decided.completion?.outcome.kind === "legacy-unknown";
  return isTold ? "told" : "hidden";
};

test.each<readonly [order: string, soon: readonly [Fate, Fate], late: readonly [Fate, Fate]]>([
  ["1", ["shows", "shows"], ["shows", "shows"]],
  ["2", ["shows", "shows"], ["shows", "shows"]],
  ["1 2", ["shows", "shows"], ["shows", "shows"]],
  ["2 1", ["shows", "shows"], ["shows", "shows"]],
  ["1 line", ["hidden", "told"], ["hidden", "shows"]],
  ["line 1", ["hidden", "told"], ["hidden", "shows"]],
  ["2 line", ["told", "hidden"], ["shows", "hidden"]],
  ["line 2", ["hidden", "told"], ["hidden", "shows"]],
  ["1 line 2", ["hidden", "told"], ["hidden", "shows"]],
  ["1 2 line", ["hidden", "told"], ["hidden", "shows"]],
  ["line 1 2", ["hidden", "told"], ["hidden", "shows"]],
  ["2 1 line", ["told", "hidden"], ["shows", "hidden"]],
  ["2 line 1", ["told", "hidden"], ["shows", "hidden"]],
  ["line 2 1", ["hidden", "told"], ["hidden", "shows"]],
  ["1 card", ["hidden", "told"], ["hidden", "shows"]],
  ["1 card 2", ["hidden", "told"], ["hidden", "shows"]],
  ["1 line 2 card", ["hidden", "hidden"], ["hidden", "hidden"]],
  ["1 card 2 line", ["hidden", "hidden"], ["hidden", "hidden"]],
  ["1 2 card line", ["hidden", "hidden"], ["hidden", "hidden"]],
  ["1 stop", ["hidden", "shows"], ["hidden", "shows"]],
  ["1 stop 2", ["hidden", "shows"], ["hidden", "shows"]],
  ["1 stop 2 line", ["hidden", "hidden"], ["hidden", "hidden"]],
  ["1 2 stop", ["hidden", "hidden"], ["hidden", "hidden"]],
  ["1 take", ["hidden", "shows"], ["hidden", "shows"]],
  ["1 take 2", ["hidden", "shows"], ["hidden", "shows"]],
])(
  "after an older plugin left %j of a message, its first attempt and its Retry are %j within 72 hours and %j after them",
  async (order, soon, late) => {
    const expected: Record<string, readonly Fate[]> = {};
    const seen: Record<string, readonly Fate[]> = {};
    for (const [start, upgrade] of Object.entries(STARTS)) {
      for (const [hours, [first, retry]] of [
        [1, soon],
        [73, late],
      ] as const) {
        const journal = leftByAnOlderPlugin(order, Date.now() - hours * HOUR);
        const runtime = await upgrade(journal);
        const { person, dedupeKey } = post(2);
        const mode = "aside";
        const otherMode = {
          ...post(2),
          dedupeKey: dedupeKey.replace("steer", mode),
          person: { ...person, mode },
        } as const;
        const label = `${start}, ${hours} hours`;
        expected[label] = [first, retry, retry];
        seen[label] = await Promise.all(
          [post(1), post(2), otherMode].map((next) => fateOf(runtime, next))
        );
      }
    }
    expect(seen).toEqual(expected);
  }
);

test.each([
  ["1 line", "after", "shows"],
  ["1 line 2", "after", "shows"],
  ["1 2 line", "before", "shows"],
  ["1 2 stop", "before", "hidden"],
  ["1 2 stop", "after", "shows"],
  ["1 stop 2", "after", "shows"],
] as const)(
  "after an older plugin left %j, a Retry whose words were corrected %s that is %s",
  async (order, when, fate) => {
    for (const upgrade of Object.values(STARTS)) {
      const at = Date.now() - HOUR;
      const runtime = await upgrade(leftByAnOlderPlugin(order, at));
      const edited_at = new Date(when === "before" ? at - 1_000 : at + 1_000).toISOString();
      const corrected = { ...post(2), person: { ...post(2).person, edited_at } };
      expect(await fateOf(runtime, corrected)).toBe(fate);
    }
  }
);

test("an empty topic in an earlier plugin's follows is left out", async () => {
  const older = (id: string) =>
    earlierRow("custom", {
      customType: REPLAY_STATE_ENTRY,
      data: { topics: ["", `notifications.team.${id}`], unfollowed: [""] },
    });
  const journal = new ConfirmedJournal([
    acceptedByAnOlderPlugin(Date.now() - HOUR),
    earlierRow("message", { message: typedWords }),
    older("alpha"),
    older("beta"),
  ]);
  const runtime = await upgraded(journal);
  expect(savedFollows(await runtime.view()).state?.topics).toEqual(["notifications.team.beta"]);
});

test("a start keeps the follows that changed since the upgrade, and takes those that changed after a rollback", async () => {
  const journal = new ConfirmedJournal([
    acceptedByAnOlderPlugin(Date.now() - HOUR),
    earlierRow("message", { message: typedWords }),
    earlierRow("custom", {
      customType: REPLAY_STATE_ENTRY,
      data: { topics: ["notifications.team.alpha"] },
    }),
  ]);
  const topicsOf = async (runtime: RecordRuntime) =>
    savedFollows(await runtime.view()).state?.topics;
  const first = await upgraded(journal);
  expect(await topicsOf(first)).toEqual(["notifications.team.alpha"]);
  await first.saveFollows({
    topics: ["notifications.team.beta"],
    unfollowed: ["notifications.team.alpha"],
  });
  expect(await topicsOf(first)).toEqual(["notifications.team.beta"]);

  const next = await upgraded(journal.reopened("all"));
  expect(await topicsOf(next)).toEqual(["notifications.team.beta"]);

  const fork = await upgraded(new ConfirmedJournal(journal.reopened().rows, "ses_fork"));
  expect(savedFollows(await fork.view())).toMatchObject({
    state: { topics: ["notifications.team.beta"], unfollowed: ["notifications.team.alpha"] },
    position: undefined,
  });
  expect((await fork.view()).completions).toEqual([]);
  expect((await fork.view()).attempts.size).toBe(0);
  expect(fork.binding.sessionId).toBe("ses_fork");
  expect(await topicsOf(next)).toEqual(["notifications.team.beta"]);

  journal.append("custom", {
    customType: REPLAY_STATE_ENTRY,
    data: { topics: ["notifications.team.gamma"] },
  });
  const afterRollback = await upgraded(journal.reopened("all"));
  expect(await topicsOf(afterRollback)).toEqual(["notifications.team.gamma"]);
  const forkAfterRollback = await upgraded(
    new ConfirmedJournal(journal.reopened("all").rows, "ses_rollback_fork")
  );
  expect(await topicsOf(forkAfterRollback)).toEqual(["notifications.team.gamma"]);
});

test("a fork of a conversation begun on this build inherits its latest follows and shown cards, and no other record", async () => {
  const journal = new ConfirmedJournal();
  const first = await upgraded(journal);
  await first.saveFollows({ topics: ["notifications.team.alpha"] });
  await first.saveFollows({
    topics: ["notifications.team.beta"],
    unfollowed: ["notifications.team.alpha"],
  });
  await first.save("relay-position", { consumer: "parent-consumer", sequence: 42 });
  await first.complete(post(1), { kind: "passed-over", shown: false, reason: "only the parent" });
  const mail = sessionMail("parent-only-card", {
    source: "github",
    source_session: undefined,
    source_event_id: "parent-only-source-event",
    dedupe_key: "github.parent-only-source-event",
  });
  journal.append("custom_message", {
    customType: "envoy-message",
    content: renderInbound(mail, RECORDED_SESSION).content,
  });
  await journal.save();

  const forkJournal = new ConfirmedJournal(journal.reopened().rows, "ses_new_fork");
  const fork = await upgraded(forkJournal);
  const view = await fork.view();
  expect(savedFollows(view)).toMatchObject({
    state: { topics: ["notifications.team.beta"], unfollowed: ["notifications.team.alpha"] },
    position: undefined,
  });
  expect(view.completions.map(({ identity }) => identity.eventId)).toEqual([
    "evt-parent-only-card",
  ]);
  expect(view.attempts.size).toBe(0);
  expect(await decision(first, post(1))).toBe("handled");
  const own = frameIdentity("ses_new_fork", renderInbound(mail, "ses_new_fork"), {
    streamID: "fork-stream",
    streamSeq: 1,
  });
  const shown: string[] = [];
  const content = renderInbound(mail, "ses_new_fork").content;
  await fork.deliver({
    identity: own,
    effect: () => {
      shown.push(content);
      forkJournal.append("custom_message", {
        customType: "envoy-message",
        content,
        details: { envoyIdentity: own },
      });
      return { admitted: Promise.resolve(), effect: fork.written(own) };
    },
  }).effect;
  expect(shown).toEqual([]);
});

test("a topic that was ended stays ended in a fork, where the record of its follow stands twice", async () => {
  const journal = new ConfirmedJournal();
  const first = await upgraded(journal);
  await first.saveFollows({ topics: ["notifications.team.alpha"] });
  const follow = journal.rows.find(({ customType }) => customType === HOST_RECORD_ENTRY);
  await first.saveFollows({ topics: [], unfollowed: ["notifications.team.alpha"] });
  journal.append("custom", { customType: HOST_RECORD_ENTRY, data: follow?.data });

  const fork = await upgraded(new ConfirmedJournal(journal.reopened("all").rows, "ses_fork"));
  expect(savedFollows(await fork.view()).state).toEqual({
    topics: [],
    unfollowed: ["notifications.team.alpha"],
  });
});

test("a fork imports a legacy take and line that name that fork", async () => {
  const parent = new ConfirmedJournal();
  const original = await upgraded(parent);
  await original.saveFollows({ topics: ["notifications.team.alpha"] });
  const fork = new ConfirmedJournal(parent.reopened().rows, "ses_fork");
  fork.append("custom", {
    customType: HANDLED_ATTEMPT_ENTRY,
    data: { message_id: RECORDED_MESSAGE, attempt: 1 },
  });
  fork.append("custom", {
    customType: MESSAGE_TAKEN_ENTRY,
    data: { message_id: RECORDED_MESSAGE, session_id: "ses_fork" },
  });
  fork.append("message", { message: typedWords });
  const current = await upgraded(fork);
  const own = {
    ...post(1),
    sessionId: "ses_fork",
    dedupeKey: `agent.ses_fork.${RECORDED_MESSAGE}:steer`,
    person: { ...post(1).person, target: "session:ses_fork" },
  };
  expect(await decision(current, own)).toBe("handled");
  expect((await current.view()).completions.length).toBeGreaterThan(0);
});

test.each([
  ["that a later entry names the parent's", true],
  ["that no later entry names the parent's", false],
])(
  "a fork of a conversation that only an older plugin wrote takes over its own attempt and none %s",
  async (_, isNamed) => {
    const own = "55555555-5555-4555-8555-555555555555";
    const parent = new ConfirmedJournal([
      acceptedByAnOlderPlugin(Date.now() - HOUR),
      earlierRow("message", { message: typedWords }),
      ...(isNamed
        ? [
            earlierRow("custom", {
              customType: CONSUMER_STATE_ENTRY,
              data: { session_id: RECORDED_SESSION },
            }),
          ]
        : []),
    ]);
    expect(await decision(await upgraded(parent.reopened("all")), post(1))).toBe("handled");

    const fork = new ConfirmedJournal(parent.reopened("all").rows, "ses_fork");
    const header = { parentSession: RECORDED_SESSION, timestamp: new Date().toISOString() };
    fork.append("custom", {
      customType: HANDLED_ATTEMPT_ENTRY,
      data: { message_id: own, attempt: 1 },
    });
    fork.append("message", { message: { ...typedWords, tag: own } });
    const view = await (await upgraded(fork, header)).view();
    const handled = [...view.completions, ...[...view.attempts.values()].map((row) => row.payload)];
    expect(new Set(handled.map(({ identity }) => identity.person?.id))).toEqual(new Set([own]));
  }
);

test.each(["github", "slack"])(
  "an older %s card hides the same source event under another envelope id",
  async (source) => {
    const raw = sessionMail("legacy-hook", {
      event_id: "first-envelope",
      source,
      source_session: undefined,
      source_event_id: "source-event",
      dedupe_key: `${source}.source-event`,
    });
    const runtime = await upgraded(
      new ConfirmedJournal(shownByEarlierBuild(raw, Date.now() - HOUR))
    );
    const copy = {
      sessionId: RECORDED_SESSION,
      source,
      sourceEventId: "source-event",
      dedupeKey: `${source}.source-event`,
      eventId: "second-envelope",
    };
    expect(await decision(runtime, copy)).toBe("handled");
    expect(
      await decision(runtime, {
        ...copy,
        eventId: "third-envelope",
        sourceEventId: "another-event",
        dedupeKey: `${source}.another-event`,
      })
    ).toBe("unseen");
  }
);

test("an agent's chosen key cannot attribute its card to a person's attempt at a second upgrade", async () => {
  const journal = new ConfirmedJournal([acceptedByAnOlderPlugin(Date.now() - HOUR)]);
  await upgraded(journal);
  const cards = shownByEarlierBuild(
    sessionMail("forged-person", { dedupe_key: post(1).dedupeKey }),
    Date.now()
  );
  journal.rows.push(...cards);
  journal.append("custom", {
    customType: REPLAY_STATE_ENTRY,
    data: { topics: [] },
  });
  const afterRollback = await upgraded(journal.reopened("all"));
  expect(await decision(afterRollback, post(1))).toBe("unseen");
  expect(await decision(afterRollback, post(2))).toBe("unseen");
});
