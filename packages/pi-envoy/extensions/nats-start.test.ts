import { describe, expect, setSystemTime, spyOn, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { natsFailureReason } from "@legion/envoy-client/errors";
import { INBOUND_FIRST_OPEN_BOUND_MS } from "@legion/envoy-client/inbound-outage";
import { NATS_DIAL_PLAN } from "@legion/envoy-client/nats-connection";
import { NATS_OUTAGE_TOLD_EVERY_MS } from "@legion/envoy-client/nats-outage";
import { HANDLED_ATTEMPT_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { until } from "@legion/test-fixtures/wait";
import { type ConnectionOptions, errors, nkeys } from "@nats-io/nats-core";
import type { connect as realConnect } from "@nats-io/transport-node";
import { version as packageVersion } from "../package.json" with { type: "json" };
import { MESSAGE_TAKEN_ENTRY } from "../src/untaken-messages";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  forwardedRoleEnvelope,
  onPassClock,
  type PassClock,
  plainIntervals,
  rowLogSink,
  rowProbe,
  rowSessionShutdown,
  sessionContext,
  setNatsConnectForTests,
  settle,
  topLevelSession,
  useExtensionHarness,
  withEnvoyTimings,
  withPacedReads,
} from "../test/extension-harness";
import {
  inRow,
  natsStandIn,
  natsState,
  pushNatsStatus,
  responseWithRegistration,
  rowCheck,
  standInFetch,
  stillOn,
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
  // If this test fails because it is brittle, delete it.
  test(
    "retries NATS in the background when the initial connection fails",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, {})
      );
      natsState.failConnects = 1;
      const notifications: string[] = [];
      const warnings: string[] = [];
      const infos: string[] = [];
      const intervals: { callback: () => void; intervalMs: number }[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
        if (entry.level === "info") infos.push(entry.message);
      });
      const context: SessionContext = {
        cwd: "/tmp/envoy-omp-test",
        hasUI: false,
        setTimeout: () => undefined,
        sessionManager: { ...topLevelSession, getSessionId: () => "ses_retry" },
        setInterval: (callback, intervalMs) => intervals.push({ callback, intervalMs }),
        ui: {
          ...sessionContext().ui,
          notify: (message) => notifications.push(message),
        },
      };
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?retry");
      const fixture = createPi();

      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);

      expect(warnings.some((message) => message.includes("retrying in the background"))).toBe(true);
      expect(
        notifications.some((message) => message.includes("inbound messages are unavailable"))
      ).toBe(false);
      expect(
        warnings.some((message) =>
          message.includes("because its relay subject could not be opened: connection refused")
        )
      ).toBe(true);
      expect(natsState.subscriptions.has("notifications.envoy.deliver.ses_retry")).toBe(false);
      const retry = intervals.at(-1);
      if (retry === undefined) throw new Error("retry interval was not registered");

      retry.callback();
      await until(
        "the retry's connection to open the relay subject and register the session",
        rowProbe(
          () =>
            natsState.subscriptions.has("notifications.envoy.deliver.ses_retry") &&
            infos.some((message) => message.includes("this session is registered"))
        )
      );
      stopSink();
      expect(notifications.filter((message) => message.includes("inbound messages are"))).toEqual(
        []
      );
      const connectionsAfterRecovery = natsState.connectedNames.length;

      retry.callback();
      await settle();

      expect(natsState.connectedNames.length).toBe(connectionsAfterRecovery);
    })
  );

  test(
    "a NATS connection that is gone is told in the log alone, and a session that ends in the gap tells no more",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, {})
      );
      const notices: string[] = [];
      const lines: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.message.includes("NATS connection")) lines.push(entry.message);
      });
      const session = "ses_nats_gone";
      const context: SessionContext = {
        ...sessionContext(session),
        ui: { ...sessionContext(session).ui, notify: (message) => notices.push(message) },
      };
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?nats-gone");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const shutdown = rowSessionShutdown(fixture, context);
      try {
        await onPassClock(async (clock) => {
          await clock.run("the start", fixture.handlers.get("session_start")?.({}, context));
          const shown = fixture.deliveries.length;
          pushNatsStatus("disconnect");
          await clock.turns(5, "the loss to be seen");
          await clock.advance(59_000);
          expect(lines).toEqual([]);
          await clock.advance(1_000);
          const gone = `envoy: the session ${session} has had no NATS connection for `;
          expect(lines).toEqual([expect.stringContaining(gone)]);
          await clock.advance(600_000);
          expect(lines).toEqual([expect.stringContaining(gone), expect.stringContaining(gone)]);
          pushNatsStatus("reconnect");
          await clock.hold("the line of the end", () => lines.length === 3);
          expect(lines[2]).toContain(`envoy: the session ${session} has a NATS connection again`);
          expect(fixture.deliveries.slice(shown)).toEqual([]);
          expect(notices).toEqual([]);
          pushNatsStatus("disconnect");
          await clock.turns(5, "the second loss to be seen");
          await clock.advance(59_500);
          natsState.drainHangs = true;
          const arms = spyOn(globalThis, "setTimeout");
          try {
            const ending = shutdown();
            await clock.advance(1_000);
            await clock.run("the shutdown", ending);
            await clock.advance(3_600_000);
            expect(arms.mock.calls.map(([, ms]) => ms)).not.toContain(NATS_OUTAGE_TOLD_EVERY_MS);
          } finally {
            arms.mockRestore();
          }
          expect(lines).toHaveLength(3);
        });
      } finally {
        stopSink();
      }
    })
  );

  test(
    "a NATS failure notice never names an address the log would not",
    inRow(async () => {
      const seed = new TextDecoder().decode(nkeys.createUser().getSeed());
      process.env.ENVOY_NATS_URL = seed;
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, {})
      );
      natsState.failConnects = 1;
      natsState.failError = () =>
        Object.assign(new Error(`getaddrinfo EAI_AGAIN ${seed.toLowerCase()}`), {
          name: "DNSException",
          code: "EAI_AGAIN",
          syscall: "getaddrinfo",
        });
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });
      const context: SessionContext = {
        ...sessionContext("ses_seed_notice"),
        ui: {
          ...sessionContext().ui,
          notify: () => {},
        },
      };
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?seed-notice");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      expect(
        warnings.some((message) =>
          message.includes(
            "because its relay subject could not be opened: getaddrinfo EAI_AGAIN); retrying in the background"
          )
        )
      ).toBe(true);
      expect(warnings.join("\n").toLowerCase()).not.toContain(seed.toLowerCase());
      stopSink();
    })
  );

  test(
    "a first NATS dial that fails once is dialed again, and the session_start pass registers with its relay",
    inRow(async () => {
      let answered = 0;
      globalThis.fetch = standInFetch(async (input, init) => {
        const response = await responseWithRegistration(input, init, {});
        if (new URL(input.toString()).pathname === "/v1/interests/subscribe") answered += 1;
        return response;
      });
      natsState.failConnects = 1;
      natsState.failError = () => new errors.AuthorizationError("Authentication Timeout");
      setNatsConnectForTests(natsStandIn, {
        firstDelayMs: 5,
        maxDelayMs: 5,
        budgetMs: 5_000,
      });
      try {
        const notifications: string[] = [];
        const context: SessionContext = {
          ...sessionContext("ses_redial"),
          ui: {
            ...sessionContext().ui,
            notify: (message) => notifications.push(message),
          },
        };
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?redial-first-dial"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        await onPassClock(async (clock) => {
          let startEnded = false;
          const start = Promise.resolve(fixture.handlers.get("session_start")?.({}, context));
          start.then(
            () => {
              startEnded = true;
            },
            () => {
              startEnded = true;
            }
          );
          await clock.steppingUntil(
            "the start, and the listener's answer to its pass's registration with its relay",
            () =>
              startEnded &&
              natsState.subscriptions.has("notifications.envoy.deliver.ses_redial") &&
              answered > 0,
            1_000,
            5
          );
          await start;
        });

        expect(natsState.failConnects).toBe(0);
        expect(natsState.subscriptions.has("notifications.envoy.deliver.ses_redial")).toBe(true);
        expect(
          notifications.filter((message) => message.includes("inbound messages are unavailable"))
        ).toEqual([]);
        expect(notifications.filter((message) => message.includes("not registered"))).toEqual([]);
      } finally {
        setNatsConnectForTests(natsStandIn);
      }
    })
  );

  test(
    "a session resumed in a new pod, whose first dial the hub closes, is dialed again and registers with its relay in its session_start pass",
    inRow(async () => {
      const registrations: { readonly consumer: boolean }[] = [];
      let answered = 0;
      globalThis.fetch = standInFetch(async (input, init) => {
        const url = new URL(input.toString());
        if (url.pathname === "/v1/interests/subscribe") {
          const body = JSON.parse(init?.body?.toString() ?? "{}") as {
            readonly delivery?: { readonly consumer?: boolean };
          };
          registrations.push({ consumer: body.delivery?.consumer === true });
        }
        const response = await responseWithRegistration(input, init, {});
        if (url.pathname === "/v1/interests/subscribe") answered += 1;
        return response;
      });
      natsState.failConnects = 1;
      natsState.failError = () => new errors.AuthorizationError("Authentication Timeout");
      setNatsConnectForTests(natsStandIn, {
        firstDelayMs: 5,
        maxDelayMs: 5,
        budgetMs: 5_000,
      });
      try {
        const notifications: string[] = [];
        const earlier = [
          {
            type: "message",
            message: { role: "user", content: "the task", timestamp: 1 },
          },
          {
            type: "message",
            message: {
              role: "assistant",
              content: "working on it",
              timestamp: 2,
            },
          },
        ];
        const context: SessionContext = {
          ...sessionContext("ses_woken"),
          sessionManager: {
            ...topLevelSession,
            getSessionId: () => "ses_woken",
            getBranch: () => earlier,
            getEntries: () => [...earlier, ...fixture.lines],
          },
          ui: {
            ...sessionContext().ui,
            notify: (message) => notifications.push(message),
          },
        };
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?redial-resumed-start"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        await onPassClock(async (clock) => {
          let startEnded = false;
          const start = Promise.resolve(fixture.handlers.get("session_start")?.({}, context));
          start.then(
            () => {
              startEnded = true;
            },
            () => {
              startEnded = true;
            }
          );
          await clock.steppingUntil(
            "the start, and the listener's answer to its pass's registration with its relay",
            () =>
              startEnded &&
              natsState.subscriptions.has("notifications.envoy.deliver.ses_woken") &&
              answered > 0,
            1_000,
            5
          );
          await start;
        });

        expect(natsState.failConnects).toBe(0);
        expect(natsState.subscriptions.has("notifications.envoy.deliver.ses_woken")).toBe(true);
        expect(registrations.length).toBeGreaterThan(0);
        expect(registrations.every((one) => one.consumer)).toBe(true);
        expect(
          notifications.filter((message) => message.includes("inbound messages are unavailable"))
        ).toEqual([]);
        expect(notifications.filter((message) => message.includes("not registered"))).toEqual([]);
      } finally {
        setNatsConnectForTests(natsStandIn);
      }
    })
  );

  test(
    "a start whose first NATS dial is refused logs the cause once for the operator and the user receives nothing during that episode",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, {})
      );
      natsState.failConnects = 99;
      setNatsConnectForTests(natsStandIn, {
        firstDelayMs: 250,
        maxDelayMs: 4_000,
        budgetMs: 5_000,
      });
      const notifications: string[] = [];
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });
      try {
        const context: SessionContext = {
          ...sessionContext("ses_start_refused"),
          ui: { ...sessionContext().ui, notify: (message) => notifications.push(message) },
        };
        const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?start-refused");
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const notRegistered = () =>
          warnings.filter((message) => message.includes("this session is not registered"));
        await onPassClock(async (clock) => {
          await clock.run("the start", fixture.handlers.get("session_start")?.({}, context));
          expect(natsState.failConnects).toBe(98);
          expect(notifications.filter((m) => m.includes("not registered"))).toEqual([]);
          expect(notRegistered()).toEqual([]);
          await clock.steppingUntil(
            "the operator log naming the refused registration",
            () => notRegistered().length > 0,
            10_000,
            250
          );
        });
        expect(natsState.failConnects).toBeLessThan(97);
        expect(notRegistered()).toHaveLength(1);
        expect(notRegistered()[0]).toContain(
          "because its relay subject could not be opened: connection refused"
        );
        expect(notifications.filter((m) => m.includes("not registered"))).toEqual([]);
        expect(notifications.filter((m) => m.includes("inbound messages are unavailable"))).toEqual(
          []
        );
      } finally {
        stopSink();
        setNatsConnectForTests(natsStandIn);
      }
    })
  );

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
    "a start whose first NATS dial opens waits for its pass, though another dial of the session is dialed again meanwhile",
    inRow(async () => {
      process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
      const answer = Promise.withResolvers<void>();
      let registrations = 0;
      globalThis.fetch = standInFetch(async (input, init) => {
        if (new URL(input.toString()).pathname === "/v1/interests/subscribe") {
          registrations += 1;
          await answer.promise;
        }
        return responseWithRegistration(input, init, {});
      });
      setNatsConnectForTests(natsStandIn, {
        firstDelayMs: 250,
        maxDelayMs: 4_000,
        budgetMs: 5_000,
      });
      try {
        const context = sessionContext("ses_other_redial");
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?start-other-redial"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        await onPassClock(async (clock) => {
          let startEnded = false;
          const start = Promise.resolve(
            fixture.handlers.get("session_start")?.({}, context)
          ).finally(() => {
            startEnded = true;
          });
          await clock.steppingUntil("the start's registration", () => registrations > 0, 1_000, 10);
          natsState.failConnects = 99;
          await natsState.connections[0]?.close();
          natsState.controls.get(deliverSubject("ses_other_redial"))?.end();
          await clock.steppingUntil(
            "the relay's own dial to be dialed again",
            () => natsState.failConnects <= 97,
            2_000,
            10
          );
          expect(startEnded).toBe(false);
          natsState.failConnects = 0;
          answer.resolve();
          await clock.stepping("the start", start, 5_000, 10);
        });
      } finally {
        answer.resolve();
        setNatsConnectForTests(natsStandIn);
      }
    })
  );

  test(
    "a session left while its start's pass dials again gets no notice from that pass, and neither does the session it moved to",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, {})
      );
      natsState.failConnects = 99;
      setNatsConnectForTests(natsStandIn, {
        firstDelayMs: 250,
        maxDelayMs: 4_000,
        budgetMs: 5_000,
      });
      try {
        const notifications: string[] = [];
        const leftIntervals: (() => void)[] = [];
        const ui = {
          ...sessionContext().ui,
          notify: (message: string) => notifications.push(message),
        };
        const left: SessionContext = {
          ...sessionContext("ses_left_redialing"),
          setInterval: (callback) => leftIntervals.push(callback),
          ui,
        };
        const moved: SessionContext = { ...sessionContext("ses_moved_to"), ui };
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?start-left-redialing"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        await onPassClock(async (clock) => {
          await clock.run("the start", fixture.handlers.get("session_start")?.({}, left));
          natsState.failConnects = 0;
          await clock.stepping(
            "the move",
            fixture.handlers.get("session_switch")?.({ reason: "resume" }, moved),
            10_000,
            10
          );
          await clock.steppingUntil(
            "the relay of the session moved to",
            () => natsState.subscriptions.has(deliverSubject("ses_moved_to")),
            1_000,
            10
          );
          await clock.turns(100, "the end of the left start's pass");
          for (const tick of leftIntervals) tick();
          await clock.turns(100, "the left start's retries");
        });
        expect(
          notifications.filter((message) => message.includes("this session is registered"))
        ).toEqual([]);
        expect(
          notifications.filter((message) => message.includes("this session is not registered"))
        ).toEqual([]);
      } finally {
        setNatsConnectForTests(natsStandIn);
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a session told it receives nothing is told once it receives again, in every part of the notice",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, {})
      );
      natsState.failConnects = 99;
      const infos: string[] = [];
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "info") infos.push(entry.message);
        if (entry.level === "warn") warnings.push(entry.message);
      });
      try {
        const notifications: string[] = [];
        const intervals: (() => void)[] = [];
        const context: SessionContext = {
          ...sessionContext("ses_restored"),
          setInterval: (callback) => intervals.push(callback),
          ui: {
            ...sessionContext().ui,
            notify: (message) => notifications.push(message),
          },
        };
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?inbound-restored"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        await fixture.handlers.get("session_start")?.({}, context);
        const transcript = () =>
          fixture.entries
            .map((entry) => ("data" in entry ? entry.data : undefined))
            .map((data) =>
              typeof data === "object" &&
              data !== null &&
              "content" in data &&
              typeof data.content === "string"
                ? data.content
                : ""
            );
        expect(
          transcript().filter((content) => content.includes("Envoy inbound restored"))
        ).toEqual([]);

        setSystemTime(new Date(Date.now() + INBOUND_FIRST_OPEN_BOUND_MS + 1_000));
        await until(
          "the outage notice",
          rowProbe(() => {
            for (const tick of [...intervals, ...plainIntervals()]) tick();
            return warnings.some((m) => m.includes("this session receives nothing"));
          })
        );

        natsState.failConnects = 0;
        await until(
          "the restored notice",
          rowProbe(() => {
            for (const tick of [...intervals, ...plainIntervals()]) tick();
            return infos.some((m) => m.includes("this session receives again"));
          })
        );
        expect(infos.filter((m) => m.includes("this session receives again"))).toHaveLength(1);
        expect(
          transcript().filter((content) => content.includes("Envoy inbound restored"))
        ).toHaveLength(0);
      } finally {
        setSystemTime();
        stopSink();
      }
    })
  );

  test(
    "a relay lost after the start names its failure in the refused registration, and the next heartbeat opens it again and says so once",
    inRow(async () => {
      process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const id = "ses_relay_lost";
      const relay = deliverSubject(id);
      const control = `agentstream.${id}.control`;
      const reason = "because its relay subject could not be opened: connection refused";
      const warnings: string[] = [];
      const infos: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
        if (entry.level === "info") infos.push(entry.message);
      });
      await withEnvoyTimings({ heartbeatMs: 45_000 }, async () => {
        const notifications: string[] = [];
        const intervals: {
          readonly callback: () => void;
          readonly intervalMs: number;
        }[] = [];
        const context: SessionContext = {
          ...sessionContext(id),
          setInterval: (callback, intervalMs) => intervals.push({ callback, intervalMs }),
          ui: {
            ...sessionContext().ui,
            notify: (message) => notifications.push(message),
          },
        };
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?relay-lost-mid-session"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const stop = rowSessionShutdown(fixture, context);
        const heartbeat = () => {
          for (const { callback, intervalMs } of intervals) if (intervalMs === 45_000) callback();
          for (const beat of plainIntervals()) beat();
        };
        const transcript = () =>
          fixture.entries
            .map((entry) => ("data" in entry ? entry.data : undefined))
            .map((data) =>
              typeof data === "object" &&
              data !== null &&
              "content" in data &&
              typeof data.content === "string"
                ? data.content
                : ""
            );
        try {
          await fixture.handlers.get("session_start")?.({}, context);
          expect(natsState.controls.get(relay)?.active()).toBe(true);
          expect(natsState.controls.get(control)?.active()).toBe(true);
          expect(natsState.connectedNames).toHaveLength(1);

          await onPassClock(async (clock) => {
            natsState.failConnects = 99;
            await natsState.connections[0]?.close();
            natsState.controls.get(relay)?.end();
            natsState.controls.get(control)?.end();
            await stepUntil(clock, () => natsState.failConnects < 99, "the relay did not redial");
            await settle();

            const told = () => ({
              logged: warnings.filter((m) => m.includes("this session receives nothing")),
            });
            const shown = () =>
              notifications.filter((m) => m.includes("inbound messages are unavailable"));
            const subscribe = fixture.tools.find((tool) => tool.name === "envoy_subscribe");
            if (subscribe === undefined) throw new Error("envoy_subscribe was not registered");
            const followed = await clock.run(
              "the follow",
              subscribe.execute("", { topics: ["team.relay-lost"] })
            );
            expect(String(followed.details.registration_error)).toContain(reason);
            for (const part of Object.values(told())) {
              expect(part).toHaveLength(1);
              expect(part[0]).toContain(reason);
            }
            expect(shown()).toHaveLength(0);

            const beforeHeartbeat = natsState.failConnects;
            heartbeat();
            await clock.hold(
              "the heartbeat's dial and its failure",
              () =>
                natsState.failConnects < beforeHeartbeat &&
                warnings.some((m) => m.includes("registry heartbeat failed"))
            );
            await settle();
            for (const part of Object.values(told())) expect(part).toHaveLength(1);
            expect(
              transcript().filter((content) => content.includes("Envoy inbound restored"))
            ).toEqual([]);

            natsState.failConnects = 0;
            heartbeat();
            await clock.hold("the restored notice", () =>
              infos.some((m) => m.includes("this session receives again"))
            );
            await settle();
            expect(natsState.connectedNames).toHaveLength(2);
            expect(natsState.controls.get(relay)?.active()).toBe(true);
            expect(natsState.controls.get(control)?.active()).toBe(true);
            expect(infos.filter((m) => m.includes("this session receives again"))).toHaveLength(1);
            expect(
              transcript().filter((content) => content.includes("Envoy inbound restored"))
            ).toHaveLength(0);

            natsState.controls
              .get(`notifications.agent.${id}`)
              ?.push(
                forwardedRoleEnvelope("legion-controller", "after the relay came back", "back")
              );
            await clock.hold("the message relayed on the new connection", () =>
              fixture.messages.some((m) => m.includes("after the relay came back"))
            );
          });
        } finally {
          stopSink();
          await stop();
        }
      });
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a live view control subject whose own resubscribe failed is opened again by the next heartbeat",
    inRow(async () => {
      process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const id = "ses_control_lost";
      const control = `agentstream.${id}.control`;
      await withEnvoyTimings({ heartbeatMs: 45_000 }, async () => {
        const intervals: {
          readonly callback: () => void;
          readonly intervalMs: number;
        }[] = [];
        const context: SessionContext = {
          ...sessionContext(id),
          setInterval: (callback, intervalMs) => intervals.push({ callback, intervalMs }),
        };
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?control-lost-mid-session"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const stop = rowSessionShutdown(fixture, context);
        try {
          await fixture.handlers.get("session_start")?.({}, context);
          const first = natsState.controls.get(control);
          expect(first?.active()).toBe(true);

          natsState.failSubscribes = 1;
          first?.end();
          await until(
            "the control subject's own resubscribe",
            rowProbe(() => natsState.failSubscribes === 0)
          );
          await settle();
          expect(natsState.controls.get(control)).toBe(first);

          for (const { callback, intervalMs } of intervals) if (intervalMs === 45_000) callback();
          for (const beat of plainIntervals()) beat();
          await until(
            "the heartbeat's open of the control subject",
            rowProbe(() => natsState.controls.get(control) !== first)
          );
          expect(natsState.controls.get(control)?.active()).toBe(true);
          expect(natsState.connectedNames).toHaveLength(1);
        } finally {
          await stop();
        }
      });
    })
  );

  async function relayLossSession(id: string, query: string) {
    const ownRow = rowCheck();
    const warnings: string[] = [];
    const infos: string[] = [];
    const stopSink = rowLogSink((entry) => {
      if (entry.level === "warn") warnings.push(entry.message);
      if (entry.level === "info") infos.push(entry.message);
    });
    const notifications: string[] = [];
    const intervals: {
      readonly callback: () => void;
      readonly intervalMs: number;
    }[] = [];
    const context: SessionContext = {
      ...sessionContext(id),
      setInterval: (callback, intervalMs) => intervals.push({ callback, intervalMs }),
      ui: {
        ...sessionContext().ui,
        notify: (message) => notifications.push(message),
      },
    };
    const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
    const fixture = createPi();
    await envoyExtension(fixture.pi);
    const shutdown = rowSessionShutdown(fixture, context);
    await fixture.handlers.get("session_start")?.({}, context);
    const written = (word: string) =>
      fixture.entries
        .map((entry) => ("data" in entry ? entry.data : undefined))
        .map((data) =>
          typeof data === "object" &&
          data !== null &&
          "content" in data &&
          typeof data.content === "string"
            ? data.content
            : ""
        )
        .filter((content) => content.includes(word));
    return {
      fixture,
      outage: () => ({
        logged: warnings.filter((m) => m.includes("this session receives nothing")),
      }),
      restored: () => ({
        logged: infos.filter((m) => m.includes("this session receives again")),
      }),
      heartbeat: () => {
        stillOn(ownRow, "ticking the relay-loss session's heartbeat");
        for (const { callback, intervalMs } of intervals) if (intervalMs === 45_000) callback();
        for (const beat of plainIntervals()) beat();
      },
      follow: async (topic: string) => {
        stillOn(ownRow, `following ${topic}`);
        const subscribe = fixture.tools.find((tool) => tool.name === "envoy_subscribe");
        if (subscribe === undefined) throw new Error("envoy_subscribe was not registered");
        return String(
          (await subscribe.execute("", { topics: [topic] })).details.registration_error
        );
      },
      stop: async () => {
        stopSink();
        await shutdown();
        expect(written("Envoy inbound unavailable")).toEqual([]);
        expect(written("Envoy inbound restored")).toEqual([]);
        expect(
          notifications.filter((text) => /inbound messages are (unavailable|back)/.test(text))
        ).toEqual([]);
      },
    };
  }

  async function stepUntil(clock: PassClock, done: () => boolean, failure: string): Promise<void> {
    for (let step = 0; step < 100 && !done(); step += 1) await clock.advance(10);
    if (!done()) throw new Error(`${failure} within 1 s of the test's clock`);
  }

  async function redialParked(clock: PassClock): Promise<void> {
    await stepUntil(clock, () => natsState.connectedNames.length >= 2, "no redial began");
  }

  test(
    "a registration sent right after the connection closed names the close",
    inRow(async () => {
      const ownRow = rowCheck();
      process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const id = "ses_relay_closed";
      await withEnvoyTimings({ heartbeatMs: 45_000 }, async () => {
        const session = await relayLossSession(id, "relay-closed-reason");
        const parked = Promise.withResolvers<void>();
        try {
          expect(natsState.controls.get(deliverSubject(id))?.active()).toBe(true);
          const reason =
            "because its relay subject could not be opened: the NATS connection closed";
          await onPassClock(async (clock) => {
            natsState.heldConnect = parked.promise;
            await natsState.connections[0]?.close();
            natsState.controls.get(deliverSubject(id))?.end();
            await redialParked(clock);
            expect(await clock.run("the follow", session.follow("team.relay-closed"))).toContain(
              reason
            );
            for (const part of Object.values(session.outage())) {
              expect(part).toHaveLength(1);
              expect(part[0]).toContain(reason);
            }
          });
        } finally {
          if (ownRow()) {
            natsState.heldConnect = undefined;
            parked.resolve();
          }
          await session.stop();
        }
      });
    })
  );

  test(
    "a registration sent after a start whose dial failed names the dial's failure, though no relay exists yet",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      natsState.failConnects = 99;
      const id = "ses_start_dial_failed";
      await withEnvoyTimings({ heartbeatMs: 45_000 }, async () => {
        const session = await relayLossSession(id, "start-dial-failed-reason");
        try {
          expect(await session.follow("team.start-dial-failed")).toContain(
            "because its relay subject could not be opened: connection refused"
          );
        } finally {
          await session.stop();
        }
      });
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a registration sent once the connection closed with an error of its own names that error",
    inRow(async () => {
      const ownRow = rowCheck();
      process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const id = "ses_relay_closed_error";
      const closeError = new errors.UserAuthenticationExpiredError("User Authentication Expired");
      await withEnvoyTimings({ heartbeatMs: 45_000 }, async () => {
        const session = await relayLossSession(id, "relay-closed-error");
        const parked = Promise.withResolvers<void>();
        try {
          const reason = `because its relay subject could not be opened: ${natsFailureReason(closeError)}`;
          expect(natsFailureReason(closeError)).not.toBe("the NATS connection closed");
          await onPassClock(async (clock) => {
            natsState.heldConnect = parked.promise;
            natsState.closeError = closeError;
            natsState.controls.get(deliverSubject(id))?.end();
            for (let turn = 0; turn < 10; turn++) await Promise.resolve();
            await natsState.connections[0]?.close();
            await redialParked(clock);
            expect(
              await clock.run("the follow", session.follow("team.relay-closed-error"))
            ).toContain(reason);
          });
        } finally {
          if (ownRow()) {
            natsState.heldConnect = undefined;
            parked.resolve();
          }
          await session.stop();
        }
      });
    })
  );

  test(
    "a relay subscription that ends with its own error names that error, and the next heartbeat opens it again",
    inRow(async () => {
      process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const id = "ses_relay_errored";
      const relay = deliverSubject(id);
      await withEnvoyTimings({ heartbeatMs: 45_000 }, async () => {
        const session = await relayLossSession(id, "relay-own-error");
        try {
          const first = natsState.controls.get(relay);
          await onPassClock(async (clock) => {
            natsState.failSubscribes = 1;
            first?.fail(new errors.RequestError("connection disconnected"));
            await stepUntil(
              clock,
              () => natsState.failSubscribes <= 0,
              "the relay did not resubscribe"
            );
            const reason = "because its relay subject could not be opened: connection disconnected";
            expect(await clock.run("the follow", session.follow("team.relay-errored"))).toContain(
              reason
            );
            for (const part of Object.values(session.outage())) {
              expect(part).toHaveLength(1);
              expect(part[0]).toContain(reason);
            }
            session.heartbeat();
            const reopened = () =>
              natsState.controls.get(relay) !== first &&
              natsState.controls.get(relay)?.active() === true;
            await clock.hold("the heartbeat's reopening of the relay subject", reopened);
            await clock.hold(
              "the log's note that inbound is restored",
              () => session.restored().logged.length === 1
            );
            for (const part of Object.values(session.restored())) expect(part).toHaveLength(1);
            expect(natsState.connectedNames).toHaveLength(1);
          });
        } finally {
          await session.stop();
        }
      });
    })
  );

  test(
    "two opens of the live view's control subject that race each other take it once",
    inRow(async () => {
      const ownRow = rowCheck();
      process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const id = "ses_control_race";
      const control = `agentstream.${id}.control`;
      await withEnvoyTimings({ heartbeatMs: 45_000 }, async () => {
        const session = await relayLossSession(id, "control-open-race");
        const parked = Promise.withResolvers<void>();
        try {
          await onPassClock(async (clock) => {
            natsState.heldConnect = parked.promise;
            await natsState.connections[0]?.close();
            natsState.controls.get(control)?.end();
            await redialParked(clock);
            session.heartbeat();
            const raced = () => natsState.connectedNames.length === 3;
            await clock.hold("the heartbeat's dial beside the parked redial", raced);
            natsState.heldConnect = undefined;
            parked.resolve();
            await clock.hold("a live subscription of the control subject after its first", () =>
              (natsState.controlsByTopic.get(control) ?? []).some((c, i) => i > 0 && c.active())
            );
            await settle();
            const live = (natsState.controlsByTopic.get(control) ?? [])
              .slice(1)
              .filter((c) => c.active());
            expect(live).toHaveLength(1);
          });
        } finally {
          if (ownRow()) {
            natsState.heldConnect = undefined;
            parked.resolve();
          }
          await session.stop();
        }
      });
    })
  );

  test(
    "the budget of the pass: a pass whose deadline is 7.5 s dials once, bounded by that deadline",
    inRow(async () => {
      await withEnvoyTimings({ heartbeatMs: 5_000, passDeadlineMs: 7_500 }, () =>
        onPassClock(async (clock) => {
          globalThis.fetch = standInFetch(async (input, init) =>
            responseWithRegistration(input, init, {})
          );
          const bounds: number[] = [];
          setNatsConnectForTests(
            (async (options: ConnectionOptions) => {
              bounds.push(options.timeout ?? Number.NaN);
              throw new errors.ConnectionError("connection refused");
            }) as unknown as typeof realConnect,
            NATS_DIAL_PLAN
          );
          try {
            const context: SessionContext = sessionContext("ses_pass_budget");
            const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?pass-budget");
            const fixture = createPi();
            await envoyExtension(fixture.pi);
            await clock.run("the start", fixture.handlers.get("session_start")?.({}, context));
            expect(bounds).toEqual([7_500]);
          } finally {
            setNatsConnectForTests(natsStandIn);
          }
        })
      );
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "the connection name the server sees ends with the plugin's build",
    inRow(async () => {
      const ownRow = rowCheck();
      await withEnvoyTimings({ heartbeatMs: 5_000, passDeadlineMs: 7_500 }, async () => {
        globalThis.fetch = async (input, init) => responseWithRegistration(input, init, {});
        const names: string[] = [];
        setNatsConnectForTests(
          (async (options: ConnectionOptions) => {
            names.push(options.name ?? "");
            throw new errors.ConnectionError("connection refused");
          }) as unknown as typeof realConnect,
          NATS_DIAL_PLAN
        );
        const stampDirectory = mkdtempSync(join(tmpdir(), "pi-envoy-build-"));
        try {
          const entry: EnvoyModule & {
            readonly setBuildSourceForTests: (source: {
              readonly stamp: string;
              readonly packed: boolean;
            }) => void;
          } = await import("./envoy.ts?connection-build");
          const { default: envoyExtension }: EnvoyModule = entry;
          const commit = "0123456789abcdef0123456789abcdef01234567";
          const rows = [
            {
              stamp: `${commit}\n`,
              packed: true,
              want: `omp-ses_build legion@${commit}`,
            },
            {
              stamp: undefined,
              packed: true,
              want: `omp-ses_build @sjawhar/pi-envoy@${packageVersion}`,
            },
            { stamp: undefined, packed: false, want: "omp-ses_build" },
          ];
          await onPassClock(async (clock) => {
            for (const [index, row] of rows.entries()) {
              stillOn(ownRow, "starting a turn of the connection-name loop");
              const stamp = join(stampDirectory, `build-commit-${index}`);
              if (row.stamp !== undefined) writeFileSync(stamp, row.stamp);
              entry.setBuildSourceForTests({ stamp, packed: row.packed });
              const context: SessionContext = {
                cwd: "/tmp/envoy-omp-test",
                sessionManager: {
                  ...topLevelSession,
                  getSessionId: () => "ses_build",
                },
                setInterval: () => {},
                ui: sessionContext().ui,
              };
              const fixture = createPi();
              await envoyExtension(fixture.pi);
              const shutdown = rowSessionShutdown(fixture, context);
              names.length = 0;
              await clock.run(
                "a session's start in the connection-name loop",
                fixture.handlers.get("session_start")?.({}, context)
              );
              stillOn(ownRow, "shutting down a session of the connection-name loop");
              await clock.run("a session's shutdown in the connection-name loop", shutdown());
              stillOn(ownRow, "reading the connection name of the loop's session");
              expect(names[0]).toBe(row.want);
            }
          });
        } finally {
          rmSync(stampDirectory, { recursive: true, force: true });
          setNatsConnectForTests(natsStandIn);
        }
      });
    })
  );

  for (const { row, error, shown, withheld } of [
    {
      row: "names the NATS failure in the refused registration and in every part of the notice",
      error: () => new errors.AuthorizationError("Authentication Timeout"),
      shown: "Authentication Timeout",
      withheld: [] as string[],
    },
    {
      row: "withholds the text of a NATS failure that carries no code, in every part of the notice",
      error: () => new Error("bad INFO from 10.9.8.7:4222 MARKER-7f3a"),
      shown: "because its relay subject could not be opened:",
      withheld: ["10.9.8.7", "MARKER-7f3a"],
    },
  ]) {
    // If this test fails because it is brittle, delete it.
    test(
      `a session whose dial fails ${row}`,
      inRow(async () => {
        globalThis.fetch = standInFetch(async (input, init) =>
          responseWithRegistration(input, init, {})
        );
        natsState.failConnects = 99;
        natsState.failError = error;
        const warnings: string[] = [];
        const stopSink = rowLogSink((entry) => {
          if (entry.level === "warn") warnings.push(entry.message);
        });
        try {
          const notifications: string[] = [];
          const intervals: (() => void)[] = [];
          const context: SessionContext = {
            ...sessionContext("ses_named_failure"),
            setInterval: (callback) => intervals.push(callback),
            ui: {
              ...sessionContext().ui,
              notify: (message) => notifications.push(message),
            },
          };
          const { default: envoyExtension }: EnvoyModule = await import(
            `./envoy.ts?named-failure-${withheld.length}`
          );
          const fixture = createPi();
          await envoyExtension(fixture.pi);
          await fixture.handlers.get("session_start")?.({}, context);
          setSystemTime(new Date(Date.now() + INBOUND_FIRST_OPEN_BOUND_MS + 1_000));
          await until(
            "the outage notice",
            rowProbe(() => {
              for (const tick of [...intervals, ...plainIntervals()]) tick();
              return warnings.some((m) => m.includes("this session receives nothing"));
            })
          );

          expect(
            notifications.filter((m) => m.includes("inbound messages are unavailable"))
          ).toEqual([]);
          const parts = {
            "the session_start warning": warnings.find((m) =>
              m.includes("this session is not registered")
            ),
            "the log line": warnings.find((m) => m.includes("this session receives nothing")),
          };
          for (const [part, text] of Object.entries(parts)) {
            expect(text, `${part} was not given`).toBeDefined();
            expect(text, `${part} does not name the failure`).toContain(shown);
            expect(
              text?.split("because its relay subject could not be opened").length,
              `${part} names the failure more than once`
            ).toBe(2);
            for (const secret of withheld)
              expect(text, `${part} printed ${secret}`).not.toContain(secret);
          }
        } finally {
          setSystemTime();
          stopSink();
        }
      })
    );
  }
});
