import type { ConsumerAPI } from "nats";

// JetStream's "consumer not found".
const CONSUMER_NOT_FOUND = 10014;

/** The JetStream API error code nats.js puts on an error it raised for JetStream's answer. */
export function jetStreamErrorCode(error: unknown): number | undefined {
  const answer =
    typeof error === "object" && error !== null && "api_error" in error
      ? error.api_error
      : undefined;
  return typeof answer === "object" &&
    answer !== null &&
    "err_code" in answer &&
    typeof answer.err_code === "number"
    ? answer.err_code
    : undefined;
}

/**
 * Whether the session's consumer on ENVOY_NOTIFICATIONS has no frame left to deliver and none
 * awaiting an ack. A missing consumer is not drained: the listener deletes a session's consumer
 * when the session passes the gone horizon and makes it again when the session registers, so a
 * wait on this goes on until the new consumer answers.
 */
export async function sessionConsumerDrained(
  consumers: Pick<ConsumerAPI, "info">,
  session: string
): Promise<boolean> {
  try {
    const info = await consumers.info("ENVOY_NOTIFICATIONS", `s-${session}`);
    return info.num_ack_pending === 0 && info.num_pending === 0;
  } catch (error) {
    if (jetStreamErrorCode(error) === CONSUMER_NOT_FOUND) return false;
    throw error;
  }
}
