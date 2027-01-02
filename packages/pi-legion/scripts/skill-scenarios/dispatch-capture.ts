import { DISPATCH_AS_OF_TOKEN_NOT_SERVED } from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_AS_OF_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_ASKS_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { outage } from "@legion/contracts/http-status";
import { z } from "zod";
import { withoutQueryMember } from "./dispatch-replay";
import { picked, rows, without } from "./dispatch-v2";
import { parsedJson } from "./json-text";
import { CapturedRead } from "./owner-cases-contracts";
import { DispatchRefusal, PLANS_ROUTE } from "./planning-capture";
import {
  type DispatchCredentials,
  dispatchGet,
  parseInstant,
  resolveDispatch,
} from "./production-dispatch";
import type { Environment } from "./rebuild";
import { isJson, type Json } from "./replay-values";

export type FollowReads = (answers: readonly CapturedRead[]) => readonly string[];

type UncapturedRead = { path: string; code: string };

export type DispatchCapture = { answers: CapturedRead[]; uncaptured: UncapturedRead[] };

export type CutRead = (paths: readonly string[], cut: string) => Promise<DispatchCapture>;

const UTF8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

function recordedBody(bytes: Uint8Array): { body: string } | { bodyBase64: string } {
  try {
    return { body: UTF8.decode(bytes) };
  } catch {
    return { bodyBase64: Buffer.from(bytes).toString("base64") };
  }
}

const LIVE_TEXT_ROUTE = /^\/api\/v2\/artifacts\/[^/?]+\?(?!.*\bversion=)(?:.*&)?include=/;

// A case holds each document read under its /api/v1 address and in that form, which the replay reads
// and answers from. Dispatch is asked at /api/v2, which alone stays.
const V1_DOCUMENT =
  /^\/api\/v1\/(?:artifacts\/([^/?]+)|(issues|projects|agents)\/([^/?]+)\/artifacts(?:\/([^/?]+))?)(?:\/(text|blocks|versions\/[^/?]+))?(?:\?(.*))?$/;
const V1_TEXT = [
  "asks",
  "blocks",
  "delete_count",
  "markdown",
  "markdown_tree",
  "token",
  "unsettled",
  "version",
];
const V2_ROW = [
  "latest_version",
  "latest_version_at",
  "latest_version_size",
  "retired",
  "unsettled",
  "version_count",
];
const PAGE = 200;

type Ask = (route: string, present?: boolean) => Promise<CapturedRead | UncapturedRead>;

class NoAnswer extends Error {
  constructor(readonly read: CapturedRead | UncapturedRead) {
    super("Dispatch gave no body to keep");
  }
}

function jsonRead(path: string, status: number, body: unknown): CapturedRead {
  return { path, status, contentType: "application/json", body: JSON.stringify(body) };
}

function missing(path: string, body: unknown): CapturedRead {
  return jsonRead(path, 404, isJson(body) ? picked(body, ["error", "code"]) : {});
}

async function documentRead(route: string, ask: Ask): ReturnType<Ask> {
  const document = V1_DOCUMENT.exec(route);
  if (document === null) return ask(route);
  const [, named, owners, owner, slug, part, search] = document;
  const asked = async (
    path: string,
    query: URLSearchParams,
    present: boolean
  ): Promise<CapturedRead> => {
    const read = await ask(`/api/v2/${path}${query.size === 0 ? "" : `?${query}`}`, present);
    if ("code" in read) throw new NoAnswer({ path: route, code: read.code });
    if (read.status === 404) throw new NoAnswer(missing(route, capturedJson(read)));
    if (read.status !== 200) throw new NoAnswer({ ...read, path: route });
    return read;
  };
  const object = async (path: string, query: URLSearchParams, present = false): Promise<Json> => {
    const body = capturedJson(await asked(path, query, present));
    if (isJson(body)) return body;
    throw new DispatchRefusal(`Dispatch GET /api/v2/${path} answered no JSON object`);
  };
  const whole = async (
    path: string,
    query = new URLSearchParams(),
    present = false
  ): Promise<Json[]> => {
    const items: Json[] = [];
    for (;;) {
      query.set("limit", String(PAGE));
      query.set("offset", String(items.length));
      const page = await object(path, query, present);
      const given = rows(page.items);
      items.push(...given);
      if (given.length === 0 || items.length >= Number(page.total)) return items;
    }
  };
  const query = new URLSearchParams(search);
  const taken = (name: string, value: string): boolean => {
    const given = query.get(name) === value;
    query.delete(name);
    return given;
  };
  const blocks = taken("blocks", "true");
  const identities = taken("task-identities", "true");
  const latest = taken("versions", "latest");
  const row = async (artifact: Json): Promise<Json> => {
    const versions = await whole(`artifacts/${artifact.id}/versions`);
    const form = without(artifact, V2_ROW);
    return latest
      ? { ...form, versions: versions.slice(-1), version_count: versions.length }
      : { ...form, versions };
  };
  const list = `${owners}/${owner}/artifacts`;
  try {
    if (named === undefined && slug === undefined) {
      if (owners === "agents") return { path: route, code: DISPATCH_AS_OF_NOT_SERVED };
      if (taken("unlinked", "true")) query.set("issue", "none");
      const listed: Json[] = [];
      for (const artifact of await whole(list, query)) listed.push(await row(artifact));
      return jsonRead(route, 200, listed);
    }
    let id = named;
    if (id === undefined) {
      const of = new URLSearchParams({ slug: decodeURIComponent(slug ?? "") });
      if (owners === "projects") of.set("issue", "none");
      // Dispatch lists the files of an agent at the present only; the read by id is at the cut.
      const found = await whole(list, of, owners === "agents");
      const artifact =
        found.find((each) => each.slug === of.get("slug")) ??
        (found.length === 1 ? found[0] : undefined);
      if (artifact === undefined)
        return missing(route, { error: "artifact not found", code: "ARTIFACT_NOT_FOUND" });
      id = String(artifact.id);
    }
    const path = `artifacts/${id}`;
    if (part === undefined) return jsonRead(route, 200, await row(await object(path, query)));
    if (part.startsWith("versions/")) {
      query.set("version", part.slice("versions/".length));
      const include = ["text", ...(blocks ? ["blocks"] : [])];
      if (blocks && identities) include.push("task_identities");
      query.set("include", include.join(","));
      const body = await object(path, query);
      if (!isJson(body.selected_version))
        throw new DispatchRefusal(`Dispatch GET /api/v2/${path} answered no ${part}`);
      if (body.markdown !== undefined)
        return jsonRead(route, 200, {
          ...picked(body, ["markdown", "markdown_tree", "blocks"]),
          ...body.selected_version,
        });
      // The bytes of a version never change, and Dispatch serves them at the present only. A file
      // removed since the cut was there at the cut, so its 404 is not the answer to keep.
      const file = await ask(`/api/v2/${path}/${part}`, true);
      return "code" in file || file.status !== 200
        ? { path: route, code: DISPATCH_AS_OF_NOT_SERVED }
        : { ...file, path: route };
    }
    query.set("include", part === "blocks" ? "blocks" : blocks ? "text,blocks" : "text");
    const body = await object(path, query);
    if (body[part === "blocks" ? "blocks" : "markdown"] === undefined)
      throw new DispatchRefusal(`Dispatch GET /api/v2/${path} answered no ${part}`);
    return jsonRead(
      route,
      200,
      part === "blocks" ? body.blocks : { version: null, ...picked(body, V1_TEXT) }
    );
  } catch (error) {
    if (error instanceof NoAnswer) return error.read;
    throw error;
  }
}

function capturedJson(read: CapturedRead): unknown {
  return "body" in read ? parsedJson(read.body) : undefined;
}

function fetchWithAsks(url: string, init: RequestInit): Promise<Response> {
  const headers = new Headers(init.headers);
  headers.set(DISPATCH_ASKS_HEADER, "1");
  return fetch(url, { ...init, headers });
}

export function captureMode(env: Environment): "broker" | "query" {
  const mode = env.SKILL_REBUILD_AS_OF;
  if (mode === undefined || mode === "") return "broker";
  if (mode === "query") return "query";
  throw new Error(
    "SKILL_REBUILD_AS_OF takes query, which reads Dispatch with as_of in each read's query; leave it unset to read on the broker's read-only token cut at the case's time"
  );
}

function withQueryMember(route: string, name: string, value: string): string {
  const rest = withoutQueryMember(route, name).route;
  return `${rest}${rest.includes("?") ? "&" : "?"}${new URLSearchParams({ [name]: value })}`;
}

export const SEARCH_TIMEOUT = "SEARCH_TIMEOUT";

const NOT_SERVED_AT_A_CUT: ReadonlyMap<number, string> = new Map([
  [400, DISPATCH_AS_OF_NOT_SERVED],
  [403, DISPATCH_AS_OF_TOKEN_NOT_SERVED],
  [503, SEARCH_TIMEOUT],
]);

const RefusalCode = z.looseObject({ code: z.string() });

async function notServedAtTheCut(response: Response): Promise<string | undefined> {
  const code = NOT_SERVED_AT_A_CUT.get(response.status);
  if (code === undefined) return undefined;
  const refusal = RefusalCode.safeParse(parsedJson(await response.text()));
  return refusal.success && refusal.data.code === code ? code : undefined;
}

function stageCredentials(
  env: Environment,
  asOf: string | undefined
): Promise<DispatchCredentials> {
  return resolveDispatch(
    captureMode(env) === "query"
      ? env
      : {
          ...env,
          AGENT_SECRETS_SESSION: env.AGENT_SECRETS_SESSION ?? env.DISPATCH_SESSION_ID,
          DISPATCH_BROKER_TOKEN_FILE: undefined,
          DISPATCH_BROKER_DPOP_KEY_FILE: undefined,
          DISPATCH_TOKEN_BROKER_READ: "1",
          DISPATCH_TOKEN_BROKER_AS_OF: asOf,
          PERSON_SIGNIN_TRADE: "off",
        },
    process.cwd()
  );
}

export type PresentAnswer = { status: number; body: string };

export async function presentRead(env: Environment, route: string): Promise<PresentAnswer> {
  const { url, credential } = await stageCredentials(env, undefined);
  const ask = async (path: string): Promise<CapturedRead> => {
    const response = await dispatchGet(credential, fetch, `${url}${path}`);
    const { status } = response;
    if (outage(status)) throw new Error(`Dispatch GET ${path} answered ${status}`);
    const contentType = response.headers.get("content-type") ?? "text/plain";
    return { path, status, contentType, body: await response.text() };
  };
  const read = await documentRead(route, ask);
  if (!("body" in read)) throw new Error(`Dispatch GET ${route} answered no text`);
  return { status: read.status, body: read.body };
}

export async function captureDispatch(
  env: Environment,
  paths: readonly string[],
  at: string,
  follow?: FollowReads
): Promise<DispatchCapture> {
  const cut = parseInstant(at);
  if (cut === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  const query = captureMode(env) === "query";
  const atCut = await stageCredentials(env, at);
  let present: DispatchCredentials | undefined;
  const capture = async (
    route: string,
    asOfNow = false
  ): Promise<CapturedRead | UncapturedRead> => {
    const plans = PLANS_ROUTE.test(route);
    const uncut = plans || asOfNow;
    if (uncut && !query) present ??= await stageCredentials(env, undefined);
    const { url, credential } = uncut && present !== undefined ? present : atCut;
    const sent = plans
      ? withQueryMember(route, "to", at)
      : query && !uncut
        ? withQueryMember(route, "as_of", at)
        : route;
    const response = await dispatchGet(
      credential,
      LIVE_TEXT_ROUTE.test(route) ? fetchWithAsks : fetch,
      `${url}${sent}`
    );
    const { status } = response;
    const notServed = uncut ? undefined : await notServedAtTheCut(response);
    if (notServed !== undefined) return { path: route, code: notServed };
    if (outage(status)) throw new Error(`Dispatch GET ${route} answered ${status}`);
    const answered = (status >= 200 && status < 300) || status === 304;
    if (!answered && status !== 404) {
      throw new DispatchRefusal(`Dispatch GET ${route} answered ${status}`);
    }
    if (answered && !uncut) {
      const answeredAt = response.headers.get(DISPATCH_AS_OF_HEADER);
      if (answeredAt === null) {
        throw new DispatchRefusal(
          `GET ${route}: no ${DISPATCH_AS_OF_HEADER} header for the cut at ${at}`
        );
      }
      if (parseInstant(answeredAt) !== cut) {
        throw new DispatchRefusal(
          `GET ${route}: ${DISPATCH_AS_OF_HEADER} does not name the cut at ${at}`
        );
      }
    }
    return CapturedRead.parse({
      path: route,
      status,
      contentType: response.headers.get("content-type") ?? "text/plain",
      ...recordedBody(new Uint8Array(await response.arrayBuffer())),
    });
  };
  const answers: CapturedRead[] = [];
  const uncaptured: UncapturedRead[] = [];
  const take = async (route: string) => {
    const read = await documentRead(route, capture);
    if ("code" in read) uncaptured.push(read);
    else answers.push(read);
  };
  for (const route of paths) await take(route);
  if (follow === undefined) return { answers, uncaptured };
  const read = new Set(paths);
  for (;;) {
    const next = [...new Set(follow(answers))].filter((route) => !read.has(route));
    if (next.length === 0) return { answers, uncaptured };
    for (const route of next) {
      read.add(route);
      await take(route);
    }
  }
}
