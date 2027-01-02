import { copies, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// How long the copy of one question takes, by the number of its events, and from which number on the job never copies it.
const B = process.env.BINS as string;
await startBus(`${B}/natsd`, 13713);
const head = new Server("head", `${B}/dispatch-head`, 13712);
const base = new Server("base", `${B}/dispatch-base`, 13711);
await base.start();
await base.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const sizes = (process.env.EVENTS_OF ?? "320,500,750,1000,1500,2000,3000,4500").split(",").map(Number);
const made = await Promise.all(sizes.map(async (events) => {
  const issue = (await base.must("POST", "/api/v2/issues", { project: "AAA", title: `Question of ${events} events`, spec: "A.\n", force: true })).key as string;
  const answer = await base.must("POST", `/api/v1/issues/${issue}/asks`, { question: "Which of the two?", options: [{ label: "Yes" }, { label: "No" }] });
  const id = String(answer.id ?? answer.ask?.id);
  for (let n = 1; n < events; n++) await base.must("PATCH", `/api/v1/asks/${id}`, { question: `Which of the two, in turn ${n}?` });
  return { events, id };
}));
say("the questions are made");
await sleep(3000);
await head.migrate();
await head.start({ DISPATCH_TABLE_COPIES: "off" });
for (const { events, id } of made) {
  const [{ said }] = await sql`select count(*)::int as said from events where type in ('ask.opened', 'ask.edited') and payload->>'id' = ${id}`;
  const times: number[] = [];
  for (let n = 0; n < 3; n++) await sql.begin(async (tx) => {
    const began = performance.now();
    await tx`select text_editions_follow('ask', ${id}::uuid, true)`;
    times.push(Math.round(performance.now() - began));
    const [{ rows }] = await tx`select count(*)::int as rows from text_editions where ask_id = ${id}::uuid`;
    if (n === 2) say(`   ${said} events: the copy takes ${times.join(", ")} ms, ${rows} editions`);
    throw new Error("back");
  }).catch((error) => { if (String(error) !== "Error: back") say(`   ${events}: ${error}`); });
}
await head.stop();
await head.start();
const began = Date.now();
while (Date.now() - began < 150_000 && !((await copies()).every((row) => row.copied_at) && (await openRows()).length === 0)) await sleep(1000);
for (const { events, id } of made) {
  const [{ rows, open }] = await sql`select (select count(*) from text_editions where ask_id = ${id}::uuid)::int as rows, (select why || ' ' || coalesce(detail, '') from table_copy_open where copy = 'text_editions' and id = ${id}) as open`;
  say(`   ${events} events: ${rows} editions ${Math.round((Date.now() - began) / 1000)} s after the start of the job, ${open ? `still open: ${open}` : "copied"}`);
}
check("the job copied each question", (await openRows()).length === 0, JSON.stringify(await openRows()).slice(0, 600));
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
process.exit(failures.length === 0 ? 0 : 1);
