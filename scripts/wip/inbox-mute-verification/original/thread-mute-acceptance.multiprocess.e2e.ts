import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { baseUrl, createIssue, createProject } from "./api";
import { setLiveSessions } from "./agents";
import { stackValue } from "./harness-ports";
import {
  apiPinCookie, entryChunkOf, harnessProcessCount, pagePinCookie, pinnedTo,
  responseAttributionHeader, webDistOf, type DispatchProcess,
} from "./harness-processes";
import { pressDone } from "./inbox-filter";
import { inboxRow } from "./inbox-pane";
import { expectInboxCount, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { openPsql, sql } from "./psql";
import { sqlLiteral } from "./seed";
import { settlesWithin } from "./settled";
import { expect, test, type APIResponse, type Request, type Response } from "./test";
import { signIn } from "./users";

const mode = "active-prepared";
const mute = "/api/v2/me/inbox/mute";
const dismiss = "/api/v1/me/inbox/dismiss";
const replies = "/api/v1/me/replies";
const plan = JSON.parse(readFileSync("/work/in/run-plan.json", "utf8"));
const enabled = plan.a.commit;
const prepared = plan.b.commit;
const transportBudgetMs = 7_500;

type Write = { key: string; body: string };
type Mark = { muted: boolean; dismissed_at: string | null; unread: boolean; version: number; read_through: string };
type KeyRow = { status: number; attempt: number; committed: boolean; method: string; path: string };

function receipt(event: string, fields: object) {
  console.log(`THREAD_MUTE ${JSON.stringify({ event, ...fields })}`);
}

function unknown(message: string): never {
  throw new Error(`UNKNOWN: ${message}`);
}

function loopback(raw: string | undefined, source: string): URL {
  if (!raw) unknown(`${source} was not supplied by the harness`);
  const url = new URL(raw);
  if (!["127.0.0.1", "localhost", "[::1]"].includes(url.hostname)) unknown(`${source} is not loopback`);
  return url;
}

async function within<T>(promise: Promise<T>, ms: number, label: string): Promise<T> {
  if (ms <= 0) unknown(`${label} exceeded the pre-claim control budget`);
  const result = await settlesWithin(promise, ms);
  if (result.state === "timed-out") unknown(`${label} did not arrive in ${ms} ms`);
  if (result.state === "failed") throw result.error;
  return result.value;
}

async function attributed(urlString: string, header: string | null | undefined, method: string, target: DispatchProcess) {
  if (!header) unknown(`${method} ${new URL(urlString).pathname} lacks a real Dispatch attribution`);
  const got = JSON.parse(header) as { process: DispatchProcess; origin: string; id: string };
  const url = new URL(urlString);
  const log = await fetch(new URL("/_proxy/requests", baseUrl));
  if (!log.ok) unknown("the two-build proxy request log could not be read");
  const records = await log.json() as { id: string; path: string; method: string; upstream: DispatchProcess }[];
  expect(got.process).toBe(target);
  expect(loopback(got.origin, "Dispatch upstream").port).toBe(stackValue(process.env,
    target === "a" ? "DISPATCH_E2E_PORT_A" : "DISPATCH_E2E_PORT_B"));
  expect(records.filter(record => record.id === got.id)).toEqual([
    { id: got.id, path: url.pathname + url.search, method, upstream: target },
  ]);
  return got.id;
}

async function mark(id: string, login = "alice"): Promise<Mark> {
  const found = await sql(`select json_build_object('muted', muted, 'dismissed_at', dismissed_at,
    'unread', unread, 'version', version, 'read_through', read_through)
    from user_threads where login=${sqlLiteral(login)} and thread_id=${sqlLiteral(id)}`);
  if (!found) unknown(`no persisted Reply mark exists for ${id}`);
  return JSON.parse(found) as Mark;
}

async function keys(key: string): Promise<KeyRow[]> {
  const found = await sql(`select coalesce(json_agg(json_build_object('status', status, 'attempt', attempt,
      'committed', committed_at is not null, 'method', method, 'path', path)), '[]')
    from request_keys where login='alice' and idempotency_key=${sqlLiteral(key)}`);
  return JSON.parse(found) as KeyRow[];
}

async function events(): Promise<string[]> {
  const found = await sql(`select coalesce(json_agg(id::text order by id), '[]')
    from events where type='user_thread_state.updated' and payload->>'login'='alice'`);
  return JSON.parse(found) as string[];
}

async function waiters(holder: number): Promise<number[]> {
  const found = await sql(`select coalesce(json_agg(waiter.pid order by waiter.pid), '[]')
    from pg_locks waiting join pg_stat_activity waiter on waiter.pid=waiting.pid
    where waiting.locktype='relation' and waiting.relation='request_keys'::regclass
      and waiting.mode='RowExclusiveLock' and not waiting.granted
      and waiter.datname=current_database() and ${holder}=any(pg_blocking_pids(waiter.pid))
      and waiter.query ilike '%insert into request_keys%'`);
  return JSON.parse(found) as number[];
}

function isMute(request: Request): boolean {
  return request.method() === "POST" && new URL(request.url()).pathname === mute;
}

async function writeOf(request: Request): Promise<Write> {
  const key = await request.headerValue("Idempotency-Key");
  const body = request.postData();
  if (!key || !body) unknown("the browser did not send a keyed Mute body");
  return { key, body };
}

test("a pending Mute retries on the held build after the original claim commits @mute-active-prepared", async ({ browser }) => {
  test.setTimeout(55_000);
  if (process.env.THREAD_MUTE_ACCEPTANCE_MODE !== mode || harnessProcessCount !== 2) {
    unknown("this case requires the pinned active-prepared plan and two real Dispatch processes");
  }
  loopback(baseUrl, "browser proxy");
  const dsn = loopback(stackValue(process.env, "DATABASE_URL"), "fixture PostgreSQL");
  for (const [target, commit] of [["a", enabled], ["b", prepared]] as const) {
    expect(readFileSync(join(webDistOf(target), "..", "COMMIT"), "utf8").trim(), `${target} build`).toBe(commit);
  }
  const address = JSON.parse(await sql("select json_build_object('host', host(inet_server_addr()), 'port', inet_server_port(), 'db', current_database())"));
  expect(["127.0.0.1", "::1"]).toContain(address.host);
  expect(address.port).toBe(Number(dsn.port || "5432"));
  expect(address.db).toBe(decodeURIComponent(dsn.pathname.slice(1)));
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "PEND", name: "Pending Mute acceptance" });
  const issue = await createIssue({ project: "PEND", title: "Interrupted browser response" });
  const first = await seedCommentThread(issue.key, "Pending Mute witness", "Initial unread reply for Mute");
  const second = await seedCommentThread(issue.key, "Ordinary queue witness", "Initial unread reply for Dismiss");
  const before = await mark(first);
  expect(before).toMatchObject({ muted: false, dismissed_at: null, unread: true });
  expect(await mark(second)).toMatchObject({ muted: false, dismissed_at: null, unread: true });
  const beforeEvents = await events();

  const context = await browser.newContext({ baseURL: baseUrl, viewport: { width: 1440, height: 900 }, serviceWorkers: "block" });
  try {
    await context.addCookies([
      { name: pagePinCookie, value: "a", url: baseUrl },
      { name: apiPinCookie, value: "a", url: baseUrl },
    ]);
    await signIn(context, "alice");
    await context.route(url => /^\/api\/v1\/me\/threads\/[^/]+\/read$/.test(url.pathname), route => {
      const request = route.request();
      if (request.method() !== "PUT") return route.fallback();
      const body = request.postDataJSON();
      if (body !== null && Object.keys(body).length === 1 && typeof body.read_through === "string") return route.abort();
      return route.fallback();
    });
    const page = await context.newPage();
    let navigations = 0;
    const requests: Request[] = [];
    page.on("request", request => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navigations += 1;
      if (isMute(request)) requests.push(request);
    });
    const drew = page.waitForResponse(answer => {
      const url = new URL(answer.url());
      return url.pathname === replies && url.searchParams.get("state") === "inbox";
    });
    const entryPath = entryChunkOf(webDistOf("a"));
    const entry = page.waitForResponse(answer => new URL(answer.url()).pathname === entryPath);
    const html = await page.goto("/");
    if (!html) unknown("no browser document was loaded");
    await attributed(html.url(), await html.headerValue(responseAttributionHeader), "GET", "a");
    const script = await entry;
    await attributed(script.url(), await script.headerValue(responseAttributionHeader), "GET", "a");
    const digest = createHash("sha256").update(await script.body()).digest("hex");
    expect(digest).toBe(createHash("sha256").update(readFileSync(join(webDistOf("a"), entryPath.slice(1)))).digest("hex"));
    const initial = await drew;
    await attributed(initial.url(), await initial.headerValue(responseAttributionHeader), "GET", "a");
    const list = await initial.json() as { mute_held?: boolean; rows: { thread_id: string; version?: number }[] };
    expect(list.mute_held).toBe(false);
    expect(list.rows.find(row => row.thread_id === first)?.version).toBe(before.version);
    expect(list.rows.some(row => row.thread_id === second)).toBe(true);
    await expectInboxCount(page, 2);
    const control = inboxRow(page, replyRowId(first)).getByRole("button", { name: "Mute: Pending Mute witness", exact: true });
    await inboxRow(page, replyRowId(first)).hover();
    await expect(control).toBeVisible();

    const passTransport = Promise.withResolvers<void>();
    const sent = Promise.withResolvers<Request>();
    const detached = Promise.withResolvers<APIResponse>();
    void detached.promise.catch(() => undefined);
    await page.route(url => url.pathname === mute, async route => {
      const request = route.request();
      if (!isMute(request)) return route.fallback();
      void route.fetch({ headers: { ...await request.allHeaders(), ...pinnedTo("a") }, timeout: 18_000, maxRedirects: 0 })
        .then(detached.resolve, detached.reject);
      sent.resolve(request);
      await passTransport.promise;
      await route.abort("failed");
    }, { times: 1 });

    const gate = openPsql(dsn.href);
    const pending = page.getByRole("region", { name: "Pending changes" });
    let original: Write;
    let heldAnswer: Response;
    try {
      await gate.query("begin", "set local lock_timeout='2s'",
        "set local idle_in_transaction_session_timeout='9s'", "lock table request_keys in share mode");
      const pidRow = await gate.query("select pg_backend_pid()");
      const holder = Number(pidRow);
      if (!/^[1-9]\d*$/.test(pidRow) || !Number.isSafeInteger(holder)) {
        unknown(`the lock session did not return one PostgreSQL backend PID: ${JSON.stringify(pidRow)}`);
      }
      const holdsShare = await sql(`select count(*) from pg_locks
        where pid=${holder} and locktype='relation' and relation='request_keys'::regclass
          and database=(select oid from pg_database where datname=current_database())
          and mode='ShareLock' and granted`);
      expect(holdsShare, "the backend that reported its PID holds the request_keys SHARE lock").toBe("1");
      receipt("pending-guard-locked", { holder, mode: "ShareLock" });
      expect(await waiters(holder), "there is no blocked claim before the browser acts").toEqual([]);
      const start = performance.now();
      const remaining = () => Math.max(0, Math.floor(transportBudgetMs - (performance.now() - start)));
      await control.click({ timeout: 2_000 });
      const firstBrowser = await within(sent.promise, remaining(), "the first browser Mute request");
      original = await writeOf(firstBrowser);
      expect(JSON.parse(original.body)).toMatchObject({ threads: [replyRowId(first)],
        seen_replies: { [replyRowId(first)]: { version: before.version } } });
      await expect.poll(async () => (await waiters(holder)).length,
        { timeout: Math.min(3_000, remaining()), intervals: [25, 50, 100] }).toBe(1);
      const [blocked] = await waiters(holder);
      if (blocked === undefined) unknown("the blocked claim left before the browser response could be lost");
      receipt("pending-claim-blocked", { holder, blocked, target: "a", row: replyRowId(first) });
      const failed = page.waitForEvent("requestfailed", { predicate: request => request === firstBrowser, timeout: remaining() });
      const held = page.waitForResponse(answer => isMute(answer.request()), { timeout: remaining() });
      await context.addCookies([{ name: apiPinCookie, value: "b", url: baseUrl }]);
      passTransport.resolve();
      await failed;
      heldAnswer = await held;
      expect(heldAnswer.status()).toBe(503);
      expect(await heldAnswer.json()).toMatchObject({ code: "INBOX_MUTE_HELD" });
      expect(await heldAnswer.headerValue("Idempotency-Replayed")).toBeNull();
      expect(await writeOf(heldAnswer.request())).toEqual(original);
      await within(expect(pending.getByText(/^Not confirmed: Threads muted/)).toBeVisible(), remaining(),
        "the browser's Pending changes row before releasing A");
      expect(await keys(original.key), "B refused before an original key was committed").toEqual([]);
      expect(await mark(first), "the original Mute was uncommitted when B refused").toEqual(before);
      expect(await waiters(holder), "the same original INSERT remains blocked when B answers").toEqual([blocked]);
      const upstream = await heldAnswer.headerValue(responseAttributionHeader);
      if (!upstream) unknown("the held refusal came without proxy attribution");
      expect(JSON.parse(upstream).process).toBe("b");
      receipt("pending-held-before-commit", { target: "b", status: heldAnswer.status(), blocked, keyRows: 0 });
      expect(remaining(), "release before A's ten-second claim deadline").toBeGreaterThan(0);
      await gate.query("rollback");
    } finally {
      passTransport.resolve();
      gate.close();
    }

    const heldID = await attributed(heldAnswer.url(), await heldAnswer.headerValue(responseAttributionHeader), "POST", "b");
    const originalAnswer = await within(detached.promise, 12_000, "the detached original response");
    const aID = await attributed(originalAnswer.url(), originalAnswer.headers()[responseAttributionHeader.toLowerCase()], "POST", "a");
    expect(originalAnswer.status()).toBe(200);
    expect(await originalAnswer.json()).toMatchObject({ dismissed: 1 });
    const committedKey = await keys(original.key);
    expect(committedKey).toEqual([{ status: 200, attempt: expect.any(Number), committed: true, method: "POST", path: mute }]);
    const committed = await mark(first);
    expect(committed).toMatchObject({ muted: true, dismissed_at: expect.any(String), unread: false });
    const afterCommit = await events();
    expect(afterCommit.slice(0, beforeEvents.length)).toEqual(beforeEvents);
    expect(afterCommit).toHaveLength(beforeEvents.length + 1);
    receipt("pending-original-committed", { aID, heldID, row: replyRowId(first), eventID: afterCommit.at(-1), bodyHash: createHash("sha256").update(original.body).digest("hex") });

    await expect(pending.getByText(/^Not confirmed: Threads muted/)).toBeVisible();
    await expect(pending.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
    expect(requests).toHaveLength(2);
    const replayed = page.waitForResponse(answer => isMute(answer.request()));
    await pending.getByRole("button", { name: "Retry", exact: true }).click();
    const replay = await replayed;
    const replayID = await attributed(replay.url(), await replay.headerValue(responseAttributionHeader), "POST", "b");
    expect(replay.status()).toBe(200);
    expect(await replay.headerValue("Idempotency-Replayed")).toBe("?1");
    expect(await replay.json()).toMatchObject({ dismissed: 1 });
    expect(await writeOf(replay.request())).toEqual(original);
    await expect(pending).toHaveCount(0);
    expect(requests).toHaveLength(3);
    expect(await keys(original.key)).toEqual(committedKey);
    expect(await mark(first)).toEqual(committed);
    expect(await events()).toEqual(afterCommit);
    receipt("pending-replay", { replayID, status: 200, row: replyRowId(first), newEvents: 0 });

    const ordinary = inboxRow(page, replyRowId(second));
    await ordinary.hover();
    const dismissed = page.waitForResponse(answer => answer.request().method() === "POST" && new URL(answer.url()).pathname === dismiss);
    await ordinary.getByRole("button", { name: "Dismiss: Ordinary queue witness", exact: true }).click();
    const other = await dismissed;
    await attributed(other.url(), await other.headerValue(responseAttributionHeader), "POST", "b");
    expect(other.status()).toBe(200);
    expect(other.request().postDataJSON().threads).toEqual([replyRowId(second)]);
    expect(await other.json()).toMatchObject({ dismissed: 1 });
    expect(await mark(second)).toMatchObject({ dismissed_at: expect.any(String), muted: false, unread: false });
    expect(await mark(first)).toEqual(committed);
    const done = page.waitForResponse(answer => new URL(answer.url()).pathname === "/api/v2/me/inbox/dismissed" && answer.status() === 200);
    await pressDone(page, "done");
    const listing = await done;
    await attributed(listing.url(), await listing.headerValue(responseAttributionHeader), "GET", "b");
    await expect(inboxRow(page, replyRowId(first)).getByText("Muted", { exact: true })).toBeVisible();
    expect(navigations, "the browser kept the same document through loss, refusal, and Retry").toBe(1);
    receipt("complete", { mode, case: "pending-retry", held: 503, replayed: 200, navigations });
  } finally {
    await context.close();
  }
});
