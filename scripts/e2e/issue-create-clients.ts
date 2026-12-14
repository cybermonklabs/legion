// Real credential, packaged CLI and browser half of TestIssueCreateClientsLive.
// Input and credentials stay private. Stdout contains only checked, structured evidence.

import { readFile, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import type { Browser, BrowserContext, BrowserType, Locator, Page } from "@playwright/test";
import { z } from "zod";
import { DEVICE_LOGIN_FILE_VAR } from "../../packages/cipher-client/src/device-login-file";
import {
  BROKER_URL_VAR,
  brokerTokenClient,
  IDENTITY_DEVICE_LOGIN,
  IDENTITY_VAR,
} from "../../packages/cipher-client/src/environment";
import type { BrokerTokenClient } from "../../packages/cipher-client/src/token-client";

const configSchema = z.object({
  root: z.string(),
  private: z.string(),
  proxy: z.string(),
  broker: z.string(),
  person: z.string(),
  cookie: z.string(),
  apiToken: z.string(),
  cliRoot: z.string(),
  oldCLI: z.string(),
  chromium: z.string(),
  browserTmp: z.string(),
  evidence: z.string(),
  issuer: z.string(),
});
type Config = z.infer<typeof configSchema>;
const actorSchema = z.object({
  kind: z.string(),
  id: z.string(),
  owner: z.string().nullable().optional(),
  proven: z.boolean().optional(),
  act: z
    .object({
      session: z.string().optional(),
      session_proven: z.boolean().optional(),
      scopes: z.array(z.string()).optional(),
    })
    .nullable()
    .optional(),
});
const issueSchema = z.object({
  key: z.string(),
  project: z.string().optional(),
  title: z.string(),
  parent: z.string().nullable().optional(),
  priority: z.number().nullable().optional(),
  created_by: actorSchema.nullable().optional(),
});
const tokenSchema = z.object({ id: z.string(), name: z.string(), scopes: z.array(z.string()) });
const mintedSchema = tokenSchema.extend({ token: z.string() });
const storedSchema = tokenSchema.extend({ table: z.enum(["agent_tokens", "agent_read_tokens"]) });
const refusalSchema = z.object({
  code: z.string().optional(),
  error: z.string().optional(),
  detail: z.string().optional(),
});
const wireSchema = z.object({
  status: z.number(),
  code: z.string(),
  path: z.string(),
  user_agent: z.string(),
});
type Token = z.infer<typeof mintedSchema>;
type Credential = string | BrokerTokenClient;
type Answer = { status: number; data: unknown; challenge: string };
const secretShape =
  /-----BEGIN .*PRIVATE KEY-----|eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+|(?:dsp_|dpat_|dst_)[A-Za-z0-9_-]{8,}/;
const secrets = new Set<string>();
const clients: BrokerTokenClient[] = [];
let input: Config;
let failures = 0;
let stage = "private-input";
let cookie = "";
let browser: Browser | undefined;
let context: BrowserContext | undefined;
let page: Page | undefined;
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const exact = (a: readonly string[] | undefined, b: readonly string[]) =>
  same(a?.slice().sort(), b.slice().sort());
const object = (value: unknown): Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
const RESOURCE_SCOPES = [
  "inbox",
  "asks",
  "messages",
  "people",
  "subscribers",
  "documents",
  "comments",
  "credentials",
  "claims",
  "results",
];
// Migration 20261211114441 and its writing trigger append these to a stored person grant.
const WRITING_EXPANSION = [...RESOURCE_SCOPES, "issue-create"];
const expandedWriting = (scopes: readonly string[]) =>
  scopes.includes("person")
    ? [...scopes, ...WRITING_EXPANSION.filter((scope) => !scopes.includes(scope))]
    : [...scopes];

// A token or key shape, or any secret this run has kept, anywhere in text.
function leaks(text: string): boolean {
  if (secretShape.test(text)) return true;
  for (const secret of secrets) {
    if (secret !== "" && text.includes(secret)) return true;
  }
  return false;
}
function record(assertion: string, ok: boolean, evidence: unknown = {}): void {
  const raw = JSON.stringify({ assertion, ok, evidence });
  if (leaks(raw)) {
    failures++;
    console.log(
      JSON.stringify({ assertion: "credential-safety", ok: false, evidence: { withheld: true } })
    );
    return;
  }
  if (!ok) failures++;
  console.log(raw);
}
function need(ok: unknown, assertion: string): asserts ok {
  if (!ok) {
    record(assertion, false);
    throw new Error("private prerequisite failed");
  }
}
// Screen the full error before dropping launch commands, URL queries or text past the display bound.
// Otherwise a truncated credential could escape record()'s full-value check.
function failure(error: unknown): string {
  const text = error instanceof Error ? `${error.name}: ${error.message}` : String(error);
  if (leaks(text)) return "<credential-bearing error withheld>";
  return text
    .split("\n")
    .filter((line) => !/^\s*(?:-\s*)?<launching>/.test(line))
    .join("\n")
    .replace(/\?[^\s"'<>)]*/g, "?<query withheld>")
    .slice(0, 800);
}
async function section(name: string, run: () => Promise<void>): Promise<void> {
  stage = name;
  try {
    await run();
  } catch (error) {
    record(`${name}-completed`, false, { error: failure(error) });
  }
}
async function privateJSON(name: string, value: unknown): Promise<void> {
  await writeFile(join(input.private, name), JSON.stringify(value), { mode: 0o600 });
}
// The inventory file already holds every secret kept before, so only a new one rewrites it.
async function keep(...values: (string | undefined)[]): Promise<void> {
  const known = secrets.size;
  for (const value of values) {
    if (!value) continue;
    secrets.add(value);
    if (/^dsp_[A-Za-z0-9_-]+$/.test(value)) {
      secrets.add(value.slice(0, 12));
      secrets.add(value.slice(4, 12));
    }
  }
  if (secrets.size !== known) await privateJSON("secrets.json", [...secrets]);
}
// Capture first, before schema validation or an assertion, including a mutant's unexpected mint.
async function capture(value: unknown): Promise<void> {
  if (Array.isArray(value)) {
    for (const each of value) await capture(each);
    return;
  }
  for (const [key, each] of Object.entries(object(value))) {
    if (
      typeof each === "string" &&
      ["token", "access_token", "refresh_token", "device_code", "user_code", "prefix"].includes(key)
    )
      await keep(each);
    else if (typeof each === "object") await capture(each);
  }
}
async function request(
  path: string,
  method: string,
  headers: HeadersInit,
  body?: unknown
): Promise<Answer> {
  const response = await fetch(input.proxy + path, {
    method,
    headers: {
      ...Object.fromEntries(new Headers(headers)),
      ...(body === undefined ? {} : { "Content-Type": "application/json" }),
    },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    redirect: "manual",
    signal: AbortSignal.timeout(30_000),
  });
  const text = await response.text();
  let data: unknown = {};
  try {
    data = text === "" ? {} : JSON.parse(text);
  } catch {
    /* A non-JSON refusal is recorded by status, never by its body. */
  }
  await capture(data);
  return {
    status: response.status,
    data,
    challenge: response.headers.get("WWW-Authenticate") ?? "",
  };
}
async function person(method: string, path: string, body?: unknown): Promise<Answer> {
  return request(path, method, { Cookie: cookie, Origin: input.proxy }, body);
}
async function authenticated(
  credential: Credential,
  method: string,
  path: string,
  body?: unknown
): Promise<Answer> {
  if (typeof credential === "string")
    return request(path, method, { Authorization: `Bearer ${credential}` }, body);
  const token = await credential.token(AbortSignal.timeout(30_000));
  await keep(token.accessToken);
  const proof = await credential.key.proof({
    method,
    url: input.proxy + path,
    accessToken: token.accessToken,
  });
  await keep(proof);
  return request(path, method, { Authorization: `DPoP ${token.accessToken}`, DPoP: proof }, body);
}
async function stored() {
  const answer = await request("/__clients/tokens", "GET", {});
  need(answer.status === 200, "read-both-stored-token-collections");
  const rows = z.array(storedSchema).parse(answer.data);
  const agentTokens = rows.filter((row) => row.table === "agent_tokens");
  const agentReadTokens = rows.filter((row) => row.table === "agent_read_tokens");
  return {
    agent_tokens: agentTokens,
    agent_read_tokens: agentReadTokens,
    counts: { agent_tokens: agentTokens.length, agent_read_tokens: agentReadTokens.length },
  };
}
async function tokenLists() {
  const v1 = await person("GET", "/api/v1/me/agent-tokens");
  const v2 = await person("GET", "/api/v2/me/agent-tokens");
  const one = z.array(tokenSchema).parse(v1.data);
  const two = z.object({ items: z.array(tokenSchema), total: z.number() }).parse(v2.data);
  need(
    v1.status === 200 && v2.status === 200 && two.items.length === two.total,
    "read-both-real-token-api-lists"
  );
  const ordered = (rows: z.infer<typeof tokenSchema>[]) =>
    rows.slice().sort((a, b) => a.id.localeCompare(b.id));
  need(same(ordered(one), ordered(two.items)), "both-token-api-lists-agree");
  return { v1: ordered(one), v2: ordered(two.items) };
}
async function storedToken(
  id: string,
  expected: readonly string[],
  assertion: string,
  answer?: Answer,
  storedExpected: readonly string[] = expected
): Promise<boolean> {
  const [collections, lists] = await Promise.all([stored(), tokenLists()]);
  const rows = [...collections.agent_tokens, ...collections.agent_read_tokens].filter(
    (row) => row.id === id
  );
  const listed = lists.v1.filter((row) => row.id === id);
  const body = answer === undefined ? undefined : tokenSchema.safeParse(answer.data);
  const ok =
    rows.length === 1 &&
    exact(rows[0]?.scopes, storedExpected) &&
    listed.length === 1 &&
    exact(listed[0]?.scopes, expected) &&
    (answer === undefined ||
      (answer.status === 200 && body?.success === true && exact(body.data.scopes, expected)));
  record(assertion, ok, {
    status: answer?.status,
    stored_expected: storedExpected,
    returned_scopes: body?.success ? body.data.scopes : null,
    stored: rows,
    lists,
  });
  return ok;
}
async function listIssues() {
  const answer = await person("GET", "/api/v1/issues?project=CLNT&limit=200");
  const list = z.object({ issues: z.array(issueSchema), total: z.number() }).parse(answer.data);
  need(
    answer.status === 200 && list.total === list.issues.length,
    "read-whole-issue-list-after-operation"
  );
  return list.issues.slice().sort((a, b) => a.key.localeCompare(b.key));
}
async function counts() {
  const answer = await request("/__clients/counts", "GET", {});
  need(answer.status === 200, "read-durable-issue-link-event-graph-counts");
  return z.record(z.string(), z.number()).parse(answer.data);
}
async function snapshot() {
  return { issues: await listIssues(), counts: await counts() };
}
async function wires() {
  const answer = await request("/__clients/creates", "GET", {});
  need(answer.status === 200, "read-real-cli-wire-answers");
  return answer.data === null ? [] : z.array(wireSchema).parse(answer.data);
}
function refusal(answer: Answer) {
  const parsed = refusalSchema.safeParse(answer.data);
  const text = parsed.success
    ? `${parsed.data.error ?? ""} ${parsed.data.detail ?? ""} ${answer.challenge}`
    : "";
  return {
    status: answer.status,
    code: parsed.success ? (parsed.data.code ?? "") : "",
    names_p0: /\bp0\b/.test(text),
    names_issue_create: text.includes("issue-create"),
  };
}
type CreateOptions = { code?: string; extra?: Record<string, unknown>; proven?: boolean };
async function create(
  assertion: string,
  credential: Credential,
  version: string,
  session: string,
  want: number,
  { code = "", extra = {}, proven = false }: CreateOptions = {}
): Promise<void> {
  const before = await snapshot();
  const title = `Client proof ${assertion}`;
  const body = {
    project: "CLNT",
    title,
    force: true,
    actor: { kind: "session", id: session },
    ...extra,
  };
  const answer = await authenticated(credential, "POST", `/api/${version}/issues`, body);
  const after = await snapshot();
  const added = after.issues.filter((issue) => !before.issues.some((old) => old.key === issue.key));
  const wire = refusal(answer);
  let actorOK = false;
  let created: z.infer<typeof issueSchema> | undefined;
  const [addedIssue] = added;
  if (added.length === 1 && addedIssue) {
    // The list and the real single-issue read must name the same issue and recorded actor.
    const read = await person("GET", `/api/v1/issues/${addedIssue.key}`);
    const parsed = issueSchema.safeParse(read.data);
    created = parsed.success ? parsed.data : undefined;
    const actor = created?.created_by;
    actorOK =
      read.status === 200 &&
      created?.key === addedIssue.key &&
      actor?.kind === "session" &&
      actor.id === session &&
      actor.owner === input.person &&
      Boolean(actor.proven) === proven &&
      (!proven ||
        (actor.act?.session_proven === true && exact(actor.act.scopes, ["issue-create"])));
  }
  const ok =
    want === 201
      ? answer.status === 201 &&
        added.length === 1 &&
        added[0]?.title === title &&
        added[0]?.parent === (extra.parent ?? null) &&
        actorOK &&
        after.counts.issues === (before.counts.issues ?? 0) + 1 &&
        object(answer.data).key === added[0]?.key
      : answer.status === want &&
        wire.code === code &&
        same(before, after) &&
        (code !== "ISSUE_CREATE_SCOPE_REQUIRED" || wire.names_issue_create) &&
        (code !== "OAUTH_SCOPE_REQUIRED" || wire.names_p0);
  record(assertion, ok, {
    ...wire,
    expected_status: want,
    before_counts: before.counts,
    after_counts: after.counts,
    issues_after: after.issues,
    created,
    actor_ok: actorOK,
  });
}
async function mint(
  version: string,
  name: string,
  scopes: string[],
  assertion: string,
  storedExpected: readonly string[] = scopes
): Promise<Token | undefined> {
  const answer = await person("POST", `/api/${version}/me/agent-tokens`, { name, scopes });
  const parsed = mintedSchema.safeParse(answer.data);
  const ok = answer.status === 201 && parsed.success && exact(parsed.data.scopes, scopes);
  record(assertion, ok, {
    ...refusal(answer),
    id: parsed.success ? parsed.data.id : null,
    scopes: parsed.success ? parsed.data.scopes : null,
  });
  if (!parsed.success || answer.status !== 201) return undefined;
  await keep(parsed.data.token);
  await storedToken(parsed.data.id, scopes, `${assertion}-stored`, undefined, storedExpected);
  return parsed.data;
}
function env(session: string): Record<string, string> {
  return {
    PATH: process.env.PATH ?? "",
    HOME: input.private,
    TMPDIR: input.private,
    XDG_CONFIG_HOME: input.private,
    XDG_DATA_HOME: input.private,
    DISPATCH_URL: input.proxy,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: session,
  };
}
async function runCLI(
  args: string[],
  environment: Record<string, string>,
  approve?: (code: string) => Promise<void>,
  released = false
) {
  const command = released
    ? [input.oldCLI, ...args]
    : [process.execPath, join(input.cliRoot, "packages/envoy-client/bin/dispatch.ts"), ...args];
  const child = Bun.spawn(command, {
    cwd: input.private,
    env: environment,
    stdout: "pipe",
    stderr: "pipe",
  });
  let text = "";
  let codeSeen = false;
  let approval: Promise<void> | undefined;
  let approvalFailed = false;
  let expired = false;
  const timer = setTimeout(() => {
    expired = true;
    child.kill();
  }, 90_000);
  const read = async (stream: ReadableStream<Uint8Array>) => {
    const reader = stream.getReader();
    const decoder = new TextDecoder();
    for (;;) {
      const next = await reader.read();
      if (next.done) break;
      text += decoder.decode(next.value, { stream: true });
      const code = /and enter the code ([A-Z0-9]+-[A-Z0-9]+)/.exec(text)?.[1];
      if (approve && code && !codeSeen) {
        codeSeen = true;
        approval = keep(code)
          .then(() => approve(code))
          .catch(() => {
            approvalFailed = true;
            child.kill();
          });
      }
    }
  };
  try {
    const [exit] = await Promise.all([child.exited, read(child.stdout), read(child.stderr)]);
    await approval;
    return { exit, code_seen: codeSeen, approval_failed: approvalFailed, timed_out: expired };
  } finally {
    clearTimeout(timer);
    if (child.exitCode === null) {
      child.kill();
      await child.exited;
    }
  }
}
async function whoami(label: string, credential: Credential, expected: string[]) {
  const answer = await authenticated(credential, "GET", "/api/v1/whoami");
  const identity = z
    .object({
      kind: z.string(),
      login: z.string().optional(),
      owner: z.string().nullable().optional(),
      scopes: z.array(z.string()),
      session: z.string().nullable().optional(),
    })
    .parse(answer.data);
  const ok =
    answer.status === 200 &&
    (identity.kind === "user" ? identity.login : identity.owner) === input.person &&
    exact(identity.scopes, expected);
  record(label, ok, { status: answer.status, ...identity });
  return ok;
}
async function unrelated() {
  const answer = await person("GET", "/api/v1/projects");
  const parsed = z.array(z.object({ key: z.string() })).safeParse(answer.data);
  record(
    "clients-unrelated-public-project-read",
    answer.status === 200 &&
      parsed.success &&
      parsed.data.some((project) => project.key === "CLNT"),
    {
      status: answer.status,
      project_keys: parsed.success ? parsed.data.map((project) => project.key) : [],
    }
  );
}

async function seed() {
  const tokens: Token[] = [];
  for (const [name, scopes] of [
    ["old-empty", []],
    ["old-person", ["person"]],
    ["old-person-approve", ["person", "approve"]],
    ["old-p0", ["p0"]],
    ["old-all", ["person", "approve", "p0"]],
  ] as [string, string[]][]) {
    const token = await mint("v1", name, scopes, `producer-mint-${name}`);
    need(token, `producer-populates-${name}`);
    tokens.push(token);
  }
  await privateJSON("old-tokens.json", tokens);
  const project = await person("POST", "/api/v1/projects", {
    key: "CLNT",
    name: "Client proof",
    default_assignee: input.person,
  });
  need(project.status === 201, "producer-creates-public-project");
  const parent = await person("POST", "/api/v1/issues", {
    project: "CLNT",
    title: "Client proof ordinary parent",
    force: true,
    priority: 2,
  });
  const p0 = await person("POST", "/api/v1/issues", {
    project: "CLNT",
    title: "Client proof P0 parent",
    force: true,
    priority: 0,
  });
  need(parent.status === 201 && p0.status === 201, "producer-creates-real-parents");
  await privateJSON("parents.json", {
    normal: issueSchema.parse(parent.data).key,
    p0: issueSchema.parse(p0.data).key,
  });
  await unrelated();
}
async function oldCLI() {
  const tokens = z
    .array(mintedSchema)
    .parse(JSON.parse(await readFile(join(input.private, "old-tokens.json"), "utf8")));
  for (const token of tokens) {
    await keep(token.token);
    const storedScopes = expandedWriting(token.scopes);
    // The head keeps person only as a stored compatibility word; answers and lists omit it.
    const servedScopes = storedScopes.filter((scope) => scope !== "person");
    await storedToken(
      token.id,
      servedScopes,
      `old-cli-${token.name}-expanded-scopes`,
      undefined,
      storedScopes
    );
    await whoami(`old-cli-${token.name}-whoami`, token.token, servedScopes);
    const tokenFile = join(input.private, "old-cli-token");
    await writeFile(tokenFile, token.token, { mode: 0o600 });
    const before = await snapshot();
    const mark = (await wires()).length;
    const title = `Released CLI with ${token.name}`;
    const ran = await runCLI(
      ["issue", "--project", "CLNT", "--title", title, "--force"],
      { ...env("clients-released"), DISPATCH_TOKEN_FILE: tokenFile },
      undefined,
      true
    );
    const sent = (await wires()).slice(mark);
    const after = await snapshot();
    const added = after.issues.filter(
      (issue) => !before.issues.some((old) => old.key === issue.key)
    );
    const actor = added[0]?.created_by;
    record(
      `old-cli-${token.name}-creates-on-enforcement-off`,
      ran.exit === 0 &&
        sent.length === 1 &&
        sent[0]?.status === 201 &&
        sent[0]?.user_agent === "dispatch/21.115.0 (@sjawhar/pi-envoy)" &&
        added.length === 1 &&
        added[0]?.title === title &&
        actor?.kind === "session" &&
        actor.id === "clients-released" &&
        actor.owner === input.person &&
        !actor.proven &&
        after.counts.issues === (before.counts.issues ?? 0) + 1,
      {
        ...ran,
        wire: sent,
        before_counts: before.counts,
        after_counts: after.counts,
        issues_after: after.issues,
      }
    );
  }
  await unrelated();
}
async function screenshot(name: string, target: Locator): Promise<void> {
  const activePage = page;
  need(activePage, "browser-cookie-context-for-screenshot");
  // Capture controls only, never a token row's prefix, the one-time token panel or a typed code.
  // No trace, HAR, video, console stream, storage dump or failure-page capture is enabled.
  const image = await target.screenshot({
    animations: "disabled",
    mask: [
      activePage.locator("#machine-code"),
      activePage.locator("code, pre"),
      activePage.locator("td").filter({ hasText: /dsp_/ }),
    ],
  });
  const path = join(input.evidence, `${name}.png`);
  await writeFile(path, image, { mode: 0o644 });
  record(`safe-screenshot-${name}`, true, {
    file: `${name}.png`,
    controls_only: true,
    token_fields_masked: true,
  });
}
async function signIn() {
  const require = createRequire(new URL("../../packages/dispatch/package.json", import.meta.url));
  const { chromium }: { chromium: BrowserType } = require("@playwright/test");
  browser = await chromium.launch({
    executablePath: input.chromium,
    env: { ...process.env, TMPDIR: input.browserTmp },
  });
  context = await browser.newContext({
    baseURL: input.proxy,
    viewport: { width: 1280, height: 1000 },
  });
  page = await context.newPage();
  page.setDefaultTimeout(45_000);
  page.setDefaultNavigationTimeout(45_000);
  const start = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/auth/start"
  );
  const authorized = page.waitForResponse(
    (response) =>
      new URL(response.url()).origin === input.issuer &&
      new URL(response.url()).pathname === "/authorize"
  );
  const callback = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/auth/callback"
  );
  await page.goto("/auth/start?next=%2Fsettings");
  const [one, two, three] = await Promise.all([start, authorized, callback]);
  await page.getByRole("heading", { level: 1, name: "Settings", exact: true }).waitFor();
  for (const response of [one, two, three]) {
    const target = new URL(response.url());
    await keep(
      target.searchParams.get("code") ?? undefined,
      target.searchParams.get("state") ?? undefined
    );
  }
  const cookies = await context.cookies();
  await keep(...cookies.map((each) => each.value));
  cookie = cookies
    .filter((each) => each.name === "dsession")
    .map((each) => `${each.name}=${each.value}`)
    .join("; ");
  const identity = await person("GET", "/auth/whoami");
  const user = z.object({ kind: z.string(), login: z.string() }).safeParse(identity.data);
  const ok =
    one.status() === 302 &&
    two.status() === 302 &&
    three.status() === 302 &&
    new URL(page.url()).pathname === "/settings" &&
    cookie !== "" &&
    identity.status === 200 &&
    user.success &&
    user.data.kind === "user" &&
    user.data.login === input.person;
  record("browser-real-oidc-cookie-context", ok, {
    statuses: [one.status(), two.status(), three.status()],
    final_path: new URL(page.url()).pathname,
    identity: user.success ? user.data : null,
    browser_version: browser.version(),
  });
  need(ok, "browser-real-oidc-prerequisite");
}
async function consent() {
  const activePage = page;
  need(activePage, "browser-cookie-context-for-consent");
  const consentEnv = {
    ...env("clients-consented"),
    DISPATCH_TOKEN_BROKER: "1",
    [BROKER_URL_VAR]: input.broker,
    [IDENTITY_VAR]: IDENTITY_DEVICE_LOGIN,
    [DEVICE_LOGIN_FILE_VAR]: join(input.private, "client-login.json"),
  };
  let lookedUp: { status: number; requested: string[] } | undefined;
  let decided: { status: number; selected: string[]; state: string } | undefined;
  const ran = await runCLI(
    [
      "login",
      "--device",
      "--person",
      input.person,
      "--scope",
      "issue-create",
      "--reason",
      "Client permission proof",
    ],
    consentEnv,
    async (code) => {
      await activePage.goto("/credentials/machine");
      await activePage.getByLabel("Code shown on the machine").fill(code);
      const lookup = activePage.waitForResponse(
        (response) =>
          new URL(response.url()).pathname === "/api/v1/credential-requests/machine-lookup" &&
          response.request().method() === "POST"
      );
      await activePage.getByRole("button", { name: "Look up", exact: true }).click();
      const answer = await lookup;
      const data: unknown = await answer.json();
      await capture(data);
      const recordData = z
        .object({ record_id: z.string(), dispatch_scopes: z.array(z.string()) })
        .parse(data);
      lookedUp = { status: answer.status(), requested: recordData.dispatch_scopes };
      const choice = activePage.getByRole("checkbox", { name: "Create issues", exact: true });
      await choice.waitFor();
      const chosen = await choice.isChecked();
      const all = await activePage.getByRole("checkbox").count();
      record(
        "browser-consent-shows-only-requested-create-issues",
        chosen && all === 1 && exact(recordData.dispatch_scopes, ["issue-create"]),
        {
          requested_scopes: recordData.dispatch_scopes,
          checkbox_count: all,
          create_issues_checked: chosen,
        }
      );
      await screenshot(
        "machine-consent",
        activePage.locator("section").filter({
          has: activePage.getByRole("heading", { name: "Enter machine login code", exact: true }),
        })
      );
      const approving = activePage.waitForResponse(
        (response) =>
          new URL(response.url()).pathname ===
            `/api/v1/credential-requests/${recordData.record_id}/approve` &&
          response.request().method() === "POST"
      );
      await activePage.getByRole("button", { name: "Approve", exact: true }).click();
      const approved = await approving;
      const body: unknown = await approved.json();
      await capture(body);
      const selected = z
        .object({ scopes: z.array(z.string()) })
        .parse(approved.request().postDataJSON()).scopes;
      decided = {
        status: approved.status(),
        selected,
        state: z.object({ state: z.string() }).parse(body).state,
      };
    }
  );
  let client: BrokerTokenClient | undefined;
  let granted: { status: number; scopes: string[]; active: boolean; person: string } | undefined;
  if (ran.exit === 0 && !ran.approval_failed) {
    const login = object(
      JSON.parse(await readFile(join(input.private, "client-login.json"), "utf8"))
    );
    await keep(
      ...["key", "refresh_token", "access_token"].map((key) =>
        typeof login[key] === "string" ? (login[key] as string) : undefined
      )
    );
    const made = await brokerTokenClient(consentEnv, "clients-consented");
    need(made, "consented-real-broker-client");
    client = made.client;
    clients.push(client);
    const token = await client.token(AbortSignal.timeout(30_000), { waitForReady: true });
    await keep(token.accessToken);
    const response = await fetch(`${input.broker}/v1/oauth/introspect`, {
      method: "POST",
      headers: {
        Authorization: `Bearer ${input.apiToken}`,
        "Content-Type": "application/x-www-form-urlencoded",
      },
      body: new URLSearchParams({ token: token.accessToken }),
      signal: AbortSignal.timeout(30_000),
    });
    const body = z
      .object({ scope: z.string().optional(), active: z.boolean(), person: z.string().optional() })
      .parse(await response.json());
    granted = {
      status: response.status,
      scopes: body.scope?.split(" ").filter(Boolean) ?? [],
      active: body.active,
      person: body.person ?? "",
    };
  }
  record(
    "cli-consent-grants-exactly-issue-create",
    ran.exit === 0 &&
      ran.code_seen &&
      !ran.approval_failed &&
      lookedUp?.status === 200 &&
      exact(lookedUp.requested, ["issue-create"]) &&
      decided?.status === 200 &&
      decided.state === "approved" &&
      exact(decided.selected, ["issue-create"]) &&
      granted?.status === 200 &&
      granted.active &&
      granted.person === input.person &&
      exact(granted.scopes, ["issue-create"]),
    { cli: ran, lookup: lookedUp, approval: decided, introspection: granted }
  );
  if (client) {
    await whoami("consented-issue-create-only-whoami", client, ["issue-create"]);
    for (const version of ["v1", "v2"])
      await create(`consented-${version}-creates-once`, client, version, "clients-consented", 201, {
        proven: true,
      });
  }
}
async function tokenSequence(version: string) {
  const token = await mint(
    version,
    `API ${version}`,
    ["issue-create"],
    `api-${version}-mint-issue-create-only`
  );
  need(token, `api-${version}-real-mint-prerequisite`);
  await whoami(`api-${version}-issue-create-only-whoami`, token.token, ["issue-create"]);
  for (const issueVersion of ["v1", "v2"])
    await create(
      `api-${version}-initial-${issueVersion}-creates-once`,
      token.token,
      issueVersion,
      `clients-api-${version}`,
      201
    );
  const removed = await person("PATCH", `/api/${version}/me/agent-tokens/${token.id}`, {
    scopes: [],
  });
  await storedToken(token.id, [], `api-${version}-remove-stored`, removed);
  for (const issueVersion of ["v1", "v2"])
    await create(
      `api-${version}-removed-${issueVersion}-refuses`,
      token.token,
      issueVersion,
      `clients-api-${version}`,
      403,
      { code: "ISSUE_CREATE_SCOPE_REQUIRED" }
    );
  const restored = await person("PATCH", `/api/${version}/me/agent-tokens/${token.id}`, {
    scopes: ["issue-create"],
  });
  await storedToken(token.id, ["issue-create"], `api-${version}-restore-stored`, restored);
  for (const issueVersion of ["v1", "v2"])
    await create(
      `api-${version}-restored-${issueVersion}-creates-once`,
      token.token,
      issueVersion,
      `clients-api-${version}`,
      201
    );
}
async function settings() {
  need(page, "browser-cookie-context-for-settings");
  const token = await mint(
    "v1",
    "Settings preservation",
    ["issue-create"],
    "settings-mint-issue-create-only"
  );
  need(token, "settings-real-token-prerequisite");
  await page.goto("/settings");
  const createName = "Create issues (Settings preservation)";
  const createBox = page.getByRole("checkbox", { name: createName, exact: true });
  const messagesName = "Messages (Settings preservation)";
  await page.getByRole("checkbox", { name: createName, exact: true, checked: true }).waitFor();
  await page.getByRole("checkbox", { name: messagesName, exact: true, checked: false }).waitFor();
  const cell = page.getByRole("cell").filter({ has: createBox });
  await screenshot("settings-before", cell);
  // The closure below loses need()'s narrowing of the module's page; this const keeps it.
  const settingsPage = page;
  const toggle = async (
    box: string,
    ticked: boolean,
    expected: readonly string[],
    name: string
  ) => {
    // A box already in the state the click should reach would be ticked the other way; the
    // step records its failure instead, so the steps after it still run.
    if (
      (await settingsPage.getByRole("checkbox", { name: box, exact: true }).isChecked()) === ticked
    ) {
      record(`settings-${name}-real-patch`, false, { already_checked: ticked });
      return;
    }
    const response = settingsPage.waitForResponse(
      (answer) =>
        new URL(answer.url()).pathname === `/api/v1/me/agent-tokens/${token.id}` &&
        answer.request().method() === "PATCH"
    );
    // The box is controlled by the saved token: it shows the new state only once the PATCH
    // answers, so the click is a person's real click and the wait below reads the saved state.
    await settingsPage.getByRole("checkbox", { name: box, exact: true, checked: !ticked }).click();
    const answered = await response;
    const data: unknown = await answered.json();
    await capture(data);
    const sent = z.object({ scopes: z.array(z.string()) }).parse(answered.request().postDataJSON());
    const parsed = tokenSchema.safeParse(data);
    // A save that drops the clicked scope never shows the box in its new state; the bound
    // records that as this step's failure rather than stopping the steps after it.
    const settled = await settingsPage
      .getByRole("checkbox", { name: box, exact: true, checked: ticked })
      .and(settingsPage.locator(':not([aria-disabled="true"])'))
      .waitFor({ timeout: 15_000 })
      .then(
        () => true,
        () => false
      );
    const createChecked = await createBox.isChecked();
    record(
      `settings-${name}-real-patch`,
      answered.status() === 200 &&
        exact(sent.scopes, expected) &&
        parsed.success &&
        exact(parsed.data.scopes, expected) &&
        settled &&
        createChecked === expected.includes("issue-create"),
      {
        status: answered.status(),
        sent_scopes: sent.scopes,
        returned_scopes: parsed.success ? parsed.data.scopes : null,
        settled,
        create_issues_checked: createChecked,
      }
    );
    await storedToken(token.id, [...expected], `settings-${name}-stored`, {
      status: answered.status(),
      data,
      challenge: "",
    });
    await screenshot(`settings-${name}`, cell);
  };
  await toggle(messagesName, true, ["messages", "issue-create"], "tick-messages");
  await toggle(messagesName, false, ["issue-create"], "untick-messages");
  await toggle(createName, false, [], "untick-create");
  for (const version of ["v1", "v2"])
    await create(
      `settings-unticked-${version}-refuses`,
      token.token,
      version,
      "clients-settings",
      403,
      {
        code: "ISSUE_CREATE_SCOPE_REQUIRED",
      }
    );
  await toggle(createName, true, ["issue-create"], "retick-create");
  await whoami("settings-final-issue-create-only-whoami", token.token, ["issue-create"]);
  for (const version of ["v1", "v2"])
    await create(
      `settings-final-${version}-creates-once`,
      token.token,
      version,
      "clients-settings",
      201
    );
}
async function invalidMint(version: string) {
  const before = await stored();
  const answer = await person("POST", `/api/${version}/me/agent-tokens`, {
    name: `Invalid ${version}`,
    scopes: ["read", "issue-create"],
  });
  const after = await stored();
  const lists = await tokenLists();
  const wire = refusal(answer);
  record(
    `api-${version}-read-plus-issue-create-refuses`,
    answer.status === 400 && wire.code === "TOKEN_SCOPES_INPUT" && same(before, after),
    { ...wire, before, after, lists }
  );
}
async function boundaries() {
  const token = await mint(
    "v1",
    "Boundary writer",
    ["issue-create"],
    "boundary-mint-issue-create-only"
  );
  need(token, "boundary-real-token-prerequisite");
  await whoami("boundary-issue-create-only-whoami", token.token, ["issue-create"]);
  for (const version of ["v1", "v2"]) {
    await create(
      `issue-create-only-${version}-p0-refuses`,
      token.token,
      version,
      "clients-boundaries",
      403,
      { code: "OAUTH_SCOPE_REQUIRED", extra: { priority: 0 } }
    );
    const before = await stored();
    const answer = await authenticated(token.token, "POST", `/api/${version}/me/agent-tokens`, {
      name: `Forbidden delegation ${version}`,
      scopes: ["issue-create"],
    });
    const after = await stored();
    record(
      `issue-create-only-${version}-mint-refuses`,
      answer.status === 403 && same(before, after),
      { ...refusal(answer), before, after, lists: await tokenLists() }
    );
  }
  const parents = z
    .object({ normal: z.string(), p0: z.string() })
    .parse(JSON.parse(await readFile(join(input.private, "parents.json"), "utf8")));
  for (const version of ["v1", "v2"]) {
    await create(
      `issue-create-only-${version}-ordinary-child`,
      token.token,
      version,
      "clients-boundaries",
      201,
      { extra: { parent: parents.normal } }
    );
    await create(
      `issue-create-only-${version}-p0-parent-refuses`,
      token.token,
      version,
      "clients-boundaries",
      403,
      { code: "OAUTH_SCOPE_REQUIRED", extra: { parent: parents.p0 } }
    );
    await create(
      `issue-create-only-${version}-missing-project-refuses`,
      token.token,
      version,
      "clients-boundaries",
      404,
      { code: "NOT_FOUND", extra: { project: "ABSENT" } }
    );
  }
}
async function readOnly() {
  const scopes = ["read", ...RESOURCE_SCOPES];
  // The read trigger stores person beside every resource scope for the earlier build.
  const token = await mint("v1", "Personal read only", scopes, "mint-read-plus-resources", [
    ...scopes,
    "person",
  ]);
  need(token, "read-only-real-token-prerequisite");
  await whoami("read-plus-resources-whoami", token.token, scopes);
  for (const version of ["v1", "v2"])
    await create(
      `read-plus-resources-${version}-write-refuses`,
      token.token,
      version,
      "clients-read-only",
      403,
      { code: "READ_ONLY_TOKEN" }
    );
}

try {
  input = configSchema.parse(await Bun.stdin.json());
  for (const secret of z
    .array(z.string())
    .parse(JSON.parse(await readFile(join(input.private, "secrets.json"), "utf8"))))
    secrets.add(secret);
  cookie = input.cookie;
  await keep(
    input.apiToken,
    input.cookie,
    ...input.cookie.split(";").map((each) => each.slice(each.indexOf("=") + 1))
  );
  const mode = process.argv[2];
  if (mode === "seed") await section("producer-seed", seed);
  else if (mode === "old-cli") await section("released-cli", oldCLI);
  else if (mode === "clients") {
    await section("browser-sign-in", signIn);
    await section("browser-cli-consent", consent);
    for (const version of ["v1", "v2"])
      await section(`api-${version}-mint-remove-restore`, () => tokenSequence(version));
    await section("browser-settings", settings);
    for (const version of ["v1", "v2"])
      await section(`api-${version}-invalid-mint`, () => invalidMint(version));
    await section("authority-boundaries", boundaries);
    await section("read-only-fence", readOnly);
    await section("unrelated-read", unrelated);
  } else need(false, "known-client-driver-mode");
} catch (error) {
  record(`${stage}-completed`, false, { error: failure(error) });
} finally {
  for (const client of clients) client.close();
  try {
    await context?.close();
    await browser?.close();
  } catch {
    record("browser-private-cleanup", false);
  }
}
process.exitCode = failures === 0 ? 0 : 1;
