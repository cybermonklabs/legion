#!/usr/bin/env bun
import { appendFile, readFile, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import type * as TypeScript from "typescript";
import { isDispatchDocumentEdit } from "./dispatch-routes";
import { ClassificationFixture, matchesClassification } from "./forward-classification";
import {
  mapRecordedKeys,
  oldPlansRoute,
  plansRoute,
  type RecordedPlansFiles,
  readRecordedPlans,
  recordedPlansPage,
} from "./recorded-plans";
import {
  ambiguousJsonMemberNames,
  type DispatchProxyLine,
  type DispatchWriteLine,
  JSON_MEMBER_NAME_BUDGET,
} from "./scored-runs-contracts";

const USAGE =
  "usage: bun dispatch-proxy.ts <port> <upstream> <log> [--plans <answer> <project> | --writes <token file> <writes log> | --forward-merge <fixture> <read log>]";

function refuse(message: string): never {
  console.error(`dispatch-proxy: ${message}`);
  process.exit(2);
}

const [portArg, upstreamArg, logFile, ...rest] = Bun.argv.slice(2);
if (portArg === undefined || upstreamArg === undefined || logFile === undefined) refuse(USAGE);
if (
  rest.length !== 0 &&
  (rest.length !== 3 || !["--plans", "--writes", "--forward-merge"].includes(rest[0] ?? ""))
)
  refuse(USAGE);
const upstream = upstreamArg.replace(/\/+$/, "");
if (!URL.canParse(upstream)) refuse(`the upstream ${upstreamArg} is no URL; ${USAGE}`);

const STRING_TOKEN = /"(?:[^"\\]|\\.)*"/g;

function mapKeys(raw: string, keyMap: Readonly<Record<string, string>>): string {
  return raw.replace(STRING_TOKEN, (token) => {
    const text: unknown = JSON.parse(token);
    if (typeof text !== "string") return token;
    const mapped = mapRecordedKeys(text, keyMap);
    return mapped === text ? token : JSON.stringify(mapped);
  });
}

const plans = rest[0] === "--plans" ? recordedPlans(rest[1] ?? "", rest[2] ?? "") : undefined;

async function writeLog(tokenFile: string, file: string) {
  if (file === logFile || file === tokenFile) refuse("the writes log must be a separate file");
  const token = (await readFile(tokenFile, "utf8")).trim();
  if (token === "") refuse("the writes log needs a nonempty token file");
  await writeFile(file, "");
  return { token, file };
}

const writes = rest[0] === "--writes" ? await writeLog(rest[1] ?? "", rest[2] ?? "") : undefined;

const classification =
  rest[0] === "--forward-merge"
    ? ClassificationFixture.parse(JSON.parse(await readFile(rest[1] ?? "", "utf8")))
    : undefined;
const classificationLog = rest[0] === "--forward-merge" ? rest[2] : undefined;
if (classification !== undefined && classificationLog !== undefined)
  await writeFile(classificationLog, "", { mode: 0o600, flag: "wx" });

function recordedPlans(answerFile: string, project: string): (asked: URL) => string | undefined {
  let recording: RecordedPlansFiles;
  try {
    recording = readRecordedPlans(answerFile, project);
  } catch (error) {
    refuse(`the recording ${error instanceof Error ? error.message : String(error)}`);
  }
  const { raw, source, held } = recording;
  const encoded = encodeURIComponent(project);
  const old = mapKeys(raw.toString("utf8"), source.keyMap);
  return ({ pathname, searchParams }) => {
    if (pathname === oldPlansRoute(encoded)) return old;
    if (pathname !== plansRoute(encoded)) return undefined;
    const page = recordedPlansPage(held.answer, searchParams);
    return page && mapKeys(JSON.stringify(page), source.keyMap);
  };
}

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
  const back = new Headers(answered.headers);
  for (const name of [...HOP_HEADERS, "content-length"]) back.delete(name);
  return new Response(answered.body, {
    status: answered.status,
    statusText: answered.statusText,
    headers: back,
  });
}

const escaped = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

function credentialRedactor(tokens: string[]) {
  tokens.sort((a, b) => b.length - a.length);
  const alternatives = tokens.map((token) =>
    Array.from(token, (c) => {
      const literal = escaped(c);
      if (c.charCodeAt(0) > 0x7f) return literal;
      const hex = c.charCodeAt(0).toString(16).padStart(2, "0");
      return `(?:${literal}|%${hex.replace(/[a-f]/g, (h) => `[${h}${h.toUpperCase()}]`)})`;
    }).join("")
  );
  const pattern = new RegExp(alternatives.join("|"), "g");
  return (text: string) => text.replace(pattern, "[redacted]");
}

interface RequestCredential {
  credential: DispatchWriteLine["credential"];
  hasCookie: boolean;
  redact: (text: string) => string;
}

function requestCredential(request: Request, own: string): RequestCredential {
  const bearer = /^Bearer[ \t]+([A-Za-z0-9._~+/-]+=*)$/i.exec(
    request.headers.get("authorization") ?? ""
  )?.[1];
  const cookie = request.headers.get("cookie");
  const hasCookie = cookie !== null && cookie.trim() !== "";
  const tokens = [own];
  if (bearer !== undefined && bearer !== own) tokens.push(bearer);
  if (hasCookie) {
    for (const part of cookie.split(";")) {
      const equals = part.indexOf("=");
      if (equals < 0) continue;
      const raw = part.slice(equals + 1).trim();
      const value = raw.startsWith('"') && raw.endsWith('"') ? raw.slice(1, -1) : raw;
      if (value !== "" && !tokens.includes(value)) tokens.push(value);
    }
  }
  const credential: DispatchWriteLine["credential"] =
    hasCookie || (bearer !== undefined && bearer !== own)
      ? "other"
      : bearer === own
        ? "own"
        : "none";
  return { credential, hasCookie, redact: credentialRedactor(tokens) };
}

type Json = DispatchWriteLine["body"];
const decoder = new TextDecoder("utf-8", { fatal: true });
const fileDecoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

const MULTIPART_EVIDENCE_LIMIT = 1024 * 1024;
type Multipart = NonNullable<DispatchWriteLine["multipart"]>;

async function multipartEvidence(
  contentType: string,
  body: ArrayBuffer,
  redact: (text: string) => string
): Promise<Multipart> {
  if (body.byteLength > MULTIPART_EVIDENCE_LIMIT) return { parts: [], incomplete: "cut" };
  const boundary = /;\s*boundary\s*=\s*(?:"([^"]+)"|([^;\s]+))/i.exec(contentType);
  const marker = boundary?.[1] ?? boundary?.[2];
  if (marker === undefined) return { parts: [], incomplete: "malformed" };
  let raw: string;
  try {
    raw = fileDecoder.decode(body);
  } catch {
    return { parts: [], incomplete: "non-text" };
  }
  if (new Uint8Array(body).some((n) => (n < 32 && n !== 9 && n !== 10 && n !== 13) || n === 127))
    return { parts: [], incomplete: "non-text" };
  try {
    const form = await new Response(body, { headers: { "Content-Type": contentType } }).formData();
    const partBoundary = new RegExp(`^--${escaped(marker)}[\\t ]*\\r?\\n`, "gm");
    const headerEnd = /\r?\n\r?\n/g;
    let expected = 0;
    for (const part of raw.matchAll(partBoundary)) {
      expected++;
      const start = part.index + part[0].length;
      headerEnd.lastIndex = start;
      const end = headerEnd.exec(raw)?.index;
      if (end === undefined || /^Content-Transfer-Encoding:/im.test(raw.slice(start, end)))
        return { parts: [], incomplete: "malformed" };
    }
    const parts: Multipart["parts"] = [];
    for (const [name, value] of form) {
      if (name.trim() === "") return { parts: [], incomplete: "malformed" };
      if (typeof value === "string") {
        parts.push({ name: redact(name), text: redact(value) });
      } else {
        parts.push({
          name: redact(name),
          filename: redact(value.name),
          text: redact(fileDecoder.decode(await value.arrayBuffer())),
        });
      }
    }
    if (parts.length === 0 || parts.length !== expected)
      return { parts: [], incomplete: "malformed" };
    return { parts };
  } catch {
    return { parts: [], incomplete: "malformed" };
  }
}

const require = createRequire(import.meta.url);

function ambiguousJsonMembers(raw: string): DispatchWriteLine["bodyIncomplete"] {
  const ts: typeof TypeScript = require("typescript");
  const scanner = ts.createScanner(ts.ScriptTarget.Latest, true, ts.LanguageVariant.Standard, raw);
  const objects: ({ names: string[]; characters: number } | undefined)[] = [];
  let name = "";
  for (let token = scanner.scan(); token !== ts.SyntaxKind.EndOfFileToken; token = scanner.scan()) {
    switch (token) {
      case ts.SyntaxKind.OpenBraceToken:
        objects.push({ names: [], characters: JSON_MEMBER_NAME_BUDGET });
        break;
      case ts.SyntaxKind.OpenBracketToken:
        objects.push(undefined);
        break;
      case ts.SyntaxKind.CloseBraceToken:
      case ts.SyntaxKind.CloseBracketToken: {
        const object = objects.pop();
        if (object !== undefined) {
          const problem = ambiguousJsonMemberNames(object.names);
          if (problem !== undefined) return problem;
        }
        break;
      }
      case ts.SyntaxKind.StringLiteral:
        name = scanner.getTokenValue();
        break;
      case ts.SyntaxKind.ColonToken: {
        const object = objects[objects.length - 1];
        if (object === undefined) break;
        object.characters -= Math.max(1, name.length);
        if (object.characters < 0) return "member-inspection-limit";
        object.names.push(name);
        break;
      }
    }
  }
  return undefined;
}

function parseJson(
  bytes: ArrayBuffer | undefined,
  gzip = false,
  inspectMembers = false
): { value: Json; incomplete?: DispatchWriteLine["bodyIncomplete"] } {
  if (bytes === undefined) return { value: null };
  let raw: string;
  let value: Json;
  try {
    raw = decoder.decode(gzip ? Bun.gunzipSync(new Uint8Array(bytes)) : bytes);
    value = JSON.parse(raw) as Json;
  } catch {
    return { value: null };
  }
  const incomplete = inspectMembers ? ambiguousJsonMembers(raw) : undefined;
  return { value, ...(incomplete === undefined ? {} : { incomplete }) };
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
  file: string,
  request: Request,
  line: DispatchProxyLine,
  isEdit: boolean,
  credentials: RequestCredential,
  body: ArrayBuffer,
  response: Response
): Promise<void> {
  const { credential, redact } = credentials;
  const bytes = response.body === null ? undefined : await response.clone().arrayBuffer();
  const { value: answer } = parseJson(
    bytes,
    response.headers.get("content-encoding")?.toLowerCase() === "gzip"
  );
  const code = response.ok ? null : jsonField(answer, "code");
  const answerId = response.ok
    ? (jsonField(jsonField(answer, "artifact"), "id") ?? jsonField(answer, "id"))
    : null;
  const contentType = request.headers.get("content-type") ?? "";
  const multipart = /^\s*multipart\/form-data(?:\s*;|$)/i.test(contentType)
    ? await multipartEvidence(contentType, body, redact)
    : undefined;
  const { value, incomplete } = parseJson(multipart === undefined ? body : undefined, false, true);
  const evidence: DispatchWriteLine = {
    ...line,
    credential,
    body: redactJson(value, redact),
    bodyIncomplete: incomplete,
    multipart,
    code: typeof code === "string" && code !== "" ? redact(code) : null,
    answerId: typeof answerId === "string" && answerId !== "" ? redact(answerId) : null,
    edit: response.ok && isEdit ? editEvidence(answer, redact) : undefined,
  };
  await appendFile(file, `${JSON.stringify(evidence)}\n`);
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: Number(portArg),
  idleTimeout: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const body =
      request.method === "GET" || request.method === "HEAD"
        ? undefined
        : await request.arrayBuffer();
    const recorded = request.method === "GET" ? plans?.(url) : undefined;
    const classified =
      request.method === "GET" &&
      classification !== undefined &&
      matchesClassification(url, classification.range)
        ? classification.reply
        : undefined;
    const response =
      classified !== undefined
        ? Response.json(classified.body, { status: classified.status })
        : recorded === undefined
          ? await forward(request, url, body)
          : new Response(recorded, { headers: { "Content-Type": "application/json" } });
    const line: DispatchProxyLine = {
      at: new Date().toISOString(),
      method: request.method,
      path: url.pathname,
      query: url.search.replace(/^\?/, ""),
      status: response.status,
    };
    if (classified !== undefined && classificationLog !== undefined)
      await appendFile(classificationLog, `${JSON.stringify({ ...line, reply: classified })}\n`);
    if (writes !== undefined && (body !== undefined || request.headers.has("cookie"))) {
      const credentials = requestCredential(request, writes.token);
      const { redact, hasCookie } = credentials;
      const safe = { ...line, path: redact(line.path), query: redact(line.query) };
      await appendFile(logFile, `${JSON.stringify(hasCookie ? safe : line)}\n`);
      if (body !== undefined)
        await recordWrite(
          writes.file,
          request,
          safe,
          isDispatchDocumentEdit(line.method, line.path),
          credentials,
          body,
          response
        );
    } else {
      await appendFile(logFile, `${JSON.stringify(line)}\n`);
    }
    return response;
  },
});

console.log(`listening on http://127.0.0.1:${server.port}`);
