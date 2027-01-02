import { describe, expect, test } from "bun:test";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { onEnvoyRoleRegained } from "@legion/pi-shared/role-claim-bridge";
import { TaskReportStore } from "@legion/pi-shared/task-report-store";
import { settled } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  plainIntervals,
  rowSessionShutdown,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  inRow,
  natsState,
  responseWithRegistration,
  standInFetch,
} from "../test/listener-stand-in";
import { managedTimersStandIn } from "../test/stand-in-host";

useExtensionHarness();

describe("envoy OMP extension", () => {
  test(
    "an idle registered session shows no wakeup in the host's pendingWork(), as its registry heartbeat runs on a plain timer until shutdown",
    inRow(async () => {
      globalThis.fetch = standInFetch((input, init) => responseWithRegistration(input, init, {}));
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?plain-heartbeat");
      const fixture = createPi();
      const host = managedTimersStandIn();
      const context = { ...sessionContext("ses_plain_heartbeat"), ...host };

      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      try {
        expect(plainIntervals()).toHaveLength(1);
        expect(host.pendingWork()).toEqual({
          turnRunning: false,
          backgroundJobs: 0,
          earliestWakeup: null,
        });
        host.tick();
        plainIntervals()[0]?.();
        await settle();
        expect(host.pendingWork().earliestWakeup).toBeNull();
      } finally {
        await rowSessionShutdown(fixture, context)();
      }
      expect(plainIntervals()).toHaveLength(0);
    })
  );

  test(
    "an owed task report shows a wakeup in the host's pendingWork() until role recovery replays it",
    inRow(async () => {
      const session = "ses_report_recovery";
      const role = "legion-controller";
      const issue = "CORE-1";
      const run = "00000000-0000-4000-8000-000000000191";
      const binding = "00000000-0000-4000-8000-000000000192";
      const identity = [session, issue, run, 1, binding, null] as const;
      const store = new TaskReportStore(process.env, session);
      const { roles } = natsState;
      globalThis.fetch = standInFetch((input, init) => responseWithRegistration(input, init, {}));

      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?report-recovery");
      const fixture = createPi();
      const host = managedTimersStandIn();
      const context = { ...sessionContext(session), ...host };

      const submitted = Promise.withResolvers<void>();
      const answer = Promise.withResolvers<void>();
      const replayed = Promise.withResolvers<string[]>();
      const dispatch = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("session-token"),
        (async () => {
          submitted.resolve();
          await answer.promise;
          return Response.json({
            id: "00000000-0000-4000-8000-000000000193",
            issue,
            run,
            launch: 1,
            session,
            summary: "Report still owed",
            body: "{}",
            status: "accepted",
          });
        }) as typeof fetch
      );
      onEnvoyRoleRegained(async () => {
        const warnings: string[] = [];
        await store.replay({
          dispatch: async () => dispatch,
          warn: (message) => warnings.push(message),
        });
        replayed.resolve(warnings);
      });

      await envoyExtension(fixture.pi);
      const stop = rowSessionShutdown(fixture, context);
      try {
        await fixture.handlers.get("session_start")?.({}, context);
        await fixture.tools.find((tool) => tool.name === "envoy_role_set")?.execute("", { role });
        expect(roles.holders.get(role)).toBe(session);
        expect(host.pendingWork().earliestWakeup).toBeNull();
        expect(plainIntervals()).toHaveLength(1);
        store.save(identity, "reports", "report input", {
          launch: 1,
          binding_id: binding,
          summary: "Report still owed",
          body: {},
        });
        expect(store.find(identity, "report input")?.settled).toBe(0);
        expect(host.pendingWork().earliestWakeup).not.toBeNull();
        expect(plainIntervals()).toHaveLength(0);

        roles.lose(role);
        await settled("the role regain to submit the saved report", submitted.promise);
        expect(roles.holders.get(role)).toBe(session);
        expect(host.pendingWork().earliestWakeup).not.toBeNull();
        answer.resolve();
        expect(await settled("the saved report to replay", replayed.promise)).toEqual([]);
        expect(store.find(identity, "report input")?.settled).toBe(1);
        await settle();
        for (const { options: _, ...card } of fixture.deliveries) {
          const message = { role: "custom", ...card };
          await fixture.handlers.get("message_end")?.({ message }, context);
        }
        host.runTimeouts();
        await settle();
        expect(host.live()).toEqual([]);
        expect(plainIntervals()).toHaveLength(1);
      } finally {
        answer.resolve();
        await stop();
      }
    })
  );

  test(
    "a role is regained once for each time that Envoy lost it, and never when Envoy says again that it is held",
    inRow(async () => {
      const role = "legion-controller";
      const { roles } = natsState;
      globalThis.fetch = standInFetch((input, init) => responseWithRegistration(input, init, {}));
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?regained-once");
      const fixture = createPi();
      const context = sessionContext("ses_regained_once");
      const regained: string[] = [];
      onEnvoyRoleRegained(async (name) => {
        regained.push(name);
      });
      const beat = async (): Promise<void> => {
        for (const tick of plainIntervals()) tick();
        await settle();
      };
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      await fixture.tools.find((tool) => tool.name === "envoy_role_set")?.execute("", { role });

      roles.sayHeldAgain(role);
      await settle();
      await beat();
      expect(regained).toEqual([]);

      roles.lose(role);
      await settle();
      expect(regained).toEqual([role]);
      roles.sayHeldAgain(role);
      await settle();
      await beat();
      expect(regained).toEqual([role]);
      await rowSessionShutdown(fixture, context)();
    })
  );
});
