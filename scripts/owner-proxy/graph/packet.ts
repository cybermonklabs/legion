import { mkdir, mkdtemp, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { graphAskLine } from "./ask-marker.ts";
import { askRef, type Coverage, type GhGet, type PullRequest } from "./coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx } from "./ctx.ts";
import { type RecordFacts, RecordTextError, recordFacts } from "./frontmatter.ts";
import { asObject, field, listField, stringField } from "./json.ts";
import type { GraphWorkItem } from "./listing.ts";
import {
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
  ownerEmail: string;
}

export interface Packet {
  dir: string;
  /** The hash of the record text the packet holds, which the verdict is about. */
  revision: string;
  /** Each part that could not be read, with why; the judge sees the rest. */
  skipped: string[];
}

export class PacketUnreadable extends Error {}

/** At most this many cited threads and named issues go in one packet. */
const MAX_THREADS = 12;
const MAX_ISSUES = 10;
/** Newest messages of one thread a packet holds. */
const THREAD_MESSAGES = 40;
const THREAD_BYTES = 60_000;
const ISSUE_BYTES = 12_000;
const GITHUB_BODY = 2_000;
const ASK_QUESTION = 1_500;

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
  return kept.join("\n").slice(0, ISSUE_BYTES);
}

async function threadText(pointer: string, run: RunCtx): Promise<string> {
  const r = await run(
    ["--json", "resolve", "--thread", "--newest", String(THREAD_MESSAGES), pointer],
    {
      timeoutMs: CTX_READ_TIMEOUT_MS,
    }
  );
  const data = !r.timedOut && r.code === 0 ? envelopeData(r.stdout, "resolve") : null;
  if (data === null) {
    return `# ${pointer}\n\nerror: ctx resolve ${r.timedOut ? "ran past its limit" : `exited ${r.code}`}\n`;
  }
  if (!Array.isArray(data.results) || data.results.length === 0)
    return `# ${pointer}\n\nerror: ctx resolve printed no results\n`;
  const parts = data.results.map((result) => {
    const error = field(result, "error");
    const text = field(result, "text");
    if (error !== null && error !== undefined) {
      return `error: ${typeof error === "string" ? error : JSON.stringify(error)}`;
    }
    return typeof text === "string" ? text : "error: ctx resolve gave a result with no text";
  });
  return `# ${pointer}\n\n${parts.join("\n\n")}`.slice(-THREAD_BYTES);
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

  const pointers = facts.pointers.slice(0, MAX_THREADS);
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
        ask_line: graphAskLine(work.item),
        previous: work.previous,
        answer: work.answer,
      },
      null,
      2
    )}\n`
  );

  for (const [i, pointer] of pointers.entries()) {
    await writeFile(join(dir, `thread-${i + 1}.md`), await threadText(pointer, deps.run));
  }

  const keys = knownIssueKeys(facts.dispatch, deps.projects, MAX_ISSUES);
  for (const key of keys) {
    const read = await deps.dispatchRead(key);
    if (read.ok) await writeFile(join(dir, `dispatch-${key}.md`), issueText(read.text));
    else skipped.push(`dispatch ${key}: ${read.text.trim().split("\n")[0]}`);
  }

  const projects = new Set([
    deps.recordsProject,
    ...keys.map((key) => key.split("-")[0] as string),
  ]);
  for (const ref of facts.github) {
    const match = /^([^/]+)\/([^#]+)#(\d+)$/.exec(ref);
    if (match === null) continue;
    const pr: PullRequest = {
      owner: match[1] as string,
      repo: match[2] as string,
      number: Number(match[3]),
    };
    const project = deps.repoProjects.get(`${pr.owner}/${pr.repo}`.toLowerCase());
    if (project !== undefined) projects.add(project);
    const read = await deps.gh(`repos/${pr.owner}/${pr.repo}/issues/${pr.number}`);
    if (read.status !== 200) {
      skipped.push(`github ${ref}: answered ${read.status}`);
      continue;
    }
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
        if (stringField(row, "waiting_on_person") === deps.ownerEmail) {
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
    question: stringField(row, "question").slice(0, ASK_QUESTION),
    created_at: stringField(row, "created_at"),
  }));
  await writeFile(join(dir, "asks-open.json"), `${JSON.stringify(openAsks, null, 2)}\n`);
  await writeFile(join(dir, "packet-status.json"), `${JSON.stringify({ skipped }, null, 2)}\n`);

  return { dir, revision: shown.sha256, skipped };
}
