// The `describe` is "envoy OMP extension", the one `envoy.test.ts` uses, so a row's full name is
// the same in every file.
import { describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  onPassClock,
  rowStderr,
  useExtensionHarness,
  watchdogLine,
  watchdogRecords,
  watchdogSession,
  withEnvoyTimings,
} from "../test/extension-harness";
import { inRow, natsState } from "../test/listener-stand-in";

useExtensionHarness();

// The rows run on the test's clock: the watchdog reads on timers of this process, so a window
// passes only as a row moves that clock. A window of 1 s is read every 100 ms, a tenth of it, under
// a heartbeat interval of 250 ms, as production's 90 s is under its 300 s. A row moves the clock to
// a millisecond short of the window's end, then across the one reading of the tenth after it.
const WINDOW_MS = 1_000;
const READING_MS = 100;
const HEARTBEAT_MS = 250;
const STOP_AFTER_MS = 50;

/** The listener's refusal of a registration, which no client call retries. */
function refusedRegistration(): Response {
  return Response.json({ error: "the listener refused this registration" }, { status: 400 });
}

describe("envoy OMP extension", () => {
  test(
    "a stopped heartbeat timer is armed again and the session registers inside the window",
    inRow(async () => {
      process.env.LEGION_GENERATION = "7";
      await withEnvoyTimings({ heartbeatMs: HEARTBEAT_MS }, () =>
        onPassClock(async (clock) => {
          const watchdog = watchdogRecords();
          const run = await watchdogSession("watchdog-restart", {
            clock,
            session: "ses_watchdog_restart",
            windowMs: WINDOW_MS,
            stopAfterMs: STOP_AFTER_MS,
          });
          const start = clock.now();
          const dialled = natsState.connects.length;
          expect(run.registrations()).toBe(1);

          // The host's interval goes on firing past the injected stop, which drops each tick.
          await clock.advance(STOP_AFTER_MS);
          run.intervals[0]?.();
          await clock.advance(start + WINDOW_MS - 1 - clock.now());
          await clock.turns(1_000, "a registration the window does not allow yet");
          expect(run.registrations()).toBe(1);
          expect(watchdog.actions()).toEqual([]);

          await clock.advance(READING_MS);
          await clock.turns(
            10_000,
            "the registration of the watchdog's takeover, which the row reads itself",
            () => run.registrations() > 1
          );
          expect(run.registrations()).toBe(2);
          expect(watchdog.actions()).toEqual(["restarted"]);
          const [restarted] = watchdog.of("restarted");
          expect(restarted?.level).toBe("warn");
          expect(restarted?.fields).toMatchObject({
            session: "ses_watchdog_restart",
            pid: String(process.pid),
            generation: "7",
            window_ms: String(WINDOW_MS),
          });
          const sinceTickMs = Number(restarted?.fields.since_tick_ms);
          expect(sinceTickMs).toBeGreaterThanOrEqual(WINDOW_MS);
          expect(sinceTickMs).toBeLessThan(WINDOW_MS + READING_MS);
          expect(restarted?.fields.since_registration_ms).toBe(restarted?.fields.since_tick_ms);

          await clock.advance(READING_MS);
          await clock.turns(1_000, "a retry the accepted registration leaves unsent");
          expect(watchdog.actions()).toEqual(["restarted", "recovered"]);
          expect(watchdog.of("recovered")[0]).toMatchObject({
            level: "warn",
            fields: { restarts: "1" },
          });
          expect(run.registrations()).toBe(2);

          // The host returns no interval handle, so its obsolete callback can still return.
          await clock.advance(start + WINDOW_MS + READING_MS - 1 + HEARTBEAT_MS - clock.now());
          await clock.turns(
            10_000,
            "the registration of the armed heartbeat's tick",
            () => run.registrations() > 2
          );
          expect(run.registrations()).toBe(3);
          run.intervals[0]?.();
          await clock.turns(1_000, "a registration the first heartbeat's tick would send");
          expect(run.registrations()).toBe(3);
          expect(run.intervals).toHaveLength(1);
          expect(natsState.connects).toHaveLength(dialled);
          expect(natsState.closedNames).toEqual([]);

          await clock.waitOn("the session's shutdown", run.stop());
          expect(watchdog.actions()).toEqual(["restarted", "recovered", "stopped"]);
          expect(watchdog.of("stopped")[0]).toMatchObject({
            level: "info",
            fields: { restarts: "0", episode_ms: "0" },
          });
        })
      );
    })
  );

  test(
    "with no watchdog window set, the watchdog waits the live window",
    inRow(async () => {
      await onPassClock(async (clock) => {
        const run = await watchdogSession("watchdog-live-window", {
          clock,
          session: "ses_watchdog_live_window",
        });
        await clock.advance(300_000 - 1);
        await clock.turns(1_000, "a registration the live window does not allow yet");
        expect(run.registrations()).toBe(1);
        await clock.advance(30_000);
        await clock.turns(10_000, "the takeover's registration", () => run.registrations() > 1);
        expect(run.registrations()).toBe(2);
        await clock.waitOn("the session's shutdown", run.stop());
      });
    })
  );

  test(
    "a heartbeat that still ticks is left alone through a listener outage",
    inRow(async () => {
      await withEnvoyTimings({ heartbeatMs: HEARTBEAT_MS }, () =>
        onPassClock(async (clock) => {
          const watchdog = watchdogRecords();
          const run = await watchdogSession("watchdog-ticking", {
            clock,
            session: "ses_watchdog_ticking",
            windowMs: WINDOW_MS,
          });
          run.refuse(refusedRegistration);
          for (let tick = 1; tick <= 8; tick += 1) {
            await clock.advance(WINDOW_MS / 2);
            run.intervals[0]?.();
            await clock.wait("the tick's refused registration", () => run.attempts() === 1 + tick);
          }
          await clock.turns(1_000, "a try the watchdog would add to the heartbeat's");
          expect(run.attempts()).toBe(9);
          expect(watchdog.actions()).toEqual([]);

          // The control: once the ticks stop, the same watchdog takes over a window after the last.
          await clock.advance(WINDOW_MS - 1 + READING_MS);
          await clock.turns(10_000, "the takeover's refusal", () => run.attempts() > 9);
          expect(run.attempts()).toBe(10);
          expect(watchdog.actions()).toEqual(["restarted", "registration-failed"]);
          await clock.waitOn("the session's shutdown", run.stop());
        })
      );
    })
  );

  test(
    "after a takeover and its retry, timers that come back run one registration loop, not one per heartbeat armed",
    inRow(async () => {
      await withEnvoyTimings({ heartbeatMs: HEARTBEAT_MS }, () =>
        onPassClock(async (clock) => {
          const watchdog = watchdogRecords();
          const run = await watchdogSession("watchdog-two-restarts", {
            clock,
            session: "ses_watchdog_two_restarts",
            windowMs: WINDOW_MS,
          });
          const start = clock.now();
          const dialled = natsState.connects.length;
          run.refuse(refusedRegistration);
          run.intervals[0]?.();
          await clock.wait(
            "the first heartbeat's refused registration",
            () => run.attempts() === 2
          );
          const firstRetries = [...run.retries];
          expect(firstRetries).toHaveLength(1);

          await clock.advance(start + WINDOW_MS + READING_MS - 1 - clock.now());
          await clock.turns(10_000, "the takeover's refusal", () => run.attempts() > 2);
          expect(run.attempts()).toBe(3);
          await clock.advance(READING_MS);
          await clock.turns(10_000, "the retry's refusal", () => run.attempts() > 3);
          expect(run.attempts()).toBe(4);
          expect(watchdog.actions()).toEqual(["restarted", "registration-failed"]);

          run.accept();
          run.intervals[0]?.();
          for (const retry of firstRetries) await retry();
          await clock.turns(1_000, "a registration a timer of the first heartbeat would send");
          expect(run.attempts()).toBe(4);
          expect(natsState.connects).toHaveLength(dialled);

          for (let round = 1; round <= 3; round += 1) {
            for (let moved = 0; moved < HEARTBEAT_MS; moved += 50) {
              await clock.advance(50);
              await clock.turns(200, "what the clock's step starts");
            }
            run.intervals[0]?.();
            for (const retry of firstRetries) await retry();
            await clock.turns(1_000, "the round's registrations");
            expect(run.attempts()).toBe(4 + round);
          }
          expect(watchdog.actions()).toEqual(["restarted", "registration-failed", "recovered"]);
          expect(watchdog.of("recovered")[0]?.fields.restarts).toBe("1");
          expect(run.intervals).toHaveLength(1);
          expect(natsState.connects).toHaveLength(dialled);
          await clock.waitOn("the session's shutdown", run.stop());
        })
      );
    })
  );

  // The listener refuses the takeover's registration and echoes the bearer and the URL it was
  // sent, user and password included. The RPC session's id carries a run of the bearer, so only the
  // scrub keeps it off the line written straight to standard error.
  test(
    "the watchdog's line goes to standard error in RPC mode alone",
    inRow(async () => {
      const token = fixtureSecret("listener");
      const user = fixtureSecret("user");
      const password = fixtureSecret("pass");
      process.env.ENVOY_TOKEN = token;
      process.env.ENVOY_URL = `http://${user}:${password}@envoy.test`;
      const stderr = rowStderr();
      const watchdog = watchdogRecords();
      const sessions = [
        ["rpc", `ses_${token.slice(-12)}`],
        ["tui", "ses_watchdog_tui"],
      ] as const;
      await withEnvoyTimings({ heartbeatMs: HEARTBEAT_MS }, async () => {
        for (const [mode, session] of sessions) {
          const written = stderr.watchdogLines().length;
          const logged = watchdog.messages().length;
          await onPassClock(async (clock) => {
            const run = await watchdogSession(`watchdog-mode-${mode}`, {
              clock,
              session,
              windowMs: WINDOW_MS,
              stopAfterMs: STOP_AFTER_MS,
              mode,
            });
            const start = clock.now();
            run.refuse(() =>
              Response.json(
                { error: `refused Bearer ${token} from http://${user}:${password}@envoy.test` },
                { status: 401 }
              )
            );
            await clock.advance(start + WINDOW_MS + READING_MS - 1 - clock.now());
            await clock.turns(10_000, "the takeover's refusal", () => run.attempts() > 1);
            await clock.waitOn("the session's shutdown", run.stop());
          });
          const lines = watchdog.messages().slice(logged);
          expect(lines.map((line) => watchdogLine(line)?.action)).toEqual([
            "restarted",
            "registration-failed",
            "stopped",
          ]);
          expect(watchdogLine(lines[1] ?? "")?.fields.reason).toBe("status-401");
          expect(watchdog.of("restarted").at(-1)?.level).toBe("warn");
          expect(stderr.watchdogLines().slice(written)).toEqual(mode === "rpc" ? lines : []);
          for (const text of [...lines, ...stderr.watchdogLines()]) {
            expect(text).not.toContain(token.slice(-12));
            expect(text).not.toContain(user);
            expect(text).not.toContain(password);
          }
        }
      });
    })
  );
});
