import { readFile } from "node:fs/promises";
import { setImmediate } from "node:timers/promises";
import { errors, type NatsConnection, type Status } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";
import { importDpopKey } from "../../packages/cipher-client/src/dpop";
import { projectedToken } from "../../packages/cipher-client/src/projected-token";
import {
  type BrokerToken,
  BrokerTokenClient,
  sleep,
} from "../../packages/cipher-client/src/token-client";
import {
  ENVOY_HEARTBEAT_VERB,
  sessionServiceSubject,
  tokenAnswerContextId,
} from "../../packages/contracts/src/envoy-native";
import { natsRefusal } from "../../packages/envoy-client/src/errors";
import {
  brokerRedialDelays,
  connectNats,
  NATS_DIAL_PLAN,
  natsConnectionOptions,
} from "../../packages/envoy-client/src/nats-connection";
import {
  type BrokerNatsCredential,
  brokerNatsCredential,
  keepNatsCredential,
  type NatsToken,
  type NatsTokenFunctions,
} from "../../packages/envoy-client/src/nats-credential";

const configSchema = z.object({
  broker: z.string(),
  hub: z.string(),
  session: z.string(),
  keyFile: z.string(),
  identityFile: z.string(),
  clockRate: z.number(),
  keepsRefusedToken: z.boolean(),
});

type HostEvent = "connected" | "refused" | "reconnected" | "closed";

interface Presented {
  readonly path: string;
  readonly problem: string;
  readonly listDiffers: string;
  readonly trade: number;
  readonly tradedAtMs: number;
  readonly heartbeat: string;
}

const REFUSED = "Authorization Violation";

const NO_TOKEN: Presented = {
  path: "",
  problem: "",
  listDiffers: "",
  trade: 0,
  tradedAtMs: 0,
  heartbeat: "",
};

function tell(event: HostEvent, details: object = {}): void {
  console.log(JSON.stringify({ event, ...details }));
}

async function publishes(connection: NatsConnection, subject: string): Promise<boolean> {
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  try {
    connection.publish(subject);
    await connection.flush();
    await setImmediate();
  } finally {
    statuses.stop?.();
  }
  for await (const status of statuses) {
    if (status.type !== "error") continue;
    const { error: refused } = status;
    if (!(refused instanceof errors.PermissionViolationError)) continue;
    if (refused.operation === "publish" && refused.subject === subject) return false;
  }
  return true;
}

const file = process.argv[2];
if (file === undefined) throw new Error("usage: session-path-host.ts <config file>");
const config = configSchema.parse(JSON.parse(await readFile(file, "utf8")));
const started = Date.now();
const clientTime = (): number => started + (Date.now() - started) * config.clockRate;
const realTime = (at: number): number => started + (at - started) / config.clockRate;
const client = new BrokerTokenClient({
  brokerUrl: config.broker,
  key: await importDpopKey(await readFile(config.keyFile, "utf8"), "the session's key"),
  subject: projectedToken(config.identityFile, "identityFile"),
  session: config.session,
  paths: ["legacy", "native"],
  now: clientTime,
  sleep: (ms, signal, holdsProcess) => sleep(ms / config.clockRate, signal, holdsProcess),
});
const trades = new Map<string, Presented>();

function heartbeatOf({ authority }: BrokerToken): string {
  if (authority === null) throw new Error("the broker's answer names no authority of the token");
  const context = tokenAnswerContextId(authority, config.session);
  return sessionServiceSubject(ENVOY_HEARTBEAT_VERB, config.session, context);
}

const given = (token: BrokerToken): NatsToken => {
  if (!trades.has(token.accessToken)) {
    trades.set(token.accessToken, {
      path: token.path,
      problem: token.pathProblem,
      listDiffers: token.listDiffers,
      trade: trades.size + 1,
      tradedAtMs: clientTime(),
      heartbeat: heartbeatOf(token),
    });
  }
  const renewsAt = client.renewalOf(token);
  return {
    token: { ...token, expiresAt: new Date(realTime(token.expiresAt.getTime())) },
    key: client.key,
    session: config.session,
    renewsAt: renewsAt === undefined ? undefined : Math.ceil(realTime(renewsAt)),
  };
};
const tokens: NatsTokenFunctions = {
  trade: async (signal, waitForReady) => given(await client.token(signal, { waitForReady })),
  held: () => {
    const token = client.inHand();
    return token === undefined ? undefined : given(token);
  },
  drop: ({ token }) => {
    if (!config.keepsRefusedToken) client.drop(token.accessToken);
  },
};
const shipped = brokerNatsCredential({}, config.session, undefined, undefined, tokens);
let presented = NO_TOKEN;
const broker: BrokerNatsCredential = {
  ...shipped,
  authenticator: (nonce) => {
    const auth = shipped.authenticator(nonce);
    const token = typeof auth === "object" && "auth_token" in auth ? auth.auth_token : "";
    presented = trades.get(token) ?? NO_TOKEN;
    return auth;
  },
  admitted: (dialedAt) => {
    client.admitted();
    shipped.admitted(dialedAt);
  },
};
await broker.ready({ waitForReady: true });
const credential = { kind: "broker", broker } as const;
const connection = await connectNats(
  connect,
  {
    ...natsConnectionOptions({ servers: [config.hub], name: "session-path-host", credential }),
    reconnectDelayHandler: brokerRedialDelays(broker, () => 0),
  },
  { ...NATS_DIAL_PLAN, budgetMs: Number.POSITIVE_INFINITY },
  {
    credential,
    random: () => 0,
    onRetry: (error) => {
      if (natsRefusal(error) === REFUSED) tell("refused", presented);
    },
  }
);

async function admission(): Promise<Presented & { readonly publishesNative: boolean | null }> {
  const admitted = presented;
  const publishesNative = await publishes(connection, admitted.heartbeat).catch(() => null);
  return { ...admitted, publishesNative };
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
  if (status.type === "reconnect") tell("reconnected", await admission());
  if (status.type === "error" && natsRefusal(status.error) === REFUSED) tell("refused", presented);
}
await closed;
client.close();
const { problem, listDiffers } = presented;
tell("closed", { problem, listDiffers });
process.exit(0);
