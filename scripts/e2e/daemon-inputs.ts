import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";

export type RecordLine = {
  at: string;
  side: string;
  client: string;
  method: string;
  host: string;
  path: string;
  // query is the request's raw query string, which a record the recorder wrote before this release
  // leaves out: an event feed read with no query reads as a feed asked without omit_diffs.
  query?: string;
  status: number;
};

// omitDiffsFeeds are the event feeds whose answer holds a document's markdown unless the caller
// asks with omit_diffs=true. A read of one of them without that word reads a document.
export const omitDiffsFeeds: readonly string[] = ["/api/v1/events/log", "/api/v1/issues/{key}/events"];

export function omitsDiffs(line: RecordLine): boolean {
  return new URLSearchParams(line.query ?? "").get("omit_diffs") === "true";
}


export const documentReadRoutes: readonly string[] = [
  "/api/v1/agents/{session_id}/artifacts",
  "/api/v1/agents/{session_id}/artifacts/{slug}",
  "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
  "/api/v1/artifacts/_test/rooms",
  "/api/v1/artifacts/_test/schema-rechecks",
  "/api/v1/artifacts/{id}",
  "/api/v1/artifacts/{id}/_test/ask-attributes",
  "/api/v1/artifacts/{id}/_test/hold-verdicts",
  "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
  "/api/v1/artifacts/{id}/_test/room-counters",
  "/api/v1/artifacts/{id}/_test/socket-pauses/{point}",
  "/api/v1/artifacts/{id}/_test/write-pauses/{point}",
  "/api/v1/artifacts/{id}/_test/yjs-state",
  "/api/v1/artifacts/{id}/asks",
  "/api/v1/artifacts/{id}/blocks",
  "/api/v1/artifacts/{id}/blocks/{block_id}",
  "/api/v1/artifacts/{id}/changes",
  "/api/v1/artifacts/{id}/comments",
  "/api/v1/artifacts/{id}/events",
  "/api/v1/artifacts/{id}/references",
  "/api/v1/artifacts/{id}/reviews",
  "/api/v1/artifacts/{id}/spec-form",
  "/api/v1/artifacts/{id}/subscribers",
  "/api/v1/artifacts/{id}/text",
  "/api/v1/artifacts/{id}/versions/{number}",
  "/api/v1/issues/{key}/artifacts",
  "/api/v1/issues/{key}/artifacts/{slug}",
  "/api/v1/issues/{key}/artifacts/{slug}/blocks",
  "/api/v1/issues/{key}/artifacts/{slug}/text",
  "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}",
  "/api/v1/me/reviews",
  "/api/v1/projects/{key}/artifacts",
  "/api/v1/projects/{key}/artifacts/{slug}",
  "/api/v1/projects/{key}/artifacts/{slug}/blocks",
  "/api/v1/projects/{key}/artifacts/{slug}/summary",
  "/api/v1/projects/{key}/artifacts/{slug}/text",
  "/api/v1/projects/{key}/artifacts/{slug}/versions/{number}",
  "/api/v2/agents/{session_id}/artifacts",
  "/api/v2/artifacts/{id}",
  "/api/v2/artifacts/{id}/asks",
  "/api/v2/artifacts/{id}/blocks/{block_id}",
  "/api/v2/artifacts/{id}/changes",
  "/api/v2/artifacts/{id}/comments",
  "/api/v2/artifacts/{id}/events",
  "/api/v2/artifacts/{id}/references",
  "/api/v2/artifacts/{id}/reviews",
  "/api/v2/artifacts/{id}/subscribers",
  "/api/v2/artifacts/{id}/versions",
  "/api/v2/artifacts/{id}/versions/{number}",
  "/api/v2/issues/{key}/artifacts",
  "/api/v2/projects/{key}/artifacts",
];

export const notDocumentReadRoutes: Readonly<Record<string, string>> = {
  "/api/v1/asks/{id}":
    "an ask and its thread; an anchor quotes words of a document, never a version's text",
  "/api/v1/block-links": "the links between two documents' blocks, not a version's text",
  "/api/v1/comments/{id}":
    "a comment and its thread; an anchor quotes words of a document, never a version's text",
  "/api/v1/comments/{id}/blocks": "a comment's blocks, not a document's",
  "/api/v1/events/log":
    "the event log, where the read asks with omit_diffs=true, which leaves the diff of a document's markdown out of each artifact.version and artifact.human_edited event; a read of it without that word carries those diffs and counts as a document read",
  "/api/v1/github/app-installation/{owner}/{repo}":
    "whether Dispatch's GitHub App is installed on a repository",
  "/api/v1/issues": "issue summaries with the primary document's id, not its text",
  "/api/v1/issues/{key}":
    "the issue's detail; its artifacts carry version metadata and approval, not a version's text",
  "/api/v1/issues/{key}/decisions":
    "the issue's decision records as Dispatch keeps them, not a document version",
  "/api/v1/issues/{key}/events":
    "the issue's events, where the read asks with omit_diffs=true, which leaves the diff of a document's markdown out of each artifact.version and artifact.human_edited event; a read of it without that word carries those diffs and counts as a document read",
  "/api/v1/issues/{key}/handoffs/{phase}/latest": "the newest handoff of a phase, not a document",
  "/api/v1/issues/{key}/messages/{id}": "a message and its replies, not a document",
  "/api/v1/issues/{key}/results":
    "the issue's checks and their results as Dispatch parses and records them, not a document version",
  "/api/v1/me/documents/{id}/read": "the number of the version the caller last read",
  "/api/v1/messages/{id}/blocks": "a message's blocks, not a document's",
  "/api/v1/near-copy-checks": "near-copy check records",
  "/api/v1/near-copy-checks/{id}": "a near-copy check record",
  "/api/v1/projects": "the project list and each default repository",
  "/api/v1/projects/{key}/legion/daemon": "the project's Legion daemon setting",
  "/api/v1/projects/{key}/plans":
    "finished issues with the plan the daemon wrote for each run, not a document",
  "/api/v1/projects/{key}/results": "CI results of the project's spec checks at a commit",
  "/api/v1/projects/{key}/spec-sources": "the repositories a project names as spec sources",
  "/api/v1/related-checks": "counts of related-item checks",
  "/api/v1/schema/blocks": "the block schema, which no document holds",
  "/api/v1/search/results": "search hits, not a document read",
  "/api/v1/whoami": "who Dispatch takes the caller for",
  "/api/v2/block-links": "the links between two documents' blocks, not a version's text",
  "/api/v2/block-schema": "the block schema, which no document holds",
  "/api/v2/design-gate-changes": "the ids and times of changed design-gate records",
  "/api/v2/going-runs/{id}/plan": "the plan a Going run stored, not a document",
  "/api/v2/issues/{key}":
    "the issue's row; its artifacts carry metadata and approval, never text or blocks",
  "/api/v2/issues/{key}/checks":
    "the issue's checks as Dispatch parses them, not a document version",
  "/api/v2/issues/{key}/decisions":
    "the issue's decision records as Dispatch keeps them, not a document version",
  "/api/v2/issues/{key}/runs/{run}/launches/{number}": "whether a task launch may receive its work",
  "/api/v2/issues/{key}/runs/{run}/report": "a run's report receipt, not a document",
  "/api/v2/issues/{key}/runs/{run}/reports/{receipt}": "a run's report receipt, not a document",
  "/api/v2/issues/{key}/workflow":
    "the issue's task workflow and the plan the daemon wrote, not a document version",
  "/api/v2/legion/admission-blocks": "the daemons' admission blocks",
  "/api/v2/merge-bot/tree-checks": "the merge bot's tree checks",
  "/api/v2/merge-window/decisions": "the merge window's decision journal",
  "/api/v2/near-copy-checks/{id}": "a near-copy check record",
  "/api/v2/projects/{key}/near-copy-checks": "a project's near-copy check records",
  "/api/v2/projects/{key}/plans":
    "finished issues with the plan the daemon wrote for each run, not a document",
  "/api/v2/related-check-stats": "counts of related-item checks",
  "/api/v2/repositories/{owner}/{repo}/forward-merge":
    "the merge window's forward-merge verdict for two commits",
  "/api/v2/search-results": "search hits, not a document read",
  "/api/v2/settings/text-model": "a setting",
};

export type Control = { document: string; github: string };

export type Counted = { method: string; path: string; count: number; statuses: number[] };

export type Verdict = {
  verdict: "COUNTED" | "UNKNOWN";
  documentReads: number | null;
  githubReads: number | null;
  why: string[];
  requests: number;
  daemonDispatch: number;
  daemonGitHub: number;
  documents: (RecordLine & { route: string })[];
  github: Counted[];
  runtime: { why: string; count: number }[];
  unattributed: RecordLine[];
  unclassified: RecordLine[];
  unopened: RecordLine[];
  others: { side: string; count: number }[];
  control: { document: number; github: number } | null;
};

function segmentOf(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

export function routeMatches(pattern: string, path: string): boolean {
  const want = pattern.split("/");
  const got = path.split("/");
  for (const [i, segment] of want.entries()) {
    if (/^\{[^}]*\.\.\.\}$/.test(segment)) return got.length >= i;
    if (i >= got.length) return false;
    if (/^\{[^}]+\}$/.test(segment)) {
      if (got[i] === "") return false;
      continue;
    }
    if (segment !== segmentOf(got[i])) return false;
  }
  return want.length === got.length;
}

export function documentRoute(line: RecordLine): string | undefined {
  if (line.method !== "GET") return undefined;
  const feed = omitDiffsFeeds.find((pattern) => routeMatches(pattern, line.path));
  if (feed !== undefined) return omitsDiffs(line) ? undefined : feed;
  return documentReadRoutes.find((pattern) => routeMatches(pattern, line.path));
}

export function classifiedRead(line: RecordLine): boolean {
  return (
    documentRoute(line) !== undefined ||
    Object.keys(notDocumentReadRoutes).some((pattern) => routeMatches(pattern, line.path))
  );
}

export function runtimeGitHub(line: RecordLine): string | undefined {
  if (line.method === "GET" && /^\/repos\/[^/]+\/[^/]+$/.test(line.path))
    return "GET /repos/{owner}/{repo}";
  if (line.method === "POST" && /^\/app\/installations\/[^/]+\/access_tokens$/.test(line.path))
    return "installation token creation";
  if (line.path.endsWith("/info/refs")) return "Git smart-HTTP info/refs";
  if (line.method === "POST" && line.path.endsWith("/git-upload-pack"))
    return "Git smart-HTTP git-upload-pack";
  return undefined;
}

function tally<T>(items: T[], key: (item: T) => string): Map<string, T[]> {
  const held = new Map<string, T[]>();
  for (const item of items) held.set(key(item), [...(held.get(key(item)) ?? []), item]);
  return held;
}

export function judge(lines: RecordLine[], control?: Control, unreadable: number[] = []): Verdict {
  const why: string[] = [];
  const watched = (line: RecordLine) => line.side === "dispatch" || line.side === "github";
  const daemon = lines.filter((line) => line.client === "daemon");
  const dispatch = daemon.filter((line) => line.side === "dispatch");
  const github = daemon.filter((line) => line.side === "github" && line.method !== "CONNECT");
  const unopened = daemon.filter((line) => line.side === "github" && line.method === "CONNECT");
  const unattributed = lines.filter(
    (line) => watched(line) && line.client !== "daemon" && line.client !== "other"
  );
  const documents = dispatch.flatMap((line) => {
    const route = documentRoute(line);
    return route === undefined ? [] : [{ ...line, route }];
  });
  const unclassified = dispatch.filter((line) => line.method === "GET" && !classifiedRead(line));
  const engine = github.filter((line) => runtimeGitHub(line) === undefined);
  const unattributedDispatch = unattributed.filter((line) => line.side === "dispatch").length;
  const unattributedGitHub = unattributed.filter((line) => line.side === "github").length;
  if (lines.length === 0 && unreadable.length === 0)
    why.push("the record holds no request: the recorder saw nothing, so neither count stands");
  for (const at of unreadable) why.push(`line ${at} of the record is no request record`);
  if (lines.length > 0 && dispatch.length === 0)
    why.push(
      "the recorder saw no Dispatch request of the daemon's process, so its document reads are unseen"
    );
  if (lines.length > 0 && github.length === 0)
    why.push(
      "the recorder read no GitHub request of the daemon's process, so its GitHub reads are unseen"
    );
  if (unattributedDispatch > 0)
    why.push(
      `the recorder could not name the process of ${unattributedDispatch} Dispatch requests`
    );
  if (unclassified.length > 0)
    why.push(
      `the daemon's process made ${unclassified.length} Dispatch GET requests on a route in neither documentReadRoutes nor notDocumentReadRoutes, so whether they read a document is unknown`
    );
  if (unattributedGitHub > 0)
    why.push(
      `the recorder could not name the process of ${unattributedGitHub} GitHub connections or requests`
    );
  if (unopened.length > 0)
    why.push(
      `the daemon's process refused the recorder's certificate on ${unopened.length} GitHub connections, so what went over them is unread`
    );
  const documentsKnown =
    unreadable.length === 0 &&
    dispatch.length > 0 &&
    unattributedDispatch === 0 &&
    unclassified.length === 0;
  const githubKnown =
    unreadable.length === 0 &&
    github.length > 0 &&
    unattributedGitHub === 0 &&
    unopened.length === 0;
  let planted: Verdict["control"] = null;
  if (control !== undefined) {
    planted = {
      document: documents.filter((line) => line.path === control.document).length,
      github: engine.filter((line) => line.path === control.github).length,
    };
    if (planted.document !== 1)
      why.push(
        `the control's planted plan-document read GET ${control.document} counted ${planted.document}, not 1`
      );
    if (planted.github !== 1)
      why.push(
        `the control's planted GitHub read GET ${control.github} counted ${planted.github}, not 1`
      );
  }
  const counted = [...tally(engine, (line) => `${line.method} ${line.path}`).values()]
    .map((group) => ({
      method: group[0].method,
      path: group[0].path,
      count: group.length,
      statuses: [...new Set(group.map((line) => line.status))].sort((a, b) => a - b),
    }))
    .sort(
      (a, b) =>
        b.count - a.count || a.path.localeCompare(b.path) || a.method.localeCompare(b.method)
    );
  const runtime = [
    ...tally(
      github.filter((line) => runtimeGitHub(line) !== undefined),
      (line) => runtimeGitHub(line) ?? ""
    ).entries(),
  ]
    .map(([reason, group]) => ({ why: reason, count: group.length }))
    .sort((a, b) => a.why.localeCompare(b.why));
  const others = [
    ...tally(
      lines.filter((line) => line.client === "other"),
      (line) => line.side
    ).entries(),
  ]
    .map(([side, group]) => ({ side, count: group.length }))
    .sort((a, b) => a.side.localeCompare(b.side));
  return {
    verdict: why.length === 0 ? "COUNTED" : "UNKNOWN",
    documentReads: documentsKnown ? documents.length : null,
    githubReads: githubKnown ? engine.length : null,
    why,
    requests: lines.length,
    daemonDispatch: dispatch.length,
    daemonGitHub: github.length,
    documents,
    github: counted,
    runtime,
    unattributed,
    unclassified,
    unopened,
    others,
    control: planted,
  };
}

function isRecordLine(value: unknown): value is RecordLine {
  if (typeof value !== "object" || value === null) return false;
  const line = value as Record<string, unknown>;
  return (
    ["at", "side", "client", "method", "host", "path"].every(
      (key) => typeof line[key] === "string"
    ) && typeof line.status === "number"
  );
}

export function parseRecord(text: string): { lines: RecordLine[]; unreadable: number[] } {
  const lines: RecordLine[] = [];
  const unreadable: number[] = [];
  for (const [i, raw] of text.split("\n").entries()) {
    if (raw.trim() === "") continue;
    let parsed: unknown;
    try {
      parsed = JSON.parse(raw);
    } catch {
      unreadable.push(i + 1);
      continue;
    }
    if (isRecordLine(parsed)) lines.push(parsed);
    else unreadable.push(i + 1);
  }
  return { lines, unreadable };
}

function countOf(value: number | null): string {
  return value === null ? "UNKNOWN" : String(value);
}

export function report(v: Verdict): string {
  const lines = [`daemon inputs: ${v.verdict}`];
  for (const reason of v.why) lines.push(`  why: ${reason}`);
  lines.push(`  Dispatch document reads: ${countOf(v.documentReads)}`);
  lines.push(`  engine GitHub reads: ${countOf(v.githubReads)}`);
  if (v.control !== null)
    lines.push(
      `  control: planted document read counted ${v.control.document}, planted GitHub read counted ${v.control.github}`
    );
  lines.push(
    `  requests recorded: ${v.requests}; the daemon's process: ${v.daemonDispatch} to Dispatch, ${v.daemonGitHub} read inside GitHub connections`
  );
  for (const line of v.documents)
    lines.push(
      `  document read: ${line.method} ${line.path} (${line.status}) at ${line.at}, route ${line.route}`
    );
  for (const group of v.github)
    lines.push(
      `  engine GitHub read: ${group.count} × ${group.method} ${group.path} (${group.statuses.join(", ")})`
    );
  for (const group of v.runtime)
    lines.push(`  not counted, the runtime's: ${group.count} × ${group.why}`);
  for (const group of v.others) lines.push(`  other processes: ${group.count} to ${group.side}`);
  for (const line of v.unattributed)
    lines.push(
      `  no process named: ${line.method} ${line.host}${line.path} (${line.status}) at ${line.at}`
    );
  for (const line of v.unclassified)
    lines.push(`  unclassified Dispatch read: GET ${line.path} (${line.status}) at ${line.at}`);
  for (const line of v.unopened)
    lines.push(`  unread connection: CONNECT ${line.host} at ${line.at}`);
  return lines.join("\n");
}

async function main() {
  const [action, ...args] = process.argv.slice(2);
  const { values: v } = parseArgs({
    args,
    strict: true,
    options: {
      record: { type: "string" },
      out: { type: "string" },
      "control-document": { type: "string" },
      "control-github": { type: "string" },
    },
  });
  if (action !== "count" || !v.record || !v.out)
    throw new Error(
      "usage: daemon-inputs.ts count --record FILE --out DIR [--control-document PATH --control-github PATH]"
    );
  if ((v["control-document"] === undefined) !== (v["control-github"] === undefined))
    throw new Error("--control-document and --control-github go together");
  const control =
    v["control-document"] !== undefined && v["control-github"] !== undefined
      ? { document: v["control-document"], github: v["control-github"] }
      : undefined;
  let text = "";
  let absent = false;
  try {
    text = await readFile(v.record, "utf8");
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== "ENOENT") throw e;
    absent = true;
  }
  const { lines, unreadable } = parseRecord(text);
  const verdict = judge(lines, control, unreadable);
  if (absent) verdict.why.unshift(`no record file is at ${v.record}`);
  await mkdir(v.out, { recursive: true, mode: 0o700 });
  await writeFile(join(v.out, "verdict.json"), `${JSON.stringify(verdict, null, 2)}\n`);
  console.log(report(verdict));
  if (verdict.verdict === "UNKNOWN") process.exitCode = 1;
}

if (import.meta.main) {
  try {
    await main();
  } catch (e) {
    console.error(`daemon-inputs: ${e instanceof Error ? e.message : String(e)}`);
    process.exitCode = 2;
  }
}
