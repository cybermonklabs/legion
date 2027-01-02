#!/usr/bin/env bun
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
const dir = process.env.FLOW!, plan = process.env.PLAN ?? "";
const six = readFileSync(`${dir}/run`, "utf8") === "six-saves-fail";
const now = Number(readFileSync(`${dir}/clock`, "utf8"));
const [verb, issue, what] = process.argv.slice(2);
appendFileSync(`${dir}/calls`, `${now} ${process.argv.slice(2).join(" ")}\n`);
type World = { began: number; faults: { issue: string; on: number; off: number | null }[] };
const file = `${dir}/world`;
const w: World = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : { began: now, faults: [] };
const out = (x: unknown) => console.log(JSON.stringify(x));
const own = w.faults.filter((f) => f.issue === issue);
const key = issue.toLowerCase();
const slots = six ? (plan === "five" && issue === "X-2" ? ["implementer", "implementer-2"] : ["implementer", "implementer-2", "implementer-3"]) : ["implementer"];
const long = w.faults.filter((f) => f.issue === "X-1").at(six ? 0 : 1);
const agents = [...slots.map((s) => `legion-x-x-1-${s}`), ...(six ? ["implementer", "implementer-2", "implementer-3"].map((s) => `legion-x-x-2-${s}`) : [])];
const sent = (at: number, to: string, kind: string, reason: string) => ({ at, to: `notifications.role.legion-x-${to}`, key: `${to}${at}`, status: 200, text: `${kind} on X-1`, payload: { kind, role: "architect", reason } });
const sentence = (names: string[]) => `not saved: ${names.map((n) => `${n}/2027`).join(", ")}. The error of the last save: ${plan === "no-error" ? "" : "EOF"}`;
const notices = () => {
  if (!long || plan === "silent") return [];
  const first = long.on + 5;
  if (six) return [
    ...(plan === "architects" ? [sent(first + 63, "x-1-architect", "message-refused", sentence(agents.slice(0, 1)))] : []),
    sent(first + 101, "controller", "conversations-unsaved", sentence(plan === "names-five" ? agents.slice(0, 5) : agents))];
  return [
    ...(plan === "brief" ? [sent(w.faults[0].on + 35, "x-1-architect", "message-refused", sentence(agents))] : []),
    sent(first + (plan === "late" ? 130 : 101), plan === "controller" ? "controller" : "x-1-architect", "message-refused", sentence(agents)),
    ...(plan === "each" ? [sent(first + 111, "x-1-architect", "message-refused", sentence(agents))] : [])];
};
if (verb === "on") w.faults.push({ issue, on: now, off: null });
else if (verb === "off") { if (plan !== "stuck") own.filter((f) => f.off === null).forEach((f) => { f.off = now; }); }
else if (verb === "met") { const f = own.at(-1)!; const since = now - f.on; out([{ door: "store", action: "refuse", requests: 3 + (plan === "idle" ? Math.min(6, Math.ceil(since / 5)) : Math.ceil(since / 5)), most: 0, same: 1 }]); }
else if (what === "setting") out({ acp_roles: ["implementer", "architect"], role_service: plan === "nats" });
else if (what === "work") out({ attempts: [{ id: "T", definition: { role: "implementer" }, launches: [{}], report: null }] });
else if (what === "agents") out([{ role: "architect" }, ...(now >= w.began + 30 ? slots : []).map((agent) => ({ role: "implementer", agent, conversation: agent }))]);
else if (what === "claims") out([{ agent: `legion-x-${key}-architect`, role: "architect", pod: "P", generation: 1 }, ...slots.map((s) => ({ agent: `legion-x-${key}-${s}`, role: "implementer", pod: "P", generation: plan === "again" && long && now > long.on + 100 ? 2 : 1 }))]);
else if (what === "published") out(plan === "blind" ? [] : [{ at: w.began, to: "notifications.role.legion-x-x-1-architect", key: "a", status: 200, text: "a task", payload: "a task" }, ...notices()].filter(({ at }) => at <= now));
else process.exit(2);
writeFileSync(file, JSON.stringify(w));
