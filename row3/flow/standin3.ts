#!/usr/bin/env bun
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
const dir = process.env.FLOW!, plan = process.env.PLAN ?? "";
const run = readFileSync(`${dir}/run`, "utf8");
const now = Number(readFileSync(`${dir}/clock`, "utf8"));
const [verb, issue, what, arg] = process.argv.slice(2);
appendFileSync(`${dir}/calls`, `${now} ${process.argv.slice(2).join(" ")}\n`);
const file = `${dir}/world`;
const w: { began: number; barred: number | null } = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : { began: now, barred: null };
const out = (x: unknown) => console.log(JSON.stringify(x));
const fail = () => { writeFileSync(file, JSON.stringify(w)); process.exit(2); };
const starts = plan === "two" ? [5, 45] : [5, 45, 125];
const told = { "worker-fails": "x-1-architect", "architect-fails": "controller", "child-architect-fails": "x-1-architect" }[run]!;
const role = run === "worker-fails" ? "implementer" : "architect";
const notice = (to: string, n: number, kind = "worker-died") => ({ at: w.barred! + 126 + n, to: `notifications.role.legion-x-${to}`, key: `k${to}${n}`, status: 200, text: `${kind} on ${issue}`, payload: { kind, role, reason: `The ${role} of ${issue} cannot start. The last error: it ended` } });
if (verb === "do") {
  if (what === "bar") { if (now < w.began + 20) fail(); w.barred = now; }
  if (what === "unbar") w.barred = null;
} else if (what === "setting") out({ acp_roles: ["implementer", "architect"], launch_failure_limit: 3 });
else if (what === "agents") out([{ role: "architect", conversation: "A" }]);
else if (what === "pod") out({ uid: "P", phase: now >= w.began + 15 ? "Running" : "Pending", restarts: 0 });
else if (what === "pods") out([{ uid: plan === "moved" && w.barred && now > w.barred + 100 ? "Q" : "P", restarts: 0 }]);
else if (what === "barred") out(starts.map((s, n) => ({ at: w.barred! + s, start: n + 1 })));
else if (what === "published") out([{ at: w.began, to: "notifications.role.legion-x-x-1-architect", key: "a", status: 200, text: "a task", payload: "a task" },
  ...(w.barred === null || plan === "silent" || plan === "two" ? [] : [notice(plan === "wrong" ? (told === "controller" ? "x-9-architect" : "controller") : told, 0), ...(plan === "twice" ? [notice(told, 70)] : []), ...(run === "architect-fails" ? [notice("x-1-architect", 1)] : [])])].filter(({ at }) => at <= now));
else fail();
writeFileSync(file, JSON.stringify(w));
