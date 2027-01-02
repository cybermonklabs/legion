// The inventory of what this plugin gives a session: every tool, slash command, notice renderer
// and event handler the Envoy entry registers with Oh My Pi, and every skill its package stages.
// It is read off a session with Envoy on, as the harness turns it on, once its `session_start` has
// run, so a registration the entry makes at load and one it makes in that hook both count. Its
// `describe` is "envoy OMP extension", the one `envoy.test.ts` uses, so a row's full name is the
// same in every file. It shares that file's harness (`../test/extension-harness`).
import { describe, expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { inventory, type Registrations } from "@legion/pi-shared/test/inventory";
import { stageSkills } from "@legion/pi-shared/test/skills-guard";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  rowSessionShutdown,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import type { TestPi } from "../test/stand-in-host";

useExtensionHarness();
// `stageSkills` stages into `tmpdir()` and leaves the removal to its caller: the file's own
// TMPDIR holds the staging, and the fixture's `afterAll` removes it with everything else a row
// made there.
temporaryTmpdir("envoy-inventory");

/**
 * `host`, with each registering call recorded in `calls` before it reaches the host. The stand-in
 * host keeps one handler per event and one renderer per type, so a second registration of a name
 * would be lost in what it holds; a record per call keeps it.
 */
function recordingHost(host: TestPi, calls: Registrations): TestPi {
  return {
    ...host,
    registerTool: (tool) => {
      calls.tools.push(tool.name);
      host.registerTool(tool);
    },
    registerCommand: (name, command) => {
      calls.commands.push(name);
      host.registerCommand(name, command);
    },
    registerMessageRenderer: (customType, renderer) => {
      calls.renderers.push(customType);
      host.registerMessageRenderer(customType, renderer);
    },
    on: (event, handler) => {
      calls.events.push(event);
      host.on(event, handler);
    },
  };
}

// What this plugin registers and stages today, each name once per registration and each event
// with the number of handlers it gets. A change that drops a tool, command, renderer, event
// handler or staged skill, or registers one twice, fails the row below; one that adds one adds it
// here.
const ENVOY_INVENTORY = {
  tools: [
    "envoy_inbox",
    "envoy_list",
    "envoy_publish",
    "envoy_role_get",
    "envoy_role_set",
    "envoy_send",
    "envoy_sessions",
    "envoy_subscribe",
    "envoy_unsubscribe",
    "envoy_whoami",
    "slack_post",
  ],
  commands: ["whoami"],
  renderers: ["envoy-message"],
  events: {
    agent_end: 2,
    agent_start: 2,
    auto_compaction_end: 1,
    before_agent_start: 1,
    before_provider_request: 1,
    context: 1,
    input: 1,
    message_end: 1,
    message_start: 1,
    message_update: 1,
    resources_discover: 1,
    retry_fallback_applied: 1,
    session_before_branch: 1,
    session_before_switch: 1,
    session_branch: 2,
    session_clear: 1,
    session_compact: 1,
    session_shutdown: 2,
    session_start: 1,
    session_stop: 1,
    session_switch: 2,
    session_tree: 2,
    tool_call: 1,
    tool_execution_start: 1,
    tool_result: 1,
    turn_start: 1,
  },
  skills: [
    "agent-secrets",
    "asd-ste100",
    "asking-well",
    "dispatch-decision-support",
    "dispatch-first",
    "dispatch-writing-specs",
    "envoy",
    "plain-words",
    "spec-statement-review",
    "thermonuclear-code-quality",
    "thermonuclear-deep-review",
    "using-dispatch",
  ],
};

describe("envoy OMP extension", () => {
  test(
    "a session with Envoy on registers every tool, command, renderer and event handler of the inventory, and the package stages every skill of it",
    inRow(async () => {
      const calls: Registrations = { tools: [], commands: [], renderers: [], events: [] };
      const context = sessionContext("ses_inventory");
      // A query of its own gives the row a module of its own, loaded below the harness's mocks of
      // the host (`../test/envoy-module`); no static import can carry one.
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?inventory");
      const fixture = createPi();
      await envoyExtension(recordingHost(fixture.pi, calls));
      const stop = rowSessionShutdown(fixture, context);
      try {
        await fixture.handlers.get("session_start")?.({}, context);
        const skills = readdirSync(stageSkills("@sjawhar/pi-envoy"));

        expect(inventory(calls, skills)).toEqual(ENVOY_INVENTORY);
      } finally {
        await stop();
      }
    })
  );

  test(
    "every tool of the inventory answers a call that still holds the host's intent as it answers the call without it",
    inRow(async () => {
      const context = sessionContext("ses_intent");
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?intent");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const stop = rowSessionShutdown(fixture, context);
      try {
        await fixture.handlers.get("session_start")?.({}, context);
        const unknown = "no_such_field";
        expect(fixture.tools.map(({ name }) => name).toSorted()).toEqual(ENVOY_INVENTORY.tools);
        for (const tool of fixture.tools) {
          const answer = (parameters: Record<string, unknown>) =>
            tool
              .execute("call", { [unknown]: "x", ...parameters }, undefined, undefined, context)
              .catch((error: unknown) => String(error));
          for (const argument of [[], null, false]) {
            const refused = await tool
              .execute("call", argument as never, undefined, undefined, context)
              .catch((error: unknown) => String(error));
            expect(JSON.stringify(refused)).toContain("must be an object");
          }
          const plain = await answer({});
          expect(JSON.stringify(plain)).toContain(unknown);
          expect(await answer({ i: "Trying the tool" })).toEqual(plain);
        }
      } finally {
        await stop();
      }
    })
  );
});
