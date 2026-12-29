import { afterEach, expect, test } from "bun:test";
import { decideDelivery, type HandledIdentity } from "@legion/envoy-client/host/identity";
import { savedFollows } from "@legion/envoy-client/host/saved-follows";
import { HANDLED_ATTEMPT_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import {
  ConfirmedJournal,
  confirmCalls,
  earlierRow,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  untoldOutage,
} from "../test/confirmed-host";
import type { RecordHost } from "./host-records";
import { REPLAY_STATE_ENTRY } from "./missed-messages";
import { createRecordRuntime, type RecordRuntime } from "./record-runtime";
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

function runtimeOver(journal: ConfirmedJournal, confirms = true): RecordRuntime {
  const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
  const sendMessageConfirmed = () => {
    throw new Error("these records send no message");
  };
  const manager = {
    ...(confirms && confirming),
    getEntries: () => [...journal.rows],
    getLeafId: () => journal.rows.at(-1)?.id ?? null,
    getSessionId: () => journal.sessionId,
  } as unknown as SessionContext["sessionManager"];
  const appendEntry = (customType: string, data: unknown) =>
    void journal.append("custom", { customType, data });
  const host = confirms ? { appendEntryConfirmed, sendMessageConfirmed } : { appendEntry };
  const runtime = createRecordRuntime({
    host: host as unknown as RecordHost,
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
          content: "envoy:\n  from: alice\n  id: event-card\n  message: Where is the dashboard?",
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

const BUILDS = {
  "a build that confirms": async (journal: ConfirmedJournal) => {
    const runtime = runtimeOver(journal);
    expect((await runtime.open()).kind).toBe("found");
    return runtime;
  },
  "a build that confirms nothing": async (journal: ConfirmedJournal) => {
    const runtime = runtimeOver(journal, false);
    expect((await runtime.open()).kind).toBe("found");
    return runtime;
  },
  "a build that confirms, after one that did not": async (journal: ConfirmedJournal) => {
    expect((await runtimeOver(journal, false).open()).kind).toBe("found");
    const runtime = runtimeOver(journal.reopened("all"));
    expect((await runtime.open()).kind).toBe("found");
    return runtime;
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
    for (const [build, upgrade] of Object.entries(BUILDS)) {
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
        const label = `${build}, ${hours} hours`;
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
    for (const upgrade of Object.values(BUILDS)) {
      const at = Date.now() - HOUR;
      const runtime = await upgrade(leftByAnOlderPlugin(order, at));
      const edited_at = new Date(when === "before" ? at - 1_000 : at + 1_000).toISOString();
      const corrected = { ...post(2), person: { ...post(2).person, edited_at } };
      expect(await fateOf(runtime, corrected)).toBe(fate);
    }
  }
);

test("a build that confirms keeps the follows that changed on one that did not", async () => {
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
  const older = await BUILDS["a build that confirms nothing"](journal);
  expect(await topicsOf(older)).toEqual(["notifications.team.alpha"]);
  await older.saveFollows({ topics: ["notifications.team.beta"] });
  expect(await topicsOf(older)).toEqual(["notifications.team.beta"]);

  const confirming = await BUILDS["a build that confirms"](journal.reopened("all"));
  expect(await topicsOf(confirming)).toEqual(["notifications.team.beta"]);

  journal.append("custom", {
    customType: REPLAY_STATE_ENTRY,
    data: { topics: ["notifications.team.gamma"] },
  });
  const afterRollback = await BUILDS["a build that confirms"](journal.reopened("all"));
  expect(await topicsOf(afterRollback)).toEqual(["notifications.team.gamma"]);
});
