
// Envoy's messages through the real program, launcher, listener and agent (INFRA-8609).
// job.sh puts this behind the first part of HubLead's live.mjs: the daemon, the pod and the way to the model.
const envoy = JSON.parse(await until("the listener", () => fs.existsSync(path.join(need("LIVE_DIR"), "envoy.json")) && fs.readFileSync(path.join(process.env.LIVE_DIR, "envoy.json"), "utf8"), 300000));
const ask = async (method, p, body) => {
  const r = await fetch(envoy.control + p, { method, body: body && JSON.stringify(body) });
  const t = await r.text();
  if (!r.ok) throw new Error(`${method} ${p}: ${r.status} ${t.slice(0, 200)}`);
  return t && JSON.parse(t);
};
fs.copyFileSync(need("ENVOY_AGENT"), path.join(S, "volume/envoy-agent"));
fs.chmodSync(path.join(S, "volume/envoy-agent"), 0o755);
const LOCAL = `/legion/scratch/state/${ROLE}/agent/beside/envoy.sock`;
Object.assign(env, { ENVOY_URL: envoy.listener, ENVOY_NATS_URL: envoy.nats, LIVE_TOKEN: envoy.token, ENVOY_AGENT_SOCKET: LOCAL });
const besideOrder = [["/legion/envoy-agent"]];

// Requests to the model while "failing" is set get an error that no program tries again.
let failing = false, refusedRequests = 0;
const [pass] = proxy.listeners("request");
proxy.removeAllListeners("request");
proxy.on("request", (req, res) => {
  if (!failing || req.method !== "POST") return pass(req, res);
  refusedRequests++;
  req.resume();
  req.on("end", () => { res.writeHead(400, { "content-type": "application/json" }); res.end(JSON.stringify({ type: "error", error: { type: "invalid_request_error", code: "invalid_request_error", message: "planted by the acceptance run" } })); });
});

// What the model reads: how often each word is in the user's part of the newest request that has a conversation.
const userText = (body) => {
  const out = [];
  const take = (c) => typeof c === "string" ? out.push(c) : Array.isArray(c) ? c.forEach((b) => typeof b?.text === "string" && b.type !== "tool_result" && out.push(b.text)) : 0;
  for (const m of body.messages ?? body.input ?? []) if (m.role === "user") take(m.content);
  return out.join("\n");
};
const readByModel = () => {
  const all = requests.map((r) => { try { return userText(JSON.parse(r.text)); } catch { return ""; } });
  return all.findLast((t) => t.length > 0) ?? "";
};
const count = (whole, word) => whole.split(word).length - 1;
let sentNumber = 0;
const RUN = crypto.randomBytes(3).toString("hex").toUpperCase();
const sent = [];
async function mail(more = "Answer OK only. Never repeat the code word.") {
  const word = `MARK${RUN}N${String(++sentNumber).padStart(3, "0")}E`;
  for (let n = 0; ; n++) {
    try { await ask("POST", "/send", { target: conversation, text: `Code word ${word}. ${more}` }); break; }
    catch (e) { if (n > 60) throw e; await sleep(500); }
  }
  sent.push(word);
  return word;
}
// An order of the daemon to the launcher, by the socket that say() uses.
async function daemonSays(body) {
  const c = await connect(fs.globSync(path.join(S, "roles", ROLE, "private", "*", "agent.sock")).find((x) => x.includes(generationName())));
  return new Promise((r) => { readline.createInterface({ input: c }).once("line", (l) => { c.destroy(); r(JSON.parse(l)); }); c.write(JSON.stringify({ v: 1, id: crypto.randomUUID(), ...body }) + "\n"); });
}
const lines = () => one.lines;
const turnsOf = (from) => lines().slice(from).filter((l) => l.update.sessionUpdate === "_turn_started").length;
const ownTurnsOf = (from) => { const l = lines().slice(from), tries = new Set(l.filter((x) => x.update.sessionUpdate === "user_message_chunk" && x.update._meta?.[L + "actingFor"] === "legion").map((x) => x.update.messageId)); return l.filter((x) => x.update.sessionUpdate === "_turn_started" && !tries.has(x.update.messageId)).length; };
const running = () => { const k = kinds(lines()); return k.lastIndexOf("_turn_started") > k.lastIndexOf("turn_complete"); };
const quiet = async (ms = 4000) => { let since = Date.now(); await until("a quiet agent", () => { if (running()) since = Date.now(); return Date.now() - since > ms; }, 400000); };
const has = (word) => lines().some((l) => l.update.sessionUpdate === "user_message_chunk" && JSON.stringify(l.update.content).includes(word));
// The lines since the beginning of the conversation, also those from before a restart.
const everSaid = async (word) => { const c = await new Client("past").join("watch"), all = await c.history(c.first, c.last); c.leave(); return all.filter((l) => l.update.sessionUpdate === "user_message_chunk" && JSON.stringify(l.update.content).includes(word)).length; };
const atEnvoy = () => ask("GET", `/consumer/${conversation}`);
const confirmed = async () => { const c = await ask("GET", `/consumer/${conversation}`); return c.pending === 0 && c.unconfirmed === 0 && c.confirmed > 0 && c; };
const programs = () => execFileSync("ps", ["-eo", "pid,args"]).toString().split("\n").map((l) => l.trim().split(/\s+/)).filter((l) => l[1] === "/legion/envoy-agent").map((l) => Number(l[0]));
async function joinAgain() {
  one = await until("a client at the new launcher", () => new Client("one").join("write").catch(() => 0), 90000);
}
async function podAgain() {
  launcher.kill("SIGKILL");
  await until("the end of the connection", () => one.closed, 20000);
  await sleep(1000);
  await startLauncher();
  await startAgent(conversation, besideOrder);
  await joinAgain();
}
const LONG = (n) => `Run exactly this shell command in the foreground, with a timeout of 120 seconds, and wait for it: sleep ${n} && echo SLEPT. Then answer with its output only.`;
const inTool = () => { const from = kinds(lines()).lastIndexOf("_turn_started"); return from >= 0 && kinds(lines().slice(from)).includes("tool_call"); };
// Where one word is: its lines in the hub, and every row of every file of the agent and the launcher that names it.
async function trace(words) {
  const c = await new Client("trace").join("watch"), all = await c.history(c.first, c.last);
  c.leave();
  const files = [];
  const walk = (d) => { for (const e of fs.readdirSync(d, { withFileTypes: true })) { const f = path.join(d, e.name); if (e.isDirectory()) { if (e.name !== "node_modules") walk(f); } else if (e.isFile() && e.name !== "log" && fs.statSync(f).size < 5e7) files.push(f); } };
  walk(S);
  for (const word of words) {
    note(`  TRACE ${word}`);
    const mine = all.filter((l) => JSON.stringify(l.update).includes(word)), ids = new Set(mine.map((l) => l._meta?.[L + "deliveryId"] ?? l.update._meta?.[L + "deliveryId"] ?? l.update.messageId).filter(Boolean));
    for (const l of all.filter((l) => mine.includes(l) || [...ids].some((id) => JSON.stringify(l).includes(id)))) note("    hub", JSON.stringify({ kind: l.update.sessionUpdate, meta: l._meta, own: l.update._meta, id: l.update.messageId, state: l.update.state }).slice(0, 600));
    for (const f of files) {
      const rows = fs.readFileSync(f, "utf8").split("\n");
      rows.forEach((row, i) => {
        if (!row.includes(word) && ![...ids].some((id) => row.includes(id))) return;
        let o; try { o = JSON.parse(row); } catch { o = undefined; }
        const at = o && { type: o.type, op: o.operation, uuid: o.uuid, parent: o.parentUuid, prompt: o.promptId, time: o.timestamp ?? o.at, role: o.message?.role, attached: o.attachment?.type, source: o.attachment?.source_uuid };
        note("    file", path.relative(S, f), i + 1, at && at.time ? JSON.stringify(at) : row.slice(Math.max(0, row.indexOf(word) - 200), row.indexOf(word) + 200).slice(0, 500));
      });
    }
  }
}
// Each word is once in what the model reads next, and Envoy holds nothing.
async function onceEach(words) {
  const c = await until("Envoy to hold nothing", confirmed, 240000).catch((e) => ({ error: e.message }));
  check("every message is confirmed at Envoy", !c.error, c.error ? await ask("GET", `/consumer/${conversation}`) : c);
  await quiet();
  const before = requests.length;
  await say(conversation, "Answer OK only.");
  await until("a request to the model", () => requests.length > before, 120000);
  await quiet();
  const whole = readByModel(), n = words.map((w) => count(whole, w));
  const lost = words.filter((_, i) => n[i] === 0), twice = words.filter((_, i) => n[i] > 1);
  check("each message is once in what the model reads", words.length > 0 && !lost.length && !twice.length, { sent: words.length, once: n.filter((x) => x === 1).length, lost, twice });
  if (lost.length || twice.length) await trace([...lost, ...twice].slice(0, 6)).catch((e) => note("  no trace:", e.message));
}

let conversation, one, page = "";
// Dispatch's side: the page that dispatch_live_test.go holds.
const dispatchAt = JSON.parse(await until("Dispatch's side", () => fs.existsSync(path.join(process.env.LIVE_DIR, "dispatch.json")) && fs.readFileSync(path.join(process.env.LIVE_DIR, "dispatch.json"), "utf8"), 300000)).control;
const dispatch = async (method, p) => {
  const r = await fetch(dispatchAt + p, { method }), t = await r.text();
  if (!r.ok) throw new Error(`${method} ${p}: ${r.status} ${t.slice(0, 200)}`);
  return t && JSON.parse(t);
};
const pageState = () => dispatch("GET", "/state");
const openPage = () => until("the page opens", () => dispatch("POST", `/open/${conversation}`).catch((e) => { note("   ", e.message); return sleep(1000).then(() => 0); }), 120000);
const good = (s) => s.dials.filter((d) => !d.error);
const sameAsFresh = async (what) => {
  let page = "", fresh = "";
  const ok = await until(what, async () => { page = (await pageState()).text; fresh = (await dispatch("GET", "/fresh")).text; return page === fresh && page !== "" || sleep(700).then(() => 0); }, 40000).catch(() => false);
  const p = page.split("\n"), f = fresh.split("\n"), at = p.findIndex((l, i) => l !== f[i]);
  check(what, !!ok, ok ? { lines: p.length } : { page: p.slice(Math.max(0, at - 1), at + 3), fresh: f.slice(Math.max(0, at - 1), at + 3) });
};
const lossAt = (n) => until("the loss at Dispatch", async () => { const s = await pageState(); return good(s)[n]?.ended && s; }, 180000);
const backWith = (n, word) => until("the view has joined again", async () => { const s = await pageState(); return s.joined && good(s).length === n && s.text.includes(word) && s; }, 60000);
// Where a file goes that the caller of the run gets back (--artifacts).
const ART = need("LIVE_ART");
const keep = (name, data) => { fs.mkdirSync(path.dirname(path.join(ART, name)), { recursive: true }); fs.writeFileSync(path.join(ART, name), data); };
// A client that keeps the text of each session/update as it came, without the JSON-RPC envelope.
let respelled = 0;
class Tap extends Client {
  constructor(name) { super(name); this.raw = []; }
  async open() {
    await super.open();
    readline.createInterface({ input: this.conn }).on("line", (l) => {
      const m = JSON.parse(l);
      if (m.method !== "session/update") return;
      const at = l.indexOf('"params":') + 9, text = l.slice(at, l.lastIndexOf("}"));
      let same = false;
      try { same = JSON.stringify(JSON.parse(text)) === JSON.stringify(m.params); } catch {}
      if (!same) respelled++;
      this.raw.push(same ? text : JSON.stringify(m.params));
    });
    return this;
  }
}
const jsonl = (rows) => rows.map((r) => (typeof r === "string" ? r : JSON.stringify(r)) + "\n").join("");
const SHELF = ["// shelf.js: what stands on the shelf.", 'export const place = "north";', "export const limit = 12;", "", "export const first = [", ...["apple", "pear", "plum", "quince", "cherry", "mango", "fig", "grape"].map((x) => `  "${x}",`), "];", "", "export const second = [", ...["bread", "rice", "oats", "salt", "honey", "beans", "flour", "tea"].map((x) => `  "${x}",`), "];", "", "export function count() {", "  return first.length + second.length;", "}", "", "// end of shelf.js"].join("\n");
const TODO = `with exactly these three entries: "Count the lines", "Name the file", "Tell the result". The first one is in progress, the others wait. Then, in a further call, the first is completed and the second is in progress. Then, in a further call, the second is completed and the third is in progress. Leave it so. Do not do the work of the entries, and answer DONE only.`;
const acts = (page) => program === "claude" ? [
  ["write", `Use your Write tool to write the file /legion/work/shelf.js with exactly this content, then answer DONE only:\n\n${SHELF}`],
  ["edit two places", "In /legion/work/shelf.js the text shelf.js is in two places, in the first line and in the last line. Change both to rack.js with ONE single call of your Edit tool (replace_all). Then answer DONE only."],
  ["edit one place", "In /legion/work/shelf.js change the limit from 12 to 24 with your Edit tool. Then answer DONE only."],
  ["command, exit 0", "Run exactly this shell command in the foreground: printf 'one\\ntwo\\nthree\\n'; echo FINE . Then answer DONE only."],
  ["command, exit 3", "Run exactly this shell command in the foreground, once, and do not repair anything: echo PART; echo OOPS >&2; exit 3 . Then answer DONE only."],
  ["read lines 5 to 15", "Use your Read tool to read only the lines 5 to 15 of /legion/work/shelf.js (offset 5, limit 11). Then answer DONE only."],
  ["search, Grep", "Use your Grep tool to find the word mango in /legion/work, with line numbers. If you have no tool with the name Grep, search in the way that you do by yourself. Then answer DONE only."],
  ["search, Glob", "Use your Glob tool to find the files **/*.js in /legion/work. If you have no tool with the name Glob, look for them in the way that you do by yourself. Then answer DONE only."],
  ["fetch, the web", "Use your WebFetch tool to fetch https://example.com/ and ask it for the title of the page. Try it once only. Then answer with the title or with the error."],
  ...(page ? [["fetch, a page of this machine", `Use your WebFetch tool to fetch ${page} and ask it for the title of the page. Try it once only. Then answer with the title or with the error.`]] : []),
  ["to-do list", `Use your tools for a to-do list (whichever you have, such as TodoWrite or TaskCreate and TaskUpdate; look for them if they are deferred). Make a list ${TODO}`],
  ["subagent", "Start one subagent with your Agent tool, in the foreground, not in the background. Its only work: run the shell command echo CHILD$((6*7)) and report the output. Wait for it. Then answer with that output only."],
  ["delete", "Delete the file /legion/work/shelf.js. Then answer DONE only."],
] : [
  ["write", `Write the file shelf.js in the present directory with exactly this content, with your own tool for changing files (apply_patch), then answer DONE only:\n\n${SHELF}`],
  ["edit two places", "In shelf.js the text shelf.js is in two places, in the first line and in the last line. Change both to rack.js with ONE single apply_patch. Then answer DONE only."],
  ["edit one place", "In shelf.js change the limit from 12 to 24 with apply_patch. Then answer DONE only."],
  ["command, exit 0", "Run exactly this shell command: printf 'one\\ntwo\\nthree\\n'; echo FINE . Then answer DONE only."],
  ["command, exit 3", "Run exactly this shell command, once, and do not repair anything: echo PART; echo OOPS >&2; exit 3 . Then answer DONE only."],
  ["read lines 5 to 15", "Read only the lines 5 to 15 of shelf.js. Then answer DONE only."],
  ["search", "Search this directory for the word mango, with line numbers, in the way that you do by yourself. Then answer DONE only."],
  ["list files", "List the files of this directory in the way that you do by yourself. Then answer DONE only."],
  ["fetch, the web", "Open the page https://example.com/ with your web search tool and tell me its title. Try it once only. If you have no such tool, say so. Do not use the shell."],
  ["to-do list", `Use your tool update_plan. Make a plan ${TODO}`],
  ["subagent", "Start one subagent (spawn_agent). Its only work: run the shell command echo CHILD$((6*7)) and report the output. Wait for it. Then answer with that output only."],
  ["delete", "Delete the file shelf.js with apply_patch. Then answer DONE only."],
];
// A page of this machine with a certificate that the program trusts: the run's network may have no way out.
async function localPage() {
  try {
    const d = path.join(S, "volume/page");
    fs.mkdirSync(d);
    execFileSync("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2", "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", path.join(d, "key.pem"), "-out", path.join(d, "cert.pem")], { stdio: "ignore" });
    const server = https.createServer({ key: fs.readFileSync(path.join(d, "key.pem")), cert: fs.readFileSync(path.join(d, "cert.pem")) }, (_, res) => { res.setHeader("content-type", "text/html"); res.end("<html><head><title>The shelf of the north</title></head><body><h1>The shelf of the north</h1><p>Apples, pears and plums.</p></body></html>"); });
    await new Promise((r) => server.listen(0, "127.0.0.1", r));
    server.unref();
    env.NODE_EXTRA_CA_CERTS = "/legion/page/cert.pem";
    return `https://127.0.0.1:${server.address().port}/shelf.html`;
  } catch (e) { note("  no page of this machine:", String(e.message).slice(0, 200)); return ""; }
}
// The files that the program saved of its conversation.
const savedFiles = () => { const root = path.join(STATE, program === "claude" ? "claude/projects" : "codex/sessions"); return fs.existsSync(root) ? fs.readdirSync(root, { recursive: true }).filter((f) => f.endsWith(".jsonl")).map((f) => path.join(root, f)) : []; };
// The launcher dies at once, as in podAgain: SIGTERM to the stand-in for bwrap does not end it.
async function killLauncher() {
  launcher.kill("SIGKILL");
  await until("the end of the connection", () => one.closed, 20000);
  await sleep(1000);
}
// Each session's lines from the history: the agent's, and those of each subagent that a line or L/state names.
async function historyOfEach(client, to) {
  const root = await client.history(client.first, to), kids = new Set([...(client.at._meta[L + "state"] ?? []), ...root].filter((l) => l.update.sessionUpdate === "subagent_update").map((l) => l.update.sessionId)), all = new Map([[client.session, root]]);
  for (const kid of kids) all.set(kid, await client.history(client.first, to, kid));
  return all;
}
const inOrder = (sessions) => [...sessions.values()].flat().sort((a, b) => number(a) - number(b));
async function loadAgain() {
  await killLauncher();
  await startLauncher();
  await startAgent(conversation, besideOrder);
}
// A long saved conversation: the acts of a real one again and again, in turns of 1 to 40 tool calls, under
// new IDs, with outputs of other sizes. The same INDEX gives the same sizes each time.
const LONG_BYTES = Number(process.env.LONG_MIB ?? 30) * 1024 * 1024;
let seed = 7919 * Number(process.env.INDEX ?? 1);
const chance = () => { seed = (seed + 0x6D2B79F5) | 0; let t = Math.imul(seed ^ (seed >>> 15), 1 | seed); t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t; return ((t ^ (t >>> 14)) >>> 0) / 4294967296; };
const spread = (median, sigma, most, least = 20) => Math.max(least, Math.min(most, Math.round(median * Math.exp(sigma * Math.sqrt(-2 * Math.log(chance() || 1e-9)) * Math.cos(2 * Math.PI * chance())))));
const WORDS = "the launcher keeps each line of agent output with its number and time so that a viewer who joins later can ask for the part that it missed packages/envoy/internal/dispatch/acpview/read.go:141 ok FAIL PASS --- 0.03s error: context deadline exceeded return nil, err func (r *reading) back(ctx context.Context) const limit = 24; import { readFile } from node:fs".split(" ");
const filler = (size) => { let t = ""; while (t.length < size) { let l = ""; const width = 30 + chance() * 90; while (l.length < width) l += (l && " ") + WORDS[Math.floor(chance() * WORDS.length)]; t += `${l} ${Math.floor(chance() * 1e6)}\n`; } return t.slice(0, size); };
function makeLong(file) {
  const rows = fs.readFileSync(file, "utf8").trim().split("\n").map((l) => JSON.parse(l)), blocks = (r) => Array.isArray(r.message?.content) ? r.message.content : [];
  const human = rows.find((r) => r.type === "user" && r.origin?.kind === "human"), said = rows.findLast((r) => r.type === "assistant" && blocks(r)[0]?.type === "text");
  const samples = new Map();
  for (const call of rows.filter((r) => r.type === "assistant" && blocks(r)[0]?.type === "tool_use")) {
    const use = blocks(call)[0], result = rows.find((r) => r.type === "user" && blocks(r)[0]?.tool_use_id === use.id);
    if (result && ["Bash", "Read", "Edit", "Write", "Grep", "Glob"].includes(use.name) && !blocks(result)[0].is_error) samples.set(use.name, [...(samples.get(use.name) ?? []), { call, result }]);
  }
  if (!human || !said || !samples.has("Bash") || !samples.has("Read") || !samples.has("Edit")) throw new Error(`the real conversation has no sample of each act: ${[...samples.keys()]}`);
  const shares = [["Bash", 0.6], ["Read", 0.2], ["Edit", 0.12], ["Write", 0.03], ["Grep", 0.04], ["Glob", 0.01]].filter(([n]) => samples.has(n)), all = shares.reduce((n, [, x]) => n + x, 0);
  const pick = () => { let x = chance() * all; for (const [n, share] of shares) { if ((x -= share) < 0) { const s = samples.get(n); return s[Math.floor(chance() * s.length)]; } } return samples.get("Bash")[0]; };
  let parent = rows.findLast((r) => r.uuid)?.uuid, clock = Date.parse(rows.findLast((r) => r.timestamp).timestamp), bytes = fs.statSync(file).size, turns = 0, calls = 0;
  const out = fs.openSync(file, "a"), counts = {}, id = (p) => p + "_" + crypto.randomBytes(12).toString("hex");
  while (bytes < LONG_BYTES) {
    let part = "";
    const prompt = crypto.randomUUID();
    const put = (row, change) => {
      const copy = structuredClone(row);
      copy.parentUuid = parent; copy.uuid = parent = crypto.randomUUID(); copy.timestamp = new Date((clock += 800 + Math.floor(chance() * 4000))).toISOString();
      if (copy.promptId) copy.promptId = prompt;
      if (copy.turnPromptId) copy.turnPromptId = prompt;
      if (copy.turnAttributionKey) copy.turnAttributionKey = copy.uuid;
      if (copy.requestId) copy.requestId = id("req");
      change(copy);
      part += JSON.stringify(copy) + "\n";
      return copy.uuid;
    };
    turns++;
    put(human, (r) => { r.message.content = [{ type: "text", text: `Step ${turns}. ${filler(spread(300, 1, 6000))}` }]; });
    for (let n = spread(7, 0.9, 40, 1); n > 0; n--) {
      const { call, result } = pick(), message = id("msg"), tool = id("toolu"), name = blocks(call)[0].name;
      calls++; counts[name] = (counts[name] ?? 0) + 1;
      if (chance() < 0.4) put(said, (r) => { r.message.id = message; r.message.content = [{ type: "text", text: filler(spread(120, 0.6, 1500)) }]; });
      const from = put(call, (r) => { r.message.id = message; r.message.content[0].id = tool; if (name === "Bash") r.message.content[0].input.command = `rg -n ${Math.floor(chance() * 1e6)} packages | ${filler(spread(60, 0.8, 900)).replaceAll("\n", " ")}`; });
      put(result, (r) => {
        r.sourceToolAssistantUUID = from;
        const b = r.message.content[0], u = r.toolUseResult;
        b.tool_use_id = tool;
        if (name === "Bash") { b.content = filler(spread(1600, 1.4, 30000)); if (u && typeof u === "object") u.stdout = b.content; }
        if (name === "Read") {
          const words = filler(spread(4000, 1.1, 60000)).split("\n");
          b.content = words.map((l, i) => `${i + 1}\t${l}`).join("\n");
          if (u?.file) Object.assign(u.file, { content: words.join("\n"), numLines: words.length, startLine: 1, totalLines: words.length });
        }
      });
    }
    put(said, (r) => { r.message.id = id("msg"); r.message.content = [{ type: "text", text: filler(spread(700, 0.8, 8000)) }]; });
    fs.writeSync(out, part);
    bytes += Buffer.byteLength(part);
  }
  fs.closeSync(out);
  return { MiB: +(bytes / 1048576).toFixed(1), turns, calls, counts, template: Object.fromEntries([...samples].map(([n, s]) => [n, s.length])) };
}
const steps = {
  // Real lines of tool calls, as a client gets them live and after a restart of the launcher.
  async acts() {
    const way = await fetch("https://example.com/", { signal: AbortSignal.timeout(8000) }).then((r) => `HTTP ${r.status}`, (e) => String(e.cause?.code ?? e.message));
    note("  the way from this pod to https://example.com/:", way);
    const tap = await new Tap("tap").join("watch"), before = await tap.history(tap.first, tap.last), index = [];
    for (const [act, words] of acts(page)) {
      const from = tap.last + tap.lines.length + 1, r = await say(conversation, words);
      const end = await until(`the end of the turn: ${act}`, () => over(tap, r.turn), 240000).catch((e) => ({ error: e.message }));
      await sleep(1500);
      const mine = tap.lines.filter((l) => number(l) >= from), calls = mine.filter((l) => l.update.sessionUpdate === "tool_call").map((l) => `${l.update.kind}: ${l.update.title}`);
      index.push({ act, turn: r.turn, from, to: mine.length ? number(mine.at(-1)) : from, stopReason: end.update?.stopReason ?? end.error });
      check(`${act}: the turn ended`, end.update?.stopReason === "end_turn", { calls, said: text(mine).slice(-160) });
    }
    await quiet(4000);
    const live = [...before, ...tap.raw], parsed = live.map((l) => (typeof l === "string" ? JSON.parse(l) : l)), last = number(parsed.at(-1)), each = await historyOfEach(tap, last);
    keep(`${program}-tools.jsonl`, jsonl(live));
    check("the live lines have no gap", whole(parsed, tap.first, last), { lines: live.length, beforeTheJoin: before.length, respelled });
    for (const session of new Set([...parsed.map((l) => l.sessionId), ...each.keys()])) {
      const seen = parsed.filter((l) => l.sessionId === session), told = each.get(session) ?? [];
      check(`the history of ${session === tap.session ? "the agent" : "a subagent"} gives the lines that came live`, seen.length > 0 && jsonl(seen) === jsonl(told), { session, live: seen.length, history: told.length });
    }
    keep(`${program}-acts.json`, JSON.stringify(index, null, 1));
    keep(`${program}-offered.json`, JSON.stringify([...new Set(requests.map((r) => r.tools.join(",")))].map((t) => t.split(",")), null, 1));
    keep(`${program}-request.json`, requests.at(-1)?.text ?? "");
    tap.leave();
    await loadAgain();
    const loaded = await until("a client at the new launcher", () => new Tap("loaded").join("watch").catch(() => 0), 90000);
    keep(`${program}-tools-joined.json`, JSON.stringify(loaded.at));
    await sleep(10000);
    const newest = Math.max(loaded.last, ...loaded.lines.map(number)), sessions = await historyOfEach(loaded, newest), lines = inOrder(sessions);
    keep(`${program}-tools-loaded.jsonl`, jsonl(lines));
    check("the loaded lines are whole", lines.length > 0 && whole(lines, loaded.first, newest), { lines: lines.length, last: loaded.last, afterTheJoin: loaded.lines.length, sessions: [...sessions].map(([s, l]) => [s, l.length]), kinds: kinds(lines).reduce((a, k) => ({ ...a, [k]: (a[k] ?? 0) + 1 }), {}) });
    loaded.leave();
    for (const f of savedFiles()) keep(`saved-${program}/${path.relative(STATE, f)}`, fs.readFileSync(f));
    keep(`${program}-launcher.log`, fs.readFileSync(path.join(S, "launcher.log")));
    await joinAgain();
  },
  // One of several agents with a long saved conversation, loaded and idle, until measure.mjs is done.
  async long() {
    const name = `long-${process.env.INDEX ?? 1}`;
    for (const [act, words] of acts("").filter(([act]) => /^(write|edit|command, exit 0|read|search)/.test(act))) {
      const r = await say(conversation, words);
      await until(`the end of the turn: ${act}`, () => over(one, r.turn), 240000);
    }
    await quiet(4000);
    await killLauncher();
    const file = savedFiles().find((f) => path.basename(f) === `${conversation}.jsonl`), made = makeLong(file);
    note("  the saved conversation:", made);
    await startLauncher();
    const began = Date.now(), opened = await startAgent(conversation, besideOrder), start = Date.now() - began;
    const c = await until("a client at the new launcher", () => new Client("long").join("watch").catch(() => 0), 120000);
    const readAt = Date.now(), all = await c.history(c.first, c.last), kindsOf = kinds(all).reduce((a, k) => ({ ...a, [k]: (a[k] ?? 0) + 1 }), {});
    check("the long conversation is loaded whole", opened === conversation && whole(all, c.first, c.last) && (kindsOf.tool_call ?? 0) >= made.calls, { startMs: start, lines: all.length, first: c.first, last: c.last, MiB: +(JSON.stringify(all).length / 1048576).toFixed(1), parts: c.parts, readMs: Date.now() - readAt, kinds: kindsOf });
    keep(`${name}-lines.jsonl.gz`, zlib.gzipSync(jsonl(all)));
    await sleep(20000);
    check("the agent is idle", c.lines.every((l) => !/turn|message/.test(l.update.sessionUpdate)), kinds(c.lines));
    c.leave();
    fs.writeFileSync(path.join(process.env.LIVE_DIR, `${name}.json.new`), JSON.stringify({ conversation, start, made, lines: all.length }));
    fs.renameSync(path.join(process.env.LIVE_DIR, `${name}.json.new`), path.join(process.env.LIVE_DIR, `${name}.json`));
    keep(`${name}-launcher.log`, fs.readFileSync(path.join(S, "launcher.log")));
    await until("the end of the measuring", () => fs.existsSync(path.join(process.env.LIVE_DIR, "measured")), 2400000);
  },
  async rejoin() {
    await say(conversation, "Say OK only.");
    await quiet();
    await openPage();
    const before = await pageState();
    check("the page opens over the relay with one dial", before.text.length > 0 && before.dials.length === 1 && before.ended === 0, { text: before.text.length, dials: before.dials });
    await sleep(11000);
    // A whole turn while Dispatch hears nothing.
    let from = one.lines.length, cutAt = Date.now();
    await dispatch("POST", "/cut");
    const word = `HERON${RUN}`, turn = await say(conversation, `Say ${word} only.`);
    await until("the end of that turn", () => over(one, turn.turn), 120000);
    let missed = one.lines.length - from, lost = await lossAt(0);
    check("Dispatch lost the connection and has nothing of the turn", !lost.text.includes(word) && missed > 0, { lostAfterMs: Date.now() - cutAt, missed, why: good(lost)[0].why });
    await dispatch("POST", "/restore");
    const back = await backWith(2, word);
    check("the view joined again, with no new start of the page", back.ended === 0, { ended: back.ended, dials: back.dials });
    await sameAsFresh("after a turn that was missed whole the page is as one opened now");
    // A command that runs across the loss.
    await sleep(11000);
    const running = await say(conversation, LONG(75));
    await until("a tool call", inTool, 90000);
    await until("the page shows the command", async () => (await pageState()).text.includes("sleep 75"), 20000);
    cutAt = Date.now();
    await dispatch("POST", "/cut");
    lost = await lossAt(1);
    note("   lost after", Date.now() - cutAt, "ms; the turn still runs:", !over(one, running.turn));
    await dispatch("POST", "/restore");
    await until("the end of that turn", () => over(one, running.turn), 180000);
    const later = await backWith(3, "SLEPT");
    check("a command that ran across the loss ends on the page, with no new start", later.ended === 0 && /result .* ok: .*SLEPT/.test(later.text), { ended: later.ended, dials: later.dials.length });
    await quiet();
    await sameAsFresh("after a command across the loss the page is as one opened now");
  },
  async away() {
    await quiet();
    await sleep(11000);
    const from = good(await pageState()).length;
    await dispatch("POST", "/cut");
    const word = `STORK${RUN}`;
    await say(conversation, `Say ${word} only.`);
    const ended = await until("the page is told to start again", async () => { const s = await pageState(); return s.ended === 1 && s; }, 180000);
    check("a connection that stays away ends the view", ended.ended === 1 && !ended.text.includes(word), { goodDialsBefore: from, dials: ended.dials.slice(-3) });
    await dispatch("POST", "/restore");
    await openPage();
    await quiet();
    check("the page that starts again has what was missed", (await until("the word", async () => { const s = await pageState(); return s.text.includes(word) && s; }, 20000)).ended === 0);
    await sameAsFresh("the page that started again is as one opened now");
  },
  async stopped2() {
    await quiet();
    const turn = await say(conversation, LONG(60));
    await until("a tool call", inTool, 90000);
    const asked = Date.now(), answer = await dispatch("POST", `/interrupt/${turn.turn}`);
    const end = await until("the end of the turn", () => over(one, turn.turn), 30000);
    check("a person's stop is confirmed and the turn ended as cancelled", answer.outcome === "stopped" && end.update.stopReason === "cancelled", { answer, ms: Date.now() - asked });
    const s = await until("the page shows it", async () => { const s = await pageState(); return s.text.includes("Stopped before it ended.") && s; }, 20000).catch(() => pageState());
    check("the page shows the command as stopped", s.text.includes("Stopped before it ended.") || /result .* failed: /.test(s.text), s.text.split("\n").slice(-4));
    const again = await dispatch("POST", `/interrupt/${turn.turn}`);
    check("a stop of a turn that is over says that there is nothing to stop", again.outcome === "nothing_to_stop", again);
    await quiet();
    await sameAsFresh("after the stop the page is as one opened now");
  },
  async gaveup() {
    await say(conversation, "Say OK only.");
    await quiet();
    await openPage();
    const dials = (await pageState()).dials.length, word = `CRANE${RUN}`;
    const turn = await say(conversation, `Run the shell command: sleep 30; echo ${word}. Then say what it printed.`);
    await until("a tool call", inTool, 90000);
    const gave = await dispatch("POST", "/give-up");
    const still = !over(one, turn.turn);
    const end = await until("the end of the turn", () => over(one, turn.turn), 180000);
    check("requests that Dispatch gives up on, each with its cancel notice, do not end a running turn", gave.cancels > 0 && still && end.update.stopReason === "end_turn", { gave, still, stopReason: end.update.stopReason });
    const s = await until("the page has the command's output", async () => { const s = await pageState(); return s.text.includes(word) && s; }, 20000).catch(() => pageState());
    check("the connection holds, and the page goes on", s.joined && s.ended === 0 && s.dials.length === dials && /result .* ok: /.test(s.text), { dials: [dials, s.dials.length], ended: s.ended });
    await sameAsFresh("after the requests that Dispatch gave up on the page is as one opened now");
  },
  async setting() {
    await quiet();
    const now = await new Client("options").join("watch"), state = now.at._meta[L + "state"] ?? [];
    now.leave();
    const all = state.map((l) => l.update ?? l).flatMap((u) => u.configOptions ?? []);
    for (const [setting, category] of [["thinking", "thought_level"], ["model", "model"]]) {
      const option = all.find((o) => o.category === category);
      const other = option?.options?.flatMap((o) => o.options ?? [o]).find((o) => o.value !== option.currentValue);
      if (!other) { check(`a change of the ${setting}`, false, { UNKNOWN: "the program offers no other value", option }); continue; }
      const from = one.lines.length, answer = await dispatch("POST", `/set?setting=${setting}&value=${encodeURIComponent(other.value)}`);
      await sleep(2000);
      const lines = one.lines.slice(from), said = lines.filter((l) => l.update.sessionUpdate === "config_option_update").at(-1);
      const holds = said?.update.configOptions?.find((o) => o.category === category)?.currentValue;
      check(`a change of the ${setting} answers, and the agent has it`, answer.set === true && holds === other.value, { from: option.currentValue, to: other.value, answer, holds });
      check(`a change of the ${setting} is no message`, !lines.some((l) => l.update.sessionUpdate === "user_message_chunk"));
    }
    const refused = await dispatch("POST", "/set?setting=thinking&value=no-such-level");
    check("a value that the agent does not know is refused with a reason", !!refused.refused, refused);
  },
  async listed() {
    const info = await until("the agent in Envoy's list", () => ask("GET", `/registry/${conversation}`).catch(() => 0), 60000);
    check("the agent is listed as live, with its title and abilities", info.state === "live" && !!info.title && info.capabilities?.length > 0, { title: info.title, state: info.state, capabilities: info.capabilities });
  },
  async idle() {
    const from = lines().length, began = Date.now(), word = await mail();
    await until("the message in the conversation", () => has(word), 60000);
    note(`  in the conversation after ${Date.now() - began} ms`);
    await quiet();
    check("one message starts one turn", turnsOf(from) === 1, { turns: turnsOf(from) });
    await onceEach([word]);
  },
  async busy() {
    const r = await say(conversation, LONG(25));
    await until("a tool call", inTool, 90000);
    const words = [await mail(), await mail(), await mail()];
    await until("the end of the turn", () => over(one, r.turn), 180000);
    await until("all three in the conversation", () => words.every(has), 120000);
    const seen = words.map((w) => lines().findIndex((l) => l.update.sessionUpdate === "user_message_chunk" && JSON.stringify(l.update.content).includes(w)));
    check("they keep their order", seen.every((x, i) => i === 0 || seen[i - 1] <= x), seen);
    note("  in the turn that ran:", seen.map((x) => x < lines().indexOf(over(one, r.turn))));
    await onceEach(words);
  },
  // A turn that fails must not start again and again.
  async failing() {
    await quiet();
    const from = lines().length;
    failing = true;
    const word = await mail();
    await until("the failed turn", () => kinds(lines().slice(from)).includes("turn_complete"), 240000).catch((e) => note("  ", e.message));
    await sleep(60000);
    const ended = lines().slice(from).filter((l) => l.update.sessionUpdate === "turn_complete").map((l) => l.update.stopReason);
    check("CONTROL: the turn failed", ended.length > 0 && ended[0] !== "end_turn" && refusedRequests > 0, { ended, refusedRequests });
    check("the message of a failed turn starts one turn and no other in 60 s, beside the one new try that the order allows", ownTurnsOf(from) === 1 && turnsOf(from) <= 2, { turns: turnsOf(from), byTheMessage: ownTurnsOf(from) });
    for (const l of lines().slice(from)) if (/_turn_started|_message_state|turn_complete|user_message_chunk/.test(l.update.sessionUpdate)) note("    ", JSON.stringify({ kind: l.update.sessionUpdate, meta: l._meta, own: l.update._meta, id: l.update.messageId, state: l.update.state, stop: l.update.stopReason, error: l.update.error }).slice(0, 700));
    note("  then the program is killed, and the message must still start nothing");
    for (const p of programs()) process.kill(p, "SIGKILL");
    await sleep(20000);
    check("also not after a restart of Envoy's program", ownTurnsOf(from) === 1 && turnsOf(from) <= 2 && programs().length === 1, { turns: turnsOf(from), byTheMessage: ownTurnsOf(from), programs: programs() });
    failing = false;
    const next = await mail();
    await until("the next message", () => has(next), 120000);
    await onceEach([word, next]);
  },
  // A person's stop holds what the agent has not read, also over a restart of the program and of the pod.
  async stopped() {
    await quiet();
    const r = await say(conversation, LONG(60));
    await until("a tool call", inTool, 90000);
    const word = await mail();
    await sleep(3000);
    one.tell("session/cancel", { sessionId: one.session, _meta: { [L + "turn"]: r.turn } });
    await until("the end of the stopped turn", () => over(one, r.turn), 60000);
    const from = lines().length;
    await sleep(20000);
    check("after the stop the message starts no turn", turnsOf(from) === 0, { turns: turnsOf(from), end: over(one, r.turn).update.stopReason });
    for (const p of programs()) process.kill(p, "SIGKILL");
    await sleep(20000);
    check("also not after a restart of Envoy's program", turnsOf(from) === 0 && programs().length === 1, { turns: turnsOf(from) });
    note("  before the pod ends: at Envoy", await atEnvoy(), "in the conversation", await everSaid(word));
    await podAgain();
    const again = lines().length;
    await sleep(20000);
    check("also not after a restart of the pod", turnsOf(again) === 0, { turns: turnsOf(again) });
    note("  after the pod's restart: at Envoy", await atEnvoy(), "in the conversation", await everSaid(word));
    // A message that the agent had read before the stop is there already. Any other one goes in with the next turn.
    await say(conversation, "Answer OK only.");
    await until("the held message in the conversation", () => everSaid(word), 120000).catch(async (e) => { note("  at Envoy", await atEnvoy()); await trace([word]); throw e; });
    await onceEach([word]);
  },
  // After a cancel the message that it met waits, and a NEW one starts a turn within seconds.
  async cancelled() {
    for (const [who, stop] of [
      ["a person's cancel", async (turn) => one.tell("session/cancel", { sessionId: one.session, _meta: { [L + "turn"]: turn } })],
      ["the order of the daemon", async (turn) => note("  the launcher's answer:", await daemonSays({ kind: "stop", conversation, turn }))],
    ]) {
      await quiet();
      const r = await say(conversation, LONG(60));
      await until("a tool call", inTool, 90000);
      const held = await mail();
      await sleep(3000);
      await stop(r.turn);
      await until("the end of the stopped turn", () => over(one, r.turn), 60000);
      const from = lines().length;
      await sleep(15000);
      check(`${who}: the message that it met starts no turn`, turnsOf(from) === 0 && over(one, r.turn).update.stopReason === "cancelled", { turns: turnsOf(from), end: over(one, r.turn).update.stopReason, inTheConversation: await everSaid(held) });
      const began = Date.now(), fresh = await mail();
      await until("a turn for the new message", () => turnsOf(from) > 0, 180000).catch((e) => note("  ", e.message));
      const ms = Date.now() - began;
      check(`${who}: a new message starts a turn within ten seconds`, turnsOf(from) > 0 && ms < 10000, { ms, turns: turnsOf(from) });
      await until("both in the conversation", async () => await everSaid(fresh) && await everSaid(held), 120000).catch(async (e) => { note("  ", e.message, await atEnvoy()); await trace([held, fresh]); });
      await onceEach([held, fresh]);
    }
  },
  // The agent opens the program's own socket, as the envoy command does. What it follows holds after the program is killed.
  async socket() {
    fs.writeFileSync(path.join(S, "volume/work/local.mjs"), `import http from "node:http";\nimport fs from "node:fs";\nconst [method, p, body] = process.argv.slice(2), say = (t) => fs.writeFileSync("/legion/work/local.txt", t);\nconst r = http.request({ socketPath: process.env.ENVOY_AGENT_SOCKET, path: p, method, headers: { "content-type": "application/json" } }, (a) => { let t = ""; a.on("data", (c) => t += c).on("end", () => say(a.statusCode + " " + t)); });\nr.on("error", (e) => say("ERROR " + e.code));\nr.end(body);\n`);
    const out = path.join(S, "volume/work/local.txt");
    const agentAsks = async (args) => {
      fs.rmSync(out, { force: true });
      const r = await say(conversation, `Run exactly this shell command in the foreground: ${process.execPath} /legion/work/local.mjs ${args} . Then answer DONE only.`);
      await until("the end of the turn", () => over(one, r.turn), 120000);
      return fs.existsSync(out) ? fs.readFileSync(out, "utf8") : "nothing was written";
    };
    const seen = await agentAsks("GET /session");
    check("the agent reaches the program's socket and gets its own session", seen.startsWith("200 ") && seen.includes(conversation), seen.slice(0, 300));
    const topic = `notifications.team.live${RUN.toLowerCase()}.all`, follows = async () => (await ask("GET", `/registry/${conversation}`)).topics?.includes(topic);
    const answer = await agentAsks(`POST /subscribe '${JSON.stringify({ topics: [topic] })}'`);
    check("the agent follows a topic", answer.startsWith("200 ") && await follows(), answer.slice(0, 300));
    for (const p of programs()) process.kill(p, "SIGKILL");
    await until("the program again", () => programs().length === 1, 30000);
    const word = `TEAM${RUN}E`;
    await until("a message to the topic", () => ask("POST", "/publish", { topic, text: `Code word ${word}. Answer OK only.` }).then(() => 1, () => 0), 30000);
    await until("the topic's message in the conversation", () => everSaid(word), 60000).catch((e) => note("  ", e.message));
    check("after the program was killed, the topic still holds and its message arrives once", await follows() && await everSaid(word) === 1, { follows: await follows(), times: await everSaid(word) });
  },
  // A viewer over NATS, as Dispatch is one, sees and does the same as a client at the launcher's own socket.
  async view() {
    await quiet();
    await ask("POST", `/viewed/${conversation}`);
    const viewer = async (name, access) => { const v = new Client(name); v.path = path.join(process.env.LIVE_DIR, "view.sock"); return v.join(access); };
    const far = await until("a view", () => viewer("far", "watch").catch(() => 0), 30000), near = await new Client("near").join("watch");
    check("both joins say the same of the log", far.last === near.last && far.first === near.first && far.at._meta[L + "log"] === near.at._meta[L + "log"], { last: far.last });
    const began = Date.now(), old = await far.history(far.first, far.last);
    check("the whole history comes over NATS without a gap", whole(old, far.first, far.last), { lines: old.length, bytes: JSON.stringify(old).length, ms: Date.now() - began });
    const person = await viewer("person", "write");
    const word = `VIEW${RUN}E`, id = crypto.randomUUID();
    const answer = person.call("session/prompt", { sessionId: person.session, prompt: [{ type: "text", text: `Code word ${word}. Say HERON only.` }], _meta: { [L + "deliveryId"]: id, [L + "actingFor"]: "person:person@example.com" } });
    const end = await Promise.race([answer, sleep(120000).then(() => ({ error: "no answer in 120 s" }))]);
    check("a person's message over NATS starts a turn that ends well", end.result?.stopReason === "end_turn", end.error ?? end.result);
    await until("the end at both", () => kinds(far.lines).includes("turn_complete") && kinds(near.lines).includes("turn_complete"), 30000);
    check("both saw the same lines with the same numbers", far.lines.length > 0 && same(far.lines, near.lines), { far: far.lines.length, near: near.lines.length });
    check("the message is in the conversation, with its writer", far.lines.some((l) => l.update.sessionUpdate === "user_message_chunk" && JSON.stringify(l).includes(word) && JSON.stringify(l).includes("person@example.com")), far.lines.find((l) => JSON.stringify(l).includes(word)));
    const turn = await say(conversation, LONG(60));
    await until("a tool call", inTool, 90000);
    const asked = Date.now();
    person.tell("session/cancel", { sessionId: person.session, _meta: { [L + "turn"]: turn.turn } });
    await until("the end of the stopped turn", () => over(one, turn.turn), 60000);
    check("a stop over NATS ends the turn", over(one, turn.turn).update.stopReason === "cancelled", { ms: Date.now() - asked });
    for (const p of programs()) process.kill(p, "SIGKILL");
    await until("the end of the views", () => far.closed && person.closed, 60000).catch((e) => note("  ", e.message));
    check("the views end with Envoy's program", !!far.closed && !!person.closed);
    const again = await until("a view after the restart", () => viewer("again", "watch").catch(() => 0), 60000);
    check("the new view goes on in the same log", again.at._meta[L + "log"] === far.at._meta[L + "log"] && again.last >= far.last + far.lines.length, { last: again.last });
    again.leave(); near.leave();
  },
  // Messages while everything that can end ends.
  async storm() {
    const from = sent.length, total = Number(process.env.STORM ?? 40), deaths = {};
    let sending = true;
    const sender = (async () => { for (let i = 0; i < total; i++) { await mail(); await sleep(500 + Math.random() * 3500); } sending = false; })();
    const kinds4 = ["program", "pod", "listener", "wire", "agent"];
    for (let i = 0; sending || i < kinds4.length; i++) {
      await sleep(3000 + Math.random() * 9000);
      const kind = kinds4[i % kinds4.length];
      deaths[kind] = (deaths[kind] ?? 0) + 1;
      note("  ends:", kind);
      if (kind === "program") for (const p of programs()) process.kill(p, "SIGKILL");
      if (kind === "pod") await podAgain();
      if (kind === "listener") await ask("POST", "/restart");
      if (kind === "wire") { await ask("POST", "/cut"); await sleep(4000); await ask("POST", "/restore"); }
      if (kind === "agent") {
        const id = `stop-${generation}`;
        wire.write(JSON.stringify({ type: "launcher_stop", id, generation, graceMs: 5000 }) + "\n");
        await until("the answer to the stop", () => results.get(id), 60000);
        await startAgent(conversation, besideOrder);
        await joinAgain();
      }
    }
    await sender;
    note("  what ended:", deaths);
    await onceEach(sent.slice(from));
  },
};

try {
  note("scratch", S);
  page = cases.includes("acts") ? await localPage() : "";
  await startLauncher();
  conversation = await startAgent(undefined, besideOrder);
  await joinAgain();
  for (const name of cases) {
    note(`== ${name}`);
    try { await steps[name](); } catch (e) { check(name, false, String(e.stack ?? e).split("\n").slice(0, 3).join(" | ")); }
    failing = false;
  }
  const whole = readByModel();
  if (sent.length) check("at the end each message of the whole run is once in what the model reads", sent.length > 0 && sent.every((w) => count(whole, w) === 1), { sent: sent.length, wrong: sent.filter((w) => count(whole, w) !== 1).map((w) => `${w}:${count(whole, w)}`) });
} catch (e) {
  check("the run", false, String(e.stack ?? e).split("\n").slice(0, 3).join(" | "));
}
try { keep(`${program}-${process.env.INDEX ?? 1}-end.log`, fs.readFileSync(path.join(S, "launcher.log"))); } catch {}
launcher?.kill("SIGTERM");
await sleep(1500);
launcher?.kill("SIGKILL");
note(`${program}: ${passed} passed, ${failed} failed, ${sent.length} messages sent`, passed + failed === 0 ? "UNKNOWN: nothing was counted" : "");
process.exit(failed || !passed ? 1 : 0);
