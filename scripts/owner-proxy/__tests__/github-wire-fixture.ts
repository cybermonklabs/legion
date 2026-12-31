import { appendFileSync, readFileSync } from "node:fs";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import inventory from "./github-wire-inventory.json";

const api = "https://api.github.com";
const asset = "https://results.actions.githubusercontent.com";
const traceFile = process.env.OWNER_PROXY_GITHUB_WIRE_TRACE;
const evidenceFile = process.env.OWNER_PROXY_GITHUB_WIRE_MATRIX_EVIDENCE;
const known = new Set<string>(inventory);
const unknown: string[] = [];

const repositoryRoutes: readonly (readonly [RegExp, string])[] = [
  [/^$/, ""],
  [/^\/actions\/artifacts\/\d+\/zip$/, "/actions/artifacts/{id}/zip"],
  [/^\/actions\/jobs\/\d+$/, "/actions/jobs/{id}"],
  [/^\/actions\/runs$/, "/actions/runs"],
  [/^\/actions\/runs\/\d+$/, "/actions/runs/{id}"],
  [/^\/actions\/runs\/\d+\/approvals$/, "/actions/runs/{id}/approvals"],
  [/^\/actions\/runs\/\d+\/artifacts$/, "/actions/runs/{id}/artifacts"],
  [/^\/actions\/runs\/\d+\/attempts\/\d+\/jobs$/, "/actions/runs/{id}/attempts/{attempt}/jobs"],
  [/^\/actions\/runs\/\d+\/pending_deployments$/, "/actions/runs/{id}/pending_deployments"],
  [/^\/branches\/[^/]+$/, "/branches/{branch}"],
  [/^\/commits\/[a-f\d]{40}\/pulls$/, "/commits/{sha}/pulls"],
  [/^\/compare\/[a-f\d]{40}\.\.\.[a-f\d]{40}$/, "/compare/{base}...{head}"],
  [/^\/contents\/\.github\/workflows\/[^/]+\.ya?ml$/, "/contents/.github/workflows/{workflow}"],
  [/^\/contents\/[^/].*\/ARCHITECTURE\.md$/, "/contents/{directory}/ARCHITECTURE.md"],
  [/^\/contents\/ARCHITECTURE\.md$/, "/contents/ARCHITECTURE.md"],
  [/^\/contents\/\.github\/CODEOWNERS$/, "/contents/.github/CODEOWNERS"],
  [/^\/contents\/CODEOWNERS$/, "/contents/CODEOWNERS"],
  [/^\/contents\/docs\/CODEOWNERS$/, "/contents/docs/CODEOWNERS"],
  [/^\/deployments$/, "/deployments"],
  [/^\/deployments\/\d+\/statuses$/, "/deployments/{id}/statuses"],
  [/^\/git\/commits\/[a-f\d]{40}$/, "/git/commits/{sha}"],
  [/^\/issues\/\d+\/comments$/, "/issues/{number}/comments"],
  [/^\/issues\/\d+\/events$/, "/issues/{number}/events"],
  [/^\/pulls$/, "/pulls"],
  [/^\/pulls\/\d+$/, "/pulls/{number}"],
  [/^\/pulls\/\d+\/comments$/, "/pulls/{number}/comments"],
  [/^\/pulls\/\d+\/reviews$/, "/pulls/{number}/reviews"],
];

function endpoint(url: URL) {
  if (url.protocol === "https:" && !url.username && !url.password && !url.hash) {
    const { pathname } = url;
    if (url.origin === asset && pathname === "/artifact.zip") return `${asset}/artifact.zip`;
    if (
      /^https:\/\/[a-z\d]+\.blob\.core\.windows\.net$/.test(url.origin) &&
      /^\/[a-z\d-]+\/artifact\.zip$/.test(pathname)
    ) {
      return "https://{account}.blob.core.windows.net/{container}/artifact.zip";
    }
    if (url.origin === api) {
      if (pathname === "/user" || pathname === "/search/issues") return pathname;
      if (/^\/orgs\/[\w.-]+\/repos$/.test(pathname)) return "/orgs/{org}/repos";
      const suffix = /^\/repos\/[\w.-]+\/[\w.-]+(\/.*)?$/.exec(pathname)?.[1];
      if (suffix !== undefined || /^\/repos\/[\w.-]+\/[\w.-]+$/.test(pathname)) {
        const route = repositoryRoutes.find(([pattern]) => pattern.test(suffix ?? ""));
        if (route) return `/repos/{org}/{repo}${route[1]}`;
      }
    }
  }
  throw new Error(`Unknown GitHub wire URL ${url.pathname}${url.search} (${url.origin})`);
}

function queryValue(name: string, value: string) {
  if (name === "q") {
    return value
      .replace(/(^|\s)(-?repo:)[\w.-]+\/[\w.-]+(?=\s|$)/g, "$1$2{org}/{repo}")
      .replace(/(^|\s)(org:)[\w.-]+(?=\s|$)/g, "$1$2{org}")
      .replace(/(^|\s)(team-review-requested:)[\w.-]+\/[\w.-]+(?=\s|$)/g, "$1$2{org}/{team}")
      .replace(/(^|\s)(review-requested:)[\w.-]+(?=\s|$)/g, "$1$2{login}");
  }
  if (name === "page" && /^(?:[2-9]|[1-9]\d+)$/.test(value)) return "{page}";
  if ((name === "sha" || name === "ref") && /^[a-f\d]{40}$/.test(value)) return "{sha}";
  if (name === "created" && /^>=\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z$/.test(value))
    return ">={timestamp}";
  if (name === "environment" && /^[\w.-]+$/.test(value)) return "{environment}";
  if (name === "sig" && value) return "{signature}";
  return value;
}

export function canonicalGitHubWireRoute(input: string) {
  const url = new URL(input, api);
  const route = endpoint(url);
  url.searchParams.sort();
  const query = new URLSearchParams(
    [...url.searchParams].map(([name, value]) => [name, queryValue(name, value)])
  ).toString();
  return query ? `${route}?${query}` : route;
}

export type GitHubWireFault = "503" | "malformed" | "cutoff";
type Observation = { url: string; fault?: GitHubWireFault };
const recorded = new Set<string>();

function record(entry: Observation) {
  if (!traceFile) return;
  const line = JSON.stringify(entry);
  if (recorded.has(line)) return;
  appendFileSync(traceFile, `${line}\n`);
  recorded.add(line);
}

export function recordGitHubWireRequest(input: string) {
  try {
    const route = canonicalGitHubWireRoute(input);
    if (!known.has(route)) throw new Error(`Unknown GitHub wire query ${input} (${route})`);
  } catch (error) {
    unknown.push(String(error));
    throw error;
  }
  record({ url: input });
}

export function assertGitHubWireRequests() {
  const rejected = unknown.splice(0);
  if (rejected.length) throw new Error(rejected.join("\n"));
}

export function recordGitHubFault(url: string, fault: GitHubWireFault) {
  record({ url, fault });
}

export function emitGitHubWireEvidence(observation: Record<string, unknown>) {
  const line = JSON.stringify(observation);
  if (evidenceFile) appendFileSync(evidenceFile, `${line}\n`);
  else console.log(line);
}

async function recordedRequest(url: string, response: () => Promise<Response>) {
  recordGitHubWireRequest(url);
  const result = await response();
  if (result.status === 503) recordGitHubFault(url, "503");
  return result;
}

export function recordGitHubRead(read: GitHubRead): GitHubRead {
  return (...args) => recordedRequest(args[2], () => read(...args));
}

export function recordGitHubFetch(send: typeof fetch): typeof fetch {
  return Object.assign(
    (...args: Parameters<typeof fetch>) => {
      const [input] = args;
      return recordedRequest(input instanceof Request ? input.url : String(input), () =>
        send(...args)
      );
    },
    { preconnect: send.preconnect }
  );
}

// The canonical query retains the initial page and the presence of a subsequent page.
// Fixture IDs and the actual subsequent page number do not distinguish API shapes.
const requiredFaults: readonly GitHubWireFault[] = ["503", "malformed", "cutoff"];

type GitHubWireTable = Record<
  string,
  {
    routes: string[];
    faults: GitHubWireFault[];
    faultUrls: Partial<Record<GitHubWireFault, string[]>>;
  }
>;

export function summarizeGitHubWire(observations: Observation[]): GitHubWireTable {
  const observed = observations.filter(({ fault }) => fault === undefined);
  if (!observed.length) throw new Error("The wire trace contains no GitHub requests");
  const urls = new Set(observed.map(({ url }) => url));
  const shapes = new Map<string, Map<GitHubWireFault, Set<string>>>();
  for (const url of urls) {
    const key = canonicalGitHubWireRoute(url);
    if (!shapes.has(key)) shapes.set(key, new Map());
  }
  for (const { url, fault } of observations) {
    if (!fault) continue;
    if (!urls.has(url)) throw new Error(`GitHub fault ${fault} has no matching emitted URL ${url}`);
    const faults = shapes.get(canonicalGitHubWireRoute(url));
    if (!faults) throw new Error(`GitHub fault ${fault} has no normalized route for ${url}`);
    const emitted = faults.get(fault) ?? new Set<string>();
    emitted.add(url);
    faults.set(fault, emitted);
  }
  return Object.fromEntries(
    [...shapes]
      .sort(([left], [right]) => left.localeCompare(right))
      .map(([key, faults]) => [
        key,
        {
          routes: [key],
          faults: [...faults.keys()].sort(),
          faultUrls: Object.fromEntries(
            [...faults].map(([fault, emitted]) => [fault, [...emitted].sort()])
          ),
        },
      ])
  );
}

export function verifyGitHubFaultCoverage(table: GitHubWireTable, expected = Object.keys(table)) {
  const missing = expected.flatMap((key) => {
    const row = table[key];
    if (!row) return [`Missing emitted GitHub wire query ${key}`];
    return requiredFaults
      .filter((fault) => !row.faults.includes(fault))
      .map((fault) => `${key} is missing ${fault}`);
  });
  if (missing.length)
    throw new Error(`GitHub wire fault coverage is incomplete:\n${missing.join("\n")}`);
}

if (import.meta.main) {
  const [mode, path] = Bun.argv.slice(2);
  if (!path || !["report", "snapshot", "verify"].includes(mode ?? "")) {
    throw new Error("Usage: bun github-wire-fixture.ts report|snapshot|verify TRACE.jsonl");
  }
  const observations: Observation[] = readFileSync(path, "utf8")
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
  const table = summarizeGitHubWire(observations);
  const routes = [...new Set(Object.values(table).flatMap((row) => row.routes))].sort();
  if (mode === "verify") {
    const added = routes.filter((route) => !known.has(route));
    if (added.length)
      throw new Error(`Unexpected emitted GitHub wire queries:\n${added.join("\n")}`);
    verifyGitHubFaultCoverage(table, [...known].sort());
  }
  console.log(JSON.stringify(mode === "snapshot" ? routes : table, null, 2));
}
