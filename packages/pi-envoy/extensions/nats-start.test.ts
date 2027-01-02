import { describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { HANDLED_ATTEMPT_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { until } from "@legion/test-fixtures/wait";
import { version as packageVersion } from "../package.json" with { type: "json" };
import { MESSAGE_TAKEN_ENTRY } from "../src/untaken-messages";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onPassClock,
  rowSessionShutdown,
  sessionContext,
  topLevelSession,
  useExtensionHarness,
  withPacedReads,
} from "../test/extension-harness";
import {
  inRow,
  natsState,
  responseWithRegistration,
  standInFetch,
} from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

const OLDER_MESSAGE = "55555555-5555-4555-8555-555555555555";

const olderPluginEntries = (session: string) => {
  const timestamp = new Date(Date.now() - 60_000).toISOString();
  return [
    {
      type: "custom",
      id: "older-attempt",
      timestamp,
      customType: HANDLED_ATTEMPT_ENTRY,
      data: { message_id: OLDER_MESSAGE, attempt: 1 },
    },
    {
      type: "custom",
      id: "older-take",
      timestamp,
      customType: MESSAGE_TAKEN_ENTRY,
      data: { session_id: session, message_id: OLDER_MESSAGE },
    },
  ];
};

describe("envoy OMP extension", () => {
  test(
    "a start ends at the first yield of its records' takeover, before the takeover writes its initialization",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, {})
      );
      const session = "ses_paced_start";
      const context: SessionContext = {
        ...sessionContext(session),
        sessionManager: {
          ...topLevelSession,
          getSessionId: () => session,
          getEntries() {
            return [...olderPluginEntries(session), ...topLevelSession.getEntries.call(this)];
          },
        },
      };
      await withPacedReads(undefined, async () => {
        const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?paced-start");
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const initialized = () => JSON.stringify(fixture.lines).includes('"kind":"initialization"');
        await onPassClock(async (clock) => {
          await clock.run("the start", fixture.handlers.get("session_start")?.({}, context));
          expect(initialized()).toBe(false);
          await clock.steppingUntil("the takeover's initialization", initialized, 1_000, 5);
        });
        expect(initialized()).toBe(true);
      });
    })
  );

  test(
    "a switch to another session does not wait for the takeover of the session it leaves",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, {})
      );
      const left = "ses_paced_left";
      let current = left;
      const held = Promise.withResolvers<void>();
      let confirms = 0;
      const told: string[] = [];
      const context: SessionContext = {
        ...sessionContext(left),
        ui: { ...sessionContext(left).ui, notify: (message) => told.push(message) },
        sessionManager: {
          ...topLevelSession,
          getSessionId: () => current,
          getEntries() {
            const own = topLevelSession.getEntries.call(this);
            return current === left ? [...olderPluginEntries(left), ...own] : own;
          },
          async flushSyncThenConfirm() {
            confirms += 1;
            if (confirms === 2) await held.promise;
          },
        },
      };
      try {
        await withPacedReads(undefined, async () => {
          const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?paced-switch");
          const fixture = createPi();
          await envoyExtension(fixture.pi);
          await onPassClock(async (clock) => {
            await clock.run("the start", fixture.handlers.get("session_start")?.({}, context));
            await clock.steppingUntil("the first part's save", () => confirms === 2, 1_000, 5);
            current = "ses_paced_next";
            await clock.stepping(
              "the switch",
              fixture.handlers.get("session_switch")?.({ reason: "resume" }, context),
              1_000,
              5
            );
          });
          const leftInitialized = fixture.lines
            .map((line) => JSON.stringify(line))
            .filter((line) => line.includes('"kind":"initialization"') && line.includes(left));
          expect(leftInitialized).toEqual([]);
          expect(told.filter((message) => message.includes("not registered"))).toEqual([]);
        });
      } finally {
        held.resolve();
      }
    })
  );

  test(
    "an Envoy tool called once the records' read has released the start waits for the read, and ends with its signal or after 30 s",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, {})
      );
      const session = "ses_paced_tool";
      const context: SessionContext = {
        ...sessionContext(session),
        sessionManager: {
          ...topLevelSession,
          getSessionId: () => session,
          getEntries() {
            return [...olderPluginEntries(session), ...topLevelSession.getEntries.call(this)];
          },
        },
      };
      const held = Promise.withResolvers<void>();
      try {
        await withPacedReads(
          () => held.promise,
          async () => {
            const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?paced-tool");
            const fixture = createPi();
            await envoyExtension(fixture.pi);
            const follow = fixture.tools.find(({ name }) => name === "envoy_subscribe");
            if (follow === undefined) throw new Error("envoy_subscribe was not registered");
            await onPassClock(async (clock) => {
              await clock.run("the start", fixture.handlers.get("session_start")?.({}, context));
              const stop = new AbortController();
              const stopped = follow.execute(
                "",
                { topics: ["team.paced-stop"] },
                stop.signal,
                undefined,
                context
              );
              let isLateDone = false;
              const late = follow
                .execute("", { topics: ["team.paced-late"] }, undefined, undefined, context)
                .finally(() => {
                  isLateDone = true;
                });
              await clock.turns(8, "the tools' wait");
              stop.abort(new Error("the call was stopped"));
              expect(JSON.stringify(await clock.run("the stopped call", stopped))).toContain(
                "the call was stopped"
              );
              await clock.advance(29_000);
              expect(isLateDone).toBe(false);
              await clock.advance(1_000);
              expect(JSON.stringify(await clock.run("the late call", late))).toContain(
                "still being read after 30 s"
              );
            });
          }
        );
      } finally {
        held.resolve();
      }
    })
  );

  test(
    "the connection name the server sees ends with the plugin's build",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, {});
      const stampDirectory = mkdtempSync(join(tmpdir(), "pi-envoy-build-"));
      try {
        const entry: EnvoyModule & {
          readonly setBuildSourceForTests: (source: {
            readonly stamp: string;
            readonly packed: boolean;
          }) => void;
        } = await import("./envoy.ts?connection-build");
        const commit = "0123456789abcdef0123456789abcdef01234567";
        const rows = [
          { stamp: `${commit}\n`, packed: true, want: `omp-ses_build legion@${commit}` },
          {
            stamp: undefined,
            packed: true,
            want: `omp-ses_build @sjawhar/pi-envoy@${packageVersion}`,
          },
          { stamp: undefined, packed: false, want: "omp-ses_build" },
        ];
        for (const [index, row] of rows.entries()) {
          const stamp = join(stampDirectory, `build-commit-${index}`);
          if (row.stamp !== undefined) writeFileSync(stamp, row.stamp);
          entry.setBuildSourceForTests({ stamp, packed: row.packed });
          const context = sessionContext("ses_build");
          const fixture = createPi();
          await entry.default(fixture.pi);
          const shutdown = rowSessionShutdown(fixture, context);
          natsState.connectedNames.length = 0;
          await fixture.handlers.get("session_start")?.({}, context);
          await until("the session's sign-in", () => natsState.connectedNames.length > 0);
          expect(natsState.connectedNames).toEqual([row.want]);
          await shutdown();
        }
      } finally {
        rmSync(stampDirectory, { recursive: true, force: true });
      }
    })
  );
});
