import { afterEach, describe, expect, jest, test } from "bun:test";
import { createEnvoyClient, type EnvoyFetch } from "@legion/envoy-client/transport";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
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

describe("handBackAll", () => {
  test("hands back every role of one session at the stop in one removal naming each lane and this process, which a listener answering slowly frees within the release bound", async () => {
    jest.useFakeTimers();
    const claims = new Map([
      [LANE_A, PROCESS],
      [LANE_B, PROCESS],
    ]);
    const { removals, client } = listener(async (removal) => {
      const answered = Promise.withResolvers<void>();
      setTimeout(answered.resolve, ANSWER_MS);
      await answered.promise;
      for (const topic of removal.topics) {
        if (claims.get(topic) === removal.instance) claims.delete(topic);
      }
      return Response.json({ removed: removal.topics });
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
    jest.advanceTimersByTime(SHUTDOWN_RELEASE_MS);
    await turnsUntil(
      "the stop's hand-back ends, or sends another removal",
      () => ended || removals.length > 1
    );

    expect({ ended, removals, claims: [...claims.keys()], warned }).toEqual({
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
});
