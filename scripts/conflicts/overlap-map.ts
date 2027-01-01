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

async function post(token: string, body: string): Promise<{ status: number; text: string }> {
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
    return { status: res.status, text: await res.text() };
  } catch (e) {
    return { status: 0, text: e instanceof Error ? e.message : String(e) };
  }
}

async function fetchPage(token: string, vars: PageVars): Promise<PrReply> {
  const repo = `${vars.owner}/${vars.name}`;
  const body = JSON.stringify({ query: PR_QUERY, variables: vars });
  for (let attempt = 1; ; attempt++) {
    const { status, text } = await post(token, body);
    if (status === 200) return parseReply(text, repo);
    if ((status === 0 || status >= 500) && attempt < ATTEMPTS) {
      await Bun.sleep(RETRY_MS);
      continue;
    }
    const why = status === 0 ? text : `HTTP ${status}: ${excerpt(text)}`;
    throw new Error(`GitHub GraphQL for ${repo} failed: ${why}`);
  }
}

async function ghPage(vars: PageVars): Promise<PrReply> {
  const args = ["gh", "api", "graphql", "-f", `query=${PR_QUERY}`];
  args.push("-f", `owner=${vars.owner}`, "-f", `name=${vars.name}`);
  if (vars.after) args.push("-f", `after=${vars.after}`);
  for (let attempt = 1; ; attempt++) {
    const { code, stdout, stderr } = await run(args, anyExit);
    if (code === 0) return parseReply(stdout, `${vars.owner}/${vars.name}`);
    if (attempt < ATTEMPTS && /HTTP 5\d\d/.test(stderr)) {
      await Bun.sleep(RETRY_MS);
      continue;
    }
    throw new Error(`gh api graphql failed (${code}): ${excerpt(stderr)}`);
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

async function openPullRequests(repo: string, token: string | null): Promise<PrNode[]> {
  const [owner, name] = repo.split("/");
  const read = token ? (vars: PageVars) => fetchPage(token, vars) : ghPage;
  const out: PrNode[] = [];
  let after: string | null = null;
  for (;;) {
    const reply = await read({ owner, name, after });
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
  for (const repo of repos) {
    const owner = repo.split("/")[0];
    if (!tokens.has(owner)) tokens.set(owner, await appToken(owner));
  }
  const listed = await Promise.allSettled(
    repos.map((repo) => openPullRequests(repo, tokens.get(repo.split("/")[0]) ?? null))
  );
  for (const [i, repo] of repos.entries()) {
    const result = listed[i];
    if (result.status === "rejected") throw result.reason;
    const nodes = result.value;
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
