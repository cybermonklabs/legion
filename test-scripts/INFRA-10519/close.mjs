// c-same-answers: an issue whose check waits for a deploy closes after `dispatch deploy`, without the eleven tables.
// bun close.mjs <name> <build> head|previous <port> <db>. Takes <port> and <port>+1.
import fs from "node:fs"; import * as S from "./rig.mjs";
const [, , name, dir, part, port, db] = process.argv; S.use(dir, part);
const log = [], note = (k, v) => log.push(k + " => " + v), one = (r) => `exit ${r.code} | ` + ((r.out + r.err).match(/\(unknown, \w+\)|in_progress -> done/)?.[0] ?? (r.out + r.err).slice(0, 110));
S.fresh(db); await S.gh(S.fixture("WDG-1"));
await S.start(name + "-m", "it", +port, db, S.appEnv); await S.sleep(3000); await S.stop(name + "-m");
S.dropEleven(db);
note("head row before (must be no row, else the bus held an old event)", S.headRow(db, 31));
const pos = fs.statSync(S.PGLOG).size, s = await S.start(name, "it", +port + 1, db, S.appEnv);
try {
  const su = await S.setup(s, "WDG"), c = (...a) => S.cli(s, "newer", a, { tok: su.tok }), num = 31, t0 = "2027-01-01T19:00:00Z", t1 = "2027-01-01T20:00:00Z";
  await c("config", "set", "default-repository", S.REPO, "--project", "WDG");
  await c("artifact", "--issue", su.key, "--name", "verification.md", "--content", `# Verification\n\n:::check{#c-live when="after_merge" subject="production" program="widgets"}\nThe widget turns in production.\n:::\n`);
  await c("issue-update", "--issue", su.key, "--status", "in_progress");
  const ev = async (over, want) => { await S.publish(`notifications.github.acme.widgets.pr.${num}`, await S.prEvent(num, over)); await S.until(want, () => S.headRow(db, num).startsWith(want), 30000).catch((e) => note(want + " head", String(e).slice(0, 90))); note("head row", S.headRow(db, num)); };
  await ev({ action: "opened", state: "open", merged: "false", created_at: t0, updated_at: t0 }, "open");
  await ev({ action: "closed", state: "closed", merged: "true", merged_at: t1, merge_commit_sha: S.C.merge, updated_at: t1 }, "merged");
  const close = async (w) => note("close " + w, one(await c("issue-update", "--issue", su.key, "--status", "done", "--reason", "work is done")));
  const pass = async () => note("pass", one(await c("result", "--issue", su.key, "--check", "c-live", "--verdict", "pass", "--commit", S.C.later, "--surface", "api", "--run", "Looked at the widget", "--observed", "It turns", "--negative-control", "A widget without the change stands still")));
  const deploy = async (x, w) => note("deploy " + w, one(await c("deploy", "--repo", S.REPO, "--program", "widgets", "--commit", x)));
  await pass(); await close("with a pass and no deploy"); await deploy(S.C.before, "before the merge"); await close("after it"); await deploy(S.C.other, "of another line"); await close("after it"); await deploy(S.C.later, "that holds the merge"); await close("with a pass older than the deploy"); await pass(); await close("with a pass on the deploy");
  const r = await S.api(s, su.ada, "GET", `/api/v2/issues/${su.key}`); note("status", r.body.status ?? r.body.issue?.status);
  await S.sleep(15000);
} finally { await S.stop(name); }
console.log(JSON.stringify({ log, ...S.pgRead(db, pos) }, null, 1)); process.exit(0);
