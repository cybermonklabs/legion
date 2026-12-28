import { readFile } from "node:fs/promises";
import { setImmediate } from "node:timers/promises";
import { connect, ErrorCode, Events, type NatsConnection, NatsError, type Status } from "nats";
import { z } from "zod";
import { importDpopKey } from "../../packages/cipher-client/src/dpop";
import { projectedToken } from "../../packages/cipher-client/src/projected-token";
import { type BrokerToken, BrokerTokenClient } from "../../packages/cipher-client/src/token-client";
import { PATH_TRY_AGAIN } from "../../packages/cipher-client/src/wire";
import {
  connectNats,
  NATS_DIAL_PLAN,
  natsConnectionOptions,
} from "../../packages/envoy-client/src/nats-connection";
import {
  type BrokerNatsCredential,
  brokerTokenRefusals,
  keepNatsCredential,
  type NatsAdmissions,
  TRADE_DEADLINE_MS,
} from "../../packages/envoy-client/src/nats-credential";

const configSchema = z.object({
  broker: z.string(),
  hub: z.string(),
  session: z.string(),
  keyFile: z.string(),
  identityFile: z.string(),
  nativeSubject: z.string(),
  keepsRefusedToken: z.boolean(),
});

type HostEvent = "connected" | "refused" | "reconnected" | "closed";

interface Presented {
  readonly path: string;
  readonly trade: number;
}

const NO_TOKEN: Presented = { path: "", trade: 0 };

function tell(event: HostEvent, details: object = {}): void {
  console.log(JSON.stringify({ event, ...details }));
}

/**
 * The credential that a host builds over its own BrokerTokenClient, since brokerNatsCredential
 * takes no option for the mail paths. With keepsRefusedToken it never drops a token, which is the
 * fault that the library's rule for refusals prevents.
 */
function hostCredential(
  client: BrokerTokenClient,
  options: { readonly session: string; readonly keepsRefusedToken: boolean }
): BrokerNatsCredential & { presented(): Presented } {
  let held: BrokerToken | undefined;
  let trade = 0;
  let accessToken: string | undefined;
  let presented = NO_TOKEN;
  let admissions: NatsAdmissions = { count: 0, dialedAt: undefined };
  const renew = async (signal?: AbortSignal, waitForReady = false): Promise<void> => {
    const token = await client.token(signal, { waitForReady });
    if (held?.accessToken !== token.accessToken) trade += 1;
    held = token;
  };
  const counted = {
    expiresAt: () => held?.expiresAt ?? new Date(0),
    needsReconnect: () =>
      accessToken !== undefined && held !== undefined && accessToken !== held.accessToken,
    drop: () => {
      if (options.keepsRefusedToken) return;
      const dropped = held;
      held = undefined;
      client.drop(dropped?.accessToken);
    },
    tokenGeneration: () => trade,
    tokenSession: () => (held === undefined ? undefined : options.session),
    asksAgain: () => held?.pathProblem === PATH_TRY_AGAIN,
  };
  const refusals = brokerTokenRefusals(counted);
  return {
    ...counted,
    renew,
    ready: (ready = {}) =>
      renew(
        ready.life ?? AbortSignal.timeout(ready.boundMs ?? TRADE_DEADLINE_MS),
        ready.waitForReady
      ),
    renewsAt: () => {
      const at = held === undefined ? undefined : client.renewalOf(held);
      return at === undefined ? undefined : new Date(at);
    },
    authenticator: (nonce) => {
      if (nonce === undefined || nonce === "") throw new Error("the hub sent no nonce to sign");
      if (held === undefined || held.expiresAt.getTime() <= Date.now()) {
        presented = NO_TOKEN;
        void renew(AbortSignal.timeout(TRADE_DEADLINE_MS)).catch(() => {});
        return undefined;
      }
      accessToken = held.accessToken;
      presented = { path: held.path, trade };
      const proof = client.key.connectionProof({ accessToken, nonce });
      return { auth_token: accessToken, sig: Buffer.from(proof, "utf8").toString("base64url") };
    },
    refused: refusals.refused,
    admitted: (dialedAt) => {
      client.admitted();
      admissions = { count: admissions.count + 1, dialedAt };
      refusals.reset();
    },
    admissions: () => admissions,
    presented: () => presented,
  };
}

/**
 * Whether the hub takes a publish on subject. nats.js tells a refusal as a status, and may hand it
 * on only after the flush has ended, so the answer waits for one more turn of the event loop.
 */
async function publishes(connection: NatsConnection, subject: string): Promise<boolean> {
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  try {
    connection.publish(subject);
    await connection.flush();
    await setImmediate();
  } finally {
    statuses.stop?.();
  }
  for await (const { permissionContext: refused } of statuses) {
    if (refused?.operation === "publish" && refused.subject === subject) return false;
  }
  return true;
}

const file = process.argv[2];
if (file === undefined) throw new Error("usage: session-path-host.ts <config file>");
const config = configSchema.parse(JSON.parse(await readFile(file, "utf8")));
const client = new BrokerTokenClient({
  brokerUrl: config.broker,
  key: await importDpopKey(await readFile(config.keyFile, "utf8"), "the session's key"),
  subject: projectedToken(config.identityFile, "identityFile"),
  session: config.session,
  paths: ["legacy", "native"],
});
const broker = hostCredential(client, config);
await broker.ready({ waitForReady: true });
const credential = { kind: "broker", broker } as const;
const connection = await connectNats(
  connect,
  natsConnectionOptions({ servers: [config.hub], name: "session-path-host", credential }),
  NATS_DIAL_PLAN,
  {
    credential,
    onRetry: (error) => {
      if (error instanceof NatsError && error.code === ErrorCode.AuthorizationViolation) {
        tell("refused", broker.presented());
      }
    },
  }
);

async function admission(): Promise<Presented & { readonly publishesNative: boolean | null }> {
  const presented = broker.presented();
  const publishesNative = await publishes(connection, config.nativeSubject).catch(() => null);
  return { ...presented, publishesNative };
}

const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
const stopKeeping = keepNatsCredential(connection, broker, (text) => console.error(text));
const closed = connection.closed().then(() => statuses.stop?.());
process.once("SIGTERM", () => {
  stopKeeping();
  void connection.close();
});
tell("connected", await admission());
for await (const status of statuses) {
  if (status.type === Events.Reconnect) tell("reconnected", await admission());
  if (status.type === Events.Error && status.data === ErrorCode.AuthorizationViolation) {
    tell("refused", broker.presented());
  }
}
await closed;
client.close();
tell("closed");
process.exit(0);
