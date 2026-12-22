/**
 * The stage's capture of production Dispatch at a case's time (rebuild.ts `rebuild`,
 * `captureDispatch`): each read the case names, and each read `follow` names from the answers held,
 * read on the broker's read-only token cut at the case's time or with `as_of` in its query
 * (`captureMode`), each answer held to the cut it names, and each read Dispatch serves no answer of
 * at a cut named with the code of its refusal (`notServedAtTheCut`); and its reads of the present,
 * at no cut, of routes that keep no history (`presentRead`).
 */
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

/** The reads a capture goes on to make, from the answers it holds so far: every path wanted, read
 * or not. The capture reads each one it has not read and asks again, until nothing is new. */
export type FollowReads = (answers: readonly CapturedRead[]) => readonly string[];

/** A read Dispatch serves no answer of at the case's time (`notServedAtTheCut`): its path as the
 * CLI sends it, and the code of Dispatch's refusal. */
type UncapturedRead = { path: string; code: string };

/** What a capture holds: each answer Dispatch gave at the case's time, and each read it served no
 * answer of then, both in the order read. */
export type DispatchCapture = { answers: CapturedRead[]; uncaptured: UncapturedRead[] };

/** Reads at the cut `cut`, as the stage's capture makes them (rebuild.ts RebuildDependencies
 * `dispatch`). */
export type CutRead = (paths: readonly string[], cut: string) => Promise<DispatchCapture>;

const UTF8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

function recordedBody(bytes: Uint8Array): { body: string } | { bodyBase64: string } {
  try {
    return { body: UTF8.decode(bytes) };
  } catch {
    return { bodyBase64: Buffer.from(bytes).toString("base64") };
  }
}

/** A document's live text (`GET /api/v1/artifacts/{id}/text`), which the dispatch CLI reads with
 * `Dispatch-Asks: 1` (`#liveText`, envoy-client's dispatch-http.ts): the form Dispatch serves
 * depends on it. */
const LIVE_TEXT_ROUTE = /^\/api\/v1\/artifacts\/[^/?]+\/text(?:\?|$)/;

/** `fetch` with `Dispatch-Asks: 1` beside the request's own headers. */
function fetchWithAsks(url: string, init: RequestInit): Promise<Response> {
  const headers = new Headers(init.headers);
  headers.set(DISPATCH_ASKS_HEADER, "1");
  return fetch(url, { ...init, headers });
}

/** How the stage reads Dispatch at the case's time (`SKILL_REBUILD_AS_OF`): `broker`, the default,
 * on the secrets broker's read-only token cut at `at`, or `query`, on the session's own
 * credential with `as_of=<at>` in each read's query. */
export function captureMode(env: Environment): "broker" | "query" {
  const mode = env.SKILL_REBUILD_AS_OF;
  if (mode === undefined || mode === "") return "broker";
  if (mode === "query") return "query";
  // The value is not quoted: a token pasted into the wrong variable would be printed.
  throw new Error(
    "SKILL_REBUILD_AS_OF takes query, which reads Dispatch with as_of in each read's query; leave it unset to read on the broker's read-only token cut at the case's time"
  );
}

/** `route` with `name=value` set in its query: each pair of that name taken out, the others kept
 * as written, and the pair added last, encoded as `URLSearchParams` encodes it, as the CLI does. */
function withQueryMember(route: string, name: string, value: string): string {
  const rest = withoutQueryMember(route, name).route;
  return `${rest}${rest.includes("?") ? "&" : "?"}${new URLSearchParams({ [name]: value })}`;
}

/**
 * The code of Dispatch's 503 for a search whose statement ran past its bound, so it found nothing
 * (`apicode.SearchTimeout`, packages/envoy/internal/dispatch/api/apicode/codes.go). Asked again,
 * the same search runs past its bound again. packages/contracts holds no constant of it.
 */
export const SEARCH_TIMEOUT = "SEARCH_TIMEOUT";

/**
 * Dispatch's refusals of a read it serves no answer of at a cut, each code by the status it is
 * answered with: an `as_of` on a route that keeps no history, or a filter such a read cannot
 * evaluate at a cut (400 AS_OF_NOT_SERVED); a token that carries a cut on such a route (403
 * AS_OF_TOKEN_NOT_SERVED); and a search whose statement ran past its bound (503 SEARCH_TIMEOUT).
 */
const NOT_SERVED_AT_A_CUT: ReadonlyMap<number, string> = new Map([
  [400, DISPATCH_AS_OF_NOT_SERVED],
  [403, DISPATCH_AS_OF_TOKEN_NOT_SERVED],
  [503, SEARCH_TIMEOUT],
]);

/** The code of an answer of Dispatch's (`{error, code}`), as far as this module reads it. */
const RefusalCode = z.looseObject({ code: z.string() });

/** The code of `response` when it is one of NOT_SERVED_AT_A_CUT, by its status and the code its
 * body names; undefined for any other answer. It reads the body only when the status is one
 * NOT_SERVED_AT_A_CUT names. */
async function notServedAtTheCut(response: Response): Promise<string | undefined> {
  const code = NOT_SERVED_AT_A_CUT.get(response.status);
  if (code === undefined) return undefined;
  const refusal = RefusalCode.safeParse(parsedJson(await response.text()));
  return refusal.success && refusal.data.code === code ? code : undefined;
}

/** Dispatch's address and credential for the stage's reads (`captureMode`): in the default mode
 * the broker's read-only token cut at `asOf`, or with no cut where `asOf` is undefined; with
 * `SKILL_REBUILD_AS_OF=query` the session's own credential, since each read then names its cut in
 * its own query. */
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

/** A read's status and body as Dispatch answered it. */
export type PresentAnswer = { status: number; body: string };

/**
 * `route` read at production Dispatch in the present, at no cut, as the capture reads a plans read
 * (captureDispatch): on the broker's read-only token with no cut, or, with
 * `SKILL_REBUILD_AS_OF=query`, on the session's own credential with no `as_of`. The stage reads the
 * routes that keep no history this way: a document version's time and the daemon's recorded
 * observations (catch-up-capture.ts). An outage fails the read; any other answer is the caller's
 * to judge.
 */
export async function presentRead(env: Environment, route: string): Promise<PresentAnswer> {
  const { url, credential } = await stageCredentials(env, undefined);
  const response = await dispatchGet(credential, fetch, `${url}${route}`);
  if (outage(response.status)) throw new Error(`Dispatch GET ${route} answered ${response.status}`);
  return { status: response.status, body: await response.text() };
}

/**
 * Each path read at production Dispatch at the case's time `at`, then each path `follow` names from
 * the answers held, until it names none unread. By default the reads go on the broker's read-only
 * token cut at `at`, which is the one input naming the cut; with `SKILL_REBUILD_AS_OF=query`
 * (`captureMode`) they go on the session's own credential, each with `as_of=<at>` added to its
 * query and its answer recorded under the path without it. Dispatch writes `Dispatch-As-Of` on a
 * 2xx or a 304 only (packages/envoy/internal/dispatch/api/as_of_answer.go), so such an answer must
 * name the cut; a 404 is kept because a path can be absent at the cut, an outage is recorded as
 * unavailable, and any other status is refused.
 *
 * A read Dispatch serves no answer of at the cut, by the code of its refusal
 * (`notServedAtTheCut`), is not captured: the capture names it among the `uncaptured`, with that
 * code, and goes on. A route that keeps no history refuses it in both modes, and a search whose
 * statement runs past its bound found nothing to capture.
 *
 * A plans read (planning-capture.ts `PLANS_ROUTE`) holds no history and is refused any cut, so it
 * reads the present in both modes, with `until=<at>` set in its query, which keeps the issues
 * closed before the case's time: on the broker's read-only token with no cut, or on the session's
 * own credential. Its answer names no cut, so none is required, and it is recorded under the path
 * as the CLI sends it; the stage then leaves out of it what was recorded after the cut
 * (planning-capture.ts `plansAtTheCut`).
 */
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
  // The broker's token with no cut is traded only for a plans read, at the first one.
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
    // The plans read reads the present, which Dispatch serves.
    const notServed = plans ? undefined : await notServedAtTheCut(response);
    if (notServed !== undefined) return { path: route, code: notServed };
    if (outage(status)) throw new Error(`Dispatch GET ${route} answered ${status}`);
    const answered = (status >= 200 && status < 300) || status === 304;
    if (!answered && status !== 404) {
      throw new DispatchRefusal(`Dispatch GET ${route} answered ${status}`);
    }
    // A plans read answers the present, bounded by until, and names no cut.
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
