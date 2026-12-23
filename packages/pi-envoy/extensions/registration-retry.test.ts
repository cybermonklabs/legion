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

const unresolved = () =>
  Object.assign(new TypeError("getaddrinfo ENOTFOUND envoy.test"), {
    code: "ENOTFOUND",
    syscall: "getaddrinfo",
  });

describe("envoy OMP extension", () => {
  describe("registrations while the listener's name does not resolve", () => {
    const OUTAGE_MS = 35_000;
    const WITHIN_MS = 15_000;

    interface Sent {
      readonly atMs: number;
      readonly sessionID: string;
      readonly accepted: boolean;
    }

    interface OutageHost {
      readonly switchTo: (id: string) => Promise<unknown>;
    }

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
        if (registering && now >= 0 && now < OUTAGE_MS) {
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
        const { sent } = await registrationsThroughOutage("unreached-one-retry", 0, [
          { atMs: 2_000, run: () => pushNatsStatus("reconnect") },
        ]);
        const restored = restoredAfter(sent) ?? Number.POSITIVE_INFINITY;
        expect(restored).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        const retries = sent
          .filter((each) => each.atMs !== 2_000 && each.atMs <= restored)
          .map(({ atMs }) => atMs);
        const gaps = retries.slice(1).map((atMs, index) => atMs - (retries[index] ?? 0));
        expect(gaps.every((gap, index) => gap > 0 && gap >= (gaps[index - 1] ?? 0))).toBe(true);
        expect(Math.max(...gaps)).toBeLessThanOrEqual(WITHIN_MS);
        expect(sentAfterRestored(sent)).toEqual([SESSION_HEARTBEAT_MS]);
      })
    );

    test(
      "a session whose first registration at its start reaches no listener keeps one retry schedule, which ends once a registration is accepted",
      inRow(async () => {
        const { sent } = await registrationsThroughOutage(
          "unreached-at-start",
          SESSION_HEARTBEAT_MS
        );
        expect(sent[0]).toMatchObject({ atMs: 0, accepted: false });
        expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        expect(sentAfterRestored(sent)).toEqual([SESSION_HEARTBEAT_MS]);
      })
    );

    test(
      "a registration a reconnect has accepted drops the retry the session owed, and the heartbeat alone follows",
      inRow(async () => {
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

    async function answeredListener(query: string, firstID: string) {
      type Answer = "accept" | "unreached" | "unavailable";
      const listener = {
        answer: (_sessionID: string): Answer | "hold" => "accept",
        held: [] as ((answer: Answer) => void)[],
        accepted: [] as string[],
        attempts: 0,
      };
      globalThis.fetch = standInFetch(async (input, init) => {
        if (new URL(input.toString()).pathname !== "/v1/interests/subscribe") {
          return responseWithRegistration(input, init, {});
        }
        listener.attempts += 1;
        const sessionID = String(JSON.parse(String(init?.body)).session_id);
        let answer = listener.answer(sessionID);
        if (answer === "hold") {
          const answered = Promise.withResolvers<Answer>();
          listener.held.push(answered.resolve);
          answer = await answered.promise;
        }
        if (answer === "unreached") throw unresolved();
        if (answer === "unavailable") {
          return Response.json({ error: "listener overloaded" }, { status: 503 });
        }
        listener.accepted.push(sessionID);
        return responseWithRegistration(input, init, {});
      });
      const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
      const fixture = createPi();
      let hostID = firstID;
      const timers: (() => void)[] = [];
      const notes: string[] = [];
      const base = sessionContext(firstID);
      const context: SessionContext = {
        ...base,
        sessionManager: { ...base.sessionManager, getSessionId: () => hostID },
        setInterval: () => undefined,
        setTimeout: (run) => {
          timers.push(() => void run());
        },
        ui: { ...base.ui, notify: (message) => notes.push(message) },
      };
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      return {
        listener,
        timers,
        notes,
        fixture,
        switchTo: (id: string) => {
          hostID = id;
          return Promise.resolve(fixture.handlers.get("session_switch")?.({}, context));
        },
      };
    }

    test(
      "a registration of the session the host left, accepted after the new session's reached no listener, neither drops the new session's retry nor tells it inbound is back",
      inRow(async () => {
        const session = await answeredListener("switch-race", "ses_race_a");
        const { listener } = session;
        listener.answer = (id) => (id === "ses_race_a" ? "hold" : "unreached");
        const subscribing = session.fixture.tools
          .find((tool) => tool.name === "envoy_subscribe")
          ?.execute("", { topics: ["notifications.team.deploys"] });
        await until(
          "A's registration held",
          rowProbe(() => listener.held.length === 1)
        );
        const owedBefore = session.timers.length;
        const switching = session.switchTo("ses_race_b");
        await until(
          "the retry B's registration owes",
          rowProbe(() => session.timers.length > owedBefore)
        );
        listener.held[0]?.("accept");
        await subscribing;
        await switching;
        await settle();
        expect(listener.accepted).not.toContain("ses_race_b");
        expect(session.notes.filter((note) => note.includes("inbound messages are back"))).toEqual(
          []
        );

        listener.answer = () => "accept";
        session.timers.at(-1)?.();
        await until(
          "B's retry to register B",
          rowProbe(() => listener.accepted.includes("ses_race_b"))
        );
      })
    );

    test(
      "a retry queued behind a pass whose registration's 503 took its place sends nothing",
      inRow(async () => {
        const session = await answeredListener("queued-retry", "ses_queued_a");
        const { listener } = session;
        listener.answer = () => "hold";
        const switching = session.switchTo("ses_queued_b");
        await until(
          "B's registration held",
          rowProbe(() => listener.held.length === 1)
        );
        listener.answer = () => "unreached";
        const owedBefore = session.timers.length;
        pushNatsStatus("reconnect");
        await until(
          "the retry the reconnect's registration owes",
          rowProbe(() => session.timers.length > owedBefore)
        );
        session.timers.at(-1)?.();
        await settle();

        listener.answer = () => "unavailable";
        const attemptsBefore = listener.attempts;
        const timersBefore = session.timers.length;
        listener.held[0]?.("unavailable");
        await switching;
        for (let turn = 0; turn < 4; turn += 1) await settle();
        expect(listener.attempts - attemptsBefore).toBe(LISTENER_CALL_ATTEMPTS - 1);
        expect(session.timers.length).toBe(timersBefore + 1);
      })
    );

    test(
      "a role move's registration of the role's topics that reaches no listener inside a heartbeat pass is retried once that pass has settled",
      inRow(async () => {
        const alerts = "notifications.slack.*.C0ALERTS.message";
        const role = "legion-controller";
        const sessionID = "ses_role_topics_retry";
        const previous = process.env.ENVOY_ROLE_TOPICS;
        process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ [role]: [alerts] });
        try {
          let claims = 0;
          let failTopics = true;
          const carried: boolean[] = [];
          globalThis.fetch = standInFetch(async (input, init) => {
            const url = new URL(input.toString());
            const body = init?.body === undefined ? undefined : JSON.parse(String(init.body));
            if (url.pathname === `/v1/roles/${role}`) {
              return response({ role, holder: "ses_other_holder", last_seen: Date.now() });
            }
            if (url.pathname === "/v1/roles/set") {
              claims += 1;
              if (claims === 1) {
                return Response.json(
                  { error: `role ${role} is held by ${sessionID}`, role, holder: sessionID },
                  { status: 409 }
                );
              }
              return response({
                session_id: sessionID,
                machine_id: "test",
                dir: "/tmp",
                topics: [`notifications.role.${role}`],
              });
            }
            if (url.pathname === "/v1/interests/subscribe") {
              const topics: string[] = Array.isArray(body?.topics) ? body.topics : [];
              if (topics.includes(alerts) && failTopics) throw unresolved();
              carried.push(topics.includes(alerts));
            }
            return responseWithRegistration(input, init, {});
          });
          const { default: envoyExtension }: EnvoyModule = await import(
            "./envoy.ts?role-topics-retry"
          );
          const fixture = createPi();
          const intervals: (() => void)[] = [];
          const timers: (() => void)[] = [];
          const base = sessionContext(sessionID);
          const context: SessionContext = {
            ...base,
            sessionManager: {
              ...base.sessionManager,
              getBranch: () => [{ type: "custom", customType: "envoy-role-claim", data: { role } }],
            },
            setInterval: (run) => intervals.push(run),
            setTimeout: (run) => {
              timers.push(() => void run());
            },
          };
          await envoyExtension(fixture.pi);
          await fixture.handlers.get("session_start")?.({}, context);
          expect(claims).toBe(1);

          intervals[0]?.();
          await until(
            "the pass's claim",
            rowProbe(() => claims === 2)
          );
          await until(
            "the retry the topics' registration owes",
            rowProbe(() => timers.length > 0)
          );
          for (let turn = 0; turn < 4; turn += 1) await settle();

          failTopics = false;
          for (const run of timers.splice(0)) run();
          await until(
            "the retry's registration carrying the role's topics",
            rowProbe(() => carried.includes(true))
          );
          await fixture.handlers.get("session_shutdown")?.({}, context);
        } finally {
          if (previous === undefined) delete process.env.ENVOY_ROLE_TOPICS;
          else process.env.ENVOY_ROLE_TOPICS = previous;
        }
      })
    );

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
        owed: () => timers.slice(owedFrom),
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
