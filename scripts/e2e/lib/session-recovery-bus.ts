import type { ConsumerAPI } from "nats";

const CONSUMER_NOT_FOUND = 10014;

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
