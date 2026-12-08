import { describe, expect, test } from "bun:test";
import { isDeepStrictEqual } from "node:util";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import {
  ATTEMPT_HOSTS,
  ATTEMPT_KINDS,
  type AttemptHandoffMode,
  type AttemptHost,
  type AttemptKind,
  type AttemptOrder,
  advanceOrderState,
  formatOrderStep,
  handoffModesFor,
  initialOrderState,
  modelExpectation,
  modelStateName,
  nextOrderSteps,
  ORDER_OUTCOMES,
  type OrderEvent,
  type OrderStep,
  type OrderVariant,
  orderStateKey,
  settleOrderState,
} from "../src/attempt-table";
import {
  ATTEMPT_MESSAGE_ID,
  ATTEMPT_SESSION_ID,
  type DispatchRoute,
  FakeDispatch,
  type OrderGraphNode,
  orderSummary,
  ordersFor,
} from "./attempt-orders";

const actor = { kind: "session", id: ATTEMPT_SESSION_ID } as const;
const root = `http://dispatch.test/api/v1/messages/${ATTEMPT_MESSAGE_ID}`;

/** Build scenario witnesses by selecting real, individually identified model boundaries. */
function scenario(
  events: readonly OrderEvent[],
  host: AttemptHost,
  kind: AttemptKind,
  mode: AttemptHandoffMode = handoffModesFor(host)[0]
): { order: AttemptOrder; variant: OrderVariant } {
  const variant = { host, kind, mode };
  let state = initialOrderState();
  const order: OrderStep[] = [];
  for (const event of events) {
    const step = nextOrderSteps(state, variant).steps.find(
      (step) => step.event === event && step.generation === state.generation
    );
    if (step === undefined)
      throw new Error(`No ${event} after ${order.map(formatOrderStep).join(" → ")}`);
    order.push(step);
    state = advanceOrderState(state, step, variant);
  }
  return { order, variant };
}
function witness(node: OrderGraphNode): AttemptOrder {
  const result: OrderStep[] = [];
  let cursor: OrderGraphNode | undefined = node;
  while (cursor?.via !== undefined) {
    result.push(cursor.via);
    cursor = cursor.parent;
  }
  return result.reverse();
}

for (const host of ATTEMPT_HOSTS) {
  for (const kind of ATTEMPT_KINDS) {
    for (const mode of handoffModesFor(host)) {
      test(`${host}/${kind}/${mode}: all bounded order paths are unique, covered and have one outcome`, () => {
        const generated = ordersFor(host, kind, mode);
        const variant = { host, kind, mode };
        const rows = ORDER_OUTCOMES.filter(
          (row) => row.hosts.includes(host) && row.kinds.includes(kind) && row.modes.includes(mode)
        );
        const reachedOutcomes = new Set<string>();
        const reachedCells = new Set<string>();
        // Induction over the DAG checks the complete path tree, not a sample of it:
        // unique outgoing identities give unique orders; every allowed edge is present;
        // each node's exact path count includes itself and every outgoing suffix.
        for (const node of generated.graph) {
          const choices = nextOrderSteps(node.state, variant);
          const labels = node.edges.map((edge) => formatOrderStep(edge.step));
          if (new Set(labels).size !== labels.length)
            throw new Error(`Duplicate next boundary at ${orderStateKey(node.state)}`);
          if (!isDeepStrictEqual(labels, choices.steps.map(formatOrderStep)))
            throw new Error("A causal extension was dropped");
          const count =
            (node.state.framed ? 1n : 0n) +
            node.edges.reduce((sum, edge) => sum + edge.target.paths, 0n);
          if (count !== node.paths)
            throw new Error(`Path count mismatch: ${count} != ${node.paths}`);
          for (const edge of node.edges)
            reachedCells.add(`${modelStateName(node.state)}/${edge.step.event}/order`);
          if (!node.state.framed) continue;
          const final = settleOrderState(node.state, variant);
          const observed = modelExpectation(final);
          const matches = rows.filter((row) => isDeepStrictEqual(row.expect, observed));
          if (matches.length !== 1)
            throw new Error(
              `${host}/${kind}/${mode}: ${matches.length} outcomes for ${JSON.stringify(observed)} after ${witness(node).map(formatOrderStep).join(" → ")}`
            );
          if (!reachedOutcomes.has(matches[0].key)) {
            const order = witness(node);
            expect(rows.filter((row) => row.when(order)).map((row) => row.key)).toEqual([
              matches[0].key,
            ]);
            reachedOutcomes.add(matches[0].key);
          }
        }
        // Behavioral coverage obligations prevent loss of the live frame/pass races.
        expect(reachedCells.has("accept-open/redeliver/order")).toBe(true);
        expect(reachedCells.has("accept-open/pass/order")).toBe(true);
        expect(reachedCells.has("restored-unwritten-no-live-hold/pass/order")).toBe(true);
        if (host !== "codex")
          expect(reachedCells.has("restored-unwritten-no-live-hold/stop/order")).toBe(true);
        if (kind === "command" && host !== "codex") {
          expect(reachedCells.has("command-started/restart/order")).toBe(true);
          expect(reachedCells.has("command-interrupted/pass/order")).toBe(true);
        }
        // Also exercise the iterator itself. The DAG proof above covers ALL paths;
        // this finite window detects an iterator that repeats or mutates yielded arrays.
        const seen = new Set<string>();
        for (const order of generated.orders) {
          const key = order.map(formatOrderStep).join(" → ");
          if (seen.has(key)) throw new Error(`Iterator repeated ${key}`);
          seen.add(key);
          if (seen.size === 128) break;
        }
        expect(BigInt(seen.size) <= generated.count).toBe(true);
        console.log(orderSummary(generated));
        console.log(
          `${host}/${kind}/${mode}: ${reachedCells.size} state/event cells reached; ${reachedOutcomes.size} disjoint outcome rows reached`
        );
      });
    }
  }
}

test("Stop before a host effect stays schedulable, including before the restored process's first pass", () => {
  for (const host of ["claude", "pi"] as const) {
    for (const kind of ATTEMPT_KINDS) {
      const effect = kind === "plain" ? "write" : "command-start";
      const { order, variant } = scenario(
        ["frame", "accept", "answer", "stop", effect, "stop-answer"],
        host,
        kind
      );
      const state = order.reduce(
        (state, step) => advanceOrderState(state, step, variant),
        initialOrderState()
      );
      expect(modelExpectation(settleOrderState(state, variant))).toMatchObject({
        sees: "not-run",
        written: 0,
        commandRuns: 0,
        replyPosts: 0,
      });
    }
    const { order, variant } = scenario(
      ["frame", "accept", "answer", "restart", "stop", "stop-answer", "pass", "pass"],
      host,
      "plain"
    );
    const state = order.reduce(
      (state, step) => advanceOrderState(state, step, variant),
      initialOrderState()
    );
    expect(state.passes).toEqual([0, 2]);
    expect(modelExpectation(settleOrderState(state, variant)).sees).toBe("not-run");
  }
});

test("an unsent Stop answer becomes a Stop error, not a silently recorded withdrawal", () => {
  for (const restart of [false, true]) {
    const events: OrderEvent[] = ["frame", "stop", ...(restart ? ["restart" as const] : [])];
    const { order, variant } = scenario(events, "pi", "plain");
    const state = order.reduce(
      (state, step) => advanceOrderState(state, step, variant),
      initialOrderState()
    );
    expect(modelExpectation(settleOrderState(state, variant))).toMatchObject({
      sees: "stop-failed",
      written: 0,
      replyPosts: 1,
      dispatch: { stored: "stop-error" },
    });
  }
});

test("queued, started and completed commands recover differently, and a started command is not an unstarted Stop candidate", () => {
  for (const host of ["claude", "pi"] as const) {
    for (const [middle, outcome, runs] of [
      [[], "not_sent", 0],
      [["command-start"], null, 1],
      [["command-start", "command-result"], "ran", 1],
    ] as const) {
      const { order, variant } = scenario(
        ["frame", "accept", "answer", ...middle, "restart"],
        host,
        "command"
      );
      const state = order.reduce(
        (state, step) => advanceOrderState(state, step, variant),
        initialOrderState()
      );
      expect(modelExpectation(settleOrderState(state, variant))).toMatchObject({
        written: 0,
        commandRuns: runs,
        dispatch: { commandOutcome: outcome },
      });
    }
    const { order, variant } = scenario(
      ["frame", "accept", "answer", "command-start", "restart", "stop"],
      host,
      "command"
    );
    const state = order.reduce(
      (state, step) => advanceOrderState(state, step, variant),
      initialOrderState()
    );
    expect(state.withdrawn).toBe(false);
    expect(modelExpectation(settleOrderState(state, variant)).sees).toBe("result-unknown");
  }
});

test("host handoff completion never commits the broker ACK and live redelivery can read a stale snapshot", () => {
  const { order, variant } = scenario(
    ["frame", "accept", "answer", "handoff-complete", "redeliver"],
    "claude",
    "plain",
    "mod-prompt"
  );
  let state = order.reduce(
    (state, step) => advanceOrderState(state, step, variant),
    initialOrderState()
  );
  expect(state.hostHandoffComplete).toBe(true);
  expect(state.relayAckCommitted).toBe(false);
  expect(state.requests.some((request) => request.id.route === "recover")).toBe(true);
  state = advanceOrderState(state, { event: "restart", generation: 0, occurrence: 1 }, variant);
  expect(state.hostHandoffComplete).toBe(false);
  expect(state.relayAckCommitted).toBe(false);
});

test("settlement recreates a native receipt queued behind a dead recovery owner", () => {
  const { order, variant } = scenario(
    ["frame", "accept", "answer", "handoff-complete", "redeliver", "write", "restart", "pass"],
    "claude",
    "plain",
    "mod-prompt"
  );
  const state = order.reduce(
    (state, step) => advanceOrderState(state, step, variant),
    initialOrderState()
  );
  expect(state.written).toBe(true);
  expect(state.receipt).toBe(false);
  expect(modelExpectation(settleOrderState(state, variant))).toMatchObject({
    written: 1,
    replyPosts: 0,
    dispatch: { writeReceipt: "written" },
  });
});

test("settlement finishes a Codex recovery handoff before confirming its queued native write", () => {
  const { order, variant } = scenario(
    ["frame", "restart", "pass", "recover", "accept", "answer"],
    "codex",
    "plain"
  );
  const state = order.reduce(
    (state, step) => advanceOrderState(state, step, variant),
    initialOrderState()
  );
  expect(state.ready).toBe(true);
  expect(state.owner).toBe(true);
  expect(modelExpectation(settleOrderState(state, variant))).toMatchObject({
    written: 1,
    cards: 0,
    replyPosts: 0,
    dispatch: { writeReceipt: "written" },
  });
});

test("a live queued command's withdrawal still recovers after taking the no-acceptance path", () => {
  const { order, variant } = scenario(
    [
      "frame",
      "command-start",
      "restart",
      "redeliver",
      "recover",
      "accept",
      "answer",
      "stop",
      "pass",
      "pass",
    ],
    "pi",
    "command"
  );
  const state = order.reduce(
    (state, step) => advanceOrderState(state, step, variant),
    initialOrderState()
  );
  expect(state.unacceptedPathTaken).toBe(true);
  expect(state.command).toBe("queued");
  expect(modelExpectation(settleOrderState(state, variant))).toMatchObject({
    sees: "stop-failed",
    written: 0,
    commandRuns: 0,
    replyPosts: 1,
  });
});

const fixtureToken = "attempt-order-fixture";
/** Raw HTTP leaves dead-generation awaits inert, without a real client's deadline timer. */
function post(
  dispatch: FakeDispatch,
  route: Exclude<DispatchRoute, "stop-answer">,
  body: Record<string, unknown> = {},
  fetcher = dispatch.fetch,
  followUp = false
): Promise<Response> {
  const path =
    route === "reply"
      ? `reply${followUp ? "?follow_up=true" : ""}`
      : `deliveries/1/${route}${route === "accept" ? "?write_receipt=required" : ""}`;
  return fetcher(`${root}/${path}`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${fixtureToken}`,
      "Content-Type": "application/json",
      "Idempotency-Key": `${route}-${dispatch.posts.length}`,
    },
    body: JSON.stringify({ actor, ...(route === "reply" ? { attempt: 1 } : {}), ...body }),
  });
}
async function acceptedDispatch(body = "A person's Send"): Promise<FakeDispatch> {
  const dispatch = new FakeDispatch({ body });
  const accepting = post(dispatch, "accept");
  await dispatch.arrived("accept");
  dispatch.commitAccept();
  dispatch.answerAccept();
  await accepting;
  return dispatch;
}

describe("Dispatch at the held HTTP and agent-stream boundaries", () => {
  test("the real client receives held no-acceptance snapshots, idempotent accepts, a written receipt, and first-reply replays", async () => {
    const dispatch = new FakeDispatch({ body: "/model example" });
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential(fixtureToken),
      dispatch.fetch
    );
    const recovery = client
      .recoverMessageDelivery(ATTEMPT_MESSAGE_ID, 1, { actor })
      .catch((error: unknown) => error);
    await dispatch.arrived("recover");
    const accepting = client.acceptMessageDelivery(
      ATTEMPT_MESSAGE_ID,
      1,
      { actor },
      { writeReceipt: "required" }
    );
    await dispatch.arrived("accept");
    expect(dispatch.observation().accepted).toBe(false);
    dispatch.commitAccept();
    dispatch.answerRecover();
    expect(await recovery).toMatchObject({ code: "RECOVER_NO_ACCEPTANCE", status: 409 });
    dispatch.answerAccept();
    expect(await accepting).toMatchObject({
      accepted_as: "user_turn",
      body: "/model example",
      write_receipt: "pending",
    });
    const repeat = client.acceptMessageDelivery(
      ATTEMPT_MESSAGE_ID,
      1,
      { actor },
      { writeReceipt: "required" }
    );
    await dispatch.arrived("accept", 2);
    dispatch.commitAccept();
    dispatch.answerAccept();
    expect(await repeat).toMatchObject({ write_receipt: "pending" });
    const recovered = client.recoverMessageDelivery(ATTEMPT_MESSAGE_ID, 1, { actor });
    await dispatch.arrived("recover", 2);
    dispatch.answerRecover();
    expect(await recovered).toMatchObject({ accepted_as: "user_turn", write_receipt: "pending" });
    const writing = client.confirmMessageDeliveryWritten(ATTEMPT_MESSAGE_ID, 1, { actor });
    await dispatch.arrived("written");
    expect(dispatch.observation().writeReceipt).toBe("none");
    dispatch.commitReplies();
    expect(await writing).toMatchObject({
      write_receipt: "written",
      written_at: "2026-09-30T00:00:00Z",
    });
    const first = client.deliveryReply("message", ATTEMPT_MESSAGE_ID, {
      actor,
      attempt: 1,
      body: "first result",
      command_outcome: "ran",
    });
    await dispatch.arrived("reply");
    const second = client.deliveryReply("message", ATTEMPT_MESSAGE_ID, {
      actor,
      attempt: 1,
      body: "second result",
      command_outcome: "refused",
    });
    await dispatch.arrived("reply", 2);
    dispatch.commitReplies();
    await first;
    await second;
    expect(
      dispatch.posts.filter((post) => post.route === "reply").map((post) => post.body.body)
    ).toEqual(["first result", "second result"]);
    expect(dispatch.observation()).toEqual({
      accepted: true,
      writeReceipt: "written",
      stored: "reply",
      commandOutcome: "ran",
    });
  });

  test("a new accept can commit before an old accept, whose answer must never wake a dead process", async () => {
    const dispatch = new FakeDispatch();
    const oldFetch = dispatch.fetch;
    let oldWoke = false;
    void post(dispatch, "accept", {}, oldFetch).then(() => {
      oldWoke = true;
    });
    await dispatch.arrived("accept");
    const oldID = dispatch.posts[0].sequence;
    dispatch.restartProcess();
    const recovering = post(dispatch, "recover");
    await dispatch.arrived("recover");
    dispatch.answerRecover();
    expect((await recovering).status).toBe(409);
    const accepting = post(dispatch, "accept");
    await dispatch.arrived("accept", 2);
    const newID = dispatch.posts.at(-1)?.sequence;
    expect(newID).toBeDefined();
    dispatch.commitAccept(newID);
    dispatch.answerAccept(newID);
    expect(await (await accepting).json()).toMatchObject({ accepted_as: "user_turn" });
    dispatch.commitAccept(oldID);
    dispatch.answerAccept(oldID);
    expect(oldWoke).toBe(false);
    expect(dispatch.observation().accepted).toBe(true);
    await expect(post(dispatch, "recover", {}, oldFetch)).rejects.toThrow("Dead generation 0");
    expect(dispatch.failure?.message).toContain("Dead generation 0");
  });

  test("reply commits and answers are separately targeted and can race in either commit order", async () => {
    const dispatch = await acceptedDispatch("/example");
    let firstAnswered = false;
    const first = post(dispatch, "reply", { body: "first" }).then((response) => {
      firstAnswered = true;
      return response;
    });
    await dispatch.arrived("reply");
    const firstID = dispatch.posts.at(-1)?.sequence;
    const second = post(dispatch, "reply", { body: "second", command_outcome: "ran" });
    await dispatch.arrived("reply", 2);
    const secondID = dispatch.posts.at(-1)?.sequence;
    if (firstID === undefined || secondID === undefined)
      throw new Error("Reply arrival lost its identity");
    dispatch.commitReply(secondID);
    dispatch.commitReply(firstID);
    expect(firstAnswered).toBe(false);
    expect(dispatch.replyPosts).toBe(2);
    dispatch.answerReply(firstID);
    dispatch.answerReply(secondID);
    expect(await (await first).json()).toMatchObject({ body: "second", duplicate: true });
    expect(await (await second).json()).toMatchObject({ body: "second" });
    expect(dispatch.observation().commandOutcome).toBe("ran");
  });

  test("error, positive write, body replacement, and intentional follow-up retain their different server semantics", async () => {
    const dispatch = await acceptedDispatch("/example");
    const written = post(dispatch, "written");
    await dispatch.arrived("written");
    dispatch.commitReplies();
    expect(await (await written).json()).toMatchObject({ written_at: "2026-09-30T00:00:00Z" });
    const error = post(dispatch, "reply", { error: "host failed" });
    await dispatch.arrived("reply");
    dispatch.commitReplies();
    expect(await (await error).json()).toMatchObject({
      state: "failed",
      written_at: "2026-09-30T00:00:00Z",
    });
    const body = post(dispatch, "reply", { body: "still waiting" });
    await dispatch.arrived("reply", 2);
    dispatch.commitReplies();
    expect((await body).status).toBe(201);
    const follow = post(
      dispatch,
      "reply",
      { body: "known output", command_outcome: "ran" },
      dispatch.fetch,
      true
    );
    await dispatch.arrived("reply", 3);
    dispatch.commitReplies();
    expect((await follow).status).toBe(201);
    expect(dispatch.observation()).toMatchObject({
      stored: "reply",
      writeReceipt: "written",
      commandOutcome: "ran",
    });
    const repeat = post(
      dispatch,
      "reply",
      { body: "known output", command_outcome: "refused" },
      dispatch.fetch,
      true
    );
    await dispatch.arrived("reply", 4);
    dispatch.commitReplies();
    expect(await (await repeat).json()).toMatchObject({ body: "known output", duplicate: true });
    expect(dispatch.observation().commandOutcome).toBe("ran");
  });

  test("a stale recovery stays stale across Stop; Stop's stream answer is not a reply HTTP post", async () => {
    const dispatch = await acceptedDispatch();
    const recovery = post(dispatch, "recover");
    await dispatch.arrived("recover");
    const stopID = dispatch.holdStopAnswer({
      v: 1,
      outcome: "stopped",
      withdrawn: [ATTEMPT_MESSAGE_ID],
    });
    expect(dispatch.commitReplies()).toBe(0);
    expect(dispatch.withdrawn).toBe(false);
    dispatch.answerStop(stopID);
    dispatch.answerRecover();
    expect(await (await recovery).json()).not.toHaveProperty("answered");
    const writing = post(dispatch, "written");
    await dispatch.arrived("written");
    dispatch.commitReplies();
    expect(await (await writing).json()).toMatchObject({
      answered: true,
      write_receipt: "written",
      withdrawn_at: "2026-09-30T00:00:00Z",
    });
    expect(dispatch.observation()).toMatchObject({ stored: "withdrawn", writeReceipt: "written" });
  });

  test("an unsent Stop answer is lost without restart, and an arrived HTTP reply survives restart", async () => {
    const dispatch = await acceptedDispatch("/example");
    dispatch.holdStopAnswer({ v: 1, outcome: "stopped", withdrawn: [ATTEMPT_MESSAGE_ID] });
    dispatch.loseStopAnswers();
    expect(dispatch.answerStop()).toBe(false);
    void post(dispatch, "reply", { body: "known refusal", command_outcome: "refused" });
    await dispatch.arrived("reply");
    const id = dispatch.posts.at(-1)?.sequence;
    if (id === undefined) throw new Error("No reply identity");
    dispatch.restartProcess();
    dispatch.commitReply(id);
    dispatch.answerReply(id);
    expect(dispatch.observation()).toMatchObject({ stored: "refusal", commandOutcome: "refused" });
    expect(dispatch.withdrawn).toBe(false);
  });

  test("the first committed command result or withdrawal wins in both server commit orders", async () => {
    for (const stopFirst of [false, true]) {
      const dispatch = await acceptedDispatch("/prompt-producing-example");
      const result = post(dispatch, "reply", { body: "produced a prompt", command_outcome: "ran" });
      await dispatch.arrived("reply");
      const id = dispatch.posts.at(-1)?.sequence;
      if (id === undefined) throw new Error("No command reply identity");
      const stop = dispatch.holdStopAnswer({
        v: 1,
        outcome: "stopped",
        withdrawn: [ATTEMPT_MESSAGE_ID],
      });
      if (stopFirst) dispatch.answerStop(stop);
      dispatch.commitReply(id);
      dispatch.answerReply(id);
      await result;
      if (!stopFirst) dispatch.answerStop(stop);
      expect(dispatch.observation()).toMatchObject(
        stopFirst
          ? { stored: "withdrawn", commandOutcome: null }
          : { stored: "reply", commandOutcome: "ran" }
      );
    }
  });

  test("written without acceptance is forbidden; recovery of a Stop error is answered without inventing a write", async () => {
    const dispatch = new FakeDispatch();
    const forbidden = post(dispatch, "written");
    await dispatch.arrived("written");
    dispatch.commitReplies();
    expect(await (await forbidden).json()).toMatchObject({ code: "ACCEPT_FORBIDDEN" });
    const accepting = post(dispatch, "accept");
    await dispatch.arrived("accept");
    dispatch.commitAccept();
    dispatch.answerAccept();
    await accepting;
    const error = post(dispatch, "reply", { error: "The Stop withdrew this Send." });
    await dispatch.arrived("reply");
    dispatch.commitReplies();
    await error;
    const recovered = post(dispatch, "recover");
    await dispatch.arrived("recover");
    dispatch.answerRecover();
    expect(await (await recovered).json()).toMatchObject({
      answered: true,
      state: "failed",
      write_receipt: "pending",
    });
    expect(dispatch.observation()).toEqual({
      accepted: true,
      writeReceipt: "none",
      stored: "stop-error",
      commandOutcome: null,
    });
  });
});
