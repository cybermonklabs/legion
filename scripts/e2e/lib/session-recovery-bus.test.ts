import { expect, test } from "bun:test";
import { type ConsumerAPI, type ConsumerInfo, ErrorCode, NatsError } from "nats";
import { sessionConsumerDrained } from "./session-recovery-bus";

// The session-recovery proof's waits ask sessionConsumerDrained. These rows prove that it answers
// true only when the session's own consumer has no frame left to deliver and none awaiting an ack;
// false while JetStream holds no consumer for the session, so the wait goes on until the listener
// makes one again; and that any other failure rejects with that same error. Each JetStream refusal
// is built as nats.js builds it from the API's answer.

type Counts = Pick<ConsumerInfo, "num_pending" | "num_ack_pending">;

/** A JetStream 404 refusal, which nats.js raises with the NatsError code "404" for every kind. */
function notFound(description: string, errCode: number): NatsError {
  const error = new NatsError(description, ErrorCode.JetStream404NoMessages);
  error.api_error = { code: 404, err_code: errCode, description };
  return error;
}

/** ENVOY_NOTIFICATIONS holding the consumers named, answering `info` as JetStream does. */
function notifications(consumers: Record<string, Counts>): Pick<ConsumerAPI, "info"> {
  return {
    info: async (stream, name) => {
      if (stream !== "ENVOY_NOTIFICATIONS") throw notFound("stream not found", 10059);
      const counts = consumers[name];
      if (counts === undefined) throw notFound("consumer not found", 10014);
      return { stream_name: stream, name, ...counts } as ConsumerInfo;
    },
  };
}

test("a session whose consumer JetStream does not hold is not drained", async () => {
  const stream = notifications({ "s-cc-1": { num_pending: 0, num_ack_pending: 0 } });
  expect(await sessionConsumerDrained(stream, "pi-1")).toBe(false);
});

test.each<[string, Counts, boolean]>([
  [
    "a consumer with nothing pending and nothing awaiting an ack is drained",
    { num_pending: 0, num_ack_pending: 0 },
    true,
  ],
  [
    "a consumer with frames still to deliver is not drained",
    { num_pending: 2, num_ack_pending: 0 },
    false,
  ],
  [
    "a consumer with a delivered frame awaiting its ack is not drained",
    { num_pending: 0, num_ack_pending: 1 },
    false,
  ],
])("%s", async (_, counts, drained) => {
  const stream = notifications({ "s-pi-1": counts });
  expect(await sessionConsumerDrained(stream, "pi-1")).toBe(drained);
});

const notEnabled = NatsError.errorForCode(
  ErrorCode.JetStreamNotEnabled,
  new Error("jetstream not enabled for account")
);
notEnabled.api_error = {
  code: 503,
  err_code: 10039,
  description: "jetstream not enabled for account",
};

test.each<[string, Error]>([
  [
    "JetStream's stream not found, a 404 as a missing consumer is",
    notFound("stream not found", 10059),
  ],
  ["JetStream not enabled for the account, a 503", notEnabled],
  ["an error that is no NatsError", new Error("connection closed")],
])("%s rejects with that same error", async (_, error) => {
  const refusing = { info: () => Promise.reject(error) };
  await expect(sessionConsumerDrained(refusing, "pi-1")).rejects.toBe(error);
});
