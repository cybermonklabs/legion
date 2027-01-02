import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { importDpopKey } from "../../../packages/cipher-client/src/dpop";
import { projectedToken } from "../../../packages/cipher-client/src/projected-token";
import { type BrokerToken, BrokerTokenClient } from "../../../packages/cipher-client/src/token-client";
import { ENVOY_PRESENCE_PROTOCOL } from "../../../packages/contracts/src/envoy-native";
import type { NatsToken, NatsTokenFunctions } from "../../../packages/envoy-client/src/nats-credential";
import { brokerSignIn, openSessionMail, type SessionGiven } from "../../../packages/envoy-client/src/native/mail-open";

/** One session of the client library, without an agent: it signs in at the real broker, opens its mail and says what it hears. */
const required = (name: string): string => {
  const value = process.env[name];
  if (value === undefined || value === "") throw new Error(`${name} is required`);
  return value;
};
const broker = required("PROBE_BROKER");
const issuer = required("PROBE_ISSUER");
const servers = required("PROBE_SERVERS").split(",");
const session = process.env.PROBE_SESSION ?? randomUUID();
const topic = process.env.PROBE_TOPIC ?? "notifications.dispatch.issue.NAT.NAT-1.comment.created";
const stayMs = Number(process.env.PROBE_STAY_MS ?? "0");
const say = (event: string, details: object = {}): void =>
  console.log(JSON.stringify({ at: Date.now(), event, ...details }, (_key, value) => (typeof value === "bigint" ? String(value) : value)));

async function post(url: string, body: object, bearer?: string): Promise<Record<string, string>> {
  const answer = await fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json", ...(bearer === undefined ? {} : { Authorization: `Bearer ${bearer}` }) },
    body: JSON.stringify(body),
  });
  const text = await answer.text();
  if (!answer.ok) throw new Error(`${new URL(url).pathname} answered ${answer.status}: ${text.slice(0, 400)}`);
  return JSON.parse(text) as Record<string, string>;
}
const account = required("PROBE_ACCOUNT");
const mint = async (subject: string, audience: string, pod: string): Promise<string> => {
  const { token } = await post(`${issuer}/_dev/mint`, { subject, audience, pod_uid: pod });
  if (token === undefined) throw new Error("the issuer minted no token");
  return token;
};
/** Registers a session at the broker, as the daemon does for a pod, and gives the client that trades for its tokens. */
async function signedIn(name: string, paths: readonly string[]): Promise<BrokerTokenClient> {
  const pod = `pod-of-${name}`;
  await post(
    `${broker}/v1/oauth/exchange/pod-sessions`,
    { pod_token: await mint(account, required("PROBE_ENROL_AUDIENCE"), pod), session: name },
    await mint(required("PROBE_REGISTRAR"), required("PROBE_ENROL_AUDIENCE"), "pod-of-registrar")
  );
  say("registered", { session: name });
  const identityFile = `${required("PROBE_DIR")}/identity-${name}`;
  await writeFile(identityFile, await mint(account, required("PROBE_EXCHANGE_AUDIENCE"), pod), { mode: 0o600 });
  const pair = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true, ["sign", "verify"]);
  const der = Buffer.from(await crypto.subtle.exportKey("pkcs8", pair.privateKey)).toString("base64");
  const pem = `-----BEGIN PRIVATE KEY-----\n${der.match(/.{1,64}/g)?.join("\n")}\n-----END PRIVATE KEY-----\n`;
  return new BrokerTokenClient({
    brokerUrl: broker,
    key: await importDpopKey(pem, "the session's key"),
    subject: projectedToken(identityFile, "identityFile"),
    session: name,
    paths,
  });
}
const client = await signedIn(session, ["legacy", "native"]);
const given = (token: BrokerToken): NatsToken => ({ token, key: client.key, session, renewsAt: client.renewalOf(token) });
const tokens: NatsTokenFunctions = {
  trade: async (signal, waitForReady) => {
    const token = await client.token(signal, { waitForReady });
    say("token", { path: token.path, problem: token.pathProblem, listDiffers: token.listDiffers });
    return given(token);
  },
  held: () => {
    const token = client.inHand();
    return token === undefined ? undefined : given(token);
  },
  drop: ({ token }) => client.drop(token.accessToken),
};
const instance = randomUUID();
interface News {
  readonly answered: readonly string[];
  readonly list?: { readonly topics: readonly string[] };
  readonly refused: readonly { readonly topic: string }[];
}
const follow = { id: randomUUID(), topic, kind: "follow" } as const;
const followed = Promise.withResolvers<News>();
const plain = (_key: string, value: unknown): unknown => (typeof value === "bigint" ? String(value) : value);
const messages = ["direct", "topic"].map((way) => ({ way, words: `native-probe-${way}-${randomUUID()}`, times: 0 }));
const mail = openSessionMail({
  session,
  process: instance,
  signIn: brokerSignIn({
    env: {},
    session,
    tokens,
    servers: { urls: servers, setting: "PROBE_SERVERS" },
    connectionName: `native-probe-${session}`,
    warn: (text) => say("warn", { text }),
  }),
  presence: () => ({
    protocol: ENVOY_PRESENCE_PROTOCOL,
    session_id: session,
    client_instance_id: instance,
    instance_missing: false,
    plugin: "native-probe",
    plugin_version: "0.0.0",
    machine_id: "native-probe",
    host: "native-probe",
    dir: "/tmp",
    title: "native probe",
    capabilities: [],
  }),
  log: (level, text) => say("log", { level, text }),
  host: {
    give: (item: SessionGiven | { readonly kind: string }) => {
      const shown = JSON.stringify(item, plain);
      say("given", { kind: item.kind, shown: shown.slice(0, 1_500) });
      for (const message of messages) if (shown.includes(message.words)) message.times += 1;
      (item as SessionGiven).answer("handled" as never);
    },
    tell: (role: object, word: object) => say("role", { role, word }),
    tellSession: (notice: object) => say("session", { notice }),
    save: async (news: News) => {
      say("save", { news });
      if (news.answered.includes(follow.id)) followed.resolve(news);
    },
    wholeList: async () => [],
  } as never,
  start: { changes: [], listConfirmedAt: 0, projectRecord: "none", isNew: true },
});
const within = async (what: string, done: Promise<unknown>): Promise<void> => {
  const late = Promise.withResolvers<never>();
  const timer = setTimeout(() => late.reject(new Error(`${what} did not come in 60 seconds; the mail's state: ${JSON.stringify(mail.status(), (_k, v) => (typeof v === "bigint" ? String(v) : v))}`)), 60_000);
  try {
    await Promise.race([done, late.promise]);
  } finally {
    clearTimeout(timer);
  }
};
try {
  await within("the first list", mail.ready);
  say("ready", { status: mail.status() });
  mail.change([follow]);
  await within("the answer to the follow", followed.promise);
  const news = await followed.promise;
  if (news.refused.some((refusal) => refusal.topic === topic) || news.list?.topics.includes(topic) !== true)
    throw new Error(`the read service did not take the follow of ${topic}: ${JSON.stringify(news.refused)}`);
  say("followed", { topic, topics: news.list.topics });
  const program = process.env.PROBE_SAY ?? "";
  if (program !== "") {
    const ofMail = process.env.PROBE_SAY_SERVERS ? ["-mail-servers", servers.join(","), "-mail-seed-file", required("PROBE_MAIL_SEED_FILE")] : [];
    const start = ["-servers", process.env.PROBE_SAY_SERVERS ?? servers.join(","), "-seed-file", required("PROBE_SEED_FILE"), ...ofMail];
    const [direct, onTopic] = messages.map(({ words }) => words) as [string, string];
    const saying = Bun.spawn([program, ...start, "say", session, direct, topic, onTopic], { stdout: "inherit", stderr: "inherit" });
    const wrote = await saying.exited;
    say("delivered", { messages, status: mail.status() });
    const wrong = messages.filter(({ times }) => times !== 1);
    if (wrote !== 0) throw new Error("fan-out did not write one copy of each message");
    if (wrong.length > 0) throw new Error(`not once: ${wrong.map(({ way, times }) => `${way} ${times} times`).join(", ")}`);
  }
  const listener = process.env.PROBE_LISTENER ?? "";
  if (listener !== "") {
    const sent = { way: "listener", words: `native-probe-listener-${randomUUID()}`, times: 0 };
    messages.push(sent);
    const sender = randomUUID();
    const onRelay = await signedIn(sender, ["legacy"]);
    const { accessToken, path } = await onRelay.token();
    const send = "/v1/messages/send";
    const answer = await fetch(`${listener}${send}`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `DPoP ${accessToken}`,
        DPoP: await onRelay.key.proof({ method: "POST", url: `${required("PROBE_LISTENER_NAME")}${send}`, accessToken }),
      },
      body: JSON.stringify({ target_session: session, source: "agent", source_session: sender, message: sent.words }),
      signal: AbortSignal.timeout(30_000),
    });
    const body = (await answer.text()).slice(0, 800);
    await Bun.sleep(5_000);
    say("sent-by-the-listener", { sender, senderPath: path, status: answer.status, body, times: sent.times });
  }
  if (stayMs > 0) await Bun.sleep(stayMs);
  await mail.close(5_000);
  say("passed");
  process.exit(0);
} catch (error) {
  say("failed", { error: error instanceof Error ? error.message : String(error) });
  process.exit(1);
}
