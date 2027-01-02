import { readFileSync } from "node:fs";
import { copies } from "./compare";
import { load, pool, samples } from "./load";
import { check, failures, say, Server, sleep, startBus, work } from "./rig";

// Which server loses a connection under load, and what its log says of that request.
const B = process.env.BINS as string;
const rounds = Number(process.env.ROUNDS ?? "5");
const seconds = Number(process.env.ROUND_SECONDS ?? "150");
await startBus(`${B}/natsd`, 13713);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
const began = new Map<Server, number>();
const sent = new Map<string, number>();
const lost: { server: string; method: string; path: string; at: number; ms: number; age: number; error: string; running: boolean }[] = [];
const call = Server.prototype.call;
Server.prototype.call = async function (method: string, path: string, body?: unknown) {
  const at = Date.now();
  const child = this.child;
  sent.set(this.name, (sent.get(this.name) ?? 0) + 1);
  try {
    return await call.call(this, method, path, body);
  } catch (error) {
    lost.push({ server: this.name, method, path, at, ms: Date.now() - at, age: at - (began.get(this) ?? at), error: String(error).slice(0, 120), running: this.child === child && this.ready });
    throw error;
  }
};
const start = async (server: Server) => {
  await server.start();
  began.set(server, Date.now());
};
await start(base);
for (const key of ["AAA", "BBB"]) await base.must("POST", "/api/v2/projects", { key, name: key, default_assignee: "alice@example.com" });
for (let n = 0; n < 40; n++) pool.issues.push((await base.must("POST", "/api/v2/issues", { project: n % 2 ? "AAA" : "BBB", title: `Issue ${n}`, spec: "# A\n\nWords.\n", force: true })).key);
pool.hot = { id: (await base.must("POST", `/api/v1/issues/${pool.issues[0]}/comments`, { body: "Hot." })).id, issue: pool.issues[0] as string, body: "" };
await head.migrate();
const log = (name: string) => readFileSync(`${work}/logs/${name}.log`, "utf8").split("\n");
let probed = "";
for (let round = 0; round < rounds; round++) {
  await start(head);
  const end = Date.now() + seconds * 1000;
  const over = () => Date.now() > end;
  const asks = [base, head].flatMap((server) => Array.from({ length: 10 }, async (_, worker) => {
    for (let n = 0; !over(); n++) {
      try {
        const made = await server.call("POST", `/api/v1/issues/${pool.issues[(n + worker) % 40]}/asks`, { question: `Round ${round}, which of ${n} for dispatch://${pool.issues[n % 40]}?`, options: [{ label: "Yes" }, { label: "No" }] });
        const id = made.json?.id ?? made.json?.ask?.id;
        if (!id) continue;
        const now = await server.call("GET", `/api/v1/asks/${id}`);
        await server.call("POST", `/api/v1/asks/${id}/answer`, { selected: ["Yes"], text: "At once.", expected_edited_at: now.json?.ask?.edited_at ?? now.json?.edited_at ?? null });
        await server.call("POST", `/api/v1/asks/${id}/resolve`, { kind: "resolved", reason: "It is over." });
        if (server === head) probed = id;
      } catch {
        await sleep(20);
      }
    }
  }));
  await Promise.all([...asks, load(() => `round-${round}`, () => [base, head], 10, over)]);
  say(`round ${round}: sent ${JSON.stringify(Object.fromEntries(sent))}, lost ${lost.filter((one) => one.running).length}, copies ${JSON.stringify((await copies()).map(({ copy, copied_at }) => [copy, Boolean(copied_at)]))}`);
  await head.stop();
  if (round % 2) {
    await base.stop();
    await start(base);
  }
}
await sleep(1000);
const found = log("head").filter((line) => line.includes(probed) && line.includes("dispatch: request"));
check("the log of a request can be found by its path", found.length >= 3, `${found.length} lines for ${probed}`);
for (const one of lost.filter(({ running }) => running)) {
  const lines = log(one.server);
  const own = lines.filter((line) => line.includes(`"path":"${one.path}"`));
  const near = lines.filter((line) => {
    const time = Date.parse(line.match(/"time":"([^"]+)"/)?.[1] ?? "");
    return Math.abs(time - one.at) < 1500 && !line.includes('"message":"dispatch: request"');
  });
  say(`LOST ${JSON.stringify(one)}`);
  for (const line of own.slice(-4)) say(`   its request: ${line.slice(0, 900)}`);
  for (const line of near.slice(0, 8)) say(`   near it: ${line.slice(0, 500)}`);
}
for (const name of ["base", "head"]) {
  const bad = log(name).filter((line) => /panic|goroutine \d+ \[|"aborted":true|runtime error/i.test(line));
  check(`${name}: no crash and no cut-off answer in its log`, bad.length === 0, `${bad.length} ${JSON.stringify(bad.slice(0, 6).map((line) => line.slice(0, 600)))}`);
}
const count = (name: string) => lost.filter(({ server, running }) => server === name && running).length;
say(`lost while the server ran: base ${count("base")} of ${sent.get("base")}, head ${count("head")} of ${sent.get("head")}; load ${samples.length} saves, ${samples.filter(({ status }) => status === 0 || status >= 500).length} failed`);
await base.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
process.exit(failures.length === 0 ? 0 : 1);
