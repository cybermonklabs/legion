import {
  type GraphEntry,
  GraphEntryError,
  parseGraphEntry,
  recordedEntry,
  renderGraphEntry,
} from "./entry.ts";
import { field, stringField } from "./json.ts";
import { type DispatchGet, Unreadable } from "./source.ts";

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

export interface RecordEntries {
  entries: GraphEntry[];
  bad: { line: number; raw: unknown; why: string }[];
}

interface Block {
  id: string;
  type: string;
  from: number;
  to: number;
}

interface RecordDocument {
  markdown: string;
  token: string;
  blocks: Block[];
}

const SECTION = "## graph_items";
const KIND_LINE = "**graph_items**";
const NO_BLOCK = "no json block follows the **graph_items** line";
const MAX_SENDS = 3;
const TOO_LARGE = /^CAP_EXCEEDED: document too large to store\b/;

function recordDay(at: string): string {
  return at.slice(0, 10);
}

export const RECORD_PREFIX = "owner-proxy-record-";

export function recordName(day: string): string {
  return `${RECORD_PREFIX}${day}.md`;
}

export function recordSlug(day: string): string {
  return `${RECORD_PREFIX}${day}-md`;
}

const SECTION_END = /^#{1,2}\s/;

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function isBlock(value: unknown): value is Block {
  return (
    typeof field(value, "id") === "string" &&
    typeof field(value, "type") === "string" &&
    typeof field(value, "from") === "number" &&
    typeof field(value, "to") === "number"
  );
}

async function readRecordDocument(
  get: DispatchGet,
  project: string,
  day: string
): Promise<RecordDocument | null> {
  const name = `${recordName(day)} of project ${project}`;
  const ask = async (path: string): Promise<unknown> => {
    let answer: { status: number; body: unknown };
    try {
      answer = await get(path);
    } catch (error) {
      throw new Unreadable(`${name} cannot be read: ${path} failed: ${message(error)}`);
    }
    if (answer.status === 200) return answer.body;
    const error = stringField(answer.body, "error");
    throw new Unreadable(
      `${name} cannot be read: ${path} answered ${answer.status}${error === "" ? "" : `: ${error}`}`
    );
  };
  const slug = recordSlug(day);
  const query = new URLSearchParams({ issue: "none", slug, limit: "2" });
  const metaPath = `/api/v2/projects/${encodeURIComponent(project)}/artifacts?${query}`;
  const page = await ask(metaPath);
  const items = field(page, "items");
  const total = field(page, "total");
  if (field(page, "offset") !== 0) {
    throw new Unreadable(`${name} cannot be read: ${metaPath} answered an unexpected offset`);
  }
  if (total === 0 && (items === null || (Array.isArray(items) && items.length === 0))) return null;
  if (
    !Array.isArray(items) ||
    items.length !== total ||
    items.some((row) => stringField(row, "slug") === "")
  ) {
    throw new Unreadable(
      `${name} cannot be read: ${metaPath} answered an incomplete artifact page`
    );
  }
  const matches = items.filter((row) => field(row, "slug") === slug);
  if (matches.length === 0) return null;
  if (matches.length !== 1) {
    throw new Unreadable(
      `${name} cannot be read: ${metaPath} named multiple artifacts at that slug`
    );
  }
  const meta = matches[0];
  const id = stringField(meta, "id");
  if (id === "" || field(meta, "kind") !== "doc") {
    throw new Unreadable(`${name} cannot be read: ${metaPath} answered no document`);
  }
  const textPath = `/api/v2/artifacts/${encodeURIComponent(id)}?include=text,blocks`;
  const text = await ask(textPath);
  if (field(text, "id") !== id || field(text, "kind") !== "doc") {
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
  return { markdown, token, blocks };
}

function closes(line: string, marks: string): boolean {
  const trimmed = line.trim();
  return trimmed.length >= marks.length && trimmed === (marks[0] as string).repeat(trimmed.length);
}

function readBlock(body: string, line: number, read: RecordEntries): void {
  let raw: unknown;
  try {
    raw = JSON.parse(body);
  } catch (error) {
    read.bad.push({ line, raw: null, why: `the block is not JSON: ${message(error)}` });
    return;
  }
  try {
    read.entries.push(parseGraphEntry(raw));
  } catch (error) {
    if (!(error instanceof GraphEntryError)) throw error;
    read.bad.push({ line, raw, why: error.message });
  }
}

export function readRecordEntries(markdown: string): RecordEntries {
  const read: RecordEntries = { entries: [], bad: [] };
  const lines = markdown.split("\n");
  let inSection = false;
  let kindLine: number | null = null;
  const noBlock = () => {
    if (kindLine !== null) read.bad.push({ line: kindLine + 1, raw: null, why: NO_BLOCK });
    kindLine = null;
  };
  for (let i = 0; i < lines.length; i++) {
    const line = (lines[i] as string).trim();
    const fence = /^(`{3,}|~{3,})(.*)$/.exec(line);
    if (fence === null) {
      if (SECTION_END.test(line)) {
        noBlock();
        inSection = line === SECTION;
      } else if (inSection && line.startsWith(KIND_LINE)) {
        noBlock();
        kindLine = i;
      }
      continue;
    }
    let close = i + 1;
    while (close < lines.length && !closes(lines[close] as string, fence[1] as string)) close++;
    if (kindLine !== null) {
      if ((fence[2] as string).trim() === "json") {
        readBlock(lines.slice(i + 1, close).join("\n"), i + 1, read);
        kindLine = null;
      } else {
        noBlock();
      }
    }
    i = close;
  }
  noBlock();
  return read;
}

function placement(doc: RecordDocument, rendered: string): { after: string; markdown: string } {
  const bytes = Buffer.from(doc.markdown);
  const text = (block: Block) => bytes.subarray(block.from, block.to).toString().trim();
  const top: Block[] = [];
  for (const block of doc.blocks) {
    if (top.length === 0 || block.from >= (top.at(-1) as Block).to) top.push(block);
  }
  const start = top.findIndex((block) => block.type === "heading" && text(block) === SECTION);
  if (start === -1) return { after: "end", markdown: `${SECTION}\n\n${rendered}` };
  let last = top[start] as Block;
  for (const block of top.slice(start + 1)) {
    if (block.type === "heading" && SECTION_END.test(text(block))) break;
    last = block;
  }
  return { after: `block:${last.id}`, markdown: rendered };
}

function held(doc: RecordDocument | null): Set<string> {
  return new Set(
    doc === null
      ? []
      : readRecordEntries(doc.markdown).entries.map((e) => JSON.stringify(recordedEntry(e)))
  );
}

export async function appendRecordEntry(
  deps: RecordDeps,
  project: string,
  entry: GraphEntry
): Promise<RecordAppend> {
  const canonical = parseGraphEntry(recordedEntry(entry));
  const wanted = JSON.stringify(canonical);
  const rendered = renderGraphEntry(canonical);
  const day = recordDay(entry.at);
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
      doc = await readRecordDocument(deps.dispatchGet, project, day);
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      return failed(error.message);
    }
    if (doc === null && created !== null) {
      const why = created.ok ? "it was made, yet no read finds it" : created.text.split("\n")[0];
      return failed(`${recordName(day)} cannot be made: ${why}`);
    }
    if (doc === null) {
      created = await deps.dispatchArtifact(
        project,
        recordName(day),
        `# Owner proxy record ${day}\n\n${SECTION}\n`
      );
      continue;
    }
    if (held(doc).has(wanted)) return { ok: true, sends };
    if (sends === MAX_SENDS) return failed(`${sends} sends were refused, the last: ${refused}`);
    sends += 1;
    const answer = await deps.dispatchDocEdit({
      project,
      slug: recordSlug(day),
      ...placement(doc, rendered),
      token: doc.token,
    });
    if (answer.ok) {
      let after: RecordDocument | null;
      try {
        after = await readRecordDocument(deps.dispatchGet, project, day);
      } catch (error) {
        if (!(error instanceof Unreadable)) throw error;
        return failed(`the send was accepted, but the read back failed: ${error.message}`);
      }
      if (after !== null && held(after).has(wanted)) return { ok: true, sends };
      return failed("the send was accepted, but the entry does not read back");
    }
    const tooLarge = answer.text.split("\n").find((line) => TOO_LARGE.test(line.trim()));
    if (tooLarge !== undefined)
      return failed(`${recordName(day)} is full: ${tooLarge.trim()}`, true);
    refused = answer.text.split("\n")[0] as string;
  }
}

export async function readDayRecord(
  get: DispatchGet,
  project: string,
  day: string
): Promise<RecordEntries | null> {
  const doc = await readRecordDocument(get, project, day);
  return doc === null ? null : readRecordEntries(doc.markdown);
}
