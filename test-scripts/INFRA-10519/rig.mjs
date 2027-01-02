import fs from "node:fs"; import net from "node:net"; import cp from "node:child_process";
export const T = process.env.RIG ?? process.env.TMPDIR + "/rig-10519", PG = "postgres://legion_test@127.0.0.1:5544/";
export const NATS = fs.readFileSync(T + "/natsd.log", "utf8").match(/client connections on (\S+)/)[1].replace(/^/, "nats://");
export const LISTENER = 47400;
export const psql = (db, sql) => { const r = cp.spawnSync("psql", [PG + db + "?sslmode=disable", "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", sql], { encoding: "utf8" }); if (r.status) throw new Error(r.stderr); return r.stdout.trim(); };
export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
export const until = async (what, f, ms = 20000, step = 50) => { const end = Date.now() + ms; let last; while (Date.now() < end) { try { last = await f(); if (last) return last; } catch (e) { last = String(e); } await sleep(step); } throw new Error("timeout waiting for " + what + "; last=" + JSON.stringify(last)?.slice(0, 600)); };
const envOf = (pid) => Object.fromEntries(fs.readFileSync(`/proc/${pid}/environ`, "utf8").split("\0").filter(Boolean).map((l) => [l.slice(0, l.indexOf("=")), l.slice(l.indexOf("=") + 1)]));
const pids = (bin) => { try { return cp.execSync(`pgrep -f 'dev-stack\\.[A-Za-z0-9]*/bin/${bin}$'`, { encoding: "utf8" }).trim().split("\n"); } catch { return []; } };
// The environment of a program of the dev stack that uses this rig's own PostgreSQL. Another stack in the pod is not read.
const stack = (bin) => {
  const own = pids("dispatch").find((p) => envOf(p).DATABASE_URL?.includes("127.0.0.1:5544/")); if (!own) throw new Error("the dev stack of this rig does not run");
  const dir = (p) => fs.readFileSync(`/proc/${p}/cmdline`, "utf8").split("\0")[0].replace(/\/bin\/[^/]*$/, "");
  return envOf(pids(bin).find((p) => dir(p) === dir(own)));
};
const launch = (name, bin, env, args = []) => { const fd = fs.openSync(`${T}/${name}.log`, "a"); const p = cp.spawn(bin, args, { env, stdio: ["ignore", fd, fd], cwd: T, detached: true }); fs.closeSync(fd); p.unref(); fs.writeFileSync(`${T}/${name}.pid`, String(p.pid)); return p.pid; };
const alive = (pid) => { try { if (!/\/builds\//.test(fs.readFileSync(`/proc/${pid}/cmdline`, "utf8"))) return false; return !/\) Z /.test(fs.readFileSync(`/proc/${pid}/stat`, "utf8")); } catch { return false; } };
export const stop = async (name, sig = "SIGTERM") => { const pid = +fs.readFileSync(`${T}/${name}.pid`, "utf8"); if (alive(pid)) process.kill(pid, sig); await until(name + " to exit", () => !alive(pid), 90000); };
export const K = import.meta.dir;
export const ELEVEN = fs.readFileSync(K + "/eleven.txt", "utf8").trim().split("\n"), PGLOG = T + "/pg/pg.log";
export const startListener = async () => { const e = stack("listener"); delete e.ENVOY_LISTEN_FD; launch("listener", T + "/builds/listener", { ...e, NATS_URLS: NATS, ENVOY_LISTEN_HOST: "127.0.0.1", ENVOY_LISTEN_PORT: String(LISTENER), ENVOY_PORT: String(LISTENER), PORT: String(LISTENER), ENVOY_PUBLIC_URL: `http://127.0.0.1:${LISTENER}` }); };
export const builds = {};
// The build <dir> of builds/, as its binary and its web pages: part is head or previous.
export const use = (dir, part) => { const o = `${T}/builds/${dir}/stackout`; builds.it = { bin: o + (part === "previous" ? "/previous/dispatch" : "/bin/dispatch"), dist: `${o}/web-${part}/dist` }; };
const KEY = T + "/shared.key"; if (!fs.existsSync(KEY)) fs.writeFileSync(KEY, Buffer.from(crypto.getRandomValues(new Uint8Array(32))).toString("base64"));
export const start = async (name, build, port, db, extra = {}) => {
  const env = { ...stack("dispatch"), DATABASE_URL: PG + db + "?sslmode=disable", DISPATCH_LISTEN_HOST: "127.0.0.1", DISPATCH_PORT: String(port), DISPATCH_SERVER_URL: `http://127.0.0.1:${port}`, DISPATCH_DEV_SIGNIN_SHARED_KEY: fs.readFileSync(KEY, "utf8"), DISPATCH_WEB_DIST: builds[build].dist, NATS_URLS: NATS, ENVOY_URL: `http://127.0.0.1:${LISTENER}`, ENVOY_MACHINE_ID: "tst-" + name, ...extra };
  delete env.DISPATCH_LISTEN_FD;
  const pid = launch(name, builds[build].bin, env);
  const s = { name, pid, url: `http://127.0.0.1:${port}`, port, db };
  await until(name + " healthz", async () => { if (!alive(pid)) throw new Error("dead: " + fs.readFileSync(`${T}/${name}.log`, "utf8").slice(-400)); return (await fetch(s.url + "/healthz")).status === 200; }, 120000, 200);
  return s;
};
export const signIn = async (s, login) => { const r = await fetch(`${s.url}/auth/_dev/signin?login=${encodeURIComponent(login)}`, { redirect: "manual" }); return r.headers.getSetCookie().map((c) => c.split(";")[0]).join("; "); };
export const api = async (s, cookie, method, path, body, headers = {}) => { const r = await fetch(s.url + path, { method, headers: { cookie, origin: s.url, "content-type": "application/json", ...headers }, body: body === undefined ? undefined : JSON.stringify(body) }); const t = await r.text(); let j; try { j = JSON.parse(t); } catch { j = t; } return { status: r.status, body: j }; };
export const fresh = (db) => { psql("postgres", `drop database if exists ${db} with (force)`); psql("postgres", `create database ${db}`); };
export const logHas = (name, re) => fs.readFileSync(`${T}/${name}.log`, "utf8").split("\n").filter((l) => re.test(l));
export const must = async (s, c, m, p, b, want = [200, 201, 204]) => { const r = await api(s, c, m, p, b); if (!want.includes(r.status)) throw new Error(`${m} ${p}: ${r.status} ${JSON.stringify(r.body).slice(0, 400)}`); return r.body; };
export const GH = "http://127.0.0.1:18921";
export const gh = async (repos) => { const r = await fetch(GH + "/__fixture/repos", { method: "PUT", body: JSON.stringify(repos) }); if (!r.ok) throw new Error("gh fixture " + r.status + " " + await r.text()); };
export const ghPatch = async (repo, patch) => { const r = await fetch(`${GH}/__fixture/repos/${repo}`, { method: "PATCH", body: JSON.stringify(patch) }); if (!r.ok) throw new Error("gh patch " + r.status + " " + await r.text()); };
export const ghRequests = async () => (await fetch(GH + "/__fixture/requests")).json();
export const appEnv = { DISPATCH_APP_CLIENT_ID: "Iv1.tester", DISPATCH_APP_PEM_B64: fs.readFileSync(T + "/app.pem", "utf8"), DISPATCH_GITHUB_API_BASE: GH, DISPATCH_GITHUB_WEB_ORIGIN: "http://localhost:18921" };
export const raw = (subject, body) => new Promise((res, rej) => { const u = new URL(NATS), s = net.connect(+u.port, u.hostname), b = Buffer.from(body); let out = ""; s.on("data", (x) => { out += x; if (/PONG/.test(out)) { s.end(); res("published"); } else if (/-ERR/.test(out)) { s.end(); rej(new Error(out)); } }); s.on("error", rej); s.on("connect", () => { s.write(`CONNECT {"verbose":false,"pedantic":false,"name":"tst"}\r\nPUB ${subject} ${b.length}\r\n`); s.write(b); s.write("\r\nPING\r\n"); }); });
let n = 0; const run = Date.now().toString(36);
export const publish = async (subject, payload, id = `tst-${run}-${++n}`) => { await raw(subject, JSON.stringify({ event_id: id, source: "github", source_event_id: id, topic: subject, dedupe_key: id, issued_at: Date.now(), payload_summary: "test", payload: JSON.stringify(payload), trace_id: "tst" })); return id; };
// A request to JetStream, and its answer.
export const ask = (subject, body = "") => new Promise((res, rej) => { const u = new URL(NATS), s = net.connect(+u.port, u.hostname), b = Buffer.from(body), inbox = "_INBOX.tst." + run + "." + ++n; let out = ""; const t = setTimeout(() => { s.destroy(); rej(new Error("no answer to " + subject + ": " + out.slice(0, 300))); }, 15000);
  s.on("error", rej); s.on("data", (x) => { out += x; const m = out.match(/MSG \S+ 1 (\d+)\r\n/); if (!m) return; const got = out.slice(m.index + m[0].length); if (Buffer.byteLength(got) < +m[1]) return; clearTimeout(t); s.end(); res(JSON.parse(Buffer.from(got).subarray(0, +m[1]).toString())); });
  s.on("connect", () => { s.write(`CONNECT {"verbose":false,"pedantic":false,"name":"tst"}\r\nSUB ${inbox} 1\r\nPUB ${subject} ${inbox} ${b.length}\r\n`); s.write(b); s.write("\r\n"); }); });
// Takes the events of a subject off every stream that holds it, and answers how many went.
export const purge = async (filter) => { let gone = 0; const names = (await ask("$JS.API.STREAM.NAMES", JSON.stringify({ subject: filter }))).streams ?? []; if (!names.length) throw new Error("no stream holds " + filter);
  for (const x of names) { const r = await ask("$JS.API.STREAM.PURGE." + x, JSON.stringify({ filter })); if (!r.success) throw new Error("purge " + x + ": " + JSON.stringify(r)); gone += r.purged; } return gone; };
export const token = () => stack("dispatch").DISPATCH_AGENT_TOKEN;
export const CLI = { older: T + "/cli-older/node_modules/@sjawhar/pi-envoy/bin/dispatch", newer: T + "/cli-newer/node_modules/@sjawhar/pi-envoy/bin/dispatch", december: T + "/cli-december/node_modules/@sjawhar/pi-envoy/bin/dispatch" };
export const cli = async (s, which, args, { session = "tst-session-1", tok } = {}) => { const env = { PATH: process.env.PATH, HOME: T + "/clihome", TMPDIR: process.env.TMPDIR, DISPATCH_URL: s.url, DISPATCH_TOKEN: tok ?? token(), DISPATCH_SESSION_ID: session, DISPATCH_HOST: "omp", ENVOY_URL: `http://127.0.0.1:${LISTENER}` }; return new Promise((res) => { const p = cp.spawn(CLI[which], args, { env, cwd: T + "/clihome" }); let out = "", err = ""; p.stdout.on("data", (d) => out += d); p.stderr.on("data", (d) => err += d); p.on("close", (code) => res({ code, out: out.trim(), err: err.trim() })); }); };
export const sha = (c) => c.repeat(40).slice(0, 40);
export const C = { before: "b0".repeat(20), head: "4ead".repeat(10), merge: "3e96".repeat(10), later: "1a7e".repeat(10), last: "1a57".repeat(10), other: "0de5".repeat(10) };
export const REPO = "acme/widgets";
export const fixture = (key, extra = {}) => ({ [REPO]: { contents: "write", actions: "read", pull_requests: "write", installation_id: 7001, default_branch: "main", branches: ["main"], database_id: 424201, pulls: { 31: { head_sha: C.head, merged: true, state: "closed", title: `${key}: the widget turns`, head_ref: `legion/${key}`, base_sha: C.before, merge_commit_sha: C.merge, merged_at: "2027-01-01T20:00:00Z", updated_at: "2027-01-01T20:00:00Z", messages: [`${key}: the widget turns`] }, ...(extra.pulls ?? {}) }, commit_pulls: { [C.head]: [31], [C.merge]: [31] }, commits: Object.values(C), branch_commits: { main: [C.before, C.merge, C.later, C.last], [C.before]: [C.before], [C.merge]: [C.before, C.merge], [C.later]: [C.before, C.merge, C.later], [C.last]: [C.before, C.merge, C.later, C.last], [C.other]: [C.other] } } });
export const pullIds = async (n) => { const r = await (await fetch(`${GH}/repos/${REPO}/pulls/${n}`, { headers: { authorization: "token ghs_fake_7001" } })).json(); return { pull_repository_id: String(r.base?.repo?.id ?? 0), pull_request_id: String(r.id ?? 0), raw: r }; };
export const prEvent = async (n, over) => { const ids = await pullIds(n); const p = ids.raw; return { kind: "pr", repo: REPO, number: String(n), author: "octocat", title: p.title, body: p.body ?? "", url: p.html_url, head_ref: p.head.ref, head_sha: p.head.sha, head_repo: REPO, base_ref: "main", pull_repository_id: ids.pull_repository_id, pull_request_id: ids.pull_request_id, ...over }; };
export const headRow = (db, n) => psql(db, `select coalesce((select format('%s at %s, issue %s by %s', state, left(head_sha, 8), coalesce(issue_key, 'none'), attribution_source) from pull_request_heads where lower(repo) = '${REPO}' and number = ${n}), 'no row')`);
export const setup = async (s, project) => {
  const ada = await signIn(s, "ada@example.com");
  await must(s, ada, "POST", "/api/v1/projects", { key: project, name: "Widgets" });
  const repo = await must(s, ada, "PUT", `/api/v1/projects/${project}/default-repository`, { repo: REPO });
  const made = await must(s, ada, "POST", "/api/v1/issues", { project, title: "The widget turns", status: "in_progress" });
  const key = made.key ?? made.issue.key;
  const tok = await api(s, ada, "POST", "/api/v2/me/agent-tokens", { name: "t" + Date.now(), scopes: ["person", "settings"] });
  return { ada, key, tok: tok.body.token ?? tok.body.secret ?? tok.body.value, repo: repo.repo };
};

// Takes the eleven tables and the functions that name them out of a database. After drop-tables a migration does it, and this finds nothing.
export const dropEleven = (db) => { const re = ELEVEN.join("|"); psql(db, `do $$ declare r record; begin for r in select p.oid::regprocedure::text f from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prosrc ~ '\\m(${re}|delivery_change_log|delivery_change_log_pending|delivery_changes_drain)\\M' loop execute 'drop function if exists '||r.f||' cascade'; end loop; end $$; drop table if exists ${ELEVEN.join(", ")} cascade;`); };
// What PostgreSQL logged for a database since byte <pos> of its log: the errors, and the statements that name one of the eleven.
export const pgRead = (db, pos) => {
  const fd = fs.openSync(PGLOG, "r"), n = fs.statSync(PGLOG).size - pos, buf = Buffer.alloc(n); fs.readSync(fd, buf, 0, n, pos); fs.closeSync(fd);
  const ent = buf.toString("utf8").split(/\n(?=\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3} UTC )/).filter((e) => e.includes("/" + db + "/")), nm = ent.filter((e) => new RegExp(`\\b(${ELEVEN.join("|")})\\b`).test(e)), errors = {};
  for (const e of ent) { const m = e.match(/ERROR:\s+([0-9A-Z]{5}): ([^\n]*)/); if (m) { const k = m[1] + " " + m[2].slice(0, 110); errors[k] = (errors[k] ?? 0) + 1; } }
  return { errors, naming: nm.length, lookups: nm.filter((x) => /CREATE INDEX %I/.test(x)).length };
};
