import type { DispatchGet } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import type { Mode } from "../../../skills/owner-proxy/scripts/lib/graph-config.ts";
import { field, stringField } from "../../../skills/owner-proxy/scripts/lib/json.ts";

export type GhGet = (path: string) => Promise<{ status: number; body: unknown }>;

interface CoveringAsk {
  id: string;
  ref: string;
}

export interface Coverage {
  covered: boolean;
  mode: Mode;
  reason: string;
  ask: CoveringAsk | null;
}

export class CoverageUnreadable extends Error {}

export interface PullRequest {
  owner: string;
  repo: string;
  number: number;
}

function regexText(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

export function askRef(row: unknown, id: string): string | null {
  const owner = field(row, "owner");
  const key = stringField(field(owner, "issue"), "key");
  if (key !== "") return `dispatch://${key}/ask/${id}`;
  const document = field(owner, "document");
  const project = stringField(document, "project");
  const slug = stringField(document, "slug");
  return project !== "" && slug !== "" ? `dispatch://${project}/artifact/${slug}/ask/${id}` : null;
}

function askCovering(
  pr: PullRequest,
  rows: readonly unknown[],
  ownerEmail: string
): CoveringAsk | null {
  const name = `${regexText(pr.owner)}\\/${regexText(pr.repo)}`;
  const names = new RegExp(
    `(?:github\\.com\\/${name}\\/pull\\/|(?<![\\w/.-])${name}#)${pr.number}(?!\\d)`,
    "i"
  );
  const order = (a: unknown, b: unknown, key: string) => {
    const [x, y] = [stringField(a, key), stringField(b, key)];
    return x < y ? -1 : x > y ? 1 : 0;
  };
  const matching = rows
    .filter((row) => stringField(row, "waiting_on_person") === ownerEmail)
    .filter((row) => names.test(stringField(row, "question")))
    .sort((a, b) => order(a, b, "created_at") || order(a, b, "id"));
  for (const row of matching) {
    const id = stringField(row, "id");
    const ref = askRef(row, id);
    if (id !== "" && ref !== null) return { id, ref };
  }
  return null;
}

async function ok(
  read: GhGet | DispatchGet,
  path: string,
  allow404 = false
): Promise<unknown | null> {
  const r = await read(path);
  if (r.status === 404 && allow404) return null;
  if (r.status !== 200) throw new CoverageUnreadable(`${path} answered ${r.status}`);
  return r.body;
}

function listOf(body: unknown, key: string, path: string): unknown[] {
  const list = field(body, key);
  if (!Array.isArray(list)) throw new CoverageUnreadable(`${path} answered no ${key} list`);
  return list;
}

export async function reviewCoverage(
  pr: PullRequest,
  input: {
    orgs: readonly string[];
    teams: readonly string[];
    ownerGithub: string;
    ownerEmail: string;
    recordsProject: string;
    modeOf: (owner: string, repo: string) => Promise<{ mode: Mode; project: string | null }>;
  },
  gh: GhGet,
  get: DispatchGet
): Promise<Coverage> {
  const { mode, project } = await input.modeOf(pr.owner, pr.repo);

  const rows: unknown[] = [];
  for (const p of new Set([project, input.recordsProject].filter((v): v is string => v !== null))) {
    const path = `/api/v1/asks/open?project=${p}`;
    rows.push(...listOf(await ok(get, path), "asks", path));
  }
  const ask = askCovering(pr, rows, input.ownerEmail);

  const notCovered = (reason: string): Coverage => ({ covered: false, mode, reason, ask });
  if (!input.orgs.some((org) => org.toLowerCase() === pr.owner.toLowerCase())) {
    return notCovered(`${pr.owner} is not one of the config's organizations`);
  }
  if (mode === "off") return notCovered("code_owner_reviews is off for the repository's project");
  const base = `repos/${pr.owner}/${pr.repo}/pulls/${pr.number}`;
  const pull = await ok(gh, base, true);
  if (pull === null) return notCovered("not a pull request");
  const state = field(pull, "state");
  if (typeof state !== "string") throw new CoverageUnreadable(`${base} answered no state`);
  if (state !== "open") return notCovered(`the pull request is ${state}`);
  const path = `${base}/requested_reviewers`;
  const reviewers = await ok(gh, path);
  const login = listOf(reviewers, "users", path)
    .map((u) => stringField(u, "login"))
    .find((l) => l !== "" && l.toLowerCase() === input.ownerGithub.toLowerCase());
  if (login !== undefined) {
    return {
      covered: true,
      mode,
      reason: `review requested of ${input.ownerGithub.toLowerCase()}`,
      ask,
    };
  }
  const team = listOf(reviewers, "teams", path)
    .map((t) => `${pr.owner}/${stringField(t, "slug")}`)
    .find((t) => input.teams.some((name) => name.toLowerCase() === t.toLowerCase()));
  if (team !== undefined)
    return { covered: true, mode, reason: `review requested of ${team}`, ask };
  return notCovered("no review is requested of the owner or the config's teams");
}
