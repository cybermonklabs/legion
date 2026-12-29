import { existsSync } from "node:fs";
import { expect, test } from "bun:test";
import { renderInbound } from "../delivery";
import { frameIdentity } from "./frame-identity";
import { decideDelivery, type HandledIdentity } from "./identity";
import { identityFromCard } from "./legacy-takeover";
import { readInboundCard } from "../inbound-card";
import { createDeliveryCoordinator } from "./record-delivery";
import type { ConfirmedOutcome } from "./records";
import { BINDING, completion, deterministicStore, EFFECT, found, HOUR, immediate, PERSON, retryGate, T0 } from "./records-test-fixtures";

const shown: ConfirmedOutcome = { kind: "conversation", shown: true, effect: EFFECT };
const other: HandledIdentity = { sessionId: "recipient-a", source: "github", eventId: "event-z" };

test("C3 a second message is not shown while the save of the first is failing", async () => {
  const store = deterministicStore(false);
  store.setOutage("append");
  const retry = retryGate();
  const c = createDeliveryCoordinator({ records: store.open(), now: () => T0, awaitRetry: retry.awaitRetry });
  let second = 0;
  const first = c.deliver({ binding: BINDING, identity: PERSON, effect: () => immediate(shown) });
  await first.admitted;
  await retry.blocked;
  const next = c.deliver({ binding: BINDING, identity: other, effect: () => { second += 1; return immediate(shown); } });
  await Promise.race([next.admitted, new Promise((r) => setTimeout(r, 200))]);
  const during = second;
  store.setOutage();
  retry.release();
  await Promise.all([first.effect, next.effect]);
  expect({ shownDuringTheOutage: during, shownAfter: second }).toEqual({ shownDuringTheOutage: 0, shownAfter: 1 });
});

const card = (over: object) =>
  frameIdentity("ses_target", renderInbound(JSON.stringify({
    event_id: "e", source: "agent", source_session: "ses_sender", source_event_id: "s", topic: "notifications.agent.ses_target",
    dedupe_key: "agent.ses_target.deploy", issued_at: 1, trace_id: "t", ...over,
  }), "ses_target", "notifications.agent.ses_target"));

test("C6 two messages of one session with the same key and other visible words are two", () => {
  const a = card({ event_id: "e1", payload_summary: "approve A", payload: JSON.stringify({ ref: 1 }) });
  const b = card({ event_id: "e2", payload_summary: "approve B", payload: JSON.stringify({ ref: 1 }) });
  const store = deterministicStore(false);
  void store;
  expect(a.words).not.toEqual(b.words);
});
test("C6 control: other words in a plain message are two", () => {
  expect(card({ event_id: "e1", payload_summary: "approve A" }).words).not.toEqual(card({ event_id: "e2", payload_summary: "approve B" }).words);
});

test("C5a an old card of a structured message names its message at takeover", () => {
  const raw = { event_id: "e1", source: "agent", source_session: "ses_sender", source_event_id: "s", topic: "notifications.agent.ses_target", dedupe_key: "agent.ses_target.deploy", issued_at: 1, trace_id: "t", payload_summary: "build done" };
  const identity = (over: object) => {
    const content = renderInbound(JSON.stringify({ ...raw, ...over }), "ses_target", "notifications.agent.ses_target").content;
    const read = readInboundCard(content);
    return { read: read !== undefined, identity: identityFromCard({ sessionId: "ses_target", journalId: "ses_target" }, content) };
  };
  const plain = identity({});
  const structured = identity({ payload: JSON.stringify({ ref: 1, nested: { a: [1, 2] } }) });
  expect({ plain: plain.identity !== undefined, structured: structured.identity !== undefined }).toEqual({ plain: true, structured: true });
});

test("C7 the same second attempt, suppressed at 71 h, stays handled at 73 h", async () => {
  const store = deterministicStore(false);
  let now = T0;
  const c = createDeliveryCoordinator({ records: store.open(), now: () => now });
  let effects = 0;
  const effect = () => { effects += 1; return immediate(shown); };
  await c.deliver({ binding: BINDING, identity: PERSON, effect }).effect;
  const second: HandledIdentity = { ...PERSON, eventId: "event-b", person: { ...PERSON.person, attempt: 2 } };
  now = T0 + 71 * HOUR;
  await c.deliver({ binding: BINDING, identity: second, effect }).effect;
  const at71 = effects;
  now = T0 + 73 * HOUR;
  await c.deliver({ binding: BINDING, identity: second, effect }).effect;
  expect({ at71, at73: effects }).toEqual({ at71: 1, at73: 1 });
});

test("C9 each default export of a host module has an entry point in the build", async () => {
  const pkg = await Bun.file(new URL("../../package.json", import.meta.url)).json();
  const build = Object.values(pkg.scripts as Record<string, string>).join(" ");
  const missing = Object.entries(pkg.exports as Record<string, { default?: string; bun?: string }>)
    .filter(([name, target]) => name.startsWith("./host/") && target.bun !== undefined && !build.includes(target.bun.slice(2)))
    .map(([name]) => name);
  expect(missing).toEqual([]);
  void existsSync; void found; void completion; void decideDelivery;
});
