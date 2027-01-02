import { describe, expect, test } from "bun:test";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import { usedBy } from "@legion/pi-shared/test/lazy-schema-checks";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import {
  CONSUMER_STATE_ENTRY,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_STATE_ENTRY,
} from "../src/missed-messages";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  rowSessionShutdown,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow, natsState } from "../test/listener-stand-in";
import type { BranchEntry, EventHandler, SessionContext, TestPi } from "../test/stand-in-host";

useExtensionHarness();

const DISPATCH_TOKEN = fixtureSecret("dsp");
const SESSION = "ses_lazy_start";
const ROLE = "lazy-start-role";
const FOLLOWED = "notifications.dispatch.issue.CORE-1.>";

// Before a message can come, a start saves that the session runs and what it follows, and the host
// checks a record before it writes it.
const USED_BY_THE_SAVES = [
  "FollowChangeRecordSchema",
  "FollowListsSchema",
  "FollowPayloadSchema",
  "NativeListSchema",
  "NativeSessionPayloadSchema",
  "NativeSessionRecordSchema",
  "TopicChangesSchema",
  "answerFields",
  "digits",
  "text",
  "time",
];
const USED_BY_THE_TAKEOVER = ["RelayPositionRecordSchema", ...USED_BY_THE_SAVES];

async function usedByStart(
  row: string,
  transcript: readonly BranchEntry[]
): Promise<readonly string[]> {
  process.env.DISPATCH_URL = "http://dispatch.test";
  process.env.DISPATCH_TOKEN = DISPATCH_TOKEN;
  process.env.ENVOY_SESSION_ROLE = ROLE;
  process.env.ENVOY_SESSION_ROLE_SESSION = SESSION;
  natsState.roles.holders.set(ROLE, SESSION);
  const { used } = await usedBy(async () => {
    const { default: envoyExtension }: EnvoyModule = await import(
      `./envoy.ts?lazy-schemas-at-start-${row}`
    );
    const fixture = createPi();
    const handlers = new Map<string, EventHandler[]>();
    const host: TestPi = {
      ...fixture.pi,
      on: (event, handler) => {
        handlers.set(event, [...(handlers.get(event) ?? []), handler]);
        fixture.pi.on(event, handler);
      },
    };
    const entries = () => [...transcript, ...fixture.entries];
    const base = sessionContext(SESSION);
    const context: SessionContext = {
      ...base,
      sessionManager: { ...base.sessionManager, getBranch: entries, getEntries: entries },
    };
    const emit = async (event: string, payload: unknown): Promise<unknown[]> => {
      const answers: unknown[] = [];
      for (const handler of handlers.get(event) ?? []) {
        answers.push(await handler(payload, context));
      }
      return answers;
    };
    await envoyExtension(host);
    const shutdown = rowSessionShutdown(fixture, context);
    try {
      await emit("session_start", {});
      await until("the session's role claim", () => natsState.roles.asks.length > 0);
      await settle();

      const prompt = {
        role: "user",
        content: [{ type: "text", text: "Start." }],
        timestamp: 1,
      };
      const reply = {
        role: "assistant",
        content: [{ type: "text", text: "Started." }],
        stopReason: "stop",
        timestamp: 2,
      };
      await emit("input", { text: "Start.", source: "rpc" });
      await emit("before_agent_start", { prompt: "Start.", systemPrompt: "" });
      await emit("agent_start", {});
      await emit("turn_start", { turnIndex: 0, timestamp: 1 });
      const requested = await emit("context", { messages: [prompt] });
      await emit("message_start", { message: reply });
      await emit("message_end", { message: reply });
      await emit("agent_end", { messages: [prompt, reply] });
      await settle();

      expect(JSON.stringify(requested)).toContain(DISPATCH_FIRST_MARKER);
    } finally {
      await shutdown();
    }
  });
  return used;
}

describe("envoy OMP extension", () => {
  test(
    "a new session pod's start, from the factory to the end of its first turn, uses no lazy schema but those of the records it saves",
    inRow(async () => {
      expect([...(await usedByStart("new", []))].sort()).toEqual(USED_BY_THE_SAVES);
    })
  );

  test(
    "a resumed session pod's start, from the factory to the end of its first turn, uses no lazy schema but its saved records'",
    inRow(async () => {
      const earlier = Date.now() - 60_000;
      const used = await usedByStart("resumed", [
        {
          type: "custom",
          customType: REPLAY_DELIVERED_ENTRY,
          data: { event_id: "evt-shown", at: earlier },
        },
        { type: "custom", customType: REPLAY_STATE_ENTRY, data: { topics: [FOLLOWED] } },
        {
          type: "custom",
          customType: CONSUMER_STATE_ENTRY,
          data: {
            session_id: SESSION,
            resume: { stream_id: "stream-1", seq: 3 },
            follows: { [FOLLOWED]: earlier },
          },
        },
      ]);
      expect(used.filter((name) => !USED_BY_THE_TAKEOVER.includes(name))).toEqual([]);
    })
  );
});
