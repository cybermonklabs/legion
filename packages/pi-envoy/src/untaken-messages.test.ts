import { expect, test } from "bun:test";
import { messageKey } from "@legion/pi-shared/context-request";
import { HANDLED_ATTEMPT_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import {
  MESSAGE_TAKEN_ENTRY,
  messageTaken,
  NO_TAKES,
  newInputMessages,
  sessionTakes,
} from "./untaken-messages";

// Messages as Oh My Pi writes them and hands them to a `context` handler: the session's task, its
// reply, a typed turn whose tag names the Dispatch message it delivered, a card whose details name
// one, a `pi.sendUserMessage` turn, which names none, and a later reply.
const ask = { role: "user", content: [{ type: "text", text: "Fix the bug." }], timestamp: 1 };
const reply = {
  role: "assistant",
  content: [{ type: "text", text: "Fixed." }],
  stopReason: "stop",
  timestamp: 2,
};
const typed = {
  role: "user",
  content: [{ type: "text", text: "Also check the docs." }],
  tag: "m-typed",
  timestamp: 3,
};
const card = {
  role: "custom",
  customType: "envoy-message",
  content: "envoy:\n  message: Keep the old name.",
  display: true,
  details: { dispatchMessageId: "m-card", event_id: "event-1" },
  timestamp: 4,
};
const text = { role: "user", content: [{ type: "text", text: "Run the tests." }], timestamp: 5 };
const later = {
  role: "assistant",
  content: [{ type: "text", text: "Checked the docs." }],
  stopReason: "stop",
  timestamp: 6,
};

/** The entry `pi.appendEntry(MESSAGE_TAKEN_ENTRY, data)` writes. */
function takeEntry(data: unknown, id: string): unknown {
  return { type: "custom", customType: MESSAGE_TAKEN_ENTRY, id, data };
}

test("a typed turn's tag, a card's details, a skill prompt's tag and a recorded take each prove a take; a handled attempt, an untagged turn, another session's record and a malformed one prove none", () => {
  const entries: unknown[] = [
    null,
    {},
    { type: "message", id: "e1", message: typed },
    // A card the host wrote as a custom message entry, its details kept.
    {
      type: "custom_message",
      id: "e2",
      customType: card.customType,
      content: card.content,
      display: true,
      details: card.details,
      timestamp: "2026-10-27T10:00:00.000Z",
    },
    // The custom message a typed `/skill:` submitted, which keeps the input's tag.
    {
      type: "custom_message",
      id: "e3",
      customType: "skill-prompt",
      content: "Review the diff.",
      display: true,
      tag: "m-skill",
      timestamp: "2026-10-27T10:00:01.000Z",
    },
    { type: "message", id: "e4", message: text },
    // An assistant message is no person's turn, whatever it carries.
    { type: "message", id: "e5", message: { ...reply, tag: "m-reply" } },
    // Written before Dispatch is asked to accept the attempt: no take.
    {
      type: "custom",
      customType: HANDLED_ATTEMPT_ENTRY,
      id: "e6",
      data: { attempt: 1, message_id: "m-handled" },
    },
    takeEntry(messageTaken("ses_a", "m-text", text), "e7"),
    takeEntry(messageTaken("ses_a", "m-btw"), "e8"),
    // A fork copies its parent's entries: its parent's takes are no take of the fork's.
    takeEntry(messageTaken("ses_parent", "m-parent"), "e9"),
    takeEntry({ session_id: "ses_a" }, "e10"),
    takeEntry({ session_id: "ses_a", message_id: "m-bad-key", message_key: 7 }, "e11"),
    {
      type: "custom_message",
      id: "e-report",
      details: { localNotice: true, dispatchMessageId: "m-command-not-posted" },
    },
    {
      type: "message",
      id: "e-report-message",
      message: {
        ...card,
        details: { localNotice: true, dispatchMessageId: "m-command-not-posted" },
      },
    },
  ];

  const takes = sessionTakes(entries, "ses_a");
  expect(takes.taken).toEqual(new Set(["m-typed", "m-card", "m-skill", "m-text", "m-btw"]));
  expect([...takes.byMessage]).toEqual([[messageKey(text), new Set(["m-text"])]]);
  expect([...sessionTakes(entries, "ses_parent").taken]).toContain("m-parent");
});

test("the request's new input is what follows its last reply: each message a typed turn's tag or a card's details name, and each recorded `pi.sendUserMessage` turn", () => {
  const takes = sessionTakes([takeEntry(messageTaken("ses_a", "m-text", text), "e1")], "ses_a");

  expect([...newInputMessages([ask, reply, typed, card, text], takes)]).toEqual([
    "m-typed",
    "m-card",
    "m-text",
  ]);
  // With no reply, every message is new input.
  expect([...newInputMessages([typed, text], takes)]).toEqual(["m-typed", "m-text"]);
  // A reply after them: none is new input any more.
  expect([...newInputMessages([ask, reply, typed, card, text, later], takes)]).toEqual([]);
  // The same words in another user message are someone else's: only the recorded turn's key
  // names the message, and a record a process did not read names nothing.
  const again = { ...text, timestamp: 9 };
  expect([...newInputMessages([ask, reply, again], takes)]).toEqual([]);
  expect([...newInputMessages([ask, reply, text], NO_TAKES)]).toEqual([]);
  // A `task` subagent's request holds none of its parent's conversation.
  expect([...newInputMessages([ask], takes)]).toEqual([]);
  // A command's report remains a new-input identity, though it is no proof of a posted reply.
  const report = {
    ...card,
    details: { localNotice: true, dispatchMessageId: "m-command" },
  };
  expect(newInputMessages([reply, report], NO_TAKES)).toEqual(new Set(["m-command"]));
});

test("new input keeps every recorded take beyond 32 messages, including ones sharing a host timestamp", () => {
  const messages = Array.from({ length: 40 }, (_, index) => ({
    ...text,
    timestamp: 10 + index,
  }));
  const entries = messages.map((message, index) =>
    takeEntry(messageTaken("ses_a", `m-${index}`, message), `e${index}`)
  );
  entries.push(takeEntry(messageTaken("ses_a", "m-same-time", messages[0]), "e-same-time"));
  const takes = sessionTakes(entries, "ses_a");
  expect(newInputMessages([reply, ...messages], takes)).toEqual(
    new Set([...messages.map((_, index) => `m-${index}`), "m-same-time"])
  );
  expect(newInputMessages([reply, ...messages, later], takes)).toEqual(new Set());
});
