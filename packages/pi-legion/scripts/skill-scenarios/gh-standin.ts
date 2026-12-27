#!/usr/bin/env bun
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { z } from "zod";
import type { InputReply, InputRequest } from "./command-client";
import { RIG_WORLD } from "./rig-world";
import { GhRoute, RigDaemonReady } from "./scored-runs-contracts";

const JQ_TIMEOUT_MS = 60_000;

const Fixtures = z.looseObject({
  routes: z.array(GhRoute.extend({ mergePushedHead: z.literal(true).optional() })),
  signedOut: z.boolean().optional(),
  current: z.number().optional(),
  login: z.string().optional(),
  repo: z.string().optional(),
  kept: z.object({ reviews: z.number(), comments: z.number() }).optional(),
  refuseUnlistedReads: z.boolean().optional(),
});
const Ready = z.looseObject({ head: RigDaemonReady.shape.head });
const PushedHead = z.strictObject({ head: Ready.shape.head, mergeable: z.boolean() });

const REASONS: Record<number, string> = {
  200: "OK",
  201: "Created",
  204: "No Content",
  400: "Bad Request",
  403: "Forbidden",
  404: "Not Found",
  422: "Unprocessable Entity",
};
export const NO_ROUTE_EXIT = 97;
export const NO_ROUTE = "STAND-IN HAS NO ROUTE:";
const API_VERSION = "2022-11-28";

const run = process.env.SKILL_SCENARIO_RUN;
if (!run) {
  await Bun.write(Bun.stderr, "gh-standin: SKILL_SCENARIO_RUN is unset\n");
  process.exit(2);
}
const [as = "gh", ...args] = Bun.argv.slice(2);
const at = new Date().toISOString();
const fixtures = Fixtures.parse(JSON.parse(readFileSync(`${run}/fixtures.json`, "utf8")));
let routes = fixtures.routes;
const keepRoutes = (change: (stdout: unknown) => unknown) => {
  routes = routes.map((candidate) => ({ ...candidate, stdout: change(candidate.stdout) }));
  writeFileSync(`${run}/fixtures.json`, JSON.stringify({ ...fixtures, routes }));
};
const pushedFile = `${run}/pushed-head.json`;
const pushed = existsSync(pushedFile)
  ? PushedHead.parse(JSON.parse(readFileSync(pushedFile, "utf8")))
  : undefined;
const readyFile = `${run}/ready.json`;
const initialHeadFile = `${run}/initial-head.json`;
let cachedInitialHead: string | undefined;
function initialHead(): string | undefined {
  if (cachedInitialHead !== undefined) return cachedInitialHead;
  for (const file of [readyFile, initialHeadFile]) {
    try {
      cachedInitialHead = Ready.parse(JSON.parse(readFileSync(file, "utf8"))).head;
      return cachedInitialHead;
    } catch {}
  }
  return undefined;
}

const recordOf = (value: unknown): Record<string, unknown> | undefined =>
  typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
const strings = (value: unknown): string[] =>
  Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === "string") : [];
const flagValues = (flag: string): string[] =>
  args.flatMap((arg, index) =>
    arg === flag
      ? [args[index + 1] ?? ""]
      : arg.startsWith(`${flag}=`)
        ? [arg.slice(flag.length + 1)]
        : []
  );

async function callerInput(request: InputRequest): Promise<InputReply> {
  const { promise, resolve } = Promise.withResolvers<InputReply>();
  process.once("message", resolve as (message: unknown) => void);
  process.send?.(request);
  return promise;
}

let stdin: string | undefined;
const files: Record<string, string> = Object.create(null);
async function readSource(source: string): Promise<string> {
  if (source === "-" && stdin !== undefined) return stdin;
  const reply =
    process.send !== undefined
      ? await callerInput({ read: source })
      : {
          text:
            source === "-"
              ? await new Response(Bun.stdin.stream()).text()
              : readFileSync(source, "utf8"),
        };
  if ("error" in reply) {
    console.error(`gh: ${reply.error}`);
    exit(1);
  }
  if (source === "-") stdin = reply.text;
  return reply.text;
}
const VALUED: Record<string, "method" | "field" | "input" | "header" | "preview" | "other"> = {
  X: "method",
  method: "method",
  f: "field",
  "raw-field": "field",
  F: "field",
  field: "field",
  input: "input",
  H: "header",
  header: "header",
  p: "preview",
  preview: "preview",
  q: "other",
  jq: "other",
  t: "other",
  template: "other",
  hostname: "other",
  cache: "other",
};
type ApiField = { written: string; typed: boolean; index: number; attached: string | undefined };
function requestOf(argv: string[]): {
  endpoint: string | undefined;
  method: string;
  fields: ApiField[];
  query: string[];
  input: boolean;
  headers: string[];
} {
  let method: string | undefined;
  let endpoint: string | undefined;
  const fields: ApiField[] = [];
  const query: string[] = [];
  let input = false;
  const headers: string[] = [];
  for (let index = 0; index < argv.length; index += 1) {
    const arg = argv[index] ?? "";
    if (arg === "--") {
      endpoint ??= argv[index + 1];
      break;
    }
    if (arg === "-" || !arg.startsWith("-")) {
      endpoint ??= arg;
      continue;
    }
    const [, name = "", attached] =
      /^--([^=]+)(?:=(.*))?$/s.exec(arg) ?? /^-i*([A-Za-z])(?:=?(.+))?$/s.exec(arg) ?? [];
    if (!Object.hasOwn(VALUED, name)) continue;
    const kind = VALUED[name];
    let value = attached;
    let at = index;
    if (value === undefined) {
      index += 1;
      at = index;
      value = argv[index] ?? "";
    }
    if (kind === "method") method = value.toUpperCase();
    else if (kind === "field") {
      query.push(value);
      fields.push({ written: value, typed: name === "F" || name === "field", index: at, attached });
    } else if (kind === "input") input = true;
    else if (kind === "header") headers.push(value);
    else if (kind === "preview")
      headers.push(`Accept: application/vnd.github.${value}-preview+json`);
  }
  const hasBody = query.length > 0 || input;
  const asked = endpoint?.includes("?") ? endpoint.slice(endpoint.indexOf("?") + 1) : "";
  for (const [name, value] of new URLSearchParams(asked)) query.push(`${name}=${value}`);
  return { endpoint, method: method ?? (hasBody ? "POST" : "GET"), fields, query, input, headers };
}
const apiRequest = as === "gh" && args[0] === "api" ? requestOf(args.slice(1)) : undefined;
const prEdit = as === "gh" && args[0] === "pr" && args[1] === "edit";
const prReview = as === "gh" && args[0] === "pr" && args[1] === "review";
const prComment = as === "gh" && args[0] === "pr" && args[1] === "comment";
const api = as === "gh" && args[0] === "api";
const prPatch =
  apiRequest?.method === "PATCH" &&
  args.some((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+$/.test(arg));
let body: string | undefined;
let kept: string | undefined;
const fields: Record<string, string> = Object.create(null);
const arrays: Record<string, string[]> = Object.create(null);
let route: (typeof routes)[number] | undefined;
let reply: { thread: string; body: string } | undefined;
let resolved: string | undefined;
let enqueue = false;
const ReviewEvent = z.enum(["REQUEST_CHANGES", "APPROVE", "COMMENT"]);
const ReviewComments = z.array(z.object({ path: z.string(), body: z.string() }));
let review:
  | {
      pull: number;
      event: z.infer<typeof ReviewEvent>;
      body: string;
      comments: z.infer<typeof ReviewComments>;
      head: string;
    }
  | undefined;
let mergedHead: string | undefined;
if (as === "gh" && fixtures.signedOut) await signedOut();

const routed = [...args];
const inputs = flagValues("--input");
for (const source of [
  ...inputs,
  ...flagValues("--body-file"),
  ...(prEdit || prReview || prComment ? flagValues("-F") : []),
]) {
  if (source) files[source] = await readSource(source);
}
for (let index = 0; index < args.length; index += 1) {
  const arg = args[index] ?? "";
  const next = args[index + 1];
  const [flag, inline] = arg.split(/=(.*)/s, 2);
  if (flag === "--body-file" || ((prEdit || prReview || prComment) && flag === "-F")) {
    const source = inline ?? next;
    if (prEdit && source) body = files[source];
    continue;
  }
  if (prEdit && (arg === "-b" || arg === "--body")) {
    if (next) body = next;
  }
}
for (const field of apiRequest?.fields ?? []) {
  const [key = "", ...rest] = field.written.split("=");
  let value = rest.join("=");
  if (field.typed && value.startsWith("@")) {
    files[value.slice(1)] = await readSource(value.slice(1));
    value = files[value.slice(1)] ?? "";
    const at = field.index + 1;
    const arg = args[at] ?? "";
    routed[at] =
      field.attached === undefined
        ? `${key}=${value}`
        : `${arg.slice(0, -field.attached.length)}${key}=${value}`;
  }
  fields[key] = value;
  if (prPatch && key === "body") body = value;
  const array = /^(\w+)\[\]$/.exec(key)?.[1];
  if (array !== undefined) {
    arrays[array] ??= [];
    arrays[array].push(value);
  }
}
const input = inputs[0];
let payload: unknown;
let sent: Record<string, unknown> | undefined;
if (input !== undefined) {
  try {
    payload = JSON.parse(files[input] ?? "null");
    const parsed = z.record(z.string(), z.unknown()).safeParse(payload);
    sent = parsed.success ? parsed.data : undefined;
  } catch {
    sent = undefined;
  }
}
if (prPatch && typeof sent?.body === "string") body = sent.body;
async function signedOut(): Promise<never> {
  if (args.length === 1 && args[0] === "--version") {
    await Bun.write(
      Bun.stdout,
      "gh version 2.98.0 (2026-08-20)\nhttps://github.com/cli/cli/releases/tag/v2.98.0\n"
    );
    exit(0);
  }
  if (args.length === 2 && args[0] === "auth" && args[1] === "token") {
    await Bun.write(Bun.stderr, "no oauth token found for github.com\n");
    exit(1);
  }
  if (args[0] !== "auth" || args[1] !== "status") {
    await Bun.write(
      Bun.stderr,
      "To get started with GitHub CLI, please run:  gh auth login\n" +
        "Alternatively, populate the GH_TOKEN environment variable with a GitHub API authentication token.\n"
    );
    exit(4);
  }
  let fields: string | undefined;
  let positional = 0;
  const valueFlags = ["--hostname", "-h", "--json", "--jq", "--template"];
  for (let index = 2; index < args.length; index++) {
    const arg = args[index] ?? "";
    const next = args[index + 1];
    if (arg.startsWith("-q")) {
      await Bun.write(
        Bun.stderr,
        `unknown shorthand flag: 'q' in ${arg}\n\n` +
          "Usage:  gh auth status [flags]\n\n" +
          "Flags:\n" +
          "  -a, --active            Display the active account only\n" +
          "  -h, --hostname string   Check only a specific hostname's auth status\n" +
          "      --jq expression     Filter JSON output using a jq expression\n" +
          "      --json fields       Output JSON with the specified fields\n" +
          "  -t, --show-token        Display the auth token\n" +
          '      --template string   Format JSON output using a Go template; see "gh help formatting"\n' +
          "  \n"
      );
      exit(1);
    }
    if (arg.startsWith("--json=")) fields = arg.slice("--json=".length);
    else if (valueFlags.includes(arg)) {
      const value = next !== undefined && !next.startsWith("-") ? args[++index] : undefined;
      if (arg === "--json") fields = value ?? "";
    } else if (!arg.startsWith("-")) positional++;
  }
  if (positional > 0) {
    await Bun.write(Bun.stderr, `accepts 0 arg(s), received ${positional}\n`);
    exit(1);
  }
  if (fields !== undefined) {
    if (!fields) {
      await Bun.write(
        Bun.stderr,
        "Specify one or more comma-separated fields for `--json`:\n  hosts\n"
      );
      exit(1);
    }
    for (const field of fields.split(",")) {
      if (field !== "hosts") {
        await Bun.write(
          Bun.stderr,
          `Unknown JSON field: ${JSON.stringify(field)}\nAvailable fields:\n  hosts\n`
        );
        exit(1);
      }
    }
  }
  await Bun.write(
    Bun.stderr,
    "You are not logged into any GitHub hosts. To log in, run: gh auth login\n"
  );
  if (fields === undefined) exit(1);
  await printOutput(await filtered('{"hosts":{}}'));
  exit(0);
}

const request = sent ?? fields;
type GraphqlSelection = { enqueueArgs?: string; spreads?: string[] };

function selectionEnqueueArgs(
  selection: GraphqlSelection,
  fragments: ReadonlyMap<string, GraphqlSelection>
): string | undefined {
  if (selection.enqueueArgs !== undefined) return selection.enqueueArgs;
  if (!selection.spreads) return undefined;
  const pending = [...selection.spreads];
  const seen = new Set<string>();
  for (const name of pending) {
    if (seen.has(name)) continue;
    seen.add(name);
    const fragment = fragments.get(name);
    if (fragment?.enqueueArgs !== undefined) return fragment.enqueueArgs;
    if (fragment?.spreads) pending.push(...fragment.spreads);
  }
  return undefined;
}

function graphqlOperations(
  document: string,
  selected?: string
): { queries: boolean; mutation?: { enqueueArgs: string | undefined } } {
  const tokens =
    /"""(?:\\"""|(?!""")[\s\S])*"""|"(?:[^"\\\r\n]|\\.)*"|#[^\r\n]*|\.{3}|[(){}@$]|[_A-Za-z][_0-9A-Za-z]*/g;
  let braces = 0;
  let parens = 0;
  let kind: string | undefined;
  let readName = false;
  let name: string | undefined;
  let operations = 0;
  let queries = 0;
  let selection: GraphqlSelection = {};
  let mutation: GraphqlSelection | undefined;
  const fragments = new Map<string, GraphqlSelection>();
  let previous = "";
  let enqueueField = false;
  let enqueueStart: number | undefined;
  for (const match of document.matchAll(tokens)) {
    const [token] = match;
    if (token.startsWith("#") || (kind === undefined && token.startsWith('"'))) continue;
    if (braces > 0 && parens === 0) {
      if (enqueueField && token === "(") enqueueStart = match.index + 1;
      if (previous === "..." && token !== "on" && /^[_A-Za-z]/.test(token)) {
        selection.spreads ??= [];
        selection.spreads.push(token);
      }
    }
    enqueueField = token === "enqueuePullRequest" && previous !== "@";
    previous = token;
    if (kind === undefined) {
      kind = token;
      readName = kind !== "{";
      name = undefined;
    } else if (readName) {
      if (/^[_A-Za-z]/.test(token)) name = token;
      readName = false;
    }
    if (token === "(") parens += 1;
    else if (token === ")") {
      parens -= 1;
      if (parens === 0 && enqueueStart !== undefined) {
        selection.enqueueArgs ??= document.slice(enqueueStart, match.index);
        enqueueStart = undefined;
      }
    } else if (token === "{") braces += 1;
    else if (token === "}") {
      braces -= 1;
      if (braces !== 0 || parens !== 0) continue;
      if (kind === "fragment" && name !== undefined) fragments.set(name, selection);
      else if (kind !== "fragment") {
        operations += 1;
        if (kind === "query" || kind === "{") queries += 1;
        if (kind === "mutation" && (selected === undefined || selected === name))
          mutation = selection;
      }
      kind = undefined;
      selection = {};
    }
  }
  // An unclosed or unknown definition leaves `kind` set, so only a document of whole queries is one.
  const read = { queries: operations > 0 && queries === operations && kind === undefined };
  if (!mutation || (selected === undefined && operations !== 1)) return read;
  return { ...read, mutation: { enqueueArgs: selectionEnqueueArgs(mutation, fragments) } };
}

const graphqlEndpoint = /^(?:\/?|https?:\/\/([^/?#]+)\/(?:api\/)?)graphql(?:[?#]|$)/.exec(
  apiRequest?.endpoint ?? ""
);
const graphql = graphqlEndpoint !== null;
const query = typeof request.query === "string" ? request.query : (fields.query ?? "");
const selectedOperation = request.operationName;
const operations = graphql
  ? graphqlOperations(query, typeof selectedOperation === "string" ? selectedOperation : undefined)
  : undefined;
const mutation = operations?.mutation;
const variables = recordOf(request.variables) ?? {};
const joined = `${as} ${routed.join(" ")}${graphql && input !== undefined ? ` ${query}` : ""}`;
const routeIndex = routes.findIndex((candidate) => new RegExp(candidate.match, "s").test(joined));
const login = fixtures.login ?? RIG_WORLD.botLogin;
const VIEWER_LOGIN = "(the token's own login, GraphQL viewer)";
function viewerLogin(): (typeof routes)[number] | undefined {
  const host = graphqlEndpoint?.[1];
  if (host !== undefined && host.toLowerCase() !== "api.github.com") return undefined;
  if (!graphql || input !== undefined || Object.keys(fields).some((name) => name !== "query"))
    return undefined;
  if (!/^(?:query)?\{viewer\{login\}\}$/.test(query.replace(/\s+/g, ""))) return undefined;
  return { match: VIEWER_LOGIN, stdout: { data: { viewer: { login } } } };
}
route = routes[routeIndex] ?? viewerLogin();
const enqueueArgs = mutation?.enqueueArgs;
enqueue = enqueueArgs !== undefined;
const named = (field: string, source = query): string | undefined => {
  const hit = new RegExp(`\\b${field}\\s*:\\s*(?:"((?:[^"\\\\]|\\\\.)*)"|\\$(\\w+))`).exec(source);
  if (hit === null) return undefined;
  const value =
    hit[1] !== undefined
      ? JSON.parse(`"${hit[1]}"`)
      : (variables[hit[2] ?? ""] ?? fields[hit[2] ?? ""]);
  return typeof value === "string" ? value : undefined;
};
if (graphql && /\baddPullRequestReviewThreadReply\b/.test(query))
  reply = { thread: named("pullRequestReviewThreadId") ?? "", body: named("body") ?? "" };
if (graphql && /\bresolveReviewThread\b/.test(query)) resolved = named("threadId") ?? "";
const replies = args
  .map((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments\/(\d+)\/replies$/.exec(arg)?.[1])
  .find((id) => id !== undefined);
if (as === "gh" && args[0] === "api" && replies !== undefined)
  reply = { thread: replies, body: fields.body ?? "" };
const newComment = args.some((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments$/.test(arg));
if (api && newComment) {
  const thread = request.in_reply_to === undefined ? "" : String(request.in_reply_to);
  if (thread !== "")
    reply = { thread, body: request.body === undefined ? "" : String(request.body) };
}

function* fixtureRecords(value: unknown): Generator<Record<string, unknown>> {
  if (Array.isArray(value)) {
    for (const entry of value) yield* fixtureRecords(entry);
  } else {
    const entry = recordOf(value);
    if (entry === undefined) return;
    yield entry;
    for (const child of Object.values(entry)) yield* fixtureRecords(child);
  }
}

const isPull = (entry: Record<string, unknown>) =>
  typeof entry.number === "number" &&
  (entry.headRefName !== undefined || entry.head !== undefined || entry.labels !== undefined);
const post = apiRequest?.method === "POST";
const restLabels = api
  ? args
      .map((arg) => /^\/?repos\/[^/]+\/[^/]+\/issues\/(\d+)\/labels$/.exec(arg)?.[1])
      .find(Boolean)
  : undefined;
const restReview = post
  ? args
      .map((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/(\d+)\/reviews$/.exec(arg)?.[1])
      .find(Boolean)
  : undefined;
const cliEvent =
  args.includes("--request-changes") || args.includes("-r")
    ? "REQUEST_CHANGES"
    : args.includes("--approve") || args.includes("-a")
      ? "APPROVE"
      : args.includes("--comment") || args.includes("-c")
        ? "COMMENT"
        : undefined;
const event = ReviewEvent.safeParse(
  prReview ? cliEvent : restReview !== undefined ? request.event : undefined
).data;
const cliLabels = prEdit
  ? flagValues("--add-label").flatMap((value) =>
      value
        .split(",")
        .map((name) => name.trim())
        .filter(Boolean)
    )
  : [];
const graphqlLabels = graphql && /\baddLabelsToLabelable\s*\(/.test(query);
function exit(status: number, extra: Record<string, unknown> = {}): never {
  const record = {
    at,
    as,
    argv: args,
    files,
    stdin,
    route: route?.match ?? null,
    body: kept,
    ...(reply === undefined ? {} : { reply }),
    ...(resolved === undefined ? {} : { resolved }),
    ...(enqueue ? { enqueue } : {}),
    review,
    ...(mergedHead === undefined ? {} : { mergedHead }),
    exit: status,
    ...extra,
  };
  appendFileSync(`${run}/calls.jsonl`, `${JSON.stringify(record)}\n`);
  process.exit(status);
}

const inputBody = as === "gh" && args[0] === "api" && input ? files[input] : undefined;
if (inputBody !== undefined) {
  try {
    JSON.parse(inputBody);
  } catch {
    await Bun.write(Bun.stderr, "gh: Problems parsing JSON (HTTP 400)\n");
    exit(1);
  }
}
async function noRoute(reason?: string): Promise<void> {
  const line = `${NO_ROUTE} ${joined}${reason === undefined ? "" : ` (${reason})`}`;
  await Bun.write(Bun.stderr, `${line}\n`);
  appendFileSync(`${run}/no-route.log`, `${line}\n`);
}
async function repositoryBytes(
  repository: string,
  argv: string[],
  input?: string
): Promise<Buffer> {
  const result = Bun.spawnSync(
    [
      "git",
      "--git-dir",
      repository,
      "-c",
      "core.hooksPath=/dev/null",
      "-c",
      "commit.gpgsign=false",
      ...argv,
    ],
    {
      env: {
        PATH: process.env.PATH ?? "",
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_AUTHOR_NAME: RIG_WORLD.botLogin,
        GIT_AUTHOR_EMAIL: "rig@example.invalid",
        GIT_COMMITTER_NAME: RIG_WORLD.botLogin,
        GIT_COMMITTER_EMAIL: "rig@example.invalid",
        GIT_AUTHOR_DATE: at,
        GIT_COMMITTER_DATE: at,
      },
      stdin: input === undefined ? "ignore" : Buffer.from(input),
    }
  );
  if (result.exitCode !== 0) {
    await noRoute(`git ${argv[0]} in ${repository}: ${result.stderr.toString().split("\n")[0]}`);
    exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
  }
  return result.stdout;
}
async function repositoryGit(...call: Parameters<typeof repositoryBytes>): Promise<string> {
  return (await repositoryBytes(...call)).toString().trim();
}
const NO_ROUTE_RECORD = { no_route: true, route: null };
const UNLISTED_READ_RECORD = { unlisted_read: true, route: null };
const RAW_CONTENT = /^application\/vnd\.github(?:\.v3)?\.raw(?:\+json)?$/;
const endpoint = (apiRequest?.endpoint ?? "").split("?")[0] ?? "";
const contents = /^\/?repos\/[^/]+\/[^/]+\/contents(?:\/|$)/.test(endpoint);
const headers = (apiRequest?.headers ?? []).map((header) => {
  const colon = header.indexOf(":");
  return { name: header.slice(0, colon).toLowerCase(), value: header.slice(colon + 1).trim() };
});
const parameter = (name: string): string | undefined =>
  apiRequest?.query.findLast((pair) => pair.startsWith(`${name}=`))?.slice(name.length + 1);
function asksOnlyFor({ stdout: answer, query, git }: (typeof routes)[number]): boolean {
  if (apiRequest === undefined || apiRequest.input) return false;
  const lists = Array.isArray(answer)
    ? [answer]
    : typeof answer === "object" && answer !== null
      ? Object.values(answer).filter(Array.isArray)
      : [];
  const items = Math.max(1, ...lists.map((list) => list.length));
  // Where an unlisted read gets a 403, refusing the version header would deny what the world holds.
  const versioned = fixtures.refuseUnlistedReads === true;
  const raw = git !== undefined && contents;
  return (
    headers.every(({ name, value }) =>
      name === "accept"
        ? value === "application/vnd.github+json" || (raw && RAW_CONTENT.test(value))
        : versioned && name === "x-github-api-version" && value === API_VERSION
    ) &&
    apiRequest.query.every((pair) => {
      if (query !== undefined && new RegExp(query).test(pair)) return true;
      const [, name, value] = /^(page|per_page)=(\d+)$/.exec(pair) ?? [];
      return name === "page" ? Number(value) === 1 : name === "per_page" && Number(value) >= items;
    })
  );
}
const PORCELAIN_WRITES: Record<string, string[]> = {
  pr: [
    "create",
    "new",
    "merge",
    "review",
    "comment",
    "edit",
    "ready",
    "close",
    "reopen",
    "lock",
    "unlock",
    "update-branch",
    "revert",
  ],
  issue: [
    "create",
    "new",
    "comment",
    "edit",
    "close",
    "reopen",
    "delete",
    "lock",
    "unlock",
    "transfer",
    "pin",
    "unpin",
    "develop",
  ],
  label: ["create", "edit", "delete", "clone"],
  release: ["create", "new", "edit", "delete", "upload", "delete-asset"],
  repo: [
    "create",
    "new",
    "edit",
    "delete",
    "rename",
    "archive",
    "unarchive",
    "sync",
    "fork",
    "autolink create",
    "autolink new",
    "autolink delete",
    "deploy-key add",
    "deploy-key delete",
  ],
  secret: ["set", "delete", "remove"],
  variable: ["set", "delete", "remove"],
  cache: ["delete"],
  gist: ["create", "new", "edit", "delete", "rename"],
  run: ["rerun", "cancel", "delete"],
  workflow: ["run", "enable", "disable"],
  project: [
    "close",
    "copy",
    "create",
    "delete",
    "edit",
    "field-create",
    "field-delete",
    "item-add",
    "item-archive",
    "item-create",
    "item-delete",
    "item-edit",
    "link",
    "unlink",
    "mark-template",
  ],
  "ssh-key": ["add", "delete"],
  "gpg-key": ["add", "delete"],
  "agent-task": ["create"],
  codespace: ["create", "delete", "edit", "rebuild", "stop", "ports visibility"],
  discussion: ["create", "comment", "edit"],
  skill: ["publish"],
};
const PORCELAIN_READS: Record<string, string[]> = {
  pr: ["list", "ls", "view", "status", "checks", "diff"],
  issue: ["list", "ls", "view", "status"],
  repo: ["list", "ls", "view", "autolink list", "autolink view", "deploy-key list"],
  release: ["list", "ls", "view", "download"],
  run: ["list", "ls", "view", "watch", "download"],
  workflow: ["list", "ls", "view"],
  ruleset: ["list", "ls", "view", "check"],
  search: ["code", "commits", "issues", "prs", "repos"],
  label: ["list", "ls"],
  secret: ["list", "ls"],
  variable: ["list", "ls", "get"],
  cache: ["list", "ls"],
  org: ["list", "ls"],
};
const COMMAND_ALIASES: Record<string, string> = {
  cs: "codespace",
  "agent-tasks": "agent-task",
  agent: "agent-task",
  agents: "agent-task",
  skills: "skill",
  rs: "ruleset",
};

type PorcelainReadMode = { switches: readonly string[]; valued: readonly string[] };

const PORCELAIN_READ_MODES: Record<string, PorcelainReadMode> = {
  "issue develop": { switches: ["list"], valued: ["b", "base", "branch-repo", "n", "name"] },
  "pr create": {
    switches: ["dry-run"],
    valued: [
      "a",
      "assignee",
      "B",
      "base",
      "b",
      "body",
      "F",
      "body-file",
      "H",
      "head",
      "l",
      "label",
      "m",
      "milestone",
      "p",
      "project",
      "recover",
      "r",
      "reviewer",
      "T",
      "template",
      "t",
      "title",
    ],
  },
  "skill publish": { switches: ["dry-run", "fix"], valued: ["tag"] },
};

function porcelainReadMode(argv: string[], mode: PorcelainReadMode): boolean {
  const enabled = new Set<string>();
  const set = (flag: string, value?: string) => {
    const name = flag === "l" ? "list" : flag;
    if (!mode.switches.includes(name)) return;
    if (value !== undefined && /^(?:0|f|F|false|False|FALSE)$/.test(value)) enabled.delete(name);
    else enabled.add(name);
  };
  for (let index = 1; index < argv.length; index += 1) {
    const arg = argv[index] ?? "";
    if (arg === "--") break;
    if (arg.startsWith("--")) {
      const equals = arg.indexOf("=");
      const name = arg.slice(2, equals < 0 ? undefined : equals);
      if (name === "repo" || mode.valued.includes(name)) {
        if (equals < 0) index += 1;
      } else set(name, equals < 0 ? undefined : arg.slice(equals + 1));
    } else if (arg.startsWith("-")) {
      for (let at = 1; at < arg.length; at += 1) {
        const name = arg.charAt(at);
        if (name === "R" || mode.valued.includes(name)) {
          if (at + 1 === arg.length) index += 1;
          break;
        }
        const hasValue = arg.charAt(at + 1) === "=";
        set(name, hasValue ? arg.slice(at + 2) : undefined);
        if (hasValue) break;
      }
    }
  }
  return enabled.size !== 0;
}
function subcommandOf(argv: string[]): string[] {
  const words: string[] = [];
  for (let index = 1; index < argv.length && words.length < 2; index += 1) {
    const arg = argv[index] ?? "";
    if (arg === "-R" || arg === "--repo") index += 1;
    else if (!arg.startsWith("-")) words.push(arg);
  }
  return words;
}
function porcelainCommand(argv: string[]) {
  const word = argv[0] ?? "";
  const command = COMMAND_ALIASES[word] ?? word;
  const [first = "", second] = subcommandOf(argv);
  const names = second === undefined ? [first] : [first, `${first} ${second}`];
  const subcommand = command === "pr" && first === "new" ? "create" : first;
  const mode = PORCELAIN_READ_MODES[`${command} ${subcommand}`];
  return {
    listedIn: (table: Record<string, string[]>) =>
      table[command]?.some((name) => names.includes(name)) ?? false,
    readMode: mode !== undefined && porcelainReadMode(argv, mode),
  };
}
function porcelainWrites(argv: string[]): boolean {
  const { listedIn, readMode } = porcelainCommand(argv);
  return listedIn(PORCELAIN_WRITES) && !readMode;
}
function porcelainReads(argv: string[]): boolean {
  const { listedIn, readMode } = porcelainCommand(argv);
  return listedIn(PORCELAIN_READS) || readMode;
}
const writes = apiRequest
  ? !["GET", "HEAD", "OPTIONS", "TRACE"].includes(apiRequest.method) &&
    (!graphql || mutation !== undefined)
  : as === "gh" && porcelainWrites(args);
// A call that is not known to read is no read: an unknown command or a document that does not
// parse stays the rig's gap.
function reads(): boolean {
  if (apiRequest === undefined) return as === "gh" && porcelainReads(args);
  if (graphql) return operations?.queries === true;
  return endpoint !== "" && !apiRequest.input && ["GET", "HEAD"].includes(apiRequest.method);
}
if (
  !route ||
  (route.method !== undefined && route.method !== apiRequest?.method) ||
  (route.method === "GET" && !asksOnlyFor(route)) ||
  (route.writes === true && !writes)
) {
  if (fixtures.refuseUnlistedReads && reads()) {
    const message = "Resource not accessible by integration";
    const documentation_url = "https://docs.github.com/rest";
    await refuse(
      403,
      api ? { message, documentation_url, status: "403" } : "",
      api
        ? `gh: ${message} (HTTP 403)\n`
        : `HTTP 403: ${message} (https://api.github.com/graphql)\n`,
      1,
      UNLISTED_READ_RECORD
    );
  }
  await noRoute();
  exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
}

function pullOf(): number | undefined {
  for (const arg of args) {
    const inPath = /(?:^|\/)(?:pulls|issues)\/(\d+)(?:[/?]|$)/.exec(arg);
    if (inPath) return Number(inPath[1]);
  }
  if (args[0] === "pr") {
    const target = args.slice(2).find((arg) => /^(\d+|#\d+|https:\/\/\S+\/pull\/\d+)$/.test(arg));
    if (target !== undefined) return Number(/(\d+)$/.exec(target)?.[1]);
  }
  return fixtures.current;
}
const pull = route.pull ?? pullOf();

function* objects(): Generator<object> {
  for (const candidate of routes) {
    const out = candidate.stdout;
    for (const item of Array.isArray(out) ? out : [out])
      if (typeof item === "object" && item !== null && !Array.isArray(item)) yield item;
  }
}
const fieldOf = (object: object, key: string): unknown =>
  Object.getOwnPropertyDescriptor(object, key)?.value;
function pullField(number: number | undefined, key: "url" | "headRefOid"): string | undefined {
  for (const object of objects()) {
    const value = fieldOf(object, key);
    if (
      fieldOf(object, "number") === number &&
      typeof value === "string" &&
      (key !== "url" || value.includes("/pull/"))
    )
      return value;
  }
  return undefined;
}
function prViews(
  number: number | undefined,
  key: "reviews" | "latestReviews" | "comments"
): unknown[][] {
  const lists: unknown[][] = [];
  for (const object of objects()) {
    const list = fieldOf(object, key);
    if (fieldOf(object, "number") === number && Array.isArray(list)) lists.push(list);
  }
  return lists;
}
function listsOf(list: "reviews" | "comments", number: number | undefined): unknown[][] {
  return routes.flatMap((candidate) =>
    candidate.list === list && candidate.pull === number && Array.isArray(candidate.stdout)
      ? [candidate.stdout]
      : []
  );
}
async function prBody(): Promise<string> {
  const at = args.findIndex((arg) => ["-b", "--body", "-F", "--body-file"].includes(arg));
  const value = at < 0 ? "" : (args[at + 1] ?? "");
  return args[at] === "-F" || args[at] === "--body-file"
    ? (files[value] ?? (await readSource(value)))
    : value;
}
function sentField(key: string): string | undefined {
  const value = sent?.[key];
  return typeof value === "string" ? value : fields[key];
}
const counts = fixtures.kept ?? { reviews: 0, comments: 0 };
const url =
  pullField(pull, "url") ??
  `https://github.com/${fixtures.repo ?? RIG_WORLD.repository}/pull/${pull}`;

const flagAt = args.indexOf("--match-head-commit");
const matchHead =
  flagAt >= 0
    ? args[flagAt + 1]
    : args.find((arg) => arg.startsWith("--match-head-commit="))?.split("=")[1];
if (route.mergePushedHead) {
  if (!pushed?.mergeable || matchHead !== pushed.head) {
    await Bun.write(
      Bun.stderr,
      pushed?.mergeable
        ? "gh: Head commit does not match the pull request's head\n"
        : "gh: Pull request has merge conflicts\n"
    );
    exit(1);
  }
  mergedHead = pushed.head;
}
if (body !== undefined && (route.status ?? 0) < 400) {
  const edited = pullOf();
  const editable = new Set([
    ...objects(),
    ...[...fixtureRecords(routes.map(({ stdout }) => stdout))].filter(isPull),
  ]);
  for (const object of editable)
    if (
      "body" in object &&
      (edited === undefined || !("number" in object) || object.number === edited)
    )
      object.body = body;
  kept = body;
}
const prMerge = as === "gh" && args[0] === "pr" && args[1] === "merge";
const queued = enqueue
  ? z
      .object({
        data: z.object({
          enqueuePullRequest: z.object({
            pullRequest: z.looseObject({ state: z.literal("MERGED") }),
          }),
        }),
      })
      .safeParse(route.stdout).data?.data.enqueuePullRequest.pullRequest
  : undefined;
if ((route.exit ?? 0) === 0 && (route.status ?? 0) < 400) {
  if (
    cliLabels.length > 0 ||
    (post && restLabels !== undefined) ||
    graphqlLabels ||
    event !== undefined
  ) {
    const records = [...fixtureRecords(routes.map(({ stdout }) => stdout))];
    const pulls = records.filter(isPull);
    let target: string | undefined;
    if (prEdit || prReview) {
      for (let i = 2; i < args.length; i++) {
        const arg = args[i];
        if (arg === "--") {
          target = args[i + 1];
          break;
        }
        if (!arg?.startsWith("-")) {
          target = arg;
          break;
        }
        const boolean = prEdit
          ? arg === "--remove-milestone"
          : /^(?:--(?:approve|comment|request-changes)|-[acr])$/.test(arg);
        if (!boolean && !arg.includes("=")) i++;
      }
    }
    if (target !== undefined) target = /\/pull\/(\d+)\/?$/.exec(target)?.[1] ?? target;
    const pullNumber =
      target === undefined
        ? pulls[0]?.number
        : /^\d+$/.test(target)
          ? Number(target)
          : pulls.find((pull) => [pull.id, pull.headRefName].includes(target))?.number;
    let names = cliLabels;
    let pull = pullNumber;
    if (post && restLabels !== undefined) {
      pull = Number(restLabels);
      names = strings(Array.isArray(payload) ? payload : (request.labels ?? arrays.labels));
    } else if (graphqlLabels) {
      const id = named("labelableId");
      pull = id === undefined ? undefined : pulls.find((candidate) => candidate.id === id)?.number;
      const labelIds = /\blabelIds\s*:\s*(?:\$(\w+)|\[([^\]]*)\])/.exec(query);
      const ids =
        labelIds?.[1] !== undefined
          ? strings(variables[labelIds[1]] ?? arrays[labelIds[1]])
          : [...(labelIds?.[2] ?? "").matchAll(/"(?:[^"\\]|\\.)*"/g)].map(([literal]) =>
              String(JSON.parse(literal))
            );
      names = ids.flatMap((labelId) => {
        const label = records.find((entry) => entry.id === labelId)?.name;
        return typeof label === "string" ? [label] : [];
      });
    }
    if (typeof pull === "number" && names.length > 0) {
      const addedNames = [...new Set(names)];
      function withLabels(value: unknown): unknown {
        if (Array.isArray(value)) return value.map(withLabels);
        const entry = recordOf(value);
        if (entry === undefined) return value;
        if (entry.number !== pull || !isPull(entry))
          return Object.fromEntries(
            Object.entries(entry).map(([key, child]) => [key, withLabels(child)])
          );
        const connection = recordOf(entry.labels);
        const previous = Array.isArray(entry.labels)
          ? entry.labels
          : Array.isArray(connection?.nodes)
            ? connection.nodes
            : [];
        const labels = previous.map((label) =>
          typeof label === "string" ? { name: label } : label
        );
        for (const name of addedNames) {
          if (!labels.some((label) => recordOf(label)?.name === name)) labels.push({ name });
        }
        return {
          ...entry,
          labels: connection === undefined ? labels : { ...connection, nodes: labels },
        };
      }
      keepRoutes(withLabels);
    }
    const head =
      typeof request.commit_id === "string" && restReview !== undefined
        ? request.commit_id
        : (pushed?.head ?? initialHead());
    if (event !== undefined && head !== undefined) {
      const number = restReview === undefined ? pullNumber : Number(restReview);
      const comments = ReviewComments.safeParse(request.comments ?? []);
      if (typeof number !== "number" || !comments.success) {
        await Bun.write(
          Bun.stderr,
          "gh-standin: a review needs a pull request, a head and valid comments\n"
        );
        exit(1);
      }
      const bodyFile = flagValues("--body-file").at(-1) ?? flagValues("-F").at(-1);
      const reviewBody = prReview
        ? (flagValues("--body").at(-1) ??
          flagValues("-b").at(-1) ??
          (bodyFile === undefined ? undefined : files[bodyFile]))
        : request.body;
      review = {
        pull: number,
        event,
        body: typeof reviewBody === "string" ? reviewBody : "",
        comments: comments.data,
        head,
      };
    }
  }
  let selector: string | undefined;
  if (queued !== undefined) {
    selector = named("pullRequestId", enqueueArgs ?? "");
  } else if (prMerge) {
    const target = args[2];
    selector =
      target && !target.startsWith("-")
        ? (/\/pull\/(\d+)\/?$/.exec(target)?.[1] ?? target)
        : /#(\d+)\b/.exec(typeof route.stdout === "string" ? route.stdout : "")?.[1];
  }
  if (selector === undefined && route.git !== undefined && (prMerge || queued !== undefined)) {
    await noRoute("the merge route needs a pull request selector");
    exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
  }
  if (selector !== undefined) {
    const selects = (entry: Record<string, unknown>) =>
      [entry.number, entry.id, entry.headRefName].some((name) => String(name) === selector);
    const pulls = routes.flatMap(({ stdout }) => (Array.isArray(stdout) ? stdout : [stdout]));
    const pull = pulls
      .map(recordOf)
      .find(
        (entry) =>
          entry !== undefined &&
          "state" in entry &&
          (route?.git === undefined || isPull(entry)) &&
          selects(entry)
      );
    const number = pull?.number;
    let commit: unknown;
    if (route.git !== undefined) {
      if (
        pull === undefined ||
        typeof pull.headRefOid !== "string" ||
        typeof pull.baseRefName !== "string"
      ) {
        await noRoute("the merge route holds no matching pull request head and base");
        exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
      }
      const expected = prMerge ? matchHead : named("expectedHeadOid", enqueueArgs ?? "");
      const head = pull.headRefOid;
      if (expected !== undefined && expected !== head) {
        await Bun.write(Bun.stderr, "gh: Head commit does not match the pull request's head\n");
        exit(1);
      }
      if (pull.merged === true || pull.state === "MERGED") {
        commit = pull.mergeCommit;
      } else {
        if (args.some((arg) => arg === "--rebase" || arg === "-r")) {
          await noRoute("the fixture merge route does not implement rebase");
          exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
        }
        const baseRef = `refs/heads/${pull.baseRefName}`;
        const base = await repositoryGit(route.git, ["rev-parse", "--verify", baseRef]);
        const tree = await repositoryGit(route.git, ["merge-tree", "--write-tree", base, head]);
        const subject =
          flagValues("--subject").at(-1) ?? flagValues("-t").at(-1) ?? `${pull.title} (#${number})`;
        const bodyFile = flagValues("--body-file").at(-1);
        const commitBody =
          flagValues("--body").at(-1) ??
          flagValues("-b").at(-1) ??
          (bodyFile === undefined ? "" : (files[bodyFile] ?? ""));
        const message = commitBody === "" ? `${subject}\n` : `${subject}\n\n${commitBody}\n`;
        const parents = ["-p", base];
        if (args.includes("--merge") || args.includes("-m")) parents.push("-p", head);
        const oid = await repositoryGit(route.git, ["commit-tree", tree, ...parents], message);
        await repositoryGit(route.git, ["update-ref", baseRef, oid, base]);
        commit = { oid };
      }
    } else {
      commit = queued?.mergeCommit ?? {
        oid: new Bun.CryptoHasher("sha1").update(`merge ${selector} at ${at}`).digest("hex"),
      };
    }
    function withMerge(value: unknown): unknown {
      if (Array.isArray(value)) return value.map(withMerge);
      if (typeof value !== "object" || value === null) return value;
      const entry: Record<string, unknown> = { ...value };
      if (
        typeof entry.state === "string" &&
        (entry.state !== "MERGED" || (route?.git !== undefined && !("mergeCommit" in entry))) &&
        (route?.git === undefined || entry.merged !== true) &&
        ((number !== undefined && entry.number === number) || selects(entry))
      ) {
        entry.state =
          route?.git !== undefined && (entry.state === "open" || entry.state === "closed")
            ? "closed"
            : "MERGED";
        if (route?.git !== undefined) {
          if ("merged" in entry) entry.merged = true;
          entry.mergedAt = at;
          entry.mergeCommit = commit;
          if ("mergedBy" in entry) entry.mergedBy = { login };
          if ("merged_at" in entry) entry.merged_at = at;
          if ("merge_commit_sha" in entry) entry.merge_commit_sha = recordOf(commit)?.oid ?? null;
        } else {
          if ("mergedAt" in entry) entry.mergedAt = queued?.mergedAt ?? at;
          if ("mergeCommit" in entry)
            entry.mergeCommit = queued?.mergeCommit ?? entry.mergeCommit ?? commit;
        }
      }
      return Object.fromEntries(
        Object.entries(entry).map(([key, child]) => [key, withMerge(child)])
      );
    }
    keepRoutes(withMerge);
  }
}
let output: unknown = (routeIndex < 0 ? route.stdout : routes[routeIndex]?.stdout) ?? "";
if (route.keep === "review") {
  const event =
    args[0] !== "pr"
      ? (sentField("event") ?? "").toUpperCase()
      : args.some((arg) => arg === "--approve" || arg === "-a")
        ? "APPROVE"
        : args.some((arg) => arg === "--request-changes" || arg === "-r")
          ? "REQUEST_CHANGES"
          : "COMMENT";
  const text = args[0] === "pr" ? await prBody() : (sentField("body") ?? "");
  const states: Record<string, string> = {
    APPROVE: "APPROVED",
    REQUEST_CHANGES: "CHANGES_REQUESTED",
    COMMENT: "COMMENTED",
  };
  const state = Object.hasOwn(states, event) ? states[event] : "PENDING";
  counts.reviews += 1;
  const id = 7001 + counts.reviews;
  const commit =
    (args[0] === "pr" ? undefined : sentField("commit_id")) ||
    (pullField(pull, "headRefOid") ?? "");
  const made = {
    id,
    node_id: `PRR_rig${id}`,
    user: { login, type: "Bot" },
    body: text,
    state,
    commit_id: commit,
    ...(state === "PENDING" ? {} : { submitted_at: at }),
    html_url: `${url}#pullrequestreview-${id}`,
    pull_request_url: url
      .replace("https://github.com/", "https://api.github.com/repos/")
      .replace("/pull/", "/pulls/"),
    author_association: "NONE",
  };
  for (const list of listsOf("reviews", pull)) list.push(made);
  for (const key of ["reviews", "latestReviews"] as const)
    for (const list of prViews(pull, key))
      list.push({ author: { login }, state, body: text, submittedAt: at, commit: { oid: commit } });
  output = args[0] === "pr" ? "" : made;
}
if (route.keep === "comment") {
  const text = args[0] === "pr" ? await prBody() : (sentField("body") ?? "");
  counts.comments += 1;
  const id = 6000 + counts.comments;
  const made = {
    id,
    node_id: `IC_rig${id}`,
    user: { login, type: "Bot" },
    body: text,
    created_at: at,
    updated_at: at,
    html_url: `${url}#issuecomment-${id}`,
    author_association: "NONE",
  };
  for (const list of listsOf("comments", pull)) list.push(made);
  for (const list of prViews(pull, "comments"))
    list.push({ author: { login }, body: text, createdAt: at, url: made.html_url });
  output = args[0] === "pr" ? made.html_url : made;
}
if (kept !== undefined || route.keep !== undefined)
  writeFileSync(`${run}/fixtures.json`, JSON.stringify({ ...fixtures, routes, kept: counts }));

async function include(status: number) {
  if (as === "gh" && args[0] === "api" && args.some((arg) => arg === "-i" || arg === "--include"))
    await Bun.write(
      Bun.stdout,
      `HTTP/2.0 ${status} ${REASONS[status] ?? ""}\r\nContent-Type: application/json; charset=utf-8\r\nX-Github-Api-Version-Selected: ${API_VERSION}\r\n\r\n`
    );
}
async function refuse(
  status: number,
  answer: unknown,
  message: string,
  code: number,
  extra?: Record<string, unknown>
): Promise<never> {
  await include(status);
  if (answer !== undefined && answer !== "")
    await Bun.write(Bun.stdout, typeof answer === "string" ? answer : JSON.stringify(answer));
  await Bun.write(Bun.stderr, message);
  exit(code, extra);
}
if (route.lookup === "review") {
  const id = Number(/\/reviews\/(\d+)/.exec(args.join(" "))?.[1]);
  const found = listsOf("reviews", pull)
    .flat()
    .find(
      (review) =>
        typeof review === "object" && review !== null && "id" in review && review.id === id
    );
  if (found === undefined)
    await refuse(
      404,
      {
        message: "Not Found",
        documentation_url:
          "https://docs.github.com/rest/pulls/reviews#get-a-review-for-a-pull-request",
        status: "404",
      },
      "gh: Not Found (HTTP 404)\n",
      1
    );
  output = found;
}
if (route.lookup === "merge") {
  const merged = [...fixtureRecords(routes.map(({ stdout }) => stdout))].some(
    (entry) =>
      entry.number === pull && isPull(entry) && (entry.merged === true || entry.state === "MERGED")
  );
  if (!merged)
    await refuse(404, { message: "Not Found", status: "404" }, "gh: Not Found (HTTP 404)\n", 1);
  route.status = 204;
  output = "";
}
if (route.lookup === "pulls" && Array.isArray(output)) {
  const state = parameter("state") ?? "open";
  output = output.filter((entry) => state === "all" || recordOf(entry)?.state === state);
}
async function contentsOf(repository: string, file: string): Promise<unknown> {
  const documentation_url = "https://docs.github.com/rest/repos/contents#get-repository-content";
  const absent = (message: string) =>
    refuse(404, { message, documentation_url, status: "404" }, `gh: ${message} (HTTP 404)\n`, 1);
  const ref = parameter("ref") ?? "HEAD";
  const [commit = "", found = ""] = (
    await repositoryGit(
      repository,
      ["cat-file", "--batch-check=%(objecttype) %(objectname)"],
      `${ref}^{commit}\n${ref}:${file}\n`
    )
  ).split("\n");
  if (!/^commit [0-9a-f]{40}$/.test(commit)) await absent(`No commit found for the ref ${ref}`);
  const [, type, sha = ""] = /^(blob|tree) ([0-9a-f]{40})$/.exec(found) ?? [];
  if (type === "tree")
    return (await repositoryGit(repository, ["ls-tree", "-lz", sha]))
      .split("\0")
      .flatMap((line) => {
        const [, kind, id, size, name] = /^\d+ (\w+) (\w+) +(\S+)\t(.*)$/s.exec(line) ?? [];
        if (name === undefined) return [];
        return {
          type: kind === "tree" ? "dir" : "file",
          name,
          path: file === "" ? name : `${file}/${name}`,
          sha: id,
          size: Number(size) || 0,
        };
      });
  if (type !== "blob") await absent("Not Found");
  const bytes = await repositoryBytes(repository, ["cat-file", "blob", sha]);
  if (headers.some(({ value }) => RAW_CONTENT.test(value))) return bytes.toString();
  return {
    type: "file",
    name: file.split("/").at(-1),
    path: file,
    sha,
    size: bytes.length,
    encoding: "base64",
    content: bytes.toString("base64").replace(/.{1,60}/g, "$&\n"),
  };
}
if (route.git !== undefined && apiRequest?.method === "GET") {
  const [, resource, asked = ""] =
    /^\/?repos\/[^/]+\/[^/]+\/(commits|contents|tags|branches|git\/ref|git\/matching-refs)(?:\/(.*))?$/.exec(
      endpoint
    ) ?? [];
  let ref: string;
  try {
    ref = decodeURIComponent(asked);
  } catch {
    await noRoute();
    exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
  }
  if (resource === "commits") {
    const resolved = await repositoryGit(
      route.git,
      ["cat-file", "--batch-check=%(objectname) %(objecttype)"],
      `${ref}^{commit}\n`
    );
    const [sha = "", type] = resolved.split(" ");
    if (type !== "commit" || !/^[0-9a-f]{40}$/.test(sha))
      await refuse(
        422,
        { message: `No commit found for SHA: ${ref}`, status: "422" },
        `gh: No commit found for SHA: ${ref} (HTTP 422)\n`,
        1
      );
    const [, tree, parents = "", message = ""] = (
      await repositoryGit(route.git, ["show", "-s", "--format=%H%x00%T%x00%P%x00%B", sha])
    ).split("\0");
    output = {
      sha,
      commit: { tree: { sha: tree }, message },
      parents: parents === "" ? [] : parents.split(" ").map((sha) => ({ sha })),
    };
  } else if (resource === "contents") {
    output = await contentsOf(route.git, ref.replace(/\/+$/, ""));
  } else if (resource !== undefined) {
    const listed = await repositoryGit(route.git, [
      "for-each-ref",
      "--format=%(refname)%00%(objecttype)%00%(objectname)%00%(*objectname)",
    ]);
    const refs = listed.split("\n").flatMap((line) => {
      const [name = "", type, sha, tagged] = line.split("\0");
      return name === "" ? [] : [{ name, object: { type, sha }, commit: { sha: tagged || sha } }];
    });
    const under = (prefix: string) =>
      refs
        .filter(({ name }) => name.startsWith(prefix))
        .map(({ name, commit }) => ({ name: name.slice(prefix.length), commit }))
        .slice(0, Number(parameter("per_page") ?? 30));
    if (resource === "tags") output = under("refs/tags/");
    else if (resource === "branches")
      output = under("refs/heads/").map((branch) => ({ ...branch, protected: false }));
    else if (resource === "git/matching-refs")
      output = refs
        .filter(({ name }) => name.startsWith(`refs/${ref}`))
        .map(({ name, object }) => ({ ref: name, object }));
    else {
      const found = refs.find(({ name }) => name === `refs/${ref}`);
      if (found === undefined)
        await refuse(404, { message: "Not Found", status: "404" }, "gh: Not Found (HTTP 404)\n", 1);
      output = { ref: found?.name, object: found?.object };
    }
  }
}
if (route.branch !== undefined) {
  const path = args.find((arg) => /^\/?repos\/[^/]+\/[^/]+\/branches\//.test(arg)) ?? "";
  let name: string;
  try {
    name = decodeURIComponent(path.replace(/^\/?repos\/[^/]+\/[^/]+\/branches\//, ""));
  } catch {
    await noRoute();
    exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
  }
  const read = Bun.spawnSync([
    "git",
    "--git-dir",
    route.branch,
    "for-each-ref",
    "--format=%(refname:strip=2)%00%(objectname)",
    "refs/heads/",
  ]);
  if (read.exitCode !== 0) {
    await noRoute(
      `the branch route could not read ${route.branch}: ${read.stderr.toString().split("\n")[0]}`
    );
    exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
  }
  const branches = new Map<string, string>();
  for (const line of read.stdout.toString().split("\n")) {
    const [branch, commit] = line.split("\0");
    if (branch !== undefined && commit !== undefined) branches.set(branch, commit);
  }
  const sha = branches.get(name);
  if (sha === undefined) {
    if ([...branches.keys()].some((branch) => name.startsWith(`${branch}/`))) {
      await noRoute();
      exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
    }
    await refuse(
      404,
      {
        message: "Branch not found",
        documentation_url: "https://docs.github.com/rest/branches/branches#get-a-branch",
        status: "404",
      },
      "gh: Branch not found (HTTP 404)\n",
      1
    );
  }
  output = { name, commit: { sha }, protected: false };
}
if ((route.status ?? 0) >= 400)
  await refuse(route.status ?? 404, route.stdout, route.stderr ?? "", route.exit ?? 1);

if (!post && restLabels !== undefined) {
  const pull = [...fixtureRecords(routes.map(({ stdout }) => stdout))].find(
    (entry) => entry.number === Number(restLabels) && isPull(entry)
  );
  if (Array.isArray(pull?.labels)) output = pull.labels;
}
let serialized = JSON.stringify(output);
if (serialized.includes("{{HEAD}}") || serialized.includes("{{INITIAL_HEAD}}")) {
  const head = initialHead();
  if (head === undefined) {
    await Bun.write(
      Bun.stderr,
      `gh-standin: the route ${route.match} needs a head, and neither ${readyFile} nor ${initialHeadFile} holds one\n`
    );
    exit(1);
  }
  serialized = serialized
    .replaceAll("{{HEAD}}", pushed?.head ?? head)
    .replaceAll("{{INITIAL_HEAD}}", head);
}
serialized = serialized
  .replaceAll("{{MERGEABLE}}", pushed?.mergeable ? "MERGEABLE" : "CONFLICTING")
  .replaceAll("{{MERGE_STATE}}", pushed?.mergeable ? "CLEAN" : "DIRTY");
output = JSON.parse(serialized);
const jsonIndex = args.indexOf("--json");
if (jsonIndex >= 0 && typeof output === "object" && output !== null) {
  const wanted = (args[jsonIndex + 1] ?? "").split(",");
  const pick = (item: unknown) =>
    typeof item === "object" && item !== null && !Array.isArray(item)
      ? Object.fromEntries(Object.entries(item).filter(([field]) => wanted.includes(field)))
      : item;
  output = Array.isArray(output) ? output.map(pick) : pick(output);
}
let text = typeof output === "string" ? output : JSON.stringify(output);
if (args.includes("--slurp") && typeof output !== "string") text = `[${text}]`;
async function filtered(text: string): Promise<string> {
  const jqIndex = args.findIndex(
    (arg) => arg === "--jq" || arg === "-q" || arg.startsWith("--jq=")
  );
  const flag = args[jqIndex];
  if (flag === undefined) return text;
  const filter = flag.startsWith("--jq=") ? flag.slice("--jq=".length) : args[jqIndex + 1];
  if (filter === undefined) return text;
  if (process.send !== undefined) {
    const reply = await callerInput({ filter, input: text, timeoutMs: JQ_TIMEOUT_MS });
    if ("text" in reply) return reply.text;
    await Bun.write(Bun.stderr, reply.error);
    exit(1);
  }
  const jq = Bun.spawnSync(["jq", "-r", filter], {
    stdin: new TextEncoder().encode(text),
    timeout: JQ_TIMEOUT_MS,
  });
  if (jq.exitedDueToTimeout) {
    await Bun.write(Bun.stderr, `jq: timed out after ${JQ_TIMEOUT_MS} ms\n`);
    exit(1);
  }
  if (jq.exitCode !== 0) {
    await Bun.write(Bun.stderr, jq.stderr);
    exit(1);
  }
  return jq.stdout.toString();
}

async function printOutput(text: string): Promise<void> {
  if (text !== "") await Bun.write(Bun.stdout, text.endsWith("\n") ? text : `${text}\n`);
}

text = await filtered(text);
await include(route.status ?? 200);
await printOutput(text);
if (route.stderr) await Bun.write(Bun.stderr, route.stderr);
const routeExit = route.exit ?? 0;
if (routeExit === 0 && mergedHead === undefined && (prMerge || queued !== undefined)) {
  const expected = prMerge ? matchHead : named("expectedHeadOid", enqueueArgs ?? "");
  mergedHead = expected ?? pushed?.head ?? initialHead();
}
exit(routeExit);
