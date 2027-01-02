#!/usr/bin/env bun
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { anyExit, run } from "./git.ts";

interface Session {
  session_id: string;
  title?: string;
  host?: string;
}

interface WindowPr {
  number: number;
  head: string;
  draft: boolean;
  in_queue: boolean;
  rank: {
    known: boolean;
    issue: string | null;
    priority: string | null;
    board_rank: number | null;
  };
  conflicts_with_main: boolean | null;
  main_files: string[];
  holders: { number: number; head: string; files: string[] }[] | null;
  unknown: string | null;
}

interface WindowMap {
  generated_at: string;
  worker: { command: string; legion_commit: string; method_version: string };
  repos: Record<string, { main: string; status: string; prs: WindowPr[] }>;
}

interface PrNode {
  number: number;
  url: string;
  title: string;
  headRefOid: string;
  isDraft: boolean;
  isInMergeQueue: boolean;
  reviewDecision: string | null;
  mergeStateStatus: string;
  commits: { nodes: { commit: { message: string } }[] };
}

interface Side {
  number: number;
  head: string;
  rank: WindowPr["rank"] | null;
  state: "queued" | "draft" | "ready" | "not ready";
  review: string | null;
  merge_state: string;
}

interface Pair {
  repo: string;
  first: number;
  held: number;
  files: string[];
  sides: { first: Side; held: Side };
}

const TRAILER = /^Omp-Session:\s*([0-9a-f-]{36})\s*$/gm;
const STALE_MINUTES = 90;

const GRAPHQL_URL = "https://api.github.com/graphql";
const ATTEMPTS = 3;
const RETRY_MS = 15_000;
const REQUEST_TIMEOUT_MS = 120_000;
const TOKEN_MIN_LIFETIME_SECONDS = 1800;
const APP_TOKEN = /^ghs_\S+$/;
const ERROR_TEXT_MAX = 500;
// GitHub's secondary limits allow 60 s of GraphQL CPU time per 60 s for an App installation, and the installation of
// each owner is shared with every session's gh. One page of cybermonklabs/legion took 5.4 s (2027-01-02 13:44Z), so
// pages read back to back used the whole budget: after each page the map pauses as long as the page took.
const PAGE_PAUSE_MIN_MS = 1000;
// With no Retry-After or spent x-ratelimit-reset, GitHub asks for a wait of at least one minute, longer on each repeat.
const LIMIT_BACKOFF_S = 60;
// No rate-limit wait ends later than this after the map's start: the hourly round stops the map at 1800 s
// (kernel_setup.py run_map), and the reads after the last wait need the rest.
const WAIT_DEADLINE_S = 900;
const STARTED_MS = Date.now();

interface PrPage {
  pageInfo: { hasNextPage: boolean; endCursor: string | null };
  nodes: PrNode[];
}

interface PrReply {
  data?: { repository: { pullRequests: PrPage | null } | null } | null;
  errors?: { message: string }[];
}

interface PageVars {
  owner: string;
  name: string;
  after: string | null;
}

interface Answer {
  status: number;
  headers: Headers;
  text: string;
}

// One owner's reads: the time GitHub took for the last one, and the rate-limit waits so far.
interface Reads {
  lastMs: number | null;
  waitedS: number;
  waits: number;
}

function excerpt(text: string): string {
  const trimmed = text.trim();
  return trimmed.length > ERROR_TEXT_MAX ? `${trimmed.slice(0, ERROR_TEXT_MAX)}…` : trimmed;
}

async function appToken(owner: string): Promise<string | null> {
  const helper = Bun.which("gh-app-token");
  if (!helper) {
    console.error(`no gh-app-token on PATH: reading ${owner} through gh`);
    return null;
  }
  const lifetime = `GH_APP_TOKEN_MIN_LIFETIME=${TOKEN_MIN_LIFETIME_SECONDS}`;
  try {
    const { code, stdout, stderr } = await run(
      ["env", lifetime, helper, "agent", "--owner", owner],
      anyExit
    );
    const token = stdout.trim();
    if (code === 0 && APP_TOKEN.test(token)) return token;
    console.error(
      code === 0
        ? `gh-app-token gave no App installation token for ${owner}: reading it through gh`
        : `gh-app-token for ${owner} failed (${code}): ${excerpt(stderr)}; reading it through gh`
    );
  } catch (e) {
    console.error(
      `gh-app-token for ${owner} did not start: ${(e as Error).message}; reading it through gh`
    );
  }
  return null;
}

function parseReply(text: string, repo: string): PrReply {
  try {
    return JSON.parse(text) as PrReply;
  } catch {
    throw new Error(`GitHub GraphQL for ${repo} answered with no JSON: ${excerpt(text)}`);
  }
}

async function post(token: string, body: string): Promise<Answer> {
  try {
    const res = await fetch(GRAPHQL_URL, {
      method: "POST",
      headers: {
        authorization: `bearer ${token}`,
        "content-type": "application/json",
        "user-agent": "legion-overlap-map",
      },
      body,
      signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
    });
    return { status: res.status, headers: res.headers, text: await res.text() };
  } catch (e) {
    return { status: 0, headers: new Headers(), text: e instanceof Error ? e.message : String(e) };
  }
}

// gh api --include prints the status line and headers before the body, for an error answer too.
async function ghPost(vars: PageVars): Promise<Answer> {
  const args = ["gh", "api", "--include", "graphql", "-f", `query=${PR_QUERY}`];
  args.push("-f", `owner=${vars.owner}`, "-f", `name=${vars.name}`);
  if (vars.after) args.push("-f", `after=${vars.after}`);
  const { code, stdout, stderr } = await run(args, anyExit);
  const head = /^HTTP\/\S+ (\d{3})[^\n]*\n/.exec(stdout);
  const end = stdout.search(/\r?\n\r?\n/);
  if (!head || end < 0) {
    return { status: 0, headers: new Headers(), text: `gh exited ${code}: ${stderr}` };
  }
  const headers = new Headers();
  for (const line of stdout.slice(head[0].length, end).split(/\r?\n/)) {
    const colon = line.indexOf(":");
    if (colon > 0) headers.append(line.slice(0, colon).trim(), line.slice(colon + 1).trim());
  }
  return { status: Number(head[1]), headers, text: stdout.slice(end).replace(/^\r?\n\r?\n/, "") };
}

// How long GitHub asks for before the request is sent again, when the answer is a rate limit (docs.github.com, "Rate
// limits and query limits for the GraphQL API", "Exceeding the rate limit"); null for any other answer.
function limitWait(a: Answer, waits: number): { seconds: number; source: string; kind: string } | null {
  const retryAfter = Number(a.headers.get("retry-after") ?? Number.NaN);
  const spent = a.headers.get("x-ratelimit-remaining") === "0";
  const reset = Number(a.headers.get("x-ratelimit-reset") ?? Number.NaN);
  const said = /rate limit/i.test(a.text) || /"type"\s*:\s*"RATE_LIMIT(ED)?"/.test(a.text);
  const limited =
    a.status === 200
      ? said && /"errors"\s*:/.test(a.text)
      : (a.status === 403 || a.status === 429) && (said || spent || Number.isFinite(retryAfter));
  if (!limited) return null;
  const kind = /secondary rate limit/i.test(a.text)
    ? "a secondary rate limit"
    : spent
      ? "the primary rate limit"
      : "a rate limit";
  if (Number.isFinite(retryAfter) && retryAfter >= 0) {
    return { seconds: Math.ceil(retryAfter), source: "Retry-After", kind };
  }
  if (spent && Number.isFinite(reset)) {
    return { seconds: Math.max(1, Math.ceil(reset - Date.now() / 1000) + 1), source: "x-ratelimit-reset", kind };
  }
  return { seconds: LIMIT_BACKOFF_S * 2 ** waits, source: "backoff", kind };
}

// One page: paced after the owner's last read, tried again after a rate limit for as long as GitHub asks (within
// WAIT_DEADLINE_S), and after a 5xx answer or no answer up to ATTEMPTS times. Any other answer but 200 fails at once.
async function readPage(label: string, reads: Reads, send: () => Promise<Answer>): Promise<string> {
  for (let attempt = 1; ; ) {
    if (reads.lastMs !== null) await Bun.sleep(Math.max(PAGE_PAUSE_MIN_MS, reads.lastMs));
    const sentAt = Date.now();
    const a = await send();
    reads.lastMs = Date.now() - sentAt;
    const why = a.status === 0 ? excerpt(a.text) : `HTTP ${a.status}: ${excerpt(a.text)}`;
    const limit = limitWait(a, reads.waits);
    if (limit) {
      if (Date.now() + limit.seconds * 1000 > STARTED_MS + WAIT_DEADLINE_S * 1000) {
        throw new Error(
          `${label} failed: ${why} (after waiting ${reads.waitedS} s for GitHub's rate limits in ` +
            `${reads.waits} wait(s); it asks for ${limit.seconds} s (${limit.source}) more, past ` +
            `${WAIT_DEADLINE_S} s from the map's start, the latest a wait may end so that the map ends within ` +
            `the hourly round's 1800 s)`
        );
      }
      console.error(
        `${label}: HTTP ${a.status}, ${limit.kind}; waiting ${limit.seconds} s (${limit.source}) before trying again`
      );
      await Bun.sleep(limit.seconds * 1000);
      reads.waitedS += limit.seconds;
      reads.waits++;
      reads.lastMs = null;
      continue;
    }
    if (a.status === 200) return a.text;
    if ((a.status === 0 || a.status >= 500) && attempt < ATTEMPTS) {
      attempt++;
      await Bun.sleep(RETRY_MS);
      reads.lastMs = null;
      continue;
    }
    throw new Error(`${label} failed: ${why}`);
  }
}

const PR_QUERY = `
query($owner:String!, $name:String!, $after:String) {
  repository(owner:$owner, name:$name) {
    pullRequests(states:OPEN, first:50, after:$after) {
      pageInfo { hasNextPage endCursor }
      nodes {
        number url title headRefOid isDraft isInMergeQueue reviewDecision mergeStateStatus
        commits(last:5) { nodes { commit { message } } }
      }
    }
  }
}`;

async function openPullRequests(repo: string, token: string | null, reads: Reads): Promise<PrNode[]> {
  const [owner, name] = repo.split("/");
  const out: PrNode[] = [];
  let after: string | null = null;
  for (;;) {
    const vars: PageVars = { owner, name, after };
    const text = token
      ? await readPage(`GitHub GraphQL for ${repo}`, reads, () =>
          post(token, JSON.stringify({ query: PR_QUERY, variables: vars }))
        )
      : await readPage(`gh api graphql for ${repo}`, reads, () => ghPost(vars));
    const reply = parseReply(text, repo);
    if (reply.errors?.length) {
      throw new Error(
        `GitHub GraphQL for ${repo}: ${reply.errors.map((e) => e.message).join("; ")}`
      );
    }
    const page = reply.data?.repository?.pullRequests;
    if (!page || !Array.isArray(page.nodes) || !page.pageInfo) {
      throw new Error(`GitHub GraphQL for ${repo} returned no list of open pull requests`);
    }
    out.push(...page.nodes);
    if (!page.pageInfo.hasNextPage) return out;
    after = page.pageInfo.endCursor;
  }
}

function owner(node: PrNode, known: Map<string, string>): string | null {
  for (const { commit } of [...node.commits.nodes].reverse()) {
    for (const match of commit.message.matchAll(TRAILER)) {
      if (known.has(match[1])) return match[1];
    }
  }
  return null;
}

function holds(p: Pair): boolean {
  return p.sides.first.state === "ready" || p.sides.first.state === "queued";
}

function listFiles(files: string[], max = 4): string {
  const shown = files.slice(0, max).map((f) => `\`${f}\``);
  return files.length > max
    ? `${shown.join(", ")} and ${files.length - max} more`
    : shown.join(", ");
}

async function main() {
  const { values } = parseArgs({
    options: {
      window: { type: "string" },
      sessions: { type: "string" },
      machine: { type: "string" },
      sent: { type: "string" },
      "map-ref": { type: "string" },
      "out-md": { type: "string" },
      "out-json": { type: "string" },
    },
  });
  if (!values.window || !values.sessions || !values.machine) {
    console.error(
      "usage: overlap-map.ts --window FILE --sessions FILE --machine HOST\n" +
        "  [--sent FILE] [--map-ref REF] [--out-md FILE] [--out-json FILE]"
    );
    process.exit(2);
  }
  const readAt = new Date();
  const window: WindowMap = JSON.parse(readFileSync(values.window, "utf8"));
  const ageMinutes = (readAt.getTime() - Date.parse(window.generated_at)) / 60_000;
  const stale = !(ageMinutes <= STALE_MINUTES);

  const names = new Map<string, string>();
  for (const s of JSON.parse(readFileSync(values.sessions, "utf8")) as Session[]) {
    if (s.host !== values.machine) continue;
    const word = s.title?.match(/([A-Z0-9][A-Za-z0-9-]*):/)?.[1] ?? "untitled";
    names.set(s.session_id, `${word} (${s.session_id.slice(0, 8)})`);
  }
  if (names.size === 0) {
    console.error(`no session in ${values.sessions} runs on ${values.machine}`);
    process.exit(1);
  }

  const owners = new Map<string, string>();
  const links = new Map<string, string>();
  const facts = new Map<string, PrNode>();
  const unowned: Record<string, number> = {};
  const repos = Object.keys(window.repos);
  const tokens = new Map<string, string | null>();
  const reposOf = new Map<string, string[]>();
  for (const repo of repos) {
    const owner = repo.split("/")[0];
    if (!tokens.has(owner)) tokens.set(owner, await appToken(owner));
    reposOf.set(owner, [...(reposOf.get(owner) ?? []), repo]);
  }
  // One owner's repositories are read one page at a time, as they share its installation's limits; owners at once.
  const read = await Promise.allSettled(
    [...reposOf].map(async ([owner, ownRepos]) => {
      const reads: Reads = { lastMs: null, waitedS: 0, waits: 0 };
      const lists = new Map<string, PrNode[]>();
      for (const repo of ownRepos) {
        lists.set(repo, await openPullRequests(repo, tokens.get(owner) ?? null, reads));
      }
      return lists;
    })
  );
  const listed = new Map<string, PrNode[]>();
  for (const result of read) {
    if (result.status === "rejected") throw result.reason;
    for (const [repo, nodes] of result.value) listed.set(repo, nodes);
  }
  for (const repo of repos) {
    const nodes = listed.get(repo) as PrNode[];
    if (nodes.length === 0) throw new Error(`GitHub listed no open pull request of ${repo}`);
    unowned[repo] = 0;
    for (const node of nodes) {
      const key = `${repo}#${node.number}`;
      links.set(key, `[${repo.split("/")[1]}#${node.number}](${node.url})`);
      facts.set(key, node);
      const session = owner(node, names);
      if (session) owners.set(key, session);
      else unowned[repo]++;
    }
  }
  const sessionOf = (repo: string, n: number) => owners.get(`${repo}#${n}`);
  const nameOf = (repo: string, n: number) => {
    const s = sessionOf(repo, n);
    return s ? (names.get(s) as string) : "no session on this machine";
  };
  const linkOf = (repo: string, n: number) => links.get(`${repo}#${n}`) ?? `${repo}#${n}`;

  const pairs: Pair[] = [];
  const outside: Pair[] = [];
  const withMain: { repo: string; pr: WindowPr }[] = [];
  const unknown: { repo: string; number: number; why: string }[] = [];
  let mine = 0;
  for (const [repo, r] of Object.entries(window.repos)) {
    if (r.status !== "ok") continue;
    const byNumber = new Map(r.prs.map((p) => [p.number, p]));
    const side = (n: number, head: string): Side => {
      const g = facts.get(`${repo}#${n}`);
      const state = !g
        ? "not ready"
        : g.isInMergeQueue
          ? "queued"
          : g.isDraft
            ? "draft"
            : g.reviewDecision === "APPROVED" &&
                ["CLEAN", "HAS_HOOKS", "UNSTABLE"].includes(g.mergeStateStatus)
              ? "ready"
              : "not ready";
      return {
        number: n,
        head,
        rank: byNumber.get(n)?.rank ?? null,
        state,
        review: g?.reviewDecision ?? null,
        merge_state: g?.mergeStateStatus ?? "unread",
      };
    };
    for (const pr of r.prs) {
      if (!sessionOf(repo, pr.number)) continue;
      mine++;
      if (pr.conflicts_with_main) withMain.push({ repo, pr });
      if (pr.unknown !== null || pr.holders === null) {
        unknown.push({ repo, number: pr.number, why: pr.unknown ?? "no holders read" });
        continue;
      }
      for (const h of pr.holders) {
        const pair: Pair = {
          repo,
          first: h.number,
          held: pr.number,
          files: h.files,
          sides: { first: side(h.number, h.head), held: side(pr.number, pr.head) },
        };
        (sessionOf(repo, h.number) ? pairs : outside).push(pair);
      }
    }
  }

  const messages: {
    session: string;
    items: { pair: string; now: boolean; line: string }[];
  }[] = [];
  if (values.sent && !stale) {
    const sent = new Set(
      existsSync(values.sent)
        ? readFileSync(values.sent, "utf8")
            .split("\n")
            .filter(Boolean)
            .map((l) => JSON.parse(l).pair as string)
        : []
    );
    const bySession = new Map<string, { pair: string; now: boolean; line: string }[]>();
    const short = (repo: string, n: number) => `${repo.split("/")[1]}#${n}`;
    for (const p of pairs) {
      const a = sessionOf(p.repo, p.first) as string;
      const b = sessionOf(p.repo, p.held) as string;
      const key = `${p.repo}#${Math.min(p.first, p.held)}-${Math.max(p.first, p.held)}`;
      if (a === b || sent.has(key)) continue;
      const now = [p.sides.first.state, p.sides.held.state].some(
        (s) => s === "ready" || s === "queued"
      );
      const files = `${p.files.length} file(s): ${listFiles(p.files, 3).replaceAll("`", "")}`;
      for (const [session, mine] of [
        [a, p.first],
        [b, p.held],
      ] as const) {
        const who = (n: number, s: Side) =>
          `${short(p.repo, n)} (${n === mine ? "yours" : nameOf(p.repo, n)}, ${s.state})`;
        const items = bySession.get(session) ?? [];
        items.push({
          pair: key,
          now,
          line: holds(p)
            ? `- ${who(p.first, p.sides.first)} merges first, then ` +
              `${who(p.held, p.sides.held)} merges main: ${files}`
            : `- ${who(p.first, p.sides.first)} is ranked higher but is not ready, so ` +
              `${who(p.held, p.sides.held)} need not wait for it; whichever merges second ` +
              `merges main: ${files}`,
        });
        bySession.set(session, items);
      }
    }
    for (const [session, items] of bySession) messages.push({ session, items });
  }
  const messageHeader =
    `New pull request overlaps, from the hourly overlap map of INFRA-9230. The merge window's ` +
    `conflict worker (run at ${window.generated_at.slice(0, 16)}Z) finds that each pair below ` +
    `conflicts. When the pull request of higher delivery rank is ready or in the merge queue, it ` +
    `merges first and the other merges main after it. When it is not ready, the other need not ` +
    `wait: whichever merges second merges main.`;
  const messageFooter =
    `Each overlap gets one message, and no second one for the same pair. No reply is necessary.` +
    (values["map-ref"] ? ` The whole map: ${values["map-ref"]}.` : "");

  const md: string[] = [];
  md.push(`# Overlap map, ${readAt.toISOString().slice(0, 16).replace("T", " ")}Z`, "");
  md.push(
    `The conflicts and the order are the merge window's: its conflict worker ` +
      `(\`mergewindow/conflicts\` at legion ${window.worker.legion_commit.slice(0, 12)}, ` +
      `method ${window.worker.method_version}), run on every open pull request at ` +
      `${window.generated_at}. Of two conflicting pull requests, the one ranked higher holds the ` +
      `other only while it is ready or in the merge queue: then it merges first, and the other ` +
      `merges main after it. Otherwise the pair is a notice: whichever merges second merges main. ` +
      `The session of a pull request is the \`Omp-Session\` trailer of its newest commits.`,
    ""
  );
  if (stale) {
    md.push(
      `**The window's answers are ${Math.round(ageMinutes)} minutes old, more than ` +
        `${STALE_MINUTES}: this map is stale, and no message went out.**`,
      ""
    );
  }
  for (const [repo, r] of Object.entries(window.repos)) {
    if (r.status !== "ok") md.push(`- ${repo}: ${r.status}. No pair of it is in this map.`);
  }
  md.push(
    `Open pull requests of the sessions on ${values.machine}: ${mine}. ` +
      `Open pull requests of other sessions, or with no trailer: ` +
      `${Object.entries(unowned)
        .map(([r, n]) => `${r} ${n}`)
        .join(", ")}.`,
    ""
  );

  md.push(`## Conflicts between the sessions' pull requests: ${pairs.length}`, "");
  if (pairs.length) {
    md.push(
      "| Ranked higher | Ranked lower | Sessions | Holds | Files of the conflict |",
      "| --- | --- | --- | --- | --- |"
    );
    for (const p of pairs) {
      md.push(
        `| ${linkOf(p.repo, p.first)} (${p.sides.first.state}) | ` +
          `${linkOf(p.repo, p.held)} (${p.sides.held.state}) | ` +
          `${nameOf(p.repo, p.first)}, ${nameOf(p.repo, p.held)} | ` +
          `${holds(p) ? "yes" : "notice"} | ${p.files.length}: ${listFiles(p.files)} |`
      );
    }
    md.push("");
  }
  md.push(`## Pull requests that conflict with main now: ${withMain.length}`, "");
  if (withMain.length) {
    md.push("| Pull request | Session | Files |", "| --- | --- | --- |");
    for (const { repo, pr } of withMain) {
      md.push(
        `| ${linkOf(repo, pr.number)} | ${nameOf(repo, pr.number)} | ` +
          `${pr.main_files.length}: ${listFiles(pr.main_files)} |`
      );
    }
    md.push("");
  }
  const outsideHolds = outside.filter(holds);
  md.push(
    `## Conflicts with a pull request of no session on this machine: ${outside.length}`,
    "",
    `${outsideHolds.length} of them are holds: the other pull request is ranked higher and is ` +
      `ready or queued. The rest are notices, counted per session below.`,
    ""
  );
  if (outsideHolds.length) {
    md.push(
      "| Ranked higher (holds) | Ranked lower | Session | Files |",
      "| --- | --- | --- | --- |"
    );
    for (const p of outsideHolds) {
      md.push(
        `| ${linkOf(p.repo, p.first)} (${p.sides.first.state}) | ` +
          `${linkOf(p.repo, p.held)} (${p.sides.held.state}) | ${nameOf(p.repo, p.held)} | ` +
          `${p.files.length}: ${listFiles(p.files, 3)} |`
      );
    }
    md.push("");
  }
  const noticeCounts = new Map<string, number>();
  for (const p of outside) {
    if (holds(p)) continue;
    const name = nameOf(p.repo, p.held);
    noticeCounts.set(name, (noticeCounts.get(name) ?? 0) + 1);
  }
  if (noticeCounts.size) {
    md.push("| Session | Notices with other sessions' pull requests |", "| --- | ---: |");
    for (const [name, count] of [...noticeCounts].sort((x, y) => y[1] - x[1])) {
      md.push(`| ${name} | ${count} |`);
    }
    md.push("");
  }
  if (unknown.length) {
    md.push(`## Not judged by the worker: ${unknown.length}`, "");
    for (const u of unknown) {
      md.push(`- ${linkOf(u.repo, u.number)} (${nameOf(u.repo, u.number)}): ${u.why}`);
    }
    md.push("");
  }
  md.push(`## The sessions' open pull requests: ${mine}`, "");
  md.push(
    "| Session | Pull requests (issue; q = in the merge queue, d = draft) |",
    "| --- | --- |"
  );
  const rows = new Map<string, string[]>();
  for (const [repo, r] of Object.entries(window.repos)) {
    for (const pr of r.prs) {
      const s = sessionOf(repo, pr.number);
      if (!s) continue;
      const flags = `${pr.in_queue ? "q" : ""}${pr.draft ? "d" : ""}`;
      const cell = `${linkOf(repo, pr.number)} (${pr.rank.issue ?? "no issue"}${flags ? `; ${flags}` : ""})`;
      rows.set(s, [...(rows.get(s) ?? []), cell]);
    }
  }
  for (const [s, cells] of [...rows].sort((x, y) => y[1].length - x[1].length)) {
    md.push(`| ${names.get(s)} | ${cells.join(", ")} |`);
  }
  md.push("");

  const record = {
    read_at: readAt.toISOString(),
    window_generated_at: window.generated_at,
    stale,
    machine: values.machine,
    owners: Object.fromEntries(owners),
    unowned,
    pairs,
    outside,
    unknown,
    message_header: messageHeader,
    message_footer: messageFooter,
    messages,
  };
  if (values["out-json"]) writeFileSync(values["out-json"], `${JSON.stringify(record, null, 2)}\n`);
  if (values["out-md"]) writeFileSync(values["out-md"], `${md.join("\n")}\n`);
  else console.log(md.join("\n"));
  console.error(
    `${mine} pull requests of the machine's sessions, ${pairs.length} conflicts between them, ` +
      `${outside.length} behind other pull requests, ${messages.length} messages${stale ? " (stale)" : ""}`
  );
}

await main();
