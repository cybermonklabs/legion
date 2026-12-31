// measure.mjs <agents>: waits for the agents of the case "long" and lets Dispatch's side open their pages.
// Each opening has a new Source, so nothing is left of the one before. The times are of Go's clock.
import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";
const dir = process.env.LIVE_DIR, n = Number(process.argv[2]), sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const read = async (name, ms, ended) => { for (const end = Date.now() + ms; Date.now() < end; await sleep(200)) { if (ended && fs.existsSync(path.join(dir, ended)) && !fs.existsSync(path.join(dir, name))) throw new Error(`UNKNOWN: the program ended before ${name} came`); if (fs.existsSync(path.join(dir, name))) return JSON.parse(fs.readFileSync(path.join(dir, name), "utf8")); } throw new Error(`UNKNOWN: ${name} did not come in ${ms / 1000} s`); };
const out = [], say = (l) => { console.log(l); out.push(l); };
let bad = 0;
try {
  const { control } = await read("dispatch.json", 300000), agents = [];
  for (let i = 1; i <= n; i++) agents.push(await read(`long-${i}.json`, 1500000, `ended-${i}`));
  const measure = async (what, sessions, pages, rtt) => {
    const r = await fetch(`${control}/measure?sessions=${sessions.join(",")}&pages=${pages}&rtt=${rtt}`, { method: "POST" });
    if (!r.ok) throw new Error(`UNKNOWN: ${what}: ${r.status} ${await r.text()}`);
    const whole = await r.json();
    for (const m of whole.agents) {
      const agent = agents.findIndex((a) => a.conversation === m.session) + 1;
      for (const [step, x] of [["open", m.open], ...(m.earlier ?? []).map((e, i) => [`earlier ${i + 1}`, e])]) {
        if (x.error || !x.rows) bad++;
        say(`MEASURED ${JSON.stringify({ what, rtt, agent, step, ms: x.ms, bytesIn: x.in, bytesOut: x.out, requests: x.requests, rows: x.rows, firstRow: x.firstRow, lastRow: x.lastRow, page: x.page, heapMiB: x.heapMiB, heldMiB: x.heldMiB, parts: x.parts, error: x.error, dials: step === "open" ? m.dials : undefined })}`);
      }
      if ((m.earlier ?? []).length < pages) { bad++; say(`MEASURED ${JSON.stringify({ what, agent, fewer: (m.earlier ?? []).length })}`); }
    }
    say(`MEMORY ${JSON.stringify({ what, rtt, ...whole.memory })}`);
  };
  await sleep(5000);
  say(`AT ${new Date().toISOString()} ${JSON.stringify(agents.map((a, i) => ({ agent: i + 1, ...a })))}`);
  for (let i = 1; i <= 3; i++) await measure(`one agent, time ${i}`, [agents[0].conversation], 10, 0);
  for (let i = 1; i <= 3 && n > 1; i++) await measure(`${n} agents at once, time ${i}`, agents.map((a) => a.conversation), 0, 0);
  for (let i = 1; i <= 3; i++) await measure(`one agent, 50 ms round trip, time ${i}`, [agents[0].conversation], 10, 50);
  say(`AT ${new Date().toISOString()} the end`);
  // Without a time: every page of each agent, to the start of its conversation, to compare with its lines.
  for (const [i, a] of agents.entries()) {
    const r = await fetch(`${control}/pages?session=${a.conversation}`, { method: "POST" }), text = await r.text();
    if (!r.ok) { bad++; say(`UNKNOWN: the pages of agent ${i + 1}: ${r.status} ${text}`); continue; }
    fs.writeFileSync(path.join(process.env.LIVE_ART, `long-${i + 1}-pages.json.gz`), zlib.gzipSync(text));
    say(`PAGES ${JSON.stringify({ agent: i + 1, pages: JSON.parse(text).length, bytes: text.length })}`);
  }
} catch (e) { bad++; say(String(e.message ?? e)); }
fs.writeFileSync(path.join(process.env.LIVE_ART, "measured.txt"), out.join("\n") + "\n");
fs.writeFileSync(path.join(dir, "measured"), "");
console.log(`measure: ${out.filter((l) => l.startsWith("MEASURED")).length} readings, ${bad} bad`);
process.exit(bad || !out.length ? 1 : 0);
