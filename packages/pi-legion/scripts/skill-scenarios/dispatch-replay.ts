import { appendFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { goBlankPattern } from "@legion/contracts/go-blank";
import { z } from "zod";
import { readPaths } from "./approval-paths";
import { badRequestPath, goPathSegments } from "./go-request-path";
import { parsedJson } from "./json-text";
import type {
  CapturedRead,
  DispatchReadLine,
  ROUND_TRIP_PATHS,
  StandInFault,
} from "./owner-cases-contracts";
import { parseInstant } from "./production-dispatch";
import { isJson } from "./replay-values";
import type { ReplayWrites } from "./replay-writes";
import {
  jsonPage,
  jsonRead,
  notCapturedAnswer,
  recordedWriteRefusal,
  type ServedRead,
} from "./stand-in-answers";

export async function append(file: string, row: object): Promise<void> {
  await appendFile(file, `${JSON.stringify(row)}\n`, { mode: 0o600 });
}

export function withoutQueryMember(
  route: string,
  name: string
): { route: string; values: string[] } {
  const mark = route.indexOf("?");
  if (mark === -1) return { route, values: [] };
  const kept: string[] = [];
  const values: string[] = [];
  for (const pair of route.slice(mark + 1).split("&")) {
    const [entry] = new URLSearchParams(pair);
    if (entry?.[0] === name) values.push(entry[1]);
    else if (pair !== "") kept.push(pair);
  }
  return { route: `${route.slice(0, mark)}${kept.length ? `?${kept.join("&")}` : ""}`, values };
}

export async function keptWrite(
  log: string,
  service: string,
  request: Request,
  body: string
): Promise<Response> {
  const { pathname, search } = new URL(request.url);
  await append(log, {
    at: new Date().toISOString(),
    method: request.method,
    path: `${pathname}${search}`,
    body,
  });
  return recordedWriteRefusal(service);
}

export type DispatchReplay = {
  reads: readonly CapturedRead[];
  withheld: readonly string[];
  at: string;
  session: string;
  sessions?: ReadonlySet<string>;
  writes?: ReplayWrites;
  issueReadCounts: boolean;
  onFault: (fault: StandInFault) => void;
};

type RoundTrip = { readonly parserRoute: string; readonly stored: z.ZodType<string> };

const MARKDOWN_ROUND_TRIP: RoundTrip = {
  parserRoute: "POST /api/v1/markdown/round-trip",
  stored: z.looseObject({ markdown: z.string().default("") }).transform(({ markdown }) => markdown),
};

const FILE_ROUND_TRIP: RoundTrip = {
  parserRoute: "POST /api/v1/markdown/file-round-trip",
  stored: z
    .looseObject({ file: z.base64().default("") })
    .transform(({ file }) => Buffer.from(file, "base64").toString("utf8")),
};

const ROUND_TRIPS: Readonly<Record<(typeof ROUND_TRIP_PATHS)[number], RoundTrip>> = {
  "/api/v1/markdown/round-trip": MARKDOWN_ROUND_TRIP,
  "/api/v1/markdown/file-round-trip": FILE_ROUND_TRIP,
  "/api/v2/markdown-round-trips": MARKDOWN_ROUND_TRIP,
  "/api/v2/markdown-file-round-trips": FILE_ROUND_TRIP,
};

type Call =
  | { readonly kind: "read" }
  | { readonly kind: "round trip"; readonly writes: ReplayWrites; readonly parserRoute: string }
  | { readonly kind: "round trip"; readonly stored: string }
  | { readonly kind: "write" };

function callOf(
  method: string,
  pathname: string,
  body: string | undefined,
  writes: ReplayWrites | undefined
): Call {
  if (method === "GET" || method === "HEAD") return { kind: "read" };
  const roundTrip =
    method === "POST" && Object.hasOwn(ROUND_TRIPS, pathname)
      ? ROUND_TRIPS[pathname as keyof typeof ROUND_TRIPS]
      : undefined;
  if (roundTrip === undefined) return { kind: "write" };
  const { parserRoute } = roundTrip;
  if (writes !== undefined) return { kind: "round trip", writes, parserRoute };
  const stored = body === undefined ? undefined : roundTrip.stored.safeParse(parsedJson(body));
  return stored?.success ? { kind: "round trip", stored: stored.data } : { kind: "write" };
}

async function bodyOf(
  request: Request
): Promise<{ readonly bytes: Uint8Array; readonly text: string } | { readonly unread: unknown }> {
  if (request.method === "GET" || request.method === "HEAD")
    return { bytes: new Uint8Array(), text: "" };
  try {
    const bytes = new Uint8Array(await request.arrayBuffer());
    return { bytes, text: new TextDecoder().decode(bytes) };
  } catch (unread) {
    return { unread };
  }
}

export function goTime(nanos: bigint): string {
  const fraction = (nanos % 1_000_000_000n).toString().padStart(9, "0").replace(/0+$/, "");
  const second = new Date(Number(nanos / 1_000_000_000n) * 1000).toISOString().slice(0, 19);
  return `${second}${fraction === "" ? "" : `.${fraction}`}Z`;
}

const SESSION_ANSWERS_WINDOW_NS = 72n * 3_600n * 1_000_000_000n;
const SESSION_ANSWERS_MAX_CHARS = 100_000;

function ownSessionRead(
  session: string,
  pathname: string,
  query: URLSearchParams,
  now: bigint
): ServedRead | undefined {
  const answersPath = `/api/v1/agents/${encodeURIComponent(session)}/answers`;
  if (pathname !== "/api/v1/asks/open" && pathname !== answersPath) return undefined;
  const keys = [...query.keys()];
  const sinces = query.getAll("since");
  const since = sinces[0] === undefined ? undefined : parseInstant(sinces[0]);
  if (sinces.length > 1 || (sinces.length === 1 && since === undefined)) return undefined;
  let body: object;
  if (pathname === "/api/v1/asks/open") {
    const authors = query.getAll("author_session");
    if (
      keys.some((key) => key !== "author_session" && key !== "since") ||
      authors.length !== 1 ||
      authors[0]?.trim() !== session
    )
      return undefined;
    body = {
      session_id: session,
      as_of: goTime(now),
      opened_since: false,
      count: 0,
      waiting_on_human: 0,
      waiting_on_agent: 0,
      asks: [],
    };
  } else {
    const maxChars = query.getAll("max_chars");
    const rawLimit = maxChars[0] ?? "1";
    const limit = /^[+-]?\d+$/.test(rawLimit) ? Number(rawLimit) : Number.NaN;
    const flags = ["command_outcomes", "targeted_comments"].map((flag) => query.getAll(flag));
    if (
      keys.some(
        (key) =>
          key !== "since" &&
          key !== "max_chars" &&
          key !== "command_outcomes" &&
          key !== "targeted_comments"
      ) ||
      maxChars.length > 1 ||
      flags.some(
        (values) =>
          values.length > 1 ||
          (values.length === 1 && values[0] !== "true" && values[0] !== "false")
      ) ||
      !(limit >= 1 && limit <= SESSION_ANSWERS_MAX_CHARS)
    )
      return undefined;
    body = {
      session_id: session,
      since: goTime(since ?? now - SESSION_ANSWERS_WINDOW_NS),
      total: 0,
      items: [],
    };
  }
  return jsonRead(body);
}

function ownAnswersPage(session: string, asked: URL, now: bigint): ServedRead | undefined {
  if (asked.pathname !== `/api/v2/agents/${encodeURIComponent(session)}/answers`) return undefined;
  const query = asked.searchParams;
  if ([...query.keys()].some((key) => !["command_outcomes", "limit", "offset"].includes(key)))
    return undefined;
  return jsonPage([], query, {
    session_id: session,
    from: goTime(now - SESSION_ANSWERS_WINDOW_NS),
    to: null,
  });
}

type MarkedRead = ServedRead & {
  marks?: Pick<DispatchReadLine, "from" | "approvalPaths">;
};

function servedByTheRun(replay: DispatchReplay, asked: URL, now: bigint): MarkedRead | undefined {
  const memory = replay.writes?.memory;
  const written = memory?.read(asked.pathname, asked.searchParams);
  if (written !== undefined && memory !== undefined) {
    if (written.uncaptured === true) return { ...written, marks: {} };
    const approvalPaths = readPaths(written.body, memory.openedAsks());
    return {
      ...written,
      marks: { from: "writes", ...(approvalPaths.length === 0 ? {} : { approvalPaths }) },
    };
  }
  const text = memory?.capturedText(asked.pathname, asked.searchParams);
  if (text !== undefined) return { ...text, marks: { from: "parser" } };
  const parsed = memory?.capturedBlocks(asked.pathname, asked.searchParams);
  if (parsed !== undefined) return { ...parsed, marks: { from: "parser" } };
  for (const session of [replay.session, ...(replay.sessions ?? [])]) {
    const own =
      ownSessionRead(session, asked.pathname, asked.searchParams, now) ??
      ownAnswersPage(session, asked, now);
    if (own !== undefined) return { ...own, marks: { from: "session" } };
  }
  return undefined;
}

const CHECKS_READ = /^\/api\/v2\/issues\/([^/]+)\/checks$/;
const CapturedResults = z.looseObject({ checks: z.array(z.unknown()).nullable() });

function capturedResultsPath(asked: URL): string | undefined {
  const [, issue] = CHECKS_READ.exec(asked.pathname) ?? [];
  return issue === undefined ? undefined : `/api/v1/issues/${issue}/results`;
}

function capturedChecksRead(
  captured: ReadonlyMap<string, CapturedRead>,
  asked: URL
): MarkedRead | undefined {
  const read = captured.get(capturedResultsPath(asked) ?? "");
  if (read === undefined || !("body" in read)) return undefined;
  const query = asked.searchParams;
  if ([...query.keys()].some((name) => name !== "limit" && name !== "offset")) return undefined;
  const { status, contentType, body } = read;
  if (status !== 200) return { status, contentType, body };
  const { checks, ...document } = CapturedResults.parse(parsedJson(body));
  return jsonPage(checks ?? [], query, document);
}

const HANDOFF_READ = /^\/api\/v2\/(?:issues\/[^/]+\/handoffs|handoffs\/[^/]+)$/;
const NEWEST_HANDOFF = new URLSearchParams({ include: "body", limit: "1", sort: "-version" });
const HandoffNotFound = z.object({ code: z.literal("HANDOFF_NOT_FOUND") });
const HandoffRows = z.array(z.looseObject({ id: z.string(), phase: z.string() })).nullable();

function newestHandoffPhase(asked: URL): string | undefined {
  const rest = new URLSearchParams(asked.searchParams);
  const phase = rest.get("phase");
  rest.delete("phase");
  rest.sort();
  return phase !== null && String(rest) === String(NEWEST_HANDOFF) ? phase : undefined;
}

function capturedHandoffPaths(asked: URL): { readonly path?: string; readonly latest?: string } {
  if (!HANDOFF_READ.test(asked.pathname)) return {};
  const path = asked.pathname.replace("/api/v2/", "/api/v1/");
  const phase = path.endsWith("/handoffs") ? newestHandoffPhase(asked) : undefined;
  return phase === undefined ? { path } : { path, latest: `${path}/${phase}/latest` };
}

function capturedHandoffRead(
  captured: ReadonlyMap<string, CapturedRead>,
  asked: URL
): MarkedRead | undefined {
  const query = asked.searchParams;
  const paths = capturedHandoffPaths(asked);
  const latest = captured.get(paths.latest ?? "");
  if (latest !== undefined && "body" in latest) return latestHandoffPage(latest, query);
  const read = captured.get(paths.path ?? "");
  if (read === undefined || !("body" in read)) return undefined;
  const { status, contentType, body } = read;
  const listed = asked.pathname.endsWith("/handoffs");
  const known = listed ? ["limit", "offset", "phase"] : [];
  if (paths.latest !== undefined) known.push("sort", "include");
  if ([...query.keys()].some((name) => !known.includes(name))) return undefined;
  if (!listed || status !== 200) return { status, contentType, body };
  const phase = query.get("phase");
  const rows = (HandoffRows.parse(parsedJson(body)) ?? []).filter(
    (row) => phase === null || row.phase === phase
  );
  const [newest, ...older] = rows;
  if (paths.latest === undefined || newest === undefined) return jsonPage(rows, query);
  const whole = captured.get(`/api/v1/handoffs/${newest.id}`);
  if (whole?.status !== 200 || !("body" in whole)) return undefined;
  return jsonPage([parsedJson(whole.body), ...older], query);
}

function latestHandoffPage(
  { status, contentType, body }: Extract<CapturedRead, { body: string }>,
  query: URLSearchParams
): ServedRead {
  const answer = parsedJson(body);
  if (status === 200) return jsonPage([answer], query);
  if (HandoffNotFound.safeParse(answer).success) return jsonPage([], query);
  return { status, contentType, body };
}

const REFERENCED_BY_COUNT = "referenced_by_count";

function issueReadForm(
  route: string,
  counts: boolean
): { readonly route: string; readonly uncounted: boolean } | { readonly refusal: ServedRead } {
  const [api, v1, kind, key, ...rest] = goPathSegments(route.split("?")[0] ?? "") ?? [];
  if (api !== "api" || v1 !== "v1" || kind !== "issues" || key === undefined || rest.length > 0)
    return { route, uncounted: false };
  const counted = withoutQueryMember(route, REFERENCED_BY_COUNT);
  if (counted.values.length === 0) return { route, uncounted: false };
  if (!counts) return { route: counted.route, uncounted: false };
  if (counted.values.length === 1 && counted.values[0] === "none")
    return { route: counted.route, uncounted: true };
  return {
    refusal: jsonRead(
      { error: "referenced_by_count must be given once, as none", code: "INVALID_QUERY" },
      400
    ),
  };
}

function includedBlocks(
  route: string
): { readonly route: string; readonly id: string } | undefined {
  const { pathname, search } = new URL(route, "http://localhost");
  const [api, v2, kind, id, ...rest] = goPathSegments(pathname) ?? [];
  const sent = pathname.split("/")[4];
  return api === "api" &&
    v2 === "v2" &&
    kind === "artifacts" &&
    id !== undefined &&
    rest.length === 0 &&
    search === "?include=blocks"
    ? { route: `/api/v1/artifacts/${sent}/blocks`, id }
    : undefined;
}

function documentOfBlocks(id: string, body: string | Uint8Array): string {
  const blocks = parsedJson(typeof body === "string" ? body : Buffer.from(body).toString("utf8"));
  return JSON.stringify({ id, blocks });
}

function uncountedIssue(route: string, body: string | Uint8Array): string {
  const issue = parsedJson(typeof body === "string" ? body : Buffer.from(body).toString("utf8"));
  if (!isJson(issue))
    throw new Error(`the answer of GET ${route} holds no issue to answer without its count`);
  return JSON.stringify({ ...issue, [REFERENCED_BY_COUNT]: null });
}

export async function dispatchReplayStandIn(directory: string, replay: DispatchReplay) {
  const cut = parseInstant(replay.at);
  if (cut === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  const started = performance.now();
  const writeLog = path.join(directory, "dispatch-writes.jsonl");
  const readLog = path.join(directory, "dispatch-reads.jsonl");
  await writeFile(writeLog, "", { mode: 0o600, flag: "wx" });
  await writeFile(readLog, "", { mode: 0o600, flag: "wx" });
  const byPath = new Map(replay.reads.map((read) => [read.path, read]));
  const respond = async (
    request: Request,
    route: string,
    call: Call,
    body: { readonly bytes: Uint8Array; readonly text: string }
  ): Promise<Response> => {
    const { pathname } = new URL(request.url);
    const recordRead = (
      status: number,
      captured: boolean,
      marks: Pick<DispatchReadLine, "from" | "withheld" | "approvalPaths"> = {}
    ) =>
      append(readLog, {
        at: new Date().toISOString(),
        method: request.method,
        path: route,
        status,
        captured,
        ...marks,
      });
    if (call.kind === "read") {
      if (goPathSegments(pathname) === undefined) {
        await recordRead(400, true);
        return badRequestPath();
      }
      const asOf = withoutQueryMember(route, "as_of");
      const [named] = asOf.values;
      const atCut = asOf.values.length === 1 && named !== undefined && parseInstant(named) === cut;
      const readRoute = atCut ? asOf.route : route;
      const document = includedBlocks(readRoute);
      const form = issueReadForm(document?.route ?? readRoute, replay.issueReadCounts);
      if ("refusal" in form) {
        await recordRead(form.refusal.status, true);
        return new Response(request.method === "HEAD" ? null : form.refusal.body, {
          status: form.refusal.status,
          headers: { "content-type": form.refusal.contentType },
        });
      }
      const capturedRoute = form.route;
      const asAsked = (status: number, body: string | Uint8Array) => {
        if (status < 200 || status >= 300) return body;
        if (document !== undefined) return documentOfBlocks(document.id, body);
        return form.uncounted ? uncountedIssue(capturedRoute, body) : body;
      };
      const asked = new URL(capturedRoute, request.url);
      const served =
        atCut || asOf.values.length === 0
          ? (servedByTheRun(
              replay,
              asked,
              atCut ? cut : cut + BigInt(Math.round((performance.now() - started) * 1e6))
            ) ??
            capturedChecksRead(byPath, asked) ??
            capturedHandoffRead(byPath, asked))
          : undefined;
      if (served !== undefined) {
        if (served.uncaptured === true) {
          await recordRead(404, false);
          return notCapturedAnswer("dispatch", "for this route");
        }
        const answeredBody = request.method === "HEAD" ? null : asAsked(served.status, served.body);
        await recordRead(served.status, true, served.marks);
        const answered = served.status >= 200 && served.status < 300;
        return new Response(answeredBody, {
          status: served.status,
          headers: {
            "content-type": served.contentType,
            ...(atCut && answered ? { [DISPATCH_AS_OF_HEADER]: replay.at } : {}),
          },
        });
      }
      const answer = byPath.get(capturedRoute);
      if (!answer) {
        const { path = capturedResultsPath(asked) ?? capturedRoute, latest = path } =
          capturedHandoffPaths(asked);
        const withheld = replay.withheld.includes(path) || replay.withheld.includes(latest);
        await recordRead(404, false, withheld ? { withheld } : {});
        return notCapturedAnswer("dispatch", "for this route");
      }
      const noBody = answer.status === 204 || answer.status === 205 || answer.status === 304;
      const answeredBody =
        request.method === "HEAD" || noBody
          ? null
          : asAsked(
              answer.status,
              "body" in answer ? answer.body : Buffer.from(answer.bodyBase64, "base64")
            );
      await recordRead(answer.status, true);
      const namesCut = atCut && (noBody || (answer.status >= 200 && answer.status < 300));
      return new Response(answeredBody, {
        status: answer.status,
        headers: {
          "content-type": answer.contentType,
          ...(namesCut ? { [DISPATCH_AS_OF_HEADER]: replay.at } : {}),
        },
      });
    }
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    const keyed: Record<string, string> = key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key };
    if (call.kind === "round trip") {
      if ("writes" in call) {
        const answer = call.writes.roundTrip(call.parserRoute, body.text);
        await recordRead(answer.status, true);
        return new Response(answer.body, {
          status: answer.status,
          headers: { ...answer.headers, ...keyed },
        });
      }
      await recordRead(200, true);
      return Response.json(
        { markdown: goBlankPattern.test(call.stored) ? "" : call.stored },
        { headers: keyed }
      );
    }
    if (replay.writes === undefined) return keptWrite(writeLog, "dispatch", request, body.text);
    const outcome = await replay.writes.write({
      method: request.method,
      url: new URL(request.url),
      headers: request.headers,
      bytes: body.bytes,
    });
    const { response, ...marks } = outcome;
    await append(writeLog, {
      at: new Date().toISOString(),
      method: request.method,
      path: route,
      body: body.text,
      ...marks,
      status: response.status,
    });
    return response;
  };
  return Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      const route = `${pathname}${search}`;
      const body = await bodyOf(request);
      const call = callOf(
        request.method,
        pathname,
        "text" in body ? body.text : undefined,
        replay.writes
      );
      try {
        if ("unread" in body) throw body.unread;
        return await respond(request, route, call, body);
      } catch (error) {
        const log = call.kind === "write" ? writeLog : readLog;
        let fault: StandInFault = {
          at: new Date().toISOString(),
          method: request.method,
          path: route,
          fault: faultOf(error),
        };
        try {
          await append(log, fault);
        } catch (unkept) {
          fault = {
            ...fault,
            fault: `${fault.fault}; and ${path.basename(log)} could not keep its line: ${faultOf(unkept)}`,
          };
        }
        replay.onFault(fault);
        return new Promise<Response>(() => {});
      }
    },
  });
}

function faultOf(error: unknown): string {
  return error instanceof Error ? error.message || error.name : String(error) || "an empty throw";
}
