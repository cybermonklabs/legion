#!/usr/bin/env bun
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
const dir = process.env.FLOW!; const plan = process.env.PLAN ?? "";
const now = Number(readFileSync(`${dir}/clock`, "utf8"));
const [verb, , what, arg] = process.argv.slice(2);
appendFileSync(`${dir}/calls`, `${now} ${process.argv.slice(2).join(" ")}\n`);
const mark = (name: string) => { const f = `${dir}/${name}`; return existsSync(f) ? Number(readFileSync(f, "utf8")) : null; };
const set = (name: string) => writeFileSync(`${dir}/${name}`, String(now));
if (mark("began") === null) set("began");
const began = mark("began")!, paused = mark("paused"), stopped = mark("stopped"), started = mark("started");
const since = paused === null ? -1 : now - paused;
const stays = plan === "stays" || plan === "nobody";
const gone = (paused !== null && !stays && since >= 345) || (plan === "cut" && now > began + 500) || (plan === "replaced" && started !== null && now > started + 30);
const probe = plan === "no-probe" ? null : { period: 10, failures: 30 };
const pod = { name: "p", uid: gone ? "Q" : "P", node: "n", phase: "Running", ready: true, restarts: 0, probe, unready: null as number | null, ending: null as number | null };
if (!gone && paused !== null && !stays && since >= 305) { pod.ready = false; pod.unready = paused + 305; if (since >= 306) pod.ending = paused + 306; }
const none = plan === "nobody" && paused !== null && since >= 345;
const out = (x: unknown) => console.log(JSON.stringify(x));
const call = (at: number, id: string, name: string, text: string) => ({ at, id, kind: "call", name, text });
const result = (at: number, id: string, name: string, text: string) => ({ at, id, kind: "result", name, text });
const ticks = (at: number) => Array.from({ length: 240 }, (_, i) => at + 1 + i).join("\n");
const fifo = readFileSync(`${dir}/run`, "utf8") === "tool-call";
const talk = () => {
  if (fifo && plan === "cut") return [call(began + 3.5, "1", "Read", "/tmp/agent-restart-call"), ...(gone ? [{ at: began + 560, id: "m", kind: "message", name: "", text: "A turn of yours was interrupted" }] : [])];
  if (fifo) return [call(began, "0", "Bash", "mkfifo /tmp/agent-restart-call"), result(began + 1, "0", "Bash", ""), call(began + 3.5, "1", "Read", "/tmp/agent-restart-call"), result(began + 935, "1", "Read", "done")];
  const all = [0, 1, 2, 3].flatMap((n) => [call(began + n * 245, `${n}`, "Bash", ": agent-restart-call; for"), result(began + n * 245 + 241, `${n}`, "Bash", ticks(began + n * 245))]);
  if (paused === null) return all;
  const old = all.filter(({ at }) => at < paused);
  return gone ? [...old, { at: paused + 400, id: "m", kind: "message", name: "", text: "A turn of yours was interrupted: no answer for `: agent-restart-call; for`" }, call(paused + 410, "9", "Bash", "ls")] : old;
};
if (verb === "do") {
  if (what === "pause-pod") { set("paused"); out(41); }
  if (what === "daemon") set(arg === "stop" ? "stopped" : "started");
} else if (verb === "read") {
  if (what === "setting") out({ acp_roles: ["implementer"], role_service: plan === "nats", ...(plan === "short" ? { tool_call_limit_seconds: 120 } : {}) });
  else if (what === "work") out({ attempts: [{ id: "T", definition: { role: "implementer" }, launches: [{}], report: null }] });
  else if (what === "agents") out([{ role: "architect", conversation: "A" }, { role: "implementer", conversation: "C", pids: [gone ? 9 : 7], generation: gone ? 2 : 1 }]);
  else if (what === "pod") out(none ? null : pod);
  else if (what === "pods") out(plan === "blind" && since > 100 && since < 250 ? process.exit(2) : none ? [] : [pod]);
  else if (what === "claims") out([{ role: "implementer", died: gone ? "the launcher of pod p on node n did not answer, so the daemon ended the pod" : null }]);
  else if (what === "daemon-pods") { if (plan === "unseen-daemon" && now > stopped! + 200) process.exit(2); out(plan === "came-back" && now > stopped! + 200 && now < stopped! + 230 ? ["D"] : []); }
  else if (what === "daemon") { if (stopped !== null && started === null && plan !== "came-back") process.exit(2); out({ start: "d" }); }
  else if (what === "published") { const own = { at: began - 60, to: "C", key: "a", status: 200, text: "waits", payload: { kind: "task-waiting" } }; out(plan === "blind-door" ? [] : plan === "told" ? [{ at: (paused ?? 0) + 5, to: "x-controller", key: "k", status: 200, text: "look" }, own] : [own, ...(gone ? [{ ...own, at: paused! + 380, key: "b" }, { ...own, to: "notifications.role.legion-x-x-1-architect", at: paused! + 385, key: "c", text: "catch-up on X-1", payload: { kind: "catch-up" } }] : []), ...(plan === "waits" && gone ? [{ ...own, to: "notifications.role.legion-x-controller", at: paused! + 390, key: "d", status: null, text: "look", payload: "look" }] : [])]); }
  else if (what === "conversation") { if (paused !== null && (!gone || plan === "never-starts")) process.exit(2); out(talk().filter(({ at }) => at <= now)); }
  else process.exit(2);
} 
