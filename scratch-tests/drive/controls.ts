import { copies, editionsDiff, linksDiff, openRows } from "./compare";
import { pool } from "./load";
import { check, say, type Server, sleep, sql } from "./rig";

export async function controls(base: Server, head: Server, rig: any) {
  say("== negative control: a trigger that leaves one column out");
  const source = async (name: string) => (await sql`select pg_get_functiondef(p.oid) as text from pg_proc p where p.proname = ${name}`)[0].text as string;
  const links = await source("text_links_follow");
  const editions = await source("text_editions_follow_comment");
  const change = (text: string, from: string, to: string) => {
    if (text.split(from).length !== 2) throw new Error(`the control found ${text.split(from).length - 1} places for: ${from}`);
    return text.replace(from, to);
  };
  await sql.unsafe(change(links, "w.source_seq, w.source_event, h.from_id is not null as stands", "w.source_seq, null::bigint as source_event, h.from_id is not null as stands"));
  await sql.unsafe(change(editions, "coalesce(parts.changed_at, item.deleted_at, item.edited_at, item.created_at), state.body_sha256", "null, state.body_sha256"));
  const issue = pool.issues[3];
  const made = await base.must("POST", `/api/v1/issues/${issue}/comments`, { body: `The control names dispatch://${pool.issues[4]}.\n\nAnd a second part.` });
  await rig.indexSettled();
  await rig.forceComparison();
  const open = (await sql`select copy, kind, id, why, detail from table_copy_open order by copy`) as any[];
  const rows = await copies();
  say(`with the columns left out: ${JSON.stringify(open)}; compared_at ${JSON.stringify(rows.map(({ copy, compared_at }) => ({ copy, compared_at })))}`);
  const mine = { links: await linksDiff(false), editions: await editionsDiff(false) };
  check("control: the comparison names the link's column", open.some((row) => row.copy === "text_links" && row.id === made.id && row.why === "differs" && /source_event/.test(row.detail)));
  check("control: the comparison names the edition's column", open.some((row) => row.copy === "text_editions" && row.id === made.id && row.why === "differs" && /\bat\b/.test(row.detail)));
  check("control: nothing else is marked", open.every((row) => row.id === made.id));
  check("control: neither copy is compared", rows.every((row) => row.compared_at === null));
  check("control: my comparison of text_links fails too", mine.links.differ.length > 0, `${mine.links.differ.length} differ`);
  check("control: my comparison of text_editions fails too", mine.editions.differ.length > 0, JSON.stringify(mine.editions.differ.slice(0, 2)));

  say("== the repair of the document: correct the function, to_build, empty compared_at");
  await sql.unsafe(links);
  await sql.unsafe(editions);
  await sql`update table_copy_open set why = 'to_build' where why = 'differs'`;
  await sql`update table_copies set compared_at = null where copy in ('text_links', 'text_editions')`;
  const repaired = await rig.waitFor("the repair", 120, async () => (await openRows()).length === 0).catch((error: unknown) => String(error));
  check("the job repairs the marked texts", typeof repaired === "number", `${repaired} ms`);
  await rig.ownComparison("after the repair");
  await rig.sqlEqual("after the repair", false);

  say("== a row that only one place has");
  const [gone] = await sql`delete from text_links where ctid = (select ctid from text_links where from_kind = 'comment' and block_id <> '' limit 1) returning from_id, to_id`;
  await sql`insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at) values ('comment', ${made.id}::uuid, '', 'mentions', 'issue', 'NOWHERE-1', now())`;
  const [edition] = await sql`delete from text_editions where ctid = (select e.ctid from text_editions e where e.comment_id is not null and e.words_in = 'here' limit 1) returning comment_id`;
  await rig.forceComparison();
  const marked = (await sql`select copy, kind, id, why, detail from table_copy_open order by copy`) as any[];
  say(`marked: ${JSON.stringify(marked)}`);
  check("a lost link is marked missing", marked.some((row) => row.id === gone.from_id && /missing/.test(row.detail)));
  check("a link too many is marked left over", marked.some((row) => row.copy === "text_links" && row.id === made.id && /left over/.test(row.detail)));
  check("a lost edition is marked", marked.some((row) => row.copy === "text_editions" && row.id === edition.comment_id));
  await sql`update table_copy_open set why = 'to_build' where why = 'differs'`;
  await rig.waitFor("the repair", 120, async () => (await openRows()).length === 0).catch(() => 0);
  await rig.ownComparison("after the second repair");

  say("== an error in the follow refuses no save");
  await sql.unsafe("alter table text_links add constraint t10504_refuses check (to_id <> 'GONE-77') not valid");
  await sql.unsafe("alter table text_editions add constraint t10504_refuses check (text_sha256 <> '" + new Bun.CryptoHasher("sha256").update("A body that text_editions refuses, dispatch://GONE-77.").digest("hex") + "') not valid");
  const refusing = await base.call("POST", `/api/v1/issues/${issue}/comments`, { body: "A body that text_editions refuses, dispatch://GONE-77." });
  check("the save goes on", refusing.status === 201, `${refusing.status}`);
  await sleep(1500);
  const failed = (await sql`select copy, id, why, detail from table_copy_open order by copy`) as any[];
  check("both copies are marked failed with the code", failed.filter((row) => row.why === "failed" && /23514/.test(row.detail)).length === 2, JSON.stringify(failed));
  await sql.unsafe("alter table text_links drop constraint t10504_refuses");
  await sql.unsafe("alter table text_editions drop constraint t10504_refuses");
  const again = await rig.waitFor("the failed texts", 120, async () => (await openRows()).length === 0).catch((error: unknown) => String(error));
  check("the job does the failed text again", typeof again === "number", `${again} ms`);

  say("== DISPATCH_TABLE_COPIES=off");
  await head.stop();
  await head.start({ DISPATCH_TABLE_COPIES: "off" });
  const before = (await copies()).map(({ place }) => JSON.stringify(place));
  await sql`update table_copies set place = place - 'compare_ended_at' where copy in ('text_links', 'text_editions')`;
  const off = await head.must("POST", `/api/v1/issues/${issue}/comments`, { body: `While the jobs are off: dispatch://${pool.issues[5]}.` });
  await sleep(40_000);
  const [{ n }] = await sql`select count(*)::int as n from text_links where from_id = ${off.id}::uuid`;
  const [{ e }] = await sql`select count(*)::int as e from text_editions where comment_id = ${off.id}::uuid`;
  check("the triggers go on while the jobs are off", n === 1 && e === 1, `${n} links, ${e} editions`);
  check("no job runs while the jobs are off", (await copies()).every((row) => !row.place?.compare_ended_at), `before ${before}`);
  await head.stop();
  await head.start();
  await rig.ownComparison("with the jobs on again");
  await rig.sqlEqual("at the end", false);
}
