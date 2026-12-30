import { describe, expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { envoyToolSpecs } from "@legion/envoy-client/tool-contract";
import { checkoutSkillsFor, stageSkills } from "@legion/pi-shared/test/skills-guard";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { until } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  rowSessionShutdown,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow, natsState } from "../test/listener-stand-in";

useExtensionHarness();
temporaryTmpdir("envoy-inventory");

describe("envoy OMP extension", () => {
  test(
    "binds the tool contract, serves /whoami and session notices, and stages its skills",
    inRow(async () => {
      const rendererTypes: string[] = [];
      const sessionID = "ses_inventory";
      const context = sessionContext(sessionID);
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?inventory");
      const fixture = createPi();
      await envoyExtension({
        ...fixture.pi,
        registerMessageRenderer: (customType, renderer) => {
          rendererTypes.push(customType);
          fixture.pi.registerMessageRenderer(customType, renderer);
        },
      });
      const stop = rowSessionShutdown(fixture, context);
      try {
        const start = fixture.handlers.get("session_start");
        if (start === undefined) throw new Error("session_start handler was not registered");
        await start({}, context);

        const toolNames = fixture.tools.map(({ name }) => name).sort();
        const expectedToolNames = new Set(envoyToolSpecs.map(({ name }) => name));
        expect(toolNames).toEqual([...expectedToolNames].sort());

        const commandNames = fixture.commands.map(({ name }) => name);
        expect(commandNames).toEqual([...new Set(commandNames)]);
        const whoami = fixture.commands.find(({ name }) => name === "whoami");
        if (whoami === undefined) throw new Error("/whoami was not registered");
        await whoami.handler("", {
          sessionManager: context.sessionManager,
          ui: { notify: () => undefined },
        });
        expect(fixture.copiedSessionIDs).toEqual([sessionID]);

        const topic = `notifications.agent.${sessionID}`;
        const relay = natsState.controls.get(topic);
        if (relay === undefined || !relay.active()) {
          throw new Error(`session_start did not open a relay for ${topic}`);
        }
        const summary = "Read this note from the listener";
        relay.push(
          JSON.stringify({
            event_id: "evt-inventory",
            source: "human",
            source_event_id: "inventory",
            topic,
            dedupe_key: "human.agent.inventory",
            issued_at: 1,
            payload_summary: summary,
            trace_id: "trace-inventory",
          })
        );
        const notice = await until("the listener's notice", () =>
          fixture.deliveries.find(({ content }) => content.includes(summary))
        );
        expect(rendererTypes).toEqual([...new Set(rendererTypes)]);
        const { customType, content } = notice;
        if (customType === undefined) throw new Error("the delivered notice has no custom type");
        const renderer = fixture.renderers.get(customType);
        if (renderer === undefined) throw new Error(`no renderer handles ${customType} notices`);
        const component = renderer(
          { customType, content },
          { expanded: true },
          {
            fg: (_color, text) => text,
            bold: (text) => text,
            boxRound: {
              topLeft: "+",
              topRight: "+",
              bottomLeft: "+",
              bottomRight: "+",
              horizontal: "-",
              vertical: "|",
            },
          }
        );
        expect(component?.render(80).some((line) => line.includes(summary))).toBe(true);

        const skills = readdirSync(stageSkills("@sjawhar/pi-envoy")).sort();
        expect(skills).toEqual(checkoutSkillsFor("pi-envoy"));

        await stop();
        expect(relay.active()).toBe(false);
      } finally {
        await stop();
      }
    })
  );
});
