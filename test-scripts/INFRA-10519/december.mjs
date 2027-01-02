// The `dispatch` command of build 6ca8f1c4c98f (23 December 2026, pi-envoy 29.1.0), which reads and writes each setting through /api/v1, on a server.
// bun december.mjs <name> <build> head|previous <port> <db>
import * as S from "./rig.mjs";
const [, , label, dir, part, port, db] = process.argv; S.use(dir, part); S.fresh(db);
const s = await S.start(label, "it", +port, db, S.appEnv), one = (t) => t.replace(/\s+/g, " ").trim();
try {
  const { ada, tok } = await S.setup(s, "WDG"), out = { server: S.builds.it.bin.replace(S.T, "") };
  const c = async (...a) => { const r = await S.cli(s, "december", a, { tok }); return { exit: r.code, out: r.out, err: r.err }; };
  for (const [n, a] of [["list", []], ["list --project WDG", ["--project", "WDG"]]]) {
    const l = await c("config", "list", ...a); let rows; try { rows = JSON.parse(l.out); } catch { try { rows = JSON.parse(l.out.slice(0, l.out.lastIndexOf("]") + 1)); } catch { rows = null; } }
    out[n] = rows ? { exit: l.exit, rows: rows.length, withValue: rows.filter((x) => "value" in x).map((x) => x.setting).join(" "), withError: rows.filter((x) => x.error).map((x) => `${x.setting}: ${x.error}`), neither: rows.filter((x) => !x.error && !("value" in x)).map((x) => x.setting).join(" ") } : { exit: l.exit, text: one(l.out + " | " + l.err).slice(0, 600) };
  }
  const say = (r) => `exit ${r.exit} | ${one(r.out + " " + r.err).slice(0, 420)}`;
  out["set new-issue"] = say(await c("config", "set", "new-issue", '{"label":"triage-me","session":""}'));
  const r = await S.api(s, ada, "GET", "/api/v2/settings/new-issue"); out["new-issue as the server holds it"] = `${r.status} ${JSON.stringify(r.body)}`;
  out["get new-issue"] = say(await c("config", "get", "new-issue"));
  out["get delivery"] = say(await c("config", "get", "delivery"));
  out["set delivery"] = say(await c("config", "set", "delivery", '{"deploy_repo":"acme/widgets"}'));
  out["set default-assignee"] = say(await c("config", "set", "default-assignee", "ada@example.com", "--project", "WDG"));
  out["get default-assignee"] = say(await c("config", "get", "default-assignee", "--project", "WDG"));
  out.log42P01 = S.logHas(label, /42P01/).length;
  console.log(JSON.stringify(out, null, 1));
} finally { await S.stop(label); }
process.exit(0);
