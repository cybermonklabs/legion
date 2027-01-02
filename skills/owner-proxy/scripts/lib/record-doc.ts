import { type DispatchGet, Unreadable } from "./command-answers.ts";
import { readMarkedEntries } from "./entry-format.ts";
import { asObject, field, stringField } from "./json.ts";
import { requireDispatchReadAnswer } from "./judge-read-failures.ts";

export interface CommandText {
  ok: boolean;
  text: string;
}

export interface DocumentInsert {
  project: string;
  slug: string;
  after: string;
  markdown: string;
  token: string;
}

export interface RecordDeps {
  dispatchGet: DispatchGet;
  dispatchArtifact: (project: string, name: string, content: string) => Promise<CommandText>;
  dispatchDocEdit: (insert: DocumentInsert) => Promise<CommandText>;
}

type RecordAppend =
  | { ok: true; sends: number }
  | { ok: false; sends: number; reason: string; full: boolean };

interface DayRecordCodec<T> {
  section: string;
  parse: (value: unknown) => T;
  render: (entry: T) => string;
}

interface Block {
  id: string;
  type: string;
  from: number;
  to: number;
}

export interface RecordDocument {
  artifactId?: string;
  markdown: string;
  token: string;
  blocks: Block[];
}

export const RECORD_PREFIX = "owner-proxy-record-";

const MAX_SENDS = 3;
const TOO_LARGE = /^CAP_EXCEEDED: document too large to store\b/;

export function recordDay(at: string): string {
  return at.slice(0, 10);
}

export function recordName(day: string): string {
  return `${RECORD_PREFIX}${day}.md`;
}

export function recordSlug(day: string): string {
  return `${RECORD_PREFIX}${day}-md`;
}

function isBlock(value: unknown): value is Block {
  return (
    typeof field(value, "id") === "string" &&
    typeof field(value, "type") === "string" &&
    typeof field(value, "from") === "number" &&
    typeof field(value, "to") === "number"
  );
}

async function readArtifact(get: DispatchGet, path: string, name: string): Promise<unknown> {
  let answer: Awaited<ReturnType<DispatchGet>>;
  try {
    answer = await get(path);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    throw new Unreadable(`${name} cannot be read: ${path} failed: ${why}`);
  }
  try {
    return requireDispatchReadAnswer(path, answer);
  } catch (cause) {
    const error = stringField(answer.body, "error");
    throw new Unreadable(
      `${name} cannot be read: ${path} answered ${answer.status}${error === "" ? "" : `: ${error}`}`,
      { cause }
    );
  }
}

function continuationToken(
  next: string,
  route: string,
  filters: URLSearchParams
): string | undefined {
  if (!next.startsWith(`${route}?`) || /[#\\\s]/.test(next)) return;
  const query = new URLSearchParams(next.slice(route.length + 1));
  const tokens = query.getAll("page_token");
  const limits = query.getAll("limit");
  if (
    tokens.length !== 1 ||
    !tokens[0] ||
    limits.length > 1 ||
    (limits.length === 1 && !/^[1-9]\d*$/.test(limits[0] ?? ""))
  ) {
    return;
  }
  query.delete("page_token");
  query.delete("limit");
  if ([...query.keys()].length !== [...filters.keys()].length) return;
  for (const [key, value] of filters) {
    if (query.getAll(key).length !== 1 || query.get(key) !== value) return;
  }
  return tokens[0];
}

export async function readCompleteDispatchList(
  get: DispatchGet,
  route: string,
  filters: URLSearchParams,
  limit: number,
  name: string,
  inScope: (row: Record<string, unknown>) => boolean
): Promise<Record<string, unknown>[]> {
  const initial = `${route}?${filters}&limit=${limit}`;
  let path = initial;
  let total: number | undefined;
  const seenTokens = new Set<string>();
  const rows = new Map<string, Record<string, unknown>>();
  for (;;) {
    const page = await readArtifact(get, path, name);
    const pageTotal = field(page, "total");
    const items = field(page, "items");
    const next = field(page, "next");
    if (
      typeof pageTotal !== "number" ||
      !Number.isSafeInteger(pageTotal) ||
      pageTotal < 0 ||
      (total !== undefined && total !== pageTotal) ||
      (!Array.isArray(items) && !(pageTotal === 0 && items === null)) ||
      (next !== null && typeof next !== "string")
    ) {
      throw new Unreadable(`${name} cannot be read: ${path} answered an incomplete page`);
    }
    total = pageTotal;
    for (const item of items ?? []) {
      const row = asObject(item);
      const id = stringField(row, "id");
      if (!row || !id || rows.has(id) || !inScope(row)) {
        throw new Unreadable(`${name} cannot be read: ${path} answered a foreign or duplicate row`);
      }
      rows.set(id, row);
    }
    if (next === null && rows.size === total) return [...rows.values()];
    if (!next || rows.size >= total || !Array.isArray(items) || items.length === 0) {
      throw new Unreadable(`${name} cannot be read: ${path} answered an incomplete page`);
    }
    const token = continuationToken(next, route, filters);
    if (!token || seenTokens.has(token)) {
      throw new Unreadable(`${name} cannot be read: ${path} answered an invalid continuation`);
    }
    seenTokens.add(token);
    path = next;
  }
}

type ArtifactScope = { issue: string } | { project: string };

export function artifactCreatePath(scope: ArtifactScope): string {
  const owner = new URLSearchParams(
    "issue" in scope ? { issue: scope.issue } : { project: scope.project }
  );
  return `/api/v2/artifacts?${owner}`;
}

export function artifactCreateBody(name: string, content: string) {
  return { name, content };
}

export function artifactCreateReceipt(
  reply: unknown,
  scope: ArtifactScope,
  slug: string,
  name: string
): string {
  const artifact = field(reply, "artifact");
  const version = field(reply, "version");
  return artifactInScope(artifact, scope) &&
    field(artifact, "kind") === "doc" &&
    field(artifact, "slug") === slug &&
    field(artifact, "name") === name &&
    field(version, "number") === 1
    ? stringField(artifact, "id")
    : "";
}

function artifactInScope(row: unknown, scope: ArtifactScope): boolean {
  return (
    field(row, "session_id") === null &&
    ("issue" in scope
      ? field(row, "issue_key") === scope.issue
      : field(row, "project") === scope.project && field(row, "issue_key") === null)
  );
}

function artifactFilters(scope: ArtifactScope, slug?: string): URLSearchParams {
  const filters = new URLSearchParams(
    "issue" in scope ? { issue: scope.issue } : { project: scope.project, issue: "none" }
  );
  if (slug !== undefined) filters.set("slug", slug);
  return filters;
}

export function readScopedArtifacts(
  get: DispatchGet,
  scope: ArtifactScope,
  name: string,
  slug?: string
): Promise<Record<string, unknown>[]> {
  const filters = artifactFilters(scope, slug);
  return readCompleteDispatchList(
    get,
    "/api/v2/artifacts",
    filters,
    slug === undefined ? 200 : 2,
    name,
    (row) =>
      artifactInScope(row, scope) &&
      !!stringField(row, "slug") &&
      !!stringField(row, "name") &&
      !!stringField(row, "kind") &&
      (slug === undefined || row.slug === slug || (row.kind === "doc" && row.name === slug))
  );
}

export async function readArtifactBySlug(
  get: DispatchGet,
  scope: ArtifactScope,
  slug: string,
  name: string
): Promise<Record<string, unknown> | null> {
  const rows = await readScopedArtifacts(get, scope, name, slug);
  const items = rows.filter((row) => row.slug === slug);
  if (items.length === 0) return null;
  const meta = items[0];
  if (items.length !== 1 || meta?.kind !== "doc") {
    const path = `/api/v2/artifacts?${artifactFilters(scope, slug)}&limit=2`;
    throw new Unreadable(`${name} cannot be read: ${path} answered no unique document`);
  }
  return meta;
}

export async function readScopedDocument(
  get: DispatchGet,
  scope: ArtifactScope,
  slug: string,
  name: string
): Promise<RecordDocument | null> {
  const meta = await readArtifactBySlug(get, scope, slug, name);
  if (!meta) return null;
  return readDocumentText(get, stringField(meta, "id"), name, scope, slug);
}

export function readRecordDocument(
  get: DispatchGet,
  project: string,
  slug: string,
  name: string
): Promise<RecordDocument | null> {
  return readScopedDocument(get, { project }, slug, name);
}

export async function readDocumentText(
  get: DispatchGet,
  id: string,
  name: string,
  scope: ArtifactScope,
  slug: string
): Promise<RecordDocument> {
  const textPath = `/api/v2/artifacts/${encodeURIComponent(id)}?include=text,blocks`;
  const text = await readArtifact(get, textPath, name);
  if (
    field(text, "id") !== id ||
    field(text, "kind") !== "doc" ||
    field(text, "slug") !== slug ||
    !artifactInScope(text, scope)
  ) {
    throw new Unreadable(`${name} cannot be read: ${textPath} answered no matching document`);
  }
  const markdown = field(text, "markdown");
  const token = field(text, "token");
  const blocks = field(text, "blocks");
  if (
    typeof markdown !== "string" ||
    typeof token !== "string" ||
    !Array.isArray(blocks) ||
    !blocks.every(isBlock)
  ) {
    throw new Unreadable(
      `${name} cannot be read: ${textPath} answered no markdown, token and blocks`
    );
  }
  return { markdown, token, blocks, artifactId: id };
}

export function recordSectionPlacement(
  doc: RecordDocument,
  section: string,
  rendered: string,
  day?: string
): Pick<DocumentInsert, "after" | "markdown"> {
  const bytes = Buffer.from(doc.markdown);
  const heading = (block: Block) =>
    block.type === "heading" ? bytes.subarray(block.from, block.to).toString().trim() : "";
  const top: Block[] = [];
  for (const block of doc.blocks) {
    const last = top.at(-1);
    if (!last || block.from >= last.to) top.push(block);
  }

  const sectionHeading = `## ${section}`;
  let start = 0;
  let end = top.length;
  if (day !== undefined) {
    start = top.findIndex((block) => heading(block) === `# ${day}`);
    if (start === -1) {
      return { after: "end", markdown: `# ${day}\n\n${sectionHeading}\n\n${rendered}` };
    }
    const next = top.findIndex((block, index) => index > start && /^#\s/.test(heading(block)));
    if (next !== -1) end = next;
  }

  const blocks = top.slice(start, end);
  const index = blocks.findIndex((block) => heading(block) === sectionHeading);
  if (index === -1) {
    const last = blocks.at(-1);
    return {
      after: day === undefined || !last ? "end" : `block:${last.id}`,
      markdown: `${sectionHeading}\n\n${rendered}`,
    };
  }
  const next = blocks.findIndex((block, i) => i > index && /^#{1,2}\s/.test(heading(block)));
  const last = blocks.at(next === -1 ? -1 : next - 1);
  return { after: last ? `block:${last.id}` : "end", markdown: rendered };
}

export async function appendDayRecord<T extends { at: string }>(
  deps: RecordDeps,
  project: string,
  entry: T,
  { section, parse, render }: DayRecordCodec<T>
): Promise<RecordAppend> {
  const canonical = parse(entry);
  const wanted = JSON.stringify(canonical);
  const rendered = render(canonical);
  const day = recordDay(canonical.at);
  const name = recordName(day);
  const slug = recordSlug(day);
  const read = () =>
    readRecordDocument(deps.dispatchGet, project, slug, `${name} of project ${project}`);
  const contains = (doc: RecordDocument) =>
    readMarkedEntries(doc.markdown, section, parse).entries.some(
      (e) => JSON.stringify(e) === wanted
    );
  let sends = 0;
  let created: CommandText | null = null;
  let refused = "";
  const failed = (reason: string, full = false): RecordAppend => ({
    ok: false,
    sends,
    full,
    reason,
  });
  for (;;) {
    let doc: RecordDocument | null;
    try {
      doc = await read();
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      return failed(error.message);
    }
    if (doc === null) {
      if (created !== null) {
        const why = created.ok ? "it was made, yet no read finds it" : created.text.split("\n")[0];
        return failed(`${name} cannot be made: ${why}`);
      }
      created = await deps.dispatchArtifact(
        project,
        name,
        `# Owner proxy record ${day}\n\n## ${section}\n`
      );
      continue;
    }
    if (contains(doc)) return { ok: true, sends };
    if (sends === MAX_SENDS) return failed(`${sends} sends were refused, the last: ${refused}`);
    sends += 1;
    const answer = await deps.dispatchDocEdit({
      project,
      slug,
      ...recordSectionPlacement(doc, section, rendered),
      token: doc.token,
    });
    if (answer.ok) {
      let after: RecordDocument | null;
      try {
        after = await read();
      } catch (error) {
        if (!(error instanceof Unreadable)) throw error;
        return failed(`the send was accepted, but the read back failed: ${error.message}`);
      }
      if (after !== null && contains(after)) return { ok: true, sends };
      return failed("the send was accepted, but the entry does not read back");
    }
    const tooLarge = answer.text.split("\n").find((line) => TOO_LARGE.test(line.trim()));
    if (tooLarge !== undefined) return failed(`${name} is full: ${tooLarge.trim()}`, true);
    refused = answer.text.split("\n")[0] as string;
  }
}
