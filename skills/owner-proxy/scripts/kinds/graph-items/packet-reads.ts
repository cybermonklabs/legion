import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { listOk, Unreadable } from "../../lib/commands.ts";
import { asObject, field, listField, stringField } from "../../lib/json.ts";
import { askRef, type Coverage, type PullRequest } from "./coverage.ts";
import { type PacketDeps, PacketUnreadable } from "./packet-deps.ts";

const MAX_ARCHITECTURES = 3;
const GITHUB_BODY = 2_000;
const ARCHITECTURE_BYTES = 30_000;

export interface PacketNotes {
  skipped: string[];
  cut: string[];
}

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

export async function readGithubItems(
  githubRefs: readonly string[],
  deps: PacketDeps,
  dir: string,
  projects: Set<string>,
  { skipped, cut }: PacketNotes
): Promise<{ repos: Set<string>; visible: Set<string> }> {
  const repos = new Set<string>();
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
  return { repos, visible };
}

export async function readArchitectures(
  repos: ReadonlySet<string>,
  visible: ReadonlySet<string>,
  deps: PacketDeps,
  dir: string,
  { skipped, cut }: PacketNotes
): Promise<void> {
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
}

export async function readOpenAsks(projects: ReadonlySet<string>, deps: PacketDeps) {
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
  return openAsks;
}
