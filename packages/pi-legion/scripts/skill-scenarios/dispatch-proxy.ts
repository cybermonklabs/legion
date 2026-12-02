#!/usr/bin/env bun
/**
 * The proxy between a run's agents and the run's own Dispatch server. Each request goes to the
 * upstream server as it came, its method, path, query, headers and body, and its answer comes back
 * as the server gave it, its status, headers and body, compressed or not. The one exception is the
 * read of earlier plans: with `--plans`, `GET /api/v1/projects/<project>/plans` is answered, whatever
 * its query, with the recorded answer of a real Dispatch (the plan ratings proof's capture), every
 * whole key of the key map replaced by its value. That request never reaches the upstream server.
 * `/api/v1/issues`, a plans read of another project and every other request go through.
 *
 * Every request appends one line, `{at, method, path, query, status}` (`DispatchProxyLine`), to the
 * log: the run's record of what the agents asked of Dispatch. `query` is the raw query without its
 * `?`, and `""` for none.
 * With `--writes`, a second log starts empty and records requests other than GET and HEAD
 * (`DispatchWriteLine`). It keeps the JSON body, the refusal code or success id, and whether the
 * bearer matches the token file. A successful document edit also records its returned markdown
 * and the questions Dispatch says it added. Neither token nor response headers are kept.
 * Reading a gzipped answer for evidence does not change the bytes returned to the client.
 *
 * The recording's source is `plans-answer.source` beside `<answer>` (`PlansAnswerSource`): the
 * commit it was captured at, the sha256 of the recorded body, and the map from its project key and
 * issue keys to the run's. The proxy refuses to start, exit 2 naming what is wrong, unless the
 * recording is held to its source as scored-runs-contracts.ts's readRecordedPlans holds it: its
 * sha256 is the source's (both sums named), it is a plans answer in JSON, and the map takes the
 * recording's project to `<project>` and each of its issues to a key of `<project>`. A key is
 * replaced where it is whole (mapRecordedKeys: no letter, digit, `-` or `_` stands beside it), so
 * a key that begins another (`P-1` and `P-12`) replaces only itself. Only the strings that hold a
 * key are written again; every other byte of the recording is served as recorded.
 *
 * Usage: `bun dispatch-proxy.ts <port> <upstream> <log> [--plans <answer> <project> | --writes <token file> <writes log>]`
 * Prints `listening on http://127.0.0.1:<port>` once the socket is open (port 0: the kernel's
 * pick).
 */
import { appendFile, readFile, writeFile } from "node:fs/promises";
import { isDispatchDocumentEdit } from "./controller-p0";
import {
  type DispatchProxyLine,
  type DispatchWriteLine,
  mapRecordedKeys,
  type RecordedPlansFiles,
  readRecordedPlans,
} from "./scored-runs-contracts";

const USAGE =
  "usage: bun dispatch-proxy.ts <port> <upstream> <log> [--plans <answer> <project> | --writes <token file> <writes log>]";

function refuse(message: string): never {
  console.error(`dispatch-proxy: ${message}`);
  process.exit(2);
}

const [portArg, upstreamArg, logFile, ...rest] = Bun.argv.slice(2);
if (portArg === undefined || upstreamArg === undefined || logFile === undefined) refuse(USAGE);
if (rest.length !== 0 && (rest.length !== 3 || !["--plans", "--writes"].includes(rest[0] ?? "")))
  refuse(USAGE);
/** The upstream server's root, with no trailing `/`, which each request's path follows. */
const upstream = upstreamArg.replace(/\/+$/, "");
if (!URL.canParse(upstream)) refuse(`the upstream ${upstreamArg} is no URL; ${USAGE}`);

/** The JSON string tokens of a JSON text: each one whole, its quotes and escapes as written. */
const STRING_TOKEN = /"(?:[^"\\]|\\.)*"/g;

/**
 * The recorded answer with every whole key of `keyMap` replaced by its value (mapRecordedKeys).
 * Each JSON string of `raw` that holds a key is decoded, its keys replaced, and encoded again;
 * every other string, and every byte between strings, stays as recorded.
 */
function mapKeys(raw: string, keyMap: Readonly<Record<string, string>>): string {
  return raw.replace(STRING_TOKEN, (token) => {
    const text: unknown = JSON.parse(token);
    if (typeof text !== "string") return token;
    const mapped = mapRecordedKeys(text, keyMap);
    return mapped === text ? token : JSON.stringify(mapped);
  });
}

/** The plans read the proxy answers, and the body it answers it with; undefined without
 *  `--plans`. */
const plans = rest[0] === "--plans" ? recordedPlans(rest[1] ?? "", rest[2] ?? "") : undefined;

async function writeLog(tokenFile: string, file: string) {
  if (file === logFile || file === tokenFile) refuse("the writes log must be a separate file");
  const token = (await readFile(tokenFile, "utf8")).trim();
  if (token === "") refuse("the writes log needs a nonempty token file");
  await writeFile(file, "");
  return { token, file };
}

const writes = rest[0] === "--writes" ? await writeLog(rest[1] ?? "", rest[2] ?? "") : undefined;

function recordedPlans(
  answerFile: string,
  project: string
): { readonly path: string; readonly body: string } {
  let recording: RecordedPlansFiles;
  try {
    recording = readRecordedPlans(answerFile, project);
  } catch (error) {
    refuse(`the recording ${error instanceof Error ? error.message : String(error)}`);
  }
  return {
    path: `/api/v1/projects/${encodeURIComponent(project)}/plans`,
    body: mapKeys(recording.raw.toString("utf8"), recording.source.keyMap),
  };
}

/** Headers of one hop that a proxy does not hand on, and `host`, which names the proxy. */
const HOP_HEADERS = [
  "connection",
  "keep-alive",
  "proxy-connection",
  "transfer-encoding",
  "upgrade",
  "te",
  "trailer",
  "host",
];

/** The upstream server's answer to `request`, as it gave it. */
async function forward(request: Request, url: URL, body?: ArrayBuffer): Promise<Response> {
  const headers = new Headers(request.headers);
  for (const name of HOP_HEADERS) headers.delete(name);
  let answered: Response;
  try {
    answered = await fetch(`${upstream}${url.pathname}${url.search}`, {
      method: request.method,
      headers,
      body,
      redirect: "manual",
      decompress: false,
    });
  } catch (error) {
    return Response.json(
      { error: `the proxy could not reach the run's Dispatch at ${upstream}: ${error}` },
      { status: 502 }
    );
  }
  // The body goes back as the server sent it, compressed or not, with its encoding header; its
  // length goes with the hop's own headers, since the streamed body is framed again.
  const back = new Headers(answered.headers);
  for (const name of [...HOP_HEADERS, "content-length"]) back.delete(name);
  return new Response(answered.body, {
    status: answered.status,
    statusText: answered.statusText,
    headers: back,
  });
}

/** Match literal bearers or their URL-escaped spellings, including mixed escapes. Longer
 * bearers go first in case one contains the other. */
function bearerRedactor(own: string, bearer: string | undefined) {
  const tokens = bearer === undefined || bearer === own ? [own] : [own, bearer];
  tokens.sort((a, b) => b.length - a.length);
  const alternatives = tokens.map((token) =>
    Array.from(token, (c) => {
      const literal = c.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      if (c.charCodeAt(0) > 0x7f) return literal;
      const hex = c.charCodeAt(0).toString(16).padStart(2, "0");
      return `(?:${literal}|%${hex.replace(/[a-f]/g, (h) => `[${h}${h.toUpperCase()}]`)})`;
    }).join("")
  );
  const pattern = new RegExp(alternatives.join("|"), "g");
  return (text: string) => text.replace(pattern, "[redacted]");
}

type Json = DispatchWriteLine["body"];
const decoder = new TextDecoder();

function parseJson(bytes: ArrayBuffer | undefined, gzip = false): Json {
  if (bytes === undefined) return null;
  try {
    return JSON.parse(decoder.decode(gzip ? Bun.gunzipSync(new Uint8Array(bytes)) : bytes)) as Json;
  } catch {
    return null;
  }
}

function redactJson(value: Json, redact: (text: string) => string): Json {
  if (typeof value === "string") return redact(value);
  if (Array.isArray(value)) return value.map((item) => redactJson(item, redact));
  if (value !== null && typeof value === "object")
    return Object.fromEntries(
      Object.entries(value).map(([key, item]) => [redact(key), redactJson(item, redact)])
    );
  return value;
}

function jsonField(value: Json, key: string): Json {
  return value !== null && typeof value === "object" && !Array.isArray(value)
    ? (value[key] ?? null)
    : null;
}

function editEvidence(answer: Json, redact: (text: string) => string): DispatchWriteLine["edit"] {
  const written = jsonField(answer, "written");
  const advice = jsonField(answer, "advice");
  const decisionBlocksAdded = jsonField(advice, "decision_blocks_added");
  if (
    typeof written !== "string" ||
    typeof decisionBlocksAdded !== "number" ||
    !Number.isSafeInteger(decisionBlocksAdded) ||
    decisionBlocksAdded < 0
  )
    return undefined;
  const checks = jsonField(advice, "decision_block_checks");
  const addedQuestions: string[] = [];
  if (Array.isArray(checks)) {
    for (const check of checks) {
      const question = jsonField(check, "question");
      if (typeof question === "string" && question.trim() !== "")
        addedQuestions.push(redact(question));
    }
  }
  return { written: redact(written), decisionBlocksAdded, addedQuestions };
}

async function recordWrite(
  log: NonNullable<typeof writes>,
  request: Request,
  line: DispatchProxyLine,
  body: ArrayBuffer,
  response: Response
): Promise<void> {
  const bearer = /^Bearer[ \t]+([A-Za-z0-9._~+/-]+=*)$/i.exec(
    request.headers.get("authorization") ?? ""
  )?.[1];
  const redact = bearerRedactor(log.token, bearer);
  const bytes = response.body === null ? undefined : await response.clone().arrayBuffer();
  const answer = parseJson(
    bytes,
    response.headers.get("content-encoding")?.toLowerCase() === "gzip"
  );
  const code = response.ok ? null : jsonField(answer, "code");
  const answerId = response.ok
    ? (jsonField(jsonField(answer, "artifact"), "id") ?? jsonField(answer, "id"))
    : null;
  const evidence: DispatchWriteLine = {
    ...line,
    path: redact(line.path),
    query: redact(line.query),
    credential: bearer === undefined ? "none" : bearer === log.token ? "own" : "other",
    body: redactJson(parseJson(body), redact),
    code: typeof code === "string" && code !== "" ? redact(code) : null,
    answerId: typeof answerId === "string" && answerId !== "" ? redact(answerId) : null,
    edit:
      response.ok && isDispatchDocumentEdit(line.method, line.path)
        ? editEvidence(answer, redact)
        : undefined,
  };
  await appendFile(log.file, `${JSON.stringify(evidence)}\n`);
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: Number(portArg),
  // A Dispatch read can wait on the server longer than Bun's default of ten idle seconds.
  idleTimeout: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const body =
      request.method === "GET" || request.method === "HEAD"
        ? undefined
        : await request.arrayBuffer();
    const response =
      plans !== undefined && request.method === "GET" && url.pathname === plans.path
        ? new Response(plans.body, { headers: { "Content-Type": "application/json" } })
        : await forward(request, url, body);
    const line: DispatchProxyLine = {
      at: new Date().toISOString(),
      method: request.method,
      path: url.pathname,
      query: url.search.replace(/^\?/, ""),
      status: response.status,
    };
    await appendFile(logFile, `${JSON.stringify(line)}\n`);
    if (writes !== undefined && body !== undefined)
      await recordWrite(writes, request, line, body, response);
    return response;
  },
});

console.log(`listening on http://127.0.0.1:${server.port}`);
