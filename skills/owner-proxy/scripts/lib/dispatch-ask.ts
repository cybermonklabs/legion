import { asOfNotice, type CommandResult, captureCommand, dispatchApiAnswer } from "./commands.ts";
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
const ISSUE_KEY = /^[A-Z][A-Z\d]*-\d+$/;
const ASK_PAGE_SIZE = 200;
const ASK_SCAN_ATTEMPTS = 3;
const TIMEOUT_MS = 45_000;
const differentAsk = "Dispatch returned an ask other than the requested item";
const REQUIRED_HISTORICAL_ASK_FIELDS = [
  ["waiting_on_person", "the person an ask waits on by its project's default"],
  ["approval.documents", "the documents of each approval request"],
] as const;
const omissionsByBody = new WeakMap<object, readonly string[]>();
const cutByBody = new WeakMap<object, string>();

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

function issueAskPath(issue: string): string {
  return `/api/v2/issues/${issue}/asks`;
}

export function issueAskFromPath(path: string): string | undefined {
  const issue = path.split("/")[4];
  return issue && ISSUE_KEY.test(issue) && path === issueAskPath(issue) ? issue : undefined;
}

export function waitingOnPerson(ask: unknown): string | null {
  return stringField(ask, "waiting_on_person") || null;
}

function askReadPath(pathname: string): boolean {
  return (
    pathname === ASK_COLLECTION ||
    askIdFromPath(pathname) !== undefined ||
    issueAskFromPath(pathname) !== undefined
  );
}

function historicalNotice(path: string, cut: string, stderr: string, requireReceipt = false) {
  const notice = asOfNotice(stderr);
  if (!notice && !/^Left out at /m.test(stderr)) {
    if (requireReceipt)
      throw new UnreadableDispatchFact(`Dispatch returned no cutoff receipt for ${path}`);
    return;
  }
  const requested = timestampMicros(cut);
  if (!notice || requested === undefined || timestampMicros(notice.at) !== requested)
    throw new UnreadableDispatchFact(`Dispatch reported omissions at a different cut for ${path}`);
  return { at: notice.at, absent: notice.absent };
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
    requireAskFields(path, historicalNotice(path, cut, stderr)?.absent ?? []);
}

export function dispatchOmissions(body: unknown): readonly string[] {
  return body !== null && typeof body === "object" ? (omissionsByBody.get(body) ?? []) : [];
}

export function dispatchReadCut(body: unknown): string | undefined {
  return body !== null && typeof body === "object" ? cutByBody.get(body) : undefined;
}

// Call with the cutoff verified by the transport, never with a field from the body.
export function recordDispatchCut(
  body: unknown,
  actualCut: string,
  absent: readonly string[] = []
): void {
  const actual = timestampMicros(actualCut);
  if (body === null || typeof body !== "object" || actual === undefined)
    throw new UnreadableDispatchFact("Dispatch returned an invalid cutoff receipt");
  const previous = cutByBody.get(body);
  if (previous !== undefined && timestampMicros(previous) !== actual)
    throw new UnreadableDispatchFact("Dispatch returned conflicting cutoff receipts");
  cutByBody.set(body, actualCut);
  if (absent.length) omissionsByBody.set(body, absent);
}

export function requireDispatchCut(body: unknown, cut: string, path: string): void {
  const requested = timestampMicros(cut);
  if (requested === undefined || timestampMicros(dispatchReadCut(body)) !== requested) {
    throw new UnreadableDispatchFact(`Dispatch returned no matching cutoff receipt for ${path}`);
  }
}

export async function dispatchGet(path: string, cut?: string): Promise<unknown> {
  const suffix = cut ? `${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}` : "";
  const read = `${path}${suffix}`;
  const response = await captureCommand(["dispatch", "api", "--path", read], {
    timeoutMs: TIMEOUT_MS,
  });
  const body = dispatchReadBody(read, response);
  const { pathname } = new URL(read, "http://localhost");
  if (askReadPath(pathname) && !issueAskFromPath(pathname))
    requireAskFields(read, dispatchOmissions(body));
  return body;
}

export function dispatchReadBody(read: string, response: CommandResult): unknown {
  const answer = dispatchApiAnswer(response.code, response.stdout, response.stderr);
  const { pathname, searchParams } = new URL(read, "http://localhost");
  const asOf = searchParams.get("as_of");
  const askRead = askReadPath(pathname);
  const issueRead = issueAskFromPath(pathname) !== undefined;
  if (asOf !== null && issueRead && (answer.status === 400 || answer.status === 404)) {
    const code = /^(QUERY_KEY_UNKNOWN|ISSUE_NOT_FOUND):/m.exec(
      stringField(answer.body, "error")
    )?.[1];
    throw new UnreadableDispatchFact(
      `Dispatch answered ${answer.status}${code ? ` ${code}` : ""} for ${read}`
    );
  }
  if (
    asOf !== null &&
    askRead &&
    (answer.status === 400 || /^QUERY_KEY_UNKNOWN:/m.test(`${response.stdout}\n${response.stderr}`))
  ) {
    throw new UnreadableDispatchFact(`Dispatch refused the historical ask read at ${read}`);
  }
  const body = requireDispatchReadAnswer(read, answer);
  const requireReceipt =
    issueRead ||
    askIdFromPath(pathname) !== undefined ||
    (!askRead && pathname.startsWith("/api/v2/"));
  const cut = asOf ?? (askRead ? null : searchParams.get("until"));
  if (cut !== null) {
    const notice = historicalNotice(read, cut, response.stderr, requireReceipt);
    if (notice && body !== null && typeof body === "object") {
      recordDispatchCut(body, notice.at, notice.absent);
    }
  }
  if (asOf !== null && requireReceipt && field(body, "as_of") !== undefined)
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
    const page = await scanAskPages({ get, query, at });
    if (page) return page.items;
  }
  throw new UnreadableDispatchFact(`Open asks in ${project} kept changing`);
}

export async function listIssueAsks(issue: string, { at }: { at?: string } = {}) {
  if (!ISSUE_KEY.test(issue)) throw new Error("Name one Dispatch issue");
  const query = new URLSearchParams({ state: "all", limit: String(ASK_PAGE_SIZE) });
  try {
    if (at !== undefined) {
      if (timestampMicros(at) === undefined)
        throw new UnreadableDispatchFact(`Asks in ${issue} have an invalid cutoff ${at}`);
      query.set("as_of", at);
    }
    for (let attempt = 0; attempt < ASK_SCAN_ATTEMPTS; attempt++) {
      const page = await scanAskPages({ get: dispatchGet, query, at, issue });
      if (page) return page;
    }
    throw new UnreadableDispatchFact(`Asks in ${issue} kept changing`);
  } catch (error) {
    if (at !== undefined && error instanceof UnreadableDispatchFact)
      return { status: "unknown" as const, reason: error.message };
    throw error;
  }
}

async function scanAskPages({
  get,
  query,
  at,
  issue,
}: {
  get: typeof dispatchGet;
  query: URLSearchParams;
  at?: string;
  issue?: string;
}) {
  const absent = new Set<string>();
  const collection = issue ? issueAskPath(issue) : ASK_COLLECTION;
  const rows = new Map<string, Record<string, unknown>>();
  let lastId: string | undefined;
  let expectedTotal: number | undefined;
  for (;;) {
    const overlap = at === undefined && lastId !== undefined ? 1 : 0;
    const offset = rows.size - overlap;
    query.set("offset", String(offset));
    const path = `${collection}?${query}`;
    let body: unknown;
    try {
      body = await get(path);
    } catch (error) {
      if (issue || error instanceof HistoricalAskFieldsUnavailable) throw error;
      throw new UnreadableDispatchFact(`Could not read the open ask page at ${path}`, {
        cause: error,
      });
    }
    if (at !== undefined && !issue) requireAskCut(body, at, path);
    for (const member of dispatchOmissions(body)) absent.add(member);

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
      (!issue && count !== total) ||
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
    const end = offset + items.length;
    if (end > total || (end < total && items.length <= overlap)) throw unreadablePage();
    if (overlap === 1 && stringField(items[0], "id") !== lastId) return;
    for (const item of items.slice(overlap)) {
      const row = asObject(item);
      const id = stringField(row, "id");
      const ref = stringField(row, "ref");
      if (
        !row ||
        !id ||
        (issue && (row.issue_key !== issue || typeof row.ref !== "string")) ||
        ((!issue || ref !== "") &&
          (!ref.startsWith("dispatch://") || !ref.endsWith(`/ask/${id}`))) ||
        rows.has(id)
      )
        throw new UnreadableDispatchFact(
          `Dispatch returned an unreadable or repeated ask at ${path}`
        );
      rows.set(id, row);
      lastId = id;
    }
    if (end >= total) {
      const result = {
        items: [...rows.values()],
        total,
        ...(at === undefined ? {} : { as_of: at }),
      };
      if (absent.size) omissionsByBody.set(result, [...absent]);
      return result;
    }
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
  const artifactPath = `/api/v2/artifacts/${artifact}`;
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
