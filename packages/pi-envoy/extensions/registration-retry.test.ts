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
import {
  CONSUMER_STATE_ENTRY,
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
  standInFetch,
  TEST_STREAM_ID,
} from "../test/listener-stand-in";
import type { SessionContext, ToolResult } from "../test/stand-in-host";

useExtensionHarness();

const START_CADENCE_MS = 15_000;

type Answer = "accept" | "unreached" | "unavailable" | "lost";

type ToolAnswer = Answer | "written" | "refused";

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
      timeline: Timeline,
      signal: AbortSignal | undefined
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
    const answer = await options.answer(registration, timeline, init?.signal ?? undefined);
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
    if (answer === "lost")
      throw new TypeError("the connection closed before the listener answered");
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
      moveTo: (id) => {
        hostID = id;
        failedAttempts.delete(id);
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
  readonly abandoned: () => boolean;
}

interface ToolTopics {
  readonly host: OutageHost;
  readonly received: readonly Registration[];
  readonly unsubscribed: readonly string[];
  readonly unsubscribes: readonly Registration[];
  readonly hold: (
    topic: string,
    answer?: () => ToolAnswer | Response,
    deadline?: "abandons"
  ) => HeldRegistration;
  readonly answerAll: (topic: string, answer: ToolAnswer | (() => ToolAnswer)) => () => void;
  readonly tool: (name: string, parameters: Record<string, unknown>) => Promise<ToolResult>;
  readonly followed: () => Promise<readonly string[]>;
  readonly reconnect: () => Promise<readonly Registration[]>;
  readonly frame: (topic: string, label: string, storedAt?: Date) => Promise<number>;
  readonly notices: (topic: string) => number;
  readonly remembered: () => readonly string[];
  readonly interestReads: readonly string[];
  readonly interestAnswers: readonly string[];
  readonly answerReads: (sessionID: string, answer: ReadAnswer, after?: Promise<void>) => void;
  readonly answerClaims: (answer: (sessionID: string, role: string) => Response) => void;
  readonly holdClaim: () => { readonly arrived: () => boolean; readonly release: () => void };
  readonly holdUnsubscribe: () => { readonly arrived: () => boolean; readonly release: () => void };
  readonly holdRoleRead: () => { readonly arrived: () => boolean; readonly release: () => void };
  readonly answerRoleReads: (answer: RoleReadAnswer) => void;
  readonly recorded: () => readonly string[];
}

type ReadAnswer =
  | "unknown"
  | "row"
  | readonly string[]
  | (() => "unknown" | "row" | readonly string[]);

type RoleReadAnswer = "unheld" | "unknown" | { readonly holder: string };

async function withToolTopics<T>(
  query: string,
  body: (session: ToolTopics) => Promise<T>,
  options: {
    readonly transcripts?: true | Readonly<Record<string, readonly unknown[]>>;
    readonly rows?: true;
    readonly started?: false;
    readonly unheldRoles?: true;
    readonly sessionFile?: string;
  } = {}
): Promise<T> {
  const id = `ses_${query.replaceAll("-", "_")}`;
  const received: Registration[] = [];
  const unsubscribed: string[] = [];
  const unsubscribes: Registration[] = [];
  const holds: {
    readonly topic: string;
    readonly answer: () => ToolAnswer | Response;
    readonly released: PromiseWithResolvers<void>;
    readonly deadline: "abandons" | undefined;
    at: number;
    abandoned: boolean;
  }[] = [];
  const answers = new Map<string, ToolAnswer | (() => ToolAnswer)>();
  const rows = new Map<string, readonly string[]>();
  const interestReads: string[] = [];
  const interestAnswers: string[] = [];
  const readAnswers = new Map<
    string,
    { readonly answer: ReadAnswer; readonly after: Promise<void> | undefined }
  >();
  let claimAnswer = (sessionID: string, role: string): Response => claimGranted(sessionID, role);
  let heldClaim: { arrived: boolean; readonly released: PromiseWithResolvers<void> } | undefined;
  let heldRoleRead: { arrived: boolean; readonly released: PromiseWithResolvers<void> } | undefined;
  let heldUnsubscribe:
    | { arrived: boolean; readonly released: PromiseWithResolvers<void> }
    | undefined;
  let roleReads: RoleReadAnswer | undefined = options.unheldRoles === true ? "unheld" : undefined;
  let frames = 0;
  const refusal = (topic: string): Response =>
    Response.json(projectRefusal([topic], "topic_not_in_project"), { status: 403 });
  const answerTo = async (
    registration: Registration,
    signal: AbortSignal | undefined
  ): Promise<ToolAnswer | Response> => {
    const held = holds.find((each) => each.at === -1 && registration.topics.includes(each.topic));
    if (held !== undefined) {
      held.at = received.length - 1;
      if (held.deadline === "abandons" && signal !== undefined) {
        const aborted = Promise.withResolvers<void>();
        signal.addEventListener("abort", () => aborted.resolve(), { once: true });
        await Promise.race([held.released.promise, aborted.promise]);
        if (signal.aborted) {
          held.abandoned = true;
          throw signal.reason;
        }
      } else {
        await held.released.promise;
      }
      const answer = held.answer();
      return answer === "refused" ? refusal(held.topic) : answer;
    }
    for (const [topic, answering] of answers) {
      if (!registration.topics.includes(topic)) continue;
      const answer = typeof answering === "function" ? answering() : answering;
      return answer === "refused" ? refusal(topic) : answer;
    }
    return "accept";
  };
  try {
    return await withOutageHost(
      {
        query,
        firstID: id,
        sessionFile: options.sessionFile,
        startMs: 0,
        transcripts: options.transcripts,
        answer: async (registration, _timeline, signal) => {
          received.push(registration);
          const answer = await answerTo(registration, signal);
          if (
            answer === "accept" ||
            answer === "written" ||
            (answer instanceof Response && answer.ok)
          ) {
            rows.set(registration.sessionID, [
              ...new Set([...(rows.get(registration.sessionID) ?? []), ...registration.topics]),
            ]);
          }
          return answer === "written" ? "unavailable" : answer;
        },
        other: async (url, _timeline, init) => {
          const request = typeof init?.body === "string" ? JSON.parse(init.body) : {};
          if (url.pathname === "/v1/interests/unsubscribe") {
            const held = heldUnsubscribe;
            if (held !== undefined) {
              heldUnsubscribe = undefined;
              held.arrived = true;
              await held.released.promise;
            }
            const topics: string[] = Array.isArray(request.topics) ? request.topics : [];
            const sessionID = String(request.session_id);
            unsubscribed.push(...topics);
            unsubscribes.push({ sessionID, topics });
            const row = rows.get(sessionID);
            if (row !== undefined) {
              rows.set(
                sessionID,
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
            return claimAnswer(String(request.session_id), String(request.role));
          }
          if (url.pathname.startsWith("/v1/roles/") && (init?.method ?? "GET") === "GET") {
            const held = heldRoleRead;
            if (held !== undefined) {
              heldRoleRead = undefined;
              held.arrived = true;
              await held.released.promise;
            }
            if (roleReads === "unheld") {
              return Response.json({ error: "no live holder" }, { status: 404 });
            }
            if (roleReads === "unknown") {
              return Response.json({ error: "listener overloaded" }, { status: 503 });
            }
            if (roleReads !== undefined) {
              return response({
                role: decodeURIComponent(url.pathname.slice("/v1/roles/".length)),
                holder: roleReads.holder,
                last_seen: 1,
                state: "live",
              });
            }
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
            interestAnswers.push(session);
            const answer = typeof read?.answer === "function" ? read.answer() : read?.answer;
            if (answer === "unknown") {
              return Response.json({ error: "listener overloaded" }, { status: 503 });
            }
            return response({
              session_id: session,
              machine_id: "test",
              dir: "/tmp",
              topics: Array.isArray(answer)
                ? answer
                : options.rows === true
                  ? (rows.get(session) ?? [])
                  : [],
            });
          }
          return undefined;
        },
      },
      async (host) => {
        if (options.started !== false) await host.start();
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
          unsubscribes,
          hold: (topic, answer = () => "accept", deadline) => {
            const held = {
              topic,
              answer,
              deadline,
              released: Promise.withResolvers<void>(),
              at: -1,
              abandoned: false,
            };
            holds.push(held);
            return {
              at: () => held.at,
              release: () => held.released.resolve(),
              abandoned: () => held.abandoned,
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
          interestAnswers,
          answerReads: (sessionID, answer, after) => {
            readAnswers.set(sessionID, { answer, after });
          },
          answerClaims: (answer) => {
            claimAnswer = answer;
          },
          holdClaim: () => {
            const held = { arrived: false, released: Promise.withResolvers<void>() };
            heldClaim = held;
            return { arrived: () => held.arrived, release: () => held.released.resolve() };
          },
          holdUnsubscribe: () => {
            const held = { arrived: false, released: Promise.withResolvers<void>() };
            heldUnsubscribe = held;
            return { arrived: () => held.arrived, release: () => held.released.resolve() };
          },
          holdRoleRead: () => {
            const held = { arrived: false, released: Promise.withResolvers<void>() };
            heldRoleRead = held;
            return { arrived: () => held.arrived, release: () => held.released.resolve() };
          },
          answerRoleReads: (answer) => {
            roleReads = answer;
          },
          recorded: () =>
            rememberedTopics(newestReplayState(host.context.sessionManager.getEntries())?.topics),
        });
      }
    );
  } finally {
    for (const held of holds) held.released.resolve();
    heldClaim?.released.resolve();
    heldRoleRead?.released.resolve();
  }
}

const ROLE = "legion-controller";
const ROLE_TOPIC = "notifications.slack.*.C0ALERTS.message";

async function withRoleTopics<T>(
  topics: Readonly<Record<string, readonly string[]>>,
  body: () => Promise<T>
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

const withRoleTopic = <T>(body: () => Promise<T>): Promise<T> =>
  withRoleTopics({ [ROLE]: [ROLE_TOPIC] }, body);

const consumerState = (id: string, follows: Readonly<Record<string, number>>) => ({
  type: "custom",
  customType: CONSUMER_STATE_ENTRY,
  data: { session_id: id, follows },
});

const childRelay = (id: string) => {
  const relay = resolveSubagentTopicRelay(`/tmp/${id}/Scout.jsonl`, "ses_child");
  if (relay === undefined) throw new Error("the parent has no child topic relay");
  const target: SubagentTopicTarget = {
    topics: new Map(),
    open: () => true,
    deliver: () => undefined,
  };
  return { relay, target };
};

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
      "a tool queued behind a heartbeat keeps its topic out of the next visit after %s, and a return to its session carries the topic until the listener's refusal drops it with the session's notice",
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
                    : { added: [], pending: [topic] },
              });
              if (reason !== "stay") {
                expect(await subscribed).toMatchObject({
                  content: [{ text: expect.stringContaining(`Not sent yet: ${topic}`) }],
                });
              }
              const refusedNotices = () =>
                [
                  ...host.fixture.entries.map((entry) => entry.data),
                  ...host.fixture.deliveries,
                ].filter(
                  (each) =>
                    typeof each === "object" &&
                    each !== null &&
                    "content" in each &&
                    typeof each.content === "string" &&
                    each.content.includes("Envoy topics refused") &&
                    each.content.includes(topic)
                ).length;
              if (reason !== "stay") {
                const next = received.filter(({ sessionID }) => sessionID === B);
                expect(next.length).toBeGreaterThan(0);
                expect(next.every(({ topics }) => !topics.includes(topic))).toBe(true);
                const noticedAway = refusedNotices();
                const back = received.length;
                await host.switchTo(A, "resume");
                await host.run(() => 20_000);
                expect({
                  noticedAway,
                  carriedOnReturn: received
                    .slice(back)
                    .some(({ sessionID, topics }) => sessionID === A && topics.includes(topic)),
                  followed: (await followedTopics(host.fixture.tools, host.context)).includes(
                    topic
                  ),
                  noticed: refusedNotices(),
                }).toEqual({ noticedAway: 0, carriedOnReturn: true, followed: false, noticed: 1 });
              } else {
                expect(refusedNotices()).toBe(1);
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
              const { relay, target } = childRelay(id);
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

    test.each([
      ["on the wire at the switch and accepted after it", "wire", "accept", "switch", "accept"],
      [
        "on the wire at the switch and answered 503 while the switch runs, then accepted on the return",
        "wire",
        "unavailable",
        "switch",
        "accept",
      ],
      [
        "on the wire at the switch and answered 503 once the session switched to has read its row and waits to register, then accepted on the return",
        "wire",
        "unavailable",
        "read",
        "accept",
      ],
      [
        "on the wire at the switch and refused for its project while the switch runs (control)",
        "wire",
        "refused",
        "switch",
        "accept",
      ],
      [
        "on the wire at the switch with its answer lost, and accepted on the return",
        "lost",
        "lost",
        "switch",
        "accept",
      ],
      [
        "on the wire at the switch with its answer lost, and answered 503 on the return",
        "lost",
        "lost",
        "switch",
        "unavailable",
      ],
      [
        "never sent before the switch, and accepted on the return",
        "queued",
        "accept",
        "switch",
        "accept",
      ],
      [
        "never sent before the switch, and answered 503 on the return",
        "queued",
        "accept",
        "switch",
        "unavailable",
      ],
    ] as const)(
      "a topic a tool asked for that is still unsettled when the host leaves the session (%s) stays out of the session file's record and of the other session's registrations, and a return to the session carries it until an acceptance or a refusal naming it settles it",
      (_case, at, first, released, back) =>
        inRow(() =>
          withToolTopics(
            `tool-topic-away-and-back-${at}-${first}-${released}-${back}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const other = `${id}_b`;
              if (at === "lost") session.answerAll(FIRST, "lost");
              const held =
                at === "queued"
                  ? session.hold(`notifications.agent.${id}`)
                  : session.hold(FIRST, () => first);
              const holding = at === "queued" ? session.reconnect() : undefined;
              if (at === "queued") {
                await until(
                  "the registration the tool's waits behind",
                  rowProbe(() => held.at() >= 0)
                );
              }
              const asking = session.tool("envoy_subscribe", { topics: [FIRST] });
              if (at === "queued") await settle();
              else {
                await until(
                  "the tool's registration at the listener",
                  rowProbe(() => held.at() >= 0)
                );
              }
              const remembered = session.remembered().includes(FIRST);
              const left = session.received.length;
              const reads = session.interestReads.length;
              const switched = session.host.switchTo(other, "new");
              if (released === "read") {
                await until(
                  "the interest read of the session switched to",
                  rowProbe(() => session.interestReads.slice(reads).includes(other))
                );
              }
              await settle();
              held.release();
              await switched;
              await holding;
              const answered = await asking;
              await settle();
              const byOther = session.received
                .slice(left)
                .filter(({ sessionID }) => sessionID === other);
              session.answerAll(FIRST, back);
              const returned = session.received.length;
              await session.host.switchTo(id, "resume");
              await session.reconnect();
              const onReturn = session.received
                .slice(returned)
                .filter(({ sessionID }) => sessionID === id);
              const followed = (await session.followed()).includes(FIRST);
              session.answerAll(FIRST, "accept");
              const later = await session.reconnect();
              const settledIt = first !== "refused";
              const told = answered.content[0]?.text ?? "";
              expect({
                added: answered.details.added,
                pending: answered.details.pending ?? [],
                toldNotSent: told.includes(`Not sent yet: ${FIRST}`),
                remembered,
                registeredByOther: byOther.length > 0,
                carriedByOther: byOther.some(({ topics }) => topics.includes(FIRST)),
                carriedOnReturn: onReturn.some(({ topics }) => topics.includes(FIRST)),
                followed,
                carriedLater: later.some(
                  ({ sessionID, topics }) => sessionID === id && topics.includes(FIRST)
                ),
                noticed: session.notices(FIRST),
              }).toEqual({
                added: [],
                pending: at === "queued" ? [FIRST] : [],
                toldNotSent: at === "queued",
                remembered: false,
                registeredByOther: true,
                carriedByOther: false,
                carriedOnReturn: settledIt,
                followed: settledIt,
                carriedLater: settledIt,
                noticed: 0,
              });
            },
            { transcripts: true, rows: true }
          )
        )()
    );

    test.each([
      ["the host leaves the session while that registration waits", "switch"],
      ["the host stays (control)", "stay"],
    ] as const)(
      "an unsubscribe the listener took, whose registration waits behind another, says the listener took it and that the session registers again when it is active again, and a return to the session leaves the topic out: %s",
      (_case, kind) =>
        inRow(() =>
          withToolTopics(
            `tool-unsubscribe-unsent-${kind}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              await session.tool("envoy_subscribe", { topics: [FIRST] });
              const held = session.hold(`notifications.agent.${id}`);
              const holding = session.reconnect();
              await until(
                "the registration the unsubscribe waits behind",
                rowProbe(() => held.at() >= 0)
              );
              const asking = session.tool("envoy_unsubscribe", { topics: [FIRST] });
              await settle();
              const switched =
                kind === "switch" ? session.host.switchTo(`${id}_b`, "new") : undefined;
              await settle();
              held.release();
              await switched;
              await holding;
              const answered = await asking;
              const told = answered.content[0]?.text ?? "";
              const returned = session.received.length;
              if (kind === "switch") await session.host.switchTo(id, "resume");
              await session.reconnect();
              expect({
                removed: answered.details.removed,
                pending: answered.details.pending ?? [],
                toldNotSent: told.includes("Not sent yet"),
                toldTaken: told.includes(`Taken by the listener: ${FIRST}`),
                failed: answered.details.registrationError,
                unsubscribed: session.unsubscribed.includes(FIRST),
                carriedOnReturn: session.received
                  .slice(returned)
                  .some(({ sessionID, topics }) => sessionID === id && topics.includes(FIRST)),
                followed: (await session.followed()).includes(FIRST),
              }).toEqual({
                removed: [FIRST],
                pending: [],
                toldNotSent: false,
                toldTaken: kind === "switch",
                failed: undefined,
                unsubscribed: true,
                carriedOnReturn: false,
                followed: false,
              });
            },
            { transcripts: true, rows: true }
          )
        )()
    );

    test.each([
      ["the host leaves the session while the send waits", "switch"],
      ["the host stays (control)", "stay"],
    ] as const)(
      "a subscribe whose send waits behind a task subagent's removal at the listener says it was not sent when the host leaves the session first, and the session registers it when it is active again: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `tool-subscribe-behind-child-removal-${kind}`;
          const id = `ses_${query.replaceAll("-", "_")}`;
          return withToolTopics(
            query,
            async (session) => {
              const scout = "notifications.team.scout";
              const { relay, target } = childRelay(id);
              await relay.subscribe(target, [scout]);
              const removal = session.holdUnsubscribe();
              const removing = relay.unsubscribe(target, [scout]);
              await until(
                "the task subagent's removal at the listener",
                rowProbe(() => removal.arrived())
              );
              const asking = session.tool("envoy_subscribe", { topics: [FIRST] });
              await settle();
              const switched =
                kind === "switch" ? session.host.switchTo(`${id}_b`, "new") : undefined;
              await settle();
              removal.release();
              await switched;
              await removing;
              const answered = await asking;
              const told = answered.content[0]?.text ?? "";
              const returned = session.received.length;
              if (kind === "switch") await session.host.switchTo(id, "resume");
              await session.reconnect();
              expect({
                added: answered.details.added,
                pending: answered.details.pending ?? [],
                toldNotSent: told.includes(`Not sent yet: ${FIRST}`),
                failed: answered.details.registrationError,
                carriedOnReturn: session.received
                  .slice(returned)
                  .some(({ sessionID, topics }) => sessionID === id && topics.includes(FIRST)),
                followed: (await session.followed()).includes(FIRST),
              }).toEqual({
                added: kind === "stay" ? [FIRST] : [],
                pending: kind === "switch" ? [FIRST] : [],
                toldNotSent: kind === "switch",
                failed: undefined,
                carriedOnReturn: true,
                followed: true,
              });
            },
            { transcripts: true, rows: true, sessionFile: `/tmp/${id}.jsonl` }
          );
        })()
    );

    test(
      "a subscribe queued behind another registration, whose topic an unsubscribe took out while it waited, answers that nothing of it is pending when the host leaves the session first, and a return to the session leaves the topic out",
      inRow(() =>
        withToolTopics(
          "tool-subscribe-queued-unsubscribed",
          async (session) => {
            const id = session.host.context.sessionManager.getSessionId();
            const held = session.hold(`notifications.agent.${id}`);
            const holding = session.reconnect();
            await until(
              "the registration the subscribe waits behind",
              rowProbe(() => held.at() >= 0)
            );
            const asking = session.tool("envoy_subscribe", { topics: [FIRST] });
            await settle();
            const unsubscribing = session.tool("envoy_unsubscribe", { topics: [FIRST] });
            await until(
              "the unsubscribe at the listener",
              rowProbe(() => session.unsubscribed.includes(FIRST))
            );
            const switched = session.host.switchTo(`${id}_b`, "new");
            await settle();
            held.release();
            await switched;
            await holding;
            const answered = await asking;
            await unsubscribing;
            const told = answered.content[0]?.text ?? "";
            const returned = session.received.length;
            await session.host.switchTo(id, "resume");
            await session.reconnect();
            expect({
              added: answered.details.added,
              pending: answered.details.pending ?? [],
              toldNotSent: told.includes(`Not sent yet: ${FIRST}`),
              carriedOnReturn: session.received
                .slice(returned)
                .some(({ sessionID, topics }) => sessionID === id && topics.includes(FIRST)),
              followed: (await session.followed()).includes(FIRST),
            }).toEqual({
              added: [],
              pending: [],
              toldNotSent: false,
              carriedOnReturn: false,
              followed: false,
            });
          },
          { transcripts: true, rows: true }
        )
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

    test.each([
      ["answered 503 within its visit", "unavailable"],
      [
        "answered 503, then carried by a retry that is on the wire at the switch and accepted after it",
        "retried",
      ],
      ["refused for its project (control)", "refused"],
    ] as const)(
      "a topic whose tool's registration was %s stays out of the session file's record until an answer settles it, and a return to the session after a switch away carries it until then",
      (_case, answer) =>
        inRow(() =>
          withToolTopics(
            `tool-topic-failed-return-${answer}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const answerAgain = session.answerAll(
                FIRST,
                answer === "refused" ? "refused" : "unavailable"
              );
              await session.tool("envoy_subscribe", { topics: [FIRST] });
              answerAgain();
              const remembered = session.remembered().includes(FIRST);
              let onReturn: readonly Registration[];
              if (answer === "retried") {
                const retry = session.hold(FIRST);
                const retrying = session.reconnect();
                await until(
                  "the retry's registration at the listener",
                  rowProbe(() => retry.at() >= 0)
                );
                const switched = session.host.switchTo(`${id}_b`, "new");
                await settle();
                retry.release();
                await switched;
                await retrying;
                const before = session.received.length;
                await session.host.switchTo(id, "resume");
                await session.reconnect();
                onReturn = session.received
                  .slice(before)
                  .filter(({ sessionID }) => sessionID === id);
              } else {
                onReturn = await awayAndBack(session, `${id}_b`);
              }
              const kept = answer !== "refused";
              expect({
                remembered,
                followed: (await session.followed()).includes(FIRST),
                registeredOnReturn: onReturn.length > 0,
                carriedOnReturn: onReturn.some(({ topics }) => topics.includes(FIRST)),
                rememberedAfterReturn: session.remembered().includes(FIRST),
              }).toEqual({
                remembered: false,
                followed: kept,
                registeredOnReturn: true,
                carriedOnReturn: kept,
                rememberedAfterReturn: kept,
              });
            },
            { transcripts: true }
          )
        )()
    );

    test.each([
      ["it names one of the two topics the registration carried", [FIRST]],
      ["it names both topics the registration carried (control)", [FIRST, SECOND]],
    ] as const)(
      "a refusal of a tool's registration answered after the host left its session drops only the topics it names: %s",
      (_case, refused) =>
        inRow(() =>
          withToolTopics(
            `tool-topic-refused-away-${refused.length}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const held = session.hold(FIRST, () =>
                Response.json(projectRefusal(refused, "topic_not_in_project"), { status: 403 })
              );
              const asking = session.tool("envoy_subscribe", { topics: [FIRST, SECOND] });
              await until(
                "the tool's registration at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const carriedBoth = [FIRST, SECOND].every((topic) =>
                session.received[held.at()]?.topics.includes(topic)
              );
              const switched = session.host.switchTo(`${id}_b`, "new");
              await settle();
              held.release();
              await switched;
              await asking;
              const before = session.received.length;
              await session.host.switchTo(id, "resume");
              await session.reconnect();
              const onReturn = session.received
                .slice(before)
                .filter(({ sessionID }) => sessionID === id);
              const followed = await session.followed();
              const kept = [FIRST, SECOND].filter((topic) => !refused.includes(topic));
              expect({
                carriedBoth,
                carriedOnReturn: [FIRST, SECOND].filter((topic) =>
                  onReturn.some(({ topics }) => topics.includes(topic))
                ),
                followed: [FIRST, SECOND].filter((topic) => followed.includes(topic)),
                noticed: session.notices(FIRST),
              }).toEqual({ carriedBoth: true, carriedOnReturn: kept, followed: kept, noticed: 0 });
            },
            { transcripts: true, rows: true }
          )
        )()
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
      "a topic a tool followed successfully is still followed when the session returns after a switch away",
      inRow(() =>
        withToolTopics("tool-topic-public-return", async (session) => {
          const answered = await session.tool("envoy_subscribe", { topics: [FIRST] });
          await awayAndBack(session, "ses_tool_topic_public_return_b");
          expect({
            added: answered.details.added,
            followed: (await session.followed()).includes(FIRST),
          }).toEqual({ added: [FIRST], followed: true });
        })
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
    const CHILD = "notifications.team.child";
    const REVIEWER = "legion-reviewer";
    const REVIEWS = "notifications.slack.*.C0REVIEWS.message";
    const CAPTAIN = "release-captain";
    const RELEASES = "notifications.slack.*.C0RELEASES.message";
    const SHORT_PASSES = { heartbeatMs: 25, passDeadlineMs: 600 };
    const idOf = (query: string) => `ses_${query.replaceAll("-", "_")}`;
    const agent = (id: string) => `notifications.agent.${id}`;
    const recorded = (topics: readonly string[]) => [
      { type: "custom", customType: REPLAY_STATE_ENTRY, data: { topics } },
    ];
    const roleClaim = (role: string) => ({
      type: "custom",
      customType: "envoy-role-claim",
      data: { role },
    });
    const ownRecordWrite = (customType: string, data: unknown): boolean =>
      customType === REPLAY_STATE_ENTRY &&
      typeof data === "object" &&
      data !== null &&
      "topics" in data &&
      Array.isArray(data.topics) &&
      data.topics.includes(OWN);
    const registrationsOf = (session: ToolTopics, id: string, from: number) =>
      session.received
        .slice(from)
        .filter(({ sessionID }) => sessionID === id)
        .map(({ topics }) => [...topics].sort());
    const readOf = (session: ToolTopics, id: string) => {
      const reads = session.interestReads.length;
      return () =>
        until(
          `the interest read of ${id}`,
          rowProbe(() => session.interestReads.slice(reads).includes(id))
        );
    };
    const relayOpen = (id: string) => natsState.controls.get(deliverSubject(id))?.active() === true;
    const sixtySecondsOn = async <T>(body: () => Promise<T>): Promise<T> => {
      const realNow = Date.now;
      const clock = spyOn(Date, "now").mockImplementation(() => realNow() + 60_000);
      try {
        return await body();
      } finally {
        clock.mockRestore();
      }
    };
    const switchSubscribingAsRelayOpens = async (
      session: ToolTopics,
      id: string,
      reason: "resume" | "new"
    ) => {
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
        return subscribed.details.added;
      } finally {
        natsState.heldFlush = undefined;
        relayOpened.resolve();
      }
    };

    interface Seen {
      readonly from: number;
      readonly carries: readonly string[];
      readonly got: Record<string, unknown>;
      readonly want: Record<string, unknown>;
    }
    const sessionSwitchedTo: Record<
      "accepted" | "opened" | "notice" | "claim" | "move" | "recorded",
      {
        readonly roles: Readonly<Record<string, readonly string[]>>;
        readonly next: (id: string) => string;
        readonly options: (id: string, next: string) => Parameters<typeof withToolTopics>[2];
        readonly run: (session: ToolTopics, id: string, next: string) => Promise<Seen>;
      }
    > = {
      accepted: {
        roles: {},
        next: (id) => `${id}_b`,
        options: () => ({ transcripts: true }),
        run: async (session, _id, next) => {
          await session.tool("envoy_subscribe", { topics: [OWN] });
          const from = session.received.length;
          await session.host.switchTo(next, "new");
          await session.reconnect();
          return {
            from,
            carries: [agent(next)],
            got: { followed: (await session.followed()).includes(OWN) },
            want: { followed: false },
          };
        },
      },
      opened: {
        roles: { [ROLE]: [ROLE_TOPIC] },
        next: (id) => `${id}_b`,
        options: (id) => ({
          transcripts: { [id]: [roleClaim(ROLE)] },
          unheldRoles: true,
          started: false,
        }),
        run: async (session, _id, next) => {
          session.answerClaims((sessionID, role) =>
            Response.json(
              { error: `role ${role} is held by ${sessionID}`, role, holder: sessionID },
              { status: 409 }
            )
          );
          await session.host.start();
          const opened = (await session.followed()).includes(ROLE_TOPIC);
          const from = session.received.length;
          await session.host.switchTo(next, "new");
          await session.reconnect();
          return {
            from,
            carries: [agent(next)],
            got: { opened, followed: (await session.followed()).includes(ROLE_TOPIC) },
            want: { opened: true, followed: false },
          };
        },
      },
      notice: {
        roles: { [ROLE]: [ROLE_TOPIC] },
        next: (id) => id,
        options: () => ({ transcripts: true }),
        run: async (session, id, next) => {
          await session.tool("envoy_subscribe", { topics: [NOTICE] });
          const left = `${id}_a`;
          await session.host.switchTo(left, "new");
          await session.tool("envoy_role_set", { role: ROLE });
          await subscribeLegionNotice(left, NOTICE, session.host.context, ROLE);
          const noticed = (await session.followed()).includes(NOTICE);
          const from = session.received.length;
          const added = await switchSubscribingAsRelayOpens(session, next, "resume");
          await session.reconnect();
          return {
            from,
            carries: [agent(next), NOTICE, LATER],
            got: {
              noticed,
              added,
              followed: (await session.followed()).includes(NOTICE),
              shown: await session.frame(NOTICE, `notice-${id}`),
            },
            want: { noticed: true, added: [LATER], followed: true, shown: 1 },
          };
        },
      },
      claim: {
        roles: { [ROLE]: [ROLE_TOPIC] },
        next: (id) => `${id}_b`,
        options: () => ({ transcripts: true }),
        run: async (session, id, next) => {
          await session.tool("envoy_role_set", { role: ROLE });
          await session.host.switchTo(`${id}_c`, "new");
          const claim = session.holdClaim();
          const returned = session.host.switchTo(id, "resume");
          await until(
            "the return's claim of its recorded role",
            rowProbe(() => claim.arrived())
          );
          const from = session.received.length;
          const switched = session.host.switchTo(next, "new");
          claim.release();
          await returned;
          await switched;
          await session.reconnect();
          return {
            from,
            carries: [agent(next)],
            got: { followed: (await session.followed()).includes(ROLE_TOPIC) },
            want: { followed: false },
          };
        },
      },
      move: {
        roles: { [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS], [CAPTAIN]: [RELEASES] },
        next: (id) => `${id}_b`,
        options: (_id, next) => ({
          transcripts: { [next]: [roleClaim(CAPTAIN)] },
          unheldRoles: true,
        }),
        run: async (session, _id, next) => {
          await session.tool("envoy_role_set", { role: ROLE });
          const claim = session.holdClaim();
          const moving = session.tool("envoy_role_set", { role: REVIEWER });
          await until(
            "the left session's move to another role at the listener",
            rowProbe(() => claim.arrived())
          );
          const from = session.received.length;
          const switched = session.host.switchTo(next, "new");
          await until(
            "the switched-to session's registration of its own role's topic",
            rowProbe(() =>
              registrationsOf(session, next, from).some((topics) => topics.includes(RELEASES))
            )
          );
          claim.release();
          await switched;
          await moving;
          await session.reconnect();
          return {
            from,
            carries: [agent(next), RELEASES],
            got: {
              unsubscribedForNext: session.unsubscribes
                .filter(({ sessionID }) => sessionID === next)
                .flatMap(({ topics }) => topics),
              followed: (await session.followed()).includes(RELEASES),
            },
            want: { unsubscribedForNext: [], followed: true },
          };
        },
      },
      recorded: {
        roles: {},
        next: (id) => `${id}_b`,
        options: (_id, next) => ({ transcripts: { [next]: recorded([agent(next), OTHER]) } }),
        run: async (session, _id, next) => {
          const from = session.received.length;
          await session.host.switchTo(next, "new");
          await session.reconnect();
          return {
            from,
            carries: [agent(next), OTHER],
            got: { followed: (await session.followed()).includes(OTHER) },
            want: { followed: true },
          };
        },
      },
    };

    test.each([
      ["a topic the listener accepted for the left session", "accepted"],
      ["a role the left session opened but does not hold", "opened"],
      [
        "a notice of the left session's hold, which ends at the switch, on a topic its own record holds",
        "notice",
      ],
      ["a claim for the left session answered after a new switch", "claim"],
      [
        "a role move of the left session answered while the session switched to opens its own role",
        "move",
      ],
      ["the topic its session file records, and nothing else (control)", "recorded"],
    ] as const)(
      "every registration of the session a switch opens carries exactly its agent subject, its own record and its own role: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `switch-sees-nothing-${kind}`;
          const id = idOf(query);
          const { roles, next: nextOf, options, run } = sessionSwitchedTo[kind];
          const next = nextOf(id);
          return withRoleTopics(roles, () =>
            withToolTopics(
              query,
              async (session) => {
                const seen = await run(session, id, next);
                const registrations = registrationsOf(session, next, seen.from);
                const carries = [...seen.carries].sort();
                expect({
                  registered: registrations.length > 0,
                  carryingOtherwise: registrations.filter(
                    (topics) => JSON.stringify(topics) !== JSON.stringify(carries)
                  ),
                  ...seen.got,
                }).toEqual({ registered: true, carryingOtherwise: [], ...seen.want });
              },
              options(id, next)
            )
          );
        })()
    );

    const returnedWithOwn = async (
      session: ToolTopics,
      id: string,
      prepare: {
        readonly drop?: (customType: string, data: unknown) => boolean;
        readonly answer?: ToolAnswer;
        readonly read?: "unknown";
      }
    ) => {
      if (prepare.drop !== undefined) session.host.dropWrites(prepare.drop);
      if (prepare.answer !== undefined) session.answerAll(OWN, prepare.answer);
      const own = await session.tool("envoy_subscribe", { topics: [OWN] });
      session.host.dropWrites();
      await session.host.switchTo(`${id}_b`, "new");
      await session.tool("envoy_subscribe", { topics: [OTHER] });
      const storedAt = new Date();
      if (prepare.read !== undefined) session.answerReads(id, prepare.read);
      return sixtySecondsOn(async () => {
        const from = session.received.length;
        await session.host.switchTo(id, "resume");
        const onReturn = registrationsOf(session, id, from);
        const followed = await session.followed();
        return {
          added: own.details.added,
          firstOnReturn: onReturn[0],
          carriedOther: onReturn.some((topics) => topics.includes(OTHER)),
          followed: [OWN, OTHER].filter((topic) => followed.includes(topic)),
          shown: await session.frame(OWN, `own-${id}`, storedAt),
        };
      });
    };
    const ownAgain = (id: string) => ({
      added: [OWN],
      firstOnReturn: [agent(id), OWN].sort(),
      carriedOther: false,
      followed: [OWN],
      shown: 1,
    });
    const returnedTo: Record<
      | "dropped"
      | "empty"
      | "unknown"
      | "unsubscribed"
      | "interrupted"
      | "child"
      | "unexpandable"
      | "never",
      {
        readonly options: (id: string) => Parameters<typeof withToolTopics>[2];
        readonly run: (
          session: ToolTopics,
          id: string
        ) => Promise<{
          readonly got: Record<string, unknown>;
          readonly want: Record<string, unknown>;
        }>;
      }
    > = {
      dropped: {
        options: () => ({ transcripts: true, rows: true }),
        run: async (session, id) => ({
          got: await returnedWithOwn(session, id, { drop: ownRecordWrite }),
          want: ownAgain(id),
        }),
      },
      empty: {
        options: (id) => ({ transcripts: { [id]: [] }, rows: true }),
        run: async (session, id) => ({
          got: await returnedWithOwn(session, id, { drop: () => true }),
          want: ownAgain(id),
        }),
      },
      unknown: {
        options: () => ({ transcripts: true, rows: true }),
        run: async (session, id) => ({
          got: await returnedWithOwn(session, id, { drop: ownRecordWrite, read: "unknown" }),
          want: ownAgain(id),
        }),
      },
      unsubscribed: {
        options: () => ({ transcripts: true, rows: true }),
        run: async (session, id) => {
          await session.tool("envoy_subscribe", { topics: [OWN] });
          await session.host.switchTo(`${id}_b`, "new");
          session.answerReads(id, "unknown");
          await session.host.switchTo(id, "resume");
          const followedOnReturn = (await session.followed()).includes(OWN);
          const removed = await session.tool("envoy_unsubscribe", { topics: [OWN] });
          session.answerReads(id, "row");
          const from = session.received.length;
          await session.host.run(() => SESSION_HEARTBEAT_MS);
          await until(
            "the later pass's registration",
            rowProbe(() => registrationsOf(session, id, from).length > 0)
          );
          return {
            got: {
              followedOnReturn,
              removed: removed.details.removed,
              carriedLater: registrationsOf(session, id, from).some((topics) =>
                topics.includes(OWN)
              ),
              followed: (await session.followed()).includes(OWN),
              shown: await session.frame(OWN, `unsubscribed-${id}`),
            },
            want: {
              followedOnReturn: true,
              removed: [OWN],
              carriedLater: false,
              followed: false,
              shown: 0,
            },
          };
        },
      },
      interrupted: {
        options: () => ({ transcripts: true, rows: true }),
        run: async (session, id) => {
          session.host.dropWrites(ownRecordWrite);
          const own = await session.tool("envoy_subscribe", { topics: [OWN] });
          session.host.dropWrites();
          await session.host.switchTo(`${id}_b`, "new");
          const middle = Promise.withResolvers<void>();
          try {
            session.answerReads(id, "row", middle.promise);
            const read = readOf(session, id);
            const returned = session.host.switchTo(id, "resume");
            await read();
            await session.host.switchTo(`${id}_c`, "new");
            await returned;
            await session.tool("envoy_subscribe", { topics: [OTHER] });
            const storedAt = new Date();
            session.answerReads(id, "unknown");
            const got = await sixtySecondsOn(async () => {
              const from = session.received.length;
              await session.host.switchTo(id, "resume");
              const onReturn = registrationsOf(session, id, from);
              const followed = await session.followed();
              return {
                added: own.details.added,
                firstOnReturn: onReturn[0],
                carriedOther: onReturn.some((topics) => topics.includes(OTHER)),
                followed: [OWN, OTHER].filter((topic) => followed.includes(topic)),
                shown: await session.frame(OWN, `interrupted-${id}`, storedAt),
              };
            });
            return { got, want: ownAgain(id) };
          } finally {
            middle.resolve();
          }
        },
      },
      child: {
        options: (id) => ({ transcripts: true, rows: true, sessionFile: `/tmp/${id}.jsonl` }),
        run: async (session, id) => {
          await session.tool("envoy_subscribe", { topics: [OWN] });
          const { relay, target } = childRelay(id);
          await relay.subscribe(target, [CHILD]);
          await session.host.switchTo(`${id}_b`, "new");
          const storedAt = new Date();
          const held = Promise.withResolvers<void>();
          try {
            session.answerReads(id, "unknown", held.promise);
            const got = await sixtySecondsOn(async () => {
              const read = readOf(session, id);
              const returned = session.host.switchTo(id, "resume");
              await read();
              await settle();
              const duringRead = relayOpen(id)
                ? {
                    own: await session.frame(OWN, `child-own-early-${id}`, storedAt),
                    child: await session.frame(CHILD, `child-child-early-${id}`, storedAt),
                  }
                : "the relay is not open";
              held.resolve();
              await returned;
              return {
                duringRead,
                afterReturn: {
                  own: await session.frame(OWN, `child-own-late-${id}`, storedAt),
                  child: await session.frame(CHILD, `child-child-late-${id}`, storedAt),
                },
              };
            });
            return {
              got,
              want: { duringRead: { own: 1, child: 0 }, afterReturn: { own: 1, child: 0 } },
            };
          } finally {
            held.resolve();
          }
        },
      },
      unexpandable: {
        options: (id) => ({
          transcripts: { [`${id}_b`]: recorded([agent(`${id}_b`), OTHER, "notifications.>"]) },
        }),
        run: async (session, id) => {
          const next = `${id}_b`;
          const from = session.received.length;
          const switched = await session.host.switchTo(next, "resume").then(
            () => "switched",
            (error: unknown) => String(error)
          );
          return {
            got: {
              switched,
              failed: session.host.notes.some(({ message }) => message.includes("rebind failed")),
              leftDeregistered: session.host.deleted.some(({ sessionID }) => sessionID === id),
              firstByNext: registrationsOf(session, next, from)[0],
              followed: (await session.followed()).includes(OTHER),
            },
            want: {
              switched: "switched",
              failed: false,
              leftDeregistered: true,
              firstByNext: [agent(next), OTHER].sort(),
              followed: true,
            },
          };
        },
      },
      never: {
        options: (id) => ({ transcripts: { [id]: [] }, rows: true }),
        run: async (session, id) => ({
          got: await returnedWithOwn(session, id, { drop: () => true, answer: "refused" }),
          want: {
            added: [],
            firstOnReturn: [agent(id)],
            carriedOther: false,
            followed: [],
            shown: 0,
          },
        }),
      },
    };

    test.each([
      ["a topic the listener accepted whose session file record write was dropped", "dropped"],
      ["a topic the listener accepted while every write of the session file was dropped", "empty"],
      [
        "a topic the listener accepted whose record write was dropped, on a return whose interest read fails",
        "unknown",
      ],
      [
        "a topic unsubscribed on a return whose interest read fails stays gone after a later pass",
        "unsubscribed",
      ],
      [
        "a topic whose record write was dropped, after a return whose interest read was held past its deadline was left again, on a return whose read fails",
        "interrupted",
      ],
      [
        "a topic a task subagent alone followed, with its frames kept from the parent while its own topic's reach it",
        "child",
      ],
      [
        "a recorded topic that does not expand, passed over by a switch that completes",
        "unexpandable",
      ],
      [
        "a topic the listener refused for its project, while every write of the session file was dropped (control)",
        "never",
      ],
    ] as const)(
      "a session the host returns to in the same process gets back exactly its own follow state: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `switch-returns-own-${kind}`;
          const id = idOf(query);
          const { options, run } = returnedTo[kind];
          return withEnvoyTimings(kind === "interrupted" ? SHORT_PASSES : {}, () =>
            withToolTopics(
              query,
              async (session) => {
                const { got, want } = await run(session, id);
                expect(got).toEqual(want);
              },
              options(id)
            )
          );
        })()
    );

    test.each([
      ["a hold that continues into the session switched to carries them there", "continues"],
      [
        "a hold that ends at the switch leaves the session switched to without them (control)",
        "ends",
      ],
    ] as const)("a held role's topics and plugin notices live with the hold: %s", (_case, kind) =>
      inRow(() =>
        withRoleTopic(() =>
          withToolTopics(
            `switch-hold-${kind}`,
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              const next = `${id}_b`;
              await session.tool("envoy_role_set", { role: ROLE });
              await subscribeLegionNotice(id, NOTICE, session.host.context, ROLE);
              const from = session.received.length;
              await session.host.switchTo(next, kind === "continues" ? undefined : "new");
              await session.reconnect();
              const registrations = registrationsOf(session, next, from);
              const followed = await session.followed();
              expect({
                registered: registrations.length > 0,
                carrying: registrations.map((topics) =>
                  [ROLE_TOPIC, NOTICE].filter((topic) => topics.includes(topic))
                ),
                followed: [ROLE_TOPIC, NOTICE].filter((topic) => followed.includes(topic)),
              }).toEqual({
                registered: true,
                carrying: registrations.map(() =>
                  kind === "continues" ? [ROLE_TOPIC, NOTICE] : []
                ),
                followed: kind === "continues" ? [ROLE_TOPIC, NOTICE] : [],
              });
            },
            { transcripts: true }
          )
        )
      )()
    );

    test.each([
      ["the listener wrote it into the session's row and then answered 503", "written"],
      ["the listener accepted it (control)", "accept"],
    ] as const)(
      "a topic a tool asked for keeps its follow and its delivery clock across a switch away and back when %s, so a frame stored before the return is shown",
      (_case, answer) =>
        inRow(() => {
          const query = `switch-written-${answer}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              const answerAgain = session.answerAll(OWN, answer);
              await session.tool("envoy_subscribe", { topics: [OWN] });
              answerAgain();
              const storedAt = new Date();
              await session.host.switchTo(`${id}_b`, "new");
              const got = await sixtySecondsOn(async () => {
                const from = session.received.length;
                await session.host.switchTo(id, "resume");
                await session.reconnect();
                return {
                  carriedOnReturn: registrationsOf(session, id, from).some((topics) =>
                    topics.includes(OWN)
                  ),
                  followed: (await session.followed()).includes(OWN),
                  remembered: session.remembered().includes(OWN),
                  shown: await session.frame(OWN, `written-${id}`, storedAt),
                };
              });
              expect(got).toEqual({
                carriedOnReturn: true,
                followed: true,
                remembered: true,
                shown: 1,
              });
            },
            { transcripts: true, rows: true }
          );
        })()
    );

    test.each([
      [
        "a new switch away while that read waits, answered once the session switched to registers",
        "new",
        "registered",
      ],
      [
        "a resume switch away while that read waits, answered once the session switched to registers",
        "resume",
        "registered",
      ],
      ["a new switch away while that read waits, answered while the switch runs", "new", "switch"],
      ["no switch away (control)", undefined, undefined],
    ] as const)(
      "a session whose first recovery was still reading its row gets back the delivery clocks of its session file after %s",
      (_case, reason, answered) =>
        inRow(() => {
          const query = `switch-cold-${reason ?? "none"}-${answered ?? "none"}`;
          const id = idOf(query);
          const next = `${id}_b`;
          const fileClock = Date.now() - 120_000;
          return withEnvoyTimings(SHORT_PASSES, () =>
            withToolTopics(
              query,
              async (session) => {
                const read = Promise.withResolvers<void>();
                try {
                  session.answerReads(id, [agent(id), OWN], read.promise);
                  const reading = readOf(session, id);
                  const starting = session.host.start();
                  await reading();
                  if (reason !== undefined) {
                    const from = session.received.length;
                    const switched = session.host.switchTo(next, reason);
                    if (answered === "registered") {
                      await until(
                        "an accepted registration of the session switched to",
                        rowProbe(() =>
                          session.host.sent
                            .slice(from)
                            .some(({ sessionID, accepted }) => sessionID === next && accepted)
                        )
                      );
                    } else {
                      await settle();
                    }
                    read.resolve();
                    await switched;
                    await starting;
                    session.answerReads(id, [agent(id), OWN]);
                  } else {
                    read.resolve();
                    await starting;
                  }
                } finally {
                  read.resolve();
                }
                const got = await sixtySecondsOn(async () => {
                  if (reason !== undefined) await session.host.switchTo(id, "resume");
                  await session.reconnect();
                  return {
                    followed: (await session.followed()).includes(OWN),
                    between: await session.frame(
                      OWN,
                      `cold-between-${id}`,
                      new Date(fileClock + 60_000)
                    ),
                    before: await session.frame(
                      OWN,
                      `cold-before-${id}`,
                      new Date(fileClock - 60_000)
                    ),
                  };
                });
                expect(got).toEqual({ followed: true, between: 1, before: 0 });
              },
              {
                transcripts: {
                  [id]: [...recorded([agent(id), OWN]), consumerState(id, { [OWN]: fileClock })],
                },
                rows: true,
                started: false,
              }
            )
          );
        })()
    );

    const WILD = "notifications.team.example.>";
    const WILD_BASE = "notifications.team.example";
    const WILD_SUBJECT = "notifications.team.example.x";
    const pushRemoval = async (id: string, topics: readonly string[]) => {
      const relay = natsState.controls.get(deliverSubject(id));
      if (relay === undefined) throw new Error("the session's relay subject was never open");
      const inbox = `_INBOX.removal.${id}`;
      relay.push(
        JSON.stringify({
          source: "dispatch",
          topic: agent(id),
          payload: JSON.stringify({
            issue_key: "LEGION-1",
            type: "subscription.removed",
            actor: { kind: "user", id: "alice" },
            notify: true,
            payload: { session_id: id, by: { kind: "user", id: "alice" }, topics },
          }),
        }),
        inbox,
        {
          [RelayHeader.subject]: agent(id),
          [RelayHeader.streamSeq]: "9001",
          [RelayHeader.streamID]: TEST_STREAM_ID,
          [RelayHeader.delivered]: "1",
          [RelayHeader.storedAt]: new Date().toISOString(),
        }
      );
      await until(
        "the removal's frame answered done",
        rowProbe(() =>
          natsState.published.some(
            ({ subject, data }) => subject === inbox && new TextDecoder().decode(data) === "done"
          )
        )
      );
    };

    test.each([
      [
        "a wildcard unsubscribed, and its base subscribed again, while a return's row read waits",
        "wildcard",
      ],
      [
        "a topic a replayed subscription removal closed while the session file's writes were dropped",
        "replayed",
      ],
      ["a wildcard unsubscribed before the switch away (control)", "control"],
    ] as const)(
      "a topic the session removed stays removed when its recovery reads it in the row again: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `switch-removed-${kind}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              const topic = kind === "replayed" ? OWN : WILD;
              await session.tool("envoy_subscribe", { topics: [topic] });
              if (kind === "replayed") {
                session.host.dropWrites(() => true);
                await pushRemoval(id, [OWN]);
              }
              if (kind === "control") await session.tool("envoy_unsubscribe", { topics: [WILD] });
              await session.host.switchTo(`${id}_b`, "new");
              const read = Promise.withResolvers<void>();
              try {
                session.answerReads(id, [agent(id), topic], read.promise);
                const reading = readOf(session, id);
                const returned = session.host.switchTo(id, "resume");
                await reading();
                if (kind === "wildcard") {
                  await session.tool("envoy_unsubscribe", { topics: [WILD] });
                  await session.tool("envoy_subscribe", { topics: [WILD_BASE] });
                }
                read.resolve();
                await returned;
              } finally {
                read.resolve();
              }
              session.host.dropWrites();
              const later = await session.reconnect();
              const followed = await session.followed();
              expect({
                followed: [WILD_BASE, WILD, OWN].filter((each) => followed.includes(each)),
                carriedLater: later.some(
                  ({ sessionID, topics }) => sessionID === id && topics.includes(topic)
                ),
                shown: await session.frame(
                  kind === "replayed" ? OWN : WILD_SUBJECT,
                  `removed-${id}`
                ),
              }).toEqual({
                followed: kind === "wildcard" ? [WILD_BASE] : [],
                carriedLater: false,
                shown: 0,
              });
            },
            { transcripts: true, rows: true }
          );
        })()
    );

    test.each([
      ["the child live, and a new switch away", "live", "new"],
      ["the child ended before the switch, and a new switch away", "ended", "new"],
      ["the child live, and a resume switch away", "live", "resume"],
    ] as const)(
      "a topic a task subagent followed before its parent keeps the parent's own delivery clock across a switch away and back: %s",
      (_case, child, reason) =>
        inRow(() => {
          const query = `switch-child-clock-${child}-${reason}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              const { relay, target } = childRelay(id);
              const childSince = Date.now();
              await relay.subscribe(target, [CHILD]);
              await sixtySecondsOn(() => session.tool("envoy_subscribe", { topics: [CHILD] }));
              if (child === "ended") await relay.unsubscribe(target, [CHILD]);
              await session.host.switchTo(`${id}_b`, reason);
              await session.host.switchTo(id, "resume");
              await session.reconnect();
              expect({
                childEra: await session.frame(
                  CHILD,
                  `child-era-${id}`,
                  new Date(childSince + 30_000)
                ),
                parentEra: await session.frame(
                  CHILD,
                  `parent-era-${id}`,
                  new Date(childSince + 90_000)
                ),
              }).toEqual({ childEra: 0, parentEra: 1 });
            },
            { transcripts: true, rows: true, sessionFile: `/tmp/${id}.jsonl` }
          );
        })()
    );

    test.each([
      ["a delayed move to another role", "other"],
      ["a delayed claim of the same role", "same"],
      ["no move in flight (control)", "none"],
    ] as const)(
      "a role move answered after the session's hold continued into a fork leaves that hold with the fork: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `switch-late-move-${kind}`;
          const id = idOf(query);
          const next = `${id}_b`;
          return withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                const held = kind === "other" ? [ROLE_TOPIC] : [ROLE_TOPIC, NOTICE];
                if (kind !== "other") {
                  await subscribeLegionNotice(id, NOTICE, session.host.context, ROLE);
                }
                const claim = kind === "none" ? undefined : session.holdClaim();
                const moving =
                  kind === "none"
                    ? undefined
                    : session.tool("envoy_role_set", {
                        role: kind === "other" ? REVIEWER : ROLE,
                      });
                if (claim !== undefined) {
                  await until(
                    "the session's delayed claim at the listener",
                    rowProbe(() => claim.arrived())
                  );
                }
                const from = session.received.length;
                const forkClaim = kind === "none" ? session.holdClaim() : undefined;
                const switched = session.host.switchTo(next, undefined);
                await until(
                  "the fork's first registration",
                  rowProbe(() => registrationsOf(session, next, from).length > 0)
                );
                const heldForkClaim = forkClaim ?? session.holdClaim();
                claim?.release();
                await moving?.then(
                  () => undefined,
                  () => undefined
                );
                await until(
                  "the fork's claim at the listener",
                  rowProbe(() => heldForkClaim.arrived())
                );
                const reconnected = await session.reconnect();
                heldForkClaim.release();
                await switched;
                const followed = await session.followed();
                expect({
                  unsubscribedForFork: session.unsubscribes
                    .filter(({ sessionID }) => sessionID === next)
                    .flatMap(({ topics }) => topics),
                  carriedWhileForkClaims: reconnected
                    .filter(({ sessionID }) => sessionID === next)
                    .map(({ topics }) =>
                      [ROLE_TOPIC, NOTICE].filter((each) => topics.includes(each))
                    ),
                  followed: [ROLE_TOPIC, NOTICE, REVIEWS].filter((each) => followed.includes(each)),
                }).toEqual({
                  unsubscribedForFork: [],
                  carriedWhileForkClaims: [held],
                  followed: held,
                });
              },
              { transcripts: true }
            )
          );
        })()
    );

    test("a project refusal's registration sent again after the role moved carries the role the session holds then, not the role the refused send carried", () =>
      inRow(() =>
        withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
          withToolTopics(
            "refusal-retry-after-move",
            async (session) => {
              const id = session.host.context.sessionManager.getSessionId();
              await session.tool("envoy_role_set", { role: ROLE });
              const held = session.hold(OWN, () => "refused");
              const asking = session.tool("envoy_subscribe", { topics: [OWN] });
              await until(
                "the subscribe's registration at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const moving = session.tool("envoy_role_set", { role: REVIEWER });
              await until(
                "the old role's topic taken out at the listener",
                rowProbe(() => session.unsubscribed.includes(ROLE_TOPIC))
              );
              const from = session.received.length;
              held.release();
              await asking;
              await moving;
              await session.reconnect();
              const followed = await session.followed();
              expect({
                carriedOldRole: session.received
                  .slice(from)
                  .some(({ sessionID, topics }) => sessionID === id && topics.includes(ROLE_TOPIC)),
                followed: [ROLE_TOPIC, REVIEWS].filter((each) => followed.includes(each)),
              }).toEqual({ carriedOldRole: false, followed: [REVIEWS] });
            },
            { transcripts: true }
          )
        )
      )());

    test.each([
      ["a session that continues the hold", "continues"],
      ["a session whose transcript records another role (control)", "other"],
    ] as const)(
      "a held role's topics and plugin notices reach a session the host moved to with no session event from its first registration, when it is %s",
      (_case, kind) =>
        inRow(() => {
          const query = `switch-moved-hold-${kind}`;
          const id = idOf(query);
          const next = `${id}_b`;
          return withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                await subscribeLegionNotice(id, NOTICE, session.host.context, ROLE);
                const from = session.received.length;
                session.host.moveTo(next);
                await session.host.run(() => SESSION_HEARTBEAT_MS);
                await until(
                  "the moved-to session's registration",
                  rowProbe(() => registrationsOf(session, next, from).length > 0)
                );
                await settle();
                const registrations = registrationsOf(session, next, from);
                const carries = kind === "continues" ? [ROLE_TOPIC, NOTICE] : [];
                expect({
                  carrying: registrations.map((topics) =>
                    [ROLE_TOPIC, NOTICE].filter((each) => topics.includes(each))
                  ),
                }).toEqual({ carrying: registrations.map(() => carries) });
              },
              { transcripts: kind === "other" ? { [next]: [roleClaim(REVIEWER)] } : true }
            )
          );
        })()
    );

    const ignored = (promise: Promise<unknown> | undefined) =>
      promise?.then(
        () => undefined,
        () => undefined
      );

    test.each([
      ["a switch away and back while that read waits", "switch"],
      ["that read answered with no switch (undecided to followed)", "stay"],
      ["no registration while that read waits (control)", "control"],
    ] as const)(
      "a topic a session's first recovery has not decided keeps the delivery clock of its session file though a registration goes out while that recovery reads its row: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `fate-undecided-registered-${kind}`;
          const id = idOf(query);
          const fileClock = Date.now() - 120_000;
          return withEnvoyTimings(SHORT_PASSES, () =>
            withToolTopics(
              query,
              async (session) => {
                const read = Promise.withResolvers<void>();
                try {
                  session.answerReads(id, [agent(id), OWN], read.promise);
                  const reading = readOf(session, id);
                  const starting = session.host.start();
                  await reading();
                  await settle();
                  if (kind !== "control") {
                    await session.tool("envoy_subscribe", { topics: [LATER] });
                  }
                  if (kind === "switch") {
                    const switched = session.host.switchTo(`${id}_b`, "new");
                    await settle();
                    read.resolve();
                    await switched;
                    await starting;
                    session.answerReads(id, [agent(id), OWN]);
                  } else {
                    read.resolve();
                    await starting;
                  }
                } finally {
                  read.resolve();
                }
                const got = await sixtySecondsOn(async () => {
                  if (kind === "switch") await session.host.switchTo(id, "resume");
                  await session.reconnect();
                  return {
                    followed: (await session.followed()).includes(OWN),
                    between: await session.frame(
                      OWN,
                      `undecided-between-${id}`,
                      new Date(fileClock + 60_000)
                    ),
                    before: await session.frame(
                      OWN,
                      `undecided-before-${id}`,
                      new Date(fileClock - 60_000)
                    ),
                  };
                });
                expect(got).toEqual({ followed: true, between: 1, before: 0 });
              },
              {
                transcripts: {
                  [id]: [...recorded([agent(id), OWN]), consumerState(id, { [OWN]: fileClock })],
                },
                rows: true,
                started: false,
              }
            )
          );
        })()
    );

    test(
      "a topic a session's first recovery has not decided stays out of its follows once the session unsubscribes it while that recovery reads its row (undecided to excluded)",
      inRow(() => {
        const query = "fate-undecided-unsubscribed";
        const id = idOf(query);
        const fileClock = Date.now() - 120_000;
        return withEnvoyTimings(SHORT_PASSES, () =>
          withToolTopics(
            query,
            async (session) => {
              const read = Promise.withResolvers<void>();
              try {
                session.answerReads(id, [agent(id), OWN], read.promise);
                const reading = readOf(session, id);
                const starting = session.host.start();
                await reading();
                await settle();
                await session.tool("envoy_unsubscribe", { topics: [OWN] });
                read.resolve();
                await starting;
              } finally {
                read.resolve();
              }
              const later = await session.reconnect();
              expect({
                followed: (await session.followed()).includes(OWN),
                carried: later.some(({ topics }) => topics.includes(OWN)),
                shown: await session.frame(OWN, `undecided-unsubscribed-${id}`),
              }).toEqual({ followed: false, carried: false, shown: 0 });
            },
            {
              transcripts: {
                [id]: [...recorded([agent(id), OWN]), consumerState(id, { [OWN]: fileClock })],
              },
              rows: true,
              started: false,
            }
          )
        );
      })
    );

    test.each([
      ["a topic only a task subagent followed", "child"],
      ["a topic a task subagent was still leaving when the host left", "leaving"],
      ["a topic the parent followed too (control)", "parent"],
    ] as const)(
      "a topic only a task subagent of the session followed stays out of the session's own follows when a return's row read holds it: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `fate-child-only-${kind}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              const { relay, target } = childRelay(id);
              session.host.dropWrites(() => true);
              await relay.subscribe(target, [CHILD]);
              if (kind === "parent") await session.tool("envoy_subscribe", { topics: [CHILD] });
              if (kind === "leaving") {
                const held = session.hold(agent(id));
                const holding = session.reconnect();
                await until(
                  "a registration of the session at the listener",
                  rowProbe(() => held.at() >= 0)
                );
                const leaving = ignored(relay.unsubscribe(target, [CHILD]));
                await settle();
                const switched = session.host.switchTo(`${id}_b`, "new");
                await settle();
                held.release();
                await switched;
                await holding;
                await leaving;
              } else {
                await session.host.switchTo(`${id}_b`, "new");
              }
              session.host.dropWrites();
              session.answerReads(id, "row");
              await session.host.switchTo(id, "resume");
              const later = await session.reconnect();
              const parent = kind === "parent";
              expect({
                followed: (await session.followed()).includes(CHILD),
                carried: later.some(({ topics }) => topics.includes(CHILD)),
                shown: await session.frame(CHILD, `child-only-${id}`),
              }).toEqual({ followed: parent, carried: parent, shown: parent ? 1 : 0 });
            },
            { transcripts: true, rows: true, sessionFile: `/tmp/${id}.jsonl` }
          );
        })()
    );

    test.each([
      ["it names the topic (followed to excluded)", OWN],
      ["it names a topic the registration did not carry (control)", OTHER],
    ] as const)(
      "a refusal answered after the host left the session keeps the topic it names out of that session's recovery on its return, with no notice: %s",
      (_case, named) =>
        inRow(() => {
          const query = `fate-refused-away-${named === OWN ? "own" : "other"}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              await session.tool("envoy_subscribe", { topics: [OWN] });
              const held = session.hold(OWN, () =>
                Response.json(projectRefusal([named], "topic_not_in_project"), { status: 403 })
              );
              const holding = session.reconnect();
              await until(
                "the session's registration of its topic at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const switched = session.host.switchTo(`${id}_b`, "new");
              await settle();
              held.release();
              await switched;
              await holding;
              const back = session.received.length;
              await session.host.switchTo(id, "resume");
              await session.reconnect();
              const kept = named !== OWN;
              expect({
                carriedOnReturn: registrationsOf(session, id, back).some((topics) =>
                  topics.includes(OWN)
                ),
                followed: (await session.followed()).includes(OWN),
                noticed: session.notices(OWN),
              }).toEqual({ carriedOnReturn: kept, followed: kept, noticed: 0 });
            },
            { transcripts: true, rows: true }
          );
        })()
    );

    test.each([
      ["it unsubscribed", "unsubscribed"],
      ["a refusal answered while it was away named", "refused"],
      ["only its task subagent followed", "child"],
    ] as const)(
      "a topic the session's own subscribe follows again after %s is followed, registered and shown (excluded to followed)",
      (_case, reason) =>
        inRow(() => {
          const query = `fate-excluded-followed-${reason}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              if (reason === "child") {
                const { relay, target } = childRelay(id);
                session.host.dropWrites(() => true);
                await relay.subscribe(target, [OWN]);
                await session.host.switchTo(`${id}_b`, "new");
                session.host.dropWrites();
                await session.host.switchTo(id, "resume");
              } else {
                await session.tool("envoy_subscribe", { topics: [OWN] });
                if (reason === "unsubscribed") {
                  await session.tool("envoy_unsubscribe", { topics: [OWN] });
                } else {
                  const held = session.hold(OWN, () => "refused");
                  const holding = session.reconnect();
                  await until(
                    "the session's registration of its topic at the listener",
                    rowProbe(() => held.at() >= 0)
                  );
                  const switched = session.host.switchTo(`${id}_b`, "new");
                  await settle();
                  held.release();
                  await switched;
                  await holding;
                  await session.host.switchTo(id, "resume");
                }
              }
              const answered = await session.tool("envoy_subscribe", { topics: [OWN] });
              const later = await session.reconnect();
              expect({
                added: answered.details.added,
                followed: (await session.followed()).includes(OWN),
                carried: later.some(({ topics }) => topics.includes(OWN)),
                shown: await session.frame(OWN, `excluded-followed-${id}`),
              }).toEqual({ added: [OWN], followed: true, carried: true, shown: 1 });
            },
            { transcripts: true, rows: true, sessionFile: `/tmp/${id}.jsonl` }
          );
        })()
    );

    test.each([
      [
        "its base unsubscribed while the session keeps the wildcard, then a switch away and back",
        "base",
      ],
      ["its base unsubscribed while the session keeps the wildcard, with no switch", "stay"],
      ["nothing unsubscribed, then a switch away and back (control)", "none"],
    ] as const)(
      "a wildcard the session follows is registered and matched without a base it unsubscribed: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `fate-wildcard-base-${kind}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              await session.tool("envoy_subscribe", { topics: [WILD] });
              if (kind !== "none") {
                await session.tool("envoy_unsubscribe", { topics: [WILD_BASE] });
              }
              const from = session.received.length;
              if (kind !== "stay") {
                await session.host.switchTo(`${id}_b`, "new");
                await session.host.switchTo(id, "resume");
              }
              await session.reconnect();
              const onReturn = registrationsOf(session, id, from);
              const kept = kind === "none";
              expect({
                carriedBase: onReturn.some((topics) => topics.includes(WILD_BASE)),
                carriedWildcard: onReturn.every((topics) => topics.includes(WILD)),
                baseShown: await session.frame(WILD_BASE, `wildcard-base-${id}`),
                wildcardShown: await session.frame(WILD_SUBJECT, `wildcard-subject-${id}`),
              }).toEqual({
                carriedBase: kept,
                carriedWildcard: true,
                baseShown: kept ? 1 : 0,
                wildcardShown: 1,
              });
            },
            { transcripts: true, rows: true }
          );
        })()
    );

    test(
      "a role move answered after the host left the session and came back to it leaves the returned session's hold alone",
      inRow(() => {
        const query = "switch-late-move-return";
        const id = idOf(query);
        const next = `${id}_b`;
        return withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
          withToolTopics(
            query,
            async (session) => {
              await session.tool("envoy_role_set", { role: ROLE });
              const claim = session.holdClaim();
              const moving = ignored(session.tool("envoy_role_set", { role: REVIEWER }));
              await until(
                "the session's delayed claim at the listener",
                rowProbe(() => claim.arrived())
              );
              const from = session.received.length;
              const forked = ignored(session.host.switchTo(next, undefined));
              await until(
                "the fork's first registration",
                rowProbe(() => registrationsOf(session, next, from).length > 0)
              );
              const returned = ignored(session.host.switchTo(id, "resume"));
              await settle();
              const unsubscribedBefore = session.unsubscribes.length;
              claim.release();
              await moving;
              await forked;
              await returned;
              const reconnected = await session.reconnect();
              const followed = await session.followed();
              expect({
                unsubscribedForReturn: session.unsubscribes
                  .slice(unsubscribedBefore)
                  .filter(({ sessionID }) => sessionID === id)
                  .flatMap(({ topics }) => topics),
                carried: reconnected
                  .filter(({ sessionID }) => sessionID === id)
                  .map(({ topics }) =>
                    [ROLE_TOPIC, REVIEWS].filter((each) => topics.includes(each))
                  ),
                followed: [ROLE_TOPIC, REVIEWS].filter((each) => followed.includes(each)),
              }).toEqual({
                unsubscribedForReturn: [`notifications.role.${REVIEWER}`],
                carried: [[ROLE_TOPIC]],
                followed: [ROLE_TOPIC],
              });
            },
            { transcripts: true }
          )
        );
      })
    );

    test(
      "a task subagent's subscription whose registration fails takes back only what it staged, so a later subscription to the same topic keeps it",
      inRow(() => {
        const query = "child-rollback-own";
        const id = idOf(query);
        return withToolTopics(
          query,
          async (session) => {
            const { relay, target } = childRelay(id);
            let attempts = 0;
            const answer = () => (++attempts <= LISTENER_CALL_ATTEMPTS ? "unavailable" : "accept");
            const held = session.hold(CHILD, answer);
            session.answerAll(CHILD, answer);
            const first = relay.subscribe(target, [CHILD]).then(
              () => "subscribed",
              () => "failed"
            );
            await until(
              "the first subscription's registration at the listener",
              rowProbe(() => held.at() >= 0)
            );
            const second = relay.subscribe(target, [CHILD]);
            await settle();
            held.release();
            const firstOutcome = await first;
            const answered = await second;
            const later = await session.reconnect();
            expect({
              firstOutcome,
              refused: answered.refused,
              kept: target.topics.has(CHILD),
              carried: later.some(({ topics }) => topics.includes(CHILD)),
            }).toEqual({ firstOutcome: "failed", refused: [], kept: true, carried: true });
          },
          { transcripts: true, rows: true, sessionFile: `/tmp/${id}.jsonl` }
        );
      })
    );

    test.each([
      ["the first is accepted and the second is not", "accept", "subscribed", true],
      ["neither is accepted (control)", "unavailable", "failed", false],
    ] as const)(
      "two overlapping subscriptions of a task subagent to one topic keep it while one of them was accepted: %s",
      (_case, first, firstOutcome, kept) =>
        inRow(() => {
          const query = `child-overlap-${first}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              const { relay, target } = childRelay(id);
              const held = session.hold(CHILD, () => first);
              session.answerAll(CHILD, "unavailable");
              const outcome = (subscribing: Promise<unknown>) =>
                subscribing.then(
                  () => "subscribed",
                  () => "failed"
                );
              const firstSubscription = outcome(relay.subscribe(target, [CHILD]));
              await until(
                "the first subscription's registration at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const secondSubscription = outcome(relay.subscribe(target, [CHILD]));
              await settle();
              held.release();
              expect({
                first: await firstSubscription,
                second: await secondSubscription,
                kept: target.topics.has(CHILD),
              }).toEqual({ first: firstOutcome, second: "failed", kept });
            },
            { transcripts: true, rows: true, sessionFile: `/tmp/${id}.jsonl` }
          );
        })()
    );

    test.each([
      ["the listener refuses the topic from then on", "refused"],
      ["the listener keeps accepting it (control)", "accept"],
    ] as const)(
      "a registration of a session whose request the client gave up on at its deadline, so the session the host switched to could register, decides nothing; the return carries its topic, and %s",
      (_case, answer) =>
        inRow(() => {
          const query = `late-answer-abandoned-${answer}`;
          const id = idOf(query);
          const next = `${id}_b`;
          return withToolTopics(
            query,
            async (session) => {
              await session.tool("envoy_subscribe", { topics: [OWN] });
              const held = session.hold(OWN, () => answer, "abandons");
              const holding = ignored(session.reconnect());
              await until(
                "the session's registration of its topic at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const from = session.host.sent.length;
              const switched = session.host.switchTo(next, "new");
              await until(
                "an accepted registration of the session switched to",
                rowProbe(() =>
                  session.host.sent
                    .slice(from)
                    .some(({ sessionID, accepted }) => sessionID === next && accepted)
                )
              );
              if (answer === "refused") session.answerAll(OWN, "refused");
              held.release();
              await switched;
              await holding;
              await settle();
              const abandoned = held.abandoned();
              const quiet = session.notices(OWN);
              const back = session.received.length;
              await session.host.switchTo(id, "resume");
              await session.reconnect();
              const refused = answer === "refused";
              expect({
                abandoned,
                quiet,
                carriedOnReturn: registrationsOf(session, id, back).some((topics) =>
                  topics.includes(OWN)
                ),
                followed: (await session.followed()).includes(OWN),
                noticed: session.notices(OWN),
              }).toEqual({
                abandoned: true,
                quiet: 0,
                carriedOnReturn: true,
                followed: !refused,
                noticed: refused ? 1 : 0,
              });
            },
            { transcripts: true, rows: true }
          );
        })()
    );

    const ROLE_SUBJECT = "notifications.slack.T1.C0ALERTS.message";

    test.each([
      ["a switch away and back while that read waits", "switch"],
      ["no switch (control)", "stay"],
    ] as const)(
      "a topic of the session's recorded role keeps the delivery clock of its session file while the start reads the role's holder: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `role-clock-holder-read-${kind}`;
          const id = idOf(query);
          const fileClock = Date.now() - 120_000;
          return withRoleTopic(() =>
            withEnvoyTimings(SHORT_PASSES, () =>
              withToolTopics(
                query,
                async (session) => {
                  const read = session.holdRoleRead();
                  const starting = ignored(session.host.start());
                  await until(
                    "the start's read of the role's holder",
                    rowProbe(() => read.arrived())
                  );
                  if (kind === "switch") {
                    const switched = session.host.switchTo(`${id}_b`, "new");
                    await settle();
                    read.release();
                    await switched;
                  } else {
                    read.release();
                  }
                  await starting;
                  const got = await sixtySecondsOn(async () => {
                    if (kind === "switch") await session.host.switchTo(id, "resume");
                    await session.reconnect();
                    return {
                      followed: (await session.followed()).includes(ROLE_TOPIC),
                      between: await session.frame(
                        ROLE_SUBJECT,
                        `role-clock-${id}`,
                        new Date(fileClock + 60_000)
                      ),
                    };
                  });
                  expect(got).toEqual({ followed: true, between: 1 });
                },
                {
                  transcripts: {
                    [id]: [roleClaim(ROLE), consumerState(id, { [ROLE_TOPIC]: fileClock })],
                  },
                  unheldRoles: true,
                  started: false,
                }
              )
            )
          );
        })()
    );

    test(
      "a topic a session's first recovery has not decided, unsubscribed while that recovery reads its row, leaves the listener's row and the session file's record",
      inRow(() => {
        const query = "undecided-unsubscribed-stored";
        const id = idOf(query);
        const fileClock = Date.now() - 120_000;
        return withEnvoyTimings(SHORT_PASSES, () =>
          withToolTopics(
            query,
            async (session) => {
              const read = Promise.withResolvers<void>();
              let removed: unknown;
              try {
                session.answerReads(id, [agent(id), OWN], read.promise);
                const reading = readOf(session, id);
                const starting = session.host.start();
                await reading();
                await settle();
                removed = (await session.tool("envoy_unsubscribe", { topics: [OWN] })).details
                  .removed;
                read.resolve();
                await starting;
              } finally {
                read.resolve();
              }
              await session.reconnect();
              expect({
                removed,
                unsubscribed: session.unsubscribed.includes(OWN),
                recorded: session.recorded().includes(OWN),
              }).toEqual({ removed: [OWN], unsubscribed: true, recorded: false });
            },
            {
              transcripts: {
                [id]: [...recorded([agent(id), OWN]), consumerState(id, { [OWN]: fileClock })],
              },
              rows: true,
              started: false,
            }
          )
        );
      })
    );

    test.each([
      ["refused, naming the topic", "refused"],
      ["accepted (control)", "accept"],
    ] as const)(
      "a registration answered after the session unsubscribed its topic and subscribed it again decides only the follow it carried: %s",
      (_case, answer) =>
        inRow(() => {
          const query = `late-answer-refollowed-${answer}`;
          return withToolTopics(
            query,
            async (session) => {
              await session.tool("envoy_subscribe", { topics: [OWN] });
              const held = session.hold(OWN, () => answer);
              const holding = ignored(session.reconnect());
              await until(
                "the session's registration of its topic at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const unsubscribing = ignored(session.tool("envoy_unsubscribe", { topics: [OWN] }));
              await settle();
              const subscribing = session.tool("envoy_subscribe", { topics: [OWN] });
              await settle();
              held.release();
              await holding;
              await unsubscribing;
              const answered = await subscribing;
              const later = await session.reconnect();
              expect({
                added: answered.details.added,
                followed: (await session.followed()).includes(OWN),
                carried: later.some(({ topics }) => topics.includes(OWN)),
                noticed: session.notices(OWN),
              }).toEqual({ added: [OWN], followed: true, carried: true, noticed: 0 });
            },
            { transcripts: true, rows: true }
          );
        })()
    );

    test.each([
      ["the host moved to another session with no session event", "moved"],
      ["the host stayed (control)", "stay"],
    ] as const)(
      "a subscribe tool's registration accepted while %s is written to the session file once the host is back on it",
      (_case, kind) =>
        inRow(() => {
          const query = `host-move-accepted-${kind}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              const held = session.hold(OWN);
              const subscribing = session.tool("envoy_subscribe", { topics: [OWN] });
              await until(
                "the tool's registration at the listener",
                rowProbe(() => held.at() >= 0)
              );
              if (kind === "moved") session.host.moveTo(`${id}_b`);
              held.release();
              await subscribing;
              await settle();
              session.host.moveTo(id);
              await session.host.run(() => SESSION_HEARTBEAT_MS);
              await settle();
              expect({ recorded: session.recorded().includes(OWN) }).toEqual({ recorded: true });
            },
            { transcripts: true }
          );
        })()
    );

    test.each([
      ["the host moved to another session with no session event", "moved"],
      ["the host stayed (control)", "stay"],
    ] as const)(
      "a refusal of a session's topic answered while %s tells the session only while the host is on it",
      (_case, kind) =>
        inRow(() => {
          const query = `host-move-refused-${kind}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              await session.tool("envoy_subscribe", { topics: [OWN] });
              const held = session.hold(OWN, () => "refused");
              const holding = ignored(session.reconnect());
              await until(
                "the session's registration of its topic at the listener",
                rowProbe(() => held.at() >= 0)
              );
              const notes = session.host.notes.length;
              if (kind === "moved") session.host.moveTo(`${id}_b`);
              held.release();
              await holding;
              await settle();
              const warned = session.host.notes
                .slice(notes)
                .some(({ message }) => message.includes("the listener refused"));
              session.host.moveTo(id);
              await session.host.run(() => SESSION_HEARTBEAT_MS);
              await settle();
              const told = kind === "stay";
              expect({
                warned,
                followed: (await session.followed()).includes(OWN),
                noticed: session.notices(OWN),
              }).toEqual({ warned: told, followed: false, noticed: told ? 1 : 0 });
            },
            { transcripts: true }
          );
        })()
    );

    test.each([
      ["only the read its role decision makes holds it", "middle"],
      ["the return's first read holds it (control)", "first"],
    ] as const)(
      "a topic the listener wrote and then answered 503 for is settled on a return by whichever read of the session's row holds it: %s",
      (_case, known) =>
        inRow(() => {
          const query = `row-read-settles-${known}`;
          const id = idOf(query);
          return withToolTopics(
            query,
            async (session) => {
              session.answerAll(OWN, "written");
              await session.tool("envoy_subscribe", { topics: [OWN] });
              await session.host.switchTo(`${id}_b`, "new");
              let reads = 0;
              const holding = known === "first" ? 1 : LISTENER_CALL_ATTEMPTS + 1;
              session.answerReads(id, () => {
                reads += 1;
                return reads === holding ? "row" : "unknown";
              });
              await session.host.switchTo(id, "resume");
              await settle();
              expect({
                read: reads >= holding,
                recorded: session.recorded().includes(OWN),
              }).toEqual({ read: true, recorded: true });
            },
            { transcripts: true, rows: true }
          );
        })()
    );

    const claimedByItself = (sessionID: string, role: string) =>
      Response.json(
        { error: `role ${role} is held by ${sessionID}`, role, holder: sessionID },
        { status: 409 }
      );

    test.each([
      ["the held role's configured topic, with the hold continuing into a fork and back", "topic"],
      ["a plugin notice of the hold, with the hold continuing into a fork and back", "notice"],
      [
        "the configured topic of a role the session opened but does not hold, left and come back to",
        "unheld",
      ],
      [
        "the held role's configured topic after the hold ended at a switch away and the session claimed the role again on its return (control)",
        "ended",
      ],
    ] as const)(
      "a role's subject keeps the delivery clock of the session that opened it until a decision rules it out: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `role-clock-moved-${kind}`;
          const id = idOf(query);
          const next = `${id}_b`;
          const [topic, subject] =
            kind === "notice" ? [NOTICE, NOTICE] : [ROLE_TOPIC, ROLE_SUBJECT];
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                const openedAt = Date.now();
                if (kind === "unheld") {
                  session.answerClaims(claimedByItself);
                  await session.host.start();
                } else {
                  await session.tool("envoy_role_set", { role: ROLE });
                }
                if (kind === "notice") {
                  await subscribeLegionNotice(id, NOTICE, session.host.context, ROLE);
                }
                await session.host.switchTo(
                  next,
                  kind === "topic" || kind === "notice" ? undefined : "new"
                );
                const got = await sixtySecondsOn(async () => {
                  await session.host.switchTo(id, "resume");
                  await session.reconnect();
                  return {
                    followed: (await session.followed()).includes(topic),
                    between: await session.frame(
                      subject,
                      `role-clock-moved-${id}`,
                      new Date(openedAt + 30_000)
                    ),
                  };
                });
                expect(got).toEqual({ followed: true, between: kind === "ended" ? 0 : 1 });
              },
              kind === "unheld"
                ? { transcripts: { [id]: [roleClaim(ROLE)] }, unheldRoles: true, started: false }
                : { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["the hold continues into a fork and comes back", "continues"],
      ["the session opened the role without holding it, and the host left and came back", "unheld"],
      ["the role ended and was claimed again (control)", "ended"],
    ] as const)(
      "a role's configured topic the listener refused is registered again by a claim of the role, never by an automatic reopening: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `role-refused-moved-${kind}`;
          const id = idOf(query);
          const next = `${id}_b`;
          return withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
            withToolTopics(
              query,
              async (session) => {
                session.answerAll(ROLE_TOPIC, "refused");
                if (kind === "unheld") {
                  session.answerClaims(claimedByItself);
                  await session.host.start();
                } else {
                  await session.tool("envoy_role_set", { role: ROLE });
                }
                const refusedOnce = session.notices(ROLE_TOPIC);
                const from = session.received.length;
                if (kind === "ended") {
                  await session.tool("envoy_role_set", { role: REVIEWER });
                  await session.tool("envoy_role_set", { role: ROLE });
                } else {
                  await session.host.switchTo(next, kind === "unheld" ? "new" : undefined);
                  await session.host.switchTo(id, "resume");
                }
                await session.reconnect();
                const again = kind === "ended";
                expect({
                  refusedOnce,
                  carriedAgain: session.received
                    .slice(from)
                    .some(({ topics }) => topics.includes(ROLE_TOPIC)),
                  followed: (await session.followed()).includes(ROLE_TOPIC),
                  noticed: session.notices(ROLE_TOPIC),
                }).toEqual({
                  refusedOnce: 1,
                  carriedAgain: again,
                  followed: false,
                  noticed: again ? 2 : 1,
                });
              },
              kind === "unheld"
                ? { transcripts: { [id]: [roleClaim(ROLE)] }, unheldRoles: true, started: false }
                : { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["the first read of its row fails", "unknown"],
      ["the first read of its row answers a row without it (control)", "known"],
    ] as const)(
      "a topic only the session file's delivery clocks name keeps that clock while no read has decided it, so a later recovery that follows it shows a frame stored since: %s",
      (_case, first) =>
        inRow(() => {
          const query = `undecided-unread-${first}`;
          const id = idOf(query);
          const fileClock = Date.now() - 120_000;
          return withToolTopics(
            query,
            async (session) => {
              session.host.dropWrites((customType) => customType === CONSUMER_STATE_ENTRY);
              session.answerReads(id, first === "unknown" ? "unknown" : [agent(id)]);
              await session.host.start();
              await session.host.switchTo(`${id}_b`, "new");
              session.answerReads(id, [agent(id), OWN]);
              const got = await sixtySecondsOn(async () => {
                await session.host.switchTo(id, "resume");
                await session.reconnect();
                return {
                  followed: (await session.followed()).includes(OWN),
                  between: await session.frame(
                    OWN,
                    `unread-between-${id}`,
                    new Date(fileClock + 60_000)
                  ),
                  before: await session.frame(
                    OWN,
                    `unread-before-${id}`,
                    new Date(fileClock - 60_000)
                  ),
                };
              });
              expect(got).toEqual({
                followed: true,
                between: first === "unknown" ? 1 : 0,
                before: 0,
              });
            },
            { transcripts: { [id]: [consumerState(id, { [OWN]: fileClock })] }, started: false }
          );
        })()
    );

    test.each([
      ["the first read of the role's holder fails", "unknown"],
      ["the first read of the role's holder names another session (control)", "other"],
    ] as const)(
      "a topic of the session's recorded role keeps the delivery clock of its session file while no read of the role's holder has decided it, so a later opening of the role shows a frame stored since: %s",
      (_case, first) =>
        inRow(() => {
          const query = `role-clock-unread-${first}`;
          const id = idOf(query);
          const fileClock = Date.now() - 120_000;
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                session.host.dropWrites((customType) => customType === CONSUMER_STATE_ENTRY);
                session.answerClaims(claimedByItself);
                session.answerRoleReads(first === "unknown" ? "unknown" : { holder: "ses_other" });
                await session.host.start();
                await session.host.switchTo(`${id}_b`, "new");
                session.answerRoleReads("unheld");
                const got = await sixtySecondsOn(async () => {
                  await session.host.switchTo(id, "resume");
                  await session.reconnect();
                  return {
                    followed: (await session.followed()).includes(ROLE_TOPIC),
                    between: await session.frame(
                      ROLE_SUBJECT,
                      `role-unread-${id}`,
                      new Date(fileClock + 60_000)
                    ),
                  };
                });
                expect(got).toEqual({ followed: true, between: first === "unknown" ? 1 : 0 });
              },
              {
                transcripts: {
                  [id]: [roleClaim(ROLE), consumerState(id, { [ROLE_TOPIC]: fileClock })],
                },
                started: false,
              }
            )
          );
        })()
    );

    test.each([
      ["the hold continued into a fork while a claim of the role waited", "fork"],
      ["the host stayed (control)", "stay"],
    ] as const)(
      "a plugin notice asked for while a claim of the held role waits is registered by the session that holds the role: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `notice-waits-${kind}`;
          const id = idOf(query);
          const holder = kind === "fork" ? `${id}_b` : id;
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                const claim = session.holdClaim();
                const claiming = ignored(session.tool("envoy_role_set", { role: ROLE }));
                await until(
                  "the claim of the held role at the listener",
                  rowProbe(() => claim.arrived())
                );
                const noticing = subscribeLegionNotice(id, NOTICE, session.host.context, ROLE).then(
                  () => "subscribed",
                  (error: unknown) => String(error)
                );
                await settle();
                const from = session.received.length;
                const switched =
                  kind === "fork" ? ignored(session.host.switchTo(holder, undefined)) : undefined;
                if (switched !== undefined) {
                  await until(
                    "the fork's first registration",
                    rowProbe(() => registrationsOf(session, holder, from).length > 0)
                  );
                }
                claim.release();
                await claiming;
                await switched;
                const outcome = await noticing;
                const later = session.received.length;
                await session.reconnect();
                expect({
                  outcome,
                  carried: registrationsOf(session, holder, later).map((topics) =>
                    topics.includes(NOTICE)
                  ),
                  followed: (await session.followed()).includes(NOTICE),
                }).toEqual({ outcome: "subscribed", carried: [true], followed: true });
              },
              { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["the hold continued into a fork before the registration failed", "fork"],
      ["the host stayed (control)", "stay"],
    ] as const)(
      "a plugin notice whose registration fails leaves the record of the session that holds the role without it, so the hold can move to another role: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `notice-failed-${kind}`;
          const id = idOf(query);
          const holder = kind === "fork" ? `${id}_b` : id;
          return withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                const held = session.hold(NOTICE, () => "unavailable");
                const answerAgain = session.answerAll(NOTICE, "unavailable");
                const noticing = subscribeLegionNotice(id, NOTICE, session.host.context, ROLE).then(
                  () => "subscribed",
                  () => "failed"
                );
                await until(
                  "the notice's registration at the listener",
                  rowProbe(() => held.at() >= 0)
                );
                if (kind === "fork") {
                  const switched = ignored(session.host.switchTo(holder, undefined));
                  await settle();
                  held.release();
                  await switched;
                } else {
                  held.release();
                }
                const outcome = await noticing;
                answerAgain();
                const from = session.received.length;
                await session.reconnect();
                const moved = await session.tool("envoy_role_set", { role: REVIEWER }).then(
                  () => "moved",
                  (error: unknown) => String(error)
                );
                expect({
                  outcome,
                  carried: registrationsOf(session, holder, from).some((topics) =>
                    topics.includes(NOTICE)
                  ),
                  followed: (await session.followed()).includes(NOTICE),
                  moved,
                }).toEqual({ outcome: "failed", carried: false, followed: false, moved: "moved" });
              },
              { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["the first read of the role's holder fails", "unknown", 1],
      ["the first read of the role's holder names another session (control)", "other", 0],
    ] as const)(
      "a topic of the session's recorded role that its row holds keeps the delivery clock of its session file through the check of the role's topics while no read of the role's holder has decided it: %s",
      (_case, first, between) =>
        inRow(() => {
          const query = `role-clock-row-${first}`;
          const id = idOf(query);
          const fileClock = Date.now() - 120_000;
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                session.host.dropWrites((customType) => customType === CONSUMER_STATE_ENTRY);
                session.answerReads(id, [agent(id), ROLE_TOPIC]);
                session.answerClaims(claimedByItself);
                session.answerRoleReads(first === "unknown" ? "unknown" : { holder: "ses_other" });
                await session.host.start();
                const checked = session.unsubscribes.some(
                  ({ sessionID, topics }) => sessionID === id && topics.includes(ROLE_TOPIC)
                );
                await session.host.switchTo(`${id}_b`, "new");
                session.answerReads(id, [agent(id)]);
                session.answerRoleReads("unheld");
                const got = await sixtySecondsOn(async () => {
                  await session.host.switchTo(id, "resume");
                  await session.reconnect();
                  return {
                    followed: (await session.followed()).includes(ROLE_TOPIC),
                    between: await session.frame(
                      ROLE_SUBJECT,
                      `role-clock-row-${id}`,
                      new Date(fileClock + 60_000)
                    ),
                  };
                });
                expect({ checked, ...got }).toEqual({ checked: true, followed: true, between });
              },
              {
                transcripts: {
                  [id]: [roleClaim(ROLE), consumerState(id, { [ROLE_TOPIC]: fileClock })],
                },
                started: false,
              }
            )
          );
        })()
    );

    test.each([
      ["the session file records a removal of it", true, 0],
      ["the session file records no removal of it (control)", false, 1],
    ] as const)(
      "a topic only the session file's delivery clocks name, while the first read of the session's row fails, shows a frame only while no record rules it out: %s",
      (_case, removed, shown) =>
        inRow(() => {
          const query = `undecided-removal-${removed ? "recorded" : "none"}`;
          const id = idOf(query);
          const fileClock = Date.now() - 120_000;
          return withToolTopics(
            query,
            async (session) => {
              session.answerReads(id, "unknown");
              await session.host.start();
              expect(await session.frame(OWN, `undecided-removal-${id}`)).toBe(shown);
            },
            {
              transcripts: {
                [id]: [
                  consumerState(id, { [OWN]: fileClock }),
                  {
                    type: "custom",
                    customType: REPLAY_STATE_ENTRY,
                    data: { topics: [agent(id)], ...(removed ? { unfollowed: [OWN] } : {}) },
                  },
                ],
              },
              started: false,
            }
          );
        })()
    );

    test.each([
      ["the fork moved the hold to another role before the host came back", "moved", 0],
      ["the fork kept the hold (control)", "kept", 1],
    ] as const)(
      "a held role's configured topic keeps the delivery clock of the session that opened it, across a fork the hold continued into, only while that hold lasts: %s",
      (_case, kind, between) =>
        inRow(() => {
          const query = `role-clock-hold-${kind}`;
          const id = idOf(query);
          return withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
            withToolTopics(
              query,
              async (session) => {
                const openedAt = Date.now();
                await session.tool("envoy_role_set", { role: ROLE });
                await session.host.switchTo(`${id}_b`, undefined);
                if (kind === "moved") await session.tool("envoy_role_set", { role: REVIEWER });
                session.answerRoleReads("unheld");
                const got = await sixtySecondsOn(async () => {
                  await session.host.switchTo(id, "resume");
                  await session.reconnect();
                  return {
                    followed: (await session.followed()).includes(ROLE_TOPIC),
                    between: await session.frame(
                      ROLE_SUBJECT,
                      `role-clock-hold-${id}`,
                      new Date(openedAt + 30_000)
                    ),
                  };
                });
                expect(got).toEqual({ followed: true, between });
              },
              { transcripts: true }
            )
          );
        })()
    );

    test.each([
      [
        "the fork moved the hold to another role, and the listener allows the topic by then",
        "moved",
        { carried: true, followed: true, noticed: 1 },
      ],
      [
        "the fork kept the hold, and the listener allows the topic by then (control)",
        "kept",
        { carried: false, followed: false, noticed: 1 },
      ],
    ] as const)(
      "a role's configured topic refused for one hold is followed again only by a claim of the role after that hold ended: %s",
      (_case, kind, want) =>
        inRow(() => {
          const query = `role-refused-reclaimed-${kind}`;
          const id = idOf(query);
          return withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
            withToolTopics(
              query,
              async (session) => {
                const refusing = session.answerAll(ROLE_TOPIC, "refused");
                await session.tool("envoy_role_set", { role: ROLE });
                await session.host.switchTo(`${id}_b`, undefined);
                if (kind === "moved") await session.tool("envoy_role_set", { role: REVIEWER });
                refusing();
                session.answerRoleReads("unheld");
                const from = session.received.length;
                await session.host.switchTo(id, "resume");
                await session.reconnect();
                expect({
                  carried: registrationsOf(session, id, from).some((topics) =>
                    topics.includes(ROLE_TOPIC)
                  ),
                  followed: (await session.followed()).includes(ROLE_TOPIC),
                  noticed: session.notices(ROLE_TOPIC),
                }).toEqual(want);
              },
              { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["the session the hold continues into follows the notice's topic itself", true],
      ["the session the hold continues into does not follow it (control)", false],
    ] as const)(
      "a plugin notice whose registration fails after its hold continued into another session takes back only its own mark there: %s",
      (_case, own) =>
        inRow(() => {
          const query = `notice-failed-own-${own ? "followed" : "none"}`;
          const id = idOf(query);
          const holder = `${id}_b`;
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                const held = session.hold(NOTICE, () => "unavailable");
                const answerAgain = session.answerAll(NOTICE, "unavailable");
                const noticing = subscribeLegionNotice(id, NOTICE, session.host.context, ROLE).then(
                  () => "subscribed",
                  () => "failed"
                );
                await until(
                  "the notice's registration at the listener",
                  rowProbe(() => held.at() >= 0)
                );
                const switched = ignored(session.host.switchTo(holder, "resume"));
                await settle();
                held.release();
                await switched;
                const outcome = await noticing;
                answerAgain();
                const from = session.received.length;
                await session.reconnect();
                expect({
                  outcome,
                  carried: registrationsOf(session, holder, from).some((topics) =>
                    topics.includes(NOTICE)
                  ),
                  followed: (await session.followed()).includes(NOTICE),
                }).toEqual({ outcome: "failed", carried: own, followed: own });
              },
              {
                transcripts: {
                  [holder]: [roleClaim(ROLE), ...(own ? recorded([agent(holder), NOTICE]) : [])],
                },
              }
            )
          );
        })()
    );

    test.each([
      ["the hold continues into a fork and comes back", "continues"],
      ["the host stays (control)", "stay"],
    ] as const)(
      "a plugin notice the listener refused is registered again by nothing while its hold lasts: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `notice-refused-${kind}`;
          const id = idOf(query);
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                session.answerAll(NOTICE, "refused");
                await subscribeLegionNotice(id, NOTICE, session.host.context, ROLE).catch(
                  () => undefined
                );
                const refusedOnce = session.notices(NOTICE);
                const from = session.received.length;
                if (kind === "continues") {
                  await session.host.switchTo(`${id}_b`, undefined);
                  await session.host.switchTo(id, "resume");
                }
                await session.reconnect();
                expect({
                  refusedOnce,
                  carriedAgain: session.received
                    .slice(from)
                    .some(({ topics }) => topics.includes(NOTICE)),
                  followed: (await session.followed()).includes(NOTICE),
                  noticed: session.notices(NOTICE),
                }).toEqual({ refusedOnce: 1, carriedAgain: false, followed: false, noticed: 1 });
              },
              { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["another role's configured topic", "other", 0],
      ["the configured topic of the role whose holder read failed (control)", "own", 1],
    ] as const)(
      "a failed read of one role's holder keeps only that role's configured topics undecided, with the clocks of the session file: %s",
      (_case, kind, shown) =>
        inRow(() => {
          const query = `holder-unread-${kind}`;
          const id = idOf(query);
          const fileClock = Date.now() - 120_000;
          const [topic, subject] =
            kind === "other"
              ? [REVIEWS, "notifications.slack.T1.C0REVIEWS.message"]
              : [ROLE_TOPIC, ROLE_SUBJECT];
          return withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
            withToolTopics(
              query,
              async (session) => {
                session.answerClaims(claimedByItself);
                session.answerRoleReads("unknown");
                await session.host.start();
                expect(await session.frame(subject, `holder-unread-${id}`)).toBe(shown);
              },
              {
                transcripts: { [id]: [roleClaim(ROLE), consumerState(id, { [topic]: fileClock })] },
                started: false,
              }
            )
          );
        })()
    );

    test.each([
      ["another session holds the role by the return", "held", false],
      ["no session holds it (control)", "unheld", true],
    ] as const)(
      "the topics a session opened for a role it does not hold go into its registrations on its return only while its recovery opens the role again: %s",
      (_case, kind, carried) =>
        inRow(() => {
          const query = `unheld-return-${kind}`;
          const id = idOf(query);
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                session.answerClaims(claimedByItself);
                await session.host.start();
                const opened = (await session.followed()).includes(ROLE_TOPIC);
                await session.host.switchTo(`${id}_b`, "new");
                session.answerRoleReads(kind === "held" ? { holder: "ses_other" } : "unheld");
                const from = session.received.length;
                await session.host.switchTo(id, "resume");
                await session.reconnect();
                expect({
                  opened,
                  carried: registrationsOf(session, id, from).some((topics) =>
                    topics.includes(ROLE_TOPIC)
                  ),
                  followed: (await session.followed()).includes(ROLE_TOPIC),
                }).toEqual({ opened: true, carried, followed: carried });
              },
              { transcripts: { [id]: [roleClaim(ROLE)] }, unheldRoles: true, started: false }
            )
          );
        })()
    );

    test.each([
      ["the hold continued into a fork and back before it ended", "continues"],
      ["the hold ended with no fork (control)", "stay"],
    ] as const)(
      "a plugin notice stays the hold's, so a session that recovered its row while it held the notice follows it no more once the hold ends: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `notice-ends-${kind}`;
          const id = idOf(query);
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                await subscribeLegionNotice(id, NOTICE, session.host.context, ROLE);
                if (kind === "continues") {
                  await session.host.switchTo(`${id}_b`, undefined);
                  await session.host.switchTo(id, "resume");
                }
                const noticed = (await session.followed()).includes(NOTICE);
                await session.host.switchTo(`${id}_c`, "new");
                await session.host.switchTo(id, "resume");
                await session.reconnect();
                expect({
                  noticed,
                  followed: (await session.followed()).includes(NOTICE),
                }).toEqual({ noticed: true, followed: false });
              },
              { transcripts: true, rows: true }
            )
          );
        })()
    );

    test(
      "a role's configured topic keeps the older clock its session's relay had when the host left, so a return shows a frame stored since that clock and none from before it",
      inRow(() => {
        const query = "role-relay-clock-kept";
        const id = idOf(query);
        const fileClock = Date.now() - 120_000;
        return withRoleTopic(() =>
          withToolTopics(
            query,
            async (session) => {
              session.host.dropWrites((customType) => customType === CONSUMER_STATE_ENTRY);
              session.answerClaims(claimedByItself);
              await session.host.start();
              await session.host.switchTo(`${id}_b`, "new");
              await session.host.switchTo(id, "resume");
              await session.reconnect();
              expect({
                between: await session.frame(
                  ROLE_SUBJECT,
                  `relay-clock-between-${id}`,
                  new Date(fileClock + 60_000)
                ),
                before: await session.frame(
                  ROLE_SUBJECT,
                  `relay-clock-before-${id}`,
                  new Date(fileClock - 60_000)
                ),
              }).toEqual({ between: 1, before: 0 });
            },
            {
              transcripts: {
                [id]: [roleClaim(ROLE), consumerState(id, { [ROLE_TOPIC]: fileClock })],
              },
              unheldRoles: true,
              started: false,
            }
          )
        );
      })
    );

    const passes: Record<
      "abandoned" | "start" | "unsubscribe" | "late",
      {
        readonly options: (id: string) => Parameters<typeof withToolTopics>[2];
        readonly run: (
          session: ToolTopics,
          id: string,
          variant: "unknown" | "row" | "held" | "answered" | "during" | "after"
        ) => Promise<{
          readonly got: Record<string, unknown>;
          readonly want: Record<string, unknown>;
        }>;
      }
    > = {
      abandoned: {
        options: () => ({ transcripts: true }),
        run: async (session, id, answer) => {
          const next = `${id}_b`;
          await session.host.switchTo(`${id}_c`, "new");
          const readAnswered = Promise.withResolvers<void>();
          try {
            session.answerReads(id, answer === "unknown" ? "unknown" : "row", readAnswered.promise);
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
              rowProbe(() => readsOfLeft() >= (answer === "unknown" ? LISTENER_CALL_ATTEMPTS : 1))
            );
            await settle();
            const open = relay?.active() === true;
            return {
              got: {
                open,
                shown: open ? await session.frame(agent(next), `abandoned-read-${answer}`) : 0,
              },
              want: { open: true, shown: 1 },
            };
          } finally {
            readAnswered.resolve();
          }
        },
      },
      start: {
        options: (id) => ({ transcripts: { [id]: recorded([agent(id), OWN]) }, started: false }),
        run: async (session, id, read) => {
          const readAnswered = Promise.withResolvers<void>();
          try {
            if (read === "held") session.answerReads(id, "row", readAnswered.promise);
            const reading = readOf(session, id);
            const starting = session.host.start();
            if (read === "held") await reading();
            else await starting;
            await settle();
            const opened = relayOpen(id);
            const from = session.received.length;
            const asking = session.tool("envoy_subscribe", { topics: [LATER] });
            await settle();
            readAnswered.resolve();
            const answered = await asking;
            await starting;
            return {
              got: {
                relayOpen: opened,
                added: answered.details.added,
                registrationError: answered.details.registrationError,
                carried: registrationsOf(session, id, from).some((topics) =>
                  topics.includes(LATER)
                ),
                followed: (await session.followed()).includes(LATER),
              },
              want: {
                relayOpen: true,
                added: [LATER],
                registrationError: undefined,
                carried: true,
                followed: true,
              },
            };
          } finally {
            readAnswered.resolve();
          }
        },
      },
      unsubscribe: {
        options: () => ({ transcripts: true, rows: true }),
        run: async (session, id, when) => {
          await session.tool("envoy_subscribe", { topics: [OWN] });
          await session.host.switchTo(`${id}_b`, "new");
          const readAnswered = Promise.withResolvers<void>();
          try {
            let removed: ToolResult;
            if (when === "during") {
              session.answerReads(id, "row", readAnswered.promise);
              const read = readOf(session, id);
              const returned = session.host.switchTo(id, "resume");
              await read();
              removed = await session.tool("envoy_unsubscribe", { topics: [OWN] });
              readAnswered.resolve();
              await returned;
            } else {
              await session.host.switchTo(id, "resume");
              removed = await session.tool("envoy_unsubscribe", { topics: [OWN] });
            }
            const from = session.received.length;
            await session.reconnect();
            return {
              got: {
                removed: removed.details.removed,
                carriedLater: registrationsOf(session, id, from).some((topics) =>
                  topics.includes(OWN)
                ),
                followed: (await session.followed()).includes(OWN),
                shown: await session.frame(OWN, `unsubscribe-${when}-${id}`),
              },
              want: { removed: [OWN], carriedLater: false, followed: false, shown: 0 },
            };
          } finally {
            readAnswered.resolve();
          }
        },
      },
      late: {
        options: () => ({ transcripts: true, rows: true }),
        run: async (session, id, answer) => {
          await session.tool("envoy_subscribe", { topics: [OWN] });
          await session.host.switchTo(`${id}_c`, "new");
          const late = Promise.withResolvers<void>();
          try {
            session.answerReads(id, answer === "unknown" ? "unknown" : "row", late.promise);
            const reads = session.interestReads.length;
            const readsOf = () =>
              session.interestReads.slice(reads).filter((read) => read === id).length;
            const returned = session.host.switchTo(id, "resume");
            await until(
              "the return's interest read",
              rowProbe(() => readsOf() > 0)
            );
            await returned;
            await session.host.switchTo(`${id}_b`, "new");
            session.answerReads(id, "row");
            await session.host.switchTo(id, "resume");
            session.answerReads(id, answer === "unknown" ? "unknown" : "row");
            const answers = session.interestAnswers.length;
            late.resolve();
            await until(
              "every attempt of the abandoned pass's interest read to be answered",
              rowProbe(
                () =>
                  session.interestAnswers.slice(answers).filter((read) => read === id).length >=
                  (answer === "unknown" ? LISTENER_CALL_ATTEMPTS : 1)
              )
            );
            await settle();
            await session.tool("envoy_subscribe", { topics: [LATER] });
            const from = session.received.length;
            await session.reconnect();
            return {
              got: {
                followed: (await session.followed()).includes(OWN),
                carried: registrationsOf(session, id, from).some((topics) => topics.includes(OWN)),
                remembered: session.remembered().includes(LATER),
                shown: await session.frame(OWN, `late-pass-${answer}-${id}`),
              },
              want: { followed: true, carried: true, remembered: true, shown: 1 },
            };
          } finally {
            late.resolve();
          }
        },
      },
    };

    test.each([
      [
        "a pass of the left session whose interest read outlives its deadline and fails after the next session's relay opens leaves that relay serving",
        "abandoned",
        "unknown",
      ],
      [
        "a pass of the left session whose interest read outlives its deadline and answers after the next session's relay opens leaves that relay serving (control)",
        "abandoned",
        "row",
      ],
      [
        "a resumed start whose interest read is held opens its relay before the read answers, and a subscribe tool called meanwhile answers its real result",
        "start",
        "held",
      ],
      [
        "a resumed start whose interest read answers at once, and a subscribe tool called after it (control)",
        "start",
        "answered",
      ],
      [
        "an unsubscribe while a return's interest read is held completes, and its topic stays gone after recovery",
        "unsubscribe",
        "during",
      ],
      ["an unsubscribe after the return (control)", "unsubscribe", "after"],
      [
        "a pass of a session whose interest read outlives its deadline and answers after the host left and came back leaves the new visit's topics and record writes in place",
        "late",
        "row",
      ],
      [
        "a pass of a session whose interest read outlives its deadline and fails after the host left and came back leaves the new visit's topics and record writes in place",
        "late",
        "unknown",
      ],
    ] as const)(
      "a pass acts only for its own visit and opens its relay without waiting for its listener reads: %s",
      (_case, kind, variant) =>
        inRow(() => {
          const query = `switch-pass-${kind}-${variant}`;
          const id = idOf(query);
          const { options, run } = passes[kind];
          return withEnvoyTimings(kind === "abandoned" || kind === "late" ? SHORT_PASSES : {}, () =>
            withToolTopics(
              query,
              async (session) => {
                const { got, want } = await run(session, id, variant);
                expect(got).toEqual(want);
              },
              options(id)
            )
          );
        })()
    );
  });
});
