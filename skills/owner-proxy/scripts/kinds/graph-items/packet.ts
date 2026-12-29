import {
  issueText,
  threadText,
  THREAD_MESSAGES,
  THREAD_BYTES,
  ISSUE_BYTES,
} from "./packet-text.ts";
import { mkdir, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { graphAskLine } from "../../lib/ask-marker.ts";
import { type DispatchGet, Unreadable } from "../../lib/commands.ts";
import { field, stringField } from "../../lib/json.ts";
import { type Coverage, type GhGet, type PullRequest } from "./coverage.ts";
import { type RunCtx } from "./ctx.ts";
import { type RecordFacts, RecordTextError, recordFacts } from "./frontmatter.ts";
import type { GraphWorkItem } from "./listing.ts";
import { itemProjectOf } from "./projects.ts";
import { readArchitectures, readGithubItems, readOpenAsks } from "./packet-reads.ts";
import { type ShownRecord, showRecord } from "./source.ts";

export type DispatchRead = (key: string) => Promise<{ ok: boolean; text: string }>;

export interface PacketDeps {
  run: RunCtx;
  dispatchRead: DispatchRead;
  dispatchGet: DispatchGet;
  gh: GhGet;
  coverage: (pr: PullRequest) => Promise<Coverage>;
  projects: ReadonlySet<string>;
  repoProjects: ReadonlyMap<string, string>;
  recordsProject: string;
  owner: { person: string; email: string; github: string };
  alwaysAsk: readonly string[];
}

export interface Packet {
  dir: string;
  revision: string;
  skipped: string[];
  cut: string[];
}

export class PacketUnreadable extends Error {}

const MAX_THREADS = 12;
const MAX_ISSUES = 10;
const MAX_GITHUB = 10;
const MAX_ASKS = 10;

const ISSUE_KEY = /^([A-Z][A-Z0-9]*)-\d+$/;

export function knownIssueKeys(
  candidates: readonly string[],
  projects: ReadonlySet<string>,
  max: number
): string[] {
  return candidates.filter((key) => projects.has(ISSUE_KEY.exec(key)?.[1] ?? "")).slice(0, max);
}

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
  const itemProject = itemProjectOf(githubRefs, deps.repoProjects, deps.recordsProject);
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
  const { repos, visible } = await readGithubItems(githubRefs, deps, dir, projects, {
    skipped,
    cut,
  });
  await readArchitectures(repos, visible, deps, dir, { skipped, cut });
  const openAsks = await readOpenAsks(projects, deps);
  await writeFile(join(dir, "asks-open.json"), `${JSON.stringify(openAsks, null, 2)}\n`);
  await writeFile(
    join(dir, "packet-status.json"),
    `${JSON.stringify({ skipped, cut }, null, 2)}\n`
  );

  return { dir, revision: shown.sha256, skipped, cut };
}

const FIRST_FILES = ["work-item.json", "packet-status.json", "record.md", "record.json"];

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
