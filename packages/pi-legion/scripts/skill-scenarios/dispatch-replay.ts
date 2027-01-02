import { appendFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { goBlankPattern } from "@legion/contracts/go-blank";
import { z } from "zod";
import { readPaths } from "./approval-paths";
import { capturedArtifact } from "./captured-lookups";
import {
  type ApiAnswer,
  answered,
  declaredAt,
  isV2,
  parsedAnswer,
  problem,
  refusedAtV2,
  undeclaredBody,
} from "./dispatch-v2";
import { canonicalRoute, v2Read } from "./dispatch-v2-reads";
import { badRequestPath, goPathSegments } from "./go-request-path";
import { parsedJson } from "./json-text";
import type {
  CapturedRead,
  DispatchReadLine,
  ROUND_TRIP_PATHS,
  StandInFault,
} from "./owner-cases-contracts";
import { parseInstant } from "./production-dispatch";
import { goQuote, isJson } from "./replay-values";
import type { ReplayWrites } from "./replay-writes";
import {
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
  | { readonly kind: "ask comparison" }
  | { readonly kind: "write" };

function callOf(
  method: string,
  { pathname, searchParams }: URL,
  body: string | undefined,
  writes: ReplayWrites | undefined
): Call {
  if (method === "GET" || method === "HEAD") return { kind: "read" };
  if (pathname.endsWith("/asks") && searchParams.has("dry_run")) return { kind: "ask comparison" };
  const roundTrip =
    method === "POST" && Object.hasOwn(ROUND_TRIPS, pathname)
      ? ROUND_TRIPS[pathname as keyof typeof ROUND_TRIPS]
      : undefined;
  if (roundTrip === undefined) return { kind: "write" };
  if (writes !== undefined)
    return { kind: "round trip", writes, parserRoute: roundTrip.parserRoute };
  const stored = body === undefined ? undefined : roundTrip.stored.safeParse(parsedJson(body));
  return stored?.success ? { kind: "round trip", stored: stored.data } : { kind: "write" };
}

// The stand-in compares no question with answered ones. It answers the dry run of an ask's create
// as a Dispatch whose create takes no dry run does: a 400 that names the key, which the CLI reads as
// that older server and then sends the create.
function dryRunKeyUnknown(method: string, pathname: string): ApiAnswer {
  const declared = [...(declaredAt(method, pathname)?.route[2].query.keys() ?? [])].filter(
    (key) => key !== "dry_run"
  );
  return problem(400, {
    code: "QUERY_KEY_UNKNOWN",
    error: `this route does not declare the query key ${goQuote("dry_run")}; it declares ${declared.join(", ")}`,
    key: "dry_run",
    declared,
  });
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

function servedByTheRun(
  replay: DispatchReplay,
  asked: URL,
  now: bigint
): (ServedRead & { marks: Pick<DispatchReadLine, "from" | "approvalPaths"> }) | undefined {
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
    const own = ownSessionRead(session, asked.pathname, asked.searchParams, now);
    if (own !== undefined) return { ...own, marks: { from: "session" } };
  }
  return undefined;
}

function recordedAnswer(read: CapturedRead): ApiAnswer {
  return {
    status: read.status,
    contentType: read.contentType,
    body: "body" in read ? read.body : Buffer.from(read.bodyBase64, "base64"),
  };
}

type ReadMarks = Pick<DispatchReadLine, "from" | "withheld" | "approvalPaths">;

function v2Replay(replay: DispatchReplay) {
  const recorded = new Map(replay.reads.map((read) => [canonicalRoute(read.path), read]));
  for (const read of replay.reads) recorded.set(read.path, read);
  const withheld = new Set(replay.withheld.map(canonicalRoute));
  const routes = replay.reads.map((read) => read.path);
  const captured = (route: string) => {
    const read = recorded.get(route);
    return read?.status === 200 ? parsedAnswer(recordedAnswer(read)) : undefined;
  };
  return (route: string, asked: URL, now: bigint): { answer?: ApiAnswer; marks: ReadMarks } => {
    const sources = new Set<DispatchReadLine["from"]>();
    let held = withheld.has(canonicalRoute(route));
    let superseded = false;
    const sought = (v1: string) => {
      const served = servedByTheRun(replay, new URL(v1, asked), now);
      if (served !== undefined) return served;
      const read = recorded.get(v1) ?? recorded.get(canonicalRoute(v1));
      return read === undefined ? undefined : { ...recordedAnswer(read), marks: {} };
    };
    const converted = v2Read(asked, {
      routes,
      opened: (ask) => replay.writes?.memory.openedAsks().has(ask) === true,
      artifact: (id) =>
        capturedArtifact(routes, captured, (artifact) => artifact.id === id)?.artifact,
      known: (v1) => {
        const answer = sought(v1);
        return answer?.contentType === undefined ? undefined : answer;
      },
      read: (v1) => {
        const answer = sought(v1);
        held ||= answer === undefined && withheld.has(canonicalRoute(v1));
        if (answer === undefined) return undefined;
        superseded ||= answer.contentType === undefined;
        sources.add(answer.marks.from);
        return answer.contentType === undefined ? undefined : answer;
      },
    });
    const from = (["writes", "parser", "session"] as const).find((source) => sources.has(source));
    const kept =
      from === undefined && !superseded
        ? (recorded.get(route) ?? recorded.get(canonicalRoute(route)))
        : undefined;
    const answer = kept === undefined ? converted : recordedAnswer(kept);
    if (answer === undefined) return { marks: held ? { withheld: held } : {} };
    const approvalPaths =
      from === "writes" && replay.writes !== undefined
        ? readPaths(answer.body, replay.writes.memory.openedAsks())
        : [];
    return {
      answer,
      marks: {
        ...(from === undefined ? {} : { from }),
        ...(approvalPaths.length === 0 ? {} : { approvalPaths }),
      },
    };
  };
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

// Answers the captured whole list, as a Dispatch older than versions=latest does: a read of an older
// version then needs no route that the case did not capture.
function withoutLatestVersions(route: string): string {
  const [api, v1, kind, key, sub, ...rest] = goPathSegments(route.split("?")[0] ?? "") ?? [];
  if (api !== "api" || v1 !== "v1" || kind !== "issues" || key === undefined || rest.length > 0)
    return route;
  if (sub !== undefined && sub !== "artifacts") return route;
  const asked = withoutQueryMember(route, "versions");
  return asked.values.length === 1 && asked.values[0] === "latest" ? asked.route : route;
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
  const v2Answer = v2Replay(replay);
  const respond = async (
    request: Request,
    route: string,
    call: Call,
    body: { readonly bytes: Uint8Array; readonly text: string }
  ): Promise<Response> => {
    const { pathname } = new URL(request.url);
    const recordRead = (status: number, captured: boolean, marks: ReadMarks = {}) =>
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
      const standing = cut + BigInt(Math.round((performance.now() - started) * 1e6));
      const asOf = withoutQueryMember(route, "as_of");
      const [named] = asOf.values;
      const atCut = asOf.values.length === 1 && named !== undefined && parseInstant(named) === cut;
      if (isV2(pathname)) {
        const dated = atCut && declaredAt("GET", pathname)?.route[2].query.has("as_of") === true;
        const asked = dated ? asOf.route : route;
        const { answer, marks } = v2Answer(
          asked,
          new URL(asked, request.url),
          dated ? cut : standing
        );
        await recordRead(answer?.status ?? 404, answer !== undefined, marks);
        if (answer === undefined)
          return refusedAtV2(pathname, notCapturedAnswer("dispatch", "for this route"));
        return new Response(request.method === "HEAD" ? null : answer.body, {
          status: answer.status,
          headers: {
            "content-type": answer.contentType,
            ...(dated && answer.status < 300 ? { [DISPATCH_AS_OF_HEADER]: replay.at } : {}),
          },
        });
      }
      const form = issueReadForm(
        withoutLatestVersions(atCut ? asOf.route : route),
        replay.issueReadCounts
      );
      if ("refusal" in form) {
        await recordRead(form.refusal.status, true);
        return new Response(request.method === "HEAD" ? null : form.refusal.body, {
          status: form.refusal.status,
          headers: { "content-type": form.refusal.contentType },
        });
      }
      const capturedRoute = form.route;
      const asAsked = (status: number, body: string | Uint8Array) =>
        form.uncounted && status >= 200 && status < 300
          ? uncountedIssue(capturedRoute, body)
          : body;
      const asked = new URL(capturedRoute, request.url);
      const served =
        atCut || asOf.values.length === 0
          ? servedByTheRun(replay, asked, atCut ? cut : standing)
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
        const withheld = replay.withheld.includes(capturedRoute);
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
    if (call.kind === "ask comparison") {
      await recordRead(400, true);
      return answered(dryRunKeyUnknown(request.method, pathname));
    }
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    const keyed: Record<string, string> = key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key };
    if (call.kind === "round trip") {
      const type = request.headers.get("content-type") ?? "";
      const undeclared = isV2(pathname)
        ? undeclaredBody(request.method, new URL(request.url), type, body.bytes)
        : undefined;
      if (undeclared !== undefined) {
        await recordRead(undeclared.status, true);
        return answered(undeclared);
      }
      if ("writes" in call) {
        const answer = call.writes.roundTrip(call.parserRoute, body.text);
        await recordRead(answer.status, true);
        const response = new Response(answer.body, {
          status: answer.status,
          headers: { ...answer.headers, ...keyed },
        });
        return isV2(pathname) && answer.status >= 300 ? refusedAtV2(pathname, response) : response;
      }
      await recordRead(200, true);
      return Response.json(
        { markdown: goBlankPattern.test(call.stored) ? "" : call.stored },
        { headers: keyed }
      );
    }
    if (replay.writes === undefined) {
      const refused = await keptWrite(writeLog, "dispatch", request, body.text);
      return isV2(pathname) ? refusedAtV2(pathname, refused) : refused;
    }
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
      const url = new URL(request.url);
      const route = `${url.pathname}${url.search}`;
      const body = await bodyOf(request);
      const call = callOf(
        request.method,
        url,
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
