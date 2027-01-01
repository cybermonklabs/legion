import { describe, expect, spyOn, test } from "bun:test";
import { LISTENER_CALL_ATTEMPTS, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { messageFor } from "@legion/envoy-client/errors";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { rememberedTopics } from "@legion/envoy-client/stream-topics";
import {
  OUTAGE_MS,
  outageRunEnd,
  restoredAfter,
  retryGaps,
  type Sent,
  sentAfterRestored,
  Timeline,
  unresolvedName,
  WITHIN_MS,
} from "@legion/envoy-client/test/registration-outage";
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
import { claimRoleAgainOnBusy, roleClaimWords } from "@legion/pi-shared/legion-claim-core";
import { claimEnvoyRole } from "@legion/pi-shared/role-claim-bridge";
import { claimRefusedForStop } from "@legion/pi-shared/role-claim-stopping";
import { settled, until } from "@legion/test-fixtures/wait";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "../src/envoy-session";
import { peer } from "../test/consumer-delivery-session";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  followedTopics,
  onPassClock,
  type PiFixture,
  plainIntervals,
  routePlainIntervals,
  rowLogSink,
  rowProbe,
  sessionContext,
  settle,
  UNRACED_PASS_DEADLINE_MS,
  useExtensionHarness,
  useListenerRetryDelay,
  withEnvoyTimings,
} from "../test/extension-harness";
import {
  claimGranted,
  inRow,
  natsState,
  originalFetch,
  pushNatsStatus,
  response,
  responseWithRegistration,
  standInFetch,
  TEST_STREAM_ID,
} from "../test/listener-stand-in";
import { managedTimersStandIn, type SessionContext, type ToolResult } from "../test/stand-in-host";
import { followsIn } from "../test/stored-records";

useExtensionHarness();
useListenerRetryDelay(0);

const START_CADENCE_MS = 15_000;

type Answer = "accept" | "unreached" | "unavailable";

interface Registration {
  readonly sessionID: string;
  readonly topics: readonly string[];
}

interface Deleted {
  readonly sessionID: string;
  readonly afterSent: number;
}

interface OutageHost {
  readonly fixture: PiFixture;
  readonly context: SessionContext;
  readonly timeline: Timeline;
  readonly sent: readonly Sent[];
  readonly deleted: readonly Deleted[];
  readonly notes: readonly {
    readonly atMs: number;
    readonly message: string;
  }[];
  readonly warnings?: readonly string[];
  readonly switchTo: (id: string, reason?: "resume" | "new") => Promise<unknown>;
  readonly subscribe: (topics: readonly string[]) => Promise<unknown>;
  readonly start: () => Promise<unknown>;
  readonly activeIntervals: () => readonly number[];
  readonly run: (endsAt: () => number) => Promise<void>;
}

async function withOutageHost<T>(
  options: {
    readonly query: string;
    readonly firstID: string;
    readonly sessionFile?: string;
    readonly branch?: readonly unknown[];
    readonly transcripts?: boolean;
    readonly startMs: number;
    readonly answer: (
      registration: Registration,
      timeline: Timeline
    ) => Answer | Response | Promise<Answer | Response>;
    readonly other?: (
      url: URL,
      timeline: Timeline,
      init: RequestInit | undefined
    ) => Response | undefined | Promise<Response | undefined>;
  },
  body: (host: OutageHost) => Promise<T>
): Promise<T> {
  const timeline = new Timeline(options.startMs);
  const sent: Sent[] = [];
  const deleted: Deleted[] = [];
  const failedAttempts = new Map<string, number>();
  let hostID = options.firstID;
  globalThis.fetch = standInFetch(async (input, init) => {
    const url = new URL(input.toString());
    if (url.pathname !== "/v1/interests/subscribe") {
      if (init?.method === "DELETE" && url.pathname.startsWith("/v1/sessions/")) {
        deleted.push({
          sessionID: decodeURIComponent(url.pathname.slice("/v1/sessions/".length)),
          afterSent: sent.length,
        });
      }
      return (
        (await options.other?.(url, timeline, init)) ?? responseWithRegistration(input, init, {})
      );
    }
    const request = JSON.parse(String(init?.body));
    const registration: Registration = {
      sessionID: String(request.session_id),
      topics: Array.isArray(request.topics) ? request.topics : [],
    };
    const answer = await options.answer(registration, timeline);
    const atMs = timeline.now;
    if (answer instanceof Response) {
      sent.push({
        atMs,
        sessionID: registration.sessionID,
        accepted: answer.ok,
      });
      return answer;
    }
    if (answer === "accept") {
      failedAttempts.delete(registration.sessionID);
      sent.push({ atMs, sessionID: registration.sessionID, accepted: true });
      return responseWithRegistration(input, init, {});
    }
    const failed = failedAttempts.get(registration.sessionID) ?? 0;
    failedAttempts.set(registration.sessionID, failed + 1);
    if (failed % LISTENER_CALL_ATTEMPTS === 0) {
      sent.push({ atMs, sessionID: registration.sessionID, accepted: false });
    }
    if (answer === "unreached") throw unresolvedName();
    return Response.json({ error: "listener overloaded" }, { status: 503 });
  });
  const draws = spyOn(Math, "random").mockReturnValue(0);
  try {
    const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${options.query}`);
    const fixture = createPi();
    const notes: { atMs: number; message: string }[] = [];
    const transcripts = new Map<string, unknown[]>();
    const transcript = (): readonly unknown[] => [
      { type: "custom", customType: "session-note", data: {} },
      ...(transcripts.get(hostID) ?? []),
    ];
    const base = sessionContext(options.firstID);
    const intervals = new Map<symbol, number>();
    const intervalControls = {
      setInterval(run: () => void, everyMs: number) {
        const handle = Symbol();
        intervals.set(handle, everyMs);
        timeline.every(everyMs, () => {
          if (intervals.has(handle)) run();
        });
        return handle;
      },
      clearTimer(handle: symbol) {
        intervals.delete(handle);
      },
    };
    routePlainIntervals(intervalControls);
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getSessionId: () => hostID,
        getSessionFile: () => options.sessionFile,
        getBranch: () => (options.transcripts === true ? transcript() : (options.branch ?? [])),
        ...(options.transcripts === true ? { getEntries: transcript } : {}),
      },
      ...intervalControls,
      setTimeout: (run, delayMs) => {
        timeline.after(delayMs, () => void run());
      },
      ui: {
        ...base.ui,
        notify: (message) => notes.push({ atMs: timeline.now, message }),
      },
    };
    await envoyExtension(
      options.transcripts === true
        ? {
            ...fixture.pi,
            appendEntry: (customType, data) => {
              fixture.pi.appendEntry(customType, data);
              transcripts.set(hostID, [
                ...(transcripts.get(hostID) ?? []),
                { type: "custom", customType, data },
              ]);
            },
          }
        : fixture.pi
    );
    const host: OutageHost = {
      fixture,
      context,
      timeline,
      sent,
      deleted,
      notes,
      switchTo: async (id, reason) => {
        await fixture.handlers.get("session_before_switch")?.({ reason }, context);
        hostID = id;
        failedAttempts.delete(id);
        await fixture.handlers.get("session_switch")?.({ reason }, context);
      },
      subscribe: (topics) =>
        Promise.resolve(
          fixture.tools.find((tool) => tool.name === "envoy_subscribe")?.execute("", { topics })
        ),
      start: () => Promise.resolve(fixture.handlers.get("session_start")?.({}, context)),
      activeIntervals: () => [...intervals.values()],
      run: (endsAt) =>
        timeline.run(endsAt, async () => {
          await settle();
          await until(
            "the registration under way to send its last attempt",
            rowProbe(() =>
              [...failedAttempts].every(
                ([session, failed]) => session !== hostID || failed % LISTENER_CALL_ATTEMPTS === 0
              )
            )
          );
          await settle();
        }),
    };
    return await body(host);
  } finally {
    draws.mockRestore();
  }
}

const outageAnswer = (_registration: Registration, timeline: Timeline): Answer =>
  timeline.now >= 0 && timeline.now < OUTAGE_MS ? "unreached" : "accept";

async function registrationsThroughOutage(
  query: string,
  tickAtMs: number,
  events: readonly {
    readonly atMs: number;
    readonly run: (host: OutageHost) => unknown;
  }[] = []
): Promise<readonly Sent[]> {
  return withOutageHost(
    {
      query,
      firstID: `ses_${query.replaceAll("-", "_")}`,
      startMs: tickAtMs - SESSION_HEARTBEAT_MS,
      answer: outageAnswer,
    },
    async (host) => {
      for (const event of events) host.timeline.at(event.atMs, () => event.run(host));
      await host.start();
      await host.run(() => outageRunEnd(restoredAfter(host.sent)));
      return host.sent.filter((each) => each.atMs >= 0);
    }
  );
}

interface HeldRegistration {
  readonly at: () => number;
  readonly release: () => void;
}

interface ToolTopics {
  readonly host: OutageHost;
  readonly received: readonly Registration[];
  readonly unsubscribed: readonly string[];
  readonly hold: (topic: string, answer?: () => Answer | Response) => HeldRegistration;
  readonly answerAll: (topic: string, answer: Answer) => () => void;
  readonly tool: (name: string, parameters: Record<string, unknown>) => Promise<ToolResult>;
  readonly followed: () => Promise<readonly string[]>;
  readonly reconnect: () => Promise<readonly Registration[]>;
  readonly frame: (topic: string, label: string) => Promise<number>;
  readonly notices: (topic: string) => number;
  readonly remembered: () => readonly string[];
}

async function withToolTopics<T>(
  query: string,
  body: (session: ToolTopics) => Promise<T>,
  options: { readonly transcripts?: boolean } = {}
): Promise<T> {
  const id = `ses_${query.replaceAll("-", "_")}`;
  const received: Registration[] = [];
  const unsubscribed: string[] = [];
  const holds: {
    readonly topic: string;
    readonly answer: () => Answer | Response;
    readonly released: PromiseWithResolvers<void>;
    at: number;
  }[] = [];
  const answers = new Map<string, Answer>();
  let frames = 0;
  try {
    return await withOutageHost(
      {
        query,
        firstID: id,
        startMs: 0,
        transcripts: options.transcripts,
        answer: async (registration) => {
          received.push(registration);
          const held = holds.find(
            (each) => each.at === -1 && registration.topics.includes(each.topic)
          );
          if (held !== undefined) {
            held.at = received.length - 1;
            await held.released.promise;
            return held.answer();
          }
          for (const [topic, answer] of answers) {
            if (registration.topics.includes(topic)) return answer;
          }
          return "accept";
        },
        other: (url, _timeline, init) => {
          const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
          if (url.pathname === "/v1/interests/unsubscribe") {
            unsubscribed.push(...(Array.isArray(request.topics) ? request.topics : []));
            return response({});
          }
          if (url.pathname === "/v1/roles/set") {
            return claimGranted(String(request.session_id), String(request.role));
          }
          if (
            options.transcripts === true &&
            url.pathname.startsWith("/v1/interests/") &&
            (init?.method ?? "GET") === "GET"
          ) {
            return response({
              session_id: decodeURIComponent(url.pathname.slice("/v1/interests/".length)),
              machine_id: "test",
              dir: "/tmp",
              topics: [],
            });
          }
          return undefined;
        },
      },
      async (host) => {
        await host.start();
        const tool = (name: string, parameters: Record<string, unknown>) => {
          const found = host.fixture.tools.find((each) => each.name === name);
          if (found === undefined) throw new Error(`${name} was not registered`);
          return found.execute("", parameters);
        };
        const replies = (inbox: string) =>
          natsState.published
            .filter((published) => published.subject === inbox)
            .map((published) => new TextDecoder().decode(published.data));
        return body({
          host,
          received,
          unsubscribed,
          hold: (topic, answer = () => "accept") => {
            const held = {
              topic,
              answer,
              released: Promise.withResolvers<void>(),
              at: -1,
            };
            holds.push(held);
            return {
              at: () => held.at,
              release: () => held.released.resolve(),
            };
          },
          answerAll: (topic, answer) => {
            answers.set(topic, answer);
            return () => answers.delete(topic);
          },
          tool,
          followed: () => followedTopics(host.fixture.tools, host.context),
          reconnect: async () => {
            const before = received.length;
            pushNatsStatus("reconnect");
            await until(
              "the reconnect's registration",
              rowProbe(() => received.length > before)
            );
            await settle();
            return received.slice(before);
          },
          frame: async (topic, label) => {
            const relay = natsState.controls.get(
              deliverSubject(host.context.sessionManager.getSessionId())
            );
            if (relay === undefined) throw new Error("the session's relay subject was never open");
            frames += 1;
            const inbox = `_INBOX.relay.${query}.${frames}`;
            relay.push(JSON.stringify({ ...JSON.parse(peer(label)), topic }), inbox, {
              [RelayHeader.subject]: topic,
              [RelayHeader.streamSeq]: String(frames),
              [RelayHeader.streamID]: TEST_STREAM_ID,
              [RelayHeader.delivered]: "1",
              [RelayHeader.storedAt]: new Date().toISOString(),
            });
            const shown = () =>
              host.fixture.deliveries.filter(
                (delivery) =>
                  delivery.customType === "envoy-message" &&
                  delivery.content.includes(`peer message ${label}`)
              ).length;
            await until(
              `the frame on ${topic} to be shown or answered done`,
              rowProbe(() => shown() > 0 || replies(inbox).includes("done"))
            );
            return shown();
          },
          notices: (topic) =>
            [...host.fixture.entries.map((entry) => entry.data), ...host.fixture.deliveries].filter(
              (each) =>
                typeof each === "object" &&
                each !== null &&
                "content" in each &&
                typeof each.content === "string" &&
                each.content.includes("Envoy topics refused") &&
                each.content.includes(topic)
            ).length,
          remembered: () => rememberedTopics(followsIn(host.fixture.entries)?.topics),
        });
      }
    );
  } finally {
    for (const held of holds) held.released.resolve();
  }
}

const ROLE = "legion-controller";
const ROLE_TOPIC = "notifications.slack.*.C0ALERTS.message";

async function withRoleTopic<T>(body: () => Promise<T>): Promise<T> {
  const previous = process.env.ENVOY_ROLE_TOPICS;
  process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ [ROLE]: [ROLE_TOPIC] });
  try {
    return await body();
  } finally {
    if (previous === undefined) delete process.env.ENVOY_ROLE_TOPICS;
    else process.env.ENVOY_ROLE_TOPICS = previous;
  }
}

describe("envoy OMP extension", () => {
  describe("registrations while the listener's name does not resolve", () => {
    test.each([0, 14_000, 33_000])(
      "a heartbeat %p ms into the outage is followed by a registration accepted within 15 s of the name resolving again, and then by the heartbeat alone",
      (tickAtMs) =>
        inRow(async () => {
          const sent = await registrationsThroughOutage(`unreached-tick-${tickAtMs}`, tickAtMs);
          expect(sent[0]).toMatchObject({ atMs: tickAtMs, accepted: false });
          expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
          expect(sentAfterRestored(sent)).toEqual([tickAtMs + SESSION_HEARTBEAT_MS]);
        })()
    );

    test(
      "a session whose registration reached no listener does not show a warning, registers again within 15 s, and never says it waits for every heartbeat",
      inRow(() =>
        withOutageHost(
          {
            query: "unreached-words",
            firstID: "ses_unreached_words",
            startMs: -SESSION_HEARTBEAT_MS,
            answer: outageAnswer,
          },
          async (host) => {
            await host.start();
            await host.run(() => restoredAfter(host.sent) ?? OUTAGE_MS + SESSION_HEARTBEAT_MS);
            const lines = (text: string) =>
              host.notes.map(({ message }) => message).filter((message) => message.includes(text));
            expect(lines("inbound messages are unavailable")).toHaveLength(0);
            expect(lines("registry heartbeat failed")).toHaveLength(0);
            expect(lines("every heartbeat")).toEqual([]);
          }
        )
      )
    );

    test(
      "a reconnect's registration that reached no listener is retried within 15 s, not left to the next heartbeat",
      inRow(async () => {
        const sent = await registrationsThroughOutage("unreached-reconnect", -1_000, [
          { atMs: 34_000, run: () => pushNatsStatus("reconnect") },
        ]);
        expect(sent[0]).toMatchObject({ atMs: 34_000, accepted: false });
        expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        expect(sentAfterRestored(sent)).toEqual([89_000]);
      })
    );

    test(
      "a session switch whose registration reached no listener is retried within 15 s, not left to the next heartbeat",
      inRow(async () => {
        const sent = await registrationsThroughOutage("unreached-switch", -1_000, [
          { atMs: 34_000, run: (host) => host.switchTo("ses_switched") },
        ]);
        expect(sent[0]).toEqual({
          atMs: 34_000,
          sessionID: "ses_switched",
          accepted: false,
        });
        expect(restoredAfter(sent, "ses_switched")).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        expect(sentAfterRestored(sent)).toEqual([89_000]);
      })
    );

    test(
      "registrations that reach no listener share one retry, whichever path sent them",
      inRow(async () => {
        const sent = await registrationsThroughOutage("unreached-one-retry", 0, [
          { atMs: 2_000, run: () => pushNatsStatus("reconnect") },
        ]);
        expect(sent.filter((each) => each.atMs === 2_000)).toEqual([
          expect.objectContaining({ accepted: false }),
        ]);
        const restored = restoredAfter(sent) ?? Number.POSITIVE_INFINITY;
        expect(restored).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        const gaps = retryGaps(
          sent
            .filter((each) => each.atMs !== 2_000 && each.atMs <= restored)
            .map(({ atMs }) => atMs)
        );
        expect(gaps.every((gap, index) => gap > 0 && gap >= (gaps[index - 1] ?? 0))).toBe(true);
        expect(Math.max(...gaps)).toBeLessThanOrEqual(WITHIN_MS);
        expect(sentAfterRestored(sent)).toEqual([SESSION_HEARTBEAT_MS]);
      })
    );

    test(
      "a session whose first registration at its start reaches no listener is registered within 15 s of the name resolving, sooner than its start's own cadence, and then by the heartbeat alone",
      inRow(async () => {
        const sent = await registrationsThroughOutage("unreached-at-start", SESSION_HEARTBEAT_MS);
        expect(sent[0]).toMatchObject({ atMs: 0, accepted: false });
        const restored = restoredAfter(sent) ?? Number.POSITIVE_INFINITY;
        expect(restored).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        expect(restored).toBeLessThan(START_CADENCE_MS * Math.ceil(OUTAGE_MS / START_CADENCE_MS));
        expect(sentAfterRestored(sent)).toEqual([SESSION_HEARTBEAT_MS]);
      })
    );

    test(
      "a registration a reconnect has accepted drops the retry the session owed, and the heartbeat alone follows",
      inRow(async () => {
        const sent = await registrationsThroughOutage("unreached-accepted-elsewhere", 30_000, [
          { atMs: 36_000, run: () => pushNatsStatus("reconnect") },
        ]);
        expect(restoredAfter(sent)).toBe(36_000);
        expect(sentAfterRestored(sent)).toEqual([120_000]);
      })
    );

    async function heldAcrossSwitch(
      query: string,
      heldAnswer: (registration: Registration) => Response | undefined
    ) {
      const SLOW = "notifications.team.slow";
      const A = `ses_${query.replaceAll("-", "_")}_a`;
      const B = `ses_${query.replaceAll("-", "_")}_b`;
      const release = Promise.withResolvers<void>();
      let held = false;
      return withOutageHost(
        {
          query,
          firstID: A,
          startMs: -1_000 - SESSION_HEARTBEAT_MS,
          answer: async (registration, timeline) => {
            if (registration.topics.includes(SLOW) && !held) {
              held = true;
              await release.promise;
              return heldAnswer(registration) ?? "accept";
            }
            if (registration.sessionID === B) return outageAnswer(registration, timeline);
            return "accept";
          },
        },
        async (host) => {
          await host.start();
          host.timeline.at(33_000, () => {
            void host.subscribe([SLOW]);
          });
          host.timeline.at(34_000, () => {
            void host.switchTo(B);
          });
          host.timeline.at(OUTAGE_MS - 500, () => release.resolve());
          await host.run(() => outageRunEnd(restoredAfter(host.sent, B)));
          return { sent: host.sent, notes: host.notes, B };
        }
      );
    }

    test(
      "the session the host switched to is retried and registered within 15 s of the listener's return, though a registration of the session it left was held across the switch and accepted after it",
      inRow(async () => {
        const { sent, notes, B } = await heldAcrossSwitch("held-across-switch", () => undefined);
        const restored = restoredAfter(sent, B) ?? Number.POSITIVE_INFINITY;
        expect(sent.find((each) => each.sessionID === B)).toMatchObject({
          accepted: false,
        });
        expect(restored).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
        expect(
          notes
            .filter(({ message }) => message.includes("inbound messages are back"))
            .every(({ atMs }) => atMs >= restored)
        ).toBe(true);
      })
    );

    test(
      "the session the host switched to is retried and registered within 15 s of the listener's return, though a registration of the session it left, held across the switch, was refused a topic for its project and sent again",
      inRow(async () => {
        const { sent, B } = await heldAcrossSwitch("project-resend-across-switch", () =>
          Response.json(projectRefusal(["notifications.team.slow"], "topic_not_in_project"), {
            status: 403,
          })
        );
        expect(sent.find((each) => each.sessionID === B)).toMatchObject({
          accepted: false,
        });
        expect(restoredAfter(sent, B)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS);
      })
    );

    test(
      "a start whose first pass ran out of time while its registration was in flight registers once that registration reaches no listener, before the start's own cadence comes round",
      inRow(() =>
        withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, async () => {
          const release = Promise.withResolvers<void>();
          let attempts = 0;
          await withOutageHost(
            {
              query: "start-pass-expired",
              firstID: "ses_start_pass_expired",
              startMs: 0,
              answer: async () => {
                attempts += 1;
                if (attempts === 1) await release.promise;
                return attempts <= LISTENER_CALL_ATTEMPTS ? "unreached" : "accept";
              },
            },
            async (host) => {
              await host.start();
              expect(
                host.notes.filter(({ message }) =>
                  message.includes("this session is not registered")
                )
              ).toHaveLength(0);
              release.resolve();
              await until(
                "the held registration's last attempt",
                rowProbe(() => attempts >= LISTENER_CALL_ATTEMPTS)
              );
              await settle();
              await host.run(() => START_CADENCE_MS - 1);
              expect(host.sent[0]).toMatchObject({
                atMs: 0,
                accepted: false,
              });
              expect(
                host.sent.find((each) => each.accepted)?.atMs ?? Number.POSITIVE_INFINITY
              ).toBeLessThan(START_CADENCE_MS);
            }
          );
        })
      )
    );

    test(
      "a start that meets a 503 is registered on its own 15 s cadence, within 15 s of the listener's return, and the 503 owes nothing",
      inRow(async () => {
        const BACK_MS = 20_000;
        await withOutageHost(
          {
            query: "start-unavailable",
            firstID: "ses_start_unavailable",
            startMs: 0,
            answer: (_registration, timeline) =>
              timeline.now < BACK_MS ? "unavailable" : "accept",
          },
          async (host) => {
            await host.start();
            expect(host.activeIntervals()).toContain(START_CADENCE_MS);
            await host.run(() => SESSION_HEARTBEAT_MS - 1);
            expect(host.activeIntervals()).not.toContain(START_CADENCE_MS);
            expect(host.sent).toEqual([
              { atMs: 0, sessionID: "ses_start_unavailable", accepted: false },
              {
                atMs: START_CADENCE_MS,
                sessionID: "ses_start_unavailable",
                accepted: false,
              },
              {
                atMs: START_CADENCE_MS * 2,
                sessionID: "ses_start_unavailable",
                accepted: true,
              },
            ]);
            expect(START_CADENCE_MS * 2 - BACK_MS).toBeLessThanOrEqual(WITHIN_MS);
            expect(
              host.notes.filter(({ message }) => message === "envoy: this session is registered")
            ).toEqual([]);
          }
        );
      })
    );

    test(
      "a start that failed to register shows a wakeup in the host's pendingWork() until its retry registers, and none after",
      inRow(async () => {
        let available = false;
        globalThis.fetch = standInFetch((input, init) =>
          !available && new URL(input.toString()).pathname === "/v1/interests/subscribe"
            ? Response.json({ error: "listener overloaded" }, { status: 503 })
            : responseWithRegistration(input, init, {})
        );
        const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?start-wakeup");
        const fixture = createPi();
        const host = managedTimersStandIn();
        const notes: string[] = [];
        const base = sessionContext("ses_start_wakeup");
        // A settled host takes the outage's notices at once, so the retry is all the start owes.
        const context: SessionContext = {
          ...base,
          ...host,
          isIdle: () => true,
          hasPendingMessages: () => false,
          ui: { ...base.ui, notify: (message) => notes.push(message) },
        };
        const registered: string[] = [];
        const stopSink = rowLogSink(({ level, message }) => {
          if (level === "info" && message === REGISTERED_NOTE) registered.push(message);
        });
        try {
          await envoyExtension(fixture.pi);
          await fixture.handlers.get("session_start")?.({}, context);
          expect(registered).toHaveLength(0);
          expect(notes).not.toContain(REGISTERED_NOTE);
          expect(host.live()).toContain(`every ${START_CADENCE_MS} ms`);
          expect(host.pendingWork().earliestWakeup).not.toBeNull();

          available = true;
          host.tick();
          await until(
            "the start's retry to register",
            rowProbe(() => registered.length > 0)
          );
          for (let round = 0; round < 3; round += 1) {
            host.runTimeouts();
            await settle();
          }
          expect(registered).toEqual([REGISTERED_NOTE]);
          expect(notes).not.toContain(REGISTERED_NOTE);
          expect(host.live()).toEqual([]);
          expect(host.pendingWork().earliestWakeup).toBeNull();
          expect(plainIntervals()).toHaveLength(1);
        } finally {
          stopSink();
        }
      })
    );

    test(
      "a completed initial pass with no role decision needs no startup recovery cadence",
      inRow(() =>
        withOutageHost(
          {
            query: "start-completed-false",
            firstID: "ses_start_completed_false",
            branch: [{}],
            startMs: 0,
            answer: () => "accept",
            other: (url) =>
              url.pathname.startsWith("/v1/interests/")
                ? Response.json({ error: "listener overloaded" }, { status: 503 })
                : undefined,
          },
          async (host) => {
            await host.start();
            await host.run(() => START_CADENCE_MS * 2);
            expect(host.sent).toEqual([
              {
                atMs: 0,
                sessionID: "ses_start_completed_false",
                accepted: true,
              },
            ]);
            expect(host.notes).toEqual([]);
          }
        )
      )
    );

    test(
      "a start abandoned at its role move keeps its completed-pass recovery, not ending on an independent acceptance",
      inRow(async () => {
        const id = "ses_start_role_move";
        const role = "legion-controller";
        const released = Promise.withResolvers<void>();
        process.env.ENVOY_SESSION_ROLE = role;
        process.env.ENVOY_SESSION_ROLE_SESSION = id;
        try {
          await withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, () =>
            withOutageHost(
              {
                query: "start-role-move",
                firstID: id,
                startMs: 0,
                answer: (_registration, timeline) =>
                  timeline.now < 1_000
                    ? "accept"
                    : Response.json({ error: "refused" }, { status: 400 }),
                other: async (url) => {
                  if (url.pathname !== "/v1/roles/set") return undefined;
                  await released.promise;
                  return claimGranted(id, role);
                },
              },
              async (host) => {
                await host.start();
                released.resolve();
                await settle();
                host.timeline.at(500, () => pushNatsStatus("reconnect"));
                await host.run(() => START_CADENCE_MS);
                expect(host.sent).toContainEqual({
                  atMs: 500,
                  sessionID: id,
                  accepted: true,
                });
                expect(
                  host.sent.filter((registration) => registration.atMs === START_CADENCE_MS)
                ).toEqual([
                  { atMs: START_CADENCE_MS, sessionID: id, accepted: false },
                  { atMs: START_CADENCE_MS, sessionID: id, accepted: false },
                ]);
              }
            )
          );
        } finally {
          released.resolve();
          delete process.env.ENVOY_SESSION_ROLE;
          delete process.env.ENVOY_SESSION_ROLE_SESSION;
        }
      })
    );

    test(
      "a start's pass that the host's switch refused says nothing about being registered, and the start ends at the first pass that registers",
      inRow(async () => {
        const ACCEPT_FROM_MS = 40_000;
        const hold = Promise.withResolvers<void>();
        let holding = false;
        await withOutageHost(
          {
            query: "start-refused-pass",
            firstID: "ses_start_refused_a",
            startMs: 0,
            answer: async (_registration, timeline) => {
              if (timeline.now === START_CADENCE_MS && !holding) {
                holding = true;
                await hold.promise;
              }
              return timeline.now < ACCEPT_FROM_MS ? "unavailable" : "accept";
            },
          },
          async (host) => {
            await host.start();
            host.timeline.at(START_CADENCE_MS + 1_000, async () => {
              const switched = host.switchTo("ses_start_refused_b");
              hold.resolve();
              await switched;
            });
            await host.run(() => SESSION_HEARTBEAT_MS - 1);
            const accepted = host.sent.find((each) => each.accepted);
            expect(accepted).toEqual({
              atMs: START_CADENCE_MS * 3,
              sessionID: "ses_start_refused_b",
              accepted: true,
            });
            expect(
              host.notes.filter(({ message }) => message === "envoy: this session is registered")
            ).toEqual([]);
          }
        );
      })
    );

    test(
      "a start that failed at its registration sends nothing more once a short retry's registration is accepted while the start's pass waits",
      inRow(async () => {
        const HELD_AT_MS = 7_500;
        const hold = Promise.withResolvers<void>();
        let held = false;
        await withOutageHost(
          {
            query: "start-after-retry-accepted",
            firstID: "ses_start_after_retry",
            startMs: 0,
            answer: async (_registration, timeline) => {
              if (timeline.now === HELD_AT_MS && !held) {
                held = true;
                await hold.promise;
                return "accept";
              }
              return timeline.now < HELD_AT_MS ? "unreached" : "accept";
            },
          },
          async (host) => {
            await host.start();
            host.timeline.at(START_CADENCE_MS + 1_000, () => hold.resolve());
            await host.run(() => START_CADENCE_MS * 2);
            expect(host.sent.filter((each) => each.accepted)).toEqual([
              {
                atMs: START_CADENCE_MS + 1_000,
                sessionID: "ses_start_after_retry",
                accepted: true,
              },
            ]);
            expect(
              host.notes.filter(({ message }) => message === "envoy: this session is registered")
            ).toEqual([]);
          }
        );
      })
    );

    test(
      "a pass's registration refused a topic for its project after the host left its session is not sent again",
      inRow(async () => {
        const SLOW = "notifications.team.slow";
        const A = "ses_pass_resend_a";
        const release = Promise.withResolvers<void>();
        let holdNext = false;
        await withOutageHost(
          {
            query: "pass-resend-after-switch",
            firstID: A,
            startMs: -SESSION_HEARTBEAT_MS + 10_000,
            answer: async (registration) => {
              if (holdNext && registration.sessionID === A && registration.topics.includes(SLOW)) {
                holdNext = false;
                await release.promise;
                return Response.json(projectRefusal([SLOW], "topic_not_in_project"), {
                  status: 403,
                });
              }
              return "accept";
            },
          },
          async (host) => {
            await host.start();
            host.timeline.at(5_000, () => host.subscribe([SLOW]));
            host.timeline.at(9_000, () => {
              holdNext = true;
            });
            host.timeline.at(11_000, () => {
              const switched = host.switchTo("ses_pass_resend_b");
              release.resolve();
              return switched;
            });
            await host.run(() => 20_000);
            expect(
              host.sent
                .filter((each) => each.sessionID === A && each.atMs >= 10_000)
                .map(({ atMs, accepted }) => ({ atMs, accepted }))
            ).toEqual([{ atMs: 11_000, accepted: false }]);
          }
        );
      })
    );

    test.each(["resume", "new"] as const)(
      "a tool's in-flight registration keeps its topics and result in its visit after a %s switch, with no project-refusal resend after DELETE",
      (reason) =>
        inRow(async () => {
          const SLOW = "notifications.team.slow";
          const A = "ses_fenced_resend_a";
          const B = "ses_fenced_resend_b";
          const release = Promise.withResolvers<void>();
          const received: Registration[] = [];
          let held = false;
          let subscribed: Promise<unknown> | undefined;
          await withOutageHost(
            {
              query: `fenced-resend-${reason}`,
              firstID: A,
              startMs: 0,
              answer: async (registration) => {
                received.push(registration);
                if (registration.sessionID === A && registration.topics.includes(SLOW) && !held) {
                  held = true;
                  await release.promise;
                  return Response.json(projectRefusal([SLOW], "topic_not_in_project"), {
                    status: 403,
                  });
                }
                return "accept";
              },
            },
            async (host) => {
              await host.start();
              host.timeline.at(1_000, () => {
                subscribed = host.subscribe([SLOW]);
              });
              host.timeline.at(2_000, async () => {
                const switched = host.switchTo(B, reason);
                await settle();
                release.resolve();
                await switched;
              });
              await host.run(() => 10_000);
              expect(
                host.sent
                  .filter((each) => each.sessionID === A && each.atMs >= 1_000)
                  .map(({ atMs, accepted }) => ({ atMs, accepted }))
              ).toEqual([{ atMs: 2_000, accepted: false }]);
              expect(await subscribed).toMatchObject({
                details: { added: [], registration_error: expect.any(String) },
              });
              const next = received.filter(({ sessionID }) => sessionID === B);
              expect(next.length).toBeGreaterThan(0);
              expect(next.every(({ topics }) => !topics.includes(SLOW))).toBe(true);
            }
          );
        })()
    );

    test.each(["resume", "new"] as const)(
      "a retryable failure does not retry after a %s switch (fenced), but does retry without a switch",
      (reason) =>
        inRow(async () => {
          const A = "ses_fenced_retry_a";
          const B = "ses_fenced_retry_b";

          const hold = Promise.withResolvers<void>();
          let aCount = 0;
          await withOutageHost(
            {
              query: `fenced-retry-${reason}`,
              firstID: A,
              startMs: 0,
              answer: async (registration) => {
                if (registration.sessionID === A) {
                  aCount += 1;
                  if (aCount === 1) {
                    await hold.promise;
                    return "unavailable";
                  }
                  return "accept";
                }
                return "accept";
              },
            },
            async (host) => {
              const started = host.start();
              await until(
                "A's first registration to be held",
                rowProbe(() => aCount >= 1)
              );
              const switched = host.switchTo(B, reason);
              await settle();
              hold.resolve();
              await Promise.all([started, switched]);
              await host.run(() => 10_000);
              expect(aCount).toBe(1);
              expect(host.sent.filter((s) => s.sessionID === B && s.accepted)).not.toHaveLength(0);
            }
          );

          let unswitchedCount = 0;
          await withOutageHost(
            {
              query: `unfenced-retry-${reason}`,
              firstID: A,
              startMs: 0,
              answer: async (registration) => {
                if (registration.sessionID === A) {
                  unswitchedCount += 1;
                  if (unswitchedCount === 1) return "unavailable";
                }
                return "accept";
              },
            },
            async (host) => {
              await host.start();
              await host.run(() => 10_000);
              expect(unswitchedCount).toBeGreaterThan(1);
            }
          );
        })()
    );

    test.each(["resume", "new", "stay"] as const)(
      "a tool queued behind a heartbeat keeps its topic out of the next visit after %s",
      (reason) =>
        inRow(async () => {
          const topic = "notifications.team.queued";
          const A = "ses_queued_tool_a";
          const B = "ses_queued_tool_b";
          const release = Promise.withResolvers<void>();
          const received: Registration[] = [];
          let held = false;
          let subscribed: Promise<unknown> | undefined;
          await withOutageHost(
            {
              query: `queued-tool-${reason}`,
              firstID: A,
              startMs: 1_000 - SESSION_HEARTBEAT_MS,
              answer: async (registration, timeline) => {
                received.push(registration);
                if (timeline.now === 1_000 && !held) {
                  held = true;
                  await release.promise;
                }
                if (registration.sessionID === A && registration.topics.includes(topic)) {
                  return Response.json(projectRefusal([topic], "topic_not_in_project"), {
                    status: 403,
                  });
                }
                return "accept";
              },
            },
            async (host) => {
              await host.start();
              host.timeline.at(1_100, () => {
                subscribed = host.subscribe([topic]);
              });
              host.timeline.at(1_200, () => {
                if (reason !== "stay") void host.switchTo(B, reason);
              });
              host.timeline.at(1_300, () => release.resolve());
              await host.run(() => 10_000);
              expect(await subscribed).toMatchObject({
                details:
                  reason === "stay"
                    ? { added: [], refused: [{ topic, reason: "topic_not_in_project" }] }
                    : { added: [], registration_error: expect.any(String) },
              });
              if (reason !== "stay") {
                const next = received.filter(({ sessionID }) => sessionID === B);
                expect(next.length).toBeGreaterThan(0);
                expect(next.every(({ topics }) => !topics.includes(topic))).toBe(true);
              }
            }
          );
        })()
    );

    test.each(["accept", "unavailable"] as const)(
      "a tool's topic stays followed and is carried by the session's later registrations, whether its own registration is accepted or answered 503: %s",
      (answer) =>
        inRow(async () => {
          const topic = "notifications.team.staged";
          const received: {
            readonly atMs: number;
            readonly topics: readonly string[];
          }[] = [];
          let subscribed: Promise<unknown> | undefined;
          await withOutageHost(
            {
              query: `staged-tool-${answer}`,
              firstID: "ses_staged_tool",
              startMs: 0,
              answer: (registration, timeline) => {
                received.push({
                  atMs: timeline.now,
                  topics: registration.topics,
                });
                return registration.topics.includes(topic) && timeline.now === 1_000
                  ? answer
                  : "accept";
              },
            },
            async (host) => {
              await host.start();
              host.timeline.at(1_000, () => {
                subscribed = host.subscribe([topic]);
              });
              host.timeline.at(2_000, () => pushNatsStatus("reconnect"));
              await host.run(() => 3_000);
              expect(await subscribed).toMatchObject({
                details:
                  answer === "accept"
                    ? { added: [topic] }
                    : { added: [topic], registration_error: expect.any(String) },
              });
              const later = received.filter(({ atMs }) => atMs >= 2_000);
              expect(later.length).toBeGreaterThan(0);
              expect(later.every(({ topics }) => topics.includes(topic))).toBe(true);
            }
          );
        })()
    );

    test(
      "a start that failed at its registration ends at an acceptance of the session after it came back to it, never at one from before the host left it",
      inRow(async () => {
        const A = "ses_start_return_a";
        const B = "ses_start_return_b";
        let acceptA = false;
        await withOutageHost(
          {
            query: "start-return",
            firstID: A,
            startMs: 0,
            answer: () => (acceptA ? "accept" : "unavailable"),
          },
          async (host) => {
            await host.start();
            host.timeline.at(1_000, () => {
              acceptA = true;
              pushNatsStatus("reconnect");
            });
            host.timeline.at(2_000, () => {
              acceptA = false;
              return host.switchTo(B);
            });
            host.timeline.at(3_000, () => host.switchTo(A));
            await host.run(() => START_CADENCE_MS);
            const registered = () =>
              host.notes.filter(({ message }) => message === "envoy: this session is registered");
            expect(host.sent.filter((each) => each.accepted).map(({ atMs }) => atMs)).toEqual([
              1_000,
            ]);
            expect(registered()).toEqual([]);

            acceptA = true;
            await host.run(() => START_CADENCE_MS * 2);
            expect(registered()).toEqual([]);
          }
        );
      })
    );

    test.each(["accept", "unavailable"] as const)(
      "a start whose initial %s answer waits across a departure and return registers the new visit after its DELETE, keeping startup recovery until acceptance",
      (initialAnswer) =>
        inRow(async () => {
          const A = "ses_held_start_a";
          const release = Promise.withResolvers<void>();
          let holding = true;
          let attempts = 0;
          await withOutageHost(
            {
              query: `held-start-return-${initialAnswer}`,
              firstID: A,
              startMs: 0,
              answer: async (registration, timeline) => {
                if (holding && registration.sessionID === A) {
                  attempts += 1;
                  if (attempts === (initialAnswer === "accept" ? 1 : LISTENER_CALL_ATTEMPTS)) {
                    holding = false;
                    await release.promise;
                    if (initialAnswer === "unavailable") {
                      return Response.json({ error: "listener overloaded" }, { status: 503 });
                    }
                  }
                  return initialAnswer;
                }
                return initialAnswer === "unavailable" && timeline.now < 20_000
                  ? "unavailable"
                  : "accept";
              },
            },
            async (host) => {
              const started = host.start();
              await until(
                "the start's registration to reach the listener",
                rowProbe(() => !holding)
              );
              const left = host.switchTo("ses_held_start_b");
              await settle();
              const returned = host.switchTo(A);
              await settle();
              release.resolve();
              await Promise.all([started, left, returned]);
              await host.run(() => START_CADENCE_MS * 2);
              await settle();
              const deleted = host.deleted.filter((each) => each.sessionID === A).at(-1);
              expect(deleted).toBeDefined();
              expect(
                host.sent
                  .slice(deleted?.afterSent)
                  .filter((each) => each.sessionID === A && each.accepted)
              ).not.toEqual([]);
              expect(
                host.notes.filter(({ message }) => message.includes("holds no relay subject"))
              ).toEqual([]);
            }
          );
        })()
    );

    test(
      "a start that first failed does not end on its held pass's old acceptance after the host left and returned; it ends on the next visit's acceptance",
      inRow(async () => {
        const A = "ses_retry_start_return_a";
        const release = Promise.withResolvers<void>();
        let holding = false;
        await withOutageHost(
          {
            query: "retry-start-return",
            firstID: A,
            startMs: 0,
            answer: async (_registration, timeline) => {
              if (timeline.now === START_CADENCE_MS && !holding) {
                holding = true;
                await release.promise;
                return "accept";
              }
              return timeline.now < START_CADENCE_MS * 2 ? "unavailable" : "accept";
            },
          },
          async (host) => {
            await host.start();
            host.timeline.at(16_000, async () => {
              void host.switchTo("ses_retry_start_return_b");
              await settle();
            });
            host.timeline.at(17_000, async () => {
              void host.switchTo(A);
              await settle();
            });
            host.timeline.at(18_000, () => release.resolve());
            await host.run(() => START_CADENCE_MS * 2 - 1);
            expect(
              host.notes.filter(({ message }) => message === "envoy: this session is registered")
            ).toEqual([]);
            await host.run(() => START_CADENCE_MS * 2);
            expect(
              host.notes.filter(({ message }) => message === "envoy: this session is registered")
            ).toEqual([]);
            expect(
              host.notes.filter(({ message }) => message.includes("holds no relay subject"))
            ).toEqual([]);
          }
        );
      })
    );

    async function roleTickHost(
      query: string,
      events: (host: OutageHost, failRoleRead: () => void) => void
    ): Promise<OutageHost> {
      const role = "legion-controller";
      const id = `ses_${query.replaceAll("-", "_")}`;
      const failed = Promise.withResolvers<void>();
      let captured: OutageHost | undefined;
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });
      await withOutageHost(
        {
          query,
          firstID: id,
          startMs: 1_000 - SESSION_HEARTBEAT_MS,
          answer: (_registration, timeline) =>
            timeline.now > 1_000 && timeline.now < 21_000 ? "unreached" : "accept",
          other: async (url, timeline) => {
            if (url.pathname === "/v1/roles/set") return claimGranted(id, role);
            if (url.pathname !== `/v1/roles/${role}`) return undefined;
            if (timeline.now >= 1_000 && timeline.now < 2_000) {
              await failed.promise;
              return Response.json({ error: "listener overloaded" }, { status: 503 });
            }
            return response({ role, holder: id, last_seen: 1 });
          },
        },
        async (host) => {
          const extended: OutageHost = { ...host, warnings };
          captured = extended;
          await host.start();
          await host.fixture.tools
            .find((tool) => tool.name === "envoy_role_set")
            ?.execute("", { role });
          events(extended, () => {
            failed.resolve();
          });
          await host.run(() => 21_000 + 1_000);
        }
      );
      stopSink();
      if (captured === undefined) throw new Error("the outage host never ran");
      return captured;
    }

    const tickFailed = (host: OutageHost) =>
      until(
        "the tick to fail at its role read",
        rowProbe(() =>
          host.warnings !== undefined
            ? host.warnings.some((m) => m.includes("registry heartbeat failed"))
            : host.sent.some(({ atMs, accepted }) => atMs >= 1_000 && !accepted)
        )
      );

    test(
      "an interval tick that fails after its registration, at its role read, drops the short retry a reconnect's registration that reached nothing owed, and nothing is sent until the extra tick",
      inRow(async () => {
        const host = await roleTickHost("tick-role-read-after-reconnect", (each, failRoleRead) => {
          each.timeline.at(1_100, () => pushNatsStatus("reconnect"));
          each.timeline.at(1_200, () => {
            failRoleRead();
            return tickFailed(each);
          });
        });
        expect(
          host.sent
            .filter((each) => each.atMs >= 1_000)
            .map(({ atMs, accepted }) => ({ atMs, accepted }))
        ).toEqual([
          { atMs: 1_000, accepted: true },
          { atMs: 1_100, accepted: false },
          { atMs: 21_200, accepted: true },
        ]);
      })
    );

    test.each([false, true])(
      "after a retry waits for a child's removal, a tick's failure cancels only that retry, keeping an independent caller when present: %p",
      (independent) =>
        inRow(async () => {
          const id = `ses_child_removal_retry_${independent}`;
          const role = "legion-controller";
          const childTopic = "notifications.team.child";
          const removed = Promise.withResolvers<void>();
          const roleRead = Promise.withResolvers<void>();
          let removalStarted = false;
          let subscribed: Promise<unknown> | undefined;
          const warnings: string[] = [];
          const stopSink = rowLogSink((entry) => {
            if (entry.level === "warn") warnings.push(entry.message);
          });
          await withOutageHost(
            {
              query: `child-removal-retry-${independent}`,
              firstID: id,
              sessionFile: `/tmp/${id}.jsonl`,
              startMs: 1_000 - SESSION_HEARTBEAT_MS,
              answer: (_registration, timeline) =>
                timeline.now >= 1_100 && timeline.now < 2_000 ? "unreached" : "accept",
              other: async (url, timeline) => {
                if (url.pathname === "/v1/interests/unsubscribe") {
                  removalStarted = true;
                  await removed.promise;
                  return response({});
                }
                if (url.pathname === "/v1/roles/set") return claimGranted(id, role);
                if (url.pathname !== `/v1/roles/${role}`) return undefined;
                if (timeline.now >= 1_000 && timeline.now < 2_000) {
                  await roleRead.promise;
                  return Response.json({ error: "listener overloaded" }, { status: 503 });
                }
                return response({ role, holder: id, last_seen: 1 });
              },
            },
            async (host) => {
              const extended: OutageHost = { ...host, warnings };
              await host.start();
              await host.fixture.tools
                .find((tool) => tool.name === "envoy_role_set")
                ?.execute("", { role });
              const relay = resolveSubagentTopicRelay(`/tmp/${id}/Scout.jsonl`, "ses_child");
              if (relay === undefined) throw new Error("the parent has no child topic relay");
              const target: SubagentTopicTarget = {
                topics: new Map(),
                open: () => true,
                deliver: () => undefined,
              };
              await relay.subscribe(target, [childTopic]);
              host.timeline.at(1_100, () => pushNatsStatus("reconnect"));
              host.timeline.at(1_200, async () => {
                void relay.unsubscribe(target, [childTopic]);
                await until(
                  "the child's removal to reach the listener",
                  rowProbe(() => removalStarted)
                );
              });
              host.timeline.at(1_700, () => {
                if (independent) subscribed = host.subscribe(["notifications.team.independent"]);
              });
              host.timeline.at(1_800, async () => {
                roleRead.resolve();
                await tickFailed(extended);
              });
              host.timeline.at(2_000, () => removed.resolve());
              await host.run(() => 22_000);
              expect(host.sent.filter((each) => each.atMs >= 1_000)).toEqual([
                { atMs: 1_000, sessionID: id, accepted: true },
                { atMs: 1_100, sessionID: id, accepted: false },
                ...(independent ? [{ atMs: 2_000, sessionID: id, accepted: true }] : []),
                { atMs: 21_800, sessionID: id, accepted: true },
              ]);
              if (independent) {
                expect(await subscribed).toMatchObject({
                  details: { added: ["notifications.team.independent"] },
                });
              }
            }
          );
          stopSink();
        })()
    );

    test(
      "a registration that reaches nothing while an interval tick's failure owes the extra tick tells the session that retry, never a registration within 15 s",
      inRow(async () => {
        const host = await roleTickHost("tick-role-read-then-unreached", (each, failRoleRead) => {
          failRoleRead();
          each.timeline.at(1_100, async () => {
            await tickFailed(each);
            pushNatsStatus("reconnect");
          });
        });
        const outages = host.notes
          .map(({ message }) => message)
          .filter((message) => message.includes("inbound messages are unavailable"));
        expect(outages).toHaveLength(0);
        expect(host.sent.filter((each) => each.atMs > 1_100 && each.atMs < 21_000)).toEqual([]);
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
          const branch: unknown[] = [];
          const carried: boolean[] = [];
          globalThis.fetch = standInFetch(async (input, init) => {
            const url = new URL(input.toString());
            const body = init?.body === undefined ? undefined : JSON.parse(String(init.body));
            if (url.pathname === `/v1/roles/${role}`) {
              return response({
                role,
                holder: "ses_other_holder",
                last_seen: Date.now(),
              });
            }
            if (url.pathname === "/v1/roles/set") {
              claims += 1;
              return claimGranted(sessionID, role);
            }
            if (url.pathname === "/v1/interests/subscribe") {
              const topics: string[] = Array.isArray(body?.topics) ? body.topics : [];
              if (topics.includes(alerts) && failTopics) throw unresolvedName();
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
              getBranch: () => branch,
            },
            setInterval: (run) => intervals.push(run),
            setTimeout: (run) => {
              timers.push(() => void run());
            },
          };
          await envoyExtension(fixture.pi);
          await fixture.handlers.get("session_start")?.({}, context);
          expect(claims).toBe(0);
          branch.push({ type: "custom", customType: "envoy-role-claim", data: { role } });

          plainIntervals()[0]?.();
          await until(
            "the pass's claim",
            rowProbe(() => claims === 1)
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
          return claimGranted(sessionID, role);
        }
        if (url.pathname === "/v1/interests/subscribe") {
          if (!resolving) {
            failed += 1;
            throw unresolvedName();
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
      plainIntervals()[0]?.();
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
      "a retry that comes while a pass is under way registers at once, without waiting for that pass",
      inRow(() =>
        withEnvoyTimings({ passDeadlineMs: UNRACED_PASS_DEADLINE_MS }, async () => {
          const session = await retryOwedDuringPass("unreached-during-pass");
          try {
            expect(session.owed()).toHaveLength(1);
            session.resolve();
            const before = session.accepted();
            session.owed()[0]?.();
            await until(
              "the retry's registration while the pass is parked",
              rowProbe(() => session.accepted() > before)
            );
          } finally {
            await session.settlePass();
          }
        })
      )
    );

    test(
      "real ECONNREFUSED, recovery, real transport timeout, recovery and stall produce no UI warnings, each failure is logged distinctly, one message is delivered exactly once, and no unintended turn or input is queued",
      inRow(() =>
        withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, async () => {
          const A = "ses_quiet_lifecycle";
          let phase: "connrefused" | "recovered" | "timeout" | "recovered2" | "stalled" | "done" =
            "connrefused";
          const stall = Promise.withResolvers<void>();
          const logged: { level: string; message: string }[] = [];
          const stopSink = rowLogSink((entry) => {
            if (entry.level === "warn" || entry.level === "info")
              logged.push({ level: entry.level, message: entry.message });
          });

          const probeServer = Bun.serve({ port: 0, fetch: () => new Response("probe") });
          const closedPort = probeServer.port;
          probeServer.stop(true);
          for (let attempt = 0; attempt < 20; attempt++) {
            try {
              await originalFetch(`http://127.0.0.1:${closedPort}/`, {
                signal: AbortSignal.timeout(50),
              });
            } catch {
              break;
            }
          }

          const stallServer = Bun.serve({
            port: 0,
            fetch: () => new Promise<Response>(() => {}),
          });
          const stallPort = stallServer.port;

          try {
            await withOutageHost(
              {
                query: "quiet-lifecycle",
                firstID: A,
                startMs: 0,
                answer: async (_registration, _timeline) => {
                  switch (phase) {
                    case "connrefused":
                      return await originalFetch(
                        `http://127.0.0.1:${closedPort}/v1/interests/subscribe`,
                        { method: "POST", body: "{}" }
                      );
                    case "timeout":
                      return await originalFetch(
                        `http://127.0.0.1:${stallPort}/v1/interests/subscribe`,
                        { method: "POST", body: "{}", signal: AbortSignal.timeout(100) }
                      );
                    case "stalled":
                      await stall.promise;
                      return "accept";
                    default:
                      return "accept";
                  }
                },
              },
              async (host) => {
                await host.start();

                const loggedBefore1 = logged.length;
                await host.run(() => 1_000);
                await until(
                  "the ECONNREFUSED heartbeat failure to be logged",
                  rowProbe(() =>
                    logged
                      .slice(loggedBefore1)
                      .some((l) => l.level === "warn" && l.message.includes("heartbeat failed"))
                      ? true
                      : undefined
                  )
                );
                const phase1Failure = logged
                  .slice(loggedBefore1)
                  .find((l) => l.level === "warn" && l.message.includes("heartbeat failed"))!;
                expect(phase1Failure.message).toMatch(/ECONNREFUSED|Unable to connect/);

                phase = "recovered";
                await host.run(() => 2_000);
                const recoveredAfterRefused = host.sent.find((s) => s.accepted && s.atMs >= 1_000);
                expect(recoveredAfterRefused).toBeDefined();
                expect(recoveredAfterRefused!.accepted).toBe(true);

                phase = "timeout";
                const loggedBefore3 = logged.length;
                await host.run(() => 3_000);
                await until(
                  "the transport timeout heartbeat failure to be logged",
                  rowProbe(() =>
                    logged
                      .slice(loggedBefore3)
                      .some((l) => l.level === "warn" && l.message.includes("heartbeat failed"))
                      ? true
                      : undefined
                  )
                );
                const phase3Failure = logged
                  .slice(loggedBefore3)
                  .find((l) => l.level === "warn" && l.message.includes("heartbeat failed"))!;
                expect(phase3Failure.message).toMatch(/timed out|TimeoutError/i);

                phase = "recovered2";
                await host.run(() => 4_000);
                const recoveredAfterTimeout = host.sent.find((s) => s.accepted && s.atMs >= 3_000);
                expect(recoveredAfterTimeout).toBeDefined();

                phase = "stalled";
                await host.run(() => 6_000);
                stall.resolve();
                phase = "done";
                await host.run(() => 7_000);

                await host.run(() => 8_000);
                expect(host.sent.filter((s) => s.accepted && s.atMs >= 7_000)).not.toHaveLength(0);

                const failureLogs = logged.filter(
                  (l) => l.level === "warn" && l.message.includes("heartbeat failed")
                );
                expect(failureLogs.length).toBeGreaterThanOrEqual(2);
                const causes = new Set(failureLogs.map((l) => l.message));
                expect(causes.size).toBeGreaterThanOrEqual(2);

                const routineNotes = host.notes.filter(
                  ({ message }) =>
                    message.includes("registry heartbeat failed") ||
                    message.includes("this session is not registered") ||
                    message.includes("this session is registered") ||
                    message.includes("reconcile pass has stalled") ||
                    message.includes("rebind failed")
                );
                expect(routineNotes).toEqual([]);

                expect(host.fixture.userMessages).toEqual([]);
                const turnMessages = host.fixture.messages.filter(
                  (m) => !m.includes("envoy:") && !m.includes("peer message")
                );
                expect(turnMessages).toEqual([]);

                await host.subscribe(["notifications.test"]);
                await host.run(() => 9_000);
                const relay = natsState.controls.get(deliverSubject(A));
                expect(relay).toBeDefined();
                relay!.push(
                  JSON.stringify({
                    ...JSON.parse(peer("lifecycle")),
                    topic: "notifications.test",
                  }),
                  "_INBOX.relay.lifecycle.1",
                  {
                    [RelayHeader.subject]: "notifications.test",
                    [RelayHeader.streamSeq]: "1",
                    [RelayHeader.streamID]: TEST_STREAM_ID,
                    [RelayHeader.delivered]: "1",
                    [RelayHeader.storedAt]: new Date().toISOString(),
                  }
                );
                await until(
                  "the relayed message to be delivered",
                  rowProbe(() =>
                    host.fixture.deliveries.some(
                      (d) =>
                        d.customType === "envoy-message" &&
                        d.content.includes("peer message lifecycle")
                    )
                  )
                );
                const lifecycleDeliveries = host.fixture.deliveries.filter(
                  (d) =>
                    d.customType === "envoy-message" && d.content.includes("peer message lifecycle")
                );
                expect(lifecycleDeliveries).toHaveLength(1);

                const transcriptEntries = host.fixture.entries.filter(
                  (e) => e.customType !== "envoy-message"
                );
                for (const entry of transcriptEntries) {
                  expect(entry.customType).not.toBe("user_turn");
                  expect(entry.customType).not.toBe("assistant_turn");
                }
              }
            );
          } finally {
            stallServer.stop(true);
            stopSink();
          }
        })
      )
    );
  });

  describe("a subscribe tool's new topic while its registration waits", () => {
    const FIRST = "notifications.team.first";
    const SECOND = "notifications.team.second";
    const REFUSED = "notifications.team.refused";
    const projectRefused = (topic: string) => () =>
      Response.json(projectRefusal([topic], "topic_not_in_project"), {
        status: 403,
      });

    test(
      "a topic's frames reach the session once its tool's registration is answered",
      inRow(() =>
        withToolTopics("tool-topic-alone", async (session) => {
          const first = session.hold(FIRST);
          const asking = session.tool("envoy_subscribe", { topics: [FIRST] });
          await until(
            "the tool's registration at the listener",
            rowProbe(() => first.at() >= 0)
          );
          first.release();
          const answered = await asking;
          expect({
            added: answered.details.added,
            shown: await session.frame(FIRST, "tool-topic-alone"),
          }).toEqual({ added: [FIRST], shown: 1 });
        })
      )
    );

    test(
      "a topic's frames reach the session once its tool's registration is answered, though another tool's registration and a reconnect were queued behind it",
      inRow(() =>
        withToolTopics("tool-topic-queued", async (session) => {
          const first = session.hold(FIRST);
          const askingFirst = session.tool("envoy_subscribe", {
            topics: [FIRST],
          });
          await until(
            "the first tool's registration at the listener",
            rowProbe(() => first.at() >= 0)
          );
          const second = session.hold(SECOND);
          const askingSecond = session.tool("envoy_subscribe", {
            topics: [SECOND],
          });
          pushNatsStatus("reconnect");
          await settle();
          first.release();
          const answered = await askingFirst;
          await until(
            "the second tool's registration at the listener",
            rowProbe(() => second.at() >= 0)
          );
          const shown = await session.frame(FIRST, "tool-topic-queued");
          second.release();
          await askingSecond;
          expect({
            added: answered.details.added,
            carried: session.received[second.at()]?.topics.includes(FIRST),
            shown,
          }).toEqual({ added: [FIRST], carried: true, shown: 1 });
        })
      )
    );

    test(
      "a topic unsubscribed after its tool's registration was answered reaches the listener's unsubscribe and leaves the session's registrations",
      inRow(() =>
        withToolTopics("tool-topic-unsubscribed-after", async (session) => {
          await session.tool("envoy_subscribe", { topics: [REFUSED] });
          const first = session.hold(FIRST, projectRefused(REFUSED));
          const asking = session.tool("envoy_subscribe", { topics: [FIRST] });
          await until(
            "the tool's registration at the listener",
            rowProbe(() => first.at() >= 0)
          );
          first.release();
          await asking;
          const before = session.received.length;
          await session.tool("envoy_unsubscribe", { topics: [FIRST] });
          const after = session.received.slice(before);
          expect({
            unsubscribed: session.unsubscribed.includes(FIRST),
            followed: (await session.followed()).includes(FIRST),
            registeredAgain: after.length > 0,
            carriedAgain: after.some(({ topics }) => topics.includes(FIRST)),
          }).toEqual({
            unsubscribed: true,
            followed: false,
            registeredAgain: true,
            carriedAgain: false,
          });
        })
      )
    );

    test(
      "a topic unsubscribed while its tool's registration waits reaches the listener's unsubscribe, stays unfollowed, and is left out of the registration a project refusal sends again",
      inRow(() =>
        withToolTopics("tool-topic-unsubscribed-while-held", async (session) => {
          await session.tool("envoy_subscribe", { topics: [REFUSED] });
          const first = session.hold(FIRST, projectRefused(REFUSED));
          const asking = session.tool("envoy_subscribe", { topics: [FIRST] });
          await until(
            "the tool's registration at the listener",
            rowProbe(() => first.at() >= 0)
          );
          const unsubscribing = session.tool("envoy_unsubscribe", { topics: [FIRST] });
          await settle();
          first.release();
          await Promise.all([asking, unsubscribing]);
          expect({
            unsubscribed: session.unsubscribed.includes(FIRST),
            followed: (await session.followed()).includes(FIRST),
            resent: session.received[first.at() + 1]?.topics.includes(FIRST),
          }).toEqual({ unsubscribed: true, followed: false, resent: false });
        })
      )
    );

    test(
      "a followed topic the edge refuses at another tool's registration is told to the session once",
      inRow(() =>
        withToolTopics("tool-topic-refused-followed", async (session) => {
          await session.tool("envoy_subscribe", { topics: [FIRST] });
          session.hold(SECOND, projectRefused(FIRST)).release();
          const answered = await session.tool("envoy_subscribe", {
            topics: [SECOND],
          });
          expect({
            added: answered.details.added,
            notices: session.notices(FIRST),
          }).toEqual({
            added: [SECOND],
            notices: 1,
          });
        })
      )
    );

    test(
      "a new topic the edge refuses at its tool's own registration is told to the session once, and the tool names it",
      inRow(() =>
        withToolTopics("tool-topic-refused-new", async (session) => {
          session.hold(FIRST, projectRefused(FIRST)).release();
          const answered = await session.tool("envoy_subscribe", {
            topics: [FIRST],
          });
          expect({
            refused: answered.details.refused,
            notices: session.notices(FIRST),
          }).toEqual({
            refused: [{ topic: FIRST, reason: "topic_not_in_project" }],
            notices: 1,
          });
        })
      )
    );

    test(
      "a new topic the tool adds is, once its registration is accepted, among the topics a resume remembers as the session's own",
      inRow(() =>
        withToolTopics("tool-topic-added-remembered", async (session) => {
          const answered = await session.tool("envoy_subscribe", {
            topics: [FIRST],
          });
          expect({
            added: answered.details.added,
            remembered: session.remembered().includes(FIRST),
          }).toEqual({ added: [FIRST], remembered: true });
        })
      )
    );

    test(
      "a role topic the tool only claims is, once its registration is accepted, among the topics a resume remembers as the session's own",
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics("tool-topic-claim-remembered", async (session) => {
            await session.tool("envoy_role_set", { role: ROLE });
            const rememberedBefore = session.remembered().includes(ROLE_TOPIC);
            const claimed = await session.tool("envoy_subscribe", {
              topics: [ROLE_TOPIC],
            });
            expect({
              already: claimed.details.already,
              rememberedBefore,
              remembered: session.remembered().includes(ROLE_TOPIC),
            }).toEqual({
              already: [ROLE_TOPIC],
              rememberedBefore: false,
              remembered: true,
            });
          })
        )
      )
    );

    test(
      "a role topic the tool claimed stays followed after the role moves, and the next registration carries it",
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics("tool-topic-claimed", async (session) => {
            await session.tool("envoy_role_set", { role: ROLE });
            const claimed = await session.tool("envoy_subscribe", {
              topics: [ROLE_TOPIC],
            });
            await session.tool("envoy_role_set", { role: "legion-reviewer" });
            const next = await session.reconnect();
            expect({
              already: claimed.details.already,
              followed: (await session.followed()).includes(ROLE_TOPIC),
              carried: next.some(({ topics }) => topics.includes(ROLE_TOPIC)),
            }).toEqual({
              already: [ROLE_TOPIC],
              followed: true,
              carried: true,
            });
          })
        )
      )
    );

    test(
      "a role topic the tool claims while its registration waits stays followed after the role moves in that wait, and the next registration carries it",
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics("tool-topic-claimed-while-held", async (session) => {
            await session.tool("envoy_role_set", { role: ROLE });
            const held = session.hold(ROLE_TOPIC);
            const claiming = session.tool("envoy_subscribe", {
              topics: [ROLE_TOPIC],
            });
            await until(
              "the tool's registration at the listener",
              rowProbe(() => held.at() >= 0)
            );
            await session.tool("envoy_role_set", { role: "legion-reviewer" });
            held.release();
            const claimed = await claiming;
            const next = await session.reconnect();
            expect({
              already: claimed.details.already,
              followed: (await session.followed()).includes(ROLE_TOPIC),
              carried: next.some(({ topics }) => topics.includes(ROLE_TOPIC)),
            }).toEqual({
              already: [ROLE_TOPIC],
              followed: true,
              carried: true,
            });
          })
        )
      )
    );

    test(
      "a topic whose tool's registration was accepted is unsubscribed at the listener when the session unsubscribes it",
      inRow(() =>
        withToolTopics("tool-topic-accepted-unsubscribed", async (session) => {
          const answered = await session.tool("envoy_subscribe", {
            topics: [FIRST],
          });
          await session.tool("envoy_unsubscribe", { topics: [FIRST] });
          expect({
            added: answered.details.added,
            failed: answered.details.registration_error,
            unsubscribed: session.unsubscribed.includes(FIRST),
          }).toEqual({ added: [FIRST], failed: undefined, unsubscribed: true });
        })
      )
    );

    test(
      "a topic whose tool's registration met a 503 is still followed, so a later unsubscribe of it reaches the listener",
      inRow(() =>
        withToolTopics("tool-topic-unavailable-unsubscribed", async (session) => {
          const answerAgain = session.answerAll(FIRST, "unavailable");
          const answered = await session.tool("envoy_subscribe", {
            topics: [FIRST],
          });
          answerAgain();
          await session.tool("envoy_unsubscribe", { topics: [FIRST] });
          expect({
            added: answered.details.added,
            failed: typeof answered.details.registration_error,
            unsubscribed: session.unsubscribed.includes(FIRST),
          }).toEqual({
            added: [FIRST],
            failed: "string",
            unsubscribed: true,
          });
        })
      )
    );

    test(
      "a role topic the tool claims while its registration waits stays followed through a role move, and is neither followed nor registered by the session a new switch makes before the answer",
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics("tool-topic-claim-across-new", async (session) => {
            const next = "ses_tool_topic_claim_across_new_b";
            await session.tool("envoy_role_set", { role: ROLE });
            const held = session.hold(ROLE_TOPIC);
            const claiming = session.tool("envoy_subscribe", {
              topics: [ROLE_TOPIC],
            });
            await until(
              "the tool's registration at the listener",
              rowProbe(() => held.at() >= 0)
            );
            await session.tool("envoy_role_set", { role: "legion-reviewer" });
            const followedInWait = (await session.followed()).includes(ROLE_TOPIC);
            const switched = session.host.switchTo(next, "new");
            await settle();
            held.release();
            await switched;
            const claimed = await claiming;
            await session.reconnect();
            const registeredByNext = session.received.filter(({ sessionID }) => sessionID === next);
            expect({
              added: claimed.details.added,
              followedInWait,
              followedAfter: (await session.followed()).includes(ROLE_TOPIC),
              registeredByNext: registeredByNext.length > 0,
              carriedByNext: registeredByNext.some(({ topics }) => topics.includes(ROLE_TOPIC)),
            }).toEqual({
              added: [],
              followedInWait: true,
              followedAfter: false,
              registeredByNext: true,
              carriedByNext: false,
            });
          })
        )
      )
    );

    test(
      "a topic whose tool's registration waits across a switch away and back is carried by neither the other session's registrations nor the returned visit's",
      inRow(() =>
        withToolTopics("tool-topic-away-and-back", async (session) => {
          const id = session.host.context.sessionManager.getSessionId();
          const other = "ses_tool_topic_away_and_back_b";
          const held = session.hold(FIRST);
          const asking = session.tool("envoy_subscribe", { topics: [FIRST] });
          await until(
            "the tool's registration at the listener",
            rowProbe(() => held.at() >= 0)
          );
          const left = session.host.switchTo(other, "new");
          await settle();
          held.release();
          await left;
          const answered = await asking;
          await session.host.switchTo(id, "resume");
          await session.reconnect();
          const later = session.received.slice(held.at() + 1);
          const byOther = later.filter(({ sessionID }) => sessionID === other);
          const onReturn = later.filter(({ sessionID }) => sessionID === id);
          expect({
            added: answered.details.added,
            followed: (await session.followed()).includes(FIRST),
            registeredByOther: byOther.length > 0,
            carriedByOther: byOther.some(({ topics }) => topics.includes(FIRST)),
            registeredOnReturn: onReturn.length > 0,
            carriedOnReturn: onReturn.some(({ topics }) => topics.includes(FIRST)),
          }).toEqual({
            added: [],
            followed: false,
            registeredByOther: true,
            carriedByOther: false,
            registeredOnReturn: true,
            carriedOnReturn: false,
          });
        })
      )
    );

    const awayAndBack = async (session: ToolTopics, other: string) => {
      const id = session.host.context.sessionManager.getSessionId();
      await session.host.switchTo(other, "new");
      const before = session.received.length;
      await session.host.switchTo(id, "resume");
      await session.reconnect();
      return session.received.slice(before).filter(({ sessionID }) => sessionID === id);
    };

    test(
      "a topic whose tool's registration was accepted is in the session file's record, and a return to the session after a switch away carries it",
      inRow(() =>
        withToolTopics(
          "tool-topic-accepted-return",
          async (session) => {
            const answered = await session.tool("envoy_subscribe", {
              topics: [FIRST],
            });
            const remembered = session.remembered().includes(FIRST);
            const onReturn = await awayAndBack(session, "ses_tool_topic_accepted_return_b");
            expect({
              added: answered.details.added,
              remembered,
              followed: (await session.followed()).includes(FIRST),
              registeredOnReturn: onReturn.length > 0,
              carriedOnReturn: onReturn.some(({ topics }) => topics.includes(FIRST)),
            }).toEqual({
              added: [FIRST],
              remembered: true,
              followed: true,
              registeredOnReturn: true,
              carriedOnReturn: true,
            });
          },
          { transcripts: true }
        )
      )
    );

    test(
      "a topic whose tool's registration met a 503 is in the session file's record, and a return to the session after a switch away carries it",
      inRow(() =>
        withToolTopics(
          "tool-topic-failed-return",
          async (session) => {
            const answerAgain = session.answerAll(FIRST, "unavailable");
            const answered = await session.tool("envoy_subscribe", {
              topics: [FIRST],
            });
            answerAgain();
            const remembered = session.remembered().includes(FIRST);
            const onReturn = await awayAndBack(session, "ses_tool_topic_failed_return_b");
            expect({
              added: answered.details.added,
              error: typeof answered.details.registration_error,
              saved: answered.details.saved,
              remembered,
              followed: (await session.followed()).includes(FIRST),
              registeredOnReturn: onReturn.length > 0,
              carriedOnReturn: onReturn.some(({ topics }) => topics.includes(FIRST)),
            }).toEqual({
              added: [FIRST],
              error: "string",
              saved: undefined,
              remembered: true,
              followed: true,
              registeredOnReturn: true,
              carriedOnReturn: true,
            });
          },
          { transcripts: true }
        )
      )
    );

    test(
      "two topics asked for in one turn and both accepted before a switch away are in the session file's record, and a return to the session carries both",
      inRow(() =>
        withToolTopics(
          "tool-topic-both-return",
          async (session) => {
            const first = session.hold(FIRST);
            const askingFirst = session.tool("envoy_subscribe", {
              topics: [FIRST],
            });
            await until(
              "the first tool's registration at the listener",
              rowProbe(() => first.at() >= 0)
            );
            const askingSecond = session.tool("envoy_subscribe", {
              topics: [SECOND],
            });
            await settle();
            first.release();
            await Promise.all([askingFirst, askingSecond]);
            const remembered = session.remembered();
            const onReturn = await awayAndBack(session, "ses_tool_topic_both_return_b");
            expect({
              remembered: {
                first: remembered.includes(FIRST),
                second: remembered.includes(SECOND),
              },
              registeredOnReturn: onReturn.length > 0,
              firstOnReturn: onReturn.some(({ topics }) => topics.includes(FIRST)),
              secondOnReturn: onReturn.some(({ topics }) => topics.includes(SECOND)),
            }).toEqual({
              remembered: { first: true, second: true },
              registeredOnReturn: true,
              firstOnReturn: true,
              secondOnReturn: true,
            });
          },
          { transcripts: true }
        )
      )
    );

    test(
      "of two topics asked for in one turn, the one whose registration still waits at a switch away leaves the session file's record, so a return to the session does not carry it",
      inRow(() =>
        withToolTopics(
          "tool-topic-pending-return",
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            const first = session.hold(FIRST);
            const askingFirst = session.tool("envoy_subscribe", {
              topics: [FIRST],
            });
            await until(
              "the first tool's registration at the listener",
              rowProbe(() => first.at() >= 0)
            );
            const second = session.hold(SECOND);
            const askingSecond = session.tool("envoy_subscribe", {
              topics: [SECOND],
            });
            await settle();
            first.release();
            await askingFirst;
            await until(
              "the second tool's registration at the listener",
              rowProbe(() => second.at() >= 0)
            );
            const remembered = session.remembered();
            const left = session.host.switchTo("ses_tool_topic_pending_return_b", "new");
            await settle();
            second.release();
            await left;
            const answeredSecond = await askingSecond;
            const before = session.received.length;
            await session.host.switchTo(id, "resume");
            await session.reconnect();
            const onReturn = session.received
              .slice(before)
              .filter(({ sessionID }) => sessionID === id);
            expect({
              secondAdded: answeredSecond.details.added,
              remembered: {
                first: remembered.includes(FIRST),
                second: remembered.includes(SECOND),
              },
              registeredOnReturn: onReturn.length > 0,
              firstOnReturn: onReturn.some(({ topics }) => topics.includes(FIRST)),
              secondOnReturn: onReturn.some(({ topics }) => topics.includes(SECOND)),
            }).toEqual({
              secondAdded: [],
              remembered: { first: true, second: true },
              registeredOnReturn: true,
              firstOnReturn: true,
              secondOnReturn: false,
            });
          },
          { transcripts: true }
        )
      )
    );

    test(
      "a topic a tool followed successfully is still followed when the session returns after a switch away",
      inRow(() =>
        withToolTopics(
          "tool-topic-public-return",
          async (session) => {
            const answered = await session.tool("envoy_subscribe", { topics: [FIRST] });
            await awayAndBack(session, "ses_tool_topic_public_return_b");
            expect({
              added: answered.details.added,
              followed: (await session.followed()).includes(FIRST),
            }).toEqual({ added: [FIRST], followed: true });
          },
          { transcripts: true }
        )
      )
    );

    test(
      "a private stream subject, which no registration carries, is not followed again when the session returns after a switch away",
      inRow(() =>
        withToolTopics(
          "tool-topic-private-return",
          async (session) => {
            const peerSubject = "notifications.agent.ses_tool_topic_peer";
            const answered = await session.tool("envoy_subscribe", {
              topics: [FIRST, peerSubject],
            });
            const before = await session.followed();
            const onReturn = await awayAndBack(session, "ses_tool_topic_private_return_b");
            const after = await session.followed();
            expect({
              added: answered.details.added,
              followedBefore: before.includes(peerSubject),
              publicFollowedAfter: after.includes(FIRST),
              privateFollowedAfter: after.includes(peerSubject),
              carriedOnReturn: onReturn.some(({ topics }) => topics.includes(peerSubject)),
            }).toEqual({
              added: [FIRST, peerSubject],
              followedBefore: true,
              publicFollowedAfter: true,
              privateFollowedAfter: false,
              carriedOnReturn: false,
            });
          },
          { transcripts: true }
        )
      )
    );
  });
});

const WORKER_ROLE = "legion-acme-repo-1-implementer";
const REGISTERED_NOTE = "envoy: this session is registered";

interface ClaimingWorker {
  readonly session: string;
  readonly host: OutageHost;
  readonly lines: readonly string[];
  readonly infos: readonly string[];
  readonly rolePaths: readonly string[];
  readonly holder: () => string | undefined;
  readonly takenBy: (session: string) => void;
  readonly claim: (failed?: () => void) => {
    readonly landed: Promise<void>;
    readonly ended: () => boolean;
  };
}

async function withClaimingWorker(
  query: string,
  answer: () => Answer | Response | Promise<Answer | Response>,
  body: (worker: ClaimingWorker) => Promise<void>
): Promise<void> {
  const session = `ses_${query.replaceAll("-", "_")}`;
  const lines: string[] = [];
  const infos: string[] = [];
  const rolePaths: string[] = [];
  let holder: string | undefined;
  const stopSink = rowLogSink((entry) => {
    if (entry.level === "info") infos.push(entry.message);
  });
  try {
    await withOutageHost(
      {
        query,
        firstID: session,
        startMs: 0,
        answer,
        other: (url) => {
          const conditional = url.pathname === "/v1/roles/set-if-holder";
          if (!conditional && url.pathname !== "/v1/roles/set") return undefined;
          rolePaths.push(url.pathname);
          if (conditional && holder !== undefined && holder !== session) {
            return Response.json(
              { error: `role ${WORKER_ROLE} is held`, role: WORKER_ROLE, holder },
              { status: 409 }
            );
          }
          holder = session;
          return claimGranted(session, WORKER_ROLE);
        },
      },
      async (host) => {
        await host.start();
        await body({
          session,
          host,
          lines,
          infos,
          rolePaths,
          holder: () => holder,
          takenBy: (other) => {
            holder = other;
          },
          claim: (failed) => {
            let ended = false;
            const landed = claimRoleAgainOnBusy(
              (retryState) =>
                claimEnvoyRole(session, WORKER_ROLE, host.context, undefined, retryState),
              roleClaimWords(WORKER_ROLE),
              {
                log: (line) => {
                  lines.push(line);
                  failed?.();
                },
                firstDelayMs: 1,
              }
            ).finally(() => {
              ended = true;
            });
            landed.catch(() => undefined);
            return { landed, ended: () => ended };
          },
        });
      }
    );
  } finally {
    stopSink();
  }
}

const refusedConnection = (): never => {
  throw Object.assign(new TypeError("Unable to connect. Is the computer able to access the url?"), {
    code: "ECONNREFUSED",
  });
};
const timedOut = (): never => {
  throw new DOMException("The operation timed out.", "TimeoutError");
};
const consumerFailure = (): Response =>
  Response.json(
    {
      error: "the session consumer of this session could not be read or created",
      reason: "consumer_error",
    },
    { status: 503 }
  );

describe("a role claim made while the session cannot register", () => {
  for (const { query, cause, reason, fail } of [
    {
      query: "claim-refused",
      cause: "a refused connection",
      reason: "ECONNREFUSED",
      fail: refusedConnection,
    },
    {
      query: "claim-timed-out",
      cause: "a listener that gives no answer in time",
      reason: "TimeoutError",
      fail: timedOut,
    },
    {
      query: "claim-503",
      cause: "a listener that answers 503",
      reason: "listener overloaded",
      fail: (): Answer => "unavailable",
    },
    {
      query: "claim-consumer",
      cause: "a listener that cannot make the session's consumer",
      reason: "consumer_error",
      fail: consumerFailure,
    },
  ]) {
    test(
      `is made again after ${cause}, each failed try on one line with its reason, until it lands once`,
      inRow(async () => {
        let down = true;
        await withClaimingWorker(
          query,
          () => (down ? fail() : "accept"),
          async (worker) => {
            const claim = worker.claim();
            await until(
              "two failed tries, or the claim's end",
              rowProbe(() => worker.lines.length >= 2 || claim.ended())
            );
            expect(claim.ended()).toBe(false);
            expect(worker.rolePaths).toEqual([]);

            down = false;
            await settled("the claim to land", claim.landed);
            expect(worker.holder()).toBe(worker.session);
            expect(worker.rolePaths).toHaveLength(1);
            for (const line of worker.lines) expect(line).toContain(reason);
          }
        );
      })
    );
  }

  test(
    "is made again while the session has no relay subject, until it lands once",
    inRow(async () => {
      natsState.failConnects = Number.POSITIVE_INFINITY;
      await withClaimingWorker(
        "claim-no-relay",
        () => "accept",
        async (worker) => {
          const claim = worker.claim();
          await until(
            "two failed tries, or the claim's end",
            rowProbe(() => worker.lines.length >= 2 || claim.ended())
          );
          expect(claim.ended()).toBe(false);
          expect(worker.host.sent).toEqual([]);

          natsState.failConnects = 0;
          await settled("the claim to land", claim.landed);
          expect(worker.holder()).toBe(worker.session);
          expect(worker.rolePaths).toHaveLength(1);
        }
      );
    })
  );

  test(
    "leaves the role with a session that took it meanwhile, and ends",
    inRow(async () => {
      let down = true;
      await withClaimingWorker(
        "claim-taken-meanwhile",
        () => (down ? "unreached" : "accept"),
        async (worker) => {
          const claim = worker.claim();
          await until(
            "a failed try, or the claim's end",
            rowProbe(() => worker.lines.length >= 1 || claim.ended())
          );
          worker.takenBy("ses_other");
          down = false;
          const refused = await settled(
            "the claim to end",
            claim.landed.then(
              () => undefined,
              (error: unknown) => error
            )
          );
          expect(messageFor(refused)).toContain("ses_other");
          expect(worker.holder()).toBe("ses_other");
          expect(worker.rolePaths).toEqual(["/v1/roles/set-if-holder"]);
        }
      );
    })
  );

  test(
    "ends naming the stop when the session stops with its registration on the wire, and claims nothing",
    inRow(async () => {
      const release = Promise.withResolvers<void>();
      let onWire = 0;
      let holding = false;
      await withClaimingWorker(
        "claim-stopped-on-wire",
        async () => {
          if (!holding) return "accept";
          onWire += 1;
          await release.promise;
          return "unreached";
        },
        async (worker) => {
          holding = true;
          const claim = worker.claim();
          await until(
            "the claim's registration on the wire",
            rowProbe(() => onWire > 0)
          );
          const stopping = Promise.resolve(
            worker.host.fixture.handlers.get("session_shutdown")?.({}, worker.host.context)
          );
          release.resolve();
          const refused = await settled(
            "the claim to end",
            claim.landed.then(
              () => undefined,
              (error: unknown) => error
            )
          );
          await settled("the session's stop to end", stopping);
          expect(claimRefusedForStop(refused)).toBe(true);
          expect(worker.lines).toEqual([]);
          expect(worker.rolePaths).toEqual([]);
        }
      );
    })
  );

  test(
    "is cancelled at a pass deadline of 5 s beside a heartbeat of 5 s, and is made again only once that request has ended",
    inRow(async () => {
      const EACH_MS = 5_000;
      const RETRY_MS = 1_000;
      const session = "ses_claim_given_up";
      const ended = Promise.withResolvers<void>();
      const lines: string[] = [];
      let asked = 0;
      await withEnvoyTimings({ heartbeatMs: EACH_MS, passDeadlineMs: EACH_MS }, () =>
        withOutageHost(
          {
            query: "claim-given-up",
            firstID: session,
            startMs: 0,
            answer: () => "accept",
            other: async (url, _timeline, init) => {
              if (!url.pathname.startsWith("/v1/roles/set")) return undefined;
              asked += 1;
              if (asked > 1) return claimGranted(session, WORKER_ROLE);
              await ended.promise;
              throw init?.signal?.reason;
            },
          },
          async (host) => {
            await host.start();
            await onPassClock(async (clock) => {
              const claiming = claimRoleAgainOnBusy(
                (retryState) =>
                  claimEnvoyRole(session, WORKER_ROLE, host.context, undefined, retryState),
                roleClaimWords(WORKER_ROLE),
                { log: (line) => lines.push(line), firstDelayMs: RETRY_MS }
              );
              await clock.hold("the claim to reach the listener", () => asked === 1);
              await clock.advance(EACH_MS);
              await clock.hold("the claim to be given up", () => lines.length === 1);
              await host.timeline.run(() => EACH_MS, settle);
              const registered = host.sent.length;
              await clock.advance(RETRY_MS);
              await clock.hold("the next try to register", () => host.sent.length > registered);
              await clock.turns(50, "the next try to ask for the role too early", () => asked > 1);
              expect(asked).toBe(1);
              ended.resolve();
              await clock.stepping("the claim to land", claiming, EACH_MS);
              expect(asked).toBe(2);
              expect(lines).toHaveLength(1);
            });
          }
        )
      );
    })
  );

  for (const { query, when, handBacksRefused } of [
    { query: "claim-after-new", when: "the listener is back", handBacksRefused: 0 },
    {
      query: "claim-after-new-hand-back-fails",
      when: "the listener takes hand-backs again, and names the earlier session until then",
      handBacksRefused: 2 * LISTENER_CALL_ATTEMPTS,
    },
  ]) {
    test(
      `after a /new in an outage takes the role from the session it left, once ${when}`,
      inRow(async () => {
        const left = `ses_left_${handBacksRefused}`;
        const next = `ses_next_${handBacksRefused}`;
        const lines: string[] = [];
        const freed: string[] = [];
        let down = false;
        let refusals = handBacksRefused;
        let holder: { readonly session: string; readonly process: string } | undefined;
        await withOutageHost(
          {
            query,
            firstID: left,
            startMs: 0,
            answer: () => (down ? refusedConnection() : "accept"),
            other: (url, _timeline, init) => {
              if (url.pathname === "/v1/interests/unsubscribe") {
                if (down) refusedConnection();
                const release = JSON.parse(String(init?.body));
                if (!release.topics.includes(`notifications.role.${WORKER_ROLE}`)) {
                  return response({});
                }
                if (refusals-- > 0) refusedConnection();
                if (
                  holder?.session === release.session_id &&
                  holder?.process === release.client_instance_id
                ) {
                  freed.push(release.session_id);
                  holder = undefined;
                }
                return response({});
              }
              const conditional = url.pathname === "/v1/roles/set-if-holder";
              if (!conditional && url.pathname !== "/v1/roles/set") return undefined;
              if (down) refusedConnection();
              const claim = JSON.parse(String(init?.body));
              if (conditional && holder !== undefined && holder.session !== claim.session_id) {
                return Response.json(
                  { error: "the role is held", role: WORKER_ROLE, holder: holder.session },
                  { status: 409 }
                );
              }
              holder = { session: claim.session_id, process: claim.client_instance_id };
              return claimGranted(claim.session_id, WORKER_ROLE);
            },
          },
          async (host) => {
            await host.start();
            await claimEnvoyRole(left, WORKER_ROLE, host.context);
            down = true;
            await settled("the /new to end", host.switchTo(next, "new"));
            let ended = false;
            const landed = claimRoleAgainOnBusy(
              (retryState) =>
                claimEnvoyRole(next, WORKER_ROLE, host.context, undefined, retryState),
              roleClaimWords(WORKER_ROLE),
              { log: (line) => lines.push(line), firstDelayMs: 1 }
            ).finally(() => {
              ended = true;
            });
            await until(
              "a failed try, or the claim's end",
              rowProbe(() => lines.length >= 1 || ended)
            );
            expect(holder?.session).toBe(left);

            const inOutage = lines.length;
            down = false;
            await settled("the claim to land", landed);
            expect(holder?.session).toBe(next);
            expect(freed).toEqual([left]);
            const waited = lines.slice(inOutage).filter((line) => line.includes(left));
            expect(waited).toHaveLength(handBacksRefused / LISTENER_CALL_ATTEMPTS);
          }
        );
      })
    );
  }

  for (const { query, first, run } of [
    {
      query: "claim-registers-first",
      first: "the claim's own retry",
      run: async (worker: ClaimingWorker, restore: () => void) => {
        await settled("the claim to land", worker.claim(restore).landed);
        expect(worker.lines).toHaveLength(1);
      },
    },
    {
      query: "start-registers-first",
      first: "the start's retry",
      run: async (worker: ClaimingWorker, restore: () => void) => {
        restore();
        await worker.host.run(() => START_CADENCE_MS);
        expect(worker.host.sent.filter(({ accepted }) => accepted)).toHaveLength(1);
        await settled("the claim to land", worker.claim().landed);
        expect(worker.lines).toEqual([]);
      },
    },
  ]) {
    test(
      `a registration that ${first} gets accepted ends the retries of both`,
      inRow(async () => {
        let down = true;
        await withClaimingWorker(
          query,
          () => (down ? "unreached" : "accept"),
          async (worker) => {
            await run(worker, () => {
              down = false;
            });
            const sent = worker.host.sent.length;
            await worker.host.run(() => 5 * START_CADENCE_MS);
            expect(worker.host.sent).toHaveLength(sent);
            expect(worker.rolePaths).toHaveLength(1);
            expect(worker.infos.filter((message) => message === REGISTERED_NOTE)).toHaveLength(1);
            expect(
              worker.host.notes.filter(({ message }) => message === REGISTERED_NOTE)
            ).toHaveLength(0);
          }
        );
      })
    );
  }
});
