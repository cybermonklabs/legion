// measure.mjs <agents>: waits for the agents of the case "long" and lets Dispatch's side open their pages.
// Each opening has a new Source, so nothing is left of the one before. The times are of Go's clock.
import fs from "node:fs";
import path from "node:path";
const dir = process.env.LIVE_DIR, n = Number(process.argv[2]), sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const read = async (name, ms) => { for (const end = Date.now() + ms; Date.now() < end; await sleep(200)) if (fs.existsSync(path.join(dir, name))) return JSON.parse(fs.readFileSync(path.join(dir, name), "utf8")); throw new Error(`UNKNOWN: ${name} did not come in ${ms / 1000} s`); };
const out = [], say = (l) => { console.log(l); out.push(l); };
let bad = 0;
try {
  const { control } = await read("dispatch.json", 300000), agents = [];
  for (let i = 1; i <= n; i++) agents.push(await read(`long-${i}.json`, 1500000));
  const measure = async (what, sessions, pages, rtt) => {
    const r = await fetch(`${control}/measure?sessions=${sessions.join(",")}&pages=${pages}&rtt=${rtt}`, { method: "POST" });
    if (!r.ok) throw new Error(`UNKNOWN: ${what}: ${r.status} ${await r.text()}`);
    for (const m of await r.json()) {
      const agent = agents.findIndex((a) => a.conversation === m.session) + 1;
      for (const [step, x] of [["open", m.open], ...(m.earlier ?? []).map((e, i) => [`earlier ${i + 1}`, e])]) {
        if (x.error || !x.rows) bad++;
        say(`MEASURED ${JSON.stringify({ what, rtt, agent, step, ms: x.ms, bytesIn: x.in, bytesOut: x.out, requests: x.requests, rows: x.rows, page: x.page, parts: x.parts, error: x.error, dials: step === "open" ? m.dials : undefined })}`);
      }
      if ((m.earlier ?? []).length < pages) { bad++; say(`MEASURED ${JSON.stringify({ what, agent, fewer: (m.earlier ?? []).length })}`); }
    }
  };
  await sleep(5000);
  say(`AT ${new Date().toISOString()} ${JSON.stringify(agents.map((a, i) => ({ agent: i + 1, ...a })))}`);
  for (let i = 1; i <= 3; i++) await measure(`one agent, time ${i}`, [agents[0].conversation], 5, 0);
  for (let i = 1; i <= 3 && n > 1; i++) await measure(`${n} agents at once, time ${i}`, agents.map((a) => a.conversation), 0, 0);
  for (let i = 1; i <= 3; i++) await measure(`one agent, 50 ms round trip, time ${i}`, [agents[0].conversation], 5, 50);
  say(`AT ${new Date().toISOString()} the end`);
} catch (e) { bad++; say(String(e.message ?? e)); }
fs.writeFileSync(path.join(process.env.LIVE_ART, "measured.txt"), out.join("\n") + "\n");
fs.writeFileSync(path.join(dir, "measured"), "");
console.log(`measure: ${out.filter((l) => l.startsWith("MEASURED")).length} readings, ${bad} bad`);
process.exit(bad || !out.length ? 1 : 0);
