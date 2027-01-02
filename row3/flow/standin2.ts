#!/usr/bin/env bun
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
const dir = process.env.FLOW!, plan = process.env.PLAN ?? "";
const run = readFileSync(`${dir}/run`, "utf8");
const now = Number(readFileSync(`${dir}/clock`, "utf8"));
const [verb, , what, arg, ...rest] = process.argv.slice(2);
appendFileSync(`${dir}/calls`, `${now} ${process.argv.slice(2).join(" ")}\n`);
type Pod = { uid: string; born: number; paused: number | null; gone: number | null };
type World = { began: number; pods: Pod[]; next: number | null; stopped: number | null; notices: { at: number; text: string }[]; controller: number; quiet: boolean; ordered: number | null; held: boolean };
const file = `${dir}/world`;
const w: World = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : { began: now, pods: [{ uid: "P0", born: now, paused: null, gone: null }], next: null, stopped: null, notices: [], controller: now, quiet: false, ordered: null, held: false };
const limit = plan === "four" ? 4 : 3;
const last = w.pods[w.pods.length - 1];
const failed = () => w.pods.filter((p) => p.paused !== null && p.gone !== null).length;
if (last.paused !== null && last.gone === null && now >= last.paused + 305) {
  last.gone = last.paused + 305;
  if (failed() >= limit) w.stopped = last.gone; else w.next = last.gone + 20;
}
if (w.stopped !== null && !w.quiet && w.notices.length === 0 && now >= w.controller && plan !== "silent") {
  const text = `The pod of X-1 failed 3 times in a row. Pod: p, UID ${plan === "other" ? "P0" : last.uid}. Node: n. The last error: no answer`;
  w.notices.push({ at: Math.max(w.stopped, w.controller), text });
  if (plan === "twice") w.notices.push({ at: now + 130, text });
}
if (plan === "goes-on" && w.stopped !== null && w.ordered === null && now > w.stopped + 60 && w.next === null && last.gone !== null) w.next = now;
if (w.next !== null && now >= w.next) { w.pods.push({ uid: `P${w.pods.length}`, born: w.next, paused: null, gone: null }); w.next = null; }
const live = w.pods[w.pods.length - 1].gone === null ? w.pods[w.pods.length - 1] : null;
const show = (p: Pod) => ({ name: "p", uid: p.uid, node: "n", phase: now >= p.born + 15 ? "Running" : "Pending", ready: now >= p.born + 20 && p.paused === null, restarts: 0, probe: { period: 10, failures: 30 }, unready: null, ending: null });
const out = (x: unknown) => console.log(JSON.stringify(x));
const fail = () => { writeFileSync(file, JSON.stringify(w)); process.exit(2); };
if (verb === "do") {
  if (what === "end-pod") { live!.gone = now; w.next = now + 20; }
  if (what === "pause-pod") { if (!live || now < live.born + 15) fail(); live!.paused = now; out(9); }
  if (what === "controller") {
    if (arg === "pause-pod") { w.quiet = true; out(7); }
    else if (arg === "end-pod") { w.quiet = false; w.controller = now + 90; }
    else if (arg === "hold") w.held = true;
    else if (arg === "go-on") w.held = false;
    else if (arg === "exec") out(plan === "no-exec" ? "refused\n" : `${rest[1]}\n`);
    else { w.ordered = now; if (plan !== "no-order") w.next = now + 20; out("the daemon tries again"); }
  }
} else if (what === "setting") out({ acp_roles: ["implementer"], launch_failure_limit: 3 });
else if (what === "work") out({ attempts: [{ id: "T", definition: { role: "implementer" }, launches: [{}], report: null }] });
else if (what === "agents") out([{ role: "architect", conversation: "A" }, { role: "implementer", conversation: "C", pids: [7], generation: 1 }]);
else if (what === "pod") out(live && show(live));
else if (what === "pods") out(live ? [show(live)] : []);
else if (what === "published") out([{ at: w.began, text: "a task waits" }, ...w.notices].filter(({ at }) => at <= now).map(({ at, text }) => ({ at, to: "notifications.role.legion-x-controller", key: `k${at}`, status: 200, text: "worker-died on X-1", payload: { kind: "worker-died", reason: text } })));
else if (what === "conversation") {
  if (!live || live.paused !== null) fail();
  out([{ at: w.began, id: "0", kind: "call", name: process.env.PROGRAM === "omp" ? "bash" : "Bash", text: ": agent-restart-call; for" }, ...(w.ordered !== null && plan !== "idle" && now > w.ordered + 60 ? [{ at: w.ordered + 60, id: "9", kind: "call", name: process.env.PROGRAM === "omp" ? "bash" : "Bash", text: "ls" }] : [])]);
} else fail();
writeFileSync(file, JSON.stringify(w));
