// c-write-recipients driver (INFRA-6331). Written for the check at 91ff3ea5 and first run at b488cdad
// (build Job 20261228T054531Z-b488cdad034a-1a3b); ported to a55149ac, where envoy-client speaks
// nats.js v3 (@nats-io/transport-node) and the write answers are built in api/core/write_recipients.go.
// Runs each dispatch write through a recording proxy, reads what Dispatch delivered
// (events.published_destinations, the NATS subjects it published, the fake Envoy's sends,
// comment/message delivery rows, the person's Inbox), and compares each answer with them.
// Usage: bun driver.ts <dispatchUrl> <natsUrl> <envoyUrl> <databaseUrl> <evidenceDir>
import { mkdtempSync, rmSync, writeFileSync, appendFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const [dispatchUrl, natsUrl, envoyUrl, databaseUrl, evidence] = process.argv.slice(2);
if (!dispatchUrl || !natsUrl || !envoyUrl || !databaseUrl || !evidence) {
  console.error("usage: driver.ts <dispatchUrl> <natsUrl> <envoyUrl> <databaseUrl> <evidenceDir>");
  process.exit(2);
}
const agentToken = process.env.WR_AGENT_TOKEN ?? "";
const headCliDir = process.env.WR_HEAD_CLI_DIR ?? "";
const oldCli = process.env.WR_OLD_CLI ?? "";
const arm = process.env.WR_ARM ?? "check";
const phases = new Set((process.env.WR_PHASES ?? "writes,old,help").split(","));
const helpCliDir = process.env.WR_HELP_CLI_DIR ?? headCliDir;
const natsModule = process.env.WR_NATS_MODULE ?? "";
// The harness lives outside the checkout, so the checkout's @nats-io/transport-node entry file is named at run time.
const { connect } = await import(natsModule);

type Json = Record<string, any>;
const origin = new URL(dispatchUrl).origin;
const findings: string[] = [];
const observations: Json[] = [];
const log = (line: string) => console.log(line);
const note = (line: string) => console.log(`   ${line}`);
function finding(code: string, where: string, detail: string) {
  const line = `${code}@${where}`;
  findings.push(line);
  console.log(`C_WRITE_RECIPIENTS_FINDING ${line} — ${detail}`);
}
function record(name: string, value: unknown) {
  appendFileSync(join(evidence, "records.jsonl"), `${JSON.stringify({ name, value })}\n`);
}

// ---------- recording proxy between the CLI and Dispatch ----------
let currentLabel = "setup";
const exchanges: Json[] = [];
// Each write's request headers and body, kept in memory only (they hold the token), so a write can be replayed.
const sentRequests = new Map<number, { headers: Headers; body: ArrayBuffer | undefined; method: string; path: string }>();
const proxy = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const target = new URL(url.pathname + url.search, dispatchUrl);
    const headers = new Headers(request.headers);
    headers.delete("host");
    const body =
      request.method === "GET" || request.method === "HEAD" ? undefined : await request.arrayBuffer();
    const answer = await fetch(target, { body, headers, method: request.method, redirect: "manual" });
    const bytes = await answer.arrayBuffer();
    const text = new TextDecoder().decode(bytes);
    sentRequests.set(exchanges.length, { body, headers: new Headers(headers), method: request.method, path: url.pathname + url.search });
    exchanges.push({
      label: currentLabel,
      method: request.method,
      path: url.pathname + url.search,
      prefer: request.headers.get("prefer"),
      user_agent: request.headers.get("user-agent"),
      status: answer.status,
      preference_applied: answer.headers.get("preference-applied"),
      idempotency_key: request.headers.get("idempotency-key"),
      idempotency_replayed: answer.headers.get("idempotency-replayed"),
      response: text.length > 200_000 ? `${text.slice(0, 200_000)}…` : text,
    });
    const out = new Headers(answer.headers);
    out.delete("content-encoding");
    out.delete("content-length");
    return new Response(bytes, { headers: out, status: answer.status });
  },
});
const proxyUrl = `http://127.0.0.1:${proxy.port}`;

// ---------- Dispatch, Envoy, NATS, database helpers ----------
async function call(method: string, path: string, headers: Record<string, string>, body?: Json) {
  const response = await fetch(new URL(path, dispatchUrl), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? headers : { ...headers, "Content-Type": "application/json" },
    method,
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${text}`);
  if (text === "") return undefined;
  // The setup is not under test: it reads a wrapped answer ({value, write_recipients}) too, so the
  // wrap-object control reaches the older command's writes.
  const parsed = JSON.parse(text);
  const wrapped = parsed !== null && typeof parsed === "object" && !Array.isArray(parsed) && "value" in parsed && "write_recipients" in parsed;
  return wrapped ? parsed.value : parsed;
}
const asSession = (session: string, method: string, path: string, body?: Json) =>
  call(method, path, { Authorization: `Bearer ${agentToken}` }, body === undefined ? undefined : { ...body, actor: { id: session, kind: "session" } });
const asAgent = (path: string) => call("GET", path, { Authorization: `Bearer ${agentToken}` });
async function signIn(login: string): Promise<string> {
  const response = await fetch(new URL(`/auth/_dev/signin?login=${encodeURIComponent(login)}`, dispatchUrl), { redirect: "manual" });
  const cookie = response.headers.getSetCookie().find((h) => h.startsWith("dsession="))?.split(";")[0];
  if (response.status !== 302 || cookie === undefined) throw new Error(`sign-in ${login}: ${response.status}`);
  return cookie;
}
async function envoy(method: string, path: string, body?: unknown) {
  const response = await fetch(new URL(path, envoyUrl), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
    method,
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`fake Envoy ${method} ${path}: ${response.status} ${text}`);
  return text === "" ? undefined : JSON.parse(text);
}
async function psql(statement: string): Promise<string> {
  const child = Bun.spawn(["psql", databaseUrl, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-tA", "-c", statement], { stderr: "pipe", stdout: "pipe" });
  const [code, stdout, stderr] = await Promise.all([child.exited, new Response(child.stdout).text(), new Response(child.stderr).text()]);
  if (code !== 0) throw new Error(`psql exited ${code}: ${stderr.trim()}`);
  return stdout.trim();
}
const psqlJson = async (statement: string) => JSON.parse((await psql(`select coalesce(json_agg(t), '[]'::json) from (${statement}) t`)) || "[]") as Json[];

const decoder = new TextDecoder();
const codec = { decode: (data: Uint8Array) => decoder.decode(data) };
const nats = await connect({ name: "c-write-recipients", servers: natsUrl });
const published: { subject: string; event_id: string; seq: number }[] = [];
let natsSeq = 0;
const subscription = nats.subscribe("notifications.>");
void (async () => {
  for await (const message of subscription) {
    let eventId = "";
    try {
      eventId = String((JSON.parse(codec.decode(message.data)) as Json).event_id ?? "");
    } catch {}
    published.push({ event_id: eventId, seq: ++natsSeq, subject: message.subject });
  }
})();
await nats.flush();

function subjectMatches(pattern: string, subject: string): boolean {
  const p = pattern.split("."), s = subject.split(".");
  for (let i = 0; i < p.length; i++) {
    if (p[i] === ">") return s.length > i;
    if (i >= s.length) return false;
    if (p[i] !== "*" && p[i] !== s[i]) return false;
  }
  return p.length === s.length;
}

// ---------- CLI runs ----------
async function runCli(command: string[], argv: string[], token: string, session: string) {
  const home = mkdtempSync(join(tmpdir(), "wr-cli-"));
  try {
    const child = Bun.spawn([...command, ...argv], {
      env: { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: session, DISPATCH_TOKEN: token, DISPATCH_URL: proxyUrl, HOME: home, PATH: process.env.PATH ?? "" },
      stderr: "pipe", stdout: "pipe", stdin: "ignore",
    });
    const killer = setTimeout(() => child.kill(), 120_000);
    const [code, stdout, stderr] = await Promise.all([child.exited, new Response(child.stdout).text(), new Response(child.stderr).text()]);
    clearTimeout(killer);
    return { code, stderr, stdout };
  } finally {
    rmSync(home, { force: true, recursive: true });
  }
}
const headCli = ["bun", join(headCliDir, "bin/dispatch.ts")];
const oldCliCommand = [oldCli];

// ---------- setup ----------
const person = "alice@example.com";
const S = { claimant: "ses-claimant", elsewhere: "ses-elsewhere", holder: "ses-role-holder", personShell: "ses-alice-shell", subscriber: "ses-subscriber", writer: "ses-writer" };
const role = "demo-reviewer";
log("== setup");
const cookie = await signIn(person);
const asPerson = (method: string, path: string, body?: Json) => call(method, path, { Cookie: cookie, Origin: origin }, body);
await envoy("PUT", "/__fixture/sessions", Object.values(S).map((id) => ({
  capabilities: ["steer"], machine_id: "wr-e2e", session_id: id, title: id, ...(id === S.holder ? { roles: [role] } : {}),
})));
const claimed = await envoy("PUT", `/__fixture/role-claims/${role}`);
await envoy("PUT", "/__fixture/interests", [
  { session_id: S.subscriber, topics: ["notifications.dispatch.issue.WR-1.>"] },
  { session_id: S.elsewhere, topics: ["notifications.dispatch.issue.WR-9.>"] },
]);
const interests = (await envoy("GET", "/v1/interests/")) as Json[];
await asPerson("POST", "/api/v1/projects", { key: "WR", name: "Write recipients" });
const wr1 = (await asPerson("POST", "/api/v1/issues", { project: "WR", spec: "# Retry order\n\nThe publisher retries the denied destination last.\n", title: "Claimed and followed" })) as Json;
const wr2 = (await asPerson("POST", "/api/v1/issues", { project: "WR", title: "Claimed and followed by nobody" })) as Json;
const K1 = String(wr1.key), K2 = String(wr2.key);
await asSession(S.claimant, "POST", `/api/v1/issues/${K1}/claim`, {});
const root = (await asSession(S.claimant, "POST", `/api/v1/issues/${K1}/comments`, { body: "Thread root by the claimant: is the retry order right?" })) as Json;
const minted = (await asPerson("POST", "/api/v1/me/agent-tokens", { name: "wr-person", scopes: ["person"] })) as Json;
const personToken = String(minted.token);
const issue1 = (await asAgent(`/api/v1/issues/${K1}`)) as Json;
const issue2 = (await asAgent(`/api/v1/issues/${K2}`)) as Json;
note(`person ${person}; sessions ${Object.values(S).join(", ")}; role ${role} claimed ${JSON.stringify(claimed)}`);
note(`interests ${JSON.stringify(interests)}`);
note(`${K1} claim=${JSON.stringify(issue1.claim?.actor ?? null)} route=${JSON.stringify(issue1.route ?? null)} assignee=${JSON.stringify(issue1.assignee ?? null)}`);
note(`${K2} claim=${JSON.stringify(issue2.claim?.actor ?? null)} route=${JSON.stringify(issue2.route ?? null)} assignee=${JSON.stringify(issue2.assignee ?? null)}`);
note(`thread root ${root.id} by ${S.claimant}`);
record("setup", { K1, K2, claimed, interests, issue1_claim: issue1.claim ?? null, issue2_claim: issue2.claim ?? null, root: root.id, sessions: S });
if (issue1.claim?.actor?.id !== S.claimant) { console.error(`setup: ${K1} is not claimed by ${S.claimant}`); process.exit(2); }
if (issue2.claim) { console.error(`setup: ${K2} is claimed`); process.exit(2); }

// ---------- one write ----------
const maxEventId = async () => Number((await psql("select coalesce(max(id), 0) from events")) || 0);
const deliveryRows = async () => ({
  comment: await psqlJson("select comment_id, target, attempt, delivery, session_id, envelope_id, state, error, resolve_error from comment_deliveries order by created_at, target, attempt"),
  message: await psqlJson("select * from message_deliveries"),
});
const inbox = async () => ((await asPerson("GET", "/api/v1/inbox")) as Json[]) ?? [];
const sends = async () => ((await envoy("GET", "/__fixture/sends")) as Json[]) ?? [];
const publishes = async () => ((await envoy("GET", "/__fixture/publishes")) as Json[]) ?? [];
const rowKey = (row: Json) => JSON.stringify([row.comment_id ?? row.message_id, row.target ?? "", row.attempt]);
const inboxKey = (row: Json) => JSON.stringify(row);

// A person writes through the web app (cookie), not the dispatch command: the command always acts as a session.
interface Write { label: string; argv: string[]; as: "writer" | "person"; issue: string; cli?: string[]; web?: { method: string; path: string; body: Json } }

async function webWrite(web: { method: string; path: string; body: Json }) {
  const response = await fetch(new URL(web.path, proxyUrl), {
    body: JSON.stringify(web.body),
    headers: { Cookie: cookie, Origin: origin, "Content-Type": "application/json" },
    method: web.method,
  });
  const text = await response.text();
  return { code: response.ok ? 0 : 1, stderr: response.ok ? "" : text, stdout: `HTTP ${response.status}` };
}

async function settle(afterId: number): Promise<Json[]> {
  const deadline = Date.now() + 45_000;
  for (;;) {
    const events = await psqlJson(`select id, type, issue_key, artifact_id, project_key, actor, published_at is not null as published, published_destinations, publish_error, refused_destinations, payload->>'id' as item_id from events where id > ${afterId} order by id`);
    const pendingRows = Number(await psql("select count(*) from comment_deliveries where state = 'pending'"));
    const unpublished = events.filter((event) => !event.published && event.publish_error === null);
    if ((unpublished.length === 0 && pendingRows === 0) || Date.now() > deadline) {
      await Bun.sleep(2_500);
      return psqlJson(`select id, type, issue_key, artifact_id, project_key, actor, published_at is not null as published, published_destinations, publish_error, refused_destinations, payload->>'id' as item_id from events where id > ${afterId} order by id`);
    }
    await Bun.sleep(200);
  }
}

function answerOf(label: string): { found: boolean; answers: Json[]; items: Json[]; known: boolean; eventIds: number[] } {
  const writes = exchanges.filter((x) => x.label === label && x.method !== "GET" && x.status >= 200 && x.status < 300);
  const answers: Json[] = [];
  let found = false, known = true;
  const items: Json[] = [];
  const eventIds: number[] = [];
  for (const x of writes) {
    let body: any;
    try { body = JSON.parse(x.response); } catch { continue; }
    const recipients = body && typeof body === "object" && !Array.isArray(body) ? body.write_recipients : undefined;
    answers.push({ method: x.method, path: x.path, prefer: x.prefer, status: x.status, write_recipients: recipients ?? null, has_value_member: body && typeof body === "object" && "value" in body });
    if (recipients === undefined) continue;
    found = true;
    known &&= recipients.known === true && Array.isArray(recipients.items);
    for (const item of recipients.items ?? []) items.push(item);
    for (const id of recipients.event_ids ?? []) eventIds.push(id);
  }
  return { answers, eventIds, found, items, known };
}

function recipientLine(stdout: string): string | undefined {
  return stdout.split("\n").find((line) => line.startsWith("Recipients:"));
}

async function runWrite(w: Write): Promise<Json> {
  const actor = w.web ? `${person}, web app` : w.as === "person" ? person : S.writer;
  log(`== write ${w.label}: ${w.web ? `${w.web.method} ${w.web.path} ${JSON.stringify(w.web.body)}` : `dispatch ${w.argv.join(" ")}`}  (as ${actor})`);
  const before = { events: await maxEventId(), inbox: new Set((await inbox()).map(inboxKey)), nats: natsSeq, publishes: (await publishes()).length, rows: await deliveryRows(), sends: (await sends()).length };
  currentLabel = w.label;
  const run = w.web ? await webWrite(w.web) : await runCli(w.cli ?? headCli, w.argv, w.as === "person" ? personToken : agentToken, w.as === "person" ? S.personShell : S.writer);
  currentLabel = "between";
  note(`exit ${run.code}`);
  for (const line of run.stdout.trimEnd().split("\n")) note(`stdout: ${line}`);
  for (const line of run.stderr.trimEnd().split("\n").filter(Boolean)) note(`stderr: ${line}`);
  const events = await settle(before.events);
  // what Dispatch delivered
  const subjectsByEvent = new Map<number, string[]>();
  for (const p of published.filter((p) => p.seq > before.nats)) {
    const id = Number(String(p.event_id).replace(/^dispatch-/, ""));
    if (!events.some((e) => e.id === id)) continue;
    subjectsByEvent.set(id, [...(subjectsByEvent.get(id) ?? []), p.subject]);
  }
  const rowsAfter = await deliveryRows();
  const oldKeys = new Set([...before.rows.comment, ...before.rows.message].map(rowKey));
  const newRows = [...rowsAfter.comment, ...rowsAfter.message].filter((row) => !oldKeys.has(rowKey(row)));
  const newSends = (await sends()).slice(before.sends);
  const newPublishes = (await publishes()).slice(before.publishes);
  const inboxAfter = await inbox();
  const newInbox = inboxAfter.filter((row) => !before.inbox.has(inboxKey(row)));
  const delivered = { persons: new Map<string, string>(), roles: new Map<string, Set<string>>(), sessions: new Map<string, string>() };
  for (const event of events) {
    const subjects = new Set<string>([...(subjectsByEvent.get(event.id) ?? [])]);
    for (const subject of subjects) {
      if (subject.startsWith("notifications.agent.")) delivered.sessions.set(subject.slice("notifications.agent.".length), `NATS ${subject} (event ${event.id} ${event.type})`);
      else if (subject.startsWith("notifications.role.")) {
        const r = subject.slice("notifications.role.".length);
        if (!delivered.roles.has(r)) delivered.roles.set(r, new Set());
      } else if (subject.startsWith("notifications.dispatch.")) {
        for (const interest of interests) {
          if ((interest.topics as string[]).some((topic) => subjectMatches(topic, subject))) {
            delivered.sessions.set(interest.session_id, `NATS ${subject} (event ${event.id} ${event.type}), which ${interest.session_id}'s interest ${JSON.stringify(interest.topics)} reaches`);
          }
        }
      }
    }
  }
  for (const row of newRows) {
    const target = String(row.target ?? "");
    if (target.startsWith("role:")) {
      const r = target.slice(5);
      const holders = delivered.roles.get(r) ?? new Set<string>();
      if (row.session_id) holders.add(String(row.session_id));
      // The check: a role whose holder Dispatch finds only when it delivers is named as the role,
      // and the delivery record names the holder. A sent attempt whose record names none fails.
      else if (row.state === "sent") finding("ROLE_DELIVERY_WITHOUT_HOLDER", `${w.label}:role:${r}`, `the delivery record of role:${r} attempt ${row.attempt} is ${row.state} and names no holder`);
      delivered.roles.set(r, holders);
    } else if (target.startsWith("session:") && (row.state === "sent" || row.state === "queued")) {
      delivered.sessions.set(target.slice(8), `delivery row ${target} attempt ${row.attempt} ${row.state}`);
    }
  }
  const roleHolders = new Set([...delivered.roles.values()].flatMap((h) => [...h]));
  for (const send of newSends) {
    if (!roleHolders.has(send.target_session)) delivered.sessions.set(send.target_session, `Envoy send ${send.idempotency_key}`);
  }
  for (const row of newInbox) delivered.persons.set(person, `Inbox row ${JSON.stringify({ id: row.id, kind: row.kind ?? row.type })}`);
  // what the answer named
  const answer = answerOf(w.label);
  const line = recipientLine(run.stdout);
  const named = { persons: new Set<string>(), roles: new Map<string, Set<string>>(), sessions: new Set<string>() };
  for (const item of answer.items) {
    if (item.kind === "person") named.persons.add(item.id);
    else if (item.kind === "session") named.sessions.add(item.id);
    else if (item.kind === "role") {
      const holders = named.roles.get(item.id) ?? new Set<string>();
      if (item.session_id) holders.add(item.session_id);
      for (const attempt of item.attempts ?? []) if (attempt.session_id) holders.add(attempt.session_id);
      named.roles.set(item.id, holders);
    }
  }
  const where = w.label;
  if (run.code !== 0) finding("CLI_FAILED", where, `exit ${run.code}`);
  if (!answer.found) finding("ANSWER_WITHOUT_RECIPIENTS", where, `no write answer of this command carried write_recipients (${answer.answers.length} write answers)`);
  if (answer.found && line === undefined && !w.web) finding("RECIPIENT_LINE_MISSING", where, `the answer named ${answer.items.length === 0 ? "nobody" : answer.items.map((i) => `${i.kind}:${i.id}`).join(", ")}, and the command printed no Recipients line`);
  if (answer.found && line !== undefined) {
    if (answer.known && answer.items.length === 0 && line !== "Recipients: nobody.") finding("RECIPIENT_LINE_MISMATCH", where, `known empty answer printed ${JSON.stringify(line)}`);
    for (const item of answer.items) if (!line.includes(`${item.kind}:${item.id}`)) finding("RECIPIENT_LINE_MISMATCH", `${where}:${item.kind}:${item.id}`, `the answer names it and the printed line does not: ${line}`);
  }
  // compare with the deliveries
  const holderOfNamedRole = (session: string) => [...named.roles.entries()].find(([r, holders]) => holders.has(session) || (delivered.roles.get(r)?.has(session) ?? false));
  for (const [session, how] of delivered.sessions) {
    if (named.sessions.has(session)) continue;
    if (holderOfNamedRole(session)) continue;
    finding("RECIPIENT_OMITTED", `${where}:session:${session}`, `the write reached session:${session} (${how}); the answer does not name it`);
  }
  for (const [r, holders] of delivered.roles) {
    if (!named.roles.has(r)) finding("RECIPIENT_OMITTED", `${where}:role:${r}`, `the delivery record targets role:${r} (holders ${[...holders].join(",") || "none named"}); the answer does not name it`);
  }
  for (const p of delivered.persons.keys()) if (!named.persons.has(p)) finding("RECIPIENT_OMITTED", `${where}:person:${p}`, `the write reached person:${p} (${delivered.persons.get(p)}); the answer does not name it`);
  for (const session of named.sessions) if (!delivered.sessions.has(session) && ![...delivered.roles.values()].some((h) => h.has(session))) finding("RECIPIENT_EXTRA", `${where}:session:${session}`, `the answer names session:${session}; Dispatch delivered nothing to it`);
  for (const [r, holders] of named.roles) {
    if (!delivered.roles.has(r)) finding("RECIPIENT_EXTRA", `${where}:role:${r}`, `the answer names role:${r}; Dispatch delivered nothing to it`);
    const deliveredHolders = delivered.roles.get(r) ?? new Set();
    for (const h of holders) if (deliveredHolders.size > 0 && !deliveredHolders.has(h)) finding("ROLE_HOLDER_MISMATCH", `${where}:role:${r}`, `the answer names holder ${h}; the delivery record names ${[...deliveredHolders].join(",")}`);
  }
  for (const p of named.persons) if (!delivered.persons.has(p)) finding("RECIPIENT_EXTRA", `${where}:person:${p}`, `the answer names person:${p}; no Inbox row came`);
  const observation = {
    label: w.label, argv: w.argv, as: w.as, exit: run.code, stdout: run.stdout, stderr: run.stderr, recipient_line: line ?? null,
    answer: { found: answer.found, known: answer.known, items: answer.items, event_ids: answer.eventIds, answers: answer.answers },
    delivered: {
      events: events.map((e) => ({ id: e.id, type: e.type, published: e.published, published_destinations: e.published_destinations, publish_error: e.publish_error, nats_subjects: subjectsByEvent.get(e.id) ?? [] })),
      sessions: Object.fromEntries(delivered.sessions), roles: Object.fromEntries([...delivered.roles].map(([r, h]) => [r, [...h]])), persons: Object.fromEntries(delivered.persons),
      delivery_rows: newRows, envoy_sends: newSends.map((s) => ({ target_session: s.target_session, idempotency_key: s.idempotency_key, source: s.source })), envoy_publishes: newPublishes.map((p) => ({ topic: p.topic })), inbox_rows: newInbox.map((r) => ({ id: r.id, kind: r.kind ?? r.type })),
    },
  };
  observations.push(observation);
  record(`write ${w.label}`, observation);
  console.log(`C_WRITE_RECIPIENTS_WRITE ${JSON.stringify({ label: w.label, line: line ?? null, known: answer.known, named: answer.items.map((i) => `${i.kind}:${i.id}`), delivered_sessions: [...delivered.sessions.keys()], delivered_roles: Object.fromEntries([...delivered.roles].map(([r, h]) => [r, [...h]])), delivered_persons: [...delivered.persons.keys()], events: events.map((e) => `${e.id}:${e.type}`) })}`);
  return observation;
}

const idOf = (label: string): string => {
  for (const x of exchanges.filter((e) => e.label === label && e.method !== "GET" && e.status < 300)) {
    try {
      const body = JSON.parse(x.response);
      const id = body?.id ?? body?.value?.id ?? body?.comment?.id ?? body?.ask?.id ?? body?.message?.id;
      if (id) return String(id);
    } catch {}
  }
  return "";
};

// The role mention sent again under its Idempotency-Key once Dispatch has delivered it: Dispatch then
// knows the holder, so the answer must name the role with the holder its delivery record names.
async function replayRoleMention() {
  const label = "2r-mention-role-replay";
  const original = observations.find((o) => o.label === "2-mention-role");
  const index = exchanges.findIndex((x) => x.label === "2-mention-role" && x.method === "POST" && String(x.path).endsWith("/comments"));
  const sent = sentRequests.get(index);
  if (original === undefined || sent === undefined) {
    finding("REPLAY_NOT_RUN", label, "no recorded role-mention write");
    return;
  }
  log(`== write ${label}: the same ${sent.method} ${sent.path} again under Idempotency-Key ${exchanges[index].idempotency_key}, after its delivery`);
  const before = await maxEventId();
  currentLabel = label;
  const response = await fetch(new URL(sent.path, proxyUrl), { body: sent.body, headers: sent.headers, method: sent.method });
  await response.text();
  currentLabel = "between";
  const events = await settle(before);
  const answer = answerOf(label);
  const replayed = exchanges.filter((x) => x.label === label).map((x) => x.idempotency_replayed);
  note(`status ${response.status}; Idempotency-Replayed ${JSON.stringify(replayed)}; new events ${events.length}`);
  const deliveredRoles = original.delivered.roles as Record<string, string[]>;
  const deliveredSessions = Object.keys(original.delivered.sessions);
  const named = answer.items.map((i) => `${i.kind}:${i.id}`);
  if (!answer.found) finding("ANSWER_WITHOUT_RECIPIENTS", label, "the replayed answer carries no write_recipients");
  if (events.length !== 0) finding("REPLAY_WROTE", label, `the replay recorded ${events.length} new events`);
  for (const item of answer.items) {
    if (item.kind === "role") {
      const holders = deliveredRoles[item.id] ?? [];
      const holder = typeof item.session_id === "string" ? item.session_id : null;
      if (holders.length > 0 && holder === null) finding("ROLE_HOLDER_NOT_NAMED", `${label}:role:${item.id}`, `the delivery record names ${holders.join(",")}; the replayed answer names no holder`);
      else if (holder !== null && !holders.includes(holder)) finding("ROLE_HOLDER_MISMATCH", `${label}:role:${item.id}`, `the answer names holder ${holder}; the delivery record names ${holders.join(",") || "none"}`);
      else note(`role:${item.id} named with holder ${holder}; the delivery record names ${holders.join(",")}`);
    } else if (item.kind === "session" && !deliveredSessions.includes(item.id)) {
      finding("RECIPIENT_EXTRA", `${label}:session:${item.id}`, `the replayed answer names session:${item.id}; Dispatch delivered the write to ${deliveredSessions.join(",") || "no session"}`);
    }
  }
  for (const session of deliveredSessions) if (!named.includes(`session:${session}`)) finding("RECIPIENT_OMITTED", `${label}:session:${session}`, "the write reached it; the replayed answer does not name it");
  for (const r of Object.keys(deliveredRoles)) if (!named.includes(`role:${r}`)) finding("RECIPIENT_OMITTED", `${label}:role:${r}`, "the delivery record targets it; the replayed answer does not name it");
  const observation = { label, replay_of: "2-mention-role", status: response.status, idempotency_replayed: replayed, new_events: events.length, answer: { found: answer.found, known: answer.known, items: answer.items, event_ids: answer.eventIds }, delivered: original.delivered };
  observations.push(observation);
  record(`write ${label}`, observation);
  console.log(`C_WRITE_RECIPIENTS_WRITE ${JSON.stringify({ label, line: null, known: answer.known, named: answer.items.map((i) => `${i.kind}:${i.id}${i.session_id ? ` holder ${i.session_id}` : ""}`), delivered_sessions: deliveredSessions, delivered_roles: deliveredRoles, delivered_persons: Object.keys(original.delivered.persons), events: events.map((e) => `${e.id}:${e.type}`) })}`);
}

function artifactVersions(list: unknown, slug: string): { line: string; versions: number } {
  const doc = Array.isArray(list) ? list.find((a) => a?.slug === slug) : undefined;
  const versions = Array.isArray(doc?.versions) ? doc.versions.length : 0;
  return { line: doc === undefined ? "" : `${slug} listed with ${versions} versions`, versions };
}

// ---------- phases ----------
if (phases.has("writes")) {
  const writes: Write[] = [
    { label: "1-comment", argv: ["comment", "--issue", K1, "--body", "A comment that mentions nobody."], as: "writer", issue: K1 },
    { label: "2-mention-role", argv: ["comment", "--issue", K1, "--body", "Please review the retry order.", "--mention-role", role], as: "writer", issue: K1 },
    { label: "3a-agent-reply", argv: ["comment", "--issue", K1, "--reply-to", String(root.id), "--body", "The agent's reply in the claimant's thread."], as: "writer", issue: K1 },
    { label: "W1-person-comment", argv: [], as: "person", issue: K1, web: { method: "POST", path: `/api/v1/issues/${K1}/comments`, body: { body: "A person's comment on the claimed issue." } } },
    { label: "W2-person-reply", argv: [], as: "person", issue: K1, web: { method: "POST", path: `/api/v1/issues/${K1}/comments`, body: { body: "A person's reply in the claimant's thread.", reply_to: String(root.id) } } },
    { label: "4-message", argv: ["message", "--issue", K1, "--body", "The build is green."], as: "writer", issue: K1 },
    { label: "5-ask", argv: ["ask", "--issue", K1, "--question", "Ship the retry order as written, or hold it for a review?", "--option", "Ship: Release now.", "--option", "Hold: Wait for a review."], as: "writer", issue: K1 },
    { label: "6-doc", argv: ["artifact", "--issue", K1, "--name", "notes.md", "--content", "# Notes\n\nVersion one.\n"], as: "writer", issue: K1 },
    { label: "6b-doc-version", argv: ["doc-edit", "--issue", K1, "--artifact", "notes-md", "--ops-json", JSON.stringify([{ op: "replace", find: "Version one.", with: "Version two." }])], as: "writer", issue: K1 },
    { label: "7-unfollowed", argv: ["comment", "--issue", K2, "--body", "A comment on an issue nobody claims or follows."], as: "writer", issue: K2 },
  ];
  for (const w of writes) await runWrite(w);
  await replayRoleMention();
}

if (phases.has("old")) {
  log("== the older dispatch command against this server");
  const versionRun = await runCli(oldCliCommand, ["--version"], agentToken, S.writer);
  note(`old CLI --version: exit ${versionRun.code} ${versionRun.stdout.trim().slice(0, 120)} ${versionRun.stderr.trim()}`);
  // The old command's own document, so this phase needs nothing from the writes phase.
  const oldDoc = "old-notes-md";
  const oldWrites: { label: string; argv: string[]; read: (id: string) => string; kind: string; text?: string }[] = [
    { kind: "comment", label: "old-comment", argv: ["comment", "--issue", K1, "--body", "Old CLI: a comment."], read: (id) => `/api/v1/comments/${id}` },
    { kind: "comment", label: "old-mention-role", argv: ["comment", "--issue", K1, "--body", "Old CLI: please review.", "--mention-role", role], read: (id) => `/api/v1/comments/${id}` },
    { kind: "comment", label: "old-reply", argv: ["comment", "--issue", K1, "--reply-to", String(root.id), "--body", "Old CLI: a reply in the thread."], read: (id) => `/api/v1/comments/${id}` },
    { kind: "message", label: "old-message", argv: ["message", "--issue", K1, "--body", "Old CLI: a message."], read: (id) => `/api/v1/messages/${id}` },
    { kind: "ask", label: "old-ask", argv: ["ask", "--issue", K1, "--question", "Old CLI: ship it?", "--option", "Ship: Now.", "--option", "Hold: Later."], read: (id) => `/api/v1/asks/${id}` },
    { kind: "artifact", label: "old-doc", argv: ["artifact", "--issue", K1, "--name", "old-notes.md", "--content", "# Old notes\n\nVersion one.\n"], read: () => `/api/v1/issues/${K1}/artifacts`, text: "Version one." },
    { kind: "artifact", label: "old-doc-version", argv: ["doc-edit", "--issue", K1, "--artifact", oldDoc, "--ops-json", JSON.stringify([{ op: "replace", find: "Version one.", with: "Version two, by the older command." }])], read: () => `/api/v1/issues/${K1}/artifacts`, text: "Version two, by the older command." },
    { kind: "comment", label: "old-unfollowed", argv: ["comment", "--issue", K2, "--body", "Old CLI: a comment nobody gets."], read: (id) => `/api/v1/comments/${id}` },
  ];
  for (const w of oldWrites) {
    log(`== old ${w.label}: dispatch ${w.argv.join(" ")}`);
    currentLabel = w.label;
    const run = await runCli(oldCliCommand, w.argv, agentToken, S.writer);
    currentLabel = "between";
    note(`exit ${run.code}`);
    for (const l of run.stdout.trimEnd().split("\n")) note(`stdout: ${l}`);
    for (const l of run.stderr.trimEnd().split("\n").filter(Boolean)) note(`stderr: ${l}`);
    const wire = exchanges.filter((x) => x.label === w.label && x.method !== "GET").map((x) => ({ method: x.method, path: x.path, prefer: x.prefer, status: x.status, user_agent: x.user_agent, has_write_recipients: x.response.includes('"write_recipients"'), has_value_member: (() => { try { const b = JSON.parse(x.response); return !!b && typeof b === "object" && !Array.isArray(b) && "value" in b; } catch { return false; } })() }));
    const id = idOf(w.label);
    let readBack = "";
    let storedVersions = 0;
    if (id || w.kind === "artifact") {
      try {
        const body: unknown = await asAgent(w.read(id));
        if (w.kind === "artifact") {
          const listed = artifactVersions(body, oldDoc);
          readBack = listed.line;
          storedVersions = listed.versions;
        } else readBack = JSON.stringify(body).includes(id) ? `read back ${id}` : "";
      } catch (error) {
        readBack = "";
        note(`read back failed: ${(error as Error).message}`);
      }
    }
    if (w.kind === "artifact") {
      const text = await asAgent(`/api/v1/issues/${K1}/artifacts/${oldDoc}/text`).then((b) => JSON.stringify(b)).catch((error: Error) => `read failed: ${error.message}`);
      note(`${oldDoc} text read back: ${text.slice(0, 200)}`);
      if (!text.includes(w.text ?? "")) readBack = "";
    }
    const printedId = /([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/.exec(run.stdout)?.[1] ?? "";
    note(`wire ${JSON.stringify(wire)}; answer id ${id || "(none)"}; printed id ${printedId || "(none)"}; ${readBack || "nothing read back"}`);
    const problems: string[] = [];
    if (run.code !== 0) problems.push(`exit ${run.code}`);
    if (/undefined|null|NaN|\[object Object\]/.test(run.stdout)) problems.push("printed undefined/null/[object Object]");
    if (w.kind !== "artifact" && (!id || printedId !== id)) problems.push(`printed id ${printedId || "none"} is not the stored id ${id || "none"}`);
    const printedVersion = Number(/\bversion (\d+)/.exec(run.stdout)?.[1] ?? 0);
    if (w.kind === "artifact" && printedVersion !== storedVersions) problems.push(`printed version ${printedVersion || "none"}; the store lists ${storedVersions}`);
    if (!readBack) problems.push("nothing read back");
    if (problems.length > 0) finding("OLD_CLI", w.label, problems.join("; "));
    record(`old ${w.label}`, { argv: w.argv, exit: run.code, stdout: run.stdout, stderr: run.stderr, wire, id, printed_id: printedId, read_back: readBack, problems });
  }
}

if (phases.has("help")) {
  log("== --help of each write command");
  const rules: { cmd: string; option: string; phrases: string[] }[] = [
    { cmd: "comment", option: "--mention", phrases: ["Links to agents and roles notify them", "Person mentions put the thread in the person's Inbox"] },
    { cmd: "comment", option: "--mention-role", phrases: ["The audience shows who matches when Dispatch answers"] },
    { cmd: "comment", option: "--mention-person", phrases: ["Puts the thread in the person's Inbox"] },
    { cmd: "comment", option: "--reply-to", phrases: ["Replies can reach thread participants and the issue's routed session"] },
    { cmd: "comment", option: "--reply-to-ask", phrases: ["Ask followers receive replies from agents too", "returns the thread to each participating person's Inbox"] },
    { cmd: "message", option: "--in-reply-to", phrases: ["The CLI prints the people, sessions and roles selected when the write ran", "Nobody means the audience was known and empty"] },
    { cmd: "ask", option: "(description)", phrases: ["Dispatch selects a person from the explicit recipient, issue assignee or project default"] },
    { cmd: "ask", option: "--question", phrases: ["When the result lists an audience, Dispatch calculates it"] },
    { cmd: "artifact", option: "--name", phrases: ["The CLI prints the people, sessions and roles selected when the write ran", "Nobody means the audience was known and empty"] },
    { cmd: "doc-edit", option: "--ops-json", phrases: ["The CLI prints the people, sessions and roles selected when the write ran", "Nobody means the audience was known and empty"] },
    { cmd: "follow", option: "(description)", phrases: ["Posting in a comment thread also follows it", "You receive a person's replies"] },
  ];
  // The --mention rule sits in --body's text in the head's help ("Links to agents and roles notify them"); read it there too.
  const texts = new Map<string, string>();
  for (const cmd of new Set(rules.map((r) => r.cmd))) {
    const run = await runCli(["bun", join(helpCliDir, "bin/dispatch.ts")], [cmd, "--help"], agentToken, S.writer);
    texts.set(cmd, run.stdout);
    writeFileSync(join(evidence, `help-${cmd}.txt`), run.stdout);
  }
  const blockOf = (text: string, option: string): string => {
    const lines = text.split("\n");
    if (option === "(description)") {
      const flags = lines.indexOf("Flags:");
      return lines.slice(0, flags < 0 ? lines.length : flags).join("\n");
    }
    const start = lines.findIndex((l) => l.startsWith(`  ${option} `) || l === `  ${option}`);
    if (start < 0) return "";
    let end = start + 1;
    while (end < lines.length && !/^  --/.test(lines[end]) && lines[end] !== "") end++;
    return lines.slice(start, end).join("\n");
  };
  for (const rule of rules) {
    const text = texts.get(rule.cmd) ?? "";
    let block = blockOf(text, rule.option);
    if (rule.cmd === "comment" && rule.option === "--mention") block += `\n${blockOf(text, "--body")}`;
    const missing = rule.phrases.filter((p) => !block.includes(p));
    if (block === "") finding("HELP_OPTION_MISSING", `help:${rule.cmd}:${rule.option}`, "the option is not in the help");
    else if (missing.length > 0) finding("HELP_RULE_MISSING", `help:${rule.cmd}:${rule.option}`, `beside the option the help lacks: ${missing.map((m) => JSON.stringify(m)).join(", ")}`);
    else note(`help ${rule.cmd} ${rule.option}: states ${rule.phrases.map((p) => JSON.stringify(p)).join(" + ")}`);
    record(`help ${rule.cmd} ${rule.option}`, { block, missing });
  }
}

writeFileSync(join(evidence, "exchanges.json"), JSON.stringify(exchanges.map((x) => ({ ...x })), null, 1));
writeFileSync(join(evidence, "observations.json"), JSON.stringify(observations, null, 1));
writeFileSync(join(evidence, "nats-published.json"), JSON.stringify(published, null, 1));
console.log(`C_WRITE_RECIPIENTS_SUMMARY ${JSON.stringify({ arm, phases: [...phases], writes: observations.length, findings })}`);
subscription.unsubscribe();
await nats.close();
proxy.stop(true);
process.exit(findings.length === 0 ? 0 : 1);
