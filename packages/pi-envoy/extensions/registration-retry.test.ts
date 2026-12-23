// The rows on the retry a session owes after a registration that reached no listener, because
// the listener's name did not resolve or nothing took the connection, whichever path sent it: the
// heartbeat, a reconnect, a session switch, or a registration while a pass is under way. They
// have a file of their own, beside `heartbeat-registration.test.ts`, which holds the rest of the
// registration a heartbeat sends and stays under 1,000 lines. Their `describe` is "envoy OMP
// extension", the one `envoy.test.ts` uses, so a row's full name is the same in every file. The
// files share one harness (`../test/extension-harness`).
import { describe, expect, spyOn, test } from "bun:test";
import { LISTENER_CALL_ATTEMPTS, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import { settled, until } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  rowProbe,
  sessionContext,
  settle,
  UNRACED_PASS_DEADLINE_MS,
  useExtensionHarness,
  withEnvoyTimings,
} from "../test/extension-harness";
import {
  inRow,
  pushNatsStatus,
  response,
  responseWithRegistration,
  standInFetch,
} from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

/** What Bun's fetch throws for a name that does not resolve (measured on Bun 1.4.4). */
const unresolved = () =>
  Object.assign(new TypeError("getaddrinfo ENOTFOUND envoy.test"), {
    code: "ENOTFOUND",
    syscall: "getaddrinfo",
  });

describe("envoy OMP extension", () => {
  describe("registrations while the listener's name does not resolve", () => {
    // The resolver outage of these rows, on the row's own clock: as long as a whole machine's
    // resolver failed for, and longer than the 20 s a failed tick's one extra call can wait.
    const OUTAGE_MS = 35_000;
    // The longest wait of the backoff a registration that reached no listener is retried on.
    const WITHIN_MS = 15_000;

    interface Sent {
      readonly atMs: number;
      readonly sessionID: string;
      readonly accepted: boolean;
    }

    /** What a row's event can do beside a NATS status (`pushNatsStatus`). */
    interface OutageHost {
      /** Moves the host to session `id`, and answers once the move's pass has ended. */
      readonly switchTo: (id: string) => Promise<unknown>;
    }

    /**
     * One session whose listener's name does not resolve from 0 to `OUTAGE_MS` on a clock the row
     * drives: the host's heartbeat interval, its one-shot timers and `events` run in time order on
     * it, each once what the one before it started has ended. The session starts one interval
     * before its tick at `tickAtMs`. Answers each registration, when it was sent, for which session
     * and whether it was accepted, until one whole interval after the first one accepted once the
     * name resolves again, so a retry still owed after that one shows; and the notes the pane was
     * shown. Every draw is 0, so the waits are the low ends of their ranges.
     */
    async function registrationsThroughOutage(
      query: string,
      tickAtMs: number,
      events: readonly { readonly atMs: number; readonly run: (host: OutageHost) => unknown }[] = []
    ): Promise<{ readonly sent: readonly Sent[]; readonly notifications: readonly string[] }> {
      let now = tickAtMs - SESSION_HEARTBEAT_MS;
      let failedAttempts = 0;
      const sent: Sent[] = [];
      globalThis.fetch = standInFetch(async (input, init) => {
        const registering = new URL(input.toString()).pathname === "/v1/interests/subscribe";
        const sessionID = registering ? String(JSON.parse(String(init?.body)).session_id) : "";
        // Only a registration meets the outage: the rows read when one is sent again, and a pass's
        // other calls, which a resolver outage fails too, would hold the pass in their retry waits
        // on the real clock while the row's clock runs ahead of it.
        if (registering && now >= 0 && now < OUTAGE_MS) {
          // Each registration makes its attempts, and the first of them is the one recorded.
          if (failedAttempts++ % LISTENER_CALL_ATTEMPTS === 0) {
            sent.push({ atMs: now, sessionID, accepted: false });
          }
          throw unresolved();
        }
        if (registering) sent.push({ atMs: now, sessionID, accepted: true });
        return responseWithRegistration(input, init, {});
      });
      const draws = spyOn(Math, "random").mockReturnValue(0);
      try {
        const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
        const fixture = createPi();
        let hostID = `ses_${query.replaceAll("-", "_")}`;
        const notifications: string[] = [];
        const base = sessionContext(hostID);
        // One context throughout, as the host's: its session manager names the session it is on.
        const context: SessionContext = {
          ...base,
          sessionManager: { ...base.sessionManager, getSessionId: () => hostID },
          setInterval: (run, everyMs) => timers.push({ atMs: now + everyMs, run, everyMs }),
          setTimeout: (run, delayMs) => {
            timers.push({ atMs: now + delayMs, run: () => void run() });
          },
          ui: { ...base.ui, notify: (message) => notifications.push(message) },
        };
        const host: OutageHost = {
          switchTo: (id) => {
            hostID = id;
            return Promise.resolve(fixture.handlers.get("session_switch")?.({}, context));
          },
        };
        const timers: { atMs: number; readonly run: () => unknown; readonly everyMs?: number }[] =
          events.map((event) => ({ atMs: event.atMs, run: () => event.run(host) }));
        await envoyExtension(fixture.pi);
        await fixture.handlers.get("session_start")?.({}, context);
        const endsAt = () => {
          const restored = restoredAfter(sent);
          return restored === undefined
            ? OUTAGE_MS + SESSION_HEARTBEAT_MS * 2
            : restored + SESSION_HEARTBEAT_MS;
        };
        for (;;) {
          timers.sort((a, b) => a.atMs - b.atMs);
          const next = timers[0];
          if (next === undefined || next.atMs > endsAt()) break;
          timers.shift();
          now = next.atMs;
          if (next.everyMs !== undefined) timers.push({ ...next, atMs: now + next.everyMs });
          await next.run();
          await settle();
          await until(
            "the registration under way to send its last attempt",
            rowProbe(() => failedAttempts % LISTENER_CALL_ATTEMPTS === 0)
          );
          await settle();
        }
        return { sent: sent.filter((each) => each.atMs >= 0), notifications };
      } finally {
        draws.mockRestore();
      }
    }

    function restoredAfter(sent: readonly Sent[]): number | undefined {
      return sent.find((each) => each.accepted && each.atMs >= OUTAGE_MS)?.atMs;
    }

    /** When each registration after the first one accepted once the name resolves again was
     *  sent: the plain heartbeat's alone, unless a retry was still owed. */
    function sentAfterRestored(sent: readonly Sent[]): number[] {
      const restored = restoredAfter(sent) ?? Number.POSITIVE_INFINITY;
      return sent.filter((each) => each.atMs > restored).map(({ atMs }) => atMs);
    }

    test.each([0, 14_000, 33_000])(
      "a heartbeat %p ms into the outage is followed by a registration accepted within 15 s of the name resolving again, and then by the heartbeat alone",
      (tickAtMs) =>
        inRow(async () => {
          const { sent } = await registrationsThroughOutage(`unreached-tick-${tickAtMs}`, tickAtMs);
          expect(sent[0]).toMatchObject({ atMs: tickAtMs, accepted: false });
          expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
          expect(sentAfterRestored(sent)).toEqual([tickAtMs + SESSION_HEARTBEAT_MS]);
        })()
    );

    test(
      "a session told that a registration reached no listener is told it registers again within 15 s, as the heartbeat says, and never that it waits for every heartbeat",
      inRow(async () => {
        const { notifications } = await registrationsThroughOutage("unreached-notes", 0);
        expect(
          notifications.filter((note) => note.includes("inbound messages are unavailable"))
        ).toEqual([
          expect.stringMatching(
            /; registering again within 15 s until a registration is accepted$/
          ),
        ]);
        expect(notifications.filter((note) => note.includes("registry heartbeat failed"))).toEqual([
          expect.stringMatching(/; retrying within 15 s until a registration is accepted$/),
        ]);
        expect(notifications.filter((note) => note.includes("every heartbeat"))).toEqual([]);
      })
    );

    test(
      "a reconnect's registration that reached no listener is retried within 15 s, not left to the next heartbeat",
      inRow(async () => {
        // The last tick was accepted just before the outage, so the next is 89 s into it.
        const { sent } = await registrationsThroughOutage("unreached-reconnect", -1_000, [
          { atMs: 34_000, run: () => pushNatsStatus("reconnect") },
        ]);
        expect(sent[0]).toMatchObject({ atMs: 34_000, accepted: false });
        expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        expect(sentAfterRestored(sent)).toEqual([89_000]);
      })
    );

    test(
      "a session switch whose registration reached no listener is retried within 15 s, not left to the next heartbeat, and says so",
      inRow(async () => {
        const { sent, notifications } = await registrationsThroughOutage(
          "unreached-switch",
          -1_000,
          [{ atMs: 34_000, run: (host) => host.switchTo("ses_switched") }]
        );
        expect(sent[0]).toEqual({ atMs: 34_000, sessionID: "ses_switched", accepted: false });
        const restored = sent.find((each) => each.accepted && each.atMs >= OUTAGE_MS);
        expect(restored?.sessionID).toBe("ses_switched");
        expect(restored?.atMs).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        expect(sentAfterRestored(sent)).toEqual([89_000]);
        expect(notifications.filter((note) => note.includes("rebind failed"))).toEqual([
          expect.stringMatching(/; retrying within 15 s until a registration is accepted$/),
        ]);
      })
    );

    test(
      "registrations that reach no listener share one retry, whichever path sent them",
      inRow(async () => {
        // The tick fails at 0 and the session owes the retry; the reconnect's registration at 2 s
        // is sent while that retry waits, so it stands for it, and its own failure owes the next.
        // The waits double from 0.5 s to 7.5 s.
        const { sent } = await registrationsThroughOutage("unreached-one-retry", 0, [
          { atMs: 2_000, run: () => pushNatsStatus("reconnect") },
        ]);
        expect(sent.map(({ atMs }) => atMs)).toEqual([
          0, 500, 1_500, 2_000, 4_000, 8_000, 15_500, 23_000, 30_500, 38_000, 90_000,
        ]);
        expect(sent.map(({ accepted }) => accepted).indexOf(true)).toBe(9);
      })
    );

    test(
      "a registration a reconnect has accepted drops the retry the session owed, and the heartbeat alone follows",
      inRow(async () => {
        // The tick at 30 s fails, and its retries until the one due at 37.5 s; the reconnect at
        // 36 s, after the name resolves again, is accepted first.
        const { sent } = await registrationsThroughOutage("unreached-accepted-elsewhere", 30_000, [
          { atMs: 36_000, run: () => pushNatsStatus("reconnect") },
        ]);
        expect(restoredAfter(sent)).toBe(36_000);
        expect(sentAfterRestored(sent)).toEqual([120_000]);
      })
    );

    test(
      "a tool's registration that times out while the heartbeat's extra call is owed leaves that call owed",
      inRow(async () => {
        let timingOut = false;
        let attempted = 0;
        let accepted = 0;
        globalThis.fetch = standInFetch(async (input, init) => {
          if (new URL(input.toString()).pathname === "/v1/interests/subscribe") {
            attempted += 1;
            // The listener under load: the registration's deadline passes with no answer.
            if (timingOut) throw new DOMException("The operation timed out.", "TimeoutError");
            accepted += 1;
          }
          return responseWithRegistration(input, init, {});
        });
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?extra-call-outlasts-tool"
        );
        const fixture = createPi();
        const intervals: (() => void)[] = [];
        const scheduled: (() => void)[] = [];
        const context: SessionContext = {
          ...sessionContext("ses_extra_call"),
          setInterval: (run) => intervals.push(run),
          setTimeout: (run) => {
            scheduled.push(() => void run());
          },
        };
        await envoyExtension(fixture.pi);
        await fixture.handlers.get("session_start")?.({}, context);

        timingOut = true;
        intervals[0]?.();
        await until(
          "the extra call the failed tick owes",
          rowProbe(() => scheduled.length === 1)
        );
        const beforeTool = attempted;
        await fixture.tools
          .find((tool) => tool.name === "envoy_subscribe")
          ?.execute("", { topics: ["notifications.team.deploys"] });
        await until(
          "the tool's registration to time out",
          rowProbe(() => attempted >= beforeTool + LISTENER_CALL_ATTEMPTS)
        );
        await settle();

        timingOut = false;
        const beforeCall = accepted;
        scheduled[0]?.();
        await until(
          "the extra call's registration",
          rowProbe(() => accepted > beforeCall)
        );
      })
    );

    /**
     * One session that holds a role, whose heartbeat's pass registered and is parked in its read
     * of the role, when the listener's name stops resolving and a reconnect's registration
     * reaches no listener. Answers the host's one-shot timers from that registration on, what
     * moves the row on (the pass's read answered, so the pass settles; the name resolving again),
     * and how many registrations the listener has accepted.
     */
    async function retryOwedDuringPass(query: string) {
      const role = "legion-controller";
      const sessionID = `ses_${query.replaceAll("-", "_")}`;
      let parkRoleRead = false;
      const parked = Promise.withResolvers<void>();
      const answered = Promise.withResolvers<void>();
      let resolving = true;
      let accepted = 0;
      let failed = 0;
      globalThis.fetch = standInFetch(async (input, init) => {
        const url = new URL(input.toString());
        if (url.pathname === `/v1/roles/${role}`) {
          if (parkRoleRead) {
            // The pass's read of its role, as a listener that has not answered yet leaves it.
            parkRoleRead = false;
            parked.resolve();
            await answered.promise;
          }
          return response({ role, holder: sessionID, last_seen: 1 });
        }
        if (url.pathname === "/v1/roles/set") {
          return response({
            session_id: sessionID,
            machine_id: "test",
            dir: "/tmp/envoy-omp-test",
            topics: [`notifications.role.${role}`],
          });
        }
        if (url.pathname === "/v1/interests/subscribe") {
          if (!resolving) {
            failed += 1;
            throw unresolved();
          }
          accepted += 1;
        }
        return responseWithRegistration(input, init, {});
      });
      const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
      const fixture = createPi();
      const intervals: (() => void)[] = [];
      const timers: (() => void)[] = [];
      const context: SessionContext = {
        ...sessionContext(sessionID),
        setInterval: (run) => intervals.push(run),
        setTimeout: (run) => {
          timers.push(() => void run());
        },
      };
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      await fixture.tools.find((tool) => tool.name === "envoy_role_set")?.execute("", { role });
      parkRoleRead = true;
      intervals[0]?.();
      await settled("the tick's pass to park in its read of the role", parked.promise);
      resolving = false;
      const owedFrom = timers.length;
      pushNatsStatus("reconnect");
      await until(
        "the reconnect's registration to reach no listener",
        rowProbe(() => failed === LISTENER_CALL_ATTEMPTS)
      );
      await settle();
      return {
        /** The host's one-shot timers set since the reconnect's registration failed. */
        owed: () => timers.slice(owedFrom),
        /** Answers the pass's read of its role, and waits for the pass to settle. */
        settlePass: async () => {
          answered.resolve();
          await settle();
        },
        resolve: () => {
          resolving = true;
        },
        accepted: () => accepted,
      };
    }

    test(
      "a retry a reconnect's registration owes while a pass is under way is not dropped when that pass settles",
      inRow(() =>
        withEnvoyTimings({ passDeadlineMs: UNRACED_PASS_DEADLINE_MS }, async () => {
          const session = await retryOwedDuringPass("unreached-pass-settles");
          try {
            expect(session.owed()).toHaveLength(1);
            await session.settlePass();
            session.resolve();
            const before = session.accepted();
            session.owed()[0]?.();
            await until(
              "the retry's registration",
              rowProbe(() => session.accepted() > before)
            );
          } finally {
            await session.settlePass();
          }
        })
      )
    );

    test(
      "a retry that comes while a pass is under way sends no registration, so it stays owed and registers once the pass settles",
      inRow(() =>
        withEnvoyTimings({ passDeadlineMs: UNRACED_PASS_DEADLINE_MS }, async () => {
          const session = await retryOwedDuringPass("unreached-during-pass");
          try {
            expect(session.owed()).toHaveLength(1);
            // The retry comes while the pass holds the queue: its tick sends nothing.
            session.owed()[0]?.();
            await settle();
            await session.settlePass();
            session.resolve();
            const before = session.accepted();
            for (const run of session.owed().slice(1)) run();
            await until(
              "the retry's registration",
              rowProbe(() => session.accepted() > before)
            );
          } finally {
            await session.settlePass();
          }
        })
      )
    );
  });
});
