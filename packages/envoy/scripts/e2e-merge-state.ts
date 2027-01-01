import { createPublicKey, type KeyObject, verify } from "node:crypto";
import { appendFileSync, readFileSync } from "node:fs";
import { createRequire } from "node:module";
import type * as JetStream from "@nats-io/jetstream";
import type * as Nats from "@nats-io/transport-node";

const load = createRequire(new URL("../../../scripts/package.json", import.meta.url));
const { jetstreamManager }: typeof JetStream = load("@nats-io/jetstream");
const { connect }: typeof Nats = load("@nats-io/transport-node");

function refuse(message: string): never {
  process.stderr.write(`e2e-merge-state.ts: ${message}\n`);
  process.exit(2);
}

function setting(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === "") refuse(`${name} is required`);
  return value;
}

function pullNumber(name: string): number {
  const number = Number(setting(name));
  if (!Number.isSafeInteger(number) || number <= 0) refuse(`${name} is no pull request`);
  return number;
}

function field(value: unknown, name: string): unknown {
  if (typeof value !== "object" || value === null || !(name in value)) return undefined;
  return (value as Record<string, unknown>)[name];
}

interface Pull {
  head: string;
  base: string;
  mergeable: string;
  state: string;
}

interface Repository {
  id: number;
  name: string;
  number: number;
  pull: Pull;
}

const mergeables = ["MERGEABLE", "CONFLICTING", "UNKNOWN"];
const pullStates = ["OPEN", "CLOSED", "MERGED"];

function changedPull(current: Pull, change: unknown): Pull | Error {
  if (typeof change !== "object" || change === null) return new Error("the body is no object");
  const next = { ...current };
  for (const name of ["head", "base", "mergeable", "state"] as const) {
    const value = field(change, name);
    if (value === undefined) continue;
    if (typeof value !== "string") return new Error(`${name} is no string`);
    next[name] = value;
  }
  if (!/^[0-9a-f]{40}$/.test(next.head)) return new Error("head is no 40-digit hex SHA");
  if (next.base === "") return new Error("base is no branch name");
  if (!mergeables.includes(next.mergeable)) return new Error(`mergeable is none of ${mergeables}`);
  if (!pullStates.includes(next.state)) return new Error(`state is none of ${pullStates}`);
  return next;
}

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json; charset=utf-8" },
  });
}

function same(a: unknown, b: string): boolean {
  return typeof a === "string" && a.toLowerCase() === b.toLowerCase();
}

function appJWTRefusal(request: Request, key: KeyObject, clientID: string): string | undefined {
  const bearer = /^Bearer (\S+)$/.exec(request.headers.get("authorization") ?? "")?.[1];
  if (bearer === undefined) return "no bearer";
  const parts = bearer.split(".");
  if (parts.length !== 3) return "no JWT";
  const [header, payload, signature] = parts as [string, string, string];
  let head: unknown;
  let claims: unknown;
  try {
    head = JSON.parse(Buffer.from(header, "base64url").toString("utf8"));
    claims = JSON.parse(Buffer.from(payload, "base64url").toString("utf8"));
  } catch {
    return "a JWT part is no JSON";
  }
  if (field(head, "alg") !== "RS256") return `alg ${String(field(head, "alg"))}`;
  const signed = Buffer.from(`${header}.${payload}`);
  if (!verify("RSA-SHA256", signed, key, Buffer.from(signature, "base64url"))) {
    return "a signature the App's public key does not verify";
  }
  const now = Date.now() / 1000;
  const iat = field(claims, "iat");
  const exp = field(claims, "exp");
  if (field(claims, "iss") !== clientID) return "an iss other than the App's client ID";
  if (typeof iat !== "number" || iat > now + 60) return "an iat in the future";
  if (typeof exp !== "number" || exp <= now || exp > now + 600) {
    return "an exp outside the next ten minutes";
  }
  return undefined;
}

const repositoryFields =
  /(?:(\w+)\s*:\s*)?\brepository\(\s*owner:\s*\$(\w+)\s*,\s*name:\s*\$(\w+)\s*\)\s*\{/g;
const pullFields = /(\w+)\s*:\s*pullRequest\(\s*number:\s*(\d+)\s*\)/g;

interface AskedRepository {
  alias: string;
  owner: unknown;
  name: unknown;
  pulls: { alias: string; number: number }[];
}

function askedRepositories(body: unknown): AskedRepository[] {
  const query = field(body, "query");
  const text = typeof query === "string" ? query : "";
  const variables = field(body, "variables");
  const found = [...text.matchAll(repositoryFields)];
  return found
    .map((match, at) => ({
      alias: match[1] ?? "repository",
      owner: field(variables, match[2] as string),
      name: field(variables, match[3] as string),
      pulls: [...text.slice(match.index, found[at + 1]?.index).matchAll(pullFields)].map(
        (pull) => ({ alias: pull[1] as string, number: Number(pull[2]) })
      ),
    }))
    .filter((asked) => asked.pulls.length > 0);
}

function github(): void {
  const owner = setting("E2E_GITHUB_OWNER");
  const clientID = setting("E2E_GITHUB_CLIENT_ID");
  const key = createPublicKey(readFileSync(setting("E2E_GITHUB_PUBLIC_KEY_FILE"), "utf8"));
  const requests = setting("E2E_GITHUB_REQUESTS_FILE");
  const initial = changedPull(
    { head: "", base: "", mergeable: "", state: "OPEN" },
    {
      head: setting("E2E_GITHUB_HEAD"),
      base: setting("E2E_GITHUB_BASE"),
      mergeable: setting("E2E_GITHUB_MERGEABLE"),
    }
  );
  if (initial instanceof Error) refuse(`the initial pull request: ${initial.message}`);
  const tested: Repository = {
    id: 9001,
    name: setting("E2E_GITHUB_REPO"),
    number: pullNumber("E2E_GITHUB_NUMBER"),
    pull: initial,
  };
  const second: Repository = {
    id: 9002,
    name: setting("E2E_GITHUB_SECOND_REPO"),
    number: pullNumber("E2E_GITHUB_SECOND_NUMBER"),
    pull: { ...initial, mergeable: "MERGEABLE" },
  };
  const served = [tested, second];

  const installationID = 7001;
  const appID = 7000;
  const slug = "e2e-merge-state";
  const granted: Record<string, string> = {
    actions: "read",
    checks: "read",
    contents: "read",
    issues: "read",
    metadata: "read",
    pull_requests: "read",
    statuses: "read",
  };
  const installation = {
    id: installationID,
    app_id: appID,
    app_slug: slug,
    account: { login: owner },
    permissions: granted,
  };
  const shown = ({ id, name }: Repository) => ({
    id,
    name,
    full_name: `${owner}/${name}`,
    owner: { login: owner },
    private: false,
    default_branch: "main",
  });
  const appPaths = /^\/app(\/installations(\/\d+)?|\/hook\/deliveries)?$/;
  const mintPath = /^\/app\/installations\/(\d+)\/access_tokens$/;
  const tokens = new Map<string, number>();
  let minted = 0;
  let seq = 0;

  const installationRefusal = (request: Request): string | undefined => {
    const authorization = request.headers.get("authorization") ?? "";
    const token = /^(?:Bearer|token) (\S+)$/.exec(authorization)?.[1];
    if (token === undefined) return "no installation token";
    const expires = tokens.get(token);
    if (expires === undefined) return "a token this stand-in never minted";
    return expires > Date.now() ? undefined : "an expired installation token";
  };

  const graphql = (body: unknown, record: Record<string, unknown>): Response => {
    const asked = askedRepositories(body);
    if (asked.length === 0) return json(200, { data: { viewer: { login: `${slug}[bot]` } } });
    const data: Record<string, unknown> = {};
    const errors: unknown[] = [];
    const answers: Record<string, Pull> = {};
    const notFound = (path: string[], message: string) => {
      errors.push({ type: "NOT_FOUND", path, message });
      return null;
    };
    for (const { alias, owner: askedOwner, name, pulls } of asked) {
      const repository = served.find((one) => same(askedOwner, owner) && same(name, one.name));
      if (repository === undefined) {
        const named = `${String(askedOwner)}/${String(name)}`;
        data[alias] = notFound(
          [alias],
          `Could not resolve to a Repository with the name '${named}'.`
        );
        continue;
      }
      const { number, pull } = repository;
      const found: Record<string, unknown> = {};
      for (const { alias: pullAlias, number: asking } of pulls) {
        if (asking !== number) {
          found[pullAlias] = notFound(
            [alias, pullAlias],
            `Could not resolve to a PullRequest with the number of ${asking}.`
          );
          continue;
        }
        found[pullAlias] = {
          number,
          state: pull.state,
          headRefOid: pull.head,
          baseRefName: pull.base,
          mergeable: pull.mergeable,
        };
        if (repository === tested) answers[String(number)] = { ...pull };
      }
      data[alias] = found;
    }
    const repositories = asked.map((one) => `${String(one.owner)}/${String(one.name)}`);
    record.graphql = { repositories, answers };
    return json(200, errors.length === 0 ? { data } : { data, errors });
  };

  const mint = async (request: Request, record: Record<string, unknown>): Promise<Response> => {
    let body: unknown;
    try {
      body = await request.json();
    } catch {
      return json(400, { message: "Problems parsing JSON" });
    }
    const permissions = field(body, "permissions");
    const asked = typeof permissions === "object" && permissions !== null ? permissions : {};
    const pairs = Object.entries(asked);
    const wider = pairs.find(([permission, access]) => granted[permission] !== access);
    if (pairs.length === 0 || wider !== undefined) {
      const message = "The permissions requested are not granted to this installation.";
      return json(422, { message });
    }
    minted += 1;
    const token = `ghs_e2e_${installationID}_${minted}`;
    const expires = Date.now() + 60 * 60 * 1000;
    tokens.set(token, expires);
    record.minted = minted;
    return json(201, { token, expires_at: new Date(expires).toISOString(), permissions: asked });
  };

  const answer = async (
    request: Request,
    url: URL,
    record: Record<string, unknown>
  ): Promise<Response> => {
    const method = request.method;
    const path = url.pathname;
    const firstPage = Number(url.searchParams.get("page") ?? "1") <= 1;
    if (path === "/__e2e/pull") {
      if (method === "GET") return json(200, tested.pull);
      if (method !== "PUT") return json(405, { message: "Method Not Allowed" });
      let change: unknown;
      try {
        change = await request.json();
      } catch {
        return json(400, { error: "the body is no JSON" });
      }
      const next = changedPull(tested.pull, change);
      if (next instanceof Error) return json(400, { error: next.message });
      tested.pull = next;
      record.control = next;
      return json(200, next);
    }
    const installationLookup = served.some((one) =>
      same(path, `/repos/${owner}/${one.name}/installation`)
    );
    const repository = served.find((one) => same(path, `/repos/${owner}/${one.name}`));
    const appRoute =
      (method === "GET" && (installationLookup || appPaths.test(path))) ||
      (method === "POST" && mintPath.test(path));
    if (appRoute) {
      const refusal = appJWTRefusal(request, key, clientID);
      if (refusal !== undefined) {
        record.auth = `refused: ${refusal}`;
        return json(401, { message: "A JSON web token could not be decoded" });
      }
      record.auth = "app";
      if (installationLookup) return json(200, installation);
      if (path === "/app") return json(200, { id: appID, slug, name: slug });
      if (path === "/app/hook/deliveries") return json(200, []);
      if (path === "/app/installations") return json(200, firstPage ? [installation] : []);
      const id = Number(/^\/app\/installations\/(\d+)/.exec(path)?.[1]);
      if (id !== installationID) return json(404, { message: "Not Found" });
      return method === "GET" ? json(200, installation) : mint(request, record);
    }
    const installationRoute =
      (method === "GET" && path === "/installation/repositories") ||
      (method === "GET" && repository !== undefined) ||
      (method === "GET" && path === "/rate_limit") ||
      (method === "POST" && path === "/graphql");
    if (!installationRoute) {
      record.unexpected = true;
      return json(404, { message: "Not Found" });
    }
    const refusal = installationRefusal(request);
    if (refusal !== undefined) {
      record.auth = `refused: ${refusal}`;
      return json(401, { message: "Bad credentials" });
    }
    record.auth = "installation";
    if (path === "/installation/repositories") {
      const repositories = firstPage ? served.map(shown) : [];
      return json(200, { total_count: served.length, repositories });
    }
    if (path === "/rate_limit") {
      const reset = Math.floor(Date.now() / 1000) + 3600;
      const bucket = { limit: 5000, used: 0, remaining: 5000, reset };
      return json(200, { resources: { core: bucket, graphql: bucket }, rate: bucket });
    }
    if (repository !== undefined) return json(200, shown(repository));
    let body: unknown;
    try {
      body = await request.json();
    } catch {
      return json(400, { message: "Problems parsing JSON" });
    }
    return graphql(body, record);
  };

  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const record: Record<string, unknown> = {
        at_ms: Date.now(),
        method: request.method,
        path: url.pathname + url.search,
      };
      const response = await answer(request, url, record);
      seq += 1;
      appendFileSync(requests, `${JSON.stringify({ seq, ...record, status: response.status })}\n`);
      return response;
    },
  });
  process.stdout.write(`github stand-in listening on 127.0.0.1:${server.port}\n`);
}

const relayHeaders = ["Envoy-Subject", "Envoy-Stream-Seq", "Envoy-Stream-Id", "Envoy-Delivered"];

async function session(): Promise<void> {
  const sessionID = setting("E2E_SESSION_ID");
  const frames = setting("E2E_SESSION_FRAMES_FILE");
  const offers = setting("E2E_SESSION_OFFERS_FILE");
  const connection = await connect({
    servers: setting("E2E_NATS_URL"),
    name: `envoy-e2e-merge-state-${sessionID}`,
  });
  const subscription = connection.subscribe(`notifications.envoy.deliver.${sessionID}`);
  await connection.flush();
  process.stdout.write("ready\n");
  const written = new Map<string, number>();
  for await (const message of subscription) {
    if (message.headers?.get("Envoy-Probe") === "1") {
      if (message.reply) message.respond("done");
      continue;
    }
    if (!message.reply) throw new Error("a relay frame carries no reply subject");
    for (const header of relayHeaders) {
      if (!message.headers?.get(header)) {
        throw new Error(`a relay frame carries no ${header} header`);
      }
    }
    message.respond("received");
    const streamID = message.headers?.get("Envoy-Stream-Id") ?? "";
    const seq = Number(message.headers?.get("Envoy-Stream-Seq"));
    const at = Date.now();
    appendFileSync(offers, `${JSON.stringify({ at_ms: at, stream_id: streamID, seq })}\n`);
    const highest = written.get(streamID);
    if (highest === undefined || seq > highest) {
      const frame = {
        at_ms: at,
        subject: message.headers?.get("Envoy-Subject"),
        stream_id: streamID,
        seq,
        envelope: message.json(),
      };
      appendFileSync(frames, `${JSON.stringify(frame)}\n`);
      written.set(streamID, seq);
    }
    message.respond("done");
  }
}

async function stream(): Promise<void> {
  const sessionID = setting("E2E_SESSION_ID");
  const seqs = (process.env.E2E_SEQS ?? "").split(",").filter((seq) => seq !== "");
  const connection = await connect({
    servers: setting("E2E_NATS_URL"),
    name: "envoy-e2e-merge-state-stream",
  });
  try {
    const jsm = await jetstreamManager(connection);
    const consumer = await jsm.consumers.info("ENVOY_NOTIFICATIONS", `s-${sessionID}`);
    const messages = [];
    for (const seq of seqs) {
      const stored = await jsm.streams.getMessage("ENVOY_NOTIFICATIONS", { seq: Number(seq) });
      if (stored === null)
        throw new Error(`ENVOY_NOTIFICATIONS holds no message at sequence ${seq}`);
      messages.push({
        seq: stored.seq,
        subject: stored.subject,
        msg_id: stored.header?.get("Nats-Msg-Id") || null,
        envelope: stored.json(),
      });
    }
    const shown = {
      consumer: {
        name: consumer.name,
        durable_name: consumer.config.durable_name ?? null,
        ack_floor: consumer.ack_floor.stream_seq,
        delivered: consumer.delivered.stream_seq,
        num_ack_pending: consumer.num_ack_pending,
      },
      messages,
    };
    process.stdout.write(`${JSON.stringify(shown)}\n`);
  } finally {
    await connection.close();
  }
}

const command = process.argv[2];
if (command === "github") github();
else if (command === "session") await session();
else if (command === "stream") await stream();
else refuse(`usage: bun e2e-merge-state.ts github|session|stream, not ${command ?? "nothing"}`);
