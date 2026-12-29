import { expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { createDeliveryCoordinator } from "./record-delivery";
import type { ConfirmedOutcome } from "./records";
import { BINDING, deterministicStore, EFFECT, immediate, PERSON, T0 } from "./records-test-fixtures";

const shown: ConfirmedOutcome = { kind: "conversation", shown: true, effect: { ...EFFECT, seenAt: T0 } };
const RETRY = { ...PERSON, eventId: "event-b", person: { ...PERSON.person, attempt: 2 } };
const later = (n: number) => ({ sessionId: BINDING.sessionId, source: "github", eventId: `later-${n}` });

test.each([
  ["CONTROL no Retry", false],
  ["a Retry of the waiting question", true],
])("ZZ %s: three later messages show while an answer waits", async (_, retried) => {
  const c = createDeliveryCoordinator({ records: deterministicStore(false).open(), now: () => T0 });
  const answer = Promise.withResolvers<ConfirmedOutcome>();
  const showed: string[] = [];
  c.deliver({
    binding: BINDING,
    identity: PERSON,
    effect: () => ({ admitted: Promise.resolve(), effect: answer.promise }),
  });
  await turn();
  if (retried) {
    c.deliver({ binding: BINDING, identity: RETRY, effect: () => { showed.push("retry"); return immediate(shown); } });
  }
  for (const n of [1, 2, 3]) {
    c.deliver({ binding: BINDING, identity: later(n), effect: () => { showed.push(`later-${n}`); return immediate(shown); } });
  }
  for (let i = 0; i < 200; i++) await turn();
  const whileWaiting = [...showed];
  answer.resolve(shown);
  for (let i = 0; i < 50; i++) await turn();
  console.log("while waiting", whileWaiting, "after", showed);
  expect(whileWaiting).toEqual(["later-1", "later-2", "later-3"]);
});
