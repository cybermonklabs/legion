// The claims of pull requests (#17696) across a roll: the older release, then the newer one, then the older one again.
// A second copy of the same database stays on the older release and gets the same writes, and every claim is compared with it.
// bun claims.mjs <name> <older build> <newer build> <port> <db>. Takes 10 ports from <port>, and the databases <db>, <db>_ctl.
// Needs in <older build>: bin = the release with #17696, previous = a release before it. In <newer build>: bin.
import fs from "node:fs"; import * as S from "./rig.mjs";
const [, , name, older, newer, port, db] = process.argv, R = S.REPO, q = (d, s) => S.psql(d, s), ctl = db + "_ctl";
const say = (...a) => console.log(new Date().toISOString().slice(11, 19), ...a);
for (const [k, dir, part] of [["before", older, "previous"], ["older", older, "head"], ["newer", newer, "head"]]) { S.use(dir, part); S.builds[k] = { ...S.builds.it }; }
let p = +port; const start = (k, d) => S.start(name, k, p++, d, S.appEnv);
// The kinds of a stored row: the keys that its words name, the issue that it was given, and what it cites.
const gh = (n) => `https://github.com/acme/gizmos/issues/${n}`, W = (o) => ({ title: "Work", issue: null, t: [], b: [], c: [], cited: [], read: true, stale: false, repo: R, ...o });
const KINDS = {
  1: ["own words chose its issue", W({ title: "WDG-1: work", issue: "WDG-1", t: ["WDG-1"] })],
  2: ["a commit names an issue of another project", W({ issue: "WDG-1", b: ["WDG-1"], c: ["OTH-1"] })],
  3: ["words never read, its title names one", W({ title: "WDG-2: work", read: false })],
  4: ["cites an issue that another issue links", W({ cited: [gh(7)] })],
  5: ["names an issue that is made later", W({ b: ["WDG-8"] })],
  6: ["an issue links it", W({})],
  7: ["its words are stale", W({ issue: "WDG-4", b: ["WDG-4"], c: ["OTH-2"], stale: true })],
  8: ["cites an issue that is linked later", W({ cited: [gh(8)] })],
  9: ["the repository in other letters", W({ issue: "WDG-3", b: ["WDG-3"], c: ["OTH-1"], repo: "Acme/Widgets" })],
  10: ["an issue chose it, its words name none", W({ issue: "WDG-5" })],
  11: ["names an issue that is made after the roll back", W({ c: ["WDG-9"] })],
  12: ["its only claim is a commit that names a hidden issue", W({ c: ["OTH-1"] })],
  13: ["the same, and an issue links it later", W({ c: ["OTH-1"] })],
  14: ["its only claim is its unread title, which names a hidden issue", W({ title: "OTH-1: work", read: false })],
  16: ["names nothing", W({})],
  17: ["the repository of its issue changes later", W({ title: "WDG-6: work", issue: "WDG-6", t: ["WDG-6"] })],
  18: ["its own words chose its issue, and they are stale", W({ title: "WDG-1: work", issue: "WDG-1", t: ["WDG-1"], stale: true })],
};
// A row with a hidden issue names its repository for the hidden project, and that hid its neighbours too. The approved spec ends that (R3), so they stand apart.
const SOLO = {
  51: ["its only claim is the hidden issue that it was given", W({ issue: "OTH-2" })],
  52: ["its own words chose a hidden issue", W({ title: "OTH-1: work", issue: "OTH-1", t: ["OTH-1"] })],
  53: ["names nothing, beside rows of a hidden issue", W({})],
  54: ["names an issue that does not exist, beside rows of a hidden issue", W({ b: ["WDG-900"] })],
};
const arr = (a) => `'{${a.join(",")}}'`;
const rowSQL = (n, r) => `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo, attribution_inputs_stale) values ('${r.repo}', ${n}, '${r.title}', 'https://github.com/${r.repo}/pull/${n}', 'octocat', now(), ${r.issue ? `'${r.issue}'` : "null"}, ${r.read ? [r.t, r.cited, r.b, r.c, [], [], r.title.includes(":") ? r.t : []].map(arr).join(", ") + `, '${R}'` : Array(8).fill("null").join(", ")}, ${r.stale})`;
const solo = (base) => `acme/solo${base / 100}`, soloRow = (base, k) => rowSQL(base + +k, { ...SOLO[k][1], repo: solo(base) }).replace(`'${R}'`, `'${solo(base)}'`);
const rows = (base, which) => [...(which ?? Object.keys(KINDS)).map((k) => rowSQL(base + +k, KINDS[k][1])), ...(which ? [] : Object.keys(SOLO).map((k) => soloRow(base, k)))].join(";");
// 1xx: stored before #17696 and not written since. 2xx: stored under #17696. 3xx: as 1xx, and GitHub sends an event later. 4xx: a head, and then a row. 5xx, 8xx: stored by the older server after the roll back. 6xx, 7xx: stored by it while the newer one runs.
// 7xx and 8xx as by a writer that names itself, so that their claims settle in its own transaction. The others leave a mark for the worker.
const asWriter = (base) => `begin; set local "dispatch.pull_request_item_writers" = '${JSON.stringify([...Object.keys(KINDS).map((k) => `${R}#${base + +k}`), ...Object.keys(SOLO).map((k) => `${solo(base)}#${base + +k}`)])}'; ${rows(base)}; commit`;
const EV = [1, 2, 4, 7, 12, 16, 17], sha = (n) => (n.toString(16) + "ab").repeat(20).slice(0, 40), title = (n) => ({ 301: "WDG-1: work", 401: "WDG-1: work", 402: "WDG-1: work" })[n] ?? "Work";
const pulls = Object.fromEntries([300, 400].flatMap((b) => EV.map((k) => [b + k, { head_sha: sha(b + k), merged: false, state: "open", title: title(b + k), head_ref: `topic-${b + k}`, base_sha: S.C.before, updated_at: "2027-01-01T20:00:00Z", messages: [title(b + k)] }])));
const fx = S.fixture("WDG-1", { pulls }); fx[R].files = {}; for (const n of Object.keys(pulls)) fx[R].commit_pulls[sha(+n)] = [+n];
const event = async (n, at, over = {}) => S.publish(`notifications.github.acme.widgets.pr.${n}`, await S.prEvent(n, { action: "edited", state: "open", merged: "false", created_at: "2027-01-01T18:00:00Z", updated_at: at, ...over }));
const has = (d, t) => q(d, `select to_regclass('public.${t}') is not null`) === "t";
const marks = (d) => has(d, "pull_request_item_claim_marks") ? +q(d, "select count(*) from pull_request_item_claim_marks") : -1;
const settle = async (d, what) => { const t0 = Date.now(); while (Date.now() - t0 < 120e3 && marks(d) > 0) await S.sleep(500); await S.sleep(2000); if (marks(d) > 0) say(`${what}: ${marks(d)} marks are left`); };
// What is stored for each pull request that one of the three tables holds, and which readers get it by the release's own admission. OTH is private there,
// in a transaction that is rolled back: a member and a guest who see WDG alone, and a member who sees both.
const BASES = [100, 200, 300, 400, 500, 600, 700, 800];
const PULLS = `(values ${BASES.flatMap((b) => [...Object.keys(KINDS).map((k) => `('${R}', ${b + +k})`), ...Object.keys(SOLO).map((k) => `('${solo(b)}', ${b + +k})`)]).join(", ")}) p(repo, number)`;
const READERS = { member: ["true", "WDG"], guest: ["false", "WDG"], both: ["true", "WDG,OTH"] };
const admitted = (d, [viewerOpen, sees]) => new Set(q(d, `begin; update projects set visibility = 'private' where key = 'OTH'; set local "dispatch.viewer_open" = '${viewerOpen}'; set local "dispatch.viewer_sees" = '${sees}';
  select p.number from ${PULLS} cross join lateral pull_request_items_admission(array[p.repo], array[p.number]) a where a.admitted; rollback`).split("\n").filter(Boolean));
const snap = (d) => { const sees = Object.entries(READERS).map(([k, r]) => [k, admitted(d, r)]);
  return Object.fromEntries(q(d, `select p.number || '|' || format('claims=%s unread=%s own=%s words_unread=%s observed=%s', c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.observed) || '|' || (exists (select from pull_request_items i join pull_request_heads h on regexp_replace(lower(h.repo), '\\.git$', '') = i.repo and h.number = i.number where i.repo = p.repo and i.number = p.number and i.own_inputs is not null and i.own_words_owed_head is null and i.own_inputs->>'head_sha' = h.head_sha)) || '|' || coalesce((select format('item unfound=%s cited=%s', i.unfound_issue_keys, i.cited_addresses) from pull_request_items i where i.repo = p.repo and i.number = p.number), 'no item')
  from ${PULLS} cross join lateral pull_request_item_current_claims(p.repo, p.number) c order by p.number`).split("\n").filter(Boolean).map((l) => { const [n, c, w, i] = l.split("|"); return [n, { c, i, whole: w === "true", r: sees.filter(([, set]) => set.has(n)).map(([k]) => k) }]; })); };
const snaps = { [db]: {}, [ctl]: {} }, take = async (d, at) => { await settle(d, `${d === ctl ? "stays" : "rolls"}, ${at}`); snaps[d][at] = snap(d); };
const cli = async (s, su, ...a) => { const r = await S.cli(s, "newer", a, { tok: su.tok }); if (r.code) say("the command failed:", a.join(" "), "|", (r.err + r.out).slice(0, 200)); };

S.fresh(db); q("postgres", `drop database if exists ${ctl} with (force)`); await S.gh(fx);
let s = await start("before", db); const su = await S.setup(s, "WDG"); say("default repository", su.repo);
const issue = (s, project, t) => S.must(s, su.ada, "POST", "/api/v1/issues", { project, title: t, status: "todo" }).then((r) => r.key ?? r.issue.key);
await S.must(s, su.ada, "POST", "/api/v1/projects", { key: "OTH", name: "Other" });
say("issues", (await Promise.all([1, 2].map(() => 0)), [await issue(s, "WDG", "two"), await issue(s, "WDG", "three"), await issue(s, "WDG", "four"), await issue(s, "WDG", "five"), await issue(s, "WDG", "six"), await issue(s, "OTH", "one"), await issue(s, "OTH", "two")]).join(" "));
await cli(s, su, "issue-update", "--issue", "WDG-6", "--repo", R); await cli(s, su, "issue-update", "--issue", "OTH-1", "--external-link", gh(7));
await cli(s, su, "issue-update", "--issue", "WDG-3", ...[106, 206, 306].flatMap((n) => ["--external-link", `https://github.com/acme/widgets/pull/${n}`]));
q(db, rows(100) + ";" + rows(300));
// The next release refuses to migrate while the fill of the keys of this one has steps open (20270101135900).
const fills = () => q(db, "select coalesce(string_agg(table_name, ' ' order by table_name), '') from key_fills where started_at is not null and done_at is null or table_name in ('artifact_versions', 'artifacts', 'asks', 'answer_agreements', 'decision_keeps') and done_at is null");
const f0 = Date.now(); await S.until("the key fill of the release before", () => fills() === "", 400e3, 1000); say("its key fill ended after", Math.round((Date.now() - f0) / 1000), "s"); await S.stop(name); say("a release before #17696 stored", q(db, "select count(*) from delivery_pull_requests"), "rows");

s = await start("older", db); 
q(db, rows(200)); for (const k of EV) await event(400 + k, "2027-01-01T19:00:00Z", { action: "opened" });
await S.until("the heads 4xx", () => +q(db, "select count(*) from pull_request_heads where number between 400 and 499") === EV.length, 60000).catch((e) => say(String(e))); q(db, rows(400, EV));
await settle(db, "older release"); await S.stop(name); q("postgres", `create database ${ctl} template ${db}`);

const writes = async (s, d) => {
  await take(d, "1 started"); q(d, rows(600)); q(d, asWriter(700)); await take(d, "1b rows of the older server beside it"); await issue(s, "WDG", "seven"); await issue(s, "WDG", "eight");
  await cli(s, su, "issue-update", "--issue", "OTH-1", "--external-link", gh(8)); await cli(s, su, "issue-update", "--issue", "WDG-5", ...[110, 210, 310, 113, 213].flatMap((n) => ["--external-link", `https://github.com/acme/widgets/pull/${n}`]));
  await cli(s, su, "issue-update", "--issue", "WDG-3", "--remove-external-link", "https://github.com/acme/widgets/pull/106"); await take(d, "2 issues and links");
  await cli(s, su, "issue-update", "--issue", "WDG-1", "--parent", "WDG-2"); await take(d, "3 an issue moved");
  for (const k of EV) { await event(300 + k, "2027-01-01T21:00:00Z"); await event(400 + k, "2027-01-01T21:00:00Z"); }
  await S.until("the heads 3xx", () => +q(d, "select count(*) from pull_request_heads where number between 300 and 399") === EV.length, 60000).catch((e) => say(String(e))); await S.sleep(3000); await take(d, "4 events of GitHub");
  const r = await S.must(s, su.ada, "PUT", "/api/v1/projects/WDG/default-repository", { repo: "acme/gadgets" }); if (r.repo !== "acme/gadgets") throw new Error("the default repository is " + r.repo); await take(d, "5 another default repository"); await cli(s, su, "issue-update", "--issue", "WDG-6", "--repo", "acme/gadgets"); await take(d, "5b another repository of an issue");
};
const back = async (s, d) => {
  await take(d, "6 older release again"); q(d, rows(500)); q(d, asWriter(800)); q(d, `update delivery_pull_requests set title = 'OTH-2: work', attribution_title_keys = '{OTH-2}' where number in (101, 201, 301)`); await take(d, "7 its own rows");
  await issue(s, "WDG", "nine"); for (const k of EV) await event(300 + k, "2027-01-01T22:00:00Z", { action: "closed", state: "closed", merged: "true", merged_at: "2027-01-01T22:00:00Z", merge_commit_sha: S.C.merge }); await S.sleep(5000); await take(d, "8 an issue and events");
};
const posts = [], ELEVEN = S.ELEVEN.join("|");
for (const [d, k] of [[db, "newer"], [ctl, "older"]]) {
  // FAULT=1 acts as a migration whose marks forget what the rows name, so this run must show more to a limited reader.
  if (process.env.FAULT && d === db) q(d, `alter table delivery_pull_requests disable trigger user; insert into pull_request_item_claim_marks (repo, number, head_sha, own_issue_keys, own_cited_issues, own_unread, own_words_unread) select distinct regexp_replace(lower(repo), '\\.git$', ''), number, '', '{}'::text[], '{}'::text[], false, true from delivery_pull_requests; delete from delivery_pull_requests; alter table delivery_pull_requests enable trigger user`);
  say("events taken off the bus before this copy:", await S.purge("notifications.github.acme.widgets.>"));
  const pos = fs.statSync(S.PGLOG).size; s = await start(k, d);
  if (d === db) say("functions that still name one of the eleven:", q(d, `select coalesce(string_agg(proname, ' ' order by proname), 'none') from pg_proc where pronamespace = 'public'::regnamespace and prosrc ~ '\\m(${ELEVEN})\\M'`), "| triggers on delivery_pull_requests:", q(d, "select coalesce(string_agg(tgname, ' ' order by tgname), 'none') from pg_trigger where tgrelid = 'delivery_pull_requests'::regclass and not tgisinternal"));
  await writes(s, d); await S.stop(name); posts.push([d, k, S.pgRead(d, pos)]);
  const pos2 = fs.statSync(S.PGLOG).size; try { s = await start("older", d); } catch (e) { say("THE OLDER RELEASE DID NOT START:", String(e).slice(0, 500)); if (d === db) process.exit(1); throw e; }
  await back(s, d); await S.stop(name); posts.push([d, "older again", S.pgRead(d, pos2)]);
}
const total = {}; const kind = (n) => (KINDS[n % 100] ?? SOLO[n % 100])?.[0] ?? "", when = { 1: "stored before #17696", 2: "stored under it", 3: "stored before, and an event later", 4: "a head and a row", 5: "stored after the roll back, by a mark", 6: "stored beside the newer server, by a mark", 7: "stored beside the newer server, settled at once", 8: "stored after the roll back, settled at once" };
// What has to hold is the answer at the migration, and at each write of the older server. A later change of a project or an issue judges no stored row again (R3).
const before5 = (n) => snaps[db]["4 events of GitHub"][n], judge = (a, b, n, at) => a.r.some((k) => !b.r.includes(k)) ? (at >= "5" && before5(n).c === a.c && `${before5(n).r}` === `${a.r}` && a.r.every((k) => snaps[ctl]["4 events of GitHub"][n].r.includes(k)) ? "shows more, a project or an issue changed later (allowed, R3)" : a.whole && b.whole ? "shows more, its head was read whole (allowed)" : [53, 54].includes(n % 100) ? "shows more, only rows tied the repository to the hidden project (allowed, R3)" : "SHOWS MORE") : b.r.some((k) => !a.r.includes(k)) ? (/unread=t own/.test(a.c) ? "hides more, unread (allowed)" : a.whole && b.whole && a.r.includes("member") && /^claims=\{\} /.test(a.c) ? "hides more from a guest, its head was read whole and only the row named its issue (allowed, R3)" : "HIDES MORE, not unread") : a.c !== b.c ? "same readers, other claims" : "";
for (const at of Object.keys(snaps[ctl])) {
  const a = snaps[db][at] ?? {}, b = snaps[ctl][at], all = [...new Set([...Object.keys(a), ...Object.keys(b)])].sort((x, y) => x - y), diff = all.map((n) => [n, judge(a[n], b[n], +n, at)]).filter(([, j]) => j);
  say(`== ${at}: ${all.length} pull requests, ${diff.length} differ; of those that are stored, limited readers get ${[a, b].map((x) => { const st = all.filter((n) => /observed=t/.test(x[n].c)); return `${st.filter((n) => x[n].r.some((k) => k !== "both")).length} of ${st.length}`; }).join(" | ")}, and with a hidden claim alone ${[a, b].map((x) => all.filter((n) => [12, 13, 14, 51, 52].includes(n % 100) && /observed=t/.test(x[n].c) && x[n].r.some((k) => k !== "both")).join(" ") || "none").join(" | ")}`);
  for (const [n, j] of diff) { total[j] = (total[j] ?? 0) + 1; console.log(`   ${j}: ${n} ${when[Math.floor(n / 100)] ?? ""}; ${kind(n)}\n      rolls: [${a[n]?.r}] ${a[n]?.c} ${a[n]?.i}\n      stays: [${b[n]?.r}] ${b[n]?.c} ${b[n]?.i}`); }
}
say("the copy that stays, first and last:"); for (const [n, v] of Object.entries(snaps[ctl]["8 an issue and events"])) console.log(`   ${n} [${snaps[ctl]["1 started"][n]?.r ?? "-"}] ${snaps[ctl]["1 started"][n]?.c ?? "-"} -> [${v.r}] ${v.c}`);
for (const [d, k, r] of posts) say(d === ctl ? "stays" : "rolls", k, "| database errors", JSON.stringify(r.errors), "| statements naming the eleven:", r.naming, "of them index lookups:", r.lookups);
say("differences in all:", JSON.stringify(total)); process.exit(0);
