import { mkdir, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { graphAskLine } from "./ask-marker.ts";
import { askRef, type Coverage, type GhGet, type PullRequest } from "./coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx } from "./ctx.ts";
import { type RecordFacts, RecordTextError, recordFacts } from "./frontmatter.ts";
import { asObject, field, listField, stringField } from "./json.ts";
import type { GraphWorkItem } from "./listing.ts";
import {
  ctxErrorText,
  type DispatchGet,
  envelopeData,
  listOk,
  type ShownRecord,
  showRecord,
  Unreadable,
} from "./source.ts";

/** `dispatch read --issue <key>`: its text, or why it could not be read. */
export type DispatchRead = (key: string) => Promise<{ ok: boolean; text: string }>;

export interface PacketDeps {
  run: RunCtx;
  dispatchRead: DispatchRead;
  dispatchGet: DispatchGet;
  gh: GhGet;
  coverage: (pr: PullRequest) => Promise<Coverage>;
  /** The keys of Dispatch's projects: a key-shaped word of any other prefix is not an issue. */
  projects: ReadonlySet<string>;
  /** Each repository's project, from the projects' `default_repo`. */
  repoProjects: ReadonlyMap<string, string>;
  recordsProject: string;
  /** The owner the item belongs to, as the graph, Dispatch and GitHub name them. */
  owner: { person: string; email: string; github: string };
  /** The config's `always_ask`: kinds of change the owner always decides. */
  alwaysAsk: readonly string[];
}

export interface Packet {
  dir: string;
  /** The hash of the record text the packet holds, which the verdict is about. */
  revision: string;
  /** Each part that could not be read, with why; the judge sees the rest. */
  skipped: string[];
  /** Each part the packet holds only in part, with what it left out. */
  cut: string[];
}

export class PacketUnreadable extends Error {}

/** At most this many cited threads, named issues, GitHub items and cited asks go in one packet. */
const MAX_THREADS = 12;
const MAX_ISSUES = 10;
const MAX_GITHUB = 10;
const MAX_ASKS = 10;
/** The repositories whose `ARCHITECTURE.md` a packet holds, for the owner's recorded principles. */
const MAX_ARCHITECTURES = 3;
/** Newest messages of one thread a packet holds. */
const THREAD_MESSAGES = 40;
const THREAD_BYTES = 60_000;
const ISSUE_BYTES = 12_000;
const GITHUB_BODY = 2_000;
const ARCHITECTURE_BYTES = 30_000;

const ISSUE_KEY = /^([A-Z][A-Z0-9]*)-\d+$/;

/** The first `max` of `candidates` that are issue keys of one of Dispatch's projects. */
export function knownIssueKeys(
  candidates: readonly string[],
  projects: ReadonlySet<string>,
  max: number
): string[] {
  return candidates.filter((key) => projects.has(ISSUE_KEY.exec(key)?.[1] ?? "")).slice(0, max);
}

/** The issue read without its reference lists, which can run to thousands of lines. */
export function issueText(text: string): string {
  const kept: string[] = [];
  let skipping = false;
  for (const line of text.split("\n")) {
    if (/^(References|Referenced by):/.test(line)) {
      skipping = true;
      continue;
    }
    if (skipping && (line.startsWith("- ") || line.startsWith(" "))) continue;
    skipping = false;
    kept.push(line);
  }
  const joined = kept.join("\n");
  return joined.length > ISSUE_BYTES
    ? `${joined.slice(0, ISSUE_BYTES)}\n\n[cut: the read ran to ${joined.length} characters; the first ${ISSUE_BYTES} are here]\n`
    : joined;
}

interface ThreadRead {
  text: string;
  /** Why the read failed, or null. */
  failure: string | null;
  /** Older messages ctx left out under `--newest`. */
  omitted: number;
}

async function threadText(pointer: string, run: RunCtx): Promise<ThreadRead> {
  const failed = (why: string): ThreadRead => ({
    text: `# ${pointer}\n\nerror: ${why}\n`,
    failure: why,
    omitted: 0,
  });
  // ctx would read the pointer as a flag, and no source's pointer starts with "-". A `--` before
  // it would not do: ctx 0.4.14, the pinned client, sends `--json` to the server after the `--`,
  // where it reads as one more pointer.
  if (pointer.startsWith("-"))
    return failed('the pointer starts with "-", which ctx reads as a flag');
  const r = await run(
    ["--json", "resolve", "--thread", "--newest", String(THREAD_MESSAGES), pointer],
    {
      timeoutMs: CTX_READ_TIMEOUT_MS,
    }
  );
  const data = !r.timedOut && r.code === 0 ? envelopeData(r.stdout, "resolve") : null;
  if (data === null) {
    return failed(
      `ctx resolve ${r.timedOut ? "ran past its limit" : `exited ${r.code}${ctxErrorText(r.stdout, r.stderr)}`}`
    );
  }
  if (!Array.isArray(data.results) || data.results.length === 0) {
    return failed("ctx resolve printed no results");
  }
  let failure: string | null = null;
  let omitted = 0;
  const parts = data.results.map((result) => {
    const error = field(result, "error");
    const text = field(result, "text");
    const left = field(result, "omitted_messages");
    if (typeof left === "number") omitted += left;
    if (error !== null && error !== undefined) {
      failure ??= typeof error === "string" ? error : JSON.stringify(error);
      return `error: ${typeof error === "string" ? error : JSON.stringify(error)}`;
    }
    if (typeof text !== "string") {
      failure ??= "ctx resolve gave a result with no text";
      return "error: ctx resolve gave a result with no text";
    }
    return text;
  });
  const whole = `# ${pointer}\n\n${parts.join("\n\n")}`;
  return {
    text:
      whole.length > THREAD_BYTES
        ? `[cut: the thread ran to ${whole.length} characters; the newest ${THREAD_BYTES} are here]\n\n${whole.slice(-THREAD_BYTES)}`
        : whole,
    failure,
    omitted,
  };
}

/** What a packet holds of one GitHub issue or pull request. */
interface GithubFacts {
  html_url: string;
  title: string;
  state: string;
  state_reason: unknown;
  closed_at: unknown;
  author: string;
  assignees: string[];
  is_pull_request: boolean;
  merged_at: unknown;
  body: string;
  coverage?: Coverage;
}

function githubFacts(body: Record<string, unknown>): GithubFacts {
  const pull = body.pull_request;
  return {
    html_url: stringField(body, "html_url"),
    title: stringField(body, "title"),
    state: stringField(body, "state"),
    state_reason: body.state_reason ?? null,
    closed_at: body.closed_at ?? null,
    author: stringField(body.user, "login"),
    assignees: listField(body, "assignees").map((a) => stringField(a, "login")),
    is_pull_request: pull !== undefined && pull !== null,
    merged_at: field(pull, "merged_at") ?? null,
    body: stringField(body, "body").slice(0, GITHUB_BODY),
  };
}

/**
 * The evidence one judge reads, written under `<root>/<entry id>/`: the record as ctx shows it now,
 * the newest messages of each thread it cites, each issue of a known project it names, each GitHub
 * item it cites with whether the code-owner review kind covers it, and the open asks that wait on
 * the owner in the projects the item touches. The judge reads this directory and nothing it could
 * write to. A record that cannot be shown, or a coverage read that fails, makes the packet
 * unreadable; any other part that fails is named in `skipped`.
 */
export async function buildPacket(
  work: GraphWorkItem,
  deps: PacketDeps,
  root: string
): Promise<Packet> {
  await mkdir(root, { recursive: true });
  let dir = join(root, work.entry_id);
  try {
    await mkdir(dir);
  } catch (error) {
    if (field(error, "code") !== "EEXIST") throw error;
    dir = await mkdtemp(`${dir}-`);
  }
  const skipped: string[] = [];

  let shown: ShownRecord;
  let facts: RecordFacts;
  try {
    shown = await showRecord(work.item, deps.run);
    facts = recordFacts(shown.text);
  } catch (error) {
    if (error instanceof Unreadable || error instanceof RecordTextError) {
      throw new PacketUnreadable(error.message);
    }
    throw error;
  }
  await writeFile(join(dir, "record.md"), shown.text);

  const cut: string[] = [];
  const cap = (what: string, list: readonly string[], max: number): string[] => {
    if (list.length > max) cut.push(`${what}: ${list.length} named, the first ${max} read`);
    return list.slice(0, max);
  };
  const pointers = cap("cited threads", facts.pointers, MAX_THREADS);
  const githubRefs = cap("GitHub items", facts.github, MAX_GITHUB);
  const firstRepo = /^([^/]+\/[^#]+)#/.exec(githubRefs[0] ?? "")?.[1]?.toLowerCase();
  const itemProject = (firstRepo && deps.repoProjects.get(firstRepo)) || deps.recordsProject;
  await writeFile(
    join(dir, "record.json"),
    `${JSON.stringify({ path: work.item, sha256: shown.sha256, frontmatter: shown.frontmatter, pointers }, null, 2)}\n`
  );
  await writeFile(
    join(dir, "work-item.json"),
    `${JSON.stringify(
      {
        item: work.item,
        roles: work.roles,
        reason: work.reason,
        mode: work.mode,
        title: work.title,
        opened: work.opened,
        revision_listed: work.revision,
        revision_read: shown.sha256,
        records_project: deps.recordsProject,
        owner: deps.owner,
        item_project: itemProject,
        always_ask: deps.alwaysAsk,
        ask_line: graphAskLine(work.item),
        previous: work.previous,
        answer: work.answer,
      },
      null,
      2
    )}\n`
  );

  for (const [i, pointer] of pointers.entries()) {
    const name = `thread-${i + 1}.md`;
    const read = await threadText(pointer, deps.run);
    if (read.failure !== null) skipped.push(`${name} (${pointer}): ${read.failure}`);
    if (read.omitted > 0) {
      cut.push(
        `${name}: only the newest ${THREAD_MESSAGES} messages; ${read.omitted} older left out`
      );
    }
    if (read.text.startsWith("[cut:"))
      cut.push(`${name}: only its newest ${THREAD_BYTES} characters`);
    await writeFile(join(dir, name), read.text);
  }

  const keys = cap(
    "Dispatch issues",
    knownIssueKeys(facts.dispatch, deps.projects, Number.MAX_SAFE_INTEGER),
    MAX_ISSUES
  );
  for (const key of keys) {
    const read = await deps.dispatchRead(key);
    if (!read.ok) {
      skipped.push(`dispatch ${key}: ${read.text.trim().split("\n")[0]}`);
      continue;
    }
    const text = issueText(read.text);
    if (text.includes("\n[cut: "))
      cut.push(`dispatch-${key}.md: only its first ${ISSUE_BYTES} characters`);
    await writeFile(join(dir, `dispatch-${key}.md`), text);
  }

  for (const id of cap("cited asks", facts.asks, MAX_ASKS)) {
    const read = await deps.dispatchGet(`/api/v1/asks/${id}`);
    const ask = field(read.body, "ask");
    if (read.status !== 200 || stringField(ask, "id") !== id) {
      skipped.push(
        read.status === 200
          ? `ask ${id}: answered no ask of that id`
          : `ask ${id}: answered ${read.status}`
      );
      continue;
    }
    const answer = field(ask, "answer") ?? null;
    await writeFile(
      join(dir, `ask-${id}.json`),
      `${JSON.stringify(
        {
          id,
          state: field(ask, "state") ?? null,
          question: stringField(ask, "question"),
          created_at: field(ask, "created_at") ?? null,
          answer,
        },
        null,
        2
      )}\n`
    );
  }

  const projects = new Set([
    deps.recordsProject,
    ...keys.map((key) => key.split("-")[0] as string),
  ]);
  const repos = new Set<string>();
  // GitHub answers 404 both for an absent file and for a repository the token may not see; a read
  // of the repository that answered 200 shows the token sees it, so a 404 there means absent.
  const visible = new Set<string>();
  for (const ref of githubRefs) {
    const match = /^([^/]+)\/([^#]+)#(\d+)$/.exec(ref);
    if (match === null) continue;
    const pr: PullRequest = {
      owner: match[1] as string,
      repo: match[2] as string,
      number: Number(match[3]),
    };
    const repo = `${pr.owner}/${pr.repo}`;
    const project = deps.repoProjects.get(repo.toLowerCase());
    if (project !== undefined) projects.add(project);
    repos.add(repo);
    const read = await deps.gh(`repos/${repo}/issues/${pr.number}`);
    if (read.status !== 200) {
      skipped.push(`github ${ref}: answered ${read.status}`);
      continue;
    }
    visible.add(repo);
    const body = asObject(read.body);
    if (body === null) {
      skipped.push(`github ${ref}: answered no JSON object`);
      continue;
    }
    if (
      (body.state !== "open" && body.state !== "closed") ||
      typeof body.html_url !== "string" ||
      body.html_url === ""
    ) {
      skipped.push(`github ${ref}: answered no issue state or URL`);
      continue;
    }
    const github = githubFacts(body);
    if (stringField(body, "body").length > GITHUB_BODY) {
      cut.push(
        `github-${pr.owner}-${pr.repo}-${pr.number}.json: only the first ${GITHUB_BODY} characters of its body`
      );
    }
    if (github.is_pull_request) {
      try {
        github.coverage = await deps.coverage(pr);
      } catch (error) {
        const why = error instanceof Error ? error.message : String(error);
        throw new PacketUnreadable(`coverage of ${ref}: ${why}`);
      }
    }
    await writeFile(
      join(dir, `github-${pr.owner}-${pr.repo}-${pr.number}.json`),
      `${JSON.stringify(github, null, 2)}\n`
    );
  }

  if (repos.size > MAX_ARCHITECTURES) {
    cut.push(
      `architecture files: ${repos.size} repositories named, the first ${MAX_ARCHITECTURES} read`
    );
  }
  for (const repo of [...repos].slice(0, MAX_ARCHITECTURES)) {
    const read = await deps.gh(`repos/${repo}/contents/ARCHITECTURE.md`);
    if (read.status === 404) {
      if (!visible.has(repo)) {
        skipped.push(
          `ARCHITECTURE.md of ${repo}: answered 404, which GitHub answers both when the file is absent and when it refuses access, so the file is unread, not known to be absent`
        );
      }
      continue;
    }
    const content = field(read.body, "content");
    if (read.status !== 200 || typeof content !== "string") {
      skipped.push(`ARCHITECTURE.md of ${repo}: answered ${read.status}`);
      continue;
    }
    const text = Buffer.from(content, "base64").toString("utf8");
    if (text.length > ARCHITECTURE_BYTES)
      cut.push(`architecture of ${repo}: only its first ${ARCHITECTURE_BYTES} characters`);
    await writeFile(
      join(dir, `architecture-${repo.replace("/", "-")}.md`),
      text.slice(0, ARCHITECTURE_BYTES)
    );
  }

  const asks = new Map<string, unknown>();
  try {
    for (const project of projects) {
      const path = `/api/v1/asks/open?project=${project}`;
      for (const row of await listOk(deps.dispatchGet, path, "asks")) {
        if (
          stringField(row, "id") === "" ||
          typeof field(row, "waiting_on_person") !== "string" ||
          typeof field(row, "question") !== "string"
        ) {
          throw new Unreadable(`${path} gave an unreadable ask`);
        }
        if (stringField(row, "waiting_on_person") === deps.owner.email) {
          const id = stringField(row, "id");
          if (askRef(row, id) === null) {
            throw new Unreadable(`${path} gave ask ${id} no usable reference`);
          }
          asks.set(id, row);
        }
      }
    }
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    throw new PacketUnreadable(error.message);
  }
  const openAsks = [...asks.values()].map((row) => ({
    ref: askRef(row, stringField(row, "id")),
    question: stringField(row, "question"),
    created_at: stringField(row, "created_at"),
  }));
  await writeFile(join(dir, "asks-open.json"), `${JSON.stringify(openAsks, null, 2)}\n`);
  await writeFile(
    join(dir, "packet-status.json"),
    `${JSON.stringify({ skipped, cut }, null, 2)}\n`
  );

  return { dir, revision: shown.sha256, skipped, cut };
}

/** The order a judge reads a packet in: what it is about first, then the rest by name. */
const FIRST_FILES = ["work-item.json", "packet-status.json", "record.md", "record.json"];

/**
 * The packet as one text: each file under a heading with its name, in a fence longer than any run
 * of backticks the file holds. The judge has no tools, so this text is all it reads.
 */
export async function packetText(dir: string): Promise<string> {
  const names = (await readdir(dir)).sort((a, b) => {
    const [ia, ib] = [FIRST_FILES.indexOf(a), FIRST_FILES.indexOf(b)];
    if (ia !== -1 || ib !== -1) return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib);
    return a < b ? -1 : a > b ? 1 : 0;
  });
  const parts: string[] = [];
  for (const name of names) {
    const text = await readFile(join(dir, name), "utf8");
    const longest = Math.max(2, ...[...text.matchAll(/`+/g)].map((m) => m[0].length));
    const fence = "`".repeat(longest + 1);
    parts.push(`### ${name}\n\n${fence}\n${text.trimEnd()}\n${fence}`);
  }
  return parts.join("\n\n");
}
