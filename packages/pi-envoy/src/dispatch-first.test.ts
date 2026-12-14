import { expect, test } from "bun:test";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import {
  DISPATCH_FIRST_CHANGED_MESSAGE,
  DISPATCH_FIRST_SENT_ENTRY,
  DISPATCH_FIRST_TEXT_ENTRY,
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

/** A request of a session whose branch holds `entries`, in a process that loaded `SKILL`. */
function requestOf(entries: readonly unknown[]): DispatchFirstRequest {
  return { entries, loaded: SKILL, record: () => {} };
}

/** A request of a session whose branch holds `entries`, in a process that loaded `loaded`, and
 *  what the request records. */
function recording(
  entries: readonly unknown[],
  loaded: string | undefined
): { readonly request: DispatchFirstRequest; readonly records: DispatchFirstSent[] } {
  const records: DispatchFirstSent[] = [];
  return { request: { entries, loaded, record: (sent) => records.push(sent) }, records };
}

// Branch entries as Oh My Pi's session manager holds them: a `pi.appendEntry` record of what a
// request sent at the head, in this build's form and in the text-only form, a `pi.sendMessage`
// custom message, and a compaction, the cut each record is read since.
function headEntry(data: DispatchFirstSent) {
  return { type: "custom", customType: DISPATCH_FIRST_SENT_ENTRY, data };
}
function textEntry(text: string) {
  return { type: "custom", customType: DISPATCH_FIRST_TEXT_ENTRY, data: { text } };
}
const none = headEntry({ kind: "none" });
function changedEntry(text: string) {
  return {
    type: "custom_message",
    customType: DISPATCH_FIRST_CHANGED_MESSAGE,
    content: text,
    display: false,
    details: { text },
  };
}
const compaction = { type: "compaction", summary: "Earlier work." };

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
  const summary = { role: "compactionSummary", summary: "Earlier work.", timestamp: 0 };
  expect(withDispatchFirst([summary, ask], requestOf([]))).toEqual([summary, skill, ask]);
  expect(withDispatchFirst([summary, skill, ask], requestOf([]))).toBeUndefined();
});

test("a request with Dispatch off records that it carried no skill, once since the latest cut", () => {
  const first = recording([], undefined);
  expect(withDispatchFirst([ask], first.request)).toBeUndefined();
  expect(first.records).toEqual([{ kind: "none" }]);

  const next = recording([none], undefined);
  expect(withDispatchFirst([ask], next.request)).toBeUndefined();
  expect(next.records).toEqual([]);

  const afterCut = recording([none, compaction], undefined);
  expect(withDispatchFirst([ask], afterCut.request)).toBeUndefined();
  expect(afterCut.records).toEqual([{ kind: "none" }]);
});

test("a span that recorded no skill gets none at the head from a process that loaded one", () => {
  for (const entries of [[none], [none, changedEntry(SKILL)]]) {
    const { request, records } = recording(entries, SKILL);
    expect(withDispatchFirst([ask], request)).toBeUndefined();
    expect(records).toEqual([]);
  }

  const summary = { role: "compactionSummary", summary: "Earlier work.", timestamp: 0 };
  const afterCut = recording([none, compaction], SKILL);
  expect(withDispatchFirst([summary, ask], afterCut.request)).toEqual([summary, skill, ask]);
  expect(afterCut.records).toEqual([{ kind: "text", text: SKILL }]);
});

test("a span that recorded no skill gets the loaded text once at its tail", () => {
  const message = dispatchFirstChange([none], SKILL);
  expect(message).toMatchObject({
    customType: DISPATCH_FIRST_CHANGED_MESSAGE,
    display: false,
    details: { text: SKILL },
  });
  expect(message?.content).toContain(SKILL);

  expect(dispatchFirstChange([none, changedEntry(SKILL)], SKILL)).toBeUndefined();
  expect(dispatchFirstChange([headEntry({ kind: "text", text: SKILL })], SKILL)).toBeUndefined();
  expect(dispatchFirstChange([textEntry(SKILL)], SKILL)).toBeUndefined();
  // A branch that records nothing since its latest cut, as a build that writes no record leaves
  // it, gets the loaded text at the head of its next request instead.
  expect(dispatchFirstChange([], SKILL)).toBeUndefined();
  expect(dispatchFirstChange([none, compaction], SKILL)).toBeUndefined();
});

test("a record of the text-only form is read as the text the head carries", () => {
  const otherText = `${DISPATCH_FIRST_MARKER}\nRead each hit.\n</dispatch-first-skill>`;
  const other = { role: "user", content: [{ type: "text", text: otherText }], timestamp: 0 };
  const { request, records } = recording([textEntry(otherText)], SKILL);
  expect(withDispatchFirst([ask], request)).toEqual([other, ask]);
  expect(records).toEqual([]);
  expect(dispatchFirstChange([textEntry(otherText)], SKILL)?.details).toEqual({ text: SKILL });

  // The first record since the latest cut that this build reads decides, in either form.
  const unreadable = { ...none, data: { kind: "text" } };
  const first = requestOf([unreadable, textEntry(otherText), none]);
  expect(withDispatchFirst([ask], first)).toEqual([other, ask]);
  expect(withDispatchFirst([ask], requestOf([none, textEntry(otherText)]))).toBeUndefined();
});
