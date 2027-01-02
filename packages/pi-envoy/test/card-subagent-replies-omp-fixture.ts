import { expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { EnvelopeSchema } from "@legion/contracts";
import {
  call,
  newestMessage,
  pluginCall,
  type Request,
  toolResultJSON,
  toolResultsIn,
} from "@legion/pi-shared/test/omp-harness";
import { decode } from "@toon-format/toon";
import { z } from "zod";
import {
  createCardDeliveryFixture,
  subagentNoticeFile,
  type Turn,
  text,
} from "./card-delivery-fixture";

const { cleanupRow, skip, startSession } = createCardDeliveryFixture();

export { cleanupRow, skip };

function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

export async function noticesToSubagent(): Promise<void> {
  const session = await startSession({
    answerNonToolCalls: true,
    subagentDirect: true,
    showsSubagentNotices: true,
  });
  const assignment = "Look up your Envoy address.";
  const parentPrompt = "Start the worker that looks up its address.";
  const childTurn = (turn: Turn) => {
    const messages = conversation(turn.request);
    return messages.includes(assignment) && !messages.includes(parentPrompt);
  };

  await session.command({ type: "prompt", message: parentPrompt });
  const first = await session.nextTurn("the parent's first model request");
  first.reply([
    call("task", {
      i: "Starting worker",
      context: "The worker has its own conversation.",
      tasks: [{ name: "Worker", task: assignment, solutionSpace: "Use Envoy." }],
    }),
  ]);
  const child = await session.nextTurn(
    "the worker starts with the write tool",
    (turn) => childTurn(turn) && JSON.stringify(turn.request.body.tools ?? []).includes('"write"')
  );
  child.reply([pluginCall(child.request, "envoy_whoami", {})]);
  const identified = await session.nextTurn("the worker reads its Envoy address", childTurn);
  const whoami = toolResultsIn(identified.request).at(-1);
  if (whoami === undefined || whoami.is_error) {
    throw new Error(newestMessage(identified.request.body));
  }
  const { session_id: address } = z
    .object({ session_id: z.string().min(1) })
    .parse(toolResultJSON(whoami));
  const worker = address.split("~").at(-1) ?? "";

  const show = async (state: "idle" | "working", step: "sent" | "written"): Promise<string> => {
    const notice = `Envoy inbound unavailable while ${state}: ${randomUUID()}`;
    const asked = subagentNoticeFile(session.root, state, worker);
    await writeFile(asked, notice);
    await session.until(`the notice to be ${step} while the worker is ${state}`, async () =>
      (await Bun.file(`${asked}-${step}`).exists()) ? true : undefined
    );
    return notice;
  };

  const whileWorking = await show("working", "sent");
  identified.reply([pluginCall(identified.request, "envoy_whoami", {})]);
  const told = await session.nextTurn("the worker's next request in that turn", childTurn);
  expect(conversation(told.request)).toContain(whileWorking);
  const parentTurn = (turn: Turn) => !childTurn(turn);
  const started = await session.nextTurn("the parent goes on beside the worker", parentTurn);
  started.reply([text("The worker runs.")]);
  told.reply([text("I know my address.")]);
  const parent = await session.nextTurn("the parent sees the task result", parentTurn);
  expect(conversation(parent.request)).toContain("I know my address.");
  parent.reply([text("Done.")]);

  const earlier = session.turns.filter(childTurn).length;
  const whileIdle = await show("idle", "written");
  const message = `Go on with the address. ${randomUUID()}`;
  const eventID = randomUUID();
  await session.agentFrame(
    EnvelopeSchema.parse({
      event_id: eventID,
      source: "agent",
      source_event_id: eventID,
      source_session: "ses_peer",
      topic: `notifications.agent.${address}`,
      dedupe_key: `agent.${address}.${eventID}`,
      issued_at: Date.now(),
      payload_summary: message,
      payload: message,
      trace_id: eventID,
    })
  );
  const woken = await session.nextTurn("the worker reads the message", childTurn);
  expect(conversation(woken.request)).toContain(message);
  expect(conversation(woken.request)).toContain(whileIdle);
  expect(session.turns.filter(childTurn)).toHaveLength(earlier + 1);
  woken.reply([text("I read both.")]);
  await session.settled();
}

export async function directReply(
  scenario: "active" | "parked" | "legacy listener" | "[worker-thread]" | "[worker-thread] parked"
): Promise<void> {
  const supported = scenario !== "legacy listener";
  const parkedWorker = scenario === "[worker-thread] parked";
  const parked = scenario === "parked" || parkedWorker;
  const workerThread = scenario === "[worker-thread]" || parkedWorker;
  const session = await startSession({
    answerNonToolCalls: true,
    subagentDirect: supported,
    watchAgentParking: parked,
    ...(parked && !workerThread ? { config: ["task:", "  agentIdleTtlMs: 100"] } : {}),
    ...(workerThread
      ? {
          probeTaskThreads: true,
          config: [
            "task:",
            "  workerThreads: 1",
            "  maxConcurrency: 16",
            ...(parkedWorker ? ["  agentIdleTtlMs: 100"] : []),
            "tools:",
            "  xdev: false",
            "  commands: false",
          ],
        }
      : {}),
  });
  const peer = await startSession();
  const assignment = "Ask the peer a question.";
  const assignments = workerThread
    ? Array.from({ length: 9 }, (_, index) => `[task-thread ${index + 1}] ${assignment}`)
    : [assignment];
  let replyingAssignment = assignment;
  const parentPrompt = "Start the worker that asks a peer.";
  const question = `Can the fixture proceed? ${randomUUID()}`;
  const answer = `The fixture can proceed. ${randomUUID()}`;
  const turnFor = (turn: Turn, task: string) => {
    const messages = conversation(turn.request);
    return messages.includes(task) && !messages.includes(parentPrompt);
  };
  const childTurn = (turn: Turn) => turnFor(turn, replyingAssignment);
  const parentTurn = workerThread
    ? (turn: Turn) => conversation(turn.request).includes(parentPrompt)
    : (turn: Turn) => !childTurn(turn);
  const sessionTool = (turn: Turn, name: string, args: Record<string, unknown> = {}) =>
    pluginCall(turn.request, name, args);

  await peer.command({ type: "prompt", message: "Wait for an Envoy question." });
  const waiting = await peer.nextTurn("the peer's first model request");
  waiting.reply([text("Ready.")]);
  await peer.settled();

  await session.command({ type: "prompt", message: parentPrompt });
  const first = await session.nextTurn("the parent's first model request");
  first.reply([
    call("task", {
      i: "Starting reply worker",
      context: "The worker has its own conversation.",
      tasks: assignments.map((task, index) => ({
        name: workerThread ? `Worker${index + 1}` : "Worker",
        task,
        solutionSpace: "Ask the peer with Envoy.",
      })),
    }),
  ]);
  let child: Turn;
  let workerSessionId: string | undefined;
  if (workerThread) {
    const firstTurns = await Promise.all(
      assignments.map((task) =>
        session.nextTurn(
          `${task} offers its thread probe`,
          (turn) =>
            turnFor(turn, task) &&
            JSON.stringify(turn.request.body.tools ?? []).includes('"fixture_task_thread"')
        )
      )
    );
    for (const turn of firstTurns) turn.reply([call("fixture_task_thread", {})]);
    const placements = await Promise.all(
      assignments.map(async (task) => {
        const turn = await session.nextTurn(`${task} reports its thread`, (turn) =>
          turnFor(turn, task)
        );
        const probe = toolResultsIn(turn.request).at(-1);
        if (probe === undefined || probe.is_error) {
          throw new Error(newestMessage(turn.request.body));
        }
        const { main, sessionId } = z
          .object({ main: z.boolean(), sessionId: z.string().min(1) })
          .parse(toolResultJSON(probe));
        return { task, turn, main, sessionId };
      })
    );
    const offMain = placements.filter(({ main }) => !main);
    expect(offMain, "exactly one of the nine tasks must execute on a worker thread").toHaveLength(
      1
    );
    const worker = offMain[0];
    if (worker === undefined) throw new Error("Oh My Pi placed no task on a worker thread");
    ({ task: replyingAssignment, turn: child, sessionId: workerSessionId } = worker);
    for (const placement of placements) {
      if (placement.main) placement.turn.reply([text("I kept the task slot occupied.")]);
    }
  } else {
    child = await session.nextTurn(
      "the worker starts with the write tool",
      (turn) => childTurn(turn) && JSON.stringify(turn.request.body.tools ?? []).includes('"write"')
    );
  }
  child.reply([sessionTool(child, "envoy_whoami")]);
  const identified = await session.nextTurn("the worker reads its Envoy address", childTurn);
  const whoami = toolResultsIn(identified.request).at(-1);
  if (whoami === undefined || whoami.is_error) {
    throw new Error(newestMessage(identified.request.body));
  }
  const identity = z.object({ session_id: z.string().min(1) }).parse(toolResultJSON(whoami));
  identified.reply([
    sessionTool(identified, "envoy_send", {
      session_id: peer.sid,
      message: question,
      expects_reply: "required",
    }),
  ]);
  const sent = await session.nextTurn("the worker reads the send confirmation", childTurn);
  const outbound = session.agentSends.find((event) => event.payload === question);
  if (outbound === undefined) throw new Error(newestMessage(sent.request.body));
  expect(outbound.source_session).toBe(identity.session_id);
  expect(outbound.expects_reply).toBe("required");
  expect(
    new Set(
      session.requests
        .filter(({ path }) => path === "/v1/interests/subscribe")
        .map(({ body }) => body.session_id)
    )
  ).toEqual(new Set([session.sid]));
  if (!supported) {
    expect(identity.session_id).toBe(session.sid);
    sent.reply([text("I sent the question.")]);
    const parent = await session.nextTurn(
      "the parent sees the legacy task result",
      (turn) => !childTurn(turn)
    );
    parent.reply([text("Done.")]);
    return;
  }
  expect(identity.session_id).not.toBe(session.sid);

  await peer.agentFrame(outbound);
  const received = await peer.nextTurn("the peer reads the question");
  expect(conversation(received.request)).toContain(question);
  const questionCard = (await peer.cardEntries()).find((line) => line.includes(question));
  if (questionCard === undefined) throw new Error("the peer did not persist the question");
  const { content } = z.object({ content: z.string() }).parse(JSON.parse(questionCard));
  const { envoy } = z
    .object({
      envoy: z.object({
        reply_with: z.object({
          tool: z.literal("envoy_send"),
          args: z.object({ session_id: z.string(), in_reply_to: z.string() }),
        }),
      }),
    })
    .parse(decode(content));
  if (parked) {
    sent.reply([text("I sent the question and will wait for the reply.")]);
    if (parkedWorker && workerSessionId === undefined) {
      throw new Error("the thread probe did not identify the worker session");
    }
    const marker = path.join(
      session.root,
      parkedWorker && workerSessionId !== undefined
        ? `parked-agent-${encodeURIComponent(workerSessionId)}`
        : "parked-agent"
    );
    await session.until(`Oh My Pi to park the waiting worker (${marker})`, async () =>
      (await Bun.file(marker).exists()) ? true : undefined
    );
  }
  received.reply([
    sessionTool(received, envoy.reply_with.tool, { ...envoy.reply_with.args, message: answer }),
  ]);
  const answered = await peer.nextTurn("the peer reads the reply confirmation");
  const inbound = peer.agentSends.find((event) => event.payload === answer);
  if (inbound === undefined) throw new Error(newestMessage(answered.request.body));
  expect(inbound.in_reply_to).toBe(outbound.event_id);
  expect(inbound.topic).not.toBe(`notifications.agent.${session.sid}`);
  expect(inbound.topic).toBe(`notifications.agent.${outbound.source_session}`);
  if (workerSessionId !== undefined) {
    expect(workerSessionId).not.toBe(session.sid);
    await session.expectNoNativeRelay(workerSessionId);
    await session.expectNoNativeRelay(identity.session_id);
    const nativeRegistrations = session.requests
      .filter(({ path }) => path === "/v1/interests/subscribe")
      .map(({ body }) =>
        z
          .object({
            session_id: z.string().min(1),
            client_instance_id: z.string().min(1),
            delivery: z.object({ consumer: z.literal(true), epoch: z.string().min(1) }),
          })
          .parse(body)
      );
    expect(new Set(nativeRegistrations.map(({ session_id }) => session_id))).toEqual(
      new Set([session.sid])
    );
    expect(
      new Set(nativeRegistrations.map(({ client_instance_id }) => client_instance_id)).size
    ).toBe(1);
  }
  answered.reply([text("I sent the reply.")]);

  await session.agentFrame(inbound);
  if (!parked) sent.reply([text("I sent the question.")]);
  const delivered = await session.nextTurn("the worker reads the reply", childTurn);
  expect(conversation(delivered.request)).toContain(answer);
  const handled = async () =>
    JSON.stringify(await session.journal()).includes("a task subagent took this message");
  expect(await handled()).toBe(false);
  if (parkedWorker) {
    if (workerSessionId === undefined) {
      throw new Error("the worker's original session id was not recorded");
    }
    delivered.reply([call("fixture_task_thread", {})]);
    const revived = await session.nextTurn("the revived worker reports its session id", childTurn);
    const probe = toolResultsIn(revived.request).at(-1);
    if (probe === undefined || probe.is_error) {
      throw new Error(newestMessage(revived.request.body));
    }
    expect(z.object({ sessionId: z.string().min(1) }).parse(toolResultJSON(probe)).sessionId).toBe(
      workerSessionId
    );
    revived.reply([text("I received the reply.")]);
  } else {
    delivered.reply([text("I received the reply.")]);
  }
  await session.until("the parent to record that the worker answered the reply", async () =>
    (await handled()) ? true : undefined
  );

  const parent = await session.nextTurn("the parent sees the task result", parentTurn);
  expect(conversation(parent.request)).not.toContain(answer);
  parent.reply([sessionTool(parent, "envoy_inbox")]);
  const inbox = await session.nextTurn("the parent reads its Envoy inbox", parentTurn);
  const parentInbox = toolResultsIn(inbox.request).at(-1);
  expect(parentInbox?.is_error).toBe(false);
  expect(
    z.array(z.unknown()).parse(parentInbox === undefined ? null : toolResultJSON(parentInbox))
  ).toEqual([]);
  const parentDone = `The parent finished its inbox check. ${randomUUID()}`;
  inbox.reply([text(workerThread ? parentDone : "Done.")]);
  expect(await session.cardEntries()).not.toContainEqual(expect.stringContaining(answer));
  if (workerThread) {
    const journal = await session.until(
      "the parent's inbox-check turn to reach its journal",
      async () => {
        const recorded = JSON.stringify(await session.journal());
        return recorded.includes(parentDone) ? recorded : undefined;
      }
    );
    expect(journal).not.toContain(answer);
    expect(
      session.turns.filter((turn) => conversation(turn.request).includes(answer)).every(childTurn)
    ).toBe(true);
  }
}
