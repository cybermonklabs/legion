import { expect, test } from "bun:test";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import {
  DISPATCH_FIRST_CHANGED_MESSAGE,
  DISPATCH_FIRST_SENT_ENTRY,
  type DispatchFirstRequest,
  type DispatchFirstSent,
  dispatchFirstChange,
  withDispatchFirst,
} from "./dispatch-first";

// Message shapes as Oh My Pi hands them to a `context` handler.
const SKILL = `${DISPATCH_FIRST_MARKER}\nSearch Dispatch first.\n</dispatch-first-skill>`;
const skill = { role: "user", content: [{ type: "text", text: SKILL }], timestamp: 0 };
const ask = { role: "user", content: [{ type: "text", text: "Fix the bug." }], timestamp: 1 };
const quoting = `export const DISPATCH_FIRST_MARKER = "${DISPATCH_FIRST_MARKER}";`;
const readCall = {
  role: "assistant",
  content: [{ type: "toolCall", id: "call-1", name: "read", arguments: { path: "x.ts" } }],
  timestamp: 2,
};
const readResult = {
  role: "toolResult",
  toolCallId: "call-1",
  toolName: "read",
  content: [{ type: "text", text: quoting }],
  isError: false,
  timestamp: 3,
};
const summary = { role: "compactionSummary", summary: "Earlier work.", timestamp: 0 };

// The text an earlier plugin build loaded, and the message that carried it.
const OLD_SKILL = `${DISPATCH_FIRST_MARKER}\nSearch Dispatch before you act.\n</dispatch-first-skill>`;
const oldSkill = { role: "user", content: [{ type: "text", text: OLD_SKILL }], timestamp: 0 };

// Branch entry shapes as `sessionManager.getBranch` hands them.
/** The entry `pi.appendEntry(DISPATCH_FIRST_SENT_ENTRY, { text })` writes. */
function sentEntry(text: string) {
  return { type: "custom", customType: DISPATCH_FIRST_SENT_ENTRY, data: { text }, id: text };
}
/** The entry Oh My Pi writes for the hidden message `dispatchFirstChange` gives for `text`. */
function changedEntry(text: string) {
  return {
    type: "custom_message",
    customType: DISPATCH_FIRST_CHANGED_MESSAGE,
    content: text,
    display: false,
    details: { text },
  };
}
const compaction = { type: "compaction", summary: "Earlier work.", firstKeptEntryId: "x" };

/** A request of a session whose branch holds `entries`, in a process with Dispatch `dispatch` at
 *  load, which loaded `SKILL` when it is on, and what the request recorded. */
function requestOf(
  entries: readonly unknown[],
  dispatch: "on" | "off" = "on"
): DispatchFirstRequest & { readonly recorded: DispatchFirstSent[] } {
  const recorded: DispatchFirstSent[] = [];
  const loaded = dispatch === "on" ? SKILL : undefined;
  return { entries, loaded, record: (sent) => recorded.push(sent), recorded };
}

test("the first request gets the skill ahead of the conversation", () => {
  expect(withDispatchFirst([ask], requestOf([]))).toEqual([skill, ask]);
});

test("a tool result quoting the marker does not switch the skill off", () => {
  const messages = [ask, readCall, readResult];
  expect(withDispatchFirst(messages, requestOf([]))).toEqual([skill, ...messages]);
});

test("a delivered message quoting the marker does not switch the skill off", () => {
  const delivered = {
    role: "custom",
    customType: "envoy-message",
    content: `A reviewer wrote: ${SKILL}`,
    display: true,
    timestamp: 2,
  };
  expect(withDispatchFirst([ask, delivered], requestOf([]))).toEqual([skill, ask, delivered]);
});

test("the model's own reply quoting the marker does not switch the skill off", () => {
  const reply = { role: "assistant", content: [{ type: "text", text: quoting }], timestamp: 2 };
  expect(withDispatchFirst([ask, reply], requestOf([]))).toEqual([skill, ask, reply]);
});

test("a first user message that mentions the marker still gets the skill ahead of it", () => {
  const mention = {
    role: "user",
    content: [{ type: "text", text: `Why does ${DISPATCH_FIRST_MARKER} show up?` }],
    timestamp: 1,
  };
  expect(withDispatchFirst([mention], requestOf([]))).toEqual([skill, mention]);
});

test("a request another copy of the extension already gave the skill gets no second one", () => {
  expect(withDispatchFirst([skill, ask], requestOf([]))).toBeUndefined();
});

test("after a compaction the skill goes right after the summaries", () => {
  expect(withDispatchFirst([summary, ask], requestOf([]))).toEqual([summary, skill, ask]);
  expect(withDispatchFirst([summary, skill, ask], requestOf([]))).toBeUndefined();
});

test("the first request records the text it carries", () => {
  const request = requestOf([]);
  withDispatchFirst([ask], request);
  expect(request.recorded).toEqual([{ text: SKILL }]);
});

test("a request another copy of the extension already gave the skill records nothing", () => {
  const request = requestOf([]);
  withDispatchFirst([skill, ask], request);
  expect(request.recorded).toEqual([]);
});

test("a request carries the text the session sent, not the text this process loaded, and records nothing", () => {
  const request = requestOf([sentEntry(OLD_SKILL)]);
  expect(withDispatchFirst([ask], request)).toEqual([oldSkill, ask]);
  expect(request.recorded).toEqual([]);
});

test("a request carries the first text the session sent since its latest cut", () => {
  const request = requestOf([sentEntry(OLD_SKILL), sentEntry("A later record.")]);
  expect(withDispatchFirst([ask], request)).toEqual([oldSkill, ask]);
});

test("after a compaction a request carries the text this process loaded, and records it", () => {
  const request = requestOf([sentEntry(OLD_SKILL), compaction]);
  expect(withDispatchFirst([summary, ask], request)).toEqual([summary, skill, ask]);
  expect(request.recorded).toEqual([{ text: SKILL }]);
});

test("a reset boundary is a cut as a compaction is", () => {
  const request = requestOf([sentEntry(OLD_SKILL), { type: "reset_boundary" }]);
  expect(withDispatchFirst([ask], request)).toEqual([skill, ask]);
  expect(request.recorded).toEqual([{ text: SKILL }]);
});

test("with Dispatch off a session carries the text it sent until its next compaction", () => {
  expect(withDispatchFirst([ask], requestOf([sentEntry(OLD_SKILL)], "off"))).toEqual([
    oldSkill,
    ask,
  ]);
  const compacted = requestOf([sentEntry(OLD_SKILL), compaction], "off");
  expect(withDispatchFirst([summary, ask], compacted)).toBeUndefined();
  expect(compacted.recorded).toEqual([]);
});

test("with Dispatch off a session that sent no text carries none", () => {
  const request = requestOf([], "off");
  expect(withDispatchFirst([ask], request)).toBeUndefined();
  expect(request.recorded).toEqual([]);
});

test("a session that sent another text is given the loaded text, which replaces it", () => {
  const message = dispatchFirstChange([sentEntry(OLD_SKILL)], SKILL);
  expect(message).toEqual({
    customType: DISPATCH_FIRST_CHANGED_MESSAGE,
    content: [
      '<system-notice id="dispatch-first-skill">',
      "The dispatch-first skill changed.",
      "The text below replaces every earlier text of the dispatch-first skill in this conversation.",
      SKILL,
      "</system-notice>",
    ].join("\n"),
    display: false,
    details: { text: SKILL },
  });
});

test("a session already given the loaded text is given nothing", () => {
  expect(dispatchFirstChange([sentEntry(OLD_SKILL), changedEntry(SKILL)], SKILL)).toBeUndefined();
});

test("a session given a text that is not the loaded one is given the loaded text", () => {
  const entries = [sentEntry(SKILL), changedEntry(OLD_SKILL)];
  expect(dispatchFirstChange(entries, SKILL)?.details).toEqual({ text: SKILL });
});

test("a session that sent the loaded text is given nothing", () => {
  expect(dispatchFirstChange([sentEntry(SKILL)], SKILL)).toBeUndefined();
});

test("a session that sent no text since its latest compaction is given nothing", () => {
  expect(dispatchFirstChange([], SKILL)).toBeUndefined();
  expect(dispatchFirstChange([sentEntry(OLD_SKILL), compaction], SKILL)).toBeUndefined();
});
