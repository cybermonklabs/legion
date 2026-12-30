import { expect, test } from "bun:test";
import {
  TASK_ACCEPTED,
  TASK_CLAIM_PATH,
  TASK_MODE,
  TASK_RECEIPT_PATH,
  TASK_SUBJECT_PREFIX,
} from "@legion/contracts";
import type { InboundSubscription } from "@legion/envoy-client/inbound-connection";
import { createEnvoyClient } from "@legion/envoy-client/transport";
import type { PiApi, PiEventContract, SessionContext } from "@legion/pi-shared/pi-types";
import { settled, until } from "@legion/test-fixtures/wait";
import { exactSessionTaskInbox } from "./exact-session-task";
import type { SessionInbound } from "./session-inbound";

const sender = "ses_task_sender";
const recipient = "ses_task_recipient";
const instance = "recipient-instance";
const taskID = `agent-task-${"1".repeat(64)}`;
const message = "Read the current proposal.";
const receiveKey = "2".repeat(64);
const offer = "task-offer";
const journal = "/fixture/recipient.jsonl";
const native = { id: "input", parentId: null, type: "message", message: { role: "user", tag: taskID, content: taskID } };
const header = { type: "session", id: recipient };
const encodeRows = (...rows: unknown[]) => rows.map((row) => `${JSON.stringify(row)}\n`).join("");
const foreign = { id: "foreign", parentId: null, type: "custom", customType: "envoy-native-task-context",
  data: { taskId: taskID, sessionId: "ses_turned_away" } };
type ContextHook = (
  event: PiEventContract["context"]["event"],
  context: SessionContext
) => Promise<PiEventContract["context"]["result"] | undefined | void>;
type InputHook = (
  event: PiEventContract["input"]["event"],
  context: SessionContext
) => Promise<void>;

test("the context hook claims the same native task only once the session, tag and journal agree", async () => {
  const completed = Promise.withResolvers<PiEventContract["context"]["result"] | void>();
  const notes: string[] = [];
  const recorded: unknown[] = [];
  const calls: string[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    retry: false,
    fetch: async (input, init) => {
      const route = new URL(String(input)).pathname;
      calls.push(route);
      expect(JSON.parse(String(init?.body))).toEqual({
        session_id: recipient,
        client_instance_id: instance,
        task_id: taskID,
        receive_key: receiveKey,
        ...(route === TASK_RECEIPT_PATH ? { offer_id: offer, outcome: TASK_ACCEPTED } : {}),
      });
      if (route === TASK_CLAIM_PATH) {
        return Response.json({
          source_session: sender, target_session: recipient, call_id: "the-original-call", message,
          delivery: TASK_MODE, task_id: taskID, offer_id: offer, instance, read_only: false,
        });
      }
      if (route !== TASK_RECEIPT_PATH) throw new Error(`unexpected listener request ${route}`);
      return Response.json({ delivery: TASK_MODE, recipient, task_id: taskID });
    },
  });
  let journalText: string | undefined = encodeRows(header);
  let leaf: string | null = null;
  let reads = 0;
  const context = (session: string | undefined, file = journal) => ({
    sessionManager: {
      getSessionId: () => session,
      getSessionFile: () => file,
      getLeafId: () => leaf,
      ensureOnDisk: async () => {},
      getStorage: () => ({ readText: async () => {
        reads += 1;
        if (journalText === undefined) throw new Error("the journal read failed");
        return journalText;
      } }),
    },
  }) as unknown as SessionContext;
  const active = context(recipient);
  let hook: ContextHook | undefined;
  let observeInput: InputHook | undefined;
  const event = (input: unknown): PiEventContract["context"]["event"] =>
    ({ type: "context", messages: [input] }) as PiEventContract["context"]["event"];
  const pi = {
    on(name: string, handler: ContextHook | InputHook) {
      if (name === "context") hook = handler as ContextHook;
      if (name === "input") observeInput = handler as InputHook;
    },
    appendEntry(customType: string, data: unknown) {
      recorded.push({ id: "context", parentId: null, type: "custom", customType, data });
    },
    async sendUserInput(text: string, options: { tag?: string; expectedSessionId?: string }) {
      try {
        expect(text).toBe(taskID);
        expect(options).toMatchObject({ tag: taskID, expectedSessionId: recipient });
        if (hook === undefined) throw new Error("the plugin did not install a model context hook");
        const tagged = event(native.message);
        for (const [source, observed] of [
          ["rpc", active], ["extension", context("ses_turned_away")],
        ] as const) {
          await observeInput?.({ text, source }, observed);
          expect(await hook(tagged, active), "without matching native input").toBeUndefined();
          expect(calls, "without matching native input").toHaveLength(0);
        }
        await observeInput?.({ text, source: "extension" }, active);
        const untagged = event({ role: "user", content: taskID });
        for (const [label, input, observed] of [
          ["missing session", event(native.message), context(undefined)],
          ["missing tag", untagged, active],
          ["missing session and tag", untagged, context(undefined)],
          ["other session", event(native.message), context("ses_turned_away")],
          ["other journal", event(native.message), context(recipient, "/fixture/other.jsonl")],
        ] as const) {
          expect(await hook(input, observed), label).toBeUndefined();
          expect(calls, label).toHaveLength(0);
        }
        for (const [label, contents, currentLeaf] of [
          ["journal read error", undefined, null],
          ["partial journal", encodeRows(header) + "{\"type\":", null],
          ["absent parent link", encodeRows(header, { id: "detached", type: "custom" }), "detached"],
          ["duplicate journal tag", encodeRows(header, native, { ...native, id: "duplicate" }), "duplicate"],
          ["foreign marker before claim", encodeRows(header, foreign), foreign.id],
        ] as const) {
          journalText = contents;
          leaf = currentLeaf;
          expect(await hook(tagged, active), label).toBeUndefined();
          expect(calls, label).toHaveLength(0);
        }
        journalText = encodeRows(header);
        leaf = null;
        completed.resolve(await hook(event(native.message), active));
      } catch (error) {
        completed.reject(error);
      }
      return { handled: "prompt" };
    },
  } as unknown as PiApi;
  const pump = exactSessionTaskInbox({
    pi, client, active: (id) => id === recipient ? active : undefined,
    instance: () => instance, visit: () => 1, receiveKey,
    note: (task) => notes.push(task.message),
  });
  const wake = {
    subject: TASK_SUBJECT_PREFIX + recipient,
    data: new TextEncoder().encode(JSON.stringify({ task_id: taskID })),
  };
  const subscription = {
    async *[Symbol.asyncIterator]() { yield wake; },
  } as unknown as InboundSubscription;
  await pump({ isClosed: () => false } as SessionInbound, subscription, recipient);
  const result = await settled("the valid model request containing the task", completed.promise);
  expect(result).toEqual({ messages: [{
    role: "user", tag: taskID, content: [{ type: "text", text: `Task from Envoy session ${sender}\n\n${message}` }],
  }] });
  expect(recorded).toEqual([{
    id: "context", parentId: null, type: "custom", customType: "envoy-native-task-context",
    data: { taskId: taskID, sessionId: recipient },
  }]);
  const marker = recorded[0] as { readonly id: string };
  const input = { ...native, parentId: marker.id };
  const answer = {
    id: "answer", parentId: "input", type: "message",
    message: { role: "assistant", provider: "stand-in", model: "fixture", stopReason: "stop" },
  };
  const complete = encodeRows(header, marker, input, answer);
  for (const [label, contents] of [
    ["duplicate tag before receipt", encodeRows(header, marker, input, answer, { ...input, id: "duplicate" })],
    ["truncated journal before receipt", complete + "{\"type\":"],
    ["unreadable ancestry", encodeRows(header, marker, { ...input, parentId: "unread" }, answer)],
    ["foreign marker before receipt", encodeRows(header, marker, { ...foreign, parentId: marker.id },
      { ...input, parentId: foreign.id }, answer)],
    ["context marker after native row", encodeRows(header, native, { ...marker, parentId: native.id },
      { ...answer, parentId: marker.id })],
    ["answer outside native row ancestry", encodeRows(header, marker, input, { ...answer, parentId: marker.id })],
  ] as const) {
    journalText = contents;
    const checked = reads + 2;
    await until(label, () => reads >= checked || calls.includes(TASK_RECEIPT_PATH) || undefined);
    expect(calls, label).toEqual([TASK_CLAIM_PATH]);
  }
  journalText = complete;
  await until("the receipt request after the fixture writes its answering row", () =>
    calls.includes(TASK_RECEIPT_PATH) || undefined
  );
  expect(notes).toEqual([message]);
  expect(calls).toEqual([TASK_CLAIM_PATH, TASK_RECEIPT_PATH]);
});
