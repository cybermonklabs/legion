import { appendFileSync, readFileSync } from "node:fs";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import inventory from "./github-wire-inventory.json";
import type { GithubWireReceipt, GithubWireTrace } from "./github-wire-wake-driver.ts";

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

function queryValue(route: string, name: string, value: string) {
  if (name === "q") {
    return value
      .replace(/(^|\s)(-?repo:)[\w.-]+\/[\w.-]+(?=\s|$)/g, "$1$2{org}/{repo}")
      .replace(/(^|\s)(org:)[\w.-]+(?=\s|$)/g, "$1$2{org}")
      .replace(/(^|\s)(team-review-requested:)[\w.-]+\/[\w.-]+(?=\s|$)/g, "$1$2{org}/{team}")
      .replace(/(^|\s)(review-requested:)[\w.-]+(?=\s|$)/g, "$1$2{login}")
      .replace(
        /(org:\{org\})( -repo:\{org\}\/\{repo\}){1,5}(?= (?:team-)?review-requested:)/g,
        "$1 -repo:{org}/{repo}"
      );
  }
  if (name === "page" && /^(?:[2-9]|[1-9]\d+)$/.test(value)) return "{page}";
  if ((name === "sha" || name === "ref") && /^[a-f\d]{40}$/.test(value)) return "{sha}";
  if (name === "created" && /^>=\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z$/.test(value))
    return ">={timestamp}";
  if (name === "environment" && /^[\w.-]+$/.test(value)) return "{environment}";
  if (
    route.endsWith("/actions/runs/{id}/artifacts") &&
    name === "name" &&
    value &&
    value !== "preview" &&
    value !== "release-diff"
  )
    return "{artifact}";
  if (name === "sig" && value) return "{signature}";
  return value;
}

export function canonicalGitHubWireRoute(input: string) {
  const url = new URL(input, api);
  const route = endpoint(url);
  url.searchParams.sort();
  const query = new URLSearchParams(
    [...url.searchParams].map(([name, value]) => [name, queryValue(route, name, value)])
  ).toString();
  return query ? `${route}?${query}` : route;
}

export function githubFailureRead(input: string) {
  const url = new URL(input, api);
  return url.origin === api ? url.pathname + url.search : url.origin + url.pathname;
}

export function namesGitHubFailureRead(message: string, input: string) {
  const read = githubFailureRead(input).replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const prefix = new URL(input, api).origin === api ? "(?:https://api\\.github\\.com)?" : "";
  return new RegExp(`(?:^|[\\s"'(])${prefix}${read}(?=$|\\s|[:.] |["')](?:\\s|$))`).test(message);
}

export function githubSourceEpisodeKey(kind: string, input: string, item?: string) {
  const target = new URL(githubFailureRead(input), api);
  target.searchParams.sort();
  const path = `${target.origin === api ? "" : target.origin}${target.pathname}${target.search}`;
  const scope = item ? [kind, path, item] : [kind, path];
  return `github-source-read:${JSON.stringify(JSON.stringify(scope))}:`;
}

export function confirmedGitHubWireFailure(
  receipts: readonly GithubWireReceipt[],
  target: Pick<GithubWireTrace, "run" | "command" | "url" | "fault">,
  rows: readonly ProxyEntry[],
  { kind, item }: { kind: string; item?: string }
) {
  const sourceKey = githubSourceEpisodeKey(kind, target.url, item);
  const url = new URL(target.url, api);
  const signedQuery = url.origin === api ? "" : url.search.slice(1);
  for (const receipt of receipts) {
    if (
      receipt.run !== target.run ||
      receipt.command !== target.command ||
      receipt.status !== "created" ||
      (signedQuery && receipt.body.includes(signedQuery))
    ) {
      continue;
    }
    const confirmation = rows.find(
      (row) =>
        row.type === "report" &&
        row.owner_receipt === receipt.id &&
        row.delivery_key === receipt.key &&
        row.owner_delivered === true
    );
    if (!confirmation) continue;
    const members = confirmation.report_batch_members;
    const candidates = Array.isArray(members)
      ? rows.filter(
          (row) =>
            members.includes(row.id) ||
            (typeof row.report_occurrence === "string" && members.includes(row.report_occurrence))
        )
      : [confirmation];
    for (const member of candidates) {
      const episodeKey = member.state === "observed" ? member.failure_key : member.attempted_key;
      if (
        member.type !== "report" ||
        member.failure_type !== "source_unreadable" ||
        member.failure_kind !== kind ||
        member.failure_item !== item ||
        typeof member.failure_at !== "string" ||
        typeof episodeKey !== "string"
      ) {
        continue;
      }
      const message = member.id === confirmation.id ? receipt.body : member.message;
      if (
        typeof message !== "string" ||
        !message ||
        !receipt.body.includes(message) ||
        !namesGitHubFailureRead(message, target.url) ||
        (target.command === "wake" && !episodeKey.startsWith(sourceKey)) ||
        (target.fault === "503" && !/\bHTTP 503\b/i.test(message)) ||
        (target.fault === "cutoff" && !/\b(?:deadline|budget)\b/i.test(message))
      ) {
        continue;
      }
      return {
        id: receipt.id,
        key: receipt.key,
        run: receipt.run,
        command: receipt.command,
        confirmation: confirmation.id,
        failureRow: member.id,
        episodeKey,
        failureItem: member.failure_item,
        read: githubFailureRead(target.url),
      };
    }
  }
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

export function withGitHubFixtureDate(response: Response): Response {
  if (response.ok && !response.headers.has("date")) {
    response.headers.set("date", "Thu, 31 Dec 2026 12:00:00 GMT");
  }
  return response;
}

export function recordGitHubRead(read: GitHubRead): GitHubRead {
  return (...args) =>
    recordedRequest(args[2], async () => withGitHubFixtureDate(await read(...args)));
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
    const missingFaults = requiredFaults.filter((fault) => !row.faults.includes(fault));
    if (missingFaults.length) return missingFaults.map((fault) => `${key} is missing ${fault}`);
    const sameUrl = row.faultUrls["503"]?.some((url) =>
      requiredFaults.every((fault) => row.faultUrls[fault]?.includes(url))
    );
    return sameUrl ? [] : [`${key} has no exact URL with all three faults`];
  });
  if (missing.length)
    throw new Error(`GitHub wire fault coverage is incomplete:\n${missing.join("\n")}`);
}

export function githubWirePaths(shape: string): readonly ("periodic" | "named" | "transport")[] {
  if (shape.startsWith("/repos/{org}/{repo}/pulls?")) return ["transport"];
  if (
    shape === "/user" ||
    shape.endsWith("/pulls/{number}") ||
    shape.includes("/issues/{number}/") ||
    shape.includes("/pulls/{number}/") ||
    shape.endsWith("per_page=1") ||
    shape.includes("/git/commits/") ||
    shape.includes("/CODEOWNERS?") ||
    shape.includes("/ARCHITECTURE.md?")
  ) {
    return ["periodic", "named"];
  }
  return ["periodic"];
}

interface WireEvidenceRequest {
  url: string;
  run: number;
  command: "wake" | "judge";
  method: string;
  status?: number;
  outcome: string;
  fault?: GitHubWireFault;
}

interface WireEvidenceRow {
  shape?: string;
  path?: string;
  stage?: string;
  fault?: GitHubWireFault;
  outcome?: string;
  item?: string;
  sibling?: string;
  failureScope?: string;
  url?: string;
  beganPending?: boolean;
  abortedInFlight?: boolean;
  recoveredUrls?: string[];
  faultRequest?: WireEvidenceRequest;
  originWake?: { run: number; path: string; work?: { item: string } };
  first?: { run: number };
  receipt?: {
    id: string;
    key: string;
    confirmation: string;
    failureRow: string;
    episodeKey: string;
    failureItem?: string;
    read: string;
    run: number;
    command: string;
  };
  next?: { run: number; item?: { item: string }; recoveredRead?: WireEvidenceRequest };
  unaffectedWork?: { item: string; arrived: string | null };
  siblingSealed?: boolean;
  siblingVerdict?: { item: string; type: string; verdict: string; action: string };
  resumedVerdict?: { item: string; type: string; verdict: string; action: string };
}

function verifyWireEvidenceRow(row: WireEvidenceRow, table: GitHubWireTable): string | undefined {
  const { fault, shape, path } = row;
  if (!fault || !shape) return;
  const seen = table[shape]?.faultUrls[fault];
  if (path === "transport") {
    if (
      row.url &&
      seen?.includes(row.url) &&
      row.recoveredUrls?.includes(row.url) &&
      (fault !== "cutoff" || row.abortedInFlight)
    ) {
      return row.url;
    }
    return;
  }
  if (row.stage !== "packet" && row.stage !== "discovery") return;
  const target = row.faultRequest;
  const receipt = row.receipt;
  const continuation = row.next;
  const next = continuation?.recoveredRead;
  const packed = row.stage === "packet";
  if (
    !target ||
    target.fault !== fault ||
    target.method !== "GET" ||
    target.command !== (packed ? "judge" : "wake") ||
    target.run !== row.first?.run ||
    !seen?.includes(target.url) ||
    (fault === "cutoff"
      ? target.outcome !== "cancelled" || row.beganPending !== true
      : target.outcome !== "responded" || target.status !== (fault === "503" ? 503 : 200)) ||
    !receipt?.id ||
    !receipt.key ||
    !receipt.confirmation ||
    !receipt.failureRow ||
    !receipt.episodeKey ||
    receipt.run !== target.run ||
    receipt.command !== target.command ||
    receipt.read !== githubFailureRead(target.url) ||
    !row.item ||
    receipt.failureItem !== (row.failureScope === "request" ? undefined : row.item) ||
    !continuation?.item ||
    row.item !== continuation.item.item ||
    row.originWake?.path !== path ||
    !next ||
    next.url !== target.url ||
    next.method !== "GET" ||
    next.outcome !== "responded" ||
    next.fault !== undefined ||
    (next.status !== 200 && next.status !== 302) ||
    next.command !== target.command ||
    (packed ? next.run <= continuation.run : next.run !== continuation.run) ||
    next.run <= target.run ||
    !row.sibling ||
    row.sibling === row.item
  ) {
    return;
  }
  if (packed) {
    if (
      !row.originWake ||
      row.originWake.run >= target.run ||
      row.originWake.work?.item !== row.item ||
      row.siblingVerdict?.item !== row.sibling ||
      row.siblingVerdict.type !== "verdict" ||
      row.siblingVerdict.verdict !== "act" ||
      row.siblingVerdict.action !== "approve" ||
      (target.url !== `${api}/user` && row.siblingSealed !== true) ||
      row.resumedVerdict?.item !== row.item ||
      row.resumedVerdict.type !== "verdict" ||
      row.resumedVerdict.verdict !== "act"
    ) {
      return;
    }
  } else if (
    row.originWake?.run !== target.run ||
    row.unaffectedWork?.item !== row.sibling ||
    !row.unaffectedWork.arrived
  ) {
    return;
  }
  return target.url;
}

export function verifyGitHubMatrixEvidence(
  rows: readonly WireEvidenceRow[],
  table: GitHubWireTable,
  expected: readonly string[] = inventory
) {
  const problems: string[] = [];
  for (const { outcome, shape, path } of rows) {
    if (
      outcome === "observed" &&
      (!shape ||
        !expected.includes(shape) ||
        !githubWirePaths(shape).some((allowed) => allowed === path))
    ) {
      problems.push(`Unexpected observed GitHub wire cell ${path} ${shape}`);
    }
  }
  for (const shape of expected) {
    for (const path of githubWirePaths(shape)) {
      const urls = new Set<string>();
      for (const fault of requiredFaults) {
        const matching = rows.filter(
          (row) => row.shape === shape && row.path === path && row.fault === fault
        );
        const url =
          matching.length === 1 && matching[0].outcome === "observed"
            ? verifyWireEvidenceRow(matching[0], table)
            : undefined;
        if (url) urls.add(url);
        else problems.push(`${path} ${fault} ${shape} has no unique complete observation`);
      }
      if (urls.size > 1) problems.push(`${path} ${shape} used different URLs across faults`);
    }
  }
  if (problems.length) throw new Error(`Incomplete GitHub wire matrix:\n${problems.join("\n")}`);
}

export function readGitHubWireJsonLines<T>(path: string): T[] {
  return readFileSync(path, "utf8")
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
}

export function verifyGitHubWireFiles(trace: string, evidence: string) {
  const table = summarizeGitHubWire(readGitHubWireJsonLines<Observation>(trace));
  verifyGitHubWireInventory(table);
  const rows = readGitHubWireJsonLines<WireEvidenceRow>(evidence);
  verifyGitHubMatrixEvidence(rows, table);
  for (const control of ["named-routing", "definitive-no-replay"]) {
    if (rows.filter(({ outcome }) => outcome === control).length !== 1)
      throw new Error(`Missing unique GitHub wire matrix control ${control}`);
  }
}

function verifyGitHubWireInventory(table: GitHubWireTable) {
  const added = Object.keys(table).filter((route) => !known.has(route));
  if (added.length) throw new Error(`Unexpected emitted GitHub wire queries:\n${added.join("\n")}`);
  verifyGitHubFaultCoverage(table, [...known].sort());
}

if (import.meta.main) {
  const [mode, path] = Bun.argv.slice(2);
  if (!path || !["report", "snapshot", "verify"].includes(mode ?? "")) {
    throw new Error("Usage: bun github-wire-fixture.ts report|snapshot|verify TRACE.jsonl");
  }
  const table = summarizeGitHubWire(readGitHubWireJsonLines<Observation>(path));
  if (mode === "verify") verifyGitHubWireInventory(table);
  const routes = [...new Set(Object.values(table).flatMap((row) => row.routes))].sort();
  console.log(JSON.stringify(mode === "snapshot" ? routes : table, null, 2));
}
