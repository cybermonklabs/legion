import { afterEach, expect, test } from "bun:test";
import {
  TASK_CAPABILITY,
  TASK_CLAIM_PATH,
  TASK_SEND_PATH,
  TASK_RECEIPT_PATH,
  TASK_SUBJECT_PREFIX,
  TaskFrameSchema,
  TaskReceiptSchema,
  TaskWakeSchema,
} from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { call, newestMessage, ownMessages, toolResultsIn } from "@legion/pi-shared/test/omp-harness";
import { settled } from "@legion/test-fixtures/wait";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";
import { createCardDeliveryFixture, text } from "../test/card-delivery-fixture";

const fixture = createCardDeliveryFixture();
afterEach(fixture.cleanupRow);
const listener = process.env.LEGION_TEST_EXACT_TASK_LISTENER;
const nats = process.env.LEGION_TEST_NATS_URL;
const senderID = process.env.LEGION_TEST_EXACT_TASK_SENDER;
const recipientID = process.env.LEGION_TEST_EXACT_TASK_RECIPIENT;
const unenrolledID = process.env.LEGION_TEST_EXACT_TASK_UNENROLLED;
const oldEntry = process.env.LEGION_TEST_OLD_PI_ENVOY_ENTRY || undefined;
const oldListener = process.env.LEGION_TEST_EXACT_TASK_OLD_LISTENER === "1";
const routine = "Exact task fixture refused ordinary message";
const work = "Exact task fixture native user input";
const refusedTask = "Exact task fixture malformed and unbound input";
const unenrolledTask = "Exact task fixture authenticated sender without enrollment";
const absentPrior = "Exact task fixture check without a previous call";
const unsupported = "Exact task fixture task for a Pi without native tasks";
const busyWork = "Exact task fixture task for a busy recipient";
const control = process.env.LEGION_EXACT_TASK_CONTROL;
const switchInHostInput = control === "host-switch";
const registry = z.array(z.object({
  session_id: z.string(),
  client_instance_id: z.string().optional(),
  capabilities: z.array(z.string()).nullable(),
}));
const taskReceipt = z.object({ event_id: z.string(), from: z.string(), summary: z.string() });
const streamInfo = z.object({ state: z.object({ last_seq: z.number().int().nonnegative() }) });
const storedMessage = z.object({ message: z.object({ seq: z.number().int().positive(), subject: z.string(), data: z.string() }) });
const resumeRecord = z.strictObject({ floor: z.number().int().nonnegative(), stream_id: z.string().min(1) });
const nativeUserRow = z.object({
  type: z.literal("message"),
  message: z.object({
    role: z.literal("user"),
    tag: z.string().optional(),
    content: z.union([z.string(), z.array(z.object({ type: z.string(), text: z.string().optional() }))]),
  }),
});
type Registration = z.infer<typeof registry>[number];

function nativeUsers(journal: readonly unknown[]) {
  return journal.flatMap((row) => {
    const parsed = nativeUserRow.safeParse(row);
    return parsed.success ? [parsed.data.message] : [];
  });
}

function nativeText(message: z.infer<typeof nativeUserRow>["message"]) {
  return typeof message.content === "string"
    ? message.content
    : message.content.filter((part) => part.type === "text").map((part) => part.text ?? "").join("");
}

function modelUserText(body: Record<string, unknown>): string {
  const message = nativeUserRow.shape.message.safeParse(ownMessages(body).at(-1));
  return message.success ? nativeText(message.data) : "";
}

// The text of every user message a model request carries, not only its newest.
function modelUserTexts(body: Record<string, unknown>): string[] {
  return ownMessages(body).flatMap((message) => {
    const parsed = nativeUserRow.shape.message.safeParse(message);
    return parsed.success ? [nativeText(parsed.data)] : [];
  });
}

function journalContains(journal: readonly unknown[], body: string): boolean {
  return nativeUsers(journal).some((entry) => nativeText(entry).includes(body));
}

const journalLink = z.object({
  id: z.string().optional(),
  parentId: z.string().nullable().optional(),
  type: z.string(),
  customType: z.string().optional(),
  data: z.unknown(),
  message: z.unknown(),
});

function checkTaskJournal(journal: readonly unknown[], taskID: string, session: string) {
  const entries = z.array(journalLink).parse(journal);
  const byID = new Map(entries.map((entry) => [entry.id, entry]));
  const ancestors = (entry: z.infer<typeof journalLink>) => {
    const chain = new Set<string>();
    let id = entry.parentId;
    while (id != null) {
      if (chain.has(id)) throw new Error(`cycled journal ancestry at ${id}`);
      chain.add(id);
      const parent = byID.get(id);
      if (parent === undefined) throw new Error(`journal could not account for parent ${id}`);
      id = parent.parentId;
    }
    return chain;
  };
  const input = entries.find((entry) => nativeUserRow.safeParse(entry).data?.message.tag === taskID);
  if (!input?.id) throw new Error("the journal did not store the exact native task user row");
  const marker = entries.find((entry) =>
    entry.customType === "envoy-native-task-context" &&
    z.object({ taskId: z.literal(taskID), sessionId: z.literal(session) }).safeParse(entry.data).success
  );
  if (!marker?.id) throw new Error("the journal did not record the matching model context marker");
  expect(ancestors(input).has(marker.id), "the context marker is an ancestor of the native input").toBe(true);
  const answerShape = z.object({ role: z.literal("assistant"), stopReason: z.literal("stop"),
    responseId: z.string().min(1), provider: z.string().min(1), model: z.string().min(1),
    content: z.array(z.object({ type: z.string(), text: z.string().optional() })),
  });
  const answer = entries.find((entry) =>
    answerShape.safeParse(entry.message).data?.content.some((block) => block.text === "Task observed.")
  );
  if (answer === undefined) throw new Error("the journal did not store the fixture model's answer");
  expect(ancestors(answer).has(input.id), "the model answer descends from the native input").toBe(true);
}

async function post(path: string, session: string, body: Record<string, unknown>) {
  if (listener === undefined) throw new Error("the parent Go fixture did not start its listener");
  return fetch(new URL(path, listener), {
    method: "POST",
    headers: { "content-type": "application/json", "x-fixture-session": session },
    body: JSON.stringify(body),
  });
}

test.skipIf(fixture.skip || listener === undefined || nats === undefined)(
  oldListener
    ? "the exact older listener refuses the native task without storing a plain copy"
    : "an enrolled Pi sends one native task while a real listener's ordinary copy backs off",
  async () => {
    if (listener === undefined || nats === undefined || senderID === undefined || recipientID === undefined) {
      throw new Error("the parent Go fixture must start the listener, real broker, and NATS");
    }
    const sender = await fixture.startSession({ listener, sessionID: senderID });
    const recipient = await fixture.startSession({
      listener, sessionID: recipientID, refuseRoutine: routine, holdNativeWake: switchInHostInput,
    });
    expect(sender.sid).toBe(senderID);
    expect(recipient.sid).toBe(recipientID);
    const registration = async (acceptsTasks: boolean, differentFrom?: string) =>
      recipient.until<Registration>("the exact recipient's listener registration and task capability", async () => {
        const response = await fetch(new URL(`/v1/sessions?ids=${recipientID}`, listener), {
          headers: { "x-fixture-session": senderID },
        });
        if (!response.ok) throw new Error(`registry returned ${response.status}`);
        const entry = registry.parse(await response.json()).find((item) => item.session_id === recipientID);
        if (entry === undefined || (differentFrom !== undefined && entry.client_instance_id === differentFrom)) return;
        return (entry.capabilities?.includes(TASK_CAPABILITY) ?? false) === acceptsTasks ? entry : undefined;
      });
    const initial = oldListener ? undefined : await registration(true);
    const nativeTask = `Task from Envoy session ${senderID}\n\n${work}`;
    const taskInModel = (body: Record<string, unknown>) => modelUserText(body).includes(nativeTask);
    const connection = await connect({ servers: nats });
    fixture.cleanup.push(() => connection.close());
    const notificationAPI = "$JS.API.STREAM";
    const notificationStream = "ENVOY_NOTIFICATIONS";
    const notificationSubject = `notifications.agent.${recipientID}`;
    const storedWatermark = async () => {
      const answer = await connection.request(`${notificationAPI}.INFO.${notificationStream}`, undefined, { timeout: 5000 });
      return streamInfo.parse(answer.json()).state.last_seq;
    };
    const storedNotification = async (selector: { last_by_subj: string } | { seq: number }) => {
      const answer = await connection.request(
        `${notificationAPI}.MSG.GET.${notificationStream}`,
        new TextEncoder().encode(JSON.stringify(selector)),
        { timeout: 5000 }
      );
      return storedMessage.parse(answer.json()).message;
    };
    const storedRoutineSeq = async () => {
      const message = await storedNotification({ last_by_subj: notificationSubject });
      expect(atob(message.data)).toContain(routine);
      return message.seq;
    };
    const startTask = async (message = work, retryCallID?: string) => {
      await sender.command({ type: "prompt", message: "Send the fixture's native task." });
      const asking = await sender.nextTurn("enrolled sender's tool call");
      asking.reply([call("envoy_send", {
        session_id: recipient.sid, message, delivery: "task",
        ...(retryCallID === undefined ? {} : { retry_task_call_id: retryCallID }),
      })]);
    };
    const readInbox = async () => {
      await recipient.command({ type: "prompt", message: "Read the inbox receipts." });
      (await recipient.nextTurn("recipient's inbox tool call")).reply([call("envoy_inbox", {})]);
      const seen = await recipient.nextTurn("recipient inbox result");
      const inbox = toolResultsIn(seen.request).at(-1);
      expect(inbox?.is_error).toBe(false);
      const rows = z.array(taskReceipt).parse(JSON.parse(inbox?.text ?? "null"));
      seen.reply([text("Inbox observed.")]);
      await recipient.settled();
      return rows;
    };
    const ordinaryReplies = new Set<string>();
    // Each delivery of the refused routine copy, and when the recipient refused each, as this test saw them.
    const routineDeliveries: { readonly reply: string; readonly at: number }[] = [];
    const refusals = new Map<string, number>();
    const refused = Promise.withResolvers<void>();
    const ordinaryBodies: string[] = [];
    const delivery = connection.subscribe(deliverSubject(recipient.sid));
    const replies = connection.subscribe("_INBOX.>");
    const tasks = connection.subscribe(TASK_SUBJECT_PREFIX + recipient.sid);
    const wakes: { readonly data: string; readonly reply: string | undefined }[] = [];
    const firstWake = Promise.withResolvers<void>();
    void (async () => {
      for await (const each of delivery) {
        const body = each.string();
        ordinaryBodies.push(body);
        if (!body.includes(routine) || !each.reply) continue;
        ordinaryReplies.add(each.reply);
        routineDeliveries.push({ reply: each.reply, at: performance.now() });
        if (refusals.has(each.reply)) refused.resolve();
      }
    })();
    void (async () => {
      for await (const each of replies) {
        if (each.string() !== "nak") continue;
        if (!refusals.has(each.subject)) refusals.set(each.subject, performance.now());
        if (ordinaryReplies.has(each.subject)) refused.resolve();
      }
    })();
    void (async () => {
      for await (const each of tasks) {
        wakes.push({ data: each.string(), reply: each.reply });
        firstWake.resolve();
      }
    })();
    await connection.flush();

    const journalCalibration = "Save the fixture's initial journal.";
    await recipient.command({ type: "prompt", message: journalCalibration });
    (await recipient.nextTurn("initial journal turn")).reply([text("Journal ready.")]);
    await recipient.settled();
    expect(journalContains(await recipient.journal(), journalCalibration), "same journal reader finds the literal prompt").toBe(true);
    const beforeRoutine = await storedWatermark();
    const oldSend = await post("/v1/messages/send", sender.sid, {
      target_session: recipient.sid,
      source_session: sender.sid,
      message: routine,
    });
    expect(oldSend.status).toBe(200);
    await settled("the routine copy to receive a real NAK", refused.promise);
    expect(recipient.turns).toHaveLength(1);
    const routineSeq = await storedRoutineSeq();
    const afterRoutine = await storedWatermark();
    expect(afterRoutine, "the admitted ordinary send advances the notification watermark").toBeGreaterThan(beforeRoutine);
    expect(routineSeq).toBeGreaterThan(beforeRoutine);
    expect(afterRoutine).toBeGreaterThanOrEqual(routineSeq);
    expect(ordinaryReplies.size, "the routine copy that was sent and refused before the native task").toBe(1);
    let beforeNative = afterRoutine;
    const watermarkAfterTurnover = async () => {
      const after = await storedWatermark();
      for (let seq = beforeNative + 1; seq <= after; seq++) {
        const message = await storedNotification({ seq });
        const body = atob(message.data);
        expect(body, `stored notification ${seq} on ${message.subject}`).not.toContain(work);
        expect(message.subject, `notification written during session turnover at ${seq}`).toBe(`notifications.envoy.resume.${recipientID}`);
        console.log("session resume record", JSON.stringify({ seq, subject: message.subject, ...resumeRecord.parse(JSON.parse(body)) }));
      }
      return after;
    };

    if (oldListener) {
      const before = await storedWatermark();
      const requestStart = sender.requests.length;
      await startTask();
      const result = await sender.nextTurn("older listener's task route refusal");
      const tool = toolResultsIn(result.request).at(-1);
      expect(tool?.is_error).toBe(true);
      expect(tool?.text).toBe("not found");
      result.reply([text("The old listener refused the task.")]);
      await sender.settled();
      expect((await readInbox()).filter((row) => row.summary.includes(work))).toHaveLength(0);
      expect(sender.requests.slice(requestStart)
        .map((request) => request.path)
        .filter((path) => path.startsWith("/v1/messages/"))).toEqual([TASK_SEND_PATH]);
      expect(await storedWatermark(), "old listener notification writes").toBe(before);
      expect(await storedRoutineSeq()).toBe(routineSeq);
      expect(nativeUsers(await recipient.journal()).some((row) => nativeText(row).includes(work))).toBe(false);
      expect(recipient.turns.some((turn) => newestMessage(turn.request.body).includes(work))).toBe(false);
      expect(wakes).toHaveLength(0);
      expect(ordinaryBodies.some((body) => body.includes(work))).toBe(false);
      console.log("exact old listener refused one task POST with zero notification writes, frames, inbox rows, journal rows or model requests");
      return;
    }

    if (unenrolledID === undefined) throw new Error("the real broker fixture must supply an authenticated unenrolled sender");
    const beforeUnenrolled = await storedWatermark();
    const submissionWithoutEnrollment = post(TASK_SEND_PATH, unenrolledID, {
      source_session: unenrolledID,
      target_session: recipient.sid,
      call_id: "unenrolled-native-task",
      message: unenrolledTask,
      delivery: "task",
    });
    if (control === "unenrolled-model") {
      const turn = await recipient.nextTurn("the unenrolled native body with the guard removed");
      expect(modelUserText(turn.request.body), "the provider received the authenticated unenrolled sender's body").not.toContain(unenrolledTask);
      throw new Error("the model control did not carry the planted body");
    }
    const unenrolled = await settled("the unenrolled sender’s refusal", Promise.race([
      submissionWithoutEnrollment,
      firstWake.promise.then(() => { throw new Error("the authenticated unenrolled sender reached the exact task wake"); }),
    ]));
    expect(unenrolled.status, "the authenticated sender without enrollment").toBe(403);
    expect(await unenrolled.json()).toMatchObject({ error: "an enrolled agent must send the task from its own session" });
    expect(await storedWatermark()).toBe(beforeUnenrolled);
    expect(wakes).toHaveLength(0);
    expect(recipient.taskClaimReplies).toHaveLength(0);
    console.log("the real broker authenticated the unenrolled sender and the listener refused its native task");

    const malformed = {
      source_session: sender.sid,
      target_session: recipient.sid,
      call_id: "refused-native-task",
      message: refusedTask,
    };
    for (const delivery of [undefined, "", "steer", null]) {
      const response = await post(TASK_SEND_PATH, sender.sid, { ...malformed, delivery });
      expect(response.status).toBe(400);
    }
    expect((await post(TASK_SEND_PATH, recipient.sid, { ...malformed, delivery: "task" })).status).toBe(403);
    const beforeCheck = await storedWatermark();
    await startTask(absentPrior, "missing-call");
    const missing = await sender.nextTurn("the missing prior task's refusal");
    const missingResult = toolResultsIn(missing.request).at(-1);
    expect(missingResult?.is_error).toBe(true);
    expect(missingResult?.text).toContain("no matching previous native task");
    missing.reply([text("There was no previous task.")]);
    await sender.settled();
    expect(await storedWatermark()).toBe(beforeCheck);
    expect(recipient.taskClaimReplies).toHaveLength(0);
    expect(wakes).toHaveLength(0);

    await startTask();
    if (switchInHostInput) {
      const originalJournal = z.string().min(1).parse((await recipient.state()).sessionFile);
      const heldWake = await recipient.until("Pi's awaited input hook to hold the opaque wake", () =>
        recipient.requests.find((request) => request.path === "/fixture/native-wake")
      );
      const taskID = z.string().min(1).parse(heldWake.body.task);
      expect(heldWake.body.session).toBe(recipientID);
      // The recipient takes the task before it hands the task's text to the host.
      expect(recipient.taskClaimReplies.map((reply) => TaskFrameSchema.parse(reply).task_id)).toEqual([taskID]);
      expect(await storedWatermark(), "the first opaque wake writes no ordinary notification").toBe(beforeNative);
      await recipient.command({ type: "new_session" });
      const newSession = z.object({ sessionId: z.string().min(1) })
        .parse((await recipient.command({ type: "get_state" })).data).sessionId;
      expect(newSession).not.toBe(recipientID);
      const firstWrongTurn = recipient.turns.length;
      recipient.releaseNativeWake();
      const entered = await recipient.until("the held input to return or reach the switched session's model", () =>
        recipient.turns.slice(firstWrongTurn).find((turn) => newestMessage(turn.request.body).includes(work)) ??
        recipient.requests.find((request) => request.path === "/fixture/native-wake-result" && request.body.task === taskID)
      );
      if ("reply" in entered) {
        (await recipient.nextTurn("the switched session's opaque wake", (turn) => turn.index === entered.index))
          .reply([text("Opaque wake observed in the switched session.")]);
      }
      await recipient.until("the host's released sendUserInput to return", () =>
        recipient.requests.find((request) => request.path === "/fixture/native-wake-result" && request.body.task === taskID)
      );
      await recipient.command({ type: "prompt", message: "Save the switched session's journal." });
      (await recipient.nextTurn("the switched session's journal barrier", (turn) =>
        newestMessage(turn.request.body).includes("Save the switched session's journal.")
      )).reply([text("Switched journal saved.")]);
      await recipient.settled();
      const switchedRows = nativeUsers(await recipient.journal());
      const switchedModels = recipient.turns.slice(firstWrongTurn);
      expect(switchedRows.some((row) => nativeText(row).includes(work))).toBe(false);
      expect(switchedModels.some((turn) => taskInModel(turn.request.body))).toBe(false);
      expect(recipient.requests.filter((request) => request.path === TASK_CLAIM_PATH)).toHaveLength(1);
      expect(recipient.requests.filter((request) => request.path === TASK_RECEIPT_PATH)).toHaveLength(0);
      console.log("held host input observation", JSON.stringify({
        original: recipientID, switched: newSession,
        switchedJournal: switchedRows.filter((row) => row.tag === taskID).length,
        switchedModel: switchedModels.filter((turn) => newestMessage(turn.request.body).includes(work)).length,
        claims: recipient.taskClaimReplies.length,
      }));
      const first = await sender.nextTurn("the incomplete native wake outcome");
      const unknown = toolResultsIn(first.request).at(-1);
      expect(unknown?.is_error).toBe(true);
      expect(unknown?.text).toContain(`the recipient ${recipientID} took task ${taskID} and has not answered yet`);
      first.reply([text("The original task is still pending.")]);
      await sender.settled();
      const original = sender.requests.find((request) => request.path === TASK_SEND_PATH && request.body.message === work);
      const originalCall = z.string().min(1).parse(original?.body.call_id);
      await recipient.command({ type: "switch_session", sessionPath: originalJournal });
      expect((await recipient.state()).sessionFile).toBe(originalJournal);
      // Back in the original session the recipient hands its model the task it took there.
      await registration(true);
      beforeNative = await watermarkAfterTurnover();
      await startTask(work, originalCall);
    }
    const task = await recipient.nextTurn("recipient's native task at the model");
    expect(taskInModel(task.request.body)).toBe(true);
    expect(newestMessage(task.request.body)).not.toContain(routine);
    // The model answers the task in two requests: a tool call, then its answer.
    task.reply([call("envoy_inbox", {})]);
    const answering = await recipient.nextTurn("recipient's second model request for the native task");
    expect(toolResultsIn(answering.request).at(-1)?.is_error).toBe(false);
    expect(modelUserTexts(answering.request.body), "the second model request still carries the task's text").toContain(nativeTask);
    expect(modelUserTexts(answering.request.body).some((each) => /^agent-task-[a-f0-9]{64}$/.test(each))).toBe(false);
    answering.reply([text("Task observed.")]);
    const result = await sender.nextTurn("sender's confirmed task receipt");
    const tool = toolResultsIn(result.request).at(-1);
    expect(tool?.is_error, `the sender's task result ${JSON.stringify(tool?.text)}; the recipient's task calls ${JSON.stringify(
      recipient.requests.filter((request) => request.path.startsWith(TASK_SEND_PATH)).map((request) => request.path)
    )}; claims answered ${recipient.taskClaimReplies.length}`).toBe(control === "lost-ack");
    const submission = sender.requests.find((request) => request.path === TASK_SEND_PATH && request.body.message === work);
    if (submission === undefined) throw new Error("the enrolled agent never called the exact task route");
    expect(submission.body).toMatchObject({ source_session: sender.sid, target_session: recipient.sid, message: work, delivery: "task" });
    const callID = z.string().min(1).parse(submission.body.call_id);
    const offered = TaskFrameSchema.parse(recipient.taskClaimReplies[0]);
    expect(offered).toMatchObject({ source_session: sender.sid, target_session: recipient.sid, message: work });
    expect(TaskWakeSchema.parse(JSON.parse(wakes[0]?.data ?? "null"))).toEqual({ task_id: offered.task_id });
    expect(wakes[0]?.reply || undefined).toBeUndefined();
    expect(offered.read_only).toBe(false);
    result.reply([text("Task result observed.")]);
    if (control === "lost-ack") {
      expect(await storedWatermark(), "the initial native call writes no ordinary notification").toBe(beforeNative);
      expect(tool?.text).toContain("has not answered yet");
      expect(wakes).toHaveLength(1);
      expect(recipient.requests.filter((row) => row.path === TASK_RECEIPT_PATH)).toHaveLength(0);
      await recipient.settled();
      await recipient.restart({ sessionID: recipientID });
      expect(recipient.sid).toBe(recipientID);
      await registration(true, initial?.client_instance_id);
      await sender.settled();
      beforeNative = await watermarkAfterTurnover();
      await startTask(work, callID);
      const recovered = await sender.nextTurn("read-only task retry through the Pi tool");
      const recoveredReceipt = toolResultsIn(recovered.request).at(-1);
      expect(recoveredReceipt?.is_error).toBe(false);
      expect(recoveredReceipt?.text).toContain(offered.task_id);
      recovered.reply([text("The original task receipt was recovered.")]);
    }
    const retry = await post(TASK_SEND_PATH, sender.sid, submission.body);
    expect(retry.status).toBe(200);
    const confirmed = TaskReceiptSchema.parse(await retry.json());
    expect(confirmed.recipient).toBe(recipient.sid);
    expect(confirmed.task_id).toBe(offered.task_id);
    if (control !== "lost-ack") expect(tool?.text).toContain(confirmed.task_id);
    const changedTarget = await post(TASK_SEND_PATH, sender.sid, { ...submission.body, target_session: sender.sid });
    expect(changedTarget.status).toBe(409);
    const taskWakeCount = control === "lost-ack" || switchInHostInput ? 2 : 1;
    expect(wakes).toHaveLength(taskWakeCount);
    expect(recipient.taskClaimReplies).toHaveLength(control === "lost-ack" || switchInHostInput ? 2 : 1);
    if (switchInHostInput) {
      expect(TaskWakeSchema.parse(JSON.parse(wakes[1]?.data ?? "null"))).toEqual({ task_id: offered.task_id });
      expect(wakes[1]?.reply || undefined).toBeUndefined();
      console.log("held wake reached the intended receiver with its original task ID and body");
    }
    if (control === "lost-ack") {
      const readback = TaskFrameSchema.parse(recipient.taskClaimReplies[1]);
      expect(TaskWakeSchema.parse(JSON.parse(wakes[1]?.data ?? "null"))).toEqual({ task_id: offered.task_id });
      expect(wakes[1]?.reply || undefined).toBeUndefined();
      expect(readback).toMatchObject({ task_id: offered.task_id, read_only: true });
      expect(readback.instance).not.toBe(offered.instance);
      console.log("exact-session task recovered after an unknown outcome with one read-only claim");
    }
    const receiptPosts = recipient.requests.filter((row) => row.path === TASK_RECEIPT_PATH);
    expect(receiptPosts.map((row) => row.body.offer_id)).toEqual([
      TaskFrameSchema.parse(recipient.taskClaimReplies.at(-1)).offer_id,
    ]);

    expect(await storedWatermark(), "the admitted native task writes no ordinary notification").toBe(beforeNative);
    if (control === "model") {
      await recipient.command({ type: "prompt", message: nativeTask });
      (await recipient.nextTurn("planted second real model request")).reply([text("Extra task observed.")]);
      await recipient.settled();
    }
    const inboxRows = await readInbox();
    const matching = inboxRows.filter((entry) => entry.event_id === confirmed.task_id);
    const journal = await recipient.journal();
    const journalUsers = nativeUsers(journal);
    const nativeRows = journalUsers.filter((entry) => entry.tag === confirmed.task_id);
    const modelRequests = recipient.turns.filter((turn) => taskInModel(turn.request.body));
    console.log("exact-session task counts", JSON.stringify({
      journal: nativeRows.length, inbox: matching.length, model: modelRequests.length,
    }));
    expect(nativeRows.length, "exact-session task tagged native user journal rows").toBe(1);
    expect(nativeRows.map(nativeText)).toEqual([nativeTask]);
    expect(matching.length, `exact-session task inbox receipts (${modelRequests.length} matching model requests)`).toBe(1);
    expect(matching).toEqual([{ event_id: confirmed.task_id, from: sender.sid, summary: work }]);
    expect(modelRequests.length, `exact-session task model requests (${matching.length} matching inbox receipts)`).toBe(1);
    checkTaskJournal(journal, confirmed.task_id, recipient.sid);
    expect(journalContains(journal, journalCalibration)).toBe(true);
    expect(journalContains(journal, work), "the session stores the task's text as its user row").toBe(true);
    for (const refusedBody of [refusedTask, unenrolledTask, absentPrior]) {
      expect(inboxRows.some((entry) => entry.summary === refusedBody)).toBe(false);
      expect(journalContains(journal, refusedBody)).toBe(false);
      expect(recipient.turns.some((turn) => newestMessage(turn.request.body).includes(refusedBody))).toBe(false);
      expect(ordinaryBodies.some((body) => body.includes(refusedBody))).toBe(false);
    }
    expect(recipient.turns.some((turn) => modelUserText(turn.request.body).includes(routine)),
      "the refused routine body reached the provider as user text").toBe(false);
    if (!switchInHostInput && control !== "lost-ack") {
      expect(recipient.turns.some((turn) => toolResultsIn(turn.request).some((result) => result.text.includes(routine))),
        "the solicited Inbox output names the routine body").toBe(true);
      // The refused copy backs off while the task settles: each later delivery follows the recipient's
      // refusal of the one before, no sooner than the relay's nak ladder allows (1 s after the first
      // refusal, then 2 s, 4 s, ...). How many copies arrive depends on how long the task took, so a
      // count at this moment would prove nothing.
      const early = routineDeliveries.slice(1).flatMap((next, index) => {
        const refusedAt = refusals.get(routineDeliveries[index]?.reply ?? "");
        const rung = 1_000 * 2 ** index;
        if (refusedAt !== undefined && next.at - refusedAt >= rung - 250) return [];
        return [{ delivery: index + 2, rung, waited: refusedAt === undefined ? "before any refusal" : Math.round(next.at - refusedAt) }];
      });
      expect(early, "a routine copy delivered again sooner than the relay's back-off").toEqual([]);
    }

    // A recipient busy past the sender's wait takes the task at once and runs it after its current work.
    await recipient.settled();
    const busyPrompt = "Keep the recipient busy past the sender's wait.";
    await recipient.command({ type: "prompt", message: busyPrompt });
    const busyRun = await recipient.nextTurn("the recipient's busy run", (turn) => newestMessage(turn.request.body).includes(busyPrompt));
    const claimsBeforeBusy = recipient.taskClaimReplies.length;
    await startTask(busyWork);
    const busyAnswer = await sender.nextTurn("the sender's answer while the recipient is busy");
    const busyTool = toolResultsIn(busyAnswer.request).at(-1);
    const busyFrame = TaskFrameSchema.parse(recipient.taskClaimReplies[claimsBeforeBusy]);
    expect(busyFrame).toMatchObject({ source_session: sender.sid, message: busyWork, read_only: false });
    expect(busyTool?.is_error).toBe(true);
    expect(busyTool?.text).toContain(`the recipient ${recipient.sid} took task ${busyFrame.task_id} and has not answered yet`);
    busyAnswer.reply([text("The busy recipient took the task.")]);
    await sender.settled();
    const busyTask = `Task from Envoy session ${senderID}\n\n${busyWork}`;
    expect(recipient.turns.some((turn) => modelUserTexts(turn.request.body).includes(busyTask)), "the task waits for the busy run").toBe(false);
    busyRun.reply([text("Busy work done.")]);
    const queued = await recipient.nextTurn("the busy recipient's model request for its queued task", (turn) =>
      modelUserText(turn.request.body) === busyTask);
    queued.reply([text("Task observed.")]);
    await recipient.settled();
    const busyCall = z.string().min(1).parse(
      sender.requests.find((request) => request.path === TASK_SEND_PATH && request.body.message === busyWork)?.body.call_id
    );
    await startTask(busyWork, busyCall);
    const busyChecked = await sender.nextTurn("the sender's check after the busy recipient answered");
    const busyReceipt = toolResultsIn(busyChecked.request).at(-1);
    expect(busyReceipt?.is_error).toBe(false);
    expect(busyReceipt?.text).toContain(`task ${busyFrame.task_id} reached ${recipient.sid}`);
    busyChecked.reply([text("The busy recipient's receipt observed.")]);
    await sender.settled();
    expect(recipient.turns.filter((turn) => modelUserText(turn.request.body) === busyTask)).toHaveLength(1);
    // A check that arrives before the recipient's receipt offers the task again, and the recipient claims that offer.
    const busyClaims = recipient.taskClaimReplies.slice(claimsBeforeBusy).map((reply) => TaskFrameSchema.parse(reply).task_id);
    expect(busyClaims.length).toBeGreaterThanOrEqual(1);
    expect(new Set(busyClaims)).toEqual(new Set([busyFrame.task_id]));
    expect(await storedWatermark(), "the busy recipient's native task writes no ordinary notification").toBe(beforeNative);
    const wakesBeforeRestart = wakes.length;

    await recipient.settled();
    const supported = await registration(true);
    await recipient.restart({
      ...(control === "old-restart-routine" ? { allowRoutine: true } : {}),
      sessionID: recipientID,
      ...(oldEntry === undefined ? { untyped: true } : { entry: oldEntry }),
    });
    expect(recipient.sid).toBe(recipientID);
    if (control === "old-restart-routine") {
      if (oldEntry === undefined) throw new Error("the restart probe requires the exact old Envoy entry");
      const redelivery = await recipient.nextTurn("the genuine old Envoy entry to receive the queued ordinary copy");
      const received = ownMessages(redelivery.request.body);
      const lastAssistant = received.findLastIndex((message) => z.object({ role: z.literal("assistant") }).safeParse(message).success);
      expect(lastAssistant, "the resumed provider input includes the prior completed turn").toBeGreaterThanOrEqual(0);
      const redeliveredText = received.slice(lastAssistant + 1).flatMap((message) => {
        const parsed = nativeUserRow.shape.message.safeParse(message);
        return parsed.success ? [nativeText(parsed.data)] : [];
      });
      console.log("old Envoy provider received after its previous answer", JSON.stringify(redeliveredText));
      expect(newestMessage(redelivery.request.body)).toContain("Envoy message above arrived with no turn to read it");
      expect(redeliveredText.join("\n"), "the provider reads the actual redelivered body before its follow-up prompt").toContain(routine);
      const originalWatermark = await storedWatermark();
      const attempt = async (recipientActivity: string) => {
        const beforeRequests = sender.requests.length;
        const beforeStatuses = sender.taskSendStatuses.length;
        await startTask(unsupported);
        const result = await sender.nextTurn(`the sender's task result with the old recipient ${recipientActivity}`);
        const tool = toolResultsIn(result.request).at(-1);
        expect(sender.taskSendStatuses.slice(beforeStatuses), "the actual tool received one task receipt").toEqual([200]);
        expect(sender.requests.slice(beforeRequests).filter((request) => request.path.startsWith("/v1/messages/"))
          .map((request) => request.path)).toEqual([TASK_SEND_PATH]);
        expect(tool?.is_error, "the task reached the old recipient as a message").toBe(false);
        expect(tool?.text).toContain(`was stored as an ordinary message for ${recipient.sid}`);
        result.reply([text("The task reached the old recipient.")]);
        await sender.settled();
        return tool?.text;
      };
      // Each task the old recipient gets as a message starts a turn of its own once the recipient is
      // idle, and the old recipient's model reads the task's text there.
      const readsTask: NonNullable<Parameters<typeof recipient.nextTurn>[1]> = (turn) => {
        const received = ownMessages(turn.request.body);
        const lastAssistant = received.findLastIndex((message) => z.object({ role: z.literal("assistant") }).safeParse(message).success);
        return received.slice(lastAssistant + 1).some((message) => {
          const parsed = nativeUserRow.shape.message.safeParse(message);
          return parsed.success && nativeText(parsed.data).includes(unsupported);
        });
      };
      await registration(false, supported.client_instance_id);
      const busyReply = await attempt("busy");
      redelivery.reply([text("Ordinary redelivery observed.")]);
      (await recipient.nextTurn("the old recipient's turn for the task sent while it was busy", readsTask)).reply([text("Task read.")]);
      await recipient.settled();
      const idleReply = await attempt("idle");
      (await recipient.nextTurn("the idle old recipient's turn for the task", readsTask)).reply([text("Task read.")]);
      await recipient.settled();
      console.log("genuine old Envoy restart", JSON.stringify({
        oldEntry, routineModel: true, routineSequence: routineSeq, senderStatuses: [200, 200],
        busyReply, idleReply, taskWakes: wakes.length - wakesBeforeRestart,
      }));
      expect(await storedWatermark(), "each task to the old recipient is stored as a message").toBeGreaterThanOrEqual(originalWatermark + 2);
      expect(wakes).toHaveLength(wakesBeforeRestart);
      expect(ordinaryBodies.filter((body) => body.includes(unsupported)).length).toBeGreaterThanOrEqual(2);
      return;
    }
    await recipient.settled();
    // The restarted session's next model request still carries the task's text from its journal.
    const recall = "Recall the earlier task.";
    await recipient.command({ type: "prompt", message: recall });
    const recalled = await recipient.nextTurn("the restarted recipient's next model request", (turn) =>
      newestMessage(turn.request.body).includes(recall));
    expect(modelUserTexts(recalled.request.body), "the model request after the restart carries the task's text").toContain(nativeTask);
    recalled.reply([text("Recalled.")]);
    await recipient.settled();
    await registration(false, supported.client_instance_id);
    const beforeUnsupported = await storedWatermark();
    expect(await storedRoutineSeq()).toBe(routineSeq);
    const plainTask = { ...submission.body, call_id: "old-recipient-attempt", message: unsupported };
    const plain = await post(TASK_SEND_PATH, sender.sid, plainTask);
    expect(plain.status, "a recipient without native tasks gets the task as a message").toBe(200);
    const plainReceipt = TaskReceiptSchema.parse(await plain.json());
    expect(plainReceipt).toMatchObject({ recipient: recipient.sid, delivery: "message" });
    const copy = await storedNotification({ last_by_subj: notificationSubject });
    expect(atob(copy.data)).toContain(unsupported);
    expect(copy.seq).toBeGreaterThan(beforeUnsupported);
    await recipient.until("the task's ordinary copy to reach the recipient's delivery", () =>
      ordinaryBodies.some((body) => body.includes(unsupported)));
    const repeated = await post(TASK_SEND_PATH, sender.sid, plainTask);
    expect(repeated.status).toBe(200);
    expect(TaskReceiptSchema.parse(await repeated.json())).toEqual(plainReceipt);
    expect((await storedNotification({ last_by_subj: notificationSubject })).seq, "the repeat stores no second copy").toBe(copy.seq);
    const afterTurnover = nativeUsers(await recipient.journal());
    expect(afterTurnover.filter((entry) => entry.tag === confirmed.task_id)).toHaveLength(1);
    expect(afterTurnover.some((entry) => entry.tag === plainReceipt.task_id)).toBe(false);
    expect(wakes).toHaveLength(wakesBeforeRestart);
    console.log(`${oldEntry === undefined ? "stub old Pi" : "old Pi"} got the task as one stored message, with no native wake or native journal row`);
  }
);
