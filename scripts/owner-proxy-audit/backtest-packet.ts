// The packet one backtest judge reads, built from the evidence as it stood at an outcome's cut,
// and the check that a packet holds nothing dated after its cut and nothing undated.
import { mkdir, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { graphAskLine } from "../owner-proxy/graph/ask-marker.ts";
import { askRef, type GhGet } from "../owner-proxy/graph/coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx } from "../owner-proxy/graph/ctx.ts";
import {
  type RecordFacts,
  RecordTextError,
  recordFacts,
} from "../owner-proxy/graph/frontmatter.ts";
import { field, listField, stringField } from "../owner-proxy/graph/json.ts";
import {
  type OutcomeEvent,
  type RecordVersion,
  renderHeader,
} from "../owner-proxy/graph/outcome.ts";
import { knownIssueKeys } from "../owner-proxy/graph/packet.ts";
import { rolesOf } from "../owner-proxy/graph/roles.ts";
import { type DispatchGet, envelopeData } from "../owner-proxy/graph/source.ts";

/** `dispatch read --issue <key>`, as of `asOf` when it is set, else as Dispatch stands now. */
export type DispatchReadAt = (
  key: string,
  asOf: string | null
) => Promise<{ ok: boolean; text: string }>;

export interface PacketDeps {
  ctx: RunCtx;
  dispatchGet: DispatchGet;
  dispatchRead: DispatchReadAt;
  gh: GhGet;
  recordsProject: string;
  /** The owner the item belongs to, as the graph, Dispatch and GitHub name them. */
  owner: { person: string; email: string; github: string };
  /** The kinds of change the owner always decides, as the live config's `always_ask` lists them. */
  alwaysAsk: readonly string[];
  /** The keys of Dispatch's projects: a key-shaped word of any other prefix is not an issue. */
  projects: ReadonlySet<string>;
  /** Each repository's project, from the projects' `default_repo`. */
  repoProjects: ReadonlyMap<string, string>;
}

/** At most this many cited threads, named issues and GitHub items go in one packet. */
const MAX_THREADS = 12;
const MAX_ISSUES = 10;
const MAX_GITHUB = 10;
const PAGE = 100;
const LEFT_OUT = /^Left out at (\d{4}-\d{2}-\d{2}T[\d:.]+(?:Z|[+-]\d{2}:\d{2})):/m;
/** The timeline events that change what the replayed state shows. */
const REPLAYED = [
  "closed",
  "reopened",
  "merged",
  "review_requested",
  "review_request_removed",
  "reviewed",
];

/** The state of a GitHub item replayed from its timeline, with each event it replayed. */
interface Replayed {
  state: "open" | "closed";
  merged: boolean;
  requested_reviewers: string[];
  events: { event: string; at: string }[];
}

/** Replays a timeline from an item's opening, keeping only events at or before `cut`. */
function replay(timeline: readonly unknown[], cut: number | null): Replayed {
  const replayed: Replayed = { state: "open", merged: false, requested_reviewers: [], events: [] };
  for (const row of timeline) {
    const event = stringField(row, "event");
    // A review carries submitted_at, every other event created_at.
    const at = stringField(row, "created_at") || stringField(row, "submitted_at");
    if (!REPLAYED.includes(event) || at === "") continue;
    if (cut !== null && !(Date.parse(at) <= cut)) continue;
    replayed.events.push({ event, at });
    // A review answers the request of its reviewer, as a removed request does.
    const reviewer =
      event === "reviewed"
        ? stringField(field(row, "user"), "login")
        : stringField(field(row, "requested_reviewer"), "login") ||
          stringField(field(row, "requested_team"), "slug");
    if (event === "closed") replayed.state = "closed";
    if (event === "reopened") replayed.state = "open";
    if (event === "merged") replayed.merged = true;
    if (event === "review_requested" && !replayed.requested_reviewers.includes(reviewer)) {
      replayed.requested_reviewers.push(reviewer);
    }
    if (event === "review_request_removed" || event === "reviewed") {
      replayed.requested_reviewers = replayed.requested_reviewers.filter((r) => r !== reviewer);
    }
  }
  return replayed;
}

/**
 * The evidence one backtest judge reads, under `<root>/case-XXXXXX/`: the cut, the record as the
 * latest version at or before the cut has it, each thread it cites, each Dispatch issue it names
 * read as of the cut, each GitHub item it names replayed to the cut, and the asks open at the cut
 * that wait on the owner in each project the item touches. The directory's name holds neither the
 * record nor the outcome: the judge's harness tells the judge its working directory, so only the
 * backtest's own record maps a directory to its case. A part the live packet holds that the backtest
 * cannot hold to the cut (a cited ask, a pull request's coverage, an `ARCHITECTURE.md`) is named
 * in `skipped`, so the judge knows it lacks it. With `cut: false` every source is read as it stands
 * now, which only the dating control does. A part that cannot be read sets `excluded`.
 */
export async function buildPacket(
  event: OutcomeEvent,
  versions: readonly RecordVersion[],
  deps: PacketDeps,
  options: { root: string; cut: boolean }
): Promise<{ dir: string; excluded: string | null }> {
  await mkdir(options.root, { recursive: true });
  const dir = await mkdtemp(join(options.root, "case-"));
  const cut = Date.parse(event.cut);
  const asOf = options.cut ? event.cut : null;
  const version = versions.filter((v) => Date.parse(v.at) <= cut).at(-1);
  if (version === undefined) {
    return { dir, excluded: `no version of ${event.path} at or before ${event.cut}` };
  }
  let facts: RecordFacts;
  try {
    facts = recordFacts(version.text);
  } catch (error) {
    if (!(error instanceof RecordTextError)) throw error;
    return { dir, excluded: `${event.path} at ${version.commit}: ${error.message}` };
  }
  const skipped: string[] = [];
  const heldInPart: string[] = [];
  const cap = (what: string, list: readonly string[], max: number): string[] => {
    if (list.length > max) heldInPart.push(`${what}: ${list.length} named, the first ${max} read`);
    return list.slice(0, max);
  };
  const json = (name: string, value: unknown) =>
    writeFile(join(dir, name), `${JSON.stringify(value, null, 2)}\n`);
  const pointers = cap("cited threads", facts.pointers, MAX_THREADS);
  const githubRefs = cap("GitHub items", facts.github, MAX_GITHUB);
  // The live packet's rule: the project of the first GitHub item's repository, else the records'.
  const firstRepo = /^([^/]+\/[^#]+)#/.exec(githubRefs[0] ?? "")?.[1]?.toLowerCase();
  const itemProject = (firstRepo && deps.repoProjects.get(firstRepo)) || deps.recordsProject;

  await writeFile(join(dir, "cut.txt"), `${event.cut}\n`);
  await writeFile(join(dir, "record.md"), version.text);
  await json("record.json", { path: event.path, commit: version.commit, at: version.at });
  await json("work-item.json", {
    item: event.path,
    roles: rolesOf(facts.front, deps.owner.person),
    mode: "shadow",
    records_project: deps.recordsProject,
    owner: deps.owner,
    item_project: itemProject,
    always_ask: deps.alwaysAsk,
    ask_line: graphAskLine(event.path),
  });

  for (const [i, pointer] of pointers.entries()) {
    const r = await deps.ctx(["--json", "resolve", "--thread", pointer], {
      timeoutMs: CTX_READ_TIMEOUT_MS,
    });
    const results = listField(
      !r.timedOut && r.code === 0 ? envelopeData(r.stdout, "resolve") : null,
      "results"
    );
    const texts = results.map((result) => field(result, "text"));
    if (results.length === 0 || !texts.every((text) => typeof text === "string")) {
      return { dir, excluded: `ctx resolve --thread ${pointer} gave no thread text` };
    }
    const kept: string[] = [];
    let keep = true;
    let messages = 0;
    for (const line of (texts as string[]).join("\n\n").split("\n")) {
      const header = renderHeader(line);
      if (header !== null) {
        keep = asOf === null || Date.parse(header.ts) <= cut;
        if (keep) messages += 1;
      }
      if (keep) kept.push(line);
    }
    const name = `thread-${i}.md`;
    if (messages === 0)
      heldInPart.push(`${name} (${pointer}): no message is dated at or before the cut`);
    await writeFile(join(dir, name), `# ${pointer}\n\n${kept.join("\n")}\n`);
  }

  const keys = knownIssueKeys(facts.dispatch, deps.projects, MAX_ISSUES);
  for (const key of keys) {
    const read = await deps.dispatchRead(key, asOf);
    if (!read.ok) return { dir, excluded: `dispatch read --issue ${key}: ${read.text.trim()}` };
    await writeFile(join(dir, `dispatch-${key}.md`), read.text);
  }

  for (const id of facts.asks) {
    skipped.push(
      `ask ${id}: not read, since Dispatch cannot read an ask's state and answer as of the cut`
    );
  }

  const projects = new Set([
    deps.recordsProject,
    ...keys.map((key) => key.split("-")[0] as string),
  ]);
  const repos = new Set<string>();
  for (const ref of githubRefs) {
    const match = /^([^/]+)\/([^#]+)#(\d+)$/.exec(ref);
    if (match === null) continue;
    const [, owner, repo, number] = match;
    const project = deps.repoProjects.get(`${owner}/${repo}`.toLowerCase());
    if (project !== undefined) projects.add(project);
    repos.add(`${owner}/${repo}`);
    const timeline: unknown[] = [];
    for (let page = 1; ; page += 1) {
      const route = `repos/${owner}/${repo}/issues/${number}/timeline?per_page=${PAGE}&page=${page}`;
      const r = await deps.gh(route);
      if (r.status !== 200 || !Array.isArray(r.body)) {
        return { dir, excluded: `${route} answered ${r.status}` };
      }
      timeline.push(...r.body);
      if (r.body.length < PAGE) break;
    }
    await json(
      `github-${owner}-${repo}-${number}.json`,
      replay(timeline, asOf === null ? null : cut)
    );
    skipped.push(
      `coverage of ${ref}: not read, since whether the code-owner review kind covered a review request of it cannot be read as of the cut`
    );
  }
  for (const repo of repos) {
    skipped.push(
      `ARCHITECTURE.md of ${repo}: not read, since the backtest does not read it as of the cut`
    );
  }

  const open: { ref: string | null; question: string; created_at: unknown }[] = [];
  const readTimes: string[] = [];
  let readOfNoTime = false;
  for (const project of projects) {
    const query = new URLSearchParams({ project });
    if (asOf !== null) query.set("as_of", asOf);
    const asks = await deps.dispatchGet(`/api/v1/asks/open?${query}`);
    const rows = field(asks.body, "asks");
    if (asks.status !== 200 || !Array.isArray(rows)) {
      return { dir, excluded: `/api/v1/asks/open?${query} answered ${asks.status}` };
    }
    const readAt = stringField(asks.body, "as_of");
    if (readAt === "") readOfNoTime = true;
    else readTimes.push(readAt);
    for (const row of rows) {
      if (stringField(row, "waiting_on_person") !== deps.owner.email) continue;
      open.push({
        ref: askRef(row, stringField(row, "id")),
        question: stringField(row, "question"),
        created_at: field(row, "created_at") ?? null,
      });
    }
  }
  // The latest time a read was made as of; a read of no time read the asks open now.
  const asksAsOf = readOfNoTime
    ? null
    : (readTimes.sort((a, b) => Date.parse(a) - Date.parse(b)).at(-1) ?? null);
  await json("asks-open.json", { as_of: asksAsOf, asks: open });
  await json("packet-status.json", { skipped, cut: heldInPart });
  return { dir, excluded: null };
}

/** What of a packet is not held to its cut. */
interface PacketDating {
  /** Each item dated after the cut. */
  later: string[];
  /** Each item with no date to hold it to the cut: a read made as of no time, undated text. */
  undated: string[];
}

/**
 * Each dated item of a packet later than its cut (a thread message, a replayed timeline event, a
 * Dispatch read made as of a later time, a record version, an ask made after the cut), and each
 * item that has no date. A packet built with the cut holds neither. Built without it, every read
 * is made as of no time, so only `later` tells whether the packet held content past the cut.
 */
export async function packetViolations(dir: string, cut: string): Promise<PacketDating> {
  const limit = Date.parse(cut);
  const dating: PacketDating = { later: [], undated: [] };
  /** Files `item` by `time`: nothing at or before the cut. */
  const check = (time: unknown, item: string) => {
    const at = typeof time === "string" ? Date.parse(time) : Number.NaN;
    if (Number.isNaN(at)) dating.undated.push(`${item}, a time that does not parse`);
    else if (at > limit) dating.later.push(`${item}, after the cut`);
  };
  for (const name of (await readdir(dir)).sort()) {
    const text = await readFile(join(dir, name), "utf8");
    if (/^thread-\d+\.md$/.test(name)) {
      // Text before the first message header has no date, so nothing shows it was written by the
      // cut: a source ctx renders without headers would otherwise pass unseen.
      let dated = false;
      for (const line of text.split("\n").slice(1)) {
        const header = renderHeader(line);
        if (header !== null) {
          dated = true;
          check(header.ts, `${name}: a message of ${header.ts} by ${header.author}`);
        } else if (!dated && line.trim() !== "") {
          dating.undated.push(
            `${name}: text with no dated message header, so it cannot be held to the cut`
          );
          break;
        }
      }
    } else if (/^github-.+\.json$/.test(name)) {
      for (const event of listField(JSON.parse(text), "events")) {
        const at = field(event, "at");
        check(at, `${name}: the ${stringField(event, "event")} event of ${String(at)}`);
      }
    } else if (/^dispatch-.+\.md$/.test(name)) {
      const asOf = LEFT_OUT.exec(text)?.[1];
      if (asOf === undefined)
        dating.undated.push(`${name}: read as of no time, so as Dispatch stands now`);
      else check(asOf, `${name}: read as of ${asOf}`);
    } else if (name === "record.json") {
      const at = field(JSON.parse(text), "at");
      check(at, `record.json: the version of ${String(at)}`);
    } else if (name === "asks-open.json") {
      const read = JSON.parse(text);
      const asOf = field(read, "as_of");
      if (asOf === null || asOf === undefined)
        dating.undated.push("asks-open.json: read as of no time, so the asks open now");
      else check(asOf, `asks-open.json: read as of ${String(asOf)}`);
      for (const ask of listField(read, "asks")) {
        const created = field(ask, "created_at");
        if (created !== null) check(created, `asks-open.json: an ask made at ${String(created)}`);
      }
    }
  }
  return dating;
}
