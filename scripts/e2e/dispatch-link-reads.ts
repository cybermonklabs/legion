import { spawnSync } from "node:child_process";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";
import { comparedParts, isPartRead } from "./dispatch-part-reads.ts";
import { expanded } from "./dispatch-sql-functions.ts";

type Target =
  | "issue"
  | "document"
  | "block"
  | "question"
  | "comment"
  | "reply"
  | "part"
  | "part of a comment"
  | "part of a question"
  | "search";
type Argument = { type: string; item?: string; value: string | null };
type Statement = {
  read: string;
  target: Target;
  generic: boolean;
  sql: string;
  columns: string[];
  arguments: Argument[];
};
type Item = Record<string, string | null>;
type Recast = Partial<Record<"before" | "after", Record<number, string>>>;
type Pair = { name: string; target: Target; before: Statement; after: Statement; recast?: Recast };

const usage = `usage: bun scripts/e2e/dispatch-link-reads.ts --before FILE --after FILE --psql COMMAND --state DIR
         [--most 100] [--others 1000] [--batch 20] [--only TEXT]

Reads each list of links with the statement of the build before and with the one of this build, in one
database, and compares the rows and the pages. scripts/e2e/docs/dispatch-link-reads.md says how to make the two files.`;

const { values: options } = parseArgs({
  options: {
    before: { type: "string" },
    after: { type: "string" },
    psql: { type: "string" },
    state: { type: "string" },
    most: { type: "string", default: "100" },
    others: { type: "string", default: "1000" },
    batch: { type: "string", default: "20" },
    only: { type: "string", default: "" },
  },
});
if (!options.before || !options.after || !options.psql || !options.state) {
  console.error(usage);
  process.exit(2);
}
const command = options.psql;
const state = resolve(options.state);
mkdirSync(state, { recursive: true });

const migrations = join(import.meta.dir, "../../packages/envoy/internal/dispatch/store/migrations");
const migrationOf = (name: string) => {
  const file = readdirSync(migrations).find((one) => one.endsWith(`_${name}.up.sql`));
  if (!file) throw new Error(`no migration makes ${name}`);
  return join(migrations, file);
};

const ties = (() => {
  const migration = readFileSync(migrationOf("graph_ties"), "utf8");
  const view =
    /create view public\.graph_ties (\([^)]*\))\s+with \(security_invoker = on\) as\n([\s\S]*?);\n/.exec(
      migration
    );
  if (!view) throw new Error("the migration of graph_ties holds no view");
  return `graph_ties ${view[1]} as not materialized (\n${view[2]})`;
})();

const withoutFunctions = expanded([
  migrationOf("text_editions"),
  migrationOf("text_edition_words"),
  migrationOf("content_key_lookups"),
]);

const partKinds = ["ask_block", "comment_block", "lens_block"];
const linkColumns = "block_id, kind, to_id, created_at, created_version, source_seq, source_event";
const linksNamingParts = `text_links as not materialized (
  select from_kind, from_id, to_kind, ${linkColumns} from public.text_links
  where to_kind not in (${partKinds.map((kind) => `'${kind}'`).join(", ")})
  ${partKinds
    .map(
      (kind) => `union all
  select from_kind, from_id, 'block'::text, ${linkColumns} from public.text_links where to_kind = '${kind}'`
    )
    .join("\n  ")})`;

const quoted = (value: string | null) =>
  value === null ? "null" : `'${value.replaceAll("'", "''")}'`;

const withThisBuildsNames = (given: string) => {
  const sql = withoutFunctions(given);
  const added = [
    /\bgraph_ties\b/.test(sql) ? ties : "",
    /\btext_links\b/.test(sql) && !partsAreBlocks() ? linksNamingParts : "",
  ].filter(Boolean);
  if (added.length === 0) return sql;
  const opened = /^(?:\s|\/\*[\s\S]*?\*\/)*with\s+(recursive\s+)?/i.exec(sql);
  return opened
    ? `with ${opened[1] ?? ""}${added.join(", ")}, ${sql.slice(opened[0].length)}`
    : `with ${added.join(", ")} ${sql}`;
};

const valueFor = (argument: Argument, item: Item) => {
  if (!argument.item) return argument.value;
  const name = argument.item.replace("[]", "");
  if (!(name in item)) throw new Error(`no item value named ${name}`);
  const value = item[name] ?? null;
  return argument.item.endsWith("[]")
    ? value === null
      ? "{}"
      : `{"${value.replaceAll("\\", "\\\\").replaceAll('"', '\\"')}"}`
    : value;
};

const bound = (statement: Statement, item: Item) =>
  withThisBuildsNames(statement.sql).replace(/\$(\d+)/g, (_, number) => {
    const argument = statement.arguments[Number(number) - 1];
    if (!argument) throw new Error(`${statement.read} has no argument ${number}`);
    return `(${quoted(valueFor(argument, item))}::${argument.type})`;
  });

const run = (sql: string) => {
  const file = join(state, "query.sql");
  writeFileSync(
    file,
    [
      "\\pset format unaligned",
      "\\pset tuples_only on",
      "\\pset pager off",
      "\\timing off",
      "set default_transaction_read_only = on;",
      "set statement_timeout = '30s';",
      "set jit = off;",
      sql,
      "",
    ].join("\n")
  );
  const ended = spawnSync("bash", ["-c", `${command} "$1"`, "psql", file], {
    encoding: "utf8",
    maxBuffer: 1 << 30,
  });
  return `${ended.stdout}\n${ended.stderr}`;
};

let storedAsBlocks: boolean | undefined;
const partsAreBlocks = () => {
  storedAsBlocks ??= /^\{"blocks": *true\}$/m.test(
    run(`select jsonb_build_object('blocks', not exists (
      select from text_links where to_kind = any('{${partKinds.join(",")}}')));`)
  );
  return storedAsBlocks;
};

const most = Number(options.most);
const others = Number(options.others);
const linked = (
  kind: string,
  which = ""
) => `select to_id as key from text_links where to_kind = '${kind}'${which}
  group by to_id order by count(*) desc, to_id limit ${most}`;
const ofADocument = " and to_id !~ '^(ask|comment|lens)/'";
const partsOfQuestions = `select to_id from text_links where to_kind in ('block', 'ask_block') and to_id ~ '^ask/'`;
const partReads = (
  kind: string
) => `select json_build_object('node', node_id, 'item', ${kind}_id, 'part', block_id) from (
  (select b.* from (select ${kind}_id from ${kind}_blocks group by ${kind}_id order by count(*) desc, ${kind}_id limit ${most}) long
    cross join lateral (select * from ${kind}_blocks b where b.${kind}_id = long.${kind}_id order by md5(b.block_id) limit 1) b)
  union (select * from ${kind}_blocks where position is null order by md5(node_id) limit ${others / 2})
  union (select * from ${kind}_blocks order by md5(node_id) limit ${others / 2})) chosen`;
const searched = [
  "alpha",
  "agent",
  "answer",
  "build",
  "comment",
  "daemon",
  "deploy",
  "document",
  "error",
  "index",
  "issue",
  "link",
  "merge",
  "migration",
  "part",
  "plan",
  "pod",
  "question",
  "release",
  "review",
  "search",
  "session",
  "test",
  "timeout",
];
const itemReads: Record<Target, string> = {
  issue: `with chosen as (
    (${linked("issue")}) union (select key from issues order by md5(key) limit ${others}))
  select jsonb_build_object('issue', chosen.key, 'spec_id', spec.id, 'spec_ref', spec.ref_key,
    'decision_kinds', coalesce(held.kinds, '{}'), 'decision_ids', coalesce(held.ids, '{}'),
    'decision_numbers', coalesce(held.numbers, '{}'), 'decision_documents', coalesce(held.documents, '{}'),
    'decision_blocks', coalesce(held.blocks, '{}'))
  from chosen
  left join artifacts spec on spec.issue_key = chosen.key and spec.is_primary
  left join lateral (
    select array_agg(node.kind order by node.at)::text as kinds, array_agg(node.id order by node.at)::text as ids,
      (array_agg(node.at - 1 order by node.at) filter (where node.artifact_id is not null))::text as numbers,
      (array_agg(node.artifact_id order by node.at) filter (where node.artifact_id is not null))::text as documents,
      (array_agg(node.block_id order by node.at) filter (where node.artifact_id is not null))::text as blocks
    from (select found.*, row_number() over (order by found.kind, found.id) as at from (
      select 'block' as kind, d.node_address as id, d.artifact_id, d.block_id
      from artifacts a join document_blocks d on d.artifact_id = a.id
      where a.issue_key = chosen.key and d.type = 'decision' and d.node_kind = 'block'
      union all
      select 'ask', k.id::text, k.block_artifact_id, k.block_id from asks k
      where k.issue_key = chosen.key and k.state = 'answered') found) node) held on true
  order by 1::text`,
  document: `with chosen as (
    (select from_id as id from text_links where from_kind = 'artifact' group by from_id order by count(*) desc, from_id limit ${most})
    union
    select a.id from (${linked("artifact")}) cited join artifacts a on a.ref_key = cited.key
    union
    (select id from artifacts where kind = 'doc' order by md5(id::text) limit ${others}))
  select json_build_object('document_id', chosen.id, 'document_ref', doc.ref_key, 'other_id', other.id, 'other_ref', other.ref_key)
  from chosen join artifacts doc on doc.id = chosen.id
  left join lateral (
    select a.id, a.ref_key from text_links l join artifacts a on a.ref_key = split_part(l.to_id, '#', 1)
    where l.from_kind = 'artifact' and l.from_id = chosen.id and l.to_kind = 'block' and a.id <> chosen.id
    group by a.id, a.ref_key order by count(*) desc, a.id limit 1) other on true`,
  block: `select jsonb_build_object('block', key) from (
    (${linked("block", ofADocument)}) union
    (select to_id from (select distinct to_id from text_links where to_kind = 'block'${ofADocument}) cited
      order by md5(to_id) limit ${others})) chosen`,
  part: `select jsonb_build_object('part', to_id) from (
    (select to_id from (${partsOfQuestions}) cited group by to_id order by count(*) desc, to_id limit ${most}) union
    (select to_id from (select distinct to_id from (${partsOfQuestions}) cited) named order by md5(to_id) limit ${others})) chosen`,
  comment: `select json_build_object('comment', id) from (
    (select comment_id as id from comment_blocks where position is not null group by comment_id order by count(*) desc, comment_id limit ${most})
    union (select id from comments where edited_at is not null order by md5(id::text) limit ${others / 2})
    union (select id from comments order by md5(id::text) limit ${others / 2})) chosen`,
  reply: `select json_build_object('reply', id) from comments where replies_to_block is not null order by md5(id::text) limit ${most + others}`,
  "part of a comment": partReads("comment"),
  "part of a question": partReads("ask"),
  search: `select json_build_object('word', word, 'meaning', coalesce(
      (select e.embedding::text from embeddings e where e.kind = 'comment_block' and e.embedding is not null and e.id >= md5(word) order by e.id limit 1),
      (select e.embedding::text from embeddings e where e.embedding is not null order by e.kind, e.id limit 1)))
    from unnest(array[${searched.map((word) => `'${word}'`).join(", ")}]) word`,
  question: `select jsonb_build_object('question', key) from (
    (${linked("ask")}) union (select id::text from asks order by md5(id::text) limit ${others})) chosen`,
};

/** The project that an item is in, from the fields that its choice gives. An item of no project that is public is left out. */
const artifactOf = (
  address: string
) => `(select a.project_key from artifacts a where a.ref_key = split_part(${address}, '#', 1)
  or a.id::text = split_part(split_part(${address}, '#', 1), 'artifact/', 2) limit 1)`;
const issueOf = (table: string, id: string) =>
  `(select i.project_key from ${table} o join issues i on i.key = o.issue_key where o.id::text = ${id})`;
const projectOf: Partial<Record<Target, string>> = {
  issue: "(select i.project_key from issues i where i.key = item->>'issue')",
  document: "(select a.project_key from artifacts a where a.id::text = item->>'document_id')",
  block: artifactOf("item->>'block'"),
  question: issueOf("asks", "item->>'question'"),
  part: issueOf("asks", "split_part(split_part(item->>'part', '#', 1), '/', 2)"),
  comment: issueOf("comments", "item->>'comment'"),
  reply: issueOf("comments", "item->>'reply'"),
  "part of a comment": issueOf("comments", "item->>'item'"),
  "part of a question": issueOf("asks", "item->>'item'"),
};
const inPublic = (target: Target) =>
  projectOf[target]
    ? `select item from (select to_jsonb(given) -> 'chosen_item' as item from (${itemReads[target]}) as given(chosen_item)) items
  where exists (select from projects p where p.key = ${projectOf[target]} and p.visibility = 'public')`
    : itemReads[target];
const itemsOf = (target: Target): Item[] => {
  const file = join(state, `items-${target}.json`);
  if (!existsSync(file)) {
    const answer = run(`${inPublic(target)};`);
    const items = answer.split("\n").filter((line) => line.startsWith("{"));
    if (items.length === 0) throw new Error(`no ${target} to read: ${answer.trim().slice(0, 500)}`);
    writeFileSync(file, `[${items.join(",\n")}]`);
  }
  return JSON.parse(readFileSync(file, "utf8"));
};

const statementsOf = (file: string): Map<string, Statement> => {
  const numbered = new Map<string, Statement>();
  const sent = new Map<string, number>();
  for (const statement of JSON.parse(readFileSync(file, "utf8")) as Statement[]) {
    const named = statement.arguments.some((argument) => argument.item);
    // One request reads the replies to comments and those to questions, in either order.
    // A request with no reply to a question still sends the read of one, with nothing to ask for.
    if (statement.read === "the parts that replies answer") {
      if (!named) continue;
      statement.read = `the parts of ${/\basks\b/.test(statement.sql) ? "questions" : "comments"} that replies answer`;
    }
    // The request for a comment's parts also sends the reads of what replies answer, with nothing to ask for.
    if (statement.read === "the parts of a comment" && !named) continue;
    const number = (sent.get(statement.read) ?? 0) + 1;
    sent.set(statement.read, number);
    if (!named) continue;
    numbered.set(number === 1 ? statement.read : `${statement.read} (${number})`, statement);
  }
  return numbered;
};

const listed = new Map([
  [
    "kind other_kind other_id created_at source_seq at_block dependency_kind",
    { time: "c4", at: "c6", rows: "select * from" },
  ],
  [
    "kind from_kind from_id ref_key",
    { time: "null::timestamptz", at: "null::text", rows: "select distinct c1, c2, c3 from" },
  ],
]);

const keyLengths = new Map([
  ["count", 0],
  ["to_id count", 1],
  ["id count", 1],
  ["position count count", 1],
  ["position kind id", 3],
  ["node_kind node_id array_agg", 2],
  ["kind id state", 2],
  ["n to_id at", 2],
  ["block_id type count", 1],
  ["to_kind to_id id", 2],
  ["kind from_node coalesce", 4],
]);
const times = new Set(["created_at", "at", "max"]);

const numbered = (length: number) => Array.from({ length }, (_, index) => `c${index + 1}`);

const sides = (pair: Pair, item: Item) =>
  (["before", "after"] as const)
    .map((side) => {
      const { columns } = pair[side];
      return `sent_${side} (${numbered(columns.length).join(", ")}) as materialized (${bound(pair[side], item)})`;
    })
    .join(",\n  ");

const parted = `gone as (select * from before except all select * from after),
  come as (select * from after except all select * from before)`;

const listComparison = (
  pair: Pair,
  item: Item,
  list: { time: string; at: string; rows: string }
) => {
  const at = (side: string) => list.at.replace(/^c/, `${side}.c`);
  const time = (side: string) => list.time.replace(/^c/, `${side}.c`);
  const same = `come.c1 = gone.c1 and come.c2 = gone.c2 and come.c3 = gone.c3 and ${at("come")} is not distinct from ${at("gone")}`;
  const part = `come.c1 = gone.c1 and gone.c2 = 'artifact' and come.c2 = 'block' and ${at("come")} is not distinct from ${at("gone")}
      and exists (select from artifacts doc where doc.id::text = gone.c3 and doc.ref_key = split_part(come.c3, '#', 1))`;
  const beside = `after.c1 = gone.c1 and ${at("after")} is not distinct from ${at("gone")} and case gone.c2
      when 'artifact' then after.c2 = 'block' and exists (select from artifacts doc where doc.id::text = gone.c3 and doc.ref_key = split_part(after.c3, '#', 1))
      else after.c2 = gone.c2 || '_block' and split_part(after.c3, '#', 1) = gone.c2 || '/' || gone.c3 end`;
  return `with ${sides(pair, item)},
  before as materialized (${list.rows} sent_before),
  after as materialized (${list.rows} sent_after),
  ${parted},
  lost as (select gone.*, exists (select from come where ${same}) as moved,
    exists (select from come where ${part}) as in_part,
    exists (select from after where ${beside}) as beside,
    exists (select from after where ${same.replaceAll("come.", "after.")}) as twice from gone),
  found as (select come.*, exists (select from gone where ${same} and ${time("gone")} <= ${time("come")}) as moved,
    exists (select from gone where ${part}) as in_part from come)
  select jsonb_build_object('before', (select count(*) from before), 'after', (select count(*) from after),
    'moved', (select count(*) from found where moved), 'in_part', (select count(*) from lost where in_part),
    'beside', (select count(*) from lost where beside and not moved and not in_part),
    'twice', (select count(*) from lost where twice and not beside and not moved and not in_part),
    'gone', (select count(*) from lost where not (moved or in_part or beside or twice)),
    'come', (select count(*) from found where not moved and not in_part),
    'rows', (select jsonb_agg(named) from (
      select 'gone' as side, c1 as kind, c2 as other_kind, c3 as other, ${list.at} as at_block from lost where not (moved or in_part or beside or twice)
      union all select 'come', c1, c2, c3, ${list.at} from found where not moved and not in_part limit 6) named));`;
};

const keyedComparison = (pair: Pair, item: Item) => {
  const { columns } = pair.before;
  const all = numbered(columns.length);
  const keys =
    keyLengths.get(columns.slice(0, 3).join(" ")) ?? keyLengths.get(columns[0] ?? "") ?? all.length;
  const text = (side: "before" | "after") =>
    `select ${all
      .map((name, index) => `(${pair.recast?.[side]?.[index + 1] ?? name})::text as ${name}`)
      .join(", ")} from sent_${side}`;
  const key = all.slice(0, keys);
  const same = [
    "true",
    ...key.map((name) => `come.${name} is not distinct from gone.${name}`),
  ].join(" and ");
  const changed = all.slice(keys).flatMap((name, index) => {
    const column = columns[keys + index] ?? name;
    const label = `${column} (${keys + index + 1})`;
    return times.has(column)
      ? [
          `'${label} later', count(*) filter (where come.${name} > gone.${name})`,
          `'${label} earlier', count(*) filter (where come.${name} < gone.${name} or (come.${name} is null) <> (gone.${name} is null))`,
        ]
      : [`'${label}', count(*) filter (where come.${name} is distinct from gone.${name})`];
  });
  const named = key.length > 0 ? key.slice(0, 3).join(" || ' ' || ") : "''";
  return `with ${sides(pair, item)},
  before as materialized (${text("before")}),
  after as materialized (${text("after")}),
  ${parted}
  select jsonb_build_object('before', (select count(*) from before), 'after', (select count(*) from after),
    'changed', (select jsonb_build_object(${[...changed, "'rows', count(*)"].join(", ")}) from gone join come on ${same}),
    'gone', (select count(*) from gone where not exists (select from come where ${same})),
    'come', (select count(*) from come where not exists (select from gone where ${same})),
    'rows', (select jsonb_agg(named) from (
      select 'gone' as side, left(${named}, 200) as key from gone where not exists (select from come where ${same})
      union all select 'come', left(${named}, 200) from come where not exists (select from gone where ${same}) limit 6) named));`;
};

const comparison = (pair: Pair, item: Item) => {
  if (isPartRead(pair.name)) {
    const named = (side: "before" | "after") =>
      `select * from (${bound(pair[side], item)}) raw (${numbered(pair[side].columns.length).join(", ")})`;
    return comparedParts(pair.name, item, named("before"), named("after"));
  }
  const list = listed.get(pair.before.columns.join(" "));
  return list ? listComparison(pair, item, list) : keyedComparison(pair, item);
};

const planOf = (pair: Pair, side: "before" | "after", item: Item) => {
  const statement = pair[side];
  const values = statement.arguments.map((argument) => quoted(valueFor(argument, item))).join(", ");
  return `explain (analyze, buffers, timing off, format json) execute ${side}_read${values && ` (${values})`};`;
};

type PlanNode = {
  "Node Type": string;
  "Relation Name"?: string;
  "Actual Loops": number;
  "Shared Hit Blocks": number;
  "Shared Read Blocks": number;
  "Temp Read Blocks": number;
  "Temp Written Blocks": number;
  Plans?: PlanNode[];
};

const readWhole = (node: PlanNode): string[] => [
  ...(node["Node Type"] === "Seq Scan" && node["Actual Loops"] > 0 && node["Relation Name"]
    ? [node["Relation Name"]]
    : []),
  ...(node.Plans ?? []).flatMap(readWhole),
];

const pages = (text: string) => {
  const start = text.indexOf("[");
  if (start < 0) return null;
  const plan = JSON.parse(text.slice(start, text.lastIndexOf("]") + 1))[0];
  return {
    pages:
      plan.Plan["Shared Hit Blocks"] +
      plan.Plan["Shared Read Blocks"] +
      plan.Plan["Temp Read Blocks"] +
      plan.Plan["Temp Written Blocks"],
    ms: Math.round(plan["Execution Time"] * 10) / 10,
    whole: [...new Set(readWhole(plan.Plan))],
    plan,
  };
};

const worst = new Map<string, number>();
const keepPlans = (read: string, item: string, old: unknown, now: unknown, excess: number) => {
  if (excess <= (worst.get(read) ?? 0)) return;
  worst.set(read, excess);
  mkdirSync(join(state, "plans"), { recursive: true });
  writeFileSync(
    join(state, "plans", `${read.replace(/[^a-z0-9]+/gi, "-")}.json`),
    JSON.stringify({ read, item, before: old, after: now })
  );
};

const before = statementsOf(options.before);
const after = statementsOf(options.after);
const renamed = new Map<string, { name: string; recast: Recast }>(
  ["the decisions of an issue", "the decisions of a spec's margin"].map((read) => [
    `${read} (2)`,
    { name: `${read} (3)`, recast: { before: { 1: "c1 - 1" } } },
  ])
);
const pairs: Pair[] = [];
const alone: string[] = [];
const paired = new Set<string>();
for (const [name, statement] of before) {
  const moved = renamed.get(name);
  const other = moved && !before.has(moved.name) ? moved : undefined;
  const now = after.get(other?.name ?? name);
  if (now) {
    pairs.push({
      name,
      target: statement.target,
      before: statement,
      after: now,
      recast: other?.recast,
    });
    paired.add(other?.name ?? name);
  } else alone.push(`the build before alone: ${name}`);
}
for (const name of after.keys()) if (!paired.has(name)) alone.push(`this build alone: ${name}`);

type Result = {
  read: string;
  item: string;
  before?: number;
  after?: number;
  moved?: number;
  in_part?: number;
  beside?: number;
  twice?: number;
  gone?: number;
  come?: number;
  anew?: number;
  differs?: Record<string, number>;
  changed?: Record<string, number>;
  rows?: unknown[];
  pages?: { before: number; after: number };
  ms?: { before: number; after: number };
  whole?: string[];
};
const resultsFile = join(state, "results.jsonl");
const results: Result[] = existsSync(resultsFile)
  ? readFileSync(resultsFile, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line))
  : [];
const done = new Set(results.map((result) => `${result.read}\n${result.item}`));
const keyOf = (item: Item) => String(Object.values(item)[0]);

for (const pair of pairs.filter((pair) => pair.name.includes(options.only))) {
  const waiting = itemsOf(pair.target).filter((item) => !done.has(`${pair.name}\n${keyOf(item)}`));
  for (let at = 0; at < waiting.length; at += Number(options.batch)) {
    const items = waiting.slice(at, at + Number(options.batch));
    const prepared = (["before", "after"] as const).map((side) => {
      const types = pair[side].arguments.map((argument) => argument.type).join(", ");
      const mode = pair[side].generic ? "force_generic_plan" : "force_custom_plan";
      return `prepare ${side}_read${types && ` (${types})`} as ${withThisBuildsNames(pair[side].sql)};
\\set ${side}_mode ${mode}`;
    });
    const whole = items.find((item) => Object.values(item).every((value) => value !== null));
    const answer = run(
      [
        ...prepared,
        // The first run in a connection also reads the catalog, which is no cost of the statement.
        ...(["before", "after"] as const).flatMap((side) => [
          `set plan_cache_mode = :${side}_mode;`,
          `\\echo @first ${side}`,
          planOf(pair, side, whole ?? items[0]),
        ]),
        ...items.flatMap((item, index) => [
          ...(index % 2 ? (["after", "before"] as const) : (["before", "after"] as const)).flatMap(
            (side) => [
              `set plan_cache_mode = :${side}_mode;`,
              `\\echo @${side} ${index}`,
              planOf(pair, side, item),
            ]
          ),
          "set plan_cache_mode = force_custom_plan;",
          `\\echo @rows ${index}`,
          comparison(pair, item),
        ]),
        "\\echo @end",
      ].join("\n")
    );
    if (!answer.includes("@end")) throw new Error(`the query ended early: ${answer.slice(-2000)}`);
    const answered = new Map(
      answer.split(/^@/m).map((part) => {
        const end = part.indexOf("\n");
        return [part.slice(0, end), part.slice(end + 1)] as const;
      })
    );
    for (const [index, item] of items.entries()) {
      const rows = (answered.get(`rows ${index}`) ?? "")
        .split("\n")
        .find((line) => line.startsWith("{"));
      const [old, now] = [
        pages(answered.get(`before ${index}`) ?? ""),
        pages(answered.get(`after ${index}`) ?? ""),
      ];
      const result: Result = {
        read: pair.name,
        item: keyOf(item),
        ...(rows ? JSON.parse(rows) : {}),
        ...(old && now
          ? {
              pages: { before: old.pages, after: now.pages },
              ms: { before: old.ms, after: now.ms },
              whole: now.whole,
            }
          : {}),
      };
      if (old && now) keepPlans(pair.name, keyOf(item), old.plan, now.plan, now.pages - old.pages);
      results.push(result);
      appendFileSync(resultsFile, `${JSON.stringify(result)}\n`);
    }
    const errors = answer.split("\n").filter((line) => line.includes("ERROR:"));
    if (errors.length > 0)
      appendFileSync(join(state, "errors.txt"), `${pair.name}\n${errors.join("\n")}\n`);
  }
}

const sum = (list: Result[], of: (result: Result) => number | undefined) =>
  list.reduce((total, result) => total + (of(result) ?? 0), 0);
const median = (list: Result[], side: "before" | "after") =>
  list.map((result) => result.ms?.[side] ?? 0).sort((a, b) => a - b)[Math.floor(list.length / 2)];
const took = (list: Result[]) =>
  `median ${median(list, "before")} ms before and ${median(list, "after")} now`;
const differing = (result: Result) =>
  Object.values(result.differs ?? {}).some((count) => count > 0);
for (const line of alone) console.log(line);
for (const pair of pairs) {
  const read = results.filter((result) => result.read === pair.name);
  if (read.length === 0) continue;
  const changed = new Map<string, number>();
  for (const [column, count] of read.flatMap((result) => Object.entries(result.changed ?? {})))
    if (count > 0) changed.set(column, (changed.get(column) ?? 0) + count);
  const counted = read.filter((result) => result.pages);
  const more = counted.filter((result) => (result.pages?.after ?? 0) > (result.pages?.before ?? 0));
  if (isPartRead(pair.name)) {
    const columns = new Map<string, number>();
    for (const result of read)
      for (const [name, count] of Object.entries(result.differs ?? {}))
        columns.set(name, (columns.get(name) ?? 0) + count);
    const unlike = [...columns]
      .filter(([, count]) => count > 0)
      .map(([name, count]) => `${name} ${count}`);
    console.log(
      `${pair.name}: ${read.length} items, ${sum(read, (r) => r.before)} rows before and ${sum(read, (r) => r.after)} now; ` +
        `${sum(read, (r) => r.gone)} gone and ${sum(read, (r) => r.come)} new; ` +
        `${sum(read, (r) => r.anew)} cut anew from words that no index has read; ` +
        `rows that differ: ${unlike.join(", ") || "none"}, in ${read.filter(differing).length} items; ` +
        `${read.filter((r) => r.before === undefined).length} not compared; ` +
        `${sum(counted, (r) => r.pages?.before)} pages before and ${sum(counted, (r) => r.pages?.after)} now, more for ${more.length} items; ${took(counted)}`
    );
    continue;
  }
  const whole = [...new Set(counted.flatMap((result) => result.whole ?? []))];
  console.log(
    `${pair.name}: ${read.length} items, ${sum(read, (r) => r.before)} rows before and ${sum(read, (r) => r.after)} now; ` +
      `${sum(read, (r) => r.moved)} with a later time, ${sum(read, (r) => r.in_part)} at a part and no longer at the whole text, ` +
      `${sum(read, (r) => r.beside)} of a whole text beside its block, ${sum(read, (r) => r.twice)} answered twice before; ` +
      `${sum(read, (r) => r.gone)} gone and ${sum(read, (r) => r.come)} new with no reason; ` +
      (changed.size > 0
        ? `changed: ${[...changed].map(([column, count]) => `${column} ${count}`).join(", ")}; `
        : "") +
      `${read.filter((r) => r.before === undefined).length} not compared; ` +
      `${sum(counted, (r) => r.pages?.before)} pages before and ${sum(counted, (r) => r.pages?.after)} now, more for ${more.length} items` +
      (whole.length > 0 ? `; now reads the whole of ${whole.join(", ")}` : "") +
      `; ${took(counted)}`
  );
}
const unexplained = (result: Result) =>
  Object.entries(result.changed ?? {}).some(
    ([column, count]) => count > 0 && column !== "rows" && !column.endsWith(" later")
  );
process.exit(
  results.some(
    (result) =>
      result.gone ||
      result.come ||
      unexplained(result) ||
      differing(result) ||
      result.before === undefined
  )
    ? 1
    : 0
);
