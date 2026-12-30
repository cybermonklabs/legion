import { expect, test } from "bun:test";
import { storedFacts } from "./read-once";

const card = (details: Record<string, unknown>) => ({
  content: "card body",
  customType: "envoy-message",
  details,
  role: "custom",
});

test("an Envoy card's facts keep only the identity fields a reader keys on", () => {
  const identity = { eventId: "event-1", sessionId: "session-1", source: "envoy" };
  const facts = storedFacts(
    card({
      args: "a",
      dedupe_key: "key-1",
      dispatchMessageId: "dm-1",
      envoyCard: "card-1",
      envoyIdentity: identity,
      event_id: "event-1",
      handOver: "idle",
      localNotice: true,
      name: "skill",
      prompt: "/skill:skill a",
    })
  );

  expect(facts.details).toEqual({
    dedupe_key: "key-1",
    dispatchMessageId: "dm-1",
    envoyIdentity: identity,
    event_id: "event-1",
    localNotice: true,
  });
  expect(facts.cardKey).toBe("card-1");
});

test("an Envoy card's facts drop identity values no reader can use, and keep that a notice mark was there", () => {
  const facts = storedFacts(
    card({ dedupe_key: "", dispatchMessageId: "dm-2", event_id: 7, localNotice: "yes" })
  );

  expect(facts.details).toEqual({ dispatchMessageId: "dm-2", localNotice: false });
  expect(facts.cardKey).toBe("dm-2");
});

test("a cached identity drops unused fields at both levels without changing delivery keys", () => {
  const person = {
    id: "message-1",
    target: "session:session-1",
    resource: "message",
    mode: "steer",
    attempt: 2,
  };
  const identity = { eventId: "event-1", sessionId: "session-1", source: "dispatch", person };

  const facts = storedFacts(
    card({
      envoyIdentity: {
        ...identity,
        person: { ...person, originalBody: "nested data to discard" },
        payload: { text: "top-level data to discard" },
      },
    })
  );
  expect(facts.details?.envoyIdentity).toEqual(identity);
});

test("a cached identity keeps the ended subagent mail a notice card names, with the same fields dropped from each", () => {
  const ended = { eventId: "event-2", sessionId: "child-1", source: "envoy", dedupeKey: "key-2" };
  const identity = { eventId: "event-1", sessionId: "session-1", source: "envoy" };

  const facts = storedFacts(
    card({
      envoyIdentity: {
        ...identity,
        endedSubagentMessages: [{ ...ended, payload: { text: "data to discard" } }],
      },
    })
  );
  expect(facts.details?.envoyIdentity).toEqual({ ...identity, endedSubagentMessages: [ended] });
});

const skillPrompt = (details: Record<string, unknown>) =>
  storedFacts({ content: "skill body", customType: "skill-prompt", details, role: "custom" });

test("a skill prompt's facts keep its submitted words when it has them, and its name and arguments only when not", () => {
  const facts = skillPrompt({
    args: "a".repeat(4096),
    bodyRichText: [{ text: "x".repeat(4096), type: "text" }],
    dispatchMessageId: "dm-3",
    event_id: "event-3",
    lineCount: 40,
    name: "review",
    path: "/skills/review/SKILL.md",
    prompt: "/skill:review now",
  });

  expect(facts.details).toEqual({ prompt: "/skill:review now" });
  expect(facts.cardKey).toBeUndefined();
  expect(skillPrompt({ args: "now", name: "review", prompt: "" }).details).toEqual({
    args: "now",
    name: "review",
  });
  expect(skillPrompt({ args: "now", lineCount: 1 }).details).toEqual({});
});
