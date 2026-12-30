import { DISPATCH_AS_OF_TOKEN_NOT_SERVED } from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_AS_OF_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_ASKS_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { outage } from "@legion/contracts/http-status";
import { z } from "zod";
import { withoutQueryMember } from "./dispatch-replay";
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

const LIVE_TEXT_ROUTE = /^\/api\/v1\/artifacts\/[^/?]+\/text(?:\?|$)/;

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

export type PresentAnswer = { status: number; body: string; headers?: Headers };

export async function presentRead(env: Environment, route: string): Promise<PresentAnswer> {
  const { url, credential } = await stageCredentials(env, undefined);
  const response = await dispatchGet(credential, fetch, `${url}${route}`);
  if (outage(response.status)) throw new Error(`Dispatch GET ${route} answered ${response.status}`);
  return { status: response.status, body: await response.text(), headers: response.headers };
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
  const capture = async (route: string): Promise<CapturedRead | UncapturedRead> => {
    const plans = PLANS_ROUTE.test(route);
    if (plans && !query) present ??= await stageCredentials(env, undefined);
    const { url, credential } = plans && present !== undefined ? present : atCut;
    const sent = plans
      ? withQueryMember(route, "until", at)
      : query
        ? withQueryMember(route, "as_of", at)
        : route;
    const response = await dispatchGet(
      credential,
      LIVE_TEXT_ROUTE.test(route) ? fetchWithAsks : fetch,
      `${url}${sent}`
    );
    const { status } = response;
    const notServed = plans ? undefined : await notServedAtTheCut(response);
    if (notServed !== undefined) return { path: route, code: notServed };
    if (outage(status)) throw new Error(`Dispatch GET ${route} answered ${status}`);
    const answered = (status >= 200 && status < 300) || status === 304;
    if (!answered && status !== 404) {
      throw new DispatchRefusal(`Dispatch GET ${route} answered ${status}`);
    }
    if (answered && !plans) {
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
    const read = await capture(route);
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
