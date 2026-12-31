import { isRope } from "bun:jsc";
import { expect, test } from "bun:test";
import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts";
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

test("T16 projects every known identity field and copies strings in ended subagent mail", () => {
  const backing = Buffer.alloc(128 * 1024, 120).toString();
  const eventId = backing.slice(5, 517);
  expect(isRope(eventId)).toBe(true);
  const person = {
    attempt: 2,
    direct: true,
    edited_at: "2026-06-01T02:03:04Z",
    id: eventId,
    mode: "aside",
    resource: "comment",
    target: "session-1",
  } as const;
  const ended = {
    dedupeKey: "key-2",
    eventId,
    person,
    publicationDigest: "pub",
    sender: "viewer",
    sessionId: "child-1",
    sessionMail: false,
    silent: true,
    source: "envoy",
    sourceEventId: "source-event-2",
    wordsDigest: "words",
  } as const;
  const identity = { eventId: "event-1", sessionId: "session-1", source: "envoy" };

  const facts = storedFacts(
    card({
      envoyIdentity: {
        ...identity,
        endedSubagentMessages: [
          { ...ended, payload: { text: "discard" }, person: { ...person, text: "discard" } },
        ],
        payload: { text: "discard" },
      },
    })
  );
  const stored = facts.details?.envoyIdentity;
  if (typeof stored !== "object" || stored === null || !("endedSubagentMessages" in stored)) {
    throw new Error("endedSubagentMessages was dropped");
  }
  const member = (stored.endedSubagentMessages as (typeof ended)[])[0];
  expect(member?.eventId).toBeDefined();
  expect(isRope(member?.eventId)).toBe(false);
  expect(isRope(member?.person.id)).toBe(false);
  expect(stored).toEqual({ ...identity, endedSubagentMessages: [ended] });
});

test("T16 a malformed ended subagent message drops only that message, not the stored identity", () => {
  const identity = { eventId: "event-1", sessionId: "session-1", source: "envoy" };
  const ended = { eventId: "event-2", sessionId: "child-1", source: "envoy" };
  const facts = storedFacts(
    card({ envoyIdentity: { ...identity, endedSubagentMessages: [{ eventId: 7 }, ended] } })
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

test("a skill prompt's facts cut its words, its name and its arguments where the live view cuts a part", () => {
  const long = "w".repeat(100_000);
  const cut = capAgentStreamText(long, AGENT_STREAM_LIMITS.partChars);
  const { prompt } = skillPrompt({ prompt: long }).details ?? {};
  expect(prompt).toBe(cut);
  expect(isRope(prompt ?? "")).toBe(false);
  expect(skillPrompt({ args: long, name: long }).details).toEqual({ args: cut, name: cut });
  expect(skillPrompt({ prompt: "/skill:review now" }).details).toEqual({
    prompt: "/skill:review now",
  });
});
