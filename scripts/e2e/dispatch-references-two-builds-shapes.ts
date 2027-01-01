import { readFileSync, writeFileSync } from "node:fs";

import { SQL } from "bun";

type Hub = {
  key: string;
  own: { comments: number; documents: number; asks: number };
  out: { issue: number; comment: number; artifact: number; ask: number };
  in: { comments: number; documents: number };
};
type Post = { path: string; body: Record<string, unknown> };
type Pools = { issue: string[]; comment: string[]; artifact: string[]; ask: string[] };

const busiest: Omit<Hub, "key">[] = [
  {
    own: { comments: 3181, documents: 209, asks: 252 },
    out: { issue: 1421, comment: 1185, artifact: 618, ask: 229 },
    in: { comments: 11981, documents: 2550 },
  },
  {
    own: { comments: 958, documents: 1614, asks: 1 },
    out: { issue: 160, comment: 1185, artifact: 815, ask: 19 },
    in: { comments: 7625, documents: 1372 },
  },
  {
    own: { comments: 5489, documents: 710, asks: 7 },
    out: { issue: 541, comment: 2574, artifact: 1824, ask: 46 },
    in: { comments: 10561, documents: 1647 },
  },
  {
    own: { comments: 4971, documents: 1339, asks: 205 },
    out: { issue: 992, comment: 2117, artifact: 1717, ask: 122 },
    in: { comments: 13400, documents: 2342 },
  },
  {
    own: { comments: 1763, documents: 312, asks: 96 },
    out: { issue: 2436, comment: 1659, artifact: 857, ask: 376 },
    in: { comments: 11265, documents: 3791 },
  },
  {
    own: { comments: 3546, documents: 129, asks: 305 },
    out: { issue: 1027, comment: 1944, artifact: 763, ask: 108 },
    in: { comments: 18843, documents: 2781 },
  },
  {
    own: { comments: 2580, documents: 288, asks: 110 },
    out: { issue: 1601, comment: 2625, artifact: 800, ask: 235 },
    in: { comments: 11846, documents: 1545 },
  },
  {
    own: { comments: 3665, documents: 273, asks: 111 },
    out: { issue: 1009, comment: 1277, artifact: 441, ask: 115 },
    in: { comments: 9985, documents: 2418 },
  },
  {
    own: { comments: 2313, documents: 155, asks: 155 },
    out: { issue: 4401, comment: 1737, artifact: 1534, ask: 1518 },
    in: { comments: 6411, documents: 2575 },
  },
  {
    own: { comments: 2831, documents: 140, asks: 258 },
    out: { issue: 1337, comment: 946, artifact: 567, ask: 114 },
    in: { comments: 6757, documents: 2365 },
  },
  {
    own: { comments: 1947, documents: 58, asks: 88 },
    out: { issue: 1364, comment: 686, artifact: 197, ask: 76 },
    in: { comments: 13148, documents: 2066 },
  },
];

const url = process.env.SHAPES_URL as string;
const share = Number(process.env.SHAPES_SHARE);
const headers = {
  Cookie: readFileSync(process.env.SHAPES_COOKIES as string, "utf8")
    .split("\n")
    .map((line) => line.split("\t"))
    .filter((fields) => fields.length >= 7)
    .map((fields) => `${fields[5]}=${fields[6]}`)
    .join("; "),
  Origin: url,
  "Content-Type": "application/json",
};
const sql = new SQL(process.env.DATABASE_URL as string, { max: 1 });

async function post({ path, body }: Post) {
  const response = await fetch(url + path, { method: "POST", headers, body: JSON.stringify(body) });
  const text = await response.text();
  if (!response.ok) throw new Error(`POST ${path} answered ${response.status}: ${text}`);
  return JSON.parse(text);
}

async function postAll(posts: Post[]) {
  let next = 0;
  await Promise.all(
    Array.from({ length: 24 }, async () => {
      for (let n = next++; n < posts.length; n = next++) await post(posts[n] as Post);
    })
  );
}

async function items(issue?: string): Promise<Pools> {
  const [row] = await sql`
    with items as (
      select 'issue' as kind, 'dispatch://' || key as ref from issues where ${issue ?? null}::text is null
      union all select 'comment', 'dispatch://' || issue_key || '/comment/' || id from comments
        where issue_key is not null and (${issue ?? null}::text is null or issue_key = ${issue ?? null})
      union all select 'artifact', 'dispatch://' || issue_key || '/artifact/' || slug from artifacts
        where issue_key is not null and not is_primary and (${issue ?? null}::text is null or issue_key = ${issue ?? null})
      union all select 'ask', 'dispatch://' || issue_key || '/ask/' || id from asks
        where issue_key is not null and (${issue ?? null}::text is null or issue_key = ${issue ?? null})
    )
    select json_object_agg(kind, refs) as pools
    from (select kind, json_agg(ref order by md5(ref)) as refs from items group by kind) pool`;
  return { issue: [], comment: [], artifact: [], ask: [], ...row.pools };
}

const words = (count: number) =>
  "The run of the check named the same three files as the run before it, so the change reaches no other reader of the list.\n\n".repeat(
    count
  );
const scaled = <Counts extends Record<string, number>>(counts: Counts) =>
  Object.fromEntries(
    Object.entries(counts).map(([name, count]) => [name, Math.ceil(count * share)])
  ) as Counts;

const corpus = await items();
const [{ project_key: project }] =
  await sql`select project_key from issues group by project_key order by count(*) desc, project_key limit 1`;
const citing = (
  await sql`select key from issues where closed_at is null order by md5(key) limit 400`
).map(({ key }: { key: string }) => key) as string[];

const hubs: Hub[] = [];
for (const [n, counts] of busiest.entries()) {
  const created = await post({
    path: "/api/v2/issues",
    body: {
      project,
      title: `Busy issue ${n + 1}`,
      spec: "An issue that many texts cite.\n",
      force: true,
    },
  });
  hubs.push({
    key: created.key,
    own: scaled(counts.own),
    out: scaled(counts.out),
    in: scaled(counts.in),
  });
}

const own: Post[] = hubs.flatMap(({ key, own: { comments, documents, asks }, out }, hub) => {
  const cited = (Object.keys(out) as (keyof Pools)[]).flatMap((kind) =>
    Array.from(
      { length: Math.min(out[kind], corpus[kind].length) },
      (_, n) => corpus[kind][(hub * 997 + n) % corpus[kind].length] as string
    )
  );
  let at = 0;
  const next = (count: number) =>
    Array.from({ length: count }, () => cited[(at++ * 7919) % cited.length]).join(" and ");
  const each = Math.max(3, Math.ceil(cited.length / documents));
  return [
    ...Array.from({ length: documents }, (_, n) => ({
      path: `/api/v1/issues/${key}/artifacts`,
      body: {
        name: `own-${n}.md`,
        content: Array.from(
          { length: Math.ceil(each / 3) },
          () => `It rests on ${next(3)}.\n\n`
        ).join(""),
      },
    })),
    ...Array.from({ length: comments }, (_, n) => ({
      path: `/api/v1/issues/${key}/comments`,
      body: { body: `Own comment ${n}. Seen in ${next(2 + (n % 2))}.\n\n${words(n % 12)}` },
    })),
    ...Array.from({ length: asks }, (_, n) => ({
      path: `/api/v1/issues/${key}/asks`,
      body: {
        question: `Own question ${n}, after ${next(2)}?`,
        options: [{ label: "Yes" }, { label: "No" }],
      },
    })),
  ];
});
await postAll(own);

const ownItems = await Promise.all(hubs.map(({ key }) => items(key)));
function target(hub: number, n: number) {
  const chance = (n * 37 + hub * 13) % 100;
  const kind = chance < 80 ? undefined : chance < 92 ? "comment" : chance < 96 ? "artifact" : "ask";
  const pool = kind ? (ownItems[hub] as Pools)[kind] : [];
  return pool[(n * 7919) % pool.length] ?? `dispatch://${(hubs[hub] as Hub).key}`;
}

function citations(kind: keyof Hub["in"]) {
  const left = hubs.map((hub, index) => ({ index, count: hub.in[kind] }));
  const posts: Post[] = [];
  for (let n = 0; ; n++) {
    left.sort((a, b) => b.count - a.count);
    const cited = left.slice(0, 4).filter(({ count }) => count > 0);
    if (cited.length === 0) return posts;
    for (const hub of cited) hub.count--;
    const names = cited.map(({ index }) => target(index, n)).join(" and ");
    const issue = citing[n % citing.length];
    posts.push(
      kind === "comments"
        ? {
            path: `/api/v1/issues/${issue}/comments`,
            body: { body: `Comment ${n} follows ${names}.\n\n${words(n % 4)}` },
          }
        : {
            path: `/api/v1/issues/${issue}/artifacts`,
            body: {
              name: `citing-${n}.md`,
              content: Array.from(
                { length: 4 },
                (_, part) => `Part ${part} follows ${names}.\n\n${words(4)}`
              ).join(""),
            },
          }
    );
  }
}
const citingPosts = [...citations("comments"), ...citations("documents")];
await postAll(citingPosts);
await sql.end();
writeFileSync(process.env.SHAPES_OUT as string, `${hubs.map(({ key }) => key).join("\n")}\n`);
console.log(
  `seeded ${hubs.length} busy issues with ${own.length} comments, documents and questions of their own, and ${citingPosts.length} comments and documents that cite them`
);
