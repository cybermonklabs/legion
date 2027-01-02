import { randomUUID } from "node:crypto";
import { roleTopic } from "@legion/contracts";
import {
  type Cleanup,
  natsConnection,
  type Request,
  roleLaneEnvelope,
} from "@legion/pi-shared/test/omp-harness";
import {
  type MailConnection,
  STAND_IN_SESSION,
  sendMail,
} from "@legion/pi-shared/test/omp-native-mail";
import { connect } from "@nats-io/transport-node";

function sessionOf(requests: readonly Request[]): string {
  const named = requests
    .filter((request) => request.path === STAND_IN_SESSION)
    .map((request) => request.body.session_id)
    .filter((id): id is string => typeof id === "string" && id !== "")
    .at(-1);
  if (named === undefined) throw new Error("the pane has no way to Envoy yet");
  return named;
}

export function roleCards(
  cleanup: Cleanup,
  nats: string,
  role: string
): (requests: readonly Request[], summary: string) => Promise<void> {
  let connection: MailConnection | undefined;
  let sent = 0;
  return async (requests, summary) => {
    if (connection === undefined) {
      const opened = await natsConnection(
        connect,
        nats,
        `the role message ${JSON.stringify(summary)}`
      );
      cleanup.push(() => opened.close());
      connection = opened;
    }
    sent += 1;
    await sendMail(connection, sessionOf(requests), {
      id: randomUUID(),
      raw: roleLaneEnvelope(roleTopic(role), summary, `card-${sent}-${randomUUID()}`),
      seq: sent,
    });
  };
}
