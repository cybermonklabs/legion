import { describe, expect, spyOn, test } from "bun:test";
import { LISTENER_CALL_ATTEMPTS, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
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
import { subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { settled, until } from "@legion/test-fixtures/wait";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "../src/envoy-session";
import { newestReplayState, REPLAY_STATE_ENTRY } from "../src/missed-messages";
import { peer } from "../test/consumer-delivery-session";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  followedTopics,
  type PiFixture,
  rowProbe,
  sessionContext,
  settle,
  UNRACED_PASS_DEADLINE_MS,
  useExtensionHarness,
  withEnvoyTimings,
} from "../test/extension-harness";
import {
  claimGranted,
  inRow,
  natsState,
  pushNatsStatus,
  response,
  responseWithRegistration,
  standInFetch,
  TEST_STREAM_ID,
} from "../test/listener-stand-in";
import type { SessionContext, ToolResult } from "../test/stand-in-host";

useExtensionHarness();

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
  readonly notes: readonly { readonly atMs: number; readonly message: string }[];
  readonly switchTo: (id: string, reason?: "resume" | "new") => Promise<unknown>;
  readonly dropWrites: (drop?: (customType: string, data: unknown) => boolean) => void;
  readonly subscribe: (topics: readonly string[]) => Promise<unknown>;
  readonly start: () => Promise<unknown>;
  readonly run: (endsAt: () => number) => Promise<void>;
}

async function withOutageHost<T>(
  options: {
    readonly query: string;
    readonly firstID: string;
    readonly sessionFile?: string;
    readonly branch?: readonly unknown[];
    readonly transcripts?: true | Readonly<Record<string, readonly unknown[]>>;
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
      sent.push({ atMs, sessionID: registration.sessionID, accepted: answer.ok });
      return answer;
    }
    if (answer === "accept") {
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
    const transcripts = new Map<string, readonly unknown[]>(
      options.transcripts === undefined || options.transcripts === true
        ? []
        : Object.entries(options.transcripts)
    );
    const transcript = (): readonly unknown[] =>
      transcripts.get(hostID) ?? [{ type: "custom", customType: "session-note", data: {} }];
    let dropped: ((customType: string, data: unknown) => boolean) | undefined;
    const base = sessionContext(options.firstID);
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getSessionId: () => hostID,
        getSessionFile: () => options.sessionFile,
        getBranch: () =>
          options.transcripts === undefined ? (options.branch ?? []) : transcript(),
        ...(options.transcripts === undefined ? {} : { getEntries: transcript }),
      },
      setInterval: (run, everyMs) => timeline.every(everyMs, run),
      setTimeout: (run, delayMs) => {
        timeline.after(delayMs, () => void run());
      },
      ui: { ...base.ui, notify: (message) => notes.push({ atMs: timeline.now, message }) },
    };
    await envoyExtension(
      options.transcripts !== undefined
        ? {
            ...fixture.pi,
            appendEntry: (customType, data) => {
              if (dropped?.(customType, data) === true) return;
              fixture.pi.appendEntry(customType, data);
              transcripts.set(hostID, [...transcript(), { type: "custom", customType, data }]);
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
      switchTo: (id, reason) => {
        hostID = id;
        failedAttempts.delete(id);
        return Promise.resolve(fixture.handlers.get("session_switch")?.({ reason }, context));
      },
      dropWrites: (drop) => {
        dropped = drop;
      },
      subscribe: (topics) =>
        Promise.resolve(
          fixture.tools.find((tool) => tool.name === "envoy_subscribe")?.execute("", { topics })
        ),
      start: () => Promise.resolve(fixture.handlers.get("session_start")?.({}, context)),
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
  events: readonly { readonly atMs: number; readonly run: (host: OutageHost) => unknown }[] = []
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
  readonly frame: (topic: string, label: string, storedAt?: Date) => Promise<number>;
  readonly notices: (topic: string) => number;
  readonly remembered: () => readonly string[];
  readonly interestReads: readonly string[];
  readonly answerReads: (
    sessionID: string,
    answer: "unknown" | "row" | readonly string[],
    after?: Promise<void>
  ) => () => void;
  readonly holdClaim: () => { readonly arrived: () => boolean; readonly release: () => void };
}

async function withToolTopics<T>(
  query: string,
  body: (session: ToolTopics) => Promise<T>,
  options: {
    readonly transcripts?: true | Readonly<Record<string, readonly unknown[]>>;
    readonly rows?: true;
  } = {}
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
  const rows = new Map<string, readonly string[]>();
  const interestReads: string[] = [];
  const readAnswers = new Map<
    string,
    {
      readonly answer: "unknown" | "row" | readonly string[];
      readonly after: Promise<void> | undefined;
    }
  >();
  let heldClaim: { arrived: boolean; readonly released: PromiseWithResolvers<void> } | undefined;
  let frames = 0;
  const answerTo = async (registration: Registration): Promise<Answer | Response> => {
    const held = holds.find((each) => each.at === -1 && registration.topics.includes(each.topic));
    if (held !== undefined) {
      held.at = received.length - 1;
      await held.released.promise;
      return held.answer();
    }
    for (const [topic, answer] of answers) {
      if (registration.topics.includes(topic)) return answer;
    }
    return "accept";
  };
  try {
    return await withOutageHost(
      {
        query,
        firstID: id,
        startMs: 0,
        transcripts: options.transcripts,
        answer: async (registration) => {
          received.push(registration);
          const answer = await answerTo(registration);
          if (answer === "accept" || (answer instanceof Response && answer.ok)) {
            rows.set(registration.sessionID, [
              ...new Set([...(rows.get(registration.sessionID) ?? []), ...registration.topics]),
            ]);
          }
          return answer;
        },
        other: async (url, _timeline, init) => {
          const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
          if (url.pathname === "/v1/interests/unsubscribe") {
            const topics: string[] = Array.isArray(request.topics) ? request.topics : [];
            unsubscribed.push(...topics);
            const session = String(request.session_id);
            const row = rows.get(session);
            if (row !== undefined) {
              rows.set(
                session,
                row.filter((topic) => !topics.includes(topic))
              );
            }
            return response({});
          }
          if (url.pathname === "/v1/roles/set") {
            const held = heldClaim;
            if (held !== undefined) {
              heldClaim = undefined;
              held.arrived = true;
              await held.released.promise;
            }
            return claimGranted(String(request.session_id), String(request.role));
          }
          if (
            options.transcripts !== undefined &&
            url.pathname.startsWith("/v1/interests/") &&
            (init?.method ?? "GET") === "GET"
          ) {
            const session = decodeURIComponent(url.pathname.slice("/v1/interests/".length));
            interestReads.push(session);
            const read = readAnswers.get(session);
            await read?.after;
            if (read?.answer === "unknown") {
              return Response.json({ error: "listener overloaded" }, { status: 503 });
            }
            return response({
              session_id: session,
              machine_id: "test",
              dir: "/tmp",
              topics: Array.isArray(read?.answer)
                ? read.answer
                : options.rows === true
                  ? (rows.get(session) ?? [])
                  : [],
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
            const held = { topic, answer, released: Promise.withResolvers<void>(), at: -1 };
            holds.push(held);
            return { at: () => held.at, release: () => held.released.resolve() };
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
          frame: async (topic, label, storedAt = new Date()) => {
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
              [RelayHeader.storedAt]: storedAt.toISOString(),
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
          remembered: () => rememberedTopics(newestReplayState(host.fixture.entries)?.topics),
          interestReads,
          answerReads: (sessionID, answer, after) => {
            readAnswers.set(sessionID, { answer, after });
            return () => readAnswers.delete(sessionID);
          },
          holdClaim: () => {
            const held = { arrived: false, released: Promise.withResolvers<void>() };
            heldClaim = held;
            return { arrived: () => held.arrived, release: () => held.released.resolve() };
          },
        });
      }
    );
  } finally {
    for (const held of holds) held.released.resolve();
    heldClaim?.released.resolve();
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
      "a session told that a registration reached no listener is told it registers again within 15 s, as the heartbeat says, and never that it waits for every heartbeat",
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
            const promise =
              "; the session registers again within 15 s until a registration is accepted";
            expect(lines("inbound messages are unavailable")).toHaveLength(1);
            expect(lines("inbound messages are unavailable")[0]?.endsWith(promise)).toBe(true);
            expect(lines("registry heartbeat failed")).toHaveLength(1);
            expect(lines("registry heartbeat failed")[0]?.endsWith(promise)).toBe(true);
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
        expect(sent[0]).toEqual({ atMs: 34_000, sessionID: "ses_switched", accepted: false });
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
        expect(sent.find((each) => each.sessionID === B)).toMatchObject({ accepted: false });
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
        expect(sent.find((each) => each.sessionID === B)).toMatchObject({ accepted: false });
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
              ).toHaveLength(1);
              release.resolve();
              await until(
                "the held registration's last attempt",
                rowProbe(() => attempts >= LISTENER_CALL_ATTEMPTS)
              );
              await settle();
              await host.run(() => START_CADENCE_MS - 1);
              expect(host.sent[0]).toMatchObject({ atMs: 0, accepted: false });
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
            await host.run(() => SESSION_HEARTBEAT_MS - 1);
            expect(host.sent).toEqual([
              { atMs: 0, sessionID: "ses_start_unavailable", accepted: false },
              { atMs: START_CADENCE_MS, sessionID: "ses_start_unavailable", accepted: false },
              { atMs: START_CADENCE_MS * 2, sessionID: "ses_start_unavailable", accepted: true },
            ]);
            expect(START_CADENCE_MS * 2 - BACK_MS).toBeLessThanOrEqual(WITHIN_MS);
            expect(
              host.notes.filter(({ message }) => message === "envoy: this session is registered")
            ).toEqual([
              { atMs: START_CADENCE_MS * 2, message: "envoy: this session is registered" },
            ]);
          }
        );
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
              { atMs: 0, sessionID: "ses_start_completed_false", accepted: true },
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
                expect(host.sent).toContainEqual({ atMs: 500, sessionID: id, accepted: true });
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
            ).toEqual([
              { atMs: START_CADENCE_MS * 3, message: "envoy: this session is registered" },
            ]);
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
            ).toEqual([
              { atMs: START_CADENCE_MS + 1_000, message: "envoy: this session is registered" },
            ]);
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
                details: { added: [], registrationError: expect.any(String) },
              });
              const next = received.filter(({ sessionID }) => sessionID === B);
              expect(next.length).toBeGreaterThan(0);
              expect(next.every(({ topics }) => !topics.includes(SLOW))).toBe(true);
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
                    ? { added: [], refused: [topic] }
                    : { added: [], registrationError: expect.any(String) },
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
          const received: { readonly atMs: number; readonly topics: readonly string[] }[] = [];
          let subscribed: Promise<unknown> | undefined;
          await withOutageHost(
            {
              query: `staged-tool-${answer}`,
              firstID: "ses_staged_tool",
              startMs: 0,
              answer: (registration, timeline) => {
                received.push({ atMs: timeline.now, topics: registration.topics });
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
                    : { added: [topic], registrationError: expect.any(String) },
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
            expect(registered()).toHaveLength(1);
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
            ).toEqual([
              { atMs: START_CADENCE_MS * 2, message: "envoy: this session is registered" },
            ]);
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
          captured = host;
          await host.start();
          await host.fixture.tools
            .find((tool) => tool.name === "envoy_role_set")
            ?.execute("", { role });
          events(host, () => {
            failed.resolve();
          });
          await host.run(() => 21_000 + 1_000);
        }
      );
      if (captured === undefined) throw new Error("the outage host never ran");
      return captured;
    }

    const tickFailed = (host: OutageHost) =>
      until(
        "the tick to fail at its role read",
        rowProbe(() =>
          host.notes.some(({ message }) => message.includes("registry heartbeat failed"))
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
                await tickFailed(host);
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
        expect(outages).toHaveLength(1);
        expect(outages[0]).toContain("; retrying once in 20 s, then every heartbeat");
        expect(outages[0]).not.toContain("within 15 s");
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
  });

  describe("a subscribe tool's new topic while its registration waits", () => {
    const FIRST = "notifications.team.first";
    const SECOND = "notifications.team.second";
    const REFUSED = "notifications.team.refused";
    const projectRefused = (topic: string) => () =>
      Response.json(projectRefusal([topic], "topic_not_in_project"), { status: 403 });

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
          const askingFirst = session.tool("envoy_subscribe", { topics: [FIRST] });
          await until(
            "the first tool's registration at the listener",
            rowProbe(() => first.at() >= 0)
          );
          const second = session.hold(SECOND);
          const askingSecond = session.tool("envoy_subscribe", { topics: [SECOND] });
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
          let unsubscribeAnswered = false;
          const unsubscribing = session
            .tool("envoy_unsubscribe", { topics: [FIRST] })
            .finally(() => {
              unsubscribeAnswered = true;
            });
          await until(
            "the unsubscribe to answer or reach the listener",
            rowProbe(() => unsubscribeAnswered || session.unsubscribed.includes(FIRST))
          );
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
          const answered = await session.tool("envoy_subscribe", { topics: [SECOND] });
          expect({ added: answered.details.added, notices: session.notices(FIRST) }).toEqual({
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
          const answered = await session.tool("envoy_subscribe", { topics: [FIRST] });
          expect({
            refused: answered.details.refused,
            notices: session.notices(FIRST),
          }).toEqual({ refused: [FIRST], notices: 1 });
        })
      )
    );

    test(
      "a new topic the tool adds is, once its registration is accepted, among the topics a resume remembers as the session's own",
      inRow(() =>
        withToolTopics("tool-topic-added-remembered", async (session) => {
          const answered = await session.tool("envoy_subscribe", { topics: [FIRST] });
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
            const claimed = await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
            expect({
              already: claimed.details.already,
              rememberedBefore,
              remembered: session.remembered().includes(ROLE_TOPIC),
            }).toEqual({ already: [ROLE_TOPIC], rememberedBefore: false, remembered: true });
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
            const claimed = await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
            await session.tool("envoy_role_set", { role: "legion-reviewer" });
            const next = await session.reconnect();
            expect({
              already: claimed.details.already,
              followed: (await session.followed()).includes(ROLE_TOPIC),
              carried: next.some(({ topics }) => topics.includes(ROLE_TOPIC)),
            }).toEqual({ already: [ROLE_TOPIC], followed: true, carried: true });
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
            const claiming = session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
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
            }).toEqual({ already: [ROLE_TOPIC], followed: true, carried: true });
          })
        )
      )
    );

    test(
      "a topic whose tool's registration was accepted is unsubscribed at the listener when the session unsubscribes it",
      inRow(() =>
        withToolTopics("tool-topic-accepted-unsubscribed", async (session) => {
          const answered = await session.tool("envoy_subscribe", { topics: [FIRST] });
          await session.tool("envoy_unsubscribe", { topics: [FIRST] });
          expect({
            added: answered.details.added,
            failed: answered.details.registrationError,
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
          const answered = await session.tool("envoy_subscribe", { topics: [FIRST] });
          answerAgain();
          await session.tool("envoy_unsubscribe", { topics: [FIRST] });
          expect({
            added: answered.details.added,
            failed: typeof answered.details.registrationError,
            unsubscribed: session.unsubscribed.includes(FIRST),
          }).toEqual({ added: [FIRST], failed: "string", unsubscribed: true });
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
            const claiming = session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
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
            const answered = await session.tool("envoy_subscribe", { topics: [FIRST] });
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
      "a topic whose tool's registration met a 503 stays out of the session file's record, so a return to the session after a switch away does not carry it",
      inRow(() =>
        withToolTopics(
          "tool-topic-failed-return",
          async (session) => {
            const answerAgain = session.answerAll(FIRST, "unavailable");
            const answered = await session.tool("envoy_subscribe", { topics: [FIRST] });
            answerAgain();
            const remembered = session.remembered().includes(FIRST);
            const onReturn = await awayAndBack(session, "ses_tool_topic_failed_return_b");
            expect({
              added: answered.details.added,
              remembered,
              followed: (await session.followed()).includes(FIRST),
              registeredOnReturn: onReturn.length > 0,
              carriedOnReturn: onReturn.some(({ topics }) => topics.includes(FIRST)),
            }).toEqual({
              added: [FIRST],
              remembered: false,
              followed: false,
              registeredOnReturn: true,
              carriedOnReturn: false,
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
            const askingFirst = session.tool("envoy_subscribe", { topics: [FIRST] });
            await until(
              "the first tool's registration at the listener",
              rowProbe(() => first.at() >= 0)
            );
            const askingSecond = session.tool("envoy_subscribe", { topics: [SECOND] });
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

    test.each([
      ["carries it, as the listener stored it in the session's row", "accept"],
      ["does not carry it, as the listener never stored it", "unavailable"],
    ] as const)(
      "of two topics asked for in one turn, the one whose registration still waits at a switch away stays out of the session file's record, and a return to the session %s",
      (_listener, answer) =>
        inRow(() =>
          withToolTopics(
            `tool-topic-pending-return-${answer}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              session.answerAll(SECOND, answer);
              const first = session.hold(FIRST);
              const askingFirst = session.tool("envoy_subscribe", { topics: [FIRST] });
              await until(
                "the first tool's registration at the listener",
                rowProbe(() => first.at() >= 0)
              );
              const second = session.hold(SECOND, () => answer);
              const askingSecond = session.tool("envoy_subscribe", { topics: [SECOND] });
              await settle();
              first.release();
              await askingFirst;
              await until(
                "the second tool's registration at the listener",
                rowProbe(() => second.at() >= 0)
              );
              const remembered = session.remembered();
              const left = session.host.switchTo(
                `ses_tool_topic_pending_return_${answer}_b`,
                "new"
              );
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
                secondFollowed: (await session.followed()).includes(SECOND),
              }).toEqual({
                secondAdded: [],
                remembered: { first: true, second: false },
                registeredOnReturn: true,
                firstOnReturn: true,
                secondOnReturn: answer === "accept",
                secondFollowed: answer === "accept",
              });
            },
            { transcripts: true, rows: true }
          )
        )()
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
      "a private stream subject a tool followed successfully is not followed again when the session returns after a switch away, as after a resume",
      inRow(() =>
        withToolTopics(
          "tool-topic-private-return",
          async (session) => {
            const peerSubject = "notifications.agent.ses_tool_topic_peer";
            const answered = await session.tool("envoy_subscribe", { topics: [peerSubject] });
            await awayAndBack(session, "ses_tool_topic_private_return_b");
            expect({
              added: answered.details.added,
              followed: (await session.followed()).includes(peerSubject),
            }).toEqual({ added: [peerSubject], followed: false });
          },
          { transcripts: true }
        )
      )
    );
  });

  describe("the topics a session follows across a session switch", () => {
    const OWN = "notifications.team.own";
    const OTHER = "notifications.team.other";
    const recording = (id: string, topics: readonly string[]) => ({
      [id]: [
        {
          type: "custom",
          customType: REPLAY_STATE_ENTRY,
          data: { topics: [`notifications.agent.${id}`, ...topics] },
        },
      ],
    });
    const LATER = "notifications.team.later";
    const switchSubscribingAsRelayOpens = async (
      session: ToolTopics,
      id: string,
      reason: "resume" | "new"
    ) => {
      const before = session.received.length;
      const relayOpened = Promise.withResolvers<void>();
      const flushes = natsState.flushes.length;
      natsState.heldFlush = relayOpened.promise;
      try {
        const switched = session.host.switchTo(id, reason);
        await until(
          "the switched-to session's relay subject to wait for its flush",
          rowProbe(() => natsState.flushes.length > flushes)
        );
        const subscribed = await session.tool("envoy_subscribe", { topics: [LATER] });
        natsState.heldFlush = undefined;
        relayOpened.resolve();
        await switched;
        return {
          added: subscribed.details.added,
          registered: session.received.slice(before).filter(({ sessionID }) => sessionID === id),
        };
      } finally {
        natsState.heldFlush = undefined;
        relayOpened.resolve();
      }
    };

    test.each(["resume", "new"] as const)(
      "the session a %s switch opens carries none of the topics the left session followed, accepted ones included",
      (reason) =>
        inRow(() =>
          withToolTopics(
            `switch-leaves-follows-${reason}`,
            async (session) => {
              const next = `ses_switch_leaves_follows_${reason}_b`;
              const answered = await session.tool("envoy_subscribe", { topics: [OWN] });
              const before = session.received.length;
              await session.host.switchTo(next, reason);
              const byNext = session.received
                .slice(before)
                .filter(({ sessionID }) => sessionID === next);
              expect({
                added: answered.details.added,
                failed: answered.details.registrationError,
                firstByNext: byNext[0]?.topics,
                carriedByNext: byNext.some(({ topics }) => topics.includes(OWN)),
                followed: (await session.followed()).includes(OWN),
              }).toEqual({
                added: [OWN],
                failed: undefined,
                firstByNext: [`notifications.agent.${next}`],
                carriedByNext: false,
                followed: false,
              });
            },
            { transcripts: true }
          )
        )()
    );

    test.each([
      ["its session file written", "written"],
      ["every write to its session file dropped", "lost"],
      ["every write to its session file dropped and its topic never stored", "never stored"],
    ] as const)(
      "a session the host leaves and returns to, with %s, carries again the topics the listener stored for it and delivers a frame stored on them while away, and carries none the other session followed",
      (_file, kind) =>
        inRow(() => {
          const query = `switch-away-and-back-${kind.replace(" ", "-")}`;
          const id = `ses_${query.replaceAll("-", "_")}`;
          return withToolTopics(
            query,
            async (session) => {
              const other = `${id}_b`;
              const stored = kind !== "never stored";
              if (kind !== "written") session.host.dropWrites(() => true);
              if (!stored) session.answerAll(OWN, "unavailable");
              const own = await session.tool("envoy_subscribe", { topics: [OWN] });
              session.host.dropWrites();
              const transcript = (session.host.context.sessionManager.getBranch?.() ?? []).length;
              await session.host.switchTo(other, "new");
              const others = await session.tool("envoy_subscribe", { topics: [OTHER] });
              const storedAt = new Date();
              const realNow = Date.now;
              const clock = spyOn(Date, "now").mockImplementation(() => realNow() + 60_000);
              try {
                const before = session.received.length;
                await session.host.switchTo(id, "resume");
                const onReturn = session.received
                  .slice(before)
                  .filter(({ sessionID }) => sessionID === id);
                const followed = await session.followed();
                expect({
                  added: [own.details.added, others.details.added],
                  transcript: transcript > 0,
                  firstOnReturn: onReturn[0]?.topics,
                  carriedOther: onReturn.some(({ topics }) => topics.includes(OTHER)),
                  followed: [OWN, OTHER].filter((topic) => followed.includes(topic)),
                  shown: await session.frame(OWN, query, storedAt),
                }).toEqual({
                  added: [[OWN], [OTHER]],
                  transcript: kind === "written",
                  firstOnReturn: [`notifications.agent.${id}`, ...(stored ? [OWN] : [])],
                  carriedOther: false,
                  followed: stored ? [OWN] : [],
                  shown: stored ? 1 : 0,
                });
              } finally {
                clock.mockRestore();
              }
            },
            { transcripts: kind === "written" ? true : { [id]: [] }, rows: true }
          );
        })()
    );

    test.each([
      ["topics it can follow", [OTHER]],
      ["also a topic that does not expand", [OTHER, "notifications.>"]],
    ] as const)(
      "a switch to a session whose record holds %s completes, deregistering the left session, and the session switched to carries exactly the recorded topics it can follow",
      (_record, topics) =>
        inRow(() => {
          const next = `ses_switch_to_recorded_${topics.length}_b`;
          return withToolTopics(
            `switch-to-recorded-${topics.length}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const before = session.received.length;
              const switched = await session.host.switchTo(next, "resume").then(
                () => "switched",
                (error: unknown) => String(error)
              );
              const byNext = session.received
                .slice(before)
                .filter(({ sessionID }) => sessionID === next);
              expect({
                switched,
                leftDeregistered: session.host.deleted.some(({ sessionID }) => sessionID === id),
                firstByNext: byNext[0]?.topics,
                followed: (await session.followed()).includes(OTHER),
              }).toEqual({
                switched: "switched",
                leftDeregistered: true,
                firstByNext: [`notifications.agent.${next}`, OTHER],
                followed: true,
              });
            },
            { transcripts: recording(next, topics) }
          );
        })()
    );

    test(
      "a role topic the held role follows stays followed and carried through a switch that keeps the role",
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics(
            "switch-keeps-role-topic",
            async (session) => {
              const next = "ses_switch_keeps_role_topic_b";
              await session.tool("envoy_role_set", { role: ROLE });
              const before = session.received.length;
              await session.host.switchTo(next);
              const byNext = session.received
                .slice(before)
                .filter(({ sessionID }) => sessionID === next);
              expect({
                registeredByNext: byNext.length > 0,
                carriedByNext: byNext.every(({ topics }) => topics.includes(ROLE_TOPIC)),
                followed: (await session.followed()).includes(ROLE_TOPIC),
              }).toEqual({ registeredByNext: true, carriedByNext: true, followed: true });
            },
            { transcripts: true }
          )
        )
      )
    );

    test(
      "a role topic the left session's tool claimed is neither followed nor carried by the session a new switch opens once the role ends",
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics(
            "switch-ends-claimed-role-topic",
            async (session) => {
              const next = "ses_switch_ends_claimed_role_topic_b";
              await session.tool("envoy_role_set", { role: ROLE });
              const claimed = await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
              const before = session.received.length;
              await session.host.switchTo(next, "new");
              const byNext = session.received
                .slice(before)
                .filter(({ sessionID }) => sessionID === next);
              expect({
                already: claimed.details.already,
                failed: claimed.details.registrationError,
                registeredByNext: byNext.length > 0,
                carriedByNext: byNext.some(({ topics }) => topics.includes(ROLE_TOPIC)),
                followed: (await session.followed()).includes(ROLE_TOPIC),
              }).toEqual({
                already: [ROLE_TOPIC],
                failed: undefined,
                registeredByNext: true,
                carriedByNext: false,
                followed: false,
              });
            },
            { transcripts: true }
          )
        )
      )
    );

    test.each(["dropped", "written"] as const)(
      "a topic the listener accepted for a session, its record write %s, is followed and carried again when the host returns, by a registration sent while the return opens its relay too, and a frame stored on it while the host was away is delivered",
      (write) =>
        inRow(() =>
          withToolTopics(
            `switch-return-follows-row-${write}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const other = `ses_switch_return_follows_row_${write}_b`;
              if (write === "dropped") {
                session.host.dropWrites(
                  (customType, data) =>
                    customType === REPLAY_STATE_ENTRY &&
                    typeof data === "object" &&
                    data !== null &&
                    "topics" in data &&
                    Array.isArray(data.topics) &&
                    data.topics.includes(OWN)
                );
              }
              const own = await session.tool("envoy_subscribe", { topics: [OWN] });
              session.host.dropWrites();
              const remembered = session.remembered().includes(OWN);
              const left = session.received.length;
              await session.host.switchTo(other, "new");
              const byOther = session.received
                .slice(left)
                .filter(({ sessionID }) => sessionID === other);
              const others = await session.tool("envoy_subscribe", { topics: [OTHER] });
              const storedAt = new Date();
              const realNow = Date.now;
              const clock = spyOn(Date, "now").mockImplementation(() => realNow() + 60_000);
              try {
                const later = await switchSubscribingAsRelayOpens(session, id, "resume");
                const onReturn = later.registered;
                const followed = await session.followed();
                expect({
                  added: [own.details.added, others.details.added, later.added],
                  remembered,
                  firstByOther: byOther[0]?.topics,
                  firstOnReturn: onReturn[0]?.topics,
                  carriedOther: onReturn.some(({ topics }) => topics.includes(OTHER)),
                  followed: [OWN, OTHER, LATER].filter((topic) => followed.includes(topic)),
                  shown: await session.frame(OWN, `switch-return-follows-row-${write}`, storedAt),
                }).toEqual({
                  added: [[OWN], [OTHER], [LATER]],
                  remembered: write === "written",
                  firstByOther: [`notifications.agent.${other}`],
                  firstOnReturn: [`notifications.agent.${id}`, OWN, LATER],
                  carriedOther: false,
                  followed: [OWN, LATER],
                  shown: 1,
                });
              } finally {
                clock.mockRestore();
              }
            },
            { transcripts: true, rows: true }
          )
        )()
    );

    test.each(["holds", "lacks"] as const)(
      "the session a new switch opens, whose record %s a topic the left session's ended role held as a plugin's notice, carries that topic exactly when its record holds it, from a registration sent while it opens its relay on",
      (record) =>
        inRow(() => {
          const next = `ses_switch_notice_record_${record}_b`;
          const NOTICE = "notifications.team.notice";
          return withToolTopics(
            `switch-notice-record-${record}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              await session.tool("envoy_role_set", { role: ROLE });
              await subscribeLegionNotice(id, NOTICE, session.host.context, ROLE);
              const noticed = (await session.followed()).includes(NOTICE);
              const { added, registered } = await switchSubscribingAsRelayOpens(
                session,
                next,
                "new"
              );
              expect({
                noticed,
                added,
                firstByNext: registered[0]?.topics,
                followed: (await session.followed()).includes(NOTICE),
              }).toEqual({
                noticed: true,
                added: [LATER],
                firstByNext: [
                  `notifications.agent.${next}`,
                  record === "holds" ? NOTICE : OTHER,
                  LATER,
                ],
                followed: record === "holds",
              });
            },
            { transcripts: recording(next, record === "holds" ? [NOTICE] : [OTHER]) }
          );
        })()
    );

    test.each([
      ["answered unknown", "unknown"],
      ["answered", "row"],
    ] as const)(
      "a pass of a session the host left that outlives its deadline in its interest read, %s afterwards, leaves the relay of the session the host moved to open",
      (_read, answer) =>
        inRow(() =>
          withEnvoyTimings({ heartbeatMs: 25, passDeadlineMs: 600 }, () =>
            withToolTopics(
              `switch-abandoned-read-${answer}`,
              async (session) => {
                const id = session.host.context.sessionManager.getSessionId();
                const next = `${id}_b`;
                await session.host.switchTo(`${id}_c`, "new");
                const readAnswered = Promise.withResolvers<void>();
                session.answerReads(id, answer, readAnswered.promise);
                const reads = session.interestReads.length;
                const readsOfLeft = () =>
                  session.interestReads.slice(reads).filter((read) => read === id).length;
                const returned = session.host.switchTo(id, "resume");
                await until(
                  "the return's interest read",
                  rowProbe(() => readsOfLeft() > 0)
                );
                await returned;
                await session.host.switchTo(next, "new");
                const relay = natsState.controls.get(deliverSubject(next));
                readAnswered.resolve();
                await until(
                  "every attempt of the left pass's interest read to be answered",
                  rowProbe(
                    () => readsOfLeft() >= (answer === "unknown" ? LISTENER_CALL_ATTEMPTS : 1)
                  )
                );
                await settle();
                const open = relay?.active() === true;
                expect({
                  open,
                  shown: open
                    ? await session.frame(`notifications.agent.${next}`, `abandoned-read-${answer}`)
                    : 0,
                }).toEqual({ open: true, shown: 1 });
              },
              { transcripts: true }
            )
          )
        )()
    );

    test.each(["after", "before"] as const)(
      "a claim of the left session's recorded role answered %s a new switch leaves the session switched to registering and following none of the role's topics",
      (lands) =>
        inRow(() =>
          withRoleTopic(() =>
            withToolTopics(
              `switch-late-claim-${lands}`,
              async (session) => {
                const id = session.host.context.sessionManager.getSessionId();
                const next = `${id}_b`;
                await session.tool("envoy_role_set", { role: ROLE });
                await session.host.switchTo(`${id}_c`, "new");
                const claim = session.holdClaim();
                const returned = session.host.switchTo(id, "resume");
                await until(
                  "the return's claim of its recorded role",
                  rowProbe(() => claim.arrived())
                );
                if (lands === "before") {
                  claim.release();
                  await returned;
                }
                const before = session.received.length;
                const switched = session.host.switchTo(next, "new");
                claim.release();
                await returned;
                await switched;
                const byNext = session.received
                  .slice(before)
                  .filter(({ sessionID }) => sessionID === next);
                expect({
                  firstByNext: byNext[0]?.topics,
                  followed: (await session.followed()).includes(ROLE_TOPIC),
                }).toEqual({ firstByNext: [`notifications.agent.${next}`], followed: false });
              },
              { transcripts: true }
            )
          )
        )()
    );

    test.each([
      [
        "carries the topic the listener stored and delivers a frame stored on it while away",
        "stored",
      ],
      ["does not carry a topic the listener never stored", "never stored"],
    ] as const)(
      "a return to a session whose record write was dropped and whose interest read fails %s",
      (_outcome, kind) =>
        inRow(() =>
          withToolTopics(
            `switch-return-unknown-row-${kind.replace(" ", "-")}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const stored = kind === "stored";
              session.host.dropWrites(
                (customType, data) =>
                  customType === REPLAY_STATE_ENTRY &&
                  typeof data === "object" &&
                  data !== null &&
                  "topics" in data &&
                  Array.isArray(data.topics) &&
                  data.topics.includes(OWN)
              );
              if (!stored) session.answerAll(OWN, "unavailable");
              const own = await session.tool("envoy_subscribe", { topics: [OWN] });
              session.host.dropWrites();
              await session.host.switchTo(`${id}_b`, "new");
              await session.tool("envoy_subscribe", { topics: [OTHER] });
              const storedAt = new Date();
              session.answerReads(id, "unknown");
              const realNow = Date.now;
              const clock = spyOn(Date, "now").mockImplementation(() => realNow() + 60_000);
              try {
                const before = session.received.length;
                await session.host.switchTo(id, "resume");
                const onReturn = session.received
                  .slice(before)
                  .filter(({ sessionID }) => sessionID === id);
                const followed = await session.followed();
                const shown = stored ? await session.frame(OWN, "unknown-row", storedAt) : 0;
                expect({
                  added: own.details.added,
                  firstOnReturn: onReturn[0]?.topics,
                  followed: [OWN, OTHER].filter((topic) => followed.includes(topic)),
                  shown,
                }).toEqual({
                  added: [OWN],
                  firstOnReturn: [`notifications.agent.${id}`, ...(stored ? [OWN] : [])],
                  followed: stored ? [OWN] : [],
                  shown: stored ? 1 : 0,
                });
              } finally {
                clock.mockRestore();
              }
            },
            { transcripts: true, rows: true }
          )
        )()
    );

    test.each([
      ["fails, by a later pass once the read answers", "unknown"],
      ["answers, by the return", "row"],
    ] as const)(
      "a topic only the listener's row holds for a session the host returns to, whose interest read %s, is followed",
      (_read, answer) =>
        inRow(() =>
          withToolTopics(
            `switch-return-row-only-${answer}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const row = [`notifications.agent.${id}`, OWN];
              await session.host.switchTo(`${id}_b`, "new");
              session.answerReads(id, answer === "unknown" ? "unknown" : row);
              await session.host.switchTo(id, "resume");
              const onReturn = (await session.followed()).includes(OWN);
              session.answerReads(id, row);
              const before = session.received.length;
              await session.host.run(() => SESSION_HEARTBEAT_MS);
              await until(
                "the later pass's registration",
                rowProbe(() =>
                  session.received.slice(before).some(({ sessionID }) => sessionID === id)
                )
              );
              expect({
                onReturn,
                carriedLater: session.received
                  .slice(before)
                  .some(({ sessionID, topics }) => sessionID === id && topics.includes(OWN)),
                followedLater: (await session.followed()).includes(OWN),
              }).toEqual({ onReturn: answer === "row", carriedLater: true, followedLater: true });
            },
            { transcripts: true }
          )
        )()
    );

    test.each([
      ["while the returning session's interest read is held", "held"],
      ["after the returning session's interest read is answered", "answered"],
    ] as const)(
      "a subscribe tool called %s answers its real result, and a registration of the session carries its topic",
      (_when, read) =>
        inRow(() =>
          withToolTopics(
            `switch-return-tool-during-read-${read}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              await session.host.switchTo(`${id}_b`, "new");
              const readAnswered = Promise.withResolvers<void>();
              if (read === "held") session.answerReads(id, "row", readAnswered.promise);
              const reads = session.interestReads.length;
              const returned = session.host.switchTo(id, "resume");
              if (read === "held") {
                await until(
                  "the return's interest read",
                  rowProbe(() => session.interestReads.slice(reads).includes(id))
                );
              } else {
                await returned;
              }
              const before = session.received.length;
              const asking = session.tool("envoy_subscribe", { topics: [LATER] });
              await settle();
              readAnswered.resolve();
              const answered = await asking;
              await returned;
              const byReturn = session.received
                .slice(before)
                .filter(({ sessionID }) => sessionID === id);
              expect({
                added: answered.details.added,
                registrationError: answered.details.registrationError,
                carried: byReturn.some(({ topics }) => topics.includes(LATER)),
                followed: (await session.followed()).includes(LATER),
              }).toEqual({
                added: [LATER],
                registrationError: undefined,
                carried: true,
                followed: true,
              });
            },
            { transcripts: true }
          )
        )()
    );

    test.each([
      ["stored after the switch keeps its follow time until a known read follows it", "accept"],
      ["never stored loses its kept follow time once a known read leaves it out", "unavailable"],
    ] as const)(
      "on a return whose interest read fails, a topic whose registration on the wire at the switch the listener %s",
      (_outcome, answer) =>
        inRow(() =>
          withToolTopics(
            `switch-return-wire-clock-${answer}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const stored = answer === "accept";
              session.answerAll(OWN, answer);
              const held = session.hold(OWN, () => answer);
              const asking = session.tool("envoy_subscribe", { topics: [OWN] });
              await until(
                "the tool's registration at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const left = session.host.switchTo(`${id}_b`, "new");
              await settle();
              held.release();
              await left;
              await asking;
              const storedAt = new Date();
              session.answerReads(id, "unknown");
              const realNow = Date.now;
              const clock = spyOn(Date, "now").mockImplementation(() => realNow() + 60_000);
              try {
                await session.host.switchTo(id, "resume");
                const beforeKnown = stored
                  ? await session.frame(OWN, `wire-clock-before-${answer}`, storedAt)
                  : 0;
                session.answerReads(id, "row");
                const before = session.received.length;
                await session.host.run(() => SESSION_HEARTBEAT_MS);
                await until(
                  "the later pass's registration",
                  rowProbe(() =>
                    session.received.slice(before).some(({ sessionID }) => sessionID === id)
                  )
                );
                expect({
                  beforeKnown,
                  carriedLater: session.received
                    .slice(before)
                    .some(({ sessionID, topics }) => sessionID === id && topics.includes(OWN)),
                  followedLater: (await session.followed()).includes(OWN),
                  afterKnown: await session.frame(OWN, `wire-clock-after-${answer}`, storedAt),
                }).toEqual({
                  beforeKnown: stored ? 1 : 0,
                  carriedLater: stored,
                  followedLater: stored,
                  afterKnown: stored ? 1 : 0,
                });
              } finally {
                clock.mockRestore();
              }
            },
            { transcripts: true, rows: true }
          )
        )()
    );
  });
});
