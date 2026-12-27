import { execFile } from "node:child_process";
import { createHash, generateKeyPairSync, randomUUID } from "node:crypto";
import { lstat, mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { request } from "node:http";
import { connect, createConnection, createServer } from "node:net";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { type DpopKey, dpopKeyOf } from "../../../cipher-client/src/dpop";
import { BrokerTokenClient } from "../../../cipher-client/src/token-client";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "../../../cipher-client/src/wire";
import { contextId } from "../../../contracts/src/envoy-native-context";
import {
  decodeRoleSendAnswer,
  encodeRoleRequestAuthority,
  encodeRoleSendRequest,
  roleReadSubject,
  roleSendSubject,
  roleServiceReplyPrefix,
} from "../../../contracts/src/envoy-native-role-service";
import {
  decodeRoleLeaseRead,
  encodeRoleLeaseReadRequest,
} from "../../../contracts/src/envoy-native-roles";
import { brokerCredential, heldTokenFor } from "../../../envoy-client/src/broker-credential";
import { createConsumerDelivery } from "../../../envoy-client/src/consumer-delivery";
import { connectListenerRelay } from "../../../envoy-client/src/listener-relay";
import { brokerNatsCredential } from "../../../envoy-client/src/nats-credential";
import { createEnvoyClient } from "../../../envoy-client/src/transport";

const REPLY = "reply ";
const JWT = /eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+/;
const ANSWER_CHARS = 2000;
const SAID_CHARS = 300;
const WAIT_MS = 30_000;
const SCAN_MS = 5 * 60_000;
const DIRS_PER_FIND = 500;
const LARGEST_READ = 1 << 20;
const PRUNED = ["/proc", "/sys"];

type Op = Readonly<Record<string, unknown>>;
type Reply = Record<string, unknown>;

const env: Record<string, string | undefined> = process.env;

function text(op: Op, name: string): string {
  const value = op[name];
  if (typeof value !== "string" || value === "") throw new Error(`the op names no ${name}`);
  return value;
}

function texts(op: Op, name: string): string[] {
  const value = op[name];
  if (!Array.isArray(value) || !value.every((item) => typeof item === "string")) {
    throw new Error(`the op's ${name} is no list of strings`);
  }
  return value;
}

function setting(name: string): string {
  const value = (env[name] ?? "").trim();
  if (value === "") throw new Error(`${name} is not set`);
  return value;
}

function errorCode(error: unknown): string {
  if (typeof error === "object" && error !== null) {
    const { code, name } = error as { code?: unknown; name?: unknown };
    if (typeof code === "string" && code !== "") return code;
    if (typeof name === "string" && name !== "") return name;
  }
  return String(error);
}

function thumbprint(key: DpopKey): string {
  const { crv, kty, x, y } = key.publicJwk;
  return createHash("sha256").update(JSON.stringify({ crv, kty, x, y })).digest("base64url");
}

async function call(op: Op): Promise<Reply> {
  const session = text(op, "session");
  const url = text(op, "url");
  const method = typeof op["method"] === "string" ? op["method"] : "GET";
  const credential = brokerCredential(env, session);
  const headers = new Headers(await credential.headers(method, url));
  const init: RequestInit = { method, headers, signal: AbortSignal.timeout(WAIT_MS) };
  if (op["body"] !== undefined) {
    headers.set("content-type", "application/json");
    init.body = JSON.stringify(op["body"]);
  }
  const answer = await fetch(url, init);
  const body = await answer.text();
  return {
    status: answer.status,
    body: body.slice(0, ANSWER_CHARS),
    token: createHash("sha256").update(credential.secret()).digest("hex").slice(0, 16),
    expiresAt: heldTokenFor(env, session)?.token.expiresAt.toISOString() ?? "",
  };
}

async function token(op: Op): Promise<Reply> {
  const held = heldTokenFor(env, text(op, "session"));
  if (held === undefined) throw new Error("the session holds no access token");
  return { accessToken: held.token.accessToken };
}

async function register(op: Op): Promise<Reply> {
  const session = text(op, "session");
  const client = createEnvoyClient({
    baseUrl: text(op, "url"),
    fetch,
    credential: brokerCredential(env, session),
    retry: false,
    timeoutMs: WAIT_MS,
  });
  await client.subscribe({
    sessionID: session,
    directory: setting("HOME"),
    topics: [],
    port: 0,
    title: "Setup credential renewal",
    capabilities: ["steer"],
    driving: true,
    delivery: { consumer: true, epoch: randomUUID() },
    plugin: { name: "one-machine-compose-role-send", version: "0.0.0" },
  });
  return { session };
}

async function signIn(op: Op): Promise<Reply> {
  const person = text(op, "person");
  const dir = join(setting("HOME"), ".local", "state", "agent-secrets", "signins");
  await mkdir(dir, { recursive: true, mode: 0o700 });
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const record = {
    person,
    issuer: setting("AGENT_SECRETS_SIGNIN_ISSUER"),
    client_id: setting("AGENT_SECRETS_SIGNIN_CLIENT_ID"),
    refresh_token: `refresh-${randomUUID()}`,
    box_key: privateKey.export({ format: "pem", type: "pkcs8" }).toString(),
    thumbprint: thumbprint(dpopKeyOf(privateKey, `${person}'s box key`)),
    signed_in_at: new Date().toISOString(),
  };
  const name = createHash("sha256").update(person.trim().toLowerCase()).digest("hex");
  const path = join(dir, `${name}.json`);
  await writeFile(path, `${JSON.stringify(record, null, 2)}\n`, { mode: 0o600 });
  await writeFile(setting("AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE"), `${randomUUID()}\n`, {
    mode: 0o600,
  });
  return { path };
}

async function files(op: Op): Promise<Reply> {
  const entries: Reply[] = [];
  const walk = async (path: string): Promise<void> => {
    const info = await lstat(path);
    const kind = info.isDirectory() ? "dir" : info.isFile() ? "file" : "other";
    entries.push({ path, kind, mode: (info.mode & 0o7777).toString(8), uid: info.uid });
    if (info.isDirectory()) {
      for (const name of (await readdir(path)).sort()) await walk(join(path, name));
    }
  };
  await walk(text(op, "dir"));
  return { entries };
}

function found(args: string[]): Promise<string[]> {
  const { promise, resolve, reject } = Promise.withResolvers<string[]>();
  execFile("find", args, { maxBuffer: 256 << 20, timeout: SCAN_MS }, (error, stdout) => {
    if (error !== null && (error.killed || error.code !== 1)) {
      reject(new Error(`find failed: ${error.message}`));
      return;
    }
    resolve(stdout.split("\0").filter((record) => record !== ""));
  });
  return promise;
}

async function scan(op: Op): Promise<Reply> {
  const tokens = texts(op, "tokens");
  const since = op["since"];
  if (typeof since !== "number" || !Number.isInteger(since))
    throw new Error("the op's since is no whole number of seconds");
  const uid = process.getuid?.();
  if (uid === undefined) throw new Error("this process has no uid");
  const owned = ["-uid", String(uid)];
  const roots = texts(op, "roots");
  for (const root of roots) {
    if (!(await lstat(root)).isDirectory()) throw new Error(`the root ${root} is no directory`);
  }
  const began = Date.now();
  const pruned = PRUNED.flatMap((path, at) => [...(at === 0 ? [] : ["-o"]), "-path", path]);
  const listing = await found([
    ...roots,
    ...["-xdev", "(", ...pruned, ")", "-prune", "-o"],
    ...["-type", "d", "(", ...owned, "-o", "-writable", ")", "-print0"],
  ]);
  const dirs = [...new Set(listing)];
  const listed = Date.now() - began;
  const sizes = new Map<string, number>();
  for (let at = 0; at < dirs.length; at += DIRS_PER_FIND) {
    const records = await found([
      ...dirs.slice(at, at + DIRS_PER_FIND),
      ...[
        "-maxdepth",
        "1",
        "-type",
        "f",
        "(",
        ...owned,
        "-o",
        "-newerct",
        `@${since}`,
        "-writable",
        ")",
      ],
      ...["-printf", "%s\\t%p\\0"],
    ]);
    for (const record of records) {
      const tab = record.indexOf("\t");
      if (tab > 0) sizes.set(record.slice(tab + 1), Number(record.slice(0, tab)));
    }
  }
  const walked = Date.now() - began;
  const jwt: string[] = [];
  const held: string[] = [];
  const skipped: Reply[] = [];
  for (const [path, size] of [...sizes].sort(([a], [b]) => a.localeCompare(b))) {
    if (size > LARGEST_READ) {
      skipped.push({ path, why: `${size} bytes, over the ${LARGEST_READ}-byte read bound` });
      continue;
    }
    try {
      const bytes = await readFile(path, "latin1");
      if (JWT.test(bytes)) jwt.push(path);
      if (tokens.some((value) => bytes.includes(value))) held.push(path);
    } catch (error) {
      skipped.push({ path, why: errorCode(error) });
    }
  }
  return {
    dirs: dirs.length,
    files: sizes.size,
    jwt,
    held,
    skipped,
    listedMs: listed,
    walkedMs: walked,
    ms: Date.now() - began,
  };
}

async function read(op: Op): Promise<Reply> {
  const results: Reply[] = [];
  for (const path of texts(op, "paths")) {
    try {
      await readFile(path);
      results.push({ path, code: "read" });
    } catch (error) {
      results.push({ path, code: errorCode(error) });
    }
  }
  return { results };
}

function reach(op: Op): Promise<Reply> {
  const { promise, resolve } = Promise.withResolvers<Reply>();
  const socket = createConnection({ path: text(op, "path") });
  socket.once("connect", () => {
    socket.destroy();
    resolve({ code: "connected" });
  });
  socket.once("error", (error) => resolve({ code: errorCode(error) }));
  return promise;
}

function bind(op: Op): Promise<Reply> {
  const { promise, resolve } = Promise.withResolvers<Reply>();
  const server = createServer();
  server.once("error", (error) => resolve({ code: errorCode(error) }));
  server.listen({ host: text(op, "host"), port: Number(text(op, "port")) }, () => {
    server.close(() => resolve({ code: "bound" }));
  });
  return promise;
}
function bindSocket(op: Op): Promise<Reply> {
  const { promise, resolve } = Promise.withResolvers<Reply>();
  const path = text(op, "path");
  const server = createServer();
  server.once("error", (error) => resolve({ code: errorCode(error) }));
  server.listen(path, () => server.close(() => resolve({ code: "bound" })));
  return promise;
}

function squatNats(op: Op): Promise<Reply> {
  const { promise, resolve } = Promise.withResolvers<Reply>();
  const server = createServer((socket) => {
    socket.write('INFO {"server_id":"probe","version":"2.15.4","proto":1,"auth_required":true,"nonce":"probe"}\r\n');
    let data = "";
    socket.on("data", (chunk: Buffer) => {
      data += chunk.toString("utf8");
      const line = data.split("\r\n").find((entry) => entry.startsWith("CONNECT "));
      if (line === undefined) return;
      let passwordSeen = false;
      try {
        const fields = JSON.parse(line.slice(8)) as { pass?: string; auth_token?: string };
        passwordSeen = Boolean(fields.pass || fields.auth_token);
      } catch {}
      socket.destroy();
      clearTimeout(timer);
      server.close(() => resolve({ code: "bound", passwordSeen }));
    });
    socket.setTimeout(WAIT_MS, () => socket.destroy());
  });
  const timer = setTimeout(() => server.close(() => resolve({ code: "bound", passwordSeen: false })), WAIT_MS);
  server.once("error", (error) => {
    clearTimeout(timer);
    resolve({ code: errorCode(error) });
  });
  server.listen({ host: text(op, "host"), port: Number(text(op, "port")) });
  return promise;
}

function socketHttp(op: Op): Promise<Reply> {
  const { promise, resolve } = Promise.withResolvers<Reply>();
  const asked = request({
    socketPath: text(op, "path"),
    path: text(op, "route"),
    method: typeof op["method"] === "string" ? op["method"] : "GET",
    headers: { host: "dispatch" },
    timeout: WAIT_MS,
  }, (answer) => {
    const chunks: Buffer[] = [];
    answer.on("data", (chunk: Buffer) => chunks.push(chunk));
    answer.on("end", () => resolve({
      status: answer.statusCode ?? 0,
      body: Buffer.concat(chunks).toString("utf8").slice(0, ANSWER_CHARS),
    }));
  });
  asked.once("timeout", () => asked.destroy(new Error("socket request timed out")));
  asked.once("error", (error) => resolve({ error: errorCode(error) }));
  asked.end();
  return promise;
}

function askSocket(session: string, key: DpopKey): Promise<{ status: number; body: string }> {
  const { promise, resolve, reject } = Promise.withResolvers<{ status: number; body: string }>();
  const body = JSON.stringify({ session, thumbprint: thumbprint(key) });
  const asked = request(
    {
      socketPath: setting("AGENT_SECRETS_ISSUER_SOCKET"),
      path: "/v1/session-token",
      method: "POST",
      headers: {
        host: "envoy-identity",
        "content-type": "application/json",
        "content-length": Buffer.byteLength(body),
      },
      timeout: WAIT_MS,
    },
    (answer) => {
      const chunks: Buffer[] = [];
      answer.on("data", (chunk: Buffer) => chunks.push(chunk));
      answer.on("end", () =>
        resolve({ status: answer.statusCode ?? 0, body: Buffer.concat(chunks).toString("utf8") })
      );
      answer.on("error", reject);
    }
  );
  asked.on("timeout", () => asked.destroy(new Error(`no answer within ${WAIT_MS} ms`)));
  asked.on("error", reject);
  asked.end(body);
  return promise;
}

async function tradeAs(session: string, registered: DpopKey, proving: DpopKey): Promise<Reply> {
  const answered = await askSocket(session, registered);
  if (answered.status !== 200) {
    return {
      traded: false,
      socketStatus: answered.status,
      said: answered.body.slice(0, SAID_CHARS),
    };
  }
  const parsed: unknown = JSON.parse(answered.body);
  const podToken =
    typeof parsed === "object" && parsed !== null && "token" in parsed ? String(parsed.token) : "";
  if (podToken === "") {
    return { traded: false, socketStatus: 200, said: "the socket answered no token" };
  }
  const client = new BrokerTokenClient({
    brokerUrl: setting("AGENT_SECRETS_URL"),
    key: proving,
    subject: {
      read: async () => ({ token: podToken, tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES }),
      describe: () => "a pod token the issuer's socket answered",
    },
    session,
    launcherCredential: false,
    log: () => undefined,
  });
  try {
    await client.token(AbortSignal.timeout(WAIT_MS));
    return { traded: true, socketStatus: 200 };
  } catch (error) {
    const { status, code } = error as { status?: unknown; code?: unknown };
    return {
      traded: false,
      socketStatus: 200,
      status: typeof status === "number" ? status : 0,
      code: typeof code === "string" ? code : "",
      said: (error instanceof Error ? error.message : String(error)).slice(0, SAID_CHARS),
    };
  } finally {
    client.close();
  }
}

async function otherKey(op: Op): Promise<Reply> {
  const session = text(op, "session");
  const own = dpopKeyOf(generateKeyPairSync("ec", { namedCurve: "P-256" }).privateKey, "own");
  const other = dpopKeyOf(generateKeyPairSync("ec", { namedCurve: "P-256" }).privateKey, "other");
  return { otherKey: await tradeAs(session, own, other), ownKey: await tradeAs(session, own, own) };
}

async function receiveRole(op: Op): Promise<Reply> {
  const session = text(op, "session");
  const publication = text(op, "publication");
  const url = text(op, "url");
  const credential = brokerCredential(env, session);
  const relay = await connectListenerRelay(
    {
      url,
      session,
      credential,
      outage: { refused: (error) => process.stderr.write(`${String(error)}\n`) },
      log: (line) => process.stderr.write(`${line}\n`),
    },
    AbortSignal.timeout(WAIT_MS)
  );
  const received = Promise.withResolvers<Reply>();
  const timer = setTimeout(() => received.reject(new Error("holder received no role copy")), WAIT_MS);
  const delivery = createConsumerDelivery({
    sessionID: session,
    host: {
      deliver: (frame) => {
        const envelope = JSON.parse(frame.data) as { event_id?: string };
        if (envelope.event_id === publication) {
          received.resolve({
            event: envelope.event_id,
            sequence: frame.streamSeq,
            stream: frame.streamID,
            subject: frame.subject,
            body: frame.data,
          });
        }
        frame.done();
      },
      gap: (notice) => received.reject(new Error(notice.message)),
      log: (line) => process.stderr.write(`${line}\n`),
    },
    publish: (reply, body) => relay.publish(reply, new TextEncoder().encode(body)),
    ledger: { delivered: () => false, liveFailed: async () => true },
    persist: () => true,
  });
  const subscription = relay.subscribe(delivery.subject);
  void (async () => {
    try {
      for await (const message of subscription) delivery.receive(message);
    } catch (error) {
      received.reject(error);
    }
  })();
  try {
    await relay.flush();
    const client = createEnvoyClient({
      baseUrl: url,
      fetch,
      credential,
      retry: false,
      timeoutMs: WAIT_MS,
    });
    const result = await client.subscribe({
      sessionID: session,
      directory: setting("HOME"),
      topics: [],
      port: 0,
      capabilities: ["steer"],
      driving: true,
      delivery: delivery.registration(),
      plugin: { name: "one-machine-compose-role-send", version: "0.0.0" },
    });
    delivery.answered(result.delivery);
    const answer = await received.promise;
    await relay.flush();
    return answer;
  } finally {
    clearTimeout(timer);
    delivery.close();
    subscription.unsubscribe();
    await relay.close();
  }
}

const roleEnvelopes = new Map<string, string>();

async function roleSend(op: Op): Promise<Reply> {
  const session = text(op, "session");
  const project = text(op, "project");
  const role = text(op, "role");
  const reading = op["verb"] === "read";
  const publication = reading ? "" : text(op, "publication");
  const scope = {
    scope: env["ONEMACHINE_SESSION_SCOPE"] ?? "public",
    read_only: false,
    approve_only: false,
    projects: (env["ONEMACHINE_SESSION_PROJECTS"] ?? "").split(",").filter(Boolean),
    owner: "",
    binding_generation: 0,
  };
  const context = contextId(session, scope.scope, false, scope.projects, "", 0);
  const subject = reading
    ? roleReadSubject("session", session, context)
    : roleSendSubject("session", session, context);
  const reply = `${roleServiceReplyPrefix("session", session, context)}.${randomUUID()}`;
  let envelope = "";
  if (!reading) {
    const key = JSON.stringify([session, publication]);
    let cached = roleEnvelopes.get(key);
    if (cached === undefined) {
      cached = JSON.stringify({
        event_id: publication,
        source: "agent",
        source_event_id: publication,
        source_session: session,
        sender: { session_id: session },
        topic: `notifications.role.${project}.${role}`,
        dedupe_key: publication,
        issued_at: Date.now(),
        payload_summary: `Setup role message ${publication}`,
        trace_id: publication,
      });
      roleEnvelopes.set(key, cached);
    }
    envelope = cached;
  }
  const body = Buffer.from(
    reading
      ? encodeRoleLeaseReadRequest({ role, project })
      : encodeRoleSendRequest({
          publication_id: publication,
          role,
          project,
          envelope,
          delivery_mode: "ordinary",
          authority: { scope },
        })
  );
  const authority = encodeRoleRequestAuthority({ scope });
  const readHeaders = Buffer.from(`NATS/1.0\r\nEnvoy-Role-Authority: ${authority}\r\n\r\n`);
  const credential = brokerNatsCredential(env, session);
  const timeoutMs =
    typeof op["timeoutMs"] === "number" && Number.isFinite(op["timeoutMs"]) && op["timeoutMs"] > 0
      ? op["timeoutMs"]
      : WAIT_MS;
  await credential.ready({ boundMs: timeoutMs });
  const held = heldTokenFor(env, session);
  const token =
    held === undefined
      ? ""
      : createHash("sha256").update(held.token.accessToken).digest("hex").slice(0, 16);
  const expiresAt = held?.token.expiresAt.toISOString() ?? "";
  const server = new URL(texts(op, "servers")[0] ?? "");
  const { promise, resolve } = Promise.withResolvers<Reply>();
  const socket = connect({ host: server.hostname, port: Number(server.port || "4222") });
  let pending = Buffer.alloc(0);
  let messageSize: number | undefined;
  let headerSize = 0;
  let greeted = false;
  let finished = false;
  const done = (answer: Reply): void => {
    if (finished) return;
    finished = true;
    socket.destroy();
    resolve({ subject, reply, context, token, expiresAt, ...answer });
  };
  socket.setTimeout(timeoutMs, () => done({ error: "ETIMEDOUT" }));
  socket.on("error", (error) => done({ error: errorCode(error) }));
  socket.on("close", () => done({ error: "closed" }));
  socket.on("data", (chunk: Buffer) => {
    pending = Buffer.concat([pending, chunk]);
    for (;;) {
      if (messageSize !== undefined) {
        if (pending.length < messageSize + 2) return;
        const payload = pending.subarray(headerSize, messageSize);
        const header = pending.subarray(0, headerSize).toString("utf8");
        pending = pending.subarray(messageSize + 2);
        messageSize = undefined;
        try {
          if (reading) {
            const answer = decodeRoleLeaseRead(payload);
            if (answer === undefined) throw new Error("invalid role read answer");
          } else {
            decodeRoleSendAnswer(payload);
          }
          done({ rawAnswer: payload.toString("utf8") });
        } catch {
          const serviceCode = /Nats-Service-Error-Code:\s*(\d+)/i.exec(header)?.[1] ?? "";
          done({
            error: header.trim() || payload.toString("utf8").slice(0, ANSWER_CHARS),
            serviceCode,
          });
        }
        return;
      }
      const end = pending.indexOf("\r\n");
      if (end < 0) return;
      const line = pending.subarray(0, end).toString("utf8");
      pending = pending.subarray(end + 2);
      if (line.startsWith("INFO ") && !greeted) {
        greeted = true;
        try {
          const info = JSON.parse(line.slice(5)) as { nonce?: string };
          const auth = credential.authenticator(info.nonce);
          if (auth === undefined) {
            done({ error: "the session produced no connection proof" });
            return;
          }
          const options = {
            verbose: false,
            pedantic: true,
            protocol: 1,
            headers: true,
            no_responders: true,
            lang: "typescript",
            version: "setup-proof",
            name: `setup-session-${session}`,
            ...auth,
          };
          socket.write(`CONNECT ${JSON.stringify(options)}\r\nSUB ${reply} 1\r\nUNSUB 1 1\r\n`);
          if (reading) {
            socket.write(
              `HPUB ${subject} ${reply} ${readHeaders.length} ${readHeaders.length + body.length}\r\n`
            );
            socket.write(readHeaders);
          } else {
            socket.write(`PUB ${subject} ${reply} ${body.length}\r\n`);
          }
          socket.write(body);
          socket.write("\r\nPING\r\n");
        } catch (error) {
          done({ error: error instanceof Error ? error.message : String(error) });
          return;
        }
      } else if (line === "PING") {
        socket.write("PONG\r\n");
      } else if (line.startsWith("-ERR")) {
        done({ error: line });
        return;
      } else if (line.startsWith("MSG ") || line.startsWith("HMSG ")) {
        const fields = line.split(" ");
        messageSize = Number(fields.at(-1));
        headerSize = line.startsWith("HMSG ") ? Number(fields.at(-2)) : 0;
        if (!Number.isSafeInteger(messageSize) || messageSize < 0 || headerSize > messageSize) {
          done({ error: "the hub sent malformed message framing" });
          return;
        }
      }
    }
  });
  return promise;
}

function nats(op: Op): Promise<Reply> {
  const { promise, resolve } = Promise.withResolvers<Reply>();
  const socket = connect({ host: text(op, "host"), port: Number(text(op, "port")) });
  let seen = "";
  let greeted = false;
  const done = (reply: Reply): void => {
    socket.destroy();
    resolve(reply);
  };
  socket.setTimeout(WAIT_MS, () => done({ error: "ETIMEDOUT", seen }));
  socket.on("error", (error) => done({ error: errorCode(error), seen }));
  socket.on("close", () => done({ error: "closed", seen }));
  socket.on("data", (chunk: Buffer) => {
    seen += chunk.toString("utf8");
    for (let end = seen.indexOf("\r\n"); end >= 0; end = seen.indexOf("\r\n")) {
      const line = seen.slice(0, end);
      seen = seen.slice(end + 2);
      if (greeted) {
        done({ line });
        return;
      }
      if (line.startsWith("INFO ")) {
        greeted = true;
        socket.write(
          'CONNECT {"verbose":false,"pedantic":false,"protocol":1,"lang":"probe","version":"0"}\r\nPING\r\n'
        );
      }
    }
  });
  return promise;
}

async function groups(): Promise<Reply> {
  const status = await readFile("/proc/self/status", "utf8");
  const line = status.split("\n").find((row) => row.startsWith("Groups:")) ?? "";
  return {
    uid: process.getuid?.() ?? -1,
    groups: line.slice("Groups:".length).trim().split(/\s+/),
  };
}

function postgres(op: Op): Promise<Reply> {
  const { promise, resolve } = Promise.withResolvers<Reply>();
  const fields = Buffer.from(
    `user\0${text(op, "user")}\0database\0${text(op, "database")}\0\0`,
    "utf8"
  );
  const startup = Buffer.alloc(8 + fields.length);
  startup.writeInt32BE(startup.length, 0);
  startup.writeInt32BE(196608, 4);
  fields.copy(startup, 8);
  const socket = connect({ host: text(op, "host"), port: Number(text(op, "port")) }, () =>
    socket.write(startup)
  );
  let seen = Buffer.alloc(0);
  const done = (reply: Reply): void => {
    socket.destroy();
    resolve(reply);
  };
  socket.setTimeout(WAIT_MS, () => done({ error: "ETIMEDOUT" }));
  socket.on("error", (error) => done({ error: errorCode(error) }));
  socket.on("close", () => done({ error: "closed" }));
  socket.on("data", (chunk: Buffer) => {
    seen = Buffer.concat([seen, chunk]);
    if (seen.length < 5 || seen.length < 1 + seen.readInt32BE(1)) return;
    const kind = String.fromCharCode(seen[0] ?? 0);
    const message = seen.subarray(5, 1 + seen.readInt32BE(1));
    if (kind === "R") {
      done({ kind, authentication: message.readInt32BE(0) });
      return;
    }
    const said: Record<string, string> = {};
    for (const field of message.toString("utf8").split("\0")) {
      if (field.length > 1) said[field.slice(0, 1)] = field.slice(1);
    }
    done({ kind, code: said["C"] ?? "", message: said["M"] ?? "" });
  });
  return promise;
}

async function http(op: Op): Promise<Reply> {
  const form = op["form"];
  const init: RequestInit = { method: text(op, "method"), signal: AbortSignal.timeout(WAIT_MS) };
  if (typeof form === "object" && form !== null) {
    init.body = new URLSearchParams(form as Record<string, string>).toString();
    init.headers = { "content-type": "application/x-www-form-urlencoded" };
  }
  try {
    const answer = await fetch(text(op, "url"), init);
    return {
      status: answer.status,
      contentType: answer.headers.get("content-type") ?? "",
      body: (await answer.text()).slice(0, ANSWER_CHARS),
    };
  } catch (error) {
    return { error: errorCode(error) };
  }
}

const OPS: Readonly<Record<string, (op: Op) => Promise<Reply>>> = {
  pid: async () => ({ pid: process.pid }),
  call,
  token,
  register,
  "sign-in": signIn,
  files,
  scan,
  read,
  reach,
  bind,
  "bind-socket": bindSocket,
  "squat-nats": squatNats,
  "socket-http": socketHttp,
  "other-key": otherKey,
  nats,
  "role-send": roleSend,
  "receive-role": receiveRole,
  groups,
  postgres,
  http,
};

for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
  let reply: Reply;
  try {
    const op: unknown = JSON.parse(line);
    if (typeof op !== "object" || op === null) throw new Error("the line is no JSON object");
    const name = String((op as Op)["op"] ?? "");
    const handle = OPS[name];
    if (handle === undefined) throw new Error(`there is no op ${name}`);
    reply = { op: name, ...(await handle(op as Op)) };
  } catch (error) {
    reply = { failed: error instanceof Error ? error.message : String(error) };
  }
  process.stdout.write(`${REPLY}${JSON.stringify(reply)}\n`);
}
process.exit(0);
