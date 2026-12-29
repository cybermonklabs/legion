import { afterEach, describe, expect, jest, test } from "bun:test";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import {
  createEnvoyClient,
  type EnvoyFetch,
  type SubscribeInput,
} from "@legion/envoy-client/transport";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled } from "@legion/test-fixtures/wait";
import { createHandBackLedger } from "./hand-back-ledger";
import { SHUTDOWN_RELEASE_MS } from "./session-shutdown";

afterEach(() => {
  jest.useRealTimers();
});

const PROCESS = "instance-a";
const SESSION = "ses_holding";
const OTHER_SESSION = "ses_holding_too";
const LANE_A = "notifications.role.hand-back-lane-a";
const LANE_B = "notifications.role.hand-back-lane-b";
const LANE_C = "notifications.role.hand-back-lane-c";
const ANSWER_MS = 150;

type Removal = {
  readonly sessionID: string;
  readonly topics: readonly string[];
  readonly instance: string | undefined;
};

function listener(answer: (removal: Removal) => Promise<Response>) {
  const removals: Removal[] = [];
  const fetch: EnvoyFetch = async (_input, init) => {
    const body = JSON.parse(String(init?.body)) as {
      session_id: string;
      topics: string[];
      client_instance_id?: string;
    };
    const removal = {
      sessionID: body.session_id,
      topics: body.topics,
      instance: body.client_instance_id,
    };
    removals.push(removal);
    return answer(removal);
  };
  const client = createEnvoyClient({ baseUrl: "http://listener", fetch, stopping: () => true });
  return { removals, client };
}

const SUBSCRIBE_PATH = "/v1/interests/subscribe";
const UNSUBSCRIBE_PATH = "/v1/interests/unsubscribe";

const REGISTRATION: SubscribeInput = {
  sessionID: SESSION,
  directory: "/work",
  topics: [LANE_A],
  exactTopics: true,
  port: 0,
  title: "",
  driving: false,
  delivery: { consumer: true, epoch: "epoch-1", resume: { stream_id: "stream-1", seq: 41 } },
  plugin: { name: "@sjawhar/pi-envoy", version: "11.0.0" },
  transcriptSources: { kind: "none" },
  clientInstanceID: PROCESS,
};

function sessionListener(
  options: {
    readonly supersedes?: (call: number) => boolean;
    readonly refuses?: (call: number) => boolean;
    readonly lanes?: readonly string[];
  } = {}
) {
  let stopping = false;
  const claims = new Map((options.lanes ?? [LANE_A]).map((lane) => [lane, PROCESS] as const));
  const calls: { readonly path: string; readonly topics: readonly string[] }[] = [];
  const gates = new Map<number, Promise<void>>();
  const arrivals = new Map<number, PromiseWithResolvers<void>>();
  const arrival = (call: number): PromiseWithResolvers<void> => {
    let arrived = arrivals.get(call);
    if (arrived === undefined) {
      arrived = Promise.withResolvers<void>();
      arrivals.set(call, arrived);
    }
    return arrived;
  };
  const fetch: EnvoyFetch = async (input, init) => {
    const path = new URL(String(input)).pathname;
    const body = JSON.parse(String(init?.body)) as {
      topics: string[];
      client_instance_id?: string;
    };
    const call = calls.length;
    calls.push({ path, topics: body.topics });
    arrival(call).resolve();
    await gates.get(call);
    if (path === SUBSCRIBE_PATH) {
      return Response.json({
        session_id: SESSION,
        machine_id: "host-a",
        dir: "/work",
        topics: body.topics,
        delivery: consumerDelivery(SESSION),
      });
    }
    if (options.supersedes?.(call) === true) {
      return Response.json(
        {
          error: "envoy: this session's interest record stores a newer interest order",
          reason: "interest_order_superseded",
        },
        { status: 409 }
      );
    }
    if (options.refuses?.(call) === true) {
      return Response.json({ error: "envoy: refused" }, { status: 400 });
    }
    for (const topic of body.topics) {
      if (claims.get(topic) === body.client_instance_id) claims.delete(topic);
    }
    return new Response("ok");
  };
  return {
    client: createEnvoyClient({ baseUrl: "http://listener", fetch, stopping: () => stopping }),
    calls,
    claims,
    stop: () => {
      stopping = true;
    },
    hold: (call: number): (() => void) => {
      const gate = Promise.withResolvers<void>();
      gates.set(call, gate.promise);
      return () => gate.resolve();
    },
    reached: (call: number): Promise<void> => arrival(call).promise,
  };
}

describe("handBackAll", () => {
  test("hands back every role of one session at the stop in one removal naming each lane and this process, which a listener answering slowly frees within the release bound", async () => {
    jest.useFakeTimers();
    const claims = new Map([
      [LANE_A, PROCESS],
      [LANE_B, PROCESS],
    ]);
    const { removals, client } = listener((removal) => {
      const answer = Promise.withResolvers<Response>();
      setTimeout(() => {
        for (const topic of removal.topics) {
          if (claims.get(topic) === removal.instance) claims.delete(topic);
        }
        answer.resolve(Response.json({ removed: removal.topics }));
      }, ANSWER_MS);
      return answer.promise;
    });
    const warned: string[] = [];
    const ledger = createHandBackLedger({
      client: () => client,
      clientInstanceID: PROCESS,
      warn: (message) => warned.push(message),
    });
    ledger.recordEndedHold(LANE_B, SESSION);
    let ended = false;
    void ledger
      .handBackAll({ topic: LANE_A, id: SESSION }, (message) => warned.push(message))
      .then(() => {
        ended = true;
      });

    await turnsUntil("the stop's first removal reaches the listener", () => removals.length > 0);
    const beforeAnswer = { ended, claims: [...claims.keys()] };
    jest.advanceTimersByTime(SHUTDOWN_RELEASE_MS);
    await turnsUntil(
      "the stop's hand-back ends, or sends another removal",
      () => ended || removals.length > 1
    );

    expect({ beforeAnswer, ended, removals, claims: [...claims.keys()], warned }).toEqual({
      beforeAnswer: { ended: false, claims: [LANE_A, LANE_B] },
      ended: true,
      removals: [{ sessionID: SESSION, topics: [LANE_A, LANE_B], instance: PROCESS }],
      claims: [],
      warned: [],
    });
  });

  test("sends one removal for each session, side by side, each naming that session's lanes", async () => {
    const answers = Promise.withResolvers<void>();
    const { removals, client } = listener(async () => {
      await answers.promise;
      return new Response("ok");
    });
    const ledger = createHandBackLedger({
      client: () => client,
      clientInstanceID: PROCESS,
      warn: () => undefined,
    });
    ledger.recordEndedHold(LANE_B, SESSION);
    ledger.recordEndedHold(LANE_C, OTHER_SESSION);

    const ending = ledger.handBackAll({ topic: LANE_A, id: SESSION }, () => undefined);
    await turnsUntil("both sessions' removals reach the listener", () => removals.length >= 2);
    await turn();
    const sentBeforeAnyAnswer = [...removals];
    answers.resolve();
    await ending;

    expect(sentBeforeAnyAnswer).toEqual([
      { sessionID: SESSION, topics: [LANE_A, LANE_B], instance: PROCESS },
      { sessionID: OTHER_SESSION, topics: [LANE_C], instance: PROCESS },
    ]);
  });

  test("a session whose removal the listener refuses is warned about once for each role of it the stop did not hand back", async () => {
    const { client } = listener(async (removal) =>
      removal.sessionID === SESSION
        ? Response.json({ error: "envoy: refused" }, { status: 400 })
        : new Response("ok")
    );
    const lines: { readonly message: string; readonly context: unknown }[] = [];
    const ledger = createHandBackLedger({
      client: () => client,
      clientInstanceID: PROCESS,
      warn: () => undefined,
    });
    ledger.recordEndedHold(LANE_B, SESSION);
    ledger.recordEndedHold(LANE_C, OTHER_SESSION);

    await ledger.handBackAll({ topic: LANE_A, id: SESSION }, (message, context) =>
      lines.push({ message, context })
    );

    const notHandedBack = "envoy: the stop did not hand back a role this process held";
    expect(lines).toEqual([
      {
        message: notHandedBack,
        context: { topic: LANE_A, sessionID: SESSION, error: "envoy: refused" },
      },
      {
        message: notHandedBack,
        context: { topic: LANE_B, sessionID: SESSION, error: "envoy: refused" },
      },
    ]);
  });

  test("a role whose ordinary hand-back waits in the session's queue when the stop begins is named by the stop's one hand-back, which frees it", async () => {
    const listener = sessionListener();
    const warned: string[] = [];
    const ledger = createHandBackLedger({
      client: () => listener.client,
      clientInstanceID: PROCESS,
      warn: (message) => warned.push(message),
    });
    const releaseRegistration = listener.hold(0);
    const registration = listener.client.subscribe(REGISTRATION).then(
      () => "resolved",
      (error: unknown) => `threw ${String(error)}`
    );
    await settled("the registration reaches the listener", listener.reached(0));
    const ordinary = ledger.handBackOrAbandon(LANE_A, SESSION, {
      topic: LANE_A,
      sessionID: SESSION,
    });
    await turn();
    listener.stop();
    await settled(
      "the stop's hand-back",
      ledger.handBackAll(undefined, (message) => warned.push(message))
    );
    const atStop = { calls: [...listener.calls], claims: [...listener.claims.keys()] };
    releaseRegistration();
    await settled("the registration ends", registration);
    await settled("the ordinary hand-back ends", ordinary);

    expect({ atStop, calls: listener.calls, warned }).toEqual({
      atStop: {
        calls: [
          { path: SUBSCRIBE_PATH, topics: [LANE_A] },
          { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
        ],
        claims: [],
      },
      calls: [
        { path: SUBSCRIBE_PATH, topics: [LANE_A] },
        { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
      ],
      warned: [],
    });
  });

  test("a role whose ordinary hand-back is unanswered when the stop begins is named by the stop's hand-back too, which frees it while the first is unanswered", async () => {
    const listener = sessionListener();
    const warned: string[] = [];
    const ledger = createHandBackLedger({
      client: () => listener.client,
      clientInstanceID: PROCESS,
      warn: (message) => warned.push(message),
    });
    const releaseOrdinary = listener.hold(0);
    const ordinary = ledger.handBackOrAbandon(LANE_A, SESSION, {
      topic: LANE_A,
      sessionID: SESSION,
    });
    await settled("the ordinary hand-back reaches the listener", listener.reached(0));
    listener.stop();
    await settled(
      "the stop's hand-back",
      ledger.handBackAll(undefined, (message) => warned.push(message))
    );
    const atStop = { calls: [...listener.calls], claims: [...listener.claims.keys()] };
    releaseOrdinary();
    await settled("the ordinary hand-back ends", ordinary);

    expect({ atStop, warned }).toEqual({
      atStop: {
        calls: [
          { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
          { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
        ],
        claims: [],
      },
      warned: [],
    });
  });
});

describe("settleEnded", () => {
  test("the stop names and frees both holds after the first hand-back fails and the second stays unanswered", async () => {
    const listener = sessionListener({
      lanes: [LANE_A, LANE_B],
      refuses: (call) => call === 0,
    });
    const warned: string[] = [];
    const ledger = createHandBackLedger({
      client: () => listener.client,
      clientInstanceID: PROCESS,
      warn: (message) => warned.push(message),
    });
    const releaseSecond = listener.hold(1);
    ledger.recordEndedHold(LANE_A, SESSION);
    ledger.recordEndedHold(LANE_B, SESSION);
    const settling = ledger.settleEnded(
      () => true,
      () => false
    );
    await settled("the second hand-back reaches the listener", listener.reached(1));
    listener.stop();
    await settled(
      "the stop's hand-back",
      ledger.handBackAll(undefined, (message) => warned.push(message))
    );
    const atStop = { calls: [...listener.calls], claims: [...listener.claims.keys()] };
    releaseSecond();
    const restored = await settled("the ended holds settle", settling);

    expect({ atStop, restored, warnings: warned.length }).toEqual({
      atStop: {
        calls: [
          { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
          { path: UNSUBSCRIBE_PATH, topics: [LANE_B] },
          { path: UNSUBSCRIBE_PATH, topics: [LANE_A, LANE_B] },
        ],
        claims: [],
      },
      restored: false,
      warnings: 1,
    });
  });

  test("adopting during settlement retries an ordinary failure only on the next settle and never replays a superseded hold", async () => {
    const listener = sessionListener({
      lanes: [LANE_A, LANE_B],
      refuses: (call) => call === 0,
      supersedes: (call) => call === 1,
    });
    const warned: string[] = [];
    const ledger = createHandBackLedger({
      client: () => listener.client,
      clientInstanceID: PROCESS,
      warn: (message) => warned.push(message),
    });
    const releaseSecond = listener.hold(1);
    ledger.recordEndedHold(LANE_A, SESSION);
    ledger.recordEndedHold(LANE_B, SESSION);
    const settling = ledger.settleEnded(
      () => true,
      () => false
    );
    await settled("the second hand-back reaches the listener", listener.reached(1));
    ledger.adoptFor(SESSION);
    releaseSecond();
    const restored = await settled("the first settle ends", settling);
    const afterFirst = [...listener.calls];
    ledger.adoptFor(SESSION);
    await settled(
      "the next settle retries the ordinary failure",
      ledger.settleEnded(
        () => true,
        () => false
      )
    );
    const afterNext = { calls: [...listener.calls], claims: [...listener.claims.keys()] };
    listener.stop();
    await settled(
      "the stop's hand-back",
      ledger.handBackAll(undefined, (message) => warned.push(message))
    );

    expect({
      restored,
      afterFirst,
      afterNext,
      calls: listener.calls,
      claims: [...listener.claims.keys()],
      warnings: warned.length,
    }).toEqual({
      restored: false,
      afterFirst: [
        { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
        { path: UNSUBSCRIBE_PATH, topics: [LANE_B] },
      ],
      afterNext: {
        calls: [
          { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
          { path: UNSUBSCRIBE_PATH, topics: [LANE_B] },
          { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
        ],
        claims: [LANE_B],
      },
      calls: [
        { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
        { path: UNSUBSCRIBE_PATH, topics: [LANE_B] },
        { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
        { path: UNSUBSCRIBE_PATH, topics: [LANE_B] },
      ],
      claims: [],
      warnings: 2,
    });
  });
});

describe("handBackOrAbandon", () => {
  test("a hand-back the listener refuses as superseded is not sent again by the next registration's settle, and the stop's hand-back still names it", async () => {
    const listener = sessionListener({ supersedes: (call) => call === 0 });
    const warned: string[] = [];
    const ledger = createHandBackLedger({
      client: () => listener.client,
      clientInstanceID: PROCESS,
      warn: (message) => warned.push(message),
    });

    const outcome = await ledger.handBackOrAbandon(LANE_A, SESSION, {
      topic: LANE_A,
      sessionID: SESSION,
    });
    ledger.adoptFor(SESSION);
    await ledger.settleEnded(
      () => true,
      () => false
    );
    const afterSettle = listener.calls.length;
    listener.stop();
    await ledger.handBackAll(undefined, (message) => warned.push(message));

    expect({
      outcome,
      afterSettle,
      calls: listener.calls,
      claims: [...listener.claims.keys()],
      warnings: warned.length,
    }).toEqual({
      outcome: "superseded",
      afterSettle: 1,
      calls: [
        { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
        { path: UNSUBSCRIBE_PATH, topics: [LANE_A] },
      ],
      claims: [],
      warnings: 1,
    });
  });
});
