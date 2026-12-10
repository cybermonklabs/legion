// The zod schemas a session's start builds are the ones its modules define eagerly: every other
// module-level schema of `@legion/contracts`, `@legion/envoy-client` and `@legion/pi-shared` is a
// lazy one (`@legion/contracts/lazy-schema`), built at its first use, and the start of a session
// in a pod uses none of them. That is what holds the memory the plugin's load saves at the size a
// pod saves too: a lazy schema a start path reaches is built in every pod, so it costs the build
// and the Proxy both, and it belongs among the eager ones. The rows below are that check. One
// imports the entry in a process of its own and reads what the import built; the other drives a
// session pod's start through the extension harness, from the factory to the end of its first
// turn, and reads every lazy schema that start used, built or not, since the `bun test` process
// it runs in has built schemas for other files' rows (`watchLazySchemaUses`). A row that fails
// names each lazy schema the start reached: make it eager, at its definition, or take the start
// path off it. A path only some starts reach (a delivered message, a send, a Dispatch frame, a
// tool call, an error answer) is not driven here, and its schemas stay lazy.
import { describe, expect, test } from "bun:test";
import { join } from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import { watchLazySchemaUses } from "@legion/contracts/lazy-schema";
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
import { REPORT_MARKER } from "../test/lazy-schemas-at-import";
import {
  claimGranted,
  inRow,
  response,
  responseWithRegistration,
  standInFetch,
  TEST_STREAM_ID,
} from "../test/listener-stand-in";
import { runReportingProcess } from "../test/report-process";
import type { BranchEntry, EventHandler, SessionContext, TestPi } from "../test/stand-in-host";

useExtensionHarness();

const DISPATCH_TOKEN = fixtureSecret("dsp");
const SESSION = "ses_lazy_start";
const ROLE = "lazy-start-role";
const FOLLOWED = "notifications.dispatch.issue.CORE-1.>";

describe("envoy OMP extension", () => {
  test("importing the entry builds no lazy schema", async () => {
    const built = await runReportingProcess({
      script: "lazy-schemas-at-import.ts",
      args: [join(import.meta.dir, "envoy.ts")],
      marker: REPORT_MARKER,
      what: "the import of extensions/envoy.ts",
      cwd: import.meta.dir,
    });
    expect(built).toEqual([]);
  });

  test(
    "a session pod's start, from the factory to the end of its first turn, uses no lazy schema",
    inRow(async () => {
      // A pod's session: Dispatch and Envoy configured, the pod's role named for this session, and
      // a transcript a restart resumes, whose ledger, replay state and consumer state the start
      // restores.
      process.env.DISPATCH_URL = "http://dispatch.test";
      process.env.DISPATCH_TOKEN = DISPATCH_TOKEN;
      process.env.ENVOY_SESSION_ROLE = ROLE;
      process.env.ENVOY_SESSION_ROLE_SESSION = SESSION;
      const earlier = Date.now() - 60_000;
      const answer: SessionAnswer = {
        kind: "answer",
        relation: "answered_your_ask",
        id: "ask_1",
        at: new Date(earlier).toISOString(),
        author: { kind: "user", id: "alice" },
        text: "Go the second way.",
        ask: { id: "ask_1", question: "Which way?" },
        owner: { issue: { key: "CORE-1", title: "The work" } },
        ref: "dispatch://CORE-1/ask/ask_1",
        href: "/issues/CORE-1#ask-ask_1",
      };
      const requests: string[] = [];
      let claims = 0;
      globalThis.fetch = standInFetch(async (input, init) => {
        const url = new URL(input.toString());
        requests.push(`${init?.method ?? "GET"} ${url.host}${url.pathname}`);
        if (url.host === "dispatch.test" && url.pathname === `/api/v1/agents/${SESSION}/answers`) {
          return response({ session_id: SESSION, since: answer.at, total: 1, items: [answer] });
        }
        if (url.pathname === "/v1/roles/set") {
          claims += 1;
          return claimGranted(SESSION, ROLE);
        }
        if (url.pathname === `/v1/roles/${ROLE}`) {
          return response({ role: ROLE, holder: SESSION, last_seen: 1 });
        }
        return responseWithRegistration(input, init, {});
      });
      const transcript: BranchEntry[] = [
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
            resume: { stream_id: TEST_STREAM_ID, seq: 3 },
            follows: { [FOLLOWED]: earlier },
          },
        },
      ];

      const stop = watchLazySchemaUses();
      let used: readonly string[] = [];
      try {
        // A query of its own gives the row a module of its own, loaded below the harness's mocks
        // of the host (`../test/envoy-module`); no static import can carry one.
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?lazy-schemas-at-start"
        );
        const fixture = createPi();
        // Every handler of each event, in the order the entry registered them: the stand-in host
        // keeps one per event, and a turn runs them all.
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
          await until("the session's role claim", () => claims > 0);
          await settle();

          // The first turn: its prompt, its first model request, the reply and its end.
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

          expect(requests).toContain(`GET dispatch.test/api/v1/agents/${SESSION}/answers`);
          expect(JSON.stringify(requested)).toContain("Go the second way.");
        } finally {
          await shutdown();
        }
      } finally {
        used = stop();
      }
      expect(used).toEqual([]);
    })
  );
});
