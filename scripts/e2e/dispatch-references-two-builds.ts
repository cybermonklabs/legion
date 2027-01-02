import { readFileSync, statSync } from "node:fs";

type Answer = { status: number; body: string };
type Reader = { name: string; headers: Record<string, string> };
type Item = { label: string; id: string; issue?: string };
type Page = Record<string, unknown>;
type ReadOn = (page: Page, query: URLSearchParams) => Record<string, string> | undefined;
type RouteForm = {
  route: string;
  form: string;
  path: string;
  counted?: boolean;
  added?: string;
  readOn?: ReadOn;
  trees?: boolean;
  header?: string;
  body?: Page;
  varies?: string[];
  vectorArms?: boolean;
};
type ItemRead = {
  route: string;
  counted?: boolean;
  treesCounted?: boolean;
  query?: string;
  readOn?: ReadOn;
  past?: boolean;
  header?: string;
  body?: Page;
  varies?: string[];
  vectorArms?: boolean;
};

const cfg = JSON.parse(readFileSync(process.env.COMPARE_MANIFEST as string, "utf8"));
const agentToken = process.env.COMPARE_AGENT_TOKEN;

function cookieHeader(jarPath: string) {
  const pairs: string[] = [];
  for (const line of readFileSync(jarPath, "utf8").split(/\r?\n/)) {
    if (!line || (line.startsWith("#") && !line.startsWith("#HttpOnly_"))) continue;
    const fields = line.split("\t");
    if (fields.length >= 7) pairs.push(`${fields[5]}=${fields[6]}`);
  }
  if (pairs.length === 0) throw new Error(`no cookies in ${jarPath}`);
  return pairs.join("; ");
}

const readers: Reader[] = cfg.readers.map((r: { name: string; kind: string; jar: string }) => ({
  name: r.name,
  headers:
    r.kind === "cookie"
      ? { Cookie: cookieHeader(r.jar) }
      : { Authorization: `Bearer ${agentToken}` },
}));

const sample = cfg.sample === true;
const requests: RouteForm[] = [];

const byOffset: ReadOn = (page, query) => {
  const items = page.items as unknown[];
  const offset = Number(query.get("offset") ?? 0) + items.length;
  return items.length > 0 && offset < (page.total as number)
    ? { offset: String(offset) }
    : undefined;
};
const byCorrection =
  (bound: "after" | "before"): ReadOn =>
  (page) => {
    const last = (page.items as { edited_at: string; id: string }[]).at(-1);
    return last && { [bound]: `${last.edited_at},${last.id}`, limit: "1" };
  };
const byHistoryTime: ReadOn = (page) => {
  const last = (page.entries as { edited_at: string }[]).at(-1);
  return last && { before: last.edited_at };
};
const byPublication: ReadOn = (page) => {
  const last = (page.items as { source_seq?: number }[]).at(-1);
  return last?.source_seq === undefined ? undefined : { after: String(last.source_seq) };
};
const fromTheMiddle: ReadOn = (page, query) => {
  const published = ((page.edges ?? []) as { source_seq?: number }[])
    .flatMap((edge) => edge.source_seq ?? [])
    .sort((a, b) => a - b);
  return query.has("since") || published.length === 0
    ? undefined
    : { since: String(published[published.length >> 1]) };
};

const edgeKinds = [
  "affects,anchored_to,answers,attached_to,authored_by,blocked_by,changed_by_run,child_of",
  "constrained_by,decided_by,depends_on,followed_by,from_ask,has_kind,mentions,owned_by,part_of",
  "prevented_by,replies_to,serves,shaped,triggered_by",
].join(",");
const nodeKinds = [
  "artifact,ask,ask_block,block,comment,comment_block,component,constraint,interaction,issue,lens",
  "lens_block,lens_kind,message,message_block,page,person,result,risk,role,session",
].join(",");
const searchVaries = ["took_ms", "search_id"];
const atPastTime = " as of a past time";

const itemReads: Record<string, ItemRead[]> = {
  issues: [
    { counted: true, route: "GET /api/v1/issues/{id}", past: true },
    { route: "GET /api/v2/issues/{id}" },
    { counted: true, route: "GET /api/v2/issues/{id}", query: "include=referenced_by_count" },
    { route: "GET /api/v1/issues/{id}/comments", past: true },
    { route: "GET /api/v1/issues/{id}/comments", query: "order=activity" },
    { route: "GET /api/v2/issues/{id}/comments", query: "limit=3", readOn: byOffset },
    { route: "GET /api/v2/issues/{id}/comment-threads" },
    { route: "GET /api/v1/issues/{id}/messages", past: true },
    { route: "GET /api/v2/issues/{id}/messages" },
    { route: "GET /api/v2/issues/{id}/message-threads" },
    { route: "GET /api/v1/issues/{id}/asks", query: "thread=1", past: true },
    { route: "GET /api/v2/issues/{id}/asks", query: "include=thread" },
    { route: "GET /api/v2/issues/{id}/ask-threads" },
    { counted: true, route: "GET /api/v1/issues/{id}/decisions" },
    { counted: true, route: "GET /api/v1/issues/{id}/decisions", query: "view=spec-marks" },
    {
      counted: true,
      route: "GET /api/v2/issues/{id}/decisions",
      query: "include=entries,open_questions",
    },
    { counted: true, route: "GET /api/v2/issues/{id}/decisions", query: "view=spec-marks" },
    { route: "GET /api/v1/issues/{id}/coverage" },
    { route: "GET /api/v2/issues/{id}/coverage" },
    { route: "GET /api/v1/issues/{id}/map" },
    { route: "GET /api/v2/issues/{id}/map" },
    { route: "GET /api/v2/issues/{id}/tree" },
    { route: "GET /api/v2/issues/{id}/tree", query: "view=plan" },
    { route: "GET /api/v2/issues/{id}/tree", query: "view=conversation" },
    { route: "GET /api/v1/issues/{id}/events", past: true },
    { route: "GET /api/v2/issues/{id}/events" },
    { route: "GET /api/v2/issues/{id}/artifacts", query: "include=text,blocks&limit=10" },
    { route: "GET /api/v2/issues/{id}/nodes", query: "state=proposed" },
    {
      route: "GET /api/v2/reference-reads",
      query: "read=/api/v1/issues/{id}/references&read=/api/v1/issues/{id}/decisions",
    },
    { counted: true, route: "GET /api/v1/issues/{id}/references", query: "counts=only" },
    { counted: true, route: "GET /api/v1/issues/{id}/references", query: "direction=in&limit=50" },
    {
      counted: true,
      route: "GET /api/v2/issues/{id}/references",
      query: "relation=mentions_in&limit=50",
    },
    {
      counted: true,
      route: "GET /api/v2/issues/{id}/references",
      query: "relation=mentions_out&limit=50",
    },
    { counted: true, route: "GET /api/v2/issues/{id}/reference-summary" },
    { counted: true, route: "GET /api/v2/issues/{id}/reference-summary", query: "mentions=false" },
    ...["header", "details"].flatMap((surface) => {
      const query = `to=dispatch://{id}&surface=${surface}&kind=${edgeKinds}&node_kind=${nodeKinds}`;
      return [
        {
          counted: true,
          treesCounted: true,
          route: "GET /api/v2/reference-rows",
          query: `${query}&limit=5`,
          readOn: ((page, asked) =>
            page.more
              ? { offset: String(Number(asked.get("offset") ?? 0) + 5) }
              : undefined) as ReadOn,
        },
        { counted: true, route: "GET /api/v2/reference-row-count", query },
      ];
    }),
  ],
  artifacts: [
    { route: "GET /api/v1/artifacts/{id}", past: true },
    { route: "GET /api/v2/artifacts/{id}", query: "include=text,blocks" },
    { route: "GET /api/v1/artifacts/{id}/text", query: "blocks=true", past: true },
    { route: "GET /api/v1/artifacts/{id}/blocks" },
    { route: "GET /api/v1/artifacts/{id}/comments", past: true },
    { route: "GET /api/v2/artifacts/{id}/comments" },
    { route: "GET /api/v1/artifacts/{id}/asks", past: true },
    { route: "GET /api/v2/artifacts/{id}/asks", query: "include=thread" },
    { counted: true, route: "GET /api/v2/artifacts/{id}/references", query: "direction=out" },
    { counted: true, route: "GET /api/v2/artifacts/{id}/references", query: "direction=in" },
    { route: "GET /api/v1/references/questions", query: "kind=artifact&id={id}" },
  ],
  comments: [
    { route: "GET /api/v1/comments/{id}", past: true },
    { counted: true, route: "GET /api/v1/comments/{id}/blocks" },
    { route: "GET /api/v1/comments/{id}/history", past: true },
    {
      route: "GET /api/v1/comments/{id}/history",
      query: "before=9999-01-01T00:00:00Z",
      readOn: byHistoryTime,
    },
    { counted: true, route: "GET /api/v2/comments/{id}", query: "include=blocks" },
    { route: "GET /api/v2/comments/{id}/body", header: "ETag" },
    { route: "GET /api/v2/comments/{id}/corrections" },
    {
      route: "GET /api/v2/comments/{id}/corrections",
      query: "limit=100",
      readOn: byCorrection("after"),
    },
    {
      route: "GET /api/v2/comments/{id}/corrections",
      query: "limit=1",
      readOn: byCorrection("before"),
    },
    { route: "GET /api/v1/references/questions", query: "kind=comment&id={id}" },
  ],
  asks: [
    { counted: true, route: "GET /api/v1/asks/{id}", past: true },
    { counted: true, route: "GET /api/v2/asks/{id}", query: "include=thread" },
    { route: "GET /api/v1/references/questions", query: "kind=ask&id={id}" },
  ],
  messages: [
    { route: "GET /api/v1/messages/{id}", past: true },
    { route: "GET /api/v1/messages/{id}/blocks" },
    { route: "GET /api/v1/messages/{id}/history", past: true },
    { route: "GET /api/v2/messages/{id}", query: "include=blocks" },
    { route: "GET /api/v2/messages/{id}/corrections" },
  ],
  nodes: [
    { counted: true, route: "GET /api/v1/references", query: "to={id}", readOn: fromTheMiddle },
    { route: "GET /api/v1/references", query: "to={id}&view=node" },
    { route: "GET /api/v2/references", query: "to={id}&after=0&limit=2", readOn: byPublication },
    { counted: true, route: "GET /api/v2/references", query: "to={id}&limit=2", readOn: byOffset },
    { route: "GET /api/v1/reference-targets", query: "ref={id}" },
    { route: "GET /api/v2/reference-targets", query: "ref={id}" },
    { route: "GET /api/v1/lenses", query: "on={id}" },
    { route: "GET /api/v2/lenses", query: "on={id}" },
  ],
  branches: [{ route: "GET /api/v2/issues/{issue}/tree", query: "branch={id}" }],
  pairs: [
    { counted: true, route: "GET /api/v1/block-links", query: "{id}" },
    { counted: true, route: "GET /api/v2/block-links", query: "{id}" },
  ],
  projects: [
    { route: "GET /api/v1/inbox" },
    { route: "GET /api/v2/me/inbox" },
    {
      route: "GET /api/v2/asks",
      query: "project={id}&include=thread&limit=10",
      varies: ["as_of"],
    },
    {
      route: "POST /api/v2/projects/{id}/related-searches",
      body: { text: "The first requirement" },
    },
    { route: "GET /api/v2/projects/{id}/artifacts", query: "include=text,blocks&limit=10" },
    { route: "GET /api/v1/projects/{id}/artifacts" },
    { route: "GET /api/v1/people/alice@example.com/nodes" },
    { route: "GET /api/v2/nodes", query: "person=alice@example.com" },
    { route: "GET /api/v1/events/log", query: "after=0" },
    { route: "GET /api/v2/events", query: "after=0" },
  ],
  searches: [
    { route: "GET /api/v1/search", query: "q={id}", past: true, varies: searchVaries },
    { route: "GET /api/v1/search/results", query: "q={id}", past: true, varies: searchVaries },
    { route: "GET /api/v2/search-results", query: "q={id}", varies: searchVaries },
    ...[
      { query: "q={id}&keywords_only=true" },
      { query: "q={id}&kind=issue" },
      { query: "q={id}", vectorArms: true },
    ].map((form) => ({
      ...form,
      route: "GET /api/v1/search/results",
      past: true,
      varies: searchVaries,
    })),
  ],
};

for (const key of cfg.issues) {
  requests.push({
    route: "GET /api/v1/issues/{key}/references",
    form: `${key} versions absent`,
    path: `/api/v1/issues/${key}/references`,
  });
  if (!sample) {
    requests.push({
      route: "GET /api/v1/issues/{key}/references",
      form: `${key} versions=latest`,
      path: `/api/v1/issues/${key}/references?versions=latest`,
    });
  }
  for (const rel of sample ? ["links", "linked_from"] : ["links", "linked_from", "members"]) {
    requests.push({
      route: "GET /api/v2/issues/{key}/references",
      form: `${key} relation=${rel}`,
      path: `/api/v2/issues/${key}/references?relation=${rel}`,
      added: `"relation":"${rel}",`,
      counted: true,
    });
  }
}

const encSince = encodeURIComponent(cfg.sinceSeq);
for (const node of cfg.nodes) {
  const encRef = encodeURIComponent(node.ref);
  const named = `${node.label ?? node.ref} (${node.kind})`;
  for (const dir of ["to", "from"]) {
    requests.push({
      route: "GET /api/v1/references",
      form: `${dir}=${named}`,
      path: `/api/v1/references?${dir}=${encRef}`,
      counted: dir === "from",
    });
    if (!sample) {
      requests.push({
        route: "GET /api/v1/references",
        form: `${dir}=${named} kind=mentions`,
        path: `/api/v1/references?${dir}=${encRef}&kind=mentions`,
      });
      requests.push({
        route: "GET /api/v1/references",
        form: `${dir}=${named} since=${cfg.sinceSeq}`,
        path: `/api/v1/references?${dir}=${encRef}&since=${encSince}`,
      });
    }
    requests.push({
      route: "GET /api/v2/references",
      form: `${dir}=${named}`,
      path: `/api/v2/references?${dir}=${encRef}`,
      counted: dir === "from",
    });
    if (!sample) {
      requests.push({
        route: "GET /api/v2/references",
        form: `${dir}=${named} kind=mentions`,
        path: `/api/v2/references?${dir}=${encRef}&kind=mentions`,
      });
      requests.push({
        route: "GET /api/v2/references",
        form: `${dir}=${named} after=${cfg.sinceSeq}`,
        path: `/api/v2/references?${dir}=${encRef}&after=${encSince}`,
      });
    }
  }
}

for (const art of cfg.artifacts) {
  requests.push({
    route: "GET /api/v1/artifacts/{id}/references",
    form: sample ? art.label : `${art.label} (${art.id})`,
    path: `/api/v1/artifacts/${art.id}/references`,
    counted: true,
  });
}

const items: Record<string, Item[]> = {
  ...cfg.items,
  issues: cfg.issues.map((key: string) => ({ label: key, id: key })),
  artifacts: cfg.artifacts,
  nodes: cfg.nodes.map((node: { kind: string; ref: string; label?: string }) => ({
    label: `${node.label ?? node.ref} (${node.kind})`,
    id: node.ref,
  })),
};
for (const [kind, reads] of Object.entries(cfg.mode === "compare" ? {} : itemReads)) {
  for (const item of items[kind] ?? []) {
    for (const { route, query, past, treesCounted, ...read } of reads) {
      const asked = query === undefined ? route : `${route}?${query}`;
      const name = read.vectorArms ? `${asked} by vector arms` : asked;
      const path = asked
        .replace(/^[A-Z]+ /, "")
        .replace("{issue}", item.issue ?? "")
        .replaceAll("{id}", kind === "pairs" ? item.id : encodeURIComponent(item.id));
      requests.push({ ...read, route: name, form: item.label, path });
      requests.push({
        ...read,
        counted: treesCounted,
        route: name,
        form: `${item.label} with trees`,
        path,
        trees: true,
      });
      for (const cut of past ? (cfg.cuts ?? []) : []) {
        requests.push({
          ...read,
          counted: false,
          header: "Dispatch-As-Of-Absent",
          route: `${name}${atPastTime}`,
          form: `${item.label} as of ${cut}`,
          path: `${path}${query === undefined ? "?" : "&"}as_of=${encodeURIComponent(cut)}`,
        });
      }
    }
  }
}

function prettyLines(raw: string) {
  try {
    return raw
      .trimEnd()
      .split("\n")
      .flatMap((page) => JSON.stringify(JSON.parse(page), null, 2).split("\n"));
  } catch {
    return raw.split("\n");
  }
}

function differingPaths(a: unknown, b: unknown, path = "$"): string[] {
  if (Object.is(a, b)) return [];
  if (typeof a !== "object" || typeof b !== "object" || a === null || b === null) return [path];
  const names = new Set([...Object.keys(a), ...Object.keys(b)]);
  return [...names].flatMap((name) =>
    differingPaths((a as Page)[name], (b as Page)[name], `${path}.${name}`)
  );
}

function pathsOnly(rawA: string, rawB: string) {
  try {
    const [a, b] = [rawA, rawB].map((raw) =>
      raw
        .trimEnd()
        .split("\n")
        .map((page) => JSON.parse(page))
    );
    const paths = differingPaths(a, b);
    if (paths.length === 0)
      return "the values are equal and the bytes differ (key order or whitespace)";
    return `${paths.length} values differ: ${paths.slice(0, 20).join(", ")}${paths.length > 20 ? ", ..." : ""}`;
  } catch {
    return `the answers are no JSON: ${rawA.length} and ${rawB.length} characters`;
  }
}

function firstDiff(labelA: string, rawA: string, labelB: string, rawB: string) {
  const a = prettyLines(rawA);
  const b = prettyLines(rawB);
  const max = Math.max(a.length, b.length);
  let first = -1;
  for (let i = 0; i < max; i++) {
    if (a[i] !== b[i]) {
      first = i;
      break;
    }
  }
  if (first === -1) {
    return `raw bytes differed (key order or whitespace): ${labelA}=${rawA.slice(0, 200)} vs ${labelB}=${rawB.slice(0, 200)}`;
  }
  const start = Math.max(0, first - 2);
  const end = Math.min(max, first + 10);
  const lines = [`first difference at line ${first + 1}:`];
  for (let i = start; i < end; i++) {
    if (a[i] === b[i]) {
      lines.push(`  ${i + 1}: ${a[i] ?? ""}`);
    } else {
      if (i < a.length) lines.push(`- ${labelA} ${i + 1}: ${a[i]}`);
      if (i < b.length) lines.push(`+ ${labelB} ${i + 1}: ${b[i]}`);
    }
  }
  return lines.join("\n");
}

const mostPages = 4;

async function read(base: string, reader: Reader, req: RouteForm): Promise<Answer> {
  const url = new URL(base + req.path);
  const headers = {
    ...reader.headers,
    ...(req.trees ? { "Dispatch-Trees": "1" } : {}),
    ...(req.vectorArms ? { "Dispatch-Meaning-Vector-Arms": "on" } : {}),
    ...(req.body ? { "Content-Type": "application/json", Origin: base } : {}),
  };
  const sent = req.body ? { method: "POST", body: JSON.stringify(req.body) } : {};
  let answered = "";
  for (let page = 1; ; page++) {
    const res = await fetch(url, {
      ...sent,
      headers,
      signal: AbortSignal.timeout(cfg.timeoutMs),
    });
    let body = await res.text();
    for (const field of req.varies ?? []) {
      body = body.replace(new RegExp(`"${field}":("[^"]*"|[^,}]*)`), `"${field}":null`);
    }
    if (req.header) {
      answered += `${JSON.stringify({ [req.header]: res.headers.get(req.header) })}\n`;
    }
    answered += body;
    const next = res.ok && req.readOn?.(JSON.parse(body), url.searchParams);
    if (!next || page === mostPages) return { status: res.status, body: answered };
    for (const [name, value] of Object.entries(next)) url.searchParams.set(name, value);
  }
}

function timedOut(res: Answer) {
  if (res.status !== 503) return false;
  try {
    return (
      JSON.parse(res.body.trimEnd().split("\n").at(-1) as string).code === "REFERENCES_TIMEOUT"
    );
  } catch {
    return false;
  }
}

async function retryAtIdle(base: string, reader: Reader, req: RouteForm, res: Answer) {
  for (let attempt = 1; attempt <= 4 && timedOut(res); attempt++) {
    await Bun.sleep(attempt * 1000);
    res = await read(base, reader, req);
  }
  return res;
}

type Side = { url: string; log: string };
type Statements = Map<string, { pages: number; query: string }>;
type Cost = { ms: number; statements?: Statements };

let runAlone: Statements = new Map();

async function statementsSince(log: string, from: number): Promise<Statements> {
  await Bun.sleep(40);
  const statements: Statements = new Map();
  for (const line of (await Bun.file(log).slice(from).text()).split("\n")) {
    if (line[0] !== "{") continue;
    const { id, pages, query } = JSON.parse(line);
    if (!runAlone.has(id))
      statements.set(id, { pages: pages + (statements.get(id)?.pages ?? 0), query });
  }
  return statements;
}

async function readOnce(side: Side, reader: Reader, req: RouteForm, cost: Cost) {
  const from = statSync(side.log).size;
  const began = performance.now();
  const res = await read(side.url, reader, req);
  cost.ms = Math.min(cost.ms, performance.now() - began);
  if (res.status === 404) return false;
  const asked = `${req.route}, ${req.form}`;
  if (res.status !== 200) throw new Error(`${side.url} answered ${res.status} to ${asked}`);
  const ran = await statementsSince(side.log, from);
  if (ran.size === 0) throw new Error(`no page was counted for ${asked}`);
  if (cost.statements === undefined) {
    cost.statements = ran;
    return true;
  }
  for (const [id, statement] of cost.statements) {
    const again = ran.get(id);
    if (again === undefined) cost.statements.delete(id);
    else statement.pages = Math.min(statement.pages, again.pages);
  }
  return true;
}

const pagesOf = (cost: Cost) =>
  [...(cost.statements?.values() ?? [])].reduce((sum, { pages }) => sum + pages, 0);

async function statementsAtIdle(sides: Side[]): Promise<Statements> {
  const from = sides.map(({ log }) => statSync(log).size);
  await Bun.sleep(15_000);
  const ran = await Promise.all(sides.map(({ log }, n) => statementsSince(log, from[n] as number)));
  return new Map(ran.flatMap((statements) => [...statements]));
}

const leastRounds = 3;
const mostRounds = 15;

async function costsOf(sides: Side[], reader: Reader, req: RouteForm) {
  const base: Cost = { ms: Infinity };
  const head: Cost = { ms: Infinity };
  const turn = async (costs: Cost[]) => {
    const held = [];
    for (const [n, side] of sides.entries())
      held.push(await readOnce(side, reader, req, costs[n] as Cost));
    if (held[0] !== held[1])
      throw new Error(`one build alone answers 404 to ${req.route}, ${req.form}`);
    return held[0];
  };
  if (!(await turn([{ ms: Infinity }, { ms: Infinity }]))) return undefined;
  for (let round = 1; round <= mostRounds; round++) {
    if (round > leastRounds) {
      if (pagesOf(base) === pagesOf(head)) break;
      await Bun.sleep(100 * (round - leastRounds));
    }
    if (!(await turn([base, head])))
      throw new Error(`both builds stopped answering ${req.route}, ${req.form}`);
  }
  return { base, head };
}

function movedStatements(base: Cost, head: Cost) {
  const ran = new Map([...(base.statements ?? []), ...(head.statements ?? [])]);
  return [...ran]
    .map(([id, { query }]) => ({
      query,
      from: base.statements?.get(id)?.pages ?? 0,
      to: head.statements?.get(id)?.pages ?? 0,
    }))
    .filter(({ from, to }) => to !== from)
    .sort((a, b) => Math.abs(b.to - b.from) - Math.abs(a.to - a.from))
    .slice(0, 3)
    .map(({ query, from, to }) => `\n      ${from} -> ${to} of ${query}`)
    .join("");
}

async function compareCosts() {
  const sides = [
    { url: cfg.baseUrl, log: cfg.pagesLogs.base },
    { url: cfg.headUrl, log: cfg.pagesLogs.head },
  ];
  const earlier = await statementsAtIdle(sides);
  const later = await statementsAtIdle(sides);
  runAlone = new Map([...later].filter(([id]) => earlier.has(id)));
  console.log(
    `${cfg.stage}: ${runAlone.size} statements run without a request, and their pages are left out:`
  );
  for (const { query } of runAlone.values()) console.log(`     ${query.trim().slice(0, 120)}`);
  const costs = new Map<string, string[]>();
  const fewer: string[] = [];
  const more: string[] = [];
  const change = (base: number, head: number) => (base === head ? `${base}` : `${base} -> ${head}`);
  const reads = requests.flatMap((req) =>
    req.counted && req.readOn
      ? [
          { ...req, readOn: undefined, form: `${req.form}, the first page` },
          ...(req.trees ? [] : [req]),
        ]
      : [req]
  );
  const counted = readers.slice(0, 2).flatMap((reader, n) =>
    reads.map((req) => ({
      reader,
      req: n === 0 ? req : { ...req, form: `${req.form}, for bob` },
    }))
  );
  for (const { reader, req } of counted) {
    const pastSearch = req.route.includes("/search") && req.route.endsWith(atPastTime);
    if (!(req.counted || pastSearch)) continue;
    const cost = await costsOf(sides, reader, req);
    if (cost === undefined) continue;
    const { base, head } = cost;
    const pages = change(pagesOf(base), pagesOf(head));
    const shown = pastSearch ? `${change(Math.round(base.ms), Math.round(head.ms))} ms` : pages;
    costs.set(req.route, [...(costs.get(req.route) ?? []), `${req.form} ${shown}`]);
    if (!req.counted || pagesOf(head) === pagesOf(base)) continue;
    const list = `${req.route}, ${req.form}: ${pages}${movedStatements(base, head)}`;
    (pagesOf(head) > pagesOf(base) ? more : fewer).push(list);
  }
  console.log(
    `${cfg.stage}: pages of 8 KiB that PostgreSQL touches for each read that is counted, and the time of a search at a past time, each the least of ${leastRounds} reads or more after a first one; base -> head where they differ`
  );
  for (const [route, rows] of costs) console.log(`     ${route}: ${rows.join("; ")}`);
  if (fewer.length > 0)
    console.log(
      `     ${fewer.length} read(s) touch fewer pages on the head:\n  ${fewer.join("\n  ")}`
    );
  if (more.length > 0) {
    console.error(
      `stage=${cfg.stage}: ${more.length} read(s) touch more pages on the head:\n  ${more.join("\n  ")}`
    );
    process.exit(1);
  }
}

if (cfg.mode === "pages") {
  await compareCosts();
  process.exit(0);
}

const initial = cfg.mode === "initial";

const work: { reader: Reader; req: RouteForm }[] = [];
for (const reader of readers) {
  for (const req of requests) {
    if (!sample || !req.trees || reader === readers[0]) work.push({ reader, req });
  }
}

const nonVacuous = {
  pub2Links: 0,
  pub2LinkedFrom: 0,
  pub2Members: 0,
  alicePub2In: -1,
  bobPub2In: -1,
  notesOutgoing: 0,
  notesReferencedBy: 0,
};

function holdsSomething(value: unknown): boolean {
  if (typeof value !== "object" || value === null) return false;
  const lists = Object.values(value).filter((member) => Array.isArray(member));
  return Array.isArray(value)
    ? value.length > 0
    : lists.length === 0 || lists.some((list) => list.length > 0);
}

const answeredReads = new Set<string>();
const readOnReads = new Set<string>();
function tallyRead(req: RouteForm, res: Answer) {
  if (res.status !== 200) return;
  const lines = res.body.trimEnd().split("\n");
  const linesOfAPage = req.header ? 2 : 1;
  if (req.readOn && lines.length > linesOfAPage) readOnReads.add(req.route);
  const answer = JSON.parse(lines[linesOfAPage - 1] as string);
  if (holdsSomething(req.route.endsWith("&view=node") ? answer.node : answer))
    answeredReads.add(req.route);
}

const statusReaders = { alice: false, bob: false };

let aliceEdges = 0;
function tallySample(reader: Reader, req: RouteForm, res: Answer) {
  if (
    reader.name.startsWith("alice@example.com") &&
    req.route === "GET /api/v1/references" &&
    res.status === 200
  ) {
    aliceEdges += (JSON.parse(res.body).edges ?? []).length;
  }
}

let idleItems = 0;
let idleAnswered = 0;

const failures = new Map<number, string>();
function failed(i: number, message: string, baseBody: string, headBody: string) {
  failures.set(
    i,
    `${message}\n${sample ? pathsOnly(baseBody, headBody) : firstDiff("base", baseBody, "head", headBody)}`
  );
}

function judge(i: number, baseRes: Answer, headRes: Answer) {
  const { reader, req } = work[i];
  const where = `stage=${cfg.stage} reader="${reader.name}" route="${req.route}" form="${req.form}": `;

  if (baseRes.status >= 500 || headRes.status >= 500) {
    const baseTimedOut = timedOut(baseRes);
    const headTimedOut = timedOut(headRes);
    const who =
      baseTimedOut && headTimedOut
        ? "base and head"
        : baseTimedOut
          ? "base"
          : headTimedOut
            ? "head"
            : "";
    const reason = who
      ? `REFERENCES_TIMEOUT at idle (${who} still timed out after 4 idle asks; base=${baseRes.status} head=${headRes.status}; ${idleItems} item(s) asked again at idle, ${idleAnswered} answered)`
      : `5xx answer (base=${baseRes.status} head=${headRes.status})`;
    return failed(i, where + reason, baseRes.body.slice(0, 300), headRes.body.slice(0, 300));
  }
  if (baseRes.status !== headRes.status) {
    return failed(
      i,
      `${where}status differs (base=${baseRes.status} head=${headRes.status})`,
      baseRes.body,
      headRes.body
    );
  }
  const headBody =
    req.added !== undefined && !baseRes.body.includes(req.added)
      ? headRes.body.replaceAll(req.added, "")
      : headRes.body;
  if (baseRes.body !== headBody) {
    return failed(
      i,
      `${where}base and head answers differ (status=${baseRes.status})`,
      baseRes.body,
      headBody
    );
  }
  if (!initial) return;
  tallyRead(req, headRes);
  if (req.route === "GET /api/v2/comments/{id}/body" && req.form === "a status comment") {
    if (reader.name.startsWith("alice@")) statusReaders.alice = headRes.body.includes("PRIV-1");
    if (reader.name.startsWith("bob@")) statusReaders.bob = headRes.body.includes("PRIV-1");
  }

  if (sample) tallySample(reader, req, headRes);
  if (!sample && reader.name.startsWith("alice@example.com")) {
    if (
      req.route === "GET /api/v1/issues/{key}/references" &&
      req.form === "PUB-2 versions absent"
    ) {
      const parsed = JSON.parse(headRes.body);
      nonVacuous.pub2Links = (parsed.links ?? []).length;
      nonVacuous.pub2LinkedFrom = (parsed.linked_from ?? []).length;
      nonVacuous.pub2Members = (parsed.members ?? []).length;
    }
    if (req.route === "GET /api/v1/references" && req.form === "to=dispatch://PUB-2 (issue)") {
      nonVacuous.alicePub2In = (JSON.parse(headRes.body).edges ?? []).length;
    }
    if (
      req.route === "GET /api/v1/artifacts/{id}/references" &&
      req.form.startsWith("PUB-1/notes-md")
    ) {
      const parsed = JSON.parse(headRes.body);
      nonVacuous.notesOutgoing = (parsed.outgoing ?? []).length;
      nonVacuous.notesReferencedBy = (parsed.referenced_by ?? []).length;
    }
  }
  if (!sample && reader.name.startsWith("bob@example.com")) {
    if (req.route === "GET /api/v1/references" && req.form === "to=dispatch://PUB-2 (issue)") {
      nonVacuous.bobPub2In = (JSON.parse(headRes.body).edges ?? []).length;
    }
  }
}

const concurrency = 8;
let cursor = 0;
let concurrentAsks = 0;
let concurrentTimeouts = 0;
const heldForIdle: { i: number; baseRes: Answer; headRes: Answer }[] = [];

async function worker() {
  while (true) {
    const idx = cursor++;
    if (idx >= work.length) return;
    const { reader, req } = work[idx];
    const [baseRes, headRes] = await Promise.all([
      read(cfg.baseUrl, reader, req),
      read(cfg.headUrl, reader, req),
    ]);
    concurrentAsks += 2;
    if (timedOut(baseRes)) concurrentTimeouts++;
    if (timedOut(headRes)) concurrentTimeouts++;
    if (timedOut(baseRes) || timedOut(headRes)) {
      heldForIdle.push({ i: idx, baseRes, headRes });
    } else {
      judge(idx, baseRes, headRes);
    }
  }
}

await Promise.all(Array.from({ length: concurrency }, () => worker()));

heldForIdle.sort((a, b) => a.i - b.i);
idleItems = heldForIdle.length;
for (const held of heldForIdle) {
  const { reader, req } = work[held.i];
  if (timedOut(held.baseRes)) {
    held.baseRes = await retryAtIdle(cfg.baseUrl, reader, req, held.baseRes);
  }
  if (timedOut(held.headRes)) {
    held.headRes = await retryAtIdle(cfg.headUrl, reader, req, held.headRes);
  }
  if (!timedOut(held.baseRes) && !timedOut(held.headRes)) idleAnswered++;
}
for (const held of heldForIdle) judge(held.i, held.baseRes, held.headRes);

if (failures.size > 0) {
  const byRead = new Map<string, number>();
  for (const i of failures.keys()) {
    const { route } = work[i].req;
    byRead.set(route, (byRead.get(route) ?? 0) + 1);
  }
  const first = Math.min(...failures.keys());
  console.error(
    `${failures.get(first)}\n\nstage=${cfg.stage}: ${failures.size} of ${work.length} comparisons differ, in ${byRead.size} read(s):\n` +
      [...byRead].map(([route, count]) => `  ${count} of ${route}`).join("\n")
  );
  process.exit(1);
}

if (initial && !sample) {
  const empty = new Set(
    requests
      .filter(
        ({ route, readOn }) => !answeredReads.has(route) || (readOn && !readOnReads.has(route))
      )
      .map(({ route }) => route)
  );
  if (empty.size > 0) {
    console.error(
      `stage=${cfg.stage}: these reads answered no reader anything, or never a second page, so they compare nothing:\n` +
        [...empty]
          .map(
            (route) => `  ${answeredReads.has(route) ? "no second page" : "no answer"}: ${route}`
          )
          .join("\n")
    );
    process.exit(1);
  }
  if (!statusReaders.alice || statusReaders.bob) {
    console.error(
      `stage=${cfg.stage}: the status comment names PRIV-1 to alice: ${statusReaders.alice}, and to bob: ${statusReaders.bob}; it should to alice alone`
    );
    process.exit(1);
  }
  if (
    nonVacuous.pub2Links === 0 ||
    nonVacuous.pub2LinkedFrom === 0 ||
    nonVacuous.pub2Members === 0
  ) {
    console.error(`stage=${cfg.stage}: vacuous PUB-2 closure: ${JSON.stringify(nonVacuous)}`);
    process.exit(1);
  }
  if (nonVacuous.notesOutgoing === 0 || nonVacuous.notesReferencedBy === 0) {
    console.error(
      `stage=${cfg.stage}: vacuous notes-md artifact references: ${JSON.stringify(nonVacuous)}`
    );
    process.exit(1);
  }
  if (!(nonVacuous.alicePub2In > nonVacuous.bobPub2In)) {
    console.error(
      `stage=${cfg.stage}: alice reads ${nonVacuous.alicePub2In} edges into PUB-2 and bob ${nonVacuous.bobPub2In}; ` +
        `the lens alice reserves on PUB-2 should give her at least one edge more than him`
    );
    process.exit(1);
  }
}
let sampleNote = "";
if (initial && sample) {
  if (aliceEdges === 0) {
    console.error(
      `stage=${cfg.stage}: vacuous sample: alice@example.com reads no edge of any sampled issue`
    );
    process.exit(1);
  }
  sampleNote = `; alice@example.com reads ${aliceEdges} edges of GET /api/v1/references`;
}

const retryNote =
  idleItems > 0
    ? `; ${concurrentAsks} concurrent asks (${concurrentTimeouts} REFERENCES_TIMEOUT), ${idleItems} item(s) asked again at idle (${idleAnswered} answered)`
    : `; ${concurrentAsks} concurrent asks (0 REFERENCES_TIMEOUT), 0 items asked again at idle`;
console.log(
  `${cfg.stage}: ${work.length} comparisons matched byte for byte ` +
    (sample
      ? `(${readers.length} readers and ${requests.length} forms over ${cfg.issues.length} sampled issues${sampleNote})`
      : `(${readers.length} readers x ${requests.length} forms, since/after=${cfg.sinceSeq})`) +
    retryNote
);
