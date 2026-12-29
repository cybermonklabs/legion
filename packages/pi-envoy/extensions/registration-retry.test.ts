import { describe, expect, spyOn, test } from "bun:test";
import { AsyncLocalStorage } from "node:async_hooks";
import { LISTENER_CALL_ATTEMPTS, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import { deliverSubject, FOLLOW_CLOCK_ALLOWANCE_MS } from "@legion/envoy-client/consumer-delivery";
import * as deliveryLedger from "@legion/envoy-client/delivery-ledger";
import { subscriptionRemovedTopics } from "@legion/envoy-client/dispatch-subscribe";
import * as registrationLanes from "@legion/envoy-client/registration-lane";
import * as clientTransport from "@legion/envoy-client/transport";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import * as sessionSettingsModule from "@legion/envoy-client/session-settings";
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
import {
  onEnvoyRoleRegained,
  RoleNotHeldError,
  subscribeLegionNotice,
} from "@legion/pi-shared/role-claim-bridge";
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
  onPassClock,
  type PassClock,
  type PiFixture,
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
  pushNatsStatus,
  response,
  responseWithRegistration,
  rowFetch,
  standInFetch,
  TEST_STREAM_ID,
} from "../test/listener-stand-in";
import type { SessionContext, ToolResult } from "../test/stand-in-host";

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
    readonly refuse?: (customType: string, data: unknown) => boolean;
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
              if (options.refuse?.(customType, data) === true)
                throw new Error("the session file refused the write");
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
  readonly clients: readonly clientTransport.EnvoyClient[];
  readonly host: OutageHost;
  readonly received: readonly Registration[];
  readonly unsubscribed: readonly string[];
  readonly unsubscribes: readonly Registration[];
  readonly hold: (topic: string, answer?: () => Answer | Response) => HeldRegistration;
  readonly holdSettled: (topic: string, answer?: () => Answer | Response) => HeldRegistration;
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
  readonly seedRow: (sessionID: string, topics: readonly string[]) => void;
}

async function withToolTopics<T>(
  query: string,
  body: (session: ToolTopics) => Promise<T>,
  options: {
    readonly transcripts?: boolean;
    readonly rows?: true;
    readonly drop?: (customType: string, data: unknown) => boolean;
    readonly refuse?: (customType: string, data: unknown) => boolean;
    readonly records?: Readonly<Record<string, readonly unknown[]>>;
    readonly firstID?: string;
    readonly sessionFile?: string;
    readonly reads?: Readonly<Record<string, "unknown" | "row" | readonly string[]>>;
    readonly start?: (host: OutageHost) => Promise<unknown>;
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
    readonly afterQueue: boolean;
    wireAt: number;
    readonly released: PromiseWithResolvers<void>;
    at: number;
  }[] = [];
  const subscribingCall = new AsyncLocalStorage<{ held?: (typeof holds)[number] }>();
  const answers = new Map<string, Answer>();
  const rows = new Map<string, readonly string[]>();
  const reads = new Map<string, "unknown" | "row" | readonly string[]>(
    Object.entries(options.reads ?? {})
  );
  const readWaits = new Map<string, Promise<void>>();
  const answeredReads = new Map<string, number>();
  const clients: clientTransport.EnvoyClient[] = [];
  const realCreateClient = clientTransport.createEnvoyClient;
  const creatingClient = spyOn(clientTransport, "createEnvoyClient").mockImplementation((config) => {
    const client = realCreateClient(config);
    clients.push(client);
    const subscribe = client.subscribe;
    client.subscribe = async (input) => {
      const call: { held?: (typeof holds)[number] } = {};
      const outcome = await subscribingCall.run(call, () => subscribe(input)).then(
        (result) => ({ result }),
        (error: unknown) => ({ error })
      );
      const held = call.held;
      if (held !== undefined) {
        held.at = held.wireAt;
        await held.released.promise;
      }
      if ("error" in outcome) throw outcome.error;
      return outcome.result;
    };
    return client;
  });
  let frames = 0;
  const answerTo = async (registration: Registration): Promise<Answer | Response> => {
    const held = holds.find(
      (each) => each.wireAt === -1 && registration.topics.includes(each.topic)
    );
    if (held !== undefined) {
      held.wireAt = received.length - 1;
      if (held.afterQueue) {
        const call = subscribingCall.getStore();
        if (call === undefined) throw new Error("a held registration has no client call");
        call.held = held;
      }
      if (!held.afterQueue) {
        held.at = held.wireAt;
        await held.released.promise;
      }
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
        refuse: options.refuse,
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
        let nextTool = 0;
        await (options.start?.(host) ?? host.start());
        const tool = (name: string, parameters: Record<string, unknown>) => {
          const request = `tool:${name}:${nextTool}`;
          nextTool += 1;
          const found = host.fixture.tools.find((each) => each.name === name);
          if (found === undefined) throw new Error(`${name} was not registered`);
          return found.execute(request, parameters);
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
          clients,
          host,
          received,
          unsubscribed,
          unsubscribes,
          hold: (topic, answer = () => "accept") => {
            const held = {
              topic,
              answer,
              afterQueue: false,
              wireAt: -1,
              released: Promise.withResolvers<void>(),
              at: -1,
            };
            holds.push(held);
            return { at: () => held.at, release: () => held.released.resolve() };
          },
          holdSettled: (topic, answer = () => "accept") => {
            const held = {
              topic,
              answer,
              afterQueue: true,
              wireAt: -1,
              released: Promise.withResolvers<void>(),
              at: -1,
            };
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
          seedRow: (sessionID, topics) => {
            rows.set(sessionID, [...new Set([...(rows.get(sessionID) ?? []), ...topics])]);
          },
        });
      }
    );
  } finally {
    for (const held of holds) held.released.resolve();
    heldClaim?.released.resolve();
    creatingClient.mockRestore();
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
  test.each([false, true])(
    "an explicit role set with inbound messages %s sends a claim only when this session can receive it",
    (inbound) =>
      inRow(async () => {
        if (!inbound) delete process.env.ENVOY_NATS_URL;
        await withRoleTopic(() =>
          withToolTopics(`explicit-role-inbound-${inbound}`, async (session) => {
            const previous = rowFetch();
            const claims: string[] = [];
            globalThis.fetch = standInFetch(async (input, init) => {
              if (new URL(input.toString()).pathname === "/v1/roles/set")
                claims.push(String(JSON.parse(String(init?.body)).role));
              return previous(input, init);
            });
            const answer = await session.tool("envoy_role_set", { role: ROLE });
            expect(claims).toEqual(inbound ? [ROLE] : []);
            expect(answer.isError === true).toBe(!inbound);
            if (inbound) {
              expect(answer.details.role).toBe(ROLE);
              expect(await session.followed()).toContain(ROLE_TOPIC);
            } else {
              expect(answer.content[0]?.text).toBe(
                "this session takes no inbound messages, so it cannot hold a role"
              );
              const end = session.host.timeline.now + SESSION_HEARTBEAT_MS * 2;
              await session.host.run(() => end);
              expect(claims).toEqual([]);
              expect(session.received).toEqual([]);
            }
          })
        );
      })(),
  );

  test.each(["claimed", "refused"] as const)(
    "a heartbeat reassert answered %s after its deadline keeps only a real late grant for shutdown",
    (answer) =>
      inRow(() =>
        withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, () => {
          const query = `heartbeat-late-reassert-${answer}`;
          const a = `ses_${query.replaceAll("-", "_")}`;
          const b = `${a}_next`;
          return withRoleTopic(() =>
            withToolTopics(
              query,
              (session) =>
                withTopicWire(session, async (calls) => {
                  expect(await session.followed()).toContain(ROLE_TOPIC);
                  session.answerHolders({});
                  const claim = session.holdClaim();
                  const previous = rowFetch();
                  let reassert: TopicWireCall | undefined;
                  globalThis.fetch = standInFetch(async (input, init) => {
                    const path = new URL(input.toString()).pathname;
                    const request =
                      typeof init?.body === "string" ? JSON.parse(init.body) : {};
                    if (
                      answer === "refused" &&
                      path === "/v1/roles/set" &&
                      request.session_id === a
                    ) {
                      await previous(input, init);
                      const refused = Response.json(
                        { error: "role held elsewhere", role: ROLE, holder: "ses_other" },
                        { status: 409 }
                      );
                      if (reassert !== undefined) {
                        reassert.status = refused.status;
                        reassert.answer = await refused.clone().json();
                      }
                      return refused;
                    }
                    return previous(input, init);
                  });
                  try {
                    await onPassClock(async (clock) => {
                      const from = calls.length;
                      const end = session.host.timeline.now + 1_000;
                      await session.host.timeline.run(() => end, settle);
                      await clock.hold("the heartbeat's actual reassert POST", claim.arrived);
                      reassert = calls
                        .slice(from)
                        .find((call) => call.path === "/v1/roles/set");
                      expect(reassert?.body).toMatchObject({
                        session_id: a,
                        role: ROLE,
                        soft: true,
                      });
                      expect(reassert?.status).toBeUndefined();
                      await clock.steppingUntil(
                        "the heartbeat pass's deadline",
                        () =>
                          session.host.notes.some(({ message }) =>
                            message.includes("reconcile pass has stalled")
                          ),
                        1_100
                      );
                      await clock.run(
                        "the new session ending the old hold",
                        session.host.switchTo(b, "new")
                      );
                      const roleLane = `notifications.role.${ROLE}`;
                      const isOldRoleHandBack = (call: TopicWireCall): boolean =>
                        call.path === "/v1/interests/unsubscribe" &&
                        call.body.session_id === a &&
                        Array.isArray(call.body.topics) &&
                        call.body.topics.includes(roleLane);
                      expect(calls.filter(isOldRoleHandBack)).toHaveLength(1);
                      expect(reassert?.status).toBeUndefined();
                      const afterEnd = calls.length;
                      claim.release();
                      await clock.hold("the expired reassert's actual listener answer", () =>
                        reassert?.status !== undefined
                      );
                      await clock.run(
                        "the late reassert's public no-hold check",
                        expect(
                          subscribeLegionNotice(
                            b,
                            "notifications.legion.ACME.controller",
                            session.host.context,
                            ROLE
                          )
                        ).rejects.toBeInstanceOf(RoleNotHeldError)
                      );
                      expect(await session.followed()).not.toContain(ROLE_TOPIC);
                      expect(
                        calls
                          .slice(afterEnd)
                          .filter((call) => call.path === "/v1/roles/set")
                      ).toEqual([]);
                      const stopFrom = calls.length;
                      await clock.run(
                        "shutdown accounting for the expired reassert",
                        Promise.resolve(
                          session.host.fixture.handlers.get("session_shutdown")?.(
                            {},
                            session.host.context
                          )
                        )
                      );
                      const stopHandBacks = calls.slice(stopFrom).filter(isOldRoleHandBack);
                      expect(stopHandBacks).toHaveLength(answer === "claimed" ? 1 : 0);
                      if (answer === "claimed")
                        expect(stopHandBacks[0]?.body.client_instance_id).toBe(
                          reassert?.body.client_instance_id
                        );
                    });
                  } finally {
                    claim.release();
                    globalThis.fetch = previous;
                  }
                }),
              {
                firstID: a,
                transcripts: true,
                rows: true,
                claims: "grant",
                records: {
                  [a]: [{ type: "custom", customType: "envoy-role-claim", data: { role: ROLE } }],
                },
              }
            )
          );
        })
      )(),
  );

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
          const unsubscribing = session.tool("envoy_unsubscribe", { topics: [FIRST] });
          await until(
            "the unsubscribe's local cancellation before the queued listener removal",
            rowProbe(async () => !(await session.followed()).includes(FIRST))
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
                "the bound A row's local unsubscribe before registration acceptance",
                rowProbe(async () => !(await session.followed()).includes(LATER))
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
                  "the named private unsubscribe's local cancellation before acceptance",
                  rowProbe(async () => !(await session.followed()).includes(p))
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
                    "C's local unsubscribe before A's parked acceptance",
                    rowProbe(async () => !(await session.followed()).includes(LATER))
                  );
                  order.push("C-unsubscribe-local");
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
                      ? ["C-unsubscribe-local"]
                      : ["C-unsubscribe-local", "removal-processed"]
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
                      ? ["C-unsubscribe-local", "A-acceptance"]
                      : ["C-unsubscribe-local", "removal-processed", "A-acceptance"]
                  );
                  const acceptance = calls.find(
                    (call) =>
                      call.path === "/v1/interests/subscribe" &&
                      call.body.session_id === a &&
                      Array.isArray(call.body.topics) &&
                      call.body.topics.includes(LATER) &&
                      call.status === 200
                  );
                  const cRemoval = calls.find(
                    (call) =>
                      call.path === "/v1/interests/unsubscribe" &&
                      call.body.session_id === a &&
                      Array.isArray(call.body.topics) &&
                      call.body.topics.includes(LATER)
                  );
                  expect(cRemoval).toMatchObject({ hostAtSend: a, status: 200 });
                  expect(acceptance?.answeredAt).toBeLessThan(cRemoval?.sentAt ?? 0);
                  expect(
                    session.received
                      .slice(held.at() + 1)
                      .some(({ sessionID, topics }) => sessionID === a && !topics.includes(LATER))
                  ).toBe(true);
                  expect({
                    liveU: (await session.followed()).includes(LATER),
                    rowU: session.row(a).includes(LATER),
                  }).toEqual({ liveU: false, rowU: false });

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
                      "C's local cancellation before its serialized listener removal",
                      rowProbe(async () => !(await session.followed()).includes(LATER))
                    );
                    expect(queued).toEqual([]);
                    expect(releases).toEqual([]);
                    expect(session.unsubscribes).toEqual([]);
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
                      rowU: true,
                    });
                    const beforeRemoval = [
                      "A-subscribe-and-ledger-flush-completed",
                      "A-reconnect-parked",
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
                      expect(session.row(a).includes(v)).toBe(true);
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
                    expect(session.unsubscribes).toEqual([{ sessionID: a, topics: removedTopics }]);
                    const removalWire = calls.find(
                      (call) => call.path === "/v1/interests/unsubscribe"
                    );
                    expect(removalWire).toMatchObject({
                      method: "POST",
                      status: 200,
                      body: { session_id: a, topics: removedTopics },
                    });
                    const parkedWire = calls.find(
                      (call) =>
                        call.path === "/v1/interests/subscribe" &&
                        call.body.session_id === a &&
                        Array.isArray(call.body.topics) &&
                        call.body.topics.includes(LATER) &&
                        call.sentAt < (removalWire?.sentAt ?? 0)
                    );
                    expect(parkedWire?.answeredAt).toBeLessThan(removalWire?.sentAt ?? 0);
                    if (v !== undefined) expect(session.row(a).includes(v)).toBe(liveV);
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
      releaseBlocked?: () => void,
      start?: { readonly owner: string; readonly run: () => Promise<unknown> }
    ): Promise<void> => {
      const a = start?.owner ?? session.host.context.sessionManager.getSessionId();
      const applied = Promise.withResolvers<void>();
      const answered = Promise.withResolvers<void>();
      let paused = false;
      const restorables = session.clients.map((client) => {
        const unsubscribe = client.unsubscribe;
        return spyOn(client, "unsubscribe").mockImplementation(async (input) => {
          await unsubscribe(input);
          if (paused || input.sessionID !== a || !input.topics.includes(topic)) return;
          paused = true;
          applied.resolve();
          await answered.promise;
        });
      });
      const recovering = start === undefined ? session.host.switchTo(a) : start.run();
      try {
        await settled("recovery's completed listener deletion before its continuation", applied.promise);
        expect(session.row(a)).not.toContain(topic);
        await body(async () => {
          answered.resolve();
          await recovering;
        });
      } finally {
        releaseBlocked?.();
        answered.resolve();
        await Promise.allSettled([recovering]);
        for (const restorable of restorables.reverse()) restorable.mockRestore();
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
        name: "older X applies after cancellation starts",
        late: true,
        later: false,
        ambiguous: false,
        owner: "A",
        u: false,
      },
      {
        name: "X accepted before cancellation control",
        late: false,
        later: false,
        ambiguous: false,
        owner: "A",
        u: false,
      },
      {
        name: "genuine later U acquisition control",
        late: true,
        later: true,
        ambiguous: false,
        owner: "A",
        u: true,
      },
      {
        name: "other owner cancellation control",
        late: true,
        later: false,
        ambiguous: false,
        owner: "C",
        u: true,
      },
      {
        name: "older X fails ambiguously after listener apply",
        late: true,
        later: false,
        ambiguous: true,
        owner: "A",
        u: false,
      },
    ] as const) {
      test(
        `cancellation settles after older represented registrations: ${row.name}`,
        inRow(() =>
          withToolTopics(
            `older-registration-cancellation-${row.late}-${row.later}-${row.ambiguous}-${row.owner}`,
            (session) =>
              withTopicWire(session, async (calls) => {
                const a = session.host.context.sessionManager.getSessionId();
                const b = `${a}_b`;
                const c = `${a}_c`;
                const u = LATER;
                const v = OTHER;
                const w = OWN;
                const x = NOTICE;
                const accepted = await session.tool("envoy_subscribe", { topics: [u, v, w] });
                expect(accepted.details.added).toEqual([u, v, w]);
                expect(accepted.details.registrationError).toBeUndefined();
                await session.host.switchTo(b, "new");
                const otherOwner = await session.tool("envoy_subscribe", { topics: [u, w] });
                expect(otherOwner.details.added).toEqual([u, w]);
                expect(otherOwner.details.registrationError).toBeUndefined();
                session.host.moveTo(a);
                const savedV = await session.tool("envoy_unsubscribe", { topics: [v] });
                expect(savedV.details.removed).toEqual([]);
                expect(savedV.details.registrationError).toBeUndefined();
                session.host.moveTo(b);
                session.answerReads(a, "unknown");
                await session.host.switchTo(a, "resume");
                expect(session.row(a)).toEqual(expect.arrayContaining([u, v, w]));
                expect((await session.followed()).includes(v)).toBe(false);
                expect(
                  newestReplayState(session.host.context.sessionManager.getEntries())?.unfollowed
                ).toContain(v);
                session.answerReads(a, "row");
                const recoveryFrom = calls.length;
                let settledFrom = 0;
                await withPausedRecoveryRelease(session, v, async (resume) => {
                  const captured = calls
                    .slice(recoveryFrom)
                    .find(
                      (call) =>
                        call.path === `/v1/interests/${a}` &&
                        call.status === 200 &&
                        call.answeredAt !== undefined
                    );
                  const capturedTopics =
                    typeof captured?.answer === "object" &&
                    captured.answer !== null &&
                    "topics" in captured.answer &&
                    Array.isArray(captured.answer.topics)
                      ? [...captured.answer.topics]
                      : [];
                  expect([u, v, w].every((topic) => capturedTopics.includes(topic))).toBe(true);
                  const previous = rowFetch();
                  let unanswered = 0;
                  globalThis.fetch = standInFetch(async (input, init) => {
                    const answer = await previous(input, init);
                    const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                    if (
                      row.ambiguous &&
                      unanswered < LISTENER_CALL_ATTEMPTS &&
                      answer.ok &&
                      new URL(input.toString()).pathname === "/v1/interests/subscribe" &&
                      request.session_id === a &&
                      Array.isArray(request.topics) &&
                      request.topics.includes(x)
                    ) {
                      unanswered += 1;
                      return Response.json(
                        { error: "listener response unavailable after apply" },
                        { status: 503 }
                      );
                    }
                    return answer;
                  });
                  const held = session.hold(x);
                  const pending: Promise<unknown>[] = [];
                  try {
                    const oldFrom = calls.length;
                    const askingX = session.tool("envoy_subscribe", { topics: [x] });
                    pending.push(askingX);
                    await until(
                      "the older X registration to capture U before applying",
                      rowProbe(() => held.at() >= 0)
                    );
                    expect(session.received[held.at()]?.topics).toEqual(
                      expect.arrayContaining([u, w, x])
                    );
                    expect(session.row(a)).not.toContain(x);
                    if (!row.late) {
                      held.release();
                      const answeredX = await askingX;
                      expect(answeredX.details.added).toEqual([x]);
                      expect(answeredX.details.registrationError).toBeUndefined();
                    }
                    if (row.owner === "C") session.host.moveTo(c);
                    const cancelling = session.tool("envoy_unsubscribe", { topics: [u] });
                    pending.push(cancelling);
                    await settle();
                    session.host.moveTo(a);
                    held.release();
                    const [answeredX, cancelled] = await Promise.all([askingX, cancelling]);
                    expect(answeredX.details.added).toEqual([x]);
                    if (row.ambiguous) expect(answeredX.details.registrationError).toBeDefined();
                    else expect(answeredX.details.registrationError).toBeUndefined();
                    expect(cancelled.details.removed).toEqual([u]);
                    expect(cancelled.details.registrationError).toBeUndefined();
                    expect(unanswered).toBe(row.ambiguous ? LISTENER_CALL_ATTEMPTS : 0);
                    if (row.ambiguous) {
                      expect(
                        calls
                          .slice(oldFrom)
                          .filter(
                            (call) =>
                              call.path === "/v1/interests/subscribe" &&
                              Array.isArray(call.body.topics) &&
                              call.body.topics.includes(x) &&
                              call.status === 200
                          ).length
                      ).toBeGreaterThanOrEqual(LISTENER_CALL_ATTEMPTS);
                    }
                    if (row.later) {
                      const later = await session.tool("envoy_subscribe", { topics: [u] });
                      expect(later.details.added).toEqual([u]);
                      expect(later.details.registrationError).toBeUndefined();
                    }
                    settledFrom = session.received.length;
                    await resume();
                  } finally {
                    held.release();
                    await Promise.allSettled(pending);
                    globalThis.fetch = previous;
                  }
                });
                await session.reconnect();
                const aWire = registrationsOf(session, a, settledFrom);
                expect(aWire.length).toBeGreaterThan(0);
                expect(aWire[0]?.includes(u)).toBe(row.u);
                expect(aWire.every((topics) => topics.includes(u) === row.u)).toBe(true);
                expect(
                  aWire.every(
                    (topics) => topics.includes(w) && topics.includes(x) && !topics.includes(v)
                  )
                ).toBe(true);
                expect({
                  ownU: recordedTopics(session).includes(u),
                  liveU: (await session.followed()).includes(u),
                  rowU: session.row(a).includes(u),
                  frameU: await session.frame(u, `${row.name}-A-U`),
                  ownW: recordedTopics(session).includes(w),
                  liveW: (await session.followed()).includes(w),
                  rowW: session.row(a).includes(w),
                  frameW: await session.frame(w, `${row.name}-A-W`),
                  ownX: recordedTopics(session).includes(x),
                  liveX: (await session.followed()).includes(x),
                  rowX: session.row(a).includes(x),
                  frameX: await session.frame(x, `${row.name}-A-X`),
                }).toEqual({
                  ownU: row.u,
                  liveU: row.u,
                  rowU: row.u,
                  frameU: row.u ? 1 : 0,
                  ownW: true,
                  liveW: true,
                  rowW: true,
                  frameW: 1,
                  ownX: true,
                  liveX: true,
                  rowX: true,
                  frameX: 1,
                });
                session.answerReads(b, "unknown");
                const bFrom = session.received.length;
                await session.host.switchTo(b, "resume");
                const bWire = registrationsOf(session, b, bFrom);
                expect(bWire.length).toBeGreaterThan(0);
                expect(
                  bWire.every(
                    (topics) => topics.includes(u) && topics.includes(w) && !topics.includes(x)
                  )
                ).toBe(true);
                expect({
                  ownU: recordedTopics(session).includes(u),
                  liveU: (await session.followed()).includes(u),
                  rowU: session.row(b).includes(u),
                  frameU: await session.frame(u, `${row.name}-B-U`),
                }).toEqual({ ownU: true, liveU: true, rowU: true, frameU: 1 });
                session.answerReads(a, "unknown");
                const aFrom = session.received.length;
                await session.host.switchTo(a, "resume");
                const returned = registrationsOf(session, a, aFrom);
                expect(returned.length).toBeGreaterThan(0);
                expect(returned[0]?.includes(u)).toBe(row.u);
                expect(returned.every((topics) => topics.includes(u) === row.u)).toBe(true);
                expect({
                  ownU: recordedTopics(session).includes(u),
                  liveU: (await session.followed()).includes(u),
                  rowU: session.row(a).includes(u),
                  frameU: await session.frame(u, `${row.name}-returned-U`),
                }).toEqual({ ownU: row.u, liveU: row.u, rowU: row.u, frameU: row.u ? 1 : 0 });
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
                const heldU = session.holdSettled(y, () =>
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
                      Array.isArray(call.body.topics) &&
                      call.body.topics.includes(u) &&
                      call.sentAt > (acceptedY?.sentAt ?? 0)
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
                  expect(heldWire?.status).toBe(row.refuse ? 403 : 200);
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
                      expect(heldWire?.status).toBe(row.refuse ? 403 : 200);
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

    describe("what the subscription tools answer and the ledger keeps", () => {
      test(
        "an unsubscribe of a registry-only topic reports none removed and leaves its row untouched",
        inRow(() =>
          withToolTopics(
            "unsubscribe-registry-only",
            async (session) => {
              const a = session.host.context.sessionManager.getSessionId();
              session.seedRow(a, [OWN]);
              expect(await session.followed()).not.toContain(OWN);
              const answer = await session.tool("envoy_unsubscribe", { topics: [OWN] });
              expect(answer.details.removed).toEqual([]);
              expect(answer.content[0]?.text).toBe("Unsubscribed: (none)");
              expect(session.unsubscribes).toEqual([]);
              expect(session.row(a)).toContain(OWN);
            },
            { transcripts: true, rows: true }
          )
        )
      );

      const SHORT_OWN = "team.own";
      const failingRemovals = () => {
        const previous = rowFetch();
        globalThis.fetch = standInFetch(async (input, init) => {
          if (new URL(input.toString()).pathname === "/v1/interests/unsubscribe")
            return Response.json({ error: "listener overloaded" }, { status: 503 });
          return previous(input, init);
        });
        return () => {
          globalThis.fetch = previous;
        };
      };
      const written = (session: ToolTopics) =>
        newestReplayState(session.host.context.sessionManager.getEntries());

      test(
        "a subscribe whose registration lands as the session stops answers that it did not save the subscription",
        inRow(() =>
          withToolTopics(
            "saved-subscribe-stopping",
            async (session) => {
              const a = session.host.context.sessionManager.getSessionId();
              const first = await session.tool("envoy_subscribe", { topics: [OWN] });
              expect(first.details.added).toEqual([OWN]);
              const restore = failingRemovals();
              let dropped: ToolResult;
              try {
                dropped = await session.tool("envoy_unsubscribe", { topics: [OWN] });
              } finally {
                restore();
              }
              expect(dropped.details.registrationError).toBeDefined();
              expect(written(session)?.unfollowed).toContain(OWN);
              const held = session.hold(OWN);
              const asking = session.tool("envoy_subscribe", { topics: [OWN] });
              await until(
                "the subscribe's registration at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const shutdown = session.host.fixture.handlers.get("session_shutdown");
              if (shutdown === undefined) throw new Error("the extension has no shutdown hook");
              const stopping = Promise.resolve(shutdown({}, session.host.context));
              held.release();
              const answer = await asking;
              await stopping;
              expect(session.row(a)).toContain(OWN);
              expect(written(session)?.unfollowed).toContain(OWN);
              expect(answer.content[0]?.text?.startsWith("Subscribed:")).toBe(false);
              expect(answer.details.saveError).toBeDefined();
            },
            { transcripts: true, rows: true }
          )
        )
      );

      test(
        "a subscribe whose ledger write fails answers that it did not save the subscription",
        inRow(() => {
          let refusing = false;
          return withToolTopics(
            "saved-subscribe-refused",
            async (session) => {
              const a = session.host.context.sessionManager.getSessionId();
              refusing = true;
              const answer = await session.tool("envoy_subscribe", { topics: [OWN] });
              refusing = false;
              expect(session.row(a)).toContain(OWN);
              expect(written(session)?.topics ?? []).not.toContain(OWN);
              expect(answer.content[0]?.text?.startsWith("Subscribed:")).toBe(false);
              expect(answer.details.saveError).toBeDefined();
              const again = await session.tool("envoy_subscribe", { topics: [OWN] });
              expect(written(session)?.topics).toContain(OWN);
              expect(again.details.saveError).toBeUndefined();
            },
            {
              transcripts: true,
              rows: true,
              refuse: (kind) => refusing && kind === REPLAY_STATE_ENTRY,
            }
          );
        })
      );

      test(
        "an unsubscribe whose ledger write fails answers that it did not save the unsubscribe",
        inRow(() => {
          let refusing = false;
          return withToolTopics(
            "saved-unsubscribe-refused",
            async (session) => {
              const subscribed = await session.tool("envoy_subscribe", { topics: [OWN] });
              expect(subscribed.details.saveError).toBeUndefined();
              expect(written(session)?.topics).toContain(OWN);
              refusing = true;
              const answer = await session.tool("envoy_unsubscribe", { topics: [OWN] });
              refusing = false;
              expect(written(session)?.topics).toContain(OWN);
              expect(answer.content[0]?.text?.startsWith("Unsubscribed:")).toBe(false);
              expect(answer.details.saveError).toBeDefined();
            },
            {
              transcripts: true,
              rows: true,
              refuse: (kind) => refusing && kind === REPLAY_STATE_ENTRY,
            }
          );
        })
      );

      test.each(["a replayed removal", "an unsubscribe"] as const)(
        "%s sent without the session's short-key map keeps the unfollowed mark, so the next recovery removes the short form",
        (removal) => {
          const query = `unmapped-removal-${removal.replaceAll(" ", "-")}`;
          return inRow(() =>
            withToolTopics(
              query,
              async (session) => {
                const a = session.host.context.sessionManager.getSessionId();
                const subscribed = await session.tool("envoy_subscribe", { topics: [OWN] });
                expect(subscribed.details.added).toEqual([OWN]);
                session.seedRow(a, [SHORT_OWN]);
                expect(session.row(a)).toEqual(expect.arrayContaining([OWN, SHORT_OWN]));
                if (removal === "a replayed removal") {
                  session.removal(OWN);
                  await until(
                    "the replayed removal's listener unsubscribe",
                    rowProbe(() => session.unsubscribes.some(({ topics }) => topics.includes(OWN)))
                  );
                  await settle();
                } else {
                  const answer = await session.tool("envoy_unsubscribe", { topics: [OWN] });
                  expect(answer.details.removed).toEqual([OWN]);
                }
                expect((await session.followed()).includes(OWN)).toBe(false);
                expect(session.row(a)).toContain(SHORT_OWN);
                session.answerReads(a, "row");
                await session.host.switchTo(a);
                await settle();
                expect(session.row(a)).not.toContain(SHORT_OWN);
                expect(session.row(a)).not.toContain(OWN);
                expect((await session.followed()).includes(OWN)).toBe(false);
              },
              {
                transcripts: true,
                rows: true,
                reads: { [`ses_${query.replaceAll("-", "_")}`]: "unknown" },
              }
            )
          )();
        }
      );
    });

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
      interface ParkedRoleClaim {
        readonly release: () => void;
        readonly claiming: Promise<ToolResult>;
      }

      const parkClaim = async (session: ToolTopics, role: string): Promise<ParkedRoleClaim> => {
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

      for (const row of [
        {
          name: "fresh other holder rejects T",
          invalidate: true,
          replacement: "other",
          independentT: false,
          t: false,
        },
        {
          name: "no invalidation control",
          invalidate: false,
          replacement: "other",
          independentT: false,
          t: true,
        },
        {
          name: "fresh same owner preserves T",
          invalidate: true,
          replacement: "self",
          independentT: false,
          t: true,
        },
        {
          name: "unknown replacement keeps recovery owed",
          invalidate: true,
          replacement: "unknown",
          independentT: false,
          t: false,
        },
        {
          name: "independent T survives rejected role opening",
          invalidate: true,
          replacement: "other",
          independentT: true,
          t: true,
        },
      ] as const) {
        test(
          `a replacement opening commits only after cleanup and fresh proof: ${row.name}`,
          inRow(() => {
            const query = `prepared-opening-${row.replacement}-${row.invalidate}-${row.independentT}`;
            const a = `ses_${query.replaceAll("-", "_")}`;
            const b = `${a}_b`;
            const other = `${a}_other`;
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
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      const independent = await session.tool("envoy_subscribe", { topics: [OWN] });
                      expect(independent.details.added).toEqual([OWN]);
                      expect(independent.details.registrationError).toBeUndefined();
                      if (row.independentT) {
                        const acceptedT = await session.tool("envoy_subscribe", {
                          topics: [ROLE_TOPIC],
                        });
                        expect(acceptedT.details.already).toEqual([ROLE_TOPIC]);
                        expect(acceptedT.details.registrationError).toBeUndefined();
                        expect(recordedTopics(session)).toContain(ROLE_TOPIC);
                      }
                      await session.host.switchTo(b, "new");
                      const secondRefusal = calls.find(
                        (call) =>
                          call.path === "/v1/roles/set" &&
                          call.body.session_id === b &&
                          call.body.role === REVIEWER &&
                          call.body.soft === true &&
                          call.status === 409
                      );
                      expect(secondRefusal?.answer).toMatchObject({ role: REVIEWER, holder: b });
                      expect((await session.followed()).includes(REVIEWS)).toBe(true);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                      expect(recordedTopics(session)).not.toContain(REVIEWS);
                      session.answerReads(a, "row");
                      session.answerHolders("unknown");
                      const from = session.received.length;
                      const callFrom = calls.length;
                      const pending: Promise<unknown>[] = [];
                      const first = session.hold(agent(a));
                      let invalidating: Promise<unknown> | undefined;
                      try {
                        await withPausedRecoveryRelease(
                          session,
                          REVIEWS,
                          async (resume) => {
                            const proof = calls
                              .slice(callFrom)
                              .find(
                                (call) =>
                                  call.path === `/v1/interests/${a}` &&
                                  call.status === 200 &&
                                  call.answeredAt !== undefined
                              );
                            const proofTopics =
                              typeof proof?.answer === "object" &&
                              proof.answer !== null &&
                              "topics" in proof.answer &&
                              Array.isArray(proof.answer.topics)
                                ? [...proof.answer.topics]
                                : [];
                            expect(
                              [agent(a), ROLE_TOPIC, OWN].every((topic) =>
                                proofTopics.includes(topic)
                              )
                            ).toBe(true);
                            expect(
                              calls
                                .slice(callFrom)
                                .some(
                                  (call) => call.path === `/v1/roles/${ROLE}` && call.status === 503
                                )
                            ).toBe(true);
                            expect(registrationsOf(session, a, from)).toEqual([]);
                            expect(first.at()).toBe(-1);
                            expect((await session.followed()).includes(OWN)).toBe(true);
                            if (row.invalidate) {
                              const manager = session.host.context.sessionManager;
                              const readBranch = manager.getBranch;
                              const descriptor = Object.getOwnPropertyDescriptor(
                                manager,
                                "getBranch"
                              );
                              if (readBranch === undefined || descriptor === undefined) {
                                throw new Error("the host has no branch reader");
                              }
                              let returned = false;
                              let postAwaitReads = 0;
                              Object.defineProperty(manager, "getBranch", {
                                ...descriptor,
                                value: () => {
                                  if (returned) postAwaitReads += 1;
                                  return readBranch.call(manager);
                                },
                              });
                              try {
                                invalidating = session.host.treeTo([...manager.getEntries()]);
                                pending.push(invalidating);
                                returned = true;
                                await until(
                                  "the same-ID rebind after its subagent await",
                                  rowProbe(() => postAwaitReads > 0)
                                );
                              } finally {
                                Object.defineProperty(manager, "getBranch", descriptor);
                              }
                              expect(registrationsOf(session, a, from)).toEqual([]);
                            }
                            const refreshFrom = calls.length;
                            session.answerReads(
                              a,
                              row.replacement === "unknown" ? "unknown" : "row"
                            );
                            session.answerHolders({
                              [ROLE]: row.replacement === "self" ? a : other,
                              [REVIEWER]: b,
                            });
                            const resuming = resume();
                            pending.push(resuming);
                            await until(
                              "the first registration after old-opening cleanup",
                              rowProbe(() => first.at() >= 0)
                            );
                            const refreshed = calls.slice(refreshFrom);
                            const reads = refreshed.filter(
                              (call) => call.path === `/v1/interests/${a}` && call.method === "GET"
                            );
                            if (row.invalidate) {
                              expect(reads.length).toBeGreaterThan(0);
                              expect(
                                reads.some(
                                  (call) =>
                                    call.status === (row.replacement === "unknown" ? 503 : 200)
                                )
                              ).toBe(true);
                              if (row.replacement !== "unknown") {
                                const holderRead = refreshed.find(
                                  (call) =>
                                    call.path === `/v1/roles/${ROLE}` &&
                                    call.status === 200 &&
                                    call.answeredAt !== undefined
                                );
                                expect(holderRead?.answer).toMatchObject({
                                  holder: row.replacement === "self" ? a : other,
                                });
                              }
                            } else {
                              expect(reads).toEqual([]);
                            }
                            const returnedWire = registrationsOf(session, a, from);
                            expect(returnedWire).toHaveLength(1);
                            expect(
                              calls.slice(callFrom).some((call) => call.path === "/v1/roles/set")
                            ).toBe(false);
                            const live = await session.followed();
                            const atFirst = {
                              wireT: returnedWire[0]?.includes(ROLE_TOPIC),
                              wireV: returnedWire[0]?.includes(REVIEWS),
                              wireU: returnedWire[0]?.includes(OWN),
                              liveT: live.includes(ROLE_TOPIC),
                              liveU: live.includes(OWN),
                              ownT: recordedTopics(session).includes(ROLE_TOPIC),
                              ownV: recordedTopics(session).includes(REVIEWS),
                              ownU: recordedTopics(session).includes(OWN),
                            };
                            first.release();
                            await resuming;
                            if (invalidating !== undefined) await invalidating;
                            expect(atFirst).toEqual({
                              wireT: row.t,
                              wireV: false,
                              wireU: true,
                              liveT: row.t,
                              liveU: true,
                              ownT: row.independentT,
                              ownV: false,
                              ownU: true,
                            });
                            expect(recordedTopics(session).includes(ROLE_TOPIC)).toBe(
                              row.independentT
                            );
                            expect(recordedTopics(session)).not.toContain(REVIEWS);
                            expect(await session.frame(OWN, `${query}-U`)).toBe(1);
                            if (row.replacement === "unknown") {
                              const retryFrom = calls.length;
                              const wireFrom = session.received.length;
                              session.answerReads(a, "row");
                              session.answerHolders({ [ROLE]: other, [REVIEWER]: b });
                              const firstRetry = session.hold(agent(a));
                              const retrying = session.host.switchTo(a);
                              pending.push(retrying);
                              try {
                                await until(
                                  "the next recovery registration before acceptance",
                                  rowProbe(() => firstRetry.at() >= 0)
                                );
                                const retryCalls = calls.slice(retryFrom);
                                expect(
                                  retryCalls.some(
                                    (call) =>
                                      call.path === `/v1/interests/${a}` && call.status === 200
                                  )
                                ).toBe(true);
                                const holder = retryCalls.find(
                                  (call) =>
                                    call.path === `/v1/roles/${ROLE}` &&
                                    call.status === 200 &&
                                    call.answeredAt !== undefined
                                );
                                expect(holder?.answer).toMatchObject({ holder: other });
                                expect(registrationsOf(session, a, wireFrom)[0]).not.toContain(
                                  ROLE_TOPIC
                                );
                                expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                              } finally {
                                firstRetry.release();
                                await retrying;
                              }
                            }
                          },
                          first.release,
                          { owner: a, run: () => session.host.switchTo(a, "resume") }
                        );
                      } finally {
                        first.release();
                        await Promise.allSettled(pending);
                      }
                    }),
                  {
                    firstID: `${a}_seed`,
                    sessionFile: `/tmp/${a}.jsonl`,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    records: { [a]: [roleRecord(ROLE)], [b]: [roleRecord(REVIEWER)] },
                    drop: (customType) => customType === CONSUMER_STATE_ENTRY,
                  }
                ),
              { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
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

      for (const row of [
        {
          name: "second interrupted return preserves saved proof",
          interrupted: true,
          other: false,
          kept: true,
        },
        {
          name: "single queued return control",
          interrupted: false,
          other: false,
          kept: true,
        },
        {
          name: "interrupted known other holder control",
          interrupted: true,
          other: true,
          kept: false,
        },
      ] as const) {
        test(
          `an undecided interrupted return preserves saved opening proof: ${row.name}`,
          inRow(() => {
            const query = `undecided-interrupted-return-${row.interrupted}-${row.other}`;
            const a = `ses_${query.replaceAll("-", "_")}`;
            const b = `${a}_b`;
            const c = `${a}_c`;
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
                      expect(await session.followed()).toEqual(
                        expect.arrayContaining([ROLE_TOPIC, REVIEWS])
                      );
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      expect(recordedTopics(session)).not.toContain(REVIEWS);
                      const acceptedW = await session.tool("envoy_subscribe", { topics: [OWN] });
                      expect(acceptedW.details.added).toEqual([OWN]);
                      expect(acceptedW.details.registrationError).toBeUndefined();
                      expect(recordedTopics(session)).toContain(OWN);
                      const read = Promise.withResolvers<void>();
                      session.answerReads(b, "row", read.promise);
                      const beforeB = session.answeredReads(b);
                      const pending: Promise<unknown>[] = [];
                      let releaseFirst: (() => void) | undefined;
                      try {
                        pending.push(session.host.switchTo(b, "new"));
                        await until(
                          "B's open relay and parked row read",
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
                        expect(session.answeredReads(b)).toBe(beforeB);
                        const firstReturnFrom = calls.length;
                        pending.push(session.host.switchTo(a, "resume"));
                        await until(
                          "intermediate A rebind to deregister B while B's read is parked",
                          rowProbe(() =>
                            calls
                              .slice(firstReturnFrom)
                              .some(
                                (call) =>
                                  call.method === "DELETE" && call.path === `/v1/sessions/${b}`
                              )
                          )
                        );
                        expect(session.answeredReads(b)).toBe(beforeB);
                        if (row.interrupted) {
                          const leavingFrom = calls.length;
                          pending.push(session.host.switchTo(c, "new"));
                          await until(
                            "C rebind to snapshot undecided A while B's read is parked",
                            rowProbe(() =>
                              calls
                                .slice(leavingFrom)
                                .some(
                                  (call) =>
                                    call.method === "DELETE" && call.path === `/v1/sessions/${a}`
                                )
                            )
                          );
                          expect(session.answeredReads(b)).toBe(beforeB);
                          const finalReturnFrom = calls.length;
                          pending.push(session.host.switchTo(a, "resume"));
                          await until(
                            "final A rebind before B's read answers",
                            rowProbe(() =>
                              calls
                                .slice(finalReturnFrom)
                                .some(
                                  (call) =>
                                    call.method === "DELETE" && call.path === `/v1/sessions/${c}`
                                )
                            )
                          );
                          expect(session.answeredReads(b)).toBe(beforeB);
                        }
                        const knownTopics = [agent(a), ROLE_TOPIC, REVIEWS, OWN];
                        session.answerReads(a, knownTopics);
                        session.answerHolders(row.other ? { [ROLE]: other } : "unknown");
                        const from = session.received.length;
                        const callFrom = calls.length;
                        const first = session.hold(agent(a));
                        releaseFirst = first.release;
                        expect(registrationsOf(session, a, from)).toEqual([]);
                        read.resolve();
                        await until(
                          "A's first return registration before acceptance",
                          rowProbe(() => first.at() >= 0)
                        );
                        const returnedCalls = calls.slice(callFrom);
                        const knownRead = returnedCalls.find(
                          (call) =>
                            call.path === `/v1/interests/${a}` &&
                            call.method === "GET" &&
                            call.status === 200 &&
                            call.answeredAt !== undefined
                        );
                        const readTopics =
                          typeof knownRead?.answer === "object" &&
                          knownRead.answer !== null &&
                          "topics" in knownRead.answer &&
                          Array.isArray(knownRead.answer.topics)
                            ? [...knownRead.answer.topics]
                            : [];
                        expect(knownTopics.every((topic) => readTopics.includes(topic))).toBe(true);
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
                          wireW: firstWire?.includes(OWN),
                          roleLane: firstWire?.includes(roleLane),
                          liveT: firstLive.includes(ROLE_TOPIC),
                          liveV: firstLive.includes(REVIEWS),
                          liveW: firstLive.includes(OWN),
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
                        expect(wire.every((topics) => topics.includes(OWN))).toBe(true);
                        expect(wire.some((topics) => topics.includes(roleLane))).toBe(false);
                        expect({
                          atFirst,
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                          ownV: recordedTopics(session).includes(REVIEWS),
                          ownW: recordedTopics(session).includes(OWN),
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          liveV: (await session.followed()).includes(REVIEWS),
                          liveW: (await session.followed()).includes(OWN),
                          frameT: await session.frame(ROLE_TOPIC, `${query}-T`),
                          frameV: await session.frame(REVIEWS, `${query}-V`),
                          frameW: await session.frame(OWN, `${query}-W`),
                        }).toEqual({
                          atFirst: {
                            wireT: row.kept,
                            wireV: row.kept,
                            wireW: true,
                            roleLane: false,
                            liveT: row.kept,
                            liveV: row.kept,
                            liveW: true,
                          },
                          ownT: false,
                          ownV: false,
                          ownW: true,
                          liveT: row.kept,
                          liveV: row.kept,
                          liveW: true,
                          frameT: row.kept ? 1 : 0,
                          frameV: row.kept ? 1 : 0,
                          frameW: 1,
                        });
                        if (row.kept) {
                          const changed = await parkClaim(session, "legion-worker");
                          changed.release();
                          await changed.claiming;
                          const endedFrom = session.received.length;
                          await session.reconnect();
                          expect({
                            liveT: (await session.followed()).includes(ROLE_TOPIC),
                            liveV: (await session.followed()).includes(REVIEWS),
                            liveW: (await session.followed()).includes(OWN),
                            wireT: registrationsOf(session, a, endedFrom).some((topics) =>
                              topics.includes(ROLE_TOPIC)
                            ),
                            wireV: registrationsOf(session, a, endedFrom).some((topics) =>
                              topics.includes(REVIEWS)
                            ),
                            wireW: registrationsOf(session, a, endedFrom).every((topics) =>
                              topics.includes(OWN)
                            ),
                            ownT: recordedTopics(session).includes(ROLE_TOPIC),
                            frameT: await session.frame(ROLE_TOPIC, `${query}-ended-T`),
                            frameW: await session.frame(OWN, `${query}-ended-W`),
                          }).toEqual({
                            liveT: false,
                            liveV: false,
                            liveW: true,
                            wireT: false,
                            wireV: false,
                            wireW: true,
                            ownT: false,
                            frameT: 0,
                            frameW: 1,
                          });
                        }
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

      describe("local opening lifetime", () => {
        const withOpeningPair = (
          query: string,
          body: (
            session: ToolTopics,
            a: string,
            b: string,
            calls: TopicWireCall[]
          ) => Promise<void>,
          options: {
            readonly independentT?: boolean;
            readonly held?: boolean;
            readonly listenerOnly?: boolean;
          } = {}
        ) => {
          const a = `ses_${query.replaceAll("-", "_")}`;
          const b = `${a}_b`;
          return withRoleTopic(
            () =>
              withToolTopics(
                query,
                (session) =>
                  withTopicWire(session, async (calls) => {
                    await session.host.switchTo(a, "resume");
                    expect(
                      calls.find(
                        (call) =>
                          call.path === "/v1/roles/set" &&
                          call.body.session_id === a &&
                          call.body.role === ROLE &&
                          call.body.soft === true &&
                          call.status === 409
                      )?.answer
                    ).toMatchObject({ role: ROLE, holder: a });
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      rowT: session.row(a).includes(ROLE_TOPIC),
                    }).toEqual({ liveT: true, ownT: false, rowT: true });
                    const own = await session.tool("envoy_subscribe", { topics: [OWN] });
                    expect(own.details.registrationError).toBeUndefined();
                    expect(recordedTopics(session)).toContain(OWN);
                    if (options.independentT) {
                      const independent = await session.tool("envoy_subscribe", {
                        topics: [ROLE_TOPIC],
                      });
                      expect(independent.details.already).toEqual([ROLE_TOPIC]);
                      expect(independent.details.registrationError).toBeUndefined();
                      expect(recordedTopics(session)).toContain(ROLE_TOPIC);
                    }
                    if (options.listenerOnly) {
                      const unrecorded = await rowFetch()(
                        "http://envoy.test/v1/interests/subscribe",
                        {
                          method: "POST",
                          body: JSON.stringify({ session_id: a, dir: "/tmp", topics: [LATER] }),
                        }
                      );
                      expect(unrecorded.status).toBe(200);
                      expect(session.row(a)).toContain(LATER);
                      expect(recordedTopics(session)).not.toContain(LATER);
                      expect((await session.followed()).includes(LATER)).toBe(false);
                    }
                    if (options.held) {
                      const from = calls.length;
                      const claim = await parkClaim(session, ROLE);
                      claim.release();
                      await claim.claiming;
                      expect(
                        calls.slice(from).find((call) => call.path === "/v1/roles/set")?.answer
                      ).toMatchObject({ session_id: a, topics: [`notifications.role.${ROLE}`] });
                    }
                    await session.host.switchTo(b, options.held ? undefined : "new");
                    if (!options.held) {
                      expect(
                        calls.find(
                          (call) =>
                            call.path === "/v1/roles/set" &&
                            call.body.session_id === b &&
                            call.body.role === REVIEWER &&
                            call.body.soft === true &&
                            call.status === 409
                        )?.answer
                      ).toMatchObject({ role: REVIEWER, holder: b });
                      expect({
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        liveV: (await session.followed()).includes(REVIEWS),
                        ownV: recordedTopics(session).includes(REVIEWS),
                        rowV: session.row(b).includes(REVIEWS),
                      }).toEqual({ liveT: false, liveV: true, ownV: false, rowV: true });
                    }
                    await body(session, a, b, calls);
                  }),
                {
                  firstID: `${a}_seed`,
                  sessionFile: `/tmp/${a}.jsonl`,
                  transcripts: true,
                  rows: true,
                  claims: "409self",
                  records: {
                    [a]: [roleRecord(ROLE)],
                    [b]: [roleRecord(options.held ? ROLE : REVIEWER)],
                  },
                  drop: (customType) => customType === CONSUMER_STATE_ENTRY,
                }
              ),
            { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
          );
        };

        const changeBranch = async (
          session: ToolTopics,
          branch: readonly unknown[],
          pending: Promise<unknown>[],
          waitFor = async (what: string, done: () => boolean): Promise<void> => {
            await until(what, rowProbe(done));
          }
        ): Promise<void> => {
          const manager = session.host.context.sessionManager;
          const readBranch = manager.getBranch;
          const descriptor = Object.getOwnPropertyDescriptor(manager, "getBranch");
          if (readBranch === undefined || descriptor === undefined) {
            throw new Error("the host has no branch reader");
          }
          let returned = false;
          let postAwaitRead = false;
          Object.defineProperty(manager, "getBranch", {
            ...descriptor,
            value: () => {
              if (returned) postAwaitRead = true;
              return readBranch.call(manager);
            },
          });
          try {
            pending.push(session.host.treeTo(branch));
            returned = true;
            await waitFor("the same-ID tree rebind after its subagent await", () => postAwaitRead);
          } finally {
            Object.defineProperty(manager, "getBranch", descriptor);
          }
        };

        for (const transfer of [false, true]) {
          test(
            `local opening root lifetime: actual ${transfer ? "same-role transfer" : "left-owner end"} retires addressed proof`,
            inRow(async () => {
              const query = `root-ended-proof-${transfer}`;
              const a = `ses_${query.replaceAll("-", "_")}`;
              const b = `${a}_b`;
              await withRoleTopic(
                () =>
                  withToolTopics(
                    query,
                    (session) =>
                      withTopicWire(session, async (calls) => {
                        const grant = await parkClaim(session, ROLE);
                        grant.release();
                        await grant.claiming;
                        expect(calls.find((call) => call.path === "/v1/roles/set")?.status).toBe(
                          200
                        );
                        expect(session.row(a)).toContain(ROLE_TOPIC);
                        expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                        const previous = rowFetch();
                        let failedCleanup = false;
                        globalThis.fetch = standInFetch(async (input, init) => {
                          const request =
                            typeof init?.body === "string" ? JSON.parse(init.body) : {};
                          if (
                            new URL(input.toString()).pathname === "/v1/interests/unsubscribe" &&
                            request.session_id === a &&
                            request.topics?.includes(ROLE_TOPIC)
                          ) {
                            failedCleanup = true;
                            return Response.json({ error: "unapplied cleanup" }, { status: 400 });
                          }
                          return previous(input, init);
                        });
                        const pending: Promise<unknown>[] = [];
                        let release: (() => void) | undefined;
                        try {
                          await session.host.switchTo(b, transfer ? undefined : "new");
                          if (transfer) {
                            expect(
                              calls.find(
                                (call) =>
                                  call.path === "/v1/roles/set" && call.body.session_id === b
                              )?.answer
                            ).toMatchObject({ role: ROLE, holder: b });
                            expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                            await session.host.treeTo([custom("envoy-role-claim", { role: null })]);
                          }
                          await settle();
                          expect(
                            calls.some(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                call.body.topics?.includes(`notifications.role.${ROLE}`) &&
                                call.status === 200
                            )
                          ).toBe(true);
                          if (!transfer) expect(failedCleanup).toBe(true);
                          expect(session.row(a)).toContain(ROLE_TOPIC);
                          session.answerReads(a, [agent(a), ROLE_TOPIC]);
                          session.answerHolders("unknown");
                          const from = calls.length;
                          const first = session.hold(agent(a));
                          release = first.release;
                          pending.push(session.host.switchTo(a, "resume"));
                          await until(
                            "A's return before another claim",
                            rowProbe(() => first.at() >= 0)
                          );
                          expect(
                            calls.slice(from).some((call) => call.path === "/v1/roles/set")
                          ).toBe(false);
                          expect({
                            payload: session.received[first.at()]?.topics.includes(ROLE_TOPIC),
                            live: (await session.followed()).includes(ROLE_TOPIC),
                            own: recordedTopics(session).includes(ROLE_TOPIC),
                          }).toEqual({ payload: false, live: false, own: false });
                          first.release();
                          await Promise.all(pending);
                          expect(await session.frame(ROLE_TOPIC, `${a}-ended`)).toBe(0);
                          const later = await parkClaim(session, ROLE);
                          later.release();
                          await later.claiming;
                          await session.reconnect();
                          expect(await session.frame(ROLE_TOPIC, `${a}-new-grant`)).toBe(1);
                        } finally {
                          release?.();
                          globalThis.fetch = previous;
                          await Promise.allSettled(pending);
                        }
                      }),
                    {
                      firstID: a,
                      transcripts: true,
                      rows: true,
                      claims: "409self",
                      records: {
                        [a]: [roleRecord(ROLE)],
                        [b]: [roleRecord(transfer ? ROLE : REVIEWER)],
                      },
                      drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                    }
                  ),
                { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
              );
            })
          );
        }

        test(
          "local opening root lifetime: reassert refusal retires the held owner's proof after another projection",
          inRow(async () => {
            const query = "root-reassert-owner";
            const a = "ses_root_reassert_owner";
            const b = `${a}_b`;
            await withRoleTopic(() =>
              withToolTopics(
                query,
                (session) =>
                  withTopicWire(session, async (calls) => {
                    const grant = await parkClaim(session, ROLE);
                    grant.release();
                    await grant.claiming;
                    session.answerHolders({ [ROLE]: b });
                    const previous = rowFetch();
                    let refused = false;
                    let failedCleanup = false;
                    let refuseReassert = false;
                    globalThis.fetch = standInFetch(async (input, init) => {
                      const url = new URL(input.toString());
                      const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                      if (
                        url.pathname === "/v1/interests/unsubscribe" &&
                        request.session_id === a &&
                        request.topics?.includes(ROLE_TOPIC)
                      ) {
                        failedCleanup = true;
                        return Response.json({ error: "unapplied cleanup" }, { status: 400 });
                      }
                      if (
                        refuseReassert &&
                        url.pathname === "/v1/roles/set" &&
                        request.session_id === a
                      ) {
                        refused = true;
                        return Response.json(
                          { error: "another holder", role: ROLE, holder: `${a}_other` },
                          { status: 409 }
                        );
                      }
                      return previous(input, init);
                    });
                    const acceptB = session.answerAll(agent(b), "unavailable");
                    try {
                      await session.host.switchTo(b);
                      expect(
                        calls.some(
                          (call) =>
                            call.path === "/v1/interests/subscribe" &&
                            call.body.session_id === b &&
                            call.status === 503
                        )
                      ).toBe(true);
                      expect(
                        calls.filter(
                          (call) => call.path === "/v1/roles/set" && call.body.session_id === b
                        )
                      ).toEqual([]);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                      expect(
                        calls.find(
                          (call) =>
                            call.path === `/v1/roles/${ROLE}` &&
                            call.hostAtSend === b &&
                            call.status === 200
                        )?.answer
                      ).toMatchObject({ holder: b });
                      acceptB();
                      session.answerReads(a, "unknown");
                      session.answerHolders({ [ROLE]: `${a}_other` });
                      await session.host.switchTo(a, "resume");
                      refuseReassert = true;
                      const end = session.host.timeline.now + SESSION_HEARTBEAT_MS;
                      await session.host.run(() => end);
                      await until(
                        "A's definitive heartbeat reassertion refusal",
                        rowProbe(() => refused)
                      );
                      expect(refused).toBe(true);
                      expect(failedCleanup).toBe(true);
                      expect(session.row(a)).toContain(ROLE_TOPIC);
                      refuseReassert = false;
                      await session.host.switchTo(`${b}_parked`, "new");
                      session.answerReads(a, [agent(a), ROLE_TOPIC]);
                      session.answerHolders("unknown");
                      const first = session.hold(agent(a));
                      const returning = session.host.switchTo(a, "resume");
                      try {
                        await until(
                          "the refused owner's complete-row return",
                          rowProbe(() => first.at() >= 0)
                        );
                        expect(session.received[first.at()]?.topics).not.toContain(ROLE_TOPIC);
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                      } finally {
                        first.release();
                        await returning;
                      }
                      expect(await session.frame(ROLE_TOPIC, `${a}-reassert-ended`)).toBe(0);
                    } finally {
                      acceptB();
                      globalThis.fetch = previous;
                    }
                  }),
                {
                  firstID: a,
                  transcripts: true,
                  rows: true,
                  claims: "409self",
                  records: { [a]: [roleRecord(ROLE)], [b]: [roleRecord(ROLE)] },
                  drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                }
              )
            );
          })
        );

        test(
          "local opening root lifetime: an accepted agent-only reconnect preserves an undecided opening",
          inRow(() =>
            withOpeningPair("root-noncarrying-answer", async (session, a, b, calls) => {
              session.answerHolders("unknown");
              session.answerReads(a, [agent(a), ROLE_TOPIC, OWN]);
              await session.host.switchTo(a, "resume");
              expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
              const c = `${b}_parked`;
              const gateC = Promise.withResolvers<void>();
              const gateA = Promise.withResolvers<void>();
              const pending: Promise<unknown>[] = [];
              try {
                session.answerReads(c, "row", gateC.promise);
                pending.push(session.host.switchTo(c, "new"));
                await until(
                  "the parked C relay",
                  rowProbe(() => natsState.controls.get(deliverSubject(c))?.active() === true)
                );
                session.answerReads(a, "row", gateA.promise);
                pending.push(session.host.switchTo(a, "resume"));
                gateC.resolve();
                await until(
                  "the returning A relay",
                  rowProbe(() => natsState.controls.get(deliverSubject(a))?.active() === true)
                );
                const before = session.received.length;
                await session.reconnect();
                const answer = session.received.slice(before).find((call) => call.sessionID === a);
                expect(answer?.topics).toContain(agent(a));
                expect(answer?.topics).not.toContain(ROLE_TOPIC);
                expect(
                  calls.some(
                    (call) =>
                      call.path === "/v1/interests/subscribe" &&
                      call.body.session_id === a &&
                      call.status === 200 &&
                      Array.isArray(call.body.topics) &&
                      !call.body.topics.includes(ROLE_TOPIC)
                  )
                ).toBe(true);
                const away = session.host.switchTo(b, "resume");
                pending.push(away);
                gateA.resolve();
                gateC.resolve();
                await Promise.all(pending);
                session.answerReads(a, [agent(a), ROLE_TOPIC, OWN]);
                session.answerHolders("unknown");
                const first = session.hold(agent(a));
                const returning = session.host.switchTo(a, "resume");
                try {
                  await until(
                    "A's decided return after the noncarrying answer",
                    rowProbe(() => first.at() >= 0)
                  );
                  expect(session.received[first.at()]?.topics).toContain(ROLE_TOPIC);
                } finally {
                  first.release();
                  await returning;
                }
                expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                expect(await session.frame(ROLE_TOPIC, `${a}-preserved-proof`)).toBe(1);
              } finally {
                gateA.resolve();
                gateC.resolve();
                await Promise.allSettled(pending);
              }
            })
          )
        );

        test(
          "local opening root lifetime: a replay refusal does not suppress an unrelated owner of the same role",
          inRow(async () => {
            const a = "ses_root_same_role";
            const b = `${a}_b`;
            await withRoleTopic(() =>
              withToolTopics(
                "root-same-role",
                (session) =>
                  withTopicWire(session, async (calls) => {
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                    session.removal(ROLE_TOPIC);
                    await until(
                      "A's accepted replay removal",
                      rowProbe(() =>
                        natsState.published.some(
                          (message) =>
                            message.subject.startsWith("_INBOX.removal.root-same-role.") &&
                            new TextDecoder().decode(message.data) === "done"
                        )
                      )
                    );
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                    session.answerHolders({ [ROLE]: b });
                    const from = calls.length;
                    await session.host.switchTo(b, "new");
                    expect(
                      calls
                        .slice(from)
                        .some((call) => call.path === `/v1/roles/${ROLE}` && call.status === 200)
                    ).toBe(true);
                    expect(session.row(b)).toContain(ROLE_TOPIC);
                    expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                    expect(await session.frame(ROLE_TOPIC, `${b}-unrelated`)).toBe(1);
                    session.answerReads(a, [agent(a), ROLE_TOPIC]);
                    session.answerHolders("unknown");
                    await session.host.switchTo(a, "resume");
                    expect(await session.frame(ROLE_TOPIC, `${a}-removed`)).toBe(0);
                    const grant = await parkClaim(session, ROLE);
                    grant.release();
                    await grant.claiming;
                    await session.reconnect();
                    expect(await session.frame(ROLE_TOPIC, `${a}-later`)).toBe(1);
                  }),
                {
                  firstID: a,
                  transcripts: true,
                  rows: true,
                  claims: "409self",
                  records: { [a]: [roleRecord(ROLE)], [b]: [roleRecord(ROLE)] },
                  drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                }
              )
            );
          })
        );

        test(
          "local opening root lifetime: a direct same-owner grant restores replay-refused topics",
          inRow(async () => {
            const query = "root-direct-grant";
            const a = "ses_root_direct_grant";
            await withRoleTopic(() =>
              withToolTopics(
                query,
                (session) =>
                  withTopicWire(session, async (calls) => {
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      rowT: session.row(a).includes(ROLE_TOPIC),
                    }).toEqual({ liveT: true, ownT: false, rowT: true });
                    await expect(
                      subscribeLegionNotice(a, NOTICE, session.host.context, ROLE)
                    ).rejects.toBeInstanceOf(RoleNotHeldError);
                    session.removal(ROLE_TOPIC);
                    await until(
                      "the same owner's accepted replay removal",
                      rowProbe(() =>
                        natsState.published.some(
                          (message) =>
                            message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                            new TextDecoder().decode(message.data) === "done"
                        )
                      )
                    );
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                    session.answerHolders("unknown");
                    session.answerReads(a, [agent(a), ROLE_TOPIC]);
                    const controlFrom = calls.length;
                    const reconnect = await session.reconnect();
                    expect(reconnect.length).toBeGreaterThan(0);
                    expect(reconnect.every((call) => !call.topics.includes(ROLE_TOPIC))).toBe(true);
                    expect(
                      calls
                        .slice(controlFrom)
                        .some((call) => call.path === "/v1/roles/set" && call.status === 200)
                    ).toBe(false);
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      frameT: await session.frame(ROLE_TOPIC, `${a}-still-refused`),
                    }).toEqual({ liveT: false, ownT: false, frameT: 0 });
                    const grantedFrom = calls.length;
                    const grant = await parkClaim(session, ROLE);
                    grant.release();
                    const answer = await grant.claiming;
                    expect(answer.isError).not.toBe(true);
                    expect(
                      calls.slice(grantedFrom).find((call) => call.path === "/v1/roles/set")
                    ).toMatchObject({
                      status: 200,
                      body: { session_id: a, role: ROLE },
                      answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                    });
                    expect(
                      calls
                        .slice(grantedFrom)
                        .filter((call) => call.path === "/v1/interests/subscribe")
                        .some(
                          (call) =>
                            call.status === 200 &&
                            Array.isArray(call.body.topics) &&
                            call.body.topics.includes(ROLE_TOPIC)
                        )
                    ).toBe(true);
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      frameT: await session.frame(ROLE_TOPIC, `${a}-new-grant`),
                      owner: session.host.context.sessionManager.getSessionId(),
                    }).toEqual({ liveT: true, ownT: false, frameT: 1, owner: a });
                  }),
                {
                  firstID: a,
                  transcripts: true,
                  rows: true,
                  claims: "409self",
                  records: { [a]: [roleRecord(ROLE)] },
                  drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                }
              )
            );
          })
        );

        test.each([false, true])(
          "a double project-refusal resend captures a later explicit grant without reviving an ungranted subject: grant %p",
          (grant) =>
            inRow(() =>
              withRoleTopic(() =>
                withToolTopics(
                  `double-refusal-grant-${grant}`,
                  (session) =>
                    withTopicWire(session, async (calls) => {
                      const a = session.host.context.sessionManager.getSessionId();
                      const first = session.hold(ROLE_TOPIC, () =>
                        Response.json(projectRefusal([ROLE_TOPIC], "topic_not_in_project"), { status: 403 })
                      );
                      const second = session.holdSettled(REVIEWS, () =>
                        Response.json(projectRefusal([REVIEWS], "topic_not_in_project"), { status: 403 })
                      );
                      const from = calls.length;
                      const reconnecting = session.reconnect();
                      let claiming: Promise<ToolResult> | undefined;
                      try {
                        await until("the original capture before its first refusal", rowProbe(() => first.at() >= 0));
                        expect(session.received[first.at()]?.topics).toEqual(expect.arrayContaining([ROLE_TOPIC, REVIEWS]));
                        first.release();
                        await until("the second refusal after the real interest queue released", rowProbe(() => second.at() >= 0));
                        expect(session.received[second.at()]?.topics).not.toContain(ROLE_TOPIC);
                        expect(session.received[second.at()]?.topics).toContain(REVIEWS);
                        const grantedFrom = calls.length;
                        if (grant) {
                          const parked = await parkClaim(session, ROLE);
                          parked.release();
                          claiming = parked.claiming;
                          await until("the genuine later role grant", rowProbe(() =>
                            calls.slice(grantedFrom).some((call) => call.path === "/v1/roles/set" && call.status === 200)
                          ));
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                        } else {
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                        }
                        const retryFrom = session.received.length;
                        second.release();
                        await until("the capture after both refusal answers", rowProbe(() => session.received.length > retryFrom));
                        const retry = session.received[retryFrom];
                        expect(retry?.sessionID).toBe(a);
                        expect(retry?.topics.includes(ROLE_TOPIC)).toBe(grant);
                        expect(retry?.topics).not.toContain(REVIEWS);
                        await reconnecting;
                        if (claiming !== undefined) expect((await claiming).isError).not.toBe(true);
                        const refusals = calls.slice(from).filter((call) => call.path === "/v1/interests/subscribe" && call.status === 403);
                        expect(refusals.map((call) => call.answer)).toEqual([
                          expect.objectContaining({ refused: [ROLE_TOPIC] }),
                          expect.objectContaining({ refused: [REVIEWS] }),
                        ]);
                        const accepted = calls.slice(from).find((call) =>
                          call.path === "/v1/interests/subscribe" && call.status === 200 &&
                          call.sentAt > (refusals[1]?.answeredAt ?? Number.POSITIVE_INFINITY)
                        );
                        expect(accepted).toBeDefined();
                        expect((accepted?.body.topics as readonly string[]).includes(ROLE_TOPIC)).toBe(grant);
                        expect(await session.frame(ROLE_TOPIC, `${a}-after-refusals`)).toBe(grant ? 1 : 0);
                      } finally {
                        first.release();
                        second.release();
                        await reconnecting;
                        await claiming;
                      }
                    }),
                  {
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    records: { [`ses_double_refusal_grant_${grant}`]: [roleRecord(ROLE)] },
                    start: async (host) => {
                      await host.start();
                      await host.subscribe([REVIEWS]);
                    },
                  }
                )
              )
            )()
        );

        test(
          "local opening obligation lifetime: alias recovery preserves replay refusal without a grant",
          inRow(async () => {
            const query = "obligation-alias-refusal";
            const a = "ses_obligation_alias_refusal";
            await withRoleTopic(
              () =>
                withToolTopics(
                  query,
                  (session) =>
                    withTopicWire(session, async (calls) => {
                      expect({
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        rowT: session.row(a).includes(ROLE_TOPIC),
                      }).toEqual({ liveT: true, ownT: false, rowT: true });
                      await expect(
                        subscribeLegionNotice(a, NOTICE, session.host.context, "_.alpha")
                      ).rejects.toBeInstanceOf(RoleNotHeldError);
                      session.removal(ROLE_TOPIC);
                      await until(
                        "the alias opening's accepted replay removal",
                        rowProbe(() =>
                          natsState.published.some(
                            (message) =>
                              message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                              new TextDecoder().decode(message.data) === "done"
                          )
                        )
                      );
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                      const from = calls.length;
                      const sentFrom = session.received.length;
                      await session.host.treeTo([roleRecord("alpha")]);
                      expect(
                        calls
                          .slice(from)
                          .find((call) => call.path === `/v1/interests/${a}` && call.status === 503)
                      ).toBeDefined();
                      expect(
                        calls
                          .slice(from)
                          .find((call) => call.path === "/v1/roles/alpha" && call.status === 200)
                          ?.answer
                      ).toMatchObject({ role: "alpha", holder: a });
                      expect(
                        calls
                          .slice(from)
                          .some((call) => call.path === "/v1/roles/set" && call.status === 200)
                      ).toBe(false);
                      expect(registrationsOf(session, a, sentFrom).length).toBeGreaterThan(0);
                      expect(
                        registrationsOf(session, a, sentFrom).every(
                          (topics) => !topics.includes(ROLE_TOPIC)
                        )
                      ).toBe(true);
                      expect({
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        frameT: await session.frame(ROLE_TOPIC, `${a}-alias-still-refused`),
                      }).toEqual({ liveT: false, ownT: false, frameT: 0 });
                      const grantFrom = calls.length;
                      const grant = await parkClaim(session, "alpha");
                      grant.release();
                      expect((await grant.claiming).isError).not.toBe(true);
                      expect(
                        calls
                          .slice(grantFrom)
                          .find((call) => call.path === "/v1/roles/set" && call.status === 200)
                          ?.answer
                      ).toMatchObject({
                        session_id: a,
                        topics: ["notifications.role.alpha"],
                      });
                      expect({
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        frameT: await session.frame(ROLE_TOPIC, `${a}-alias-new-grant`),
                      }).toEqual({ liveT: true, ownT: false, frameT: 1 });
                    }),
                  {
                    firstID: a,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    reads: { [a]: "unknown" },
                    records: { [a]: [roleRecord("_.alpha")] },
                    drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                    start: async (host) => {
                      const previous = rowFetch();
                      globalThis.fetch = standInFetch(async (input, init) => {
                        const path = new URL(input.toString()).pathname;
                        if (
                          (path === "/v1/roles/_.alpha" || path === "/v1/roles/alpha") &&
                          (init?.method ?? "GET") === "GET"
                        ) {
                          return response({
                            role: "alpha",
                            holder: a,
                            last_seen: 1,
                            state: "live",
                          });
                        }
                        return previous(input, init);
                      });
                      await host.start();
                    },
                  }
                ),
              { alpha: [ROLE_TOPIC] }
            );
          })
        );

        test(
          "local opening root lifetime: child-only acceptance cannot prove a refused parent opening",
          inRow(async () => {
            const a = "ses_root_child_only_proof";
            const b = `${a}_b`;
            const gate = Promise.withResolvers<void>();
            const ready = Promise.withResolvers<void>();
            const ended = Promise.withResolvers<void>();
            const initial: { readonly topics: readonly string[]; readonly status: number }[] = [];
            let initialClaims = 0;
            let armed = false;
            const realLane = registrationLanes.registrationLane;
            const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
              (options) =>
                realLane({
                  ...options,
                  register: async (sent) => {
                    if (!armed) return options.register(sent);
                    armed = false;
                    ready.resolve();
                    await gate.promise;
                    try {
                      return await options.register(sent);
                    } finally {
                      ended.resolve();
                    }
                  },
                })
            );
            try {
              await withRoleTopic(
                () =>
                  withToolTopics(
                    "root-child-only-proof",
                    (session) =>
                      withTopicWire(session, async (calls) => {
                        expect(initial.length).toBeGreaterThan(0);
                        expect(
                          initial.every(
                            (call) => call.status === 503 && call.topics.includes(ROLE_TOPIC)
                          )
                        ).toBe(true);
                        expect(initialClaims).toBe(0);
                        expect({
                          rowT: session.row(a).includes(ROLE_TOPIC),
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        }).toEqual({ rowT: false, liveT: true, ownT: false });
                        const manager = session.host.context.sessionManager;
                        const branch = manager.getBranch;
                        let role = ROLE;
                        Object.defineProperty(manager, "getBranch", {
                          configurable: true,
                          value: () =>
                            manager.getSessionId() === a
                              ? [roleRecord(role)]
                              : (branch?.call(manager) ?? []),
                        });
                        try {
                          const reads = session.answeredReads(a);
                          const staleFrom = session.received.length;
                          armed = true;
                          pushNatsStatus("reconnect");
                          await ready.promise;
                          role = REVIEWER;
                          gate.resolve();
                          await ended.promise;
                          expect(session.answeredReads(a)).toBe(reads);
                          expect(registrationsOf(session, a, staleFrom)).toEqual([]);
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                          const relay = resolveSubagentTopicRelay(
                            `/tmp/${a}/Scout.jsonl`,
                            "ses_child"
                          );
                          if (relay === undefined) throw new Error("the parent has no child relay");
                          const childFrames: string[] = [];
                          const child: SubagentTopicTarget = {
                            topics: new Map(),
                            open: () => true,
                            deliver: (frame) => {
                              childFrames.push(frame.subject);
                            },
                          };
                          const acceptedFrom = calls.length;
                          const accepted = await relay.subscribe(child, [ROLE_TOPIC]);
                          expect({
                            added: accepted.added,
                            refused: accepted.refused,
                            carriedT: accepted.answer.topics.includes(ROLE_TOPIC),
                            childT: child.topics.has(ROLE_TOPIC),
                            parentT: (await session.followed()).includes(ROLE_TOPIC),
                            ownT: recordedTopics(session).includes(ROLE_TOPIC),
                          }).toEqual({
                            added: [ROLE_TOPIC],
                            refused: [],
                            carriedT: true,
                            childT: true,
                            parentT: false,
                            ownT: false,
                          });
                          expect(
                            calls
                              .slice(acceptedFrom)
                              .find(
                                (call) =>
                                  call.path === "/v1/interests/subscribe" &&
                                  Array.isArray(call.body.topics) &&
                                  call.body.topics.includes(ROLE_TOPIC)
                              )?.status
                          ).toBe(200);
                          expect(session.answeredReads(a)).toBe(reads);
                          expect(await session.frame(ROLE_TOPIC, `${a}-child-only`)).toBe(0);
                          expect(childFrames).toEqual([ROLE_TOPIC]);
                          await session.host.switchTo(b, "new");
                          expect(session.answeredReads(a)).toBe(reads);
                          expect(child.topics.size).toBe(0);
                          role = ROLE;
                          session.answerReads(a, [agent(a), ROLE_TOPIC]);
                          session.answerHolders("unknown");
                          const from = calls.length;
                          const first = session.hold(agent(a));
                          const returning = session.host.switchTo(a, "resume");
                          try {
                            await until(
                              "the parent return before a new claim can supply proof",
                              rowProbe(() => first.at() >= 0)
                            );
                            expect(
                              calls
                                .slice(from)
                                .find(
                                  (call) =>
                                    call.path === `/v1/interests/${a}` && call.status === 200
                                )?.answer
                            ).toMatchObject({
                              session_id: a,
                              topics: [agent(a), ROLE_TOPIC],
                            });
                            expect(
                              calls
                                .slice(from)
                                .some(
                                  (call) => call.path === `/v1/roles/${ROLE}` && call.status === 503
                                )
                            ).toBe(true);
                            expect(
                              calls.slice(from).some((call) => call.path === "/v1/roles/set")
                            ).toBe(false);
                            expect(child.topics.size).toBe(0);
                            expect({
                              firstT: session.received[first.at()]?.topics.includes(ROLE_TOPIC),
                              liveT: (await session.followed()).includes(ROLE_TOPIC),
                              ownT: recordedTopics(session).includes(ROLE_TOPIC),
                              frameT: await session.frame(ROLE_TOPIC, `${a}-parent-return`),
                            }).toEqual({
                              firstT: false,
                              liveT: false,
                              ownT: false,
                              frameT: 0,
                            });
                          } finally {
                            first.release();
                            await returning;
                          }
                        } finally {
                          gate.resolve();
                          Object.defineProperty(manager, "getBranch", {
                            configurable: true,
                            value: branch,
                          });
                        }
                      }),
                    {
                      firstID: a,
                      sessionFile: `/tmp/${a}.jsonl`,
                      transcripts: true,
                      rows: true,
                      claims: "409self",
                      reads: { [a]: "unknown" },
                      records: { [a]: [roleRecord(ROLE)] },
                      drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                      start: async (host) => {
                        const previous = rowFetch();
                        globalThis.fetch = standInFetch(async (input, init) => {
                          const path = new URL(input.toString()).pathname;
                          if (path === "/v1/roles/set") initialClaims += 1;
                          if (path === "/v1/interests/subscribe") {
                            const request = JSON.parse(String(init?.body));
                            initial.push({ topics: request.topics, status: 503 });
                            return Response.json(
                              { error: "initial registration unavailable" },
                              { status: 503 }
                            );
                          }
                          return previous(input, init);
                        });
                        try {
                          await host.start();
                        } finally {
                          globalThis.fetch = previous;
                        }
                      },
                    }
                  ),
                { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
              );
            } finally {
              gate.resolve();
              creating.mockRestore();
            }
          })
        );

        test(
          "local opening obligation lifetime: stale independent capture cannot establish parent proof",
          inRow(async () => {
            const a = "ses_obligation_independent_proof";
            const b = `${a}_b`;
            const gate = Promise.withResolvers<void>();
            const ready = Promise.withResolvers<void>();
            const ended = Promise.withResolvers<void>();
            const initial: { readonly topics: readonly string[]; readonly status: number }[] = [];
            let initialClaims = 0;
            let armed = false;
            const realLane = registrationLanes.registrationLane;
            const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
              (options) =>
                realLane({
                  ...options,
                  register: async (sent) => {
                    if (!armed) return options.register(sent);
                    armed = false;
                    ready.resolve();
                    await gate.promise;
                    try {
                      return await options.register(sent);
                    } finally {
                      ended.resolve();
                    }
                  },
                })
            );
            try {
              await withRoleTopic(
                () =>
                  withToolTopics(
                    "obligation-independent-proof",
                    (session) =>
                      withTopicWire(session, async (calls) => {
                        expect(initial.length).toBeGreaterThan(0);
                        expect(
                          initial.every(
                            (call) => call.status === 503 && call.topics.includes(ROLE_TOPIC)
                          )
                        ).toBe(true);
                        expect(initialClaims).toBe(0);
                        expect({
                          rowT: session.row(a).includes(ROLE_TOPIC),
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        }).toEqual({ rowT: false, liveT: true, ownT: false });
                        const manager = session.host.context.sessionManager;
                        const branch = manager.getBranch;
                        let role = ROLE;
                        Object.defineProperty(manager, "getBranch", {
                          configurable: true,
                          value: () =>
                            manager.getSessionId() === a
                              ? [roleRecord(role)]
                              : (branch?.call(manager) ?? []),
                        });
                        let releaseIndependent: (() => void) | undefined;
                        let subscribing: Promise<ToolResult> | undefined;
                        try {
                          const reads = session.answeredReads(a);
                          const staleFrom = session.received.length;
                          armed = true;
                          pushNatsStatus("reconnect");
                          await ready.promise;
                          role = REVIEWER;
                          gate.resolve();
                          await ended.promise;
                          expect(session.answeredReads(a)).toBe(reads);
                          expect(registrationsOf(session, a, staleFrom)).toEqual([]);
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                          expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                          const acceptedFrom = calls.length;
                          const independent = session.hold(ROLE_TOPIC);
                          releaseIndependent = independent.release;
                          subscribing = session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                          await until(
                            "the legitimate independent T wire under S",
                            rowProbe(() => independent.at() >= 0)
                          );
                          expect(role).toBe(REVIEWER);
                          expect(session.answeredReads(a)).toBe(reads);
                          expect(session.received[independent.at()]?.topics).toContain(ROLE_TOPIC);
                          expect(session.row(a)).not.toContain(ROLE_TOPIC);
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                          expect(
                            calls.slice(acceptedFrom).some((call) => call.path === "/v1/roles/set")
                          ).toBe(false);
                          role = ROLE;
                          independent.release();
                          const accepted = await subscribing;
                          expect(accepted.isError).not.toBe(true);
                          expect(accepted.details.registrationError).toBeUndefined();
                          expect(accepted.details.added).toEqual([ROLE_TOPIC]);
                          expect(
                            calls
                              .slice(acceptedFrom)
                              .find(
                                (call) =>
                                  call.path === "/v1/interests/subscribe" &&
                                  Array.isArray(call.body.topics) &&
                                  call.body.topics.includes(ROLE_TOPIC)
                              )?.status
                          ).toBe(200);
                          expect(session.row(a)).toContain(ROLE_TOPIC);
                          expect(recordedTopics(session)).toContain(ROLE_TOPIC);
                          expect(await session.frame(ROLE_TOPIC, `${a}-independent`)).toBe(1);
                          const cancelled = await session.tool("envoy_unsubscribe", {
                            topics: [ROLE_TOPIC],
                          });
                          expect({
                            removed: cancelled.details.removed,
                            kept: cancelled.details.kept,
                            error: cancelled.details.registrationError,
                          }).toEqual({ removed: [], kept: [ROLE_TOPIC], error: undefined });
                          expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                          expect(session.answeredReads(a)).toBe(reads);
                          await session.host.switchTo(b, "new");
                          session.answerReads(a, [agent(a), ROLE_TOPIC]);
                          session.answerHolders("unknown");
                          const from = calls.length;
                          const first = session.hold(agent(a));
                          const returning = session.host.switchTo(a, "resume");
                          try {
                            await until(
                              "the unknown-holder return before a claim",
                              rowProbe(() => first.at() >= 0)
                            );
                            expect(
                              calls
                                .slice(from)
                                .find(
                                  (call) =>
                                    call.path === `/v1/interests/${a}` && call.status === 200
                                )?.answer
                            ).toMatchObject({
                              session_id: a,
                              topics: [agent(a), ROLE_TOPIC],
                            });
                            expect(
                              calls
                                .slice(from)
                                .some(
                                  (call) => call.path === `/v1/roles/${ROLE}` && call.status === 503
                                )
                            ).toBe(true);
                            expect(
                              calls.slice(from).some((call) => call.path === "/v1/roles/set")
                            ).toBe(false);
                            expect({
                              firstT: session.received[first.at()]?.topics.includes(ROLE_TOPIC),
                              liveT: (await session.followed()).includes(ROLE_TOPIC),
                              ownT: recordedTopics(session).includes(ROLE_TOPIC),
                              frameT: await session.frame(ROLE_TOPIC, `${a}-parent-return`),
                            }).toEqual({
                              firstT: false,
                              liveT: false,
                              ownT: false,
                              frameT: 0,
                            });
                          } finally {
                            first.release();
                            await returning;
                          }
                        } finally {
                          gate.resolve();
                          releaseIndependent?.();
                          await subscribing?.catch(() => undefined);
                          Object.defineProperty(manager, "getBranch", {
                            configurable: true,
                            value: branch,
                          });
                        }
                      }),
                    {
                      firstID: a,
                      sessionFile: `/tmp/${a}.jsonl`,
                      transcripts: true,
                      rows: true,
                      claims: "409self",
                      reads: { [a]: "unknown" },
                      records: { [a]: [roleRecord(ROLE)] },
                      drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                      start: async (host) => {
                        const previous = rowFetch();
                        globalThis.fetch = standInFetch(async (input, init) => {
                          const path = new URL(input.toString()).pathname;
                          if (path === "/v1/roles/set") initialClaims += 1;
                          if (path === "/v1/interests/subscribe") {
                            const request = JSON.parse(String(init?.body));
                            initial.push({ topics: request.topics, status: 503 });
                            return Response.json(
                              { error: "initial registration unavailable" },
                              { status: 503 }
                            );
                          }
                          return previous(input, init);
                        });
                        try {
                          await host.start();
                        } finally {
                          globalThis.fetch = previous;
                        }
                      },
                    }
                  ),
                { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
              );
            } finally {
              gate.resolve();
              creating.mockRestore();
            }
          })
        );

        test(
          "local opening root lifetime: a never-left unknown row is retried by the next existing pass",
          inRow(async () => {
            const a = "ses_root_cold_unknown";
            await withRoleTopic(() =>
              withToolTopics(
                "root-cold-unknown",
                async (session) => {
                  expect(session.answeredReads(a)).toBeGreaterThan(0);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                  const listenerOnly = await rowFetch()(
                    "http://envoy.test/v1/interests/subscribe",
                    {
                      method: "POST",
                      body: JSON.stringify({ session_id: a, dir: "/tmp", topics: [LATER] }),
                    }
                  );
                  expect(listenerOnly.status).toBe(200);
                  expect(recordedTopics(session)).not.toContain(LATER);
                  const reads = session.answeredReads(a);
                  session.answerReads(a, "row");
                  const endsAt = session.host.timeline.now + SESSION_HEARTBEAT_MS;
                  await session.host.run(() => endsAt);
                  await until(
                    "the never-left session's existing recovery pass",
                    rowProbe(() => session.answeredReads(a) > reads)
                  );
                  expect(recordedTopics(session)).toContain(LATER);
                  expect(await session.frame(LATER, `${a}-recovered`)).toBe(1);
                },
                {
                  firstID: a,
                  transcripts: true,
                  rows: true,
                  claims: "409self",
                  reads: { [a]: "unknown" },
                  records: { [a]: [roleRecord(ROLE)] },
                }
              )
            );
          })
        );

        for (const change of [false, true]) {
          test(
            `local opening root lifetime: unknown-row acquisition validates the role before its first payload: ${change ? "changed" : "unchanged control"}`,
            inRow(async () => {
              const a = `ses_root_unknown_capture_${change}`;
              const gate = Promise.withResolvers<void>();
              const ready = Promise.withResolvers<void>();
              const restorables: { mockRestore(): void }[] = [];
              let armed = true;
              let starting: Promise<unknown> | undefined;
              const realLane = registrationLanes.registrationLane;
              const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
                (options) => {
                  const lane = realLane(options);
                  const register = lane.register;
                  restorables.push(
                    spyOn(lane, "register").mockImplementation((own) => {
                      if (!armed || own === undefined) return register(own);
                      armed = false;
                      return register({
                        ...own,
                        send: async (sent) => {
                          ready.resolve();
                          await gate.promise;
                          return own.send(sent);
                        },
                      });
                    })
                  );
                  return lane;
                }
              );
              try {
                await withRoleTopic(
                  () =>
                    withToolTopics(
                      `root-unknown-capture-${change}`,
                      async (session) => {
                        expect(session.answeredReads(a)).toBeGreaterThan(0);
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                        expect(session.received).toEqual([]);
                        expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                        const tree = change
                          ? session.host.treeTo([roleRecord(REVIEWER)])
                          : Promise.resolve();
                        if (change)
                          expect(session.host.context.sessionManager.getBranch?.()).toEqual(
                            expect.arrayContaining([roleRecord(REVIEWER)])
                          );
                        gate.resolve();
                        await Promise.all([starting, tree]);
                        expect(
                          session.received.some((call) => call.topics.includes(ROLE_TOPIC))
                        ).toBe(!change);
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(!change);
                        expect(await session.frame(ROLE_TOPIC, `${a}-obsolete`)).toBe(
                          change ? 0 : 1
                        );
                        session.answerReads(a, "row");
                        session.answerHolders({ [change ? REVIEWER : ROLE]: a });
                        await session.host.switchTo(a);
                        expect(session.row(a)).toContain(change ? REVIEWS : ROLE_TOPIC);
                        expect(
                          await session.frame(change ? REVIEWS : ROLE_TOPIC, `${a}-current`)
                        ).toBe(1);
                      },
                      {
                        firstID: a,
                        transcripts: true,
                        rows: true,
                        claims: "409self",
                        reads: { [a]: "unknown" },
                        records: { [a]: [roleRecord(ROLE)] },
                        start: async (host) => {
                          starting = host.start();
                          await ready.promise;
                        },
                        drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                      }
                    ),
                  { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
                );
              } finally {
                gate.resolve();
                creating.mockRestore();
                for (const restore of restorables) restore.mockRestore();
              }
            })
          );
        }

        test(
          "local opening obligation lifetime: shutdown releases deferred S while Q hand-back awaits",
          inRow(() =>
            withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, async () => {
              const query = "obligation-shutdown-deferred";
              const a = "ses_obligation_shutdown_deferred";
              const q = "legion-worker";
              const gate = Promise.withResolvers<void>();
              const ready = Promise.withResolvers<void>();
              const ended = Promise.withResolvers<void>();
              let armed = false;
              const realLane = registrationLanes.registrationLane;
              const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
                (options) =>
                  realLane({
                    ...options,
                    register: async (sent) => {
                      if (!armed) return options.register(sent);
                      armed = false;
                      ready.resolve();
                      await gate.promise;
                      try {
                        return await options.register(sent);
                      } finally {
                        ended.resolve();
                      }
                    },
                  })
              );
              try {
                await withRoleTopic(
                  () =>
                    withToolTopics(
                      query,
                      (session) =>
                        withTopicWire(session, async (calls) => {
                          const own = await session.tool("envoy_subscribe", { topics: [OTHER] });
                          expect(own.details.registrationError).toBeUndefined();
                          expect({
                            rowV: session.row(a).includes(REVIEWS),
                            liveV: (await session.followed()).includes(REVIEWS),
                            ownV: recordedTopics(session).includes(REVIEWS),
                            ownT: recordedTopics(session).includes(ROLE_TOPIC),
                          }).toEqual({ rowV: true, liveV: true, ownV: false, ownT: false });
                          expect(await session.frame(REVIEWS, `${a}-initial-V`)).toBe(1);
                          await expect(
                            subscribeLegionNotice(a, NOTICE, session.host.context, ROLE)
                          ).rejects.toBeInstanceOf(RoleNotHeldError);
                          const grantsFrom = calls.length;
                          for (const role of [REVIEWER, q]) {
                            await onPassClock(async (clock) => {
                              const from = calls.length;
                              const claim = session.holdClaim();
                              const claiming = session.tool("envoy_role_set", { role });
                              try {
                                await clock.hold(
                                  "the actual claim before its deadline",
                                  claim.arrived
                                );
                                const abandoned = claiming.then(
                                  (answer) => ({ error: answer.isError === true }),
                                  () => ({ error: true })
                                );
                                expect(
                                  await clock.stepping(
                                    "the separately abandoned role move",
                                    abandoned,
                                    1_100
                                  )
                                ).toEqual({ error: true });
                                expect(
                                  calls.slice(from).find((call) => call.path === "/v1/roles/set")
                                    ?.status
                                ).toBeUndefined();
                                claim.release();
                                await clock.hold("the late actual grant answer", () =>
                                  calls
                                    .slice(from)
                                    .some(
                                      (call) => call.path === "/v1/roles/set" && call.status === 200
                                    )
                                );
                                expect(
                                  calls.slice(from).find((call) => call.path === "/v1/roles/set")
                                    ?.answer
                                ).toMatchObject({
                                  session_id: a,
                                  topics: [`notifications.role.${role}`],
                                });
                                await clock.run(
                                  "the late grant's public no-hold check",
                                  expect(
                                    subscribeLegionNotice(a, NOTICE, session.host.context, role)
                                  ).rejects.toBeInstanceOf(RoleNotHeldError)
                                );
                              } finally {
                                claim.release();
                                await claiming.catch(() => undefined);
                              }
                            });
                          }
                          expect(
                            calls
                              .slice(grantsFrom)
                              .filter(
                                (call) => call.path === "/v1/roles/set" && call.status === 200
                              )
                              .map((call) => call.body.role)
                          ).toEqual([REVIEWER, q]);
                          expect(
                            calls
                              .slice(grantsFrom)
                              .some((call) => call.path === "/v1/interests/unsubscribe")
                          ).toBe(false);
                          const previous = rowFetch();
                          const manager = session.host.context.sessionManager;
                          const branch = manager.getBranch;
                          let changed = false;
                          let cleanupRefusal:
                            | { readonly body: Record<string, unknown>; readonly status: number }
                            | undefined;
                          let qStarted = false;
                          let qAnswered = false;
                          const qGate = Promise.withResolvers<void>();
                          Object.defineProperty(manager, "getBranch", {
                            configurable: true,
                            value: () =>
                              changed ? [roleRecord(REVIEWER)] : (branch?.call(manager) ?? []),
                          });
                          globalThis.fetch = standInFetch(async (input, init) => {
                            const path = new URL(input.toString()).pathname;
                            const request =
                              typeof init?.body === "string" ? JSON.parse(init.body) : {};
                            if (
                              path === "/v1/interests/unsubscribe" &&
                              request.session_id === a &&
                              Array.isArray(request.topics)
                            ) {
                              if (request.topics.includes(REVIEWS)) {
                                const answer = Response.json(
                                  { error: "cleanup not applied" },
                                  { status: 400 }
                                );
                                cleanupRefusal = { body: request, status: answer.status };
                                return answer;
                              }
                              if (request.topics.includes(`notifications.role.${q}`) && !qStarted) {
                                qStarted = true;
                                const answer = await previous(input, init);
                                await qGate.promise;
                                qAnswered = true;
                                return answer;
                              }
                            }
                            return previous(input, init);
                          });
                          let passing: Promise<unknown> | undefined;
                          let stopping: Promise<unknown> | undefined;
                          try {
                            session.answerHolders({ [ROLE]: a, [REVIEWER]: a });
                            const staleFrom = session.received.length;
                            const reads = session.answeredReads(a);
                            armed = true;
                            pushNatsStatus("reconnect");
                            await ready.promise;
                            changed = true;
                            gate.resolve();
                            await ended.promise;
                            expect(session.answeredReads(a)).toBe(reads);
                            expect(registrationsOf(session, a, staleFrom)).toEqual([]);
                            expect(cleanupRefusal).toBeUndefined();
                            expect((await session.followed()).includes(REVIEWS)).toBe(false);
                            expect(session.row(a)).toContain(REVIEWS);
                            const settleFrom = calls.length;
                            passing = session.host.switchTo(a);
                            await until(
                              "Q's actual hand-back after S was deferred",
                              rowProbe(() => qStarted)
                            );
                            expect(cleanupRefusal).toMatchObject({
                              status: 400,
                              body: { session_id: a, topics: [REVIEWS] },
                            });
                            expect(qAnswered).toBe(false);
                            expect(session.row(a)).toContain(REVIEWS);
                            expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                            expect(recordedTopics(session)).toContain(OTHER);
                            expect(
                              calls
                                .slice(settleFrom)
                                .find(
                                  (call) =>
                                    call.path === "/v1/interests/unsubscribe" &&
                                    Array.isArray(call.body.topics) &&
                                    call.body.topics.includes(`notifications.role.${q}`)
                                )?.body
                            ).toMatchObject({ session_id: a, topics: [`notifications.role.${q}`] });
                            expect(
                              calls
                                .slice(settleFrom)
                                .some(
                                  (call) =>
                                    call.path === "/v1/interests/unsubscribe" &&
                                    Array.isArray(call.body.topics) &&
                                    call.body.topics.includes(`notifications.role.${REVIEWER}`)
                                )
                            ).toBe(false);
                            expect(
                              calls.slice(settleFrom).some((call) => call.path === "/v1/roles/set")
                            ).toBe(false);
                            const shutdown = session.host.fixture.handlers.get("session_shutdown");
                            if (shutdown === undefined)
                              throw new Error("the extension has no shutdown hook");
                            const stopFrom = calls.length;
                            let stopped = false;
                            stopping = Promise.resolve(shutdown({}, session.host.context)).then(
                              () => {
                                stopped = true;
                              }
                            );
                            await until(
                              "the stop's explicit S release or completed shutdown",
                              rowProbe(
                                () =>
                                  stopped ||
                                  calls
                                    .slice(stopFrom)
                                    .some(
                                      (call) =>
                                        call.path === "/v1/interests/unsubscribe" &&
                                        Array.isArray(call.body.topics) &&
                                        call.body.topics.includes(`notifications.role.${REVIEWER}`)
                                    )
                              )
                            );
                            expect(qAnswered).toBe(false);
                            const sRelease = calls
                              .slice(stopFrom)
                              .find(
                                (call) =>
                                  call.path === "/v1/interests/unsubscribe" &&
                                  call.body.session_id === a &&
                                  Array.isArray(call.body.topics) &&
                                  call.body.topics.includes(`notifications.role.${REVIEWER}`)
                              );
                            expect(sRelease).toBeDefined();
                            expect(sRelease?.body).toMatchObject({
                              session_id: a,
                              client_instance_id: expect.any(String),
                            });
                            expect(
                              Array.isArray(sRelease?.body.topics)
                                ? [...sRelease.body.topics].sort()
                                : []
                            ).toEqual(
                              [`notifications.role.${REVIEWER}`, `notifications.role.${q}`].sort()
                            );
                          } finally {
                            gate.resolve();
                            qGate.resolve();
                            await Promise.allSettled([passing, stopping]);
                            globalThis.fetch = previous;
                            Object.defineProperty(manager, "getBranch", {
                              configurable: true,
                              value: branch,
                            });
                          }
                        }),
                      {
                        firstID: a,
                        sessionFile: `/tmp/${a}.jsonl`,
                        transcripts: true,
                        rows: true,
                        claims: "409self",
                        records: { [a]: [roleRecord(ROLE)] },
                        drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                      }
                    ),
                  { [ROLE]: [REVIEWS], [REVIEWER]: [ROLE_TOPIC] }
                );
              } finally {
                gate.resolve();
                creating.mockRestore();
              }
            })
          )
        );

        interface WireRequest {
          readonly path: string;
          readonly method: string;
          readonly body: Record<string, unknown>;
        }

        interface HeldCall {
          readonly arrived: () => boolean;
          readonly release: () => void;
        }

        interface UnansweredRoot {
          readonly session: ToolTopics;
          readonly a: string;
          readonly calls: TopicWireCall[];
          readonly holders: Map<string, string>;
          readonly hold: (match: (request: WireRequest) => boolean) => HeldCall;
          readonly recordRole: (role: string | null) => void;
          readonly staleCapture: (change: () => void) => Promise<void>;
          readonly start: () => Promise<unknown>;
          readonly stop: () => Promise<unknown>;
        }

        const roleSubjectOf = (role: string): string => `notifications.role.${role}`;
        const roleClaimOf =
          (role: string) =>
          (request: WireRequest): boolean =>
            request.path === "/v1/roles/set" && request.body.role === role;
        const removalOf =
          (session: string, topic: string) =>
          (request: WireRequest): boolean =>
            request.path === "/v1/interests/unsubscribe" &&
            request.body.session_id === session &&
            Array.isArray(request.body.topics) &&
            request.body.topics.includes(topic);
        const registrationOf =
          (session: string) =>
          (request: WireRequest): boolean =>
            request.path === "/v1/interests/subscribe" && request.body.session_id === session;
        const registrationCarrying =
          (session: string, topic: string) =>
          (request: WireRequest): boolean =>
            registrationOf(session)(request) &&
            Array.isArray(request.body.topics) &&
            request.body.topics.includes(topic);

        const premise = async <T>(what: string, check: () => T | Promise<T>): Promise<T> => {
          try {
            return await check();
          } catch (error) {
            throw new Error(
              `setup premise failed: ${what}: ${error instanceof Error ? error.message : String(error)}`
            );
          }
        };

        const withUnansweredRoot = async (
          query: string,
          topics: Readonly<Record<string, readonly string[]>>,
          body: (root: UnansweredRoot) => Promise<void>,
          options: { readonly rootRead?: "unknown" | "row"; readonly independent?: boolean } = {}
        ): Promise<void> => {
          const a = `ses_${query.replaceAll("-", "_")}`;
          const { rootRead = "unknown", independent = true } = options;
          const holders = new Map<string, string>();
          const rootClaims: Record<string, unknown>[] = [];
          const held: {
            readonly match: (request: WireRequest) => boolean;
            arrived: boolean;
            readonly released: PromiseWithResolvers<void>;
          }[] = [];
          const lane = {
            armed: false,
            ready: Promise.withResolvers<void>(),
            gate: Promise.withResolvers<void>(),
            ended: Promise.withResolvers<void>(),
          };
          let starting = true;
          let standIn: typeof globalThis.fetch | undefined;
          const listener = (next: typeof globalThis.fetch): typeof globalThis.fetch =>
            standInFetch(async (input, init) => {
              const url = new URL(input.toString());
              const method = init?.method ?? "GET";
              const request: Record<string, unknown> =
                typeof init?.body === "string" ? JSON.parse(init.body) : {};
              const session = String(request.session_id);
              if (url.pathname === "/v1/roles/set") {
                const role = String(request.role);
                if (starting) {
                  holders.set(role, session);
                  rootClaims.push(request);
                  return Response.json({ error: "listener overloaded" }, { status: 503 });
                }
                await next(input, init);
                const holder = holders.get(role);
                if (request.soft === true && holder !== undefined) {
                  return Response.json(
                    { error: `role ${role} is held by ${holder}`, role, holder },
                    { status: 409 }
                  );
                }
                holders.set(role, session);
                return claimGranted(session, role);
              }
              if (url.pathname.startsWith("/v1/roles/") && method === "GET") {
                const role = decodeURIComponent(url.pathname.slice("/v1/roles/".length));
                const holder = holders.get(role);
                return holder === undefined
                  ? Response.json({ error: "no live holder" }, { status: 404 })
                  : response({ role, holder, last_seen: 1, state: "live" });
              }
              const waiting = held.find(
                (each) => !each.arrived && each.match({ path: url.pathname, method, body: request })
              );
              if (waiting !== undefined) {
                waiting.arrived = true;
                await waiting.released.promise;
              }
              if (url.pathname === "/v1/interests/unsubscribe" && Array.isArray(request.topics)) {
                for (const [role, holder] of holders) {
                  if (holder === session && request.topics.includes(roleSubjectOf(role)))
                    holders.delete(role);
                }
              }
              return next(input, init);
            });
          const realLane = registrationLanes.registrationLane;
          const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
            (options) =>
              realLane({
                ...options,
                register: async (sent) => {
                  if (!lane.armed) return options.register(sent);
                  lane.armed = false;
                  lane.ready.resolve();
                  await lane.gate.promise;
                  try {
                    return await options.register(sent);
                  } finally {
                    lane.ended.resolve();
                  }
                },
              })
          );
          try {
            await withRoleTopic(
              () =>
                withToolTopics(
                  query,
                  async (session) => {
                    const manager = session.host.context.sessionManager;
                    const branch = manager.getBranch;
                    const recorded: { readonly at: number; readonly entry: unknown }[] = [];
                    const actual = (): readonly unknown[] => branch?.call(manager) ?? [];
                    try {
                      await premise("the unanswered ROLE root", async () => {
                        expect(rootClaims.length).toBeGreaterThan(0);
                        expect(
                          rootClaims.every(
                            (claim) =>
                              claim.session_id === a && claim.role === ROLE && claim.soft === true
                          )
                        ).toBe(true);
                        expect(holders.get(ROLE)).toBe(a);
                        expect(
                          session.received.some(
                            ({ sessionID, topics: carried }) =>
                              sessionID === a && carried.includes(ROLE_TOPIC)
                          )
                        ).toBe(true);
                        expect({
                          rowT: session.row(a).includes(ROLE_TOPIC),
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        }).toEqual({ rowT: true, liveT: true, ownT: false });
                        await expect(
                          subscribeLegionNotice(a, NOTICE, session.host.context, ROLE)
                        ).rejects.toBeInstanceOf(RoleNotHeldError);
                      });
                      if (independent) {
                        await premise("the independent OWN subscription", async () => {
                          const own = await session.tool("envoy_subscribe", { topics: [OWN] });
                          expect(own.details.registrationError).toBeUndefined();
                          expect(recordedTopics(session)).toContain(OWN);
                        });
                      }
                      Object.defineProperty(manager, "getBranch", {
                        configurable: true,
                        value: () => {
                          const entries = [...actual()];
                          for (const { at, entry } of [...recorded].reverse())
                            entries.splice(at, 0, entry);
                          return entries;
                        },
                      });
                      await withTopicWire(session, (calls) =>
                        body({
                          session,
                          a,
                          calls,
                          holders,
                          hold: (match) => {
                            const each = {
                              match,
                              arrived: false,
                              released: Promise.withResolvers<void>(),
                            };
                            held.push(each);
                            return {
                              arrived: () => each.arrived,
                              release: () => each.released.resolve(),
                            };
                          },
                          recordRole: (role) => {
                            recorded.push({
                              at: actual().length,
                              entry: custom("envoy-role-claim", { role }),
                            });
                          },
                          staleCapture: async (change) => {
                            lane.armed = true;
                            pushNatsStatus("reconnect");
                            try {
                              await settled(
                                "the reconnect registration at its capture",
                                lane.ready.promise
                              );
                              change();
                            } finally {
                              lane.gate.resolve();
                            }
                            await settled("the captured reconnect registration", lane.ended.promise);
                          },
                          start: () => session.host.start(),
                          stop: () => {
                            const shutdown = session.host.fixture.handlers.get("session_shutdown");
                            if (shutdown === undefined)
                              throw new Error("the extension has no shutdown hook");
                            return Promise.resolve(shutdown({}, session.host.context));
                          },
                        })
                      );
                    } finally {
                      for (const each of held) each.released.resolve();
                      Object.defineProperty(manager, "getBranch", {
                        configurable: true,
                        value: branch,
                      });
                      if (standIn !== undefined) globalThis.fetch = standIn;
                    }
                  },
                  {
                    firstID: a,
                    sessionFile: `/tmp/${a}.jsonl`,
                    transcripts: true,
                    rows: true,
                    reads: { [a]: rootRead },
                    records: { [a]: [roleRecord(ROLE)] },
                    drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                    start: async (host) => {
                      standIn = rowFetch();
                      globalThis.fetch = listener(standIn);
                      await host.start();
                      starting = false;
                    },
                  }
                ),
              topics
            );
          } finally {
            lane.gate.resolve();
            creating.mockRestore();
          }
        };

        const grantRole = async (
          root: UnansweredRoot,
          role: string
        ): Promise<TopicWireCall | undefined> => {
          const from = root.calls.length;
          const parked = await parkClaim(root.session, role);
          parked.release();
          const answer = await settled(`the explicit ${role} grant`, parked.claiming);
          const call = root.calls.slice(from).find(roleClaimOf(role));
          expect(answer.isError).not.toBe(true);
          expect(answer.details).toMatchObject({ role });
          expect(call?.body).toMatchObject({
            session_id: root.a,
            client_instance_id: expect.any(String),
          });
          expect(call?.body.soft).toBeUndefined();
          expect(call?.status).toBe(200);
          expect(call?.answer).toMatchObject({ session_id: root.a, topics: [roleSubjectOf(role)] });
          expect(root.holders.get(role)).toBe(root.a);
          return call;
        };

        for (const refusal of ["self-conflict", "foreign refusal"] as const) {
          test(
            `local opening obligation lifetime: a queued obsolete pass cannot lose the explicit grant: ${refusal}`,
            inRow(() =>
              withUnansweredRoot(
                `obsolete-pass-${refusal.replace(" ", "-")}`,
                { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [ROLE_TOPIC] },
                async (root) => {
                  const { session, a, calls, holders } = root;
                  const foreign = `${a}_foreign`;
                  const handBack = root.hold(removalOf(a, roleSubjectOf(REVIEWER)));
                  const pending: Promise<unknown>[] = [];
                  let regrant: ParkedRoleClaim | undefined;
                  try {
                    await premise("the first explicit REVIEWER grant", () =>
                      grantRole(root, REVIEWER)
                    );
                    const clockAt = session.host.timeline.now;
                    const passFrom = calls.length;
                    root.recordRole(ROLE);
                    let passSettled = false;
                    const passing = root.start().finally(() => {
                      passSettled = true;
                    });
                    pending.push(passing);
                    await premise("the pass's accepted registration and REVIEWER hand-back", async () => {
                      await until(
                        "the pass's REVIEWER hand-back or its end",
                        rowProbe(() => handBack.arrived() || passSettled)
                      );
                      expect(handBack.arrived()).toBe(true);
                      expect(
                        calls
                          .slice(passFrom)
                          .some((call) => registrationOf(a)(call) && call.status === 200)
                      ).toBe(true);
                      expect(calls.slice(passFrom).some(roleClaimOf(ROLE))).toBe(false);
                    });
                    const explicitFrom = calls.length;
                    const parked = await premise(
                      "the explicit REVIEWER claim reaches the listener while the hand-back waits",
                      () => parkClaim(session, REVIEWER)
                    );
                    regrant = parked;
                    pending.push(parked.claiming);
                    const explicit = calls.slice(explicitFrom).find(roleClaimOf(REVIEWER));
                    await premise("the explicit claim alone on the role lane", () => {
                      expect(explicit?.body).toMatchObject({
                        session_id: a,
                        client_instance_id: expect.any(String),
                      });
                      expect(explicit?.body.soft).toBeUndefined();
                      expect(explicit?.status).toBeUndefined();
                      expect(calls.slice(passFrom).some(roleClaimOf(ROLE))).toBe(false);
                    });
                    handBack.release();
                    await premise("one role-lane writer after the hand-back answers", async () => {
                      await until(
                        "REVIEWER's hand-back answer",
                        rowProbe(
                          () =>
                            calls.slice(passFrom).find(removalOf(a, roleSubjectOf(REVIEWER)))
                              ?.status !== undefined
                        )
                      );
                      await settle();
                      expect(
                        calls.slice(passFrom).find(removalOf(a, roleSubjectOf(REVIEWER)))?.status
                      ).toBe(200);
                      expect(holders.has(REVIEWER)).toBe(false);
                      expect(explicit?.status).toBeUndefined();
                      expect(calls.slice(passFrom).some(roleClaimOf(ROLE))).toBe(false);
                    });
                    if (refusal === "foreign refusal") holders.set(ROLE, foreign);
                    const entriesFrom = session.host.fixture.entries.length;
                    parked.release();
                    const regranted = await settled(
                      "the explicit REVIEWER claim's answer",
                      parked.claiming
                    );
                    await premise("the explicit REVIEWER grant landed", () => {
                      expect(regranted.isError).not.toBe(true);
                      expect(regranted.details).toMatchObject({ role: REVIEWER });
                      expect(explicit?.status).toBe(200);
                      expect(explicit?.answer).toMatchObject({
                        session_id: a,
                        topics: [roleSubjectOf(REVIEWER)],
                      });
                      expect(holders.get(REVIEWER)).toBe(a);
                      expect(session.host.fixture.entries.slice(entriesFrom)).toContainEqual(
                        expect.objectContaining({
                          customType: "envoy-role-claim",
                          data: expect.objectContaining({ role: REVIEWER }),
                        })
                      );
                    });
                    await settled("the obsolete pass", passing);
                    await premise("an obsolete ROLE claim only after the explicit answer", () => {
                      for (const old of calls.slice(passFrom).filter(roleClaimOf(ROLE))) {
                        expect(old.sentAt).toBeGreaterThan(
                          explicit?.answeredAt ?? Number.POSITIVE_INFINITY
                        );
                        expect(old.body).toMatchObject({ session_id: a, soft: true });
                        expect(old.status).toBe(409);
                        expect(old.answer).toMatchObject({
                          role: ROLE,
                          holder: refusal === "self-conflict" ? a : foreign,
                        });
                      }
                    });
                    await premise("one session, relay and clock, with OWN deliverable", async () => {
                      expect(session.host.timeline.now).toBe(clockAt);
                      expect(
                        calls
                          .slice(passFrom)
                          .every((call) => call.hostAtSend === a && call.hostAtAnswer === a)
                      ).toBe(true);
                      expect(natsState.controls.get(deliverSubject(a))?.active()).toBe(true);
                      expect(recordedTopics(session)).toContain(OWN);
                      expect((await session.followed()).includes(OWN)).toBe(true);
                      expect(await session.frame(OWN, `${a}-independent`)).toBe(1);
                    });
                    expect(holders.get(REVIEWER)).toBe(a);
                    const stopFrom = calls.length;
                    await settled("the real shutdown", root.stop());
                    expect(
                      calls.slice(stopFrom).find(removalOf(a, roleSubjectOf(REVIEWER)))
                    ).toMatchObject({
                      status: 200,
                      body: { session_id: a, client_instance_id: explicit?.body.client_instance_id },
                    });
                    expect(holders.has(REVIEWER)).toBe(false);
                  } finally {
                    handBack.release();
                    regrant?.release();
                    await settled(
                      "the row's pass and claims after their gates opened",
                      Promise.allSettled(pending)
                    ).catch(() => undefined);
                  }
                }
              )
            )
          );
        }

        test(
          "local opening obligation lifetime: a current pass self-conflict still establishes its role without a competing move",
          inRow(() =>
            withUnansweredRoot(
              "current-pass-self-conflict",
              { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [ROLE_TOPIC] },
              async (root) => {
                const { session, a, calls, holders } = root;
                const handBack = root.hold(removalOf(a, roleSubjectOf(REVIEWER)));
                const pending: Promise<unknown>[] = [];
                try {
                  await premise("the explicit REVIEWER grant", () => grantRole(root, REVIEWER));
                  const passFrom = calls.length;
                  root.recordRole(ROLE);
                  let passSettled = false;
                  const passing = root.start().finally(() => {
                    passSettled = true;
                  });
                  pending.push(passing);
                  await premise("the pass's accepted registration and REVIEWER hand-back", async () => {
                    await until(
                      "the pass's REVIEWER hand-back or its end",
                      rowProbe(() => handBack.arrived() || passSettled)
                    );
                    expect(handBack.arrived()).toBe(true);
                    expect(
                      calls
                        .slice(passFrom)
                        .some((call) => registrationOf(a)(call) && call.status === 200)
                    ).toBe(true);
                    expect(calls.slice(passFrom).some(roleClaimOf(ROLE))).toBe(false);
                  });
                  handBack.release();
                  await settled("the current pass", passing);
                  const claim = calls.slice(passFrom).find(roleClaimOf(ROLE));
                  expect(
                    calls.slice(passFrom).find(removalOf(a, roleSubjectOf(REVIEWER)))?.status
                  ).toBe(200);
                  expect(holders.has(REVIEWER)).toBe(false);
                  expect(claim?.body).toMatchObject({
                    session_id: a,
                    soft: true,
                    client_instance_id: expect.any(String),
                  });
                  expect(claim?.status).toBe(409);
                  expect(claim?.answer).toMatchObject({ role: ROLE, holder: a });
                  await subscribeLegionNotice(a, NOTICE, session.host.context, ROLE);
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    ownT: recordedTopics(session).includes(ROLE_TOPIC),
                    notice: (await session.followed()).includes(NOTICE),
                    frameT: await session.frame(ROLE_TOPIC, `${a}-current-T`),
                    frameOwn: await session.frame(OWN, `${a}-independent`),
                  }).toEqual({ liveT: true, ownT: false, notice: true, frameT: 1, frameOwn: 1 });
                  const stopFrom = calls.length;
                  await settled("the real shutdown", root.stop());
                  expect(calls.slice(stopFrom).find(removalOf(a, roleSubjectOf(ROLE)))).toMatchObject(
                    {
                      status: 200,
                      body: { session_id: a, client_instance_id: claim?.body.client_instance_id },
                    }
                  );
                  expect(holders.has(ROLE)).toBe(false);
                } finally {
                  handBack.release();
                  await settled(
                    "the row's pass after its gate opened",
                    Promise.allSettled(pending)
                  ).catch(() => undefined);
                }
              }
            )
          )
        );

        test(
          "local opening obligation lifetime: a replacement claim never sends with an abandoned queued claim's superseded session",
          inRow(() =>
            withEnvoyTimings({ heartbeatMs: 2_000, passDeadlineMs: 2_000 }, () =>
              withUnansweredRoot(
                "abandoned-claim-supersedes",
                { [ROLE]: [ROLE_TOPIC] },
                async (root) => {
                  const { session, a, calls, holders } = root;
                  const b = `${a}_b`;
                  const c = `${a}_c`;
                  const handBackOfA = removalOf(a, roleSubjectOf(ROLE));
                  const roleClaimsSince = (from: number) =>
                    calls.slice(from).filter(roleClaimOf(ROLE));
                  const unansweredSince = (from: number) =>
                    calls.slice(from).filter((call) => call.status === undefined);
                  const grant = await premise("the explicit ROLE grant at A", () =>
                    grantRole(root, ROLE)
                  );
                  const handBack = root.hold(handBackOfA);
                  const firstRead = root.hold(
                    (request) => request.method === "GET" && request.path === `/v1/interests/${b}`
                  );
                  const pending: Promise<unknown>[] = [];
                  const treeMoves: Promise<unknown>[] = [];
                  try {
                    const forkFrom = calls.length;
                    const claim = await onPassClock(async (clock) => {
                      let forked = false;
                      const forking = session.host.switchTo(b).finally(() => {
                        forked = true;
                      });
                      pending.push(forking);
                      await premise("the fork pass's held first read of B's row", () =>
                        clock.hold("B's first row read", firstRead.arrived)
                      );
                      // Each queued task's deadline counts from its own start, so the role move
                      // starts later than the fork pass for its queue slot to outlive that pass.
                      await clock.advance(1_000);
                      const moveFrom = calls.length;
                      pending.push(session.tool("envoy_role_set", { role: REVIEWER }));
                      await premise(
                        "the explicit REVIEWER grant whose hand-back of A's ROLE waits",
                        async () => {
                          await clock.hold("A's ROLE hand-back", handBack.arrived);
                          expect(calls.slice(moveFrom).find(roleClaimOf(REVIEWER))).toMatchObject({
                            body: { session_id: b, client_instance_id: grant?.body.client_instance_id },
                            status: 200,
                            hostAtSend: b,
                          });
                          expect(calls.slice(moveFrom).find(handBackOfA)?.status).toBeUndefined();
                          expect(holders.get(ROLE)).toBe(a);
                          expect(roleClaimsSince(forkFrom)).toEqual([]);
                          expect(forked).toBe(false);
                        }
                      );
                      await premise("the tree move back to a ROLE record", () =>
                        changeBranch(
                          session,
                          [...session.host.context.sessionManager.getEntries(), roleRecord(ROLE)],
                          treeMoves,
                          clock.hold
                        )
                      );
                      const treeFrom = calls.length;
                      firstRead.release();
                      const lineageRead = (): TopicWireCall | undefined => {
                        const registered = calls.findLastIndex(
                          (call, at) =>
                            at >= treeFrom && registrationOf(b)(call) && call.status === 200
                        );
                        if (registered < 0) return undefined;
                        return calls
                          .slice(registered + 1)
                          .find(
                            (call) =>
                              call.method === "GET" &&
                              call.path === `/v1/roles/${ROLE}` &&
                              call.status !== undefined
                          );
                      };
                      await premise(
                        "the fork pass's claim of ROLE superseding A, queued behind the hand-back",
                        async () => {
                          await clock.hold(
                            "B's settlement read of ROLE's holder",
                            () => lineageRead() !== undefined
                          );
                          await clock.turns(20, "the fork pass to queue its claim");
                          expect(lineageRead()).toMatchObject({
                            status: 200,
                            hostAtSend: b,
                            answer: { role: ROLE, holder: a },
                          });
                          expect(unansweredSince(treeFrom)).toEqual([]);
                          expect(roleClaimsSince(forkFrom)).toEqual([]);
                          expect(calls.find(handBackOfA)?.status).toBeUndefined();
                          expect(forked).toBe(false);
                        }
                      );
                      await clock.advance(1_000);
                      await premise("the abandoned fork pass, its claim still queued", async () => {
                        await clock.run("the fork switch after its pass was abandoned", forking);
                        await clock.run("the tree move's pass behind it", Promise.all(treeMoves));
                        expect(roleClaimsSince(forkFrom)).toEqual([]);
                        expect(calls.find(handBackOfA)?.status).toBeUndefined();
                      });
                      // A new visit lets a replacement pass decide while the abandoned pass's
                      // claim still waits in the role-move queue.
                      await premise("the switch to C", () =>
                        clock.run("the switch to C", session.host.switchTo(c, "new"))
                      );
                      const returnFrom = calls.length;
                      let returned = false;
                      const returning = session.host.switchTo(b, "resume").finally(() => {
                        returned = true;
                      });
                      pending.push(returning);
                      await premise(
                        "the replacement pass's own claim queued behind the old claim",
                        async () => {
                          await clock.hold("B's replacement registration", () =>
                            calls
                              .slice(returnFrom)
                              .some((call) => registrationOf(b)(call) && call.status === 200)
                          );
                          await clock.turns(20, "the replacement pass to queue its claim");
                          expect(returned).toBe(false);
                          expect(unansweredSince(returnFrom)).toEqual([]);
                          expect(roleClaimsSince(forkFrom)).toEqual([]);
                          expect(calls.find(handBackOfA)?.status).toBeUndefined();
                          expect(holders.get(ROLE)).toBe(a);
                        }
                      );
                      const releaseFrom = calls.length;
                      handBack.release();
                      const handedBack = await premise(
                        "A's answered hand-back and the replacement pass's end",
                        async () => {
                          await clock.run("the replacement pass after the hand-back", returning);
                          const answered = calls.find(handBackOfA);
                          expect(answered?.status).toBe(200);
                          return answered;
                        }
                      );
                      const sent = roleClaimsSince(releaseFrom);
                      expect(
                        sent
                          .filter((call) => call.body.previous_session_id !== undefined)
                          .map((call) => call.body)
                      ).toEqual([]);
                      expect(
                        sent.map((call) => ({
                          body: call.body,
                          status: call.status,
                          hostAtSend: call.hostAtSend,
                          afterHandBack:
                            call.sentAt > (handedBack?.answeredAt ?? Number.POSITIVE_INFINITY),
                        }))
                      ).toEqual([
                        {
                          body: {
                            session_id: b,
                            role: ROLE,
                            soft: true,
                            client_instance_id: grant?.body.client_instance_id,
                          },
                          status: 200,
                          hostAtSend: b,
                          afterHandBack: true,
                        },
                      ]);
                      return sent[0];
                    });
                    expect(holders.get(ROLE)).toBe(b);
                    const stopWarnings: string[] = [];
                    rowLogSink((entry) => {
                      if (entry.level === "warn") stopWarnings.push(entry.message);
                    });
                    const stopFrom = calls.length;
                    await settled("the real shutdown", root.stop());
                    expect(stopWarnings).not.toContain(
                      "envoy: the listener did not answer the release of the role claims in time"
                    );
                    expect(
                      calls.slice(stopFrom).find(removalOf(b, roleSubjectOf(ROLE)))
                    ).toMatchObject({
                      status: 200,
                      body: { session_id: b, client_instance_id: claim?.body.client_instance_id },
                    });
                    expect(holders.has(ROLE)).toBe(false);
                  } finally {
                    firstRead.release();
                    handBack.release();
                    await settled(
                      "the row's passes and moves after their gates opened",
                      Promise.allSettled([...pending, ...treeMoves])
                    ).catch(() => undefined);
                  }
                },
                { rootRead: "row", independent: false }
              )
            )
          )
        );

        const withholdReviewer = async (
          root: UnansweredRoot
        ): Promise<TopicWireCall | undefined> => {
          const { session, a, calls } = root;
          await premise("the stale capture of the old ROLE projection", async () => {
            const reads = session.answeredReads(a);
            const staleFrom = session.received.length;
            await root.staleCapture(() => root.recordRole(REVIEWER));
            expect(session.answeredReads(a)).toBe(reads);
            expect(
              registrationsOf(session, a, staleFrom).some((carried) =>
                carried.includes(ROLE_TOPIC)
              )
            ).toBe(false);
            expect({
              liveT: (await session.followed()).includes(ROLE_TOPIC),
              rowT: session.row(a).includes(ROLE_TOPIC),
            }).toEqual({ liveT: false, rowT: true });
          });
          return premise("the explicit REVIEWER grant withheld behind the owed T cleanup", async () => {
            const from = calls.length;
            const sentFrom = session.received.length;
            const grant = await grantRole(root, REVIEWER);
            expect({
              liveV: (await session.followed()).includes(REVIEWS),
              carriedV: registrationsOf(session, a, sentFrom).some((carried) =>
                carried.includes(REVIEWS)
              ),
              liveT: (await session.followed()).includes(ROLE_TOPIC),
              ownT: recordedTopics(session).includes(ROLE_TOPIC),
              rowT: session.row(a).includes(ROLE_TOPIC),
              removedT: calls.slice(from).some(removalOf(a, ROLE_TOPIC)),
            }).toEqual({
              liveV: false,
              carriedV: false,
              liveT: false,
              ownT: false,
              rowT: true,
              removedT: false,
            });
            return grant;
          });
        };

        const replacedOpening = async (root: UnansweredRoot): Promise<Record<string, unknown>> => {
          const { session, a } = root;
          return {
            rowT: session.row(a).includes(ROLE_TOPIC),
            liveT: (await session.followed()).includes(ROLE_TOPIC),
            ownT: recordedTopics(session).includes(ROLE_TOPIC),
            rowV: session.row(a).includes(REVIEWS),
            liveV: (await session.followed()).includes(REVIEWS),
            ownV: recordedTopics(session).includes(REVIEWS),
            ownOwn: recordedTopics(session).includes(OWN),
            frameT: await session.frame(ROLE_TOPIC, `${a}-old-T`),
            frameV: await session.frame(REVIEWS, `${a}-new-V`),
            frameOwn: await session.frame(OWN, `${a}-independent`),
          };
        };
        const REPLACED_OPENING = {
          rowT: false,
          liveT: false,
          ownT: false,
          rowV: true,
          liveV: true,
          ownV: false,
          ownOwn: true,
          frameT: 0,
          frameV: 1,
          frameOwn: 1,
        };

        test(
          "local opening obligation lifetime: automatic replacement waits for its outgoing projection cleanup",
          inRow(() =>
            withUnansweredRoot(
              "automatic-outgoing-cleanup",
              { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] },
              async (root) => {
                const { session, a, calls, holders } = root;
                const pending: Promise<unknown>[] = [];
                const gates: HeldCall[] = [];
                try {
                  const explicit = await withholdReviewer(root);
                  const firstCleanup = root.hold(removalOf(a, ROLE_TOPIC));
                  const handBack = root.hold(removalOf(a, roleSubjectOf(REVIEWER)));
                  gates.push(firstCleanup, handBack);
                  session.answerReads(a, "unknown");
                  root.recordRole(null);
                  const passFrom = calls.length;
                  const sentFrom = session.received.length;
                  let passSettled = false;
                  const passing = root.start().finally(() => {
                    passSettled = true;
                  });
                  pending.push(passing);
                  await premise("the pass's unknown row read reaches its T cleanup", async () => {
                    await until(
                      "the pass's prerequisite T cleanup or its end",
                      rowProbe(() => firstCleanup.arrived() || passSettled)
                    );
                    expect(firstCleanup.arrived()).toBe(true);
                    expect(
                      calls
                        .slice(passFrom)
                        .some((call) => call.path === `/v1/interests/${a}` && call.status === 503)
                    ).toBe(true);
                    expect(handBack.arrived()).toBe(false);
                    expect(calls.slice(passFrom).some(roleClaimOf(REVIEWER))).toBe(false);
                  });
                  firstCleanup.release();
                  const first = calls.slice(passFrom).find(removalOf(a, ROLE_TOPIC));
                  await premise(
                    "the completed T cleanup, a registration without role topics and REVIEWER's hand-back",
                    async () => {
                      await until(
                        "REVIEWER's hand-back or the pass's end",
                        rowProbe(() => handBack.arrived() || passSettled)
                      );
                      expect(first?.status).toBe(200);
                      expect(session.row(a)).not.toContain(ROLE_TOPIC);
                      const registered = registrationsOf(session, a, sentFrom);
                      expect(registered.length).toBeGreaterThan(0);
                      expect(
                        registered.some(
                          (carried) => carried.includes(ROLE_TOPIC) || carried.includes(REVIEWS)
                        )
                      ).toBe(false);
                      expect(
                        calls
                          .slice(passFrom)
                          .some((call) => registrationOf(a)(call) && call.status === 200)
                      ).toBe(true);
                      expect(handBack.arrived()).toBe(true);
                      expect(calls.slice(passFrom).some(roleClaimOf(REVIEWER))).toBe(false);
                    }
                  );
                  root.recordRole(REVIEWER);
                  const automatic = session.holdClaim();
                  const outgoing = root.hold(removalOf(a, ROLE_TOPIC));
                  gates.push(automatic, outgoing);
                  handBack.release();
                  const claims = await premise(
                    "one automatic REVIEWER claim after the completed T cleanup and hand-back",
                    async () => {
                      await until(
                        "the automatic REVIEWER claim or the pass's end",
                        rowProbe(() => automatic.arrived() || passSettled)
                      );
                      const sent = calls.slice(passFrom).filter(roleClaimOf(REVIEWER));
                      expect(automatic.arrived()).toBe(true);
                      expect(sent.length).toBe(1);
                      expect(sent[0]?.body).toMatchObject({
                        session_id: a,
                        soft: true,
                        client_instance_id: explicit?.body.client_instance_id,
                      });
                      expect(first?.answeredAt).toBeLessThan(
                        sent[0]?.sentAt ?? Number.NEGATIVE_INFINITY
                      );
                      expect(
                        calls.slice(passFrom).find(removalOf(a, roleSubjectOf(REVIEWER)))?.status
                      ).toBe(200);
                      expect(holders.has(REVIEWER)).toBe(false);
                      return sent;
                    }
                  );
                  automatic.release();
                  await until(
                    "the outgoing T cleanup or the pass's end",
                    rowProbe(() => outgoing.arrived() || passSettled)
                  );
                  if (!outgoing.arrived()) await settle();
                  const removalHeld = outgoing.arrived();
                  if (removalHeld) {
                    expect({
                      liveV: (await session.followed()).includes(REVIEWS),
                      acceptedV: calls
                        .slice(passFrom)
                        .some(
                          (call) => registrationCarrying(a, REVIEWS)(call) && call.status === 200
                        ),
                      frameV: await session.frame(REVIEWS, `${a}-during-outgoing-T`),
                    }).toEqual({ liveV: false, acceptedV: false, frameV: 0 });
                  }
                  outgoing.release();
                  await settled("the automatic replacement's pass", passing);
                  await until(
                    "REVIEWS admitted for the automatic hold",
                    rowProbe(async () => (await session.followed()).includes(REVIEWS))
                  );
                  await until(
                    "an accepted registration carrying REVIEWS",
                    rowProbe(() =>
                      calls
                        .slice(passFrom)
                        .some(
                          (call) => registrationCarrying(a, REVIEWS)(call) && call.status === 200
                        )
                    )
                  );
                  const removals = calls
                    .slice(passFrom)
                    .filter((call) => call !== first && removalOf(a, ROLE_TOPIC)(call));
                  const admissions = calls
                    .slice(passFrom)
                    .filter(
                      (call) => registrationCarrying(a, REVIEWS)(call) && call.status === 200
                    );
                  if (!removalHeld) expect(removals).toEqual([]);
                  for (const removal of removals) {
                    expect(
                      admissions.every(
                        (call) => call.sentAt > (removal.answeredAt ?? Number.POSITIVE_INFINITY)
                      )
                    ).toBe(true);
                  }
                  const own = await session.tool("envoy_subscribe", { topics: [OWN] });
                  expect(own.details.registrationError).toBeUndefined();
                  expect(await replacedOpening(root)).toEqual(REPLACED_OPENING);
                  const stopFrom = calls.length;
                  await settled("the real shutdown", root.stop());
                  expect(
                    calls.slice(stopFrom).find(removalOf(a, roleSubjectOf(REVIEWER)))
                  ).toMatchObject({
                    status: 200,
                    body: { session_id: a, client_instance_id: claims[0]?.body.client_instance_id },
                  });
                  expect(holders.has(REVIEWER)).toBe(false);
                } finally {
                  for (const gate of gates) gate.release();
                  await settled(
                    "the row's pass after its gates opened",
                    Promise.allSettled(pending)
                  ).catch(() => undefined);
                }
              },
              { rootRead: "row", independent: false }
            )
          )
        );

        test(
          "local opening obligation lifetime: explicit replacement keeps its existing cleanup semantics",
          inRow(() =>
            withUnansweredRoot(
              "explicit-outgoing-cleanup",
              { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] },
              async (root) => {
                const { session, a, calls, holders } = root;
                await withholdReviewer(root);
                session.answerReads(a, "unknown");
                root.recordRole(null);
                const passFrom = calls.length;
                await settled("the old pass", root.start());
                await premise(
                  "the old pass's completed T cleanup and REVIEWER hand-back without a claim",
                  () => {
                    expect(calls.slice(passFrom).find(removalOf(a, ROLE_TOPIC))?.status).toBe(200);
                    expect(
                      calls.slice(passFrom).find(removalOf(a, roleSubjectOf(REVIEWER)))?.status
                    ).toBe(200);
                    expect(calls.slice(passFrom).some(roleClaimOf(REVIEWER))).toBe(false);
                    expect(session.row(a)).not.toContain(ROLE_TOPIC);
                    expect(holders.has(REVIEWER)).toBe(false);
                  }
                );
                const grantFrom = calls.length;
                const granted = await session.tool("envoy_role_set", { role: REVIEWER });
                const grant = calls.slice(grantFrom).find(roleClaimOf(REVIEWER));
                expect(granted.isError).not.toBe(true);
                expect(granted.details).toMatchObject({
                  role: REVIEWER,
                  following: expect.arrayContaining([REVIEWS]),
                });
                expect(grant?.body.soft).toBeUndefined();
                expect(grant?.status).toBe(200);
                expect(
                  calls
                    .slice(grantFrom)
                    .some((call) => registrationCarrying(a, REVIEWS)(call) && call.status === 200)
                ).toBe(true);
                const own = await session.tool("envoy_subscribe", { topics: [OWN] });
                expect(own.details.registrationError).toBeUndefined();
                expect(await replacedOpening(root)).toEqual(REPLACED_OPENING);
                const stopFrom = calls.length;
                await settled("the real shutdown", root.stop());
                expect(
                  calls.slice(stopFrom).find(removalOf(a, roleSubjectOf(REVIEWER)))
                ).toMatchObject({
                  status: 200,
                  body: { session_id: a, client_instance_id: grant?.body.client_instance_id },
                });
                expect(holders.has(REVIEWER)).toBe(false);
              },
              { rootRead: "row", independent: false }
            )
          )
        );

        for (const mode of [
          "automatic replacement",
          "ended-hold readoption",
          "in-flight grant",
          "plain relay",
          "child relay control",
        ] as const) {
          const timings =
            mode === "ended-hold readoption" ? { heartbeatMs: 1_000, passDeadlineMs: 1_000 } : {};
          test(
            `local opening root lifetime: cleanup gates replacement effects: ${mode}`,
            inRow(() =>
              withEnvoyTimings(timings, async () => {
                const query = `root-cleanup-${mode.replaceAll(" ", "-")}`;
                const a = `ses_${query.replaceAll("-", "_")}`;
                const gate = Promise.withResolvers<void>();
                const ready = Promise.withResolvers<void>();
                const ended = Promise.withResolvers<void>();
                let armed = false;
                const realLane = registrationLanes.registrationLane;
                const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
                  (options) =>
                    realLane({
                      ...options,
                      register: async (sent) => {
                        if (!armed) return options.register(sent);
                        armed = false;
                        ready.resolve();
                        await gate.promise;
                        try {
                          return await options.register(sent);
                        } finally {
                          ended.resolve();
                        }
                      },
                    })
                );
                try {
                  await withRoleTopic(
                    () =>
                      withToolTopics(
                        query,
                        (session) =>
                          withTopicWire(session, async (calls) => {
                            const own = await session.tool("envoy_subscribe", { topics: [OTHER] });
                            expect(own.details.registrationError).toBeUndefined();
                            expect(recordedTopics(session)).toContain(OTHER);
                            expect(session.row(a)).toContain(REVIEWS);
                            expect((await session.followed()).includes(REVIEWS)).toBe(true);
                            expect(await session.frame(REVIEWS, `${a}-initial-V`)).toBe(1);
                            expect(recordedTopics(session)).not.toContain(REVIEWS);
                            expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                            await expect(
                              subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER)
                            ).rejects.toBeInstanceOf(RoleNotHeldError);
                            const childFrames: string[] = [];
                            if (mode === "child relay control") {
                              const relay = resolveSubagentTopicRelay(
                                `/tmp/${a}/Scout.jsonl`,
                                "ses_child"
                              );
                              if (relay === undefined)
                                throw new Error("the parent has no child relay");
                              const child: SubagentTopicTarget = {
                                topics: new Map(),
                                open: () => true,
                                deliver: (frame) => {
                                  childFrames.push(frame.subject);
                                },
                              };
                              const accepted = await relay.subscribe(child, [REVIEWS]);
                              expect(accepted.refused).toEqual([]);
                              expect(accepted.answer.topics).toContain(REVIEWS);
                              expect(child.topics.has(REVIEWS)).toBe(true);
                              expect(recordedTopics(session)).not.toContain(REVIEWS);
                            }
                            let pendingGrant: ParkedRoleClaim | undefined;
                            if (mode === "ended-hold readoption") {
                              await onPassClock(async (clock) => {
                                const from = calls.length;
                                const claim = session.holdClaim();
                                const claiming = session.tool("envoy_role_set", { role: REVIEWER });
                                try {
                                  await clock.hold("the claim before its deadline", claim.arrived);
                                  const abandoned = claiming.then(
                                    (answer) => ({ error: answer.isError === true }),
                                    () => ({ error: true })
                                  );
                                  expect(
                                    await clock.stepping(
                                      "the abandoned granting claim",
                                      abandoned,
                                      1_100
                                    )
                                  ).toEqual({ error: true });
                                  expect(
                                    calls.slice(from).find((call) => call.path === "/v1/roles/set")
                                      ?.status
                                  ).toBeUndefined();
                                  claim.release();
                                  await clock.hold("the late actual grant answer", () =>
                                    calls
                                      .slice(from)
                                      .some(
                                        (call) =>
                                          call.path === "/v1/roles/set" && call.status === 200
                                      )
                                  );
                                  expect(
                                    calls.slice(from).find((call) => call.path === "/v1/roles/set")
                                      ?.answer
                                  ).toMatchObject({
                                    session_id: a,
                                    topics: [`notifications.role.${REVIEWER}`],
                                  });
                                  await clock.run(
                                    "the ended grant's public no-hold check",
                                    expect(
                                      subscribeLegionNotice(
                                        a,
                                        NOTICE,
                                        session.host.context,
                                        REVIEWER
                                      )
                                    ).rejects.toBeInstanceOf(RoleNotHeldError)
                                  );
                                } finally {
                                  claim.release();
                                  await claiming.catch(() => undefined);
                                }
                              });
                            } else if (mode === "in-flight grant") {
                              pendingGrant = await parkClaim(session, REVIEWER);
                            }
                            const previous = rowFetch();
                            let fail = true;
                            let attempted = false;
                            const manager = session.host.context.sessionManager;
                            const branch = manager.getBranch;
                            let changed = false;
                            Object.defineProperty(manager, "getBranch", {
                              configurable: true,
                              value: () =>
                                changed ? [roleRecord(REVIEWER)] : (branch?.call(manager) ?? []),
                            });
                            globalThis.fetch = standInFetch(async (input, init) => {
                              const request =
                                typeof init?.body === "string" ? JSON.parse(init.body) : {};
                              if (
                                new URL(input.toString()).pathname ===
                                  "/v1/interests/unsubscribe" &&
                                request.session_id === a &&
                                request.topics?.includes(REVIEWS)
                              ) {
                                attempted = true;
                                if (fail)
                                  return Response.json(
                                    { error: "cleanup not applied" },
                                    { status: 400 }
                                  );
                              }
                              return previous(input, init);
                            });
                            let releaseAutomatic: (() => void) | undefined;
                            let passing: Promise<unknown> | undefined;
                            try {
                              session.answerHolders({ [ROLE]: a, [REVIEWER]: a });
                              const from = session.received.length;
                              const captureReads = session.answeredReads(a);
                              const debtFrom = calls.length;
                              armed = true;
                              pushNatsStatus("reconnect");
                              await ready.promise;
                              changed = true;
                              gate.resolve();
                              await ended.promise;
                              expect(session.answeredReads(a)).toBe(captureReads);
                              expect(attempted).toBe(false);
                              expect(recordedTopics(session)).toContain(OTHER);
                              expect(await session.frame(OTHER, `${a}-capture-independent`)).toBe(
                                1
                              );
                              if (mode === "plain relay" || mode === "child relay control") {
                                expect((await session.followed()).includes(REVIEWS)).toBe(false);
                                expect(await session.frame(REVIEWS, `${a}-before-recovery`)).toBe(
                                  0
                                );
                                expect(childFrames).toEqual(
                                  mode === "child relay control" ? [REVIEWS] : []
                                );
                                expect(session.answeredReads(a)).toBe(captureReads);
                                return;
                              }
                              const automatic = session.holdClaim();
                              releaseAutomatic = automatic.release;
                              let passSettled = false;
                              passing = session.host.switchTo(a).then(() => {
                                passSettled = true;
                              });
                              if (mode === "in-flight grant") {
                                await until(
                                  "failed V cleanup before the in-flight grant lands",
                                  rowProbe(() => attempted)
                                );
                                expect(session.row(a)).toContain(REVIEWS);
                                if (pendingGrant === undefined)
                                  throw new Error("the in-flight claim was not parked");
                                pendingGrant.release();
                                expect((await pendingGrant.claiming).isError).not.toBe(true);
                                expect(
                                  calls.find(
                                    (call) =>
                                      call.path === "/v1/roles/set" &&
                                      call.body.session_id === a &&
                                      call.body.role === REVIEWER &&
                                      call.status === 200
                                  )?.answer
                                ).toMatchObject({
                                  session_id: a,
                                  topics: [`notifications.role.${REVIEWER}`],
                                });
                              }
                              await until(
                                "the cleanup-gated pass or its forbidden automatic claim",
                                rowProbe(() => passSettled || automatic.arrived())
                              );
                              expect(attempted).toBe(true);
                              expect(session.row(a)).toContain(REVIEWS);
                              expect(
                                calls
                                  .slice(debtFrom)
                                  .some(
                                    (call) =>
                                      call.path === "/v1/interests/unsubscribe" &&
                                      Array.isArray(call.body.topics) &&
                                      call.body.topics.includes(REVIEWS) &&
                                      call.status === 200
                                  )
                              ).toBe(false);
                              if (mode === "ended-hold readoption")
                                expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                              expect(automatic.arrived()).toBe(false);
                              await passing;
                              expect(
                                session.received
                                  .slice(from)
                                  .some((call) => call.topics.includes(ROLE_TOPIC))
                              ).toBe(false);
                              expect({
                                liveT: (await session.followed()).includes(ROLE_TOPIC),
                                ownT: recordedTopics(session).includes(ROLE_TOPIC),
                                ownOther: recordedTopics(session).includes(OTHER),
                                frameT: await session.frame(ROLE_TOPIC, `${a}-cleanup-owed`),
                                frameOther: await session.frame(OTHER, `${a}-owed-independent`),
                              }).toEqual({
                                liveT: false,
                                ownT: false,
                                ownOther: true,
                                frameT: 0,
                                frameOther: 1,
                              });
                              fail = false;
                              automatic.release();
                              const retryFrom = calls.length;
                              await session.host.switchTo(a);
                              const removed = calls
                                .slice(retryFrom)
                                .find(
                                  (call) =>
                                    call.path === "/v1/interests/unsubscribe" &&
                                    Array.isArray(call.body.topics) &&
                                    call.body.topics.includes(REVIEWS) &&
                                    call.status === 200
                                );
                              const replacement = calls
                                .slice(retryFrom)
                                .find(
                                  (call) =>
                                    call.path === "/v1/interests/subscribe" &&
                                    Array.isArray(call.body.topics) &&
                                    call.body.topics.includes(ROLE_TOPIC)
                                );
                              expect(removed).toBeDefined();
                              expect(replacement).toBeDefined();
                              expect(removed?.answeredAt).toBeLessThan(replacement?.sentAt ?? 0);
                              expect(session.row(a)).not.toContain(REVIEWS);
                              expect(session.row(a)).toContain(ROLE_TOPIC);
                              expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                              expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                              expect(recordedTopics(session)).toContain(OTHER);
                              expect(await session.frame(REVIEWS, `${a}-old-V`)).toBe(0);
                              expect(await session.frame(ROLE_TOPIC, `${a}-new-T`)).toBe(1);
                              expect(await session.frame(OTHER, `${a}-independent`)).toBe(1);
                              if (mode === "in-flight grant") {
                                const handBackFrom = calls.length;
                                const moved = await parkClaim(session, "legion-worker");
                                moved.release();
                                expect((await moved.claiming).isError).not.toBe(true);
                                expect(
                                  calls
                                    .slice(handBackFrom)
                                    .find(
                                      (call) =>
                                        call.path === "/v1/interests/unsubscribe" &&
                                        Array.isArray(call.body.topics) &&
                                        call.body.topics.includes(`notifications.role.${REVIEWER}`)
                                    )?.status
                                ).toBe(200);
                              }
                            } finally {
                              gate.resolve();
                              pendingGrant?.release();
                              releaseAutomatic?.();
                              await Promise.allSettled([passing, pendingGrant?.claiming]);
                              globalThis.fetch = previous;
                              Object.defineProperty(manager, "getBranch", {
                                configurable: true,
                                value: branch,
                              });
                            }
                          }),
                        {
                          firstID: a,
                          sessionFile: `/tmp/${a}.jsonl`,
                          transcripts: true,
                          rows: true,
                          claims: "409self",
                          records: { [a]: [roleRecord(ROLE)] },
                          drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                        }
                      ),
                    { [ROLE]: [REVIEWS], [REVIEWER]: [ROLE_TOPIC] }
                  );
                } finally {
                  gate.resolve();
                  creating.mockRestore();
                }
              })
            )
          );
        }

        test(
          "local opening root lifetime: stale capture releases the lane before child cleanup and later registration",
          inRow(async () => {
            const a = "ses_root_child_cycle";
            const gate = Promise.withResolvers<void>();
            const ready = Promise.withResolvers<void>();
            const ended = Promise.withResolvers<void>();
            let armed = false;
            const restorables: { mockRestore(): void }[] = [];
            const realLane = registrationLanes.registrationLane;
            const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
              (options) => {
                const lane = realLane(options);
                const register = lane.register;
                restorables.push(
                  spyOn(lane, "register").mockImplementation((own) => {
                    if (!armed || own === undefined) return register(own);
                    armed = false;
                    return register({
                      ...own,
                      send: async (sent) => {
                        ready.resolve();
                        await gate.promise;
                        try {
                          return await own.send(sent);
                        } finally {
                          ended.resolve();
                        }
                      },
                    });
                  })
                );
                return lane;
              }
            );
            try {
              await withRoleTopic(() =>
                withToolTopics(
                  "root-child-cycle",
                  async (session) => {
                    const relay = resolveSubagentTopicRelay(`/tmp/${a}/Scout.jsonl`, "ses_child");
                    if (relay === undefined) throw new Error("no parent relay");
                    const child: SubagentTopicTarget = {
                      topics: new Map(),
                      open: () => true,
                      deliver: () => undefined,
                    };
                    await relay.subscribe(child, [CHILD]);
                    expect(session.row(a)).toContain(CHILD);
                    expect(recordedTopics(session)).not.toContain(CHILD);
                    expect(
                      newestReplayState(session.host.context.sessionManager.getEntries())
                        ?.unfollowed
                    ).toContain(CHILD);
                    const manager = session.host.context.sessionManager;
                    const branch = manager.getBranch;
                    let changed = false;
                    Object.defineProperty(manager, "getBranch", {
                      configurable: true,
                      value: () =>
                        changed ? [roleRecord(REVIEWER)] : (branch?.call(manager) ?? []),
                    });
                    try {
                      await onPassClock(async (clock) => {
                        armed = true;
                        const pass = session.host.switchTo(a);
                        await clock.run("the in-flight pass registration", ready.promise);
                        changed = true;
                        const removed = relay.unsubscribe(child, [CHILD]);
                        expect(child.topics.has(CHILD)).toBe(false);
                        expect(session.row(a)).toContain(CHILD);
                        gate.resolve();
                        await clock.run(
                          "the stale send and dependent child cleanup",
                          Promise.all([ended.promise, removed, pass])
                        );
                      });
                      expect(session.row(a)).not.toContain(CHILD);
                      await session.host.switchTo(a);
                      expect(session.received.at(-1)?.topics).not.toContain(CHILD);
                    } finally {
                      gate.resolve();
                      Object.defineProperty(manager, "getBranch", {
                        configurable: true,
                        value: branch,
                      });
                    }
                  },
                  {
                    firstID: a,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    sessionFile: `/tmp/${a}.jsonl`,
                    records: { [a]: [roleRecord(ROLE)] },
                  }
                )
              );
            } finally {
              gate.resolve();
              creating.mockRestore();
              for (const restore of restorables) restore.mockRestore();
            }
          })
        );

        for (const row of [
          {
            name: "addressed other-holder refusal",
            refusal: true,
            independent: false,
            kept: false,
          },
          { name: "no addressed decision control", refusal: false, independent: false, kept: true },
          {
            name: "independent T survives refusal control",
            refusal: true,
            independent: true,
            kept: true,
          },
        ] as const) {
          test(
            `local opening lifetime: unavailable-row refusal retires only addressed proof: ${row.name}`,
            inRow(() =>
              withOpeningPair(
                `addressed-opening-refusal-${row.refusal}-${row.independent}`,
                async (session, a, b) => {
                  const previous = rowFetch();
                  let refusing = row.refusal;
                  globalThis.fetch = standInFetch(async (input, init) => {
                    const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                    if (
                      refusing &&
                      new URL(input.toString()).pathname === "/v1/roles/set" &&
                      request.session_id === a &&
                      request.role === ROLE &&
                      request.soft === true
                    ) {
                      return Response.json(
                        { error: "role held by another session", role: ROLE, holder: `${a}_other` },
                        { status: 409 }
                      );
                    }
                    return previous(input, init);
                  });
                  try {
                    await withTopicWire(session, async (calls) => {
                      session.answerReads(a, "unknown");
                      session.answerHolders({ [ROLE]: `${a}_other`, [REVIEWER]: b });
                      const decisionFrom = calls.length;
                      await session.host.switchTo(a, "resume");
                      expect(
                        calls
                          .slice(decisionFrom)
                          .some((call) => call.path === `/v1/interests/${a}` && call.status === 503)
                      ).toBe(true);
                      expect(
                        calls
                          .slice(decisionFrom)
                          .find((call) => call.path === `/v1/roles/${ROLE}` && call.status === 200)
                          ?.answer
                      ).toMatchObject({ role: ROLE, holder: `${a}_other` });
                      const refusal = calls
                        .slice(decisionFrom)
                        .find(
                          (call) =>
                            call.path === "/v1/roles/set" &&
                            call.body.session_id === a &&
                            call.body.role === ROLE &&
                            call.body.soft === true &&
                            call.status === 409
                        );
                      expect(refusal?.answer).toMatchObject({
                        role: ROLE,
                        holder: row.refusal ? `${a}_other` : a,
                      });
                      refusing = false;
                      await session.host.switchTo(b, "resume");
                      session.answerReads(a, [agent(a), ROLE_TOPIC, OWN]);
                      session.answerHolders("unknown");
                      const from = session.received.length;
                      const callFrom = calls.length;
                      const first = session.hold(agent(a));
                      const returning = session.host.switchTo(a, "resume");
                      try {
                        await until(
                          "the later complete-row return before any role claim",
                          rowProbe(() => first.at() >= 0)
                        );
                        expect(
                          calls
                            .slice(callFrom)
                            .find(
                              (call) => call.path === `/v1/interests/${a}` && call.status === 200
                            )?.answer
                        ).toMatchObject({ session_id: a, topics: [agent(a), ROLE_TOPIC, OWN] });
                        expect(
                          calls
                            .slice(callFrom)
                            .some(
                              (call) => call.path === `/v1/roles/${ROLE}` && call.status === 503
                            )
                        ).toBe(true);
                        expect(
                          calls.slice(callFrom).some((call) => call.path === "/v1/roles/set")
                        ).toBe(false);
                        expect({
                          firstT: registrationsOf(session, a, from)[0]?.includes(ROLE_TOPIC),
                          firstV: registrationsOf(session, a, from)[0]?.includes(REVIEWS),
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                          ownU: recordedTopics(session).includes(OWN),
                        }).toEqual({
                          firstT: row.kept,
                          firstV: false,
                          liveT: row.kept,
                          ownT: row.independent,
                          ownU: true,
                        });
                      } finally {
                        first.release();
                        await returning;
                      }
                      await session.reconnect();
                      const wire = registrationsOf(session, a, from);
                      expect(wire[0]).toContain(OWN);
                      expect(
                        wire.every(
                          (topics) =>
                            topics.includes(ROLE_TOPIC) === row.kept &&
                            topics.includes(OWN) &&
                            !topics.includes(REVIEWS)
                        )
                      ).toBe(true);
                      expect({
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        frameT: await session.frame(ROLE_TOPIC, `${a}-settled-T`),
                        frameU: await session.frame(OWN, `${a}-settled-U`),
                      }).toEqual({
                        ownT: row.independent,
                        liveT: row.kept,
                        frameT: row.kept ? 1 : 0,
                        frameU: 1,
                      });
                      session.answerReads(b, [agent(b), REVIEWS]);
                      session.answerHolders("unknown");
                      const bFrom = session.received.length;
                      await session.host.switchTo(b, "resume");
                      expect(registrationsOf(session, b, bFrom)[0]).toContain(REVIEWS);
                      expect({
                        liveV: (await session.followed()).includes(REVIEWS),
                        ownV: recordedTopics(session).includes(REVIEWS),
                        frameV: await session.frame(REVIEWS, `${b}-survives`),
                      }).toEqual({ liveV: true, ownV: false, frameV: 1 });
                      await session.host.switchTo(a, "resume");
                      const grantFrom = calls.length;
                      const later = await parkClaim(session, ROLE);
                      later.release();
                      await later.claiming;
                      expect(
                        calls
                          .slice(grantFrom)
                          .find((call) => call.path === "/v1/roles/set" && call.status === 200)
                          ?.answer
                      ).toMatchObject({ session_id: a });
                      const laterFrom = session.received.length;
                      await session.reconnect();
                      expect(registrationsOf(session, a, laterFrom)[0]).toContain(ROLE_TOPIC);
                      expect(await session.frame(ROLE_TOPIC, `${a}-later-valid`)).toBe(1);
                    });
                  } finally {
                    globalThis.fetch = previous;
                  }
                },
                { independentT: row.independent }
              )
            )
          );
        }

        for (const row of [
          { name: "fresh parent removal with surviving child", removal: "fresh", kept: false },
          { name: "stale replay control", removal: "stale", kept: true },
          { name: "opening-kept ordinary unsubscribe control", removal: "unsubscribe", kept: true },
        ] as const) {
          test(
            `local opening lifetime: accepted replay narrows parent proof without child cancellation: ${row.name}`,
            inRow(() =>
              withOpeningPair(
                `addressed-opening-removal-${row.removal}`,
                async (session, a, b, calls) => {
                  session.answerHolders("unknown");
                  session.answerReads(a, [agent(a), ROLE_TOPIC, OWN]);
                  const restoredFrom = session.received.length;
                  await session.host.switchTo(a, "resume");
                  expect(registrationsOf(session, a, restoredFrom)[0]).toContain(ROLE_TOPIC);
                  expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                  const relay = resolveSubagentTopicRelay(`/tmp/${a}/Scout.jsonl`, "ses_child");
                  if (relay === undefined) throw new Error("the parent has no child topic relay");
                  const childFrames: string[] = [];
                  const child: SubagentTopicTarget = {
                    topics: new Map(),
                    open: () => true,
                    deliver: (frame) => {
                      childFrames.push(frame.subject);
                    },
                  };
                  const childAnswer = await relay.subscribe(child, [ROLE_TOPIC]);
                  expect({
                    added: childAnswer.added,
                    refused: childAnswer.refused,
                    acceptedT: childAnswer.answer.topics.includes(ROLE_TOPIC),
                    childT: child.topics.has(ROLE_TOPIC),
                    rowT: session.row(a).includes(ROLE_TOPIC),
                  }).toEqual({
                    added: [ROLE_TOPIC],
                    refused: [],
                    acceptedT: true,
                    childT: true,
                    rowT: true,
                  });
                  const fresh: { readonly topic: string; readonly accepted: boolean }[] = [];
                  const completed = Promise.withResolvers<void>();
                  const realClose = deliveryLedger.closeReplayedRemoval;
                  const closing = spyOn(deliveryLedger, "closeReplayedRemoval").mockImplementation(
                    async (frame, host) => {
                      const result = await realClose(frame, {
                        ...host,
                        relay:
                          host.relay === undefined
                            ? undefined
                            : {
                                followedBefore: (topic, at) => {
                                  const accepted = host.relay?.followedBefore(topic, at) ?? false;
                                  fresh.push({ topic, accepted });
                                  return accepted;
                                },
                              },
                      });
                      completed.resolve();
                      return result;
                    }
                  );
                  try {
                    const removalFrom = calls.length;
                    if (row.removal === "unsubscribe") {
                      const answer = await session.tool("envoy_unsubscribe", {
                        topics: [ROLE_TOPIC],
                      });
                      expect({
                        removed: answer.details.removed,
                        kept: answer.details.kept,
                        error: answer.details.registrationError,
                      }).toEqual({ removed: [], kept: [ROLE_TOPIC], error: undefined });
                      expect(fresh).toEqual([]);
                    } else {
                      session.removal(
                        ROLE_TOPIC,
                        row.removal === "fresh" ? new Date() : new Date(Date.now() - 120_000)
                      );
                      await settled(
                        "the addressed replay's real freshness gate",
                        completed.promise
                      );
                      await until(
                        "the addressed replay's done answer",
                        rowProbe(() =>
                          natsState.published.some(
                            (published) =>
                              published.subject.startsWith(
                                `_INBOX.removal.addressed-opening-removal-${row.removal}.`
                              ) && new TextDecoder().decode(published.data) === "done"
                          )
                        )
                      );
                      expect(fresh).toEqual([
                        { topic: ROLE_TOPIC, accepted: row.removal === "fresh" },
                      ]);
                    }
                    expect(
                      calls
                        .slice(removalFrom)
                        .filter(
                          (call) =>
                            call.path === "/v1/interests/unsubscribe" &&
                            Array.isArray(call.body.topics) &&
                            call.body.topics.includes(ROLE_TOPIC)
                        )
                    ).toEqual([]);
                    await session.reconnect();
                    expect(registrationsOf(session, a, restoredFrom)[0]).toContain(OWN);
                    const childBefore = childFrames.length;
                    expect(await session.frame(ROLE_TOPIC, `${a}-child-still-held`)).toBe(
                      row.kept ? 1 : 0
                    );
                    expect(childFrames.slice(childBefore)).toEqual([ROLE_TOPIC]);
                    expect({
                      parentT: (await session.followed()).includes(ROLE_TOPIC),
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      childT: child.topics.has(ROLE_TOPIC),
                      rowT: session.row(a).includes(ROLE_TOPIC),
                      frameU: await session.frame(OWN, `${a}-independent-U`),
                    }).toEqual({
                      parentT: row.kept,
                      ownT: false,
                      childT: true,
                      rowT: true,
                      frameU: 1,
                    });
                    await session.host.switchTo(b, "resume");
                    session.answerReads(a, [agent(a), ROLE_TOPIC, OWN]);
                    session.answerHolders("unknown");
                    const from = session.received.length;
                    const callFrom = calls.length;
                    const first = session.hold(agent(a));
                    const returning = session.host.switchTo(a, "resume");
                    try {
                      await until(
                        "the parent return before any new claim",
                        rowProbe(() => first.at() >= 0)
                      );
                      expect(
                        calls.slice(callFrom).some((call) => call.path === "/v1/roles/set")
                      ).toBe(false);
                      expect({
                        firstT: registrationsOf(session, a, from)[0]?.includes(ROLE_TOPIC),
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        ownU: recordedTopics(session).includes(OWN),
                      }).toEqual({
                        firstT: row.kept,
                        liveT: row.kept,
                        ownT: false,
                        ownU: true,
                      });
                    } finally {
                      first.release();
                      await returning;
                    }
                    await session.reconnect();
                    const wire = registrationsOf(session, a, from);
                    expect(wire[0]).toContain(OWN);
                    expect(
                      wire.every(
                        (topics) =>
                          topics.includes(ROLE_TOPIC) === row.kept &&
                          topics.includes(OWN) &&
                          !topics.includes(REVIEWS)
                      )
                    ).toBe(true);
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      frameT: await session.frame(ROLE_TOPIC, `${a}-returned-T`),
                      frameU: await session.frame(OWN, `${a}-returned-U`),
                    }).toEqual({
                      liveT: row.kept,
                      ownT: false,
                      frameT: row.kept ? 1 : 0,
                      frameU: 1,
                    });
                    session.answerReads(b, [agent(b), REVIEWS]);
                    session.answerHolders("unknown");
                    await session.host.switchTo(b, "resume");
                    expect(await session.frame(REVIEWS, `${b}-unrelated-V`)).toBe(1);
                  } finally {
                    closing.mockRestore();
                  }
                }
              )
            )
          );
        }

        for (const row of [
          { name: "failed cleanup answers after abandonment", late: true },
          { name: "still-current failed cleanup retries actual V deletion", late: false },
        ] as const) {
          test(
            `local opening lifetime: failed cleanup cannot spend another visit's recovery: ${row.name}`,
            inRow(() =>
              withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, () =>
                withOpeningPair(
                  `opening-cleanup-lifetime-${row.late}`,
                  async (session, newer, old, calls) => {
                    const independent = await session.tool("envoy_subscribe", { topics: [OTHER] });
                    expect(independent.details.registrationError).toBeUndefined();
                    expect(recordedTopics(session)).toContain(OTHER);
                    expect(session.row(old)).toEqual(expect.arrayContaining([REVIEWS, OTHER]));
                    const c = `${old}_parked`;
                    const parked = Promise.withResolvers<void>();
                    const cleanup = Promise.withResolvers<void>();
                    const previous = rowFetch();
                    let failed = true;
                    let cleanupStarted = false;
                    let failedAnswer = false;
                    globalThis.fetch = standInFetch(async (input, init) => {
                      const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                      if (
                        failed &&
                        new URL(input.toString()).pathname === "/v1/interests/unsubscribe" &&
                        request.session_id === old &&
                        Array.isArray(request.topics) &&
                        request.topics.includes(REVIEWS)
                      ) {
                        cleanupStarted = true;
                        await cleanup.promise;
                        failedAnswer = true;
                        return Response.json({ error: "cleanup rejected" }, { status: 400 });
                      }
                      return previous(input, init);
                    });
                    const pending: Promise<unknown>[] = [];
                    let releaseFirst: (() => void) | undefined;
                    try {
                      await onPassClock(async (clock) => {
                        session.answerReads(c, "row", parked.promise);
                        pending.push(session.host.switchTo(c, "new"));
                        await clock.hold("C's unanswered row read", () =>
                          calls.some(
                            (call) =>
                              call.path === `/v1/interests/${c}` && call.status === undefined
                          )
                        );
                        session.host.moveTo(old);
                        await changeBranch(
                          session,
                          [...session.host.context.sessionManager.getEntries(), roleRecord(ROLE)],
                          pending,
                          clock.hold
                        );
                        session.answerReads(old, "row");
                        session.answerHolders({ [ROLE]: old, [REVIEWER]: old });
                        parked.resolve();
                        await clock.hold(
                          "the unapplied old-opening V cleanup",
                          () => cleanupStarted
                        );
                        expect(session.row(old)).toContain(REVIEWS);
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                        const failureFrom = session.received.length;
                        if (row.late) {
                          await clock.advance(1_000);
                          await clock.run(
                            "the abandoned cleanup pass to release the queue",
                            Promise.all(pending)
                          );
                          session.answerReads(newer, "unknown");
                          session.answerHolders("unknown");
                          const unknownFrom = calls.length;
                          const first = session.hold(agent(newer));
                          releaseFirst = first.release;
                          const returning = session.host.switchTo(newer, "resume");
                          pending.push(returning);
                          await clock.hold("the newer visit's unknown row answer", () =>
                            calls
                              .slice(unknownFrom)
                              .some(
                                (call) =>
                                  call.path === `/v1/interests/${newer}` && call.status === 503
                              )
                          );
                          await clock.stepping(
                            "the newer visit's first payload before settlement",
                            clock.wait(
                              "the newer visit's held first payload",
                              () => first.at() >= 0
                            ),
                            900,
                            25
                          );
                          expect(
                            calls
                              .slice(unknownFrom)
                              .some(
                                (call) =>
                                  call.path === `/v1/interests/${newer}` && call.status === 503
                              )
                          ).toBe(true);
                          expect({
                            rowLater: session.row(newer).includes(LATER),
                            liveLater: (await session.followed()).includes(LATER),
                            ownLater: recordedTopics(session).includes(LATER),
                            ownU: recordedTopics(session).includes(OWN),
                          }).toEqual({
                            rowLater: true,
                            liveLater: false,
                            ownLater: false,
                            ownU: true,
                          });
                          cleanup.resolve();
                          await clock.hold(
                            "the expired cleanup's failed response",
                            () => failedAnswer
                          );
                          await settle();
                          expect(session.host.context.sessionManager.getSessionId()).toBe(newer);
                          expect(session.row(old)).toEqual(
                            expect.arrayContaining([REVIEWS, OTHER])
                          );
                          first.release();
                          await clock.stepping(
                            "the newer visit's first failed recovery pass",
                            returning,
                            900,
                            25
                          );
                          session.answerReads(newer, "row");
                          session.answerHolders({ [ROLE]: newer });
                          const retryFrom = calls.length;
                          const from = session.received.length;
                          await clock.run(
                            "the newer visit's later recovery",
                            session.host.switchTo(newer)
                          );
                          expect(
                            calls
                              .slice(retryFrom)
                              .find(
                                (call) =>
                                  call.path === `/v1/interests/${newer}` && call.status === 200
                              )?.answer
                          ).toMatchObject({
                            session_id: newer,
                            topics: expect.arrayContaining([LATER, OWN]),
                          });
                          const wire = registrationsOf(session, newer, from);
                          expect(
                            wire.some(
                              (topics) =>
                                topics.includes(ROLE_TOPIC) &&
                                topics.includes(LATER) &&
                                topics.includes(OWN)
                            )
                          ).toBe(true);
                          expect(wire.every((topics) => !topics.includes(REVIEWS))).toBe(true);
                          expect({
                            ownLater: recordedTopics(session).includes(LATER),
                            liveLater: (await session.followed()).includes(LATER),
                          }).toEqual({ ownLater: true, liveLater: true });
                        } else {
                          cleanup.resolve();
                          await clock.run("the still-current failed pass", Promise.all(pending));
                          expect(failedAnswer).toBe(true);
                          expect(session.row(old)).toContain(REVIEWS);
                          const failedWire = registrationsOf(session, old, failureFrom);
                          expect(failedWire[0]).toContain(agent(old));
                          expect(failedWire.some((topics) => topics.includes(ROLE_TOPIC))).toBe(
                            false
                          );
                          expect({
                            liveT: (await session.followed()).includes(ROLE_TOPIC),
                            ownT: recordedTopics(session).includes(ROLE_TOPIC),
                            liveV: (await session.followed()).includes(REVIEWS),
                          }).toEqual({ liveT: false, ownT: false, liveV: false });
                          expect(recordedTopics(session)).toContain(OTHER);
                          failed = false;
                          const retryFrom = calls.length;
                          const from = session.received.length;
                          await clock.run(
                            "the still-current cleanup retry",
                            session.host.switchTo(old)
                          );
                          const deletion = calls
                            .slice(retryFrom)
                            .find(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                call.body.session_id === old &&
                                Array.isArray(call.body.topics) &&
                                call.body.topics.includes(REVIEWS) &&
                                call.status === 200
                            );
                          expect(deletion).toBeDefined();
                          const replacement = calls
                            .slice(retryFrom)
                            .find(
                              (call) =>
                                call.path === "/v1/interests/subscribe" &&
                                call.body.session_id === old &&
                                Array.isArray(call.body.topics) &&
                                call.body.topics.includes(ROLE_TOPIC)
                            );
                          expect(replacement).toBeDefined();
                          expect(deletion?.answeredAt).toBeLessThan(replacement?.sentAt ?? 0);
                          const wire = registrationsOf(session, old, from);
                          expect(wire.some((topics) => topics.includes(ROLE_TOPIC))).toBe(true);
                          expect(wire.every((topics) => !topics.includes(REVIEWS))).toBe(true);
                          expect({
                            rowV: session.row(old).includes(REVIEWS),
                            liveT: (await session.followed()).includes(ROLE_TOPIC),
                            ownT: recordedTopics(session).includes(ROLE_TOPIC),
                          }).toEqual({ rowV: false, liveT: true, ownT: false });
                          expect(session.row(old)).toContain(OTHER);
                          expect(recordedTopics(session)).toContain(OTHER);
                        }
                      });
                      if (row.late) {
                        expect(await session.frame(LATER, `${newer}-recovered`)).toBe(1);
                        expect(await session.frame(OWN, `${newer}-independent`)).toBe(1);
                      } else {
                        expect(await session.frame(ROLE_TOPIC, `${old}-retry-T`)).toBe(1);
                        expect(await session.frame(REVIEWS, `${old}-retry-V`)).toBe(0);
                        expect(await session.frame(OTHER, `${old}-retry-independent`)).toBe(1);
                        session.answerReads(newer, "row");
                        session.answerHolders({ [ROLE]: newer });
                        await session.host.switchTo(newer, "resume");
                        expect(recordedTopics(session)).toContain(OWN);
                        expect(await session.frame(OWN, `${newer}-unrelated-U`)).toBe(1);
                      }
                    } finally {
                      failed = false;
                      parked.resolve();
                      cleanup.resolve();
                      releaseFirst?.();
                      await Promise.allSettled(pending);
                      globalThis.fetch = previous;
                    }
                  },
                  { listenerOnly: row.late }
                )
              )
            )
          );
        }

        for (const row of [
          {
            name: "pass waits for earlier DELETE",
            delay: "lane",
            change: true,
            independent: false,
            held: false,
            t: false,
          },
          {
            name: "unchanged decision control",
            delay: "lane",
            change: false,
            independent: false,
            held: false,
            t: true,
          },
          {
            name: "pass waits for recovered ledger write",
            delay: "ledger",
            change: true,
            independent: false,
            held: false,
            t: false,
          },
          {
            name: "reconnect rider captures before the paused pass",
            delay: "rider",
            change: true,
            independent: false,
            held: false,
            t: false,
          },
          {
            name: "independent T survives rider invalidation control",
            delay: "rider",
            change: true,
            independent: true,
            held: false,
            t: true,
          },
          {
            name: "continuing hold survives benign tree control",
            delay: "rider",
            change: true,
            independent: false,
            held: true,
            t: true,
          },
          {
            name: "project refusal resend rechecks the rider decision",
            delay: "resend",
            change: true,
            independent: false,
            held: false,
            t: false,
          },
          ...(["park", "rebind", "abandoned"] as const).map((recovery) => ({
            name: recovery,
            recovery,
            delay: "resend" as const,
            change: true,
            independent: false,
            held: false,
            t: false,
          })),
        ] as const) {
          test(
            "recovery" in row
              ? `local opening obligation lifetime: interrupted refusal recovery: ${row.recovery}`
              : row.delay === "resend"
                ? `local opening root lifetime: fresh recovery preserves scoped project refusal: ${row.name}`
                : `local opening lifetime: delayed payload capture uses the current opening decision: ${row.name}`,
            inRow(async () => {
              const recovery = "recovery" in row ? row.recovery : undefined;
              const query = `opening-capture-${row.delay}-${row.change}-${row.independent}-${row.held}${recovery === undefined ? "" : `-${recovery}`}`;
              let a = "";
              let armed = false;
              let ledgerPaused = false;
              const ledgerGate = Promise.withResolvers<void>();
              const restorables: { mockRestore(): void }[] = [];
              const queued: { readonly owner: string; readonly own: boolean }[] = [];
              let riderSettled = false;
              const realLedger = deliveryLedger.createDeliveryLedger;
              const creatingLedger = spyOn(
                deliveryLedger,
                "createDeliveryLedger"
              ).mockImplementation((options) => {
                const ledger = realLedger(options);
                const followedChanged = ledger.followedChanged;
                restorables.push(
                  spyOn(ledger, "followedChanged").mockImplementation(async (...args) => {
                    await followedChanged(...args);
                    if (
                      armed &&
                      row.delay !== "lane" &&
                      !ledgerPaused &&
                      options.host.sessionID() === a &&
                      !args[0]?.includes(LATER) &&
                      options.host.followedSubjects().includes(LATER)
                    ) {
                      ledgerPaused = true;
                      await ledgerGate.promise;
                    }
                  })
                );
                return ledger;
              });
              const realLane = registrationLanes.registrationLane;
              const observeLane: typeof realLane = (options) => {
                const lane = realLane(options);
                const register = lane.register;
                restorables.push(
                  spyOn(lane, "register").mockImplementation((own) => {
                    const observing = armed && own === undefined && options.session() === a;
                    if (armed) queued.push({ owner: options.session(), own: own !== undefined });
                    const result = register(own);
                    if (observing)
                      void result.then(
                        () => {
                          riderSettled = true;
                        },
                        () => {
                          riderSettled = true;
                        }
                      );
                    return result;
                  })
                );
                return lane;
              };
              const creatingLane = spyOn(registrationLanes, "registrationLane").mockImplementation(
                observeLane
              );
              try {
                const capture = () =>
                  withOpeningPair(
                    query,
                    async (session, owner, b, calls) => {
                      const waitFor = async (what: string, done: () => boolean): Promise<void> => {
                        await until(what, rowProbe(done));
                      };
                      a = owner;
                      session.answerReads(a, "row");
                      session.answerHolders(row.held ? { [ROLE]: a } : "unknown");
                      await session.host.switchTo(a, "resume");
                      const listenerOnly = await rowFetch()(
                        "http://envoy.test/v1/interests/subscribe",
                        {
                          method: "POST",
                          body: JSON.stringify({ session_id: a, dir: "/tmp", topics: [LATER] }),
                        }
                      );
                      expect(listenerOnly.status).toBe(200);
                      expect(session.row(a)).toContain(LATER);
                      expect(recordedTopics(session)).not.toContain(LATER);
                      if (row.delay === "resend") {
                        const extra = await session.tool("envoy_subscribe", { topics: [OTHER] });
                        expect(extra.details.registrationError).toBeUndefined();
                        expect(recordedTopics(session)).toContain(OTHER);
                      }
                      const previous = rowFetch();
                      const deletion = Promise.withResolvers<void>();
                      let deleteStarted = false;
                      let deleteAnswered = false;
                      let scopeArmed = false;
                      let recoveryRowSeen = false;
                      let holderParked = false;
                      let holderAnswered = false;
                      const holderGate = Promise.withResolvers<void>();
                      globalThis.fetch = standInFetch(async (input, init) => {
                        const path = new URL(input.toString()).pathname;
                        if (
                          scopeArmed &&
                          path === `/v1/interests/${a}` &&
                          (init?.method ?? "GET") === "GET"
                        ) {
                          const answer = await previous(input, init);
                          if (answer.status === 200) recoveryRowSeen = true;
                          return answer;
                        }
                        if (
                          scopeArmed &&
                          recoveryRowSeen &&
                          !holderParked &&
                          path === `/v1/roles/${REVIEWER}` &&
                          (init?.method ?? "GET") === "GET"
                        ) {
                          holderParked = true;
                          await holderGate.promise;
                          const answer = await previous(input, init);
                          holderAnswered = true;
                          return answer;
                        }
                        if (
                          !deleteStarted &&
                          init?.method === "DELETE" &&
                          new URL(input.toString()).pathname === `/v1/sessions/${a}`
                        ) {
                          deleteStarted = true;
                          await deletion.promise;
                          const answer = await previous(input, init);
                          deleteAnswered = true;
                          return answer;
                        }
                        return previous(input, init);
                      });
                      const pending: Promise<unknown>[] = [];
                      let releaseFirst: (() => void) | undefined;
                      let releaseSecond: (() => void) | undefined;
                      try {
                        await session.host.switchTo(b, row.held ? undefined : "resume");
                        await waitFor(
                          "the earlier A DELETE before its answer",
                          () => deleteStarted
                        );
                        expect(deleteAnswered).toBe(false);
                        session.answerReads(a, "row");
                        session.answerHolders(row.held ? { [ROLE]: a } : "unknown");
                        if (row.delay === "ledger") deletion.resolve();
                        const from = session.received.length;
                        const callFrom = calls.length;
                        const first = session.hold(
                          agent(a),
                          row.delay === "resend"
                            ? () =>
                                Response.json(projectRefusal([OTHER], "topic_not_in_project"), {
                                  status: 403,
                                })
                            : undefined
                        );
                        releaseFirst = first.release;
                        armed = true;
                        pending.push(session.host.switchTo(a, "resume"));
                        await waitFor("recovery before the delayed first payload", () =>
                          row.delay === "lane"
                            ? queued.some((call) => call.owner === a && call.own)
                            : ledgerPaused
                        );
                        expect(
                          calls
                            .slice(callFrom)
                            .find(
                              (call) => call.path === `/v1/interests/${a}` && call.status === 200
                            )?.answer
                        ).toMatchObject({
                          session_id: a,
                          topics: expect.arrayContaining([ROLE_TOPIC, OWN]),
                        });
                        expect(
                          calls
                            .slice(callFrom)
                            .some(
                              (call) =>
                                call.path === `/v1/roles/${ROLE}` &&
                                call.status === (row.held ? 200 : 503)
                            )
                        ).toBe(true);
                        expect({
                          registered: registrationsOf(session, a, from),
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                          ownU: recordedTopics(session).includes(OWN),
                        }).toEqual({
                          registered: [],
                          liveT: true,
                          ownT: row.independent,
                          ownU: true,
                        });
                        if (row.delay === "rider" || row.delay === "resend") {
                          if (
                            row.delay === "resend" ||
                            (!row.independent && !row.held && row.change)
                          ) {
                            pushNatsStatus("reconnect");
                          } else pending.push(session.reconnect());
                          await waitFor("the reconnect's state-only rider before the pass", () =>
                            queued.some((call) => call.owner === a && !call.own)
                          );
                          expect(queued.some((call) => call.owner === a && call.own)).toBe(false);
                        }
                        const branch = [
                          ...session.host.context.sessionManager.getEntries(),
                          roleRecord(row.held ? ROLE : REVIEWER),
                        ];
                        if (row.change && row.delay !== "resend") {
                          await changeBranch(session, branch, pending, waitFor);
                        }
                        if (!row.held) {
                          session.answerHolders({ [ROLE]: `${a}_other`, [REVIEWER]: `${a}_other` });
                        }
                        const captureFrom = calls.length;
                        let readsAfterRefusedCapture: number | undefined;
                        let postRefusalFrom: number | undefined;
                        deletion.resolve();
                        if (row.delay === "ledger") ledgerGate.resolve();
                        if (row.delay === "rider" && row.change && !row.independent && !row.held) {
                          await waitFor(
                            "the stale rider's settled registration",
                            () => riderSettled
                          );
                          expect(registrationsOf(session, a, from)).toEqual([]);
                          expect({
                            liveT: (await session.followed()).includes(ROLE_TOPIC),
                            ownT: recordedTopics(session).includes(ROLE_TOPIC),
                            ownU: recordedTopics(session).includes(OWN),
                          }).toEqual({ liveT: false, ownT: false, ownU: true });
                          readsAfterRefusedCapture = session.answeredReads(a);
                          ledgerGate.resolve();
                        }
                        await waitFor("the first actual payload capture", () => first.at() >= 0);
                        expect(deleteAnswered).toBe(true);
                        expect(
                          calls.slice(callFrom).some((call) => call.path === "/v1/roles/set")
                        ).toBe(false);
                        const firstT = row.delay === "resend" ? true : row.t;
                        expect({
                          wireT: registrationsOf(session, a, from)[0]?.includes(ROLE_TOPIC),
                          wireU: registrationsOf(session, a, from)[0]?.includes(OWN),
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        }).toEqual({
                          wireT: firstT,
                          wireU: true,
                          liveT: firstT,
                          ownT: row.independent,
                        });
                        if (row.delay === "resend") {
                          expect(registrationsOf(session, a, from)[0]).toContain(OTHER);
                          await changeBranch(session, branch, pending, waitFor);
                          const second = session.hold(agent(a));
                          releaseSecond = second.release;
                          first.release();
                          await waitFor(
                            "the stale resend's settled registration",
                            () => riderSettled
                          );
                          expect(registrationsOf(session, a, from)).toHaveLength(1);
                          expect(session.notices(OTHER)).toBeGreaterThan(0);
                          expect(recordedTopics(session)).toContain(OTHER);
                          expect({
                            liveT: (await session.followed()).includes(ROLE_TOPIC),
                            ownT: recordedTopics(session).includes(ROLE_TOPIC),
                            ownU: recordedTopics(session).includes(OWN),
                          }).toEqual({ liveT: false, ownT: false, ownU: true });
                          readsAfterRefusedCapture = session.answeredReads(a);
                          postRefusalFrom = calls.length;
                          scopeArmed = recovery !== undefined;
                          ledgerGate.resolve();
                          await waitFor(
                            "the original pass's payload after refused capture",
                            () => second.at() >= 0
                          );
                          expect(session.received[second.at()]?.topics).toContain(OWN);
                          expect(session.received[second.at()]?.topics).not.toContain(ROLE_TOPIC);
                          expect(session.received[second.at()]?.topics).not.toContain(OTHER);
                          const finishRecovery = async (clock?: PassClock): Promise<void> => {
                            second.release();
                            if (recovery === undefined) return;
                            const waitForRecovery = (what: string, done: () => boolean) =>
                              clock === undefined ? waitFor(what, done) : clock.hold(what, done);
                            await waitForRecovery(
                              "the assigned recovery's parked holder read",
                              () => holderParked
                            );
                            expect(recoveryRowSeen).toBe(true);
                            expect(holderAnswered).toBe(false);
                            expect(session.host.context.sessionManager.getSessionId()).toBe(a);
                            expect(recordedTopics(session)).toContain(OTHER);
                            expect(
                              calls
                                .slice(postRefusalFrom)
                                .find(
                                  (call) =>
                                    call.path === `/v1/interests/${a}` && call.status === 200
                                )?.answer
                            ).toMatchObject({
                              session_id: a,
                              topics: expect.arrayContaining([OWN, OTHER]),
                            });
                            if (recovery === "rebind") {
                              const roleBefore = session.host.context.sessionManager
                                .getBranch?.()
                                .filter(
                                  (entry) =>
                                    typeof entry === "object" &&
                                    entry !== null &&
                                    "customType" in entry &&
                                    entry.customType === "envoy-role-claim"
                                );
                              await changeBranch(
                                session,
                                [...(session.host.context.sessionManager.getBranch?.() ?? [])],
                                pending,
                                waitForRecovery
                              );
                              expect(session.host.context.sessionManager.getSessionId()).toBe(a);
                              expect(
                                session.host.context.sessionManager
                                  .getBranch?.()
                                  .filter(
                                    (entry) =>
                                      typeof entry === "object" &&
                                      entry !== null &&
                                      "customType" in entry &&
                                      entry.customType === "envoy-role-claim"
                                  )
                              ).toEqual(roleBefore);
                            }
                            if (recovery === "abandoned") {
                              if (clock === undefined)
                                throw new Error("the recovery needs a pass clock");
                              await clock.advance(1_000);
                              await clock.run("H1's abandoned public hook", Promise.all(pending));
                              expect(holderAnswered).toBe(false);
                              const h2From = calls.length;
                              const endsAt = session.host.timeline.now + 1_000;
                              await clock.run(
                                "the next heartbeat's H2",
                                session.host.timeline.run(() => endsAt, settle)
                              );
                              await waitForRecovery("H2's completed recovery registration", () =>
                                calls
                                  .slice(h2From)
                                  .some(
                                    (call) =>
                                      call.path === "/v1/interests/subscribe" &&
                                      call.body.session_id === a &&
                                      call.status === 200
                                  )
                              );
                              await waitForRecovery("H2's role decision after registration", () =>
                                calls
                                  .slice(h2From)
                                  .some(
                                    (call) =>
                                      call.path === "/v1/roles/set" &&
                                      call.body.session_id === a &&
                                      call.body.role === REVIEWER &&
                                      call.status === 409
                                  )
                              );
                              await clock.turns(10, "H2's completion before H1 answers");
                              expect(holderAnswered).toBe(false);
                            } else {
                              holderGate.resolve();
                            }
                          };
                          if (recovery === "abandoned") await onPassClock(finishRecovery);
                          else await finishRecovery();
                        } else {
                          first.release();
                        }
                        ledgerGate.resolve();
                        await Promise.all(pending);
                        armed = false;
                        if (row.delay === "resend") {
                          expect(postRefusalFrom).toBeDefined();
                          const freshCalls = calls.slice(postRefusalFrom);
                          const holderRead = freshCalls.find(
                            (call) =>
                              call.path === `/v1/roles/${REVIEWER}` &&
                              call.method === "GET" &&
                              (recovery !== "abandoned" || call.status === 200)
                          );
                          expect(holderRead).toBeDefined();
                          expect(holderRead?.status).toBe(200);
                          const interestRead = freshCalls.findLast(
                            (call) =>
                              call.path === `/v1/interests/${a}` &&
                              call.method === "GET" &&
                              call.status === 200 &&
                              call.answeredAt !== undefined &&
                              call.answeredAt < (holderRead?.sentAt ?? 0)
                          );
                          expect(interestRead).toBeDefined();
                          expect(interestRead?.answer).toMatchObject({
                            session_id: a,
                            topics: expect.arrayContaining([OWN, OTHER]),
                          });
                          const firstFreshWire = freshCalls.find(
                            (call) =>
                              call.path === "/v1/interests/subscribe" &&
                              call.body.session_id === a &&
                              call.sentAt > (interestRead?.answeredAt ?? Number.POSITIVE_INFINITY)
                          );
                          expect(firstFreshWire).toBeDefined();
                          expect(firstFreshWire?.body.topics).toContain(OWN);
                          expect(firstFreshWire?.body.topics).not.toContain(ROLE_TOPIC);
                          expect(firstFreshWire?.body.topics).not.toContain(OTHER);
                          expect(recordedTopics(session)).toContain(OTHER);
                          expect((await session.followed()).includes(OTHER)).toBe(false);
                        }
                        const laterFrom = session.received.length;
                        await session.reconnect();
                        const wire = registrationsOf(session, a, from);
                        const currentWire = row.delay === "resend" ? wire.slice(1) : wire;
                        expect(registrationsOf(session, a, laterFrom)[0]).toContain(OWN);
                        expect(currentWire[0]).toContain(OWN);
                        expect(
                          currentWire.every(
                            (topics) =>
                              topics.includes(ROLE_TOPIC) === row.t && topics.includes(OWN)
                          )
                        ).toBe(true);
                        if (readsAfterRefusedCapture !== undefined)
                          expect(session.answeredReads(a)).toBeGreaterThan(
                            readsAfterRefusedCapture
                          );
                        expect({
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          ownT: recordedTopics(session).includes(ROLE_TOPIC),
                          ownU: recordedTopics(session).includes(OWN),
                          frameT: await session.frame(ROLE_TOPIC, `${a}-captured-T`),
                          frameU: await session.frame(OWN, `${a}-captured-U`),
                        }).toEqual({
                          liveT: row.t,
                          ownT: row.independent,
                          ownU: true,
                          frameT: row.t ? 1 : 0,
                          frameU: 1,
                        });
                        expect(
                          calls
                            .slice(captureFrom)
                            .some(
                              (call) =>
                                call.path === "/v1/interests/subscribe" &&
                                call.body.session_id === a
                            )
                        ).toBe(true);
                        if (row.delay === "resend") {
                          const restored = await session.tool("envoy_subscribe", {
                            topics: [OTHER],
                          });
                          expect(restored.details.registrationError).toBeUndefined();
                          expect(recordedTopics(session)).toContain(OTHER);
                          expect((await session.followed()).includes(OTHER)).toBe(true);
                          expect(await session.frame(OTHER, `${a}-fresh-subscribe`)).toBe(1);
                          if (recovery === "abandoned") {
                            await session.host.switchTo(b, "new");
                            session.answerReads(a, "row");
                            session.answerHolders("unknown");
                            const lateFrom = session.received.length;
                            const first = session.hold(agent(a));
                            releaseFirst = first.release;
                            const returning = session.host.switchTo(a, "resume");
                            pending.push(returning);
                            await waitFor(
                              "the newer visit's held registration",
                              () => first.at() >= 0
                            );
                            expect(session.received[first.at()]?.topics).toContain(OTHER);
                            expect(session.received[first.at()]?.topics).not.toContain(ROLE_TOPIC);
                            session.answerHolders({
                              [ROLE]: `${a}_other`,
                              [REVIEWER]: `${a}_other`,
                            });
                            holderGate.resolve();
                            await waitFor("H1's late holder answer", () => holderAnswered);
                            await settle();
                            session.answerHolders("unknown");
                            expect(session.host.context.sessionManager.getSessionId()).toBe(a);
                            expect(recordedTopics(session)).toContain(OTHER);
                            expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                            expect(registrationsOf(session, a, lateFrom)).toHaveLength(1);
                            first.release();
                            await returning;
                            expect(
                              registrationsOf(session, a, lateFrom).every(
                                (topics) =>
                                  topics.includes(OWN) &&
                                  topics.includes(OTHER) &&
                                  !topics.includes(ROLE_TOPIC)
                              )
                            ).toBe(true);
                          }
                        }
                      } finally {
                        armed = false;
                        holderGate.resolve();
                        deletion.resolve();
                        ledgerGate.resolve();
                        releaseFirst?.();
                        releaseSecond?.();
                        await Promise.allSettled(pending);
                        globalThis.fetch = previous;
                      }
                    },
                    { independentT: row.independent, held: row.held }
                  );
                await withEnvoyTimings(
                  recovery === "abandoned" ? { heartbeatMs: 1_000, passDeadlineMs: 1_000 } : {},
                  capture
                );
              } finally {
                ledgerGate.resolve();
                for (const restorable of restorables) restorable.mockRestore();
                creatingLane.mockRestore();
                creatingLedger.mockRestore();
              }
            })
          );
        }
        describe("local opening convergence", () => {
          const SECOND_OTHER = "notifications.team.second-other";
          const QUEUED_ROLE = "legion-worker";
          const waitFor = async (what: string, done: () => boolean): Promise<void> => {
            await until(what, rowProbe(done));
          };
          const topicsOf = (call: TopicWireCall | undefined): readonly unknown[] => {
            const topics = call?.body.topics;
            return Array.isArray(topics) ? topics : [];
          };
          const withRefusedOpening = (
            query: string,
            body: (
              session: ToolTopics,
              a: string,
              calls: TopicWireCall[],
              interrupt: () => Promise<void>,
              pending: Promise<unknown>[]
            ) => Promise<void>,
            options: {
              readonly unknown?: boolean;
              readonly replacementTopics?: readonly string[];
              readonly independent?: readonly string[];
            } = {}
          ): Promise<void> => {
            const a = `ses_${query.replaceAll("-", "_")}`;
            const independent = options.independent ?? [OWN, OTHER];
            return withRoleTopic(
              () =>
                withToolTopics(
                  query,
                  (session) =>
                    withTopicWire(session, async (calls) => {
                      expect({
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        rowT: session.row(a).includes(ROLE_TOPIC),
                      }).toEqual({ liveT: true, ownT: false, rowT: true });
                      await expect(
                        subscribeLegionNotice(a, NOTICE, session.host.context, ROLE)
                      ).rejects.toBeInstanceOf(RoleNotHeldError);
                      const subscribed = await session.tool("envoy_subscribe", {
                        topics: independent,
                      });
                      expect(subscribed.details.registrationError).toBeUndefined();
                      expect(recordedTopics(session)).toEqual(expect.arrayContaining(independent));
                      const pending: Promise<unknown>[] = [];
                      let release: (() => void) | undefined;
                      const interrupt = async (): Promise<void> => {
                        const from = calls.length;
                        const first = session.hold(agent(a), () =>
                          Response.json(projectRefusal([OTHER], "topic_not_in_project"), {
                            status: 403,
                          })
                        );
                        release = first.release;
                        pushNatsStatus("reconnect");
                        await waitFor(
                          "the original state-only registration",
                          () => first.at() >= 0
                        );
                        expect(session.received[first.at()]?.topics).toEqual(
                          expect.arrayContaining([ROLE_TOPIC, ...independent])
                        );
                        await changeBranch(
                          session,
                          [
                            ...session.host.context.sessionManager.getEntries(),
                            roleRecord(REVIEWER),
                          ],
                          pending
                        );
                        first.release();
                        await waitFor("the actual OTHER project refusal", () =>
                          calls
                            .slice(from)
                            .some(
                              (call) =>
                                call.path === "/v1/interests/subscribe" && call.status === 403
                            )
                        );
                        await waitFor(
                          "the addressed project-refusal notice",
                          () => session.notices(OTHER) > 0
                        );
                        await settle();
                        expect({
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          liveOther: (await session.followed()).includes(OTHER),
                          ownOther: recordedTopics(session).includes(OTHER),
                          ownU: recordedTopics(session).includes(OWN),
                          owner: session.host.context.sessionManager.getSessionId(),
                        }).toEqual({
                          liveT: false,
                          liveOther: false,
                          ownOther: true,
                          ownU: true,
                          owner: a,
                        });
                        expect(
                          calls
                            .slice(from)
                            .some((call) => call.path === "/v1/roles/set" && call.status === 200)
                        ).toBe(false);
                      };
                      try {
                        await body(session, a, calls, interrupt, pending);
                      } finally {
                        release?.();
                        await Promise.allSettled(pending);
                      }
                    }),
                  {
                    firstID: a,
                    sessionFile: `/tmp/${a}.jsonl`,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    reads: { [a]: options.unknown ? "unknown" : "row" },
                    records: { [a]: [roleRecord(ROLE)] },
                    drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                  }
                ),
              {
                [ROLE]: [ROLE_TOPIC],
                [REVIEWER]: options.replacementTopics ?? [REVIEWS],
              }
            );
          };

          test(
            "local opening convergence: H0 refresh sees a refusal created while its holder read waits",
            inRow(() =>
              withRefusedOpening(
                "convergence-live-H0",
                async (session, a, calls, interrupt, pending) => {
                  const previous = rowFetch();
                  const gate = Promise.withResolvers<void>();
                  let parked = false;
                  let answered = false;
                  globalThis.fetch = standInFetch(async (input, init) => {
                    if (
                      !parked &&
                      new URL(input.toString()).pathname === `/v1/roles/${ROLE}` &&
                      (init?.method ?? "GET") === "GET"
                    ) {
                      parked = true;
                      await gate.promise;
                      const answer = await previous(input, init);
                      answered = true;
                      return answer;
                    }
                    return previous(input, init);
                  });
                  const h0From = calls.length;
                  const h0 = session.host.switchTo(a);
                  try {
                    await waitFor("H0's holder read before the refusal", () => parked);
                    expect(
                      calls
                        .slice(h0From)
                        .some((call) => call.path === `/v1/interests/${a}` && call.status === 503)
                    ).toBe(true);
                    await interrupt();
                    expect(answered).toBe(false);
                    expect(
                      calls.slice(h0From).filter((call) => call.path === "/v1/interests/subscribe")
                    ).toHaveLength(1);
                    session.answerReads(a, "row");
                    session.answerHolders({ [ROLE]: a, [REVIEWER]: a });
                    const refreshFrom = calls.length;
                    gate.resolve();
                    await Promise.all([h0, ...pending]);
                    expect(answered).toBe(true);
                    const fresh = calls.slice(refreshFrom);
                    const row = fresh.find(
                      (call) => call.path === `/v1/interests/${a}` && call.status === 200
                    );
                    expect(row?.answer).toMatchObject({
                      session_id: a,
                      topics: expect.arrayContaining([OWN, OTHER]),
                    });
                    const holder = fresh.find(
                      (call) => call.path === `/v1/roles/${REVIEWER}` && call.status === 200
                    );
                    expect(holder?.answer).toMatchObject({ role: REVIEWER, holder: a });
                    expect(row?.answeredAt).toBeLessThan(holder?.sentAt ?? 0);
                    const wire = fresh.find(
                      (call) =>
                        call.path === "/v1/interests/subscribe" &&
                        call.sentAt > (holder?.answeredAt ?? Number.POSITIVE_INFINITY)
                    );
                    expect(wire).toBeDefined();
                    expect(
                      fresh.some((call) => call.path === "/v1/roles/set" && call.status === 200)
                    ).toBe(false);
                    expect(wire?.body.topics).toContain(OWN);
                    expect(wire?.body.topics).not.toContain(ROLE_TOPIC);
                    expect(wire?.body.topics).not.toContain(OTHER);
                    expect(recordedTopics(session)).toContain(OTHER);
                    expect(await session.frame(OWN, `${a}-own`)).toBe(1);
                    expect(await session.frame(OTHER, `${a}-excluded`)).toBe(0);
                    expect(await session.frame(ROLE_TOPIC, `${a}-obsolete`)).toBe(0);
                  } finally {
                    gate.resolve();
                    await Promise.allSettled([h0, ...pending]);
                    globalThis.fetch = previous;
                  }
                },
                { unknown: true }
              )
            )
          );

          test(
            "local opening convergence: H2 without a recovery read retires H1's completed exclusion",
            inRow(() =>
              withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, async () => {
                let observing = false;
                let ownCalls = 0;
                const restorables: { mockRestore(): void }[] = [];
                const realLane = registrationLanes.registrationLane;
                const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
                  (options) => {
                    const lane = realLane(options);
                    const register = lane.register;
                    restorables.push(
                      spyOn(lane, "register").mockImplementation((own) => {
                        if (observing && own !== undefined) ownCalls += 1;
                        return register(own);
                      })
                    );
                    return lane;
                  }
                );
                try {
                  await withRefusedOpening(
                    "convergence-successor-decision",
                    async (session, a, calls, interrupt, pending) => {
                      await interrupt();
                      await Promise.all(pending);
                      session.answerReads(a, "row");
                      session.answerHolders({ [REVIEWER]: a });
                      const first = session.holdSettled(agent(a));
                      try {
                        await onPassClock(async (clock) => {
                          const riderFrom = calls.length;
                          pushNatsStatus("reconnect");
                          await clock.hold(
                            "the pre-H1 state-only registration on the wire",
                            () => first.at() >= 0
                          );
                          expect(session.received[first.at()]?.topics).toContain(OWN);
                          expect(session.received[first.at()]?.topics).not.toContain(OTHER);
                          const h1From = calls.length;
                          observing = true;
                          const beforeH1 = ownCalls;
                          const h1 = session.host.switchTo(a);
                          pending.push(h1);
                          await clock.hold(
                            "H1's registration queued after completed recovery",
                            () => ownCalls > beforeH1
                          );
                          const recovered = calls.slice(h1From);
                          expect(
                            recovered.find(
                              (call) => call.path === `/v1/interests/${a}` && call.status === 200
                            )?.answer
                          ).toMatchObject({
                            session_id: a,
                            topics: expect.arrayContaining([OWN, OTHER]),
                          });
                          expect(
                            recovered.find(
                              (call) => call.path === `/v1/roles/${REVIEWER}` && call.status === 200
                            )?.answer
                          ).toMatchObject({ role: REVIEWER, holder: a });
                          expect(
                            recovered.some(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                Array.isArray(call.body.topics) &&
                                call.body.topics.includes(ROLE_TOPIC) &&
                                call.status === 200
                            )
                          ).toBe(true);
                          expect({
                            liveS: (await session.followed()).includes(REVIEWS),
                            liveOther: (await session.followed()).includes(OTHER),
                            sent: calls
                              .slice(h1From)
                              .filter((call) => call.path === "/v1/interests/subscribe").length,
                          }).toEqual({ liveS: true, liveOther: false, sent: 0 });
                          await clock.advance(1_000);
                          await clock.run("H1's hook after its deadline", h1);
                          expect(
                            calls.find(
                              (call, index) =>
                                index >= riderFrom && call.path === "/v1/interests/subscribe"
                            )
                          ).toMatchObject({ status: 200 });
                          const h2From = calls.length;
                          const beforeH2 = ownCalls;
                          const h2 = session.host.switchTo(a);
                          pending.push(h2);
                          await clock.hold(
                            "H2's registration queued without recovery",
                            () => ownCalls > beforeH2
                          );
                          expect(
                            calls.slice(h2From).some((call) => call.path === `/v1/interests/${a}`)
                          ).toBe(false);
                          first.release();
                          await clock.run("H2's real registration and self-409 role decision", h2);
                          const decided = calls.slice(h2From);
                          const wire = decided.find(
                            (call) => call.path === "/v1/interests/subscribe"
                          );
                          expect(wire).toMatchObject({ status: 200, body: { session_id: a } });
                          expect(wire?.body.topics).toContain(OWN);
                          expect(wire?.body.topics).not.toContain(OTHER);
                          expect(
                            decided.filter(
                              (call) =>
                                call.path === `/v1/interests/${a}` &&
                                call.sentAt < (wire?.sentAt ?? 0)
                            )
                          ).toEqual([]);
                          expect(
                            decided.find((call) => call.path === "/v1/roles/set")
                          ).toMatchObject({
                            status: 409,
                            body: { role: REVIEWER, soft: true },
                            answer: { role: REVIEWER, holder: a },
                          });
                          await expect(
                            subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER)
                          ).rejects.toBeInstanceOf(RoleNotHeldError);
                          const staleFrom = calls.length;
                          await clock.run(
                            "the later S-to-Q stale capture without another refusal",
                            session.host.treeTo([
                              ...session.host.context.sessionManager.getEntries(),
                              roleRecord(QUEUED_ROLE),
                            ])
                          );
                          expect(
                            calls
                              .slice(staleFrom)
                              .filter((call) => call.path === "/v1/interests/subscribe")
                          ).toEqual([]);
                          expect((await session.followed()).includes(REVIEWS)).toBe(false);
                          expect(recordedTopics(session)).toContain(OTHER);
                          const laterFrom = calls.length;
                          await clock.run(
                            "the later same-visit Q recovery",
                            session.host.switchTo(a)
                          );
                          const later = calls.slice(laterFrom);
                          expect(
                            later.find(
                              (call) => call.path === `/v1/interests/${a}` && call.status === 200
                            )?.answer
                          ).toMatchObject({
                            session_id: a,
                            topics: expect.arrayContaining([OWN, OTHER]),
                          });
                          expect(
                            calls
                              .slice(h1From)
                              .some(
                                (call) =>
                                  call.status === 403 ||
                                  (call.path === "/v1/roles/set" && call.status === 200) ||
                                  (call.method === "DELETE" && call.path === `/v1/sessions/${a}`)
                              )
                          ).toBe(false);
                          const fresh = later.find(
                            (call) => call.path === "/v1/interests/subscribe"
                          );
                          expect(fresh).toBeDefined();
                          expect(fresh?.body.topics).toContain(OWN);
                          expect(fresh?.body.topics).not.toContain(ROLE_TOPIC);
                          expect(fresh?.body.topics).not.toContain(REVIEWS);
                          expect(fresh?.body.topics).toContain(OTHER);
                        });
                        expect(await session.frame(OTHER, `${a}-later-recovery`)).toBe(1);
                        expect(await session.frame(OWN, `${a}-independent`)).toBe(1);
                      } finally {
                        observing = false;
                        first.release();
                      }
                    }
                  );
                } finally {
                  creating.mockRestore();
                  for (const restorable of restorables) restorable.mockRestore();
                }
              })
            )
          );

          for (const grant of [false, true]) {
            test(
              `local opening convergence: ${grant ? "confirmed S grant admits" : "tentative S opening excludes"} the resend-refused subject`,
              inRow(() =>
                withRefusedOpening(
                  `convergence-replacement-${grant}`,
                  async (session, a, calls, interrupt, pending) => {
                    await interrupt();
                    await Promise.all(pending);
                    let grantedFrom: number | undefined;
                    if (grant) {
                      grantedFrom = calls.length;
                      const claim = await parkClaim(session, REVIEWER);
                      claim.release();
                      expect((await claim.claiming).isError).not.toBe(true);
                      expect(
                        calls
                          .slice(grantedFrom)
                          .find((call) => call.path === "/v1/roles/set" && call.status === 200)
                          ?.answer
                      ).toMatchObject({
                        session_id: a,
                        topics: [`notifications.role.${REVIEWER}`],
                      });
                    } else {
                      await expect(
                        subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER)
                      ).rejects.toBeInstanceOf(RoleNotHeldError);
                    }
                    session.answerReads(a, "row");
                    session.answerHolders({ [REVIEWER]: a });
                    const from = calls.length;
                    await session.host.switchTo(a);
                    const recovered = calls.slice(from);
                    const interest = recovered.find(
                      (call) => call.path === `/v1/interests/${a}` && call.status === 200
                    );
                    expect(interest?.answer).toMatchObject({
                      session_id: a,
                      topics: expect.arrayContaining([OWN, OTHER]),
                    });
                    const holder = recovered.find(
                      (call) => call.path === `/v1/roles/${REVIEWER}` && call.status === 200
                    );
                    expect(holder?.answer).toMatchObject({ role: REVIEWER, holder: a });
                    const wire = recovered.find(
                      (call) =>
                        call.path === "/v1/interests/subscribe" &&
                        call.sentAt > (holder?.answeredAt ?? Number.POSITIVE_INFINITY)
                    );
                    expect(wire).toBeDefined();
                    expect(
                      recovered.some((call) => call.path === "/v1/roles/set" && call.status === 200)
                    ).toBe(false);
                    expect(recordedTopics(session)).toContain(OTHER);
                    expect(wire?.body.topics).toContain(OWN);
                    expect(wire?.body.topics).not.toContain(ROLE_TOPIC);
                    expect(topicsOf(wire).includes(OTHER)).toBe(grant);
                    expect((await session.followed()).includes(OTHER)).toBe(grant);
                    expect(await session.frame(OTHER, `${a}-replacement`)).toBe(grant ? 1 : 0);
                    expect(await session.frame(OWN, `${a}-own`)).toBe(1);
                    if (!grant) {
                      const fromGrant = calls.length;
                      const claim = await parkClaim(session, REVIEWER);
                      claim.release();
                      expect((await claim.claiming).isError).not.toBe(true);
                      expect(
                        calls
                          .slice(fromGrant)
                          .find((call) => call.path === "/v1/roles/set" && call.status === 200)
                      ).toBeDefined();
                      expect(await session.frame(OTHER, `${a}-genuine-grant`)).toBe(1);
                    }
                  },
                  { replacementTopics: [OTHER] }
                )
              )
            );
          }

          for (const different of [false, true]) {
            test(
              `local opening convergence: held alpha ${different ? "ends on a real project change control" : "keeps replay refusal across _.alpha"}`,
              inRow(async () => {
                const query = `convergence-held-alias-${different}`;
                const a = `ses_${query.replaceAll("-", "_")}`;
                await withRoleTopic(
                  () =>
                    withToolTopics(
                      query,
                      (session) =>
                        withTopicWire(session, async (calls) => {
                          const grant = await parkClaim(session, "alpha");
                          grant.release();
                          expect((await grant.claiming).isError).not.toBe(true);
                          expect(
                            calls.find(
                              (call) =>
                                call.path === "/v1/roles/set" &&
                                call.body.role === "alpha" &&
                                call.status === 200
                            )?.answer
                          ).toMatchObject({
                            session_id: a,
                            topics: ["notifications.role.alpha"],
                          });
                          await subscribeLegionNotice(a, NOTICE, session.host.context, "alpha");
                          const own = await session.tool("envoy_subscribe", { topics: [OWN] });
                          expect(own.details.registrationError).toBeUndefined();
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                          session.removal(ROLE_TOPIC);
                          await waitFor("the held alpha opening's fresh replay removal", () =>
                            natsState.published.some(
                              (message) =>
                                message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                                new TextDecoder().decode(message.data) === "done"
                            )
                          );
                          await settle();
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                          expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                          const from = calls.length;
                          const sentFrom = session.received.length;
                          await session.host.treeTo([
                            ...session.host.context.sessionManager.getEntries(),
                            roleRecord(different ? "PRIV.alpha" : "_.alpha"),
                          ]);
                          expect(
                            calls
                              .slice(from)
                              .some(
                                (call) => call.path === `/v1/interests/${a}` && call.status === 503
                              )
                          ).toBe(true);
                          expect(
                            calls
                              .slice(from)
                              .some((call) => call.path === "/v1/roles/set" && call.status === 200)
                          ).toBe(false);
                          const handedBack = calls
                            .slice(from)
                            .filter(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                Array.isArray(call.body.topics) &&
                                call.body.topics.includes("notifications.role.alpha")
                            );
                          expect(handedBack.length > 0).toBe(different);
                          if (different) {
                            expect(handedBack.every((call) => call.status === 200)).toBe(true);
                            await expect(
                              subscribeLegionNotice(a, NOTICE, session.host.context, "alpha")
                            ).rejects.toBeInstanceOf(RoleNotHeldError);
                          } else {
                            await subscribeLegionNotice(a, NOTICE, session.host.context, "alpha");
                          }
                          const wire = registrationsOf(session, a, sentFrom);
                          expect(wire.length).toBeGreaterThan(0);
                          expect(wire.every((topics) => topics.includes(OWN))).toBe(true);
                          expect(wire.every((topics) => !topics.includes(ROLE_TOPIC))).toBe(true);
                          expect(await session.frame(ROLE_TOPIC, `${a}-still-refused`)).toBe(0);
                          expect(await session.frame(OWN, `${a}-independent`)).toBe(1);
                          if (!different) {
                            const laterGrant = await parkClaim(session, "alpha");
                            laterGrant.release();
                            expect((await laterGrant.claiming).isError).not.toBe(true);
                            expect(await session.frame(ROLE_TOPIC, `${a}-new-grant`)).toBe(1);
                          }
                        }),
                      {
                        firstID: a,
                        transcripts: true,
                        rows: true,
                        claims: "409self",
                        reads: { [a]: "unknown" },
                        records: { [a]: [roleRecord("alpha")] },
                        drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                        start: async (host) => {
                          const previous = rowFetch();
                          globalThis.fetch = standInFetch(async (input, init) => {
                            const path = new URL(input.toString()).pathname;
                            if (
                              (path === "/v1/roles/alpha" || path === "/v1/roles/_.alpha") &&
                              (init?.method ?? "GET") === "GET"
                            ) {
                              return response({
                                role: "alpha",
                                holder: a,
                                last_seen: 1,
                                state: "live",
                              });
                            }
                            return previous(input, init);
                          });
                          await host.start();
                        },
                      }
                    ),
                  { alpha: [ROLE_TOPIC] }
                );
              })
            );
          }

          for (const listenerRejects of [false, true]) {
            test(
              `local opening convergence: ${listenerRejects ? "HTTP 400 decision consumes" : "credential notSent before fetch preserves"} the recovery exclusion`,
              inRow(async () => {
                let failing = false;
                const preparations: { readonly method: string; readonly path: string }[] = [];
                const preflight = new Error("test credential source unavailable");
                const realSettings = sessionSettingsModule.sessionSettings;
                const settings = spyOn(sessionSettingsModule, "sessionSettings").mockImplementation(
                  async (...args) => {
                    const loaded = await realSettings(...args);
                    if (!loaded.envoy.enabled) return loaded;
                    return {
                      ...loaded,
                      envoy: {
                        ...loaded.envoy,
                        credential: {
                          scheme: "Bearer" as const,
                          allowAnonymousFallback: false as const,
                          headers: (method: string, url: string) => {
                            const path = new URL(url).pathname;
                            if (failing) {
                              preparations.push({ method, path });
                              if (!listenerRejects || path !== "/v1/interests/subscribe") {
                                throw preflight;
                              }
                            }
                            return {};
                          },
                          secret: () => "",
                        },
                        noCredential: undefined,
                      },
                    };
                  }
                );
                try {
                  await withRefusedOpening(
                    `convergence-preflight-${listenerRejects}`,
                    async (session, a, calls, interrupt, pending) => {
                      await interrupt();
                      await Promise.all(pending);
                      const rejected = listenerRejects
                        ? session.hold(agent(a), () =>
                            Response.json({ error: "registration rejected" }, { status: 400 })
                          )
                        : undefined;
                      rejected?.release();
                      failing = true;
                      const failedFrom = calls.length;
                      try {
                        await session.host.switchTo(a);
                        expect(
                          preparations.some(
                            (call) => call.method === "GET" && call.path === `/v1/interests/${a}`
                          )
                        ).toBe(true);
                        expect(
                          preparations.some((call) => call.path === "/v1/interests/unsubscribe")
                        ).toBe(true);
                        expect(
                          preparations.some((call) => call.path === "/v1/interests/subscribe")
                        ).toBe(true);
                        const failedWire = calls
                          .slice(failedFrom)
                          .filter((call) => call.path === "/v1/interests/subscribe");
                        if (listenerRejects) {
                          expect(failedWire).toHaveLength(1);
                          expect(failedWire[0]).toMatchObject({
                            status: 400,
                            body: { session_id: a },
                          });
                          expect(failedWire[0]?.body.topics).not.toContain(OTHER);
                        } else {
                          expect(calls.slice(failedFrom)).toEqual([]);
                        }
                        expect(session.host.context.sessionManager.getSessionId()).toBe(a);
                        expect(recordedTopics(session)).toContain(OTHER);
                      } finally {
                        failing = false;
                        rejected?.release();
                      }
                      session.answerReads(a, "row");
                      session.answerHolders({ [REVIEWER]: a });
                      const from = calls.length;
                      await session.host.switchTo(a);
                      const recovered = calls.slice(from);
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/interests/${a}` && call.status === 200
                        )?.answer
                      ).toMatchObject({
                        session_id: a,
                        topics: expect.arrayContaining([OWN, OTHER]),
                      });
                      expect(
                        recovered.some(
                          (call) => call.path === "/v1/roles/set" && call.status === 200
                        )
                      ).toBe(false);
                      const wire = recovered.find(
                        (call) => call.path === "/v1/interests/subscribe"
                      );
                      expect(wire).toBeDefined();
                      expect(wire?.body.topics).toContain(OWN);
                      expect(wire?.body.topics).not.toContain(ROLE_TOPIC);
                      expect(topicsOf(wire).includes(OTHER)).toBe(listenerRejects);
                      expect(recordedTopics(session)).toContain(OTHER);
                      expect(await session.frame(OTHER, `${a}-after-preflight`)).toBe(
                        listenerRejects ? 1 : 0
                      );
                      expect(await session.frame(OWN, `${a}-own`)).toBe(1);
                    }
                  );
                } finally {
                  failing = false;
                  settings.mockRestore();
                }
              })
            );
          }

          test(
            "local opening convergence: a second same-visit stale 403 unions both owed subjects",
            inRow(async () => {
              let observing = false;
              let ownCalls = 0;
              const restorables: { mockRestore(): void }[] = [];
              const realLane = registrationLanes.registrationLane;
              const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
                (options) => {
                  const lane = realLane(options);
                  const register = lane.register;
                  restorables.push(
                    spyOn(lane, "register").mockImplementation((own) => {
                      if (observing && own !== undefined) ownCalls += 1;
                      return register(own);
                    })
                  );
                  return lane;
                }
              );
              try {
                await withRefusedOpening(
                  "convergence-union",
                  async (session, a, calls, interrupt, pending) => {
                    await interrupt();
                    await Promise.all(pending);
                    const second = session.holdSettled(agent(a), () =>
                      Response.json(projectRefusal([SECOND_OTHER], "topic_not_in_project"), {
                        status: 403,
                      })
                    );
                    try {
                      pushNatsStatus("reconnect");
                      await waitFor(
                        "the second refusal's captured state-only registration",
                        () => second.at() >= 0
                      );
                      expect(session.received[second.at()]?.topics).toContain(SECOND_OTHER);
                      expect(session.received[second.at()]?.topics).not.toContain(OTHER);
                      session.answerReads(a, "row");
                      session.answerHolders({ [REVIEWER]: a });
                      observing = true;
                      const before = ownCalls;
                      const recovering = session.host.switchTo(a);
                      pending.push(recovering);
                      await waitFor(
                        "the first recovery waiting behind the second refusal",
                        () => ownCalls > before
                      );
                      expect((await session.followed()).includes(REVIEWS)).toBe(true);
                      expect((await session.followed()).includes(OTHER)).toBe(false);
                      expect(recordedTopics(session)).toEqual(
                        expect.arrayContaining([OWN, OTHER, SECOND_OTHER])
                      );
                      await changeBranch(
                        session,
                        [
                          ...session.host.context.sessionManager.getEntries(),
                          roleRecord(QUEUED_ROLE),
                        ],
                        pending
                      );
                      session.answerReads(a, "unknown");
                      const refusedFrom = calls.length;
                      second.release();
                      await Promise.all(pending);
                      expect(session.notices(SECOND_OTHER)).toBeGreaterThan(0);
                      expect(
                        calls.some(
                          (call) =>
                            call.path === "/v1/interests/subscribe" &&
                            call.status === 403 &&
                            typeof call.answer === "object" &&
                            call.answer !== null &&
                            "refused" in call.answer &&
                            Array.isArray(call.answer.refused) &&
                            call.answer.refused.includes(SECOND_OTHER)
                        )
                      ).toBe(true);
                      const refreshed = calls.slice(refusedFrom);
                      const row = refreshed.find(
                        (call) => call.path === `/v1/interests/${a}` && call.status === 503
                      );
                      expect(row).toBeDefined();
                      const wire = refreshed.find(
                        (call) =>
                          call.path === "/v1/interests/subscribe" &&
                          call.sentAt > (row?.answeredAt ?? Number.POSITIVE_INFINITY)
                      );
                      expect(wire).toBeDefined();
                      expect(
                        refreshed.some(
                          (call) => call.path === "/v1/roles/set" && call.status === 200
                        )
                      ).toBe(false);
                      expect(recordedTopics(session)).toEqual(
                        expect.arrayContaining([OWN, OTHER, SECOND_OTHER])
                      );
                      expect(wire?.body.topics).toContain(OWN);
                      expect(wire?.body.topics).not.toContain(ROLE_TOPIC);
                      expect(wire?.body.topics).not.toContain(REVIEWS);
                      expect(wire?.body.topics).not.toContain(OTHER);
                      expect(wire?.body.topics).not.toContain(SECOND_OTHER);
                      session.answerReads(a, "row");
                      const laterFrom = calls.length;
                      await session.host.switchTo(a);
                      const later = calls
                        .slice(laterFrom)
                        .find((call) => call.path === "/v1/interests/subscribe");
                      expect(later?.body.topics).toEqual(
                        expect.arrayContaining([OWN, OTHER, SECOND_OTHER])
                      );
                      expect(await session.frame(OTHER, `${a}-other-restored`)).toBe(1);
                      expect(await session.frame(SECOND_OTHER, `${a}-second-restored`)).toBe(1);
                      expect(await session.frame(OWN, `${a}-independent`)).toBe(1);
                    } finally {
                      observing = false;
                      second.release();
                    }
                  },
                  { independent: [OWN, OTHER, SECOND_OTHER] }
                );
              } finally {
                creating.mockRestore();
                for (const restorable of restorables) restorable.mockRestore();
              }
            })
          );

          test(
            "local owner boundary: a rejected role registration retires the exclusion used by a waiting recovery",
            inRow(async () => {
              let failing = false;
              let refusedPreparations = 0;
              const realSettings = sessionSettingsModule.sessionSettings;
              const settings = spyOn(sessionSettingsModule, "sessionSettings").mockImplementation(
                async (...args) => {
                  const loaded = await realSettings(...args);
                  if (!loaded.envoy.enabled) return loaded;
                  return {
                    ...loaded,
                    envoy: {
                      ...loaded.envoy,
                      credential: {
                        scheme: "Bearer" as const,
                        allowAnonymousFallback: false as const,
                        headers: (method: string, url: string) => {
                          if (
                            failing &&
                            method === "POST" &&
                            new URL(url).pathname === "/v1/interests/subscribe"
                          ) {
                            refusedPreparations += 1;
                            throw new Error("test registration credential unavailable");
                          }
                          return {};
                        },
                        secret: () => "",
                      },
                      noCredential: undefined,
                    },
                  };
                }
              );
              try {
                await withRefusedOpening(
                  "owner-boundary-retired-recovery",
                  async (session, a, calls, interrupt, pending) => {
                    await interrupt();
                    await Promise.all(pending);
                    session.answerReads(a, "unknown");
                    session.answerHolders({ [REVIEWER]: a });
                    const h1From = calls.length;
                    failing = true;
                    try {
                      await session.host.switchTo(a);
                    } finally {
                      failing = false;
                    }
                    const h1 = calls.slice(h1From);
                    expect(refusedPreparations).toBeGreaterThan(0);
                    expect(
                      h1.find((call) => call.path === `/v1/interests/${a}` && call.status === 503)
                    ).toBeDefined();
                    expect(
                      h1.find(
                        (call) => call.path === `/v1/roles/${REVIEWER}` && call.status === 200
                      )?.answer
                    ).toMatchObject({ role: REVIEWER, holder: a });
                    expect(
                      h1.find(
                        (call) =>
                          call.path === "/v1/interests/unsubscribe" &&
                          topicsOf(call).includes(ROLE_TOPIC) &&
                          call.status === 200
                      )
                    ).toBeDefined();
                    expect(h1.filter((call) => call.path === "/v1/interests/subscribe")).toEqual(
                      []
                    );
                    expect(h1.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                    expect((await session.followed()).includes(OTHER)).toBe(false);
                    expect(recordedTopics(session)).toEqual(expect.arrayContaining([OWN, OTHER]));
                    const rejected = session.hold(ROLE_TOPIC, () =>
                      Response.json({ error: "role registration rejected" }, { status: 400 })
                    );
                    const gate = Promise.withResolvers<void>();
                    const grantFrom = calls.length;
                    const grant = await parkClaim(session, ROLE);
                    pending.push(grant.claiming);
                    let h2: Promise<unknown> | undefined;
                    try {
                      grant.release();
                      await waitFor(
                        "the confirmed R grant's registration parked on the wire",
                        () => rejected.at() >= 0
                      );
                      expect(
                        calls.slice(grantFrom).find((call) => call.path === "/v1/roles/set")
                      ).toMatchObject({
                        status: 200,
                        body: { session_id: a, role: ROLE },
                        answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                      });
                      expect(session.received[rejected.at()]?.topics).toContain(ROLE_TOPIC);
                      expect(session.received[rejected.at()]?.topics).not.toContain(OTHER);
                      session.answerReads(a, [agent(a), ROLE_TOPIC, OWN, OTHER], gate.promise);
                      session.answerHolders({ [ROLE]: a });
                      const h2From = calls.length;
                      h2 = session.host.switchTo(a);
                      pending.push(h2);
                      await waitFor("H2's interest read after the grant's invalidations", () =>
                        calls.slice(h2From).some((call) => call.path === `/v1/interests/${a}`)
                      );
                      expect(
                        calls.slice(h2From).find((call) => call.path === `/v1/interests/${a}`)
                          ?.status
                      ).toBeUndefined();
                      rejected.release();
                      expect((await grant.claiming).isError).not.toBe(true);
                      const decided = calls
                        .slice(h1From)
                        .filter((call) => call.path === "/v1/interests/subscribe");
                      expect(decided).toHaveLength(1);
                      expect(decided[0]).toMatchObject({ status: 400, body: { session_id: a } });
                      expect(topicsOf(decided[0])).toContain(ROLE_TOPIC);
                      expect(topicsOf(decided[0])).not.toContain(OTHER);
                      expect(
                        calls.slice(h2From).find((call) => call.path === `/v1/interests/${a}`)
                          ?.status
                      ).toBeUndefined();
                      gate.resolve();
                      await h2;
                      const recovered = calls.slice(h2From);
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/interests/${a}` && call.status === 200
                        )?.answer
                      ).toMatchObject({
                        session_id: a,
                        topics: expect.arrayContaining([OWN, OTHER]),
                      });
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/roles/${ROLE}` && call.status === 200
                        )?.answer
                      ).toMatchObject({ role: ROLE, holder: a });
                      expect(
                        recovered.some(
                          (call) => call.path === "/v1/roles/set" && call.status === 200
                        )
                      ).toBe(false);
                      const fresh = recovered.find(
                        (call) => call.path === "/v1/interests/subscribe"
                      );
                      expect(fresh).toMatchObject({ status: 200, body: { session_id: a } });
                      expect(topicsOf(fresh)).toEqual(expect.arrayContaining([OWN, ROLE_TOPIC]));
                      expect(recordedTopics(session)).toContain(OTHER);
                      expect(topicsOf(fresh)).toContain(OTHER);
                      expect(await session.frame(OTHER, `${a}-retired-exclusion`)).toBe(1);
                      expect(await session.frame(OWN, `${a}-independent`)).toBe(1);
                    } finally {
                      grant.release();
                      rejected.release();
                      gate.resolve();
                      await Promise.allSettled([grant.claiming, h2]);
                    }
                  },
                  { replacementTopics: [] }
                );
              } finally {
                failing = false;
                settings.mockRestore();
              }
            })
          );

          test(
            "local owner boundary: obsolete opening cleanup preserves an unaccepted independent subscribe",
            inRow(async () => {
              let observing = false;
              let ownCalls = 0;
              const restorables: { mockRestore(): void }[] = [];
              const realLane = registrationLanes.registrationLane;
              const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
                (options) => {
                  const lane = realLane(options);
                  const register = lane.register;
                  restorables.push(
                    spyOn(lane, "register").mockImplementation((own) => {
                      if (observing && own !== undefined) ownCalls += 1;
                      return register(own);
                    })
                  );
                  return lane;
                }
              );
              try {
                await withRefusedOpening(
                  "owner-boundary-pending-cleanup",
                  async (session, a, calls, _interrupt, pending) => {
                    const staleFrom = calls.length;
                    await session.host.treeTo([
                      ...session.host.context.sessionManager.getEntries(),
                      roleRecord(REVIEWER),
                    ]);
                    expect(
                      calls
                        .slice(staleFrom)
                        .filter((call) => call.path === "/v1/interests/subscribe")
                    ).toEqual([]);
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                    expect(session.row(a)).toContain(ROLE_TOPIC);
                    expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                    const older = session.hold(agent(a));
                    let subscribing: Promise<ToolResult> | undefined;
                    let recovering: Promise<unknown> | undefined;
                    try {
                      pushNatsStatus("reconnect");
                      await waitFor(
                        "the older T-free state registration on the wire",
                        () => older.at() >= 0
                      );
                      expect(session.received[older.at()]?.topics).toContain(agent(a));
                      expect(session.received[older.at()]?.topics).toContain(OWN);
                      expect(session.received[older.at()]?.topics).not.toContain(ROLE_TOPIC);
                      const pendingFrom = calls.length;
                      const beforeSubscribe = ownCalls;
                      let subscribed = false;
                      observing = true;
                      const subscription = session
                        .tool("envoy_subscribe", { topics: [ROLE_TOPIC] })
                        .then((answer) => {
                          subscribed = true;
                          return answer;
                        });
                      subscribing = subscription;
                      pending.push(subscription);
                      await waitFor(
                        "the real T subscribe queued before its payload capture",
                        () => ownCalls > beforeSubscribe
                      );
                      expect(subscribed).toBe(false);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      expect(session.received).toHaveLength(older.at() + 1);
                      session.answerReads(a, [agent(a), ROLE_TOPIC, OWN]);
                      session.answerHolders({ [REVIEWER]: a });
                      const recoveryFrom = calls.length;
                      const beforeRecovery = ownCalls;
                      recovering = session.host.switchTo(a);
                      pending.push(recovering);
                      await waitFor(
                        "S recovery queued after its obsolete-opening cleanup",
                        () => ownCalls > beforeRecovery
                      );
                      const recovered = calls.slice(recoveryFrom);
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/interests/${a}` && call.status === 200
                        )?.answer
                      ).toMatchObject({
                        session_id: a,
                        topics: expect.arrayContaining([ROLE_TOPIC, OWN]),
                      });
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/roles/${REVIEWER}` && call.status === 200
                        )?.answer
                      ).toMatchObject({ role: REVIEWER, holder: a });
                      expect((await session.followed()).includes(REVIEWS)).toBe(true);
                      expect(subscribed).toBe(false);
                      expect(session.received).toHaveLength(older.at() + 1);
                      expect(
                        calls
                          .slice(pendingFrom)
                          .filter((call) => call.path === "/v1/interests/subscribe")
                      ).toEqual([]);
                      expect(recordedTopics(session)).toContain(OWN);
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                      expect(
                        recovered.some(
                          (call) =>
                            call.path === "/v1/interests/unsubscribe" &&
                            topicsOf(call).includes(ROLE_TOPIC)
                        )
                      ).toBe(false);
                      older.release();
                      const answer = await subscription;
                      await recovering;
                      expect(answer.details).toMatchObject({ added: [ROLE_TOPIC], already: [] });
                      expect(answer.details.registrationError).toBeUndefined();
                      const carrying = calls
                        .slice(pendingFrom)
                        .find(
                          (call) =>
                            call.path === "/v1/interests/subscribe" &&
                            topicsOf(call).includes(ROLE_TOPIC)
                        );
                      expect(carrying).toMatchObject({ status: 200, body: { session_id: a } });
                      expect(recordedTopics(session)).toEqual(
                        expect.arrayContaining([OWN, ROLE_TOPIC])
                      );
                      expect(await session.frame(ROLE_TOPIC, `${a}-independent-T`)).toBe(1);
                      expect(await session.frame(OWN, `${a}-own`)).toBe(1);
                    } finally {
                      observing = false;
                      older.release();
                      await Promise.allSettled([subscribing, recovering]);
                    }
                  },
                  { independent: [OWN] }
                );
              } finally {
                creating.mockRestore();
                for (const restorable of restorables) restorable.mockRestore();
              }
            })
          );

          for (const recovery of [false, true]) {
            test(
              `local owner boundary: A keeps its replay refusal after B's failed projection: ${recovery ? "recovery reopening" : "direct restart carry"}`,
              inRow(async () => {
                const query = `owner-boundary-projection-${recovery}`;
                const a = `ses_${query.replaceAll("-", "_")}`;
                const b = `${a}_b`;
                const returnHolder = recovery ? a : `${a}_other`;
                await withRoleTopic(() =>
                  withToolTopics(
                    query,
                    (session) =>
                      withTopicWire(session, async (calls) => {
                        const grant = await parkClaim(session, ROLE);
                        grant.release();
                        expect((await grant.claiming).isError).not.toBe(true);
                        expect(
                          calls.find((call) => call.path === "/v1/roles/set" && call.status === 200)
                        ).toMatchObject({
                          body: { session_id: a, role: ROLE },
                          answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                        });
                        const own = await session.tool("envoy_subscribe", { topics: [OWN] });
                        expect(own.details.registrationError).toBeUndefined();
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                        expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                        const removalFrom = calls.length;
                        session.removal(ROLE_TOPIC, new Date());
                        await waitFor("A's accepted fresh held-opening removal", () =>
                          natsState.published.some(
                            (message) =>
                              message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                              new TextDecoder().decode(message.data) === "done"
                          )
                        );
                        await settle();
                        expect(
                          calls
                            .slice(removalFrom)
                            .find(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                topicsOf(call).includes(ROLE_TOPIC) &&
                                call.status === 200
                            )
                        ).toBeDefined();
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                        expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                        expect(await session.frame(ROLE_TOPIC, `${a}-accepted-removal`)).toBe(0);
                        session.answerHolders({ [ROLE]: b });
                        const projectionFrom = calls.length;
                        const acceptB = session.answerAll(agent(b), "unavailable");
                        try {
                          await session.host.switchTo(b);
                          const projected = calls.slice(projectionFrom);
                          expect(
                            projected.find(
                              (call) =>
                                call.path === `/v1/roles/${ROLE}` &&
                                call.hostAtSend === b &&
                                call.status === 200
                            )?.answer
                          ).toMatchObject({ role: ROLE, holder: b });
                          expect(
                            projected.some(
                              (call) =>
                                call.path === "/v1/interests/subscribe" &&
                                call.body.session_id === b &&
                                call.status === 503 &&
                                topicsOf(call).includes(ROLE_TOPIC)
                            )
                          ).toBe(true);
                          expect(projected.filter((call) => call.path === "/v1/roles/set")).toEqual(
                            []
                          );
                          expect(
                            projected.some(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                topicsOf(call).includes(`notifications.role.${ROLE}`)
                            )
                          ).toBe(false);
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                          expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                          acceptB();
                          session.answerReads(a, "row");
                          session.answerHolders({ [ROLE]: returnHolder });
                          const first = session.hold(agent(a));
                          const returnFrom = calls.length;
                          const returning = session.host.switchTo(a, "resume");
                          try {
                            await waitFor(
                              "A's first return registration without a new grant",
                              () => first.at() >= 0
                            );
                            const returned = calls.slice(returnFrom);
                            expect(
                              returned.find(
                                (call) => call.path === `/v1/roles/${ROLE}` && call.status === 200
                              )?.answer
                            ).toMatchObject({ role: ROLE, holder: returnHolder });
                            expect(
                              returned.filter((call) => call.path === "/v1/roles/set")
                            ).toEqual([]);
                            expect(
                              returned.some(
                                (call) =>
                                  call.path === "/v1/interests/unsubscribe" &&
                                  topicsOf(call).includes(`notifications.role.${ROLE}`)
                              )
                            ).toBe(false);
                            expect(recordedTopics(session)).toContain(OWN);
                            expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                            expect(session.received[first.at()]?.topics).toContain(OWN);
                            expect(session.received[first.at()]?.topics).not.toContain(ROLE_TOPIC);
                            expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                          } finally {
                            first.release();
                            await returning;
                          }
                          expect(await session.frame(ROLE_TOPIC, `${a}-no-new-grant`)).toBe(0);
                          expect(await session.frame(OWN, `${a}-continuing-own`)).toBe(1);
                          if (recovery) {
                            const later = await parkClaim(session, ROLE);
                            later.release();
                            expect((await later.claiming).isError).not.toBe(true);
                            expect(await session.frame(ROLE_TOPIC, `${a}-genuine-grant`)).toBe(1);
                          }
                        } finally {
                          acceptB();
                        }
                      }),
                    {
                      firstID: a,
                      transcripts: true,
                      rows: true,
                      claims: "409self",
                      records: { [a]: [roleRecord(ROLE)], [b]: [roleRecord(ROLE)] },
                      drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                    }
                  )
                );
              })
            );
          }

          test(
            "local owner boundary: a confirmed same-role transfer opens B without inheriting A's replay refusal",
            inRow(async () => {
              const query = "owner-boundary-confirmed-transfer";
              const a = "ses_owner_boundary_confirmed_transfer";
              const b = `${a}_b`;
              await withRoleTopic(() =>
                withToolTopics(
                  query,
                  (session) =>
                    withTopicWire(session, async (calls) => {
                      const grant = await parkClaim(session, ROLE);
                      grant.release();
                      expect((await grant.claiming).isError).not.toBe(true);
                      expect(
                        calls.find((call) => call.path === "/v1/roles/set" && call.status === 200)
                      ).toMatchObject({
                        body: { session_id: a, role: ROLE },
                        answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                      });
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                      const removalFrom = calls.length;
                      session.removal(ROLE_TOPIC, new Date());
                      await waitFor("A's accepted fresh refusal before the owner transfer", () =>
                        natsState.published.some(
                          (message) =>
                            message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                            new TextDecoder().decode(message.data) === "done"
                        )
                      );
                      await settle();
                      expect(
                        calls
                          .slice(removalFrom)
                          .find(
                            (call) =>
                              call.path === "/v1/interests/unsubscribe" &&
                              topicsOf(call).includes(ROLE_TOPIC) &&
                              call.status === 200
                          )
                      ).toBeDefined();
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      session.answerHolders({ [ROLE]: a });
                      const transfer = session.holdClaim();
                      const from = calls.length;
                      const switching = session.host.switchTo(b);
                      try {
                        await waitFor("B's actual same-role transfer request", transfer.arrived);
                        const beforeGrant = calls.slice(from);
                        expect(
                          beforeGrant.find(
                            (call) =>
                              call.path === `/v1/roles/${ROLE}` &&
                              call.hostAtSend === b &&
                              call.status === 200
                          )?.answer
                        ).toMatchObject({ role: ROLE, holder: a });
                        expect(
                          beforeGrant.find((call) => call.path === "/v1/roles/set")?.body
                        ).toMatchObject({
                          session_id: b,
                          role: ROLE,
                          soft: true,
                          previous_session_id: a,
                        });
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                        expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                        transfer.release();
                        await switching;
                        session.answerHolders({ [ROLE]: b });
                        const transferred = calls.slice(from);
                        expect(
                          transferred.find((call) => call.path === "/v1/roles/set")
                        ).toMatchObject({
                          status: 200,
                          body: { session_id: b, role: ROLE },
                          answer: { session_id: b, topics: [`notifications.role.${ROLE}`] },
                        });
                        expect(
                          transferred.some(
                            (call) =>
                              call.path === "/v1/interests/unsubscribe" &&
                              topicsOf(call).includes(`notifications.role.${ROLE}`)
                          )
                        ).toBe(false);
                        expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                        expect(
                          transferred.some(
                            (call) =>
                              call.path === "/v1/interests/subscribe" &&
                              call.body.session_id === b &&
                              call.status === 200 &&
                              topicsOf(call).includes(ROLE_TOPIC)
                          )
                        ).toBe(true);
                        expect(await session.frame(ROLE_TOPIC, `${b}-confirmed-owner`)).toBe(1);
                      } finally {
                        transfer.release();
                        await Promise.allSettled([switching]);
                      }
                    }),
                  {
                    firstID: a,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    records: { [a]: [roleRecord(ROLE)], [b]: [roleRecord(ROLE)] },
                    drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                  }
                )
              );
            })
          );

          test(
            "local owner boundary: an actual expired late claim cannot reopen an excluded configured topic on readoption",
            inRow(() =>
              withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, async () => {
                const query = "owner-boundary-late-readoption";
                const a = "ses_owner_boundary_late_readoption";
                let failing = false;
                let refusedPreparations = 0;
                const realSettings = sessionSettingsModule.sessionSettings;
                const settings = spyOn(sessionSettingsModule, "sessionSettings").mockImplementation(
                  async (...args) => {
                    const loaded = await realSettings(...args);
                    if (!loaded.envoy.enabled) return loaded;
                    return {
                      ...loaded,
                      envoy: {
                        ...loaded.envoy,
                        credential: {
                          scheme: "Bearer" as const,
                          allowAnonymousFallback: false as const,
                          headers: (method: string, url: string) => {
                            const path = new URL(url).pathname;
                            if (
                              failing &&
                              method === "POST" &&
                              path === "/v1/interests/subscribe"
                            ) {
                              refusedPreparations += 1;
                              throw new Error("test main-registration credential unavailable");
                            }
                            if (
                              failing &&
                              refusedPreparations > 0 &&
                              method === "GET" &&
                              path === `/v1/interests/${a}`
                            ) {
                              failing = false;
                            }
                            return {};
                          },
                          secret: () => "",
                        },
                        noCredential: undefined,
                      },
                    };
                  }
                );
                try {
                  await withRefusedOpening(
                    query,
                    async (session, id, calls, interrupt, pending) => {
                      expect(id).toBe(a);
                      const lateFrom = calls.length;
                      await onPassClock(async (clock) => {
                        const claim = session.holdClaim();
                        const claiming = session.tool("envoy_role_set", { role: REVIEWER });
                        try {
                          await clock.hold("S's real claim before its deadline", claim.arrived);
                          const abandoned = claiming.then(
                            (answer) => ({ error: answer.isError === true }),
                            () => ({ error: true })
                          );
                          expect(
                            await clock.stepping("the expired S tool claim", abandoned, 1_100)
                          ).toEqual({ error: true });
                          expect(
                            calls.slice(lateFrom).find((call) => call.path === "/v1/roles/set")
                              ?.status
                          ).toBeUndefined();
                          claim.release();
                          await clock.hold("the expired S claim's actual late 200", () =>
                            calls
                              .slice(lateFrom)
                              .some((call) => call.path === "/v1/roles/set" && call.status === 200)
                          );
                          expect(
                            calls.slice(lateFrom).find((call) => call.path === "/v1/roles/set")
                          ).toMatchObject({
                            status: 200,
                            body: { session_id: a, role: REVIEWER },
                            answer: { session_id: a, topics: [`notifications.role.${REVIEWER}`] },
                          });
                          await clock.run(
                            "the late claim's public no-current-hold check",
                            expect(
                              subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER)
                            ).rejects.toBeInstanceOf(RoleNotHeldError)
                          );
                        } finally {
                          claim.release();
                          await claiming.catch(() => undefined);
                        }
                      });
                      const afterLate = calls.length;
                      await interrupt();
                      await Promise.all(pending);
                      const deferred = calls.slice(afterLate);
                      expect(deferred.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                      expect(
                        deferred.some(
                          (call) =>
                            call.path === "/v1/interests/unsubscribe" &&
                            topicsOf(call).includes(`notifications.role.${REVIEWER}`)
                        )
                      ).toBe(false);
                      expect(
                        deferred.some(
                          (call) =>
                            call.path === "/v1/interests/unsubscribe" &&
                            topicsOf(call).includes(ROLE_TOPIC) &&
                            call.status === 200
                        )
                      ).toBe(false);
                      expect(session.row(a)).toContain(ROLE_TOPIC);
                      expect((await session.followed()).includes(OTHER)).toBe(false);
                      await expect(
                        subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER)
                      ).rejects.toBeInstanceOf(RoleNotHeldError);
                      expect(recordedTopics(session)).toEqual(expect.arrayContaining([OWN, OTHER]));
                      session.answerReads(a, [agent(a), ROLE_TOPIC, OWN, OTHER]);
                      session.answerHolders({ [REVIEWER]: a });
                      const recoveryFrom = calls.length;
                      failing = true;
                      try {
                        await session.host.switchTo(a);
                      } finally {
                        failing = false;
                      }
                      const recovered = calls.slice(recoveryFrom);
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/interests/${a}` && call.status === 200
                        )?.answer
                      ).toMatchObject({
                        session_id: a,
                        topics: expect.arrayContaining([ROLE_TOPIC, OWN, OTHER]),
                      });
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/roles/${REVIEWER}` && call.status === 200
                        )?.answer
                      ).toMatchObject({ role: REVIEWER, holder: a });
                      const cleanup = recovered.find(
                        (call) =>
                          call.path === "/v1/interests/unsubscribe" &&
                          topicsOf(call).includes(ROLE_TOPIC) &&
                          call.status === 200
                      );
                      expect(cleanup).toBeDefined();
                      expect(session.row(a)).not.toContain(ROLE_TOPIC);
                      expect(refusedPreparations).toBeGreaterThan(0);
                      expect(
                        calls.slice(afterLate).filter((call) => call.path === "/v1/roles/set")
                      ).toEqual([]);
                      expect(
                        calls
                          .slice(lateFrom)
                          .filter(
                            (call) =>
                              call.path === "/v1/roles/set" &&
                              call.body.role === REVIEWER &&
                              call.status === 200
                          )
                      ).toHaveLength(1);
                      expect(recordedTopics(session)).toEqual(expect.arrayContaining([OWN, OTHER]));
                      await session.reconnect();
                      const firstActual = calls
                        .slice(recoveryFrom)
                        .find((call) => call.path === "/v1/interests/subscribe");
                      expect(firstActual).toMatchObject({ status: 200, body: { session_id: a } });
                      expect(cleanup?.answeredAt).toBeLessThan(firstActual?.sentAt ?? 0);
                      expect(topicsOf(firstActual)).toContain(OWN);
                      expect(topicsOf(firstActual)).not.toContain(OTHER);
                      expect(await session.frame(OWN, `${a}-independent`)).toBe(1);
                      expect(await session.frame(OTHER, `${a}-old-grant-excluded`)).toBe(0);
                      const shutdown = session.host.fixture.handlers.get("session_shutdown");
                      if (shutdown === undefined)
                        throw new Error("the extension has no shutdown hook");
                      const stopFrom = calls.length;
                      let stopped = false;
                      pending.push(
                        Promise.resolve(shutdown({}, session.host.context)).then(() => {
                          stopped = true;
                        })
                      );
                      await waitFor(
                        "the stop's explicit S release or completed shutdown",
                        () =>
                          stopped ||
                          calls
                            .slice(stopFrom)
                            .some(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                topicsOf(call).includes(`notifications.role.${REVIEWER}`) &&
                                call.status !== undefined
                            )
                      );
                      expect(
                        calls
                          .slice(stopFrom)
                          .find(
                            (call) =>
                              call.path === "/v1/interests/unsubscribe" &&
                              topicsOf(call).includes(`notifications.role.${REVIEWER}`)
                          )
                      ).toMatchObject({
                        status: 200,
                        body: {
                          session_id: a,
                          topics: [`notifications.role.${REVIEWER}`],
                          client_instance_id: expect.any(String),
                        },
                      });
                    },
                    { replacementTopics: [OTHER] }
                  );
                } finally {
                  failing = false;
                  settings.mockRestore();
                }
              })
            )
          );

          test(
            "local authority model: noncontinuing C does not inherit A's independently owned held topic after failed B continuation",
            inRow(async () => {
              const query = "authority-model-noncontinuing-c";
              const a = "ses_authority_model_noncontinuing_c";
              const b = `${a}_b`;
              const c = `${a}_c`;
              await withRoleTopic(() =>
                withToolTopics(
                  query,
                  (session) =>
                    withTopicWire(session, async (calls) => {
                      const own = await session.tool("envoy_subscribe", { topics: [ROLE_TOPIC] });
                      expect(own.details.registrationError).toBeUndefined();
                      expect(recordedTopics(session)).toContain(ROLE_TOPIC);
                      const grantFrom = calls.length;
                      const grant = await parkClaim(session, ROLE);
                      grant.release();
                      expect((await grant.claiming).isError).not.toBe(true);
                      expect(
                        calls.slice(grantFrom).find((call) => call.path === "/v1/roles/set")
                      ).toMatchObject({
                        status: 200,
                        body: { session_id: a, role: ROLE },
                        answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                      });
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                      expect(recordedTopics(session)).toContain(ROLE_TOPIC);
                      session.answerHolders({ [ROLE]: a });
                      const bFrom = calls.length;
                      const stopFailingB = session.answerAll(agent(b), "unavailable");
                      try {
                        await session.host.switchTo(b);
                      } finally {
                        stopFailingB();
                      }
                      const bCalls = calls.slice(bFrom);
                      expect(
                        bCalls.find(
                          (call) =>
                            call.path === `/v1/roles/${ROLE}` &&
                            call.hostAtSend === b &&
                            call.status === 200
                        )?.answer
                      ).toMatchObject({ role: ROLE, holder: a });
                      expect(
                        bCalls.some(
                          (call) =>
                            call.path === "/v1/interests/subscribe" &&
                            call.body.session_id === b &&
                            call.status === 503
                        )
                      ).toBe(true);
                      expect(bCalls.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      const cFrom = calls.length;
                      await session.host.switchTo(c, "new");
                      expect(
                        session.host.context.sessionManager
                          .getBranch?.()
                          .some(
                            (entry) =>
                              typeof entry === "object" &&
                              entry !== null &&
                              "customType" in entry &&
                              entry.customType === "envoy-role-claim"
                          )
                      ).toBe(false);
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      const firstC = calls
                        .slice(cFrom)
                        .find(
                          (call) =>
                            call.path === "/v1/interests/subscribe" && call.body.session_id === c
                        );
                      expect(firstC).toMatchObject({ status: 200, body: { session_id: c } });
                      expect(topicsOf(firstC)).not.toContain(ROLE_TOPIC);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                      expect(await session.frame(ROLE_TOPIC, `${c}-no-inherited-topic`)).toBe(0);
                    }),
                  {
                    firstID: a,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    records: { [b]: [roleRecord(ROLE)] },
                    drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                  }
                )
              );
            })
          );

          test(
            "local authority model: inconclusive same-role recovery preserves a live hold's replay refusal",
            inRow(async () => {
              const query = "authority-model-inconclusive-recovery";
              const a = "ses_authority_model_inconclusive_recovery";
              let initialReadStatus: number | undefined;
              await withRoleTopic(() =>
                withToolTopics(
                  query,
                  (session) =>
                    withTopicWire(session, async (calls) => {
                      expect(initialReadStatus).toBe(503);
                      const grantFrom = calls.length;
                      const grant = await parkClaim(session, ROLE);
                      grant.release();
                      expect((await grant.claiming).isError).not.toBe(true);
                      expect(
                        calls.slice(grantFrom).find((call) => call.path === "/v1/roles/set")
                      ).toMatchObject({
                        status: 200,
                        body: { session_id: a, role: ROLE },
                        answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                      });
                      const own = await session.tool("envoy_subscribe", { topics: [OWN] });
                      expect(own.details.registrationError).toBeUndefined();
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      const removalFrom = calls.length;
                      session.removal(ROLE_TOPIC, new Date());
                      await waitFor("A's accepted fresh held-opening removal", () =>
                        natsState.published.some(
                          (message) =>
                            message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                            new TextDecoder().decode(message.data) === "done"
                        )
                      );
                      await settle();
                      expect(
                        calls
                          .slice(removalFrom)
                          .find(
                            (call) =>
                              call.path === "/v1/interests/unsubscribe" &&
                              topicsOf(call).includes(ROLE_TOPIC) &&
                              call.status === 200
                          )
                      ).toBeDefined();
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                      expect(session.received.at(-1)?.topics).not.toContain(ROLE_TOPIC);
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                      session.answerReads(a, [agent(a), OWN]);
                      session.answerHolders("unknown");
                      const recoveryFrom = calls.length;
                      await session.host.switchTo(a);
                      await subscribeLegionNotice(a, NOTICE, session.host.context, ROLE);
                      const recovered = calls.slice(recoveryFrom);
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/interests/${a}` && call.status === 200
                        )?.answer
                      ).toMatchObject({ session_id: a, topics: [agent(a), OWN] });
                      expect(
                        recovered.some(
                          (call) => call.path === `/v1/roles/${ROLE}` && call.status === 503
                        )
                      ).toBe(true);
                      expect(recovered.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                      expect(
                        recovered.some(
                          (call) =>
                            call.path === "/v1/interests/unsubscribe" &&
                            topicsOf(call).includes(`notifications.role.${ROLE}`)
                        )
                      ).toBe(false);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                      expect(
                        recovered.some(
                          (call) =>
                            call.path === "/v1/interests/subscribe" &&
                            call.body.session_id === a &&
                            topicsOf(call).includes(ROLE_TOPIC)
                        )
                      ).toBe(false);
                      expect(await session.frame(ROLE_TOPIC, `${a}-inconclusive-recovery`)).toBe(0);
                      expect(await session.frame(OWN, `${a}-own-kept`)).toBe(1);
                    }),
                  {
                    firstID: a,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    reads: { [a]: "unknown" },
                    records: { [a]: [roleRecord(ROLE)] },
                    drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                    start: async (host) => {
                      const previous = rowFetch();
                      globalThis.fetch = standInFetch(async (input, init) => {
                        const answer = await previous(input, init);
                        if (new URL(input.toString()).pathname === `/v1/interests/${a}`)
                          initialReadStatus = answer.status;
                        return answer;
                      });
                      try {
                        await host.start();
                      } finally {
                        globalThis.fetch = previous;
                      }
                    },
                  }
                )
              );
            })
          );

          test(
            "local authority model: a late old claim obligation cannot retire or overwrite a newer confirmed owner",
            inRow(() =>
              withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, async () => {
                const query = "authority-model-late-claim-owner";
                const b = "ses_authority_model_late_claim_owner";
                const a = `${b}_a`;
                let failing = false;
                let refusedPreparations = 0;
                const realSettings = sessionSettingsModule.sessionSettings;
                const settings = spyOn(sessionSettingsModule, "sessionSettings").mockImplementation(
                  async (...args) => {
                    const loaded = await realSettings(...args);
                    if (!loaded.envoy.enabled) return loaded;
                    return {
                      ...loaded,
                      envoy: {
                        ...loaded.envoy,
                        credential: {
                          scheme: "Bearer" as const,
                          allowAnonymousFallback: false as const,
                          headers: (method: string, url: string) => {
                            if (
                              failing &&
                              method === "POST" &&
                              new URL(url).pathname === "/v1/interests/subscribe"
                            ) {
                              refusedPreparations += 1;
                              throw new Error("test main-registration credential unavailable");
                            }
                            return {};
                          },
                          secret: () => "",
                        },
                        noCredential: undefined,
                      },
                    };
                  }
                );
                try {
                  await withRoleTopic(() =>
                    withToolTopics(
                      query,
                      (session) =>
                        withTopicWire(session, async (calls) => {
                          let releaseLate: (() => void) | undefined;
                          let lateClaiming: Promise<ToolResult> | undefined;
                          const pending: Promise<unknown>[] = [];
                          try {
                            const lateFrom = calls.length;
                            await onPassClock(async (clock) => {
                              const claim = session.holdClaim();
                              releaseLate = claim.release;
                              const claiming = session.tool("envoy_role_set", { role: ROLE });
                              lateClaiming = claiming;
                              await clock.hold("B's real claim before its deadline", claim.arrived);
                              const abandoned = claiming.then(
                                (answer) => ({ error: answer.isError === true }),
                                () => ({ error: true })
                              );
                              expect(
                                await clock.stepping("B's expired tool claim", abandoned, 1_100)
                              ).toEqual({ error: true });
                              expect(
                                calls.slice(lateFrom).find((call) => call.path === "/v1/roles/set")
                                  ?.status
                              ).toBeUndefined();
                            });
                            await session.host.switchTo(a, "new");
                            const grantFrom = calls.length;
                            const grant = await parkClaim(session, ROLE);
                            pending.push(grant.claiming);
                            grant.release();
                            expect((await grant.claiming).isError).not.toBe(true);
                            const aGrant = calls
                              .slice(grantFrom)
                              .find((call) => call.path === "/v1/roles/set");
                            expect(aGrant).toMatchObject({
                              status: 200,
                              body: { session_id: a, role: ROLE },
                              answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                            });
                            expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                            releaseLate?.();
                            await waitFor("B's late 200 after A's confirmed grant", () =>
                              calls
                                .slice(lateFrom)
                                .some(
                                  (call) =>
                                    call.path === "/v1/roles/set" &&
                                    call.body.session_id === b &&
                                    call.status === 200
                                )
                            );
                            await settle();
                            const bLate = calls
                              .slice(lateFrom)
                              .find(
                                (call) =>
                                  call.path === "/v1/roles/set" && call.body.session_id === b
                              );
                            expect(bLate).toMatchObject({
                              status: 200,
                              body: { session_id: b, role: ROLE },
                              answer: { session_id: b, topics: [`notifications.role.${ROLE}`] },
                            });
                            expect(bLate?.answeredAt).toBeGreaterThan(aGrant?.answeredAt ?? 0);
                            const afterLate = calls.length;
                            session.answerHolders({ [ROLE]: a });
                            failing = true;
                            try {
                              await session.host.switchTo(b);
                            } finally {
                              failing = false;
                            }
                            const bReturn = calls.slice(afterLate);
                            expect(refusedPreparations).toBeGreaterThan(0);
                            expect(
                              bReturn.find(
                                (call) => call.path === `/v1/roles/${ROLE}` && call.status === 200
                              )?.answer
                            ).toMatchObject({ role: ROLE, holder: a });
                            expect(
                              bReturn.filter((call) => call.path === "/v1/interests/subscribe")
                            ).toEqual([]);
                            expect(bReturn.filter((call) => call.path === "/v1/roles/set")).toEqual(
                              []
                            );
                            const shutdown = session.host.fixture.handlers.get("session_shutdown");
                            if (shutdown === undefined)
                              throw new Error("the extension has no shutdown hook");
                            let stopped = false;
                            pending.push(
                              Promise.resolve(shutdown({}, session.host.context)).then(() => {
                                stopped = true;
                              })
                            );
                            await waitFor("completed shutdown", () => stopped);
                            const handBacks = calls
                              .slice(afterLate)
                              .filter(
                                (call) =>
                                  call.path === "/v1/interests/unsubscribe" &&
                                  topicsOf(call).includes(`notifications.role.${ROLE}`) &&
                                  call.status === 200
                              );
                            expect(
                              handBacks.find((call) => call.body.session_id === a)
                            ).toMatchObject({
                              status: 200,
                              body: {
                                session_id: a,
                                topics: [`notifications.role.${ROLE}`],
                                client_instance_id: expect.any(String),
                              },
                            });
                            expect(
                              handBacks.find((call) => call.body.session_id === b)
                            ).toMatchObject({
                              status: 200,
                              body: {
                                session_id: b,
                                topics: [`notifications.role.${ROLE}`],
                                client_instance_id: expect.any(String),
                              },
                            });
                          } finally {
                            failing = false;
                            releaseLate?.();
                            await Promise.allSettled([lateClaiming, ...pending]);
                          }
                        }),
                      {
                        firstID: b,
                        transcripts: true,
                        rows: true,
                        claims: "409self",
                        records: { [b]: [roleRecord(ROLE)] },
                        drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                      }
                    )
                  );
                } finally {
                  failing = false;
                  settings.mockRestore();
                }
              })
            )
          );

          test(
            "local authority model: another owner's empty same-role hold cannot bypass target's owed prerequisite cleanup",
            inRow(async () => {
              const query = "authority-model-empty-hold-cleanup";
              const b = "ses_authority_model_empty_hold_cleanup";
              const a = `${b}_a`;
              await withRoleTopic(
                () =>
                  withToolTopics(
                    query,
                    async (session) => {
                      let failReviewsCleanup = false;
                      const baseFetch = rowFetch();
                      globalThis.fetch = standInFetch(async (input, init) => {
                        if (
                          failReviewsCleanup &&
                          new URL(input.toString()).pathname === "/v1/interests/unsubscribe" &&
                          typeof init?.body === "string"
                        ) {
                          const body = JSON.parse(init.body) as {
                            readonly session_id?: unknown;
                            readonly topics?: unknown;
                          };
                          if (
                            body.session_id === b &&
                            Array.isArray(body.topics) &&
                            body.topics.includes(REVIEWS)
                          )
                            return Response.json({ error: "cleanup refused" }, { status: 400 });
                        }
                        return baseFetch(input, init);
                      });
                      try {
                        await withTopicWire(session, async (calls) => {
                          expect((await session.followed()).includes(REVIEWS)).toBe(true);
                          expect(session.row(b)).toContain(REVIEWS);
                          expect(recordedTopics(session)).not.toContain(REVIEWS);
                          await session.host.treeTo([
                            ...session.host.context.sessionManager.getEntries(),
                            roleRecord(ROLE),
                          ]);
                          expect((await session.followed()).includes(REVIEWS)).toBe(false);
                          expect(session.row(b)).toContain(REVIEWS);
                          const aFrom = calls.length;
                          await session.host.switchTo(a, "new");
                          const grant = await parkClaim(session, ROLE);
                          grant.release();
                          expect((await grant.claiming).isError).not.toBe(true);
                          expect(
                            calls.slice(aFrom).find((call) => call.path === "/v1/roles/set")
                          ).toMatchObject({
                            status: 200,
                            body: { session_id: a, role: ROLE },
                            answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                          });
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                          const removalFrom = calls.length;
                          session.removal(ROLE_TOPIC, new Date());
                          await waitFor("A's accepted removal leaving an empty opening", () =>
                            natsState.published.some(
                              (message) =>
                                message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                                new TextDecoder().decode(message.data) === "done"
                            )
                          );
                          await settle();
                          expect(
                            calls
                              .slice(removalFrom)
                              .find(
                                (call) =>
                                  call.path === "/v1/interests/unsubscribe" &&
                                  topicsOf(call).includes(ROLE_TOPIC) &&
                                  call.status === 200
                              )
                          ).toBeDefined();
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                          expect(await session.frame(ROLE_TOPIC, `${a}-empty-opening`)).toBe(0);
                          session.answerReads(b, [agent(b), REVIEWS]);
                          session.answerHolders({ [ROLE]: a });
                          const transfer = session.holdClaim();
                          transfer.release();
                          const bReturnFrom = calls.length;
                          failReviewsCleanup = true;
                          try {
                            await session.host.switchTo(b);
                          } finally {
                            failReviewsCleanup = false;
                          }
                          const bReturn = calls.slice(bReturnFrom);
                          expect(
                            bReturn.find(
                              (call) => call.path === `/v1/roles/${ROLE}` && call.status === 200
                            )?.answer
                          ).toMatchObject({ role: ROLE, holder: a });
                          expect(
                            bReturn.some(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                call.body.session_id === b &&
                                topicsOf(call).includes(REVIEWS) &&
                                call.status === 400
                            )
                          ).toBe(true);
                          expect(
                            bReturn.some(
                              (call) =>
                                call.path === "/v1/interests/subscribe" &&
                                call.body.session_id === b &&
                                call.status === 200
                            )
                          ).toBe(true);
                          expect(
                            bReturn.some(
                              (call) =>
                                call.path === "/v1/roles/set" &&
                                call.body.session_id === b &&
                                call.status === 200
                            )
                          ).toBe(false);
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                          expect(
                            bReturn.some(
                              (call) =>
                                call.path === "/v1/interests/subscribe" &&
                                call.body.session_id === b &&
                                topicsOf(call).includes(ROLE_TOPIC)
                            )
                          ).toBe(false);
                          expect(await session.frame(ROLE_TOPIC, `${b}-cleanup-owed`)).toBe(0);
                        });
                      } finally {
                        failReviewsCleanup = false;
                        globalThis.fetch = baseFetch;
                      }
                    },
                    {
                      firstID: b,
                      transcripts: true,
                      rows: true,
                      claims: "409self",
                      records: { [b]: [roleRecord(REVIEWER)] },
                      drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                    }
                  ),
                { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
              );
            })
          );

          test(
            "local authority model: equivalent unconfirmed adoption preserves a witnessed projection with surviving role-only V",
            inRow(() =>
              withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, async () => {
                const query = "authority-model-equivalent-adoption";
                const a = "ses_authority_model_equivalent_adoption";
                let failing = false;
                let refusedPreparations = 0;
                const realSettings = sessionSettingsModule.sessionSettings;
                const settings = spyOn(sessionSettingsModule, "sessionSettings").mockImplementation(
                  async (...args) => {
                    const loaded = await realSettings(...args);
                    if (!loaded.envoy.enabled) return loaded;
                    return {
                      ...loaded,
                      envoy: {
                        ...loaded.envoy,
                        credential: {
                          scheme: "Bearer" as const,
                          allowAnonymousFallback: false as const,
                          headers: (method: string, url: string) => {
                            if (
                              failing &&
                              method === "POST" &&
                              new URL(url).pathname === "/v1/interests/subscribe"
                            ) {
                              refusedPreparations += 1;
                              throw new Error("test main-registration credential unavailable");
                            }
                            return {};
                          },
                          secret: () => "",
                        },
                        noCredential: undefined,
                      },
                    };
                  }
                );
                try {
                  await withRefusedOpening(
                    query,
                    async (session, id, calls, interrupt, pending) => {
                      expect(id).toBe(a);
                      const lateFrom = calls.length;
                      await onPassClock(async (clock) => {
                        const claim = session.holdClaim();
                        const claiming = session.tool("envoy_role_set", { role: REVIEWER });
                        try {
                          await clock.hold("S's real claim before its deadline", claim.arrived);
                          const abandoned = claiming.then(
                            (answer) => ({ error: answer.isError === true }),
                            () => ({ error: true })
                          );
                          expect(
                            await clock.stepping("the expired S tool claim", abandoned, 1_100)
                          ).toEqual({ error: true });
                          expect(
                            calls.slice(lateFrom).find((call) => call.path === "/v1/roles/set")
                              ?.status
                          ).toBeUndefined();
                          claim.release();
                          await clock.hold("the expired S claim's actual late 200", () =>
                            calls
                              .slice(lateFrom)
                              .some((call) => call.path === "/v1/roles/set" && call.status === 200)
                          );
                          expect(
                            calls.slice(lateFrom).find((call) => call.path === "/v1/roles/set")
                          ).toMatchObject({
                            status: 200,
                            body: { session_id: a, role: REVIEWER },
                            answer: { session_id: a, topics: [`notifications.role.${REVIEWER}`] },
                          });
                          await clock.run(
                            "the late claim's public no-current-hold check",
                            expect(
                              subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER)
                            ).rejects.toBeInstanceOf(RoleNotHeldError)
                          );
                        } finally {
                          claim.release();
                          await claiming.catch(() => undefined);
                        }
                      });
                      const afterLate = calls.length;
                      await interrupt();
                      await Promise.all(pending);
                      expect(session.row(a)).toContain(ROLE_TOPIC);
                      expect((await session.followed()).includes(OTHER)).toBe(false);
                      expect((await session.followed()).includes(REVIEWS)).toBe(false);
                      expect(recordedTopics(session)).not.toContain(REVIEWS);
                      session.answerReads(a, [agent(a), ROLE_TOPIC, OWN, OTHER]);
                      session.answerHolders({ [REVIEWER]: a });
                      const recoveryFrom = calls.length;
                      failing = true;
                      try {
                        await session.host.switchTo(a);
                      } finally {
                        failing = false;
                      }
                      const recovered = calls.slice(recoveryFrom);
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/interests/${a}` && call.status === 200
                        )?.answer
                      ).toMatchObject({
                        session_id: a,
                        topics: expect.arrayContaining([ROLE_TOPIC, OWN, OTHER]),
                      });
                      expect(
                        recovered.find(
                          (call) => call.path === `/v1/roles/${REVIEWER}` && call.status === 200
                        )?.answer
                      ).toMatchObject({ role: REVIEWER, holder: a });
                      const cleanup = recovered.find(
                        (call) =>
                          call.path === "/v1/interests/unsubscribe" &&
                          topicsOf(call).includes(ROLE_TOPIC) &&
                          call.status === 200
                      );
                      expect(cleanup).toBeDefined();
                      expect(session.row(a)).not.toContain(ROLE_TOPIC);
                      expect(refusedPreparations).toBeGreaterThan(0);
                      expect(
                        recovered.filter((call) => call.path === "/v1/interests/subscribe")
                      ).toEqual([]);
                      expect(
                        calls.slice(afterLate).filter((call) => call.path === "/v1/roles/set")
                      ).toEqual([]);
                      expect(
                        recovered.some(
                          (call) =>
                            call.path === "/v1/interests/unsubscribe" &&
                            topicsOf(call).includes(`notifications.role.${REVIEWER}`)
                        )
                      ).toBe(false);
                      expect((await session.followed()).includes(REVIEWS)).toBe(true);
                      expect((await session.followed()).includes(OTHER)).toBe(false);
                      expect(recordedTopics(session)).not.toContain(REVIEWS);
                      const reconnectFrom = calls.length;
                      pushNatsStatus("reconnect");
                      await until(
                        "the reconnect's registration or stale-capture drop of V",
                        rowProbe(
                          async () =>
                            calls
                              .slice(reconnectFrom)
                              .some(
                                (call) =>
                                  call.path === "/v1/interests/subscribe" &&
                                  call.status !== undefined
                              ) || !(await session.followed()).includes(REVIEWS)
                        )
                      );
                      await settle();
                      const firstActual = calls
                        .slice(reconnectFrom)
                        .find((call) => call.path === "/v1/interests/subscribe");
                      expect(firstActual).toMatchObject({ status: 200, body: { session_id: a } });
                      expect(cleanup?.answeredAt).toBeLessThan(firstActual?.sentAt ?? 0);
                      expect(topicsOf(firstActual)).toEqual(expect.arrayContaining([OWN, REVIEWS]));
                      expect(topicsOf(firstActual)).not.toContain(OTHER);
                      expect((await session.followed()).includes(REVIEWS)).toBe(true);
                      expect(await session.frame(REVIEWS, `${a}-surviving-v`)).toBe(1);
                      expect(await session.frame(OTHER, `${a}-old-grant-excluded`)).toBe(0);
                      expect(await session.frame(OWN, `${a}-independent`)).toBe(1);
                    },
                    { replacementTopics: [OTHER, REVIEWS] }
                  );
                } finally {
                  failing = false;
                  settings.mockRestore();
                }
              })
            )
          );

          test(
            "local authority model: persistent obsolete-opening cleanup preserves a protected wildcard base on the wire",
            inRow(async () => {
              const query = "authority-model-wildcard-base-cleanup";
              const a = "ses_authority_model_wildcard_base_cleanup";
              const WILDCARD_BASE = "notifications.github.acme.app";
              const WILDCARD = `${WILDCARD_BASE}.>`;
              await withRoleTopic(
                () =>
                  withToolTopics(
                    query,
                    (session) =>
                      withTopicWire(session, async (calls) => {
                        expect((await session.followed()).includes(WILDCARD)).toBe(true);
                        expect((await session.followed()).includes(WILDCARD_BASE)).toBe(true);
                        const ownBase = await session.tool("envoy_subscribe", {
                          topics: [WILDCARD_BASE],
                        });
                        expect(ownBase.details.registrationError).toBeUndefined();
                        expect(recordedTopics(session)).toContain(WILDCARD_BASE);
                        expect(recordedTopics(session)).not.toContain(WILDCARD);
                        expect(
                          natsState.published.some((message) =>
                            message.subject.startsWith("_INBOX.relay.")
                          )
                        ).toBe(false);
                        await session.host.treeTo([
                          ...session.host.context.sessionManager.getEntries(),
                          roleRecord(ROLE),
                        ]);
                        expect((await session.followed()).includes(WILDCARD_BASE)).toBe(true);
                        expect((await session.followed()).includes(WILDCARD)).toBe(false);
                        expect(session.row(a)).toContain(WILDCARD);
                        expect(session.row(a)).toContain(WILDCARD_BASE);
                        session.answerReads(a, "row");
                        session.answerHolders({ [ROLE]: a });
                        const cleanupFrom = calls.length;
                        await session.host.switchTo(a);
                        const unsubscribes = calls
                          .slice(cleanupFrom)
                          .filter((call) => call.path === "/v1/interests/unsubscribe");
                        expect(
                          unsubscribes.some(
                            (call) => topicsOf(call).includes(WILDCARD) && call.status === 200
                          )
                        ).toBe(true);
                        for (const call of unsubscribes) {
                          expect(topicsOf(call)).not.toContain(WILDCARD_BASE);
                        }
                        expect((await session.followed()).includes(WILDCARD_BASE)).toBe(true);
                        expect((await session.followed()).includes(WILDCARD)).toBe(false);
                        expect(session.row(a)).toContain(WILDCARD_BASE);
                        expect(await session.frame(WILDCARD_BASE, `${a}-protected-base`)).toBe(1);
                      }),
                    {
                      firstID: a,
                      transcripts: true,
                      rows: true,
                      claims: "409self",
                      records: { [a]: [roleRecord(REVIEWER)] },
                      drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                    }
                  ),
                { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [WILDCARD] }
              );
            })
          );

          const subscribesOf = (calls: readonly TopicWireCall[], id: string): TopicWireCall[] =>
            calls.filter(
              (call) => call.path === "/v1/interests/subscribe" && call.body.session_id === id
            );
          const registrationsCarrying = (
            calls: readonly TopicWireCall[],
            id: string,
            topic: string
          ): TopicWireCall[] =>
            subscribesOf(calls, id).filter((call) => topicsOf(call).includes(topic));
          const unsubscribesOf = (
            calls: readonly TopicWireCall[],
            id: string,
            topic: string
          ): TopicWireCall[] =>
            calls.filter(
              (call) =>
                call.path === "/v1/interests/unsubscribe" &&
                call.body.session_id === id &&
                topicsOf(call).includes(topic)
            );
          const grantsOf = (calls: readonly TopicWireCall[]): TopicWireCall[] =>
            calls.filter((call) => call.path === "/v1/roles/set" && call.status === 200);
          const stopSession = async (session: ToolTopics): Promise<void> => {
            const shutdown = session.host.fixture.handlers.get("session_shutdown");
            if (shutdown === undefined) throw new Error("the extension has no shutdown hook");
            let stopped = false;
            const stopping = Promise.resolve(shutdown({}, session.host.context)).then(() => {
              stopped = true;
            });
            await waitFor("the session's completed shutdown", () => stopped);
            await stopping;
          };
          const withRefusedMainRegistration = async <T>(
            body: (registration: {
              readonly fail: (failing: boolean) => void;
              readonly refusals: () => number;
            }) => Promise<T>
          ): Promise<T> => {
            let failing = false;
            let refusals = 0;
            const realSettings = sessionSettingsModule.sessionSettings;
            const settings = spyOn(sessionSettingsModule, "sessionSettings").mockImplementation(
              async (...args) => {
                const loaded = await realSettings(...args);
                if (!loaded.envoy.enabled) return loaded;
                return {
                  ...loaded,
                  envoy: {
                    ...loaded.envoy,
                    credential: {
                      scheme: "Bearer" as const,
                      allowAnonymousFallback: false as const,
                      headers: (method: string, url: string) => {
                        if (
                          failing &&
                          method === "POST" &&
                          new URL(url).pathname === "/v1/interests/subscribe"
                        ) {
                          refusals += 1;
                          throw new Error("test main-registration credential unavailable");
                        }
                        return {};
                      },
                      secret: () => "",
                    },
                    noCredential: undefined,
                  },
                };
              }
            );
            try {
              return await body({
                fail: (next) => {
                  failing = next;
                },
                refusals: () => refusals,
              });
            } finally {
              failing = false;
              settings.mockRestore();
            }
          };
          const withAuthorityWire = (
            query: string,
            setup: {
              readonly records: Readonly<Record<string, readonly unknown[]>>;
              readonly topics?: Readonly<Record<string, readonly string[]>>;
              readonly answer?: (
                session: ToolTopics,
                path: string,
                request: { readonly session_id?: unknown; readonly topics?: unknown }
              ) => Response | undefined;
            },
            body: (session: ToolTopics, calls: TopicWireCall[]) => Promise<void>
          ): Promise<void> =>
            withRoleTopic(
              () =>
                withToolTopics(
                  query,
                  async (session) => {
                    const baseFetch = rowFetch();
                    globalThis.fetch = standInFetch(async (input, init) => {
                      const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                      const path = new URL(input.toString()).pathname;
                      return setup.answer?.(session, path, request) ?? baseFetch(input, init);
                    });
                    try {
                      await withTopicWire(session, (calls) => body(session, calls));
                    } finally {
                      globalThis.fetch = baseFetch;
                    }
                  },
                  {
                    firstID: `ses_${query.replaceAll("-", "_")}_seed`,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    records: setup.records,
                    drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                  }
                ),
              setup.topics
            );

          test(
            "addressed authority lifetime: F1 a 409 naming the abandoned holder stops restoring the witnessed return's topic",
            inRow(() => {
              const b = "ses_addressed_authority_f1";
              const a = `${b}_a`;
              const c = `${b}_c`;
              let failAHandBack = false;
              let refuseBNamingA = false;
              return withAuthorityWire(
                "addressed-authority-f1",
                {
                  records: { [b]: [roleRecord(ROLE)] },
                  answer: (session, path, request) => {
                    if (
                      failAHandBack &&
                      path === "/v1/interests/unsubscribe" &&
                      request.session_id === a &&
                      Array.isArray(request.topics) &&
                      request.topics.includes(`notifications.role.${ROLE}`)
                    )
                      return Response.json({ error: "hand-back refused" }, { status: 400 });
                    if (!refuseBNamingA || path !== "/v1/roles/set" || request.session_id !== b)
                      return undefined;
                    session.answerHolders({ [ROLE]: a });
                    return Response.json(
                      { error: `role ${ROLE} is held by ${a}`, role: ROLE, holder: a },
                      { status: 409 }
                    );
                  },
                },
                async (session, calls) => {
                  const firstFrom = calls.length;
                  await session.host.switchTo(b, "resume");
                  const first = calls.slice(firstFrom);
                  expect(first.find((call) => call.path === "/v1/roles/set")).toMatchObject({
                    status: 409,
                    body: { session_id: b, role: ROLE, soft: true },
                    answer: { role: ROLE, holder: b },
                  });
                  expect(registrationsCarrying(first, b, ROLE_TOPIC)[0]?.status).toBe(200);
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    ownT: recordedTopics(session).includes(ROLE_TOPIC),
                    rowT: session.row(b).includes(ROLE_TOPIC),
                  }).toEqual({ liveT: true, ownT: false, rowT: true });

                  await session.host.switchTo(a, "new");
                  const grantFrom = calls.length;
                  const grant = await parkClaim(session, ROLE);
                  grant.release();
                  expect((await grant.claiming).isError).not.toBe(true);
                  expect(
                    calls.slice(grantFrom).find((call) => call.path === "/v1/roles/set")
                  ).toMatchObject({
                    status: 200,
                    body: { session_id: a, role: ROLE },
                    answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                  });
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);

                  const leaveFrom = calls.length;
                  failAHandBack = true;
                  try {
                    await session.host.switchTo(c, "new");
                    await settle();
                  } finally {
                    failAHandBack = false;
                  }
                  const roleLane = `notifications.role.${ROLE}`;
                  const abandoned = unsubscribesOf(calls.slice(leaveFrom), a, roleLane);
                  expect(abandoned.length).toBeGreaterThan(0);
                  expect(abandoned.every((call) => call.status === 400)).toBe(true);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                  expect(session.row(b)).toContain(ROLE_TOPIC);

                  session.answerReads(b, [agent(b), ROLE_TOPIC]);
                  session.answerHolders("unknown");
                  refuseBNamingA = true;
                  const returnFrom = calls.length;
                  await session.host.switchTo(b, "resume");
                  await settle();
                  const returned = calls.slice(returnFrom);
                  const rowRead = returned.find(
                    (call) => call.path === `/v1/interests/${b}` && call.status === 200
                  );
                  expect(rowRead?.answer).toMatchObject({
                    session_id: b,
                    topics: [agent(b), ROLE_TOPIC],
                  });
                  const claim = returned.find((call) => call.path === "/v1/roles/set");
                  expect(claim).toMatchObject({
                    status: 409,
                    body: { session_id: b, role: ROLE, soft: true },
                    answer: { role: ROLE, holder: a },
                  });
                  const claimSentAt = claim?.sentAt ?? 0;
                  const beforeClaim = returned.filter((call) => call.sentAt < claimSentAt);
                  const unknownHolder = beforeClaim.filter(
                    (call) => call.path === `/v1/roles/${ROLE}`
                  );
                  expect(unknownHolder.length).toBeGreaterThan(0);
                  expect(unknownHolder.every((call) => call.status === 503)).toBe(true);
                  const witnessed = subscribesOf(beforeClaim, b)[0];
                  expect(witnessed?.status).toBe(200);
                  expect(topicsOf(witnessed)).toContain(ROLE_TOPIC);
                  const claimAnsweredAt = claim?.answeredAt ?? Number.POSITIVE_INFINITY;
                  const reread = returned.find(
                    (call) => call.path === `/v1/roles/${ROLE}` && call.sentAt > claimAnsweredAt
                  );
                  expect(reread).toMatchObject({ status: 200, answer: { role: ROLE, holder: a } });
                  expect(unsubscribesOf(beforeClaim, a, roleLane)).toEqual([]);

                  const decidedAt = reread?.answeredAt ?? Number.POSITIVE_INFINITY;
                  const afterDecision = returned.filter((call) => call.sentAt > decidedAt);
                  const restored = registrationsCarrying(afterDecision, b, ROLE_TOPIC);
                  expect(restored.map((call) => call.body.topics)).toEqual([]);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                  const reconnected = await session.reconnect();
                  const again = reconnected.filter(({ topics }) => topics.includes(ROLE_TOPIC));
                  expect(again).toEqual([]);
                  expect(await session.frame(ROLE_TOPIC, `${b}-after-refusal`)).toBe(0);

                  const stopFrom = calls.length;
                  await stopSession(session);
                  expect(unsubscribesOf(calls.slice(stopFrom), a, roleLane)[0]).toMatchObject({
                    status: 200,
                    body: {
                      session_id: a,
                      topics: [roleLane],
                      client_instance_id: expect.any(String),
                    },
                  });
                }
              );
            })
          );

          test(
            "addressed authority lifetime: F3 an adopted unconfirmed late claim cannot admit its topic on unknown-holder recovery",
            inRow(() =>
              withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, () =>
                withRefusedMainRegistration((registration) => {
                  const a = "ses_addressed_authority_f3";
                  const other = `${a}_other`;
                  return withAuthorityWire(
                    "addressed-authority-f3",
                    { records: { [a]: [roleRecord(ROLE)] } },
                    async (session, calls) => {
                      session.answerReads(a, "unknown");
                      session.answerHolders({ [ROLE]: other });
                      const firstFrom = calls.length;
                      await session.host.switchTo(a, "resume");
                      const first = calls.slice(firstFrom);
                      const firstRowReads = first.filter(
                        (call) => call.path === `/v1/interests/${a}`
                      );
                      expect(firstRowReads.length).toBeGreaterThan(0);
                      expect(firstRowReads.every((call) => call.status === 503)).toBe(true);
                      const named = first.find((call) => call.path === `/v1/roles/${ROLE}`);
                      expect(named?.answer).toMatchObject({ role: ROLE, holder: other });
                      expect(subscribesOf(first, a).length).toBeGreaterThan(0);
                      expect(registrationsCarrying(first, a, ROLE_TOPIC)).toEqual([]);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                      expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);

                      const lateFrom = calls.length;
                      const lateClaims = (): TopicWireCall[] =>
                        calls.slice(lateFrom).filter((call) => call.path === "/v1/roles/set");
                      await onPassClock(async (clock) => {
                        const claim = session.holdClaim();
                        const claiming = session.tool("envoy_role_set", { role: ROLE });
                        try {
                          await clock.hold("A's real claim before its deadline", claim.arrived);
                          const abandoned = claiming.then(
                            (answer) => ({ error: answer.isError === true }),
                            () => ({ error: true })
                          );
                          expect(
                            await clock.stepping("A's expired tool claim", abandoned, 1_100)
                          ).toEqual({ error: true });
                          expect(lateClaims()[0]?.status).toBeUndefined();
                          claim.release();
                          await clock.hold("A's expired claim's actual late 200", () =>
                            lateClaims().some((call) => call.status === 200)
                          );
                          expect(lateClaims()[0]).toMatchObject({
                            status: 200,
                            body: { session_id: a, role: ROLE },
                            answer: { session_id: a, topics: [`notifications.role.${ROLE}`] },
                          });
                          await clock.run(
                            "the late claim's public no-current-hold check",
                            expect(
                              subscribeLegionNotice(a, NOTICE, session.host.context, ROLE)
                            ).rejects.toBeInstanceOf(RoleNotHeldError)
                          );
                        } finally {
                          claim.release();
                          await claiming.catch(() => undefined);
                        }
                      });

                      session.answerReads(a, [agent(a)]);
                      session.answerHolders({ [ROLE]: other });
                      const pass1From = calls.length;
                      registration.fail(true);
                      try {
                        await session.host.switchTo(a);
                      } finally {
                        registration.fail(false);
                      }
                      const pass1 = calls.slice(pass1From);
                      const pass1Row = pass1.find((call) => call.path === `/v1/interests/${a}`);
                      expect(pass1Row).toMatchObject({
                        status: 200,
                        answer: { session_id: a, topics: [agent(a)] },
                      });
                      const pass1Named = pass1.find((call) => call.path === `/v1/roles/${ROLE}`);
                      expect(pass1Named).toMatchObject({
                        status: 200,
                        answer: { role: ROLE, holder: other },
                      });
                      expect(registration.refusals()).toBeGreaterThan(0);
                      expect(
                        pass1.filter((call) => call.path === "/v1/interests/subscribe")
                      ).toEqual([]);
                      expect(pass1.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                      expect(unsubscribesOf(pass1, a, `notifications.role.${ROLE}`)).toEqual([]);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);

                      session.answerReads(a, [agent(a)]);
                      session.answerHolders("unknown");
                      const pass2From = calls.length;
                      await session.host.switchTo(a);
                      const pass2 = calls.slice(pass2From);
                      const pass2Row = pass2.find((call) => call.path === `/v1/interests/${a}`);
                      expect(pass2Row).toMatchObject({
                        status: 200,
                        answer: { session_id: a, topics: [agent(a)] },
                      });
                      const pass2Register = subscribesOf(pass2, a)[0];
                      expect(pass2Register?.status).toBe(200);
                      const pass2Before = pass2.filter(
                        (call) => call.sentAt < (pass2Register?.sentAt ?? 0)
                      );
                      const unknownHolder = pass2Before.filter(
                        (call) => call.path === `/v1/roles/${ROLE}`
                      );
                      expect(unknownHolder.length).toBeGreaterThan(0);
                      expect(unknownHolder.every((call) => call.status === 503)).toBe(true);
                      expect(pass2Before.filter((call) => call.path === "/v1/roles/set")).toEqual(
                        []
                      );

                      expect(topicsOf(pass2Register)).not.toContain(ROLE_TOPIC);
                      expect(registrationsCarrying(pass2, a, ROLE_TOPIC)).toEqual([]);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                      expect(await session.frame(ROLE_TOPIC, `${a}-unconfirmed-hold`)).toBe(0);

                      const stopFrom = calls.length;
                      await stopSession(session);
                      const roleLane = `notifications.role.${ROLE}`;
                      expect(unsubscribesOf(calls.slice(stopFrom), a, roleLane)[0]).toMatchObject({
                        status: 200,
                        body: {
                          session_id: a,
                          topics: [roleLane],
                          client_instance_id: expect.any(String),
                        },
                      });
                    }
                  );
                })
              )
            )
          );

          test(
            "addressed authority lifetime: F4 R after a same-visit role:null settlement needs fresh evidence for its pre-end topic",
            inRow(() => {
              const a = "ses_addressed_authority_f4";
              let failClaim = false;
              return withAuthorityWire(
                "addressed-authority-f4",
                {
                  records: { [a]: [roleRecord(ROLE)] },
                  answer: (_session, path, request) =>
                    failClaim && path === "/v1/roles/set" && request.session_id === a
                      ? Response.json({ error: "listener overloaded" }, { status: 503 })
                      : undefined,
                },
                async (session, calls) => {
                  const visitDeletes = (): number =>
                    session.host.deleted.filter(({ sessionID }) => sessionID === a).length;
                  session.answerReads(a, "unknown");
                  const firstFrom = calls.length;
                  await session.host.switchTo(a, "resume");
                  const first = calls.slice(firstFrom);
                  const firstRowReads = first.filter((call) => call.path === `/v1/interests/${a}`);
                  expect(firstRowReads.length).toBeGreaterThan(0);
                  expect(firstRowReads.every((call) => call.status === 503)).toBe(true);
                  const named = first.find((call) => call.path === `/v1/roles/${ROLE}`);
                  expect(named?.status).toBe(404);
                  expect(registrationsCarrying(first, a, ROLE_TOPIC)[0]?.status).toBe(200);
                  expect(first.find((call) => call.path === "/v1/roles/set")).toMatchObject({
                    status: 409,
                    body: { session_id: a, role: ROLE, soft: true },
                    answer: { role: ROLE, holder: a },
                  });
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    ownT: recordedTopics(session).includes(ROLE_TOPIC),
                    rowT: session.row(a).includes(ROLE_TOPIC),
                  }).toEqual({ liveT: true, ownT: false, rowT: true });
                  expect(visitDeletes()).toBe(0);

                  session.answerReads(a, "row");
                  const noRoleFrom = calls.length;
                  await session.host.treeTo([
                    ...session.host.context.sessionManager.getEntries(),
                    custom("envoy-role-claim", { role: null }),
                  ]);
                  const noRole = calls.slice(noRoleFrom);
                  const knownRow = noRole.find(
                    (call) => call.path === `/v1/interests/${a}` && call.status === 200
                  );
                  expect(knownRow?.answer).toMatchObject({
                    session_id: a,
                    topics: expect.arrayContaining([ROLE_TOPIC]),
                  });
                  const removedT = unsubscribesOf(noRole, a, ROLE_TOPIC);
                  expect(removedT.map((call) => call.status)).toContain(200);
                  expect(noRole.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                  expect(registrationsCarrying(noRole, a, ROLE_TOPIC)).toEqual([]);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                  expect(session.row(a)).not.toContain(ROLE_TOPIC);
                  expect(visitDeletes()).toBe(0);

                  session.answerHolders("unknown");
                  failClaim = true;
                  const backFrom = calls.length;
                  await session.host.treeTo([
                    ...(session.host.context.sessionManager.getBranch?.() ?? []),
                    roleRecord(ROLE),
                  ]);
                  const back = calls.slice(backFrom);
                  const backClaims = back.filter((call) => call.path === "/v1/roles/set");
                  expect(backClaims.length).toBeGreaterThan(0);
                  expect(backClaims.every((call) => call.status === 503)).toBe(true);
                  const backHolders = back.filter((call) => call.path === `/v1/roles/${ROLE}`);
                  expect(backHolders.every((call) => call.status === 503)).toBe(true);
                  expect(visitDeletes()).toBe(0);

                  expect(registrationsCarrying(back, a, ROLE_TOPIC)).toEqual([]);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                  expect(await session.frame(ROLE_TOPIC, `${a}-after-no-role`)).toBe(0);
                }
              );
            })
          );

          test(
            "addressed authority lifetime: F5 another owner's failed temporary projection keeps a withdrawn owner's replay refusal",
            inRow(() => {
              const query = "addressed-authority-f5";
              const a = "ses_addressed_authority_f5";
              const b = `${a}_b`;
              const c = `${a}_c`;
              return withAuthorityWire(
                query,
                { records: { [a]: [roleRecord(ROLE)], [b]: [roleRecord(ROLE)] } },
                async (session, calls) => {
                  session.answerReads(a, "unknown");
                  const firstFrom = calls.length;
                  await session.host.switchTo(a, "resume");
                  const first = calls.slice(firstFrom);
                  const firstRowReads = first.filter((call) => call.path === `/v1/interests/${a}`);
                  expect(firstRowReads.length).toBeGreaterThan(0);
                  expect(firstRowReads.every((call) => call.status === 503)).toBe(true);
                  expect(registrationsCarrying(first, a, ROLE_TOPIC)[0]?.status).toBe(200);
                  expect(first.find((call) => call.path === "/v1/roles/set")).toMatchObject({
                    status: 409,
                    answer: { role: ROLE, holder: a },
                  });
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    ownT: recordedTopics(session).includes(ROLE_TOPIC),
                    rowT: session.row(a).includes(ROLE_TOPIC),
                  }).toEqual({ liveT: true, ownT: false, rowT: true });

                  const removalFrom = calls.length;
                  session.removal(ROLE_TOPIC, new Date());
                  await waitFor("A's accepted fresh unheld replay removal", () =>
                    natsState.published.some(
                      (message) =>
                        message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                        new TextDecoder().decode(message.data) === "done"
                    )
                  );
                  await settle();
                  const removed = unsubscribesOf(calls.slice(removalFrom), a, ROLE_TOPIC);
                  expect(removed.map((call) => call.status)).toContain(200);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                  expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                  expect(await session.frame(ROLE_TOPIC, `${a}-after-removal`)).toBe(0);

                  session.answerReads(a, [agent(a)]);
                  session.answerHolders("unknown");
                  const inconclusiveFrom = calls.length;
                  await session.host.switchTo(a);
                  const inconclusive = calls.slice(inconclusiveFrom);
                  const inconclusiveRow = inconclusive.find(
                    (call) => call.path === `/v1/interests/${a}`
                  );
                  expect(inconclusiveRow).toMatchObject({
                    status: 200,
                    answer: { session_id: a, topics: [agent(a)] },
                  });
                  const inconclusiveHolder = inconclusive.filter(
                    (call) => call.path === `/v1/roles/${ROLE}`
                  );
                  expect(inconclusiveHolder.length).toBeGreaterThan(0);
                  expect(inconclusiveHolder.every((call) => call.status === 503)).toBe(true);
                  expect(grantsOf(inconclusive)).toEqual([]);
                  expect(registrationsCarrying(inconclusive, a, ROLE_TOPIC)).toEqual([]);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);

                  await session.host.switchTo(c, "new");
                  session.answerReads(a, [agent(a)]);
                  session.answerHolders({});
                  const reopenFrom = calls.length;
                  await session.host.switchTo(a, "resume");
                  const reopened = calls.slice(reopenFrom);
                  const reopenedRow = reopened.find((call) => call.path === `/v1/interests/${a}`);
                  expect(reopenedRow).toMatchObject({
                    status: 200,
                    answer: { session_id: a, topics: [agent(a)] },
                  });
                  const reopenNamed = reopened.find((call) => call.path === `/v1/roles/${ROLE}`);
                  expect(reopenNamed?.status).toBe(404);
                  const agentOnly = subscribesOf(reopened, a)[0];
                  expect(agentOnly?.status).toBe(200);
                  expect(topicsOf(agentOnly)).toContain(agent(a));
                  expect(topicsOf(agentOnly)).not.toContain(ROLE_TOPIC);
                  expect(grantsOf(reopened)).toEqual([]);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                  expect(await session.frame(ROLE_TOPIC, `${a}-masked-empty`)).toBe(0);

                  session.answerReads(b, [agent(b)]);
                  session.answerHolders({});
                  const projectionFrom = calls.length;
                  const stopFailingB = session.answerAll(agent(b), "unavailable");
                  try {
                    await session.host.switchTo(b, "new");
                  } finally {
                    stopFailingB();
                  }
                  const projected = calls.slice(projectionFrom);
                  const bNamed = projected.find((call) => call.path === `/v1/roles/${ROLE}`);
                  expect(bNamed?.status).toBe(404);
                  const bCarried = registrationsCarrying(projected, b, ROLE_TOPIC);
                  expect(bCarried.length).toBeGreaterThan(0);
                  expect(bCarried.every((call) => call.status === 503)).toBe(true);
                  expect(projected.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                  expect(unsubscribesOf(projected, a, `notifications.role.${ROLE}`)).toEqual([]);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);

                  session.answerReads(a, [agent(a)]);
                  session.answerHolders({});
                  const returnFrom = calls.length;
                  await session.host.switchTo(a, "resume");
                  const returned = calls.slice(returnFrom);
                  const returnedRow = returned.find((call) => call.path === `/v1/interests/${a}`);
                  expect(returnedRow).toMatchObject({
                    status: 200,
                    answer: { session_id: a, topics: [agent(a)] },
                  });
                  const returnNamed = returned.find((call) => call.path === `/v1/roles/${ROLE}`);
                  expect(returnNamed?.status).toBe(404);
                  expect(grantsOf(returned)).toEqual([]);
                  const returnRegister = subscribesOf(returned, a)[0];
                  expect(returnRegister?.status).toBe(200);

                  expect(topicsOf(returnRegister)).not.toContain(ROLE_TOPIC);
                  expect(registrationsCarrying(returned, a, ROLE_TOPIC)).toEqual([]);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                  expect(await session.frame(ROLE_TOPIC, `${a}-still-refused`)).toBe(0);
                }
              );
            })
          );

          test(
            "addressed authority lifetime: F6 obsolete wildcard cleanup keeps an admitted unheld parent base off the exact unsubscribe",
            inRow(() =>
              withRefusedMainRegistration((registration) => {
                const a = "ses_addressed_authority_f6";
                const WILDCARD_BASE = "notifications.github.acme.app";
                const WILDCARD = `${WILDCARD_BASE}.>`;
                return withAuthorityWire(
                  "addressed-authority-f6",
                  {
                    records: { [a]: [roleRecord(ROLE)] },
                    topics: { [ROLE]: [WILDCARD_BASE], [REVIEWER]: [WILDCARD] },
                  },
                  async (session, calls) => {
                    const before = await session.followed();
                    expect(before.includes(WILDCARD_BASE)).toBe(false);
                    expect(before.includes(WILDCARD)).toBe(false);
                    expect(recordedTopics(session)).not.toContain(WILDCARD_BASE);
                    expect(recordedTopics(session)).not.toContain(WILDCARD);
                    session.answerReads(a, [agent(a), WILDCARD_BASE, WILDCARD]);
                    session.answerHolders({});
                    const passFrom = calls.length;
                    registration.fail(true);
                    try {
                      await session.host.switchTo(a, "resume");
                    } finally {
                      registration.fail(false);
                    }
                    const pass = calls.slice(passFrom);
                    const rowReads = pass.filter((call) => call.path === `/v1/interests/${a}`);
                    expect(rowReads.length).toBeGreaterThanOrEqual(2);
                    for (const read of rowReads) {
                      expect(read).toMatchObject({
                        status: 200,
                        answer: { session_id: a, topics: [agent(a), WILDCARD_BASE, WILDCARD] },
                      });
                    }
                    const settlementRead = rowReads.at(-1);
                    const named = pass.find((call) => call.path === `/v1/roles/${ROLE}`);
                    expect(named?.status).toBe(404);
                    expect(named?.sentAt).toBeLessThan(settlementRead?.sentAt ?? 0);
                    expect(registration.refusals()).toBeGreaterThan(0);
                    expect(subscribesOf(pass, a)).toEqual([]);
                    expect(pass.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                    const unsubscribes = pass.filter(
                      (call) =>
                        call.path === "/v1/interests/unsubscribe" && call.body.session_id === a
                    );
                    expect(unsubscribes.length).toBeGreaterThan(0);
                    for (const call of unsubscribes) {
                      expect(call.sentAt).toBeGreaterThan(settlementRead?.answeredAt ?? 0);
                    }

                    const wildcardRemoval = unsubscribesOf(pass, a, WILDCARD);
                    expect(wildcardRemoval.map((call) => call.status)).toContain(200);
                    for (const call of unsubscribes) {
                      expect(topicsOf(call)).not.toContain(WILDCARD_BASE);
                    }
                    const after = await session.followed();
                    expect(after.includes(WILDCARD_BASE)).toBe(true);
                    expect(after.includes(WILDCARD)).toBe(false);
                    const reconnected = await session.reconnect();
                    const carried = reconnected.find(({ sessionID }) => sessionID === a);
                    expect(carried?.topics).toContain(WILDCARD_BASE);
                    expect(carried?.topics).not.toContain(WILDCARD);
                    expect(await session.frame(WILDCARD_BASE, `${a}-admitted-parent`)).toBe(1);
                  }
                );
              })
            )
          );

          test(
            "addressed authority lifetime control: after a same-visit role:null end, a fresh known-row and 404 recovery re-admits R's topic",
            inRow(() => {
              const a = "ses_addressed_authority_null_then_fresh";
              let failRecoveryReads = false;
              return withAuthorityWire(
                "addressed-authority-null-then-fresh",
                {
                  records: { [a]: [roleRecord(ROLE)] },
                  answer: (_session, path, request) => {
                    if (path === "/v1/interests/subscribe" && request.session_id === a) {
                      failRecoveryReads = false;
                    }
                    return failRecoveryReads && path === `/v1/interests/${a}`
                      ? Response.json({ error: "listener overloaded" }, { status: 503 })
                      : undefined;
                  },
                },
                async (session, calls) => {
                  const visitDeletes = (): number =>
                    session.host.deleted.filter(({ sessionID }) => sessionID === a).length;
                  session.answerReads(a, "unknown");
                  const firstFrom = calls.length;
                  await session.host.switchTo(a, "resume");
                  const first = calls.slice(firstFrom);
                  const firstRowReads = first.filter((call) => call.path === `/v1/interests/${a}`);
                  expect(firstRowReads.length).toBeGreaterThan(0);
                  expect(firstRowReads.every((call) => call.status === 503)).toBe(true);
                  const named = first.find((call) => call.path === `/v1/roles/${ROLE}`);
                  expect(named?.status).toBe(404);
                  expect(registrationsCarrying(first, a, ROLE_TOPIC)[0]?.status).toBe(200);
                  expect(first.find((call) => call.path === "/v1/roles/set")).toMatchObject({
                    status: 409,
                    body: { session_id: a, role: ROLE, soft: true },
                    answer: { role: ROLE, holder: a },
                  });
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    ownT: recordedTopics(session).includes(ROLE_TOPIC),
                    rowT: session.row(a).includes(ROLE_TOPIC),
                  }).toEqual({ liveT: true, ownT: false, rowT: true });
                  expect(visitDeletes()).toBe(0);

                  session.answerReads(a, "row");
                  const noRoleFrom = calls.length;
                  failRecoveryReads = true;
                  try {
                    await session.host.treeTo([
                      ...session.host.context.sessionManager.getEntries(),
                      custom("envoy-role-claim", { role: null }),
                    ]);
                  } finally {
                    failRecoveryReads = false;
                  }
                  const noRole = calls.slice(noRoleFrom);
                  const noRoleRegister = subscribesOf(noRole, a)[0];
                  expect(noRoleRegister?.status).toBe(200);
                  expect(topicsOf(noRoleRegister)).not.toContain(ROLE_TOPIC);
                  const noRoleSentAt = noRoleRegister?.sentAt ?? 0;
                  const recoveryReads = noRole.filter(
                    (call) => call.path === `/v1/interests/${a}` && call.sentAt < noRoleSentAt
                  );
                  expect(recoveryReads.length).toBeGreaterThan(0);
                  expect(recoveryReads.every((call) => call.status === 503)).toBe(true);
                  const removedT = unsubscribesOf(noRole, a, ROLE_TOPIC);
                  expect(removedT.map((call) => call.status)).toContain(200);
                  expect(noRole.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                  expect(registrationsCarrying(noRole, a, ROLE_TOPIC)).toEqual([]);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                  expect(session.row(a)).not.toContain(ROLE_TOPIC);
                  expect(visitDeletes()).toBe(0);

                  session.answerHolders({});
                  const backFrom = calls.length;
                  await session.host.treeTo([
                    ...(session.host.context.sessionManager.getBranch?.() ?? []),
                    roleRecord(ROLE),
                  ]);
                  const back = calls.slice(backFrom);
                  const backRegister = subscribesOf(back, a)[0];
                  expect(backRegister?.status).toBe(200);
                  const backSentAt = backRegister?.sentAt ?? 0;
                  const beforeBack = back.filter((call) => call.sentAt < backSentAt);
                  const freshRow = beforeBack.find((call) => call.path === `/v1/interests/${a}`);
                  expect(freshRow).toMatchObject({ status: 200, answer: { session_id: a } });
                  expect(freshRow?.answer).not.toMatchObject({
                    topics: expect.arrayContaining([ROLE_TOPIC]),
                  });
                  expect(freshRow?.answeredAt).toBeLessThan(backSentAt);
                  const freshHolder = beforeBack.find((call) => call.path === `/v1/roles/${ROLE}`);
                  expect(freshHolder?.status).toBe(404);
                  expect(freshHolder?.answeredAt).toBeLessThan(backSentAt);
                  expect(beforeBack.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                  expect(grantsOf(back)).toEqual([]);
                  expect(visitDeletes()).toBe(0);

                  expect(topicsOf(backRegister)).toContain(ROLE_TOPIC);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                  expect(await session.frame(ROLE_TOPIC, `${a}-fresh-evidence`)).toBe(1);
                }
              );
            })
          );

          test(
            "addressed authority lifetime control: outgoing installed wildcard cleanup removes base and wildcard when no right survives",
            inRow(() => {
              const a = "ses_addressed_authority_outgoing_wildcard";
              const WILDCARD_BASE = "notifications.github.acme.app";
              const WILDCARD = `${WILDCARD_BASE}.>`;
              return withAuthorityWire(
                "addressed-authority-outgoing-wildcard",
                {
                  records: { [a]: [roleRecord(REVIEWER)] },
                  topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [WILDCARD] },
                },
                async (session, calls) => {
                  const openFrom = calls.length;
                  await session.host.switchTo(a, "resume");
                  const opened = calls.slice(openFrom);
                  const openRegister = subscribesOf(opened, a)[0];
                  expect(openRegister?.status).toBe(200);
                  const openHolder = opened.find((call) => call.path === `/v1/roles/${REVIEWER}`);
                  expect(openHolder?.status).toBe(404);
                  expect(openHolder?.answeredAt).toBeLessThan(openRegister?.sentAt ?? 0);
                  expect(topicsOf(openRegister)).toEqual(
                    expect.arrayContaining([WILDCARD_BASE, WILDCARD])
                  );
                  expect(opened.find((call) => call.path === "/v1/roles/set")).toMatchObject({
                    status: 409,
                    body: { session_id: a, role: REVIEWER, soft: true },
                    answer: { role: REVIEWER, holder: a },
                  });
                  expect(grantsOf(opened)).toEqual([]);
                  const installed = await session.followed();
                  expect(installed.includes(WILDCARD_BASE)).toBe(true);
                  expect(installed.includes(WILDCARD)).toBe(true);
                  expect(recordedTopics(session)).not.toContain(WILDCARD_BASE);
                  expect(recordedTopics(session)).not.toContain(WILDCARD);
                  expect(session.row(a)).toEqual(expect.arrayContaining([WILDCARD_BASE, WILDCARD]));

                  const changeFrom = calls.length;
                  await session.host.treeTo([
                    ...session.host.context.sessionManager.getEntries(),
                    roleRecord(ROLE),
                  ]);
                  expect(registrationsCarrying(calls.slice(changeFrom), a, WILDCARD)).toEqual([]);

                  session.answerReads(a, "row");
                  session.answerHolders({ [ROLE]: a });
                  const replaceFrom = calls.length;
                  await session.host.switchTo(a);
                  const replaced = calls.slice(replaceFrom);
                  const replacedHolder = replaced.find((call) => call.path === `/v1/roles/${ROLE}`);
                  expect(replacedHolder).toMatchObject({
                    status: 200,
                    answer: { role: ROLE, holder: a },
                  });
                  expect(grantsOf(replaced)).toEqual([]);

                  const afterChange = calls.slice(changeFrom);
                  const baseRemovals = unsubscribesOf(afterChange, a, WILDCARD_BASE);
                  const wildcardRemovals = unsubscribesOf(afterChange, a, WILDCARD);
                  expect(baseRemovals.length).toBeGreaterThan(0);
                  expect(wildcardRemovals.length).toBeGreaterThan(0);
                  const removals = [...baseRemovals, ...wildcardRemovals];
                  expect(removals.every((call) => call.status === 200)).toBe(true);
                  const left = await session.followed();
                  expect(left.includes(WILDCARD_BASE)).toBe(false);
                  expect(left.includes(WILDCARD)).toBe(false);
                  expect(session.row(a)).not.toContain(WILDCARD_BASE);
                  expect(session.row(a)).not.toContain(WILDCARD);
                  const removedAt = Math.max(
                    ...removals.map((call) => call.answeredAt ?? Number.POSITIVE_INFINITY)
                  );
                  const replacement = registrationsCarrying(replaced, a, ROLE_TOPIC)[0];
                  expect(replacement?.status).toBe(200);
                  expect(replacement?.sentAt).toBeGreaterThan(removedAt);
                  expect(topicsOf(replacement)).not.toContain(WILDCARD_BASE);
                  expect(topicsOf(replacement)).not.toContain(WILDCARD);
                  expect(left.includes(ROLE_TOPIC)).toBe(true);
                  expect(await session.frame(WILDCARD_BASE, `${a}-outgoing-base`)).toBe(0);
                  expect(await session.frame(ROLE_TOPIC, `${a}-replacement`)).toBe(1);
                }
              );
            })
          );

          for (const row of [
            {
              name: "child-only T",
              end: "role-null",
              independent: false,
              parentKeeps: false,
            },
            {
              name: "independent parent T control",
              end: "role-null",
              independent: true,
              parentKeeps: true,
            },
            {
              name: "surviving admitted parent projection control",
              end: "replacement",
              independent: false,
              parentKeeps: true,
            },
          ] as const) {
            test(
              `addressed decision propagation: D1 a same-session role end stops parent delivery while child interest keeps the listener row: ${row.name}`,
              inRow(() => {
                const query = `addressed-decision-d1-${row.end}-${row.independent}`;
                const a = `ses_${query.replaceAll("-", "_")}`;
                const roleLane = `notifications.role.${ROLE}`;
                return withRoleTopic(
                  () =>
                    withToolTopics(
                      query,
                      (session) =>
                        withTopicWire(session, async (calls) => {
                          if (row.independent) {
                            const own = await session.tool("envoy_subscribe", {
                              topics: [ROLE_TOPIC],
                            });
                            expect(own.details.registrationError).toBeUndefined();
                            expect(recordedTopics(session)).toContain(ROLE_TOPIC);
                          }
                          const relay = resolveSubagentTopicRelay(
                            `/tmp/${a}/Scout.jsonl`,
                            "ses_child"
                          );
                          if (relay === undefined) {
                            throw new Error("the parent has no child topic relay");
                          }
                          const childFrames: string[] = [];
                          const child: SubagentTopicTarget = {
                            topics: new Map(),
                            open: () => true,
                            deliver: (frame) => {
                              childFrames.push(frame.subject);
                            },
                          };
                          const childAnswer = await relay.subscribe(child, [ROLE_TOPIC]);
                          expect({
                            refused: childAnswer.refused,
                            acceptedT: childAnswer.answer.topics.includes(ROLE_TOPIC),
                            childT: child.topics.has(ROLE_TOPIC),
                            rowT: session.row(a).includes(ROLE_TOPIC),
                          }).toEqual({ refused: [], acceptedT: true, childT: true, rowT: true });
                          const grantFrom = calls.length;
                          const grant = await parkClaim(session, ROLE);
                          grant.release();
                          const granted = await grant.claiming;
                          expect(granted.isError).not.toBe(true);
                          expect(granted.details.following).toEqual([ROLE_TOPIC]);
                          expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                            body: { session_id: a, role: ROLE },
                            answer: { session_id: a, topics: [roleLane] },
                          });
                          const heldFrom = childFrames.length;
                          expect(await session.frame(ROLE_TOPIC, `${a}-held`)).toBe(1);
                          expect(childFrames.slice(heldFrom)).toEqual([ROLE_TOPIC]);

                          const endFrom = calls.length;
                          if (row.end === "replacement") {
                            const replacement = await parkClaim(session, REVIEWER);
                            replacement.release();
                            const replaced = await replacement.claiming;
                            expect(replaced.isError).not.toBe(true);
                            expect(replaced.details).toMatchObject({
                              role: REVIEWER,
                              released: ROLE,
                              following: [ROLE_TOPIC],
                            });
                          } else {
                            await session.host.treeTo([
                              ...session.host.context.sessionManager.getEntries(),
                              custom("envoy-role-claim", { role: null }),
                            ]);
                          }
                          await settle();
                          expect(
                            unsubscribesOf(calls.slice(endFrom), a, roleLane).some(
                              (call) => call.status === 200
                            )
                          ).toBe(true);
                          await expect(
                            subscribeLegionNotice(a, NOTICE, session.host.context, ROLE)
                          ).rejects.toBeInstanceOf(RoleNotHeldError);
                          expect({
                            childT: child.topics.has(ROLE_TOPIC),
                            rowT: session.row(a).includes(ROLE_TOPIC),
                          }).toEqual({ childT: true, rowT: true });

                          const afterEnd = childFrames.length;
                          const parentT = (await session.followed()).includes(ROLE_TOPIC);
                          const parentFrameT = await session.frame(ROLE_TOPIC, `${a}-after-end`);
                          expect({
                            parentT,
                            parentFrameT,
                            childFrames: childFrames.slice(afterEnd),
                          }).toEqual({
                            parentT: row.parentKeeps,
                            parentFrameT: row.parentKeeps ? 1 : 0,
                            childFrames: [ROLE_TOPIC],
                          });

                          const releaseFrom = calls.length;
                          await relay.unsubscribe(child, [ROLE_TOPIC]);
                          await settle();
                          const released = unsubscribesOf(calls.slice(releaseFrom), a, ROLE_TOPIC);
                          expect({
                            childT: child.topics.has(ROLE_TOPIC),
                            listenerRemovedT: released.some((call) => call.status === 200),
                            rowT: session.row(a).includes(ROLE_TOPIC),
                            parentT: (await session.followed()).includes(ROLE_TOPIC),
                          }).toEqual({
                            childT: false,
                            listenerRemovedT: !row.parentKeeps,
                            rowT: row.parentKeeps,
                            parentT: row.parentKeeps,
                          });
                        }),
                      {
                        firstID: a,
                        sessionFile: `/tmp/${a}.jsonl`,
                        transcripts: true,
                        rows: true,
                        claims: "409self",
                        drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                      }
                    ),
                  { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [ROLE_TOPIC] }
                );
              })
            );
          }

          for (const row of [
            { name: "known row then a 409 naming the session", read: "row", claim: "409self" },
            { name: "unavailable row then an unanswered claim", read: "unknown", claim: "503" },
          ] as const) {
            test(
              `addressed decision propagation: D2 a contradicting holder read withdraws a confirmed hold topic before another claim: ${row.name}`,
              inRow(() => {
                const query = `addressed-decision-d2-${row.read}`;
                const a = `ses_${query.replaceAll("-", "_")}`;
                const other = `${a}_other`;
                const roleLane = `notifications.role.${ROLE}`;
                let unanswered = false;
                return withAuthorityWire(
                  query,
                  {
                    records: { [a]: [roleRecord(ROLE)] },
                    answer: (_session, path, request) =>
                      unanswered && path === "/v1/roles/set" && request.session_id === a
                        ? Response.json({ error: "listener overloaded" }, { status: 503 })
                        : undefined,
                  },
                  async (session, calls) => {
                    session.answerReads(a, "unknown");
                    const openFrom = calls.length;
                    await session.host.switchTo(a, "resume");
                    expect(
                      calls.slice(openFrom).find((call) => call.path === "/v1/roles/set")
                    ).toMatchObject({ status: 409, answer: { role: ROLE, holder: a } });
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      rowT: session.row(a).includes(ROLE_TOPIC),
                    }).toEqual({ liveT: true, rowT: true });
                    const grantFrom = calls.length;
                    const grant = await parkClaim(session, ROLE);
                    grant.release();
                    const granted = await grant.claiming;
                    expect(granted.isError).not.toBe(true);
                    expect(granted.details.following).toEqual([ROLE_TOPIC]);
                    expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                      body: { session_id: a, role: ROLE },
                      answer: { session_id: a, topics: [roleLane] },
                    });
                    expect(await session.frame(ROLE_TOPIC, `${a}-confirmed`)).toBe(1);

                    session.answerReads(a, row.read);
                    session.answerHolders({ [ROLE]: other });
                    unanswered = row.claim === "503";
                    const passFrom = calls.length;
                    await session.host.switchTo(a);
                    const pass = calls.slice(passFrom);
                    expect(pass.find((call) => call.path === `/v1/interests/${a}`)?.status).toBe(
                      row.read === "row" ? 200 : 503
                    );
                    const named = pass.find((call) => call.path === `/v1/roles/${ROLE}`);
                    expect(named).toMatchObject({
                      status: 200,
                      answer: { role: ROLE, holder: other },
                    });
                    const firstRegister = subscribesOf(pass, a)[0];
                    expect(firstRegister?.status).toBe(200);
                    expect(named?.answeredAt).toBeLessThan(firstRegister?.sentAt ?? 0);
                    const claims = pass.filter((call) => call.path === "/v1/roles/set");
                    expect(firstRegister?.sentAt ?? Number.POSITIVE_INFINITY).toBeLessThan(
                      claims[0]?.sentAt ?? Number.POSITIVE_INFINITY
                    );
                    expect(topicsOf(firstRegister)).not.toContain(ROLE_TOPIC);

                    expect(claims.length).toBeGreaterThan(0);
                    for (const claim of claims) {
                      expect(claim).toMatchObject(
                        row.claim === "503"
                          ? { status: 503 }
                          : { status: 409, answer: { role: ROLE, holder: a } }
                      );
                    }
                    expect(grantsOf(pass)).toEqual([]);
                    expect(registrationsCarrying(pass, a, ROLE_TOPIC)).toEqual([]);
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                    const reconnected = await session.reconnect();
                    expect(reconnected.filter(({ topics }) => topics.includes(ROLE_TOPIC))).toEqual(
                      []
                    );
                    expect(await session.frame(ROLE_TOPIC, `${a}-contradicted`)).toBe(0);
                    const stopFrom = calls.length;
                    await stopSession(session);
                    expect(unsubscribesOf(calls.slice(stopFrom), a, roleLane)[0]).toMatchObject({
                      status: 200,
                      body: {
                        session_id: a,
                        topics: [roleLane],
                        client_instance_id: expect.any(String),
                      },
                    });
                  }
                );
              })
            );
          }

          test(
            "addressed decision propagation: D2 an unavailable-row other-holder read with no newer self answer cannot restore T on B to A",
            inRow(() =>
              withOpeningPair("addressed-decision-d2-no-self", async (session, a, b) => {
                const previous = rowFetch();
                let unanswered = true;
                globalThis.fetch = standInFetch(async (input, init) => {
                  const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                  if (
                    unanswered &&
                    new URL(input.toString()).pathname === "/v1/roles/set" &&
                    request.session_id === a &&
                    request.role === ROLE
                  ) {
                    return Response.json({ error: "listener overloaded" }, { status: 503 });
                  }
                  return previous(input, init);
                });
                try {
                  await withTopicWire(session, async (calls) => {
                    session.answerReads(a, "unknown");
                    session.answerHolders({ [ROLE]: `${a}_other`, [REVIEWER]: b });
                    const decisionFrom = calls.length;
                    await session.host.switchTo(a, "resume");
                    const decision = calls.slice(decisionFrom);
                    expect(
                      decision.some(
                        (call) => call.path === `/v1/interests/${a}` && call.status === 503
                      )
                    ).toBe(true);
                    expect(
                      decision.find(
                        (call) => call.path === `/v1/roles/${ROLE}` && call.status === 200
                      )?.answer
                    ).toMatchObject({ role: ROLE, holder: `${a}_other` });
                    expect(registrationsCarrying(decision, a, ROLE_TOPIC)).toEqual([]);
                    const claims = decision.filter(
                      (call) => call.path === "/v1/roles/set" && call.body.session_id === a
                    );
                    expect(claims.length).toBeGreaterThan(0);
                    expect(claims.every((call) => call.status === 503)).toBe(true);
                    unanswered = false;
                    await session.host.switchTo(b, "resume");
                    session.answerReads(a, [agent(a), ROLE_TOPIC, OWN]);
                    session.answerHolders("unknown");
                    const from = session.received.length;
                    const callFrom = calls.length;
                    const first = session.hold(agent(a));
                    const returning = session.host.switchTo(a, "resume");
                    try {
                      await until(
                        "the later complete-row return before any role claim",
                        rowProbe(() => first.at() >= 0)
                      );
                      const returned = calls.slice(callFrom);
                      expect(
                        returned.find(
                          (call) => call.path === `/v1/interests/${a}` && call.status === 200
                        )?.answer
                      ).toMatchObject({ session_id: a, topics: [agent(a), ROLE_TOPIC, OWN] });
                      expect(
                        returned.some(
                          (call) => call.path === `/v1/roles/${ROLE}` && call.status === 503
                        )
                      ).toBe(true);
                      expect(returned.some((call) => call.path === "/v1/roles/set")).toBe(false);
                      expect({
                        firstT: registrationsOf(session, a, from)[0]?.includes(ROLE_TOPIC),
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        ownU: recordedTopics(session).includes(OWN),
                      }).toEqual({ firstT: false, liveT: false, ownU: true });
                    } finally {
                      first.release();
                      await returning;
                    }
                    await session.reconnect();
                    const wire = registrationsOf(session, a, from);
                    expect(wire[0]).toContain(OWN);
                    expect(wire.every((topics) => !topics.includes(ROLE_TOPIC))).toBe(true);
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      frameT: await session.frame(ROLE_TOPIC, `${a}-no-newer-self`),
                      frameU: await session.frame(OWN, `${a}-independent-U`),
                    }).toEqual({ liveT: false, frameT: 0, frameU: 1 });
                    const grantFrom = calls.length;
                    const later = await parkClaim(session, ROLE);
                    later.release();
                    expect((await later.claiming).isError).not.toBe(true);
                    expect(grantsOf(calls.slice(grantFrom))[0]?.answer).toMatchObject({
                      session_id: a,
                    });
                    const laterFrom = session.received.length;
                    await session.reconnect();
                    expect(registrationsOf(session, a, laterFrom)[0]).toContain(ROLE_TOPIC);
                    expect(await session.frame(ROLE_TOPIC, `${a}-later-grant`)).toBe(1);
                  });
                } finally {
                  globalThis.fetch = previous;
                }
              })
            )
          );

          for (const row of [
            { name: "explicit other-holder refusal", refusal: true },
            { name: "no refusal control", refusal: false },
          ] as const) {
            test(
              `addressed decision propagation: D3 a hard refusal during paused recovery cleanup stops the prepared opening: ${row.name}`,
              inRow(() =>
                withRefusedOpening(
                  `addressed-decision-d3-${row.refusal}`,
                  async (session, a, outer) => {
                    const other = `${a}_other`;
                    const staleFrom = outer.length;
                    await session.host.treeTo([
                      ...session.host.context.sessionManager.getEntries(),
                      roleRecord(REVIEWER),
                    ]);
                    expect(
                      outer
                        .slice(staleFrom)
                        .filter((call) => call.path === "/v1/interests/subscribe")
                    ).toEqual([]);
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                    expect(session.row(a)).toContain(ROLE_TOPIC);
                    const previous = rowFetch();
                    const cleanupGate = Promise.withResolvers<void>();
                    let cleanupParked = false;
                    globalThis.fetch = standInFetch(async (input, init) => {
                      const path = new URL(input.toString()).pathname;
                      const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                      if (
                        !cleanupParked &&
                        path === "/v1/interests/unsubscribe" &&
                        request.session_id === a &&
                        Array.isArray(request.topics) &&
                        request.topics.includes(ROLE_TOPIC)
                      ) {
                        cleanupParked = true;
                        await cleanupGate.promise;
                        return previous(input, init);
                      }
                      if (
                        path === "/v1/roles/set" &&
                        request.session_id === a &&
                        request.role === REVIEWER &&
                        request.soft !== true
                      ) {
                        session.answerHolders({ [REVIEWER]: other });
                        return Response.json(
                          {
                            error: `role ${REVIEWER} is held by ${other}`,
                            role: REVIEWER,
                            holder: other,
                          },
                          { status: 409 }
                        );
                      }
                      return previous(input, init);
                    });
                    let recovering: Promise<unknown> | undefined;
                    try {
                      await withTopicWire(session, async (calls) => {
                        session.answerReads(a, "row");
                        session.answerHolders({});
                        const recoveryFrom = calls.length;
                        recovering = session.host.switchTo(a);
                        await waitFor(
                          "the S preparation's paused prerequisite cleanup of T",
                          () => cleanupParked
                        );
                        const prepared = calls.slice(recoveryFrom);
                        expect(
                          prepared.find(
                            (call) => call.path === `/v1/interests/${a}` && call.status === 200
                          )?.answer
                        ).toMatchObject({
                          session_id: a,
                          topics: expect.arrayContaining([ROLE_TOPIC, OWN]),
                        });
                        expect(
                          prepared.find((call) => call.path === `/v1/roles/${REVIEWER}`)?.status
                        ).toBe(404);
                        expect(
                          prepared.filter((call) => call.path === "/v1/interests/subscribe")
                        ).toEqual([]);
                        expect((await session.followed()).includes(REVIEWS)).toBe(false);
                        if (row.refusal) {
                          const refusalFrom = calls.length;
                          const refused = await session
                            .tool("envoy_role_set", { role: REVIEWER })
                            .then(
                              (answer) => ({ error: answer.isError === true }),
                              () => ({ error: true })
                            );
                          expect(refused).toEqual({ error: true });
                          expect(
                            calls.slice(refusalFrom).filter((call) => call.path === "/v1/roles/set")
                          ).toEqual([
                            expect.objectContaining({
                              status: 409,
                              body: expect.objectContaining({ session_id: a, role: REVIEWER }),
                              answer: expect.objectContaining({ holder: other }),
                            }),
                          ]);
                          expect((await session.followed()).includes(REVIEWS)).toBe(false);
                        }
                        const resumedFrom = calls.length;
                        cleanupGate.resolve();
                        await recovering;
                        const resumed = calls.slice(resumedFrom);
                        expect(
                          calls
                            .slice(recoveryFrom)
                            .some(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                topicsOf(call).includes(ROLE_TOPIC) &&
                                call.status === 200
                            )
                        ).toBe(true);
                        expect({
                          carriedV: registrationsCarrying(resumed, a, REVIEWS).length > 0,
                          liveV: (await session.followed()).includes(REVIEWS),
                        }).toEqual({ carriedV: !row.refusal, liveV: !row.refusal });
                        expect({
                          frameV: await session.frame(REVIEWS, `${a}-prepared-S`),
                          ownU: recordedTopics(session).includes(OWN),
                          frameU: await session.frame(OWN, `${a}-unrelated-U`),
                        }).toEqual({ frameV: row.refusal ? 0 : 1, ownU: true, frameU: 1 });
                      });
                    } finally {
                      cleanupGate.resolve();
                      await Promise.allSettled([recovering]);
                      globalThis.fetch = previous;
                    }
                  },
                  { independent: [OWN] }
                )
              )
            );
          }

          test(
            "addressed decision propagation: D4 a stale no-role settlement keeps a newer same-visit S replay refusal",
            inRow(() => {
              const query = "addressed-decision-d4";
              const a = `ses_${query.replaceAll("-", "_")}`;
              return withAuthorityWire(
                query,
                {
                  records: { [a]: [roleRecord(ROLE)] },
                  topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] },
                },
                async (session, calls) => {
                  session.answerReads(a, "unknown");
                  await session.host.switchTo(a, "resume");
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    rowT: session.row(a).includes(ROLE_TOPIC),
                  }).toEqual({ liveT: true, rowT: true });
                  const previous = rowFetch();
                  const readGate = Promise.withResolvers<void>();
                  let arming = false;
                  let registered = false;
                  let parked = false;
                  globalThis.fetch = standInFetch(async (input, init) => {
                    const path = new URL(input.toString()).pathname;
                    const method = init?.method ?? "GET";
                    if (
                      arming &&
                      registered &&
                      !parked &&
                      path === `/v1/interests/${a}` &&
                      method === "GET"
                    ) {
                      parked = true;
                      await readGate.promise;
                      return previous(input, init);
                    }
                    const answer = await previous(input, init);
                    if (arming && path === "/v1/interests/subscribe") registered = true;
                    return answer;
                  });
                  let noRole: Promise<unknown> | undefined;
                  try {
                    session.answerHolders({ [REVIEWER]: a });
                    const noRoleFrom = calls.length;
                    arming = true;
                    noRole = session.host.treeTo([
                      ...session.host.context.sessionManager.getEntries(),
                      custom("envoy-role-claim", { role: null }),
                    ]);
                    await waitFor("the no-role settlement's paused row read", () => parked);
                    arming = false;
                    const decided = calls.slice(noRoleFrom);
                    expect(subscribesOf(decided, a)[0]?.status).toBe(200);
                    expect(registrationsCarrying(decided, a, ROLE_TOPIC)).toEqual([]);
                    expect(decided.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);

                    const grantFrom = calls.length;
                    const grant = await parkClaim(session, REVIEWER);
                    grant.release();
                    const granted = await grant.claiming;
                    expect(granted.isError).not.toBe(true);
                    expect(granted.details.following).toEqual([REVIEWS]);
                    expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                      body: { session_id: a, role: REVIEWER },
                    });
                    const removalFrom = calls.length;
                    session.removal(REVIEWS, new Date());
                    await waitFor("the fresh S replay removal's answer", () =>
                      natsState.published.some(
                        (message) =>
                          message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                          new TextDecoder().decode(message.data) === "done"
                      )
                    );
                    await settle();
                    expect(
                      unsubscribesOf(calls.slice(removalFrom), a, REVIEWS).map(
                        (call) => call.status
                      )
                    ).toContain(200);
                    expect((await session.followed()).includes(REVIEWS)).toBe(false);
                    expect(await session.frame(REVIEWS, `${a}-removed-S`)).toBe(0);
                  } finally {
                    arming = false;
                    readGate.resolve();
                    await noRole;
                    globalThis.fetch = previous;
                  }

                  session.answerReads(a, "unknown");
                  session.answerHolders({ [REVIEWER]: a });
                  const checkFrom = calls.length;
                  await session.host.switchTo(a);
                  const check = calls.slice(checkFrom);
                  const named = check.find((call) => call.path === `/v1/roles/${REVIEWER}`);
                  expect(named).toMatchObject({
                    status: 200,
                    answer: { role: REVIEWER, holder: a },
                  });
                  const firstRegister = subscribesOf(check, a)[0];
                  expect(firstRegister?.status).toBe(200);
                  expect(named?.answeredAt).toBeLessThan(firstRegister?.sentAt ?? 0);
                  expect(check.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                  expect({
                    carriedV: topicsOf(firstRegister).includes(REVIEWS),
                    liveV: (await session.followed()).includes(REVIEWS),
                  }).toEqual({ carriedV: false, liveV: false });
                  expect(await session.frame(REVIEWS, `${a}-newer-refusal`)).toBe(0);
                }
              );
            })
          );

          test(
            "addressed decision propagation: D4 control: a current no-role settlement still retires the old R replay refusal with no installed opening",
            inRow(() => {
              const query = "addressed-decision-d4-control";
              const a = `ses_${query.replaceAll("-", "_")}`;
              const c = `${a}_c`;
              return withAuthorityWire(
                query,
                { records: { [a]: [roleRecord(ROLE)] } },
                async (session, calls) => {
                  session.answerReads(a, "unknown");
                  await session.host.switchTo(a, "resume");
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    rowT: session.row(a).includes(ROLE_TOPIC),
                  }).toEqual({ liveT: true, rowT: true });
                  const removalFrom = calls.length;
                  session.removal(ROLE_TOPIC, new Date());
                  await waitFor("A's accepted fresh unheld replay removal", () =>
                    natsState.published.some(
                      (message) =>
                        message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                        new TextDecoder().decode(message.data) === "done"
                    )
                  );
                  await settle();
                  expect(
                    unsubscribesOf(calls.slice(removalFrom), a, ROLE_TOPIC).map(
                      (call) => call.status
                    )
                  ).toContain(200);
                  expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                  expect(await session.frame(ROLE_TOPIC, `${a}-refused`)).toBe(0);

                  const previous = rowFetch();
                  const readGate = Promise.withResolvers<void>();
                  let arming = false;
                  let registered = false;
                  let parked = false;
                  globalThis.fetch = standInFetch(async (input, init) => {
                    const path = new URL(input.toString()).pathname;
                    const method = init?.method ?? "GET";
                    if (
                      arming &&
                      registered &&
                      !parked &&
                      path === `/v1/interests/${a}` &&
                      method === "GET"
                    ) {
                      parked = true;
                      await readGate.promise;
                      return previous(input, init);
                    }
                    const answer = await previous(input, init);
                    if (arming && path === "/v1/interests/subscribe") registered = true;
                    return answer;
                  });
                  let noRole: Promise<unknown> | undefined;
                  try {
                    session.answerReads(a, "row");
                    const noRoleFrom = calls.length;
                    arming = true;
                    noRole = session.host.treeTo([
                      ...session.host.context.sessionManager.getEntries(),
                      custom("envoy-role-claim", { role: null }),
                    ]);
                    await waitFor("the current no-role settlement's paused row read", () => parked);
                    arming = false;
                    const decided = calls.slice(noRoleFrom);
                    expect(subscribesOf(decided, a)[0]?.status).toBe(200);
                    expect(decided.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                    const rowReads = decided.filter((call) => call.path === `/v1/interests/${a}`);
                    expect(rowReads.length).toBeGreaterThan(0);
                    expect(rowReads.every((call) => call.status === 200)).toBe(true);
                  } finally {
                    arming = false;
                    readGate.resolve();
                    await noRole;
                    globalThis.fetch = previous;
                  }

                  const backFrom = calls.length;
                  await session.host.treeTo([
                    ...(session.host.context.sessionManager.getBranch?.() ?? []),
                    roleRecord(ROLE),
                  ]);
                  expect(grantsOf(calls.slice(backFrom))).toEqual([]);
                  await session.host.switchTo(c, "new");
                  session.answerReads(a, [agent(a)]);
                  session.answerHolders({});
                  const reopenFrom = calls.length;
                  await session.host.switchTo(a, "resume");
                  const reopened = calls.slice(reopenFrom);
                  expect(reopened.find((call) => call.path === `/v1/interests/${a}`)).toMatchObject(
                    {
                      status: 200,
                      answer: { session_id: a, topics: [agent(a)] },
                    }
                  );
                  const named = reopened.find((call) => call.path === `/v1/roles/${ROLE}`);
                  expect(named?.status).toBe(404);
                  const firstRegister = subscribesOf(reopened, a)[0];
                  expect(firstRegister?.status).toBe(200);
                  expect(named?.answeredAt).toBeLessThan(firstRegister?.sentAt ?? 0);
                  expect(grantsOf(reopened)).toEqual([]);
                  expect({
                    carriedT: topicsOf(firstRegister).includes(ROLE_TOPIC),
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                  }).toEqual({ carriedT: true, liveT: true });
                  expect(await session.frame(ROLE_TOPIC, `${a}-fresh-R`)).toBe(1);
                }
              );
            })
          );

          for (const row of [
            { name: "unconfirmed unwitnessed adoption", state: "adopted", kept: false },
            { name: "confirmed grant control", state: "confirmed", kept: true },
            { name: "witnessed unheld recovery control", state: "witnessed", kept: true },
          ] as const) {
            test(
              `addressed decision propagation: D5 unsubscribe keeps T only for admitted role projection authority: ${row.name}`,
              inRow(() => {
                const query = `addressed-decision-d5-${row.state}`;
                const a = `ses_${query.replaceAll("-", "_")}`;
                const c = `${a}_c`;
                const roleLane = `notifications.role.${ROLE}`;
                let failHandBack = false;
                return withAuthorityWire(
                  query,
                  {
                    records: { [a]: [roleRecord(ROLE)] },
                    answer: (_session, path, request) =>
                      failHandBack &&
                      path === "/v1/interests/unsubscribe" &&
                      request.session_id === a &&
                      Array.isArray(request.topics) &&
                      request.topics.includes(roleLane)
                        ? Response.json({ error: "hand-back refused" }, { status: 400 })
                        : undefined,
                  },
                  async (session, calls) => {
                    session.answerReads(a, "unknown");
                    await session.host.switchTo(a, "resume");
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      rowT: session.row(a).includes(ROLE_TOPIC),
                    }).toEqual({ liveT: true, ownT: false, rowT: true });
                    const independent = await session.tool("envoy_subscribe", {
                      topics: [ROLE_TOPIC],
                    });
                    expect(independent.details.already).toEqual([ROLE_TOPIC]);
                    expect(independent.details.registrationError).toBeUndefined();
                    expect(recordedTopics(session)).toContain(ROLE_TOPIC);
                    if (row.state !== "witnessed") {
                      const grantFrom = calls.length;
                      const grant = await parkClaim(session, ROLE);
                      grant.release();
                      const granted = await grant.claiming;
                      expect(granted.isError).not.toBe(true);
                      expect(granted.details.following).toEqual([ROLE_TOPIC]);
                      expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                        body: { session_id: a, role: ROLE },
                      });
                    }
                    if (row.state === "adopted") {
                      const leaveFrom = calls.length;
                      failHandBack = true;
                      try {
                        await session.host.switchTo(c, "new");
                        await settle();
                      } finally {
                        failHandBack = false;
                      }
                      const abandoned = unsubscribesOf(calls.slice(leaveFrom), a, roleLane);
                      expect(abandoned.length).toBeGreaterThan(0);
                      expect(abandoned.every((call) => call.status === 400)).toBe(true);
                      session.answerReads(a, "unknown");
                      session.answerHolders("unknown");
                      const returnFrom = calls.length;
                      await session.host.switchTo(a, "resume");
                      const returned = calls.slice(returnFrom);
                      const rowReads = returned.filter(
                        (call) => call.path === `/v1/interests/${a}`
                      );
                      expect(rowReads.length).toBeGreaterThan(0);
                      expect(rowReads.every((call) => call.status === 503)).toBe(true);
                      const holderReads = returned.filter(
                        (call) => call.path === `/v1/roles/${ROLE}`
                      );
                      expect(holderReads.length).toBeGreaterThan(0);
                      expect(holderReads.every((call) => call.status === 503)).toBe(true);
                      expect(grantsOf(returned)).toEqual([]);
                      const claims = returned.filter((call) => call.path === "/v1/roles/set");
                      expect(claims.length).toBeGreaterThan(0);
                      for (const claim of claims) {
                        expect(claim).toMatchObject({
                          status: 409,
                          answer: { role: ROLE, holder: a },
                        });
                      }
                      expect(unsubscribesOf(returned, a, roleLane)).toEqual([]);
                      await subscribeLegionNotice(a, NOTICE, session.host.context, ROLE);
                      expect({
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      }).toEqual({ liveT: true, ownT: true });
                    }
                    const unsubscribeFrom = calls.length;
                    const answer = await session.tool("envoy_unsubscribe", {
                      topics: [ROLE_TOPIC],
                    });
                    expect({
                      removed: answer.details.removed,
                      kept: answer.details.kept,
                      registrationError: answer.details.registrationError,
                    }).toEqual({
                      removed: row.kept ? [] : [ROLE_TOPIC],
                      kept: row.kept ? [ROLE_TOPIC] : undefined,
                      registrationError: undefined,
                    });
                    const removals = unsubscribesOf(calls.slice(unsubscribeFrom), a, ROLE_TOPIC);
                    expect({
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      ownT: recordedTopics(session).includes(ROLE_TOPIC),
                      removedAtListener: removals.some((call) => call.status === 200),
                      frameT: await session.frame(ROLE_TOPIC, `${a}-after-unsubscribe`),
                    }).toEqual({
                      liveT: row.kept,
                      ownT: false,
                      removedAtListener: !row.kept,
                      frameT: row.kept ? 1 : 0,
                    });
                  }
                );
              })
            );
          }

          for (const row of [
            { name: "deferred automatic claim", mode: "deferred" },
            { name: "confirming holder read control", mode: "confirming" },
          ] as const) {
            test(
              `addressed decision propagation: D6 a cleanup-gated automatic claim stays undecided: ${row.name}`,
              inRow(async () => {
                const query = `addressed-decision-d6-${row.mode}`;
                const a = `ses_${query.replaceAll("-", "_")}`;
                const gate = Promise.withResolvers<void>();
                const ready = Promise.withResolvers<void>();
                const ended = Promise.withResolvers<void>();
                let armed = false;
                const realLane = registrationLanes.registrationLane;
                const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
                  (options) =>
                    realLane({
                      ...options,
                      register: async (sent) => {
                        if (!armed) return options.register(sent);
                        armed = false;
                        ready.resolve();
                        await gate.promise;
                        try {
                          return await options.register(sent);
                        } finally {
                          ended.resolve();
                        }
                      },
                    })
                );
                try {
                  await withRoleTopic(
                    () =>
                      withToolTopics(
                        query,
                        (session) =>
                          withTopicWire(session, async (calls) => {
                            const own = await session.tool("envoy_subscribe", { topics: [OTHER] });
                            expect(own.details.registrationError).toBeUndefined();
                            expect(recordedTopics(session)).toContain(OTHER);
                            expect(session.row(a)).toContain(REVIEWS);
                            expect(await session.frame(REVIEWS, `${a}-initial-V`)).toBe(1);
                            expect(recordedTopics(session)).not.toContain(REVIEWS);
                            const previous = rowFetch();
                            let fail = true;
                            let attempted = false;
                            const manager = session.host.context.sessionManager;
                            const branch = manager.getBranch;
                            let changed = false;
                            Object.defineProperty(manager, "getBranch", {
                              configurable: true,
                              value: () =>
                                changed ? [roleRecord(REVIEWER)] : (branch?.call(manager) ?? []),
                            });
                            globalThis.fetch = standInFetch(async (input, init) => {
                              const request =
                                typeof init?.body === "string" ? JSON.parse(init.body) : {};
                              if (
                                new URL(input.toString()).pathname ===
                                  "/v1/interests/unsubscribe" &&
                                request.session_id === a &&
                                request.topics?.includes(REVIEWS)
                              ) {
                                attempted = true;
                                if (fail) {
                                  return Response.json(
                                    { error: "cleanup not applied" },
                                    { status: 400 }
                                  );
                                }
                              }
                              return previous(input, init);
                            });
                            try {
                              session.answerHolders({ [ROLE]: a, [REVIEWER]: a });
                              armed = true;
                              pushNatsStatus("reconnect");
                              await ready.promise;
                              changed = true;
                              gate.resolve();
                              await ended.promise;
                              expect(attempted).toBe(false);
                              expect((await session.followed()).includes(REVIEWS)).toBe(false);
                              expect(session.row(a)).toContain(REVIEWS);
                              if (row.mode === "deferred") {
                                const gatedFrom = calls.length;
                                await session.host.switchTo(a);
                                const gated = calls.slice(gatedFrom);
                                expect(attempted).toBe(true);
                                expect(session.row(a)).toContain(REVIEWS);
                                expect(
                                  gated.filter((call) => call.path === "/v1/roles/set")
                                ).toEqual([]);
                                expect(registrationsCarrying(gated, a, ROLE_TOPIC)).toEqual([]);
                                expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);

                                changed = false;
                                session.answerHolders("unknown");
                                const revertFrom = calls.length;
                                await session.host.switchTo(a);
                                const reverted = calls.slice(revertFrom);
                                expect(
                                  reverted.find(
                                    (call) =>
                                      call.path === `/v1/interests/${a}` && call.status === 200
                                  )?.answer
                                ).toMatchObject({
                                  session_id: a,
                                  topics: expect.arrayContaining([REVIEWS]),
                                });
                                const named = reverted.filter(
                                  (call) => call.path === `/v1/roles/${ROLE}`
                                );
                                expect(named.length).toBeGreaterThan(0);
                                expect(named.every((call) => call.status === 503)).toBe(true);
                                const firstRegister = subscribesOf(reverted, a)[0];
                                expect(firstRegister?.status).toBe(200);
                                expect(
                                  firstRegister?.sentAt ?? Number.POSITIVE_INFINITY
                                ).toBeLessThan(
                                  reverted.find((call) => call.path === "/v1/roles/set")?.sentAt ??
                                    Number.POSITIVE_INFINITY
                                );
                                expect({
                                  carriedV: topicsOf(firstRegister).includes(REVIEWS),
                                  liveV: (await session.followed()).includes(REVIEWS),
                                }).toEqual({ carriedV: true, liveV: true });
                                expect(await session.frame(REVIEWS, `${a}-undecided-proof`)).toBe(
                                  1
                                );
                                expect(grantsOf(reverted)).toEqual([]);
                              } else {
                                const grantFrom = calls.length;
                                const grant = await parkClaim(session, REVIEWER);
                                grant.release();
                                const granted = await grant.claiming;
                                expect(granted.isError).not.toBe(true);
                                expect(granted.details.following).toBeUndefined();
                                expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                                  body: { session_id: a, role: REVIEWER },
                                  answer: {
                                    session_id: a,
                                    topics: [`notifications.role.${REVIEWER}`],
                                  },
                                });
                                expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                                const tickFrom = calls.length;
                                const confirmedAfterRegistration = (): boolean => {
                                  const tick = calls.slice(tickFrom);
                                  const reads = tick.filter(
                                    (call) =>
                                      call.path === `/v1/roles/${REVIEWER}` && call.status === 200
                                  );
                                  const registeredAfterRead = subscribesOf(tick, a).find(
                                    (call) =>
                                      call.answeredAt !== undefined &&
                                      call.sentAt >
                                        (reads[0]?.answeredAt ?? Number.POSITIVE_INFINITY)
                                  );
                                  return reads.some(
                                    (call) =>
                                      call.sentAt >
                                      (registeredAfterRead?.answeredAt ?? Number.POSITIVE_INFINITY)
                                  );
                                };
                                const end = session.host.timeline.now + SESSION_HEARTBEAT_MS;
                                await session.host.run(() => end);
                                await waitFor(
                                  "the heartbeat's confirming holder read after its registration",
                                  confirmedAfterRegistration
                                );
                                await settle();
                                expect(
                                  calls
                                    .slice(tickFrom)
                                    .filter((call) => call.path === "/v1/roles/set")
                                ).toEqual([]);
                                expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);

                                fail = false;
                                const cleanFrom = calls.length;
                                await session.host.switchTo(a);
                                const cleaned = calls.slice(cleanFrom);
                                const removed = cleaned.find(
                                  (call) =>
                                    call.path === "/v1/interests/unsubscribe" &&
                                    topicsOf(call).includes(REVIEWS) &&
                                    call.status === 200
                                );
                                const replacement = registrationsCarrying(
                                  cleaned,
                                  a,
                                  ROLE_TOPIC
                                )[0];
                                expect(removed).toBeDefined();
                                expect(replacement?.status).toBe(200);
                                expect(removed?.answeredAt).toBeLessThan(replacement?.sentAt ?? 0);
                                expect(
                                  calls
                                    .slice(tickFrom)
                                    .filter((call) => call.path === "/v1/roles/set")
                                ).toEqual([]);
                                expect({
                                  liveT: (await session.followed()).includes(ROLE_TOPIC),
                                  frameT: await session.frame(ROLE_TOPIC, `${a}-held-S`),
                                  frameV: await session.frame(REVIEWS, `${a}-old-V`),
                                }).toEqual({ liveT: true, frameT: 1, frameV: 0 });
                              }
                            } finally {
                              gate.resolve();
                              globalThis.fetch = previous;
                              Object.defineProperty(manager, "getBranch", {
                                configurable: true,
                                value: branch,
                              });
                            }
                          }),
                        {
                          firstID: a,
                          sessionFile: `/tmp/${a}.jsonl`,
                          transcripts: true,
                          rows: true,
                          claims: "409self",
                          records: { [a]: [roleRecord(ROLE)] },
                          drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                        }
                      ),
                    { [ROLE]: [REVIEWS], [REVIEWER]: [ROLE_TOPIC] }
                  );
                } finally {
                  gate.resolve();
                  creating.mockRestore();
                }
              })
            );
          }

          test(
            "addressed decision propagation: D6 a deferred cleanup-gated heartbeat preserves outage memory until a confirming holder read reports reregistered",
            inRow(async () => {
              const query = "addressed-decision-d6-outage-memory";
              const a = `ses_${query.replaceAll("-", "_")}`;
              const gate = Promise.withResolvers<void>();
              const ready = Promise.withResolvers<void>();
              const ended = Promise.withResolvers<void>();
              const regained: { readonly role: string; readonly reason: string }[] = [];
              onEnvoyRoleRegained(async (role, reason) => {
                regained.push({ role, reason });
              });
              let armed = false;
              const realLane = registrationLanes.registrationLane;
              const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
                (options) =>
                  realLane({
                    ...options,
                    register: async (sent) => {
                      if (!armed) return options.register(sent);
                      armed = false;
                      ready.resolve();
                      await gate.promise;
                      try {
                        return await options.register(sent);
                      } finally {
                        ended.resolve();
                      }
                    },
                  })
              );
              try {
                await withRoleTopic(
                  () =>
                    withToolTopics(
                      query,
                      (session) =>
                        withTopicWire(session, async (calls) => {
                          expect(session.row(a)).toContain(REVIEWS);
                          expect((await session.followed()).includes(REVIEWS)).toBe(true);
                          expect(recordedTopics(session)).not.toContain(REVIEWS);
                          expect(await session.frame(REVIEWS, `${a}-initial-V`)).toBe(1);
                          const previous = rowFetch();
                          let cleanupFailing = true;
                          let cleanupAttempts = 0;
                          const manager = session.host.context.sessionManager;
                          const branch = manager.getBranch;
                          let changed = false;
                          Object.defineProperty(manager, "getBranch", {
                            configurable: true,
                            value: () =>
                              changed ? [roleRecord(REVIEWER)] : (branch?.call(manager) ?? []),
                          });
                          globalThis.fetch = standInFetch(async (input, init) => {
                            const request =
                              typeof init?.body === "string" ? JSON.parse(init.body) : {};
                            if (
                              new URL(input.toString()).pathname === "/v1/interests/unsubscribe" &&
                              request.session_id === a &&
                              Array.isArray(request.topics) &&
                              request.topics.includes(REVIEWS)
                            ) {
                              cleanupAttempts += 1;
                              if (cleanupFailing) {
                                return Response.json(
                                  { error: "cleanup not applied" },
                                  { status: 400 }
                                );
                              }
                            }
                            return previous(input, init);
                          });
                          let acceptRegistrations: (() => void) | undefined;
                          try {
                            session.answerHolders({ [ROLE]: a, [REVIEWER]: a });
                            armed = true;
                            pushNatsStatus("reconnect");
                            await ready.promise;
                            changed = true;
                            gate.resolve();
                            await ended.promise;
                            expect(cleanupAttempts).toBe(0);
                            expect((await session.followed()).includes(REVIEWS)).toBe(false);
                            expect(session.row(a)).toContain(REVIEWS);
                            expect(regained).toEqual([]);

                            const outageFrom = calls.length;
                            acceptRegistrations = session.answerAll(agent(a), "unavailable");
                            const outageEnd = session.host.timeline.now + SESSION_HEARTBEAT_MS;
                            await session.host.run(() => outageEnd);
                            await waitFor("the heartbeat's refused registration", () =>
                              subscribesOf(calls.slice(outageFrom), a).some(
                                (call) => call.status === 503
                              )
                            );
                            await session.host.switchTo(a);
                            await settle();
                            acceptRegistrations();
                            acceptRegistrations = undefined;
                            const outage = calls.slice(outageFrom);
                            expect(
                              subscribesOf(outage, a).some((call) => call.status === 503)
                            ).toBe(true);
                            expect(outage.filter((call) => call.path === "/v1/roles/set")).toEqual(
                              []
                            );
                            expect(regained).toEqual([]);

                            const gatedFrom = calls.length;
                            const cleanupBefore = cleanupAttempts;
                            const gatedEnd = session.host.timeline.now + SESSION_HEARTBEAT_MS;
                            await session.host.run(() => gatedEnd);
                            await waitFor(
                              "the cleanup-gated heartbeat's accepted registration",
                              () =>
                                cleanupAttempts > cleanupBefore &&
                                subscribesOf(calls.slice(gatedFrom), a).some(
                                  (call) => call.status === 200
                                )
                            );
                            await session.host.switchTo(a);
                            await settle();
                            const gated = calls.slice(gatedFrom);
                            expect(session.row(a)).toContain(REVIEWS);
                            expect(gated.filter((call) => call.path === "/v1/roles/set")).toEqual(
                              []
                            );
                            expect(registrationsCarrying(gated, a, ROLE_TOPIC)).toEqual([]);
                            expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                            expect(regained).toEqual([]);

                            const grantFrom = calls.length;
                            const grant = await parkClaim(session, REVIEWER);
                            grant.release();
                            const granted = await grant.claiming;
                            expect(granted.isError).not.toBe(true);
                            expect(granted.details.following).toBeUndefined();
                            expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                              body: { session_id: a, role: REVIEWER },
                              answer: {
                                session_id: a,
                                topics: [`notifications.role.${REVIEWER}`],
                              },
                            });
                            expect(regained).toEqual([]);

                            const confirmingFrom = calls.length;
                            const confirmingEnd = session.host.timeline.now + SESSION_HEARTBEAT_MS;
                            await session.host.run(() => confirmingEnd);
                            await waitFor("the confirming heartbeat's holder read", () => {
                              const confirming = calls.slice(confirmingFrom);
                              const registered = subscribesOf(confirming, a).find(
                                (call) => call.status === 200
                              );
                              return confirming.some(
                                (call) =>
                                  call.path === `/v1/roles/${REVIEWER}` &&
                                  call.status === 200 &&
                                  call.sentAt > (registered?.answeredAt ?? Number.POSITIVE_INFINITY)
                              );
                            });
                            await session.host.switchTo(a);
                            await settle();
                            const confirming = calls.slice(confirmingFrom);
                            expect(
                              confirming.filter((call) => call.path === "/v1/roles/set")
                            ).toEqual([]);
                            expect(registrationsCarrying(confirming, a, ROLE_TOPIC)).toEqual([]);
                            expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                            expect(regained).toEqual([{ role: REVIEWER, reason: "reregistered" }]);

                            cleanupFailing = false;
                            const cleanFrom = calls.length;
                            await session.host.switchTo(a);
                            const cleaned = calls.slice(cleanFrom);
                            const removed = unsubscribesOf(cleaned, a, REVIEWS).find(
                              (call) => call.status === 200
                            );
                            const replacement = registrationsCarrying(cleaned, a, ROLE_TOPIC)[0];
                            expect(removed).toBeDefined();
                            expect(replacement?.status).toBe(200);
                            expect(removed?.answeredAt).toBeLessThan(replacement?.sentAt ?? 0);
                            expect(cleaned.filter((call) => call.path === "/v1/roles/set")).toEqual(
                              []
                            );
                            expect({
                              rowV: session.row(a).includes(REVIEWS),
                              liveT: (await session.followed()).includes(ROLE_TOPIC),
                              frameT: await session.frame(ROLE_TOPIC, `${a}-cleanup-finished`),
                            }).toEqual({ rowV: false, liveT: true, frameT: 1 });
                            const quietFrom = calls.length;
                            const quietEnd = session.host.timeline.now + SESSION_HEARTBEAT_MS;
                            await session.host.run(() => quietEnd);
                            await waitFor("the next healthy heartbeat's holder read", () => {
                              const quiet = calls.slice(quietFrom);
                              const registered = subscribesOf(quiet, a).find(
                                (call) => call.status === 200
                              );
                              return quiet.some(
                                (call) =>
                                  call.path === `/v1/roles/${REVIEWER}` &&
                                  call.status === 200 &&
                                  call.sentAt > (registered?.answeredAt ?? Number.POSITIVE_INFINITY)
                              );
                            });
                            await session.host.switchTo(a);
                            await settle();
                            expect(regained).toEqual([{ role: REVIEWER, reason: "reregistered" }]);
                          } finally {
                            acceptRegistrations?.();
                            gate.resolve();
                            globalThis.fetch = previous;
                            Object.defineProperty(manager, "getBranch", {
                              configurable: true,
                              value: branch,
                            });
                          }
                        }),
                      {
                        firstID: a,
                        sessionFile: `/tmp/${a}.jsonl`,
                        transcripts: true,
                        rows: true,
                        claims: "409self",
                        records: { [a]: [roleRecord(ROLE)] },
                        drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                      }
                    ),
                  { [ROLE]: [REVIEWS], [REVIEWER]: [ROLE_TOPIC] }
                );
              } finally {
                gate.resolve();
                creating.mockRestore();
                onEnvoyRoleRegained(async () => undefined);
              }
            })
          );

          test(
            "addressed decision propagation: D3 control: a hard refusal addressed to one owner keeps another owner's saved S proof",
            inRow(() =>
              withOpeningPair("addressed-decision-d3-other-owner", async (session, a, b) => {
                const other = `${a}_other`;
                const previous = rowFetch();
                globalThis.fetch = standInFetch(async (input, init) => {
                  const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                  if (
                    new URL(input.toString()).pathname === "/v1/roles/set" &&
                    request.session_id === a &&
                    request.role === REVIEWER &&
                    request.soft !== true
                  ) {
                    return Response.json(
                      {
                        error: `role ${REVIEWER} is held by ${other}`,
                        role: REVIEWER,
                        holder: other,
                      },
                      { status: 409 }
                    );
                  }
                  return previous(input, init);
                });
                try {
                  await withTopicWire(session, async (calls) => {
                    session.answerReads(a, "row");
                    session.answerHolders("unknown");
                    await session.host.switchTo(a, "resume");
                    expect(session.host.context.sessionManager.getSessionId()).toBe(a);
                    expect((await session.followed()).includes(REVIEWS)).toBe(false);
                    const refusalFrom = calls.length;
                    const refused = await session.tool("envoy_role_set", { role: REVIEWER }).then(
                      (answer) => ({ error: answer.isError === true }),
                      () => ({ error: true })
                    );
                    expect(refused).toEqual({ error: true });
                    expect(
                      calls.slice(refusalFrom).filter((call) => call.path === "/v1/roles/set")
                    ).toEqual([
                      expect.objectContaining({
                        status: 409,
                        body: expect.objectContaining({ session_id: a, role: REVIEWER }),
                        answer: expect.objectContaining({ holder: other }),
                      }),
                    ]);
                    expect((await session.followed()).includes(REVIEWS)).toBe(false);
                    session.answerReads(b, [agent(b), REVIEWS]);
                    session.answerHolders("unknown");
                    const from = session.received.length;
                    const callFrom = calls.length;
                    const first = session.hold(agent(b));
                    const returning = session.host.switchTo(b, "resume");
                    try {
                      await until(
                        "the other owner's complete-row return before any role claim",
                        rowProbe(() => first.at() >= 0)
                      );
                      const returned = calls.slice(callFrom);
                      expect(
                        returned.find(
                          (call) => call.path === `/v1/interests/${b}` && call.status === 200
                        )?.answer
                      ).toMatchObject({ session_id: b, topics: [agent(b), REVIEWS] });
                      expect(
                        returned.some(
                          (call) => call.path === `/v1/roles/${REVIEWER}` && call.status === 503
                        )
                      ).toBe(true);
                      expect(returned.some((call) => call.path === "/v1/roles/set")).toBe(false);
                      expect({
                        firstV: registrationsOf(session, b, from)[0]?.includes(REVIEWS),
                        liveV: (await session.followed()).includes(REVIEWS),
                      }).toEqual({ firstV: true, liveV: true });
                    } finally {
                      first.release();
                      await returning;
                    }
                    expect(await session.frame(REVIEWS, `${b}-other-owner-proof`)).toBe(1);
                  });
                } finally {
                  globalThis.fetch = previous;
                }
              })
            )
          );

          test(
            "addressed decision propagation: D5 control: a continuing fork hold keeps an independently owned T on unsubscribe",
            inRow(() => {
              const query = "addressed-decision-d5-continuing";
              const a = `ses_${query.replaceAll("-", "_")}`;
              const b = `${a}_b`;
              const roleLane = `notifications.role.${ROLE}`;
              return withRoleTopic(() =>
                withToolTopics(
                  query,
                  (session) =>
                    withTopicWire(session, async (calls) => {
                      const grantFrom = calls.length;
                      const grant = await parkClaim(session, ROLE);
                      grant.release();
                      const granted = await grant.claiming;
                      expect(granted.isError).not.toBe(true);
                      expect(granted.details.following).toEqual([ROLE_TOPIC]);
                      expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                        body: { session_id: a, role: ROLE },
                      });
                      session.answerHolders("unknown");
                      const forkFrom = calls.length;
                      await session.host.switchTo(b);
                      const forked = calls.slice(forkFrom);
                      expect(forked.filter((call) => call.path === "/v1/roles/set")).toEqual([
                        expect.objectContaining({
                          status: 409,
                          body: expect.objectContaining({
                            session_id: b,
                            role: ROLE,
                            soft: true,
                            previous_session_id: a,
                          }),
                          answer: expect.objectContaining({ role: ROLE, holder: b }),
                        }),
                      ]);
                      expect(grantsOf(forked)).toEqual([]);
                      expect(unsubscribesOf(forked, a, roleLane)).toEqual([]);
                      expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                      const independent = await session.tool("envoy_subscribe", {
                        topics: [ROLE_TOPIC],
                      });
                      expect(independent.details.already).toEqual([ROLE_TOPIC]);
                      expect(independent.details.registrationError).toBeUndefined();
                      expect(recordedTopics(session)).toContain(ROLE_TOPIC);
                      const unsubscribeFrom = calls.length;
                      const answer = await session.tool("envoy_unsubscribe", {
                        topics: [ROLE_TOPIC],
                      });
                      expect({
                        removed: answer.details.removed,
                        kept: answer.details.kept,
                        registrationError: answer.details.registrationError,
                      }).toEqual({ removed: [], kept: [ROLE_TOPIC], registrationError: undefined });
                      expect({
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        removedAtListener: unsubscribesOf(
                          calls.slice(unsubscribeFrom),
                          b,
                          ROLE_TOPIC
                        ).some((call) => call.status === 200),
                        frameT: await session.frame(ROLE_TOPIC, `${b}-continuing`),
                      }).toEqual({ liveT: true, ownT: false, removedAtListener: false, frameT: 1 });
                    }),
                  {
                    firstID: a,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                  }
                )
              );
            })
          );

          for (const row of [
            { name: "current-owner S grant", event: "grant", admitted: true },
            { name: "failed S control", event: "failed", admitted: false },
            { name: "another owner S control", event: "other-owner", admitted: false },
            { name: "canonical alias of R control", event: "alias", admitted: true },
          ] as const) {
            test(
              `addressed decision propagation: D7 an explicit S grant retires the same owner R replay refusal: ${row.name}`,
              inRow(() => {
                const query = `addressed-decision-d7-${row.event}`;
                const a = `ses_${query.replaceAll("-", "_")}`;
                const b = `${a}_b`;
                const c = `${a}_c`;
                let failS = false;
                return withAuthorityWire(
                  query,
                  {
                    records: { [a]: [roleRecord(ROLE)] },
                    topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] },
                    answer: (_session, path, request) =>
                      failS && path === "/v1/roles/set" && request.session_id === a
                        ? Response.json({ error: "listener overloaded" }, { status: 503 })
                        : undefined,
                  },
                  async (session, calls) => {
                    session.answerReads(a, "unknown");
                    const firstFrom = calls.length;
                    await session.host.switchTo(a, "resume");
                    expect(
                      registrationsCarrying(calls.slice(firstFrom), a, ROLE_TOPIC)[0]?.status
                    ).toBe(200);
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                    const removalFrom = calls.length;
                    session.removal(ROLE_TOPIC, new Date());
                    await waitFor("A's accepted fresh unheld replay removal", () =>
                      natsState.published.some(
                        (message) =>
                          message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                          new TextDecoder().decode(message.data) === "done"
                      )
                    );
                    await settle();
                    expect(
                      unsubscribesOf(calls.slice(removalFrom), a, ROLE_TOPIC).map(
                        (call) => call.status
                      )
                    ).toContain(200);
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                    session.answerReads(a, [agent(a)]);
                    session.answerHolders("unknown");
                    const withdrawnFrom = calls.length;
                    await session.host.switchTo(a);
                    const withdrawn = calls.slice(withdrawnFrom);
                    expect(
                      withdrawn.find((call) => call.path === `/v1/interests/${a}`)
                    ).toMatchObject({ status: 200, answer: { session_id: a, topics: [agent(a)] } });
                    const unknownHolder = withdrawn.filter(
                      (call) => call.path === `/v1/roles/${ROLE}`
                    );
                    expect(unknownHolder.length).toBeGreaterThan(0);
                    expect(unknownHolder.every((call) => call.status === 503)).toBe(true);
                    expect(grantsOf(withdrawn)).toEqual([]);
                    expect(registrationsCarrying(withdrawn, a, ROLE_TOPIC)).toEqual([]);

                    const eventFrom = calls.length;
                    if (row.event === "grant" || row.event === "alias") {
                      const role = row.event === "grant" ? REVIEWER : `_.${ROLE}`;
                      const grant = await parkClaim(session, role);
                      grant.release();
                      const granted = await grant.claiming;
                      expect(granted.isError).not.toBe(true);
                      expect(grantsOf(calls.slice(eventFrom))[0]).toMatchObject({
                        body: { session_id: a, role },
                      });
                      expect(granted.details.following).toEqual([
                        row.event === "grant" ? REVIEWS : ROLE_TOPIC,
                      ]);
                      if (row.event === "alias") {
                        expect(
                          calls
                            .slice(eventFrom)
                            .filter(
                              (call) =>
                                call.path === "/v1/interests/unsubscribe" &&
                                topicsOf(call).some(
                                  (topic) =>
                                    typeof topic === "string" &&
                                    topic.startsWith("notifications.role.")
                                )
                            )
                        ).toEqual([]);
                        expect(await session.frame(ROLE_TOPIC, `${a}-alias-grant`)).toBe(1);
                      }
                    } else if (row.event === "failed") {
                      failS = true;
                      try {
                        const failed = await session
                          .tool("envoy_role_set", { role: REVIEWER })
                          .then(
                            (answer) => ({ error: answer.isError === true }),
                            () => ({ error: true })
                          );
                        expect(failed).toEqual({ error: true });
                      } finally {
                        failS = false;
                      }
                      const attempts = calls
                        .slice(eventFrom)
                        .filter((call) => call.path === "/v1/roles/set");
                      expect(attempts.length).toBeGreaterThan(0);
                      expect(attempts.every((call) => call.status === 503)).toBe(true);
                      expect((await session.followed()).includes(REVIEWS)).toBe(false);
                    } else {
                      await session.host.switchTo(b, "new");
                      const grant = await parkClaim(session, REVIEWER);
                      grant.release();
                      expect((await grant.claiming).isError).not.toBe(true);
                      expect(grantsOf(calls.slice(eventFrom))[0]).toMatchObject({
                        body: { session_id: b, role: REVIEWER },
                      });
                    }
                    if (row.event !== "other-owner") {
                      const backFrom = calls.length;
                      await session.host.treeTo([
                        ...session.host.context.sessionManager.getEntries(),
                        roleRecord(ROLE),
                      ]);
                      expect(grantsOf(calls.slice(backFrom))).toEqual([]);
                      await session.host.switchTo(c, "new");
                    }

                    session.answerReads(a, [agent(a)]);
                    session.answerHolders({});
                    const reopenFrom = calls.length;
                    await session.host.switchTo(a, "resume");
                    const reopened = calls.slice(reopenFrom);
                    expect(
                      reopened.find((call) => call.path === `/v1/interests/${a}`)
                    ).toMatchObject({ status: 200, answer: { session_id: a, topics: [agent(a)] } });
                    const named = reopened.find((call) => call.path === `/v1/roles/${ROLE}`);
                    expect(named?.status).toBe(404);
                    const firstRegister = subscribesOf(reopened, a)[0];
                    expect(firstRegister?.status).toBe(200);
                    expect(named?.answeredAt).toBeLessThan(firstRegister?.sentAt ?? 0);
                    expect(grantsOf(reopened)).toEqual([]);
                    expect({
                      firstT: topicsOf(firstRegister).includes(ROLE_TOPIC),
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                    }).toEqual({ firstT: row.admitted, liveT: row.admitted });
                    expect(await session.frame(ROLE_TOPIC, `${a}-fresh-R`)).toBe(
                      row.admitted ? 1 : 0
                    );
                  }
                );
              })
            );
          }

          test(
            "addressed decision propagation: D7 control: an unconfirmed S adoption keeps the same owner R replay refusal",
            inRow(() =>
              withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, () =>
                withRefusedMainRegistration((registration) => {
                  const query = "addressed-decision-d7-adoption";
                  const a = `ses_${query.replaceAll("-", "_")}`;
                  const reviewerLane = `notifications.role.${REVIEWER}`;
                  return withAuthorityWire(
                    query,
                    {
                      records: { [a]: [roleRecord(ROLE)] },
                      topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] },
                    },
                    async (session, calls) => {
                      session.answerReads(a, "unknown");
                      const firstFrom = calls.length;
                      await session.host.switchTo(a, "resume");
                      expect(
                        registrationsCarrying(calls.slice(firstFrom), a, ROLE_TOPIC)[0]?.status
                      ).toBe(200);
                      const removalFrom = calls.length;
                      session.removal(ROLE_TOPIC, new Date());
                      await waitFor("A's accepted fresh unheld replay removal", () =>
                        natsState.published.some(
                          (message) =>
                            message.subject.startsWith(`_INBOX.removal.${query}.`) &&
                            new TextDecoder().decode(message.data) === "done"
                        )
                      );
                      await settle();
                      expect(
                        unsubscribesOf(calls.slice(removalFrom), a, ROLE_TOPIC).map(
                          (call) => call.status
                        )
                      ).toContain(200);
                      session.answerReads(a, [agent(a)]);
                      session.answerHolders("unknown");
                      const withdrawnFrom = calls.length;
                      await session.host.switchTo(a);
                      const withdrawn = calls.slice(withdrawnFrom);
                      expect(
                        withdrawn.find((call) => call.path === `/v1/interests/${a}`)
                      ).toMatchObject({
                        status: 200,
                        answer: { session_id: a, topics: [agent(a)] },
                      });
                      expect(registrationsCarrying(withdrawn, a, ROLE_TOPIC)).toEqual([]);

                      const lateFrom = calls.length;
                      const lateClaims = (): TopicWireCall[] =>
                        calls.slice(lateFrom).filter((call) => call.path === "/v1/roles/set");
                      await onPassClock(async (clock) => {
                        const claim = session.holdClaim();
                        const claiming = session.tool("envoy_role_set", { role: REVIEWER });
                        try {
                          await clock.hold("the S claim before its deadline", claim.arrived);
                          const abandoned = claiming.then(
                            (answer) => ({ error: answer.isError === true }),
                            () => ({ error: true })
                          );
                          expect(
                            await clock.stepping("the expired S tool claim", abandoned, 1_100)
                          ).toEqual({ error: true });
                          expect(lateClaims()[0]?.status).toBeUndefined();
                          claim.release();
                          await clock.hold("the expired S claim's actual late 200", () =>
                            lateClaims().some((call) => call.status === 200)
                          );
                          expect(lateClaims()[0]).toMatchObject({
                            status: 200,
                            body: { session_id: a, role: REVIEWER },
                          });
                          await clock.run(
                            "the late S claim's public no-current-hold check",
                            expect(
                              subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER)
                            ).rejects.toBeInstanceOf(RoleNotHeldError)
                          );
                        } finally {
                          claim.release();
                          await claiming.catch(() => undefined);
                        }
                      });

                      const adoptFrom = calls.length;
                      registration.fail(true);
                      try {
                        await session.host.treeTo([
                          ...session.host.context.sessionManager.getEntries(),
                          roleRecord(REVIEWER),
                        ]);
                      } finally {
                        registration.fail(false);
                      }
                      const adopted = calls.slice(adoptFrom);
                      expect(registration.refusals()).toBeGreaterThan(0);
                      expect(
                        adopted.filter((call) => call.path === "/v1/interests/subscribe")
                      ).toEqual([]);
                      expect(adopted.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                      expect(unsubscribesOf(adopted, a, reviewerLane)).toEqual([]);

                      session.answerReads(a, [agent(a)]);
                      session.answerHolders({});
                      const backFrom = calls.length;
                      await session.host.treeTo([
                        ...session.host.context.sessionManager.getEntries(),
                        roleRecord(ROLE),
                      ]);
                      const back = calls.slice(backFrom);
                      expect(
                        unsubscribesOf(back, a, reviewerLane).some((call) => call.status === 200)
                      ).toBe(true);
                      const named = back.find((call) => call.path === `/v1/roles/${ROLE}`);
                      expect(named?.status).toBe(404);
                      const firstRegister = subscribesOf(back, a)[0];
                      expect(firstRegister?.status).toBe(200);
                      expect(named?.answeredAt).toBeLessThan(firstRegister?.sentAt ?? 0);
                      expect(grantsOf(back)).toEqual([]);
                      expect({
                        firstT: topicsOf(firstRegister).includes(ROLE_TOPIC),
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                      }).toEqual({ firstT: false, liveT: false });
                      expect(await session.frame(ROLE_TOPIC, `${a}-adoption-masked`)).toBe(0);
                    }
                  );
                })
              )
            )
          );

          for (const row of [
            {
              name: "a live confirmed hold keeps T under unknown row and holder reads",
              branch: "no-opening",
              read: "unknown",
              grant: true,
              kept: true,
              flip: false,
              topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [ROLE_TOPIC] },
            },
            {
              name: "a live confirmed hold keeps T under a known row without T",
              branch: "no-opening",
              read: "known",
              grant: true,
              kept: true,
              flip: false,
              topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [ROLE_TOPIC] },
            },
            {
              name: "removal control: T that no live hold covers is unregistered",
              branch: "no-opening",
              read: "unknown",
              grant: false,
              kept: false,
              flip: false,
              topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] },
            },
            {
              name: "removal control: a withheld confirmed hold whose target excludes T leaves T unregistered",
              branch: "opening",
              read: "unknown",
              grant: true,
              kept: false,
              flip: false,
              topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] },
            },
            {
              name: "removal control: a withheld confirmed hold whose target excludes T leaves T unregistered while the read's transcript names another role",
              branch: "no-opening",
              read: "known",
              grant: true,
              kept: false,
              flip: true,
              topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] },
            },
          ] as const) {
            test(
              `addressed decision propagation: R1 ${row.branch} recovery cleanup: ${row.name}`,
              inRow(async () => {
                const query = `addressed-decision-r1-${row.read}-${row.grant}-${row.kept}${row.flip ? "-flip" : ""}`;
                const a = `ses_${query.replaceAll("-", "_")}`;
                const lane = `notifications.role.${REVIEWER}`;
                const gate = Promise.withResolvers<void>();
                const ready = Promise.withResolvers<void>();
                const ended = Promise.withResolvers<void>();
                let armed = false;
                const realLane = registrationLanes.registrationLane;
                const creating = spyOn(registrationLanes, "registrationLane").mockImplementation(
                  (options) =>
                    realLane({
                      ...options,
                      register: async (sent) => {
                        if (!armed) return options.register(sent);
                        armed = false;
                        ready.resolve();
                        await gate.promise;
                        try {
                          return await options.register(sent);
                        } finally {
                          ended.resolve();
                        }
                      },
                    })
                );
                try {
                  await withRoleTopic(
                    () =>
                      withToolTopics(
                        query,
                        (session) =>
                          withTopicWire(session, async (calls) => {
                            expect(session.row(a)).toContain(ROLE_TOPIC);
                            expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                            expect(recordedTopics(session)).not.toContain(ROLE_TOPIC);
                            expect(await session.frame(ROLE_TOPIC, `${a}-initial`)).toBe(1);
                            const manager = session.host.context.sessionManager;
                            const branch = manager.getBranch;
                            let changed = false;
                            let flipped = false;
                            Object.defineProperty(manager, "getBranch", {
                              configurable: true,
                              value: () =>
                                flipped
                                  ? [roleRecord(ROLE)]
                                  : changed
                                    ? [roleRecord(REVIEWER)]
                                    : (branch?.call(manager) ?? []),
                            });
                            try {
                              armed = true;
                              pushNatsStatus("reconnect");
                              await ready.promise;
                              changed = true;
                              gate.resolve();
                              await ended.promise;
                              expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                              expect(session.row(a)).toContain(ROLE_TOPIC);
                              if (row.grant) {
                                const grantFrom = calls.length;
                                const grant = await parkClaim(session, REVIEWER);
                                grant.release();
                                const granted = await grant.claiming;
                                expect(granted.isError).not.toBe(true);
                                expect(granted.details.following).toEqual(
                                  row.kept ? [ROLE_TOPIC] : undefined
                                );
                                expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                                  body: { session_id: a, role: REVIEWER },
                                  answer: { session_id: a, topics: [lane] },
                                });
                                expect({
                                  liveT: (await session.followed()).includes(ROLE_TOPIC),
                                  rowT: session.row(a).includes(ROLE_TOPIC),
                                  frameT: await session.frame(ROLE_TOPIC, `${a}-confirmed`),
                                }).toEqual({
                                  liveT: row.kept,
                                  rowT: true,
                                  frameT: row.kept ? 1 : 0,
                                });
                              }
                              session.answerReads(a, row.read === "known" ? [agent(a)] : "unknown");
                              session.answerHolders("unknown");
                              const recoverFrom = calls.length;
                              if (row.flip) {
                                const previous = rowFetch();
                                globalThis.fetch = standInFetch(async (input, init) => {
                                  if (new URL(input.toString()).pathname === `/v1/roles/${ROLE}`)
                                    flipped = false;
                                  return previous(input, init);
                                });
                                flipped = true;
                                try {
                                  await session.host.switchTo(a);
                                } finally {
                                  flipped = false;
                                  globalThis.fetch = previous;
                                }
                              } else {
                                await session.host.switchTo(a);
                              }
                              await settle();
                              const recovered = calls.slice(recoverFrom);
                              const rowReads = recovered.filter(
                                (call) => call.path === `/v1/interests/${a}`
                              );
                              expect(rowReads[0]?.status).toBe(row.read === "known" ? 200 : 503);
                              if (row.read === "known") {
                                expect(rowReads[0]?.answer).toMatchObject({ topics: [agent(a)] });
                              }
                              const holderReads = recovered.filter(
                                (call) => call.path === `/v1/roles/${row.flip ? ROLE : REVIEWER}`
                              );
                              expect(holderReads[0]?.status).toBe(503);
                              const sentT = unsubscribesOf(recovered, a, ROLE_TOPIC).length > 0;
                              const sentLane = unsubscribesOf(recovered, a, lane).length > 0;
                              const liveT = (await session.followed()).includes(ROLE_TOPIC);
                              const rowT = session.row(a).includes(ROLE_TOPIC);
                              const frameT = await session.frame(ROLE_TOPIC, `${a}-recovered`);
                              const from = session.received.length;
                              await session.reconnect();
                              const carriedT = registrationsOf(session, a, from).some((topics) =>
                                topics.includes(ROLE_TOPIC)
                              );
                              expect({ sentT, sentLane, liveT, rowT, frameT, carriedT }).toEqual({
                                sentT: !row.kept,
                                sentLane: false,
                                liveT: row.kept,
                                rowT: row.kept,
                                frameT: row.kept ? 1 : 0,
                                carriedT: row.kept,
                              });
                              if (row.grant) {
                                await subscribeLegionNotice(
                                  a,
                                  NOTICE,
                                  session.host.context,
                                  REVIEWER
                                );
                              } else {
                                await expect(
                                  subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER)
                                ).rejects.toBeInstanceOf(RoleNotHeldError);
                              }
                            } finally {
                              gate.resolve();
                              Object.defineProperty(manager, "getBranch", {
                                configurable: true,
                                value: branch,
                              });
                            }
                          }),
                        {
                          firstID: a,
                          sessionFile: `/tmp/${a}.jsonl`,
                          transcripts: true,
                          rows: true,
                          claims: "409self",
                          records: { [a]: [roleRecord(ROLE)] },
                          drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                        }
                      ),
                    row.topics
                  );
                } finally {
                  gate.resolve();
                  creating.mockRestore();
                }
              })
            );
          }

          test(
            "a role subject a project 403 took before the claim holds the claim until the settlement's row read removes it",
            inRow(() => {
              const query = "refused-before-claim";
              const a = `ses_${query.replaceAll("-", "_")}`;
              return withRoleTopic(
                () =>
                  withToolTopics(
                    query,
                    (session) =>
                      withTopicWire(session, async (calls) => {
                        expect(grantsOf(calls)).toEqual([]);
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                        expect(session.row(a)).toContain(ROLE_TOPIC);
                        const refused = session.hold(ROLE_TOPIC, () =>
                          Response.json(projectRefusal([ROLE_TOPIC], "topic_not_in_project"), {
                            status: 403,
                          })
                        );
                        refused.release();
                        await session.reconnect();
                        await settle();
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);
                        expect(session.row(a)).toContain(ROLE_TOPIC);
                        const claimFrom = calls.length;
                        await session.host.treeTo([
                          ...session.host.context.sessionManager.getEntries(),
                          roleRecord(REVIEWER),
                        ]);
                        await settle();
                        expect(grantsOf(calls.slice(claimFrom))[0]).toMatchObject({
                          body: { session_id: a, role: REVIEWER },
                        });
                        await moveAndBeat(session, a);
                        const sinceClaim = calls.slice(claimFrom);
                        const removedT = sinceClaim.findIndex(
                          (call) => unsubscribesOf([call], a, ROLE_TOPIC).length > 0
                        );
                        const carriedV = sinceClaim.findIndex(
                          (call) => registrationsCarrying([call], a, REVIEWS).length > 0
                        );
                        expect({
                          rowT: session.row(a).includes(ROLE_TOPIC),
                          liveT: (await session.followed()).includes(ROLE_TOPIC),
                          liveV: (await session.followed()).includes(REVIEWS),
                          removedBeforeV: removedT >= 0 && carriedV > removedT,
                        }).toEqual({ rowT: false, liveT: false, liveV: true, removedBeforeV: true });
                        await subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER);
                      }),
                    {
                      firstID: a,
                      transcripts: true,
                      rows: true,
                      claims: "grant",
                      records: { [a]: [roleRecord(ROLE)] },
                      drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                      start: async (host) => {
                        const previous = rowFetch();
                        globalThis.fetch = standInFetch(async (input, init) =>
                          new URL(input.toString()).pathname === "/v1/roles/set"
                            ? Response.json({ error: "listener overloaded" }, { status: 503 })
                            : previous(input, init)
                        );
                        try {
                          await host.start();
                        } finally {
                          globalThis.fetch = previous;
                        }
                      },
                    }
                  ),
                { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
              );
            })
          );

          test(
            "a settlement's row read leaves a role subject whose removal is still in flight to that removal and sends no second one",
            inRow(() => {
              const query = "settle-removal-in-flight";
              const a = `ses_${query.replaceAll("-", "_")}`;
              const b = `${a}_b`;
              return withRoleTopic(
                () =>
                  withToolTopics(
                    query,
                    (session) =>
                      withTopicWire(session, async (calls) => {
                        expect(session.row(a)).toContain(ROLE_TOPIC);
                        expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                        const previous = rowFetch();
                        const reached = Promise.withResolvers<void>();
                        const release = Promise.withResolvers<void>();
                        let paused = false;
                        globalThis.fetch = standInFetch(async (input, init) => {
                          const request =
                            typeof init?.body === "string" ? JSON.parse(init.body) : {};
                          if (
                            !paused &&
                            new URL(input.toString()).pathname === "/v1/interests/unsubscribe" &&
                            request.session_id === a &&
                            Array.isArray(request.topics) &&
                            request.topics.includes(ROLE_TOPIC)
                          ) {
                            paused = true;
                            reached.resolve();
                            await release.promise;
                          }
                          return previous(input, init);
                        });
                        try {
                          const from = calls.length;
                          await session.tool("envoy_role_set", { role: REVIEWER });
                          await settled("the closing removal of the role moved off", reached.promise);
                          expect(session.row(a)).toContain(ROLE_TOPIC);
                          session.answerReads(a, "row");
                          session.answerHolders({ [REVIEWER]: a });
                          await session.host.switchTo(b, "new");
                          const back = session.host.switchTo(a, "resume");
                          await settle();
                          release.resolve();
                          await back;
                          await settle();
                          expect({
                            rowT: session.row(a).includes(ROLE_TOPIC),
                            removals: unsubscribesOf(calls.slice(from), a, ROLE_TOPIC).length,
                          }).toEqual({ rowT: false, removals: 1 });
                        } finally {
                          release.resolve();
                          globalThis.fetch = previous;
                        }
                      }),
                    {
                      firstID: a,
                      transcripts: true,
                      rows: true,
                      claims: "grant",
                      records: { [a]: [roleRecord(ROLE)] },
                      drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                    }
                  ),
                { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
              );
            })
          );

          test(
            "addressed decision propagation: M5 a return voids its earlier visit's witness",
            inRow(() => {
              const query = "addressed-decision-m5";
              const a = `ses_${query.replaceAll("-", "_")}`;
              const b = `${a}_b`;
              return withRoleTopic(() =>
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
                      expect({
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                        ownT: recordedTopics(session).includes(ROLE_TOPIC),
                        rowT: session.row(a).includes(ROLE_TOPIC),
                      }).toEqual({ liveT: true, ownT: false, rowT: true });
                      const firstB = Promise.withResolvers<void>();
                      const secondA = Promise.withResolvers<void>();
                      const secondB = Promise.withResolvers<void>();
                      const pending: Promise<unknown>[] = [];
                      try {
                        session.answerReads(b, "row", firstB.promise);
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
                        session.answerReads(a, "row", secondA.promise);
                        pending.push(session.host.switchTo(a, "resume"));
                        await until(
                          "A's return to close B's relay before B answers",
                          rowProbe(
                            () => natsState.controls.get(deliverSubject(b))?.active() !== true
                          )
                        );
                        firstB.resolve();
                        await until(
                          "A's second open relay and unanswered interest read",
                          rowProbe(
                            () =>
                              natsState.controls.get(deliverSubject(a))?.active() === true &&
                              calls.some(
                                (call) =>
                                  call.path === `/v1/interests/${a}` && call.status === undefined
                              )
                          )
                        );
                        session.answerReads(b, "row", secondB.promise);
                        pending.push(session.host.switchTo(b, "resume"));
                        await until(
                          "B's return to close A's relay before A answers",
                          rowProbe(
                            () => natsState.controls.get(deliverSubject(a))?.active() !== true
                          )
                        );
                        session.host.moveTo(a);
                        const cancelled = await session.tool("envoy_unsubscribe", {
                          topics: [ROLE_TOPIC],
                        });
                        expect({
                          removed: cancelled.details.removed,
                          kept: cancelled.details.kept,
                          registrationError: cancelled.details.registrationError,
                        }).toEqual({ removed: [], kept: undefined, registrationError: undefined });
                      } finally {
                        firstB.resolve();
                        secondA.resolve();
                        secondB.resolve();
                        await Promise.allSettled(pending);
                      }
                    }),
                  {
                    firstID: a,
                    transcripts: true,
                    rows: true,
                    claims: "409self",
                    records: { [a]: [roleRecord(ROLE)] },
                    drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                  }
                )
              );
            })
          );

          test(
            "addressed decision propagation: M9 a self holder read alone re-admits saved T",
            inRow(() =>
              withOpeningPair("addressed-decision-m9", async (session, a, b) => {
                const previous = rowFetch();
                let unanswered = true;
                globalThis.fetch = standInFetch(async (input, init) => {
                  const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                  if (
                    unanswered &&
                    new URL(input.toString()).pathname === "/v1/roles/set" &&
                    request.session_id === a &&
                    request.role === ROLE
                  ) {
                    return Response.json({ error: "listener overloaded" }, { status: 503 });
                  }
                  return previous(input, init);
                });
                try {
                  await withTopicWire(session, async (calls) => {
                    session.answerReads(a, "unknown");
                    session.answerHolders({ [ROLE]: `${a}_other`, [REVIEWER]: b });
                    const decisionFrom = calls.length;
                    await session.host.switchTo(a, "resume");
                    const decision = calls.slice(decisionFrom);
                    expect(
                      decision.find(
                        (call) => call.path === `/v1/roles/${ROLE}` && call.status === 200
                      )?.answer
                    ).toMatchObject({ role: ROLE, holder: `${a}_other` });
                    expect(registrationsCarrying(decision, a, ROLE_TOPIC)).toEqual([]);
                    const claims = decision.filter(
                      (call) => call.path === "/v1/roles/set" && call.body.session_id === a
                    );
                    expect(claims.length).toBeGreaterThan(0);
                    expect(claims.every((call) => call.status === 503)).toBe(true);

                    session.answerHolders({ [ROLE]: a, [REVIEWER]: b });
                    const acceptAgain = session.answerAll(agent(a), "unavailable");
                    const selfFrom = calls.length;
                    try {
                      await session.host.switchTo(a);
                    } finally {
                      acceptAgain();
                    }
                    const selfPass = calls.slice(selfFrom);
                    expect(
                      selfPass.find(
                        (call) => call.path === `/v1/roles/${ROLE}` && call.status === 200
                      )?.answer
                    ).toMatchObject({ role: ROLE, holder: a });
                    const refused = subscribesOf(selfPass, a);
                    expect(refused.length).toBeGreaterThan(0);
                    expect(refused.every((call) => call.status === 503)).toBe(true);
                    expect(selfPass.filter((call) => call.path === "/v1/roles/set")).toEqual([]);

                    unanswered = false;
                    await session.host.switchTo(b, "resume");
                    session.answerReads(a, [agent(a), ROLE_TOPIC, OWN]);
                    session.answerHolders("unknown");
                    const from = session.received.length;
                    const callFrom = calls.length;
                    const first = session.hold(agent(a));
                    const returning = session.host.switchTo(a, "resume");
                    try {
                      await until(
                        "the unknown-holder return before any accepted registration",
                        rowProbe(() => first.at() >= 0)
                      );
                      const returned = calls.slice(callFrom);
                      expect(
                        returned.find(
                          (call) => call.path === `/v1/interests/${a}` && call.status === 200
                        )?.answer
                      ).toMatchObject({ session_id: a, topics: [agent(a), ROLE_TOPIC, OWN] });
                      expect(
                        returned.some(
                          (call) => call.path === `/v1/roles/${ROLE}` && call.status === 503
                        )
                      ).toBe(true);
                      expect(returned.some((call) => call.path === "/v1/roles/set")).toBe(false);
                      expect({
                        firstT: registrationsOf(session, a, from)[0]?.includes(ROLE_TOPIC),
                        liveT: (await session.followed()).includes(ROLE_TOPIC),
                      }).toEqual({ firstT: true, liveT: true });
                    } finally {
                      first.release();
                      await returning;
                    }
                    expect(await session.frame(ROLE_TOPIC, `${a}-self-read`)).toBe(1);
                  });
                } finally {
                  globalThis.fetch = previous;
                }
              })
            )
          );

          test(
            "addressed decision propagation: D4 redo a later pass unregisters contradicted T",
            inRow(() => {
              const query = "addressed-decision-d4-redo";
              const a = `ses_${query.replaceAll("-", "_")}`;
              const other = `${a}_other`;
              return withAuthorityWire(
                query,
                {
                  records: { [a]: [roleRecord(ROLE)] },
                  topics: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] },
                },
                async (session, calls) => {
                  session.answerReads(a, "unknown");
                  await session.host.switchTo(a, "resume");
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    rowT: session.row(a).includes(ROLE_TOPIC),
                  }).toEqual({ liveT: true, rowT: true });
                  const previous = rowFetch();
                  const readGate = Promise.withResolvers<void>();
                  let arming = false;
                  let registered = false;
                  let parked = false;
                  globalThis.fetch = standInFetch(async (input, init) => {
                    const path = new URL(input.toString()).pathname;
                    const method = init?.method ?? "GET";
                    if (
                      arming &&
                      registered &&
                      !parked &&
                      path === `/v1/interests/${a}` &&
                      method === "GET"
                    ) {
                      parked = true;
                      await readGate.promise;
                      return previous(input, init);
                    }
                    const answer = await previous(input, init);
                    if (arming && path === "/v1/interests/subscribe") registered = true;
                    return answer;
                  });
                  const passFrom = calls.length;
                  let contradicting: Promise<unknown> | undefined;
                  try {
                    session.answerReads(a, "row");
                    session.answerHolders({ [ROLE]: other });
                    arming = true;
                    contradicting = session.host.switchTo(a);
                    await waitFor("the contradicted settlement's paused row read", () => parked);
                    arming = false;
                    const pass = calls.slice(passFrom);
                    const named = pass.find((call) => call.path === `/v1/roles/${ROLE}`);
                    expect(named).toMatchObject({
                      status: 200,
                      answer: { role: ROLE, holder: other },
                    });
                    expect(subscribesOf(pass, a)[0]?.status).toBe(200);
                    expect(registrationsCarrying(pass, a, ROLE_TOPIC)).toEqual([]);
                    expect((await session.followed()).includes(ROLE_TOPIC)).toBe(false);

                    const grantFrom = calls.length;
                    const grant = await parkClaim(session, REVIEWER);
                    grant.release();
                    const granted = await grant.claiming;
                    expect(granted.isError).not.toBe(true);
                    expect(granted.details.following).toEqual([REVIEWS]);
                    expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                      body: { session_id: a, role: REVIEWER },
                    });
                  } finally {
                    arming = false;
                    readGate.resolve();
                    await contradicting;
                    globalThis.fetch = previous;
                  }
                  expect(unsubscribesOf(calls.slice(passFrom), a, ROLE_TOPIC)).toEqual([]);
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    rowT: session.row(a).includes(ROLE_TOPIC),
                  }).toEqual({ liveT: false, rowT: true });

                  const laterFrom = calls.length;
                  await session.host.switchTo(a);
                  const later = calls.slice(laterFrom);
                  const rowRead = later.find((call) => call.path === `/v1/interests/${a}`);
                  expect(rowRead?.status).toBe(200);
                  expect(grantsOf(later)).toEqual([]);
                  const removedT = unsubscribesOf(later, a, ROLE_TOPIC).some(
                    (call) => call.status === 200
                  );
                  expect({
                    removedT,
                    rowT: session.row(a).includes(ROLE_TOPIC),
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    liveV: (await session.followed()).includes(REVIEWS),
                    frameT: await session.frame(ROLE_TOPIC, `${a}-redone`),
                    frameV: await session.frame(REVIEWS, `${a}-held-S`),
                  }).toEqual({
                    removedT: true,
                    rowT: false,
                    liveT: false,
                    liveV: true,
                    frameT: 0,
                    frameV: 1,
                  });
                }
              );
            })
          );

          test(
            "addressed decision propagation: H opening-branch recovery keeps a live confirmed hold's T while the transcript names another role",
            inRow(() => {
              const query = "addressed-decision-h-opening";
              const a = `ses_${query.replaceAll("-", "_")}`;
              const roleLane = `notifications.role.${ROLE}`;
              return withAuthorityWire(
                query,
                { records: { [a]: [roleRecord(ROLE)] } },
                async (session, calls) => {
                  session.answerReads(a, "unknown");
                  await session.host.switchTo(a, "resume");
                  expect({
                    liveT: (await session.followed()).includes(ROLE_TOPIC),
                    rowT: session.row(a).includes(ROLE_TOPIC),
                  }).toEqual({ liveT: true, rowT: true });
                  const grantFrom = calls.length;
                  const grant = await parkClaim(session, ROLE);
                  grant.release();
                  const granted = await grant.claiming;
                  expect(granted.isError).not.toBe(true);
                  expect(granted.details.following).toEqual([ROLE_TOPIC]);
                  expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                    body: { session_id: a, role: ROLE },
                    answer: { session_id: a, topics: [roleLane] },
                  });
                  expect(await session.frame(ROLE_TOPIC, `${a}-confirmed`)).toBe(1);

                  const manager = session.host.context.sessionManager;
                  const branch = manager.getBranch;
                  let changed = false;
                  Object.defineProperty(manager, "getBranch", {
                    configurable: true,
                    value: () =>
                      changed ? [roleRecord(QUEUED_ROLE)] : (branch?.call(manager) ?? []),
                  });
                  const readGate = Promise.withResolvers<void>();
                  session.answerReads(a, "row", readGate.promise);
                  session.answerHolders({});
                  const stepFrom = calls.length;
                  const from = session.received.length;
                  const first = session.hold(agent(a));
                  const stepping = session.host.switchTo(a);
                  try {
                    await waitFor("the pass's unanswered interest read", () =>
                      calls.some(
                        (call) => call.path === `/v1/interests/${a}` && call.status === undefined
                      )
                    );
                    changed = true;
                    readGate.resolve();
                    await waitFor("the pass's held registration", () => first.at() >= 0);
                    const step = calls.slice(stepFrom);
                    const named = step.find((call) => call.path === `/v1/roles/${QUEUED_ROLE}`);
                    expect(named?.status).toBe(404);
                    expect({
                      unsubscribedT: unsubscribesOf(step, a, ROLE_TOPIC).length > 0,
                      liveT: (await session.followed()).includes(ROLE_TOPIC),
                      rowT: session.row(a).includes(ROLE_TOPIC),
                      firstT: registrationsOf(session, a, from)[0]?.includes(ROLE_TOPIC),
                    }).toEqual({ unsubscribedT: false, liveT: true, rowT: true, firstT: true });
                  } finally {
                    changed = false;
                    readGate.resolve();
                    first.release();
                    await stepping;
                    Object.defineProperty(manager, "getBranch", {
                      configurable: true,
                      value: branch,
                    });
                  }
                  const stepped = calls.slice(stepFrom);
                  expect(unsubscribesOf(stepped, a, roleLane)).toEqual([]);
                  expect(stepped.filter((call) => call.path === "/v1/roles/set")).toEqual([]);
                  expect(await session.frame(ROLE_TOPIC, `${a}-kept`)).toBe(1);
                  await subscribeLegionNotice(a, NOTICE, session.host.context, ROLE);
                }
              );
            })
          );

          test(
            "addressed decision propagation: H closeSubjects recheck keeps a live confirmed hold's T while the transcript names another role",
            inRow(() => {
              const query = "addressed-decision-h-recheck";
              const a = `ses_${query.replaceAll("-", "_")}`;
              const b = `${a}_b`;
              const reviewerLane = `notifications.role.${REVIEWER}`;
              return withRoleTopic(
                () =>
                  withToolTopics(
                    query,
                    async (session) => {
                      const previous = rowFetch();
                      const gate = Promise.withResolvers<void>();
                      let parking = false;
                      let parked = false;
                      let answered = false;
                      globalThis.fetch = standInFetch(async (input, init) => {
                        const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
                        if (
                          parking &&
                          !parked &&
                          new URL(input.toString()).pathname === "/v1/interests/unsubscribe" &&
                          request.session_id === b &&
                          request.topics?.includes(ROLE_TOPIC)
                        ) {
                          parked = true;
                          await gate.promise;
                          const answer = await previous(input, init);
                          answered = true;
                          return answer;
                        }
                        return previous(input, init);
                      });
                      const manager = session.host.context.sessionManager;
                      const branch = manager.getBranch;
                      let changed = false;
                      Object.defineProperty(manager, "getBranch", {
                        configurable: true,
                        value: () =>
                          changed ? [roleRecord(QUEUED_ROLE)] : (branch?.call(manager) ?? []),
                      });
                      try {
                        await withTopicWire(session, async (calls) => {
                          const heldFrom = calls.length;
                          const held = await parkClaim(session, ROLE);
                          held.release();
                          expect((await held.claiming).isError).not.toBe(true);
                          expect(grantsOf(calls.slice(heldFrom))[0]).toMatchObject({
                            body: { session_id: b, role: ROLE },
                          });
                          expect(session.row(b)).toContain(ROLE_TOPIC);
                          parking = true;
                          const switching = session.host.switchTo(a, "new");
                          await waitFor("B's parked row cleanup of T", () => parked);
                          await switching;

                          const grantFrom = calls.length;
                          const grant = await parkClaim(session, ROLE);
                          grant.release();
                          const granted = await grant.claiming;
                          expect(granted.isError).not.toBe(true);
                          expect(granted.details.following).toEqual([ROLE_TOPIC]);
                          expect(grantsOf(calls.slice(grantFrom))[0]).toMatchObject({
                            body: { session_id: a, role: ROLE },
                          });
                          expect({
                            liveT: (await session.followed()).includes(ROLE_TOPIC),
                            rowT: session.row(a).includes(ROLE_TOPIC),
                            frameT: await session.frame(ROLE_TOPIC, `${a}-held`),
                          }).toEqual({ liveT: true, rowT: true, frameT: 1 });

                          changed = true;
                          const stepFrom = calls.length;
                          const move = await parkClaim(session, REVIEWER);
                          move.release();
                          const moved = await move.claiming;
                          expect(moved.isError).not.toBe(true);
                          expect(moved.details).toMatchObject({
                            role: REVIEWER,
                            released: ROLE,
                            following: [ROLE_TOPIC],
                          });
                          expect((await session.followed()).includes(ROLE_TOPIC)).toBe(true);
                          expect(unsubscribesOf(calls.slice(stepFrom), a, ROLE_TOPIC)).toEqual([]);
                          gate.resolve();
                          await waitFor("B's released row cleanup", () => answered);
                          await settle();
                          const stepped = calls.slice(stepFrom);
                          expect({
                            unsubscribedT: unsubscribesOf(stepped, a, ROLE_TOPIC).length > 0,
                            liveT: (await session.followed()).includes(ROLE_TOPIC),
                            rowT: session.row(a).includes(ROLE_TOPIC),
                            frameT: await session.frame(ROLE_TOPIC, `${a}-moved`),
                          }).toEqual({ unsubscribedT: false, liveT: true, rowT: true, frameT: 1 });
                          expect(unsubscribesOf(stepped, a, reviewerLane)).toEqual([]);
                          changed = false;
                          await subscribeLegionNotice(a, NOTICE, session.host.context, REVIEWER);
                        });
                      } finally {
                        gate.resolve();
                        globalThis.fetch = previous;
                        Object.defineProperty(manager, "getBranch", {
                          configurable: true,
                          value: branch,
                        });
                      }
                    },
                    {
                      firstID: b,
                      transcripts: true,
                      rows: true,
                      claims: "409self",
                      drop: (kind) => kind === CONSUMER_STATE_ENTRY,
                    }
                  ),
                { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [ROLE_TOPIC] }
              );
            })
          );
        });
      });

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
          inRow(async () => {
            const query = `switch-saved-identity-${row.label.replaceAll(" ", "-")}`;
            const id = `ses_${query.replaceAll("-", "_")}`;
            const next = `${id}_b`;
            const earlierBranch = [roleRecord(row.wanted)];
            const gate = Promise.withResolvers<void>();
            let pauseCapture = false;
            let paused = false;
            const restorables: { mockRestore(): void }[] = [];
            const realLane = registrationLanes.registrationLane;
            const creating =
              row.label === "different project"
                ? spyOn(registrationLanes, "registrationLane").mockImplementation((options) => {
                    const lane = realLane(options);
                    const register = lane.register;
                    restorables.push(
                      spyOn(lane, "register").mockImplementation((own) => {
                        if (!pauseCapture || own === undefined) return register(own);
                        pauseCapture = false;
                        return register({
                          ...own,
                          send: async (sent) => {
                            paused = true;
                            await gate.promise;
                            return own.send(sent);
                          },
                        });
                      })
                    );
                    return lane;
                  })
                : undefined;
            try {
              return await withRoleTopic(
                () =>
                  withToolTopics(
                    query,
                    async (session) => {
                      expect({
                        opened: (await session.followed()).includes(ROLE_TOPIC),
                        owned: session.remembered().includes(ROLE_TOPIC),
                      }).toEqual({ opened: true, owned: false });
                      if (row.label === "different project") {
                        expect(registrationsOf(session, id, 0)[0]).toContain(ROLE_TOPIC);
                        expect(
                          session.host.sent.find((call) => call.sessionID === id)?.accepted
                        ).toBe(true);
                        expect(session.row(id)).toContain(ROLE_TOPIC);
                        const sentFrom = session.host.sent.length;
                        const wireFrom = session.received.length;
                        await session.host.treeTo(earlierBranch);
                        expect(registrationsOf(session, id, wireFrom)).toEqual([]);
                        pauseCapture = true;
                        const retry = session.host.switchTo(id);
                        let acceptAgain: (() => void) | undefined;
                        try {
                          await until(
                            "the recovered alpha opening before payload capture",
                            rowProbe(() => paused)
                          );
                          expect({
                            liveT: (await session.followed()).includes(ROLE_TOPIC),
                            ownT: session.remembered().includes(ROLE_TOPIC),
                            wires: registrationsOf(session, id, wireFrom),
                          }).toEqual({ liveT: true, ownT: false, wires: [] });
                          acceptAgain = session.answerAll(agent(id), "unavailable");
                          gate.resolve();
                          await retry;
                          expect(registrationsOf(session, id, wireFrom)[0]).toContain(ROLE_TOPIC);
                          const sent = session.host.sent
                            .slice(sentFrom)
                            .filter((call) => call.sessionID === id);
                          expect(sent.some((call) => !call.accepted)).toBe(true);
                          expect(sent.some((call) => call.accepted)).toBe(false);
                        } finally {
                          gate.resolve();
                          await retry;
                          acceptAgain?.();
                        }
                      } else {
                        const acceptAgain = session.answerAll(agent(id), "unavailable");
                        await session.host.treeTo(earlierBranch);
                        acceptAgain();
                      }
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
            } finally {
              gate.resolve();
              creating?.mockRestore();
              for (const restore of restorables) restore.mockRestore();
            }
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
        "a subscribe after a move no session event announced whose registration fails, then a move back before any pass, leaves the topic followed only where it is recorded",
        inRow(() =>
          withToolTopics(
            "switch-moved-failed-back",
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              session.host.moveTo(`${id}_b`);
              const refused = session.hold(OWN, () =>
                Response.json({ error: "refused" }, { status: 400 })
              );
              refused.release();
              const subscribed = await session.tool("envoy_subscribe", { topics: [OWN] });
              session.host.moveTo(id);
              const endsAt = session.host.timeline.now + SESSION_HEARTBEAT_MS;
              await session.host.run(() => endsAt);
              const followed = (await session.followed()).includes(OWN);
              expect({
                failed: subscribed.details.registrationError !== undefined,
                followed,
                recorded: recordedTopics(session).includes(OWN),
              }).toEqual({ failed: true, followed, recorded: followed });
            },
            { transcripts: true, rows: true }
          )
        )
      );

      test(
        "a subscribe after a move no session event announced, accepted for one topic and refused for another, leaves the session moved back to and stays with the session it was credited to",
        inRow(() =>
          withToolTopics(
            "switch-moved-accepted-back",
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const next = `${id}_b`;
              session.host.moveTo(next);
              const refused = session.hold(LATER, () =>
                Response.json(projectRefusal([LATER], "topic_not_in_project"), { status: 403 })
              );
              refused.release();
              const subscribed = await session.tool("envoy_subscribe", { topics: [OWN, LATER] });
              session.host.moveTo(id);
              const endsAt = session.host.timeline.now + SESSION_HEARTBEAT_MS;
              await session.host.run(() => endsAt);
              const followedBack = (await session.followed()).includes(OWN);
              await session.host.switchTo(next, "resume");
              expect({
                accepted: subscribed.details.added,
                followedBack,
                followedAtOwner: (await session.followed()).includes(OWN),
              }).toEqual({ accepted: [OWN], followedBack: false, followedAtOwner: true });
            },
            { transcripts: true, rows: true }
          )
        )
      );

      test.each([false, true])(
        "the first local pass after a silent-move acceptance removes only another owner's role-configured interest: local right %p",
        (localRight) =>
          inRow(() =>
            withRoleTopic(
              () =>
                withToolTopics(
                  `window-role-row-${localRight}`,
                  (session) =>
                    withTopicWire(session, async (calls) => {
                      const c = session.host.context.sessionManager.getSessionId();
                      const a = `${c}_a`;
                      if (localRight) {
                        const own = await session.tool("envoy_subscribe", { topics: [REVIEWS] });
                        expect(own.details.added).toEqual([REVIEWS]);
                      }
                      session.host.moveTo(a);
                      const subscribed = await session.tool("envoy_subscribe", { topics: [REVIEWS] });
                      expect(subscribed.details.added).toEqual(localRight ? [] : [REVIEWS]);
                      if (localRight) expect(subscribed.details.already).toEqual([REVIEWS]);
                      expect(session.row(c)).toContain(REVIEWS);
                      session.host.moveTo(c);
                      const from = calls.length;
                      await session.host.switchTo(c);
                      expect((await session.followed()).includes(REVIEWS)).toBe(localRight);
                      expect(session.row(c).includes(REVIEWS)).toBe(localRight);
                      expect(await session.frame(REVIEWS, `${c}-after-local-pass`)).toBe(localRight ? 1 : 0);
                      expect(calls.slice(from).some((call) => call.path === "/v1/roles/set")).toBe(false);
                      await session.host.switchTo(a, "resume");
                      expect(recordedTopics(session)).toContain(REVIEWS);
                      expect((await session.followed()).includes(REVIEWS)).toBe(true);
                      expect(session.row(a)).toContain(REVIEWS);
                      expect(await session.frame(REVIEWS, `${a}-credited-owner`)).toBe(1);
                    }),
                  { transcripts: true, rows: true }
                ),
              { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }
            )
          )()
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
