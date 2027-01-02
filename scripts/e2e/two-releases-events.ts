import { readFileSync } from "node:fs";
import { resolve } from "node:path";

interface Request {
  readonly root: string;
  readonly listener: string;
  readonly token: string;
  readonly nats: string;
  readonly session: string;
  readonly issue: string;
  readonly directory: string;
  readonly seconds: number;
}

interface WireEvent {
  readonly type: unknown;
  readonly state: unknown;
}

function field(value: unknown, name: string): unknown {
  if (typeof value !== "object" || value === null || !(name in value)) return undefined;
  return Reflect.get(value, name);
}

const raw = process.env.TWO_RELEASES_EVENTS_REQUEST;
if (raw === undefined || raw === "") {
  console.error("two-releases-events: TWO_RELEASES_EVENTS_REQUEST is unset");
  process.exit(2);
}
const request = JSON.parse(raw) as Request;
const root = resolve(request.root);
const client = resolve(root, "packages/envoy-client/src");
const transport = await import(resolve(client, "transport.ts"));
const bearer = await import(resolve(client, "bearer.ts"));
const consumerDelivery = await import(resolve(client, "consumer-delivery.ts"));
const relayRegistration = await import(resolve(client, "relay-registration.ts"));
const delivery = await import(resolve(client, "delivery.ts"));
const dispatchOwner = await import(resolve(client, "dispatch-owner.ts"));
const subject = await import(resolve(root, "packages/contracts/src/subject.ts"));
const { connect } = await import(Bun.resolveSync("@nats-io/transport-node", client));
const { decode } = await import(Bun.resolveSync("@toon-format/toon", client));
const manifest: unknown = JSON.parse(
  readFileSync(resolve(root, "packages/pi-envoy/package.json"), "utf8")
);
const plugin = { name: String(field(manifest, "name")), version: String(field(manifest, "version")) };

const say = (line: Record<string, unknown>) => {
  process.stdout.write(`${JSON.stringify(line)}\n`);
};

function wireEvent(data: string): WireEvent | undefined {
  try {
    const carried = field(JSON.parse(data), "payload");
    const event = typeof carried === "string" ? JSON.parse(carried) : carried;
    return { type: field(event, "type"), state: field(field(event, "payload"), "state") };
  } catch {
    return undefined;
  }
}

function shownOf(card: string): unknown {
  try {
    return decode(card);
  } catch (error) {
    return { undecodable: String(error) };
  }
}

const { promise: held, resolve: shown } = Promise.withResolvers<void>();

const nc = await connect({ servers: request.nats, name: `omp-${request.session}` });
const consumer = consumerDelivery.createConsumerDelivery({
  sessionID: request.session,
  host: {
    deliver: (frame: { readonly data: string; readonly subject: string; done(): void }) => {
      const rendered = delivery.renderInbound(frame.data, request.session, frame.subject);
      const wire = wireEvent(frame.data);
      if (wire?.type === "check.state_changed") {
        say({
          kind: "card",
          subject: frame.subject,
          state: wire.state ?? null,
          skip: rendered.skip,
          card: rendered.content,
          shown: rendered.skip ? null : shownOf(rendered.content),
        });
        if (wire.state === "yes") shown();
      }
      frame.done();
    },
    gap: (notice: { readonly kind: string; readonly message: string }) => {
      say({ kind: "gap", gap: notice.kind, message: notice.message });
    },
    log: (message: string, error?: unknown) => {
      console.error(`two-releases-events: ${message}${error === undefined ? "" : ` ${String(error)}`}`);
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

const envoy = transport.createEnvoyClient({
  baseUrl: request.listener,
  fetch,
  credential: bearer.bearerCredential(request.token),
});
const topic = dispatchOwner.issueTopic(request.issue).topic;
const registered = await relayRegistration.registerWithRelay({
  relay: consumer,
  ownAgentSubject: subject.legacyAgentSubject(request.session),
  followed: () => [topic],
  outage: { noRelay: () => undefined, refused: () => undefined, accepted: () => undefined },
  counts: () => false,
  send: (topics: readonly string[], asked: unknown) =>
    envoy.subscribe({
      sessionID: request.session,
      directory: request.directory,
      topics,
      port: 0,
      title: "two releases events",
      driving: false,
      selfSubscribed: true,
      plugin: { name: plugin.name, version: plugin.version },
      delivery: asked,
    }),
  answered: (result: { readonly delivery: unknown }) => consumer.answered(result.delivery),
  drop: (topics: readonly string[], reason: string) => say({ kind: "dropped", topics, reason }),
  log: (line: string) => console.error(`two-releases-events: ${line}`),
});
say({
  kind: "ready",
  topic,
  topics: registered.topics,
  delivery: registered.delivery,
  plugin: `${plugin.name}@${plugin.version}`,
});

const timedOut = await Promise.race([
  held.then(() => false),
  Bun.sleep(request.seconds * 1000).then(() => true),
]);
if (timedOut) say({ kind: "timeout", seconds: request.seconds });
consumer.close("shutdown");
await nc.drain().catch(() => undefined);
process.exit(0);
