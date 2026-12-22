// Dispatch over HTTP: a request as a signed-in person (a dsession cookie from the dev sign-in) or
// as the Legion daemon of the run's project (the agent token).
import { options } from "./options";

// biome-ignore lint/suspicious/noExplicitAny: each check reads Dispatch's JSON answers field by field, by the names the routes document
export type Json = Record<string, any>;

export interface Answer {
  status: number;
  headers: Headers;
  json: Json | undefined;
  text: string;
}
export type Who = { cookie?: string; bearer?: string };

export async function req(method: string, path: string, who: Who, body?: unknown): Promise<Answer> {
  const headers: Record<string, string> = {};
  if (who.cookie) {
    headers.Cookie = who.cookie;
    headers.Origin = new URL(options.base).origin;
  }
  if (who.bearer) headers.Authorization = `Bearer ${who.bearer}`;
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const response = await fetch(new URL(path, options.base), {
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

export const daemon = () => ({ id: `legion-daemon:${options.project}`, kind: "session" });
export const asDaemon = (method: string, path: string, body: Json) =>
  req(method, path, { bearer: options.agentToken }, { ...body, actor: daemon() });
