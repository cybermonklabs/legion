import { describe, expect, setSystemTime, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { LISTENER_CALL_ATTEMPTS } from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import type { ExecFn } from "@legion/envoy-client/dispatch-cwd";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import type { TmuxPlace, TmuxPlaceReading } from "@legion/envoy-client/tmux-place";
import { onEnvoyRoleRegained } from "@legion/pi-shared/role-claim-bridge";
import { TaskReportStore } from "@legion/pi-shared/task-report-store";
import { settled, until } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  capAttemptTimeout,
  createPi,
  heartbeatTicks,
  onFakeTimers,
  realReadTmuxPlace,
  rowLogSink,
  rowProbe,
  rowSessionShutdown,
  rowShutdown,
  sessionContext,
  settle,
  settledOnEitherClock,
  tmuxPlaceState,
  UNRACED_PASS_DEADLINE_MS,
  useExtensionHarness,
  withEnvoyTimings,
} from "../test/extension-harness";
import {
  claimGranted,
  heldUntilAborted,
  inRow,
  response,
  responseWithRegistration,
  rowCheck,
  standInFetch,
  stillOn,
} from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

describe("envoy OMP extension", () => {
  test(
    "marks the idle registry heartbeat through the managed timer API and clears it at shutdown",
    inRow(async () => {
      globalThis.fetch = standInFetch((input, init) => responseWithRegistration(input, init, {}));
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?housekeeping-heartbeat"
      );
      const fixture = createPi();
      const intervals = new Map<object, () => void>();
      const marked: { handle: unknown; reason: string }[] = [];
      const context = {
        ...sessionContext("ses_housekeeping_heartbeat"),
        setInterval(run: () => void) {
          const handle = {};
          intervals.set(handle, run);
          return handle;
        },
        clearTimer: (handle: object) => intervals.delete(handle),
        housekeeping<T>(handle: T, reason: string): T {
          marked.push({ handle, reason });
          return handle;
        },
      };

      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      try {
        expect(intervals.size).toBe(1);
        expect(marked).toHaveLength(1);
        const [heartbeat] = intervals.keys();
        expect(marked[0]?.handle).toBe(heartbeat);
        expect(marked[0]?.reason.trim()).not.toBe("");
      } finally {
        await rowSessionShutdown(fixture, context)();
      }
      expect(intervals.size).toBe(0);
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "registration sends the private proof, preserves it on heartbeat and shutdown, and clears it only on a newer ordered answer",
    inRow(async () => {
      const home = mkdtempSync(join(tmpdir(), "envoy-proof-test-"));
      process.env.HOME = home;
      const id = "ses_registration_proof";
      const directory = join(home, ".omp", "agent", "envoy-proofs");
      const file = join(directory, id);
      mkdirSync(directory, { recursive: true, mode: 0o700 });
      writeFileSync(file, "orphaned-proof", { mode: 0o600 });
      const proofs = [
        undefined,
        "A".repeat(43),
        `${"B".repeat(42)}A`,
        undefined,
        "C".repeat(43),
        "D".repeat(43),
      ];
      let registrations = 0;
      const presented: unknown[] = [];
      globalThis.fetch = standInFetch(async (input, init) => {
        const answer = responseWithRegistration(input, init, {});
        if (new URL(input.toString()).pathname !== "/v1/interests/subscribe") return answer;
        const sent = JSON.parse(String(init?.body)) as Record<string, unknown>;
        presented.push(sent.registration_proof);
        const index = registrations++;
        if (index === 2) {
          return answer;
        }
        return response({
          ...((await answer.json()) as Record<string, unknown>),
          registration_proof: proofs[index > 2 ? index - 1 : index],
          registration_proof_revision: String(index),
          registration_proof_bucket: "2026-01-01T00:00:00Z",
        });
      });
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?private-registration-proof"
      );
      const fixture = createPi();
      const intervals: (() => void)[] = [];
      const context: SessionContext = {
        ...sessionContext(id),
        setInterval: (callback) => intervals.push(callback),
      };
      await envoyExtension(fixture.pi);
      try {
        await fixture.handlers.get("session_start")?.({}, context);
        expect(existsSync(file)).toBe(false);
        intervals[0]?.();
        await until(
          "the first proof is installed",
          rowProbe(() => existsSync(file))
        );
        expect(statSync(directory).mode & 0o777).toBe(0o700);
        const initial = statSync(file);
        expect(initial.mode & 0o777).toBe(0o600);
        expect(readFileSync(file, "utf8")).toBe(proofs[1]);
        intervals[0]?.();
        await until(
          "the heartbeat sends the installed proof",
          rowProbe(() => presented.length >= 3)
        );
        expect(presented[2]).toBe(proofs[1]);
        expect(readFileSync(file, "utf8")).toBe(proofs[1]);
        expect(statSync(file).ino).toBe(initial.ino);
        intervals[0]?.();
        await until(
          "the next registration proof is installed",
          rowProbe(() => readFileSync(file, "utf8") === proofs[2])
        );
        expect(presented[3]).toBe(proofs[1]);
        expect(statSync(file).mode & 0o777).toBe(0o600);
        expect(statSync(file).ino).not.toBe(initial.ino);
        intervals[0]?.();
        await until(
          "a proofless registration removes the old file",
          rowProbe(() => !existsSync(file))
        );
        intervals[0]?.();
        await until(
          "proof delivery recovers",
          rowProbe(() => existsSync(file))
        );
        expect(readFileSync(file, "utf8")).toBe(proofs[4]);
        await rowSessionShutdown(fixture, context)();
        expect(readFileSync(file, "utf8")).toBe(proofs[4]);
        const restarted = createPi();
        await envoyExtension(restarted.pi);
        try {
          await restarted.handlers.get("session_start")?.({}, context);
          expect(presented[6]).toBe(proofs[4]);
          expect(readFileSync(file, "utf8")).toBe(proofs[5]);
        } finally {
          await rowSessionShutdown(restarted, context)();
        }
      } finally {
        await rowSessionShutdown(fixture, context)();
        rmSync(home, { recursive: true, force: true });
      }
    })
  );

  test(
    "an owed task report keeps an idle session awake through role recovery",
    inRow(async () => {
      const session = "ses_report_recovery";
      const role = "legion-controller";
      const issue = "INFRA-9380";
      const run = "00000000-0000-4000-8000-000000000191";
      const binding = "00000000-0000-4000-8000-000000000192";
      const identity = [session, issue, run, 1, binding, null] as const;
      const store = new TaskReportStore(process.env, session);
      let holder: string | undefined;
      globalThis.fetch = standInFetch((input, init) => {
        const path = new URL(input.toString()).pathname;
        if (path === `/v1/roles/${role}`) {
          return holder === undefined
            ? Response.json({ error: `no holder for role ${role}` }, { status: 404 })
            : response({ role, holder, last_seen: 1 });
        }
        if (path === "/v1/roles/set") {
          holder = session;
          return response({
            session_id: session,
            machine_id: "test",
            dir: "/tmp/envoy-omp-test",
            topics: [`notifications.role.${role}`],
          });
        }
        return responseWithRegistration(input, init, {});
      });

      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?report-recovery");
      const fixture = createPi();
      const intervals = new Map<object, () => void>();
      const housekeeping = new Set<unknown>();
      const scheduledWork = () => [...intervals].filter(([handle]) => !housekeeping.has(handle));
      const context = {
        ...sessionContext(session),
        setInterval(run: () => void) {
          const handle = {};
          intervals.set(handle, run);
          return handle;
        },
        clearTimer: (handle: object) => intervals.delete(handle),
        housekeeping<T>(handle: T): T {
          housekeeping.add(handle);
          return handle;
        },
      };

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
        expect(holder).toBe(session);
        expect(scheduledWork()).toHaveLength(0);
        holder = undefined;
        store.save(identity, "reports", "report input", {
          launch: 1,
          binding_id: binding,
          summary: "Report still owed",
          body: {},
        });
        expect(store.find(identity, "report input")?.settled).toBe(0);
        expect(scheduledWork()).toHaveLength(1);

        for (const [, tick] of scheduledWork()) tick();
        await settled("the role regain to submit the saved report", submitted.promise);
        expect(holder).toBe(session);
        expect(scheduledWork()).toHaveLength(1);
        answer.resolve();
        expect(await settled("the saved report to replay", replayed.promise)).toEqual([]);
        expect(store.find(identity, "report input")?.settled).toBe(1);
        expect(scheduledWork()).toHaveLength(0);
      } finally {
        answer.resolve();
        await stop();
      }
    })
  );

  test(
    "a regain hook that never settles does not block the next heartbeat tick's registration",
    inRow(async () => {
      const role = "legion-controller";
      let listenerHoldsClaim = true;
      let registrations = 0;
      const thirdRegistration = Promise.withResolvers<void>();
      globalThis.fetch = standInFetch(async (input, init) => {
        const url = new URL(input.toString());
        if (url.pathname === `/v1/roles/${role}`) {
          if (!listenerHoldsClaim) {
            return Response.json({ error: `no holder for role ${role}` }, { status: 404 });
          }
          return response({ role, holder: "ses_hung_hook", last_seen: 1 });
        }
        if (url.pathname === "/v1/roles/set") {
          listenerHoldsClaim = true;
          return response({
            session_id: "ses_hung_hook",
            machine_id: "test",
            dir: "/tmp/envoy-omp-test",
            topics: [`notifications.role.${role}`],
          });
        }
        if (url.pathname === "/v1/interests/subscribe") {
          registrations += 1;
          if (registrations === 3) thirdRegistration.resolve();
        }
        return responseWithRegistration(input, init, {});
      });
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?heartbeat-hung-hook"
      );
      let hookCalls = 0;
      onEnvoyRoleRegained(async () => {
        hookCalls += 1;
        await Promise.withResolvers<void>().promise;
      });
      const fixture = createPi();
      const intervals: (() => void)[] = [];
      const notifications: string[] = [];
      const context: SessionContext = {
        ...sessionContext("ses_hung_hook"),
        setInterval: (callback) => intervals.push(callback),
        ui: { ...sessionContext().ui, notify: (message) => notifications.push(message) },
      };
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      await fixture.tools.find((tool) => tool.name === "envoy_role_set")?.execute("", { role });
      expect(registrations).toBe(1);

      listenerHoldsClaim = false;
      intervals[0]?.();
      await until(
        "the regain hook and the tick's registration",
        rowProbe(() => hookCalls === 1 && registrations === 2)
      );
      expect(hookCalls).toBe(1);
      expect(registrations).toBe(2);

      intervals[0]?.();
      await settled(
        "the next tick's registration to reach the listener",
        thirdRegistration.promise
      );
      expect(registrations).toBe(3);
      expect(hookCalls).toBe(1);
      expect(notifications).toEqual([]);
    })
  );

  test(
    "a pass stuck on a registration call that never answers lets a later tick refresh the registration once that call's attempts time out",
    inRow(async () => {
      await withEnvoyTimings(
        { heartbeatMs: 25, passDeadlineMs: UNRACED_PASS_DEADLINE_MS },
        async () => {
          capAttemptTimeout(200);
          const home = mkdtempSync(join(tmpdir(), "envoy-proof-order-test-"));
          process.env.HOME = home;
          const file = join(home, ".omp", "agent", "envoy-proofs", "ses_wedged_pass");
          rowShutdown(() => rmSync(home, { recursive: true, force: true }));
          let revision = 0;
          const older = "A".repeat(43);
          const newer = "C".repeat(43);
          let wedgedAttempts = 0;
          const wedged = Promise.withResolvers<void>();
          const answered = Promise.withResolvers<void>();
          const intervals: (() => void)[] = [];
          const ticks = heartbeatTicks(intervals);
          globalThis.fetch = standInFetch(async (input, init) => {
            const answer = responseWithRegistration(input, init, {});
            if (new URL(input.toString()).pathname !== "/v1/interests/subscribe") return answer;
            const admitting = ++revision;
            let proof = newer;
            if (wedgedAttempts > 0) {
              wedgedAttempts -= 1;
              proof = older;
              wedged.resolve();
              await heldUntilAborted(answered.promise, init?.signal);
            } else ticks.accept();
            return response({
              ...((await answer.json()) as Record<string, unknown>),
              registration_proof: proof,
              registration_proof_revision: String(admitting),
              registration_proof_bucket: "2026-01-01T00:00:00Z",
            });
          });
          const { default: envoyExtension }: EnvoyModule = await import(
            "./envoy.ts?heartbeat-wedged-pass"
          );
          const fixture = createPi();
          const context: SessionContext = {
            ...sessionContext("ses_wedged_pass"),
            setInterval: (callback) => intervals.push(callback),
          };
          await envoyExtension(fixture.pi);
          await fixture.handlers.get("session_start")?.({}, context);
          expect(ticks.registrations()).toBe(1);

          wedgedAttempts = LISTENER_CALL_ATTEMPTS;
          intervals[0]?.();
          await settled(
            "the tick's pass to reach the registration call it wedges in",
            wedged.promise
          );
          expect(ticks.registrations()).toBe(1);

          const second = await ticks.refreshed();
          expect(second).toBeGreaterThan(1);

          expect(await ticks.refreshed()).toBeGreaterThan(second);

          await until(
            "the newer proof is installed",
            rowProbe(() => readFileSync(file, "utf8") === newer)
          );
          answered.resolve();
          for (let step = 0; step < 20; step += 1) await new Promise((r) => setImmediate(r));
          expect(readFileSync(file, "utf8")).toBe(newer);
        }
      );
    })
  );

  test(
    "a role move that never settles still lets the next tick refresh the registration",
    inRow(async () => {
      await withEnvoyTimings(
        { heartbeatMs: 25, passDeadlineMs: UNRACED_PASS_DEADLINE_MS },
        async () => {
          const role = "legion-controller";
          let wedgeRoleRead = false;
          const parked = Promise.withResolvers<void>();
          const answered = Promise.withResolvers<void>();
          const intervals: (() => void)[] = [];
          const ticks = heartbeatTicks(intervals);
          globalThis.fetch = standInFetch(async (input, init) => {
            const url = new URL(input.toString());
            if (url.pathname === `/v1/roles/${role}`) {
              if (wedgeRoleRead) {
                wedgeRoleRead = false;
                parked.resolve();
                await answered.promise;
              }
              return response({ role, holder: "ses_wedged_move", last_seen: 1 });
            }
            if (url.pathname === "/v1/roles/set") {
              return response({
                session_id: "ses_wedged_move",
                machine_id: "test",
                dir: "/tmp/envoy-omp-test",
                topics: [`notifications.role.${role}`],
              });
            }
            if (url.pathname === "/v1/interests/subscribe") ticks.accept();
            return responseWithRegistration(input, init, {});
          });
          const { default: envoyExtension }: EnvoyModule = await import(
            "./envoy.ts?heartbeat-wedged-move"
          );
          const fixture = createPi();
          const context: SessionContext = {
            ...sessionContext("ses_wedged_move"),
            setInterval: (callback) => intervals.push(callback),
          };
          await envoyExtension(fixture.pi);
          await fixture.handlers.get("session_start")?.({}, context);
          await fixture.tools.find((tool) => tool.name === "envoy_role_set")?.execute("", { role });
          expect(ticks.registrations()).toBe(1);

          wedgeRoleRead = true;
          await ticks.registered();
          expect(ticks.registrations()).toBe(2);
          await settled("the tick's role move to park in its read of the role", parked.promise);
          expect(ticks.registrations()).toBe(2);

          await ticks.refreshed();
          expect(ticks.registrations()).toBe(3);

          answered.resolve();
          for (let step = 0; step < 20; step += 1) await new Promise((r) => setImmediate(r));
        }
      );
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a stalled pass logs a refused independent registration without claiming it refreshed",
    inRow(async () => {
      await withEnvoyTimings(
        { heartbeatMs: 25, passDeadlineMs: UNRACED_PASS_DEADLINE_MS },
        async () => {
          const role = "legion-controller";
          const intervals: (() => void)[] = [];
          const ticks = heartbeatTicks(intervals);
          const answered = Promise.withResolvers<void>();
          let wedgeRoleRead = false;
          let refuseRefresh = false;
          globalThis.fetch = standInFetch(async (input, init) => {
            const url = new URL(input.toString());
            if (url.pathname === `/v1/roles/${role}`) {
              if (wedgeRoleRead) {
                wedgeRoleRead = false;
                await answered.promise;
              }
              return response({ role, holder: "ses_stalled_refresh_refused", last_seen: 1 });
            }
            if (url.pathname === "/v1/roles/set") {
              return claimGranted("ses_stalled_refresh_refused", role);
            }
            if (url.pathname === "/v1/interests/subscribe") {
              ticks.accept();
              if (refuseRefresh) {
                return Response.json(
                  { error: "the session name belongs to another identity" },
                  { status: 403 }
                );
              }
            }
            return responseWithRegistration(input, init, {});
          });
          const { default: envoyExtension }: EnvoyModule = await import(
            "./envoy.ts?heartbeat-stalled-refresh-refused"
          );
          const entries: { level: string; message: string; context?: unknown }[] = [];
          const stopSink = rowLogSink((entry) => entries.push(entry));
          try {
            const fixture = createPi();
            const context: SessionContext = {
              ...sessionContext("ses_stalled_refresh_refused"),
              setInterval: (callback) => intervals.push(callback),
            };
            await envoyExtension(fixture.pi);
            await fixture.handlers.get("session_start")?.({}, context);
            await fixture.tools
              .find((tool) => tool.name === "envoy_role_set")
              ?.execute("", { role });
            wedgeRoleRead = true;
            await ticks.registered();
            refuseRefresh = true;
            entries.length = 0;

            await ticks.refreshed();
            await settle();
            expect(entries.some((entry) => entry.message.includes("refreshed"))).toBe(false);
            await until(
              "the refused refresh warning",
              rowProbe(() =>
                entries.some(
                  (entry) =>
                    entry.level === "warn" && entry.message.includes("registration refresh failed")
                )
              )
            );
            const failures = entries.filter(
              (entry) =>
                entry.level === "warn" && entry.message.includes("registration refresh failed")
            );
            expect(failures).toHaveLength(1);
            expect(JSON.stringify(failures[0])).toContain("403");
            expect(JSON.stringify(failures[0])).toContain(
              "the session name belongs to another identity"
            );

            await ticks.refreshed();
            await until(
              "the next refused refresh warning",
              rowProbe(
                () =>
                  entries.filter(
                    (entry) =>
                      entry.level === "warn" &&
                      entry.message.includes("registration refresh failed")
                  ).length >= 2
              )
            );
          } finally {
            answered.resolve();
            stopSink();
          }
        }
      );
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a stall is warned once and each accepted independent refresh is logged",
    inRow(async () => {
      await withEnvoyTimings(
        { heartbeatMs: 25, passDeadlineMs: UNRACED_PASS_DEADLINE_MS },
        async () => {
          const role = "legion-controller";
          let wedgeRoleRead = false;
          let observeRefresh = false;
          let holdRefresh = false;
          const intervals: (() => void)[] = [];
          const ticks = heartbeatTicks(intervals);
          const answered = Promise.withResolvers<void>();
          const refreshArrived = Promise.withResolvers<void>();
          const answerRefresh = Promise.withResolvers<void>();
          globalThis.fetch = standInFetch(async (input, init) => {
            const url = new URL(input.toString());
            if (url.pathname === `/v1/roles/${role}`) {
              if (wedgeRoleRead) {
                wedgeRoleRead = false;
                await answered.promise;
              }
              return response({ role, holder: "ses_stall_once", last_seen: 1 });
            }
            if (url.pathname === "/v1/roles/set") {
              return claimGranted("ses_stall_once", role);
            }
            if (url.pathname === "/v1/interests/subscribe") {
              ticks.accept();
              if (observeRefresh) {
                if (holdRefresh) {
                  holdRefresh = false;
                  refreshArrived.resolve();
                  await answerRefresh.promise;
                }
                const answer = (await responseWithRegistration(input, init, {}).json()) as Record<
                  string,
                  unknown
                >;
                return Response.json({
                  ...answer,
                  topics: ["notifications.agent.ses_stall_once", "notifications.proof.extra"],
                });
              }
            }
            return responseWithRegistration(input, init, {});
          });
          const { default: envoyExtension }: EnvoyModule = await import(
            "./envoy.ts?heartbeat-stall-said-once"
          );
          const warnings: string[] = [];
          const refreshed: unknown[] = [];
          const refreshMessages: string[] = [];
          const stopSink = rowLogSink((entry) => {
            if (entry.level === "warn") warnings.push(entry.message);
            if (entry.message.includes("refreshed")) refreshMessages.push(entry.message);
            if (entry.message === "envoy: registration refreshed after reconcile pass stalled") {
              refreshed.push(entry.context);
            }
          });
          try {
            const fixture = createPi();
            const notifications: string[] = [];
            const context: SessionContext = {
              ...sessionContext("ses_stall_once"),
              setInterval: (callback) => intervals.push(callback),
              ui: { ...sessionContext().ui, notify: (message) => notifications.push(message) },
            };
            await envoyExtension(fixture.pi);
            await fixture.handlers.get("session_start")?.({}, context);
            await fixture.tools
              .find((tool) => tool.name === "envoy_role_set")
              ?.execute("", { role });
            expect(ticks.registrations()).toBe(1);

            await ticks.registered();
            await settle();
            expect(notifications).toEqual([]);

            wedgeRoleRead = true;
            await ticks.registered();
            expect(notifications).toEqual([]);
            observeRefresh = true;
            holdRefresh = true;
            await ticks.refreshed();
            await settled("the independent refresh to reach the listener", refreshArrived.promise);
            await settle();
            expect(refreshMessages).toEqual([]);
            answerRefresh.resolve();
            await until(
              "the accepted refresh log",
              rowProbe(() => refreshed.length === 1)
            );
            for (let count = 2; count <= 3; count += 1) {
              await ticks.refreshed();
              await until(
                "the next accepted refresh log",
                rowProbe(() => refreshed.length === count)
              );
            }
            expect(refreshed).toHaveLength(3);
            for (const entry of refreshed) {
              expect(entry).toEqual(
                expect.objectContaining({
                  sessionID: "ses_stall_once",
                  topics: ["notifications.agent.ses_stall_once", "notifications.proof.extra"],
                })
              );
            }
            expect(notifications.filter((message) => message.includes("has stalled"))).toHaveLength(
              1
            );
            expect(notifications).toHaveLength(1);
            expect(
              warnings.filter((message) => message === "envoy: reconcile pass stalled")
            ).toHaveLength(1);

            observeRefresh = false;
            answered.resolve();
            for (let step = 0; step < 20; step += 1) await new Promise((r) => setImmediate(r));
            await ticks.registered();
            await settle();
            expect(notifications).toHaveLength(1);
            expect(
              warnings.filter((message) => message === "envoy: reconcile pass stalled")
            ).toHaveLength(1);
          } finally {
            answerRefresh.resolve();
            answered.resolve();
            stopSink();
          }
        }
      );
    })
  );

  describe("the tmux place a registration carries", () => {
    const PLACE: TmuxPlace = {
      socket: "/tmp/tmux-1000/default",
      server_pid: "4242",
      session_name: "legion",
      window_id: "@3",
      window_index: 2,
      window_name: "infra-883",
      pane_id: "%7",
      pane_index: 1,
      layout: "a1b2,80x24,0,0,7",
      zoomed: false,
    };
    const MOVED: TmuxPlace = { ...PLACE, window_id: "@9", window_index: 5, window_name: "moved" };

    async function bootPlacedSession(query: string, sessionID: string) {
      const ownRow = rowCheck();
      const places: (TmuxPlace | undefined)[] = [];
      let registered: (() => void) | undefined;
      globalThis.fetch = standInFetch(async (input, init) => {
        const url = new URL(input.toString());
        if (url.pathname === "/v1/interests/subscribe" && init?.body !== undefined) {
          places.push(JSON.parse(String(init?.body)).tmux_place);
          registered?.();
        }
        return responseWithRegistration(input, init, {});
      });
      const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
      const fixture = createPi();
      const heartbeats: (() => void)[] = [];
      const context: SessionContext = {
        ...sessionContext(sessionID),
        setInterval: (callback) => {
          heartbeats.push(callback);
        },
      };
      await envoyExtension(fixture.pi);
      const shutDown = rowSessionShutdown(fixture, context);
      await fixture.handlers.get("session_start")?.({}, context);
      return {
        places,
        bootedAt: Date.now(),
        heartbeat: async () => {
          stillOn(ownRow, "ticking the placed session's heartbeat");
          const sent = Promise.withResolvers<void>();
          const before = places.length;
          registered = () => {
            if (places.length > before) sent.resolve();
          };
          for (const tick of heartbeats) tick();
          await settledOnEitherClock(
            "the heartbeat's registration to reach the listener",
            sent.promise
          );
        },
        shutDown,
      };
    }

    const PLACE_LIFETIME_MS = 30_000;

    function atPlaceLifetime(body: () => Promise<void>): Promise<void> {
      return withEnvoyTimings({ tmuxPlaceCacheMs: PLACE_LIFETIME_MS }, () => onFakeTimers(body));
    }

    async function heartbeatPastTheLifetime(session: {
      bootedAt: number;
      heartbeat: () => Promise<void>;
    }) {
      const ownRow = rowCheck();
      await settle();
      stillOn(ownRow, "moving the system time");
      setSystemTime(new Date(session.bootedAt + PLACE_LIFETIME_MS + 1_000));
      await session.heartbeat();
    }

    test(
      "two registrations while one reading is away read tmux once",
      inRow(async () => {
        await atPlaceLifetime(async () => {
          tmuxPlaceState.reading = () => ({ kind: "place", place: PLACE });
          const session = await bootPlacedSession("tmux-place-one-flight", "ses_tmux_one_flight");
          try {
            const reading = Promise.withResolvers<TmuxPlaceReading>();
            tmuxPlaceState.reading = () => reading.promise;
            await heartbeatPastTheLifetime(session);
            await heartbeatPastTheLifetime(session);

            expect(tmuxPlaceState.calls).toHaveLength(2);
            expect(session.places).toEqual([undefined, PLACE, PLACE]);
            reading.resolve({ kind: "place", place: MOVED });
          } finally {
            await session.shutDown();
          }
        });
      })
    );

    test(
      "reads tmux once for every registration inside the cache lifetime",
      inRow(async () => {
        let next: TmuxPlaceReading = { kind: "place", place: PLACE };
        tmuxPlaceState.reading = () => next;
        const session = await bootPlacedSession("tmux-place-cached", "ses_tmux_cached");
        try {
          next = { kind: "place", place: MOVED };
          await session.heartbeat();

          expect(tmuxPlaceState.calls).toHaveLength(1);
          expect(session.places).toEqual([undefined, PLACE]);
        } finally {
          await session.shutDown();
        }
      })
    );

    test(
      "reads tmux again for a registration past the cache lifetime",
      inRow(async () => {
        await atPlaceLifetime(async () => {
          let next: TmuxPlaceReading = { kind: "place", place: PLACE };
          tmuxPlaceState.reading = () => next;
          const session = await bootPlacedSession("tmux-place-expired", "ses_tmux_expired");
          try {
            next = { kind: "place", place: MOVED };
            await heartbeatPastTheLifetime(session);
            await heartbeatPastTheLifetime(session);

            expect(tmuxPlaceState.calls).toHaveLength(2);
            expect(session.places).toEqual([undefined, PLACE, MOVED]);
          } finally {
            await session.shutDown();
          }
        });
      })
    );

    test(
      "a refused reading registers no place and clears the one it held",
      inRow(async () => {
        await atPlaceLifetime(async () => {
          let next: TmuxPlaceReading = { kind: "place", place: PLACE };
          tmuxPlaceState.reading = () => next;
          const session = await bootPlacedSession("tmux-place-refused", "ses_tmux_refused");
          try {
            next = { kind: "refused" };
            await heartbeatPastTheLifetime(session);
            await heartbeatPastTheLifetime(session);

            expect(tmuxPlaceState.calls).toHaveLength(2);
            expect(session.places).toEqual([undefined, PLACE, undefined]);
          } finally {
            await session.shutDown();
          }
        });
      })
    );

    test(
      "a timed-out reading registers the last place read",
      inRow(async () => {
        await atPlaceLifetime(async () => {
          let next: TmuxPlaceReading = { kind: "place", place: PLACE };
          tmuxPlaceState.reading = () => next;
          const session = await bootPlacedSession("tmux-place-timeout", "ses_tmux_timeout");
          try {
            next = { kind: "timedOut" };
            await heartbeatPastTheLifetime(session);
            await heartbeatPastTheLifetime(session);

            expect(tmuxPlaceState.calls).toHaveLength(2);
            expect(session.places).toEqual([undefined, PLACE, PLACE]);
          } finally {
            await session.shutDown();
          }
        });
      })
    );

    test(
      "a reading that throws still registers the session, without a place",
      inRow(async () => {
        tmuxPlaceState.reading = () => {
          throw new Error("the tmux reader broke");
        };
        const session = await bootPlacedSession("tmux-place-throws", "ses_tmux_throws");
        try {
          await session.heartbeat();

          expect(session.places).toEqual([undefined, undefined]);
        } finally {
          await session.shutDown();
        }
      })
    );

    test(
      "a session with neither TMUX nor TMUX_PANE runs no tmux call at all",
      inRow(async () => {
        const calls: string[] = [];
        const exec: ExecFn = async (file, args) => {
          calls.push([file, ...args].join(" "));
          return { stdout: "" };
        };
        tmuxPlaceState.reading = (env) => realReadTmuxPlace(env, exec);
        const session = await bootPlacedSession("tmux-place-outside", "ses_tmux_outside");
        try {
          expect(tmuxPlaceState.calls).toHaveLength(1);
          expect(tmuxPlaceState.calls[0]?.env.TMUX).toBeUndefined();
          expect(tmuxPlaceState.calls[0]?.env.TMUX_PANE).toBeUndefined();
          expect(calls).toEqual([]);
          expect(session.places).toEqual([undefined]);
        } finally {
          await session.shutDown();
        }
      })
    );
  });
});
