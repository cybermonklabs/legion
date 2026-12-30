// The zod schemas a session's start builds are the ones its modules define plainly: every other
// module-level schema of `@legion/contracts`, `@legion/envoy-client`, `@legion/pi-shared` and this
// package is a lazy one (`@legion/contracts/lazy-schema`), built at its first use. That is what
// holds the memory the plugin's load saves at the size a pod saves too: a lazy schema a start path
// reaches is built in every pod, so it costs the build and the Proxy both, and it belongs among
// the plain ones. The rows below are that check. One imports the entry in a process of its own and
// refuses each definition that builds a schema and is not on `USED_AT_START`; the others drive a
// session pod's start through the extension harness, a new session's and a resumed one's, from
// the factory to the end of its first turn, and read every lazy schema that start used, built or
// not, since the `bun test` process they run in has built schemas for other files' rows
// (`watchLazySchemaUses`). A row that fails
// names each definition: make one that no start uses lazy, and one that every start uses plain, at
// its definition, or take the start path off it. A path only some starts reach (a delivered
// message, a send, a Dispatch frame, a tool call, an error answer) is not driven here, and its
// schemas stay lazy.
import { describe, expect, test } from "bun:test";
import { join } from "node:path";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import {
  importFaults,
  type StartDefinitions,
  usedBy,
} from "@legion/pi-shared/test/lazy-schema-checks";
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
import {
  claimGranted,
  inRow,
  response,
  responseWithRegistration,
  standInFetch,
  TEST_STREAM_ID,
} from "../test/listener-stand-in";
import type { BranchEntry, EventHandler, SessionContext, TestPi } from "../test/stand-in-host";

useExtensionHarness();

const DISPATCH_TOKEN = fixtureSecret("dsp");
const SESSION = "ses_lazy_start";
const ROLE = "lazy-start-role";
const FOLLOWED = "notifications.dispatch.issue.CORE-1.>";

/**
 * `legionStepRole` alone is not this plugin's: every start of pi-legion uses it, from the same
 * module.
 */
const USED_AT_START: StartDefinitions = {
  "packages/contracts/src/legion-claim-recovery.ts": ["legionStepRole"],
  "packages/envoy-client/src/consumer-delivery.ts": ["ConsumerDeliverySnapshotSchema"],
  "packages/envoy-client/src/delivery-ledger.ts": ["LedgerStateSchema"],
  "packages/envoy-client/src/envoy-config.ts": [
    "httpUrlSchema",
    "DispatchSectionSchema",
    "EnvoySectionSchema",
    "EnvoyFileSchema",
  ],
  "packages/envoy-client/src/host/records.ts": [
    "text",
    "time",
    "ordinal",
    "RecordPrefixReferenceSchema",
    "LegacySourcePositionSchema",
    "TakeoverCheckpointSchema",
    "InitializationPayloadSchema",
    "envelope",
    "InitializationRecordSchema",
    "optionalEnvelope",
  ],
  "packages/envoy-client/src/transport.ts": [
    "SessionStateSchema",
    "WireStateSchema",
    "InterestWireSchema",
    "GapKeyWireSchema",
    "DeliveryAnswerWireSchema",
    "StringListWireSchema",
    "RoleSetWireSchema",
    "RoleWireSchema",
  ],
  "packages/pi-envoy/src/transcript-sources.ts": ["HeaderSchema"],
};

/**
 * The lazy schemas that the resumed start below uses. Its transcript holds what an earlier plugin
 * saved and no host record, so the start saves two: the topics the session followed, and where its
 * relay stood. A new session saves neither. A session whose transcript holds host records also uses
 * the schema of each kind it reads back, which this start does not drive. The last name is read
 * only as the one before it is built, so a process that built that one earlier does not use it.
 */
const USED_BY_THE_TAKEOVER = [
  "RelayPositionRecordSchema",
  "FollowChangeRecordSchema",
  "FollowPayloadSchema",
  "FollowListsSchema",
];

/**
 * Every lazy schema that a session pod's start uses, from the factory to the end of its first turn,
 * for a session whose transcript holds `transcript`: Dispatch and Envoy are configured, and the
 * pod's role is named for the session. `row` names the caller's own copy of the entry.
 */
async function usedByStart(
  row: string,
  transcript: readonly BranchEntry[]
): Promise<readonly string[]> {
  process.env.DISPATCH_URL = "http://dispatch.test";
  process.env.DISPATCH_TOKEN = DISPATCH_TOKEN;
  process.env.ENVOY_SESSION_ROLE = ROLE;
  process.env.ENVOY_SESSION_ROLE_SESSION = SESSION;
  let claims = 0;
  globalThis.fetch = standInFetch(async (input, init) => {
    const url = new URL(input.toString());
    if (url.pathname === "/v1/roles/set") {
      claims += 1;
      return claimGranted(SESSION, ROLE);
    }
    if (url.pathname === `/v1/roles/${ROLE}`) {
      return response({ role: ROLE, holder: SESSION, last_seen: 1 });
    }
    return responseWithRegistration(input, init, {});
  });

  const { used } = await usedBy(async () => {
    // A query of its own gives the row a module of its own, loaded below the harness's mocks
    // of the host (`../test/envoy-module`); no static import can carry one.
    const { default: envoyExtension }: EnvoyModule = await import(
      `./envoy.ts?lazy-schemas-at-start-${row}`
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

      expect(JSON.stringify(requested)).toContain(DISPATCH_FIRST_MARKER);
    } finally {
      await shutdown();
    }
  });
  return used;
}

describe("envoy OMP extension", () => {
  test("importing the entry builds the schemas a start uses and no other", async () => {
    expect(await importFaults(join(import.meta.dir, "envoy.ts"), USED_AT_START)).toEqual([]);
  });

  test(
    "a new session pod's start, from the factory to the end of its first turn, uses no lazy schema",
    inRow(async () => {
      expect(await usedByStart("new", [])).toEqual([]);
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
            resume: { stream_id: TEST_STREAM_ID, seq: 3 },
            follows: { [FOLLOWED]: earlier },
          },
        },
      ]);
      expect(used.filter((name) => !USED_BY_THE_TAKEOVER.includes(name))).toEqual([]);
    })
  );
});
