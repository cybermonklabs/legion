// The three programs e2e-merge-state.sh runs beside the listener and Dispatch, each from its
// environment:
//
//   bun e2e-merge-state.ts github
//     The GitHub stand-in Dispatch's App client calls (DISPATCH_GITHUB_API_BASE): the App's
//     installation lookups and token mints under an App JWT it verifies against the run's
//     throwaway public key, the installation's repository list, and the GraphQL merge-state query
//     under a token it minted. It answers one pull request, whose head, base, `mergeable` and state
//     the run sets through PUT /__e2e/pull, and appends each request it answered to
//     E2E_GITHUB_REQUESTS_FILE as one JSON line.
//   bun e2e-merge-state.ts session
//     A session that takes its messages from its own durable consumer, as every shipped plugin
//     does: it answers each relay frame on notifications.envoy.deliver.<session id> `received`,
//     writes it, then answers `done`, which acks it.
//   bun e2e-merge-state.ts stream
//     Prints, as one JSON line, the session's consumer on ENVOY_NOTIFICATIONS and the stored
//     message of each sequence E2E_SEQS names.
import { createPublicKey, type KeyObject, verify } from "node:crypto";
import { appendFileSync, readFileSync } from "node:fs";
import { jetstreamManager } from "@nats-io/jetstream";
import { connect } from "@nats-io/transport-node";

function refuse(message: string): never {
  process.stderr.write(`e2e-merge-state.ts: ${message}\n`);
  process.exit(2);
}

function setting(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === "") refuse(`${name} is required`);
  return value;
}

/** The member name of a decoded JSON object, or undefined for anything else. */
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

const mergeables = ["MERGEABLE", "CONFLICTING", "UNKNOWN"];
const pullStates = ["OPEN", "CLOSED", "MERGED"];

/** current with each field of change laid on it, or an Error naming the first field it refuses. */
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

/** Why GitHub would refuse this App JWT, or undefined where it takes it. */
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
  // GitHub refuses an exp more than ten minutes ahead.
  if (typeof exp !== "number" || exp <= now || exp > now + 600) {
    return "an exp outside the next ten minutes";
  }
  return undefined;
}

function github(): void {
  const owner = setting("E2E_GITHUB_OWNER");
  const repo = setting("E2E_GITHUB_REPO");
  const number = Number(setting("E2E_GITHUB_NUMBER"));
  if (!Number.isSafeInteger(number) || number <= 0) refuse("E2E_GITHUB_NUMBER is no pull request");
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
  let pull = initial;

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
  const repository = {
    id: 9001,
    name: repo,
    full_name: `${owner}/${repo}`,
    owner: { login: owner },
    private: false,
    default_branch: "main",
  };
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
    const query = field(body, "query");
    const text = typeof query === "string" ? query : "";
    const aliases = [...text.matchAll(/(\w+)\s*:\s*pullRequest\(\s*number:\s*(\d+)\s*\)/g)].map(
      (match) => ({ alias: match[1] as string, number: Number(match[2]) })
    );
    if (aliases.length === 0) return json(200, { data: { viewer: { login: `${slug}[bot]` } } });
    const variables = field(body, "variables");
    const asked = {
      owner: field(variables, "owner"),
      name: field(variables, "name"),
      numbers: aliases.map((alias) => alias.number),
    };
    if (!same(asked.owner, owner) || !same(asked.name, repo)) {
      record.graphql = { ...asked, answers: {} };
      const named = `${String(asked.owner)}/${String(asked.name)}`;
      return json(200, {
        data: { repository: null },
        errors: [
          {
            type: "NOT_FOUND",
            path: ["repository"],
            message: `Could not resolve to a Repository with the name '${named}'.`,
          },
        ],
      });
    }
    const data: Record<string, unknown> = {};
    const errors: unknown[] = [];
    const answers: Record<string, Pull> = {};
    for (const { alias, number: asking } of aliases) {
      if (asking !== number) {
        data[alias] = null;
        errors.push({
          type: "NOT_FOUND",
          path: ["repository", alias],
          message: `Could not resolve to a PullRequest with the number of ${asking}.`,
        });
        continue;
      }
      data[alias] = {
        number,
        state: pull.state,
        headRefOid: pull.head,
        baseRefName: pull.base,
        mergeable: pull.mergeable,
      };
      answers[String(number)] = { ...pull };
    }
    record.graphql = { ...asked, answers };
    const found = { repository: data };
    return json(200, errors.length === 0 ? { data: found } : { data: found, errors });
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
      if (method === "GET") return json(200, pull);
      if (method !== "PUT") return json(405, { message: "Method Not Allowed" });
      let change: unknown;
      try {
        change = await request.json();
      } catch {
        return json(400, { error: "the body is no JSON" });
      }
      const next = changedPull(pull, change);
      if (next instanceof Error) return json(400, { error: next.message });
      pull = next;
      record.control = pull;
      return json(200, pull);
    }
    const installationLookup = same(path, `/repos/${owner}/${repo}/installation`);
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
      (method === "GET" && same(path, `/repos/${owner}/${repo}`)) ||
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
      return json(200, { total_count: 1, repositories: firstPage ? [repository] : [] });
    }
    if (path === "/rate_limit") {
      const reset = Math.floor(Date.now() / 1000) + 3600;
      const bucket = { limit: 5000, used: 0, remaining: 5000, reset };
      return json(200, { resources: { core: bucket, graphql: bucket }, rate: bucket });
    }
    if (method === "GET") return json(200, repository);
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
  // A frame offered again carries the sequence it had, so only a higher sequence is a frame the
  // session writes; a second store of one event has a sequence of its own and is written again.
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
      // nats.js answers a sequence the stream holds no message at with none.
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
