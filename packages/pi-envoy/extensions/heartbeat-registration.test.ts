// The rows on the registration a session's heartbeat sends: the refresh that goes on while a
// regain hook, a pass, a role move or a whole stall does not settle, and the tmux place each
// registration carries. They have a file of their own, which holds the rows of this subject and
// stays under 1,000 lines. Their `describe` is "envoy OMP extension", the one `envoy.test.ts`
// uses, so a row's full name is the same in every file. Both files share one harness
// (`../test/extension-harness`).
import { describe, expect, setSystemTime, spyOn, test } from "bun:test";
import { SESSION_HEARTBEAT_MS } from "@legion/contracts";
import type { ExecFn } from "@legion/envoy-client/dispatch-cwd";
import type { TmuxPlace, TmuxPlaceReading } from "@legion/envoy-client/tmux-place";
import { onEnvoyRoleRegained } from "@legion/pi-shared/role-claim-bridge";
import { settled, until } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  heartbeatTicks,
  onFakeTimers,
  realReadTmuxPlace,
  rowLogSink,
  rowProbe,
  rowSessionShutdown,
  sessionContext,
  settle,
  settledOnEitherClock,
  tmuxPlaceState,
  UNRACED_PASS_DEADLINE_MS,
  useExtensionHarness,
  withEnvoyTimings,
} from "../test/extension-harness";
import {
  inRow,
  pushNatsStatus,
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
    "a regain hook that never settles does not block the next heartbeat tick's registration",
    inRow(async () => {
      // The hook is legion.ts's daemon round-trip (`claims/ready`, retried on an outage or a
      // transport failure), which this side cannot bound. The heartbeat's healing latch must
      // release once registration and the claim are settled, or a stuck hook would stop
      // re-registration and let the session's registry entry lapse.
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

      // The hook is still pending. The next tick must still register.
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
    "a pass stuck on a listener call that never answers still lets later ticks refresh the registration",
    inRow(async () => {
      // The registration refresh is the last step of a pass. A listener socket that neither answers
      // nor errors used to hold every later pass behind it for the life of the process: the pane's
      // registry record then lapsed while it ran on, and every other agent was told there was no
      // live session for it. The refresh has to keep going, tick after tick, not recover once.
      // The ticks are hand-driven, and the age the refresh is decided on is read from the real
      // clock (`Date.now() - registeredAt`), so a tick inside that interval posts nothing: the row
      // waits on the registration reaching the listener, and ticks again until it does, rather than
      // reading the count after a sleep a loaded machine outruns.
      // An hour, past the command's guard, so no deadline ends a pass (`UNRACED_PASS_DEADLINE_MS`).
      // The wedged pass then holds the queue until the row answers it, and only the tick's own
      // refresh can move the count meanwhile. A deadline a loaded host can reach abandons the
      // wedged pass, and an ordinary pass behind it then moves the count, so the row would pass
      // with the tick's own refresh removed.
      await withEnvoyTimings(
        { heartbeatMs: 25, passDeadlineMs: UNRACED_PASS_DEADLINE_MS },
        async () => {
          let wedgePass = false;
          const wedged = Promise.withResolvers<void>();
          const answered = Promise.withResolvers<void>();
          const intervals: (() => void)[] = [];
          const ticks = heartbeatTicks(intervals);
          globalThis.fetch = standInFetch(async (input, init) => {
            if (new URL(input.toString()).pathname === "/v1/interests/subscribe") {
              // The call the pass awaits, as a socket that is accepted and never answered leaves it:
              // nothing resolves it, and the request's abort signal goes unread.
              if (wedgePass) {
                wedgePass = false;
                wedged.resolve();
                await answered.promise;
              } else ticks.accept();
            }
            return responseWithRegistration(input, init, {});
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

          wedgePass = true;
          intervals[0]?.();
          // The pass is inside that call, so its own registration never reached the listener.
          await settled(
            "the tick's pass to reach the registration call it wedges in",
            wedged.promise
          );
          expect(ticks.registrations()).toBe(1);

          // A refresh interval with nothing accepted: the tick posts the registration itself.
          const second = await ticks.refreshed();
          expect(second).toBeGreaterThan(1);

          // And the ticks after it do too: the refresh resumes, it does not recover once.
          expect(await ticks.refreshed()).toBeGreaterThan(second);

          // Answer at last, so the pass settles and leaves no deadline timer behind.
          answered.resolve();
          for (let step = 0; step < 20; step += 1) await new Promise((r) => setImmediate(r));
        }
      );
      // What can hang is a refresh that never comes (`refreshed`), which a tick with no refresh of
      // its own leaves for good, since the wedged pass outlasts the row.
    })
  );

  test(
    "a role move that never settles still lets the next tick refresh the registration",
    inRow(async () => {
      // What a wedged envoy_role_set or a wedged Legion claim leaves behind: the role-move queue is
      // held, and the heartbeat's pass awaits its own move inside it. Without the move's deadline
      // and the tick's own refresh, the session's registry record lapses while the pane runs on,
      // and the listener reaps the very role claim the move was about.
      // The ticks are hand-driven. The tick that starts the pass is awaited until the pass's
      // registration reaches the listener, and then until its move is parked at the listener. The
      // refresh after it is decided on the registration's age on the real clock, so a tick inside
      // the 25 ms interval posts nothing: the row ticks again until the refresh shows at the
      // listener, rather than reading the count after a sleep a loaded machine outruns.
      // An hour, past the command's guard, so no deadline ends the pass or its move
      // (`UNRACED_PASS_DEADLINE_MS`). The move then stays parked until the row answers it, and only
      // the tick's own refresh can move the count meanwhile. A deadline a loaded host can reach
      // abandons the move, and an ordinary pass behind it then moves the count, so the row would
      // pass with the tick's own refresh removed.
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
                // The move's read of its role, as a listener that never answers leaves it.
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

          // This tick registers, then parks in the role move its pass awaits.
          wedgeRoleRead = true;
          await ticks.registered();
          expect(ticks.registrations()).toBe(2);
          await settled("the tick's role move to park in its read of the role", parked.promise);
          expect(ticks.registrations()).toBe(2);

          // The move is still in flight, and a tick past the refresh interval refreshes the
          // registration regardless.
          await ticks.refreshed();
          expect(ticks.registrations()).toBe(3);

          // Answer at last, so the move and its pass settle and leave no deadline timer behind.
          answered.resolve();
          for (let step = 0; step < 20; step += 1) await new Promise((r) => setImmediate(r));
        }
      );
      // What can hang is a refresh that never comes, which a tick with no refresh of its own leaves
      // for good, since the parked move outlasts the row.
    })
  );

  test(
    "a stalled pass logs a refused independent registration without claiming it refreshed",
    inRow(async () => {
      await withEnvoyTimings(
        { heartbeatMs: 25, passDeadlineMs: UNRACED_PASS_DEADLINE_MS },
        async () => {
          const intervals: (() => void)[] = [];
          const ticks = heartbeatTicks(intervals);
          const answered = Promise.withResolvers<void>();
          let wedgePass = false;
          let refuseRefresh = false;
          globalThis.fetch = standInFetch(async (input, init) => {
            if (new URL(input.toString()).pathname === "/v1/interests/subscribe") {
              ticks.accept();
              if (wedgePass) {
                wedgePass = false;
                await answered.promise;
              } else if (refuseRefresh) {
                return Response.json(
                  { error: "the session name belongs to another identity" },
                  { status: 403 }
                );
              }
            }
            return responseWithRegistration(input, init, {});
          });
          // Each row loads its own extension after the host and listener stand-ins are installed.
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
            wedgePass = true;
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

  test(
    "a stall is warned once and each accepted independent refresh is logged",
    inRow(async () => {
      // A stall is warned once per episode, but each accepted refresh has its own outcome log.
      // The refresh is decided on a real-clock age, so a stall's tick posts once that age passes the
      // interval: the row ticks until each refresh reaches the listener.
      // An hour, past the command's guard, so no deadline ends the wedged pass
      // (`UNRACED_PASS_DEADLINE_MS`): the stall lasts until the row answers it. A deadline a loaded
      // host can reach ends the episode early, and an ordinary pass then refreshes the registration,
      // so the row would pass with the tick's own refresh removed.
      await withEnvoyTimings(
        { heartbeatMs: 25, passDeadlineMs: UNRACED_PASS_DEADLINE_MS },
        async () => {
          let wedgePass = false;
          let observeRefresh = false;
          let holdRefresh = false;
          const intervals: (() => void)[] = [];
          const ticks = heartbeatTicks(intervals);
          const answered = Promise.withResolvers<void>();
          const refreshArrived = Promise.withResolvers<void>();
          const answerRefresh = Promise.withResolvers<void>();
          globalThis.fetch = standInFetch(async (input, init) => {
            if (new URL(input.toString()).pathname === "/v1/interests/subscribe") {
              ticks.accept();
              if (wedgePass) {
                wedgePass = false;
                await answered.promise;
              }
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
            expect(ticks.registrations()).toBe(1);

            // A healthy tick before any stall is silent.
            await ticks.registered();
            await settle();
            expect(notifications).toEqual([]);

            // The tick whose pass registers, and then parks in that registration.
            wedgePass = true;
            await ticks.registered();
            // No tick has met the stall yet.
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

            // The pass settles: the episode is over, and the tick after it is silent again.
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
      // What can hang is a registration that never reaches the listener: a refresh that never comes
      // inside the stall, which lasts past the row, or a pass that never registers, the wedged one
      // included. Each such wait ends at the row's deadline, naming what it waited for.
    })
  );

  describe("registrations while the listener's name does not resolve", () => {
    // The resolver outage of these rows, on the row's own clock: as long as a whole machine's
    // resolver failed for, and longer than the 20 s a failed tick's one extra call can wait.
    const OUTAGE_MS = 35_000;
    // The longest wait of the backoff a registration that reached no listener is retried on.
    const WITHIN_MS = 15_000;

    interface Sent {
      readonly atMs: number;
      readonly accepted: boolean;
    }

    /**
     * One session whose listener's name does not resolve from 0 to `OUTAGE_MS` on a clock the row
     * drives: the host's heartbeat interval, its one-shot timers and `events` run in time order on
     * it, each once what the one before it started has ended. The session starts one interval
     * before its tick at `tickAtMs`. Answers when each registration was sent and whether it was
     * accepted, up to the first one accepted once the name resolves again. Every draw is 0, so the
     * waits are the low ends of their ranges.
     */
    async function registrationsThroughOutage(
      query: string,
      tickAtMs: number,
      events: readonly { readonly atMs: number; readonly run: () => void }[] = []
    ): Promise<readonly Sent[]> {
      let now = tickAtMs - SESSION_HEARTBEAT_MS;
      let failedAttempts = 0;
      const sent: Sent[] = [];
      globalThis.fetch = standInFetch(async (input, init) => {
        const registering = new URL(input.toString()).pathname === "/v1/interests/subscribe";
        if (now >= 0 && now < OUTAGE_MS) {
          // Each registration makes two attempts, and the first of them is the one recorded.
          if (registering && failedAttempts++ % 2 === 0) sent.push({ atMs: now, accepted: false });
          // What Bun's fetch throws for a name that does not resolve (measured on Bun 1.4.4).
          throw Object.assign(new TypeError("getaddrinfo ENOTFOUND envoy.test"), {
            code: "ENOTFOUND",
            syscall: "getaddrinfo",
          });
        }
        if (registering) sent.push({ atMs: now, accepted: true });
        return responseWithRegistration(input, init, {});
      });
      const draws = spyOn(Math, "random").mockReturnValue(0);
      try {
        const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
        const fixture = createPi();
        const timers: { atMs: number; readonly run: () => void; readonly everyMs?: number }[] =
          events.map((event) => ({ ...event }));
        const context: SessionContext = {
          ...sessionContext(`ses_${query.replaceAll("-", "_")}`),
          setInterval: (run, everyMs) => timers.push({ atMs: now + everyMs, run, everyMs }),
          setTimeout: (run, delayMs) => {
            timers.push({ atMs: now + delayMs, run: () => void run() });
          },
        };
        await envoyExtension(fixture.pi);
        await fixture.handlers.get("session_start")?.({}, context);
        const restored = () => sent.some((each) => each.accepted && each.atMs >= OUTAGE_MS);
        while (!restored() && now < OUTAGE_MS + SESSION_HEARTBEAT_MS * 2) {
          timers.sort((a, b) => a.atMs - b.atMs);
          const next = timers.shift();
          if (next === undefined) break;
          now = next.atMs;
          if (next.everyMs !== undefined) timers.push({ ...next, atMs: now + next.everyMs });
          next.run();
          await settle();
          await until(
            "the registration under way to send its second attempt",
            rowProbe(() => failedAttempts % 2 === 0)
          );
          await settle();
        }
        return sent.filter((each) => each.atMs >= 0);
      } finally {
        draws.mockRestore();
      }
    }

    const restoredAfter = (sent: readonly Sent[]): number | undefined =>
      sent.find((each) => each.accepted && each.atMs >= OUTAGE_MS)?.atMs;

    test.each([0, 14_000, 33_000])(
      "a heartbeat %p ms into the outage is followed by a registration accepted within 15 s of the name resolving again",
      (tickAtMs) =>
        inRow(async () => {
          const sent = await registrationsThroughOutage(`unreached-tick-${tickAtMs}`, tickAtMs);
          expect(sent[0]).toEqual({ atMs: tickAtMs, accepted: false });
          expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        })()
    );

    test(
      "a reconnect's registration that reached no listener is retried within 15 s, not left to the next heartbeat",
      inRow(async () => {
        // The last tick was accepted just before the outage, so the next is 89 s into it.
        const sent = await registrationsThroughOutage("unreached-reconnect", -1_000, [
          { atMs: 34_000, run: () => pushNatsStatus("reconnect") },
        ]);
        expect(sent[0]).toEqual({ atMs: 34_000, accepted: false });
        expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
      })
    );

    test(
      "registrations that reach no listener share one retry, whichever path sent them",
      inRow(async () => {
        // The tick fails at 0 and arms the retry; the reconnect's registration fails at 2 s while
        // that retry is owed, and starts no second one. The waits double from 0.5 s to 7.5 s.
        const sent = await registrationsThroughOutage("unreached-one-retry", 0, [
          { atMs: 2_000, run: () => pushNatsStatus("reconnect") },
        ]);
        expect(sent.map(({ atMs }) => atMs)).toEqual([
          0, 500, 1_500, 2_000, 3_500, 7_500, 15_000, 22_500, 30_000, 37_500,
        ]);
        expect(sent.map(({ accepted }) => accepted).indexOf(true)).toBe(9);
      })
    );
  });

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
    /** The same session after someone moved its pane to a window of its own. */
    const MOVED: TmuxPlace = { ...PLACE, window_id: "@9", window_index: 5, window_name: "moved" };

    /**
     * Boots one session against a listener that records the `tmux_place` of every registration it
     * answers, and hands back those places — `undefined` for a registration that carried none —
     * beside the heartbeat tick that sends the next one and the session's shutdown, which stops
     * its place cache's refresh timer. Each case shuts its session down in a `finally`, and the
     * file's `afterEach` shuts down a session its row left running, a row its guard abandoned
     * included (`rowShutdown`): whichever comes first starts the shutdown, and the other answers
     * that same run.
     */
    async function bootPlacedSession(query: string, sessionID: string) {
      // The row the session is booted in: its heartbeat checks it first, so a body its guard
      // abandoned ticks nothing inside the row after it.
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
        /** The moment the session booted: the first registration's reading is stamped then. */
        bootedAt: Date.now(),
        /** Ticks every interval the session registered, and waits for the registration it sends,
         *  on the real clock or the test's (`atPlaceLifetime`), until the row's deadline. */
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
        /** Shuts the session down, which stops its place cache's timer (`rowShutdown`). */
        shutDown,
      };
    }

    /** The lifetime these cases run the place cache at: the one a session runs at where nothing
     *  names another. What each case counts is the readings its registrations start.
     *
     *  The cache also reads tmux on a refresh timer of its own, armed by the session's first
     *  registration at the lifetime, until the session shuts down, which each case does at its
     *  end: on the real clock that timer read tmux once more whenever a slow run took a lifetime,
     *  and a case counted three readings where it starts two. So every case that crosses the
     *  lifetime runs on the test's clock (`atPlaceLifetime`), where that timer stands still unless
     *  the case advances it, which none does. */
    const PLACE_LIFETIME_MS = 30_000;

    /** Runs `body` with the place cache at `PLACE_LIFETIME_MS` and on the test's clock
     *  (`onFakeTimers`), for a case that crosses the lifetime. The cache measures the lifetime on
     *  `Date.now` and refreshes on a `setInterval` of its own (`createTmuxPlaceCache`), and the
     *  test's clock holds both, so the lifetime passes only when the case moves the clock
     *  (`heartbeatPastTheLifetime`), whatever the host's speed: on the real clock a slow host could
     *  pass it mid-case, and the refresh would add a reading. The clock is on before the session's
     *  first registration, which arms that timer. Nothing the case waits for needs the clock to
     *  move: the readings, the registrations and the shutdown are in-process here. */
    function atPlaceLifetime(body: () => Promise<void>): Promise<void> {
      return withEnvoyTimings({ tmuxPlaceCacheMs: PLACE_LIFETIME_MS }, () => onFakeTimers(body));
    }

    /** The next registration a session sends once its cached reading has aged out. The case moves
     *  the clock the cache reads (`Date.now`, held on the test's clock by `atPlaceLifetime`) past
     *  the lifetime, which fires no timer, rather than waiting it out. Every crossing lands on the
     *  same instant, one lifetime past the boot, so a reading one crossing starts is still fresh at
     *  the next. The pass the previous tick started is let settle first, since a tick that finds
     *  one still holding the queue refreshes nothing while the registration it would refresh is
     *  fresh. A body its guard abandoned that gets here only after its row ended throws before it
     *  moves the time (`stillOn`), so it moves no clock of the row after it. */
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
            // A reading that has not answered yet: the registration past the lifetime starts it,
            // and the one after that finds it still away. Two readings at once would have the
            // slower of them overwrite the newer answer with its older one.
            const reading = Promise.withResolvers<TmuxPlaceReading>();
            tmuxPlaceState.reading = () => reading.promise;
            await heartbeatPastTheLifetime(session);
            await heartbeatPastTheLifetime(session);

            // Two registrations, and the one reading they share, which neither waited for: both
            // carry the place the cache held while it was away.
            expect(tmuxPlaceState.calls).toHaveLength(2);
            expect(session.places).toEqual([undefined, PLACE, PLACE]);
            reading.resolve({ kind: "place", place: MOVED });
          } finally {
            await session.shutDown();
          }
        });
        // What can hang is the boot or the shutdown, should one wait on a timer, which the test's
        // clock never runs here; the command's guard ends it. A heartbeat's registration that never
        // comes ends at the row's deadline, naming it (`bootPlacedSession`).
      })
    );

    test(
      "reads tmux once for every registration inside the cache lifetime",
      inRow(async () => {
        let next: TmuxPlaceReading = { kind: "place", place: PLACE };
        tmuxPlaceState.reading = () => next;
        const session = await bootPlacedSession("tmux-place-cached", "ses_tmux_cached");
        try {
          // A pane that moved while the reading is still fresh is not read again, and not reported.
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
            // The registration past the lifetime starts the reading of the moved pane; the one
            // after it is the first to carry it, and reads nothing itself — both heartbeats cross
            // the same instant, so the reading in between is still fresh.
            await heartbeatPastTheLifetime(session);
            await heartbeatPastTheLifetime(session);

            expect(tmuxPlaceState.calls).toHaveLength(2);
            expect(session.places).toEqual([undefined, PLACE, MOVED]);
          } finally {
            await session.shutDown();
          }
        });
        // What can hang is the boot or the shutdown, should one wait on a timer, which the test's
        // clock never runs here; the command's guard ends it. A heartbeat's registration that never
        // comes ends at the row's deadline, naming it (`bootPlacedSession`).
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
            // The session left its pane: the listener's entry must lose the place, not keep a
            // stale one.
            next = { kind: "refused" };
            await heartbeatPastTheLifetime(session);
            await heartbeatPastTheLifetime(session);

            expect(tmuxPlaceState.calls).toHaveLength(2);
            expect(session.places).toEqual([undefined, PLACE, undefined]);
          } finally {
            await session.shutDown();
          }
        });
        // What can hang is the boot or the shutdown, should one wait on a timer, which the test's
        // clock never runs here; the command's guard ends it. A heartbeat's registration that never
        // comes ends at the row's deadline, naming it (`bootPlacedSession`).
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
            // A server too loaded to answer in time must not take a live session off the layout.
            next = { kind: "timedOut" };
            await heartbeatPastTheLifetime(session);
            await heartbeatPastTheLifetime(session);

            expect(tmuxPlaceState.calls).toHaveLength(2);
            expect(session.places).toEqual([undefined, PLACE, PLACE]);
          } finally {
            await session.shutDown();
          }
        });
        // What can hang is the boot or the shutdown, should one wait on a timer, which the test's
        // clock never runs here; the command's guard ends it. A heartbeat's registration that never
        // comes ends at the row's deadline, naming it (`bootPlacedSession`).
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
        // The real reader, over an exec that records: what decides there is nothing to ask is the
        // reader itself, and every session in a Kubernetes pod is this one.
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
