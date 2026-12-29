import { afterEach, expect, test } from "bun:test";
import { decideDelivery, type HandledIdentity } from "@legion/envoy-client/host/identity";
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
import { createRecordRuntime, type RecordRuntime } from "./record-runtime";
import { STOP_WITHDRAWN_ENTRY } from "./stop-withdrawn";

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

function runtimeOver(journal: ConfirmedJournal): RecordRuntime {
  const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
  const sendMessageConfirmed = () => {
    throw new Error("these records send no message");
  };
  const manager = {
    ...confirming,
    getEntries: () => [...journal.rows],
    getLeafId: () => journal.rows.at(-1)?.id ?? null,
    getSessionId: () => journal.sessionId,
  } as unknown as SessionContext["sessionManager"];
  const runtime = createRecordRuntime({
    host: { appendEntryConfirmed, sendMessageConfirmed } as unknown as RecordHost,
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
