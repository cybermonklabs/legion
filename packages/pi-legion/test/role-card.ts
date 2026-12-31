import { randomUUID } from "node:crypto";
import { roleTopic } from "@legion/contracts";
import {
  type Cleanup,
  deleteRelayCapturingStreams,
  type RelayConnection,
  type Request,
  roleLaneEnvelope,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { headers } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";

function sessionOf(requests: readonly Request[]): string {
  const named = requests
    .filter((request) => request.path === "/v1/interests/subscribe")
    .map((request) => request.body.session_id)
    .filter((id): id is string => typeof id === "string" && id !== "")
    .at(-1);
  if (named === undefined) throw new Error("the pane has not registered with the listener");
  return named;
}

/** Sends each summary as an Envoy card for `role` to the session that `requests` last registered. */
export function roleCards(
  cleanup: Cleanup,
  nats: string,
  role: string
): (requests: readonly Request[], summary: string) => Promise<void> {
  let connection: RelayConnection | undefined;
  let relayed = 0;
  return async (requests, summary) => {
    if (connection === undefined) {
      const opened = await connect({ servers: nats });
      cleanup.push(() => opened.close());
      await deleteRelayCapturingStreams(opened);
      connection = opened;
    }
    relayed += 1;
    const sessionID = sessionOf(requests);
    await sendRelayFrame({
      connection,
      newHeaders: headers,
      sessionID,
      subject: `notifications.agent.${sessionID}`,
      seq: relayed,
      payload: new TextEncoder().encode(
        roleLaneEnvelope(roleTopic(role), summary, `card-${relayed}-${randomUUID()}`)
      ),
    });
  };
}
