// Standalone driver for force_start_stack_live_test.go. No Playwright reset fixture.
// Input and credential files are private. Only the allowlisted evidence reaches out/.
import { execFile } from "node:child_process";
import { randomUUID } from "node:crypto";
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises";
import { request as httpRequest } from "node:http";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { promisify } from "node:util";
import { type Browser, chromium, expect } from "@playwright/test";
import { z } from "zod";
import { finishDeviceLogin, startDeviceLogin } from "../../packages/cipher-client/src/device-login";
import { dpopKeyOf } from "../../packages/cipher-client/src/dpop";
import { openIssueDetails } from "../../packages/dispatch/e2e/issue-details";
import { withIssuePage } from "../../packages/dispatch/e2e/issue-page-option";
import { fileTokenCredential } from "../../packages/envoy-client/src/file-token-credential";

const exec = promisify(execFile);
interface Config {
  url: string;
  broker: string;
  owner: string;
  private: string;
  out: string;
  root: string;
  legion: string;
  browser: string;
  sharedFile: string;
  podFile: string;
}
interface Credential {
  kind: "cookie" | "personal_token" | "broker_token" | "shared" | "pod";
  cookie?: string;
  token?: string;
  tokenFile?: string;
  keyFile?: string;
  owner: string;
  id?: string;
  name?: string;
  session?: string;
}
interface Order {
  op: string;
  as?: string;
  name?: string;
  login?: string;
  scopes?: string[];
  method?: string;
  path?: string;
  body?: unknown;
  issue?: string;
  key?: string;
  state?: string;
  code?: string;
  visible?: boolean;
  click?: boolean;
  conversation?: boolean;
  newPage?: boolean;
}
const ConfigSchema = z.object({
  url: z.url(),
  broker: z.url(),
  owner: z.string(),
  private: z.string(),
  out: z.string(),
  root: z.string(),
  legion: z.string(),
  browser: z.string(),
  sharedFile: z.string(),
  podFile: z.string(),
});
const OrderSchema = z.object({
  op: z.string(),
  as: z.string().optional(),
  name: z.string().optional(),
  login: z.string().optional(),
  scopes: z.array(z.string()).optional(),
  method: z.string().optional(),
  path: z.string().optional(),
  body: z.unknown().optional(),
  issue: z.string().optional(),
  key: z.string().optional(),
  state: z.string().optional(),
  code: z.string().optional(),
  visible: z.boolean().optional(),
  click: z.boolean().optional(),
  conversation: z.boolean().optional(),
  newPage: z.boolean().optional(),
});
const object = (value: unknown) => z.record(z.string(), z.unknown()).parse(value);
interface HTTPAnswer {
  status: number;
  body: Record<string, unknown>;
}
const config: Config = ConfigSchema.parse(JSON.parse(await readFile(process.argv[2]!, "utf8")));
if (
  resolve(config.private) === resolve(config.out) ||
  resolve(config.private).startsWith(`${resolve(config.out)}/`)
)
  throw new Error("private directory must not be uploaded");
await mkdir(config.out, { recursive: true });
await mkdir(config.private, { recursive: true, mode: 0o700 });
const credentials = new Map<string, Credential>();
const secrets = new Set<string>();
const pending = new Map<string, Promise<unknown>>();
const controllers = new Map<string, AbortController>();
let browser: Browser | undefined;
let serial = 0;
let failure = "standalone driver response";
function safe(text: string): string {
  if ([...secrets].some((secret) => secret.length > 3 && text.includes(secret)))
    throw new Error("credential appeared in evidence; output withheld");
  if (/-----BEGIN [A-Z ]*PRIVATE KEY/.test(text))
    throw new Error("private key appeared in evidence; output withheld");
  return text;
}
// A faulty credential endpoint must still fail without printing its credential.
// Keep the field names so audit-field assertions can reject a faulty response.
function publicValue(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(publicValue);
  if (value === null || typeof value !== "object") return value;
  return Object.fromEntries(
    Object.entries(value).map(([name, field]) => {
      if (
        /^(token|access_token|refresh_token|token_hash|private_key|cookie)$/.test(name) &&
        typeof field === "string"
      ) {
        secrets.add(field);
        return [name, "[withheld]"];
      }
      return [name, publicValue(field)];
    })
  );
}
async function evidence(name: string, value: unknown) {
  await writeFile(join(config.out, name), `${safe(JSON.stringify(value, null, 2))}\n`);
}
function credential(name = "owner"): Credential {
  const found = credentials.get(name);
  if (!found) throw new Error(`unknown test credential ${name}`);
  return found;
}
async function headers(
  c: Credential,
  method: string,
  url: string
): Promise<Record<string, string>> {
  if (c.kind === "cookie") return { Cookie: c.cookie!, Origin: new URL(config.url).origin };
  if (c.kind === "broker_token") {
    // Reuse the actual CLI's file credential. Every request gets its own method/URL proof.
    return {
      ...(await fileTokenCredential(
        { tokenFile: c.tokenFile!, keyFile: c.keyFile! },
        config.url
      ).headers(method, url)),
    };
  }
  return { Authorization: `Bearer ${c.token}` };
}
async function request(order: Order, signal?: AbortSignal): Promise<HTTPAnswer> {
  const method = order.method ?? "GET";
  const url = config.url + order.path;
  const c = credential(order.as);
  const h = await headers(c, method, url);
  if (order.body !== undefined) h["Content-Type"] = "application/json";
  if (method !== "GET" && method !== "HEAD") h["Idempotency-Key"] = order.key ?? randomUUID();
  const encoded = order.body === undefined ? undefined : JSON.stringify(order.body);
  if (encoded !== undefined) h["Content-Length"] = String(Buffer.byteLength(encoded));
  const { promise, resolve: done } = Promise.withResolvers<{ status: number; text: string }>();
  const req = httpRequest(url, { method, headers: h, signal }, (res) => {
    const chunks: Buffer[] = [];
    res.on("data", (chunk: Buffer) => chunks.push(chunk));
    res.on("end", () =>
      done({ status: res.statusCode ?? 0, text: Buffer.concat(chunks).toString("utf8") })
    );
    res.on("error", () => done({ status: 0, text: JSON.stringify({ transport_error: true }) }));
  });
  req.on("error", () =>
    done({
      status: 0,
      text: JSON.stringify({ disconnected: signal?.aborted === true, transport_error: true }),
    })
  );
  req.end(encoded);
  const answer = await promise;
  let parsed: unknown;
  try {
    parsed = JSON.parse(answer.text);
  } catch {
    parsed = { text: answer.text };
  }
  const body = Array.isArray(parsed) ? { items: parsed } : object(parsed);
  const nested = body.request === undefined ? undefined : object(body.request);
  await appendFile(
    join(config.out, "http-trace.ndjson"),
    `${JSON.stringify({ at: new Date().toISOString(), as: order.as ?? "owner", kind: c.kind, method, path: new URL(url).pathname, status: answer.status, state: body.state, code: body.code, request_id: body.request_id ?? nested?.request_id })}\n`
  );
  if (
    new URL(url).pathname.includes("/force-start-requests") ||
    new URL(url).pathname === "/api/v2/force-start-grants"
  ) {
    await evidence(`${++serial}-api-${order.as ?? "owner"}-${method}.json`, {
      method,
      path: new URL(url).pathname,
      status: answer.status,
      body: publicValue(body),
    });
  }
  return { status: answer.status, body };
}
async function signIn(name: string, login: string) {
  const response = await fetch(
    `${config.url}/auth/_dev/signin?login=${encodeURIComponent(login)}`,
    { redirect: "manual" }
  );
  const cookie = response.headers
    .getSetCookie()
    .find((value) => value.startsWith("dsession="))
    ?.split(";")[0];
  if (response.status !== 302 || !cookie) throw new Error("real dev sign-in issued no cookie");
  secrets.add(cookie);
  secrets.add(cookie.split("=").slice(1).join("="));
  credentials.set(name, { kind: "cookie", cookie, owner: login });
  return { owner: login, kind: "cookie" };
}
async function mint(order: Order) {
  const answer = await request({
    op: "request",
    as: order.as,
    method: "POST",
    path: "/api/v1/me/agent-tokens",
    body: { name: order.name, ...(order.scopes === undefined ? {} : { scopes: order.scopes }) },
  });
  if (answer.status !== 201) return answer;
  const token = z.string().min(1).parse(answer.body.token);
  if (!token) throw new Error("real mint issued no token");
  secrets.add(token);
  const tokenFile = join(config.private, `${order.name!}.token`);
  await writeFile(tokenFile, `${token}\n`, { mode: 0o600 });
  const c: Credential = {
    kind: "personal_token",
    token,
    tokenFile,
    owner: credential(order.as).owner,
    id: z.string().parse(answer.body.id),
    name: z.string().parse(answer.body.name),
  };
  credentials.set(order.name!, c);
  return {
    status: answer.status,
    body: { id: c.id, name: c.name, owner: c.owner, kind: c.kind, scopes: answer.body.scopes },
  };
}
async function brokerSignIn(order: Order) {
  const scopes = order.scopes ?? ["force-start"];
  const started = await startDeviceLogin({
    brokerUrl: config.broker,
    person: config.owner,
    host: "force-start-proof",
    dispatchScopes: scopes,
    reason: "isolated acceptance",
  });
  secrets.add(started.deviceCode);
  secrets.add(started.userCode);
  const looked = await request({
    op: "request",
    as: "owner",
    method: "POST",
    path: "/api/v1/credential-requests/machine-lookup",
    body: { code: started.userCode },
  });
  const id = z.string().parse(looked.body.record_id ?? object(looked.body.record).record_id);
  if (looked.status !== 200 || !id) throw new Error("real Dispatch did not find the sign-in");
  const approved = await request({
    op: "request",
    as: "owner",
    method: "POST",
    path: `/api/v1/credential-requests/${id}/approve`,
    body: { code: started.userCode, scopes },
  });
  if (approved.status !== 200)
    throw new Error("configured owner could not consent the broker sign-in");
  const login = await finishDeviceLogin(started, {
    path: join(config.private, `${order.name!}.login`),
  });
  secrets.add(login.accessToken);
  secrets.add(login.refreshToken);
  const key = dpopKeyOf(login.key, "acceptance key");
  const session = `force-proof-${randomUUID()}`;
  const url = `${config.broker}/v1/oauth/token`;
  const form = new URLSearchParams({
    grant_type: "urn:ietf:params:oauth:grant-type:token-exchange",
    client_id: "dispatch-token-exchange",
    subject_token: login.accessToken,
    subject_token_type: "urn:ietf:params:oauth:token-type:access_token",
    session,
    launcher_credential: "false",
  });
  const response = await fetch(url, {
    method: "POST",
    headers: {
      "Content-Type": "application/x-www-form-urlencoded",
      DPoP: await key.proof({ method: "POST", url }),
    },
    body: form,
  });
  const traded = z.object({ access_token: z.string().min(1) }).parse(await response.json());
  if (response.status !== 200 || !traded.access_token)
    throw new Error("real broker refused the consented session trade");
  secrets.add(traded.access_token);
  const tokenFile = join(config.private, `${order.name!}.token`);
  const keyFile = join(config.private, `${order.name!}.pem`);
  await writeFile(tokenFile, `${traded.access_token}\n`, { mode: 0o600 });
  await writeFile(keyFile, login.key.export({ type: "pkcs8", format: "pem" }), { mode: 0o600 });
  credentials.set(order.name!, {
    kind: "broker_token",
    token: traded.access_token,
    tokenFile,
    keyFile,
    owner: config.owner,
    session,
  });
  return { kind: "broker_token", owner: config.owner, session, scopes };
}
async function refuseConsent(order: Order) {
  const started = await startDeviceLogin({
    brokerUrl: config.broker,
    person: credential(order.as).owner,
    host: "force-start-denied-consent",
    dispatchScopes: ["force-start"],
  });
  secrets.add(started.deviceCode);
  secrets.add(started.userCode);
  const looked = await request({
    op: "request",
    as: order.as,
    method: "POST",
    path: "/api/v1/credential-requests/machine-lookup",
    body: { code: started.userCode },
  });
  if (looked.status !== 200) throw new Error("real pending consent lookup failed");
  const id = z.string().parse(looked.body.record_id ?? object(looked.body.record).record_id);
  const answer = await request({
    op: "request",
    as: order.as,
    method: "POST",
    path: `/api/v1/credential-requests/${id}/approve`,
    body: { code: started.userCode, scopes: ["force-start"] },
  });
  await evidence(`${++serial}-consent-${order.as}.json`, {
    status: answer.status,
    body: publicValue(answer.body),
  });
  return answer;
}
async function command(order: Order) {
  const c = credential(order.as);
  if (c.kind === "cookie") throw new Error("neither command presents cookies");
  const home = join(config.private, `home-${order.as}`);
  await mkdir(home, { recursive: true, mode: 0o700 });
  const env: Record<string, string> = {
    HOME: home,
    PATH: process.env.PATH!,
    TMPDIR: process.env.TMPDIR!,
    DISPATCH_URL: config.url,
    DISPATCH_SESSION_ID: "force-cli-named-session",
    DISPATCH_HOST: "omp",
  };
  if (c.kind === "broker_token") {
    env.DISPATCH_BROKER_TOKEN_FILE = c.tokenFile!;
    env.DISPATCH_BROKER_DPOP_KEY_FILE = c.keyFile!;
  } else env.DISPATCH_TOKEN_FILE = c.tokenFile!;
  const args =
    order.op === "dispatch"
      ? [
          join(config.root, "packages/envoy-client/bin/dispatch.ts"),
          "force-start",
          "--issue",
          order.issue!,
        ]
      : ["issue", "force-start", order.issue!];
  const binary = order.op === "dispatch" ? "bun" : config.legion;
  let code = 0,
    stdout = "",
    stderr = "";
  try {
    ({ stdout, stderr } = await exec(binary, args, { cwd: home, env, maxBuffer: 1 << 20 }));
  } catch (error: unknown) {
    const failed = z
      .object({ code: z.number(), stdout: z.string().optional(), stderr: z.string().optional() })
      .parse(error);
    code = failed.code;
    stdout = failed.stdout ?? "";
    stderr = failed.stderr ?? "";
  }
  const answer = {
    command: order.op,
    issue: order.issue,
    as: order.as,
    code,
    stdout: safe(stdout),
    stderr: safe(stderr),
  };
  await evidence(`${++serial}-${order.op}-${order.as}-${order.issue}.json`, answer);
  return answer;
}
async function browserCase(order: Order) {
  browser ??= await chromium.launch({
    executablePath: config.browser,
    headless: true,
    args: ["--no-sandbox"],
  });
  const c = credential(order.as);
  const context = await browser.newContext({
    baseURL: config.url,
    viewport: { width: 1440, height: 1000 },
    serviceWorkers: "block",
  });
  // Cookie paths isolate shell authentication from every /api request.
  // Playwright cannot override Cookie with route.continue, so do not rely on that.
  const shell = credential("owner");
  const cookie = (c.kind === "cookie" ? c.cookie : shell.cookie)!;
  const value = cookie.slice(cookie.indexOf("=") + 1);
  if (c.kind === "cookie") {
    await context.addCookies([
      { name: "dsession", value, url: config.url, httpOnly: true, sameSite: "Lax" },
    ]);
  } else {
    await context.addCookies(
      ["/issues", "/auth", "/ws"].map((path) => ({
        name: "dsession",
        value,
        domain: new URL(config.url).hostname,
        path,
        httpOnly: true,
        sameSite: "Lax" as const,
      }))
    );
  }
  if (order.newPage) await withIssuePage(context, c.kind === "cookie" ? c.owner : shell.owner);
  const trace: unknown[] = [];
  let scopeSeen = false;
  await context.route("**/api/**", async (route) => {
    const req = route.request();
    const h = { ...req.headers() };
    if (c.kind !== "cookie") {
      if (req.headers().cookie !== undefined)
        throw new Error("shell cookie reached an agent API request");
      delete h.cookie;
      delete h.authorization;
      delete h.dpop;
      Object.assign(h, await headers(c, req.method(), req.url()));
    }
    // Continue the real request. Never fulfill a synthetic operation or scope answer.
    await route.continue({ headers: h });
  });
  context.on("response", (response) => {
    const req = response.request();
    const path = new URL(req.url()).pathname;
    if (path === "/api/v1/whoami" && response.status() === 200) scopeSeen = true;
    if (path.startsWith("/api/"))
      trace.push({ method: req.method(), path, status: response.status() });
  });
  const page = await context.newPage();
  const prefix = `${++serial}-page-${order.as}-${order.issue}-${order.newPage ? "outline" : "classic"}${order.conversation ? "-conversation" : ""}`;
  try {
    const scope = page.waitForResponse(
      (response) => new URL(response.url()).pathname === "/api/v1/whoami"
    );
    await page.goto(`/issues/${order.issue}${order.conversation ? "/conversation" : ""}`);
    await expect
      .poll(() => scopeSeen, { message: "actual scope endpoint answered", timeout: 60_000 })
      .toBe(true);
    const scopeResponse = await scope;
    const scopes = z
      .object({ scopes: z.array(z.string()) })
      .parse(await scopeResponse.json()).scopes;
    expect(
      scopes.includes("force-start") && !scopes.includes("read"),
      "actual credential scope endpoint"
    ).toBe(order.visible);
    await scopeResponse.finished();
    if (order.newPage) {
      await expect(page.getByTestId("issue-column")).toBeVisible();
      await expect(page.locator("[data-issue-page]")).toHaveCount(1);
      await page.keyboard.press("Shift+M");
      await expect(page.getByTestId("desktop-margin-shell")).toBeVisible();
    } else {
      await openIssueDetails(page);
      await expect(page.locator("[data-issue-page]")).toHaveCount(0);
    }
    failure = "browser scoped control visibility";
    const control = page.getByRole("button", { name: `Force start ${order.issue}`, exact: true });
    if (order.visible) await expect(control).toBeVisible();
    else await expect(control).toHaveCount(0);
    await page.screenshot({ path: join(config.out, `${prefix}-desktop.png`), fullPage: true });
    await page.setViewportSize({ width: 390, height: 844 });
    if (order.newPage)
      await expect(page.getByRole("dialog", { name: "Details", exact: true })).toBeVisible();
    if (order.visible) await expect(control).toBeVisible();
    else await expect(control).toHaveCount(0);
    await page.screenshot({ path: join(config.out, `${prefix}-phone.png`), fullPage: true });
    let result: Record<string, unknown> = {},
      status: number | undefined;
    if (order.click) {
      const answer = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v2/issues/${order.issue}/force-start-requests`,
        { timeout: 90_000 }
      );
      await control.click();
      const response = await answer;
      status = response.status();
      result = object(await response.json());
      if (order.state) {
        failure = "browser displayed daemon result";
        expect(result.state, "browser real daemon result").toBe(order.state);
        const displayed = page
          .getByRole("status")
          .filter({ hasText: z.string().parse(result.request_id) });
        await expect(displayed).toContainText(
          order.state === "started" ? "Started." : z.string().parse(result.code)
        );
      }
      if (order.code) {
        failure = "browser named prerequisite refusal";
        expect(result.code, failure).toBe(order.code);
        if (!order.state)
          await expect(
            page
              .getByRole("alert")
              .filter({ hasText: z.string().parse(result.error ?? result.message) })
          ).toBeVisible();
      }
      await page.screenshot({
        path: join(config.out, `${prefix}-result-phone.png`),
        fullPage: true,
      });
      await page.setViewportSize({ width: 1440, height: 1000 });
      await page.screenshot({
        path: join(config.out, `${prefix}-result-desktop.png`),
        fullPage: true,
      });
    }
    if (order.click) await evidence(`${prefix}-result.json`, { status, body: publicValue(result) });
    await evidence(`${prefix}-http.json`, trace);
    return { status, body: result, scopeSeen };
  } finally {
    await evidence(`${prefix}-http.json`, trace);
    await context.close();
  }
}
async function act(order: Order): Promise<unknown> {
  switch (order.op) {
    case "import-broker": {
      const token = (await readFile(order.path!, "utf8")).trim();
      secrets.add(token);
      credentials.set(order.name!, {
        kind: "broker_token",
        token,
        tokenFile: order.path!,
        keyFile: order.key!,
        owner: config.owner,
        session: order.login!,
      });
      return { kind: "broker_token", owner: config.owner, session: order.login };
    }
    case "begin-dispatch":
    case "begin-legion":
      pending.set(order.name!, command({ ...order, op: order.op.slice("begin-".length) }));
      return { begun: true };
    case "signin":
      return signIn(order.name!, order.login!);
    case "mint":
      return mint(order);
    case "broker":
      return brokerSignIn(order);
    case "consent":
      return refuseConsent(order);
    case "request":
      return request(order);
    case "dispatch":
    case "legion":
      return command(order);
    case "browser":
      return browserCase(order);
    case "begin": {
      const controller = new AbortController();
      controllers.set(order.name!, controller);
      pending.set(order.name!, request({ ...order, op: "request" }, controller.signal));
      return { begun: true };
    }
    case "disconnect": {
      controllers.get(order.name!)?.abort();
      return await pending.get(order.name!);
    }
    case "end":
      return await pending.get(order.name!);
    case "close":
      await browser?.close();
      return { closed: true };
    default:
      throw new Error("unknown driver order");
  }
}
await signIn("owner", config.owner);
await signIn("nonholder", "nonholder@example.com");
for (const [name, file, kind] of [
  ["shared", config.sharedFile, "shared"],
  ["pod", config.podFile, "pod"],
] as const) {
  const token = (await readFile(file, "utf8")).trim();
  secrets.add(token);
  credentials.set(name, { kind, token, tokenFile: file, owner: config.owner });
}
process.stdout.write(`${JSON.stringify({ ready: true })}\n`);
for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
  try {
    const order: Order = OrderSchema.parse(JSON.parse(line));
    failure = `${order.op}: real credential or consumer-visible assertion`;
    const result = await act(order);
    process.stdout.write(`${safe(JSON.stringify({ ok: true, result: publicValue(result) }))}\n`);
    if (order.op === "close") break;
  } catch {
    // Errors can include HTTP headers or subprocess environment. Keep those private.
    process.stdout.write(`${JSON.stringify({ ok: false, error: failure })}\n`);
    process.exitCode = 1;
    break;
  }
}
await browser?.close();
