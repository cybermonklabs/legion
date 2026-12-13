import { expect, test } from "bun:test";
import { requireWrittenWithoutReply } from "./session-recovery-codex-shared";
import type { Attempt, HttpObservation, Stored } from "./session-recovery-host";

// `shared-before-bound` resumes the shared app server before the bound, so the person's Send must
// arrive once as the thread's user turn, written, and nothing may answer it: a resumed plugin that
// writes the Send and also posts a refusal or a moved-session reply has answered it twice.
// requireWrittenWithoutReply is that case's verdict once its requests have settled. These rows
// hold that it passes a Send written and sent with no reply, and fails it, naming the reply, when
// a reply to it reached the proxy (stored by Dispatch, or dropped before it), when Dispatch stores
// a reply to it, and when Dispatch does not hold it written and sent. Each observation is a row
// as the driver's proxy records it.

const id = "5b0c43b2-6a3d-4d63-9e8c-0a3f7a4f1c11";
const observed = (row: Omit<HttpObservation, "at" | "id" | "receipt">): HttpObservation => ({
  at: 1,
  id,
  receipt: null,
  ...row,
});
// The Send's own accept and native write, which every written Send has.
const send: HttpObservation[] = [
  observed({ kind: "accept", phase: "request", attempt: 1 }),
  observed({ kind: "accept", phase: "response", attempt: 1, status: 200 }),
  observed({ kind: "written", phase: "request", attempt: 1 }),
  observed({ kind: "written", phase: "response", attempt: 1, status: 200 }),
];
const written: Attempt = {
  attempt: 1,
  state: "sent",
  write_receipt: "written",
  written_at: "2026-12-08T00:00:00Z",
  reply_id: null,
};
const reply: Stored = {
  id: "0e4f7c35-62f0-4c1d-8f32-2d8b7a51c0d9",
  author: { kind: "session", id: "thread" },
  in_reply_to: id,
  body: "The message was not sent: this session closed before the command ran.",
};

test("a Send written and sent with no reply posted or stored passes", () => {
  expect(() => requireWrittenWithoutReply(send, id, written, [])).not.toThrow();
});

test.each<[string, HttpObservation[], Attempt, Stored[]]>([
  [
    "a reply the plugin posted and Dispatch stored",
    [
      ...send,
      observed({ kind: "reply", phase: "request" }),
      observed({ kind: "reply", phase: "response", status: 200 }),
    ],
    { ...written, reply_id: reply.id },
    [reply],
  ],
  [
    "a reply the plugin posted that the proxy dropped",
    [
      ...send,
      observed({ kind: "reply", phase: "request" }),
      observed({ kind: "reply", phase: "dropped" }),
    ],
    written,
    [],
  ],
  ["a reply id Dispatch stores on the attempt", send, { ...written, reply_id: reply.id }, []],
  ["an answer Dispatch stores for the Send", send, written, [reply]],
])("%s fails the written Send", (_, wire, stored, answers) => {
  expect(() => requireWrittenWithoutReply(wire, id, stored, answers)).toThrow(
    "the written Send was also answered"
  );
});

test("a Send Dispatch does not hold written and sent fails", () => {
  expect(() =>
    requireWrittenWithoutReply(send, id, { ...written, write_receipt: "pending" }, [])
  ).toThrow("not the Send written and sent");
});
