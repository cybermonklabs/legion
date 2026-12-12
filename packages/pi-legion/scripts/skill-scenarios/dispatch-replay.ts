/**
 * The Dispatch replay stand-in a staged case's run meets (rebuild.ts runStagedCase): a loopback
 * Dispatch that answers each read from the case's capture at the case's cut, the reads of the
 * run's own session as Dispatch answers a session that has asked nothing (`ownSessionRead`),
 * Dispatch's two round trips, and, for a case whose `world.writes` is `answered`, the run's writes
 * (replay-writes.ts) and its reads of what it wrote (replay-memory.ts).
 * It sends nothing anywhere. A fault of its own
 * while it answers a request, a call of the case's parser that fails among them, gets no answer:
 * it logs the fault and stops the run (`onFault`).
 */
import { appendFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_HEADER,
  parseAsOfAbsent,
} from "@legion/contracts/dispatch-api-limits";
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
  jsonRead,
  notCapturedAnswer,
  recordedWriteRefusal,
  type ServedRead,
} from "./stand-in-answers";

/** Appends `row` to `file` as one line of JSON, the file's mode 0600 where it makes it. */
export async function append(file: string, row: object): Promise<void> {
  await appendFile(file, `${JSON.stringify(row)}\n`, { mode: 0o600 });
}

/** `route` with each pair of its query named `name` taken out, the others kept as written, and
 * the values of the pairs taken out. */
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

/** Keeps `request`, a write to a replay stand-in of `service` that it does not answer as its
 * service would, in `log`, `<service>-writes.jsonl` (ReplayWriteLine with no `answered`): its
 * method, its path with the query, and `body`, its body as text. It answers the write 403
 * REBUILD_WRITE_RECORDED. */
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

/** What the Dispatch stand-in replays: the bundle's reads and the case's cut, the run's own session
 * (runStagedCase), whose reads of itself it answers (`ownSessionRead`), and each later session of
 * the run (`sessions`, a sub-owner's), whose reads of itself it answers as the first's; and, for a
 * case whose `world.writes` is `answered`, the run's answered writes (replay-writes.ts); and what it
 * does at a fault of its own while it answers a request (`onFault`), once that fault's line is
 * kept. */
export type DispatchReplay = {
  reads: readonly CapturedRead[];
  /** The reads the stage held out of `reads` (StagedCase's `withheld`, bet-992.ts withheldRead): a
   *  document's, a read of posts, or a page of events (an issue's events after a sequence number,
   *  as the planning capture follows them), each by its path and query. */
  withheld: readonly string[];
  at: string;
  session: string;
  sessions?: ReadonlySet<string>;
  writes?: ReplayWrites;
  /** Whether the Dispatch served at the case's time reads an issue read's `referenced_by_count`
   *  (dispatch-blocks-glue.ts issueReadCounts, read from that commit's source): it decides how the
   *  stand-in answers an issue read that names it (`issueReadForm`). */
  issueReadCounts: boolean;
  /** Called at each fault of the stand-in's, after its line is kept (StandInFault), or with what
   *  kept it from keeping that line: the run stops there (runStagedCase), since the stand-in
   *  answers that request nothing. */
  onFault: (fault: StandInFault) => void;
};

/**
 * Dispatch's two round trips, by path (packages/envoy/internal/dispatch/api/markdown_round_trip.go),
 * which write nothing and read no row: each answers `{markdown}`, the text Dispatch would store
 * for the text it is given, inline or a file's bytes in base64, or the route's refusal of the
 * text. `dispatch artifact` asks one before each upload of a markdown document and refuses the
 * upload when it is not answered (`storedTextCheck`, envoy-client's
 * dispatch-commands/stored-text.ts). A case whose writes are answered has the route's own handler,
 * built with its parser, answer each (replay-writes.ts `roundTrip`): the status, the headers and
 * the body the route answers, its refusals among them, or the router's own fallback for a route
 * whose handler the commit's api package does not declare. Any other case, which builds no
 * parser, has the stand-in answer the text as given, and the file's bytes as UTF-8, making none
 * of the route's refusals; these schemas read its body.
 */
const ROUND_TRIPS: Readonly<Record<(typeof ROUND_TRIP_PATHS)[number], z.ZodType<string>>> = {
  "/api/v1/markdown/round-trip": z
    .looseObject({ markdown: z.string().default("") })
    .transform(({ markdown }) => markdown),
  "/api/v1/markdown/file-round-trip": z
    .looseObject({ file: z.base64().default("") })
    .transform(({ file }) => Buffer.from(file, "base64").toString("utf8")),
};

/** What the stand-in does with a request, decided once, before it answers it, from its method,
 *  its path and its body (`callOf`): a read, a GET or a HEAD; one of Dispatch's round trips,
 *  answered by the case's answered writes (`writes`, replay-writes.ts `roundTrip`) or, for a case
 *  that builds no parser, as given (`stored`, the text ROUND_TRIPS reads from its body); or a
 *  write. The line of a read or a round trip goes in `dispatch-reads.jsonl`, a write's in
 *  `dispatch-writes.jsonl`, and the line of a fault of the stand-in's on it goes in the same. */
type Call =
  | { readonly kind: "read" }
  | { readonly kind: "round trip"; readonly writes: ReplayWrites }
  | { readonly kind: "round trip"; readonly stored: string }
  | { readonly kind: "write" };

/** The call (Call) a request of `method` to `pathname` with `body`, its body's text, is for a
 *  stand-in whose answered writes are `writes`, `body` undefined where it did not arrive. A round
 *  trip of a case that builds no parser is one where ROUND_TRIPS reads its body, else a write the
 *  stand-in keeps and answers 403 (`keptWrite`), as is one whose body did not arrive. */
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
  if (writes !== undefined) return { kind: "round trip", writes };
  const stored = body === undefined ? undefined : roundTrip.safeParse(parsedJson(body));
  return stored?.success ? { kind: "round trip", stored: stored.data } : { kind: "write" };
}

/** `request`'s body, its bytes and their text, or what kept it from arriving; a GET's or a HEAD's,
 *  which the stand-in never reads, is empty. */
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

/** `nanos`, nanoseconds since the epoch, as Go's encoding/json writes a time.Time in UTC: RFC 3339
 * with the fraction's trailing zeros left out, the form Dispatch answers each time in. */
function goTime(nanos: bigint): string {
  const fraction = (nanos % 1_000_000_000n).toString().padStart(9, "0").replace(/0+$/, "");
  const second = new Date(Number(nanos / 1_000_000_000n) * 1000).toISOString().slice(0, 19);
  return `${second}${fraction === "" ? "" : `.${fraction}`}Z`;
}

/** How far back an answers read with no `since` reads from the time it answers at, and the largest
 * `max_chars` it takes (sessionAnswersWindow and sessionAnswersMaxChars,
 * packages/envoy/internal/dispatch/api/session_answers.go). */
const SESSION_ANSWERS_WINDOW_NS = 72n * 3_600n * 1_000_000_000n;
const SESSION_ANSWERS_MAX_CHARS = 100_000;

/**
 * The answer Dispatch gives a read the plugins of the run's own session `session` make of it at
 * start (runStagedCase), as for a session that has asked nothing and been answered nothing, at
 * `now`, the time Dispatch answers at; undefined for every other read, one naming another session
 * among them:
 * - `GET /api/v1/asks/open?author_session=<session>[&since=<time>]`, the open asks it wrote
 *   (listOpenAsks and openAsksResponse, packages/envoy/internal/dispatch/api/asks.go): none, its
 *   `as_of` the time it answers at;
 * - `GET /api/v1/agents/<session>/answers[?since=<time>][&max_chars=<n>][&command_outcomes=<bool>]`,
 *   what people wrote to it (listSessionAnswers, api/session_answers.go, and
 *   model.SessionAnswersResponse): no item, with or without command outcomes, its `since` the
 *   window's start, `SESSION_ANSWERS_WINDOW_NS` before the time it answers at where the read
 *   names none.
 * A read with a query member the route does not read, or one it refuses the form of, is not
 * answered here; the stand-in makes none of the routes' refusals of a `since` out of their bounds.
 */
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
    // max_chars, where named, is one integer as strconv.Atoi reads it (parseQueryInt), in bounds.
    const maxChars = query.getAll("max_chars");
    const rawLimit = maxChars[0] ?? "1";
    const limit = /^[+-]?\d+$/.test(rawLimit) ? Number(rawLimit) : Number.NaN;
    // listSessionAnswers reads one untrimmed true/false through parseQueryBool.
    const commandOutcomes = query.getAll("command_outcomes");
    if (
      keys.some((key) => key !== "since" && key !== "max_chars" && key !== "command_outcomes") ||
      maxChars.length > 1 ||
      commandOutcomes.length > 1 ||
      (commandOutcomes.length === 1 &&
        commandOutcomes[0] !== "true" &&
        commandOutcomes[0] !== "false") ||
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

/** A read the run itself answers: from its writes, else from the case's parser for captured
 * document text and blocks (replay-memory.ts capturedText, capturedBlocks), else from its own
 * session (`ownSessionRead`), with the source recorded in `dispatch-reads.jsonl` (`marks`); a read
 * its writes leave uncaptured (UNCAPTURED_READ) has none. */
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

/** A segment of a JSON Pointer that indexes an array (RFC 6901: no leading zero). */
const ARRAY_INDEX = /^(?:0|[1-9]\d*)$/;

/** The values `segment`, one unescaped segment of a JSON Pointer, reaches in `value`: the member
 *  of an object it names, the element of an array its index names, or, for `*`, every element of
 *  an array, as `Dispatch-As-Of-Absent` reads `*` (DISPATCH_AS_OF_ABSENT_HEADER). */
function pointed(value: unknown, segment: string): unknown[] {
  if (Array.isArray(value)) {
    if (segment === "*") return value;
    return ARRAY_INDEX.test(segment) && Number(segment) < value.length
      ? [value[Number(segment)]]
      : [];
  }
  return isJson(value) && Object.hasOwn(value, segment) ? [value[segment]] : [];
}

/** Whether `value` still lacks the member `segments` name: some parent the segments before the
 *  last reach exists, and lacks the last as a member of an object or an index of an array. */
function lacks(value: unknown, segments: readonly string[]): boolean {
  const [segment, ...rest] = segments;
  if (segment === undefined) return false;
  if (rest.length > 0) return pointed(value, segment).some((child) => lacks(child, rest));
  if (Array.isArray(value)) return ARRAY_INDEX.test(segment) && Number(segment) >= value.length;
  return isJson(value) && !Object.hasOwn(value, segment);
}

/** The `Dispatch-As-Of-Absent` value a run's 2xx answer `body` of a route carries, `captured` the
 *  value the captured answer of that route carried: each of its RFC 6901 pointers (`~1` read as
 *  `/`, `~0` as `~`) whose member `body` still leaves out (`lacks`). `captured` itself where every
 *  pointer is kept, the kept ones joined with "," where some are, and undefined where none is or
 *  `body` holds no JSON, so a member the run's writes now give is no longer named absent. */
export function stillAbsent(captured: string, body: string | Uint8Array): string | undefined {
  const value = parsedJson(typeof body === "string" ? body : new TextDecoder().decode(body));
  if (value === undefined) return undefined;
  const pointers = parseAsOfAbsent(captured);
  const kept = pointers.filter((pointer) => {
    if (!pointer.startsWith("/")) return false;
    const segments = pointer
      .slice(1)
      .split("/")
      .map((segment) => segment.replaceAll("~1", "/").replaceAll("~0", "~"));
    return lacks(value, segments);
  });
  if (kept.length === 0) return undefined;
  return kept.length === pointers.length ? captured : kept.join(",");
}

/**
 * The query member of `GET /api/v1/issues/{key}` that asks Dispatch to count none of the issue's
 * backlinks. The dispatch CLI reads every issue with `referenced_by_count=none`
 * (`DispatchClient.getIssue`, envoy-client's dispatch-http.ts). A Dispatch whose api package
 * declares `issueReadCountsBacklinks` (packages/envoy/internal/dispatch/api/issue_queries.go)
 * answers that read as the read without it, with `referenced_by_count` null, and refuses any other
 * value, an empty one, or the key given twice, 400 INVALID_QUERY; an older Dispatch ignores the
 * member and answers the read without it. The capture holds the issue read without it
 * (planning-capture.ts planningReads), so the stand-in answers either form from that read
 * (`issueReadForm`), as the Dispatch served at the case's time does (DispatchReplay
 * `issueReadCounts`).
 */
const REFERENCED_BY_COUNT = "referenced_by_count";

/** How the stand-in answers the read of `route`, its path with the query (no `as_of` at the cut),
 *  where the served Dispatch reads `referenced_by_count` (`counts`) or ignores it: for an issue
 *  read that names the member, the route without it, with `uncounted` true where the served
 *  Dispatch reads it and it is named once as `none`, or that Dispatch's refusal (`refusal`) where
 *  it reads it and it is named otherwise; for any other read, the route as it is. */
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

/** `body`, the answer of an issue read Dispatch answered 2xx, as Dispatch answers the read with
 *  `referenced_by_count=none`: the same issue with `referenced_by_count` null. A body that holds
 *  no issue object is a fault of the stand-in's, since its capture or its writes answered the
 *  read 2xx. */
function uncountedIssue(route: string, body: string | Uint8Array): string {
  const issue = parsedJson(typeof body === "string" ? body : Buffer.from(body).toString("utf8"));
  if (!isJson(issue))
    throw new Error(`the answer of GET ${route} holds no issue to answer without its count`);
  return JSON.stringify({ ...issue, [REFERENCED_BY_COUNT]: null });
}

/**
 * The Dispatch replay stand-in of `replay` on loopback, its records in `directory`. It keeps each
 * read in `dispatch-reads.jsonl`: a read the run's writes answer with `from: "writes"`, a read of a
 * captured document's text or blocks the case's parser answers with `from: "parser"`, a read of the run's
 * own session it answers (`ownSessionRead`) with `from: "session"`, and a read the stage
 * withheld, a page of events among them, which it answers 404 REBUILD_NOT_CAPTURED as any read the
 * capture holds no answer of, with `withheld: true`. A read at no cut is answered at the case's cut
 * run on by the time the run has taken, as the answered writes' made-up times are. A 2xx answer
 * the run itself gives (`servedByTheRun`) of a route whose captured answer named members absent
 * (DISPATCH_AS_OF_ABSENT_HEADER) names each of them its body still leaves out (`stillAbsent`), at
 * the cut as at none, as an answer from the capture names them all. An issue read
 * that names `referenced_by_count`, as each of the dispatch CLI's does, is answered as the
 * Dispatch served at the case's time answers it (`issueReadForm`): where that Dispatch reads the
 * member, as the read without it with a null `referenced_by_count` for `none` and 400
 * INVALID_QUERY for any other value; where it does not, as the read without it. The case's
 * block schema, which the stage holds among the reads (block-schema.ts), answers a read of
 * `GET /api/v1/schema/blocks` as any captured read. It keeps each write in `dispatch-writes.jsonl`:
 * for a case whose writes are answered, each is answered as Dispatch answers it (replay-writes.ts)
 * and its row carries `answered` (false, with its `reason`, for every write still answered 403)
 * and `status`, the HTTP status the stand-in answered it with, a refusal Dispatch makes (409
 * PRECONDITION_FAILED, 400) among them, which stores nothing; a write whose object neither the run
 * filed or wrote nor a captured read holds, which the stand-in answers 404 REBUILD_NOT_CAPTURED as
 * a read the capture holds no answer of and stores nothing of, carries `captured: false` and its
 * `reason` in place of `answered`; an answered write that introduced any carries
 * `brokenPointers`: each block pointer it introduced that Dispatch's `pmdoc.CheckBlockPointers`
 * would refuse, which the stand-in did not refuse (replay-memory.ts `brokenPointers`); an answered
 * 2xx write that stored a document's text (an upload of a text, an edit that changed the text, a
 * filing's spec) carries the document's id, its issue, its name and its reference, the markdown
 * stored and its canonical plan tasks, an empty list included, as `storedText`, reusing the parser
 * output the write already obtained (plan-tasks.ts StoredText); a
 * write answered with a refusal Dispatch's own code made (dispatch-blocks.ts) carries
 * `dispatchRefusal`: that refusal's status, code and words; an answered write whose body the
 * case's parser read without its route's own input type carries that route as `untypedBody`
 * (write-route.ts BodyReads); and an answered write that met a path on which the stand-in
 * answers otherwise than Dispatch carries `approvalPaths`, each such path
 * (approval-paths.ts). For any other
 * case each write is answered 403 REBUILD_WRITE_RECORDED (`keptWrite`). A read whose path net/http
 * cannot unescape (a `%` that two hex digits do not follow) is answered as net/http answers it,
 * before Dispatch's router sees it, 400 in plain text (go-request-path.ts), its line `captured:
 * true`, and so is such a write of a case whose writes are answered, its line `answered: true`
 * (replay-writes.ts `write`). Which file a request's line goes in is decided once, before it is
 * answered (Call): the reads' for a read and for a round trip the stand-in answers as one, the
 * writes' for a write, a round trip a case that builds no parser cannot read the body of among
 * them. A fault of the stand-in's while it answers a request, a call of the case's parser that
 * fails (dispatch-blocks.ts ParserFailed) or any other error, gets no answer made up for it: the
 * stand-in keeps a line of its own naming the call and the error (StandInFault) in that same
 * file, calls `replay.onFault`, and holds the request unanswered until the run stops the server,
 * which closes its connection.
 */
export async function dispatchReplayStandIn(directory: string, replay: DispatchReplay) {
  const cut = parseInstant(replay.at);
  if (cut === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  const started = performance.now();
  const writeLog = path.join(directory, "dispatch-writes.jsonl");
  const readLog = path.join(directory, "dispatch-reads.jsonl");
  await writeFile(writeLog, "", { mode: 0o600, flag: "wx" });
  await writeFile(readLog, "", { mode: 0o600, flag: "wx" });
  const byPath = new Map(replay.reads.map((read) => [read.path, read]));
  /** The answer to `request`, of `route` (its path with the query), the call `call` (Call) with
   *  `body`, and its line, in the file `call` names. */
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
      // A read command reads at the cut `cutWhoami` names, with `as_of` in its query: the
      // captured read is the route without it. An `as_of` naming another time, or named twice,
      // keeps the route as sent, which no capture holds (ReadPath refuses `as_of`).
      const asOf = withoutQueryMember(route, "as_of");
      const [named] = asOf.values;
      const atCut = asOf.values.length === 1 && named !== undefined && parseInstant(named) === cut;
      // The CLI's issue read names `referenced_by_count=none`: the captured read is the route
      // without it, answered as the served Dispatch answers that member (issueReadForm).
      const form = issueReadForm(atCut ? asOf.route : route, replay.issueReadCounts);
      if ("refusal" in form) {
        await recordRead(form.refusal.status, true);
        return new Response(request.method === "HEAD" ? null : form.refusal.body, {
          status: form.refusal.status,
          headers: { "content-type": form.refusal.contentType },
        });
      }
      const capturedRoute = form.route;
      // The answer of `capturedRoute`, `body`, as the request asked it, given its status.
      const asAsked = (status: number, body: string | Uint8Array) =>
        form.uncounted && status >= 200 && status < 300
          ? uncountedIssue(capturedRoute, body)
          : body;
      // A read of what the run wrote is answered from its writes, and a read of the run's own
      // session as Dispatch answers a session with no ask and no answer, at the cut as at none.
      const asked = new URL(capturedRoute, request.url);
      const served =
        atCut || asOf.values.length === 0
          ? servedByTheRun(
              replay,
              asked,
              atCut ? cut : cut + BigInt(Math.round((performance.now() - started) * 1e6))
            )
          : undefined;
      if (served !== undefined) {
        // A read the run's writes leave uncaptured is answered as any read the capture holds no
        // answer of.
        if (served.uncaptured === true) {
          await recordRead(404, false);
          return notCapturedAnswer("dispatch", "for this route");
        }
        const servedBody = request.method === "HEAD" ? null : asAsked(served.status, served.body);
        await recordRead(served.status, true, served.marks);
        const answered = served.status >= 200 && served.status < 300;
        const capturedAbsent = byPath.get(capturedRoute)?.asOfAbsent;
        const absent =
          answered && capturedAbsent !== undefined
            ? stillAbsent(capturedAbsent, servedBody ?? served.body)
            : undefined;
        return new Response(servedBody, {
          status: served.status,
          headers: {
            "content-type": served.contentType,
            ...(atCut && answered ? { [DISPATCH_AS_OF_HEADER]: replay.at } : {}),
            ...(absent === undefined ? {} : { [DISPATCH_AS_OF_ABSENT_HEADER]: absent }),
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
      // An answer at a cut names it, as Dispatch's does (DISPATCH_AS_OF_HEADER).
      const namesCut = atCut && (noBody || (answer.status >= 200 && answer.status < 300));
      return new Response(answeredBody, {
        status: answer.status,
        headers: {
          "content-type": answer.contentType,
          ...(namesCut ? { [DISPATCH_AS_OF_HEADER]: replay.at } : {}),
          ...(answer.asOfAbsent === undefined
            ? {}
            : { [DISPATCH_AS_OF_ABSENT_HEADER]: answer.asOfAbsent }),
        },
      });
    }
    // Dispatch's keyed layer names the request's key back on each answer of a write route, and
    // the CLI takes no answer that names none (`#writePayload`, dispatch-http.ts).
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    const keyed: Record<string, string> = key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key };
    if (call.kind === "round trip") {
      if ("writes" in call) {
        const answer = call.writes.roundTrip(`POST ${pathname}`, body.text);
        await recordRead(answer.status, true);
        return new Response(answer.body, {
          status: answer.status,
          headers: { ...answer.headers, ...keyed },
        });
      }
      await recordRead(200, true);
      return Response.json(
        // The route answers "" for a text Go's strings.TrimSpace empties.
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
      // The body is read before the call is decided, since a round trip's decides it.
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
        // No answer: the run stops, and its stop of this server closes the connection.
        return new Promise<Response>(() => {});
      }
    },
  });
}

/** What `error`, a fault of the stand-in's, says: its message, else its name. */
function faultOf(error: unknown): string {
  return error instanceof Error ? error.message || error.name : String(error) || "an empty throw";
}
