import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { baseUrl, createAsk, createComment, createIssue, createProject, e2eAgentToken, patchIssue, userHeaders } from "./api";
import { setLiveSessions } from "./agents";
import { stackValue } from "./harness-ports";
import {
  apiPinCookie, entryChunkOf, harnessProcessCount, pagePinCookie, pinnedTo,
  responseAttributionHeader, webDistOf, type DispatchProcess,
} from "./harness-processes";
import { pressDone } from "./inbox-filter";
import { headControls, inboxList, inboxRow, readingView, selectRow } from "./inbox-pane";
import {
  agentRowId, asSession, expectInboxCount, replyRowId, seedAgentThread, seedAskThread,
  seedCommentThread, seedMessageThread, sessionActor, THREAD_SESSION,
} from "./inbox-threads";
import { sql } from "./psql";
import { isPhone } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { settledState } from "./settled";
import { devices, expect, test, type Browser, type BrowserContext, type Page, type Request, type Response } from "./test";
import { expectQueriesSettled, watchApiRequests, type ApiRequests } from "./traffic";
import { assertPageFits } from "./unclipped";
import { signIn } from "./users";

const mute = "/api/v2/me/inbox/mute";
const dismiss = "/api/v1/me/inbox/dismiss";
const donePath = "/api/v2/me/inbox/dismissed";
const replies = "/api/v1/me/replies";
const threads = "/api/v2/me/threads";
const agentStates = "/api/v1/me/agents/state";
const waitingCount = "/api/v1/me/asks/waiting-count";
const present = "a", previous = "b";
const mode = process.env.THREAD_MUTE_ACCEPTANCE_MODE;
const heldLegacy = "held-legacy", activePrepared = "active-prepared";

type Kind = "comment" | "ask" | "message" | "agent";
type Thread = { id: string; row: string; kind: Kind; issue: string };
type Item = {
  thread_id: string; unread: boolean; unread_count: number; muted?: boolean;
  dismissed_at?: string; unread_reply_ids?: string[]; version?: number;
  reply: { id: string };
};
type Listing = { rows: Item[]; total: number | null; muteHeld?: boolean };
type Wire = { id: string; origin: string; process: DispatchProcess };
type ReplyMark = {
  dismissed: boolean; muted: boolean; unread: boolean; read_through: string;
  replied_at: string; latest: string; version: number; dismissed_at: string | null;
};
type AgentMark = { dismissed: boolean; muted: boolean; read: boolean; latest: string; parent: string; sender: string };

type InboxTab = {
  page: Page; context: BrowserContext; inboxReads: string[]; traffic: ApiRequests;
  mutations: { method: string; path: string }[]; muteHeld?: boolean; navigations(): number;
};

function entryBuild(target: DispatchProcess) {
  const directory = webDistOf(target);
  const path = entryChunkOf(directory);
  return { path, sha256: createHash("sha256").update(readFileSync(join(directory, path.slice(1)))).digest("hex") };
}

function receipt(event: string, fields: object) {
  console.log(`THREAD_MUTE ${JSON.stringify({ event, ...fields })}`);
}

function unknown(message: string): never {
  throw new Error(`UNKNOWN: ${message}`);
}

function loopback(value: string | undefined, name: string): URL {
  if (!value) unknown(`${name} was not supplied by the harness`);
  const url = new URL(value);
  if (url.hostname !== "127.0.0.1" && url.hostname !== "localhost" && url.hostname !== "[::1]") {
    unknown(`${name} is outside loopback`);
  }
  return url;
}

function jsonRead<T>(raw: string, name: string): T {
  if (!raw || raw === "null") unknown(`SQL read did not find ${name}`);
  return JSON.parse(raw) as T;
}

async function proveProcess(method: string, url: string, status: number, raw: string | null, target: DispatchProcess) {
  if (!raw) unknown(`${method} ${new URL(url).pathname} was answered without upstream attribution`);
  const got = JSON.parse(raw) as Wire;
  const logResponse = await fetch(new URL("/_proxy/requests", baseUrl));
  if (!logResponse.ok) unknown(`proxy request log answered ${logResponse.status}`);
  const log = (await logResponse.json()) as Array<{ id: string; method: string; path: string; upstream: DispatchProcess }>;
  const path = `${new URL(url).pathname}${new URL(url).search}`;
  if (!log.some(({ id }) => id === got.id)) unknown(`attribution ID ${got.id} is absent from the proxy log`);
  expect(log.filter(({ id }) => id === got.id)).toEqual([{ id: got.id, method, path, upstream: target }]);
  expect(got.process).toBe(target);
  const origin = loopback(got.origin, "Dispatch upstream");
  expect(origin.port).toBe(stackValue(process.env, target === "a" ? "DISPATCH_E2E_PORT_A" : "DISPATCH_E2E_PORT_B"));
  receipt("response", { method, path, status, ...got });
}

async function browserResponse(answer: Response, target: DispatchProcess) {
  await proveProcess(answer.request().method(), answer.url(), answer.status(), await answer.headerValue(responseAttributionHeader), target);
}

async function call(target: DispatchProcess, path: string, options: {
  login?: string; body?: object | string; session?: boolean; method?: "PUT" | "PATCH" | "DELETE"; idempotencyKey?: string;
} = {}) {
  const headers = options.session ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(options.login ?? "alice", target);
  const method = options.method ?? (options.body === undefined ? "GET" : "POST");
  const url = new URL(path, baseUrl);
  const answer = await fetch(url, {
    method, redirect: "manual",
    headers: {
      ...headers, ...pinnedTo(target), "Content-Type": "application/json",
      ...(options.idempotencyKey === undefined ? {} : { "Idempotency-Key": options.idempotencyKey }),
    },
    body: typeof options.body === "string" ? options.body : JSON.stringify(options.body),
  });
  await proveProcess(method, url.href, answer.status, answer.headers.get(responseAttributionHeader), target);
  return answer;
}

async function listing(target: DispatchProcess, state: "inbox" | "unread" | "dismissed", path = replies, login = "alice") {
  const stateQuery = path === donePath ? "" : `&state=${state}`;
  const answer = await call(target, `${path}?kind=reply,agent${stateQuery}`, { login });
  expect(answer.status, `${path} ${state} (${target}, ${login})`).toBe(200);
  const value = await answer.json() as {
    rows?: Item[] | null; items?: Item[] | null; total: number | null;
    next_cursor?: string; limit: number; offset: number; mute_held?: boolean;
  };
  const rows = path === threads ? value.items : value.rows;
  if (rows !== null && !Array.isArray(rows)) unknown(`${path} ${state} did not supply its row collection`);
  expect(value.offset, `${path} starts at the beginning of the seeded population`).toBe(0);
  if (path === replies || path === donePath) {
    expect(value.next_cursor ?? "", "the legacy list has no next page").toBe("");
  } else {
    expect(value.limit, "the version 2 list has room beyond the seeded population").toBeGreaterThan((rows ?? []).length);
  }
  return { rows: rows ?? [], total: value.total, muteHeld: value.mute_held };
}

function population(list: Listing, expected: Thread[], name: string) {
  if (expected.length && list.rows.length === 0) unknown(`${name} enumerated no rows; seeded IDs: ${expected.map(t => t.row).join(", ")}`);
  expect(list.rows.map(row => row.thread_id).sort(), name).toEqual(expected.map(t => t.id).sort());
}

async function counts(target: DispatchProcess, inbox: Thread[], unread: Thread[], done: Thread[]) {
  for (const path of [replies, threads]) {
    for (const [state, rows] of [["inbox", inbox], ["unread", unread], ["dismissed", done]] as const) {
      const answer = await listing(target, state, path);
      population(answer, rows, `${target} ${path} ${state}`);
      if (state !== "dismissed") expect(answer.total).toBe(rows.length);
      else if (path === threads) expect(answer.total).toBeNull();
      receipt("population", { target, path, state, total: answer.total, ids: answer.rows.map(row => row.thread_id) });
    }
  }
  const unreadAgentReplies = unread.filter(t => t.kind === "agent").length;
  const answer = await call(target, agentStates);
  expect(answer.status).toBe(200);
  const states = await answer.json() as Record<string, { unread_replies: number }>;
  if (states === null || typeof states !== "object" || Array.isArray(states)) unknown("the Agent state response was not keyed by session");
  const state = states[THREAD_SESSION.session_id];
  if (!state && unreadAgentReplies > 0) unknown("the Agent count did not enumerate the seeded session");
  expect(state?.unread_replies ?? 0, "Agent badge's session unread replies").toBe(unreadAgentReplies);
  expect(Object.values(states).map(s => s.unread_replies).reduce((a, b) => a + b, 0)).toBe(unreadAgentReplies);
  receipt("agent-unread", { target, session: THREAD_SESSION.session_id, count: unreadAgentReplies });
}

async function seenBody(target: DispatchProcess, named: Thread[], login = "alice") {
  const { rows } = await listing(target, "inbox", replies, login);
  return {
    threads: named.map(t => t.row),
    seen_replies: Object.fromEntries(named.map(t => {
      const row = rows.find(r => r.thread_id === t.id);
      if (!row) unknown(`the Inbox did not supply ${t.row} for a named write`);
      if (t.kind === "agent") {
        if (!row.reply?.id) unknown(`the Inbox did not supply a newest reply for ${t.row}`);
        return [t.row, { newest_reply: row.reply.id, unread_replies: row.unread_reply_ids ?? [] }];
      }
      if (typeof row.version !== "number") unknown(`the Inbox did not supply a version for ${t.row}`);
      return [t.row, { version: row.version }];
    })),
  };
}

async function mark(t: Thread, login = "alice"): Promise<ReplyMark | AgentMark> {
  const who = sqlLiteral(login), id = sqlLiteral(t.id);
  if (t.kind !== "agent") {
    return jsonRead(await sql(`select json_build_object('dismissed', dismissed_at is not null,
      'muted', muted, 'unread', unread, 'read_through', read_through,
      'replied_at', replied_at, 'latest', last_reply_id, 'version', version, 'dismissed_at', dismissed_at)
      from user_threads where login=${who} and thread_id=${id}`), `${who} ${t.row}`);
  }
  return jsonRead(await sql(`with recursive root as (
      select id, substr(target, length('session:') + 1) as session_id
      from messages
      where id=${id} and issue_key is null and in_reply_to is null and target like 'session:%'
        and author->>'kind'='user' and author->>'id'=${who}
    ), descendants(id) as (
      select child.id from messages child join root on child.in_reply_to=root.id
      union
      select child.id from messages child join descendants parent on child.in_reply_to=parent.id
    ), newest as (
      select reply.id, reply.in_reply_to, reply.author->>'id' as sender
      from messages reply join descendants on reply.id=descendants.id
      where reply.author->>'kind'='session'
      order by reply.created_at desc, reply.id desc limit 1
    )
    select json_build_object('dismissed', d.message_id is not null,
      'muted', coalesce(d.muted, false), 'latest', newest.id,
      'parent', newest.in_reply_to, 'sender', newest.sender,
      'read', exists(select 1 from user_agent_reply_read r
        where r.login=${who} and r.session_id=root.session_id and r.reply_id=newest.id))
    from root cross join newest
    left join user_agent_thread_dismissed d on d.login=${who} and d.message_id=root.id`),
    `${who} ${t.row} and its newest session-authored descendant`);
}

function muteViolation(current: ReplyMark | AgentMark, write: string): string | null {
  if (current.latest !== write) return "latest reply did not advance to the committed write";
  if (!current.dismissed || !current.muted) return "the write brought a muted row back";
  if ("unread" in current ? current.unread : !current.read) return "the row is hidden but the write remains unread";
  return null;
}

async function stored(t: Thread, dismissed: boolean, muted: boolean) {
  const current = await mark(t);
  expect(current, t.row).toMatchObject({ dismissed, muted });
  if ("sender" in current) expect(current.sender, `${t.row} newest session author`).toBe(THREAD_SESSION.session_id);
  receipt("stored", { row: t.row, ...current });
  return current;
}

async function write(t: Thread, target: DispatchProcess, body: string, namesAlice: boolean): Promise<string> {
  const root = encodeURIComponent(t.id);
  const issue = `/api/v1/issues/${encodeURIComponent(t.issue)}`;
  const actor = sessionActor();
  const writes = {
    comment: { path: `${issue}/comments`, fields: { reply_to: t.id } },
    ask: { path: `${issue}/comments`, fields: { ask_id: t.id } },
    message: { path: `${issue}/messages`, fields: { in_reply_to: t.id } },
    agent: { path: `/api/v1/messages/${root}/reply?follow_up=true`, fields: { attempt: 1 } },
  } as const;
  const { path, fields } = writes[t.kind];
  const response = await call(target, path, { body: { actor, body, ...fields }, session: true });
  const raw = await response.text();
  expect(response.ok, `${target} accepting ${t.row}: ${response.status} ${raw}`).toBe(true);
  const sent = JSON.parse(raw) as {
    id?: string; author?: { kind: string; id: string }; in_reply_to?: string;
    write_recipients?: { known: boolean; items: { kind: string; id: string }[]; event_ids: number[] };
  };
  if (mode === activePrepared || mode === "held-pair") {
    const audience = sent.write_recipients;
    if (!audience?.known || !audience.event_ids.length) unknown(`${body} did not report a known audience for a committed event`);
    expect(audience.items.some(item => item.kind === "person" && item.id === "alice"), body).toBe(namesAlice);
  }
  receipt("write-recipients", { row: t.row, target, audience: sent.write_recipients });
  const table = t.kind === "comment" || t.kind === "ask" ? "comments" : "messages";
  const recorded = await sql(`select id from ${table}
    where body=${sqlLiteral(body)} and author->>'kind'='session' and author->>'id'=${sqlLiteral(actor.id)}`);
  if (!/^[0-9a-f-]{36}$/.test(recorded)) unknown(`the committed write ${body} did not identify exactly one message from ${actor.id}`);
  if (t.kind === "agent") {
    expect(response.status, `new Agent follow-up on ${target}`).toBe(201);
    expect(sent).toMatchObject({ id: recorded, author: actor, in_reply_to: expect.any(String) });
    expect(sent.in_reply_to, "the follow-up is nested under the Agent root").not.toBe(t.id);
    receipt("agent-follow-up", { row: t.row, target, write: sent.id, parent: sent.in_reply_to, author: actor.id });
  }
  return recorded;
}

async function proveHiddenReadControl(t: Thread, id: string) {
  const before = await mark(t);
  if (before.latest !== id || !before.dismissed || !before.muted) unknown(`the fault control did not reach a muted row with the new reply: ${t.row}`);
  await sql("begin");
  try {
    // Model a trigger that preserved the hide mark and omitted the read update.
    const injection = t.kind === "agent"
      ? `with changed as (delete from user_agent_reply_read
         where login='alice' and session_id=${sqlLiteral(THREAD_SESSION.session_id)} and reply_id=${sqlLiteral(id)}
         returning reply_id) select reply_id from changed`
      : `with changed as (update user_threads set read_through = replied_at - interval '1 second'
         where login='alice' and thread_id=${sqlLiteral(t.id)}
         returning thread_id) select thread_id from changed`;
    expect(await sql(injection), `the fault changed one persisted read mark for ${t.row}`).toBe(t.kind === "agent" ? id : t.id);
    expect(muteViolation(await mark(t), id)).toBe("the row is hidden but the write remains unread");
    receipt("hidden-unread-control-rejected", { row: t.row, write: id });
  } finally {
    await sql("rollback");
  }
  expect(await mark(t)).toEqual(before);
}

const inboxMutation = /^\/api\/v[12]\/me\/(?:inbox\/(?:mute|dismiss(?:-by-type)?)|marks(?:\/|$))/;
const acknowledgementPath = /^\/api\/v1\/me\/(?:threads\/[^/]+\/read|agents\/[^/]+\/state)$|^\/api\/v2\/me\/marks(?:\/|$)/;

function readAcknowledgement(body: unknown, envelopeKeys: string[] = []): boolean {
  if (body === null || typeof body !== "object" || Array.isArray(body)) return false;
  const keys = Object.keys(body);
  const readFields = ["read_through", "read_replies"];
  return keys.some(key => readFields.includes(key)) &&
    keys.every(key => readFields.includes(key) || envelopeKeys.includes(key));
}

function automaticRead(request: Request): boolean {
  const path = new URL(request.url()).pathname;
  const method = request.method();
  if (method !== "PUT" && method !== "PATCH") return false;
  let body: Record<string, unknown> | null;
  try {
    body = request.postDataJSON();
  } catch {
    return false;
  }
  if (method === "PUT" && path.startsWith("/api/v1/me/")) return readAcknowledgement(body);
  if (method === "PATCH" && /^\/api\/v2\/me\/marks\/(?:thread|agent)\//.test(path)) {
    return readAcknowledgement(body, ["version"]);
  }
  return method === "PATCH" && path === "/api/v2/me/marks" && body !== null &&
    Object.keys(body).length === 1 && Array.isArray(body.items) && body.items.length > 0 &&
    body.items.every(item => (item?.kind === "agent" || item?.kind === "thread") &&
      readAcknowledgement(item, ["kind", "id", "version"]));
}

function startupReads(traffic: ApiRequests): string[] {
  return traffic.requests.flatMap(({ method, path }) => {
    const url = new URL(path, baseUrl);
    if (method !== "GET" || !/^\/api\/v[12]\/me\//.test(url.pathname)) return [];
    url.searchParams.sort();
    return [url.pathname + url.search];
  });
}

function extraReads(baseline: string[], observed: string[]): Record<string, number> {
  const allowance = new Map<string, number>();
  for (const path of baseline) allowance.set(path, (allowance.get(path) ?? 0) + 1);
  const extra: Record<string, number> = {};
  for (const path of observed) {
    const left = allowance.get(path) ?? 0;
    if (left > 0) allowance.set(path, left - 1);
    else extra[path] = (extra[path] ?? 0) + 1;
  }
  return extra;
}

async function open(browser: Browser, web: DispatchProcess, api: DispatchProcess, phone = false, done = false, item?: string): Promise<InboxTab> {
  const context = await browser.newContext({
    ...(phone ? devices["iPhone 13"] : { viewport: { width: 1440, height: 900 } }),
    baseURL: baseUrl,
    serviceWorkers: "block",
  });
  await context.addCookies([
    { name: pagePinCookie, value: web, url: baseUrl },
    { name: apiPinCookie, value: api, url: baseUrl },
  ]);
  await signIn(context, "alice");
  await context.route(url => acknowledgementPath.test(url.pathname), route => {
    const request = route.request();
    if (!automaticRead(request)) return route.fallback();
    receipt("automatic-read-blocked", { method: request.method(), path: new URL(request.url()).pathname });
    return route.abort();
  });
  const page = await context.newPage();
  const mutations: { method: string; path: string }[] = [];
  const traffic = watchApiRequests(page);
  let navigations = 0;
  page.on("request", request => {
    const url = new URL(request.url());
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navigations += 1;
    if (["POST", "PATCH", "PUT"].includes(request.method()) && inboxMutation.test(url.pathname) &&
        !automaticRead(request)) {
      const mutation = { method: request.method(), path: url.pathname };
      mutations.push(mutation);
      receipt("browser-mutation-request", mutation);
    }
  });
  const list = page.waitForResponse(answer => {
    const url = new URL(answer.url());
    if (done && !(mode === heldLegacy && web === previous)) return url.pathname === donePath;
    return url.pathname === replies && url.searchParams.get("state") === (done ? "dismissed" : "inbox");
  });
  const count = page.waitForResponse(answer => new URL(answer.url()).pathname === replies && new URL(answer.url()).searchParams.get("limit") === "1");
  const agentCount = page.waitForResponse(answer => new URL(answer.url()).pathname === agentStates);
  const expectedEntry = entryBuild(web);
  const entry = page.waitForResponse(answer => new URL(answer.url()).pathname === expectedEntry.path);
  const address = new URL("/", baseUrl);
  if (done) address.searchParams.set("show", "done");
  if (item !== undefined) address.searchParams.set("item", item);
  const html = await page.goto(address.href);
  if (!html) unknown("browser navigation produced no response");
  for (const [response, process] of [[html, web], [await entry, web], [await list, api], [await count, api], [await agentCount, api]] as const) {
    expect(response.status()).toBe(200);
    await browserResponse(response, process);
  }
  const initialList = await (await list).json() as { mute_held?: boolean };
  receipt("browser-mute-capability", { web, api, done, muteHeld: initialList.mute_held ?? null });
  expect(await page.locator('head > script[type="module"][src^="/assets/"]').getAttribute("src")).toBe(expectedEntry.path);
  const servedHash = createHash("sha256").update(await (await entry).body()).digest("hex");
  expect(servedHash, `entry script bytes served by ${web}`).toBe(expectedEntry.sha256);
  receipt("browser-entry", { process: web, path: expectedEntry.path, sha256: servedHash });
  await expectQueriesSettled(page, traffic, () => expect(inboxList(page)).toBeVisible());
  return {
    page, context, inboxReads: startupReads(traffic), traffic, mutations,
    muteHeld: initialList.mute_held, navigations: () => navigations,
  };
}

async function action(page: Page, t: Thread, name: "Mute" | "Dismiss" | "Move to Inbox", phone: boolean) {
  if (phone) await selectRow(page, t.row);
  const surface = phone ? await headControls(page) : inboxRow(page, t.row);
  if (!phone) await surface.hover();
  const button = surface.getByRole("button", { name: new RegExp(`^${name}(?::|$)`) }).filter({ visible: true });
  await expect(button).toBeVisible();
  return button;
}

async function returnToPhoneList(page: Page) {
  const list = inboxList(page);
  const back = readingView(page).getByRole("button", { exact: true, name: "Back to the Inbox list" });
  const shown = await settledState("Inbox after the phone action", [["list", list], ["back", back]]);
  if (shown === "back") {
    try {
      await back.tap({ timeout: 5_000 });
    } catch (error) {
      if (!(await list.isVisible())) throw error;
    }
  }
  await expect(list).toBeVisible();
  await expect(readingView(page)).toHaveCount(0);
}

function nextPost(page: Page, path: string) {
  return page.waitForResponse(answer => answer.request().method() === "POST" && new URL(answer.url()).pathname === path);
}

async function pressMute(page: Page, t: Thread, phone: boolean, target: DispatchProcess, status: number, keyboard = false) {
  const control = await action(page, t, "Mute", phone);
  const drawn = await seenBody(target, [t]);
  const pending = nextPost(page, mute);
  if (keyboard) {
    await selectRow(page, t.row);
    const row = inboxRow(page, t.row);
    await row.focus();
    await expect(row).toBeFocused();
    await page.keyboard.press("m");
  } else {
    await (phone ? control.tap() : control.click());
  }
  const answer = await pending;
  await browserResponse(answer, target);
  expect(answer.status()).toBe(status);
  const body = answer.request().postDataJSON();
  expect(body.threads).toEqual(drawn.threads);
  expect(body.seen_replies).toEqual(drawn.seen_replies);
  return answer;
}

async function expectAgentBadge(page: Page, count: number) {
  const phone = isPhone(page);
  const close = page.getByRole("button", { name: "Close navigation", exact: true });
  if (phone) {
    await page.getByRole("button", { name: "Open navigation", exact: true }).tap();
    await expect(close).toBeVisible();
  }
  const label = count === 1 ? "New reply 1" : `New replies ${count}`;
  const navigation = page.getByRole("navigation", { name: "Navigation", exact: true });
  const badge = navigation.getByRole("link", { name: new RegExp(`^Agents\\s*${label}$`) })
    .and(page.locator('a[href="/agents"]'));
  await expect(badge).toBeVisible();
  receipt("agent-badge", { viewport: page.viewportSize(), count, drawer: phone });
  if (phone) {
    await close.tap();
    await expect(close).toBeHidden();
    await expect(inboxList(page)).toBeVisible();
  }
}

async function capture(page: Page, name: string) {
  const path = test.info().outputPath(`${name}.png`);
  await page.screenshot({ animations: "disabled", path });
  await test.info().attach(name, { path, contentType: "image/png" });
}

async function pressLegacyMark(page: Page, t: Thread, phone: boolean, target: DispatchProcess, restore: boolean) {
  const control = await action(page, t, restore ? "Move to Inbox" : "Dismiss", phone);
  if (phone && restore) await capture(page, `phone-done-more-${target}`);
  const pending = nextPost(page, dismiss);
  await (phone ? control.tap() : control.click());
  const answer = await pending;
  await browserResponse(answer, target);
  expect(answer.status()).toBe(200);
  expect(await answer.json()).toMatchObject({ dismissed: 1 });
  const body = answer.request().postDataJSON();
  expect(body.threads).toEqual([t.row]);
  if (restore) expect(body.restore).toBe(true);
  else expect(body.restore).not.toBe(true);
}

function make(kind: Kind, id: string, issue: string): Thread {
  return { kind, id, issue, row: kind === "agent" ? agentRowId(id) : replyRowId(id) };
}

async function checkPrivateReads(thread: Thread, control: Thread, bobListed: boolean) {
  for (const target of [present, previous]) {
    for (const version of ["v1", "v2"]) {
      const issue = `/api/${version}/issues/${thread.issue}`;
      const bob = await call(target, issue, { login: "bob" });
      expect(bob.status, `${target} ${version} private issue for Bob`).toBe(bobListed ? 200 : 404);
      expect((await call(target, issue)).status, `${target} ${version} private issue for Alice`).toBe(200);
      expect((await call(target, `/api/${version}/issues/${control.issue}`, { login: "bob" })).status,
        `${target} ${version} public control issue for Bob`).toBe(200);
    }
    for (const path of [replies, threads]) {
      const bob = await listing(target, "inbox", path, "bob");
      expect(bob.rows.some(row => row.thread_id === thread.id), `${target} ${path} private Reply for Bob`).toBe(bobListed);
      expect(bob.rows.map(row => row.thread_id), `${target} ${path} public control Reply for Bob`).toContain(control.id);
      const alice = await listing(target, "inbox", path);
      expect(alice.rows.map(row => row.thread_id), `${target} ${path} private Reply for Alice`).toContain(thread.id);
    }
    receipt("private-reads", { target, row: thread.row, bobListed, aliceListed: true, bobControl: control.row });
  }
}

async function outsider() {
  await createProject({ key: "VAULT", name: "Private mute acceptance" });
  const issue = await createIssue({ project: "VAULT", title: "Private mute witness" });
  const hidden = make("comment", await seedCommentThread(issue.key, "VAULT thread", "VAULT reply"), issue.key);
  await createComment(issue.key, { body: "Bob follows the same thread", reply_to: hidden.id }, { login: "bob" });
  await createComment(issue.key, { body: "New reply for Bob", reply_to: hidden.id }, asSession());
  const publicIssue = await createIssue({ project: "CORE", title: "Bob keeps this visible issue" });
  const publicRoot = await createComment(publicIssue.key, { body: "Bob's visible control" }, { login: "bob" });
  await createComment(publicIssue.key, { body: "Bob still gets this reply", reply_to: publicRoot.id }, asSession());
  const control = make("comment", publicRoot.id, publicIssue.key);
  const privateRoot = await createComment(issue.key, { body: "Former participant's muted thread" }, { login: "bob" });
  await createComment(issue.key, { body: "Reply before access changed", reply_to: privateRoot.id }, { login: "alice" });
  const former = make("comment", privateRoot.id, issue.key);
  const listed = await sql(`with protected_project as (
    update projects set owner='alice', visibility='private' where key='VAULT' returning key
  ), granted as (
    insert into project_access (project_key, principal_kind, principal, added_by)
    select key, 'person', 'bob', '{"kind":"user","id":"alice"}'::jsonb from protected_project
    returning project_key, principal_kind, principal
  ) select project_key || ':' || principal_kind || ':' || principal from granted`);
  expect(listed).toBe("VAULT:person:bob");
  await checkPrivateReads(hidden, control, true);
  const oldMute = await call(present, mute, { login: "bob", body: await seenBody(present, [former], "bob") });
  expect(oldMute.status).toBe(200);
  expect(await oldMute.json()).toMatchObject({ dismissed: 1 });
  const original = await mark(former, "bob") as ReplyMark;
  expect(original).toMatchObject({ muted: true, unread: false });
  const marksPath = `/api/v2/me/marks/thread/${former.id}`;
  for (const target of [present, previous]) {
    const oldRead = await call(target, marksPath, { login: "bob" });
    expect(oldRead.status).toBe(200);
    expect(await oldRead.json()).toMatchObject({ muted: true, id: former.id });
  }
  const bobBody = await seenBody(present, [hidden], "bob");
  const aliceBody = await seenBody(present, [hidden]);
  const before = await mark(hidden, "bob");
  const revoked = await sql(`with removed as (delete from project_access
    where project_key='VAULT' and principal_kind='person' and principal='bob'
    returning project_key, principal_kind, principal)
    select project_key || ':' || principal_kind || ':' || principal from removed`);
  expect(revoked).toBe("VAULT:person:bob");
  await checkPrivateReads(hidden, control, false);
  expect(await mark(hidden, "bob")).toEqual(before);
  expect(before).toMatchObject({ dismissed: false, muted: false, unread: true });
  const denied = await call(present, mute, { login: "bob", body: bobBody });
  const responseBody = await denied.text();
  const result: unknown = denied.status === 200 ? JSON.parse(responseBody) : responseBody;
  receipt("nonmember-answer", { row: hidden.row, status: denied.status, result, before, after: await mark(hidden, "bob") });
  if (denied.status === 200) expect(result).toMatchObject({ dismissed: 0 });
  else expect([403, 404]).toContain(denied.status);
  expect(await mark(hidden, "bob")).toEqual(before);
  const allowed = await call(present, mute, { body: aliceBody });
  expect(allowed.status).toBe(200);
  expect(await allowed.json()).toMatchObject({ dismissed: 1 });
  await stored(hidden, true, true);
  expect(await mark(hidden, "bob")).toEqual(before);
  receipt("nonmember-denied", { row: hidden.row, status: denied.status, result });
  const later = await createComment(issue.key, { body: "Update after access loss", reply_to: former.id }, { login: "alice" });
  const moved = await mark(former, "bob") as ReplyMark;
  expect(moved).toMatchObject({ muted: true, unread: false, latest: later.id });
  expect(moved.read_through).not.toBe(original.read_through);
  for (const target of [present, previous]) {
    const visible = await call(target, `/api/v2/me/marks?kind=thread&id=${former.id}&id=${control.id}&limit=1`, { login: "bob" });
    expect(visible.status).toBe(200);
    expect(await visible.json()).toMatchObject({ total: 1, items: [{ id: control.id }] });
    const item = await call(target, marksPath, { login: "bob" });
    const restore = await call(target, marksPath, { login: "bob", method: "PATCH", body: { dismissed: false } });
    const focused = await call(target, `${donePath}/reply/${former.id}`, { login: "bob" });
    for (const answer of [item, restore, focused]) {
      expect(answer.status).toBe(404);
      expect(await answer.json()).toMatchObject({ code: "THREAD_NOT_FOUND" });
    }
    expect(await mark(former, "bob")).toEqual(moved);
    receipt("revoked-mark-hidden", { target, advanced: true, publicControl: control.id, get: item.status, patch: restore.status, focused: focused.status });
  }
}

async function setup(expectedMode: typeof heldLegacy | typeof activePrepared | "held-pair") {
  test.setTimeout(240_000);
  expect(mode, "the immutable run mode must match the selected case").toBe(expectedMode);
  if (harnessProcessCount !== 2) unknown("the probe requires two real Dispatch processes");
  loopback(baseUrl, "browser proxy");
  const dsn = loopback(stackValue(process.env, "DATABASE_URL"), "fixture PostgreSQL");
  const database = jsonRead<{ name: string; address: string; port: number }>(await sql(
    "select json_build_object('name', current_database(), 'address', host(inet_server_addr()), 'port', inet_server_port())"
  ), "the PostgreSQL connection");
  expect(["127.0.0.1", "::1"]).toContain(database.address);
  expect(database.port).toBe(Number(dsn.port || "5432"));
  expect(database.name).toBe(decodeURIComponent(dsn.pathname.slice(1)));
  receipt("database", database);
  if (!process.env.DISPATCH_E2E_BINARY_B || !process.env.DISPATCH_E2E_SERVER_BIN ||
      !process.env.DISPATCH_E2E_WEB_DIST || !process.env.DISPATCH_E2E_WEB_DIST_B) {
    unknown("both binary and web distribution paths must be pinned");
  }
  const currentEntry = entryBuild(present), oldEntry = entryBuild(previous);
  expect(currentEntry.path, "the browser entry paths must differ").not.toBe(oldEntry.path);
  expect(currentEntry.sha256, "the browser entry bytes must differ").not.toBe(oldEntry.sha256);
  receipt("builds", { new: currentEntry, old: oldEntry });
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Mute acceptance" });
}

async function expectMuteCapability(target: DispatchProcess, held: boolean | undefined) {
  const inbox = await listing(target, "inbox");
  expect(inbox.muteHeld, `${target} Inbox mute_held flag`).toBe(held);
  if (!(mode === heldLegacy && target === previous)) {
    const done = await listing(target, "dismissed", donePath);
    expect(done.muteHeld, `${target} Done mute_held flag`).toBe(held);
  }
  receipt("mute-capability", { target, muteHeld: held ?? null, inbox: inbox.rows.length });
}

async function refuseMute(target: DispatchProcess, named: Thread[], code: "NO_ROUTE" | "INBOX_MUTE_HELD") {
  const drawn = await seenBody(present, named);
  const before = [];
  for (const thread of named) before.push(await mark(thread));
  const answer = await call(target, mute, { body: drawn });
  expect(answer.status).toBe(code === "NO_ROUTE" ? 404 : 503);
  expect(await answer.json()).toMatchObject({ code });
  for (const [index, thread] of named.entries()) {
    expect(await mark(thread), `${target} ${code} must preserve ${thread.row}`).toEqual(before[index]);
  }
  receipt("mute-refused-with-valid-draw", { target, code, status: answer.status, threads: drawn.threads });
}

async function seedOpenAsk() {
  // While Bob owes the ask, Alice sees the thread as a Reply because she participated in it.
  await userHeaders("bob", present);
  const issue = await createIssue({ project: "CORE", title: "Open question for reassignment" });
  await patchIssue(issue.key, { assignee: "bob" });
  const ask = await createAsk(issue.key, { question: "Who will take this open question?" }, asSession());
  await createComment(issue.key, { ask_id: ask.id, body: "Alice participates before reassignment" });
  await createComment(issue.key, { ask_id: ask.id, body: "A second actor makes this Reply unread" }, asSession());
  return make("ask", ask.id, issue.key);
}

async function reassignMutedAsk(thread: Thread) {
  const answer = await call(present, `/api/v1/asks/${thread.id}/asked-of`, {
    method: "PUT", body: { asked_of: "alice" },
  });
  expect(answer.status).toBe(200);
  await stored(thread, true, true);
  for (const target of [present, previous]) {
    const waiting = await call(target, waitingCount);
    expect(waiting.status).toBe(200);
    expect(await waiting.json()).toMatchObject({ count: 1 });
    const inbox = await listing(target, "inbox");
    expect(inbox.rows.map(row => row.thread_id), "the waiting Ask is separate from its muted Reply").not.toContain(thread.id);
    if (mode === activePrepared || target === present) await assertDoneRead(target, [thread]);
    receipt("reassigned-muted-ask", { target, ask: thread.id, reply: thread.row, waitingOnAlice: 1 });
  }
}

async function assertDoneRead(target: DispatchProcess, muted: Thread[]) {
  const done = await listing(target, "dismissed", donePath);
  expect(done.muteHeld).toBe(mode === heldLegacy || mode === "held-pair" || target === previous);
  for (const thread of muted) {
    const row = done.rows.find(item => item.thread_id === thread.id);
    expect(row, `${target} dedicated Done read of ${thread.row}`).toMatchObject({ muted: true, unread: false, unread_count: 0 });
  }
  return done;
}

async function expectDoneRow(page: Page, thread: Thread) {
  const row = inboxRow(page, thread.row);
  await expect(row.getByText("Muted", { exact: true })).toBeVisible();
  await expect(row.getByRole("button", { name: /^Move to Inbox(?::|$)/ })).toBeVisible();
}

async function legacyDoneFallback(tab: InboxTab, thread: Thread) {
  const { page } = tab;
  const refused: Response[] = [];
  const observe = (answer: Response) => {
    if (new URL(answer.url()).pathname === donePath) refused.push(answer);
  };
  page.on("response", observe);
  try {
    const legacy = page.waitForResponse(answer => {
      const url = new URL(answer.url());
      return url.pathname === replies && url.searchParams.get("state") === "dismissed";
    });
    await pressDone(page, "done");
    const answer = await legacy;
    await browserResponse(answer, previous);
    expect(answer.status()).toBe(200);
    expect(refused.length, "the dedicated Done read contacted the actual legacy process and retried").toBeGreaterThan(1);
    for (const noRoute of refused) {
      await browserResponse(noRoute, previous);
      expect(noRoute.status()).toBe(404);
      expect(await noRoute.json()).toMatchObject({ code: "NO_ROUTE" });
    }
    const body = await answer.json() as { rows: Item[]; mute_held?: boolean };
    expect(body.mute_held).toBeUndefined();
    expect(body.rows.some(row => row.thread_id === thread.id)).toBe(true);
    const row = inboxRow(page, thread.row);
    await row.hover();
    await expect(page.getByRole("status").filter({ hasText: "This server cannot show mute status." })).toBeVisible();
    await expect(row.getByRole("button", { name: /^Move to Inbox(?::|$)/ })).toBeVisible();
    await expect(row.getByRole("button", { name: /^Mute(?::|$)/ })).toHaveCount(0);
    expect(tab.mutations, "reading Done against legacy must not change any mark").toEqual([]);
    receipt("done-legacy-fallback", { row: thread.row, refusals: refused.length, status: answer.status() });
  } finally {
    page.off("response", observe);
  }
}

async function enterDoneAfterLegacyRefusal(tab: InboxTab, thread: Thread) {
  const { page, context, traffic } = tab;
  const start = traffic.requests.length;
  await context.addCookies([{ name: apiPinCookie, value: previous, url: baseUrl }]);
  const missing = page.waitForResponse(answer => answer.request().method() === "GET" && new URL(answer.url()).pathname === donePath);
  const switchedView = pressDone(page, "done");
  const noRoute = await missing;
  await browserResponse(noRoute, previous);
  expect(noRoute.status()).toBe(404);
  expect(await noRoute.json()).toMatchObject({ code: "NO_ROUTE" });
  const retry = page.waitForResponse(answer => new URL(answer.url()).pathname === donePath && answer.status() === 200);
  await context.addCookies([{ name: apiPinCookie, value: present, url: baseUrl }]);
  const current = await retry;
  await browserResponse(current, present);
  await switchedView;
  const pageBody = await current.json() as { rows: Item[]; mute_held?: boolean };
  expect(pageBody.mute_held).toBe(true);
  expect(pageBody.rows.find(row => row.thread_id === thread.id)).toMatchObject({ muted: true, unread: false });
  expect(traffic.requests.slice(start).some(request => {
    const url = new URL(request.path, baseUrl);
    return request.method === "GET" && url.pathname === replies && url.searchParams.get("state") === "dismissed";
  }), "Done must not fall back to the legacy dismissed list").toBe(false);
  expect(tab.navigations(), "the Done retry reused the same browser document").toBe(1);
  await expectDoneRow(page, thread);
  receipt("done-legacy-refused-and-retried", { row: thread.row, viewport: page.viewportSize(), first: 404, retry: 200 });
}

async function reloadDone(tab: InboxTab, target: DispatchProcess, muted: Thread[]) {
  const pending = tab.page.waitForResponse(response =>
    response.request().method() === "GET" && new URL(response.url()).pathname === donePath && response.status() === 200
  );
  await tab.page.reload();
  const response = await pending;
  await browserResponse(response, target);
  const body = await response.json() as { rows: Item[]; mute_held?: boolean };
  expect(body.mute_held).toBe(target === previous || mode === heldLegacy || mode === "held-pair");
  for (const thread of muted) {
    expect(body.rows.find(row => row.thread_id === thread.id)).toMatchObject({ muted: true, unread: false, unread_count: 0 });
    await expectDoneRow(tab.page, thread);
  }
  receipt("done-after-reload", { target, viewport: tab.page.viewportSize(), rows: muted.map(thread => thread.row) });
}

test("the two held builds preserve restore and private replay @mute-held-pair", async ({ browser }) => {
  await setup("held-pair");
  const issue = await createIssue({ project: "CORE", title: "Stored mute during upgrade" });
  const plain = make("comment", await seedCommentThread(issue.key, "Resolved thread", "A reply"), issue.key);
  const ask = await seedOpenAsk();
  for (const target of [present, previous]) {
    await expectMuteCapability(target, true);
    await refuseMute(target, [plain, ask], "INBOX_MUTE_HELD");
  }
  const conventional = await call(previous, dismiss, { body: await seenBody(previous, [plain, ask]) });
  expect(conventional.status).toBe(200);
  expect(await conventional.json()).toMatchObject({ dismissed: 2 });
  const seeds = await sql(`with changed as (
    update user_threads set muted=true where login='alice' and thread_id in (${sqlLiteral(plain.id)},${sqlLiteral(ask.id)})
    and dismissed_at is not null and not unread and not muted returning thread_id
  ) select count(*) from changed`);
  expect(seeds).toBe("2");
  receipt("seeded-existing-mute", { rows: [plain.row,ask.row], creation: "loopback fixture only" });
  await reassignMutedAsk(ask);
  for (const target of [previous, present]) {
    const id = await write(plain, target, `Still muted through ${target}`, false);
    expect(muteViolation(await mark(plain), id)).toBeNull();
    await assertDoneRead(target, [plain, ask]);
  }
  for (const [web, api, phone, row] of [[previous,present,false,plain],[present,previous,true,ask]] as const) {
    const tab = await open(browser, web, api, phone, true);
    try {
      expect(tab.muteHeld).toBe(true);
      await reloadDone(tab,api,[row]);
      await pressLegacyMark(tab.page,row,phone,api,true);
      await stored(row,false,false);
      receipt("browser-restored", {web,api,phone,row:row.row});
    } finally { await tab.context.close(); }
  }
  const newReply = await write(plain, previous, "After a held-client restore", true);
  expect(await mark(plain)).toMatchObject({ latest:newReply, muted:false, dismissed:false, unread:true });
  await createProject({ key: "VAULT", name: "Private replay control" });
  const privateIssue = await createIssue({ project:"VAULT", title:"Revoked user" });
  const root = await createComment(privateIssue.key,{body:"Private comment"});
  await createComment(privateIssue.key,{body:"I joined this",reply_to:root.id},{login:"bob"});
  await createComment(privateIssue.key,{body:"Response",reply_to:root.id});
  const t=make("comment", root.id, privateIssue.key);
  expect(await sql(`with changed as (update projects set owner='alice',visibility='private' where key='VAULT' returning key),
      granted as (insert into project_access(project_key,principal_kind,principal,added_by) select key,'person','bob','{"kind":"user","id":"alice"}'::jsonb from changed returning principal) select principal from granted`)).toBe("bob");
  const temporary=await call(previous,dismiss,{login:"bob",body:await seenBody(previous,[t],"bob")});
  expect(await temporary.json()).toMatchObject({dismissed:1});
  expect(await sql(`update user_threads set muted=true where login='bob' and thread_id=${sqlLiteral(t.id)} and dismissed_at is not null returning thread_id`)).toContain(t.id);
  const url="/api/v2/me/marks/thread/"+t.id;
  const key="private-restore-"+root.id;
  const repeat=(target:DispatchProcess)=>call(target,url,{login:"bob",method:"PATCH",body:{dismissed:false},idempotencyKey:key});
  const first=await repeat(previous);
  expect(first.status).toBe(200);
  expect(first.headers.get("Idempotency-Replayed")).toBeNull();
  const original=await first.text();
  expect(JSON.parse(original)).toMatchObject({id:t.id,dismissed:false});
  const snapshot=async()=>jsonRead(await sql(`select json_build_object(
     'key',(select row_to_json(k) from request_keys k where login='bob' and idempotency_key=${sqlLiteral(key)}),
     'mark',(select row_to_json(t) from user_threads t where login='bob' and thread_id=${sqlLiteral(t.id)}),
     'events',(select count(*) from events where type='user_thread_state.updated'))`),"stored key and mark");
  const before=await snapshot();
  expect(before).toMatchObject({key:{status:200},mark:{muted:false,dismissed_at:null}});
  const cross=await repeat(present);
  expect(cross.status).toBe(200);
  expect(cross.headers.get("Idempotency-Replayed")).toBe("?1");
  expect(await cross.text()).toBe(original);
  expect(await snapshot()).toEqual(before);
  expect(await sql(`with removed as (delete from project_access where project_key='VAULT' and principal_kind='person' and principal='bob' returning principal) select principal from removed`)).toBe("bob");
  const deny=async(target:DispatchProcess)=>{
    const answer=await repeat(target);
    expect(answer.status).toBe(404);
    expect(answer.headers.get("Idempotency-Replayed")).toBeNull();
    const text=await answer.text();
    expect(JSON.parse(text)).toMatchObject({code:"THREAD_NOT_FOUND"});
    return text;
  };
  const denied=await deny(previous);
  expect(await deny(present)).toBe(denied);
  expect(await snapshot()).toEqual(before);
  const removed=await call(present,"/api/v1/comments/"+root.id,{method:"DELETE"});
  expect(removed.status).toBe(200);
  const after=await snapshot();
  for(const target of [present,previous]) expect(await deny(target)).toBe(denied);
  expect(await snapshot()).toEqual(after);
  expect(await sql(`with granted as (insert into project_access(project_key,principal_kind,principal,added_by) values ('VAULT','person','bob','{"kind":"user","id":"alice"}'::jsonb) returning principal) select principal from granted`)).toBe("bob");
  for(const target of [previous,present]){
    const restored=await repeat(target);
    expect(restored.status).toBe(200);
    expect(restored.headers.get("Idempotency-Replayed")).toBe("?1");
    expect(await restored.json()).toMatchObject({code:"ANSWER_NOT_KEPT"});
  }
  expect(await snapshot()).toEqual(after);
  receipt("complete",{mode,held:true,declined:[previous,present],deleted:true,unchangedAfterReplay:true});
});

test("legacy refuses Mute and retries Done to the held build @mute-held-legacy", async ({ browser }) => {
  await setup(heldLegacy);
  const issue = await createIssue({ project: "CORE", title: "Held release Dismiss control" });
  const plain = make("comment", await seedCommentThread(issue.key, "Ordinary Dismiss while held", "Land before the hold"), issue.key);
  const ask = await seedOpenAsk();
  await counts(previous, [plain, ask], [plain, ask], []);
  await expectMuteCapability(present, true);
  await expectMuteCapability(previous, undefined);
  await refuseMute(previous, [plain, ask], "NO_ROUTE");
  await refuseMute(present, [plain, ask], "INBOX_MUTE_HELD");

  const legacy = await open(browser, previous, previous);
  const desktop = await open(browser, present, previous);
  const phone = await open(browser, present, present, true);
  const fallback = await open(browser, present, previous);
  try {
    expect(desktop.muteHeld).toBeUndefined();
    expect(phone.muteHeld).toBe(true);
    const before = await mark(plain);
    const row = inboxRow(desktop.page, plain.row);
    await row.hover();
    await expect(row.getByRole("button", { name: /^Dismiss(?::|$)/ })).toBeVisible();
    await expect(row.getByRole("button", { name: /^Mute(?::|$)/ })).toHaveCount(0);
    await row.focus();
    await expect(row).toBeFocused();
    await desktop.page.keyboard.press("m");
    await expectQueriesSettled(desktop.page, desktop.traffic, () => expectInboxCount(desktop.page, 2));
    expect(desktop.mutations, "unknown mute capability must not enable the m key or change a mark").toEqual([]);
    expect(await mark(plain)).toEqual(before);
    receipt("legacy-creation-hidden", { target: previous, row: plain.row });

    await selectRow(phone.page, plain.row);
    const heldControls = await headControls(phone.page);
    await expect(heldControls.getByRole("button", { name: /^Mute(?::|$)/ })).toHaveCount(0);
    await expect(heldControls.getByRole("button", { name: /^Dismiss(?::|$)/ })).toBeVisible();
    await returnToPhoneList(phone.page);
    await pressLegacyMark(legacy.page, plain, false, previous, false);
    await stored(plain, true, false);
    const next = await write(plain, previous, "An ordinary Dismiss returns while mute creation is held", true);
    const ordinary = await stored(plain, false, false);
    expect(ordinary).toMatchObject({ latest: next, unread: true });
    await expect(inboxRow(legacy.page, plain.row)).toBeVisible();
    await pressLegacyMark(legacy.page, plain, false, previous, false);
    await legacyDoneFallback(fallback, plain);
    await pressDone(legacy.page, "done");
    await pressLegacyMark(legacy.page, plain, false, previous, true);
    await stored(plain, false, false);
    await pressDone(legacy.page, "inbox");

    const conventional = await call(previous, dismiss, { body: await seenBody(previous, [ask]) });
    expect(conventional.status).toBe(200);
    expect(await conventional.json()).toMatchObject({ dismissed: 1 });
    const seeded = await sql(`with changed as (
      update user_threads set muted=true where login='alice' and thread_id=${sqlLiteral(ask.id)}
        and dismissed_at is not null and not unread and not muted returning thread_id
    ) select thread_id from changed`);
    expect(seeded).toBe(ask.id);
    receipt("seeded-existing-mute", { row: ask.row, creation: "loopback SQL fixture while both binaries are held or legacy" });
    await reassignMutedAsk(ask);
    await expect(inboxRow(phone.page, ask.id)).toBeVisible();
    await expect(inboxRow(phone.page, ask.row)).toHaveCount(0);
    await enterDoneAfterLegacyRefusal(desktop, ask);
    await capture(desktop.page, "desktop-done-held");
    await enterDoneAfterLegacyRefusal(phone, ask);
    await action(phone.page, ask, "Move to Inbox", true);
    await capture(phone.page, "phone-done-more");

    const restored = await call(previous, dismiss, { body: { threads: [ask.row], restore: true } });
    expect(restored.status).toBe(200);
    expect(await restored.json()).toMatchObject({ dismissed: 1 });
    await stored(ask, false, false);
    await desktop.page.reload();
    await expect(inboxRow(desktop.page, ask.row)).toHaveCount(0);
    await pressDone(desktop.page, "inbox");
    await expect(inboxRow(desktop.page, ask.id)).toBeVisible();
    receipt("complete", { mode, restoredExisting: ask.row, ordinaryDismiss: plain.row });
  } finally {
    await Promise.all([legacy.context.close(), desktop.context.close(), phone.context.close(), fallback.context.close()]);
  }
});

async function threadStateEvents() {
  return jsonRead<string[]>(await sql(`select coalesce(json_agg(id::text order by id), '[]')
    from events where type='user_thread_state.updated' and payload->>'login'='alice'`), "Alice's thread state events");
}

async function replayActiveMute(answer: Response, thread: Thread, alternative: Thread, before: string[]) {
  const key = await answer.request().headerValue("Idempotency-Key");
  const body = answer.request().postData();
  if (!key || !body) unknown("the enabled browser Mute supplied no real key or request body");
  expect(await answer.headerValue("Idempotency-Replayed")).toBeNull();
  const original = await answer.json() as { dismissed: number };
  expect(original.dismissed).toBe(1);
  const committed = await stored(thread, true, true);
  const events = await threadStateEvents();
  expect(events.slice(0, before.length)).toEqual(before);
  expect(events).toHaveLength(before.length + 1);

  const replay = await call(previous, mute, { body, idempotencyKey: key });
  expect(replay.status).toBe(200);
  expect(replay.headers.get("Idempotency-Replayed")).toBe("?1");
  expect(await replay.json()).toMatchObject({ dismissed: original.dismissed });
  expect(await mark(thread)).toEqual(committed);
  expect(await threadStateEvents()).toEqual(events);
  const otherBefore = await mark(alternative);
  const changedBody = await seenBody(present, [alternative]);
  const reused = await call(previous, mute, { body: changedBody, idempotencyKey: key });
  expect(reused.status).toBe(422);
  expect(await reused.json()).toMatchObject({ code: "KEY_REUSED" });
  expect(await mark(thread)).toEqual(committed);
  expect(await mark(alternative)).toEqual(otherBefore);
  expect(await threadStateEvents()).toEqual(events);
  receipt("held-key-replay", {
    row: thread.row, conflictingRow: alternative.row, original: present, replay: previous,
    status: replay.status, reusedStatus: reused.status, eventID: events.at(-1), replayAppended: 0,
  });
}

async function heldMuteReleasesQueue(browser: Browser, attempted: Thread, unrelated: Thread) {
  const tab = await open(browser, present, present);
  try {
    expect(tab.muteHeld).toBe(false);
    const before = await mark(attempted);
    await tab.context.addCookies([{ name: apiPinCookie, value: previous, url: baseUrl }]);
    const refused = await pressMute(tab.page, attempted, false, previous, 503);
    expect(await refused.json()).toMatchObject({ code: "INBOX_MUTE_HELD" });
    expect(await refused.headerValue("Idempotency-Replayed")).toBeNull();
    await expect(inboxRow(tab.page, attempted.row)).toBeVisible();
    await pressLegacyMark(tab.page, unrelated, false, previous, false);
    expect(await mark(attempted)).toEqual(before);
    await stored(unrelated, true, false);
    expect(tab.mutations).toContainEqual({ method: "POST", path: dismiss });
    receipt("held-queue-released", { target: previous, attempted: attempted.row, dismissed: unrelated.row });

    const restore = await call(previous, dismiss, { body: { threads: [unrelated.row], restore: true } });
    expect(restore.status).toBe(200);
    expect(await restore.json()).toMatchObject({ dismissed: 1 });
    const id = await write(unrelated, previous, "A new ordinary reply after the queue control", true);
    expect(await stored(unrelated, false, false)).toMatchObject({ latest: id, unread: true });
  } finally {
    await tab.context.close();
  }
}

async function observeRemoteAnchoredMute(browser: Browser, thread: Thread) {
  const tab = await open(browser, present, present, false, false, thread.row);
  try {
    const row = inboxRow(tab.page, thread.row);
    await expect(row).toBeVisible();
    await expect(row).toHaveAttribute("data-inbox-selected", "true");
    await row.focus();
    await expect(row).toBeFocused();
    expect(new URL(tab.page.url()).searchParams.get("item")).toBe(thread.row);
    const kind = thread.kind === "agent" ? "agent" : "reply";
    const scopedPath = `${donePath}/${kind}/${thread.id}`;
    const seen = tab.page.waitForResponse(answer =>
      answer.request().method() === "GET" && new URL(answer.url()).pathname === scopedPath && answer.status() === 200
    );
    const sent = await call(present, mute, { body: await seenBody(present, [thread]) });
    expect(sent.status).toBe(200);
    expect(await sent.json()).toMatchObject({ dismissed: 1 });
    const scoped = await seen;
    await browserResponse(scoped, present);
    expect(await scoped.json()).toEqual({ muted: true });
    await expect(row).toHaveCount(0);
    expect(tab.navigations(), "remote mute removed the anchored row without a reload").toBe(1);
    expect(tab.mutations, "the observing browser made no Mute or Dismiss request").toEqual([]);
    await stored(thread, true, true);
    receipt("remote-anchored-mute", { target: present, row: thread.row, path: scopedPath, scopedStatus: scoped.status() });

    const restored = await call(previous, dismiss, { body: { threads: [thread.row], restore: true } });
    expect(restored.status).toBe(200);
    expect(await restored.json()).toMatchObject({ dismissed: 1 });
    await stored(thread, false, false);
  } finally {
    await tab.context.close();
  }
}

test("prepared builds suppress recipients and keep muted rows restorable @mute-active-prepared", async ({ browser }) => {
  await setup(activePrepared);
  const issue = await createIssue({ project: "CORE", title: "Inbox notification paths" });
  const answered = await createIssue({ project: "CORE", title: "Answered question" });
  await patchIssue(answered.key, { assignee: "bob" });
  const comment = make("comment", await seedCommentThread(issue.key, "Acceptance root comment", "Initial comment reply"), issue.key);
  const ask = make("ask", await seedAskThread(answered.key, "Acceptance question", "Initial ask comment"), answered.key);
  const message = make("message", await seedMessageThread(issue.key, "Acceptance issue message", "Initial issue message reply"), issue.key);
  const agent = make("agent", await seedAgentThread({ body: "Acceptance agent thread", replies: ["Initial agent reply"] }), "");
  const plainReply = make("comment", await seedCommentThread(issue.key, "Plain dismiss comment", "Initial plain comment reply"), issue.key);
  const plainAgent = make("agent", await seedAgentThread({ body: "Plain dismiss agent", replies: ["Initial plain agent reply"] }), "");
  const muted = [comment, ask, message, agent], plain = [plainReply, plainAgent], all = [...muted, ...plain];
  await counts(present, all, all, []);
  await expectMuteCapability(present, false);
  await expectMuteCapability(previous, true);
  await refuseMute(previous, [comment, agent], "INBOX_MUTE_HELD");
  await heldMuteReleasesQueue(browser, message, plainReply);
  await counts(present, all, all, []);

  const oldBaseline = await open(browser, previous, present);
  const desktop = await open(browser, present, present);
  const phone = await open(browser, present, present, true);
  expect(desktop.muteHeld).toBe(false);
  expect(phone.muteHeld).toBe(false);
  try {
    for (const page of [oldBaseline.page, desktop.page, phone.page]) {
      await expectInboxCount(page, 6);
      await expectAgentBadge(page, 2);
    }
    const listRequest = `${replies}?kind=reply%2Cagent&state=inbox`;
    const countRequest = `${replies}?kind=reply%2Cagent&limit=1`;
    for (const path of [listRequest, countRequest, agentStates]) {
      expect(oldBaseline.inboxReads).toContain(path);
      expect(desktop.inboxReads).toContain(path);
    }
    const beforeRepeat = startupReads(oldBaseline.traffic);
    const [repeat, status] = await Promise.all([
      oldBaseline.page.waitForResponse(answer => {
        const url = new URL(answer.url());
        url.searchParams.sort();
        return url.pathname + url.search === countRequest;
      }),
      oldBaseline.page.evaluate(async path => (await fetch(path, { cache: "no-store" })).status, countRequest),
    ]);
    expect(status).toBe(200);
    await browserResponse(repeat, present);
    await expectQueriesSettled(oldBaseline.page, oldBaseline.traffic, () => expectInboxCount(oldBaseline.page, 6));
    expect(extraReads(beforeRepeat, startupReads(oldBaseline.traffic))[countRequest], "repeat on the real badge route is detected").toBe(1);
    receipt("startup-extra-read-control-rejected", { path: countRequest });
    expect(extraReads(oldBaseline.inboxReads, desktop.inboxReads), "added or repeated Inbox startup reads").toEqual({});
    receipt("startup-reads", { old: oldBaseline.inboxReads, current: desktop.inboxReads });

    const beforeKeyed = await threadStateEvents();
    const committed = await pressMute(desktop.page, comment, false, present, 200, true);
    await replayActiveMute(committed, comment, message, beforeKeyed);
    expect(desktop.navigations(), "the active Mute stayed in its original document").toBe(1);
    expect(desktop.mutations).toEqual([{ method: "POST", path: mute }]);
    await expect(inboxRow(desktop.page, comment.row)).toHaveCount(0);
    await expectInboxCount(desktop.page, 5);
    await stored(comment, true, true);
    await expectInboxCount(phone.page, 5);

    await pressMute(phone.page, agent, true, present, 200);
    await returnToPhoneList(phone.page);
    await expect(inboxRow(phone.page, agent.row)).toHaveCount(0);
    await expectInboxCount(phone.page, 4);
    await assertPageFits(phone.page);
    const askAndMessage = await seenBody(present, [ask, message]);
    const marksBeforeRefusal = [await mark(ask), await mark(message)];
    for (const tab of [desktop, phone]) await expect(inboxRow(tab.page, ask.row)).toBeVisible();
    await inboxRow(desktop.page, ask.row).focus();
    await expect(inboxRow(desktop.page, ask.row)).toBeFocused();
    for (const bad of [
      { ...askAndMessage, restore: true },
      { ...askAndMessage, dismiss_through: new Date().toISOString() },
      { ...askAndMessage, filter: { kind: ["reply"], project: ["CORE"] } },
      { ...askAndMessage, set: { dismissed: false } },
      { ...askAndMessage, items: [{ kind: "thread", id: ask.id, dismissed: false }] },
      { ...askAndMessage, kind: ["reply"] },
      { ...askAndMessage, project: ["CORE"] },
      { threads: askAndMessage.threads, seen_replies: {} },
      { ...askAndMessage, seen_replies: { ...askAndMessage.seen_replies, [ask.row]: {} } },
    ]) {
      const refused = await call(present, mute, { body: bad });
      expect(refused.status).toBe(400);
      const detail = await refused.json();
      expect(detail).toMatchObject({ code: "INVALID_QUERY" });
      expect([await mark(ask), await mark(message)]).toEqual(marksBeforeRefusal);
      receipt("mute-input-refused", {
        fields: Object.keys(bad).sort(), filter: "filter" in bad ? bad.filter : undefined,
        status: refused.status, code: detail.code,
      });
    }
    const narrowed = await call(present, `${mute}?project=CORE`, { body: askAndMessage });
    expect(narrowed.status).toBe(400);
    expect(await narrowed.json()).toMatchObject({ code: "QUERY_KEY_UNKNOWN", key: "project" });
    expect([await mark(ask), await mark(message)]).toEqual(marksBeforeRefusal);
    receipt("mute-query-refused", { status: narrowed.status, key: "project" });
    const batch = await call(present, mute, { body: askAndMessage });
    expect(batch.status).toBe(200);
    expect(await batch.json()).toMatchObject({ dismissed: 2 });
    for (const t of muted) await stored(t, true, true);
    await counts(present, plain, plain, muted);
    for (const tab of [desktop, phone]) await expect(inboxRow(tab.page, ask.row)).toHaveCount(0);

    for (const [round, target] of [previous, present, previous].entries()) {
      const dismissed = await call(target, dismiss, { body: await seenBody(target, plain) });
      expect(dismissed.status).toBe(200);
      expect(await dismissed.json()).toMatchObject({ dismissed: 2 });
      for (const t of plain) await stored(t, true, false);
      for (const t of plain) {
        const id = await write(t, target, `Plain ${t.kind} witness ${round}`, true);
        const after = await stored(t, false, false);
        expect(after.latest).toBe(id);
        expect("unread" in after ? after.unread : !after.read).toBe(true);
      }
      for (const t of muted) {
        const id = await write(t, target, `Muted ${t.kind} witness ${round}`, false);
        if (round === 0 && (t.kind === "comment" || t.kind === "agent")) await proveHiddenReadControl(t, id);
        const after = await stored(t, true, true);
        expect(muteViolation(after, id), `${target} ${t.row} after write ${id}`).toBeNull();
      }
      await counts(target, plain, plain, muted);
      if (target === previous) await counts(present, plain, plain, muted);
      for (const side of [present, previous]) {
        const done = await assertDoneRead(side, muted);
        population(done, muted, `${side} dedicated Done read`);
      }
      for (const page of [desktop.page, phone.page]) {
        await expectInboxCount(page, 2);
        await expectAgentBadge(page, 1);
        for (const t of plain) {
          await expect(inboxRow(page, t.row)).toBeVisible();
          await expect(inboxRow(page, t.row).locator("[aria-label='Unread']")).toHaveCount(1);
        }
        for (const t of muted) await expect(inboxRow(page, t.row)).toHaveCount(0);
      }
      receipt("write-round", { round: round + 1, writer: target, temporary: plain.map(t => t.row), muted: muted.map(t => t.row) });
    }

    await pressDone(desktop.page, "done");
    await expectDoneRow(desktop.page, comment);
    await reloadDone(desktop, present, muted);
    await expectInboxCount(desktop.page, 2);
    await capture(desktop.page, "desktop-done-after-reload");
    await pressDone(phone.page, "done");
    await expectDoneRow(phone.page, agent);
    await reloadDone(phone, present, muted);

    const older = await open(browser, previous, previous, false, true);
    try {
      await reloadDone(older, previous, muted);
      await pressLegacyMark(older.page, comment, false, previous, true);
      await expect(inboxRow(older.page, comment.row)).toHaveCount(0);
      await pressDone(older.page, "inbox");
      await expect(inboxRow(older.page, comment.row)).toBeVisible();
      receipt("prepared-browser-restored", { target: previous, row: comment.row });
    } finally {
      await older.context.close();
    }
    await pressLegacyMark(phone.page, agent, true, present, true);
    await returnToPhoneList(phone.page);
    await expect(inboxRow(phone.page, agent.row)).toHaveCount(0);
    for (const t of [ask, message]) {
      const restored = await call(previous, dismiss, { body: { restore: true, threads: [t.row] } });
      expect(restored.status).toBe(200);
      expect(await restored.json()).toMatchObject({ dismissed: 1 });
    }
    for (const t of muted) await stored(t, false, false);
    await counts(previous, all, plain, []);
    await counts(present, all, plain, []);
    for (const [index, t] of muted.entries()) {
      if (t.kind === "comment" || t.kind === "agent") await observeRemoteAnchoredMute(browser, t);
      const target = index % 2 === 0 ? previous : present;
      const id = await write(t, target, `Restored ${t.kind} witness`, true);
      const after = await stored(t, false, false);
      expect(after.latest).toBe(id);
      expect("unread" in after ? after.unread : !after.read).toBe(true);
    }
    await counts(present, all, all, []);
    await counts(previous, all, all, []);
    await pressDone(phone.page, "inbox");
    await expect(inboxRow(phone.page, agent.row)).toBeVisible();
    await expectInboxCount(phone.page, 6);
    await expectAgentBadge(phone.page, 2);
    await assertPageFits(phone.page);
    const reassigned = await seedOpenAsk();
    const mutedAsk = await call(present, mute, { body: await seenBody(present, [reassigned]) });
    expect(mutedAsk.status).toBe(200);
    expect(await mutedAsk.json()).toMatchObject({ dismissed: 1 });
    await reassignMutedAsk(reassigned);
    await expect(inboxRow(phone.page, reassigned.id)).toBeVisible();
    await expect(inboxRow(phone.page, reassigned.row)).toHaveCount(0);
    await expectInboxCount(phone.page, 7);
    await pressDone(phone.page, "done");
    await reloadDone(phone, present, [reassigned]);
    const preparedPhone = await open(browser, previous, previous, true, true);
    try {
      await reloadDone(preparedPhone, previous, [reassigned]);
      await pressLegacyMark(preparedPhone.page, reassigned, true, previous, true);
      await returnToPhoneList(preparedPhone.page);
      await expect(inboxRow(preparedPhone.page, reassigned.row)).toHaveCount(0);
      await stored(reassigned, false, false);
      await pressDone(preparedPhone.page, "inbox");
      await expect(inboxRow(preparedPhone.page, reassigned.id)).toBeVisible();
    } finally {
      await preparedPhone.context.close();
    }
    await outsider();
    receipt("complete", { mode, rows: all.map(t => t.row), muted: muted.length, control: plain.length, finalThreadUnread: 6, reassigned: reassigned.row });
  } finally {
    await Promise.all([oldBaseline.context.close(), desktop.context.close(), phone.context.close()]);
  }
});
