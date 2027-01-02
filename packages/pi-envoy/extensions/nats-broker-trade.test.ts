import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { signedIn, stubIssuer, writeSignIn } from "@legion/cipher-client/test/sign-ins";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import { NATS_DIAL_TOKEN_DROPPED } from "@legion/envoy-client/nats-connection";
import { RENEWAL_DEADLINE_MS } from "@legion/envoy-client/nats-credential";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { errors } from "@nats-io/nats-core";
import { z } from "zod";
import { replayAnswer } from "../test/agent-stream-harness";
import type { EnvoyModule } from "../test/envoy-module";
import {
  configDirectory,
  createPi,
  forwardedRoleEnvelope,
  onPassClock,
  type PassClock,
  type PiFixture,
  routePlainIntervals,
  rowLogSink,
  rowProbe,
  rowSessionShutdown,
  sessionContext,
  setNatsConnectForTests,
  settle,
  useExtensionHarness,
  withEnvoyTimings,
} from "../test/extension-harness";
import {
  inRow,
  natsStandIn,
  natsState,
  originalFetch,
  responseWithRegistration,
  rowCheck,
  rowFetch,
  standInFetch,
  stillOn,
} from "../test/listener-stand-in";
import type { EventHandler, SessionContext, TestPi } from "../test/stand-in-host";

useExtensionHarness();

const MACHINE_IDENTITY_TOKEN = fixtureSecret("machine");

const requestOf = (input: string | URL | Request, init?: RequestInit): Request =>
  input instanceof Request ? new Request(input, init) : new Request(input.toString(), init);

describe("envoy OMP extension", () => {
  test(
    "a broker that answers no trade: the session logs the trade failure at info (R1: transient, log only), and no pass is abandoned",
    inRow(async () => {
      const passMs = 30_000;
      const startBoundMs = 20_000;
      await withEnvoyTimings({ heartbeatMs: passMs, passDeadlineMs: passMs }, async () => {
        const tokenFile = join(configDirectory, "projected-token");
        writeFileSync(tokenFile, `${MACHINE_IDENTITY_TOKEN}\n`);
        process.env.NATS_AUTH = "broker";
        process.env.AGENT_SECRETS_URL = "http://broker.test";
        process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
        process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
        let answered = 0;
        globalThis.fetch = standInFetch(async (input, init) => {
          const request = requestOf(input, init);
          if (new URL(request.url).host !== "broker.test")
            return responseWithRegistration(input, init, []);
          await request.text();
          answered += 1;
          return new Response("the broker is away", { status: 503 });
        });
        const notifications: string[] = [];
        const loggedTrade: string[] = [];
        const loggedHeartbeat: string[] = [];
        const stopSink = rowLogSink((entry) => {
          if (
            entry.level === "warn" &&
            entry.message.startsWith("envoy: registry heartbeat failed (")
          ) {
            loggedHeartbeat.push(entry.message);
          }
          if (
            entry.level === "info" &&
            entry.message.includes("the trade for the session's token")
          ) {
            loggedTrade.push(entry.message);
          }
        });
        const intervals: { callback: () => void; intervalMs: number }[] = [];
        routePlainIntervals({
          setInterval: (callback, intervalMs) => intervals.push({ callback, intervalMs }),
          clearTimer: () => undefined,
        });
        const context: SessionContext = {
          ...sessionContext("ses_broker_away"),
          setInterval: (callback, intervalMs) => intervals.push({ callback, intervalMs }),
          setTimeout: () => undefined,
          ui: {
            ...sessionContext().ui,
            notify: (message) => notifications.push(message),
          },
        };
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?broker-answers-no-trade"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const stop = rowSessionShutdown(fixture, context);
        const trade = (from: number) =>
          loggedTrade
            .slice(from)
            .find((message) => message.includes("the trade for the session's token"));
        const heartbeatFailed = (from: number) =>
          loggedHeartbeat
            .slice(from)
            .find((message) => message.includes("envoy: registry heartbeat failed"));
        const { start, from, heartbeat } = await onPassClock(async (clock) => {
          const start = await readPass(clock, {
            begin: () => fixture.handlers.get("session_start")?.({}, context),
            boundMs: startBoundMs,
            answered: () => answered,
            said: () => trade(0) !== undefined,
          });
          const tick = intervals.find(({ intervalMs }) => intervalMs === passMs);
          if (tick === undefined) throw new Error("the heartbeat interval was not registered");
          const from = loggedHeartbeat.length;
          const heartbeat = await readPass(clock, {
            begin: () => tick.callback(),
            boundMs: startBoundMs,
            said: () => heartbeatFailed(from) !== undefined,
          });
          return { start, from, heartbeat };
        });
        for (const read of [start, heartbeat]) {
          expect(read.early).toBe(false);
          expect(read.saidMs).toBe(startBoundMs);
          expect(read.settled).toBe(true);
        }
        expect(trade(0)).toContain("HTTP 503");
        expect(loggedHeartbeat.slice(from)).toEqual([
          expect.stringContaining("envoy: registry heartbeat failed"),
        ]);
        expect(
          notifications.some((message) => message.includes("the trade for the session's token")),
          "a transient 503 trade failure must not reach the session pane (R1: retryable, log only)"
        ).toBe(false);
        expect(notifications.some((message) => message.includes("did not settle within"))).toBe(
          false
        );
        stopSink();
        await stop();
      });
    })
  );

  function brokerPod(answer: (trade: number) => number | "grant"): {
    minted: Map<string, string>;
    asked: readonly URLSearchParams[];
    trades: () => number;
  } {
    stillOn(rowCheck(), "standing in the broker pod");
    const tokenFile = join(configDirectory, "projected-token");
    writeFileSync(tokenFile, `${MACHINE_IDENTITY_TOKEN}\n`);
    process.env.NATS_AUTH = "broker";
    process.env.AGENT_SECRETS_URL = "http://broker.test";
    process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
    process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
    const minted = new Map<string, string>();
    const asked: URLSearchParams[] = [];
    let trades = 0;
    globalThis.fetch = standInFetch(async (input, init) => {
      const request = requestOf(input, init);
      if (new URL(request.url).host !== "broker.test")
        return responseWithRegistration(input, init, []);
      const wanted = new URLSearchParams(await request.text());
      asked.push(wanted);
      const session = wanted.get("session") ?? "";
      trades += 1;
      const result = answer(trades);
      if (result !== "grant") return new Response("the broker is away", { status: result });
      const token = fixtureSecret("nats");
      minted.set(token, session);
      return Response.json({
        access_token: token,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 900,
        envoy_path: "legacy",
      });
    });
    return { minted, asked, trades: () => trades };
  }

  test(
    "the released program without a server for the native path names the relay in its one trade for the listener and for NATS",
    inRow(async () => {
      const { asked } = brokerPod(() => "grant");
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?broker-names");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const { context } = noticeContext("ses_names");
      const stop = rowSessionShutdown(fixture, context);
      await fixture.handlers.get("session_start")?.({}, context);
      await settle();
      expect(natsState.controls.has("notifications.agent.ses_names")).toBe(true);
      expect(asked.map((body) => body.get("envoy_paths"))).toEqual(["legacy"]);
      await stop();
    })
  );

  function noticeContext(sessionID: string) {
    const notifications: string[] = [];
    const context: SessionContext = {
      ...sessionContext(sessionID),
      ui: {
        ...sessionContext().ui,
        notify: (message) => notifications.push(message),
      },
    };
    return { context, notifications };
  }

  function countedPod(registrationHeld?: Promise<void>): {
    readonly trades: () => number;
    readonly registrations: () => number;
    readonly listenerCalls: () => number;
    readonly dispatchCalls: () => readonly string[];
  } {
    const { trades } = brokerPod(() => "grant");
    process.env.DISPATCH_URL = "http://dispatch.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dispatch");
    const pod = rowFetch();
    let registrations = 0;
    let listenerCalls = 0;
    const dispatchCalls: string[] = [];
    globalThis.fetch = standInFetch(async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : input.toString());
      if (url.host === "envoy.test") {
        listenerCalls += 1;
        if (url.pathname === "/v1/interests/subscribe") {
          registrations += 1;
          await registrationHeld;
        }
      }
      if (url.host === "dispatch.test") dispatchCalls.push(`${url.pathname}${url.search}`);
      return pod(input, init);
    });
    return {
      trades,
      registrations: () => registrations,
      listenerCalls: () => listenerCalls,
      dispatchCalls: () => dispatchCalls,
    };
  }

  function keptIn(directory: string, context: SessionContext): SessionContext {
    const file =
      directory === ""
        ? undefined
        : join(directory, `${context.sessionManager.getSessionId()}.jsonl`);
    return {
      ...context,
      sessionManager: {
        ...context.sessionManager,
        getSessionDir: () => directory,
        getSessionFile: () => file,
      },
    };
  }

  test(
    "a session that Oh My Pi keeps on disk trades for its token, registers and lists its check-ins at its start",
    inRow(async () => {
      const pod = countedPod();
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?file-at-start");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const context = keptIn(
        "/envoy-omp-test/sessions",
        noticeContext("ses_file_at_start").context
      );
      const stop = rowSessionShutdown(fixture, context);
      await fixture.handlers.get("session_start")?.({}, context);
      await settle();
      expect(natsState.controls.has("notifications.agent.ses_file_at_start")).toBe(true);
      expect({ trades: pod.trades(), registrations: pod.registrations() }).toEqual({
        trades: 1,
        registrations: 1,
      });
      expect(pod.dispatchCalls().length).toBeGreaterThan(0);
      await stop();
    })
  );

  test(
    "a session that Oh My Pi keeps only in memory asks the broker for nothing and calls neither the listener nor Dispatch from its start to its stop",
    inRow(async () => {
      const pod = countedPod();
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?no-file-unused");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const context = keptIn("", noticeContext("ses_no_file_unused").context);
      const stop = rowSessionShutdown(fixture, context);
      await fixture.handlers.get("session_start")?.({}, context);
      await settle();
      await stop();
      await settle();
      expect({
        trades: pod.trades(),
        listenerCalls: pod.listenerCalls(),
        dispatchCalls: pod.dispatchCalls(),
      }).toEqual({ trades: 0, listenerCalls: 0, dispatchCalls: [] });
      expect(natsState.controls.has("notifications.agent.ses_no_file_unused")).toBe(false);
    })
  );

  test(
    "a session that Oh My Pi keeps only in memory registers at its first Envoy tool call, once for two calls that come together, and not again",
    inRow(async () => {
      const pod = countedPod();
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?no-file-used");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const context = keptIn("", noticeContext("ses_no_file_used").context);
      const stop = rowSessionShutdown(fixture, context);
      await fixture.handlers.get("session_start")?.({}, context);
      await settle();
      const counts = () => ({ trades: pod.trades(), registrations: pod.registrations() });
      expect(counts()).toEqual({ trades: 0, registrations: 0 });
      const inbox = fixture.tools.find((tool) => tool.name === "envoy_inbox");
      if (inbox === undefined) throw new Error("envoy_inbox was not registered");
      await Promise.all([
        inbox.execute("first", {}, undefined, undefined, context),
        inbox.execute("second", {}, undefined, undefined, context),
      ]);
      await settle();
      expect(natsState.controls.has("notifications.agent.ses_no_file_used")).toBe(true);
      expect(counts()).toEqual({ trades: 1, registrations: 1 });
      expect(pod.dispatchCalls().length).toBeGreaterThan(0);
      await inbox.execute("third", {}, undefined, undefined, context);
      await settle();
      expect(counts()).toEqual({ trades: 1, registrations: 1 });
      await stop();
    })
  );

  test(
    "the first Envoy tool call of a session kept only in memory returns only once the listener has answered its registration",
    inRow(async () => {
      const held = Promise.withResolvers<void>();
      const pod = countedPod(held.promise);
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?no-file-held");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const context = keptIn("", noticeContext("ses_no_file_held").context);
      const stop = rowSessionShutdown(fixture, context);
      await fixture.handlers.get("session_start")?.({}, context);
      await settle();
      const inbox = fixture.tools.find((tool) => tool.name === "envoy_inbox");
      if (inbox === undefined) throw new Error("envoy_inbox was not registered");
      let returned = false;
      const call = inbox.execute("first", {}, undefined, undefined, context).finally(() => {
        returned = true;
      });
      await until(
        "the held registration",
        rowProbe(() => pod.registrations() === 1)
      );
      await settle();
      expect(returned).toBe(false);
      held.resolve();
      await call;
      expect({ trades: pod.trades(), registrations: pod.registrations() }).toEqual({
        trades: 1,
        registrations: 1,
      });
      await stop();
    })
  );

  function everyHandler(fixture: PiFixture) {
    const handlers = new Map<string, EventHandler[]>();
    const host: TestPi = {
      ...fixture.pi,
      on: (event, handler) => {
        handlers.set(event, [...(handlers.get(event) ?? []), handler]);
        fixture.pi.on(event, handler);
      },
    };
    const emit = async (event: string, payload: unknown, context: SessionContext) => {
      for (const handler of handlers.get(event) ?? []) await handler(payload, context);
    };
    return { host, emit };
  }

  test.each([
    ["omp --print --no-session", false],
    ["an interactive omp --no-session", true],
  ] as const)(
    "a session kept only in memory, as in %s, runs a whole turn with no Envoy tool and asks nothing of the broker, the listener, Dispatch or NATS",
    (_run, hasUI) =>
      inRow(async () => {
        const pod = countedPod();
        const dials = natsState.connects.length;
        const publishes = natsState.published.length;
        const { default: envoyExtension }: EnvoyModule = await import(
          `./envoy.ts?no-file-turn-${hasUI}`
        );
        const fixture = createPi();
        const { host, emit } = everyHandler(fixture);
        await envoyExtension(host);
        const context: SessionContext & { readonly mode: "tui" | "print" } = {
          ...keptIn("", sessionContext(`ses_no_file_turn_${hasUI}`, hasUI)),
          mode: hasUI ? "tui" : "print",
          runEphemeralTurn: async () => ({ replyText: "" }),
        };
        const stop = rowSessionShutdown(fixture, context);
        const words = "Sum the numbers in list.txt.";
        const prompt = { role: "user", content: [{ type: "text", text: words }], timestamp: 1 };
        const reply = {
          role: "assistant",
          content: [{ type: "text", text: "The sum is 12." }],
          stopReason: "stop",
          timestamp: 2,
        };
        await emit("session_start", {}, context);
        await settle();
        await emit("input", { text: words, source: hasUI ? "interactive" : "rpc" }, context);
        await emit("before_agent_start", { prompt: words, systemPrompt: "" }, context);
        await emit("agent_start", {}, context);
        await emit("turn_start", { turnIndex: 0, timestamp: 1 }, context);
        await emit("context", { messages: [prompt] }, context);
        await emit("message_start", { message: reply }, context);
        await emit("message_end", { message: reply }, context);
        await emit("turn_end", { turnIndex: 0, message: reply, toolResults: [] }, context);
        await emit("agent_end", { messages: [prompt, reply] }, context);
        await emit(
          "session_stop",
          { signal: new AbortController().signal, last_assistant_message: reply },
          context
        );
        await settle();
        await stop();
        await settle();
        expect({
          trades: pod.trades(),
          listenerCalls: pod.listenerCalls(),
          dispatchCalls: pod.dispatchCalls(),
          natsDials: natsState.connects.length - dials,
          natsPublishes: natsState.published.length - publishes,
        }).toEqual({
          trades: 0,
          listenerCalls: 0,
          dispatchCalls: [],
          natsDials: 0,
          natsPublishes: 0,
        });
      })()
  );

  async function readPass(
    clock: PassClock,
    options: {
      readonly begin: () => unknown;
      readonly boundMs: number;
      readonly answered?: () => number;
      readonly said: () => boolean;
    }
  ): Promise<{ early: boolean; saidMs?: number; settled: boolean }> {
    const { begin, boundMs, answered, said } = options;
    const armedBefore = clock.armed.filter((ms) => ms === boundMs).length;
    const answeredBefore = answered?.() ?? 0;
    const started = clock.now();
    let settled = false;
    void Promise.resolve(begin()).finally(() => {
      settled = true;
    });
    const armed = () => clock.armed.filter((ms) => ms === boundMs).length > armedBefore;
    await clock.wait(
      "the pass's work up to its bound",
      () => armed() && (answered === undefined || answered() > answeredBefore)
    );
    for (let step = 0; step < boundMs / 100 - 1; step += 1) await clock.advance(100);
    const early = said();
    await clock.advance(100);
    await clock.turns(
      10_000,
      "the pass's word on what its trade came to, which the row reads itself",
      said
    );
    const saidMs = said() ? clock.now() - started : undefined;
    for (let step = 0; step < 150 && !settled; step += 1) await clock.advance(100);
    return { early, saidMs, settled };
  }

  test(
    "a broker that never grants: the start fails at its 20 s bound, naming the 503, logged at info (R1: transient, log only)",
    inRow(async () => {
      const passMs = 30_000;
      const startBoundMs = 20_000;
      await withEnvoyTimings({ heartbeatMs: passMs, passDeadlineMs: passMs }, async () => {
        brokerPod(() => 503);
        const pod = rowFetch();
        let answered = 0;
        globalThis.fetch = standInFetch(async (input, init) => {
          const url = new URL(input instanceof Request ? input.url : input.toString());
          const answer = await pod(input, init);
          if (url.host === "broker.test") answered += 1;
          return answer;
        });
        const loggedTrade: string[] = [];
        const stopSink = rowLogSink((entry) => {
          if (
            entry.level === "info" &&
            entry.message.includes("the trade for the session's token")
          ) {
            loggedTrade.push(entry.message);
          }
        });
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?broker-answers-503"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const { context, notifications } = noticeContext("ses_broker_503");
        const stop = rowSessionShutdown(fixture, context);
        const logged = () => loggedTrade[0];
        const read = await onPassClock((clock) =>
          readPass(clock, {
            begin: () => fixture.handlers.get("session_start")?.({}, context),
            boundMs: startBoundMs,
            answered: () => answered,
            said: () => logged() !== undefined,
          })
        );
        expect(read.early).toBe(false);
        expect(read.saidMs, `no log named the trade: ${loggedTrade.join(" | ")}`).toBe(
          startBoundMs
        );
        expect(logged()).toMatch(/the trade for the session's token.*HTTP 503/);
        expect(logged()).toContain("this session is not registered");
        expect(logged()).toContain("HTTP 503");
        expect(
          notifications.some((message) => message.includes("the trade for the session's token")),
          "a transient 503 trade failure must not reach the session pane (R1: retryable, log only)"
        ).toBe(false);
        expect(read.settled).toBe(true);
        expect(notifications.some((message) => message.includes("did not settle within"))).toBe(
          false
        );
        stopSink();
        await stop();
      });
    })
  );

  test.each([408, 429] as const)(
    "a broker that always answers %d: the start fails at its bound, logged at info (R1: transient, log only)",
    (status) =>
      inRow(async () => {
        const passMs = 30_000;
        const startBoundMs = 20_000;
        await withEnvoyTimings({ heartbeatMs: passMs, passDeadlineMs: passMs }, async () => {
          brokerPod(() => status);
          const pod = rowFetch();
          let answered = 0;
          globalThis.fetch = standInFetch(async (input, init) => {
            const url = new URL(input instanceof Request ? input.url : input.toString());
            const answer = await pod(input, init);
            if (url.host === "broker.test") answered += 1;
            return answer;
          });
          const loggedTrade: string[] = [];
          const stopSink = rowLogSink((entry) => {
            if (
              entry.level === "info" &&
              entry.message.includes("the trade for the session's token")
            ) {
              loggedTrade.push(entry.message);
            }
          });
          const { default: envoyExtension }: EnvoyModule = await import(
            `./envoy.ts?broker-answers-${status}`
          );
          const fixture = createPi();
          await envoyExtension(fixture.pi);
          const { context, notifications } = noticeContext(`ses_broker_${status}`);
          const stop = rowSessionShutdown(fixture, context);
          const logged = () => loggedTrade[0];
          const read = await onPassClock((clock) =>
            readPass(clock, {
              begin: () => fixture.handlers.get("session_start")?.({}, context),
              boundMs: startBoundMs,
              answered: () => answered,
              said: () => logged() !== undefined,
            })
          );
          expect(read.early).toBe(false);
          expect(read.saidMs, `no log named the trade: ${loggedTrade.join(" | ")}`).toBe(
            startBoundMs
          );
          expect(logged()).toMatch(new RegExp(`the trade for the session's token.*HTTP ${status}`));
          expect(logged()).toContain("this session is not registered");
          expect(logged()).toContain(`HTTP ${status}`);
          expect(
            notifications.some((message) => message.includes("the trade for the session's token")),
            `a transient ${status} trade failure must not reach the session pane (R1: retryable, log only)`
          ).toBe(false);
          expect(read.settled).toBe(true);
          stopSink();
          await stop();
        });
      })()
  );

  test(
    "a first trade that answers 503 and then grants: the start presents its token in its first pass",
    inRow(async () => {
      const { minted, trades } = brokerPod((trade) => (trade === 1 ? 503 : "grant"));
      const { context, notifications } = noticeContext("ses_broker_once_away");
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?broker-away-once");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const stop = rowSessionShutdown(fixture, context);
      const TRADE_ATTEMPT_MS = 30_000;
      await onPassClock(async (clock) => {
        let settled = false;
        const starting = Promise.resolve(
          fixture.handlers.get("session_start")?.({}, context)
        ).finally(() => {
          settled = true;
        });
        const begun = () => clock.armed.filter((ms) => ms === TRADE_ATTEMPT_MS).length;
        await clock.wait("the first trade", () => trades() > 0 || settled);
        const first = begun();
        for (let step = 0; step < 200 && begun() === first && !settled; step += 1) {
          await clock.advance(100);
        }
        if (begun() === first && !settled) {
          throw new Error("the retry's trade did not begin in 20 s, and the start did not settle");
        }
        await clock.wait("the second trade", () => trades() > 1 || settled);
        await clock.waitOn("the start", starting);
      });
      expect(
        natsState.presented.map((token) => minted.get(token)),
        `the start presented no token: ${notifications.join(" | ")}`
      ).toEqual(["ses_broker_once_away"]);
      expect(natsState.controls.get("notifications.agent.ses_broker_once_away")?.active()).toBe(
        true
      );
      expect(
        notifications.some((message) => message.includes("the trade for the session's token"))
      ).toBe(false);
      await stop();
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a session whose sign-in client is in the machine's settings file alone registers with its relay once the file is there, with no restart",
    inRow(async () => {
      const person = "ada@example.com";
      const clientId = "example-device-client";
      const issuer = await stubIssuer({ clientId, person });
      try {
        const tokenFile = join(configDirectory, "projected-token");
        writeFileSync(tokenFile, `${MACHINE_IDENTITY_TOKEN}\n`);
        const signins = join(configDirectory, "signins");
        await writeSignIn(
          signins,
          await signedIn(person, {
            client_id: clientId,
            enrollment_id: "enr-live",
          })
        );
        const secretFile = join(configDirectory, "client-secret");
        writeFileSync(secretFile, `secret-${crypto.randomUUID()}\n`, {
          mode: 0o600,
        });
        const home = join(configDirectory, "home");
        const settings = join(home, ".config", "agent-secrets", "config");
        process.env.HOME = home;
        process.env.NATS_AUTH = "broker";
        process.env.AGENT_SECRETS_URL = "http://broker.test";
        process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
        process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
        process.env.AGENT_SECRETS_SIGNIN_DIR = signins;
        process.env.AGENT_SECRETS_SIGNIN_ISSUER = issuer.url;
        const issuerHost = new URL(issuer.url).host;
        const minted = new Map<string, string>();
        globalThis.fetch = standInFetch(async (input, init) => {
          const request = requestOf(input, init);
          const { host } = new URL(request.url);
          if (host === issuerHost) return originalFetch(request);
          if (host !== "broker.test") return responseWithRegistration(input, init, []);
          if (new URL(request.url).pathname === "/v1/enrollments/self") {
            return Response.json({ enrollment_id: "enr-live" });
          }
          const token = fixtureSecret("nats");
          minted.set(token, new URLSearchParams(await request.text()).get("session") ?? "");
          return Response.json({
            access_token: token,
            issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
            token_type: "DPoP",
            expires_in: 900,
          });
        });
        const session = "ses_signin_settings_file";
        const relay = `notifications.envoy.deliver.${session}`;
        const intervals: { callback: () => void; intervalMs: number }[] = [];
        const { notifications, context: noticed } = noticeContext(session);
        const context: SessionContext = {
          ...noticed,
          setInterval: (callback, intervalMs) => intervals.push({ callback, intervalMs }),
          setTimeout: () => undefined,
        };
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?signin-client-in-settings-file"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const stop = rowSessionShutdown(fixture, context);
        await fixture.handlers.get("session_start")?.({}, context);

        expect(minted.size).toBe(0);
        expect(natsState.subscriptions.has(relay)).toBe(false);
        const why =
          "a person is signed in on this machine, and neither this process's environment nor ~/.config/agent-secrets/config names a sign-in client to renew that sign-in with";
        expect(
          notifications.some((message) => message.includes(why)),
          notifications.join(" | ")
        ).toBe(true);
        expect(notifications.join(" | ")).not.toContain(home);

        mkdirSync(dirname(settings), { recursive: true });
        writeFileSync(
          settings,
          `AGENT_SECRETS_SIGNIN_CLIENT_ID=${clientId}\nAGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE=${secretFile}\n`,
          { mode: 0o600 }
        );
        let registered = false;
        const stopRegSink = rowLogSink((entry) => {
          if (entry.level === "info" && entry.message.includes("this session is registered"))
            registered = true;
        });
        const heartbeat = intervals.at(-1);
        if (heartbeat === undefined) throw new Error("the heartbeat interval was not registered");
        heartbeat.callback();
        await until(
          "the heartbeat's pass to trade the person, open the relay subject and register the session",
          rowProbe(() => natsState.subscriptions.has(relay) && registered)
        );
        stopRegSink();
        expect(issuer.requests.some((request) => request.path === "/token")).toBe(true);
        expect(natsState.presented.map((token) => minted.get(token))).toEqual([session]);
        const text = "a message after the settings file named the sign-in client";
        const own = natsState.controls.get(`notifications.agent.${session}`);
        if (own === undefined) throw new Error("the session's own subject is not relayed");
        own.push(forwardedRoleEnvelope("legion-controller", text, "settings-file"));
        await until(
          "the relayed message to reach the session",
          rowProbe(() => fixture.messages.some((message) => message.includes(text)))
        );
        await stop();
      } finally {
        issuer.stop();
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a first NATS dial whose broker token the hub refuses twice drops it, starts another trade, and says so",
    inRow(async () => {
      const { minted } = brokerPod(() => "grant");
      natsState.failConnects = 2;
      natsState.failError = () => new errors.AuthorizationError("Authorization Violation");
      setNatsConnectForTests(
        natsStandIn,
        { firstDelayMs: 5, maxDelayMs: 5, budgetMs: 30_000 },
        {
          delay: async () => {
            if (natsState.failConnects > 0) return;
            await turnsUntil("the trade the drop started", () => minted.size === 2);
            await settle();
          },
          random: () => 0,
        }
      );
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });
      try {
        const { context, notifications } = noticeContext("ses_first_dial_refused");
        const { default: envoyExtension }: EnvoyModule = await import(
          "./envoy.ts?first-dial-refused-twice"
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const stop = rowSessionShutdown(fixture, context);
        await onPassClock(async (clock) => {
          await clock.waitOn("the start", fixture.handlers.get("session_start")?.({}, context));
          await clock.wait(
            "the start's pass to dial with the next trade's token",
            () =>
              natsState.failConnects === 0 && minted.size === 2 && natsState.presented.length === 3
          );
        });
        expect(natsState.failConnects, notifications.join(" | ")).toBe(0);
        const [refused, next] = [...minted.keys()];
        expect([...minted.values()]).toEqual(["ses_first_dial_refused", "ses_first_dial_refused"]);
        expect(natsState.presented).toEqual([refused, refused, next]);
        expect(
          warnings.filter((message) => message.includes(NATS_DIAL_TOKEN_DROPPED))
        ).toHaveLength(1);
        await stop();
      } finally {
        stopSink();
        setNatsConnectForTests(natsStandIn);
      }
    })
  );

  test(
    "natsCredential follows a session switch",
    inRow(async () => {
      const tokenFile = join(configDirectory, "projected-token");
      writeFileSync(tokenFile, `${MACHINE_IDENTITY_TOKEN}\n`);
      process.env.NATS_AUTH = "broker";
      process.env.AGENT_SECRETS_URL = "http://broker.test";
      process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
      process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
      const traded: string[] = [];
      const minted = new Map<string, string>();
      globalThis.fetch = standInFetch(async (input, init) => {
        const request = requestOf(input, init);
        const url = new URL(request.url);
        if (url.host !== "broker.test") return responseWithRegistration(input, init, []);
        const session = new URLSearchParams(await request.text()).get("session") ?? "";
        traded.push(session);
        const token = fixtureSecret("nats");
        minted.set(token, session);
        return Response.json({
          access_token: token,
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
          expires_in: 900,
        });
      });
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?nats-credential-switch"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const stop = rowSessionShutdown(fixture, sessionContext("ses_switch_to"));
      await onPassClock(async (clock) => {
        await clock.waitOn(
          "the start",
          fixture.handlers.get("session_start")?.({}, sessionContext("ses_switch_from"))
        );
        expect(natsState.presented.map((token) => minted.get(token))).toEqual(["ses_switch_from"]);
        expect(natsState.controls.get("notifications.agent.ses_switch_from")?.active()).toBe(true);

        natsState.timeline.length = 0;
        let switched = false;
        const switching = Promise.resolve(
          fixture.handlers.get("session_switch")?.({}, sessionContext("ses_switch_to"))
        ).finally(() => {
          switched = true;
        });
        await clock.wait(
          "the follow's reconnect",
          () => natsState.timeline.includes("reconnect") || switched
        );
        await clock.advance(1);
        await clock.waitOn("the switch", switching);
        expect(natsState.presented.map((token) => minted.get(token))).toEqual([
          "ses_switch_from",
          "ses_switch_to",
        ]);
        const moved = natsState.timeline.filter(
          (entry) => entry === "reconnect" || entry.includes("ses_switch_to")
        );
        expect(moved[0]).toBe("reconnect");
        expect(moved.length).toBeGreaterThan(1);
        expect(natsState.controls.get("notifications.agent.ses_switch_to")?.active()).toBe(true);
        expect(traded).toContain("ses_switch_to");
      });
      await stop();
    })
  );

  test(
    "the keeper's log of a refused token is not shown in the session pane (R1: retryable, log only)",
    inRow(async () => {
      const { minted } = brokerPod(() => "grant");
      const { context, notifications } = noticeContext("ses_keeper_notice");
      const logged: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (
          entry.level === "warn" &&
          entry.message.includes("refused the connection's live broker token")
        ) {
          logged.push(entry.message);
        }
      });
      try {
        const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?keeper-notice");
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const stop = rowSessionShutdown(fixture, context);
        await onPassClock(async (clock) => {
          await clock.waitOn("the start", fixture.handlers.get("session_start")?.({}, context));
          expect(natsState.presented.map((token) => minted.get(token))).toEqual([
            "ses_keeper_notice",
          ]);
          for (const read of natsState.statusReaders) {
            read({
              type: "error",
              error: new errors.AuthorizationError("Authorization Violation"),
            });
          }
          await clock.steppingUntil(
            "the refused-token log line",
            () => logged.length > 0,
            2_000,
            100
          );
        });
        expect(logged).toEqual([
          "envoy: the NATS server refused the connection's live broker token (Authorization Violation): the auth service is away, or the token was revoked; the connection keeps redialling, and at the second refusal the token is dropped and another traded",
        ]);
        const refused = notifications.filter((message) =>
          message.includes("refused the connection's live broker token")
        );
        expect(
          refused,
          "refused-token message must not reach the session pane (R1: retryable, log only)"
        ).toEqual([]);
        await stop();
      } finally {
        stopSink();
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a switch whose new token never comes fails inside a short pass, logged at info (R1: transient, log only)",
    inRow(async () => {
      await withEnvoyTimings({ heartbeatMs: 10_000, passDeadlineMs: 10_000 }, async () => {
        brokerPod((trade) => (trade === 1 ? "grant" : 503));
        const pod = rowFetch();
        let followTraded = false;
        globalThis.fetch = standInFetch(async (input, init) => {
          const url = new URL(input instanceof Request ? input.url : input.toString());
          if (url.host !== "broker.test") return await pod(input, init);
          const request = requestOf(input, init);
          const body = await request.text();
          if (new URLSearchParams(body).get("session") === "ses_follow_to") followTraded = true;
          return await pod(request.url, {
            method: request.method,
            headers: request.headers,
            body,
            signal: request.signal,
          });
        });
        const loggedFollow: string[] = [];
        const stopSink = rowLogSink((entry) => {
          if (
            entry.level === "info" &&
            entry.message.includes("could not take the new session's token")
          ) {
            loggedFollow.push(entry.message);
          }
        });
        const before = noticeContext("ses_follow_from");
        const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?follow-bound");
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        const after = noticeContext("ses_follow_to");
        const stop = rowSessionShutdown(fixture, after.context);
        const all = () => [...before.notifications, ...after.notifications];
        const logged = () => loggedFollow[0];
        const shareMs = 4_000;
        const { earlyLog, logMs, settled, switching } = await onPassClock(async (clock) => {
          await clock.waitOn(
            "the boot",
            fixture.handlers.get("session_start")?.({}, before.context)
          );
          const switchedAt = clock.now();
          let settled = false;
          const switching = Promise.resolve(
            fixture.handlers.get("session_switch")?.({}, after.context)
          );
          void switching.finally(() => {
            settled = true;
          });
          await clock.wait("the follow's trade", () => followTraded);
          await clock.advance(shareMs - 50);
          const earlyLog = logged();
          await clock.advance(50);
          await clock.turns(
            10_000,
            "the pass's word on what the trade came to, which the row reads itself",
            () => logged() !== undefined
          );
          const logMs = logged() === undefined ? undefined : clock.now() - switchedAt;
          for (let step = 0; step < 120 && !settled; step += 1) await clock.advance(100);
          return { earlyLog, logMs, settled, switching };
        });
        expect(earlyLog).toBeUndefined();
        expect(logMs).toBe(shareMs);
        expect(logged()).toContain("HTTP 503");
        expect(settled).toBe(true);
        expect(all().some((message) => message.includes("did not settle within"))).toBe(false);
        expect(
          all().some((message) => message.includes("could not take the new session's token")),
          "a transient 503 follow failure must not reach the session pane (R1: retryable, log only)"
        ).toBe(false);
        await switching;
        stopSink();
        await stop();
      });
    })
  );

  test(
    "after a switch whose move failed, the old session's viewer is replayed nothing of the new one",
    inRow(async () => {
      const tokenFile = join(configDirectory, "projected-token");
      writeFileSync(tokenFile, `${MACHINE_IDENTITY_TOKEN}\n`);
      process.env.NATS_AUTH = "broker";
      process.env.AGENT_SECRETS_URL = "http://broker.test";
      process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
      process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
      globalThis.fetch = standInFetch(async (input, init) => {
        const request = requestOf(input, init);
        if (new URL(request.url).host !== "broker.test")
          return responseWithRegistration(input, init, []);
        const session = new URLSearchParams(await request.text()).get("session") ?? "";
        if (session !== "ses_failed_from") {
          return Response.json({ error: "invalid_client" }, { status: 401 });
        }
        return Response.json({
          access_token: fixtureSecret("nats"),
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
          expires_in: 900,
        });
      });
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?nats-credential-failed-switch"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const oldControl = "agentstream.ses_failed_from.control";
      const next = sessionContext("ses_failed_to");
      const stop = rowSessionShutdown(fixture, next);
      const marker = "a turn of the session switched to";
      await onPassClock(async (clock) => {
        await clock.waitOn(
          "the start",
          fixture.handlers.get("session_start")?.({}, sessionContext("ses_failed_from"))
        );
        expect(natsState.controls.get(oldControl)?.active()).toBe(true);

        await clock.waitOn("the switch", fixture.handlers.get("session_switch")?.({}, next));
        expect(natsState.controls.get(oldControl)?.active()).toBe(false);
        expect(natsState.controls.has("agentstream.ses_failed_to.control")).toBe(false);
        await clock.run(
          "the turn's end",
          fixture.handlers.get("message_end")?.(
            {
              message: {
                content: [{ text: marker, type: "text" }],
                role: "assistant",
                timestamp: 30,
              },
            },
            next
          )
        );

        const control = natsState.controls.get(oldControl);
        control?.push(JSON.stringify({ type: "watch", v: 1 }));
        control?.push(JSON.stringify({ type: "replay", v: 1 }), "inbox-old-viewer");
        await clock.turns(200, "the turns a replay that did answer would need");
      });
      const replayed = natsState.published
        .filter((each) => each.subject === "inbox-old-viewer")
        .map((each) => new TextDecoder().decode(each.data));
      expect(replayed.join("\n")).not.toContain(marker);
      expect(natsState.controls.get(oldControl)?.active()).toBe(false);
      await stop();
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "after a rollback with no event, a viewer of the session left is replayed nothing of the one returned to",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-ring-per-session"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const first = sessionContext("ses_ring_a");
      const stop = rowSessionShutdown(fixture, first);
      await fixture.handlers.get("session_start")?.({}, first);
      const second = sessionContext("ses_ring_b");
      await fixture.handlers.get("session_switch")?.({}, second);
      const control = natsState.controls.get("agentstream.ses_ring_b.control");
      expect(control?.active()).toBe(true);
      const say = (text: string, timestamp: number) => ({
        message: {
          content: [{ text, type: "text" }],
          role: "assistant",
          timestamp,
        },
      });
      const ownTurn = "a turn of the session switched to";
      await fixture.handlers.get("message_end")?.(say(ownTurn, 40), second);
      const returnedTurn = "a turn of the session returned to";
      await fixture.handlers.get("message_end")?.(say(returnedTurn, 50), first);

      control?.push(JSON.stringify({ type: "watch", v: 1 }));
      control?.push(JSON.stringify({ type: "replay", v: 1 }), "inbox-viewer-of-b");
      const answer = await until(
        "the replay's answer to B's viewer",
        rowProbe(() => natsState.published.find((each) => each.subject === "inbox-viewer-of-b"))
      );
      const replayed = new TextDecoder().decode(answer.data);
      expect(replayed).toContain(ownTurn);
      expect(replayed).not.toContain(returnedTurn);
      await stop();
    })
  );

  const replayFrames = async (session: string, inbox: string) =>
    (await replayAnswer(session, inbox)).frames;

  const viewerReplay = async (session: string, inbox: string) =>
    (await replayFrames(session, inbox)).flatMap((frame) => {
      if (frame.kind === "tool-result") {
        return [
          {
            call: z.object({ toolCallId: z.string() }).parse(frame.result).toolCallId,
          },
        ];
      }
      if (frame.kind !== "message") return [];
      const message = z
        .object({
          dispatchMessageId: z.string().optional(),
          id: z.string(),
          parts: z.array(z.unknown()),
          role: z.string(),
        })
        .parse(frame.message);
      const { dispatchMessageId, id, parts, role } = message;
      return [{ dispatchMessageId, id, role, ...(id.startsWith("e:") && { parts }) }];
    });

  const resumedTranscript = (sent: string): unknown[] => [
    {
      id: "e0",
      modelId: "claude-opus-5",
      provider: "anthropic",
      type: "model_change",
    },
    {
      customType: "envoy-dispatch-handled-attempt",
      data: { attempt: 1, message_id: sent },
      id: "e1",
      type: "custom",
    },
    {
      id: "e2",
      message: {
        content: [{ text: "What changed?", type: "text" }],
        role: "user",
        tag: sent,
        timestamp: 10,
      },
      type: "message",
    },
    {
      id: "e3",
      message: {
        content: [
          { text: "Reading it.", type: "text" },
          {
            arguments: { path: "a.ts" },
            id: "call-1",
            name: "read",
            type: "toolCall",
          },
        ],
        role: "assistant",
        timestamp: 20,
      },
      type: "message",
    },
    {
      id: "e4",
      message: {
        content: [{ text: "export {};", type: "text" }],
        isError: false,
        role: "toolResult",
        timestamp: 30,
        toolCallId: "call-1",
        toolName: "read",
      },
      type: "message",
    },
    {
      content: "A card the session showed.",
      customType: "envoy-message",
      details: { envoyCard: "card-1" },
      display: true,
      id: "e5",
      timestamp: new Date(40).toISOString(),
      type: "custom_message",
    },
    {
      content: "A card the session kept out of sight.",
      customType: "envoy-message",
      details: { envoyCard: "card-2" },
      display: false,
      id: "e6",
      timestamp: new Date(45).toISOString(),
      type: "custom_message",
    },
    {
      firstKeptEntryId: "e2",
      id: "e7",
      summary: "The conversation so far.",
      type: "compaction",
    },
    {
      id: "e8",
      message: {
        content: [{ text: "A line another input sent.", type: "text" }],
        role: "user",
        tag: "other-input",
        timestamp: 50,
      },
      type: "message",
    },
    {
      id: "e9",
      message: {
        content: [{ text: "Done.", type: "text" }],
        role: "assistant",
        timestamp: 60,
      },
      type: "message",
    },
  ];

  const resumedTurns = (sent: string) => [
    { dispatchMessageId: sent, id: `u10:${sent}`, role: "user" },
    { dispatchMessageId: undefined, id: "a20", role: "assistant" },
    { call: "call-1" },
    { dispatchMessageId: undefined, id: "c40:card-1", role: "user" },
    {
      dispatchMessageId: undefined,
      id: "e:omp:e6",
      parts: [
        { text: "Envoy notice:", type: "text" },
        { text: "A card the session kept out of sight.", type: "text" },
      ],
      role: "user",
    },
    { dispatchMessageId: undefined, id: "u50:other-input", role: "user" },
    { dispatchMessageId: undefined, id: "a60", role: "assistant" },
  ];

  test(
    "a session the host resumes at its start replays the turns its transcript holds",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-resumed-start"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const sent = "22222222-2222-4222-8222-222222222222";
      const transcript = resumedTranscript(sent);
      const base = sessionContext("ses_resumed");
      const resumed: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => transcript,
          getEntries: () => [...transcript, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_start")?.({}, resumed);

      expect(await viewerReplay("ses_resumed", "inbox-resumed-viewer")).toEqual(resumedTurns(sent));
      await fixture.handlers.get("session_shutdown")?.({}, resumed);
    })
  );

  test(
    "a resumed session's tool result keeps its output in the replay after the host prunes it",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-pruned-after-take-up"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const transcript = resumedTranscript("44444444-4444-4444-8444-444444444444");
      const base = sessionContext("ses_pruned_later");
      const resumed: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => transcript,
          getEntries: () => [...transcript, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_start")?.({}, resumed);
      const pruned = Object(transcript[4]);
      expect(Reflect.get(pruned, "id")).toBe("e4");
      Reflect.set(Reflect.get(pruned, "message"), "content", [
        { text: "[Superseded by a newer read of this file]", type: "text" },
      ]);

      const outputs = (await replayFrames("ses_pruned_later", "inbox-pruned-later-viewer")).flatMap(
        (frame) =>
          frame.kind === "tool-result"
            ? [z.object({ output: z.string() }).parse(frame.result).output]
            : []
      );
      expect(outputs).toEqual(["export {};"]);
      await fixture.handlers.get("session_shutdown")?.({}, resumed);
    })
  );

  test(
    "a session the host resumes by a switch replays its own transcript's turns alone",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-resumed-switch"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const left = sessionContext("ses_left");
      await fixture.handlers.get("session_start")?.({}, left);
      const leftTurn = "a turn of the session the host left";
      await fixture.handlers.get("message_end")?.(
        {
          message: {
            content: [{ text: leftTurn, type: "text" }],
            role: "assistant",
            timestamp: 5,
          },
        },
        left
      );
      const sent = "33333333-3333-4333-8333-333333333333";
      const transcript = resumedTranscript(sent);
      const base = sessionContext("ses_switched_to");
      const switched: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => transcript,
          getEntries: () => [...transcript, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_switch")?.({ reason: "resume" }, switched);

      expect(await viewerReplay("ses_switched_to", "inbox-switched-viewer")).toEqual(
        resumedTurns(sent)
      );
      await fixture.handlers.get("session_shutdown")?.({}, switched);
    })
  );

  test(
    "a session that starts fresh replays only the turns it records",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-fresh-start"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const base = sessionContext("ses_fresh");
      const fresh: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => [],
          getEntries: () => [],
        },
      };
      await fixture.handlers.get("session_start")?.({}, fresh);
      await fixture.handlers.get("message_end")?.(
        {
          message: {
            content: [{ text: "The first turn.", type: "text" }],
            role: "assistant",
            timestamp: 7,
          },
        },
        fresh
      );

      expect(await viewerReplay("ses_fresh", "inbox-fresh-viewer")).toEqual([
        { dispatchMessageId: undefined, id: "a7", role: "assistant" },
      ]);
      await fixture.handlers.get("session_shutdown")?.({}, fresh);
    })
  );

  test(
    "a session whose ring holds a turn recorded before its pass still replays its earlier turns",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-ring-before-the-pass"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const earlier = [
        {
          id: "e0",
          message: {
            content: [{ text: "A turn of its own, before the move.", type: "text" }],
            role: "assistant",
            timestamp: 10,
          },
          type: "message",
        },
      ];
      const base = sessionContext("ses_rolled_back");
      const rolledBack: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => earlier,
          getEntries: () => [...earlier, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_start")?.({}, rolledBack);
      await fixture.handlers.get("session_switch")?.(
        { reason: "new" },
        sessionContext("ses_other")
      );
      await fixture.handlers.get("message_end")?.(
        {
          message: {
            content: [{ text: "A turn after the move back.", type: "text" }],
            role: "assistant",
            timestamp: 20,
          },
        },
        rolledBack
      );
      await fixture.handlers.get("session_switch")?.({ reason: "new" }, rolledBack);

      expect(await viewerReplay("ses_rolled_back", "inbox-rolled-back-viewer")).toEqual([
        { dispatchMessageId: undefined, id: "a10", role: "assistant" },
        { dispatchMessageId: undefined, id: "a20", role: "assistant" },
      ]);
      await fixture.handlers.get("session_shutdown")?.({}, rolledBack);
    })
  );

  test(
    "a session taken up again while its ring is watched replays the turns the ring holds",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-filled-once"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const { historyMessages } = AGENT_STREAM_LIMITS;
      const say = (at: number) => ({
        content: [{ text: `turn ${at}`, type: "text" }],
        role: "assistant",
        timestamp: at,
      });
      const transcript = Array.from({ length: historyMessages }, (_, index) => ({
        id: `e${index}`,
        message: say(index + 1),
        type: "message",
      }));
      const base = sessionContext("ses_filled_once");
      const watched: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => transcript,
          getEntries: () => [...transcript, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_start")?.({}, watched);
      expect(await viewerReplay("ses_filled_once", "inbox-filled-first")).toHaveLength(
        historyMessages
      );
      await fixture.handlers.get("message_end")?.({ message: say(historyMessages + 1) }, watched);
      await fixture.handlers.get("session_switch")?.({ reason: "new" }, sessionContext("ses_away"));
      await fixture.handlers.get("session_switch")?.({ reason: "resume" }, watched);

      const replayed = await viewerReplay("ses_filled_once", "inbox-filled-again");
      expect(replayed).toHaveLength(historyMessages);
      expect(replayed.slice(0, 2).map((row) => ("id" in row ? row.id : row.call))).toEqual([
        "a2",
        "a3",
      ]);
      expect(replayed.at(-1)).toEqual({
        dispatchMessageId: undefined,
        id: `a${historyMessages + 1}`,
        role: "assistant",
      });
      await fixture.handlers.get("session_shutdown")?.({}, watched);
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "natsCredential is kept renewed for the connection's life, and the keeper stops at shutdown",
    inRow(async () => {
      const tokenFile = join(configDirectory, "projected-token");
      writeFileSync(tokenFile, `${MACHINE_IDENTITY_TOKEN}\n`);
      process.env.NATS_AUTH = "broker";
      process.env.AGENT_SECRETS_URL = "http://broker.test";
      process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
      process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
      const minted: string[] = [];
      globalThis.fetch = standInFetch(async (input, init) => {
        const request = requestOf(input, init);
        if (new URL(request.url).host !== "broker.test")
          return responseWithRegistration(input, init, []);
        const token = fixtureSecret("nats");
        minted.push(token);
        return Response.json({
          access_token: token,
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
          expires_in: 2,
        });
      });
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?nats-credential-keeper"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const stop = rowSessionShutdown(fixture, sessionContext("ses_kept"));
      await onPassClock(async (clock) => {
        const renewals = () => clock.armed.filter((ms) => ms === RENEWAL_DEADLINE_MS).length;
        let started = false;
        const starting = Promise.resolve(
          fixture.handlers.get("session_start")?.({}, sessionContext("ses_kept"))
        ).finally(() => {
          started = true;
        });
        await clock.wait(
          "the start's follow",
          () => natsState.timeline.includes("reconnect") || started
        );
        await clock.advance(1);
        await clock.waitOn("the start", starting);
        const [first] = minted;
        expect(first).toBeString();
        expect(natsState.presented[0]).toBe(first);
        natsState.timeline.length = 0;
        const before = natsState.presented.length;
        const begun = renewals();
        for (let step = 0; step < 20 && renewals() === begun; step += 1) await clock.advance(100);
        if (renewals() === begun) throw new Error("the keeper began no renewal in the token's 2 s");
        await clock.wait("the keeper's reconnect", () => natsState.timeline.includes("reconnect"));
        expect(natsState.presented.length).toBeGreaterThan(before);
        expect(natsState.presented.at(-1)).not.toBe(natsState.presented[before - 1]);
        await clock.waitOn("the shutdown", stop());
        const reconnects = natsState.timeline.filter((entry) => entry === "reconnect").length;
        const traded = minted.length;
        await clock.steps(10_000, 100);
        expect(natsState.timeline.filter((entry) => entry === "reconnect").length).toBe(reconnects);
        expect(minted).toHaveLength(traded);
      });
    })
  );

  test(
    "a broker token renewal that fails while the token in hand is live is logged with its count and shown in no pane, and the pane stays empty through lapse (R1: retryable, log only)",
    inRow(async () => {
      let grants = 0;
      const tokenFile = join(configDirectory, "projected-token");
      writeFileSync(tokenFile, `${MACHINE_IDENTITY_TOKEN}\n`);
      process.env.NATS_AUTH = "broker";
      process.env.AGENT_SECRETS_URL = "http://broker.test";
      process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
      process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
      globalThis.fetch = standInFetch(async (input, init) => {
        const request = requestOf(input, init);
        if (new URL(request.url).host !== "broker.test")
          return responseWithRegistration(input, init, []);
        await request.text();
        if (grants > 0) return new Response("the broker is away", { status: 503 });
        grants += 1;
        return Response.json({
          access_token: fixtureSecret("nats"),
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
          expires_in: 4,
        });
      });
      const logged: string[] = [];
      rowLogSink((entry) => {
        if (entry.level === "warn" && entry.message.includes("broker token")) {
          logged.push(entry.message);
        }
      });
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?nats-credential-renewal-routed"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const { context, notifications } = noticeContext("ses_renewal_routed");
      const stop = rowSessionShutdown(fixture, context);
      const shown = () => notifications.filter((message) => message.includes("broker token"));
      await onPassClock(async (clock) => {
        let started = false;
        const starting = Promise.resolve(
          fixture.handlers.get("session_start")?.({}, context)
        ).finally(() => {
          started = true;
        });
        await clock.wait(
          "the start's follow",
          () => natsState.timeline.includes("reconnect") || started
        );
        await clock.advance(1);
        await clock.waitOn("the start", starting);
        await clock.steppingUntil(
          "the first failed renewal's log line",
          () => logged.some((line) => line.includes("(1 renewal failed since ")),
          3_000,
          100
        );
        expect(shown(), "no pane notification while the token in hand is live").toEqual([]);
        const loggedBefore = logged.length;
        await clock.steps(5_000, 100);
        expect(logged.length, "the keeper keeps logging retries through lapse").toBeGreaterThan(
          loggedBefore
        );
        expect(
          shown(),
          "no pane notification even after lapse (R1: automatic retry through lapse produces no warning)"
        ).toEqual([]);
        await clock.waitOn("the shutdown", stop());
      });
    })
  );
});
