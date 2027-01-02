import {
  type DispatchGet,
  getOk,
  Unreadable,
} from "../../../skills/owner-proxy/scripts/lib/commands.ts";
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
  const ref = stringField(row, "ref");
  return ref.startsWith("dispatch://") && ref.endsWith(`/ask/${id}`) ? ref : null;
}

function cutAtMicroseconds(value: string): string | null {
  const stamp = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/.exec(
    value
  );
  if (stamp === null) return null;
  const seconds = Date.parse(`${stamp[1]}${stamp[3]}`);
  if (!Number.isFinite(seconds)) return null;
  return `${seconds}:${(stamp[2] ?? "").padEnd(6, "0").slice(0, 6)}`;
}

const ASK_PAGE_SIZE = 200;
const ASK_SCAN_ATTEMPTS = 3;
const ASK_PAGE_MEMBERS = ["/items", "/total", "/limit", "/offset", "/as_of"];
type AskMember = "ref" | "created_at" | "question" | "waiting_on_person";

interface OpenAsks {
  items: unknown[];
  asOf: string | null;
}

export async function readOpenAsks(
  get: DispatchGet,
  project: string,
  at: string | null = null,
  requiredAtCut: readonly AskMember[] = []
): Promise<OpenAsks> {
  const query = new URLSearchParams({
    project,
    state: "open",
    limit: String(ASK_PAGE_SIZE),
    sort: "created_at",
  });
  const cut = at === null ? null : cutAtMicroseconds(at);
  if (at !== null) {
    if (cut === null) throw new Unreadable(`open asks in ${project}: invalid as_of ${at}`);
    query.set("as_of", at);
  }
  const required =
    cut === null
      ? undefined
      : [
          ...ASK_PAGE_MEMBERS,
          ...["id", ...requiredAtCut].flatMap((member) => [
            `/items/*/${member}`,
            `/asks/*/${member}`,
          ]),
        ];
  for (let attempt = 0; attempt < ASK_SCAN_ATTEMPTS; attempt++) {
    const result = await scanOpenAsks(get, query, cut, required);
    if (result !== null) return result;
  }
  throw new Unreadable(`open asks kept changing in ${project}`);
}

async function scanOpenAsks(
  get: DispatchGet,
  query: URLSearchParams,
  cut: string | null,
  requiredAtCut: readonly string[] | undefined
): Promise<OpenAsks | null> {
  const rows = new Map<string, unknown>();
  let lastId: string | undefined;
  let expectedTotal: number | undefined;
  let latestAsOf: string | null | undefined;
  for (;;) {
    const overlap = cut === null && lastId !== undefined ? 1 : 0;
    const offset = rows.size - overlap;
    query.set("offset", String(offset));
    const path = `/api/v2/asks?${query}`;
    const body = await getOk(get, path, requiredAtCut);
    const items = field(body, "items");
    const total = field(body, "total");
    const limit = field(body, "limit");
    if (
      !Array.isArray(items) ||
      typeof total !== "number" ||
      !Number.isSafeInteger(total) ||
      total < 0 ||
      typeof limit !== "number" ||
      !Number.isInteger(limit) ||
      limit < 1 ||
      limit > ASK_PAGE_SIZE ||
      field(body, "offset") !== offset ||
      items.length > limit
    ) {
      throw new Unreadable(`${path} answered an incomplete ask page`);
    }
    if (expectedTotal !== undefined && total !== expectedTotal) {
      if (cut === null) return null;
      throw new Unreadable(`${path} changed the ask total from ${expectedTotal} to ${total}`);
    }
    expectedTotal = total;
    if (offset + items.length > total || (items.length <= overlap && rows.size < total)) {
      throw new Unreadable(`${path} answered an incomplete ask page`);
    }
    if (overlap === 1 && stringField(items[0], "id") !== lastId) return null;

    const asOf = stringField(body, "as_of");
    if (cut !== null && cutAtMicroseconds(asOf) !== cut) {
      throw new Unreadable(
        `${path} answered as_of ${asOf || "missing"} instead of ${query.get("as_of")}`
      );
    }
    if (asOf === "") latestAsOf = null;
    else if (
      latestAsOf === undefined ||
      (latestAsOf !== null && Date.parse(asOf) > Date.parse(latestAsOf))
    ) {
      latestAsOf = asOf;
    }
    for (const row of items.slice(overlap)) {
      const id = stringField(row, "id");
      if (id === "" || rows.has(id))
        throw new Unreadable(`${path} gave a missing or repeated ask id`);
      rows.set(id, row);
      lastId = id;
    }
    if (rows.size === total) return { items: [...rows.values()], asOf: latestAsOf ?? null };
  }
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
    .filter((row) => field(row, "waiting_on_person") === ownerEmail)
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
  try {
    for (const p of new Set(
      [project, input.recordsProject].filter((v): v is string => v !== null)
    )) {
      const { items } = await readOpenAsks(get, p);
      for (const row of items) rows.push(row);
    }
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    throw new CoverageUnreadable(error.message);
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
