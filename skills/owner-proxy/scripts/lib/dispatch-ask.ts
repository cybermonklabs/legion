import { type CommandResult, captureCommand, dispatchApiAnswer } from "./commands.ts";
import { asObject, field, stringField } from "./json.ts";
import {
  requireDispatchReadAnswer,
  UnreadableJudgeFact as UnreadableDispatchFact,
} from "./judge-read-failures.ts";
import { timestampMicros } from "./timestamp.ts";

const ASK_REF =
  /^dispatch:\/\/([A-Z][A-Z0-9]*)(?:-(\d+))?(?:\/artifact\/([a-zA-Z0-9._-]+))?\/ask\/([0-9a-f-]{36})$/;
const ASK_COLLECTION = "/api/v2/asks";
const ASK_ID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;
const ASK_PAGE_SIZE = 200;
const ASK_SCAN_ATTEMPTS = 3;
const TIMEOUT_MS = 45_000;
const differentAsk = "Dispatch returned an ask other than the requested item";
const REQUIRED_HISTORICAL_ASK_FIELDS = [
  ["waiting_on_person", "the person an ask waits on by its project's default"],
  ["approval.documents", "the documents of each approval request"],
] as const;
const omissionsByBody = new WeakMap<object, readonly string[]>();

type HistoricalAskField = (typeof REQUIRED_HISTORICAL_ASK_FIELDS)[number][0];

export { UnreadableJudgeFact as UnreadableDispatchFact } from "./judge-read-failures.ts";

export class HistoricalAskFieldsUnavailable extends UnreadableDispatchFact {
  constructor(
    path: string,
    readonly fields: readonly HistoricalAskField[]
  ) {
    super(`Dispatch left out ${fields.join(", ")} at ${path}`);
  }
}

export interface DispatchAskTarget {
  project: string;
  id: string;
  issue?: string;
  artifact?: string;
}

export function dispatchAskTarget(ref: string): DispatchAskTarget {
  const [, project, issueNumber, artifact, id] = ASK_REF.exec(ref) ?? [];
  if (!project || !id || (!issueNumber && !artifact)) {
    throw new Error("Use a Dispatch ask reference for an approval request or question");
  }
  return {
    project,
    id,
    ...(issueNumber ? { issue: `${project}-${issueNumber}` } : {}),
    ...(artifact ? { artifact } : {}),
  };
}

export function askPath(id: string): string {
  return `${ASK_COLLECTION}/${id}`;
}

export function askIdFromPath(path: string): string | undefined {
  const id = path.slice(ASK_COLLECTION.length + 1);
  return ASK_ID.test(id) && path === askPath(id) ? id : undefined;
}

export function waitingOnPerson(ask: unknown): string | null {
  return stringField(ask, "waiting_on_person") || null;
}

function askReadPath(pathname: string): boolean {
  return pathname === ASK_COLLECTION || askIdFromPath(pathname) !== undefined;
}

function historicalOmissions(path: string, cut: string, stderr: string): readonly string[] {
  const notice = /^Left out at (\S+): ([^\r\n]+)\r?$/m.exec(stderr);
  if (!notice) return [];
  const requested = timestampMicros(cut);
  if (requested === undefined || timestampMicros(notice[1]) !== requested)
    throw new UnreadableDispatchFact(`Dispatch reported omissions at a different cut for ${path}`);
  return notice[2] && notice[2] !== "nothing" ? notice[2].split(", ") : [];
}

function requireAskFields(path: string, omitted: readonly string[]): void {
  const required = REQUIRED_HISTORICAL_ASK_FIELDS.filter(([, words]) =>
    omitted.includes(words)
  ).map(([field]) => field);
  if (required.length > 0) throw new HistoricalAskFieldsUnavailable(path, required);
}

export function requireHistoricalAskFields(path: string, stderr: string): void {
  const { pathname, searchParams } = new URL(path, "http://localhost");
  const cut = searchParams.get("as_of");
  if (cut !== null && askReadPath(pathname))
    requireAskFields(path, historicalOmissions(path, cut, stderr));
}

export function dispatchOmissions(body: unknown): readonly string[] {
  return body !== null && typeof body === "object" ? (omissionsByBody.get(body) ?? []) : [];
}

export async function dispatchGet(path: string, cut?: string): Promise<unknown> {
  const suffix = cut ? `${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}` : "";
  const read = `${path}${suffix}`;
  const response = await captureCommand(["dispatch", "api", "--path", read], {
    timeoutMs: TIMEOUT_MS,
  });
  const body = dispatchReadBody(read, response);
  if (askReadPath(new URL(read, "http://localhost").pathname))
    requireAskFields(read, dispatchOmissions(body));
  return body;
}

export function dispatchReadBody(read: string, response: CommandResult): unknown {
  const answer = dispatchApiAnswer(response.code, response.stdout, response.stderr);
  const { pathname, searchParams } = new URL(read, "http://localhost");
  const asOf = searchParams.get("as_of");
  const askRead = askReadPath(pathname);
  if (
    asOf !== null &&
    askRead &&
    (answer.status === 400 || /^QUERY_KEY_UNKNOWN:/m.test(`${response.stdout}\n${response.stderr}`))
  ) {
    throw new UnreadableDispatchFact(`Dispatch refused the historical ask read at ${read}`);
  }
  const body = requireDispatchReadAnswer(read, answer);
  const cut = asOf ?? (askRead ? null : searchParams.get("until"));
  if (cut !== null) {
    const omitted = historicalOmissions(read, cut, response.stderr);
    if (omitted.length && body !== null && typeof body === "object")
      omissionsByBody.set(body, omitted);
  }
  if (asOf !== null && askIdFromPath(pathname) && field(body, "as_of") !== undefined)
    requireAskCut(body, asOf, read);
  return body;
}

export function matchingAsk(body: unknown, id: string, path: string) {
  const ask = asObject(body);
  if (!ask || typeof ask.id !== "string")
    throw new UnreadableDispatchFact(`Dispatch returned no readable ask at ${path}`);
  if (ask.id !== id) throw new UnreadableDispatchFact(`${differentAsk} at ${path}`);
  return ask;
}

function requireAskCut(body: unknown, at: string, path: string) {
  const requested = timestampMicros(at);
  const actual = stringField(body, "as_of");
  if (requested === undefined || timestampMicros(actual) !== requested)
    throw new UnreadableDispatchFact(
      `${path} answered as_of ${actual || "missing"} instead of ${at}`
    );
}

export async function listOpenAsks(
  project: string,
  { get, at }: { get: typeof dispatchGet; at?: string }
): Promise<Record<string, unknown>[]> {
  const query = new URLSearchParams({
    project,
    state: "open",
    limit: String(ASK_PAGE_SIZE),
    sort: "created_at",
  });
  if (at !== undefined) {
    if (timestampMicros(at) === undefined)
      throw new UnreadableDispatchFact(`Open asks in ${project}: invalid as_of ${at}`);
    query.set("as_of", at);
  }
  for (let attempt = 0; attempt < ASK_SCAN_ATTEMPTS; attempt++) {
    const items = await scanOpenAsks(get, query, at);
    if (items !== undefined) return items;
  }
  throw new UnreadableDispatchFact(`Open asks in ${project} kept changing`);
}

async function scanOpenAsks(get: typeof dispatchGet, query: URLSearchParams, at?: string) {
  const rows = new Map<string, Record<string, unknown>>();
  let lastId: string | undefined;
  let expectedTotal: number | undefined;
  for (;;) {
    const overlap = at === undefined && lastId !== undefined ? 1 : 0;
    const offset = rows.size - overlap;
    query.set("offset", String(offset));
    const path = `${ASK_COLLECTION}?${query}`;
    let body: unknown;
    try {
      body = await get(path);
    } catch (error) {
      if (error instanceof HistoricalAskFieldsUnavailable) throw error;
      throw new UnreadableDispatchFact(`Could not read the open ask page at ${path}`, {
        cause: error,
      });
    }
    if (at !== undefined) requireAskCut(body, at, path);

    const page = asObject(body);
    const total = page?.total;
    const limit = page?.limit;
    const count = page?.count;
    const items = page?.items;
    const unreadablePage = () =>
      new UnreadableDispatchFact(`Dispatch returned an incomplete ask page at ${path}`);
    if (
      !Array.isArray(items) ||
      typeof total !== "number" ||
      !Number.isSafeInteger(total) ||
      total < 0 ||
      count !== items.length ||
      typeof limit !== "number" ||
      !Number.isInteger(limit) ||
      limit < 1 ||
      limit > ASK_PAGE_SIZE ||
      items.length > limit ||
      page?.offset !== offset
    )
      throw unreadablePage();
    if (expectedTotal !== undefined && expectedTotal !== total) {
      if (at === undefined) return;
      throw unreadablePage();
    }
    expectedTotal = total;
    const end = offset + count;
    if (end > total || (end < total && count <= overlap)) throw unreadablePage();
    if (overlap === 1 && stringField(items[0], "id") !== lastId) return;
    for (const item of items.slice(overlap)) {
      const row = asObject(item);
      const id = stringField(row, "id");
      const ref = stringField(row, "ref");
      if (
        !row ||
        !id ||
        !ref.startsWith("dispatch://") ||
        !ref.endsWith(`/ask/${id}`) ||
        rows.has(id)
      )
        throw new UnreadableDispatchFact(
          `Dispatch returned an unreadable or repeated ask at ${path}`
        );
      rows.set(id, row);
      lastId = id;
    }
    if (end >= total) return [...rows.values()];
  }
}

export async function readAsk(
  target: DispatchAskTarget,
  get = dispatchGet,
  documentCut?: string,
  askCut?: string
): Promise<{
  ask: Record<string, unknown>;
  document?: Record<string, unknown>;
  envelope: unknown;
}> {
  const path = askPath(target.id);
  const envelope = await get(path, askCut);
  const ask = matchingAsk(envelope, target.id, path);
  if (askCut !== undefined && ask.as_of !== undefined) requireAskCut(ask, askCut, path);
  if (ask.issue_key === undefined)
    throw new UnreadableDispatchFact(`Dispatch returned no readable ask at ${path}`);
  if (ask.issue_key !== (target.issue ?? null))
    throw new UnreadableDispatchFact(`${differentAsk} at ${path}`);
  if (target.issue) return { ask, envelope };
  const artifact = stringField(ask, "artifact_id");
  if (!/^[0-9a-f-]{36}$/.test(artifact))
    throw new UnreadableDispatchFact(`Dispatch returned no readable artifact binding at ${path}`);
  const artifactPath = `/api/v1/artifacts/${artifact}`;
  const document = asObject(await get(artifactPath, documentCut));
  if (!document || typeof document.id !== "string" || typeof document.project !== "string")
    throw new UnreadableDispatchFact(`Dispatch returned no readable artifact at ${artifactPath}`);
  if (
    document.id !== artifact ||
    document.project !== target.project ||
    document.issue_key !== null ||
    (target.artifact !== artifact && target.artifact !== document.slug)
  ) {
    throw new UnreadableDispatchFact(`${differentAsk} at ${artifactPath}`);
  }
  return { ask, document, envelope };
}
