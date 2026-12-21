import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import {
  type Cleanup,
  messageStream,
  ompNatsGuard,
  ownMessages,
  runLegionPane,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { span, until } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";

const { skip, setup } = ompNatsGuard();
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

const issue = "GOAL-2";
const objective = "Keep the deployment review on the plan";
const block = "recheck-gateway";
const goal = {
  goal_id: "goal-of-architect",
  issue,
  holder: { kind: "architect_role" },
  started_by: "owner@example.test",
  started_at: "2026-01-01T00:00:00Z",
  ended_at: null,
  objective: {
    title: objective,
    spec: { link: "dispatch://GOAL-2/spec@v5", version: 5 },
    plan_link: "dispatch://GOAL-2/artifact/plan-md",
  },
};

function goalScene() {
  const run = setup();
  const requests: string[] = [];
  let session = "";
  let state = "open";
  let holder = "first-holder";
  let removed = false;
  let failing = false;
  let unanswered: ReturnType<typeof Promise.withResolvers<Response>> | undefined;
  cleanup.push(() => {
    unanswered?.resolve(new Response(null, { status: 503 }));
    return Promise.resolve();
  });
  let compacted: { success?: unknown } | undefined;
  let ended = 0;
  let seq = 0;
  const idSeed = randomUUID();
  const token = `goal-${idSeed}`;
  const options = {
    name: "goal",
    nats: run.nats,
    role: "architect",
    tree: "GOAL-1",
    issue,
    prompt: "Read the issue goal now.",
    dispatch: true,
    config: ["compaction:", "  keepRecentTokens: 1"],
    onFrame(frame: object) {
      if (
        "type" in frame &&
        frame.type === "agent_end" &&
        !("isTerminal" in frame && frame.isTerminal === false)
      )
        ended++;
      if ("type" in frame && frame.type === "response" && "id" in frame && frame.id === token)
        compacted = { success: "success" in frame ? frame.success : undefined };
    },
    answer(url: URL, body: Record<string, unknown>) {
      if (url.pathname.startsWith("/v1/") && typeof body.session_id === "string")
        session = body.session_id;
      if (url.pathname === "/anthropic/v1/messages") {
        requests.push(JSON.stringify(ownMessages(body)));
        return new Response(
          messageStream(
            [{ type: "text", text: `Seen request ${requests.length}.` }],
            `msg_goal_${requests.length}`
          ),
          { headers: { "content-type": "text/event-stream" } }
        );
      }
      if (url.pathname === `/api/v2/issues/${issue}/goal`) {
        if (!failing) return Response.json({ goal });
        unanswered ??= Promise.withResolvers<Response>();
        return unanswered.promise;
      }
      if (url.pathname === `/api/v2/issues/${issue}/items`) {
        return Response.json({
          goal,
          items: [
            {
              item_id: "item-1",
              block_id: block,
              kind: "owner",
              title: "Review the private gateway",
              holder_session: holder,
              state,
              revision: seq + 1,
              ...(removed ? { removed_at: "2026-01-01T00:00:00Z" } : {}),
              ...(state === "waiting"
                ? {
                    waits_on: { kind: "ask", ref: "GOAL-2/ask/platform" },
                    check_at: "2026-01-01T00:01:00Z",
                  }
                : {}),
            },
          ],
          closed: { done: 0, dropped: 0 },
        });
      }
      if (url.pathname.endsWith("/goals")) return Response.json({ goals: [] });
      return undefined;
    },
  };
  return {
    run,
    requests,
    options,
    session: () => session,
    endCount: () => ended,
    compaction: () => compacted,
    token,
    change(update: { state?: string; holder?: string; removed?: boolean; failing?: boolean }) {
      state = update.state ?? state;
      holder = update.holder ?? holder;
      removed = update.removed ?? removed;
      failing = update.failing ?? failing;
    },
    async wake(event: number) {
      const connection = await connect({ servers: run.nats });
      try {
        const addressed = await until(
          "architect registers its session",
          () => session || undefined
        );
        const topic = `notifications.agent.${addressed}`;
        const wakeId = `${idSeed}-${event}`;
        const at = new Date();
        await sendRelayFrame({
          connection,
          newHeaders: headers,
          sessionID: addressed,
          subject: topic,
          seq: ++seq,
          payload: StringCodec().encode(
            JSON.stringify({
              event_id: wakeId,
              source: "dispatch",
              source_event_id: String(event),
              topic,
              dedupe_key: `dispatch.${wakeId}`,
              issued_at: at.valueOf(),
              payload_summary: "An item wait ended",
              trace_id: wakeId,
              payload: JSON.stringify({
                id: event,
                issue_key: issue,
                seq: event,
                type: "goal.wake",
                actor: { kind: "system", id: "dispatch" },
                created_at: at.toISOString(),
                notify: true,
                payload: {
                  goal_id: goal.goal_id,
                  issue,
                  item_id: "item-1",
                  revision: event,
                  wake_id: wakeId,
                  reason: "ask_answered",
                },
              }),
            })
          ),
        });
      } finally {
        await connection.close();
      }
    },
  };
}

function expectGoal(request: string | undefined, words: RegExp): void {
  expect(request).toBeDefined();
  const text = request ?? "";
  expect(text.match(/\[Dispatch goal context\]/gu)).toHaveLength(1);
  expect(text).toContain(objective);
  expect(text).toMatch(words);
}

test.skipIf(skip)(
  "the architect's first provider request has current goal items after a compaction, restart, new session and each wake",
  async () => {
    const scene = goalScene();
    const pane = await runLegionPane(
      scene.run.binary,
      [],
      {
        ...scene.options,
        whileUp: async (rpc) => {
          expectGoal(scene.requests[0], /recheck-gateway.*open.*first-holder/);
          scene.change({ state: "waiting" });
          rpc.send({ id: scene.token, type: "compact" });
          const compacted = await until("Oh My Pi completes the compaction", scene.compaction);
          expect(compacted.success).toBe(true);
          let next = scene.requests.length;
          let ended = scene.endCount();
          rpc.send({ type: "prompt", message: "First request after compaction" });
          await until(
            "the compaction's first new request and run end",
            () => scene.endCount() > ended
          );
          expectGoal(scene.requests[next], /recheck-gateway.*waiting.*first-holder/);
          for (const [i, change, expected] of [
            [1, { state: "open" }, /recheck-gateway.*open.*first-holder/],
            [
              2,
              { state: "waiting", holder: "second-holder" },
              /recheck-gateway.*waiting.*second-holder/,
            ],
            [3, { removed: true }, /recheck-gateway.*waiting, removed.*second-holder/],
            [4, {}, /recheck-gateway.*waiting, removed.*second-holder/],
            [
              5,
              { failing: true },
              /read failed:.*recheck-gateway.*waiting, removed.*second-holder/,
            ],
          ] as const) {
            next = scene.requests.length;
            ended = scene.endCount();
            scene.change(change);
            await scene.wake(i);
            await until("the wake's run ends", () => scene.endCount() > ended);
            expectGoal(scene.requests[next], expected);
            expect(scene.requests).toHaveLength(next + 1);
          }
        },
      },
      cleanup
    );
    const beforeRestart = scene.requests.length;
    const originalSession = scene.session();
    scene.change({ failing: false, removed: false, holder: "restart-holder" });
    await pane.resume([], "Read after a process restart");
    expect(scene.session()).toBe(originalSession);
    expectGoal(scene.requests[beforeRestart], /recheck-gateway.*restart-holder/);
    const beforeNew = scene.requests.length;
    scene.change({ holder: "new-session-holder" });
    await runLegionPane(scene.run.binary, [], scene.options, cleanup);
    expect(scene.session()).not.toBe(originalSession);
    expectGoal(scene.requests[beforeNew], /recheck-gateway.*new-session-holder/);
  }
);

test.skipIf(skip)(
  "the architect takes one Dispatch wake and has no turn in the next ten minutes",
  async () => {
    const scene = goalScene();
    await runLegionPane(
      scene.run.binary,
      [],
      {
        ...scene.options,
        prompt: [
          scene.options.prompt,
          async () => {
            await scene.wake(1);
          },
        ],
        whileUp: async () => {
          expect(scene.requests).toHaveLength(2);
          expectGoal(scene.requests[1], /recheck-gateway.*first-holder/);
          await scene.wake(1);
          await span(
            600_000,
            "The requirement is a ten-minute idle observation after the architect's wake"
          );
          expect(scene.requests).toHaveLength(2);
        },
      },
      cleanup
    );
  }
);
