import { type DpopKey, newDpopKey } from "../../../../packages/cipher-client/src/dpop";
import { projectedToken } from "../../../../packages/cipher-client/src/projected-token";
import { BrokerTokenClient } from "../../../../packages/cipher-client/src/token-client";
import { options } from "./options";

// biome-ignore lint/suspicious/noExplicitAny: each check reads Dispatch's JSON answers field by field, by the names the routes document
export type Json = Record<string, any>;

export interface Answer {
  status: number;
  headers: Headers;
  json: Json | undefined;
  text: string;
}
/** `daemon` names the project whose Legion daemon writes; the request then carries the token
 *  the run's broker issued that daemon. */
export type Who = { cookie?: string; daemon?: string };

interface DaemonCredential {
  client: BrokerTokenClient;
  key: DpopKey;
}

const daemonCredentials = new Map<string, Promise<DaemonCredential>>();

async function newDaemonCredential(project: string): Promise<DaemonCredential> {
  const brokerUrl = process.env.AGENT_SECRETS_URL;
  const subjectFile = process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE;
  if (!brokerUrl || !subjectFile) {
    throw new Error(
      "A daemon write needs the run's local broker (AGENT_SECRETS_URL) and fixture identity file (AGENT_SECRETS_MACHINE_TOKEN_FILE)"
    );
  }
  const key = await newDpopKey();
  const client = new BrokerTokenClient({
    brokerUrl,
    key,
    launcherCredential: false,
    session: `legion-daemon:${project}`,
    subject: projectedToken(subjectFile, "AGENT_SECRETS_MACHINE_TOKEN_FILE"),
  });
  return { client, key };
}

async function daemonHeaders(project: string, method: string, url: URL) {
  let credential = daemonCredentials.get(project);
  if (credential === undefined) {
    credential = newDaemonCredential(project);
    daemonCredentials.set(project, credential);
  }
  const { client, key } = await credential;
  const { accessToken } = await client.token();
  return {
    Authorization: `DPoP ${accessToken}`,
    DPoP: await key.proof({ accessToken, method, url: url.href }),
  };
}

export async function req(method: string, path: string, who: Who, body?: unknown): Promise<Answer> {
  const url = new URL(path, options.base);
  const headers: Record<string, string> = {};
  if (who.cookie) {
    headers.Cookie = who.cookie;
    headers.Origin = new URL(options.base).origin;
  }
  if (who.daemon !== undefined) {
    Object.assign(headers, await daemonHeaders(who.daemon, method, url));
  }
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const response = await fetch(url, {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers,
    method,
  });
  const text = await response.text();
  let json: Json | undefined;
  try {
    json = text === "" ? undefined : JSON.parse(text);
  } catch {
    json = undefined;
  }
  return { headers: response.headers, json, status: response.status, text };
}

export async function must(method: string, path: string, who: Who, body?: unknown): Promise<Json> {
  const answer = await req(method, path, who, body);
  if (answer.status < 200 || answer.status >= 300) {
    throw new Error(`${method} ${path}: ${answer.status} ${answer.text.slice(0, 400)}`);
  }
  return answer.json ?? {};
}

export async function signIn(login: string): Promise<string> {
  const response = await fetch(new URL(`/auth/_dev/signin?login=${login}`, options.base), {
    redirect: "manual",
  });
  const cookie = response.headers
    .getSetCookie()
    .find((header) => header.startsWith("dsession="))
    ?.split(";")[0];
  if (response.status !== 302 || cookie === undefined)
    throw new Error(`sign-in ${login}: ${response.status}`);
  return cookie;
}

export const listOf = (json: Json | undefined): Json[] =>
  Array.isArray(json) ? json : (json?.events ?? json?.issues ?? json?.items ?? []);

export const daemon = (project = options.project) => ({
  id: `legion-daemon:${project}`,
  kind: "session",
});
/** A write as PROJECT's Legion daemon, under the token the run's broker issued that daemon. */
export const asDaemon = (method: string, path: string, body: Json, project = options.project) =>
  req(method, path, { daemon: project }, { ...body, actor: daemon(project) });
