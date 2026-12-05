// Used only by the immutable pre-fix API fixture. All imports resolve inside that archive.
import { join } from "node:path";

const [source, url, messageId, file] = process.argv.slice(2);
if (!source || !url || !messageId || !file || !process.env.TEST_DISPATCH_TOKEN)
  throw new Error(
    "source, local Dispatch URL, real message id, state file and TEST_DISPATCH_TOKEN are required"
  );
const { bearerCredential } = await import(join(source, "packages/envoy-client/src/bearer.ts"));
const { renderInbound } = await import(join(source, "packages/envoy-client/src/delivery.ts"));
const { DispatchClient } = await import(join(source, "packages/envoy-client/src/dispatch-http.ts"));
const { createCodexUserTurnRouter } = await import(
  join(source, "packages/claude-envoy/src/codex/codex-user-turns.ts")
);
const { userTurnState, readUserTurnState } = await import(
  join(source, "packages/claude-envoy/src/user-turn-state.ts")
);
const client = new DispatchClient(url, bearerCredential(process.env.TEST_DISPATCH_TOKEN), fetch);
const state = userTurnState(file, await readUserTurnState(file));
const router = createCodexUserTurnRouter({
  sessionId: () => "s1",
  state,
  dispatch: async () => client,
  reply: async (delivery: { id: string; attempt: number }, result: object) => {
    await client.messageReply(delivery.id, {
      actor: { kind: "session", id: "s1" },
      attempt: delivery.attempt,
      ...result,
    });
  },
  deliver: async () => {
    throw new Error("slash refusal entered the native queue");
  },
  ask: async () => {
    throw new Error("slash refusal asked a model");
  },
  expect: () => {
    throw new Error("slash refusal expected a native turn");
  },
  warn: () => {
    throw new Error("the baseline router warned before the real refusal");
  },
});
const subject = "notifications.agent.s1";
const rendered = renderInbound(
  JSON.stringify({
    event_id: "baseline-codex-process-death",
    source: "dispatch",
    source_event_id: messageId,
    topic: subject,
    issued_at: Date.now(),
    payload_summary: "/unknown-command",
    payload: JSON.stringify({
      delivery: { attempt: 1, mode: "steer" },
      event: {
        type: "message.created",
        actor: { kind: "user", id: "alice" },
        issue_key: null,
        payload: {
          id: messageId,
          issue_key: null,
          author: { kind: "user", id: "alice" },
          body: "/unknown-command",
          target: "session:s1",
          in_reply_to: null,
          deliveries: [],
          created_at: new Date().toISOString(),
        },
      },
    }),
  }),
  "s1",
  subject
);
const prepared = await router.prepare(
  rendered,
  () => {},
  () => {}
);
if (prepared?.acceptedKind !== "command")
  throw new Error("baseline router did not execute its slash branch");
prepared.handoff();
await new Promise<void>(() => {});
