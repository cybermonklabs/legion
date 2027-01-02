import { connect } from "@nats-io/transport-node";
import { legacyAgentSubject } from "../../packages/contracts/src/subject.ts";
import manifest from "../../packages/pi-envoy/package.json";
import { bearerCredential } from "../../packages/envoy-client/src/bearer.ts";
import { createConsumerDelivery } from "../../packages/envoy-client/src/consumer-delivery.ts";
import { registerWithRelay } from "../../packages/envoy-client/src/relay-registration.ts";
import { createEnvoyClient } from "../../packages/envoy-client/src/transport.ts";

interface Request {
  readonly listener: string;
  readonly token: string;
  readonly nats: string;
  readonly directory: string;
}

interface Command {
  readonly op: string;
  readonly ref?: string;
  readonly topic?: string;
  readonly message?: string;
  readonly keep?: boolean;
  readonly source_session?: string;
  readonly key?: string;
  readonly session?: string;
  readonly role?: string;
}

const raw = process.env.ROLE_MESSAGE_PAIRS_REQUEST;
if (raw === undefined || raw === "") {
  console.error("role-message-pairs: ROLE_MESSAGE_PAIRS_REQUEST is unset");
  process.exit(2);
}
const request = JSON.parse(raw) as Request;
const plugin = `${manifest.name}@${manifest.version}`;

const say = (line: Record<string, unknown>) => {
  process.stdout.write(`${JSON.stringify(line)}\n`);
};

let wire: { status: number; body: string } | undefined;
const recorded = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  const response = await fetch(input, init);
  const url = input instanceof Request ? input.url : String(input);
  if (url.endsWith("/v1/messages/publish")) {
    wire = { status: response.status, body: await response.clone().text() };
  }
  return response;
};

const envoy = createEnvoyClient({
  baseUrl: request.listener,
  fetch: recorded,
  ...(request.token === "" ? {} : { credential: bearerCredential(request.token) }),
});

interface Held {
  readonly close: () => Promise<void>;
}
const held = new Map<string, Held>();

async function publish(command: Command) {
  wire = undefined;
  let error: string | undefined;
  try {
    await envoy.publish({
      topic: String(command.topic),
      message: String(command.message),
      source: "agent",
      sourceSessionID: String(command.source_session),
      idempotencyKey: String(command.key),
      keep: command.keep === true,
    });
  } catch (caught) {
    error = String(caught);
  }
  say({ kind: "published", ref: command.ref, status: wire?.status ?? 0, body: wire?.body ?? "", error });
}

async function hold(command: Command) {
  const session = String(command.session);
  const nc = await connect({ servers: request.nats, name: `pairs-${session}` });
  const consumer = createConsumerDelivery({
    sessionID: session,
    host: {
      deliver: (frame: { readonly data: string; readonly subject: string; done(): void }) => {
        say({ kind: "input", session, subject: frame.subject, data: frame.data });
        frame.done();
      },
      gap: (notice: { readonly kind: string; readonly message: string }) => {
        say({ kind: "gap", session, gap: notice.kind, message: notice.message });
      },
      log: (message: string, error?: unknown) => {
        console.error(`role-message-pairs: ${session}: ${message}${error === undefined ? "" : ` ${String(error)}`}`);
      },
    },
    publish: (reply: string, body: string) => nc.publish(reply, body),
    ledger: { delivered: () => false, liveFailed: async () => false },
    persist: () => true,
  });
  const subscription = nc.subscribe(consumer.subject);
  void (async () => {
    for await (const message of subscription) consumer.receive(message);
  })();
  await nc.flush();
  const registered = await registerWithRelay({
    relay: consumer,
    ownAgentSubject: legacyAgentSubject(session),
    followed: () => [],
    outage: { noRelay: () => undefined, refused: () => undefined, accepted: () => undefined },
    counts: () => false,
    send: (topics: readonly string[], asked: unknown) =>
      envoy.subscribe({
        sessionID: session,
        directory: request.directory,
        topics,
        port: 0,
        title: "role message pairs",
        driving: false,
        selfSubscribed: true,
        plugin: { name: manifest.name, version: manifest.version },
        delivery: asked,
      }),
    answered: (result: { readonly delivery: unknown }) => consumer.answered(result.delivery),
    drop: (topics: readonly string[], reason: string) => say({ kind: "refused", session, topics, reason }),
    log: (line: string) => console.error(`role-message-pairs: ${session}: ${line}`),
  });
  held.set(session, {
    close: async () => {
      consumer.close("shutdown");
      await nc.drain().catch(() => undefined);
    },
  });
  const answer = await envoy.setRole({ sessionID: session, role: String(command.role) });
  say({ kind: "held", session, role: command.role, delivery: registered.delivery, answer });
}

async function drop(command: Command) {
  const session = String(command.session);
  await held.get(session)?.close();
  held.delete(session);
  await envoy.unregisterSession({ sessionID: session });
  say({ kind: "dropped", session });
}

say({ kind: "client", plugin, bundle: import.meta.path, runtime: process.execPath });
for await (const line of console) {
  if (line.trim() === "") continue;
  const command = JSON.parse(line) as Command;
  try {
    if (command.op === "publish") await publish(command);
    else if (command.op === "hold") await hold(command);
    else if (command.op === "drop") await drop(command);
    else say({ kind: "error", op: command.op, error: "unknown op" });
  } catch (caught) {
    say({ kind: "error", op: command.op, session: command.session, error: String(caught) });
  }
}
for (const session of held.values()) await session.close();
process.exit(0);
