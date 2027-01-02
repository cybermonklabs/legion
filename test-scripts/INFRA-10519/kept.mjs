// GitHub's events on a server without the eleven tables: 118 events that an older release kept, a push and a grant whose
// marks fail two times, and a push and a grant whose marks always fail. Needs #15120 in the build.
// bun kept.mjs <name> <build> head <port> <db> [grants]. Takes <port> and <port>+1. Use a new <name> or delete its log first.
import fs from "node:fs"; import * as S from "./rig.mjs";
const [, , name, dir, part, port, db, grants] = process.argv; S.use(dir, part);
const R = S.REPO, STUCK = "acme/stuck", q = (s) => S.psql(db, s), say = (...a) => console.log(new Date().toISOString().slice(11, 19), ...a);
const pull = (n, over = {}) => ({ head_sha: String(n).repeat(20), merged: false, state: "open", title: `WDG-1: change ${n}`, head_ref: `legion/WDG-1-${n}`, base_sha: S.C.before, updated_at: "2027-01-01T20:00:00Z", messages: [`WDG-1: change ${n}`], ...over });
const fx = S.fixture("WDG-1", { pulls: { 41: pull(41), 42: pull(42, { state: "closed", merged: true, merge_commit_sha: S.C.later, merged_at: "2027-01-01T20:00:00Z" }), 43: pull(43), 44: pull(44, { state: "closed", merged: true, merge_commit_sha: S.C.last, merged_at: "2027-01-01T20:00:00Z" }) } });
fx[R].files = {}; fx[STUCK] = { contents: "write", pull_requests: "write", installation_id: 7001, default_branch: "main", branches: ["main"], database_id: 424202, files: {}, branch_commits: { main: [S.C.before] }, commits: [S.C.before] };
S.fresh(db); await S.gh(fx);
await S.start(name + "-m", "it", +port, db, S.appEnv); await S.sleep(3000); await S.stop(name + "-m");
S.dropEleven(db);
// The rows a release before could have kept: 110 pull request events with no number that is one, and eight others.
const ev = async (n, over) => JSON.stringify(await S.prEvent(n, over)), T1 = "2027-01-01T19:00:00Z", T2 = "2027-01-01T20:00:00Z", T0 = "2027-01-01T18:00:00Z";
const rows = [
  ["k-push", "push", { kind: "push", repo: R, ref: "refs/heads/main", after: S.C.merge, head_subject: "WDG-1: the widget turns (#31)" }],
  ["k-checks", "checks", { kind: "checks", repo: R, number: "31" }],
  ["k-run", "workflow", { kind: "workflow", repo: R, action: "completed", name: "deploy" }],
  ["k-open", "pr", await ev(41, { action: "opened", state: "open", merged: "false", created_at: T1, updated_at: T1 })],
  ["k-merged", "pr", await ev(42, { action: "closed", state: "closed", merged: "true", merged_at: T2, merge_commit_sha: S.C.later, updated_at: T2 })],
  ["k-reopened", "pr", await ev(43, { action: "reopened", state: "open", merged: "false", updated_at: T2 })],
  ["k-old-of-merged", "pr", await ev(44, { action: "synchronize", state: "open", merged: "false", updated_at: T0 })],
  ["k-no-number", "pr", { kind: "pr", repo: R, action: "opened", state: "open" }]];
const ins = (g, k, p, age) => `insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, owed_since) values ('${g}', 'notifications.github.acme.widgets.x', $p$${typeof p === "string" ? p : JSON.stringify(p)}$p$, '${k}', '', now() - interval '${age} minutes')`;
const pos = fs.statSync(S.PGLOG).size; let s = await S.start(name, "it", +port + 1, db, S.appEnv);
const ada = await S.signIn(s, "ada@example.com"); await S.sleep(1500);
const su = await S.setup(s, "WDG"), logs = (rx) => S.logHas(name, rx), out = {};
const src = async (repo) => { const [ow, n] = repo.split("/"); const r = await S.api(s, su.ada, "PUT", `/api/v2/projects/WDG/architecture-sources/${ow}/${n}`, { branch: "main" }); return r.status + " " + JSON.stringify(r.body).slice(0, 200); };
say("sources", await src(R), "|", await src(STUCK));
await S.publish("notifications.github.acme.widgets.pr.44", await S.prEvent(44, { action: "closed", state: "closed", merged: "true", merged_at: T2, merge_commit_sha: S.C.last, updated_at: T2 }));
await S.until("44 merged", () => S.headRow(db, 44).startsWith("merged"), 30000); say("44 before:", S.headRow(db, 44));
q([...Array(110).keys()].map((i) => ins("bad-" + i, "pr", { kind: "pr", repo: R, number: "x" + i }, 600 - i)).concat(rows.map(([g, k, p], i) => ins(g, k, p, 60 - i))).join(";"));
const owed = () => q("select coalesce(string_agg(case when delivery_guid like 'bad-%' then 'bad' else delivery_guid || '(' || attempts || ')' end, ' ' order by delivery_guid) filter (where delivery_guid not like 'bad-%'), '') || ' + ' || count(*) filter (where delivery_guid like 'bad-%') || ' bad' from delivery_owed_envelopes");
say("kept:", owed());
// The faults: each trigger refuses the first <n> marks of a repository, counted in a sequence, which a rollback does not turn back.
q(`create sequence f_push; create sequence f_grant; create sequence f_stuck;
create function f_mark() returns trigger language plpgsql as $f$ begin
  if new.repo = '${STUCK}' then if (select count(*) from pg_class where relname = 'f_heal') = 0 then perform nextval('f_stuck'); raise exception 'the test refuses the mark'; end if; return new; end if;
  if tg_argv[0] = 'push' and nextval('f_push') <= 2 then raise exception 'the test refuses the push mark'; end if;
  if tg_argv[0] = 'grant' and nextval('f_grant') <= 2 then raise exception 'the test refuses the grant mark'; end if; return new; end $f$;
create trigger f_push before update of read_marks on architecture_sources for each row when (new.read_marks > old.read_marks) execute function f_mark('push');`);
q("update architecture_sources set read_owed_at = null, read_retry_at = null, last_sync_at = now() - interval '10 minutes', answered_at = now() - interval '10 minutes', succeeded_at = now() - interval '10 minutes', last_error = null");
if (grants) q(`create trigger f_grant before update of grant_owed_at on architecture_sources for each row when (new.grant_owed_at is not null) execute function f_mark('grant')`);
const source = (repo = R) => q(`select format('owed=%s marks=%s grant=%s answered %s s ago, error=%s', read_owed_at is not null, read_marks, ${grants ? "grant_owed_at is not null" : "'-'"}, round(extract(epoch from now() - answered_at)), coalesce(left(last_error, 60), 'none')) from architecture_sources where repo = '${repo}'`);
const push = (repo, id, subject = "WDG-1: the widget turns (#31)") => S.publish(`notifications.github.${repo.replace("/", ".")}.push.branch.main`, { kind: "push", repo, ref: "refs/heads/main", after: S.C.merge, head_subject: subject }, id);
say("source:", source());
const t0 = Date.now(); await push(R, name + "-push"); await push(STUCK, name + "-stuck-push", "a plain push");
if (grants) { const g = (repo, id, rid) => S.publish(`notifications.github.unknown.unknown.installation_repositories`, { kind: "installation_repositories", action: "added", installation_id: "7001", account: "acme", repository_ids: rid, added_repositories: repo }, id); await g(R, name + "-grant", "424201"); await g(STUCK, name + "-stuck-grant", "424202"); globalThis.again = () => g(R, name + "-grant", "424201"); }
await S.publish("notifications.github.acme.widgets.pr.31", await S.prEvent(31, { action: "closed", state: "closed", merged: "true", merged_at: T2, merge_commit_sha: S.C.merge, updated_at: T2 }));
await S.until("31 merged", () => S.headRow(db, 31).startsWith("merged"), 60000).then(() => say("a pull request beside the failing events applied after", Date.now() - t0, "ms")).catch((e) => say(String(e)));
const applied = (id) => q(`select coalesce(string_agg(effect, ',' order by effect), 'nothing') from applied_deliveries where delivery_id = '${id}'`);
await S.until("the push is handed over", () => /hand/.test(applied(name + "-push")), 90000).then(() => say("push handed over after", Date.now() - t0, "ms, effects", applied(name + "-push"), "| tries", q("select last_value from f_push"), "|", source())).catch((e) => say(String(e), applied(name + "-push")));
if (grants) { await S.until("the grant is marked", () => applied(name + "-grant") !== "nothing", 90000).then(() => say("grant marked after", Date.now() - t0, "ms, effects", applied(name + "-grant"), "| tries", q("select last_value from f_grant"), "|", source())).catch((e) => say(String(e), source())); const n0 = q("select last_value from f_grant"); await again(); await S.sleep(5000); say("the same grant again: tries", n0, "->", q("select last_value from f_grant")); }
await S.until("the source is read", () => +q(`select extract(epoch from now() - answered_at) from architecture_sources where repo = '${R}'`) < 300, 120000).then(() => say("source read:", source())).catch((e) => say(String(e), source()));
for (let i = 0, last = ""; i < 60 && Date.now() - t0 < 12 * 60e3; i++) { const now = owed(); if (now !== last) say("kept:", last = now); if (/^ \+ 0 bad/.test(now) && applied(name + "-stuck-push") !== "nothing") break; if (/stuck-push/.test(now) && !out.healed) { out.healed = true; say("stuck push kept; tries of its mark", q("select last_value from f_stuck"), "; the fault ends, and its next try is due now"); q("create table f_heal(); update delivery_owed_envelopes set next_attempt_at = now()"); } await S.sleep(12000); }
say("kept at the end:", owed()); say("stuck push effects:", applied(name + "-stuck-push"), "|", source(STUCK)); if (grants) say("stuck grant effects:", applied(name + "-stuck-grant"));
for (const n of [41, 42, 43, 44, 31]) say("head", n, S.headRow(db, n));
const m = await (await fetch(s.url + "/metrics")).text(); say("not applied:", m.split("\n").filter((l) => /^envoy_dispatch_delivery_unapplied_total/.test(l) && !/ 0$/.test(l)).map((l) => l.slice(41)).join(" "));
const c = {}; for (const l of logs(/dispatch delivery: (a GitHub event was not applied|saved an envelope|gave up a part|applied an owed|owed envelope)|another read|architecture: /)) { const j = JSON.parse(l), k = `${j.severity} ${j.message.slice(0, 90)} ${JSON.stringify(j.parts ?? j.part ?? "")} ${/stuck/.test(l) ? "stuck" : ""}`; c[k] = (c[k] ?? 0) + 1; } say("log:\n" + Object.entries(c).map(([k, v]) => `   ${v} ${k}`).join("\n"));
await S.stop(name);
const end = S.pgRead(db, pos); say("database errors:", JSON.stringify(end.errors), "| statements naming the eleven:", end.naming, "of them index lookups:", end.lookups); process.exit(0);
