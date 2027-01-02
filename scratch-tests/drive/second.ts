import { copies, editionsDiff, openRows } from "./compare";
import { buildAgain, seedLost } from "./lost";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// The first and the later builds of comments with an edition whose words nobody kept, and nothing else.
const B = process.env.BINS as string;
await startBus(`${B}/natsd`, 13713);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
await base.start();
await base.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const issue = (await base.must("POST", "/api/v2/issues", { project: "AAA", title: "One", spec: "A.\n", force: true })).key as string;
await seedLost(base, issue);
await head.migrate();
await head.start();
const done = async (what: string, ready: () => Promise<boolean>) => {
  for (let n = 0; n < 900; n++) {
    if (await ready()) return;
    await sleep(200);
  }
  check(what, false, JSON.stringify(await openRows()));
};
const compared = async (when: string) => {
  await done(`${when}: no open text`, async () => (await openRows()).filter(({ why }) => why !== "differs").length === 0);
  const mine = await editionsDiff(false);
  check(`${when}: text_editions equals the old tables`, mine.differ.length === 0, `${mine.rows} rows, ${mine.differ.length} differ ${JSON.stringify(mine.differ.slice(0, 4))}`);
  await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy = 'text_editions'`;
  await done(`${when}: the comparison ends`, async () => Boolean((await copies()).find(({ copy }) => copy === "text_editions")?.place?.compare_ended_at));
  const row = (await copies()).find(({ copy }) => copy === "text_editions");
  const open = await openRows();
  check(`${when}: the comparison of the build is clean`, Boolean(row.compared_at) && open.length === 0, JSON.stringify({ counts: row.counts, open }));
};
await done("the copy of the parts ends", async () => Boolean((await copies()).find(({ copy }) => copy === "text_editions")?.copied_at));
await compared("after the first build");
await buildAgain("the first time", [base, head]);
await compared("after the second build");
await buildAgain("after an edit by each build");
await compared("after the last build");
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
for (const failure of failures) say(`  ${failure.slice(0, 1200)}`);
process.exit(failures.length === 0 ? 0 : 1);
