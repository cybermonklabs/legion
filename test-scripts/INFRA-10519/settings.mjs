// c-settings-refused, its last sentence: the older `dispatch` command lists the settings and saves new-issue.
// bun settings.mjs <name> <build> head|previous <port> <db>
import * as S from "./rig.mjs";
const show = (x) => JSON.stringify(x, null, 1);
const [, , label, dir, part, port, db] = process.argv; S.use(dir, part);
const mint = async (s, c, scopes) => { const r = await S.api(s, c, "POST", "/api/v2/me/agent-tokens", { name: "t" + Date.now(), scopes }); if (r.status > 201) throw new Error(show(r)); return r.body.token ?? r.body.secret ?? r.body.value; };
S.fresh(db);
const s = await S.start(label, "it", +port, db, S.appEnv);
try {
  const ada = await S.signIn(s, "ada"), tok = await mint(s, ada, ["person", "settings"]);
  const c = async (...a) => { const r = await S.cli(s, "older", a, { tok }); return [r.code, (r.out + (r.err ? " | " + r.err : "")).trim()]; };
  const l = await c("config", "list"), out = { build: S.builds.it.bin.replace(S.T, "") };
  const rows = JSON.parse(l[1].split(" | Use")[0]);
  out.list = { exit: l[0], rows: rows.length, names: rows.map((x) => x.setting).join(" "), errors: rows.filter((x) => x.error), delivery: rows.find((x) => x.setting === "delivery") };
  out.set = await c("config", "set", "new-issue", '{"label":"triage-me","session":""}'); out.set[1] = out.set[1].replace(/\s+/g, " ").slice(0, 120);
  out.get = await c("config", "get", "new-issue"); out.get[1] = out.get[1].replace(/\s+/g, " ");
  out.getDelivery = await c("config", "get", "delivery");
  out.setDelivery = await c("config", "set", "delivery", '{"deploy_repo":"acme/widgets"}');
  for (const [m, p] of [["GET", "/api/v1/settings/delivery"], ["GET", "/api/v2/settings/delivery"], ["PUT", "/api/v1/settings/delivery"], ["PUT", "/api/v2/settings/delivery"]]) { const r = await S.api(s, ada, m, p, m === "PUT" ? { deploy_repo: "acme/widgets" } : undefined); out[m + " " + p] = `${r.status} ${r.body?.code ?? JSON.stringify(r.body)}`; }
  const r = await S.api(s, ada, "GET", "/api/v2/settings/new-issue"); out.apiNewIssue = `${r.status} ${JSON.stringify(r.body)}`;
  out.rows = S.psql(db, "select to_regclass('public.delivery_settings') is null") === "t" ? "no table" : S.psql(db, "select count(*) from delivery_settings");
  out.log42P01 = S.logHas(label, /42P01/).length;
  console.log(show(out));
} finally { await S.stop(label); }
process.exit(0);
