import { mkdir, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { graphAskLine } from "./ask-marker.ts";
import { askRef, type Coverage, type GhGet, type PullRequest } from "./coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx } from "./ctx.ts";
import { type RecordFacts, RecordTextError, recordFacts } from "./frontmatter.ts";
import { field, listField, stringField } from "./json.ts";
import type { GraphWorkItem } from "./listing.ts";
import {
  type DispatchGet,
  envelopeData,
  getOk,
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
  const data = r.code === 0 ? envelopeData(r.stdout, "resolve") : null;
  if (data === null) {
    return `# ${pointer}\n\nerror: ctx resolve ${r.timedOut ? "ran past its limit" : `exited ${r.code}`}\n`;
  }
  const parts = listField(data, "results").map((result) => {
    const error = field(result, "error");
    return error === null || error === undefined
      ? stringField(result, "text")
      : `error: ${typeof error === "string" ? error : JSON.stringify(error)}`;
  });
  return `# ${pointer}\n\n${parts.join("\n\n")}`.slice(-THREAD_BYTES);
}

function githubFacts(body: unknown): Record<string, unknown> {
  const pull = field(body, "pull_request");
  return {
    html_url: stringField(body, "html_url"),
    title: stringField(body, "title"),
    state: stringField(body, "state"),
    state_reason: field(body, "state_reason") ?? null,
    closed_at: field(body, "closed_at") ?? null,
    author: stringField(field(body, "user"), "login"),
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
  const dir = join(root, work.entry_id);
  await rm(dir, { recursive: true, force: true });
  await mkdir(dir, { recursive: true });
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

  const keys = facts.dispatch
    .filter((key) => deps.projects.has(key.split("-")[0] as string))
    .slice(0, MAX_ISSUES);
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
    const github = githubFacts(read.body);
    if (github.is_pull_request === true) {
      try {
        github.coverage = await deps.coverage(pr);
      } catch (error) {
        throw new PacketUnreadable(`coverage of ${ref}: ${(error as Error).message}`);
      }
    }
    await writeFile(
      join(dir, `github-${pr.owner}-${pr.repo}-${pr.number}.json`),
      `${JSON.stringify(github, null, 2)}\n`
    );
  }

  const asks = new Map<string, unknown>();
  for (const project of projects) {
    try {
      for (const row of listField(
        await getOk(deps.dispatchGet, `/api/v1/asks/open?project=${project}`),
        "asks"
      )) {
        if (stringField(row, "waiting_on_person") === deps.ownerEmail)
          asks.set(stringField(row, "id"), row);
      }
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      throw new PacketUnreadable(error.message);
    }
  }
  const openAsks = [...asks.values()].map((row) => ({
    ref: askRef(row, stringField(row, "id")),
    question: stringField(row, "question").slice(0, ASK_QUESTION),
    created_at: stringField(row, "created_at"),
  }));
  await writeFile(join(dir, "asks-open.json"), `${JSON.stringify(openAsks, null, 2)}\n`);

  return { dir, revision: shown.sha256, skipped };
}
