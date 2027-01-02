import { SQL } from "bun";
import { linksDiff, openRows } from "./compare";
import { check, databaseURL, failures, say, sql } from "./rig";

const count = Number(process.env.TRANSACTIONS ?? "4000");
const writers = Number(process.env.WRITERS ?? "4");
let seed = Number(process.env.SEED ?? "7");
const random = () => (seed = (seed * 1664525 + 1013904223) % 4294967296) / 4294967296;
const int = (n: number) => Math.floor(random() * n);
const pick = <T>(list: T[]) => list[int(list.length)] as T;

const kinds = [
  ["comment", "comment_block_refs", "comment_id", "comments"],
  ["message", "message_block_refs", "message_id", "messages"],
  ["ask", "ask_block_refs", "ask_id", "asks"],
  ["artifact", "block_refs", "artifact_id", "artifacts"],
] as const;
const texts: { kind: string; table: string; column: string; id: string }[] = [];
for (const [kind, table, column, parent] of kinds)
  for (const { id } of await sql.unsafe(`select id::text from ${parent} order by md5(id::text) limit 8`)) texts.push({ kind, table, column, id });
const many: { kind: string; table: string; column: string; id: string }[] = [];
for (const [kind, table, column, parent] of kinds)
  for (const { id } of await sql.unsafe(`select id::text from ${parent} order by md5(id::text) desc limit 60`)) many.push({ kind, table, column, id });
say(`fuzz over ${texts.length} texts, and ${many.length} in the wide transactions`);
const target = () => ["issue", `FZZ-${1 + int(6)}`] as const;
const time = () => new Date(1_790_000_000_000 + int(5) * 1000).toISOString();
const seq = () => (random() < 0.3 ? null : 1_798_000_000_000 + int(4));

function statement(text = pick(texts)): string {
  touched.add(text.id);
  const [toKind, toID] = target();
  const q = (value: unknown) => (value === null ? "null" : typeof value === "number" ? String(value) : `'${value}'`);
  const whole = random() < 0.45;
  const at = random();
  if (whole) {
    const where = `from_kind = '${text.kind}' and from_id = '${text.id}' and to_kind = '${toKind}' and to_id = '${toID}'`;
    if (at < 0.5) return `insert into refs (from_kind, from_id, to_kind, to_id, created_at, source_seq) values ('${text.kind}', '${text.id}', '${toKind}', '${toID}', '${time()}', ${q(seq())})
      on conflict (from_kind, from_id, to_kind, to_id) do update set created_at = excluded.created_at, source_seq = excluded.source_seq`;
    if (at < 0.7) return `delete from refs where ${where}`;
    if (at < 0.85) return `update refs set source_seq = ${q(seq())} where ${where}`;
    if (at < 0.93) return `update refs set from_id = '${text.id}' where from_kind = '${text.kind}' and from_id = '${pick(texts.filter(({ kind }) => kind === text.kind)).id}' and to_id = '${toID}'
      and not exists (select from refs o where o.from_kind = '${text.kind}' and o.from_id = '${text.id}' and o.to_kind = '${toKind}' and o.to_id = '${toID}')`;
    return `delete from refs where from_kind = '${text.kind}' and from_id = '${text.id}'`;
  }
  const block = `z${1 + int(3)}`;
  const kind = random() < 0.85 ? "mentions" : "decided_by";
  const where = `${text.column} = '${text.id}' and block_id = '${block}' and to_id = '${toID}'`;
  const extra = text.table === "block_refs" ? [", created_version", `, ${1 + int(3)}`, ", created_version = excluded.created_version"] : ["", "", ""];
  if (at < 0.5) return `insert into ${text.table} (${text.column}, block_id, from_node, to_kind, to_id, kind, created_at, source_seq${extra[0]}) values ('${text.id}', '${block}', 'n', '${toKind}', '${toID}', '${kind}', '${time()}', ${q(seq())}${extra[1]})
    on conflict (${text.column}, block_id, to_kind, to_id, kind) do update set created_at = excluded.created_at, source_seq = excluded.source_seq${extra[2]}`;
  if (at < 0.7) return `delete from ${text.table} where ${where}`;
  if (at < 0.85) return `update ${text.table} set created_at = '${time()}' where ${where}`;
  if (at < 0.93) return `update ${text.table} set ${text.column} = '${text.id}' where ${text.column} = '${pick(texts.filter(({ table }) => table === text.table)).id}' and block_id = '${block}' and to_id = '${toID}'
    and not exists (select from ${text.table} o where o.${text.column} = '${text.id}' and o.block_id = '${block}' and o.to_id = '${toID}')`;
  return `delete from ${text.table} where ${text.column} = '${text.id}'`;
}

const tally = { commits: 0, rollbacks: 0, savepoints: 0, rolledBack: 0, released: 0, immediate: 0, wide: 0, errors: new Map<string, number>() };
let left = count;
const touched = new Set<string>();
const wrong: any[] = [];
let checked = 0;
async function writer(number: number) {
  const connection = new SQL(databaseURL, { max: 1 });
  const own = await connection.reserve();
  await own.unsafe("set statement_timeout = '20s'");
  while (left-- > 0) {
    try {
      await own.unsafe("select pg_advisory_lock(10504)");
      await own.unsafe("begin");
      touched.clear();
      // One writer of a text at a time, as a save holds the lock of its text's owner.
      const chosen = [pick(texts), pick(texts)].sort((a, b) => (a.id < b.id ? -1 : 1));
      const open: string[] = [];
      if (random() < 0.03) {
        tally.wide++;
        for (const text of many) await own.unsafe(statement(text));
      }
      for (let n = 1 + int(9); n > 0; n--) {
        const at = random();
        if (at < 0.14) {
          const name = `s${open.length}`;
          open.push(name);
          await own.unsafe(`savepoint ${name}`);
          tally.savepoints++;
        } else if (at < 0.25 && open.length > 0) {
          const name = open[int(open.length)] as string;
          await own.unsafe(`rollback to savepoint ${name}`);
          open.length = open.indexOf(name) + 1;
          tally.rolledBack++;
        } else if (at < 0.31 && open.length > 0) {
          const name = open[int(open.length)] as string;
          await own.unsafe(`release savepoint ${name}`);
          open.length = open.indexOf(name);
          tally.released++;
        } else if (at < 0.38) {
          await own.unsafe(`set constraints all immediate`);
          if (random() < 0.7) await own.unsafe(`set constraints all deferred`);
          tally.immediate++;
        } else await own.unsafe(statement(random() < 0.8 ? pick(chosen) : pick(texts)));
      }
      if (random() < 0.12) {
        await own.unsafe("rollback");
        tally.rollbacks++;
      } else {
        await own.unsafe("commit");
        tally.commits++;
        checked++;
        const { differ } = await linksDiff(true, [...new Set([...touched, ...texts.map(({ id }) => id)])], own as any);
        if (differ.length > 0) {
          wrong.push(...differ);
          // So that one wrong text is counted once, and the next transaction starts right.
          for (const { fk, fid } of differ) await own.unsafe(`select text_links_follow('${fk}', '${fid}', true)`);
        }
      }
    } catch (error: any) {
      const what = `${error.errno ?? error.code} ${String(error.message).slice(0, 100)}`;
      tally.errors.set(what, (tally.errors.get(what) ?? 0) + 1);
      await own.unsafe("rollback").catch(() => undefined);
    } finally {
      await own.unsafe("select pg_advisory_unlock_all()").catch(() => undefined);
    }
  }
  own.release();
  await connection.end();
}
for (const text of texts) for (let k = many.length - 1; k >= 0; k--) if (many[k]?.id === text.id) many.splice(k, 1);
if (process.env.BREAK === "queued") {
  const [{ definition }] = await sql`select pg_get_functiondef('public.text_links_follow_row()'::regprocedure) as definition`;
  const broken = definition.replace(/\n    perform set_config\('dispatch\.text_links_queued',\n.*?true\);/s, "");
  if (broken === definition) throw new Error("the function has no line that takes a text off the list");
  await sql.unsafe(broken);
  say("broken on purpose: a call does not take its text off dispatch.text_links_queued");
}
const before = await linksDiff(true);
check("the tables are equal before", before.differ.length === 0, `${before.rows} rows ${JSON.stringify(before.differ.slice(0, 2))}`);
await Promise.all(Array.from({ length: writers }, (_, n) => writer(n)));
say(JSON.stringify({ ...tally, errors: [...tally.errors] }));
const open = await openRows();
say(`open: ${JSON.stringify(open)}`);
const openIDs = new Set((await sql`select id from table_copy_open where copy = 'text_links'`).map(({ id }: any) => id));
say(`of the ${texts.length} texts of the small transactions, ${texts.filter(({ id }) => openIDs.has(id)).length} are open`);
check("the texts of each transaction are equal right after its commit", wrong.length === 0, `${checked} commits, ${wrong.length} rows differ ${JSON.stringify(wrong.slice(0, 2))}`);
const after = await linksDiff(true);
check("the tables are equal after the fuzz", after.differ.length === 0, `${after.rows} rows, ${after.differ.length} differ ${JSON.stringify(after.differ.slice(0, 4))}`);
check("no follow failed", open.every(({ why }) => why !== "failed"), JSON.stringify(open));
check("the errors are none of ours", [...tally.errors.keys()].length === 0, JSON.stringify([...tally.errors]));
say(`FUZZ VERDICT${process.env.BREAK ? " of the control, which must fail" : ""}: ${failures.length ? "FAIL" : "PASS"}`);
process.exit(failures.length ? 1 : 0);
