import { readFileSync } from "node:fs";
import { say, type Server, sql, work } from "./rig";

type Text = { id: string; issue?: string; doc?: string; body: string; old?: string[]; by?: string; session?: string };
export const pool = {
  issues: [] as string[],
  comments: [] as Text[],
  docComments: [] as Text[],
  messages: [] as Text[],
  direct: [] as Text[],
  messageLinks: false,
  asks: [] as (Text & { labels: string[] })[],
  docs: [] as { id: string; project: boolean; address: string; lines?: string[] }[],
  cut: 0,
  hot: undefined as Text | undefined,
};
export type Sample = { phase: string; build: string; op: string; ms: number; status: number; code: string; at: number; path?: string };
export const samples: Sample[] = [];
export const madeOn = new Map<string, string>();
let seed = 20270102;
const random = () => {
  seed = (seed * 1664525 + 1013904223) % 4294967296;
  return seed / 4294967296;
};
const int = (n: number) => Math.floor(random() * n);
const pick = <T>(list: T[]) => list[int(list.length)] as T;
const filler = "the run of the check named the same three files as the run before it so the change reaches no other reader".split(" ");
const sentence = (n: number) => Array.from({ length: n }, () => pick(filler)).join(" ");
const unusual = ["naïve café — ½", "emoji 🎉🧪", "日本語の文", "`code` *em* **strong**", "<b>raw</b> & co", "x\u00a0y"];
export function link(): string {
  const issue = pick(pool.issues);
  const at = random();
  const comment = pool.comments.length > 0 && at < 0.35 ? pick(pool.comments) : undefined;
  if (comment) return `dispatch://${comment.issue}/comment/${comment.id}${random() < 0.3 ? "#b-b1" : ""}`;
  const ask = pool.asks.length > 0 && at < 0.5 ? pick(pool.asks) : undefined;
  if (ask?.issue) return `dispatch://${ask.issue}/ask/${ask.id}${random() < 0.5 ? "#b-b1" : ""}`;
  const doc = pool.docs.length > 0 && at < 0.65 ? pick(pool.docs) : undefined;
  if (doc) return `dispatch://${doc.address}`;
  if (pool.messageLinks && pool.messages.length > 0 && at < 0.8) {
    const message = pick(pool.messages);
    return `dispatch://${message.issue}/message/${message.id}`;
  }
  return `dispatch://${issue}`;
}
export function paragraph() {
  const words = `${sentence(4 + int(20))}${random() < 0.15 ? ` ${pick(unusual)}` : ""}`;
  return random() < 0.55 ? `${words} ${link()}${random() < 0.3 ? ` and ${link()}` : ""} ${sentence(3)}` : words;
}
export function body(parts = 1 + int(5)) {
  return Array.from({ length: parts }, () => {
    const at = random();
    if (at < 0.1) return `- ${paragraph()}\n- ${paragraph()}\n- ${paragraph()}`;
    if (at < 0.15) return `\`\`\`\n${sentence(8)}\n\`\`\``;
    if (at < 0.2) return `> ${paragraph()}`;
    if (at < 0.25) return `## ${sentence(3)}`;
    return paragraph();
  }).join(random() < 0.05 ? "\n\n\n" : "\n\n");
}
function edited(old: string) {
  const parts = old.split("\n\n");
  const at = random();
  if (at < 0.3) parts[int(parts.length)] = paragraph();
  else if (at < 0.5) parts.splice(int(parts.length + 1), 0, paragraph());
  else if (at < 0.65 && parts.length > 1) parts.splice(int(parts.length), 1);
  else if (at < 0.75 && parts.length > 1) parts.push(parts.shift() as string);
  else if (at < 0.85) return `${old} `;
  else return body();
  return parts.join("\n\n");
}

export async function timed(phase: string, server: Server, op: string, method: string, path: string, payload?: unknown) {
  const at = Date.now();
  const began = performance.now();
  const running = server.child;
  let answer: { status: number; text: string; json: any };
  try {
    answer = await server.call(method, path, payload);
  } catch (error) {
    answer = { status: 0, text: String(error), json: undefined };
  }
  if (answer.status === 0 && server.child !== running) {
    pool.cut++;
    return answer;
  }
  if (answer.status === 0) {
    await Bun.sleep(700);
    const lines = readFileSync(`${work}/logs/${server.name}.log`, "utf8").split("\n");
    say(`LOST ${method} ${path} on ${server.name} at ${new Date(at).toISOString()}: ${answer.text.slice(0, 120)}`);
    for (const line of lines.filter((line) => line.includes(`"path":"${path}"`)).slice(-4)) say(`   its request: ${line.slice(0, 700)}`);
    for (const line of lines.filter((line) => /panic|goroutine \d+ \[|runtime error|"aborted":true/i.test(line)).slice(-8)) say(`   a crash or a cut: ${line.slice(0, 500)}`);
  }
  const code = answer.status < 300 && answer.status > 0 ? "" : (answer.json?.error?.code ?? answer.json?.code ?? answer.text.slice(0, 200));
  const on = /\/issues\/([A-Z]+-\d+)\//.exec(path)?.[1];
  const made = answer.json?.artifact?.id ?? answer.json?.id;
  if (on && made) madeOn.set(String(made), on);
  samples.push({ phase, build: server.name, op, ms: performance.now() - began, status: answer.status, code: String(code), at, path });
  return answer;
}

// Release 102.6.0 writes messages: as the server "old", or as the build before itself (DIRECT).
const writesMessages = (server: Server) => server.name === "old" || (Boolean(process.env.DIRECT) && server.name === "base");
const ops: [number, string, (phase: string, server: Server, op: string) => Promise<unknown>][] = [
  [22, "comment.create", async (phase, server, op) => {
    const issue = pick(pool.issues);
    const words = body();
    const answer = await timed(phase, server, op, "POST", `/api/v1/issues/${issue}/comments`, { body: words });
    if (answer.json?.id) pool.comments.push({ id: answer.json.id, issue, body: words });
  }],
  [22, "comment.edit", async (phase, server, op) => {
    const text = pick(pool.comments);
    if (!text) return;
    const words = text.old?.length && random() < 0.2 ? pick(text.old) : edited(text.body);
    const answer = await timed(phase, server, op, "PATCH", `/api/v1/comments/${text.id}`, { body: words });
    if (answer.status === 200) {
      (text.old ??= []).push(text.body);
      text.body = words;
    }
  }],
  [5, "comment.reply", async (phase, server, op) => {
    const text = pick(pool.comments);
    if (!text) return;
    const words = body(1);
    const answer = await timed(phase, server, op, "POST", `/api/v1/issues/${text.issue}/comments`, { body: words, reply_to: text.id });
    if (answer.json?.id) pool.comments.push({ id: answer.json.id, issue: text.issue, body: words });
  }],
  [4, "comment.delete", async (phase, server, op) => {
    if (pool.comments.length < 40) return;
    const [text] = pool.comments.splice(int(pool.comments.length), 1);
    await timed(phase, server, op, "DELETE", `/api/v1/comments/${(text as Text).id}`);
  }],
  [6, "comment.hot", async (phase, server, op) => {
    if (!pool.hot) return;
    await timed(phase, server, op, "PATCH", `/api/v1/comments/${pool.hot.id}`, { body: body(3) });
  }],
  [6, "ask.create", async (phase, server, op) => {
    const issue = pick(pool.issues);
    const labels = Array.from({ length: 2 + int(3) }, (_, n) => `Option ${n} ${sentence(2)}`);
    const question = `${sentence(5)} ${link()}?`;
    const answer = await timed(phase, server, op, "POST", `/api/v1/issues/${issue}/asks`, {
      question, options: labels.map((label) => (random() < 0.5 ? { label, description: `after ${link()}` } : { label })),
    });
    const id = answer.json?.id ?? answer.json?.ask?.id;
    if (id) pool.asks.push({ id, issue, body: question, labels });
  }],
  [6, "ask.edit", async (phase, server, op) => {
    const ask = pick(pool.asks);
    if (!ask) return;
    const question = `${sentence(6)} ${link()}?`;
    const change: any = random() < 0.5 ? { question } : { options: (ask.labels = Array.from({ length: 2 + int(3) }, (_, n) => `Choice ${n} ${sentence(2)}`)).map((label) => ({ label })) };
    await timed(phase, server, op, "PATCH", `/api/v1/asks/${ask.id}`, change);
  }],
  [6, "ask.answer", async (phase, server, op) => {
    if (pool.asks.length < 10) return;
    const [ask] = pool.asks.splice(int(pool.asks.length), 1) as [(typeof pool.asks)[number]];
    const now = await server.call("GET", `/api/v1/asks/${ask.id}`).catch(() => undefined);
    if (!now) return;
    const at = now.json?.ask?.edited_at ?? now.json?.edited_at ?? null;
    const labels = (now.json?.ask?.options ?? now.json?.options ?? []).map((option: any) => option.label);
    await timed(phase, server, op, "POST", `/api/v1/asks/${ask.id}/answer`, { selected: labels.slice(0, 1), text: `${sentence(4)} ${link()}`, expected_edited_at: at });
  }],
  [6, "message.create", async (phase, server, op) => {
    const issue = pick(pool.issues);
    const words = body();
    const answer = await timed(phase, server, op, "POST", `/api/v1/issues/${issue}/messages`, { body: words });
    const id = answer.json?.id ?? answer.json?.message?.id;
    if (id) pool.messages.push({ id, issue, body: words, by: server.name });
  }],
  [3, "message.edit", async (phase, server, op) => {
    const text = pick(pool.messages.filter(({ by }) => !writesMessages(server) || by === server.name));
    if (text) await timed(phase, server, op, "PATCH", `/api/v1/messages/${text.id}`, { body: (text.body = edited(text.body)) });
  }],
  [1, "message.delete", async (phase, server, op) => {
    if (pool.messages.length < 20) return;
    const at = pool.messages.findIndex(({ by }) => !writesMessages(server) || by === server.name);
    if (at < 0) return;
    const [text] = pool.messages.splice(at, 1);
    await timed(phase, server, op, "DELETE", `/api/v1/messages/${(text as Text).id}`);
  }],
  [2, "direct.create", async (phase, server, op) => {
    const session = crypto.randomUUID();
    const words = body(2);
    const answer = await timed(phase, server, op, "POST", `/api/v1/agents/${session}/messages`, { body: words, delivery: "steer" });
    const id = answer.json?.id ?? answer.json?.message?.id;
    if (id) pool.direct.push({ id, session, body: words, by: server.name });
  }],
  [1, "direct.reply", async (phase, server, op) => {
    const text = pick(pool.direct.filter(({ by }) => !writesMessages(server) || by === server.name));
    if (text) await timed(phase, server, op, "POST", `/api/v1/agents/${text.session}/messages`, { body: body(2), delivery: "steer", in_reply_to: text.id });
  }],
  [2, "moved.edit", async (phase, server, op) => {
    if (writesMessages(server)) return;
    const text = pick(pool.messages);
    if (text) await timed(phase, server, op, "PATCH", `/api/v1/comments/${text.id}`, { body: (text.body = edited(text.body)) });
  }],
  [3, "doc.create", async (phase, server, op) => {
    const issue = pick(pool.issues);
    const project = random() < 0.4;
    const name = `doc-${crypto.randomUUID().slice(0, 8)}.md`;
    const held = random() < 0.4 ? `\n\n:::ask{#a${int(1e6)} urgency="med" multiple="false"}\nWhich of ${link()} comes first?\n\n- One\n- Two\n:::\n` : "";
    const path = project ? `/api/v1/projects/${issue.split("-")[0]}/artifacts` : `/api/v1/issues/${issue}/artifacts`;
    const answer = await timed(phase, server, op, "POST", path, { name, content: `# ${sentence(3)}\n\n${body(6)}${held}\n` });
    const artifact = answer.json?.artifact;
    if (artifact?.id) pool.docs.push({ id: artifact.id, project, address: `${project ? issue.split("-")[0] : issue}/artifact/${artifact.slug}` });
  }],
  [8, "doc.edit", async (phase, server, op) => {
    const doc = pick(pool.docs);
    if (!doc) return;
    await timed(phase, server, op, "POST", `/api/v1/artifacts/${doc.id}/edits`, { ops: [{ op: "insert", after: "end", markdown: paragraph() }] });
  }],
  [6, "doc.line", async (phase, server, op) => {
    const doc = pick(pool.docs);
    if (!doc) return;
    const line = `Line ${crypto.randomUUID().slice(0, 8)} names ${link()} and ${link()}.`;
    const answer = await timed(phase, server, op, "POST", `/api/v1/artifacts/${doc.id}/edits`, { ops: [{ op: "insert", after: "end", markdown: line }] });
    if (answer.status < 300) (doc.lines ??= []).push(line);
  }],
  [5, "doc.line.change", async (phase, server, op) => {
    const doc = pick(pool.docs.filter(({ lines }) => lines?.length));
    const line = doc?.lines?.splice(int(doc.lines.length), 1)[0];
    if (!doc || !line) return;
    const gone = random() < 0.5;
    const next = `Line ${crypto.randomUUID().slice(0, 8)} now names ${link()}.`;
    const answer = await timed(phase, server, gone ? "doc.line.delete" : op, "POST", `/api/v1/artifacts/${doc.id}/edits`, { ops: [gone ? { op: "delete", find: line } : { op: "replace", find: line, with: next }] });
    if (!gone && answer.status < 300) doc.lines?.push(next);
  }],
  [2, "doc.delete", async (phase, server, op) => {
    const issue = pick(pool.issues);
    const answer = await server.call("POST", `/api/v1/issues/${issue}/artifacts`, { name: `gone-${crypto.randomUUID().slice(0, 8)}.md`, content: "" }).catch(() => undefined);
    if (!answer?.json?.artifact?.id) return;
    madeOn.set(String(answer.json.artifact.id), issue);
    await timed(phase, server, op, "DELETE", `/api/v1/artifacts/${answer.json.artifact.id}`);
  }],
  [3, "ask.close", async (phase, server, op) => {
    if (pool.asks.length < 10) return;
    const [ask] = pool.asks.splice(int(pool.asks.length), 1) as [(typeof pool.asks)[number]];
    await timed(phase, server, op, "POST", `/api/v1/asks/${ask.id}/resolve`, { kind: "resolved", reason: `${sentence(3)} ${link()}` });
  }],
  [5, "doc.comment", async (phase, server, op) => {
    const doc = pick(pool.docs.filter(({ project }) => project));
    if (!doc) return;
    const words = body(2);
    const answer = await timed(phase, server, op, "POST", `/api/v1/artifacts/${doc.id}/comments`, { body: words });
    if (answer.json?.id) pool.docComments.push({ id: answer.json.id, doc: doc.id, body: words });
  }],
  [4, "doc.comment.edit", async (phase, server, op) => {
    const text = pick(pool.docComments);
    if (text) await timed(phase, server, op, "PATCH", `/api/v1/comments/${text.id}`, { body: (text.body = edited(text.body)) });
  }],
  [2, "issue.create", async (phase, server, op) => {
    const answer = await timed(phase, server, op, "POST", "/api/v2/issues", { project: pick(pool.issues).split("-")[0], title: sentence(4), spec: `# ${sentence(2)}\n\n${body(5)}\n`, force: true });
    if (answer.json?.key) pool.issues.push(answer.json.key);
  }],
];
const total = ops.reduce((sum, [weight]) => sum + weight, 0);
async function one(phase: string, server: Server) {
  let at = random() * total;
  for (const [weight, name, run] of ops) {
    at -= weight;
    if (at < 0) return await run(phase, server, name);
  }
}
export async function burst(phase: string, servers: Server[], count: number, workers: number) {
  let left = count;
  await Promise.all(Array.from({ length: workers }, async () => {
    while (left-- > 0) await one(phase, pick(servers.filter((server) => server.up)));
  }));
}
export async function load(phase: () => string, servers: () => Server[], workers: number, done: () => boolean) {
  await Promise.all(Array.from({ length: workers }, async () => {
    while (!done()) {
      const up = servers().filter((server) => server.up);
      if (up.length === 0) {
        await Bun.sleep(50);
        continue;
      }
      await one(phase(), pick(up));
    }
  }));
}
export function summary(phases: string[]) {
  for (const phase of phases) {
    const of = samples.filter((sample) => sample.phase === phase);
    if (of.length === 0) continue;
    const times = of.map((sample) => sample.ms).sort((a, b) => a - b);
    const q = (at: number) => Math.round(times[Math.min(times.length - 1, Math.floor(at * times.length))] as number);
    say(`phase ${phase}: ${of.length} writes, p50 ${q(0.5)} ms, p99 ${q(0.99)} ms, longest ${q(1)} ms`);
    const slowest = [...of].sort((a, b) => b.ms - a.ms).slice(0, 5);
    for (const sample of slowest) say(`   slow ${sample.op} on ${sample.build} at ${new Date(sample.at).toISOString().slice(11, 23)}: ${Math.round(sample.ms)} ms, ${sample.status} ${sample.code}`);
    const refused = new Map<string, number>();
    for (const sample of of) if (sample.status >= 300 || sample.status === 0) refused.set(`${sample.op} ${sample.build} ${sample.status} ${sample.code}`, (refused.get(`${sample.op} ${sample.build} ${sample.status} ${sample.code}`) ?? 0) + 1);
    for (const [what, n] of refused) say(`   refused ${n}x ${what}`);
  }
}

export const waits: { ms: number; at: number; waiting: string; holder: string }[] = [];
export function watchLocks(from: typeof sql = sql, into: typeof waits = waits) {
  let stop = false;
  const open = new Map<number, { since: number; waiting: string; holder: string }>();
  const running = (async () => {
    while (!stop) {
      const now = Date.now();
      const rows = (await from`select w.pid, left(w.query, 120) as waiting, h.application_name || ': ' || left(h.query, 160) as holder
        from pg_stat_activity w cross join lateral unnest(pg_blocking_pids(w.pid)) as b (pid) join pg_stat_activity h on h.pid = b.pid
        where w.wait_event_type = 'Lock' and w.datname = current_database()`.catch(() => [])) as any[];
      const seen = new Set<number>();
      for (const row of rows) {
        seen.add(row.pid);
        const held = open.get(row.pid);
        if (held) held.holder = held.holder.includes(row.holder) ? held.holder : `${held.holder} | ${row.holder}`;
        else open.set(row.pid, { since: now, waiting: row.waiting, holder: row.holder });
      }
      for (const [pid, held] of open) if (!seen.has(pid)) {
        into.push({ ms: now - held.since, at: held.since, waiting: held.waiting, holder: held.holder });
        open.delete(pid);
      }
      await Bun.sleep(25);
    }
  })();
  return async () => {
    stop = true;
    await running;
  };
}

// A refusal that Dispatch gives by its own rules when two writers of this load meet.
const usual = new Set(["ask.resolve ASK_ANSWERED", "ask.answer ASK_EDITED", "ask.answer ASK_ANSWERED", "ask.close ASK_ANSWERED", "ask.edit ASK_ANSWERED", "ask.edit ASK_NOT_OPEN", "doc.line.delete TARGET_NOT_FOUND", "doc.line.change TARGET_NOT_FOUND", "doc.delete ARTIFACT_NOT_UNTOUCHED"]);
export function refusals(of: Sample[]) {
  const counts: { unusual: Record<string, number>; usual: Record<string, number> } = { unusual: {}, usual: {} };
  for (const { op, build, status, code } of of) {
    if (status < 400 || status >= 500) continue;
    const into = usual.has(`${op} ${code}`) ? counts.usual : counts.unusual;
    const name = `${op} ${build} ${status} ${code.slice(0, 120)}`;
    into[name] = (into[name] ?? 0) + 1;
  }
  return counts;
}

// Who holds the lock of an issue, and for how long: a row for each transaction that held or asked for it.
export type Hold = { issue: string; pid: number; app: string; asked: number; from: number; to: number; seen: Map<string, number>; xid: string };
export const holds: Hold[] = [];
export const fills: { at: number; id: string; size: number; owner: string }[] = [];
export async function watchHolds(issues: string[], from: typeof sql = sql) {
  const keys = new Map<number, string>();
  for (const issue of issues) keys.set(Number((await from`select (hashtext(${`issue:${issue}`})::bigint & 4294967295) as k`)[0].k), issue);
  const list = [...keys.keys()].join(",");
  let stop = false;
  const open = new Map<string, Hold>();
  const running = (async () => {
    while (!stop) {
      const now = Date.now();
      const rows = (await from.unsafe(`select l.pid, l.objid::bigint as k, bool_or(l.granted) as granted, a.application_name as app, a.xact_start::text as since, coalesce(max(a.backend_xid::text), '') as xid, left(regexp_replace(a.query, '\\s+', ' ', 'g'), 110) as q
        from pg_locks l join pg_stat_activity a on a.pid = l.pid where l.locktype = 'advisory' and l.objsubid = 2 and l.mode = 'ExclusiveLock' and l.objid::bigint in (${list}) group by 1, 2, 4, 5, 7`).catch(() => [])) as any[];
      const fill = ((await from`select place->'fill' as fill from table_copies where copy = 'text_links'`.catch(() => [])) as any[])[0]?.fill;
      if (fill && (fills.at(-1)?.id !== (fill.id ?? "") || fills.at(-1)?.size !== (fill.size ?? 1))) fills.push({ at: Date.now(), id: fill.id ?? "", size: fill.size ?? 1, owner: fill.owner ?? "" });
      const there = new Set<string>();
      for (const row of rows) {
        const id = `${row.pid} ${row.since} ${row.k}`;
        there.add(id);
        const hold = open.get(id) ?? { issue: keys.get(Number(row.k)) as string, pid: row.pid, app: row.app, asked: now, from: 0, to: 0, seen: new Map(), xid: "" };
        hold.xid ||= row.xid;
        if (row.granted && !hold.from) hold.from = now;
        if (row.granted) hold.seen.set(row.q, (hold.seen.get(row.q) ?? 0) + 1);
        open.set(id, hold);
      }
      for (const [id, hold] of open) if (!there.has(id)) {
        hold.to = now;
        if (hold.from) holds.push(hold);
        open.delete(id);
      }
      await Bun.sleep(12);
    }
  })();
  return async () => {
    stop = true;
    await running;
  };
}
export const holder = ({ seen }: Hold) => {
  const all = [...seen.keys()].join(" ");
  if (/text_links_follow\(text\.kind|text_links_large/.test(all)) return "links job";
  if (/table_cop/.test(all)) return /text_editions|comment_block/.test(all) ? "editions job" : "a job of the copies";
  if (/insert into comment_blocks|insert into comment_block_tex/.test(all)) return "save or index of a large comment";
  return "other save";
};
