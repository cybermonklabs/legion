import { describe, expect, spyOn, test } from "bun:test";
import { LISTENER_CALL_ATTEMPTS, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import { deliverSubject, FOLLOW_CLOCK_ALLOWANCE_MS } from "@legion/envoy-client/consumer-delivery";
import * as deliveryLedger from "@legion/envoy-client/delivery-ledger";
import { subscriptionRemovedTopics } from "@legion/envoy-client/dispatch-subscribe";
import * as registrationLanes from "@legion/envoy-client/registration-lane";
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
import {
  CONSUMER_STATE_ENTRY,
  consumerSnapshot,
  newestReplayState,
  REPLAY_STATE_ENTRY,
} from "../src/missed-messages";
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
  rowFetch,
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
  readonly moveTo: (id: string) => void;
  readonly treeTo: (branch: readonly unknown[]) => Promise<unknown>;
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
    readonly transcripts?: boolean;
    readonly drop?: (customType: string, data: unknown) => boolean;
    readonly records?: Readonly<Record<string, readonly unknown[]>>;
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
    const transcripts = new Map<string, unknown[]>(
      Object.entries(options.records ?? {}).map(([id, entries]) => [id, [...entries]])
    );
    const branches = new Map<string, readonly unknown[]>();
    const transcript = (): readonly unknown[] => [
      { type: "custom", customType: "session-note", data: {} },
      ...(transcripts.get(hostID) ?? []),
    ];
    const base = sessionContext(options.firstID);
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getSessionId: () => hostID,
        getSessionFile: () => options.sessionFile,
        getBranch: () =>
          options.transcripts === true
            ? (branches.get(hostID) ?? transcript())
            : (options.branch ?? []),
        ...(options.transcripts === true ? { getEntries: transcript } : {}),
      },
      setInterval: (run, everyMs) => timeline.every(everyMs, run),
      setTimeout: (run, delayMs) => {
        timeline.after(delayMs, () => void run());
      },
      ui: { ...base.ui, notify: (message) => notes.push({ atMs: timeline.now, message }) },
    };
    await envoyExtension(
      options.transcripts === true
        ? {
            ...fixture.pi,
            appendEntry: (customType, data) => {
              if (options.drop?.(customType, data) === true) return;
              fixture.pi.appendEntry(customType, data);
              transcripts.set(hostID, [
                ...(transcripts.get(hostID) ?? []),
                { type: "custom", customType, data },
              ]);
              const branch = branches.get(hostID);
              if (branch !== undefined) {
                branches.set(hostID, [...branch, { type: "custom", customType, data }]);
              }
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
      moveTo: (id) => {
        hostID = id;
        failedAttempts.delete(id);
      },
      treeTo: (branch) => {
        branches.set(hostID, branch);
        return Promise.resolve(fixture.handlers.get("session_tree")?.({}, context));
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
  readonly unsubscribes: readonly Registration[];
  readonly hold: (topic: string, answer?: () => Answer | Response) => HeldRegistration;
  readonly answerAll: (topic: string, answer: Answer) => () => void;
  readonly tool: (name: string, parameters: Record<string, unknown>) => Promise<ToolResult>;
  readonly followed: () => Promise<readonly string[]>;
  readonly reconnect: () => Promise<readonly Registration[]>;
  readonly frame: (topic: string, label: string, storedAt?: Date) => Promise<number>;
  readonly notices: (topic: string) => number;
  readonly remembered: () => readonly string[];
  readonly row: (sessionID: string) => readonly string[];
  readonly answerReads: (
    sessionID: string,
    answer: "unknown" | "row" | readonly string[],
    after?: Promise<void>
  ) => void;
  readonly answeredReads: (sessionID: string) => number;
  readonly holdClaim: () => { readonly arrived: () => boolean; readonly release: () => void };
  readonly answerHolders: (answer: "unknown" | Readonly<Record<string, string>>) => void;
  readonly removal: (topic: string, storedAt?: Date) => void;
}

async function withToolTopics<T>(
  query: string,
  body: (session: ToolTopics) => Promise<T>,
  options: {
    readonly transcripts?: boolean;
    readonly rows?: true;
    readonly drop?: (customType: string, data: unknown) => boolean;
    readonly records?: Readonly<Record<string, readonly unknown[]>>;
    readonly firstID?: string;
    readonly sessionFile?: string;
    readonly claims?: "grant" | "409self";
  } = {}
): Promise<T> {
  const id = `ses_${query.replaceAll("-", "_")}`;
  const received: Registration[] = [];
  const unsubscribed: string[] = [];
  const unsubscribes: Registration[] = [];
  const holders = new Map<string, string>();
  let holderReads: "unknown" | Readonly<Record<string, string>> | undefined;
  let heldClaim: { arrived: boolean; readonly released: PromiseWithResolvers<void> } | undefined;
  const holds: {
    readonly topic: string;
    readonly answer: () => Answer | Response;
    readonly released: PromiseWithResolvers<void>;
    at: number;
  }[] = [];
  const answers = new Map<string, Answer>();
  const rows = new Map<string, readonly string[]>();
  const reads = new Map<string, "unknown" | "row" | readonly string[]>();
  const readWaits = new Map<string, Promise<void>>();
  const answeredReads = new Map<string, number>();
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
        firstID: options.firstID ?? id,
        records: options.records,
        sessionFile: options.sessionFile,
        startMs: 0,
        transcripts: options.transcripts,
        drop: options.drop,
        answer: async (registration) => {
          received.push(registration);
          const answer = await answerTo(registration);
          if (answer === "accept" || (answer instanceof Response && answer.ok)) {
            const { sessionID, topics } = registration;
            rows.set(sessionID, [...new Set([...(rows.get(sessionID) ?? []), ...topics])]);
          }
          return answer;
        },
        other: async (url, _timeline, init) => {
          const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
          if (url.pathname === "/v1/interests/unsubscribe") {
            const topics: string[] = Array.isArray(request.topics) ? request.topics : [];
            unsubscribed.push(...topics);
            const sessionID = String(request.session_id);
            unsubscribes.push({ sessionID, topics });
            rows.set(
              sessionID,
              (rows.get(sessionID) ?? []).filter((each) => !topics.includes(each))
            );
            return response({});
          }
          if (url.pathname === "/v1/roles/set") {
            const held = heldClaim;
            if (held !== undefined) {
              heldClaim = undefined;
              held.arrived = true;
              await held.released.promise;
            }
            const session = String(request.session_id);
            const role = String(request.role);
            if (options.claims === undefined) return claimGranted(session, role);
            holders.set(role, session);
            return options.claims === "grant" || held !== undefined
              ? claimGranted(session, role)
              : Response.json(
                  { error: `role ${role} is held by ${session}`, role, holder: session },
                  { status: 409 }
                );
          }
          if (
            options.claims !== undefined &&
            url.pathname.startsWith("/v1/roles/") &&
            (init?.method ?? "GET") === "GET"
          ) {
            if (holderReads === "unknown") {
              return Response.json({ error: "listener overloaded" }, { status: 503 });
            }
            const role = decodeURIComponent(url.pathname.slice("/v1/roles/".length));
            const holder = holderReads === undefined ? holders.get(role) : holderReads[role];
            return holder === undefined
              ? Response.json({ error: "no live holder" }, { status: 404 })
              : response({ role, holder, last_seen: 1, state: "live" });
          }
          if (
            (options.transcripts === true || options.rows === true) &&
            url.pathname.startsWith("/v1/interests/") &&
            (init?.method ?? "GET") === "GET"
          ) {
            const session = decodeURIComponent(url.pathname.slice("/v1/interests/".length));
            await readWaits.get(session);
            answeredReads.set(session, (answeredReads.get(session) ?? 0) + 1);
            const read = reads.get(session);
            if (read === "unknown") {
              return Response.json({ error: "listener overloaded" }, { status: 503 });
            }
            return response({
              session_id: session,
              machine_id: "test",
              dir: "/tmp",
              topics:
                typeof read === "object"
                  ? read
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
        const pushToRelay = (
          kind: "relay" | "removal",
          subject: string,
          frame: string,
          storedAt: Date
        ): string => {
          const relay = natsState.controls.get(
            deliverSubject(host.context.sessionManager.getSessionId())
          );
          if (relay === undefined) throw new Error("the session's relay subject was never open");
          frames += 1;
          const inbox = `_INBOX.${kind}.${query}.${frames}`;
          relay.push(frame, inbox, {
            [RelayHeader.subject]: subject,
            [RelayHeader.streamSeq]: String(kind === "relay" ? frames : 9_000 + frames),
            [RelayHeader.streamID]: TEST_STREAM_ID,
            [RelayHeader.delivered]: "1",
            [RelayHeader.storedAt]: storedAt.toISOString(),
          });
          return inbox;
        };
        return body({
          host,
          received,
          unsubscribed,
          unsubscribes,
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
            const inbox = pushToRelay(
              "relay",
              topic,
              JSON.stringify({ ...JSON.parse(peer(label)), topic }),
              storedAt
            );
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
          row: (sessionID) => rows.get(sessionID) ?? [],
          answerReads: (sessionID, answer, after) => {
            reads.set(sessionID, answer);
            if (after === undefined) readWaits.delete(sessionID);
            else readWaits.set(sessionID, after);
          },
          answeredReads: (sessionID) => answeredReads.get(sessionID) ?? 0,
          holdClaim: () => {
            const held = { arrived: false, released: Promise.withResolvers<void>() };
            heldClaim = held;
            return { arrived: () => held.arrived, release: () => held.released.resolve() };
          },
          answerHolders: (answer) => {
            holderReads = answer;
          },
          removal: (topic, storedAt = new Date()) => {
            const id = host.context.sessionManager.getSessionId();
            const by = { kind: "user", id: "alice" };
            const payload = { session_id: id, by, topics: [topic] };
            pushToRelay(
              "removal",
              `notifications.agent.${id}`,
              JSON.stringify({
                source: "dispatch",
                topic: `notifications.agent.${id}`,
                payload: JSON.stringify({
                  issue_key: "LEGION-1",
                  type: "subscription.removed",
                  actor: by,
                  notify: true,
                  payload,
                }),
              }),
              storedAt
            );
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

async function withRoleTopic<T>(
  body: () => Promise<T>,
  topics: Readonly<Record<string, readonly string[]>> = { [ROLE]: [ROLE_TOPIC] }
): Promise<T> {
  const previous = process.env.ENVOY_ROLE_TOPICS;
  process.env.ENVOY_ROLE_TOPICS = JSON.stringify(topics);
  try {
    return await body();
  } finally {
    if (previous === undefined) delete process.env.ENVOY_ROLE_TOPICS;
    else process.env.ENVOY_ROLE_TOPICS = previous;
  }
}

const recordedTopics = (session: ToolTopics): readonly string[] =>
  rememberedTopics(newestReplayState(session.host.context.sessionManager.getEntries())?.topics);

interface TopicWireCall {
  readonly path: string;
  readonly method: string;
  readonly body: Record<string, unknown>;
  readonly hostAtSend: string;
  readonly ownAtSend: readonly string[];
  readonly sentAt: number;
  status?: number;
  answer?: unknown;
  hostAtAnswer?: string;
  answeredAt?: number;
}

async function withTopicWire<T>(
  session: ToolTopics,
  body: (calls: TopicWireCall[]) => Promise<T>
): Promise<T> {
  const previous = rowFetch();
  const calls: TopicWireCall[] = [];
  let order = 0;
  globalThis.fetch = standInFetch(async (input, init) => {
    const call: TopicWireCall = {
      path: new URL(input.toString()).pathname,
      method: init?.method ?? "GET",
      body: typeof init?.body === "string" ? JSON.parse(init.body) : {},
      hostAtSend: session.host.context.sessionManager.getSessionId(),
      ownAtSend: recordedTopics(session),
      sentAt: ++order,
    };
    calls.push(call);
    const answer = await previous(input, init);
    call.status = answer.status;
    call.answer = await answer
      .clone()
      .json()
      .catch(() => undefined);
    call.hostAtAnswer = session.host.context.sessionManager.getSessionId();
    call.answeredAt = ++order;
    return answer;
  });
  try {
    return await body(calls);
  } finally {
    globalThis.fetch = previous;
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

    test(
      "of two topics asked for in one turn, the one whose registration still waits at a switch away stays out of the session file's record, so a return to the session does not carry it",
      inRow(() =>
        withToolTopics(
          "tool-topic-pending-return",
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            const first = session.hold(FIRST);
            const askingFirst = session.tool("envoy_subscribe", { topics: [FIRST] });
            await until(
              "the first tool's registration at the listener",
              rowProbe(() => first.at() >= 0)
            );
            const second = session.hold(SECOND);
            const askingSecond = session.tool("envoy_subscribe", { topics: [SECOND] });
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
              remembered: { first: true, second: false },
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
          { rows: true }
        )
      )
    );

    test(
      "a private stream subject a tool followed successfully is still followed when the session returns after a switch away",
      inRow(() =>
        withToolTopics("tool-topic-private-return", async (session) => {
          const peerSubject = "notifications.agent.ses_tool_topic_peer";
          const answered = await session.tool("envoy_subscribe", { topics: [peerSubject] });
          await awayAndBack(session, "ses_tool_topic_private_return_b");
          expect({
            added: answered.details.added,
            followed: (await session.followed()).includes(peerSubject),
          }).toEqual({ added: [peerSubject], followed: true });
        })
      )
    );
  });

  describe("the topics a session follows across a session switch", () => {
    const OWN = "notifications.team.own";
    const OTHER = "notifications.team.other";
    const LATER = "notifications.team.later";
    const NOTICE = "notifications.team.notice";
    const PEER = "notifications.agent.ses_switch_peer";
    const agent = (id: string) => `notifications.agent.${id}`;
    const registrationsOf = (session: ToolTopics, id: string, from: number) =>
      session.received
        .slice(from)
        .filter(({ sessionID }) => sessionID === id)
        .map(({ topics }) => [...topics].sort());
    const sixtySecondsOn = async <T>(body: () => Promise<T>): Promise<T> => {
      const realNow = Date.now;
      const clock = spyOn(Date, "now").mockImplementation(() => realNow() + 60_000);
      try {
        return await body();
      } finally {
        clock.mockRestore();
      }
    };
    const returnWhileRowRead = async (session: ToolTopics, id: string) => {
      const read = Promise.withResolvers<void>();
      session.answerReads(id, "row", read.promise);
      const switched = session.host.switchTo(id, "resume");
      await until(
        "the relay subject of the session switched to",
        rowProbe(() => natsState.controls.get(deliverSubject(id))?.active() === true)
      );
      return async () => {
        read.resolve();
        await switched;
      };
    };

    test.each(["new", "resume"] as const)(
      "a session a %s switch opens registers none of the left session's topics, and a return to the left session registers its own and none of the other's",
      (reason) =>
        inRow(() =>
          withToolTopics(
            `switch-own-${reason}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const next = `${id}_b`;
              await session.tool("envoy_subscribe", { topics: [OWN] });
              const left = session.received.length;
              await session.host.switchTo(next, reason);
              await session.tool("envoy_subscribe", { topics: [OTHER] });
              const returned = session.received.length;
              await session.host.switchTo(id, "resume");
              const followed = await session.followed();
              expect({
                firstByNext: registrationsOf(session, next, left)[0],
                firstOnReturn: registrationsOf(session, id, returned)[0],
                followed: [OWN, OTHER].filter((topic) => followed.includes(topic)),
              }).toEqual({
                firstByNext: [agent(next)],
                firstOnReturn: [agent(id), OWN].sort(),
                followed: [OWN],
              });
            },
            { transcripts: true, rows: true }
          )
        )()
    );

    test(
      "a fork that continues the held role registers the role's topic and none of the left session's own topics",
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics(
            "switch-role-fork",
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const next = `${id}_b`;
              await session.tool("envoy_role_set", { role: ROLE });
              await session.tool("envoy_subscribe", { topics: [OWN] });
              const from = session.received.length;
              await session.host.switchTo(next);
              const first = registrationsOf(session, next, from)[0] ?? [];
              const followed = await session.followed();
              expect({
                firstByNext: [ROLE_TOPIC, OWN].filter((topic) => first.includes(topic)),
                followed: [ROLE_TOPIC, OWN].filter((topic) => followed.includes(topic)),
              }).toEqual({ firstByNext: [ROLE_TOPIC], followed: [ROLE_TOPIC] });
            },
            { transcripts: true, rows: true }
          )
        )
      )
    );

    test.each([
      { label: "only A independently owns T", aOwnsT: true, bOwnsT: false },
      { label: "B independently owns T control", aOwnsT: true, bOwnsT: true },
      { label: "A never independently owned T control", aOwnsT: false, bOwnsT: false },
    ])("a continuing hold does not become the arriving session's own topic: %p", (row) =>
      inRow(() => {
        const query = `switch-continuing-owner-${row.aOwnsT}-${row.bOwnsT}`;
        const a = `ses_${query.replaceAll("-", "_")}`;
        const b = `${a}_b`;
        const c = `${a}_c`;
        const nextRole = "legion-reviewer";
        const roleSubject = `notifications.role.${ROLE}`;
        return withRoleTopic(() =>
          withToolTopics(
            query,
            (session) =>
              withTopicWire(session, async (calls) => {
                if (row.bOwnsT) {
                  const accepted = await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                  expect({
                    host: session.host.context.sessionManager.getSessionId(),
                    added: accepted.details.added,
                    error: accepted.details.registrationError,
                    ownT: recordedTopics(session).includes(ROLE_TOPIC),
                  }).toEqual({ host: b, added: [ROLE_TOPIC], error: undefined, ownT: true });
                  await session.host.switchTo(a, "new");
                }
                expect({
                  host: session.host.context.sessionManager.getSessionId(),
                  ownT: recordedTopics(session).includes(ROLE_TOPIC),
                  liveT: (await session.followed()).includes(ROLE_TOPIC),
                }).toEqual({ host: a, ownT: false, liveT: false });
                if (row.aOwnsT) {
                  const accepted = await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                  expect({
                    added: accepted.details.added,
                    error: accepted.details.registrationError,
                  }).toEqual({ added: [ROLE_TOPIC], error: undefined });
                }
                const claimed = await session.tool("envoy_role_set", { role: ROLE });
                const holder = await session.tool("envoy_role_get", { role: ROLE });
                expect({
                  role: claimed.details.role,
                  following: claimed.details.following,
                  holder: holder.details.holder,
                  ownT: recordedTopics(session).includes(ROLE_TOPIC),
                  liveT: (await session.followed()).includes(ROLE_TOPIC),
                  liveU: (await session.followed()).includes(LATER),
                }).toEqual({
                  role: ROLE,
                  following: [ROLE_TOPIC],
                  holder: a,
                  ownT: row.aOwnsT,
                  liveT: true,
                  liveU: false,
                });
                expect(
                  calls.some(
                    (call) =>
                      call.path === "/v1/roles/set" &&
                      call.body.session_id === a &&
                      call.body.role === ROLE &&
                      call.status === 200
                  )
                ).toBe(true);
                const aOwnBeforeMove = recordedTopics(session).includes(ROLE_TOPIC);
                const silentFrom = session.received.length;
                session.host.moveTo(c);
                session.host.moveTo(b);
                const uFrom = calls.length;
                const acceptedU = await session.tool("envoy_subscribe", { topics: [LATER] });
                const uWire = calls
                  .slice(uFrom)
                  .find(
                    (call) =>
                      call.path === "/v1/interests/subscribe" &&
                      Array.isArray(call.body.topics) &&
                      call.body.topics.includes(LATER)
                  );
                expect({
                  host: session.host.context.sessionManager.getSessionId(),
                  added: acceptedU.details.added,
                  already: acceptedU.details.already,
                  error: acceptedU.details.registrationError,
                  wireOwner: uWire?.body.session_id,
                  wireHost: uWire?.hostAtSend,
                  wireStatus: uWire?.status,
                  ownAtSendT: uWire?.ownAtSend.includes(ROLE_TOPIC),
                  ownAtSendU: uWire?.ownAtSend.includes(LATER),
                  ownT: recordedTopics(session).includes(ROLE_TOPIC),
                  ownU: recordedTopics(session).includes(LATER),
                  arrivingRegistration: session.received
                    .slice(silentFrom)
                    .some(({ sessionID }) => sessionID === b || sessionID === c),
                }).toEqual({
                  host: b,
                  added: [LATER],
                  already: [],
                  error: undefined,
                  wireOwner: a,
                  wireHost: b,
                  wireStatus: 200,
                  ownAtSendT: row.bOwnsT,
                  ownAtSendU: false,
                  ownT: row.bOwnsT,
                  ownU: false,
                  arrivingRegistration: false,
                });

                session.answerHolders({ [ROLE]: a });
                const transfer = session.holdClaim();
                const forkFrom = session.received.length;
                const forkCallsFrom = calls.length;
                const fork = session.host.switchTo(b);
                let continuing:
                  | { ownT: boolean; ownU: boolean; liveT: boolean; liveU: boolean; shownT: number }
                  | undefined;
                try {
                  await until(
                    "B's continuing hold transfer after recovery",
                    rowProbe(() => transfer.arrived())
                  );
                  const first = registrationsOf(session, b, forkFrom)[0];
                  const during = calls.slice(forkCallsFrom);
                  const moving = during.find(
                    (call) => call.path === "/v1/roles/set" && call.body.session_id === b
                  );
                  const heldBy = await session.tool("envoy_role_get", { role: ROLE });
                  expect({
                    readAnswered: session.answeredReads(b) > 0,
                    firstT: first?.includes(ROLE_TOPIC),
                    firstU: first?.includes(LATER),
                    firstRoleLane: first?.includes(roleSubject),
                    rowT: session.row(b).includes(ROLE_TOPIC),
                    rowU: session.row(b).includes(LATER),
                    holder: heldBy.details.holder,
                    recoverySawA: during.some(
                      (call) =>
                        call.path === `/v1/roles/${ROLE}` &&
                        call.status === 200 &&
                        typeof call.answer === "object" &&
                        call.answer !== null &&
                        "holder" in call.answer &&
                        call.answer.holder === a
                    ),
                    transferRole: moving?.body.role,
                    transferSoft: moving?.body.soft,
                    transferPrevious: moving?.body.previous_session_id,
                    transferPending: moving?.status === undefined,
                  }).toEqual({
                    readAnswered: true,
                    firstT: true,
                    firstU: true,
                    firstRoleLane: false,
                    rowT: true,
                    rowU: true,
                    holder: a,
                    recoverySawA: true,
                    transferRole: ROLE,
                    transferSoft: true,
                    transferPrevious: a,
                    transferPending: true,
                  });
                  continuing = {
                    ownT: recordedTopics(session).includes(ROLE_TOPIC),
                    ownU: recordedTopics(session).includes(LATER),
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    liveU: (await session.followed()).includes(LATER),
                    shownT: await session.frame(ROLE_TOPIC, `${query}-continuing`),
                  };
                } finally {
                  transfer.release();
                  await fork;
                }
                session.answerHolders({ [ROLE]: b });
                expect(
                  calls
                    .slice(forkCallsFrom)
                    .some(
                      (call) =>
                        call.path === "/v1/roles/set" &&
                        call.body.session_id === b &&
                        call.body.role === ROLE &&
                        call.status === 200
                    )
                ).toBe(true);
                expect(session.host.context.sessionManager.getEntries()).toEqual(
                  expect.arrayContaining([
                    expect.objectContaining({
                      customType: "envoy-role-claim",
                      data: expect.objectContaining({ role: ROLE, session_id: b }),
                    }),
                  ])
                );
                const ownAfterFork = recordedTopics(session).includes(ROLE_TOPIC);
                const endFrom = session.unsubscribes.length;
                const ended = await session.tool("envoy_role_set", { role: nextRole });
                expect({
                  role: ended.details.role,
                  released: ended.details.released,
                  following: ended.details.following,
                }).toEqual({ role: nextRole, released: ROLE, following: undefined });
                expect(
                  session.unsubscribes
                    .slice(endFrom)
                    .some(
                      ({ sessionID, topics }) => sessionID === b && topics.includes(roleSubject)
                    )
                ).toBe(true);
                await settle();
                const ownAfterEnd = recordedTopics(session);
                const liveAfterEnd = await session.followed();
                const afterEnd = (await session.reconnect()).filter(
                  ({ sessionID }) => sessionID === b
                );
                expect(afterEnd.length).toBeGreaterThan(0);
                expect({
                  aOwnBeforeMove,
                  continuing,
                  ownAfterFork,
                  afterEnd: {
                    ownT: ownAfterEnd.includes(ROLE_TOPIC),
                    ownU: ownAfterEnd.includes(LATER),
                    liveT: liveAfterEnd.includes(ROLE_TOPIC),
                    liveU: liveAfterEnd.includes(LATER),
                    wireT: afterEnd.some(({ topics }) => topics.includes(ROLE_TOPIC)),
                    wireU: afterEnd.every(({ topics }) => topics.includes(LATER)),
                    rowT: session.row(b).includes(ROLE_TOPIC),
                    rowU: session.row(b).includes(LATER),
                    oldRoleLane: afterEnd.some(({ topics }) => topics.includes(roleSubject)),
                    newRoleLane: afterEnd.some(({ topics }) =>
                      topics.includes(`notifications.role.${nextRole}`)
                    ),
                    shownT: await session.frame(ROLE_TOPIC, `${query}-ended`),
                    shownU: await session.frame(LATER, `${query}-unrelated`),
                  },
                }).toEqual({
                  aOwnBeforeMove: row.aOwnsT,
                  continuing: {
                    ownT: row.bOwnsT,
                    ownU: true,
                    liveT: true,
                    liveU: true,
                    shownT: 1,
                  },
                  ownAfterFork: row.bOwnsT,
                  afterEnd: {
                    ownT: row.bOwnsT,
                    ownU: true,
                    liveT: row.bOwnsT,
                    liveU: true,
                    wireT: row.bOwnsT,
                    wireU: true,
                    rowT: row.bOwnsT,
                    rowU: true,
                    oldRoleLane: false,
                    newRoleLane: false,
                    shownT: row.bOwnsT ? 1 : 0,
                    shownU: 1,
                  },
                });
              }),
            {
              firstID: row.bOwnsT ? b : a,
              transcripts: true,
              rows: true,
              claims: "grant",
            }
          )
        );
      })()
    );

    test.each([
      { reason: "new", read: "unknown" },
      { reason: "resume", read: "unknown" },
      { reason: "new", read: "row" },
      { reason: "resume", read: "row" },
    ] as const)(
      "a listener-recovered topic survives a second departure and return: %p",
      ({ reason, read }) =>
        inRow(() =>
          withToolTopics(
            `switch-wire-${reason}-${read}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const next = `${id}_b`;
              await session.tool("envoy_subscribe", { topics: [OWN] });
              const held = session.hold(LATER);
              const asking = session.tool("envoy_subscribe", { topics: [LATER] });
              await until(
                "the tool's registration at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const left = session.received.length;
              const switched = session.host.switchTo(next, reason);
              await settle();
              held.release();
              await switched;
              await asking;
              const returned = session.received.length;
              await session.host.switchTo(id, "resume");
              const followed = await session.followed();
              const firstReturn = {
                carriedByNext: registrationsOf(session, next, left).flatMap((topics) =>
                  [OWN, LATER].filter((topic) => topics.includes(topic))
                ),
                firstOnReturn: registrationsOf(session, id, returned)[0],
                followed: [OWN, LATER].filter((topic) => followed.includes(topic)),
              };
              await session.host.switchTo(next, "resume");
              session.answerReads(id, read);
              const returnedAgain = session.received.length;
              await session.host.switchTo(id, "resume");
              expect({
                firstReturn,
                firstOnSecondReturn: registrationsOf(session, id, returnedAgain)[0],
                shown: await session.frame(LATER, `recovered-return-${reason}-${read}`),
              }).toEqual({
                firstReturn: {
                  carriedByNext: [],
                  firstOnReturn: [agent(id), OWN, LATER].sort(),
                  followed: [OWN, LATER],
                },
                firstOnSecondReturn: [agent(id), OWN, LATER].sort(),
                shown: 1,
              });
            },
            { transcripts: true, rows: true }
          )
        )()
    );

    test.each([
      { label: "C subscribes during recovery", subscribeC: true },
      { label: "no C subscribe control", subscribeC: false },
    ])("recovery records the row owner's topic even when it is already live: %p", (row) =>
      inRow(() => {
        const query = `switch-recovery-live-noop-${row.subscribeC}`;
        const a = `ses_${query.replaceAll("-", "_")}`;
        const b = `${a}_b`;
        const c = `${a}_c`;
        const relayOpen = (id: string) =>
          natsState.controls.get(deliverSubject(id))?.active() === true;
        return withRoleTopic(
          () =>
            withToolTopics(
              query,
              (session) =>
                withTopicWire(session, async (calls) => {
                  await session.tool("envoy_subscribe", { topics: [OWN] });
                  expect(recordedTopics(session)).toContain(OWN);
                  const held = session.hold(LATER);
                  const asking = session.tool("envoy_subscribe", { topics: [LATER] });
                  await until(
                    "A's listener-only topic registration to wait",
                    rowProbe(() => held.at() >= 0)
                  );
                  expect({
                    owner: session.received[held.at()]?.sessionID,
                    wireU: session.received[held.at()]?.topics.includes(LATER),
                    ownU: recordedTopics(session).includes(LATER),
                    rowU: session.row(a).includes(LATER),
                  }).toEqual({ owner: a, wireU: true, ownU: false, rowU: false });
                  const initialSend = calls.find(
                    (call) =>
                      call.path === "/v1/interests/subscribe" &&
                      Array.isArray(call.body.topics) &&
                      call.body.topics.includes(LATER)
                  );
                  expect(initialSend?.status).toBeUndefined();
                  const leftFrom = session.received.length;
                  const left = session.host.switchTo(b, "resume");
                  try {
                    await until(
                      "B's relay before A's late acceptance",
                      rowProbe(() => relayOpen(b))
                    );
                    expect((await session.followed()).includes(LATER)).toBe(false);
                  } finally {
                    held.release();
                  }
                  const [lateAnswer] = await Promise.all([asking, left]);
                  expect({
                    added: lateAnswer.details.added,
                    accepted: initialSend?.status,
                    hostAtAnswer: initialSend?.hostAtAnswer,
                    aRowU: session.row(a).includes(LATER),
                    bRowU: session.row(b).includes(LATER),
                    bWireU: registrationsOf(session, b, leftFrom).some((topics) =>
                      topics.includes(LATER)
                    ),
                    liveU: (await session.followed()).includes(LATER),
                    ownU: recordedTopics(session).includes(LATER),
                  }).toEqual({
                    added: [],
                    accepted: 200,
                    hostAtAnswer: b,
                    aRowU: true,
                    bRowU: false,
                    bWireU: false,
                    liveU: false,
                    ownU: false,
                  });

                  const read = Promise.withResolvers<void>();
                  const callFrom = calls.length;
                  const firstFrom = session.received.length;
                  const readsBefore = session.answeredReads(a);
                  session.answerReads(a, "row", read.promise);
                  let returned = false;
                  const returning = session.host.switchTo(a, "resume").then(() => {
                    returned = true;
                  });
                  try {
                    await until(
                      "A's reopened relay and parked row read",
                      rowProbe(
                        () =>
                          relayOpen(a) &&
                          calls
                            .slice(callFrom)
                            .some(
                              (call) =>
                                call.path === `/v1/interests/${a}` && call.status === undefined
                            )
                      )
                    );
                    expect({
                      rowU: session.row(a).includes(LATER),
                      ownT: recordedTopics(session).includes(OWN),
                      ownU: recordedTopics(session).includes(LATER),
                      liveU: (await session.followed()).includes(LATER),
                      reads: session.answeredReads(a),
                      returned,
                      registrations: registrationsOf(session, a, firstFrom).length,
                    }).toEqual({
                      rowU: true,
                      ownT: true,
                      ownU: false,
                      liveU: false,
                      reads: readsBefore,
                      returned: false,
                      registrations: 0,
                    });
                    session.host.moveTo(c);
                    const cFrom = calls.length;
                    if (row.subscribeC) {
                      const answered = await session.tool("envoy_subscribe", { topics: [LATER] });
                      expect({
                        added: answered.details.added,
                        already: answered.details.already,
                        error: answered.details.registrationError,
                      }).toEqual({ added: [LATER], already: [], error: undefined });
                    } else {
                      await settle();
                    }
                    expect({
                      host: session.host.context.sessionManager.getSessionId(),
                      aRelay: relayOpen(a),
                      cRelay: relayOpen(c),
                      liveU: (await session.followed()).includes(LATER),
                      ownU: recordedTopics(session).includes(LATER),
                      cRowU: session.row(c).includes(LATER),
                      sends: calls
                        .slice(cFrom)
                        .filter((call) => call.path === "/v1/interests/subscribe")
                        .map((call) => ({
                          owner: call.body.session_id,
                          host: call.hostAtSend,
                          wireU:
                            Array.isArray(call.body.topics) && call.body.topics.includes(LATER),
                          status: call.status,
                        })),
                    }).toEqual({
                      host: c,
                      aRelay: true,
                      cRelay: false,
                      liveU: row.subscribeC,
                      ownU: false,
                      cRowU: false,
                      sends: row.subscribeC
                        ? [{ owner: a, host: c, wireU: true, status: 200 }]
                        : [],
                    });
                    session.host.moveTo(a);
                    expect({
                      liveU: (await session.followed()).includes(LATER),
                      ownU: recordedTopics(session).includes(LATER),
                      reads: session.answeredReads(a),
                      returned,
                    }).toEqual({
                      liveU: row.subscribeC,
                      ownU: false,
                      reads: readsBefore,
                      returned: false,
                    });
                  } finally {
                    session.host.moveTo(a);
                    read.resolve();
                    await returning;
                  }
                  const knownReads = calls
                    .slice(callFrom)
                    .filter((call) => call.path === `/v1/interests/${a}` && call.method === "GET");
                  expect(knownReads.length).toBeGreaterThan(0);
                  expect(
                    knownReads.every((call) => call.status === 200 && call.hostAtAnswer === a)
                  ).toBe(true);
                  expect(knownReads[0]?.answer).toMatchObject({
                    session_id: a,
                    topics: expect.arrayContaining([OWN, LATER]),
                  });
                  const firstReturn = {
                    rowU: session.row(a).includes(LATER),
                    ownT: recordedTopics(session).includes(OWN),
                    ownU: recordedTopics(session).includes(LATER),
                    liveU: (await session.followed()).includes(LATER),
                    wireU: registrationsOf(session, a, firstFrom).at(-1)?.includes(LATER),
                    cRegistered: registrationsOf(session, c, 0).length,
                    claims: calls.filter((call) => call.path === "/v1/roles/set").length,
                  };

                  await session.host.switchTo(b, "resume");
                  expect((await session.followed()).includes(LATER)).toBe(false);
                  session.answerReads(a, "unknown");
                  const unknownFrom = calls.length;
                  const secondFrom = session.received.length;
                  await session.host.switchTo(a, "resume");
                  const unknownReads = calls
                    .slice(unknownFrom)
                    .filter((call) => call.path === `/v1/interests/${a}` && call.method === "GET");
                  expect(unknownReads.length).toBeGreaterThan(0);
                  expect(unknownReads.every((call) => call.status === 503)).toBe(true);
                  const second = registrationsOf(session, a, secondFrom);
                  expect(second.length).toBeGreaterThan(0);
                  const secondReturn = {
                    rowU: session.row(a).includes(LATER),
                    ownT: recordedTopics(session).includes(OWN),
                    ownU: recordedTopics(session).includes(LATER),
                    liveU: (await session.followed()).includes(LATER),
                    firstWireU: second[0]?.includes(LATER),
                    allWireU: second.every((topics) => topics.includes(LATER)),
                    shownU: await session.frame(LATER, `${query}-A-U`),
                    shownT: await session.frame(OWN, `${query}-A-T`),
                  };

                  expect(session.row(c)).toEqual([]);
                  session.answerReads(c, "unknown");
                  const cCallsFrom = calls.length;
                  const cFrom = session.received.length;
                  await session.host.switchTo(c, "resume");
                  const cReads = calls
                    .slice(cCallsFrom)
                    .filter((call) => call.path === `/v1/interests/${c}` && call.method === "GET");
                  expect(cReads.length).toBeGreaterThan(0);
                  expect(cReads.every((call) => call.status === 503)).toBe(true);
                  const cRegistrations = registrationsOf(session, c, cFrom);
                  expect(cRegistrations.length).toBeGreaterThan(0);
                  const cOwnership = {
                    ownU: recordedTopics(session).includes(LATER),
                    liveU: (await session.followed()).includes(LATER),
                    firstWireU: cRegistrations[0]?.includes(LATER),
                    rowU: session.row(c).includes(LATER),
                    shownU: await session.frame(LATER, `${query}-C-U`),
                  };
                  expect({ firstReturn, secondReturn, cOwnership }).toEqual({
                    firstReturn: {
                      rowU: true,
                      ownT: true,
                      ownU: true,
                      liveU: true,
                      wireU: true,
                      cRegistered: 0,
                      claims: 0,
                    },
                    secondReturn: {
                      rowU: true,
                      ownT: true,
                      ownU: true,
                      liveU: true,
                      firstWireU: true,
                      allWireU: true,
                      shownU: 1,
                      shownT: 1,
                    },
                    cOwnership: {
                      ownU: row.subscribeC,
                      liveU: row.subscribeC,
                      firstWireU: row.subscribeC,
                      rowU: row.subscribeC,
                      shownU: row.subscribeC ? 1 : 0,
                    },
                  });
                }),
              { firstID: a, transcripts: true, rows: true }
            ),
          {}
        );
      })()
    );

    test.each([
      { label: "recorded T, recovered U, B opening", recorded: true, recover: true, opening: true },
      { label: "owed T, recovered U, B opening", recorded: false, recover: true, opening: true },
      { label: "recorded T, no U, B opening", recorded: true, recover: false, opening: true },
      {
        label: "recorded T, recovered U, no B opening",
        recorded: true,
        recover: true,
        opening: false,
      },
      {
        label: "owed T, recovered U, no B opening",
        recorded: false,
        recover: true,
        opening: false,
      },
      {
        label: "recorded T, recovered U, C pending T",
        recorded: true,
        recover: true,
        opening: false,
        pending: true,
      },
      {
        label: "owed T, recovered U, C pending T",
        recorded: false,
        recover: true,
        opening: false,
        pending: true,
      },
    ])("recording recovered U preserves A's independent T: %p", (row) =>
      inRow(() => {
        const query = `switch-recovery-owner-${row.label.replaceAll(/[^a-zA-Z0-9]/g, "-")}`;
        const id = `ses_${query.replaceAll("-", "_")}`;
        const next = `${id}_b`;
        const pendingT = "pending" in row && row.pending === true;
        const c = `${id}_c`;
        let observing = false;
        let firstRecoveredWrite: readonly string[] | undefined;
        return withRoleTopic(() =>
          withToolTopics(
            query,
            async (session) => {
              await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
              expect(session.remembered().includes(ROLE_TOPIC)).toBe(row.recorded);
              if (row.recover) {
                const held = session.hold(LATER);
                const asking = session.tool("envoy_subscribe", { topics: [LATER] });
                await until(
                  "A's registration carrying new U",
                  rowProbe(() => held.at() >= 0)
                );
                expect(session.remembered().includes(LATER)).toBe(false);
                const switched = session.host.switchTo(next, "resume");
                await settle();
                held.release();
                await Promise.all([switched, asking]);
              } else {
                await session.host.switchTo(next, "resume");
              }
              expect({
                openingFollowed: (await session.followed()).includes(ROLE_TOPIC),
                recoveredOnlyInA: session.row(id).includes(LATER),
                recoveredInB: session.row(next).includes(LATER),
              }).toEqual({
                openingFollowed: row.opening,
                recoveredOnlyInA: row.recover,
                recoveredInB: false,
              });
              let beforeUnsubscribe = session.unsubscribes.length;
              if (pendingT) {
                const read = Promise.withResolvers<void>();
                session.answerReads(id, "row", read.promise);
                const readsBefore = session.answeredReads(id);
                let returnSettled = false;
                let pendingAnswered = false;
                let held: HeldRegistration | undefined;
                let subscribing: Promise<ToolResult> | undefined;
                const returning = session.host.switchTo(id, "resume").then(() => {
                  returnSettled = true;
                });
                try {
                  await until(
                    "A's relay while its recovery row read waits",
                    rowProbe(() => natsState.controls.get(deliverSubject(id))?.active() === true)
                  );
                  expect({
                    ownT: recordedTopics(session).includes(ROLE_TOPIC),
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    liveU: (await session.followed()).includes(LATER),
                    reads: session.answeredReads(id),
                    returnSettled,
                  }).toEqual({
                    ownT: row.recorded,
                    liveT: true,
                    liveU: false,
                    reads: readsBefore,
                    returnSettled: false,
                  });
                  session.host.moveTo(c);
                  const removed = await session.tool("envoy_unsubscribe", {
                    topics: [ROLE_TOPIC],
                  });
                  expect({
                    removed: removed.details.removed,
                    error: removed.details.registrationError,
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    cOwnT: recordedTopics(session).includes(ROLE_TOPIC),
                    aRowT: session.row(id).includes(ROLE_TOPIC),
                    aRowU: session.row(id).includes(LATER),
                  }).toEqual({
                    removed: [ROLE_TOPIC],
                    error: undefined,
                    liveT: false,
                    cOwnT: false,
                    aRowT: false,
                    aRowU: true,
                  });
                  const pending = session.hold(ROLE_TOPIC);
                  held = pending;
                  subscribing = session
                    .tool("envoy_subscribe", { topics: [ROLE_TOPIC] })
                    .finally(() => {
                      pendingAnswered = true;
                    });
                  await until(
                    "C's newly followed T registration before A recovers U",
                    rowProbe(() => pending.at() >= 0)
                  );
                  expect({
                    host: session.host.context.sessionManager.getSessionId(),
                    owner: session.received[pending.at()]?.sessionID,
                    wireT: session.received[pending.at()]?.topics.includes(ROLE_TOPIC),
                    wireU: session.received[pending.at()]?.topics.includes(LATER),
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    cOwnT: recordedTopics(session).includes(ROLE_TOPIC),
                    cRowT: session.row(c).includes(ROLE_TOPIC),
                    pendingAnswered,
                  }).toEqual({
                    host: c,
                    owner: id,
                    wireT: true,
                    wireU: false,
                    liveT: true,
                    cOwnT: false,
                    cRowT: false,
                    pendingAnswered: false,
                  });
                  session.host.moveTo(id);
                  beforeUnsubscribe = session.unsubscribes.length;
                  observing = true;
                  read.resolve();
                  await until(
                    "A's recovered-U ledger write while C's new T is pending",
                    rowProbe(() => firstRecoveredWrite !== undefined)
                  );
                  expect({
                    firstRecoveredWrite,
                    ownT: recordedTopics(session).includes(ROLE_TOPIC),
                    ownU: recordedTopics(session).includes(LATER),
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    liveU: (await session.followed()).includes(LATER),
                    pendingAnswered,
                    returnSettled,
                  }).toEqual({
                    firstRecoveredWrite: [ROLE_TOPIC, LATER].sort(),
                    ownT: true,
                    ownU: true,
                    liveT: true,
                    liveU: true,
                    pendingAnswered: false,
                    returnSettled: false,
                  });
                } finally {
                  session.host.moveTo(id);
                  read.resolve();
                  held?.release();
                  await Promise.all([returning, subscribing]);
                }
              } else {
                observing = true;
                await session.host.switchTo(id, "resume");
              }
              const followedOnReturn = (await session.followed()).includes(ROLE_TOPIC);
              const recoveredOnReturn = (await session.followed()).includes(LATER);
              const later = await session.reconnect();
              const shown = await session.frame(ROLE_TOPIC, query);
              expect({
                firstRecoveredWrite,
                followedOnReturn,
                recoveredOnReturn,
                unsubscribedT: session.unsubscribes
                  .slice(beforeUnsubscribe)
                  .some(({ sessionID, topics }) => sessionID === id && topics.includes(ROLE_TOPIC)),
                laterRegisteredT: later.some(
                  ({ sessionID, topics }) => sessionID === id && topics.includes(ROLE_TOPIC)
                ),
                shown,
              }).toEqual({
                firstRecoveredWrite: row.recover ? [ROLE_TOPIC, LATER].sort() : undefined,
                followedOnReturn: true,
                recoveredOnReturn: row.recover,
                unsubscribedT: false,
                laterRegisteredT: true,
                shown: 1,
              });
              if (pendingT) {
                expect({
                  ownT: recordedTopics(session).includes(ROLE_TOPIC),
                  ownU: recordedTopics(session).includes(LATER),
                  rowT: session.row(id).includes(ROLE_TOPIC),
                  rowU: session.row(id).includes(LATER),
                  shownU: await session.frame(LATER, `${query}-recovered`),
                }).toEqual({ ownT: true, ownU: true, rowT: true, rowU: true, shownU: 1 });
                session.answerReads(c, "unknown");
                const returned = session.received.length;
                await session.host.switchTo(c, "resume");
                expect({
                  ownT: recordedTopics(session).includes(ROLE_TOPIC),
                  ownU: recordedTopics(session).includes(LATER),
                  liveT: (await session.followed()).includes(ROLE_TOPIC),
                  liveU: (await session.followed()).includes(LATER),
                  wireT: registrationsOf(session, c, returned)[0]?.includes(ROLE_TOPIC),
                  wireU: registrationsOf(session, c, returned)[0]?.includes(LATER),
                  rowT: session.row(c).includes(ROLE_TOPIC),
                  rowU: session.row(c).includes(LATER),
                  shownT: await session.frame(ROLE_TOPIC, `${query}-C-T`),
                  shownU: await session.frame(LATER, `${query}-C-U`),
                }).toEqual({
                  ownT: true,
                  ownU: false,
                  liveT: true,
                  liveU: false,
                  wireT: true,
                  wireU: false,
                  rowT: true,
                  rowU: false,
                  shownT: 1,
                  shownU: 0,
                });
              }
            },
            {
              transcripts: true,
              rows: true,
              claims: "409self",
              records: row.opening
                ? {
                    [next]: [
                      { type: "custom", customType: "envoy-role-claim", data: { role: ROLE } },
                    ],
                  }
                : {},
              drop: (customType, data) => {
                if (customType !== REPLAY_STATE_ENTRY) return false;
                const topics = rememberedTopics(
                  newestReplayState([{ type: "custom", customType, data }])?.topics
                );
                if (observing && topics.includes(LATER) && firstRecoveredWrite === undefined) {
                  firstRecoveredWrite = topics
                    .filter((topic) => topic === ROLE_TOPIC || topic === LATER)
                    .sort();
                }
                return !row.recorded && !observing;
              },
            }
          )
        );
      })()
    );

    test.each([
      { label: "A removes its live U", cancel: "A", kept: true },
      { label: "C cancels its own pending U", cancel: "C", kept: false },
      { label: "no unsubscribe", cancel: undefined, kept: true },
    ] as const)("a captured registration credits only the uncancelled owner's new U: %p", (row) =>
      inRow(() =>
        withToolTopics(
          `switch-pending-new-owner-${row.cancel ?? "none"}`,
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            const c = `${id}_c`;
            expect((await session.followed()).includes(LATER)).toBe(false);
            session.host.moveTo(c);
            const held = session.hold(LATER);
            const asking = session.tool("envoy_subscribe", { topics: [LATER] });
            await until(
              "the captured registration carrying C's new U",
              rowProbe(() => held.at() >= 0)
            );
            expect(session.received[held.at()]).toEqual({
              sessionID: id,
              topics: expect.arrayContaining([LATER]),
            });
            expect(session.row(c)).toEqual([]);
            let unsubscribing: Promise<ToolResult> | undefined;
            if (row.cancel !== undefined) {
              session.host.moveTo(row.cancel === "A" ? id : c);
              unsubscribing = session.tool("envoy_unsubscribe", { topics: [LATER] });
              await until(
                "the bound A row's named unsubscribe before registration acceptance",
                rowProbe(() =>
                  session.unsubscribes.some(
                    ({ sessionID, topics }) => sessionID === id && topics.includes(LATER)
                  )
                )
              );
              expect({
                liveU: (await session.followed()).includes(LATER),
                rowU: session.row(id).includes(LATER),
              }).toEqual({ liveU: false, rowU: false });
            }
            held.release();
            const answered = await asking;
            await unsubscribing;
            expect({ added: answered.details.added, already: answered.details.already }).toEqual({
              added: [LATER],
              already: [],
            });
            session.answerReads(c, "unknown");
            const returned = session.received.length;
            await session.host.switchTo(c, "resume");
            expect({
              registeredU: registrationsOf(session, c, returned)[0]?.includes(LATER),
              followedU: (await session.followed()).includes(LATER),
              shown: await session.frame(LATER, `pending-owner-${row.cancel ?? "none"}`),
            }).toEqual({
              registeredU: row.kept,
              followedU: row.kept,
              shown: row.kept ? 1 : 0,
            });
          },
          { transcripts: true, rows: true }
        )
      )()
    );

    test.each([
      { label: "project refusal", refused: true, ownsOnReturn: false },
      { label: "accepted control", refused: false, ownsOnReturn: true },
    ])("a queued refusal cancels the call owner's operation, not the send-time host's: %p", (row) =>
      inRow(() =>
        withToolTopics(
          `switch-queued-refusal-owner-${row.refused}`,
          (session) =>
            withTopicWire(session, async (calls) => {
              const a = session.host.context.sessionManager.getSessionId();
              const c = `${a}_c`;
              const heldX = session.hold(OWN);
              const subscribingX = session.tool("envoy_subscribe", { topics: [OWN] });
              await until(
                "A's X registration to occupy the lane",
                rowProbe(() => heldX.at() >= 0)
              );
              expect(session.received[heldX.at()]).toEqual({
                sessionID: a,
                topics: expect.arrayContaining([OWN]),
              });
              expect(session.received[heldX.at()]?.topics).not.toContain(LATER);
              session.host.moveTo(c);
              const heldU = session.hold(
                LATER,
                row.refused
                  ? () =>
                      Response.json(projectRefusal([LATER], "topic_not_in_project"), {
                        status: 403,
                      })
                  : undefined
              );
              const queuedFrom = session.received.length;
              const subscribingU = session.tool("envoy_subscribe", { topics: [LATER] });
              await settle();
              expect({
                host: session.host.context.sessionManager.getSessionId(),
                liveU: (await session.followed()).includes(LATER),
                ownU: recordedTopics(session).includes(LATER),
                sentWhileXHeld: session.received.length - queuedFrom,
                uAt: heldU.at(),
                cRowU: session.row(c).includes(LATER),
              }).toEqual({
                host: c,
                liveU: true,
                ownU: false,
                sentWhileXHeld: 0,
                uAt: -1,
                cRowU: false,
              });
              session.host.moveTo(a);
              heldX.release();
              await until(
                "C's queued U to send while the host is A",
                rowProbe(() => heldU.at() >= 0)
              );
              expect({
                host: session.host.context.sessionManager.getSessionId(),
                owner: session.received[heldU.at()]?.sessionID,
                wireU: session.received[heldU.at()]?.topics.includes(LATER),
                cRowU: session.row(c).includes(LATER),
              }).toEqual({ host: a, owner: a, wireU: true, cRowU: false });
              heldU.release();
              const [xAnswer, uAnswer] = await Promise.all([subscribingX, subscribingU]);
              await settle();
              expect(xAnswer.details.registrationError).toBeUndefined();
              expect({
                added: uAnswer.details.added,
                already: uAnswer.details.already,
                refused: uAnswer.details.refused,
                error: uAnswer.details.registrationError,
              }).toEqual({
                added: row.refused ? [] : [LATER],
                already: [],
                refused: row.refused ? [LATER] : undefined,
                error: undefined,
              });
              expect(
                calls
                  .filter((call) => call.path === "/v1/interests/subscribe")
                  .slice(1)
                  .map((call) => ({
                    host: call.hostAtSend,
                    owner: call.body.session_id,
                    wireU: Array.isArray(call.body.topics) && call.body.topics.includes(LATER),
                    status: call.status,
                  }))
              ).toEqual(
                row.refused
                  ? [
                      { host: a, owner: a, wireU: true, status: 403 },
                      { host: a, owner: a, wireU: false, status: 200 },
                    ]
                  : [{ host: a, owner: a, wireU: true, status: 200 }]
              );
              expect({
                liveU: (await session.followed()).includes(LATER),
                aRowU: session.row(a).includes(LATER),
                cRowU: session.row(c).includes(LATER),
                notices: session.notices(LATER),
              }).toEqual({
                liveU: !row.refused,
                aRowU: !row.refused,
                cRowU: false,
                notices: row.refused ? 1 : 0,
              });

              const laterFrom = calls.length;
              const later = await session.tool("envoy_subscribe", { topics: [LATER] });
              await settle();
              expect({
                host: session.host.context.sessionManager.getSessionId(),
                added: later.details.added,
                already: later.details.already,
                refused: later.details.refused,
                error: later.details.registrationError,
              }).toEqual({
                host: a,
                added: row.refused ? [LATER] : [],
                already: row.refused ? [] : [LATER],
                refused: undefined,
                error: undefined,
              });
              expect(
                calls
                  .slice(laterFrom)
                  .filter((call) => call.path === "/v1/interests/subscribe")
                  .map((call) => ({
                    host: call.hostAtSend,
                    owner: call.body.session_id,
                    wireU: Array.isArray(call.body.topics) && call.body.topics.includes(LATER),
                    status: call.status,
                  }))
              ).toEqual([{ host: a, owner: a, wireU: true, status: 200 }]);
              expect({
                ownX: recordedTopics(session).includes(OWN),
                liveX: (await session.followed()).includes(OWN),
                rowX: session.row(a).includes(OWN),
                shownX: await session.frame(OWN, `queued-refusal-${row.refused}-unrelated`),
                ownU: recordedTopics(session).includes(LATER),
                liveU: (await session.followed()).includes(LATER),
                aRowU: session.row(a).includes(LATER),
                cRowU: session.row(c).includes(LATER),
              }).toEqual({
                ownX: true,
                liveX: true,
                rowX: true,
                shownX: 1,
                ownU: true,
                liveU: true,
                aRowU: true,
                cRowU: false,
              });

              session.host.moveTo(c);
              expect(recordedTopics(session)).not.toContain(LATER);
              session.host.moveTo(a);
              session.answerReads(c, "unknown");
              const returnedFrom = session.received.length;
              const returnCallsFrom = calls.length;
              await session.host.switchTo(c, "resume");
              await settle();
              expect(session.answeredReads(c)).toBeGreaterThan(0);
              expect(
                calls
                  .slice(returnCallsFrom)
                  .some((call) => call.path === `/v1/interests/${c}` && call.status === 503)
              ).toBe(true);
              const returned = registrationsOf(session, c, returnedFrom);
              expect(returned.length).toBeGreaterThan(0);
              expect({
                ownU: recordedTopics(session).includes(LATER),
                liveU: (await session.followed()).includes(LATER),
                firstWireU: returned[0]?.includes(LATER),
                rowU: session.row(c).includes(LATER),
                shownU: await session.frame(LATER, `queued-refusal-${row.refused}-return`),
              }).toEqual({
                ownU: row.ownsOnReturn,
                liveU: row.ownsOnReturn,
                firstWireU: row.ownsOnReturn,
                rowU: row.ownsOnReturn,
                shownU: row.ownsOnReturn ? 1 : 0,
              });
            }),
          { transcripts: true, rows: true }
        )
      )()
    );

    for (const row of [
      { name: "refused later C operation", refused: true, cAsks: true, cOwnsU: false },
      { name: "no-refusal control", refused: false, cAsks: true, cOwnsU: true },
      { name: "no-C-operation control", refused: true, cAsks: false, cOwnsU: false },
    ] as const) {
      test(
        `owner transition late refusal: ${row.name}`,
        inRow(() => {
          const query = `switch-late-refusal-${row.refused}-${row.cAsks}`;
          const a = `ses_${query.replaceAll("-", "_")}`;
          const c = `${a}_c`;
          return withToolTopics(
            query,
            (session) =>
              withTopicWire(session, async (calls) => {
                const subscribeCalls = (from: number) =>
                  calls.slice(from).filter((call) => call.path === "/v1/interests/subscribe");
                const relay = resolveSubagentTopicRelay(`/tmp/${a}/Scout.jsonl`, "ses_child");
                if (relay === undefined) throw new Error("the parent has no child topic relay");
                const child: SubagentTopicTarget = {
                  topics: new Map(),
                  open: () => true,
                  deliver: () => undefined,
                };
                const childAnswer = await relay.subscribe(child, [LATER]);
                expect({
                  added: childAnswer.added,
                  already: childAnswer.already,
                  refused: childAnswer.refused,
                }).toEqual({ added: [LATER], already: [], refused: [] });
                expect(
                  subscribeCalls(0).map((call) => ({
                    host: call.hostAtSend,
                    owner: call.body.session_id,
                    u: Array.isArray(call.body.topics) && call.body.topics.includes(LATER),
                    status: call.status,
                  }))
                ).toEqual([{ host: a, owner: a, u: true, status: 200 }]);
                expect({
                  childU: child.topics.has(LATER),
                  liveU: (await session.followed()).includes(LATER),
                  ownU: recordedTopics(session).includes(LATER),
                }).toEqual({ childU: true, liveU: false, ownU: false });

                session.host.moveTo(c);
                const vFrom = calls.length;
                const acceptedV = await session.tool("envoy_subscribe", { topics: [OTHER] });
                expect({
                  added: acceptedV.details.added,
                  already: acceptedV.details.already,
                  refused: acceptedV.details.refused,
                  error: acceptedV.details.registrationError,
                }).toEqual({ added: [OTHER], already: [], refused: undefined, error: undefined });
                expect(
                  subscribeCalls(vFrom).map((call) => ({
                    host: call.hostAtSend,
                    owner: call.body.session_id,
                    topics: call.body.topics,
                    status: call.status,
                  }))
                ).toEqual([
                  {
                    host: c,
                    owner: a,
                    topics: expect.arrayContaining([LATER, OTHER]),
                    status: 200,
                  },
                ]);
                session.host.moveTo(a);
                const held = session.hold(
                  LATER,
                  row.refused
                    ? () =>
                        Response.json(projectRefusal([LATER], "topic_not_in_project"), {
                          status: 403,
                        })
                    : undefined
                );
                session.host.moveTo(c);
                const reconnectFrom = calls.length;
                const receivedFrom = session.received.length;
                await session.reconnect();
                const old = subscribeCalls(reconnectFrom)[0];
                if (old === undefined) throw new Error("the reconnect has no captured request");
                expect({
                  heldAt: held.at(),
                  host: old.hostAtSend,
                  owner: old.body.session_id,
                  u: Array.isArray(old.body.topics) && old.body.topics.includes(LATER),
                  status: old.status,
                  received: session.received.length - receivedFrom,
                }).toEqual({
                  heldAt: receivedFrom,
                  host: c,
                  owner: a,
                  u: true,
                  status: undefined,
                  received: 1,
                });
                const subscribingU = row.cAsks
                  ? session.tool("envoy_subscribe", { topics: [LATER] })
                  : undefined;
                await settle();
                expect({
                  host: session.host.context.sessionManager.getSessionId(),
                  oldStillUnanswered: old.answeredAt === undefined,
                  received: session.received.length - receivedFrom,
                  liveU: (await session.followed()).includes(LATER),
                }).toEqual({
                  host: c,
                  oldStillUnanswered: true,
                  received: 1,
                  liveU: row.cAsks,
                });
                session.host.moveTo(a);
                held.release();
                const cAnswer = await subscribingU;
                await until(
                  "the reconnect's last accepted answer",
                  rowProbe(() =>
                    subscribeCalls(reconnectFrom).some(
                      (call) => call !== old && call.status === 200
                    )
                  )
                );
                await settle();
                const operationCalls = subscribeCalls(reconnectFrom);
                expect(
                  operationCalls.map((call) => ({
                    host: call.hostAtSend,
                    owner: call.body.session_id,
                    u: Array.isArray(call.body.topics) && call.body.topics.includes(LATER),
                    answeredOn: call.hostAtAnswer,
                    status: call.status,
                  }))
                ).toEqual(
                  row.refused
                    ? [
                        { host: c, owner: a, u: true, answeredOn: a, status: 403 },
                        { host: a, owner: a, u: false, answeredOn: a, status: 200 },
                        ...(row.cAsks
                          ? [{ host: a, owner: a, u: false, answeredOn: a, status: 200 }]
                          : []),
                      ]
                    : [
                        { host: c, owner: a, u: true, answeredOn: a, status: 200 },
                        { host: a, owner: a, u: true, answeredOn: a, status: 200 },
                      ]
                );
                expect(
                  operationCalls
                    .slice(1)
                    .every(
                      (call, index) => (operationCalls[index]?.answeredAt ?? Infinity) < call.sentAt
                    )
                ).toBe(true);
                if (row.cAsks) {
                  expect({
                    added: cAnswer?.details.added,
                    already: cAnswer?.details.already,
                    refused: cAnswer?.details.refused,
                    error: cAnswer?.details.registrationError,
                  }).toEqual({
                    added: row.refused ? [] : [LATER],
                    already: [],
                    refused: row.refused ? [LATER] : undefined,
                    error: undefined,
                  });
                } else {
                  expect(cAnswer).toBeUndefined();
                }
                expect({
                  liveU: (await session.followed()).includes(LATER),
                  childU: child.topics.has(LATER),
                  cRowU: session.row(c).includes(LATER),
                  notices: session.notices(LATER),
                }).toEqual({
                  liveU: !row.refused && row.cAsks,
                  childU: !row.refused,
                  cRowU: false,
                  notices: row.refused && row.cAsks ? 1 : 0,
                });

                const laterFrom = calls.length;
                const later = await session.tool("envoy_subscribe", { topics: [LATER] });
                await settle();
                expect({
                  added: later.details.added,
                  already: later.details.already,
                  refused: later.details.refused,
                  error: later.details.registrationError,
                }).toEqual({
                  added: row.refused ? [LATER] : [],
                  already: row.refused ? [] : [LATER],
                  refused: undefined,
                  error: undefined,
                });
                expect(
                  subscribeCalls(laterFrom).map((call) => ({
                    host: call.hostAtSend,
                    owner: call.body.session_id,
                    topics: call.body.topics,
                    status: call.status,
                  }))
                ).toEqual([
                  {
                    host: a,
                    owner: a,
                    topics: expect.arrayContaining([LATER, OTHER]),
                    status: 200,
                  },
                ]);
                expect({
                  aOwnU: recordedTopics(session).includes(LATER),
                  liveU: (await session.followed()).includes(LATER),
                  aRowU: session.row(a).includes(LATER),
                  cRowU: session.row(c).includes(LATER),
                }).toEqual({ aOwnU: true, liveU: true, aRowU: true, cRowU: false });
                session.answerReads(c, "unknown");
                const returnCallsFrom = calls.length;
                const returnedFrom = session.received.length;
                await session.host.switchTo(c, "resume");
                await settle();
                expect(session.answeredReads(c)).toBeGreaterThan(0);
                expect(
                  calls
                    .slice(returnCallsFrom)
                    .some((call) => call.path === `/v1/interests/${c}` && call.status === 503)
                ).toBe(true);
                const returned = registrationsOf(session, c, returnedFrom);
                expect(returned.length).toBeGreaterThan(0);
                expect({
                  own: {
                    u: recordedTopics(session).includes(LATER),
                    v: recordedTopics(session).includes(OTHER),
                  },
                  live: {
                    u: (await session.followed()).includes(LATER),
                    v: (await session.followed()).includes(OTHER),
                  },
                  firstWire: { u: returned[0]?.includes(LATER), v: returned[0]?.includes(OTHER) },
                  row: { u: session.row(c).includes(LATER), v: session.row(c).includes(OTHER) },
                  frame: {
                    u: await session.frame(LATER, `${query}-u`),
                    v: await session.frame(OTHER, `${query}-v`),
                  },
                }).toEqual({
                  own: { u: row.cOwnsU, v: true },
                  live: { u: row.cOwnsU, v: true },
                  firstWire: { u: row.cOwnsU, v: true },
                  row: { u: row.cOwnsU, v: true },
                  frame: { u: row.cOwnsU ? 1 : 0, v: 1 },
                });
              }),
            { transcripts: true, rows: true, sessionFile: `/tmp/${a}.jsonl` }
          );
        })
      );
    }

    for (const row of [
      { name: "silent C acceptance", caller: "C", aP: false, cP: true },
      { name: "genuine A acceptance control", caller: "A", aP: true, cP: false },
    ] as const) {
      test(
        `owner transition private snapshot: ${row.name}`,
        inRow(() =>
          withToolTopics(
            `switch-private-owner-${row.caller}`,
            (session) =>
              withTopicWire(session, async (calls) => {
                const a = session.host.context.sessionManager.getSessionId();
                const b = `${a}_b`;
                const c = `${a}_c`;
                const p = PEER;
                const q = "notifications.agent.ses_switch_private_owner_q";
                expect([agent(a), agent(b), agent(c)]).not.toContain(p);
                expect([agent(a), agent(b), agent(c)]).not.toContain(q);
                expect(
                  (await session.followed()).filter((topic) => topic === p || topic === q)
                ).toEqual([]);
                const qFrom = calls.length;
                const acceptedQ = await session.tool("envoy_subscribe", { topics: [q] });
                expect({
                  added: acceptedQ.details.added,
                  already: acceptedQ.details.already,
                  refused: acceptedQ.details.refused,
                  error: acceptedQ.details.registrationError,
                }).toEqual({ added: [q], already: [], refused: undefined, error: undefined });
                const qWire = calls
                  .slice(qFrom)
                  .filter((call) => call.path === "/v1/interests/subscribe");
                expect(qWire.length).toBeGreaterThan(0);
                for (const call of qWire) {
                  expect(call).toMatchObject({ hostAtSend: a, status: 200 });
                  expect(call.body.session_id).toBe(a);
                  expect(call.body.topics).toContain(agent(a));
                  expect(call.body.topics).not.toContain(q);
                }
                expect((await session.followed()).includes(q)).toBe(true);
                expect(
                  newestReplayState(session.host.context.sessionManager.getEntries())?.topics ?? []
                ).not.toContain(q);
                expect(session.row(a)).not.toContain(q);

                if (row.caller === "C") session.host.moveTo(c);
                const caller = row.caller === "C" ? c : a;
                expect(session.host.context.sessionManager.getSessionId()).toBe(caller);
                expect(natsState.controls.get(deliverSubject(a))?.active()).toBe(true);
                expect(natsState.controls.get(deliverSubject(c))?.active() ?? false).toBe(false);
                const pFrom = calls.length;
                const acceptedP = await session.tool("envoy_subscribe", { topics: [p] });
                expect({
                  added: acceptedP.details.added,
                  already: acceptedP.details.already,
                  refused: acceptedP.details.refused,
                  error: acceptedP.details.registrationError,
                }).toEqual({ added: [p], already: [], refused: undefined, error: undefined });
                const pWire = calls
                  .slice(pFrom)
                  .filter((call) => call.path === "/v1/interests/subscribe");
                expect(pWire.length).toBeGreaterThan(0);
                for (const call of pWire) {
                  expect(call).toMatchObject({ hostAtSend: caller, status: 200 });
                  expect(call.body.session_id).toBe(a);
                  expect(call.body.topics).toContain(agent(a));
                  expect(call.body.topics).not.toContain(agent(c));
                  expect(call.body.topics).not.toContain(p);
                  expect(call.body.topics).not.toContain(q);
                }
                expect(natsState.controls.get(deliverSubject(a))?.active()).toBe(true);
                expect(natsState.controls.get(deliverSubject(c))?.active() ?? false).toBe(false);
                expect((await session.followed()).includes(p)).toBe(true);
                expect(
                  newestReplayState(session.host.context.sessionManager.getEntries())?.topics ?? []
                ).not.toContain(p);
                expect(session.row(a)).not.toContain(p);
                expect(session.row(c)).not.toContain(p);
                session.host.moveTo(a);
                const bFrom = session.received.length;
                await session.host.switchTo(b, "new");
                expect(registrationsOf(session, b, bFrom).length).toBeGreaterThan(0);
                expect(
                  (await session.followed()).filter((topic) => topic === p || topic === q)
                ).toEqual([]);
                expect(natsState.controls.get(deliverSubject(b))?.active()).toBe(true);

                const readsBeforeA = session.answeredReads(a);
                const aFrom = session.received.length;
                await session.host.switchTo(a, "resume");
                expect(session.answeredReads(a)).toBeGreaterThan(readsBeforeA);
                const aWire = registrationsOf(session, a, aFrom);
                expect(aWire.length).toBeGreaterThan(0);
                expect(aWire[0]).toContain(agent(a));
                expect(natsState.controls.get(deliverSubject(a))?.active()).toBe(true);
                const aLive = await session.followed();
                const aReturn = {
                  liveP: aLive.includes(p),
                  liveQ: aLive.includes(q),
                  replayP: (
                    newestReplayState(session.host.context.sessionManager.getEntries())?.topics ??
                    []
                  ).includes(p),
                  replayQ: (
                    newestReplayState(session.host.context.sessionManager.getEntries())?.topics ??
                    []
                  ).includes(q),
                  rowP: session.row(a).includes(p),
                  rowQ: session.row(a).includes(q),
                  firstWireP: aWire[0]?.includes(p),
                  firstWireQ: aWire[0]?.includes(q),
                  anyWireP: aWire.some((topics) => topics.includes(p)),
                  anyWireQ: aWire.some((topics) => topics.includes(q)),
                };
                const readsBeforeC = session.answeredReads(c);
                const cFrom = session.received.length;
                await session.host.switchTo(c, "resume");
                expect(session.answeredReads(c)).toBeGreaterThan(readsBeforeC);
                const cWire = registrationsOf(session, c, cFrom);
                expect(cWire.length).toBeGreaterThan(0);
                expect(cWire[0]).toContain(agent(c));
                expect(natsState.controls.get(deliverSubject(c))?.active()).toBe(true);
                const cLive = await session.followed();
                const cReturn = {
                  liveP: cLive.includes(p),
                  liveQ: cLive.includes(q),
                  replayP: (
                    newestReplayState(session.host.context.sessionManager.getEntries())?.topics ??
                    []
                  ).includes(p),
                  replayQ: (
                    newestReplayState(session.host.context.sessionManager.getEntries())?.topics ??
                    []
                  ).includes(q),
                  rowP: session.row(c).includes(p),
                  rowQ: session.row(c).includes(q),
                  firstWireP: cWire[0]?.includes(p),
                  firstWireQ: cWire[0]?.includes(q),
                  anyWireP: cWire.some((topics) => topics.includes(p)),
                  anyWireQ: cWire.some((topics) => topics.includes(q)),
                };
                const writes = session.host.fixture.entries.filter(
                  (entry) => entry.customType === REPLAY_STATE_ENTRY
                );
                expect(writes.length).toBeGreaterThan(0);
                for (const entry of writes) {
                  const data = entry.data;
                  const topics: unknown =
                    typeof data === "object" && data !== null && "topics" in data
                      ? data.topics
                      : [];
                  expect(
                    Array.isArray(topics)
                      ? topics.filter((topic) => topic === p || topic === q)
                      : []
                  ).toEqual([]);
                }
                const wire = calls.filter((call) => call.path === "/v1/interests/subscribe");
                expect(wire.every((call) => call.status === 200)).toBe(true);
                expect(
                  wire.some(
                    (call) =>
                      Array.isArray(call.body.topics) &&
                      (call.body.topics.includes(p) || call.body.topics.includes(q))
                  )
                ).toBe(false);
                expect(cReturn).toEqual({
                  liveP: row.cP,
                  liveQ: false,
                  replayP: false,
                  replayQ: false,
                  rowP: false,
                  rowQ: false,
                  firstWireP: false,
                  firstWireQ: false,
                  anyWireP: false,
                  anyWireQ: false,
                });
                expect(aReturn).toEqual({
                  liveP: row.aP,
                  liveQ: true,
                  replayP: false,
                  replayQ: false,
                  rowP: false,
                  rowQ: false,
                  firstWireP: false,
                  firstWireQ: false,
                  anyWireP: false,
                  anyWireQ: false,
                });
              }),
            { transcripts: true, rows: true }
          )
        )
      );
    }

    for (const row of [
      { name: "A removes live P after capture", cancel: "A", kept: true },
      { name: "C cancels its captured P control", cancel: "C", kept: false },
    ] as const) {
      test(
        `owner transition local-only capture: ${row.name}`,
        inRow(() =>
          withToolTopics(
            `switch-local-only-capture-${row.cancel}`,
            (session) =>
              withTopicWire(session, async (calls) => {
                const a = session.host.context.sessionManager.getSessionId();
                const c = `${a}_c`;
                const p = PEER;
                session.host.moveTo(c);
                const held = session.hold(agent(a));
                const subscribing = session.tool("envoy_subscribe", { topics: [p] });
                await until(
                  "C's local-only P operation to reach its captured send",
                  rowProbe(() => held.at() >= 0)
                );
                expect(session.received[held.at()]).toEqual({ sessionID: a, topics: [agent(a)] });
                expect((await session.followed()).includes(p)).toBe(true);
                const captured = calls.find((call) => call.path === "/v1/interests/subscribe");
                expect({ host: captured?.hostAtSend, status: captured?.status }).toEqual({
                  host: c,
                  status: undefined,
                });
                expect(
                  newestReplayState(session.host.context.sessionManager.getEntries())?.topics ?? []
                ).not.toContain(p);
                session.host.moveTo(row.cancel === "A" ? a : c);
                const unsubscribing = session.tool("envoy_unsubscribe", { topics: [p] });
                await until(
                  "the named private unsubscribe to finish its listener call before acceptance",
                  rowProbe(() =>
                    calls.some(
                      (call) =>
                        call.path === "/v1/interests/unsubscribe" &&
                        call.status === 200 &&
                        call.body.session_id === a &&
                        Array.isArray(call.body.topics) &&
                        call.body.topics.includes(p)
                    )
                  )
                );
                await settle();
                expect({
                  liveP: (await session.followed()).includes(p),
                  capturedUnanswered: captured?.answeredAt === undefined,
                  sent: session.received.length,
                  aRowP: session.row(a).includes(p),
                  cRowP: session.row(c).includes(p),
                }).toEqual({
                  liveP: false,
                  capturedUnanswered: true,
                  sent: held.at() + 1,
                  aRowP: false,
                  cRowP: false,
                });
                session.host.moveTo(a);
                held.release();
                const [subscribed, unsubscribed] = await Promise.all([subscribing, unsubscribing]);
                expect({
                  added: subscribed.details.added,
                  already: subscribed.details.already,
                  refused: subscribed.details.refused,
                  error: subscribed.details.registrationError,
                  removed: unsubscribed.details.removed,
                  unsubscribeError: unsubscribed.details.registrationError,
                }).toEqual({
                  added: [p],
                  already: [],
                  refused: undefined,
                  error: undefined,
                  removed: [p],
                  unsubscribeError: undefined,
                });
                expect((await session.followed()).includes(p)).toBe(false);
                session.answerReads(c, "unknown");
                const readsBefore = session.answeredReads(c);
                const returnedFrom = session.received.length;
                await session.host.switchTo(c, "resume");
                expect(session.answeredReads(c)).toBeGreaterThan(readsBefore);
                const returned = registrationsOf(session, c, returnedFrom);
                expect(returned.length).toBeGreaterThan(0);
                expect({
                  liveP: (await session.followed()).includes(p),
                  replayP: (
                    newestReplayState(session.host.context.sessionManager.getEntries())?.topics ??
                    []
                  ).includes(p),
                  rowP: session.row(c).includes(p),
                  firstWireP: returned[0]?.includes(p),
                  anyWireP: returned.some((topics) => topics.includes(p)),
                }).toEqual({
                  liveP: row.kept,
                  replayP: false,
                  rowP: false,
                  firstWireP: false,
                  anyWireP: false,
                });
                expect(
                  calls
                    .filter((call) => call.path === "/v1/interests/subscribe")
                    .every(
                      (call) => Array.isArray(call.body.topics) && !call.body.topics.includes(p)
                    )
                ).toBe(true);
              }),
            { transcripts: true, rows: true }
          )
        )
      );
    }

    test(
      "a return to a session whose transcript is empty registers the topics its row holds",
      inRow(() =>
        withToolTopics(
          "switch-return-empty",
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            await session.tool("envoy_subscribe", { topics: [OWN] });
            await session.host.switchTo(`${id}_b`, "new");
            const returned = session.received.length;
            await session.host.switchTo(id, "resume");
            expect({
              firstOnReturn: registrationsOf(session, id, returned)[0],
              followed: (await session.followed()).includes(OWN),
            }).toEqual({ firstOnReturn: [agent(id), OWN].sort(), followed: true });
          },
          { rows: true }
        )
      )
    );

    test.each([
      {
        label: "a current removal after an already answer",
        repeat: true,
        stale: false,
        kept: false,
      },
      {
        label: "a current removal without a repeated subscribe",
        repeat: false,
        stale: false,
        kept: false,
      },
      { label: "a stale removal before the new follow", repeat: true, stale: true, kept: true },
    ])("a replayed removal cancels only the follow it addresses: %p", (row) =>
      inRow(() =>
        withToolTopics(
          `switch-removal-debt-${row.repeat}-${row.stale}`,
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            const staleAt = new Date(Date.now() - 120_000);
            await session.tool("envoy_subscribe", { topics: [OWN] });
            if (row.repeat) {
              const repeated = await session.tool("envoy_subscribe", { topics: [OWN] });
              expect(repeated.details.already).toEqual([OWN]);
            }
            const from = session.received.length;
            session.removal(OWN, row.stale ? staleAt : new Date());
            if (!row.stale) {
              await until(
                "the registration without the removed topic",
                rowProbe(() =>
                  session.received.slice(from).some(({ topics }) => !topics.includes(OWN))
                )
              );
            }
            await settle();
            const afterRemoval = (await session.followed()).includes(OWN);
            await session.host.switchTo(`${id}_b`, "new");
            session.answerReads(id, "unknown");
            const returned = session.received.length;
            await session.host.switchTo(id, "resume");
            expect({
              afterRemoval,
              carried: registrationsOf(session, id, returned)[0]?.includes(OWN),
              followed: (await session.followed()).includes(OWN),
              shown: await session.frame(OWN, `removal-debt-${row.repeat}-${row.stale}`),
            }).toEqual({
              afterRemoval: row.kept,
              carried: row.kept,
              followed: row.kept,
              shown: row.kept ? 1 : 0,
            });
          },
          {
            transcripts: true,
            rows: true,
            ...(row.stale && { drop: (customType: string) => customType === REPLAY_STATE_ENTRY }),
          }
        )
      )()
    );

    test.each([
      { label: "fresh addressed removal", removal: "fresh", kept: false },
      { label: "stale removal control", removal: "stale", kept: true },
      { label: "other owner's unsubscribe alone control", removal: "none", kept: true },
    ] as const)(
      "a fresh removal cancels its owner's right even when U is already not live: %p",
      (row) =>
        inRow(() => {
          const query = `switch-removal-live-noop-${row.removal}`;
          return withToolTopics(
            query,
            async (session) => {
              const a = session.host.context.sessionManager.getSessionId();
              const b = `${a}_b`;
              const c = `${a}_c`;
              const removals: {
                readonly sessionID: string;
                readonly subject: string;
                readonly addressedOwner: string;
                readonly topics: readonly string[] | undefined;
                readonly storedAtMs: number;
                readonly freshness: { readonly topic: string; readonly accepted: boolean }[];
                readonly closes: { readonly topic: string; readonly changedLiveSet: boolean }[];
                closed?: readonly string[];
              }[] = [];
              const order: string[] = [];
              const realClose = deliveryLedger.closeReplayedRemoval;
              const closing = spyOn(deliveryLedger, "closeReplayedRemoval").mockImplementation(
                async (frame, host) => {
                  const envelope = JSON.parse(frame.data) as { readonly payload: string };
                  const event = JSON.parse(envelope.payload) as {
                    readonly payload: { readonly session_id: string };
                  };
                  const trace: (typeof removals)[number] = {
                    sessionID: host.sessionID,
                    subject: (frame as typeof frame & { readonly subject: string }).subject,
                    addressedOwner: event.payload.session_id,
                    topics: subscriptionRemovedTopics(frame.data, host.sessionID),
                    storedAtMs: frame.storedAtMs,
                    freshness: [],
                    closes: [],
                  };
                  removals.push(trace);
                  const relay = host.relay;
                  const closed = await realClose(frame, {
                    ...host,
                    relay:
                      relay === undefined
                        ? undefined
                        : {
                            followedBefore: (topic, storedAtMs) => {
                              const accepted = relay.followedBefore(topic, storedAtMs);
                              trace.freshness.push({ topic, accepted });
                              return accepted;
                            },
                          },
                    close: (topic) => {
                      const changedLiveSet = host.close(topic);
                      trace.closes.push({ topic, changedLiveSet });
                      return changedLiveSet;
                    },
                  });
                  trace.closed = closed;
                  order.push("removal-processed");
                  return closed;
                }
              );
              try {
                await withTopicWire(session, async (calls) => {
                  expect({
                    liveU: (await session.followed()).includes(LATER),
                    ownU: recordedTopics(session).includes(LATER),
                    rowU: session.row(a).includes(LATER),
                  }).toEqual({ liveU: false, ownU: false, rowU: false });
                  const beforeSubscribe = Date.now();
                  let accepted = false;
                  let subscribeAnswered = false;
                  const held = session.hold(LATER, () => {
                    accepted = true;
                    order.push("A-acceptance");
                    return "accept";
                  });
                  const subscribing = session
                    .tool("envoy_subscribe", { topics: [LATER] })
                    .finally(() => {
                      subscribeAnswered = true;
                    });
                  await until(
                    "A's U registration to wait before acceptance",
                    rowProbe(() => held.at() >= 0)
                  );
                  const clock = consumerSnapshot(
                    session.host.context.sessionManager.getEntries(),
                    a
                  )?.follows[LATER];
                  expect(clock).toBeNumber();
                  if (clock === undefined) throw new Error("A's U follow clock was not persisted");
                  expect(clock).toBeGreaterThanOrEqual(beforeSubscribe);
                  expect(clock).toBeLessThanOrEqual(Date.now());
                  expect(session.received[held.at()]).toEqual({
                    sessionID: a,
                    topics: expect.arrayContaining([agent(a), LATER]),
                  });
                  expect({
                    accepted,
                    subscribeAnswered,
                    liveU: (await session.followed()).includes(LATER),
                    ownU: recordedTopics(session).includes(LATER),
                    rowU: session.row(a).includes(LATER),
                  }).toEqual({
                    accepted: false,
                    subscribeAnswered: false,
                    liveU: true,
                    ownU: false,
                    rowU: false,
                  });

                  session.host.moveTo(c);
                  const unsubscribing = session.tool("envoy_unsubscribe", { topics: [LATER] });
                  await until(
                    "C's unsubscribe to answer before A's parked acceptance",
                    rowProbe(() =>
                      calls.some(
                        (call) =>
                          call.path === "/v1/interests/unsubscribe" &&
                          call.body.session_id === a &&
                          Array.isArray(call.body.topics) &&
                          call.body.topics.includes(LATER) &&
                          call.status === 200
                      )
                    )
                  );
                  order.push("C-unsubscribe-answered");
                  expect(session.unsubscribes).toContainEqual({ sessionID: a, topics: [LATER] });
                  expect({
                    aRelay: natsState.controls.get(deliverSubject(a))?.active(),
                    cRelay: natsState.controls.get(deliverSubject(c))?.active() ?? false,
                    accepted,
                    subscribeAnswered,
                    liveU: (await session.followed()).includes(LATER),
                    ownU: recordedTopics(session).includes(LATER),
                    rowU: session.row(a).includes(LATER),
                  }).toEqual({
                    aRelay: true,
                    cRelay: false,
                    accepted: false,
                    subscribeAnswered: false,
                    liveU: false,
                    ownU: false,
                    rowU: false,
                  });
                  session.host.moveTo(a);
                  expect(
                    consumerSnapshot(session.host.context.sessionManager.getEntries(), a)?.follows[
                      LATER
                    ]
                  ).toBe(clock);
                  const unsubscribesBefore = session.unsubscribes.length;
                  if (row.removal !== "none") {
                    const storedAt =
                      row.removal === "fresh"
                        ? new Date()
                        : new Date(clock - FOLLOW_CLOCK_ALLOWANCE_MS - 1);
                    session.removal(LATER, storedAt);
                    await until(
                      "the real replay freshness gate before A's acceptance",
                      rowProbe(() => removals[0]?.closed !== undefined)
                    );
                    await until(
                      "the removal's done answer",
                      rowProbe(() =>
                        natsState.published.some(
                          (published) =>
                            published.subject.startsWith(`_INBOX.removal.${query}.`) &&
                            new TextDecoder().decode(published.data) === "done"
                        )
                      )
                    );
                    expect(removals).toEqual([
                      {
                        sessionID: a,
                        subject: agent(a),
                        addressedOwner: a,
                        topics: [LATER],
                        storedAtMs: storedAt.getTime(),
                        freshness: [{ topic: LATER, accepted: row.removal === "fresh" }],
                        closes:
                          row.removal === "fresh" ? [{ topic: LATER, changedLiveSet: false }] : [],
                        closed: [],
                      },
                    ]);
                  } else {
                    await settle();
                    expect(removals).toEqual([]);
                  }
                  expect(session.unsubscribes.length).toBe(unsubscribesBefore);
                  expect({ accepted, subscribeAnswered }).toEqual({
                    accepted: false,
                    subscribeAnswered: false,
                  });
                  expect(order).toEqual(
                    row.removal === "none"
                      ? ["C-unsubscribe-answered"]
                      : ["C-unsubscribe-answered", "removal-processed"]
                  );
                  held.release();
                  const [subscribed, unsubscribed] = await Promise.all([
                    subscribing,
                    unsubscribing,
                  ]);
                  expect({
                    added: subscribed.details.added,
                    already: subscribed.details.already,
                    error: subscribed.details.registrationError,
                    removed: unsubscribed.details.removed,
                    kept: unsubscribed.details.kept,
                    unsubscribeError: unsubscribed.details.registrationError,
                  }).toEqual({
                    added: [LATER],
                    already: [],
                    error: undefined,
                    removed: [LATER],
                    kept: undefined,
                    unsubscribeError: undefined,
                  });
                  expect(order).toEqual(
                    row.removal === "none"
                      ? ["C-unsubscribe-answered", "A-acceptance"]
                      : ["C-unsubscribe-answered", "removal-processed", "A-acceptance"]
                  );
                  expect(
                    session.received
                      .slice(held.at() + 1)
                      .some(({ sessionID, topics }) => sessionID === a && !topics.includes(LATER))
                  ).toBe(true);
                  expect({
                    liveU: (await session.followed()).includes(LATER),
                    rowU: session.row(a).includes(LATER),
                  }).toEqual({ liveU: false, rowU: true });

                  await session.host.switchTo(b, "new");
                  session.answerReads(a, "unknown");
                  const readsBefore = session.answeredReads(a);
                  const returnedFrom = session.received.length;
                  await session.host.switchTo(a, "resume");
                  expect(session.answeredReads(a)).toBeGreaterThan(readsBefore);
                  const returned = registrationsOf(session, a, returnedFrom);
                  expect(returned.length).toBeGreaterThan(0);
                  expect(returned[0]).toContain(agent(a));
                  expect({
                    ownU: recordedTopics(session).includes(LATER),
                    liveU: (await session.followed()).includes(LATER),
                    firstWireU: returned[0]?.includes(LATER),
                    anyWireU: returned.some((topics) => topics.includes(LATER)),
                    shownU: await session.frame(LATER, `${query}-returned`),
                  }).toEqual({
                    ownU: row.kept,
                    liveU: row.kept,
                    firstWireU: row.kept,
                    anyWireU: row.kept,
                    shownU: row.kept ? 1 : 0,
                  });
                });
              } finally {
                closing.mockRestore();
              }
            },
            { transcripts: true, rows: true }
          );
        })()
    );

    for (const row of [
      {
        name: "fresh addressed removal",
        removal: "fresh",
        want: { recordedU: false, liveU: false, firstWireU: false, anyWireU: false, shownU: 0 },
      },
      {
        name: "stale removal control",
        removal: "stale",
        want: { recordedU: true, liveU: true, firstWireU: true, anyWireU: true, shownU: 1 },
      },
      {
        name: "other-owner unsubscribe alone control",
        removal: "none",
        want: { recordedU: true, liveU: true, firstWireU: true, anyWireU: true, shownU: 1 },
      },
      {
        name: "lifecycle correction fresh U preserves non-live V",
        removal: "fresh",
        liveV: false,
        want: { recordedU: false, liveU: false, firstWireU: false, anyWireU: false, shownU: 0 },
      },
      {
        name: "lifecycle correction no removal preserves non-live U and V",
        removal: "none",
        liveV: false,
        want: { recordedU: true, liveU: true, firstWireU: true, anyWireU: true, shownU: 1 },
      },
      {
        name: "lifecycle correction fresh U preserves live V",
        removal: "fresh",
        liveV: true,
        want: { recordedU: false, liveU: false, firstWireU: false, anyWireU: false, shownU: 0 },
      },
      {
        name: "lifecycle correction stale U preserves non-live U and V",
        removal: "stale",
        liveV: false,
        want: { recordedU: true, liveU: true, firstWireU: true, anyWireU: true, shownU: 1 },
      },
      {
        name: "lifecycle correction fresh U preserves accepted unwritten non-live V",
        removal: "fresh",
        liveV: false,
        unwrittenV: true,
        want: { recordedU: false, liveU: false, firstWireU: false, anyWireU: false, shownU: 0 },
      },
    ] as const) {
      test(
        `owner transition recorded removal: ${row.name}`,
        inRow(async () => {
          const v = "liveV" in row ? OTHER : undefined;
          const liveV = "liveV" in row && row.liveV;
          const unwrittenV = "unwrittenV" in row;
          const acceptedTopics = v === undefined ? [LATER] : [LATER, v];
          const initialTopics = unwrittenV ? [LATER] : acceptedTopics;
          const removedTopics = v !== undefined && !liveV ? acceptedTopics : [LATER];
          const query =
            v === undefined
              ? `switch-recorded-removal-${row.removal}`
              : `switch-lifecycle-recorded-removal-${row.removal}-${liveV}-${unwrittenV}`;
          let phase: "setup" | "park" | "unsubscribe" | "removal" | "drain" | "return" = "setup";
          let current: ToolTopics | undefined;
          let a = "";
          let c = "";
          let recordedFlush = false;
          const order: string[] = [];
          const queued: {
            readonly sessionID: string;
            readonly hostID: string;
            readonly own: boolean;
          }[] = [];
          const releases: { readonly hostID: string; readonly topics: readonly string[] }[] = [];
          const restorables: { mockRestore(): void }[] = [];
          const realCreateLedger = deliveryLedger.createDeliveryLedger;
          const creatingLedger = spyOn(deliveryLedger, "createDeliveryLedger").mockImplementation(
            (options) => {
              const ledger = realCreateLedger(options);
              const followedChanged = ledger.followedChanged;
              const released = ledger.released;
              restorables.push(
                spyOn(ledger, "followedChanged").mockImplementation(async (...args) => {
                  await followedChanged(...args);
                  if (
                    phase === "setup" &&
                    current !== undefined &&
                    current.host.context.sessionManager.getSessionId() === a &&
                    recordedTopics(current).includes(LATER)
                  )
                    recordedFlush = true;
                })
              );
              restorables.push(
                spyOn(ledger, "released").mockImplementation(async (...args) => {
                  await released(...args);
                  if (
                    phase === "unsubscribe" &&
                    current?.host.context.sessionManager.getSessionId() === c
                  ) {
                    releases.push({ hostID: c, topics: [...args[0]] });
                    order.push("C-ledger-released-returned");
                  }
                })
              );
              return ledger;
            }
          );
          const realLane = registrationLanes.registrationLane;
          const observeLane: typeof realLane = (options) => {
            const lane = realLane(options);
            const register = lane.register;
            restorables.push(
              spyOn(lane, "register").mockImplementation((own) => {
                const result = register(own);
                if (phase === "unsubscribe" && current !== undefined) {
                  queued.push({
                    sessionID: options.session(),
                    hostID: current.host.context.sessionManager.getSessionId(),
                    own: own !== undefined,
                  });
                  order.push("C-empty-registration-queued");
                }
                return result;
              })
            );
            return lane;
          };
          const creatingLane = spyOn(registrationLanes, "registrationLane").mockImplementation(
            observeLane
          );
          try {
            await withToolTopics(
              query,
              async (session) => {
                current = session;
                a = session.host.context.sessionManager.getSessionId();
                c = `${a}_c`;
                const b = `${a}_b`;
                const removals: {
                  readonly sessionID: string;
                  readonly subject: string;
                  readonly addressedOwner: string;
                  readonly topics: readonly string[] | undefined;
                  readonly storedAtMs: number;
                  readonly freshness: { readonly topic: string; readonly accepted: boolean }[];
                  readonly closes: { readonly topic: string; readonly changedLiveSet: boolean }[];
                  closed?: readonly string[];
                }[] = [];
                const realClose = deliveryLedger.closeReplayedRemoval;
                const closing = spyOn(deliveryLedger, "closeReplayedRemoval").mockImplementation(
                  async (frame, host) => {
                    const envelope = JSON.parse(frame.data) as { readonly payload: string };
                    const event = JSON.parse(envelope.payload) as {
                      readonly payload: { readonly session_id: string };
                    };
                    const trace: (typeof removals)[number] = {
                      sessionID: host.sessionID,
                      subject: (frame as typeof frame & { readonly subject: string }).subject,
                      addressedOwner: event.payload.session_id,
                      topics: subscriptionRemovedTopics(frame.data, host.sessionID),
                      storedAtMs: frame.storedAtMs,
                      freshness: [],
                      closes: [],
                    };
                    removals.push(trace);
                    const relay = host.relay;
                    const closed = await realClose(frame, {
                      ...host,
                      relay:
                        relay === undefined
                          ? undefined
                          : {
                              followedBefore: (topic, storedAtMs) => {
                                const accepted = relay.followedBefore(topic, storedAtMs);
                                trace.freshness.push({ topic, accepted });
                                return accepted;
                              },
                            },
                      close: (topic) => {
                        const changedLiveSet = host.close(topic);
                        trace.closes.push({ topic, changedLiveSet });
                        return changedLiveSet;
                      },
                    });
                    trace.closed = closed;
                    order.push("removal-processed");
                    return closed;
                  }
                );
                try {
                  await withTopicWire(session, async (calls) => {
                    expect({
                      liveU: (await session.followed()).includes(LATER),
                      recordedU: recordedTopics(session).includes(LATER),
                      rowU: session.row(a).includes(LATER),
                      clockU: consumerSnapshot(session.host.context.sessionManager.getEntries(), a)
                        ?.follows[LATER],
                    }).toEqual({ liveU: false, recordedU: false, rowU: false, clockU: undefined });
                    const beforeSubscribe = Date.now();
                    const subscribed = await session.tool("envoy_subscribe", {
                      topics: initialTopics,
                    });
                    await settle();
                    expect({
                      added: subscribed.details.added,
                      already: subscribed.details.already,
                      error: subscribed.details.registrationError,
                      recordedFlush,
                      recordedU: recordedTopics(session).includes(LATER),
                      liveU: (await session.followed()).includes(LATER),
                      rowU: session.row(a).includes(LATER),
                    }).toEqual({
                      added: initialTopics,
                      already: [],
                      error: undefined,
                      recordedFlush: true,
                      recordedU: true,
                      liveU: true,
                      rowU: true,
                    });
                    expect(
                      calls.some(
                        (call) =>
                          call.path === "/v1/interests/subscribe" &&
                          call.body.session_id === a &&
                          call.hostAtSend === a &&
                          Array.isArray(call.body.topics) &&
                          call.body.topics.includes(LATER) &&
                          call.status === 200
                      )
                    ).toBe(true);
                    const clock = consumerSnapshot(
                      session.host.context.sessionManager.getEntries(),
                      a
                    )?.follows[LATER];
                    expect(clock).toBeNumber();
                    if (clock === undefined)
                      throw new Error("A's completed follow has no persisted clock");
                    expect(clock).toBeGreaterThanOrEqual(beforeSubscribe);
                    expect(clock).toBeLessThanOrEqual(Date.now());
                    if (unwrittenV && v !== undefined) {
                      const acceptedV = await session.tool("envoy_subscribe", { topics: [v] });
                      expect({
                        added: acceptedV.details.added,
                        already: acceptedV.details.already,
                        error: acceptedV.details.registrationError,
                      }).toEqual({ added: [v], already: [], error: undefined });
                    }
                    if (v !== undefined) {
                      expect(recordedTopics(session).includes(v)).toBe(!unwrittenV);
                      expect(session.row(a)).toContain(v);
                      expect((await session.followed()).includes(v)).toBe(true);
                      expect(
                        consumerSnapshot(session.host.context.sessionManager.getEntries(), a)
                          ?.follows[v]
                      ).toBeNumber();
                    }
                    order.push("A-subscribe-and-ledger-flush-completed");

                    phase = "park";
                    let parkedAccepted = false;
                    const held = session.hold(LATER, () => {
                      parkedAccepted = true;
                      order.push("parked-A-reconnect-accepted");
                      return "accept";
                    });
                    await session.reconnect();
                    expect(held.at()).toBeGreaterThanOrEqual(0);
                    expect(session.received[held.at()]).toEqual({
                      sessionID: a,
                      topics: expect.arrayContaining([agent(a), ...acceptedTopics]),
                    });
                    const parkedCount = session.received.length;
                    expect(parkedCount).toBe(held.at() + 1);
                    expect(parkedAccepted).toBe(false);
                    expect(recordedTopics(session)).toContain(LATER);
                    expect(natsState.controls.get(deliverSubject(a))?.active()).toBe(true);
                    order.push("A-reconnect-parked");

                    phase = "unsubscribe";
                    session.host.moveTo(c);
                    let unsubscribeAnswered = false;
                    const unsubscribing = session
                      .tool("envoy_unsubscribe", { topics: removedTopics })
                      .finally(() => {
                        unsubscribeAnswered = true;
                      });
                    await until(
                      "C's completed release and queued state-only registration behind A's reconnect",
                      rowProbe(() => queued.length > 0)
                    );
                    expect(queued).toEqual([{ sessionID: a, hostID: c, own: false }]);
                    expect(releases).toEqual([{ hostID: c, topics: removedTopics }]);
                    expect(session.unsubscribes).toEqual([{ sessionID: a, topics: removedTopics }]);
                    const unsubscribeCalls = calls.filter(
                      (call) => call.path === "/v1/interests/unsubscribe"
                    );
                    expect(
                      unsubscribeCalls.map((call) => ({
                        method: call.method,
                        owner: call.body.session_id,
                        host: call.hostAtSend,
                        topics: call.body.topics,
                        status: call.status,
                      }))
                    ).toEqual([
                      { method: "POST", owner: a, host: c, topics: removedTopics, status: 200 },
                    ]);
                    expect({
                      hostID: session.host.context.sessionManager.getSessionId(),
                      aRelay: natsState.controls.get(deliverSubject(a))?.active(),
                      cRelay: natsState.controls.get(deliverSubject(c))?.active() ?? false,
                      parkedAccepted,
                      unsubscribeAnswered,
                      registrations: session.received.length,
                      liveU: (await session.followed()).includes(LATER),
                      recordedU: recordedTopics(session).includes(LATER),
                      rowU: session.row(a).includes(LATER),
                    }).toEqual({
                      hostID: c,
                      aRelay: true,
                      cRelay: false,
                      parkedAccepted: false,
                      unsubscribeAnswered: false,
                      registrations: parkedCount,
                      liveU: false,
                      recordedU: false,
                      rowU: false,
                    });
                    const beforeRemoval = [
                      "A-subscribe-and-ledger-flush-completed",
                      "A-reconnect-parked",
                      "C-ledger-released-returned",
                      "C-empty-registration-queued",
                    ];
                    expect(order).toEqual(beforeRemoval);

                    session.host.moveTo(a);
                    phase = "removal";
                    expect(recordedTopics(session)).toContain(LATER);
                    expect((await session.followed()).includes(LATER)).toBe(false);
                    expect(
                      consumerSnapshot(session.host.context.sessionManager.getEntries(), a)
                        ?.follows[LATER]
                    ).toBe(clock);
                    if (v !== undefined) {
                      expect(recordedTopics(session).includes(v)).toBe(!unwrittenV);
                      expect((await session.followed()).includes(v)).toBe(liveV);
                      expect(session.row(a).includes(v)).toBe(liveV);
                    }
                    if (row.removal !== "none") {
                      const storedAt =
                        row.removal === "fresh"
                          ? new Date()
                          : new Date(clock - FOLLOW_CLOCK_ALLOWANCE_MS - 1);
                      if (row.removal === "fresh")
                        expect(storedAt.getTime()).toBeGreaterThanOrEqual(clock);
                      else
                        expect(storedAt.getTime()).toBeLessThan(clock - FOLLOW_CLOCK_ALLOWANCE_MS);
                      session.removal(LATER, storedAt);
                      await until(
                        "the addressed freshness guard and close result while A's reconnect waits",
                        rowProbe(() => removals[0]?.closed !== undefined)
                      );
                      await until(
                        "the addressed removal frame's done answer",
                        rowProbe(() =>
                          natsState.published.some(
                            (published) =>
                              published.subject.startsWith(`_INBOX.removal.${query}.`) &&
                              new TextDecoder().decode(published.data) === "done"
                          )
                        )
                      );
                      expect(removals).toEqual([
                        {
                          sessionID: a,
                          subject: agent(a),
                          addressedOwner: a,
                          topics: [LATER],
                          storedAtMs: storedAt.getTime(),
                          freshness: [{ topic: LATER, accepted: row.removal === "fresh" }],
                          closes:
                            row.removal === "fresh"
                              ? [{ topic: LATER, changedLiveSet: false }]
                              : [],
                          closed: [],
                        },
                      ]);
                    } else {
                      await settle();
                      expect(removals).toEqual([]);
                    }
                    expect({
                      parkedAccepted,
                      unsubscribeAnswered,
                      registrations: session.received.length,
                      liveU: (await session.followed()).includes(LATER),
                    }).toEqual({
                      parkedAccepted: false,
                      unsubscribeAnswered: false,
                      registrations: parkedCount,
                      liveU: false,
                    });
                    expect(order).toEqual(
                      row.removal === "none"
                        ? beforeRemoval
                        : [...beforeRemoval, "removal-processed"]
                    );
                    const afterRemovalV =
                      v === undefined
                        ? undefined
                        : {
                            recorded: recordedTopics(session).includes(v),
                            live: (await session.followed()).includes(v),
                          };

                    phase = "drain";
                    held.release();
                    const unsubscribed = await unsubscribing;
                    await settle();
                    expect({
                      removed: unsubscribed.details.removed,
                      kept: unsubscribed.details.kept,
                      error: unsubscribed.details.registrationError,
                      parkedAccepted,
                      unsubscribeAnswered,
                    }).toEqual({
                      removed: removedTopics,
                      kept: undefined,
                      error: undefined,
                      parkedAccepted: true,
                      unsubscribeAnswered: true,
                    });
                    const drained = session.received.slice(held.at() + 1);
                    expect(drained.length).toBeGreaterThan(0);
                    expect(
                      drained.every(
                        ({ sessionID, topics }) =>
                          sessionID === a && topics.includes(agent(a)) && !topics.includes(LATER)
                      )
                    ).toBe(true);
                    expect(
                      consumerSnapshot(session.host.context.sessionManager.getEntries(), a)
                        ?.follows[LATER]
                    ).toBeUndefined();
                    expect((await session.followed()).includes(LATER)).toBe(false);
                    expect(order).toEqual([
                      ...(row.removal === "none"
                        ? beforeRemoval
                        : [...beforeRemoval, "removal-processed"]),
                      "parked-A-reconnect-accepted",
                    ]);
                    const afterDrainV =
                      v === undefined
                        ? undefined
                        : {
                            recorded: recordedTopics(session).includes(v),
                            live: (await session.followed()).includes(v),
                          };

                    phase = "return";
                    const bFrom = session.received.length;
                    await session.host.switchTo(b, "new");
                    const byB = registrationsOf(session, b, bFrom);
                    expect(byB.length).toBeGreaterThan(0);
                    expect(
                      byB.every(
                        (topics) =>
                          topics.includes(agent(b)) &&
                          !topics.includes(LATER) &&
                          !topics.includes(agent(a)) &&
                          !topics.includes(agent(c))
                      )
                    ).toBe(true);
                    expect({
                      liveU: (await session.followed()).includes(LATER),
                      recordedU: recordedTopics(session).includes(LATER),
                    }).toEqual({ liveU: false, recordedU: false });
                    session.answerReads(a, "unknown");
                    const readsBefore = session.answeredReads(a);
                    const returnedFrom = session.received.length;
                    const returnCallsFrom = calls.length;
                    await session.host.switchTo(a, "resume");
                    expect(session.answeredReads(a)).toBeGreaterThan(readsBefore);
                    expect(
                      calls
                        .slice(returnCallsFrom)
                        .some((call) => call.path === `/v1/interests/${a}` && call.status === 503)
                    ).toBe(true);
                    const returned = registrationsOf(session, a, returnedFrom);
                    expect(returned.length).toBeGreaterThan(0);
                    expect(
                      returned.every(
                        (topics) =>
                          topics.includes(agent(a)) &&
                          !topics.includes(agent(b)) &&
                          !topics.includes(agent(c))
                      )
                    ).toBe(true);
                    const returnedV =
                      v === undefined
                        ? undefined
                        : {
                            recorded: recordedTopics(session).includes(v),
                            live: (await session.followed()).includes(v),
                            firstWire: returned[0]?.includes(v),
                            allWire: returned.every((topics) => topics.includes(v)),
                            row: session.row(a).includes(v),
                            shown: await session.frame(v, `${query}-returned-v`),
                          };
                    expect({
                      recordedU: recordedTopics(session).includes(LATER),
                      liveU: (await session.followed()).includes(LATER),
                      firstWireU: returned[0]?.includes(LATER),
                      anyWireU: returned.some((topics) => topics.includes(LATER)),
                      shownU: await session.frame(
                        LATER,
                        v === undefined ? `${query}-returned` : `${query}-returned-u`
                      ),
                    }).toEqual(row.want);
                    if (v !== undefined) {
                      expect(returnedV).toEqual({
                        recorded: true,
                        live: true,
                        firstWire: true,
                        allWire: true,
                        row: true,
                        shown: 1,
                      });
                      if (!unwrittenV) {
                        expect({ afterRemovalV, afterDrainV }).toEqual({
                          afterRemovalV: { recorded: true, live: liveV },
                          afterDrainV: { recorded: true, live: liveV },
                        });
                      }
                    }
                  });
                } finally {
                  closing.mockRestore();
                }
              },
              {
                transcripts: true,
                rows: true,
                ...(unwrittenV && {
                  drop: (customType: string, data: unknown) =>
                    phase === "setup" &&
                    customType === REPLAY_STATE_ENTRY &&
                    typeof data === "object" &&
                    data !== null &&
                    "topics" in data &&
                    Array.isArray(data.topics) &&
                    data.topics.includes(v),
                }),
              }
            );
          } finally {
            for (const restorable of restorables.reverse()) restorable.mockRestore();
            creatingLane.mockRestore();
            creatingLedger.mockRestore();
          }
        })
      );
    }

    for (const row of [
      { name: "A cancels saved P", cancel: "A", omitted: false, aP: false, aQ: true, bP: true },
      {
        name: "A cancels all saved topics",
        cancel: "A",
        omitted: true,
        aP: false,
        aQ: false,
        bP: true,
      },
      {
        name: "no cancellation control",
        cancel: "none",
        omitted: false,
        aP: true,
        aQ: true,
        bP: true,
      },
      {
        name: "B cancels only its P control",
        cancel: "B",
        omitted: false,
        aP: true,
        aQ: true,
        bP: false,
      },
    ] as const) {
      test(
        `lifecycle correction saved private cancellation: ${row.name}`,
        inRow(() =>
          withToolTopics(
            `lifecycle-saved-private-${row.cancel}-${row.omitted}`,
            (session) =>
              withTopicWire(session, async (calls) => {
                const a = session.host.context.sessionManager.getSessionId();
                const b = `${a}_b`;
                const p = "notifications.agent.ses_lifecycle_saved_private_p";
                const q = "notifications.agent.ses_lifecycle_saved_private_q";
                const acceptedA = await session.tool("envoy_subscribe", { topics: [p, q] });
                expect({
                  added: acceptedA.details.added,
                  error: acceptedA.details.registrationError,
                  live: (await session.followed()).filter((topic) => topic === p || topic === q),
                }).toEqual({ added: [p, q], error: undefined, live: [p, q] });
                await session.host.switchTo(b, "new");
                expect(
                  (await session.followed()).filter((topic) => topic === p || topic === q)
                ).toEqual([]);
                const acceptedB = await session.tool("envoy_subscribe", { topics: [p] });
                expect({
                  added: acceptedB.details.added,
                  error: acceptedB.details.registrationError,
                }).toEqual({ added: [p], error: undefined });

                if (row.cancel !== "none") {
                  if (row.cancel === "A") session.host.moveTo(a);
                  expect(natsState.controls.get(deliverSubject(b))?.active()).toBe(true);
                  expect(natsState.controls.get(deliverSubject(a))?.active() ?? false).toBe(false);
                  const cancelled = await session.tool(
                    "envoy_unsubscribe",
                    row.omitted ? {} : { topics: [p] }
                  );
                  expect({
                    removed: cancelled.details.removed,
                    error: cancelled.details.registrationError,
                    liveP: (await session.followed()).includes(p),
                  }).toEqual({ removed: [p], error: undefined, liveP: false });
                  expect(session.unsubscribes).toContainEqual({ sessionID: b, topics: [p] });
                }

                const aFrom = session.received.length;
                await session.host.switchTo(a, "resume");
                const aWire = registrationsOf(session, a, aFrom);
                const aLive = await session.followed();
                const aReturn = { p: aLive.includes(p), q: aLive.includes(q) };
                const bFrom = session.received.length;
                await session.host.switchTo(b, "resume");
                const bWire = registrationsOf(session, b, bFrom);
                const bLive = await session.followed();
                const bReturn = { p: bLive.includes(p), q: bLive.includes(q) };

                await session.host.switchTo(a, "resume");
                const future = await session.tool("envoy_subscribe", { topics: [p] });
                await session.host.switchTo(b, "resume");
                await session.host.switchTo(a, "resume");
                const futureReturnP = (await session.followed()).includes(p);
                const writes = session.host.fixture.entries.filter(
                  (entry) => entry.customType === REPLAY_STATE_ENTRY
                );
                expect(writes.length).toBeGreaterThan(0);
                for (const entry of writes) {
                  const data = entry.data;
                  const topics: unknown =
                    typeof data === "object" && data !== null && "topics" in data
                      ? data.topics
                      : [];
                  expect(
                    Array.isArray(topics)
                      ? topics.filter((topic) => topic === p || topic === q)
                      : []
                  ).toEqual([]);
                }
                const wire = calls.filter((call) => call.path === "/v1/interests/subscribe");
                expect(wire.length).toBeGreaterThan(0);
                for (const call of wire) {
                  expect(call.status).toBe(200);
                  expect(call.body.topics).not.toContain(p);
                  expect(call.body.topics).not.toContain(q);
                }
                for (const [id, returned] of [
                  [a, aWire],
                  [b, bWire],
                ] as const) {
                  expect(returned.length).toBeGreaterThan(0);
                  expect(returned.every((topics) => topics.includes(agent(id)))).toBe(true);
                  expect(session.row(id)).not.toContain(p);
                  expect(session.row(id)).not.toContain(q);
                }
                expect(bReturn).toEqual({ p: row.bP, q: false });
                expect(futureReturnP).toBe(true);
                expect({
                  returned: aReturn,
                  future: {
                    added: future.details.added,
                    already: future.details.already,
                    error: future.details.registrationError,
                  },
                }).toEqual({
                  returned: { p: row.aP, q: row.aQ },
                  future: {
                    added: row.aP ? [] : [p],
                    already: row.aP ? [p] : [],
                    error: undefined,
                  },
                });
              }),
            { transcripts: true, rows: true }
          )
        )
      );
    }

    for (const row of [
      { name: "named A cancellation", cancel: true, omitted: false, u: false, v: true },
      { name: "all-topic A cancellation", cancel: true, omitted: true, u: false, v: false },
      { name: "no cancellation control", cancel: false, omitted: false, u: true, v: true },
    ] as const) {
      test(
        `lifecycle correction saved public cancellation before return read: ${row.name}`,
        inRow(() =>
          withToolTopics(
            `lifecycle-saved-public-${row.cancel}-${row.omitted}`,
            (session) =>
              withTopicWire(session, async (calls) => {
                const a = session.host.context.sessionManager.getSessionId();
                const b = `${a}_b`;
                const u = LATER;
                const v = OTHER;
                const acceptedA = await session.tool("envoy_subscribe", { topics: [u, v] });
                expect(acceptedA.details.added).toEqual([u, v]);
                expect(acceptedA.details.registrationError).toBeUndefined();
                expect(recordedTopics(session)).toEqual(expect.arrayContaining([u, v]));
                await session.host.switchTo(b, "new");
                const acceptedB = await session.tool("envoy_subscribe", { topics: [u] });
                expect(acceptedB.details.added).toEqual([u]);
                expect(acceptedB.details.registrationError).toBeUndefined();
                expect(recordedTopics(session)).toContain(u);

                if (row.cancel) {
                  session.host.moveTo(a);
                  expect(natsState.controls.get(deliverSubject(b))?.active()).toBe(true);
                  expect(recordedTopics(session)).toEqual(expect.arrayContaining([u, v]));
                  const cancelled = await session.tool(
                    "envoy_unsubscribe",
                    row.omitted ? {} : { topics: [u] }
                  );
                  expect({
                    removed: cancelled.details.removed,
                    error: cancelled.details.registrationError,
                    liveU: (await session.followed()).includes(u),
                  }).toEqual({ removed: [u], error: undefined, liveU: false });
                  expect(session.unsubscribes).toContainEqual({ sessionID: b, topics: [u] });
                  session.host.moveTo(b);
                }

                const read = Promise.withResolvers<void>();
                const readsBefore = session.answeredReads(a);
                const from = session.received.length;
                const callFrom = calls.length;
                session.answerReads(a, "unknown", read.promise);
                let returned = false;
                const returning = session.host.switchTo(a, "resume").then(() => {
                  returned = true;
                });
                let beforeRead: { readonly u: boolean; readonly v: boolean } | undefined;
                let beforeReadWire: readonly (readonly string[])[] = [];
                try {
                  await until(
                    "A's reopened relay and unanswered return row",
                    rowProbe(
                      () =>
                        natsState.controls.get(deliverSubject(a))?.active() === true &&
                        calls
                          .slice(callFrom)
                          .some(
                            (call) =>
                              call.path === `/v1/interests/${a}` && call.status === undefined
                          )
                    )
                  );
                  expect(session.answeredReads(a)).toBe(readsBefore);
                  expect(returned).toBe(false);
                  const live = await session.followed();
                  beforeRead = { u: live.includes(u), v: live.includes(v) };
                  await session.reconnect();
                  beforeReadWire = registrationsOf(session, a, from);
                  expect(beforeReadWire.length).toBeGreaterThan(0);
                  expect(session.answeredReads(a)).toBe(readsBefore);
                  expect(returned).toBe(false);
                } finally {
                  read.resolve();
                  await returning;
                }
                const returnedWire = registrationsOf(session, a, from);
                const live = await session.followed();
                const aReturn = {
                  ownU: recordedTopics(session).includes(u),
                  ownV: recordedTopics(session).includes(v),
                  liveU: live.includes(u),
                  liveV: live.includes(v),
                  frameU: await session.frame(u, `saved-public-${row.omitted}-u`),
                  frameV: await session.frame(v, `saved-public-${row.omitted}-v`),
                };
                expect(session.answeredReads(a)).toBeGreaterThan(readsBefore);
                expect(
                  calls
                    .slice(callFrom)
                    .some((call) => call.path === `/v1/interests/${a}` && call.status === 503)
                ).toBe(true);
                session.answerReads(b, "unknown");
                const bFrom = session.received.length;
                await session.host.switchTo(b, "resume");
                const bWire = registrationsOf(session, b, bFrom);
                expect({
                  ownU: recordedTopics(session).includes(u),
                  liveU: (await session.followed()).includes(u),
                  firstWireU: bWire[0]?.includes(u),
                  allWireU: bWire.every((topics) => topics.includes(u)),
                  rowU: session.row(b).includes(u),
                  frameU: await session.frame(u, `saved-public-${row.omitted}-b-u`),
                }).toEqual({
                  ownU: true,
                  liveU: true,
                  firstWireU: true,
                  allWireU: true,
                  rowU: true,
                  frameU: 1,
                });
                expect(bWire.length).toBeGreaterThan(0);
                expect(beforeRead).toEqual({ u: row.u, v: row.v });
                for (const wire of [beforeReadWire, returnedWire]) {
                  expect(wire[0]).toContain(agent(a));
                  expect(wire[0]?.includes(u)).toBe(row.u);
                  expect(wire[0]?.includes(v)).toBe(row.v);
                  expect(wire.every((topics) => topics.includes(u) === row.u)).toBe(true);
                  expect(wire.every((topics) => topics.includes(v) === row.v)).toBe(true);
                }
                expect(aReturn).toEqual({
                  ownU: row.u,
                  ownV: row.v,
                  liveU: row.u,
                  liveV: row.v,
                  frameU: row.u ? 1 : 0,
                  frameV: row.v ? 1 : 0,
                });
              }),
            { transcripts: true, rows: true }
          )
        )
      );
    }

    for (const row of [
      {
        name: "same waiting operation is refused",
        cAsks: true,
        refuse: true,
        prior: false,
        u: false,
      },
      {
        name: "distinct prior C U survives refusal",
        cAsks: true,
        refuse: true,
        prior: true,
        u: true,
      },
      { name: "no-refusal control", cAsks: true, refuse: false, prior: false, u: true },
      { name: "no-C-operation control", cAsks: false, refuse: false, prior: false, u: false },
    ] as const) {
      test(
        `lifecycle correction refusal after acceptance: ${row.name}`,
        inRow(() =>
          withToolTopics(
            `lifecycle-refusal-after-acceptance-${row.cAsks}-${row.refuse}-${row.prior}`,
            (session) =>
              withTopicWire(session, async (calls) => {
                const a = session.host.context.sessionManager.getSessionId();
                const c = `${a}_c`;
                const x = OWN;
                const y = NOTICE;
                const u = LATER;
                const v = OTHER;
                const tool = session.host.fixture.tools.find(
                  (candidate) => candidate.name === "envoy_subscribe"
                );
                if (tool === undefined) throw new Error("envoy_subscribe was not registered");
                const operations: {
                  readonly id: string;
                  readonly owner: string;
                  answered: boolean;
                }[] = [];
                const subscribe = (id: string, topic: string) => {
                  const operation = {
                    id,
                    owner: session.host.context.sessionManager.getSessionId(),
                    answered: false,
                  };
                  operations.push(operation);
                  return tool
                    .execute(id, { topics: [topic] }, undefined, undefined, session.host.context)
                    .then((answer) => {
                      operation.answered = true;
                      return answer;
                    });
                };
                const resultOf = (answer: ToolResult | undefined) => ({
                  added: answer?.details.added,
                  already: answer?.details.already,
                  refused: answer?.details.refused,
                  error: answer?.details.registrationError,
                });
                const subscribes = (from: number) =>
                  calls.slice(from).filter((call) => call.path === "/v1/interests/subscribe");
                const carries = (call: TopicWireCall | undefined, topic: string) =>
                  call !== undefined &&
                  Array.isArray(call.body.topics) &&
                  call.body.topics.includes(topic);

                session.host.moveTo(c);
                const acceptedV = await subscribe("C:prior-V", v);
                expect(resultOf(acceptedV)).toEqual({
                  added: [v],
                  already: [],
                  refused: undefined,
                  error: undefined,
                });
                if (row.prior) {
                  const acceptedU = await subscribe("C:prior-U", u);
                  expect(resultOf(acceptedU)).toEqual({
                    added: [u],
                    already: [],
                    refused: undefined,
                    error: undefined,
                  });
                  const priorWire = subscribes(0).at(-1);
                  expect(priorWire?.hostAtSend).toBe(c);
                  expect(priorWire?.body.session_id).toBe(a);
                  expect(priorWire?.status).toBe(200);
                  expect(carries(priorWire, u)).toBe(true);
                  expect(operations.find(({ id }) => id === "C:prior-U")?.answered).toBe(true);
                  session.host.moveTo(a);
                  const removed = await session.tool("envoy_unsubscribe", { topics: [u] });
                  expect(removed.details.removed).toEqual([u]);
                  expect(removed.details.registrationError).toBeUndefined();
                  expect((await session.followed()).includes(u)).toBe(false);
                }
                session.host.moveTo(a);
                const from = calls.length;
                const heldX = session.hold(x);
                const subscribingX = subscribe("A:parked-X", x);
                await until(
                  "X's captured registration",
                  rowProbe(() => heldX.at() >= 0)
                );
                const heldY = session.hold(y);
                const heldC = row.cAsks
                  ? session.hold(y, () =>
                      row.refuse
                        ? Response.json(projectRefusal([u], "topic_not_in_project"), {
                            status: 403,
                          })
                        : "accept"
                    )
                  : undefined;
                const subscribingY = subscribe("A:queued-Y", y);
                await settle();
                session.host.moveTo(c);
                const subscribingC = row.cAsks ? subscribe("C:waiting-U", u) : undefined;
                await settle();
                expect(subscribes(from)).toHaveLength(1);
                expect(carries(subscribes(from)[0], u)).toBe(false);
                expect(heldY.at()).toBe(-1);
                expect(heldC?.at()).toBe(row.cAsks ? -1 : undefined);
                expect(operations.filter((operation) => !operation.answered)).toEqual([
                  { id: "A:parked-X", owner: a, answered: false },
                  { id: "A:queued-Y", owner: a, answered: false },
                  ...(row.cAsks ? [{ id: "C:waiting-U", owner: c, answered: false }] : []),
                ]);
                session.host.moveTo(a);
                heldX.release();
                await until(
                  "Y's send carrying C's waiting U",
                  rowProbe(() => heldY.at() >= 0)
                );
                const yWire = subscribes(from)[1];
                expect(yWire?.status).toBeUndefined();
                expect(yWire?.body.session_id).toBe(a);
                expect(yWire?.hostAtSend).toBe(a);
                expect(carries(yWire, y)).toBe(true);
                expect(carries(yWire, u)).toBe(row.cAsks);
                expect(heldC?.at()).toBe(row.cAsks ? -1 : undefined);
                heldY.release();
                if (heldC !== undefined) {
                  await until(
                    "C's own queued send after Y's accepted answer",
                    rowProbe(() => heldC.at() >= 0)
                  );
                }
                const [xAnswer, yAnswer] = await Promise.all([subscribingX, subscribingY]);
                expect(resultOf(xAnswer)).toEqual({
                  added: [x],
                  already: [],
                  refused: undefined,
                  error: undefined,
                });
                expect(resultOf(yAnswer)).toEqual({
                  added: [y],
                  already: [],
                  refused: undefined,
                  error: undefined,
                });
                expect(yWire?.status).toBe(200);
                if (row.cAsks) {
                  const cWire = subscribes(from)[2];
                  expect(cWire?.status).toBeUndefined();
                  expect(carries(cWire, u)).toBe(true);
                  expect(yWire?.answeredAt).toBeLessThan(cWire?.sentAt ?? 0);
                  expect(operations.find(({ id }) => id === "C:waiting-U")?.answered).toBe(false);
                }
                heldC?.release();
                const cAnswer = await subscribingC;
                await settle();
                const sent = subscribes(from);
                expect(sent.map((call) => ({ status: call.status, u: carries(call, u) }))).toEqual([
                  { status: 200, u: false },
                  { status: 200, u: row.cAsks },
                  ...(row.cAsks ? [{ status: row.refuse ? 403 : 200, u: true }] : []),
                  ...(row.refuse ? [{ status: 200, u: false }] : []),
                ]);
                expect(
                  sent.every(
                    (call, index) =>
                      call.body.session_id === a &&
                      call.hostAtSend === a &&
                      call.hostAtAnswer === a &&
                      call.answeredAt !== undefined &&
                      (index === 0 || (sent[index - 1]?.answeredAt ?? Infinity) < call.sentAt)
                  )
                ).toBe(true);
                if (row.cAsks) {
                  expect(resultOf(cAnswer)).toEqual({
                    added: row.refuse ? [] : [u],
                    already: [],
                    refused: row.refuse ? [u] : undefined,
                    error: undefined,
                  });
                } else {
                  expect(cAnswer).toBeUndefined();
                }
                expect(session.notices(u)).toBe(row.refuse ? 1 : 0);
                expect(operations.every((operation) => operation.answered)).toBe(true);
                expect(session.row(c)).toEqual([]);

                session.answerReads(c, "unknown");
                const cFrom = calls.length;
                await session.host.switchTo(c, "resume");
                const cWire = subscribes(cFrom);
                const cLive = await session.followed();
                const cReturn = {
                  ownU: recordedTopics(session).includes(u),
                  ownV: recordedTopics(session).includes(v),
                  liveU: cLive.includes(u),
                  liveV: cLive.includes(v),
                  liveY: cLive.includes(y),
                  firstWireU: carries(cWire[0], u),
                  allWireU: cWire.every((call) => carries(call, u)),
                  firstWireV: carries(cWire[0], v),
                  allWireV: cWire.every((call) => carries(call, v)),
                  rowU: session.row(c).includes(u),
                  rowV: session.row(c).includes(v),
                  frameU: await session.frame(u, `accepted-refused-${row.prior}-u`),
                  frameV: await session.frame(v, `accepted-refused-${row.prior}-v`),
                  frameY: await session.frame(y, `accepted-refused-${row.prior}-c-y`),
                };
                const futureFrom = calls.length;
                const futureAnswer = await subscribe("C:future-U", u);
                const future = {
                  result: resultOf(futureAnswer),
                  ownU: recordedTopics(session).includes(u),
                  liveU: (await session.followed()).includes(u),
                  rowU: session.row(c).includes(u),
                  frameU: await session.frame(u, `accepted-refused-${row.prior}-future-u`),
                };
                const futureWire = subscribes(futureFrom);
                session.answerReads(a, "unknown");
                const aFrom = calls.length;
                await session.host.switchTo(a, "resume");
                const aWire = subscribes(aFrom);
                const aReturn = {
                  ownY: recordedTopics(session).includes(y),
                  liveY: (await session.followed()).includes(y),
                  firstWireY: carries(aWire[0], y),
                  allWireY: aWire.every((call) => carries(call, y)),
                  rowY: session.row(a).includes(y),
                  frameY: await session.frame(y, `accepted-refused-${row.prior}-a-y`),
                };

                expect(cWire.length).toBeGreaterThan(0);
                expect(aWire.length).toBeGreaterThan(0);
                expect(
                  calls
                    .slice(cFrom)
                    .some((call) => call.path === `/v1/interests/${c}` && call.status === 503)
                ).toBe(true);
                expect(
                  calls
                    .slice(aFrom)
                    .some((call) => call.path === `/v1/interests/${a}` && call.status === 503)
                ).toBe(true);
                expect(aReturn).toEqual({
                  ownY: true,
                  liveY: true,
                  firstWireY: true,
                  allWireY: true,
                  rowY: true,
                  frameY: 1,
                });
                expect({
                  ownV: cReturn.ownV,
                  liveV: cReturn.liveV,
                  firstWireV: cReturn.firstWireV,
                  allWireV: cReturn.allWireV,
                  rowV: cReturn.rowV,
                  frameV: cReturn.frameV,
                  liveY: cReturn.liveY,
                  frameY: cReturn.frameY,
                }).toEqual({
                  ownV: true,
                  liveV: true,
                  firstWireV: true,
                  allWireV: true,
                  rowV: true,
                  frameV: 1,
                  liveY: false,
                  frameY: 0,
                });
                expect(
                  futureWire.map((call) => ({
                    owner: call.body.session_id,
                    host: call.hostAtSend,
                    u: carries(call, u),
                    status: call.status,
                  }))
                ).toEqual([{ owner: c, host: c, u: true, status: 200 }]);
                expect({
                  returned: {
                    ownU: cReturn.ownU,
                    liveU: cReturn.liveU,
                    firstWireU: cReturn.firstWireU,
                    allWireU: cReturn.allWireU,
                    rowU: cReturn.rowU,
                    frameU: cReturn.frameU,
                  },
                  future,
                }).toEqual({
                  returned: {
                    ownU: row.u,
                    liveU: row.u,
                    firstWireU: row.u,
                    allWireU: row.u,
                    rowU: row.u,
                    frameU: row.u ? 1 : 0,
                  },
                  future: {
                    result: {
                      added: row.u ? [] : [u],
                      already: row.u ? [u] : [],
                      refused: undefined,
                      error: undefined,
                    },
                    ownU: true,
                    liveU: true,
                    rowU: true,
                    frameU: 1,
                  },
                });
              }),
            { transcripts: true, rows: true }
          )
        )
      );
    }

    const withPausedRecoveryRelease = async (
      session: ToolTopics,
      topic: string,
      body: (resume: () => Promise<void>) => Promise<void>,
      releaseBlocked?: () => void
    ): Promise<void> => {
      const a = session.host.context.sessionManager.getSessionId();
      const previous = rowFetch();
      const applied = Promise.withResolvers<void>();
      const answered = Promise.withResolvers<void>();
      let paused = false;
      globalThis.fetch = standInFetch(async (input, init) => {
        const answer = await previous(input, init);
        const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
        if (
          !paused &&
          new URL(input.toString()).pathname === "/v1/interests/unsubscribe" &&
          request.session_id === a &&
          Array.isArray(request.topics) &&
          request.topics.includes(topic) &&
          answer.ok
        ) {
          paused = true;
          applied.resolve();
          await answered.promise;
        }
        return answer;
      });
      const recovering = session.host.switchTo(a);
      try {
        await settled("recovery's listener deletion before its response", applied.promise);
        expect(session.row(a)).not.toContain(topic);
        await body(async () => {
          answered.resolve();
          await recovering;
        });
      } finally {
        releaseBlocked?.();
        answered.resolve();
        await Promise.allSettled([recovering]);
        globalThis.fetch = previous;
      }
    };

    for (const row of [
      { name: "completed owner cancellation", cancel: "A", later: false, u: false },
      { name: "no mutation control", cancel: "none", later: false, u: true },
      { name: "other owner cancels shared follow control", cancel: "C", later: false, u: true },
      { name: "genuine later acquisition control", cancel: "A", later: true, u: true },
    ] as const) {
      test(
        `an open recovery rejects a row superseded by completed cancellation: ${row.name}`,
        inRow(() =>
          withToolTopics(
            `open-recovery-cancellation-${row.cancel}-${row.later}`,
            (session) =>
              withTopicWire(session, async (calls) => {
                const a = session.host.context.sessionManager.getSessionId();
                const b = `${a}_b`;
                const c = `${a}_c`;
                const u = LATER;
                const v = OTHER;
                const w = OWN;
                const accepted = await session.tool("envoy_subscribe", { topics: [u, v, w] });
                expect(accepted.details.added).toEqual([u, v, w]);
                expect(accepted.details.registrationError).toBeUndefined();
                expect(recordedTopics(session)).toEqual(expect.arrayContaining([u, v, w]));
                await session.host.switchTo(b, "new");
                const bAccepted = await session.tool("envoy_subscribe", { topics: [u, w] });
                expect(bAccepted.details.added).toEqual([u, w]);
                expect(bAccepted.details.registrationError).toBeUndefined();
                session.host.moveTo(a);
                const savedV = await session.tool("envoy_unsubscribe", { topics: [v] });
                expect(savedV.details.removed).toEqual([]);
                expect(savedV.details.registrationError).toBeUndefined();
                session.host.moveTo(b);
                session.answerReads(a, "unknown");
                const returnFrom = calls.length;
                await session.host.switchTo(a, "resume");
                expect(
                  calls
                    .slice(returnFrom)
                    .some((call) => call.path === `/v1/interests/${a}` && call.status === 503)
                ).toBe(true);
                expect(natsState.controls.get(deliverSubject(a))?.active()).toBe(true);
                expect(session.row(a)).toEqual(expect.arrayContaining([u, v, w]));
                expect(
                  newestReplayState(session.host.context.sessionManager.getEntries())?.unfollowed
                ).toContain(v);
                expect((await session.followed()).includes(v)).toBe(false);
                session.answerReads(a, "row");
                const recoveryFrom = calls.length;
                let resumedFrom = 0;
                await withPausedRecoveryRelease(session, v, async (resume) => {
                  const captured = calls
                    .slice(recoveryFrom)
                    .find((call) => call.path === `/v1/interests/${a}` && call.status === 200);
                  expect(captured?.answer).toMatchObject({
                    session_id: a,
                    topics: expect.arrayContaining([u, v, w]),
                  });
                  const duringFrom = calls.length;
                  if (row.cancel !== "none") {
                    if (row.cancel === "C") session.host.moveTo(c);
                    const cancelled = await session.tool("envoy_unsubscribe", { topics: [u] });
                    expect(cancelled.details.removed).toEqual([u]);
                    expect(cancelled.details.registrationError).toBeUndefined();
                    session.host.moveTo(a);
                    expect(session.row(a)).not.toContain(u);
                    expect((await session.followed()).includes(u)).toBe(false);
                    const deletion = calls
                      .slice(duringFrom)
                      .find(
                        (call) =>
                          call.path === "/v1/interests/unsubscribe" &&
                          Array.isArray(call.body.topics) &&
                          call.body.topics.includes(u)
                      );
                    expect(deletion).toBeDefined();
                    expect(deletion?.body.session_id).toBe(a);
                    expect(deletion?.status).toBe(200);
                    const stateOnly = calls
                      .slice(duringFrom)
                      .find(
                        (call) =>
                          call.path === "/v1/interests/subscribe" &&
                          call.body.session_id === a &&
                          call.status === 200
                      );
                    expect(stateOnly).toBeDefined();
                    expect(stateOnly?.body.topics).not.toContain(u);
                    expect(deletion?.answeredAt).toBeLessThan(stateOnly?.sentAt ?? 0);
                    if (row.cancel === "A") {
                      const written = newestReplayState(
                        session.host.context.sessionManager.getEntries()
                      );
                      expect(written).toBeDefined();
                      expect(written?.topics).not.toContain(u);
                      expect(written?.unfollowed ?? []).not.toContain(u);
                    }
                  }
                  if (row.later) {
                    const future = await session.tool("envoy_subscribe", { topics: [u] });
                    expect(future.details.added).toEqual([u]);
                    expect(future.details.registrationError).toBeUndefined();
                    expect(session.row(a)).toContain(u);
                  }
                  resumedFrom = session.received.length;
                  await resume();
                });
                await session.reconnect();
                const firstWire = registrationsOf(session, a, resumedFrom);
                const afterRecovery = {
                  ownU: recordedTopics(session).includes(u),
                  liveU: (await session.followed()).includes(u),
                  rowU: session.row(a).includes(u),
                  frameU: await session.frame(u, `${row.cancel}-${row.later}-resumed-U`),
                };
                session.answerReads(b, "unknown");
                const bFrom = session.received.length;
                await session.host.switchTo(b, "resume");
                const bWire = registrationsOf(session, b, bFrom);
                expect(bWire.length).toBeGreaterThan(0);
                expect(bWire.every((topics) => topics.includes(u) && topics.includes(w))).toBe(
                  true
                );
                expect({
                  ownU: recordedTopics(session).includes(u),
                  liveU: (await session.followed()).includes(u),
                  frameU: await session.frame(u, `${row.cancel}-${row.later}-B-U`),
                }).toEqual({ ownU: true, liveU: true, frameU: 1 });
                session.answerReads(a, "unknown");
                const aFrom = session.received.length;
                await session.host.switchTo(a, "resume");
                const returnedWire = registrationsOf(session, a, aFrom);
                for (const wire of [firstWire, returnedWire]) {
                  expect(wire.length).toBeGreaterThan(0);
                  expect(wire[0]?.includes(u)).toBe(row.u);
                  expect(wire.every((topics) => topics.includes(u) === row.u)).toBe(true);
                  expect(wire.every((topics) => topics.includes(w) && !topics.includes(v))).toBe(
                    true
                  );
                }
                expect(afterRecovery).toEqual({
                  ownU: row.u,
                  liveU: row.u,
                  rowU: row.u,
                  frameU: row.u ? 1 : 0,
                });
                expect({
                  ownU: recordedTopics(session).includes(u),
                  liveU: (await session.followed()).includes(u),
                  rowU: session.row(a).includes(u),
                  frameU: await session.frame(u, `${row.cancel}-${row.later}-returned-U`),
                  ownW: recordedTopics(session).includes(w),
                  liveW: (await session.followed()).includes(w),
                  rowW: session.row(a).includes(w),
                  frameW: await session.frame(w, `${row.cancel}-${row.later}-W`),
                }).toEqual({
                  ownU: row.u,
                  liveU: row.u,
                  rowU: row.u,
                  frameU: row.u ? 1 : 0,
                  ownW: true,
                  liveW: true,
                  rowW: true,
                  frameW: 1,
                });
              }),
            { transcripts: true, rows: true }
          )
        )
      );
    }

    for (const row of [
      {
        name: "same operation finishes refused",
        refuse: true,
        prior: "none",
        later: false,
        u: false,
      },
      { name: "no refusal control", refuse: false, prior: "none", later: false, u: true },
      {
        name: "distinct recorded right control",
        refuse: true,
        prior: "recorded",
        later: false,
        u: true,
      },
      {
        name: "distinct accepted unwritten right control",
        refuse: true,
        prior: "accepted",
        later: false,
        u: true,
      },
      {
        name: "genuine later acquisition control",
        refuse: true,
        prior: "none",
        later: true,
        u: true,
      },
    ] as const) {
      test(
        `an open recovery rejects provisional credit superseded by terminal refusal: ${row.name}`,
        inRow(() => {
          let dropPriorWrites = false;
          return withToolTopics(
            `open-recovery-refusal-${row.refuse}-${row.prior}-${row.later}`,
            (session) =>
              withTopicWire(session, async (calls) => {
                const a = session.host.context.sessionManager.getSessionId();
                const b = `${a}_b`;
                const c = `${a}_c`;
                const u = LATER;
                const v = OTHER;
                const w = OWN;
                const x = NOTICE;
                const y = "notifications.team.queued";
                const initial = await session.tool("envoy_subscribe", { topics: [v, w] });
                expect(initial.details.added).toEqual([v, w]);
                expect(initial.details.registrationError).toBeUndefined();
                await session.host.switchTo(b, "new");
                const bAccepted = await session.tool("envoy_subscribe", { topics: [u] });
                expect(bAccepted.details.added).toEqual([u]);
                expect(bAccepted.details.registrationError).toBeUndefined();
                session.host.moveTo(a);
                const savedV = await session.tool("envoy_unsubscribe", { topics: [v] });
                expect(savedV.details.removed).toEqual([]);
                expect(savedV.details.registrationError).toBeUndefined();
                session.host.moveTo(b);
                session.answerReads(a, "unknown");
                await session.host.switchTo(a, "resume");
                expect(
                  newestReplayState(session.host.context.sessionManager.getEntries())?.unfollowed
                ).toContain(v);
                expect(session.row(a)).toContain(v);
                expect((await session.followed()).includes(v)).toBe(false);
                if (row.prior !== "none") {
                  dropPriorWrites = row.prior === "accepted";
                  const prior = await session.tool("envoy_subscribe", { topics: [u] });
                  expect(prior.details.added).toEqual([u]);
                  expect(prior.details.registrationError).toBeUndefined();
                  expect(recordedTopics(session).includes(u)).toBe(row.prior === "recorded");
                  session.host.moveTo(c);
                  const cleared = await session.tool("envoy_unsubscribe", { topics: [u] });
                  expect(cleared.details.removed).toEqual([u]);
                  expect(cleared.details.registrationError).toBeUndefined();
                  session.host.moveTo(a);
                }
                const subscribe = session.host.fixture.tools.find(
                  (tool) => tool.name === "envoy_subscribe"
                );
                if (subscribe === undefined) throw new Error("envoy_subscribe was not registered");
                let uAnswered = false;
                const heldX = session.hold(x);
                const askingX = subscribe.execute("A:X", { topics: [x] });
                const pending: Promise<unknown>[] = [askingX];
                const heldY = session.hold(y);
                const heldU = session.hold(y, () =>
                  row.refuse
                    ? Response.json(projectRefusal([u], "topic_not_in_project"), { status: 403 })
                    : "accept"
                );
                try {
                  await until(
                    "X's captured send",
                    rowProbe(() => heldX.at() >= 0)
                  );
                  const askingY = subscribe.execute("A:Y", { topics: [y] });
                  const askingU = subscribe.execute("A:U", { topics: [u] }).then((answer) => {
                    uAnswered = true;
                    return answer;
                  });
                  pending.push(askingY, askingU);
                  await settle();
                  expect(heldY.at()).toBe(-1);
                  expect(heldU.at()).toBe(-1);
                  heldX.release();
                  await until(
                    "Y's send carrying the waiting U",
                    rowProbe(() => heldY.at() >= 0)
                  );
                  expect(session.received[heldY.at()]?.topics).toContain(u);
                  heldY.release();
                  await until(
                    "U's own send after Y's acceptance",
                    rowProbe(() => heldU.at() >= 0)
                  );
                  const [xAnswer, yAnswer] = await Promise.all([askingX, askingY]);
                  expect(xAnswer.details.added).toEqual([x]);
                  expect(yAnswer.details.added).toEqual([y]);
                  expect(xAnswer.details.registrationError).toBeUndefined();
                  expect(yAnswer.details.registrationError).toBeUndefined();
                  const acceptedY = calls.find(
                    (call) =>
                      call.path === "/v1/interests/subscribe" &&
                      call.status === 200 &&
                      Array.isArray(call.body.topics) &&
                      call.body.topics.includes(y) &&
                      call.body.topics.includes(u)
                  );
                  expect(acceptedY).toBeDefined();
                  expect(uAnswered).toBe(false);
                  if (row.prior !== "none") {
                    expect(recordedTopics(session).includes(u)).toBe(row.prior === "recorded");
                  }
                  const heldWire = calls.find(
                    (call) =>
                      call.path === "/v1/interests/subscribe" &&
                      call.status === undefined &&
                      Array.isArray(call.body.topics) &&
                      call.body.topics.includes(u)
                  );
                  expect(heldWire).toBeDefined();
                  expect(acceptedY?.answeredAt).toBeLessThan(heldWire?.sentAt ?? 0);
                  session.host.moveTo(c);
                  let cAnswered = false;
                  const clearing = session
                    .tool("envoy_unsubscribe", { topics: [u] })
                    .then((answer) => {
                      cAnswered = true;
                      return answer;
                    });
                  pending.push(clearing);
                  await until(
                    "C's applied listener deletion while U's own registration waits",
                    rowProbe(
                      () =>
                        calls.some(
                          (call) =>
                            call.path === "/v1/interests/unsubscribe" &&
                            call.hostAtSend === c &&
                            call.body.session_id === a &&
                            Array.isArray(call.body.topics) &&
                            call.body.topics.includes(u) &&
                            call.status === 200
                        ) && !session.row(a).includes(u)
                    )
                  );
                  expect(cAnswered).toBe(false);
                  expect(uAnswered).toBe(false);
                  expect(heldWire?.status).toBeUndefined();
                  session.host.moveTo(a);
                  session.answerReads(a, "row");
                  const recoveryFrom = calls.length;
                  let resumedFrom = 0;
                  await withPausedRecoveryRelease(
                    session,
                    v,
                    async (resume) => {
                      const captured = calls
                        .slice(recoveryFrom)
                        .find(
                          (call) =>
                            call.path === `/v1/interests/${a}` &&
                            call.method === "GET" &&
                            call.status === 200 &&
                            call.answeredAt !== undefined
                        );
                      expect(captured).toBeDefined();
                      const capturedRow =
                        typeof captured?.answer === "object" && captured.answer !== null
                          ? captured.answer
                          : undefined;
                      const capturedOwner: unknown =
                        capturedRow !== undefined && "session_id" in capturedRow
                          ? capturedRow.session_id
                          : undefined;
                      const capturedTopics: unknown =
                        capturedRow !== undefined && "topics" in capturedRow
                          ? capturedRow.topics
                          : undefined;
                      const rowTopics: readonly unknown[] = Array.isArray(capturedTopics)
                        ? [...capturedTopics]
                        : [];
                      expect({
                        owner: capturedOwner,
                        topicsAreArray: Array.isArray(capturedTopics),
                        u: rowTopics.includes(u),
                        v: rowTopics.includes(v),
                        w: rowTopics.includes(w),
                        x: rowTopics.includes(x),
                        y: rowTopics.includes(y),
                      }).toEqual({
                        owner: a,
                        topicsAreArray: true,
                        u: false,
                        v: true,
                        w: true,
                        x: true,
                        y: true,
                      });
                      expect(uAnswered).toBe(false);
                      expect(heldWire?.status).toBeUndefined();
                      expect((await session.followed()).includes(u)).toBe(false);
                      const settledFrom = calls.length;
                      heldU.release();
                      const [uAnswer, cleared] = await Promise.all([askingU, clearing]);
                      expect(cleared.details.removed).toEqual([u]);
                      expect(cleared.details.registrationError).toBeUndefined();
                      expect({
                        added: uAnswer.details.added,
                        refused: uAnswer.details.refused,
                        error: uAnswer.details.registrationError,
                        answered: uAnswered,
                        status: heldWire?.status,
                      }).toEqual({
                        added: row.refuse ? [] : [u],
                        refused: row.refuse ? [u] : undefined,
                        error: undefined,
                        answered: true,
                        status: row.refuse ? 403 : 200,
                      });
                      if (row.refuse) {
                        expect(heldWire?.answer).toEqual(
                          projectRefusal([u], "topic_not_in_project")
                        );
                        const reduced = calls
                          .slice(settledFrom)
                          .find(
                            (call) =>
                              call.path === "/v1/interests/subscribe" &&
                              call.body.session_id === a &&
                              call.status === 200
                          );
                        expect(reduced).toBeDefined();
                        expect(reduced?.body.topics).not.toContain(u);
                        expect(heldWire?.answeredAt).toBeLessThan(reduced?.sentAt ?? 0);
                      }
                      dropPriorWrites = false;
                      if (row.later) {
                        const acquired = await session.tool("envoy_subscribe", { topics: [u] });
                        expect(acquired.details.added).toEqual([u]);
                        expect(acquired.details.refused).toBeUndefined();
                        expect(acquired.details.registrationError).toBeUndefined();
                        expect(session.row(a)).toContain(u);
                      }
                      resumedFrom = session.received.length;
                      await resume();
                    },
                    heldU.release
                  );
                  await session.reconnect();
                  const recoveredWire = registrationsOf(session, a, resumedFrom);
                  const recovered = {
                    ownU: recordedTopics(session).includes(u),
                    liveU: (await session.followed()).includes(u),
                    rowU: session.row(a).includes(u),
                    frameU: await session.frame(u, `${row.prior}-${row.later}-recovered-U`),
                  };
                  session.answerReads(b, "unknown");
                  const bFrom = session.received.length;
                  await session.host.switchTo(b, "resume");
                  const bWire = registrationsOf(session, b, bFrom);
                  expect(bWire.length).toBeGreaterThan(0);
                  expect(bWire.every((topics) => topics.includes(u))).toBe(true);
                  expect({
                    ownU: recordedTopics(session).includes(u),
                    liveU: (await session.followed()).includes(u),
                    frameU: await session.frame(u, `${row.prior}-${row.later}-B-U`),
                  }).toEqual({ ownU: true, liveU: true, frameU: 1 });
                  session.answerReads(a, "unknown");
                  const aFrom = session.received.length;
                  await session.host.switchTo(a, "resume");
                  for (const wire of [recoveredWire, registrationsOf(session, a, aFrom)]) {
                    expect(wire.length).toBeGreaterThan(0);
                    expect(wire[0]?.includes(u)).toBe(row.u);
                    expect(wire.every((topics) => topics.includes(u) === row.u)).toBe(true);
                    expect(
                      wire.every((topics) => [w, x, y].every((topic) => topics.includes(topic)))
                    ).toBe(true);
                    expect(wire.some((topics) => topics.includes(v))).toBe(false);
                  }
                  expect(recovered).toEqual({
                    ownU: row.u,
                    liveU: row.u,
                    rowU: row.u,
                    frameU: row.u ? 1 : 0,
                  });
                  expect({
                    ownU: recordedTopics(session).includes(u),
                    liveU: (await session.followed()).includes(u),
                    rowU: session.row(a).includes(u),
                    frameU: await session.frame(u, `${row.prior}-${row.later}-returned-U`),
                    ownW: recordedTopics(session).includes(w),
                    frameW: await session.frame(w, `${row.prior}-${row.later}-W`),
                  }).toEqual({
                    ownU: row.u,
                    liveU: row.u,
                    rowU: row.u,
                    frameU: row.u ? 1 : 0,
                    ownW: true,
                    frameW: 1,
                  });
                } finally {
                  heldX.release();
                  heldY.release();
                  heldU.release();
                  await Promise.allSettled(pending);
                }
              }),
            {
              transcripts: true,
              rows: true,
              drop: (customType, data) =>
                dropPriorWrites &&
                customType === REPLAY_STATE_ENTRY &&
                typeof data === "object" &&
                data !== null &&
                "topics" in data &&
                Array.isArray(data.topics) &&
                data.topics.includes(LATER),
            }
          );
        })
      );
    }

    test.each([true, false])(
      "forgetting a foreign agent cancels every session's debt for its local subject: subscribed %p",
      (subscribed) =>
        inRow(() =>
          withToolTopics(
            `switch-forgotten-agent-debt-${subscribed}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const b = `${id}_b`;
              const c = `${id}_c`;
              session.host.moveTo(c);
              if (subscribed) {
                const answered = await session.tool("envoy_subscribe", { topics: [agent(id)] });
                expect(answered.details.already).toEqual([agent(id)]);
              }
              await session.host.switchTo(b, "new");
              const firstB = (await session.followed()).includes(agent(id));
              await session.host.switchTo(c, "resume");
              const returnedC = (await session.followed()).includes(agent(id));
              await session.host.switchTo(b, "resume");
              expect({
                firstB,
                returnedC,
                returnedB: (await session.followed()).includes(agent(id)),
                foreignOnWire: session.received.some(
                  ({ sessionID, topics }) => sessionID !== id && topics.includes(agent(id))
                ),
              }).toEqual({
                firstB: false,
                returnedC: false,
                returnedB: false,
                foreignOnWire: false,
              });
            },
            { transcripts: true, rows: true }
          )
        )()
    );

    test.each([
      { label: "named topics", parameters: { topics: [OWN] } },
      { label: "omitted topics", parameters: {} },
    ])("an unsubscribe after a silent move cancels the asking session's owed follows: %p", (row) =>
      inRow(() =>
        withToolTopics(
          `switch-unsubscribe-owed-${row.label.replaceAll(" ", "-")}`,
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            const c = `${id}_c`;
            await session.host.switchTo(c, "new");
            await session.tool("envoy_subscribe", { topics: [OWN] });
            await session.host.switchTo(id, "resume");
            await session.tool("envoy_subscribe", { topics: [OTHER] });
            session.host.moveTo(c);
            await session.tool("envoy_unsubscribe", row.parameters);
            session.answerReads(c, "unknown");
            const returned = session.received.length;
            await session.host.switchTo(c, "resume");
            const firstReturn = {
              carried: registrationsOf(session, c, returned)[0]?.includes(OWN),
              followed: (await session.followed()).includes(OWN),
            };
            session.answerReads(id, "unknown");
            await session.host.switchTo(id, "resume");
            const otherKept = (await session.followed()).includes(OTHER);
            await session.host.switchTo(c, "resume");
            expect({
              firstReturn,
              otherKept,
              followedAgain: (await session.followed()).includes(OWN),
            }).toEqual({
              firstReturn: { carried: false, followed: false },
              otherKept: true,
              followedAgain: false,
            });
          },
          {
            transcripts: true,
            rows: true,
            drop: (customType) => customType === REPLAY_STATE_ENTRY,
          }
        )
      )()
    );

    test.each([
      ["a return to the left session keeps the topics its session file records", "return", true],
      ["a first visit of the other session follows none of them (control)", "first", false],
    ] as const)(
      "while the read of a session's row waits, %s, so a registration and a frame in that wait carry them only then",
      (_case, kind, kept) =>
        inRow(() =>
          withToolTopics(
            `switch-waiting-${kind}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const next = `${id}_b`;
              await session.tool("envoy_subscribe", { topics: [OWN] });
              if (kind === "return") await session.host.switchTo(next, "new");
              const waiting = kind === "return" ? id : next;
              const read = Promise.withResolvers<void>();
              session.answerReads(waiting, "row", read.promise);
              const switched = session.host.switchTo(waiting, kind === "return" ? "resume" : "new");
              try {
                await until(
                  "the relay subject of the session switched to",
                  rowProbe(() => natsState.controls.get(deliverSubject(waiting))?.active() === true)
                );
                const inWait = await session.reconnect();
                const shown = await session.frame(OWN, `waiting-${kind}`);
                expect({
                  carried: inWait.some(
                    ({ sessionID, topics }) => sessionID === waiting && topics.includes(OWN)
                  ),
                  shown,
                }).toEqual({ carried: kept, shown: kept ? 1 : 0 });
              } finally {
                read.resolve();
                await switched;
              }
            },
            { transcripts: true, rows: true }
          )
        )()
    );

    test(
      "a subscribe made while a returned session's row is read, of a topic that session already owns, adds nothing",
      inRow(() =>
        withToolTopics(
          "switch-waiting-owned",
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            await session.tool("envoy_subscribe", { topics: [OWN] });
            await session.host.switchTo(`${id}_b`, "new");
            const released = await returnWhileRowRead(session, id);
            try {
              const again = await session.tool("envoy_subscribe", { topics: [OWN] });
              expect({ added: again.details.added, already: again.details.already }).toEqual({
                added: [],
                already: [OWN],
              });
            } finally {
              await released();
            }
          },
          { transcripts: true, rows: true }
        )
      )
    );

    test(
      "a topic whose registration met a 503 before a switch away is not registered by a reconnect while the returned session's row is read",
      inRow(() =>
        withToolTopics(
          "switch-waiting-unavailable",
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            session.answerAll(LATER, "unavailable");
            await session.tool("envoy_subscribe", { topics: [LATER] });
            await session.host.switchTo(`${id}_b`, "new");
            const released = await returnWhileRowRead(session, id);
            try {
              const inWait = await session.reconnect();
              expect({
                carried: inWait.some(
                  ({ sessionID, topics }) => sessionID === id && topics.includes(LATER)
                ),
                followed: (await session.followed()).includes(LATER),
              }).toEqual({ carried: false, followed: false });
            } finally {
              await released();
            }
          },
          { transcripts: true, rows: true }
        )
      )
    );

    test(
      "a return whose read of its row fails does not register a topic whose registration met a 503 before the switch away, then or once the row is read",
      inRow(() =>
        withToolTopics(
          "switch-unread-unavailable",
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            const answerAgain = session.answerAll(LATER, "unavailable");
            await session.tool("envoy_subscribe", { topics: [LATER] });
            answerAgain();
            await session.host.switchTo(`${id}_b`, "new");
            session.answerReads(id, "unknown");
            const returned = session.received.length;
            await session.host.switchTo(id, "resume");
            session.answerReads(id, "row");
            const later = session.received.length;
            await session.host.run(() => SESSION_HEARTBEAT_MS);
            await until(
              "the later pass's registration",
              rowProbe(() => registrationsOf(session, id, later).length > 0)
            );
            expect({
              carried: registrationsOf(session, id, returned).some((topics) =>
                topics.includes(LATER)
              ),
              followed: (await session.followed()).includes(LATER),
            }).toEqual({ carried: false, followed: false });
          },
          { transcripts: true, rows: true }
        )
      )
    );

    test(
      "a session a switch opens does not follow a private stream subject the left session followed",
      inRow(() =>
        withToolTopics("switch-private-next", async (session) => {
          const id = session.host.context.sessionManager.getSessionId();
          await session.tool("envoy_subscribe", { topics: [PEER] });
          await session.host.switchTo(`${id}_b`, "new");
          expect((await session.followed()).includes(PEER)).toBe(false);
        })
      )
    );

    test(
      "a fresh process that resumes a session follows what its session file records and not a private stream subject an earlier process followed there",
      inRow(async () => {
        const entries = await withToolTopics(
          "switch-private-cold",
          async (session) => {
            await session.tool("envoy_subscribe", { topics: [OWN, PEER] });
            return session.host.fixture.entries;
          },
          { transcripts: true }
        );
        const followed = await withToolTopics(
          "switch-private-cold-again",
          (session) => session.followed(),
          {
            transcripts: true,
            firstID: "ses_switch_private_cold",
            records: { ses_switch_private_cold: entries },
          }
        );
        expect([OWN, PEER].filter((topic) => followed.includes(topic))).toEqual([OWN]);
      })
    );

    test(
      "a return whose read of its row fails registers the topics its session file records, with their delivery clocks, still registers in a later pass whose recovery fails, and registers the topics its row holds once a later recovery completes",
      inRow(() =>
        withToolTopics(
          "switch-return-unread",
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            await session.tool("envoy_subscribe", { topics: [OWN] });
            await session.tool("envoy_subscribe", { topics: [LATER] });
            await session.host.switchTo(`${id}_b`, "new");
            const storedAt = new Date();
            session.answerReads(id, "unknown");
            const got = await sixtySecondsOn(async () => {
              const returned = session.received.length;
              await session.host.switchTo(id, "resume");
              const firstOnReturn = registrationsOf(session, id, returned)[0] ?? [];
              const shown = await session.frame(OWN, `unread-${id}`, storedAt);
              session.answerReads(id, [agent(id), OWN, "notifications.>"]);
              const failing = session.received.length;
              await session.host.switchTo(id);
              const registeredWhileFailing = registrationsOf(session, id, failing).length > 0;
              session.answerReads(id, "row");
              const later = session.received.length;
              await session.host.run(() => SESSION_HEARTBEAT_MS);
              await until(
                "the later pass's registration",
                rowProbe(() => registrationsOf(session, id, later).length > 0)
              );
              return {
                firstOnReturn: firstOnReturn.includes(OWN),
                shown,
                registeredWhileFailing,
                carriedLater: registrationsOf(session, id, later).some((topics) =>
                  topics.includes(LATER)
                ),
                followed: (await session.followed()).includes(LATER),
              };
            });
            expect(got).toEqual({
              firstOnReturn: true,
              shown: 1,
              registeredWhileFailing: true,
              carriedLater: true,
              followed: true,
            });
          },
          {
            transcripts: true,
            rows: true,
            drop: (_customType, data) => JSON.stringify(data).includes(LATER),
          }
        )
      )
    );

    test(
      "a return's pass given up while its read of the row waited changes nothing for the session the host moved to next once that read fails",
      inRow(() =>
        withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, () =>
          withToolTopics(
            "switch-abandoned-read",
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const next = `${id}_b`;
              await session.host.switchTo(next, "new");
              const read = Promise.withResolvers<void>();
              session.answerReads(id, "unknown", read.promise);
              const readsBefore = session.answeredReads(id);
              await session.host.switchTo(id, "resume");
              await session.host.switchTo(next, "resume");
              read.resolve();
              await until(
                "the given-up pass's read of the row to fail",
                rowProbe(() => session.answeredReads(id) >= readsBefore + LISTENER_CALL_ATTEMPTS)
              );
              await settle();
              session.answerReads(next, [agent(next), OWN]);
              const from = session.received.length;
              await session.host.switchTo(next);
              expect({
                carried: registrationsOf(session, next, from).some((topics) =>
                  topics.includes(OWN)
                ),
                followed: (await session.followed()).includes(OWN),
              }).toEqual({ carried: false, followed: false });
            },
            { transcripts: true, rows: true }
          )
        )
      )
    );

    test.each([
      ["continues into the session switched to, which registers them", "continues", undefined],
      ["ends at the switch, which leaves the session switched to without them", "ends", "new"],
      [
        "ends at the switch, which leaves the session switched to without them though the left session also subscribed the topic itself",
        "ends-own",
        "new",
      ],
    ] as const)("a held role's topic and plugin notice: a hold that %s", (_case, kind, reason) =>
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics(
            `switch-hold-${kind}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const next = `${id}_b`;
              await session.tool("envoy_role_set", { role: ROLE });
              await subscribeLegionNotice(id, NOTICE, session.host.context, ROLE);
              if (kind === "ends-own")
                await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
              const from = session.received.length;
              await session.host.switchTo(next, reason);
              await session.reconnect();
              const registrations = registrationsOf(session, next, from);
              const followed = await session.followed();
              const kept = kind === "continues" ? [ROLE_TOPIC, NOTICE] : [];
              expect({
                registered: registrations.length > 0,
                carrying: registrations.map((topics) =>
                  [ROLE_TOPIC, NOTICE].filter((topic) => topics.includes(topic))
                ),
                followed: [ROLE_TOPIC, NOTICE].filter((topic) => followed.includes(topic)),
              }).toEqual({
                registered: true,
                carrying: registrations.map(() => kept),
                followed: kept,
              });
            },
            { transcripts: true }
          )
        )
      )()
    );

    const followOwnTopics = async (session: ToolTopics): Promise<void> => {
      await session.tool("envoy_subscribe", { topics: [OWN, ROLE_TOPIC] });
    };
    const followRoleTopics = async (session: ToolTopics): Promise<void> => {
      const id = session.host.context.sessionManager.getSessionId();
      await session.tool("envoy_role_set", { role: ROLE });
      await subscribeLegionNotice(id, NOTICE, session.host.context, ROLE);
    };
    const registerOnReturn = async (session: ToolTopics, id: string, reclaimRole: boolean) => {
      const reclaim = reclaimRole ? session.holdClaim() : undefined;
      let returned = session.received.length;
      const back = session.host.switchTo(id, "resume");
      if (reclaim !== undefined) {
        await until(
          "the reclaim on the return",
          rowProbe(() => reclaim.arrived())
        );
        returned = session.received.length;
        reclaim.release();
      }
      await back;
      await session.reconnect();
      return registrationsOf(session, id, returned)[0] ?? [];
    };

    test.each([
      {
        name: "own-new",
        follow: followOwnTopics,
        reason: "new",
        expected: [OWN, ROLE_TOPIC],
        reclaim: false,
        dropRecord: false,
      },
      {
        name: "own-resume",
        follow: followOwnTopics,
        reason: "resume",
        expected: [OWN, ROLE_TOPIC],
        reclaim: false,
        dropRecord: false,
      },
      {
        name: "own-unrecorded",
        follow: followOwnTopics,
        reason: "new",
        expected: [OWN, ROLE_TOPIC],
        reclaim: false,
        dropRecord: true,
      },
      {
        name: "fork",
        follow: followRoleTopics,
        reason: undefined,
        expected: [ROLE_TOPIC, NOTICE],
        reclaim: false,
        dropRecord: false,
      },
      {
        name: "role-new",
        follow: followRoleTopics,
        reason: "new",
        expected: [ROLE_TOPIC],
        reclaim: true,
        dropRecord: false,
      },
    ] as const)(
      "a session the host returns to registers and follows each topic it followed before it was left: %p",
      (row) =>
        inRow(() =>
          withRoleTopic(() =>
            withToolTopics(
              `switch-returns-${row.name}`,
              async (session) => {
                const id = session.host.context.sessionManager.getSessionId();
                await row.follow(session);
                await session.host.switchTo(`${id}_b`, row.reason);
                await session.tool("envoy_subscribe", { topics: [OTHER] });
                const carried = await registerOnReturn(session, id, row.reclaim);
                const followed = await session.followed();
                expect({
                  carried: row.expected.filter((topic) => carried.includes(topic)),
                  followed: row.expected.filter((topic) => followed.includes(topic)),
                }).toEqual({ carried: row.expected, followed: row.expected });
              },
              {
                transcripts: true,
                rows: true,
                ...(row.dropRecord && {
                  drop: (customType: string) => customType === REPLAY_STATE_ENTRY,
                }),
              }
            )
          )
        )()
    );

    test.each([
      { label: "named unsubscribe", cancel: { topics: [ROLE_TOPIC] }, kept: false },
      { label: "omitted-topic unsubscribe", cancel: {}, kept: false },
      { label: "no cancellation", cancel: undefined, kept: true },
    ])("a failed role-topic claim cannot regain cancelled ownership: %p", (row) =>
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics(
            `switch-pending-claim-${row.label.replaceAll(" ", "-")}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              await session.tool("envoy_role_set", { role: ROLE });
              const acceptAgain = session.answerAll(ROLE_TOPIC, "unavailable");
              const claimed = await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
              expect(typeof claimed.details.registrationError).toBe("string");
              acceptAgain();
              if (row.cancel !== undefined) {
                await session.tool("envoy_unsubscribe", row.cancel);
              }
              await session.reconnect();
              await session.tool("envoy_role_set", { role: "legion-reviewer" });
              const from = session.received.length;
              await session.reconnect();
              expect({
                carried: registrationsOf(session, id, from).some((topics) =>
                  topics.includes(ROLE_TOPIC)
                ),
                followed: (await session.followed()).includes(ROLE_TOPIC),
                shown: await session.frame(ROLE_TOPIC, `cancelled-claim-${row.kept}`),
              }).toEqual({
                carried: row.kept,
                followed: row.kept,
                shown: row.kept ? 1 : 0,
              });
            },
            { transcripts: true, rows: true }
          )
        )
      )()
    );

    test.each([
      { label: "named unsubscribe", cancel: { topics: [ROLE_TOPIC] }, kept: false },
      { label: "omitted-topic unsubscribe", cancel: {}, kept: false },
      { label: "no cancellation", cancel: undefined, kept: true },
    ])(
      "a role-topic claim cancelled while its registration waits stays cancelled when that registration is accepted: %p",
      (row) =>
        inRow(() =>
          withRoleTopic(() =>
            withToolTopics(
              `switch-held-claim-${row.label.replaceAll(" ", "-")}`,
              async (session) => {
                const id = session.host.context.sessionManager.getSessionId();
                await session.tool("envoy_role_set", { role: ROLE });
                const held = session.hold(ROLE_TOPIC);
                const claiming = session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                await until(
                  "the tool's registration at the listener",
                  rowProbe(() => held.at() >= 0)
                );
                if (row.cancel !== undefined) {
                  await session.tool("envoy_unsubscribe", row.cancel);
                }
                held.release();
                const claimed = await claiming;
                expect(claimed.details.already).toEqual([ROLE_TOPIC]);
                await session.tool("envoy_role_set", { role: "legion-reviewer" });
                const from = session.received.length;
                await session.reconnect();
                expect({
                  carried: registrationsOf(session, id, from).some((topics) =>
                    topics.includes(ROLE_TOPIC)
                  ),
                  followed: (await session.followed()).includes(ROLE_TOPIC),
                  shown: await session.frame(ROLE_TOPIC, `held-claim-${row.kept}`),
                }).toEqual({
                  carried: row.kept,
                  followed: row.kept,
                  shown: row.kept ? 1 : 0,
                });
              },
              { transcripts: true, rows: true }
            )
          )
        )()
    );

    describe("a switch while a pass waits, and the role a switch keeps or ends", () => {
      const REVIEWER = "legion-reviewer";
      const REVIEWS = "notifications.slack.*.C0REVIEWS.message";
      const CHILD = "notifications.team.child";
      const BOTH_ROLES = { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [ROLE_TOPIC, REVIEWS] };
      const custom = (customType: string, data: unknown) => ({ type: "custom", customType, data });
      const roleRecord = (role: string) => custom("envoy-role-claim", { role });
      const clockRecords = (id: string) => [
        roleRecord(ROLE),
        custom(CONSUMER_STATE_ENTRY, { session_id: id, follows: { [ROLE_TOPIC]: Date.now() } }),
      ];
      const switchAndOpen = async (session: ToolTopics, to: string, reason?: "new" | "resume") => {
        const switched = session.host.switchTo(to, reason);
        await until(
          `the relay subject of ${to}`,
          rowProbe(() => natsState.controls.get(deliverSubject(to))?.active() === true)
        );
        return { switched };
      };
      const moveAndBeat = async (session: ToolTopics, to: string) => {
        session.host.moveTo(to);
        const endsAt = session.host.timeline.now + SESSION_HEARTBEAT_MS;
        await session.host.run(() => endsAt);
      };
      const parkClaim = async (session: ToolTopics, role: string) => {
        const claim = session.holdClaim();
        const claiming = session.tool("envoy_role_set", { role });
        await until(
          "the parked claim",
          rowProbe(() => claim.arrived())
        );
        return { release: claim.release, claiming };
      };
      const unsubscribedFrom = (session: ToolTopics, id: string) =>
        session.unsubscribes
          .filter(({ sessionID }) => sessionID === id)
          .flatMap(({ topics }) => topics);
      const followByChild = async (id: string, topic: string) => {
        const relay = resolveSubagentTopicRelay(`/tmp/${id}/Scout.jsonl`, "ses_child");
        if (relay === undefined) throw new Error("the parent has no child topic relay");
        const target: SubagentTopicTarget = {
          topics: new Map(),
          open: () => true,
          deliver: () => undefined,
        };
        await relay.subscribe(target, [topic]);
      };

      test.each([
        { operation: "unsubscribe", own: true, released: true, keptForCaller: false },
        { operation: "subscribe", own: false, released: true, keptForCaller: true },
      ] as const)(
        "a tool call after a silent move does not change the left session's role opening: %p",
        (row) =>
          inRow(() => {
            const id = `ses_scoped_opening_${row.operation}`;
            const next = `${id}_c`;
            return withRoleTopic(() =>
              withToolTopics(
                `scoped-opening-${row.operation}`,
                async (session) => {
                  if (row.own) {
                    await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                  }
                  const claim = await parkClaim(session, ROLE);
                  session.host.moveTo(next);
                  claim.release();
                  await claim.claiming;
                  const from = session.unsubscribes.length;
                  const answered = await session.tool(`envoy_${row.operation}`, {
                    topics: [ROLE_TOPIC],
                  });
                  await session.host.switchTo(next, "new");
                  await settle();
                  expect({
                    keptByOtherOpening: answered.details.kept ?? [],
                    releasedFromLeft: session.unsubscribes
                      .slice(from)
                      .some(
                        ({ sessionID, topics }) => sessionID === id && topics.includes(ROLE_TOPIC)
                      ),
                    followedByCaller: (await session.followed()).includes(ROLE_TOPIC),
                  }).toEqual({
                    keptByOtherOpening: [],
                    releasedFromLeft: row.released,
                    followedByCaller: row.keptForCaller,
                  });
                },
                { transcripts: true, rows: true, claims: "grant" }
              )
            );
          })()
      );

      test(
        "a return made while a claim waits follows the returned session's own topic before its pass can run",
        inRow(() => {
          const id = "ses_switch_claim_return";
          return withRoleTopic(() =>
            withToolTopics(
              "switch-claim-return",
              async (session) => {
                const claim = await parkClaim(session, ROLE);
                const { switched: left } = await switchAndOpen(session, `${id}_b`, "new");
                const back = session.host.switchTo(id, "resume");
                await settle();
                const followed = await session.followed();
                claim.release();
                await Promise.all([left, back, claim.claiming]);
                expect(followed.includes(OWN)).toBe(true);
              },
              {
                transcripts: true,
                rows: true,
                records: { [id]: [custom(REPLAY_STATE_ENTRY, { topics: [agent(id), OWN] })] },
              }
            )
          );
        })
      );

      test(
        "a session the host comes back to while a claim waits keeps its own agent subject followed before its pass can run",
        inRow(() => {
          const id = "ses_switch_claim_agent";
          const next = `${id}_b`;
          return withRoleTopic(() =>
            withToolTopics(
              "switch-claim-agent",
              async (session) => {
                const claim = await parkClaim(session, ROLE);
                const { switched: left } = await switchAndOpen(session, next, "new");
                const away = session.host.switchTo(id, "resume");
                await settle();
                const back = session.host.switchTo(next, "new");
                await settle();
                const followed = await session.followed();
                claim.release();
                await Promise.all([left, away, back, claim.claiming]);
                expect(followed.includes(agent(next))).toBe(true);
              },
              { transcripts: true, rows: true }
            )
          );
        })
      );

      test(
        "a subscribe made after a move no session event announced, before that move's pass runs, is followed and registered by the session moved to",
        inRow(() => {
          const id = "ses_switch_moved_subscribe";
          return withRoleTopic(() =>
            withToolTopics(
              "switch-moved-subscribe",
              async (session) => {
                const claim = await parkClaim(session, ROLE);
                const { switched: left } = await switchAndOpen(session, `${id}_b`, "resume");
                await moveAndBeat(session, id);
                const subscribed = await session.tool("envoy_subscribe", { topics: [OWN] });
                const from = session.received.length;
                claim.release();
                await Promise.all([left, claim.claiming]);
                await until(
                  "a registration of the session moved to",
                  rowProbe(() => registrationsOf(session, id, from).length > 0)
                );
                expect({
                  added: subscribed.details.added,
                  carried: registrationsOf(session, id, from).at(-1)?.includes(OWN),
                  followed: (await session.followed()).includes(OWN),
                }).toEqual({ added: [OWN], carried: true, followed: true });
              },
              { transcripts: true, rows: true }
            )
          );
        })
      );

      test(
        "a return whose read of the role's holder fails keeps the unheld opening the session's last visit left standing",
        inRow(() => {
          const id = "ses_switch_own_opening";
          return withRoleTopic(() =>
            withToolTopics(
              "switch-own-opening",
              async (session) => {
                const opened = (await session.followed()).includes(ROLE_TOPIC);
                const read = Promise.withResolvers<void>();
                session.answerReads(`${id}_b`, "row", read.promise);
                session.answerHolders("unknown");
                const { switched: left } = await switchAndOpen(session, `${id}_b`, "new");
                const from = session.received.length;
                const back = session.host.switchTo(id, "resume");
                read.resolve();
                await Promise.all([left, back]);
                const onReturn = registrationsOf(session, id, from);
                expect({
                  opened,
                  registered: onReturn.length > 0,
                  carried: onReturn.every((topics) => topics.includes(ROLE_TOPIC)),
                  unsubscribed: unsubscribedFrom(session, id),
                  followed: (await session.followed()).includes(ROLE_TOPIC),
                }).toEqual({
                  opened: true,
                  registered: true,
                  carried: true,
                  unsubscribed: [],
                  followed: true,
                });
              },
              {
                transcripts: true,
                rows: true,
                claims: "409self",
                records: { [id]: [roleRecord(ROLE)] },
                drop: (customType) => customType === CONSUMER_STATE_ENTRY,
              }
            )
          );
        })
      );

      test.each([
        { label: "present", rowPresent: true, differentHolder: false, kept: true },
        { label: "absent", rowPresent: false, differentHolder: false, kept: false },
        { label: "different-holder", rowPresent: true, differentHolder: true, kept: false },
      ])(
        "a return preserves only its prior role opening's known row subjects when the holder read is unknown: %p",
        (row) =>
          inRow(() => {
            const query = `switch-return-role-row-${row.label}`;
            const id = `ses_${query.replaceAll("-", "_")}`;
            const next = `${id}_b`;
            return withRoleTopic(
              () =>
                withToolTopics(
                  query,
                  async (session) => {
                    expect({
                      opened: (await session.followed()).includes(ROLE_TOPIC),
                      own: session.remembered().includes(ROLE_TOPIC),
                    }).toEqual({ opened: true, own: false });
                    await session.host.switchTo(next, "resume");
                    expect(
                      [ROLE_TOPIC, REVIEWS].filter((topic) =>
                        session.received
                          .filter(({ sessionID }) => sessionID === next)
                          .some(({ topics }) => topics.includes(topic))
                      )
                    ).toEqual([ROLE_TOPIC, REVIEWS]);
                    session.answerReads(id, row.rowPresent ? "row" : [agent(id)]);
                    session.answerHolders(
                      row.differentHolder
                        ? { [ROLE]: "ses_other_holder", [REVIEWER]: next }
                        : "unknown"
                    );
                    const from = session.received.length;
                    await session.host.switchTo(id, "resume");
                    const followed = await session.followed();
                    expect({
                      carried: registrationsOf(session, id, from)[0]?.includes(ROLE_TOPIC),
                      followed: followed.includes(ROLE_TOPIC),
                      foreign: followed.includes(REVIEWS),
                      foreignOnWire: registrationsOf(session, id, from).some((topics) =>
                        topics.includes(REVIEWS)
                      ),
                      own: session.remembered().includes(ROLE_TOPIC),
                      shown: await session.frame(ROLE_TOPIC, `return-role-row-${row.label}`),
                      foreignShown: await session.frame(REVIEWS, `return-foreign-${row.label}`),
                    }).toEqual({
                      carried: row.kept,
                      followed: row.kept,
                      foreign: false,
                      foreignOnWire: false,
                      own: false,
                      shown: row.kept ? 1 : 0,
                      foreignShown: 0,
                    });
                    if (row.kept) {
                      const changed = await parkClaim(session, "legion-worker");
                      changed.release();
                      await changed.claiming;
                      await session.reconnect();
                      expect({
                        followed: (await session.followed()).includes(ROLE_TOPIC),
                        shown: await session.frame(ROLE_TOPIC, "return-role-ended"),
                      }).toEqual({ followed: false, shown: 0 });
                    }
                  },
                  {
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    records: { [id]: clockRecords(id), [next]: [roleRecord(REVIEWER)] },
                  }
                ),
              BOTH_ROLES
            );
          })()
      );

      for (const row of [
        {
          name: "named cancellation",
          cancel: "named",
          independent: false,
          complete: true,
          other: false,
          kept: true,
        },
        {
          name: "omitted cancellation",
          cancel: "omitted",
          independent: false,
          complete: true,
          other: false,
          kept: true,
        },
        {
          name: "no cancellation control",
          cancel: "none",
          independent: false,
          complete: true,
          other: false,
          kept: true,
        },
        {
          name: "incomplete row control",
          cancel: "named",
          independent: false,
          complete: false,
          other: false,
          kept: false,
        },
        {
          name: "known other holder control",
          cancel: "named",
          independent: false,
          complete: true,
          other: true,
          kept: false,
        },
        {
          name: "named cancellation of independent right",
          cancel: "named",
          independent: true,
          complete: true,
          other: false,
          kept: true,
        },
        {
          name: "omitted cancellation of independent right",
          cancel: "omitted",
          independent: true,
          complete: true,
          other: false,
          kept: true,
        },
      ] as const) {
        test(
          `a kept saved opening survives independent cancellation: ${row.name}`,
          inRow(() => {
            const query = `saved-opening-cancellation-${row.cancel}-${row.independent}-${row.complete}-${row.other}`;
            const a = `ses_${query.replaceAll("-", "_")}`;
            const b = `${a}_b`;
            const roleLane = `notifications.role.${ROLE}`;
            return withRoleTopic(
              () =>
                withToolTopics(
                  query,
                  (session) =>
                    withTopicWire(session, async (calls) => {
                      await session.host.switchTo(a, "resume");
                      const refusal = calls.find(
                        (call) =>
                          call.path === "/v1/roles/set" &&
                          call.body.session_id === a &&
                          call.body.soft === true &&
                          call.status === 409
                      );
                      expect(refusal?.answer).toMatchObject({ role: ROLE, holder: a });
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      expect(recordedTopics(session)).not.toContain(REVIEWS);
                      expect(await session.followed()).toEqual(
                        expect.arrayContaining([ROLE_TOPIC, REVIEWS])
                      );
                      if (row.independent) {
                        const accepted = await session.tool("envoy_subscribe", {
                          topics: [ROLE_TOPIC],
                        });
                        expect(accepted.details.already).toEqual([ROLE_TOPIC]);
                        expect(accepted.details.registrationError).toBeUndefined();
                        expect(recordedTopics(session)).toContain(ROLE_TOPIC);
                      }
                      const read = Promise.withResolvers<void>();
                      session.answerReads(b, "row", read.promise);
                      const beforeB = session.answeredReads(b);
                      const pending: Promise<unknown>[] = [];
                      let releaseFirst: (() => void) | undefined;
                      try {
                        pending.push(session.host.switchTo(b, "new"));
                        await until(
                          "B's open relay and unanswered interest read",
                          rowProbe(
                            () =>
                              natsState.controls.get(deliverSubject(b))?.active() === true &&
                              calls.some(
                                (call) =>
                                  call.path === `/v1/interests/${b}` && call.status === undefined
                              )
                          )
                        );
                        expect(session.answeredReads(b)).toBe(beforeB);
                        expect(registrationsOf(session, b, 0)).toEqual([]);
                        session.host.moveTo(a);
                        expect(natsState.controls.get(deliverSubject(b))?.active()).toBe(true);
                        if (row.cancel !== "none") {
                          const cancelled = await session.tool(
                            "envoy_unsubscribe",
                            row.cancel === "omitted" ? {} : { topics: [ROLE_TOPIC] }
                          );
                          expect(cancelled.details.removed).toEqual([]);
                          expect(cancelled.details.kept).toEqual(
                            row.cancel === "omitted" ? [ROLE_TOPIC, REVIEWS] : [ROLE_TOPIC]
                          );
                          expect(cancelled.details.registrationError).toBeUndefined();
                        }
                        expect(session.answeredReads(b)).toBe(beforeB);
                        expect(registrationsOf(session, b, 0)).toEqual([]);
                        const known = row.complete
                          ? [agent(a), ROLE_TOPIC, REVIEWS]
                          : [agent(a), REVIEWS];
                        session.answerReads(a, known);
                        session.answerHolders(row.other ? { [ROLE]: `${a}_other` } : "unknown");
                        const from = session.received.length;
                        const callFrom = calls.length;
                        const first = session.hold(agent(a));
                        releaseFirst = first.release;
                        pending.push(session.host.switchTo(a, "resume"));
                        await until(
                          "A's return to close B's relay before B answers",
                          rowProbe(
                            () => natsState.controls.get(deliverSubject(b))?.active() !== true
                          )
                        );
                        expect(session.answeredReads(b)).toBe(beforeB);
                        read.resolve();
                        await until(
                          "A's first return registration before acceptance",
                          rowProbe(() => first.at() >= 0)
                        );
                        const returnedCalls = calls.slice(callFrom);
                        expect(
                          returnedCalls.find(
                            (call) => call.path === `/v1/interests/${a}` && call.status === 200
                          )?.answer
                        ).toMatchObject({ session_id: a, topics: known });
                        expect(
                          returnedCalls.some(
                            (call) =>
                              call.path === `/v1/roles/${ROLE}` &&
                              call.status === (row.other ? 200 : 503)
                          )
                        ).toBe(true);
                        expect(returnedCalls.some((call) => call.path === "/v1/roles/set")).toBe(
                          false
                        );
                        const firstWire = registrationsOf(session, a, from)[0];
                        const firstLive = await session.followed();
                        const atFirst = {
                          wireT: firstWire?.includes(ROLE_TOPIC),
                          wireV: firstWire?.includes(REVIEWS),
                          roleLane: firstWire?.includes(roleLane),
                          liveT: firstLive.includes(ROLE_TOPIC),
                          liveV: firstLive.includes(REVIEWS),
                        };
                        first.release();
                        await Promise.all(pending);
                        await session.reconnect();
                        const wire = registrationsOf(session, a, from);
                        expect(wire.length).toBeGreaterThan(1);
                        expect(
                          wire.every((topics) => topics.includes(ROLE_TOPIC) === row.kept)
                        ).toBe(true);
                        expect(wire.every((topics) => topics.includes(REVIEWS) === row.kept)).toBe(
                          true
                        );
                        expect(wire.some((topics) => topics.includes(roleLane))).toBe(false);
                        expect({
                          atFirst,
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                          ownV: recordedTopics(session).includes(REVIEWS),
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          liveV: (await session.followed()).includes(REVIEWS),
                          frameT: await session.frame(ROLE_TOPIC, `${query}-T`),
                          frameV: await session.frame(REVIEWS, `${query}-V`),
                        }).toEqual({
                          atFirst: {
                            wireT: row.kept,
                            wireV: row.kept,
                            roleLane: false,
                            liveT: row.kept,
                            liveV: row.kept,
                          },
                          ownT: false,
                          ownV: false,
                          liveT: row.kept,
                          liveV: row.kept,
                          frameT: row.kept ? 1 : 0,
                          frameV: row.kept ? 1 : 0,
                        });
                        const changed = await parkClaim(session, "legion-worker");
                        changed.release();
                        await changed.claiming;
                        const endedFrom = session.received.length;
                        await session.reconnect();
                        expect({
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          liveV: (await session.followed()).includes(REVIEWS),
                          wireT: registrationsOf(session, a, endedFrom).some((topics) =>
                            topics.includes(ROLE_TOPIC)
                          ),
                          wireV: registrationsOf(session, a, endedFrom).some((topics) =>
                            topics.includes(REVIEWS)
                          ),
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                          frameT: await session.frame(ROLE_TOPIC, `${query}-ended`),
                        }).toEqual({
                          liveT: false,
                          liveV: false,
                          wireT: false,
                          wireV: false,
                          ownT: false,
                          frameT: 0,
                        });
                      } finally {
                        read.resolve();
                        releaseFirst?.();
                        await Promise.allSettled(pending);
                      }
                    }),
                  {
                    firstID: a,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    records: { [a]: [roleRecord(ROLE)] },
                    drop: (customType) => customType === CONSUMER_STATE_ENTRY,
                  }
                ),
              { [ROLE]: [ROLE_TOPIC, REVIEWS] }
            );
          })
        );
      }

      test.each([
        {
          label: "missing T and unknown holder",
          complete: false,
          otherHolder: false,
          independent: false,
          continuingHold: false,
          wantT: false,
          wantV: false,
        },
        {
          label: "complete evidence control",
          complete: true,
          otherHolder: false,
          independent: false,
          continuingHold: false,
          wantT: true,
          wantV: true,
        },
        {
          label: "complete row and known other holder",
          complete: true,
          otherHolder: true,
          independent: false,
          continuingHold: false,
          wantT: false,
          wantV: false,
        },
        {
          label: "independent T but unproved V",
          complete: false,
          otherHolder: false,
          independent: true,
          continuingHold: false,
          wantT: true,
          wantV: false,
        },
        {
          label: "actual continuing hold control",
          complete: false,
          otherHolder: false,
          independent: false,
          continuingHold: true,
          wantT: true,
          wantV: true,
        },
      ])("an interrupted return proves its opening before the first registration: %p", (row) =>
        inRow(() => {
          const query = `switch-interrupted-opening-${row.label.replaceAll(" ", "-")}`;
          const a = `ses_${query.replaceAll("-", "_")}`;
          const b = `${a}_b`;
          const other = `${a}_other`;
          const roleLane = `notifications.role.${ROLE}`;
          return withRoleTopic(
            () =>
              withToolTopics(
                query,
                (session) =>
                  withTopicWire(session, async (calls) => {
                    await session.host.switchTo(a, "resume");
                    const selfRefusal = calls.find(
                      (call) =>
                        call.path === "/v1/roles/set" &&
                        call.body.session_id === a &&
                        call.body.role === ROLE &&
                        call.body.soft === true &&
                        call.status === 409
                    );
                    expect(selfRefusal?.answer).toMatchObject({ role: ROLE, holder: a });
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      liveV: (await session.followed()).includes(REVIEWS),
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      ownV: recordedTopics(session).includes(REVIEWS),
                      roleLane: registrationsOf(session, a, 0).some((topics) =>
                        topics.includes(roleLane)
                      ),
                    }).toEqual({
                      liveT: true,
                      liveV: true,
                      ownT: false,
                      ownV: false,
                      roleLane: false,
                    });
                    if (row.independent) {
                      const subscribed = await session.tool("envoy_subscribe", {
                        topics: [ROLE_TOPIC],
                      });
                      expect({
                        already: subscribed.details.already,
                        error: subscribed.details.registrationError,
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      }).toEqual({ already: [ROLE_TOPIC], error: undefined, ownT: true });
                    }
                    if (row.continuingHold) {
                      const grantedFrom = calls.length;
                      const claim = await parkClaim(session, ROLE);
                      claim.release();
                      await claim.claiming;
                      const grant = calls
                        .slice(grantedFrom)
                        .find(
                          (call) =>
                            call.path === "/v1/roles/set" &&
                            call.body.session_id === a &&
                            call.status === 200
                        );
                      expect(grant?.answer).toMatchObject({
                        session_id: a,
                        topics: [roleLane],
                      });
                      expect(
                        (await session.reconnect()).some(
                          ({ sessionID, topics }) =>
                            sessionID === a &&
                            topics.includes(ROLE_TOPIC) &&
                            topics.includes(REVIEWS) &&
                            !topics.includes(roleLane)
                        )
                      ).toBe(true);
                    }
                    expect({
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      ownV: recordedTopics(session).includes(REVIEWS),
                      roleLane: registrationsOf(session, a, 0).some((topics) =>
                        topics.includes(roleLane)
                      ),
                    }).toEqual({ ownT: row.independent, ownV: false, roleLane: false });

                    const knownTopics = row.complete
                      ? [agent(a), ROLE_TOPIC, REVIEWS]
                      : [agent(a), REVIEWS];
                    session.answerReads(a, knownTopics);
                    session.answerHolders(row.otherHolder ? { [ROLE]: other } : "unknown");
                    const read = Promise.withResolvers<void>();
                    session.answerReads(b, "row", read.promise);
                    const bReadsBefore = session.answeredReads(b);
                    const aReadsBefore = session.answeredReads(a);
                    const pending: Promise<unknown>[] = [];
                    let releaseFirst: (() => void) | undefined;
                    try {
                      pending.push(
                        session.host.switchTo(b, row.continuingHold ? undefined : "new")
                      );
                      await until(
                        "B's relay and parked row read",
                        rowProbe(
                          () =>
                            natsState.controls.get(deliverSubject(b))?.active() === true &&
                            calls.some(
                              (call) =>
                                call.path === `/v1/interests/${b}` &&
                                call.method === "GET" &&
                                call.status === undefined
                            )
                        )
                      );
                      expect({
                        bReadAnswered: session.answeredReads(b) > bReadsBefore,
                        bRegistered: registrationsOf(session, b, 0).length > 0,
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        liveV: (await session.followed()).includes(REVIEWS),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        ownV: recordedTopics(session).includes(REVIEWS),
                      }).toEqual({
                        bReadAnswered: false,
                        bRegistered: false,
                        liveT: row.continuingHold,
                        liveV: row.continuingHold,
                        ownT: false,
                        ownV: false,
                      });
                      const from = session.received.length;
                      const callFrom = calls.length;
                      const first = session.hold(agent(a));
                      releaseFirst = first.release;
                      pending.push(session.host.switchTo(a, "resume"));
                      await until(
                        "A's return to close B's relay before its read answers",
                        rowProbe(() => natsState.controls.get(deliverSubject(b))?.active() !== true)
                      );
                      expect({
                        host: session.host.context.sessionManager.getSessionId(),
                        bReadAnswered: session.answeredReads(b) > bReadsBefore,
                        aRegistered: registrationsOf(session, a, from).length > 0,
                      }).toEqual({ host: a, bReadAnswered: false, aRegistered: false });
                      read.resolve();
                      await until(
                        "A's first return registration before acceptance",
                        rowProbe(() => first.at() >= 0)
                      );
                      const returned = session.received
                        .slice(from)
                        .filter(({ sessionID }) => sessionID === a);
                      const sent = returned[0];
                      const returnCalls = calls.slice(callFrom);
                      const firstWire = returnCalls.find(
                        (call) =>
                          call.path === "/v1/interests/subscribe" && call.body.session_id === a
                      );
                      const knownRead = returnCalls.find(
                        (call) =>
                          call.path === `/v1/interests/${a}` &&
                          call.method === "GET" &&
                          call.status === 200
                      );
                      expect(knownRead?.answer).toMatchObject({
                        session_id: a,
                        topics: knownTopics,
                      });
                      expect(session.answeredReads(a)).toBeGreaterThan(aReadsBefore);
                      const holderReads = returnCalls.filter(
                        (call) => call.path === `/v1/roles/${ROLE}`
                      );
                      expect(
                        holderReads.some((call) =>
                          row.otherHolder
                            ? call.status === 200 &&
                              typeof call.answer === "object" &&
                              call.answer !== null &&
                              "holder" in call.answer &&
                              call.answer.holder === other
                            : call.status === 503
                        )
                      ).toBe(true);
                      expect({
                        owner: sent?.sessionID,
                        pending: firstWire?.status === undefined,
                        registrations: returned.length,
                        claimed: returnCalls.some((call) => call.path === "/v1/roles/set"),
                      }).toEqual({ owner: a, pending: true, registrations: 1, claimed: false });
                      const live = await session.followed();
                      const atFirst = {
                        wireT: sent?.topics.includes(ROLE_TOPIC),
                        wireV: sent?.topics.includes(REVIEWS),
                        roleLane: sent?.topics.includes(roleLane),
                        liveT: live.includes(ROLE_TOPIC),
                        liveV: live.includes(REVIEWS),
                        ownT: firstWire?.ownAtSend.includes(ROLE_TOPIC),
                        ownV: firstWire?.ownAtSend.includes(REVIEWS),
                      };
                      first.release();
                      await Promise.all(pending);
                      await settle();
                      const after = await session.followed();
                      const settled = {
                        liveT: after.includes(ROLE_TOPIC),
                        liveV: after.includes(REVIEWS),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        ownV: recordedTopics(session).includes(REVIEWS),
                        shownT: await session.frame(ROLE_TOPIC, `${query}-T`),
                        shownV: await session.frame(REVIEWS, `${query}-V`),
                      };
                      expect(atFirst).toEqual({
                        wireT: row.wantT,
                        wireV: row.wantV,
                        roleLane: false,
                        liveT: row.wantT,
                        liveV: row.wantV,
                        ownT: row.independent,
                        ownV: false,
                      });
                      expect(settled).toEqual({
                        liveT: row.wantT,
                        liveV: row.wantV,
                        ownT: row.independent,
                        ownV: false,
                        shownT: row.wantT ? 1 : 0,
                        shownV: row.wantV ? 1 : 0,
                      });
                    } finally {
                      read.resolve();
                      releaseFirst?.();
                      await Promise.allSettled(pending);
                    }
                  }),
                {
                  firstID: a,
                  transcripts: true,
                  rows: true,
                  claims: "409self",
                  records: { [a]: [roleRecord(ROLE)] },
                  drop: (customType) => customType === CONSUMER_STATE_ENTRY,
                }
              ),
            { [ROLE]: [ROLE_TOPIC, REVIEWS] }
          );
        })()
      );

      test.each([
        {
          label: "default prefix",
          saved: "_.alpha",
          wanted: "alpha",
          read: "row",
          other: false,
          kept: true,
        },
        {
          label: "bare default",
          saved: "alpha",
          wanted: "_.alpha",
          read: "row",
          other: false,
          kept: true,
        },
        {
          label: "different project",
          saved: "PRIV.alpha",
          wanted: "alpha",
          read: "row",
          other: false,
          kept: false,
        },
        {
          label: "unknown row",
          saved: "_.alpha",
          wanted: "alpha",
          read: "unknown",
          other: false,
          kept: false,
        },
        {
          label: "missing topic",
          saved: "_.alpha",
          wanted: "alpha",
          read: "missing",
          other: false,
          kept: false,
        },
        {
          label: "known other holder",
          saved: "_.alpha",
          wanted: "alpha",
          read: "row",
          other: true,
          kept: false,
        },
      ] as const)(
        "a saved opening follows listener identity after a failed tree rebind: %p",
        (row) =>
          inRow(() => {
            const query = `switch-saved-identity-${row.label.replaceAll(" ", "-")}`;
            const id = `ses_${query.replaceAll("-", "_")}`;
            const next = `${id}_b`;
            const earlierBranch = [roleRecord(row.wanted)];
            return withRoleTopic(
              () =>
                withToolTopics(
                  query,
                  async (session) => {
                    expect({
                      opened: (await session.followed()).includes(ROLE_TOPIC),
                      owned: session.remembered().includes(ROLE_TOPIC),
                    }).toEqual({ opened: true, owned: false });
                    const acceptAgain = session.answerAll(agent(id), "unavailable");
                    await session.host.treeTo(earlierBranch);
                    acceptAgain();
                    expect({
                      openedAfterFailedRebind: (await session.followed()).includes(ROLE_TOPIC),
                      ownedAfterFailedRebind: session.remembered().includes(ROLE_TOPIC),
                      failedRegistrations: session.host.sent.some(
                        ({ sessionID, accepted }) => sessionID === id && !accepted
                      ),
                    }).toEqual({
                      openedAfterFailedRebind: true,
                      ownedAfterFailedRebind: false,
                      failedRegistrations: true,
                    });
                    await session.host.switchTo(next, "resume");
                    session.answerReads(id, row.read === "missing" ? [agent(id)] : row.read);
                    session.answerHolders(
                      row.other
                        ? { alpha: "ses_other_holder", "_.alpha": "ses_other_holder" }
                        : "unknown"
                    );
                    const from = session.received.length;
                    await session.host.switchTo(id, "resume");
                    const onReturn = registrationsOf(session, id, from);
                    const returned = {
                      registered: onReturn.length > 0,
                      carriedT: onReturn[0]?.includes(ROLE_TOPIC),
                      followedT: (await session.followed()).includes(ROLE_TOPIC),
                      ownedT: session.remembered().includes(ROLE_TOPIC),
                      carriedForeign: onReturn.some((topics) => topics.includes(REVIEWS)),
                      shown: await session.frame(ROLE_TOPIC, query),
                      foreignShown: await session.frame(REVIEWS, `${query}-foreign`),
                    };
                    let afterRoleEnd: { followed: boolean; shown: number } | undefined;
                    if (row.kept) {
                      const changed = await parkClaim(session, "legion-worker");
                      changed.release();
                      await changed.claiming;
                      await session.reconnect();
                      afterRoleEnd = {
                        followed: (await session.followed()).includes(ROLE_TOPIC),
                        shown: await session.frame(ROLE_TOPIC, `${query}-ended`),
                      };
                    }
                    expect({ returned, afterRoleEnd }).toEqual({
                      returned: {
                        registered: true,
                        carriedT: row.kept,
                        followedT: row.kept,
                        ownedT: false,
                        carriedForeign: false,
                        shown: row.kept ? 1 : 0,
                        foreignShown: 0,
                      },
                      afterRoleEnd: row.kept ? { followed: false, shown: 0 } : undefined,
                    });
                  },
                  {
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    records: {
                      [id]: [
                        ...earlierBranch,
                        roleRecord("intervening-role"),
                        roleRecord(row.saved),
                        custom(CONSUMER_STATE_ENTRY, {
                          session_id: id,
                          follows: { [ROLE_TOPIC]: Date.now() },
                        }),
                      ],
                      [next]: [roleRecord(REVIEWER)],
                    },
                  }
                ),
              {
                alpha: [ROLE_TOPIC],
                "PRIV.alpha": [ROLE_TOPIC],
                [REVIEWER]: [ROLE_TOPIC, REVIEWS],
              }
            );
          })()
      );

      test(
        "a hold that ends at a new switch takes its topic out of the left session's row though that session's task subagent follows it too",
        inRow(() => {
          const id = "ses_switch_hold_child";
          return withRoleTopic(() =>
            withToolTopics(
              "switch-hold-child",
              async (session) => {
                await followByChild(id, ROLE_TOPIC);
                await session.host.switchTo(`${id}_b`, "new");
                await settle();
                expect(unsubscribedFrom(session, id)).toContain(ROLE_TOPIC);
              },
              {
                transcripts: true,
                rows: true,
                claims: "grant",
                sessionFile: `/tmp/${id}.jsonl`,
                records: { [id]: [roleRecord(ROLE)] },
              }
            )
          );
        })
      );

      test(
        "a hold that continues into a fork does not register again a role topic the listener removed before the fork's pass reopens the role",
        inRow(() => {
          const id = "ses_switch_hold_removed";
          return withRoleTopic(() =>
            withToolTopics(
              "switch-hold-removed",
              async (session) => {
                const removedAt = session.received.length;
                session.removal(ROLE_TOPIC);
                await until(
                  "the registration after the removal",
                  rowProbe(() =>
                    registrationsOf(session, id, removedAt).some(
                      (topics) => !topics.includes(ROLE_TOPIC)
                    )
                  )
                );
                const from = session.received.length;
                await session.host.switchTo(`${id}_b`);
                expect(registrationsOf(session, `${id}_b`, from)[0]).toEqual([agent(`${id}_b`)]);
              },
              {
                transcripts: true,
                rows: true,
                claims: "grant",
                records: { [id]: [roleRecord(ROLE)] },
              }
            )
          );
        })
      );

      test(
        "a role claimed for a session the host left, which ends there, takes out of that session's row only the role's own topic and leaves the topic the session subscribed itself",
        inRow(() => {
          const id = "ses_switch_role_own_topic";
          const next = `${id}_b`;
          return withRoleTopic(
            () =>
              withToolTopics(
                "switch-role-own-topic",
                async (session) => {
                  await moveAndBeat(session, next);
                  await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                  const claim = await parkClaim(session, REVIEWER);
                  await moveAndBeat(session, id);
                  claim.release();
                  await claim.claiming;
                  await until(
                    "the hand-back of the role the left session claimed",
                    rowProbe(() =>
                      unsubscribedFrom(session, next).includes(`notifications.role.${REVIEWER}`)
                    )
                  );
                  await settle();
                  expect({
                    unsubscribed: unsubscribedFrom(session, next).filter((topic) =>
                      [ROLE_TOPIC, REVIEWS].includes(topic)
                    ),
                    followed: (await session.followed()).includes(ROLE_TOPIC),
                  }).toEqual({ unsubscribed: [REVIEWS], followed: true });
                },
                {
                  transcripts: true,
                  rows: true,
                  claims: "409self",
                  records: { [id]: clockRecords(id), [next]: [roleRecord(REVIEWER)] },
                }
              ),
            BOTH_ROLES
          );
        })
      );

      test(
        "a claim made in a session and answered after the host left it and came back holds the role",
        inRow(() => {
          const id = "ses_switch_claim_back";
          const next = `${id}_b`;
          return withRoleTopic(
            () =>
              withToolTopics(
                "switch-claim-back",
                async (session) => {
                  await session.host.switchTo(next);
                  const claim = await parkClaim(session, ROLE);
                  const away = session.host.switchTo(id, "resume");
                  await settle();
                  const back = session.host.switchTo(next, "resume");
                  await settle();
                  claim.release();
                  const answered = await claim.claiming;
                  await Promise.all([away, back]);
                  expect(answered.content[0]?.text.split("\n")[0]).toBe(
                    `Now holding role: ${ROLE}`
                  );
                },
                {
                  transcripts: true,
                  rows: true,
                  claims: "409self",
                  records: { [id]: clockRecords(id), [next]: [roleRecord(REVIEWER)] },
                }
              ),
            BOTH_ROLES
          );
        })
      );

      test(
        "a return whose read of its row fails leaves the row's former task subagent topic in place",
        inRow(() => {
          const id = "ses_switch_unread_child";
          return withToolTopics(
            "switch-unread-child",
            async (session) => {
              await followByChild(id, CHILD);
              await session.host.switchTo(`${id}_b`, "new");
              session.answerReads(id, "unknown");
              const from = session.unsubscribes.length;
              await session.host.switchTo(id, "resume");
              await settle();
              expect(
                session.unsubscribes
                  .slice(from)
                  .filter(({ sessionID }) => sessionID === id)
                  .flatMap(({ topics }) => topics)
              ).not.toContain(CHILD);
            },
            {
              transcripts: true,
              rows: true,
              sessionFile: `/tmp/${id}.jsonl`,
              records: {
                [id]: [
                  custom(CONSUMER_STATE_ENTRY, {
                    session_id: id,
                    follows: { [ROLE_TOPIC]: Date.now() },
                  }),
                  custom(REPLAY_STATE_ENTRY, { topics: [agent(id)], unfollowed: [ROLE_TOPIC] }),
                ],
              },
            }
          );
        })
      );

      test.each([
        ["subscribed too", true],
        ["never subscribed", false],
      ] as const)(
        "a return made while its row is read keeps, in its first registration, a topic it subscribed itself that the left session's held role also names and the left session %s",
        (_case, bSubscribes) =>
          inRow(() =>
            withRoleTopic(() =>
              withToolTopics(
                `switch-own-and-held-${bSubscribes ? "both" : "own"}`,
                async (session) => {
                  const id = session.host.context.sessionManager.getSessionId();
                  await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                  await session.host.switchTo(`${id}_b`, "new");
                  if (bSubscribes) await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                  await session.tool("envoy_role_set", { role: ROLE });
                  const released = await returnWhileRowRead(session, id);
                  try {
                    const inWait = await session.reconnect();
                    expect({
                      carried: inWait
                        .find(({ sessionID }) => sessionID === id)
                        ?.topics.includes(ROLE_TOPIC),
                      followed: (await session.followed()).includes(ROLE_TOPIC),
                    }).toEqual({ carried: true, followed: true });
                  } finally {
                    await released();
                  }
                },
                { transcripts: true, rows: true, claims: "grant" }
              )
            )
          )()
      );

      test(
        "a topic a role names, subscribed and accepted while the session's first read of its row waited, stays the session's own on a return",
        inRow(() =>
          withRoleTopic(() =>
            withToolTopics(
              "switch-opening-subscribe",
              async (session) => {
                const id = session.host.context.sessionManager.getSessionId();
                const next = `${id}_b`;
                const read = Promise.withResolvers<void>();
                session.answerReads(next, "row", read.promise);
                const { switched: left } = await switchAndOpen(session, next, "new");
                const subscribed = await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                read.resolve();
                await left;
                await session.host.switchTo(id, "resume");
                const from = session.received.length;
                await session.host.switchTo(next, "resume");
                await settle();
                expect({
                  added: subscribed.details.added,
                  unsubscribed: unsubscribedFrom(session, next),
                  carried: registrationsOf(session, next, from)[0]?.includes(ROLE_TOPIC),
                  followed: (await session.followed()).includes(ROLE_TOPIC),
                }).toEqual({
                  added: [ROLE_TOPIC],
                  unsubscribed: [],
                  carried: true,
                  followed: true,
                });
              },
              { transcripts: true, rows: true }
            )
          )
        )
      );

      test(
        "a return whose read of the role's holder fails does not follow again a role topic the listener removed before the session was left",
        inRow(() => {
          const id = "ses_switch_removed_opening";
          return withRoleTopic(() =>
            withToolTopics(
              "switch-removed-opening",
              async (session) => {
                const removedAt = session.received.length;
                session.removal(ROLE_TOPIC);
                await until(
                  "the registration after the removal",
                  rowProbe(() =>
                    registrationsOf(session, id, removedAt).some(
                      (topics) => !topics.includes(ROLE_TOPIC)
                    )
                  )
                );
                const read = Promise.withResolvers<void>();
                session.answerReads(`${id}_b`, "row", read.promise);
                session.answerHolders("unknown");
                const { switched: left } = await switchAndOpen(session, `${id}_b`, "new");
                const from = session.received.length;
                const back = session.host.switchTo(id, "resume");
                read.resolve();
                await Promise.all([left, back]);
                expect({
                  carried: registrationsOf(session, id, from).some((topics) =>
                    topics.includes(ROLE_TOPIC)
                  ),
                  followed: (await session.followed()).includes(ROLE_TOPIC),
                }).toEqual({ carried: false, followed: false });
              },
              {
                transcripts: true,
                rows: true,
                claims: "409self",
                records: { [id]: [roleRecord(ROLE)] },
                drop: (customType) => customType === CONSUMER_STATE_ENTRY,
              }
            )
          );
        })
      );

      test(
        "a subscribe made after a move no session event announced stays with the session moved to through a switch away before that move's pass runs",
        inRow(() =>
          withToolTopics(
            "switch-moved-away",
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              await session.host.switchTo(`${id}_b`, "new");
              session.host.moveTo(id);
              const subscribed = await session.tool("envoy_subscribe", { topics: [OWN] });
              await session.host.switchTo(`${id}_c`, "new");
              const from = session.received.length;
              await session.host.switchTo(id, "resume");
              expect({
                added: subscribed.details.added,
                carried: registrationsOf(session, id, from)[0]?.includes(OWN),
                followed: (await session.followed()).includes(OWN),
              }).toEqual({ added: [OWN], carried: true, followed: true });
            },
            { transcripts: true, rows: true }
          )
        )
      );

      test(
        "a subscribe and an unsubscribe made after a move no session event announced leave the topic out of the session moved to",
        inRow(() =>
          withToolTopics(
            "switch-moved-unsubscribed",
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              await session.host.switchTo(`${id}_b`, "new");
              session.host.moveTo(id);
              await session.tool("envoy_subscribe", { topics: [OWN] });
              await session.tool("envoy_unsubscribe", { topics: [OWN] });
              const from = session.received.length;
              await session.host.switchTo(id, "resume");
              expect({
                carried: registrationsOf(session, id, from).some((topics) => topics.includes(OWN)),
                followed: (await session.followed()).includes(OWN),
              }).toEqual({ carried: false, followed: false });
            },
            { transcripts: true, rows: true }
          )
        )
      );

      test(
        "a topic already followed, subscribed after a move no session event announced, is followed and registered by the session moved to once a pass applies the move",
        inRow(() =>
          withToolTopics(
            "switch-moved-already",
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const next = `${id}_b`;
              await session.tool("envoy_subscribe", { topics: [OWN] });
              session.host.moveTo(next);
              const subscribed = await session.tool("envoy_subscribe", { topics: [OWN] });
              const from = session.received.length;
              const endsAt = session.host.timeline.now + SESSION_HEARTBEAT_MS;
              await session.host.run(() => endsAt);
              expect({
                already: subscribed.details.already,
                carried: registrationsOf(session, next, from).some((topics) =>
                  topics.includes(OWN)
                ),
                followed: (await session.followed()).includes(OWN),
              }).toEqual({ already: [OWN], carried: true, followed: true });
            },
            { transcripts: true, rows: true }
          )
        )
      );

      test(
        "a hold that a 409 naming the claimant moved to the session the host is on is claimed again at the heartbeat, not read through its holder",
        inRow(() => {
          const id = "ses_switch_reclaim_hold";
          const next = `${id}_b`;
          return withRoleTopic(() =>
            withToolTopics(
              "switch-reclaim-hold",
              async (session) => {
                const claim = await parkClaim(session, ROLE);
                const away = session.host.switchTo(next, "resume");
                await settle();
                claim.release();
                await claim.claiming;
                await away;
                await settle();
                session.answerHolders("unknown");
                const from = session.host.notes.length;
                const reclaim = session.holdClaim();
                const endsAt = session.host.timeline.now + SESSION_HEARTBEAT_MS;
                const beat = session.host.run(() => endsAt);
                await until(
                  "the heartbeat's claim of the role",
                  rowProbe(() => reclaim.arrived())
                );
                reclaim.release();
                await beat;
                expect(
                  session.host.notes
                    .slice(from)
                    .filter(({ message }) => message.includes("registry heartbeat failed"))
                ).toEqual([]);
              },
              {
                transcripts: true,
                rows: true,
                claims: "409self",
                records: { [next]: [roleRecord(ROLE)] },
              }
            )
          );
        })
      );

      test(
        "the notice that the pod's session role stays with its own session reaches the session a switch opens, not the one it left",
        inRow(async () => {
          const id = "ses_switch_pod_role";
          process.env.ENVOY_SESSION_ROLE = ROLE;
          process.env.ENVOY_SESSION_ROLE_SESSION = id;
          try {
            await withToolTopics(
              "switch-pod-role",
              async (session) => {
                const told: string[] = [];
                const left = session.host.context;
                const arriving: SessionContext = {
                  ...left,
                  ui: { ...left.ui, notify: (message) => told.push(message) },
                };
                session.host.moveTo(`${id}_b`);
                await session.host.fixture.handlers.get("session_switch")?.(
                  { reason: "new" },
                  arriving
                );
                const stays = (message: string) => message.includes("stays with the pod's session");
                expect({
                  arriving: told.some(stays),
                  left: session.host.notes.some(({ message }) => stays(message)),
                }).toEqual({ arriving: true, left: false });
              },
              { transcripts: true, rows: true }
            );
          } finally {
            delete process.env.ENVOY_SESSION_ROLE;
            delete process.env.ENVOY_SESSION_ROLE_SESSION;
          }
        })
      );
    });
  });
});
